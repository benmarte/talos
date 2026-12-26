package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/provider"
	"github.com/benmarte/talos/internal/router"
	"github.com/benmarte/talos/internal/runner"
)

// Only the spec correction's own dispatch gets these closing instructions.
type correctionTailKey struct{}

func roundStep(r *bookkeeping.Round) bookkeeping.Step {
	return bookkeeping.Step{Kind: bookkeeping.StepRound, Round: r}
}

func dispatchFailed(reason string) bookkeeping.Step {
	return bookkeeping.Step{Kind: bookkeeping.StepFail, Failure: reason, Exit: 1}
}

// Observe each transition before using its successor. The public step carries
// its own held writes, but a nested operation can also have held one.
func (f *foreground) observe(ctx context.Context, s bookkeeping.Step) bookkeeping.Step {
	for line := range strings.SplitSeq(s.Output, "\n") {
		if strings.HasPrefix(line, "warn ") {
			fmt.Fprintln(f.opt.Stdout, line)
		}
	}
	if len(s.Held) != 0 || len(f.keeper.Held()) != 0 {
		return loopError("write-unverified")
	}
	if ctx.Err() != nil {
		return f.stopped(ctx)
	}
	if s.Kind != bookkeeping.StepStop {
		s.Output = ""
	} else if s.Line != "" {
		// Some stop details, e.g. a same-area question, contain provider data.
		line, _, _ := strings.Cut(bookkeeping.Render([]bookkeeping.Line{{Key: "stop", Value: s.Line}}), "\n")
		s.Line = strings.TrimPrefix(line, "stop ")
	}
	return s
}

func (f *foreground) beforeWrite(ctx context.Context, issue int) bookkeeping.Step {
	if s := f.guard(ctx); s.Kind != "" {
		return s
	}
	if _, err := f.leases.Renew(ctx, int64(issue), nil, nil); err != nil {
		return loopError("lease-lost issue=" + strconv.Itoa(issue))
	}
	return bookkeeping.Step{}
}

func (f *foreground) blocked(ctx context.Context, a router.Action) bookkeeping.Step {
	if s := f.acquire(ctx, a.Issue); s.Kind != "" {
		return s
	}
	if s := f.admit(ctx, a.Issue, a.PR); s.Kind != "" {
		return s
	}
	// A blocked wait, unlike a dispatch, did not pass next's mapping gate.
	s, ok := f.keeper.ParkedRound(ctx, a.PR, a.Issue, false, false)
	if !ok {
		return f.wait(ctx, a)
	}
	f.retry.blocks = nil
	return f.advance(ctx, s)
}

func (f *foreground) dispatch(ctx context.Context, result router.Result) bookkeeping.Step {
	a := result.Action
	if !slices.Contains(bookkeeping.Roles, a.Stage) {
		return loopError("state-unavailable")
	}
	req := prompt.Request{Role: a.Stage, Issue: a.Issue, PR: a.PR, Shape: prompt.Shape(a.Shape)}
	if a.Stage == router.StagePM && a.Reason == "spec-repair" {
		report, s := f.refusal(ctx, result)
		if s.Kind != "" {
			return s
		}
		req.Shape, req.Prior = prompt.SpecRepair, []byte(report+"\n")
		return f.runStage(ctx, req, nil)
	}
	if a.PR > 0 {
		if a.Stage == router.StageDeveloper && a.Reason != "spec-changed" {
			s, ok := f.keeper.ParkedRound(ctx, a.PR, a.Issue, true, true)
			if !ok {
				return loopError(fmt.Sprintf("state-unavailable pr=%d issue=%d detail=owner-finding-unavailable", a.PR, a.Issue))
			}
			return s
		}
		if s, ok := f.keeper.ResumeRound(ctx, a.PR, a.Issue, true); ok {
			return s
		}
		if a.Stage == router.StageDeveloper {
			r, err := bookkeeping.SpecRound(a.PR, a.Issue, result.Evidence.Specs[a.Issue])
			if err != nil {
				return loopError("state-unavailable")
			}
			return roundStep(r)
		}
	}
	return f.runStage(ctx, req, nil)
}

// advance drives a single fix round, not another pass through the router. Done
// releases the lease. Reacquire it *before* asking the gate to spend an attempt
// or clear a label. A batch review never starts a recursive batch of its own.
func (f *foreground) advance(ctx context.Context, s bookkeeping.Step) bookkeeping.Step {
	for {
		s = f.observe(ctx, s)
		switch s.Kind {
		case bookkeeping.StepNext, bookkeeping.StepStop, bookkeeping.StepFail:
			return s
		case bookkeeping.StepRound:
			r := s.Round
			if r == nil || r.Issue != f.result.Issue || r.PR <= 0 {
				return loopError("state-unavailable")
			}
			if !r.Leased {
				if held := f.acquire(ctx, r.Issue); held.Kind != "" {
					return held
				}
				// OpenRound uses Leased to distinguish a fresh admission
				// from a round needing the mapping checked again.
			}
			if held := f.beforeWrite(ctx, r.Issue); held.Kind != "" {
				return held
			}
			if closed := f.checkOpen(ctx, r.Issue, r.PR); closed.Kind != "" {
				return closed
			}
			s = f.openMappedRound(ctx, r)
		case bookkeeping.StepReview, bookkeeping.StepDevelop:
			r := s.Round
			if s.Lease && f.leased != r.Issue {
				if held := f.acquire(ctx, r.Issue); held.Kind != "" {
					return held
				}
			}
			r.Leased = true
			req := prompt.Request{Issue: r.Issue, PR: r.PR, Role: s.Role}
			if s.Kind == bookkeeping.StepDevelop {
				req.Shape, req.Prior = prompt.FixRound, r.Summary
			}
			s = f.runStage(ctx, req, r)
		default:
			return loopError("state-unavailable")
		}
	}
}

// A mapping refusal is not a finding on the PR. The callback returns it
// without spending an attempt, and the driver can run PM outside the keeper
// lock, keeping the original batch, head and findings on the same round.
type mappingKey struct{}

type mappingRepair struct {
	result router.Result
	next   string
}

// A new refusal may cost another PM dispatch only when the preceding
// attempt was counted and the checked spec has actually changed.
func (m *mappingRepair) canRetry(key string, issue int) bool {
	if m.next != "fix-round stage=pm" {
		return false
	}
	previous, err := router.SpecKey(m.result.Evidence.Specs[issue])
	return err == nil && previous != key
}

func (f *foreground) openMappedRound(ctx context.Context, r *bookkeeping.Round) bookkeeping.Step {
	var previous *mappingRepair
	for {
		var repair mappingRepair
		roundCtx := context.WithValue(ctx, mappingKey{}, &repair)
		s := f.keeper.OpenRound(roundCtx, r)
		a := repair.result.Action
		if a.Kind == "" || s.Kind != bookkeeping.StepNext {
			return s
		}
		if s = f.observe(ctx, s); s.Kind != bookkeeping.StepNext {
			return s
		}
		if a.Kind == router.Wait && a.Reason == router.WaitSpecFault {
			return f.parkSpec(ctx, repair.result)
		}
		if a.Kind != router.Dispatch || a.Stage != router.StagePM || a.Reason != "spec-repair" {
			return loopError("state-unavailable")
		}
		key, err := router.SpecKey(repair.result.Evidence.Specs[r.Issue])
		if err != nil || key == "" {
			return loopError("state-unavailable")
		}
		if previous != nil && !previous.canRetry(key, r.Issue) {
			return loopStop(fmt.Sprintf("reason=spec-unusable issue=%d pr=%d", r.Issue, r.PR))
		}
		head, s := f.head(ctx, r.PR)
		if s.Kind != "" {
			return s
		}
		if r.Head != "" && r.Head != head {
			return dispatchFailed("head-moved")
		}
		s = f.observe(ctx, f.dispatch(roundCtx, repair.result))
		if s.Kind != bookkeeping.StepNext || f.retry.again || repair.next == "stop" {
			return s
		}
		previous = &repair
		// done pm released our lease. Recheck both targets and the head
		// before handing the old findings back to the gate.
		if held := f.acquire(ctx, r.Issue); held.Kind != "" {
			return held
		}
		if closed := f.checkOpen(ctx, r.Issue, r.PR); closed.Kind != "" {
			return closed
		}
		current, s := f.head(ctx, r.PR)
		if s.Kind != "" {
			return s
		}
		if current != head {
			return dispatchFailed("head-moved")
		}
		if held := f.beforeWrite(ctx, r.Issue); held.Kind != "" {
			return held
		}
	}
}

func (f *foreground) runStage(ctx context.Context, req prompt.Request, round *bookkeeping.Round) bookkeeping.Step {
	if s := f.beforeWrite(ctx, req.Issue); s.Kind != "" {
		return s
	}
	if req.Shape == "" {
		req.Shape = prompt.First
	}
	f.role = req.Role
	d, err := f.e.Decisions(ctx, req.Issue)
	if err != nil {
		return loopError("draft-resolve-failed")
	}
	req.Draft = d.Draft
	run := bookkeeping.StageRun{Role: req.Role, Issue: req.Issue, PR: req.PR, Draft: d.Draft,
		Targeted: f.opt.Issue != 0, Detached: f.detached, SlotState: "none"}
	if req.Shape == prompt.SpecRepair {
		// The PM renders against the issue. Keep the PR on run so Done can
		// resume its correction instead of starting another developer.
		req.PR = 0
	}
	if req.PR > 0 {
		if s := f.observe(ctx, f.keeper.RedCheckOwed(ctx, req.PR, req.Issue)); s.Kind != bookkeeping.StepNext {
			return s
		}
		if req.Role != router.StageDeveloper {
			if s := f.observe(ctx, f.keeper.TestBudget(ctx, req.PR, req.Issue)); s.Kind != bookkeeping.StepNext {
				return s
			}
		}
		head, s := f.head(ctx, req.PR)
		if s.Kind != "" {
			return s
		}
		run.Head = head
	}
	if round != nil {
		if round.Head != "" && round.Head != run.Head {
			return dispatchFailed("head-moved")
		}
		run.InBatch, run.Red = req.Role != router.StageDeveloper, round.Red
	}
	switch req.Role {
	case router.StagePlanner:
		title, body, s := f.keeper.PlanReady(ctx, req.Issue)
		if s = f.observe(ctx, s); s.Kind != bookkeeping.StepNext {
			return s
		}
		req.Title, req.Body = []byte(title), []byte(body)
	case router.StageDeveloper:
		req.DriverCheckout = true
		if req.PR == 0 {
			run.OpenBefore, run.OpenKnown = f.keeper.OpenPRs(ctx, req.Issue)
			if decisionKey(f.e.Config, "roles.pm") == "false" {
				req.SpecSource = "issue-body"
			}
			break
		}
		run.HeadBefore = run.Head
		if round != nil && round.Red == "queue" {
			req.CandidateSHA = f.candidate
		}
		hold, err := f.e.Lanes.FreePRBranch(ctx, req.PR, false)
		if err != nil || hold.State == "held" {
			return loopError(fmt.Sprintf("worktree-unavailable role=developer pr=%d", req.PR))
		}
		if round.SpecKey != "" {
			fix, err := prompt.CorrectSpec(req.Issue, req.PR, round.Summary, run.Head, round.SpecKey)
			if err != nil {
				return dispatchFailed("result-inputs")
			}
			run.Fix = &bookkeeping.SpecFix{Document: round.Summary, Key: round.SpecKey}
			req.Prior = fix.Prior
			ctx = context.WithValue(ctx, correctionTailKey{}, fix.Tail)
		}
	case router.StageReviewer, router.StageSecurity, router.StageAdversarial:
		req.EmbedChange = req.Shape == prompt.First
		if set, _ := f.e.Config.Has("roles.required_when"); set {
			if _, err := f.e.Gate.RecordRoles(ctx, req.PR, run.Head); err != nil {
				return loopError("roles-record-failed")
			}
		}
	case router.StageQA:
		if s := f.beforeQA(ctx, d, &req, &run); s.Kind != "" {
			return s
		}
	case router.StageDocs:
		if s := f.docs(ctx, &req, run.Head); s.Kind != "" {
			return s
		}
	}
	run.Shape = string(req.Shape)
	return f.executeStage(ctx, req, run, round)
}

// A final message is not yet a recorded verdict. Do not discard checkout
// ownership or start another attempt until the verdict or the save is durable.
func (f *foreground) executeStage(ctx context.Context, req prompt.Request, run bookkeeping.StageRun, round *bookkeeping.Round) (next bookkeeping.Step) {
	var pending *Execution
	preserve := func() bookkeeping.Step {
		x := pending
		pending = nil
		if x != nil && x.saveWork(ctx) != nil {
			return bookkeeping.Step{Kind: bookkeeping.StepStop, Exit: 1, Line: "stop reason=work-unsaved issue=" + strconv.Itoa(req.Issue)}
		}
		return bookkeeping.Step{}
	}
	defer func() {
		if s := preserve(); s.Kind != "" {
			next = s
		}
	}()
	for {
		if s := f.beforeWrite(ctx, req.Issue); s.Kind != "" {
			return s
		}
		f.stage(ctx, req.Role, req.Issue, run.PR)
		stageCtx, cancel := context.WithCancel(ctx)
		renew := f.leases.StartRenewing(stageCtx, int64(req.Issue), leases.RenewOptions{OnResult: func(err error) {
			if err != nil {
				cancel()
			}
		}})
		x, err := f.executeWithReviews(stageCtx, req, run, round)
		lost := renew.Stop() != nil || stageCtx.Err() != nil
		cancel()
		stop := executionStop(x, err)
		if stop.Kind == "" {
			// Execute owns preservation on unsuccessful exits.
			pending = &x
		}
		if ctx.Err() != nil {
			return f.stopped(ctx)
		}
		if lost {
			return loopError("lease-lost issue=" + strconv.Itoa(req.Issue))
		}
		if stop.Kind != "" {
			if f.opt.WaitRetry && stop.Kind == bookkeeping.StepStop && stop.Exit == 0 {
				return f.providerRetry(ctx, &x, &run, err, stop)
			}
			return stop
		}
		f.retry.ran = true
		f.retry.reads, f.retry.quota = 0, 0
		// A graceful stop finishes the active stage including its verdict. A
		// changed policy, lost lease, or immediate stop permits no such write.
		if err := config.CheckRun(ctx, f.e.Dir, f.e.Env); err != nil {
			return loopError("config-unreadable")
		}
		if _, err := f.leases.Renew(ctx, int64(req.Issue), nil, nil); err != nil {
			return loopError("lease-lost issue=" + strconv.Itoa(req.Issue))
		}
		judge := req.Role == router.StageQA || req.Role == router.StageReviewer || req.Role == router.StageAdversarial ||
			req.Role == router.StageSecurity || x.Request.ResultContext != ""
		if judge && (x.Dispatch.ID == "" || !landing.ValidHead(x.Dispatch.SHA)) {
			return dispatchFailed("head-unresolved")
		}
		if x.Dispatch.SHA != "" && run.Head != "" && x.Dispatch.SHA != run.Head {
			return dispatchFailed("head-moved")
		}
		bindExecution(&run, x)
		if run.Role == router.StageDeveloper && run.PR == 0 && decisionKey(f.e.Config, "design.approval") == "owner" && run.StampRecord == nil {
			return dispatchFailed("result-inputs")
		}
		recordCtx := WithExecution(ctx, x)
		o := f.keeper.Resolve(recordCtx, run)
		if s := f.observe(ctx, o.Step); s.Kind != "" {
			return s
		}
		if o.Retry {
			if !canRetryEnvironment(&run, &o, &x.Result) {
				return dispatchFailed("environment")
			}
			if s := preserve(); s.Kind != "" {
				return s
			}
			run.EnvRetried = true
			continue
		}
		if run.Role == router.StageDeveloper && o.Verdict == "PR_OPENED" {
			if run.PR == 0 {
				open, known := f.keeper.OpenPRs(ctx, run.Issue)
				if !known || !slices.Contains(open, o.PR) {
					return dispatchFailed("pr-unproven")
				}
			} else if run.PR != o.PR {
				return dispatchFailed("pr-unproven")
			}
		}
		if req.Role == router.StageDocs && req.Shape != prompt.Restamp && o.Verdict != "BLOCKED" {
			if s := f.docsPublished(ctx, &x, req.Issue, req.PR); s.Kind != "" {
				return s
			}
		}
		r := f.keeper.Record(recordCtx, run, o)
		if len(r.Held) > 0 || len(f.keeper.Held()) > 0 {
			return loopError("write-unverified")
		}
		if ctx.Err() != nil {
			return f.stopped(ctx)
		}
		if !r.OK || r.Next == "" {
			if r.Stop != "" {
				return bookkeeping.Step{Kind: bookkeeping.StepStop, Line: r.Stop, Exit: max(1, r.Exit)}
			}
			return dispatchFailed("decision-write")
		}
		pending = nil
		if repair, ok := ctx.Value(mappingKey{}).(*mappingRepair); ok && req.Shape == prompt.SpecRepair {
			repair.next = r.Next
		}
		if r.Spend != "" {
			io.WriteString(f.opt.Stdout, bookkeeping.Render([]bookkeeping.Line{{Key: "spend", Value: r.Spend}}))
		}
		s := f.observe(ctx, f.keeper.Settle(recordCtx, run, o, r))
		f.refreshMap(ctx, nil)
		if s.Kind == bookkeeping.StepChecks {
			key := router.CIHead{PR: run.PR, Head: run.Head}
			if f.qaPending == nil {
				f.qaPending = make(map[router.CIHead]int)
			}
			f.qaPending[key]++
			return f.parkQA(ctx, run, "qa-pending", "")
		}
		if s.Kind != bookkeeping.StepNext || round == nil {
			return s
		}
		if run.InBatch {
			return f.keeper.Reviewed(ctx, round, run.Role, r.Next, o.Message)
		}
		return f.keeper.CloseRound(ctx, round)
	}
}

func canRetryEnvironment(run *bookkeeping.StageRun, o *bookkeeping.Outcome, result *runner.Result) bool {
	return !run.EnvRetried && !run.Detached && o.Effect == "" && o.Recorded == nil && result.Wrote == ""
}

func executionStop(x Execution, err error) bookkeeping.Step {
	r := x.Result
	switch {
	case r.Mutated != "" || r.ExitCode == runner.ExitConfigMutated:
		return loopError("config-mutated")
	case r.Refused != "" || r.Class == runner.ClassRefused:
		return dispatchFailed("retry-refused")
	case r.Canceled || slices.ContainsFunc(r.Attempts, func(a runner.Attempt) bool { return a.GroupAlive }):
		return dispatchFailed("stage-interrupted")
	case r.Wrote != "" && (r.Quota != nil || r.Wait != nil):
		return dispatchFailed("retry-refused")
	case r.ExitCode == runner.ExitGaveUp && r.Wait != nil:
		return loopStop(fmt.Sprintf("action=wait reason=%s retry_after_s=%d", r.Wait.Reason, r.Wait.RetryAfter))
	case r.Quota != nil:
		return loopStop(fmt.Sprintf("action=wait reason=provider-quota retry_after_s=%d", r.Quota.Seconds))
	case r.ExitCode == runner.ExitTimeout:
		return dispatchFailed("timeout")
	case err != nil || r.ExitCode != 0:
		var stop *prompt.Stop
		if errors.As(err, &stop) {
			return loopError(stop.Reason)
		}
		return dispatchFailed("runner-failed")
	default:
		return bookkeeping.Step{}
	}
}

func bindExecution(run *bookkeeping.StageRun, x Execution) {
	run.Message, run.ID = x.Message, x.Dispatch.ID
	run.QARun, run.StampRecord = x.QARun, x.StampRecord
	run.Dispatch = nil
	if x.Request.ResultContext != "" {
		run.Dispatch = &bookkeeping.Dispatch{ID: run.ID, Head: x.Dispatch.SHA, Epoch: x.Dispatch.Epoch, Context: x.Request.ResultContext}
	}
	duration := int(x.Result.Elapsed / time.Second)
	run.DurationS = &duration
	run.Tokens, run.ToolUses, run.Model = nil, nil, ""
	// Execute recorded every earlier attempt as stage_attempt. Only the
	// final attempt belongs on post_stage, including unknown counters.
	if n := len(x.Result.Attempts); n > 0 {
		a := &x.Result.Attempts[n-1]
		run.Model = a.Model
		if a.Usage.Tokens != nil {
			count := int(*a.Usage.Tokens)
			run.Tokens = &count
		}
		if a.Usage.ToolUses != nil {
			count := int(*a.Usage.ToolUses)
			run.ToolUses = &count
		}
	}
}

// A draft wait has no lease. Take one and repeat the decision before making
// the ready write; a stale wait must not start CI on a different head.
func (f *foreground) draft(ctx context.Context, a router.Action) bookkeeping.Step {
	if s := f.acquire(ctx, a.Issue); s.Kind != "" {
		return s
	}
	if s := f.admit(ctx, a.Issue, a.PR); s.Kind != "" {
		return s
	}
	if s, ok := f.keeper.ResumeRound(ctx, a.PR, a.Issue, true); ok {
		return f.advance(ctx, s)
	}
	if s := f.observe(ctx, f.keeper.RedCheckOwed(ctx, a.PR, a.Issue)); s.Kind != bookkeeping.StepNext {
		return s
	}
	if s := f.observe(ctx, f.keeper.TestBudget(ctx, a.PR, a.Issue)); s.Kind != bookkeeping.StepNext {
		return f.advance(ctx, s)
	}
	state, err := f.e.Collect(ctx, a.Issue)
	if err != nil {
		return f.readFailure(ctx, err)
	}
	ready := slices.ContainsFunc(state.PRs, func(p router.PR) bool {
		return p.N == a.PR && p.Issue == a.Issue && !p.Owner && p.Stage == router.PRReady
	})
	if !ready {
		return loopNext()
	}
	if s := f.beforeWrite(ctx, a.Issue); s.Kind != "" {
		return s
	}
	args := []string{strconv.Itoa(a.PR)}
	if _, err := f.e.Gate.Do(ctx, "ready-pr", args, nil); err != nil {
		return loopError("ready-pr-failed")
	}
	out, err := f.e.Gate.Do(ctx, "pr-is-draft", args, nil)
	if err == nil {
		return loopError("ready-pr-failed")
	}
	if provider.ExitCode(err) != 1 || strings.TrimSpace(string(out)) != "ready" {
		return loopError("draft-unverified")
	}
	// Re-collect on the ready PR: this also honors disabled, conditional and
	// already stamped QA rather than dispatching it unconditionally.
	state, err = f.e.Collect(ctx, a.Issue)
	if err != nil {
		return f.readFailure(ctx, err)
	}
	for _, p := range state.PRs {
		if p.N == a.PR && p.Issue == a.Issue && !p.Owner && p.Stage == router.StageQA {
			return f.advance(ctx, f.runStage(ctx, prompt.Request{Role: router.StageQA, PR: a.PR, Issue: a.Issue}, nil))
		}
	}
	return loopNext()
}

func (f *foreground) beforeQA(ctx context.Context, d Decisions, req *prompt.Request, run *bookkeeping.StageRun) bookkeeping.Step {
	req.Worktree = f.e.Dir
	req.QA = &prompt.QAPolicy{ReadyGateLocal: d.ReadyGate == "qa-local", CIParallel: d.ParallelCI, QueueCandidate: d.QueueCI == "candidate"}
	args := []string{strconv.Itoa(req.PR)}
	if _, err := f.e.Gate.Do(ctx, "pr-mergeable", args, nil); provider.ExitCode(err) == 1 {
		files, err := f.e.Gate.Do(ctx, "conflict-files", args, nil)
		if err != nil || len(strings.TrimSpace(string(files))) != 0 {
			sync, err := f.e.Landing.Apply(ctx, []landing.PlannedWrite{{Kind: landing.WriteSync, PR: req.PR}})
			if err != nil || len(sync) != 1 || sync[0].Err != nil {
				return loopError("conflict-check-unverified")
			}
		}
		return f.wait(ctx, router.Action{Kind: router.Wait, Reason: "base-synced", PR: req.PR, Issue: req.Issue})
	}
	if decisionKey(f.e.Config, "verify.qa_mode") != "ci" {
		return bookkeeping.Step{}
	}
	if d.Draft {
		out, err := f.e.Gate.Do(ctx, "pr-is-draft", args, nil)
		switch {
		case err == nil && strings.TrimSpace(string(out)) == "draft":
			if !req.QA.ReadyGateLocal && !req.QA.QueueCandidate {
				return loopNext()
			}
			run.QABeforeCI = true
			return bookkeeping.Step{}
		case provider.ExitCode(err) != 1 || strings.TrimSpace(string(out)) != "ready":
			return loopError("draft-unverified")
		}
	}
	if req.QA.QueueCandidate {
		run.QABeforeCI = true
		return bookkeeping.Step{}
	}
	ci, err := f.e.ciRun(ctx, d.QueueCI)
	if err != nil || ci == nil {
		return loopError("state-unavailable")
	}
	w, err := ci.Wait(req.PR, req.Issue, run.Head)
	if err != nil {
		return loopError("state-unavailable")
	}
	if d.ParallelCI && (w == nil || w.Gate != "qa-pending") {
		return bookkeeping.Step{}
	}
	f.stage(ctx, "ci", req.Issue, req.PR)
	_, err = f.e.Gate.Do(ctx, "pr-checks-required", args, nil)
	switch {
	case err == nil:
	case provider.ExitCode(err) == 1 && strings.Contains(err.Error(), "pr-checks-required: failed:"):
		run.CIRed = true
	case provider.ExitCode(err) == 7:
		return f.readFailure(ctx, err)
	default:
		unread := provider.ExitCode(err) != 2 || strings.Contains(err.Error(), "pr-checks-required: unread:")
		if unread && f.opt.Issue > 0 {
			return f.wait(ctx, router.Action{Kind: router.Wait, Reason: router.WaitCI, CheckState: "unread", PR: run.PR, Issue: run.Issue})
		}
		var checks string
		if unread {
			fmt.Fprintf(f.opt.Stdout, "warn reason=checks-unread pr=%d issue=%d\n", run.PR, run.Issue)
		} else {
			checks = f.retry.missingOnHead(err.Error(), run.Head)
		}
		gate := "qa"
		if d.ParallelCI {
			gate = "qa-pending"
		}
		return f.parkQA(ctx, *run, gate, checks)
	}
	f.retry.missing = missingCheck{}
	if err := ci.Clear(req.PR, req.Issue, run.Head); err != nil {
		return loopError("state-unavailable")
	}
	req.RequiredCIRed = &run.CIRed
	return bookkeeping.Step{}
}

func (f *foreground) parkQA(ctx context.Context, run bookkeeping.StageRun, gate, checks string) bookkeeping.Step {
	ci, err := f.e.ciRun(ctx, "pr")
	if err != nil || ci == nil || !landing.ValidHead(run.Head) || ci.Park(run.PR, run.Issue, run.Head, gate) != nil {
		return loopError("state-unavailable")
	}
	a := router.Action{Kind: router.Wait, Reason: router.WaitCIPending, PR: run.PR, Issue: run.Issue}
	if checks != "" {
		a.CheckState, a.CheckHead, a.Checks = "missing", run.Head, checks
	}
	if f.opt.Issue > 0 && f.qaPending[router.CIHead{PR: run.PR, Head: run.Head}] >= 2 {
		return loopStop(a.String())
	}
	return f.wait(ctx, a)
}

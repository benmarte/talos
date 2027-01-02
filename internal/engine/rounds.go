package engine

import (
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/benmarte/talos/internal/lanes"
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
	// The validator and the first PM prompt read the linked CI evidence from the
	// issue body routing already read (#1762); the PM's other shapes are gated
	// out in the prompt package.
	if a.Stage == router.StageValidator || a.Stage == router.StagePM {
		if body, ok := result.Evidence.Bodies[a.Issue]; ok {
			req.IssueText = []byte(body)
		}
	}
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
		case bookkeeping.StepRound, bookkeeping.StepRetryQA:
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
			if s.Kind == bookkeeping.StepRetryQA {
				if started := f.observe(ctx, f.keeper.StartRetryQA(ctx, r)); started.Kind != bookkeeping.StepNext {
					return started
				}
				f.reviews = nil
				req := prompt.Request{Role: router.StageQA, Issue: r.Issue, PR: r.PR}
				req.Dispatch.SHA = r.Head
				s = f.runStage(ctx, req, r)
				continue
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
			if s.Kind == bookkeeping.StepDevelop && r.CI {
				if held := f.redraft(ctx, r); held.Kind != "" {
					return held
				}
			}
			req := prompt.Request{Issue: r.Issue, PR: r.PR, Role: s.Role}
			if s.Kind == bookkeeping.StepDevelop {
				req.Shape, req.Prior = prompt.FixRound, r.Summary
				req.BodyOnly = f.keeper.BodyOnly(r) // #1714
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
	fault  string // the mapping check's refusal slug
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

func (f *foreground) freePRBranch(ctx context.Context, issue, pr int) bookkeeping.Step {
	hold, err := f.e.FreePRBranch(ctx, issue, pr, false)
	if errors.Is(err, lanes.ErrPRBranchUnread) {
		if provider.ExitCode(err) == landing.ExitRateLimited || ctx.Err() != nil {
			return f.readFailure(ctx, err)
		}
		fmt.Fprintf(f.opt.Stderr, "warn reason=pr-branch-unread pr=%d\n", pr)
		return bookkeeping.Step{}
	}
	if err != nil {
		return loopError(fmt.Sprintf("worktree-unavailable role=developer pr=%d", pr))
	}
	switch hold.State {
	case "free":
	case "freed":
		fmt.Fprintf(f.opt.Stderr, "pr-branch state=freed path=%s\n", driverLine(hold.Path))
	case "held":
		return loopError(fmt.Sprintf("worktree-unavailable role=developer pr=%d why=%s path=%s", pr, hold.Why, driverLine(hold.Path)))
	default:
		return loopError("state-unavailable")
	}
	return bookkeeping.Step{}
}

func (f *foreground) openMappedRound(ctx context.Context, r *bookkeeping.Round) bookkeeping.Step {
	var previous *mappingRepair
	for {
		if r.Resumed && r.Head != "" {
			head, s := f.head(ctx, r.PR)
			if s.Kind != "" {
				return s
			}
			if head != r.Head {
				return dispatchFailed("head-moved")
			}
		}
		// Check before spending a fix attempt or lifting the block, not
		// only when the developer is about to check out the branch.
		if len(r.Batch) == 0 {
			if s := f.freePRBranch(ctx, r.Issue, r.PR); s.Kind != "" {
				return s
			}
		}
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
			return f.parkUnchangedRepair(ctx, r, repair)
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

// parkUnchangedRepair: a PM repair that left the spec as it was parks the
// issue like any unusable spec, labelled and explained, instead of ending the
// run with the issue still queued (#1726). A targeted run keeps its line.
func (f *foreground) parkUnchangedRepair(ctx context.Context, r *bookkeeping.Round, repair mappingRepair) bookkeeping.Step {
	park := repair.result
	park.Action = router.Action{Kind: router.Wait, Reason: router.WaitSpecFault, Issue: r.Issue, Fault: repair.fault}
	s := f.parkSpec(ctx, park)
	switch {
	case f.opt.Issue != 0 && s.Kind == bookkeeping.StepStop && s.Exit == 0 && strings.HasPrefix(s.Line, "reason="+router.WaitSpecFault):
		return loopStop(fmt.Sprintf("reason=spec-unusable issue=%d pr=%d", r.Issue, r.PR))
	case s.Kind == bookkeeping.StepNext:
		f.hold(r.Issue, true, router.WaitSpecFault)
	}
	return s
}

// ownerHeld keeps a pull request whose developer stopped on it for a decision
// (#1766) from every other stage, the ready step and the merge, whatever its
// labels say: the developer round from the owner's reply, or the owner wait.
func (f *foreground) ownerHeld(ctx context.Context, pr, issue int) bookkeeping.Step {
	s, held := f.keeper.OwnerHold(ctx, pr, issue)
	if held == "" {
		return bookkeeping.Step{}
	}
	if s = f.observe(ctx, s); s.Kind != bookkeeping.StepNext {
		return s
	}
	if f.hold(issue, true, held) {
		return loopNext()
	}
	return f.wait(ctx, router.Action{Kind: router.Wait, Reason: router.WaitOwner, Issue: issue, PR: pr, On: "pr", Hint: held})
}

// RedCheckOwed keeps its marker when verification could not start. After
// a sleep return to routing rather than continuing with the pre-wait head.
func (f *foreground) redOwed(ctx context.Context, pr, issue int) bookkeeping.Step {
	s := f.observe(ctx, f.keeper.RedCheckOwed(ctx, pr, issue))
	if s.Kind == bookkeeping.StepNext {
		return bookkeeping.Step{}
	}
	if s.Kind == bookkeeping.StepStop && s.Exit == 0 && s.Line == verifySlotWait && f.opt.WaitRetry {
		return f.wait(ctx, router.Action{Kind: router.Wait, Reason: "verify-slot", PR: pr, Issue: issue, RetryAfter: 60})
	}
	return s
}

func (f *foreground) runStage(ctx context.Context, req prompt.Request, round *bookkeeping.Round) bookkeeping.Step {
	if s := f.beforeWrite(ctx, req.Issue); s.Kind != "" {
		return s
	}
	if req.Shape == "" {
		req.Shape = prompt.First
	}
	if s := f.checkOpen(ctx, req.Issue, req.PR); s.Kind != "" {
		return s
	}
	f.role = req.Role
	d, err := f.e.Decisions(ctx, req.Issue)
	if err != nil {
		return loopError("draft-resolve-failed")
	}
	req.Draft = d.Draft
	run := bookkeeping.StageRun{Role: req.Role, Issue: req.Issue, PR: req.PR, Draft: d.Draft,
		Targeted: f.opt.Issue != 0, Detached: f.detached, SlotState: "none"}
	var retry *bookkeeping.Round
	if req.Role == router.StageQA && round != nil && round.RetrySource != "" {
		retry = round
		run.OwnerRetry = round.RetrySource == "owner"
		round = nil // neither a batch review nor a developer fix
	}
	if req.Role != router.StageDocs {
		d := deferredStage{issue: req.Issue, role: req.Role}
		w, err := f.available(ctx, d)
		if err != nil {
			return loopError("config-invalid")
		}
		if w != nil {
			if round != nil && run.Role != router.StageDeveloper {
				run.Head = round.Head
				if run.Head == "" {
					head, s := f.head(ctx, run.PR)
					if s.Kind != "" {
						return s
					}
					run.Head = head
				}
				if s := f.saveBatch(ctx, &run, round); s.Kind != "" {
					return s
				}
			}
			return f.deferProvider(ctx, d, w)
		}
	}
	if err := f.e.DispatchBudget(ctx, req.Issue); err != nil {
		return executionStop(Execution{Request: req}, err)
	}
	if req.Role != router.StageDocs {
		f.keeper.LiftDecision(ctx, req.Issue, req.PR) // a verified owner unblock ends a stale hold
	}
	if req.Shape == prompt.SpecRepair {
		// The PM renders against the issue. Keep the PR on run so Done can
		// resume its correction instead of starting another developer.
		req.PR = 0
	}
	if req.PR > 0 {
		if req.Role != router.StageDeveloper && !run.OwnerRetry {
			if s := f.ownerHeld(ctx, req.PR, req.Issue); s.Kind != "" {
				return s
			}
		}
		if s := f.redOwed(ctx, req.PR, req.Issue); s.Kind != "" {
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
		if req.Dispatch.SHA != "" && req.Dispatch.SHA != head {
			return dispatchFailed("head-moved")
		}
		run.Head = head
	}
	if round != nil {
		if round.Head != "" && round.Head != run.Head {
			return dispatchFailed("head-moved")
		}
		run.InBatch, run.Red = req.Role != router.StageDeveloper, round.Red
		run.QAFix = round.Stage == "qa" && !round.Conflict && !round.CI && len(round.Reviewed) == 0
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
		if round == nil {
			return dispatchFailed("result-inputs")
		}
		if s := f.freePRBranch(ctx, req.Issue, req.PR); s.Kind != "" {
			return s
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
		if s := f.beforeWrite(ctx, req.Issue); s.Kind != "" {
			return s
		}
		if _, err := f.e.Gate.Do(ctx, "assign-pr", []string{strconv.Itoa(req.PR)}, nil); err != nil {
			fmt.Fprintf(f.opt.Stderr, "warn reason=assign-pr-failed pr=%d\n", req.PR)
		}
	case router.StageReviewer, router.StageSecurity, router.StageAdversarial:
		req.EmbedChange = req.Shape == prompt.First
		if set, _ := f.e.Config.Has("roles.required_when"); set {
			if _, err := f.e.Gate.RecordRoles(ctx, req.PR, run.Head); err != nil {
				return loopError("roles-record-failed")
			}
		}
	case router.StageQA:
		if retry == nil {
			retry, err = f.keeper.PendingRetryQA(req.Issue, req.PR, run.Head)
			if err != nil {
				return loopError("state-unavailable detail=qa-retry-state")
			}
			if retry != nil {
				if s := f.observe(ctx, f.keeper.StartRetryQA(ctx, retry)); s.Kind != bookkeeping.StepNext {
					return s
				}
				f.reviews = nil
			}
		}
		if s := f.beforeQA(ctx, d, &req, &run); s.Kind != "" {
			return s
		}
		if retry != nil {
			// A timeout replay is still the same dispatch. Only the first
			// runner launch consumes the durable admission.
			ctx = context.WithValue(ctx, qaRetryLaunchKey{}, func(ctx context.Context) error {
				if retry == nil {
					return nil
				}
				if err := f.keeper.DispatchRetryQA(ctx, retry); err != nil {
					return err
				}
				retry = nil
				return nil
			})
		}
	case router.StageDocs:
		if s := f.docs(ctx, &req, run.Head); s.Kind != "" {
			return s
		}
	}
	if reviewOrder(req.Role) != 0 || req.Role == router.StageQA || req.Role == router.StageDocs && req.Shape == prompt.Restamp && envValue(f.e.Env, "TALOS_STAGE_RESULTS") == "1" {
		req.Dispatch.SHA = run.Head
	}
	run.Shape = string(req.Shape)
	return f.executeStage(ctx, req, run, round)
}

type stageLeaseKey struct{}
type qaRetryLaunchKey struct{}

// Preflight can queue the driver's own QA, which has no stage timeout.
// When the lead actually launches, replace that heartbeat with one bounded
// by its resolved timeout plus verification queue time. Parallel siblings
// never start a second heartbeat for the same lease.
func (f *foreground) supervisedStage(ctx context.Context, req prompt.Request, run bookkeeping.StageRun, round *bookkeeping.Round) (Execution, error, bool) {
	stageCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	onResult := func(err error) {
		if err != nil {
			cancel()
		}
	}
	renew := f.leases.StartRenewing(stageCtx, int64(req.Issue), leases.RenewOptions{OnResult: onResult})
	launch := func(timeout time.Duration, waitDir string) {
		fmt.Fprintf(f.opt.Stderr, "talos run: stage-start role=%s issue=%d timeout_s=%d\n", req.Role, req.Issue, timeout/time.Second)
		if timeout <= 0 {
			return
		}
		if renew.Stop() != nil {
			cancel()
			return
		}
		bound := int64(timeout / time.Second)
		opt := leases.RenewOptions{Bound: &bound, OnResult: onResult}
		if waitDir != "" {
			opt.Waited = func() int64 { n, _ := runner.WaitStatus(waitDir); return int64(n) }
		}
		renew = f.leases.StartRenewing(stageCtx, int64(req.Issue), opt)
	}
	x, err := f.executeWithReviews(context.WithValue(stageCtx, stageLeaseKey{}, launch), req, run, round)
	return x, err, renew.Stop() != nil || stageCtx.Err() != nil
}

// A final message is not yet a recorded verdict. Do not discard checkout
// ownership or start another attempt until the verdict or the save is durable.
func (f *foreground) executeStage(ctx context.Context, req prompt.Request, run bookkeeping.StageRun, round *bookkeeping.Round) (next bookkeeping.Step) {
	var pending *Execution
	preserve := func() bookkeeping.Step {
		x := pending
		pending = nil
		if x != nil && x.saveWork(ctx) != nil {
			return workUnsaved(x)
		}
		return bookkeeping.Step{}
	}
	defer func() {
		if s := preserve(); s.Kind != "" {
			next = s
		}
	}()
	timedOut := false
	for {
		if s := f.beforeWrite(ctx, req.Issue); s.Kind != "" {
			return s
		}
		allowed, err := f.e.Lanes.MayMark(ctx, req.Issue)
		if err != nil {
			return loopError("scratch-unavailable")
		}
		f.stage(ctx, req.Role, req.Issue, run.PR)
		x, err, lost := f.supervisedStage(ctx, req, run, round)
		stop := executionStop(x, err)
		if stop.Kind != "" {
			f.classifyFailure(&x)
		}
		if stop.Kind == "" {
			// Execute owns preservation on unsuccessful exits.
			pending = &x
		}
		if x.unsaved {
			return stop
		}
		if markErr := f.e.Lanes.MarkStage(context.WithoutCancel(ctx), req.Issue, allowed); markErr != nil {
			return loopError("scratch-unavailable")
		}
		if ctx.Err() != nil {
			return f.stopped(ctx)
		}
		if lost {
			return loopError("lease-lost issue=" + strconv.Itoa(req.Issue))
		}
		if stop.Kind != "" {
			f.reviews = nil
			if errors.Is(err, errRouteAgain) {
				f.retry.again = true
				return loopNext()
			}
			if !timedOut && supervisorTimeout(&x.Result) {
				timedOut = true
				if s := f.resumeInterrupted(ctx, &run, &x, false); s.Kind != "" {
					return s
				}
				fmt.Fprintf(f.opt.Stdout, "warn reason=stage-timeout-retry role=%s issue=%d\n", req.Role, req.Issue)
				continue
			}
			if stop.Kind == bookkeeping.StepStop && stop.Exit == 0 {
				if stop.Line == verifySlotWait {
					if !f.opt.WaitRetry {
						return stop
					}
					return f.wait(ctx, router.Action{Kind: router.Wait, Reason: "verify-slot", PR: run.PR, Issue: run.Issue, RetryAfter: 60})
				}
				if run.InBatch && round != nil {
					if s := f.saveBatch(ctx, &run, round); s.Kind != "" {
						return s
					}
				}
				if w := x.Result.Wait; w != nil && isProviderWait(w.Reason) {
					return f.deferProvider(ctx, deferredStage{issue: run.Issue, role: run.Role, restamp: req.Shape == prompt.Restamp}, w)
				}
				// Reconcile an already-opened PR even when the operator has
				// not opted into sleeping, or a free account can take other work.
				if x.Result.Quota != nil && len(x.Result.Attempts) > 0 && run.Role == router.StageDeveloper && (run.PR == 0 || f.replayHere(&x)) {
					if s := f.resumeInterrupted(ctx, &run, &x, true); s.Kind != "" {
						return s
					}
					if f.replayHere(&x) {
						continue
					}
				}
				if x.Result.Quota != nil && f.opt.Issue == 0 && (x.Result.Quota.Model != "" || decisionKey(f.e.Config, "admission.provider_slots") != "") {
					d := deferredStage{issue: run.Issue, role: run.Role, restamp: req.Shape == prompt.Restamp}
					w, err := f.available(ctx, d)
					if err != nil {
						return loopError("config-invalid")
					}
					if w != nil {
						return f.deferProvider(ctx, d, w)
					}
				}
				if f.opt.WaitRetry {
					f.retry.ran = false
					return f.providerRetry(ctx, &x, &run, err, stop)
				}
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
			if a, ok := stageWait(&run, &o, &x.Result, s); ok && f.opt.WaitRetry {
				if held := preserve(); held.Kind != "" {
					return held
				}
				f.retry.ran = false
				return f.wait(ctx, a)
			}
			return s
		}
		if o.Retry {
			if !canRetryEnvironment(&run, &o, &x.Result) {
				return dispatchFailed("environment")
			}
			if s := preserve(); s.Kind != "" {
				return s
			}
			if s := f.checkOpen(ctx, run.Issue, run.PR); s.Kind != "" {
				return s
			}
			f.reviews = nil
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
		f.showDecision(r)
		s := f.observe(ctx, f.keeper.Settle(recordCtx, run, o, r))
		f.refreshMap(ctx, nil)
		s = f.parkedWithDecision(run.Issue, r, s)
		if f.opt.WaitRetry && s.Kind == bookkeeping.StepStop && s.Exit == 0 && s.Line == verifySlotWait && run.Role == router.StageDeveloper && run.PR == 0 && o.Verdict == "PR_OPENED" {
			return f.wait(ctx, router.Action{Kind: router.Wait, Reason: "verify-slot", PR: o.PR, Issue: run.Issue, RetryAfter: 60})
		}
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

// A timeout reported by an agent is not proof that the supervisor killed
// the group or that the runner's write guard allowed a second dispatch.
func supervisorTimeout(r *runner.Result) bool {
	if r.ExitCode != runner.ExitTimeout || r.Wrote != "" || r.Refused != "" || r.Class == runner.ClassRefused || r.Canceled ||
		r.Mutated != "" || r.Wait != nil || r.Quota != nil || len(r.Attempts) == 0 {
		return false
	}
	last := &r.Attempts[len(r.Attempts)-1]
	return last.Launched && last.TimedOut && last.ExitCode == runner.ExitTimeout &&
		!slices.ContainsFunc(r.Attempts, func(a runner.Attempt) bool { return a.GroupAlive || a.Canceled })
}

var errRouteAgain = errors.New("dispatch inputs changed while waiting")

type replaySnapshot struct {
	open, blocked, owner bool
	head, spec           string
	issueBlock, prBlock  string
}

func replayIssue(data []byte, issue int) (replaySnapshot, error) {
	var doc struct {
		Number *int
		Labels []sweepLabel
	}
	open, err := issueIsOpen(data)
	if err != nil || json.Unmarshal(data, &doc) != nil || doc.Number != nil && *doc.Number != issue || doc.Labels == nil {
		return replaySnapshot{}, errors.New("unreadable issue")
	}
	state := replaySnapshot{open: open}
	for _, label := range doc.Labels {
		if strings.TrimSpace(string(label)) == "" || strings.ContainsAny(string(label), "\x00\r\n") {
			return replaySnapshot{}, errors.New("unreadable issue label")
		}
		switch label {
		case bookkeeping.LabelBlocked:
			state.blocked, state.issueBlock = true, bookkeeping.LabelBlocked
		case bookkeeping.LabelNeedsOwner:
			state.blocked, state.owner = true, true
		}
	}
	return state, nil
}

func (e *Engine) replayState(ctx context.Context, issue, pr int) (replaySnapshot, error) {
	n := strconv.Itoa(issue)
	data, err := e.Gate.Do(ctx, "view-issue", []string{n}, nil)
	if err != nil {
		return replaySnapshot{}, err
	}
	state, err := replayIssue(data, issue)
	if err != nil || !state.open || state.owner {
		return state, err
	}
	if pr > 0 {
		p := strconv.Itoa(pr)
		raw, err := e.Gate.Do(ctx, "pr-state", []string{p, "--labels"}, nil)
		if err != nil {
			return replaySnapshot{}, err
		}
		status, labels, _ := strings.Cut(strings.TrimRight(string(raw), "\n"), "\n")
		switch status {
		case "open":
		case "closed", "merged":
			state.open = false
			return state, nil
		default:
			return replaySnapshot{}, errors.New("unreadable PR")
		}
		if labels != "" {
			for label := range strings.SplitSeq(labels, "\n") {
				if strings.TrimSpace(label) == "" || strings.ContainsAny(label, "\x00\r") {
					return replaySnapshot{}, errors.New("unreadable PR label")
				}
				switch label {
				case bookkeeping.LabelBlocked:
					state.blocked, state.prBlock = true, bookkeeping.LabelBlocked
				case bookkeeping.LabelNeedsOwner:
					state.blocked, state.owner = true, true
					return state, nil
				}
			}
		}
		head, err := e.Gate.Do(ctx, "pr-head", []string{p}, nil)
		if err != nil {
			return replaySnapshot{}, err
		}
		state.head = strings.TrimRight(string(head), "\n")
		if !landing.ValidHead(state.head) {
			return replaySnapshot{}, errors.New("unreadable PR head")
		}
	}
	doc, err := e.Gate.Do(ctx, "view-issue", []string{n, "--spec"}, nil)
	if err != nil {
		return replaySnapshot{}, err
	}
	state.spec, err = checkedSpec(issue, doc)
	return state, err
}

// A first developer may have opened a PR before losing its report. Two
// candidates are never evidence that either belongs to this dispatch.
func (f *foreground) interruptedState(ctx context.Context, run *bookkeeping.StageRun, remaining *int) (replaySnapshot, int, bookkeeping.Step) {
	for tries := 0; ; tries++ {
		got, err := f.e.replayState(ctx, run.Issue, run.PR)
		pr := 0
		if err == nil && got.open && !got.blocked && run.Role == router.StageDeveloper && run.PR == 0 {
			if !run.OpenKnown {
				return replaySnapshot{}, 0, loopError("state-unavailable")
			}
			// Unlike the boolean OpenPRs probe, retain a rate-limit response
			// here: its reset counts against the provider's own wait.
			var rows []byte
			rows, err = f.e.Gate.Do(ctx, "find-pr", []string{strconv.Itoa(run.Issue), "open"}, nil)
			if err == nil {
				for line := range bytes.Lines(rows) {
					if len(bytes.TrimSpace(line)) == 0 {
						continue
					}
					var entry struct{ Number json.Number }
					if json.Unmarshal(line, &entry) != nil {
						err = errors.New("open PRs unknown")
						break
					}
					n, parseErr := router.ParseIssue(entry.Number.String())
					if parseErr != nil {
						err = parseErr
						break
					}
					if pr != 0 || len(run.OpenBefore) != 0 {
						return replaySnapshot{}, 0, loopError("state-unavailable")
					}
					pr = n
				}
			}
		}
		if err == nil {
			return got, pr, bookkeeping.Step{}
		}
		if s := f.stopped(ctx); s.Kind != "" {
			return replaySnapshot{}, 0, s
		}
		if remaining == nil {
			return replaySnapshot{}, 0, loopError("state-unavailable")
		}
		if tries == 5 {
			return replaySnapshot{}, 0, loopError("quota-resume-unread issue=" + strconv.Itoa(run.Issue))
		}
		seconds := 30 << tries
		if r, failure := f.e.nextFailure(ctx, err); failure == nil && r.Action.Reason == router.WaitRateLimited && r.Action.RetryAfter > 0 {
			seconds = r.Action.RetryAfter
		}
		*remaining = max(1, *remaining-seconds)
		fmt.Fprintf(f.opt.Stderr, "wait-retry sleep=%d reason=quota-resume-unread attempt=%d\n", seconds, tries+1)
		if retrySleep(ctx, f.e.Env, seconds, func() bool { return f.driver != nil && f.driver.StopPending() }) != nil {
			return replaySnapshot{}, 0, f.stopped(ctx)
		}
	}
}

func (f *foreground) replayHere(x *Execution) bool {
	return f.opt.WaitRetry && (f.opt.Issue > 0 || x.Result.Quota.Model == "" && decisionKey(f.e.Config, "admission.provider_slots") == "")
}

// The developer may have pushed a partial fix before hitting quota. It
// must be the checkout's exact local tip, a descendant of the reviewed
// commit, and unchanged across the wait. Never replay a spec correction
// against another head, or treat a third party's update as our work.
func (f *foreground) partialFix(ctx context.Context, run *bookkeeping.StageRun, x *Execution, head string) bool {
	if run.Fix != nil || run.Role != router.StageDeveloper || x.Request.Shape != prompt.FixRound || x.interruptedHead != head || !landing.ValidHead(head) {
		return false
	}
	ok, err := NewRepository(f.e.Dir, f.e.Env).IsAncestor(ctx, run.Head, head)
	return err == nil && ok
}

// Keep the existing round and its charge across a proven non-writing
// interruption. A nonempty Step always leaves dispatch, even StepNext.
func (f *foreground) resumeInterrupted(ctx context.Context, run *bookkeeping.StageRun, x *Execution, quota bool) (step bookkeeping.Step) {
	if s := f.beforeWrite(ctx, run.Issue); s.Kind != "" {
		return s
	}
	wait, cancel := context.WithCancel(ctx)
	defer cancel()
	renew := f.leases.StartRenewing(wait, int64(run.Issue), leases.RenewOptions{OnResult: func(err error) {
		if err != nil {
			cancel()
		}
	}})
	defer func() {
		if renew.Stop() != nil || wait.Err() != nil && ctx.Err() == nil {
			step = loopError("lease-lost issue=" + strconv.Itoa(run.Issue))
		}
	}()
	var remaining *int
	if quota && f.replayHere(x) {
		seconds := x.Result.Quota.Seconds
		remaining = &seconds
	}
	initial, pr, s := f.interruptedState(wait, run, remaining)
	if s.Kind != "" {
		return s
	}
	current := initial
	if quota && pr == 0 {
		if remaining == nil {
			return bookkeeping.Step{}
		}
		last := x.Result.Attempts[len(x.Result.Attempts)-1]
		q := x.Result.Quota
		a := router.Action{Kind: router.Wait, Reason: "provider-quota", Account: last.Account, Model: q.Model, RetryAfter: *remaining}
		if a.Model != "" {
			a.Account = "model:" + a.Account + ":" + a.Model
		}
		if q.Read {
			f.retry.quota = 0
		} else {
			f.retry.quota++
		}
		if s := f.sleepForRetry(wait, a, run.Issue, false, false); s.Kind != "" {
			return s
		}
		if s := f.beforeWrite(wait, run.Issue); s.Kind != "" {
			return s
		}
		current, pr, s = f.interruptedState(wait, run, remaining)
		if s.Kind != "" {
			return s
		}
		if current != initial || pr != 0 {
			f.retry.blocks, f.retry.observed = nil, true
			f.retry.again = true
			return loopNext()
		}
	}
	if !current.open {
		return loopStop("reason=issue-closed issue=" + strconv.Itoa(run.Issue))
	}
	if current.blocked {
		reason := "reason=blocked issue=" + strconv.Itoa(run.Issue)
		if run.PR != 0 {
			reason += " pr=" + strconv.Itoa(run.PR)
		}
		return loopStop(reason)
	}
	if run.Head != "" && current.head != run.Head && !(quota && f.partialFix(wait, run, x, current.head)) || run.Fix != nil && current.spec != run.Fix.Key {
		f.retry.again = true
		return loopNext()
	}
	if s := f.beforeWrite(wait, run.Issue); s.Kind != "" {
		return s
	}
	if pr != 0 {
		// Done gives back the lease. Do not let a renewal race that release.
		if renew.Stop() != nil || wait.Err() != nil {
			return loopError("lease-lost issue=" + strconv.Itoa(run.Issue))
		}
		bindExecution(run, *x)
		if decisionKey(f.e.Config, "design.approval") == "owner" && run.StampRecord == nil {
			return dispatchFailed("result-inputs")
		}
		if quota {
			run.Message = fmt.Appendf(nil, "PR #%d is open; the provider usage limit ended the stage before its report.\n", pr)
		} else {
			run.Message = fmt.Appendf(nil, "PR #%d opened before the stage timeout.\n", pr)
		}
		o := bookkeeping.Outcome{Verdict: "PR_OPENED", PR: pr, Message: run.Message}
		recordCtx := WithExecution(ctx, *x)
		r := f.keeper.Record(recordCtx, *run, o)
		if len(r.Held) != 0 || len(f.keeper.Held()) != 0 {
			return loopError("write-unverified")
		}
		if !r.OK || r.Next == "" {
			return dispatchFailed("decision-write")
		}
		f.retry.ran = true
		return f.observe(ctx, f.keeper.Settle(recordCtx, *run, o, r))
	}
	if run.PR > 0 && run.Role == router.StageDeveloper {
		return f.freePRBranch(wait, run.Issue, run.PR)
	}
	return bookkeeping.Step{}
}

const verifySlotWait = "action=wait reason=verify-slot retry_after_s=60"

func stageWait(run *bookkeeping.StageRun, o *bookkeeping.Outcome, result *runner.Result, s bookkeeping.Step) (router.Action, bool) {
	var a router.Action
	if s.Kind != bookkeeping.StepStop || s.Exit != 0 || o.Verdict != "BLOCKED" || o.Recorded != nil || o.Effect != "" || result.Wrote != "" {
		return a, false
	}
	a = router.Action{Kind: router.Wait, Issue: run.Issue, PR: run.PR}
	if s.Line == verifySlotWait && (bookkeeping.SlotEnding(o.Message) != "" || run.SlotState == "waiting" || run.SlotState == "ready" || run.SlotState == "timeout" || run.SlotState == "stop") {
		a.Reason, a.RetryAfter = "verify-slot", 60
		return a, true
	}
	if _, ok := bookkeeping.RateMarker(o.Message); ok {
		if raw, ok := strings.CutPrefix(s.Line, "action=wait reason=rate-limited retry_after_s="); ok {
			if seconds, err := strconv.Atoi(raw); err == nil && seconds > 0 {
				a.Reason, a.RetryAfter = router.WaitRateLimited, seconds
				return a, true
			}
		}
	}
	return router.Action{}, false
}

func workUnsaved(x *Execution) bookkeeping.Step {
	reason := "work-unsaved issue=" + strconv.Itoa(x.Request.Issue)
	if x.work != nil {
		reason += " path=" + driverLine(x.work.Dir())
	}
	return loopError(reason)
}

// turnLimitReason is the failure of a stage whose last attempt ran out of
// turns: the reported count and the configured limit, each left out or
// "unknown" when the runner did not say, never copied from the other.
func turnLimitReason(r runner.Result) (string, bool) {
	if len(r.Attempts) == 0 {
		return "", false
	}
	a := r.Attempts[len(r.Attempts)-1]
	if a.Detail != "turn-limit" || a.Class != runner.ClassTask {
		return "", false
	}
	reason := fmt.Sprintf("turn-limit rc=%d runner=%s", r.ExitCode, a.Runner)
	if a.Model != "" {
		reason += " model=" + a.Model
	}
	turns := "unknown"
	if a.Turns != nil {
		turns = strconv.FormatInt(*a.Turns, 10)
	}
	reason += fmt.Sprintf(" attempt=%d elapsed_s=%d turns=%s", a.Index, int64(a.Elapsed/time.Second), turns)
	if a.TurnLimit != nil {
		reason += fmt.Sprintf(" limit=%d", *a.TurnLimit)
	}
	return reason, true
}

// turnLimitFacts keeps the key=value words of a turn-limit failure that the
// handoff may show; the last-failed path and the ref are left out.
func turnLimitFacts(failure string) string {
	var facts []string
	for _, word := range strings.Fields(failure) {
		key, _, _ := strings.Cut(word, "=")
		if slices.Contains([]string{"rc", "runner", "model", "attempt", "elapsed_s", "turns", "limit"}, key) {
			facts = append(facts, word)
		}
	}
	return strings.Join(facts, " ")
}

func executionStop(x Execution, err error) bookkeeping.Step {
	r := x.Result
	switch {
	case x.unsaved:
		return workUnsaved(&x)
	case r.Mutated != "" || r.ExitCode == runner.ExitConfigMutated:
		reason := fmt.Sprintf("config-mutated role=%s file=%s", x.Request.Role, driverLine(r.Mutated))
		if x.keptRef != "" {
			reason += " ref=" + x.keptRef
		}
		return loopError(reason)
	case (r.ExitCode == runner.ExitUnavailable || r.ExitCode == runner.ExitProvider) && (r.Quota == nil || r.Refused != "" || r.Class == runner.ClassRefused):
		return loopError(fmt.Sprintf("provider-failed rc=%d role=%s", r.ExitCode, x.Request.Role))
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
		return dispatchFailed("agent-failed rc=124")
	case err != nil || r.ExitCode != 0:
		var stop *prompt.Stop
		if errors.As(err, &stop) {
			if stop.Reason == "verify-slot" && r.ExitCode == runner.ExitGaveUp && r.Wrote == "" {
				return loopStop(verifySlotWait)
			}
			return loopError(stop.Reason)
		}
		if r.ExitCode != 0 {
			reason := fmt.Sprintf("agent-failed rc=%d", r.ExitCode)
			limit, limited := turnLimitReason(r)
			if limited {
				reason = limit
			}
			if r.FailedOutput != "" {
				reason += " " + driverLine(r.FailedOutput)
			}
			if limited && x.saved.State == lanes.SaveDone && x.saved.Ref != "" {
				reason += " ref=" + driverLine(x.saved.Ref)
			}
			return dispatchFailed(reason)
		}
		return dispatchFailed("runner-failed")
	default:
		return bookkeeping.Step{}
	}
}

func bindExecution(run *bookkeeping.StageRun, x Execution) {
	run.SlotState = "none"
	if x.slotState != "" {
		run.SlotState = x.slotState
	}
	run.Message, run.ID = x.Message, x.Dispatch.ID
	run.QARun, run.StampRecord = x.QARun, x.StampRecord
	run.QARunDriver = x.QARunDriver
	run.QARunFailed = x.Request.QARunStatus != nil && *x.Request.QARunStatus != 0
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
	if s := f.ownerHeld(ctx, a.PR, a.Issue); s.Kind != "" {
		return f.advance(ctx, s)
	}
	if s, ok := f.keeper.ResumeRound(ctx, a.PR, a.Issue, true); ok {
		return f.advance(ctx, s)
	}
	if s := f.redOwed(ctx, a.PR, a.Issue); s.Kind != "" {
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
	if s := f.makeReady(ctx, a.Issue, []string{strconv.Itoa(a.PR)}); s.Kind != "" {
		return s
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

func (f *foreground) makeReady(ctx context.Context, issue int, args []string) bookkeeping.Step {
	if s := f.beforeWrite(ctx, issue); s.Kind != "" {
		return s
	}
	if _, err := f.e.Gate.Do(ctx, "ready-pr", args, nil); err != nil {
		return loopError("ready-pr-failed")
	}
	draft, s := f.readDraft(ctx, args)
	if s.Kind != "" {
		return s
	}
	if draft {
		return loopError("ready-pr-failed")
	}
	return bookkeeping.Step{}
}

// pr-is-draft uses both the status and the output to distinguish a ready PR
// from a failed read. A rate limit pauses the whole run, not just this PR.
func (f *foreground) readDraft(ctx context.Context, args []string) (bool, bookkeeping.Step) {
	out, err := f.e.Gate.Do(ctx, "pr-is-draft", args, nil)
	switch code := provider.ExitCode(err); {
	case code == landing.ExitRateLimited:
		return false, f.readFailure(ctx, err)
	case code == 0 && strings.TrimSpace(string(out)) == "draft":
		return true, bookkeeping.Step{}
	case code == 1 && strings.TrimSpace(string(out)) == "ready":
		return false, bookkeeping.Step{}
	default:
		return false, loopError("draft-unverified")
	}
}

func (f *foreground) beforeQA(ctx context.Context, d Decisions, req *prompt.Request, run *bookkeeping.StageRun) bookkeeping.Step {
	req.Worktree = f.e.Dir
	req.QA = &prompt.QAPolicy{ReadyGateLocal: d.ReadyGate == "qa-local", CIParallel: d.ParallelCI, QueueCandidate: d.QueueCI == "candidate"}
	args := []string{strconv.Itoa(req.PR)}
	mergeable, merr := f.e.Gate.Do(ctx, "pr-mergeable", args, nil)
	if code := provider.ExitCode(merr); code != 0 {
		// Only a confirmed CONFLICTING answer is a conflict: any other read
		// failure holds the issue instead of writing its branch (#1765).
		if code != 1 || strings.TrimSpace(string(mergeable)) != "CONFLICTING" {
			return f.holdIssue(req.Issue, false, "conflict-check-unverified", loopError("conflict-check-unverified"))
		}
		files, ferr := f.e.Gate.Do(ctx, "conflict-files", args, nil)
		if ferr != nil || len(strings.TrimSpace(string(files))) == 0 {
			// The conflict is unproven: the conflict-files read cannot answer, so
			// no base sync runs on its guess (#1765).
			return f.holdIssue(req.Issue, false, "conflict-check-unverified", loopError("conflict-check-unverified"))
		}
		head, s := f.head(ctx, req.PR)
		if s.Kind != "" {
			return s
		}
		if run.Head != "" && head != run.Head {
			// The conflict was proven against a head the run did not record: the
			// sync would write a branch this run never reviewed (#1765).
			return dispatchFailed("head-moved")
		}
		sync, err := f.e.Landing.Apply(ctx, []landing.PlannedWrite{{Kind: landing.WriteSync, PR: req.PR}})
		if err != nil || len(sync) != 1 || sync[0].Err != nil {
			// A conflict the mechanical sync cannot resolve: QA fails the PR on
			// it and the developer's merge-base round resolves it. Holding here
			// would only meet the same conflict on every run.
			return bookkeeping.Step{}
		}
		// The synced head runs CI again: a sibling goes first (#1728).
		if held := f.holdIssue(req.Issue, false, "base-synced", bookkeeping.Step{}); held.Kind != "" {
			return held
		}
		return f.wait(ctx, router.Action{Kind: router.Wait, Reason: "base-synced", PR: req.PR, Issue: req.Issue})
	}
	if d.Draft {
		draft, s := f.readDraft(ctx, args)
		if s.Kind != "" {
			return s
		}
		if draft {
			if req.QA.ReadyGateLocal || req.QA.QueueCandidate {
				run.QABeforeCI = true
				return bookkeeping.Step{}
			}
			if !run.OwnerRetry {
				return loopNext()
			}
			// The authorized PR question is the only hold this retry can
			// cross. Require the same live review and conflict decision as
			// draft(), then run the ordinary CI checks after promotion.
			state, err := f.e.Collect(ctx, req.Issue)
			if err != nil {
				return f.readFailure(ctx, err)
			}
			if !slices.ContainsFunc(state.PRs, func(p router.PR) bool {
				return p.N == req.PR && p.Issue == req.Issue && p.Head == run.Head &&
					p.Stage == router.PRReady && (!p.Owner || p.OwnerOn == "pr")
			}) {
				return loopStop(fmt.Sprintf("reason=qa-retry-draft-not-ready issue=%d pr=%d", req.Issue, req.PR))
			}
			head, s := f.head(ctx, req.PR)
			if s.Kind != "" {
				return s
			}
			if head != run.Head {
				return dispatchFailed("head-moved")
			}
			if s := f.makeReady(ctx, req.Issue, args); s.Kind != "" {
				return s
			}
		}
	}
	if decisionKey(f.e.Config, "verify.qa_mode") != "ci" {
		return bookkeeping.Step{}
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
	// Owner QA has a single authorization. Wait for CI before spending it,
	// even when ordinary QA overlaps CI and may return ci-pending.
	if d.ParallelCI && !run.OwnerRetry && (w == nil || w.Gate != "qa-pending") {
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
	// A CI wait leaves the lane as a restart or a sibling needs it (#1756).
	if s := f.releaseCheckout(ctx, run.Issue, run.PR); s.Kind != "" {
		fmt.Fprintf(f.opt.Stderr, "warn reason=checkout-kept pr=%d detail=%s\n", run.PR, strings.TrimPrefix(s.Line, "reason="))
	}
	ci, err := f.e.ciRun(ctx, "pr")
	if err != nil || ci == nil || !landing.ValidHead(run.Head) || ci.Park(run.PR, run.Issue, run.Head, gate) != nil {
		return loopError("state-unavailable")
	}
	a := router.Action{Kind: router.Wait, Reason: router.WaitCIPending, PR: run.PR, Issue: run.Issue}
	// A QA that followed the developer in this pass parks its own PR: the wait
	// gives up the lease and lane and lets a sibling go first (#1728).
	if f.retry.pr == 0 {
		f.retry.pr = run.PR
	}
	if checks != "" {
		a.CheckState, a.CheckHead, a.Checks = "missing", run.Head, checks
	}
	if f.opt.Issue > 0 && f.qaPending[router.CIHead{PR: run.PR, Head: run.Head}] >= 2 {
		return loopStop(a.String())
	}
	return f.wait(ctx, a)
}

// classifyFailure gives a detached run's private log one class line for a failed
// stage: the stage's own text may hold a provider's or a secret's words, so none
// of it is written (#1724). A parallel review's failure is classified as soon as
// it is known, and only once.
func (f *foreground) classifyFailure(x *Execution) {
	if len(x.Result.FailedStderr) == 0 || f.failed == nil {
		return
	}
	failed := x.Result.FailedStderr
	x.Result.FailedStderr = nil
	if err := f.failed(x.Request.Role, failed); err != nil && f.e.Warn != nil {
		f.e.Warn("warn reason=run-log-unwritable")
	}
}

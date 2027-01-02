package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/criteria"
	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/router"
	"github.com/benmarte/talos/internal/runner"
)

// A foreground owns exactly one walk. In particular the keeper's same-head
// backstops and outstanding writes must survive a change of issue or stage.
type foreground struct {
	e         *Engine
	opt       RunOptions
	driver    *control.Driver
	leases    *leases.Store
	keeper    *bookkeeping.Keeper
	detached  bool
	result    RunResult
	inflight  []int
	retry     retryState
	leased    int
	role      string
	qaPending map[router.CIHead]int
	reviews   []reviewAnswer
	candidate string
	deferred  []deferredStage
	held      []int                                  // issues held for the rest of this run (hold.go)
	human     map[int]string                         // PR to the head this run handed to a person
	failed    func(role string, stderr []byte) error // a detached run's class line (#1724)
	touched   map[int]int                            // PR to issue of each stage this run started (#1756)
}

func runForeground(ctx context.Context, e *Engine, opt RunOptions, driver *control.Driver) RunResult {
	if opt.Stdout == nil {
		opt.Stdout = io.Discard
	}
	if opt.Stderr == nil {
		opt.Stderr = io.Discard
	}
	if opt.MaxIterations == 0 {
		opt.MaxIterations = 20
	}
	f := &foreground{e: e, opt: opt, driver: driver, result: RunResult{Issue: opt.Issue}}
	defer f.settleCheckout(ctx)
	if driver != nil {
		f.failed = driver.RunnerFailed
	}
	f.detached = driver != nil && driver.Detached() || envValue(e.Env, "TALOS_DETACHED") != ""
	if f.detached || opt.Refill != "" {
		f.opt.WaitRetry = false
	}
	if opt.Issue < 0 || opt.MaxIterations < 1 {
		return f.finish(bookkeeping.Step{Kind: bookkeeping.StepStop, Line: "reason=usage", Exit: 2})
	}
	if s := f.guard(ctx); s.Kind != "" {
		return f.finish(s)
	}
	if e.mergeReadOnly() {
		return f.finish(loopError("result-readonly"))
	}
	if e.Landing == nil || e.Lanes == nil || e.Gate == nil {
		return f.finish(loopError("state-unavailable"))
	}
	var err error
	if process, ok := ctx.Value(checkpointKey{}).(*runProcess); ok {
		f.leases = process.leases
	} else {
		f.leases, err = e.LeaseStore()
		if err != nil {
			return f.finish(loopError("lease-unavailable"))
		}
	}
	f.keeper, err = e.Bookkeeper(ctx, f.leases)
	if err != nil {
		return f.finish(loopError("config-invalid"))
	}
	// Refuse a failed identity before recovery can perform provider writes.
	for {
		if _, err := e.operator(ctx); err == nil {
			f.retry.reads = 0
			break
		} else if s := f.readFailure(ctx, err); s.Kind != bookkeeping.StepNext {
			return f.finish(s)
		}
		if s := f.guard(ctx); s.Kind != "" {
			return f.finish(s)
		}
	}
	if s := f.recoverLanding(ctx); s.Kind != bookkeeping.StepNext {
		return f.finish(s)
	}
	if s := f.settleArmed(ctx); s.Kind != bookkeeping.StepNext {
		return f.finish(s)
	}
	f.repairBoards(ctx)
	if s := f.startupQuota(ctx); s.Kind != "" {
		return f.finish(s)
	}
	if opt.Issue == 0 {
		// A drained queue gets one walk over startup's in-flight issues. Do
		// not target a developer label belonging to an already open PR.
		for told := false; ; {
			state, err := e.Collect(ctx, 0)
			if err == nil {
				f.inflight = inflightIssues(state)
				f.retry.reads = 0
				break
			}
			// Only the first failure says more than the stop line will. The
			// passes, and a read repeated after a wait, stay quiet about it.
			if note := CollectNote("collect", err); note != "" && !told && ctx.Err() == nil {
				fmt.Fprintln(opt.Stderr, note)
			}
			told = true
			if s := f.readFailure(ctx, err); s.Kind != bookkeeping.StepNext {
				return f.finish(s)
			}
			if s := f.guard(ctx); s.Kind != "" {
				return f.finish(s)
			}
		}
	}
	return f.walk(ctx, f.pass)
}

// Before the first collect only a whole-account limit on a homogeneous
// chain is authoritative. A model mark or another profile waits for routing.
func (f *foreground) startupQuota(ctx context.Context) bookkeeping.Step {
	if decisionKey(f.e.Config, "admission.provider_slots") != "" {
		return bookkeeping.Step{}
	}
	cfg, err := runner.ResolveConfig(f.e.Config)
	if err != nil {
		return loopError("config-invalid")
	}
	if len(cfg.Agents.Fallback) != 0 {
		return bookkeeping.Step{}
	}
	for _, role := range cfg.Agents.Roles {
		if role.Runner != "" || role.Profile != "" || len(role.Fallback) != 0 {
			return bookkeeping.Step{}
		}
	}
	conn, err := cfg.Primary(router.StageDeveloper, false)
	if err != nil {
		return loopError("config-invalid")
	}
	marks := f.providerMarks()
	for {
		left, key := marks.QuotaHold(conn.Account())
		if left == 0 {
			return bookkeeping.Step{}
		}
		if !f.opt.WaitRetry {
			return loopStop(fmt.Sprintf("action=wait reason=provider-quota retry_after_s=%d", left))
		}
		if f.opt.Issue > 0 && !f.retry.observed {
			// Only a block known to predate the first sleep may be lifted.
			if state, err := f.e.Collect(ctx, f.opt.Issue); err == nil {
				f.retry.blocks = state.Blocked
			}
		}
		a := router.Action{Kind: router.Wait, Reason: "provider-quota", RetryAfter: left, Account: key}
		if s := f.wait(ctx, a); s.Kind != bookkeeping.StepNext {
			return s
		}
		if s := f.guard(ctx); s.Kind != "" {
			return s
		}
	}
}

// Charge work, not polls. A QA verdict that parks its own CI has already
// spent this pass; a pre-dispatch check that parks it has not.
func (f *foreground) walk(ctx context.Context, pass func(context.Context) bookkeeping.Step) RunResult {
	for f.result.Passes < f.opt.MaxIterations {
		f.retry.again, f.retry.ran = false, false
		f.retry.target, f.retry.pr, f.retry.cap = f.opt.Issue, 0, 0
		s := pass(ctx)
		f.reviews = nil // Never reuse an answer across a pass or lease boundary.
		if !f.retry.again || f.retry.ran {
			f.result.Passes++
		}
		if f.leased != 0 {
			if _, err := f.leases.ReleaseOwn(int64(f.leased)); err != nil {
				fmt.Fprintf(f.opt.Stdout, "warn reason=lease-release-failed issue=%d\n", f.leased)
				if s.Kind == bookkeeping.StepNext {
					return f.finish(loopError("lease-release-failed"))
				}
			}
			f.leased = 0
		}
		if s.Kind != bookkeeping.StepNext {
			return f.finish(s)
		}
		if !f.retry.again {
			f.retry.reset()
		}
	}
	return f.finish(loopStop("reason=iterations-exhausted max=" + strconv.Itoa(f.opt.MaxIterations)))
}

func inflightIssues(state *router.State) []int {
	var issues []int
	for _, issue := range state.Inflight {
		if !slices.ContainsFunc(state.PRs, func(p router.PR) bool { return p.Issue == issue }) {
			issues = append(issues, issue)
		}
	}
	return issues
}

func loopNext() bookkeeping.Step { return bookkeeping.Step{Kind: bookkeeping.StepNext} }

func loopStop(line string) bookkeeping.Step {
	return bookkeeping.Step{Kind: bookkeeping.StepStop, Line: line}
}

func loopError(reason string) bookkeeping.Step {
	return bookkeeping.Step{Kind: bookkeeping.StepStop, Line: "reason=" + reason, Exit: 1}
}

func (f *foreground) finish(s bookkeeping.Step) RunResult {
	r := f.result
	switch s.Kind {
	case bookkeeping.StepFail:
		fmt.Fprintln(f.opt.Stdout, "run=stopped")
		fmt.Fprintf(f.opt.Stderr, "dispatch-failed role=%s reason=%s\n", f.role, s.Failure)
		r.Line, r.Exit = "reason=dispatch-failed role="+f.role, 1
		r.Failure, _, _ = strings.Cut(s.Failure, " ")
		if r.Failure == "turn-limit" {
			r.Detail = turnLimitFacts(s.Failure)
		}
	case bookkeeping.StepStop:
		r.Line, r.Exit = "stop "+s.Line, s.Exit
	default:
		r.Line, r.Exit = "stop reason=state-unavailable", 1
	}
	return r
}

func (f *foreground) stopped(ctx context.Context) bookkeeping.Step {
	if ctx.Err() != nil {
		return bookkeeping.Step{Kind: bookkeeping.StepStop, Line: "reason=stop-requested", Exit: control.ExitCode(context.Cause(ctx), 130)}
	}
	if f.driver != nil && f.driver.StopPending() {
		return loopStop("reason=stop-requested")
	}
	return bookkeeping.Step{}
}

func (f *foreground) guard(ctx context.Context) bookkeeping.Step {
	if s := f.stopped(ctx); s.Kind != "" {
		return s
	}
	if err := config.CheckRun(ctx, f.e.Dir, f.e.Env); err != nil {
		if ctx.Err() != nil {
			return f.stopped(ctx)
		}
		return loopError("config-unreadable")
	}
	return bookkeeping.Step{}
}

func (f *foreground) stage(ctx context.Context, role string, issue, pr int) {
	f.role = role
	if pr > 0 {
		if f.touched == nil {
			f.touched = map[int]int{}
		}
		f.touched[pr] = issue
	}
	if f.driver != nil {
		if err := f.driver.Stage(role, issue); err != nil {
			fmt.Fprintln(f.opt.Stdout, "warn reason=control-stage-failed")
		}
	}
	checkpointStage(ctx, role, issue, pr)
}

func (f *foreground) pass(ctx context.Context) bookkeeping.Step {
	if s := f.guard(ctx); s.Kind != "" {
		return s
	}
	f.candidate = ""
	target := f.opt.Issue
	pinned, err := f.e.Lanes.PinnedIssue(ctx, func(ctx context.Context, issue int) (bool, error) {
		prs, known := f.keeper.OpenPRs(ctx, issue)
		if !known {
			return false, errors.New("open PRs unknown")
		}
		if len(prs) == 0 {
			return false, nil
		}
		raw, err := f.e.Gate.Do(ctx, "view-issue", []string{strconv.Itoa(issue)}, nil)
		if err != nil {
			return false, err
		}
		return issueIsOpen(raw)
	})
	if err != nil {
		return loopError("scratch-unavailable")
	}
	if pinned > 0 && target != pinned {
		if target != 0 {
			if f.opt.WaitRetry {
				// Never touch the other issue's work: wait for the checkout (#1728).
				if s := f.checkoutHeld(ctx, pinned, "target"); s.Exit != 0 {
					return s
				}
				return f.wait(ctx, router.Action{Kind: router.Wait, Reason: "checkout-held", Issue: target, RetryAfter: 60})
			}
			return f.checkoutHeld(ctx, pinned, "target")
		}
		target = pinned
		fmt.Fprintf(f.opt.Stdout, "warn reason=checkout-held issue=%d\n", pinned)
	}
	if target == f.opt.Issue && target != 0 {
		pinned = 0
	}
	var walk router.Action
	providerWait, deferred, step := f.pendingStages(ctx, target)
	if step.Kind != "" {
		return step
	}
	if target > 0 && providerWait.Kind != "" {
		return f.awaitProvider(ctx, providerWait)
	}
	engine := f.routeEngine()
	deferred = append(deferred, f.heldIssues()...)
	if target == 0 {
		local := *engine
		local.hold = func(issue int, reason string) { f.hold(issue, false, reason) }
		engine = &local
	}
	if len(deferred) != 0 {
		local := *engine
		local.Env = append(slices.Clip(local.Env), "TALOS_PROVIDER_DEFERRED="+strings.Join(deferred, ","))
		engine = &local
	}
	var queue *router.State
	for {
		if s := f.stopped(ctx); s.Kind != "" {
			return s
		}
		f.retry.target = target
		var state *router.State
		r, err := engine.takeNext(ctx, f.leases, target, &state, nil, false)
		if state != nil {
			f.refreshMap(ctx, state)
		}
		if err != nil {
			return f.readFailure(ctx, err)
		}
		if r.Stop != nil {
			return f.readFailure(ctx, r.Stop)
		}
		a := r.Action
		if a.Issue != 0 {
			f.result.Issue = a.Issue
		}
		if target == 0 {
			queue, walk = state, a
			f.retry.forgetCleared(state, a)
		}
		if a.Kind != router.Wait || a.Reason == router.WaitDraft || a.Reason == router.WaitSpecFault {
			f.retry.blocks, f.retry.observed = nil, true
			if a.Stage != router.StageQA || a.PR != f.retry.missing.pr {
				f.retry.missing = missingCheck{}
			}
		}
		if pinned > 0 {
			if a.Kind == router.AskOwner {
				return f.checkoutHeld(ctx, pinned, "ask-owner")
			}
			if a.Kind == router.Wait {
				switch a.Reason {
				case router.WaitBlocked, router.WaitOwner, router.WaitHumanMerge, router.WaitTheirs, router.WaitUnassigned:
					return f.checkoutHeld(ctx, pinned, a.Reason)
				}
			}
		}
		switch a.Kind {
		case router.AskOwner:
			return loopStop(a.String())
		case router.Wait:
			if a.Reason == router.WaitIdentity || a.Reason == router.WaitRateLimited {
				return f.wait(ctx, a)
			}
			if f.opt.Issue == 0 && pinned == 0 && target != 0 {
				f.inflight = f.inflight[1:]
			}
			if a.Reason == router.WaitSpecFault {
				if a.Issue <= 0 || a.Fault == "" || target != 0 && target != a.Issue {
					return loopError("state-unavailable")
				}
				return f.parkSpec(ctx, r)
			}
			if isProviderWait(a.Reason) && (providerWait.Kind == "" || a.RetryAfter < providerWait.RetryAfter) {
				providerWait = a
			}
			for len(f.inflight) > 0 && slices.Contains(deferred, strconv.Itoa(f.inflight[0])) {
				f.inflight = f.inflight[1:]
			}
			if pinned == 0 && len(f.inflight) > 0 {
				target = f.inflight[0]
				continue
			}
			if providerWait.Kind != "" {
				return f.awaitProvider(ctx, providerWait)
			}
			if a.Reason == router.WaitDraft && a.PR > 0 && a.Issue > 0 {
				f.retry.pr = a.PR
				return f.draft(ctx, a)
			}
			if a.Reason == router.WaitHumanMerge && a.PR > 0 && a.Issue > 0 && (target == 0 || target == a.Issue) && !f.handedOff(state, a.PR) {
				return f.humanWait(ctx, a)
			}
			if f.opt.Issue > 0 {
				if f.retry.canResumeBlock(state, a, f.opt) {
					// Admission checks closure before reading any saved finding.
					return f.blocked(ctx, a)
				}
				if a.Reason == router.WaitBlocked || f.opt.WaitRetry && (a.Reason == router.WaitNone || a.Reason == router.WaitOwner) {
					if s := f.checkOpen(ctx, f.opt.Issue, 0); s.Kind != "" {
						return s
					}
				}
				if a.On != "" || strings.HasPrefix(a.Hint, "add-label:") {
					return f.wait(ctx, a)
				}
			} else if pinned == 0 {
				state = queue
			}
			if f.opt.WaitRetry && a.Hint != router.HintCIRepeat {
				if state != nil && len(state.PRs) > 0 {
					ci, err := f.routeEngine().ciRun(ctx, "pr")
					if err != nil {
						return f.readFailure(ctx, err)
					}
					if ci != nil {
						cap, _, err := ci.SleepCap(state, max(pinned, f.opt.Issue))
						if err != nil {
							return f.readFailure(ctx, err)
						}
						f.retry.cap = int(cap)
					}
				}
				if f.opt.Issue == 0 && pinned == 0 {
					f.tellBlocked(ctx, queue, walk)
				}
			}
			return f.wait(ctx, a)
		case router.Dispatch, router.Merge:
			if a.Issue <= 0 || target != 0 && target != a.Issue || a.Kind == router.Merge && a.PR <= 0 {
				return loopError("state-unavailable")
			}
			if f.opt.Issue == 0 && pinned == 0 && target != 0 {
				f.inflight = f.inflight[1:]
			}
			f.leased = a.Issue // TakeNext already acquired it.
			f.retry.pr = a.PR
			if s := f.admit(ctx, a.Issue, a.PR); s.Kind != "" {
				return s
			}
			if a.Kind == router.Merge {
				return f.advance(ctx, f.merge(ctx, a))
			}
			step := f.advance(ctx, f.dispatch(ctx, r))
			if len(f.reviews) != 0 {
				step = f.applyReviews(ctx, step)
			}
			return step
		default:
			return loopError("state-unavailable")
		}
	}
}

// Slot contention queues by default. Quota waits, in contrast, are opt-in.
func (f *foreground) awaitProvider(ctx context.Context, a router.Action) bookkeeping.Step {
	if a.Reason == "provider-slot" && !f.opt.WaitRetry && !f.detached && f.opt.Refill == "" {
		f.opt.WaitRetry = true
		defer func() { f.opt.WaitRetry = false }()
	}
	return f.wait(ctx, a)
}

type deferredStage struct {
	issue   int
	role    string
	restamp bool
}

// Internal stages (a kept developer fix, docs restamp, or batch review)
// can use a different provider than the role next would choose.
func (f *foreground) available(ctx context.Context, d deferredStage) (*runner.ProviderWait, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if decisionKey(f.e.Config, "admission.provider_slots") == "" {
		info, err := os.Stat(f.providerMarks().Path)
		if errors.Is(err, os.ErrNotExist) || err == nil && info.Mode().IsRegular() && info.Size() == 0 {
			return nil, nil
		}
		if err != nil || !info.Mode().IsRegular() {
			return nil, errors.New("provider state unavailable")
		}
	}
	r, err := f.e.stageRunner()
	if err != nil {
		return nil, err
	}
	models, err := f.e.runModels()
	if err != nil {
		return nil, err
	}
	return r.Availability(runner.Request{Role: d.role, Restamp: d.restamp, Issue: d.issue, Dir: f.e.Dir, Env: f.e.Env, Driven: true, Models: models}, filepath.Dir(f.leases.Path()))
}

func (f *foreground) deferProvider(ctx context.Context, d deferredStage, w *runner.ProviderWait) bookkeeping.Step {
	f.retry.ran = false
	if f.opt.Issue == 0 && (w.Reason == "provider-slot" || w.Model != "" || decisionKey(f.e.Config, "admission.provider_slots") != "") {
		f.deferred = append(f.deferred, d)
		f.retry.again = true
		return loopNext()
	}
	return f.awaitProvider(ctx, providerWait(w).Action)
}

func (f *foreground) pendingStages(ctx context.Context, target int) (earliest router.Action, deferred []string, step bookkeeping.Step) {
	deferIssue := func(issue int, wait *runner.ProviderWait) {
		deferred = append(deferred, strconv.Itoa(issue))
		if earliest.Kind == "" || wait.RetryAfter < earliest.RetryAfter {
			earliest = providerWait(wait).Action
		}
	}
	keep := f.deferred[:0]
	for _, d := range f.deferred {
		if target == 0 || target == d.issue {
			wait, err := f.available(ctx, d)
			if err != nil {
				return earliest, deferred, loopError("config-invalid")
			}
			if wait == nil {
				continue
			}
			deferIssue(d.issue, wait)
		}
		keep = append(keep, d)
	}
	f.deferred = keep
	dir := filepath.Join(filepath.Dir(f.leases.Path()), "talos")
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil || !info.IsDir() {
		return earliest, deferred, loopError("scratch-unavailable")
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return earliest, deferred, loopError("scratch-unavailable")
	}
	for _, file := range files {
		raw, ok := strings.CutPrefix(file.Name(), "provider-batch.")
		if !ok || !file.Type().IsRegular() || slices.Contains(deferred, raw) {
			continue
		}
		n, err := router.ParseIssue(raw)
		if err != nil || raw != strconv.Itoa(n) || target != 0 && target != n {
			continue
		}
		if s := f.guard(ctx); s.Kind != "" {
			return earliest, deferred, s
		}
		for _, kv := range f.e.Env {
			if slots, ok := strings.CutPrefix(kv, "TALOS_RESOURCE_SLOTS="); ok {
				capacity, err := router.ParseSlots(slots)
				if err != nil {
					return earliest, deferred, loopError("state-unavailable")
				}
				if limit, err := router.ResourceLimit(capacity); err != nil || limit != "" {
					return
				}
			}
		}
		busy, err := f.leases.LiveIssues()
		if err != nil {
			return earliest, deferred, loopError("lease-unavailable")
		}
		opts, err := router.RouteOptionsFromLookup(f.e.routeLookup)
		if err != nil {
			return earliest, deferred, loopError("config-invalid")
		}
		if len(busy) >= opts.MaxParallel || slices.Contains(busy, int64(n)) {
			continue
		}
		grant, err := f.leases.Acquire(ctx, int64(n), nil)
		if err != nil {
			if leases.ReasonOf(err) == leases.ReasonHeld {
				continue
			}
			return earliest, deferred, loopError("lease-unavailable")
		}
		f.leased = n
		w, s := f.resumeBatch(ctx, n, filepath.Join(dir, file.Name()))
		if s.Kind != "" {
			return earliest, deferred, s
		}
		if _, err := f.leases.ReleaseLease(grant.Lease); err != nil {
			return earliest, deferred, loopError("lease-release-failed")
		}
		f.leased = 0
		if w != nil {
			deferIssue(n, w)
		}
	}
	return
}

// The router chose a spec before the lease was acquired. Neither a refusal
// of a superseded checklist nor the slug alone justifies a park or PM repair.
func specRefusal(previous, current []byte, fault string) string {
	want, err := criteria.SpecText(previous)
	if err != nil {
		return ""
	}
	text, err := criteria.SpecText(current)
	if err != nil || text != want {
		return ""
	}
	check := criteria.SpecCheck([]byte(text))
	if check.OK || fault != "" && check.Slug != fault ||
		check.Slug == criteria.SlugCriteriaMissing && !bookkeeping.HasPostedSpec(current) {
		return ""
	}
	return refusalLine(check)
}

// intakeRefusal is specRefusal for an issue still at its intake with an open
// PR, where a spec nobody posted is a fault too. It needs the same evidence:
// the text the router judged, on an issue that still carries the label.
func (s *routeSpec) intakeRefusal(ctx context.Context, previous []byte) (string, error) {
	want, err := criteria.SpecText(previous)
	if err != nil {
		return "", nil
	}
	if text, err := criteria.SpecText(s.doc); err != nil || text != want {
		return "", nil
	}
	if label, err := router.Intake(s.doc); err != nil || label == "" {
		return "", nil
	}
	check, err := s.usable(ctx, true)
	if err != nil || check.OK {
		return "", err
	}
	return refusalLine(check), nil
}

func (f *foreground) refusal(ctx context.Context, r router.Result) (string, bookkeeping.Step) {
	a := r.Action
	spec := routeSpec{e: f.e, issue: a.Issue}
	doc, err := spec.document(ctx)
	if err != nil {
		return "", f.readFailure(ctx, err)
	}
	line := specRefusal(r.Evidence.Specs[a.Issue], doc, a.Fault)
	if line == "" {
		if line, err = spec.intakeRefusal(ctx, r.Evidence.Specs[a.Issue]); err != nil {
			return "", f.readFailure(ctx, err)
		}
	}
	if line == "" {
		return "", loopError("state-unavailable detail=spec-changed")
	}
	return line, bookkeeping.Step{}
}

func (f *foreground) parkSpec(ctx context.Context, r router.Result) bookkeeping.Step {
	a := r.Action
	if s := f.acquire(ctx, a.Issue); s.Kind != "" {
		return s
	}
	if s := f.checkOpen(ctx, a.Issue, 0); s.Kind != "" {
		return s
	}
	report, s := f.refusal(ctx, r)
	if s.Kind != "" {
		return s
	}
	if s := f.beforeWrite(ctx, a.Issue); s.Kind != "" {
		return s
	}
	// One label write, before the comment. A failed write is not a read
	// failure: never turn it into a poll that could repeat the handoff.
	n := strconv.Itoa(a.Issue)
	labels := []string{n, "--add", bookkeeping.LabelBlocked, "--add", bookkeeping.LabelUnusable}
	if _, err := f.e.Gate.Do(ctx, "label-issue", labels, nil); err != nil {
		return loopError("label-failed")
	}
	if s := f.beforeWrite(ctx, a.Issue); s.Kind != "" {
		return s
	}
	if _, err := f.e.Gate.Do(ctx, "comment-issue", []string{n, "--body-file", "-"}, []byte(report+"\n")); err != nil {
		fmt.Fprintf(f.opt.Stdout, "warn reason=comment-failed issue=%d\n", a.Issue)
	}
	if ctx.Err() != nil {
		return f.stopped(ctx)
	}
	if f.opt.Issue != 0 {
		return loopStop(strings.TrimPrefix(a.String(), "action=wait "))
	}
	return loopNext()
}

// acquire is for transitions not selected by TakeNext, including a follow-up
// after done released the previous dispatch's lease.
func (f *foreground) acquire(ctx context.Context, issue int) bookkeeping.Step {
	if s := f.guard(ctx); s.Kind != "" {
		return s
	}
	if _, err := f.leases.Ensure(ctx, int64(issue), nil); err != nil {
		if ctx.Err() != nil {
			return f.stopped(ctx)
		}
		after := 10
		var failure *leases.Error
		if errors.As(err, &failure) && failure.RetryAfter > 0 {
			after = int(failure.RetryAfter)
		}
		return loopStop(fmt.Sprintf("action=wait reason=lease retry_after_s=%d", after))
	}
	f.leased = issue
	return bookkeeping.Step{}
}

func (f *foreground) admit(ctx context.Context, issue, pr int) bookkeeping.Step {
	if s := f.guard(ctx); s.Kind != "" {
		return s
	}
	if s := f.checkOpen(ctx, issue, pr); s.Kind != "" {
		return s
	}
	if s := f.stopped(ctx); s.Kind != "" {
		return s
	}
	claim := f.e.Claim(ctx, issue)
	if claim.Unknown {
		return loopError("claim-unknown issue=" + strconv.Itoa(issue))
	}
	switch claim.Outcome {
	case leases.ClaimOwned, leases.ClaimTaken:
	case leases.ClaimOff:
		switch claim.Reason {
		case "disabled", "assignee-none":
		case "identity-refused":
			return loopError("identity-refused fix=issues.assignee")
		case "identity-failed":
			return f.wait(ctx, router.Action{Kind: router.Wait, Reason: router.WaitIdentity, RetryAfter: 60})
		default:
			return loopStop("action=wait reason=identity-unavailable retry_after_s=60")
		}
	case leases.ClaimUnreadable:
		return f.providerReadFailure(ctx, claim.Err)
	case leases.ClaimLost:
		return loopStop("action=wait reason=theirs issue=" + strconv.Itoa(issue))
	case leases.ClaimUnclaimed:
		fmt.Fprintf(f.opt.Stdout, "warn reason=unclaimed issue=%d\n", issue)
	default:
		return loopError("claim-failed issue=" + strconv.Itoa(issue))
	}
	return bookkeeping.Step{}
}

func (f *foreground) checkoutHeld(ctx context.Context, issue int, reason string) bookkeeping.Step {
	dirty, err := f.e.Lanes.Dirty(ctx)
	if err != nil || len(dirty) == 0 {
		return loopError("state-unavailable")
	}
	// What frees it keeps everything (#1763): the issue's own run, or a stash
	// that takes untracked files too (a plain stash would leave a proof directory).
	return loopStop(fmt.Sprintf("action=wait reason=checkout-held issue=%d on=%s path=%s dirty=%d free=talos run --issue %d, or git stash push --include-untracked -m talos-held-%d",
		issue, reason, driverLine(dirty[0]), len(dirty), issue, issue))
}

func issueIsOpen(data []byte) (bool, error) {
	var doc struct {
		State string `json:"state"`
	}
	if json.Unmarshal(data, &doc) != nil || strings.TrimSpace(doc.State) == "" {
		return false, errors.New("issue state unavailable")
	}
	switch strings.ToLower(strings.TrimSpace(doc.State)) {
	case "closed", "merged", "done", "removed", "resolved", "completed":
		return false, nil
	}
	return true, nil
}

func (f *foreground) checkOpen(ctx context.Context, issue, pr int) bookkeeping.Step {
	closed := loopStop("reason=issue-closed issue=" + strconv.Itoa(issue))
	data, err := f.e.Gate.Do(ctx, "view-issue", []string{strconv.Itoa(issue)}, nil)
	if err != nil {
		return f.issueReadFailure(ctx, issue, err)
	}
	if open, err := issueIsOpen(data); err != nil {
		return f.issueReadFailure(ctx, issue, err)
	} else if !open {
		return closed
	}
	if pr != 0 {
		data, err = f.e.Gate.Do(ctx, "pr-state", []string{strconv.Itoa(pr)}, nil)
		if err != nil {
			return f.issueReadFailure(ctx, issue, err)
		}
		switch strings.TrimSpace(string(data)) {
		case "open":
		case "closed", "merged":
			return closed
		default:
			return f.holdIssue(issue, false, "pr-state-unknown", loopError("state-unavailable"))
		}
	}
	return bookkeeping.Step{}
}

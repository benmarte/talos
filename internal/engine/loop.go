package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/criteria"
	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/router"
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
	if s := f.recoverLanding(ctx); s.Kind != bookkeeping.StepNext {
		return f.finish(s)
	}
	if opt.Issue == 0 {
		// A drained queue gets one walk over startup's in-flight issues. Do
		// not target a developer label belonging to an already open PR.
		for {
			state, err := e.Collect(ctx, 0)
			if err == nil {
				f.inflight = inflightIssues(state)
				f.retry.reads = 0
				break
			}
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
	var walk, providerWait router.Action
	var queue *router.State
	for {
		if s := f.stopped(ctx); s.Kind != "" {
			return s
		}
		f.retry.target = target
		var state *router.State
		r, err := f.routeEngine().takeNext(ctx, f.leases, target, &state)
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
		switch a.Kind {
		case router.AskOwner:
			return loopStop(a.String())
		case router.Wait:
			if a.Reason == router.WaitIdentity || a.Reason == router.WaitRateLimited {
				return f.wait(ctx, a)
			}
			if f.opt.Issue == 0 && target != 0 {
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
			if len(f.inflight) > 0 {
				target = f.inflight[0]
				continue
			}
			if providerWait.Kind != "" {
				return f.wait(ctx, providerWait)
			}
			if a.Reason == router.WaitDraft && a.PR > 0 && a.Issue > 0 {
				f.retry.pr = a.PR
				return f.draft(ctx, a)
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
			} else {
				state = queue
			}
			if f.opt.WaitRetry && a.Hint != router.HintCIRepeat {
				if state != nil && len(state.PRs) > 0 {
					ci, err := f.routeEngine().ciRun(ctx, "pr")
					if err != nil {
						return f.readFailure(ctx, err)
					}
					if ci != nil {
						cap, _, err := ci.SleepCap(state, f.opt.Issue)
						if err != nil {
							return f.readFailure(ctx, err)
						}
						f.retry.cap = int(cap)
					}
				}
				if f.opt.Issue == 0 {
					f.tellBlocked(ctx, queue, walk)
				}
			}
			return f.wait(ctx, a)
		case router.Dispatch, router.Merge:
			if a.Issue <= 0 || target != 0 && target != a.Issue || a.Kind == router.Merge && a.PR <= 0 {
				return loopError("state-unavailable")
			}
			if f.opt.Issue == 0 && target != 0 {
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
	return strings.ReplaceAll(check.Line(), "<!--", "<!- -")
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

func (f *foreground) checkOpen(ctx context.Context, issue, pr int) bookkeeping.Step {
	closed := loopStop("reason=issue-closed issue=" + strconv.Itoa(issue))
	data, err := f.e.Gate.Do(ctx, "view-issue", []string{strconv.Itoa(issue)}, nil)
	if err != nil {
		return f.providerReadFailure(ctx, err)
	}
	var doc struct {
		State string `json:"state"`
	}
	if json.Unmarshal(data, &doc) != nil || doc.State == "" {
		return loopError("state-unavailable")
	}
	switch strings.ToLower(doc.State) {
	case "closed", "done", "removed", "resolved", "completed":
		return closed
	}
	if pr != 0 {
		data, err = f.e.Gate.Do(ctx, "pr-state", []string{strconv.Itoa(pr)}, nil)
		if err != nil {
			return f.providerReadFailure(ctx, err)
		}
		switch strings.TrimSpace(string(data)) {
		case "open":
		case "closed", "merged":
			return closed
		default:
			return loopError("state-unavailable")
		}
	}
	return bookkeeping.Step{}
}

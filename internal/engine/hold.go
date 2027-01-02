package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/provider"
	"github.com/benmarte/talos/internal/router"
)

// An untargeted run holds one issue, not the queue (#1707, #1726, #1728,
// #1660). A fault that belongs to one issue ends only that issue's part of the
// walk, and routing passes over it like a deferred one:
//
//   - durable: for the rest of this run, beside any label already written,
//     e.g. a landing receipt that cannot be verified;
//   - transient: until a pass makes progress (retryState.reset), so a sibling
//     goes first and the issue is revisited without a tight loop.
//
// A targeted run, and a fault of the whole clone (identity, rate limit, an
// unreadable receipt, a held checkout), keep the step they had.
func (f *foreground) holdIssue(issue int, durable bool, reason string, s bookkeeping.Step) bookkeeping.Step {
	if !f.hold(issue, durable, reason) {
		return s
	}
	if !durable {
		// Nothing was done for this issue: give the rest of the queue this pass.
		f.retry.again = true
	}
	return loopNext()
}

// showDecision prints the decision kept for a blocked outcome, ahead of any
// stop line the outcome ends the run with.
func (f *foreground) showDecision(r bookkeeping.Result) {
	if r.Decision != "" {
		fmt.Fprint(f.opt.Stdout, bookkeeping.Render([]bookkeeping.Line{{Key: "decision", Value: r.Decision}}))
	}
}

// parkedWithDecision lets an untargeted run go on past an issue that was parked
// with its decision; a targeted run keeps the stop line it had. A retry
// decision (environment, rate limit, quota) is a fault of the whole clone, not
// of the issue: the run keeps its stop, as holdIssue says.
func (f *foreground) parkedWithDecision(issue int, r bookkeeping.Result, s bookkeeping.Step) bookkeeping.Step {
	if r.Decision == "" || r.DecisionKind == bookkeeping.KindRetry || s.Kind != bookkeeping.StepStop || s.Exit != 0 {
		return s
	}
	return f.holdIssue(issue, true, "blocker-decision", s)
}

// hold records the hold and says so; false in a targeted run.
func (f *foreground) hold(issue int, durable bool, reason string) bool {
	if f.opt.Issue != 0 || issue <= 0 {
		return false
	}
	kind, list := "transient", &f.retry.held
	if durable {
		kind, list = "durable", &f.held
	}
	if slices.Contains(*list, issue) {
		return true
	}
	*list = append(*list, issue)
	fmt.Fprintf(f.opt.Stdout, "warn reason=issue-held issue=%d hold=%s detail=%s\n", issue, kind, reason)
	return true
}

// holdLanding holds every issue an unverified landing receipt names, for the
// rest of an untargeted run. The receipt itself is kept and still refuses any
// other landing on its base. A receipt without its issue holds the run.
func (f *foreground) holdLanding(rec *landing.Record) bool {
	if f.opt.Issue != 0 || rec == nil || rec.Lead <= 0 {
		return false
	}
	for _, n := range slices.Concat([]int{rec.Lead}, rec.Issues) {
		f.hold(n, true, "landing-unverified")
	}
	return true
}

// heldIssues is what routing passes over in this walk.
func (f *foreground) heldIssues() []string {
	var out []string
	for _, n := range slices.Concat(f.held, f.retry.held) {
		if s := strconv.Itoa(n); !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// issueReadFailure is a failed read of one issue or its PR before a stage.
// A rate limit stays an account-wide wait.
func (f *foreground) issueReadFailure(ctx context.Context, issue int, err error) bookkeeping.Step {
	if f.opt.Issue == 0 && issueScoped(err) && ctx.Err() == nil {
		return f.holdIssue(issue, false, "issue-read-failed", loopError("state-unavailable"))
	}
	return f.providerReadFailure(ctx, err)
}

// A shared account cannot approve its own agent's design: no trusted approver
// is left once the agent's identity is taken out (#1660).
var errDesignIdentity = fmt.Errorf("%w: design-identity", &router.Stop{Reason: router.StopDesignSyncFailed})

const designIdentityHint = "Talos and the design owner use the same account, so an approval cannot be told apart from Talos's own writes. " +
	"Run Talos as a separate bot account or app, or name another trusted author, then run talos run again."

// designScoped is a design request that failed for its own issue: a refused or
// unprovable request, or a failed read of that issue. A rate limit, a refused
// identity or a changed route belongs to the account or the run (#1660).
func designScoped(err error) bool {
	if err == nil || provider.ExitCode(err) == 7 || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	stop := router.StopFor(err)
	return stop != nil && (stop.Reason == router.StopDesignSyncFailed || stop.Reason == router.StopStateUnavailable)
}

// issueScoped is a failure that says nothing about the account or the clone.
func issueScoped(err error) bool {
	if err == nil || provider.ExitCode(err) == 7 || errors.Is(err, context.Canceled) {
		return false
	}
	stop := router.StopFor(err)
	return stop == nil || stop.Reason == router.StopStateUnavailable
}

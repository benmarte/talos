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
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/queue"
	"github.com/benmarte/talos/internal/review"
	"github.com/benmarte/talos/internal/router"
)

type landingDriverKey struct{}

// Only a wait for the lock is interruptible by a graceful stop. Once a
// merge has been sent its confirmation must finish or leave a durable intent.
func landingPause(ctx context.Context, p landing.Pause) error {
	f, _ := ctx.Value(landingDriverKey{}).(*foreground)
	if f == nil || p.Reason != "landing-busy" {
		timer := time.NewTimer(p.Duration)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
	seconds := int(p.Duration / time.Second)
	fmt.Fprintf(f.opt.Stderr, "wait-retry sleep=%d reason=landing-busy attempt=%d issue=%s\n", seconds, p.Attempt, waitIssue(p.Issue))
	return retrySleep(ctx, f.e.Env, seconds, func() bool { return f.driver != nil && f.driver.StopPending() })
}

func (f *foreground) warnings(warnings []landing.Warning) {
	for _, w := range warnings {
		io.WriteString(f.opt.Stdout, bookkeeping.Render([]bookkeeping.Line{{Key: "warn", Value: strings.TrimPrefix(w.String(), "warn ")}}))
	}
}

func (f *foreground) postMerge(post *landing.PostMerge) {
	if post == nil {
		return
	}
	f.warnings(post.Warnings)
	for _, work := range post.SavedWork {
		io.WriteString(f.opt.Stderr, bookkeeping.Render([]bookkeeping.Line{{Key: "saved_work", Value: work}}))
	}
}

// Recovery never issues merge-pr. Even a successful recovery ends this walk:
// the checkout and the target's open/closed state may both have changed.
func (f *foreground) recoverLanding(ctx context.Context) bookkeeping.Step {
	var notes landingTrouble
	r, err := f.e.Landing.Recover(context.WithValue(notes.keep(ctx), landingDriverKey{}, f), f.opt.Issue, f.opt.WaitRetry)
	switch r.State {
	case landing.RecoveryNone, landing.RecoveryRetired, landing.RecoveryUnrelated, landing.RecoveryDone:
	default:
		notes.tell(f.e.Warn)
	}
	f.warnings(r.Warnings)
	f.postMerge(r.Post)
	if ctx.Err() != nil || errors.Is(err, context.Canceled) && f.driver != nil && f.driver.StopPending() {
		return f.stopped(ctx)
	}
	if err == nil {
		switch r.State {
		case landing.RecoveryNone, landing.RecoveryRetired:
			return loopNext()
		case landing.RecoveryUnrelated:
			if f.opt.Issue > 0 {
				return loopNext()
			}
		case landing.RecoveryDone:
			if r.Record != nil {
				f.result.Issue = r.Record.Lead
				fmt.Fprintf(f.opt.Stdout, "recovered=pr=%d issue=%d\n", r.Record.PR, r.Record.Lead)
				return loopStop("merged pr=" + strconv.Itoa(r.Record.PR))
			}
		case landing.RecoveryWait:
			return loopStop("action=wait reason=landing-busy")
		}
	}
	if r.State == landing.RecoveryBusy {
		return loopError("merge-failed recovery=busy")
	}
	if r.Record == nil {
		if r.Reason != "" {
			f.tell(ctx, "the receipt of an unfinished landing cannot be read ("+r.Reason+"); it is kept, and nothing was sent")
			return loopError("merge-failed recovery=unverified detail=" + safeDetail(r.Reason, detailStateUnresolved))
		}
		return loopError("merge-failed recovery=unverified detail=" + detailStateUnresolved)
	}
	f.tell(ctx, landing.Result{Holder: r.Record, Detail: r.Reason}.Explain())
	if f.holdLanding(r.Record) {
		return loopNext()
	}
	return loopError(fmt.Sprintf("merge-failed recovery=unverified pending_pr=%d pending_issue=%d detail=%s", r.Record.PR, r.Record.Lead, safeDetail(r.Reason, detailOutcomeUnknown)))
}

func (f *foreground) head(ctx context.Context, pr int) (string, bookkeeping.Step) {
	out, err := f.e.Gate.Do(ctx, "pr-head", []string{strconv.Itoa(pr)}, nil)
	if err != nil {
		return "", f.providerReadFailure(ctx, err)
	}
	head := strings.TrimRight(string(out), "\n")
	if !landing.ValidHead(head) {
		return "", loopError("head-unresolved")
	}
	return head, bookkeeping.Step{}
}

func (f *foreground) merge(ctx context.Context, a router.Action) bookkeeping.Step {
	f.stage(ctx, "merge", a.Issue, a.PR)
	if s := f.ownerHeld(ctx, a.PR, a.Issue); s.Kind != "" {
		return s
	}
	if s := f.redOwed(ctx, a.PR, a.Issue); s.Kind != "" {
		return s
	}
	head, s := f.head(ctx, a.PR)
	if s.Kind != "" {
		return s
	}
	if ref := f.docsWorkKept(ctx, a.Issue, head); ref != "" {
		if ctx.Err() != nil {
			return f.stopped(ctx)
		}
		return loopError("docs-work-unpushed issue=" + strconv.Itoa(a.Issue) + " pr=" + strconv.Itoa(a.PR) + " saved=" + ref +
			" recovery=push-the-saved-work-to-the-pr-branch-then-rerun")
	}
	if s := f.beforeWrite(ctx, a.Issue); s.Kind != "" {
		return s
	}
	gate, err := f.e.MergeGate(driverGate(withoutNotes(ctx)), a.PR, a.Issue, head)
	if err != nil {
		if ctx.Err() != nil {
			return f.stopped(ctx)
		}
		var stop *landing.StopError
		if errors.As(err, &stop) {
			return loopError(stop.Reason)
		}
		return loopError("state-unavailable")
	}
	f.warnings(gate.Warnings)
	for _, due := range gate.Due {
		if err := f.e.Deliver(ctx, due); err != nil {
			fmt.Fprintf(f.opt.Stdout, "warn reason=notify-failed issue=%d\n", a.Issue)
		}
	}
	if s := f.stopped(ctx); s.Kind != "" {
		return s
	}
	switch gate.Verdict {
	case landing.VerdictMerge:
		return f.land(ctx, a, head, gate)
	case landing.VerdictRedispatch:
		switch gate.Reason {
		case "merge-conflict":
			return f.keeper.ConflictRound(ctx, a.PR, a.Issue)
		case "queue-ejected":
			return f.queueRound(ctx, gate)
		case "ci-failed":
			return f.ciRound(ctx, a, gate)
		}
	case landing.VerdictWait:
		switch gate.Reason {
		case "ci-failed":
			return f.ciRound(ctx, a, gate)
		case "awaiting-human-merge":
			return f.humanMerge(ctx, a, gate)
		}
		if gate.Reason == "queued" {
			return f.drainQueue(ctx, gate)
		}
		if gate.Reason == "ci-pending" || gate.Reason == "ci-rerun" {
			ci, err := f.e.ciRun(ctx, "pr")
			if err != nil || ci == nil {
				return loopError("state-unavailable")
			}
			if gate.Reason == "ci-pending" {
				err = ci.Park(a.PR, a.Issue, head, "merge")
			} else {
				err = ci.Clear(a.PR, a.Issue, head)
			}
			if err != nil {
				return loopError("state-unavailable")
			}
		}
	case landing.VerdictHandoff:
		return f.humanMerge(ctx, a, gate)
	case landing.VerdictBlock:
	default:
		return loopError("state-unavailable")
	}
	return f.gateEnd(ctx, a, gate)
}

// Re-route, never reapply a gate's writes. An enqueue, an uncertain write
// or an owner decision remains terminal even when its reason sounds transient.
func (f *foreground) gateEnd(ctx context.Context, a router.Action, gate landing.GateResult) bookkeeping.Step {
	if gate.Queue == "" && len(gate.Warnings) == 0 && len(gate.Writes) == 0 {
		retry := false
		switch gate.Verdict {
		case landing.VerdictRedispatch:
			retry = gate.Reason == "stale-approvals" || gate.Reason == "draft-pr"
		case landing.VerdictWait:
			switch gate.Reason {
			case "ci-pending", "ci-rerun", "base-synced", "rate-limited", "conflict-check-unverified", "approvals-missing":
				retry = true
			}
		}
		if retry && (f.opt.WaitRetry || gate.Reason == "ci-pending" && f.opt.Issue == 0) {
			return f.wait(ctx, router.Action{Kind: router.Wait, Reason: gate.Reason, PR: a.PR, Issue: a.Issue, RetryAfter: int(gate.RetryAfter / time.Second)})
		}
	}
	return loopStop(gateLine(gate))
}

// Re-read the same trusted marker before selecting a developer round. An
// ejection at a superseded head or an ordinary queue leave is not a red CI.
func (f *foreground) queueRound(ctx context.Context, gate landing.GateResult) bookkeeping.Step {
	trust := review.Trust{Verify: len(gate.QueueAuthors) > 0, Authors: gate.QueueAuthors}
	mark, err := f.e.queueMark(ctx, strconv.Itoa(gate.PR), trust)
	if err != nil {
		var stop *landing.StopError
		if errors.As(err, &stop) {
			return loopError(stop.Reason)
		}
		return f.providerReadFailure(ctx, err)
	}
	if mark.Kind != queue.MarkerEjected || mark.Base != gate.Base || mark.Head != gate.Head || mark.LeaveReason != "" {
		return loopError("queue-state-unverified")
	}
	f.candidate = mark.FailedSHA
	why := mark.Failure
	if f.candidate != "" {
		why = ""
	}
	return roundStep(bookkeeping.QueueRound(gate.PR, gate.Issue, why))
}

func gateLine(r landing.GateResult) string {
	parts := []string{"verdict=" + r.Verdict.String()}
	if len(r.Recovered) > 0 {
		parts = append(parts, "recovered="+strings.Join(r.Recovered, ","))
	}
	parts = append(parts, r.Notes...)
	if r.Reason != "" {
		parts = append(parts, "reason="+r.Reason)
	}
	switch r.Reason {
	case "approvals-missing":
		if len(r.Missing) > 0 {
			parts = append(parts, "missing="+strings.Join(r.Missing, ","))
		}
		if len(r.NeverApproved) > 0 {
			parts = append(parts, "never_approved="+strings.Join(r.NeverApproved, ","))
		}
	case "stale-approvals":
		if len(r.Stale) > 0 {
			parts = append(parts, "stale="+strings.Join(r.Stale, ","))
		}
	case "ci-rerun":
		parts = append(parts, "attempt="+strconv.Itoa(r.Attempt))
	case "rate-limited":
		parts = append(parts, "retry_after_s="+strconv.Itoa(int(r.RetryAfter/time.Second)))
	}
	return strings.Join(parts, " ")
}

// A queue handoff needs the same complete review as a direct merge. Check
// before Grant copies the labels: an absent set is not an empty one.
func gateSnapshot(gate landing.GateResult, pr, issue int, head, base string) bool {
	return snapshotFault(gate, pr, issue, head, base) == ""
}

// snapshotFault is the first reason gateSnapshot refuses gate, as a bounded
// detail word, or "" when the snapshot holds (#1751).
func snapshotFault(gate landing.GateResult, pr, issue int, head, base string) string {
	for _, labels := range [][]string{gate.PRLabels, gate.IssueLabels} {
		if labels == nil {
			return detailLabelsMissing
		}
		for _, label := range labels {
			if label == "" || label == bookkeeping.LabelBlocked || label == bookkeeping.LabelNeedsOwner || strings.ContainsAny(label, "\x00\r\n") {
				return detailLabelsBlocked
			}
		}
	}
	switch {
	case gate.PR != pr || gate.Issue != issue:
		return detailSnapshotBad
	case gate.Base != base:
		return detailBaseChanged
	case !landing.ValidHead(gate.Head) || (head != "" && gate.Head != head):
		return detailHeadMoved
	case len(gate.Missing) > 0 || len(gate.Stale) > 0 || len(gate.NeverApproved) > 0:
		return detailApprovalsLack
	case gate.Reason != "" || len(gate.Writes) > 0 || len(gate.Conflicts) > 0:
		return detailSnapshotBad
	}
	return ""
}

func authorizeRoute(a router.Action, head, base string, gate landing.GateResult) (landing.Authorization, error) {
	if a.Kind != router.Merge || head == "" || gate.Queue != "" || !gateSnapshot(gate, a.PR, a.Issue, head, base) {
		return landing.Authorization{}, landing.ErrUnauthorized
	}
	grant, err := gate.Grant()
	if err != nil {
		return landing.Authorization{}, err
	}
	return landing.Authorize(grant)
}

func (f *foreground) land(ctx context.Context, a router.Action, head string, gate landing.GateResult) bookkeeping.Step {
	auth, err := authorizeRoute(a, head, f.e.Base, gate)
	if err != nil {
		return loopError("merge-failed recovery=unverified detail=" + authorizeDetail(a, head, f.e.Base, gate))
	}
	if s := f.beforeWrite(ctx, a.Issue); s.Kind != "" {
		return s
	}
	// The last read before the merge request: a developer question that came
	// up since the gate still holds the PR (#1766).
	if held, err := f.e.questionHold(ctx, a.PR, a.Issue); err != nil {
		return loopError("state-unavailable")
	} else if held != "" {
		return loopStop(gateLine(landing.GateResult{Verdict: landing.VerdictWait, Reason: held}))
	}
	// Land owns locking, the second gate, the durable intent and the only
	// merge request. Only a proven non-write may restart routing.
	var notes landingTrouble
	r, err := f.e.Landing.Land(context.WithValue(notes.keep(ctx), landingDriverKey{}, f), auth, f.opt.Issue, f.opt.WaitRetry)
	if r.Holder == nil && (r.Outcome != landing.OutcomeLanded || r.Pending || err != nil) {
		notes.tell(f.e.Warn)
	}
	f.warnings(r.Warnings)
	f.postMerge(r.Post)
	if r.Holder != nil && err == nil {
		return f.holder(ctx, a.Issue, r, &notes)
	}
	switch {
	case err != nil:
	case r.Outcome == landing.OutcomeArmed:
		return loopStop(fmt.Sprintf("action=wait reason=auto-merge-armed pr=%d issue=%d head=%s", a.PR, a.Issue, head))
	case r.Outcome == landing.OutcomeHumanMerge && !r.Pending:
		// The refusal is stored for this head: the same gate now labels it.
		return f.merge(ctx, a)
	}
	if r.Merged {
		fmt.Fprintf(f.opt.Stdout, "merged=pr=%d\n", a.PR)
	}
	if !r.Merged && !r.Pending && !r.Sent {
		if errors.Is(err, context.Canceled) {
			if s := f.stopped(ctx); s.Kind != "" {
				return s
			}
		}
		if err == nil && (r.Outcome == landing.OutcomeWait || r.Outcome == landing.OutcomeRegate) {
			// AcquireBase already waited up to five times and let go of the
			// lease. If the holder left, start over with a fresh gate.
			if r.Outcome == landing.OutcomeRegate && f.opt.WaitRetry && len(r.Warnings) == 0 {
				f.retry.again = true
				return loopNext()
			}
			return loopStop(fmt.Sprintf("action=wait reason=landing-busy pr=%d issue=%d", a.PR, a.Issue))
		}
	}
	// An explicit rate-limit refusal retires the intent. No other sent
	// request is eligible for automatic retry, even if the transport failed.
	if f.opt.WaitRetry && err == nil && !r.Merged && !r.Pending && len(r.Warnings) == 0 && r.Outcome == landing.OutcomeRateLimited &&
		(!r.Sent || r.ExitCode == landing.ExitRateLimited) {
		return f.wait(ctx, router.Action{Kind: router.Wait, Reason: router.WaitRateLimited, PR: a.PR, Issue: a.Issue, RetryAfter: int(r.RetryAfter / time.Second)})
	}
	s := landingStep(a.PR, f.opt.Issue != 0, r, err)
	if r.Outcome == landing.OutcomeLanded && r.Merged && !r.Pending && err == nil {
		ci, err := f.e.ciRun(ctx, "pr")
		if err != nil || ci == nil || ci.Clear(a.PR, a.Issue, head) != nil {
			fmt.Fprintf(f.opt.Stdout, "warn reason=ci-record pr=%d\n", a.PR)
		}
		checkpointStage(ctx, "merged", a.Issue, a.PR)
	}
	return s
}

// pendingSteps names the bookkeeping steps a confirmed merge left for later.
func pendingSteps(warnings []landing.Warning) string {
	var steps []string
	for _, w := range warnings {
		step, ok := strings.CutPrefix(w.Detail, "step=")
		if ok && (w.Reason == "landing-retry" || w.Reason == "landing-retries-exhausted") && !slices.Contains(steps, step) {
			steps = append(steps, step)
		}
	}
	if len(steps) == 0 {
		return ""
	}
	return " steps=" + strings.Join(steps, ",")
}

func landingStep(pr int, targeted bool, r landing.Result, err error) bookkeeping.Step {
	if r.Merged {
		merged := "merged pr=" + strconv.Itoa(pr)
		if err != nil || r.Pending || r.Outcome != landing.OutcomeLanded {
			if r.Post != nil {
				for _, co := range r.Post.Checkouts {
					if co.State == landing.CheckoutFailed {
						return loopStop(merged + " reason=checkout-return-failed")
					}
				}
			}
			if err == nil && r.Outcome == landing.OutcomeIncomplete {
				// The merge is confirmed; only bookkeeping is left, and the next
				// run settles those steps from the receipt without merging (#1755).
				return loopStop(merged + " reason=bookkeeping-pending" + pendingSteps(r.Warnings))
			}
			return loopStop(merged + " reason=merge-failed recovery=unverified detail=" + detailOutcomeUnknown)
		}
		if targeted {
			return loopStop(merged)
		}
		return loopNext()
	}
	if r.Pending || err != nil || r.Outcome == landing.OutcomeUnverified {
		detail := r.Reason
		if detail == "merge-failed" {
			detail = ""
		}
		return loopError("merge-failed recovery=unverified detail=" + safeDetail(detail, detailOutcomeUnknown))
	}
	switch r.Outcome {
	case landing.OutcomeWait, landing.OutcomeRegate:
		return loopStop("action=wait reason=landing-busy")
	case landing.OutcomeBusy:
		return loopError("merge-failed recovery=busy")
	case landing.OutcomeRateLimited:
		return loopStop(fmt.Sprintf("action=wait reason=rate-limited retry_after_s=%d", r.RetryAfter/time.Second))
	default:
		return loopError("merge-failed" + refusalDetail(r))
	}
}

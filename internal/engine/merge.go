package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/review"
	"github.com/benmarte/talos/internal/router"
)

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
	r, err := f.e.Landing.Recover(ctx, f.opt.Issue, f.opt.WaitRetry)
	f.warnings(r.Warnings)
	f.postMerge(r.Post)
	if ctx.Err() != nil {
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
	return loopError("merge-failed recovery=unverified")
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
	if s := f.observe(ctx, f.keeper.RedCheckOwed(ctx, a.PR, a.Issue)); s.Kind != bookkeeping.StepNext {
		return s
	}
	head, s := f.head(ctx, a.PR)
	if s.Kind != "" {
		return s
	}
	if s := f.beforeWrite(ctx, a.Issue); s.Kind != "" {
		return s
	}
	gate, err := f.e.MergeGate(ctx, a.PR, a.Issue, head)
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
		}
	case landing.VerdictWait:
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
		// The queue or a stamp recovery may have made a write. In particular,
		// an enqueue failure must not be treated as permission to merge.
		if f.opt.WaitRetry && len(gate.Warnings) == 0 {
			switch gate.Reason {
			case "ci-pending", "ci-rerun", "base-synced", "rate-limited", "conflict-check-unverified":
				return f.wait(ctx, router.Action{Kind: router.Wait, Reason: gate.Reason, PR: a.PR, Issue: a.Issue, RetryAfter: int(gate.RetryAfter / time.Second)})
			}
		}
	case landing.VerdictHandoff, landing.VerdictBlock:
	default:
		return loopError("state-unavailable")
	}
	return loopStop(gateLine(gate))
}

var candidateLine = regexp.MustCompile(`^Failing check: .* on candidate \S+ at ([0-9a-f]{40}):(?: \S*)?$`)

// Only a single ejection marker for this base and head can select candidate
// logs. Never read a check name, link or command from a quoted failure excerpt.
func (f *foreground) queueRound(ctx context.Context, gate landing.GateResult) bookkeeping.Step {
	data, err := f.e.Gate.Do(ctx, "read-comments", []string{strconv.Itoa(gate.PR)}, nil)
	if err != nil {
		return f.providerReadFailure(ctx, err)
	}
	comments, err := review.ParseComments(data)
	if err != nil {
		return loopError("comments-unreadable")
	}
	trust := review.Trust{Verify: len(gate.QueueAuthors) > 0, Authors: gate.QueueAuthors}
	var row, why, candidate string
	count := 0
	for _, line := range review.NewestQueueMarker(comments, trust) {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "queue:"):
			if row != "" {
				return loopError("queue-state-unverified")
			}
			row = line
		case leaveLine.MatchString(line):
			return loopError("queue-state-unverified")
		case strings.HasPrefix(line, "Failing check: merge.queue_precheck (exit "):
			why = "precheck"
		case strings.HasPrefix(line, "Failing check: candidate timeout:"):
			why = "timeout"
		default:
			if m := candidateLine.FindStringSubmatch(line); m != nil {
				count++
				candidate = m[1]
			}
		}
	}
	m := ejectedLine.FindStringSubmatch(row)
	if m == nil || m[1] != gate.Base || m[2] != gate.Head {
		return loopError("queue-state-unverified")
	}
	if count == 1 {
		f.candidate, why = candidate, ""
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
		parts = append(parts, "missing="+strings.Join(r.Missing, ","))
		if len(r.NeverApproved) > 0 {
			parts = append(parts, "never_approved="+strings.Join(r.NeverApproved, ","))
		}
	case "stale-approvals":
		parts = append(parts, "stale="+strings.Join(r.Stale, ","))
	case "ci-rerun":
		parts = append(parts, "attempt="+strconv.Itoa(r.Attempt))
	case "rate-limited":
		parts = append(parts, "retry_after_s="+strconv.Itoa(int(r.RetryAfter/time.Second)))
	}
	return strings.Join(parts, " ")
}

// Check the snapshot before Grant makes its copy: converting a missing label
// set to an empty slice must not make an incomplete gate authoritative.
func authorizeRoute(a router.Action, head, base string, gate landing.GateResult) (landing.Authorization, error) {
	if gate.Reason != "" || len(gate.Conflicts) != 0 {
		return landing.Authorization{}, landing.ErrUnauthorized
	}
	if a.Kind != router.Merge || gate.PR != a.PR || gate.Issue != a.Issue || gate.Head != head || gate.Base != base ||
		gate.PRLabels == nil || gate.IssueLabels == nil || gate.Queue != "" || len(gate.Writes) != 0 ||
		len(gate.Missing) != 0 || len(gate.Stale) != 0 || len(gate.NeverApproved) != 0 {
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
		return loopError("merge-failed recovery=unverified")
	}
	if s := f.beforeWrite(ctx, a.Issue); s.Kind != "" {
		return s
	}
	// Land owns locking, the second gate, the durable intent and the only
	// merge request. Only a proven non-write may restart routing.
	r, err := f.e.Landing.Land(ctx, auth, f.opt.Issue, f.opt.WaitRetry)
	f.warnings(r.Warnings)
	f.postMerge(r.Post)
	if r.Merged {
		fmt.Fprintf(f.opt.Stdout, "merged=pr=%d\n", a.PR)
	}
	if f.opt.WaitRetry && err == nil && !r.Merged && !r.Pending && len(r.Warnings) == 0 {
		switch r.Outcome {
		case landing.OutcomeWait, landing.OutcomeRegate:
			return f.wait(ctx, router.Action{Kind: router.Wait, Reason: "landing-busy", PR: a.PR, Issue: a.Issue})
		case landing.OutcomeRateLimited:
			return f.wait(ctx, router.Action{Kind: router.Wait, Reason: router.WaitRateLimited, PR: a.PR, Issue: a.Issue, RetryAfter: int(r.RetryAfter / time.Second)})
		}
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
			return loopStop(merged + " reason=merge-failed recovery=unverified")
		}
		if targeted {
			return loopStop(merged)
		}
		return loopNext()
	}
	if r.Pending || err != nil || r.Outcome == landing.OutcomeUnverified {
		return loopError("merge-failed recovery=unverified")
	}
	switch r.Outcome {
	case landing.OutcomeWait, landing.OutcomeRegate:
		return loopStop("action=wait reason=landing-busy")
	case landing.OutcomeBusy:
		return loopError("merge-failed recovery=busy")
	case landing.OutcomeRateLimited:
		return loopStop(fmt.Sprintf("action=wait reason=rate-limited retry_after_s=%d", r.RetryAfter/time.Second))
	default:
		return loopError("merge-failed")
	}
}

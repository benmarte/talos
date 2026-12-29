package engine

import (
	"context"
	"errors"
	"strings"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/queue"
)

type queueLanding struct{ e *Engine }

var _ queue.Lander = queueLanding{}

// The queue owns one claim for the entire drain. A successful recovery belongs
// to that claim alone, never to a later claim by the same process.
type queueBaseLock struct {
	*landing.BaseLock
	service   *landing.Service
	base      string
	recovered bool
}

func (l *queueBaseLock) Held() bool { return l != nil && l.HeldFor(l.base) }

func (e *Engine) queueBase(ctx context.Context, req queue.LockRequest) (queue.BaseLock, bool, error) {
	if e.Landing == nil || req.Base != e.Base {
		return nil, false, errors.New("queue: landing unavailable for this base")
	}
	lock, err := e.Landing.TryQueueBase(ctx, req.Base, req.GitDir, req.Path)
	if err != nil || lock == nil {
		return nil, false, err
	}
	return &queueBaseLock{BaseLock: lock, service: e.Landing, base: req.Base}, true, nil
}

func (q queueLanding) claim(base string, lock queue.BaseLock) *queueBaseLock {
	l, ok := lock.(*queueBaseLock)
	if !ok || l == nil || l.service != q.e.Landing || base != q.e.Base || base != l.base || !l.Held() {
		return nil
	}
	return l
}

func (q queueLanding) Recover(ctx context.Context, base string, lock queue.BaseLock) (queue.Recovered, error) {
	var out queue.Recovered
	l := q.claim(base, lock)
	if l == nil {
		return out, errors.New("queue: landing lock not held")
	}
	l.recovered = false
	if err := ctx.Err(); err != nil {
		return out, err
	}
	r := l.service.RecoverHeld(withNestedNotes(ctx, "gate"), l.BaseLock, 0)
	out.Warnings = q.warnings(r.Warnings, r.Post)
	if err := ctx.Err(); err != nil {
		return out, err
	}
	switch r.State {
	case landing.RecoveryNone, landing.RecoveryRetired:
	case landing.RecoveryDone:
		out.PR, out.Issue = r.Record.PR, r.Record.Lead
	default:
		return out, errors.New("queue: prior landing unresolved")
	}
	if !l.Held() {
		return out, errors.New("queue: landing lock lost during recovery")
	}
	l.recovered = true
	return out, nil
}

func (q queueLanding) Land(ctx context.Context, req queue.LandRequest) queue.LandResult {
	l := q.claim(req.Base, req.Lock)
	if l == nil || !l.recovered || ctx.Err() != nil {
		return queue.LandResult{Outcome: queue.LandHeld, Reason: "landing-unverified"}
	}
	// Authorize also accepts direct merges. Never let an incomplete queue
	// proof fall through to that path; the tree is for this member's prefix,
	// not necessarily the tree of the last commit of the green candidate.
	if req.BaseSHA == "" || req.Tree == "" || req.Candidate == "" || !landing.ValidHead(req.CandidateSHA) {
		return queue.LandResult{Outcome: queue.LandRefused, Reason: "candidate-unverified"}
	}
	// A developer question on this member's PR holds it (#1766). Nothing is
	// sent; the queue cut skips it in its next pass and lands the others.
	if held, err := q.e.questionHold(ctx, req.PR, req.Issue); err != nil || held != "" {
		return queue.LandResult{Outcome: queue.LandHeld, Reason: bookkeeping.HoldQuestion}
	}
	auth, err := landing.Authorize(landing.Grant{
		Verdict: landing.VerdictMerge, PR: req.PR, Issue: req.Issue, Head: req.Head,
		Base: req.Base, BaseSHA: req.BaseSHA, Tree: req.Tree,
		PRLabels: req.PRLabels, IssueLabels: req.IssueLabels,
	})
	if err != nil {
		return queue.LandResult{Outcome: queue.LandRefused, Reason: "unauthorized"}
	}
	// Merge repeats the active approval checks, journals the intent, and
	// guards the last reads under the same lock. Never reacquire it via Land.
	l.recovered = false
	r, err := l.service.Merge(withNestedNotes(ctx, "gate"), l.BaseLock, auth)
	out := queue.LandResult{Reason: r.Reason, Warnings: q.warnings(r.Warnings, r.Post)}
	switch r.Outcome {
	case landing.OutcomeLanded, landing.OutcomeIncomplete:
		out.Outcome, out.Commit = queue.LandLanded, r.Commit
		out.Unfinished = r.Pending || r.Outcome == landing.OutcomeIncomplete || err != nil
		out.CheckoutFailed = r.Post == nil || len(r.Post.Checkouts) == 0
		if r.Post != nil {
			for _, c := range r.Post.Checkouts {
				if c.State == landing.CheckoutFailed {
					out.CheckoutFailed = true
				}
			}
		}
		l.recovered = !out.Unfinished
	case landing.OutcomeBusy, landing.OutcomeWait, landing.OutcomeRegate:
		out.Outcome = queue.LandHeld
	case landing.OutcomeRefused, landing.OutcomeNotMerged:
		out.Outcome = queue.LandRefused
		if r.Pending || r.Reason == "batch-members-unreadable" || r.Reason == "landing-interrupted" || r.Reason == "landing-lock-unavailable" {
			out.Outcome = queue.LandHeld
		}
		// The base failed the final guard, here or in merge-pr before it sent
		// anything: the queue names a moved base apart from an unread tip.
		if reason := baseRefusal(r); reason != "" && out.Outcome == queue.LandRefused {
			out.Reason = reason
		}
	case landing.OutcomeRateLimited:
		out.Outcome, out.RetryAfter = queue.LandRateLimited, r.RetryAfter
	default:
		out.Outcome = queue.LandUnknown
	}
	return out
}

// baseRefusal is base-moved or base-unverified when the final guard refused the
// base, else "".
func baseRefusal(r landing.Result) string {
	reason := r.Reason
	if reason == "merge-refused" {
		reason = r.Refusal.Reason
	}
	if reason == "base-moved" || reason == "base-unverified" {
		return reason
	}
	return ""
}

func (q queueLanding) warnings(warnings []landing.Warning, post *landing.PostMerge) []string {
	var lines []string
	add := func(ws []landing.Warning) {
		for _, w := range ws {
			// Branch names come from the provider and need not be safe to log.
			if w.Reason == "branch-left" {
				w.Detail = ""
			}
			lines = append(lines, strings.TrimPrefix(w.String(), "warn "))
		}
	}
	add(warnings)
	if post != nil {
		add(post.Warnings)
		for _, work := range post.SavedWork {
			line := bookkeeping.Render([]bookkeeping.Line{{Key: "saved_work", Value: work}})
			decisionWarning(q.e.Warn, strings.TrimSuffix(line, "\n"))
		}
	}
	return lines
}

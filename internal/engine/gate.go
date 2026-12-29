package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/benmarte/talos/internal/landing"
)

// Keep the protection note in the machine answer at the draft step, rather
// than reporting it to stderr on every policy read.
func (e *Engine) mergeDecisions(ctx context.Context, issue int) (Decisions, string, error) {
	policy := *e
	var note string
	policy.Warn = func(line string) {
		if base, ok := strings.CutPrefix(line, "note reason=queue-ci-protected base="); ok && queueNoteBase.MatchString(base) {
			note = line
		} else if !strings.HasPrefix(line, "pipeline: merge.queue_ci") {
			// Why that setting does not apply is for `talos env` to say, not
			// for every gate and queue pass.
			decisionWarning(e.Warn, line)
		}
	}
	d, err := policy.Decisions(ctx, issue)
	return d, note, err
}

// MergeGate runs the gate's own writes, including a configured queue, but
// never grants or performs a merge. A direct merge is a separate decision.
func (e *Engine) MergeGate(ctx context.Context, pr, issue int, head string) (landing.GateResult, error) {
	req := landing.GateRequest{PR: pr, Issue: issue, Head: head}
	if !req.Valid() {
		return landing.GateResult{}, &landing.StopError{Reason: "usage"}
	}
	if e.mergeReadOnly() {
		return landing.GateResult{}, &landing.StopError{Reason: "result-readonly"}
	}
	if e.Landing == nil || e.Gate == nil || e.Config == nil {
		return landing.GateResult{}, &landing.StopError{Reason: "state-unavailable"}
	}
	// A developer question on this PR (#1766) holds it before any stamp,
	// enqueue or merge, whatever its labels and approvals say.
	if held, err := e.questionHold(ctx, pr, issue); err != nil {
		if ctx.Err() != nil {
			return landing.GateResult{}, ctx.Err()
		}
		return landing.GateResult{}, &landing.StopError{Reason: "state-unavailable"}
	} else if held != "" {
		return landing.GateResult{Verdict: landing.VerdictWait, Reason: held, PR: pr, Issue: issue}, nil
	}
	d, note, err := e.mergeDecisions(ctx, issue)
	if err != nil {
		if ctx.Err() != nil {
			return landing.GateResult{}, ctx.Err()
		}
		return landing.GateResult{}, &landing.StopError{Reason: "draft-resolve-failed"}
	}
	req.DraftFlow, req.CIParallel, req.QueueCINote = d.Draft, d.ParallelCI, note
	r, err := e.Landing.Gate(ctx, req)
	if err != nil {
		return landing.GateResult{}, err
	}
	if r.Reason == "blocked-label" || r.Reason == "needs-owner-label" || r.Reason == "rate-limited" {
		return r, nil
	}
	if set, _ := e.Config.Has("roles.required_when"); set {
		record, err := e.Gate.RecordRoles(ctx, pr, r.Head)
		if err != nil {
			decisionWarning(e.Warn, err.Error())
		}
		if len(record.Mismatch) > 0 {
			decision := record.Decision
			r = landing.GateResult{PR: pr, Issue: issue, Head: r.Head, Base: r.Base, PRLabels: r.PRLabels, IssueLabels: r.IssueLabels}
			r.PlanBlock("roles-decision-mismatch", fmt.Sprintf("Review roles decision mismatch: the decision recorded for head %s skips %s, but the merge gate's own check requires %s (reason: %s). The current decision is recorded above; clear pipeline:blocked to continue, with the roles run if they are needed.",
				r.Head, strings.Join(record.Mismatch, ","), strings.Join(decision.Roles, ","), decision.Reason), fmt.Sprintf("review roles decision mismatch for PR #%d", pr))
		}
	}
	// Lost stamps precede any sync. Rejudge after a successful recovery,
	// without rebinding the head or issuing a second recovery on a lagging read.
	if n := stampWrites(r.Writes); n > 0 {
		results, err := e.Landing.Apply(ctx, r.Writes[:n])
		if err != nil {
			return landing.GateResult{}, err
		}
		r.Writes = r.Writes[n:]
		var recovered []string
		for _, result := range results {
			if result.Err == nil && !result.Skipped {
				recovered = append(recovered, result.Write.Args[1])
			}
		}
		if len(recovered) > 0 {
			req.Head, req.AfterRecovery = r.Head, true
			never := r.NeverApproved
			r, err = e.Landing.Gate(ctx, req)
			if err != nil {
				return landing.GateResult{}, err
			}
			r.Recovered = recovered
			if r.Reason == "approvals-missing" {
				r.NeverApproved = never
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return landing.GateResult{}, err
	}
	if r.Verdict == landing.VerdictEnqueue {
		if err := e.enqueue(ctx, req, &r, d.QueueCI); err != nil {
			return landing.GateResult{}, err
		}
		return r, nil
	}
	dropDriverWrites(ctx, &r)
	if len(r.Writes) != 0 {
		results, err := e.Landing.Apply(ctx, r.Writes)
		if err != nil {
			return landing.GateResult{}, err
		}
		r.Writes = nil
		r.Verdict, r.Reason = r.After(results)
		if r.Verdict == landing.VerdictNone {
			return landing.GateResult{}, &landing.StopError{Reason: r.Reason}
		}
		for _, result := range results {
			if result.Err == nil || result.Skipped {
				continue
			}
			switch result.Write.Verb {
			case "label-pr":
				r.Warnings = append(r.Warnings, landing.Warning{Reason: "label-failed"})
			case "comment-pr":
				r.Warnings = append(r.Warnings, landing.Warning{Reason: "comment-failed"})
			}
		}
	}
	return r, nil
}

func stampWrites(writes []landing.PlannedWrite) int {
	for i, w := range writes {
		if w.Verb != "post-approval" {
			return i
		}
	}
	return len(writes)
}

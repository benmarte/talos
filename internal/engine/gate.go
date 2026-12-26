package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/provider"
	"github.com/benmarte/talos/internal/review"
)

// MergeGate runs the gate's own writes, including a configured queue, but
// never grants or performs a merge. A direct merge is a separate decision.
func (e *Engine) MergeGate(ctx context.Context, pr, issue int, head string) (landing.GateResult, error) {
	req := landing.GateRequest{PR: pr, Issue: issue, Head: head}
	if !req.Valid() {
		return landing.GateResult{}, &landing.StopError{Reason: "usage"}
	}
	if e.Landing == nil {
		return landing.GateResult{}, &landing.StopError{Reason: "state-unavailable"}
	}
	// The protection note belongs in the answer, and only if the gate gets
	// as far as the draft check. Keep this invocation's diagnostics local.
	policy := *e
	policy.Warn = func(line string) {
		if base, ok := strings.CutPrefix(line, "note reason=queue-ci-protected base="); ok && queueNoteBase.MatchString(base) {
			req.QueueCINote = line
		} else {
			decisionWarning(e.Warn, line)
		}
	}
	d, err := policy.Decisions(ctx, issue)
	if err != nil {
		if ctx.Err() != nil {
			return landing.GateResult{}, ctx.Err()
		}
		return landing.GateResult{}, &landing.StopError{Reason: "draft-resolve-failed"}
	}
	req.DraftFlow, req.CIParallel = d.Draft, d.ParallelCI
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
		if err := e.enqueue(ctx, &r, d.QueueCI); err != nil {
			return landing.GateResult{}, err
		}
	}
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

func (e *Engine) enqueue(ctx context.Context, r *landing.GateResult, ci string) error {
	pr := strconv.Itoa(r.PR)
	r.Verdict = landing.VerdictWait
	if r.Base == "" || r.Base != e.Base || e.Gate == nil {
		r.Reason = "queue-state-unverified"
		return nil
	}
	switch r.Queue {
	case "provider":
		// Even an ambiguous failure may have queued the PR. Never retry the
		// mutation on another transport or fall back to a direct merge.
		_, err := e.Gate.Do(ctx, "enqueue-pr", []string{pr, "--sha", r.Head}, nil)
		switch provider.ExitCode(err) {
		case 0:
			r.Reason = "provider-queued"
		case 2:
			r.Verdict, r.Reason = landing.VerdictBlock, "merge-queue-unsupported"
		case 3:
			r.Verdict, r.Reason = landing.VerdictBlock, "merge-queue-disabled"
		case 4:
			r.Reason = "provider-dropped"
		default:
			r.Reason = "enqueue-failed"
		}
		return nil
	case "talos":
		if decisionKey(e.Config, "merge.queue") == "native" {
			r.Notes = append(r.Notes, "note merge.queue: native: vcs.provider "+decisionKey(e.Config, "vcs.provider")+" has no native merge queue; using merge.queue: talos")
		}
	default:
		r.Verdict, r.Reason = landing.VerdictBlock, "merge-queue-unsupported"
		return nil
	}
	trust := review.Trust{Verify: len(r.QueueAuthors) != 0, Authors: r.QueueAuthors}
	mark, err := e.queueMark(ctx, pr, trust)
	if provider.ExitCode(err) == landing.ExitRateLimited {
		r.RateLimited(err)
		return nil
	}
	if err != nil {
		return &landing.StopError{Reason: "comments-unreadable"}
	}
	if mark.corrupt {
		r.Reason = "queue-state-unverified"
		return nil
	}
	left := ""
	if mark.base == r.Base && mark.head == r.Head {
		switch {
		case !mark.ejected:
			r.Reason = "queued"
			return nil
		case mark.reason == "":
			r.Verdict, r.Reason = landing.VerdictRedispatch, "queue-ejected"
			return nil
		case mark.left >= 2:
			r.PlanBlock("queue-left-twice", fmt.Sprintf("**Merge queue:** PR #%d left the queue twice at head `%s` on base `%s` (last reason: %s), so Talos does not queue it again at this head. Push a fix or sync it with `%s` (a new head), then remove `pipeline:blocked`.", r.PR, r.Head, r.Base, mark.reason, r.Base), fmt.Sprintf("PR #%d left the merge queue twice at one head", r.PR))
			return nil
		case mark.left == 1:
			left = " left=1"
		}
	}
	position := e.queuePosition(ctx, r.PR, trust)
	if err := ctx.Err(); err != nil {
		return err
	}
	now := time.Now().UTC()
	body := fmt.Sprintf("**Approved and waiting to merge into `%s`.** Talos merges it by itself when its turn comes.\n\nqueue: base=%s head=%s eligible=%s%s\nState: queued%s.\n", r.Base, r.Base, r.Head, now.Format(time.RFC3339), left, position)
	out, err := e.Gate.Do(ctx, "upsert-pr-comment", []string{pr, "--marker", "queue", "--body-file", "-"}, []byte(body))
	switch provider.ExitCode(err) {
	case 0:
		r.Reason = "queued"
		if text := string(out); strings.Contains(text, "comment=created") || strings.Contains(text, "comment=updated") {
			e.queueEvent(ctx, r, ci, now)
		}
	case 2:
		return &landing.StopError{Reason: "unsupported-verb:upsert-pr-comment"}
	case landing.ExitRateLimited:
		r.RateLimited(err)
	default:
		r.Reason = "queue-state-unverified"
	}
	return nil
}

type queueMark struct {
	base, head, reason string
	left               int
	ejected, corrupt   bool
}

var (
	queuedLine  = regexp.MustCompile(`^queue: base=(\S+) head=([0-9a-f]{40}) eligible=([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z)(?: left=[0-9]+)?(?: timeouts=[0-9]+)?$`)
	ejectedLine = regexp.MustCompile(`^queue: ejected base=(\S+) head=([0-9a-f]{40})(?: left=([0-9]+))?$`)
	leaveLine   = regexp.MustCompile(`^State: ejected\. Reason: (merge conflict|apply failed|held by)\b`)
)

func (e *Engine) queueMark(ctx context.Context, pr string, trust review.Trust) (queueMark, error) {
	data, err := e.Gate.Do(ctx, "read-comments", []string{pr}, nil)
	if err != nil {
		return queueMark{}, err
	}
	comments, err := review.ParseComments(data)
	if err != nil {
		return queueMark{}, err
	}
	lines := review.NewestQueueMarker(comments, trust)
	if lines == nil {
		return queueMark{}, nil
	}
	var row, reason string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "queue:") {
			if row != "" {
				return queueMark{corrupt: true}, nil
			}
			row = line
		}
		if reason == "" {
			if m := leaveLine.FindStringSubmatch(line); m != nil {
				reason = m[1]
			}
		}
	}
	if m := ejectedLine.FindStringSubmatch(row); m != nil {
		left := 1
		if m[3] != "" {
			// The only meaningful distinction above one is that we must block.
			n, _ := strconv.ParseUint(m[3], 10, 8)
			left = int(min(n, 99))
		}
		return queueMark{base: m[1], head: m[2], ejected: true, left: left, reason: reason}, nil
	}
	if m := queuedLine.FindStringSubmatch(row); m != nil {
		if at, err := time.Parse(time.RFC3339, m[3]); err == nil && at.Year() > 0 {
			return queueMark{base: m[1], head: m[2]}, nil
		}
	}
	return queueMark{corrupt: true}, nil
}

// The position is best effort. An unreadable list or head loses the number,
// not the mark. Count only live heads with a trusted marker for this base.
func (e *Engine) queuePosition(ctx context.Context, pr int, trust review.Trust) string {
	data, err := e.Gate.Do(ctx, "list-prs", nil, nil)
	var pulls []struct {
		Number int    `json:"number"`
		Base   string `json:"baseRefName"`
	}
	if err != nil || json.Unmarshal(data, &pulls) != nil || pulls == nil {
		return ""
	}
	position, read, skipped := 1, false, false
	for _, pull := range pulls {
		if pull.Base != e.Base || pull.Number <= 0 {
			continue
		}
		if pull.Number == pr {
			read = true // the gate just read this PR's marker
			continue
		}
		n := strconv.Itoa(pull.Number)
		out, err := e.Gate.Do(ctx, "pr-head", []string{n}, nil)
		head := strings.TrimRight(string(out), "\n")
		if err != nil || !landing.ValidHead(head) {
			return ""
		}
		mark, err := e.queueMark(ctx, n, trust)
		if provider.ExitCode(err) == landing.ExitRateLimited {
			return ""
		}
		if err != nil || mark.corrupt {
			skipped = true
			continue
		}
		read = true
		if !mark.ejected && mark.base == e.Base && mark.head == head {
			position++
		}
	}
	if !read && skipped {
		return ""
	}
	return ", position " + strconv.Itoa(position)
}

func (e *Engine) queueEvent(ctx context.Context, r *landing.GateResult, ci string, now time.Time) {
	repo, _ := e.Config.Text("repo")
	if repo == "" {
		repo, _ = e.Config.Text("vcs.repo")
	}
	s := events.Stage{Event: "queue_enqueue", Role: "orchestrator", Repo: repo, SHA: r.Head, CI: ci,
		PR: events.Count(int64(r.PR)), Issue: events.Count(int64(r.Issue))}
	row := events.PostStage(s, events.Identity{RunID: envValue(e.Env, "PIPELINE_RUN_ID")}, now)
	if decisionKey(e.Config, "events.enabled") != "false" {
		common, err := events.CommonDir(e.Dir)
		if err == nil {
			name, _ := e.Config.Text("events.path")
			var path string
			if path, err = events.ResolvePath(common, name); err == nil {
				err = events.Append(ctx, path, row)
			}
		}
		if err != nil {
			decisionWarning(e.Warn, "queue_enqueue: "+err.Error())
		}
	}
	if command, _ := e.Config.Text("hooks.post_stage"); command != "" {
		seconds, _ := e.Config.Text("hooks.timeout_s")
		timeout, _ := time.ParseDuration(seconds + "s")
		hook := events.Hook{Command: command, Timeout: timeout, Role: s.Role, Issue: strconv.Itoa(r.Issue)}
		payload, err := row.Row()
		if err == nil {
			_, err = hook.Run(ctx, append(payload, '\n'))
		}
		if err != nil {
			decisionWarning(e.Warn, "queue_enqueue: hooks.post_stage failed")
		}
	}
}

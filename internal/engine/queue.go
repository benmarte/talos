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
	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/queue"
	"github.com/benmarte/talos/internal/review"
)

// A stage may inspect the queue. It may neither hand an approved head to a
// provider's merge train nor cut or land a candidate on behalf of the driver.
func (e *Engine) mergeReadOnly() bool {
	return envValue(e.Env, "TALOS_RESULT_READONLY") == "1" || envValue(e.Env, "TALOS_RESULT_CONTEXT") != "" ||
		envValue(e.Env, "TALOS_ROLE") != "" || envValue(e.Env, "TALOS_DISPATCH_ID") != ""
}

// ci is the decision already made by the merge gate. A standalone runner
// resolves it lazily: list, status and an inactive queue never probe protection.
func (e *Engine) newQueue(ctx context.Context, ci string, stdout, stderr io.Writer) (*queue.Queue, error) {
	if e.Config == nil || e.Gate == nil || e.Base == "" {
		return nil, errors.New("queue: missing checkout policy")
	}
	pid, err := envNumber(e.Env, "TALOS_RUN_PID")
	if err != nil {
		return nil, err
	}
	opt := queue.Options{
		Dir: e.Dir, Client: queueNotes{e.Gate, e.filePlan(), stderr}, AcquireBase: e.queueBase, Lander: queueLanding{e},
		Stdout: stdout, Stderr: stderr, RunPID: pid, LaneStop: envValue(e.Env, control.EnvLaneStop),
		Lookup: func(key string) (any, bool) {
			if key == "base_branch" {
				return e.Base, true
			}
			return e.Config.Get(key)
		},
		QueueCI: func(ctx context.Context, base string) (string, bool, error) {
			if ci != "" {
				return ci, false, nil
			}
			d, note, err := e.mergeDecisions(ctx, 0)
			return d.QueueCI, note == "note reason=queue-ci-protected base="+base, err
		},
	}
	if p, ok := ctx.Value(checkpointKey{}).(*runProcess); ok {
		opt.Since = p.since
	} else if since, err := strconv.ParseInt(envValue(e.Env, "TALOS_STOP_SINCE"), 10, 64); err == nil && since > 0 {
		opt.Since = time.Unix(0, since)
	}
	e.bindQueue(&opt)
	return queue.New(opt)
}

func (e *Engine) regenerateTree(ctx context.Context, pr int, head, tree string, paths []string) (string, error) {
	q, err := e.newQueue(ctx, "", io.Discard, io.Discard)
	if err != nil {
		return "", err
	}
	return q.RegenerateTree(ctx, pr, head, tree, paths)
}

// Queue runs one native queue verb. Only run can acquire a lock, recover a
// landing or write. The queue streams the answer of each completed batch.
func (e *Engine) Queue(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = io.Discard
	}
	if len(args) != 1 || args[0] != "list" && args[0] != "status" && args[0] != "run" {
		fmt.Fprintln(stdout, "stop reason=usage")
		return 2
	}
	return e.queueCommand(ctx, args[0], stdout, stderr).ExitCode
}

func (e *Engine) queueCommand(ctx context.Context, verb string, stdout, stderr io.Writer) queue.Result {
	stop := func(reason string) queue.Result {
		code := 1
		if ctx.Err() != nil {
			reason, code = "interrupted", control.ExitCode(context.Cause(ctx), 130)
		}
		line := "stop reason=" + reason
		fmt.Fprintln(stdout, line)
		return queue.Result{Stop: reason, ExitCode: code, Lines: []string{line}}
	}
	if verb == "run" && e.mergeReadOnly() {
		return stop("result-readonly")
	}
	if err := e.checkRoute(ctx); err != nil {
		return stop("config-unreadable")
	}
	q, err := e.newQueue(ctx, "", stdout, stderr)
	if err != nil {
		return stop("queue-state-unverified")
	}
	if verb == "run" {
		mode, _ := q.Mode()
		if mode == queue.ModeTalos && decisionKey(e.Config, "merge.auto") != "true" {
			// An old marker cannot override a switch back to human merge.
			fmt.Fprintln(stdout, "verdict=off")
			return queue.Result{Verdict: "off", Lines: []string{"verdict=off"}}
		}
		if mode == queue.ModeTalos && e.Landing != nil && e.WorktreeAccess(ctx, "queue", 0, 0, "") == nil {
			refused, err := e.queueRefused(ctx)
			if err != nil {
				return stop("merge-policy-unread")
			}
			if refused {
				// The gate hands these to a person; the queue lands nothing.
				fmt.Fprintln(stdout, "verdict=off")
				return queue.Result{Verdict: "off", Lines: []string{"verdict=off"}}
			}
		}
		if mode == queue.ModeTalos && (e.Landing == nil || e.WorktreeAccess(ctx, "queue", 0, 0, "") != nil) {
			return stop("scratch-unavailable")
		}
	}
	r, err := q.Verb(ctx, verb)
	if err != nil {
		return stop("queue-state-unverified")
	}
	return r
}

// queueRefused reads the repository's auto-merge setting before a drain. While
// another landing holds the base nothing is read: the drain then only waits, and
// every member's landing reads the setting again.
func (e *Engine) queueRefused(ctx context.Context) (bool, error) {
	lock, err := e.Landing.TryBase(ctx)
	if err != nil || lock == nil {
		return false, nil
	}
	defer lock.Release()
	refused, _, err := e.Landing.AutoMergeRefused(ctx)
	return refused, err
}

// Enqueue consumes only a complete gate answer, and never turns an unsupported
// mode or a lost acknowledgment into permission for a direct merge.
func (e *Engine) enqueue(ctx context.Context, req landing.GateRequest, r *landing.GateResult, ci string) error {
	if r.Verdict != landing.VerdictEnqueue || !gateSnapshot(*r, req.PR, req.Issue, req.Head, e.Base) ||
		e.mergeReadOnly() || e.Landing == nil || decisionKey(e.Config, "merge.auto") != "true" {
		return &landing.StopError{Reason: "queue-state-unverified"}
	}
	r.Verdict, r.Reason = landing.VerdictWait, "queue-state-unverified"
	if err := e.checkRoute(ctx); err != nil {
		return &landing.StopError{Reason: "config-unreadable"}
	}
	q, err := e.newQueue(ctx, ci, io.Discard, io.Discard)
	if err != nil {
		return err
	}
	mode, _ := q.Mode()
	if string(mode) != r.Queue {
		return nil
	}
	switch mode {
	case queue.ModeProvider:
		// This request can land without another call to Talos. Exclude any
		// unfinished intent or simultaneous local landing on the same base.
		lock, err := e.Landing.TryBase(ctx)
		if err != nil || lock == nil {
			return ctx.Err()
		}
		defer lock.Release()
	case queue.ModeTalos:
		// A marker may join a running drain. The runner owns the lock and
		// must recover the journal before cutting anything from the queue.
		if pending, err := e.Landing.Pending(ctx); err != nil || pending != nil {
			return ctx.Err()
		}
	default:
		return nil
	}
	result, err := q.Enqueue(ctx, queue.EnqueueRequest{PR: r.PR, Issue: r.Issue, Head: r.Head})
	if err != nil {
		return err
	}
	if result.Stop != "" {
		return &landing.StopError{Reason: result.Stop}
	}
	if result.ExitCode != 0 || result.Reason == "" {
		return nil
	}
	switch result.Verdict {
	case "wait":
		r.Verdict = landing.VerdictWait
	case "block":
		r.Verdict = landing.VerdictBlock
	case "redispatch":
		r.Verdict = landing.VerdictRedispatch
	default:
		return nil
	}
	r.Reason = result.Reason
	if r.Reason == "rate-limited" {
		r.RetryAfter = time.Minute
	}
	for _, line := range result.Lines {
		switch {
		case strings.HasPrefix(line, "note "):
			r.Notes = append(r.Notes, line)
		case strings.HasPrefix(line, "warn reason="):
			reason, detail, _ := strings.Cut(strings.TrimPrefix(line, "warn reason="), " ")
			r.Warnings = append(r.Warnings, landing.Warning{Reason: reason, Detail: detail})
		case strings.HasPrefix(line, "retry_after_s="):
			if delay, err := time.ParseDuration(strings.TrimPrefix(line, "retry_after_s=") + "s"); err == nil && delay > 0 {
				r.RetryAfter = delay
			}
		}
	}
	return nil
}

func (e *Engine) queueMark(ctx context.Context, pr string, trust review.Trust) (queue.Marker, error) {
	data, err := e.Gate.Do(ctx, "read-comments", []string{pr}, nil)
	if err != nil {
		return queue.Marker{}, err
	}
	var trusted func(string) bool
	if trust.Enforced() {
		trusted = func(login string) bool {
			return login != "" && (login == trust.Login || slices.Contains(trust.Authors, login))
		}
	}
	mark, err := queue.ParseMarker(data, trusted)
	if err != nil {
		return queue.Marker{}, &landing.StopError{Reason: "comments-unreadable"}
	}
	return mark, nil
}

func (f *foreground) drainQueue(ctx context.Context, gate landing.GateResult) bookkeeping.Step {
	if gate.Queue != string(queue.ModeTalos) {
		return loopError("queue-state-unverified")
	}
	if s := f.beforeWrite(ctx, gate.Issue); s.Kind != "" {
		return s
	}
	r := f.e.queueCommand(ctx, "run", io.Discard, f.opt.Stderr)
	if ctx.Err() != nil {
		return f.stopped(ctx)
	}
	return f.queueStep(r)
}

// Relay the whole drain, not just the first batch. A late stop, failed
// checkout or unresolved write wins over an earlier successful landing.
func (f *foreground) queueStep(r queue.Result) bookkeeping.Step {
	var line strings.Builder
	line.WriteString("queue")
	checkout, stopped := false, r.Stop != "" || r.ExitCode != 0 || len(r.Unconfirmed) != 0 || r.Reason != ""
	for _, row := range r.Lines {
		switch {
		case strings.HasPrefix(row, "warn "):
			fmt.Fprintln(f.opt.Stdout, row)
			continue
		case strings.HasPrefix(row, "stop "):
			stopped = true
		case row == "checkout=failed":
			checkout = true
		}
		line.WriteByte(' ')
		line.WriteString(row)
	}
	if r.Reason == "stop-requested" {
		return loopStop("reason=stop-requested")
	}
	if checkout {
		line.WriteString(" reason=checkout-return-failed")
	} else if f.opt.Issue == 0 && !stopped && r.Verdict == "merged" && len(r.Merged) > 0 {
		io.WriteString(f.opt.Stdout, bookkeeping.Render([]bookkeeping.Line{{Key: "stop", Value: line.String()}}))
		return loopNext()
	}
	return loopStop(line.String())
}

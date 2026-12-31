package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/provider"
)

var errPartOf = errors.New("post-merge: part of issue; left open")

// PostMergeArgs checks a manual request and captures its details before the
// CLI opens the checkout. The file is never reopened after validation.
func PostMergeArgs(dir string, args []string) (landing.ManualRequest, bool) {
	var req landing.ManualRequest
	if len(args) < 2 {
		return req, false
	}
	for i, dest := range []*int{&req.PR, &req.Issue} {
		n, err := strconv.ParseUint(args[i], 10, strconv.IntSize-1)
		if err != nil || n == 0 {
			return req, false
		}
		*dest = int(n)
	}
	var file string
	for args = args[2:]; len(args) > 0; args = args[1:] {
		switch args[0] {
		case "--heal":
			req.Heal = true
		case "--handoff":
			req.Handoff = true
		case "--ci-runs":
			if len(args) < 2 {
				return req, false
			}
			req.CIRuns, args = args[1], args[1:]
		case "--details-file":
			if len(args) < 2 || args[1] == "" {
				return req, false
			}
			file, args = args[1], args[1:]
		default:
			return req, false
		}
	}
	if req.CIRuns != "" {
		if _, err := strconv.ParseUint(req.CIRuns, 10, 63); err != nil {
			return req, false
		}
	}
	if req.Handoff && (req.Heal || req.CIRuns != "") || !req.Handoff && file != "" && file != os.DevNull {
		return req, false
	}
	if file != "" && file != os.DevNull {
		if !filepath.IsAbs(file) {
			file = filepath.Join(dir, file)
		}
		const limit = 1 << 20
		info, err := os.Lstat(file)
		if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
			return req, false
		}
		f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return req, false
		}
		defer f.Close()
		if current, err := f.Stat(); err != nil || !os.SameFile(info, current) {
			return req, false
		}
		body, err := io.ReadAll(io.LimitReader(f, limit+1))
		if err != nil || len(body) > limit || !utf8.Valid(body) {
			return req, false
		}
		req.Details = strings.TrimRight(string(body), "\n")
		if strings.IndexByte(req.Details, 0) >= 0 {
			return req, false
		}
	}
	return req, true
}

// PostMerge finishes an already merged PR, never the merge itself. A handoff
// is for an open PR and may only comment on that PR and notify the operator.
func (e *Engine) PostMerge(ctx context.Context, req landing.ManualRequest, stdout, stderr io.Writer) int {
	if e.Landing == nil || e.Lanes == nil {
		fmt.Fprintln(stdout, "stop reason=scratch-unavailable")
		return 1
	}
	if e.WorktreeAccess(ctx, "post-merge", req.Issue, req.PR, "") != nil {
		fmt.Fprintln(stdout, "stop reason=result-readonly")
		return 1
	}
	lock, err := e.Landing.TryBase(ctx)
	if err != nil {
		fmt.Fprintln(stdout, "stop reason=scratch-unavailable")
		return 1
	}
	if lock == nil {
		fmt.Fprintln(stdout, "stop reason=landing-pending")
		return 1
	}
	defer lock.Release()
	if e.filePlan() {
		if pending, err := e.Landing.Pending(ctx); err != nil || pending != nil {
			fmt.Fprintln(stdout, "stop reason=landing-pending")
			return 1
		}
		return e.planPostMerge(ctx, req, stdout, stderr)
	}
	res, err := e.postIssue(ctx, lock, req, true, stdout, stderr)
	if err != nil && len(res.Post.Warnings) == 0 || ctx.Err() != nil || provider.ExitCode(err) == landing.ExitRateLimited {
		return 1
	}
	// Snapshot membership before closing the lead, then recheck each issue
	// independently; a missing lease or foreign member never grants access to
	// another member and doesn't prevent the remaining checks.
	for _, n := range res.Members {
		member := landing.ManualRequest{PR: req.PR, Issue: n, Member: true, Lead: req.Issue, Heal: true, CIRuns: req.CIRuns}
		_, err := e.postIssue(ctx, lock, member, false, stdout, stderr)
		if ctx.Err() != nil || provider.ExitCode(err) == landing.ExitRateLimited {
			return 1
		}
	}
	return 0
}

// The sweep owns the lock and selects each issue in its own operator scope.
// Only a verified close may remove an issue from its open-dependency set.
func (e *Engine) healMerged(ctx context.Context, lock *landing.BaseLock, pr, issue int, member bool, stdout, stderr io.Writer) error {
	req := landing.ManualRequest{PR: pr, Issue: issue, Member: member, Heal: true}
	res, err := e.postIssue(ctx, lock, req, false, stdout, stderr)
	if err != nil {
		return err
	}
	if res.PartOf {
		return errPartOf
	}
	if !res.Closed {
		return &landing.StopError{Reason: "closing-unverified"}
	}
	return nil
}

func (e *Engine) postIssue(ctx context.Context, lock *landing.BaseLock, req landing.ManualRequest, first bool, stdout, stderr io.Writer) (landing.ManualResult, error) {
	var res landing.ManualResult
	var err error
	var spend string
	if ctx.Value(noteKey{}) == nil {
		ctx = withNoteKey(ctx, "post-merge")
	}
	if req.Handoff {
		// The gate answered before this call. Its second reading is a check.
		ctx = withoutNotes(ctx, "pr-checks-required")
	}
	if !first && e.WorktreeAccess(ctx, "post-merge", req.Issue, req.PR, "") != nil {
		err = &landing.StopError{Reason: "result-readonly"}
	} else if req.Operator, err = e.operator(ctx); err != nil {
		err = &landing.StopError{Reason: "identity-unavailable"}
	} else {
		req.Check = e.checkRoute
		delivery := *e
		delivery.Warn = func(line string) {
			if strings.HasPrefix(line, "spend=") {
				spend = line // Deliver has already escaped this machine line.
			} else {
				decisionWarning(e.Warn, line)
			}
		}
		req.OnDue = delivery.Deliver
		res, err = e.Landing.Manual(ctx, lock, req)
	}
	if err != nil && len(res.Post.Warnings) == 0 {
		reason := "merge-unverified"
		var stop *landing.StopError
		if errors.As(err, &stop) {
			reason = stop.Reason
		} else if provider.ExitCode(err) == landing.ExitRateLimited {
			reason = "rate-limited"
		}
		if first {
			fmt.Fprintln(stdout, "stop reason="+reason)
		} else {
			fmt.Fprintf(stdout, "warn reason=%s issue=%d pr=%d\n", reason, req.Issue, req.PR)
		}
		return res, err
	}
	if first {
		if req.Handoff {
			fmt.Fprintln(stdout, "post_merge=handoff")
		} else {
			fmt.Fprintln(stdout, "post_merge=done")
		}
	}
	for _, sibling := range res.Post.Siblings {
		fmt.Fprintf(stdout, "sibling=%d action=%s\n", sibling.PR, sibling.Action)
	}
	if !req.Handoff {
		if res.Recorded {
			fmt.Fprintln(stdout, "recorded=yes")
		} else {
			fmt.Fprintln(stdout, "recorded=no")
		}
	}
	for _, checkout := range res.Post.Checkouts {
		fmt.Fprintln(stdout, "checkout="+string(checkout.State))
	}
	for _, work := range res.Post.SavedWork {
		io.WriteString(stdout, bookkeeping.Render([]bookkeeping.Line{{Key: "saved_work", Value: work}}))
	}
	for _, w := range res.Post.Warnings {
		io.WriteString(stdout, bookkeeping.Render([]bookkeeping.Line{{Key: "warn", Value: strings.TrimPrefix(w.String(), "warn ")}}))
	}
	if spend != "" {
		fmt.Fprintln(stdout, spend)
	}
	return res, err
}

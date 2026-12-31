package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/landing"
)

type mergeRequest struct {
	pr, issue int
	head      string
}

func mergeArgs(args []string) (mergeRequest, bool) {
	if len(args) < 2 {
		return mergeRequest{}, false
	}
	pr, errPR := strconv.ParseUint(args[0], 10, strconv.IntSize-1)
	issue, errIssue := strconv.ParseUint(args[1], 10, strconv.IntSize-1)
	if errPR != nil || errIssue != nil || pr == 0 || issue == 0 {
		return mergeRequest{}, false
	}
	var head string
	for args = args[2:]; len(args) != 0; args = args[2:] {
		if len(args) < 2 || args[0] != "--head" || !landing.ValidHead(args[1]) {
			return mergeRequest{}, false
		}
		head = args[1]
	}
	return mergeRequest{int(pr), int(issue), head}, true
}

func runMergeGate(ctx context.Context, e *engine.Engine, req mergeRequest, stdout, stderr io.Writer) int {
	r, err := e.MergeGate(ctx, req.pr, req.issue, req.head)
	if err != nil {
		var stop *landing.StopError
		if errors.As(err, &stop) {
			fmt.Fprintln(stdout, "stop reason="+stop.Reason)
		} else {
			fmt.Fprintln(stderr, "gate merge:", err)
			fmt.Fprintln(stdout, "stop reason=state-unavailable")
		}
		return 1
	}
	for _, due := range r.Due {
		if due.Kind == landing.DueBlockedNotice && !due.Handled {
			fmt.Fprintf(stderr, "%s %s: %s\n", due.Event, due.Subject, due.Message)
		}
	}
	if err := writeMergeGate(stdout, r); err != nil {
		fmt.Fprintln(stderr, "gate merge:", err)
		return 1
	}
	return 0
}

// Only the gate vocabulary goes on stdout. Labels, comment bodies, paths and
// the private landing snapshot are never part of this command's protocol.
func writeMergeGate(out io.Writer, r landing.GateResult) error {
	var b strings.Builder
	fmt.Fprintf(&b, "verdict=%s\n", r.Verdict)
	if len(r.Recovered) != 0 {
		fmt.Fprintln(&b, "recovered="+strings.Join(r.Recovered, ","))
	}
	for _, note := range r.Notes {
		fmt.Fprintln(&b, note)
	}
	for _, warning := range r.Warnings {
		fmt.Fprintln(&b, "warn reason="+warning.Reason)
	}
	if r.Reason != "" {
		fmt.Fprintln(&b, "reason="+r.Reason)
	}
	switch r.Reason {
	case "approvals-missing":
		fmt.Fprintln(&b, "missing="+strings.Join(r.Missing, ","))
		if len(r.NeverApproved) > 0 {
			fmt.Fprintln(&b, "never_approved="+strings.Join(r.NeverApproved, ","))
		}
	case "stale-approvals":
		fmt.Fprintln(&b, "stale="+strings.Join(r.Stale, ","))
	case "ci-rerun":
		fmt.Fprintf(&b, "attempt=%d\n", r.Attempt)
	case "rate-limited":
		fmt.Fprintf(&b, "retry_after_s=%d\n", r.RetryAfter/time.Second)
	}
	if r.Verdict == landing.VerdictMerge && r.CIRuns != "" {
		fmt.Fprintln(&b, "ci_runs="+r.CIRuns)
	}
	_, err := io.WriteString(out, b.String())
	return err
}

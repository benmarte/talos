package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/router"
)

// A person who approves, unblocks or opens a pull request with a provider verb
// does a step that no stage reports. The log of the checkout would miss it, and
// the map and the reports with it. A stage or a run tells the log itself.
type handStep struct {
	cfg    *config.Config
	env    []string
	client router.Client
	diag   io.Writer
}

func byHand() bool {
	for _, key := range []string{"TALOS_ROLE", "TALOS_RUN_STARTED", "TALOS_DISPATCH_ID", "TALOS_RESULT_CONTEXT"} {
		if os.Getenv(key) != "" {
			return false
		}
	}
	return true
}

var (
	stampLine = regexp.MustCompile(`(?m)^post-approval: PR #[0-9]+ [a-z]+ .*; stamp ok(?: \(stale elsewhere: [a-z,]+\))?$`)
	headIssue = regexp.MustCompile(`^[^/\n]+/issue-([0-9]+)(?:-|$)`)
	handHead  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	approvals = map[string]string{"reviewer": "APPROVED", "security": "CLEAR", "qa": "PASS", "docs": "pass", "adversarial": "approve"}
)

// splitIssue takes the issue of ready-pr and draft-pr out of the arguments. It
// is for the log, and no provider knows it.
func splitIssue(verb string, args []string) (rest []string, issue string) {
	if verb != "ready-pr" && verb != "draft-pr" {
		return args, ""
	}
	for i := 0; i < len(args); i++ {
		if args[i] == "--issue" && i+1 < len(args) {
			i++
			issue = args[i]
			continue
		}
		rest = append(rest, args[i])
	}
	return rest, issue
}

// record is best effort: the verb has already succeeded.
func (h handStep) record(ctx context.Context, verb string, args []string, issue string, out []byte) {
	if len(args) == 0 || !byHand() {
		return
	}
	id := args[0]
	if _, err := strconv.ParseUint(id, 10, 63); err != nil {
		return
	}
	switch verb {
	case "label-issue", "label-pr":
		for i := 1; i+1 < len(args); i++ {
			if args[i] == "--remove" && args[i+1] == "pipeline:blocked" {
				h.log(ctx, "hand_note", "unblocked", "--"+verb[len("label-"):], id)
				return
			}
		}
	case "ready-pr", "draft-pr":
		if issue = h.issue(ctx, id, issue); issue != "" {
			h.log(ctx, "hand_event", "pr-opened", "orchestrator", issue, "--pr", id, "--once")
		}
	case "post-approval":
		if len(args) < 2 || approvals[args[1]] == "" || !stampLine.Match(out) {
			return
		}
		role := args[1]
		if i := slices.Index(args, "--issue"); i >= 0 && i+1 < len(args) {
			issue = args[i+1]
		}
		note := []string{"hand_note", "approval-posted", "--pr", id, "--role", role}
		if issue != "" {
			note = append(note, "--issue", issue)
		}
		h.log(ctx, note...)
		head, err := h.client.Do(ctx, "pr-head", []string{id}, nil)
		head = bytes.TrimSpace(head)
		if issue = h.issue(ctx, id, issue); err == nil && handHead.Match(head) && issue != "" {
			h.log(ctx, "hand_event", role, role, issue, "--pr", id, "--sha", string(head), "--verdict", approvals[role])
		}
	}
}

func (h handStep) issue(ctx context.Context, pr, issue string) string {
	if _, err := strconv.ParseUint(issue, 10, 63); err == nil {
		return issue
	}
	ref, err := h.client.Do(ctx, "pr-head-ref", []string{pr}, nil)
	if m := headIssue.FindSubmatch(ref); err == nil && m != nil {
		return string(m[1])
	}
	return ""
}

func (h handStep) log(ctx context.Context, args ...string) {
	if a, err := parseHooks(args); err == nil {
		run := newHookRun(ctx, a, h.cfg, h.env, nil, io.Discard, h.diag)
		_ = run.run(ctx)
	}
}

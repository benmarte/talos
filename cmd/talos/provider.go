package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/provider"
	"github.com/benmarte/talos/internal/review"
	"github.com/benmarte/talos/internal/router"
	"github.com/benmarte/talos/internal/runner"
)

func runVCS(ctx context.Context, args []string, stdin *os.File, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, "usage: talos vcs VERB [ARGS...]")
		return 2
	}
	verb, rest := args[0], args[1:]
	if (verb == "merge-pr" || verb == "enqueue-pr") && os.Getenv("TALOS_DISPATCH_ID") != "" {
		fmt.Fprintln(stderr, "vcs: merge and queue admission belong to the driver")
		return 2
	}
	env := os.Environ()
	cfg, code := loadConfig(ctx, env, stderr, true)
	if code != 0 {
		return code
	}
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(stderr, "vcs:", err)
		return 1
	}
	notify := func(line string) { fmt.Fprintln(stderr, line) }
	var client router.Client
	host, _ := cfg.Text("vcs.provider")
	if host != "file" && vcsReviewVerb(verb, rest) {
		// These operations can break down into several provider calls. Never
		// let their argument parser drop a dry-run or read-only restriction.
		if slices.Contains(rest, "--dry-run") {
			fmt.Fprintln(stderr, "vcs: dry run not supported")
			return 2
		}
		if os.Getenv("TALOS_RESULT_READONLY") == "1" && (verb == "post-approval" || verb == "post-verdict" || verb == "label-pr") {
			fmt.Fprintln(stderr, "vcs: provider: reason=result-readonly")
			return 2
		}
		var e *engine.Engine
		e, err = engine.Open(ctx, dir, env, cfg, notify)
		if err == nil {
			client = e.Gate
		}
	} else {
		client, err = provider.Open(ctx, dir, env, cfg)
	}
	if err != nil {
		fmt.Fprintln(stderr, "vcs:", err)
		return provider.ExitCode(err)
	}
	var input []byte
	if vcsNeedsStdin(verb, rest) {
		info, err := stdin.Stat()
		if err != nil || info.Mode()&os.ModeCharDevice != 0 {
			fmt.Fprintln(stderr, "vcs: stdin is closed or a terminal; pipe the text in")
			return 1
		}
		input, err = io.ReadAll(stdin)
		if err != nil {
			fmt.Fprintln(stderr, "vcs: reading stdin:", err)
			return 1
		}
	}
	out, err := client.Do(provider.WithNotices(ctx, notify), verb, rest, input)
	// Some verbs report a state on stdout even when the status is nonzero.
	if len(out) != 0 {
		if _, writeErr := stdout.Write(out); writeErr != nil {
			fmt.Fprintln(stderr, "vcs:", writeErr)
			if err == nil {
				return 1
			}
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, "vcs:", err)
		return provider.ExitCode(err)
	}
	return 0
}

// Keep capabilities, ordinary reads and writes independent of checkout and
// dispatch discovery. Approval labels need the gate even without a marker
// requirement: it warns about labels the merge check would not accept.
func vcsReviewVerb(verb string, args []string) bool {
	switch verb {
	case "check-approval-sha", "post-approval", "post-verdict", "required-roles", "previous-comment":
		return true
	case "label-pr":
		for i, arg := range args {
			if arg == "--require-marker" {
				return true
			}
			if arg == "--add" && i+1 < len(args) {
				for _, approval := range review.Approvals() {
					if args[i+1] == approval.Label {
						return true
					}
				}
			}
		}
	}
	return false
}

// A positional comment of "-" is not stdin. Neither are a dash in an
// unrelated option nor the body file of an approval recovery (no post).
func vcsNeedsStdin(verb string, args []string) bool {
	switch verb {
	case "create-pr":
		return len(args) >= 3 && args[1] == "-" // title, not body
	case "design-write":
		return len(args) == 2
	case "comment-issue", "comment-pr", "close-issue", "approve-pr", "edit-pr-body",
		"mark-needs-owner", "post-threat-model", "post-design", "draft-append":
		return len(args) >= 3 && args[1] == "--body-file" && args[2] == "-"
	case "upsert-pr-comment", "post-approval", "post-verdict":
		if verb == "post-approval" && slices.Contains(args, "--recover-only") {
			return false
		}
		i := slices.Index(args, "--body-file")
		return i >= 0 && i+1 < len(args) && (args[i+1] == "-" || verb != "upsert-pr-comment" && args[i+1] == "/dev/stdin")
	}
	return false
}

var (
	agentRole  = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	agentModel = regexp.MustCompile(`^[a-zA-Z0-9._:/@+-]*$`)
)

func runAgents(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) != 2 || args[0] != "--resolve" || !agentRole.MatchString(args[1]) {
		fmt.Fprintln(stderr, "usage: talos agents --resolve ROLE")
		return 2
	}
	cfg, code := loadConfig(ctx, nil, stderr, true)
	if code != 0 {
		return code
	}
	resolved, err := runner.ResolveConfig(cfg)
	if err != nil {
		return agentError(stderr, err)
	}
	role := args[1]
	primary, err := resolved.Primary(role, false)
	if err != nil {
		return agentError(stderr, err)
	}
	// Only the model is free-form. Do not expose references, URLs with
	// credentials or text that could inject extra fields or terminal controls.
	model := primary.Model
	if !agentModel.MatchString(model) || strings.HasPrefix(model, "env:") || strings.Contains(model, "://") {
		model = "<masked>"
	}
	if _, err := fmt.Fprintf(stdout, "role=%s runner=%s model=%s effort=%s profile=%s\n",
		role, primary.Runner, model, primary.Effort, primary.Profile); err != nil {
		fmt.Fprintln(stderr, "agents:", err)
		return 1
	}
	return 0
}

func agentError(stderr io.Writer, err error) int {
	// Detail may quote the rejected setting. Only the reason is public.
	var refusal *runner.Error
	if errors.As(err, &refusal) {
		fmt.Fprintln(stderr, "agents:", refusal.Reason)
		return refusal.Code
	}
	fmt.Fprintln(stderr, "agents: could not resolve role")
	return 1
}

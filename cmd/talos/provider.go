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

	"github.com/benmarte/talos/internal/board"
	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/provider"
	"github.com/benmarte/talos/internal/review"
	"github.com/benmarte/talos/internal/router"
	"github.com/benmarte/talos/internal/runner"
)

func runVCS(ctx context.Context, args []string, stdin *os.File, stdout, stderr io.Writer) int {
	req, err := parseVCS(args)
	if err != nil {
		fmt.Fprintln(stderr, "vcs:", err)
		return 2
	}
	verb, rest, env := req.verb, req.args, req.env
	if (verb == "merge-pr" || verb == "enqueue-pr") && os.Getenv("TALOS_DISPATCH_ID") != "" {
		fmt.Fprintln(stderr, "vcs: merge and queue admission belong to the driver")
		return 2
	}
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
		var p *provider.Client
		if p, err = provider.Open(ctx, dir, env, cfg); err == nil {
			client = p
			if verb == "create-issue" {
				// A new pipeline issue goes on the project board (#1770).
				// A board that cannot be opened leaves create-issue's
				// warn cause=board-unavailable; the issue is created anyway.
				if b, boardErr := board.New(dir, env, cfg, p); boardErr == nil {
					p.MirrorIssues(b.AddIssue)
				}
			}
		}
	}
	if err != nil {
		return vcsFailure(stderr, err)
	}
	var input []byte
	if vcsNeedsStdin(verb, rest) && !(req.dry && verb == "forbidden-files-judge") {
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
	var issue string
	req.args, issue = splitIssue(verb, req.args)
	tell := notify
	if verb == "post-approval" {
		// Its own reads and its own marker are not the caller's to correct.
		tell = func(line string) {
			if !strings.HasPrefix(line, "pr-checks-required: ") && !strings.HasPrefix(line, "pipeline-vcs: comment-pr: ") {
				notify(line)
			}
		}
	}
	out, err := client.Do(provider.WithNotices(ctx, tell), verb, req.adapterArgs(), input)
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
		return vcsFailure(stderr, err)
	}
	if !req.dry {
		handStep{cfg, env, client, stderr}.record(ctx, verb, rest, issue, out)
	}
	return 0
}

// Some verbs answer with their exit status alone, like pr-is-draft.
var bareStatus = regexp.MustCompile(`: exit status [0-9]+$`)

func vcsFailure(stderr io.Writer, err error) int {
	if bareStatus.MatchString(err.Error()) {
		return provider.ExitCode(err)
	}
	if strings.HasPrefix(err.Error(), "pipeline-vcs:") {
		fmt.Fprintln(stderr, err)
	} else {
		fmt.Fprintln(stderr, "vcs:", err)
	}
	return provider.ExitCode(err)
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
	case "forbidden-files-judge":
		return len(args) == 0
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

func runAgents(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return agentsCLI(ctx, args, os.Stdin, stdout, stderr)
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

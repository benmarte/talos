package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/criteria"
	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/router"
)

func pipelineStop(out io.Writer, reason string, code int) int {
	fmt.Fprintln(out, "stop reason="+reason)
	return code
}

func runPipeline(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	verb, rest := args[0], args[1:]
	var action manualAction
	var issues []int
	var summary bool
	write := true
	switch verb {
	case "state":
		write = false
		summary = len(rest) == 1 && rest[0] == "--summary"
		if len(rest) != 0 && !summary {
			return pipelineStop(stdout, "usage", 2)
		}
	case "gate":
		if len(rest) == 0 {
			return pipelineStop(stdout, "usage", 2)
		}
		verb, rest = rest[0], rest[1:]
		switch verb {
		case "merge":
		case "fix-round":
			ask, ok := fixRoundArgs(rest)
			if !ok {
				return pipelineStop(stdout, "usage", 2)
			}
			action.issue, action.gate = ask.Issue, &ask
		default:
			return pipelineStop(stdout, "usage", 2)
		}
	case "done":
		// Validate the entire request before reading a file or waiting on stdin.
		done, refusal := bookkeeping.DoneArgs(rest, func(name string) ([]byte, error) {
			action.file = name
			return nil, nil
		})
		if refusal != nil {
			fmt.Fprint(stdout, refusal.Output)
			return refusal.Exit
		}
		action.issue, action.done = done.Issue, &done
	case "claim", "next":
		if verb == "next" {
			if len(rest) == 0 {
				break
			}
			if len(rest) != 2 || rest[0] != "--issue" {
				return pipelineStop(stdout, "usage", 2)
			}
			rest = rest[1:]
		}
		if len(rest) != 1 {
			return pipelineStop(stdout, "usage", 2)
		}
		n, err := router.ParseIssue(rest[0])
		if err != nil {
			return pipelineStop(stdout, "usage", 2)
		}
		action.issue = n
	case "lease":
		if len(rest) != 1 || rest[0] != "prune" {
			return pipelineStop(stdout, "usage", 2)
		}
	case "criteria":
		// Parsing a spec or a test transcript needs neither a provider nor
		// a readable local profile. Unknown verbs also stop here.
		if len(rest) == 0 {
			return runCriteria(ctx, &criteria.Engine{}, rest, os.Stdin, stdout, stderr)
		}
		switch rest[0] {
		case "qa-run", "label-check", "red-check":
		case "test-audit":
			write = slices.Contains(rest, "--file-issues")
		case "test-budget", "test-footprint", "spec-usable", "placement", "revise-spec":
			write = false
		default:
			return runCriteria(ctx, &criteria.Engine{}, rest, os.Stdin, stdout, stderr)
		}
	case "verify":
		write = false
	case "worktree":
		if len(rest) == 0 {
			return pipelineStop(stdout, "usage", 2)
		}
		switch rest[0] {
		case "list", "status", "handoff", "save-covers":
			write = false
		}
	case "queue":
		if len(rest) != 1 || rest[0] != "list" && rest[0] != "status" && rest[0] != "run" {
			return pipelineStop(stdout, "usage", 2)
		}
		write = rest[0] == "run"
	case "sweep":
		for _, arg := range rest {
			issue, err := router.ParseIssue(arg)
			if err != nil {
				return pipelineStop(stdout, "usage", 2)
			}
			issues = append(issues, issue)
		}
	case "post-merge":
		if len(rest) < 2 {
			return pipelineStop(stdout, "usage", 2)
		}
	}
	if write && os.Getenv("TALOS_RESULT_READONLY") == "1" {
		return pipelineStop(stdout, "result-readonly", 1)
	}
	if ctx.Err() != nil {
		return pipelineStop(stdout, "interrupted", 130)
	}
	env := os.Environ()
	cfg, code := loadConfig(ctx, env, stderr, true)
	if code != 0 {
		fmt.Fprintln(stdout, "stop reason=config-unreadable")
		return 1
	}
	if verb == "state" {
		// Only summary collects sprint and parked-CI information. A caller's
		// exported value must not change the ordinary state response.
		caller := ""
		if summary {
			caller = "summary"
		}
		env = append(env, "TALOS_SPRINT_CALLER="+caller)
	}
	e, err := engine.Open(ctx, ".", env, cfg, func(line string) { fmt.Fprintln(stderr, line) })
	if err != nil {
		fmt.Fprintln(stderr, verb+":", err)
		fmt.Fprintln(stdout, "stop reason=state-unavailable")
		return 1
	}
	switch verb {
	case "prompt":
		return runPromptCommand(ctx, e, rest, stdout, stderr)
	case "merge":
		return runMergeGate(ctx, e, rest, stdout, stderr)
	case "post-merge":
		return e.PostMerge(ctx, rest, stdout, stderr)
	case "sweep":
		return e.Sweep(ctx, issues, stdout, stderr)
	case "queue":
		return e.Queue(ctx, rest, stdout, stderr)
	case "worktree":
		return runWorktreeCommand(ctx, e, rest, stdout, stderr)
	case "verify":
		return runVerifyCommand(ctx, e, rest, stdout, stderr)
	case "criteria":
		return runCriteria(ctx, e.Criteria(), rest, os.Stdin, stdout, stderr)
	case "claim":
		return writeClaim(stdout, e.Claim(ctx, action.issue))
	case "lease", "next", "done", "fix-round":
		return action.run(ctx, e, verb, rest, stdout, stderr)
	}
	state, err := e.Collect(ctx, 0)
	if err != nil {
		return stateFailure(stdout, err)
	}
	var quota string
	if summary {
		// A provider without a quota or a failed quota request is not a
		// failed collect. Never ask for it in machine-readable state mode.
		if data, err := e.Provider.Do(ctx, "rate-limit", nil, nil); err == nil {
			quota = quotaSummary(data, stateNow())
		}
	}
	if err := writeState(stdout, state, summary, quota); err != nil {
		fmt.Fprintln(stderr, "state:", err)
		return 1
	}
	return 0
}

func stateNow() int64 {
	if raw := os.Getenv("TALOS_NOW"); raw != "" {
		if now, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return now
		}
	}
	return time.Now().Unix()
}

func stateFailure(out io.Writer, err error) int {
	stop := router.StopFor(err)
	if stop == nil {
		stop = &router.Stop{Reason: router.StopStateUnavailable}
	}
	if stop.Reason != router.StopRateLimited {
		fmt.Fprintln(out, stop)
		return 1
	}
	wait, _ := stop.RetryAction(stateNow())
	if _, err := fmt.Fprintf(out, "wait reason=%s retry_after_s=%d\n", wait.Reason, wait.RetryAfter); err != nil {
		return 1
	}
	return 0
}

func writeState(out io.Writer, state *router.State, summary bool, quota string) error {
	if !summary {
		_, err := fmt.Fprintln(out, state.Line())
		return err
	}
	lines := router.Where(state)
	if quota != "" {
		lines = append(lines, quota)
	}
	for _, line := range lines {
		if _, err := fmt.Fprintln(out, "where="+line); err != nil {
			return err
		}
	}
	return nil
}

// Report both pools when either has strictly less than ten percent left.
// Only low pools participate in the earliest reset calculation.
func quotaSummary(data []byte, now int64) string {
	type pool struct{ Limit, Remaining, Reset *int64 }
	var q struct{ Core, GraphQL pool }
	if json.Unmarshal(data, &q) != nil {
		return ""
	}
	var earliest int64
	low := false
	for _, p := range []pool{q.Core, q.GraphQL} {
		if p.Limit == nil || p.Remaining == nil || p.Reset == nil || *p.Limit < 0 || *p.Remaining < 0 {
			return ""
		}
		if *p.Limit > 0 && *p.Remaining <= (*p.Limit-1)/10 {
			if !low || *p.Reset < earliest {
				earliest = *p.Reset
			}
			low = true
		}
	}
	if !low {
		return ""
	}
	return fmt.Sprintf("quota: core %d/%d, graphql %d/%d (resets in %d s)",
		*q.Core.Remaining, *q.Core.Limit, *q.GraphQL.Remaining, *q.GraphQL.Limit, max(0, earliest-now))
}

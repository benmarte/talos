package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/router"
)

func runPipeline(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	verb, rest := args[0], args[1:]
	summary := false
	switch verb {
	case "state":
		summary = len(rest) == 1 && rest[0] == "--summary"
		if len(rest) != 0 && !summary {
			fmt.Fprintln(stdout, "stop reason=usage")
			return 2
		}
	case "gate":
		if len(rest) == 0 || rest[0] != "merge" {
			fmt.Fprintln(stdout, "stop reason=usage")
			return 2
		}
		rest = rest[1:]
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
	case "gate":
		return runMergeGate(ctx, e, rest, stdout, stderr)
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

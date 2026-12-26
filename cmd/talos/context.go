package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/router"
)

func runContextCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var pr, issue int
	switch args[0] {
	case "env":
		if len(args) != 1 {
			return pipelineStop(stdout, "usage", 2)
		}
	case "docs-gate":
		if len(args) < 4 || len(args)%2 != 0 {
			return pipelineStop(stdout, "usage", 2)
		}
		var err error
		pr, err = router.ParseIssue(args[1])
		if err != nil {
			return pipelineStop(stdout, "usage", 2)
		}
		for i := 2; i < len(args); i += 2 {
			issue, err = router.ParseIssue(args[i+1])
			if args[i] != "--issue" || err != nil {
				return pipelineStop(stdout, "usage", 2)
			}
		}
		if os.Getenv("TALOS_RESULT_READONLY") == "1" {
			return pipelineStop(stdout, "result-readonly", 1)
		}
	default:
		return pipelineStop(stdout, "usage", 2)
	}
	if ctx.Err() != nil {
		return pipelineStop(stdout, "interrupted", 130)
	}
	env := os.Environ()
	cfg, code := loadConfig(ctx, env, stderr, true)
	if code != 0 {
		return pipelineStop(stdout, "config-unreadable", 1)
	}
	warn := func(line string) { fmt.Fprintln(stderr, line) }
	for _, line := range cfg.Warnings() {
		warn(line)
	}
	e, err := engine.Open(ctx, ".", env, cfg, warn)
	if err != nil {
		fmt.Fprintln(stderr, args[0]+":", err)
		return pipelineStop(stdout, "state-unavailable", 1)
	}
	if args[0] == "docs-gate" {
		return e.DocsGate(ctx, pr, issue, stdout)
	}
	return e.Environment(ctx, stdout)
}

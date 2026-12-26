package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/benmarte/talos/internal/engine"
)

func runVerifyCommand(ctx context.Context, e *engine.Engine, args []string, stdout, stderr io.Writer) int {
	var opt engine.VerifyOptions
	for len(args) != 0 {
		flag := args[0]
		args = args[1:]
		switch flag {
		case "--issue", "--worktree", "--role", "--base":
			if len(args) == 0 || strings.HasPrefix(args[0], "--") || flag == "--base" && args[0] == "" {
				fmt.Fprintf(stderr, "talos verify: %s requires a value\n", flag)
				return 2
			}
			switch flag {
			case "--issue":
				opt.Issue = args[0]
			case "--worktree":
				opt.Worktree = args[0]
			case "--role":
				opt.Role = args[0]
			case "--base":
				opt.Base = args[0]
			}
			args = args[1:]
		case "--all":
			opt.All = true
		case "--guards":
			opt.Guards = true
		case "--":
			opt.Command, args = args, nil
		default:
			fmt.Fprintln(stderr, "talos verify: unknown argument")
			fmt.Fprintln(stderr, "usage: talos verify [--issue N] [--worktree PATH] [--role ROLE] [--base BRANCH] [--all | --guards] [-- <cmd...>]")
			return 2
		}
	}
	if opt.Guards && (opt.All || len(opt.Command) != 0) {
		fmt.Fprintln(stderr, "talos verify: --guards lists the guard tests and takes no --all or -- <cmd>")
		return 2
	}
	if opt.All && len(opt.Command) != 0 {
		fmt.Fprintln(stderr, "talos verify: --all runs the verify: list and takes no -- <cmd>")
		return 2
	}
	// Open can also clamp provider writes outside Git. Only an actual
	// read-only invocation bars running project code here.
	if !opt.Guards && os.Getenv("TALOS_RESULT_READONLY") == "1" {
		return pipelineStop(stdout, "result-readonly", 1)
	}
	return e.Verify(ctx, opt, stdout, stderr)
}

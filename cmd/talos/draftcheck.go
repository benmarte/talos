package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/benmarte/talos/internal/draftcheck"
	"github.com/benmarte/talos/internal/engine"
)

const draftCheckUsage = "usage: talos draft-check [check [DIR] | resolve | ready-gate | ci-parallel | queue-ci | edit FILE [--write]]"

// runDraftCheck prints one word for each read, so a caller can take stdout as
// the answer. A doubtful check is an answer too and never stops a run, but an
// unreadable configuration has none. Stages may read; only the operator writes.
func runDraftCheck(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	verb, rest := "check", []string(nil)
	if len(args) != 0 && args[0] != "" {
		verb, rest = args[0], args[1:]
	}
	if err := ctx.Err(); err != nil {
		fmt.Fprintln(stderr, "draft-check:", err)
		return 1
	}
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(stderr, "draft-check:", err)
		return 1
	}
	switch verb {
	case "check":
		lineOnly := os.Getenv("TALOS_DRAFT_CHECK_NO_YAML") == "1"
		switch {
		case len(rest) == 0 || len(rest) == 1 && rest[0] == "":
			return draftAnswer(stdout, draftcheck.Check(dir, lineOnly).String())
		case len(rest) == 1:
			return draftAnswer(stdout, draftcheck.CheckDir(rest[0], lineOnly).String())
		}
	case "resolve", "ready-gate", "ci-parallel", "queue-ci":
		if len(rest) != 0 {
			break
		}
		env := pipelineEnvironment(false)
		cfg, code := loadConfig(ctx, env, stderr, true)
		if code != 0 {
			return code
		}
		value, err := engine.DraftDecision(ctx, dir, env, cfg, verb, func(line string) { fmt.Fprintln(stderr, line) })
		if err != nil {
			fmt.Fprintln(stderr, "draft-check:", err)
			return 1
		}
		return draftAnswer(stdout, value)
	case "edit":
		write := len(rest) == 2 && rest[1] == "--write"
		if len(rest) == 0 || rest[0] == "" || len(rest) > 1 && !write {
			err = errors.New("usage: talos draft-check edit FILE [--write]")
		} else if write && !operatorContext() {
			err = errors.New("operator context required to write a workflow")
		} else {
			err = draftcheck.Edit(dir, rest[0], write, stdout)
		}
		if err != nil {
			fmt.Fprintln(stderr, "refused:", err)
			return 1
		}
		return 0
	}
	fmt.Fprintln(stderr, draftCheckUsage)
	return draftAnswer(stdout, draftcheck.Unknown.String())
}

func draftAnswer(stdout io.Writer, value string) int {
	if _, err := fmt.Fprintln(stdout, value); err != nil {
		return 1
	}
	return 0
}

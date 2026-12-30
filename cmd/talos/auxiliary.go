package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/board"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/install"
)

const auxiliaryUsage = `
Setup and integrations:
  talos install [--global [--dry-run] | DIR] [--harness LIST] [--force | --no-overwrite]
    [--no-agent-skills] [--no-oracles] [--no-agents-md] [--import-agents-md]
    [--local-plugin] [--keep-marketplace] [--no-statusline] [--with-browser]
  talos install --statusline-undo [--harness LIST]
  talos install --rollback [--dry-run]
    Restore the upgrade backup, or the previous native program if there is no backup.
  talos instructions print | write DIR [--harness LIST] [--import-agents-md]
  talos statusline wire [SETTINGS [EXECUTABLE]] | undo [SETTINGS] | chain [claude|cursor|antigravity]
  talos bootstrap-labels [OWNER/REPO] | bootstrap-board [OWNER [PROJECT]]
  talos board [--dry-run] [--state-only] ISSUE STATUS
  talos draft-check [check [DIR] | resolve | ready-gate | ci-parallel | queue-ci | edit FILE [--write]]
  talos mergebase PR [--union-paths GLOBS] | --union-list | --generated-list | --regenerate DIR PR
  talos notify EVENT REF MESSAGE [THREAD] | --render PLATFORM EVENT [REF] [MESSAGE]
  talos hooks | usage-hook
  talos buzz redraw | refresh | open | open-url | forget
`

func operatorContext() bool {
	if os.Getuid() != os.Geteuid() || os.Getgid() != os.Getegid() || os.Getenv("TALOS_RESULT_READONLY") == "1" || os.Getenv("TALOS_LANE_STOP") != "" || os.Getenv("TALOS_DETACHED") != "" {
		return false
	}
	for _, key := range []string{"TALOS_ROLE", "TALOS_DISPATCH_ID", "TALOS_RESULT_CONTEXT", "TALOS_RUN_PID", "TALOS_RUN_STARTED", "TALOS_RUN_POLICY", "TALOS_RUN_PROJECT", "TALOS_RUN_BASE_BLOB", "TALOS_RUN_DRAFT", "TALOS_RUN_SEAL"} {
		if os.Getenv(key) != "" {
			return false
		}
	}
	return true
}

func runAux(ctx context.Context, args []string, out, diag io.Writer) (int, bool) {
	verb, rest := args[0], args[1:]
	switch verb {
	case "usage-hook":
		if len(rest) != 0 {
			return 2, true
		}
		return runUsageHook(ctx, os.Stdin, diag), true
	case "buzz":
		// This is a plugin host process. Do not feed any argument back through
		// general help or the top-level command parser.
		if !operatorContext() {
			fmt.Fprintln(out, "talos-buzz failed reason=operator-required")
			return 1, true
		}
		return runBuzz(ctx, rest, out, diag), true
	case "install", "statusline", "instructions", "bootstrap-labels", "bootstrap-board", "draft-check", "notify", "mergebase", "board", "hooks":
	default:
		return 0, false
	}
	if len(rest) == 1 && (rest[0] == "--help" || rest[0] == "-h") {
		fmt.Fprint(out, auxiliaryUsage)
		return 0, true
	}
	switch verb {
	case "notify":
		return runNotify(ctx, rest, os.Stdin, out, diag), true
	case "hooks":
		return runHooks(ctx, rest, os.Stdin, out, diag), true
	case "mergebase":
		return runMergebase(ctx, rest, out, diag), true
	case "draft-check":
		return runDraftCheck(ctx, rest, out, diag), true
	}
	if !operatorContext() {
		fmt.Fprintln(diag, verb+": operator context required")
		return 1, true
	}
	switch verb {
	case "install":
		return install.Run(ctx, rest, out, diag, refreshUIService), true
	case "statusline":
		return install.Statusline(ctx, rest, os.Stdin, out, diag), true
	case "instructions":
		return install.Instructions(rest, out, diag), true
	case "bootstrap-labels", "bootstrap-board":
		return runBootstrap(ctx, args, out, diag), true
	default:
		return runBoard(ctx, rest, out, diag), true
	}
}

func runBoard(ctx context.Context, args []string, out, diag io.Writer) int {
	var dry, state bool
	var pos []string
	for _, arg := range args {
		switch arg {
		case "--state-only":
			state = true
		case "--dry-run":
			dry = true
		default:
			pos = append(pos, arg)
		}
	}
	if len(pos) != 2 || strings.HasPrefix(pos[1], "-") {
		fmt.Fprintln(diag, "usage: talos board [--dry-run] [--state-only] ISSUE STATUS")
		return 2
	}
	issue, err := strconv.Atoi(pos[0])
	if err != nil || issue < 1 || strconv.Itoa(issue) != pos[0] {
		fmt.Fprintln(diag, "board: invalid issue number")
		return 2
	}
	dir, err := os.Getwd()
	if err != nil {
		return 1
	}
	env := os.Environ()
	cfg, err := config.Load(ctx, dir, env)
	if err != nil {
		return configLoadError(diag, err)
	}
	b, err := board.New(dir, env, cfg, nil)
	if err == nil {
		err = b.Status(ctx, issue, pos[1], dry, state, out, diag)
	}
	if err != nil {
		// The cause is a fixed word, as in create-issue's warn (#1770).
		fmt.Fprintf(diag, "board: %v (cause=%s)\n", err, board.Cause(err))
		return 1
	}
	return 0
}

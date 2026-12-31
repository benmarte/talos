package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyUsageRunsNothing(t *testing.T) {
	t.Setenv("TALOS_RESULT_READONLY", "")
	e, _ := promptFixture(t)
	for _, args := range [][]string{
		{"--issue"}, {"--worktree"}, {"--role"}, {"--base"}, {"--base", ""},
		{"--issue", "--all"}, {"--wrong", "sensitive"}, {"--guards", "--all"},
		{"--guards", "--", "touch", "sensitive"}, {"--all", "--", "touch", "sensitive"},
		{"--issue", "7\nforged", "--", "touch", "sensitive"},
		{"--", "touch", "sensitive", strings.Repeat("x", 128<<10)},
	} {
		var out, diag bytes.Buffer
		code := runVerifyCommand(t.Context(), e, args, &out, &diag)
		if code != 2 || out.Len() != 0 || diag.Len() == 0 || strings.Contains(diag.String(), "sensitive") {
			t.Fatalf("%q: code=%d stdout=%q stderr=%q", args, code, out.String(), diag.String())
		}
	}
	if _, err := os.Stat(filepath.Join(e.Dir, "sensitive")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid invocation ran a command: %v", err)
	}
}

func TestVerifyQACommandBoundary(t *testing.T) {
	t.Setenv("TALOS_RESULT_READONLY", "")
	e, _ := promptFixture(t, "TALOS_ROLE=qa", "TALOS_BASE_BRANCH=stale")
	for _, args := range [][]string{nil, {"--role", "qa", "--"}} {
		var out, diag bytes.Buffer
		code := runVerifyCommand(t.Context(), e, args, &out, &diag)
		if code != 2 || out.Len() != 0 || strings.Count(diag.String(), "bash tests/run-tests.sh --changed origin/<base> --strict") != 1 {
			t.Fatalf("bare QA: %d %q %q", code, out.String(), diag.String())
		}
	}
	args := []string{"--issue", "7", "--worktree", "identity only", "--role", "developer", "--base", "release/a", "--",
		"bash", "-c", `printf '%s|%s|%s|%s|%s|%s' "$TALOS_ISSUE_NUMBER" "$TALOS_WORKTREE_PATH" "$TALOS_ROLE" "$TALOS_BASE_BRANCH" "$1" "$2"; echo diagnostic >&2; exit 9`,
		"test", "--all", "$(touch injected)"}
	var out, diag bytes.Buffer
	code := runVerifyCommand(t.Context(), e, args, &out, &diag)
	if code != 9 || out.String() != "7|identity only|developer|release/a|--all|$(touch injected)" || diag.String() != "talos:verify issue=7 worktree=identity only\ndiagnostic\n" {
		t.Fatalf("targeted command: %d %q %q", code, out.String(), diag.String())
	}
	if _, err := os.Stat(filepath.Join(e.Dir, "injected")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("interpreted an argument as shell: %v", err)
	}
}

func TestVerifyReadOnlyCanOnlyListGuards(t *testing.T) {
	t.Setenv("TALOS_RESULT_READONLY", "1")
	e, _ := promptFixture(t, "TALOS_RESULT_READONLY=1")
	promptFile(t, e.Dir, ".talos/env", "malformed")
	for _, args := range [][]string{{"--all"}, {"--role", "developer", "--", "touch", "ran"}} {
		var out, diag bytes.Buffer
		code := runVerifyCommand(t.Context(), e, args, &out, &diag)
		if code != 1 || out.String() != "stop reason=result-readonly\n" || diag.Len() != 0 {
			t.Fatalf("readonly %q: %d %q %q", args, code, out.String(), diag.String())
		}
	}
	var out, diag bytes.Buffer
	if code := runVerifyCommand(t.Context(), e, []string{"--guards"}, &out, &diag); code != 0 || out.Len()+diag.Len() != 0 {
		t.Fatalf("guard listing read identity or ran checks: %d %q %q", code, out.String(), diag.String())
	}
}

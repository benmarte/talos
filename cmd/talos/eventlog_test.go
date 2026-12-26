package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/events"
)

func eventCheckout(t *testing.T, cfg string) string {
	t.Helper()
	dir := configDir(t)
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("TALOS_HARNESS", "codex")
	for _, name := range []string{"TALOS_RESULT_READONLY", "TALOS_DISPATCH_ID", "TALOS_ROLE", "TALOS_RESULT_CONTEXT", "TALOS_RUN_PID"} {
		t.Setenv(name, "")
	}
	for _, name := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(dir, ".git", name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	promptFile(t, dir, ".git/HEAD", "ref: refs/heads/main\n")
	promptFile(t, dir, "talos.pipeline.json", cfg)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func TestEventLogNoteAndFilters(t *testing.T) {
	dir := eventCheckout(t, `{"events":{"path":"custom/notes.jsonl"}}`)
	path := filepath.Join(dir, ".git/custom/notes.jsonl")
	var out, diag bytes.Buffer
	runLog := func(body string, args ...string) string {
		t.Helper()
		out.Reset()
		diag.Reset()
		if code := runEventLog(t.Context(), args, strings.NewReader(body), &out, &diag); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, diag.String())
		}
		return out.String()
	}
	if got := runLog("", "path"); got != path+"\n" {
		t.Fatalf("path %q", got)
	}
	if got := runLog("", "tail"); got != "" {
		t.Fatalf("missing history: %q", got)
	}
	prefix := strings.Repeat("a", 499)
	runLog(prefix+"é", "note", "--issue", "5", "--pr", "6", "--kind", "unblocked", "--body-file", "-")
	runLog("", "note", "--issue", "7", "--kind", "code-pushed")
	got := runLog("", "list", "--issue", "5", "--event", "hand_note", "--role", "orchestrator", "--last", "1", "--json")
	row, ok := events.ParseRow([]byte(got))
	pr, _ := row.Int("pr")
	if !ok || row["body"] != prefix || row["kind"] != "unblocked" || pr != 6 {
		t.Fatalf("wrong filtered note: %q", got)
	}
	if got := runLog("", "tail", "--issue", "7"); !strings.HasSuffix(got, "\thand_note\torchestrator\t7\t\t\t\n") {
		t.Fatalf("table: %q", got)
	}
}

func TestEventLogRefusesInvalidAndRestrictedWrites(t *testing.T) {
	dir := eventCheckout(t, `{"events":{"enabled":false}}`)
	args := []string{"note", "--issue", "1", "--kind", "spec-revised"}
	file := promptFile(t, dir, "body", "private")
	if err := os.Symlink(file, file+".link"); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range [][]string{
		{"note", "--kind", "unblocked"}, {"note", "--issue", "+1", "--kind", "unblocked"},
		{"note", "--issue", "1", "--kind", "custom"}, append(args, "--body-file", file+".link"),
		{"import-usage", "--dry-run"}, {"import-usage", "--session-dir", dir, "--since", "2025-02-29"},
		{"import-usage", "--transcript", file, "--repo", "invalid"}, {"list", "--issue", "--json"},
	} {
		if code := runEventLog(t.Context(), invalid, nil, io.Discard, io.Discard); code != 2 {
			t.Errorf("%q: exit %d", invalid, code)
		}
	}
	if code := runEventLog(t.Context(), args, nil, io.Discard, io.Discard); code != 0 {
		t.Fatalf("disabled note exit %d", code)
	}
	t.Setenv("TALOS_RESULT_READONLY", "1")
	in := strings.NewReader("sensitive")
	for _, restricted := range [][]string{append(args, "--body-file", "-"), {"import-usage", "--session-dir", dir}} {
		if code := runEventLog(t.Context(), restricted, in, io.Discard, io.Discard); code != 1 || in.Len() != len("sensitive") {
			t.Fatalf("unguarded %v", restricted)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", events.DefaultPath)); !os.IsNotExist(err) {
		t.Fatalf("unexpected journal: %v", err)
	}
}

func TestEventUsageUsesCheckoutAndRespectsDisable(t *testing.T) {
	dir := eventCheckout(t, `{"events":{"enabled":false}}`)
	file := promptFile(t, dir, "agent-x.jsonl", `{"type":"user","message":{"role":"user","content":"work on a/b issue #4"}}
{"message":{"usage":{"output_tokens":15}}}`)
	args := []string{"import-usage", "--repo", "a/b", "--transcript", file}
	for _, enabled := range []bool{false, true} {
		if enabled {
			promptFile(t, dir, "talos.pipeline.json", `{"events":{"path":"custom/events"}}`)
		}
		var out bytes.Buffer
		if code := runEventLog(t.Context(), args, nil, &out, io.Discard); code != 0 || strings.HasPrefix(out.String(), "imported=1 ") != enabled {
			t.Fatalf("enabled=%t: %d, %s", enabled, code, out.String())
		}
	}
	rows, _, err := events.Read(filepath.Join(dir, ".git/custom/events"))
	if err != nil || len(rows) != 1 || rows[0]["repo"] != "a/b" {
		t.Fatalf("import: %v %v", rows, err)
	}
}

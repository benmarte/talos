package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/review"
)

func promptFixture(t *testing.T, extra ...string) (*engine.Engine, string) {
	t.Helper()
	dir := t.TempDir()
	tmp := filepath.Join(dir, "private prompts")
	for _, path := range []string{tmp, filepath.Join(dir, ".git/objects"), filepath.Join(dir, ".git/refs")} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	promptFile(t, dir, ".git/HEAD", "ref: refs/heads/main\n")
	promptFile(t, dir, "talos.pipeline.json", `{"vcs":{"provider":"file"},"base_branch":"main","limits":{"tokens_per_issue":100}}`)
	env := append([]string{"HOME=" + dir, "TMPDIR=" + tmp, "PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}, extra...)
	cfg, err := config.Load(t.Context(), dir, env)
	if err != nil {
		t.Fatal(err)
	}
	e, err := engine.Open(t.Context(), dir, env, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	return e, tmp
}

func promptFile(t *testing.T, dir, name, text string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runPromptCommand(ctx context.Context, e *engine.Engine, args []string, stdout, stderr io.Writer) int {
	req, tmp, err := promptArgs(e.Dir, e.Env, args)
	if err != nil {
		return promptStop(stdout, err, "usage")
	}
	return renderPrompt(ctx, e, req, tmp, stdout, stderr)
}

func promptOutput(t *testing.T, e *engine.Engine, tmp string, args ...string) string {
	t.Helper()
	var out, diag bytes.Buffer
	if code := runPromptCommand(t.Context(), e, args, &out, &diag); code != 0 {
		t.Fatalf("prompt %q: code %d, output %q, diagnostic %q", args, code, out.String(), diag.String())
	}
	path := strings.TrimSuffix(strings.TrimPrefix(out.String(), "prompt_file="), "\n")
	if out.String() != "prompt_file="+path+"\n" || strings.ContainsAny(path, "\r\n") || filepath.Dir(path) != tmp || !strings.HasPrefix(filepath.Base(path), "talos-prompt.") {
		t.Fatalf("invalid prompt line %q", out.String())
	}
	if info, err := os.Lstat(path); err != nil || info.Mode() != 0o600 {
		t.Fatalf("unsafe prompt file: %v %v", info, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestPromptLocalDataAndDeveloperCleanup(t *testing.T) {
	e, tmp := promptFixture(t, "TALOS_PROMPT_ONLY=1")
	promptFile(t, e.Dir, "prior", "change {{ISSUE}}\nsecond line\n")
	promptFile(t, e.Dir, "hook", "context {{PR}}\n")
	promptFile(t, e.Dir, "red", "test failure")
	promptFile(t, e.Dir, "restored", "keep earlier work")
	body := promptFile(t, e.Dir, ".talos/developer-pr-7.body", "stale")
	text := promptOutput(t, e, tmp, "developer", "--issue", "7", "--draft", "--shape", "fix-round", "--pr", "9", "--driver-checkout",
		"--spec-source", "issue-body", "--prior-file", "prior", "--preamble-file", "hook", "--ci-failure-file", "red", "--saved-work-file", "restored")
	for _, want := range []string{"context {{PR}}\nYou are the Developer.", "the issue body (PM was skipped)", "Fix round: PR #9", "Open the PR as a DRAFT", "change {{ISSUE}}\nsecond line\nEND_DATA_", "test failure", "keep earlier work", "driver's checkout"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q from developer prompt", want)
		}
	}
	if !strings.Contains(text, "Talos executable: ") || !strings.Contains(text, " template NAME.md") || strings.Contains(text, "pipeline-verify.sh") {
		t.Fatalf("manual prompt needs a legacy installation: %s", text)
	}
	if template := invoke(t, 0, "template", "pr-opened.md"); !strings.Contains(template, "**PR opened:** ${PR}") {
		t.Fatal("missing embedded verdict template")
	}
	invoke(t, 2, "template", "../agents/developer.md")
	for _, path := range []string{body, filepath.Join(e.Dir, ".git/talos/events.jsonl")} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected %s after prompt-only render: %v", path, err)
		}
	}
	promptFile(t, e.Dir, "templates/prompts/planner.md", "untrusted override")
	promptFile(t, e.Dir, "empty", "")
	text = promptOutput(t, e, tmp, "planner", "--issue", "7", "--title-file", "prior", "--body-file", "empty")
	if !strings.Contains(text, "Epic title: change {{ISSUE}}") || strings.Contains(text, "untrusted override") {
		t.Fatalf("wrong planner template or second expansion: %q", text)
	}
}

func TestPromptRecordsOnlySuccessfulJudgments(t *testing.T) {
	sha, epoch := strings.Repeat("a", 40), strings.Repeat("b", 32)
	e, tmp := promptFixture(t, "PIPELINE_RUN_ID=run-4", "TALOS_DISPATCH_ID=5-6", "TALOS_DISPATCH_SHA="+sha, "TALOS_DISPATCH_EPOCH="+epoch, "TALOS_PROMPT_ONLY=1")
	args := []string{"reviewer", "--issue", "7", "--pr", "9", "--draft"}
	text := promptOutput(t, e, tmp, args...)
	if !strings.Contains(text, "This is a draft review") || !strings.Contains(text, "Coverage "+sha) {
		t.Fatalf("missing pinned draft review: %q", text)
	}
	state := filepath.Join(e.Dir, ".git/talos")
	for name, mode := range map[string]os.FileMode{"stage-start": 0o700, "stage-start/reviewer-pr9": 0o600, "events.jsonl": 0o600} {
		if info, err := os.Lstat(filepath.Join(state, name)); err != nil || info.Mode().Perm() != mode {
			t.Fatalf("unsafe %s: %v %v", name, info, err)
		}
	}
	// A failed retry must not invalidate the earlier, still usable receipt.
	e.Env = append(e.Env, "TALOS_DISPATCH_ID=5-7", "TALOS_DISPATCH_EPOCH="+epoch+"\nforged")
	var out, diag bytes.Buffer
	if code := runPromptCommand(t.Context(), e, args, &out, &diag); code != 1 || out.String() != "stop reason=head-unresolved\n" {
		t.Fatalf("malformed pin: %d %q", code, out.String())
	}
	judgment, err := review.LoadJudgment(state, "post-approval", 9, "reviewer", review.Dispatch{Role: "reviewer", PR: 9, ID: "5-6", Head: sha})
	if err != nil || judgment.Epoch != epoch || judgment.Started <= 0 {
		t.Fatalf("unusable receipt: %+v %v", judgment, err)
	}
	rows, skipped, err := events.Read(filepath.Join(state, "events.jsonl"))
	if err != nil || skipped != 0 || len(rows) != 1 || rows[0].Kind() != "stage_start" || rows[0]["stage"] != "reviewer" || rows[0]["input_sha"] != sha || rows[0]["dispatch_id"] != "5-6" || rows[0]["run_id"] != "run-4" {
		t.Fatalf("wrong stage history: %+v %d %v", rows, skipped, err)
	}
	if files, err := os.ReadDir(tmp); err != nil || len(files) != 1 {
		t.Fatalf("failed retry leaked scratch: %v %v", files, err)
	}
}

func TestPromptStrictBudgetBeforeStageStart(t *testing.T) {
	e, tmp := promptFixture(t, "TALOS_BUDGET_STRICT=1")
	args := []string{"pm", "--issue", "7"}
	promptOutput(t, e, tmp, args...)
	var out, diag bytes.Buffer
	if code := runPromptCommand(t.Context(), e, args, &out, &diag); code != 1 || out.String() != "stop reason=budget-unknown\n" {
		t.Fatalf("pending dispatch did not stop retry: %d %q", code, out.String())
	}
	rows, _, err := events.Read(filepath.Join(e.Dir, ".git/talos/events.jsonl"))
	if err != nil || len(rows) != 1 || rows[0]["stage"] != "pm" {
		t.Fatalf("wrong start history after strict refusal: %+v %v", rows, err)
	}
}

func TestPromptRefusesLinkedReceiptDirectory(t *testing.T) {
	e, tmp := promptFixture(t, "TALOS_DISPATCH_ID=1", "TALOS_DISPATCH_SHA="+strings.Repeat("a", 40))
	state := filepath.Join(e.Dir, ".git/talos")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(tmp, filepath.Join(state, "stage-start")); err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	args := []string{"reviewer", "--issue", "7", "--pr", "9"}
	if code := runPromptCommand(t.Context(), e, args, &out, &diag); code != 1 || out.String() != "stop reason=scratch-unavailable\n" {
		t.Fatalf("linked receipt: %d %q", code, out.String())
	}
	if files, err := os.ReadDir(tmp); err != nil || len(files) != 0 {
		t.Fatalf("linked directory contains prompt or receipt: %v %v", files, err)
	}
}

func TestPromptRefusalsLeaveNoDispatch(t *testing.T) {
	e, tmp := promptFixture(t, "TALOS_DISPATCH_ID=3-4", "TALOS_DISPATCH_SHA="+strings.Repeat("c", 40))
	promptFile(t, e.Dir, "large", strings.Repeat("a", promptInputLimit+1))
	promptFile(t, e.Dir, "binary", "before\x00after")
	if err := os.Symlink("talos.pipeline.json", filepath.Join(e.Dir, "link")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args   string
		code   int
		reason string
	}{
		{"", 2, "unknown-role"}, {"../reviewer --issue 7 --pr 9", 2, "unknown-role"},
		{"reviewer --issue 7 --pr -1", 2, "usage"}, {"qa --issue 7 --pr 9 --qa-run-rc 0", 2, "usage"},
		{"reviewer --issue 7 --pr 9 --shape fix-round", 2, "shape-unsupported"},
		{"reviewer --issue 7 --pr 9 --shape unknown", 2, "unknown-shape"},
		{"planner --issue 7", 1, "value-missing"}, {"pm --issue 7 --prior-file large", 1, "file-unreadable"},
		{"pm --issue 7 --body-file link", 1, "file-unreadable"}, {"pm --issue 7 --title-file binary", 1, "file-unreadable"},
		{"pm --issue 7 --prior-file .", 1, "file-unreadable"}, {"pm --issue 7 --prior-file /dev/null", 1, "file-unreadable"},
	} {
		var out, diag bytes.Buffer
		if code := runPromptCommand(t.Context(), e, strings.Fields(tc.args), &out, &diag); code != tc.code || out.String() != "stop reason="+tc.reason+"\n" {
			t.Errorf("%q: got %d, %q, diagnostic %q", tc.args, code, out.String(), diag.String())
		}
	}
	if _, err := os.Lstat(filepath.Join(e.Dir, ".git/talos")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rejected command touched state: %v", err)
	}
	if files, err := os.ReadDir(tmp); err != nil || len(files) != 0 {
		t.Fatalf("rejected command left scratch: %v %v", files, err)
	}
}

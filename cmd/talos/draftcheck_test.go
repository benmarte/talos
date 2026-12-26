package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// auxiliaryDir is an empty project with an operator's clean environment.
func auxiliaryDir(t *testing.T) string {
	t.Helper()
	dir := configDir(t)
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "TALOS_") && name != "TALOS_HOME" || strings.HasPrefix(name, "PIPELINE_") ||
			strings.HasPrefix(name, "GITLAB_") || name == "GITHUB_TOKEN" || name == "GH_TOKEN" || name == "GH_HOST" || name == "GL_HOST" || name == "OAUTH_TOKEN" {
			t.Setenv(name, "")
		}
	}
	t.Setenv("PATH", dir) // no login helper of the developer's
	return dir
}

func auxiliaryFile(t *testing.T, name, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func draftCheck(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, diag strings.Builder
	code := runDraftCheck(t.Context(), args, &out, &diag)
	return code, out.String(), diag.String()
}

func TestDraftCheckAnswers(t *testing.T) {
	auxiliaryDir(t)
	const workflow = ".github/workflows/ci.yml"
	for _, step := range []struct {
		workflow, config string
		args             []string
		out, diag        string
	}{
		{"", "", nil, "none", ""},
		{"", "", []string{"resolve"}, "true", ""},
		{"on: pull_request\njobs:\n  t:\n    runs-on: x\n", "", []string{"check"}, "no-skip", ""},
		{"", "", []string{"resolve"}, "true", "CI does not skip draft PRs"},
		{"on: pull_request\njobs:\n  t:\n    if: github.event.pull_request.draft != true\n", "", nil, "no-ready-trigger", ""},
		{"", "", []string{"check", ".github/workflows"}, "no-ready-trigger", ""},
		{"", "", []string{"check", "absent"}, "none", ""},
		{"", "", []string{"resolve"}, "false", "using the ready PR flow"},
		{"", "", []string{"ready-gate"}, "off", ""},
		{"", `{"pr":{"draft":true,"ready_gate":"qa-local"}}`, []string{"ready-gate"}, "qa-local", ""},
		{"", `{"pr":{"draft":true},"merge":{"required_checks":["unit"]}}`, []string{"ci-parallel"}, "true", ""},
		{"", "", []string{"queue-ci"}, "pr", ""},
		{"", "", []string{"bogus"}, "unknown", "usage: "},
		{"", "", []string{"resolve", "extra"}, "unknown", "usage: "},
		{"", "", []string{"check", "a", "b"}, "unknown", "usage: "},
	} {
		if step.workflow != "" {
			auxiliaryFile(t, workflow, step.workflow)
		}
		if step.config != "" {
			auxiliaryFile(t, "talos.pipeline.json", step.config)
		}
		code, out, diag := draftCheck(t, step.args...)
		if code != 0 || out != step.out+"\n" || !strings.Contains(diag, step.diag) || step.diag == "" && diag != "" {
			t.Errorf("%q: exit %d, out=%q diag=%q", step.args, code, out, diag)
		}
	}
	// No answer is better than one from half a configuration, but the
	// workflows can still be read.
	auxiliaryFile(t, "talos.pipeline.json", `{"pr":`)
	for _, mode := range []string{"resolve", "ready-gate", "ci-parallel", "queue-ci"} {
		if code, out, diag := draftCheck(t, mode); code != 3 || out != "" || diag == "" {
			t.Errorf("%s with a broken config: exit %d, out=%q diag=%q", mode, code, out, diag)
		}
	}
	if code, out, _ := draftCheck(t, "check"); code != 0 || out != "no-ready-trigger\n" {
		t.Errorf("check with a broken config: exit %d %q", code, out)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var out, diag strings.Builder
	if code := runDraftCheck(ctx, nil, &out, &diag); code == 0 || out.Len() != 0 {
		t.Errorf("canceled: exit %d %q", code, out.String())
	}
}

func TestDraftCheckEditIsOperatorOnly(t *testing.T) {
	auxiliaryDir(t)
	const workflow = ".github/workflows/ci.yml"
	const before = "on:\n  pull_request:\njobs:\n  t:\n    runs-on: x\n"
	auxiliaryFile(t, workflow, before)
	for _, args := range [][]string{{"edit"}, {"edit", ""}, {"edit", workflow, "--force"}, {"edit", workflow, "--write", "x"}, {"edit", "ci.yml"}} {
		if code, out, diag := draftCheck(t, args...); code != 1 || out != "" || !strings.HasPrefix(diag, "refused: ") {
			t.Errorf("%q: exit %d, out=%q diag=%q", args, code, out, diag)
		}
	}
	read := func() string {
		data, err := os.ReadFile(workflow)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for _, name := range []string{"TALOS_RESULT_READONLY", "TALOS_ROLE", "TALOS_DISPATCH_ID", "TALOS_RUN_PID", "TALOS_LANE_STOP"} {
		t.Setenv(name, "1")
		if code, out, diag := draftCheck(t, "edit", workflow, "--write"); code != 1 || out != "" || !strings.Contains(diag, "operator context required") {
			t.Errorf("%s: exit %d, out=%q diag=%q", name, code, out, diag)
		}
		if code, out, _ := draftCheck(t, "edit", workflow); code != 0 || !strings.Contains(out, "+    if: ") {
			t.Errorf("%s: preview exit %d %q", name, code, out)
		}
		t.Setenv(name, "")
	}
	if read() != before {
		t.Fatal("a preview or a stage wrote the workflow")
	}
	code, out, diag := draftCheck(t, "edit", workflow, "--write")
	if code != 0 || diag != "" || !strings.HasSuffix(out, "written: "+workflow+"\n") {
		t.Fatalf("exit %d, out=%q diag=%q", code, out, diag)
	}
	if _, out, _ := draftCheck(t); out != "ok\n" {
		t.Errorf("after the edit: %q\n%s", out, read())
	}
}

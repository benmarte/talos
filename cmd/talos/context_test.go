package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestContextCommandsRejectBeforeConfig(t *testing.T) {
	dir := configDir(t)
	if err := os.WriteFile(filepath.Join(dir, "talos.pipeline.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TALOS_RESULT_READONLY", "1")
	for _, tc := range []struct {
		args string
		code int
		stop string
	}{
		{"env --extra", 2, "usage"},
		{"docs-gate 9", 2, "usage"},
		{"docs-gate 9 --issue 7 --pr 8", 2, "usage"},
		{"docs-gate +9 --issue 7", 2, "usage"},
		{"docs-gate 9 --issue 0", 2, "usage"},
		{"docs-gate 9 --issue 7", 1, "result-readonly"},
		{"env", 1, "config-unreadable"},
	} {
		var out, diagnostic strings.Builder
		code := runContextCommand(t.Context(), strings.Fields(tc.args), &out, &diagnostic)
		if code != tc.code || out.String() != "stop reason="+tc.stop+"\n" {
			t.Errorf("%s: code=%d stdout=%q stderr=%q", tc.args, code, out.String(), diagnostic.String())
		}
	}
}

func TestEnvironmentReadonlyOffline(t *testing.T) {
	dir := configDir(t)
	t.Setenv("TALOS_RESULT_READONLY", "1")
	t.Setenv("CLAUDE_PLUGIN_ROOT", dir)
	if err := os.WriteFile(filepath.Join(dir, "talos.pipeline.json"), []byte(`{"vcs":{"provider":"file"},"roles":{"planner":true},"merge":{"auto":false},"base_branch":"release"}`), 0600); err != nil {
		t.Fatal(err)
	}
	var out, diagnostic strings.Builder
	if code := runContextCommand(t.Context(), []string{"env"}, &out, &diagnostic); code != 0 {
		t.Fatalf("env: code=%d stdout=%q stderr=%q", code, out.String(), diagnostic.String())
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"SCRIPTS_DIR=" + filepath.Dir(exe) + "\n", "AGENT_SOURCE=plugin (talos:<role>, $CLAUDE_PLUGIN_ROOT set)\nBASE_BRANCH=release\n", "PR_DRAFT=false\n", "ORCHESTRATOR=llm\n", "ref=llm-loop\nref=planner\nref=human-merge\nref=file-mode\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in %q", want, out.String())
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "plan.md")); !os.IsNotExist(err) {
		t.Fatalf("environment initialized the file tracker: %v", err)
	}
}

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func offlineProject(t *testing.T, config string) string {
	t.Helper()
	dir := configDir(t)
	t.Setenv("PATH", dir)
	t.Setenv("TALOS_HARNESS", "codex")
	if err := os.WriteFile(filepath.Join(dir, "talos.pipeline.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestProviderCommandsValidateBeforeActing(t *testing.T) {
	offlineProject(t, `{"vcs":`)
	invoke(t, 3, "vcs", "list-issues")
	invoke(t, 3, "agents", "--resolve", "developer")
	for _, command := range []string{"vcs", "agents", "config"} {
		if got := invoke(t, 0, command, "--help"); !strings.Contains(got, "talos "+command+" ") {
			t.Errorf("missing %s usage", command)
		}
	}
	for _, args := range [][]string{
		{"vcs"}, {"vcs", "--bad"}, {"agents"}, {"agents", "--resolve"},
		{"agents", "--resolve", "qa\nrunner=custom"}, {"agents", "--resolve", "qa", "extra"},
		{"config", "get"}, {"config", "get", "one", "two"}, {"config", "--dump", "extra"},
	} {
		invoke(t, 2, args...)
	}
}

func TestVCSFileProviderReadsOnlyExplicitStdin(t *testing.T) {
	dir := offlineProject(t, `{"vcs":{"provider":"file"}}`)
	if err := os.WriteFile(filepath.Join(dir, "plan.md"), []byte("- [ ] Test offline <!-- id: 7 -->\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	const body = "first line\nsecond line"
	if _, err := w.WriteString(body); err != nil {
		w.Close()
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	var out, diagnostic bytes.Buffer
	if code := runVCS(t.Context(), []string{"list-issues"}, r, &out, &diagnostic); code != 0 || !strings.Contains(out.String(), "Test offline") {
		t.Fatalf("list: exit %d, stdout=%q stderr=%q", code, out.String(), diagnostic.String())
	}
	if code := runVCS(t.Context(), []string{"comment-issue", "7", "--body-file", "-"}, r, &out, &diagnostic); code != 0 {
		t.Fatalf("comment: exit %d, stderr=%q", code, diagnostic.String())
	}
	got := invoke(t, 0, "vcs", "view-issue", "7")
	if !strings.Contains(got, "first line") || !strings.Contains(got, "second line") {
		t.Fatalf("comment did not reach the issue intact: %q", got)
	}
}

func TestVCSRetainsNonzeroProviderOutput(t *testing.T) {
	offlineProject(t, `{"vcs":{"provider":"file"}}`)
	var out, diagnostic bytes.Buffer
	code := run(t.Context(), []string{"vcs", "pr-mergeable", "7"}, &out, &diagnostic)
	if code != 2 || strings.TrimSpace(out.String()) != "UNKNOWN" {
		t.Fatalf("pr-mergeable: exit %d, stdout=%q stderr=%q", code, out.String(), diagnostic.String())
	}
}

func TestResolveReportsOnlyEffectiveConnection(t *testing.T) {
	offlineProject(t, `{"agents":{
		"profile":"other", "runner":"custom", "runner_cmd":"private-command", "runner_args":["private-arg"],
		"profiles":{
			"other":{"model":"other-model"},
			"local":{"model":"local-model", "effort":"low", "roles":{"qa":{"profile":"other", "effort":"high"}}}
		}
	}}`)
	t.Setenv("TALOS_PROFILE", "local")
	t.Setenv("PRIVATE_TOKEN", "private-environment-value")
	for role, want := range map[string]string{
		"developer": "runner=custom runner_cmd=<masked> model=local-model effort=low\n",
		"qa":        "runner=custom runner_cmd=<masked> model=other-model effort=high profile=other origin=role-profile\n",
	} {
		var out, diagnostic bytes.Buffer
		code := run(t.Context(), []string{"agents", "--resolve", role}, &out, &diagnostic)
		if code != 0 || out.String() != want || diagnostic.Len() != 0 {
			t.Errorf("%s: exit %d, stdout=%q stderr=%q", role, code, out.String(), diagnostic.String())
		}
	}
}

func TestResolveDoesNotEchoUnsafeValues(t *testing.T) {
	for _, tc := range []struct {
		config string
		code   int
	}{
		{`{"agents":{"runner":"private-invalid-runner"}}`, 1},
		{`{"agents":{"profile":"private-unknown"}}`, 4},
		{`{"agents":{"model":"env:private_reference"}}`, 0},
		{`{"agents":{"model":"model\nrunner_cmd=private-command"}}`, 0},
	} {
		t.Run(tc.config, func(t *testing.T) {
			offlineProject(t, tc.config)
			var out, diagnostic bytes.Buffer
			code := run(t.Context(), []string{"agents", "--resolve", "qa"}, &out, &diagnostic)
			if code != tc.code || strings.Contains(out.String()+diagnostic.String(), "private") ||
				code != 0 && (out.Len() != 0 || diagnostic.Len() == 0) {
				t.Fatalf("exit %d, stdout=%q stderr=%q", code, out.String(), diagnostic.String())
			}
		})
	}
}

func TestConfigGetAndDumpRespectLayers(t *testing.T) {
	offlineProject(t, `{"merge":{"auto":null},"limits":{"max_fix_attempts":4},"verify":["one","two"]}`)
	if err := os.WriteFile(filepath.Join(os.Getenv("TALOS_HOME"), "talos.pipeline.json"), []byte(`{"merge":{"auto":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MAX_FIX_ATTEMPTS", "6")
	for key, want := range map[string]string{
		"limits.max_fix_attempts": "6", "merge.auto": "false", "verify": "one\ntwo", "unknown.key": "",
	} {
		if got := invoke(t, 0, "config", "get", key); got != want {
			t.Errorf("get %s = %q, want %q", key, got, want)
		}
	}
	dump := invoke(t, 0, "config", "--dump")
	if !strings.HasSuffix(dump, "\x00") || !strings.Contains(dump, "\x00limits.max_fix_attempts\x006\x00") ||
		!strings.Contains(dump, "\x00merge.auto\x00false\x00") {
		t.Fatal("dump missing resolved NUL-delimited pairs")
	}
}

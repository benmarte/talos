package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func invoke(t *testing.T, want int, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var out, diagnostic bytes.Buffer
	code := run(ctx, args, &out, &diagnostic)
	if code != want || want != 0 && (out.Len() != 0 || diagnostic.Len() == 0) {
		t.Fatalf("%q: exit %d, want %d; stdout=%q stderr=%q", args, code, want, out.String(), diagnostic.String())
	}
	return out.String()
}

func configDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("HOME", dir)
	t.Setenv("TALOS_HOME", t.TempDir())
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	for _, name := range []string{"PIPELINE_CONFIG", "TALOS_PROFILE", "MAX_FIX_ATTEMPTS", "PIPELINE_REPO"} {
		t.Setenv(name, "")
	}
	return dir
}

func TestBadConfigDoesNotBlockHelpOrArgumentErrors(t *testing.T) {
	dir := configDir(t)
	if err := os.WriteFile(filepath.Join(dir, "talos.pipeline.json"), []byte(`{"agents":`), 0600); err != nil {
		t.Fatal(err)
	}
	invoke(t, 3, "config", "validate")
	t.Setenv("PATH", "")
	if got := invoke(t, 0, "ui", "--help"); !strings.Contains(got, "--events") {
		t.Fatalf("UI help omitted the file option: %q", got)
	}
	commandResult(t, 2, "stop reason=unknown-verb\n", "not-a-command")
	invoke(t, 2, "config", "show", "--raw")
	invoke(t, 2, "config", "explain")
	invoke(t, 2, "ui", "--port", "65536")
	invoke(t, 2, "ui", "--port", "0.0.0.0:7410")
}

// --show is the script's spelling and keeps its message; show is Talos's own.
func TestConfigShowUsageFollowsTheSpelling(t *testing.T) {
	configDir(t)
	wtWrite(t, "talos.pipeline.json", `{"agents":`) // usage comes before the config
	const script = "pipeline-config: --show: unknown option (usage: --show [--origin-only] [--profiles] [KEY-PREFIX])\n"
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--show", "--bogus"}, script},
		{[]string{"--show", "-x"}, script},
		{[]string{"--show", "--origin-only", "--profiles", "agents.", "--bogus"}, script},
		{[]string{"show", "--bogus"}, "usage: talos config show [--origin-only] [--profiles] [KEY-PREFIX]\n"},
	} {
		var out, diag bytes.Buffer
		if code := run(t.Context(), append([]string{"config"}, tc.args...), &out, &diag); code != 2 || out.Len() != 0 || diag.String() != tc.want {
			t.Errorf("%q: exit %d, stdout=%q stderr=%q", tc.args, code, out.String(), diag.String())
		}
	}
}

func TestProtocolUsageAndUnknownVerbChannels(t *testing.T) {
	configDir(t)
	t.Setenv("PATH", "")
	help := invoke(t, 0, "help")
	if !strings.HasPrefix(help, "usage: talos <verb>\nverbs:\n") || !strings.Contains(help, "verdict=ask-owner") {
		t.Fatalf("incomplete orchestrator help: %q", help)
	}
	for _, args := range [][]string{nil, {""}, {"bad\nverb", "--help"}} {
		var out, diag bytes.Buffer
		wantOut, wantDiag := "", help
		if len(args) > 1 {
			wantOut, wantDiag = "stop reason=unknown-verb\n", ""
		}
		if code := run(t.Context(), args, &out, &diag); code != 2 || out.String() != wantOut || diag.String() != wantDiag {
			t.Errorf("%q: exit %d stdout=%q stderr=%q", args, code, out.String(), diag.String())
		}
	}
}

func TestConfigHasOnlyCountsFileLayers(t *testing.T) {
	dir := configDir(t)
	t.Setenv("TALOS_PROFILE", "unknown-profile")
	t.Setenv("MAX_FIX_ATTEMPTS", "7")
	if err := os.WriteFile(filepath.Join(os.Getenv("TALOS_HOME"), "talos.pipeline.json"), []byte(`{"admission":{"verify_slots":0}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "talos.pipeline.json"), []byte(`{"merge":{"auto":false}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		key  string
		want int
	}{
		{"admission.verify_slots", 0},
		{"merge.auto", 0},
		{"agents.profile", 1},
		{"limits.max_fix_attempts", 1},
		{"limits.max_total_dispatches", 1},
	} {
		var out, diagnostic bytes.Buffer
		code := run(t.Context(), []string{"config", "--has", tc.key}, &out, &diagnostic)
		if code != tc.want || out.Len() != 0 || diagnostic.Len() != 0 {
			t.Errorf("--has %s: exit %d, want %d; stdout=%q stderr=%q", tc.key, code, tc.want, out.String(), diagnostic.String())
		}
	}
}

func TestConfigHasRejectsInvalidLayer(t *testing.T) {
	dir := configDir(t)
	if err := os.WriteFile(filepath.Join(dir, "talos.pipeline.json"), []byte(`{"merge":`), 0600); err != nil {
		t.Fatal(err)
	}
	invoke(t, 3, "config", "--has", "merge.auto")
}

func TestExplainRedactsAndRequiresAnExactKey(t *testing.T) {
	dir := configDir(t)
	const key = "notifications.slack.webhook"
	const secret = "https://example.invalid/private-webhook-value"
	t.Setenv("EXAMPLE_HOOK", secret)
	data := `{"notifications":{"slack":{"webhook":"env:EXAMPLE_HOOK"}}}`
	if err := os.WriteFile(filepath.Join(dir, "talos.pipeline.json"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	got := invoke(t, 0, "config", "explain", key)
	if !strings.HasPrefix(got, key+"\t") || !strings.HasSuffix(got, "\trepo\n") || strings.Contains(got, secret) || !strings.Contains(got, "env:EXAMPLE_HOOK") {
		t.Fatalf("expected a redacted reference and its origin: %q", got)
	}
	if got := invoke(t, 0, "config", "--show", "--origin-only", key); got != key+"\trepo\n" {
		t.Fatalf("origin-only exposed a value or omitted the source: %q", got)
	}
	invoke(t, 1, "config", "explain", "notifications.slack.web")
}

func TestConfigCallerDefaultWithoutLayers(t *testing.T) {
	dir := configDir(t)
	t.Setenv("PATH", dir)
	t.Setenv("TALOS_HARNESS", "")
	if got := invoke(t, 0, "config", "verify.qa_mode", "unset"); got != "unset" {
		t.Errorf("inferred from a missing layer instead of using the explicit default: %q", got)
	}
}

func TestConfigCallerDefaultsPreserveResolvedValues(t *testing.T) {
	offlineProject(t, `{"merge":{"auto":false,"required_checks":["build"]},"agents":{"model":"fixture"},"limits":{"max_fix_attempts":-1}}`)
	t.Setenv("MAX_FIX_ATTEMPTS", "")
	for _, tc := range []struct{ key, fallback, want string }{
		{"unknown.setting", "custom", "custom"},
		{"merge.method", "", ""},
		{"merge.auto", "true", "false"},
		{"verify.qa_mode", "local", "ci"},
		{"agents.restamp_model", "default", "fixture"},
		{"limits.max_fix_attempts", "8", "8"},
	} {
		if got := invoke(t, 0, "config", tc.key, tc.fallback); got != tc.want {
			t.Errorf("%s default %q: got %q, want %q", tc.key, tc.fallback, got, tc.want)
		}
	}
	if got := invoke(t, 0, "config", "--show", "limits.max_fix_attempts", "--origin-only", "--profiles"); got != "limits.max_fix_attempts\trepo\n" {
		t.Fatalf("origin-only prefix leaked value or profile: %q", got)
	}
	invoke(t, 2, "config", "--raw")
	invoke(t, 2, "config", "--show", "merge.auto", "--raw")
}

func TestConfigTypedPoliciesAndStrictRead(t *testing.T) {
	const project = `{"roles":{"qa":false},"pipeline":{"stages":["developer","reviewer"]},"vcs":{"provider":"file"}}` + "\n"
	dir := offlineProject(t, project)
	if got := invoke(t, 0, "config", "--project-layer"); got != project {
		t.Fatalf("project layer lost its original bytes: %q", got)
	}
	var p struct {
		Roles  map[string]bool
		Stages []string
	}
	data := invoke(t, 0, "config", "--stage-policy")
	if err := json.Unmarshal([]byte(data), &p); err != nil || strings.Join(p.Stages, ",") != "developer,reviewer" {
		t.Fatalf("stage policy %q: %v", data, err)
	}
	if qa, ok := p.Roles["qa"]; !ok || qa {
		t.Fatalf("lost explicit false role: %s", data)
	}
	if got := invoke(t, 0, "config", "--vcs-policy"); !strings.HasPrefix(got, "file ") {
		t.Fatalf("adapter policy: %q", got)
	}
	promptFile(t, dir, "talos.pipeline.json", "{")
	invoke(t, 3, "config", "--stage-policy")
	invoke(t, 3, "config", "--dump", "--strict")
	if got := invoke(t, 0, "config", "--vcs-policy"); got != "malformed\n" {
		t.Fatalf("broken adapter configuration was not distinguished: %q", got)
	}
}

func TestConfigGuardUsesOriginalProjectBytes(t *testing.T) {
	offlineProject(t, `{"merge":{"auto":true}}`)
	user := promptFile(t, os.Getenv("TALOS_HOME"), "talos.pipeline.json", `{}`)
	view := func(project string) string {
		t.Helper()
		var out, diag bytes.Buffer
		code := runConfigPolicy(t.Context(), "--guard-digest", []string{user}, strings.NewReader(project), &out, &diag)
		if code != 0 || !strings.HasPrefix(out.String(), "noslug:") {
			t.Fatalf("guard: code=%d stdout=%q stderr=%q", code, out.String(), diag.String())
		}
		return out.String()
	}
	if view(`{"merge":{"auto":true}}`) == view(`{"merge":{"auto":false}}`) {
		t.Fatal("the comparison ignored the pre-stage project layer")
	}
}

func TestSummarySeparatesUnknownZeroAndMalformed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	for _, tc := range []struct{ log, want string }{
		{`{"tokens":null,"summary":"private"}` + "\nnot json\n[]\n", "events=1 malformed=2 tokens=unrecorded tokens_unrecorded=1 cache_read_tokens=unrecorded cache_unrecorded=1"},
		{`{"tokens":0,"cache_read_tokens":17}
{"tokens":"20"}
{"tokens":-2}
`, "events=3 malformed=0 tokens=0 tokens_unrecorded=2 cache_read_tokens=17 cache_unrecorded=2"},
	} {
		if err := os.WriteFile(path, []byte(tc.log), 0600); err != nil {
			t.Fatal(err)
		}
		if got := invoke(t, 0, "events", "summary", path); got != tc.want+"\n" {
			t.Fatalf("summary = %q, want %q", got, tc.want)
		}
	}
}

func TestUIOutsideCheckoutOpensFleet(t *testing.T) {
	configDir(t)
	t.Setenv("TALOS_SETTINGS_IDLE_S", "1")
	got := invoke(t, 0, "ui", "--no-open", "--port", "0")
	if !strings.HasPrefix(got, "ui=http://127.0.0.1:") || !strings.Contains(got, "/?t=") || !strings.HasSuffix(got, "\nsettings: closed reason=idle\n") {
		t.Fatal("expected a Fleet bookmark and idle shutdown")
	}
}

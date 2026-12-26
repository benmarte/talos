package main

import (
	"bytes"
	"context"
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
	invoke(t, 2, "not-a-command")
	invoke(t, 2, "config", "show", "--raw")
	invoke(t, 2, "config", "explain")
	invoke(t, 2, "ui", "--port", "65536")
	invoke(t, 2, "ui", "--port", "0.0.0.0:7410")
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

func TestUIAutoDetectionRequiresCheckout(t *testing.T) {
	configDir(t)
	invoke(t, 1, "ui", "--port", "0")
}

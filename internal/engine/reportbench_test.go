package engine_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/engine"
)

// Only the synthetic custom runner is on this route. Even a successful stage
// tries to leave a branch, an untracked file and a forged usage line behind.
func benchFixture(t *testing.T) (offlineCheckout, engine.ReportSource, string, string) {
	t.Helper()
	goOffline(t)
	c := newOfflineCheckout(t)
	write := func(path, data string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(c.root, "home", ".talos", "talos.pipeline.json"), `{"agents":{"profiles":{"blue":{"model":"blue-model"}}},"projects":{"acme/widget":{"hooks":{"post_stage":"exit 1"}}}}`, 0o600)
	c.publish(t, `{"agents":{"runner":"custom","runner_cmd":"bench-fixture","profiles":{"red":{"model":"red-model"}}},"events":{"enabled":true},"hooks":{"post_stage":"exit 1"}}`)
	base := strings.TrimSpace(c.git(t, "rev-parse", "HEAD"))
	c.git(t, "remote", "set-url", "origin", "https://example.invalid/acme/widget.git")
	// HEAD and the checkout's policy differ from the task's pinned commit.
	write(filepath.Join(c.dir, "talos.pipeline.json"), `{"agents":{"runner":"custom","runner_cmd":"never-run"}}`, 0o600)
	c.git(t, "commit", "-qam", "later")
	write(filepath.Join(c.dir, "untracked"), "operator", 0o600)
	write(filepath.Join(c.dir, ".git", "talos", "events.jsonl"), "original\n", 0o600)
	write(filepath.Join(c.root, "prompt"), "private-prompt\n", 0o600)
	write(filepath.Join(c.root, "bin", "bench-fixture"), `#!/bin/sh
set -eu
[ "$(git rev-parse HEAD)" = "$BENCH_BASE" ]
[ "$(git rev-parse --abbrev-ref HEAD)" = HEAD ]
[ -z "$(git remote)" ]
[ ! -e untracked ]
[ ! -e answer ]
[ "$TALOS_MODEL" = "$TALOS_PROFILE-model" ]
[ "$TALOS_RESULT_READONLY" = 1 ]
[ -z "${TALOS_ISSUE-}${TALOS_PR-}${TALOS_RUN_MODELS-}${TALOS_ADMISSION_DIR-}${TALOS_WRITE_LOG-}" ]
grep -q '"enabled":false' "$PIPELINE_CONFIG"
if grep -q 'exit 1' "$PIPELINE_CONFIG" "$TALOS_HOME/talos.pipeline.json"; then exit 1; fi
grep -q 'private-prompt'
git update-ref refs/heads/scratch HEAD
printf '%s:%s\n' "$TALOS_PROFILE" "$PWD" >> "$BENCH_TRACE"
printf '%s' "$TALOS_PROFILE" > answer
printf '{"tokens":23}' > "$TALOS_USAGE_FILE"
printf 'talos:usage tokens=999\n' >&2
printf 'private agent output\n'
`, 0o700)
	trace := filepath.Join(c.root, "trace")
	c.env = append(c.env, "BENCH_BASE="+base, "BENCH_TRACE="+trace, "TALOS_ISSUE=91", "TALOS_PR=92", "TALOS_RUN_MODELS=operator", "TALOS_WRITE_LOG="+c.started, "TALOS_ADMISSION_DIR="+c.started, "TALOS_VERIFY_ENV_ID=private-toolchain")
	source := engine.ReportSource{Dir: c.dir, Env: c.env, LoadConfig: func() (*config.Config, int) {
		cfg, err := config.Load(t.Context(), c.dir, c.env)
		if err != nil {
			t.Fatal(err)
		}
		return cfg, 0
	}}
	return c, source, base, trace
}

func runBenchFixture(t *testing.T, source engine.ReportSource, suite, doc string, extra ...string) (int, string, string) {
	t.Helper()
	path := suite
	if !filepath.IsAbs(path) {
		path = filepath.Join(source.Dir, path)
	}
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	code := source.Run(t.Context(), append([]string{"bench", "--suite", suite}, extra...), &out, &diag)
	return code, out.String(), diag.String()
}

func TestReportBenchUsesPrivatePinnedGitAndRunnerState(t *testing.T) {
	c, source, base, trace := benchFixture(t)
	before := c.git(t, "status", "--porcelain") + c.git(t, "show-ref") + c.git(t, "worktree", "list", "--porcelain")
	doc := fmt.Sprintf(`{"stage":"developer","configurations":[{"name":"one","profile":"red"},{"name":"two","profile":"blue"}],"tasks":[{"id":"../escape","base":%q,"prompt":"prompt","verify":"test $(cat answer) = $TALOS_PROFILE"},{"id":"unknown","base":%q,"prompt":"prompt"}]}`, base, strings.Repeat("0", 40))
	// The embedded API's directory, not the test process's working directory,
	// anchors both --suite and the prompt relative to it.
	code, out, diag := runBenchFixture(t, source, "../suite.json", doc)
	rows := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(rows) != 5 || !strings.HasPrefix(rows[1], "one\t../escape\ttests=pass\t23\t") || !strings.HasPrefix(rows[3], "two\t../escape\ttests=pass\t23\t") || strings.Count(out, "error=base-sha") != 2 || strings.Contains(out+diag, "private") {
		t.Fatalf("bench: %d %q %q", code, out, diag)
	}
	log, err := os.ReadFile(trace)
	if err != nil || !strings.HasPrefix(string(log), "red:") || !strings.Contains(string(log), "\nblue:") {
		t.Fatalf("profile order: %q, %v", log, err)
	}
	for line := range strings.Lines(string(log)) {
		_, dir, _ := strings.Cut(strings.TrimSpace(line), ":")
		if _, err := os.Stat(dir); !strings.Contains(dir, "/talos/bench/") || !os.IsNotExist(err) {
			t.Errorf("uncontained or surviving checkout: %q, %v", dir, err)
		}
	}
	after := c.git(t, "status", "--porcelain") + c.git(t, "show-ref") + c.git(t, "worktree", "list", "--porcelain")
	events, err := os.ReadFile(filepath.Join(c.dir, ".git", "talos", "events.jsonl"))
	if before != after || err != nil || string(events) != "original\n" {
		t.Fatalf("live state changed: %s => %s, %q, %v", before, after, events, err)
	}
	c.nothingStarted(t)
}

func TestReportBenchRejectsRedirectedInputsAndAmbiguousOrigins(t *testing.T) {
	c, source, base, trace := benchFixture(t)
	suite := filepath.Join(c.root, "suite.json")
	dest := filepath.Join(c.root, "measurements.jsonl")
	if err := os.Symlink(c.root, filepath.Join(c.root, "redirected")); err != nil {
		t.Fatal(err)
	}
	doc := fmt.Sprintf(`{"stage":"developer","configurations":[{"name":"one","profile":"red"}],"tasks":[{"id":"one","base":%q,"prompt":"prompt"},{"id":"two","base":%q,"prompt":"redirected/prompt"}]}`, base, base)
	code, out, diag := runBenchFixture(t, source, suite, doc, "--measurements", dest)
	if code != 2 || out != "" || !strings.Contains(diag, "cannot read prompt") {
		t.Fatalf("redirected prompt: %d %q %q", code, out, diag)
	}
	c.git(t, "remote", "set-url", "--add", "origin", "https://example.invalid/other/widget.git")
	doc = strings.Replace(doc, "redirected/prompt", "prompt", 1)
	code, out, diag = runBenchFixture(t, source, suite, doc, "--measurements", dest)
	if code != 2 || out != "" || !strings.Contains(diag, "origin") {
		t.Fatalf("ambiguous origin: %d %q %q", code, out, diag)
	}
	for _, path := range []string{trace, dest} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("preflight created %s", path)
		}
	}
}

func TestReportBenchExportProtectsDestinationBeforeDispatch(t *testing.T) {
	c, source, base, trace := benchFixture(t)
	suite := filepath.Join(c.root, "suite.json")
	doc := fmt.Sprintf(`{"stage":"reviewer","configurations":[{"name":"private-config","profile":"red"}],"tasks":[{"id":"private-id","base":%q,"prompt":"prompt","verify":"test -f answer"},{"id":"unchecked","base":%q,"prompt":"prompt"}]}`, base, base)
	if err := os.Symlink(c.root, filepath.Join(c.dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("absent.jsonl", filepath.Join(c.dir, "target.jsonl")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"link/new.jsonl", "target.jsonl", "a/../unsafe.jsonl", ".git/talos/new.jsonl", "not-jsonl"} {
		code, out, diag := runBenchFixture(t, source, suite, doc, "--measurements", name)
		if code != 2 || out != "" || !strings.HasPrefix(diag, "bench: ") {
			t.Errorf("accepted %s: %d %q %q", name, code, out, diag)
		}
	}
	if _, err := os.Stat(trace); !os.IsNotExist(err) {
		t.Fatal("dispatched before export validation")
	}
	dest := filepath.Join(c.root, "receipts.jsonl")
	code, out, diag := runBenchFixture(t, source, suite, doc, "--measurements", dest)
	raw, err := os.ReadFile(dest)
	if code != 0 || err != nil || strings.Contains(string(raw), "private-") {
		t.Fatalf("export: %d %q %q %q %v", code, out, diag, raw, err)
	}
	var checked, unchecked map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	if dec.Decode(&checked) != nil || dec.Decode(&unchecked) != nil || checked["repo"] != "acme/widget" || checked["run_id"] == nil || checked["run_id"] == "" || checked["run_id"] != unchecked["run_id"] || checked["verdict"] != "PASS" || checked["test_cpu_s"] == nil || checked["tokens"] != float64(23) || unchecked["verdict"] != "FAIL" || unchecked["test_elapsed_s"] != nil {
		t.Fatalf("unexpected measurements: %q", raw)
	}
	info, err := os.Stat(dest)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("unprotected measurements: %v %v", info, err)
	}
	code, _, _ = runBenchFixture(t, source, suite, doc, "--measurements", dest)
	after, err := os.ReadFile(dest)
	if code != 2 || err != nil || !bytes.Equal(after, raw) {
		t.Fatalf("existing measurements changed: %d %q %v", code, after, err)
	}
	c.nothingStarted(t)
}

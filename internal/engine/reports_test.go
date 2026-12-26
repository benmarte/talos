package engine

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/config"
)

func localReportFixture(t *testing.T, policy string, extra ...string) ReportSource {
	t.Helper()
	dir := t.TempDir()
	engineFile(t, dir, "talos.pipeline.json", policy)
	engineFile(t, dir, ".git/HEAD", "ref: refs/heads/main\n")
	env := append([]string{"HOME=" + dir, "TALOS_HOME=" + t.TempDir(), "PATH=", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}, extra...)
	return ReportSource{Dir: dir, Env: env, LoadConfig: func() (*config.Config, int) {
		cfg, err := config.Load(t.Context(), dir, env)
		if err != nil || len(cfg.LoadErrors()) != 0 {
			t.Fatalf("policy: %v", err)
		}
		return cfg, 0
	}}
}

func TestReportBudgetAndTranscriptUseSeparateSources(t *testing.T) {
	transcript := filepath.Join(t.TempDir(), "session.jsonl")
	engineFile(t, filepath.Dir(transcript), "session.jsonl", `{"message":{"id":"x","usage":{"output_tokens":7}}}
{"message":{"id":"x","usage":{"output_tokens":9,"cache_read_input_tokens":3,"cache_creation_input_tokens":4},"body":"PRIVATE"}}`)
	s := localReportFixture(t, `{"events":{"path":"usage/history"},"limits":{"tokens_per_issue":100,"warn_at":0.75},"comments":{"header":"From {role}"}}`, "TALOS_TRANSCRIPT_PATH="+transcript)
	engineFile(t, s.Dir, ".git/usage/history", `{"event":"budget-blocked","issue":7,"role":"orchestrator"}
{"event":"qa","issue":7,"pr":8,"role":"qa","tokens":160,"summary":"PRIVATE"}
{"event":"qa","issue":9,"role":"qa","tokens":777}
[]`)
	var out, diag bytes.Buffer
	status := s.Run(t.Context(), []string{"cost", "--issue", "7", "--markdown"}, &out, &diag)
	if status != 0 || !strings.Contains(out.String(), "From orchestrator") || !strings.Contains(out.String(), "Budget: 80% of 200 (warn at 75%)") || strings.Contains(out.String(), "PRIVATE") || !strings.Contains(diag.String(), "skipped 1 malformed") {
		t.Fatalf("cost: %d %q %q", status, out.String(), diag.String())
	}
	out.Reset()
	status = s.Run(t.Context(), []string{"cost", "--summary", "--issue", "7"}, &out, &diag)
	if status != 0 || !strings.Contains(out.String(), "Orchestrator session: 1 calls, cache read 3, cache write 4, output 9") || strings.Contains(out.String(), "PRIVATE") || strings.Contains(out.String(), "777") {
		t.Fatalf("session: %d %q", status, out.String())
	}
	link := filepath.Join(s.Dir, "other.jsonl")
	if err := os.Symlink(transcript, link); err != nil {
		t.Fatal(err)
	}
	if reportSession(link) != nil || reportSession("session.jsonl") != nil {
		t.Fatal("untrusted transcript contributed to usage")
	}
}

func TestBudgetUsesTheSnapshotThatProducedTheSpendTable(t *testing.T) {
	s := localReportFixture(t, `{"limits":{"tokens_per_issue":100}}`)
	cfg, _ := s.LoadConfig()
	e := &Engine{Dir: s.Dir, Env: s.Env, Config: cfg}
	const ledger = ".git/talos/events.jsonl"
	const used = `{"role":"qa","issue":7,"tokens":125}`
	engineFile(t, s.Dir, ledger, used)
	var snapshot budgetLog
	if _, err := loadReportLog(filepath.Join(s.Dir, ledger), &snapshot); err != nil {
		t.Fatal(err)
	}
	// A grant arrives after the report took its snapshot.
	engineFile(t, s.Dir, ledger, used+"\n"+`{"role":"orchestrator","event":"budget-blocked","issue":7}`)
	if got := e.reportBudget(t.Context(), "7", &snapshot); !strings.Contains(got, `"status":"exceeded"`) || !strings.Contains(got, `"pct":125`) {
		t.Fatalf("new grant rewrote historical spend: %q", got)
	}
	if code, line, err := e.Budget(t.Context(), 7); code != 0 || err != nil || !strings.Contains(line, "effective=200 pct=62") {
		t.Fatalf("gate failed to see live grant: %d %s %v", code, line, err)
	}
}

func TestReportReadOnlyAliasesDoNotTouchProposalState(t *testing.T) {
	s := localReportFixture(t, `{"vcs":{"repo":"example/project"},"retro":{"propose":true}}`, "TALOS_ROLE=qa")
	engineFile(t, s.Dir, ".git/talos/events.jsonl", `{"event":"merged","role":"orchestrator","repo":"example/project","issue":7,"pr":8,"ts":"2026-01-05T00:00:00Z"}`)
	if err := os.Symlink("events.jsonl", filepath.Join(s.Dir, ".git/talos/retro-proposals.jsonl")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"events", "retro"}, {"retro", "--json"}, {"retro", "--merges"}} {
		var out, diag bytes.Buffer
		if status := s.Run(t.Context(), args, &out, &diag); status != 0 || out.Len() == 0 || diag.Len() != 0 || len(args) == 2 && args[0] == "retro" && !json.Valid(out.Bytes()) {
			t.Errorf("%s: %d %q %q", args, status, out.String(), diag.String())
		}
	}
	var out, diag bytes.Buffer
	if status := s.Run(t.Context(), []string{"retro"}, &out, &diag); status == 0 || !strings.Contains(diag.String(), "unsafe proposal ledger") {
		t.Fatalf("retro accepted redirected state: %d %q %q", status, out.String(), diag.String())
	}
	for _, args := range [][]string{{"evidence", "prune", "--merged"}, {"score", "7"}} {
		out.Reset()
		if status := s.Run(t.Context(), args, &out, &diag); status != 1 || out.String() != "stop reason=result-readonly\n" {
			t.Errorf("dispatched role granted %s: %d %q", args, status, out.String())
		}
	}
}

func TestReportDistinguishesAbsentEmptyAndUntrustedLog(t *testing.T) {
	s := localReportFixture(t, `{}`)
	var out, diag bytes.Buffer
	cost := func() int {
		out.Reset()
		diag.Reset()
		return s.Run(t.Context(), []string{"cost", "--json"}, &out, &diag)
	}
	if code := cost(); code != 0 || out.Len() != 0 {
		t.Fatalf("missing log became a measured zero: %d %q", code, out.String())
	}
	engineFile(t, s.Dir, ".git/talos/events.jsonl", "\n")
	if code := cost(); code != 0 || !json.Valid(out.Bytes()) {
		t.Fatalf("empty log treated as missing: %d %q", code, out.String())
	}
	if err := os.Chmod(filepath.Join(s.Dir, ".git/talos/events.jsonl"), 0666); err != nil {
		t.Fatal(err)
	}
	if code := cost(); code == 0 || out.Len() != 0 || !strings.Contains(diag.String(), "unsafe events log") {
		t.Fatalf("unsafe log treated as missing: %d %q %q", code, out.String(), diag.String())
	}
}

func TestReportHistoryRejectsIncompleteProviderAnswers(t *testing.T) {
	rows, err := reportRegresses([]byte(`[{"regresses":9007199254740993,"date":"2026-01-05"}]`))
	if err != nil || len(rows) != 1 || rows[0].Regresses != "9007199254740993" {
		t.Fatalf("lost a provider ID: %+v %v", rows, err)
	}
	for _, reply := range []string{`null`, `[null]`, `[{"subject":"x","date":"2026-02-30","regresses":1}]`, `[{"PRIVATE":true}]`} {
		if _, err := reportCommits([]byte(reply)); err == nil || strings.Contains(err.Error(), "PRIVATE") {
			t.Errorf("malformed commits were counted or exposed: %s", reply)
		}
		if _, err := reportRegresses([]byte(reply)); err == nil || strings.Contains(err.Error(), "PRIVATE") {
			t.Errorf("malformed regressions were counted or exposed: %s", reply)
		}
	}
}

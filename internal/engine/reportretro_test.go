package engine

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/analytics"
	"github.com/benmarte/talos/internal/config"
)

const retroMergeFixture = `{"event":"merged","role":"orchestrator","repo":"acme/widget","issue":7,"pr":9,"ts":"2026-12-01T12:00:00Z"}`

func TestRetroIsolatedModelAndTrustedFiling(t *testing.T) {
	dir, bin := t.TempDir(), t.TempDir()
	engineFile(t, dir, ".git/talos/events.jsonl", retroMergeFixture)
	engineFile(t, dir, "talos.pipeline.json", `{"retro":{"propose":true},"agents":{"runner":"claude","model":"fixture"},"vcs":{"repo":"acme/widget"}}`)
	// A private PATH contains only this fixture. It checks the pinned role,
	// enforced tool restrictions and isolated working directory before replying.
	engineFile(t, bin, "claude", `#!/bin/sh
[ "$TALOS_ROLE" = retro ] && [ "$TALOS_RESULT_READONLY" = 1 ] || exit 4
[ "$PWD" != "$HOME" ] && [ -z "$GITHUB_TOKEN$TALOS_ROLE_PROFILE$TALOS_DISPATCH_ID" ] || exit 5
while [ "$#" -gt 0 ]; do
  case "$1" in
    --tools) shift; [ "$#" -gt 0 ] && [ -z "$1" ] || exit 6; restricted=1 ;;
    --dangerously-skip-permissions) exit 7 ;;
  esac
  shift
done
while IFS= read -r line; do
  case "$line" in
    *"Retro proposer"*) role=1 ;;
    BEGIN_DATA_*) data=1 ;;
    *'"merged":'*'"fix_rounds_per_merged_pr":'*) report=1 ;;
    *"checkout override"*) exit 8 ;;
  esac
done
[ "$restricted$role$data$report" = 1111 ] || exit 9
printf '%s\n' '{"result":"PROPOSALS: [{\"cause\":\"test-gap\",\"issues\":[7],\"figure\":\"merged\",\"change\":\"Pin the fixture\"}]"}'
`)
	if err := os.Chmod(filepath.Join(bin, "claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	engineFile(t, dir, ".claude/agents/retro.md", "checkout override")
	environ := []string{"PATH=" + bin, "HOME=" + dir, "TALOS_HOME=" + t.TempDir(), "GITHUB_TOKEN=unrelated-credential", "TALOS_ROLE_PROFILE=untrusted"}
	cfg, err := config.Load(t.Context(), dir, environ)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Dir: dir, Env: environ, Config: cfg}
	var calls int
	nextGate(t, e, nextClient(func(verb string, args []string, _ []byte) ([]byte, error) {
		calls++
		if verb != "create-issue" || len(args) != 2 || args[0] != "retro proposal: test-gap on merged" {
			t.Fatalf("unexpected provider arguments: %q %q", verb, args)
		}
		body, err := os.ReadFile(args[1])
		if err != nil || !strings.Contains(string(body), "**Issues cited:** #7") || !strings.Contains(string(body), "Pin the fixture") {
			t.Fatalf("untrusted issue body: %q %v", body, err)
		}
		return []byte("https://example.invalid/acme/widget/issues/58\n"), nil
	}))
	log, err := readReportLog(filepath.Join(dir, ".git/talos/events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	env := analytics.Env{Repo: "acme/widget", Log: log}
	e.bindRetro(t.Context(), &env)
	var out, diag strings.Builder
	run := func(args ...string) int {
		out.Reset()
		diag.Reset()
		return analytics.Run(env, "retro", args, &out, &diag)
	}
	if code := run("--propose", "--dry-run"); code != 0 || calls != 0 || !strings.Contains(out.String(), "would_file=1") {
		t.Fatalf("preview: %d %q %q", code, out.String(), diag.String())
	}
	for _, name := range []string{retroLedger, retroLock} {
		if _, err := os.Stat(filepath.Join(dir, ".git/talos", name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("dry-run created %s", name)
		}
	}
	if code := run("--propose"); code != 0 || calls != 1 || !strings.Contains(out.String(), "filed #58") {
		t.Fatalf("filing: %d %q %q", code, out.String(), diag.String())
	}
	if code := run("--propose"); code != 0 || calls != 1 || !strings.Contains(diag.String(), "already-filed") {
		t.Fatalf("stale snapshot duplicated a filing: %d %q %q", code, out.String(), diag.String())
	}
	ledger, err := e.reportLedger()
	if err != nil || len(ledger.Events) != 1 || ledger.Events[0]["issue"] != json.Number("58") || ledger.Events[0]["value"] != json.Number("1") {
		t.Fatalf("wrong receipt: %+v %v", ledger, err)
	}
}

func TestRetroIntervalAndPolicy(t *testing.T) {
	for _, tc := range []struct {
		policy string
		role   string
		due    bool
	}{
		{`{}`, "", false},
		{`{"every_merges":2}`, "", false},
		{`{"every_merges":1,"propose":true}`, "qa", false},
		{`{"every_merges":1,"propose":false}`, "", true},
	} {
		s := localReportFixture(t, `{"vcs":{"repo":"acme/widget"},"retro":`+tc.policy+`}`, "TALOS_ROLE="+tc.role)
		cfg, _ := s.LoadConfig()
		e := &Engine{Dir: s.Dir, Env: s.Env, Config: cfg}
		engineFile(t, s.Dir, ".git/talos/events.jsonl", retroMergeFixture+"\n"+retroMergeFixture)
		engineFile(t, s.Dir, ".git/talos/"+retroLedger, `{"issue":80,"cause":"test-gap","figure":"merged"}`)
		var out, diag strings.Builder
		for range 2 {
			code := e.retroEveryMerges(t.Context(), &out, &diag)
			if tc.role == "" && code != 0 {
				t.Fatalf("cadence %s: %d %q", tc.policy, code, diag.String())
			}
		}
		last, err := os.ReadFile(filepath.Join(s.Dir, ".git/talos", retroLast))
		if !tc.due {
			if !errors.Is(err, os.ErrNotExist) || out.Len() != 0 || diag.Len() != 0 {
				t.Fatalf("inactive interval ran: %s %q %q", last, out.String(), diag.String())
			}
		} else if err != nil || !strings.Contains(string(last), `"merged":1`) || out.String() != "retro-compare: #80 merged: pending (not landed)\n" || diag.Len() != 0 {
			t.Fatalf("expected one comparison and no model: %s %q %q", last, out.String(), diag.String())
		}
		env := analytics.Env{ProposeEnabled: true}
		e.bindRetro(t.Context(), &env)
		if code := analytics.Run(env, "retro", []string{"--propose"}, io.Discard, io.Discard); code == 0 {
			t.Fatal("snapshot flag bypassed policy or read-only role")
		}
	}
}

func TestRetroLedgerRefusesConcurrentOrRedirectedWrites(t *testing.T) {
	s := localReportFixture(t, `{}`)
	cfg, _ := s.LoadConfig()
	e := &Engine{Dir: s.Dir, Env: s.Env, Config: cfg}
	engineFile(t, s.Dir, ".git/talos/"+retroLedger, `{"issue":1,"cause":"test-gap","figure":"merged"}`)
	first := retroSession{e: e, ctx: t.Context()}
	defer first.close()
	if _, err := first.readLedger(); err != nil {
		t.Fatal(err)
	}
	other := retroSession{e: e, ctx: t.Context()}
	defer other.close()
	if _, err := other.readLedger(); err == nil {
		t.Fatal("two lanes could file against the same snapshot")
	}
	path := filepath.Join(s.Dir, ".git/talos", retroLedger)
	if err := os.Link(path, path+".hardlink"); err != nil {
		t.Fatal(err)
	}
	if err := first.appendLine(`{"issue":2}`); err == nil {
		t.Fatal("accepted a hard-linked ledger")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".hardlink", path); err != nil {
		t.Fatal(err)
	}
	if err := first.appendLine(`{"issue":3}`); err == nil {
		t.Fatal("accepted a substituted ledger")
	}
}

func TestRetroIssueNumbers(t *testing.T) {
	for text, want := range map[string]int64{
		`{"number":31,"id":55}`: 31, `{"id":9007199254740993}`: 9007199254740993,
		"https://host/issues/4\nhttps://host/edit/7": 7, "38\n": 38,
		`{"id":true}`: 0, `{"id":"4"}`: 0, "no id 44": 0, `{"id":2.5}`: 0,
		`["https://example.invalid/issues/7"]`: 0,
	} {
		got := retroIssue([]byte(text))
		if got == nil && want != 0 || got != nil && *got != want {
			t.Errorf("wrong issue for %q, want %d", text, want)
		}
	}
}

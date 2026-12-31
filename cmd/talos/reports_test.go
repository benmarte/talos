package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReportSnapshotsIgnoreAmbientPolicyAndPreserveExactUsage(t *testing.T) {
	configDir(t)
	t.Setenv("PATH", "")
	t.Setenv("TALOS_PROFILE", "nonexistent")
	wtWrite(t, "talos.pipeline.json", `{"broken":`)
	wtWrite(t, "now.jsonl", `{"event":"stage_start","run_id":"run-a","dispatch_id":"2-1","role":"orchestrator","stage":"qa","issue":8,"pr":9}
{"event":"stage_complete","run_id":"run-a","dispatch_id":"2-1","role":"qa","issue":8,"pr":9,"tokens":9007199254740993,"verdict":"PASS","details":"PRIVATE"}
{"event":"qa","run_id":"run-a","dispatch_id":"2-1","role":"qa","issue":8,"pr":9,"verdict":"PASS"}
{"event":"run_end","role":"orchestrator","run_id":"run-a","verdict":"merged","line":"PRIVATE"}
not-an-object`)
	wtWrite(t, "before.jsonl", "[]\nfalse\n")
	wtWrite(t, "commits.json", `[{"subject":"PRIVATE","date":"2026-01-10"}]`)
	wtWrite(t, "regresses.json", `[]`)
	out := invoke(t, 0, "events", "replay", "--file", "now.jsonl", "--run-id", "run-a", "--json")
	if !json.Valid([]byte(out)) || strings.Contains(out, "PRIVATE") || !strings.Contains(out, "9007199254740993") {
		t.Fatalf("unsafe or rounded replay: %s", out)
	}
	out = invoke(t, 0, "effectiveness", "--file", "now.jsonl", "--baseline", "before.jsonl", "--commits", "commits.json", "--regresses", "regresses.json", "--json")
	var report struct {
		Baseline struct {
			Skipped int `json:"skipped_lines"`
		} `json:"baseline_coverage"`
		Current struct {
			Skipped int `json:"skipped_lines"`
		} `json:"coverage"`
	}
	if json.Unmarshal([]byte(out), &report) != nil || report.Current.Skipped != 1 || report.Baseline.Skipped != 2 || strings.Contains(out, "PRIVATE") {
		t.Fatalf("snapshot comparisons mixed inputs: %s", out)
	}
	invoke(t, 1, "effectiveness", "--file", "now.jsonl", "--baseline", "missing")
	if err := os.Symlink("commits.json", "redirect"); err != nil {
		t.Fatal(err)
	}
	invoke(t, 1, "effectiveness", "--file", "now.jsonl", "--commits", "redirect")
}

// The spend report has a header only when comments.header is set: the default
// is for stage comments. Expected values are those of pipeline-events.sh.
func TestSpendReportHeaderIsOnlyTheConfiguredOne(t *testing.T) {
	const events = `{"ts":"2020-01-01T01:02:00Z","event":"developer","issue":7,"pr":19,"role":"developer","verdict":"PR_OPENED","tokens":12500}`
	for _, tc := range []struct{ config, want string }{
		{`{}`, ""},
		{`{"comments":{}}`, ""},
		{`{"comments":{"header":null}}`, ""},
		{`{"comments":{"header":""}}`, ""},
		{`{"comments":{"header":"\n\n"}}`, ""},
		{`{"comments":{"header":"**Agent:** {role} (talos)"}}`, "**Agent:** orchestrator (talos)\n\n"},
		{`{"comments":{"header":"By {role}, for {role}\n\n"}}`, "By orchestrator, for orchestrator\n\n"},
		{`{"comments":{"header":false}}`, "false\n\n"},
		{`{"comments":{"header":"synthetic-private-value"}}`, "<redacted>\n\n"},
	} {
		dir := eventCheckout(t, tc.config)
		t.Setenv("GH_TOKEN", "synthetic-private-value")
		promptFile(t, dir, ".git/talos/events.jsonl", events+"\n")
		out := invoke(t, 0, "events", "cost", "--issue", "7", "--pr", "19", "--markdown")
		if !strings.HasPrefix(out, tc.want+"### Token spend — #7\n\n|") {
			t.Errorf("%s: %q", tc.config, out)
		}
		// The one-line and JSON forms never had one.
		if out = invoke(t, 0, "events", "cost", "--issue", "7", "--pr", "19", "--line"); strings.Contains(out, "orchestrator") {
			t.Errorf("%s: line %q", tc.config, out)
		}
	}
}

func TestInvalidReportActionsPrecedeCheckoutDiscovery(t *testing.T) {
	configDir(t)
	t.Setenv("PATH", "")
	wtWrite(t, "talos.pipeline.json", `{"broken":`)
	wtWrite(t, "suite", `{"stage":"developer","configurations":[{"name":"one"}],"tasks":[]}`)
	for _, args := range [][]string{
		{"summary", "7", "bad"}, {"evidence", "prune", "--dry-run"},
		{"evidence", "prune", "--merged", "--older-than", "0"},
		{"events", "retro", "--propose"}, {"score", "7", "--unknown", "x"},
		{"bench", "--suite", "suite", "--measurements", "attempt.jsonl"},
	} {
		var out, diag bytes.Buffer
		if status := run(t.Context(), args, &out, &diag); status != 2 || strings.Contains(diag.String(), "config:") {
			t.Errorf("%q: exit %d stdout=%s stderr=%s", args, status, out.String(), diag.String())
		}
	}
	if _, err := os.Lstat("attempt.jsonl"); !os.IsNotExist(err) {
		t.Fatalf("invalid bench created a measurement: %v", err)
	}
}

// Only synthetic responses, and no transport for any mutating verb.
type reportReadHost struct {
	requests []string
}

func (h *reportReadHost) RoundTrip(r *http.Request) (*http.Response, error) {
	h.requests = append(h.requests, r.Method+" "+r.URL.Path)
	if r.Method != http.MethodGet || r.URL.Host != "api.github.com" {
		return nil, fmt.Errorf("unexpected provider operation")
	}
	var body string
	switch r.URL.Path {
	case "/repos/example/widget/git/ref/heads/talos-evidence":
		body = `{"object":{"sha":"head"}}`
	case "/repos/example/widget/git/trees/head":
		body = `{"sha":"tree","tree":[{"path":"pr-8/test.txt","type":"blob"}]}`
	case "/repos/example/widget/pulls/8":
		body = `{"state":"closed","merged_at":"2026-01-06T00:00:00Z"}`
	case "/repos/example/widget/commits", "/repos/example/widget/issues":
		if r.URL.Query().Get("since") != "2026-01-05T00:00:00Z" {
			return nil, fmt.Errorf("unbounded provider read")
		}
		body = `[{"number":42,"body":"**Regresses:** #8","created_at":"2026-01-06T00:00:00Z"}]`
		if strings.HasSuffix(r.URL.Path, "/commits") {
			body = `[{"sha":"head","commit":{"message":"Revert \"feat: change (#8)\" (#40)","committer":{"date":"2026-01-06T00:00:00Z"}}}]`
		}
	default:
		return nil, fmt.Errorf("unexpected report endpoint")
	}
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func TestReportsAuthorizeOnlyTheRequestedProviderReads(t *testing.T) {
	worktreeFixture(t)
	host := &reportReadHost{}
	http.DefaultTransport = host // restored by worktreeFixture
	if err := os.MkdirAll(".git/talos", 0700); err != nil {
		t.Fatal(err)
	}
	wtWrite(t, ".git/talos/events.jsonl", `{"event":"run_end","ts":"2026-01-05T00:00:00Z","reason":"idle","role":"orchestrator"}`)
	invoke(t, 0, "scoreboard", "--json")
	wtWrite(t, ".git/talos/events.jsonl", `{"event":"merged","ts":"2026-01-05T00:00:00Z","issue":7,"pr":8,"repo":"example/widget","role":"orchestrator"}`)
	invoke(t, 0, "cost", "--json")
	invoke(t, 0, "events", "retro", "--json")
	if len(host.requests) != 0 {
		t.Fatalf("unexpected remote inspection: %v", host.requests)
	}
	out := invoke(t, 0, "events", "scoreboard", "--json")
	var board struct {
		Rows []struct {
			Reverts int
			Fixes   int `json:"fix_forwards"`
		}
	}
	if json.Unmarshal([]byte(out), &board) != nil || len(board.Rows) != 1 || board.Rows[0].Reverts != 1 || board.Rows[0].Fixes != 1 {
		t.Fatalf("provider history was not attributed to the merge: %s", out)
	}
	out = invoke(t, 0, "evidence", "prune", "--merged", "--dry-run")
	if out != "would-prune pr=8 reason=merged\n" {
		t.Fatalf("dry run did not enumerate candidates: %q", out)
	}
	for _, request := range host.requests {
		if !strings.HasPrefix(request, "GET ") {
			t.Fatalf("read-only report attempted a provider write: %s", request)
		}
	}
}

func TestExplicitSummaryPreservesLeasedAndUnmanagedCheckouts(t *testing.T) {
	worktreeFixture(t)
	path := strings.TrimSpace(invoke(t, 0, "worktree", "create", "7", wtBranch))
	other := filepath.Join(t.TempDir(), "other")
	wtGit(t, "worktree", "add", "-q", "--detach", other, "main")
	t.Setenv("TALOS_NOW", "100")
	wtWrite(t, ".git/talos-lease.ledger", "issue=7 held=99 expires=160 pid=2147483648\n")
	if out := invoke(t, 0, "summary"); !strings.Contains(out, "worktree_sweep=talos:worktree-sweep removed=0") {
		t.Fatalf("summary did not preserve protected work: %s", out)
	}
	if err := os.Remove(".git/talos-lease.ledger"); err != nil {
		t.Fatal(err)
	}
	invoke(t, 0, "cost", "--summary", "--issue", "7")
	invoke(t, 0, "summary", "7")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("cost or summary removed this run's work: %v", err)
	}
	if out := invoke(t, 0, "summary"); !strings.Contains(out, "worktree_sweep=talos:worktree-sweep removed=1") {
		t.Fatalf("summary missed an idle managed checkout: %s", out)
	}
	if _, err := os.Stat(filepath.Join(other, "guide.md")); err != nil {
		t.Fatalf("summary removed unrelated work: %v", err)
	}
}

package events

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These tests carry over the user-visible behaviour of retired shell tests
// (tests/retired-audit.tsv names each one), with the same inputs and expected
// outcomes.

// retiredISubagent writes agent-<id>.jsonl (and its meta file unless kind is
// "-") the way the shell fixture did: message m1 streams twice under one id,
// m2 once, for input 30, output 80, cache write 100, cache read 1500, tokens
// 210, two tool uses and 125 s.
func retiredISubagent(t *testing.T, session, id, kind, desc, brief, cwd string, noCacheRead bool) string {
	t.Helper()
	usage := func(in, out, write, read int) map[string]any {
		u := map[string]any{"input_tokens": in, "output_tokens": out, "cache_creation_input_tokens": write}
		if !noCacheRead {
			u["cache_read_input_tokens"] = read
		}
		return u
	}
	tool := func(n string) []any {
		return []any{map[string]any{"type": "tool_use", "id": "t" + n, "name": "Bash", "input": map[string]any{}}}
	}
	line := func(role string, content any, ts string, msg map[string]any) string {
		m := map[string]any{"role": role, "content": content}
		for k, v := range msg {
			m[k] = v
		}
		data, err := json.Marshal(map[string]any{"type": role, "timestamp": ts, "cwd": cwd, "message": m})
		if err != nil {
			t.Fatal(err)
		}
		return string(data) + "\n"
	}
	model := "claude-sonnet-5-5"
	data := line("user", brief, "2026-11-10T10:00:00Z", nil) +
		line("assistant", tool("1"), "2026-11-10T10:00:10Z", map[string]any{"usage": usage(10, 5, 100, 1000), "id": "m1", "model": model}) +
		line("assistant", tool("1"), "2026-11-10T10:00:11Z", map[string]any{"usage": usage(10, 50, 100, 1000), "id": "m1", "model": model}) +
		line("user", []any{map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "ok"}}, "2026-11-10T10:00:30Z", nil) +
		line("assistant", tool("2"), "2026-11-10T10:02:05Z", map[string]any{"usage": usage(20, 30, 0, 500), "id": "m2", "model": model})
	path := usageFixture(t, session, "subagents/agent-"+id+".jsonl", data)
	if kind != "-" {
		meta, err := json.Marshal(map[string]string{"agentType": kind, "description": desc})
		if err != nil {
			t.Fatal(err)
		}
		usageFixture(t, session, "subagents/agent-"+id+".meta.json", string(meta))
	}
	return path
}

// test-import-usage-911.sh AC1-AC5: import over five subagents across two
// registered repositories, dry run, idempotence, cwd attribution through a
// linked worktree, and the not-subagent, --since and --repo rules.
func TestRetiredIImportUsageAttribution(t *testing.T) {
	fx, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(fx, "home")
	repo := func(name string) string {
		root := filepath.Join(fx, name)
		if err := os.MkdirAll(filepath.Join(root, ".git", "talos"), 0700); err != nil {
			t.Fatal(err)
		}
		return root
	}
	a, b, c, d := repo("repoA"), repo("repoB"), repo("repoC"), repo("repoD")
	// The linked worktree as git worktree add records it: a .git file in the
	// worktree and its gitdir back-pointer in the main repository.
	wt := filepath.Join(fx, "repoA-wt")
	usageFixture(t, wt, ".git", "gitdir: "+filepath.Join(a, ".git", "worktrees", "repoA-wt")+"\n")
	usageFixture(t, a, ".git/worktrees/repoA-wt/gitdir", filepath.Join(wt, ".git")+"\n")
	usageFixture(t, a, ".git/worktrees/repoA-wt/commondir", "../..\n")
	logOf := func(root string) string { return filepath.Join(root, ".git", "talos", "events.jsonl") }
	resolve := func(root, file string) string { return logOf(root) }
	registry, err := json.Marshal(map[string]any{
		"owner/repoA": map[string]string{"root": a}, "owner/repoB": map[string]string{"root": b}, "owner/repoD": map[string]string{"root": d},
	})
	if err != nil {
		t.Fatal(err)
	}
	usageFixture(t, home, "maps/index.json", string(registry))
	usageFixture(t, a, ".git/talos/events.jsonl", `{"event":"pr_opened","role":"developer","issue":13,"pr":40,"repo":"owner/repoA","ts":"2026-11-10T09:00:00Z"}`+"\n")
	elsewhere := filepath.Join(fx, "elsewhere")

	s1 := filepath.Join(fx, "s1")
	retiredISubagent(t, s1, "a1", "talos:developer", "implement", "You are the Developer. Implement the spec in owner/repoA for (#12) now.", elsewhere, false)
	retiredISubagent(t, s1, "b1", "general-purpose", "#40 fix round 1", "Fix the review findings in owner/repoA.", elsewhere, false)
	retiredISubagent(t, s1, "c1", "talos:qa", "verify", "Verify the PR for owner/repoB, issue #5, and report.", elsewhere, false)
	retiredISubagent(t, s1, "d1", "general-purpose", "misc", "Do something that names no repository.", elsewhere, false)
	retiredISubagent(t, s1, "e1", "talos:docs", "docs", "Update the docs for owner/repoA.", elsewhere, false)

	sum := func(paths ...string) string {
		var all []byte
		for _, p := range paths {
			data, _ := os.ReadFile(p)
			all = append(append(all, data...), 0)
		}
		return string(all)
	}
	usageRows := func(log string) []Event {
		t.Helper()
		rows, _, err := Read(log)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		var out []Event
		for _, row := range rows {
			if row["event"] == "usage" {
				out = append(out, row)
			}
		}
		return out
	}
	imp := func(opt UsageSources) string {
		t.Helper()
		line, err := opt.Import(t.Context(), home, resolve)
		if err != nil {
			t.Fatalf("import %+v: %v", opt, err)
		}
		return line
	}
	const first = "imported=3 skipped=2 (no-repo=1 no-issue=1 seen=0 not-subagent=0) tokens=630"

	// AC4 first, while the logs are untouched: the dry run counts as a run does.
	before := sum(logOf(a), logOf(b))
	if got := imp(UsageSources{Sessions: []string{s1}, DryRun: true}); got != first {
		t.Errorf("AC4: dry run printed %q, want %q", got, first)
	}
	if sum(logOf(a), logOf(b)) != before {
		t.Error("AC4: the dry run changed a log")
	}

	// AC1: the import.
	if got := imp(UsageSources{Sessions: []string{s1}}); got != first {
		t.Errorf("AC1: printed %q, want %q", got, first)
	}
	rowsA, rowsB := usageRows(logOf(a)), usageRows(logOf(b))
	if len(rowsA) != 2 || len(rowsB) != 1 {
		t.Fatalf("AC1: %d usage events in A and %d in B, want 2 and 1: %v %v", len(rowsA), len(rowsB), rowsA, rowsB)
	}
	byID := map[string]Event{}
	for _, row := range append(rowsA, rowsB...) {
		id, _ := row.Text("agent_id")
		byID[id] = row
	}
	check := func(id string, issue int64, role string, pr any) {
		t.Helper()
		row := byID[id]
		n, _ := row.Int("issue")
		if row == nil || n != issue || row.Role() != role || fmt.Sprint(row["pr"]) != fmt.Sprint(pr) {
			t.Errorf("AC1 %s: %v, want issue %d, role %s, pr %v", id, row, issue, role, pr)
		}
	}
	check("a1", 12, "developer", nil)
	check("b1", 13, "other", json.Number("40"))
	check("c1", 5, "qa", nil)
	if _, inB := byID["c1"]; !inB || rowsB[0]["agent_id"] != "c1" {
		t.Error("AC1: c1 is not in B's log")
	}
	a1 := byID["a1"]
	for key, want := range map[string]int64{"tokens": 210, "input_tokens": 30, "output_tokens": 80, "cache_write_tokens": 100, "cache_read_tokens": 1500, "tool_uses": 2, "duration_s": 125} {
		if got, ok := a1.Int(key); !ok || got != want {
			t.Errorf("AC1 a1 %s: %v, want %d", key, a1[key], want)
		}
	}
	for key, want := range map[string]string{"model": "claude-sonnet-5-5", "runner": "claude", "source": "transcript", "repo": "owner/repoA", "ts": "2026-11-10T10:02:05Z"} {
		if a1[key] != want {
			t.Errorf("AC1 a1 %s: %v, want %q", key, a1[key], want)
		}
	}

	// AC3: a second run appends nothing and counts the three as seen.
	before = sum(logOf(a), logOf(b))
	if got, want := imp(UsageSources{Sessions: []string{s1}}), "imported=0 skipped=5 (no-repo=1 no-issue=1 seen=3 not-subagent=0) tokens=0"; got != want {
		t.Errorf("AC3: printed %q, want %q", got, want)
	}
	if sum(logOf(a), logOf(b)) != before {
		t.Error("AC3: the second run appended")
	}

	// AC2: a cwd inside A's linked worktree attributes to A; a brief naming
	// both repositories is no-repo even though it names an issue.
	s2 := filepath.Join(fx, "s2")
	retiredISubagent(t, s2, "f1", "general-purpose", "misc", "Tidy up; closes #12.", filepath.Join(wt, "sub", "dir"), false)
	retiredISubagent(t, s2, "g1", "general-purpose", "misc", "Compare owner/repoA with owner/repoB, closes #12.", elsewhere, false)
	if got, want := imp(UsageSources{Sessions: []string{s2}}), "imported=1 skipped=1 (no-repo=1 no-issue=0 seen=0 not-subagent=0) tokens=210"; got != want {
		t.Errorf("AC2: printed %q, want %q", got, want)
	}
	found := false
	for _, row := range usageRows(logOf(a)) {
		found = found || row["agent_id"] == "f1" && row.Role() == "other"
	}
	if !found {
		t.Error("AC2: the subagent working in A's linked worktree is not in A's log")
	}
	for _, log := range []string{logOf(a), logOf(b)} {
		if data, _ := os.ReadFile(log); bytes.Contains(data, []byte(`"g1"`)) {
			t.Errorf("AC2: the brief naming both repositories landed in %s", log)
		}
	}

	// AC5: a file not named agent-*.jsonl is not a subagent and writes nothing.
	s5 := filepath.Join(fx, "s5")
	h1 := retiredISubagent(t, s5, "h1", "talos:pm", "pm", "You are the PM for owner/repoA, closes #12.", elsewhere, false)
	data, err := os.ReadFile(h1)
	if err != nil {
		t.Fatal(err)
	}
	notes := usageFixture(t, s5, "subagents/notes.jsonl", string(data))
	before = sum(logOf(a), logOf(b))
	if got, want := imp(UsageSources{Transcripts: []string{notes}}), "imported=0 skipped=1 (no-repo=0 no-issue=0 seen=0 not-subagent=1) tokens=0"; got != want {
		t.Errorf("AC5: notes.jsonl printed %q, want %q", got, want)
	}
	if sum(logOf(a), logOf(b)) != before {
		t.Error("AC5: not-subagent wrote")
	}
	// --since skips a transcript whose last message is older, keeps a newer one.
	if got := imp(UsageSources{Transcripts: []string{h1}, Since: "2099-01-01"}); !strings.HasPrefix(got, "imported=0 ") {
		t.Errorf("AC5: --since 2099 printed %q", got)
	}
	if data, _ := os.ReadFile(logOf(a)); bytes.Contains(data, []byte(`"h1"`)) {
		t.Error("AC5: --since 2099 wrote h1")
	}
	if got := imp(UsageSources{Transcripts: []string{h1}, Since: "2026-01-01"}); !strings.HasPrefix(got, "imported=1 ") {
		t.Errorf("AC5: --since 2026 printed %q", got)
	}
	// A repository neither registered nor given with --repo is no-repo;
	// --repo adds it, rooted at the current checkout.
	k1 := retiredISubagent(t, filepath.Join(fx, "s5c"), "k1", "talos:qa", "qa", "Verify owner/repoC, issue #9.", elsewhere, false)
	if got := imp(UsageSources{Transcripts: []string{k1}}); !strings.Contains(got, "no-repo=1") {
		t.Errorf("AC5: unregistered repository printed %q", got)
	}
	t.Chdir(c)
	if got := imp(UsageSources{Transcripts: []string{k1}, Repos: []string{"owner/repoC"}}); !strings.HasPrefix(got, "imported=1 ") {
		t.Errorf("AC5: --repo printed %q", got)
	}
	rowsC := usageRows(logOf(c))
	if len(rowsC) != 1 {
		t.Fatalf("AC5: %d events in C's log, want the one --repo event", len(rowsC))
	}
	if n, _ := rowsC[0].Int("issue"); rowsC[0]["agent_id"] != "k1" || n != 9 {
		t.Errorf("AC5: the --repo event is not k1 for #9: %v", rowsC[0])
	}
}

// test-import-usage-911.sh AC8: a SubagentStop payload without
// agent_transcript_path, whose agent_id names no file, falls back to the
// newest subagent transcript of the session by modification time. new1 sorts
// before old1, so a lexical pick would choose the wrong one.
func TestRetiredIUsageHookFallsBackToTheNewestTranscript(t *testing.T) {
	fx := t.TempDir()
	session := filepath.Join(fx, "s8")
	old := retiredISubagent(t, session, "old1", "talos:qa", "qa", "You are the QA agent for owner/repoA, closes #12.", fx, false)
	newer := retiredISubagent(t, session, "new1", "talos:qa", "qa", "You are the QA agent for owner/repoA, closes #12.", fx, false)
	for path, stamp := range map[string]string{old: "2026-11-01T00:00:00Z", newer: "2026-11-02T00:00:00Z"} {
		at := usageTime(stamp)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	usageFixture(t, fx, "s8.jsonl", "")
	payload, err := json.Marshal(map[string]string{"agent_type": "talos:qa", "agent_id": "zzz", "transcript_path": session + ".jsonl"})
	if err != nil {
		t.Fatal(err)
	}
	if got := HookTranscript(t.Context(), bytes.NewReader(payload)); got != newer {
		t.Errorf("fallback picked %q, want the newest transcript %q", got, newer)
	}
}

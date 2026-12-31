package analytics

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// test-retro-report.sh AC1: a QA FAIL whose summary only mentions ci-pending in
// a defect's name is still a block; a figure names at most five issues; with no
// developer event the fix rounds per merged PR are unrecorded, never 0.
func TestRetiredJ_RetroCountsDefectsCapsIssuesAndLeavesFixRoundsUnrecorded(t *testing.T) {
	log := append(retroLog(), ev(newer, "qa", "qa", 3, 12, Event{"verdict": "FAIL", "summary": "FAIL: ci-pending-logic is broken"}))
	_, out, _ := run(Env{Log: Log{Events: log}, Repo: "Acme/Widget"}, "retro", "--json")
	for path, want := range map[string]string{"gates qa reviews value": "2", "gates qa blocks value": "1", "gates qa first_pass_rate value": "0.5"} {
		if got := at(t, out, strings.Fields(path)...); got != want {
			t.Errorf("%s = %s, want %s", path, got, want)
		}
	}

	var merges []Event
	for n := 1; n <= 7; n++ {
		merges = append(merges, ev(newer, "merged", "orchestrator", n, n+20, nil))
	}
	_, out, _ = run(Env{Log: Log{Events: merges}, Repo: "Acme/Widget"}, "retro", "--json")
	if got := at(t, out, "merged", "issues"); got != "[1,2,3,4,5]" {
		t.Errorf("merged issues = %s, want the first five", got)
	}
	if got := at(t, out, "fix_rounds_per_merged_pr"); got != `{"issues":[],"value":null}` {
		t.Errorf("fix rounds with no developer event = %s, want unrecorded", got)
	}
}

// test-spend-format.sh (c): cost --issue and --pr take digits only. Anything
// else, in every output mode, exits 2 with the usage on stderr and nothing on
// stdout; plain digits and no options at all still answer.
func TestRetiredJ_CostIssueAndPRAreDigitsOnly(t *testing.T) {
	env := Env{Log: Log{Events: []Event{{"event": "developer", "role": "developer", "issue": 5, "tokens": 1500}}}}
	bad := [][]string{{"--issue", "5;x"}, {"--issue", "-5"}, {"--issue", "5.0"}, {"--issue", "abc"}, {"--issue", "5", "--pr", "9x"},
		{"--issue", "5", "--pr", "$(id)"}, {"--issue", "5 6"}, {"--issue", "5\n6"}, {"--issue", ""}, {"--issue", "5", "--pr", ""}, {"--issue"}}
	for _, args := range bad {
		for _, mode := range [][]string{nil, {"--json"}, {"--line"}} {
			full := append(append([]string{}, args...), mode...)
			code, out, errs := run(env, "cost", full...)
			if code != 2 || out != "" || !strings.Contains(errs, "Usage: talos events") {
				t.Errorf("cost %q: exit %d, stdout %q, stderr %q; want exit 2, no stdout, the usage", full, code, out, errs)
			}
		}
	}
	for _, args := range [][]string{{"--issue", "5", "--json"}, {"--json"}} {
		if code, out, _ := run(env, "cost", args...); code != 0 || !strings.Contains(out, `"tokens": 1500`) {
			t.Errorf("cost %q: exit %d, stdout %q; want exit 0 with the 1500 tokens", args, code, out)
		}
	}
}

// test-stage-usage-rows.sh AC3/AC4 (#532): with no dispatch ids, the driver's
// stage_complete and done's usage-less verdict event that follows it are one
// recorded run, the same row as the LLM loop's single event; a developer's
// PR-less stage_complete folds into the verdict that names the PR it opened.
func TestRetiredJ_StageCompleteAndVerdictAreOneRun(t *testing.T) {
	row := func(log []Event, role string) string {
		t.Helper()
		for _, r := range Cost(Log{Events: log}, CostFilter{Issue: "42"}).Rows {
			if r.Role == role {
				return fmt.Sprintf("%d %s %s %d", r.Events, r.Tokens, r.DurationS, r.Unrecorded)
			}
		}
		return "no " + role + " row"
	}
	pair := []Event{
		{"event": "stage_complete", "role": "qa", "issue": 42, "pr": 9, "verdict": "PASS", "tokens": 1000, "tool_uses": nil, "duration_s": 30, "ts": "2026-10-11T10:00:00Z"},
		{"event": "qa", "role": "qa", "issue": 42, "pr": 9, "verdict": "PASS", "tokens": nil, "tool_uses": nil, "duration_s": nil, "ts": "2026-10-11T10:00:05Z"},
	}
	single := []Event{
		{"event": "qa", "role": "qa", "issue": 42, "pr": 9, "verdict": "PASS", "tokens": 1000, "tool_uses": nil, "duration_s": 30, "ts": "2026-10-11T10:00:05Z"},
	}
	developer := []Event{
		{"event": "stage_complete", "role": "developer", "issue": 42, "pr": nil, "verdict": "PASS", "tokens": 1000, "tool_uses": nil, "duration_s": 30, "ts": "2026-10-11T09:00:00Z"},
		{"event": "developer", "role": "developer", "issue": 42, "pr": 9, "verdict": "PR_OPENED", "tokens": nil, "tool_uses": nil, "duration_s": nil, "ts": "2026-10-11T09:00:05Z"},
	}
	const want = "1 1000 30 0"
	if got := row(pair, "qa"); got != want {
		t.Errorf("the driver's pair: %q, want %q", got, want)
	}
	if got := row(single, "qa"); got != want {
		t.Errorf("the LLM loop's single event: %q, want %q", got, want)
	}
	if got := row(developer, "developer"); got != want {
		t.Errorf("the developer's PR-less pair: %q, want %q", got, want)
	}
}

// test-spend-cache-split.sh AC11: the status line's cache segment sums the
// recorded cache reads of the issue's stage events, leaves the orchestrator's
// own rows out exactly as the token total does, and is absent (never
// "cache read 0") when no event records the field.
func TestRetiredJ_StatusLineCacheReadsSkipTheOrchestrator(t *testing.T) {
	all := func(string) bool { return true }
	recorded := []Event{
		{"event": "validator", "role": "validator", "issue": 7, "verdict": "CONFIRMED", "tokens": 1000, "cache_read_tokens": 20000},
		{"event": "failover", "role": "orchestrator", "issue": 7, "tokens": nil, "cache_read_tokens": 777777},
		{"event": "pm", "role": "pm", "issue": 7, "tokens": 0},
	}
	got := StatusLine(recorded, 7, time.Now(), all, nil)
	if !strings.HasSuffix(got, " 1k · cache read 20k") {
		t.Errorf("recorded cache reads: got %q, want the 1k total and cache read 20k with the orchestrator's 777777 left out", got)
	}
	unrecorded := []Event{
		{"event": "validator", "role": "validator", "issue": 7, "verdict": "CONFIRMED", "tokens": 1000},
		{"event": "pm", "role": "pm", "issue": 7, "tokens": 0},
	}
	got = StatusLine(unrecorded, 7, time.Now(), all, nil)
	if strings.Contains(got, "cache read") || !strings.HasSuffix(got, " 1k") {
		t.Errorf("no recorded cache reads: got %q, want the 1k total and no cache segment", got)
	}
}

package events

import (
	"testing"
	"time"
)

// Only a docs row with no usage, runner or model is written automatic, and
// only such a row, with no dispatch either, reads as one.
func TestAutomaticDocsDecision(t *testing.T) {
	issue, n := Count(25), Count(900)
	at := time.Date(2026, 12, 29, 4, 5, 11, 0, time.UTC)
	skip := PostStage(Stage{Event: "docs", Role: "docs", Issue: issue, Model: "claude-haiku-5-5", Runner: "claude", Automatic: true}, Identity{}, at)
	if skip["automatic"] != true || skip["model"] != nil || skip["runner"] != nil || !skip.AutomaticSkip() {
		t.Fatalf("docs skip: %v", skip)
	}
	for name, s := range map[string]Stage{
		"usage":   {Event: "docs", Role: "docs", Issue: issue, Tokens: n, Automatic: true},
		"qa":      {Event: "qa", Role: "qa", Issue: issue, Automatic: true},
		"unset":   {Event: "docs", Role: "docs", Issue: issue},
		"runtime": {Event: "docs", Role: "docs", Issue: issue, DurationS: n, Automatic: true},
		"input":   {Event: "docs", Role: "docs", Issue: issue, InputTokens: n, Automatic: true},
		"output":  {Event: "docs", Role: "docs", Issue: issue, OutputTokens: n, Automatic: true},
		"write":   {Event: "docs", Role: "docs", Issue: issue, CacheWriteTokens: n, Automatic: true},
		"read":    {Event: "docs", Role: "docs", Issue: issue, CacheReadTokens: n, Automatic: true},
	} {
		if row := PostStage(s, Identity{}, at); row["automatic"] != nil || row.AutomaticSkip() {
			t.Errorf("%s: written automatic: %v", name, row)
		}
	}
	for name, row := range map[string]Event{
		"no marker":    {"event": "docs", "role": "docs", "tokens": nil},
		"string true":  {"event": "docs", "role": "docs", "automatic": "true"},
		"dispatch":     {"event": "docs", "role": "docs", "automatic": true, "dispatch_id": "1"},
		"model":        {"event": "docs", "role": "docs", "automatic": true, "model": "claude-haiku-5-5"},
		"tokens zero":  {"event": "docs", "role": "docs", "automatic": true, "tokens": 0},
		"another role": {"event": "docs", "role": "qa", "automatic": true},
		"input count":  {"event": "docs", "role": "docs", "automatic": true, "input_tokens": 3},
		"output count": {"event": "docs", "role": "docs", "automatic": true, "output_tokens": 3},
		"cache write":  {"event": "docs", "role": "docs", "automatic": true, "cache_write_tokens": 3},
		"cache read":   {"event": "docs", "role": "docs", "automatic": true, "cache_read_tokens": 0},
	} {
		if row.AutomaticSkip() {
			t.Errorf("%s: read as automatic", name)
		}
	}
}

// The report readers built on the shared fold leave the skip out too.
func TestReportsLeaveOutAutomaticSkips(t *testing.T) {
	rows := []Event{
		{"event": "stage_complete", "role": "developer", "issue": 25, "tokens": 45067},
		{"event": "developer", "role": "developer", "issue": 25, "pr": 34, "tokens": nil},
		{"event": "docs", "role": "docs", "issue": 25, "pr": 34, "automatic": true, "model": nil, "runner": nil, "tokens": nil},
	}
	if runs := StageRuns(rows); len(runs) != 1 || runs[0].Usage.Role() != "developer" {
		t.Errorf("stage runs: %v", runs)
	}
	if report := Cost(rows, "25", ""); report.Total.Events != 1 || report.Total.Unrecorded != 0 {
		t.Errorf("cost with the skip: %+v", report.Total)
	}
	rows[2] = Event{"event": "docs", "role": "docs", "issue": 25, "pr": 34, "tokens": nil}
	if report := Cost(rows, "25", ""); report.Total.Events != 2 || report.Total.Unrecorded != 1 {
		t.Errorf("an unmarked docs row must stay unrecorded: %+v", report.Total)
	}
	if runs := StageRuns(rows); len(runs) != 2 {
		t.Errorf("an unmarked docs row is a run: %v", runs)
	}
}

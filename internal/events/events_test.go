package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

var testTime = time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

// goodRows and badRows are the reference's shared-events-reader fixture, whose
// recorded output (dirty-cost.out) the cost and scoreboard tests expect.
var goodRows = []string{
	`{"event": "validator", "role": "validator", "issue": 21, "pr": null, "verdict": "CONFIRMED", "tokens": 1000, "tool_uses": 3, "duration_s": 40, "model": "sonnet", "ts": "2026-06-15T09:00:00Z"}`,
	`{"event": "pm", "role": "pm", "issue": 21, "pr": null, "verdict": "SPEC", "tokens": 2000, "tool_uses": 4, "duration_s": 60, "model": "sonnet", "ts": "2026-06-15T09:05:00Z"}`,
	`{"event": "stage_complete", "role": "developer", "issue": 21, "pr": 31, "verdict": "PR_OPENED", "tokens": 50000, "tool_uses": 60, "duration_s": 900, "model": "sonnet", "ts": "2026-06-15T09:30:00Z", "cache_read_tokens": 400000, "cache_write_tokens": 20000}`,
	`{"event": "developer", "role": "developer", "issue": 21, "pr": 31, "verdict": "OPENED", "tokens": null, "tool_uses": null, "duration_s": null, "model": "sonnet", "ts": "2026-06-15T09:30:05Z"}`,
	`{"event": "reviewer", "role": "reviewer", "issue": 21, "pr": 31, "verdict": "APPROVED", "tokens": 12000, "tool_uses": 9, "duration_s": 120, "model": "sonnet", "ts": "2026-06-15T09:50:00Z"}`,
	`{"event": "qa", "role": "qa", "issue": 21, "pr": 31, "verdict": "PASS", "tokens": "n/a", "tool_uses": 5, "duration_s": 200, "model": "sonnet", "ts": "2026-06-15T10:10:00Z"}`,
	`{"event": "hand_note", "role": "orchestrator", "issue": 21, "pr": 31, "verdict": null, "tokens": null, "tool_uses": null, "duration_s": null, "model": "sonnet", "ts": "2026-06-15T10:11:00Z", "kind": "unblocked"}`,
	`{"event": "merged", "role": "orchestrator", "issue": 21, "pr": 31, "verdict": "merged", "tokens": null, "tool_uses": null, "duration_s": null, "model": "sonnet", "ts": "2026-06-15T10:20:00Z"}`,
	`{"event": "run_end", "role": "orchestrator", "issue": null, "pr": null, "verdict": null, "tokens": null, "tool_uses": null, "duration_s": null, "model": "sonnet", "ts": "2026-06-15T10:21:00Z", "stage": "qa", "reason": "done"}`,
	`{"event": "developer", "role": "developer", "issue": 22, "pr": null, "verdict": "BLOCKED", "tokens": -5, "tool_uses": 2, "duration_s": 30, "model": "sonnet", "ts": "2026-06-15T11:00:00Z"}`,
	`{"event": "usage", "role": "other", "issue": 22, "pr": null, "verdict": null, "tokens": 700, "tool_uses": 1, "duration_s": 10, "model": "sonnet", "ts": "2026-06-15T11:30:00Z", "agent_id": "zz1"}`,
	`{"event": "stage_start", "role": "developer", "issue": 23, "pr": null, "verdict": null, "tokens": null, "tool_uses": null, "duration_s": null, "model": "sonnet", "ts": "2026-06-15T11:40:00Z"}`,
	`{"event": "developer", "role": "developer", "issue": "24", "ts": "2026-06-15T11:45:00Z", "verdict": "PR_OPENED", "tokens": 4000}`,
}

var badRows = []string{
	`{"event": "qa", "role": "qa", "issue": 21, "tok`, `this is not json`, `[1, 2, 3]`, ``, `   `,
}

func dirtyLog() string {
	var lines []string
	for i, row := range goodRows {
		lines = append(lines, row)
		if i%3 == 1 {
			lines = append(lines, badRows[i/3%len(badRows)])
		}
	}
	return strings.Join(append(lines, badRows...), "\n") + "\n"
}

func writeLog(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "events.jsonl")
	overwrite(t, path, text)
	return path
}

func overwrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// addText appends the way the shell pipeline does: O_APPEND and no lock.
func addText(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

func mustRead(t *testing.T, path string) ([]Event, int) {
	t.Helper()
	events, skipped, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	return events, skipped
}

func parseAll(t *testing.T, rows ...string) []Event {
	t.Helper()
	var events []Event
	for _, row := range rows {
		e, ok := ParseRow([]byte(row))
		if !ok {
			t.Fatalf("row does not parse: %s", row)
		}
		events = append(events, e)
	}
	return events
}

func numbers(events []Event) string {
	var out []string
	for _, e := range events {
		text, _ := e.Key("n")
		out = append(out, text)
	}
	return strings.Join(out, " ")
}

func TestParseRow(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
		ok   bool
	}{
		{"object", `{"event":"qa"}`, true},
		{"empty object", `{}`, true},
		{"spaces and newline", " {\"a\":1} \r\n", true},
		{"truncated", `{"event":"qa","tok`, false},
		{"list", `[1]`, false},
		{"null", `null`, false},
		{"bare value", `7`, false},
		{"two objects", `{"a":1}{"b":2}`, false},
		{"trailing text", `{"a":1} x`, false},
		{"byte order mark", "\ufeff{\"a\":1}", false},
		{"raw tab in string", "{\"a\":\"\t\"}", false},
		{"non-finite numbers", `{"a":NaN,"b":[Infinity,-Infinity]}`, true},
		{"non-finite inside text", `{"a":"NaN \" Infinity"}`, true},
		{"not a number either", `{"a":NaNs}`, false},
		{"integer Python refuses", `{"a":` + strings.Repeat("9", 4301) + `}`, false},
		{"longest integer Python reads", `{"a":` + strings.Repeat("9", 4300) + `}`, true},
	} {
		e, ok := ParseRow([]byte(tc.line))
		if ok != tc.ok {
			t.Errorf("%s: ok = %v, want %v", tc.name, ok, tc.ok)
		}
		if ok {
			if _, err := json.Marshal(e); err != nil {
				t.Errorf("%s: a row that was read must marshal: %v", tc.name, err)
			}
		}
	}
	e, _ := ParseRow([]byte(`{"a":"NaN \" Infinity","b":NaN,"b2":1,"b2":2}`))
	if e["a"] != `NaN " Infinity` || e["b"] != nil || e["b2"] != json.Number("2") {
		t.Errorf("unexpected values: %v", e)
	}
	// A truncated character is one replacement, a stray byte is one each.
	e, _ = ParseRow([]byte("{\"a\":\"\xe2\x82\",\"b\":\"\xff\xfe\",\"c\":\"\xc3\xa9\"}"))
	if e["a"] != "\ufffd" || e["b"] != "\ufffd\ufffd" || e["c"] != "é" {
		t.Errorf("unexpected replacement: %q", e)
	}
}

func TestReadKeepsFileOrderAndCountsSkippedRows(t *testing.T) {
	events, skipped := mustRead(t, writeLog(t, dirtyLog()))
	if len(events) != len(goodRows) || skipped != 6 {
		t.Fatalf("got %d events, %d skipped; want %d and 6", len(events), skipped, len(goodRows))
	}
	for i, row := range goodRows {
		if want := parseAll(t, row)[0]; !reflect.DeepEqual(events[i], want) {
			t.Errorf("row %d = %v, want %v", i, events[i], want)
		}
	}
}

func TestReadEdges(t *testing.T) {
	for _, tc := range []struct {
		name    string
		text    string
		want    string
		skipped int
	}{
		{"empty", "", "", 0},
		{"blank lines", "\n \n\x1c\n\u2003\n", "", 0},
		{"complete last row without newline", "{\"n\":1}\n{\"n\":2}", "1 2", 0},
		{"torn last row", "{\"n\":1}\n{\"n\":2", "1", 1},
		{"carriage returns end lines", "{\"n\":1}\r\n{\"n\":2}\r{\"n\":3}\n", "1 2 3", 0},
		{"raw carriage return splits a row", "{\"n\":\r1}\n{\"n\":2}\n", "2", 2},
		{"ts order is not file order", "{\"n\":1,\"ts\":\"2027\"}\n{\"n\":2,\"ts\":\"2026\"}\n", "1 2", 0},
	} {
		events, skipped := mustRead(t, writeLog(t, tc.text))
		if got := numbers(events); got != tc.want || skipped != tc.skipped {
			t.Errorf("%s: got %q, %d skipped; want %q, %d", tc.name, got, skipped, tc.want, tc.skipped)
		}
	}
	long := `{"n":2,"pad":"` + strings.Repeat("x", MaxRowBytes) + `"}`
	events, skipped := mustRead(t, writeLog(t, "{\"n\":1}\n"+long+"\n{\"n\":3}\n"))
	if numbers(events) != "1 3" || skipped != 1 {
		t.Errorf("over-long row: got %q, %d skipped", numbers(events), skipped)
	}
	events, skipped = mustRead(t, writeLog(t, "{\"n\":1}\n"+long))
	if numbers(events) != "1" || skipped != 1 {
		t.Errorf("over-long torn row: got %q, %d skipped", numbers(events), skipped)
	}
}

func TestReadTellsMissingFromUnreadable(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "events.jsonl")
	for _, path := range []string{log, filepath.Join(dir, "no", "such", "events.jsonl")} {
		if events, skipped, err := Read(path); len(events) != 0 || skipped != 0 || err != nil {
			t.Errorf("missing log: %v, %d, %v", events, skipped, err)
		}
	}
	overwrite(t, log, "{\"n\":1}\n")
	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(log, link); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo.jsonl")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	open := filepath.Join(dir, "open.jsonl")
	overwrite(t, open, "{\"n\":1}\n")
	if err := os.Chmod(open, 0o666); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, fifo, open, dir} {
		if _, _, err := Read(path); !errors.Is(err, ErrUntrustedPath) {
			t.Errorf("Read(%s) = %v, want ErrUntrustedPath", filepath.Base(path), err)
		}
	}
	if os.Geteuid() == 0 {
		return // root reads anything
	}
	if err := os.Chmod(log, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Read(log); !errors.Is(err, os.ErrPermission) {
		t.Errorf("unreadable log: %v, want a permission error", err)
	}
}

func TestFiguresTellUnknownFromZero(t *testing.T) {
	e := parseAll(t, `{"zero":0,"null":null,"text":"5","neg":-1,"yes":true,"float":2.5,"whole":5.0,"inf":1e999,"nan":NaN,"big":`+
		strings.Repeat("9", 400)+`}`)[0]
	for key, want := range map[string]float64{"zero": 0, "float": 2.5, "whole": 5, "big": math.MaxFloat64} {
		if got, ok := e.Amount(key); !ok || got != want {
			t.Errorf("Amount(%s) = %v, %v; want %v", key, got, ok, want)
		}
	}
	for _, key := range []string{"absent", "null", "text", "neg", "yes", "inf", "nan"} {
		if got, ok := e.Amount(key); ok {
			t.Errorf("Amount(%s) = %v, want unrecorded", key, got)
		}
	}
	if n, ok := e.Int("neg"); !ok || n != -1 {
		t.Errorf("Int(neg) = %d, %v", n, ok)
	}
	for _, key := range []string{"whole", "yes", "text", "big", "null"} {
		if n, ok := e.Int(key); ok {
			t.Errorf("Int(%s) = %d, want none", key, n)
		}
	}
	for key, want := range map[string]string{"text": "5", "yes": "True", "whole": "5.0", "zero": "0"} {
		if got, ok := e.Key(key); !ok || got != want {
			t.Errorf("Key(%s) = %q, %v; want %q", key, got, ok, want)
		}
	}
	if _, ok := e.Key("null"); ok {
		t.Error("a null key must read as absent")
	}
}

func TestSelect(t *testing.T) {
	events, _ := mustRead(t, writeLog(t, dirtyLog()))
	for _, tc := range []struct {
		filter Filter
		want   int
	}{
		{Filter{}, 13},
		{Filter{Issue: "21"}, 8},
		{Filter{Issue: "24"}, 1}, // logged as text
		{Filter{PR: "31", Role: "qa"}, 1},
		{Filter{Role: "developer", Last: 2}, 2},
		{Filter{Kinds: []string{"merged", "run_end"}}, 2},
		{Filter{Since: "2026-06-15T11"}, 4},
	} {
		if got := len(Select(events, tc.filter)); got != tc.want {
			t.Errorf("%+v selects %d rows, want %d", tc.filter, got, tc.want)
		}
	}
	if got, want := events[0].Line(), "2026-06-15T09:00:00Z\tvalidator\tvalidator\t21\t\tCONFIRMED\t"; got != want {
		t.Errorf("Line() = %q, want %q", got, want)
	}
}

func TestCostMatchesReference(t *testing.T) {
	events, _ := mustRead(t, writeLog(t, dirtyLog()))
	report := Cost(events, "", "")
	total := report.Total
	if total.Events != 9 || total.Tokens != 69700 || total.ToolUses != 84 || total.DurationS != 1360 ||
		total.Unrecorded != 2 || total.CacheUnrecorded != 7 {
		t.Errorf("total = %+v", total)
	}
	if total.CacheReadTokens == nil || *total.CacheReadTokens != 400000 || total.InputTokens != nil {
		t.Error("cache reads must be their own figure, and input tokens unrecorded")
	}
	var roles []string
	for _, row := range report.Rows {
		roles = append(roles, fmt.Sprintf("%v/%v", row.Issue, row.Role))
	}
	want := "21/developer 21/orchestrator 21/pm 21/qa 21/reviewer 21/validator 22/developer 22/other 24/developer"
	if got := strings.Join(roles, " "); got != want {
		t.Errorf("rows = %s, want %s", got, want)
	}
	data, err := json.Marshal(report.Rows[0])
	if err != nil {
		t.Fatal(err)
	}
	wantRow := `{"issue":21,"role":"developer","events":1,"tokens":50000,"tool_uses":60,"duration_s":900,"unrecorded":0,` +
		`"restamp":0,"input_tokens":null,"output_tokens":null,"cache_write_tokens":20000,"cache_read_tokens":400000,"cache_unrecorded":0}`
	if string(data) != wantRow {
		t.Errorf("row = %s\nwant  %s", data, wantRow)
	}
	if got := Cost(events, "21", "31").Total.Tokens; got != 62000 {
		t.Errorf("PR 31 = %v tokens, want 62000", got)
	}
}

func TestCostOptionalFieldsAndClamp(t *testing.T) {
	report := Cost(parseAll(t,
		`{"event":"qa","role":"qa","issue":1,"tokens":1e308,"pool":"api","cache_read_tokens":7}`,
		`{"event":"qa","role":"qa","issue":1,"tokens":1e308,"pool":"plan"}`,
		`{"event":"qa","role":"qa","issue":1,"verdict":"RESTAMP_PASS","tokens":0}`,
		`{"event":"merged","role":"orchestrator","issue":1,"ci_runs":3}`,
		`{"event":"scorer","role":"orchestrator","issue":1,"tokens":9}`,
	), "", "")
	total := report.Total
	if total.Tokens != math.MaxFloat64 || total.Restamp != 1 || total.Unrecorded != 0 || total.Events != 4 {
		t.Errorf("total = %+v", total)
	}
	if total.Pools == nil || total.APICacheReadTokens != 7 || total.PoolUnrecorded != 1 {
		t.Errorf("pools = %+v", total.Pools)
	}
	if total.CIRuns == nil || *total.CIRuns != 3 {
		t.Error("ci_runs must be summed")
	}
	if _, err := json.Marshal(report); err != nil {
		t.Errorf("an overflowing sum must stay valid JSON: %v", err)
	}
}

func TestStageCompleteAndVerdictAreOneRun(t *testing.T) {
	complete := `{"event":"stage_complete","role":"qa","issue":5,"pr":7,"verdict":"PASS","tokens":10}`
	for _, tc := range []struct {
		name string
		rows []string
		runs int
	}{
		{"pair", []string{complete, `{"event":"qa","role":"qa","issue":5,"pr":7,"verdict":"FAIL"}`}, 1},
		{"verdict names the PR it opened", []string{
			`{"event":"stage_complete","role":"developer","issue":5,"pr":null,"tokens":10}`,
			`{"event":"developer","role":"developer","issue":5,"pr":7,"verdict":"PR_OPENED"}`}, 1},
		{"interleaved", []string{complete, `{"event":"pm","role":"pm","issue":6,"tokens":1}`,
			`{"event":"qa","role":"qa","issue":5,"pr":7,"verdict":"PASS"}`}, 2},
		{"another PR", []string{complete, `{"event":"qa","role":"qa","issue":5,"pr":8,"verdict":"PASS"}`}, 2},
		{"a verdict with usage is its own run", []string{complete,
			`{"event":"qa","role":"qa","issue":5,"pr":7,"verdict":"PASS","tokens":0}`}, 2},
		{"the pair closes", []string{complete, `{"event":"qa","role":"qa","issue":5,"pr":7}`,
			`{"event":"qa","role":"qa","issue":5,"pr":7}`}, 2},
		{"markers are no runs", []string{`{"event":"stage_start","role":"orchestrator","stage":"qa","issue":5}`}, 0},
	} {
		if got := len(StageRuns(parseAll(t, tc.rows...))); got != tc.runs {
			t.Errorf("%s: %d runs, want %d", tc.name, got, tc.runs)
		}
	}
	run := StageRuns(parseAll(t, complete, `{"event":"qa","role":"qa","issue":5,"pr":7,"verdict":"FAIL"}`))[0]
	if tokens, _ := run.Usage.Amount("tokens"); tokens != 10 || run.Verdict["verdict"] != "FAIL" {
		t.Errorf("run = %+v, want the runner's usage and the role's verdict", run)
	}
}

func TestScoreboard(t *testing.T) {
	events, _ := mustRead(t, writeLog(t, dirtyLog()))
	rows := Scoreboard(events, ScoreboardOptions{})
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	r := rows[0]
	if r.Repo != "-" || r.Week != "2026-W25" || r.Merged != 1 || r.HandsFree != 0 || r.FixRounds != 0 ||
		r.Tokens != 62000 || r.RunEnds["done"] != 1 || r.Reverts != nil || r.FixForwards != nil {
		t.Errorf("row = %+v", r)
	}
	rows = Scoreboard(events, ScoreboardOptions{
		Commits: []Commit{
			{Subject: `Revert "fix: a thing (#30)" (#40)`, Date: "2026-06-17"},
			{Subject: `Revert "feat: b" (#41)`, Date: "2026-06-16T08:00:00Z"},
			{Subject: "feat: b (#31)", Date: "2026-06-15"},
		},
		Regressions: []Regression{},
	})
	if len(rows) != 1 || rows[0].Reverts == nil || *rows[0].Reverts != 1 || rows[0].FixForwards == nil || *rows[0].FixForwards != 0 {
		t.Errorf("rows = %+v", rows)
	}
}

func TestFindingViews(t *testing.T) {
	views := FindingViews(parseAll(t,
		`{"event":"finding_outcome","pr":1,"stage":"qa","task":"t","outcome":"unresolved"}`,
		`{"event":"finding_outcome","pr":1,"stage":"qa","task":"u","outcome":"reviewed"}`,
		`{"event":"finding_outcome","pr":1,"stage":"qa","finding":"a:1","outcome":"fixed","reply":"wrong"}`,
		`{"event":"finding_outcome","pr":1,"stage":"qa","task":"t","outcome":"unknown","reply":"wrong"}`,
	))
	if len(views) != 2 || FindingState(views[0]) != "fixed" || FindingState(views[1]) != "wrong" {
		t.Errorf("views = %v", views)
	}
}

func TestRetro(t *testing.T) {
	events := parseAll(t,
		`{"event":"stage_complete","role":"reviewer","issue":1,"pr":9,"verdict":"PASS","tokens":10,"duration_s":5,"model":"opus","ts":"2026-01-01T00:00:00Z"}`,
		`{"event":"reviewer","role":"reviewer","issue":1,"pr":9,"verdict":"CHANGES","ts":"2026-01-01T00:00:01Z"}`,
		`{"event":"developer","role":"developer","issue":1,"pr":9,"verdict":"PR_OPENED","ts":"2026-01-01T00:00:02Z"}`,
		`{"event":"developer","role":"developer","issue":1,"pr":9,"verdict":"PR_OPENED","ts":"2026-01-02T00:00:00Z"}`,
		`{"event":"reviewer","role":"reviewer","issue":1,"pr":9,"verdict":"APPROVED","ts":"2026-01-02T00:00:01Z"}`,
		`{"event":"qa","role":"qa","issue":1,"pr":9,"verdict":"FAIL","summary":"FAIL: ci-pending","ts":"2026-01-02T00:00:02Z"}`,
		`{"event":"merged","role":"orchestrator","issue":1,"pr":9,"ts":"2026-01-02T00:00:03Z"}`,
		`{"event":"merged","role":"orchestrator","issue":1,"pr":9,"ts":"2026-01-02T00:00:04Z"}`,
		`{"event":"run_end","role":"orchestrator","issue":1,"reason":"Free Text","ts":"2026-01-02T00:00:05Z"}`,
		`{"event":"finding_outcome","role":"orchestrator","stage":"reviewer","issue":1,"cause":"test-gap","ts":"2026-01-02T00:00:06Z"}`,
		`{"event":"run_end","role":"orchestrator","repo":"other/repo","issue":2,"reason":"done","ts":"2026-01-02T00:00:07Z"}`,
	)
	r := Retro(events, 4, RetroOptions{Repo: "acme/widget"})
	if r.Events != 10 || r.SkippedLines != 4 || *r.Merged.Value != 1 || *r.FixRoundsPerMergedPR.Value != 1 {
		t.Errorf("report = %+v", r)
	}
	gate := r.Gates["reviewer"]
	if *gate.Reviews.Value != 2 || *gate.Blocks.Value != 1 || *gate.FirstPassRate.Value != 0 {
		t.Errorf("reviewer gate = %+v", gate)
	}
	if r.Gates["qa"].Reviews.Value != nil {
		t.Error("a wait for checks is no review")
	}
	if len(r.StopReasons) != 1 || r.StopReasons[0].Reason != "other" || len(r.FindingCauses) != 1 {
		t.Errorf("stop reasons = %+v, causes = %+v", r.StopReasons, r.FindingCauses)
	}
	if first := r.Stages[0]; first.Stage != "reviewer" || *first.Model != "opus" || *first.Tokens.Value != 10 {
		t.Errorf("stages = %+v", r.Stages)
	}
	// The later pass must not become a first pass inside the window.
	r = Retro(events, 0, RetroOptions{Repo: "acme/widget", Since: "2026-01-02"})
	if gate = r.Gates["reviewer"]; *gate.Reviews.Value != 1 || gate.FirstPassRate.Value != nil {
		t.Errorf("windowed reviewer gate = %+v", gate)
	}
}

func TestDispatchesJoinByIdentity(t *testing.T) {
	sha := strings.Repeat("a", 40)
	events := parseAll(t,
		`{"event":"stage_start","run_id":"run-a","dispatch_id":"2-1","role":"orchestrator","stage":"qa","issue":8,"pr":9,"input_sha":"`+sha+`"}`,
		`{"event":"stage_start","run_id":"run-a","dispatch_id":"2-2","role":"orchestrator","stage":"qa","issue":8,"pr":9}`,
		`{"event":"stage_complete","run_id":"run-b","dispatch_id":"2-1","role":"qa","issue":8,"pr":9,"tokens":999,"verdict":"FAIL"}`,
		`{"event":"stage_complete","run_id":"run-a","dispatch_id":"2-2","role":"qa","issue":8,"pr":9,"tokens":19,"cache_read_tokens":101,"duration_s":4,"verdict":"PASS","model":"PRIVATE"}`,
		`{"event":"qa","run_id":"run-a","dispatch_id":"2-2","role":"qa","issue":8,"pr":9,"verdict":"PASS","tokens":19,"summary":"PRIVATE"}`,
		`{"event":"stage_complete","run_id":"run-a","dispatch_id":"2-1","role":"qa","issue":8,"pr":9,"tokens":13,"verdict":"PASS"}`,
		`{"event":"qa","run_id":"run-a","dispatch_id":"2-1","role":"qa","issue":8,"pr":9,"verdict":"FAIL","reason":"ci-pending"}`,
		`{"event":"stage_attempt","run_id":"run-a","issue":8,"pr":9,"role":"qa","tokens":33}`,
		`{"event":"stage_complete","run_id":"run-a","dispatch_id":"2-3","role":"qa","issue":10,"pr":11,"tokens":0,"verdict":"FAIL"}`,
		`{"event":"run_end","role":"orchestrator","run_id":"run-b","reason":"ci-pending"}`,
		`{"event":"run_end","role":"orchestrator","run_id":"run-a","verdict":"merged","reason":"PRIVATE","line":"PRIVATE"}`,
	)
	report, err := Dispatches(events, 2, "run-a", "")
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(report)
	if err != nil || strings.Contains(string(data), "PRIVATE") {
		t.Errorf("free text of the log must stay out: %s, %v", data, err)
	}
	a, b, c := report.Dispatches[0], report.Dispatches[1], report.Dispatches[2]
	if *a.Execution != "PASS" || *a.Decision != "FAIL" || *a.Wait != "ci-pending" || *a.Usage["tokens"] != 13 || len(a.Gaps) != 0 {
		t.Errorf("a = %+v", a)
	}
	if !b.Repeat || *b.Usage["cache_read_tokens"] != 101 || b.Order["decision"] >= a.Order["execution"] {
		t.Errorf("b = %+v", b)
	}
	if c.Repeat || c.Decision != nil || strings.Join(c.Gaps, " ") != "start decision input_sha" {
		t.Errorf("c = %+v", c)
	}
	qa := report.Roles["qa"]
	if *qa.Tokens != 32 || *qa.RepeatTokens != 19 || *qa.WaitTokens != 13 || qa.Outcomes["missing"] != 1 {
		t.Errorf("qa = %+v", qa)
	}
	if *report.RunEnd.Reason != "other" || *report.Coverage.UnjoinedTokens != 33 || report.Coverage.SkippedLines != 2 {
		t.Errorf("run end = %+v, coverage = %+v", report.RunEnd, report.Coverage)
	}
	if _, err := Dispatches(events, 0, "", "2-1"); !errors.Is(err, ErrAmbiguous) {
		t.Errorf("a dispatch ID used by two runs: %v", err)
	}
	if _, err := Dispatches(events, 0, "unknown", ""); !errors.Is(err, ErrNoMatch) {
		t.Errorf("an unknown run: %v", err)
	}
	if _, err := Dispatches(events, 0, "", "PRIVATE"); !errors.Is(err, ErrInvalid) {
		t.Errorf("a malformed dispatch ID: %v", err)
	}
}

func TestDispatchesRetriesAndConflicts(t *testing.T) {
	row := func(did, event, rest string) string {
		return fmt.Sprintf(`{"run_id":"r","dispatch_id":%q,"event":%q,"role":"developer","issue":8%s}`, did, event, rest)
	}
	report, err := Dispatches(parseAll(t,
		row("1", "stage_attempt", `,"verdict":"FAIL","attempt_index":1,"tokens":7,"duration_s":99`),
		row("1", "stage_attempt", `,"verdict":"FAIL","attempt_index":2,"tokens":5`),
		row("1", "stage_complete", `,"verdict":"PASS","attempt_index":3,"tokens":13,"duration_s":9`),
		row("2", "stage_attempt", `,"verdict":"FAIL","attempt_index":1,"tokens":7`),
		row("2", "stage_complete", `,"verdict":"PASS","attempt_index":3,"tokens":4`),
		row("3", "stage_complete", `,"verdict":"PASS","tokens":1`),
		row("3", "stage_complete", `,"verdict":"PASS","tokens":1`),
		row("4", "stage_complete", `,"verdict":"PASS","tokens":1`),
		row("4", "developer", `,"verdict":"PR_OPENED","tokens":2`),
		`{"run_id":"r","dispatch_id":"5","event":"stage_interrupted","role":"orchestrator","stage":"qa","issue":8,"attempt_index":1}`,
		`{"run_id":"r","dispatch_id":"6","event":"stage_interrupted","role":"orchestrator","stage":"qa","issue":8,"attempt_index":1,"verdict":"PASS"}`,
	), 0, "r", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Dispatches) != 3 || report.Coverage.InvalidDispatches != 3 || !*report.Coverage.MissingRunEnd {
		t.Fatalf("%d dispatches, coverage %+v", len(report.Dispatches), report.Coverage)
	}
	whole, gap, stopped := report.Dispatches[0], report.Dispatches[1], report.Dispatches[2]
	if *whole.TotalUsage["tokens"] != 25 || *whole.TotalUsage["duration_s"] != 9 || *whole.TotalUsage["retries"] != 2 {
		t.Errorf("total = %v", whole.TotalUsage)
	}
	if gap.TotalUsage["tokens"] != nil || !contains(gap.Gaps, "attempt_2") {
		t.Errorf("a missing launch must leave the total unknown: %+v", gap)
	}
	if !stopped.Attempts[0].Interrupted || stopped.Execution != nil || stopped.Decision != nil {
		t.Errorf("interrupted = %+v", stopped)
	}
}

func TestDispatchesEffectReceipts(t *testing.T) {
	id := Identity{
		RunID: "r", DispatchID: "1", InputSHA: strings.Repeat("a", 40), Effect: "findings", ResultDigest: strings.Repeat("f", 64),
		ResultContext: strings.Repeat("b", 40) + ":spec-" + strings.Repeat("c", 16) + ":" + strings.Repeat("d", 64) + ":" + strings.Repeat("e", 64),
	}
	receipt := func(state string) Event {
		e, err := StageEffect("reviewer", 8, 9, state, id, testTime)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	decision := PostStage(Stage{Event: "reviewer", Role: "reviewer", Issue: Count(8), PR: Count(9), Verdict: "CHANGES"}, id, testTime)
	for _, tc := range []struct {
		name      string
		events    []Event
		uncertain bool
		invalid   int
	}{
		{"confirmed", []Event{receipt("started"), receipt("applied"), decision}, false, 0},
		{"partial", []Event{receipt("started"), receipt("failed"), decision}, true, 0},
		{"no receipt", []Event{decision}, true, 0},
		{"reversed", []Event{receipt("applied"), receipt("started")}, false, 1},
	} {
		report, err := Dispatches(tc.events, 0, "r", "1")
		if err != nil {
			t.Fatal(err)
		}
		if report.Coverage.InvalidDispatches != tc.invalid {
			t.Errorf("%s: coverage = %+v", tc.name, report.Coverage)
		}
		if tc.invalid == 0 && report.Dispatches[0].EffectUncertain != tc.uncertain {
			t.Errorf("%s: dispatch = %+v", tc.name, report.Dispatches[0])
		}
	}
	id.RunID = ""
	if _, err := StageEffect("reviewer", 8, 9, "started", id, testTime); !errors.Is(err, ErrNoIdentity) {
		t.Errorf("no run: %v", err)
	}
}

func TestPostStageRow(t *testing.T) {
	e := PostStage(Stage{
		Event: "qa", Role: "qa", Issue: Count(42), Repo: "acme/widget", Verdict: "PASS", Summary: "é <b> 😀\n",
		Attempt: &Attempt{Stage: "qa", Count: Count(1)}, Tokens: Count(0), ToolUses: Count(-3), CacheReadTokens: Count(5),
	}, Identity{RunID: "bad id", DispatchID: "7"}, testTime)
	row, err := e.Row()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"event": "qa", "role": "qa", "issue": 42, "pr": null, "repo": "acme/widget", "sha": null, "verdict": "PASS", ` +
		`"summary": "\u00e9 <b> \ud83d\ude00\n", "details": "", "attempt": {"count":1,"stage":"qa","total":null}, "model": null, ` +
		`"runner": null, "duration_s": null, "tokens": 0, "tool_uses": null, "dispatch_id": "7", "cache_read_tokens": 5, ` +
		`"ts": "2026-06-15T12:00:00Z"}`
	if string(row) != want {
		t.Errorf("row  = %s\nwant = %s", row, want)
	}
	back, ok := ParseRow(row)
	if !ok || !reflect.DeepEqual(back, e) {
		t.Errorf("a row must read back as the event that was written: %v", back)
	}
}

func TestMarkersAndHandEvents(t *testing.T) {
	e, err := RunEnd("stop verdict=block reason=qa-fail role=qa issue=5 pr=7 reason=later", Count(9), "", Identity{}, testTime)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{
		"stage": "qa", "verdict": "block", "reason": "qa-fail", "detail": nil, "repo": nil,
		"issue": json.Number("5"), "pr": json.Number("7"),
	} {
		if e[key] != want {
			t.Errorf("run_end %s = %v, want %v", key, e[key], want)
		}
	}
	e, err = HandNote("unblocked", Count(1), nil, "", "r", strings.Repeat("é", 300), testTime)
	if err != nil {
		t.Fatal(err)
	}
	if body, _ := e.Text("body"); body != strings.Repeat("é", 250) {
		t.Errorf("body is %d bytes, want 500 on a character edge", len(body))
	}
	e, err = HandEvent(HandStage{Event: "merged", Issue: 7, PR: Count(12)}, testTime)
	if err != nil || e["role"] != "orchestrator" || e["source"] != "hand" {
		t.Errorf("hand event = %v, %v", e, err)
	}
	for name, err := range map[string]error{
		"note kind":  second(HandNote("other", nil, nil, "", "", "", testTime)),
		"hand event": second(HandEvent(HandStage{Event: "pm"}, testTime)),
		"run end":    second(RunEnd("", nil, "", Identity{}, testTime)),
		"start role": second(StageStart("QA", 1, nil, Identity{}, testTime)),
		"score":      second(ScoreEvent(Score{Scorer: "s", Label: "l", Value: 1.5}, testTime)),
	} {
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}

func second(_ Event, err error) error { return err }

func TestFindingOutcomes(t *testing.T) {
	events, err := FindingOutcomes(FindingReview{
		Role: "reviewer", Issue: 9, PR: 12,
		Previous: "- [Important] a.go:1 — one\n- [Nit] a.go:2 — no\n- [Important] b.go:3 — two\n- [Important] c.go:4 — three\n",
		Now:      "- [Important] b.go:9 — still\n",
		Reply:    "FINDING b.go:3 fixed test-gap: moved it\nFINDING c.go:4 wrong nonsense: not so\nFINDING c.go:4 fixed: later\n",
	}, testTime)
	if err != nil || len(events) != 3 {
		t.Fatalf("%v, %v", events, err)
	}
	for i, want := range []struct{ outcome, cause, note any }{
		{"fixed", nil, nil}, {"unclassified", "test-gap", "moved it"}, {"wrong", nil, "not so"},
	} {
		if e := events[i]; e["outcome"] != want.outcome || e["cause"] != want.cause || e["note"] != want.note {
			t.Errorf("finding %d = %v, want %v", i, e, want)
		}
	}
}

func TestScoreEventUsage(t *testing.T) {
	pass := 0.8
	e, err := ScoreEvent(Score{
		Issue: 1, PR: 2, Scorer: "tone", Label: "good", Value: 1, PassScore: &pass, Runner: "claude", Model: "m",
		Stage: "qa", QualityBatch: strings.Repeat("0", 32),
		JudgeOutput: "noise\ntalos:usage runner=claude tokens=5 input=null output=1 cache_write=0 cache_read=2\n" +
			"talos:usage runner=codex tokens=6 input=3 output=1 cache_write=0 cache_read=2\n",
	}, testTime)
	if err != nil {
		t.Fatal(err)
	}
	_, hasInput := e["judge_input_tokens"]
	if e["judge_tokens"] != json.Number("11") || hasInput || e["runner"] != "codex" || e["model"] != nil || e["pass"] != true {
		t.Errorf("score = %v", e)
	}
}

func TestAppendCreatesAndRepairs(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "talos", "events.jsonl")
	if err := Append(ctx, path, Event{"event": "qa", "n": 1}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("log mode = %v, want 0600", info.Mode())
	}
	addText(t, path, `{"event":"qa","n":`) // a writer that died
	if err := Append(ctx, path, Event{"event": "qa", "n": 2}); err != nil {
		t.Fatal(err)
	}
	events, skipped := mustRead(t, path)
	if numbers(events) != "1 2" || skipped != 1 {
		t.Errorf("got %q, %d skipped", numbers(events), skipped)
	}
	if _, ok := events[0].Time(); !ok {
		t.Error("a row without a ts must get one")
	}
	for name, e := range map[string]Event{
		"no name": {"n": 1}, "not JSON": {"event": "qa", "n": math.NaN()}, "too long": {"event": "qa", "n": strings.Repeat("x", MaxRowBytes)},
	} {
		if err := Append(ctx, path, e); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	if again, _ := mustRead(t, path); len(again) != 2 {
		t.Errorf("a refused row reached the log: %v", again)
	}
}

func TestAppendRefusesUntrustedLogs(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	overwrite(t, target, "")
	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(dir, "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, filepath.Join(shared, "events.jsonl")} {
		if err := Append(ctx, path, Event{"event": "qa"}); !errors.Is(err, ErrUntrustedPath) {
			t.Errorf("Append(%s) = %v, want ErrUntrustedPath", filepath.Base(path), err)
		}
	}
	if data, err := os.ReadFile(target); err != nil || len(data) != 0 {
		t.Errorf("the link's target was written: %q, %v", data, err)
	}
}

func TestAppendConcurrently(t *testing.T) {
	path := writeLog(t, "")
	const writers, each = 8, 25
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < each; j++ {
				e := Event{"event": "qa", "issue": i, "n": j, "summary": strings.Repeat("s", 2000)}
				if i%2 == 0 {
					if err := Append(context.Background(), path, e); err != nil {
						t.Error(err)
					}
					continue
				}
				row, err := e.Row() // a shell writer takes no lock
				if err != nil {
					t.Error(err)
					return
				}
				f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
				if err != nil {
					t.Error(err)
					return
				}
				if _, err := f.Write(append(row, '\n')); err != nil {
					t.Error(err)
				}
				f.Close()
			}
		}(i)
	}
	wg.Wait()
	events, skipped := mustRead(t, path)
	if len(events) != writers*each || skipped != 0 {
		t.Fatalf("got %d rows, %d skipped", len(events), skipped)
	}
	for i := 0; i < writers; i++ {
		var want []string
		for j := 0; j < each; j++ {
			want = append(want, fmt.Sprint(j))
		}
		if got := numbers(Select(events, Filter{Issue: fmt.Sprint(i)})); got != strings.Join(want, " ") {
			t.Errorf("writer %d's rows are out of order: %s", i, got)
		}
	}
}

func TestAppendOnce(t *testing.T) {
	path := writeLog(t, "{\"event\":\"merged\",\"pr\":\"12\"}\n")
	merged := func(pr int64) Event {
		e, err := HandEvent(HandStage{Event: "merged", Issue: 7, PR: &pr}, testTime)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	if wrote, err := AppendOnce(context.Background(), path, merged(12)); wrote || err != nil {
		t.Errorf("a PR that is already merged: %v, %v", wrote, err)
	}
	var wg sync.WaitGroup
	results := make(chan bool, 8)
	for i := 0; i < cap(results); i++ {
		e := merged(13)
		wg.Add(1)
		go func() {
			defer wg.Done()
			wrote, err := AppendOnce(context.Background(), path, e)
			if err != nil {
				t.Error(err)
			}
			results <- wrote
		}()
	}
	wg.Wait()
	close(results)
	count := 0
	for wrote := range results {
		if wrote {
			count++
		}
	}
	if events, _ := mustRead(t, path); count != 1 || len(events) != 2 {
		t.Errorf("%d writers won, %d rows; want 1 and 2", count, len(events))
	}
}

func TestAppendWaitsForTheLock(t *testing.T) {
	path := writeLog(t, "")
	holder, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := Append(ctx, path, Event{"event": "qa"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a held lock: %v, want the context's error", err)
	}
	done := make(chan error, 1)
	go func() { done <- Append(context.Background(), path, Event{"event": "qa"}) }()
	time.Sleep(50 * time.Millisecond)
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Error(err)
	}
	if events, _ := mustRead(t, path); len(events) != 1 {
		t.Errorf("%d rows, want only the second", len(events))
	}
}

func TestResolvePath(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(base, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "gone"), filepath.Join(base, "dangling")); err != nil {
		t.Fatal(err)
	}
	for configured, want := range map[string]string{
		"":                     filepath.Join(base, "talos", "events.jsonl"),
		"a/./b/../e.jsonl":     filepath.Join(base, "a", "e.jsonl"),
		"/var/log/x/../y.json": "/var/log/y.json",
	} {
		if got, err := ResolvePath(base, configured); err != nil || got != want {
			t.Errorf("ResolvePath(%q) = %q, %v; want %q", configured, got, err, want)
		}
	}
	for _, configured := range []string{"../x", "a/../../x", "..", ".", "out/e.jsonl", "out/new/e.jsonl", "dangling/e.jsonl"} {
		if got, err := ResolvePath(base, configured); !errors.Is(err, ErrUntrustedPath) {
			t.Errorf("ResolvePath(%q) = %q, %v; want ErrUntrustedPath", configured, got, err)
		}
	}
}

func TestCommonDir(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git := filepath.Join(root, "main", ".git")
	linked := filepath.Join(root, "linked")
	for _, dir := range []string{filepath.Join(git, "worktrees", "linked"), filepath.Join(root, "main", "deep"), linked} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	overwrite(t, filepath.Join(git, "worktrees", "linked", "commondir"), "../..\n")
	overwrite(t, filepath.Join(linked, ".git"), "gitdir: ../main/.git/worktrees/linked\n")
	for _, dir := range []string{filepath.Join(root, "main", "deep"), linked} {
		if got, err := CommonDir(dir); err != nil || got != git {
			t.Errorf("CommonDir(%s) = %q, %v; want %q", dir, got, err, git)
		}
	}
}

func TestHookRun(t *testing.T) {
	ctx := context.Background()
	out, err := Hook{Command: `printf '%s:' "$TALOS_ROLE" "$TALOS_ISSUE_NUMBER"; cat; echo; echo`, Role: "qa", Issue: "4"}.
		Run(ctx, []byte(`{"a":"$(touch pwned)"}`))
	if err != nil || out != `qa:4:{"a":"$(touch pwned)"}` {
		t.Errorf("output = %q, %v", out, err)
	}
	if out, err := (Hook{Command: "echo no; exit 3"}).Run(ctx, nil); err == nil || out != "" {
		t.Errorf("a failing hook: %q, %v", out, err)
	}
	late := filepath.Join(t.TempDir(), "late")
	h := Hook{Command: `(sleep 1; echo x > "$TALOS_WORKTREE_PATH") & sleep 60`, Worktree: late, Timeout: 100 * time.Millisecond}
	if _, err := h.Run(ctx, nil); !errors.Is(err, ErrHookTimeout) {
		t.Errorf("a slow hook: %v, want ErrHookTimeout", err)
	}
	h.Command = `(sleep 1; echo x > "$TALOS_WORKTREE_PATH") & exit 0`
	h.Timeout = 0
	if _, err := h.Run(ctx, nil); err != nil {
		t.Errorf("a hook that leaves a process: %v", err)
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(late); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a process of the hook's group outlived it: %v", err)
	}
	if payload, err := (PreDispatch{Role: "qa"}).Payload(); err != nil || !strings.Contains(string(payload), `"files_hint":[]`) {
		t.Errorf("payload = %s, %v", payload, err)
	}
}

// watch opens a subscription that the test's end cancels.
func watch(t *testing.T, path, after string) (<-chan Update, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	updates, err := Watch(ctx, path, after)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		for range updates {
		}
	})
	return updates, cancel
}

func next(t *testing.T, updates <-chan Update) Update {
	t.Helper()
	select {
	case u, ok := <-updates:
		if !ok {
			t.Fatal("the channel closed")
		}
		return u
	case <-time.After(10 * time.Second):
		t.Fatal("no update")
	}
	return Update{}
}

// want receives the updates that steps names: a row by its n, a reset as "R".
func want(t *testing.T, updates <-chan Update, steps string) string {
	t.Helper()
	id := ""
	for i, step := range strings.Fields(steps) {
		u := next(t, updates)
		got := "R"
		if !u.Reset {
			got, _ = u.Event.Key("n")
		}
		if got != step || u.ID == "" || u.Reset != (u.Event == nil) {
			t.Fatalf("update %d of %q = %q (%+v)", i, steps, got, u)
		}
		id = u.ID
	}
	return id
}

func quiet(t *testing.T, updates <-chan Update) {
	t.Helper()
	select {
	case u, ok := <-updates:
		t.Fatalf("unexpected update: %+v, %v", u, ok)
	case <-time.After(3 * pollInterval):
	}
}

func TestWatchReplaysThenFollows(t *testing.T) {
	path := writeLog(t, "{\"n\":1}\nnot json\n\n{\"n\":2}\n")
	updates, _ := watch(t, path, "")
	want(t, updates, "1 2")
	addText(t, path, "{\"n\":3}\n")
	want(t, updates, "3")
	if err := Append(context.Background(), path, Event{"event": "qa", "n": 4}); err != nil {
		t.Fatal(err)
	}
	want(t, updates, "4")
	quiet(t, updates)
}

func TestWatchHoldsBackHalfARow(t *testing.T) {
	path := writeLog(t, "{\"n\":1}\n{\"n\"")
	updates, _ := watch(t, path, "")
	want(t, updates, "1")
	quiet(t, updates)
	addText(t, path, ":2}") // a whole object, but not yet a whole line
	quiet(t, updates)
	addText(t, path, "\n{\"n\":3}\n")
	want(t, updates, "2 3")
}

func TestWatchWaitsForTheLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "talos", "events.jsonl")
	updates, _ := watch(t, path, "")
	quiet(t, updates)
	if err := Append(context.Background(), path, Event{"event": "qa", "n": 1}); err != nil {
		t.Fatal(err)
	}
	want(t, updates, "1")
}

func TestWatchResumes(t *testing.T) {
	path := writeLog(t, "{\"n\":1}\n{\"n\":2}\n")
	first, cancel := watch(t, path, "")
	id := want(t, first, "1")
	cancel()
	addText(t, path, "{\"n\":3}\n")
	updates, _ := watch(t, path, id)
	last := want(t, updates, "2 3")

	events, _, snapshot, err := Snapshot(path)
	if err != nil || len(events) != 3 || snapshot != last {
		t.Fatalf("Snapshot = %d events, %q, %v; want 3 and %q", len(events), snapshot, err, last)
	}
	addText(t, path, "{\"n\":4}")
	events, _, held, err := Snapshot(path)
	if err != nil || len(events) != 3 || held != last {
		t.Fatalf("a snapshot must leave the unfinished row to Watch: %d events, %q, %v", len(events), held, err)
	}
	addText(t, path, "\n")
	updates, _ = watch(t, path, snapshot)
	want(t, updates, "4")

	_, _, start, err := Snapshot(filepath.Join(t.TempDir(), "none"))
	if err != nil {
		t.Fatal(err)
	}
	updates, _ = watch(t, path, start)
	want(t, updates, "1 2 3 4")

	digestOnly := last[strings.Index(last, "-"):]
	for _, unknown := range []string{"x", "-1-0", "8", "7" + digestOnly, "999999" + digestOnly, "8-" + strings.Repeat("0", 32)} {
		updates, stop := watch(t, path, unknown)
		want(t, updates, "R 1 2 3 4")
		stop()
	}
}

func TestWatchNoticesTruncation(t *testing.T) {
	path := writeLog(t, "{\"n\":1}\n{\"n\":2}\n")
	updates, _ := watch(t, path, "")
	want(t, updates, "1 2")
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	want(t, updates, "R")
	addText(t, path, "{\"n\":3}\n")
	want(t, updates, "3")
	// Rewritten in place past the old end, with the same last row.
	overwrite(t, path, "{\"n\":7}\n{\"n\":8}\n{\"n\":3}\n")
	want(t, updates, "R 7 8 3")
	// Rewritten in place with the same size.
	overwrite(t, path, "{\"n\":7}\n{\"n\":9}\n{\"n\":3}\n")
	want(t, updates, "R 7 9 3")
	quiet(t, updates)
}

func TestWatchFollowsRotation(t *testing.T) {
	path := writeLog(t, "{\"n\":1}\n")
	updates, _ := watch(t, path, "")
	old := want(t, updates, "1")
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	addText(t, path+".1", "{\"n\":2}\n") // a writer that still had it open
	overwrite(t, path, "{\"n\":3}\n")
	// The rename can be noticed before or after the old file's last row.
	if u := next(t, updates); u.Event != nil {
		if n, _ := u.Event.Key("n"); n != "2" {
			t.Fatalf("n = %s, want the old file's last row", n)
		}
		want(t, updates, "R 3")
	} else if u.Reset {
		want(t, updates, "3")
	}
	again, _ := watch(t, path, old)
	want(t, again, "R 3")

	// A copy put in place of the log is the same log.
	overwrite(t, path+".new", "{\"n\":3}\n{\"n\":4}\n")
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	want(t, updates, "4")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	want(t, updates, "R")
	quiet(t, updates)
}

func TestWatchRefusesAnUntrustedLog(t *testing.T) {
	path := writeLog(t, "{\"n\":1}\n")
	updates, _ := watch(t, path, "")
	id := want(t, updates, "1")
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".1", path); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(10 * time.Second)
	for closed := false; !closed; {
		select {
		case u, ok := <-updates:
			if ok && !u.Reset {
				t.Fatalf("a row through a link: %+v", u)
			}
			closed = !ok
		case <-deadline:
			t.Fatal("the channel must close")
		}
	}
	if _, err := Watch(context.Background(), path, id); !errors.Is(err, ErrUntrustedPath) {
		t.Errorf("watching again: %v, want ErrUntrustedPath", err)
	}
	if len(subscribers) != 0 {
		t.Errorf("%d subscriptions are still held", len(subscribers))
	}
}

func TestWatchSlowSubscriberAndCancel(t *testing.T) {
	const rows = 10 * updateBuffer
	var text strings.Builder
	var all []string
	for i := 0; i < rows; i++ {
		fmt.Fprintf(&text, "{\"n\":%d}\n", i)
		all = append(all, fmt.Sprint(i))
	}
	path := writeLog(t, text.String())
	slow, _ := watch(t, path, "")
	time.Sleep(2 * pollInterval)
	if len(slow) != updateBuffer {
		t.Errorf("%d updates are queued, want the bound of %d", len(slow), updateBuffer)
	}
	want(t, slow, strings.Join(all, " "))

	stuck, cancel := watch(t, path, "")
	want(t, stuck, "0")
	cancel()
	left := 0
	for range stuck { // ends only when the goroutine has let go
		left++
	}
	if left > updateBuffer+1 {
		t.Errorf("%d updates after the cancel", left)
	}
	if _, err := Watch(canceled(), path, ""); !errors.Is(err, context.Canceled) {
		t.Errorf("a context that has ended: %v", err)
	}
}

func canceled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func TestWatchBoundsSubscribers(t *testing.T) {
	path := writeLog(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var open []<-chan Update
	for i := 0; i < MaxSubscribers; i++ {
		updates, err := Watch(ctx, path, "")
		if err != nil {
			t.Fatalf("subscriber %d: %v", i, err)
		}
		open = append(open, updates)
	}
	if _, err := Watch(ctx, path, ""); !errors.Is(err, ErrTooManySubscribers) {
		t.Errorf("one subscriber too many: %v", err)
	}
	cancel()
	for _, updates := range open {
		for range updates {
		}
	}
	updates, _ := watch(t, path, "")
	quiet(t, updates)
}

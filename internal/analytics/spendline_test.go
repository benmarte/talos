package analytics

import (
	"strings"
	"testing"
	"time"
)

// The pilot's #25: each stage's usage row and its usage-less verdict are one
// run, a developer's first run is the PR's, and the docs gate's automatic
// skip is no run. A docs row without the marker still counts as unrecorded.
func TestCostLineCountsRunsNotRows(t *testing.T) {
	val := []Event{
		ev("2026-12-29T04:02:27Z", "stage_start", "orchestrator", 25, 0, Event{"stage": "validator", "dispatch_id": "v1"}),
		ev("2026-12-29T04:02:48Z", "stage_complete", "validator", 25, 0, Event{"tokens": 20650, "cache_read_tokens": 201182, "cache_write_tokens": 18815, "dispatch_id": "v1"}),
		ev("2026-12-29T04:02:49Z", "validator", "validator", 25, 0, Event{"verdict": "CONFIRMED", "tokens": nil, "dispatch_id": "v1"}),
	}
	dev := []Event{
		ev("2026-12-29T04:02:57Z", "stage_start", "orchestrator", 25, 0, Event{"stage": "developer", "dispatch_id": "d1"}),
		ev("2026-12-29T04:04:46Z", "stage_complete", "developer", 25, 0, Event{"tokens": 45067, "cache_read_tokens": 1177119, "cache_write_tokens": 35096, "dispatch_id": "d1"}),
		ev("2026-12-29T04:04:47Z", "developer", "developer", 25, 34, Event{"verdict": "PR_OPENED", "tokens": nil, "dispatch_id": "d1"}),
		ev("2026-12-29T04:04:48Z", "pr-opened", "orchestrator", 25, 34, nil),
	}
	skip := ev("2026-12-29T04:05:11Z", "docs", "docs", 25, 34, Event{"automatic": true, "model": nil, "runner": nil, "tokens": nil, "tool_uses": nil, "duration_s": nil})
	legacy := ev("2026-12-29T04:05:11Z", "docs", "docs", 25, 34, Event{"model": "claude-haiku-5-5", "runner": "claude", "tokens": nil})

	afterVal := CostLine(Log{Events: val}, "25", "", "")
	if !strings.HasPrefix(afterVal, "talos: #25 validator done — 21k tokens · issue total 21k (val 21k)") || strings.Contains(afterVal, "unrecorded") {
		t.Errorf("after the validator: %q", afterVal)
	}
	all := append(append(append([]Event{}, val...), dev...), skip)
	if got := CostLine(Log{Events: all}, "25", "34", ""); !strings.HasPrefix(got, "talos: #34 developer done — 45k tokens · PR total 45k (dev 45k)") || strings.Contains(got, "unrecorded") {
		t.Errorf("the PR after the docs skip: %q", got)
	}
	if got := CostLine(Log{Events: all}, "25", "", ""); !strings.Contains(got, "issue total 66k (dev 45k, val 21k)") || strings.Contains(got, "unrecorded") {
		t.Errorf("the issue after the docs skip: %q", got)
	}
	report := Cost(Log{Events: all}, CostFilter{Issue: "25"})
	// Events counts the orchestrator's pr-opened row too; it is never unrecorded.
	equal(t, "rows and unrecorded with the skip", []int{report.Total.Events, report.Total.Unrecorded}, []int{3, 0})

	unmarked := append(append(append([]Event{}, val...), dev...), legacy)
	if got := CostLine(Log{Events: unmarked}, "25", "", ""); !strings.Contains(got, "docs done — tokens unrecorded") || !strings.Contains(got, "(+1 unrecorded)") {
		t.Errorf("an unmarked docs row must stay unrecorded: %q", got)
	}
	report = Cost(Log{Events: unmarked}, CostFilter{Issue: "25"})
	equal(t, "rows and unrecorded without the marker", []int{report.Total.Events, report.Total.Unrecorded}, []int{4, 1})
}

// A developer's first run is the PR's only when its verdict names that PR,
// however the rows of other roles fall between them.
func TestCostLineAttributesAFirstRunToItsPR(t *testing.T) {
	done := ev("2026-12-29T04:04:46Z", "stage_complete", "developer", 25, 0, Event{"tokens": 45067, "dispatch_id": "d1"})
	qa := ev("2026-12-29T04:04:46Z", "qa", "qa", 25, 34, Event{"tokens": 700})
	mine := ev("2026-12-29T04:04:47Z", "developer", "developer", 25, 34, Event{"tokens": nil, "dispatch_id": "d1"})
	other := ev("2026-12-29T04:04:47Z", "developer", "developer", 25, 35, Event{"tokens": nil, "dispatch_id": "d1"})
	if got := CostLine(Log{Events: []Event{done, qa, mine}}, "25", "34", ""); !strings.Contains(got, "PR total 46k (dev 45k, qa 700)") || strings.Contains(got, "unrecorded ·") {
		t.Errorf("interleaved: %q", got)
	}
	if got := CostLine(Log{Events: []Event{done, qa, other}}, "25", "34", ""); !strings.Contains(got, "PR total 700 (qa 700)") {
		t.Errorf("another PR's run counted: %q", got)
	}
	// A completion still waiting at the end belongs to no PR yet.
	if got := CostLine(Log{Events: []Event{done}}, "25", "34", ""); got != "" {
		t.Errorf("an unattributed run: %q", got)
	}
}

// The quality report charges a docs skip to no stage.
func TestQualityChargesNoAutomaticSkip(t *testing.T) {
	at := "2026-12-29T04:05:11Z"
	skip := ev(at, "docs", "docs", 25, 34, Event{"automatic": true, "model": nil, "runner": nil, "tokens": nil, "tool_uses": nil, "duration_s": nil})
	legacy := ev(at, "docs", "docs", 25, 34, Event{"tokens": nil})
	start, end := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	report, _, _ := Quality(Log{Events: []Event{skip}}, "acme/widget", start, end)
	if row := report.Stages["docs"]; row != nil && (row.Spend.Events != 0 || row.Spend.Unrecorded != 0) {
		t.Errorf("charged the skip: %+v", row.Spend)
	}
	report, _, _ = Quality(Log{Events: []Event{legacy}}, "acme/widget", start, end)
	if row := report.Stages["docs"]; row == nil || row.Spend.Unrecorded != 1 {
		t.Errorf("an unmarked docs row must stay an unrecorded launch: %+v", row)
	}
}

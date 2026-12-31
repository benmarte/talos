package events

import (
	"encoding/json"
	"testing"
)

// Ported from tests/test-run-end-event.sh AC1-AC2: a run_end is the stop line
// parsed into fields. Words the line lacks are null; detail= lands in detail;
// the line is kept as printed; the run's own issue is used unless the line
// names another, which wins.
func TestRetiredJ_RunEndFieldsFromTheStopLine(t *testing.T) {
	e, err := RunEnd("stop reason=iterations-exhausted max=2", nil, "", Identity{}, testTime)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{
		"event": "run_end", "role": "orchestrator", "reason": "iterations-exhausted",
		"verdict": nil, "detail": nil, "pr": nil, "stage": nil,
		"line": "stop reason=iterations-exhausted max=2",
	} {
		if e[key] != want {
			t.Errorf("no verdict, detail or pr: %s = %v, want %v", key, e[key], want)
		}
	}
	if ts, _ := e.Text("ts"); ts != "2026-06-15T12:00:00Z" {
		t.Errorf("ts %q is not a UTC ISO-8601 stamp", ts)
	}

	e, err = RunEnd("stop verdict=block reason=spec-unusable detail=id-collision", nil, "", Identity{}, testTime)
	if err != nil || e["detail"] != "id-collision" {
		t.Errorf("detail=id-collision: %v, %v", e["detail"], err)
	}

	e, err = RunEnd("stop reason=iterations-exhausted max=2", Count(9), "acme/widget", Identity{}, testTime)
	if err != nil || e["issue"] != json.Number("9") || e["repo"] != "acme/widget" {
		t.Errorf("no issue= in the line: issue %v, repo %v, %v; want the run's 9", e["issue"], e["repo"], err)
	}
	e, err = RunEnd("stop verdict=block reason=qa-fail issue=4", Count(9), "", Identity{}, testTime)
	if err != nil || e["issue"] != json.Number("4") {
		t.Errorf("issue=4 in the line: issue %v, %v; want 4 over the run's 9", e["issue"], err)
	}
}

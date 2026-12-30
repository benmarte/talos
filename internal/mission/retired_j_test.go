package mission

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// jFacts reads the records of a checkout whose events log holds rows, each
// with its age before now.
func jFacts(t *testing.T, rows ...string) Facts {
	t.Helper()
	o := fixture(t)
	put(t, filepath.Join(o.State, "events.jsonl"), strings.Join(rows, "\n")+"\n")
	return Records(o.Root, nil, o.Now)
}

func jAt(ago time.Duration) string {
	return time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC).Add(-ago).Format(time.RFC3339)
}

// test-project-map-stalled.sh (#888) and test-project-map-running.sh (#881):
// an open stage start is running only while it is younger than its role's
// stage timeout (developer 6 h, other roles 2 h by default); a stage that
// finished is not running; and a role event whose summary starts BLOCKED:
// with no verdict is stuck, waiting for the owner, not in flight.
func TestRetiredJ_OpenStageStartsAreRunningOnlyUntilTheirTimeout(t *testing.T) {
	inFlight := func(f Facts, n int) bool { return slices.Contains(f.InFlight, n) }

	young := jFacts(t, `{"ts":"`+jAt(10*time.Minute)+`","event":"stage_start","stage":"qa","issue":4}`)
	if !inFlight(young, 4) || young.Places[4] != "qa" {
		t.Errorf("a young qa start: in flight %v, place %q", young.InFlight, young.Places[4])
	}
	old := jFacts(t, `{"ts":"`+jAt(3*time.Hour)+`","event":"stage_start","stage":"qa","issue":4}`)
	if old.Places[4] == "qa" {
		t.Errorf("a qa start past its 2 h timeout still runs: place %q", old.Places[4])
	}
	developer := jFacts(t, `{"ts":"`+jAt(3*time.Hour)+`","event":"stage_start","stage":"developer","issue":4}`)
	if !inFlight(developer, 4) || developer.Places[4] != "developer" {
		t.Errorf("a developer start inside its 6 h timeout: in flight %v, place %q", developer.InFlight, developer.Places[4])
	}

	// A collect from before the stage that does not list the issue: once the
	// stage has finished nothing keeps it in flight.
	o := fixture(t)
	put(t, filepath.Join(o.State, "state.json"), `{"collect_ts":"`+jAt(40*time.Minute)+`","collect":{"prs":[]}}`)
	finishedRows := `{"ts":"` + jAt(30*time.Minute) + `","event":"stage_start","stage":"pm","issue":5}` + "\n" +
		`{"ts":"` + jAt(20*time.Minute) + `","event":"stage_complete","role":"pm","issue":5}` + "\n" +
		`{"ts":"` + jAt(20*time.Minute) + `","event":"pm","role":"pm","issue":5,"summary":"posted the spec"}` + "\n"
	put(t, filepath.Join(o.State, "events.jsonl"), finishedRows)
	if finished := Records(o.Root, nil, o.Now); inFlight(finished, 5) {
		t.Errorf("a finished stage the collect does not list is in flight: %v", finished.InFlight)
	}
	// The control: the same stage still open is in flight.
	put(t, filepath.Join(o.State, "events.jsonl"), `{"ts":"`+jAt(30*time.Minute)+`","event":"stage_start","stage":"pm","issue":5}`+"\n")
	if open := Records(o.Root, nil, o.Now); !inFlight(open, 5) || open.Places[5] != "pm" {
		t.Errorf("an open pm start newer than the collect: %v %q", open.InFlight, open.Places[5])
	}

	blocked := jFacts(t,
		`{"ts":"`+jAt(30*time.Minute)+`","event":"stage_start","stage":"planner","issue":6}`,
		`{"ts":"`+jAt(20*time.Minute)+`","event":"planner","role":"planner","issue":6,"summary":"BLOCKED: the epic needs a decision\nmore"}`)
	if inFlight(blocked, 6) {
		t.Errorf("a summary-only BLOCKED is in flight: %v", blocked.InFlight)
	}
	o = fixture(t)
	put(t, filepath.Join(o.State, "events.jsonl"),
		`{"ts":"`+jAt(30*time.Minute)+`","event":"stage_start","stage":"planner","issue":6}`+"\n"+
			`{"ts":"`+jAt(20*time.Minute)+`","event":"planner","role":"planner","issue":6,"summary":"BLOCKED: the epic needs a decision\nmore"}`+"\n")
	if page := Build(t.Context(), o).Dashboard(); !strings.Contains(page, "the epic needs a decision") {
		t.Errorf("the stuck issue's reason is not on the page")
	}
}

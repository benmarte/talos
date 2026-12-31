package events_test

// Regressions for places where the package and Talos v0.29.0 disagree. Every
// expected value is what the v0.29.0 source does, derived by reading it; none
// of it is run here.

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/events"
)

func parityRows(t *testing.T, lines ...string) []events.Event {
	t.Helper()
	out := make([]events.Event, 0, len(lines))
	for _, line := range lines {
		e, ok := events.ParseRow([]byte(line))
		if !ok {
			t.Fatalf("row does not parse: %s", line)
		}
		out = append(out, e)
	}
	return out
}

// pipeline-events.sh replay checks the repository under `if rec.get("repo"):`,
// so a falsy value names no repository.
func TestParityReplayIgnoresFalsyRepo(t *testing.T) {
	for _, repo := range []string{`false`, `0`, `[]`, `{}`} {
		rows := parityRows(t,
			`{"event":"stage_complete","run_id":"r","dispatch_id":"1","role":"qa","issue":1,"verdict":"PASS","repo":"acme/widget"}`,
			`{"event":"qa","run_id":"r","dispatch_id":"1","role":"qa","issue":1,"verdict":"PASS","repo":`+repo+`}`,
		)
		report, err := events.Dispatches(rows, 0, "r", "")
		if err != nil {
			t.Errorf("repo %s: %v, want the dispatch", repo, err)
			continue
		}
		if len(report.Dispatches) != 1 || report.Coverage.InvalidDispatches != 0 {
			t.Errorf("repo %s: %d dispatches, coverage %+v", repo, len(report.Dispatches), report.Coverage)
		}
	}
}

// v0.29.0 reads NaN as a float, not as None: it is a present, invalid PR or
// verdict, and replay quarantines the dispatch.
func TestParityReplayQuarantinesNonFiniteIdentity(t *testing.T) {
	for name, row := range map[string]string{
		"pr":         `{"event":"stage_complete","run_id":"r","dispatch_id":"1","role":"developer","issue":1,"pr":NaN,"verdict":"PASS"}`,
		"input_sha":  `{"event":"stage_complete","run_id":"r","dispatch_id":"1","role":"qa","issue":1,"input_sha":NaN,"verdict":"PASS"}`,
		"pm verdict": `{"event":"pm","run_id":"r","dispatch_id":"1","role":"pm","issue":1,"verdict":NaN}`,
	} {
		report, err := events.Dispatches(parityRows(t, row), 0, "r", "")
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(report.Dispatches) != 0 || report.Coverage.InvalidDispatches != 1 {
			t.Errorf("%s: %d dispatches, %d invalid; want 0 and 1",
				name, len(report.Dispatches), report.Coverage.InvalidDispatches)
		}
	}
}

// The reference's \s is Unicode whitespace. A wait for checks written with any
// of it is neither a review nor a defect.
func TestParityCIPendingUnicodeSpace(t *testing.T) {
	for _, space := range []string{`\u00a0`, `\u2003`, `\u000b`} {
		rows := parityRows(t,
			`{"event":"qa","run_id":"r","dispatch_id":"1","role":"qa","issue":1,"verdict":"FAIL","summary":"FAIL:`+space+`ci-pending"}`,
		)
		if got := events.Retro(rows, 0, events.RetroOptions{}).Gates["qa"].Reviews.Value; got != nil {
			t.Errorf("space %s: %v QA reviews, want unrecorded", space, *got)
		}
		report, err := events.Dispatches(rows, 0, "r", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(report.Dispatches) != 1 || report.Dispatches[0].Wait == nil {
			t.Errorf("space %s: the dispatch is not marked as waiting", space)
		}
	}
}

// retro rounds with Python's round(), which takes an exact tie to the even
// digit: 1 fix round over 32 merged PRs is 0.0312.
func TestParityRetroRoundsTiesToEven(t *testing.T) {
	var lines []string
	for pr := 1; pr <= 32; pr++ {
		lines = append(lines,
			fmt.Sprintf(`{"event":"developer","role":"developer","issue":%d,"pr":%d}`, pr, pr),
			fmt.Sprintf(`{"event":"merged","role":"orchestrator","issue":%d,"pr":%d}`, pr, pr))
	}
	lines = append(lines, `{"event":"developer","role":"developer","issue":1,"pr":1}`)
	got := events.Retro(parityRows(t, lines...), 0, events.RetroOptions{}).FixRoundsPerMergedPR.Value
	if got == nil || *got != 0.0312 {
		if got == nil {
			t.Fatal("fix rounds are unrecorded, want 0.0312")
		}
		t.Errorf("fix rounds per merged PR = %v, want 0.0312", *got)
	}
}

// replay --json of a dispatch that declares an effect always has effect_state
// (null without a receipt) and effect_uncertain (false once applied).
func TestParityReplayJSONKeepsEffectKeys(t *testing.T) {
	at := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	id := events.Identity{
		RunID: "r", DispatchID: "1", InputSHA: strings.Repeat("a", 40),
		ResultContext: strings.Repeat("b", 40) + ":spec-" + strings.Repeat("c", 16) + ":" +
			strings.Repeat("d", 64) + ":" + strings.Repeat("e", 64),
		ResultDigest: strings.Repeat("f", 64), Effect: "findings",
	}
	decision := events.PostStage(events.Stage{
		Event: "reviewer", Role: "reviewer", Issue: events.Count(8), PR: events.Count(9), Verdict: "CHANGES",
	}, id, at)
	receipt := func(state string) events.Event {
		e, err := events.StageEffect("reviewer", 8, 9, state, id, at)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	for _, tc := range []struct {
		name      string
		rows      []events.Event
		state     string // as JSON
		uncertain string
	}{
		{"no receipt", []events.Event{decision}, `null`, `true`},
		{"applied", []events.Event{receipt("started"), receipt("applied"), decision}, `"applied"`, `false`},
	} {
		report, err := events.Dispatches(tc.rows, 0, "r", "1")
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Dispatches []map[string]json.RawMessage `json:"dispatches"`
		}
		if err := json.Unmarshal(data, &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Dispatches) != 1 {
			t.Fatalf("%s: %d dispatches", tc.name, len(out.Dispatches))
		}
		for key, want := range map[string]string{"effect_state": tc.state, "effect_uncertain": tc.uncertain} {
			if got, ok := out.Dispatches[0][key]; !ok || string(got) != want {
				t.Errorf("%s: %s = %q (present %v), want %s", tc.name, key, got, ok, want)
			}
		}
	}
}

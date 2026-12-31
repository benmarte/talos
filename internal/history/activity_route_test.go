package history

import (
	"encoding/json"
	"strings"
	"testing"
)

func routeRun(t *testing.T) *Activity {
	return buildActivity(actRun, stage(t, actRun,
		`{"event":"stage_start","role":"orchestrator","stage":"developer","issue":7,"dispatch_id":"4711-1"}`,
		`{"event":"stage_attempt","role":"developer","issue":7,"dispatch_id":"4711-1","attempt_index":1,"verdict":"FAIL","runner":"claude","model":"opus","provider":"bedrock","route_source":"env","model_source":"configured","reported_model":"claude-opus-x","reported_models":3,"tokens":10}`,
		`{"event":"stage_complete","role":"developer","issue":7,"dispatch_id":"4711-1","attempt_index":2,"verdict":"PASS","runner":"codex","model":"gpt-x","provider":"openai","route_source":"default","model_source":"reported","tokens":20}`,
		`{"event":"developer","role":"developer","issue":7,"dispatch_id":"4711-1","verdict":"PR_OPENED","tokens":20}`,
		`{"event":"stage_start","role":"orchestrator","stage":"qa","issue":7,"dispatch_id":"4711-2"}`,
		`{"event":"stage_complete","role":"qa","issue":7,"dispatch_id":"4711-2","verdict":"PASS","runner":"claude","model":"sonnet","provider":"unknown","route_source":"default","tokens":3}`,
		`{"event":"stage_start","role":"orchestrator","stage":"reviewer","issue":7,"dispatch_id":"4711-3"}`,
		`{"event":"stage_complete","role":"reviewer","issue":7,"dispatch_id":"4711-3","verdict":"PASS","runner":"claude","model":"old","pool":"plan","tokens":3}`,
		`{"event":"stage_start","role":"orchestrator","stage":"security","issue":7,"dispatch_id":"4711-4"}`,
		`{"event":"stage_complete","role":"security","issue":7,"dispatch_id":"4711-4","verdict":"PASS","runner":"codex","model":"older","tokens":3}`,
		`{"event":"stage_start","role":"orchestrator","stage":"adversarial","issue":7,"dispatch_id":"4711-5"}`,
		`{"event":"stage_complete","role":"adversarial","issue":7,"dispatch_id":"4711-5","verdict":"PASS","runner":"claude","model":"x","provider":"https://gw.example/v1","route_source":"eu-west-9","model_source":"guess","tokens":3}`), 7, false)
}

func TestActivityShowsTheRecordedProviderOfEachLaunch(t *testing.T) {
	a := routeRun(t)
	if len(a.Attempts) != 6 {
		t.Fatalf("%d rows\n%s", len(a.Attempts), lines(a))
	}
	got := func(x Attempt) string { return str(x.Provider) + "/" + str(x.RouteSource) + "/" + str(x.ModelSource) }
	// A retry keeps its own provider and model origin; unknown is recorded, not
	// absent; a legacy launch names no provider, even a claude one with a pool;
	// words outside the closed set name nothing.
	for i, want := range []string{
		"bedrock/env/configured", "openai/default/reported", "unknown/default/-", "-/-/-", "-/-/-", "-/-/-",
	} {
		if g := got(a.Attempts[i]); g != want {
			t.Errorf("row %d (%s): got %s, want %s", i, line(a.Attempts[i]), g, want)
		}
	}
	raw, _ := json.Marshal(a)
	for _, leak := range []string{"gw.example", "eu-west-9", "guess"} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("%q reached the page data", leak)
		}
	}
}

func TestActivityKeepsTheReportedModelBesideTheConfiguredOne(t *testing.T) {
	a := routeRun(t)
	first, second := a.Attempts[0], a.Attempts[1]
	if str(first.Reported) != "claude-opus-x" || first.Models == nil || *first.Models != 3 {
		t.Errorf("first launch: reported %s of %v", str(first.Reported), first.Models)
	}
	if first.Model == nil || *first.Model != "opus" {
		t.Errorf("the configured model was replaced: %s", str(first.Model))
	}
	if second.Reported != nil || second.Models != nil {
		t.Errorf("a launch that recorded no other model shows one: %s", str(second.Reported))
	}
}

func TestActivityNamesTheRoleEachLaunchRecorded(t *testing.T) {
	a := routeRun(t)
	var got []string
	for _, x := range a.Attempts {
		got = append(got, x.Step+"/"+x.Role)
	}
	// A retry keeps its dispatch's role; adversarial is never shown as reviewer.
	want := "Build/developer Build/developer QA/qa Review/reviewer Security/security Adversarial/adversarial"
	if strings.Join(got, " ") != want {
		t.Errorf("got %s\nwant %s", strings.Join(got, " "), want)
	}
}

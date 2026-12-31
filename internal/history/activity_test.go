package history

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/events"
)

const actRun = "4711-20261227T101200Z"

// stage makes the events of one run from JSON bodies, as the journal keeps them.
func stage(t *testing.T, runID string, bodies ...string) []events.Event {
	t.Helper()
	var out []events.Event
	for _, body := range bodies {
		e, ok := events.ParseRow([]byte(fmt.Sprintf(`{"run_id":%q,`, runID) + body[1:]))
		if !ok {
			t.Fatalf("not a row: %s", body)
		}
		out = append(out, activityEvent(e))
	}
	return out
}

func val(p *int64) string {
	if p == nil {
		return "-"
	}
	return fmt.Sprint(*p)
}

func str(p *string) string {
	if p == nil {
		return "-"
	}
	return *p
}

// line is a row of the table as one comparable text.
func line(a Attempt) string {
	return fmt.Sprintf("%s|%d|%d|%s|%s|%s|tok=%s|%s", a.Step, a.Dispatch, a.Launch, str(a.Runner), str(a.Model), val(a.Seconds), val(a.Tokens), a.Result)
}

func lines(a *Activity) string {
	var out []string
	for _, x := range a.Attempts {
		out = append(out, line(x))
	}
	return strings.Join(out, "\n")
}

// A run with a retry, a runner that changes, a fix round, a recorded zero and a
// launch that recorded nothing.
func retryRun(t *testing.T) []events.Event {
	return stage(t, actRun,
		`{"event":"stage_start","role":"orchestrator","stage":"developer","issue":7,"dispatch_id":"4711-1"}`,
		`{"event":"stage_attempt","role":"developer","issue":7,"dispatch_id":"4711-1","attempt_index":1,"verdict":"FAIL","runner":"claude","model":"claude-a","tokens":10,"input_tokens":4,"output_tokens":6}`,
		`{"event":"stage_complete","role":"developer","issue":7,"dispatch_id":"4711-1","attempt_index":2,"verdict":"PASS","runner":"codex","model":"gpt-x","duration_s":30,"tokens":20,"tool_uses":3,"input_tokens":5,"output_tokens":9,"cache_write_tokens":6,"cache_read_tokens":0}`,
		`{"event":"developer","role":"developer","issue":7,"pr":5,"dispatch_id":"4711-1","verdict":"PR_OPENED","tokens":20,"tool_uses":3,"input_tokens":5,"output_tokens":9,"cache_write_tokens":6,"cache_read_tokens":0}`,
		`{"event":"stage_start","role":"orchestrator","stage":"qa","issue":7,"pr":5,"dispatch_id":"4711-2"}`,
		`{"event":"stage_complete","role":"qa","issue":7,"pr":5,"dispatch_id":"4711-2","verdict":"PASS","runner":"claude","duration_s":12,"tokens":0,"input_tokens":0}`,
		`{"event":"qa","role":"qa","issue":7,"pr":5,"dispatch_id":"4711-2","verdict":"FAIL","tokens":0,"input_tokens":0}`,
		`{"event":"stage_start","role":"orchestrator","stage":"developer","issue":7,"pr":5,"dispatch_id":"4711-3"}`,
		`{"event":"stage_complete","role":"developer","issue":7,"pr":5,"dispatch_id":"4711-3","verdict":"PASS","runner":"claude","model":"claude-b"}`,
		`{"event":"developer","role":"developer","issue":7,"pr":5,"dispatch_id":"4711-3","verdict":"PR_OPENED"}`)
}

func TestActivityHasOneRowPerLaunchWithRetriesAndFixRounds(t *testing.T) {
	a := buildActivity(actRun, retryRun(t), 7, false)
	want := strings.Join([]string{
		"Build|1|1|claude|claude-a|-|tok=10|Launch failed, retried",
		"Build|1|2|codex|gpt-x|30|tok=20|Changes delivered to the pull request",
		"QA|2|0|claude|-|12|tok=0|QA found problems",
		"Fix|3|0|claude|claude-b|-|tok=-|Changes delivered to the pull request",
	}, "\n")
	if got := lines(a); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if a.Attempts[3].Round != 1 || a.Attempts[0].Round != 0 || a.Attempts[1].Round != 0 {
		t.Errorf("fix rounds %+v", a.Attempts)
	}
	if a.Attempts[1].Provider != nil || a.Attempts[1].Effort != nil || a.Attempts[1].Pool != nil {
		t.Errorf("an unrecorded provider, effort or pool was invented: %+v", a.Attempts[1])
	}
}

func TestActivityKeepsAZeroAndAMissingFigureApart(t *testing.T) {
	a := buildActivity(actRun, retryRun(t), 7, false)
	qa, fix := a.Attempts[2], a.Attempts[3]
	if qa.Tokens == nil || *qa.Tokens != 0 || qa.Input == nil || *qa.Input != 0 {
		t.Errorf("a recorded 0 must stay 0: %+v", qa)
	}
	if qa.ToolUses != nil || qa.Output != nil || qa.CacheRead != nil || qa.Model != nil {
		t.Errorf("what is not recorded must stay nil: %+v", qa)
	}
	if fix.Tokens != nil || fix.Input != nil {
		t.Errorf("a launch without usage must have none: %+v", fix)
	}
	if got := a.Attempts[1]; got.CacheRead == nil || *got.CacheRead != 0 || got.CacheWrite == nil || *got.CacheWrite != 6 {
		t.Errorf("cache figures %+v", got)
	}
	raw, _ := json.Marshal(qa)
	for _, want := range []string{`"tokens":0`, `"tool_uses":null`, `"model":null`, `"provider":null`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("%s missing in %s", want, raw)
		}
	}
}

func TestActivityTotalsSayWhenTheyArePartial(t *testing.T) {
	a := buildActivity(actRun, retryRun(t), 7, false)
	got := a.Totals
	if got == nil || got.Tokens == nil || *got.Tokens != 30 || got.Recorded != 3 || got.Attempts != 4 || !got.Partial {
		t.Errorf("%+v", got)
	}
	whole := buildActivity(actRun, stage(t, actRun,
		`{"event":"stage_complete","role":"qa","issue":7,"dispatch_id":"4711-9","verdict":"PASS","tokens":5}`,
		`{"event":"stage_complete","role":"reviewer","issue":7,"dispatch_id":"4711-10","verdict":"PASS","tokens":0}`), 7, false)
	if t2 := whole.Totals; t2.Partial || *t2.Tokens != 5 || t2.Recorded != 2 {
		t.Errorf("%+v", t2)
	}
	none := buildActivity(actRun, stage(t, actRun,
		`{"event":"stage_complete","role":"qa","issue":7,"dispatch_id":"4711-9","verdict":"PASS"}`), 7, false)
	if t2 := none.Totals; t2.Tokens != nil || !t2.Partial || t2.Recorded != 0 {
		t.Errorf("no recorded token must not sum to 0: %+v", t2)
	}
	if empty := buildActivity(actRun, nil, 7, false); empty.Totals != nil || len(empty.Attempts) != 0 {
		t.Errorf("%+v", empty)
	}
}

func TestActivityCountsAUsageThatTwoRowsRepeatOnce(t *testing.T) {
	// The runner's stage_complete and the role's own row both carry the figures.
	a := buildActivity(actRun, stage(t, actRun,
		`{"event":"stage_complete","role":"qa","issue":7,"dispatch_id":"4711-1","verdict":"PASS","tokens":100,"tool_uses":2}`,
		`{"event":"qa","role":"qa","issue":7,"dispatch_id":"4711-1","verdict":"PASS","tokens":100,"tool_uses":2}`), 7, false)
	if len(a.Attempts) != 1 || *a.Totals.Tokens != 100 || *a.Attempts[0].Tokens != 100 || *a.Attempts[0].ToolUses != 2 {
		t.Fatalf("%s %+v", lines(a), a.Totals)
	}
	// A row without a dispatch ID is the same stage run, folded by the report.
	old := buildActivity(actRun, stage(t, actRun,
		`{"event":"stage_complete","role":"qa","issue":7,"verdict":"PASS","tokens":100}`,
		`{"event":"qa","role":"qa","issue":7,"verdict":"PASS"}`), 7, false)
	if len(old.Attempts) != 1 || *old.Totals.Tokens != 100 || old.Attempts[0].Result != "QA passed" {
		t.Fatalf("%s %+v", lines(old), old.Totals)
	}
	// Two figures that disagree contradict each other and are not guessed at.
	clash := buildActivity(actRun, stage(t, actRun,
		`{"event":"stage_complete","role":"qa","issue":7,"dispatch_id":"4711-1","verdict":"PASS","tokens":100}`,
		`{"event":"qa","role":"qa","issue":7,"dispatch_id":"4711-1","verdict":"PASS","tokens":900}`), 7, false)
	if len(clash.Attempts) != 0 || !strings.Contains(clash.Note, "contradict") {
		t.Errorf("%s %q", lines(clash), clash.Note)
	}
}

func TestActivityLeavesOutOtherRunsIssuesAndFolds(t *testing.T) {
	sibling := "4711-20261227T090000Z"
	mixed := append(retryRun(t), stage(t, sibling,
		`{"event":"stage_complete","role":"qa","issue":7,"pr":5,"dispatch_id":"4711-2","verdict":"PASS","tokens":777}`,
		`{"event":"stage_complete","role":"qa","issue":7,"dispatch_id":"4711-90","verdict":"PASS","tokens":888}`,
		`{"event":"stage_complete","role":"qa","issue":7,"verdict":"PASS","tokens":666}`)...)
	mixed = append(mixed, stage(t, actRun,
		`{"event":"stage_complete","role":"qa","issue":8,"dispatch_id":"4711-91","verdict":"PASS","tokens":999}`,
		`{"event":"stage_complete","role":"qa","issue":8,"verdict":"PASS","tokens":555}`)...)
	a := buildActivity(actRun, mixed, 7, false)
	if got := lines(a); got != lines(buildActivity(actRun, retryRun(t), 7, false)) || len(a.Attempts) != 4 || *a.Totals.Tokens != 30 {
		t.Errorf("another run's or issue's rows came in:\n%s", got)
	}
	// A run over the queue names every issue, and says which is which.
	queue := buildActivity(actRun, mixed, 0, false)
	issues := map[int]bool{}
	for _, x := range queue.Attempts {
		issues[x.Issue] = true
	}
	if !issues[7] || !issues[8] || len(queue.Attempts) != 6 {
		t.Errorf("%s", lines(queue))
	}
	for _, x := range queue.Attempts {
		if x.Tokens != nil && (*x.Tokens == 777 || *x.Tokens == 888) {
			t.Errorf("a sibling run's usage is attributed here: %+v", x)
		}
	}
}

func TestActivityBindsAReattemptToItsOwnDispatch(t *testing.T) {
	a := buildActivity(actRun, stage(t, actRun,
		`{"event":"stage_attempt","role":"developer","issue":7,"dispatch_id":"4711-1","attempt_index":1,"verdict":"FAIL","tokens":10}`,
		`{"event":"stage_attempt","role":"developer","issue":7,"dispatch_id":"4711-1","attempt_index":2,"verdict":"FAIL","tokens":11}`,
		`{"event":"stage_complete","role":"developer","issue":7,"dispatch_id":"4711-1","attempt_index":3,"verdict":"PASS","tokens":12}`,
		`{"event":"stage_complete","role":"developer","issue":7,"dispatch_id":"4711-2","verdict":"PASS","tokens":5}`), 7, false)
	var got []string
	for _, x := range a.Attempts {
		got = append(got, fmt.Sprintf("d%d/l%d=%s", x.Dispatch, x.Launch, val(x.Tokens)))
	}
	if strings.Join(got, " ") != "d1/l1=10 d1/l2=11 d1/l3=12 d2/l0=5" {
		t.Errorf("%v", got)
	}
	if a.Attempts[0].Result != "Launch failed, retried" || a.Attempts[2].Result != "Finished, no verdict recorded" {
		t.Errorf("%s", lines(a))
	}
	// A retry that lost its middle launch has no figure to hand to anyone.
	gap := buildActivity(actRun, stage(t, actRun,
		`{"event":"stage_attempt","role":"developer","issue":7,"dispatch_id":"4711-1","attempt_index":1,"verdict":"FAIL","tokens":10}`,
		`{"event":"stage_complete","role":"developer","issue":7,"dispatch_id":"4711-1","attempt_index":3,"verdict":"PASS","tokens":12}`), 7, false)
	if len(gap.Attempts) != 2 || *gap.Attempts[0].Tokens != 10 || *gap.Attempts[1].Tokens != 12 {
		t.Errorf("%s", lines(gap))
	}
}

func TestActivityRowsWithoutADispatchIDAreShownAsSuch(t *testing.T) {
	a := buildActivity(actRun, stage(t, actRun,
		`{"event":"stage_complete","role":"developer","issue":7,"verdict":"PASS","runner":"claude","model":"claude-a","tokens":40,"duration_s":9}`,
		`{"event":"developer","role":"developer","issue":7,"pr":5,"verdict":"PR_OPENED"}`,
		`{"event":"stage_complete","role":"qa","issue":7,"dispatch_id":"4711-2","verdict":"PASS","tokens":3}`), 7, false)
	if len(a.Attempts) != 2 {
		t.Fatalf("%s", lines(a))
	}
	old, bound := a.Attempts[0], a.Attempts[1]
	if old.Dispatch != 0 || old.Label != "" || bound.Dispatch != 1 || bound.Label == "" {
		t.Errorf("%+v %+v", old, bound)
	}
	if old.Result != "Changes delivered to the pull request" || *old.Tokens != 40 || *old.Seconds != 9 {
		t.Errorf("%+v", old)
	}
	// A row that names a dispatch in a form that cannot be one is not shown.
	bad := buildActivity(actRun, stage(t, actRun,
		`{"event":"stage_complete","role":"qa","issue":7,"dispatch_id":"x/../y","verdict":"PASS","tokens":3}`), 7, false)
	if len(bad.Attempts) != 0 || !strings.Contains(bad.Note, "no usable dispatch ID") {
		t.Errorf("%s %q", lines(bad), bad.Note)
	}
}

func TestActivityShowsNoRawIdentifiersOrLocalNames(t *testing.T) {
	a := buildActivity(actRun, stage(t, actRun,
		`{"event":"stage_complete","role":"qa","issue":7,"dispatch_id":"4711-1730000000-3","verdict":"PASS","runner":"claude","model":"/Users/bob/private/model","tokens":3,"input_sha":"0123456789abcdef0123456789abcdef01234567"}`,
		`{"event":"stage_complete","role":"reviewer","issue":7,"dispatch_id":"4711-1730000000-4","verdict":"PASS","runner":"codex","model":"bob@example.com","pool":"secret","effort":"huge","tokens":3}`), 7, false)
	raw, _ := json.Marshal(a)
	for _, leak := range []string{"4711-1730000000", "/Users/bob", "bob@example.com", "0123456789abcdef", actRun, "secret", "huge"} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("%q leaked into %s", leak, raw)
		}
	}
	if len(a.Attempts) != 2 || len(a.Attempts[0].Label) != 8 || a.Attempts[0].Label == a.Attempts[1].Label || str(a.Attempts[0].Model) != withheld {
		t.Errorf("%+v", a.Attempts)
	}
	if a.Attempts[1].Pool != nil || a.Attempts[1].Effort != nil {
		t.Errorf("only the words that Talos writes are shown: %+v", a.Attempts[1])
	}
}

func TestActivityNeverInfersWhatTheRowDoesNotSay(t *testing.T) {
	a := buildActivity(actRun, stage(t, actRun,
		`{"event":"stage_start","role":"orchestrator","stage":"qa","issue":7,"dispatch_id":"4711-1"}`), 7, false)
	if len(a.Attempts) != 1 {
		t.Fatalf("%s", lines(a))
	}
	x := a.Attempts[0]
	if x.Result != "No end recorded" || x.Runner != nil || x.Model != nil || x.Tokens != nil || x.Seconds != nil || x.Provider != nil {
		t.Errorf("%+v", x)
	}
}

// The index fills Detail from this run's own process only: a sibling run of the
// same issue and another project's log never reach it.
func TestDetailActivityIsBoundToTheRunAndItsProject(t *testing.T) {
	h := newHome(t, "acme/shop", "acme/other")
	h.run(past{id: id(1), slug: "acme/shop", issue: 7, pid: 4711, result: "ok:finished", start: base, last: time.Hour})
	h.run(past{id: id(2), slug: "acme/shop", issue: 7, pid: 4800, result: "ok:finished", start: base.Add(2 * time.Hour), last: time.Hour})
	h.run(past{id: id(3), slug: "acme/other", issue: 7, pid: 4711, result: "ok:finished", start: base, last: time.Hour})
	body := func(tokens int) []string {
		return []string{
			`+1 {"event":"stage_start","role":"orchestrator","stage":"qa","issue":7,"dispatch_id":"1-1"}`,
			fmt.Sprintf(`+9 {"event":"stage_complete","role":"qa","issue":7,"dispatch_id":"1-1","verdict":"PASS","runner":"claude","model":"claude-q","tokens":%d,"duration_s":8}`, tokens),
			`+10 {"event":"qa","role":"qa","issue":7,"dispatch_id":"1-1","verdict":"PASS"}`,
		}
	}
	h.rows("acme/shop", 4711, base.Add(-3*time.Second), base, body(11)...)
	h.rows("acme/shop", 4800, base.Add(2*time.Hour-3*time.Second), base.Add(2*time.Hour), body(22)...)
	h.rows("acme/other", 4711, base.Add(-3*time.Second), base, body(33)...)
	seen := map[string]string{}
	for _, row := range h.list(Query{}).Rows {
		d := h.detail(row.Run)
		if d.Activity == nil || len(d.Activity.Attempts) != 1 {
			t.Fatalf("%s: %+v", row.Project, d.Activity)
		}
		seen[fmt.Sprint(row.Project, row.Started)] = val(d.Activity.Totals.Tokens)
	}
	want := map[string]string{"acme/shop2026-12-26T15:00:00Z": "11", "acme/shop2026-12-26T17:00:00Z": "22", "acme/other2026-12-26T15:00:00Z": "33"}
	if fmt.Sprint(seen) != fmt.Sprint(want) {
		t.Errorf("%v want %v", seen, want)
	}
}

func TestDetailActivityOfARunWithoutRowsSaysSo(t *testing.T) {
	h := newHome(t, "acme/shop")
	h.run(past{id: id(1), slug: "acme/shop", issue: 7, pid: 4711, result: "ok:finished", start: base, last: time.Hour})
	d := h.detail(h.list(Query{}).Rows[0].Run)
	if d.Activity == nil || len(d.Activity.Attempts) != 0 || d.Activity.Totals != nil || d.Activity.Note == "" {
		t.Errorf("%+v", d.Activity)
	}
}

package mission

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/events"
)

// journal is an issue's rows as the run writes them, a minute apart from 11:00:
// "start:<stage>" for a stage_start, "<role>:<VERDICT>" for a verdict row.
func journal(issue int, rows ...string) string {
	var out strings.Builder
	for j, r := range rows {
		ts := time.Date(2026, 12, 7, 11, j, 0, 0, time.UTC).Format(time.RFC3339)
		kind, value, _ := strings.Cut(r, ":")
		if kind == "start" {
			fmt.Fprintf(&out, `{"ts":%q,"event":"stage_start","role":"orchestrator","stage":%q,"issue":%d}`+"\n", ts, value, issue)
		} else {
			fmt.Fprintf(&out, `{"ts":%q,"event":%q,"role":%q,"issue":%d,"verdict":%q}`+"\n", ts, kind, kind, issue, value)
		}
	}
	return out.String()
}

var trackItem = regexp.MustCompile(`<li(?: class="(on|at)"[^>]*)?><i></i><span>(\w+)</span></li>`)

// laneCard draws the one held lane of a project with this config and journal,
// and says its track as "Plan+ Build+ Review@ QA Merge" (+ done, @ current) and
// its percentage.
func laneCard(t *testing.T, config, rows, role string, issue int) (track, pct string) {
	t.Helper()
	o := fixture(t)
	if config != "" {
		put(t, filepath.Join(o.Root, "talos.pipeline.json"), config)
	}
	put(t, filepath.Join(o.State, "events.jsonl"), rows)
	holdLane(t, o, o.State, "a", o.Root+"-lane-1", role, issue, os.Getpid())
	lanes := panel(t, Build(t.Context(), o).Dashboard())
	_, card, ok := strings.Cut(lanes, `<article class="mc-lane`)
	if !ok {
		t.Fatalf("no lane card in\n%s", lanes)
	}
	m := regexp.MustCompile(`data-progress="(\d+)"`).FindStringSubmatch(card)
	_, list, _ := strings.Cut(card, `<ol class="mc-stages">`)
	list, _, _ = strings.Cut(list, `</ol>`)
	var said []string
	for _, item := range trackItem.FindAllStringSubmatch(list, -1) {
		said = append(said, item[2]+map[string]string{"on": "+", "at": "@"}[item[1]])
	}
	if len(said) != 5 || m == nil {
		t.Fatalf("not five steps and a percentage:\n%s", card)
	}
	return strings.Join(said, " "), m[1]
}

const (
	drafted = `{"pr":{"draft":true}}`
	ready   = `{"pr":{"draft":false}}`
)

// The plan and the first build, then the draft reviews (#1759).
var reviewed = []string{"start:validator", "validator:PASS", "start:pm", "pm:PASS", "start:developer", "developer:PR_OPENED",
	"start:docs", "docs:PASS", "start:reviewer", "reviewer:APPROVED", "start:security", "security:APPROVED"}

func TestDraftLaneInReviewHasQAAhead(t *testing.T) {
	rows := journal(7, append(reviewed, "start:adversarial")...)
	for name, config := range map[string]string{"default settings": "", "pr.draft true": drafted} {
		t.Run(name, func(t *testing.T) {
			track, pct := laneCard(t, config, rows, "adversarial", 7)
			if want := "Plan+ Build+ Review@ QA Merge"; track != want {
				t.Errorf("track %q, want %q: QA has not run and comes after the reviews", track, want)
			}
			if pct != "40" {
				t.Errorf("%s%%: only Plan and Build are done, with QA and the merge to come", pct)
			}
		})
	}
}

func TestLaneShowsQAThatPassedThisRound(t *testing.T) {
	// The ready flow runs QA before the reviews.
	rows := journal(8, "start:validator", "validator:PASS", "start:developer", "developer:PR_OPENED", "start:qa", "qa:PASS", "start:docs", "docs:PASS", "start:reviewer")
	track, pct := laneCard(t, ready, rows, "reviewer", 8)
	if want := "Plan+ Build+ QA+ Review@ Merge"; track != want || pct != "60" {
		t.Errorf("track %q at %s%%, want %q at 60%%", track, pct, want)
	}
	// On a draft QA passes last, before ready-pr.
	i := &issue{rows: rowsOf(append(reviewed, "start:adversarial", "adversarial:APPROVED", "start:qa", "qa:PASS")...)}
	if done := i.finished(); done != [5]bool{true, true, true, true, false} {
		t.Errorf("draft with every stage passed: %v", done)
	}
	i.merged = true
	if done := i.finished(); percentDone(done) != 100 {
		t.Errorf("a recorded merge finishes the last step: %v", done)
	}
}

func TestFixRoundTakesThePRStagesBack(t *testing.T) {
	first := []string{"start:validator", "validator:PASS", "start:developer", "developer:PR_OPENED", "start:qa", "qa:PASS", "start:docs", "docs:PASS", "start:reviewer", "reviewer:CHANGES"}
	track, pct := laneCard(t, ready, journal(9, append(first, "start:developer")...), "developer", 9)
	if want := "Plan+ Build@ QA Review Merge"; track != want || pct != "20" {
		t.Errorf("fix round: track %q at %s%%, want %q at 20%%", track, pct, want)
	}
	// After the fix QA and the reviews have to pass again, each on its own.
	again := append(first, "start:developer", "developer:PR_OPENED", "start:qa", "qa:PASS", "start:docs", "docs:PASS")
	if done := (&issue{rows: rowsOf(again...)}).finished(); done != [5]bool{true, true, true, false, false} {
		t.Errorf("QA again, no review yet: %v", done)
	}
	again = append(again, "start:reviewer", "reviewer:APPROVED")
	if done := (&issue{rows: rowsOf(again...)}).finished(); !done[3] {
		t.Errorf("the reviewer approved the fix: %v", done)
	}
	// A review that ran before and has not passed since keeps its step open.
	again = append(again, "start:security")
	if done := (&issue{rows: rowsOf(again...)}).finished(); done[3] {
		t.Errorf("security runs again: %v", done)
	}
	// A pass followed by another start is running, not done.
	if done := (&issue{rows: rowsOf("start:validator", "validator:PASS", "start:validator")}).finished(); done[0] {
		t.Errorf("a stage that started again shows as done: %v", done)
	}
}

func TestStepOrderFollowsTheSettings(t *testing.T) {
	rows := journal(3, "start:developer")
	for _, c := range []struct{ name, config, want string }{
		{"draft", drafted, "Plan Build@ Review QA Merge"},
		{"ready flow", ready, "Plan Build@ QA Review Merge"},
		{"qa-local", `{"pr":{"draft":true,"ready_gate":"qa-local"}}`, "Plan Build@ Review QA Merge"},
		{"qa-local without a draft is ignored", `{"pr":{"draft":false,"ready_gate":"qa-local"}}`, "Plan Build@ QA Review Merge"},
		{"fix_on_first_findings", `{"pr":{"draft":false},"roles":{"fix_on_first_findings":true}}`, "Plan Build@ Review QA Merge"},
		{"a provider without drafts", `{"vcs":{"provider":"file"}}`, "Plan Build@ QA Review Merge"},
		{"custom pipeline.stages", `{"pr":{"draft":false},"pipeline":{"stages":["developer","reviewer","qa"]}}`, "Plan Build@ Review QA Merge"},
		{"custom pipeline.stages without QA", `{"pr":{"draft":false},"pipeline":{"stages":["validator","developer","reviewer"]}}`, "Plan Build@ QA Review Merge"},
	} {
		t.Run(c.name, func(t *testing.T) {
			track, pct := laneCard(t, c.config, rows, "developer", 3)
			if track != c.want || pct != "0" {
				t.Errorf("track %q at %s%%, want %q at 0%%", track, pct, c.want)
			}
		})
	}
}

func TestStageWithoutEvidenceIsNotDone(t *testing.T) {
	track, pct := laneCard(t, ready, "", "reviewer", 4)
	if want := "Plan Build QA Review@ Merge"; track != want || pct != "0" {
		t.Errorf("no journal: track %q at %s%%, want %q at 0%%", track, pct, want)
	}
	// A failed verdict, a stage completion or a pass of another issue is no evidence.
	rows := journal(4, "start:validator", "validator:FAIL", "start:developer") + journal(5, "start:qa", "qa:PASS") +
		`{"ts":"2026-12-07T11:30:00Z","event":"stage_complete","role":"qa","issue":4,"verdict":"PASS"}` + "\n"
	track, pct = laneCard(t, ready, rows, "reviewer", 4)
	if want := "Plan Build QA Review@ Merge"; track != want || pct != "0" {
		t.Errorf("no passing verdict: track %q at %s%%, want %q", track, pct, want)
	}
}

func TestTrackMapsStagesOntoFiveSteps(t *testing.T) {
	d := &Deck{}
	p := &project{slug: "a/b", Facts: Facts{Stages: []string{"planner", "developer", "reviewer"}}}
	done := [5]bool{true, true, true}
	got := d.track(p, "reviewer", done)
	for _, want := range []string{">Plan<", ">Build<", ">QA<", ">Review<", ">Merge<", `class="at" aria-current="step"><i></i><span>Review`} {
		if !strings.Contains(got, want) {
			t.Errorf("track lacks %q: %s", want, got)
		}
	}
	if strings.Count(got, `class="on"`) != 3 {
		t.Errorf("the done steps are not shown: %s", got)
	}
	if got := d.track(p, "reviewer", [5]bool{}); strings.Contains(got, `class="on"`) {
		t.Errorf("a step without evidence shows as done: %s", got)
	}
	if got := d.track(p, "custom", [5]bool{}); strings.Contains(got, "aria-current") {
		t.Errorf("an unknown stage marks a step: %s", got)
	}
}

// rowsOf is an issue's journal rows, decoded as events.Read decodes them.
func rowsOf(rows ...string) []events.Event {
	var out []events.Event
	for _, line := range strings.Split(strings.TrimSpace(journal(8, rows...)), "\n") {
		e := events.Event{}
		d := json.NewDecoder(strings.NewReader(line))
		d.UseNumber()
		if err := d.Decode(&e); err != nil {
			panic(err)
		}
		out = append(out, e)
	}
	return out
}

func TestPublicStepsFollowTheRunAndTellNothingNew(t *testing.T) {
	o := fixture(t)
	approved := []PublicEntry{{Slug: o.Only, Name: "Widget", Address: "/p/acme/repo", Stages: true, Entry: Entry{Root: o.Root}}}
	publish := func() (*PublicFleet, string) {
		t.Helper()
		f := Publish(t.Context(), o.Home, o.Env, o.Now, approved)
		return f, f.HTML(true, "")
	}
	idle, idlePage := publish()
	put(t, filepath.Join(o.Root, "talos.pipeline.json"), ready)
	if other, page := publish(); !jsonEqual(t, idle, other) || page != idlePage {
		t.Error("an idle card follows the settings")
	}
	os.Remove(filepath.Join(o.Root, "talos.pipeline.json"))

	// A draft in its reviews, as on the lane card: 40%, QA still to come.
	put(t, filepath.Join(o.State, "events.jsonl"), journal(7, append(reviewed, "start:adversarial")...)+journal(12, "start:custom-"+codeMark))
	f, page := publish()
	_, track, _ := strings.Cut(page, `<div class="px-track">`)
	track, _, _ = strings.Cut(track, `</div>`)
	want := `<span class="done"><i></i>Plan</span><span class="done"><i></i>Build</span><span class="at" aria-current="step"><i></i>Review</span><span><i></i>QA</span><span><i></i>Merge</span>`
	if track != want {
		t.Errorf("public track\n%s\nwant\n%s", track, want)
	}
	for _, w := range []string{">40%<", "40 percent of the steps are done", "2 changes in progress", "The furthest is in review"} {
		if !strings.Contains(page, w) {
			t.Errorf("public page lacks %q:\n%s", w, page)
		}
	}
	for _, no := range []string{"#7", "#12", ">7<", ">12<", codeMark, "custom", "adversarial", "security", "reviewer", "validator", "11:0", "11:1", "acme"} {
		if strings.Contains(page, no) {
			t.Errorf("the public page says %q", no)
		}
	}
	raw, _ := json.Marshal(f)
	if got := regexp.MustCompile(`"([a-z]+)":`).FindAllStringSubmatch(string(raw), -1); len(got) == 0 {
		t.Fatal("no JSON")
	} else {
		for _, k := range got {
			switch k[1] {
			case "projects", "name", "address", "working", "merged", "detail", "changes", "steps", "order", "done", "updated":
			default:
				t.Errorf("the projection has a new field %q: %s", k[1], raw)
			}
		}
	}
	if strings.Contains(string(raw), codeMark) || strings.Contains(string(raw), "custom") {
		t.Errorf("the projection names a stage: %s", raw)
	}
}

func jsonEqual(t *testing.T, a, b any) bool {
	t.Helper()
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

package mission

import (
	"strings"
	"testing"
	"time"
)

func TestTrackMapsStagesOntoFiveSteps(t *testing.T) {
	d := &Deck{}
	p := &project{slug: "a/b", Facts: Facts{Stages: []string{"planner", "developer", "reviewer"}}}
	got := d.track(p, "reviewer")
	for _, want := range []string{">Plan<", ">Build<", ">QA<", ">Review<", ">Merge<", `class="at" aria-current="step"><i></i><span>Review`} {
		if !strings.Contains(got, want) {
			t.Errorf("track lacks %q: %s", want, got)
		}
	}
	if strings.Count(got, `class="on"`) != 2 || strings.Contains(got, `class="on"><i></i><span>QA`) {
		t.Errorf("a step the project has no stage for shows as done: %s", got)
	}
	if got := d.track(p, "custom"); strings.Contains(got, "aria-current") {
		t.Errorf("an unknown stage marks a step: %s", got)
	}
}

func TestNeedsActionAndFinishedToday(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	p := &project{slug: "a/b", issueBase: "https://example.test/a/b/issues/", issues: map[int]*issue{
		3: {stuck: true, ask: "One page or two?", why: "One page or two?"},
		4: {stuck: true, why: "blocked on review"},
	}}
	d := &Deck{opt: Options{Now: now, History: true}, blocked: []issueRef{{p, 3}, {p, 4}}}
	d.merges[29] = 2
	html := d.needs()
	for _, want := range []string{`Read the question ›`, `class="mc-needs-act" href="https://example.test/a/b/issues/3"`, `Finished today`, `2 merged`, `Details are in <a href="/history">Run history</a>.`} {
		if !strings.Contains(html, want) {
			t.Errorf("needs lacks %q: %s", want, html)
		}
	}
	if strings.Count(html, "mc-needs-act") != 1 || strings.Contains(html, "Open pull request") || strings.Contains(html, `data-finished="blocked"`) || strings.Contains(html, `data-finished="failed"`) {
		t.Errorf("an action or chip without a source: %s", html)
	}
	d.merges[29] = 0
	if html := d.needs(); strings.Contains(html, "mc-chip") {
		t.Errorf("a chip with nothing behind it: %s", html)
	}
	d.opt.History = false
	if html := d.needs(); strings.Contains(html, "Finished today") || strings.Contains(html, "/history") {
		t.Errorf("a page without history links to it: %s", html)
	}
}

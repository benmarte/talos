package projectmap

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/router"
)

// test-project-map-readable.sh AC3, AC5, AC6: an in-flight card names the
// issue's cached title (escaped) or says the title is not cached, gives its
// running stage and its age (<1 min, M min, H h M min), and a developer stage
// after failing verdicts is fix round K. A start with a later finishing event
// is no running stage. TALOS_NOW is 2026-01-01T00:00:00Z.
func TestRetiredJ_InFlightCardsAreReadable(t *testing.T) {
	home := t.TempDir()
	p, _ := mapCheckout(t, home, "git@github.com:acme/widget.git", `{"vcs":{"provider":"github"},"map":{"enabled":false}}`)
	mapFile(t, filepath.Join(p.StateDir(), "state.json"), `{"ts":"2026-01-01T00:00:00Z","collect_ts":"2025-12-31T21:00:00Z","collect":{"inflight":[21,22,23,24,31]}}`)
	mapFile(t, filepath.Join(p.StateDir(), "events.jsonl"), `{"issue":21,"role":"developer","event":"developer","verdict":"PR_OPENED","ts":"2025-12-31T22:00:00Z"}
{"issue":21,"role":"orchestrator","event":"stage_start","stage":"qa","ts":"2025-12-31T23:48:00Z"}
{"issue":22,"role":"developer","event":"developer","verdict":"PR_OPENED","ts":"2025-12-31T21:30:00Z"}
{"issue":22,"role":"qa","event":"qa","verdict":"FAIL","ts":"2025-12-31T22:00:00Z"}
{"issue":22,"role":"reviewer","event":"reviewer","verdict":"CHANGES","ts":"2025-12-31T22:10:00Z"}
{"issue":22,"role":"orchestrator","event":"stage_start","stage":"developer","ts":"2025-12-31T23:55:00Z"}
{"issue":23,"role":"orchestrator","event":"stage_start","stage":"qa","ts":"2025-12-31T22:45:00Z"}
{"issue":24,"role":"orchestrator","event":"stage_start","stage":"docs","ts":"2025-12-31T23:00:00Z"}
{"issue":24,"role":"docs","event":"docs","ts":"2025-12-31T23:30:00Z"}
{"issue":31,"role":"orchestrator","event":"stage_start","stage":"reviewer","ts":"2025-12-31T23:59:30Z"}
`)
	p.StoreTitles(t.Context(), []router.IssueTitle{{Issue: 21, Title: "Add retry"}, {Issue: 23, Title: `<b>x</b> & "q"`}})
	if _, err := p.Publish(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	raw, err := Read(home, "acme/widget")
	if err != nil {
		t.Fatal(err)
	}
	page := string(raw)
	for _, want := range []string{
		"Add retry", "(title not cached)", "&lt;b&gt;x&lt;/b&gt; &amp; ",
		"QA · running 12 min", "QA · running 1 h 15 min", "reviewer · running &lt;1 min",
		"developer · running 5 min", "fix round 2",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(page, "<b>x</b>") {
		t.Error("a title is not escaped")
	}
	// The page's key and help text also say "fix round"; a card's reads "fix round K ·".
	if n := strings.Count(page, "fix round 1 ·") + strings.Count(page, "fix round 2 ·"); n != 1 {
		t.Errorf("cards name a fix round %d times, want once (issue 22 only)", n)
	}
	if strings.Contains(page, "docs · running") {
		t.Error("a start with a later finishing event reads as running")
	}
}

// test-project-map-running.sh AC2, AC3, AC4: with a collect that lists none of
// them, an open start older than the collect (no lane record) leaves In flight
// and the in-flight tile, as does one whose lane record names a dead process
// or is more than 6 h old. An open start newer than the collect, or one with a
// live lane record, is running and stays In flight.
func TestRetiredJ_OpenStartsWithoutALiveLaneAreNotRunning(t *testing.T) {
	home := t.TempDir()
	p, _ := mapCheckout(t, home, "git@github.com:acme/widget.git", `{"vcs":{"provider":"github"},"map":{"enabled":false}}`)
	done := exec.Command("true")
	if err := done.Run(); err != nil {
		t.Fatal(err)
	}
	dead := done.Process.Pid // reaped, so no process holds it now
	mapFile(t, filepath.Join(p.StateDir(), "state.json"), `{"ts":"2026-01-01T00:00:00Z","collect_ts":"2025-12-31T23:00:00Z","collect":{"inflight":[]}}`)
	mapFile(t, filepath.Join(p.StateDir(), "events.jsonl"), `{"issue":40,"role":"orchestrator","event":"stage_start","stage":"pm","ts":"2025-12-31T22:50:00Z"}
{"issue":41,"role":"orchestrator","event":"stage_start","stage":"validator","ts":"2025-12-31T23:40:00Z"}
{"issue":42,"role":"orchestrator","event":"stage_start","stage":"security","ts":"2025-12-31T23:40:00Z"}
{"issue":43,"role":"orchestrator","event":"stage_start","stage":"reviewer","ts":"2025-12-31T23:40:00Z"}
{"issue":44,"role":"orchestrator","event":"stage_start","stage":"docs","ts":"2025-12-31T22:30:00Z"}
`)
	mapFile(t, filepath.Join(p.StateDir(), "lanes", "live.json"), fmt.Sprintf(`{"issue":44,"worktree":"/path/lane-4","pid":%d,"ts":"2025-12-31T23:50:00Z","stage_start":"2025-12-31T22:30:00Z","role":"docs"}`, os.Getpid()))
	mapFile(t, filepath.Join(p.StateDir(), "lanes", "dead.json"), fmt.Sprintf(`{"issue":41,"worktree":"/path/lane-2","pid":%d,"ts":"2025-12-31T23:40:00Z","stage_start":"2025-12-31T23:40:00Z","role":"validator"}`, dead))
	mapFile(t, filepath.Join(p.StateDir(), "lanes", "stale.json"), fmt.Sprintf(`{"issue":42,"worktree":"/path/lane-3","pid":%d,"ts":"2025-12-31T17:00:00Z","stage_start":"2025-12-31T23:40:00Z","role":"security"}`, os.Getpid()))
	if _, err := p.Publish(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	raw, err := Read(home, "acme/widget")
	if err != nil {
		t.Fatal(err)
	}
	flight := regexp.MustCompile(`(?s)<section id="flight">.*?</section>`).FindString(string(raw))
	for n, want := range map[int]bool{40: false, 41: false, 42: false, 43: true, 44: true} {
		if got := strings.Contains(flight, fmt.Sprintf("/issues/%d\"", n)); got != want {
			t.Errorf("#%d in flight = %t, want %t: %s", n, got, want, flight)
		}
	}
	index, err := os.ReadFile(filepath.Join(home, "maps", "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var entries map[string]facts
	if err := json.Unmarshal(index, &entries); err != nil {
		t.Fatal(err)
	}
	if got := entries["acme/widget"].Tiles.Flight; got != 2 {
		t.Errorf("in-flight tile = %d, want 2 (#43 and #44)", got)
	}
}

// test-project-map.sh AC1, AC7 (#1237): drawing writes the page and the
// registry but no index page, removes a stale maps/index.html an older Talos
// left, and the registry lists every repository drawn under TALOS_HOME.
func TestRetiredJ_RegistryListsEveryRepositoryAndNoIndexPage(t *testing.T) {
	home := t.TempDir()
	mapFile(t, filepath.Join(home, "maps", "index.html"), "<html>old index</html>")
	for _, origin := range []string{"git@github.com:acme/widget.git", "git@github.com:acme/gadget.git"} {
		p, _ := mapCheckout(t, home, origin, `{"vcs":{"provider":"github"},"map":{"enabled":false}}`)
		if _, err := p.Publish(t.Context(), true); err != nil {
			t.Fatal(err)
		}
	}
	for _, page := range []string{"acme-widget.html", "acme-gadget.html"} {
		if _, err := os.Stat(filepath.Join(home, "maps", page)); err != nil {
			t.Errorf("no page %s: %v", page, err)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "maps", "index.html")); !os.IsNotExist(err) {
		t.Errorf("a stale index page was left: %v", err)
	}
	index, err := os.ReadFile(filepath.Join(home, "maps", "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var entries map[string]facts
	if err := json.Unmarshal(index, &entries); err != nil {
		t.Fatal(err)
	}
	if _, ok := entries["acme/widget"]; !ok || len(entries) != 2 {
		t.Errorf("the registry does not list both repositories: %s", index)
	}
	if _, ok := entries["acme/gadget"]; !ok {
		t.Errorf("the registry lacks acme/gadget: %s", index)
	}
}

// jRow is the map row of issue n inside the section with the given opening.
func jRow(page, section string, n int) string {
	start := strings.Index(page, section)
	if start < 0 {
		return ""
	}
	body := page[start:]
	body = body[:strings.Index(body, "</section>")]
	return regexp.MustCompile(fmt.Sprintf(`<div class="row"><div><div class="t"><a href="[^"]*/issues/%d".*?</ol></div>`, n)).FindString(body)
}

// test-project-map-stalled.sh AC1-AC4 and test-project-map-stale-open-894.sh
// AC1-AC5: an open start older than its role's timeout (the role key, else the
// global key, else the role default) reads `<stage> · stalled since <date>`
// with no running segment, also in a fix round whose events carry a later
// `blocked`; a younger one reads running with one running segment. A Needs you
// row reads the same rule. Activity rows from before today carry the date, and
// with no recorded run the heading is `Activity · latest`.
func TestRetiredJ_OldOpenStartsReadStalled(t *testing.T) {
	home := t.TempDir()
	p, _ := mapCheckout(t, home, "git@github.com:acme/widget.git", `{"vcs":{"provider":"github"},"map":{"enabled":false},"agents":{"stage_timeout_s":3600,"roles":{"qa":{"stage_timeout_s":600}}}}`)
	mapFile(t, filepath.Join(p.StateDir(), "state.json"), `{"ts":"2026-01-01T00:00:00Z","collect_ts":"2025-12-31T17:00:00Z","collect":{"inflight":[50,51,52,54,55],"blocked":[["issue",56],["issue",57]]}}`)
	mapFile(t, filepath.Join(p.StateDir(), "events.jsonl"), `{"issue":50,"role":"orchestrator","event":"stage_start","stage":"qa","ts":"2025-12-31T23:40:00Z"}
{"issue":51,"role":"orchestrator","event":"stage_start","stage":"reviewer","ts":"2025-12-31T22:00:00Z"}
{"issue":52,"role":"orchestrator","event":"stage_start","stage":"reviewer","ts":"2025-12-31T23:30:00Z"}
{"issue":54,"role":"orchestrator","event":"stage_start","stage":"security","ts":"2025-12-31T17:00:00Z"}
{"issue":54,"role":"reviewer","event":"reviewer","verdict":"CHANGES","ts":"2025-12-31T18:00:00Z"}
{"issue":54,"role":"orchestrator","event":"blocked","summary":"waiting","ts":"2025-12-31T18:10:00Z"}
{"issue":54,"role":"qa","event":"qa","verdict":"PASS","ts":"2025-12-31T19:00:00Z"}
{"issue":54,"role":"reviewer","event":"reviewer","verdict":"APPROVED","ts":"2025-12-31T20:00:00Z"}
{"issue":55,"role":"orchestrator","event":"stage_start","stage":"security","ts":"2025-12-31T17:00:00Z"}
{"issue":55,"role":"reviewer","event":"reviewer","verdict":"CHANGES","ts":"2025-12-31T18:00:00Z"}
{"issue":55,"role":"orchestrator","event":"blocked","summary":"waiting","ts":"2025-12-31T18:10:00Z"}
{"issue":55,"role":"qa","event":"qa","verdict":"PASS","ts":"2025-12-31T19:00:00Z"}
{"issue":55,"role":"reviewer","event":"reviewer","verdict":"APPROVED","ts":"2025-12-31T20:00:00Z"}
{"issue":55,"role":"orchestrator","event":"stage_start","stage":"security","ts":"2025-12-31T23:50:00Z"}
{"issue":56,"role":"orchestrator","event":"stage_start","stage":"docs","ts":"2025-12-31T20:00:00Z"}
{"issue":56,"role":"orchestrator","event":"blocked","summary":"need a key","ts":"2025-12-31T21:00:00Z"}
{"issue":57,"role":"orchestrator","event":"stage_start","stage":"docs","ts":"2025-12-31T23:50:00Z"}
{"issue":57,"role":"orchestrator","event":"blocked","summary":"need a key","ts":"2025-12-31T23:55:00Z"}
{"issue":58,"role":"validator","event":"validator","verdict":"CONFIRMED","ts":"2026-01-01T00:00:00Z"}
`)
	if _, err := p.Publish(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	raw, err := Read(home, "acme/widget")
	if err != nil {
		t.Fatal(err)
	}
	page := string(raw)
	flight, needs := `<section id="flight">`, `<section class="needs" id="needs">`
	for _, c := range []struct {
		section string
		n       int
		want    string
		running int
	}{
		{flight, 50, "QA · stalled since 2025-12-31", 0},            // the role key: 20 min > 600 s
		{flight, 51, "reviewer · stalled since 2025-12-31", 0},      // the global key: 2 h > 3600 s
		{flight, 52, "reviewer · running 30 min", 1},                // younger than the global key
		{flight, 54, "security · stalled since 2025-12-31", 0},      // #894: fix round, later blocked
		{flight, 55, `<span class="tag run">security · running`, 1}, // #894: the same with a young start
		{needs, 56, `<span class="tag stuck">`, 0},                  // Needs you: old start, then blocked
		{needs, 57, `<span class="tag stuck">`, 1},                  // Needs you: young start, then blocked
	} {
		row := jRow(page, c.section, c.n)
		if !strings.Contains(row, c.want) {
			t.Errorf("#%d row lacks %q: %q", c.n, c.want, row)
		}
		if got := strings.Count(row, `class="s r"`); got != c.running {
			t.Errorf("#%d row has %d running segments, want %d: %q", c.n, got, c.running, row)
		}
		if c.running == 0 && c.section == flight && strings.Contains(row, "running") {
			t.Errorf("#%d stalled row says running: %q", c.n, row)
		}
	}
	if row := jRow(page, flight, 54); !strings.Contains(row, "fix round 1 ·") {
		t.Errorf("#54 is not the fix-round row: %q", row)
	}
	if jRow(page, needs, 54) != "" {
		t.Error("the stalled fix-round issue is a Needs you row")
	}
	for _, want := range []string{"Activity · latest", "<time>2025-12-31 23:55 UTC</time>", "<time>00:00</time>"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}

	// With no timeout keys the role defaults hold: qa 7200 s, developer 21600 s.
	home = t.TempDir()
	p, _ = mapCheckout(t, home, "git@github.com:acme/widget.git", `{"vcs":{"provider":"github"},"map":{"enabled":false}}`)
	mapFile(t, filepath.Join(p.StateDir(), "state.json"), `{"ts":"2026-01-01T00:00:00Z","run":{"started":"2025-12-31T20:00:00Z"},"collect_ts":"2025-12-31T20:00:00Z","collect":{"inflight":[60,61]}}`)
	mapFile(t, filepath.Join(p.StateDir(), "events.jsonl"), `{"issue":60,"role":"orchestrator","event":"stage_start","stage":"qa","ts":"2025-12-31T21:00:00Z"}
{"issue":61,"role":"orchestrator","event":"stage_start","stage":"developer","ts":"2025-12-31T21:00:00Z"}
{"issue":62,"role":"validator","event":"validator","verdict":"CONFIRMED","ts":"2025-12-31T21:30:00Z"}
`)
	if _, err := p.Publish(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if raw, err = Read(home, "acme/widget"); err != nil {
		t.Fatal(err)
	}
	page = string(raw)
	if row := jRow(page, flight, 60); !strings.Contains(row, "QA · stalled since 2025-12-31") {
		t.Errorf("a qa start 3 h old is not stalled by default: %q", row)
	}
	if row := jRow(page, flight, 61); !strings.Contains(row, "developer · running 3 h 0 min") {
		t.Errorf("a developer start 3 h old is not running by default: %q", row)
	}
	if !strings.Contains(page, "Activity · this run") {
		t.Error("with a recorded run the heading is not `Activity · this run`")
	}
}

// test-project-map-live.sh AC2, AC3, AC5, AC6: with no collect, In flight comes
// from the events log; with one, an issue it does not list and with no running
// stage leaves In flight. The Lanes panel has one row per live lane, `lane <n>
// · #<issue>` and `<role> · <age>`; a dead or stale lane record has no row, and
// the pill counts the live lanes. With no live lane there is no panel and no
// run going, and with no lane record the run entry decides.
func TestRetiredJ_LanesPanelAndInFlightWithoutACollect(t *testing.T) {
	jPage := func(state string, lanes map[string]string) (string, int) {
		t.Helper()
		home := t.TempDir()
		p, _ := mapCheckout(t, home, "git@github.com:acme/widget.git", `{"vcs":{"provider":"github"},"map":{"enabled":false}}`)
		mapFile(t, filepath.Join(p.StateDir(), "state.json"), state)
		mapFile(t, filepath.Join(p.StateDir(), "events.jsonl"), `{"issue":40,"role":"developer","event":"developer","verdict":"PR_OPENED","ts":"2025-12-31T10:00:00Z"}
{"issue":41,"role":"orchestrator","event":"stage_start","stage":"qa","ts":"2025-12-31T23:50:00Z"}
`)
		for name, body := range lanes {
			mapFile(t, filepath.Join(p.StateDir(), "lanes", name+".json"), body)
		}
		if _, err := p.Publish(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		raw, err := Read(home, "acme/widget")
		if err != nil {
			t.Fatal(err)
		}
		index, err := os.ReadFile(filepath.Join(home, "maps", "index.json"))
		if err != nil {
			t.Fatal(err)
		}
		var entries map[string]facts
		if err := json.Unmarshal(index, &entries); err != nil {
			t.Fatal(err)
		}
		return string(raw), entries["acme/widget"].Tiles.Flight
	}
	inFlight := func(page string, n int) bool {
		return jRow(page, `<section id="flight">`, n) != ""
	}
	running := fmt.Sprintf(`"run":{"active":true,"started":"2025-12-31T22:00:00Z","pid":%d}`, os.Getpid())

	page, tile := jPage(`{"ts":"2026-01-01T00:00:00Z",`+running+`}`, nil)
	if !inFlight(page, 40) || !inFlight(page, 41) || tile != 2 {
		t.Errorf("with no collect In flight is not the events log: tile %d", tile)
	}
	if !strings.Contains(page, "Run going · started") || strings.Contains(page, `id="lanes"`) {
		t.Error("with no lane record the run entry does not decide the pill")
	}

	page, tile = jPage(`{"ts":"2026-01-01T00:00:00Z","collect_ts":"2025-12-31T23:00:00Z","collect":{"inflight":[42]},`+running+`}`, nil)
	if inFlight(page, 40) || !inFlight(page, 41) || !inFlight(page, 42) || tile != 2 {
		t.Errorf("a collect does not decide In flight: tile %d", tile)
	}

	done := exec.Command("true")
	if err := done.Run(); err != nil {
		t.Fatal(err)
	}
	laneJSON := func(issue, pid int, worktree, role, ts, start string) string {
		return fmt.Sprintf(`{"issue":%d,"worktree":%q,"pid":%d,"ts":%q,"stage_start":%q,"role":%q}`, issue, worktree, pid, ts, start, role)
	}
	me := os.Getpid()
	page, _ = jPage(`{"ts":"2026-01-01T00:00:00Z",`+running+`}`, map[string]string{
		"a": laneJSON(9, me, "/w/lane-1", "qa", "2025-12-31T23:59:00Z", "2025-12-31T23:58:00Z"),
		"b": laneJSON(10, me, "/w/lane-2", "developer", "2025-12-31T23:59:00Z", "2025-12-31T22:59:00Z"),
		"c": laneJSON(11, done.Process.Pid, "/w/lane-3", "qa", "2025-12-31T23:59:00Z", "2025-12-31T23:58:00Z"),
		"d": laneJSON(12, me, "/w/lane-4", "qa", "2025-12-31T17:00:00Z", "2025-12-31T17:00:00Z"),
	})
	start := strings.Index(page, `<section id="lanes">`)
	if start < 0 {
		t.Fatalf("no Lanes panel: %s", page)
	}
	lanes := page[start : start+strings.Index(page[start:], "</section>")]
	for _, want := range []string{
		`lane 1 · <a href="https://github.com/acme/widget/issues/9" target="_blank" rel="noopener noreferrer">#9</a>`,
		`lane 2 · <a href="https://github.com/acme/widget/issues/10" target="_blank" rel="noopener noreferrer">#10</a>`,
		"qa · 2 min", "developer · 1 h 1 min",
	} {
		if !strings.Contains(lanes, want) {
			t.Errorf("Lanes panel lacks %q: %s", want, lanes)
		}
	}
	for _, gone := range []string{"#11", "#12"} {
		if strings.Contains(lanes, gone) {
			t.Errorf("a dead or stale lane has a row: %s", gone)
		}
	}
	if !strings.Contains(page, "Run going · 2 lanes · started") {
		t.Error("the pill does not count the two live lanes")
	}

	page, _ = jPage(`{"ts":"2026-01-01T00:00:00Z",`+running+`}`, map[string]string{
		"a": laneJSON(9, me, "/w/lane-1", "qa", "2025-12-31T23:59:00Z", "2025-12-31T23:58:00Z"),
	})
	if strings.Contains(page, "lanes ·") || !strings.Contains(page, "Run going · started") {
		t.Error("one live lane does not keep the plain pill")
	}

	page, _ = jPage(`{"ts":"2026-01-01T00:00:00Z",`+running+`}`, map[string]string{
		"c": laneJSON(11, done.Process.Pid, "/w/lane-3", "qa", "2025-12-31T23:59:00Z", "2025-12-31T23:58:00Z"),
	})
	if strings.Contains(page, "Run going") || strings.Contains(page, `id="lanes"`) {
		t.Error("with no live lane the run is still going")
	}
}

// test-project-map-dashboard.sh AC2, AC3, AC6, AC7: the needs-you tile counts
// the owner's questions in the alert style and links to #needs; a Needs you
// row carries the escaped question and one `To continue:` line; Merged shows
// eight rows and folds the rest into a <details>; Top spend is five rows and
// the total; the saved page says it reloads every 30 s. (The static layout's
// "no script" rule is gone by design: the live page loads /live.js.)
func TestRetiredJ_DashboardNeedsMergedAndSpend(t *testing.T) {
	home := t.TempDir()
	p, _ := mapCheckout(t, home, "git@github.com:acme/widget.git", `{"vcs":{"provider":"github"},"map":{"enabled":false}}`)
	mapFile(t, filepath.Join(p.StateDir(), "state.json"), `{"ts":"2026-01-01T00:00:00Z","collect_ts":"2025-12-31T23:00:00Z","collect":{"inflight":[],"owners":[{"n":30,"status":"unanswered","question":"Pick <b>A</b> or B?"}]}}`)
	var events strings.Builder
	for i := 60; i <= 69; i++ {
		fmt.Fprintf(&events, `{"issue":%d,"role":"developer","event":"developer","verdict":"PR_OPENED","tokens":%d,"pr":%d,"ts":"2025-12-31T10:00:00Z"}`+"\n", i, (i-59)*1000, i+100)
		fmt.Fprintf(&events, `{"issue":%d,"role":"orchestrator","event":"merged","pr":%d,"ts":"2025-12-31T%02d:00:00Z"}`+"\n", i, i+100, i-57)
	}
	mapFile(t, filepath.Join(p.StateDir(), "events.jsonl"), events.String())
	if _, err := p.Publish(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	raw, err := Read(home, "acme/widget")
	if err != nil {
		t.Fatal(err)
	}
	page := string(raw)
	for _, want := range []string{
		`<a class="kpi alert" href="#needs"><b>1</b><span>needs you</span></a>`,
		`<b>Question:</b> Pick &lt;b&gt;A&lt;/b&gt; or B?`,
		`<summary>Show 2 more</summary>`,
		`<tr class="total"><td class="muted">total</td><td class="num"><b>55k</b></td></tr>`,
		"reloads every 30 s",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	needs := jRow(page, `<section class="needs" id="needs">`, 30)
	if strings.Count(needs, "To continue: ") != 1 || !strings.Contains(needs, "answer on the issue</a>.") {
		t.Errorf("the Needs you row has no single To continue line: %q", needs)
	}
	start := strings.Index(page, "<h2>Top spend")
	if start < 0 {
		t.Fatal("no Top spend section")
	}
	spend := page[start : start+strings.Index(page[start:], "</section>")]
	if rows := strings.Count(spend, "<tr>"); rows != 5 {
		t.Errorf("Top spend has %d rows, want 5: %s", rows, spend)
	}
}

// test-run-policy.sh (#64): a registry another account could have edited is
// never used, rewritten or repaired: map and map --forget refuse it naming
// chmod go-w, and its mode and bytes are left alone. After the user's own
// chmod the next map works and leaves it private again.
func TestRetiredJ_GroupWritableRegistryIsLeftAlone(t *testing.T) {
	home := t.TempDir()
	p, env := mapCheckout(t, home, "git@github.com:acme/widget.git", `{}`)
	if _, err := p.Publish(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(home, "maps", "index.json")
	if err := os.Chmod(index, 0o664); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Publish(t.Context(), p.Root(), env, p.cfg, true); err == nil || !strings.Contains(err.Error(), "chmod go-w") {
		t.Errorf("map on a group-writable registry: %v", err)
	}
	if err := Forget(home, "acme/widget"); err == nil || !strings.Contains(err.Error(), "chmod go-w") {
		t.Errorf("forget on a group-writable registry: %v", err)
	}
	info, err := os.Stat(index)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(index)
	if info.Mode().Perm() != 0o664 || string(after) != string(before) {
		t.Errorf("the refused registry changed: mode %o, %q", info.Mode().Perm(), after)
	}
	if err := os.Chmod(index, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Publish(t.Context(), p.Root(), env, p.cfg, true); err != nil {
		t.Fatalf("map after chmod go-w: %v", err)
	}
	if info, err := os.Stat(index); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the rewritten registry is not private: %v %v", info.Mode(), err)
	}
}

package mission

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/control"
)

// Planted where v0.29.0 printed them. None may reach a page, in text, in an
// attribute or in a comment.
const (
	logMark   = "LOG-BODY-MARK"
	ownerMark = "owner-mark"
	codeMark  = "secret-code-mark"
)

type runSpec struct {
	id, slug, worktree   string
	pid, issue           int
	stage, result, marks string // marks: ended, stop, now, stop-failed, separated by spaces
	live, hidden         bool
	ago                  time.Duration
}

func runKey(name string) string { return fmt.Sprintf("%032x", []byte(name))[:32] }

// record writes a run as its watcher does. A live one has its lifetime lock held.
func record(t *testing.T, o Options, s runSpec) string {
	t.Helper()
	id := runKey(s.id)
	base := filepath.Join(o.Home, "run-control")
	dir := filepath.Join(base, id)
	put(t, filepath.Join(base, "active", id), "")
	put(t, filepath.Join(dir, "info"), control.Record{ID: id, Visible: !s.hidden, Slug: s.slug, Issue: s.issue, PID: s.pid, Worktree: s.worktree, Owner: ownerMark, Started: o.Now.Add(-s.ago).UnixNano()}.JSON())
	put(t, filepath.Join(dir, "log"), logMark+"\n")
	put(t, filepath.Join(dir, "live"), "")
	if s.stage != "" {
		put(t, filepath.Join(dir, "stage"), fmt.Sprintf("%s %d\n", s.stage, s.issue))
	}
	if s.result != "" {
		put(t, filepath.Join(dir, "result"), s.result+"\n")
	}
	for _, mark := range strings.Fields(s.marks) {
		put(t, filepath.Join(dir, mark), "")
	}
	if s.live {
		f, err := os.Open(filepath.Join(dir, "live"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func holdLane(t *testing.T, o Options, state, name, tree, role string, issue, pid int) {
	t.Helper()
	ts, began := o.Now.Add(-time.Minute).Format(time.RFC3339), o.Now.Add(-18*time.Minute).Format(time.RFC3339)
	put(t, filepath.Join(state, "lanes", name+".json"), fmt.Sprintf(`{"issue":%d,"role":%q,"pid":%d,"worktree":%q,"ts":%q,"stage_start":%q}`, issue, role, pid, tree, ts, began))
}

var (
	cardTag  = regexp.MustCompile(`<article class="mc-lane [^>]*>`)
	anyTag   = regexp.MustCompile(`<[^>]*>`)
	rawID    = regexp.MustCompile(`[0-9a-f]{32}`)
	stopSeen = regexp.MustCompile(` data-run="([0-9a-f]{32})" data-seen="([^"]*)" data-label="([^"]*)"`)
)

// panel cuts the Lanes panel out of a page and holds it to what is never shown.
func panel(t *testing.T, page string) string {
	t.Helper()
	_, rest, ok := strings.Cut(page, `id="part-lanes">`)
	lanes, _, _ := strings.Cut(rest, "</section>")
	if !ok {
		t.Fatal("no Lanes panel")
	}
	seen := regexp.MustCompile(` data-seen="[0-9]+:[a-z-]+"`) // what a stop is checked against
	for _, mark := range []string{logMark, ownerMark, codeMark, "run-control", "Private log", "Log unavailable", "admitted", "ok:", "failed:", "Completed", "mc-run"} {
		if strings.Contains(seen.ReplaceAllString(page, ""), mark) {
			t.Errorf("the page has %q", mark)
		}
	}
	if rawID.MatchString(anyTag.ReplaceAllString(lanes, " ")) {
		t.Error("a run ID is visible text")
	}
	if ids := len(rawID.FindAllString(page, -1)); ids != len(stopSeen.FindAllString(lanes, -1)) {
		t.Errorf("%d run IDs on the page, not only on stop controls", ids)
	}
	return lanes
}

func wants(t *testing.T, lanes string, cards int, texts ...string) {
	t.Helper()
	if got := len(cardTag.FindAllString(lanes, -1)); got != cards {
		t.Errorf("%d cards, want %d", got, cards)
	}
	for _, want := range texts {
		if !strings.Contains(lanes, want) {
			t.Errorf("missing %q in\n%s", want, lanes)
		}
	}
}

func lacks(t *testing.T, lanes string, texts ...string) {
	t.Helper()
	for _, not := range texts {
		if strings.Contains(lanes, not) {
			t.Errorf("found %q in\n%s", not, lanes)
		}
	}
}

// One of everything: what is live has one card each, what is over has none.
func everything(t *testing.T) Options {
	o := fixture(t)
	o.Writable = true
	me, parent := os.Getpid(), os.Getppid()
	holdLane(t, o, o.State, "a", o.Root+"-lane-1", "reviewer", 482, me)
	holdLane(t, o, o.State, "b", o.Root+"-lane-2", "developer", 479, parent)
	put(t, filepath.Join(o.State, "events.jsonl"), `{"ts":"2026-12-07T11:00:00Z","event":"developer","role":"developer","issue":479,"verdict":"PR_OPENED","tokens":388000}
{"ts":"2026-12-07T11:01:00Z","event":"qa","role":"qa","issue":479,"verdict":"FAIL"}
`)
	s := "acme/repo"
	for _, r := range []runSpec{
		{id: "held", pid: me, issue: 482, worktree: o.Root + "-lane-1", stage: "reviewer", live: true, ago: time.Hour},
		{id: "held-stopping", pid: parent, issue: 479, worktree: o.Root + "-lane-2", stage: "developer", live: true, marks: "stop", ago: 2 * time.Hour},
		{id: "starting", pid: 2147480001, issue: 484, worktree: o.Root, live: true, ago: 40 * time.Second},
		{id: "ci", pid: 2147480002, issue: 485, worktree: o.Root, stage: "wait-ci", live: true, ago: time.Hour},
		{id: "person", pid: 2147480003, issue: 486, worktree: o.Root, stage: "wait-owner", live: true, ago: 61 * time.Minute},
		{id: "idle", pid: 2147480004, worktree: o.Root, stage: "wait-none", live: true, ago: 62 * time.Minute},
		{id: "stopping-now", pid: 2147480005, issue: 487, worktree: o.Root, stage: "qa", live: true, marks: "stop now", ago: 63 * time.Minute},
		{id: "hidden", pid: 2147480006, issue: 499, worktree: o.Root, stage: "qa", live: true, hidden: true, ago: time.Hour},
		{id: "done", pid: 2147480007, issue: 471, result: "ok:merged", marks: "ended", ago: time.Hour},
		{id: "stopped", pid: 2147480008, issue: 470, result: "stop-requested", marks: "ended stop", ago: time.Hour},
		{id: "failed", pid: 2147480009, issue: 463, stage: "qa", result: "failed:" + codeMark, marks: "ended", ago: time.Hour},
		{id: "stale", pid: 2147480010, issue: 464, stage: "qa", ago: 2 * time.Hour},
		{id: "interrupted", pid: 2147480011, issue: 465, stage: "qa", marks: "ended", ago: 2 * time.Hour},
		{id: "superseded", pid: 2147480012, issue: 484, stage: "qa", result: "failed:" + codeMark, marks: "ended", ago: 5 * time.Hour},
		{id: "held-again", pid: 2147480013, issue: 479, stage: "qa", result: "failed:" + codeMark, marks: "ended", ago: 5 * time.Hour},
		{id: "history", pid: 2147480014, issue: 466, stage: "qa", result: "failed:" + codeMark, marks: "ended", ago: 100 * time.Hour},
	} {
		r.slug = s
		record(t, o, r)
	}
	return o
}

func TestLanesShowLiveRunsOnly(t *testing.T) {
	o := everything(t)
	check := func(lanes string) {
		t.Helper()
		wants(t, lanes, 7, "7 live · 2 of 4 lanes held",
			"acme/repo · Review", "acme/repo · Build", "Fix round 1", "388K tokens", `data-state="working"`,
			"Stop requested, ends after this stage",
			"Starting, no lane held yet", ">40s<", "Waiting for CI, no lane held", "Waiting for a person, no lane held", "See Needs you",
			"Idle, no work found, no lane held", "<h3><span>Next issue</span></h3>", "Stopping now, no lane held",
			"<b>2 lanes free</b> <span>New issues start here by themselves.</span>",
			`<b>#463 · acme/repo</b> · Failed`, `<b>#464 · acme/repo</b> · Ended without a result. Check the checkout`, `<b>#465 · acme/repo</b> · Ended without a result`)
		lacks(t, lanes, "#471", "#470", "#466", "#499", "<b>#484 · acme/repo", "<b>#479 · acme/repo", o.Root, "2147480001")
		if held, loose := strings.LastIndex(lanes, " held\""), strings.Index(lanes, " loose\""); held > loose || loose > strings.Index(lanes, "mc-lane-free") {
			t.Error("the order is held lanes, runs without one, free lanes")
		}
	}
	check(panel(t, Build(t.Context(), o).Dashboard()))
	lanes := panel(t, Build(t.Context(), o).Dashboard())
	wants(t, lanes, 7, "Failed. Find its log with talos run --list, then run again.")
	var labels []string
	for _, m := range stopSeen.FindAllStringSubmatch(lanes, -1) {
		label, ok := strings.CutSuffix(m[3], " · run "+m[1][:8])
		if !ok {
			t.Errorf("the stop question of run %s does not name it: %q", m[1], m[3])
		}
		labels = append(labels, m[2]+" "+label)
		if rawID.MatchString(m[3]) {
			t.Error("the question before a stop names a run ID")
		}
	}
	if got, want := strings.Join(labels, "|"), "482:reviewer acme/repo #482 · Review|479:developer acme/repo #479 · Stop requested, ends after this stage|484:admitted acme/repo #484 · Starting|485:wait-ci acme/repo #485 · Waiting for CI|486:wait-owner acme/repo #486 · Waiting for a person|0:wait-none acme/repo · Idle, no work found|487:qa acme/repo #487 · Stopping now"; got != want {
		t.Errorf("stop controls\n%s\nwant\n%s", got, want)
	}
	if soft, hard := strings.Count(lanes, `data-stop="graceful"`), strings.Count(lanes, `data-stop="now"`); soft != 5 || hard != 6 {
		t.Errorf("%d gentle and %d immediate stops; a requested one can only be hurried, a hurried one only awaited", soft, hard)
	}
	if n := strings.Count(lanes, `role="status"`); n != 6 {
		t.Errorf("%d status lines for 6 stop menus", n)
	}

	fleet := o
	fleet.Entries, fleet.Only = map[string]Entry{o.Only: {Root: o.Root, File: "acme-repo.html"}}, ""
	check(panel(t, Build(t.Context(), fleet).Fleet("")))
	for name, set := range map[string]func(*Options){"read-only": func(o *Options) { o.Writable = false }, "remote": func(o *Options) { o.Remote = true }} {
		t.Run(name, func(t *testing.T) {
			for _, o := range []Options{o, fleet} {
				set(&o)
				d := Build(t.Context(), o)
				page := d.Dashboard()
				if o.Only == "" {
					page = d.Fleet("")
				}
				lanes := panel(t, page)
				check(lanes)
				lacks(t, page, "data-run", "data-seen", "data-stop", "data-label", "mc-stop", "Stop now", "talos run", `role="status"`)
				lacks(t, lanes, "<button", "<summary", "<details")
			}
		})
	}
	saved := o
	saved.Live, saved.Writable = false, false
	lanes = panel(t, Build(t.Context(), saved).Dashboard())
	wants(t, lanes, 2, `<span class="mc-note">2 of 4 lanes held</span>`)
	lacks(t, lanes, "live", "data-state", "data-run", "Stop", "Starting")
}

// The same process is the same run, also while its two records disagree.
func TestOneCardPerRun(t *testing.T) {
	for _, c := range []struct {
		name        string
		issue       int
		tree, stage string
		state       string
	}{
		{"the stage changes", 9, "-lane-7", "admitted", "starting"},
		{"the next issue is on", 10, "-lane-7", "reviewer", "working"},
		{"another spelling of the checkout", 9, "-alias", "qa", "working"},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := fixture(t)
			o.Writable = true
			holdLane(t, o, o.State, "a", o.Root+"-lane-7", "qa", 9, os.Getpid())
			id := record(t, o, runSpec{id: "one", slug: o.Only, pid: os.Getpid(), issue: c.issue, worktree: o.Root + c.tree, stage: c.stage, live: true})
			lanes := panel(t, Build(t.Context(), o).Dashboard())
			wants(t, lanes, 1, "1 live · 1 of 4 lanes held", `data-state="`+c.state+`"`, fmt.Sprintf(`data-run="%s" data-seen="%d:%s"`, id, c.issue, c.stage))
		})
	}
	t.Run("two lanes of one process", func(t *testing.T) {
		o := fixture(t)
		o.Writable = true
		holdLane(t, o, o.State, "a", o.Root+"-lane-7", "qa", 9, os.Getpid())
		holdLane(t, o, o.State, "b", o.Root+"-lane-8", "docs", 9, os.Getpid())
		record(t, o, runSpec{id: "one", slug: o.Only, pid: os.Getpid(), issue: 9, worktree: o.Root + "-lane-8", stage: "docs", live: true})
		lanes := panel(t, Build(t.Context(), o).Dashboard())
		wants(t, lanes, 2, "2 live · 2 of 4 lanes held")
		if strings.Count(lanes, "data-run=") != 1 || strings.Index(lanes, "data-run=") < strings.Index(lanes, `data-lane="2"`) {
			t.Error("the run is drawn twice, or on the other lane")
		}
	})
	t.Run("another project", func(t *testing.T) {
		o := fixture(t)
		o.Writable = true
		record(t, o, runSpec{id: "other", slug: "acme/other", pid: 2147480001, issue: 3, worktree: "/x", live: true})
		wants(t, panel(t, Build(t.Context(), o).Dashboard()), 0, "0 live · 0 of 4 lanes held")
		o.Entries, o.Only = map[string]Entry{o.Only: {Root: o.Root, File: "acme-repo.html"}}, ""
		wants(t, panel(t, Build(t.Context(), o).Fleet("")), 1, "1 live · 0 of 4 lanes held", "acme/other")
		o.Remote = true // a project that is not on the list is not named beyond this machine
		page := Build(t.Context(), o).Fleet("")
		wants(t, panel(t, page), 0, "0 live · 0 of 4 lanes held")
		lacks(t, page, "acme/other")
	})
}

func TestFleetGroupsLanesAndUnplacedRunsByRepository(t *testing.T) {
	o := fixture(t)
	o.Writable, o.Only, o.Root, o.State = true, "", "", ""
	for i, slug := range []string{"west/api", "east/api", "west/api"} {
		tree := fmt.Sprintf("/srv/lane-%d", i)
		issue := 42 + i/2
		o.Shared = append(o.Shared, SharedLane{Repo: slug, Worktree: tree, Issue: issue, Stage: "qa", PID: os.Getpid(),
			StartedAt: "2026-12-07T11:40:00Z", UpdatedAt: "2026-12-07T11:59:00Z"})
		record(t, o, runSpec{id: tree, slug: slug, pid: os.Getpid(), issue: issue, worktree: tree, stage: "qa", live: true})
	}
	record(t, o, runSpec{id: "waiting", slug: "east/api", pid: 2147480001, issue: 51, stage: "wait-ci", live: true})
	lanes := panel(t, Build(t.Context(), o).Fleet(""))
	before, rest, east := strings.Cut(lanes, `role="group" aria-label="east/api"`)
	first, second, west := strings.Cut(rest, `role="group" aria-label="west/api"`)
	if !east || !west || strings.Contains(before, "data-issue=") {
		t.Fatal("expected separate east/api and west/api groups in name order")
	}
	wants(t, first, 2, "1 lane · 1 run without a lane", `data-run="`+runKey("/srv/lane-1")+`"`, `data-run="`+runKey("waiting")+`"`, `data-issue="51"`, "Waiting for CI")
	lacks(t, first, "west/api", `data-lane="free"`)
	wants(t, second, 2, "2 lanes", `data-run="`+runKey("/srv/lane-0")+`"`, `data-run="`+runKey("/srv/lane-2")+`"`, `data-lane="free"`)
	lacks(t, second, "east/api")
}

func TestLaneNumbersAndFailures(t *testing.T) {
	o := fixture(t)
	o.Writable = true
	put(t, filepath.Join(o.Root, "talos.pipeline.json"), `{"run":{"max_lanes":1}}`)
	holdLane(t, o, o.State, "a", o.Root+"-lane-1", "qa", 1, os.Getpid())
	holdLane(t, o, o.State, "b", o.Root+"-lane-2", "nobody-knows", 2, os.Getpid())
	lanes := panel(t, Build(t.Context(), o).Dashboard())
	wants(t, lanes, 2, "2 live · 2 of 1 lanes held", "Nobody knows", "Lane held, stage not confirmed")
	lacks(t, lanes, "mc-lane-free")
	if _, rest, _ := strings.Cut(lanes, `data-issue="2"`); strings.Contains(rest, `class="at"`) || !strings.Contains(rest, ">—<") {
		t.Error("a stage that the project does not list has a place in it")
	}

	// A run without a lane is said once more where the numbers are.
	o = fixture(t)
	o.Writable = true
	record(t, o, runSpec{id: "starting", slug: o.Only, pid: 2147480001, issue: 4, live: true})
	page := Build(t.Context(), o).Dashboard()
	wants(t, panel(t, page), 1, "1 live · 0 of 4 lanes held")
	wants(t, page, 1, "a run is going without a lane")

	// A known reason keeps its own words, once, and a newer run takes it away.
	o = fixture(t)
	o.Writable = true
	put(t, filepath.Join(o.State, "state.json"), `{"ts":"2026-12-07T11:00:00Z","run":{"active":false,"started":"2026-12-07T10:00:00Z","end":"stop reason=config-unreadable"}}`)
	for i := range 5 {
		record(t, o, runSpec{id: fmt.Sprint("bad", i), slug: o.Only, pid: 2147480010 + i, issue: 20 + i, result: "failed:config-unreadable", marks: "ended", ago: time.Duration(i+1) * time.Hour})
	}
	lanes = panel(t, Build(t.Context(), o).Dashboard())
	if strings.Count(lanes, "Failed startup: settings unreadable. Fix the project&#x27;s settings file, then run again.") != 3 || !strings.Contains(lanes, "and 2 more failed runs") {
		t.Errorf("failures\n%s", lanes)
	}
	record(t, o, runSpec{id: "next", slug: o.Only, pid: 2147480030, issue: 20, live: true, ago: time.Minute})
	lanes = panel(t, Build(t.Context(), o).Dashboard())
	lacks(t, lanes, "<b>#20 · acme/repo</b> · Failed")
	wants(t, lanes, 1, "<b>#21 · acme/repo</b> · Failed", "and 1 more failed run<")
}

// The spec asks for each figure once and for every title to stay with the
// repository it came from, whatever the slug looks like.
func TestFiguresSpeakOnceAndTitlesStayTheirs(t *testing.T) {
	t.Run("AC1 shows free capacity once", func(t *testing.T) {
		o := fixture(t)
		o.Writable = true
		holdLane(t, o, o.State, "a", o.Root+"-lane-1", "qa", 19, os.Getpid())
		record(t, o, runSpec{id: "one", slug: o.Only, pid: os.Getpid(), issue: 19, worktree: o.Root + "-lane-1", stage: "qa", live: true})
		page := Build(t.Context(), o).Dashboard()
		wants(t, page, 1, "<b>3 lanes free</b>", "1 live · 1 of 4 lanes held")
		lacks(t, page, "· 3 free", ">3 free</em>")
		if n := strings.Count(page, "lanes free</b>"); n != 1 {
			t.Errorf("%d figures say a lane is free", n)
		}
	})
	t.Run("AC1 names what a run without a lane waits for", func(t *testing.T) {
		o := fixture(t)
		o.Writable = true
		for i, lane := range []string{"a", "b", "c"} {
			tree := fmt.Sprintf("%s-lane-%d", o.Root, i+1)
			holdLane(t, o, o.State, lane, tree, "qa", 20+i, os.Getpid())
			record(t, o, runSpec{id: lane, slug: o.Only, pid: os.Getpid(), issue: 20 + i, worktree: tree, stage: "qa", live: true})
		}
		record(t, o, runSpec{id: "ci", slug: o.Only, pid: 2147480001, issue: 30, stage: "wait-ci", live: true})
		page := Build(t.Context(), o).Dashboard()
		wants(t, page, 4, "4 live · 3 of 4 lanes held", "3 lanes, 1 run without a lane", "Waiting for CI, no lane held", "<b>1 lane free</b>")
		lacks(t, page, "1 starting")
	})
	t.Run("AC2 gives the header one lanes ratio that the phone keeps", func(t *testing.T) {
		o := fixture(t)
		o.Writable = true
		holdLane(t, o, o.State, "a", o.Root+"-lane-1", "qa", 19, os.Getpid())
		chip := Build(t.Context(), o).LanesChip()
		for _, want := range []string{`data-piece="lanes-live"`, `<span class="lane-slash">/</span>4`, `<span class="wide-label"> lanes live</span>`} {
			if strings.Count(chip, want) != 1 {
				t.Errorf("the header chip lacks %q once: %s", want, chip)
			}
		}
	})
	t.Run("AC1 keeps each title with the repository it came from", func(t *testing.T) {
		for i, c := range []struct{ slug, want, other string }{
			{"acme/api.v1", "Dotted api", "Underscored api"},
			{"acme/api_v1", "Underscored api", "Dotted api"},
		} {
			one := fixture(t)
			one.Writable = true
			meta := filepath.Join(filepath.Dir(one.Home), ".cache", "talos", "meta")
			put(t, filepath.Join(meta, "acme%2Fapi%2Ev1.issue.42"), "Dotted api\n")
			put(t, filepath.Join(meta, "acme%2Fapi_v1.issue.42"), "Underscored api\n")
			one.Only = c.slug
			name := fmt.Sprintf("title%d", i)
			tree := one.Root + "-lane-" + name
			holdLane(t, one, one.State, name, tree, "qa", 42, os.Getpid())
			record(t, one, runSpec{id: name, slug: c.slug, pid: os.Getpid(), issue: 42, worktree: tree, stage: "qa", live: true})
			page := Build(t.Context(), one).Dashboard()
			wants(t, page, 1, "<b>#42</b>", "<span>"+c.want+"</span>")
			lacks(t, page, "<span>"+c.other+"</span>")
		}
	})
}

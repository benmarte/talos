package history

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/control"
)

var base = time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)

// home is a made-up Talos home with run folders and event logs.
type home struct {
	t     *testing.T
	dir   string
	index *Index
	slugs []string
	urls  map[string]string
}

type past struct {
	id, slug, stage, result, log string
	issue, pid                   int
	start                        time.Time
	last                         time.Duration // 0: no end is marked
	hidden, copied               bool
}

func newHome(t *testing.T, slugs ...string) *home {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &home{t: t, dir: dir, slugs: slugs}
	h.index = &Index{Store: control.Store{Home: dir}, Projects: func(context.Context) ([]Project, error) {
		var out []Project
		for _, slug := range h.slugs {
			out = append(out, Project{Slug: slug, URL: "/map/" + slug + ".html", Log: h.events(slug), Root: filepath.Join(dir, "work", slug),
				Title: func(n int) string {
					b, _ := os.ReadFile(filepath.Join(dir, "titles", slug, fmt.Sprint(n)))
					return string(b)
				},
				Issue: func(n int) string { return fmt.Sprintf("https://code.test/%s/issues/%d", slug, n) },
				Pull:  func(n int) string { return fmt.Sprintf("https://code.test/%s/pull/%d", slug, n) }})
		}
		return out, nil
	}}
	return h
}

func (h *home) events(slug string) string {
	return filepath.Join(h.dir, "events", slug, "events.jsonl")
}

func (h *home) put(path, text string) {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *home) title(slug string, n int, text string) {
	h.put(filepath.Join(h.dir, "titles", slug, fmt.Sprint(n)), text)
}

func id(n int) string { return fmt.Sprintf("%032x", 0xabc000000+n) }

func (h *home) run(p past) string {
	h.t.Helper()
	dir := filepath.Join(h.dir, "run-control", p.id)
	info, _ := json.Marshal(map[string]any{"id": p.id, "slug": p.slug, "worktree": filepath.Join(h.dir, "work", p.slug), "pid": p.pid, "watcher": p.pid + 1,
		"issue": p.issue, "owner": "marker-owner", "visible": !p.hidden, "detached": false, "started": p.start.UnixNano()})
	h.put(filepath.Join(dir, "info"), string(info))
	for _, d := range []string{filepath.Dir(dir), dir} {
		if err := os.Chmod(d, 0700); err != nil {
			h.t.Fatal(err)
		}
	}
	h.put(filepath.Join(dir, "live"), "")
	if p.log == "" {
		p.log = fmt.Sprintf("admitted %d\n", p.issue)
	}
	h.put(filepath.Join(dir, "log"), p.log)
	if p.stage != "" {
		h.put(filepath.Join(dir, "stage"), p.stage+"\n")
	}
	if p.result != "" {
		h.put(filepath.Join(dir, "result"), p.result+"\n")
	}
	at := func(name string, t time.Time) {
		if err := os.Chtimes(filepath.Join(dir, name), t, t); err != nil {
			h.t.Fatal(err)
		}
	}
	if !p.copied {
		at("live", p.start)
	}
	if p.last != 0 {
		h.put(filepath.Join(dir, "ended"), "")
		at("ended", p.start.Add(p.last))
	}
	return p.id
}

// rows appends events of one driver. Each is "+<seconds> <json without ts and run_id>".
func (h *home) rows(slug string, pid int, began time.Time, start time.Time, lines ...string) {
	h.t.Helper()
	var out strings.Builder
	for _, line := range lines {
		var after int
		at, body, _ := strings.Cut(line, " ")
		if _, err := fmt.Sscanf(at, "+%d", &after); err != nil {
			h.t.Fatal(err)
		}
		fmt.Fprintf(&out, `{"ts":%q,`, start.Add(time.Duration(after)*time.Second).UTC().Format(time.RFC3339))
		if pid > 0 {
			fmt.Fprintf(&out, `"run_id":"%d-%s",`, pid, began.UTC().Format("20060102T150405Z"))
		}
		out.WriteString(body[1:] + "\n")
	}
	path := h.events(slug)
	old, _ := os.ReadFile(path)
	h.put(path, string(old)+out.String())
}

func (h *home) list(q Query) *List {
	h.t.Helper()
	l, err := h.index.List(h.t.Context(), q)
	if err != nil {
		h.t.Fatal(err)
	}
	return l
}

func (h *home) detail(run string) *Detail {
	h.t.Helper()
	d, err := h.index.Detail(h.t.Context(), run, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	return d
}

func texts(d *Detail) string {
	var out []string
	for _, f := range d.Facts {
		out = append(out, f.Mark+":"+f.Text)
	}
	return strings.Join(out, "\n")
}

func names(d *Detail) string {
	var out []string
	for _, s := range d.Steps {
		text := s.Name + "/" + s.Tone + "/"
		if s.Seconds == nil {
			text += "?"
		} else {
			text += fmt.Sprint(*s.Seconds)
		}
		out = append(out, text)
	}
	return strings.Join(out, " ")
}

func TestMergedRunShowsOnlyWhatIsRecorded(t *testing.T) {
	h := newHome(t, "acme/shop")
	h.title("acme/shop", 471, "Cache product images\n")
	h.run(past{id: id(1), slug: "acme/shop", issue: 471, stage: "merge 471", result: "ok:merged", pid: 4711, start: base, last: 42 * time.Minute,
		log: "admitted 471\nplanner 471\nmerge 471\nok:merged\n"})
	h.rows("acme/shop", 4711, base.Add(-3*time.Second), base,
		`+1 {"event":"stage_start","role":"orchestrator","stage":"planner","issue":471,"dispatch_id":"1-1"}`,
		`+181 {"event":"stage_complete","role":"planner","issue":471,"duration_s":180,"dispatch_id":"1-1"}`,
		`+190 {"event":"stage_start","role":"orchestrator","stage":"developer","issue":471,"dispatch_id":"1-2"}`,
		`+1210 {"event":"stage_complete","role":"developer","issue":471,"duration_s":1020,"dispatch_id":"1-2"}`,
		`+1211 {"event":"developer","role":"developer","issue":471,"pr":508,"verdict":"PR_OPENED","dispatch_id":"1-2"}`,
		`+1220 {"event":"stage_start","role":"orchestrator","stage":"qa","issue":471,"pr":508,"dispatch_id":"1-3"}`,
		`+1580 {"event":"stage_complete","role":"qa","issue":471,"duration_s":360,"dispatch_id":"1-3"}`,
		`+1581 {"event":"qa","role":"qa","issue":471,"pr":508,"verdict":"FAIL","dispatch_id":"1-3"}`,
		`+1590 {"event":"stage_start","role":"orchestrator","stage":"developer","issue":471,"pr":508,"dispatch_id":"1-4"}`,
		`+1890 {"event":"stage_complete","role":"developer","issue":471,"dispatch_id":"1-4"}`,
		`+1891 {"event":"developer","role":"developer","issue":471,"pr":508,"verdict":"PASS","dispatch_id":"1-4"}`,
		`+1900 {"event":"qa","role":"qa","issue":471,"pr":508,"verdict":"PASS"}`,
		`+2000 {"event":"reviewer","role":"reviewer","issue":471,"pr":508,"verdict":"APPROVED"}`,
		`+2500 {"event":"merged","role":"orchestrator","issue":471,"pr":508}`)
	l := h.list(Query{})
	if len(l.Rows) != 1 || l.Counts["merged"] != 1 || l.Counts["all"] != 1 {
		t.Fatalf("%+v", l)
	}
	r := l.Rows[0]
	if r.Result != Merged || r.Reason != "Merge of pull request #508 is recorded" || r.Issue != 471 || r.PR != 508 || r.Title != "Cache product images" ||
		r.Seconds == nil || *r.Seconds != 42*60 || r.PRURL != "https://code.test/acme/shop/pull/508" || r.Started != "2026-12-26T15:00:00Z" {
		t.Errorf("%+v", r)
	}
	d := h.detail(r.Run)
	for _, want := range []string{"yes:Pull request #508 merged", "yes:QA passed after one fix round", "yes:Review approved"} {
		if !strings.Contains(texts(d), want) {
			t.Errorf("missing %q in\n%s", want, texts(d))
		}
	}
	if got := names(d); got != "Plan/plain/180 Build/done/1020 QA/fix/360 Fix/fix/300" {
		t.Error(got)
	}
}

func TestResultsAreToldApart(t *testing.T) {
	for _, c := range []struct {
		name, result string
		last         time.Duration
		rows         []string
		want         Result
		reason       string
	}{
		{"a driver that says merged without a record", "ok:merged", time.Minute, nil, Completed, "The run reported a merge, but no merge record can be tied to it"},
		{"a merge row without a pull request", "ok:none", time.Minute, []string{`+5 {"event":"merged","issue":7}`}, Completed, "Nothing was left to do, no merge recorded"},
		{"a normal end", "ok:finished", time.Minute, nil, Completed, "Run ended normally, no merge recorded"},
		{"an unknown word", "ok:marker-code", time.Minute, nil, Completed, "Ended without an error, no merge recorded"},
		{"checks still running", "ok:ci", time.Minute, nil, Waiting, "Its checks were still running"},
		{"a question", "ok:owner", time.Minute, []string{`+5 {"event":"blocked","issue":7,"summary":"one page or two?"}`}, Blocked, "Needs an answer: one page or two?"},
		{"a failure", "failed:marker-code", time.Minute, nil, Failed, "Ended with an error"},
		{"a failure after fixes", "failed:driver-exited", time.Minute, []string{
			`+1 {"event":"qa","role":"qa","issue":7,"verdict":"FAIL"}`, `+2 {"event":"developer","role":"developer","issue":7,"verdict":"PASS"}`,
			`+3 {"event":"qa","role":"qa","issue":7,"verdict":"FAIL"}`}, Failed, "QA still found problems after one fix round. The run ended without saying why"},
		{"a stop", "stop-requested", time.Minute, nil, Stopped, "Stopped on request after its current step"},
		{"a stop now", "aborted", time.Minute, nil, Stopped, "Stopped at once on request"},
		{"an interrupt", "interrupted", time.Minute, nil, Interrupted, "Interrupted before it could finish"},
		{"no result", "", time.Minute, nil, Interrupted, "Cut off: the run left no result"},
		{"no result and no watcher", "", 0, nil, Interrupted, "Cut off: the run left no result"},
		{"a merge, then a failure", "failed:merge-failed", time.Minute, []string{`+5 {"event":"merged","issue":7,"pr":9}`}, Merged,
			"Merge of pull request #9 is recorded. Then: a merge failed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHome(t, "acme/api")
			h.run(past{id: id(1), slug: "acme/api", issue: 7, result: c.result, pid: 500, start: base, last: c.last})
			h.rows("acme/api", 500, base, base, append([]string{`+0 {"event":"stage_start","role":"orchestrator","stage":"qa","issue":7}`}, c.rows...)...)
			r := h.list(Query{}).Rows[0]
			if r.Result != c.want || r.Reason != c.reason {
				t.Errorf("got %s %q", r.Result, r.Reason)
			}
			if (r.Seconds == nil) != (c.last == 0) {
				t.Errorf("duration %v", r.Seconds)
			}
		})
	}
}

func TestRowsOfAnotherProcessAreNeverAttached(t *testing.T) {
	merge := `+60 {"event":"merged","issue":7,"pr":9}`
	for _, c := range []struct {
		name  string
		pid   int
		began time.Duration // before the record
		start time.Duration
		want  Result
	}{
		{"its own", 500, 2 * time.Second, 0, Merged},
		{"a long wait before admission", 500, 3 * time.Hour, 0, Merged},
		{"another process", 501, 0, 0, Completed},
		{"no process", 0, 0, 0, Completed},
		{"an earlier process with the same number", 500, 5 * time.Hour, -5 * time.Hour, Completed},
		{"a process that outlived the record", 500, 0, 9 * time.Hour, Completed},
		{"a later process with the same number", 500, -5 * time.Hour, 5 * time.Hour, Completed},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHome(t, "acme/api")
			h.run(past{id: id(1), slug: "acme/api", issue: 7, result: "ok:finished", pid: 500, start: base, last: 10 * time.Minute})
			h.rows("acme/api", c.pid, base.Add(-c.began), base.Add(c.start), merge)
			if r := h.list(Query{}).Rows[0]; r.Result != c.want || r.Known != (c.want == Merged) {
				t.Errorf("%+v", r)
			}
		})
	}
	// Two records that the same rows fit: neither gets them.
	h := newHome(t, "acme/api")
	for n := range 2 {
		h.run(past{id: id(n), slug: "acme/api", issue: 7, result: "ok:finished", pid: 500, start: base, last: 10 * time.Minute})
	}
	h.rows("acme/api", 500, base, base, merge)
	if l := h.list(Query{}); l.Counts["completed"] != 2 {
		t.Errorf("%+v", l.Counts)
	}
	// A log of another project says nothing about this one.
	h = newHome(t, "acme/api", "acme/shop")
	h.run(past{id: id(1), slug: "acme/api", issue: 7, result: "ok:finished", pid: 500, start: base, last: 10 * time.Minute})
	h.rows("acme/shop", 500, base, base, merge)
	if l := h.list(Query{}); l.Counts["completed"] != 1 {
		t.Errorf("%+v", l.Counts)
	}
}

func TestLaterMergeIsSaidAndNotClaimed(t *testing.T) {
	h := newHome(t, "acme/api")
	h.run(past{id: id(1), slug: "acme/api", issue: 7, result: "ok:ci", pid: 500, start: base, last: 10 * time.Minute})
	h.rows("acme/api", 500, base, base, `+60 {"event":"developer","role":"developer","issue":7,"pr":9,"verdict":"PR_OPENED"}`)
	h.rows("acme/api", 0, base, base, `+7200 {"event":"merged","issue":7,"pr":9}`, `+7201 {"event":"merged","issue":7,"pr":10}`)
	r := h.list(Query{}).Rows[0]
	if r.Result != Waiting || !strings.HasSuffix(r.Reason, "Pull request #9 was merged by another run or by hand") {
		t.Errorf("%+v", r)
	}
}

func TestQueueRunNamesEveryIssue(t *testing.T) {
	h := newHome(t, "acme/api")
	h.run(past{id: id(1), slug: "acme/api", stage: "wait-none 0", result: "ok:none", pid: 500, start: base, last: 50 * time.Minute})
	h.rows("acme/api", 500, base, base, `+60 {"event":"merged","issue":7,"pr":9}`, `+600 {"event":"merged","issue":8,"pr":10}`,
		`+700 {"event":"stage_start","role":"orchestrator","stage":"qa","issue":11}`)
	l := h.list(Query{})
	r := l.Rows[0]
	if r.Result != Merged || r.Issue != 8 || r.PR != 10 || r.Others != 2 || r.Reason != "Merge of pull request #10 is recorded, and one more merge" {
		t.Errorf("%+v", r)
	}
	for _, q := range []string{"#7", "9", "#11", "acme"} {
		if h.list(Query{Search: q}).Total != 1 {
			t.Errorf("search %q", q)
		}
	}
	if d := texts(h.detail(r.Run)); !strings.Contains(d, "Pull request #9 merged for issue #7") || !strings.Contains(d, "also worked on #7, #11") {
		t.Error(d)
	}
}

func TestEndIsUnknownInACopiedHome(t *testing.T) {
	h := newHome(t, "acme/api")
	h.run(past{id: id(1), slug: "acme/api", issue: 7, result: "ok:finished", pid: 500, start: base, last: 10 * time.Minute, copied: true})
	h.run(past{id: id(2), slug: "acme/api", issue: 8, result: "ok:finished", pid: 600, start: base.Add(-time.Hour), last: 10 * time.Minute, copied: true})
	h.rows("acme/api", 600, base.Add(-time.Hour), base.Add(-time.Hour), `+300 {"event":"run_end","role":"orchestrator","issue":8,"reason":"finished"}`)
	rows := h.list(Query{}).Rows
	if rows[0].Seconds != nil || rows[0].Ended != "" {
		t.Errorf("a file time of the copy became the end: %+v", rows[0])
	}
	if rows[1].Seconds == nil || *rows[1].Seconds != 300 {
		t.Errorf("the logged end is not used: %+v", rows[1])
	}
}

func TestThousandsArePagedInAStableOrder(t *testing.T) {
	h := newHome(t, "acme/api", "acme/shop")
	const n = 3000
	for i := range n {
		slug, result := "acme/api", "ok:finished"
		if i%3 == 0 {
			slug = "acme/shop"
		}
		if i%5 == 0 {
			result = "failed:x"
		}
		// Ten runs share each start.
		h.run(past{id: id(i), slug: slug, issue: i + 1, result: result, pid: 1000 + i, start: base.Add(time.Duration(i/10) * time.Minute), last: time.Minute})
	}
	h.title("acme/shop", 301, "Needle in the list")
	seen := map[int]bool{}
	first := h.list(Query{})
	if first.Total != n || first.Pages != n/PageSize || first.Counts["failed"] != n/5 || first.Counts["completed"] != n-n/5 {
		t.Fatalf("%+v", first.Counts)
	}
	last := ""
	for page := 1; page <= first.Pages; page++ {
		l := h.list(Query{Page: page})
		if len(l.Rows) != PageSize || l.Page != page {
			t.Fatalf("page %d has %d rows", page, len(l.Rows))
		}
		for _, r := range l.Rows {
			if last != "" && r.Started > last || seen[r.Issue] {
				t.Fatalf("page %d: %s after %s, or twice", page, r.Started, last)
			}
			seen[r.Issue], last = true, r.Started
		}
		if page == 40 {
			again := h.list(Query{Page: page})
			for i := range again.Rows {
				if again.Rows[i].Run != l.Rows[i].Run {
					t.Fatal("equal starts changed places")
				}
			}
			page = first.Pages - 40
			seen, last = map[int]bool{}, ""
		}
	}
	if l := h.list(Query{Page: 1 << 30}); l.Page != l.Pages || len(l.Rows) == 0 {
		t.Error("a page beyond the end is not the last one")
	}
	l := h.list(Query{Project: "acme/shop", Result: Failed})
	if l.Total != n/15 || l.Counts["all"] != n/3 || l.Counts["failed"] != l.Total || l.Rows[0].Project != "acme/shop" {
		t.Errorf("%+v", l.Counts)
	}
	if l := h.list(Query{Search: "needle LIST"}); l.Total != 1 || l.Counts["all"] != 1 || l.Rows[0].Issue != 301 {
		t.Errorf("%+v", l)
	}
	if l := h.list(Query{Search: "#30"}); l.Total != 1 || l.Rows[0].Issue != 30 {
		t.Error("#30 also found other numbers")
	}
	begin := time.Now()
	for range 5 {
		h.list(Query{Page: 7})
	}
	if spent := time.Since(begin); spent > 5*time.Second {
		t.Errorf("five answers over %d runs took %s", n, spent)
	}
}

func TestNewerRunsWaitForTheReader(t *testing.T) {
	h := newHome(t, "acme/api")
	for i := range 30 {
		h.run(past{id: id(i), slug: "acme/api", issue: i + 1, result: "ok:finished", pid: 1000 + i, start: base.Add(time.Duration(i) * time.Minute), last: time.Minute})
	}
	before := h.list(Query{Page: 2})
	h.run(past{id: id(99), slug: "acme/api", issue: 99, result: "ok:finished", pid: 1099, start: base.Add(time.Hour), last: time.Minute})
	held := h.list(Query{Page: 2, AsOf: before.AsOf})
	if held.Newer != 1 || held.Total != 30 || held.Rows[0] != before.Rows[0] && held.Rows[0].Run != before.Rows[0].Run {
		t.Errorf("newer %d total %d", held.Newer, held.Total)
	}
	if now := h.list(Query{}); now.Newer != 0 || now.Total != 31 || now.Rows[0].Issue != 99 {
		t.Errorf("%+v", now)
	}
}

func TestOnlyKnownVisibleFinishedRunsAreReached(t *testing.T) {
	h := newHome(t, "acme/api", "acme/shop")
	h.run(past{id: id(1), slug: "acme/api", issue: 1, result: "ok:finished", pid: 500, start: base, last: time.Minute})
	h.run(past{id: id(2), slug: "acme/shop", issue: 2, result: "ok:finished", pid: 501, start: base, last: time.Minute})
	h.run(past{id: id(3), slug: "acme/api", issue: 3, result: "ok:finished", pid: 502, start: base, last: time.Minute, hidden: true})
	h.run(past{id: id(4), slug: "other/private", issue: 4, result: "ok:finished", pid: 503, start: base, last: time.Minute})
	all := h.list(Query{})
	if all.Total != 2 || len(all.Notes) != 1 || strings.Contains(fmt.Sprint(all), "other/private") {
		t.Fatalf("%+v", all)
	}
	shop := func(slug string) bool { return slug == "acme/shop" }
	mine := h.list(Query{Allow: shop})
	if mine.Total != 1 || len(mine.Projects) != 1 || len(mine.Notes) != 0 {
		t.Errorf("%+v", mine)
	}
	refused := func(name string, err error) {
		if !errors.Is(err, ErrUnknown) || err.Error() != ErrUnknown.Error() {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, err := h.index.List(t.Context(), Query{Allow: shop, Project: "acme/api"})
	refused("a project out of reach", err)
	_, err = h.index.List(t.Context(), Query{Project: "../acme/api"})
	refused("a path", err)
	// The handles of the hidden and the unlisted run are known here, not there.
	tries := map[string]string{"hidden": h.index.handle(id(3)), "unlisted": h.index.handle(id(4)), "a raw ID": id(1), "nothing": "",
		"a path": "../../../../etc/passwd", "a path of the right length": "../../run-control/active", "unknown": strings.Repeat("A", 24)}
	for _, r := range all.Rows {
		if r.Project == "acme/api" {
			tries["another project's"] = r.Run
		}
	}
	for name, run := range tries {
		allow := shop
		if name != "another project's" {
			allow = nil
		}
		_, err := h.index.Detail(t.Context(), run, allow)
		refused(name, err)
		_, err = h.index.Log(t.Context(), run, allow)
		refused(name, err)
	}
	// A folder that somebody else could have written is not read any more.
	run := mine.Rows[0].Run
	if err := os.Chmod(filepath.Join(h.dir, "run-control", id(2), "info"), 0644); err != nil {
		t.Fatal(err)
	}
	_, err = h.index.Log(t.Context(), run, nil)
	refused("a record open to others", err)
}

func TestLogsSayWhatIsWrong(t *testing.T) {
	h := newHome(t, "acme/api")
	h.run(past{id: id(1), slug: "acme/api", issue: 7, result: "ok:ci", pid: 500, start: base, last: time.Minute,
		log: "admitted 7\ndeveloper 7\nwait-ci 7\n<script>alert(1)</script> & \x1b[31mred\nfailed:marker-code\nok:ci\n"})
	run := h.list(Query{}).Rows[0].Run
	path := filepath.Join(h.dir, "run-control", id(1), "log")
	read := func() *Log {
		t.Helper()
		l, err := h.index.Log(t.Context(), run, nil)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	want := "Run started, issue #7\nBuild started, issue #7\nWaiting for checks, issue #7\n<script>alert(1)</script> & [31mred\nEnded with an error\nEnded: its checks were still running"
	if got := read(); got.State != "ok" || strings.Join(got.Lines, "\n") != want {
		t.Errorf("%s\n%s", got.State, strings.Join(got.Lines, "\n"))
	}
	state := func(want string) *Log {
		t.Helper()
		got := read()
		if got.State != want || (want != "cut") != (len(got.Lines) == 0) || got.Note == "" || strings.Contains(got.Note, h.dir) {
			t.Errorf("want %s, got %s %q with %d lines", want, got.State, got.Note, len(got.Lines))
		}
		return got
	}
	h.put(path, strings.Repeat("developer 7\n", 5000))
	long := state("cut")
	if size := len(strings.Join(long.Lines, "\n")); size > 64<<10 || len(long.Lines) > 1400 {
		t.Errorf("%d lines, %d bytes", len(long.Lines), size)
	}
	h.put(path, "")
	state("empty")
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	state("unreadable")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	state("missing")
	secret := filepath.Join(h.dir, "secret")
	h.put(secret, "marker-secret")
	if err := os.Symlink(secret, path); err != nil {
		t.Fatal(err)
	}
	state("unreadable")
}

func TestNothingPrivateLeaves(t *testing.T) {
	h := newHome(t, "acme/api")
	sha := "0123456789abcdef0123456789abcdef01234567"
	token := "gh" + "p_" + strings.Repeat("Z9", 18)
	dirty := "see /Users/marker/key and " + h.dir + "/x at " + sha + " or a1b2c3d with " + token + " MARKER_ENV=1 https://me:marker-pw@host.test password: marker-pass a@marker.test but keep GET /api/items and acme/shop"
	h.title("acme/api", 7, dirty)
	h.run(past{id: id(1), slug: "acme/api", issue: 7, stage: "marker-stage 7", result: "failed:marker-code", pid: 500, start: base, last: time.Minute,
		log: "admitted 7\n" + dirty + "\nfailed:marker-code\n"})
	h.run(past{id: id(2), slug: "acme/api", issue: 7, result: "ok:owner", pid: 501, start: base.Add(-time.Hour), last: time.Minute})
	h.rows("acme/api", 501, base.Add(-time.Hour), base.Add(-time.Hour), `+1 {"event":"blocked","role":"orchestrator","issue":7,"summary":`+string(must(json.Marshal(dirty)))+`,"model":"marker-model","profile":"marker-profile","head":"`+sha+`"}`,
		`+2 {"event":"qa","role":"qa","issue":7,"verdict":"marker-verdict","sha":"`+sha+`","runner":"marker-runner"}`)
	var out strings.Builder
	l := h.list(Query{})
	out.Write(must(json.Marshal(l)))
	for _, r := range l.Rows {
		out.Write(must(json.Marshal(h.detail(r.Run))))
		log, err := h.index.Log(t.Context(), r.Run, nil)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(must(json.Marshal(log)))
	}
	text := out.String()
	for _, marker := range []string{"marker", "MARKER", h.dir, sha, sha[:12], "a1b2c3d", token, id(1), id(2), "failed:", "ok:"} {
		if i := strings.Index(text, marker); i >= 0 {
			t.Errorf("%q leaves: %s", marker, text[max(0, i-60):min(len(text), i+60)])
		}
	}
	if !strings.Contains(text, "GET /api/items and acme/shop") {
		t.Error("harmless words were withheld too")
	}
}

func must(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}

func TestUnsafeOrMissingHome(t *testing.T) {
	h := newHome(t, "acme/api")
	if l := h.list(Query{}); l.Total != 0 || len(l.Rows) != 0 || l.Rows == nil {
		t.Errorf("%+v", l)
	}
	runs := filepath.Join(h.dir, "run-control")
	if err := errors.Join(os.Mkdir(runs, 0700), os.Chmod(runs, 0755)); err != nil { // whatever the umask is
		t.Fatal(err)
	}
	if _, err := h.index.List(t.Context(), Query{}); err == nil {
		t.Error("a run folder open to others was read")
	}
}

func TestLongLogsAreReadFromTheEnd(t *testing.T) {
	h := newHome(t, "acme/api")
	h.run(past{id: id(1), slug: "acme/api", issue: 7, result: "ok:merged", pid: 500, start: base, last: 10 * time.Minute})
	h.run(past{id: id(2), slug: "acme/api", issue: 8, result: "ok:merged", pid: 501, start: base.Add(time.Hour), last: 10 * time.Minute})
	h.rows("acme/api", 500, base, base, `+1 {"event":"merged","issue":7,"pr":70}`)
	line := `{"event":"other","text":"` + strings.Repeat("x", 1000) + "\"}\n"
	old, _ := os.ReadFile(h.events("acme/api"))
	h.put(h.events("acme/api"), string(old)+strings.Repeat(line, LogBytes/len(line)+10))
	h.rows("acme/api", 501, base.Add(time.Hour), base.Add(time.Hour), `+1 {"event":"merged","issue":8,"pr":80}`)
	l := h.list(Query{})
	if l.Rows[0].Result != Merged || l.Rows[1].Result != Completed || l.Rows[1].Known {
		t.Errorf("%+v", l.Rows)
	}
	if len(l.Notes) != 1 || !strings.Contains(l.Notes[0], "last 16 MB") {
		t.Error(l.Notes)
	}
}

// A record can change without its folder looking changed: it is read again before a run is opened.
func TestARunIsCheckedAgainWhenItIsOpened(t *testing.T) {
	h := newHome(t, "acme/shop", "acme/api")
	for i, turn := range []string{`"visible":false`, `"slug":"acme/api"`} {
		p := past{id: id(i), slug: "acme/shop", issue: 7, pid: 500, result: "ok:finished", start: base, last: time.Minute}
		h.run(p)
		handle := h.list(Query{}).Rows[0].Run
		if _, err := h.index.Detail(context.Background(), handle, nil); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(h.dir, "run-control", p.id, "info")
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		text = bytes.ReplaceAll(text, []byte(`"visible":true`), []byte(turn))
		if i == 1 {
			text = bytes.Replace(bytes.ReplaceAll(text, []byte(`"slug":"acme/api"`), []byte(`"visible":true`)), []byte(`"slug":"acme/shop"`), []byte(turn), 1)
		}
		h.put(file, string(text))
		if _, err := h.index.Detail(context.Background(), handle, nil); err != ErrUnknown {
			t.Errorf("%s: details: %v", turn, err)
		}
		if _, err := h.index.Log(context.Background(), handle, nil); err != ErrUnknown {
			t.Errorf("%s: log: %v", turn, err)
		}
		os.RemoveAll(filepath.Dir(file))
	}
}

// A folder that never answers costs one wait, and then only what it would have told.
func TestAProjectThatDoesNotAnswerHoldsUpNothing(t *testing.T) {
	h := newHome(t, "acme/shop", "acme/api")
	for i, slug := range h.slugs {
		h.run(past{id: id(i), slug: slug, issue: 7, result: "ok:merged", pid: 500 + i, start: base, last: 10 * time.Minute})
		h.rows(slug, 500+i, base.Add(-2*time.Second), base, `+5 {"event":"merged","issue":7,"pr":9}`)
	}
	free := make(chan struct{})
	h.index.wait = func(path string) {
		if path == h.events("acme/shop") {
			<-free
		}
	}
	ask := func() (map[string]Row, *List, time.Duration) {
		began := time.Now()
		l := h.list(Query{})
		rows := map[string]Row{}
		for _, r := range l.Rows {
			rows[r.Project] = r
		}
		return rows, l, time.Since(began)
	}
	rows, l, took := ask()
	if took < Patience || took > Patience+3*time.Second || rows["acme/api"].Result != Merged || rows["acme/shop"].Result == Merged || rows["acme/shop"].Known ||
		!strings.Contains(strings.Join(l.Notes, " "), "The log of 1 project could not be read now") {
		t.Errorf("first: %v %+v", took, l)
	}
	if _, _, took = ask(); took > time.Second {
		t.Errorf("a stuck read is waited for again: %v", took)
	}
	close(free)
	for end := time.Now().Add(5 * time.Second); rows["acme/shop"].Result != Merged && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		rows, l, _ = ask()
	}
	if rows["acme/shop"].Result != Merged || len(l.Notes) != 0 {
		t.Errorf("after all: %+v", l)
	}
}

// Package history reads the runs that have ended, for a page of their own.
//
// It keeps no store and changes nothing. A run comes from its private folder
// (internal/control), which stays on disk after the run leaves the short list of
// recent ones. Stages, pull requests and merges come from the project's event
// log, and only from rows that carry this very run's process and start time.
// What is not recorded is unknown: nothing is inferred from a run that ended
// well, and a row that fits no run or several belongs to none.
package history

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/control"
)

const (
	// PageSize is how many runs one answer holds.
	PageSize = 25
	// MaxRuns is how many run folders are read, the last changed first.
	MaxRuns = 5000
	// LogBytes is how much of the end of a project's event log is read.
	LogBytes = 16 << 20
	// SearchRunes bounds a search.
	SearchRunes = 100

	titleAge  = time.Minute
	titleKept = 20000
)

// ErrUnknown is the one refusal for a run or a project that does not exist, is
// not shown, is not finished or is not the reader's to see.
var ErrUnknown = errors.New("history: not available")

// Result is how a run ended, as far as its records prove it.
type Result string

const (
	Merged      Result = "merged"
	Completed   Result = "completed"
	Blocked     Result = "blocked"
	Waiting     Result = "waiting"
	Failed      Result = "failed"
	Stopped     Result = "stopped"
	Interrupted Result = "interrupted"
)

// Results in the order in which a page offers them.
var Results = []Result{Merged, Completed, Blocked, Waiting, Failed, Stopped, Interrupted}

var resultWords = map[Result]string{Merged: "Merged", Completed: "Completed", Blocked: "Blocked",
	Waiting: "Waiting for CI", Failed: "Failed", Stopped: "Stopped", Interrupted: "Interrupted"}

// Words is the label of a result.
func (r Result) Words() string { return resultWords[r] }

// Project is one project of the operator's list. Log is its event log, or "", and
// Root its checkout, which is only kept out of what is shown.
// The functions may be nil.
type Project struct {
	Slug, URL, Log, Root string
	Title, Issue, Pull   func(int) string
	Slow                 bool // its checkout did not answer in time, so Log is not known
}

// Index answers for one Talos home. It remembers what it read of finished runs
// and of unchanged logs, in memory only.
type Index struct {
	Store control.Store
	// Projects are those whose runs may be shown at all.
	Projects func(context.Context) ([]Project, error)

	mu      sync.Mutex
	key     []byte
	runs    map[string]*run
	last    int64
	logs    map[string]*journal
	reads   Late[*journal]
	wait    func(path string) // for tests: before a log is opened
	titles  map[titleKey]titleValue
	skipped int
	older   int
}

type run struct {
	folder control.Folder
	rec    control.Record
	ended  time.Time // zero when unknown
	final  bool      // nothing about it can change any more
	seen   int64     // the round in which this index first had it as finished
	handle string
	work   *work
}

type titleKey struct {
	slug  string
	issue int
}
type titleValue struct {
	text string
	read time.Time
}

// Query is one look at the list. A nil Allow admits every listed project.
type Query struct {
	Allow   func(slug string) bool
	Project string
	Search  string
	Result  Result // "" is all of them
	Page    int    // from 1
	AsOf    int64  // the round of an earlier answer: later runs are only counted
}

// Row is one finished run in the list.
type Row struct {
	Run     string `json:"run"` // an opaque name, good for this server's life
	Result  Result `json:"result"`
	Label   string `json:"label"`
	Reason  string `json:"reason"`
	Issue   int    `json:"issue,omitempty"`
	URL     string `json:"url,omitempty"`
	Title   string `json:"title,omitempty"`
	Others  int    `json:"others,omitempty"` // further issues the run worked on
	Project string `json:"project"`
	PR      int    `json:"pr,omitempty"`
	PRURL   string `json:"pr_url,omitempty"`
	Known   bool   `json:"known"` // whether log entries are tied to the run, so that no PR means none
	Started string `json:"started"`
	Ended   string `json:"ended,omitempty"`
	Seconds *int64 `json:"seconds"` // null when unknown
}

// Choice is a project that the filter offers.
type Choice struct {
	Slug string `json:"slug"`
	URL  string `json:"url,omitempty"`
}

// List is one page. Counts follow the search and the project, not the result.
type List struct {
	Rows     []Row          `json:"rows"`
	Total    int            `json:"total"`
	Page     int            `json:"page"`
	Pages    int            `json:"pages"`
	Size     int            `json:"size"`
	Counts   map[string]int `json:"counts"`
	Projects []Choice       `json:"projects"`
	AsOf     int64          `json:"as_of"`
	Newer    int            `json:"newer"`
	Oldest   string         `json:"oldest,omitempty"`
	Notes    []string       `json:"notes,omitempty"`
}

func (ix *Index) handle(id string) string {
	if ix.key == nil {
		ix.key = make([]byte, 32)
		rand.Read(ix.key)
	}
	mac := hmac.New(sha256.New, ix.key)
	mac.Write([]byte(id))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:18])
}

var handleForm = regexp.MustCompile(`^[A-Za-z0-9_-]{24}$`)

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// finished says whether a record is one to show here. A live run belongs to the
// pages that show what goes on now.
func finished(r control.Record) bool {
	return r.Visible && !r.Live() && r.Started > 0 && len(r.Slug) <= 512
}

// refresh brings the runs up to date. Only folders that changed are read again.
func (ix *Index) refresh(ctx context.Context) error {
	folders, older, err := ix.Store.Folders(MaxRuns)
	if err != nil {
		return err
	}
	if ix.runs == nil {
		ix.runs = make(map[string]*run)
	}
	ix.older, ix.skipped = older, 0
	round, fresh := ix.last+1, false
	kept := make(map[string]*run, len(folders))
	for _, folder := range folders {
		if err := ctx.Err(); err != nil {
			return err
		}
		old := ix.runs[folder.ID]
		if old != nil && old.final && old.folder == folder {
			kept[folder.ID] = old
			continue
		}
		rec, err := ix.Store.Status(folder.ID)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				ix.skipped++
			}
			continue
		}
		if !finished(rec) {
			continue
		}
		r := &run{folder: folder, rec: rec, handle: ix.handle(folder.ID)}
		r.ended, _ = ix.Store.EndedAt(rec)
		r.final = rec.Status != control.StatusStale && rec.Status != control.StatusStopFailed
		if old != nil {
			r.seen = old.seen
		} else {
			r.seen, fresh = round, true
		}
		kept[folder.ID] = r
	}
	if fresh {
		ix.last = round
	}
	ix.runs = kept
	return nil
}

// view is the state that one answer is made from: the runs of admitted
// projects, each with its log rows, newest first.
type view struct {
	ix       *Index
	projects map[string]Project
	runs     []*run
	foreign  int
	cut      bool // some log had older rows than were read
	lost     int  // logs that are there and could not be read
}

func (ix *Index) look(ctx context.Context, allow func(string) bool) (*view, error) {
	projects, err := ix.Projects(ctx)
	if err != nil {
		return nil, err
	}
	if err := ix.refresh(ctx); err != nil {
		return nil, err
	}
	v := &view{ix: ix, projects: make(map[string]Project, len(projects))}
	for _, p := range projects {
		if allow == nil || allow(p.Slug) {
			v.projects[p.Slug] = p
		}
	}
	bySlug := make(map[string][]*run)
	for _, r := range ix.runs {
		if _, ok := v.projects[r.rec.Slug]; !ok {
			v.foreign++
			continue
		}
		v.runs = append(v.runs, r)
		bySlug[r.rec.Slug] = append(bySlug[r.rec.Slug], r)
	}
	ix.readJournals(v)
	for slug, runs := range bySlug {
		tie(runs, ix.logs[v.projects[slug].Log])
	}
	slices.SortFunc(v.runs, func(a, b *run) int {
		return cmp.Or(cmp.Compare(b.rec.Started, a.rec.Started), strings.Compare(a.rec.ID, b.rec.ID))
	})
	return v, ctx.Err()
}

func (v *view) title(slug string, issue int) string {
	p := v.projects[slug]
	if p.Title == nil || issue <= 0 {
		return ""
	}
	ix, key, now := v.ix, titleKey{slug, issue}, time.Now()
	if known, ok := ix.titles[key]; ok && now.Sub(known.read) < titleAge {
		return known.text
	}
	if ix.titles == nil || len(ix.titles) >= titleKept {
		ix.titles = make(map[titleKey]titleValue)
	}
	text := Plain(p.Title(issue), 200, p.Root, ix.Store.Home)
	ix.titles[key] = titleValue{text, now}
	return text
}

// local are the places of a run that no text may name.
func (v *view) local(r *run) []string {
	return []string{r.rec.Worktree, v.projects[r.rec.Slug].Root, v.ix.Store.Home, r.rec.ID}
}

func (v *view) row(r *run) Row {
	p := v.projects[r.rec.Slug]
	s := v.story(r)
	row := Row{Run: r.handle, Result: s.result, Label: s.result.Words(), Reason: s.reason, Issue: s.issue,
		Title: v.title(p.Slug, s.issue), Others: s.others, Known: r.work != nil, Project: p.Slug, PR: s.pr,
		Started: stamp(time.Unix(0, r.rec.Started)), Ended: stamp(s.ended)}
	if p.Issue != nil && s.issue > 0 {
		row.URL = p.Issue(s.issue)
	}
	if p.Pull != nil && s.pr > 0 {
		row.PRURL = p.Pull(s.pr)
	}
	if !s.ended.IsZero() {
		seconds := int64(s.ended.Sub(time.Unix(0, r.rec.Started)).Seconds())
		row.Seconds = &seconds
	}
	return row
}

// matches looks for every word of a search in what the row shows. "#12" is an
// issue or a pull request and nothing that merely contains it.
func (r Row) matches(words []string) bool {
	text := strings.ToLower(r.Title + " " + r.Project)
	for _, word := range words {
		n, err := strconv.Atoi(strings.TrimPrefix(word, "#"))
		number := err == nil && n > 0 && (n == r.Issue || n == r.PR)
		if !number && (strings.HasPrefix(word, "#") && err == nil || !strings.Contains(text, word)) {
			return false
		}
	}
	return true
}

// List answers one page of finished runs.
func (ix *Index) List(ctx context.Context, q Query) (*List, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	v, err := ix.look(ctx, q.Allow)
	if err != nil {
		return nil, err
	}
	if _, ok := v.projects[q.Project]; q.Project != "" && !ok {
		return nil, ErrUnknown
	}
	last, seen := v.rounds(q.Allow == nil)
	out := &List{Rows: []Row{}, Size: PageSize, Counts: map[string]int{"all": 0}, Projects: []Choice{}, AsOf: last}
	for _, r := range Results {
		out.Counts[string(r)] = 0
	}
	if q.AsOf > 0 && q.AsOf < last {
		out.AsOf = q.AsOf
	}
	for _, p := range v.projects {
		out.Projects = append(out.Projects, Choice{p.Slug, p.URL})
	}
	slices.SortFunc(out.Projects, func(a, b Choice) int { return strings.Compare(a.Slug, b.Slug) })
	words := strings.Fields(strings.ToLower(q.Search))
	var rows []Row
	for _, r := range v.runs {
		if q.Project != "" && r.rec.Slug != q.Project {
			continue
		}
		out.Oldest = stamp(time.Unix(0, r.rec.Started))
		row := v.row(r)
		if len(words) > 0 && !row.matches(words) && !v.otherIssue(r, words) {
			continue
		}
		if seen(r) > out.AsOf {
			if q.Result == "" || row.Result == q.Result {
				out.Newer++
			}
			continue
		}
		out.Counts["all"]++
		out.Counts[string(row.Result)]++
		if q.Result == "" || row.Result == q.Result {
			rows = append(rows, row)
		}
	}
	out.Total = len(rows)
	out.Pages = max(1, (out.Total+PageSize-1)/PageSize)
	out.Page = min(max(1, q.Page), out.Pages)
	from := (out.Page - 1) * PageSize
	out.Rows = append(out.Rows, rows[from:min(from+PageSize, len(rows))]...)
	out.Notes = v.notes(q.Allow == nil)
	return out, nil
}

// rounds is the newest round, and the round of a run. The index counts a round
// whenever some project has finished something, so a reader of a few projects gets
// the count of their own rounds instead.
func (v *view) rounds(all bool) (int64, func(*run) int64) {
	if all {
		return v.ix.last, func(r *run) int64 { return r.seen }
	}
	var own []int64
	for _, r := range v.runs {
		own = append(own, r.seen)
	}
	slices.Sort(own)
	own = slices.Compact(own)
	return int64(len(own)), func(r *run) int64 {
		i, _ := slices.BinarySearch(own, r.seen)
		return int64(i) + 1
	}
}

// otherIssue finds a run by a further issue that it worked on.
func (v *view) otherIssue(r *run, words []string) bool {
	if len(words) != 1 || r.work == nil {
		return false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(words[0], "#"))
	return err == nil && n > 0 && slices.ContainsFunc(r.work.rows, func(e row) bool { return e.issue == n || e.pr == n })
}

func (v *view) notes(all bool) []string {
	var notes []string
	count := func(n int, one, many string) string {
		if n == 1 {
			return "1 " + one
		}
		return strconv.Itoa(n) + " " + many
	}
	if all && v.ix.older > 0 { // how many there are says something about the others
		notes = append(notes, count(v.ix.older, "older run is", "older runs are")+" on disk but not read: this page reads the "+strconv.Itoa(MaxRuns)+" that changed last.")
	}
	if all && v.foreign > 0 {
		notes = append(notes, count(v.foreign, "run belongs", "runs belong")+" to projects that are not in the project list, so they are not shown.")
	}
	if all && v.ix.skipped > 0 {
		notes = append(notes, count(v.ix.skipped, "run record", "run records")+" could not be read or trusted, so they are not shown.")
	}
	if v.cut {
		notes = append(notes, "Stages and pull requests come from the last "+strconv.Itoa(LogBytes>>20)+" MB of a project's log, so older runs may show less.")
	}
	if v.lost > 0 {
		notes = append(notes, "The log of "+count(v.lost, "project", "projects")+" could not be read now, so stages, pull requests and merges are unknown there.")
	}
	return notes
}

// find is the run of a handle, read again from its folder: what the list knew
// may be out of date, and a handle never leads anywhere but to a listed run.
func (ix *Index) find(ctx context.Context, handle string, allow func(string) bool) (*view, *run, error) {
	if !handleForm.MatchString(handle) {
		return nil, nil, ErrUnknown
	}
	v, err := ix.look(ctx, allow)
	if err != nil {
		return nil, nil, err
	}
	for _, r := range v.runs {
		if !hmac.Equal([]byte(r.handle), []byte(handle)) {
			continue
		}
		rec, err := ix.Store.Status(r.rec.ID)
		if err != nil || !finished(rec) || rec.Slug != r.rec.Slug {
			break
		}
		return v, r, nil
	}
	return nil, nil, ErrUnknown
}

// Detail is one run, on request.
func (ix *Index) Detail(ctx context.Context, handle string, allow func(string) bool) (*Detail, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	v, r, err := ix.find(ctx, handle, allow)
	if err != nil {
		return nil, err
	}
	return v.detail(r), nil
}

// Log is the run's own log, on request: at most 16 KiB, as plain lines.
func (ix *Index) Log(ctx context.Context, handle string, allow func(string) bool) (*Log, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	v, r, err := ix.find(ctx, handle, allow)
	if err != nil {
		return nil, err
	}
	text, err := ix.Store.Log(r.rec.ID)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return &Log{State: "missing", Note: "This run's log is no longer there. The run itself is still recorded above."}, nil
	case err != nil:
		return &Log{State: "unreadable", Note: "This run's log is there but cannot be read: its owner, its permissions or its text are not what Talos writes."}, nil
	case strings.TrimSpace(text) == "":
		return &Log{State: "empty", Note: "This run's log is empty."}, nil
	}
	out := &Log{State: "ok", Lines: plainLog(text, v.local(r)...)}
	if len(text) > logLimit-utf8.UTFMax {
		out.State, out.Note = "cut", "Only the first 16 KB is shown. The log goes on after this."
	}
	return out, nil
}

// logLimit is what control.Store.Log reads.
const logLimit = 16 << 10

// Log is the answer to a request for a run's log. Lines are plain text.
type Log struct {
	State string   `json:"state"` // ok, cut, empty, missing or unreadable
	Note  string   `json:"note,omitempty"`
	Lines []string `json:"lines,omitempty"`
}

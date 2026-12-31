package history

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"regexp"
	"strconv"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/events"
)

const (
	rowsPerRun = 2000
	mergesKept = 50000
	// actsPerRun and actsKept bound the stage events that are kept for the Agent
	// activity of a run, and of a whole log.
	actsPerRun = 3000
	actsKept   = 200000
)

// journal is what one event log says about driven runs.
type journal struct {
	info   fs.FileInfo
	cut    bool
	failed bool
	byPID  map[int][]*work
	merges map[mergeKey][]merge
	acts   int // stage events kept in all works
}

// work is the rows of one driver process, by the ID that the driver gives every
// event: its process number and the second at which it began.
type work struct {
	id          string // the driver's run ID, which every row of the work carries
	since       time.Time
	first, last time.Time
	rows        []row
	over        bool           // more rows than are kept
	acts        []events.Event // the stage events, cut down to the fields that Agent activity reads
	actsOver    bool           // more stage events than are kept
	owner       *run
	shared      bool // fits more than one run
}

type row struct {
	kind, role, stage, verdict, reason, summary, dispatch string
	issue, pr                                             int
	at                                                    time.Time
	seconds                                               int64 // -1 when unrecorded
}

type mergeKey struct{ issue, pr int }
type merge struct {
	at time.Time
	by *work
}

// The two implementations write the same form, 4711-20261227T101200Z.
var driverID = regexp.MustCompile(`^([1-9][0-9]{0,9})-([0-9]{8}T[0-9]{6}Z)$`)

// kinds are the rows that say something about a run. A role's own row, whose
// name is the role, is one too.
var kinds = map[string]bool{"stage_start": true, "stage_complete": true, "stage_interrupted": true, "merged": true,
	"pr-opened": true, "blocked": true, "budget-blocked": true, "run_end": true, "issue-closed": true}

func (j *journal) add(e events.Event, works map[string]*work) {
	kind, role := e.Kind(), e.Role()
	wanted := kinds[kind] || kind != "" && kind == role
	if !wanted && !activityKind(kind, role) {
		return
	}
	at, ok := e.Time()
	if !ok {
		return
	}
	number := func(key string) int {
		n, ok := e.Int(key)
		if !ok || n < 0 || n >= 1<<31 {
			return 0
		}
		return int(n)
	}
	word := func(key string) string { s, _ := e.Text(key); return s }
	r := row{kind: kind, role: role, stage: word("stage"), verdict: word("verdict"), reason: word("reason"),
		dispatch: word("dispatch_id"), issue: number("issue"), pr: number("pr"), at: at, seconds: -1}
	if n, ok := e.Int("duration_s"); ok && n >= 0 && n < 1<<31 {
		r.seconds = n
	}
	if kind == "blocked" || kind == "budget-blocked" || r.verdict == "BLOCKED" {
		r.summary = word("summary")
		if len(r.summary) > 1024 {
			r.summary = r.summary[:1024]
		}
	}
	var by *work
	id := word("run_id")
	if m := driverID.FindStringSubmatch(id); m != nil {
		by = works[id]
		if by == nil {
			pid, err := strconv.Atoi(m[1])
			since, bad := time.Parse("20060102T150405Z", m[2])
			if err == nil && bad == nil {
				by = &work{id: id, since: since, first: at, last: at}
				works[id] = by
				j.byPID[pid] = append(j.byPID[pid], by)
			}
		}
	}
	if by != nil {
		if at.Before(by.first) {
			by.first = at
		}
		if at.After(by.last) {
			by.last = at
		}
		if wanted {
			if len(by.rows) < rowsPerRun || kind == "merged" || kind == "run_end" {
				by.rows = append(by.rows, r)
			} else {
				by.over = true
			}
		}
		if activityKind(kind, role) {
			if len(by.acts) < actsPerRun && j.acts < actsKept {
				by.acts = append(by.acts, activityEvent(e))
				j.acts++
			} else {
				by.actsOver = true
			}
		}
	}
	if key := (mergeKey{r.issue, r.pr}); wanted && kind == "merged" && r.issue > 0 && r.pr > 0 && len(j.merges) < mergesKept {
		j.merges[key] = append(j.merges[key], merge{at, by})
	}
}

func readJournal(path string) *journal {
	j := &journal{byPID: map[int][]*work{}, merges: map[mergeKey][]merge{}}
	works := map[string]*work{}
	var err error
	j.cut, j.info, err = events.Scan(path, LogBytes, func(e events.Event) { j.add(e, works) })
	j.failed = err != nil && !errors.Is(err, events.ErrNoLog)
	return j
}

func (j *journal) current(path string) bool {
	now, err := os.Lstat(path)
	if j.info == nil {
		return !j.failed && errors.Is(err, fs.ErrNotExist)
	}
	return err == nil && os.SameFile(now, j.info) && now.Size() == j.info.Size() && now.ModTime().Equal(j.info.ModTime()) &&
		now.Mode() == j.info.Mode() && now.Sys().(*syscall.Stat_t).Uid == j.info.Sys().(*syscall.Stat_t).Uid
}

// readJournals reads the logs that changed. A project that does not answer
// counts as one whose log cannot be read, until it does.
func (ix *Index) readJournals(v *view) {
	next := make(map[string]*journal)
	for _, p := range v.projects {
		if p.Slow {
			v.lost++
		}
		if p.Log == "" || next[p.Log] != nil {
			continue
		}
		path, old := p.Log, ix.logs[p.Log]
		next[path] = &journal{failed: true}
		ix.reads.Start(path, func() *journal {
			if ix.wait != nil {
				ix.wait(path)
			}
			if old != nil && old.current(path) {
				return old
			}
			return readJournal(path)
		})
	}
	for path := range next {
		if j, ok := ix.reads.Take(path, Patience); ok {
			next[path] = j
		} else if old := ix.logs[path]; old != nil {
			next[path] = old
		}
	}
	for _, j := range next {
		v.cut = v.cut || j.cut
		if j.failed {
			v.lost++
		}
	}
	// A reader who may see fewer projects does not make the others' logs unread.
	for path, j := range ix.logs {
		if next[path] == nil && len(next) < 1000 {
			next[path] = j
		}
	}
	ix.logs = next
}

// tie gives each run the rows of its own process, or none. The process number
// can come back, so the times have to fit as well: the driver began before its
// record, and wrote every row after the record began and before it was closed.
func tie(runs []*run, j *journal) {
	for _, r := range runs {
		r.work = nil
	}
	if j == nil {
		return
	}
	for _, works := range j.byPID {
		for _, w := range works {
			w.owner, w.shared = nil, false
		}
	}
	for _, r := range runs {
		started := time.Unix(0, r.rec.Started).Truncate(time.Second)
		var found *work
		fits := 0
		for _, w := range j.byPID[r.rec.PID] {
			if w.since.After(started.Add(time.Second)) || w.first.Before(started.Add(-time.Second)) ||
				!r.ended.IsZero() && w.last.After(r.ended.Add(time.Minute)) {
				continue
			}
			if w.owner != nil {
				w.shared = true
			}
			found = w
			fits++
		}
		if fits == 1 {
			found.owner, r.work = r, found
		}
	}
	for _, r := range runs {
		if r.work != nil && r.work.shared {
			r.work = nil
		}
	}
}

// laterMerge is a merge of the same issue and pull request that this run did
// not record itself.
func (v *view) laterMerge(r *run, issue, pr int) time.Time {
	j := v.ix.logs[v.projects[r.rec.Slug].Log]
	if j == nil || issue <= 0 || pr <= 0 {
		return time.Time{}
	}
	var at time.Time
	for _, m := range j.merges[mergeKey{issue, pr}] {
		if (r.work == nil || m.by != r.work) && m.at.After(time.Unix(0, r.rec.Started)) && (at.IsZero() || m.at.Before(at)) {
			at = m.at
		}
	}
	return at
}

func role(r row) string { return cmp.Or(r.stage, r.role) }

// Package mission builds the read-only observations behind Mission Control.
package mission

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/router"
)

type Options struct {
	Home, Only, Root, State, Log, ServerRoot string
	Env                                      []string
	Now                                      time.Time
	Remote, Writable, Live                   bool
	DisableLog                               bool
	History                                  bool // link to the finished runs: only where the reader may open them
	Shared                                   []SharedLane
	Unlinked                                 []string
	Entries                                  map[string]Entry
	Links                                    map[string]string
	// Overview is markup that the server made for this reader, shown under Lanes
	// and Needs you: the latest finished runs and, for an admin, who has access.
	// Each part links to its full page. It replaces the box that only links.
	Overview string
}

type SharedLane struct {
	Repo, Worktree, Stage, Runner, Profile, Provider, Model, StartedAt, UpdatedAt string
	Issue, PR, PID, N                                                             int
}

type lane struct {
	SharedLane
	participating, visiting bool
}

type Facts struct {
	Events        []events.Event
	Places        map[int]string
	InFlight      []int
	BudgetStopped map[int]bool
	ObserverLast  map[string][2]string
	Stages        []string
	When          map[string][]string
	Problem       string
	Running       bool
}

type metadata struct {
	Updated, Provider string
	Read              string `json:"state_read"`
}
type project struct {
	Facts
	slug, root, state, issueBase, titlePrefix, failure   string
	visitor, qaLast                                      bool
	order                                                *[publicSteps]int // see stepOrder
	cfg                                                  *config.Config
	meta                                                 metadata
	lanes                                                []lane
	issues                                               map[int]*issue
	observers                                            map[observerKey]finding
	last                                                 time.Time
	weekTokens, weekMerged, flight, needs, waits, queued int
	rounds                                               rounds

	// shown is what the Live pipeline draws of this project, in its order: the
	// stages its policy runs (see runs), none when it could not be read.
	// resolved says it was read, so a stage it knows, not in shown, is off.
	shown    []string
	resolved bool
}
type rounds struct{ total, clean, fixes int }

func (r rounds) share() int { return percent(r.clean, r.total) }

type issueRef struct {
	p *project
	n int
}
type eventRef struct {
	p              *project
	e              events.Event
	observerFailed bool
}
type laneRef struct {
	p *project
	lane
}
type average struct{ count, total int }
type Deck struct {
	opt                    Options
	home                   string
	slugs, unread, flow    []string
	live, invalid          []string // the Live pipeline's stages; the flows it could not read
	when                   map[string][]string
	projects, visible      []*project
	all                    []eventRef
	lanes                  []laneRef
	waits, blocked         []issueRef
	controls               []control.Record
	drivers                []*control.Record // the run of each held lane, or nil
	loose                  []looseRun
	maxLanes, cached, runs int
	running                bool
	latest                 time.Time
	merges, tokens         [30]int
	byRole                 map[string]int
	durations              map[string]average // of the stages each project runs
	rounds                 rounds
}

var defaultFlow = router.DefaultPolicy().Stages

func envValue(env []string, key string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], key+"="); ok {
			return v
		}
	}
	return ""
}
func (p *project) value(k string) string {
	if p.cfg == nil {
		return ""
	}
	v, _ := p.cfg.Text(k)
	return v
}
func (p *project) resolve(role, name string) string {
	own := "agents.roles." + role + "."
	if v := p.value(own + name); v != "" {
		return v
	}
	if profile := p.value(own + "profile"); profile != "" {
		base := "agents.profiles." + profile + "."
		return cmp.Or(p.value(base+"roles."+role+"."+name), p.value(base+name))
	}
	return p.value("agents." + name)
}

// A Fleet draw may include several projects pointing to the same log.
// Keep one observation per path, even when projects load concurrently.
type logCache struct{ paths sync.Map }

func (c *logCache) read(path string) []events.Event {
	load, _ := c.paths.LoadOrStore(path, sync.OnceValue(func() []events.Event {
		rows, _, _ := events.Read(path)
		return rows
	}))
	return load.(func() []events.Event)()
}
func (p *project) load(root, state, log string, now time.Time, shared []SharedLane, logs *logCache, disableLog bool) {
	p.root = root
	if state == "" {
		common := filepath.Join(root, ".git")
		if info, err := os.Lstat(common); err == nil && info.Mode().IsRegular() {
			if dir, err := events.CommonDir(root); err == nil {
				common = dir
			}
		}
		state = filepath.Join(common, "talos")
	}
	p.state = state
	p.Stages = defaultFlow
	path := events.DefaultPath
	if p.cfg != nil {
		if v, ok := p.cfg.Text("events.path"); ok {
			path = v
		}
		if flow, err := router.PolicyFromLookup(p.cfg.Get); err == nil {
			p.Stages, p.When, p.qaLast = flow.Stages, flow.When, flow.QALast
			// A file that does not parse leaves its layer out, and the run
			// refuses to start (config-unreadable): no switch of it is known.
			if p.readable() {
				p.shown, p.resolved = p.runs(flow), true
			}
		} else {
			p.Problem = err.Error()
			if e, ok := err.(*router.FlowError); ok {
				p.Problem = "flow-invalid reason=" + e.Reason + " stage=" + e.Stage
			}
			if raw := p.value("pipeline.stages"); raw != "" {
				p.Stages = strings.Fields(strings.ReplaceAll(raw, `\n`, " "))
			}
			// No policy says which agent is on, so none is drawn: not even
			// one the flow names and no policy knows. The panel says why
			// and the issues go under Elsewhere.
		}
	}
	// Only an explicit local map invocation may supply an absolute log. A
	// checkout-selected path must remain inside its own Git common directory.
	if !disableLog {
		if log == "" && path != "" && !filepath.IsAbs(path) {
			log, _ = events.ResolvePath(filepath.Dir(state), path)
		}
		if log != "" {
			p.Events = logs.read(log)
		}
	}
	p.judge(now, shared)
	p.readObservers()
}

func known(s string) bool { return slices.Contains(defaultFlow, s) }

// readable is the run's own test before it starts (engine admission).
func (p *project) readable() bool { return p.cfg != nil && len(p.cfg.LoadErrors()) == 0 }

// runs is the stages the run dispatches, in the policy's order: the ones its
// role switches leave on (router.PolicyFromLookup's Enabled, defaults and
// layers included), and threat only with a risk area to look for, as
// walker.needsThreat asks and the Settings page says ("off: no risk areas").
// A stage_when condition does not turn a stage off.
func (p *project) runs(flow *router.StagePolicy) []string {
	areas := strings.TrimSpace(p.value("pipeline.risk_areas")) != ""
	var out []string
	for _, s := range flow.Stages {
		if flow.Enabled[s] && (s != router.StageThreat || areas) {
			out = append(out, s)
		}
	}
	return out
}

// shows says how the Live pipeline takes this project's stage s: on, its own
// node; off, nowhere, since the project's policy turned it off; neither, under
// Elsewhere, as no policy of this project places it.
func (p *project) shows(s string) (on, off bool) {
	on = s == "merge" || slices.Contains(p.shown, s)
	return on, !on && p.resolved && known(s)
}

// named says whether the Live pipeline may name stage s of this project: not
// an agent that is off or whose project's policy could not be read.
func (p *project) named(s string) bool {
	on, _ := p.shows(s)
	return on || !known(s)
}

// Records uses the settings page's already-resolved configuration.
func Records(root string, cfg *config.Config, now time.Time) Facts {
	if root == "" {
		return Facts{Stages: defaultFlow}
	}
	p := project{cfg: cfg}
	p.load(root, "", "", now.UTC(), nil, &logCache{}, false)
	return p.Facts
}
func (o Options) environment(slug string) []string {
	entry := o.Entries[slug]
	own := o.ServerRoot != "" && filepath.Clean(o.ServerRoot) == filepath.Clean(cmp.Or(entry.Root, o.Root))
	pointer := entry.Config
	if own || o.Only != "" && o.ServerRoot == "" {
		pointer = cmp.Or(envValue(o.Env, "PIPELINE_CONFIG"), pointer)
	}
	pointer = cmp.Or(o.Links[slug], pointer)
	out := make([]string, 0, len(o.Env)+2)
	for _, line := range o.Env {
		k, _, _ := strings.Cut(line, "=")
		if k == "TALOS_HOME" || k == "PIPELINE_CONFIG" || !own && (o.Only == "" || o.ServerRoot != "") && config.CheckoutVariable(k) {
			continue
		}
		out = append(out, line)
	}
	if pointer != "" {
		out = append(out, "PIPELINE_CONFIG="+pointer)
	}
	return append(out, "TALOS_HOME="+o.Home)
}
func Build(ctx context.Context, opt Options) *Deck {
	if opt.Now.IsZero() {
		opt.Now = time.Now()
	}
	opt.Now = opt.Now.UTC()
	if opt.Remote {
		opt.Writable = false
		opt.Shared = nil
		opt.Links = nil
	}
	d := &Deck{opt: opt, home: envValue(opt.Env, "HOME"), byRole: map[string]int{}, durations: map[string]average{}, when: map[string][]string{}}
	if opt.Live {
		// Records only, never a log. A page that only shows gets the same rows
		// without the ID or a way to stop one; see stop().
		d.controls = control.Store{Home: opt.Home}.List(opt.Only, true)
	}
	meta := map[string]metadata{}
	for slug, e := range opt.Entries {
		if opt.Only != "" && slug != opt.Only {
			continue
		}
		var m metadata
		json.Unmarshal(e.Raw, &m)
		meta[slug] = m
	}
	d.slugs = slices.Sorted(maps.Keys(meta))
	slices.SortStableFunc(d.slugs, func(a, b string) int { return strings.Compare(meta[b].Updated, meta[a].Updated) })
	if opt.Only != "" {
		d.slugs = []string{opt.Only}
	}
	shared := map[string][]SharedLane{}
	var order []string
	for _, l := range opt.Shared {
		if _, ok := shared[l.Repo]; !ok {
			order = append(order, l.Repo)
		}
		shared[l.Repo] = append(shared[l.Repo], l)
	}
	var logs logCache
	loaded := make([]*project, len(d.slugs))
	read := func(j int) {
		slug := d.slugs[j]
		root := opt.Entries[slug].Root
		var state, log string
		if opt.Only != "" {
			root = cmp.Or(opt.Root, root)
			state, log = opt.State, opt.Log
		}
		if st, err := os.Stat(root); err != nil || !st.IsDir() {
			return
		}
		p := &project{slug: slug, meta: meta[slug]}
		p.cfg, _ = config.Load(ctx, root, opt.environment(slug))
		p.load(root, state, log, opt.Now, shared[slug], &logs, opt.DisableLog)
		p.links(opt.Env, d.home)
		loaded[j] = p
	}
	if len(loaded) == 1 {
		read(0)
	} else if len(loaded) > 1 {
		var wg sync.WaitGroup
		workers := min(8, len(loaded))
		wg.Add(workers)
		for offset := range workers {
			go func() {
				defer wg.Done()
				for j := offset; j < len(loaded) && ctx.Err() == nil; j += workers {
					read(j)
				}
			}()
		}
		wg.Wait()
	}
	if opt.Remote { // only what the list of projects shows anyway
		d.controls = slices.DeleteFunc(d.controls, func(r control.Record) bool {
			return !slices.ContainsFunc(loaded, func(p *project) bool { return p != nil && p.slug == r.Slug })
		})
	}
	seen := map[string]bool{}
	var extras []string
	for _, p := range loaded {
		if p == nil {
			continue
		}
		slug := p.slug
		if !p.readable() {
			d.unread = append(d.unread, slug)
		} else if p.Problem != "" {
			d.invalid = append(d.invalid, slug+" ("+p.Problem+")")
		}
		delete(shared, slug)
		for _, r := range d.controls {
			if r.Slug == slug && r.Live() {
				p.failure = ""
				break
			}
		}
		d.projects = append(d.projects, p)
		d.visible = append(d.visible, p)
		maxl, err := strconv.Atoi(p.value("run.max_lanes"))
		if err != nil || maxl < 1 || maxl > 1000 {
			maxl = 4
		}
		d.maxLanes += maxl
		for _, s := range p.Stages {
			if !seen[s] && !slices.Contains(defaultFlow, s) {
				extras = append(extras, s)
			}
			seen[s] = true
		}
		for s, v := range p.When {
			if _, ok := d.when[s]; !ok && slices.Contains(p.shown, s) {
				d.when[s] = v
			}
		}
		d.aggregate(p)
	}
	if d.maxLanes == 0 {
		d.maxLanes = 4
	}
	if opt.Only == "" {
		for _, slug := range order {
			if len(shared[slug]) == 0 {
				continue
			}
			p := &project{slug: slug, visitor: true, Facts: Facts{Places: map[int]string{}, Running: true, Stages: defaultFlow}}
			for _, l := range shared[slug] {
				p.lanes = append(p.lanes, lane{l, true, true})
				p.Places[l.Issue] = l.Stage
				seen[l.Stage] = true
				// No config of its own: a stage it holds a live lane at is on.
				if known(l.Stage) && !slices.Contains(p.shown, l.Stage) {
					p.shown = append(p.shown, l.Stage)
				}
			}
			d.visible = append(d.visible, p)
		}
	}
	if opt.Only != "" && len(d.projects) > 0 {
		d.flow = d.projects[0].Stages
		d.live = d.projects[0].shown
	} else {
		for _, s := range defaultFlow {
			if seen[s] {
				d.flow = append(d.flow, s)
			}
		}
		d.flow = append(d.flow, extras...)
		// The Live pipeline: every stage a visible project runs, in the
		// same order. One that each project turned off has no node.
		on := map[string]bool{}
		for _, p := range d.visible {
			for _, s := range p.shown {
				on[s] = true
			}
		}
		d.live = slices.DeleteFunc(slices.Clone(d.flow), func(s string) bool { return !on[s] })
	}
	for _, p := range d.visible {
		d.running = d.running || p.Running
		for _, l := range p.lanes {
			d.lanes = append(d.lanes, laneRef{p, l})
		}
	}
	d.placeRuns()
	slices.SortStableFunc(d.all, func(a, b eventRef) int { return strings.Compare(text(a.e, "ts"), text(b.e, "ts")) })
	slices.SortStableFunc(d.blocked, func(a, b issueRef) int {
		x, y := a.p.issues[a.n].since, b.p.issues[b.n].since
		if x.IsZero() != y.IsZero() {
			if x.IsZero() {
				return 1
			}
			return -1
		}
		return x.Compare(y)
	})
	return d
}
func parse(s string) time.Time {
	t, _ := time.Parse("2006-01-02T15:04:05", s[:min(19, len(s))])
	return t
}
func day(t, now time.Time) int {
	if t.IsZero() {
		return -1
	}
	return 29 + int(t.Truncate(24*time.Hour).Sub(now.Truncate(24*time.Hour))/(24*time.Hour))
}

// text is a scalar field as v0.29.0 prints it. Zero and false read as absent
// there, and so does a list or a mapping.
func text(e events.Event, k string) string {
	switch v := e[k].(type) {
	case string:
		return v
	case bool:
		if !v {
			return ""
		}
	case json.Number:
		if n, err := v.Float64(); err == nil && n == 0 {
			return ""
		}
	default:
		return ""
	}
	s, _ := e.Key(k)
	return s
}
func (d *Deck) aggregate(p *project) {
	last := map[int]int{}
	for _, e := range p.Events {
		at := len(d.all)
		d.all = append(d.all, eventRef{p, e, false})
		if n, ok := e.Int("issue"); ok {
			if gate(e.Role()) && verdict(e) {
				delete(last, int(n))
				v := text(e, "verdict")
				if (v == "CHANGES" || v == "FINDINGS" || v == "FAIL") && !failureSummary(text(e, "summary")) {
					last[int(n)] = at
				}
			} else if e.Kind() == "blocked" {
				if i, ok := last[int(n)]; ok && observerReason.MatchString(text(e, "summary")) {
					d.all[i].observerFailed = true
				}
				delete(last, int(n))
			}
		}
		if e.Kind() == "stage_complete" {
			d.runs++
		}
		t := parse(text(e, "ts"))
		if t.After(p.last) {
			p.last = t
		}
		idx := day(t, d.opt.Now)
		tokens, ok := e.Int("tokens")
		if idx >= 0 && idx < 30 {
			d.tokens[idx] += int(tokens)
		}
		if idx < 23 {
			continue
		}
		cache, _ := e.Int("cache_read_tokens")
		d.cached += int(cache)
		role := cmp.Or(e.Role(), text(e, "stage"), "?")
		if ok {
			p.weekTokens += int(tokens)
			d.byRole[role] += int(tokens)
		}
		if seconds, ok := e.Int("duration_s"); ok && slices.Contains(p.shown, role) {
			v := d.durations[role]
			v.count++
			v.total += int(seconds)
			d.durations[role] = v
		}
	}
	for _, n := range slices.Sorted(maps.Keys(p.issues)) {
		i := p.issues[n]
		if i.stuck {
			d.blocked = append(d.blocked, issueRef{p, n})
			p.needs++
		}
		if i.wait {
			d.waits = append(d.waits, issueRef{p, n})
			p.waits++
		}
		if i.mergedAt.IsZero() {
			continue
		}
		idx := day(i.mergedAt, d.opt.Now)
		if idx >= 0 && idx < 30 {
			d.merges[idx]++
		}
		if i.mergedAt.After(d.latest) {
			d.latest = i.mergedAt
		}
		if idx >= 23 {
			p.weekMerged++
			if !i.elsewhere {
				p.rounds.total++
				p.rounds.fixes += i.total
				if i.total == 0 {
					p.rounds.clean++
				}
			}
		}
	}
	d.rounds.total += p.rounds.total
	d.rounds.clean += p.rounds.clean
	d.rounds.fixes += p.rounds.fixes
}

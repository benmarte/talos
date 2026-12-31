package mission

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/benmarte/talos/internal/control"
)

// The Lanes panel shows what is live and nothing else: a card for each held
// lane, a compact row for each live run that holds none, and one line for the
// free ones. A run that ended is not in it. Its result and its log are for
// `talos run --list` and `talos run --logs <id>`; the log is not even opened to
// draw a page. A run's ID is only ever an attribute, for the stop control, and
// only where the page may stop the run.

const (
	failureAge    = 72 * time.Hour // how long a failed run asks for attention here
	failuresShown = 3
)

// looseRun is a live run that holds no lane. Without a run record (one that
// keeps itself off the dashboard, or none at all) only its project is known.
type looseRun struct {
	p   *project
	run *control.Record
}

type work struct {
	slug  string
	issue int
}

// placeRuns gives each held lane its driver, once, and keeps the other live runs
// apart: they count as live, never as a held lane.
func (d *Deck) placeRuns() {
	d.drivers = make([]*control.Record, len(d.lanes))
	used := map[string]bool{}
	// One process is one driver, so the process number says it. While a stage
	// changes hands the record and the lane may disagree about the issue or, for
	// a moment, the checkout. Never about both.
	for _, exact := range []bool{true, false} {
		for i, l := range d.lanes {
			for j := range d.controls {
				r := &d.controls[j]
				if d.drivers[i] != nil || used[r.ID] || r.PID != l.PID || r.Slug != l.p.slug || r.Status != control.StatusRunning && r.Status != control.StatusStopRequested {
					continue
				}
				tree, issue := r.Worktree == l.Worktree, r.Issue == l.Issue
				if tree && issue || !exact && (tree || issue) {
					d.drivers[i], used[r.ID] = r, true
				}
			}
		}
	}
	bySlug, known := map[string]*project{}, map[string]bool{}
	for _, p := range d.visible {
		bySlug[p.slug] = p
	}
	for j := range d.controls {
		r := &d.controls[j]
		if !r.Live() {
			continue
		}
		known[r.Slug] = true
		// Another lane of the same process already stands for this run.
		if used[r.ID] || slices.ContainsFunc(d.lanes, func(l laneRef) bool {
			return l.p.slug == r.Slug && l.PID == r.PID && (l.Worktree == r.Worktree || l.Issue == r.Issue)
		}) {
			continue
		}
		p := bySlug[r.Slug]
		if p == nil {
			p = &project{slug: r.Slug}
		}
		d.loose = append(d.loose, looseRun{p, r})
	}
	if d.opt.Live {
		for _, p := range d.visible {
			if p.Running && len(p.lanes) == 0 && !known[p.slug] {
				d.loose = append(d.loose, looseRun{p, nil})
			}
		}
	}
}

// stopsNow reports a stop now under way: its mark is next to the log.
func stopsNow(r *control.Record) bool {
	_, err := os.Lstat(filepath.Join(filepath.Dir(r.Log), "now"))
	return err == nil
}

// doing says what a run that is not at work on a stage does, in fixed words:
// a key, the words and what a person can do about it.
func doing(r *control.Record) (key, words, step string) {
	switch {
	case r.Result != "":
		return "ending", "Finishing", ""
	case r.Status == control.StatusStopRequested && stopsNow(r):
		return "stopping", "Stopping now", ""
	case r.Status == control.StatusStopRequested:
		return "stopping", "Stop requested, ends after this stage", ""
	}
	switch r.Stage {
	case "admitted":
		return "starting", "Starting", ""
	case "ci", "wait-ci", "wait-ci-pending":
		return "waiting-ci", "Waiting for CI", ""
	case "wait-blocked", "wait-owner", "wait-human-merge":
		return "blocked", "Waiting for a person", "See Needs you, or the pull request to merge."
	case "wait-state-unavailable":
		return "state-unavailable", "State unavailable, retrying", failures["state-unavailable"][1]
	case "wait-no-free-lane":
		return "waiting", "Waiting for a free lane", ""
	case "wait-checkout-in-use":
		return "waiting", "Waiting for its checkout", ""
	case "wait-none":
		return "idle", "Idle, no work found", ""
	}
	if strings.HasPrefix(r.Stage, "wait-") {
		return "waiting", "Waiting", ""
	}
	return "", "", ""
}

// ended says why a run that is over still needs someone, or nothing.
func ended(r *control.Record) (key, words, step string) {
	_, reason, _ := strings.Cut(r.Result, ":")
	switch r.Status {
	case control.StatusFailed:
		if f, ok := failures[reason]; ok {
			return reason, f[0], f[1]
		}
		return "failed", "Failed" + show(r.Stage == "admitted", " startup"), "Find its log with talos run --list, then run again."
	case control.StatusInterrupted, control.StatusStale:
		return "interrupted", "Ended without a result", "Check the checkout for unfinished work before running again."
	case control.StatusStopFailed:
		return "interrupted", "Stop not confirmed", "Check the checkout for unfinished work before running again."
	}
	return "", "", ""
}

// failed lists the runs that ended badly and that nothing has followed up: no
// newer run of the same issue (of the project, for a run that had none yet), no
// lane, no merge. An old one is history.
func (d *Deck) failed() []*control.Record {
	var out []*control.Record
	seen := map[work]bool{}
	for j := range d.controls { // newest first
		r := &d.controls[j]
		k := work{r.Slug, r.Issue}
		old := seen[k]
		seen[k], seen[work{r.Slug, 0}] = true, true
		if _, words, _ := ended(r); old || words == "" || d.opt.Now.Sub(time.Unix(0, r.Started)) > failureAge {
			continue
		}
		if r.Issue > 0 && slices.ContainsFunc(d.visible, func(p *project) bool {
			i := p.issues[r.Issue]
			return p.slug == r.Slug && i != nil && (i.live || i.merged)
		}) {
			continue
		}
		out = append(out, r)
	}
	return out
}

// status is what waits or failed with no card to show it.
func (d *Deck) status() string {
	var out strings.Builder
	note := func(key, who, words, step string) {
		fmt.Fprintf(&out, `<p class="mc-note" data-state="%s"><b>%s</b> · %s%s</p>`, key, esc(who), esc(words), esc(show(step != "", ". "+step)))
	}
	failed := d.failed()
	for _, p := range d.projects {
		if p.failure != "" && !slices.ContainsFunc(failed, func(r *control.Record) bool {
			return r.Slug == p.slug && strings.HasSuffix(r.Result, ":"+p.failure)
		}) {
			note(p.failure, p.slug, failures[p.failure][0], failures[p.failure][1])
		}
	}
	for _, r := range failed[:min(failuresShown, len(failed))] {
		key, words, step := ended(r)
		if key == "failed" && !d.opt.Writable {
			step = "" // a page that only shows does not say how to start a run
		}
		note(key, show(r.Issue > 0, "#"+strconv.Itoa(r.Issue)+" · ")+r.Slug, words, step)
	}
	if len(failed) > failuresShown {
		fmt.Fprintf(&out, `<p class="mc-note">and %s</p>`, plural(len(failed)-failuresShown, "more failed run"))
	}
	// A live run that waits for the same issue has a row of its own.
	waits := slices.DeleteFunc(slices.Clone(d.waits), func(w issueRef) bool {
		return slices.ContainsFunc(d.loose, func(l looseRun) bool {
			return l.run != nil && l.run.Slug == w.p.slug && l.run.Issue == w.n
		})
	})
	for _, w := range waits[:min(5, len(waits))] {
		note("waiting-ci", "#"+strconv.Itoa(w.n), w.p.slug+" · Waiting for CI, no lane held", "")
	}
	if len(waits) > 5 {
		fmt.Fprintf(&out, `<p class="mc-note">and %d more waiting for CI</p>`, len(waits)-5)
	}
	return show(out.Len() > 0, `<div class="mc-lane-notes">`+out.String()+`</div>`)
}

// shortRun is the part of a run ID that the stop question names, so two runs
// of one issue cannot be confused there.
func shortRun(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

const chevron = `<svg width="10" height="6" viewBox="0 0 10 6" aria-hidden="true"><path d="M1 1l4 4 4-4" fill="none" stroke="currentColor" stroke-width="1.5"/></svg>`

// stop is the menu that ends a run, and the attributes its request is checked
// against: the ID, and the issue and stage that this card shows. The label is
// what the question before it names. All of it only on a page that may stop runs.
func (d *Deck) stop(r *control.Record) (attrs, menu string) {
	if !d.opt.Writable || d.opt.Remote || r == nil || !r.Live() {
		return "", ""
	}
	who := r.Slug + show(r.Issue > 0, " #"+strconv.Itoa(r.Issue))
	_, words, _ := doing(r)
	attrs = fmt.Sprintf(` data-run="%s" data-seen="%s" data-label="%s"`, esc(r.ID), esc(r.Seen()), esc(who+" · "+cmp.Or(words, stageName(r.Stage))+" · run "+shortRun(r.ID)))
	buttons := `<button type="button" data-stop="now" data-menu-close>Stop now…</button>`
	if r.Status == control.StatusRunning {
		buttons = `<button type="button" data-stop="graceful" data-menu-close>Stop after this stage<small>Keeps finished work</small></button>` + buttons
	} else if stopsNow(r) {
		return attrs, ""
	}
	return attrs, `<details class="mc-menu mc-stop"><summary aria-label="` + esc("Stop "+who) + `">Stop` + chevron + `</summary><div class="mc-pop" role="group" aria-label="` + esc("Stop "+who) + `">` + buttons + `</div></details>`
}

// heldState is said on a card only when its lane does not plainly work.
func (d *Deck) heldState(l laneRef, driver *control.Record) (key, words string) {
	if !d.opt.Live { // a saved page cannot say what works now
		return "", ""
	}
	i := l.p.issues[l.Issue]
	if driver != nil {
		key, words, step := doing(driver)
		if words == "" {
			return "working", ""
		}
		return key, words + show(step != "", ". "+step)
	}
	if !l.participating && i != nil && i.running && i.starts[l.Stage] > 0 {
		return "working", ""
	}
	return "held", "Lane held, stage not confirmed"
}

type step struct {
	name  string
	roles []string
}

// steps is the card's compact track. Every pipeline role maps onto one of five
// steps, so a project's longer or shorter stage list still reads the same:
// Plan (validator, planner, pm, designer, threat), Build (developer, docs),
// QA (qa), Review (reviewer, security, adversarial) and Merge (merge). A role
// that is none of these (a custom stage) leaves no step current.
var steps = []step{
	{"Plan", []string{"validator", "planner", "pm", "designer", "threat"}},
	{"Build", []string{"developer", "docs"}},
	{"QA", []string{"qa"}},
	{"Review", []string{"reviewer", "security", "adversarial"}},
	{"Merge", []string{"merge"}},
}

// track renders the five steps for a lane at role, in the order the project runs
// them (stepOrder). A step shows as done only from done, what the issue's journal
// says finished in this round (issue.finished), never from its place.
func (d *Deck) track(p *project, role string, done [publicSteps]bool) string {
	at := stepOf(role)
	var out strings.Builder
	for _, j := range p.stepOrder() {
		cls := show(j != at && done[j], ` class="on"`) + show(j == at, ` class="at" aria-current="step"`)
		out.WriteString(`<li` + cls + `><i></i><span>` + steps[j].name + `</span></li>`)
	}
	return out.String()
}

var factWord = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,99}$`)

// laneFacts is the compact row of what the lane itself recorded: its number, its
// checkout, the pull request, and the profile, runner, provider and model of
// its launch. A value that is not recorded leaves no pill: nothing is filled in
// from the configuration, which may differ from what runs. Only an operator's
// page, on this machine, shows it: a page that only shows, a remote page and a
// saved file do not say where a checkout is or which account a lane uses.
func (d *Deck) laneFacts(l laneRef, index int) string {
	if !d.opt.Live || !d.opt.Writable || d.opt.Remote {
		return ""
	}
	number := index
	if d.opt.Only != "" && l.N > 0 {
		number = l.N
	}
	var out strings.Builder
	pill := func(kind, text string) {
		if text != "" {
			fmt.Fprintf(&out, `<span data-fact="%s">%s</span>`, kind, esc(text))
		}
	}
	word := func(s string) string {
		if factWord.MatchString(s) {
			return s
		}
		return ""
	}
	pill("lane", "lane "+strconv.Itoa(number))
	if path := d.homePath(l.Worktree); path != "" && !strings.ContainsFunc(path, unicode.IsControl) {
		pill("checkout", path)
	}
	if l.PR > 0 {
		pill("pr", "PR #"+strconv.Itoa(l.PR))
	}
	if profile := word(l.Profile); profile != "" {
		pill("profile", "profile "+profile)
	}
	pill("runner", word(l.Runner))
	pill("provider", word(l.Provider))
	pill("model", word(l.Model))
	return `<p class="mc-pills" data-lane-facts>` + out.String() + `</p>`
}

func (d *Deck) laneHTML(l laneRef, index int, driver *control.Record) string {
	p, role, n := l.p, l.Stage, l.Issue
	listed, progress, pct := slices.Contains(p.Stages, role), 0, "—"
	var done [publicSteps]bool
	if !p.visitor && !l.visiting { // a lane of another machine brings no journal
		done = p.issues[n].finished()
	}
	if listed {
		progress = percentDone(done)
		pct = strconv.Itoa(progress) + "%"
	}
	track := d.track(p, role, done)
	color, extra := "cyan", ""
	var figures []string
	if since := d.since(parse(l.StartedAt), "long"); since != "" {
		figures = append(figures, `<span data-figure="stage" title="In this stage">`+since+`</span>`)
	}
	if !p.visitor && !l.visiting {
		i := p.issues[n]
		if i.total > 0 {
			color = "amber"
			extra = fmt.Sprintf(`<em class="mc-tag">Fix round %d</em>`, i.total)
		}
		if i.tokens > 0 {
			figures = append(figures, fmt.Sprintf(`<span data-figure="tokens" data-value="%d">%s tokens</span>`, i.tokens, short(i.tokens)))
		}
		extra += badge([]*project{p}, n, "")
	}
	key, words := d.heldState(l, driver)
	attrs, menu := d.stop(driver)
	state := show(words != "" || menu != "", `<p class="mc-lane-state"`+show(menu != "", ` role="status"`)+`>`+esc(words)+`</p>`)
	return fmt.Sprintf(`<article class="mc-lane c-%s held" data-lane="%d" data-issue="%d" data-progress="%d"%s%s>`, color, index, n, progress, show(key != "", ` data-state="`+key+`"`), attrs) +
		ring(64, 26, 5, float64(progress), show(listed, strconv.Itoa(progress)+" percent through the stages")+show(!listed, "Stage not in this project's list"), pct) +
		`<div class="mc-lane-main">` + d.lead(p, n) + `<p class="mc-lane-line"><span>` + esc(p.slug+" · "+cmp.Or(stageName(role), "stage not recorded")) + `</span>` + extra + `</p>` + d.laneFacts(l, index) + state + `</div>` +
		`<div class="mc-lane-side">` + menu + show(len(figures) > 0, `<p>`+strings.Join(figures, " · ")+`</p>`) + `</div>` +
		`<ol class="mc-stages">` + track + `</ol></article>`
}

// lead is the first line of a card: the number, linked where the issue has a
// page, and the title where the source has one.
func (d *Deck) lead(p *project, n int) string {
	if n <= 0 {
		return `<h3><span>Next issue</span></h3>`
	}
	title := p.title(n)
	return `<h3>` + p.link(n, "#"+strconv.Itoa(n), "b") + show(title != "", `<span>`+esc(title)+`</span>`) + `</h3>`
}

func (d *Deck) looseHTML(l looseRun) string {
	key, words, step, issue, since := "running", "Run going", "", 0, ""
	if r := l.run; r != nil {
		issue = r.Issue
		if key, words, step = doing(r); words == "" {
			key, words = "working", stageName(r.Stage)
		}
		if r.Started > 0 {
			since = ` · <span title="Since the run began">` + d.since(time.Unix(0, r.Started), "long") + `</span>`
		}
	}
	words += show(key == "starting", ", no lane held yet") + show(key != "starting", ", no lane held")
	attrs, menu := d.stop(l.run)
	lead := `<h3><span>` + esc(l.p.slug) + `</span></h3>`
	if l.run != nil {
		lead = d.lead(l.p, issue)
	}
	return fmt.Sprintf(`<article class="mc-lane c-%s loose" data-lane="none"%s data-state="%s"%s>`, show(key == "blocked" || key == "state-unavailable", "amber")+show(key != "blocked" && key != "state-unavailable", "cyan"), show(issue > 0, fmt.Sprintf(` data-issue="%d"`, issue)), key, attrs) +
		`<i class="mc-dot hollow" aria-hidden="true"></i><div class="mc-lane-main">` + lead + `<p class="mc-lane-line"><span>` + show(l.run != nil, esc(l.p.slug)+` · `) +
		`<span` + show(menu != "", ` role="status"`) + `>` + esc(words) + `</span>` + since + `</span></p>` + show(step != "", `<p class="mc-lane-state">`+esc(step)+`</p>`) + `</div>` +
		`<div class="mc-lane-side">` + menu + `</div></article>`
}

// laneCounts are the panel's numbers. Every held lane has a live process behind
// it, so live is the held lanes and the runs beside them: it is never below held,
// and free is never below zero, also when more lanes are held than configured.
func (d *Deck) laneCounts() (live, held, free int) {
	held = len(d.lanes)
	return held + len(d.loose), held, max(0, d.maxLanes-held)
}

// Group only the display order. The original lane index pairs each card with
// its driver and Stop controls, even when two repositories have the same issue.
func (d *Deck) laneCards(cards *strings.Builder) {
	if d.opt.Only != "" || len(d.lanes)+len(d.loose) < 2 {
		for i, l := range d.lanes {
			cards.WriteString(d.laneHTML(l, i+1, d.drivers[i]))
		}
		for _, l := range d.loose {
			cards.WriteString(d.looseHTML(l))
		}
		return
	}

	type group struct {
		held, loose []int
	}
	groups := make(map[string]*group)
	get := func(slug string) *group {
		if groups[slug] == nil {
			groups[slug] = &group{}
		}
		return groups[slug]
	}
	for i, l := range d.lanes {
		g := get(l.p.slug)
		g.held = append(g.held, i)
	}
	for i, l := range d.loose {
		g := get(l.p.slug)
		g.loose = append(g.loose, i)
	}
	for _, slug := range slices.Sorted(maps.Keys(groups)) {
		g := groups[slug]
		if len(groups) > 1 {
			count := plural(len(g.held), "lane")
			if len(g.loose) > 0 {
				count += " · " + plural(len(g.loose), "run") + " without a lane"
			}
			fmt.Fprintf(cards, `<div class="mc-lane-group" role="group" aria-label="%[1]s"><h3>%[1]s <small>%[2]s</small></h3>`, esc(slug), count)
		}
		for _, i := range g.held {
			cards.WriteString(d.laneHTML(d.lanes[i], i+1, d.drivers[i]))
		}
		for _, i := range g.loose {
			cards.WriteString(d.looseHTML(d.loose[i]))
		}
		if len(groups) > 1 {
			cards.WriteString(`</div>`)
		}
	}
}

func (d *Deck) lanesHTML() string {
	var cards strings.Builder
	d.laneCards(&cards)
	live, held, free := d.laneCounts()
	if free > 0 {
		fmt.Fprintf(&cards, `<p class="mc-lane-free" data-lane="free"><b>%s free</b> <span>New issues start here by themselves.</span></p>`, plural(free, "lane"))
	}
	note := show(d.opt.Live, strconv.Itoa(live)+" live · ") + fmt.Sprintf("%d of %d lanes held · %d free", held, d.maxLanes, free)
	foot := show(strings.Contains(cards.String(), `data-figure="tokens"`), `<p class="mc-foot">Tokens count finished stages; the running stage reports when it ends.</p>`)
	return part("lanes", "mc-panel wide", head("Lanes", note)+d.status()+`<div class="mc-lanes">`+cards.String()+`</div>`+foot)
}

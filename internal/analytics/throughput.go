package analytics

import (
	"math"
	"math/big"
	"slices"
	"sort"
	"strings"
	"time"
)

// Completed engineering per wall-clock hour, from the events log alone. An issue
// counts at its first `engineering_handoff`; nothing else is proof. Beside the
// log's own records two kinds are read that an operator supplies: `ci_timing`
// and `trial_backlog`. An unknown figure is null, never zero.

var (
	// failingVerdicts say by verdict event that the work failed; passingVerdicts
	// pass it again. The full docs stage takes no verdict.
	failingVerdicts = map[string][]string{"qa": {"FAIL", "RESTAMP_FAIL"}, "reviewer": {"CHANGES", "RESTAMP_FAIL"},
		"security": {"FINDINGS", "RESTAMP_FAIL"}, "adversarial": {"FINDINGS", "RESTAMP_FAIL"}, "docs": {"RESTAMP_FAIL"}}
	passingVerdicts = map[string][]string{"qa": {"PASS", "RESTAMP_PASS"}, "reviewer": {"APPROVED", "RESTAMP_PASS"},
		"security": {"CLEAR", "RESTAMP_PASS"}, "adversarial": {"CLEAR", "RESTAMP_PASS"}, "docs": {"RESTAMP_PASS"}}
	rejectedVerdicts = []string{"ALREADY_FIXED", "DUPLICATE", "NEEDS_MORE_INFO", "SECURITY_THREAT"}
	throttleReasons  = []string{"provider-quota", "rate-limited", "provider-failed"}
	noiseReasons     = []string{"environment", "qa-flaky"} // QA stopped on these: the code was not judged
	infraReasons     = slices.Concat(throttleReasons, []string{"verify-timeout", "config-mutated"}, noiseReasons)
	runnerEvents     = []string{"stage_start", "stage_attempt", "stage_complete", "stage_interrupted"}
	markerEvents     = []string{"stage_start", "stage_interrupted"} // the orchestrator's, with the role in `stage`
)

// timed is a record at its instant, in seconds since the epoch.
type timed struct {
	at  float64
	rec Event
}

// issueKey is one issue of one repository. loose holds a repository's records
// that name no issue.
type issueKey struct {
	repo, issue string
	loose       bool
}

func (k issueKey) name() string { return k.repo + "#" + k.issue }

type issueHistory struct {
	key  issueKey
	rows []timed
}

// throughputWindow is [since, until), read with what was known at asOf.
type throughputWindow struct{ since, until, asOf float64 }

func (w throughputWindow) holds(t float64) bool { return w.since <= t && t < w.until }

func (w throughputWindow) object() object {
	return object{{"since", isoSeconds(w.since)}, {"until", isoSeconds(w.until)}, {"as_of", isoSeconds(w.asOf)}}
}

// instantOf reads a recorded time, UTC when it names no offset; nil when it is
// not one. Code hosts write anything from one to seven digits of a second, which
// the scripts read from Python 3.11 on.
func instantOf(v any) *float64 {
	s, ok := v.(string)
	if !ok {
		return nil
	}
	at, _, ok := parseInstant(s)
	if !ok {
		var err error
		if at, err = time.Parse(time.RFC3339Nano, s); err != nil {
			return nil
		}
	}
	seconds := float64(at.UnixMicro()) / 1e6
	return &seconds
}

func isoSeconds(t float64) string {
	return time.UnixMicro(int64(math.RoundToEven(t * 1e6))).UTC().Format("2006-01-02T15:04:05Z")
}

func setOnce(p **float64, at float64) {
	if *p == nil {
		*p = &at
	}
}

func eitherTime(a, b *float64) *float64 {
	if a != nil {
		return a
	}
	return b
}

func isPassing(event string, verdict any) bool {
	if verdict == nil {
		return event == "docs"
	}
	s, ok := verdict.(string)
	return ok && contains(passingVerdicts[event], s)
}

// isDefect says that a record shows handed-off work needing more work.
func isDefect(rec Event) bool {
	switch event := field(rec, "event"); event {
	case "stage_start":
		return field(rec, "stage") == "developer"
	case "queue_eject":
		return true
	default:
		return contains(failingVerdicts[event], field(rec, "verdict")) && field(rec, "reason") != "ci-pending"
	}
}

// throughputLogs groups the records up to asOf by issue in time order, and each
// repository's about no issue apart. A record with no repo takes its log's.
func throughputLogs(logs []Log, asOf float64) (issues, loose []*issueHistory) {
	type row struct {
		timed
		repo string
	}
	var rows []row
	for _, log := range logs {
		own := ""
		for _, rec := range log.Events {
			if truthy(rec["repo"]) {
				own = text(rec["repo"])
				break
			}
		}
		for _, rec := range log.Events {
			at := instantOf(rec["ts"])
			if at == nil || *at > asOf {
				continue
			}
			repo := own
			if truthy(rec["repo"]) {
				repo = text(rec["repo"])
			}
			rows = append(rows, row{timed{*at, rec}, repo})
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].at < rows[j].at })
	seen := map[issueKey]*issueHistory{}
	for _, r := range rows {
		key := issueKey{repo: r.repo, loose: true}
		if truthy(r.rec["issue"]) {
			key = issueKey{repo: r.repo, issue: text(r.rec["issue"])}
		}
		h := seen[key]
		if h == nil {
			h = &issueHistory{key: key}
			seen[key] = h
			if key.loose {
				loose = append(loose, h)
			} else {
				issues = append(issues, h)
			}
		}
		h.rows = append(h.rows, r.timed)
	}
	return issues, loose
}

// isNoise says that record i is a QA FAIL the run stopped on as flaky or
// environment: the issue's next record, past the card's `blocked`, is that
// run_end.
func isNoise(rows []timed, i int) bool {
	if field(rows[i].rec, "event") != "qa" {
		return false
	}
	for _, next := range rows[i+1:] {
		if event := field(next.rec, "event"); event != "blocked" {
			return event == "run_end" && contains(noiseReasons, field(next.rec, "reason"))
		}
	}
	return false
}

// issueCourse is one issue's history, folded. handoff is its first handoff and
// standing the one that began the valid period it is in, nil while invalidated.
type issueCourse struct {
	start, handoff, standing, merged, qaPass, backlog *float64

	failed, rejected        bool
	developerStarts, broken int
	ci                      []*float64 // queued, started and completed, once recorded
	worked                  []float64
}

// followIssue counts a failure once: when it takes the standing handoff away,
// not again for the re-run that repairs it. A noise QA FAIL is no product
// failure: it only holds the handoff until QA passes.
func followIssue(rows []timed) *issueCourse {
	c := &issueCourse{}
	var held *float64
	for i, r := range rows {
		at := r.at
		switch event := field(r.rec, "event"); event {
		case "stage_start":
			setOnce(&c.start, at)
			c.worked = append(c.worked, at)
			if field(r.rec, "stage") == "developer" {
				c.developerStarts++
			}
		case "engineering_handoff":
			setOnce(&c.handoff, at)
			setOnce(&c.standing, at)
		case "validator":
			c.rejected = contains(rejectedVerdicts, field(r.rec, "verdict"))
		case "merged":
			if field(r.rec, "role") == "orchestrator" {
				setOnce(&c.merged, at)
			}
		case "ci_timing":
			c.ci = []*float64{instantOf(r.rec["queued_at"]), instantOf(r.rec["started_at"]), instantOf(r.rec["completed_at"])}
		case "trial_backlog":
			c.backlog = instantOf(r.rec["eligible_since"])
		case "qa":
			if isPassing(event, r.rec["verdict"]) && c.handoff != nil {
				c.standing, held = eitherTime(c.standing, held), nil
				if field(r.rec, "verdict") == "PASS" {
					c.qaPass = &at
				}
			}
		}
		if c.handoff == nil || !isDefect(r.rec) {
			continue
		}
		if isNoise(rows, i) {
			held = eitherTime(c.standing, held)
		} else {
			if c.standing != nil || held != nil {
				c.broken++
			}
			c.failed, held = true, nil
		}
		c.standing, c.qaPass = nil, nil
	}
	return c
}

// ── what every dispatch cost ─────────────────────────────────────────────────

type launchRow struct {
	index    any // int64, or nil
	tokens   *Number
	outcome  string
	duration *Number
}

func (l launchRow) members() object {
	return object{{"attempt_index", l.index}, {"tokens", l.tokens}, {"outcome", l.outcome}, {"duration_s", l.duration}}
}

// dispatchCost is one dispatch, retries included. tokens is its whole cost or
// nil; recorded is what its launches did report, a lower bound.
type dispatchCost struct {
	repo, role, id string // id is "" without a full identity
	issues         []string
	pr             int64 // 0 for none
	at, last       float64

	start                                     Event
	ambiguous, completed, interrupted, passed bool
	verdict                                   any
	launches                                  []*launchRow
	tokens, recorded, duration                *Number
	missing, retries                          int64
	unit, origin                              string
}

func (d *dispatchCost) unitName() any { return orNull(d.unit) }

type costGroup struct {
	repo, run, dispatch string // run and dispatch are "" without a full identity
	rows                []timed
}

func joinKey(rec Event) (run, dispatch string, ok bool) {
	if !matches(runPattern, rec["run_id"]) || !isDispatchID(rec["dispatch_id"]) {
		return "", "", false
	}
	return field(rec, "run_id"), field(rec, "dispatch_id"), true
}

// costGroups are the records of each dispatch. An identity is joined across its
// repository's issues, so one that two issues reuse is a conflict and not two
// charges. A record without one belongs to the last unfinished start of its
// issue and role, and the same completion logged twice is one. A verdict that
// names usage but no launch is kept, to be called unknown.
func costGroups(histories []*issueHistory) []*costGroup {
	var groups []*costGroup
	keyed := map[[3]string]*costGroup{}
	for _, h := range histories {
		type open struct {
			group *costGroup
			ended bool
		}
		current := map[string]open{} // by role: its latest group with no identity
		ended := map[string]bool{}   // the completions with no identity already charged
		for _, r := range h.rows {
			event := field(r.rec, "event")
			_, verdict := verdicts[event]
			launch := contains(runnerEvents, event)
			if !verdict && !launch && event != "stage_effect" {
				continue
			}
			if run, dispatch, ok := joinKey(r.rec); ok {
				key := [3]string{h.key.repo, run, dispatch}
				g := keyed[key]
				if g == nil {
					g = &costGroup{repo: h.key.repo, run: run, dispatch: dispatch}
					keyed[key] = g
					groups = append(groups, g)
				}
				g.rows = append(g.rows, r)
				continue
			}
			if !verdict && !launch {
				continue
			}
			if event == "stage_complete" {
				same := dumps(r.rec, true)
				if ended[same] {
					continue
				}
				ended[same] = true
			}
			role := text(r.rec["role"])
			if contains(markerEvents, event) {
				role = text(r.rec["stage"])
			}
			was := current[role]
			delete(current, role)
			g := was.group
			if g == nil || event == "stage_start" || (was.ended && !verdict) {
				g = &costGroup{repo: h.key.repo}
				groups = append(groups, g)
			}
			g.rows = append(g.rows, r)
			if !verdict {
				current[role] = open{g, event == "stage_complete"}
			}
		}
	}
	return slices.DeleteFunc(groups, func(g *costGroup) bool {
		return !slices.ContainsFunc(g.rows, func(r timed) bool {
			return contains(runnerEvents, field(r.rec, "event")) || measured(r.rec["tokens"]) != nil
		})
	})
}

// spentTokens is the cost of every launch, failed retries included, or nil when
// any launch's cost is unknown. Older records without an identity are charged as
// they stand; they never fill a dispatch's gap. A verdict alone is no launch.
func spentTokens(rows []timed) *Number {
	joined := map[[2]string]*dispatch{}
	tokens := IntNumber(0)
	starts, completions := 0, 0
	for i, r := range rows {
		event := field(r.rec, "event")
		if _, verdict := verdicts[event]; !verdict && event != "stage_effect" && !contains(runnerEvents, event) {
			continue
		}
		if run, id, ok := joinKey(r.rec); ok {
			key := [2]string{run, id}
			d := joined[key]
			if d == nil {
				d = newDispatch()
				joined[key] = d
			}
			if !d.join(r.rec, event, i+1) {
				return nil
			}
			continue
		}
		if _, indexed := r.rec["attempt_index"]; indexed {
			// An indexed launch with no valid join key is not legacy evidence.
			return nil
		}
		switch event {
		case "stage_start":
			starts++
		case "stage_complete", "stage_attempt":
			if event == "stage_complete" {
				completions++
			}
			usage := measured(r.rec["tokens"])
			if usage == nil {
				return nil
			}
			tokens = tokens.plus(*usage)
		}
	}
	if completions < starts {
		return nil
	}
	for _, d := range joined {
		if d.order.has("execution") {
			usage := d.totalUsage()["tokens"]
			if usage == nil {
				return nil
			}
			tokens = tokens.plus(*usage)
			completions++
		} else if d.order.has("start") || len(d.attempts) > 0 || d.usage.size() > 0 {
			return nil
		}
	}
	if completions == 0 {
		return nil
	}
	return &tokens
}

// conflicting says that the records of one full identity cannot be one
// dispatch: it is reused or repeated, or names no valid role or issue.
func (g *costGroup) conflicting() bool {
	if g.run == "" {
		return false
	}
	d := newDispatch()
	for i, r := range g.rows {
		if event := field(r.rec, "event"); event != "stage_interrupted" && !d.join(r.rec, event, i+1) {
			return true
		}
	}
	return false
}

func (g *costGroup) fold() *dispatchCost {
	d := &dispatchCost{repo: g.repo, at: g.rows[0].at, last: g.rows[0].at, ambiguous: g.conflicting(),
		tokens: spentTokens(g.rows), origin: "no_issue"}
	if g.run != "" {
		d.id = g.run + "/" + g.dispatch
	}
	first := g.rows[0].rec
	d.role = text(first["role"])
	if event := field(first, "event"); contains(markerEvents, event) || event == "stage_effect" {
		d.role = text(first["stage"])
	}
	approved, clean := false, false
	best := map[int64]Number{} // the figure of each launch index, -1 for none
	var ends []*Number
	for _, r := range g.rows {
		event := field(r.rec, "event")
		d.at, d.last = min(d.at, r.at), max(d.last, r.at)
		if truthy(r.rec["issue"]) {
			if issue := text(r.rec["issue"]); !contains(d.issues, issue) {
				d.issues = append(d.issues, issue)
			}
		}
		if pr, ok := positive(r.rec["pr"]); ok && d.pr == 0 {
			d.pr = pr
		}
		_, verdict := verdicts[event]
		switch {
		case event == "stage_start":
			if d.start == nil {
				d.start = r.rec
			}
		case contains(runnerEvents, event):
			failed := event == "stage_attempt" || field(r.rec, "verdict") == "FAIL"
			l := &launchRow{tokens: measured(r.rec["tokens"]), outcome: "completed", duration: figureOf(r.rec["duration_s"])}
			slot := int64(-1)
			if index, ok := identity(r.rec["attempt_index"]); ok {
				l.index, slot = index, index
			}
			if event == "stage_interrupted" {
				l.outcome = "interrupted"
			} else if failed {
				l.outcome = "failed"
			}
			d.launches = append(d.launches, l)
			if l.tokens != nil {
				if old, ok := best[slot]; !ok || old.cmp(*l.tokens) < 0 {
					best[slot] = *l.tokens
				}
			}
			if event != "stage_attempt" {
				ends = append(ends, l.duration)
			}
			d.completed = d.completed || event == "stage_complete"
			d.interrupted = d.interrupted || event == "stage_interrupted"
			clean = clean || event == "stage_complete" && !failed
		case verdict:
			d.verdict = r.rec["verdict"]
			approved = approved || field(r.rec, "source") != "hand" && isPassing(event, r.rec["verdict"])
		}
	}
	d.recorded = d.tokens
	if d.recorded == nil && len(best) > 0 {
		sum := IntNumber(0)
		for _, n := range best {
			sum = sum.plus(n)
		}
		d.recorded = &sum
	}
	if len(ends) == 1 {
		d.duration = ends[0] // already spans the dispatch's retries
	}
	d.passed = clean && approved
	known := map[int64]bool{}
	top := int64(0)
	for _, l := range d.launches {
		if index, ok := l.index.(int64); ok {
			known[index] = true
			top = max(top, index)
		}
	}
	if len(known) > 0 {
		d.missing = top - int64(len(known))
	}
	d.retries = max(0, max(top, int64(len(d.launches)))-1)
	return d
}

// usageRow is a transcript's `usage` record, once per agent. It names no
// dispatch.
type usageRow struct {
	key    issueKey
	role   string
	at     float64
	tokens *Number
	rec    Event
}

// costLedger is every dispatch in time order, and the usage records that fit
// none.
//
// A usage record is matched only when an issue and role have as many of them as
// dispatches and no figure or time disagrees: it then fills a missing figure,
// never that of a conflicting identity or another PR, or repeats a known one.
// Usage of a role with no dispatch is a launch of its own, unless only one of
// the two names an issue: they may be the same launch. Any other usage may be
// charged already, so it makes the totals it belongs to unknown.
func costLedger(histories []*issueHistory) (found []*dispatchCost, stray []*usageRow) {
	type place struct {
		key  issueKey
		role string
	}
	byRole := map[place][]*dispatchCost{}
	type anyIssue struct {
		repo, role string
		named      bool
	}
	held := map[anyIssue]bool{}
	for _, g := range costGroups(histories) {
		d := g.fold()
		found = append(found, d)
		held[anyIssue{d.repo, d.role, len(d.issues) > 0}] = true
		for _, issue := range d.issues {
			at := place{issueKey{repo: d.repo, issue: issue}, d.role}
			byRole[at] = append(byRole[at], d)
		}
		if len(d.issues) == 0 {
			at := place{issueKey{repo: d.repo, loose: true}, d.role}
			byRole[at] = append(byRole[at], d)
		}
	}
	agents := newOrdered[[2]string, *usageRow]()
	for _, h := range histories {
		for _, r := range h.rows {
			if field(r.rec, "event") != "usage" {
				continue
			}
			key := [2]string{h.key.repo, "a" + field(r.rec, "agent_id")}
			if key[1] == "a" {
				key[1] = "r" + dumps(r.rec, true)
			}
			tokens := measured(r.rec["tokens"])
			if old, ok := agents.get(key); !ok {
				agents.set(key, &usageRow{h.key, text(r.rec["role"]), r.at, tokens, r.rec})
			} else if !sameFigure(old.tokens, tokens) {
				old.tokens = nil // one agent, two figures
			}
		}
	}
	roles := newOrdered[place, []*usageRow]()
	for _, e := range agents.entries() {
		at := place{e.value.key, e.value.role}
		list, _ := roles.get(at)
		roles.set(at, append(list, e.value))
	}
	for _, e := range roles.entries() {
		mine, uses := byRole[e.key], e.value
		sort.SliceStable(mine, func(i, j int) bool { return mine[i].at < mine[j].at })
		sort.SliceStable(uses, func(i, j int) bool { return uses[i].at < uses[j].at })
		switch {
		case len(mine) == 0 && held[anyIssue{e.key.key.repo, e.key.role, e.key.key.loose}]:
			stray = append(stray, uses...)
		case len(mine) == 0:
			for _, use := range uses {
				found = append(found, use.launch())
			}
		case usageFits(mine, uses):
			for i, d := range mine {
				if len(mine) == 1 {
					d.fill(uses[i])
				}
			}
		default:
			stray = append(stray, uses...)
		}
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].at < found[j].at })
	return found, stray
}

func sameFigure(a, b *Number) bool {
	return a == nil && b == nil || a != nil && b != nil && a.cmp(*b) == 0
}

func usageFits(mine []*dispatchCost, uses []*usageRow) bool {
	if len(mine) != len(uses) {
		return false
	}
	for i, d := range mine {
		if d.tokens != nil && uses[i].tokens != nil && d.tokens.cmp(*uses[i].tokens) != 0 || d.start != nil && d.at > uses[i].at {
			return false
		}
	}
	return true
}

// launch is a usage record as a launch of its own.
func (u *usageRow) launch() *dispatchCost {
	d := &dispatchCost{repo: u.key.repo, role: u.role, at: u.at, last: u.at, tokens: u.tokens, recorded: u.tokens,
		duration: figureOf(u.rec["duration_s"]), origin: "no_issue"}
	if !u.key.loose {
		d.issues = []string{u.key.issue}
	}
	d.pr, _ = positive(u.rec["pr"])
	d.launches = []*launchRow{{tokens: u.tokens, outcome: "unrecorded", duration: d.duration}}
	return d
}

// fill gives a sole first launch the figure its usage record holds: usage
// cannot say which retry it was.
func (d *dispatchCost) fill(u *usageRow) {
	if d.tokens != nil || u.tokens == nil || d.recorded != nil && d.recorded.cmp(*u.tokens) != 0 ||
		d.ambiguous || d.interrupted || d.retries != 0 || len(d.launches) > 1 || d.missing != 0 ||
		d.pr != 0 && u.rec["pr"] != nil && !same(d.pr, u.rec["pr"]) {
		return
	}
	d.tokens, d.recorded = u.tokens, u.tokens
	for _, l := range d.launches {
		l.tokens = u.tokens
	}
	if d.duration == nil {
		d.duration = figureOf(u.rec["duration_s"])
	}
}

// ── figures ──────────────────────────────────────────────────────────────────

// totalOf is the sum, or nil when there is nothing to add or a part is unknown.
func totalOf(values []*Number) *Number {
	if len(values) == 0 {
		return nil
	}
	sum := IntNumber(0)
	for _, v := range values {
		if v == nil {
			return nil
		}
		sum = sum.plus(*v)
	}
	return &sum
}

func recordedTotal(work []*dispatchCost) *Number {
	var values []*Number
	for _, d := range work {
		if d.recorded != nil {
			values = append(values, d.recorded)
		}
	}
	return totalOf(values)
}

// share is n divided by of, nil when n is unknown or there is nothing to
// divide by.
func share(n *Number, of int) *float64 {
	if n == nil || of == 0 {
		return nil
	}
	f := n.Float64() / float64(of)
	if n.i != nil {
		f, _ = new(big.Rat).SetFrac(n.i, big.NewInt(int64(of))).Float64()
	}
	return &f
}

func ratio(n, of int) *float64 {
	figure := IntNumber(int64(n))
	return share(&figure, of)
}

// medianOf is the whole part of the median of the known values.
func medianOf(values []*float64) *Number {
	var known []float64
	for _, v := range values {
		if v != nil {
			known = append(known, *v)
		}
	}
	if len(known) == 0 {
		return nil
	}
	sort.Float64s(known)
	mid := known[len(known)/2]
	if len(known)%2 == 0 {
		mid = (known[len(known)/2-1] + mid) / 2
	}
	return &Number{i: FloatNumber(mid).truncate()}
}

func spanOf(start, end *float64) *float64 {
	if start == nil || end == nil {
		return nil
	}
	d := max(0, *end-*start)
	return &d
}

func latestOf(times ...*float64) *float64 {
	var last *float64
	for _, t := range times {
		if t != nil && (last == nil || *t > *last) {
			last = t
		}
	}
	return last
}

// ── the report ───────────────────────────────────────────────────────────────

func throughputReport(logs []Log, w throughputWindow) object {
	issues, loose := throughputLogs(logs, w.asOf)
	histories := slices.Concat(issues, loose)
	courses := newOrdered[string, *issueCourse]()
	atEnd := newOrdered[string, *issueCourse]()
	for _, h := range issues {
		courses.set(h.key.name(), followIssue(h.rows))
		// What happens after the window's end changes neither pending list.
		cut, _ := slices.BinarySearchFunc(h.rows, w.until, func(r timed, until float64) int {
			if r.at < until {
				return -1
			}
			return 1
		})
		atEnd.set(h.key.name(), followIssue(h.rows[:cut]))
	}
	within := func(t *float64) bool { return t != nil && w.holds(*t) }
	var queued, running, after, qa, merge, cycle []*float64
	done := map[string]bool{}
	cohort, delivered, clean, broken, reruns := 0, 0, 0, 0, 0
	var unknown, pending []string
	for _, e := range courses.entries() {
		c := e.value
		if within(c.merged) && c.handoff == nil {
			unknown = append(unknown, e.key)
		}
		if !within(c.handoff) {
			continue
		}
		cohort++
		cycle = append(cycle, spanOf(c.start, c.handoff))
		broken += c.broken
		reruns += max(0, c.developerStarts-1)
		if c.merged != nil {
			delivered++
		}
		if !c.failed {
			clean++
		}
		if c.standing != nil {
			done[e.key] = true
		}
		if c.ci == nil || slices.Contains(c.ci, nil) {
			continue // without CI's end its time cannot be told from the merge wait
		}
		enqueued, started, completed := c.ci[0], c.ci[1], c.ci[2]
		queued = append(queued, spanOf(enqueued, started))
		running = append(running, spanOf(started, completed))
		if c.standing == nil {
			continue // invalidated: still engineering work, not a wait
		}
		after = append(after, spanOf(latestOf(c.standing, enqueued), completed))
		green := latestOf(c.standing, completed)
		qa = append(qa, spanOf(green, c.qaPass))
		merge = append(merge, spanOf(latestOf(green, c.qaPass), c.merged))
	}
	seen, waits, oldest := false, 0, 0.0
	for _, e := range courses.entries() {
		seen = seen || e.value.backlog != nil
		end, _ := atEnd.get(e.key)
		if end.standing != nil || end.merged != nil || end.rejected {
			continue
		}
		if slices.ContainsFunc(end.worked, w.holds) {
			pending = append(pending, e.key)
		}
		if b := e.value.backlog; b != nil && *b < w.until {
			waits++
			oldest = max(oldest, w.until-*b)
		}
	}
	// Only a run that ends records its stop; a slept-out wait leaves nothing, so
	// no record is unknown and not zero.
	stops := func(match func(Event) bool) any {
		n := 0
		for _, h := range histories {
			for _, r := range h.rows {
				if w.holds(r.at) && field(r.rec, "event") == "run_end" && match(r.rec) {
					n++
				}
			}
		}
		if n == 0 {
			return nil
		}
		return n
	}
	found, stray := costLedger(histories)
	unsure := map[issueKey]bool{}
	blurred := false
	for _, use := range stray {
		unsure[use.key] = true
		blurred = blurred || w.holds(use.at)
	}
	byIssue := map[issueKey][]*Number{}
	var attempts []*Number // each that began in the window, whatever became of its issue
	unmeasured := 0
	for _, d := range found {
		for _, issue := range d.issues {
			key := issueKey{repo: d.repo, issue: issue}
			byIssue[key] = append(byIssue[key], d.tokens)
		}
		if w.holds(d.at) {
			attempts = append(attempts, d.tokens)
			if d.tokens == nil {
				unmeasured++
			}
		}
	}
	var costs []*Number
	for _, h := range issues {
		if done[h.key.name()] {
			cost := totalOf(byIssue[h.key])
			if unsure[h.key] {
				cost = nil
			}
			costs = append(costs, cost)
		}
	}
	total := totalOf(attempts)
	if blurred {
		total = nil
	}
	hours := (w.until - w.since) / 3600
	var backlog any
	if seen {
		backlog = object{{"eligible", waits}, {"oldest_age_s", Number{i: FloatNumber(oldest).truncate()}}}
	}
	sort.Strings(pending)
	sort.Strings(unknown)
	return object{
		{"window", append(w.object(), member{"hours", hours})},
		{"engineering", object{{"completed", len(done)}, {"per_hour", float64(len(done)) / hours}, {"issues", sortedKeys(done)},
			{"first_handoffs", cohort}, {"invalidated", cohort - len(done)}, {"first_pass_yield", ratio(clean, cohort)}}},
		{"delivered", object{{"count", delivered}, {"per_hour", float64(delivered) / hours}}},
		{"pending", pending},
		{"unknown", unknown},
		{"cycle_time_s_p50", medianOf(cycle)},
		{"ci", object{{"queue_s_p50", medianOf(queued)}, {"execution_s_p50", medianOf(running)}, {"wait_after_handoff_s_p50", medianOf(after)}}},
		{"waits", object{{"post_ci_qa_s_p50", medianOf(qa)}, {"merge_s_p50", medianOf(merge)}}},
		{"failures", object{{"product_failures", broken},
			{"infrastructure_failures", stops(func(r Event) bool { return contains(infraReasons, field(r, "reason")) })}}},
		{"rework", object{{"developer_reruns", reruns}}},
		{"backlog", backlog},
		{"provider_throttling", stops(func(r Event) bool { return contains(throttleReasons, field(r, "reason")) })},
		{"resource_pressure", stops(func(r Event) bool { return strings.Contains(text(r["line"]), "hint=resource:") })},
		{"provider_slot_waits", stops(func(r Event) bool { return field(r, "reason") == "provider-slot" })},
		{"tokens_per_completed_issue", share(totalOf(costs), len(costs))},
		{"all_attempts", object{{"dispatches", len(attempts)}, {"unmeasured", unmeasured}, {"tokens", total},
			{"tokens_per_completed_issue", share(total, len(done))}}},
	}
}

// indentJSON is Python's json.dumps(v, indent=2).
func indentJSON(v any) string {
	var b strings.Builder
	writeIndented(&b, v, "\n")
	return b.String()
}

func writeIndented(b *strings.Builder, v any, line string) {
	inner := line + "  "
	switch x := v.(type) {
	case object:
		if len(x) == 0 {
			b.WriteString("{}")
			return
		}
		for i, m := range x {
			b.WriteString([]string{",", "{"}[btoi(i == 0)] + inner)
			writeJSONString(b, m.key)
			b.WriteString(": ")
			writeIndented(b, m.value, inner)
		}
		b.WriteString(line + "}")
	case []any:
		if len(x) == 0 {
			b.WriteString("[]")
			return
		}
		for i, item := range x {
			b.WriteString([]string{",", "["}[btoi(i == 0)] + inner)
			writeIndented(b, item, inner)
		}
		b.WriteString(line + "]")
	case []string:
		items := make([]any, len(x))
		for i, item := range x {
			items[i] = item
		}
		writeIndented(b, items, line)
	case map[string]any:
		members := make(object, 0, len(x))
		for _, key := range sortedKeys(x) {
			members = append(members, member{key, x[key]})
		}
		writeIndented(b, members, line)
	default:
		writeJSON(b, v, false)
	}
}

func btoi(yes bool) int {
	if yes {
		return 1
	}
	return 0
}

package analytics

import (
	"slices"
	"sort"
	"strconv"
	"strings"
)

// The trial sets a pilot window beside a historical one and judges the targets
// on work that started in each. The decision is advice: it approves nothing.

// trialTargets is the reduction per completed issue each target asks for.
var trialTargets = []struct {
	name    string
	percent int
}{{"tokens", 30}, {"dispatches", 25}, {"duration_s", 25}}

// trialSample is the new issues a side needs before the targets decide anything.
const trialSample = 10

type reviewKey struct {
	issueKey
	pr int64
}

// trialReview is one independent trial_quality record.
type trialReview struct {
	at      float64
	verdict string
	key     reviewKey
}

// trialReviews reads a file of reviews by someone who is no pipeline role.
// False when it holds anything else.
func trialReviews(data []byte) (out []trialReview, ok bool) {
	body := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(string(data))
	for line := range strings.SplitSeq(body, "\n") {
		if trimSpace(line) == "" {
			continue
		}
		parsed, err := loads([]byte(line))
		row, isObject := parsed.(object)
		if err != nil || !isObject {
			return nil, false
		}
		rec := unordered(row).(map[string]any)
		at := instantOf(rec["ts"])
		issue, hasIssue := positive(rec["issue"])
		pr, hasPR := positive(rec["pr"])
		by := strings.ToLower(trimSpace(field(rec, "by")))
		_, role := verdicts[by]
		verdict := field(rec, "verdict")
		if field(rec, "event") != "trial_quality" || at == nil || field(rec, "repo") == "" || !hasIssue || !hasPR ||
			verdict != "PASS" && verdict != "FAIL" || by == "" || by == "orchestrator" || role {
			return nil, false
		}
		out = append(out, trialReview{*at, verdict, reviewKey{issueKey{repo: field(rec, "repo"), issue: strconv.FormatInt(issue, 10)}, pr}})
	}
	return out, true
}

// trialUnit is one (issue, PR) as a piece of work, so an old PR of an issue and
// a new one are apart. origin is `carryover` when the work or its PR is seen
// before the window or its first launch already names the PR, `new` when its
// first launch began in the window with no PR, and `unknown` when no recorded
// start says.
type trialUnit struct {
	name, origin, qa, quality string
	key                       issueKey
	pr                        int64
	work                      []*dispatchCost
	merged                    *float64
	rejected                  bool
}

func trialUnits(issues []*issueHistory, found []*dispatchCost, w throughputWindow, reviews []trialReview) []*trialUnit {
	newest := map[reviewKey]trialReview{}
	for _, r := range reviews {
		if r.at <= w.asOf {
			newest[r.key] = r
		}
	}
	mine := map[issueKey][]*dispatchCost{}
	for _, d := range found {
		for _, issue := range d.issues {
			key := issueKey{repo: d.repo, issue: issue}
			mine[key] = append(mine[key], d)
		}
	}
	var out []*trialUnit
	for _, h := range issues {
		seen, merged := newOrdered[int64, float64](), newOrdered[int64, float64]() // 0 is a merge that names no PR
		for _, r := range h.rows {
			pr, _ := positive(r.rec["pr"])
			if pr != 0 && !seen.has(pr) {
				seen.set(pr, r.at)
			}
			if field(r.rec, "event") == "merged" && field(r.rec, "role") == "orchestrator" && !merged.has(pr) {
				merged.set(pr, r.at)
			}
		}
		if merged.has(0) && seen.size() == 1 {
			at, _ := merged.pop(0)
			if pr := seen.entries()[0].key; !merged.has(pr) {
				merged.set(pr, at)
			}
		}
		// A dispatch that names no PR belongs to the next PR its issue worked on,
		// else to its only PR not merged by then, else to none.
		grouped := newOrdered[int64, []*dispatchCost]()
		following := int64(0)
		for _, d := range slices.Backward(mine[h.key]) {
			if d.pr != 0 {
				following = d.pr
			}
			pr := following
			if pr == 0 {
				var unmerged []int64
				for _, e := range seen.entries() {
					if at, ok := merged.get(e.key); !ok || at >= d.at {
						unmerged = append(unmerged, e.key)
					}
				}
				if len(unmerged) == 1 {
					pr = unmerged[0]
				}
			}
			work, _ := grouped.get(pr)
			grouped.set(pr, append(work, d))
		}
		var prs []int64
		for _, e := range slices.Backward(grouped.entries()) {
			prs = append(prs, e.key)
		}
		for _, e := range merged.entries() {
			if !slices.Contains(prs, e.key) {
				prs = append(prs, e.key)
			}
		}
		for _, pr := range prs {
			work, _ := grouped.get(pr)
			slices.Reverse(work)
			u := &trialUnit{name: h.key.name(), key: h.key, pr: pr, work: work, origin: "new", qa: "missing"}
			if pr != 0 {
				u.name += " pr=" + strconv.FormatInt(pr, 10)
			}
			first, known := seen.get(pr)
			switch {
			case known && first < w.since || slices.ContainsFunc(work, func(d *dispatchCost) bool { return d.at < w.since }):
				u.origin = "carryover"
			case len(work) == 0 || work[0].start == nil || work[0].at >= w.until:
				u.origin = "unknown"
			case truthy(work[0].start["pr"]):
				u.origin = "carryover"
			}
			if at, ok := merged.get(pr); ok {
				u.merged = &at
			}
			u.rejected = pr == 0 && followIssue(h.rows).rejected
			if review, ok := newest[reviewKey{h.key, pr}]; ok && u.merged != nil && review.at >= *u.merged {
				u.quality = review.verdict
			}
			for _, r := range h.rows {
				own := r.rec["pr"] != nil && pr != 0 && same(r.rec["pr"], pr)
				switch field(r.rec, "event") {
				case "qa":
					if isPassing("qa", r.rec["verdict"]) && (own || r.rec["pr"] == nil) {
						u.qa = "remote_or_unproven"
					}
				case "trial_quality":
					// The log's own word is no proof of quality: it can only fail
					// the work.
					if own && field(r.rec, "verdict") == "FAIL" {
						u.quality = "FAIL"
					}
				}
			}
			for _, d := range work {
				if d.role == "qa" && d.passed {
					u.qa = "local"
				}
				d.unit, d.origin = u.name, u.origin
			}
			out = append(out, u)
		}
	}
	return out
}

func unitNames(units []*trialUnit, keep func(*trialUnit) bool) []string {
	names := []string{}
	for _, u := range units {
		if keep(u) {
			names = append(names, u.name)
		}
	}
	return names
}

func countWork(work []*dispatchCost, keep func(*dispatchCost) bool) int {
	n := 0
	for _, d := range work {
		if keep(d) {
			n++
		}
	}
	return n
}

func tokensOf(work []*dispatchCost) []*Number {
	values := make([]*Number, len(work))
	for i, d := range work {
		values[i] = d.tokens
	}
	return values
}

// trialCharge is what a set of dispatches cost; tokens_recorded is only a lower
// bound.
func trialCharge(work []*dispatchCost) object {
	return object{{"dispatches", len(work)}, {"unmeasured", countWork(work, func(d *dispatchCost) bool { return d.tokens == nil })},
		{"tokens", totalOf(tokensOf(work))}, {"tokens_recorded", recordedTotal(work)}}
}

// trialHotspots are per role the dispatches after the first on the same piece of
// work.
func trialHotspots(work []*dispatchCost) []any {
	type spot struct {
		role             string
		units            *orderedMap[string, []*dispatchCost]
		repeats, retries int64
		row              object
	}
	roles := newOrdered[string, *spot]()
	for _, d := range work {
		if d.unit == "" {
			continue
		}
		s, ok := roles.get(d.role)
		if !ok {
			s = &spot{role: d.role, units: newOrdered[string, []*dispatchCost]()}
			roles.set(d.role, s)
		}
		list, _ := s.units.get(d.unit)
		s.units.set(d.unit, append(list, d))
	}
	var spots []*spot
	for _, e := range roles.entries() {
		s := e.value
		total, most, retries := 0, 0, IntNumber(0)
		var busiest, tokens any = nil, 0
		var again []*Number
		for _, u := range s.units.entries() {
			total += len(u.value)
			for i, d := range u.value {
				retries = retries.plus(IntNumber(d.retries))
				if i > 0 {
					again = append(again, d.tokens)
				}
			}
			if len(u.value) > most {
				most, busiest = len(u.value), u.key
			}
		}
		if len(again) > 0 {
			tokens = totalOf(again)
		} else {
			busiest = nil
		}
		s.repeats = int64(len(again))
		s.retries, _ = retries.Int64()
		s.row = object{{"role", s.role}, {"units", s.units.size()}, {"dispatches", total}, {"repeat_dispatches", len(again)},
			{"retries", retries}, {"repeat_tokens", tokens}, {"most_repeated", busiest}}
		spots = append(spots, s)
	}
	sort.SliceStable(spots, func(i, j int) bool {
		a, b := spots[i], spots[j]
		if a.repeats != b.repeats {
			return a.repeats > b.repeats
		}
		if a.retries != b.retries {
			return a.retries > b.retries
		}
		return a.role < b.role
	})
	rows := []any{}
	for _, s := range spots {
		rows = append(rows, s.row)
	}
	return rows
}

// trialFigure is a figure over the cohort. total stands only when the window holds
// every cost; recorded is what was measured, a lower bound.
type trialFigure struct {
	total, recorded *Number
	per, lowPer     *float64
}

func (c trialFigure) object() object {
	return object{{"total", c.total}, {"recorded", c.recorded}, {"per_completed_issue", c.per}, {"recorded_per_completed_issue", c.lowPer}}
}

// trialSide is one window of the comparison.
type trialSide struct {
	doc              object
	blocked          bool
	started          int
	completion       *float64
	costs            map[string]trialFigure
	judged           bool // some of its work merged
	failed, unjudged int
}

// newTrialSide reads one window. Its spend is every dispatch begun in the window
// by origin. Its cohort is only the work that started in it, followed to asOf and
// with its failures charged: a carryover's earlier cost is outside the window, so
// it is in neither the cost nor the completions. Its blockers count the evidence
// that leaves the costs open to doubt.
func newTrialSide(logs []Log, w throughputWindow, reviews []trialReview) *trialSide {
	issues, loose := throughputLogs(logs, w.asOf)
	found, stray := costLedger(slices.Concat(issues, loose))
	every := trialUnits(issues, found, w, reviews)
	inside := func(d *dispatchCost) bool { return w.holds(d.at) }
	mergedInside := func(u *trialUnit) bool { return u.merged != nil && w.holds(*u.merged) }
	var begun, work []*dispatchCost
	for _, d := range found {
		if inside(d) {
			begun = append(begun, d)
		}
	}
	var rows, fresh, merged []*trialUnit
	visible, done, keys, turned := map[issueKey]bool{}, map[issueKey]bool{}, map[issueKey]bool{}, map[issueKey]bool{}
	taken := map[*dispatchCost]bool{}
	for _, u := range every {
		if !mergedInside(u) && !slices.ContainsFunc(u.work, inside) {
			continue
		}
		rows = append(rows, u)
		visible[u.key] = true
		if u.origin != "new" {
			continue
		}
		fresh = append(fresh, u)
		keys[u.key] = true
		if u.rejected {
			turned[u.key] = true
		}
		if u.merged != nil {
			merged = append(merged, u)
			done[u.key] = true
		}
		for _, d := range u.work {
			if !taken[d] {
				taken[d] = true
				work = append(work, d)
			}
		}
	}
	started := 0
	for key := range keys {
		if !turned[key] || done[key] {
			started++
		}
	}
	scope := slices.Clone(work)
	for _, d := range begun {
		if !taken[d] {
			scope = append(scope, d)
		}
	}
	unmatched, doubtful, strayInside := 0, 0, 0
	for _, use := range stray {
		if keys[use.key] {
			unmatched++
		}
		if w.holds(use.at) {
			strayInside++
		}
		if keys[use.key] || w.holds(use.at) {
			doubtful++
		}
	}
	// Work done elsewhere (remote QA) or usage that fits no dispatch is a cost
	// this log does not hold, so no total stands, only what was recorded.
	notLocal := unitNames(merged, func(u *trialUnit) bool { return u.qa != "local" })
	whole := len(notLocal) == 0 && unmatched == 0
	cost := func(total, recorded *Number) trialFigure {
		if !whole {
			total = nil
		}
		return trialFigure{total, recorded, share(total, len(done)), share(recorded, len(done))}
	}
	count := func(keep func(*dispatchCost) bool) int { return countWork(begun, keep) }
	orphan := func(d *dispatchCost) bool { return d.completed && d.start == nil }
	blockers := object{
		{"unmatched_usage", doubtful},
		{"unkeyed_dispatches", countWork(scope, func(d *dispatchCost) bool { return d.id == "" })},
		{"ambiguous_identities", countWork(found, func(d *dispatchCost) bool { return d.ambiguous && d.at < w.until && d.last >= w.since })},
		{"completions_without_start", countWork(scope, orphan)},
		{"no_issue_dispatches", countWork(scope, func(d *dispatchCost) bool { return len(d.issues) == 0 })},
		{"unknown_origins", len(unitNames(rows, func(u *trialUnit) bool { return u.origin == "unknown" }))},
	}
	s := &trialSide{started: started, completion: ratio(len(done), started), judged: len(merged) > 0}
	for _, b := range blockers {
		s.blocked = s.blocked || b.value.(int) != 0
	}

	var orphans []*dispatchCost
	var durations, timedOnly []*Number
	retries, missing := IntNumber(0), IntNumber(0)
	open, attempts := []any{}, []any{}
	interrupted, outstanding, failedLaunches, cutLaunches := 0, 0, 0, 0
	for _, d := range work {
		durations = append(durations, d.duration)
		if d.duration != nil {
			timedOnly = append(timedOnly, d.duration)
		}
	}
	for _, d := range begun {
		if orphan(d) {
			orphans = append(orphans, d)
		}
		retries, missing = retries.plus(IntNumber(d.retries)), missing.plus(IntNumber(d.missing))
		if (d.start != nil || d.interrupted) && !d.completed {
			if d.interrupted {
				interrupted++
			} else {
				outstanding++
			}
			open = append(open, object{{"unit", d.unitName()}, {"role", d.role}, {"at", isoSeconds(d.at)},
				{"interrupted", d.interrupted}, {"verdict", d.verdict}})
		}
		launches := d.launches
		if d.start != nil && !d.completed && !d.interrupted {
			lost := &launchRow{outcome: "missing_completion"}
			if len(d.launches) == 0 {
				lost.tokens = d.tokens
			}
			launches = append(slices.Clone(launches), lost)
		}
		for _, l := range launches {
			switch l.outcome {
			case "failed":
				failedLaunches++
			case "interrupted":
				cutLaunches++
			}
			attempts = append(attempts, append(object{{"unit", d.unitName()}, {"origin", d.origin}, {"role", d.role},
				{"dispatch", orNull(d.id)}, {"at", isoSeconds(d.at)}}, l.members()...))
		}
	}
	var dispatches, spend, merges, startedOut, completed, quality any
	if len(begun) > 0 {
		isStart := func(d *dispatchCost) bool { return d.start != nil }
		dispatches = object{
			{"starts", count(isStart)},
			{"identified_starts", count(func(d *dispatchCost) bool { return isStart(d) && d.id != "" })},
			{"unkeyed_starts", count(func(d *dispatchCost) bool { return isStart(d) && d.id == "" })},
			{"completions", count(func(d *dispatchCost) bool { return d.completed })},
			{"completions_without_start", len(orphans)},
			{"tokens_without_start", recordedTotal(orphans)},
			{"interrupted", interrupted}, {"outstanding", outstanding},
			{"failed_launches", failedLaunches}, {"interrupted_launches", cutLaunches},
			{"retries", retries}, {"missing_launches", missing}, {"missing_completions", open},
		}
		byOrigin := object{}
		for _, origin := range []string{"new", "carryover", "unknown", "no_issue"} {
			byOrigin = append(byOrigin, member{origin, trialCharge(slices.DeleteFunc(slices.Clone(begun),
				func(d *dispatchCost) bool { return d.origin != origin }))})
		}
		spend = byOrigin
	}
	if len(rows) > 0 {
		byOrigin := object{}
		for _, origin := range []string{"new", "carryover", "unknown"} {
			byOrigin = append(byOrigin, member{origin, unitNames(rows, func(u *trialUnit) bool { return u.origin == origin && mergedInside(u) })})
		}
		merges, startedOut, completed = byOrigin, started, len(done)
	}
	prs := newOrdered[string, []int64]()
	for _, u := range every {
		if u.pr != 0 && visible[u.key] {
			list, _ := prs.get(u.key.name())
			prs.set(u.key.name(), append(list, u.pr))
		}
	}
	several := object{}
	for _, e := range prs.entries() {
		if len(e.value) > 1 {
			slices.Sort(e.value)
			list := make([]any, len(e.value))
			for i, pr := range e.value {
				list[i] = pr
			}
			several = append(several, member{e.key, list})
		}
	}
	if len(merged) > 0 {
		failed := unitNames(merged, func(u *trialUnit) bool { return u.quality == "FAIL" })
		unreviewed := unitNames(merged, func(u *trialUnit) bool { return u.quality == "" })
		s.failed, s.unjudged = len(failed), len(unreviewed)
		quality = object{{"passed", len(merged) - len(failed) - len(unreviewed)}, {"failed", failed}, {"unreviewed", unreviewed}}
	}
	var cycle []*float64
	for _, u := range merged {
		cycle = append(cycle, spanOf(&u.work[0].at, u.merged))
	}
	var number *Number
	if len(work) > 0 {
		n := IntNumber(int64(len(work)))
		number = &n
	}
	s.costs = map[string]trialFigure{"tokens": cost(totalOf(tokensOf(work)), recordedTotal(work)),
		"dispatches": cost(number, number), "duration_s": cost(totalOf(durations), totalOf(timedOnly))}
	qa := object{}
	for _, state := range []string{"local", "remote_or_unproven", "missing"} {
		qa = append(qa, member{state, unitNames(rows, func(u *trialUnit) bool { return u.merged != nil && u.qa == state })})
	}
	s.doc = object{
		{"window", w.object()},
		{"dispatches", dispatches},
		{"blockers", blockers},
		{"spend", spend},
		{"unmatched_usage", strayInside},
		{"merges", merges},
		{"issues_with_several_prs", several},
		{"cohort", object{
			{"started_issues", startedOut}, {"completed_issues", completed}, {"completion_rate", s.completion},
			{"not_merged", unitNames(fresh, func(u *trialUnit) bool { return u.merged == nil && !u.rejected })},
			{"rejected", unitNames(fresh, func(u *trialUnit) bool { return u.rejected })},
			{"tokens", s.costs["tokens"].object()}, {"dispatches", s.costs["dispatches"].object()}, {"duration_s", s.costs["duration_s"].object()},
			{"cycle_time_s_p50", medianOf(cycle)},
			{"evidence_gaps", object{{"qa_not_local", notLocal}, {"unmatched_usage", unmatched}}},
			{"quality", quality},
		}},
		{"qa", qa},
		{"hotspots", trialHotspots(begun)},
		{"attempts", attempts},
	}
	return s
}

// judgeTarget says whether the pilot is percent below the baseline: met only when
// both totals are whole and not zero. What was recorded is a lower bound, so a
// pilot with a gap may still be not_met.
func judgeTarget(base, pilot trialFigure, percent int) (status string, reduction *float64) {
	known := base.per != nil && *base.per != 0 && pilot.per != nil && *pilot.per != 0
	limit := func() float64 { return *base.per * float64(100-percent) }
	if known {
		cut := roundTo(100*(1 - *pilot.per / *base.per), 1)
		reduction = &cut
	}
	switch {
	case known && *pilot.per*100 <= limit():
		return "met", reduction
	case base.per != nil && pilot.lowPer != nil && *pilot.lowPer*100 > limit():
		return "not_met", reduction
	}
	return "unknown", reduction
}

func compareTrial(baseline, pilot *trialSide) object {
	checks := object{}
	var states []string
	for _, target := range trialTargets {
		status, reduction := judgeTarget(baseline.costs[target.name], pilot.costs[target.name], target.percent)
		if baseline.blocked || pilot.blocked {
			reduction = nil
			if status == "met" {
				status = "unknown"
			}
		}
		states = append(states, status)
		checks = append(checks, member{target.name, object{{"target_percent", target.percent}, {"status", status}, {"reduction_percent", reduction}}})
	}
	// The floor is absolute: every pilot completion passes a review from outside
	// the pipeline, and no smaller share of the started issues completes.
	quality, rate := "met", "met"
	switch {
	case !pilot.judged:
		quality = "unknown"
	case pilot.failed > 0:
		quality = "not_met"
	case pilot.unjudged > 0:
		quality = "unknown"
	}
	switch {
	case baseline.completion == nil || pilot.completion == nil:
		rate = "unknown"
	case *pilot.completion < *baseline.completion:
		rate = "not_met"
	}
	states = append(states, quality, rate)
	checks = append(checks, member{"quality", object{{"status", quality}}}, member{"completion_rate", object{{"status", rate}}})
	enough := baseline.started >= trialSample && pilot.started >= trialSample
	decision := "met"
	switch {
	case !enough, !contains(states, "not_met") && contains(states, "unknown"):
		decision = "unknown"
	case contains(states, "not_met"):
		decision = "not_met"
	}
	return object{{"decision", decision}, {"advisory", true}, {"sample", object{{"minimum", trialSample}, {"sufficient", enough}}},
		{"checks", checks}, {"baseline", baseline.doc}, {"pilot", pilot.doc}}
}

// sortReviews puts reviews in time order, a FAIL last among those of one moment.
func sortReviews(reviews []trialReview) {
	sort.SliceStable(reviews, func(i, j int) bool {
		a, b := reviews[i], reviews[j]
		if a.at != b.at {
			return a.at < b.at
		}
		return a.verdict == "PASS" && b.verdict == "FAIL"
	})
}

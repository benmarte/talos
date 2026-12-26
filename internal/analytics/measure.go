package analytics

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ── joining the records of one dispatch ──────────────────────────────────────

var (
	usageFields = []string{"tokens", "duration_s", "tool_uses", "input_tokens", "output_tokens",
		"cache_write_tokens", "cache_read_tokens"}
	// additiveFields sum over launches. The final duration already covers them.
	additiveFields = []string{"tokens", "tool_uses", "input_tokens", "output_tokens", "cache_write_tokens", "cache_read_tokens"}

	// effects lists the verdicts each declared write belongs to.
	effects = map[string][]string{
		"approval": {"PASS", "APPROVED", "CLEAR"}, "qa-failure": {"FAIL"}, "findings": {"CHANGES", "FINDINGS"},
		"blocked": {"BLOCKED"}, "restamp": {"RESTAMP_PASS"}, "restamp-failure": {"RESTAMP_FAIL"},
	}

	specPattern   = regexp.MustCompile(`^spec-[a-f0-9]{16}$`)
	contextFields = []struct {
		name    string
		pattern *regexp.Regexp
	}{
		{"base_sha", shaPattern}, {"spec_key", specPattern}, {"environment_digest", digestPattern}, {"policy_digest", digestPattern},
	}
)

// attempt is one failed launch before a dispatch's final one.
type attempt struct {
	index       int64
	order       int
	usage       map[string]*Number
	interrupted bool
}

// dispatch is one dispatch joined from its records. fields and order keep the
// order in which the records filled them, which --json prints.
type dispatch struct {
	fields   *orderedMap[string, any]
	order    *orderedMap[string, int]
	usage    *orderedMap[string, *Number]
	attempts []*attempt
	wait     string
}

func newDispatch() *dispatch {
	return &dispatch{fields: newOrdered[string, any](), order: newOrdered[string, int](), usage: newOrdered[string, *Number]()}
}

func (d *dispatch) str(name string) string {
	v, _ := d.fields.get(name)
	s, _ := v.(string)
	return s
}

func (d *dispatch) int(name string) int64 {
	v, _ := d.fields.get(name)
	n, _ := v.(int64)
	return n
}

// agree sets a field once; a later, different value is a conflict.
func (d *dispatch) agree(name string, value any) bool {
	if old, ok := d.fields.get(name); ok {
		return same(old, value)
	}
	d.fields.set(name, value)
	return true
}

// bound checks the declared judgment context: all of it or none, and the same
// in every record of the dispatch.
func (d *dispatch) bound(rec Event) bool {
	_, declared := rec["result_version"]
	for _, f := range contextFields {
		_, has := rec[f.name]
		declared = declared || has
	}
	if !declared {
		return true
	}
	if version, ok := identity(rec["result_version"]); !ok || version != 1 || !matches(shaPattern, rec["input_sha"]) {
		return false
	}
	d.fields.set("result_version", int64(1))
	for _, f := range contextFields {
		if !matches(f.pattern, rec[f.name]) || !d.agree(f.name, rec[f.name]) {
			return false
		}
	}
	return true
}

// decided says whether a role may end on this verdict.
func decided(role string, verdict any) bool {
	if verdict == nil {
		return contains(silentRoles, role)
	}
	s, ok := verdict.(string)
	return ok && (s == "BLOCKED" || contains(verdicts[role], s))
}

// join adds one identified record. False is a conflict, which quarantines the
// whole dispatch.
func (d *dispatch) join(rec Event, event string, position int) bool {
	marker := event == "stage_start" || event == "stage_effect"
	role := field(rec, "role")
	if marker {
		role = field(rec, "stage")
	}
	if !isRole(role) || !d.bound(rec) || (marker && field(rec, "role") != "orchestrator") {
		return false
	}
	// A developer may only learn the PR number at done.
	issue, ok := positive(rec["issue"])
	pr, hasPR := positive(rec["pr"])
	if !ok || (rec["pr"] != nil && !hasPR) || (rec["input_sha"] != nil && !matches(shaPattern, rec["input_sha"])) {
		return false
	}
	if !d.agree("role", role) || !d.agree("issue", issue) || (hasPR && !d.agree("pr", pr)) ||
		(rec["input_sha"] != nil && !d.agree("input_sha", rec["input_sha"])) {
		return false
	}
	switch event {
	case "stage_start":
		if d.order.has("start") || len(d.attempts) > 0 || d.fields.has("attempt_index") {
			return false
		}
		d.order.set("start", position)
		return true
	case "stage_attempt", "stage_complete":
		joined, finished := d.launch(rec, event == "stage_attempt", position)
		if !joined || finished {
			return joined
		}
	case "stage_effect":
		// One write per dispatch. A lone closing receipt is kept, but never a
		// repeated, reversed or conflicting one.
		state := field(rec, "state")
		if (!contains(gateRoles, role) && role != "docs") || !hasPR || !contains([]string{"started", "applied", "failed"}, state) ||
			(d.fields.has("effect_state") && (d.str("effect_state") != "started" || state == "started")) {
			return false
		}
		d.fields.set("effect_state", state)
		d.order.set("effect_"+state, position)
	default:
		if event != role || d.order.has("decision") || !decided(role, rec["verdict"]) {
			return false
		}
		if role == "qa" && field(rec, "verdict") == "FAIL" && ciPending(rec) {
			d.wait = "ci-pending"
		}
		if !d.settle(rec, "decision", position) {
			return false
		}
	}
	return d.declare(rec, event, role)
}

// launch joins an execution record. finished is true for a failed attempt,
// which carries nothing more.
func (d *dispatch) launch(rec Event, retry bool, position int) (joined, finished bool) {
	verdict := field(rec, "verdict")
	if d.order.has("execution") || (verdict != "PASS" && verdict != "FAIL") {
		return false, false
	}
	_, indexed := rec["attempt_index"]
	if retry || indexed || len(d.attempts) > 0 {
		index, ok := positive(rec["attempt_index"])
		if !ok || d.order.has("decision") || d.fields.has("effect_state") ||
			(len(d.attempts) > 0 && index <= d.attempts[len(d.attempts)-1].index) {
			return false, false
		}
		if retry {
			if verdict != "FAIL" {
				return false, false
			}
			usage := map[string]*Number{}
			for _, name := range additiveFields {
				usage[name] = measured(rec[name])
			}
			if len(d.attempts) == 0 {
				// Its place among the printed fields.
				d.fields.set("attempts", nil)
			}
			d.attempts = append(d.attempts, &attempt{index: index, order: position, usage: usage})
			return true, true
		}
		d.fields.set("attempt_index", index)
	}
	return d.settle(rec, "execution", position), false
}

// settle records a phase and its usage. A decision may repeat the final usage,
// but fills no gap of an indexed launch.
func (d *dispatch) settle(rec Event, phase string, position int) bool {
	d.fields.set(phase, rec["verdict"])
	d.order.set(phase, position)
	for _, name := range usageFields {
		value := measured(rec[name])
		if value == nil {
			continue
		}
		if old, ok := d.usage.get(name); ok && old.cmp(*value) != 0 {
			return false
		}
		if phase == "execution" || !d.fields.has("attempt_index") {
			d.usage.set(name, value)
		}
	}
	return true
}

// declare binds a write to its judgment: the same effect and digest in every
// record that names one, and an effect that its verdict can have.
func (d *dispatch) declare(rec Event, event, role string) bool {
	_, hasEffect := rec["effect"]
	_, hasDigest := rec["result_digest"]
	if event == "stage_effect" || (event == role && (hasEffect || hasDigest)) {
		effect := field(rec, "effect")
		_, versioned := rec["result_version"]
		_, known := effects[effect]
		if !versioned || !known || !matches(digestPattern, rec["result_digest"]) ||
			!d.agree("effect", effect) || !d.agree("result_digest", rec["result_digest"]) {
			return false
		}
	}
	if !d.fields.has("effect") || !d.fields.has("decision") {
		return true
	}
	return contains(effects[d.str("effect")], d.str("decision"))
}

// totalUsage includes the failed launches. Every slot up to the final one must
// have a measurement, or an additive figure is unknown.
func (d *dispatch) totalUsage() map[string]*Number {
	totals := map[string]*Number{}
	for _, name := range usageFields {
		totals[name], _ = d.usage.get(name)
	}
	indexed, final := d.fields.has("attempt_index"), d.int("attempt_index")
	if indexed {
		retries := IntNumber(final - 1)
		totals["retries"] = &retries
	}
	if final == 1 || (len(d.attempts) == 0 && !indexed) {
		return totals
	}
	if final != int64(len(d.attempts))+1 {
		for _, name := range additiveFields {
			totals[name] = nil
		}
		return totals
	}
	for _, a := range d.attempts {
		for _, name := range additiveFields {
			if totals[name] == nil {
				continue
			}
			if a.usage[name] == nil {
				totals[name] = nil
				continue
			}
			sum := totals[name].plus(*a.usage[name])
			totals[name] = &sum
		}
	}
	return totals
}

func usageObject(usage map[string]*Number, names []string) object {
	out := object{}
	for _, name := range names {
		out = append(out, member{name, usage[name]})
	}
	return out
}

// ── replay ───────────────────────────────────────────────────────────────────

// ReplayError is a replay that has no single answer: no match, a dispatch id
// reused across runs, or a second repository.
type ReplayError struct{ Reason string }

func (e *ReplayError) Error() string { return "pipeline-events: replay: " + e.Reason }

// Dispatch is one joined dispatch of a replay. "" and nil are unrecorded.
type Dispatch struct {
	ID        string
	Role      string
	Issue     int64
	PR        int64
	InputSHA  string
	Execution string
	Decision  string
	// Wait is ci-pending for a QA FAIL that only waited for checks.
	Wait string
	// Repeat marks another dispatch for the same issue and role, not wasted
	// work.
	Repeat bool
	Gaps   []string
	// Tokens includes the failed launches; DurationS spans the dispatch once.
	Tokens    *Number
	DurationS *Number
}

// ReplayReport explains one run, or one dispatch of it, from a snapshot.
type ReplayReport struct {
	Document
	Dispatches []Dispatch

	text string
}

// Text is the plain report.
func (r *ReplayReport) Text() string { return r.text }

var (
	stopReasons = []string{"ci-pending", "ci-failed", "rate-limited", "usage-limit", "queued", "human-merge",
		"none", "drained", "aborted", "iterations-exhausted", "stage-blocked", "qa-fail",
		"stale-approvals", "approvals-missing", "blocked-label", "budget-exceeded"}
	stopVerdicts  = []string{"merged", "wait", "block", "redispatch", "handoff"}
	launchEvents  = []string{"stage_start", "stage_complete", "stage_attempt", "stage_effect"}
	replayMarkers = append([]string{"stage_interrupted", "run_end"}, launchEvents...)
)

// runEnd projects a stop line on known codes only: its reason and detail are
// arbitrary text.
func runEnd(rec Event) object {
	known := func(v any, list []string) any {
		if s, ok := v.(string); v == nil || (ok && contains(list, s)) {
			return v
		}
		return "other"
	}
	number := func(v any) any {
		if n, ok := identity(v); ok {
			return n
		}
		return nil
	}
	return object{{"reason", known(rec["reason"], stopReasons)}, {"verdict", known(rec["verdict"], stopVerdicts)},
		{"issue", number(rec["issue"])}, {"pr", number(rec["pr"])}}
}

// replayGroup is what one role's dispatches cost and how they ended.
type replayGroup struct {
	dispatches, repeats, unrecorded, waits int
	tokens, repeatTokens, waitTokens       *Number
	outcomes                               *tally
}

// Replay joins the records of one run (runID), one dispatch (dispatchID) or
// both, in file order.
func Replay(log Log, runID, dispatchID string) (*ReplayReport, error) {
	fail := func(reason string) (*ReplayReport, error) { return nil, &ReplayError{reason} }
	rows := newOrdered[string, *dispatch]()
	unjoined, invalid := 0, 0
	var unjoinedTokens *Number
	repo, selected := "", ""
	var end any
	for i, rec := range log.Events {
		rid, did := field(rec, "run_id"), field(rec, "dispatch_id")
		if (runID != "" && runID != rid) || (dispatchID != "" && dispatchID != did) || !matches(runPattern, rec["run_id"]) {
			continue
		}
		event := field(rec, "event")
		if !contains(replayMarkers, event) && !isRole(event) {
			continue
		}
		if selected != "" && selected != rid {
			return fail("ambiguous dispatch; specify --run-id as well")
		}
		selected = rid
		if truthy(rec["repo"]) {
			name, ok := rec["repo"].(string)
			if !ok || (repo != "" && repo != strings.ToLower(name)) {
				return fail("ambiguous repository")
			}
			repo = strings.ToLower(name)
		}
		if event == "run_end" {
			if end != nil || rec["dispatch_id"] != nil || field(rec, "role") != "orchestrator" {
				return fail("ambiguous run end")
			}
			end = runEnd(rec)
			continue
		}
		interrupted := event == "stage_interrupted"
		if interrupted {
			// An unfinished launch, under the same identity and order checks. It
			// decided nothing, so a record that claims a verdict is refused.
			_, claims := rec["verdict"]
			unfinished := Event{}
			for key, value := range rec {
				unfinished[key] = value
			}
			unfinished["role"], unfinished["verdict"] = nil, "FAIL"
			if field(rec, "role") == "orchestrator" && !claims {
				unfinished["role"] = rec["stage"]
			}
			rec, event = unfinished, "stage_attempt"
		}
		if _, indexed := rec["attempt_index"]; !isDispatchID(rec["dispatch_id"]) || (event == "stage_attempt" && !indexed) {
			unjoined++
			unjoinedTokens = addSome(unjoinedTokens, measured(rec["tokens"]))
			continue
		}
		row, seen := rows.get(did)
		if !seen {
			row = newDispatch()
			rows.set(did, row)
		}
		if row == nil {
			continue
		}
		if !row.join(rec, event, i+1) {
			rows.set(did, nil)
			invalid++
		} else if interrupted {
			row.attempts[len(row.attempts)-1].interrupted = true
		}
	}
	if selected == "" {
		return fail("no matching records")
	}

	report := &ReplayReport{}
	var text strings.Builder
	roles := newOrdered[string, *replayGroup]()
	repeated := map[string]bool{}
	printed := []any{}
	for _, e := range rows.entries() {
		if e.value == nil {
			continue
		}
		key := e.value.str("role") + " " + strconv.FormatInt(e.value.int("issue"), 10)
		d, row, line := e.value.explain(e.key, repeated[key])
		repeated[key] = true
		report.Dispatches = append(report.Dispatches, d)
		printed = append(printed, row)
		text.WriteString(line)
		group, ok := roles.get(d.Role)
		if !ok {
			group = &replayGroup{outcomes: newTally()}
			roles.set(d.Role, group)
		}
		group.add(d)
	}
	byRole := object{}
	for _, e := range roles.entries() {
		g := e.value
		byRole = append(byRole, member{e.key, object{{"dispatches", g.dispatches}, {"repeat_dispatches", g.repeats},
			{"tokens", g.tokens}, {"repeat_tokens", g.repeatTokens}, {"unrecorded", g.unrecorded}, {"waits", g.waits},
			{"wait_tokens", g.waitTokens}, {"outcomes", g.outcomes.object()}}})
		fmt.Fprintf(&text, "%s dispatches=%d repeat_dispatches=%d tokens=%s repeat_tokens=%s unrecorded=%d waits=%d wait_tokens=%s outcomes=%s\n",
			e.key, g.dispatches, g.repeats, orUnknown(g.tokens), orUnknown(g.repeatTokens), g.unrecorded, g.waits,
			orUnknown(g.waitTokens), dumps(g.outcomes.object(), false))
	}
	var missingEnd any
	if dispatchID == "" {
		missingEnd = end == nil
		if end == nil {
			text.WriteString("run_end: missing\n")
		} else {
			text.WriteString("run_end: " + dumps(end, false) + "\n")
		}
	}
	coverage := object{{"unjoined", unjoined}, {"unjoined_tokens", unjoinedTokens}, {"invalid_dispatches", invalid},
		{"skipped_lines", log.Skipped}, {"missing_run_end", missingEnd}}
	text.WriteString("coverage: " + dumps(coverage, false) + "\n")
	report.root = object{{"dispatches", printed}, {"roles", byRole}, {"run_end", end}, {"coverage", coverage}}
	report.text = text.String()
	return report, nil
}

func (g *replayGroup) add(d Dispatch) {
	g.dispatches++
	if d.Repeat {
		g.repeats++
	}
	if d.Wait != "" {
		g.waits++
	}
	if d.Tokens == nil {
		g.unrecorded++
	} else {
		g.tokens = addSome(g.tokens, d.Tokens)
		if d.Repeat {
			g.repeatTokens = addSome(g.repeatTokens, d.Tokens)
		}
		if d.Wait != "" {
			g.waitTokens = addSome(g.waitTokens, d.Tokens)
		}
	}
	outcome := d.Wait
	if outcome == "" {
		outcome = d.Decision
	}
	if outcome == "" {
		outcome = "no-verdict"
		if contains(d.Gaps, "decision") {
			outcome = "missing"
		}
	}
	g.outcomes.add(outcome)
}

func orUnknown(n *Number) string {
	if n == nil {
		return "?"
	}
	return n.String()
}

func known(s string) string {
	if s == "" {
		return "?"
	}
	return s
}

// explain finishes a joined dispatch: what is missing, what it cost in all, its
// JSON row and its text lines.
func (d *dispatch) explain(id string, repeat bool) (Dispatch, object, string) {
	total := d.totalUsage()
	out := Dispatch{ID: id, Role: d.str("role"), Issue: d.int("issue"), PR: d.int("pr"), InputSHA: d.str("input_sha"),
		Execution: d.str("execution"), Decision: d.str("decision"), Wait: d.wait, Repeat: repeat,
		Tokens: total["tokens"], DurationS: total["duration_s"]}
	for _, phase := range []string{"start", "execution", "decision"} {
		if !d.order.has(phase) {
			out.Gaps = append(out.Gaps, phase)
		}
	}
	if contains(gateRoles, out.Role) && out.InputSHA == "" {
		out.Gaps = append(out.Gaps, "input_sha")
	}
	out.Gaps = append(out.Gaps, d.attemptGaps()...)
	if out.Tokens == nil {
		out.Gaps = append(out.Gaps, "tokens")
	}
	// A decision can name the planned write without a receipt, and neither it
	// nor a clean exit proves that the write was applied.
	effect, uncertain := "", d.str("effect_state") != "applied"
	if d.fields.has("effect") {
		if !d.order.has("effect_started") {
			out.Gaps = append(out.Gaps, "effect_started")
		}
		if state := d.str("effect_state"); state != "failed" && state != "applied" {
			out.Gaps = append(out.Gaps, "effect_completion")
		}
		answer := "no"
		if uncertain {
			answer = "yes"
		}
		effect = fmt.Sprintf(" effect=%s state=%s uncertain=%s", d.str("effect"), known(d.str("effect_state")), answer)
	}

	pr := "?"
	if out.PR > 0 {
		pr = strconv.FormatInt(out.PR, 10)
	}
	decision, gaps := out.Wait, strings.Join(out.Gaps, ",")
	if decision == "" {
		decision = known(out.Decision)
	}
	if gaps == "" {
		gaps = "-"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s issue=%d pr=%s input_sha=%s execution=%s decision=%s tokens=%s duration_s=%s gaps=%s%s\n",
		id, out.Role, out.Issue, pr, known(out.InputSHA), known(out.Execution), decision, orUnknown(out.Tokens),
		orUnknown(out.DurationS), gaps, effect)
	for _, a := range d.attempts {
		ended := "retry=FAIL"
		if a.interrupted {
			ended = "interrupted"
		}
		fmt.Fprintf(&b, "  attempt=%d %s tokens=%s\n", a.index, ended, orUnknown(a.usage["tokens"]))
	}
	if d.fields.has("attempt_index") {
		tokens, _ := d.usage.get("tokens")
		execution := out.Execution
		if execution == "" {
			execution = "None"
		}
		fmt.Fprintf(&b, "  attempt=%d final=%s tokens=%s\n", d.int("attempt_index"), execution, orUnknown(tokens))
	}
	return out, d.row(id, out, total, uncertain), b.String()
}

// attemptGaps names each launch slot with no record and each launch with no
// token figure. Its size follows the records, never an untrusted index.
func (d *dispatch) attemptGaps() []string {
	var gaps []string
	slots := func(start, stop int64) string {
		if stop == start+1 {
			return fmt.Sprintf("attempt_%d", start)
		}
		return fmt.Sprintf("attempts_%d-%d", start, stop-1)
	}
	expected := int64(1)
	for _, a := range d.attempts {
		if a.index > expected {
			gaps = append(gaps, slots(expected, a.index))
		}
		if a.usage["tokens"] == nil {
			gaps = append(gaps, fmt.Sprintf("attempt_%d_tokens", a.index))
		}
		expected = a.index + 1
	}
	if final := d.int("attempt_index"); final > expected {
		gaps = append(gaps, slots(expected, final))
	}
	return gaps
}

func (d *dispatch) row(id string, out Dispatch, total map[string]*Number, uncertain bool) object {
	order := object{}
	for _, e := range d.order.entries() {
		order = append(order, member{e.key, e.value})
	}
	usage := object{}
	for _, e := range d.usage.entries() {
		usage = append(usage, member{e.key, e.value})
	}
	for _, name := range usageFields {
		if !d.usage.has(name) {
			usage = append(usage, member{name, nil})
		}
	}
	row := object{{"dispatch_id", id}, {"order", order}, {"usage", usage}, {"wait", orNull(d.wait)}}
	for _, e := range d.fields.entries() {
		value := e.value
		if e.key == "attempts" {
			attempts := make([]any, len(d.attempts))
			for i, a := range d.attempts {
				item := object{{"attempt_index", a.index}, {"order", a.order}, {"usage", usageObject(a.usage, additiveFields)}}
				if a.interrupted {
					item = append(item, member{"interrupted", true})
				}
				attempts[i] = item
			}
			value = attempts
		}
		row = append(row, member{e.key, value})
	}
	row = append(row, member{"repeat", out.Repeat})
	for _, name := range []string{"pr", "input_sha", "execution", "decision"} {
		if !d.fields.has(name) {
			row = append(row, member{name, nil})
		}
	}
	gaps := append([]string{}, out.Gaps...)
	row = append(row, member{"gaps", gaps},
		member{"total_usage", usageObject(total, append(append([]string{}, usageFields...), "retries"))})
	if d.fields.has("effect") {
		if !d.fields.has("effect_state") {
			row = append(row, member{"effect_state", nil})
		}
		row = append(row, member{"effect_uncertain", uncertain})
	}
	return row
}

const replayUsage = "Usage: pipeline-events.sh replay --file F (--run-id ID | --dispatch-id ID) [--json]\n"

const replayHelp = `Use both IDs to disambiguate a dispatch. Only records with both IDs join.
Order is the position among JSON objects. A repeat is another dispatch in this
selection for the same issue and role, not a measure of wasted work.
Tokens exclude cache reads. ? or null means unrecorded; skipped lines are file-wide.
Indexed retries appear under attempts. usage is final; total_usage includes retries.
Duration covers the dispatch once. Role sums include only known dispatch totals.
Only an applied receipt confirms a write. Failed or interrupted effects can be partial.
`

// options reads --name value pairs, each at most once, and the --json switch.
func options(args []string, names ...string) (map[string]string, bool) {
	opts := map[string]string{}
	for i := 0; i < len(args); i++ {
		name, value := args[i], "true"
		if _, seen := opts[name]; seen {
			return nil, false
		}
		if name != "--json" {
			if !contains(names, name) || i+1 >= len(args) {
				return nil, false
			}
			i++
			if value = args[i]; value == "" || strings.HasPrefix(value, "--") {
				return nil, false
			}
		}
		opts[name] = value
	}
	return opts, true
}

func (c *cli) snapshot(path string) (Log, error) {
	if c.ReadLog == nil {
		return Log{}, errNotSupplied
	}
	log, err := c.ReadLog(path)
	if err == nil && log.Missing {
		err = errors.New("no such file")
	}
	return log, err
}

// replay is `pipeline-events.sh replay`.
func (c *cli) replay(args []string) int {
	if len(args) == 1 && args[0] == "--help" {
		c.printf("%s%s", replayUsage, replayHelp)
		return 0
	}
	opts, ok := options(args, "--file", "--run-id", "--dispatch-id")
	run, id := opts["--run-id"], opts["--dispatch-id"]
	if !ok || opts["--file"] == "" || (run == "" && id == "") || (run != "" && !matches(runPattern, run)) ||
		(id != "" && !isDispatchID(id)) {
		c.errorf("%s", replayUsage)
		return 2
	}
	log, err := c.snapshot(opts["--file"])
	if err != nil {
		c.errorf("pipeline-events: replay: a readable JSONL file is required\n")
		return 1
	}
	report, err := Replay(log, run, id)
	if err != nil {
		c.errorf("%v\n", err)
		return 1
	}
	if opts["--json"] != "" {
		c.printf("%s\n", report.JSON())
	} else {
		c.printf("%s", report.Text())
	}
	return 0
}

// ── effectiveness: review gates and trials on matched inputs ─────────────────

// ErrEvidence is saved evidence that cannot be used: an unreadable snapshot or
// an entry of the wrong shape. The report refuses rather than read it as an
// empty period.
var ErrEvidence = errors.New("pipeline-events: effectiveness: unreadable snapshot or invalid evidence")

// ErrRepository is a snapshot that holds more than one repository, whose issue
// and pull request numbers would then collide.
var ErrRepository = errors.New("pipeline-events: effectiveness: ambiguous repository")

// EffectivenessInput is a snapshot and what it is judged against.
type EffectivenessInput struct {
	Log Log
	// Baseline is the earlier period or bench export to compare with.
	Baseline *Log
	// Commits and Regresses are saved provider answers. nil is not supplied,
	// which is unknown and not an empty period.
	Commits   []Commit
	Regresses []Regression
}

// EffectivenessReport compares review gates on identical inputs, and two
// snapshots on the inputs both of them hold.
type EffectivenessReport struct{ Document }

// Effectiveness builds the comparison. Inputs that only one side holds, and
// inputs measured twice on one side, are left out of the matched figures and
// counted as unmatched.
func Effectiveness(in EffectivenessInput) (*EffectivenessReport, error) {
	for _, c := range in.Commits {
		if _, ok := parseDay(firstRunes(c.Date, 10)); !ok {
			return nil, ErrEvidence
		}
	}
	for _, r := range in.Regresses {
		if _, ok := parseDay(firstRunes(r.Date, 10)); !ok || !isDigits(r.Regresses) || strings.Trim(r.Regresses, "0") == "" {
			return nil, ErrEvidence
		}
	}
	var after *samples
	if in.Baseline != nil {
		after = newSamples()
	}
	data, _, err := effectiveness(in.Log, in.Commits, in.Regresses, after)
	if err != nil {
		return nil, err
	}
	if in.Baseline != nil {
		before := newSamples()
		_, coverage, err := effectiveness(*in.Baseline, nil, nil, before)
		if err != nil {
			return nil, err
		}
		gates, err := compareSamples(before.gates, after.gates, false)
		if err != nil {
			return nil, err
		}
		workloads, err := compareSamples(before.workloads, after.workloads, true)
		if err != nil {
			return nil, err
		}
		data = append(data, member{"baseline_coverage", coverage},
			member{"comparison", object{{"gates", gates}, {"workloads", workloads}}})
	}
	return &EffectivenessReport{Document{data}}, nil
}

// Text is the plain report.
func (r *EffectivenessReport) Text() string {
	var b strings.Builder
	b.WriteString("Matched inputs: first full verdicts; tokens include repeats and waits, not cache reads.\n" +
		"PR-level marked fixes and escape signals are proxies, not confirmed defects. null = unknown.\n")
	for _, m := range r.root {
		rows, ok := m.value.(object)
		if !ok || len(rows) == 0 || !contains([]string{"dispatches", "matched_inputs", "retry_attempts"}, m.key) {
			b.WriteString(m.key + ": " + dumps(m.value, true) + "\n")
			continue
		}
		rows = append(object{}, rows...)
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].key < rows[j].key })
		for _, row := range rows {
			b.WriteString(m.key + " " + row.key + ": " + dumps(row.value, true) + "\n")
		}
	}
	return b.String()
}

// sample is one completed measurement; nil marks an input that was measured
// twice or not in full, which no comparison may use.
type sample struct {
	run string
	get func(name string) any
}

// samples are the measurements one snapshot offers a comparison: single gate
// decisions, and whole trials. Their costs are never added.
type samples struct {
	gates     *orderedMap[string, *sample]
	workloads *orderedMap[string, *sample]
}

func newSamples() *samples {
	return &samples{newOrdered[string, *sample](), newOrdered[string, *sample]()}
}

// save keeps the only measurement of an input. A repeat is ambiguous, not a
// second completion: never the fastest, the first or the last.
func save(group *orderedMap[string, *sample], key string, s *sample) {
	if group.has(key) {
		s = nil
	}
	group.set(key, s)
}

// workload keeps one whole trial, its retries included.
func (s *samples) workload(rec Event) error {
	repo, run, verdict := field(rec, "repo"), rec["run_id"], field(rec, "verdict")
	if trimSpace(repo) == "" || !matches(runPattern, run) || (verdict != "PASS" && verdict != "FAIL") {
		return ErrEvidence
	}
	key := []string{strings.ToLower(repo)}
	for _, name := range []string{"workload_digest", "environment_digest", "policy_digest"} {
		if !matches(digestPattern, rec[name]) {
			return ErrEvidence
		}
		key = append(key, field(rec, name))
	}
	save(s.workloads, strings.Join(key, "\x00"), &sample{field(rec, "run_id"), func(name string) any { return rec[name] }})
	return nil
}

type runKey struct{ run, dispatch string }

func effectiveness(log Log, commits []Commit, regresses []Regression, kept *samples) (data, coverage object, err error) {
	rows := newOrdered[runKey, *dispatch]()
	repos := map[runKey]string{}
	retries := newOrdered[string, *Spend]()
	retry := func(role string) *Spend {
		s, ok := retries.get(role)
		if !ok {
			s = &Spend{}
			retries.set(role, s)
		}
		return s
	}
	unjoined := &Spend{}
	var invalidDispatches int
	var prEvents, findingRecords []Event
	repo := ""
	for i, rec := range log.Events {
		name := field(rec, "repo")
		if rec["repo"] != nil && rec["repo"] != "" {
			if name == "" || (repo != "" && strings.ToLower(name) != repo) {
				return nil, nil, ErrRepository
			}
			repo = strings.ToLower(name)
		}
		event, role := field(rec, "event"), field(rec, "role")
		issue, _ := identity(rec["issue"])
		pr, hasPR := positive(rec["pr"])
		if event == "workload_complete" && kept != nil {
			if err := kept.workload(rec); err != nil {
				return nil, nil, err
			}
			continue
		}
		if event == "finding_outcome" {
			findingRecords = append(findingRecords, rec)
			continue
		}
		if hasPR && ((event == "merged" && role == "orchestrator") || (event == "developer" && role == "developer")) {
			prEvents = append(prEvents, Event{"event": event, "role": role, "issue": issue, "pr": pr})
		}
		if !contains(launchEvents, event) && event != "usage" && !isRole(event) {
			continue
		}
		_, indexed := rec["attempt_index"]
		if event == "usage" || !matches(runPattern, rec["run_id"]) || !isDispatchID(rec["dispatch_id"]) ||
			(event == "stage_attempt" && !indexed) {
			if event == "stage_attempt" && isRole(role) && field(rec, "verdict") == "FAIL" {
				retry(role).charge(measured(rec["tokens"]))
			} else if event != "stage_effect" {
				unjoined.charge(measured(rec["tokens"]))
			}
			continue
		}
		key := runKey{field(rec, "run_id"), field(rec, "dispatch_id")}
		row, seen := rows.get(key)
		if !seen {
			row = newDispatch()
			rows.set(key, row)
		}
		if row == nil {
			continue
		}
		if !row.join(rec, event, i+1) {
			rows.set(key, nil)
			invalidDispatches++
		} else if trimSpace(name) != "" {
			repos[key] = repo
		}
	}
	found, invalidFindings := citedFindings(findingRecords)
	gates := gateComparison{retry: retry, repos: repos, kept: kept, tasks: newOrdered[string, *matchedTask]()}
	roles := gates.summarise(rows)
	pairs, repeated := gates.pairs()
	coverage = object{{"invalid_dispatches", invalidDispatches}, {"invalid_findings", invalidFindings},
		{"missing_inputs", gates.missingInputs}, {"mixed_policy_roles", gates.mixedPolicies},
		{"unjoined", unjoined.object()}, {"skipped_lines", log.Skipped}}
	attempts := object{}
	for _, e := range retries.entries() {
		attempts = append(attempts, member{e.key, e.value.object()})
	}
	data = object{{"dispatches", roles}, {"retry_attempts", attempts}, {"matched_inputs", pairs}, {"repeated_signals", repeated},
		{"pr_findings", found}, {"merged", mergedOutcome(prEvents, commits, regresses)}, {"coverage", coverage}}
	return data, coverage, nil
}

var pathCitation = regexp.MustCompile(`^[^\s\v\x1c-\x1f\x{85}\p{Z}]+:[0-9]+$`)

// citedFindings counts findings per role and the citations roles share. These
// are overlapping citations on a pull request, not matched defects: a bare
// "fixed" can mean only that the next review stopped naming the path, so a
// marked fix needs the developer's note or cause.
func citedFindings(records []Event) (object, int) {
	type citation struct {
		MergedPR
		at string
	}
	citations := newOrdered[citation, map[string]bool]()
	outcomes := newOrdered[string, *tally]()
	invalid := 0
	for _, rec := range findingViews(records) {
		stage := field(rec, "stage")
		outcome, _ := findingState(rec).(string)
		issue, hasIssue := positive(rec["issue"])
		pr, hasPR := positive(rec["pr"])
		// A head-bound record cites a digest of its site, never the path.
		name, shape := "finding", pathCitation
		if _, bound := rec["task"]; bound {
			name, shape = "site", digestPattern
		}
		if field(rec, "role") != "orchestrator" || !contains(reviewRoles, stage) || !contains(outcomeNames, outcome) ||
			!hasIssue || !hasPR || !matches(shape, rec[name]) {
			invalid++
			continue
		}
		counts, ok := outcomes.get(stage)
		if !ok {
			counts = newTally()
			outcomes.set(stage, counts)
		}
		counts.add(outcome)
		cause := field(rec, "cause")
		marked := outcome == "fixed" && cause != "false-alarm" &&
			(contains(findingCauses, cause) || trimSpace(field(rec, "note")) != "")
		key := citation{MergedPR{issue, pr}, field(rec, name)}
		stages, ok := citations.get(key)
		if !ok {
			stages = map[string]bool{}
			citations.set(key, stages)
		}
		stages[stage] = stages[stage] || marked
	}
	roles := object{}
	for _, e := range outcomes.entries() {
		distinct, shared, fixed, exclusive := 0, 0, 0, 0
		for _, c := range citations.entries() {
			marked, cited := c.value[e.key]
			if !cited {
				continue
			}
			distinct++
			if len(c.value) > 1 {
				shared++
			}
			if marked {
				fixed++
				if len(c.value) == 1 {
					exclusive++
				}
			}
		}
		roles = append(roles, member{e.key, object{{"outcomes", e.value.object()}, {"distinct_citations", distinct},
			{"shared_citations", shared}, {"marked_fixed", fixed}, {"exclusive_marked_fixed", exclusive}, {"confirmed_defects", nil}}})
	}
	shared, fixed := 0, 0
	for _, c := range citations.entries() {
		if len(c.value) > 1 {
			shared++
		}
		for _, marked := range c.value {
			if marked {
				fixed++
				break
			}
		}
	}
	return object{{"roles", roles}, {"confirmed_defects", nil}, {"distinct_citations", citations.size()},
		{"shared_citations", shared}, {"marked_fixed", fixed}}, invalid
}

// mergedOutcome counts merged pull requests, their fix rounds and what later
// undid them. Without a saved export the answer is unknown.
func mergedOutcome(records []Event, commits []Commit, regresses []Regression) object {
	merged := map[string]bool{}
	for _, run := range mergedRuns(records, func(Event) bool { return true }) {
		merged[run.pr] = true
	}
	developers := developerRuns(records)
	observed, rounds := 0, 0
	for pr := range merged {
		if developers[pr] > 0 {
			observed++
			rounds += fixRounds(developers, pr)
		}
	}
	var fixes, undone, repaired, signals any
	if observed > 0 {
		fixes = rounds
	}
	hit := map[string]bool{}
	if commits != nil {
		back := reverted(commits, merged)
		undone = len(back)
		for pr := range back {
			hit[pr] = true
		}
	}
	if regresses != nil {
		forward := fixedForward(regresses, merged)
		repaired = len(forward)
		for pr := range forward {
			hit[pr] = true
		}
	}
	if commits != nil && regresses != nil {
		signals = len(hit)
	}
	return object{{"prs", len(merged)}, {"missing_developer", len(merged) - observed}, {"fix_rounds", fixes},
		{"reverted_prs", undone}, {"regressed_prs", repaired}, {"escape_signal_prs", signals}, {"escaped_defects", nil}}
}

// policyGroup is one role's decisions on one input under one policy.
type policyGroup struct {
	Spend
	decided       bool
	firstBlock    bool
	firstPosition int
	blocks        int
	passes        int
	waits         int
}

// matchedTask is one exact input: issue, PR, head, base, spec and environment.
type matchedTask struct {
	issue, pr int64
	roles     *orderedMap[string, *orderedMap[string, *policyGroup]]
}

type gateComparison struct {
	retry         func(role string) *Spend
	repos         map[runKey]string
	kept          *samples
	tasks         *orderedMap[string, *matchedTask]
	missingInputs int
	mixedPolicies int
}

// roleTotal is every dispatch of one role in the snapshot.
type roleTotal struct {
	Spend
	waits                                       Spend
	missingDecisions, runnerFailures, restamped int
	// gate says that the role judges, so full verdicts are counted.
	gate, judged           bool
	fullBlocks, fullPasses int
}

// effectApplied says whether a declared write has both receipts, in order,
// before the decision. A historical judgment that declares none stays usable.
func (d *dispatch) effectApplied() bool {
	if !d.fields.has("effect") {
		return true
	}
	at := func(name string) int { n, _ := d.order.get(name); return n }
	return at("execution") < at("effect_started") && at("effect_started") < at("effect_applied") && at("effect_applied") < at("decision")
}

func (g *gateComparison) summarise(rows *orderedMap[runKey, *dispatch]) object {
	totals := newOrdered[string, *roleTotal]()
	for _, e := range rows.entries() {
		d := e.value
		if d == nil {
			continue
		}
		role, decision := d.str("role"), d.str("decision")
		total, ok := totals.get(role)
		if !ok {
			total = &roleTotal{gate: contains(gateRoles, role)}
			totals.set(role, total)
		}
		tokens, _ := d.usage.get("tokens")
		total.charge(tokens)
		for _, a := range d.attempts {
			g.retry(role).charge(a.usage["tokens"])
		}
		if !d.order.has("decision") {
			total.missingDecisions++
		}
		if d.str("execution") == "FAIL" {
			total.runnerFailures++
		}
		if d.wait != "" {
			total.waits.charge(tokens)
		}
		restamp := contains(restamps, decision)
		if restamp {
			total.restamped++
		}
		if !total.gate {
			continue
		}
		reviewed := d.wait == "" && decision != "" && decision != "BLOCKED" && !restamp &&
			d.str("execution") != "FAIL" && d.effectApplied()
		usage := d.totalUsage()
		bound := d.fields.has("policy_digest")
		if g.kept != nil && d.int("pr") > 0 && g.repos[e.key] != "" && bound {
			g.sample(e.key, d, usage, reviewed)
		}
		if restamp {
			continue
		}
		blocked := contains(blockVerdicts, decision)
		total.judged = true
		if reviewed && blocked {
			total.fullBlocks++
		} else if reviewed {
			total.fullPasses++
		}
		if d.int("pr") == 0 || !bound {
			g.missingInputs++
			continue
		}
		group := g.group(d, role)
		group.charge(usage["tokens"])
		switch {
		case d.wait != "":
			group.waits++
		case reviewed:
			position, _ := d.order.get("decision")
			if !group.decided || position < group.firstPosition {
				group.decided, group.firstBlock, group.firstPosition = true, blocked, position
			}
			if blocked {
				group.blocks++
			} else {
				group.passes++
			}
		}
	}
	out := object{}
	for _, e := range totals.entries() {
		t := e.value
		row := append(object{{"missing_decisions", t.missingDecisions}, {"runner_failures", t.runnerFailures},
			{"waits", t.waits.object()}, {"restamps", t.restamped}}, t.Spend.object()...)
		if t.judged {
			row = append(row, member{"full_blocks", t.fullBlocks}, member{"full_passes", t.fullPasses})
		}
		out = append(out, member{e.key, row})
	}
	return out
}

// sample offers one gate decision to a comparison. Runner success alone is no
// completed review; a real negative decision is.
func (g *gateComparison) sample(key runKey, d *dispatch, usage map[string]*Number, reviewed bool) {
	at := func(name string) int { n, _ := d.order.get(name); return n }
	full := reviewed && d.str("execution") == "PASS" && at("start") < at("execution") && at("execution") < at("decision")
	id := fmt.Sprintf("%s\x00%s\x00%d\x00%d\x00%s", g.repos[key], d.str("role"), d.int("issue"), d.int("pr"), d.str("input_sha"))
	for _, f := range contextFields {
		id += "\x00" + d.str(f.name)
	}
	var s *sample
	if full {
		s = &sample{key.run + "\x00" + key.dispatch, func(name string) any {
			if n := usage[name]; n != nil {
				return *n
			}
			return nil
		}}
	}
	save(g.kept.gates, id, s)
}

func (g *gateComparison) group(d *dispatch, role string) *policyGroup {
	id := fmt.Sprintf("%d %d", d.int("issue"), d.int("pr"))
	for _, name := range []string{"input_sha", "base_sha", "spec_key", "environment_digest"} {
		id += " " + d.str(name)
	}
	task, ok := g.tasks.get(id)
	if !ok {
		task = &matchedTask{d.int("issue"), d.int("pr"), newOrdered[string, *orderedMap[string, *policyGroup]]()}
		g.tasks.set(id, task)
	}
	policies, ok := task.roles.get(role)
	if !ok {
		policies = newOrdered[string, *policyGroup]()
		task.roles.set(role, policies)
	}
	group, ok := policies.get(d.str("policy_digest"))
	if !ok {
		group = &policyGroup{}
		policies.set(d.str("policy_digest"), group)
	}
	return group
}

// pairs compares two gates on the inputs both decided. A policy digest pins the
// role's own profile, so it is compared within a role, and a role seen under
// two policies is left out rather than picked from.
func (g *gateComparison) pairs() (object, []any) {
	type side struct {
		Spend
		onlyBlock, repeats int
	}
	type pairing struct {
		tasks, both, neither int
		sides                map[string]*side
	}
	pairs := newOrdered[[2]string, *pairing]()
	repeated := []any{}
	for _, t := range g.tasks.entries() {
		comparable := map[string]*policyGroup{}
		for _, r := range t.value.roles.entries() {
			policies := r.value.entries()
			if len(policies) > 1 {
				g.mixedPolicies++
			}
			for _, p := range policies {
				group := p.value
				var first any
				if group.decided {
					first = group.firstBlock
				}
				if group.blocks > 1 || group.waits > 1 {
					repeated = append(repeated, append(object{{"issue", t.value.issue}, {"pr", t.value.pr}, {"role", r.key},
						{"first_block", first}, {"blocks", group.blocks}, {"passes", group.passes}, {"waits", group.waits}},
						group.Spend.object()...))
				}
				if len(policies) == 1 && group.decided {
					comparable[r.key] = group
				}
			}
		}
		names := sortedKeys(comparable)
		for i, a := range names {
			for _, b := range names[i+1:] {
				key := [2]string{a, b}
				p, ok := pairs.get(key)
				if !ok {
					p = &pairing{sides: map[string]*side{a: {}, b: {}}}
					pairs.set(key, p)
				}
				p.tasks++
				one, two := comparable[a].firstBlock, comparable[b].firstBlock
				if one && two {
					p.both++
				} else if !one && !two {
					p.neither++
				}
				for _, name := range key {
					group, target := comparable[name], p.sides[name]
					if one != two && group.firstBlock {
						target.onlyBlock++
					}
					target.repeats += group.Events - 1
					target.Events += group.Events
					target.Unrecorded += group.Unrecorded
					target.Tokens = addSome(target.Tokens, group.Tokens)
				}
			}
		}
	}
	out := object{}
	for _, e := range pairs.entries() {
		sides := object{}
		for _, name := range e.key {
			s := e.value.sides[name]
			sides = append(sides, member{name, append(object{{"only_block", s.onlyBlock}, {"repeats", s.repeats}}, s.Spend.object()...)})
		}
		out = append(out, member{e.key[0] + "/" + e.key[1], object{{"tasks", e.value.tasks}, {"both_block", e.value.both},
			{"neither_block", e.value.neither}, {"roles", sides}}})
	}
	return out, repeated
}

// trialCost is what a side's matched trials cost, the failed ones included:
// losing an expensive task must not look like an improvement.
type trialCost struct {
	attempted, failed, unmetered int
	tokens                       *Number
}

func (t *trialCost) add(s *sample) {
	t.attempted++
	if s.get("verdict") == "FAIL" {
		t.failed++
	}
	tokens := measured(s.get("tokens"))
	if tokens == nil {
		t.unmetered++
		t.tokens = nil
	} else if t.unmetered == 0 {
		t.tokens = addSome(t.tokens, tokens)
	}
}

func (t *trialCost) object() object {
	var each *float64
	if successes := t.attempted - t.failed; successes > 0 && t.tokens != nil {
		v := t.tokens.Float64() / float64(successes)
		each = &v
	}
	return object{{"attempted", t.attempted}, {"failed", t.failed}, {"tokens", t.tokens}, {"unmetered", t.unmetered},
		{"tokens_per_success", each}}
}

// compareSamples sets two snapshots side by side on the inputs each measured
// exactly once, in different runs.
func compareSamples(before, after *orderedMap[string, *sample], trials bool) (object, error) {
	var left, right []*sample
	var baseCost, candidateCost trialCost
	for _, e := range before.entries() {
		candidate, _ := after.get(e.key)
		if e.value == nil || candidate == nil || e.value.run == candidate.run {
			continue
		}
		if trials {
			baseCost.add(e.value)
			candidateCost.add(candidate)
			if e.value.get("verdict") != "PASS" || candidate.get("verdict") != "PASS" {
				continue
			}
		}
		left, right = append(left, e.value), append(right, candidate)
	}
	baseline, err := efficiency(left)
	if err != nil {
		return nil, err
	}
	candidate, err := efficiency(right)
	if err != nil {
		return nil, err
	}
	out := object{{"baseline", baseline}, {"candidate", candidate}, {"baseline_unmatched_inputs", before.size() - len(left)},
		{"candidate_unmatched_inputs", after.size() - len(right)}}
	if trials {
		out = append(out, member{"trials", object{{"baseline", baseCost.object()}, {"candidate", candidateCost.object()}}})
	}
	return out, nil
}

// efficiency totals the completions of one side. A figure that one completion
// lacks is unknown: no partial sum is ever divided by the full count.
func efficiency(rows []*sample) (object, error) {
	quality, err := adjudicated(rows)
	if err != nil {
		return nil, err
	}
	var median, tail, each any
	figures := object{}
	names := append(append([]string{}, usageFields...), "retries", "api_calls", "test_cpu_s", "test_elapsed_s", "subprocesses")
	limit := Number{i: new(big.Int).Lsh(big.NewInt(1), 63)}
	for _, name := range names {
		var values []Number
		total := IntNumber(0)
		for _, row := range rows {
			// Fractional seconds are measurements; every other figure is a count.
			value := measured(row.get(name))
			if strings.HasSuffix(name, "_s") {
				value = figureOf(row.get(name))
			}
			if value == nil || value.cmp(limit) >= 0 {
				break
			}
			values = append(values, *value)
			total = total.plus(*value)
		}
		if len(rows) == 0 || len(values) != len(rows) {
			figures = append(figures, member{name, nil})
			continue
		}
		figures = append(figures, member{name, total})
		switch name {
		case "tokens":
			each = total.Float64() / float64(len(rows))
		case "duration_s":
			sort.SliceStable(values, func(i, j int) bool { return values[i].cmp(values[j]) < 0 })
			n := len(values)
			median = values[(n-1)/2].plus(values[n/2]).Float64() / 2
			tail = values[(95*n-1)/100]
		}
	}
	out := append(object{{"completions", len(rows)}, {"duration_s_p50", median}, {"duration_s_p95", tail}}, quality...)
	return append(append(out, figures...), member{"tokens_per_completion", each}), nil
}

// idSet reads a list of stable ids.
func idSet(v any) (map[string]bool, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, ErrEvidence
	}
	ids := map[string]bool{}
	for _, item := range list {
		if !matches(runPattern, item) {
			return nil, ErrEvidence
		}
		ids[item.(string)] = true
	}
	return ids, nil
}

// adjudicated counts the distinct defects trials confirm. They stay unknown
// unless every trial supplies the evidence for the same gates.
func adjudicated(rows []*sample) (object, error) {
	quality := object{{"confirmed_defects", nil}, {"by_role", nil}, {"exclusive_by_role", nil}, {"escaped_defects", nil}, {"regressions", nil}}
	if len(rows) == 0 {
		return quality, nil
	}
	all := func(name string) bool {
		for _, row := range rows {
			if row.get(name) == nil {
				return false
			}
		}
		return true
	}
	for i, name := range []string{"escaped_defects", "regressions"} {
		if !all(name) {
			continue
		}
		union := map[string]bool{}
		for _, row := range rows {
			ids, err := idSet(row.get(name))
			if err != nil {
				return nil, err
			}
			for id := range ids {
				union[id] = true
			}
		}
		quality[3+i].value = len(union)
	}
	if !all("confirmed_defects") {
		return quality, nil
	}
	roles, sizes := map[string]map[string]bool{}, map[int]bool{}
	for _, row := range rows {
		evidence, ok := row.get("confirmed_defects").(map[string]any)
		if !ok {
			return nil, ErrEvidence
		}
		for role, list := range evidence {
			if !contains(gateRoles, role) {
				return nil, ErrEvidence
			}
			ids, err := idSet(list)
			if err != nil {
				return nil, err
			}
			if roles[role] == nil {
				roles[role] = map[string]bool{}
			}
			for id := range ids {
				roles[role][id] = true
			}
		}
		sizes[len(evidence)] = true
	}
	// Every trial names a subset of these gates, so equal sizes mean equal sets.
	if len(roles) == 0 || len(sizes) != 1 || !sizes[len(roles)] {
		return quality, nil
	}
	owners := map[string]int{}
	for _, ids := range roles {
		for id := range ids {
			owners[id]++
		}
	}
	byRole, exclusive := object{}, object{}
	for _, role := range sortedKeys(roles) {
		alone := 0
		for id := range roles[role] {
			if owners[id] == 1 {
				alone++
			}
		}
		byRole = append(byRole, member{role, len(roles[role])})
		exclusive = append(exclusive, member{role, alone})
	}
	quality[0].value, quality[1].value, quality[2].value = len(owners), byRole, exclusive
	return quality, nil
}

const effectivenessUsage = "Usage: pipeline-events.sh effectiveness --file F [--baseline F] [--commits F] [--regresses F] [--json]\n"

const effectivenessHelp = `One repository only: events JSONL and optional saved list-default-commits and list-regresses arrays.
Pairs compare first full decisions on identical issue/PR/head/base/spec/environment, one policy per role.
Matched costs include repeats, waits and indexed retries; token totals exclude cache reads.
Whole-log dispatches show final usage; retry_attempts counts retries separately, including unlinked ones.
PR citations and escape signals are not matched defects. null means unknown.
--baseline compares two saved JSONL files (--file is candidate). Gate pairs require
one successful execution and full decision per repo/role/input/policy on both sides.
A judgment declaring an effect needs matching started and applied receipts before its decision.
Join failed stage_attempt launches to stage_complete by run_id, dispatch_id and positive
attempt_index (from 1). Missing launch slots make additive costs unknown. Duration is
the final cumulative duration_s, never summed over launches. Historical decisions
without effect fields remain comparable; unindexed retries stay outside gate costs.
For whole trials, save one workload_complete event per input per side:
  repo, run_id (different per side), verdict PASS or FAIL, workload_digest
  (inputs + trial slot), environment_digest, policy_digest (required verification).
Digests are lowercase SHA-256 hex. PASS must mean equivalent work completed.
Optional totals including retries: duration_s, tokens (excluding cache reads),
input_tokens, output_tokens, cache_write_tokens, cache_read_tokens, retries,
tool_uses, api_calls, subprocesses, test_cpu_s, test_elapsed_s.
Only supply adjudicated, complete inventories: confirmed_defects is an object
mapping the same gate roles in every trial to stable ID arrays; escaped_defects and regressions
are ID arrays. Use [] for known none, omit unknown evidence. IDs: [A-Za-z0-9._:-]{1,100}.
Reports show matched totals, median and nearest-rank p95. Incomplete metrics are null.
workloads.trials also counts independent pairs with FAIL results. tokens_per_success
includes failed attempts in the numerator; missing usage or no successes gives null.
Gates and whole workloads are separate samples; never add their costs.
`

// export reads a saved provider answer: a JSON array of objects, each with a
// real date. Anything else is no evidence of an empty period.
func (c *cli) export(path string) ([]object, error) {
	if c.ReadFile == nil {
		return nil, ErrEvidence
	}
	data, err := c.ReadFile(path)
	if err != nil {
		return nil, ErrEvidence
	}
	v, err := loads(bytes.ToValidUTF8(data, []byte("\uFFFD")))
	if err != nil {
		return nil, ErrEvidence
	}
	list, ok := v.([]any)
	if !ok {
		return nil, ErrEvidence
	}
	out := make([]object, 0, len(list))
	for _, item := range list {
		entry, ok := item.(object)
		if !ok {
			return nil, ErrEvidence
		}
		raw, _ := entry.get("date")
		date, _ := raw.(string)
		if _, ok := parseDay(firstRunes(date, 10)); !ok {
			return nil, ErrEvidence
		}
		out = append(out, entry)
	}
	return out, nil
}

// effectiveness is `pipeline-events.sh effectiveness`.
func (c *cli) effectiveness(args []string) int {
	if len(args) == 1 && args[0] == "--help" {
		c.printf("%s%s", effectivenessUsage, effectivenessHelp)
		return 0
	}
	opts, ok := options(args, "--file", "--baseline", "--commits", "--regresses")
	if !ok || opts["--file"] == "" {
		c.errorf("%s", effectivenessUsage)
		return 2
	}
	in, err := c.effectivenessInput(opts)
	if err == nil {
		var report *EffectivenessReport
		if report, err = Effectiveness(in); err == nil {
			if opts["--json"] != "" {
				c.printf("%s\n", report.JSON())
			} else {
				c.printf("%s", report.Text())
			}
			return 0
		}
	}
	c.errorf("%v\n", err)
	return 1
}

func (c *cli) effectivenessInput(opts map[string]string) (EffectivenessInput, error) {
	var in EffectivenessInput
	log, err := c.snapshot(opts["--file"])
	if err != nil {
		return in, ErrEvidence
	}
	in.Log = log
	if path := opts["--baseline"]; path != "" {
		baseline, err := c.snapshot(path)
		if err != nil {
			return in, ErrEvidence
		}
		in.Baseline = &baseline
	}
	if path := opts["--commits"]; path != "" {
		entries, err := c.export(path)
		if err != nil {
			return in, err
		}
		in.Commits = []Commit{}
		for _, entry := range entries {
			subject, _ := entry.get("subject")
			date, _ := entry.get("date")
			if _, ok := subject.(string); !ok {
				return in, ErrEvidence
			}
			in.Commits = append(in.Commits, Commit{subject.(string), date.(string)})
		}
	}
	if path := opts["--regresses"]; path != "" {
		entries, err := c.export(path)
		if err != nil {
			return in, err
		}
		in.Regresses = []Regression{}
		for _, entry := range entries {
			number, _ := entry.get("regresses")
			date, _ := entry.get("date")
			pr, ok := positive(number)
			if !ok {
				return in, ErrEvidence
			}
			in.Regresses = append(in.Regresses, Regression{strconv.FormatInt(pr, 10), date.(string)})
		}
	}
	return in, nil
}

// ── score: sampled judge grades ──────────────────────────────────────────────

// Scorer is one valid scorers/<slug>/ directory.
type Scorer struct {
	Slug         string
	Roles        []string
	PassScore    float64
	Sample       int
	MergedOnly   bool
	JudgeProfile string
	Rubric       string

	labels object
}

// Labels are the scores a judge may give, as the JSON object the prompt shows.
func (s *Scorer) Labels() string { return dumps(s.labels, false) }

var (
	scorerRole    = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
	scorerSlug    = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	scorerLabel   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+-]*$`)
	profileName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)
	batchPattern  = regexp.MustCompile(`^[a-fA-F0-9]{32}$`)
	numberedStart = regexp.MustCompile(`^[1-9][0-9]*$`)
	usageMarker   = regexp.MustCompile(`^talos:usage runner=([a-z]+) tokens=(null|[0-9]{1,15}) input=(null|[0-9]{1,15}) output=(null|[0-9]{1,15}) cache_write=(null|[0-9]{1,15}) cache_read=(null|[0-9]{1,15})$`)
)

// ParseScorer checks scorer.json and rubric.md; a nil file is unreadable.
// scheduled adds the stricter label names of a quality batch. The error is the
// detail Talos prints with scorer-invalid.
func ParseScorer(slug string, config, rubric []byte, scheduled bool) (*Scorer, error) {
	if config == nil {
		return nil, errors.New("scorer.json unreadable")
	}
	v, err := loads(config)
	if err != nil {
		return nil, errors.New("scorer.json is not JSON")
	}
	cfg, ok := v.(object)
	if !ok {
		return nil, errors.New("scorer.json is not an object")
	}
	s := &Scorer{Slug: slug}
	raw, _ := cfg.get("roles")
	roles, _ := raw.([]any)
	for _, role := range roles {
		if matches(scorerRole, role) {
			s.Roles = append(s.Roles, role.(string))
		}
	}
	if len(s.Roles) == 0 || len(s.Roles) != len(roles) {
		return nil, errors.New("roles must be a non-empty list of names")
	}
	unit := func(v any) bool {
		n := figureOf(v)
		return n != nil && n.cmp(IntNumber(1)) <= 0
	}
	raw, _ = cfg.get("labels")
	labels, _ := raw.(object)
	if len(labels) == 0 {
		return nil, errors.New("labels must be a non-empty object")
	}
	for _, m := range distinct(labels) {
		if scheduled && !scorerLabel.MatchString(m.key) {
			return nil, errors.New("invalid label")
		}
		if m.key == "" || !unit(m.value) {
			return nil, errors.New("every label needs a score in 0..1")
		}
		s.labels = append(s.labels, m)
	}
	pass, _ := cfg.get("pass_score")
	if !unit(pass) {
		return nil, errors.New("pass_score must be in 0..1")
	}
	s.PassScore = figureOf(pass).Float64()
	raw, _ = cfg.get("sample")
	if n, ok := toNumber(raw); !ok || !n.IsInt() || n.sign() < 0 || n.cmp(IntNumber(100)) > 0 {
		return nil, errors.New("sample must be an integer 0..100")
	}
	sample, _ := integer(raw)
	s.Sample = int(sample)
	if raw, ok = cfg.get("merged_only"); ok {
		if s.MergedOnly, ok = raw.(bool); !ok {
			return nil, errors.New("merged_only must be a boolean")
		}
	}
	raw, _ = cfg.get("judge_profile")
	if !matches(profileName, raw) {
		return nil, errors.New("judge_profile must name a profile")
	}
	s.JudgeProfile = raw.(string)
	if rubric == nil || !utf8.Valid(rubric) {
		return nil, errors.New("rubric.md unreadable")
	}
	s.Rubric = universalNewlines(string(rubric))
	if trimSpace(s.Rubric) == "" || strings.Contains(s.Rubric, "\x00") {
		return nil, errors.New("rubric.md is empty")
	}
	s.Rubric = strings.TrimRight(s.Rubric, "\n")
	return s, nil
}

// distinct is a parsed object as a dict: a repeated key keeps its first place
// and its last value.
func distinct(o object) object {
	m := newOrdered[string, any]()
	for _, e := range o {
		m.set(e.key, e.value)
	}
	out := object{}
	for _, e := range m.entries() {
		out = append(out, member{e.key, e.value})
	}
	return out
}

// Grades says whether the scorer grades a stage role.
func (s *Scorer) Grades(role string) bool { return contains(s.Roles, role) }

// Grade is a judge's answer read against the scorer's own label map.
type Grade struct {
	Label     string
	Score     Number
	Pass      bool
	Rationale string
}

// ReadAnswer takes the last `SCORE: <label> | <rationale>` line of a judge's
// message. False when there is none with a known label. A scheduled answer must
// hold exactly one, as its last line, with a rationale.
func (s *Scorer) ReadAnswer(message string, scheduled bool) (Grade, bool) {
	lines := splitLines(universalNewlines(strings.TrimRightFunc(message, isSpace)))
	var found []string
	for _, line := range lines {
		if strings.HasPrefix(line, "SCORE:") {
			found = append(found, line)
		}
	}
	if len(found) == 0 || (scheduled && (len(found) != 1 || found[0] != lines[len(lines)-1])) {
		return Grade{}, false
	}
	name, why, split := strings.Cut(strings.TrimPrefix(found[len(found)-1], "SCORE:"), "|")
	name = trimSpace(name)
	raw, known := s.labels.get(name)
	if !split || !known || strings.ContainsFunc(name, func(r rune) bool { return r < 32 || r == 127 }) {
		return Grade{}, false
	}
	why = oneLine(why)
	if scheduled && why == "" {
		return Grade{}, false
	}
	score, _ := toNumber(raw)
	return Grade{Label: name, Score: score, Pass: score.Float64() >= s.PassScore, Rationale: firstRunes(why, 200)}, true
}

// oneLine joins the printable words of a text with single spaces.
func oneLine(s string) string {
	var words []string
	for _, word := range strings.FieldsFunc(s, isSpace) {
		if word = printable(word); word != "" {
			words = append(words, word)
		}
	}
	return strings.Join(words, " ")
}

const diffLimit = 200000

// BoundDiff cuts a patch to 200000 bytes on a character edge and says so.
func BoundDiff(diff []byte) string {
	if len(diff) <= diffLimit {
		return string(diff)
	}
	return strings.ToValidUTF8(string(diff[:diffLimit]), "") + "\n[diff truncated at 200000 bytes]\n"
}

// JudgeTask is what a judge is given. Handoff is the stage's own, JSON or "".
type JudgeTask struct {
	Spec    string
	Handoff string
	Diff    string
	// Scheduled names the stage, issue and merged PR of a quality batch, which
	// has no handoff.
	Scheduled bool
	Role      string
	Issue     string
	PR        string
}

// Prompt is the judge's task: every graded text is data between marker lines of
// a token that occurs in none of them. token is random hex; "" draws one.
func (s *Scorer) Prompt(task JudgeTask, token string) (string, error) {
	if token == "" {
		raw := make([]byte, 8)
		if _, err := rand.Read(raw); err != nil {
			return "", err
		}
		token = hex.EncodeToString(raw)
	}
	// Shell capture drops the closing newlines of each text.
	trim := func(text string) string { return strings.TrimRight(text, "\n") }
	sections := [][2]string{{"Rubric", s.Rubric}, {"Spec", trim(task.Spec)}, {"Handoff", trim(task.Handoff)}, {"PR diff", trim(task.Diff)}}
	graded := ""
	for _, section := range sections {
		graded += section[1]
	}
	for strings.Contains(graded, token) {
		token += "x"
	}
	var b strings.Builder
	b.WriteString("You are scoring a completed Talos stage. Grade it against the rubric, using only the data below.\n\n")
	if task.Scheduled {
		fmt.Fprintf(&b, "Stage: %s, issue #%s, merged PR #%s. No PR-bound handoff is available.\n\n", task.Role, task.Issue, task.PR)
	}
	fmt.Fprintf(&b, "Allowed labels and their scores: %s\n\n", s.Labels())
	for _, section := range sections {
		fmt.Fprintf(&b, "## %s\nBEGIN_DATA_%s\n%s\nEND_DATA_%s\n\n", section[0], token, section[1], token)
	}
	b.WriteString("End your answer with exactly one line, no other text on it:\nSCORE: <label> | <one-line rationale>\n")
	return b.String(), nil
}

// ScoreRecord is what a `scorer` event binds a grade to.
type ScoreRecord struct {
	Issue int64
	PR    int64
	Repo  string
	SHA   string
	Model string
	// Runner ran the judge; StageProfile is the graded stage's profile.
	Runner       string
	StageProfile string
	// Stage and Batch are set for a scheduled judge only, with its stderr in
	// JudgeLog: one usage marker per attempt. A missing figure stays out of the
	// event rather than reading as zero.
	Stage    string
	Batch    string
	JudgeLog []byte
}

// ScorerEvent is the one advisory event of a grade. The caller appends it: a
// score never blocks a merge.
func (s *Scorer) ScorerEvent(g Grade, r ScoreRecord, now time.Time) Event {
	profile := r.StageProfile
	if profile == "" {
		profile = "none"
		if r.Batch != "" {
			profile = "unknown"
		}
	}
	event := Event{
		"event": "scorer", "role": "orchestrator", "issue": r.Issue, "pr": r.PR, "repo": r.Repo, "sha": orNull(r.SHA),
		"verdict": g.Label, "summary": g.Rationale, "details": "", "attempt": nil, "model": orNull(r.Model),
		"runner": orNull(r.Runner), "duration_s": nil, "tokens": nil, "tool_uses": nil, "scorer": s.Slug,
		"score": FloatNumber(g.Score.Float64()), "pass": g.Pass, "stage_profile": profile,
		"ts": now.UTC().Format("2006-01-02T15:04:05Z"),
	}
	if r.Batch == "" {
		return event
	}
	event["stage"], event["quality_batch"] = r.Stage, r.Batch
	var attempts [][]string
	runner := ""
	for _, line := range strings.Split(string(r.JudgeLog), "\n") {
		if m := usageMarker.FindStringSubmatch(strings.TrimRight(line, "\r")); m != nil {
			runner = m[1]
			attempts = append(attempts, m[2:])
		}
	}
	if len(attempts) == 0 {
		return event
	}
	if runner != r.Runner {
		event["runner"], event["model"] = runner, nil
	}
	for i, name := range []string{"judge_tokens", "judge_input_tokens", "judge_output_tokens", "judge_cache_write_tokens", "judge_cache_read_tokens"} {
		total, whole := int64(0), true
		for _, counts := range attempts {
			n, err := strconv.ParseInt(counts[i], 10, 64)
			whole = whole && err == nil
			total += n
		}
		if whole {
			event[name] = total
		}
	}
	return event
}

// ScorerFiles are the two files of one scorers/<slug>/ directory; nil is
// unreadable. Linked refuses a scheduled judge a redirected directory or file.
type ScorerFiles struct {
	Config []byte
	Rubric []byte
	Linked bool
}

// JudgeAnswer is what one judge run ended with.
type JudgeAnswer struct {
	Failed  bool
	Message string
}

// ScoreInput is everything `score` reads from Git, the provider and the judge.
type ScoreInput struct {
	// Live supplies a trusted local judge instead of pre-recorded answers.
	Live *JudgeBackend
	// Scorers are the directories under scorers/, by name.
	Scorers map[string]ScorerFiles
	// Handoff is the issue's valid stage handoff, JSON or "".
	Handoff string
	// PR is the issue's first pull request, "" for none. Merged says that one
	// of them is merged; for a scheduled judge, that the named one is.
	PR     string
	Merged bool
	// Spec is the PM spec comment of a trusted author, and Diff the pull
	// request's patch. Set Diff for a scheduled judge only after `git apply
	// --numstat` accepted it.
	Spec string
	Diff []byte
	// Draw answers 0..99 for the sampling of a scorer between 1 and 99 percent.
	Draw func() int
	// Profiles names the judge profiles that resolve.
	Profiles []string
	// Answers are the judges' replies, by scorer.
	Answers map[string]JudgeAnswer
}

const scoreUsage = `Usage: pipeline-score.sh <issue> [--role R] [--scorer S]
       pipeline-score.sh <issue> --pr N --role R --scorer S --batch-id 32hex
`

// score is `talos.sh score`. It selects the scorers and reads the answers the
// caller already has; it runs no judge and appends no event.
func (c *cli) score(args []string) int {
	if len(args) == 0 || !isDigits(args[0]) {
		return c.stop("usage", 2)
	}
	issue, opts := args[0], map[string]string{}
	bad := (len(args)-1)%2 != 0
	for i := 1; i+1 < len(args) && !bad; i += 2 {
		name, value := args[i], args[i+1]
		bad = !contains([]string{"--role", "--scorer", "--pr", "--batch-id"}, name) || value == "" || opts[name] != ""
		opts[name] = value
	}
	role, only, pr, batch := opts["--role"], opts["--scorer"], opts["--pr"], opts["--batch-id"]
	scheduled := pr != "" || batch != ""
	if scheduled && (!numberedStart.MatchString(issue) || !numberedStart.MatchString(pr) || !scorerRole.MatchString(role) ||
		!batchPattern.MatchString(batch) || only == "") {
		bad = true
	}
	if bad {
		c.errorf("%s", scoreUsage)
		return 2
	}
	if c.Judge != nil {
		return c.Judge(args, c.out, c.err)
	}
	in := c.Score
	if in == nil {
		c.errorf("score: the scorers, pull request and judge answers were not supplied\n")
		return 1
	}
	if !scheduled && role == "" && in.Handoff != "" {
		if v, err := loads([]byte(in.Handoff)); err == nil {
			if o, ok := v.(object); ok {
				if stage, _ := o.get("stage"); truthy(stage) {
					role = text(stage)
				}
			}
		}
	}
	skip := func(reason string) { c.printf("score: skipped reason=%s\n", reason) }
	invalid := func(detail string) {
		if in.Live != nil {
			in.Live.failed = true
		}
		if scheduled {
			skip("scorer-invalid")
			return
		}
		detail = strings.Map(func(r rune) rune {
			if r < 32 || r == 127 {
				return '?'
			}
			return r
		}, detail)
		c.printf("score: skipped reason=scorer-invalid (%s)\n", detail)
	}
	slugs := []string{only}
	if only == "" {
		slugs = nil
		for _, name := range sortedKeys(in.Scorers) {
			if scorerSlug.MatchString(name) {
				slugs = append(slugs, name)
			}
		}
	} else if !scorerSlug.MatchString(only) {
		invalid("bad slug")
		return 0
	}
	if len(slugs) == 0 {
		return 0
	}
	if role == "" && only == "" {
		skip("no-role")
		return 0
	}
	graded := 0
	for _, slug := range slugs {
		files := in.Scorers[slug]
		if scheduled && files.Linked {
			invalid("linked scorer directory")
			continue
		}
		scorer, err := ParseScorer(slug, files.Config, files.Rubric, scheduled)
		if err != nil {
			invalid(err.Error())
			continue
		}
		// Naming a scorer cannot override its role list.
		if role != "" && !scorer.Grades(role) {
			if only != "" {
				skip("role-mismatch")
			}
			continue
		}
		if scorer.Sample == 0 {
			skip("sample")
			continue
		}
		if scorer.Sample < 100 {
			if in.Draw == nil {
				c.errorf("score: %s is sampled and no draw was supplied\n", slug)
				return 1
			}
			if in.Draw() >= scorer.Sample {
				skip("sample")
				continue
			}
		}
		if in.Live != nil {
			in.Live.grade(c, scorer, issue, role, pr, batch, in.Handoff, skip, invalid)
			continue
		}
		if reason := in.missing(scorer, scheduled); reason != "" {
			skip(reason)
			continue
		}
		if !contains(in.Profiles, scorer.JudgeProfile) {
			invalid("judge profile '" + scorer.JudgeProfile + "'")
			continue
		}
		answer, ok := in.Answers[slug]
		if !ok {
			c.errorf("score: %s needs a judge's answer; no model is run here\n", slug)
			return 1
		}
		if answer.Failed {
			skip("judge-failed")
			continue
		}
		grade, ok := scorer.ReadAnswer(answer.Message, scheduled)
		if !ok {
			skip("judge-answer-malformed")
			continue
		}
		graded++
		c.printf("score: %s label=%s score=%s pass=%t\n", slug, grade.Label, grade.Score, grade.Pass)
	}
	if graded > 0 {
		c.errorf("score: %d scorer event(s) not appended: this report writes nothing\n", graded)
	}
	return 0
}

// missing names what keeps a judge from grading, "" when nothing does.
func (in *ScoreInput) missing(s *Scorer, scheduled bool) string {
	if !scheduled {
		switch {
		case in.PR == "":
			return "no-pr"
		case s.MergedOnly && !in.Merged:
			return "not-merged"
		}
		return ""
	}
	switch {
	case !in.Merged:
		return "not-merged"
	case !stageContract(in.Spec):
		return "no-spec"
	case !gradable(in.Diff):
		return "no-diff"
	}
	return ""
}

// gradable says whether the part of a patch that a scheduled judge is shown is
// a Git patch in valid UTF-8. A character cut by the bound is no fault.
func gradable(diff []byte) bool {
	head := diff[:min(len(diff), diffLimit+1)]
	if !bytes.HasPrefix(head, []byte("diff --git ")) || bytes.IndexByte(head, 0) >= 0 {
		return false
	}
	if len(head) > diffLimit {
		head = head[:diffLimit]
		for i := len(head) - 1; i >= len(head)-utf8.UTFMax; i-- {
			if utf8.RuneStart(head[i]) {
				if !utf8.FullRune(head[i:]) {
					head = head[:i]
				}
				break
			}
		}
	}
	return utf8.Valid(head)
}

// stageContract says whether a comment is a PM spec with something in it. An
// issue body, or a bare marker, is none.
func stageContract(body string) bool {
	const mark = "**PM spec:**"
	_, spec, found := strings.Cut(body, mark)
	if !found || trimSpace(spec) == "" || strings.Contains(body, "\x00") {
		return false
	}
	seen := 0
	for _, line := range splitLines(body) {
		if line = trimSpace(line); line == "" {
			continue
		}
		if strings.HasPrefix(line, mark) {
			return true
		}
		if seen++; seen == 2 {
			break
		}
	}
	return false
}

// ── bench: one suite under several configurations ────────────────────────────

// BenchConfiguration is one column of settings; Profile "" is the default.
type BenchConfiguration struct {
	Name    string
	Profile string
}

// BenchTask is one task at a pinned commit. Verify is nil when the stage's exit
// alone decides.
type BenchTask struct {
	ID     string
	Prompt string
	Base   string
	Verify *string
}

// Suite is a valid bench suite.
type Suite struct {
	Stage          string
	Configurations []BenchConfiguration
	Tasks          []BenchTask
}

var (
	benchName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	benchBase = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	benchUse  = regexp.MustCompile(`^[0-9]{1,19}$`)
)

// showValue is a JSON value for one stderr line: no control character, bounded.
func showValue(v any) string {
	s, ok := v.(string)
	if !ok {
		s = dumps(v, false)
	}
	s = strings.Map(func(r rune) rune {
		if r < 32 || r >= 127 {
			return '?'
		}
		return r
	}, s)
	if len(s) > 120 {
		s = s[:117] + "..."
	}
	return s
}

// repeatedKey says whether any object of a parsed value names a key twice.
func repeatedKey(v any) bool {
	switch x := v.(type) {
	case object:
		seen := map[string]bool{}
		for _, m := range x {
			if seen[m.key] || repeatedKey(m.value) {
				return true
			}
			seen[m.key] = true
		}
	case []any:
		for _, item := range x {
			if repeatedKey(item) {
				return true
			}
		}
	}
	return false
}

// suiteObject checks an object's keys: all known, the required ones there.
func suiteObject(v any, where string, allowed, required []string) (object, error) {
	o, ok := v.(object)
	if !ok {
		return nil, errors.New(where + " must be an object")
	}
	for _, m := range o {
		if !contains(allowed, m.key) {
			return nil, errors.New(where + ": unknown key " + showValue(m.key))
		}
	}
	for _, key := range required {
		if _, ok := o.get(key); !ok {
			return nil, errors.New(where + ": missing required key " + key)
		}
	}
	return o, nil
}

// ParseSuite checks a whole suite before anything would run. path is the suite
// file, against whose directory a relative prompt resolves; readable answers
// for a resolved prompt path. The error is the reason Talos prints.
func ParseSuite(data []byte, path string, readable func(path string) bool) (*Suite, error) {
	v, err := loads(data)
	if err != nil {
		return nil, errors.New("invalid JSON in " + showValue(path))
	}
	if repeatedKey(v) {
		return nil, errors.New("duplicate JSON key in suite")
	}
	root, ok := v.(object)
	if !ok {
		return nil, errors.New("suite must be a JSON object")
	}
	keys := []string{"stage", "configurations", "tasks"}
	for _, m := range root {
		if !contains(keys, m.key) {
			return nil, errors.New("unknown key " + showValue(m.key))
		}
	}
	for _, key := range keys {
		if _, ok := root.get(key); !ok {
			return nil, errors.New("missing required key " + key)
		}
	}
	suite := &Suite{}
	stage, _ := root.get("stage")
	if stage != "developer" && stage != "reviewer" {
		return nil, errors.New("unknown stage " + showValue(stage) + " (developer or reviewer)")
	}
	suite.Stage = stage.(string)
	raw, _ := root.get("configurations")
	if err := suite.configurations(raw); err != nil {
		return nil, err
	}
	raw, _ = root.get("tasks")
	if err := suite.tasks(raw, filepath.Dir(path), readable); err != nil {
		return nil, err
	}
	return suite, nil
}

func (s *Suite) configurations(raw any) error {
	list, _ := raw.([]any)
	if len(list) == 0 {
		return errors.New("configurations must be a non-empty list")
	}
	names := map[string]bool{}
	for i, item := range list {
		where := fmt.Sprintf("configurations[%d]", i)
		o, err := suiteObject(item, where, []string{"name", "profile"}, []string{"name"})
		if err != nil {
			return err
		}
		value, _ := o.get("name")
		if !matches(benchName, value) {
			return errors.New(where + ": name must match [A-Za-z0-9._-]+, got " + showValue(value))
		}
		name := value.(string)
		if names[name] {
			return errors.New("duplicate configuration name " + showValue(name))
		}
		names[name] = true
		value, _ = o.get("profile")
		profile, ok := value.(string)
		if value != nil && (!ok || profile == "" || strings.Contains(profile, "\x00")) {
			return errors.New(where + ": profile must be a non-empty string")
		}
		s.Configurations = append(s.Configurations, BenchConfiguration{name, profile})
	}
	return nil
}

func (s *Suite) tasks(raw any, dir string, readable func(string) bool) error {
	list, _ := raw.([]any)
	if len(list) == 0 {
		return errors.New("tasks must be a non-empty list")
	}
	ids := map[string]bool{}
	for i, item := range list {
		where := fmt.Sprintf("tasks[%d]", i)
		o, err := suiteObject(item, where, []string{"id", "prompt", "base", "verify"}, []string{"id", "prompt", "base"})
		if err != nil {
			return err
		}
		value, _ := o.get("id")
		id, _ := value.(string)
		if id == "" {
			return errors.New(where + ": id must be a non-empty string")
		}
		if ids[id] {
			return errors.New("duplicate task id " + showValue(id))
		}
		ids[id] = true
		task := BenchTask{ID: id}
		value, _ = o.get("prompt")
		prompt, _ := value.(string)
		if prompt == "" {
			return errors.New("task " + showValue(id) + ": prompt must be a non-empty path")
		}
		task.Prompt = prompt
		if !filepath.IsAbs(prompt) {
			task.Prompt = filepath.Join(dir, prompt)
		}
		if readable == nil || !readable(task.Prompt) {
			return errors.New("task " + showValue(id) + ": cannot read prompt " + showValue(prompt))
		}
		value, _ = o.get("base")
		if !matches(benchBase, value) {
			return errors.New("task " + showValue(id) + ": base must be a full 40-hex commit sha")
		}
		task.Base = value.(string)
		if value, _ = o.get("verify"); value != nil {
			verify, _ := value.(string)
			if verify == "" || strings.Contains(verify, "\x00") {
				return errors.New("task " + showValue(id) + ": verify must be a non-empty string")
			}
			task.Verify = &verify
		}
		s.Tasks = append(s.Tasks, task)
	}
	return nil
}

// BenchRun is what one configuration and task ended with, as its runner saw it.
type BenchRun struct {
	// NoWorktree says that the pinned commit could not be checked out.
	NoWorktree bool
	// NotStarted says that the stage could not be launched, StageExit how it
	// left otherwise.
	NotStarted bool
	StageExit  int
	// VerifyExit is how the task's verify command left, nil when it could not
	// be launched.
	VerifyExit *int
	// Stderr is the stage's own, which holds one usage marker per attempt.
	Stderr []byte
	// Elapsed covers the stage and verify; nil when no stage ran.
	Elapsed *time.Duration
	// TestCPU and TestElapsed measure verify alone.
	TestCPU     *time.Duration
	TestElapsed *time.Duration
}

// Outcome is tests=pass, tests=fail, stage=ok, stage=fail or error=base-sha.
func (r BenchRun) Outcome(task BenchTask) string {
	switch {
	case r.NoWorktree:
		return "error=base-sha"
	case r.NotStarted || r.StageExit != 0:
		return "stage=fail"
	case task.Verify == nil:
		return "stage=ok"
	case r.VerifyExit != nil && *r.VerifyExit == 0:
		return "tests=pass"
	}
	return "tests=fail"
}

// usage sums the runner's markers, one per attempt even when it reports null. A
// gap makes that one sum unknown and leaves the others. Lookalikes elsewhere on
// a line are not markers.
func (r BenchRun) usage() map[string]*Number {
	keys := [][2]string{{"tokens", "tokens"}, {"input", "input_tokens"}, {"output", "output_tokens"},
		{"cache_write", "cache_write_tokens"}, {"cache_read", "cache_read_tokens"}}
	totals, attempts := map[string]*Number{}, int64(0)
	limit := Number{i: new(big.Int).Lsh(big.NewInt(1), 63)}
	for _, line := range splitLines(strings.ToValidUTF8(string(r.Stderr), "\uFFFD")) {
		if !strings.HasPrefix(line, "talos:usage ") {
			continue
		}
		attempts++
		fields := map[string]string{}
		for _, item := range strings.FieldsFunc(line, isSpace)[1:] {
			key, value, _ := strings.Cut(item, "=")
			if _, twice := fields[key]; twice {
				value = ""
			}
			fields[key] = value
		}
		for _, key := range keys {
			value, name := fields[key[0]], key[1]
			if (attempts > 1 && totals[name] == nil) || !benchUse.MatchString(value) {
				totals[name] = nil
				continue
			}
			n, _ := new(big.Int).SetString(value, 10)
			total := orZero(totals[name]).plus(Number{i: n})
			totals[name] = nil
			if total.cmp(limit) < 0 {
				totals[name] = &total
			}
		}
	}
	if attempts > 0 {
		retries := IntNumber(attempts - 1)
		totals["retries"] = &retries
	}
	return totals
}

// BenchRow is one line of the comparison table. Cost is the tokens of every
// attempt, nil when one of them reported none.
type BenchRow struct {
	Configuration string
	Task          string
	Outcome       string
	Cost          *Number
	Seconds       int64
}

// BenchResult reads one run.
func BenchResult(configuration string, task BenchTask, run BenchRun) BenchRow {
	row := BenchRow{Configuration: configuration, Task: task.ID, Outcome: run.Outcome(task), Cost: run.usage()["tokens"]}
	if run.Elapsed != nil {
		row.Seconds = int64(*run.Elapsed / time.Second)
	}
	return row
}

// BenchTable is the tab-separated table, header first.
func BenchTable(rows []BenchRow) string {
	var b strings.Builder
	b.WriteString("configuration\ttask\toutcome\tcost\ttime_s\n")
	for _, row := range rows {
		cost := "n/a"
		if row.Cost != nil {
			cost = row.Cost.String()
		}
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%d\n", row.Configuration, row.Task, row.Outcome, cost, row.Seconds)
	}
	return b.String()
}

// BenchIdentity is what every measurement of one exported run shares.
type BenchIdentity struct {
	Repo  string
	RunID string
	// System, Release and Machine are uname's; EnvID is TALOS_VERIFY_ENV_ID.
	System  string
	Release string
	Machine string
	EnvID   string
}

func digest(parts ...any) string {
	sum := sha256.Sum256([]byte(dumps(parts, false)))
	return hex.EncodeToString(sum[:])
}

// BenchMeasurement is the workload_complete event of one run, which
// Effectiveness compares with a baseline export. prompt holds the exact bytes
// that were sent. Only a stage that succeeded and then passed verify is a PASS.
func BenchMeasurement(id BenchIdentity, stage string, task BenchTask, prompt []byte, run BenchRun) Event {
	seconds := func(d *time.Duration) any {
		if d == nil {
			return nil
		}
		return FloatNumber(d.Seconds())
	}
	verdict := "FAIL"
	if run.Outcome(task) == "tests=pass" {
		verdict = "PASS"
	}
	var verify any
	if task.Verify != nil {
		verify = *task.Verify
	}
	sent := sha256.Sum256(prompt)
	event := Event{
		"event": "workload_complete", "repo": id.Repo, "run_id": id.RunID, "verdict": verdict,
		"environment_digest": digest(id.System, id.Release, id.Machine, id.EnvID),
		"workload_digest":    digest(strings.ToLower(task.Base), stage, hex.EncodeToString(sent[:]), task.ID),
		"policy_digest":      digest(verify),
		"duration_s":         seconds(run.Elapsed), "test_cpu_s": seconds(run.TestCPU), "test_elapsed_s": seconds(run.TestElapsed),
	}
	usage := run.usage()
	for _, name := range append(append([]string{}, tokenFields...), "retries") {
		event[name] = nil
		if usage[name] != nil {
			event[name] = *usage[name]
		}
	}
	return event
}

// bench is `talos.sh bench`. It checks the suite and prints the table of runs
// the caller already has; it creates no worktree and runs no stage.
func (c *cli) bench(args []string) int {
	const usage = " (usage: talos.sh bench --suite <file> [--measurements <new.jsonl>])"
	fail := func(code int, reason string) int {
		c.errorf("bench: %s\n", reason)
		return code
	}
	opts := map[string]string{}
	for i := 0; i < len(args); i++ {
		name, value, inline := strings.Cut(args[i], "=")
		if (name != "--suite" && name != "--measurements") || opts[name] != "" {
			return fail(2, "unknown or repeated argument "+showValue(name)+usage)
		}
		if !inline && i+1 < len(args) {
			i++
			value = args[i]
		}
		if value == "" || strings.HasPrefix(value, "--") {
			return fail(2, name+" needs a value"+usage)
		}
		opts[name] = value
	}
	path := opts["--suite"]
	if path == "" {
		return fail(2, "--suite is required"+usage)
	}
	read := func(path string) ([]byte, error) {
		if c.ReadFile == nil {
			return nil, errNotSupplied
		}
		return c.ReadFile(path)
	}
	data, err := read(path)
	if err != nil {
		return fail(2, "cannot read suite "+showValue(path))
	}
	suite, err := ParseSuite(data, path, func(path string) bool { _, err := read(path); return err == nil })
	if err != nil {
		return fail(2, err.Error())
	}
	if c.RunBench != nil {
		return c.RunBench(suite, opts["--measurements"], c.out, c.err)
	}
	if opts["--measurements"] != "" {
		return fail(1, "--measurements writes a new file and is not supported here")
	}
	if c.Bench == nil {
		return fail(1, "no recorded runs were supplied and no stage is run here")
	}
	var rows []BenchRow
	for _, configuration := range suite.Configurations {
		for _, task := range suite.Tasks {
			run, ok := c.Bench(configuration.Name, task.ID)
			if !ok {
				return fail(1, "no recorded run of "+configuration.Name+" on "+showValue(task.ID))
			}
			rows = append(rows, BenchResult(configuration.Name, task, run))
		}
	}
	c.printf("%s", BenchTable(rows))
	return 0
}

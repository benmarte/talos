package events

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// DoneFold recognises a run that the log holds twice. The driver records a stage
// as the runner's stage_complete, which carries the usage, and then as the
// role's own event, which carries the verdict and no usage. The zero value is
// ready to use.
type DoneFold struct {
	open map[string]any // (issue, role) -> the pr of its open stage_complete
}

// Folds takes the stage runs in file order and is true for that second,
// usage-less record: the same run, not another one. A stage_complete stays open
// until the next event of its issue and role. Its pr may be null, as on a
// developer's first run, whose verdict names the PR it opened.
func (f *DoneFold) Folds(e Event) bool {
	key := runKey(e)
	if e["event"] == "stage_complete" {
		if f.open == nil {
			f.open = make(map[string]any)
		}
		f.open[key] = e["pr"]
		return false
	}
	pr, ok := f.open[key]
	if !ok {
		return false
	}
	delete(f.open, key)
	if identity(e["event"]) != identity(e["role"]) || (pr != nil && identity(pr) != identity(e["pr"])) {
		return false
	}
	for _, field := range []string{"tokens", "tool_uses", "duration_s"} {
		if _, recorded := e.Amount(field); recorded {
			return false
		}
	}
	return true
}

func runKey(e Event) string {
	return identity(e["issue"]) + "\x00" + identity(e["role"])
}

// StageRun is one run of a stage. Usage is the row that carries its figures and
// Verdict the role's own row, which says how the stage decided. They are the
// same row for a stage recorded once. Verdict is nil until the role's row is
// logged; the verdict of a stage_complete is only the runner's exit.
type StageRun struct {
	Usage   Event
	Verdict Event
}

// StageRuns folds the log into its stage runs, in the order they were first
// recorded. Markers and orchestrator rows are not stage runs.
func StageRuns(events []Event) []StageRun {
	var runs []StageRun
	var fold DoneFold
	latest := make(map[string]int)
	for _, e := range events {
		if notStageRuns[e.Kind()] || e.Role() == "orchestrator" {
			continue
		}
		key := runKey(e)
		if fold.Folds(e) {
			runs[latest[key]].Verdict = e
			continue
		}
		latest[key] = len(runs)
		run := StageRun{Usage: e}
		if e.Kind() != "" && e.Kind() == e.Role() {
			run.Verdict = e
		}
		runs = append(runs, run)
	}
	return runs
}

// CostFigures are the sums of a group of stage runs. Tokens is fresh input +
// output + cache writes; cache reads are only ever in CacheReadTokens. A nil
// split figure means that no run of the group recorded it, never zero, and
// Unrecorded counts the runs whose tokens were not recorded.
type CostFigures struct {
	Events           int      `json:"events"`
	Tokens           float64  `json:"tokens"`
	ToolUses         float64  `json:"tool_uses"`
	DurationS        float64  `json:"duration_s"`
	Unrecorded       int      `json:"unrecorded"`
	Restamp          int      `json:"restamp"`
	InputTokens      *float64 `json:"input_tokens"`
	OutputTokens     *float64 `json:"output_tokens"`
	CacheWriteTokens *float64 `json:"cache_write_tokens"`
	CacheReadTokens  *float64 `json:"cache_read_tokens"`
	CacheUnrecorded  int      `json:"cache_unrecorded"`

	// Pools is set when a run in scope names the pool that paid for it.
	*Pools

	// CIRuns is set when an event in scope carries ci_runs.
	CIRuns *float64 `json:"ci_runs,omitempty"`
}

// Pools splits a group's figures by what paid: the API credits or the plan.
type Pools struct {
	APITokens           float64 `json:"api_tokens"`
	APICacheReadTokens  float64 `json:"api_cache_read_tokens"`
	PlanTokens          float64 `json:"plan_tokens"`
	PlanCacheReadTokens float64 `json:"plan_cache_read_tokens"`
	PoolUnrecorded      int     `json:"pool_unrecorded"`
}

// CostRow is the cost of one role on one issue. Issue and Role are as logged.
type CostRow struct {
	Issue any `json:"issue"`
	Role  any `json:"role"`
	CostFigures
}

// CostReport is `pipeline-events.sh cost --json`.
type CostReport struct {
	Rows  []CostRow   `json:"rows"`
	Total CostFigures `json:"total"`
}

// Cost sums the finished stages per issue and role. issue and pr keep one issue
// or PR, "" every one. A run recorded as stage_complete and verdict counts once.
func Cost(events []Event, issue, pr string) CostReport {
	scope := Filter{Issue: issue, PR: pr}
	groups := make(map[string]*CostRow)
	var order []*CostRow
	var fold DoneFold
	pooled, counted := false, false
	for _, e := range events {
		if notStageRuns[e.Kind()] || !scope.Match(e) {
			continue
		}
		key := runKey(e)
		restamp := 0
		if verdict, _ := e.Text("verdict"); verdict == "RESTAMP_PASS" || verdict == "RESTAMP_FAIL" {
			restamp = 1
		}
		if fold.Folds(e) {
			groups[key].Restamp += restamp
			continue
		}
		g := groups[key]
		if g == nil {
			g = &CostRow{Issue: e["issue"], Role: e["role"]}
			g.Pools, g.CIRuns = &Pools{}, new(float64)
			groups[key] = g
			order = append(order, g)
		}
		g.Events++
		g.Restamp += restamp
		tokens, known := e.Amount("tokens")
		if !known {
			g.Unrecorded++
		}
		uses, _ := e.Amount("tool_uses")
		seconds, _ := e.Amount("duration_s")
		g.Tokens = add(g.Tokens, tokens)
		g.ToolUses = add(g.ToolUses, uses)
		g.DurationS = add(g.DurationS, seconds)
		addField(&g.InputTokens, e, "input_tokens")
		addField(&g.OutputTokens, e, "output_tokens")
		addField(&g.CacheWriteTokens, e, "cache_write_tokens")
		if !addField(&g.CacheReadTokens, e, "cache_read_tokens") {
			g.CacheUnrecorded++
		}
		cacheRead, _ := e.Amount("cache_read_tokens")
		switch pool, _ := e.Text("pool"); pool {
		case "api":
			pooled = true
			g.APITokens = add(g.APITokens, tokens)
			g.APICacheReadTokens = add(g.APICacheReadTokens, cacheRead)
		case "plan":
			pooled = true
			g.PlanTokens = add(g.PlanTokens, tokens)
			g.PlanCacheReadTokens = add(g.PlanCacheReadTokens, cacheRead)
		default:
			g.PoolUnrecorded++
		}
		if n, ok := e.Int("ci_runs"); ok && n >= 0 {
			counted = true
			*g.CIRuns = add(*g.CIRuns, float64(n))
		}
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if x, y := pythonText(a.Issue), pythonText(b.Issue); x != y {
			return x < y
		}
		return pythonText(a.Role) < pythonText(b.Role)
	})
	report := CostReport{Rows: make([]CostRow, 0, len(order))}
	total := &report.Total
	total.Pools, total.CIRuns = &Pools{}, new(float64)
	for _, g := range order {
		addGroup(total, g)
	}
	if !pooled {
		total.Pools = nil
	}
	if !counted {
		total.CIRuns = nil
	}
	for _, g := range order {
		if !pooled {
			g.Pools = nil
		}
		if !counted {
			g.CIRuns = nil
		}
		report.Rows = append(report.Rows, *g)
	}
	return report
}

func addGroup(total *CostFigures, g *CostRow) {
	total.Events += g.Events
	total.Tokens = add(total.Tokens, g.Tokens)
	total.ToolUses = add(total.ToolUses, g.ToolUses)
	total.DurationS = add(total.DurationS, g.DurationS)
	total.Restamp += g.Restamp
	addSome(&total.InputTokens, g.InputTokens)
	addSome(&total.OutputTokens, g.OutputTokens)
	addSome(&total.CacheWriteTokens, g.CacheWriteTokens)
	addSome(&total.CacheReadTokens, g.CacheReadTokens)
	total.APITokens = add(total.APITokens, g.APITokens)
	total.APICacheReadTokens = add(total.APICacheReadTokens, g.APICacheReadTokens)
	total.PlanTokens = add(total.PlanTokens, g.PlanTokens)
	total.PlanCacheReadTokens = add(total.PlanCacheReadTokens, g.PlanCacheReadTokens)
	*total.CIRuns = add(*total.CIRuns, *g.CIRuns)
	if g.Role == "orchestrator" {
		return // not a stage run, so it has no usage to miss
	}
	total.Unrecorded += g.Unrecorded
	total.CacheUnrecorded += g.CacheUnrecorded
	total.PoolUnrecorded += g.PoolUnrecorded
}

// addSome adds n to sum, where nil means that nothing was recorded.
func addSome(sum **float64, n *float64) {
	if n == nil {
		return
	}
	total := *n
	if *sum != nil {
		total = add(**sum, *n)
	}
	*sum = &total
}

func addField(sum **float64, e Event, field string) bool {
	n, ok := e.Amount(field)
	if ok {
		addSome(sum, &n)
	}
	return ok
}

// findingCauses is the fixed list of causes a blocking finding may carry.
var findingCauses = []string{
	"spec-gap", "missed-case", "two-sources-of-truth", "test-gap", "environment", "false-alarm",
}

func isFindingCause(cause string) bool {
	return contains(findingCauses, cause)
}

// FindingViews returns the finding_outcome rows as readers count them. A row
// with no task is an outcome by itself. A row with a task is one state of it:
// the latest per reviewing stage counts, and the marker rows "reviewed" and
// "unreadable" are no findings.
func FindingViews(events []Event) []Event {
	var views, latest []Event
	at := make(map[string]int)
	for _, e := range events {
		if e["event"] != "finding_outcome" {
			continue
		}
		if _, ok := e["task"]; !ok {
			views = append(views, e)
			continue
		}
		if e["outcome"] == "reviewed" || e["outcome"] == "unreadable" {
			continue
		}
		var parts []string
		for _, field := range []string{"repo", "issue", "pr", "stage", "task"} {
			text, ok := e.Key(field)
			parts = append(parts, fmt.Sprintf("%t:%q", ok, text))
		}
		key := strings.Join(parts, "\x00")
		if i, ok := at[key]; ok {
			latest[i] = e
			continue
		}
		at[key] = len(latest)
		latest = append(latest, e)
	}
	return append(views, latest...)
}

// FindingState is how a finding stands: the reviewer's verified fixed or
// rejected, until then the developer's wrong, intentional or not-worth-it, else
// the recorded outcome, "none" when there is none.
func FindingState(e Event) string {
	outcome, _ := e.Text("outcome")
	if outcome != "fixed" && outcome != "rejected" {
		switch reply, _ := e.Text("reply"); reply {
		case "wrong", "intentional", "not-worth-it":
			return reply
		}
	}
	return label(e["outcome"])
}

// label is a field as it is counted: absent is "none".
func label(v any) string {
	if v == nil {
		return "none"
	}
	return pythonText(v)
}

// DeveloperRuns counts the developer events that name each PR.
func DeveloperRuns(events []Event) map[string]int {
	runs := make(map[string]int)
	for _, e := range events {
		if pr, ok := e.Key("pr"); ok && e["event"] == "developer" {
			runs[pr]++
		}
	}
	return runs
}

func fixRounds(runs map[string]int, pr string) int {
	return max(runs[pr]-1, 0)
}

// mergedRun is one merged (issue, PR) pair, by its first accepted row.
type mergedRun struct {
	event    Event
	issue    string
	hasIssue bool
	pr       string
}

func mergedRuns(events []Event, keep func(Event) bool) []mergedRun {
	var runs []mergedRun
	seen := make(map[mergedKey]bool)
	for _, e := range events {
		pr, ok := e.Key("pr")
		if e["event"] != "merged" || e["role"] != "orchestrator" || !ok || !keep(e) {
			continue
		}
		issue, hasIssue := e.Key("issue")
		key := mergedKey{issue, hasIssue, pr}
		if !seen[key] {
			seen[key] = true
			runs = append(runs, mergedRun{event: e, issue: issue, hasIssue: hasIssue, pr: pr})
		}
	}
	return runs
}

type mergedKey struct {
	issue    string
	hasIssue bool
	pr       string
}

// Commit is a commit of the default branch, for Scoreboard's reverts.
type Commit struct {
	Subject string `json:"subject"`
	Date    string `json:"date"`
}

// Regression is a "**Regresses:** #<pr>" line of an issue or PR, for
// Scoreboard's fix-forwards.
type Regression struct {
	PR   int64  `json:"regresses"`
	Date string `json:"date"`
}

// ScoreboardOptions scope a Scoreboard.
type ScoreboardOptions struct {
	// Repo keeps one repository's rows, "" every one.
	Repo string
	// Since keeps what happened on or after this day, when not zero.
	Since time.Time
	// Commits (newest first) and Regressions are what the provider answered. Nil
	// means that it was not asked or failed: the column is then unknown, null.
	// An empty, non-nil slice is a known none.
	Commits     []Commit
	Regressions []Regression
}

// ScoreRow is one repository's ISO week, UTC.
type ScoreRow struct {
	Repo             string                    `json:"repo"`
	Week             string                    `json:"week"`
	Merged           int                       `json:"merged"`
	HandsFree        int                       `json:"hands_free"`
	FixRounds        int                       `json:"fix_rounds"`
	Tokens           float64                   `json:"tokens"`
	TokensUnrecorded int                       `json:"tokens_unrecorded"`
	RunEnds          map[string]int            `json:"run_ends"`
	FindingOutcomes  map[string]map[string]int `json:"finding_outcomes"`
	Reverts          *int                      `json:"reverts"`
	FixForwards      *int                      `json:"fix_forwards"`
}

type scoreboard struct {
	options   ScoreboardOptions
	issueRepo map[string]string
	rows      map[string]*ScoreRow
}

// Scoreboard summarises the log per repository and week: merged runs, how many
// were hands-free, their fix rounds and tokens, run ends by reason and finding
// outcomes by stage. It reads no provider; the caller passes what it read.
func Scoreboard(events []Event, options ScoreboardOptions) []ScoreRow {
	b := &scoreboard{options: options, issueRepo: make(map[string]string), rows: make(map[string]*ScoreRow)}
	// These lookups cover the whole log: no filter applies to them.
	noted := make(map[string]bool)
	spent := make(map[string]*float64)
	for _, e := range events {
		issue, hasIssue := e.Key("issue")
		if repo, _ := e.Text("repo"); hasIssue && repo != "" && b.issueRepo[issue] == "" {
			b.issueRepo[issue] = repo
		}
		if hasIssue && e["event"] == "hand_note" {
			noted[issue] = true
		}
		if pr, ok := e.Key("pr"); ok && e["role"] != "orchestrator" {
			sum := spent[pr]
			addField(&sum, e, "tokens")
			spent[pr] = sum
		}
	}
	developed := DeveloperRuns(events)
	for _, run := range mergedRuns(events, func(e Event) bool { return b.rowOf(e) != nil }) {
		row := b.rowOf(run.event)
		row.Merged++
		if !run.hasIssue || !noted[run.issue] {
			row.HandsFree++
		}
		row.FixRounds += fixRounds(developed, run.pr)
		if sum := spent[run.pr]; sum != nil {
			row.Tokens = add(row.Tokens, *sum)
		} else {
			row.TokensUnrecorded++
		}
	}
	for _, e := range events {
		if e["event"] != "run_end" {
			continue
		}
		if row := b.rowOf(e); row != nil {
			row.RunEnds[label(e["reason"])]++
		}
	}
	for _, e := range FindingViews(events) {
		row := b.rowOf(e)
		if row == nil {
			continue
		}
		stage := label(e["stage"])
		if row.FindingOutcomes[stage] == nil {
			row.FindingOutcomes[stage] = make(map[string]int)
		}
		row.FindingOutcomes[stage][FindingState(e)]++
	}
	b.countEscapes(events)
	out := make([]ScoreRow, 0, len(b.rows))
	for _, row := range b.rows {
		out = append(out, *row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		return out[i].Week < out[j].Week
	})
	return out
}

func (b *scoreboard) repoOf(e Event) string {
	if repo, _ := e.Text("repo"); repo != "" {
		return repo
	}
	issue, _ := e.Key("issue")
	if repo := b.issueRepo[issue]; repo != "" {
		return repo
	}
	return "-"
}

// rowOf is the row an event counts in, nil when a filter or its ts drops it.
func (b *scoreboard) rowOf(e Event) *ScoreRow {
	ts, _ := e.Text("ts")
	day, ok := dayOf(ts)
	if !ok {
		return nil
	}
	return b.rowAt(b.repoOf(e), day)
}

func (b *scoreboard) rowAt(repo string, day time.Time) *ScoreRow {
	if b.options.Repo != "" && b.options.Repo != repo {
		return nil
	}
	if since := b.options.Since; !since.IsZero() && day.Format(time.DateOnly) < since.Format(time.DateOnly) {
		return nil
	}
	year, number := day.ISOWeek()
	week := fmt.Sprintf("%04d-W%02d", year, number)
	key := repo + "\x00" + week
	if b.rows[key] == nil {
		b.rows[key] = &ScoreRow{
			Repo: repo, Week: week, RunEnds: make(map[string]int), FindingOutcomes: make(map[string]map[string]int),
		}
	}
	return b.rows[key]
}

// countEscapes fills the reverts and fix-forwards of the PRs the log merged.
func (b *scoreboard) countEscapes(events []Event) {
	repos := make(map[string]string)
	for _, e := range events {
		pr, ok := e.Key("pr")
		if !ok || e["event"] != "merged" || e["role"] != "orchestrator" {
			continue
		}
		if _, seen := repos[pr]; !seen {
			repos[pr] = b.repoOf(e)
		}
	}
	// With nothing merged there is nothing to escape: both are a known zero.
	knownReverts := b.options.Commits != nil || len(repos) == 0
	knownForwards := b.options.Regressions != nil || len(repos) == 0
	reverted := make(map[string]time.Time)
	for _, r := range reverts(b.options.Commits) {
		earliest(reverted, repos, r.pr, r.date)
	}
	forwarded := make(map[string]time.Time)
	for _, r := range b.options.Regressions {
		earliest(forwarded, repos, fmt.Sprint(r.PR), r.Date)
	}
	revertCount := make(map[*ScoreRow]int)
	for pr, day := range reverted {
		if row := b.rowAt(repos[pr], day); row != nil {
			revertCount[row]++
		}
	}
	forwardCount := make(map[*ScoreRow]int)
	for pr, day := range forwarded {
		if row := b.rowAt(repos[pr], day); row != nil {
			forwardCount[row]++
		}
	}
	for _, row := range b.rows {
		if knownReverts {
			n := revertCount[row]
			row.Reverts = &n
		}
		if knownForwards {
			n := forwardCount[row]
			row.FixForwards = &n
		}
	}
}

func earliest(first map[string]time.Time, known map[string]string, pr, date string) {
	day, ok := dayOf(date)
	if _, merged := known[pr]; !ok || !merged {
		return
	}
	if old, seen := first[pr]; !seen || day.Before(old) {
		first[pr] = day
	}
}

func dayOf(ts string) (time.Time, bool) {
	if len(ts) < 10 {
		return time.Time{}, false
	}
	day, err := time.Parse(time.DateOnly, ts[:10])
	return day, err == nil
}

type revert struct {
	pr   string
	date string
}

var (
	titledPattern = regexp.MustCompile(`\A(.*) \(#([0-9]+)\)\z`)
	numberPattern = regexp.MustCompile(`#([0-9]+)`)
)

// reverts pairs each `Revert "<title>"` commit with the PR it reverts: that of
// the listed `<title> (#<pr>)` nearest after it, else nearest before it, else
// the last #<n> inside the quotes. What follows the closing quote is the
// revert's own PR and is never read.
func reverts(commits []Commit) []revert {
	type listed struct {
		at int
		pr string
	}
	titled := make(map[string][]listed)
	for i, c := range commits {
		if m := titledPattern.FindStringSubmatch(c.Subject); m != nil {
			titled[m[1]] = append(titled[m[1]], listed{i, m[2]})
		}
	}
	var out []revert
	for i, c := range commits {
		quoted, ok := strings.CutPrefix(c.Subject, `Revert "`)
		if !ok {
			continue
		}
		if end := strings.LastIndexByte(quoted, '"'); end >= 0 {
			quoted = quoted[:end]
		}
		pr := ""
		if found := titled[quoted]; found != nil {
			pr = found[len(found)-1].pr
			for _, one := range found {
				if one.at > i {
					pr = one.pr
					break
				}
			}
		} else if all := numberPattern.FindAllStringSubmatch(quoted, -1); all != nil {
			pr = all[len(all)-1][1]
		}
		if pr != "" {
			out = append(out, revert{pr: pr, date: c.Date})
		}
	}
	return out
}

// RetroOptions scope a Retro. Every bound is optional.
type RetroOptions struct {
	// Repo is this repository, owner/name. A shared log can hold others' events:
	// they are left out. An event that names none takes its issue's.
	Repo string
	// Since keeps events of this day (YYYY-MM-DD) or later; After those with a
	// later ts than it, Until those with no later one.
	Since string
	After string
	Until string
}

// Figure is a number and up to five issues behind it, worst first. A nil Value
// is unrecorded, never zero.
type Figure struct {
	Value  *float64 `json:"value"`
	Issues []int64  `json:"issues"`
}

// GateFigures are one review gate's.
type GateFigures struct {
	Reviews       Figure `json:"reviews"`
	Blocks        Figure `json:"blocks"`
	FirstPassRate Figure `json:"first_pass_rate"`
}

// ReasonCount counts the runs that stopped for one reason.
type ReasonCount struct {
	Reason string  `json:"reason"`
	Count  int     `json:"count"`
	Issues []int64 `json:"issues"`
}

// CauseCount counts the blocking findings with one cause.
type CauseCount struct {
	Cause  string  `json:"cause"`
	Count  int     `json:"count"`
	Issues []int64 `json:"issues"`
}

// StageFigures are what one stage used on one model, null when unrecorded.
type StageFigures struct {
	Stage     string  `json:"stage"`
	Model     *string `json:"model"`
	Tokens    Figure  `json:"tokens"`
	DurationS Figure  `json:"duration_s"`
}

// RetroReport is `pipeline-events.sh retro --json`. A nil list is unrecorded.
type RetroReport struct {
	Since                *string                `json:"since"`
	Events               int                    `json:"events"`
	SkippedLines         int                    `json:"skipped_lines"`
	Merged               Figure                 `json:"merged"`
	FixRoundsPerMergedPR Figure                 `json:"fix_rounds_per_merged_pr"`
	Gates                map[string]GateFigures `json:"gates"`
	StopReasons          []ReasonCount          `json:"stop_reasons"`
	Stages               []StageFigures         `json:"stages"`
	FindingCauses        []CauseCount           `json:"finding_causes"`
}

var (
	retroGates    = []string{"reviewer", "security", "adversarial", "qa"}
	reasonPattern = regexp.MustCompile(`\A[a-z][a-z0-9-]{0,39}\z`)
	modelPattern  = regexp.MustCompile(`\A[A-Za-z0-9._:/\[\]-]{1,64}\z`)
)

// tally is a sum with the issues it came from.
type tally struct {
	total   float64
	any     bool
	byIssue map[int64]float64
}

func (t *tally) add(issue any, n float64) {
	t.total = add(t.total, n)
	t.any = true
	t.note(issue, n)
}

func (t *tally) note(issue any, n float64) {
	number, ok := wholeNumber(issue)
	if text, isText := issue.(string); isText {
		number, ok = digits(text)
	}
	if !ok {
		return
	}
	if t.byIssue == nil {
		t.byIssue = make(map[int64]float64)
	}
	t.byIssue[number] = add(t.byIssue[number], n)
}

func (t *tally) issues() []int64 {
	numbers := make([]int64, 0, len(t.byIssue))
	for n := range t.byIssue {
		numbers = append(numbers, n)
	}
	sort.Slice(numbers, func(i, j int) bool {
		a, b := numbers[i], numbers[j]
		if t.byIssue[a] != t.byIssue[b] {
			return t.byIssue[a] > t.byIssue[b]
		}
		return a < b
	})
	return numbers[:min(len(numbers), 5)]
}

func (t *tally) figure() Figure {
	if !t.any {
		return Figure{Issues: []int64{}}
	}
	return Figure{Value: &t.total, Issues: t.issues()}
}

func round4(n float64) *float64 {
	// Round the float directly to decimal, ties to even. Scaling by 1e4
	// first can turn a value just off a tie into an exact tie.
	rounded, _ := strconv.ParseFloat(strconv.FormatFloat(n, 'f', 4, 64), 64)
	return &rounded
}

func (o RetroOptions) covers(e Event) bool {
	ts, ok := e.Text("ts")
	if !ok {
		return o.Since == "" && o.After == "" && o.Until == ""
	}
	return cutRunes(ts, 10) >= o.Since && (o.After == "" || ts > o.After) && (o.Until == "" || ts <= o.Until)
}

// Retro reports where a repository's runs lose time, from the log alone. skipped
// is Read's count and is passed through.
func Retro(events []Event, skipped int, options RetroOptions) RetroReport {
	events = ofRepo(events, options.Repo)
	var window []Event
	for _, e := range events {
		if options.covers(e) {
			window = append(window, e)
		}
	}
	report := RetroReport{Events: len(window), SkippedLines: skipped, Gates: make(map[string]GateFigures)}
	if options.Since != "" {
		report.Since = &options.Since
	}

	// A PR's developer runs are counted over the whole log. With none on any
	// merged PR, the fix rounds are unrecorded, not zero.
	developed := DeveloperRuns(events)
	var merged, rounds tally
	count, fixes, anyDeveloper := 0, 0, false
	for _, run := range mergedRuns(events, options.covers) {
		n := fixRounds(developed, run.pr)
		count++
		fixes += n
		anyDeveloper = anyDeveloper || developed[run.pr] > 0
		merged.note(run.event["issue"], float64(n))
		if n > 0 {
			rounds.note(run.event["issue"], float64(n))
		}
	}
	report.Merged.Issues = merged.issues()
	report.FixRoundsPerMergedPR.Issues = rounds.issues()
	if count > 0 {
		value := float64(count)
		report.Merged.Value = &value
	}
	if anyDeveloper {
		report.FixRoundsPerMergedPR.Value = round4(float64(fixes) / float64(count))
	}

	for _, role := range retroGates {
		report.Gates[role] = gateFigures(events, role, options)
	}
	report.StopReasons = stopReasons(window)
	report.Stages = stageFigures(events, options)
	report.FindingCauses = causeCounts(window)
	return report
}

func ofRepo(events []Event, repo string) []Event {
	if repo == "" {
		return events
	}
	mine := strings.ToLower(repo)
	named := func(e Event) string {
		name, _ := e.Text("repo")
		return strings.ToLower(name)
	}
	byIssue := make(map[string]string)
	for _, e := range events {
		if issue, ok := e.Key("issue"); ok && named(e) != "" && byIssue[issue] == "" {
			byIssue[issue] = named(e)
		}
	}
	var kept []Event
	for _, e := range events {
		name := named(e)
		if name == "" {
			if issue, ok := e.Key("issue"); ok {
				name = byIssue[issue]
			}
		}
		if name == "" || name == mine {
			kept = append(kept, e)
		}
	}
	return kept
}

// ciPending reports a QA FAIL that only waits for checks: it costs tokens but is
// neither a review nor a defect. Older rows carry the marker in the summary.
func ciPending(e Event) bool {
	if e["reason"] == "ci-pending" {
		return true
	}
	summary, _ := e.Text("summary")
	after, ok := strings.CutPrefix(strings.TrimLeftFunc(summary, isSpace), "FAIL:")
	if !ok {
		return false
	}
	word := strings.TrimLeftFunc(after, isSpace)
	if len(word) == len(after) {
		return false // at least one space after the colon
	}
	rest, ok := strings.CutPrefix(word, "ci-pending")
	if !ok || rest == "" {
		return ok
	}
	next, _ := utf8.DecodeRuneInString(rest)
	return isSpace(next)
}

func gateFigures(events []Event, role string, options RetroOptions) GateFigures {
	type first struct{ blocked, inside bool }
	firsts := make(map[int64]first)
	var reviews, blocks tally
	for _, e := range events {
		if e["role"] != role || e["event"] != role {
			continue
		}
		verdict, _ := e.Text("verdict")
		blocked := false
		switch verdict {
		case "APPROVED", "CLEAR", "PASS", "RESTAMP_PASS":
		case "CHANGES", "FINDINGS", "FAIL", "RESTAMP_FAIL":
			blocked = true
		default:
			continue // BLOCKED: the gate could not review
		}
		if role == "qa" && verdict == "FAIL" && ciPending(e) {
			continue
		}
		inside := options.covers(e)
		// An issue's first verdict is read over the whole log, so a window never
		// turns a later pass into a first pass.
		var one tally
		one.note(e["issue"], 1)
		for issue := range one.byIssue {
			if _, seen := firsts[issue]; !seen {
				firsts[issue] = first{blocked, inside}
			}
		}
		if !inside {
			continue
		}
		reviews.add(e["issue"], 1)
		if blocked {
			blocks.add(e["issue"], 1)
		}
	}
	if !reviews.any {
		return GateFigures{Reviews: reviews.figure(), Blocks: blocks.figure(), FirstPassRate: blocks.figure()}
	}
	blocks.any = true // reviewed and never blocked is a known zero
	started, lost := 0, tally{byIssue: make(map[int64]float64)}
	for issue, f := range firsts {
		if !f.inside {
			continue
		}
		started++
		if f.blocked {
			lost.byIssue[issue] = blocks.byIssue[issue]
		}
	}
	rate := Figure{Issues: lost.issues()}
	if started > 0 {
		rate.Value = round4(float64(started-len(lost.byIssue)) / float64(started))
	}
	return GateFigures{Reviews: reviews.figure(), Blocks: blocks.figure(), FirstPassRate: rate}
}

func stopReasons(window []Event) []ReasonCount {
	counts := make(map[string]*tally)
	for _, e := range window {
		if e["event"] != "run_end" {
			continue
		}
		reason := label(e["reason"])
		if !reasonPattern.MatchString(reason) {
			reason = "other"
		}
		tallyOf(counts, reason).add(e["issue"], 1)
	}
	var out []ReasonCount
	for _, name := range byCount(counts) {
		out = append(out, ReasonCount{Reason: name, Count: int(counts[name].total), Issues: counts[name].issues()})
	}
	return out
}

func causeCounts(window []Event) []CauseCount {
	counts := make(map[string]*tally)
	for _, e := range FindingViews(window) {
		if cause, _ := e.Text("cause"); isFindingCause(cause) {
			tallyOf(counts, cause).add(e["issue"], 1)
		}
	}
	var out []CauseCount
	for _, name := range byCount(counts) {
		out = append(out, CauseCount{Cause: name, Count: int(counts[name].total), Issues: counts[name].issues()})
	}
	return out
}

func tallyOf(counts map[string]*tally, name string) *tally {
	if counts[name] == nil {
		counts[name] = &tally{}
	}
	return counts[name]
}

func byCount(counts map[string]*tally) []string {
	names := make([]string, 0, len(counts))
	for name := range counts {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := counts[names[i]].total, counts[names[j]].total
		if a != b {
			return a > b
		}
		return names[i] < names[j]
	})
	return names
}

func stageFigures(events []Event, options RetroOptions) []StageFigures {
	type group struct {
		stage    string
		model    string
		hasModel bool
	}
	type sums struct{ tokens, seconds tally }
	groups := make(map[group]*sums)
	var order []group
	var fold DoneFold
	for _, e := range events {
		if notStageRuns[e.Kind()] || e.Role() == "orchestrator" {
			continue
		}
		// The fold sees every run, so a window never splits a pair.
		if fold.Folds(e) || !options.covers(e) {
			continue
		}
		g := group{stage: e.Role()}
		if _, known := roleVerdicts[g.stage]; !known || g.stage == "threat" {
			g.stage = "other"
		}
		if model := e["model"]; model != nil && model != "" {
			g.hasModel = true
			g.model, _ = e.Text("model")
			if !modelPattern.MatchString(g.model) {
				g.model = "other"
			}
		}
		if groups[g] == nil {
			groups[g] = &sums{}
			order = append(order, g)
		}
		if n, ok := e.Amount("tokens"); ok {
			groups[g].tokens.add(e["issue"], n)
		}
		if n, ok := e.Amount("duration_s"); ok {
			groups[g].seconds.add(e["issue"], n)
		}
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if x, y := groups[a].tokens.total, groups[b].tokens.total; x != y {
			return x > y
		}
		if a.stage != b.stage {
			return a.stage < b.stage
		}
		return a.model < b.model
	})
	var out []StageFigures
	for _, g := range order {
		row := StageFigures{Stage: g.stage, Tokens: groups[g].tokens.figure(), DurationS: groups[g].seconds.figure()}
		if g.hasModel {
			model := g.model
			row.Model = &model
		}
		out = append(out, row)
	}
	return out
}

// roleVerdicts are the decisions each role may record besides BLOCKED and, for
// the roles in restampRoles, RESTAMP_PASS and RESTAMP_FAIL. A role with an empty
// list decides nothing: its verdict is null.
var roleVerdicts = map[string][]string{
	"validator":   {"CONFIRMED", "ALREADY_FIXED", "DUPLICATE", "NEEDS_MORE_INFO", "SECURITY_THREAT"},
	"developer":   {"PR_OPENED"},
	"qa":          {"PASS", "FAIL"},
	"reviewer":    {"APPROVED", "CHANGES"},
	"security":    {"CLEAR", "FINDINGS"},
	"adversarial": {"CLEAR", "FINDINGS"},
	"docs":        {},
	"pm":          {},
	"planner":     {},
	"designer":    {},
	"threat":      {},
}

var restampRoles = map[string]bool{
	"qa": true, "reviewer": true, "security": true, "adversarial": true, "docs": true,
}

// effectVerdicts are the decisions that a provider write can carry out.
var effectVerdicts = map[string][]string{
	"approval":        {"PASS", "APPROVED", "CLEAR"},
	"qa-failure":      {"FAIL"},
	"findings":        {"CHANGES", "FINDINGS"},
	"blocked":         {"BLOCKED"},
	"restamp":         {"RESTAMP_PASS"},
	"restamp-failure": {"RESTAMP_FAIL"},
}

func contains(words []string, word string) bool {
	for _, one := range words {
		if one == word {
			return true
		}
	}
	return false
}

func mayDecide(role string, verdict any) bool {
	word, ok := verdict.(string)
	if !ok {
		return verdict == nil && len(roleVerdicts[role]) == 0
	}
	if word == "RESTAMP_PASS" || word == "RESTAMP_FAIL" {
		return restampRoles[role]
	}
	return word == "BLOCKED" || contains(roleVerdicts[role], word)
}

var (
	// ErrNoMatch reports that no row has the run or dispatch asked for.
	ErrNoMatch = errors.New("events: no matching records")

	// ErrAmbiguous reports a dispatch ID that several runs used, or a selection
	// that spans repositories or run ends.
	ErrAmbiguous = errors.New("events: ambiguous selection")
)

// Usage is a launch's figures. A missing key or a nil is unrecorded.
type Usage map[string]*int64

var (
	additiveUsage = []string{
		"tokens", "tool_uses", "input_tokens", "output_tokens", "cache_write_tokens", "cache_read_tokens",
	}
	allUsage = append([]string{"duration_s"}, additiveUsage...)
)

// Launch is a runner launch that failed or was interrupted and was retried.
type Launch struct {
	AttemptIndex int64 `json:"attempt_index"`
	Order        int   `json:"order"`
	Usage        Usage `json:"usage"`
	Interrupted  bool  `json:"interrupted,omitempty"`
}

// Dispatch is everything the log says about one dispatch of a stage. Execution
// is how the runner exited, Decision what the role decided; a nil means that the
// log does not say.
type Dispatch struct {
	DispatchID string `json:"dispatch_id"`
	// Order is the position of each part among the log's rows, from 1.
	Order     map[string]int `json:"order"`
	Role      string         `json:"role"`
	Issue     int64          `json:"issue"`
	PR        *int64         `json:"pr"`
	InputSHA  *string        `json:"input_sha"`
	Execution *string        `json:"execution"`
	Decision  *string        `json:"decision"`
	// Wait is ci-pending for a QA FAIL that only waits for checks.
	Wait *string `json:"wait"`
	// Usage is the last launch's, TotalUsage the dispatch's with its retries.
	Usage        Usage    `json:"usage"`
	TotalUsage   Usage    `json:"total_usage"`
	AttemptIndex int64    `json:"attempt_index,omitempty"`
	Attempts     []Launch `json:"attempts,omitempty"`

	ResultVersion     int    `json:"result_version,omitempty"`
	BaseSHA           string `json:"base_sha,omitempty"`
	SpecKey           string `json:"spec_key,omitempty"`
	EnvironmentDigest string `json:"environment_digest,omitempty"`
	PolicyDigest      string `json:"policy_digest,omitempty"`

	// Effect is the provider write the dispatch declared, "" for none. It is
	// uncertain until an applied receipt confirms it.
	Effect          string `json:"effect,omitempty"`
	EffectState     string `json:"effect_state,omitempty"`
	EffectUncertain bool   `json:"effect_uncertain,omitempty"`
	ResultDigest    string `json:"result_digest,omitempty"`

	// Repeat marks another dispatch for the same issue and role. Gaps names what
	// the log does not hold.
	Repeat bool     `json:"repeat"`
	Gaps   []string `json:"gaps"`
}

// MarshalJSON omits receipt fields for a dispatch without an effect. With
// an effect, a missing receipt is explicitly null and applied means false.
func (d Dispatch) MarshalJSON() ([]byte, error) {
	type plain Dispatch
	if d.Effect == "" {
		return json.Marshal((*plain)(&d))
	}
	return json.Marshal(struct {
		*plain
		State     any  `json:"effect_state"`
		Uncertain bool `json:"effect_uncertain"`
	}{(*plain)(&d), orNull(d.EffectState), d.EffectUncertain})
}

// RoleSummary sums a role's dispatches. Nil tokens are unrecorded.
type RoleSummary struct {
	Dispatches       int            `json:"dispatches"`
	RepeatDispatches int            `json:"repeat_dispatches"`
	Tokens           *float64       `json:"tokens"`
	RepeatTokens     *float64       `json:"repeat_tokens"`
	Unrecorded       int            `json:"unrecorded"`
	Waits            int            `json:"waits"`
	WaitTokens       *float64       `json:"wait_tokens"`
	Outcomes         map[string]int `json:"outcomes"`
}

// RunStop is how a run ended, in known words only: any other is "other".
type RunStop struct {
	Reason  *string `json:"reason"`
	Verdict *string `json:"verdict"`
	Issue   *int64  `json:"issue"`
	PR      *int64  `json:"pr"`
}

// Coverage says what a DispatchReport could not use.
type Coverage struct {
	Unjoined          int      `json:"unjoined"`
	UnjoinedTokens    *float64 `json:"unjoined_tokens"`
	InvalidDispatches int      `json:"invalid_dispatches"`
	SkippedLines      int      `json:"skipped_lines"`
	// MissingRunEnd is nil when one dispatch was selected.
	MissingRunEnd *bool `json:"missing_run_end"`
}

// DispatchReport is `pipeline-events.sh replay --json`.
type DispatchReport struct {
	Dispatches []*Dispatch             `json:"dispatches"`
	Roles      map[string]*RoleSummary `json:"roles"`
	RunEnd     *RunStop                `json:"run_end"`
	Coverage   Coverage                `json:"coverage"`
}

// Dispatches joins the rows of one run, or of one dispatch, by their identity
// and not by adjacency: retries and concurrent stages interleave. A dispatch
// whose rows contradict each other is left out and counted. The report holds no
// free text of the log. skipped is Read's count and is passed through.
func Dispatches(events []Event, skipped int, runID, dispatchID string) (*DispatchReport, error) {
	if (runID == "" && dispatchID == "") || (runID != "" && !runPattern.MatchString(runID)) ||
		(dispatchID != "" && !validDispatch(dispatchID)) {
		return nil, fmt.Errorf("%w: a run or dispatch ID is required", ErrInvalid)
	}
	report := &DispatchReport{Dispatches: []*Dispatch{}, Roles: make(map[string]*RoleSummary)}
	report.Coverage.SkippedLines = skipped
	rows := make(map[string]*Dispatch) // nil: quarantined
	var order []string
	run, repo := "", ""
	for i, e := range events {
		rid, _ := e.Text("run_id")
		did, _ := e.Text("dispatch_id")
		if (runID != "" && runID != rid) || (dispatchID != "" && dispatchID != did) || !runPattern.MatchString(rid) {
			continue
		}
		kind := e.Kind()
		if _, verdict := roleVerdicts[kind]; !verdict && !joinable[kind] {
			continue
		}
		if run != "" && run != rid {
			return nil, fmt.Errorf("%w: name the run as well as the dispatch", ErrAmbiguous)
		}
		run = rid
		if name := e["repo"]; truthy(name) {
			text, ok := name.(string)
			text = strings.ToLower(text)
			if !ok || (repo != "" && repo != text) {
				return nil, fmt.Errorf("%w: several repositories", ErrAmbiguous)
			}
			repo = text
		}
		if kind == "run_end" {
			if report.RunEnd != nil || e["dispatch_id"] != nil || e["role"] != "orchestrator" {
				return nil, fmt.Errorf("%w: several run ends", ErrAmbiguous)
			}
			report.RunEnd = runStop(e)
			continue
		}
		interrupted := kind == "stage_interrupted"
		if interrupted {
			e, kind = unfinished(e), "stage_attempt"
		}
		_, indexed := e["attempt_index"]
		if !validDispatch(did) || (kind == "stage_attempt" && !indexed) {
			report.Coverage.Unjoined++
			if n := counted(e["tokens"]); n != nil {
				addCount(&report.Coverage.UnjoinedTokens, *n)
			}
			continue
		}
		row, seen := rows[did]
		if !seen {
			row = &Dispatch{DispatchID: did, Order: make(map[string]int), Usage: make(Usage)}
			rows[did] = row
			order = append(order, did)
		}
		if row == nil {
			continue
		}
		if !row.join(e, kind, i+1) {
			rows[did] = nil
			report.Coverage.InvalidDispatches++
			continue
		}
		if interrupted {
			row.Attempts[len(row.Attempts)-1].Interrupted = true
		}
	}
	if run == "" {
		return nil, ErrNoMatch
	}
	if dispatchID == "" {
		missing := report.RunEnd == nil
		report.Coverage.MissingRunEnd = &missing
	}
	repeated := make(map[string]bool)
	for _, did := range order {
		row := rows[did]
		if row == nil {
			continue
		}
		key := fmt.Sprintf("%d %s", row.Issue, row.Role)
		row.Repeat = repeated[key]
		repeated[key] = true
		row.finish()
		report.Dispatches = append(report.Dispatches, row)
		if report.Roles[row.Role] == nil {
			report.Roles[row.Role] = &RoleSummary{Outcomes: make(map[string]int)}
		}
		report.Roles[row.Role].count(row)
	}
	return report, nil
}

var joinable = map[string]bool{
	"stage_start": true, "stage_complete": true, "stage_attempt": true, "stage_interrupted": true,
	"stage_effect": true, "run_end": true,
}

func validDispatch(id string) bool {
	return len(id) <= 80 && dispatchPattern.MatchString(id)
}

// unfinished is an interruption as the launch it stopped. One that claims a
// verdict or a stage's role is refused, by leaving it no role.
func unfinished(e Event) Event {
	launch := make(Event, len(e)+1)
	for k, v := range e {
		launch[k] = v
	}
	_, claims := e["verdict"]
	launch["role"] = e["stage"]
	if e["role"] != "orchestrator" || claims {
		launch["role"] = nil
	}
	launch["verdict"] = "FAIL"
	return launch
}

var (
	stopReasonWords = []string{
		"ci-pending", "ci-failed", "rate-limited", "usage-limit", "queued", "human-merge", "none", "drained",
		"aborted", "iterations-exhausted", "stage-blocked", "qa-fail", "stale-approvals", "approvals-missing",
		"blocked-label", "budget-exceeded",
	}
	stopVerdictWords = []string{"merged", "wait", "block", "redispatch", "handoff"}
)

func runStop(e Event) *RunStop {
	word := func(v any, known []string) *string {
		if v == nil {
			return nil
		}
		text, _ := v.(string)
		if !contains(known, text) {
			text = "other"
		}
		return &text
	}
	return &RunStop{
		Reason: word(e["reason"], stopReasonWords), Verdict: word(e["verdict"], stopVerdictWords),
		Issue: counted(e["issue"]), PR: counted(e["pr"]),
	}
}

// counted is a non-negative integer, nil for anything else.
func counted(v any) *int64 {
	n, ok := wholeNumber(v)
	if !ok || n < 0 {
		return nil
	}
	return &n
}

func addCount(sum **float64, n int64) {
	f := float64(n)
	addSome(sum, &f)
}

// agree sets *held to value, or reports whether the two are the same.
func agree[T comparable](held *T, value T) bool {
	var unset T
	if *held == unset {
		*held = value
	}
	return *held == value
}

func agreePointer[T comparable](held **T, value T) bool {
	if *held == nil {
		*held = &value
	}
	return **held == value
}

// join adds one row to the dispatch and is false when the row contradicts it.
func (d *Dispatch) join(e Event, kind string, at int) bool {
	marks := kind == "stage_start" || kind == "stage_effect"
	field := "role"
	if marks {
		field = "stage"
	}
	role, ok := e.Text(field)
	if _, known := roleVerdicts[role]; !ok || !known || !d.sameContext(e) || (marks && e["role"] != "orchestrator") {
		return false
	}
	// Only a developer may learn the PR number at its verdict.
	issue, pr := counted(e["issue"]), counted(e["pr"])
	if issue == nil || *issue == 0 || (e["pr"] != nil && (pr == nil || *pr == 0)) {
		return false
	}
	if !agree(&d.Role, role) || !agree(&d.Issue, *issue) || (pr != nil && !agreePointer(&d.PR, *pr)) {
		return false
	}
	if e["input_sha"] != nil {
		sha, _ := e.Text("input_sha")
		if !shaPattern.MatchString(sha) || !agreePointer(&d.InputSHA, sha) {
			return false
		}
	}
	switch kind {
	case "stage_start":
		if d.has("start") || len(d.Attempts) > 0 || d.AttemptIndex != 0 {
			return false
		}
		d.Order["start"] = at
		return true
	case "stage_attempt":
		return d.retry(e, at)
	case "stage_complete":
		if !d.complete(e, at) {
			return false
		}
	case "stage_effect":
		if !d.effect(e, role, pr, at) {
			return false
		}
	default:
		if !d.decide(e, kind, role, at) {
			return false
		}
	}
	_, declares := e["effect"]
	_, digested := e["result_digest"]
	if kind == "stage_effect" || (kind == role && (declares || digested)) {
		if !d.bind(e) {
			return false
		}
	}
	if d.Effect == "" || !d.has("decision") {
		return true
	}
	return d.Decision != nil && contains(effectVerdicts[d.Effect], *d.Decision)
}

func (d *Dispatch) has(part string) bool {
	_, ok := d.Order[part]
	return ok
}

// sameContext checks the inputs a revision-bound row names against the
// dispatch's. A row that names none of them is a historical one.
func (d *Dispatch) sameContext(e Event) bool {
	fields := []struct {
		name    string
		held    *string
		pattern *regexp.Regexp
	}{
		{"base_sha", &d.BaseSHA, shaPattern},
		{"spec_key", &d.SpecKey, specPattern},
		{"environment_digest", &d.EnvironmentDigest, digestPattern},
		{"policy_digest", &d.PolicyDigest, digestPattern},
	}
	_, bound := e["result_version"]
	for _, f := range fields {
		_, ok := e[f.name]
		bound = bound || ok
	}
	if !bound {
		return true
	}
	version := counted(e["result_version"])
	input, _ := e.Text("input_sha")
	if version == nil || *version != 1 || !shaPattern.MatchString(input) {
		return false
	}
	d.ResultVersion = 1
	for _, f := range fields {
		value, _ := e.Text(f.name)
		if !f.pattern.MatchString(value) || !agree(f.held, value) {
			return false
		}
	}
	return true
}

var specPattern = regexp.MustCompile(`\Aspec-[a-f0-9]{16}\z`)

// launchIndex is the row's attempt index when it may come next.
func (d *Dispatch) launchIndex(e Event) (int64, bool) {
	index := counted(e["attempt_index"])
	if index == nil || *index == 0 || d.has("decision") || d.EffectState != "" {
		return 0, false
	}
	if n := len(d.Attempts); n > 0 && *index <= d.Attempts[n-1].AttemptIndex {
		return 0, false
	}
	return *index, true
}

func (d *Dispatch) retry(e Event, at int) bool {
	index, ok := d.launchIndex(e)
	if !ok || d.has("execution") || e["verdict"] != "FAIL" {
		return false
	}
	usage := make(Usage, len(additiveUsage))
	for _, field := range additiveUsage {
		usage[field] = counted(e[field])
	}
	d.Attempts = append(d.Attempts, Launch{AttemptIndex: index, Order: at, Usage: usage})
	return true
}

func (d *Dispatch) complete(e Event, at int) bool {
	verdict, _ := e.Text("verdict")
	if d.has("execution") || (verdict != "PASS" && verdict != "FAIL") {
		return false
	}
	if _, indexed := e["attempt_index"]; indexed || len(d.Attempts) > 0 {
		index, ok := d.launchIndex(e)
		if !ok {
			return false
		}
		d.AttemptIndex = index
	}
	d.Execution = &verdict
	d.Order["execution"] = at
	return d.spend(e, true)
}

func (d *Dispatch) decide(e Event, kind, role string, at int) bool {
	if kind != role || d.has("decision") || !mayDecide(role, e["verdict"]) {
		return false
	}
	if verdict, ok := e.Text("verdict"); ok {
		d.Decision = &verdict
	}
	d.Order["decision"] = at
	if role == "qa" && e["verdict"] == "FAIL" && ciPending(e) {
		wait := "ci-pending"
		d.Wait = &wait
	}
	return d.spend(e, false)
}

// spend records a row's figures. A decision may repeat the execution's, not
// differ from them, and cannot stand in for a launch whose own are missing.
func (d *Dispatch) spend(e Event, execution bool) bool {
	for _, field := range allUsage {
		n := counted(e[field])
		if n == nil {
			continue
		}
		if held := d.Usage[field]; held != nil && *held != *n {
			return false
		}
		if execution || d.AttemptIndex == 0 {
			d.Usage[field] = n
		}
	}
	return true
}

// effect takes one write per dispatch: started, then applied or failed. A lone
// completion is kept, a repeated or reversed one contradicts.
func (d *Dispatch) effect(e Event, role string, pr *int64, at int) bool {
	state, _ := e.Text("state")
	if !restampRoles[role] || pr == nil || (state != "started" && state != "applied" && state != "failed") {
		return false
	}
	if d.EffectState != "" && (d.EffectState != "started" || state == "started") {
		return false
	}
	d.EffectState = state
	d.Order["effect_"+state] = at
	return true
}

func (d *Dispatch) bind(e Event) bool {
	_, versioned := e["result_version"]
	effect, _ := e.Text("effect")
	digest, _ := e.Text("result_digest")
	if _, known := effectVerdicts[effect]; !versioned || !known || !digestPattern.MatchString(digest) {
		return false
	}
	return agree(&d.Effect, effect) && agree(&d.ResultDigest, digest)
}

// finish works out the totals and names what is missing.
func (d *Dispatch) finish() {
	for _, field := range allUsage {
		if _, ok := d.Usage[field]; !ok {
			d.Usage[field] = nil
		}
	}
	d.Gaps = []string{}
	for _, part := range []string{"start", "execution", "decision"} {
		if !d.has(part) {
			d.Gaps = append(d.Gaps, part)
		}
	}
	if d.InputSHA == nil && restampRoles[d.Role] && d.Role != "docs" {
		d.Gaps = append(d.Gaps, "input_sha")
	}
	next := int64(1)
	for _, launch := range d.Attempts {
		if launch.AttemptIndex > next {
			d.Gaps = append(d.Gaps, missingLaunches(next, launch.AttemptIndex))
		}
		if launch.Usage["tokens"] == nil {
			d.Gaps = append(d.Gaps, fmt.Sprintf("attempt_%d_tokens", launch.AttemptIndex))
		}
		next = launch.AttemptIndex + 1
	}
	if d.AttemptIndex > next {
		d.Gaps = append(d.Gaps, missingLaunches(next, d.AttemptIndex))
	}
	d.TotalUsage = d.total()
	if d.TotalUsage["tokens"] == nil {
		d.Gaps = append(d.Gaps, "tokens")
	}
	if d.Effect == "" {
		return
	}
	// Neither the decision nor a clean exit proves that the write was applied.
	d.EffectUncertain = d.EffectState != "applied"
	if !d.has("effect_started") {
		d.Gaps = append(d.Gaps, "effect_started")
	}
	if d.EffectState != "applied" && d.EffectState != "failed" {
		d.Gaps = append(d.Gaps, "effect_completion")
	}
}

func missingLaunches(start, stop int64) string {
	if stop == start+1 {
		return fmt.Sprintf("attempt_%d", start)
	}
	return fmt.Sprintf("attempts_%d-%d", start, stop-1)
}

// total sums every launch. The duration is the dispatch's own; every other
// figure needs all launches, and is nil when one is missing or unrecorded.
func (d *Dispatch) total() Usage {
	total := make(Usage, len(allUsage)+1)
	for _, field := range allUsage {
		total[field] = d.Usage[field]
	}
	total["retries"] = nil
	if d.AttemptIndex > 0 {
		total["retries"] = Count(d.AttemptIndex - 1)
	}
	if d.AttemptIndex == 1 || (len(d.Attempts) == 0 && d.AttemptIndex == 0) {
		return total
	}
	// Indices only rise, so their number alone shows that none is missing.
	complete := d.AttemptIndex == int64(len(d.Attempts))+1
	for _, field := range additiveUsage {
		if !complete {
			total[field] = nil
			continue
		}
		for _, launch := range d.Attempts {
			sum, n := total[field], launch.Usage[field]
			if sum == nil || n == nil || *sum > math.MaxInt64-*n {
				total[field] = nil
				break
			}
			total[field] = Count(*sum + *n)
		}
	}
	return total
}

func (s *RoleSummary) count(d *Dispatch) {
	s.Dispatches++
	if d.Repeat {
		s.RepeatDispatches++
	}
	if d.Wait != nil {
		s.Waits++
	}
	if tokens := d.TotalUsage["tokens"]; tokens == nil {
		s.Unrecorded++
	} else {
		addCount(&s.Tokens, *tokens)
		if d.Repeat {
			addCount(&s.RepeatTokens, *tokens)
		}
		if d.Wait != nil {
			addCount(&s.WaitTokens, *tokens)
		}
	}
	switch {
	case d.Wait != nil:
		s.Outcomes[*d.Wait]++
	case d.Decision != nil:
		s.Outcomes[*d.Decision]++
	case !d.has("decision"):
		s.Outcomes["missing"]++
	default:
		s.Outcomes["no-verdict"]++
	}
}

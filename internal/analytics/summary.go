package analytics

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ── spend figures, in one format everywhere ──────────────────────────────────

var roleAbbreviations = map[string]string{
	"developer": "dev", "adversarial": "adv", "security": "sec",
	"reviewer": "rev", "validator": "val", "planner": "plan",
}

// fmtNum: 999 is 999, 1499 is 1k, 999500 is 1.00M, 3411000 is 3.41M. Integer
// arithmetic only, rounding half up.
func fmtNum(n Number) string {
	v := n.truncate()
	if v.Cmp(big.NewInt(1000)) < 0 {
		return v.String()
	}
	k := new(big.Int).Add(v, big.NewInt(500))
	k.Div(k, big.NewInt(1000))
	if k.Cmp(big.NewInt(1000)) < 0 {
		return k.String() + "k"
	}
	hundredths := new(big.Int).Add(v, big.NewInt(5000))
	hundredths.Div(hundredths, big.NewInt(10000))
	whole, rest := new(big.Int).DivMod(hundredths, big.NewInt(100), new(big.Int))
	return fmt.Sprintf("%s.%02dM", whole.String(), rest.Int64())
}

// fmtCompact is fmtNum for a limit, its zero decimals trimmed: 4M, 4.5M, 250k.
func fmtCompact(n Number) string {
	s := fmtNum(n)
	if millions, ok := strings.CutSuffix(s, "M"); ok {
		s = strings.TrimSuffix(strings.TrimRight(millions, "0"), ".") + "M"
	}
	return s
}

// fmtDur: 45 is 45s, 125 is 2m05s, 3720 is 1h02m.
func fmtDur(n Number) string {
	secs := n.truncate()
	if secs.Cmp(big.NewInt(60)) < 0 {
		return secs.String() + "s"
	}
	if secs.Cmp(big.NewInt(3600)) < 0 {
		s := secs.Int64()
		return fmt.Sprintf("%dm%02ds", s/60, s%60)
	}
	hours, rest := new(big.Int).DivMod(secs, big.NewInt(3600), new(big.Int))
	return fmt.Sprintf("%sh%02dm", hours.String(), rest.Int64()/60)
}

// roleLabel is a role as one safe token, so a role name from the log cannot add
// a line break or a talos:<word> marker.
func roleLabel(role any) string {
	out := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, text(role))
	if out == "" {
		return "unknown"
	}
	return out
}

func roleAbbrev(role any) string {
	name := roleLabel(role)
	if short, ok := roleAbbreviations[name]; ok {
		return short
	}
	return name
}

// stripControls drops control, format (bidi overrides, zero-width) and line or
// paragraph separator characters.
func stripControls(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return -1
		}
		return r
	}, s)
}

// modelFamily is opus, sonnet or haiku for any model id naming one, the one
// named first winning; else the cleaned value cut at 30 characters.
func modelFamily(model any) string {
	if model == nil {
		return "session default"
	}
	name := trimSpace(stripControls(text(model)))
	if name == "" {
		return "session default"
	}
	low, family, at := strings.ToLower(name), "", -1
	for _, f := range []string{"opus", "sonnet", "haiku"} {
		if i := strings.Index(low, f); i >= 0 && (at < 0 || i < at) {
			family, at = f, i
		}
	}
	if at >= 0 {
		return family
	}
	return firstRunes(name, 30)
}

func modelSummary(models []any) string {
	names := newTally()
	for _, model := range models {
		names.add(modelFamily(model))
	}
	return summarize(names)
}

// effortSummary counts only the efforts the configuration knows.
func effortSummary(efforts []any) string {
	names := newTally()
	for _, effort := range efforts {
		if s, ok := effort.(string); ok && contains([]string{"low", "medium", "high", "max"}, s) {
			names.add(s)
		}
	}
	return summarize(names)
}

// summarize labels a tally: "sonnet" for one name, "sonnet ×3, opus ×1" for
// more, count descending with ties as first seen, past three "+K more".
func summarize(t *tally) string {
	counts := t.counts.entries()
	if len(counts) == 0 {
		return ""
	}
	if len(counts) == 1 {
		return counts[0].key
	}
	sort.SliceStable(counts, func(i, j int) bool { return counts[i].value > counts[j].value })
	var parts []string
	for i, c := range counts {
		if i == 3 {
			parts = append(parts, fmt.Sprintf("+%d more", len(counts)-3))
			break
		}
		parts = append(parts, fmt.Sprintf("%s ×%d", c.key, c.value))
	}
	return strings.Join(parts, ", ")
}

// mdCode is a value from the log as one inert Markdown table cell: a code span
// whose fence is longer than any run of backticks inside it.
func mdCode(v string) string {
	flat := strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(v)
	flat = trimSpace(stripControls(flat))
	flat = strings.ReplaceAll(strings.ReplaceAll(flat, `\`, "/"), "|", `\|`)
	if flat == "" {
		return ""
	}
	longest, run := 0, 0
	for i := 0; i < len(flat); i++ {
		if flat[i] == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	fence, pad := strings.Repeat("`", longest+1), ""
	if strings.HasPrefix(flat, "`") || strings.HasSuffix(flat, "`") {
		pad = " "
	}
	return fence + pad + flat + pad + fence
}

// warnPercent is limits.warn_at as an exact percentage: 0.8 is 80, 1e-05 is
// 0.001. Outside 0 < x <= 1 it is 80, the budget guard's own fallback.
func warnPercent(raw string) string {
	raw = trimSpace(raw)
	x, err := strconv.ParseFloat(raw, 64)
	if err != nil || strings.ContainsAny(raw, "xX_") || !(x > 0 && x <= 1) {
		x = 0.8
	}
	whole, fraction, _ := strings.Cut(strconv.FormatFloat(x, 'f', -1, 64), ".")
	for len(fraction) < 2 {
		fraction += "0"
	}
	whole = strings.TrimLeft(whole+fraction[:2], "0")
	if whole == "" {
		whole = "0"
	}
	if fraction = strings.TrimRight(fraction[2:], "0"); fraction != "" {
		return whole + "." + fraction
	}
	return whole
}

// budget is the guard's verdict on one issue.
type budget struct {
	status    string
	percent   Number
	effective Number
}

// parseBudget reads the guard's JSON answer. Empty, unparseable, unknown and
// malformed all mean that there is no budget to show.
func parseBudget(answer string) *budget {
	v, err := loads([]byte(answer))
	if err != nil {
		return nil
	}
	o, ok := v.(object)
	if !ok {
		return nil
	}
	status, _ := o.get("status")
	name, _ := status.(string)
	if name != "ok" && name != "warn" && name != "exceeded" {
		return nil
	}
	whole := func(key string) *Number {
		raw, _ := o.get(key)
		if n, ok := toNumber(raw); ok && n.IsInt() && n.sign() >= 0 {
			return &n
		}
		return nil
	}
	percent, effective := whole("pct"), whole("effective")
	if percent == nil || effective == nil || effective.sign() == 0 {
		return nil
	}
	return &budget{status: name, percent: *percent, effective: *effective}
}

func (b *budget) line(warnAt string) string {
	if b == nil {
		return ""
	}
	line := fmt.Sprintf("Budget: %s%% of %s (warn at %s%%)", b.percent, fmtCompact(b.effective), warnPercent(warnAt))
	switch b.status {
	case "warn":
		return "⚠ " + line
	case "exceeded":
		return line + " · ⛔ fix rounds paused for owner OK"
	}
	return line
}

func (b *budget) suffix() string {
	if b == nil || b.status == "ok" {
		return ""
	}
	return fmt.Sprintf(" · budget %s%% of %s", b.percent, fmtCompact(b.effective))
}

// fmtCache is the cache part of a spend line. Cache reads are never in a token
// total; inTotals says so beside each figure.
func fmtCache(read, write *Number, unrecorded int, inTotals bool) string {
	if read == nil {
		return "cache reads unrecorded"
	}
	more := ""
	if unrecorded > 0 {
		more = fmt.Sprintf("+%d unrecorded", unrecorded)
	}
	readText, writeText := fmtNum(*read), "unrecorded"
	if write != nil {
		writeText = fmtNum(*write)
	}
	switch {
	case inTotals:
		note := "not in total"
		if more != "" {
			note += ", " + more
		}
		readText += " (" + note + ")"
		if write != nil {
			writeText += " (in total)"
		}
	case more != "":
		readText += " (" + more + ")"
	}
	return "cache read " + readText + ", cache write " + writeText
}

func fmtCacheCell(total *Number, unrecorded, runs int) string {
	if total == nil || unrecorded >= runs {
		return "unrecorded"
	}
	if unrecorded > 0 {
		return fmt.Sprintf("%s (+%d unrecorded)", fmtNum(*total), unrecorded)
	}
	return fmtNum(*total)
}

// SessionUsage is the orchestrating session's own token usage. Calls counts
// each message once, with its last figures.
type SessionUsage struct {
	Calls      int
	CacheRead  Number
	CacheWrite Number
	Output     Number
	// Partial says that only the tail of a transcript over 64 MB was read.
	Partial bool
}

// SessionFromTranscript sums a harness transcript the caller has opened: one
// message per line, a repeated message id keeping its last, complete figures.
// name keys the messages that carry no id.
func SessionFromTranscript(transcript io.Reader, name string, partial bool) (SessionUsage, error) {
	type figures struct{ read, write, output Number }
	seen := newOrdered[string, figures]()
	reader := bufio.NewReader(transcript)
	for n := 0; ; n++ {
		line, err := reader.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"usage"`)) {
			if parsed, parseErr := loads(line); parseErr == nil {
				rec, _ := unordered(parsed).(map[string]any)
				msg, _ := rec["message"].(map[string]any)
				if usage, ok := msg["usage"].(map[string]any); ok {
					key := "l" + name + ":" + strconv.Itoa(n)
					if truthy(msg["id"]) {
						key = "i" + valueKey(msg["id"])
					}
					seen.set(key, figures{
						read:   orZero(countOf(usage["cache_read_input_tokens"])),
						write:  orZero(countOf(usage["cache_creation_input_tokens"])),
						output: orZero(countOf(usage["output_tokens"])),
					})
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return SessionUsage{}, err
		}
	}
	out := SessionUsage{Calls: seen.size(), CacheRead: IntNumber(0), CacheWrite: IntNumber(0), Output: IntNumber(0), Partial: partial}
	for _, e := range seen.entries() {
		out.CacheRead = out.CacheRead.plus(e.value.read)
		out.CacheWrite = out.CacheWrite.plus(e.value.write)
		out.Output = out.Output.plus(e.value.output)
	}
	return out, nil
}

func (s *SessionUsage) line() string {
	if s == nil {
		return "Orchestrator session: not available"
	}
	line := fmt.Sprintf("Orchestrator session: %d calls, cache read %s, cache write %s, output %s",
		s.Calls, fmtNum(s.CacheRead), fmtNum(s.CacheWrite), fmtNum(s.Output))
	if s.Partial {
		line += " (partial: transcript over 64 MB)"
	}
	return line
}

// ── the cost aggregation ─────────────────────────────────────────────────────

// CostRow is the spend of one (issue, role) group, or the total. Tokens is
// fresh input, output and cache writes; cache reads are never in it. A sum
// treats an unrecorded figure as 0 and Unrecorded counts the runs that had no
// token figure. The split figures stay nil until a run carries one.
type CostRow struct {
	// Issue and Role are the log's own values.
	Issue any
	Role  any

	Events     int
	Tokens     Number
	ToolUses   Number
	DurationS  Number
	Unrecorded int
	Restamp    int

	InputTokens      *Number
	OutputTokens     *Number
	CacheWriteTokens *Number
	CacheReadTokens  *Number
	CacheUnrecorded  int

	APITokens           Number
	APICacheReadTokens  Number
	PlanTokens          Number
	PlanCacheReadTokens Number
	PoolUnrecorded      int
	CIRuns              Number
}

func newCostRow(issue, role any) *CostRow {
	zero := IntNumber(0)
	return &CostRow{Issue: issue, Role: role, Tokens: zero, ToolUses: zero, DurationS: zero, APITokens: zero,
		APICacheReadTokens: zero, PlanTokens: zero, PlanCacheReadTokens: zero, CIRuns: zero}
}

// CostReport is the per-issue, per-role cost summary. The pool columns and
// ci_runs are printed only when an event in scope carried one.
type CostReport struct {
	Rows     []CostRow
	Total    CostRow
	HasPools bool
	HasCI    bool

	runs   []stageRun
	grades []grade
}

// stageRun is one counted run, for the report forms.
type stageRun struct {
	issue, pr, role any
	tokens          *Number
	model, effort   any
	cacheWrite      *Number
	cacheRead       *Number
	pool            string
}

// grade is one sampled judge score, read apart from the cost rows.
type grade struct {
	profile string
	score   Number
}

// CostFilter scopes a cost report. "" keeps everything.
type CostFilter struct {
	Issue string
	PR    string
	// Issues keeps the events of any of these issues, for the run summary.
	Issues []string
}

func (f CostFilter) keeps(rec Event) bool {
	if f.Issues != nil {
		return contains(f.Issues, text(rec["issue"]))
	}
	if f.Issue != "" && text(rec["issue"]) != f.Issue {
		return false
	}
	return f.PR == "" || (rec["pr"] != nil && text(rec["pr"]) == f.PR)
}

// Cost sums tokens, tool uses and duration and counts runs by (issue, role).
// A runner's stage_complete and the usage-less verdict that follows it are one
// run. Dispatch markers, run ends, notes, finding outcomes, interrupted
// launches and grades are no runs at all.
func Cost(log Log, filter CostFilter) *CostReport {
	report := &CostReport{}
	groups := newOrdered[[2]string, *CostRow]()
	fold := newDoneFold()
	for _, rec := range log.Events {
		event := field(rec, "event")
		if event != "scorer" && contains(notStageRuns, event) || automaticSkip(rec) {
			continue
		}
		if !filter.keeps(rec) {
			continue
		}
		if event == "scorer" {
			if score := figureOf(rec["score"]); score != nil && score.cmp(IntNumber(1)) <= 0 {
				profile := field(rec, "stage_profile")
				if profile == "" {
					profile = "none"
				}
				report.grades = append(report.grades, grade{profile, *score})
			}
			continue
		}
		key := [2]string{valueKey(rec["issue"]), valueKey(rec["role"])}
		restamp := contains(restamps, field(rec, "verdict"))
		row, known := groups.get(key)
		if fold.folds(rec) {
			// The run is already counted; only its verdict adds a re-stamp.
			if restamp && known {
				row.Restamp++
			}
			continue
		}
		if !known {
			row = newCostRow(rec["issue"], rec["role"])
			groups.set(key, row)
		}
		report.count(row, rec, restamp)
	}
	report.total(groups)
	return report
}

func (r *CostReport) count(row *CostRow, rec Event, restamp bool) {
	tokens := figureOf(rec["tokens"])
	row.Events++
	row.Tokens = row.Tokens.plus(orZero(tokens))
	row.ToolUses = row.ToolUses.plus(orZero(figureOf(rec["tool_uses"])))
	row.DurationS = row.DurationS.plus(orZero(figureOf(rec["duration_s"])))
	if tokens == nil {
		row.Unrecorded++
	}
	if restamp {
		row.Restamp++
	}
	write, read := figureOf(rec["cache_write_tokens"]), figureOf(rec["cache_read_tokens"])
	row.InputTokens = addSome(row.InputTokens, figureOf(rec["input_tokens"]))
	row.OutputTokens = addSome(row.OutputTokens, figureOf(rec["output_tokens"]))
	row.CacheWriteTokens = addSome(row.CacheWriteTokens, write)
	row.CacheReadTokens = addSome(row.CacheReadTokens, read)
	if read == nil {
		row.CacheUnrecorded++
	}
	pool := field(rec, "pool")
	switch pool {
	case "api":
		row.APITokens = row.APITokens.plus(orZero(tokens))
		row.APICacheReadTokens = row.APICacheReadTokens.plus(orZero(read))
	case "plan":
		row.PlanTokens = row.PlanTokens.plus(orZero(tokens))
		row.PlanCacheReadTokens = row.PlanCacheReadTokens.plus(orZero(read))
	default:
		pool = ""
		row.PoolUnrecorded++
	}
	r.HasPools = r.HasPools || pool != ""
	if n, ok := toNumber(rec["ci_runs"]); ok && n.IsInt() && n.sign() >= 0 {
		r.HasCI = true
		row.CIRuns = row.CIRuns.plus(n)
	}
	r.runs = append(r.runs, stageRun{issue: rec["issue"], pr: rec["pr"], role: rec["role"], tokens: tokens,
		model: rec["model"], effort: rec["effort"], cacheWrite: write, cacheRead: read, pool: pool})
}

func (r *CostReport) total(groups *orderedMap[[2]string, *CostRow]) {
	entries := groups.entries()
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i].value, entries[j].value
		if x, y := text(a.Issue), text(b.Issue); x != y {
			return x < y
		}
		return text(a.Role) < text(b.Role)
	})
	total := newCostRow(nil, nil)
	for _, e := range entries {
		row := e.value
		r.Rows = append(r.Rows, *row)
		total.add(row)
		// Orchestrator rows are no stage runs, so they are never unrecorded.
		if row.Role != "orchestrator" {
			total.Unrecorded += row.Unrecorded
			total.CacheUnrecorded += row.CacheUnrecorded
			total.PoolUnrecorded += row.PoolUnrecorded
		}
	}
	r.Total = *total
}

// add sums every figure but the three unrecorded counts.
func (t *CostRow) add(row *CostRow) {
	t.Events += row.Events
	t.Tokens = t.Tokens.plus(row.Tokens)
	t.ToolUses = t.ToolUses.plus(row.ToolUses)
	t.DurationS = t.DurationS.plus(row.DurationS)
	t.Restamp += row.Restamp
	t.InputTokens = addSome(t.InputTokens, row.InputTokens)
	t.OutputTokens = addSome(t.OutputTokens, row.OutputTokens)
	t.CacheWriteTokens = addSome(t.CacheWriteTokens, row.CacheWriteTokens)
	t.CacheReadTokens = addSome(t.CacheReadTokens, row.CacheReadTokens)
	t.APITokens = t.APITokens.plus(row.APITokens)
	t.APICacheReadTokens = t.APICacheReadTokens.plus(row.APICacheReadTokens)
	t.PlanTokens = t.PlanTokens.plus(row.PlanTokens)
	t.PlanCacheReadTokens = t.PlanCacheReadTokens.plus(row.PlanCacheReadTokens)
	t.CIRuns = t.CIRuns.plus(row.CIRuns)
}

func (r *CostReport) figures(row *CostRow) object {
	out := object{
		{"events", row.Events}, {"tokens", row.Tokens}, {"tool_uses", row.ToolUses}, {"duration_s", row.DurationS},
		{"unrecorded", row.Unrecorded}, {"restamp", row.Restamp},
		{"input_tokens", row.InputTokens}, {"output_tokens", row.OutputTokens},
		{"cache_write_tokens", row.CacheWriteTokens}, {"cache_read_tokens", row.CacheReadTokens},
		{"cache_unrecorded", row.CacheUnrecorded},
	}
	if r.HasPools {
		out = append(out, member{"api_tokens", row.APITokens}, member{"api_cache_read_tokens", row.APICacheReadTokens},
			member{"plan_tokens", row.PlanTokens}, member{"plan_cache_read_tokens", row.PlanCacheReadTokens},
			member{"pool_unrecorded", row.PoolUnrecorded})
	}
	if r.HasCI {
		out = append(out, member{"ci_runs", row.CIRuns})
	}
	return out
}

// JSON is the `cost --json` object.
func (r *CostReport) JSON() string {
	rows := make([]any, len(r.Rows))
	for i := range r.Rows {
		row := &r.Rows[i]
		rows[i] = append(object{{"issue", row.Issue}, {"role", row.Role}}, r.figures(row)...)
	}
	return dumps(object{{"rows", rows}, {"total", r.figures(&r.Total)}}, false)
}

// Table is the tab-separated `cost` table, header first, TOTAL last.
func (r *CostReport) Table() string {
	var b strings.Builder
	header := []string{"issue", "role"}
	for _, m := range r.figures(&r.Total) {
		header = append(header, m.key)
	}
	b.WriteString(strings.Join(header, "\t") + "\n")
	write := func(issue, role string, row *CostRow) {
		cells := []string{issue, role}
		for _, m := range r.figures(row) {
			if n, ok := m.value.(*Number); ok && n == nil {
				cells = append(cells, "unrecorded")
				continue
			}
			n, _ := toNumber(m.value)
			cells = append(cells, n.String())
		}
		b.WriteString(strings.Join(cells, "\t") + "\n")
	}
	blank := func(v any) string {
		if v == nil {
			return ""
		}
		return text(v)
	}
	for i := range r.Rows {
		write(blank(r.Rows[i].Issue), blank(r.Rows[i].Role), &r.Rows[i])
	}
	write("TOTAL", "", &r.Total)
	return b.String()
}

// stageRuns leaves out the orchestrator's lifecycle rows.
func (r *CostReport) stageRuns() []stageRun {
	var out []stageRun
	for _, run := range r.runs {
		if run.role != "orchestrator" {
			out = append(out, run)
		}
	}
	return out
}

// cacheOf sums the cache figures of runs and counts those with no cache read.
func cacheOf(runs []stageRun) (read, write *Number, unrecorded int) {
	for _, run := range runs {
		write, read = addSome(write, run.cacheWrite), addSome(read, run.cacheRead)
		if run.cacheRead == nil {
			unrecorded++
		}
	}
	return read, write, unrecorded
}

// poolsLine says what paid for the runs; "" when none carries a pool.
func poolsLine(runs []stageRun) string {
	zero := IntNumber(0)
	sums := map[string][2]Number{"api": {zero, zero}, "plan": {zero, zero}}
	unrecorded := 0
	for _, run := range runs {
		if run.pool == "" {
			unrecorded++
			continue
		}
		sum := sums[run.pool]
		sums[run.pool] = [2]Number{sum[0].plus(orZero(run.tokens)), sum[1].plus(orZero(run.cacheRead))}
	}
	if unrecorded == len(runs) {
		return ""
	}
	line := fmt.Sprintf("Pools: API credits %s (cache read %s), plan %s (cache read %s)",
		fmtNum(sums["api"][0]), fmtNum(sums["api"][1]), fmtNum(sums["plan"][0]), fmtNum(sums["plan"][1]))
	if unrecorded > 0 {
		line += fmt.Sprintf(" (+%d unrecorded)", unrecorded)
	}
	return line
}

// MarkdownOptions are the parts of the spend comment that do not come from the
// log.
type MarkdownOptions struct {
	Issue string
	// PR scopes only the `This PR` line, never the table.
	PR string
	// Header is comments.header; {role} becomes orchestrator.
	Header string
	// Budget is the budget guard's JSON answer, WarnAt limits.warn_at.
	Budget string
	WarnAt string
}

// CostMarkdown is the body of the pull request spend comment, "" when the issue
// has no stage run.
func CostMarkdown(log Log, opts MarkdownOptions) string {
	report := Cost(log, CostFilter{Issue: opts.Issue})
	runs := report.stageRuns()
	if len(runs) == 0 {
		return ""
	}
	cells := func(c ...string) string { return "| " + strings.Join(c, " | ") + " |" }
	models, efforts := map[string][]any{}, map[string][]any{}
	for _, run := range runs {
		role := valueKey(run.role)
		models[role] = append(models[role], run.model)
		efforts[role] = append(efforts[role], run.effort)
	}
	var out []string
	if opts.Header != "" {
		out = append(out, strings.ReplaceAll(opts.Header, "{role}", "orchestrator"), "")
	}
	out = append(out, "### Token spend — #"+opts.Issue, "",
		cells("stage", "model", "runs", "tokens", "cache write", "cache read", "tool uses", "duration", "re-stamps", "unrecorded"),
		"|---|---|---:|---:|---:|---:|---:|---:|---:|---:|")
	// Role and model come from the log: shown as code, never rendered.
	line := func(stage, model string, row *CostRow, tokens string) string {
		return cells(stage, model, strconv.Itoa(row.Events), tokens,
			fmtCacheCell(row.CacheWriteTokens, row.CacheUnrecorded, row.Events),
			fmtCacheCell(row.CacheReadTokens, row.CacheUnrecorded, row.Events),
			row.ToolUses.String(), fmtDur(row.DurationS), strconv.Itoa(row.Restamp), strconv.Itoa(row.Unrecorded))
	}
	total := newCostRow(nil, nil)
	for i := range report.Rows {
		row := &report.Rows[i]
		if row.Role == "orchestrator" {
			continue
		}
		total.add(row)
		total.Unrecorded += row.Unrecorded
		total.CacheUnrecorded += row.CacheUnrecorded
		role, tokens := valueKey(row.Role), fmtNum(row.Tokens)
		if row.Unrecorded == row.Events {
			tokens = "unrecorded"
		}
		model := modelSummary(models[role])
		if effort := effortSummary(efforts[role]); effort != "" {
			model += " · " + effort
		}
		out = append(out, line(mdCode(text(row.Role)), mdCode(model), row, tokens))
	}
	out = append(out, line("TOTAL", "", total, fmtNum(total.Tokens)))
	if opts.PR != "" {
		out = append(out, "", "This PR (#"+opts.PR+"): "+thisPR(runs, opts.PR))
	}
	if pools := poolsLine(runs); pools != "" {
		out = append(out, "", pools)
	}
	if budgetLine := parseBudget(opts.Budget).line(opts.WarnAt); budgetLine != "" {
		out = append(out, "", budgetLine)
	}
	out = append(out, "", "Tokens as reported by the harness: `tokens` and TOTAL are fresh input + output + cache write, "+
		"cache reads not included (they are the `cache read` column); no dollar cost; "+
		"unrecorded = runs with no usage reported (adapter and pi paths)",
		"", "Orchestrator lifecycle rows (such as spend-guard blocks) are not counted in the rows or the total.")
	return strings.Join(out, "\n") + "\n"
}

func thisPR(runs []stageRun, pr string) string {
	var in []stageRun
	tokens, unrecorded := IntNumber(0), 0
	for _, run := range runs {
		if run.pr == nil || text(run.pr) != pr {
			continue
		}
		in = append(in, run)
		if run.tokens == nil {
			unrecorded++
		} else {
			tokens = tokens.plus(*run.tokens)
		}
	}
	switch {
	case len(in) == 0:
		return "no events recorded"
	case unrecorded == len(in):
		return "unrecorded"
	}
	out := fmt.Sprintf("%s (%s tokens, cache reads not included)", fmtNum(tokens), tokens.truncate().String())
	if unrecorded > 0 {
		out += fmt.Sprintf(" (+%d unrecorded)", unrecorded)
	}
	read, write, missing := cacheOf(in)
	return out + " · " + fmtCache(read, write, missing, false)
}

// CostLine is the one-line spend of an issue, or of one of its pull requests,
// from its newest stage run. budgetAnswer is the guard's JSON answer, shown at
// warn and exceeded only. "" when no run is in scope. The line keeps to 200
// characters by cutting the breakdown.
//
// It counts runs as Cost does: a runner's stage_complete and the usage-less
// verdict that follows it are one run, and dispatch markers, run ends, notes
// and a gate's automatic decision are none. A developer's first run carries no
// PR until its verdict names the one it opened; that run is the PR's.
func CostLine(log Log, issue, pr, budgetAnswer string) string {
	var newest Event
	newestAt := -1
	recorded := newOrdered[string, Number]()
	total, unrecorded := IntNumber(0), 0
	var read, write *Number
	cacheUnrecorded := 0
	count := func(rec Event, at int) {
		if at > newestAt {
			newest, newestAt = rec, at
		}
		if tokens := countOf(rec["tokens"]); tokens == nil {
			unrecorded++
		} else {
			total = total.plus(*tokens)
			role := roleLabel(rec["role"])
			sum, _ := recorded.get(role)
			if !recorded.has(role) {
				sum = IntNumber(0)
			}
			recorded.set(role, sum.plus(*tokens))
		}
		cacheRead := countOf(rec["cache_read_tokens"])
		if cacheRead == nil {
			cacheUnrecorded++
		}
		read, write = addSome(read, cacheRead), addSome(write, countOf(rec["cache_write_tokens"]))
	}
	// Runs are summed as they are read. The only thing held back is, for a PR,
	// a stage_complete with no PR yet: at most one per role, until the next row
	// of its role says whether its verdict named this PR.
	type held struct {
		rec Event
		at  int
	}
	pending := map[string]held{}
	fold := newDoneFold()
	ofIssue := CostFilter{Issue: issue}
	for at, rec := range log.Events {
		event := field(rec, "event")
		if !ofIssue.keeps(rec) || field(rec, "role") == "orchestrator" || contains(notStageRuns, event) || automaticSkip(rec) {
			continue
		}
		role := valueKey(rec["role"])
		h, waiting := pending[role]
		delete(pending, role)
		if fold.folds(rec) {
			if waiting && rec["pr"] != nil && text(rec["pr"]) == pr {
				count(h.rec, h.at)
			}
			continue
		}
		switch {
		case pr == "":
			count(rec, at)
		case rec["pr"] != nil:
			if text(rec["pr"]) == pr {
				count(rec, at)
			}
		case event == "stage_complete":
			pending[role] = held{rec, at}
		}
	}
	if newest == nil {
		return ""
	}
	suffix := " · " + fmtCache(read, write, cacheUnrecorded, true) + parseBudget(budgetAnswer).suffix()
	limit := 200 - utf8.RuneCountInString(suffix)

	parts := []string{"tokens unrecorded"}
	if tokens := countOf(newest["tokens"]); tokens != nil {
		parts[0] = fmtNum(*tokens) + " tokens"
	}
	if tools := countOf(newest["tool_uses"]); tools != nil {
		parts = append(parts, tools.String()+" tools")
	}
	if duration := countOf(newest["duration_s"]); duration != nil {
		parts = append(parts, fmtDur(*duration))
	}
	reference, scope := issue, "issue"
	if pr != "" {
		reference, scope = pr, "PR"
	}
	head := fmt.Sprintf("talos: #%s %s done — %s · %s total", reference, roleLabel(newest["role"]), strings.Join(parts, ", "), scope)
	if recorded.size() == 0 {
		return head + " unrecorded" + suffix
	}
	head += " " + fmtNum(total)
	if unrecorded > 0 {
		head += fmt.Sprintf(" (+%d unrecorded)", unrecorded)
	}
	ordered := recorded.entries()
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].value.cmp(ordered[j].value) > 0 })
	entries := make([]string, len(ordered))
	for i, e := range ordered {
		entries[i] = roleAbbrev(e.key) + " " + fmtNum(e.value)
	}
	line := head + " (" + strings.Join(entries, ", ") + ")"
	if utf8.RuneCountInString(line) > limit {
		keep := len(entries)
		for keep > 0 && utf8.RuneCountInString(head+" ("+strings.Join(entries[:keep], ", ")+", …)") > limit {
			keep--
		}
		line = head + " ("
		for _, e := range entries[:keep] {
			line += e + ", "
		}
		line += "…)"
		if utf8.RuneCountInString(line) > limit {
			line = firstRunes(line, max(limit-1, 0)) + "…"
		}
	}
	return line + suffix
}

// ── the end-of-run summary ───────────────────────────────────────────────────

// spendRow is one line of the run summary: an (issue, PR) pair, or an issue's
// runs before it had a PR.
type spendRow struct {
	issue      string
	pr         string
	beforePR   bool
	tokens     Number
	unrecorded int
	models     *orderedMap[string, []any]
	runs       []stageRun
}

func (r *spendRow) name() string {
	if r.beforePR {
		return "pre-PR"
	}
	return "#" + r.pr
}

// compareIDs orders two ids, numbers first and by value.
func compareIDs(a, b string) int {
	x, y := isDigits(a), isDigits(b)
	switch {
	case x && y:
		m, _ := new(big.Int).SetString(a, 10)
		n, _ := new(big.Int).SetString(b, 10)
		return m.Cmp(n)
	case x:
		return -1
	case y:
		return 1
	}
	return 0
}

// CostSummary is the end-of-run spend report over the given issues: one row per
// (issue, PR), at most 20 lines but for the judge scores, the session line
// last.
func CostSummary(log Log, issues []string, session *SessionUsage) string {
	report := Cost(log, CostFilter{Issues: append([]string{}, issues...)})
	runs := report.stageRuns()
	if len(runs) == 0 {
		return "no events recorded for this run\n" + session.line() + "\n"
	}
	safe := func(v any) string { return firstRunes(stripControls(text(v)), 20) }
	type rowKey struct {
		issue, pr string
		beforePR  bool
	}
	grouped := newOrdered[rowKey, *spendRow]()
	for _, run := range runs {
		key := rowKey{issue: safe(run.issue), beforePR: run.pr == nil}
		if run.pr != nil {
			key.pr = safe(run.pr)
		}
		row, ok := grouped.get(key)
		if !ok {
			row = &spendRow{issue: key.issue, pr: key.pr, beforePR: key.beforePR, tokens: IntNumber(0), models: newOrdered[string, []any]()}
			grouped.set(key, row)
		}
		row.runs = append(row.runs, run)
		if run.tokens == nil {
			row.unrecorded++
		} else {
			row.tokens = row.tokens.plus(*run.tokens)
		}
		role := roleAbbrev(safe(run.role))
		models, _ := row.models.get(role)
		row.models.set(role, append(models, run.model))
	}
	var rows []*spendRow
	for _, e := range grouped.entries() {
		rows = append(rows, e.value)
	}
	// Issue ascending, its PR rows in PR order, its pre-PR row last.
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if c := compareIDs(a.issue, b.issue); c != 0 {
			return c < 0
		}
		if a.issue != b.issue {
			return a.issue < b.issue
		}
		if a.beforePR != b.beforePR {
			return b.beforePR
		}
		if c := compareIDs(a.pr, b.pr); c != 0 {
			return c < 0
		}
		return a.pr < b.pr
	})

	perIssue := newOrdered[string, Number]()
	grand, grandUnrecorded := IntNumber(0), 0
	for _, row := range rows {
		sum, ok := perIssue.get(row.issue)
		if !ok {
			sum = IntNumber(0)
		}
		perIssue.set(row.issue, sum.plus(row.tokens))
		grand = grand.plus(row.tokens)
		grandUnrecorded += row.unrecorded
	}

	pools := poolsLine(runs)
	limit := 14
	if pools != "" {
		limit = 13
	}
	shown, folded := foldRows(rows, limit)

	table := [][]string{{"issue", "PR", "tokens", "cache write", "cache read", "unrecorded", "stage models"}}
	for _, row := range shown {
		read, write, missing := cacheOf(row.runs)
		table = append(table, []string{"#" + row.issue, row.name(), fmtNum(row.tokens),
			fmtCacheCell(write, missing, len(row.runs)), fmtCacheCell(read, missing, len(row.runs)),
			strconv.Itoa(row.unrecorded), stageModels(row.models)})
	}
	widths := make([]int, 6)
	for _, line := range table {
		for i := range widths {
			widths[i] = max(widths[i], utf8.RuneCountInString(line[i]))
		}
	}
	lines := []string{"Token spend — run summary"}
	for _, line := range table {
		var b strings.Builder
		for i, width := range widths {
			b.WriteString(line[i] + strings.Repeat(" ", width-utf8.RuneCountInString(line[i])+2))
		}
		lines = append(lines, strings.TrimRightFunc(b.String()+line[6], isSpace))
	}
	if folded != "" {
		lines = append(lines, folded)
	}

	var inPR []*spendRow
	for _, row := range rows {
		if !row.beforePR {
			inPR = append(inPR, row)
		}
	}
	sort.SliceStable(inPR, func(i, j int) bool { return inPR[i].tokens.cmp(inPR[j].tokens) > 0 })
	top := make([]string, 0, 3)
	for _, row := range inPR[:min(len(inPR), 3)] {
		top = append(top, "#"+row.pr+" "+fmtNum(row.tokens))
	}
	if len(top) == 0 {
		top = append(top, "none")
	}
	lines = append(lines, "Top PRs: "+strings.Join(top, ", "))
	var each []string
	for _, e := range perIssue.entries() {
		each = append(each, "#"+e.key+" "+fmtNum(e.value))
	}
	lines = append(lines, "Per issue: "+strings.Join(each, ", "))
	total := "Total: " + fmtNum(grand)
	if grandUnrecorded > 0 {
		total += fmt.Sprintf(" (+%d unrecorded)", grandUnrecorded)
	}
	read, write, missing := cacheOf(runs)
	lines = append(lines, total+" (cache reads not included) · "+fmtCache(read, write, missing, false))
	if pools != "" {
		lines = append(lines, pools)
	}
	lines = append(lines, scoreLines(report.grades)...)
	lines = append(lines, session.line())
	return strings.Join(lines, "\n") + "\n"
}

// foldRows keeps the largest rows, in their place, and folds the rest into one
// line.
func foldRows(rows []*spendRow, limit int) ([]*spendRow, string) {
	if len(rows) <= limit {
		return rows, ""
	}
	bySize := append([]*spendRow{}, rows...)
	sort.SliceStable(bySize, func(i, j int) bool { return bySize[i].tokens.cmp(bySize[j].tokens) > 0 })
	keep := map[*spendRow]bool{}
	for _, row := range bySize[:limit-1] {
		keep[row] = true
	}
	var shown []*spendRow
	tokens, unrecorded := IntNumber(0), 0
	for _, row := range rows {
		if keep[row] {
			shown = append(shown, row)
			continue
		}
		tokens = tokens.plus(row.tokens)
		unrecorded += row.unrecorded
	}
	folded := fmt.Sprintf("+%d more rows: %s", len(rows)-len(shown), fmtNum(tokens))
	if unrecorded > 0 {
		folded += fmt.Sprintf(" (+%d unrecorded)", unrecorded)
	}
	return shown, folded
}

// stageModels is one cell: each stage and the models it ran with, past eight
// stages "+K more".
func stageModels(models *orderedMap[string, []any]) string {
	var parts []string
	for _, e := range models.entries() {
		parts = append(parts, e.key+" "+modelSummary(e.value))
	}
	if len(parts) > 8 {
		parts = append(parts[:8:8], fmt.Sprintf("+%d more", len(parts)-8))
	}
	return strings.Join(parts, " · ")
}

// scoreLines is the mean judge score per stage profile.
func scoreLines(grades []grade) []string {
	type mean struct {
		sum float64
		n   int
	}
	per := map[string]mean{}
	for _, g := range grades {
		m := per[g.profile]
		per[g.profile] = mean{m.sum + g.score.Float64(), m.n + 1}
	}
	var lines []string
	for _, profile := range sortedKeys(per) {
		m := per[profile]
		lines = append(lines, fmt.Sprintf("Scores: %s avg=%.2f n=%d", profile, m.sum/float64(m.n), m.n))
	}
	return lines
}

// cost is `pipeline-events.sh cost`.
func (c *cli) cost(args []string) int {
	var issue, pr string
	var issues []string
	var asJSON, asLine, asMarkdown, asSummary bool
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; arg {
		case "--issue", "--pr":
			if i+1 >= len(args) {
				return c.eventsUsageError("%s needs a value", arg)
			}
			i++
			if !isDigits(args[i]) {
				return c.eventsUsageError("%s must be digits only", arg)
			}
			if arg == "--pr" {
				pr = args[i]
			} else {
				issue = args[i]
				issues = append(issues, issue)
			}
		case "--json":
			asJSON = true
		case "--line":
			asLine = true
		case "--markdown":
			asMarkdown = true
		case "--summary":
			asSummary = true
		}
	}
	if (asLine && asMarkdown) || (asLine && asSummary) || (asMarkdown && asSummary) {
		return c.eventsUsageError("--line, --markdown and --summary are exclusive")
	}
	switch {
	case asLine && issue == "":
		return c.eventsUsageError("--line needs --issue")
	case asMarkdown && issue == "":
		return c.eventsUsageError("--markdown needs --issue")
	case asSummary && issue == "":
		return c.eventsUsageError("--summary needs at least one --issue")
	}
	// No log prints nothing; only the run report still says so.
	if c.Log.Missing && !asSummary {
		return 0
	}
	guard := ""
	if (asLine || asMarkdown) && c.Budget != nil {
		guard = c.Budget(issue)
	}
	switch {
	case asLine:
		if line := CostLine(c.Log, issue, pr, guard); line != "" {
			c.printf("%s\n", line)
		}
	case asMarkdown:
		c.printf("%s", CostMarkdown(c.Log, MarkdownOptions{Issue: issue, PR: pr, Header: c.Header, Budget: guard, WarnAt: c.WarnAt}))
	case asSummary:
		c.printf("%s", CostSummary(c.Log, issues, c.Session))
	default:
		report := Cost(c.Log, CostFilter{Issue: issue, PR: pr})
		if asJSON {
			c.printf("%s\n", report.JSON())
		} else {
			c.printf("%s", report.Table())
		}
	}
	c.skippedNote(c.Log.Skipped)
	return 0
}

// WorktreeResult is what the caller's worktree sweep and listing answered. The
// sweep deletes worktrees, so it is never made here.
type WorktreeResult struct {
	// PRsUnlisted says that the open PRs could not be read, so nothing was
	// swept.
	PRsUnlisted bool
	SweepFailed bool
	// Sweep is the last `talos:worktree-sweep ` line, Warning the first
	// `pipeline-worktree: WARNING:` line of the listing.
	Sweep   string
	Warning string
	// NotifyFailed says that relaying the warning failed.
	NotifyFailed bool
}

// summary is `talos.sh summary [<issue-id>...]`.
func (c *cli) summary(args []string) int {
	for _, id := range args {
		if !isDigits(id) {
			return c.stop("usage", 2)
		}
	}
	pairs := pairList{{"summary", "done"}}
	if w := c.Worktrees; w == nil {
		c.errorf("talos: summary: no worktree sweep was made\n")
	} else {
		switch {
		case w.PRsUnlisted:
			pairs = append(pairs, pair{"warn", "reason=prs-unlisted"})
		case w.SweepFailed:
			pairs = append(pairs, pair{"warn", "reason=worktree-sweep-failed"})
		case w.Sweep != "":
			pairs = append(pairs, pair{"worktree_sweep", w.Sweep})
		}
		if w.Warning != "" {
			pairs = append(pairs, pair{"worktree_warning", w.Warning})
			if w.NotifyFailed {
				pairs = append(pairs, pair{"warn", "reason=notify-failed"})
			}
		}
	}
	if len(args) > 0 {
		report := strings.TrimRight(CostSummary(c.Log, args, c.Session), "\n")
		for _, line := range strings.Split(report, "\n") {
			pairs = append(pairs, pair{"cost", line})
		}
		if c.Log.Skipped > 0 {
			c.errorf("%s", pairList{{"note", fmt.Sprintf("summary=cost msg=pipeline-events: skipped %d malformed line(s)", c.Log.Skipped)}}.render())
		}
	}
	c.printf("%s", pairs.render())
	return 0
}

type pair struct{ key, value string }

// pairList is what a talos.sh verb collected: printed one line per pair, as
// key=value, or `key value` for stop, warn, note and wait.
type pairList []pair

const pairCap = 8192

func (p pairList) render() string {
	var lines, cut []string
	for _, kv := range p {
		value, closing := kv.value, ""
		if short := firstRunes(value, pairCap); len(short) < len(value) {
			value, closing = short, "[truncated]"
			cut = append(cut, "warn reason=value-truncated key="+kv.key)
		}
		join := "="
		if contains([]string{"stop", "warn", "note", "wait"}, kv.key) {
			join = " "
		}
		// A real "[truncated]" must not look like the cut marker.
		escaped := strings.ReplaceAll(escapeControls(value), "[truncated]", `\x5btruncated]`)
		lines = append(lines, kv.key+join+escaped+closing)
	}
	return strings.Join(append(lines, cut...), "\n") + "\n"
}

// escapeControls spells out what a terminal or a reader could be misled by:
// control characters, bidi overrides, invisible characters and broken bytes.
func escapeControls(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case r == '\\':
			b.WriteString(`\\`)
		case r < 32 || (r >= 0x7f && r <= 0x9f):
			fmt.Fprintf(&b, `\x%02x`, r)
		case (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) || (r >= 0x200b && r <= 0x200f) ||
			r == 0x061c || r == 0x2060 || r == 0x00ad || r == 0x2028 || r == 0x2029 || r == 0xfeff:
			fmt.Fprintf(&b, `\u%04x`, r)
		case r >= 0xe0000 && r <= 0xe007f:
			fmt.Fprintf(&b, `\U%08x`, r)
		default:
			b.WriteRune(r)
		}
		i += size
	}
	return b.String()
}

// ── the scoreboard ───────────────────────────────────────────────────────────

// ScoreboardOptions scope the scoreboard. Since is a YYYY-MM-DD date.
type ScoreboardOptions struct {
	Since string
	Repo  string
	// Commits and Regresses answer the two provider reads. A failed or absent
	// read leaves its column unknown, never zero.
	Commits   func(since string) ([]Commit, error)
	Regresses func(since string) ([]Regression, error)
}

// ScoreRow is one repository in one ISO week.
type ScoreRow struct {
	Repo      string
	Week      string
	Merged    int
	HandsFree int
	FixRounds int
	// Tokens sums the merged PRs' recorded tokens; TokensUnrecorded counts the
	// merged PRs with none.
	Tokens           Number
	TokensUnrecorded int
	RunEnds          map[string]int
	FindingOutcomes  map[string]map[string]int
	// Reverts and FixForwards are nil when their read failed.
	Reverts     *int
	FixForwards *int
}

// ScoreboardReport is the log per repository and ISO week.
type ScoreboardReport struct {
	Rows []ScoreRow
	// Notes name the provider reads that failed.
	Notes []string
}

var errNotSupplied = fmt.Errorf("not supplied")

// Scoreboard summarises merged runs, fix rounds, tokens, run ends and finding
// outcomes. Only the rows are filtered: the lookups behind them read the whole
// log.
func Scoreboard(log Log, opts ScoreboardOptions) (*ScoreboardReport, error) {
	var since time.Time
	if opts.Since != "" {
		day, ok := parseDay(opts.Since)
		if !ok {
			return nil, fmt.Errorf("analytics: %q is no YYYY-MM-DD date", opts.Since)
		}
		since = day
	}
	issueRepo, handNoted := map[string]string{}, map[string]bool{}
	type sum struct {
		tokens   Number
		recorded bool
	}
	prTokens := map[string]sum{}
	for _, rec := range log.Events {
		issue, hasIssue := textKey(rec["issue"])
		if hasIssue {
			if repo := field(rec, "repo"); repo != "" && issueRepo[issue] == "" {
				issueRepo[issue] = repo
			}
			if field(rec, "event") == "hand_note" {
				handNoted[issue] = true
			}
		}
		if pr, ok := textKey(rec["pr"]); ok && field(rec, "role") != "orchestrator" {
			acc, seen := prTokens[pr]
			if !seen {
				acc.tokens = IntNumber(0)
			}
			if tokens := figureOf(rec["tokens"]); tokens != nil {
				acc = sum{acc.tokens.plus(*tokens), true}
			}
			prTokens[pr] = acc
		}
	}
	repoOf := func(rec Event) string {
		if repo := field(rec, "repo"); repo != "" {
			return repo
		}
		if issue, ok := textKey(rec["issue"]); ok && issueRepo[issue] != "" {
			return issueRepo[issue]
		}
		return "-"
	}

	rows := map[[2]string]*ScoreRow{}
	rowAt := func(repo string, day time.Time) *ScoreRow {
		key := [2]string{repo, weekOf(day)}
		row := rows[key]
		if row == nil {
			row = &ScoreRow{Repo: repo, Week: key[1], Tokens: IntNumber(0), RunEnds: map[string]int{},
				FindingOutcomes: map[string]map[string]int{}, Reverts: new(int), FixForwards: new(int)}
			rows[key] = row
		}
		return row
	}
	// rowFor is the row an event counts in, nil when the filters or its ts drop
	// it. Asking makes the row, as it does for a merge that repeats another.
	rowFor := func(rec Event) *ScoreRow {
		day, ok := dayOf(rec)
		if !ok || day.Before(since) {
			return nil
		}
		repo := repoOf(rec)
		if opts.Repo != "" && repo != opts.Repo {
			return nil
		}
		return rowAt(repo, day)
	}

	developers := developerRuns(log.Events)
	for _, run := range mergedRuns(log.Events, func(rec Event) bool { return rowFor(rec) != nil }) {
		row := rowFor(run.rec)
		row.Merged++
		if !run.hasIssue || !handNoted[run.issue] {
			row.HandsFree++
		}
		row.FixRounds += fixRounds(developers, run.pr)
		if acc := prTokens[run.pr]; acc.recorded {
			row.Tokens = row.Tokens.plus(acc.tokens)
		} else {
			row.TokensUnrecorded++
		}
	}
	for _, rec := range log.Events {
		if field(rec, "event") == "run_end" {
			if row := rowFor(rec); row != nil {
				row.RunEnds[label(rec["reason"])]++
			}
		}
	}
	for _, rec := range findingViews(log.Events) {
		if row := rowFor(rec); row != nil {
			stage := label(rec["stage"])
			if row.FindingOutcomes[stage] == nil {
				row.FindingOutcomes[stage] = map[string]int{}
			}
			row.FindingOutcomes[stage][label(findingState(rec))]++
		}
	}

	report := &ScoreboardReport{}
	mergedRepo, known := map[string]string{}, map[string]bool{}
	oldest := ""
	for _, rec := range log.Events {
		pr, ok := textKey(rec["pr"])
		if !ok || field(rec, "event") != "merged" || field(rec, "role") != "orchestrator" {
			continue
		}
		if !known[pr] {
			known[pr], mergedRepo[pr] = true, repoOf(rec)
		}
		if day, ok := dayOf(rec); ok {
			if d := day.Format(dayLayout); oldest == "" || d < oldest {
				oldest = d
			}
		}
	}
	var unknownReverts, unknownForwards bool
	// A log with no merged event reads nothing, and both columns are 0.
	if len(known) > 0 {
		from := opts.Since
		if from == "" {
			from = oldest
		}
		countInto := func(first map[string]time.Time, column func(*ScoreRow) *int) {
			for pr, day := range first {
				if (opts.Repo != "" && mergedRepo[pr] != opts.Repo) || day.Before(since) {
					continue
				}
				*column(rowAt(mergedRepo[pr], day))++
			}
		}
		if commits, err := readCommits(opts.Commits, from); err != nil {
			unknownReverts = true
			report.Notes = append(report.Notes, fmt.Sprintf("list-default-commits failed (%v); that column is unknown", err))
		} else {
			countInto(reverted(commits, known), func(r *ScoreRow) *int { return r.Reverts })
		}
		if regresses, err := readRegresses(opts.Regresses, from); err != nil {
			unknownForwards = true
			report.Notes = append(report.Notes, fmt.Sprintf("list-regresses failed (%v); that column is unknown", err))
		} else {
			countInto(fixedForward(regresses, known), func(r *ScoreRow) *int { return r.FixForwards })
		}
	}
	for _, row := range rows {
		if unknownReverts {
			row.Reverts = nil
		}
		if unknownForwards {
			row.FixForwards = nil
		}
		report.Rows = append(report.Rows, *row)
	}
	sort.Slice(report.Rows, func(i, j int) bool {
		a, b := report.Rows[i], report.Rows[j]
		if a.Repo != b.Repo {
			return a.Repo < b.Repo
		}
		return a.Week < b.Week
	})
	return report, nil
}

func readCommits(read func(string) ([]Commit, error), since string) ([]Commit, error) {
	if read == nil {
		return nil, errNotSupplied
	}
	return read(since)
}

func readRegresses(read func(string) ([]Regression, error), since string) ([]Regression, error) {
	if read == nil {
		return nil, errNotSupplied
	}
	return read(since)
}

func counts(m map[string]int) object {
	out := object{}
	for _, name := range sortedKeys(m) {
		out = append(out, member{name, m[name]})
	}
	return out
}

// JSON is the `scoreboard --json` object.
func (r *ScoreboardReport) JSON() string {
	rows := make([]any, len(r.Rows))
	for i, row := range r.Rows {
		findings := object{}
		for _, stage := range sortedKeys(row.FindingOutcomes) {
			findings = append(findings, member{stage, counts(row.FindingOutcomes[stage])})
		}
		rows[i] = object{{"repo", row.Repo}, {"week", row.Week}, {"merged", row.Merged}, {"hands_free", row.HandsFree},
			{"fix_rounds", row.FixRounds}, {"tokens", row.Tokens}, {"tokens_unrecorded", row.TokensUnrecorded},
			{"run_ends", counts(row.RunEnds)}, {"finding_outcomes", findings},
			{"reverts", row.Reverts}, {"fix_forwards", row.FixForwards}}
	}
	return dumps(object{{"rows", rows}}, false)
}

// Table is the tab-separated scoreboard, header first.
func (r *ScoreboardReport) Table() string {
	// A log value never breaks the table: control characters read as spaces.
	cell := func(s string) string {
		return strings.Map(func(c rune) rune {
			if c < 32 || c == 127 {
				return ' '
			}
			return c
		}, s)
	}
	list := func(items []string) string {
		if len(items) == 0 {
			return "-"
		}
		return strings.Join(items, ",")
	}
	known := func(n *int) string {
		if n == nil {
			return "?"
		}
		return strconv.Itoa(*n)
	}
	lines := []string{strings.Join([]string{"repo", "week", "merged", "hands_free", "fix_rounds_per_pr", "tokens_per_pr",
		"run_ends", "finding_outcomes", "reverts", "fix_forwards"}, "\t")}
	for _, row := range r.Rows {
		fix, tokens := "-", "-"
		if n := float64(row.Merged); n > 0 {
			fix = fmt.Sprintf("%.1f", float64(row.FixRounds)/n)
			tokens = FloatNumber(row.Tokens.Float64()/n + 0.5).truncate().String()
		}
		var ends, findings []string
		for _, reason := range sortedKeys(row.RunEnds) {
			ends = append(ends, fmt.Sprintf("%s:%d", reason, row.RunEnds[reason]))
		}
		for _, stage := range sortedKeys(row.FindingOutcomes) {
			for _, outcome := range sortedKeys(row.FindingOutcomes[stage]) {
				findings = append(findings, fmt.Sprintf("%s/%s:%d", stage, outcome, row.FindingOutcomes[stage][outcome]))
			}
		}
		lines = append(lines, strings.Join([]string{cell(row.Repo), row.Week, strconv.Itoa(row.Merged), strconv.Itoa(row.HandsFree),
			fix, tokens, cell(list(ends)), cell(list(findings)), known(row.Reverts), known(row.FixForwards)}, "\t"))
	}
	return strings.Join(lines, "\n") + "\n"
}

// scoreboard is `pipeline-events.sh scoreboard`.
func (c *cli) scoreboard(args []string) int {
	opts := ScoreboardOptions{Commits: c.Commits, Regresses: c.Regresses}
	asJSON := false
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; arg {
		case "--repo", "--since":
			if i+1 >= len(args) {
				return c.eventsUsageError("%s needs a value", arg)
			}
			i++
			if arg == "--repo" {
				opts.Repo = args[i]
				continue
			}
			if _, ok := parseDay(args[i]); !ok {
				return c.eventsUsageError("%s must be a YYYY-MM-DD date", arg)
			}
			opts.Since = args[i]
		case "--json":
			asJSON = true
		}
	}
	report, err := Scoreboard(c.Log, opts)
	if err != nil {
		return c.eventsUsageError("%v", err)
	}
	for _, note := range report.Notes {
		c.errorf("pipeline-events: scoreboard: %s\n", note)
	}
	if asJSON {
		c.printf("%s\n", report.JSON())
	} else {
		c.printf("%s", report.Table())
	}
	c.skippedNote(c.Log.Skipped)
	return 0
}

// ── evidence prune --dry-run ─────────────────────────────────────────────────

// EvidenceBranch is what the provider said of the talos-evidence branch.
type EvidenceBranch struct {
	// Missing says that there is no such branch.
	Missing bool
	// Refused says that the listing was refused by Provider, with the HTTP
	// Status ("" for no answer) and its Message.
	Refused  bool
	Provider string
	Status   string
	Message  string
	// Paths is every path on the branch.
	Paths []string
	// States is merged, closed or open per PR; a PR that is absent could not
	// be read and keeps its folder.
	States map[int64]string
	// Newest is the ISO date of the newest commit that touched the PR's
	// folder; an absent or unreadable one keeps the folder.
	Newest map[int64]string
}

// EvidenceFolder is one selected pr-<n>/ folder and why it goes: merged,
// closed or older.
type EvidenceFolder struct {
	PR     int64
	Reason string
}

var (
	evidencePath = regexp.MustCompile(`^pr-([0-9]+)/.`)
	pruneDays    = regexp.MustCompile(`^[1-9][0-9]{0,8}$`)
	fraction     = regexp.MustCompile(`\.([0-9]+)`)
)

// SelectEvidence picks the folders of finished PRs: any merged or closed one
// with finished set, and with days above 0 one whose newest evidence is more
// than that many days old. An open PR is never selected.
func SelectEvidence(branch EvidenceBranch, finished bool, days int64, now time.Time) []EvidenceFolder {
	seen := map[int64]bool{}
	var folders []int64
	for _, path := range branch.Paths {
		if m := evidencePath.FindStringSubmatch(path); m != nil {
			if n, err := strconv.ParseInt(m[1], 10, 64); err == nil && !seen[n] {
				seen[n] = true
				folders = append(folders, n)
			}
		}
	}
	sort.Slice(folders, func(i, j int) bool { return folders[i] < folders[j] })
	var out []EvidenceFolder
	for _, n := range folders {
		state := branch.States[n]
		if state != "merged" && state != "closed" {
			continue
		}
		switch {
		case finished:
			out = append(out, EvidenceFolder{n, state})
		case days > 0 && olderThan(branch.Newest[n], days, now):
			out = append(out, EvidenceFolder{n, "older"})
		}
	}
	return out
}

func olderThan(date string, days int64, now time.Time) bool {
	date = fraction.ReplaceAllStringFunc(trimSpace(date), func(s string) string { return "." + (s[1:] + "000000")[:6] })
	at, _, ok := parseInstant(date)
	if !ok {
		return false
	}
	seconds, limit := now.Unix()-at.Unix(), days*86400
	return seconds > limit || (seconds == limit && now.Nanosecond()/1000 > at.Nanosecond()/1000)
}

// evidence is `talos.sh evidence prune`. Only the selection is made here: a
// call that would delete refuses.
func (c *cli) evidence(args []string) int {
	if len(args) == 0 || args[0] != "prune" {
		return c.stop("usage", 2)
	}
	const usage = "Usage: evidence-prune [--merged] [--older-than <days>] [--list]"
	args = args[1:]
	finished, list, days := false, false, ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--merged":
			finished = true
		case "--list", "--dry-run":
			list = true
		case "--older-than":
			i++
			days = ""
			if i < len(args) {
				days = args[i]
			}
			if !pruneDays.MatchString(days) {
				c.errorf("pipeline-vcs: evidence-prune: --older-than needs a positive whole number of days (got '%s'); %s\n", days, usage)
				return 2
			}
		default:
			c.errorf("pipeline-vcs: evidence-prune: unknown argument '%s'; %s\n", args[i], usage)
			return 2
		}
	}
	if !finished && days == "" {
		c.errorf("pipeline-vcs: evidence-prune: give --merged, --older-than <days> or both; %s\n", usage)
		return 2
	}
	branch := c.Evidence
	switch {
	case branch == nil:
		c.errorf("evidence-prune: the evidence branch was not supplied\n")
		return 1
	case branch.Refused:
		status := branch.Status
		if status == "" {
			status = "no response"
		}
		message := strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, branch.Message)
		c.errorf("evidence-prune: %s refused (%s): %s\n", branch.Provider, status, firstRunes(message, 300))
		return 1
	case branch.Missing:
		c.printf("evidence-prune: no talos-evidence branch\n")
		return 0
	}
	older, _ := strconv.ParseInt(days, 10, 64)
	selected := SelectEvidence(*branch, finished, older, c.Now)
	if len(selected) == 0 {
		c.printf("evidence-prune: nothing to prune\n")
		return 0
	}
	if !list {
		c.errorf("evidence-prune: deleting evidence is not supported here; use --dry-run\n")
		return 1
	}
	for _, f := range selected {
		c.printf("would-prune pr=%d reason=%s\n", f.PR, f.Reason)
	}
	return 0
}

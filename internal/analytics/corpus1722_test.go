package analytics

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/review"
)

// AC37 (offline part): a matched before/after replay of one synthetic labeled
// corpus through the real review code (Outcomes, ReadHistory, Brief, Restated)
// and the real quality report (Quality). Nothing here is customer data and no
// number is measured from a live run: token counts are fixture values.
//
// Corpus (PR 12 of issue 10, heads H1 then H2) and two clean controls:
// D1 critical timer race, found on H1 by reviewer, security AND adversarial;
// D2 size limit by bytes, found on H1 by reviewer;
// D3 introduced by the fix, first seen on H2 (reviewer);
// D4 newly in scope, first seen on H2 (security);
// PR 13 and 14: changes with no defect.
//
// Before arm: findings carry no cause/fix/test tags and no Origin lines.
// After arm: the same findings carry the tags and the Origin lines.

const (
	corpusRepo = "acme/widget"
	h1         = "1111111111111111111111111111111111111111"
	h2         = "2222222222222222222222222222222222222222"
)

type seeded struct{ id, severity, cause, fix, test string }

var corpus = map[string]seeded{
	"D1": {"D1", "critical", "timer-race", "lock-timer", "race-test"},
	"D2": {"D2", "important", "byte-limit", "check-bytes", "bytes-test"},
	"D3": {"D3", "important", "fix-regress", "undo-regress", "regress-test"},
	"D4": {"D4", "important", "scope-grow", "cover-scope", "scope-test"},
	"D5": {"D5", "important", "late-miss", "fix-late", "late-test"},
}

// siteOf names the seeded defect each fixture site reports.
var siteOf = map[string]string{
	"a.go:10": "D1", "b.go:20": "D1", "c.go:30": "D1", "a.go:40": "D2", "a.go:12": "D3", "d.go:7": "D4", "e.go:5": "D5",
}

// labelBySite maps the site digest a finding row carries back to the seeded
// defect, by asking the product for the digest of each fixture site alone. A
// row is then labeled by its content, never by its place in a list.
func labelBySite(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for site, id := range siteOf {
		rows := review.Outcomes(review.OutcomeInput{Repo: corpusRepo, Issue: 10, PR: 12, Role: "reviewer", Head: h1,
			Lines: []string{corpusLine(false, id, site)}, Now: time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC),
			History: review.History{Complete: true}})
		if len(rows) != 1 || rows[0].Site == "" {
			t.Fatalf("probe of %s: %+v", site, rows)
		}
		out[rows[0].Site] = id
	}
	return out
}

func corpusLine(arm bool, id, site string) string {
	d := corpus[id]
	line := "- [Important] " + site + " — " + id + " " + d.severity + " seeded defect"
	if arm {
		line += " [cause=" + d.cause + "; fix=" + d.fix + "; test=" + d.test + "]"
	}
	return line
}

// judgment is one role's final message at one head.
type judgment struct {
	role, head string
	lines      []string
}

type armResult struct {
	events     []Event
	rows       []review.FindingOutcome
	labels     []string
	h1Batch    string
	h2Batch    string
	briefTasks []int
	briefBytes []int
	reReview   int
}

func frame(role, body string) string {
	token := strings.Repeat("a", 24)
	return role + " findings:\nBEGIN_DATA_" + token + "\n" + body + "\nEND_DATA_" + token + "\n"
}

func countTasks(brief string) int {
	n := 0
	for _, line := range strings.Split(brief, "\n") {
		if strings.HasPrefix(line, "Task ") {
			n++
		}
	}
	return n
}

func asEvent(t *testing.T, line string) Event {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(line))
	dec.UseNumber()
	var ev Event
	if err := dec.Decode(&ev); err != nil {
		t.Fatal(err)
	}
	return ev
}

func runArm(t *testing.T, tagged bool) armResult {
	t.Helper()
	base := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	r := armResult{}
	var log []string
	step := 0
	idBySite := labelBySite(t)
	judge := func(j judgment) {
		step++
		persisted := strings.Join(log, "\n") + "\n"
		hist := review.ReadHistory(strings.NewReader(persisted), corpusRepo, 10, 12)
		now := base.Add(time.Duration(step) * time.Minute)
		rows := review.Outcomes(review.OutcomeInput{Repo: corpusRepo, Issue: 10, PR: 12, Role: j.role, Head: j.head,
			Lines: j.lines, Now: now, History: hist})
		// A row is labeled by its content: the site it carries names the finding.
		for _, row := range rows {
			label := idBySite[row.Site]
			if label == "" {
				t.Fatalf("row at %s %s has no labeled site %q: %+v", j.role, j.head, row.Site, row)
			}
			r.labels = append(r.labels, label)
			log = append(log, row.Line())
			r.rows = append(r.rows, row)
			r.events = append(r.events, asEvent(t, row.Line()))
		}
	}
	origin := func(id, kind, site string) string {
		if !tagged {
			return ""
		}
		return "Origin " + corpus[id].cause + " " + kind + " " + h1 + " " + site + " seen"
	}
	resolved := ""
	if tagged {
		resolved = "Resolved " + corpus["D1"].cause + " fixed " + h1 + " a.go:10 the lock holds"
	}

	// First head: three roles, one root cause.
	first := []judgment{
		{"reviewer", h1, []string{corpusLine(tagged, "D1", "a.go:10"), corpusLine(tagged, "D2", "a.go:40")}},
		{"security", h1, []string{corpusLine(tagged, "D1", "b.go:20")}},
		{"adversarial", h1, []string{corpusLine(tagged, "D1", "c.go:30")}},
	}
	for _, j := range first {
		judge(j)
	}
	// Second head: the fix introduced D3, the change grew D4; D1 is resolved by
	// the reviewer; D2 is simply not restated (a missing line proves nothing).
	second := []judgment{
		{"reviewer", h2, nonEmpty(corpusLine(tagged, "D3", "a.go:12"), origin("D3", "introduced-by-fix", "a.go:12"), resolved)},
		{"security", h2, nonEmpty(corpusLine(tagged, "D4", "d.go:7"), origin("D4", "newly-in-scope", "d.go:7"))},
	}
	for _, j := range second {
		judge(j)
	}

	// Developer briefs: the reports of a head as the developer's prior summary.
	var b1, b2 strings.Builder
	for _, j := range first {
		b1.WriteString(frame(j.role, strings.Join(j.lines, "\n")))
	}
	for _, j := range second {
		b2.WriteString(frame(j.role, strings.Join(j.lines, "\n")))
	}
	r.h1Batch, r.h2Batch = b1.String(), b2.String()
	for _, batch := range []string{r.h1Batch, r.h2Batch} {
		brief := review.Brief(batch, false)
		r.briefTasks = append(r.briefTasks, countTasks(brief))
		r.briefBytes = append(r.briefBytes, len(brief))
		for id := range corpus {
			if strings.Contains(batch, id+" ") && !strings.Contains(brief, id+" ") {
				t.Errorf("tagged=%v: brief lost the report of %s", tagged, id)
			}
		}
	}

	// Re-review input: what the reviewer's re-review restates of the earlier
	// reports. The H1 report repeats each finding as a `Blocked by:` line (the
	// legacy shape); only a trusted, readable report is shortened.
	body := strings.Join(first[0].lines, "\n")
	for _, line := range first[0].lines {
		body += "\nBlocked by: " + line
	}
	for _, trusted := range []bool{false, true} {
		previous, _ := review.Restated([]string{body}, []review.Review{{Head: h1, Body: body}}, trusted)
		size := 0
		for _, p := range previous {
			size += len(p)
		}
		if trusted == tagged { // the legacy arm restates as untrusted data
			r.reReview = size
		}
	}
	return r
}

func nonEmpty(lines ...string) []string {
	var out []string
	for _, l := range lines {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

type tokenFixture struct {
	role, head string
	pr, issue  int
	tokens     any
}

// armLog is the log of one arm: its finding rows, merges, developer runs and
// launch receipts. extra is the first-pass cost the after arm adds per review.
func armLog(res armResult, extra int, controls []Event) Log {
	ts := func(m int) string {
		return time.Date(2026, 12, 2, 10, m, 0, 0, time.UTC).Format("2006-01-02T15:04:05Z")
	}
	var events []Event
	merged := func(issue, pr, m int) {
		events = append(events, Event{"event": "merged", "role": "orchestrator", "repo": corpusRepo, "issue": issue, "pr": pr, "ts": ts(m)})
	}
	events = append(events, res.events...)
	events = append(events, controls...)
	merged(10, 12, 30)
	merged(11, 13, 31)
	merged(12, 14, 32)
	for minute := 1; minute <= 2; minute++ {
		events = append(events, Event{"event": "developer", "role": "developer", "repo": corpusRepo, "issue": 10, "pr": 12, "ts": ts(minute), "tokens": 200})
	}
	n := 0
	launch := func(f tokenFixture) {
		n++
		minute, dispatch := 10+n, "1-"+string(rune('0'+n))
		events = append(events, Event{"event": "stage_complete", "role": f.role, "repo": corpusRepo, "issue": f.issue, "pr": f.pr,
			"ts": ts(minute), "run_id": "run-1722", "dispatch_id": dispatch,
			"attempt_index": 1, "verdict": "PASS", "tokens": f.tokens, "duration_s": 5})
	}
	// First-pass launches carry the after arm's extra evidence cost.
	firstPass, control := 100+extra, 50+extra
	for _, role := range []string{"reviewer", "security", "adversarial"} {
		launch(tokenFixture{role, h1, 12, 10, firstPass})
	}
	launch(tokenFixture{"reviewer", h2, 12, 10, 60})
	launch(tokenFixture{"security", h2, 12, 10, nil}) // usage never reported
	launch(tokenFixture{"reviewer", "", 13, 11, control})
	launch(tokenFixture{"reviewer", "", 14, 12, control})
	return Log{Events: events}
}

func controlEvents(t *testing.T, tagged bool) []Event {
	t.Helper()
	var out []Event
	for i, pr := range []int{13, 14} {
		issue, minute := 11+i, 30+i
		rows := review.Outcomes(review.OutcomeInput{Repo: corpusRepo, Issue: issue, PR: pr, Role: "reviewer", Head: h1,
			Lines: []string{"APPROVED: nothing to report"}, Now: time.Date(2026, 12, 2, 9, minute, 0, 0, time.UTC),
			History: review.History{Complete: true}})
		if len(rows) != 1 || rows[0].Outcome != "reviewed" {
			t.Fatalf("control PR %d: %+v", pr, rows)
		}
		out = append(out, asEvent(t, rows[0].Line()))
	}
	return out
}

func quality(t *testing.T, log Log) *QualityReport {
	t.Helper()
	r, _, _ := Quality(log, corpusRepo, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC))
	return r
}

func TestBeforeAfterReplayCorpus1722(t *testing.T) {
	before, after := runArm(t, false), runArm(t, true)
	const extra = 20 // the after arm's added first-pass evidence, per review launch (fixture)
	qb := quality(t, armLog(before, 0, controlEvents(t, false)))
	qa := quality(t, armLog(after, extra, controlEvents(t, true)))
	cb, ca := qb.Convergence, qa.Convergence

	// 1. No confirmed seeded defect is lost, in either arm: every labeled defect
	// reaches the developer's brief and has a finding row at its head.
	for name, res := range map[string]armResult{"before": before, "after": after} {
		seen := map[string]bool{}
		for _, row := range res.rows {
			if row.Discovery != "" {
				seen[row.Head] = true
			}
		}
		if !seen[h1] || !seen[h2] {
			t.Errorf("%s: no finding rows at a head: %v", name, seen)
		}
		// Every seeded defect has a row, found by content, at the head it was
		// first reported on.
		first := map[string]string{}
		for i, row := range res.rows {
			if res.labels[i] != "" && first[res.labels[i]] == "" {
				first[res.labels[i]] = row.Head
			}
		}
		want := map[string]string{"D1": h1, "D2": h1, "D3": h2, "D4": h2}
		if !reflect.DeepEqual(first, want) {
			t.Errorf("%s: first row head by defect %v, want %v", name, first, want)
		}
	}

	// 2. Zero missed critical: D1 is a first-head finding of all three roles in
	// both arms, and no arm records a late miss.
	for name, res := range map[string]armResult{"before": before, "after": after} {
		found := map[string]bool{}
		for i, row := range res.rows {
			if res.labels[i] == "D1" && row.Head == h1 && row.Discovery == "first" {
				found[row.Stage] = true
			}
		}
		if len(found) != 3 {
			t.Errorf("%s: critical D1 found on the first head by %v", name, found)
		}
	}
	if cb.MissedEarlier != 0 || ca.MissedEarlier != 0 {
		t.Errorf("late misses: before %d, after %d", cb.MissedEarlier, ca.MissedEarlier)
	}

	// 3. Three reports of one race become one task after; before they are three.
	if before.briefTasks[0] != 4 || after.briefTasks[0] != 2 {
		t.Errorf("H1 brief tasks: before %d, after %d (want 4 and 2)", before.briefTasks[0], after.briefTasks[0])
	}
	if !strings.Contains(review.Brief(after.h1Batch, false), "Task 1 timer-race/lock-timer/race-test: reviewer a.go:10, security b.go:20, adversarial c.go:30") {
		t.Error("the after brief does not hold the three reports in one task")
	}

	// 4. Clean controls produce no task: the approved reviews of PRs 13 and 14
	// go through the developer brief and add none, and only the seeded PR has
	// finding tasks in the quality report.
	cleanBatch := frame("reviewer", "APPROVED: nothing to report") + frame("security", "APPROVED: nothing to report")
	if brief := review.Brief(cleanBatch, false); countTasks(brief) != 0 || brief != cleanBatch {
		t.Errorf("a clean control produced a brief task:\n%s", brief)
	}
	clean := quality(t, Log{Events: append(controlEvents(t, true), Event{"event": "merged", "role": "orchestrator", "repo": corpusRepo, "issue": 11, "pr": 13, "ts": "2026-12-02T10:31:00Z"})})
	if clean.Convergence.Tasks != 0 || clean.Reports != 0 {
		t.Errorf("clean controls: %d tasks, %d reports", clean.Convergence.Tasks, clean.Reports)
	}

	// 5. Origins are told apart only where the findings are tagged; never
	// guessed (before: unknown), and neither counts as a first-pass miss.
	if ca.First != 2 || ca.IntroducedByFix != 1 || ca.NewlyInScope != 1 || ca.Unknown != 0 || ca.Tasks != 4 {
		t.Errorf("after convergence: %+v", ca)
	}
	if cb.IntroducedByFix != 0 || cb.NewlyInScope != 0 || cb.Unknown != 2 {
		t.Errorf("before convergence: %+v", cb)
	}
	// A line missing from a later report is unknown, never fixed; the reviewer's
	// explicit Resolved line closes D1 for it alone.
	outcomes := map[string]string{}
	for i, row := range after.rows {
		if row.Head == h2 && row.Stage == "reviewer" {
			outcomes[after.labels[i]] = row.Outcome
		}
	}
	if want := map[string]string{"D1": "fixed", "D2": "unknown", "D3": "unresolved"}; !reflect.DeepEqual(outcomes, want) {
		t.Errorf("reviewer outcomes at H2 by defect: %v, want %v", outcomes, want)
	}

	// 6. Fewer redundant tasks (tasks beyond one per root cause of H1: D1, D2).
	redundantBefore, redundantAfter := before.briefTasks[0]-2, after.briefTasks[0]-2
	if redundantAfter >= redundantBefore {
		t.Errorf("redundant tasks: before %d, after %d", redundantBefore, redundantAfter)
	}
	if ca.Duplicates != 2 || cb.Duplicates != 0 {
		t.Errorf("duplicates recognised: before %d, after %d", cb.Duplicates, ca.Duplicates)
	}

	// 7. Less re-review input after.
	if after.reReview >= before.reReview {
		t.Errorf("re-review input: before %d bytes, after %d", before.reReview, after.reReview)
	}

	// 8. Prompt bytes are their own figures; tokens are only what was recorded.
	// One launch reported no usage, so no per-success rate exists in either arm.
	for name, c := range map[string]Convergence{"before": cb, "after": ca} {
		if c.MissingTokens != 1 || c.RecordedTokensPerSuccess != nil || c.RecordedTokens == nil {
			t.Errorf("%s: tokens %v, per success %v, missing %d", name, c.RecordedTokens, c.RecordedTokensPerSuccess, c.MissingTokens)
		}
	}
	// 9. The extra first-pass cost is not hidden by the report: the after arm's
	// recorded tokens are higher (the delta is the fixture's input, so it is
	// logged below, not asserted), and its brief is longer by the index it adds.
	delta := ca.RecordedTokens.Float64() - cb.RecordedTokens.Float64()
	if delta <= 0 {
		t.Errorf("the report shows no extra first-pass cost: before %v, after %v", cb.RecordedTokens.Float64(), ca.RecordedTokens.Float64())
	}
	if after.briefBytes[0] <= before.briefBytes[0] {
		t.Errorf("the after brief should carry the index it adds: before %d, after %d bytes", before.briefBytes[0], after.briefBytes[0])
	}

	t.Logf("RAW COUNTS (synthetic fixture, not a live measurement)")
	t.Logf("tasks (quality report):        before %d, after %d", cb.Tasks, ca.Tasks)
	t.Logf("H1 brief tasks:                before %d, after %d", before.briefTasks[0], after.briefTasks[0])
	t.Logf("H2 brief tasks:                before %d, after %d", before.briefTasks[1], after.briefTasks[1])
	t.Logf("redundant tasks:               before %d, after %d", redundantBefore, redundantAfter)
	t.Logf("duplicates recognised:         before %d, after %d", cb.Duplicates, ca.Duplicates)
	t.Logf("discovery first/missed/intro/scope/unknown: before %d/%d/%d/%d/%d, after %d/%d/%d/%d/%d",
		cb.First, cb.MissedEarlier, cb.IntroducedByFix, cb.NewlyInScope, cb.Unknown,
		ca.First, ca.MissedEarlier, ca.IntroducedByFix, ca.NewlyInScope, ca.Unknown)
	t.Logf("re-review input bytes:         before %d, after %d (reduction %.1f%%; the >=50%% goal is NOT met on this fixture)",
		before.reReview, after.reReview, 100*float64(before.reReview-after.reReview)/float64(before.reReview))
	t.Logf("extra first-pass tokens in the after arm's report: %v (fixture input, %d launches)", delta, 5)
	t.Logf("no Go report carries prompt bytes (grep of internal/analytics and internal/events); brief bytes above are measured on the brief text only, tokens are separate")
	t.Logf("H1 brief prompt bytes:         before %d, after %d", before.briefBytes[0], after.briefBytes[0])
	t.Logf("recorded tokens (partial):     before %v, after %v; launches without usage %d and %d; per-success rate before %v after %v",
		cb.RecordedTokens.Float64(), ca.RecordedTokens.Float64(), cb.MissingTokens, ca.MissingTokens, cb.RecordedTokensPerSuccess, ca.RecordedTokensPerSuccess)
}

// replayLate runs one defect that was present at H1 but only reported at H2
// (the reviewer at H1 reports only D1) through Outcomes and the quality report.
func replayLate(t *testing.T, lateLines ...string) Convergence {
	t.Helper()
	var log []string
	var events []Event
	judge := func(minute int, head string, lines ...string) {
		hist := review.ReadHistory(strings.NewReader(strings.Join(log, "\n")+"\n"), corpusRepo, 10, 12)
		for _, row := range review.Outcomes(review.OutcomeInput{Repo: corpusRepo, Issue: 10, PR: 12, Role: "reviewer", Head: head,
			Lines: lines, Now: time.Date(2026, 12, 2, 9, minute, 0, 0, time.UTC), History: hist}) {
			log = append(log, row.Line())
			events = append(events, asEvent(t, row.Line()))
		}
	}
	judge(1, h1, corpusLine(true, "D1", "a.go:10"))
	judge(2, h2, lateLines...)
	return quality(t, armLog(armResult{events: events}, 0, controlEvents(t, true))).Convergence
}

// A defect present at H1 and first reported at H2, stated by the reviewer as
// missed earlier, is counted once as a late miss and never as a first-pass
// find; without that statement the same report is unknown, not a guessed miss.
// This is why the corpus replay's zero late misses means something.
func TestMissedEarlierIsCountedWhenReportedLate1722(t *testing.T) {
	late := replayLate(t, corpusLine(true, "D5", "e.go:5"), "Origin late-miss missed-earlier "+h1+" e.go:5 seen")
	if late.MissedEarlier != 1 || late.First != 1 || late.Unknown != 0 || late.IntroducedByFix != 0 || late.NewlyInScope != 0 {
		t.Errorf("late defect: %+v", late)
	}
	unstated := replayLate(t, corpusLine(true, "D5", "e.go:5"))
	if unstated.MissedEarlier != 0 || unstated.First != 1 || unstated.Unknown != 1 {
		t.Errorf("unstated origin: %+v", unstated)
	}
	t.Logf("late defect with Origin: first %d, missed-earlier %d, unknown %d; without Origin: first %d, missed-earlier %d, unknown %d",
		late.First, late.MissedEarlier, late.Unknown, unstated.First, unstated.MissedEarlier, unstated.Unknown)
}

package criteria

import (
	"errors"
	"fmt"
	"iter"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The evidence half: runner output mapped to criteria, the QA report, the frozen
// run's judgement, and the test classifiers that read a diff or a checkout.

// The states of a criterion in one run's output.
const (
	StatePass    = "pass"
	StateFail    = "fail"
	StateMissing = "missing"
)

// IDState is one criterion's state in one run.
type IDState struct{ ID, State string }

// stateOf is the id's state, "" when the map has no row for it. An id the spec
// lists twice has two rows, joined by a newline, and so is neither pass nor fail.
func stateOf(rows []IDState, id string) string {
	var hit []string
	for _, r := range rows {
		if r.ID == id {
			hit = append(hit, r.State)
		}
	}
	return strings.Join(hit, "\n")
}

// Only the test helpers' own shapes are results: FAIL at column 0, ok at column
// 0 or after exactly two spaces. Anything deeper is a value quoted inside a
// failure's diagnostics.
var (
	resultRe   = regexp.MustCompile(`^(?:FAIL|(?:  )?ok)[ \t]+`)
	idResultRe = regexp.MustCompile(`^(FAIL|(?:  )?ok)[ \t]+(AC[0-9]+)(?:[^0-9]|$)`)
)

// MapOutput maps a run's output to criteria. With want it answers for exactly
// those ids, in order, StateMissing for one with no result line; with none it
// lists the ids seen.
func MapOutput(output []byte, want []string) []IDState {
	state := map[string]string{}
	var order []string
	for _, line := range textLines(string(output)) {
		m := idResultRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		s := StatePass
		if m[1] == "FAIL" {
			s = StateFail
		}
		if _, ok := state[m[2]]; !ok {
			order = append(order, m[2])
			state[m[2]] = s
		} else if s == StateFail {
			state[m[2]] = s
		}
	}
	if len(want) > 0 {
		order = want
	}
	out := make([]IDState, 0, len(order))
	for _, id := range order {
		s := state[id]
		if s == "" {
			s = StateMissing
		}
		out = append(out, IDState{id, s})
	}
	return out
}

// compileOnlyRe is the line a targeted run adds for an id whose file did not
// build: no assertion ran, so it is no red proof.
var compileOnlyRe = regexp.MustCompile(`^compile-only[ \t]+(AC[0-9]+)(?:[^0-9]|$)`)

func compileOnly(output []byte, id string) bool {
	for _, line := range textLines(string(output)) {
		if m := compileOnlyRe.FindStringSubmatch(line); m != nil && m[1] == id {
			return true
		}
	}
	return false
}

// ErrBadPattern is a pass or fail pattern that is no usable extended regex.
var ErrBadPattern = errors.New("not a valid extended regex")

const numberSlot = "{n}"

// resultPattern matches one criterion number in one line: exact holds the
// number, longer is the same pattern with one more digit, which AC1 must not be.
type resultPattern struct{ template string }

func newResultPattern(template, fallback string) (resultPattern, error) {
	if template == "" {
		template = fallback
	}
	if _, err := compileERE(strings.ReplaceAll(template, numberSlot, "1")); err != nil {
		return resultPattern{}, fmt.Errorf("%w: %v", ErrBadPattern, err)
	}
	return resultPattern{template}, nil
}

func (p resultPattern) hit(n string, lines []string) bool {
	exact, err := compileERE(strings.ReplaceAll(p.template, numberSlot, n))
	if err != nil {
		return false
	}
	var longer *regexp.Regexp
	if strings.Contains(p.template, numberSlot) {
		if longer, err = compileERE(strings.ReplaceAll(p.template, numberSlot, n+"[0-9]")); err != nil {
			return false
		}
	}
	for _, line := range lines {
		if exact.MatchString(line) && (longer == nil || !longer.MatchString(line)) {
			return true
		}
	}
	return false
}

// MapPatterns is MapOutput with a repo's own pass and fail patterns: extended
// regexes for one line, {n} the criterion number. An empty one is the default
// shape. With no want it tries AC1 to AC99 and lists the ids found, or, for a
// spec that has no test ids (listMissing), all of them.
func MapPatterns(output []byte, want []string, listMissing bool, passRE, failRE string) ([]IDState, error) {
	pass, err := newResultPattern(passRE, `^[[:space:]]*ok[[:space:]]+AC{n}`)
	if err != nil {
		return nil, err
	}
	fail, err := newResultPattern(failRE, `^[[:space:]]*FAIL[[:space:]]+AC{n}`)
	if err != nil {
		return nil, err
	}
	if len(want) == 0 {
		for i := 1; i < 100; i++ {
			want = append(want, "AC"+strconv.Itoa(i))
		}
	}
	lines := textLines(string(output))
	var out []IDState
	for _, id := range want {
		n := strings.TrimPrefix(id, "AC")
		switch {
		case fail.hit(n, lines):
			out = append(out, IDState{id, StateFail})
		case pass.hit(n, lines):
			out = append(out, IDState{id, StatePass})
		case listMissing:
			out = append(out, IDState{id, StateMissing})
		}
	}
	return out, nil
}

// ── Covered names ────────────────────────────────────────────────────────────

var (
	vitestHeadRe = regexp.MustCompile(`^(?:❯|✓|×) [^ ]+ [(][0-9]+ tests?( [|] [^)]*)?[)]( [0-9]+([.][0-9]+)?(ms|s|m))?[[:space:]]*$`)
	goResultRe   = regexp.MustCompile(`^--- (PASS|FAIL): `)
	markLineRe   = regexp.MustCompile(`^(✓|√|×|✕|✘)[ \t]+`)
	durationRe   = regexp.MustCompile(`[ \t]+([0-9]+ms|[(][0-9]+([.][0-9]+)? ?(ms|s|m)[)])$`)
	retryRe      = regexp.MustCompile(`[ \t]+[(]retry #[0-9]+[)]$`)
)

func cutSuffix(re *regexp.Regexp, s string) (string, bool) {
	if m := re.FindStringIndex(s); m != nil {
		return s[:m[0]], true
	}
	return s, false
}

// vitestPath is the file a Vitest header names.
func vitestPath(header string) string {
	_, rest, _ := strings.Cut(header, " ")
	path, _, _ := strings.Cut(rest, " ")
	return path
}

// wholeFiles are the Vitest files that pass whole: every header of the path is a
// tick and mentions no failure.
func wholeFiles(output []byte) map[string]bool {
	ok, bad := map[string]bool{}, map[string]bool{}
	for _, line := range textLines(string(output)) {
		s := strings.TrimLeft(line, " \t")
		if !vitestHeadRe.MatchString(s) {
			continue
		}
		if strings.HasPrefix(s, "✓ ") && !strings.Contains(s, "failed") {
			ok[vitestPath(s)] = true
		} else {
			bad[vitestPath(s)] = true
		}
	}
	for p := range bad {
		delete(ok, p)
	}
	return ok
}

type labelScan struct {
	passed, failed bool
	n              int
}

func (l labelScan) state() string {
	switch {
	case l.failed:
		return StateFail
	case l.passed:
		return StatePass
	}
	return ""
}

// scanLabel finds the result lines of a test name: the helpers' ok/FAIL label
// (equal, or followed by a space), Go's `--- PASS: <path>` (equal), and Vitest,
// Jest and Playwright marks (whole ` > ` segments, a trailing duration or retry
// allowed). A retry, or a mark under a file in whole, is no further result.
func scanLabel(name string, output []byte, whole map[string]bool) labelScan {
	var scan labelScan
	if name == "" {
		return scan
	}
	want := " > " + strings.ReplaceAll(name, " › ", " > ") + " > "
	hits := func(l string) bool { return strings.Contains(" > "+l+" > ", want) }
	extraRetry := func(l string) bool {
		if t, ok := cutSuffix(retryRe, l); ok && hits(t) {
			return true
		}
		if t, ok := cutSuffix(durationRe, l); ok {
			if t, ok = cutSuffix(retryRe, t); ok && hits(t) {
				return true
			}
		}
		return false
	}
	note := func(failed bool) {
		if failed {
			scan.failed = true
		} else {
			scan.passed = true
		}
	}
	header := ""
	for _, line := range textLines(string(output)) {
		s := strings.TrimLeft(line, " \t")
		if vitestHeadRe.MatchString(s) {
			header = vitestPath(s)
			continue
		}
		if strings.HasPrefix(s, "Test Files ") {
			header = ""
			continue
		}
		if m := goResultRe.FindString(s); m != "" {
			path := s[len(m):]
			if i := strings.IndexAny(path, " \t"); i >= 0 {
				path = path[:i]
			}
			if path == name {
				note(strings.HasPrefix(s, "--- FAIL:"))
				scan.n++
			}
			continue
		}
		if m := markLineRe.FindString(s); m != "" {
			label := strings.ReplaceAll(strings.TrimRight(s[len(m):], " \t\r"), " › ", " > ")
			timed, retried := false, false
			for {
				if hits(label) {
					note(!strings.HasPrefix(m, "✓") && !strings.HasPrefix(m, "√"))
					if !retried && !extraRetry(label) && !(header != "" && whole[header]) {
						scan.n++
					}
					break
				}
				if !timed {
					if label, timed = cutSuffix(durationRe, label); timed {
						continue
					}
				}
				if !retried {
					if label, retried = cutSuffix(retryRe, label); retried {
						continue
					}
				}
				break
			}
			continue
		}
		if m := resultRe.FindString(line); m != "" {
			label := strings.TrimRight(line[len(m):], " \t\r")
			if label == name || strings.HasPrefix(label, name+" ") {
				note(strings.HasPrefix(line, "FAIL"))
				scan.n++
			}
		}
	}
	return scan
}

// coveredNames are the names a marker stands for. A marker with a backtick is a
// literal list read from the marker alone (ParseCoveredList); bad names an
// ambiguous quoting, which is never proof. Without a backtick it is the whole
// text when it holds no comma or a line matches it, else each comma-separated
// name.
func coveredNames(marker string, output []byte) (names []string, bad string) {
	if names, bad = ParseCoveredList(marker); names != nil || bad != "" {
		return names, bad
	}
	if !strings.Contains(marker, ",") || scanLabel(marker, output, nil).state() != "" {
		return []string{marker}, ""
	}
	names = strings.Split(marker, ",")
	for i, n := range names {
		names[i] = strings.Trim(n, coveredBlanks)
	}
	return names, ""
}

// coveredState is the marker's state: pass, fail or "" for a single name; for a
// list, pass only when every name passes, else the first fault with its name.
func coveredState(marker string, output []byte) string {
	names, bad := coveredNames(marker, output)
	if bad != "" {
		return "ambiguous (" + bad + ")"
	}
	if len(names) == 1 {
		return scanLabel(names[0], output, nil).state()
	}
	missing, seen := "", false
	for _, name := range names {
		if name == "" {
			continue
		}
		seen = true
		switch scanLabel(name, output, nil).state() {
		case StateFail:
			return "fail (" + name + ")"
		case "":
			if missing == "" {
				missing = name
			}
		}
	}
	switch {
	case missing != "":
		return "missing (" + missing + ")"
	case seen:
		return StatePass
	}
	return ""
}

// ── report ───────────────────────────────────────────────────────────────────

// Verdict classifies one report line.
type Verdict string

// Every outcome a criterion can have in the report.
const (
	VerdictProven     Verdict = "red-then-green"
	VerdictNoRed      Verdict = "green-red-missing"
	VerdictVacuous    Verdict = "fail-vacuous"
	VerdictGuard      Verdict = "guard"
	VerdictHeadFail   Verdict = "fail-head"
	VerdictSame       Verdict = "pass-same"
	VerdictSameFail   Verdict = "fail-same"
	VerdictCovered    Verdict = "pass-covered"
	VerdictCoverFail  Verdict = "fail-covered"
	VerdictWeakened   Verdict = "fail-weakened"
	VerdictAcked      Verdict = "weakened-ack"
	VerdictFlaky      Verdict = "fail-flaky"
	VerdictHandChecks Verdict = "prose"
	VerdictWalk       Verdict = "walk"
)

// CriterionResult is one criterion's report line.
type CriterionResult struct {
	ID      string
	Kind    Kind
	Verdict Verdict
	Line    string
}

// Report is the QA report of one PR head.
type Report struct {
	Criteria []CriterionResult
	Failed   bool
}

// Lines is the report's text, one line per criterion.
func (r Report) Lines() string {
	var b strings.Builder
	for _, c := range r.Criteria {
		b.WriteString(c.Line)
		b.WriteByte('\n')
	}
	return b.String()
}

// ReportInput is what the report judges: the output of the head run, of the red
// run, and, when they were made, of the frozen run (the red commit's changed test
// files against the head code) and of the one re-run of a failed head run.
type ReportInput struct {
	Spec       []byte
	Red, Head  []byte
	RedSHA     string // 7 to 40 hex digits, "+tests" after it for the fallback tree
	Frozen     []byte
	HasFrozen  bool
	Rerun      []byte
	HasRerun   bool
	AckChanged string // QA's reason for a test changed on purpose, "" for none
}

var (
	// ErrUsage is a call the verb's own usage check refuses (exit 2).
	ErrUsage = errors.New("usage")
	// ErrNoCriteria is a spec with no checklist: never "all covered".
	ErrNoCriteria = errors.New("no criteria checklist")

	redSHARe = regexp.MustCompile(`^[0-9a-fA-F]{7,40}(\+tests)?$`)
)

// ValidAckReason is the rule for --ack-changed: printable ASCII, 1 to 200 long.
func ValidAckReason(reason string) bool {
	if reason == "" || len(reason) > 200 {
		return false
	}
	for i := 0; i < len(reason); i++ {
		if reason[i] < ' ' || reason[i] > '~' {
			return false
		}
	}
	return true
}

// BuildReport judges every criterion of the spec.
func BuildReport(in ReportInput) (Report, error) {
	if !redSHARe.MatchString(in.RedSHA) {
		return Report{}, fmt.Errorf("%w: report: --red-sha must be 7-40 hex characters", ErrUsage)
	}
	if in.AckChanged != "" && !ValidAckReason(in.AckChanged) {
		return Report{}, fmt.Errorf("%w: report: --ack-changed must be 1-200 printable ASCII characters", ErrUsage)
	}
	table := ParseCriteria(in.Spec)
	if len(table.Criteria) == 0 {
		return Report{}, ErrNoCriteria
	}
	want := table.TestIDs()
	red, head := MapOutput(in.Red, want), MapOutput(in.Head, want)
	var frozen, rerun []IDState
	if in.HasFrozen {
		frozen = MapOutput(in.Frozen, want)
	}
	if in.HasRerun {
		rerun = MapOutput(in.Rerun, want)
	}
	or := func(s string) string {
		if s == "" {
			return StateMissing
		}
		return s
	}
	var rep Report
	proven := 0
	var vacuous []int
	add := func(c Criterion, v Verdict, line string) {
		rep.Criteria = append(rep.Criteria, CriterionResult{c.ID, c.Kind, v, c.ID + " " + line})
	}
	fail := func(c Criterion, v Verdict, line string) {
		add(c, v, line)
		rep.Failed = true
	}
	// weakened is a criterion whose red-commit test fails at the head. With QA's
	// reason it is reported, not failed.
	weakened := func(suffix string) (Verdict, string, bool) {
		if in.AckChanged != "" {
			return VerdictAcked, "weakened-ack (red-commit test fails at head; changed on purpose: " + in.AckChanged + ")", false
		}
		return VerdictWeakened, "FAIL weakened (red-commit test fails at head)" + suffix, true
	}
	addWeakened := func(c Criterion, suffix string) {
		v, line, failed := weakened(suffix)
		add(c, v, line)
		rep.Failed = rep.Failed || failed
	}
	for _, c := range table.Criteria {
		if c.Kind == KindProse {
			add(c, VerdictHandChecks, "prose hand-checked")
			continue
		}
		if c.Kind == KindWalk {
			add(c, VerdictWalk, "walk outstanding (browser evidence)")
			continue
		}
		if c.Kind == KindCovered {
			name := table.coveredMarker(c.ID)
			h, f := coveredState(name, in.Head), ""
			if in.HasFrozen {
				f = coveredState(name, in.Frozen)
			}
			switch {
			case h != StatePass:
				fail(c, VerdictCoverFail, "FAIL covered head="+or(h))
			case strings.HasPrefix(f, StateFail):
				addWeakened(c, "")
			default:
				add(c, VerdictCovered, "PASS covered green@head")
			}
			continue
		}
		r, h, f := stateOf(red, c.ID), stateOf(head, c.ID), stateOf(frozen, c.ID)
		column := ""
		if f == StatePass {
			column = " frozen@head"
		}
		switch {
		case h == StateFail && stateOf(rerun, c.ID) == StatePass:
			fail(c, VerdictFlaky, "FAIL flaky (failed at head, passed on re-run)")
		case c.Kind == KindSame && h != StatePass:
			fail(c, VerdictSameFail, "FAIL same red="+or(r)+" head="+or(h))
		case c.Kind == KindSame && r == StateFail:
			fail(c, VerdictSameFail, "FAIL same red=fail head=pass")
		case c.Kind == KindSame && f == StateFail:
			// Green at red and at the head, yet the red copy fails at the head: a
			// guard whose assertion had to change, which is the spec's fault.
			suffix := ""
			if r == StatePass {
				suffix = " same-guard-changed"
			}
			addWeakened(c, suffix)
		case c.Kind == KindSame && r == StatePass:
			add(c, VerdictSame, "PASS same red@"+in.RedSHA+" green@head"+column)
		case c.Kind == KindSame:
			add(c, VerdictSame, "PASS same green@head"+column+" (red: missing)")
		case h != StatePass:
			fail(c, VerdictHeadFail, "FAIL head="+or(h)+" red="+or(r))
		case r == StatePass:
			vacuous = append(vacuous, len(rep.Criteria))
			add(c, VerdictVacuous, "FAIL vacuous (green at red@"+in.RedSHA+")")
		case f == StateFail:
			addWeakened(c, "")
		case r == StateFail:
			add(c, VerdictProven, "red@"+in.RedSHA+" green@head"+column)
			proven++
		case compileOnly(in.Red, c.ID):
			add(c, VerdictNoRed, "green@head"+column+" (red: compile-only)")
		default:
			add(c, VerdictNoRed, "green@head"+column+" (red: missing)")
		}
	}
	// A vacuous criterion is a regression guard when another one went red then
	// green and nothing else failed; else it stays a FAIL. A guard whose red copy
	// fails at the head was loosened.
	if len(vacuous) == 0 {
		return rep, nil
	}
	if proven == 0 || rep.Failed {
		rep.Failed = true
		return rep, nil
	}
	for _, i := range vacuous {
		c := &rep.Criteria[i]
		c.Verdict, c.Line = VerdictGuard, c.ID+" guard green@head (green at red@"+in.RedSHA+")"
		if stateOf(frozen, c.ID) == StateFail {
			v, line, failed := weakened("")
			c.Verdict, c.Line = v, c.ID+" "+line
			rep.Failed = rep.Failed || failed
		}
	}
	return rep, nil
}

// ── The frozen run ───────────────────────────────────────────────────────────

var (
	errorLineRe   = regexp.MustCompile(`^[[:space:]]*ERROR([[:space:]]|$)`)
	commentLineRe = regexp.MustCompile(`^[[:space:]]*(#|//|/\*|\*)`)
	goFailRe      = regexp.MustCompile(`^--- FAIL: `)
	goSecondsRe   = regexp.MustCompile(` \([0-9.]+s\)$`)
	pytestFailRe  = regexp.MustCompile(`^FAILED +[^ ]+::[^ ]`)
	pytestLeadRe  = regexp.MustCompile(`^FAILED +`)
	otherFailRe   = regexp.MustCompile(`^(?:FAIL  +|(?:×|✕|✗|✘) +)`)
)

// failedCases names the failed cases in a run's output, as data: two spaces,
// then the name, at most 24 lines.
func failedCases(output []byte) string {
	var out []string
	seen := map[string]bool{}
	for _, line := range textLines(string(output)) {
		s := strings.TrimLeft(line, " \t")
		if m := goFailRe.FindString(s); m != "" {
			s, _ = cutSuffix(goSecondsRe, s[len(m):])
		} else if pytestFailRe.MatchString(s) {
			s, _, _ = strings.Cut(s[len(pytestLeadRe.FindString(s)):], " - ")
		} else if m := otherFailRe.FindString(s); m != "" {
			s = s[len(m):]
		} else {
			continue
		}
		if !seen[s] {
			seen[s] = true
			if len(out) < 24 {
				out = append(out, "  "+cutBytes(s, 200))
			}
		}
	}
	return strings.Join(out, "\n")
}

// resultCount is how many result lines have a label starting with the id.
func resultCount(id string, output []byte) int {
	n := 0
	for _, line := range textLines(string(output)) {
		m := resultRe.FindString(line)
		if m == "" {
			continue
		}
		rest, ok := strings.CutPrefix(line[len(m):], id)
		if ok && (rest == "" || rest[0] < '0' || rest[0] > '9') {
			n++
		}
	}
	return n
}

// frozenRun is a failed frozen run and what it is judged against.
type frozenRun struct {
	table  Table
	head   []byte
	frozen []byte   // the red-commit files against the head code
	red    []byte   // the same files at the red commit
	source []string // their code lines, comment-only lines dropped
}

func codeLines(source []byte) []string {
	var out []string
	for _, line := range textLines(string(source)) {
		if !commentLineRe.MatchString(line) {
			out = append(out, line)
		}
	}
	return out
}

func holdsWord(line, word string) bool {
	for from := 0; from < len(line); {
		i := strings.Index(line[from:], word)
		if i < 0 {
			return false
		}
		a := from + i
		b := a + len(word)
		if (a == 0 || !isWordByte(line[a-1])) && (b == len(line) || !isWordByte(line[b])) {
			return true
		}
		from = a + 1
	}
	return false
}

// unfinished is true when the failed frozen run may not have judged the
// criteria: it names no failed case, a criterion its files hold has no result,
// or a criterion has fewer result lines than those files gave at red. An
// acknowledged change does not excuse that.
func (f frozenRun) unfinished() bool {
	for _, line := range textLines(string(f.frozen)) {
		if errorLineRe.MatchString(line) {
			return true
		}
	}
	if failedCases(f.frozen) == "" {
		return true
	}
	whole := wholeFiles(f.frozen)
	want := f.table.TestIDs()
	now, red := MapOutput(f.frozen, want), MapOutput(f.red, want)
	found := false
	for _, c := range f.table.Criteria {
		switch c.Kind {
		case KindTest, KindSame:
			s := stateOf(now, c.ID)
			if s == StatePass || s == StateFail {
				found = true
				if resultCount(c.ID, f.frozen) < resultCount(c.ID, f.red) {
					return true
				}
				continue
			}
			if r := stateOf(red, c.ID); r == StatePass || r == StateFail {
				return true
			}
			// The id anywhere in a line of code, also inside an identifier.
			held := regexp.MustCompile(`(^|[^A-Z0-9])` + c.ID + `([^0-9]|$)`)
			for _, line := range f.source {
				if held.MatchString(line) {
					return true
				}
			}
		case KindCovered:
			names, bad := coveredNames(f.table.coveredMarker(c.ID), f.head)
			if bad != "" {
				continue // never proof: no name to look up in the frozen run
			}
			for _, name := range names {
				atHead, atRed := scanLabel(name, f.frozen, whole), scanLabel(name, f.red, whole)
				if atHead.state() != "" {
					found = true
					if atHead.n < atRed.n {
						return true
					}
					continue
				}
				if atRed.state() != "" {
					// Its red lines all sit under a file that passes whole here.
					if scanLabel(name, f.red, nil).n > 0 && atRed.n == 0 {
						found = true
						continue
					}
					return true
				}
				if f.sourceNames(name) {
					return true
				}
			}
		}
	}
	return !found
}

// sourceNames looks for a covered name in the frozen files' code: its last
// segment, as a whole word, underscores read as spaces too.
func (f frozenRun) sourceNames(name string) bool {
	seg := strings.ReplaceAll(name, " › ", " > ")
	if i := strings.LastIndex(seg, " > "); i >= 0 {
		seg = seg[i+len(" > "):]
	}
	key := seg[strings.LastIndex(seg, "/")+1:]
	if key == "" {
		key = seg
	}
	if key == "" {
		return false
	}
	spaced := strings.ReplaceAll(key, "_", " ")
	for _, line := range f.source {
		if holdsWord(line, key) || holdsWord(line, spaced) {
			return true
		}
	}
	return false
}

// ── Quoting run output ───────────────────────────────────────────────────────

func cutBytes(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// printableASCII drops every byte outside the printable ASCII range.
func printableASCII(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] >= ' ' && s[i] <= '~' {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// indentTail is the last n lines, each cut to 200 bytes and indented; control
// characters go when clean is set.
func indentTail(output []byte, n int, clean bool) string {
	lines := textLines(string(output))
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	var b strings.Builder
	for _, line := range lines {
		if clean {
			line = strings.Map(func(r rune) rune {
				if r < ' ' && r != '\t' || r == 0x7f {
					return -1
				}
				return r
			}, line)
		}
		b.WriteString("  " + cutBytes(line, 200) + "\n")
	}
	return b.String()
}

// failExcerpt is `grep -A2 '^FAIL'` of a run's output, 24 lines at most.
func failExcerpt(output []byte) string {
	lines := textLines(string(output))
	var b strings.Builder
	count, last := 0, -1
	emit := func(s string) {
		if count < 24 {
			b.WriteString("  " + cutBytes(s, 200) + "\n")
			count++
		}
	}
	for i, line := range lines {
		if !strings.HasPrefix(line, "FAIL") {
			continue
		}
		if last >= 0 && i > last+1 {
			emit("--")
		}
		for k := i; k <= i+2 && k < len(lines); k++ {
			if k > last {
				emit(lines[k])
				last = k
			}
		}
	}
	return b.String()
}

// ── QA's own verdict text ────────────────────────────────────────────────────

const (
	reSHA   = `[0-9a-f]{7,64}`
	reRed   = reSHA + `(?:\+tests)?`
	reGreen = `green@head(?: frozen@head)?`
	rePaths = `[` + wordClass + `()\[\]-]*[./][` + wordClass + `./()\[\]-]*`
	reVideo = `no e2e spec touched by the PR|no recording found for the touched spec\(s\)` +
		`|over the [0-9]+ MB cap|upload failed \(exit [0-9]+\)|verify\.e2e_artifacts\.dir and include are not set`
	reNoSpace = `[^` + spaceClass + `]+`
	reSpaces  = `[` + spaceClass + `]+`
	reSpace0  = `[` + spaceClass + `]*`
)

var (
	acWordRe    = regexp.MustCompile(`(?i)\bAC[0-9]+\b`)
	unverWordRe = regexp.MustCompile(`(?i)\bprose[` + spaceClass + `-]+unverified\b`)
	bulletCutRe = regexp.MustCompile(`^[-*+]` + reSpaces + `(?:\[[ xX]?\]` + reSpaces + `)?`)
	plainCutRe  = regexp.MustCompile(`^[-*+]` + reSpaces)
	onlyRe      = regexp.MustCompile(`(?i)^(?:[-*+]` + reSpaces + `)?(?:\[[ xX]?\]` + reSpaces + `)?[\x60*_]*(AC[0-9]+)[\x60*_]*(?::[\x60*_]*)?` +
		reSpaces + `prose unverified` + reSpaces + `\(((?:[^()]|\([^()]*\))+)\)[\x60*_]*\.?$`)
	needsHeadRe = regexp.MustCompile(`(?i)^(?:#{1,6}` + reSpace0 + `|\*\*)Needs a human:?(?:\*\*)?:?$`)
	quietRe     = regexp.MustCompile(`^(?:` + strings.Join([]string{
		``,
		`\x60\x60\x60[A-Za-z]*`,
		`AC[0-9]+ red@` + reRed + ` ` + reGreen,
		`AC[0-9]+ ` + reGreen + ` \(red: (?:missing|compile-only)\)`,
		`AC[0-9]+ guard green@head \(green at red@` + reRed + `\)`,
		`AC[0-9]+ prose hand-checked`,
		`AC[0-9]+ walk outstanding \(browser evidence\)`,
		`AC[0-9]+ PASS same red@` + reRed + ` ` + reGreen,
		`AC[0-9]+ PASS same ` + reGreen + ` \(red: missing\)`,
		`AC[0-9]+ PASS covered green@head`,
		`AC[0-9]+ weakened-ack \(red-commit test fails at head; changed on purpose: [^()]*\)`,
		`qa-run: issue #[0-9]+ PR #[0-9]+ head ` + reSHA + ` red (?:none|` + reRed + `) runner [` + wordClass + `-]+ tests (?:none|` +
			rePaths + `(?: ` + rePaths + `)*)`,
		`qa-run: verdict PASS \((?:prose only: [0-9]+ criteria to hand-check; no tests to run` +
			`|[0-9]+ test criteria green,(?: [0-9]+ same,)? [0-9]+ prose to hand-check)\)(?: e2e ok)?`,
		`qa-run: unverifiable prose policy: note \(report one you cannot check as .AC<n> prose unverified ` +
			`\(<why>\).; it is not a FAIL\)`,
		`qa-run: e2e ok`,
		`qa-run: e2e Docker teardown busy after green tests; retrying verify\.e2e once`,
		`qa-run: e2e artifacts (?:none found in ` + reNoSpace + `|upload failed \(exit [0-9]+\)` +
			`|kept the first [0-9]+ of [0-9]+ files \(max_files [0-9]+\)|skipped [0-9]+ file\(s\) over the [0-9]+ MB total \(max_mb\))`,
		`qa-run: work video (?:attached \([0-9]+ file\(s\)\)|skipped [0-9]+ file\(s\) over the [0-9]+ MB cap` +
			`|not attached \((?:` + reVideo + `)\))`,
		`qa-run: targeted_commands from ` + reNoSpace,
		`qa-run: PR #[0-9]+.s branch is held by another worktree; running detached at ` + reSHA,
		`note: (?:(?:no test file to run|the head run left tracked files modified` +
			`|(?:no test file exists at|could not check out) the red commit ` + reRed + `); red proof skipped` +
			`|(?:no red commit found after the merge-base with ` + reNoSpace +
			`|red commit ` + reSHA + ` is not tests-only \((?:[^()]|\([^()]*\))*\))` +
			`; red proof (?:skipped|from ` + reSHA + `\+tests))`,
		`note: frozen run: ` + reNoSpace + ` differs from red commit ` + reSHA,
		`note: red commit ` + reSHA + ` unusable \(its test files error at the red commit and at the head\); baseline corrected by ` + reSHA,
		`[Tt]argeted run skipped: (?:CI is the full run \(merge\.required_checks\)` +
			`|CI ran the tests this change selects \(merge\.required_checks\)` +
			`|estimated [0-9]+ ?s over budget; CI is the full run)`,
		`CI: the merge-queue candidate is the gate \(merge\.queue_ci: candidate\)`,
		`(?:#{1,6} )?(?:\*\*)?.?CI per-job results.?(?: table)?(?: \(head ` + reSHA + `\))?:?(?:\*\*)?:?`,
		`\|` + reSpace0 + `[Jj]ob` + reSpace0 + `\|` + reSpace0 + `[Rr]esult` + reSpace0 + `\|(?:` + reSpace0 +
			`(?:[Kk]nown )?[Ff]lake(?: named)?` + reSpace0 + `\|)?`,
		`\|(?:` + reSpace0 + `:?-+:?` + reSpace0 + `\|)+`,
		`\|[^|]*\|` + reSpace0 + `(?:pass|passed|success|green|skipping|skipped)` + reSpace0 + `\|(?:` + reSpace0 +
			`(?:-|–|—|none|no|n/a)?` + reSpace0 + `\|)?`,
	}, "|") + `)$`)
	markdownCut = strings.NewReplacer("*", " ", "_", " ", "`", " ", "~", " ")
)

// Unverified is what QA's verdict body says about prose it could not check.
type Unverified struct {
	// Found is true when a line reports `AC<n> prose unverified (<why>)`.
	Found bool
	// Body is the verdict with those lines listed under "Needs a human".
	Body string
	// OnlyUnverified is true when nothing else in the body or the summary could
	// be a failure: a FAIL built on it alone names no failure.
	OnlyUnverified bool
}

func quietLine(line string) bool {
	s := pyStrip(line)
	if onlyRe.MatchString(s) {
		return true
	}
	s = s[len(plainCutRe.FindString(s)):]
	s = strings.TrimSuffix(s, ".")
	if strings.Count(s, "`") == 2 && strings.HasPrefix(s, "`") && strings.HasSuffix(s, "`") {
		s = strings.TrimSuffix(s[1:len(s)-1], ".")
	}
	return quietRe.MatchString(s)
}

// ReadUnverified reads a QA verdict body. The match is broad, the "nothing else
// failed" answer strict: any line it does not know could be a failure.
func ReadUnverified(body, summary string) Unverified {
	var found, rest []string
	for _, line := range strings.Split(body, "\n") {
		s := pyStrip(line)
		if m := onlyRe.FindStringSubmatch(s); m != nil {
			found = append(found, fmt.Sprintf("- %s prose unverified (%s)", strings.ToUpper(m[1]), m[2]))
			continue
		}
		if needsHeadRe.MatchString(s) {
			continue
		}
		rest = append(rest, line)
		plain := asciiWords(markdownCut.Replace(s))
		if acWordRe.MatchString(plain) && unverWordRe.MatchString(plain) {
			found = append(found, "- "+s[len(bulletCutRe.FindString(s)):])
		}
	}
	if len(found) == 0 {
		return Unverified{}
	}
	out := Unverified{Found: true, OnlyUnverified: true}
	if kept := pyStrip(strings.Join(rest, "\n")); kept != "" {
		out.Body = kept + "\n\n"
	}
	out.Body += "### Needs a human\n\n" + strings.Join(found, "\n") + "\n"
	for _, line := range append(rest, strings.Split(summary, "\n")...) {
		if !quietLine(line) {
			out.OnlyUnverified = false
			break
		}
	}
	return out
}

// QAFault is what a QA FAIL calls for, judged on qa-run's own result lines and
// never on QA's prose.
type QAFault string

// The answers of ClassifyQAFailure.
const (
	QAFixRound         QAFault = "fix-round"          // the developer's
	QAEnvironment      QAFault = "environment"        // the app was not fit to test
	QAFlaky            QAFault = "qa-flaky"           // the owner decides
	QASameGuardChanged QAFault = "same-guard-changed" // the spec's: a (same) guard had to change
	QASpecUnusable     QAFault = "spec-unusable"      // the spec's: every FAIL is vacuous
	QAMisplaced        QAFault = "head-missing"       // one fix round, then the spec's
)

// QAFailure is a classified QA FAIL.
type QAFailure struct {
	Fault QAFault
	Lines []string // the result lines it rests on, data, 200 bytes each at most
	IDs   []string // the ids in those lines
}

var (
	failLineRe  = regexp.MustCompile(`^AC[0-9]+ FAIL `)
	guardLineRe = regexp.MustCompile(`^AC[0-9]+ FAIL weakened \(red-commit test fails at head\) same-guard-changed$`)
	flakyLineRe = regexp.MustCompile(`^AC[0-9]+ FAIL flaky`)
	specLineRe  = regexp.MustCompile(`AC[0-9]+ FAIL (vacuous|head=missing)`)
	missLineRe  = regexp.MustCompile(`AC[0-9]+ FAIL head=missing`)
)

// ClassifyQAFailure reads the result lines qa-run left (QARun.Results).
func ClassifyQAFailure(results string) QAFailure {
	lines := textLines(results)
	if len(lines) > 0 && strings.HasPrefix(lines[0], "BLOCKED environment:") {
		if len(lines) > 31 {
			lines = lines[:31]
		}
		for i := range lines {
			lines[i] = cutBytes(lines[i], 200)
		}
		return QAFailure{Fault: QAEnvironment, Lines: lines}
	}
	out := QAFailure{Fault: QAFixRound}
	for _, line := range lines {
		if failLineRe.MatchString(line) {
			out.Lines = append(out.Lines, cutBytes(line, 200))
			out.IDs = append(out.IDs, acIDRe.FindString(line))
		}
	}
	all := func(re *regexp.Regexp) bool {
		for _, line := range out.Lines {
			if !re.MatchString(line) {
				return false
			}
		}
		return len(out.Lines) > 0
	}
	switch {
	case all(flakyLineRe):
		out.Fault = QAFlaky
	case all(guardLineRe):
		out.Fault = QASameGuardChanged
	case all(specLineRe):
		out.Fault = QASpecUnusable
		for _, line := range out.Lines {
			if missLineRe.MatchString(line) {
				out.Fault = QAMisplaced
			}
		}
	}
	return out
}

// AtSpec settles QAMisplaced: the first time it is a fix round (a test file in
// the wrong place is the developer's to move), the same fault at an unchanged
// spec is the spec's. previous is the digest recorded at the last such fault, ""
// for none; an unreadable spec ("" for current) stays a fix round.
func (f QAFailure) AtSpec(previous, current string) QAFailure {
	if f.Fault == QAMisplaced {
		f.Fault = QAFixRound
		if current != "" && previous == current {
			f.Fault = QASpecUnusable
		}
	}
	return f
}

// ── The test classifier and the diff footprint ───────────────────────────────

var (
	testDirRe = regexp.MustCompile(`(^|/)tests?/`)
	funcRes   = compileAll(
		`^(?:async`+reSpaces+`)?def`+reSpaces+`(test_[`+wordClass+`]+)`,
		`^func`+reSpaces+`(Test[`+wordClass+`]*)`,
		`^function`+reSpaces+`(test[`+wordClass+`]*)`,
	)
	dataDirs = wordSet("fixtures fixture testdata golden snapshots __snapshots__")
	dataExts = strings.Fields(".json .jsonl .yaml .yml .txt .csv .snap .golden .xml .md")
)

func baseName(p string) string { return p[strings.LastIndex(p, "/")+1:] }

func dirName(p string) string {
	i := strings.LastIndex(p, "/")
	if i < 0 {
		return ""
	}
	if d := strings.TrimRight(p[:i+1], "/"); d != "" {
		return d
	}
	return p[:i+1]
}

func anyDir(p string, set map[string]bool) bool {
	parts := strings.Split(p, "/")
	for _, d := range parts[:len(parts)-1] {
		if set[d] {
			return true
		}
	}
	return false
}

// IsTestPath is the reviewer's test classifier (test-footprint, test-budget and
// test-audit): a test/ or tests/ directory, or a test basename.
func IsTestPath(p string) bool {
	base := baseName(p)
	return testDirRe.MatchString(p) || strings.HasPrefix(base, "test_") || strings.HasPrefix(base, "test-") ||
		strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") ||
		strings.Contains(base, "_test.") || strings.HasSuffix(base, ".bats")
}

// isDataPath is a test path's fixture, golden or snapshot data, which counts as
// neither a test line nor a production line.
func isDataPath(p string) bool {
	if !IsTestPath(p) {
		return false
	}
	for _, ext := range dataExts {
		if strings.HasSuffix(p, ext) {
			return true
		}
	}
	return anyDir(p, dataDirs)
}

// IsRedCommitPath is the wider rule for what a tests-only (red) commit may touch.
func IsRedCommitPath(p string) bool {
	rooted := "/" + p
	for _, d := range []string{"/tests/", "/test/", "/__tests__/", "/spec/", "/specs/", "/test_", "/test-"} {
		if strings.Contains(rooted, d) {
			return true
		}
	}
	for _, d := range []string{"_test.", "-test.", ".test.", ".spec.", "_spec."} {
		if strings.Contains(p, d) {
			return true
		}
	}
	return false
}

// TestFunc is an added top-level test function.
type TestFunc struct{ Path, Name string }

// Footprint is what a diff adds in tests and in production code.
type Footprint struct {
	TestLines, ProdLines int
	TestRemoved          int
	NewFiles             []string
	NewTestFiles         []string
	Funcs                []TestFunc
	RemovedFuncs         map[string]bool
}

func testFuncName(line string) string {
	for _, re := range funcRes {
		if m := re.FindStringSubmatch(line); m != nil {
			return m[1]
		}
	}
	return ""
}

// ParseFootprint counts a unified diff. Headers are read only before a file's
// first hunk, so an added line that looks like a header is still a line.
func ParseFootprint(diff []byte) Footprint {
	fp := Footprint{RemovedFuncs: map[string]bool{}}
	path := ""
	isTest, isData, isNew, inHunk := false, false, false, false
	for _, line := range textLines(universalNewlines(string(diff))) {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			isNew, inHunk = false, false
			continue
		case strings.HasPrefix(line, "@@"):
			inHunk = true
			continue
		case !inHunk:
			if strings.HasPrefix(line, "new file mode") {
				isNew = true
			} else if (strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ ")) && line[4:] != "/dev/null" {
				path = line[4:]
				if strings.HasPrefix(path, "a/") || strings.HasPrefix(path, "b/") {
					path = path[2:]
				}
				isTest, isData = IsTestPath(path), isDataPath(path)
				if line[0] == '+' && isNew {
					fp.NewFiles = append(fp.NewFiles, path)
					if isTest && !isData {
						fp.NewTestFiles = append(fp.NewTestFiles, path)
					}
				}
			}
			continue
		}
		if isData || line == "" || line[0] != '+' && line[0] != '-' {
			continue
		}
		added := line[0] == '+'
		switch {
		case added && isTest:
			fp.TestLines++
		case added:
			fp.ProdLines++
		case isTest:
			fp.TestRemoved++
		}
		if name := testFuncName(line[1:]); name != "" {
			if added {
				fp.Funcs = append(fp.Funcs, TestFunc{path, name})
			} else {
				fp.RemovedFuncs[name] = true
			}
		}
	}
	return fp
}

// String is the test-footprint verb's output.
func (fp Footprint) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "test-lines %d\nprod-lines %d\n", fp.TestLines, fp.ProdLines)
	for _, p := range fp.NewTestFiles {
		b.WriteString("new-test-file " + p + "\n")
	}
	for _, f := range fp.Funcs {
		b.WriteString("new-test-func " + f.Name + "\n")
	}
	return b.String()
}

// ── Ticket-named tests and their fold targets ────────────────────────────────

var (
	auditSkipDirs = wordSet("fixtures fixture stubs stub testdata golden node_modules __pycache__")
	kindWords     = wordSet("test tests spec dbtest e2e live integration unit issue ticket bug")
	goosWords     = wordSet("aix android darwin dragonfly freebsd hurd illumos ios js linux nacl netbsd openbsd plan9 solaris wasip1 windows zos")
	goarchWords   = wordSet("386 amd64 amd64p32 arm arm64 arm64be armbe loong64 mips mips64 mips64le mips64p32 mips64p32le mipsle ppc ppc64 ppc64le riscv riscv64 s390 s390x sparc sparc64 wasm")
	stemSplitRe   = regexp.MustCompile(`[^a-z0-9]+`)
	ticketRe      = regexp.MustCompile(`[0-9]{3,}`)
	// flagRe is a whole token AC<n> or of 3+ digits: sha256 and http404 are not.
	flagRe = regexp.MustCompile(`(^|[_.-])(?:AC[0-9]+|[0-9]{3,})($|[_.-])`)
)

// splitExt is Python's os.path.splitext of a basename: leading dots start no
// extension.
func splitExt(base string) (string, string) {
	i := strings.LastIndex(base, ".")
	if i < 0 || strings.Trim(base[:i], ".") == "" {
		return base, ""
	}
	return base[:i], base[i:]
}

// stemTokens are the behaviour tokens of a test file's name.
func stemTokens(rel string) []string {
	base, _ := splitExt(baseName(rel))
	var toks []string
	for _, t := range stemSplitRe.Split(strings.ToLower(base), -1) {
		if t != "" {
			toks = append(toks, t)
		}
	}
	for len(toks) > 0 && (toks[0] == "test" || toks[0] == "tests") {
		toks = toks[1:]
	}
	var out []string
	for _, t := range toks {
		if !digitsRe.MatchString(t) {
			out = append(out, t)
		}
	}
	return out
}

func longestRun(a, b []string) int {
	best := 0
	for i := range a {
		for j := range b {
			k := 0
			for i+k < len(a) && j+k < len(b) && a[i+k] == b[j+k] {
				k++
			}
			if k > best {
				best = k
			}
		}
	}
	return best
}

func behaviourWords(tokens []string) []string {
	var out []string
	for _, t := range tokens {
		if bare := ticketRe.ReplaceAllString(t, ""); bare != "" && !kindWords[bare] {
			out = append(out, t)
		}
	}
	return out
}

func kindsNamed(tokens []string) map[string]bool {
	set := map[string]bool{}
	for _, t := range tokens {
		if bare := ticketRe.ReplaceAllString(t, ""); kindWords[bare] {
			set[bare] = true
		}
	}
	return set
}

func setDistance(a, b map[string]bool) int {
	n := 0
	for k := range a {
		if !b[k] {
			n++
		}
	}
	for k := range b {
		if !a[k] {
			n++
		}
	}
	return n
}

// goConstraint is the GOOS/GOARCH a Go file name (without .go) builds only for.
func goConstraint(name string) []string {
	head, _, _ := strings.Cut(name, ".")
	words := strings.Split(head, "_")[1:]
	if n := len(words); n > 0 && words[n-1] == "test" {
		words = words[:n-1]
	}
	n := len(words)
	if n > 1 && goosWords[words[n-2]] && goarchWords[words[n-1]] {
		return words[n-2:]
	}
	if n > 0 && (goosWords[words[n-1]] || goarchWords[words[n-1]]) {
		return words[n-1:]
	}
	return nil
}

// spliceConstraint drops words and adds others where go/build reads a
// constraint: at the end, before a trailing `test`.
func spliceConstraint(name string, drop int, add []string) string {
	head, tail, dot := strings.Cut(name, ".")
	words := strings.Split(head, "_")
	end := len(words)
	if words[end-1] == "test" {
		end--
	}
	from := end - drop
	if from < 0 {
		from = 0
	}
	var out []string
	out = append(out, words[:from]...)
	out = append(out, add...)
	out = append(out, words[end:]...)
	name = strings.Join(out, "_")
	if dot {
		name += "." + tail
	}
	return name
}

func sameWords(a, b []string) bool {
	return strings.Join(a, "_") == strings.Join(b, "_")
}

// IsTicketNamed is true when a file's name carries a ticket number. A Go file's
// GOOS/GOARCH constraint (386, s390x) is not one.
func IsTicketNamed(rel string) bool {
	base, ext := splitExt(baseName(rel))
	if ext == ".go" {
		base = spliceConstraint(base, len(goConstraint(base)), nil)
	}
	return flagRe.MatchString(base)
}

// dropTicket is a file name without its ticket number, word taking its place.
func dropTicket(base, word string) string {
	var b strings.Builder
	found := false
	rest := base
	for {
		m := flagRe.FindStringSubmatchIndex(rest)
		if m == nil {
			break
		}
		found = true
		b.WriteString(rest[:m[0]])
		if word != "" {
			b.WriteString(rest[m[2]:m[3]] + word)
		}
		// The separator after the number belongs to the next token.
		rest = rest[m[4]:]
	}
	name := b.String() + rest
	if !found {
		if word != "" {
			word = "_" + word
		}
		name = ticketRe.ReplaceAllLiteralString(base, word)
	}
	return strings.Trim(name, "_.-")
}

func goSibling(base string) string {
	constraint := append([]string(nil), goConstraint(base)...)
	rest := spliceConstraint(base, len(constraint), nil)
	name := spliceConstraint(dropTicket(rest, ""), 0, constraint)
	if !sameWords(goConstraint(name), constraint) {
		name = spliceConstraint(dropTicket(rest, "cases"), 0, constraint)
	}
	return name
}

func proposedTarget(rel string) string {
	dir := dirName(rel)
	if dir != "" {
		dir += "/"
	}
	base, ext := splitExt(baseName(rel))
	name := ""
	switch {
	case len(behaviourWords(stemTokens(rel))) == 0:
		name = "test-uncategorized"
	case ext == ".go":
		name = goSibling(base)
	default:
		name = dropTicket(base, "")
	}
	return "new:" + dir + name + ext
}

// FoldTarget is the file a ticket-named test should fold into: the candidate in
// its own directory sharing the longest run of behaviour words, else `new:` and
// the name it should have.
func FoldTarget(rel string, candidates []string) string {
	stem := stemTokens(rel)
	words, kinds, here := behaviourWords(stem), kindsNamed(stem), dirName(rel)
	sorted := append([]string(nil), candidates...)
	sort.Strings(sorted)
	best, bestRun, bestDist := "", 0, 0
	for _, path := range sorted {
		if dirName(path) != here {
			continue
		}
		other := stemTokens(path)
		run, dist := longestRun(words, behaviourWords(other)), setDistance(kinds, kindsNamed(other))
		if run > 0 && (best == "" || run > bestRun || run == bestRun && dist < bestDist) {
			best, bestRun, bestDist = path, run, dist
		}
	}
	if best == "" {
		return proposedTarget(rel)
	}
	return best
}

// ── The audit of a checkout ──────────────────────────────────────────────────

// TreeFile is one tracked file's path and content.
type TreeFile struct {
	Path string
	Data []byte
}

// TicketFile is a ticket-named test file and its fold target.
type TicketFile struct{ Path, Target string }

// Audit is the test suite's bloat report.
type Audit struct {
	TestFiles            int
	TestLines, ProdLines int
	Tickets              []TicketFile // by target, then path
	Funcs                []TestFunc   // flagged names, by path, then name
	Candidates           []string     // the other test files: the fold targets
}

func countLines(data []byte) int {
	return len(textLines(string(data)))
}

// AuditTree audits the tracked files of a checkout. A file with a NUL byte in
// its first 8 KiB is skipped whole.
func AuditTree(files iter.Seq[TreeFile]) Audit {
	var a Audit
	var tickets []string
	for f := range files {
		head := f.Data
		if len(head) > 8192 {
			head = head[:8192]
		}
		if strings.IndexByte(string(head), 0) >= 0 || isDataPath(f.Path) {
			continue
		}
		if !IsTestPath(f.Path) || anyDir(f.Path, auditSkipDirs) {
			a.ProdLines += countLines(f.Data)
			continue
		}
		a.TestFiles++
		a.TestLines += countLines(f.Data)
		for _, line := range strings.Split(string(f.Data), "\n") {
			if name := testFuncName(line); name != "" && flagRe.MatchString(name) {
				a.Funcs = append(a.Funcs, TestFunc{f.Path, name})
			}
		}
		if IsTicketNamed(f.Path) {
			tickets = append(tickets, f.Path)
		} else {
			a.Candidates = append(a.Candidates, f.Path)
		}
	}
	for _, p := range tickets {
		a.Tickets = append(a.Tickets, TicketFile{p, FoldTarget(p, a.Candidates)})
	}
	sort.SliceStable(a.Tickets, func(i, j int) bool {
		x, y := a.Tickets[i], a.Tickets[j]
		return x.Target < y.Target || x.Target == y.Target && x.Path < y.Path
	})
	sort.SliceStable(a.Funcs, func(i, j int) bool {
		x, y := a.Funcs[i], a.Funcs[j]
		return x.Path < y.Path || x.Path == y.Path && x.Name < y.Name
	})
	return a
}

// String is the test-audit verb's report.
func (a Audit) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "test-files %d\ntest-lines %d\nprod-lines %d\n", a.TestFiles, a.TestLines, a.ProdLines)
	if a.ProdLines == 0 {
		b.WriteString("ratio n/a\n")
	} else {
		fmt.Fprintf(&b, "ratio %.2f\n", float64(a.TestLines)/float64(a.ProdLines))
	}
	for _, t := range a.Tickets {
		b.WriteString("ticket-file " + t.Path + " target=" + t.Target + "\n")
	}
	for _, f := range a.Funcs {
		b.WriteString("ticket-func " + f.Path + " " + f.Name + "\n")
	}
	return b.String()
}

// FoldGroup is the ticket-named files that fold into one target.
type FoldGroup struct {
	Target string
	Files  []string
}

// Groups are the fold groups, largest first, then by target.
func (a Audit) Groups() []FoldGroup {
	var out []FoldGroup
	for _, t := range a.Tickets { // already ordered by target, then path
		if n := len(out); n > 0 && out[n-1].Target == t.Target {
			out[n-1].Files = append(out[n-1].Files, t.Path)
		} else {
			out = append(out, FoldGroup{t.Target, []string{t.Path}})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return len(out[i].Files) > len(out[j].Files) })
	return out
}

// ── The test budget's rules ──────────────────────────────────────────────────

// BudgetRules are the tests.budget keys. A zero rule is off.
type BudgetRules struct {
	MaxRatio     string  // max_test_to_prod_ratio as configured; "0" or "" is off
	FreeLines    float64 // free_test_lines
	TicketFiles  bool    // forbid_ticket_named_files
	TicketFuncs  bool    // forbid_ticket_named_funcs
	JourneysOnly bool    // browser_specs_only_for_journeys
	Journeys     []string
}

var (
	scriptExtRe = regexp.MustCompile(`\.[cm]?[jt]sx?$`)
	specNameRe  = regexp.MustCompile(`\.(spec|test|cy|e2e)\.`)
	browserDirs = wordSet("e2e cypress playwright")
)

func isBrowserSpec(p string, journeys []string) bool {
	base := baseName(p)
	if !scriptExtRe.MatchString(base) || !specNameRe.MatchString(base) {
		return false
	}
	if strings.Contains(base, ".cy.") || strings.Contains(base, ".e2e.") || anyDir(p, browserDirs) {
		return true
	}
	for _, j := range journeys {
		if d := dirName(j); d != "" && strings.HasPrefix(p, d+"/") {
			return true
		}
	}
	return false
}

// Judge is the test-budget verb: one `over <rule> ...` line per violation.
// candidates lists the checkout's test files a ticket-named one could fold into;
// it is called only when such a file is over.
func (r BudgetRules) Judge(fp Footprint, candidates func() ([]string, error)) ([]string, error) {
	var out []string
	if r.MaxRatio != "" {
		limit, err := strconv.ParseFloat(strings.TrimSpace(r.MaxRatio), 64)
		if err != nil || math.IsNaN(limit) {
			return nil, fmt.Errorf("tests.budget.max_test_to_prod_ratio is not a number: %s", showValue(r.MaxRatio))
		}
		tests, prod := float64(fp.TestLines), float64(fp.ProdLines)
		if limit > 0 && prod > 0 && tests > r.FreeLines && tests > limit*prod {
			out = append(out, fmt.Sprintf("over ratio test-lines=%d prod-lines=%d max=%s", fp.TestLines, fp.ProdLines, r.MaxRatio))
		}
	}
	if r.TicketFiles {
		var known []string
		loaded := false
		for _, p := range fp.NewTestFiles {
			if anyDir(p, auditSkipDirs) || !IsTicketNamed(p) {
				continue
			}
			if !loaded && candidates != nil {
				var err error
				if known, err = candidates(); err != nil {
					return nil, err
				}
				loaded = true
			}
			out = append(out, "over ticket-file "+p+" target="+FoldTarget(p, known))
		}
	}
	if r.TicketFuncs {
		for _, f := range fp.Funcs {
			// A moved or re-signed function is not a new one.
			if IsTestPath(f.Path) && flagRe.MatchString(f.Name) && !fp.RemovedFuncs[f.Name] {
				out = append(out, "over ticket-func "+f.Name+" file="+f.Path)
			}
		}
	}
	if r.JourneysOnly && len(r.Journeys) > 0 {
		for _, p := range fp.NewFiles {
			if !hasString(r.Journeys, p) && isBrowserSpec(p, r.Journeys) {
				out = append(out, "over browser-spec "+p)
			}
		}
	}
	return out, nil
}

// ── Guard tests ──────────────────────────────────────────────────────────────

// guardRe finds a test that walks the repo or parses source, so a run scoped to
// the touched package cannot miss it.
var guardRe = regexp.MustCompile(`filepath\.(Walk|WalkDir)|go/parser|go/ast|packages\.Load|os\.walk\(|os\.Walk\(|rglob\(|glob\.glob\(|ast\.parse\(|ts\.createProgram|readdirSync\(.*recursive|git ls-files` +
	`|for +[A-Za-z_][A-Za-z0-9_]* +in +([^ ;#]+ +)*([^ ;#,<>]*/[^ ;#,<>]*[*?]|[^ ;#,<>]*[*?][^ ;#,<>]*/)` +
	`|(^|[;&|(]) *find +[^|]*\| *(while|for|xargs)|<\(find +|for +[A-Za-z_][A-Za-z0-9_]* +in +\$\(find +`)

var guardNameRe = regexp.MustCompile(`^(.*_test\.go|test_.*\.py|.*_test\.py|.*\.(test|spec)\.(js|jsx|ts|tsx)|.*Test\.java|.*_spec\.rb|test-.*\.sh)$`)

// IsGuardName is true for a file name the guard discovery looks into.
func IsGuardName(p string) bool { return guardNameRe.MatchString(baseName(p)) }

// GuardTests are the repo-wide guard tests among the files, sorted, 50 at most.
func GuardTests(files iter.Seq[TreeFile]) []string {
	var out []string
	for f := range files {
		if !IsGuardName(f.Path) {
			continue
		}
		for _, line := range textLines(string(f.Data)) {
			if guardRe.MatchString(line) {
				out = append(out, f.Path)
				break
			}
		}
	}
	out = sortedUnique(out)
	if len(out) > 50 {
		out = out[:50]
	}
	return out
}

// ── Patterns from configuration ──────────────────────────────────────────────

// globRegexp is an anchored path glob: `**/` any directories, `*` within a
// segment, `?` one character.
func globRegexp(glob string) *regexp.Regexp {
	var b strings.Builder
	b.WriteByte('^')
	for i := 0; i < len(glob); {
		switch {
		case strings.HasPrefix(glob[i:], "**/"):
			b.WriteString("(.*/)?")
			i += 3
		case glob[i] == '*':
			for i < len(glob) && glob[i] == '*' {
				i++
			}
			b.WriteString("[^/]*")
		case glob[i] == '?':
			b.WriteString("[^/]")
			i++
		default:
			_, n := utf8.DecodeRuneInString(glob[i:])
			b.WriteString(regexp.QuoteMeta(glob[i : i+n]))
			i += n
		}
	}
	b.WriteByte('$')
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil // a glob that is not valid UTF-8 fits nothing
	}
	return re
}

// compileERE compiles a POSIX extended regex, as grep -E reads one, for matching
// single lines. Lines of the pattern are alternatives.
func compileERE(pattern string) (*regexp.Regexp, error) {
	var alts []string
	for _, p := range strings.Split(pattern, "\n") {
		t, err := translateERE(p)
		if err != nil {
			return nil, err
		}
		alts = append(alts, "(?:"+t+")")
	}
	return regexp.Compile(strings.Join(alts, "|"))
}

var intervalRe = regexp.MustCompile(`^\{([0-9]*)(,?)([0-9]*)\}`)

func translateERE(p string) (string, error) {
	out := ""
	atom := -1        // where the last atom starts in out, -1 for none
	repeated := false // that atom already carries a quantifier
	var groups []int
	literal := func(s string) {
		atom, repeated = len(out), false
		out += regexp.QuoteMeta(s)
	}
	raw := func(s string) {
		atom, repeated = len(out), false
		out += s
	}
	repeat := func(q string) {
		if repeated { // `a+?` is (a+)? here, not a lazy quantifier
			out = out[:atom] + "(?:" + out[atom:] + ")"
		}
		out += q
		repeated = true
	}
	for i := 0; i < len(p); {
		switch c := p[i]; c {
		case '\\':
			if i+1 == len(p) {
				return "", errors.New("trailing backslash")
			}
			switch e := p[i+1]; {
			case e == 'w':
				raw("[A-Za-z0-9_]")
			case e == 'W':
				raw("[^A-Za-z0-9_]")
			case e == 's':
				raw("[[:space:]]")
			case e == 'S':
				raw("[^[:space:]]")
			case e == 'b' || e == '<' || e == '>':
				raw(`\b`)
			case e == 'B':
				raw(`\B`)
			case e >= '1' && e <= '9':
				return "", errors.New("back-reference")
			default:
				_, n := utf8.DecodeRuneInString(p[i+1:])
				literal(p[i+1 : i+1+n])
				i += n - 1
			}
			i += 2
		case '[':
			class, n, err := translateBracket(p[i:])
			if err != nil {
				return "", err
			}
			raw(class)
			i += n
		case '(':
			groups = append(groups, len(out))
			out += "(?:"
			atom, repeated = -1, false
			i++
		case ')':
			if len(groups) == 0 {
				return "", errors.New("unmatched )")
			}
			out += ")"
			atom, repeated = groups[len(groups)-1], false
			groups = groups[:len(groups)-1]
			i++
		case '|':
			out += "|"
			atom, repeated = -1, false
			i++
		case '*', '+', '?':
			if atom >= 0 { // at the start of an expression it is ignored
				repeat(string(c))
			}
			i++
		case '{':
			m := intervalRe.FindStringSubmatch(p[i:])
			if atom < 0 || m == nil || m[1] == "" && m[3] == "" {
				literal("{")
				i++
				continue
			}
			low := m[1]
			if low == "" {
				low = "0"
			}
			repeat("{" + low + m[2] + m[3] + "}")
			i += len(m[0])
		case '^', '$', '.':
			raw(string(c))
			i++
		default:
			_, n := utf8.DecodeRuneInString(p[i:])
			literal(p[i : i+n])
			i += n
		}
	}
	if len(groups) > 0 {
		return "", errors.New("unmatched (")
	}
	return out, nil
}

// translateBracket turns the bracket expression at the start of p into RE2's
// form and gives its length. A backslash inside one is a plain character.
func translateBracket(p string) (string, int, error) {
	out := "["
	i := 1
	if i < len(p) && p[i] == '^' {
		out += "^"
		i++
	}
	for start := i; i < len(p); {
		switch {
		case p[i] == ']' && i > start:
			return out + "]", i + 1, nil
		case p[i] == '[' && i+1 < len(p) && strings.IndexByte(":.=", p[i+1]) >= 0:
			kind := p[i+1]
			end := strings.Index(p[i+2:], string(kind)+"]")
			if end < 0 {
				return "", 0, errors.New("unmatched [")
			}
			body := p[i+2 : i+2+end]
			switch {
			case kind == ':':
				out += "[:" + body + ":]"
			case utf8.RuneCountInString(body) == 1:
				out += classChar(body)
			default:
				return "", 0, errors.New("unknown collating element")
			}
			i += end + 4
		case p[i] == '-' && i > start && i+1 < len(p) && p[i+1] != ']':
			out += "-"
			i++
		default:
			_, n := utf8.DecodeRuneInString(p[i:])
			out += classChar(p[i : i+n])
			i += n
		}
	}
	return "", 0, errors.New("unmatched [")
}

func classChar(s string) string {
	if len(s) == 1 && strings.Contains(`\]-^[`, s) {
		return `\` + s
	}
	return s
}

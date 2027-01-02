// Package criteria maps a spec's acceptance criteria to test evidence.
//
// It is the native port of Talos v0.29.0's scripts/pipeline-criteria.sh and the
// Python it calls. Everything read from an issue, a diff or a test run is data:
// this package compares it, counts it and quotes it, and never executes it. Git
// and the project's own commands are reached only through the typed callbacks of
// Engine.
//
// This file holds the text half: the criteria checklist, the Tests: line, the
// spec checks and the spec revision.
package criteria

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Kind is how a criterion is proven.
type Kind string

// The kinds a criterion's marker can name. An unmarked criterion is KindTest.
// A walk criterion is proven by QA's browser evidence, never by a test state.
const (
	KindWalk    Kind = "walk"
	KindTest    Kind = "test"
	KindSame    Kind = "same"
	KindCovered Kind = "covered"
	KindProse   Kind = "prose"
)

// Criterion is one checklist line of a spec.
type Criterion struct {
	ID   string // AC<n>, as written, or by position when no line carries an id
	Kind Kind
	Line int // 0-based index into the spec's lines
	// Start and End are the byte span of the kind marker in that line. Start is
	// -1 when the line has no marker, End is -1 when the marker is not closed.
	Start, End int
}

// Table is the parsed checklist of one spec.
type Table struct {
	Criteria []Criterion
	// Positional is true when no checklist line carries an AC<n> id, so the ids
	// are 1-based positions.
	Positional bool
	lines      []string
}

// spaceClass is Python's str whitespace as the inside of a character class.
const spaceClass = `\t-\r\x{1c}-\x{20}\x{85}\p{Z}`

// wordClass is Python's \w for str as the inside of a character class.
const wordClass = `\p{L}\p{N}_`

var (
	boxRe  = regexp.MustCompile(`^[ \t]*[-*][ \t]+\[[ xX]\][ \t]+`)
	itemRe = regexp.MustCompile("^[ \\t]*[-*][ \\t]+\\[[ xX]\\][ \\t]+[*`]*(AC[0-9]+)")
	markRe = regexp.MustCompile(`\((?:(test|prose|same|walk)[:)]|(covered):)`)
	leadRe = regexp.MustCompile("^(?:[*`]*AC[0-9]+[*`]*[:.]?[ \\t]*)?")
	tickRe = regexp.MustCompile("`[^`]*`")
)

func isPySpace(r rune) bool {
	return (r >= '\t' && r <= '\r') || (r >= 0x1c && r <= 0x20) || r == 0x85 ||
		unicode.In(r, unicode.Z)
}

func isPyWord(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r)
}

func pyStrip(s string) string { return strings.TrimFunc(s, isPySpace) }

func pyFields(s string) []string { return strings.FieldsFunc(s, isPySpace) }

// decodeText is Python's open(..., encoding='utf-8', errors='replace') with
// universal newlines: each ill-formed sequence is one U+FFFD.
func decodeText(raw []byte) string {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); {
		r, n := utf8.DecodeRune(raw[i:])
		if r != utf8.RuneError || n > 1 {
			b.WriteRune(r)
			i += n
			continue
		}
		b.WriteRune(utf8.RuneError)
		i += illFormed(raw[i:])
	}
	return universalNewlines(b.String())
}

// illFormed is the length of the maximal ill-formed subpart at the start of p.
func illFormed(p []byte) int {
	lo, hi, need := byte(0x80), byte(0xbf), 0
	switch c := p[0]; {
	case c >= 0xc2 && c <= 0xdf:
		need = 1
	case c >= 0xe0 && c <= 0xef:
		need = 2
		if c == 0xe0 {
			lo = 0xa0
		} else if c == 0xed {
			hi = 0x9f
		}
	case c >= 0xf0 && c <= 0xf4:
		need = 3
		if c == 0xf0 {
			lo = 0x90
		} else if c == 0xf4 {
			hi = 0x8f
		}
	}
	n := 1
	for ; need > 0 && n < len(p) && p[n] >= lo && p[n] <= hi; need-- {
		lo, hi = 0x80, 0xbf
		n++
	}
	return n
}

func universalNewlines(s string) string {
	if !strings.Contains(s, "\r") {
		return s
	}
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// splitlines is Python's str.splitlines.
func splitlines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch r {
		case '\n', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			out = append(out, s[start:i])
			i += n
			start = i
		case '\r':
			out = append(out, s[start:i])
			i += n
			if i < len(s) && s[i] == '\n' {
				i++
			}
			start = i
		default:
			i += n
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// textLines are the lines a line-based Unix tool reads: a last line with no
// newline counts, an empty text has none.
func textLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// closer is the index of the ")" that closes the "(" at start, else -1: a
// covered test name may hold parentheses of its own.
func closer(line string, start int) int {
	depth := 0
	for i := start; i < len(line); i++ {
		switch line[i] {
		case '(':
			depth++
		case ')':
			depth--
		}
		if depth == 0 {
			return i
		}
	}
	return -1
}

// kindOf reads the kind marker of a checklist line: the one directly after the
// id (or the checkbox), else the last one outside backticks and outside an
// earlier marker's parentheses.
func kindOf(line string) (Kind, int, int) {
	pos := len(boxRe.FindString(line))
	at := pos + len(leadRe.FindString(line[pos:]))
	name, start := "", -1
	if m := markRe.FindStringSubmatchIndex(line[at:]); m != nil && m[0] == 0 {
		name, start = markName(line[at:], m), at
	} else {
		quoted := tickRe.FindAllStringIndex(line, -1)
		inside := 0
		for _, m := range markRe.FindAllStringSubmatchIndex(line[pos:], -1) {
			s := pos + m[0]
			if s < inside || within(quoted, s) {
				continue
			}
			name, start = markName(line[pos:], m), s
			inside = closer(line, s) + 1
		}
	}
	if start < 0 {
		return KindTest, -1, -1
	}
	end := -1
	if name == string(KindCovered) {
		end = closer(line, start)
	} else if i := strings.IndexByte(line[start:], ')'); i >= 0 {
		end = start + i
	}
	if end >= 0 {
		end++
	}
	return Kind(name), start, end
}

func markName(s string, m []int) string {
	if m[2] >= 0 {
		return s[m[2]:m[3]]
	}
	return s[m[4]:m[5]]
}

func within(spans [][]int, at int) bool {
	for _, s := range spans {
		if s[0] <= at && at < s[1] {
			return true
		}
	}
	return false
}

func parseCriteria(lines []string) Table {
	t := Table{Positional: true, lines: lines}
	var boxes []int
	for i, line := range lines {
		if boxRe.MatchString(line) {
			boxes = append(boxes, i)
			if itemRe.MatchString(line) {
				t.Positional = false
			}
		}
	}
	for k, i := range boxes {
		id := "AC" + strconv.Itoa(k+1)
		if !t.Positional {
			m := itemRe.FindStringSubmatch(lines[i])
			if m == nil {
				continue
			}
			id = m[1]
		}
		kind, a, b := kindOf(lines[i])
		t.Criteria = append(t.Criteria, Criterion{ID: id, Kind: kind, Line: i, Start: a, End: b})
	}
	return t
}

// ParseCriteria reads the criteria checklist of a spec. A spec with no checklist
// gives an empty table; callers that need criteria must refuse that, never read
// it as "all covered".
func ParseCriteria(spec []byte) Table {
	return parseCriteria(strings.Split(decodeText(spec), "\n"))
}

// Count is how many criteria have one of the kinds.
func (t Table) Count(kinds ...Kind) int {
	n := 0
	for _, c := range t.Criteria {
		for _, k := range kinds {
			if c.Kind == k {
				n++
			}
		}
	}
	return n
}

// TestIDs are the ids of the (test) and (same) criteria, in spec order.
func (t Table) TestIDs() []string {
	var ids []string
	for _, c := range t.Criteria {
		if c.Kind == KindTest || c.Kind == KindSame {
			ids = append(ids, c.ID)
		}
	}
	return ids
}

// CoveredName is the test name in the id's (covered: <name>) marker.
func (t Table) CoveredName(id string) string {
	for _, c := range t.Criteria {
		if c.ID != id || c.Kind != KindCovered {
			continue
		}
		name := t.lines[c.Line]
		if c.End > 0 {
			name = name[:c.End-1]
		}
		from := c.Start + len("(covered:")
		if from > len(name) {
			from = len(name)
		}
		return pyStrip(strings.Trim(pyStrip(name[from:]), "`"))
	}
	return ""
}

// coveredMarker is the text of the id's (covered: ...) marker, backticks kept.
func (t Table) coveredMarker(id string) string {
	for _, c := range t.Criteria {
		if c.ID != id || c.Kind != KindCovered {
			continue
		}
		name := t.lines[c.Line]
		if c.End > 0 {
			name = name[:c.End-1]
		}
		from := c.Start + len("(covered:")
		if from > len(name) {
			from = len(name)
		}
		return pyStrip(name[from:])
	}
	return ""
}

const coveredBlanks = " \t\n\v\f\r"

// ParseCoveredList reads a covered marker's text as a list of names. An entry
// that starts with a backtick is one literal title, commas included; a plain
// entry runs to the next comma and may hold balanced inline backticks. bad is
// non-empty when a backticked entry, wherever it sits, is ambiguous: an
// unbalanced or empty pair, or text after the closing backtick before the next
// comma. A marker with no backticked entry keeps the legacy whole-text or
// comma-split reading, which the caller applies (nil, "").
func ParseCoveredList(marker string) (names []string, bad string) {
	quoted := false
	rest := marker
	for {
		rest = strings.TrimLeft(rest, coveredBlanks)
		var name string
		if strings.HasPrefix(rest, "`") {
			quoted = true
			end := strings.IndexByte(rest[1:], '`')
			if end < 1 {
				return nil, "unbalanced or empty backticks"
			}
			name, rest = rest[1:1+end], strings.TrimLeft(rest[end+2:], coveredBlanks)
			if rest != "" && rest[0] != ',' {
				return nil, "text after a backticked title"
			}
		} else {
			end := strings.IndexByte(rest, ',')
			if end < 0 {
				end = len(rest)
			}
			name, rest = strings.Trim(rest[:end], coveredBlanks), rest[end:]
		}
		names = append(names, name)
		if rest == "" {
			if !quoted {
				return nil, ""
			}
			return names, ""
		}
		rest = rest[1:]
	}
}

// IDs is the `ids` verb's output, one `AC<n> <kind>` line per criterion.
func (t Table) IDs() string {
	var b strings.Builder
	for _, c := range t.Criteria {
		fmt.Fprintf(&b, "%s %s\n", c.ID, c.Kind)
	}
	return b.String()
}

// MarkerRows is the `marker-rows` verb's output: the line index, id, kind and
// marker span of each criterion, tab-separated, the span in characters.
func (t Table) MarkerRows() string {
	var b strings.Builder
	chars := func(line string, at int) int {
		if at < 0 {
			return at
		}
		return utf8.RuneCountInString(line[:at])
	}
	for _, c := range t.Criteria {
		line := t.lines[c.Line]
		fmt.Fprintf(&b, "%d\t%s\t%s\t%d\t%d\n", c.Line, c.ID, c.Kind, chars(line, c.Start), chars(line, c.End))
	}
	return b.String()
}

// ── The Tests: line ──────────────────────────────────────────────────────────

// TestsLine is the parsed `Tests:` (or `Regression:`) line of a spec. A value is
// a path or a name filter, or the whole line is refused; it is never a command.
type TestsLine struct {
	Paths   []string
	Filters []string
	Refused string // the parser's reason, empty when the line is usable or absent
	Open    string // a line of the block that leaves a test file open
	Block   []int  // splitlines indexes of the label line and its list
}

// Found is true when the line names at least one path or filter.
func (t TestsLine) Found() bool { return len(t.Paths)+len(t.Filters) > 0 }

var (
	labelRes = map[string]*regexp.Regexp{
		"Tests":      labelLine("Tests"),
		"Regression": labelLine("Regression"),
	}
	nestedRe  = regexp.MustCompile(`^[` + spaceClass + `]+[-*+][` + spaceClass + `]+(.*)$`)
	bulletRe  = regexp.MustCompile(`^[` + spaceClass + `]*[-*+]([` + spaceClass + `]+)(.*)$`)
	checkRe   = regexp.MustCompile(`^\[[ xX]\][` + spaceClass + `]`)
	openRe    = regexp.MustCompile(`(?i)developer.{1,3}s (choosing|choice)|new or existing file`)
	spanRe    = regexp.MustCompile("`([^`]*)`")
	residueRe = regexp.MustCompile("[;|&$<>\\\\{}`]")
	bareSepRe = regexp.MustCompile(`[,` + spaceClass + `]+`)
	extRe     = regexp.MustCompile(`\.[A-Za-z0-9]+$`)
	pathRe    = regexp.MustCompile(`^[A-Za-z0-9_./()\[\]-]+$`)
	filterRe  = regexp.MustCompile(`^[A-Za-z0-9_|. -]+$`)

	runnerWords = wordSet("npm npx yarn pnpm bun deno node pytest python python3 py.test tox nox bash sh zsh dash env make cmake ninja go cargo mvn gradle gradlew ant dotnet jest vitest mocha ava ruby rake rspec bundle php phpunit composer perl prove swift sbt mix elixir")
)

func labelLine(label string) *regexp.Regexp {
	return regexp.MustCompile(`^[` + spaceClass + `]*(?:[-*+][` + spaceClass + `]+)?(?:\[[ xX]\][` +
		spaceClass + `]+)?\**` + label + `\**:\**[` + spaceClass + `]*(.*)$`)
}

func wordSet(s string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(s) {
		set[w] = true
	}
	return set
}

// showValue is a refused value made safe to print: printable ASCII, 60 at most.
func showValue(v string) string {
	var b strings.Builder
	n := 0
	for _, r := range v {
		if n == 60 {
			b.WriteString("...")
			break
		}
		if r < 32 || r >= 127 {
			r = '?'
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// listItem is the text of a bullet under a bare label. A `- [ ] ` checkbox is a
// criterion and ends the list.
func listItem(line string) (string, bool) {
	m := bulletRe.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	if !checkRe.MatchString(m[2]) {
		return m[2], true
	}
	// Two or more spaces before the box let the reference pattern step back
	// one, after which the box no longer follows directly.
	if utf8.RuneCountInString(m[1]) > 1 {
		return m[2], true
	}
	return "", false
}

// ParseTestsLine reads the spec's `Tests:` line.
func ParseTestsLine(spec []byte) TestsLine { return parseLabelled(spec, "Tests") }

// ParseRegressionLine reads the spec's `**Regression:**` line, the same parse.
func ParseRegressionLine(spec []byte) TestsLine { return parseLabelled(spec, "Regression") }

func parseLabelled(spec []byte, label string) TestsLine {
	var t TestsLine
	if !utf8.Valid(spec) {
		return t // text the strict reader cannot decode names no test
	}
	lines := splitlines(universalNewlines(string(spec)))
	rest, found := "", false
	for i, line := range lines {
		m := labelRes[label].FindStringSubmatch(line)
		if m == nil {
			continue
		}
		found = true
		rest = pyStrip(m[1])
		t.Block = append(t.Block, i)
		bare := strings.Trim(rest, "* ") == ""
		for k := i + 1; k < len(lines); k++ {
			text, ok := "", false
			if bare {
				text, ok = listItem(lines[k])
			} else if n := nestedRe.FindStringSubmatch(lines[k]); n != nil {
				text, ok = n[1], true
			}
			if !ok {
				break
			}
			rest += " " + pyStrip(text)
			t.Block = append(t.Block, k)
		}
		break
	}
	for _, k := range t.Block {
		if openRe.MatchString(lines[k]) {
			t.Open = showValue(pyStrip(lines[k]))
			break
		}
	}
	if !found || strings.Trim(rest, "* ") == "" {
		return t
	}
	refuse := func(reason, v string) TestsLine {
		if v != "" {
			reason += ": " + showValue(v)
		}
		return TestsLine{Refused: reason, Open: t.Open, Block: t.Block}
	}
	var items []string
	if spans := spanRe.FindAllStringSubmatch(rest, -1); spans != nil {
		residue := tickRe.ReplaceAllString(rest, " ")
		if residueRe.MatchString(residue) {
			return refuse("shell syntax beside the test list (move the note to its own line)", pyStrip(residue))
		}
		for _, s := range spans {
			items = append(items, s[1])
		}
	} else {
		items = bareSepRe.Split(strings.Trim(rest, "* "), -1)
	}
	for _, raw := range items {
		it := pyStrip(raw)
		if it == "" {
			continue
		}
		if strings.Contains(it, "..") {
			return refuse("path or filter contains ..", it)
		}
		if strings.Contains(it, "/") || extRe.MatchString(it) {
			switch {
			case !pathRe.MatchString(it):
				return refuse("test path has a character outside letters, digits, _ . / - ( ) [ ]", it)
			case strings.HasPrefix(it, "/") || strings.HasPrefix(it, "-"):
				return refuse("test path is absolute or starts with -", it)
			case strings.HasSuffix(it, "/"):
				return refuse("test path is a directory", it)
			}
			for strings.HasPrefix(it, "./") {
				it = it[2:]
			}
			if it != "" && !hasString(t.Paths, it) {
				t.Paths = append(t.Paths, it)
			}
			continue
		}
		words := pyFields(it)
		if !filterRe.MatchString(it) || strings.HasPrefix(it, "-") {
			return refuse("name filter outside [A-Za-z0-9_|. -] or starting with -", it)
		}
		for _, w := range words {
			if strings.HasPrefix(w, "-") {
				return refuse("name filter holds a flag", it)
			}
		}
		if len(words) > 0 && runnerWords[strings.ToLower(words[0])] {
			return refuse("a runner command, not a test path", it)
		}
		if !hasString(t.Filters, it) {
			t.Filters = append(t.Filters, it)
		}
	}
	if len(t.Paths) > 20 {
		return refuse("more than 20 test paths", "")
	}
	return t
}

func hasString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// ── spec-check ───────────────────────────────────────────────────────────────

func isPathByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' ||
		c == '_' || c == '/' || c == '-'
}

func isWordByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '_'
}

// namesPath is true when text holds name as a whole path: a sentence's full
// stop may follow it, a longer path may not.
func namesPath(text, name string) bool {
	for from := 0; from <= len(text)-len(name); {
		i := strings.Index(text[from:], name)
		if i < 0 {
			return false
		}
		a := from + i
		b := a + len(name)
		before := a == 0 || !(isPathByte(text[a-1]) || text[a-1] == '.')
		after := b == len(text) || !(isPathByte(text[b]) ||
			text[b] == '.' && b+1 < len(text) && isPathByte(text[b+1]))
		if before && after {
			return true
		}
		from = a + 1
	}
	return false
}

// lineIDs are the criterion ids a line names; a range names every id in it.
func lineIDs(line string) map[string]bool {
	found := map[string]bool{}
	digits := func(i int) int {
		for i < len(line) && line[i] >= '0' && line[i] <= '9' {
			i++
		}
		return i
	}
	ends := func(i int) bool { return i == len(line) || !isWordByte(line[i]) }
	for i := 0; i < len(line); {
		end := digits(i + 2)
		if !strings.HasPrefix(line[i:], "AC") || end == i+2 || i > 0 && isWordByte(line[i-1]) {
			i++
			continue
		}
		first := line[i+2 : end]
		dash := 0
		if strings.HasPrefix(line[end:], "-") {
			dash = 1
		} else if strings.HasPrefix(line[end:], "–") {
			dash = len("–")
		}
		if dash > 0 {
			from := end + dash
			if strings.HasPrefix(line[from:], "AC") {
				from += 2
			}
			if to := digits(from); to > from && ends(to) {
				last := line[from:to]
				found["AC"+first] = true
				found["AC"+last] = true
				a, errA := strconv.Atoi(first)
				b, errB := strconv.Atoi(last)
				if errB != nil {
					b = a + 100
				}
				for k := a; errA == nil && k < b && k < a+100; k++ {
					found["AC"+strconv.Itoa(k)] = true
				}
				i = to
				continue
			}
		}
		if ends(end) {
			found["AC"+first] = true
			i = end
			continue
		}
		i++
	}
	return found
}

// multiFile names the first (test)/(same) criterion tied to two or more of the
// Tests: paths, as `AC<n> names <k> Tests: files (...)`, else "".
func multiFile(spec []byte, tests TestsLine) string {
	for _, c := range criterionFiles(spec, tests) {
		if len(c.Paths) > 1 {
			return fmt.Sprintf("%s names %d Tests: files (%s)", c.ID, len(c.Paths), strings.Join(c.Paths, ", "))
		}
	}
	return ""
}

// criterionFile is a (test)/(same) criterion and the Tests: paths it names,
// none for a criterion that names no file.
type criterionFile struct {
	ID    string
	Paths []string
}

func criterionFiles(spec []byte, tests TestsLine) []criterionFile {
	var out []criterionFile
	lines := splitlines(decodeText(spec))
	block := map[int]bool{}
	for _, i := range tests.Block {
		block[i] = true
	}
	bases := make([]string, len(tests.Paths))
	seen := map[string]int{}
	for i, p := range tests.Paths {
		bases[i] = p[strings.LastIndex(p, "/")+1:]
		seen[bases[i]]++
	}
	ids := make([]map[string]bool, len(lines))
	for i, line := range lines {
		ids[i] = lineIDs(line)
	}
	for _, c := range parseCriteria(lines).Criteria {
		if c.Kind != KindTest && c.Kind != KindSame {
			continue
		}
		more := map[int]bool{}
		for k := c.Line + 1; k < len(lines); k++ {
			r, _ := utf8.DecodeRuneInString(lines[k])
			if lines[k] == "" || !isPySpace(r) || pyStrip(lines[k]) == "" || boxRe.MatchString(lines[k]) {
				break
			}
			more[k] = true
		}
		var hit []string
		for i, p := range tests.Paths {
			for k, line := range lines {
				alone := len(ids[k]) == 1 && ids[k][c.ID]
				if k != c.Line && (block[k] || !more[k] && !alone) {
					continue
				}
				if namesPath(line, p) || seen[bases[i]] == 1 && namesPath(line, bases[i]) {
					hit = append(hit, p)
					break
				}
			}
		}
		out = append(out, criterionFile{c.ID, hit})
	}
	return out
}

// The refusal slugs of spec-check.
const (
	SlugTestsLineRefused   = "tests-line-refused"
	SlugTestsLineMissing   = "tests-line-missing"
	SlugTestsLineOpen      = "tests-line-open"
	SlugCriterionMultiFile = "criterion-multi-file"
	SlugCoveredAmbiguous   = "covered-ambiguous"
	SlugCriteriaMissing    = "criteria-missing"
)

// SpecCheckResult is spec-check's answer.
type SpecCheckResult struct {
	OK     bool
	Slug   string // empty when OK
	Reason string
}

// Line is the one line spec-check prints.
func (r SpecCheckResult) Line() string {
	if r.OK {
		return "spec-check: ok"
	}
	return "spec-check: refused " + r.Slug + ": " + r.Reason
}

// ExitCode is 0 for a usable spec and 1 for a refusal.
func (r SpecCheckResult) ExitCode() int {
	if r.OK {
		return 0
	}
	return 1
}

// Comment is the plain comment `done pm` posts for a refusal, "" when OK. It
// carries no Talos marker, also when the refused text holds one.
func (r SpecCheckResult) Comment() string {
	if r.OK {
		return ""
	}
	how := "QA cannot run this spec's tests, so no developer work has started. The test file paths go on the `**Tests:**` line itself, in backticks, or in a bullet list right under a bare `**Tests:**` label (the list ends at the first blank line). A path holds letters, digits and _ . / - ( ) [ ] only, and nothing else sits on that line but an optional name filter, also in backticks; a note goes on a line of its own, and a test file is named, never left open."
	switch r.Slug {
	case SlugCriterionMultiFile:
		how = "A criterion spanning test files stops red-check after a developer round, so no developer work has started. Each `(test)` or `(same)` criterion names exactly one test file, in its text and in any line that names only its id: split a behaviour that spans files into one criterion per file."
	case SlugCoveredAmbiguous:
		how = "A `(covered: ...)` marker must name each test unambiguously, so no developer work has started. Put a title that holds a comma in backticks, one pair per title, and separate entries with commas. Balance the backticks and put no text between a closing backtick and the next comma."
	case SlugCriteriaMissing:
		how = "QA reads criteria only from checklist lines, so no developer work has started. A plain bullet is not one: each criterion line starts `- [ ] `, then its id and marker, as in `- [ ] AC1 (test) <criterion>`, `- [ ] AC2 (same: <why>) <criterion>` or `- [ ] AC3 (prose: <why>) <criterion>`."
	}
	return "**Spec check:** " + r.Slug + ": " + strings.ReplaceAll(r.Reason, "<!--", "<!- -") + "\n\n" +
		how + " PM: post the whole spec again as a new `**PM spec:**` comment with this fixed, then advance the label again.\n"
}

// SpecCheck answers whether qa-run would accept the spec's criteria and Tests:
// line. Text only.
func SpecCheck(spec []byte) SpecCheckResult {
	refused := func(slug, format string, a ...any) SpecCheckResult {
		return SpecCheckResult{Slug: slug, Reason: fmt.Sprintf(format, a...)}
	}
	tests := ParseTestsLine(spec)
	if tests.Refused != "" {
		return refused(SlugTestsLineRefused, "%s", tests.Refused)
	}
	table := ParseCriteria(spec)
	if len(table.Criteria) == 0 {
		return refused(SlugCriteriaMissing, "%s", "no criteria checklist (write each criterion as `- [ ] AC1 (test) <criterion>`)")
	}
	for _, c := range table.Criteria {
		if c.Kind != KindCovered {
			continue
		}
		if _, bad := ParseCoveredList(table.coveredMarker(c.ID)); bad != "" {
			return refused(SlugCoveredAmbiguous, "%s: ambiguous covered marker (%s); put a title that holds a comma in backticks, one pair per title", c.ID, bad)
		}
	}
	n := table.Count(KindTest, KindSame, KindCovered)
	if n > 0 && tests.Open != "" {
		return refused(SlugTestsLineOpen, "name the file, QA runs no file left open: %s", tests.Open)
	}
	if n > 0 && !tests.Found() {
		return refused(SlugTestsLineMissing, "%d test criteria and no usable Tests: line (put the test paths on the Tests: line or in a bullet list right under it)", n)
	}
	if len(tests.Paths) > 1 {
		if multi := multiFile(spec, tests); multi != "" {
			return refused(SlugCriterionMultiFile, "%s: give each (test)/(same) criterion exactly one test file", multi)
		}
	}
	return SpecCheckResult{OK: true}
}

// ── The spec document ────────────────────────────────────────────────────────

// ErrSpecUnreadable is a `view-issue --spec` answer that is not the JSON object
// it should be. It never reads as an empty spec.
var ErrSpecUnreadable = errors.New("spec document unreadable")

// loneSurrogate finds a \ud800-\udfff escape without its pair, which no UTF-8
// text can hold.
func loneSurrogate(raw []byte) bool {
	unit := func(i int) (int64, bool) {
		if i+6 > len(raw) || raw[i] != '\\' || raw[i+1] != 'u' {
			return 0, false
		}
		v, err := strconv.ParseInt(string(raw[i+2:i+6]), 16, 32)
		return v, err == nil
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		v, ok := unit(i)
		if !ok {
			i++ // the escaped character, which may be a backslash
			continue
		}
		i += 5
		if v < 0xd800 || v > 0xdfff {
			continue
		}
		low, ok := unit(i + 1)
		if v > 0xdbff || !ok || low < 0xdc00 || low > 0xdfff {
			return true
		}
		i += 6
	}
	return false
}

// decodeJSON reads exactly one JSON value, numbers as json.Number.
func decodeJSON(raw []byte) (any, error) {
	if !utf8.Valid(raw) || loneSurrogate(raw) {
		return nil, errors.New("not valid UTF-8 JSON")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("text after the JSON value")
	}
	return v, nil
}

// SpecText is the spec in a `view-issue <n> --spec` document: the latest PM spec
// comment, else the issue body. The provider has vetted who wrote the comment;
// here a comment counts only when `**PM spec` starts one of its first two
// non-blank lines.
func SpecText(document []byte) (string, error) {
	v, err := decodeJSON(document)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrSpecUnreadable, err)
	}
	doc, ok := v.(map[string]any)
	if !ok {
		return "", ErrSpecUnreadable
	}
	text, found := "", false
	switch comments := doc["comments"].(type) {
	case nil:
	case []any:
		for _, c := range comments {
			m, _ := c.(map[string]any)
			body, _ := m["body"].(string)
			seen := 0
			for _, line := range splitlines(body) {
				if pyStrip(line) == "" {
					continue
				}
				if strings.HasPrefix(strings.TrimLeftFunc(line, isPySpace), "**PM spec") {
					text, found = body, true
					break
				}
				if seen++; seen == 2 {
					break
				}
			}
		}
	default:
		return "", ErrSpecUnreadable
	}
	if !found {
		text, _ = doc["body"].(string)
	}
	return text, nil
}

// ── spec-usable: text faults and warnings ────────────────────────────────────

var suiteRes = compileAll(
	// a test or assertion that is skipped, removed, deleted, weakened
	`\b(no|none of the|not any|never|nor)\b[^.;]{0,30}\b(tests?|assertions?)\b[^.;]{0,30}\b(is|are|be|gets?|was|were)\b[^.;]{0,15}\b(skipped|removed|deleted|disabled|weakened|dropped|ignored|renamed)\b`,
	`\b(tests?|assertions?)\b[^.;]{0,30}\b(is|are) not\b[^.;]{0,10}\b(skipped|removed|deleted|disabled|weakened|dropped|ignored|renamed)\b`,
	`\b(without|never|not)[`+spaceClass+`]+(skipping|removing|deleting|disabling|weakening|dropping|renaming)\b[^.;]{0,25}\b(tests?|assertions?)\b`,
	// test names or count
	`\b(number|count) of ([a-z0-9]+ )?(tests?|assertions?)\b[^.;]{0,30}\b(unchanged|same|stays|remains|does not change|is not changed)\b`,
	`\b(tests?|assertions?) (count|number)\b[^.;]{0,20}\b(unchanged|same|stays|remains)\b`,
	`\bsame (number|count) of\b[^.;]{0,15}\b(tests?|assertions?)\b`,
	`\bsame ([a-z0-9]+ )?tests? names?\b`,
	`\btests?\b[^.;]{0,30}\b(keep|keeps|retain|retains|have|has)\b[^.;]{0,15}\bsame\b[^.;]{0,15}\b(names?|count|number)\b`,
	`\btests? names?\b[^.;]{0,25}\b(unchanged|same|stay|remain|not (changed|renamed))\b`,
	// the diff
	`\bgit diff\b`,
	`\b(diff|pr|patch|change|commit|branch)\b[^.;]{0,25}\b(touches|modifies|changes|edits|lists|contains)\b[^.;]{0,5}\bonly\b`,
	`\bfiles? (touched|changed|modified) (by|in) the (pr|change|diff|commit|patch)\b`,
	`\bonly (these|the following|those|the listed) files (are |is )?(touched|changed|modified)\b`,
	// lint, format, type-check clean
	`\b(lint|linting|type-?check(ing|s)?|shellcheck|eslint|prettier|format check)\b[^.;]{0,30}\b(clean|passes|pass|green|succeeds|is ok|are ok|no (errors|warnings))\b`,
)

var (
	suiteItemRe = regexp.MustCompile(`^[` + spaceClass + `]*[-*][` + spaceClass + `]+\[[ xX]\][` + spaceClass + `]+(.*)`)
	suiteIDRe   = regexp.MustCompile("^[*`]*(AC[0-9]+)")
	markSpanRe  = regexp.MustCompile("`[^`]*\\((?:test|same|prose)[:)][^`]*`")
	dquoteRe    = regexp.MustCompile(`"[^"]*"|“[^”]*”`)
	newFileRe   = regexp.MustCompile(`^[[:space:]]*\**New file\**:\**[[:space:]]*[^[:space:]*]`)
	testCapRe   = regexp.MustCompile(`^[[:space:]]*\**Test cap\**:\**[[:space:]]*[^[:space:]*]`)
	digitsRe    = regexp.MustCompile(`^[0-9]+$`)
)

func compileAll(patterns ...string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(patterns))
	for i, p := range patterns {
		out[i] = regexp.MustCompile(p)
	}
	return out
}

// asciiWords replaces each non-ASCII word character with "_", so that RE2's
// ASCII \b falls where Python's Unicode \b does.
func asciiWords(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= utf8.RuneSelf && isPyWord(r) {
			return '_'
		}
		return r
	}, s)
}

// ownWords is a criterion's own wording: quoted examples, parentheticals and
// code spans other than a `git diff` one are dropped.
func ownWords(t string) string {
	t = markSpanRe.ReplaceAllString(t, " ")
	t = dquoteRe.ReplaceAllString(t, " ")
	var flat strings.Builder
	depth := 0
	for _, r := range t {
		switch {
		case r == '(':
			depth++
		case r == ')':
			if depth > 0 {
				depth--
			}
		case depth == 0:
			flat.WriteRune(r)
		}
	}
	t = flat.String()
	var b strings.Builder
	for i := 0; i < len(t); {
		if t[i] == '`' && !strings.HasPrefix(strings.TrimLeftFunc(t[i+1:], isPySpace), "git diff") {
			if j := strings.IndexByte(t[i+1:], '`'); j >= 0 {
				b.WriteByte(' ')
				i += j + 2
				continue
			}
		}
		b.WriteByte(t[i])
		i++
	}
	return asciiWords(strings.ToLower(strings.ReplaceAll(b.String(), "`", "")))
}

// SuiteCriteria are the ids of the (test)/(same) criteria that describe the test
// suite or the diff instead of behaviour: no test id can carry them.
func SuiteCriteria(spec []byte) []string {
	kinds := map[string]Kind{}
	for _, c := range ParseCriteria(spec).Criteria {
		kinds[c.ID] = c.Kind
	}
	type item struct{ id, text string }
	var items []item
	explicit := false
	for _, line := range splitlines(decodeText(spec)) {
		m := suiteItemRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		it := item{text: m[1]}
		if a := suiteIDRe.FindStringSubmatch(m[1]); a != nil {
			it.id = a[1]
			explicit = true
		}
		items = append(items, it)
	}
	var out []string
	for n, it := range items {
		if !explicit {
			it.id = "AC" + strconv.Itoa(n+1)
		}
		if it.id == "" || kinds[it.id] != KindTest && kinds[it.id] != KindSame {
			continue
		}
		words := ownWords(it.text)
		for _, re := range suiteRes {
			if re.MatchString(words) {
				out = append(out, it.id)
				break
			}
		}
	}
	return out
}

func anyLine(re *regexp.Regexp, text string) bool {
	for _, line := range textLines(text) {
		if re.MatchString(line) {
			return true
		}
	}
	return false
}

// SpecWarnings are the advisory lines of spec-usable on a usable spec. They
// change no verdict.
func SpecWarnings(issue string, spec []byte) []string {
	var out []string
	text := string(spec)
	if !anyLine(newFileRe, text) {
		for _, p := range ParseTestsLine(spec).Paths {
			if holdsNumber(p[strings.LastIndex(p, "/")+1:], issue) {
				out = append(out, "spec-usable: warning ticket-named-test-file "+p+" (name it by behaviour, or give a New file: reason line)")
			}
		}
	}
	if n := ParseCriteria(spec).Count(KindTest); n > 3 && !anyLine(testCapRe, text) {
		out = append(out, fmt.Sprintf("spec-usable: warning test-cap %d (test) criteria, more than 3 and no Test cap: reason line", n))
	}
	return out
}

// holdsNumber is true when s holds n as a whole run of digits.
func holdsNumber(s, n string) bool {
	digit := func(i int) bool { return i >= 0 && i < len(s) && s[i] >= '0' && s[i] <= '9' }
	for from := 0; n != "" && from < len(s); {
		i := strings.Index(s[from:], n)
		if i < 0 {
			return false
		}
		a := from + i
		if !digit(a-1) && !digit(a+len(n)) {
			return true
		}
		from = a + 1
	}
	return false
}

// textFault is the spec's own fault in spec-usable's words, "" for none. The
// batch-members fault needs the provider and is Engine.SpecUsable's.
func textFault(issue string, spec []byte, mapping bool) (string, []string) {
	if len(spec) == 0 {
		return "unreadable for issue #" + issue, nil
	}
	table := ParseCriteria(spec)
	if len(table.Criteria) == 0 {
		return "no criteria checklist", nil
	}
	if mapping {
		tests := ParseTestsLine(spec)
		if tests.Refused != "" {
			return "Tests: line refused (" + tests.Refused + ")", nil
		}
		if n := table.Count(KindTest, KindSame, KindCovered); n > 0 && !tests.Found() {
			return fmt.Sprintf("%d test criteria and no Tests: line", n), nil
		}
	}
	if !utf8.Valid(spec) {
		return "suite check failed", nil
	}
	if ids := SuiteCriteria(spec); len(ids) > 0 {
		return fmt.Sprintf("%d criteria describe the test suite or the diff, not behaviour", len(ids)), ids
	}
	return "", nil
}

// batchFault is the first batch member no checklist line of the spec names.
func batchFault(spec []byte, members []string) string {
	for _, m := range members {
		re := regexp.MustCompile(`^[[:space:]]*[-*][[:space:]]+\[[ xX]\].*#` + m + `([^0-9]|$)`)
		if !anyLine(re, string(spec)) {
			return "batch member #" + m + " has no criterion"
		}
	}
	return ""
}

// ── revise-spec ──────────────────────────────────────────────────────────────

// KindMismatch is a red-check finding: the kind the criterion should have.
type KindMismatch struct {
	ID   string
	Want Kind // KindSame or KindTest
}

var mismatchRe = regexp.MustCompile(`^kind-mismatch (AC[0-9]+) want=(same|test)$`)

// ParseMismatches reads the `kind-mismatch` lines of red-check's output, the
// first one for each id; every other line is ignored.
func ParseMismatches(output string) []KindMismatch {
	var out []KindMismatch
	seen := map[string]bool{}
	for _, line := range strings.Split(universalNewlines(output), "\n") {
		if m := mismatchRe.FindStringSubmatch(pyStrip(line)); m != nil && !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, KindMismatch{ID: m[1], Want: Kind(m[2])})
		}
	}
	return out
}

const (
	sameMarker = "(same: green at the red commit, found by red-check)"
	pmLead     = "**PM spec:**"
)

// ReviseSpec is the spec with each finding's kind marker flipped, led by the
// line saying the driver revised it. Every other byte is unchanged. A finding
// that names no flippable criterion is an error and nothing is applied. A
// finding for a walk criterion, or for a criterion already of the wanted kind,
// is stale: when nothing is left to revise the result is "" with no error.
func ReviseSpec(spec string, findings []KindMismatch) (string, error) {
	if len(findings) == 0 {
		return "", errors.New("revise-spec: no finding to apply")
	}
	want := map[string]Kind{}
	for _, f := range findings {
		want[f.ID] = f.Want
	}
	lines := strings.Split(spec, "\n")
	table := parseCriteria(lines)
	done := map[string]bool{}
	// A stale finding is no work: a walk is never flipped, and a criterion
	// already of the wanted kind was revised by an earlier pass.
	settled := map[string]bool{}
	for _, c := range table.Criteria {
		kind, wanted := want[c.ID]
		if !wanted || done[c.ID] || settled[c.ID] {
			continue
		}
		if c.Kind == KindWalk || c.Kind == kind && c.Start >= 0 {
			settled[c.ID] = true
			continue
		}
		line := lines[c.Line]
		if c.Start < 0 {
			// Only a positional line may lack a marker; it reads as (test).
			if !table.Positional || kind != KindSame {
				continue
			}
			at := len(boxRe.FindString(line))
			lines[c.Line] = line[:at] + sameMarker + " " + line[at:]
			done[c.ID] = true
			continue
		}
		from, marker := KindSame, "(test)"
		if kind == KindSame {
			from, marker = KindTest, sameMarker
		}
		if c.End < 0 || c.Kind != from {
			continue
		}
		lines[c.Line] = line[:c.Start] + marker + line[c.End:]
		done[c.ID] = true
	}
	var missed, why []string
	for _, f := range findings {
		switch {
		case settled[f.ID] && !done[f.ID]:
		case !done[f.ID]:
			missed = append(missed, f.ID)
		case f.Want == KindSame:
			why = append(why, f.ID+" is (same) (green at the red commit)")
		default:
			why = append(why, f.ID+" is (test) (red at the red commit)")
		}
	}
	if len(missed) > 0 {
		return "", errors.New("revise-spec: not a flippable criterion line: " + strings.Join(missed, " "))
	}
	if len(why) == 0 {
		return "", nil
	}
	text := strings.Join(lines, "\n")
	note := pmLead + " revised by the driver after red-check: " + strings.Join(why, ", ") + "\n\n"
	pos, seen := 0, 0
	for _, line := range lines {
		if pyStrip(line) != "" {
			if seen++; seen > 2 {
				break
			}
			if body := strings.TrimLeftFunc(line, isPySpace); strings.HasPrefix(body, pmLead) {
				at := pos + len(line) - len(body)
				rest := strings.TrimLeft(text[at+len(pmLead):], " \t")
				return text[:at] + note + strings.TrimPrefix(rest, "\n"), nil
			}
		}
		pos += len(line) + 1
	}
	return note + text, nil
}

// ── Labels in a test file ────────────────────────────────────────────────────

var (
	scopeLabelRe = regexp.MustCompile(`(["']|(ok|FAIL)[[:space:]]+)AC[0-9]+([^A-Za-z0-9_]|$)`)
	acIDRe       = regexp.MustCompile(`AC[0-9]+`)
	caseLabelRe  = regexp.MustCompile(`(["']|(?:ok|FAIL)[` + spaceClass + `]+)(AC[0-9]+)`)
	goTestRe     = regexp.MustCompile(`^[` + spaceClass + `]*func[` + spaceClass + `]+(Test[` + wordClass + `]*)[` + spaceClass + `]*\(`)
)

// nameKeys are the fields whose quoted value is a test name.
var nameKeys = map[string]bool{"name": true, "desc": true, "description": true, "title": true, "label": true, "case": true, "test": true, "id": true}

// isDataString reports whether the quote at line[at] opens a value assigned to
// a variable or held in a field that is not a test-name field (`want := "AC1"`,
// `Evidence: "AC1"`, `got == "AC1"`): fixture text, not a label. A match that
// does not start with a quote is never data.
func isDataString(line string, at int) bool {
	if c := line[at]; c != '"' && c != '\'' {
		return false
	}
	before := strings.TrimRightFunc(line[:at], unicode.IsSpace)
	n := len(before)
	if n == 0 || (before[n-1] != '=' && before[n-1] != ':') {
		return false
	}
	if n >= 2 && strings.IndexByte("=:!<>", before[n-2]) >= 0 {
		return true // :=, ==, !=: never a name key
	}
	key := strings.TrimRight(strings.TrimRightFunc(before[:n-1], unicode.IsSpace), "\"'`")
	end := len(key)
	for end > 0 && isWordByte(key[end-1]) {
		end--
	}
	return !nameKeys[strings.ToLower(key[end:])]
}

// labelledIDs are the ids that start a label on the lines, in order, once each:
// the id comes first in a quoted string or right after ok/FAIL.
func labelledIDs(lines []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, line := range lines {
		for _, loc := range scopeLabelRe.FindAllStringIndex(line, -1) {
			if isDataString(line, loc[0]) {
				continue
			}
			if id := acIDRe.FindString(line[loc[0]:loc[1]]); !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	return out
}

// caseSelector is one runner selector: a flag and its pattern.
type caseSelector struct{ Flag, Pattern string }

// caseSelectors turns the in-scope ids of a test file into runner selectors, nil
// when the file has to run whole. mode is "go", or the flag letter of a JS
// runner. scope holds the 1-based in-scope lines, empty for every line.
func caseSelectors(mode string, ids []string, scope map[int]bool, source []byte) []caseSelector {
	if !utf8.Valid(source) {
		return nil
	}
	lines := strings.Split(universalNewlines(string(source)), "\n")
	first := map[string]int{}
	for n, line := range lines {
		if len(scope) > 0 && !scope[n+1] {
			continue
		}
		for _, m := range caseLabelRe.FindAllStringSubmatchIndex(line, -1) {
			if m[1] < len(line) && isWordByte(line[m[1]]) {
				continue
			}
			if isDataString(line, m[0]) {
				continue
			}
			if c := line[m[0]]; c != '"' && c != '\'' {
				if r, size := utf8.DecodeLastRuneInString(line[:m[0]]); size > 0 && isPyWord(r) {
					continue
				}
			}
			if id := line[m[4]:m[5]]; hasString(ids, id) {
				if _, ok := first[id]; !ok {
					first[id] = n
				}
			}
		}
	}
	for _, id := range ids {
		if _, ok := first[id]; !ok {
			return nil
		}
	}
	if mode != "go" {
		words := make([]string, len(ids))
		for i, id := range ids {
			words[i] = `\b` + id + `\b`
		}
		return []caseSelector{{Flag: "-" + mode, Pattern: strings.Join(words, "|")}}
	}
	byFunc := map[string][]string{}
	var order []string
	for _, id := range ids {
		name := ""
		for n := first[id]; n >= 0 && name == ""; n-- {
			if m := goTestRe.FindStringSubmatch(lines[n]); m != nil {
				name = m[1]
			}
		}
		if name == "" {
			return nil
		}
		if byFunc[name] == nil {
			order = append(order, name)
		}
		byFunc[name] = append(byFunc[name], id)
	}
	var out []caseSelector
	for _, name := range order {
		pattern := byFunc[name][0]
		if len(byFunc[name]) > 1 {
			pattern = "(" + strings.Join(byFunc[name], "|") + ")"
		}
		out = append(out, caseSelector{Flag: "-run", Pattern: "^" + name + "$/^" + pattern + "([^0-9]|$)"})
	}
	return out
}

// sortedUnique is LC_ALL=C sort -u.
func sortedUnique(list []string) []string {
	sort.Strings(list)
	var out []string
	for i, s := range list {
		if i == 0 || s != list[i-1] {
			out = append(out, s)
		}
	}
	return out
}

package bookkeeping

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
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

// ── the final message of a stage ────────────────────────────────────────────

// Verdicts are the verdict words a role may report, without BLOCKED, which
// every role may. A role with none answers with a document.
func Verdicts(role string) []string {
	switch role {
	case "validator":
		return []string{"CONFIRMED", "ALREADY_FIXED", "DUPLICATE", "NEEDS_MORE_INFO", "SECURITY_THREAT"}
	case "developer":
		return []string{"PR_OPENED", "BLOCKED"}
	case "qa":
		return []string{"PASS", "FAIL", "RESTAMP_PASS", "RESTAMP_FAIL"}
	case "reviewer":
		return []string{"APPROVED", "CHANGES", "RESTAMP_PASS", "RESTAMP_FAIL"}
	case "security", "adversarial":
		return []string{"CLEAR", "FINDINGS", "RESTAMP_PASS", "RESTAMP_FAIL"}
	case "docs":
		return []string{"RESTAMP_PASS", "RESTAMP_FAIL"}
	}
	return nil
}

// resultVerdicts are the words a structured result may use: a first pass cannot
// claim a re-stamp.
func resultVerdicts(role, shape string) []string {
	if shape == "restamp" {
		return []string{"RESTAMP_PASS", "RESTAMP_FAIL"}
	}
	var out []string
	for _, v := range Verdicts(role) {
		if strings.HasPrefix(v, "RESTAMP") {
			break
		}
		out = append(out, v)
	}
	return out
}

// Answer is what a final message says.
type Answer struct {
	// Verdict is a word of the role's list, BLOCKED, or empty for a role that
	// answers with a document.
	Verdict string

	// PR is the pull request a developer's PR_OPENED names.
	PR int

	// Explicit marks a message whose first line is `BLOCKED: <reason>`. Such a
	// message is never overridden by what the provider shows.
	Explicit bool
}

// ErrNoVerdict is a final message of a verdict stage without a verdict line of
// that stage. It is never guessed from prose.
var ErrNoVerdict = errors.New("bookkeeping: the final message has no verdict line of this stage")

var (
	prURL      = regexp.MustCompile(`https?://[^ <>()"\n]+/(?:pull|[a-z-]+/[a-z-]+/pull)/[0-9]+`)
	prNumber   = regexp.MustCompile(`.*/pull/([0-9]+)`)
	prWord     = regexp.MustCompile(`(?m)(?:^|[^A-Za-z0-9_\n])pr=([0-9]+)(?:[^A-Za-z0-9_\n]|$)`)
	verdictTag = regexp.MustCompile(`^([A-Z_]+):`)
)

// ParseAnswer reads a stage's final message. The first non-blank line
// `BLOCKED: <reason>` blocks any role. Otherwise the verdict is the first line
// whose first word is `<WORD>:` with WORD on the role's own list; a later
// verdict, a word of another role and a word inside a line count for nothing.
// A developer's answer is its first pull request address, or the word
// `pr=<digits>`; with neither it is BLOCKED.
func ParseAnswer(role, shape string, message []byte) (Answer, error) {
	return parseAnswer(role, shape, message, "")
}

// parseAnswer reads the verdict out of a stage's own final message. It is the
// untrusted channel: it scans free text, so it decides what a stage *said*, and
// never what happened. A disposition is classified from Evidence alone, which
// only Read can produce (#1789 AC1).
func parseAnswer(role, shape string, message []byte, repo string) (Answer, error) {
	text := string(message)
	if strings.HasPrefix(openingLine(text), "BLOCKED:") {
		return Answer{Verdict: "BLOCKED", Explicit: true}, nil
	}
	switch role {
	case "pm", "planner", "threat", "designer":
		return Answer{}, nil
	case "docs":
		if shape != "restamp" {
			return Answer{}, nil
		}
	case "developer":
		if n := answeredPR(text, repo); n > 0 {
			return Answer{Verdict: "PR_OPENED", PR: n}, nil
		}
		return Answer{Verdict: "BLOCKED"}, nil
	}
	known := Verdicts(role)
	for _, line := range strings.FieldsFunc(text, newline) {
		if m := verdictTag.FindStringSubmatch(lstrip(line)); m != nil && contains(known, m[1]) {
			return Answer{Verdict: m[1]}, nil
		}
	}
	return Answer{}, ErrNoVerdict
}

func newline(r rune) bool { return r == '\n' || r == '\r' }

// answeredPR is the pull request a developer's message names, 0 for none. With
// repo set only an address below it counts.
func answeredPR(text, repo string) int {
	for _, address := range prURL.FindAllString(text, -1) {
		if repo != "" && !strings.HasPrefix(strings.ToLower(address), strings.ToLower(strings.TrimRight(repo, "/"))+"/") {
			continue
		}
		if m := prNumber.FindStringSubmatch(address); m != nil {
			if n := positive(m[1]); n > 0 {
				return n
			}
		}
		if repo == "" {
			break
		}
	}
	if m := prWord.FindStringSubmatch(text); m != nil {
		return positive(m[1])
	}
	return 0
}

func positive(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return 0
	}
	return n
}

// asciiSpace is what [[:space:]] matches.
const asciiSpace = " \t\n\v\f\r"

// openingLine is the first line that is not blank, without its leading blanks.
func openingLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.Trim(line, asciiSpace) != "" {
			return strings.TrimLeft(line, asciiSpace)
		}
	}
	return ""
}

var (
	rateAtEnd = regexp.MustCompile(`^.*[ \t\v\f\r](rate-limited reset=[0-9]{1,12})[ \t\v\f\r]*$`)
	rateAlone = regexp.MustCompile(`(?m)^[ \t\v\f\r]*(rate-limited reset=[0-9]{1,12})[ \t\v\f\r]*$`)
	ciVerdict = regexp.MustCompile(`(?m)^[ \t\v\f\r]*(?:PASS|FAIL|RESTAMP_PASS|RESTAMP_FAIL):.*$`)
	ciPending = regexp.MustCompile(`^[ \t\v\f\r]*FAIL:[ \t\v\f\r]+ci-pending(?:[ \t\v\f\r]|$)`)
)

// RateMarker is the provider's rate-limit marker of a message that opens with
// `BLOCKED:`: at the end of that line, or on a line of its own.
func RateMarker(message []byte) (string, bool) {
	text := string(message)
	opening := openingLine(text)
	if !strings.HasPrefix(opening, "BLOCKED:") {
		return "", false
	}
	if m := rateAtEnd.FindStringSubmatch(opening); m != nil {
		return m[1], true
	}
	if m := rateAlone.FindStringSubmatch(text); m != nil {
		return m[1], true
	}
	return "", false
}

// SlotEnding is the ending of a stage whose verification got no slot:
// verify-slot, stop-requested, or empty.
func SlotEnding(message []byte) string {
	opening := openingLine(string(message))
	switch {
	case strings.HasPrefix(opening, "BLOCKED: environment: verify-slot"):
		return "verify-slot"
	case strings.HasPrefix(opening, "BLOCKED: environment: stop-requested"):
		return "stop-requested"
	}
	return ""
}

// CIPending says that QA's verdict line is `FAIL: ci-pending`, the fixed marker
// of a required check that was still pending. Prose elsewhere never counts.
func CIPending(message []byte) bool {
	return ciPending.MatchString(ciVerdict.FindString(string(message)))
}

// ── a structured result ─────────────────────────────────────────────────────

const resultLimit = 48 * 1024

// Dispatch is the identity of a stage that answers with one JSON object.
type Dispatch struct {
	// ID, Head and Epoch are what the driver recorded at the stage's start.
	ID    string
	Head  string
	Epoch string

	// Context is the input identity taken before the stage started.
	Context string
}

// Judgment is a structured result that was read in full.
type Judgment struct {
	Verdict string

	// Head and Rows are what the result was read at and what it stands on. They
	// are what a disposition is classified from (#1789): prose is never
	// evidence, and a judgment that carries no head carries no evidence.
	Head string
	Rows []string

	// Body is the comment the driver posts for the stage.
	Body []byte

	// Digest is the SHA-256 of Body. Key identifies what was found, whatever
	// the head, so that the same finding at a later head is recognised.
	Digest string
	Key    string
}

func sum(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// resultFields reads a JSON object and refuses a second value for one name.
func resultFields(raw []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	open, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := open.(json.Delim); !ok || d != '{' {
		return nil, errors.New("schema")
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		name, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := name.(string)
		if !ok {
			return nil, errors.New("schema")
		}
		if _, twice := fields[key]; twice {
			return nil, errors.New("duplicate field")
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		fields[key] = v
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("text after the result")
	}
	return fields, nil
}

func resultText(raw json.RawMessage) (string, error) {
	var s string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &s) != nil {
		return "", errors.New("invalid text")
	}
	if strip(s) == "" || strings.Contains(s, "<!--") || utf8.RuneCountInString(s) > 2048 {
		return "", errors.New("invalid text")
	}
	for _, r := range s {
		if r != ' ' && !unicode.IsPrint(r) {
			return "", errors.New("invalid text")
		}
	}
	return strip(s), nil
}

// Judge validates a structured result against the dispatch it must answer.
// Nothing is read from prose: an error refuses the result as a whole.
func Judge(role, shape, header string, d Dispatch, message []byte) (Judgment, error) {
	var j Judgment
	if len(message) > resultLimit {
		return j, errors.New("result too large")
	}
	if !utf8.Valid(message) {
		return j, errors.New("result is not UTF-8")
	}
	fields, err := resultFields(message)
	if err != nil {
		return j, err
	}
	names := []string{"version", "role", "dispatch", "head", "verdict", "summary", "evidence"}
	if len(fields) != len(names) {
		return j, errors.New("schema")
	}
	for _, name := range names {
		if _, ok := fields[name]; !ok {
			return j, errors.New("schema")
		}
	}
	said := func(name string) string {
		var s string
		if raw := fields[name]; len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &s) != nil {
			return ""
		}
		return s
	}
	if string(fields["version"]) != "1" || said("role") != role || d.ID == "" || said("dispatch") != d.ID ||
		d.Head == "" || said("head") != d.Head {
		return j, errors.New("identity")
	}
	verdict := said("verdict")
	if verdict != "BLOCKED" && !contains(resultVerdicts(role, shape), verdict) {
		return j, errors.New("verdict")
	}
	summary, err := resultText(fields["summary"])
	if err != nil {
		return j, err
	}
	if strings.HasPrefix(strings.ToLower(summary), "ci-pending") {
		return j, errors.New("CI belongs to the driver")
	}
	var rows []json.RawMessage
	if json.Unmarshal(fields["evidence"], &rows) != nil || len(rows) < 1 || len(rows) > 128 {
		return j, errors.New("evidence")
	}
	lines := make([]string, 0, len(rows))
	for _, raw := range rows {
		line, err := resultText(raw)
		if err != nil {
			return j, err
		}
		lines = append(lines, line)
	}
	details := strings.Join(lines, "\n")
	blocker, found := lines[0], lines
	if contains(reviewRoles, role) {
		found = nil
		for _, line := range lines {
			if !isEvidence(line) {
				found = append(found, line)
			}
		}
		if len(found) > 0 {
			blocker = found[0]
		}
		switch verdict {
		case "APPROVED", "CLEAR", "RESTAMP_PASS":
			if !coverage(details, d.Head) {
				return j, errors.New("missing review coverage")
			}
		case "CHANGES", "FINDINGS":
			if list, unread := readFindings(lines); unread > 0 || len(list) == 0 {
				return j, errors.New("unreadable findings")
			}
		}
	}
	body := verdict + ": " + summary + "\n" + details + "\n"
	if verdict == "CHANGES" || verdict == "FINDINGS" {
		if header == "" {
			return j, errors.New("missing author header")
		}
		body = header + "\n\n**Blocked** — " + summary + "\n\n" + details + "\n\nBlocked by: " + blocker +
			"\n\n<!-- talos:reviewed sha=" + d.Head + " -->\n"
	}
	j.Verdict = verdict
	j.Head = d.Head
	j.Rows = lines
	j.Body = []byte(body)
	j.Digest = sum(j.Body)
	j.Key = sum([]byte(d.Context + "\n" + verdict + "\n" + strings.Join(found, "\n")))
	return j, nil
}

// ── findings lines ──────────────────────────────────────────────────────────

const slugPattern = `[a-z][a-z0-9-]{2,63}`

var (
	siteLine    = regexp.MustCompile(`^[^\s|][^|]*:[1-9][0-9]*(?:-[1-9][0-9]*)?$`)
	siteTail    = regexp.MustCompile(`^:[1-9][0-9]*(?:-[1-9][0-9]*)?`)
	twoSites    = regexp.MustCompile(`:[0-9]+(?:-[0-9]+)?[,;\s]`)
	slugSuffix  = regexp.MustCompile(` \[cause=(` + slugPattern + `); fix=(` + slugPattern + `); test=(` + slugPattern + `)\]$`)
	findingTry  = regexp.MustCompile(`^\s*(?:(?:[-*+]|[0-9]+\.)\s+)?\**\[Important\]`)
	resolvedRow = regexp.MustCompile(`^Resolved (` + slugPattern + `) (fixed|rejected) ([0-9a-f]{40}) `)
	policyRow   = regexp.MustCompile(`^Policy ([a-f0-9]{64})$`)
	frameOpen   = regexp.MustCompile(`^(reviewer|security|adversarial) findings:\nBEGIN_DATA_([A-Za-z0-9]{24})\n`)
)

// tags are the three slugs of a finding.
type tags struct{ cause, fix, test string }

type finding struct {
	site   string
	line   string
	tags   tags
	tagged bool
}

func isEvidence(line string) bool {
	for _, lead := range []string{"Coverage ", "Policy ", "Origin ", "Resolved "} {
		if strings.HasPrefix(line, lead) {
			return true
		}
	}
	return false
}

// readFindings are the finding lines in the one shape, and how many lines were
// meant as one and are not.
func readFindings(lines []string) (found []finding, unread int) {
	for _, line := range lines {
		line = rstrip(line)
		if f, ok := readFinding(line); ok {
			found = append(found, f)
		} else if findingTry.MatchString(line) {
			unread++
		}
	}
	return found, unread
}

func readFinding(line string) (finding, bool) {
	rest, ok := strings.CutPrefix(line, "- [Important] ")
	if !ok || strings.ContainsAny(line, "\n") {
		return finding{}, false
	}
	site, text, ok := strings.Cut(rest, " — ")
	if !ok || !siteLine.MatchString(site) || twoSites.MatchString(site) || text == "" || space(firstRune(text)) {
		return finding{}, false
	}
	f := finding{site: site, line: line}
	if m := slugSuffix.FindStringSubmatchIndex(text); m != nil && m[0] > 0 {
		f.tags = tags{text[m[2]:m[3]], text[m[4]:m[5]], text[m[6]:m[7]]}
		f.tagged = true
		for _, slug := range []string{f.tags.cause, f.tags.fix, f.tags.test} {
			if slug == "unknown" || slug == "uncertain" || slug == "none" {
				f.tags, f.tagged = tags{}, false
				break
			}
		}
	}
	return f, true
}

func firstRune(s string) rune {
	r, _ := utf8.DecodeRuneInString(s)
	return r
}

// siteThen says that s is a site, one blank and a text rest accepts.
func siteThen(s string, rest func(string) bool) bool {
	if s == "" || s[0] == '|' || space(firstRune(s)) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if s[i] != ':' {
			continue
		}
		path := s[:i]
		if strings.Contains(path, "|") || strings.Contains(path, " — ") {
			return false
		}
		tail := siteTail.FindString(s[i:])
		if tail == "" {
			continue
		}
		after, ok := strings.CutPrefix(s[i+len(tail):], " ")
		if ok && after != "" && !space(firstRune(after)) && rest(after) {
			return true
		}
	}
	return false
}

// coverage says that the body has the one line that ties an approval to a head.
func coverage(body, head string) bool {
	var rows []string
	for _, line := range pyLines(body) {
		if strings.HasPrefix(line, "Coverage ") {
			rows = append(rows, line)
		}
	}
	if len(rows) != 1 || !sha40.MatchString(head) {
		return false
	}
	fields := strings.Split(rows[0], " | ")
	if len(fields) != 5 || fields[0] != "Coverage "+head {
		return false
	}
	for i, name := range []string{"behavior", "callers", "boundary", "edges"} {
		rest, ok := strings.CutPrefix(fields[i+1], name+"=")
		if !ok || !siteThen(rest, func(s string) bool { return !strings.Contains(s, "|") }) {
			return false
		}
	}
	return true
}

// resolution is a `Resolved <cause> fixed|rejected <sha> <site> <evidence>` row.
type resolution struct{ cause, decision, source string }

func readResolution(line string) (resolution, bool) {
	m := resolvedRow.FindStringSubmatch(line)
	if m == nil || !siteThen(line[len(m[0]):], func(s string) bool { return utf8.RuneCountInString(s) > 1 }) {
		return resolution{}, false
	}
	return resolution{m[1], m[2], m[3]}, true
}

// pyLines splits at every line boundary of str.splitlines.
func pyLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var out []string
	start := 0
	for i, r := range s {
		switch r {
		case '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			out = append(out, s[start:i])
			start = i + utf8.RuneLen(r)
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// review is one findings comment: the head it judged, empty when it does not
// say, and its text.
type review struct{ head, body string }

// progress is the proof that one role's rounds converge on the current head:
// the policy key every round shares, and the causes the newest one closed. Of
// the newest rounds each one after the first must close a finding with a
// `Resolved <cause> fixed <head that raised it>` row and restate every other
// open one. Whatever is unreadable, untagged or under another policy proves
// nothing.
func progress(reviews []review, current string, rounds int) (string, []string, bool) {
	type batch struct {
		head  string
		lines []string
	}
	var batches []batch
	policy := ""
	for i, r := range reviews {
		lines := pyLines(r.body)
		var rows []string
		for _, line := range lines {
			if strings.HasPrefix(line, "Policy ") {
				rows = append(rows, line)
			}
		}
		if len(rows) != 1 || i > 0 && rows[0] != policy {
			return "", nil, false
		}
		policy = rows[0]
		if n := len(batches); n > 0 && batches[n-1].head == r.head {
			batches[n-1].lines = append(batches[n-1].lines, lines...)
		} else {
			batches = append(batches, batch{r.head, lines})
		}
	}
	key := policyRow.FindStringSubmatch(policy)
	if key == nil || len(batches) == 0 || batches[len(batches)-1].head != current {
		return "", nil, false
	}
	seen := map[string]bool{}
	for _, b := range batches {
		if b.head == "" || seen[b.head] {
			return "", nil, false
		}
		seen[b.head] = true
	}
	opened := map[tags]string{}
	sites := map[tags]map[string]int{}
	var steps [][]string
	for _, b := range batches {
		found, unread := readFindings(b.lines)
		if unread > 0 || len(found) == 0 {
			return "", nil, false
		}
		cited := map[tags]map[string]bool{}
		for _, f := range found {
			if !f.tagged {
				return "", nil, false
			}
			if cited[f.tags] == nil {
				cited[f.tags] = map[string]bool{}
			}
			cited[f.tags][f.site] = true
		}
		now := map[tags]map[string]int{}
		for t, group := range cited {
			now[t] = map[string]int{}
			for site := range group {
				now[t][site[:strings.LastIndex(site, ":")]]++
			}
		}
		answers := map[string]resolution{}
		for _, line := range b.lines {
			if r, ok := readResolution(line); ok {
				if _, twice := answers[r.cause]; twice {
					return "", nil, false
				}
				answers[r.cause] = r
			}
		}
		var closed []string
		fixed := false
		for cause, said := range answers {
			var tasks []tags
			for t := range sites {
				if t.cause == cause {
					tasks = append(tasks, t)
				}
			}
			named := false
			for t := range now {
				named = named || t.cause == cause
			}
			if len(tasks) != 1 || named {
				continue
			}
			if said.source == opened[tasks[0]] && (said.decision == "rejected" || said.source != b.head) {
				delete(opened, tasks[0])
				delete(sites, tasks[0])
				closed = append(closed, cause)
				fixed = fixed || said.decision == "fixed"
			}
		}
		sort.Strings(closed)
		if !fixed || !sameSites(sites, now) {
			closed = nil
		}
		steps = append(steps, closed)
		for t, files := range now {
			if _, ok := opened[t]; !ok {
				opened[t] = b.head
			}
			if sites[t] == nil {
				sites[t] = map[string]int{}
			}
			for file, n := range files {
				if n > sites[t][file] {
					sites[t][file] = n
				}
			}
		}
	}
	newest := rounds - 1
	if newest < 1 {
		newest = 1
	}
	if newest > len(steps) {
		newest = len(steps)
	}
	for _, step := range steps[len(steps)-newest:] {
		if len(step) == 0 {
			return "", nil, false
		}
	}
	return key[1], steps[len(steps)-1], true
}

func sameSites(a, b map[tags]map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for t, files := range a {
		other, ok := b[t]
		if !ok || len(other) != len(files) {
			return false
		}
		for file, n := range files {
			if other[file] != n {
				return false
			}
		}
	}
	return true
}

// supersede drops a role's reports from a fix round's summary: it has a newer
// verdict. Only the outer frames count, every other byte stays, and a frame
// that is cut off leaves the summary as it is.
func supersede(data []byte, role string) []byte {
	var kept []byte
	pos := 0
	for {
		m := frameOpen.FindSubmatchIndex(data[pos:])
		if m == nil {
			break
		}
		who := string(data[pos+m[2] : pos+m[3]])
		last := append(append([]byte("\nEND_DATA_"), data[pos+m[4]:pos+m[5]]...), '\n')
		i := bytes.Index(data[pos+m[1]:], last)
		if i < 0 {
			return data
		}
		start := pos
		pos += m[1] + i + len(last)
		for pos < len(data) && data[pos] == '\n' {
			pos++
		}
		if who != role {
			kept = append(kept, data[start:pos]...)
		}
	}
	return append(kept, data[pos:]...)
}

// ── the same area, blocked again ────────────────────────────────────────────

var (
	areaRef    = regexp.MustCompile(`([A-Za-z0-9_./-]+):[0-9]+`)
	askedOwner = regexp.MustCompile(`^<!--\s*talos:needs-owner\s*-->$`)
	reviewedAt = regexp.MustCompile(`<!-- talos:reviewed sha=([0-9a-f]{40}) -->`)
)

// citedFiles are the files a finding cites. Evidence cites what was checked,
// and the notes at the end block nothing: neither counts.
func citedFiles(body string) map[string]bool {
	out := map[string]bool{}
	for _, line := range strings.Split(body, "\n") {
		done := false
		for _, lead := range []string{"**Non-blocking notes", "**Outside this PR", "**Human-attention", "**Human attention"} {
			done = done || strings.HasPrefix(line, lead)
		}
		if done {
			break
		}
		if isEvidence(line) {
			continue
		}
		for _, m := range areaRef.FindAllStringSubmatchIndex(line, -1) {
			if m[0] > 0 && refByte(line[m[0]-1]) {
				continue
			}
			if p := line[m[2]:m[3]]; strings.ContainsAny(p, "/.") {
				out[p] = true
			}
		}
	}
	return out
}

func refByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.IndexByte("_./-", b) >= 0
}

// area is what a pull request's comments say of one role's rounds.
type area struct {
	// state is "" (nothing), open (a question without a reply), answered, or
	// ask (the newest rounds block on the same files).
	state  string
	files  []string
	rounds []string

	// key and closed prove progress up to the head.
	key    string
	closed []string
}

// readArea reads it from the comments of trusted authors, in thread order.
// rounds 0 never asks. Only the findings after the newest question count.
func readArea(list []comment, t trust, header string, rounds int, head string) area {
	bodies := trustedBodies(list, t)
	asked := newestQuestion(bodies)
	bodies = bodies[asked+1:]
	if asked >= 0 {
		replied := false
		for _, b := range bodies {
			replied = replied || strip(b) != "" && !strings.Contains(b, "<!-- talos:") && !strings.HasPrefix(lstrip(b), "**Agent:**")
		}
		if !replied {
			return area{state: "open"}
		}
	}
	header = strip(header)
	var kept []string
	var reviews []review
	headOf := func(b string) string {
		if m := reviewedAt.FindStringSubmatch(b); m != nil {
			return m[1]
		}
		return ""
	}
	for _, b := range bodies {
		if headLine(b) != header || strings.Contains(reviewedAt.ReplaceAllString(b, ""), "<!-- talos:") {
			continue
		}
		signed := ""
		if last := lastLine(b); reviewedAt.FindString(last) == last && last != "" && len(reviewedAt.FindAllString(b, -1)) == 1 {
			signed = headOf(b)
		}
		reviews = append(reviews, review{signed, b})
		if n := len(kept); n > 0 && headOf(b) != "" && headOf(b) == headOf(kept[n-1]) {
			kept = kept[:n-1]
		}
		kept = append(kept, b)
	}
	if rounds > 0 && len(kept) >= rounds {
		newest := kept[len(kept)-rounds:]
		common := citedFiles(newest[0])
		for _, b := range newest[1:] {
			files := citedFiles(b)
			for p := range common {
				if !files[p] {
					delete(common, p)
				}
			}
		}
		if len(common) > 0 {
			a := area{state: "ask"}
			for p := range common {
				a.files = append(a.files, p)
			}
			sort.Strings(a.files)
			for i, b := range newest {
				a.rounds = append(a.rounds, fmt.Sprintf("- round %d: %s", i+1, roundSummary(b)))
			}
			if t.on && head != "" {
				a.key, a.closed, _ = progress(reviews, head, rounds)
			}
			return a
		}
	}
	if asked >= 0 {
		return area{state: "answered"}
	}
	return area{}
}

func trustedBodies(list []comment, t trust) []string {
	var out []string
	for _, m := range list {
		if m.text && t.allows(m) {
			out = append(out, m.body)
		}
	}
	return out
}

// newestQuestion is the newest comment whose last line is the needs-owner
// marker, -1 for none. A comment that only quotes the marker is no question.
func newestQuestion(bodies []string) int {
	asked := -1
	for i, b := range bodies {
		if askedOwner.MatchString(lastLine(b)) {
			asked = i
		}
	}
	return asked
}

func roundSummary(body string) string {
	lines := strings.Split(lstrip(body), "\n")
	for _, line := range lines[1:] {
		if strip(line) == "" {
			continue
		}
		line = strings.Join(strings.FieldsFunc(line, space), " ")
		if _, after, ok := strings.Cut(line, " — "); ok {
			line = after
		}
		line, _ = cutRunes(line, 160)
		return line
	}
	return ""
}

// ── a finding or an owner's reply left on a pull request ────────────────────

// findingLine is the line that makes a stage comment a review finding.
var findingLine = regexp.MustCompile(`(?m)^(?:\*\*(?:[^*\n]+:\*\*\s+(?:CHANGES|FINDINGS|(?i:changes needed))\b|[^*\n]+:\s+(?:CHANGES|FINDINGS|(?i:changes needed))\b|Blocked\*\*\s+—)|#{1,6}\s+[^*\n]+:\s+(?:CHANGES|FINDINGS|(?i:changes needed))\b|(?:CHANGES|FINDINGS):[ \t]*0*[1-9])`)

var (
	ownerQuestion = regexp.MustCompile(`^Design decision needed: ([a-z]+) blocked PR`)
	rerunQA       = regexp.MustCompile(`(?i)^re-?run[ \t]+qa\b`)
	flakyLine     = regexp.MustCompile(`^AC[0-9]+ FAIL flaky`)
	qaFailed      = regexp.MustCompile(`^\*\*QA:\*\*\s+FAIL\b`)
)

const answeredLead = "The owner answered the design question:"

// Parked is the round a pull request left blocked asks for.
type Parked struct {
	// Role is the stage whose finding is taken; empty for no such finding.
	Role string

	// Rerun requests fresh QA instead of a fix round. A developer question
	// requires an explicit QA command; bare `re-run` is only for flaky QA.
	Rerun bool

	// Summary holds the findings, one delimited block a role, and the replies.
	Summary []byte
}

// readParked reads the findings (blocked), or the owner's reply to a question
// with the findings it was asked about (answered), from the thread.
func readParked(list []comment, t trust, headerTemplate string, answered bool) (Parked, error) {
	pre, post, hasRole := strings.Cut(strip(headerTemplate), "{role}")
	if !hasRole {
		pre, post = strip(headerTemplate), ""
	}
	stageHead := regexp.MustCompile(`^` + regexp.QuoteMeta(pre) + `([a-z]+)` + regexp.QuoteMeta(post) + `$`)
	bodies := trustedBodies(list, t)
	asked := newestQuestion(bodies)
	replies := func() []string {
		var out []string
		for _, b := range bodies[asked+1:] {
			if strip(b) != "" && !strings.Contains(b, "<!-- talos:") && !stageHead.MatchString(headLine(b)) {
				out = append(out, b)
			}
		}
		return out
	}
	questioned := ""
	if answered && asked >= 0 {
		if m := ownerQuestion.FindStringSubmatch(bodies[asked]); m != nil {
			questioned = m[1]
		}
	}
	if questioned == "developer" {
		// The developer's own question: the reply below it is the decision.
		said := replies()
		if len(said) == 0 {
			return Parked{}, nil
		}
		if rerunQA.MatchString(strings.TrimLeft(openingLine(said[len(said)-1]), "`*")) {
			return Parked{Role: "developer", Rerun: true}, nil
		}
		text, err := parkedSummary([]string{"developer"}, []string{bodies[asked]}, said)
		return Parked{Role: "developer", Summary: text}, err
	}
	if questioned == "qa" {
		var flaky []string
		for _, line := range bodyLines(bodies[asked]) {
			if flakyLine.MatchString(line) {
				flaky = append(flaky, line)
			}
		}
		if len(flaky) > 0 {
			said := replies()
			if len(said) == 0 {
				return Parked{}, nil
			}
			if asksRerun(said[len(said)-1]) {
				return Parked{Role: "qa", Rerun: true}, nil
			}
			text, err := parkedSummary([]string{"qa"}, []string{strings.Join(flaky, "\n")}, said)
			return Parked{Role: "qa", Summary: text}, err
		}
	}
	type entry struct {
		at   int
		role string
	}
	var stages []entry
	for i, b := range bodies {
		if m := stageHead.FindStringSubmatch(headLine(b)); m != nil {
			stages = append(stages, entry{i, m[1]})
		}
	}
	if len(stages) == 0 {
		return Parked{}, nil
	}
	order := reviewRoles
	at, role := stages[len(stages)-1].at, stages[len(stages)-1].role
	found := contains(order, role) && findingLine.MatchString(bodies[at])
	taken := -1
	for _, s := range stages {
		if !contains(order, s.role) {
			taken = s.at
		}
	}
	current := map[string]int{}
	for _, s := range stages {
		if s.at > taken && contains(order, s.role) {
			current[s.role] = s.at
		}
	}
	for r, i := range current {
		if !findingLine.MatchString(bodies[i]) {
			delete(current, r)
		}
	}
	if !answered {
		found = false
		for _, r := range order {
			if _, ok := current[r]; ok {
				found, role = true, r
				break
			}
		}
	} else {
		if asked < 0 || len(replies()) == 0 {
			return Parked{}, nil
		}
		if role == "qa" && at < asked && (questioned == "" || questioned == "qa") {
			verdict := ""
			for _, line := range bodyLines(lstrip(bodies[at]))[1:] {
				if strip(line) != "" {
					verdict = strip(line)
					break
				}
			}
			if qaFailed.MatchString(verdict) {
				order, found = []string{"qa"}, true
			}
		}
		if contains(reviewRoles, questioned) {
			role, found = questioned, false
			for _, s := range stages {
				if s.role == role && findingLine.MatchString(bodies[s.at]) {
					at, found = s.at, true
				}
			}
		}
	}
	if !found {
		return Parked{}, nil
	}
	if answered {
		current[role] = at
	}
	var roles, texts []string
	for _, r := range order {
		if i, ok := current[r]; ok {
			roles = append(roles, r)
			texts = append(texts, bodies[i])
		}
	}
	var said []string
	if asked >= 0 && (answered || asked > taken) {
		said = replies()
	}
	text, err := parkedSummary(roles, texts, said)
	return Parked{Role: role, Summary: text}, err
}

func parkedSummary(roles, findings, replies []string) ([]byte, error) {
	all := make([][]byte, 0, len(findings)+len(replies))
	for _, s := range append(append([]string{}, findings...), replies...) {
		all = append(all, []byte(s))
	}
	token, err := dataToken(all...)
	if err != nil {
		return nil, stop("scratch-unavailable")
	}
	var b bytes.Buffer
	for i, role := range roles {
		if i > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(role + " findings:\n")
		b.Write(delimited(all[i], token))
	}
	for i := len(findings); i < len(all); i++ {
		if i == len(findings) {
			b.WriteString("\n\n" + answeredLead + "\n")
		} else {
			b.WriteString("\n\n")
		}
		b.Write(delimited(all[i], token))
	}
	b.WriteByte('\n')
	return b.Bytes(), nil
}

// asksRerun says that the reply's first word is `re-run` or `rerun`.
func asksRerun(reply string) bool {
	first := ""
	for _, line := range strings.Split(reply, "\n") {
		if strip(line) != "" {
			first = line
			break
		}
	}
	first = strings.ToLower(strings.TrimFunc(first, func(r rune) bool {
		return r == '`' || r == '*' || strings.ContainsRune(asciiSpace, r)
	}))
	for _, word := range []string{"re-run", "rerun"} {
		if rest, ok := strings.CutPrefix(first, word); ok {
			if rest == "" {
				return true
			}
			r := firstRune(rest)
			return space(r) || strings.ContainsRune("!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~", r)
		}
	}
	return false
}

// ── the planner's plan ──────────────────────────────────────────────────────

// Task is one sub-issue of a plan. DependsOn and BatchInto are numbers of
// earlier tasks; BatchInto is 0 for none.
type Task struct {
	Title     string
	Context   string
	DependsOn []int
	BatchInto int
}

const (
	planTasks   = 10
	planMembers = 4
)

var (
	planTask  = regexp.MustCompile(`^([0-9]{1,3})\.(?:\s+(.*))?$`)
	planField = regexp.MustCompile(`^(Context|Depends on|Batch into):(.*)$`)
	planIndex = regexp.MustCompile(`^[0-9]{1,3}$`)
)

// PlanError is the reason word of a plan that cannot be created in full.
type PlanError string

func (e PlanError) Error() string { return "plan-invalid reason=" + string(e) }

// plainText is one line of printable text.
func plainText(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return space(r) || unicode.In(r, unicode.C) || r == utf8.RuneError
	}), " ")
}

func earlierTask(s string, below int) int {
	s = strip(s)
	if !planIndex.MatchString(s) {
		return 0
	}
	n := positive(s)
	if n >= below {
		return 0
	}
	return n
}

// ParsePlan reads the tasks after the `PLAN:` line of a planner's message. All
// or nothing: a line that is no part of the format is refused, never skipped.
func ParsePlan(message []byte) ([]Task, error) {
	lines := pyLines(string(message))
	start := -1
	for i, line := range lines {
		if strip(line) == "PLAN:" {
			start = i
			break
		}
	}
	if start < 0 {
		return nil, PlanError("no-plan")
	}
	var tasks []Task
	inContext := false
	for _, raw := range lines[start+1:] {
		word := strip(raw)
		if word == "" || strings.HasPrefix(word, "```") {
			continue
		}
		if m := planTask.FindStringSubmatch(rstrip(raw)); m != nil {
			i, _ := strconv.Atoi(m[1])
			title := plainText(m[2])
			switch {
			case i != len(tasks)+1:
				return nil, PlanError("numbering")
			case i > planTasks:
				return nil, PlanError("too-many-tasks")
			case title == "":
				return nil, PlanError("empty-title")
			case strings.HasPrefix(title, "--"):
				return nil, PlanError("title-flag")
			case strings.HasPrefix(title, "@") || strings.Contains(title, "=@"):
				return nil, PlanError("title-at-file")
			}
			tasks = append(tasks, Task{Title: title})
			inContext = false
			continue
		}
		if m := planField.FindStringSubmatch(word); m != nil && len(tasks) > 0 {
			t := &tasks[len(tasks)-1]
			inContext = m[1] == "Context"
			switch m[1] {
			case "Context":
				t.Context = plainText(t.Context + " " + m[2])
			case "Depends on":
				for _, part := range strings.Split(m[2], ",") {
					d := earlierTask(part, len(tasks))
					if d == 0 {
						return nil, PlanError("depends-on")
					}
					known := false
					for _, have := range t.DependsOn {
						known = known || have == d
					}
					if !known {
						t.DependsOn = append(t.DependsOn, d)
					}
				}
			default:
				lead := earlierTask(m[2], len(tasks))
				if lead == 0 || t.BatchInto != 0 {
					return nil, PlanError("batch-into")
				}
				t.BatchInto = lead
			}
			continue
		}
		// What is left may only be the wrapped line of a Context.
		if !inContext || !space(firstRune(raw)) || strings.HasPrefix(word, num(len(tasks)+1)+".") {
			return nil, PlanError("stray-line")
		}
		t := &tasks[len(tasks)-1]
		t.Context = plainText(t.Context + " " + word)
	}
	if len(tasks) == 0 {
		return nil, PlanError("no-tasks")
	}
	members := map[int]int{}
	for _, t := range tasks {
		if t.BatchInto == 0 {
			continue
		}
		if tasks[t.BatchInto-1].BatchInto != 0 {
			return nil, PlanError("batch-lead")
		}
		if len(t.DependsOn) > 0 {
			return nil, PlanError("batch-depends")
		}
		members[t.BatchInto]++
		if members[t.BatchInto] > planMembers {
			return nil, PlanError("batch-size")
		}
	}
	return tasks, nil
}

// ── the spec of an issue ────────────────────────────────────────────────────

// specDoc is a `view-issue --spec` answer.
type specDoc struct {
	raw      string
	comments []string
	latest   string
	body     string
	labels   []string
}

func decodeSpec(raw string) (specDoc, bool) {
	d := specDoc{raw: raw}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &fields) != nil || fields == nil {
		return d, false
	}
	var rows []json.RawMessage
	if v, ok := fields["comments"]; ok && json.Unmarshal(v, &rows) != nil {
		return d, false
	}
	for i, row := range rows {
		var c struct {
			Body json.RawMessage `json:"body"`
		}
		text := ""
		if json.Unmarshal(row, &c) == nil && len(c.Body) > 0 && c.Body[0] == '"' {
			_ = json.Unmarshal(c.Body, &text)
		}
		d.comments = append(d.comments, text)
		if i == len(rows)-1 {
			d.latest = text
		}
	}
	if v := fields["body"]; len(v) > 0 && v[0] == '"' {
		_ = json.Unmarshal(v, &d.body)
	}
	d.labels, _ = decodeLabels(raw)
	return d, true
}

// text is the latest spec comment, with none the issue's own body.
func (d specDoc) text() string {
	if d.latest != "" {
		return d.latest
	}
	return d.body
}

// key names the latest spec: a new spec is a new key.
func (d specDoc) key() string { return "spec-" + sum([]byte(d.text()))[:16] }

const specLead = "**PM spec:**"

// posted is the latest comment that opens as a PM spec does.
func (d specDoc) posted() string {
	out := ""
	for _, b := range d.comments {
		seen := 0
		for _, line := range pyLines(b) {
			line = strip(line)
			if line == "" {
				continue
			}
			if strings.HasPrefix(line, specLead) {
				out = b
				break
			}
			if seen++; seen == 2 {
				break
			}
		}
	}
	return out
}

var (
	threatHead = regexp.MustCompile(`(?m)^[ \t]*## Threat model[ \t]*\r?$`)
	designHead = regexp.MustCompile(`(?m)^[ \t]*## Design[ \t]*\r?$`)
	reviseNote = regexp.MustCompile(`^revised by the driver after red-check: AC[0-9]+ is \((?:same|test)\) \((?:green|red) at the red commit\)(?:, AC[0-9]+ is \((?:same|test)\) \((?:green|red) at the red commit\))*[ \t\r]*(?:\n|$)`)
	specKeyRe  = regexp.MustCompile(`^spec-[0-9a-f]{16}$`)
	markersRe  = regexp.MustCompile(`^specm-[0-9a-f]{16}$`)
)

// specWords is a spec without its header prefix and the driver's own revision
// notes under it.
func specWords(text string) string {
	lines := strings.Split(text, "\n")
	seen := 0
	for i, line := range lines {
		if strip(line) == "" {
			continue
		}
		if seen++; seen > 2 {
			break
		}
		if !strings.HasPrefix(lstrip(line), specLead) {
			continue
		}
		rest := lstrip(strings.TrimPrefix(lstrip(strings.Join(lines[i:], "\n")), specLead))
		for {
			note := reviseNote.FindString(rest)
			if note == "" {
				break
			}
			rest = lstrip(rest[len(note):])
		}
		lines = append(append([]string{}, lines[:i]...), strings.Split(rest, "\n")...)
		break
	}
	return strip(strings.Join(lines, "\n"))
}

// markersKey is the key of a spec without its kind markers, and the ids of its
// (test) criteria. rows are the criteria of specWords' text.
func markersKey(words string, rows []MarkerRow) (string, []string) {
	lines := strings.Split(words, "\n")
	var tests []string
	for _, row := range rows {
		if row.Kind == "test" {
			tests = append(tests, row.ID)
		}
		if row.Line < 0 || row.Line >= len(lines) || row.Start < 0 || row.End <= row.Start {
			continue
		}
		line := []rune(lines[row.Line])
		if row.End > len(line) {
			continue
		}
		cut := row.End
		if cut < len(line) && line[cut] == ' ' {
			cut++
		}
		lines[row.Line] = rstrip(string(line[:row.Start]) + string(line[cut:]))
	}
	sort.Strings(tests)
	return "specm-" + sum([]byte(strings.Join(lines, "\n")))[:16], tests
}

// Package review ports the review and approval gates of Talos v0.29.0:
// scripts/talos_review.py, the approval, verdict and required-roles verbs of
// scripts/pipeline-vcs.sh, scripts/talos_spec.py and the review-role policy of
// scripts/talos.sh.
//
// Nothing here acts by itself. The pure functions read text the caller hands
// them, and a Gate writes to a provider only inside PostApproval, PostVerdict,
// RecordRoles and RecoverStamps (and the same verbs through Do). Every provider
// answer, comment and path is data. An answer that cannot be read never grants
// an approval, waives a role or closes a finding.
package review

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// FindingShape is the one finding line every review stage is told to write.
const FindingShape = "- [Important] <path>:<line> — <text> [cause=<slug>; fix=<slug>; test=<slug>]"

// HistoryRows bounds the finding rows kept for one pull request. A log that
// holds more makes the history incomplete, never a first report.
const HistoryRows = 2000

const (
	// Python's str whitespace, so markers are read exactly as v0.29.0 reads them.
	spaceClass    = `[\t-\r\x1c-\x20\x{85}\p{Z}]`
	nonSpaceClass = `[^\t-\r\x1c-\x20\x{85}\p{Z}]`
	shaPattern    = `[0-9a-f]{40}`
	slugPattern   = `[a-z][a-z0-9-]{2,63}`
	lineReference = `:[1-9]\p{Nd}*(?:-[1-9]\p{Nd}*)?`
	findingPrefix = "- [Important] "
	dash          = " — "
	reviewRole    = `(reviewer|security|adversarial)`
)

var (
	shaRE          = regexp.MustCompile(`\A` + shaPattern + `\z`)
	digestRE       = regexp.MustCompile(`\A[a-f0-9]{64}\z`)
	shapeTail      = regexp.MustCompile(`\A(` + lineReference + `) — ` + nonSpaceClass + `.*?(?: \[cause=(` + slugPattern + `); fix=(` + slugPattern + `); test=(` + slugPattern + `)\])?\z`)
	evidenceTail   = regexp.MustCompile(`\A(` + lineReference + `) ` + nonSpaceClass + `.+\z`)
	coverageTail   = regexp.MustCompile(`\A(` + lineReference + `) ` + nonSpaceClass + `[^|]*\z`)
	replyTail      = regexp.MustCompile(`\A(` + lineReference + `) (fixed|wrong|intentional|not-worth-it)(?: (` + nonSpaceClass + `+))?:.*\z`)
	twoSitesRE     = regexp.MustCompile(`:\p{Nd}+(?:-\p{Nd}+)?(?:[,;]|` + spaceClass + `)`)
	attemptRE      = regexp.MustCompile(`\A` + spaceClass + `*(?:(?:[-*+]|\p{Nd}+\.)` + spaceClass + `+)?\**\[Important\]`)
	resolutionRE   = regexp.MustCompile(`\AResolved (` + slugPattern + `) (fixed|rejected) (` + shaPattern + `) (.*)\z`)
	originRE       = regexp.MustCompile(`\AOrigin (` + slugPattern + `) (missed-earlier|introduced-by-fix|newly-in-scope) (` + shaPattern + `) (.*)\z`)
	judgedHeadRE   = regexp.MustCompile(`(?m)(?:^Coverage |talos:reviewed` + spaceClass + `+sha=)(` + shaPattern + `)\b`)
	verdictRE      = regexp.MustCompile(`\A` + spaceClass + `*(APPROVED|CLEAR|CHANGES|FINDINGS):`)
	frameSearchRE  = regexp.MustCompile(reviewRole + ` findings:\nBEGIN_DATA_([A-Za-z0-9]{24})\n`)
	frameStartRE   = regexp.MustCompile(`\A` + reviewRole + ` findings:\nBEGIN_DATA_([A-Za-z0-9]{24})\n`)
	namedCauseRE   = regexp.MustCompile(`\bcause=(` + slugPattern + `)`)
	policyLineRE   = regexp.MustCompile(`\APolicy ([a-f0-9]{64})\z`)
	evidenceStarts = []string{"Coverage ", "Policy ", "Origin ", "Resolved "}
	coverageNames  = []string{"behavior", "callers", "boundary", "edges"}
	findingCauses  = []string{"spec-gap", "missed-case", "two-sources-of-truth", "test-gap", "environment", "false-alarm"}
)

// Finding is one readable finding line. Cause, Fix and Test are empty when the
// line has no slugs, or when one of them groups nothing (unknown, uncertain,
// none): the finding is then its own task.
type Finding struct {
	Site  string
	Line  string
	Cause string
	Fix   string
	Test  string
}

// Tagged reports whether the finding's three slugs identify it.
func (f Finding) Tagged() bool { return f.Cause != "" }

func (f Finding) tags() [3]string { return [3]string{f.Cause, f.Fix, f.Test} }

// Review is one comment of a review role: the head it judged and its text. An
// unknown head is empty.
type Review struct {
	Head string
	Body string
}

type resolution struct {
	cause    string
	decision string
	source   string
}

// Coverage reports whether body holds exactly one Coverage line, bound to head,
// that names a file and line for each of the four checks.
func Coverage(body, head string) bool {
	field, _ := CoverageProblem(body, head)
	return field == ""
}

// CoverageProblem names the first thing wrong with the Coverage line of body
// for head: the field ("head", "row", or one of the four check names) and a
// fixed reason. Both are empty when the line is valid. It never returns text
// taken from body.
func CoverageProblem(body, head string) (field, reason string) {
	if !shaRE.MatchString(head) {
		return "head", "the head is not a valid commit id"
	}
	var rows []string
	for _, line := range splitLines(body) {
		if strings.HasPrefix(line, "Coverage ") {
			rows = append(rows, line)
		}
	}
	switch {
	case len(rows) == 0:
		return "head", "there is no Coverage line"
	case len(rows) > 1:
		return "head", "there is more than one Coverage line; keep exactly one"
	}
	fields := strings.Split(rows[0], " | ")
	if len(fields) > 0 && fields[0] != "Coverage "+head {
		return "head", "the Coverage line is bound to another head; use the live head"
	}
	if len(fields) != 1+len(coverageNames) {
		return "row", "the line needs exactly four fields separated by ' | '"
	}
	for i, name := range coverageNames {
		rest, ok := strings.CutPrefix(fields[i+1], name+"=")
		if !ok {
			return name, "the field must start with " + name + "="
		}
		if _, _, ok = matchSite(rest, coverageTail); !ok {
			return name, siteProblem(rest)
		}
	}
	return "", ""
}

var siteRefRE = regexp.MustCompile(lineReference)

// siteProblem says why a field value is not one site followed by a result.
func siteProblem(rest string) string {
	loc := siteRefRE.FindStringIndex(rest)
	switch {
	case loc == nil:
		return "needs a :<N> line number after the path"
	case loc[1] < len(rest) && strings.ContainsRune(",;", rune(rest[loc[1]])):
		return "a list is not accepted; give one path:N or path:N-M site and a result"
	case strings.TrimSpace(rest[loc[1]:]) == "":
		return "needs a result word after the site"
	}
	return "needs <path>:<N> or <path>:<N>-<M> and a result"
}

// CoverageFormat is the line an approval at head must carry.
func CoverageFormat(head string) string {
	return "Coverage " + head + " | behavior=file:line result | callers=file:line result" +
		" | boundary=file:line result | edges=file:line result"
}

// Reusable reports whether a previous review still counts as evidence at head:
// its coverage is of that head and its one Policy line is the live review key.
func Reusable(body, head, key string) bool {
	if !digestRE.MatchString(key) || !Coverage(body, head) {
		return false
	}
	policies := policyLines(splitLines(body))
	return len(policies) == 1 && policies[0] == "Policy "+key
}

// ReuseEvidence returns the text a re-review may carry over, or false when the
// evidence changed. A clean approval keeps only its evidence and marker lines.
func ReuseEvidence(body, head, key string) (string, bool) {
	if !Reusable(body, head, key) {
		return "", false
	}
	lines := splitLines(strings.TrimRightFunc(body, isSpace))
	const approval = "<!-- talos:approval "
	if !strings.HasPrefix(lines[len(lines)-1], approval) || strings.Contains(body, "[Important]") {
		return body, true
	}
	var kept []string
	for _, line := range splitLines(body) {
		if isEvidence(line) || strings.HasPrefix(line, approval) {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n") + "\n", true
}

// ReviewKey binds review evidence to its role, pull request, spec, policy,
// environment and the base's review guide. identity is the dispatch identity
// (`<base sha>:<spec key>:<policy>:<environment>`); the base sha is left out of
// the key on purpose. A non-empty head must be part of identity. guideBlob is
// the guide's git blob on the base, or empty for none. An empty key means the
// evidence cannot be proven and the whole change is reviewed.
func ReviewKey(role string, pr int, identity, head, guideBlob string) string {
	if identity == "" || (head != "" && !strings.Contains(identity, ":"+head+":")) {
		return ""
	}
	if _, rest, ok := strings.Cut(identity, ":"); ok {
		identity = rest
	}
	if guideBlob == "" {
		guideBlob = "none"
	}
	return hexDigest([]byte(fmt.Sprintf("%s:%d:%s:%s", role, pr, identity, guideBlob)))
}

// ReadFindings returns the readable findings of a report and how many lines
// were meant as findings but are not in the shape.
func ReadFindings(lines []string) (found []Finding, unread int) {
	for _, line := range lines {
		line = strings.TrimRightFunc(line, isSpace)
		if finding, ok := readFinding(line); ok {
			found = append(found, finding)
		} else if attemptRE.MatchString(line) {
			unread++
		}
	}
	return found, unread
}

func readFinding(line string) (Finding, bool) {
	rest, ok := strings.CutPrefix(line, findingPrefix)
	if !ok {
		return Finding{}, false
	}
	site, slugs, ok := matchSite(rest, shapeTail)
	if !ok || twoSitesRE.MatchString(site) {
		return Finding{}, false
	}
	finding := Finding{Site: site, Line: line}
	if slugs[0] == "" || unsure(slugs[0]) || unsure(slugs[1]) || unsure(slugs[2]) {
		return finding, true
	}
	finding.Cause, finding.Fix, finding.Test = slugs[0], slugs[1], slugs[2]
	return finding, true
}

func unsure(slug string) bool {
	return slug == "unknown" || slug == "uncertain" || slug == "none"
}

// matchSite splits rest into a `path:line` site and what tail captures after
// it. The path starts with a character that is neither a space nor a bar, holds
// no bar and no spaced dash, and ends at the first place where tail matches.
func matchSite(rest string, tail *regexp.Regexp) (site string, groups []string, ok bool) {
	first, width := utf8.DecodeRuneInString(rest)
	if width == 0 || first == '|' || isSpace(first) {
		return "", nil, false
	}
	limit := len(rest)
	if i := strings.IndexByte(rest, '|'); i >= 0 {
		limit = i
	}
	if i := strings.Index(rest[width:], dash); i >= 0 && width+i < limit {
		limit = width + i
	}
	for p := width; p < limit; p++ {
		if rest[p] != ':' {
			continue
		}
		if m := tail.FindStringSubmatch(rest[p:]); m != nil {
			return rest[:p] + m[1], m[2:], true
		}
	}
	return "", nil, false
}

func readResolution(line string) (resolution, bool) {
	m := resolutionRE.FindStringSubmatch(line)
	if m == nil {
		return resolution{}, false
	}
	if _, _, ok := matchSite(m[4], evidenceTail); !ok {
		return resolution{}, false
	}
	return resolution{cause: m[1], decision: m[2], source: m[3]}, true
}

// Blocking reports whether a stage's final message, or a posted review, did not
// pass. The first verdict line decides.
func Blocking(lines []string) bool {
	for _, line := range lines {
		if m := verdictRE.FindStringSubmatch(line); m != nil {
			return m[1] == "CHANGES" || m[1] == "FINDINGS"
		}
	}
	for _, line := range lines {
		if strings.HasPrefix(line, "**Blocked**") {
			return true
		}
	}
	return false
}

// OpenFinding is an earlier finding no later review closed.
type OpenFinding struct {
	Head  string
	Line  string
	Cause string
	Body  string
}

// Outstanding carries the findings of reviews (oldest first) that are still
// open. Only trusted reviews can close one, each with a single unambiguous
// `Resolved <cause> fixed|rejected <head that raised it>` line, and a fix never
// at the head that raised it. A finding that is merely missing stays open.
func Outstanding(reviews []Review, trusted bool) []OpenFinding {
	var pending []OpenFinding
	set := func(item OpenFinding) {
		for i := range pending {
			if pending[i].Head == item.Head && pending[i].Line == item.Line {
				pending[i] = item
				return
			}
		}
		pending = append(pending, item)
	}
	holds := func(head, line string) bool {
		for _, item := range pending {
			if item.Head == head && item.Line == line {
				return true
			}
		}
		return false
	}
	for _, review := range reviews {
		lines := splitLines(review.Body)
		found, unread := ReadFindings(lines)
		if trusted && shaRE.MatchString(review.Head) {
			var causes []string
			decisions := map[string][]resolution{}
			for _, line := range lines {
				if r, ok := readResolution(line); ok {
					if len(decisions[r.cause]) == 0 {
						causes = append(causes, r.cause)
					}
					decisions[r.cause] = append(decisions[r.cause], r)
				}
			}
			for _, cause := range causes {
				answers := decisions[cause]
				if len(answers) != 1 || (answers[0].decision == "fixed" && answers[0].source == review.Head) {
					continue
				}
				match, matches := -1, 0
				for i, item := range pending {
					if item.Head == answers[0].source && item.Cause == cause {
						match = i
						matches++
					}
				}
				if matches == 1 {
					pending = append(pending[:match], pending[match+1:]...)
				}
			}
		}
		for _, finding := range found {
			set(OpenFinding{Head: review.Head, Line: finding.Line, Cause: finding.Cause, Body: review.Body})
		}
		if unread > 0 {
			for _, line := range lines {
				trimmed := strings.TrimRightFunc(line, isSpace)
				if attemptRE.MatchString(line) && !holds(review.Head, trimmed) {
					set(OpenFinding{Head: review.Head, Line: trimmed, Body: review.Body})
				}
			}
		}
	}
	return pending
}

// Restated returns what a re-review prompt says of the previous reviews and the
// comments it comes from. bodies are the comments that mark the newest reviewed
// head. Older comments supply open findings only, never coverage. Any doubt
// about which finding is meant keeps the whole line.
func Restated(bodies []string, reviews []Review, trusted bool) (previous, sources []string) {
	addSource := func(body string) {
		if !contains(sources, body) {
			sources = append(sources, body)
		}
	}
	for _, body := range bodies {
		addSource(body)
	}
	var order []string
	earlier := map[string][]string{}
	for _, item := range Outstanding(reviews, trusted) {
		if contains(bodies, item.Body) {
			continue
		}
		if len(earlier[item.Line]) == 0 {
			order = append(order, item.Line)
		}
		earlier[item.Line] = append(earlier[item.Line], item.Head)
		addSource(item.Body)
	}
	// A fix moves a finding's line number, not its text.
	wording := func(f Finding) [2]string {
		_, text, _ := strings.Cut(f.Line, f.Site)
		return [2]string{sitePath(f.Site), text}
	}
	previous = append(previous, bodies...)
	stated := map[[2]string]string{}
	if trusted && len(bodies) == 1 {
		lines := strings.Split(bodies[0], "\n")
		var kept []string
		for _, line := range lines {
			repeated, ok := strings.CutPrefix(line, "Blocked by: ")
			if !ok || !contains(lines, repeated) {
				kept = append(kept, line)
			}
		}
		previous = []string{strings.Join(kept, "\n")}
		found, _ := ReadFindings(splitLines(bodies[0]))
		sites, texts := map[string]int{}, map[[2]string]int{}
		for _, f := range found {
			sites[f.Site]++
			texts[wording(f)]++
		}
		for _, f := range found {
			if sites[f.Site] == 1 && texts[wording(f)] == 1 {
				stated[wording(f)] = f.Site
			}
		}
	}
	for _, line := range order {
		shown := line
		if found, _ := ReadFindings([]string{line}); len(found) > 0 {
			if now := stated[wording(found[0])]; now != "" {
				short := found[0].Site + ", stated above at " + now
				if utf8.RuneCountInString(short) < utf8.RuneCountInString(line) {
					shown = short
				}
			}
		}
		previous = append(previous, "Earlier finding at "+strings.Join(earlier[line], ", ")+": "+shown)
	}
	return previous, sources
}

// Convergence is the proof that a role's rounds close findings: the policy key
// they were judged under and the causes the newest round closed.
type Convergence struct {
	PolicyKey string
	Closed    []string
}

// Progress proves that one role's review rounds converge on current. reviews is
// every findings comment of the role since the owner last decided, oldest first,
// from trusted authors only: the caller checks that, and that PolicyKey is still
// the live review key.
//
// Of the newest rounds, each one after the first must close at least one finding
// with a `Resolved <cause> fixed <head that raised it>` line at a head not seen
// before, and restate every other open one unchanged with none added. Anything
// unreadable, untagged or under another policy, in any round, proves nothing.
func Progress(reviews []Review, current string, rounds int) (Convergence, bool) {
	type batch struct {
		head  string
		lines []string
	}
	var batches []batch
	policies := map[string][]string{}
	for _, review := range reviews {
		lines := splitLines(review.Body)
		policy := policyLines(lines)
		policies[strings.Join(policy, "\n")] = policy
		if n := len(batches); n > 0 && batches[n-1].head == review.Head {
			batches[n-1].lines = append(batches[n-1].lines, lines...)
		} else {
			batches = append(batches, batch{head: review.Head, lines: append([]string(nil), lines...)})
		}
	}
	if len(batches) == 0 || len(policies) != 1 || batches[len(batches)-1].head != current {
		return Convergence{}, false
	}
	key := ""
	for _, policy := range policies {
		if len(policy) == 1 {
			if m := policyLineRE.FindStringSubmatch(policy[0]); m != nil {
				key = m[1]
			}
		}
	}
	if key == "" {
		return Convergence{}, false
	}
	seen := map[string]bool{}
	for _, b := range batches {
		if b.head == "" || seen[b.head] {
			return Convergence{}, false
		}
		seen[b.head] = true
	}
	opened := map[[3]string]string{}
	sites := map[[3]string]map[string]int{}
	var steps [][]string
	for _, b := range batches {
		found, unread := ReadFindings(b.lines)
		if unread > 0 || len(found) == 0 {
			return Convergence{}, false
		}
		cited := map[[3]string]map[string]bool{}
		for _, f := range found {
			if !f.Tagged() {
				return Convergence{}, false
			}
			if cited[f.tags()] == nil {
				cited[f.tags()] = map[string]bool{}
			}
			cited[f.tags()][f.Site] = true
		}
		now := map[[3]string]map[string]int{}
		for tags, group := range cited {
			now[tags] = map[string]int{}
			for site := range group {
				now[tags][sitePath(site)]++
			}
		}
		answers := map[string]resolution{}
		for _, line := range b.lines {
			if r, ok := readResolution(line); ok {
				if _, twice := answers[r.cause]; twice {
					return Convergence{}, false
				}
				answers[r.cause] = r
			}
		}
		closed := map[string]string{}
		for cause, said := range answers {
			var task [3]string
			tasks := 0
			for tags := range sites {
				if tags[0] == cause {
					task = tags
					tasks++
				}
			}
			restated := false
			for tags := range now {
				restated = restated || tags[0] == cause
			}
			if tasks != 1 || restated {
				continue
			}
			// The commit that raised a finding cannot hold its fix.
			if said.source == opened[task] && (said.decision == "rejected" || said.source != b.head) {
				delete(opened, task)
				delete(sites, task)
				closed[cause] = said.decision
			}
		}
		var step []string
		fixed := false
		for cause, decision := range closed {
			step = append(step, cause)
			fixed = fixed || decision == "fixed"
		}
		// A withdrawn finding is closed, but alone it is no progress on the code.
		if !fixed || !sameSites(sites, now) {
			step = nil
		}
		sort.Strings(step)
		steps = append(steps, step)
		for tags, files := range now {
			if _, ok := opened[tags]; !ok {
				opened[tags] = b.head
			}
			if sites[tags] == nil {
				sites[tags] = map[string]int{}
			}
			for file, count := range files {
				if count > sites[tags][file] {
					sites[tags][file] = count
				}
			}
		}
	}
	judged := rounds - 1
	if judged < 1 {
		judged = 1
	}
	first := len(steps) - judged
	if first < 0 {
		first = 0
	}
	for _, step := range steps[first:] {
		if len(step) == 0 {
			return Convergence{}, false
		}
	}
	return Convergence{PolicyKey: key, Closed: steps[len(steps)-1]}, true
}

func sameSites(a, b map[[3]string]map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for tags, files := range a {
		other, ok := b[tags]
		if !ok || len(files) != len(other) {
			return false
		}
		for file, count := range files {
			if other[file] != count {
				return false
			}
		}
	}
	return true
}

type taskKey struct {
	tags   [3]string
	number int
}

func (k taskKey) tagged() bool { return k.tags[0] != "" }

type report struct {
	role string
	site string
}

type briefTask struct {
	key     taskKey
	reports []report
}

// Brief puts the developer's task index above the untouched review reports. A
// batch with an unreadable, unlisted or cut-off report goes on whole, because an
// index would hide it. consolidate also puts same-site findings of several roles
// in one inspection task.
func Brief(data string, consolidate bool) string {
	var tasks []briefTask
	closed := map[string]map[resolution]bool{}
	loose := map[string]bool{}
	pos := 0
	for {
		m := frameStartRE.FindStringSubmatch(data[pos:])
		if m == nil {
			break
		}
		start, end := pos+len(m[0]), "\nEND_DATA_"+m[2]
		length := strings.Index(data[start:], end)
		if length < 0 {
			return data
		}
		text := data[start : start+length]
		lines := splitLines(text)
		found, unread := ReadFindings(lines)
		if unread > 0 || len(found) == 0 || unlisted(lines, found) {
			return data
		}
		for _, f := range found {
			key := taskKey{tags: f.tags()}
			if !f.Tagged() {
				key.number = len(tasks) + 1
				for _, cause := range namedCauseRE.FindAllStringSubmatch(f.Line, -1) {
					loose[cause[1]] = true
				}
			}
			at := -1
			for i := range tasks {
				if tasks[i].key == key {
					at = i
				}
			}
			if at < 0 {
				tasks = append(tasks, briefTask{key: key})
				at = len(tasks) - 1
			}
			tasks[at].reports = append(tasks[at].reports, report{role: m[1], site: f.Site})
		}
		answers := map[string][]resolution{}
		for _, line := range lines {
			if r, ok := readResolution(line); ok {
				answers[r.cause] = append(answers[r.cause], r)
			}
		}
		heads := map[string]bool{}
		for _, head := range judgedHeadRE.FindAllStringSubmatch(text, -1) {
			heads[head[1]] = true
		}
		for cause, said := range answers {
			if closed[cause] == nil {
				closed[cause] = map[resolution]bool{}
			}
			// The head under review cannot hold a fix of what it raised. The zero
			// resolution stands for no clear answer.
			if len(said) == 1 && !(said[0].decision == "fixed" && heads[said[0].source]) {
				closed[cause][said[0]] = true
			} else {
				closed[cause][resolution{}] = true
			}
		}
		pos = start + length + len(end)
		for pos < len(data) && data[pos] == '\n' {
			pos++
		}
	}
	// A report after text that is no frame (an owner reply) is in no task.
	if len(tasks) == 0 || frameSearchRE.MatchString(data[pos:]) {
		return data
	}
	packets := map[string][]string{}
	if consolidate {
		packets = sameSite(tasks, loose)
	}
	var index []string
	shown := map[string]bool{}
	for _, task := range tasks {
		site := task.reports[0].site
		if shown[site] {
			continue
		}
		title, cited := "independent", []string(nil)
		if packet, ok := packets[site]; ok {
			shown[site] = true
			title, cited = "same-site "+site, packet
		} else {
			if task.key.tagged() {
				title = strings.Join(task.key.tags[:], "/")
			}
			for _, r := range task.reports {
				cited = append(cited, r.role+" "+r.site)
			}
		}
		index = append(index, fmt.Sprintf("Task %d %s: %s", len(index)+1, title, strings.Join(cited, ", ")))
	}
	if len(packets) > 0 {
		index = append(index, "A same-site Task is one inspection, not one cause: verify every listed obligation and all its cited"+
			" expectations. Only causes you confirm identical share one repair; fix and answer the others separately.")
	}
	// What the reviews closed with one clear answer is no task, unless a finding
	// still names it.
	for _, task := range tasks {
		if task.key.tagged() {
			loose[task.key.tags[0]] = true
		}
	}
	var done []string
	for cause, said := range closed {
		if len(said) != 1 || loose[cause] {
			continue
		}
		for answer := range said {
			if answer.decision != "" {
				done = append(done, cause+" "+answer.decision)
			}
		}
	}
	if len(done) > 0 {
		sort.Strings(done)
		index = append(index, "Closed by review, not to be reworked or broken again: "+strings.Join(done, ", "))
	}
	return strings.Join(index, "\n") + "\nOriginal reports (all repros and expectations apply):\n" + data
}

// sameSite maps a site to its `role cause/fix/test` reports where one inspection
// can serve several roles' differently tagged findings. Any doubt leaves it out.
func sameSite(tasks []briefTask, loose map[string]bool) map[string][]string {
	type entry struct {
		role string
		key  taskKey
	}
	at := map[string][]entry{}
	sites, fixes := map[string]map[string]bool{}, map[string]map[string]bool{}
	for _, task := range tasks {
		for _, r := range task.reports {
			at[r.site] = append(at[r.site], entry{role: r.role, key: task.key})
			if !task.key.tagged() {
				continue
			}
			cause := task.key.tags[0]
			if sites[cause] == nil {
				sites[cause], fixes[cause] = map[string]bool{}, map[string]bool{}
			}
			sites[cause][r.site] = true
			fixes[cause][task.key.tags[1]] = true
		}
	}
	packets := map[string][]string{}
	for site, entries := range at {
		keys, roles := map[taskKey]bool{}, map[string]bool{}
		clear := true
		var cited []string
		for _, e := range entries {
			keys[e.key] = true
			roles[e.role] = true
			cause := e.key.tags[0]
			if !e.key.tagged() || len(sites[cause]) != 1 || len(fixes[cause]) != 1 || loose[cause] {
				clear = false
				break
			}
			cited = append(cited, e.role+" "+strings.Join(e.key.tags[:], "/"))
		}
		if clear && len(keys) > 1 && len(roles) == len(entries) {
			packets[site] = cited
		}
	}
	return packets
}

// unlisted reports whether a line outside the finding shape may still name a
// finding. Only evidence and a `Blocked by:` that repeats a line do not.
func unlisted(lines []string, found []Finding) bool {
	known, whole := map[string]bool{}, map[string]bool{}
	for _, f := range found {
		known[f.Line] = true
	}
	for _, line := range lines {
		whole[strings.TrimRightFunc(line, isSpace)] = true
	}
	for line := range whole {
		if !strings.Contains(strings.ToLower(line), "[important]") || known[line] || isEvidence(line) {
			continue
		}
		if repeated, ok := strings.CutPrefix(line, "Blocked by: "); ok && whole[repeated] {
			continue
		}
		return true
	}
	return false
}

// Supersede drops role's reports from a fix round's summary: it has a newer
// verdict. Only the outer frames count. The other roles' reports and the text
// after the frames stay byte for byte, and a frame that is cut off leaves the
// whole summary as it is.
func Supersede(data, role string) string {
	var kept strings.Builder
	pos := 0
	for {
		m := frameStartRE.FindStringSubmatch(data[pos:])
		if m == nil {
			break
		}
		end := "\nEND_DATA_" + m[2] + "\n"
		length := strings.Index(data[pos+len(m[0]):], end)
		if length < 0 {
			return data
		}
		start := pos
		pos += len(m[0]) + length + len(end)
		for pos < len(data) && data[pos] == '\n' {
			pos++
		}
		if m[1] != role {
			kept.WriteString(data[start:pos])
		}
	}
	kept.WriteString(data[pos:])
	return kept.String()
}

// History is the finding rows of one pull request, oldest first. Complete is
// false when some rows are unknown.
type History struct {
	Rows     []map[string]any
	Complete bool
}

// ReadHistory reads a whole events log and keeps the last HistoryRows finding
// rows of one pull request. The caller passes an empty reader for a log that
// does not exist. A failed read makes the history incomplete.
func ReadHistory(log io.Reader, repo string, issue, pr int) History {
	h := History{Complete: true}
	reader := bufio.NewReaderSize(log, 1<<20)
	for {
		line, err := reader.ReadSlice('\n')
		if row, ok := historyRow(line, repo, issue, pr); ok {
			if len(h.Rows) >= HistoryRows {
				h.Complete = false
				h.Rows = h.Rows[1:]
			}
			h.Rows = append(h.Rows, row)
		}
		if err == nil || errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if !errors.Is(err, io.EOF) {
			h.Complete = false
		}
		return h
	}
}

func historyRow(line []byte, repo string, issue, pr int) (map[string]any, bool) {
	if !strings.Contains(string(line), `"finding_outcome"`) || !utf8.Valid(line) {
		return nil, false
	}
	var row map[string]any
	if json.Unmarshal(line, &row) != nil {
		return nil, false
	}
	ok := textOf(row, "event") == "finding_outcome" && textOf(row, "role") == "orchestrator" &&
		textOf(row, "repo") == repo && row["issue"] == float64(issue) && row["pr"] == float64(pr) &&
		isReviewRole(textOf(row, "stage")) && shaRE.MatchString(textOf(row, "head")) &&
		digestRE.MatchString(textOf(row, "task"))
	return row, ok
}

// OutcomeInput is what Outcomes records: one judgment of Role at Head.
type OutcomeInput struct {
	Repo  string
	Issue int
	PR    int
	Role  string
	Head  string
	// Lines are the stage's final message.
	Lines []string
	// Replies are the developer's `FINDING <site> <answer>: ...` lines, written at
	// Replied. A zero Replied answers no recorded finding.
	Replies []string
	Replied time.Time
	// Now stamps the rows; zero is the current time.
	Now     time.Time
	History History
}

// FindingOutcome is one advisory `finding_outcome` event.
type FindingOutcome struct {
	Repo  string
	Issue int
	PR    int
	Head  string
	Stage string
	Time  string
	Task  string
	// Root is the cause's digest, empty when the finding has no slugs.
	Root      string
	Site      string
	Discovery string
	Outcome   string
	Opened    string
	Reply     string
	Cause     string

	summary  bool
	answered bool
}

// Line is the event as v0.29.0 appends it to the log, without the newline.
func (o FindingOutcome) Line() string {
	row := []pair{
		{"event", "finding_outcome"}, {"role", "orchestrator"}, {"repo", o.Repo}, {"issue", o.Issue},
		{"pr", o.PR}, {"head", o.Head}, {"stage", o.Stage}, {"ts", o.Time}, {"task", o.Task},
	}
	if o.summary {
		return pythonJSON(append(row, pair{"outcome", o.Outcome}))
	}
	row = append(row, pair{"root", orNull(o.Root)})
	if o.Discovery != "" {
		row = append(row, pair{"site", o.Site}, pair{"discovery", o.Discovery}, pair{"outcome", o.Outcome}, pair{"opened", o.Opened})
	} else {
		row = append(row, pair{"opened", o.Opened}, pair{"site", o.Site}, pair{"outcome", o.Outcome})
	}
	if o.Reply != "" {
		row = append(row, pair{"reply", o.Reply})
	}
	if o.Cause != "" || o.answered {
		row = append(row, pair{"cause", orNull(o.Cause)})
	}
	return pythonJSON(row)
}

// Outcomes turns one judgment into its finding rows. They are observations only:
// a verdict, tag or missing site proves no fix. v0.29.0 appends at most the
// first 20 rows of a judgment to the log.
func Outcomes(in OutcomeInput) []FindingOutcome {
	if in.Repo == "" || !isReviewRole(in.Role) || !shaRE.MatchString(in.Head) {
		return nil
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	var order []string
	previous := map[string]map[string]any{}
	recorded := map[string]map[string]recordedAt{}
	elsewhere, heads := map[string]bool{}, map[string]bool{}
	forget := func(task string) {
		if _, ok := previous[task]; ok {
			delete(previous, task)
			order = without(order, task)
		}
	}
	for _, row := range in.History.Rows {
		head, task, outcome := textOf(row, "head"), textOf(row, "task"), textOf(row, "outcome")
		heads[head] = true
		// A report is what a stage said at that head. A carried row is not one.
		reported := outcome == "unresolved" || outcome == "duplicate"
		switch {
		case textOf(row, "stage") != in.Role:
			if reported && head == in.Head {
				elsewhere[task] = true
			}
		case outcome == "fixed" || outcome == "rejected":
			forget(task)
			delete(recorded, task)
		case reported || outcome == "unknown":
			// A carried row has no discovery of its own: keep the report's.
			merged := map[string]any{}
			for k, v := range previous[task] {
				merged[k] = v
			}
			for k, v := range row {
				merged[k] = v
			}
			if _, ok := previous[task]; !ok {
				order = append(order, task)
			}
			previous[task] = merged
			if recorded[task] == nil {
				recorded[task] = map[string]recordedAt{}
			}
			site := textOf(row, "site")
			if _, ok := recorded[task][site]; !ok {
				recorded[task][site] = parseStamp(textOf(row, "ts"))
			}
		}
	}
	scope := []any{in.Repo, in.Issue, in.PR}
	base := FindingOutcome{
		Repo: in.Repo, Issue: in.Issue, PR: in.PR, Head: in.Head, Stage: in.Role, Time: isoStamp(now),
	}
	type mark struct{ reply, cause string }
	marks := map[string]mark{}
	for _, line := range in.Replies {
		rest, ok := strings.CutPrefix(line, "FINDING ")
		if !ok {
			continue
		}
		site, groups, ok := matchSite(rest, replyTail)
		if !ok {
			continue
		}
		cause := ""
		if contains(findingCauses, groups[1]) {
			cause = groups[1]
		}
		if key := partsDigest(scope, site); marks[key] == (mark{}) {
			marks[key] = mark{reply: groups[0], cause: cause}
		}
	}
	// The developer's word and cause answer a finding recorded before they were
	// written: a new finding at that site has neither. Neither closes it.
	answer := func(row FindingOutcome) FindingOutcome {
		var sites []string
		for site := range recorded[row.Task] {
			sites = append(sites, site)
		}
		sort.Strings(sites)
		for _, site := range sites {
			first := recorded[row.Task][site]
			if m, ok := marks[site]; ok && first.known && !first.at.After(in.Replied) {
				row.Reply = m.reply
				if m.cause != "" {
					row.Cause = m.cause
				}
				row.answered = true
				return row
			}
		}
		return row
	}
	resolutions := map[string][]resolution{}
	origins := map[string][]string{}
	for _, line := range in.Lines {
		if r, ok := readResolution(line); ok {
			key := partsDigest(scope, r.cause)
			resolutions[key] = append(resolutions[key], r)
		}
		if m := originRE.FindStringSubmatch(line); m != nil && heads[m[3]] && m[3] != in.Head {
			if _, _, ok := matchSite(m[4], evidenceTail); ok {
				key := partsDigest(scope, m[1])
				origins[key] = append(origins[key], m[2])
			}
		}
	}
	found, unread := ReadFindings(in.Lines)
	unreadable := unread > 0 || (len(found) == 0 && Blocking(in.Lines))
	var rows []FindingOutcome
	if unreadable {
		// First, so no cap on the rows can drop it.
		row := base
		row.Task, row.Outcome, row.summary = partsDigest(scope, in.Role, in.Head, "unreadable"), "unreadable", true
		rows = append(rows, row)
	}
	current := map[string]bool{}
	done := map[string]FindingOutcome{}
	for _, f := range found {
		task, root := partsDigest(scope, []any{in.Role, f.Line}), ""
		if f.Tagged() {
			task, root = partsDigest(scope, []any{f.Cause, f.Fix, f.Test}), partsDigest(scope, f.Cause)
		}
		site := partsDigest(scope, f.Site)
		if row, ok := done[task]; ok {
			row.Site = site
			rows = append(rows, row)
			continue
		}
		prior := previous[task]
		forget(task)
		discovery := "unknown"
		switch {
		case prior != nil:
			// The same head again is a restart, not a finding that survived a fix.
			if textOf(prior, "opened") != in.Head {
				discovery = "repeat"
			} else if was := textOf(prior, "discovery"); was != "" {
				discovery = was
			}
		case root != "" && len(origins[root]) == 1:
			discovery = origins[root][0]
		case in.History.Complete && onlyHead(heads, in.Head):
			discovery = "first"
		}
		row := base
		row.Task, row.Root, row.Site, row.Discovery, row.Outcome = task, root, site, discovery, "unresolved"
		// Another role already reported it here; a restart keeps its first answer.
		if f.Tagged() && elsewhere[task] &&
			!(textOf(prior, "head") == in.Head && textOf(prior, "outcome") == "unresolved") {
			row.Outcome = "duplicate"
		}
		row.Opened = in.Head
		if opened := textOf(prior, "opened"); shaRE.MatchString(opened) {
			row.Opened = opened
		}
		row.Reply, row.Cause = textOf(prior, "reply"), textOf(prior, "cause")
		done[task] = answer(row)
		current[root] = true
		rows = append(rows, done[task])
	}
	for _, task := range order {
		prior := previous[task]
		root, opened, site := textOf(prior, "root"), textOf(prior, "opened"), textOf(prior, "site")
		if !digestRE.MatchString(site) || !digestRE.MatchString(task) || !shaRE.MatchString(opened) {
			continue
		}
		if !digestRE.MatchString(root) {
			root = ""
		}
		row := base
		row.Task, row.Root, row.Opened, row.Site, row.Outcome = task, root, opened, site, "unknown"
		if root != "" && !current[root] && len(resolutions[root]) == 1 {
			sharing := 0
			for _, other := range previous {
				if textOf(other, "root") == root {
					sharing++
				}
			}
			// The commit that raised a finding cannot hold its fix. Rejecting a
			// false alarm needs no new commit.
			said := resolutions[root][0]
			if sharing == 1 && said.source == opened && (said.decision == "rejected" || said.source != in.Head) {
				row.Outcome = said.decision
			}
		}
		row.Reply, row.Cause = textOf(prior, "reply"), textOf(prior, "cause")
		rows = append(rows, answer(row))
	}
	if len(found) == 0 && len(order) == 0 && !unreadable {
		row := base
		row.Task, row.Outcome, row.summary = partsDigest(scope, in.Role, in.Head, "reviewed"), "reviewed", true
		rows = append(rows, row)
	}
	return rows
}

type recordedAt struct {
	at    time.Time
	known bool
}

// parseStamp reads an ISO time. One that cannot be read is never proven older
// than a reply.
func parseStamp(value string) recordedAt {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999Z0700", "2006-01-02 15:04:05.999999999Z07:00"} {
		if at, err := time.Parse(layout, value); err == nil {
			return recordedAt{at: at, known: true}
		}
	}
	for _, layout := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999", "2006-01-02T15:04", "2006-01-02"} {
		if at, err := time.ParseInLocation(layout, value, time.Local); err == nil {
			return recordedAt{at: at, known: true}
		}
	}
	return recordedAt{}
}

func isoStamp(at time.Time) string {
	at = at.UTC().Truncate(time.Microsecond)
	if at.Nanosecond() == 0 {
		return at.Format("2006-01-02T15:04:05") + "+00:00"
	}
	return at.Format("2006-01-02T15:04:05.000000") + "+00:00"
}

func onlyHead(heads map[string]bool, head string) bool {
	for h := range heads {
		if h != head {
			return false
		}
	}
	return true
}

func policyLines(lines []string) []string {
	var rows []string
	for _, line := range lines {
		if strings.HasPrefix(line, "Policy ") {
			rows = append(rows, line)
		}
	}
	return rows
}

func isEvidence(line string) bool {
	for _, start := range evidenceStarts {
		if strings.HasPrefix(line, start) {
			return true
		}
	}
	return false
}

func isReviewRole(role string) bool {
	return role == "reviewer" || role == "security" || role == "adversarial"
}

// sitePath is a site without its line reference.
func sitePath(site string) string {
	if i := strings.LastIndexByte(site, ':'); i >= 0 {
		return site[:i]
	}
	return site
}

func textOf(row map[string]any, key string) string {
	value, _ := row[key].(string)
	return value
}

func contains(list []string, item string) bool {
	for _, have := range list {
		if have == item {
			return true
		}
	}
	return false
}

func without(list []string, item string) []string {
	var kept []string
	for _, have := range list {
		if have != item {
			kept = append(kept, have)
		}
	}
	return kept
}

func hexDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// partsDigest is the task identity v0.29.0 records: the SHA-256 of the parts as
// Python's json.dumps writes them.
func partsDigest(parts ...any) string { return hexDigest([]byte(pythonJSON(parts))) }

type pair struct {
	key   string
	value any
}

func orNull(text string) any {
	if text == "" {
		return nil
	}
	return text
}

// pythonJSON writes strings, ints, nil, lists and ordered objects as Python's
// json.dumps does by default.
func pythonJSON(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case int:
		return fmt.Sprintf("%d", v)
	case string:
		return pythonString(v)
	case []any:
		items := make([]string, len(v))
		for i, item := range v {
			items[i] = pythonJSON(item)
		}
		return "[" + strings.Join(items, ", ") + "]"
	case []pair:
		items := make([]string, len(v))
		for i, item := range v {
			items[i] = pythonString(item.key) + ": " + pythonJSON(item.value)
		}
		return "{" + strings.Join(items, ", ") + "}"
	default:
		return pythonString(fmt.Sprint(v))
	}
}

func pythonString(text string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range text {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r >= ' ' && r <= '~':
			b.WriteRune(r)
		case r > 0xffff:
			r -= 0x10000
			fmt.Fprintf(&b, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// isSpace is Python's str.isspace for one character.
func isSpace(r rune) bool {
	switch {
	case r >= '\t' && r <= '\r', r >= 0x1c && r <= ' ', r == 0x85, r == 0xa0, r == 0x1680:
		return true
	case r >= 0x2000 && r <= 0x200a, r == 0x2028, r == 0x2029, r == 0x202f, r == 0x205f, r == 0x3000:
		return true
	}
	return false
}

func strip(text string) string { return strings.TrimFunc(text, isSpace) }

// splitLines is Python's str.splitlines.
func splitLines(text string) []string {
	var lines []string
	start := 0
	for i, r := range text {
		if i < start {
			continue
		}
		switch r {
		case '\n', '\v', '\f', '\r', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			lines = append(lines, text[start:i])
			start = i + utf8.RuneLen(r)
			if r == '\r' && strings.HasPrefix(text[start:], "\n") {
				start++
			}
		}
	}
	if start < len(text) {
		lines = append(lines, text[start:])
	}
	return lines
}

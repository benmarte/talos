package bookkeeping

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"

	checklist "github.com/benmarte/talos/internal/review"
)

// ── a fix round that answers only PR metadata (#1714) ───────────────────────
//
// A reviewer that blocks only on the pull request's body names the site
// PR-body:<line> in its finding lines. Its fix round leaves the head as it was,
// so the unchanged-head backstop would end it. It does not when every finding
// of the round is such a site and the provider's readback of the same pull
// request at the same head shows each named line changed: the named line's
// text, whitespace collapsed, is no line of the body any more, and the body
// differs beyond whitespace. A line moved by an edit elsewhere keeps its text,
// so it does not count. A blank named line, one past the end or one whose text
// is also another line of the body cannot be told apart, and proves nothing.
//
// A PR-title:1 finding never makes such a round: no provider adapter edits a
// title, so a round that names one, alone or with others, takes the backstop.
//
// Only digests of those texts are kept, on disk, from before the round, so a
// restart compares against the text the round started from. A verified round
// leaves a re-review marker on the pull request: the reviewer's and the
// adversarial reviewer's older approvals stop counting everywhere they are
// read, and both review that head again before any merge. The record stays
// until that marker is written; a run that ended before the round's close
// finishes the check before it routes the pull request again. Anything else,
// and any read or write that fails, leaves the backstop as it was.

// metaAsk is what a metadata round must change: body lines by their 1-based
// number.
type metaAsk struct {
	lines []int
}

// metaRangeMax bounds the lines one finding may name.
const metaRangeMax = 20

// metadataAsk is what a round must change: every frame of its summary is the
// reviewer's, and every finding line of it names a PR-body site. False for
// anything else, a PR-title site, a frame without a finding or a line meant as
// a finding that is not in the shape among them.
func metadataAsk(r *Round) (metaAsk, bool) {
	var a metaAsk
	if r.Stage != "reviewer" || r.Red != "" || r.CI || r.QA || r.Conflict || r.SpecKey != "" || r.Head == "" {
		return a, false
	}
	frames, ok := reviewFrames(r.Summary)
	if !ok || len(frames) == 0 {
		return a, false
	}
	for _, f := range frames {
		if f.role != "reviewer" {
			return metaAsk{}, false
		}
		found, unread := readFindings(findingLines(f.body))
		if len(found) == 0 || unread > 0 {
			return metaAsk{}, false
		}
		for _, x := range found {
			i := strings.LastIndexByte(x.site, ':')
			lo, hi, ok := lineRange(x.site[i+1:])
			if !ok {
				return metaAsk{}, false
			}
			if x.site[:i] != "PR-body" || hi-lo >= metaRangeMax {
				return metaAsk{}, false
			}
			for n := lo; n <= hi; n++ {
				if !slices.Contains(a.lines, n) {
					a.lines = append(a.lines, n)
				}
			}
		}
	}
	slices.Sort(a.lines)
	return a, len(a.lines) > 0
}

// lineRange reads `<n>` or `<n>-<m>`, m not below n.
func lineRange(ref string) (lo, hi int, ok bool) {
	first, last, ranged := strings.Cut(ref, "-")
	lo, err := strconv.Atoi(first)
	if err != nil || lo < 1 || !allDigits(first) {
		return 0, 0, false
	}
	hi = lo
	if ranged {
		if hi, err = strconv.Atoi(last); err != nil || hi < lo || !allDigits(last) {
			return 0, 0, false
		}
	}
	return lo, hi, true
}

// reviewFrame is one role's block of a round summary.
type reviewFrame struct {
	role string
	body []byte
}

// reviewFrames splits a summary that holds nothing but whole review frames, the
// blocks roleFindings writes; false for anything else.
func reviewFrames(data []byte) ([]reviewFrame, bool) {
	var frames []reviewFrame
	pos := 0
	for {
		for pos < len(data) && data[pos] == '\n' {
			pos++
		}
		if pos == len(data) {
			return frames, true
		}
		m := frameOpen.FindSubmatchIndex(data[pos:])
		if m == nil {
			return nil, false
		}
		last := append(append([]byte("\nEND_DATA_"), data[pos+m[4]:pos+m[5]]...), '\n')
		start := pos + m[1]
		i := bytes.Index(data[start:], last)
		if i < 0 {
			return nil, false
		}
		frames = append(frames, reviewFrame{role: string(data[pos+m[2] : pos+m[3]]), body: data[start : start+i]})
		pos = start + i + len(last)
	}
}

// findingLines are the lines of a review answer: the evidence strings of a
// driver result, else the text's own lines.
func findingLines(body []byte) []string {
	var result struct {
		Evidence []string `json:"evidence"`
	}
	if trimmed := bytes.TrimSpace(body); len(trimmed) > 0 && trimmed[0] == '{' && json.Unmarshal(trimmed, &result) == nil {
		var lines []string
		for _, e := range result.Evidence {
			lines = append(lines, strings.Split(e, "\n")...)
		}
		return lines
	}
	return strings.Split(string(body), "\n")
}

// ── the texts ───────────────────────────────────────────────────────────────

// metaView is the body lines the provider shows.
type metaView struct {
	lines []string
}

// collapse is a text with every run of white space one space, trimmed.
func collapse(s string) string { return strings.Join(strings.Fields(s), " ") }

// metaLines are a body's lines, collapsed, by their 1-based number less one.
func metaLines(body string) []string {
	body = strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		lines[i] = collapse(line)
	}
	return lines
}

// metaBody is the body that whitespace alone cannot change.
func metaBody(lines []string) string {
	var kept []string
	for _, line := range lines {
		if line != "" {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

func metaDigest(text string) string { return sum([]byte(text)) }

// ── the record ──────────────────────────────────────────────────────────────

// metaRecord is what a metadata round started from: digests only, never text.
type metaRecord struct {
	issue int
	head  string
	stage string
	// round names this round's re-review comment, so a retry finds it.
	round string
	// closed says the round's close stopped it already.
	closed bool
	body   string
	lines  map[int]string
}

func (m metaRecord) ask() metaAsk {
	var a metaAsk
	for n := range m.lines {
		a.lines = append(a.lines, n)
	}
	slices.Sort(a.lines)
	return a
}

func (m metaRecord) encode() []byte {
	var b strings.Builder
	b.WriteString("issue=" + num(m.issue) + "\nhead=" + m.head + "\nstage=" + m.stage + "\nround=" + m.round + "\n")
	if m.closed {
		b.WriteString("closed=1\n")
	}
	if m.body != "" {
		b.WriteString("body=" + m.body + "\n")
	}
	for _, n := range m.ask().lines {
		b.WriteString("line." + num(n) + "=" + m.lines[n] + "\n")
	}
	return []byte(b.String())
}

// metaPresent says that something is kept at the record's path.
func (k *Keeper) metaPresent(pr int) bool {
	path, ok := k.stateFile("talos-meta-round", pr)
	if !ok {
		return false
	}
	_, err := os.Lstat(path)
	return err == nil
}

// readMeta is the record kept for the pull request; false when there is none
// or it cannot be read whole.
func (k *Keeper) readMeta(pr int) (metaRecord, bool) {
	path, ok := k.stateFile("talos-meta-round", pr)
	if !ok {
		return metaRecord{}, false
	}
	// A link is never followed.
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return metaRecord{}, false
	}
	raw, err := os.ReadFile(path)
	if err != nil || !bytes.HasSuffix(raw, []byte("\n")) {
		return metaRecord{}, false
	}
	m := metaRecord{lines: map[int]string{}}
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		key, val, ok := strings.Cut(line, "=")
		if !ok || val == "" || seen[key] {
			return metaRecord{}, false
		}
		seen[key] = true
		switch {
		case key == "issue":
			n, err := strconv.Atoi(val)
			if err != nil || !allDigits(val) {
				return metaRecord{}, false
			}
			m.issue = n
		case key == "head":
			m.head = val
		case key == "stage":
			m.stage = val
		case key == "round":
			if len(val) != 32 || !hexOnly.MatchString(val) {
				return metaRecord{}, false
			}
			m.round = val
		case key == "closed":
			if val != "1" {
				return metaRecord{}, false
			}
			m.closed = true
		case key == "body":
			if !digest64.MatchString(val) {
				return metaRecord{}, false
			}
			m.body = val
		case strings.HasPrefix(key, "line."):
			n, err := strconv.Atoi(key[len("line."):])
			if err != nil || n < 1 || !allDigits(key[len("line."):]) || !digest64.MatchString(val) {
				return metaRecord{}, false
			}
			m.lines[n] = val
		default:
			return metaRecord{}, false
		}
	}
	if m.issue < 1 || !shaLong.MatchString(m.head) || m.stage == "" || m.round == "" ||
		m.body == "" || len(m.lines) == 0 {
		return metaRecord{}, false
	}
	return m, true
}

func (k *Keeper) writeMeta(pr int, m metaRecord) error {
	path, ok := k.stateFile("talos-meta-round", pr)
	if !ok {
		return errors.New("no state directory")
	}
	return k.writeState(path, "talos-meta-round."+num(pr)+".*", m.encode())
}

func (k *Keeper) dropMeta(pr int) error {
	path, ok := k.stateFile("talos-meta-round", pr)
	if !ok {
		return errors.New("no state directory")
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// metaStopped marks the record of a round whose developer ended the run: no
// close follows, so the next run's check writes a re-review marker for a
// changed body but does not stop the round a second time.
func (k *Keeper) metaStopped(pr int) {
	if m, ok := k.readMeta(pr); ok && !m.closed {
		m.closed = true
		_ = k.writeMeta(pr, m)
	}
}

// spendMeta drops the record; one that cannot be dropped stops the run, so no
// later run repeats a check whose marker would void newer approvals.
func (c *call) spendMeta(pr int) error {
	if c.k.dropMeta(pr) != nil {
		return stop("state-unavailable pr=" + num(pr) + " detail=meta-round-undropped")
	}
	return nil
}

// matches says that the record is the one of this round's ask at its head.
func (m metaRecord) matches(r *Round, a metaAsk) bool {
	b := m.ask()
	return m.issue == r.Issue && m.head == r.Head && m.stage == r.Stage && slices.Equal(a.lines, b.lines)
}

// ── the readback ────────────────────────────────────────────────────────────

// jsonText is a JSON string's value; null, a number or anything else is none.
func jsonText(raw json.RawMessage) (string, bool) {
	var text string
	if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] != '"' || json.Unmarshal(t, &text) != nil {
		return "", false
	}
	return text, true
}

// metaRead is the pull request's body lines as the provider has them at head.
// Each provider's view-pr keeps the description in its own field:
// GitHub's `body`, GitLab's `description` (its `body` copies it) and Azure
// DevOps' `description`; and the head it shows, when it shows one, must be
// this head. Any other provider, a failed read, an answer for another head or
// a description that is missing or not text (null among them) proves nothing.
func (c *call) metaRead(ctx context.Context, pr int, head string, a metaAsk) (metaView, bool) {
	var none metaView
	provider := c.k.cfg("vcs.review")
	if provider == "" {
		provider = c.k.cfg("vcs.provider")
	}
	bodyField := map[string]string{"github": "body", "github-api": "body", "gitlab": "description", "azure": "description"}[provider]
	if bodyField == "" {
		return none, false
	}
	r := c.vcs(ctx, "pr-head", num(pr))
	if !r.ok() || r.out != head {
		return none, false
	}
	v := c.vcs(ctx, "view-pr", num(pr))
	var doc map[string]json.RawMessage
	if !v.ok() || json.Unmarshal([]byte(v.out), &doc) != nil || doc == nil {
		return none, false
	}
	shown, given := json.RawMessage(nil), false
	switch provider {
	case "gitlab":
		shown, given = doc["sha"]
	case "azure":
		if source, ok := doc["lastMergeSourceCommit"]; ok {
			var commit map[string]json.RawMessage
			if json.Unmarshal(source, &commit) != nil || commit == nil {
				return none, false
			}
			shown, given = commit["commitId"]
		}
	default:
		shown, given = doc["headRefOid"]
	}
	if given {
		if oid, ok := jsonText(shown); !ok || oid != head {
			return none, false
		}
	}
	body, ok := jsonText(doc[bodyField])
	if !ok || len(a.lines) == 0 {
		return none, false
	}
	return metaView{lines: metaLines(body)}, true
}

// metaChanged says that every body line the record names changed in view.
func metaChanged(m metaRecord, view metaView) bool {
	if len(m.lines) == 0 || metaDigest(metaBody(view.lines)) == m.body {
		return false
	}
	now := map[string]bool{}
	for _, line := range view.lines {
		if line != "" {
			now[metaDigest(line)] = true
		}
	}
	for _, d := range m.lines {
		if now[d] {
			return false
		}
	}
	return true
}

// ── the round ───────────────────────────────────────────────────────────────

// BodyOnly says that the developer of an opened round answers with the PR body
// alone: every finding is a reviewer PR-body site and the readback the round
// started from is kept, so its close judges that body, not the head. False
// whenever the close would be the backstop's.
func (k *Keeper) BodyOnly(r *Round) bool {
	a, ok := metadataAsk(r)
	if !ok {
		return false
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	m, found := k.readMeta(r.PR)
	return found && !m.closed && m.matches(r, a)
}

// metaBefore keeps the readback a counted metadata round starts from. A new
// round reads it again, so a later round needs a change of its own; a resumed
// round keeps the one its first dispatch read. When it cannot be read, a named
// line cannot be told apart or the record cannot be kept there is no record,
// and the round's close is the backstop's.
func (c *call) metaBefore(ctx context.Context, r *Round) {
	a, ok := metadataAsk(r)
	if r.Resumed && ok {
		if m, found := c.k.readMeta(r.PR); found && m.matches(r, a) {
			return
		}
	}
	if c.k.dropMeta(r.PR) != nil || !ok {
		return
	}
	note := func(detail string) { c.note("metadata", "pr="+num(r.PR)+" detail="+detail) }
	view, ok := c.metaRead(ctx, r.PR, r.Head, a)
	if !ok {
		note("readback-unavailable")
		return
	}
	m := metaRecord{issue: r.Issue, head: r.Head, stage: r.Stage, lines: map[int]string{}}
	for _, n := range a.lines {
		if n > len(view.lines) || view.lines[n-1] == "" {
			note("line-unverifiable")
			return
		}
		for i, line := range view.lines {
			if i != n-1 && line == view.lines[n-1] {
				note("line-unverifiable")
				return
			}
		}
		m.lines[n] = metaDigest(view.lines[n-1])
	}
	m.body = metaDigest(metaBody(view.lines))
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		note("record-unwritten")
		return
	}
	m.round = hex.EncodeToString(nonce[:])
	if c.k.writeMeta(r.PR, m) != nil {
		note("record-unwritten")
	}
}

// metaClose judges the close of a metadata round. fixed: every body line its
// findings named changed at its head, the re-review marker is on the pull
// request, and the record and the kept round are spent, so the next pass
// routes the pull request to the reviewer and the adversarial reviewer again.
// Not fixed and no error: the backstop decides. A readback that cannot be made
// keeps the record for the next run's check; an unchanged one spends it.
func (c *call) metaClose(ctx context.Context, r *Round) (fixed bool, err error) {
	a, ok := metadataAsk(r)
	if !ok {
		return false, nil
	}
	m, ok := c.k.readMeta(r.PR)
	if !ok || !m.matches(r, a) {
		return false, nil
	}
	view, ok := c.metaRead(ctx, r.PR, r.Head, a)
	if !ok {
		m.closed = true
		if c.k.writeMeta(r.PR, m) != nil {
			c.note("metadata", "pr="+num(r.PR)+" detail=record-unwritten")
		}
		return false, nil
	}
	if !metaChanged(m, view) {
		_ = c.k.dropMeta(r.PR)
		return false, nil
	}
	if !c.say(ctx, "comment-pr", r.PR, rereviewText(m)) {
		return true, stop("state-unavailable pr=" + num(r.PR) + " detail=rereview-unwritten")
	}
	if err := c.spendMeta(r.PR); err != nil {
		return true, err
	}
	c.k.dropRound(r.PR)
	c.note("metadata", "pr="+num(r.PR)+" detail=changed-at-head")
	return true, nil
}

// metaOrphan finishes a metadata round whose kept round is gone and whose
// record is not: the run ended between the developer's result and the round's
// close, or the close could not read the pull request back. A changed body gets
// its re-review marker before the pull request is routed again
// (rerouted); an unchanged one gets the backstop's stop, unless the close took
// it already; a new head spends the record, as every approval is judged by
// that head now. A record or a readback that cannot be read stops the run.
func (c *call) metaOrphan(ctx context.Context, pr, issue int) (rerouted bool, err error) {
	if !c.k.metaPresent(pr) {
		return false, nil
	}
	m, ok := c.k.readMeta(pr)
	if !ok || m.issue != issue {
		return false, stop("state-unavailable pr=" + num(pr) + " detail=meta-round-unreadable")
	}
	head, err := c.head(ctx, pr, false)
	if err != nil {
		return false, err
	}
	if head != m.head {
		return false, c.spendMeta(pr)
	}
	view, ok := c.metaRead(ctx, pr, head, m.ask())
	if !ok {
		return false, stop("state-unavailable pr=" + num(pr) + " detail=meta-readback-unavailable")
	}
	if !metaChanged(m, view) {
		if err := c.spendMeta(pr); err != nil || m.closed {
			return false, err
		}
		return false, c.unchanged(ctx, pr, issue, m.head, "", false)
	}
	text := rereviewText(m)
	there, read := c.posted(ctx, false, pr, strings.TrimRight(text, "\n")+"\n")
	if !read || !there && !c.say(ctx, "comment-pr", pr, text) {
		return false, stop("state-unavailable pr=" + num(pr) + " detail=rereview-unwritten")
	}
	if err := c.spendMeta(pr); err != nil {
		return false, err
	}
	c.note("metadata", "pr="+num(pr)+" detail=changed-at-head")
	return true, nil
}

// rereviewText is the comment that makes the judging roles review again. Its
// round line ties it to one round, so a retry finds it instead of voiding a
// newer approval.
func rereviewText(m metaRecord) string {
	return "**Talos:** the PR body changed at " + m.head + " to answer review findings, with no new commit (#1714). " +
		"The " + strings.Join(checklist.RereviewRoles, " and ") + " approvals of this PR no longer count; those reviews run again before any merge.\n\n" +
		"round=" + m.round + "\n" + checklist.RereviewMarker(m.head, checklist.RereviewRoles) + "\n"
}

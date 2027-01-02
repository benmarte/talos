package bookkeeping

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	checklist "github.com/benmarte/talos/internal/review"
)

// ── done ────────────────────────────────────────────────────────────────────

// Done is one finished stage, the arguments of `talos.sh done`.
type Done struct {
	Role    string
	Issue   int
	PR      int
	Verdict string
	Summary []byte

	// Shape is empty, "design-review" or "spec-repair" (both PM stages).
	Shape string

	// Draft says that pull requests are reviewed as drafts.
	Draft bool

	// CIPending marks a QA FAIL that only waits for a check.
	CIPending bool

	Tokens    *int
	ToolUses  *int
	DurationS *int
	Model     string
	SHA       string

	// Dispatch is the driver's identity of the stage. With one, the driver has
	// ended the stage's observers itself.
	Dispatch string

	// Driver says that `run` drives the stage: it has ended the observers and
	// redraws the status page itself.
	Driver bool

	// FixRound marks a developer's fix round: it never acknowledges a spec that
	// changed meanwhile.
	FixRound bool

	// Fix is the pinned correction of a spec-changed round.
	Fix *SpecFix

	// StampRecord is the record of what a first developer's prompt was built
	// from, under the owner's design gate. Nil when no driver made one.
	StampRecord *string

	// DocsSkip marks the stamp of a docs gate that needed no docs stage.
	DocsSkip bool

	ownerRetryHead string

	// Reason is the driver's own read of what went wrong, from the stage's
	// opening line; Head is the head a PR stage was read at. Both are empty
	// when unread, and neither is ever taken from the stage's prose.
	Reason string
	Head   string

	// Retrying marks a QA environment failure the driver runs again on the same
	// head at once: the issue is not parked, so no decision is kept for it.
	Retrying bool

	// Resume says that an earlier call with these arguments may have been cut
	// off. Comments are then looked for before they are posted.
	Resume bool
}

// SpecFix is a correction's pinned spec document, its key, and the head the
// correction ended at.
type SpecFix struct {
	Document []byte
	Key      string
	Head     string
}

// Result is the answer of Done.
type Result struct {
	// OK is false when the call stopped; Stop then holds the text after
	// `stop `, and nothing else was collected.
	OK   bool
	Stop string

	// Next is continue, stop, redispatch, ci-pending, batch, or
	// `fix-round stage=<role>`.
	Next string

	// SpecCheck is the slug of a refused spec.
	SpecCheck string

	Spend    string
	Warnings []string

	// Decision is the run line of the decision kept for a blocked outcome.
	Decision string

	// DecisionKind is the kind of that decision.
	DecisionKind DecisionKind

	// Held are the writes whose outcome is not known.
	Held []Held

	// Output and Exit are what the verb prints and its exit status.
	Output string
	Exit   int
}

// DoneArgs reads the arguments of `done`. read returns a summary file's text,
// with the name `-` for stdin. A refusal is returned as the finished Result.
func DoneArgs(args []string, read func(name string) ([]byte, error)) (Done, *Result) {
	var d Done
	refuse := func(err error) (Done, *Result) {
		c := &call{}
		lines, line, code := c.finish(err)
		return d, &Result{Stop: line, Output: Render(lines), Exit: code}
	}
	usage := stopUsage("usage")
	if len(args) > 0 {
		d.Role, args = args[0], args[1:]
	}
	if !contains(Roles, d.Role) {
		return refuse(stopUsage("unknown-role"))
	}
	file := ""
	for len(args) > 0 {
		flag := args[0]
		switch flag {
		case "--draft":
			d.Draft, args = true, args[1:]
			continue
		case "--ci-pending":
			d.CIPending, args = true, args[1:]
			continue
		}
		if len(args) < 2 {
			return refuse(usage)
		}
		val := args[1]
		args = args[2:]
		whole := func() (*int, bool) {
			if val == "" {
				return nil, true
			}
			n, err := strconv.Atoi(val)
			if err != nil || !allDigits(val) {
				return nil, false
			}
			return &n, true
		}
		ok := true
		var n *int
		switch flag {
		case "--issue":
			if n, ok = whole(); n != nil {
				d.Issue = *n
			}
		case "--pr":
			if n, ok = whole(); n != nil {
				d.PR = *n
			}
		case "--tokens":
			d.Tokens, ok = whole()
		case "--tool-uses":
			d.ToolUses, ok = whole()
		case "--duration-s":
			d.DurationS, ok = whole()
		case "--verdict":
			d.Verdict = val
		case "--summary-file":
			file = val
		case "--shape":
			d.Shape = val
			ok = d.Role == "pm" && (val == "design-review" || val == "spec-repair")
		case "--model":
			d.Model = val
		case "--sha":
			d.SHA = val
		default:
			ok = false
		}
		if !ok {
			return refuse(usage)
		}
	}
	if file == "" {
		return refuse(usage)
	}
	if err := d.check(); err != nil {
		return refuse(err)
	}
	text, err := read(file)
	if err != nil {
		return refuse(stop("file-unreadable"))
	}
	d.Summary = text
	return d, nil
}

var (
	shaArg   = regexp.MustCompile(`^[0-9a-fA-F]{4,64}$`)
	modelArg = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)
)

// check refuses a call before anything is written.
func (d *Done) check() error {
	usage := stopUsage("usage")
	if !contains(Roles, d.Role) {
		return stopUsage("unknown-role")
	}
	switch d.Shape {
	case "":
	case "design-review", "spec-repair":
		if d.Role != "pm" {
			return usage
		}
	default:
		return usage
	}
	if d.Issue < 1 || d.PR < 0 || d.CIPending && (d.Role != "qa" || d.Verdict != "FAIL") {
		return usage
	}
	for _, n := range []*int{d.Tokens, d.ToolUses, d.DurationS} {
		if n != nil && *n < 0 {
			return usage
		}
	}
	if d.SHA != "" && !shaArg.MatchString(d.SHA) {
		return usage
	}
	list := Verdicts(d.Role)
	known := d.Verdict == "BLOCKED" || d.Verdict != "" && contains(list, d.Verdict) ||
		d.Verdict == "" && (d.Role == "docs" || len(list) == 0)
	if !known {
		return stopUsage("verdict-invalid")
	}
	needsPR := false
	switch d.Role {
	case "qa", "reviewer", "security", "adversarial":
		needsPR = true
	case "developer":
		needsPR = d.Verdict == "PR_OPENED"
	case "docs":
		needsPR = strings.HasPrefix(d.Verdict, "RESTAMP_")
	}
	if needsPR && d.PR == 0 {
		return usage
	}
	return nil
}

// failing says that a verdict does not let the issue go on as it is.
func failing(verdict string) bool {
	switch verdict {
	case "CHANGES", "FINDINGS", "FAIL", "RESTAMP_FAIL", "BLOCKED", "ALREADY_FIXED",
		"DUPLICATE", "NEEDS_MORE_INFO", "SECURITY_THREAT":
		return true
	}
	return false
}

// Done records the end of a stage: it sets right what a failing verdict must
// set right first, checks the spec a stage put up, moves the card, relays the
// summary, writes the events, stamps the spec a pull request was built from and
// frees the lease. It counts no attempt but a refused spec's: the gate of the
// next round does.
func (k *Keeper) Done(ctx context.Context, d Done) Result {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.done(ctx, d)
}

// closing is what done carries from step to step.
type closing struct {
	*call
	d Done

	// slug, next and doc come from the spec check.
	slug string
	next string
	doc  *specDoc

	// halted is a next=stop a later step decided.
	halted bool
}

func (k *Keeper) done(ctx context.Context, d Done) Result {
	c := &call{k: k, key: "done", issue: d.Issue, resume: d.Resume}
	next, slug, err := c.done(ctx, d)
	if err == nil {
		if slug != "" {
			c.emit("spec_check", slug)
		}
		if !d.Driver && k.env.Redraw != nil && !c.unjudged {
			if err := k.env.Redraw(ctx); err != nil && ctx.Err() == nil {
				c.warn("map-failed")
			}
		}
		c.emit("next", next)
	}
	lines, line, code := c.finish(err)
	r := Result{OK: err == nil, Stop: line, Held: c.held, Output: Render(lines), Exit: code, Decision: c.decision, DecisionKind: c.decisionKind}
	if r.OK {
		r.Next, r.SpecCheck = next, slug
		r.Spend, r.Warnings = value(lines, "spend"), c.warnings()
	}
	return r
}

func (c *call) done(ctx context.Context, d Done) (next, slug string, err error) {
	if err := d.check(); err != nil {
		return "", "", err
	}
	d.Summary = cutBytes(d.Summary, summaryLimit)
	if len(d.Summary) == 0 {
		return "", "", stop("summary-empty")
	}
	s := &closing{call: c, d: d}

	// A stage that got no verify slot judged nothing: nothing is recorded.
	if d.Verdict == "BLOCKED" && c.k.slotsOn() {
		ending := SlotEnding(d.Summary)
		c.unjudged = ending != ""
		switch ending {
		case "verify-slot":
			c.emit("done", "ok")
			return "redispatch", "", nil
		case "stop-requested":
			c.release(ctx, d.Issue)
			c.emit("done", "ok")
			return "stop", "", nil
		}
	}
	reasons, err := s.observers(ctx)
	if err != nil {
		return "", "", err
	}
	if err := s.design(ctx); err != nil {
		return "", "", err
	}
	if err := s.first(ctx); err != nil {
		return "", "", err
	}
	c.emit("done", "ok")
	if err := s.spec(ctx); err != nil {
		return "", "", err
	}
	s.announce(ctx, reasons)
	next = s.follow()
	stopped, err := s.stamps(ctx)
	if err != nil {
		return "", "", err
	}
	if stopped {
		next = "stop"
	}
	repair := s.d.Shape == "spec-repair"
	if repair && s.d.PR > 0 && s.slug == "" && s.d.Verdict == "" {
		if !c.vcs(ctx, "label-issue", num(s.d.Issue), "--remove", LabelDev).ok() {
			return "", "", stop("label-failed")
		}
	}
	if d.ownerRetryHead != "" && !stopped {
		if err := c.completeOwnerQA(ctx, d); err != nil {
			return "", "", err
		}
	}
	// The stage's work is complete: the next `next` answers at once.
	c.release(ctx, s.d.Issue)
	if repair && s.d.PR > 0 && s.d.Verdict == "" && s.doc == nil {
		return "", "", stop("state-unavailable")
	}
	if s.slug != "" {
		next = s.next
	}
	return next, s.slug, nil
}

// observers ends the stage's observers. A reason they give becomes the failing
// verdict of a judging role, and refuses the end of any other.
func (s *closing) observers(ctx context.Context) ([]string, error) {
	d := &s.d
	if d.Driver || d.Dispatch != "" || s.k.env.Observers == nil {
		return nil, nil
	}
	report := s.k.env.Observers(ctx, d.Role, d.Issue, d.PR, d.Verdict)
	for _, w := range report.Warnings {
		s.note("observers", "warning: "+w)
	}
	if report.Section != "" && report.Section != "-" && s.k.env.PostObservers != nil {
		s.k.env.PostObservers(ctx, d.Role, d.Issue, d.PR, report.Section)
	}
	if len(report.Reasons) == 0 {
		return nil, nil
	}
	switch d.Role {
	case "qa", "reviewer", "security", "adversarial":
		if !failing(d.Verdict) {
			d.Verdict = map[string]string{"qa": "FAIL", "reviewer": "CHANGES"}[d.Role]
			if d.Verdict == "" {
				d.Verdict = "FINDINGS"
			}
		}
		return report.Reasons, nil
	}
	return nil, stop("observer")
}

// design is the PM's decision on a design, or a designer that changed nothing.
func (s *closing) design(ctx context.Context) error {
	d := &s.d
	if d.Shape == "design-review" {
		if d.PR != 0 || !s.k.designPM() {
			return stopUsage("usage")
		}
		if d.Verdict == "BLOCKED" {
			return nil
		}
		if s.k.env.Design.Decide == nil {
			return stop("verdict-invalid")
		}
		text, err := s.k.env.Design.Decide(ctx, d.Issue, d.Summary)
		if err != nil {
			s.note("design", errorText(err))
			return stop("verdict-invalid")
		}
		if len(text) > 0 && !s.say(ctx, "comment-issue", d.Issue, string(text)) {
			return stop("comment-failed")
		}
		return nil
	}
	if d.Role == "designer" && d.Verdict == "" && s.k.designPM() {
		// A redesign that leaves the rejected proposal as it was must not loop.
		if s.k.env.Design.Changed == nil || s.k.env.Design.Changed(ctx, d.Issue) != nil {
			d.Verdict = "BLOCKED"
		}
	}
	return nil
}

// first is what a failing verdict sets right before anything is announced: a
// failed draft goes back to a draft, and a stale approval goes.
func (s *closing) first(ctx context.Context) error {
	d := &s.d
	draftFail := d.Role == "qa" && d.Verdict == "FAIL" && d.Draft && !d.CIPending
	if draftFail {
		convert := true
		if s.k.preCIGate(ctx) {
			r := s.vcs(ctx, "pr-is-draft", num(d.PR))
			convert = !r.ok() || r.out != "draft"
		}
		if convert && !s.vcs(ctx, "draft-pr", num(d.PR)).ok() {
			return stop("draft-pr-failed")
		}
	}
	// The refusal is kept before the only label that forces a delta review goes.
	if d.Role == "docs" && d.Verdict == "RESTAMP_FAIL" {
		text := refusalText(d.Summary)
		if text == "" || !s.say(ctx, "comment-pr", d.PR, text) {
			return stop("comment-failed")
		}
	}
	if d.Verdict == "RESTAMP_FAIL" || draftFail {
		label := approvalLabel(d.Role)
		if label == "" || !s.vcs(ctx, "label-pr", num(d.PR), "--remove", label).ok() {
			return stop("label-failed")
		}
	}
	return nil
}

// refusalText is the comment of a refused docs re-stamp: the stage's words as
// one JSON string, with nothing in it a renderer or a reader would act on.
func refusalText(summary []byte) string {
	text := strip(strings.ToValidUTF8(string(summary), "\uFFFD"))
	if text == "" {
		return ""
	}
	if short, cut := cutRunes(text, 10000); cut {
		text = short + " [cut: the refusal was longer]"
	}
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range text {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '<', '@', '`', '$':
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return "**Docs re-stamp refused**\n" + b.String() + "\n" + markerDocsRefusal
}

// spec checks the spec a PM, threat or designer stage put up, and records a
// stage that left no section of its own.
func (s *closing) spec(ctx context.Context) error {
	d := &s.d
	document := d.Role == "pm" || d.Role == "threat" || d.Role == "designer"
	if document && d.Verdict == "" && d.Shape != "design-review" {
		if err := s.checkSpec(ctx); err != nil {
			return err
		}
	}
	if d.Verdict != "" || s.slug != "" {
		return nil
	}
	if d.Role == "threat" || d.Role == "designer" {
		s.recordSection(ctx)
	}
	if d.Role == "designer" && s.k.designOwner() {
		if s.k.env.Design.Sync == nil || s.k.env.Design.Sync(ctx, d.Issue) != nil {
			s.warn("design-sync-failed", "issue="+num(d.Issue))
			s.halted = true
		}
	}
	return nil
}

var specRefusals = []string{
	"tests-line-refused", "tests-line-missing", "tests-line-open",
	"criterion-multi-file", "criteria-missing", "covered-ambiguous",
}

const (
	howMultiFile = "A criterion spanning test files stops red-check after a developer round, so no developer work has started. Each `(test)` or `(same)` criterion names exactly one test file, in its text and in any line that names only its id: split a behaviour that spans files into one criterion per file."
	howCriteria  = "QA reads criteria only from checklist lines, so no developer work has started. A plain bullet is not one: each criterion line starts `- [ ] `, then its id and marker, as in `- [ ] AC1 (test) <criterion>`, `- [ ] AC2 (same: <why>) <criterion>` or `- [ ] AC3 (prose: <why>) <criterion>`."
	howCovered   = "A `(covered: ...)` marker must name each test unambiguously, so no developer work has started. Put a title that holds a comma in backticks, one pair per title, and separate entries with commas. Balance the backticks and put no text between a closing backtick and the next comma."
	howTests     = "QA cannot run this spec's tests, so no developer work has started. The test file paths go on the `**Tests:**` line itself, in backticks, or in a bullet list right under a bare `**Tests:**` label (the list ends at the first blank line). A path holds letters, digits and _ . / - ( ) [ ] only, and nothing else sits on that line but an optional name filter, also in backticks; a note goes on a line of its own, and a test file is named, never left open."
)

// checkSpec puts the spec through the parser QA uses. A refusal counts one PM
// attempt, moves the label back, and says on the issue what to correct, in that
// order. Nothing to check, and a spec that could not be read, leave the flow
// alone: QA's own check stands behind this one.
func (s *closing) checkSpec(ctx context.Context) error {
	issue := num(s.d.Issue)
	repair := s.d.Shape == "spec-repair"
	r := s.vcs(ctx, "view-issue", issue, "--spec")
	doc, ok := decodeSpec(r.out)
	if !r.ok() || !ok {
		s.warn("spec-check-unread", "issue="+issue)
		return nil
	}
	s.doc = &doc
	posted := doc.posted()
	if posted == "" && !repair {
		return nil
	}
	if s.d.Role != "pm" {
		// A refusal goes back to the PM: with none in the flow nothing is checked.
		runs, err := s.k.env.StageApplies(ctx, "pm", []byte(doc.raw))
		if err != nil {
			s.note("flow", errorText(err))
			return stop("state-unavailable")
		}
		if !runs {
			return nil
		}
	}
	text := []byte(posted)
	if repair {
		text = []byte(doc.raw)
	}
	check, err := s.k.env.SpecCheck(ctx, text, repair)
	if err != nil {
		check = Check{Code: -1, Err: errorText(err)}
	}
	s.note("spec-check", check.Err)
	line := strings.TrimRight(check.Out, "\n")
	if check.Code == 0 && line == "spec-check: ok" {
		s.unpark(ctx, s.d.Issue, doc)
		return nil
	}
	slug, why := "", ""
	if rest, ok := strings.CutPrefix(line, "spec-check: refused "); ok && check.Code == 1 {
		for _, known := range specRefusals {
			if after, ok := strings.CutPrefix(rest, known+": "); ok {
				slug, why = known, noMarker(after)
			}
		}
	}
	if slug == "" {
		s.warn("spec-check-unread", "issue="+issue)
		return nil
	}
	s.slug = slug

	// 1. The attempt ledger is the bound of the loop.
	refused := ""
	if r := s.vcs(ctx, "record-attempt", issue, "pm"); r.ok() {
		s.next = "fix-round stage=pm"
	} else {
		refused, s.next = r.msg, "stop"
		if !s.parkLabels(ctx, s.d.Issue) {
			return stop("label-failed")
		}
	}
	// 2. The label is the routing: back to the PM, at the ceiling too.
	if !s.vcs(ctx, "label-issue", issue, "--add", LabelConfirmed, "--remove", LabelDev).ok() {
		return stop("label-failed")
	}
	if refused != "" {
		s.refusedRound(ctx, s.d.Issue, 0, refused)
	}
	// 3. The handoff: a plain comment, so that the PM is handed it.
	how := howTests
	switch slug {
	case "criterion-multi-file":
		how = howMultiFile
	case "criteria-missing":
		how = howCriteria
	case "covered-ambiguous":
		how = howCovered
	}
	if !s.say(ctx, "comment-issue", s.d.Issue, "**Spec check:** "+slug+": "+why+"\n\n"+how+
		" PM: post the whole spec again as a new `**PM spec:**` comment with this fixed, then advance the label again.") {
		s.warn("comment-failed", "issue="+issue)
	}
	return nil
}

// unpark takes a spec park's label off an issue whose spec proved usable.
func (c *call) unpark(ctx context.Context, issue int, doc specDoc) {
	if contains(doc.labels, LabelUnusable) && !c.vcs(ctx, "label-issue", num(issue), "--remove", LabelUnusable).ok() {
		c.warn("label-failed")
	}
}

// recordSection counts a threat or designer run that left the latest spec
// without its section, keyed by that spec, so it is the only one on it.
func (s *closing) recordSection(ctx context.Context) {
	if s.doc == nil {
		return
	}
	head := threatHead
	if s.d.Role == "designer" {
		head = designHead
	}
	if head.MatchString(s.doc.latest) {
		return
	}
	r := s.vcs(ctx, "record-attempt", num(s.d.Issue), s.d.Role, "--idempotency-key", s.doc.key())
	if r.ok() {
		return
	}
	s.blockLabels(ctx, s.d.Issue, 0)
	s.refusedRound(ctx, s.d.Issue, 0, r.msg)
	s.halted = true
}

// announce moves the card, relays the summary and writes the events, in the
// order the logs are read in.
func (s *closing) announce(ctx context.Context, reasons []string) {
	d := &s.d
	column, text, event := outcome(d)
	var decided *Decision
	if event == "blocked" {
		decided = s.decide() // kept before the label that parks the issue
	}
	if d.Verdict == "BLOCKED" || decided != nil {
		// A kept decision is lifted only by a removed blocked label, so every
		// parked decision carries one, a validator hold included.
		s.blockLabels(ctx, d.Issue, d.PR)
	}
	ref := "#" + num(d.Issue)
	if column != "" {
		if _, err := s.moveBoard(ctx, d.Issue, column); err != nil {
			s.note("board", errorText(err))
			s.warn("board-failed", "issue="+num(d.Issue))
		}
	}
	s.notify(ctx, Notice{Name: d.Role, Ref: ref, Body: d.Summary, Issue: d.Issue})
	if len(reasons) > 0 {
		why := strings.Join(reasons, "; ")
		if text != "" {
			why = text + "; " + why
		}
		text = why
	}
	if decided != nil {
		text = strings.TrimSpace(text + "; " + decided.Fields())
		s.showDecision(ctx, decided)
	}
	model := d.Model
	if model != "" && !modelArg.MatchString(model) {
		s.warn("model-invalid", "issue="+num(d.Issue))
		model = ""
	}
	s.event(ctx, Event{
		Name: d.Role, Role: d.Role, Issue: d.Issue, PR: d.PR, SHA: d.SHA, Verdict: d.Verdict,
		Summary: d.Summary, Model: model, Tokens: d.Tokens, ToolUses: d.ToolUses, DurationS: d.DurationS,
		CIPending: d.CIPending, DocsSkip: d.DocsSkip,
	})
	s.spend(ctx, d.Issue, d.PR)
	if event != "" {
		s.notify(ctx, Notice{Name: event, Ref: ref, Text: text, Issue: d.Issue})
		s.event(ctx, Event{Name: event, Role: "orchestrator", Issue: d.Issue, PR: d.PR, Summary: []byte(text)})
	}
}

// outcome is the card's column, the lifecycle notice and its event.
func outcome(d *Done) (column, text, event string) {
	pr := "PR #" + num(d.PR)
	switch {
	case d.Verdict == "BLOCKED":
		return "Blocked", d.Role + " blocked", "blocked"
	case d.Role == "validator" && d.Verdict == "CONFIRMED":
		return "In progress", "", ""
	case d.Role == "validator":
		return "Blocked", "Validator: " + d.Verdict, "blocked"
	case d.Role == "developer":
		return "In review", pr + " opened", "pr-opened"
	case d.Role == "qa" && d.Verdict == "FAIL" && d.CIPending:
		return "", "", ""
	case d.Role == "qa" && (d.Verdict == "FAIL" || d.Verdict == "RESTAMP_FAIL"):
		return "Blocked", "QA failed in " + pr, "blocked"
	case d.Role == "reviewer" && failing(d.Verdict):
		return "Blocked", "reviewer: changes required", "blocked"
	case (d.Role == "security" || d.Role == "adversarial") && failing(d.Verdict):
		return "Blocked", d.Role + ": findings in " + pr, "blocked"
	}
	return "", "", ""
}

// spend is the spend block: one line, then the comment of a pull request.
func (c *call) spend(ctx context.Context, issue, pr int) {
	line, err := c.k.env.Spend(ctx, issue, pr, false)
	if err != nil {
		c.note("spend", errorText(err))
	}
	if line = strings.TrimRight(line, "\n"); line != "" {
		c.emit("spend", line)
	}
	if pr == 0 || c.k.cfg("comments.enabled") != "true" || c.k.cfg("spend.comment") == "false" {
		return
	}
	body, err := c.k.env.Spend(ctx, issue, pr, true)
	if err != nil {
		c.note("spend", errorText(err))
	}
	if body = strings.TrimRight(body, "\n"); body == "" {
		return
	}
	// 2 is a provider without the verb. 1 is said once and never tried again.
	r := c.send(ctx, true, []byte(body), "upsert-pr-comment", num(pr), "--marker", "spend", "--body-file", "-")
	if c.note("spend", r.msg); r.code == 1 {
		c.warn("spend-upsert-failed", "issue="+num(issue))
	}
}

// follow is the `next=` answer before the stamps have their say.
func (s *closing) follow() string {
	d := &s.d
	next := "continue"
	if s.halted {
		next = "stop"
	}
	if !failing(d.Verdict) {
		return next
	}
	switch d.Role {
	case "validator", "developer":
		next = "stop"
	case "reviewer", "security", "adversarial":
		// A draft review batch is one fix round for every finding.
		if d.Draft || s.k.cfgIs("roles.fix_on_first_findings", "true") {
			next = "batch"
		} else {
			next = "fix-round stage=" + d.Role
		}
	case "docs":
		// The label is gone: the next pass runs the full docs stage.
	default:
		next = "fix-round stage=" + d.Role
	}
	if d.Verdict == "BLOCKED" {
		next = "stop"
	}
	if d.CIPending {
		next = "ci-pending"
	}
	return next
}

// stamps moves the spec stamp of the pull request. stopped is true when one
// that decides the routing could not be moved.
func (s *closing) stamps(ctx context.Context) (stopped bool, err error) {
	d := &s.d
	failed := func() { s.warn("spec-stamp-failed", "issue="+num(d.Issue), "pr="+num(d.PR)) }
	switch {
	case d.Role == "developer" && d.Verdict == "PR_OPENED" && d.Fix != nil:
		ok, err := s.completeFix(ctx, d.Issue, d.PR, *d.Fix)
		if err != nil {
			return false, err
		}
		if !ok {
			failed()
			return true, nil
		}
	case d.Role == "developer" && d.Verdict == "PR_OPENED" && !d.FixRound:
		if _, ok := s.stamp(ctx, stampAsk{issue: d.Issue, pr: d.PR, first: true, record: d.StampRecord}); !ok {
			failed()
		}
	case d.Role == "qa" && d.Verdict == "PASS":
		if !s.restamp(ctx, d.Issue, d.PR) {
			failed()
			return true, nil
		}
	}
	return false, nil
}

// ── the spec stamp ──────────────────────────────────────────────────────────

// stampAsk says which spec a pull request is stamped with.
type stampAsk struct {
	issue int
	pr    int

	// first marks the stamp of a pull request that was just opened; record is
	// what its developer's prompt was built from, when the driver kept one.
	first  bool
	record *string

	// doc and key pin the document; design are its provenance lines. head is
	// set for a correction: the stamp then starts a new approval generation.
	doc    *specDoc
	key    string
	design string
	head   string
}

// stamp writes the one spec comment of the pull request. It returns the text,
// and false when the spec, its key or the write failed.
func (c *call) stamp(ctx context.Context, a stampAsk) (string, bool) {
	var fields [3]string
	doc, design := a.doc, a.design
	owner := c.k.designOwner()
	parked := false
	switch {
	case a.first && a.record != nil && owner:
		// The driver's pull request: what its prompt was built from, never what
		// is approved now.
		rec, ok := readStampRecord(*a.record, a.issue)
		if !ok {
			return "", false
		}
		fields, design, parked = rec.fields, rec.design, rec.parked
	case a.first && owner, c.k.designPM() && a.head == "":
		read, ok := c.stampedDesign(ctx, a.issue, nil, &design)
		if !ok {
			return "", false
		}
		doc = read
	case c.k.designPM():
		if _, ok := c.stampedDesign(ctx, a.issue, doc, &design); !ok {
			return "", false
		}
	case doc == nil:
		r := c.vcs(ctx, "view-issue", num(a.issue), "--spec")
		d, ok := decodeSpec(r.out)
		if !r.ok() || !ok {
			return "", false
		}
		doc = &d
	}
	if fields[0] == "" {
		if doc == nil {
			return "", false
		}
		fields = c.stampFields(ctx, *doc)
	}
	if !specKeyRe.MatchString(fields[0]) || a.key != "" && a.key != fields[0] {
		return "", false
	}
	body := "**Built from the current spec of issue #" + num(a.issue) + ".** If the spec changes, Talos updates this PR to match.\n\nspec: key=" + fields[0]
	if markersRe.MatchString(fields[1]) {
		body += "\nspec: markers=" + fields[1] + "\nspec: tests=" + fields[2]
	}
	if design = strings.TrimRight(design, "\n"); design != "" {
		body += "\n\n" + design
	}
	rows, ok := c.generation(ctx, a.issue, a.pr, fields[0], a.head)
	if !ok {
		return "", false
	}
	if len(rows) > 0 {
		body += "\n" + strings.Join(rows, "\n")
	}
	body += "\n"
	if doc != nil {
		c.unpark(ctx, a.issue, *doc)
	} else if parked {
		c.unpark(ctx, a.issue, specDoc{labels: []string{LabelUnusable}})
	}
	return body, c.send(ctx, false, []byte(body), "upsert-pr-comment", num(a.pr), "--marker", "spec", "--body-file", "-").ok()
}

func (c *call) stampedDesign(ctx context.Context, issue int, doc *specDoc, lines *string) (*specDoc, bool) {
	if c.k.env.Design.Stamp == nil {
		return nil, false
	}
	var given []byte
	if doc != nil {
		given = []byte(doc.raw)
	}
	text, read, err := c.k.env.Design.Stamp(ctx, issue, given)
	if err != nil {
		c.note("design", errorText(err))
		return nil, false
	}
	*lines = text
	if doc != nil {
		return doc, true
	}
	d, ok := decodeSpec(string(read))
	if !ok {
		return nil, false
	}
	return &d, true
}

// stampFields are a document's key, its key without kind markers and its (test)
// ids. The last two are best effort: without them every change of the spec is
// one to build.
func (c *call) stampFields(ctx context.Context, d specDoc) [3]string {
	markers, tests := c.specMarkers(ctx, d.text())
	return [3]string{d.key(), markers, strings.Join(tests, ",")}
}

func (c *call) specMarkers(ctx context.Context, text string) (string, []string) {
	words := specWords(text)
	rows, err := c.k.env.MarkerRows(ctx, words)
	if err != nil {
		c.note("marker-rows", errorText(err))
		return "", nil
	}
	return markersKey(words, rows)
}

type stampRecord struct {
	fields [3]string
	design string
	parked bool
}

// readStampRecord reads the driver's record; anything but a whole one of this
// issue is none.
func readStampRecord(text string, issue int) (stampRecord, bool) {
	var rec stampRecord
	text = strings.TrimSuffix(text, "\n")
	head, rest, ok := strings.Cut(text, "\n")
	if !ok || head != "talos-stamp issue="+num(issue)+" parked=0" && head != "talos-stamp issue="+num(issue)+" parked=1" {
		return rec, false
	}
	rest, ok = strings.CutSuffix(rest, "\ntalos-stamp-end")
	if !ok {
		return rec, false
	}
	stamp, design, _ := strings.Cut(rest, "\n")
	if stamp == "" {
		return rec, false
	}
	for i, f := range strings.Fields(stamp) {
		if i < 3 {
			rec.fields[i] = f
		}
	}
	rec.design, rec.parked = design, strings.HasSuffix(head, "=1")
	return rec, true
}

// specState is how a pull request's spec stamp compares with the latest spec:
// none, same, keep (kind markers alone differ), changed or unread.
type specState struct {
	state string

	// qa says that a trusted QA approval is on the pull request.
	qa bool

	doc    *specDoc
	key    string
	stamp  string
	design string
}

var (
	stampKey     = regexp.MustCompile(`^spec: key=(spec-[0-9a-f]{16})$`)
	stampMarkers = regexp.MustCompile(`^spec: markers=(specm-[0-9a-f]{16})$`)
	stampTests   = regexp.MustCompile(`^spec: tests=([A-Za-z0-9,]*)$`)
	qaApproval   = regexp.MustCompile(`^<!--\s*talos:approval\s+sha=\S+?\s+role=qa\s*-->$`)
)

// SpecStamp is the trusted part of the PR thread used to select work. An
// empty key means there is no stamp. An unreadable thread is not an empty key.
type SpecStamp struct {
	Key, Markers, Tests string
	QA                  bool
	design              string
}

// ReadSpecStamp applies the same author and approval-generation checks as done
// without constructing a run or allowing the reader to write anything.
func ReadSpecStamp(ctx context.Context, client Client, lookup Lookup, thread []byte) (SpecStamp, bool) {
	c := call{k: &Keeper{client: client, lookup: lookup}}
	return c.specStamp(ctx, string(thread), 0)
}

// HasPostedSpec distinguishes a PM checklist refusal from an unmapped issue
// body. Only the provider's vetted spec projection supplies candidate comments.
func HasPostedSpec(document []byte) bool {
	d, ok := decodeSpec(string(document))
	return ok && d.posted() != ""
}

func (c *call) specStamp(ctx context.Context, thread string, designIssue int) (SpecStamp, bool) {
	if !strings.Contains(thread, markerSpec) {
		return SpecStamp{}, true
	}
	list, ok := decodeComments(thread)
	if !ok {
		return SpecStamp{}, false
	}
	t := c.routed(ctx)
	if t.on && !t.me && (!t.refused || len(t.logins) == 0) {
		// Nobody can tell the run's own stamp from a stranger's: fail closed.
		for _, m := range list {
			if !m.text || t.allows(m) {
				continue
			}
			if last := lastLine(m.body); last == markerSpec || qaApproval.MatchString(last) {
				return SpecStamp{}, false
			}
		}
	}
	g, err := readGate(list, t, c.k.cfg("comments.header"))
	if err != nil {
		return SpecStamp{}, false
	}
	var stamp SpecStamp
	var found []string
	for i, m := range list {
		if !m.text || !t.allows(m) {
			continue
		}
		rows := bodyLines(m.body)
		last := strip(rows[len(rows)-1])
		if last == markerSpec {
			found = rows
		} else if qaApproval.MatchString(last) && g.allows(i, "qa") {
			stamp.QA = true
		}
	}
	keys := matches(stampKey, found)
	if len(keys) != 1 {
		return SpecStamp{}, true
	}
	stamp.Key = keys[0]
	if m := matches(stampMarkers, found); len(m) == 1 {
		stamp.Markers = m[0]
	}
	if m := matches(stampTests, found); len(m) == 1 {
		stamp.Tests = m[0]
	}
	if designIssue > 0 && t.on {
		stamp.design = stampedLines(found, designIssue)
	}
	return stamp, true
}

// readSpecState reads both. withDesign also reads the provenance lines of a
// trusted stamp.
func (c *call) readSpecState(ctx context.Context, issue, pr int, withDesign bool) (specState, error) {
	s := specState{state: "unread"}
	r, err := c.limited(c.send(ctx, true, nil, "read-comments", num(pr)))
	if err != nil || !r.ok() {
		return s, err
	}
	designIssue := 0
	if withDesign {
		designIssue = issue
	}
	stamp, ok := c.specStamp(ctx, r.out, designIssue)
	if !ok {
		return s, nil
	}
	if stamp.Key == "" {
		s.state = "none"
		return s, nil
	}
	s.stamp, s.qa, s.design = stamp.Key, stamp.QA, stamp.design
	spec, err := c.ask(ctx, "view-issue", num(issue), "--spec")
	if err != nil {
		return s, err
	}
	doc, ok := decodeSpec(spec.out)
	if !spec.ok() || !ok {
		return s, nil
	}
	s.doc, s.key = &doc, doc.key()
	switch {
	case s.stamp == s.key:
		s.state = "same"
	case stamp.Markers != "" && c.onlyMarkers(ctx, doc, stamp.Markers, stamp.Tests):
		s.state = "keep"
	default:
		s.state = "changed"
	}
	return s, nil
}

func matches(re *regexp.Regexp, rows []string) []string {
	var out []string
	for _, row := range rows {
		if m := re.FindStringSubmatch(strip(row)); m != nil {
			out = append(out, m[1])
		}
	}
	return out
}

// onlyMarkers says that a spec differs from the stamped one in its kind markers
// alone, with no criterion newly (test).
func (c *call) onlyMarkers(ctx context.Context, doc specDoc, markers, tests string) bool {
	now, ids := c.specMarkers(ctx, doc.text())
	if now == "" || now != markers {
		return false
	}
	stamped := strings.Split(tests, ",")
	for _, id := range ids {
		if !contains(stamped, id) {
			return false
		}
	}
	return true
}

// stampedLines are the provenance block of a stamp: its header and the files
// right under it.
func stampedLines(rows []string, issue int) string {
	ref := `(?:#` + num(issue) + `|\[#` + num(issue) + `\]\(https?://[^\s<>()]+\))`
	head := regexp.MustCompile("^Owner-approved design(?: v[1-9][0-9]{0,8})? `[0-9a-f]{12}` on " + ref +
		`\. Compare the proposal and QA evidence on #` + num(issue) + `\.$`)
	at := -1
	for i, row := range rows {
		if head.MatchString(row) {
			if at >= 0 {
				return ""
			}
			at = i
		}
	}
	if at < 0 {
		return ""
	}
	out := []string{rows[at]}
	for _, row := range rows[at+1:] {
		m := designFile.FindStringSubmatch(row)
		if m == nil || !strings.Contains(m[2], m[1]) {
			break
		}
		out = append(out, row)
	}
	return strings.Join(out, "\n")
}

var designFile = regexp.MustCompile(`^- \[([a-f0-9]{64}-[A-Za-z0-9_.-]+)\]\((https?://[^\s<>()]+)\)$`)

// stateFile is a file beside the lease ledger, one a pull request.
func (k *Keeper) stateFile(name string, pr int) (string, bool) {
	if k.env.StateDir == "" {
		return "", false
	}
	return filepath.Join(k.env.StateDir, name+"."+num(pr)), true
}

// restamp settles a marker-only change of the spec that QA was asked about and
// passed. A spec that changed since is never stamped over.
func (c *call) restamp(ctx context.Context, issue, pr int) bool {
	path, ok := c.k.stateFile("talos-spec-qa", pr)
	if !ok {
		return true
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return true
	}
	_ = os.Remove(path)
	asked := firstOf(string(raw))
	s, err := c.readSpecState(ctx, issue, pr, true)
	if err != nil {
		return false
	}
	switch s.state {
	case "keep":
		if s.key == asked {
			_, ok := c.stamp(ctx, stampAsk{issue: issue, pr: pr, doc: s.doc, key: asked, design: s.design})
			return ok
		}
	case "unread":
		c.warn("spec-stamp-unread", "issue="+num(issue), "pr="+num(pr))
	}
	return true
}

// completeFix commits exactly the spec a correction was dispatched with, then
// drops the approvals that do not survive it.
func (c *call) completeFix(ctx context.Context, issue, pr int, f SpecFix) (bool, error) {
	doc, ok := decodeSpec(string(f.Document))
	if !ok {
		return false, nil
	}
	if r := c.vcs(ctx, "pr-head", num(pr)); !r.ok() || r.out == "" || r.out != f.Head {
		return false, nil
	}
	body, ok := c.stamp(ctx, stampAsk{issue: issue, pr: pr, doc: &doc, key: f.Key, head: f.Head})
	if !ok {
		return false, nil
	}
	// The upsert edits this account's stamp, not necessarily the newest trusted
	// one: go on only when readers see the new generation.
	r := c.quiet(ctx, "read-comments", num(pr))
	list, ok := decodeComments(r.out)
	if !r.ok() || !ok {
		return false, nil
	}
	g, err := readGate(list, c.routed(ctx), c.k.cfg("comments.header"))
	if err != nil || g.epoch == "" || !strings.Contains(body, "\nspec: generation="+g.epoch+"\n") {
		return false, nil
	}
	args := []string{num(pr), "--remove", approvalLabel("qa")}
	for _, role := range reviewRoles {
		if !strings.Contains(body, "\nspec: retained="+role+":") {
			args = append(args, "--remove", approvalLabel(role))
		}
	}
	if !c.vcs(ctx, "label-pr", args...).ok() {
		return false, stop("label-failed")
	}
	return true, nil
}

// ── the approval generation ─────────────────────────────────────────────────

var (
	generationRow = regexp.MustCompile(`^spec: generation=([a-f0-9]{32})$`)
	retainedRow   = regexp.MustCompile(`^spec: retained=(reviewer|security|adversarial):([a-f0-9]{64})$`)
	qaFailMark    = regexp.MustCompile(`^<!-- talos:qa-verdict sha=[a-f0-9]{40} digest=[a-f0-9]{64} -->$`)
	qaVerdictMark = regexp.MustCompile(`^<!-- talos:(?:qa-verdict sha=[a-f0-9]{40}(?: digest=[a-f0-9]{64})?|approval sha=[a-f0-9]+ (role=qa)) -->$`)
	approvalMark  = regexp.MustCompile(`^<!-- talos:approval sha=[0-9a-f]+ role=([a-z]+) -->$`)
	anyApproval   = regexp.MustCompile(`^<!--\s*talos:approval\s+sha=\S+\s+role=([a-z]+)\s*-->$`)
)

// gate knows which approvals of a thread count for the newest spec. The newest
// trusted stamp is the single commit point, not the order of the comments.
type gate struct {
	list   []comment
	trust  trust
	header string

	epoch    string
	retained map[string]string
	latest   map[string]int

	qaKinds map[string]bool
	qaRun   map[int]bool
}

func readGate(list []comment, t trust, header string) (*gate, error) {
	g := &gate{
		list: list, trust: t, header: header, retained: map[string]string{},
		latest: map[string]int{}, qaKinds: map[string]bool{}, qaRun: map[int]bool{},
	}
	for i := len(list) - 1; i >= 0; i-- {
		m := list[i]
		if !strings.Contains(m.body, markerSpec) || !t.allows(m) {
			continue
		}
		rows := bodyLines(m.body)
		if strip(rows[len(rows)-1]) != markerSpec {
			continue
		}
		for _, row := range rows {
			if strings.HasPrefix(row, "spec: generation=") {
				found := generationRow.FindStringSubmatch(row)
				if found == nil || g.epoch != "" {
					return nil, errors.New("invalid spec generation")
				}
				g.epoch = found[1]
			} else if found := retainedRow.FindStringSubmatch(row); found != nil {
				g.retained[found[1]] = found[2]
			}
		}
		break
	}
	if g.epoch != "" {
		g.index()
	} else {
		g.indexQA()
	}
	return g, nil
}

// indexQA: with no generation, thread order decides between QA's verdicts.
func (g *gate) indexQA() {
	kind := ""
	for i, m := range g.list {
		if !strings.Contains(m.body, "<!-- talos:") || !g.trust.allows(m) {
			continue
		}
		found := qaVerdictMark.FindStringSubmatch(lastLine(m.body))
		if found == nil {
			continue
		}
		now := "fail"
		if found[1] != "" {
			now = "pass"
		}
		if kind != now {
			kind = now
			g.qaRun = map[int]bool{}
		}
		g.qaKinds[kind] = true
		g.qaRun[i] = true
	}
}

func (g *gate) index() {
	for i, m := range g.list {
		if !g.trust.allows(m) {
			continue
		}
		rows := bodyLines(m.body)
		last := strip(rows[len(rows)-1])
		role := ""
		if found := approvalMark.FindStringSubmatch(last); found != nil {
			role = found[1]
			if keep, ok := g.retained[role]; ok && keep == fingerprint(m, rows) {
				g.latest[role] = i
				continue
			}
		} else if strings.HasPrefix(last, "<!-- talos:qa-verdict ") {
			role = "qa"
		} else if strings.HasPrefix(last, "<!-- talos:reviewed ") {
			delete(g.latest, findingRole(m.body, g.header))
			continue
		} else if strings.HasPrefix(last, "<!-- talos:rereview ") {
			for _, role := range checklist.RereviewRoles {
				if checklist.Voids(last, role) {
					delete(g.latest, role)
				}
			}
			continue
		} else {
			continue
		}
		if g.judged(rows) {
			g.latest[role] = i
		}
	}
}

// judged says that the comment names this generation, right above its marker.
func (g *gate) judged(rows []string) bool {
	line := "spec: judged=" + g.epoch
	n := len(rows)
	if n >= 2 && rows[n-2] == line {
		return true
	}
	return n >= 3 && rows[n-3] == line && rows[n-2] == "" && qaFailMark.MatchString(strip(rows[n-1]))
}

func fingerprint(m comment, rows []string) string {
	return sum([]byte(m.login + "\x00" + strings.Join(rows, "\n")))
}

// findingRole is the role in a stage comment's header, empty for none.
func findingRole(body, header string) string {
	if header == "" {
		header = "**Agent:** {role} (talos)"
	}
	pre, post, ok := strings.Cut(header, "{role}")
	if !ok {
		return ""
	}
	re := regexp.MustCompile(`^` + regexp.QuoteMeta(strip(pre)) + `\s*([a-z]+)\s*` + regexp.QuoteMeta(strip(post)) + `(?: — re-stamp)?$`)
	if m := re.FindStringSubmatch(strip(firstOf(lstrip(body)))); m != nil {
		return m[1]
	}
	return ""
}

// allows says that the approval at index i counts for role.
func (g *gate) allows(i int, role string) bool {
	if role == "docs" {
		return true
	}
	if g.epoch != "" {
		at, ok := g.latest[role]
		return ok && at == i
	}
	if role != "qa" || g.qaRun[i] {
		return true
	}
	other := "fail"
	if strings.HasPrefix(lastLine(g.list[i].body), "<!-- talos:qa-verdict ") {
		other = "pass"
	}
	return !g.qaKinds[other]
}

// rotate starts a new generation. A prior review survives it by exact receipt:
// the newest judgment of its role, an approval at this head, bound to the same
// policy key, with its coverage line and no finding.
func (g *gate) rotate(head string, keys map[string]string) error {
	retained := map[string]string{}
	for _, role := range reviewRoles {
		key := keys[role]
		if !g.trust.on || !digest64.MatchString(key) {
			continue
		}
		for i := len(g.list) - 1; i >= 0; i-- {
			m := g.list[i]
			if !g.trust.allows(m) {
				continue
			}
			rows := bodyLines(m.body)
			last := strip(rows[len(rows)-1])
			if strings.HasPrefix(last, "<!-- talos:reviewed ") && findingRole(m.body, g.header) == role {
				break // an older approval cannot overrule a later finding
			}
			if checklist.Voids(last, role) {
				break // nor a re-review the PR's body asked for (#1714)
			}
			found := anyApproval.FindStringSubmatch(last)
			if found == nil || found[1] != role {
				continue
			}
			body := strings.Join(rows, "\n")
			var policy []string
			for _, row := range rows {
				if strings.HasPrefix(row, "Policy ") {
					policy = append(policy, row)
				}
			}
			if last == "<!-- talos:approval sha="+head+" role="+role+" -->" && g.allows(i, role) &&
				len(policy) == 1 && policy[0] == "Policy "+key && coverage(body, head) &&
				!strings.Contains(body, "[Important]") {
				retained[role] = fingerprint(m, rows)
			}
			break
		}
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return err
	}
	g.retained, g.epoch = retained, hex.EncodeToString(raw[:])
	return nil
}

func (g *gate) rows() []string {
	if g.epoch == "" {
		return nil
	}
	out := []string{"spec: generation=" + g.epoch}
	for _, role := range reviewRoles {
		if digest, ok := g.retained[role]; ok {
			out = append(out, "spec: retained="+role+":"+digest)
		}
	}
	return out
}

// generation is what the stamp says of the approvals: nothing before the first
// correction, the earlier generation for a kind-only re-stamp, and a new one
// for a correction (head set), in the same write as the new spec.
func (c *call) generation(ctx context.Context, issue, pr int, key, head string) ([]string, bool) {
	r := c.vcs(ctx, "read-comments", num(pr))
	if !r.ok() {
		return nil, false
	}
	if head == "" && !strings.Contains(r.out, "spec: generation=") {
		return nil, true
	}
	list, ok := decodeComments(r.out)
	if !ok {
		return nil, false
	}
	t := c.routed(ctx)
	if t.on && !t.me && (!t.refused || len(t.logins) == 0) {
		return nil, false
	}
	g, err := readGate(list, t, c.k.cfg("comments.header"))
	if err != nil {
		return nil, false
	}
	if head != "" {
		keys := map[string]string{}
		base := c.k.baseBranch(ctx)
		for _, role := range reviewRoles {
			if c.k.env.ReviewKey == nil || !strings.Contains(r.out, "role="+role+" ") || !strings.Contains(r.out, "Policy ") {
				continue
			}
			if v, err := c.k.env.ReviewKey(ctx, role, pr, issue, base, key); err == nil {
				keys[role] = v
			}
		}
		if g.rotate(head, keys) != nil {
			return nil, false
		}
	}
	return g.rows(), true
}

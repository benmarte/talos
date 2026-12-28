package criteria

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// The verbs that read a diff or the checkout, the test budget gate, and the
// command-line shape of every verb.

// ── The checkout's files ─────────────────────────────────────────────────────

// tree yields the tracked files of the checkout whose names keep accepts. An
// unreadable one, or one that is no regular file, is left out.
func (j *job) tree(keep func(string) bool) iter.Seq[TreeFile] {
	return func(yield func(TreeFile) bool) {
		for _, p := range nulList(j.git("ls-files", "-z")) {
			if keep != nil && !keep(p) || !j.isFile(p) {
				continue
			}
			data, err := os.ReadFile(filepath.Join(j.top, p))
			if err != nil {
				continue
			}
			if !yield(TreeFile{Path: p, Data: data}) {
				return
			}
		}
	}
}

// Audit reads the checkout's own test suite for bloat. Read-only.
func (e *Engine) Audit(ctx context.Context) (Audit, error) {
	j := &job{Engine: e, ctx: ctx, verb: "test-audit"}
	j.top = j.dir()
	if j.top = j.gitText("rev-parse", "--show-toplevel"); j.top == "" {
		return Audit{}, errors.New("test-audit: not a git repository")
	}
	a := AuditTree(j.tree(nil))
	return a, ctx.Err()
}

// Guards lists the checkout's repo-wide guard tests: the tests a run scoped to
// the touched package would miss. None found is an empty list.
func (e *Engine) Guards(ctx context.Context) []string {
	j := &job{Engine: e, ctx: ctx, verb: "guards"}
	j.top = j.dir()
	return GuardTests(j.tree(IsGuardName))
}

// VerifyRefusal is why the verify command refuses a call, "" when it may run.
// The qa role may not run the bare verify: list, the full suite, unless the call
// opts in with --all; --all takes no command. A refusal is exit 2.
func VerifyRefusal(role string, all, hasCommand bool) string {
	switch {
	case all && hasCommand:
		return "pipeline-verify: --all runs the verify: list and takes no -- <cmd>"
	case role == "qa" && !all && !hasCommand:
		return "pipeline-verify: the qa stage needs a command: pipeline-verify.sh ... -- bash tests/run-tests.sh --changed origin/<base> --strict (--all runs the full verify: list)"
	}
	return ""
}

// ── test-footprint, test-budget ──────────────────────────────────────────────

// TestFootprint counts the PR diff's tests, read through the provider.
func (e *Engine) TestFootprint(ctx context.Context, pr string) (Footprint, error) {
	diff, err := e.do(ctx, "diff-pr", pr)
	if err != nil {
		return Footprint{}, fmt.Errorf("pipeline-criteria: test-footprint: diff unreadable for PR #%s: %w", pr, err)
	}
	return ParseFootprint(diff), nil
}

// BudgetResult is test-budget's answer.
type BudgetResult struct {
	Transcript
	Over []string // the `over ...` lines
}

func (e *Engine) budgetRules() (BudgetRules, error) {
	rules := BudgetRules{
		MaxRatio:     e.cfg("tests.budget.max_test_to_prod_ratio"),
		TicketFiles:  e.cfg("tests.budget.forbid_ticket_named_files") == "true",
		TicketFuncs:  e.cfg("tests.budget.forbid_ticket_named_funcs") == "true",
		JourneysOnly: e.cfg("tests.budget.browser_specs_only_for_journeys") == "true",
		Journeys:     e.cfgList("tests.e2e_journeys"),
	}
	if free := e.cfg("tests.budget.free_test_lines"); free != "" {
		n, err := strconv.ParseFloat(free, 64)
		if err != nil {
			return rules, errors.New("tests.budget.free_test_lines is not a number")
		}
		rules.FreeLines = n
	}
	return rules, nil
}

// TestBudget judges a diff against tests.budget: the PR's, or with pr "" the
// current checkout's staged and committed changes since the merge-base. Exit 0
// is within budget, 1 over, 5 an unreadable diff, 7 a rate-limited provider.
func (e *Engine) TestBudget(ctx context.Context, pr string) BudgetResult {
	j := &job{Engine: e, ctx: ctx, verb: "test-budget"}
	j.top = j.dir()
	if top := j.gitText("rev-parse", "--show-toplevel"); top != "" {
		j.top = top
	}
	done := func(code int) BudgetResult { return BudgetResult{Transcript: j.transcript(code)} }
	var diff []byte
	if pr == "" {
		j.setMergeBase("HEAD", "")
		if j.mergeBase == "" {
			j.warn("pipeline-criteria: test-budget: --branch: no merge-base with %s to judge against", j.baseRef)
			return done(5)
		}
		res := j.git("diff", "--cached", "--no-color", "--no-ext-diff", "--no-textconv", j.mergeBase)
		if res.ExitCode != 0 {
			return done(5)
		}
		diff = res.Stdout
	} else {
		if !validNumber(pr) {
			return BudgetResult{Transcript: usageTranscript("test-budget: the PR must be a number or --branch")}
		}
		var err error
		if diff, err = e.do(ctx, "diff-pr", pr, "--git"); err != nil {
			j.warn("pipeline-criteria: test-budget: diff unreadable for PR #%s", pr)
			if exitOf(err) == 7 {
				return done(7)
			}
			return done(5)
		}
	}
	rules, err := e.budgetRules()
	if err != nil {
		j.warn("pipeline-criteria: test-budget: %v", err)
		return done(5)
	}
	over, err := rules.Judge(ParseFootprint(diff), func() ([]string, error) {
		return AuditTree(j.tree(IsTestPath)).Candidates, ctx.Err()
	})
	if err != nil {
		j.warn("pipeline-criteria: test-budget: %v", err)
		return done(5)
	}
	for _, line := range over {
		j.say("%s", line)
	}
	code := ExitOK
	if len(over) > 0 {
		code = ExitFail
	}
	return BudgetResult{Transcript: j.transcript(code), Over: over}
}

// ── The budget gate ──────────────────────────────────────────────────────────

// BudgetOutcome is what the driver does with a PR's test budget.
type BudgetOutcome string

// The answers of BudgetGate.
const (
	BudgetOff         BudgetOutcome = "off"         // no rule is set
	BudgetWithin      BudgetOutcome = "within"      // go on
	BudgetJustified   BudgetOutcome = "justified"   // over, let through by the override
	BudgetFixRound    BudgetOutcome = "fix-round"   // the first time over: one developer round
	BudgetBlock       BudgetOutcome = "test-budget" // over again: block the PR and the issue
	BudgetUnavailable BudgetOutcome = "unavailable" // a read failed: stop, never "within"
)

// BudgetDecision is the gate's answer for one head. The gate only reads: the
// caller posts Comment before the fix round, and blocks or dispatches.
type BudgetDecision struct {
	Outcome BudgetOutcome
	Head    string   // the PR head read before the diff
	Over    []string // the over lines, and why the override did not count
	Reason  string   // BudgetJustified: the trusted reason; BudgetUnavailable: the stop reason
	Comment string   // BudgetFixRound: the PR comment that counts the round
	Summary string   // BudgetFixRound: the developer's prior-stage summary
	// AnyAuthor is true when no trusted author could be told apart, so every
	// comment counted, as marker reads do when no identity is known.
	AnyAuthor bool
}

const budgetMark = "<!-- talos:test-budget -->"

type comment struct {
	author string
	body   string
}

// parseComments reads a read-comments object. A comment with no text body is
// kept with an empty one.
func parseComments(raw []byte) ([]comment, error) {
	v, err := decodeJSON(raw)
	if err != nil {
		return nil, err
	}
	doc, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("not a comments object")
	}
	list, ok := doc["comments"].([]any)
	if !ok && doc["comments"] != nil {
		return nil, errors.New("not a comment list")
	}
	var out []comment
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, errors.New("not a comment")
		}
		author, _ := m["author"].(map[string]any)
		out = append(out, comment{jsonString(author, "login"), jsonString(m, "body")})
	}
	return out, nil
}

// commentLines are a comment's lines without the cloud session's footer.
func commentLines(body string) []string {
	split := func(s string) []string {
		return strings.Split(strings.TrimRightFunc(s, isPySpace), "\n")
	}
	lines := split(strings.ReplaceAll(body, "\r\n", "\n"))
	last := len(lines) - 1
	if last < 1 || pyStrip(lines[last]) != "_Generated by [Claude Code](https://claude.ai/code)_" {
		return lines
	}
	i := last - 1
	for i >= 0 && pyStrip(lines[i]) == "" {
		i--
	}
	if i >= 0 && pyStrip(lines[i]) == "---" {
		return split(strings.Join(lines[:i], "\n"))
	}
	return lines
}

// trust is who may author a counted comment.
type trust struct {
	enforce bool
	logins  map[string]bool
}

func (t trust) allows(author string) bool { return !t.enforce || t.logins[author] }

// trusted resolves the marker-author rule: markers.trusted_authors and the
// authenticated login, unless markers.verify_authors is false. false when an
// identity was refused and no author is configured, as nothing could be counted.
func (e *Engine) trusted(ctx context.Context) (trust, bool) {
	t := trust{logins: map[string]bool{}}
	if e.cfg("markers.verify_authors") == "false" {
		return t, true
	}
	for _, login := range e.cfgList("markers.trusted_authors") {
		t.logins[login] = true
	}
	out, err := e.do(ctx, "current-user")
	status := exitOf(err)
	if status == 0 && strings.TrimSpace(string(out)) == "" {
		status = 1 // no login resolved no identity
	}
	switch status {
	case 0:
		for _, login := range textLines(string(out)) {
			if login != "" {
				t.logins[login] = true
			}
		}
	case 1:
	default:
		t.enforce = true
	}
	if len(t.logins) > 0 {
		t.enforce = true
	}
	return t, !t.enforce || len(t.logins) > 0
}

// labels are the label names of a view-pr or view-issue object.
func labels(raw []byte) map[string]bool {
	out := map[string]bool{}
	v, err := decodeJSON(raw)
	if err != nil {
		return out
	}
	doc, _ := v.(map[string]any)
	list, _ := doc["labels"].([]any)
	for _, item := range list {
		name, isText := item.(string)
		if m, ok := item.(map[string]any); ok {
			name, isText = m["name"].(string)
		}
		if isText && !strings.Contains(name, "\n") {
			out[name] = true
		}
	}
	return out
}

var justifiedRe = regexp.MustCompile(`^tests-justified:[` + spaceClass + `]*([^` + spaceClass + `].*?)[` + spaceClass + `]*$`)

// justification is the owner's reason to let an over-budget PR through: the
// override label on the PR or the issue, and a trusted author's
// `tests-justified: <reason>` line on either. note says what is missing when only
// the label is there.
func (e *Engine) justification(ctx context.Context, pr, issue string) (reason, note string, t trust, ok bool) {
	label := e.cfg("tests.budget.override_label")
	if label == "" {
		return "", "", t, true
	}
	set := false
	for _, read := range [][2]string{{"view-pr", pr}, {"view-issue", issue}} {
		if out, err := e.do(ctx, read[0], read[1]); err == nil && labels(out)[label] {
			set = true
		}
	}
	if !set {
		return "", "", t, true
	}
	if t, ok = e.trusted(ctx); !ok {
		return "", "", t, false
	}
	onIssue := []string{issue}
	if p := e.cfg("vcs.provider"); p == "gitlab" || p == "azure" {
		onIssue = append(onIssue, "--work-item") // a bare id there names the MR or PR
	}
	for _, args := range [][]string{{pr}, onIssue} {
		out, err := e.do(ctx, "read-comments", args...)
		if err != nil {
			continue
		}
		comments, err := parseComments(out)
		if err != nil {
			continue
		}
		for _, c := range comments {
			if !t.allows(c.author) {
				continue
			}
			for _, line := range commentLines(c.body) {
				if m := justifiedRe.FindStringSubmatch(line); m != nil {
					if r := []rune(m[1]); len(r) > 300 {
						return string(r[:300]), "", t, true
					}
					return m[1], "", t, true
				}
			}
		}
	}
	return "", "the label " + label + " is set but the reason is missing: no trusted comment has a 'tests-justified: <reason>' line", t, true
}

// BudgetGate judges the PR's test budget as the driver does before review.
func (e *Engine) BudgetGate(ctx context.Context, pr, issue string) BudgetDecision {
	stop := func(reason string) BudgetDecision {
		return BudgetDecision{Outcome: BudgetUnavailable, Reason: reason}
	}
	if !validNumber(pr) || !validNumber(issue) {
		return stop("state-unavailable")
	}
	rules, err := e.budgetRules()
	if err != nil {
		return stop("state-unavailable")
	}
	ratio, err := strconv.ParseFloat(rules.MaxRatio, 64)
	if rules.MaxRatio != "" && err != nil {
		return stop("state-unavailable")
	}
	if !(ratio > 0) && !rules.TicketFiles && !rules.TicketFuncs && !rules.JourneysOnly {
		return BudgetDecision{Outcome: BudgetOff}
	}
	out, err := e.do(ctx, "pr-head", pr)
	d := BudgetDecision{Head: strings.TrimRight(string(out), "\n")}
	if err != nil || !shaRe.MatchString(d.Head) {
		return stop("head-unresolved")
	}
	result := e.TestBudget(ctx, pr)
	switch {
	case result.ExitCode == ExitOK && len(result.Over) == 0:
		d.Outcome = BudgetWithin
		return d
	case result.ExitCode != ExitFail || len(result.Over) == 0:
		return stop("state-unavailable")
	}
	d.Over = result.Over
	reason, note, t, ok := e.justification(ctx, pr, issue)
	if !ok {
		return stop("trust-unverified")
	}
	if reason != "" {
		d.Outcome, d.Reason, d.AnyAuthor = BudgetJustified, reason, !t.enforce
		return d
	}
	if note != "" {
		d.Over = append(d.Over, note)
	}
	if t, ok = e.trusted(ctx); !ok {
		return stop("trust-unverified")
	}
	d.AnyAuthor = !t.enforce
	raw, err := e.do(ctx, "read-comments", pr)
	if err != nil {
		return stop("state-unavailable")
	}
	comments, err := parseComments(raw)
	if err != nil {
		return stop("state-unavailable")
	}
	for _, c := range comments {
		if t.allows(c.author) && strings.Contains(c.body, budgetMark) {
			d.Outcome = BudgetBlock
			return d
		}
	}
	d.Outcome = BudgetFixRound
	lines := strings.Join(d.Over, "\n")
	// A file name is PR text: it must not open a marker of its own.
	d.Comment = "The test budget (tests.budget) sent this PR back to the developer once.\n\n" +
		strings.ReplaceAll(lines, "<!--", "<! --") + "\n\n" + budgetMark
	d.Summary = "PR #" + pr + " is over the test budget (tests.budget). Fix each line below on the PR branch and push; open no new PR. Fold a ticket-named test into the target it names.\n\n" + lines + "\n"
	return d
}

// ── test-audit --file-issues ─────────────────────────────────────────────────

var auditMarkRe = regexp.MustCompile(`(?m)^<!-- talos:test-audit target=(.*?) -->$`)

// openCleanups maps a fold target to the open issue that already asks for it.
func openCleanups(raw []byte) (map[string]string, error) {
	v, err := decodeJSON(raw)
	if err != nil {
		return nil, err
	}
	list, ok := v.([]any)
	if !ok {
		return nil, errors.New("not an issue list")
	}
	out := map[string]string{}
	for _, item := range list {
		m, _ := item.(map[string]any)
		number := jsonNumber(m["number"])
		if number == "" {
			continue
		}
		for _, hit := range auditMarkRe.FindAllStringSubmatch(jsonString(m, "body"), -1) {
			if out[hit[1]] == "" {
				out[hit[1]] = number
			}
		}
	}
	return out, nil
}

// CleanupIssue is the title and body of the issue that asks for one fold. A
// target that says no behaviour names no test path: the owner's developer picks.
func CleanupIssue(g FoldGroup) (title, body string) {
	n, target := len(g.Files), strings.TrimPrefix(g.Target, "new:")
	unnamed := strings.HasPrefix(g.Target, "new:") && strings.HasPrefix(baseName(target), "test-uncategorized")
	title = fmt.Sprintf("test suite cleanup: fold %d ticket-named test files into %s", n, g.Target)
	intro := fmt.Sprintf("found %d ticket-named test file(s) that fold into %s.", n, g.Target)
	lead := "Fold these files into the target, one test per behaviour:"
	tests := "\n**Tests:** " + target + "\n\n"
	if unnamed {
		dir := path.Dir(target)
		title = fmt.Sprintf("test suite cleanup: pick the feature file for each of %d ticket-named test files in %s", n, dir)
		intro = fmt.Sprintf("found %d ticket-named test file(s) in %s whose names say no behaviour: pick the feature file for each listed file.", n, dir)
		lead = "Fold each file into the feature file you pick for it, one test per behaviour:"
		tests = "\n"
	}
	body = "The test-suite audit (`talos.sh test-audit`) " + intro + "\n\n" + lead + "\n" +
		"- " + strings.Join(g.Files, "\n- ") + "\n" + tests +
		"- [ ] AC1 (prose: every folded case still runs, under a behaviour name that carries no ticket number)\n" +
		"- [ ] AC2 (prose: each folded case still fails when its behaviour is broken -- one positive control per case, listed in the PR)\n" +
		"- [ ] AC3 (prose: no assertion is dropped unless the PR names it as an exact duplicate)\n" +
		"\n<!-- talos:test-audit target=" + g.Target + " -->\n"
	return title, body
}

// FileCleanups files one cleanup issue per fold group, at most max of them, and
// skips a target an open issue already asks for. The issues carry no label, so
// filing one starts no run. Unreadable open issues file nothing.
func (e *Engine) FileCleanups(ctx context.Context, max int) Transcript {
	j := &job{Engine: e, ctx: ctx, verb: "test-audit"}
	audit, err := e.Audit(ctx)
	if err != nil {
		j.warn("%v", err)
		return j.transcript(ExitFail)
	}
	raw, err := e.do(ctx, "list-issues")
	if err != nil {
		j.warn("%v", err)
		j.warn("pipeline-criteria: test-audit: open issues unreadable, nothing filed")
		return j.transcript(ExitFail)
	}
	open, err := openCleanups(raw)
	if err != nil {
		j.warn("pipeline-criteria: test-audit: open issues unparsable")
		return j.transcript(ExitFail)
	}
	if !j.makeScratch() {
		return j.transcript(5)
	}
	defer j.dropScratch()
	code := ExitOK
	for i, g := range audit.Groups() {
		if i >= max || ctx.Err() != nil {
			break
		}
		if number := open[g.Target]; number != "" {
			j.say("skip %s open=%s", g.Target, number)
			continue
		}
		title, body := CleanupIssue(g)
		file := filepath.Join(j.scratch, "body."+strconv.Itoa(i+1))
		err := os.WriteFile(file, []byte(body), 0o600)
		var url []byte
		if err == nil {
			url, err = e.do(ctx, "create-issue", title, file)
		}
		if err != nil {
			j.warn("pipeline-criteria: test-audit: create-issue failed for %s", g.Target)
			code = ExitFail
			continue
		}
		j.say("issue %s %s", strings.TrimRight(string(url), "\n"), g.Target)
	}
	if ctx.Err() != nil {
		code = exitCancelled // what was filed stays listed
	}
	return j.transcript(code)
}

// ── revise-spec from the provider ────────────────────────────────────────────

// ReviseIssueSpec is the issue's spec with red-check's findings applied, for the
// driver to post. Exit 1 is a finding that cannot be applied, 5 an unreadable
// spec. It writes nothing.
func (e *Engine) ReviseIssueSpec(ctx context.Context, issue string, findings []KindMismatch) Transcript {
	if !validNumber(issue) {
		return usageTranscript("revise-spec: the issue must be a number")
	}
	text := ""
	document, err := e.do(ctx, "view-issue", issue, "--spec")
	if err == nil {
		text, err = SpecText(document)
	}
	if err != nil || text == "" {
		return Transcript{Stderr: "pipeline-criteria: revise-spec: spec unreadable for issue #" + issue + "\n", ExitCode: 5}
	}
	revised, err := ReviseSpec(text, findings)
	if err != nil {
		return Transcript{Stderr: err.Error() + "\n", ExitCode: ExitFail}
	}
	return Transcript{Stdout: revised}
}

// ── The command line ─────────────────────────────────────────────────────────

const usageText = `Usage:
  ids <spec-file>
  marker-rows <spec-file|->
  map <runner-output-file> [--spec <spec-file>] [--pass-re <ERE>] [--fail-re <ERE>]
  report --spec <spec-file> --red <output> --head <output> --red-sha <sha8> [--frozen <output>] [--rerun <output>] [--ack-changed <reason>]
  qa-run <issue> <pr> [--base <branch>] [--ack-changed <reason>]
      reuses the test outputs of the last complete run of the same head, red
      commit, merge-base, spec, Tests list and commands (kept with a digest in
      the state directory) when they passed, or with --ack-changed when only the
      frozen run failed; otherwise it runs everything and says why
  spec-check <spec-file>|-|--document
  spec-usable [--no-mapping] <issue> [<view-issue-json-file>]
  placement <issue>
  label-check <issue>
  red-check <issue> [<ref>]
  revise-spec <issue>
  test-footprint <pr>
  test-budget <pr>|--branch
  test-audit [--file-issues] [--max N]
Exit codes: 0 ok, 1 a failing report or an unreadable/empty input, 2 usage, 3 no usable runner, 4 an unusable spec, 5 a broken environment, 7 a rate-limited provider (test-budget), 76 no verify slot
`

func (e *Engine) filePath(name string) string {
	if e.Dir == "" || filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(e.Dir, name)
}

// readRegular reads a regular file the caller named.
func (e *Engine) readRegular(name string) ([]byte, bool) {
	name = e.filePath(name)
	info, err := os.Stat(name)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	data, err := os.ReadFile(name)
	return data, err == nil
}

// flags reads `--name value` pairs; false for an unknown name or a missing value.
func flags(args []string, into map[string]*string) bool {
	for len(args) > 0 {
		target := into[args[0]]
		if target == nil || len(args) < 2 {
			return false
		}
		*target = args[1]
		args = args[2:]
	}
	return true
}

func failed(format string, a ...any) Transcript {
	return Transcript{Stderr: "pipeline-criteria: " + fmt.Sprintf(format, a...) + "\n", ExitCode: ExitFail}
}

func printed(text string, code int) Transcript { return Transcript{Stdout: text, ExitCode: code} }

// Verb runs one verb as the command line does: args is the verb and its
// arguments, stdin what the verbs that read it get. Files are read relative to
// Dir. The typed methods return more than the text; see QARun for the results
// the driver classifies.
func (e *Engine) Verb(ctx context.Context, args []string, stdin []byte) Transcript {
	if len(args) == 0 {
		return usageTranscript("no verb")
	}
	verb, rest := args[0], args[1:]
	usage := func() Transcript { return usageTranscript(verb + ": bad arguments") }
	first := ""
	if len(rest) > 0 {
		first = rest[0]
	}
	switch verb {
	case "ids", "marker-rows":
		if first == "" {
			return usage()
		}
		data, ok := stdin, true
		if verb == "ids" || first != "-" {
			data, ok = e.readRegular(first)
		}
		if !ok {
			return failed("%s: no such file: %s", verb, first)
		}
		table := ParseCriteria(data)
		if verb == "marker-rows" {
			return printed(table.MarkerRows(), ExitOK)
		}
		if len(table.Criteria) == 0 {
			return failed("ids: no criteria checklist in %s", first)
		}
		return printed(table.IDs(), ExitOK)
	case "map":
		return e.mapVerb(first, rest, usage)
	case "report":
		return e.reportVerb(rest, usage)
	case "spec-check":
		if len(rest) != 1 || first == "" {
			return usage()
		}
		return e.specCheckVerb(first, stdin, usage)
	case "spec-usable":
		noMapping := first == "--no-mapping"
		if noMapping {
			rest = rest[1:]
		}
		if len(rest) != 1 && len(rest) != 2 || !validNumber(rest[0]) {
			return usage()
		}
		var document []byte
		if len(rest) == 2 && rest[1] != "" {
			data, err := os.ReadFile(e.filePath(rest[1]))
			if err != nil {
				data = nil
			}
			document = append([]byte{}, data...) // never nil: an unreadable file is no spec
		}
		s := e.SpecUsable(ctx, rest[0], document, noMapping)
		return printed(s.Text(), s.ExitCode())
	case "qa-run":
		if len(rest) < 2 {
			return usage()
		}
		req := QARunRequest{Issue: rest[0], PR: rest[1]}
		if !flags(rest[2:], map[string]*string{"--base": &req.Base, "--ack-changed": &req.AckChanged}) ||
			hasString(rest[2:], "--ack-changed") && !ValidAckReason(req.AckChanged) {
			return usage()
		}
		return e.QARun(ctx, req).Transcript
	case "placement", "label-check", "revise-spec":
		if len(rest) != 1 || !validNumber(first) {
			return usage()
		}
		switch verb {
		case "placement":
			return e.Placement(ctx, first).Transcript
		case "label-check":
			return e.LabelCheck(ctx, first).Transcript
		}
		return e.ReviseIssueSpec(ctx, first, ParseMismatches(string(stdin)))
	case "red-check":
		if len(rest) < 1 || len(rest) > 2 {
			return usage()
		}
		ref := ""
		if len(rest) == 2 {
			ref = rest[1]
		}
		return e.RedCheck(ctx, first, ref).Transcript
	case "test-footprint":
		if len(rest) != 1 || !validNumber(first) {
			return usage()
		}
		fp, err := e.TestFootprint(ctx, first)
		if err != nil {
			return Transcript{Stderr: err.Error() + "\n", ExitCode: ExitFail}
		}
		return printed(fp.String(), ExitOK)
	case "test-budget":
		if len(rest) != 1 || first != "--branch" && !validNumber(first) {
			return usage()
		}
		return e.TestBudget(ctx, strings.TrimPrefix(first, "--branch")).Transcript
	case "test-audit":
		return e.auditVerb(ctx, rest, usage)
	}
	return usageTranscript("unknown verb: " + showValue(verb))
}

func (e *Engine) mapVerb(file string, rest []string, usage func() Transcript) Transcript {
	spec, pass, fail := "", "", ""
	if file == "" || !flags(rest[1:], map[string]*string{"--spec": &spec, "--pass-re": &pass, "--fail-re": &fail}) {
		return usage()
	}
	output, ok := e.readRegular(file)
	if !ok {
		return failed("map: no such file: %s", file)
	}
	var want []string
	if spec != "" {
		data, ok := e.readRegular(spec)
		if !ok {
			return failed("ids: no such file: %s", spec)
		}
		table := ParseCriteria(data)
		if len(table.Criteria) == 0 {
			return failed("ids: no criteria checklist in %s", spec)
		}
		want = table.TestIDs()
	}
	var states []IDState
	if pass+fail == "" {
		states = MapOutput(output, want)
	} else {
		var err error
		if states, err = MapPatterns(output, want, spec != "", pass, fail); err != nil {
			return Transcript{Stderr: "pipeline-criteria: map: not a valid extended regex\n", ExitCode: ExitUsage}
		}
	}
	var b strings.Builder
	for _, s := range states {
		b.WriteString(s.ID + " " + s.State + "\n")
	}
	return printed(b.String(), ExitOK)
}

func (e *Engine) reportVerb(rest []string, usage func() Transcript) Transcript {
	spec, red, head, frozen, rerun := "", "", "", "", ""
	in := ReportInput{}
	if !flags(rest, map[string]*string{"--spec": &spec, "--red": &red, "--head": &head, "--red-sha": &in.RedSHA,
		"--frozen": &frozen, "--rerun": &rerun, "--ack-changed": &in.AckChanged}) ||
		hasString(rest, "--ack-changed") && !ValidAckReason(in.AckChanged) ||
		spec == "" || red == "" || head == "" || in.RedSHA == "" {
		return usage()
	}
	if !redSHARe.MatchString(in.RedSHA) {
		return Transcript{Stderr: "pipeline-criteria: report: --red-sha must be 7-40 hex characters\n", ExitCode: ExitUsage}
	}
	var ok bool
	if in.Spec, ok = e.readRegular(spec); !ok {
		return failed("ids: no such file: %s", spec)
	}
	for _, f := range []struct {
		name string
		into *[]byte
		has  *bool
	}{{red, &in.Red, nil}, {head, &in.Head, nil}, {frozen, &in.Frozen, &in.HasFrozen}, {rerun, &in.Rerun, &in.HasRerun}} {
		if f.name == "" {
			continue
		}
		if *f.into, ok = e.readRegular(f.name); !ok {
			return failed("map: no such file: %s", f.name)
		}
		if f.has != nil {
			*f.has = true
		}
	}
	report, err := BuildReport(in)
	if err != nil {
		return failed("ids: no criteria checklist in %s", spec)
	}
	code := ExitOK
	if report.Failed {
		code = ExitFail
	}
	return printed(report.Lines(), code)
}

func (e *Engine) specCheckVerb(name string, stdin []byte, usage func() Transcript) Transcript {
	var spec []byte
	switch name {
	case "--document":
		text, err := SpecText(stdin)
		if err != nil {
			return Transcript{ExitCode: ExitUsage}
		}
		spec = []byte(text + "\n") // an empty body is a spec with no checklist
	case "-", "/dev/stdin", "/dev/fd/0", "/proc/self/fd/0":
		if spec = stdin; len(spec) == 0 {
			return usage()
		}
	default:
		info, err := os.Stat(e.filePath(name))
		var data []byte
		if err == nil {
			data, err = os.ReadFile(e.filePath(name))
		}
		if err != nil {
			return Transcript{Stderr: "pipeline-criteria: spec-check: no such file: " + name + "\n", ExitCode: ExitUsage}
		}
		if !info.Mode().IsRegular() && len(data) == 0 {
			return usage()
		}
		spec = data
	}
	r := SpecCheck(spec)
	return printed(r.Line()+"\n", r.ExitCode())
}

func (e *Engine) auditVerb(ctx context.Context, rest []string, usage func() Transcript) Transcript {
	file, bounded, max := false, false, 5
	for len(rest) > 0 {
		switch {
		case rest[0] == "--file-issues":
			file = true
			rest = rest[1:]
		case rest[0] == "--max" && len(rest) > 1 && validNumber(rest[1]):
			n, err := strconv.Atoi(rest[1])
			if err != nil {
				return usage()
			}
			max, bounded = n, true
			rest = rest[2:]
		default:
			return usage()
		}
	}
	if bounded && !file {
		return usage()
	}
	if file {
		return e.FileCleanups(ctx, max)
	}
	a, err := e.Audit(ctx)
	if err != nil {
		return Transcript{Stderr: err.Error() + "\n", ExitCode: ExitFail}
	}
	return printed(a.String(), ExitOK)
}

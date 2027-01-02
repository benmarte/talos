package criteria

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Client is the provider client. Its errors implement ExitCode() int.
type Client interface {
	Do(ctx context.Context, verb string, args []string, stdin []byte) ([]byte, error)
}

// Lookup reads one resolved configuration key; false when no layer sets it.
type Lookup func(key string) (any, bool)

// GitResult is one finished git command.
type GitResult struct {
	Stdout, Stderr []byte
	ExitCode       int
}

// Git runs git with exactly these arguments in dir, without a shell. An error
// means git could not be run at all; a non-zero exit is a result.
type Git func(ctx context.Context, dir string, args []string) (GitResult, error)

// CommandKind says why a project command runs.
type CommandKind string

// The commands a run asks its CommandRunner for.
const (
	CommandTeardown CommandKind = "teardown" // verify.teardown
	CommandReady    CommandKind = "ready"    // verify.ready
	CommandTests    CommandKind = "tests"    // tests/run-tests.sh or the verify: test command
	CommandTargeted CommandKind = "targeted" // a verify.targeted_commands entry
	CommandE2E      CommandKind = "e2e"      // verify.e2e
)

// Command is one command of the project under test. It comes from the repo's own
// configuration, with spec paths and filters only as separate, vetted arguments.
type Command struct {
	Kind  CommandKind
	Argv  []string
	Dir   string // the checkout it runs in, also its TALOS_WORKTREE_PATH
	Issue string // its TALOS_ISSUE_NUMBER
	Base  string // its TALOS_BASE_BRANCH
}

// CommandResult is a finished command: stdout and stderr in one stream.
type CommandResult struct {
	Output   []byte
	ExitCode int
}

// CommandRunner runs a project command, as pipeline-verify.sh would (identity
// exported, stdin empty, no nested verify slot). This package starts no process.
type CommandRunner func(ctx context.Context, cmd Command) (CommandResult, error)

// AdmitRequest asks for one of the host's verify slots.
type AdmitRequest struct {
	Verb, Issue string
	Slots       int
}

// Engine runs the verbs that need git, the provider or the project's commands.
type Engine struct {
	Client Client
	Config Lookup
	Git    Git
	Run    CommandRunner
	Dir    string // a directory of the checkout, "" for the current one

	// Admit claims a verify slot when admission.verify_slots is set. An error, or
	// no Admit, is exit 76: nothing ran and nothing was judged.
	Admit func(ctx context.Context, req AdmitRequest) (release func(), err error)
	// AdmissionHeld says the caller already holds a slot.
	AdmissionHeld bool
	// TagWorktree marks the checkout as the issue's (pipeline-worktree.sh tag).
	// Best effort: its error changes nothing.
	TagWorktree func(ctx context.Context, issue string) error
	// Attach posts evidence files bound to the exact head that was tested. With
	// none, the files go through Client's attach-files once pr-head equals it.
	Attach func(ctx context.Context, pr, head string, files []string) error
	// Stage is the dispatched stage the call belongs to, zero for a manual call.
	Stage Stage
	// ConfigPath is the repo's configuration file, for one printed line; ""
	// means talos.pipeline.json at the checkout's root.
	ConfigPath string
	// HideCommands prints a failed teardown command by number, not by text, as a
	// policy-bound run does.
	HideCommands bool
	// TempDir holds the scratch directory, "" for the system's.
	TempDir string
}

// Stage is a dispatched stage's identity. Each set field narrows whose evidence
// is accepted; none can widen it.
type Stage struct {
	Role    string // TALOS_ROLE
	PR      string // TALOS_PR
	HeadSHA string // TALOS_DISPATCH_SHA
}

// Transcript is what a verb printed and its exit status.
type Transcript struct {
	Stdout, Stderr string
	ExitCode       int
}

// The exit statuses of the verbs.
const (
	ExitOK          = 0
	ExitFail        = 1
	ExitUsage       = 2
	ExitNoRunner    = 3
	ExitSpec        = 4
	ExitEnvironment = 5
	// ExitNothingToRevise is revise-spec finding every finding already applied or
	// aimed at a walk: no revised spec, and nothing wrong.
	ExitNothingToRevise = 6
	ExitNoSlot          = 76
	exitCancelled       = 130
)

var configDefaults = map[string]string{
	"verify.e2e_artifacts.max_files":         "12",
	"verify.e2e_artifacts.max_mb":            "25",
	"verify.walk.max_mb":                     "50",
	"verify.walk.require_video":              "false",
	"tests.budget.max_test_to_prod_ratio":    "3",
	"tests.budget.free_test_lines":           "100",
	"tests.budget.forbid_ticket_named_files": "true",
}

// cfg is a key's value as the shell reads it: a list one item per line, a
// boolean as true or false, an unset key as its default.
func (e *Engine) cfg(key string) string {
	if e.Config != nil {
		if v, ok := e.Config(key); ok && v != nil {
			if m, isMap := v.(map[string]any); isMap && key == "verify" {
				v = m["commands"]
			}
			return renderValue(v)
		}
		if key == "verify" {
			if v, ok := e.Config("verify.commands"); ok {
				return renderValue(v)
			}
		}
	}
	return configDefaults[key]
}

func renderValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case []string:
		return strings.Join(x, "\n")
	case []any:
		items := make([]string, len(x))
		for i, item := range x {
			items[i] = renderValue(item)
		}
		return strings.Join(items, "\n")
	}
	return fmt.Sprint(v)
}

func (e *Engine) cfgList(key string) []string {
	var out []string
	for _, s := range strings.Split(e.cfg(key), "\n") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// positive reads a count, falling back when it is not a positive number.
func (e *Engine) positive(key string, fallback int) int {
	s := e.cfg(key)
	if n, err := strconv.Atoi(s); digitsRe.MatchString(s) && err == nil && n > 0 {
		return n
	}
	return fallback
}

func (e *Engine) dir() string {
	if e.Dir == "" {
		return "."
	}
	return e.Dir
}

// exitOf is the exit status an error carries: 0 for none, -1 for an error that
// has no status, such as a call that never reached the provider.
func exitOf(err error) int {
	if err == nil {
		return 0
	}
	var coded interface{ ExitCode() int }
	if errors.As(err, &coded) {
		if c := coded.ExitCode(); c != 0 {
			return c
		}
	}
	return -1
}

// exitShown is exitOf for printing: an error with no status reads as 1.
func exitShown(err error) int {
	if c := exitOf(err); c >= 0 {
		return c
	}
	return ExitFail
}

var errNoClient = errors.New("no provider client")

func (e *Engine) do(ctx context.Context, verb string, args ...string) ([]byte, error) {
	if e.Client == nil {
		return nil, errNoClient
	}
	return e.Client.Do(ctx, verb, args, nil)
}

func validNumber(s string) bool { return digitsRe.MatchString(s) }

// ── spec-usable ──────────────────────────────────────────────────────────────

// SpecUsable is spec-usable's answer. An unusable spec is a fault of the spec,
// not a finding on the PR.
type SpecUsable struct {
	Why      string   // empty for a usable spec, else the fault in fixed words
	SuiteIDs []string // the criteria that describe the test suite or the diff
	Warnings []string // advisory lines, only for a usable spec
	Spec     []byte
	Table    Table
	Tests    TestsLine
}

// SpecUsable answers whether QA can use the issue's spec. document is a
// `view-issue <n> --spec` answer to judge instead of reading one, nil to read it.
// noMapping skips the two Tests: line faults, for an issue QA does not judge.
func (e *Engine) SpecUsable(ctx context.Context, issue string, document []byte, noMapping bool) SpecUsable {
	var out SpecUsable
	if document == nil {
		var err error
		if document, err = e.do(ctx, "view-issue", issue, "--spec"); err != nil {
			out.Why = "unreadable for issue #" + issue
			return out
		}
	}
	text, err := SpecText(document)
	if err != nil {
		out.Why = "unreadable for issue #" + issue
		return out
	}
	out.Spec = []byte(text)
	if out.Why, out.SuiteIDs = textFault(issue, out.Spec, !noMapping); out.Why != "" {
		return out
	}
	out.Table, out.Tests = ParseCriteria(out.Spec), ParseTestsLine(out.Spec)
	// Each member of a batch needs a criterion naming it. Exit 3 is a failed read,
	// which is not "no members"; so is a call that gave no status. Any other exit
	// is a provider without the verb and reads as unbatched.
	listed, err := e.do(ctx, "batch-members", issue)
	switch exitOf(err) {
	case 0:
		var members []string
		for _, line := range textLines(string(listed)) {
			if digitsRe.MatchString(line) {
				members = append(members, line)
			}
		}
		out.Why = batchFault(out.Spec, members)
	case 3, -1:
		out.Why = "batch members unreadable for issue #" + issue
	}
	if out.Why == "" {
		out.Warnings = SpecWarnings(issue, out.Spec)
	}
	return out
}

// Text is the verb's output.
func (s SpecUsable) Text() string {
	var b strings.Builder
	if s.Why == "" {
		for _, w := range s.Warnings {
			b.WriteString(w + "\n")
		}
		return b.String() + "spec-usable: ok\n"
	}
	for _, id := range s.SuiteIDs {
		b.WriteString(id + " describes the test suite or the diff, not behaviour: mark it (prose: ...)\n")
	}
	return b.String() + "spec-usable: BLOCKED spec: " + s.Why + "\n"
}

// ExitCode is 0 for a usable spec, else ExitSpec.
func (s SpecUsable) ExitCode() int {
	if s.Why == "" {
		return ExitOK
	}
	return ExitSpec
}

// ── One verb's run ───────────────────────────────────────────────────────────

// targeted is one verify.targeted_commands entry.
type targeted struct {
	index           int
	match           *regexp.Regexp
	run, pass, fail string
}

// job is the state of one qa-run, red-check, label-check or placement.
type job struct {
	*Engine
	ctx      context.Context
	verb     string
	out, err bytes.Buffer
	issue    string
	home     string // the checkout the verb was called in
	top      string // the checkout the tests run in
	scratch  string
	base     string // what the project's commands see as TALOS_BASE_BRANCH
	spec     SpecUsable

	runner  string // "talos", "verify" or "" (targeted entries only)
	vline   string
	entries []targeted
	ready   []string

	readyOut []byte
	envFail  string // the first verify.ready failure, `<cmd> exited <N>`

	// Per-case selection: armed for one revision, against one merge-base.
	caseOn           bool
	caseBase, caseAt string
	baseRef          string
	mergeBase        string
	red, redLabel    string
	redWhy, redTests string
	// The baseline correction in use (#1761): a later tests-only commit whose
	// versions of the red commit's broken test files the red tree holds.
	redFix      string
	redFixFiles map[string]bool

	// Unnamed ids already reported by two or more Tests: files: the ambiguity
	// diagnostic prints once per id.
	told map[string]bool
}

func (j *job) say(format string, a ...any)  { fmt.Fprintf(&j.out, format+"\n", a...) }
func (j *job) warn(format string, a ...any) { fmt.Fprintf(&j.err, format+"\n", a...) }

func (j *job) transcript(code int) Transcript {
	return Transcript{Stdout: j.out.String(), Stderr: j.err.String(), ExitCode: code}
}

// cancelled is a verb that was stopped: what it had printed is no answer.
func (j *job) cancelled() Transcript {
	return Transcript{Stderr: j.err.String() + "pipeline-criteria: " + j.verb + ": cancelled\n", ExitCode: exitCancelled}
}

// gitIn runs git in dir. A git that cannot be run is exit 127, never a success.
func (j *job) gitIn(ctx context.Context, dir string, args ...string) GitResult {
	if j.Git == nil {
		return GitResult{ExitCode: 127, Stderr: []byte("no git runner")}
	}
	res, err := j.Git(ctx, dir, args)
	if err != nil {
		if res.ExitCode == 0 {
			res.ExitCode = 127
		}
		res.Stdout = nil
		if len(res.Stderr) == 0 {
			res.Stderr = []byte(err.Error())
		}
	}
	return res
}

func (j *job) git(args ...string) GitResult { return j.gitIn(j.ctx, j.top, args...) }

func (j *job) gitOK(args ...string) bool { return j.git(args...).ExitCode == 0 }

// gitText is a successful command's output without its final newlines, else "".
func (j *job) gitText(args ...string) string {
	res := j.git(args...)
	if res.ExitCode != 0 {
		return ""
	}
	return strings.TrimRight(string(res.Stdout), "\n")
}

func (j *job) exists(rev, path string) bool {
	return j.gitOK("cat-file", "-e", rev+":"+path)
}

func (j *job) enter() bool {
	j.top = j.dir()
	top := j.gitText("rev-parse", "--show-toplevel")
	if top == "" {
		j.warn("pipeline-criteria: %s: not inside a git checkout", j.verb)
		return false
	}
	j.top, j.home = top, top
	return true
}

func (j *job) makeScratch() bool {
	dir, err := os.MkdirTemp(j.TempDir, "talos-"+j.verb+".")
	if err != nil {
		j.warn("pipeline-criteria: %s: no scratch directory", j.verb)
		return false
	}
	j.scratch = dir
	return true
}

func (j *job) dropScratch() {
	if j.scratch != "" {
		os.RemoveAll(j.scratch)
	}
}

// slots is the number of verify slots to claim one of, 0 for no claim.
func (j *job) slots() int {
	if j.AdmissionHeld {
		return 0
	}
	return j.positive("admission.verify_slots", 0)
}

// admit claims a slot when one is wanted; false when there is none to have.
func (j *job) admit() (func(), bool) {
	n := j.slots()
	if n == 0 {
		return func() {}, true
	}
	if j.Admit == nil {
		j.warn("pipeline-criteria: %s: admission.verify_slots is set and no slot can be claimed; nothing ran", j.verb)
		return nil, false
	}
	release, err := j.Admit(j.ctx, AdmitRequest{Verb: j.verb, Issue: j.issue, Slots: n})
	if err != nil {
		j.warn("pipeline-criteria: %s: no verify slot; nothing ran", j.verb)
		return nil, false
	}
	if release == nil {
		release = func() {}
	}
	return release, true
}

// ── Merge-base, red commit and scope ─────────────────────────────────────────

func (j *job) defaultBranch() string {
	return strings.TrimPrefix(j.gitText("symbolic-ref", "refs/remotes/origin/HEAD"), "refs/remotes/origin/")
}

// setBase resolves the base every project command sees.
func (j *job) setBase(explicit string) {
	j.base = explicit
	if j.base == "" {
		j.base = j.cfg("base_branch")
	}
	if j.base == "" {
		j.base = j.defaultBranch()
	}
	if j.base == "" {
		j.base = "main"
	}
}

// setMergeBase sets baseRef and mergeBase ("" when there is none) for ref.
func (j *job) setMergeBase(ref, base string) {
	j.baseRef = base
	if j.baseRef == "" {
		j.baseRef = j.cfg("base_branch")
	}
	if j.baseRef == "" {
		j.baseRef = j.defaultBranch()
	}
	if j.baseRef == "" {
		j.baseRef = "main"
	}
	j.mergeBase = j.gitText("merge-base", ref, "origin/"+j.baseRef)
	if j.mergeBase == "" {
		j.mergeBase = j.gitText("merge-base", ref, j.baseRef)
	}
}

func short(sha string) string { return cutBytes(sha, 8) }

// setRed resolves the red proof of ref: the first commit after the merge-base
// when it is tests-only, else the fallback tree, the merge-base with ref's
// version of every test file. red is "" when there is nothing to prove against.
func (j *job) setRed(ref, base string) {
	j.setMergeBase(ref, base)
	j.red, j.redLabel, j.redWhy, j.redTests = "", "", "", ""
	j.redFix, j.redFixFiles = "", nil
	none := "no red commit found after the merge-base with " + j.baseRef
	if j.mergeBase != "" {
		j.red, _, _ = strings.Cut(j.gitText("rev-list", "--reverse", j.mergeBase+".."+ref), "\n")
	}
	if j.red == "" {
		j.redWhy = none
		return
	}
	j.redLabel = short(j.red)
	bad := ""
	for _, f := range textLines(j.gitText("diff-tree", "--no-commit-id", "--name-only", "-r", "--root", j.red)) {
		if f != "" && !IsRedCommitPath(f) {
			bad = f
			break
		}
	}
	if bad == "" {
		return
	}
	j.redWhy = none
	if j.gitText("rev-list", "--count", j.mergeBase+".."+ref) != "1" {
		j.redWhy = "red commit " + j.redLabel + " is not tests-only (" + cutBytes(printableASCII(bad), 80) + ")"
	}
	j.red, j.redLabel, j.redTests = j.mergeBase, short(j.mergeBase)+"+tests", ref
}

// redRev is the commit whose version of path the red tree holds.
func (j *job) redRev(path string) string {
	if j.redFixFiles[path] {
		return j.redFix
	}
	if j.redTests != "" && IsRedCommitPath(path) && j.exists(j.redTests, path) {
		return j.redTests
	}
	return j.red
}

// brokenWhy is what an unusable baseline did.
const brokenWhy = "its test files error at the red commit and at the head"

// RedCorrectionTrailer names, in a later commit of the pull request, the red
// commit whose broken test files that commit corrects (#1761).
const RedCorrectionTrailer = "Talos-Red-Correction"

// redCorrection is the commit that corrects the red commit's test files: the
// last commit after it on the branch whose message has the trailer
// "Talos-Red-Correction: <the red commit's full SHA>". It corrects without a
// history rewrite and stays in the branch's history, where anyone can audit it.
// It must be a single-parent commit on the branch's own first-parent line after
// the red commit (a descendant of it, never a side branch merged in), and it
// may only edit, in place, test files the red commit changed: never another
// file, never drop or retype one. refused says why one does not qualify. None
// for a fallback red tree, which has no red commit to correct.
func (j *job) redCorrection(ref string) (sha string, files []string, refused string) {
	if j.red == "" || j.redTests != "" {
		return "", nil, ""
	}
	format := "--format=%H %(trailers:key=" + RedCorrectionTrailer + ",valueonly,separator=%x20)"
	for _, line := range textLines(j.gitText("log", "--reverse", format, j.red+".."+ref)) {
		commit, names, _ := strings.Cut(line, " ")
		if slices.Contains(strings.Fields(names), j.red) {
			sha = commit
		}
	}
	if sha == "" {
		return "", nil, ""
	}
	label := "baseline correction " + short(sha) + " refused: "
	line := textLines(j.gitText("rev-list", "--first-parent", "--ancestry-path", j.red+".."+ref))
	if !slices.Contains(line, sha) {
		return sha, nil, label + "it is not on the branch's own history after the red commit " + j.redLabel
	}
	if parents := strings.Fields(j.gitText("rev-list", "--parents", "-n", "1", sha)); len(parents) != 2 {
		return sha, nil, label + "it is a merge commit"
	}
	red := map[string]bool{}
	for _, f := range strings.Split(j.gitText("diff-tree", "--no-commit-id", "--name-only", "--no-renames", "-r", "-z", j.red), "\x00") {
		red[f] = f != ""
	}
	changes := strings.Split(strings.TrimRight(j.gitText("diff-tree", "--no-commit-id", "--name-status", "--no-renames", "-r", "-z", sha), "\x00"), "\x00")
	for i := 0; i+1 < len(changes); i += 2 {
		status, f := changes[i], changes[i+1]
		name := cutBytes(printableASCII(f), 80)
		switch {
		case !IsRedCommitPath(f) || !red[f]:
			return sha, nil, label + "it changes " + name + ", not a test file of the red commit " + j.redLabel
		case status == "D":
			return sha, nil, label + "it drops " + name + ", a test file of the red commit " + j.redLabel
		case status != "M":
			return sha, nil, label + "it does not edit " + name + " in place"
		}
		files = append(files, f)
	}
	if len(files) == 0 {
		return sha, nil, label + "it changes no test file of the red commit " + j.redLabel
	}
	return sha, files, ""
}

// overlay copies ref's version of every changed test file into the merge-base
// checkout at top. Anything but 0 means the tree there is not the red tree.
func (j *job) overlay() GitResult {
	if j.redTests == "" {
		return GitResult{}
	}
	list := j.git("diff", "--name-only", "--no-renames", "--diff-filter=d", "-z", j.mergeBase, j.redTests)
	if list.ExitCode != 0 {
		return list
	}
	for _, f := range strings.Split(string(list.Stdout), "\x00") {
		if f == "" || !IsRedCommitPath(f) {
			continue
		}
		if res := j.git("--literal-pathspecs", "checkout", "-q", j.redTests, "--", f); res.ExitCode != 0 {
			return res
		}
	}
	return GitResult{}
}

// scopeDiff is a diff whose text is parsed: the user's external diff, textconv,
// color and context settings are off.
func (j *job) scopeDiff(extra []string, base, path, rev string) []string {
	args := append([]string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", "--inter-hunk-context=0"}, extra...)
	args = append(args, base)
	if rev != "" {
		args = append(args, rev)
	}
	return textLines(string(j.git(append(args, "--", path)...).Stdout))
}

// wholeInScope is true when every line of path is the branch's own.
func (j *job) wholeInScope(base, path string) bool {
	return base == "" || !j.exists(base, path)
}

// scopeIDs are the ids labelled on the lines the branch adds or changes. rev ""
// reads the working tree.
func (j *job) scopeIDs(base, path, rev string) []string {
	if j.wholeInScope(base, path) {
		if rev != "" {
			return labelledIDs(textLines(string(j.git("show", rev+":"+path).Stdout)))
		}
		data, _ := os.ReadFile(filepath.Join(j.top, path))
		return labelledIDs(textLines(string(data)))
	}
	var lines []string
	for _, line := range j.scopeDiff(nil, base, path, rev) {
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
			lines = append(lines, line[1:])
		}
	}
	return labelledIDs(lines)
}

// scopeLines are the 1-based numbers of those lines, empty for every line.
func (j *job) scopeLines(base, path, rev string) map[int]bool {
	if j.wholeInScope(base, path) {
		return nil
	}
	out := map[int]bool{}
	n := 0
	for _, line := range j.scopeDiff([]string{"-U0"}, base, path, rev) {
		if strings.HasPrefix(line, "@@") {
			if f := strings.Fields(line); len(f) > 2 {
				at, _, _ := strings.Cut(strings.TrimPrefix(f[2], "+"), ",")
				n, _ = strconv.Atoi(at)
			}
		} else if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
			out[n] = true
			n++
		}
	}
	return out
}

// ── Running the project's tests ──────────────────────────────────────────────

// exec runs one project command. One that could not be started is a failure.
func (j *job) exec(kind CommandKind, argv ...string) CommandResult {
	res := CommandResult{ExitCode: 127}
	err := errors.New("no command runner")
	if j.Run != nil {
		res, err = j.Run(j.ctx, Command{Kind: kind, Argv: argv, Dir: j.top, Issue: j.issue, Base: j.base})
	}
	if err != nil {
		if res.ExitCode == 0 {
			res.ExitCode = 127
		}
		res.Output = append(append([]byte(nil), res.Output...), []byte("talos: "+err.Error()+"\n")...)
	}
	return res
}

// commandName is a configured command as one printable, bounded label.
func commandName(c string) string { return cutBytes(printableASCII(c), 120) }

func (j *job) makeReady() bool {
	for _, c := range j.ready {
		res := j.exec(CommandReady, "bash", "-c", c)
		j.readyOut = res.Output
		if res.ExitCode != 0 {
			j.envFail = fmt.Sprintf("%s exited %d", commandName(c), res.ExitCode)
			return false
		}
	}
	return true
}

func (j *job) teardown() {
	for i, c := range j.cfgList("verify.teardown") {
		res := j.exec(CommandTeardown, "bash", "-c", c)
		if res.ExitCode == 0 {
			continue
		}
		if j.HideCommands {
			j.say("qa-run: verify.teardown: command %d exited %d", i+1, res.ExitCode)
		} else {
			j.say("qa-run: verify.teardown: %s exited %d", commandName(c), res.ExitCode)
		}
	}
}

// loadTargeted reads verify.targeted_commands. A malformed entry is skipped with
// one note naming its index.
func (j *job) loadTargeted() {
	j.entries = nil
	var v any
	if j.Config != nil {
		v, _ = j.Config("verify.targeted_commands")
	}
	switch x := v.(type) {
	case nil, map[string]any:
		return // a mapping is no value of this key
	case string:
		if x == "" {
			return
		}
		decoded, err := decodeJSON([]byte(x))
		if err != nil {
			j.warn("%s: verify.targeted_commands ignored: not valid JSON", j.verb)
			return
		}
		v = decoded
	case []map[string]any:
		list := make([]any, len(x))
		for i := range x {
			list[i] = x[i]
		}
		v = list
	}
	list, ok := v.([]any)
	if !ok {
		j.warn("%s: verify.targeted_commands ignored: not a list", j.verb)
		return
	}
	for i, item := range list {
		entry, why := readTargeted(item)
		if why != "" {
			j.warn("%s: verify.targeted_commands entry %d skipped: %s", j.verb, i, why)
			continue
		}
		entry.index = i
		j.entries = append(j.entries, entry)
	}
}

func readTargeted(item any) (targeted, string) {
	m, ok := item.(map[string]any)
	if !ok {
		return targeted{}, "not an object"
	}
	match, _ := m["match"].(string)
	run, _ := m["run"].(string)
	if match == "" || run == "" {
		return targeted{}, "needs a match and a run string"
	}
	entry := targeted{run: run}
	for _, k := range []string{"pass", "fail"} {
		v := m[k]
		if v == nil {
			continue
		}
		s, _ := v.(string)
		if s == "" {
			return targeted{}, k + " is not a non-empty string"
		}
		if k == "pass" {
			entry.pass = s
		} else {
			entry.fail = s
		}
	}
	for _, s := range []string{match, run, entry.pass, entry.fail} {
		if strings.IndexFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }) >= 0 {
			return targeted{}, "a control character in a field"
		}
	}
	for _, s := range []string{entry.pass, entry.fail} {
		if s == "" {
			continue
		}
		if _, err := compileERE(strings.ReplaceAll(s, numberSlot, "1")); err != nil {
			return targeted{}, "pass or fail is not a valid regex"
		}
	}
	if entry.match = globRegexp(match); entry.match == nil {
		return targeted{}, "needs a match and a run string"
	}
	return entry, ""
}

// pick is the first entry whose glob fits path, nil for none.
func (j *job) pick(path string) *targeted {
	for i := range j.entries {
		if j.entries[i].match.MatchString(path) {
			return &j.entries[i]
		}
	}
	return nil
}

func (j *job) isFile(path string) bool {
	info, err := os.Stat(filepath.Join(j.top, path))
	return err == nil && info.Mode().IsRegular()
}

func (j *job) isDir(path string) bool {
	info, err := os.Stat(filepath.Join(j.top, path))
	return err == nil && info.IsDir()
}

// pickRunner chooses the runner for the present files: 0, ExitSpec with the
// fault for a path no entry may take, or ExitNoRunner.
func (j *job) pickRunner(files []string) (int, string) {
	j.runner, j.vline = "", ""
	for _, p := range j.spec.Tests.Paths {
		if entry := j.pick(p); entry != nil && !pathRe.MatchString(p) {
			return ExitSpec, fmt.Sprintf("Tests: path outside letters, digits, _ . / - ( ) [ ] fits verify.targeted_commands entry %d: %s",
				entry.index, cutBytes(printableASCII(p), 60))
		}
	}
	taken := 0
	for _, p := range files {
		if j.pick(p) != nil {
			taken++
		}
	}
	if j.isFile("tests/run-tests.sh") {
		j.runner = "talos"
	} else {
		for _, c := range j.cfgList("verify") {
			if strings.Contains(strings.ToLower(c), "test") {
				j.runner, j.vline = "verify", c
				break
			}
		}
	}
	if j.runner == "" && (taken == 0 || taken < len(files)) {
		return ExitNoRunner, ""
	}
	return ExitOK, ""
}

// arm turns on per-case selection for the run of rev: only on the generic verify
// runner, and only with a merge-base to tell the branch's cases by.
func (j *job) arm(rev string) {
	j.disarm()
	if j.runner == "verify" && j.mergeBase != "" {
		j.caseOn, j.caseBase, j.caseAt = true, j.mergeBase, rev
	}
}

func (j *job) disarm() { j.caseOn, j.caseBase, j.caseAt = false, "", "" }

// selectors are the runner selectors for a file, nil when it runs whole.
func (j *job) selectors(path string) []caseSelector {
	// A (covered) criterion names a case that predates the branch, which a
	// selector would filter out.
	if !j.caseOn || j.spec.Table.Count(KindCovered) > 0 {
		return nil
	}
	mode := ""
	switch {
	case strings.HasSuffix(path, "_test.go"):
		mode = "go"
	case strings.HasSuffix(path, ".test.sh") || strings.HasSuffix(path, ".spec.sh"):
		return nil
	case strings.Contains(path, ".test.") || strings.Contains(path, ".spec."):
		mode = "t"
		if hits, err := os.ReadDir(j.top); err == nil {
			for _, h := range hits {
				if strings.HasPrefix(h.Name(), "playwright.config.") {
					mode = "g"
				}
			}
		}
	default:
		return nil
	}
	if !j.exists(j.caseAt, path) {
		return nil
	}
	ids := j.scopeIDs(j.caseBase, path, j.caseAt)
	if len(ids) == 0 {
		return nil
	}
	source := j.git("show", j.caseAt+":"+path)
	if source.ExitCode != 0 {
		return nil
	}
	return caseSelectors(mode, ids, j.scopeLines(j.caseBase, path, j.caseAt), source.Stdout)
}

// quoteWord quotes a vetted path for a configured command line, as bash's %q.
func quoteWord(s string) string {
	if s == "" {
		return "''"
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if !isPathByte(s[i]) && s[i] != '.' {
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// targetedRun is one Tests: file's run by a verify.targeted_commands entry:
// its raw output and the pass/fail results its own top-level tests reported.
type targetedRun struct {
	file   string
	entry  *targeted
	out    []byte
	code   int
	states []IDState
	broken bool // a Go build or setup failure: no test of the file ran
}

var (
	goTopRe    = regexp.MustCompile(`^[ \t]*--- (?:PASS|FAIL|SKIP): ([^/ \t]+)`)
	goBrokenRe = regexp.MustCompile(`^FAIL[ \t]+[^ \t]+ \[(?:build|setup) failed\]`)
)

// ownLines drops the Go result lines of a top-level test the file does not
// declare, so a sibling file of the same package is no evidence for this one.
func (j *job) ownLines(file string, output []byte) []byte {
	if !strings.HasSuffix(file, "_test.go") {
		return output
	}
	declared := map[string]bool{}
	if src, err := os.ReadFile(filepath.Join(j.top, file)); err == nil {
		for _, line := range textLines(string(src)) {
			if name := testFuncName(line); name != "" {
				declared[name] = true
			}
		}
	}
	var kept []string
	for _, line := range textLines(string(output)) {
		if m := goTopRe.FindStringSubmatch(line); m != nil && !declared[m[1]] {
			continue
		}
		kept = append(kept, line)
	}
	return []byte(strings.Join(kept, "\n"))
}

// credit appends the result lines of the targeted runs, each id only from the
// file its criterion names. An id no criterion ties to a file is credited only
// when exactly one file reports it. A build failure with no result for an id is
// `compile-only`, never a red result.
func (j *job) credit(runs []targetedRun) {
	named := map[string][]string{}
	for _, c := range criterionFiles(j.spec.Spec, j.spec.Tests) {
		named[c.ID] = c.Paths
	}
	by := map[string][]string{}
	for _, r := range runs {
		for _, s := range r.states {
			if s.State != StateMissing {
				by[s.ID] = append(by[s.ID], r.file)
			}
		}
	}
	mine := func(id, file string) bool {
		if paths := named[id]; len(paths) > 0 {
			return slices.Contains(paths, file)
		}
		return len(by[id]) <= 1
	}
	for _, id := range j.spec.Table.TestIDs() {
		if files := by[id]; len(named[id]) == 0 && len(files) > 1 && !j.told[id] {
			if j.told == nil {
				j.told = map[string]bool{}
			}
			j.told[id] = true
			j.say("%s: %s is reported by %d Tests: files (%s); name its file in the criterion", j.verb, id, len(files), strings.Join(files, ", "))
		}
	}
	for i := range runs {
		r := &runs[i]
		if len(r.out) > 0 && r.out[len(r.out)-1] != '\n' {
			r.out = append(r.out, '\n')
		}
		for _, s := range r.states {
			tag := fmt.Sprintf("%s (verify.targeted_commands entry %d)\n", s.ID, r.entry.index)
			switch {
			case !mine(s.ID, r.file):
			case s.State == StatePass:
				r.out = append(r.out, "  ok  "+tag...)
			case s.State == StateFail:
				r.out = append(r.out, "FAIL  "+tag...)
			case r.broken:
				r.out = append(r.out, "compile-only  "+tag...)
			}
		}
	}
}

func (j *job) runTargeted(entry *targeted, file string) targetedRun {
	base := baseName(file)
	class := base
	if i := strings.LastIndex(base, "."); i > 0 {
		class = base[:i]
	}
	dir := "."
	if i := strings.LastIndex(file, "/"); i >= 0 {
		dir = file[:i]
	}
	line := strings.ReplaceAll(entry.run, "{file}", quoteWord(file))
	line = strings.ReplaceAll(line, "{class}", quoteWord(class))
	line = strings.ReplaceAll(line, "{dir}", quoteWord(dir))
	res := j.exec(CommandTargeted, "bash", "-c", line)
	run := targetedRun{file: file, entry: entry, out: append([]byte(nil), res.Output...), code: res.ExitCode}
	for _, l := range textLines(string(res.Output)) {
		if goBrokenRe.MatchString(l) {
			run.broken = true
		}
	}
	if entry.pass+entry.fail == "" {
		return run
	}
	if states, err := MapPatterns(j.ownLines(file, res.Output), j.spec.Table.TestIDs(), true, entry.pass, entry.fail); err == nil {
		run.states = states
	}
	return run
}

// runTests is one run of test files: the environment first, then each file by
// its own runner. The status is the first non-zero one; envFail is set, and no
// test ran, when the environment was not fit.
func (j *job) runTests(files []string) ([]byte, int) {
	if !j.makeReady() {
		return nil, 1
	}
	var out []byte
	status := 0
	note := func(output []byte, code int) {
		out = append(out, output...)
		if status == 0 {
			status = code
		}
	}
	var rest []string
	var runs []targetedRun
	for _, f := range files {
		if entry := j.pick(f); entry != nil {
			runs = append(runs, j.runTargeted(entry, f))
		} else {
			rest = append(rest, f)
		}
	}
	j.credit(runs)
	for _, r := range runs {
		note(r.out, r.code)
	}
	if len(rest) == 0 {
		return out, status
	}
	if j.runner == "talos" {
		argv := []string{"bash", "tests/run-tests.sh"}
		for _, f := range rest {
			argv = append(argv, "--for", f)
		}
		res := j.exec(CommandTests, append(argv, "--strict", "--no-cache")...)
		note(res.Output, res.ExitCode)
		return out, status
	}
	// The verify command is the repo's; every spec value is an argument to it.
	verify := func(args ...string) {
		argv := append([]string{"bash", "-c", j.vline + ` "$@"`, "talos-qa"}, args...)
		res := j.exec(CommandTests, append(argv, j.spec.Tests.Filters...)...)
		note(res.Output, res.ExitCode)
	}
	var whole []string
	for _, f := range rest {
		picked := j.selectors(f)
		if len(picked) == 0 {
			whole = append(whole, f)
		}
		for _, s := range picked {
			verify(f, s.Flag, s.Pattern)
		}
	}
	if len(whole) > 0 {
		verify(whole...)
	}
	return out, status
}

// ── qa-run ───────────────────────────────────────────────────────────────────

// QARunRequest names the PR to judge.
type QARunRequest struct {
	Issue, PR  string
	Base       string // the base to judge against, "" for the configured one
	AckChanged string // QA's reason for a test changed on purpose, "" for none
}

// QARun is a finished qa-run.
type QARun struct {
	Transcript
	Verdict  string // PASS, FAIL, "BLOCKED spec", "BLOCKED environment" or "" (nothing judged)
	Reason   string
	Head     string // the exact commit the evidence belongs to
	RedLabel string // the red commit's short SHA, "+tests" after it for the fallback
	Report   Report
	// Results is what the driver classifies a FAIL by: the report lines, or the
	// environment failure. See ClassifyQAFailure.
	Results string
}

type qaRun struct {
	*job
	req     QARunRequest
	result  QARun
	outputs map[string][]byte // the raw outputs that exist, by name
	rawDir  string
	orig    string // where to put HEAD back after the red run, "" when it is there
	started string // where the checkout stood before the detached fallback
	frozen  []string
	art     artifacts
}

var (
	baseArgRe  = regexp.MustCompile(`^[A-Za-z0-9_./-]*$`)
	shaRe      = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	weakLineRe = regexp.MustCompile(`^AC[0-9]+ FAIL weakened`)
	heldRe     = regexp.MustCompile(`used by worktree|checked out at`)
)

func usageTranscript(why string) Transcript {
	return Transcript{Stderr: "pipeline-criteria: " + why + "\n" + usageText, ExitCode: ExitUsage}
}

// QARun is the whole QA criteria check: it checks the PR out, reads the spec as
// data, runs the spec's test files at the head and at the red commit, and prints
// the report and one verdict line. The checkout is put back on every way out.
func (e *Engine) QARun(ctx context.Context, req QARunRequest) QARun {
	if !validNumber(req.Issue) || !validNumber(req.PR) || !baseArgRe.MatchString(req.Base) ||
		req.AckChanged != "" && !ValidAckReason(req.AckChanged) {
		return QARun{Transcript: usageTranscript("qa-run: bad arguments")}
	}
	q := &qaRun{job: &job{Engine: e, ctx: ctx, verb: "qa-run", issue: req.Issue}, req: req, outputs: map[string][]byte{}}
	code := q.start()
	q.result.Transcript = q.transcript(code)
	return q.result
}

func (q *qaRun) start() int {
	if !q.enter() || !q.makeScratch() {
		return ExitFail
	}
	defer q.dropScratch()
	q.setBase(q.req.Base)
	torn := false
	if q.slots() > 0 {
		q.teardown() // never waits for a slot, so it runs before the claim
		torn = true
	}
	release, ok := q.admit()
	if !ok {
		return ExitNoSlot
	}
	defer release()
	code := q.body(torn)
	// Every way out: the head's test files, HEAD, then the caller's own branch.
	q.restoreFrozen()
	q.restoreHead()
	if !q.restoreStart() && code == ExitOK {
		code = ExitFail
	}
	if q.ctx.Err() != nil {
		q.result = QARun{Reason: "cancelled"} // nothing it printed is a verdict
		q.out.Reset()
		return exitCancelled
	}
	return code
}

func (q *qaRun) verdict(kind, reason string) {
	q.result.Verdict, q.result.Reason = kind, reason
}

// failRun closes a refused or failed run.
func (q *qaRun) failRun(reason string) int {
	if q.ctx.Err() != nil {
		return exitCancelled
	}
	q.keepRaw()
	q.attach()
	q.verdict("FAIL", reason)
	q.say("qa-run: verdict FAIL %s", reason)
	return ExitFail
}

func (q *qaRun) blockSpec(why string) int {
	q.verdict("BLOCKED spec", why)
	q.say("qa-run: verdict BLOCKED spec: %s", why)
	return ExitSpec
}

// safeRaw is true when .talos is a real directory of the checkout, or absent: a
// link the PR planted there must not decide what is removed or written.
func (q *qaRun) safeRaw() bool {
	info, err := os.Lstat(filepath.Join(q.top, ".talos"))
	return os.IsNotExist(err) || err == nil && info.IsDir()
}

var rawNames = []string{"head", "rerun", "regression", "red", "frozen"}

// keepRaw keeps the raw outputs beside the checkout for a FAIL or BLOCKED run.
func (q *qaRun) keepRaw() {
	n := 0
	for _, name := range rawNames {
		if _, ok := q.outputs[name]; ok {
			n++
		}
	}
	if q.rawDir == "" || n == 0 || !q.safeRaw() {
		return
	}
	os.RemoveAll(q.rawDir)
	if os.MkdirAll(q.rawDir, 0o755) != nil {
		return
	}
	for _, name := range rawNames {
		if data, ok := q.outputs[name]; ok {
			_ = os.WriteFile(filepath.Join(q.rawDir, name+".out"), data, 0o644)
		}
	}
	q.say("qa-run: raw output kept in %s", q.rawDir)
}

// restoring is the context of the ways back: a cancelled run still restores.
func (q *qaRun) restoring(args ...string) GitResult {
	return q.gitIn(context.WithoutCancel(q.ctx), q.top, args...)
}

// leftModified names the tracked files a run left modified, for a warning.
func (q *qaRun) leftModified() string {
	var files []string
	for _, line := range textLines(string(q.restoring("status", "--porcelain", "--untracked-files=no").Stdout)) {
		if len(line) > 3 {
			files = append(files, line[3:])
		}
	}
	if len(files) == 0 {
		return ""
	}
	return "; tracked files left modified: " + printableASCII(strings.Join(files, " "))
}

func (q *qaRun) restoreHead() bool {
	if q.orig == "" {
		return true
	}
	// The head run was clean, so a tracked change here is a run's own artefact or
	// a copied-in test file.
	q.restoring("reset", "-q", "--hard", "HEAD")
	if q.restoring("checkout", "-q", q.orig).ExitCode != 0 {
		q.warn("qa-run: WARNING: could not return to %s; run: git checkout %s%s", q.orig, q.orig, q.leftModified())
		return false
	}
	q.orig = ""
	return true
}

func (q *qaRun) restoreStart() bool {
	if q.started == "" {
		return true
	}
	if q.restoring("checkout", "-q", q.started, "--").ExitCode != 0 {
		q.warn("qa-run: WARNING: could not return to %s; run: git checkout %s%s", q.started, q.started, q.leftModified())
		return false
	}
	q.started = ""
	return true
}

func (q *qaRun) restoreFrozen() bool {
	if len(q.frozen) == 0 {
		return true
	}
	if q.restoring(append([]string{"checkout", "-q", "HEAD", "--"}, q.frozen...)...).ExitCode != 0 {
		q.warn("qa-run: WARNING: could not restore the head test files; run: git checkout HEAD -- %s", strings.Join(q.frozen, " "))
		return false
	}
	q.frozen = nil
	return true
}

// blockEnvironment replaces any partial results when the environment prevents
// a complete verdict, including a failed cleanup after green tests.
func (q *qaRun) blockEnvironment() int {
	q.restoreFrozen()
	orig := q.orig
	if !q.restoreHead() {
		return q.failRun("could not return to " + orig + " after the environment failure" + q.leftModified())
	}
	tail := strings.TrimRight(indentTail(q.readyOut, 30, true), "\n")
	q.keepRaw()
	q.verdict("BLOCKED environment", q.envFail)
	q.say("qa-run: verdict BLOCKED environment: %s", q.envFail)
	q.say("environment failure output (data):")
	q.say("%s", tail)
	q.result.Results = "BLOCKED environment: " + q.envFail + "\n" + tail + "\n"
	return ExitEnvironment
}

func (q *qaRun) blockRedTree(res GitResult) int {
	q.readyOut = res.Stderr
	q.envFail = fmt.Sprintf("build the fallback red tree %s exited %d", q.redLabel, res.ExitCode)
	return q.blockEnvironment()
}

// currentRef is the branch HEAD is on, or its SHA when detached.
func (q *qaRun) currentRef() string {
	if ref := q.gitText("symbolic-ref", "-q", "--short", "HEAD"); ref != "" {
		return ref
	}
	return q.gitText("rev-parse", "HEAD")
}

// prBranchHeld reports whether a worktree other than this checkout holds the
// PR's branch.
func (q *qaRun) prBranchHeld() bool {
	ref, err := q.do(q.ctx, "pr-head-ref", q.req.PR)
	name := strings.TrimRight(string(ref), "\n")
	if err != nil || name == "" || strings.HasPrefix(name, "-") {
		return false
	}
	path := ""
	for _, line := range strings.Split(q.gitText("worktree", "list", "--porcelain"), "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			path = p
		} else if b, ok := strings.CutPrefix(line, "branch refs/heads/"); ok && b == name && path != q.top {
			return true
		}
	}
	return false
}

// checkout puts the PR head in the checkout. When another worktree holds the PR
// branch it runs detached at the PR's head SHA instead.
func (q *qaRun) checkout() (int, bool) {
	_, err := q.do(q.ctx, "checkout-pr", q.req.PR)
	if err == nil {
		return 0, true
	}
	// A provider reports a held branch as git's text or as a bare exit status,
	// so the worktree list decides when the text is missing.
	if heldRe.MatchString(err.Error()) || q.prBranchHeld() {
		out, headErr := q.do(q.ctx, "pr-head", q.req.PR)
		sha := strings.TrimRight(string(out), "\n")
		if headErr == nil && shaRe.MatchString(sha) {
			if !q.gitOK("cat-file", "-e", sha+"^{commit}") {
				ref, refErr := q.do(q.ctx, "pr-head-ref", q.req.PR)
				if name := strings.TrimRight(string(ref), "\n"); refErr == nil && name != "" && !strings.HasPrefix(name, "-") {
					q.git("fetch", "-q", "origin", name)
				}
			}
			q.started = q.currentRef()
			if q.gitOK("checkout", "-q", "--detach", sha) {
				q.say("qa-run: PR #%s's branch is held by another worktree; running detached at %s", q.req.PR, short(sha))
				return 0, true
			}
			q.started = ""
		}
	}
	q.say("qa-run: checkout-pr %s failed: %s", q.req.PR, printableASCII(cutBytes(err.Error(), 200)))
	return q.failRun("could not check out the PR"), false
}

func (q *qaRun) unverifiable(prose int) {
	if prose == 0 {
		return
	}
	if q.cfg("qa.unverifiable") == "fail" {
		q.say("qa-run: unverifiable prose policy: fail (a prose criterion you cannot check is a FAIL)")
	} else {
		q.say("qa-run: unverifiable prose policy: note (report one you cannot check as `AC<n> prose unverified (<why>)`; it is not a FAIL)")
	}
}

func (q *qaRun) body(torn bool) int {
	pr := q.req.PR
	q.rawDir = filepath.Join(q.top, ".talos", "qa-run-"+pr)
	if q.safeRaw() {
		os.RemoveAll(q.rawDir)
	}
	q.initArtifacts()
	if q.TagWorktree != nil {
		_ = q.TagWorktree(q.ctx, q.issue)
	}

	// A conflicting PR gets no CI run: stop before anything waits on one.
	out, err := q.do(q.ctx, "pr-mergeable", pr)
	if exitOf(err) == 1 && strings.TrimRight(string(out), "\n") == "CONFLICTING" {
		q.say("qa-run: PR #%s is CONFLICTING with its base; nothing ran", pr)
		return q.failRun("PR conflicts with base; no CI run will be scheduled")
	} else if err != nil {
		q.say("qa-run: pr-mergeable did not answer for PR #%s (exit %d); nothing ran", pr, exitShown(err))
		return q.failRun("mergeability unverified")
	}
	if code, ok := q.checkout(); !ok {
		return code
	}
	head := q.gitText("rev-parse", "HEAD")
	if head == "" {
		return q.failRun("no HEAD after checkout")
	}
	q.result.Head = head

	// A spec QA cannot use is a fault of the spec, not a finding on the PR.
	if q.spec = q.SpecUsable(q.ctx, q.issue, nil, false); q.spec.Why != "" {
		return q.blockSpec(q.spec.Why)
	}
	table := q.spec.Table
	prose := table.Count(KindProse)
	if !q.spec.Tests.Found() {
		for _, c := range table.Criteria {
			v, line := VerdictHandChecks, c.ID+" prose hand-checked"
			if c.Kind == KindWalk {
				v, line = VerdictWalk, c.ID+" walk outstanding (browser evidence)"
			}
			q.say("%s", line)
			q.result.Report.Criteria = append(q.result.Report.Criteria, CriterionResult{c.ID, c.Kind, v, line})
		}
		q.unverifiable(prose)
		q.verdict("PASS", "prose only")
		q.say("qa-run: verdict PASS (prose only: %d criteria to hand-check; no tests to run)", prose)
		return ExitOK
	}

	// Paths must be tracked files at the PR head.
	regression := ParseRegressionLine(q.spec.Spec)
	if regression.Refused != "" {
		return q.blockSpec("Regression: line refused (" + regression.Refused + ")")
	}
	for _, p := range append(append([]string(nil), q.spec.Tests.Paths...), regression.Paths...) {
		if q.isDir(p) {
			return q.blockSpec("Tests: path is a directory: " + p)
		}
	}
	var present, stays, missing []string
	sortPresent := func(paths []string, into *[]string) {
		for _, p := range paths {
			if q.isFile(p) && q.exists(head, p) {
				*into = append(*into, p)
			} else {
				missing = append(missing, p)
			}
		}
	}
	sortPresent(q.spec.Tests.Paths, &present)
	sortPresent(regression.Paths, &stays)
	for _, p := range missing {
		q.say("qa-run: missing test file: %s", p)
	}

	q.loadTargeted()
	if len(q.entries) > 0 {
		from := q.ConfigPath
		if from == "" {
			from = "talos.pipeline.json"
		}
		if !filepath.IsAbs(from) {
			from = filepath.Join(q.top, from)
		}
		q.say("qa-run: targeted_commands from %s", from)
	}
	q.ready = q.cfgList("verify.ready")
	switch code, why := q.pickRunner(append(append([]string(nil), present...), stays...)); code {
	case ExitSpec:
		return q.blockSpec(why)
	case ExitNoRunner:
		q.say("qa-run: no tests/run-tests.sh and no test command in verify:")
		q.unverifiable(prose)
		q.verdict("FAIL", "no usable test runner")
		q.say("qa-run: verdict FAIL no usable test runner; hand-check the criteria and say so")
		return ExitNoRunner
	}
	label := q.runner
	if label == "" {
		label = "targeted"
	}
	if len(present) > 0 {
		q.setRed(head, q.req.Base) // the head run already needs its merge-base
	}
	// Every qa-run runs its tests. Nothing saved by an earlier run stands in for
	// them: files in the checkout's Git directory are writable by the PR code a
	// run executes, so they cannot prove anything (#1743 reuse withdrawn).
	if !torn {
		q.teardown()
	}

	// The head run, and once more when it fails: a test that then passes is flaky.
	q.outputs["head"], q.outputs["red"] = []byte{}, []byte{}
	headStatus, rerunStatus := 0, 0
	if len(present) > 0 {
		q.beginArtifacts()
		q.arm(head)
		q.outputs["head"], headStatus = q.runTests(present)
		if q.envFail != "" {
			return q.blockEnvironment()
		}
		q.collectArtifacts()
		if headStatus != 0 {
			q.outputs["rerun"], rerunStatus = q.runTests(present)
			if q.envFail != "" {
				return q.blockEnvironment()
			}
		}
	}
	// The Regression files run whole and apart: a pass there is no evidence for a
	// criterion, a failure fails the run.
	q.disarm()
	staysStatus := 0
	if len(stays) > 0 {
		q.outputs["regression"], staysStatus = q.runTests(stays)
		if q.envFail != "" {
			return q.blockEnvironment()
		}
	}
	if q.ctx.Err() != nil {
		return exitCancelled
	}

	fix, fixFiles, refused := "", []string(nil), ""
	if len(present) > 0 {
		fix, fixFiles, refused = q.redCorrection(head)
	}
	if refused != "" {
		return q.failRun(refused)
	}
	note, frozenFiles, frozenStatus, redOfFrozen, code, ok := q.redRun(present)
	if !ok {
		return code
	}
	// A baseline correction counts only once this run proved the red commit's own
	// files unusable; then the whole red proof and frozen run are taken again on
	// the corrected files. It never excuses a red commit whose tests ran.
	if fix != "" {
		if _, broken := q.frozenState(frozenFiles, frozenStatus, redOfFrozen); !broken {
			return q.failRun("baseline correction " + short(fix) + " refused: this run did not prove the red commit " + q.redLabel + " unusable")
		}
		q.redFix, q.redFixFiles = fix, map[string]bool{}
		for _, f := range fixFiles {
			q.redFixFiles[f] = true
		}
		q.outputs["red"] = []byte{}
		delete(q.outputs, "frozen")
		var again string
		if again, frozenFiles, frozenStatus, redOfFrozen, code, ok = q.redRun(present); !ok {
			return code
		}
		note = strings.TrimPrefix(again+"; ", "; ") + "red commit " + q.redLabel + " unusable (" + brokenWhy + "); baseline corrected by " + short(fix)
	}
	return q.judge(judgement{
		present: present, missing: missing, label: label, note: note, frozenFiles: frozenFiles, redOfFrozen: redOfFrozen,
		head: headStatus, rerun: rerunStatus, regression: staysStatus, frozen: frozenStatus,
	})
}

// fixFiles are the files the baseline correction replaces, sorted.
func (q *qaRun) fixFiles() []string {
	files := slices.Collect(maps.Keys(q.redFixFiles))
	slices.Sort(files)
	return files
}

// frozenState reads a failed frozen run: unfinished when it may hide a
// criterion, and broken when, besides, the red commit's own files gave no
// result at the red commit either (an error line, or neither a failed case nor
// any criterion's result): no assertion ran anywhere, so the baseline itself is
// unusable and no change of the head code makes it judge (#1761). A frozen run
// that errors at the head after its files ran at the red commit is not broken:
// the head stopped meeting the red tests, which is the developer's.
func (q *qaRun) frozenState(files []string, frozenStatus int, redOfFrozen []byte) (unfinished, broken bool) {
	if len(files) == 0 || frozenStatus == 0 {
		return false, false
	}
	var source []string
	for _, p := range files {
		source = append(source, codeLines(q.git("show", q.redRev(p)+":"+p).Stdout)...)
	}
	run := frozenRun{table: q.spec.Table, head: q.outputs["head"], frozen: q.outputs["frozen"], red: redOfFrozen, source: source}
	if !run.unfinished() {
		return false, false
	}
	return true, baselineBroken(q.spec.Table, redOfFrozen)
}

// baselineBroken is true when a red run holds no assertion evidence at all:
// neither a failed case nor a pass or fail result for any test criterion. Real
// evidence always wins over errors: a run where one fixture errors while another
// case fails its assertion, or a criterion reports, is a working baseline, and
// no correction may replace it. An empty output is no proof of anything, so it
// is not broken either.
func baselineBroken(table Table, red []byte) bool {
	if len(bytes.TrimSpace(red)) == 0 || failedCases(red) != "" {
		return false
	}
	for _, st := range MapOutput(red, table.TestIDs()) {
		if st.State == StatePass || st.State == StateFail {
			return false
		}
	}
	return true
}

func (q *qaRun) dirty() bool {
	res := q.git("status", "--porcelain", "--untracked-files=no")
	return res.ExitCode != 0 || len(bytes.TrimSpace(res.Stdout)) > 0
}

// redRun takes the red proof, then runs the red commit's version of each test
// file the PR changed since against the head code (the frozen run). ok is false
// when the run is over, with its exit status.
func (q *qaRun) redRun(present []string) (note string, changed []string, frozenStatus int, redOfFrozen []byte, code int, ok bool) {
	switch {
	case len(present) == 0:
		return "no test file to run; red proof skipped", nil, 0, nil, 0, true
	case q.red == "":
		return q.redWhy + "; red proof skipped", nil, 0, nil, 0, true
	case q.dirty():
		q.red = ""
		return "the head run left tracked files modified; red proof skipped", nil, 0, nil, 0, true
	case q.redWhy != "":
		note = q.redWhy + "; red proof from " + q.redLabel
	}
	stop := func(code int) (string, []string, int, []byte, int, bool) { return "", nil, 0, nil, code, false }
	var atRed, unchanged []string
	for _, p := range present {
		if q.exists(q.redRev(p), p) {
			atRed = append(atRed, p)
		}
	}
	if len(atRed) == 0 {
		return "no test file exists at the red commit " + q.redLabel + "; red proof skipped", nil, 0, nil, 0, true
	}
	orig := q.currentRef()
	for _, p := range atRed {
		// The fallback tree holds the head's own tests: nothing to freeze.
		if q.redTests != "" || q.gitOK("diff", "--quiet", q.redRev(p), "HEAD", "--", p) {
			unchanged = append(unchanged, p)
		} else {
			changed = append(changed, p)
		}
	}
	if res := q.git("checkout", "-q", "--detach", q.red); res.ExitCode != 0 {
		if q.redTests != "" {
			return stop(q.blockRedTree(res))
		}
		return "could not check out the red commit " + q.redLabel + "; red proof skipped", nil, 0, nil, 0, true
	}
	q.orig = orig
	if res := q.overlay(); res.ExitCode != 0 {
		return stop(q.blockRedTree(res))
	}
	if q.redFix != "" {
		if res := q.git(append([]string{"--literal-pathspecs", "checkout", "-q", q.redFix, "--"}, q.fixFiles()...)...); res.ExitCode != 0 {
			if !q.restoreHead() {
				return stop(q.failRun("could not return to " + orig + " after the baseline correction" + q.leftModified()))
			}
			return stop(q.failRun("could not apply the baseline correction " + short(q.redFix)))
		}
	}
	at := q.redTests
	if at == "" {
		at = q.red
	}
	q.arm(at)
	if len(unchanged) > 0 {
		q.outputs["red"], _ = q.runTests(unchanged)
	}
	if q.envFail == "" && len(changed) > 0 {
		redOfFrozen, _ = q.runTests(changed)
		q.outputs["red"] = append(q.outputs["red"], redOfFrozen...)
	}
	q.disarm()
	if q.envFail != "" {
		return stop(q.blockEnvironment())
	}
	if !q.restoreHead() {
		return stop(q.failRun("could not return to " + orig + " after the red run" + q.leftModified()))
	}
	if len(changed) == 0 {
		return note, nil, 0, nil, 0, true
	}
	q.outputs["frozen"] = []byte{}
	q.frozen = append([]string(nil), changed...)
	swapped := true
	for _, rev := range []string{q.red, q.redFix} {
		var files []string
		for _, p := range changed {
			if rev != "" && q.redRev(p) == rev {
				files = append(files, p)
			}
		}
		if len(files) > 0 {
			swapped = swapped && q.gitOK(append([]string{"checkout", "-q", rev, "--"}, files...)...)
		}
	}
	if swapped {
		for _, p := range changed {
			q.rebaseFrozen(p)
		}
		q.arm(q.red)
		q.outputs["frozen"], frozenStatus = q.runTests(changed)
		q.disarm()
		if q.envFail != "" {
			return stop(q.blockEnvironment())
		}
	}
	q.restoreFrozen()
	if q.dirty() {
		return stop(q.failRun("could not restore the head test files after the frozen run"))
	}
	if !swapped {
		return stop(q.failRun("could not check out the red commit's test files for the frozen run"))
	}
	return note, changed, frozenStatus, redOfFrozen, 0, true
}

// rebaseFrozen brings the base branch's own changes to a test file into the
// red commit's copy already checked out for the frozen run: a three-way merge
// of the red commit's parent text (where the red copy forked from the base),
// the red copy and the merge-base's text (the base the head has absorbed).
// Without it a shared setup the base changed after the red commit fails the red
// copy at the head and the criterion reads as weakened. Only drift the head
// already holds comes in, so a branch behind the base gains nothing it lacks,
// and the criterion's own test stays as the red commit wrote it, so a loosening
// still shows. A file the merge cannot settle is left as the red commit wrote it.
func (q *qaRun) rebaseFrozen(path string) {
	// The base is the red commit's own parent, never a correction's parent
	// (redRev): that one already holds the red commit's tests.
	rev := q.red
	if q.mergeBase == "" || q.redTests != "" || rev == "" || !q.exists(q.mergeBase, path) || !q.exists(rev+"^", path) {
		return
	}
	ours, err := os.ReadFile(filepath.Join(q.top, path))
	if err != nil {
		return
	}
	base := q.git("show", rev+"^:"+path).Stdout
	theirs := q.git("show", q.mergeBase+":"+path).Stdout
	if bytes.Equal(base, theirs) {
		return
	}
	dir, err := os.MkdirTemp(q.TempDir, "talos-drift.")
	if err != nil || dir == "" {
		return
	}
	defer os.RemoveAll(dir)
	files := []struct {
		name string
		text []byte
	}{{"ours", ours}, {"base", base}, {"theirs", theirs}}
	args := []string{"merge-file", "-p"}
	for _, f := range files {
		file := filepath.Join(dir, f.name)
		if os.WriteFile(file, f.text, 0o600) != nil {
			return
		}
		args = append(args, file)
	}
	if res := q.git(args...); res.ExitCode == 0 {
		_ = os.WriteFile(filepath.Join(q.top, path), res.Stdout, 0o644)
	}
}

// judgement is everything the runs left to judge.
type judgement struct {
	present, missing                []string
	label, note                     string
	frozenFiles                     []string
	redOfFrozen                     []byte
	head, rerun, regression, frozen int // exit statuses
}

func (q *qaRun) judge(in judgement) int {
	orNone := func(s string) string {
		if s == "" {
			return "none"
		}
		return s
	}
	head, table := q.result.Head, q.spec.Table
	q.result.RedLabel = q.redLabel
	q.say("qa-run: issue #%s PR #%s head %s red %s runner %s tests %s", q.issue, q.req.PR, short(head),
		orNone(q.redLabel), in.label, orNone(strings.Join(in.present, " ")))
	if in.note != "" {
		q.say("note: %s", in.note)
	}
	for _, p := range in.frozenFiles {
		q.say("note: frozen run: %s differs from red commit %s", p, q.redLabel)
	}
	redSHA := q.redLabel
	if redSHA == "" {
		redSHA = short(head)
	}
	rerun, reran := q.outputs["rerun"]
	report, err := BuildReport(ReportInput{
		Spec: q.spec.Spec, Red: q.outputs["red"], Head: q.outputs["head"], RedSHA: redSHA,
		Frozen: q.outputs["frozen"], HasFrozen: len(in.frozenFiles) > 0,
		Rerun: rerun, HasRerun: reran, AckChanged: q.req.AckChanged,
	})
	if err != nil {
		q.warn("pipeline-criteria: %v", err)
		report.Failed = true
	}
	q.result.Report, q.result.Results = report, report.Lines()
	q.out.WriteString(report.Lines())

	fails, flaky := 0, 0
	weakened, weakenedFail := false, false
	for _, line := range textLines(report.Lines()) {
		if failLineRe.MatchString(line) {
			fails++
		}
		if flakyLineRe.MatchString(line) {
			flaky++
		}
		weakened = weakened || strings.Contains(line, "weakened")
		weakenedFail = weakenedFail || weakLineRe.MatchString(line)
	}
	excerpt := func(title, name string) {
		if text := failExcerpt(q.outputs[name]); text != "" {
			q.say("%s (test output, data):", title)
			q.out.WriteString(text)
		}
	}
	if fails > 0 || in.head != 0 || len(in.missing) > 0 {
		excerpt("head run failures", "head")
	}
	if in.regression != 0 {
		excerpt("regression run failures", "regression")
	}
	if len(in.frozenFiles) > 0 && weakened {
		excerpt("frozen run failures", "frozen") // also when QA's reason lets it pass
	}

	var why []string
	if fails > 0 {
		text := fmt.Sprintf("%d test criteria FAIL", fails)
		if flaky > 0 {
			text += fmt.Sprintf(" (%d flaky)", flaky)
		}
		why = append(why, text)
	}
	// A failed frozen run fails QA only when it may hide a criterion; otherwise
	// only older cases failed, which are named, not judged.
	if len(in.frozenFiles) > 0 && in.frozen != 0 && !weakenedFail {
		cases := failedCases(q.outputs["frozen"])
		unfinished, broken := q.frozenState(in.frozenFiles, in.frozen, in.redOfFrozen)
		if broken {
			// The baseline cannot judge: a fix round that only changes the head
			// gets the same answer. Its own result line lets the driver stop
			// the repeat (#1761).
			label := "red-unusable red@" + q.redLabel
			if q.redFix != "" {
				label += " corrected@" + short(q.redFix)
			}
			q.result.Results += label + "\n"
			why = append(why, "red commit "+q.redLabel+" unusable ("+brokenWhy+")")
			if q.redFix == "" {
				q.say("note: to correct it without rewriting history, add a tests-only commit that fixes only the red commit's test files, with the trailer %s: %s", RedCorrectionTrailer, q.red)
			}
		} else if unfinished {
			why = append(why, fmt.Sprintf("frozen run exited %d", in.frozen))
			if cases != "" {
				q.say("incomplete frozen run: failed cases (test output, data):\n%s", cases)
			}
		} else if !weakened {
			q.say("note: frozen run: exited %d with every criterion passing; older cases that failed (test output, data):\n%s", in.frozen, cases)
		}
	}
	if len(in.missing) > 0 {
		why = append(why, fmt.Sprintf("%d test file(s) missing", len(in.missing)))
	}
	if in.head != 0 && len(in.present) > 0 && !(flaky > 0 && in.rerun == 0) {
		why = append(why, fmt.Sprintf("head run exited %d", in.head))
	}
	if in.regression != 0 {
		why = append(why, fmt.Sprintf("regression run exited %d", in.regression))
	}
	if report.Failed && len(why) == 0 {
		why = append(why, "report failed")
	}
	if len(why) > 0 {
		return q.failRun(strings.Join(why, "; "))
	}
	if q.ctx.Err() != nil {
		return exitCancelled
	}

	suffix := ""
	if e2e := q.cfg("verify.e2e"); e2e != "" && len(in.present) > 0 {
		q.beginArtifacts()
		res := q.exec(CommandE2E, "bash", "-c", e2e)
		if res.ExitCode > 0 && q.ctx.Err() == nil && busyE2ETeardown(res.Output) {
			// Replay only the configured lane, including its own cleanup. Never
			// derive a command or Docker resource name from project output.
			q.say("qa-run: e2e Docker teardown busy after green tests; retrying verify.e2e once")
			q.beginArtifacts()
			res = q.exec(CommandE2E, "bash", "-c", e2e)
			if res.ExitCode > 0 && busyE2ETeardown(res.Output) {
				q.readyOut = res.Output
				q.envFail = "e2e Docker teardown: Resource is still in use after one retry"
				return q.blockEnvironment()
			}
		}
		q.collectArtifacts()
		if res.ExitCode != 0 {
			q.say("e2e failure output (data):")
			q.out.WriteString(indentTail(res.Output, 24, false))
			return q.failRun(fmt.Sprintf("e2e exited %d", res.ExitCode))
		}
		q.say("qa-run: e2e ok")
		suffix = " e2e ok"
	}
	q.attach()
	if q.art.refuse != "" {
		return q.failRun("work video not attached (" + q.art.refuse + ")")
	}
	if q.ctx.Err() != nil {
		return exitCancelled
	}
	q.unverifiable(table.Count(KindProse))
	same := ""
	if n := table.Count(KindSame); n > 0 {
		same = fmt.Sprintf(" %d same,", n)
	}
	q.verdict("PASS", "")
	q.say("qa-run: verdict PASS (%d test criteria green,%s %d prose to hand-check)%s",
		table.Count(KindTest), same, table.Count(KindProse), suffix)
	return ExitOK
}

var (
	e2ePassed  = regexp.MustCompile(`^[1-9][0-9]* passed(?: \([0-9.hms ]+\))?(?:, no runtime errors)?$`)
	e2eBusy    = regexp.MustCompile(`^(?:Network|Volume)\s+[a-zA-Z0-9_.-]+\s+Resource is still in use$`)
	e2eCleanup = regexp.MustCompile(`^(?:Container|Network|Volume)\s+[a-zA-Z0-9_.-]+\s+(?:Stopping|Stopped|Removing|Removed)$`)
	e2eRed     = regexp.MustCompile(`(?i)\b(?:fail(?:s|ed|ing|ures?)?|[a-z]*errors?|flaky|timed out|interrupted|panic|fatal|not ok)\b|[✘×✗]`)
)

// busyE2ETeardown requires a positive summary before the Compose diagnostic.
// A failing spec anywhere in the lane vetoes retry, even across shards.
func busyE2ETeardown(output []byte) bool {
	green, busy := false, false
	for len(output) > 0 {
		var line []byte
		line, output, _ = bytes.Cut(output, []byte("\n"))
		line = bytes.TrimSpace(line)
		switch {
		case e2ePassed.Match(line):
			green, busy = true, false
		case e2eBusy.Match(line):
			if !green {
				return false
			}
			busy = true
		case bytes.EqualFold(bytes.TrimSuffix(line, []byte(".")), []byte("no runtime errors")):
			continue
		case e2eRed.Match(line):
			return false
		case green && len(line) != 0 && !e2eCleanup.Match(line):
			// An unrelated step after the tests could be the non-zero exit.
			return false
		}
	}
	return busy
}

// ── Evidence files ───────────────────────────────────────────────────────────

// artifact is one collected file: its flat name and its folder under the
// artifacts directory.
type artifact struct{ name, group string }

// artifacts are the screenshots and videos the repo's own e2e run wrote.
type artifacts struct {
	on, ran, done bool
	dir           string // repo-relative
	include       []*regexp.Regexp
	maxFiles      int
	maxMB         int
	since         time.Time
	files         []artifact
	store         string // the scratch folder that holds the copies

	walk         bool
	walkRan      bool
	walkSpecs    []*regexp.Regexp
	walkUI       []*regexp.Regexp
	walkMB       int
	requireVideo bool
	refuse       string // why a required video turns a PASS into a FAIL
}

func globs(patterns []string) []*regexp.Regexp {
	var out []*regexp.Regexp
	for _, p := range patterns {
		if re := globRegexp(p); re != nil {
			out = append(out, re)
		}
	}
	return out
}

func anyMatch(res []*regexp.Regexp, s string) bool {
	for _, re := range res {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

// nameGlob is a file-name glob with *, ? and [...] sets, as Python's fnmatch.
func nameGlob(pattern string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString(`^(?s:`)
	for i := 0; i < len(pattern); {
		switch pattern[i] {
		case '*':
			b.WriteString(".*")
			i++
		case '?':
			b.WriteString(".")
			i++
		case '[':
			k := i + 1
			if k < len(pattern) && pattern[k] == '!' {
				k++
			}
			if k < len(pattern) && pattern[k] == ']' {
				k++
			}
			end := -1
			if k <= len(pattern) {
				end = strings.IndexByte(pattern[k:], ']')
			}
			if end < 0 {
				b.WriteString(`\[`)
				i++
				continue
			}
			set := strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`).Replace(pattern[i+1 : k+end])
			if strings.HasPrefix(set, "!") {
				set = "^" + set[1:]
			} else if strings.HasPrefix(set, "^") {
				set = `\` + set
			}
			b.WriteString("[" + set + "]")
			i = k + end + 1
		default:
			_, n := utf8.DecodeRuneInString(pattern[i:])
			b.WriteString(regexp.QuoteMeta(pattern[i : i+n]))
			i += n
		}
	}
	b.WriteString(`)$`)
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil
	}
	return re
}

func (q *qaRun) initArtifacts() {
	a := &q.art
	if specs := q.cfgList("verify.walk.specs"); len(specs) > 0 {
		a.walk = true
		a.walkSpecs, a.walkUI = globs(specs), globs(q.cfgList("verify.walk.ui_paths"))
		a.walkMB = q.positive("verify.walk.max_mb", 50)
		a.requireVideo = q.cfg("verify.walk.require_video") == "true"
	}
	dir := q.cfg("verify.e2e_artifacts.dir")
	if dir == "" {
		return
	}
	for _, g := range q.cfgList("verify.e2e_artifacts.include") {
		if re := nameGlob(g); re != nil {
			a.include = append(a.include, re)
		}
	}
	if len(a.include) == 0 {
		return
	}
	dir = strings.TrimSuffix(dir, "/")
	rooted := "/" + dir + "/"
	control := strings.IndexFunc(dir, func(r rune) bool { return r < ' ' || r == 0x7f }) >= 0
	if strings.HasPrefix(rooted, "//") || strings.Contains(rooted, "/../") || strings.Contains(rooted, "/./") || control {
		q.say("qa-run: e2e artifacts ignored: dir must be a repo-relative path without .. (got '%s')", dir)
		return
	}
	a.dir = dir
	a.maxFiles = q.positive("verify.e2e_artifacts.max_files", 12)
	a.maxMB = q.positive("verify.e2e_artifacts.max_mb", 25)
	a.store = filepath.Join(q.scratch, "art")
	a.on = true
}

// beginArtifacts stamps the moment a file must not be older than to belong to
// the next run. The stamp is a new file's own time, so both clocks are the disk's.
func (q *qaRun) beginArtifacts() {
	q.art.walkRan = true
	if !q.art.on {
		return
	}
	stamp := filepath.Join(q.scratch, "art.stamp")
	q.art.since = time.Now()
	os.Remove(stamp)
	if os.WriteFile(stamp, nil, 0o600) == nil {
		if info, err := os.Stat(stamp); err == nil {
			q.art.since = info.ModTime()
		}
	}
}

var unsafeNameRe = regexp.MustCompile(`[^A-Za-z0-9_.-]`)

// collectArtifacts copies the run's matching files out of the checkout, before a
// later run can empty the folder. A run that wrote none keeps the earlier ones.
// Links, and a folder outside the checkout, are skipped.
func (q *qaRun) collectArtifacts() {
	a := &q.art
	if !a.on {
		return
	}
	a.ran = true
	base, err := filepath.EvalSymlinks(q.top)
	if err != nil {
		return
	}
	root, err := filepath.EvalSymlinks(filepath.Join(base, a.dir))
	if err != nil || !strings.HasPrefix(root, base+string(filepath.Separator)) {
		return
	}
	var found []string
	walkErr := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // an unreadable folder holds no evidence
		}
		if !d.Type().IsRegular() || !anyMatch(a.include, d.Name()) {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.ModTime().Before(a.since) {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err == nil {
			found = append(found, rel)
		}
		return nil
	})
	if walkErr != nil || len(found) == 0 {
		return
	}
	sort.Strings(found)
	fresh := a.store + ".new"
	os.RemoveAll(fresh)
	if os.MkdirAll(fresh, 0o700) != nil {
		return
	}
	used := map[string]bool{}
	var files []artifact
	for _, rel := range found {
		name := strings.TrimLeft(unsafeNameRe.ReplaceAllString(rel, "-"), ".-")
		if name == "" {
			name = "file"
		}
		stem, ext := splitExt(name)
		for k := 2; used[strings.ToLower(name)]; k++ {
			name = fmt.Sprintf("%s-%d%s", stem, k, ext)
		}
		used[strings.ToLower(name)] = true
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil || os.WriteFile(filepath.Join(fresh, name), data, 0o600) != nil {
			os.RemoveAll(fresh)
			return
		}
		group := dirName(rel)
		if group == "" {
			group = name
		}
		files = append(files, artifact{name, group})
	}
	os.RemoveAll(a.store)
	if os.Rename(fresh, a.store) == nil {
		a.files = files
	} else {
		a.files = nil
	}
}

// underCap keeps the files that fit in megabytes, in order, as full paths.
func (a *artifacts) underCap(names []string, megabytes int) (keep []string, skipped int) {
	limit, total := int64(megabytes)*1024*1024, int64(0)
	for _, n := range names {
		path := filepath.Join(a.store, n)
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		if total+info.Size() > limit {
			skipped++
			continue
		}
		total += info.Size()
		keep = append(keep, path)
	}
	return keep, skipped
}

// attach posts the evidence once, ahead of the verdict line. No outcome of it
// changes the verdict, but for a required video.
func (q *qaRun) attach() {
	a := &q.art
	if a.done {
		return
	}
	if a.walk {
		if a.walkRan {
			a.done = true
			q.attachWalk()
		}
		return
	}
	if !a.on || !a.ran {
		return
	}
	a.done = true
	if len(a.files) == 0 {
		q.say("qa-run: e2e artifacts none found in %s", a.dir)
		return
	}
	var names []string
	for _, f := range a.files {
		names = append(names, f.name)
	}
	if len(names) > a.maxFiles {
		q.say("qa-run: e2e artifacts kept the first %d of %d files (max_files %d)", a.maxFiles, len(names), a.maxFiles)
		names = names[:a.maxFiles]
	}
	keep, skipped := a.underCap(names, a.maxMB)
	if skipped > 0 {
		q.say("qa-run: e2e artifacts skipped %d file(s) over the %d MB total (max_mb)", skipped, a.maxMB)
	}
	if len(keep) == 0 {
		return
	}
	if code := q.post(keep); code != 0 {
		q.say("qa-run: e2e artifacts upload failed (exit %d)", code)
	}
}

// post uploads evidence for exactly the commit that was tested, and only as the
// QA stage of this PR. It gives the exit status.
func (q *qaRun) post(files []string) int {
	head, stage := q.result.Head, q.Stage
	why := ""
	switch {
	case stage.Role != "" && stage.Role != "qa" || stage.PR != "" && stage.PR != q.req.PR:
		why = "this stage was not dispatched as qa on PR #" + q.req.PR
	case !shaRe.MatchString(head) || stage.HeadSHA != "" && stage.HeadSHA != head:
		why = "the tested commit is not the dispatched head"
	}
	if why == "" && q.Attach == nil {
		live, err := q.do(q.ctx, "pr-head", q.req.PR)
		if err != nil || strings.TrimRight(string(live), "\n") != head {
			why = "the head is no longer " + head
		}
	}
	if why != "" {
		q.warn("pipeline-criteria: attach-files: PR #%s: %s; nothing uploaded or posted, dispatch QA again", q.req.PR, why)
		return 1
	}
	var err error
	if q.Attach != nil {
		err = q.Attach(q.ctx, q.req.PR, head, files)
	} else {
		_, err = q.do(q.ctx, "attach-files", append([]string{q.req.PR}, files...)...)
	}
	return exitShown(err)
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	return strings.Trim(slugRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

// specSlugs are the ways a runner may name a recording of the spec: its path
// without extension, and each tail of it.
func specSlugs(path string) []string {
	parts := strings.Split(path, "/")
	last := len(parts) - 1
	parts[last], _, _ = strings.Cut(parts[last], ".")
	if slug(parts[last]) == "" {
		return nil
	}
	var kept []string
	for _, p := range parts {
		if s := slug(p); s != "" {
			kept = append(kept, s)
		}
	}
	var out []string
	for k := range kept {
		out = append(out, strings.Join(kept[k:], "-"))
	}
	return out
}

func hasExt(name string, exts ...string) bool {
	for _, e := range exts {
		if strings.HasSuffix(strings.ToLower(name), e) {
			return true
		}
	}
	return false
}

func isVideo(name string) bool { return hasExt(name, ".webm", ".mp4") }

func nulList(res GitResult) []string {
	var out []string
	if res.ExitCode == 0 {
		for _, s := range strings.Split(string(res.Stdout), "\x00") {
			if s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

// attachWalk attaches only the recordings of the e2e specs the PR adds or
// touches: every video, and the last picture of each folder.
func (q *qaRun) attachWalk() {
	a := &q.art
	if !a.on {
		q.say("qa-run: work video not attached (verify.e2e_artifacts.dir and include are not set)")
		return
	}
	q.setMergeBase("HEAD", "")
	touched, specs := map[string]bool{}, map[string]bool{}
	var changed []string
	if q.mergeBase != "" {
		since := q.mergeBase + "..HEAD"
		changed = nulList(q.git("diff", "--name-only", "-z", since))
		for _, p := range nulList(q.git("diff", "--name-only", "--diff-filter=AMR", "-z", since)) {
			if anyMatch(a.walkSpecs, p) {
				touched[p], specs[p] = true, true
			}
		}
	}
	for _, p := range nulList(q.git("ls-files", "-z")) {
		if anyMatch(a.walkSpecs, p) {
			specs[p] = true
		}
	}
	var owned []artifact
	last := map[string]string{} // the last picture of each folder
	for _, f := range a.files {
		name, best, mine := slug(f.name), 0, false
		for p := range specs {
			for _, s := range specSlugs(p) {
				if !strings.HasPrefix(name, s+"-") || len(s) < best {
					continue
				}
				if len(s) > best {
					best, mine = len(s), false
				}
				mine = mine || touched[p]
			}
		}
		if mine {
			owned = append(owned, f)
			if hasExt(f.name, ".png", ".jpg", ".jpeg") {
				last[f.group] = f.name
			}
		}
	}
	var chosen []string
	videoChosen := false
	for _, f := range owned {
		if isVideo(f.name) || last[f.group] == f.name {
			chosen = append(chosen, f.name)
			videoChosen = videoChosen || isVideo(f.name)
		}
	}
	keep, skipped := a.underCap(chosen, a.walkMB)
	overCap := fmt.Sprintf("over the %d MB cap", a.walkMB)
	const noRecording = "no recording found for the touched spec(s)"
	why := ""
	switch {
	case len(touched) == 0:
		why = "no e2e spec touched by the PR"
	case len(chosen) == 0:
		why = noRecording
	case len(keep) == 0:
		why = overCap
	}
	if why != "" {
		q.say("qa-run: work video not attached (%s)", why)
	} else {
		if code := q.post(keep); code != 0 {
			q.say("qa-run: work video not attached (upload failed (exit %d))", code)
			return
		}
		q.say("qa-run: work video attached (%d file(s))", len(keep))
		if skipped > 0 {
			q.say("qa-run: work video skipped %d file(s) over the %d MB cap", skipped, a.walkMB)
		}
		videoKept := false
		for _, k := range keep {
			videoKept = videoKept || isVideo(k)
		}
		if !videoKept && videoChosen {
			why = overCap
		} else if !videoKept {
			why = noRecording
		}
	}
	ui := len(a.walkUI) == 0
	for _, p := range changed {
		ui = ui || anyMatch(a.walkUI, p)
	}
	if a.requireVideo && ui {
		a.refuse = why
	}
}

// ── placement ────────────────────────────────────────────────────────────────

// Placement is placement's answer.
type Placement struct {
	Transcript
	SpecFault string   // why the spec cannot be used, "" for none
	Missing   []string // the ids no Tests: file labels on a line of the branch
}

// Placement answers whether every (test) and (same) id is a case the branch
// added to a file on the Tests: line. Text only; no test runs.
func (e *Engine) Placement(ctx context.Context, issue string) Placement {
	if !validNumber(issue) {
		return Placement{Transcript: usageTranscript("placement: the issue must be a number")}
	}
	j := &job{Engine: e, ctx: ctx, verb: "placement", issue: issue}
	j.spec = j.SpecUsable(ctx, issue, nil, false)
	if ctx.Err() != nil {
		return Placement{Transcript: j.cancelled()}
	}
	if j.spec.Why != "" {
		j.say("placement: BLOCKED spec: %s", j.spec.Why)
		return Placement{Transcript: j.transcript(ExitSpec), SpecFault: j.spec.Why}
	}
	j.top = j.dir()
	if top := j.gitText("rev-parse", "--show-toplevel"); top != "" {
		j.top = top
	}
	j.setMergeBase("HEAD", "")
	rev := ""
	if j.mergeBase != "" {
		rev = "HEAD"
	}
	labelled := map[string]bool{}
	for _, p := range j.spec.Tests.Paths {
		if j.isFile(p) {
			for _, id := range j.scopeIDs(j.mergeBase, p, rev) {
				labelled[id] = true
			}
		}
	}
	if ctx.Err() != nil {
		return Placement{Transcript: j.cancelled()}
	}
	var out Placement
	for _, id := range j.spec.Table.TestIDs() {
		if !labelled[id] {
			out.Missing = append(out.Missing, id)
			j.say("%s not-in-tests-files", id)
		}
	}
	code := ExitOK
	if n := len(out.Missing); n > 0 {
		j.say("placement: GAP %d", n)
		code = ExitFail
	} else {
		j.say("placement: ok")
	}
	out.Transcript = j.transcript(code)
	return out
}

// ── label-check ──────────────────────────────────────────────────────────────

// LabelCheck is label-check's answer.
type LabelCheck struct {
	Transcript
	Missing, Failed []string
}

// LabelCheck runs the Tests: files once at HEAD, as qa-run's head run does, and
// answers whether the output holds a result for every (test) and (same) id.
func (e *Engine) LabelCheck(ctx context.Context, issue string) LabelCheck {
	if !validNumber(issue) {
		return LabelCheck{Transcript: usageTranscript("label-check: the issue must be a number")}
	}
	j := &job{Engine: e, ctx: ctx, verb: "label-check", issue: issue}
	var out LabelCheck
	code := j.labelCheck(&out)
	if ctx.Err() != nil {
		return LabelCheck{Transcript: j.cancelled()}
	}
	out.Transcript = j.transcript(code)
	return out
}

func (j *job) tail(output []byte) {
	j.say("test output (data):")
	j.out.WriteString(indentTail(output, 30, true))
}

func (j *job) labelCheck(out *LabelCheck) int {
	if !j.enter() {
		return ExitFail
	}
	release, ok := j.admit()
	if !ok {
		return ExitNoSlot
	}
	defer release()
	j.setBase("")
	if j.spec = j.SpecUsable(j.ctx, j.issue, nil, false); j.spec.Why != "" {
		j.say("label-check: BLOCKED spec: %s", j.spec.Why)
		return ExitSpec
	}
	if len(j.spec.Table.TestIDs()) == 0 {
		j.say("label-check: skipped no (test) or (same) criteria")
		return ExitOK
	}
	// QA judges the commit: a file that is not in it would prove nothing.
	var present []string
	bad := 0
	for _, p := range j.spec.Tests.Paths {
		switch {
		case j.isDir(p):
			j.say("label-check: BLOCKED spec: Tests: path is a directory: %s", p)
			return ExitSpec
		case !j.isFile(p) || !j.exists("HEAD", p):
			j.say("label-check: missing at HEAD: %s", p)
			bad++
		case !j.gitOK("--literal-pathspecs", "diff", "--quiet", "HEAD", "--", p):
			j.say("label-check: uncommitted changes: %s", p)
			bad++
		default:
			present = append(present, p)
		}
	}
	if bad > 0 {
		j.say("label-check: FAIL %d test file(s) missing or uncommitted; nothing ran", bad)
		return ExitFail
	}
	j.loadTargeted()
	j.ready = j.cfgList("verify.ready")
	switch code, why := j.pickRunner(present); code {
	case ExitSpec:
		j.say("label-check: BLOCKED spec: %s", why)
		return code
	case ExitNoRunner:
		j.say("label-check: no tests/run-tests.sh and no test command in verify:")
		return code
	}
	j.setMergeBase("HEAD", "")
	j.arm("HEAD")
	output, status := j.runTests(present)
	j.disarm()
	if j.envFail != "" {
		j.say("label-check: BLOCKED environment: %s", j.envFail)
		j.tail(j.readyOut)
		return ExitEnvironment
	}
	for _, s := range MapOutput(output, j.spec.Table.TestIDs()) {
		switch s.State {
		case StatePass:
		case StateMissing:
			j.say("missing-label %s", s.ID)
			out.Missing = append(out.Missing, s.ID)
		default:
			j.say("failed %s", s.ID)
			out.Failed = append(out.Failed, s.ID)
		}
	}
	if len(out.Missing) > 0 {
		for _, p := range present {
			if entry := j.pick(p); entry != nil && entry.pass != "" {
				j.say("label-check: %s: a passing line must match %s ({n} is the criterion number)", p, entry.pass)
			} else {
				j.say("label-check: %s: a passing line must start with: ok  AC<n>", p)
			}
		}
	}
	if status != 0 {
		j.tail(output)
	}
	if n := len(out.Missing); n > 0 {
		j.say("label-check: GAP %d", n)
		return ExitFail
	}
	if len(out.Failed) > 0 || status != 0 {
		j.say("label-check: FAIL %d criteria failed, run exited %d", len(out.Failed), status)
		return ExitFail
	}
	j.say("label-check: ok")
	return ExitOK
}

// ── red-check ────────────────────────────────────────────────────────────────

// Collision is an id the branch labels in two or more Tests: files.
type Collision struct {
	ID    string
	Files []string
}

// RedCheck is red-check's answer.
type RedCheck struct {
	Transcript
	Head       string
	RedLabel   string
	Mismatches []KindMismatch
	Collisions []Collision
	SpecFault  string // why the spec cannot be used, "" for none
}

// RedAction is what the driver does with a red-check result.
type RedAction string

// The answers of RedCheck.Action.
const (
	RedContinue  RedAction = "continue"     // nothing found, or no runner to ask
	RedRevise    RedAction = "revise-spec"  // flip the kinds, post the spec, ask spec-usable again
	RedSpecFault RedAction = "spec-fault"   // stop: the spec cannot be used
	RedCollision RedAction = "id-collision" // stop: one id in two test files
	RedNoSlot    RedAction = "wait"         // still owed: no verify slot, or cancelled
	RedFault     RedAction = "relay"        // red-check's own fault, which blocks nothing
)

// Action is the driver's next step.
func (r RedCheck) Action() RedAction {
	switch r.ExitCode {
	case ExitOK:
		return RedContinue
	case ExitNoSlot, exitCancelled:
		return RedNoSlot
	case ExitSpec:
		if r.SpecFault != "" {
			return RedSpecFault
		}
		return RedCollision
	case ExitFail:
		if len(r.Mismatches) > 0 {
			return RedRevise
		}
	}
	return RedFault
}

var refArgRe = regexp.MustCompile(`^[A-Za-z0-9_./~^@{}][A-Za-z0-9_./~^@{}-]*$`)

// RedCheck compares each criterion's kind with its state at the red commit of
// ref ("" for HEAD), in a throwaway worktree: the caller's checkout, HEAD and
// branch are never touched.
func (e *Engine) RedCheck(ctx context.Context, issue, ref string) RedCheck {
	if ref == "" {
		ref = "HEAD"
	}
	if !validNumber(issue) || !refArgRe.MatchString(ref) {
		return RedCheck{Transcript: usageTranscript("red-check: bad arguments")}
	}
	j := &job{Engine: e, ctx: ctx, verb: "red-check", issue: issue}
	var out RedCheck
	code := j.redCheck(ref, &out)
	if ctx.Err() != nil {
		return RedCheck{Transcript: j.cancelled()}
	}
	out.RedLabel = j.redLabel
	out.Transcript = j.transcript(code)
	return out
}

// noRedTree: a real red commit that cannot be checked out is a skip. A fallback
// tree that cannot be built is a fault, never a skipped proof.
func (j *job) noRedTree(res GitResult) int {
	if j.redTests != "" {
		j.say("red-check: FAIL could not build the fallback red tree %s (git exited %d)", j.redLabel, res.ExitCode)
		return ExitFail
	}
	j.say("red-check: skipped could not check out the red commit %s", j.redLabel)
	return ExitOK
}

func (j *job) redCheck(ref string, out *RedCheck) int {
	if !j.enter() || !j.makeScratch() {
		return ExitFail
	}
	defer j.dropScratch()
	release, ok := j.admit()
	if !ok {
		return ExitNoSlot
	}
	defer release()
	j.setBase("")
	if j.spec = j.SpecUsable(j.ctx, j.issue, nil, false); j.spec.Why != "" {
		out.SpecFault = j.spec.Why
		j.say("red-check: BLOCKED spec: %s", j.spec.Why)
		return ExitSpec
	}
	ids, paths := j.spec.Table.TestIDs(), j.spec.Tests.Paths
	if !j.spec.Tests.Found() {
		j.say("red-check: skipped no Tests: line (prose-only spec)")
		return ExitOK
	}
	if len(ids) == 0 {
		j.say("red-check: skipped no test criteria")
		return ExitOK
	}
	resolve := func() string { return j.gitText("rev-parse", "--verify", "-q", ref+"^{commit}") }
	sha := resolve()
	if sha == "" && shaRe.MatchString(ref) {
		j.git("fetch", "-q", "origin", ref)
		sha = resolve()
	}
	if sha == "" {
		j.warn("pipeline-criteria: red-check: cannot resolve %s", ref)
		return ExitFail
	}
	out.Head = sha
	j.setRed(sha, "")
	if j.red == "" {
		j.say("red-check: skipped %s", j.redWhy)
		return ExitOK
	}
	var atRed []string
	for _, p := range paths {
		if j.exists(j.redRev(p), p) {
			atRed = append(atRed, p)
		}
	}
	if len(atRed) == 0 {
		j.say("red-check: skipped no test file exists at the red commit %s", j.redLabel)
		return ExitOK
	}

	// A collision is a scope question: the id the branch itself labels in two
	// files. A label that predates the branch never collides.
	labels := make([][]string, len(paths))
	for i, p := range paths {
		labels[i] = j.scopeIDs(j.mergeBase, p, j.redRev(p))
	}
	var collided strings.Builder
	lines := 0
	for _, id := range ids {
		var files []string
		for i, p := range paths {
			if hasString(labels[i], id) {
				files = append(files, p)
			}
		}
		if len(files) < 2 {
			continue
		}
		out.Collisions = append(out.Collisions, Collision{id, files})
		for _, p := range files {
			fmt.Fprintf(&collided, "id-collision %s file=%s\n", id, p)
			lines++
		}
	}

	tree := filepath.Join(j.scratch, "wt")
	if res := j.git("worktree", "add", "-q", "--detach", tree, j.red); res.ExitCode != 0 {
		return j.noRedTree(res)
	}
	drop := func() {
		if tree == "" {
			return
		}
		back := context.WithoutCancel(j.ctx)
		j.gitIn(back, j.home, "worktree", "remove", "--force", tree)
		j.gitIn(back, j.home, "worktree", "prune")
		tree, j.top = "", j.home
	}
	defer drop()
	j.top = tree
	if res := j.overlay(); res.ExitCode != 0 {
		return j.noRedTree(res)
	}
	j.loadTargeted()
	switch code, why := j.pickRunner(atRed); code {
	case ExitSpec:
		out.SpecFault = why
		j.say("red-check: BLOCKED spec: %s", why)
		return code
	case ExitNoRunner:
		j.say("red-check: no tests/run-tests.sh and no test command in verify:")
		return code
	}
	at := j.redTests
	if at == "" {
		at = j.red
	}
	j.arm(at)
	output, _ := j.runTests(atRed)
	j.disarm()
	drop()

	kinds := map[string]Kind{}
	for _, c := range j.spec.Table.Criteria {
		if _, twice := kinds[c.ID]; twice {
			kinds[c.ID] = "" // an id listed twice has no one kind to judge
		} else {
			kinds[c.ID] = c.Kind
		}
	}
	for _, s := range MapOutput(output, ids) {
		var want Kind
		switch {
		case kinds[s.ID] == KindTest && s.State == StatePass:
			want = KindSame
		case kinds[s.ID] == KindSame && s.State == StateFail:
			want = KindTest
		default:
			continue // missing at the red commit is no finding
		}
		out.Mismatches = append(out.Mismatches, KindMismatch{s.ID, want})
		j.say("kind-mismatch %s want=%s", s.ID, want)
	}
	j.out.WriteString(collided.String())
	if lines > 0 {
		j.say("red-check: COLLISION %d", lines)
		return ExitSpec
	}
	if n := len(out.Mismatches); n > 0 {
		j.say("red-check: MISMATCH %d", n)
		return ExitFail
	}
	j.say("red-check: ok")
	return ExitOK
}

// jsonString is a string field of a decoded JSON object.
func jsonString(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

// jsonNumber is a value printed as an issue number, "" when it is absent.
func jsonNumber(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case json.Number:
		return x.String()
	}
	return fmt.Sprint(v)
}

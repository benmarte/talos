// Package bookkeeping is the native form of what Talos v0.29.0 records after a
// stage ends: `talos.sh done`, the steps of `talos.sh run` that read the
// stage's final message before it, and the fix rounds, retries and owner
// questions that follow it.
//
// The package runs no program, no user hook and no agent. Provider work goes
// through Client. Everything else that leaves the package (events, notices,
// the board, leases, checks another package owns) is a function in Env.
//
// All text that came from an agent, a comment or the provider is data: it is
// copied, compared and escaped, never interpreted.
package bookkeeping

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Client is the provider. The verb and its arguments are the ones
// scripts/pipeline-vcs.sh takes; a body is always `--body-file -` with the text
// on stdin; create-issue takes `-` as its body file for the same. A failed call
// returns an error that implements ExitCode() int; the text the script would
// have written on stderr is read from Stderr() string when the error has it,
// else from Error().
type Client interface {
	Do(context.Context, string, []string, []byte) ([]byte, error)
}

// Lookup answers one resolved configuration key.
type Lookup func(key string) (any, bool)

// Env is what the caller supplies. New names the functions that must be set;
// each of the others says what happens without it.
type Env struct {
	// StateDir is the directory that holds the lease ledger (the git common
	// directory). The kept fix rounds, the asked spec keys and the owed red
	// checks live in it under the names v0.29.0 uses.
	StateDir string

	// Now is the clock. Nil is time.Now.
	Now func() time.Time

	// Note receives one escaped `note <key>=<tag> msg=<text>` line for each
	// diagnostic that is no part of the output. Nil drops them.
	Note func(line string)

	// OutcomeUnknown says that a failed write may have reached the provider.
	// Nil asks the error itself: OutcomeUnknown() bool, Ambiguous() bool, or a
	// cancelled or expired context.
	OutcomeUnknown func(error) bool

	// Event writes one post_stage event. Required. It must not fail a stage:
	// the error is relayed as a note only.
	Event func(context.Context, Event) error

	// Effect writes one stage_effect receipt around the write of a structured
	// result. Nil warns effect-unrecorded.
	Effect func(context.Context, Effect) error

	// Findings records a review's findings against the developer's last reply.
	// Advisory. Nil records nothing.
	Findings func(context.Context, FindingsReport)

	// Notify sends one notice. Required.
	Notify func(context.Context, Notice) error

	// Board moves the issue's card. Required.
	Board func(ctx context.Context, issue int, column string) (BoardAnswer, error)

	// Spend renders what the issue cost so far: one line, or the comment body
	// with markdown set. pr is 0 before a pull request exists. Required.
	Spend func(ctx context.Context, issue, pr int, markdown bool) (string, error)

	// Observers ends the stage's observers and reports. It is asked only for a
	// stage no driver dispatched. Nil is a stage without observers.
	Observers func(ctx context.Context, role string, issue, pr int, verdict string) ObserverReport

	// PostObservers posts the findings section Observers named. Nil posts none.
	PostObservers func(ctx context.Context, role string, issue, pr int, section string)

	// Redraw redraws the status page after a stage no driver runs. A failure
	// is a warning, never a failed stage. Optional.
	Redraw func(context.Context) error

	// Notices returns a context whose calls hand tell the diagnostics of a
	// verb that succeeded, one line at a time. Nil drops them.
	Notices func(ctx context.Context, tell func(line string)) context.Context

	// LeaseRelease frees this run's lease on the issue; one that was never held
	// is no error. Required.
	LeaseRelease func(ctx context.Context, issue int) error

	// SpecCheck is `spec-check`. document is true when the text is the whole
	// `view-issue --spec` answer instead of one spec. Required.
	SpecCheck func(ctx context.Context, text []byte, document bool) (Check, error)

	// MarkerRows is `marker-rows`: each criterion of the text with the span of
	// its kind marker, in characters. Required.
	MarkerRows func(ctx context.Context, text string) ([]MarkerRow, error)

	// StageApplies says whether the declared flow runs a stage for the issue
	// in a `view-issue --spec` answer. Required.
	StageApplies func(ctx context.Context, stage string, document []byte) (bool, error)

	// Flow resolves the enabled roles, those with a condition, and the roles
	// active for a pull request. known is false when its labels could not be
	// read. Required.
	Flow func(ctx context.Context, pr int, labels []string, known bool) (Flow, error)

	// SpecUsable is `spec-usable`. Needed by Settle for a QA failure.
	SpecUsable func(ctx context.Context, issue int) (Check, error)

	// RedCheck is `red-check` of the issue's spec at a head. Needed by Settle
	// for a first pull request. Code 76 means that no verify slot came free.
	// With admission.verify_slots set it runs under the issue's lease: it takes
	// the lease when this run does not hold it, and then frees it again.
	RedCheck func(ctx context.Context, issue int, head string) (Check, error)

	// ReviseSpec is `revise-spec` with the red-check output on stdin. Needed
	// when RedCheck reports a mismatch.
	ReviseSpec func(ctx context.Context, issue int, findings []byte) (Check, error)

	// TestBudget is `test-budget`. Needed when a tests.budget rule is set.
	TestBudget func(ctx context.Context, pr int) (Check, error)

	// Budget is the token budget guard of a fix round. Nil is no budget.
	Budget func(ctx context.Context, issue int) (Budget, error)

	// Mapping judges the spec's test mapping before a round is counted, with
	// any repair it needs. False ends the pass. Nil goes on.
	Mapping func(ctx context.Context, pr, issue int) (bool, error)

	// ReviewKey is the policy key a role's review of this pull request is bound
	// to, empty when it cannot be proven. specKey, when set, must be the key of
	// the spec it covers. Nil proves nothing.
	ReviewKey func(ctx context.Context, role string, pr, issue int, base, specKey string) (string, error)

	// BaseBranch is the branch pull requests target. Nil reads base_branch,
	// else main.
	BaseBranch func(context.Context) string

	// PreCIGate is the effective pr.ready_gate `qa-local` or merge.queue_ci
	// `candidate`: QA ran on the draft. Nil reads both keys as configured.
	PreCIGate func(context.Context) bool

	// QueueEjected says whether the merge queue still holds the pull request
	// ejected at head. Nil is never.
	QueueEjected func(ctx context.Context, pr int, head string) (bool, error)

	// Identity is the live input identity of a structured result. Needed for
	// a run with a Dispatch.
	Identity func(ctx context.Context, issue int, role string) (string, error)

	// Stamp reads the stage-start record of a role on a pull request. Needed
	// for a run with a Dispatch.
	Stamp func(ctx context.Context, role string, pr int) (StageStart, error)

	// QAChecks waits for the required checks of a structured QA PASS under
	// ci.parallel_with_qa. Nil takes the run's CIRed as the answer.
	QAChecks func(ctx context.Context, pr, issue int) (ChecksAnswer, error)

	// Design holds the decisions of design.approval. A nil function that is
	// needed stops the stage as an unreadable design does.
	Design Design
}

// Design is the design approval that another package judges.
type Design struct {
	// Decide checks a PM's design decision against the proposal. It returns
	// the comment to post, empty for none.
	Decide func(ctx context.Context, issue int, summary []byte) ([]byte, error)

	// Changed is nil when the designer's run changed a rejected proposal.
	Changed func(ctx context.Context, issue int) error

	// Sync asks the owner for the decision after a designer run.
	Sync func(ctx context.Context, issue int) error

	// Stamp returns the provenance lines of the approved design, and the spec
	// document it was read from. document is nil when Stamp must read it.
	Stamp func(ctx context.Context, issue int, document []byte) (lines string, read []byte, err error)
}

// Event is one post_stage event.
type Event struct {
	Name    string
	Role    string
	Issue   int
	PR      int
	SHA     string
	Verdict string
	Summary []byte
	Model   string

	Tokens    *int
	ToolUses  *int
	DurationS *int

	// CIPending marks a QA FAIL that only waits for a check.
	CIPending bool

	// DocsSkip marks a docs stamp no docs stage wrote.
	DocsSkip bool
}

// Effect is one receipt of a structured result's write.
type Effect struct {
	Role   string
	Issue  int
	PR     int
	Effect string
	State  string
	Digest string
}

// FindingsReport is what a finding_outcome event is made from.
type FindingsReport struct {
	Role   string
	Issue  int
	PR     int
	Head   string
	Answer []byte
	Reply  []byte
}

// Notice is one message to the notifier. Body is set, and Text is empty, when
// the message is a stage's own words.
type Notice struct {
	Name  string
	Ref   string
	Text  string
	Body  []byte
	Issue int
}

// BoardAnswer is what a board write said. Unverified is the
// `talos:board-unverified` answer; TokenNeeded is the text after
// `warn reason=board-token-needed`. Note says why a successful call moved
// nothing.
type BoardAnswer struct {
	Unverified  bool
	TokenNeeded string
	Note        string
}

// ObserverReport is what a stage's observers ended with.
type ObserverReport struct {
	Reasons  []string
	Warnings []string
	Section  string
}

// Check is the answer of a check another package owns: the exit status and the
// text of the v0.29.0 verb.
type Check struct {
	Code int
	Out  string
	Err  string

	// Waited says that a RedCheck queued for a verify slot.
	Waited bool

	// End, for a RedCheck that could not start (another run holds the issue's
	// lease), is the text after `stop ` that ends the run, with Exit as its
	// status. The check stays owed.
	End  string
	Exit int
}

// MarkerRow is one criterion of a spec.
type MarkerRow struct {
	Line  int
	ID    string
	Kind  string
	Start int
	End   int
}

// Flow is the resolved stage flow.
type Flow struct {
	Enabled     []string
	Conditional []string
	Active      []string
}

// Budget is the answer of the token budget guard.
type Budget struct {
	// State is ok, warn, exceeded or unknown.
	State string

	// Line is the guard's `talos:budget ...` line.
	Line string

	// Strict refuses a round when the usage cannot be read.
	Strict bool
}

// StageStart is the driver's own record of a dispatched stage.
type StageStart struct {
	Head     string
	Dispatch string
	Epoch    string
}

// ChecksAnswer is the end of a wait for required checks. A non-empty End is the
// text after `stop ` that ends the run, with Exit as its status, and nothing is
// written.
type ChecksAnswer struct {
	Red  bool
	End  string
	Exit int
}

// Line is one KEY, VALUE pair of the machine output.
type Line struct {
	Key   string
	Value string
}

// Held is a write whose outcome is not known. The Keeper does not send it
// again: Forget clears it once somebody has looked.
type Held struct {
	Verb   string
	Args   []string
	Digest string
	Cause  string
}

// Keeper holds the bookkeeping of one run. Its memory is what v0.29.0 keeps in
// the run's scratch directory, so one Keeper belongs to one run. Calls are
// serialised.
type Keeper struct {
	client Client
	lookup Lookup
	env    Env

	mu   sync.Mutex
	held map[string]Held
	mem  memory
}

// memory is the per-run state, by pull request.
type memory struct {
	qaFailHead    map[int]string
	qaComments    map[int]int
	qaSpecFault   map[int]string
	qaRedFault    map[int]string // the last red-unusable line, #1761
	repeat        map[string]string
	lastFailure   map[string][2]string
	developerSaid map[int][]byte
	budgetOK      map[int]string
	redChecked    map[int]bool
	boardWarned   bool
}

// Roles are the stages a final message can come from, in v0.29.0's order.
var Roles = []string{
	"validator", "pm", "developer", "qa", "reviewer", "security",
	"adversarial", "docs", "planner", "threat", "designer",
}

// The labels this package writes.
const (
	LabelBlocked      = "pipeline:blocked"
	LabelNeedsOwner   = "pipeline:needs-owner"
	LabelUnusable     = "pipeline:spec-unusable"
	LabelConfirmed    = "pipeline:confirmed"
	LabelDev          = "pipeline:dev"
	LabelReady        = "pipeline:ready"
	LabelReview       = "pipeline:review"
	LabelDecomposed   = "pipeline:epic-decomposed"
	summaryLimit      = 65536
	exitRateLimited   = 7
	exitNoSlot        = 76
	markerNeedsOwner  = "<!-- talos:needs-owner -->"
	markerSpec        = "<!-- talos:spec -->"
	markerRefused     = "<!-- talos:refused -->"
	markerDocsRefusal = "<!-- talos:docs-refusal -->"
	markerBudget      = "<!-- talos:test-budget -->"
)

var reviewRoles = []string{"reviewer", "security", "adversarial"}

// approvalLabel is the label an approval of a role puts on the pull request.
func approvalLabel(role string) string {
	switch role {
	case "qa":
		return "qa:pass"
	case "reviewer":
		return "review:approved"
	case "security":
		return "security:approved"
	case "adversarial":
		return "adversarial:approved"
	case "docs":
		return "docs:done"
	}
	return ""
}

// New returns a Keeper. It refuses an Env that lacks a function every stage
// needs, so nothing is found missing halfway through a stage's writes.
func New(client Client, lookup Lookup, env Env) (*Keeper, error) {
	if client == nil || lookup == nil {
		return nil, errors.New("bookkeeping: a client and a configuration lookup are required")
	}
	var missing []string
	for _, need := range []struct {
		name string
		set  bool
	}{
		{"Event", env.Event != nil},
		{"Notify", env.Notify != nil},
		{"Board", env.Board != nil},
		{"Spend", env.Spend != nil},
		{"LeaseRelease", env.LeaseRelease != nil},
		{"SpecCheck", env.SpecCheck != nil},
		{"MarkerRows", env.MarkerRows != nil},
		{"StageApplies", env.StageApplies != nil},
		{"Flow", env.Flow != nil},
	} {
		if !need.set {
			missing = append(missing, need.name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("bookkeeping: Env lacks %s", strings.Join(missing, ", "))
	}
	if env.Now == nil {
		env.Now = time.Now
	}
	return &Keeper{
		client: client,
		lookup: lookup,
		env:    env,
		held:   map[string]Held{},
		mem: memory{
			qaFailHead:    map[int]string{},
			qaComments:    map[int]int{},
			qaSpecFault:   map[int]string{},
			qaRedFault:    map[int]string{},
			repeat:        map[string]string{},
			lastFailure:   map[string][2]string{},
			developerSaid: map[int][]byte{},
			budgetOK:      map[int]string{},
			redChecked:    map[int]bool{},
		},
	}, nil
}

// Held lists the writes whose outcome is not known.
func (k *Keeper) Held() []Held {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := make([]Held, 0, len(k.held))
	for _, h := range k.held {
		out = append(out, h)
	}
	return out
}

// Forget clears a held write, so that the same write may be sent again. Call it
// only after the provider was looked at.
func (k *Keeper) Forget(h Held) {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.held, h.Digest)
}

// ── configuration ───────────────────────────────────────────────────────────

// cfg is a key as the shell reads it: a list is its lines, a boolean is true or
// false, a missing key is empty.
func (k *Keeper) cfg(key string) string {
	v, ok := k.lookup(key)
	if !ok {
		return ""
	}
	return shellValue(v)
}

func shellValue(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		return strconv.FormatBool(t)
	case []string:
		return strings.Join(t, "\n")
	case []any:
		parts := make([]string, 0, len(t))
		for _, item := range t {
			parts = append(parts, shellValue(item))
		}
		return strings.Join(parts, "\n")
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

func (k *Keeper) cfgIs(key, want string) bool {
	return strings.EqualFold(k.cfg(key), want)
}

// cfgNumber is a whole number, or fallback.
func (k *Keeper) cfgNumber(key string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(k.cfg(key)))
	if err != nil {
		return fallback
	}
	return n
}

// commentsOn says that stage comments are posted and can be told apart.
func (k *Keeper) commentsOn() bool {
	return k.cfg("comments.enabled") == "true" && k.cfg("comments.header") != ""
}

// header is the first line of a role's comments.
func (k *Keeper) header(role string) string {
	return strings.ReplaceAll(k.cfg("comments.header"), "{role}", role)
}

// slotsOn says that a verification may queue for a slot.
func (k *Keeper) slotsOn() bool {
	v := k.cfg("admission.verify_slots")
	return v != "" && v != "0" && allDigits(v)
}

// ownNumbers says that the provider numbers pull requests apart from issues.
func (k *Keeper) ownNumbers() bool {
	switch k.cfg("vcs.provider") {
	case "gitlab", "azure":
		return true
	}
	return false
}

func (k *Keeper) designOwner() bool { return k.cfg("design.approval") == "owner" }

func (k *Keeper) designPM() bool {
	return k.cfg("design.approval") == "pm" && k.cfg("roles.designer") == "true"
}

func (k *Keeper) baseBranch(ctx context.Context) string {
	base := ""
	if k.env.BaseBranch != nil {
		base = k.env.BaseBranch(ctx)
	} else {
		base = k.cfg("base_branch")
	}
	if base == "" {
		return "main"
	}
	return base
}

func (k *Keeper) preCIGate(ctx context.Context) bool {
	if k.env.PreCIGate != nil {
		return k.env.PreCIGate(ctx)
	}
	return k.cfg("pr.ready_gate") == "qa-local" || k.cfg("merge.queue_ci") == "candidate"
}

// ── one call and its output ─────────────────────────────────────────────────

// call is one public operation: the lines it collects, and how it ends.
type call struct {
	k *Keeper

	// key is the word before the tag of a note line.
	key string

	// rate says how a rate limit ends the call: "" (a failed call like any
	// other), "verdict" (a gate) or "run" (the driver's stop line).
	rate string

	// issue is named by notify-failed and trust-unverified.
	issue int

	// resume looks for a comment before it is posted.
	resume bool

	// unjudged marks a stage that got no verify slot: nothing was recorded.
	unjudged bool

	// decision is the run line of the decision kept for a blocked outcome.
	decision     string
	decisionKind DecisionKind

	lines []Line
	held  []Held
}

// halt ends a call early. clear drops the lines collected so far, as a bare
// `stop reason=` does; without it the stop line follows them.
type halt struct {
	line  string
	code  int
	clear bool

	// verdict is a gate's answer: its line goes first, and it is no stop.
	verdict string

	// fail is a dispatch failure of role: nothing is recorded, and the lease is
	// left to the next run.
	fail string
	role string

	// again ends the pass, not the run: the state is read anew.
	again bool
}

func (h *halt) Error() string { return "stop " + h.line }

// stop is `stop reason=<reason>` alone.
func stop(reason string) error { return &halt{line: "reason=" + reason, code: 1, clear: true} }

func stopUsage(reason string) error { return &halt{line: "reason=" + reason, code: 2, clear: true} }

// end is a stop line after the lines collected so far, with exit status 0.
func end(line string) error { return &halt{line: line} }

func endWith(line string, code int) error { return &halt{line: line, code: code} }

func failed(role, reason string) error { return &halt{fail: reason, role: role, code: 1} }

func again() error { return &halt{again: true} }

func asHalt(err error) *halt {
	if err == nil {
		return nil
	}
	var h *halt
	if errors.As(err, &h) {
		return h
	}
	return &halt{line: "reason=state-unavailable", code: 1, clear: true}
}

func (c *call) emit(key, value string) { c.lines = append(c.lines, Line{key, value}) }

func (c *call) warn(reason string, detail ...string) {
	c.emit("warn", strings.Join(append([]string{"reason=" + reason}, detail...), " "))
}

// note relays diagnostics, one escaped line each.
func (c *call) note(tag, text string) {
	if c.k.env.Note == nil || text == "" {
		return
	}
	if !noteTag.MatchString(tag) {
		tag = ""
	}
	key := c.key
	if key == "" {
		key = "gate"
	}
	for _, line := range strings.Split(text, "\n") {
		// Redispatch repeats the initial claim and board move. Keep warnings
		// (including once-only discovery notices), not routine no-op reports.
		if key == "gate" && tag == "board" && routineBoardNote.MatchString(line) {
			continue
		}
		if line != "" {
			c.k.env.Note(strings.TrimSuffix(Render([]Line{{"note", key + "=" + tag + " msg=" + line}}), "\n"))
		}
	}
}

var noteTag = regexp.MustCompile(`^[a-z-]*$`)
var routineBoardNote = regexp.MustCompile(`^(board disabled; skipping status update for #[0-9]+|pipeline-vcs: assign-issue: #[0-9]+ already assigned to .+; preserving)$`)

// finish turns the end of a call into its lines and exit status.
func (c *call) finish(err error) (lines []Line, stopLine string, code int) {
	h := asHalt(err)
	if h == nil {
		return c.lines, "", 0
	}
	if h.verdict != "" {
		return append([]Line{{"verdict", h.verdict}}, c.lines...), "", 0
	}
	if h.again {
		return c.lines, "", 0
	}
	if h.fail != "" {
		c.emit("run", "stopped")
		c.emit("reason", "dispatch-failed role="+h.role)
		c.note("run", "dispatch-failed role="+h.role+" reason="+h.fail)
		return c.lines, "", h.code
	}
	if h.clear {
		c.lines = nil
	}
	c.emit("stop", h.line)
	return c.lines, h.line, h.code
}

func (c *call) warnings() []string {
	var out []string
	for _, l := range c.lines {
		if l.Key == "warn" {
			out = append(out, l.Value)
		}
	}
	return out
}

func value(lines []Line, key string) string {
	for _, l := range lines {
		if l.Key == key {
			return l.Value
		}
	}
	return ""
}

var lineKey = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.]*$`)

const valueCap = 8192

// Render is the machine output: one line for each pair, every value escaped so
// that it cannot start a line of its own.
func Render(lines []Line) string {
	var out, cut []string
	for _, l := range lines {
		if !lineKey.MatchString(l.Key) {
			continue
		}
		val, truncated := cutRunes(l.Value, valueCap)
		val = escape(val)
		if truncated {
			val += "[truncated]"
			cut = append(cut, "warn reason=value-truncated key="+l.Key)
		}
		sep := "="
		switch l.Key {
		case "stop", "warn", "note", "wait", "decision":
			sep = " "
		}
		out = append(out, l.Key+sep+val)
	}
	out = append(out, cut...)
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "\n") + "\n"
}

// cutRunes keeps the first n characters. A byte that is no UTF-8 counts as one.
func cutRunes(s string, n int) (string, bool) {
	count := 0
	for i := 0; i < len(s); {
		if count == n {
			return s[:i], true
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
		count++
	}
	return s, false
}

func escape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size <= 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case r == '\\':
			b.WriteString(`\\`)
		case r < 32 || r >= 0x7f && r <= 0x9f:
			fmt.Fprintf(&b, `\x%02x`, r)
		case hiddenRune(r) && r < 0x10000:
			fmt.Fprintf(&b, `\u%04x`, r)
		case hiddenRune(r):
			fmt.Fprintf(&b, `\U%08x`, r)
		default:
			b.WriteRune(r)
		}
		i += size
	}
	// A real "[truncated]" must not look like the cut marker.
	return strings.ReplaceAll(b.String(), "[truncated]", `\x5btruncated]`)
}

func hiddenRune(r rune) bool {
	switch {
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r >= 0xe0000 && r <= 0xe007f:
		return true
	case r >= 0x200b && r <= 0x200f, r == 0x061c, r == 0x2060, r == 0x00ad, r == 0x2028, r == 0x2029, r == 0xfeff:
		return true
	}
	return false
}

// ── provider ────────────────────────────────────────────────────────────────

// reply is one provider answer: stdout without its trailing newlines, the exit
// status and the diagnostics.
type reply struct {
	out  string
	code int
	msg  string
}

func (r reply) ok() bool { return r.code == 0 }

// first is the first line of the answer.
func (r reply) first() string { return firstOf(r.out) }

func firstOf(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

func exitCode(err error) int {
	var coded interface{ ExitCode() int }
	if errors.As(err, &coded) {
		if n := coded.ExitCode(); n != 0 {
			return n
		}
	}
	return 1
}

func errorText(err error) string {
	var said interface{ Stderr() string }
	if errors.As(err, &said) {
		if text := said.Stderr(); text != "" {
			return text
		}
	}
	return err.Error()
}

func (k *Keeper) outcomeUnknown(err error) bool {
	if k.env.OutcomeUnknown != nil {
		return k.env.OutcomeUnknown(err)
	}
	var unknown interface{ OutcomeUnknown() bool }
	if errors.As(err, &unknown) && unknown.OutcomeUnknown() {
		return true
	}
	var ambiguous interface{ Ambiguous() bool }
	if errors.As(err, &ambiguous) && ambiguous.Ambiguous() {
		return true
	}
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// repeatable says that sending a call twice leaves what sending it once does:
// every read, and a write that is a state (a label, a draft, an upsert, a
// question that is already up, an attempt with a key).
func repeatable(verb string, args []string) bool {
	switch verb {
	case "comment-pr", "comment-issue", "create-issue", "close-issue", "post-approval", "post-verdict":
		return false
	case "record-attempt":
		// A fresh round names its key from the newest marker: a resent write
		// could count it twice.
		return contains(args, "--pr") && !contains(args, "--fresh") || contains(args, "--idempotency-key")
	}
	return true
}

func writeDigest(verb string, args []string, body []byte) string {
	h := sha256.New()
	for _, part := range append([]string{verb}, args...) {
		fmt.Fprintf(h, "%d:%s\n", len(part), part)
	}
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

func (c *call) withNotices(ctx context.Context, verb string) context.Context {
	if c.k.env.Note == nil || c.k.env.Notices == nil {
		return ctx
	}
	return c.k.env.Notices(ctx, func(line string) { c.note(verb, line) })
}

// A board lookup may warn only once per run, even if the subsequent write
// fails. Relay those notices immediately, and the move's own note on return.
func (c *call) moveBoard(ctx context.Context, issue int, column string) (BoardAnswer, error) {
	card, err := c.k.env.Board(c.withNotices(ctx, "board"), issue, column)
	c.note("board", card.Note)
	return card, err
}

// send is one provider call. A write whose outcome is unknown is held, and a
// held write is refused without a call.
func (c *call) send(ctx context.Context, quiet bool, body []byte, verb string, args ...string) reply {
	digest := ""
	if !repeatable(verb, args) {
		digest = writeDigest(verb, args, body)
		if h, ok := c.k.held[digest]; ok {
			c.held = append(c.held, h)
			return reply{code: 1, msg: verb + ": held: an earlier try may have reached the provider"}
		}
	}
	if !quiet {
		ctx = c.withNotices(ctx, verb)
	}
	out, err := c.k.client.Do(ctx, verb, args, body)
	r := reply{out: strings.TrimRight(string(out), "\n")}
	if err != nil {
		r.code, r.msg = exitCode(err), errorText(err)
		if digest != "" && c.k.outcomeUnknown(err) {
			h := Held{Verb: verb, Args: append([]string(nil), args...), Digest: digest, Cause: r.msg}
			c.k.held[digest] = h
			c.held = append(c.held, h)
		}
		if !quiet {
			c.note(verb, r.msg)
		}
	}
	return r
}

// vcs is a call whose rate limit is a failure like any other.
func (c *call) vcs(ctx context.Context, verb string, args ...string) reply {
	return c.send(ctx, false, nil, verb, args...)
}

// quiet is vcs without the diagnostics.
func (c *call) quiet(ctx context.Context, verb string, args ...string) reply {
	return c.send(ctx, true, nil, verb, args...)
}

// ask is a call whose rate limit is a wait, in the calls that have one: the
// error then ends the call.
func (c *call) ask(ctx context.Context, verb string, args ...string) (reply, error) {
	return c.limited(c.send(ctx, false, nil, verb, args...))
}

func (c *call) limited(r reply) (reply, error) {
	if r.code != exitRateLimited || c.rate == "" {
		return r, nil
	}
	return r, c.rateWait(r.msg)
}

var rateLine = regexp.MustCompile(`(?m)^rate-limited reset=([0-9]{1,12})$`)

// retryAfter is the seconds to the reset the text names, 60 when it names none.
func (k *Keeper) retryAfter(text string) int {
	found := rateLine.FindAllStringSubmatch(text, -1)
	if len(found) == 0 {
		return 60
	}
	reset, err := strconv.ParseInt(found[len(found)-1][1], 10, 64)
	if err != nil || reset == 0 {
		return 60
	}
	left := reset - k.env.Now().Unix()
	if left < 1 {
		return 1
	}
	return int(left)
}

// rateWait ends the call on the wait of a rate limit. No label is written and
// no attempt is counted after it.
func (c *call) rateWait(text string) error {
	s := num(c.k.retryAfter(text))
	if c.rate == "verdict" {
		c.emit("reason", "rate-limited")
		c.emit("retry_after_s", s)
		return &halt{verdict: "wait"}
	}
	return end("action=wait reason=rate-limited retry_after_s=" + s)
}

func num(n int) string { return strconv.Itoa(n) }

// head reads the pull request's head. sha also asks for 40 hex digits.
func (c *call) head(ctx context.Context, pr int, sha bool) (string, error) {
	r, err := c.ask(ctx, "pr-head", num(pr))
	if err != nil {
		return "", err
	}
	if !r.ok() || r.out == "" || sha && !sha40.MatchString(r.out) {
		return "", stop("head-unresolved")
	}
	return r.out, nil
}

var (
	sha40    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	shaLong  = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	hexOnly  = regexp.MustCompile(`^[0-9a-f]+$`)
	digits   = regexp.MustCompile(`^[0-9]+$`)
	digest64 = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func allDigits(s string) bool { return digits.MatchString(s) }

// blockLabels sets pipeline:blocked for a person. A spec park's label goes:
// this block is no spec park.
func (c *call) blockLabels(ctx context.Context, issue, pr int) {
	if pr > 0 {
		if !c.vcs(ctx, "label-pr", num(pr), "--add", LabelBlocked).ok() {
			c.warn("label-failed")
		}
	}
	if !c.vcs(ctx, "label-issue", num(issue), "--add", LabelBlocked, "--remove", LabelUnusable).ok() {
		c.warn("label-failed")
	}
}

// parkLabels are the two labels of an issue parked on its own spec.
func (c *call) parkLabels(ctx context.Context, issue int) bool {
	return c.vcs(ctx, "label-issue", num(issue), "--add", LabelBlocked, "--add", LabelUnusable).ok()
}

// say posts one comment. On a repeated call, and for a comment whose first try
// has no known outcome, the thread is read first: a comment that is there is
// not posted again, and a thread that cannot be read posts nothing.
func (c *call) say(ctx context.Context, verb string, id int, text string) bool {
	body := []byte(strings.TrimRight(text, "\n") + "\n")
	args := []string{num(id), "--body-file", "-"}
	digest := writeDigest(verb, args, body)
	_, held := c.k.held[digest]
	if held || c.resume {
		there, read := c.posted(ctx, verb == "comment-issue", id, string(body))
		if there {
			delete(c.k.held, digest)
			return true
		}
		if !read {
			return false
		}
	}
	return c.send(ctx, false, body, verb, args...).ok()
}

// posted looks for a comment with exactly this text by the account that posts.
func (c *call) posted(ctx context.Context, issue bool, id int, text string) (there, read bool) {
	want := strings.Join(bodyLines(text), "\n")
	return c.postedWhere(ctx, issue, id, func(body string) bool { return strings.Join(bodyLines(body), "\n") == want })
}

// postedWhere looks for a comment by the account that posts which match accepts.
func (c *call) postedWhere(ctx context.Context, issue bool, id int, match func(body string) bool) (there, read bool) {
	me := c.vcs(ctx, "current-user")
	login := strings.TrimSpace(me.first())
	if !me.ok() || login == "" {
		return false, false
	}
	args := []string{num(id)}
	if issue && c.k.ownNumbers() {
		args = append(args, "--work-item")
	}
	r := c.vcs(ctx, "read-comments", args...)
	if !r.ok() {
		return false, false
	}
	list, ok := decodeComments(r.out)
	if !ok {
		return false, false
	}
	for _, m := range list {
		if m.text && m.login == login && match(m.body) {
			return true, true
		}
	}
	return false, true
}

// notify sends a notice; a failure is a warning.
func (c *call) notify(ctx context.Context, n Notice) {
	if err := c.k.env.Notify(ctx, n); err != nil {
		c.note("notify", errorText(err))
		if c.issue > 0 {
			c.warn("notify-failed", "issue="+num(c.issue))
		} else {
			c.warn("notify-failed")
		}
	}
}

func (c *call) event(ctx context.Context, e Event) {
	if err := c.k.env.Event(ctx, e); err != nil {
		c.note("hook", errorText(err))
	}
}

func (c *call) release(ctx context.Context, issue int) {
	if err := c.k.env.LeaseRelease(ctx, issue); err != nil {
		c.note("lease", errorText(err))
	}
}

// ── labels, comments and who wrote them ─────────────────────────────────────

func decodeLabels(doc string) ([]string, bool) {
	var d struct {
		Labels []json.RawMessage `json:"labels"`
	}
	if json.Unmarshal([]byte(doc), &d) != nil {
		return nil, false
	}
	names := []string{}
	for _, raw := range d.Labels {
		var name string
		if json.Unmarshal(raw, &name) != nil {
			var obj struct {
				Name *string `json:"name"`
			}
			if json.Unmarshal(raw, &obj) != nil || obj.Name == nil {
				continue
			}
			name = *obj.Name
		}
		if !strings.Contains(name, "\n") {
			names = append(names, name)
		}
	}
	return names, true
}

func contains(list []string, item string) bool {
	for _, s := range list {
		if s == item {
			return true
		}
	}
	return false
}

// comment is one entry of a read-comments answer. text is false when the body
// is no string.
type comment struct {
	login string
	body  string
	text  bool
}

func decodeComments(doc string) ([]comment, bool) {
	var d struct {
		Comments *[]json.RawMessage `json:"comments"`
	}
	if json.Unmarshal([]byte(doc), &d) != nil || d.Comments == nil {
		return nil, false
	}
	out := make([]comment, 0, len(*d.Comments))
	for _, raw := range *d.Comments {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil {
			return nil, false
		}
		var m comment
		var author struct {
			Login string `json:"login"`
		}
		if json.Unmarshal(fields["author"], &author) == nil {
			m.login = author.Login
		}
		if body := fields["body"]; len(body) > 0 && body[0] == '"' {
			m.text = json.Unmarshal(body, &m.body) == nil
		}
		out = append(out, m)
	}
	return out, true
}

const cloudFooter = "_Generated by [Claude Code](https://claude.ai/code)_"

func space(r rune) bool {
	return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f
}

func strip(s string) string { return strings.TrimFunc(s, space) }

func lstrip(s string) string { return strings.TrimLeftFunc(s, space) }

func rstrip(s string) string { return strings.TrimRightFunc(s, space) }

// bodyLines are the lines of a comment without a cloud session's footer.
func bodyLines(b string) []string {
	ls := strings.Split(rstrip(strings.ReplaceAll(b, "\r\n", "\n")), "\n")
	if len(ls) >= 2 && strip(ls[len(ls)-1]) == cloudFooter {
		i := len(ls) - 2
		for i >= 0 && strip(ls[i]) == "" {
			i--
		}
		if i >= 0 && strip(ls[i]) == "---" {
			ls = strings.Split(rstrip(strings.Join(ls[:i], "\n")), "\n")
		}
	}
	return ls
}

func lastLine(b string) string {
	ls := bodyLines(b)
	return strip(ls[len(ls)-1])
}

// headLine is the header of a stage comment, a re-stamp suffix dropped.
func headLine(b string) string {
	return strings.TrimSuffix(strip(firstOf(lstrip(b))), " — re-stamp")
}

// trust is whose markers count.
type trust struct {
	on     bool
	logins map[string]bool

	// me says that the account's own login was read; refused, that the lookup
	// was refused rather than failed.
	me      bool
	refused bool
}

func (t trust) allows(m comment) bool { return !t.on || t.logins[m.login] }

func (k *Keeper) trustedAuthors() map[string]bool {
	set := map[string]bool{}
	for _, name := range strings.Split(k.cfg("markers.trusted_authors"), "\n") {
		if name != "" {
			set[name] = true
		}
	}
	return set
}

// trusted resolves the authors whose markers may be counted. An identity that
// was refused, with no configured authors, stops: nothing could be counted.
func (c *call) trusted(ctx context.Context) (trust, error) {
	t := trust{logins: map[string]bool{}}
	if c.k.cfg("markers.verify_authors") == "false" {
		return t, nil
	}
	t.logins = c.k.trustedAuthors()
	r, err := c.ask(ctx, "current-user")
	if err != nil {
		return t, err
	}
	code := r.code
	if code == 0 && strip(r.out) == "" {
		code = 1
	}
	switch code {
	case 0:
		for _, name := range strings.Split(r.out, "\n") {
			t.logins[name] = true
		}
		t.me = true
	case 1:
	default:
		t.on = true
	}
	if len(t.logins) > 0 {
		t.on = true
	}
	if t.on && len(t.logins) == 0 {
		return t, stop("trust-unverified")
	}
	return t, nil
}

// routed resolves the same authors for a read that must never stop. me and
// refused let the caller tell a stamp nothing could verify from an untrusted
// one.
func (c *call) routed(ctx context.Context) trust {
	t := trust{logins: map[string]bool{}}
	if c.k.cfg("markers.verify_authors") == "false" {
		return t
	}
	t.on = true
	t.logins = c.k.trustedAuthors()
	r := c.quiet(ctx, "current-user")
	login := r.first()
	if r.ok() && login != "" && strings.IndexFunc(login, space) < 0 {
		t.me = true
		t.logins[login] = true
		return t
	}
	t.refused = r.code == 3
	return t
}

// ── small text helpers ──────────────────────────────────────────────────────

const tokenLetters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// dataToken is a random word none of the texts holds.
func dataToken(texts ...[]byte) (string, error) {
	for try := 0; try < 100; try++ {
		var raw [96]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return "", err
		}
		word := make([]byte, 0, 24)
		for _, b := range raw {
			// 248 is the largest multiple of 62 in a byte: no letter is favoured.
			if b < 248 && len(word) < 24 {
				word = append(word, tokenLetters[int(b)%len(tokenLetters)])
			}
		}
		if len(word) < 24 {
			continue
		}
		clash := false
		for _, t := range texts {
			clash = clash || bytes.Contains(t, word)
		}
		if !clash {
			return string(word), nil
		}
	}
	return "", errors.New("bookkeeping: no delimiter could be drawn")
}

// delimited is the text between the token's two lines, so that no line of it
// can end its own block.
func delimited(data []byte, token string) []byte {
	var b bytes.Buffer
	b.WriteString("BEGIN_DATA_" + token + "\n")
	b.Write(data)
	if !bytes.HasSuffix(data, []byte("\n")) {
		b.WriteByte('\n')
	}
	b.WriteString("END_DATA_" + token)
	return b.Bytes()
}

// roleFindings is one block of a fix round's summary.
func roleFindings(role string, data []byte) ([]byte, error) {
	data = bytes.TrimRight(data, "\n")
	token, err := dataToken(data)
	if err != nil {
		return nil, stop("scratch-unavailable")
	}
	out := append([]byte(role+" findings:\n"), delimited(data, token)...)
	return append(out, '\n'), nil
}

func cutBytes(b []byte, n int) []byte {
	if len(b) > n {
		return b[:n]
	}
	return b
}

// noMarker breaks a comment opener, so that quoted text cannot carry a marker.
func noMarker(s string) string { return strings.ReplaceAll(s, "<!--", "<!- -") }

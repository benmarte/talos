// Package queue is the Talos merge queue: a native port of the v0.29.0 queue in
// scripts/talos.sh (`queue list`, `queue status`, `queue run` and the enqueue
// steps of `gate merge`), of the queue lock formats in scripts/pipeline-lock.sh
// and of the mechanical sync in scripts/pipeline-mergebase.sh.
//
// The queue has no file of its own. A queued pull request carries one marker
// comment on the provider, so the queue survives a restart and is read back on
// every pass. A pass cuts a candidate branch from the base and the next queued
// heads, waits for the required checks of exactly that commit, and lands the
// members in queue order through a Lander while nothing has moved.
//
// This package starts Git, with an argument list and never through a shell, and
// nothing else. Commands that belong to the project (merge.generate_command and
// merge.queue_precheck) are typed callbacks, and landing one approved member is
// the Lander interface.
package queue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Client runs one provider verb of scripts/pipeline-vcs.sh. The returned bytes
// are the verb's standard output and are read on a failure too: a red
// ref-checks-required answers exit 1 with its check table. An error reports the
// verb's exit status through ExitCode() int; one that does not is an
// unclassified failure and is never read as an answer.
type Client interface {
	Do(ctx context.Context, verb string, args []string, stdin []byte) ([]byte, error)
}

// Lookup reads one resolved configuration key, such as "merge.queue_batch". A
// key it does not know takes the v0.29.0 default.
type Lookup func(key string) (any, bool)

// LandOutcome is what became of one member handed to a Lander. The zero value is
// LandUnknown, so an answer that says nothing is never read as a landing.
type LandOutcome int

const (
	// LandUnknown: the merge may or may not have happened. The queue stops with
	// `block reason=merge-failed`. From then on Lander.Recover has to answer with an
	// error until that landing is settled, so that no later Run sends it again.
	LandUnknown LandOutcome = iota
	// LandLanded: the provider confirmed the merge at LandRequest.Head and the
	// landed commit holds LandRequest.Tree.
	LandLanded
	// LandRefused: the provider or the final guard definitely refused it. Nothing
	// was merged.
	LandRefused
	// LandRateLimited: the provider's quota stopped it before anything was merged.
	LandRateLimited
	// LandHeld: nothing was sent. An earlier landing is not settled, or the
	// members of the batch could not be read.
	LandHeld
)

func (o LandOutcome) String() string {
	switch o {
	case LandLanded:
		return "landed"
	case LandRefused:
		return "refused"
	case LandRateLimited:
		return "rate-limited"
	case LandHeld:
		return "held"
	}
	return "unknown"
}

// BaseLock is the base branch's lock, held by the queue for the whole
// invocation. It is the very value Options.AcquireBase returned, so a Lander can
// assert its own type back, or a *FileLock when the queue took the lock itself.
type BaseLock interface {
	// Held says whether the lock is still this holder's.
	Held() bool
	// Release gives it back. It leaves a lock that changed hands alone.
	Release()
}

// LockRequest names the base lock a caller has to take: the v0.29.0 lock of the
// base in the shared Git directory.
type LockRequest struct {
	Base string
	// GitDir is the repository's shared Git directory.
	GitDir string
	// Path is the lock directory, <GitDir>/talos-queue-<base>.lock.d, whose file
	// `pid` names the holder.
	Path string
}

// AcquireBaseFunc takes the base lock without waiting. ok is false when another
// holder has it. The queue releases what it was given once, at the end of Run.
type AcquireBaseFunc func(ctx context.Context, req LockRequest) (lock BaseLock, ok bool, err error)

// LandRequest is one approved member, at the head and on the base the candidate
// was tested with.
type LandRequest struct {
	PR    int
	Issue int
	// Head is the only head that may be merged.
	Head string
	// Base is the branch, BaseSHA the commit it must still be at.
	Base    string
	BaseSHA string
	// Tree is the tree the candidate's checks ran on, up to and with this member.
	Tree string
	// PRLabels and IssueLabels are the last label reads. A label that differs at
	// the merge, or a hold, is a refusal.
	PRLabels    []string
	IssueLabels []string
	// Candidate and CandidateSHA name the green candidate.
	Candidate    string
	CandidateSHA string
	Lock         BaseLock
}

// LandResult answers a LandRequest.
type LandResult struct {
	Outcome LandOutcome
	// Commit is the landed commit. The queue proves it on origin before it calls
	// the member merged. Empty is read with pr-merge-commit.
	Commit string
	// RetryAfter is how long a LandRateLimited answer has to wait. Zero is unknown.
	RetryAfter time.Duration
	// Reason is one word for LandHeld, such as "batch-members-unreadable".
	Reason string
	// Warnings are `reason=<word> key=value` lines of the bookkeeping.
	Warnings []string
	// CheckoutFailed: the working checkout was not brought back to the base.
	CheckoutFailed bool
	// Unfinished: the member landed, but its bookkeeping did not finish and has to
	// be recovered before anything else lands.
	Unfinished bool
}

// Recovered is a landing an earlier run left behind and Recover settled. PR is 0
// when there was none.
type Recovered struct {
	PR       int
	Issue    int
	Warnings []string
}

// Lander lands one approved member: the landing journal, the guarded merge at the
// recorded head, the proof of the landed tree and the post-merge bookkeeping. It
// is called with the base lock held and never concurrently.
type Lander interface {
	// Recover settles an earlier landing on this base before the queue cuts
	// anything. An error means it is still open, and nothing is queued on top.
	Recover(ctx context.Context, base string, lock BaseLock) (Recovered, error)
	Land(ctx context.Context, req LandRequest) LandResult
}

// ApprovalRequest asks which approval labels a member still needs at Head.
type ApprovalRequest struct {
	PR       int
	Head     string
	PRLabels []string
	Labels   []string
}

// ApprovalsFunc returns the missing approval labels in contract order. An error
// is `wait reason=approvals-unverified`.
type ApprovalsFunc func(ctx context.Context, req ApprovalRequest) (missing []string, err error)

// GenerateRequest asks the caller to run merge.generate_command in a throwaway
// worktree. The queue checks and commits what it wrote.
type GenerateRequest struct {
	Dir     string
	Command string
	PR      int
	Timeout time.Duration
}

// GenerateFunc runs the generator. An error leaves the member out.
type GenerateFunc func(ctx context.Context, req GenerateRequest) error

// PrecheckRequest asks the caller to run merge.queue_precheck on a local cut.
type PrecheckRequest struct {
	Dir     string
	Command string
	PRs     []int
	Timeout time.Duration
}

// PrecheckResult is what the precheck did. Output is its combined output; the
// queue redacts and shortens it before any of it is posted.
type PrecheckResult struct {
	ExitCode int
	TimedOut bool
	Output   []byte
}

// ForbiddenPatternsFunc returns the effective merge.forbidden_files patterns. An
// error, an empty list or a pattern that cannot be read means that they are
// unknown: then no conflict is resolved mechanically.
type ForbiddenPatternsFunc func(ctx context.Context) ([]string, error)

// PrecheckFunc runs the precheck. An error means that the run cannot be judged.
type PrecheckFunc func(ctx context.Context, req PrecheckRequest) (PrecheckResult, error)

// StageEvent is one post_stage event: queue_enqueue, queue_batch_start,
// queue_batch_pass, queue_batch_timeout, queue_eject or queue_merge.
type StageEvent struct {
	Event     string
	Issue     int
	PR        int
	SHA       string
	DurationS int64
	BatchSize int
	CI        string
}

// Args is the event as v0.29.0 passes it to pipeline-hooks.sh post_stage.
func (e StageEvent) Args() []string {
	a := []string{e.Event, "orchestrator", ""}
	if e.Issue > 0 {
		a[2] = strconv.Itoa(e.Issue)
	}
	if e.PR > 0 {
		a = append(a, "--pr", strconv.Itoa(e.PR))
	}
	a = append(a, "--sha", e.SHA)
	if e.Event == "queue_enqueue" {
		return append(a, "--ci", e.CI)
	}
	return append(a, "--duration-s", strconv.FormatInt(e.DurationS, 10), "--batch-size", strconv.Itoa(e.BatchSize))
}

// Notice is the `blocked` notification of a pull request that left the queue
// twice at one head.
type Notice struct {
	Kind    string
	Issue   int
	PR      int
	Message string
}

// Options wires a Queue. Client and Lookup are required, and Run also needs a
// Lander.
type Options struct {
	// Dir is the checkout Git runs in; empty is the current directory.
	Dir string
	// Env is the complete environment for Git, including its executable search
	// path. Nil inherits the process environment.
	Env    []string
	Client Client
	Lookup Lookup
	Lander Lander
	// AcquireBase is optional: it takes the base lock for Run, for a Lander that can
	// only merge under a lock of its own type. Without it the queue takes the same
	// lock itself.
	AcquireBase AcquireBaseFunc
	// ForbiddenPatterns is optional. Without it the patterns are read with the verb
	// forbidden-files-patterns.
	ForbiddenPatterns ForbiddenPatternsFunc
	// Approvals is optional. Without it the missing labels are read with
	// `check-approval-sha <pr> --require-roles --stale-list --head <sha>`.
	Approvals ApprovalsFunc
	// Held is optional. It names, as one reason word, what holds a member's
	// pull request from landing whatever its labels say, such as a developer
	// question (#1766), else "". It must only read, and must answer held when
	// it cannot tell. A held member is skipped with its marker kept.
	Held func(ctx context.Context, pr, issue int) string
	// Generate is optional. Without it merge.generated_paths is not used.
	Generate GenerateFunc
	// Precheck is required when merge.queue_precheck is set: without it Run
	// refuses the configuration before it touches anything.
	Precheck PrecheckFunc
	// Stage and Notify are optional. An error of theirs is a note on Stderr.
	Stage  func(ctx context.Context, e StageEvent) error
	Notify func(ctx context.Context, n Notice) error
	// DraftPRs answers whether pull requests open as drafts here (the effective
	// pr.draft). Without it the keys alone decide.
	DraftPRs func(ctx context.Context) (bool, error)
	// QueueCI supplies the caller's effective CI gate instead of probing it
	// again. Protected asks the queue to print the base-protection note.
	QueueCI func(ctx context.Context, base string) (mode string, protected bool, err error)
	// RunPID is the pid the remote lock names; 0 is this process.
	RunPID int
	// Since is when the run started: a stop request written later ends the pass.
	// Zero is the start of the call.
	Since time.Time
	// LaneStop is a file whose existence is a stop request for this lane.
	LaneStop string
	// Stdout receives the machine lines of each pass as the pass ends. They are in
	// Result.Lines too. Stderr receives diagnostics.
	Stdout io.Writer
	Stderr io.Writer
}

// Queue is the merge queue of one repository. Its methods may be called one at a
// time.
type Queue struct {
	opt   Options
	now   func() time.Time
	sleep func(ctx context.Context, d time.Duration) error
}

// New checks the wiring. It reads nothing.
func New(opt Options) (*Queue, error) {
	if opt.Client == nil {
		return nil, errors.New("queue: a Client is required")
	}
	if opt.Lookup == nil {
		return nil, errors.New("queue: a Lookup is required")
	}
	if opt.Stdout == nil {
		opt.Stdout = io.Discard
	}
	if opt.Stderr == nil {
		opt.Stderr = io.Discard
	}
	if opt.RunPID <= 0 {
		opt.RunPID = os.Getpid()
	}
	return &Queue{opt: opt, now: time.Now, sleep: sleepContext}, nil
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Dispatch says what a provider's own queue is known to have done.
type Dispatch int

const (
	// DispatchNone: no provider queue was asked.
	DispatchNone Dispatch = iota
	// DispatchConfirmed: the provider said that the pull request is queued, was
	// queued already or has merged.
	DispatchConfirmed
	// DispatchRejected: it is definitely not queued.
	DispatchRejected
	// DispatchUnconfirmed: the call failed, or its answer names no result. The pull
	// request may or may not be queued; asking again is safe.
	DispatchUnconfirmed
)

func (d Dispatch) String() string {
	switch d {
	case DispatchConfirmed:
		return "confirmed"
	case DispatchRejected:
		return "rejected"
	case DispatchUnconfirmed:
		return "unconfirmed"
	}
	return "none"
}

// Result is the answer of a verb.
type Result struct {
	// Verdict is the last pass's: off, empty, merged, ejected, wait or block, and
	// redispatch from Enqueue. It is empty for a lone stop.
	Verdict string
	// Reason goes with a wait, a block or a redispatch.
	Reason string
	// Stop is the reason of a `stop` line.
	Stop string
	// ExitCode is the exit status of the v0.29.0 verb.
	ExitCode int
	// Lines are the machine lines, in order and without line ends.
	Lines []string
	// Merged are the pull requests this call landed, each proven on origin, and
	// Ejected the ones it ejected.
	Merged  []int
	Ejected []int
	// Unconfirmed are pull requests whose merge was sent and may have happened, but
	// is not proven. They are in none of the lines, comments and events of a merge.
	Unconfirmed []int
	// Dispatch is Enqueue's proof under a provider's own queue.
	Dispatch Dispatch
}

// Output is Lines as v0.29.0 prints them.
func (r Result) Output() string {
	if len(r.Lines) == 0 {
		return ""
	}
	return strings.Join(r.Lines, "\n") + "\n"
}

// Entry is one queued pull request.
type Entry struct {
	PR       int
	Head     string
	Eligible string
	Branch   string
	// Left counts how often it left the queue at this head, Timeouts the
	// candidates in a row that timed out with it.
	Left     int
	Timeouts int
	issue    int
}

// Mode is the effective merge.queue.
type Mode string

const (
	ModeOff         Mode = "off"
	ModeTalos       Mode = "talos"
	ModeProvider    Mode = "provider"
	ModeUnsupported Mode = "unsupported"
)

// Mode resolves merge.queue against vcs.provider. fallback names the provider
// when `native` falls back to the Talos queue because it has none of its own.
func (q *Queue) Mode() (mode Mode, fallback string) {
	p := q.provider()
	switch q.cfg("merge.queue") {
	case "talos":
		return ModeTalos, ""
	case "github":
		if p == "github" || p == "github-api" {
			return ModeProvider, ""
		}
		return ModeUnsupported, ""
	case "native":
		if p == "github" || p == "github-api" || p == "gitlab" {
			return ModeProvider, ""
		}
		return ModeTalos, p
	}
	return ModeOff, ""
}

func (q *Queue) provider() string {
	if p := q.cfg("vcs.provider"); p != "" {
		return p
	}
	return "github"
}

func (q *Queue) github() bool {
	p := q.provider()
	return p == "github" || p == "github-api"
}

// ── configuration ───────────────────────────────────────────────────────────

var configDefaults = map[string]string{
	"vcs.provider":                   "github",
	"merge.method":                   "squash",
	"merge.queue":                    "off",
	"merge.queue_ci":                 "pr",
	"merge.queue_batch":              "1",
	"merge.queue_parallel":           "1",
	"merge.queue_branch_prefix":      "talos/queue/",
	"merge.queue_timeout_factor":     "2",
	"merge.queue_retry":              "1",
	"merge.queue_lock":               "local",
	"merge.queue_lock_ttl_s":         "600",
	"merge.queue_precheck_timeout_s": "300",
	"markers.verify_authors":         "true",
	"events.path":                    "talos/events.jsonl",
	"roles.qa":                       "true",
	"verify.timeout_ms":              "600000",
}

// cfg is a key as v0.29.0 prints it: a list is one item per line.
func (q *Queue) cfg(key string) string {
	v, ok := q.opt.Lookup(key)
	if !ok || v == nil {
		return configDefaults[key]
	}
	return configText(v)
}

func configText(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		return strconv.FormatBool(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case []string:
		return strings.Join(t, "\n")
	case []any:
		items := make([]string, 0, len(t))
		for _, e := range t {
			items = append(items, configText(e))
		}
		return strings.Join(items, "\n")
	}
	return fmt.Sprint(v)
}

// cfgList is a list key without its empty items.
func (q *Queue) cfgList(key string) []string {
	return splitItems(q.cfg(key), "\n")
}

// cfgPaths is a list key that may also be given as JSON or with commas.
func (q *Queue) cfgPaths(key string) []string {
	raw := strings.TrimSpace(q.cfg(key))
	if raw == "" {
		return nil
	}
	var parsed []any
	if json.Unmarshal([]byte(raw), &parsed) == nil {
		return splitItems(configText(parsed), "\n")
	}
	if strings.Contains(raw, ",") {
		return splitItems(raw, ",")
	}
	return splitItems(raw, "\n")
}

func splitItems(s, sep string) []string {
	var out []string
	for _, e := range strings.Split(s, sep) {
		if e = strings.TrimSpace(e); e != "" {
			out = append(out, e)
		}
	}
	return out
}

// boundedInt accepts only digits, at most width of them, inside [min, max].
func boundedInt(s string, width, min, max int) (int, bool) {
	if s == "" || len(s) > width {
		return 0, false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < min || n > max {
		return 0, false
	}
	return n, true
}

var (
	shaRE        = regexp.MustCompile(`^[0-9a-f]{40}$`)
	refSafeRE    = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	memberRefRE  = regexp.MustCompile(`^(fix|feat|refactor|chore|docs|test|perf|ci|build|style)/issue-([0-9]+)(-|$)`)
	issueInRefRE = regexp.MustCompile(`/issue-([0-9]+)`)
)

func isSHA(s string) bool { return shaRE.MatchString(s) }

// validBranch refuses a branch name that Git would refuse, or could read as an
// option or as another ref.
func validBranch(b string) bool {
	if b == "" || b == "@" || b[0] == '-' || b[0] == '/' || strings.HasSuffix(b, "/") || strings.HasSuffix(b, ".") {
		return false
	}
	for _, bad := range []string{"..", "//", "@{", "~", "^", ":", "?", "*", "[", "\\"} {
		if strings.Contains(b, bad) {
			return false
		}
	}
	for _, c := range b {
		if c <= ' ' || c == 0x7f || unicode.IsSpace(c) {
			return false
		}
	}
	for _, part := range strings.Split(b, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return utf8.ValidString(b)
}

// ── output ──────────────────────────────────────────────────────────────────

const valueCap = 8192

func hiddenRune(c rune) bool {
	switch {
	case c >= 0x202A && c <= 0x202E, c >= 0x2066 && c <= 0x2069, c >= 0xE0000 && c <= 0xE007F:
		return true
	}
	switch c {
	case 0x200B, 0x200C, 0x200D, 0x200E, 0x200F, 0x061C, 0x2060, 0x00AD, 0x2028, 0x2029, 0xFEFF:
		return true
	}
	return false
}

// escape makes a value one inert line. cut is true when it was over the cap.
func escape(s string) (text string, cut bool) {
	var b strings.Builder
	n := 0
	for i := 0; i < len(s); {
		if n == valueCap {
			cut = true
			break
		}
		c, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case c == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, "\\x%02x", s[i])
		case c == '\\':
			b.WriteString(`\\`)
		case c < 32 || (c >= 0x7F && c <= 0x9F):
			fmt.Fprintf(&b, "\\x%02x", c)
		case hiddenRune(c) && c < 0x10000:
			fmt.Fprintf(&b, "\\u%04x", c)
		case hiddenRune(c):
			fmt.Fprintf(&b, "\\U%08x", c)
		default:
			b.WriteRune(c)
		}
		i += size
		n++
	}
	return strings.ReplaceAll(b.String(), "[truncated]", `\x5btruncated]`), cut
}

type pair struct{ key, value string }

func renderPairs(pairs []pair) []string {
	var lines, cuts []string
	for _, p := range pairs {
		text, cut := escape(p.value)
		if cut {
			text += "[truncated]"
			cuts = append(cuts, "warn reason=value-truncated key="+p.key)
		}
		sep := "="
		switch p.key {
		case "stop", "warn", "note", "wait":
			sep = " "
		}
		lines = append(lines, p.key+sep+text)
	}
	return append(lines, cuts...)
}

// ending carries a verb's end up to the function that prints it.
type ending struct {
	verdict string
	reason  string
	stop    string
	code    int
	// final: the pass was cleaned up already and only the verdict is left.
	final bool
	// silent: nothing more is printed, the last pass's verdict stands.
	silent bool
}

func (e *ending) Error() string {
	if e.stop != "" {
		return "queue: stop " + e.stop
	}
	return "queue: " + strings.TrimSpace(e.verdict+" "+e.reason)
}

func stopWith(reason string, code int) error { return &ending{stop: reason, code: code} }
func endWith(verdict, reason string) error   { return &ending{verdict: verdict, reason: reason} }

// session is one call of a verb.
type session struct {
	q     *Queue
	git   gitRepo
	pairs []pair
	res   Result
	// limited ends the verb on a rate limit; nil reads one as a failed call.
	limited func(text string) error

	enforce bool
	trusted map[string]bool

	// common is the shared Git directory, once it was looked up.
	common string

	rows   []Entry
	unread []int
	// unproven are the pull requests whose landing at their current head is not
	// confirmed. They are never queued.
	unproven []int
	counts   map[int]Entry
}

func (q *Queue) session() *session {
	return &session{q: q, git: newGitRepo(q.opt.Dir, q.opt.Env), counts: map[int]Entry{}}
}

func (s *session) emit(key, value string) { s.pairs = append(s.pairs, pair{key, value}) }

func (s *session) warn(reason string, detail ...string) {
	s.emit("warn", strings.Join(append([]string{"reason=" + reason}, detail...), " "))
}

func (s *session) print(lines ...string) {
	if len(lines) == 0 {
		return
	}
	s.res.Lines = append(s.res.Lines, lines...)
	_, _ = io.WriteString(s.q.opt.Stdout, strings.Join(lines, "\n")+"\n")
}

// flush prints what was collected, with the verdict first when there is one.
func (s *session) flush(verdict string) {
	pairs := s.pairs
	s.pairs = nil
	if verdict != "" {
		s.res.Verdict = verdict
		pairs = append([]pair{{"verdict", verdict}}, pairs...)
	}
	s.print(renderPairs(pairs)...)
}

func (s *session) diagnose(format string, args ...any) {
	_, _ = fmt.Fprintf(s.q.opt.Stderr, format+"\n", args...)
}

// relay writes a failed call's text to stderr, each line escaped.
func (s *session) relay(tag, text string) {
	for _, l := range strings.Split(text, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			msg, _ := escape(l)
			s.diagnose("note gate=%s msg=%s", tag, msg)
		}
	}
}

// conclude turns an ending into the printed answer of a verb that holds nothing.
func (s *session) conclude(ctx context.Context, err error) (Result, error) {
	var e *ending
	switch {
	case errors.As(err, &e) && e.stop != "":
		s.pairs = nil
		s.emit("stop", "reason="+e.stop)
		s.flush("")
		s.res.Stop, s.res.ExitCode = e.stop, e.code
		return s.res, nil
	case errors.As(err, &e):
		if e.reason != "" {
			s.emit("reason", e.reason)
			s.res.Reason = e.reason
		}
		s.res.ExitCode = e.code
		s.flush(e.verdict)
		return s.res, nil
	case err != nil:
		s.res.ExitCode = 1
		if cerr := ctx.Err(); cerr != nil {
			return s.res, cerr
		}
		return s.res, err
	}
	return s.res, nil
}

// ── provider calls ──────────────────────────────────────────────────────────

const (
	exitRateLimited  = 7
	exitUnclassified = 255
)

type reply struct {
	out  string
	code int
	text string
}

func exitCode(err error) int {
	var coded interface{ ExitCode() int }
	if errors.As(err, &coded) {
		if c := coded.ExitCode(); c > 0 {
			return c
		}
	}
	return exitUnclassified
}

// isAnswer: the exit statuses with which a verb answers instead of failing.
func isAnswer(verb string, code int) bool {
	switch verb {
	case "ref-checks-required", "rerun-ci":
		return code == 1 || code == 2
	case "pr-is-draft", "base-protection":
		return code == 1
	case "check-approval-sha":
		return code == 1 || code == 3
	case "cancel-ref-runs", "cancel-pr-runs":
		return code == 2
	}
	return false
}

// silentAnswer is an answer whose exit status is all it says.
var silentAnswer = regexp.MustCompile(`: exit status [0-9]+$`)

// do runs a verb and never ends the caller.
func (s *session) do(ctx context.Context, stdin []byte, verb string, args ...string) reply {
	out, err := s.q.opt.Client.Do(ctx, verb, args, stdin)
	rep := reply{out: strings.TrimRight(string(out), "\n")}
	if err != nil {
		rep.code, rep.text = exitCode(err), err.Error()
		// An answer that is not an ending may still say which check it means.
		if !isAnswer(verb, rep.code) || !silentAnswer.MatchString(rep.text) {
			s.relay(verb, rep.text)
		}
	}
	return rep
}

// call is do, but a rate limit ends the verb (when it has an answer for one) and
// so does a cancelled context.
func (s *session) call(ctx context.Context, stdin []byte, verb string, args ...string) (reply, error) {
	rep := s.do(ctx, stdin, verb, args...)
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	if rep.code == exitRateLimited && s.limited != nil {
		return rep, s.limited(rep.text)
	}
	return rep, nil
}

// softly reads rate limits as failed calls until the returned function runs.
func (s *session) softly() func() {
	was := s.limited
	s.limited = nil
	return func() { s.limited = was }
}

var resetRE = regexp.MustCompile(`(?:^|\s)rate-limited reset=([0-9]{1,12})(?:\s|$)`)

// retrySeconds is the time to the reset a rate-limited answer names, at least 1;
// 60 when it names none.
func (q *Queue) retrySeconds(text string) int64 {
	all := resetRE.FindAllStringSubmatch(text, -1)
	if len(all) == 0 {
		return 60
	}
	at, err := strconv.ParseInt(all[len(all)-1][1], 10, 64)
	if err != nil || at == 0 {
		return 60
	}
	if left := at - q.now().Unix(); left >= 1 {
		return left
	}
	return 1
}

// readTrust decides who may author a counted marker. false: the identity was
// refused and no author is configured, so nothing could be counted.
func (s *session) readTrust(ctx context.Context) (bool, error) {
	s.enforce, s.trusted = false, map[string]bool{}
	if s.q.cfg("markers.verify_authors") == "false" {
		return true, nil
	}
	for _, a := range s.q.cfgList("markers.trusted_authors") {
		s.trusted[a] = true
	}
	rep, err := s.call(ctx, nil, "current-user")
	if err != nil {
		return false, err
	}
	login := strings.TrimSpace(rep.out)
	switch {
	case rep.code == 0 && login != "":
		for _, l := range splitItems(rep.out, "\n") {
			s.trusted[l] = true
		}
	case rep.code == 0 || rep.code == 1:
		// The identity cannot be looked up: every marker counts, unless authors
		// are configured.
	default:
		s.enforce = true
	}
	if len(s.trusted) > 0 {
		s.enforce = true
	}
	return !s.enforce || len(s.trusted) > 0, nil
}

func (s *session) requireTrust(ctx context.Context) error {
	ok, err := s.readTrust(ctx)
	if err == nil && !ok {
		err = stopWith("trust-unverified", 1)
	}
	return err
}

// head is a pull request's current head; ok is false when it cannot be read.
func (s *session) head(ctx context.Context, pr int) (sha string, ok bool, err error) {
	rep, err := s.call(ctx, nil, "pr-head", strconv.Itoa(pr))
	if err != nil {
		return "", false, err
	}
	return rep.out, rep.code == 0 && isSHA(rep.out), nil
}

// marker reads a pull request's queue marker. ok is false when the comments
// cannot be read or parsed; code is the provider call's status.
func (s *session) marker(ctx context.Context, pr int) (m Marker, code int, ok bool, err error) {
	rep, err := s.call(ctx, nil, "read-comments", strconv.Itoa(pr))
	if err != nil || rep.code != 0 {
		return Marker{}, rep.code, false, err
	}
	var trusted func(string) bool
	if s.enforce {
		trusted = func(login string) bool { return s.trusted[login] }
	}
	m, perr := ParseMarker([]byte(rep.out), trusted)
	return m, 0, perr == nil, nil
}

func (s *session) upsert(ctx context.Context, pr int, body string) (reply, error) {
	return s.call(ctx, []byte(body), "upsert-pr-comment", strconv.Itoa(pr), "--marker", "queue", "--body-file", "-")
}

// queuedBody is the marker of a queued, building or merged pull request.
func queuedBody(base, head, eligible, state string, left, timeouts int) string {
	title := fmt.Sprintf("**Approved and waiting to merge into `%s`.** Talos merges it by itself when its turn comes.", base)
	if state == "merged." {
		title = fmt.Sprintf("**Merged into `%s`** by the merge queue.", base)
	}
	counts := ""
	if left > 0 {
		counts += fmt.Sprintf(" left=%d", left)
	}
	if timeouts > 0 {
		counts += fmt.Sprintf(" timeouts=%d", timeouts)
	}
	return fmt.Sprintf("%s\n\nqueue: base=%s head=%s eligible=%s%s\nState: %s\n", title, base, head, eligible, counts, state)
}

// say rewrites a marker inside a pass: a failed write is a warning.
func (s *session) say(ctx context.Context, base string, e Entry, state string) error {
	restore := s.softly()
	defer restore()
	rep, err := s.upsert(ctx, e.PR, queuedBody(base, e.Head, e.Eligible, state, e.Left, e.Timeouts))
	if err != nil {
		return err
	}
	if rep.code != 0 {
		s.warn("queue-comment-failed", fmt.Sprintf("pr=%d", e.PR))
	}
	return nil
}

type openPR struct {
	number int
	branch string
}

// openPRs are the open pull requests on base in a list-prs answer.
func openPRs(list, base string) ([]openPR, error) {
	dec := json.NewDecoder(strings.NewReader(list))
	dec.UseNumber()
	var items []any
	if err := dec.Decode(&items); err != nil {
		return nil, err
	}
	var out []openPR
	for _, it := range items {
		p, _ := it.(map[string]any)
		num, _ := p["number"].(json.Number)
		n, err := strconv.Atoi(num.String())
		if err != nil || n <= 0 {
			continue
		}
		if b, _ := p["baseRefName"].(string); b != base {
			continue
		}
		branch, _ := p["headRefName"].(string)
		if !refSafeRE.MatchString(branch) {
			branch = "-"
		}
		out = append(out, openPR{n, branch})
	}
	return out, nil
}

// load reads the queue back from the provider into rows, oldest eligible first
// and a tie by number, so the order is the same on every read. false leaves rows
// as they were: a list or a head could not be read, or no marker at all could.
func (s *session) load(ctx context.Context, base string) (bool, error) {
	s.unread, s.unproven = nil, nil
	held, known := s.heldLandings(ctx, base)
	if err := ctx.Err(); err != nil || !known {
		return false, err
	}
	rep, err := s.call(ctx, nil, "list-prs")
	if err != nil || rep.code != 0 {
		return false, err
	}
	prs, perr := openPRs(rep.out, base)
	if perr != nil {
		return false, nil
	}
	read := false
	rows := []Entry{}
	for _, p := range prs {
		head, ok, err := s.head(ctx, p.number)
		if err != nil || !ok {
			return false, err
		}
		m, code, ok, err := s.marker(ctx, p.number)
		if err != nil {
			return false, err
		}
		if !ok || m.Kind == MarkerCorrupt {
			if code == exitRateLimited {
				return false, nil
			}
			s.unread = append(s.unread, p.number)
			continue
		}
		read = true
		if isHeld(held, p.number, head) || (m.Kind == MarkerUnconfirmed && m.Base == base && m.Head == head) {
			s.unproven = append(s.unproven, p.number)
			continue
		}
		if m.Kind != MarkerQueued || m.Base != base || m.Head != head {
			continue
		}
		e := Entry{PR: p.number, Head: head, Eligible: m.Eligible, Branch: p.branch, Left: m.Left, Timeouts: m.Timeouts}
		if g := issueInRefRE.FindStringSubmatch(p.branch); g != nil {
			if n, err := strconv.Atoi(g[1]); err == nil {
				e.issue = n
			}
		}
		rows = append(rows, e)
	}
	if !read && len(s.unread) > 0 {
		return false, nil
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Eligible != rows[j].Eligible {
			return rows[i].Eligible < rows[j].Eligible
		}
		return rows[i].PR < rows[j].PR
	})
	s.rows = rows
	s.counts = make(map[int]Entry, len(rows))
	for _, e := range rows {
		s.counts[e.PR] = e
	}
	return true, nil
}

// baseBranch is base_branch, else origin's default branch, else main.
func (s *session) baseBranch(ctx context.Context) (string, error) {
	b := s.q.cfg("base_branch")
	if b == "" {
		if out, code := s.git.run(ctx, "symbolic-ref", "-q", "refs/remotes/origin/HEAD"); code == 0 {
			b = strings.TrimPrefix(out, "refs/remotes/origin/")
		}
	}
	if b == "" {
		b = "main"
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !validBranch(b) {
		s.diagnose("talos: base_branch is not a branch name")
		return "", stopWith("config-unreadable", 1)
	}
	return b, nil
}

func (s *session) stage(ctx context.Context, e StageEvent) {
	if s.q.opt.Stage == nil {
		return
	}
	if err := s.q.opt.Stage(ctx, e); err != nil {
		s.relay("hook", err.Error())
	}
}

// ── the marker comment ──────────────────────────────────────────────────────

const queueMark = "<!-- talos:queue -->"

// MarkerKind is what a pull request's queue marker says.
type MarkerKind string

const (
	MarkerNone    MarkerKind = "none"
	MarkerCorrupt MarkerKind = "corrupt"
	MarkerQueued  MarkerKind = "ok"
	MarkerEjected MarkerKind = "ejected"
	// MarkerUnconfirmed: a merge at Head was sent and is not proven. v0.29.0 reads
	// this marker as corrupt, so it does not queue the pull request either.
	MarkerUnconfirmed MarkerKind = "unconfirmed"
)

// Marker is a pull request's newest trusted talos:queue comment.
type Marker struct {
	Kind     MarkerKind
	Base     string
	Head     string
	Eligible string
	// Left is how often it left the queue at this head. An ejected marker that
	// names a leave and holds no count, as older ones do, is 1.
	Left     int
	Timeouts int
	// State, Position and Candidate are the State line's; State is empty when the
	// comment says none.
	State     string
	Position  int
	Candidate string
	// LeaveReason is "merge conflict", "apply failed" or "held by" when an ejected
	// marker is a leave and not a failed check.
	LeaveReason string
	// Failure is "precheck" or "timeout" for an eject without a red candidate, and
	// FailedSHA the candidate commit a failing check names.
	Failure   string
	FailedSHA string
	// Commit is the commit an unconfirmed landing was said to be, if one was named.
	Commit string
}

var (
	stampRE      = regexp.MustCompile(`^([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(?:\.([0-9]+))?(Z|[+-][0-9]{2}:?[0-9]{2})?$`)
	queuedLineRE = regexp.MustCompile(`^queue: base=(\S+) head=([0-9a-f]{40}) eligible=([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z)(?: left=([0-9]+))?(?: timeouts=([0-9]+))?$`)
	ejectLineRE  = regexp.MustCompile(`^queue: ejected base=(\S+) head=([0-9a-f]{40})(?: left=([0-9]+))?$`)
	unprovenRE   = regexp.MustCompile(`^queue: unconfirmed base=(\S+) head=([0-9a-f]{40}) commit=([0-9a-f]{40}|-)$`)
	stateLineRE  = regexp.MustCompile("^State: (queued|building|merged)(?:, position ([0-9]+))?(?:, in candidate `([A-Za-z0-9._/-]+)`)?\\.")
	leaveLineRE  = regexp.MustCompile(`^State: ejected\. Reason: (merge conflict|apply failed|held by)\b`)
	failedRefRE  = regexp.MustCompile(`^Failing check: .* on candidate \S+ at ([0-9a-f]{40}):(?: \S*)?$`)
	precheckRE   = regexp.MustCompile(`^Failing check: merge\.queue_precheck \(exit [0-9]+\) on the local cut of #`)
)

const cloudFooter = "_Generated by [Claude Code](https://claude.ai/code)_"

// commentLines are a comment's lines without the cloud session footer.
func commentLines(body string) []string {
	trim := func(s string) string { return strings.TrimRightFunc(s, unicode.IsSpace) }
	ls := strings.Split(trim(strings.ReplaceAll(body, "\r\n", "\n")), "\n")
	if n := len(ls); n >= 2 && strings.TrimSpace(ls[n-1]) == cloudFooter {
		i := n - 2
		for i >= 0 && strings.TrimSpace(ls[i]) == "" {
			i--
		}
		if i >= 0 && strings.TrimSpace(ls[i]) == "---" {
			ls = strings.Split(trim(strings.Join(ls[:i], "\n")), "\n")
		}
	}
	return ls
}

// writtenAt is when a comment was last written, in microseconds.
func writtenAt(c map[string]any) (int64, bool) {
	for _, k := range []string{"updatedAt", "updated_at", "createdAt"} {
		v, _ := c[k].(string)
		if v == "" {
			continue
		}
		m := stampRE.FindStringSubmatch(strings.TrimSpace(v))
		if m == nil {
			return 0, false
		}
		zone := strings.Replace(m[3], ":", "", 1)
		if zone == "" || zone == "Z" {
			zone = "+0000"
		}
		t, err := time.Parse("2006-01-02T15:04:05-0700", m[1]+zone)
		if err != nil {
			return 0, false
		}
		micros, err := strconv.ParseInt((m[2] + "000000")[:6], 10, 64)
		if err != nil {
			return 0, false
		}
		return t.Unix()*1000000 + micros, true
	}
	return 0, false
}

// cappedCount reads a counter; anything over 99 is 99.
func cappedCount(s string) int {
	if s == "" {
		return 0
	}
	n, err := strconv.Atoi(s)
	if err != nil || n > 99 {
		return 99
	}
	return n
}

// ParseMarker reads the queue marker out of a read-comments answer. trusted says
// whether a login may author one; nil counts every author. The newest marker is
// the one written last, a tie going to the later one in read order; when any
// marker's time is missing or unreadable it is the last in read order.
func ParseMarker(comments []byte, trusted func(login string) bool) (Marker, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(comments, &doc); err != nil {
		return Marker{}, err
	}
	var items []json.RawMessage
	if err := json.Unmarshal(doc["comments"], &items); err != nil {
		return Marker{}, fmt.Errorf("queue: comments: %w", err)
	}
	if items == nil {
		return Marker{}, errors.New("queue: the answer holds no comment list")
	}
	type candidate struct {
		at    int64
		timed bool
		lines []string
	}
	var marks []candidate
	for _, raw := range items {
		var c map[string]any
		if json.Unmarshal(raw, &c) != nil {
			continue
		}
		body, ok := c["body"].(string)
		if !ok {
			continue
		}
		if trusted != nil {
			author, _ := c["author"].(map[string]any)
			login, _ := author["login"].(string)
			if !trusted(login) {
				continue
			}
		}
		ls := commentLines(body)
		if strings.TrimSpace(ls[len(ls)-1]) != queueMark {
			continue
		}
		at, timed := writtenAt(c)
		marks = append(marks, candidate{at, timed, ls})
	}
	if len(marks) == 0 {
		return Marker{Kind: MarkerNone}, nil
	}
	newest, ordered := 0, true
	for i, m := range marks {
		ordered = ordered && m.timed
		if m.at >= marks[newest].at {
			newest = i
		}
	}
	if !ordered {
		newest = len(marks) - 1
	}
	return parseMarkerLines(marks[newest].lines), nil
}

func parseMarkerLines(ls []string) Marker {
	// The quoted log under the first fence is never data.
	for i, l := range ls {
		if strings.HasPrefix(l, "```") {
			ls = ls[:i]
			break
		}
	}
	m := Marker{Kind: MarkerCorrupt}
	var data, failed []string
	for _, l := range ls {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "queue:") {
			data = append(data, l)
		}
		if g := stateLineRE.FindStringSubmatch(l); g != nil && m.State == "" {
			m.State, m.Candidate = g[1], g[3]
			m.Position, _ = strconv.Atoi(g[2])
		}
		if g := failedRefRE.FindStringSubmatch(l); g != nil {
			failed = append(failed, g[1])
		}
	}
	if len(data) != 1 {
		return m
	}
	if g := ejectLineRE.FindStringSubmatch(data[0]); g != nil {
		m.Kind, m.Base, m.Head, m.Left = MarkerEjected, g[1], g[2], cappedCount(g[3])
		if len(failed) == 1 {
			m.FailedSHA = failed[0]
		}
		for _, l := range ls {
			l = strings.TrimSpace(l)
			if r := leaveLineRE.FindStringSubmatch(l); r != nil && m.LeaveReason == "" {
				m.LeaveReason = r[1]
				if g[3] == "" {
					m.Left = 1
				}
			}
			if m.Failure == "" && precheckRE.MatchString(l) {
				m.Failure = "precheck"
			}
		}
		for _, l := range ls {
			if m.Failure == "" && strings.HasPrefix(strings.TrimSpace(l), "Failing check: candidate timeout:") {
				m.Failure = "timeout"
			}
		}
		return m
	}
	if g := unprovenRE.FindStringSubmatch(data[0]); g != nil {
		m.Kind, m.Base, m.Head, m.Commit = MarkerUnconfirmed, g[1], g[2], strings.TrimPrefix(g[3], "-")
		return m
	}
	g := queuedLineRE.FindStringSubmatch(data[0])
	if g == nil {
		return m
	}
	if _, err := time.Parse("2006-01-02T15:04:05Z", g[3]); err != nil {
		return m
	}
	m.Kind, m.Base, m.Head, m.Eligible = MarkerQueued, g[1], g[2], g[3]
	m.Left, m.Timeouts = cappedCount(g[4]), cappedCount(g[5])
	return m
}

// ReadMarker reads one pull request's marker with the configured trust.
func (q *Queue) ReadMarker(ctx context.Context, pr int) (Marker, error) {
	s := q.session()
	ok, err := s.readTrust(ctx)
	if err != nil {
		return Marker{}, err
	}
	if !ok {
		return Marker{}, errors.New("queue: no marker author can be trusted")
	}
	m, code, ok, err := s.marker(ctx, pr)
	if err != nil {
		return Marker{}, err
	}
	if !ok {
		return Marker{}, fmt.Errorf("queue: the comments of #%d cannot be read (exit %d)", pr, code)
	}
	return m, nil
}

// ── list and status ─────────────────────────────────────────────────────────

// Verb is the command line form: list, status or run, and nothing else.
func (q *Queue) Verb(ctx context.Context, args ...string) (Result, error) {
	if len(args) == 1 {
		switch args[0] {
		case "list":
			return q.List(ctx)
		case "status":
			return q.Status(ctx)
		case "run":
			return q.Run(ctx)
		}
	}
	return q.session().conclude(ctx, stopWith("usage", 2))
}

// Entries is the queue in landing order. unread are the pull requests whose
// marker cannot be read, or says that a landing at this head is not confirmed, and
// which are therefore left out.
func (q *Queue) Entries(ctx context.Context) (entries []Entry, unread []int, err error) {
	s := q.session()
	if err := s.open(ctx); err != nil {
		return nil, nil, err
	}
	return s.rows, append(s.unread, s.unproven...), nil
}

func (s *session) open(ctx context.Context) error {
	base, err := s.baseBranch(ctx)
	if err != nil {
		return err
	}
	if err := s.requireTrust(ctx); err != nil {
		return err
	}
	ok, err := s.load(ctx, base)
	if err == nil && !ok {
		err = stopWith("queue-state-unverified", 1)
	}
	return err
}

func (s *session) unreadLines() []string {
	var out []string
	for _, p := range s.unread {
		out = append(out, fmt.Sprintf("skipped pr=%d reason=marker-unreadable", p))
	}
	for _, p := range s.unproven {
		out = append(out, fmt.Sprintf("skipped pr=%d reason=landing-unverified", p))
	}
	return out
}

// List prints one `queued pr=<n> head=<sha> eligible=<ts>` line per queued pull
// request, in queue order. A queue that cannot be read is a lone stop.
func (q *Queue) List(ctx context.Context) (Result, error) {
	s := q.session()
	if err := s.open(ctx); err != nil {
		return s.conclude(ctx, err)
	}
	var lines []string
	for _, e := range s.rows {
		lines = append(lines, fmt.Sprintf("queued pr=%d head=%s eligible=%s", e.PR, e.Head, e.Eligible))
	}
	s.print(append(lines, s.unreadLines()...)...)
	return s.res, nil
}

// Status prints one `position=<n> pr=<n> state=<queued|building>
// candidate=<branch|->` line per queued pull request. It writes nothing.
func (q *Queue) Status(ctx context.Context) (Result, error) {
	s := q.session()
	if err := s.open(ctx); err != nil {
		return s.conclude(ctx, err)
	}
	var lines []string
	for i, e := range s.rows {
		m, _, ok, err := s.marker(ctx, e.PR)
		if err != nil {
			return s.conclude(ctx, err)
		}
		if !ok {
			return s.conclude(ctx, stopWith("queue-state-unverified", 1))
		}
		state, cand := m.State, "-"
		if state == "" {
			state = "queued"
		}
		if state == "building" && m.Candidate != "" {
			cand = m.Candidate
		}
		lines = append(lines, fmt.Sprintf("position=%d pr=%d state=%s candidate=%s", i+1, e.PR, state, cand))
	}
	s.print(append(lines, s.unreadLines()...)...)
	return s.res, nil
}

// ── enqueue ─────────────────────────────────────────────────────────────────

// EnqueueRequest names a pull request that passed every merge gate at Head.
type EnqueueRequest struct {
	PR    int
	Issue int
	// Head is the head the gate read before it checked the approvals. The marker,
	// or the provider's queue, is bound to it and it is never read again here.
	Head string
}

var (
	markerWriteRE = regexp.MustCompile(`(?:^|\s)comment=(created|updated|unchanged)(?:\s|$)`)
	providerAckRE = regexp.MustCompile(`(?m)^(?:Queued PR #([0-9]+)|PR #([0-9]+) already queued|PR #([0-9]+) merged by the merge train)\s*$`)
)

// Enqueue is the last step of the merge gate: it never merges. Under the Talos
// queue it writes the marker; under a provider's own queue it hands the pull
// request over, and says `provider-queued` only when the provider confirmed it.
// With merge.queue off it answers verdict=off and the caller merges directly.
func (q *Queue) Enqueue(ctx context.Context, req EnqueueRequest) (Result, error) {
	s := q.session()
	s.limited = func(text string) error {
		s.emit("reason", "rate-limited")
		s.res.Reason = "rate-limited"
		s.emit("retry_after_s", strconv.FormatInt(q.retrySeconds(text), 10))
		return endWith("wait", "")
	}
	if req.PR <= 0 || req.Issue <= 0 {
		return s.conclude(ctx, stopWith("usage", 2))
	}
	if !isSHA(req.Head) {
		return s.conclude(ctx, stopWith("head-unresolved", 1))
	}
	mode, fallback := q.Mode()
	if fallback != "" {
		s.emit("note", "merge.queue: native: vcs.provider "+fallback+" has no native merge queue; using merge.queue: talos")
	}
	var err error
	switch mode {
	case ModeTalos:
		err = s.enqueueMarker(ctx, req)
	case ModeProvider:
		err = s.enqueueProvider(ctx, req)
	case ModeUnsupported:
		err = endWith("block", "merge-queue-unsupported")
	default:
		err = endWith("off", "")
	}
	return s.conclude(ctx, err)
}

func (s *session) enqueueMarker(ctx context.Context, req EnqueueRequest) error {
	base, err := s.baseBranch(ctx)
	if err != nil {
		return err
	}
	if err := s.requireTrust(ctx); err != nil {
		return err
	}
	m, _, ok, err := s.marker(ctx, req.PR)
	if err != nil {
		return err
	}
	if !ok {
		return stopWith("comments-unreadable", 1)
	}
	held, known := s.heldLandings(ctx, base)
	if err := ctx.Err(); err != nil {
		return err
	}
	same := m.Base == base && m.Head == req.Head
	left := 0
	switch {
	case !known:
		return endWith("wait", "queue-state-unverified")
	case isHeld(held, req.PR, req.Head) || (m.Kind == MarkerUnconfirmed && same):
		// This head may be on the base already: it is not queued a second time.
		s.warn("landing-unverified", fmt.Sprintf("pr=%d", req.PR))
		return endWith("wait", "queue-state-unverified")
	case m.Kind == MarkerCorrupt:
		return endWith("wait", "queue-state-unverified")
	case m.Kind == MarkerQueued && same:
		return endWith("wait", "queued")
	case m.Kind == MarkerEjected && same:
		if m.LeaveReason == "" {
			return endWith("redispatch", "queue-ejected")
		}
		if left = m.Left; left >= 2 {
			return s.blockTwiceLeft(ctx, req, base, m.LeaveReason)
		}
	}
	state := "queued."
	if ok, err := s.loadSoftly(ctx, base); err != nil {
		return err
	} else if ok {
		n := 1
		for _, e := range s.rows {
			if e.PR != req.PR {
				n++
			}
		}
		state = fmt.Sprintf("queued, position %d.", n)
	}
	// A failed policy read must not leave behind a newly eligible marker.
	ci, err := s.queueCI(ctx, base)
	if err != nil {
		return err
	}
	eligible := s.q.now().UTC().Format("2006-01-02T15:04:05Z")
	rep, err := s.upsert(ctx, req.PR, queuedBody(base, req.Head, eligible, state, left, 0))
	if err != nil {
		return err
	}
	ack := markerWriteRE.FindStringSubmatch(rep.out)
	switch {
	case rep.code == 2:
		return stopWith("unsupported-verb:upsert-pr-comment", 1)
	case rep.code != 0 || ack == nil:
		return endWith("wait", "queue-state-unverified")
	case ack[1] != "unchanged":
		s.stage(ctx, StageEvent{Event: "queue_enqueue", Issue: req.Issue, PR: req.PR, SHA: req.Head, CI: ci})
	}
	return endWith("wait", "queued")
}

// loadSoftly loads the queue for the marker's position. It is best effort: a rate
// limit costs the position and never the marker.
func (s *session) loadSoftly(ctx context.Context, base string) (bool, error) {
	restore := s.softly()
	defer restore()
	return s.load(ctx, base)
}

func (s *session) blockTwiceLeft(ctx context.Context, req EnqueueRequest, base, reason string) error {
	pr := strconv.Itoa(req.PR)
	if s.do(ctx, nil, "label-pr", pr, "--add", "pipeline:blocked").code != 0 {
		s.warn("label-failed")
	}
	body := fmt.Sprintf("**Merge queue:** PR #%d left the queue twice at head `%s` on base `%s` (last reason: %s), so Talos does not queue it again at this head. Push a fix or sync it with `%s` (a new head), then remove `pipeline:blocked`.\n",
		req.PR, req.Head, base, reason, base)
	if s.do(ctx, []byte(body), "comment-pr", pr, "--body-file", "-").code != 0 {
		s.warn("comment-failed")
	}
	if s.q.opt.Notify != nil {
		n := Notice{Kind: "blocked", Issue: req.Issue, PR: req.PR, Message: fmt.Sprintf("PR #%d left the merge queue twice at one head", req.PR)}
		if err := s.q.opt.Notify(ctx, n); err != nil {
			s.relay("notify", err.Error())
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return endWith("block", "queue-left-twice")
}

func (s *session) enqueueProvider(ctx context.Context, req EnqueueRequest) error {
	rep, err := s.call(ctx, nil, "enqueue-pr", strconv.Itoa(req.PR), "--sha", req.Head)
	if err != nil {
		s.res.Dispatch = DispatchUnconfirmed
		return err
	}
	switch rep.code {
	case 0:
		for _, g := range providerAckRE.FindAllStringSubmatch(rep.out, -1) {
			if g[1]+g[2]+g[3] == strconv.Itoa(req.PR) {
				s.res.Dispatch = DispatchConfirmed
				return endWith("wait", "provider-queued")
			}
		}
	case 2:
		s.res.Dispatch = DispatchRejected
		return endWith("block", "merge-queue-unsupported")
	case 3:
		s.res.Dispatch = DispatchRejected
		return endWith("block", "merge-queue-disabled")
	case 4:
		s.res.Dispatch = DispatchRejected
		return endWith("wait", "provider-dropped")
	}
	s.res.Dispatch = DispatchUnconfirmed
	return endWith("wait", "enqueue-failed")
}

// queueCI is the effective merge.queue_ci, `pr` or `candidate`. Only the
// standalone resolver falls back to `pr` on an unknown setting.
func (s *session) queueCI(ctx context.Context, base string) (string, error) {
	q := s.q
	if resolve := q.opt.QueueCI; resolve != nil {
		mode, protected, err := resolve(ctx, base)
		if err != nil {
			return "", err
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if mode != "pr" && mode != "candidate" {
			return "", errors.New("queue: invalid effective merge.queue_ci")
		}
		if protected {
			s.emit("note", "reason=queue-ci-protected base="+base)
		}
		return mode, nil
	}
	switch key := strings.ToLower(q.cfg("merge.queue_ci")); key {
	case "candidate":
	case "", "pr":
		return "pr", nil
	default:
		s.diagnose("pipeline: merge.queue_ci: unknown value, reading it as pr (use pr or candidate)")
		return "pr", nil
	}
	if mode, _ := q.Mode(); mode != ModeTalos {
		s.diagnose("pipeline: merge.queue_ci ignored: merge.queue is not talos, so there is no Talos merge queue")
		return "pr", nil
	}
	draft, err := q.draftPRs(ctx)
	if cerr := ctx.Err(); cerr != nil {
		return "", cerr
	}
	if err != nil || !draft {
		s.diagnose("pipeline: merge.queue_ci ignored: pr.draft is off, so there is no draft window")
		return "pr", nil
	}
	if strings.ToLower(q.cfg("roles.qa")) == "false" {
		s.diagnose("pipeline: merge.queue_ci ignored: roles.qa is off, so there is no QA stage")
		return "pr", nil
	}
	rep := s.do(ctx, nil, "base-protection", base)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if (rep.code == 0 && rep.out == "open") || rep.out == "checks-bypass" {
		return "candidate", nil
	}
	s.emit("note", "reason=queue-ci-protected base="+base)
	return "pr", nil
}

// draftPRs is the effective pr.draft. Without the caller's answer the keys alone
// decide; v0.29.0 also reads the repository's workflow files.
func (q *Queue) draftPRs(ctx context.Context) (bool, error) {
	if q.opt.DraftPRs != nil {
		return q.opt.DraftPRs(ctx)
	}
	if strings.ToLower(q.cfg("pr.draft")) == "false" {
		return false, nil
	}
	p := strings.ToLower(q.provider())
	return p != "github-api" && p != "file", nil
}

// labelNames are the label names of a view-pr or view-issue object.
func labelNames(object string) ([]string, bool) {
	var doc map[string]any
	if json.Unmarshal([]byte(object), &doc) != nil || doc == nil {
		return nil, false
	}
	items, ok := doc["labels"].([]any)
	if !ok {
		return nil, false
	}
	// An explicit empty list proves absence. Nil means unread at landing.
	out := make([]string, len(items))
	for i, it := range items {
		name, _ := it.(string)
		if o, isObject := it.(map[string]any); isObject {
			name, _ = o["name"].(string)
		}
		if strings.TrimSpace(name) == "" || strings.ContainsAny(name, "\r\n\x00") {
			return nil, false
		}
		out[i] = name
	}
	return out, true
}

func contains(list []string, item string) bool {
	for _, e := range list {
		if e == item {
			return true
		}
	}
	return false
}

// ── text that goes on a pull request ────────────────────────────────────────

var secretShapes = []struct {
	name string
	re   *regexp.Regexp
}{
	{"slack-token", regexp.MustCompile(`()xox[abposr]-[A-Za-z0-9-]{8,}`)},
	{"slack-webhook", regexp.MustCompile(`()hooks\.slack\.com/services/[A-Za-z0-9]+/[A-Za-z0-9]+/[A-Za-z0-9]{20,}`)},
	{"discord-webhook", regexp.MustCompile(`()discord(?:app)?\.com/api/(?:v[0-9]+/)?webhooks/[0-9]+/[A-Za-z0-9_-]{20,}`)},
	{"teams-webhook", regexp.MustCompile(`()office(?:365)?\.com/webhook(?:b2)?/[0-9A-Fa-f]{8}-[0-9A-Fa-f-]{20,}`)},
	{"github-token", regexp.MustCompile(`()gh[pousr]_[A-Za-z0-9]{20,}`)},
	{"github-pat", regexp.MustCompile(`()github_pat_[A-Za-z0-9_]{20,}`)},
	{"gitlab-pat", regexp.MustCompile(`()glpat-[A-Za-z0-9_-]{20,}`)},
	{"openai-key", regexp.MustCompile(`(^|[^A-Za-z0-9_-])sk-[A-Za-z0-9_-]{20,}`)},
	{"aws-access-key", regexp.MustCompile(`()AKIA[0-9A-Z]{16}`)},
	{"private-key", regexp.MustCompile(`()-----BEGIN [A-Z ]*PRIVATE KEY`)},
	{"nostr-nsec", regexp.MustCompile(`()nsec1[02-9ac-hj-np-z]{16,}`)},
}

var (
	ansiRE    = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b[@-_]`)
	controlRE = regexp.MustCompile(`[\x00-\x08\x0a-\x1f\x7f-\x{9f}]`)
	inert     = strings.NewReplacer("<!--", "<!- -", "-->", "- ->", "```", "` ` `")
)

const (
	precheckTailLines = 20
	precheckTailBytes = 1 << 20
)

// inertTail is the end of a command's output, safe to quote in a comment: no
// control character, no HTML comment, no fence, no secret-shaped value.
func inertTail(out []byte) string {
	cut := len(out) > precheckTailBytes
	if cut {
		out = out[len(out)-precheckTailBytes:]
	}
	text := strings.TrimRight(string(bytes.ToValidUTF8(out, []byte("\uFFFD"))), "\n")
	raw := strings.Split(text, "\n")
	if cut {
		raw = raw[1:]
	}
	if len(raw) > precheckTailLines {
		raw = raw[len(raw)-precheckTailLines:]
	}
	var b strings.Builder
	for _, l := range raw {
		l = controlRE.ReplaceAllString(ansiRE.ReplaceAllString(strings.ReplaceAll(l, "\t", " "), ""), "")
		for _, s := range secretShapes {
			l = s.re.ReplaceAllString(l, "${1}[redacted "+s.name+"]")
		}
		l = strings.TrimRightFunc(l, unicode.IsSpace)
		if r := []rune(l); len(r) > 300 {
			l = string(r[:300])
		}
		if l = inert.Replace(l); l != "" {
			b.WriteString(l + "\n")
		}
	}
	if b.Len() == 0 {
		return "(no output)\n"
	}
	return b.String()
}

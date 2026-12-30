package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ── bounded read verbs ───────────────────────────────────────────────────────

const (
	defaultPhaseDeadline = 120 * time.Second
	defaultCallTimeout   = 180 * time.Second
	rateLimitedCode      = 7
	maxPRLines           = 40 // bounds the per-PR reads: only the lowest-numbered PRs are looked up
	minBlockLines        = 3  // and never fewer than this
)

// readVerbs is every verb this package may send. None of them writes in the
// form the router uses it.
var readVerbs = []string{
	"list-prs", "list-issues", "list-assignees", "list-needs-owner", "list-sprint",
	"pr-head", "pr-is-draft", "pr-files", "pr-mergeable", "pr-checks-required",
	"check-approval-sha", "required-roles", "view-issue", "has-spec", "read-attempt",
	"check-attempt", "batch-members",
}

// Reads is how the router reaches the provider.
type Reads struct {
	Client Client

	// Diagnostics returns the stderr text of the last verb that succeeded. Two
	// facts travel only there: that a list was capped, and that the authors of
	// owner replies could not be verified. Without it no list reads as capped,
	// and an answered owner question reads as unverified, never as answered.
	Diagnostics func() string

	// PhaseDeadline bounds one read phase (120 s when zero). A collect has two
	// phases, its lists and its per-PR reads, and the sprint is a third.
	PhaseDeadline time.Duration
	// CallTimeout bounds one verb (180 s when zero).
	CallTimeout time.Duration

	// RequeueStuckChecks sends pr-checks-required as v0.29.0 does. On Azure
	// DevOps that form may requeue a stuck policy evaluation, which is a write.
	// When false the router adds --no-requeue, which only reads.
	RequeueStuckChecks bool
}

// CollectError is a failed collect. Nothing is known about the state then.
type CollectError struct {
	Message string
	Read    string // the verb that failed, or ""
	Cause   string // deadline, auth, failed or invalid
}

func (e *CollectError) Error() string { return "pipeline-status-file: " + e.Message }

// Detail is `<read>:<cause>`, or "" when no read is to blame.
func (e *CollectError) Detail() string {
	if e.Read == "" {
		return ""
	}
	return e.Read + ":" + e.Cause
}

// RateLimited is a read verb that met the provider's rate limit: not a failed
// read, a wait. Reset is an epoch, 0 when the provider named none.
type RateLimited struct{ Reset int64 }

func (e *RateLimited) Error() string {
	return "rate-limited reset=" + strconv.FormatInt(e.Reset, 10)
}

type timeoutError struct {
	verb  string
	phase bool // the phase was over before the verb started
}

func (e *timeoutError) Error() string {
	if e.phase {
		return "router: the read phase was over before " + e.verb
	}
	return "router: " + e.verb + " timed out"
}

// notRunError is a verb with no exit code: it never answered.
type notRunError struct {
	verb string
	err  error
}

func (e *notRunError) Error() string { return "router: could not run " + e.verb + ": " + e.err.Error() }
func (e *notRunError) Unwrap() error { return e.err }

type reply struct {
	code     int
	out, err string
}

// phase is one read phase with its own deadline.
type phase struct {
	parent context.Context
	ctx    context.Context
	reads  *Reads
}

func (r *Reads) deadline() time.Duration {
	if r.PhaseDeadline > 0 {
		return r.PhaseDeadline
	}
	return defaultPhaseDeadline
}

func (r *Reads) begin(ctx context.Context) (*phase, context.CancelFunc) {
	bounded, cancel := context.WithTimeout(ctx, r.deadline())
	return &phase{parent: ctx, ctx: bounded, reads: r}, cancel
}

// run sends one read verb. The error is a timeoutError, a notRunError or the
// caller's own cancelled context; an exit code is a reply, not an error.
func (p *phase) run(verb string, args ...string) (reply, error) {
	if !slices.Contains(readVerbs, verb) {
		return reply{}, fmt.Errorf("router: %s is not a read verb", verb)
	}
	if err := p.parent.Err(); err != nil {
		return reply{}, err
	}
	if p.ctx.Err() != nil {
		return reply{}, &timeoutError{verb: verb, phase: true}
	}
	limit := p.reads.CallTimeout
	if limit <= 0 {
		limit = defaultCallTimeout
	}
	ctx, cancel := context.WithTimeout(p.ctx, limit)
	defer cancel()
	raw, err := p.reads.Client.Do(ctx, verb, args, nil)
	out := strings.ToValidUTF8(string(raw), "\uFFFD")
	if err == nil {
		r := reply{out: out}
		if p.reads.Diagnostics != nil {
			r.err = p.reads.Diagnostics()
		}
		return r, nil
	}
	if parentErr := p.parent.Err(); parentErr != nil {
		return reply{}, parentErr
	}
	if ctx.Err() != nil {
		return reply{}, &timeoutError{verb: verb}
	}
	var coded interface{ ExitCode() int }
	if !errors.As(err, &coded) {
		return reply{}, &notRunError{verb: verb, err: err}
	}
	code := coded.ExitCode()
	if code == 0 { // an error is never a success
		code = 1
	}
	return reply{code: code, out: out, err: stderrOf(err)}, nil
}

func stderrOf(err error) string {
	var s interface{ Stderr() string }
	if errors.As(err, &s) {
		return s.Stderr()
	}
	var b interface{ Stderr() []byte }
	if errors.As(err, &b) {
		return string(b.Stderr())
	}
	return err.Error()
}

// must sends a verb whose answer the caller needs: a timeout, a verb that did
// not run and a rate limit all end the collect. An exit code is still a reply.
func (p *phase) must(verb string, args ...string) (reply, error) {
	r, err := p.run(verb, args...)
	var late *timeoutError
	var dead *notRunError
	switch {
	case errors.As(err, &late):
		seconds := int(p.reads.deadline() / time.Second)
		msg := fmt.Sprintf("the read verb %s timed out (read deadline %ds)", verb, seconds)
		if late.phase {
			msg = fmt.Sprintf("the GitHub read phase passed its %ds deadline", seconds)
		}
		return reply{}, &CollectError{Message: msg, Read: verb, Cause: "deadline"}
	case errors.As(err, &dead):
		return reply{}, &CollectError{Message: "could not run the read verb " + verb, Read: verb, Cause: "failed"}
	case err != nil:
		return reply{}, err
	case r.code == rateLimitedCode:
		return reply{}, &RateLimited{Reset: rateLimitReset(r.err)}
	}
	return r, nil
}

// optional sends a verb whose missing answer changes nothing the caller relies
// on. Any failure is exit code 1; only a cancelled context is an error.
func (p *phase) optional(verb string, args ...string) (reply, error) {
	r, err := p.run(verb, args...)
	if err == nil {
		return r, nil
	}
	var late *timeoutError
	var dead *notRunError
	if errors.As(err, &late) || errors.As(err, &dead) {
		return reply{code: 1}, nil
	}
	return reply{}, err
}

var (
	rateLimitedRE = regexp.MustCompile(`(?m)(?:^|[ \t])rate-limited reset=([0-9]{1,12})\r?$`)
	authRE        = regexp.MustCompile(`(?i)\bHTTP 40[13]\b|Bad credentials|gh auth login|az login`)
	cappedRE      = regexp.MustCompile(`result capped at`)
	unsupportedRE = regexp.MustCompile(`not implemented for provider|unknown verb`)
	staleRE       = regexp.MustCompile(`\Astale role=([a-z]+) label=`)
	lostRE        = regexp.MustCompile(`\Aevidence role=([a-z]+) label=\S+ state=lost\z`)
	shaRE         = regexp.MustCompile(`\A(?:[0-9a-f]{40}|[0-9a-f]{64})\z`)
	prefixRE      = regexp.MustCompile(`\A[a-z]{1,20}\z`)
	issueKeyRE    = regexp.MustCompile(`\A[0-9]{1,9}\z`)
	waiverRE      = regexp.MustCompile(`\Arequired-roles head=(\S+) roles=(\S+) skipped=(\S+) reason=(?:no-match matched=- matched_count=0` +
		`|partial matched=(.+) matched_count=([1-9][0-9]{0,2}|[12][0-9]{3}))\n?\z`)
)

func rateLimitReset(stderr string) int64 {
	m := rateLimitedRE.FindStringSubmatch(stderr)
	if m == nil {
		return 0
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func readFailed(verb, stderr, msg string) error {
	cause := "failed"
	if authRE.MatchString(stderr) {
		cause = "auth"
	}
	return &CollectError{Message: msg, Read: verb, Cause: cause}
}

func parseArray(out, what string) ([]any, error) {
	read, _, _ := strings.Cut(what, " ")
	v, err := decodeJSON([]byte(out))
	if err != nil {
		return nil, &CollectError{Message: what + " did not return JSON", Read: read, Cause: "invalid"}
	}
	list, ok := v.([]any)
	if !ok {
		return nil, &CollectError{Message: what + " did not return a JSON array", Read: read, Cause: "invalid"}
	}
	return list, nil
}

// ── the CI waits (local records, shared by the worktrees of one repository) ──

// CIWait is the recorded CI wait of one PR at one head.
type CIWait struct {
	PR    int    `json:"pr"`
	Issue int    `json:"issue"`
	Head  string `json:"head"`
	Gate  string `json:"gate"` // qa, qa-pending or merge
	Start int64  `json:"start"`
	Due   int64  `json:"due"`
}

// CIStore keeps the CI waits. A missing record is (nil, nil); any record that
// cannot be read is an error. TryLock answers ok false when another process
// holds the PR's lock.
type CIStore interface {
	Load(pr int) (*CIWait, error)
	Save(w CIWait) error
	Delete(pr int) error
	TryLock(pr int) (release func(), ok bool, err error)
}

// CIRun is what one decision knows about CI waits. A nil *CIRun switches the
// waits off, as an unset TALOS_CI_DIR does.
type CIRun struct {
	Store CIStore
	Now   int64 // the epoch of this decision
	// SkipQA is true when QA does not wait for CI: verify.qa_mode is not ci, or
	// the merge queue runs the candidate's CI.
	SkipQA bool
	// Visited holds the PRs this run already parked in this walk.
	Visited []int
	// Ended holds one entry for each QA that ended ci-pending in this
	// untargeted run. A head with two gets no third QA here.
	Ended []CIHead
}

// CIHead is a PR at a head.
type CIHead struct {
	PR   int
	Head string
}

func (c *CIRun) repeated(w *CIWait) bool {
	n := 0
	for _, e := range c.Ended {
		if e.PR == w.PR && e.Head == w.Head {
			n++
		}
	}
	return w.Gate == "qa-pending" && n > 1
}

func (c *CIRun) visited(w *CIWait) bool {
	return slices.Contains(c.Visited, w.PR) || c.repeated(w)
}

// load is the wait of PR pr of issue at head, or nil. A record for another head
// is deleted when it is met; a head that was not read says nothing.
func (c *CIRun) load(pr, issue int, head string) (*CIWait, error) {
	w, err := c.Store.Load(pr)
	if err != nil {
		return nil, ciFailed(err)
	}
	if w == nil || w.Issue != issue || w.PR != pr {
		return nil, nil
	}
	if w.Head == head {
		return w, nil
	}
	if shaRE.MatchString(head) {
		if err := c.Store.Delete(pr); err != nil {
			return nil, ciFailed(err)
		}
	}
	return nil, nil
}

func ciFailed(err error) error {
	return &CollectError{Message: "the CI wait records are unavailable: " + err.Error(), Read: "ci-wait", Cause: "failed"}
}

// Park records that the PR waits for CI at gate, due again in 60 seconds. The
// start of a wait of the same gate at the same head is kept.
func (c *CIRun) Park(pr, issue int, head, gate string) error {
	if !shaRE.MatchString(head) || !slices.Contains([]string{"qa", "qa-pending", "merge"}, gate) {
		return errors.New("router: invalid CI wait")
	}
	old, err := c.load(pr, issue, head)
	if err != nil {
		return err
	}
	start := c.Now
	if old != nil && old.Gate == gate {
		start = old.Start
	}
	if err := c.Store.Save(CIWait{PR: pr, Issue: issue, Head: head, Gate: gate, Start: start, Due: c.Now + 60}); err != nil {
		return ciFailed(err)
	}
	return nil
}

// Wait is the recorded wait of the PR at head, or nil.
func (c *CIRun) Wait(pr, issue int, head string) (*CIWait, error) { return c.load(pr, issue, head) }

// Clear ends the wait of the PR at head, when there is one.
func (c *CIRun) Clear(pr, issue int, head string) error {
	w, err := c.load(pr, issue, head)
	if err != nil || w == nil {
		return err
	}
	if err := c.Store.Delete(pr); err != nil {
		return ciFailed(err)
	}
	return nil
}

// Confirm says whether the wait a decision selected is still the one on record
// and due. A driver asks once it holds the issue's lease, with the head read
// again: another worker may have finished that wait in between.
func (c *CIRun) Confirm(selected CIWait, head string) (bool, error) {
	w, err := c.load(selected.PR, selected.Issue, head)
	if err != nil || w == nil {
		return false, err
	}
	return *w == selected && w.Due <= c.Now, nil
}

var ciStages = []string{StageQA, PRMerge, PRCI, PRHumanMerge, PRReady}

// SleepCap is the seconds a retry run may sleep before a recorded wait needs a
// look; ok is false with none. issue 0 means every issue. A wait already due,
// which the last read left in place, is looked at again in 60 s.
func (c *CIRun) SleepCap(s *State, issue int) (seconds int64, ok bool, err error) {
	for _, p := range s.PRs {
		w, err := c.load(p.N, p.Issue, p.Head)
		if err != nil {
			return 0, false, err
		}
		if w == nil || c.repeated(w) || p.Owner || p.CIExempt || !slices.Contains(ciStages, p.Stage) || (issue != 0 && p.Issue != issue) {
			continue
		}
		left := int64(60)
		if w.Due > c.Now {
			left = w.Due - c.Now
		}
		if !ok || left < seconds {
			seconds, ok = left, true
		}
	}
	return seconds, ok, nil
}

// ApplyCIWaits returns a copy of the state in which a PR whose recorded CI wait
// is not due, or was already looked at in this run, stands at ci. due holds the
// waits that are due: a driver that acts on one of those PRs confirms it first.
// summary parks every recorded wait, for Where.
func ApplyCIWaits(s *State, c *CIRun, summary bool) (parked *State, due map[int]CIWait, err error) {
	if c == nil {
		return s, nil, nil
	}
	out := *s
	out.PRs = slices.Clone(s.PRs)
	due = map[int]CIWait{}
	for i := range out.PRs {
		p := &out.PRs[i]
		if p.Owner || !slices.Contains(ciStages, p.Stage) {
			continue
		}
		w, err := c.load(p.N, p.Issue, p.Head)
		if err != nil {
			return nil, nil, err
		}
		qaSide := p.Stage == StageQA || p.Stage == PRReady
		if w == nil || p.CIExempt || (w.Gate == "merge") == qaSide || (qaSide && c.SkipQA) {
			continue
		}
		if w.Due <= c.Now {
			due[p.N] = *w
		}
		p.CI = &PRWait{Due: w.Due, Gate: w.Gate}
		if summary || w.Due > c.Now || c.visited(w) {
			p.Stage = PRCI
			p.CI.Parked = true
			p.CI.Seconds = max(0, c.Now-w.Start)
			p.CI.Repeat = c.repeated(w)
		}
	}
	return &out, due, nil
}

// DirCIStore keeps one JSON file per PR in a directory that exists already. The
// files are those of v0.29.0. The caller names a directory of its own for each
// provider, repository and base branch.
type DirCIStore string

func (d DirCIStore) path(pr int) string { return filepath.Join(string(d), strconv.Itoa(pr)) }

// Load implements CIStore.
func (d DirCIStore) Load(pr int) (*CIWait, error) {
	data, err := os.ReadFile(d.path(pr))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var w CIWait
	if err := json.Unmarshal(data, &w); err != nil {
		return nil, err
	}
	if w.PR <= 0 || w.Head == "" || w.Gate == "" {
		return nil, fmt.Errorf("%s is no CI wait", d.path(pr))
	}
	return &w, nil
}

// Save implements CIStore. The record replaces the old one in one step.
func (d DirCIStore) Save(w CIWait) (err error) {
	data, err := json.Marshal(w)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(string(d), strconv.Itoa(w.PR)+".*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.Remove(f.Name())
		}
	}()
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), d.path(w.PR))
}

// Delete implements CIStore.
func (d DirCIStore) Delete(pr int) error {
	if err := os.Remove(d.path(pr)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// TryLock implements CIStore with an advisory lock on `<pr>.lock`.
func (d DirCIStore) TryLock(pr int) (release func(), ok bool, err error) {
	f, err := os.OpenFile(d.path(pr)+".lock", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o666)
	if err != nil {
		return nil, false, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return func() { f.Close() }, true, nil // closing the file ends the lock
}

// ── collect ──────────────────────────────────────────────────────────────────

// CollectOptions is what a collect needs to know besides the provider.
type CollectOptions struct {
	Policy *StagePolicy // nil: DefaultPolicy

	// Me is the operator's login while claiming is on: only the issues assigned
	// to it are routed. Empty means everyone's.
	Me string

	MergeAuto      bool   // merge.auto
	RequiredChecks bool   // merge.required_checks is not empty
	PRDraft        bool   // the effective pr.draft
	ReadyGate      string // "qa-local", or anything else for off
	QueueCI        string // "candidate", or anything else for pr

	TalosLabels    []string // the stage and approval labels of the contract
	BranchPrefixes []string // the branch prefixes of the contract
	BaseBranch     string

	// Roles replaces the policy's PR role switches when it is not nil. An empty
	// list means no role.
	Roles []string
	// FixOnFirstFindings and RequiredWhen add to the policy's own.
	FixOnFirstFindings bool
	RequiredWhen       bool

	// Scoped limits the per-PR reads to the PRs of Issue, and the issue and
	// owner lists to it where the provider can answer for one issue.
	Scoped bool
	Issue  int

	// Sprint reads the board's current iteration too. PreferSprint puts its
	// issues first.
	Sprint       bool
	PreferSprint bool

	CI *CIRun

	// HumanMerge holds the PRs that a person merges although merge.auto is on:
	// the driver's gate saw GitHub refuse to arm auto-merge at their head.
	HumanMerge []int

	// Titles receives the titles the issue list already read, for a cache. It
	// can change nothing about the collect.
	Titles func([]IssueTitle)
}

// IssueTitle is one line of the project map's title cache.
type IssueTitle struct {
	Issue int
	Title string
}

// DefaultTalosLabels and DefaultBranchPrefixes are the lists of
// pipeline-contract.sh.
func DefaultTalosLabels() []string {
	return []string{
		ReadyLabel, ConfirmedLabel, DevLabel, "pipeline:review", ApprovedLabel, BlockedLabel, SpecParkLabel,
		NeedsOwnerLabel, "pipeline:merged", "pipeline:epic-decomposed", "pipeline:epic-children-done",
		approvalLabel[StageQA], approvalLabel[StageReviewer], approvalLabel[StageSecurity],
		approvalLabel[StageAdversarial], approvalLabel[StageDocs],
	}
}

// DefaultBranchPrefixes is documented with DefaultTalosLabels.
func DefaultBranchPrefixes() []string {
	return []string{"fix", "feat", "refactor", "chore", "docs", "test", "perf", "ci", "build", "style"}
}

type collector struct {
	o       CollectOptions
	policy  *StagePolicy
	p       *phase
	draft   map[int]bool     // PR -> the isDraft its list-prs item carried
	open    map[int][]string // PR -> the applicable roles with no current approval
	checked []string         // the extra arguments of pr-checks-required
}

// Collect reads the state. An error is a *CollectError, a *RateLimited, or the
// caller's cancelled context; there is never a partial state beside one.
func (r *Reads) Collect(ctx context.Context, o CollectOptions) (*State, error) {
	c := &collector{o: o, policy: o.Policy, draft: map[int]bool{}, open: map[int][]string{}}
	if c.policy == nil {
		c.policy = DefaultPolicy()
	}
	if !r.RequeueStuckChecks {
		c.checked = []string{"--no-requeue"}
	}
	if o.Roles != nil {
		if err := CheckRoles(o.Roles, false); err != nil {
			return nil, err
		}
	}
	talos := Labels{}
	for _, l := range o.TalosLabels {
		if l != "" {
			talos[l] = true
		}
	}
	if len(talos) == 0 {
		return nil, &CollectError{Message: "no Talos label list (CollectOptions.TalosLabels is empty)"}
	}
	var prefixes []string
	for _, x := range o.BranchPrefixes {
		if prefixRE.MatchString(x) {
			prefixes = append(prefixes, x)
		}
	}
	if len(prefixes) == 0 {
		return nil, &CollectError{Message: "no branch prefix list (CollectOptions.BranchPrefixes has no valid prefix)"}
	}
	branch := regexp.MustCompile(`\A(?:` + strings.Join(prefixes, "|") + `)/issue-([0-9]{1,9})(?:-|\z)`)

	var cancel context.CancelFunc
	c.p, cancel = r.begin(ctx)
	defer func() { cancel() }()

	lists, err := c.readLists()
	if err != nil {
		return nil, err
	}
	issues := map[int]Labels{}
	for _, it := range lists.issues {
		if n, ok := positive(it, "number"); ok {
			issues[n] = labelSet(it.(object))
		}
	}
	every := issues // before the claim filter
	claims := &claimFilter{me: o.Me, theirsIssues: map[int]string{}, unassigned: map[int]bool{}, shown: map[int]bool{}}
	if claims.me != "" {
		assignees, err := c.readAssignees(claims, lists.assignees)
		if err != nil {
			return nil, err
		}
		if claims.me != "" {
			issues = claims.split(issues, assignees, talos)
		}
	}
	// The sprint needs every pipeline PR, even those of other operators.
	withPR := map[int]bool{}
	eligible, ignored, blocked := classifyPRs(lists.prs, talos, claims, o.BaseBranch, branch, withPR)

	// The scoped owner read answers for the issue alone. With an owner-flagged
	// PR of that issue the label-wide list is read, so the PR's entry is kept.
	scopedPROwner := false
	for _, e := range eligible {
		scopedPROwner = scopedPROwner || (o.Scoped && e.issue == o.Issue && e.labels[NeedsOwnerLabel])
	}
	owners, supported, err := c.readOwners(issues, scopedPROwner)
	if err != nil {
		return nil, err
	}
	if claims.me != "" {
		owners = claims.keepOwners(owners)
	}
	var parked, unparked []int
	for _, n := range slices.Sorted(maps.Keys(issues)) {
		switch l := issues[n]; {
		case l[BlockedLabel]:
			blocked = append(blocked, Mark{Kind: "issue", N: n})
			if l[SpecParkLabel] {
				parked = append(parked, n)
			}
		case l[SpecParkLabel]:
			unparked = append(unparked, n)
		}
	}
	slices.SortStableFunc(blocked, func(a, b Mark) int {
		if a.N != b.N {
			return a.N - b.N
		}
		return strings.Compare(a.Kind, b.Kind)
	})
	queued, held, inflight := issueLists(issues, eligible)

	// The per-PR reads are a second phase, so the lists never use up its time.
	cancel()
	c.p, cancel = r.begin(ctx)
	prs, err := c.readPRs(eligible, issues, ignored, len(lists.capped) > 0, len(blocked)+len(owners), len(queued) > 0, lists.prs)
	if err != nil {
		return nil, err
	}

	s := &State{
		PRs: prs, PRTotal: len(eligible), Ignored: ignored, Blocked: blocked, Queued: queued, Held: held,
		Inflight: inflight, Owners: owners, OwnersUnsupported: !supported, Capped: lists.capped,
		Priority: map[int]int{}, SpecParked: parked, SpecUnblocked: unparked,
	}
	for _, n := range slices.Concat(queued, inflight) {
		if p := priorityOf(issues[n]); p < 3 {
			s.Priority[n] = p
		}
	}
	if o.Scoped {
		s.Scoped, s.Scope = true, o.Issue
	} else if len(prs) < len(eligible) {
		pairs := make([]Duplicate, len(eligible))
		for i, e := range eligible {
			pairs[i] = Duplicate{Issue: e.issue, PRs: []int{e.n}}
		}
		s.Duplicates = duplicatePRs(pairs)
	}
	if claims.me != "" {
		s.Me = claims.me
		s.Theirs = claims.theirs
		slices.SortStableFunc(s.Theirs, func(a, b Foreign) int {
			if a.N != b.N {
				return a.N - b.N
			}
			return strings.Compare(a.Kind, b.Kind)
		})
		s.Unassigned = slices.Sorted(maps.Keys(claims.shown))
	}
	if o.Sprint {
		cancel()
		c.p, cancel = r.begin(ctx)
		current, ok, err := c.readSprint()
		if err != nil {
			return nil, err
		}
		if ok {
			s.Sprint = &Sprint{Current: current, Prefer: o.PreferSprint, Unroutable: unroutable(current, every, claims, withPR, talos)}
		}
	}
	if o.Titles != nil {
		var titles []IssueTitle
		for _, it := range lists.issues {
			n, ok := positive(it, "number")
			title, isText := "", false
			if ok {
				title, isText = it.(object)["title"].(string)
			}
			if isText && !strings.ContainsAny(title, "\r\n") {
				titles = append(titles, IssueTitle{Issue: n, Title: title})
			}
		}
		if len(titles) > 0 {
			o.Titles(titles)
		}
	}
	return s, nil
}

type rawLists struct {
	prs, issues []any
	capped      []string
	assignees   map[int][]string // of the scoped issue read, or nil
}

func (c *collector) readLists() (rawLists, error) {
	var l rawLists
	r, err := c.p.must("list-prs")
	if err != nil {
		return l, err
	}
	if r.code != 0 {
		return l, readFailed("list-prs", r.err, fmt.Sprintf("list-prs failed (rc=%d)", r.code))
	}
	if l.prs, err = parseArray(r.out, "list-prs"); err != nil {
		return l, err
	}
	if cappedRE.MatchString(r.err) {
		l.capped = append(l.capped, "list-prs")
	}
	if c.o.Scoped {
		ok := false
		if l.issues, l.assignees, ok, err = c.readIssue(c.o.Issue); err != nil || ok {
			return l, err
		}
	}
	if r, err = c.p.must("list-issues"); err != nil {
		return l, err
	}
	if r.code != 0 {
		return l, readFailed("list-issues", r.err, fmt.Sprintf("list-issues failed (rc=%d)", r.code))
	}
	if l.issues, err = parseArray(r.out, "list-issues"); err != nil {
		return l, err
	}
	if cappedRE.MatchString(r.err) {
		l.capped = append(l.capped, "list-issues")
	}
	return l, nil
}

// readIssue is the scoped collect's one-issue read. ok is false when the
// provider has no scoped form or the read failed: the bulk reads follow then.
// The map is nil when an item does not speak of assignees, which is never the
// same as nobody being assigned.
func (c *collector) readIssue(n int) (items []any, assignees map[int][]string, ok bool, err error) {
	r, err := c.p.optional("list-issues", "--issue", strconv.Itoa(n))
	if err != nil || r.code != 0 {
		return nil, nil, false, err
	}
	if items, err = parseArray(r.out, "list-issues"); err != nil {
		return nil, nil, false, err
	}
	assignees = map[int][]string{}
	for _, it := range items {
		num, isIssue := positive(it, "number")
		if !isIssue {
			continue
		}
		list, isList := it.(object)["assignees"].([]any)
		if !isList {
			return items, nil, true, nil
		}
		logins := []string{}
		for _, a := range list {
			if d, isObject := a.(object); isObject && text(d["login"]) != "" {
				logins = append(logins, text(d["login"]))
			}
		}
		assignees[num] = logins
	}
	return items, assignees, true, nil
}

// claimFilter is multi-user claiming: the operator acts only on what is
// assigned to them. An issue nobody holds is never routed, only shown.
type claimFilter struct {
	me           string
	theirs       []Foreign
	theirsIssues map[int]string
	unassigned   map[int]bool
	shown        map[int]bool
}

// readAssignees is the assignee map, from the scoped read when that had one.
// Exit 2 is a provider with no assignees: claiming is then off.
func (c *collector) readAssignees(claims *claimFilter, scoped map[int][]string) (map[int][]string, error) {
	if scoped != nil {
		return scoped, nil
	}
	r, err := c.p.must("list-assignees")
	if err != nil {
		return nil, err
	}
	if r.code == 2 {
		claims.me = ""
		return nil, nil
	}
	if r.code != 0 {
		return nil, readFailed("list-assignees", r.err, fmt.Sprintf("list-assignees failed (rc=%d)", r.code))
	}
	v, err := decodeJSON([]byte(r.out))
	if err != nil {
		return nil, &CollectError{Message: "list-assignees did not return JSON", Read: "list-assignees", Cause: "invalid"}
	}
	d, ok := v.(object)
	if !ok {
		return nil, &CollectError{Message: "list-assignees did not return a JSON object", Read: "list-assignees", Cause: "invalid"}
	}
	out := map[int][]string{}
	for key, v := range d {
		list, ok := v.([]any)
		if !ok || !issueKeyRE.MatchString(key) {
			continue
		}
		n, _ := strconv.Atoi(key) // at most nine digits
		logins := []string{}
		for _, w := range list {
			if text(w) != "" {
				logins = append(logins, text(w))
			}
		}
		out[n] = logins
	}
	return out, nil
}

// split is `issues` without the ones another operator holds and nobody holds.
func (f *claimFilter) split(issues map[int]Labels, assignees map[int][]string, talos Labels) map[int]Labels {
	mine := map[int]Labels{}
	for _, n := range slices.Sorted(maps.Keys(issues)) {
		who := assignees[n]
		switch {
		case len(who) == 0:
			f.unassigned[n] = true
			// Shown: only the issues Talos would otherwise act on.
			if intersects(issues[n], talos) {
				f.shown[n] = true
			}
		case slices.ContainsFunc(who, func(w string) bool { return strings.ToLower(w) == strings.ToLower(f.me) }):
			mine[n] = issues[n]
		default:
			owner := slices.MinFunc(who, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
			f.theirsIssues[n] = owner
			f.theirs = append(f.theirs, Foreign{Kind: "issue", N: n, Issue: n, Owner: owner})
		}
	}
	return mine
}

// keepOwners drops the questions on issues and PRs that are not the operator's.
func (f *claimFilter) keepOwners(owners []OwnerEntry) []OwnerEntry {
	goneIssue := func(n int) bool {
		_, theirs := f.theirsIssues[n]
		return theirs || f.unassigned[n]
	}
	gonePR := func(n int) bool {
		return slices.ContainsFunc(f.theirs, func(t Foreign) bool { return t.Kind == "PR" && t.N == n })
	}
	return slices.DeleteFunc(owners, func(o OwnerEntry) bool {
		return (o.Kind != "pr" && goneIssue(o.N)) || (o.Kind != "issue" && gonePR(o.N))
	})
}

// readOwners is the needs-owner list. supported is false for a provider that
// has none (exit 2); any other failure fails the collect.
func (c *collector) readOwners(issues map[int]Labels, scopedPROwner bool) (owners []OwnerEntry, supported bool, err error) {
	if c.o.Scoped && !scopedPROwner {
		if labels, known := issues[c.o.Issue]; known && !labels[NeedsOwnerLabel] {
			return nil, true, nil
		}
		r, err := c.p.optional("list-needs-owner", "--issue", strconv.Itoa(c.o.Issue), "--json")
		if err != nil {
			return nil, false, err
		}
		if r.code == 0 {
			owners, err = c.ownerRecords(r)
			return owners, true, err
		}
	}
	r, err := c.p.must("list-needs-owner", "--json")
	if err != nil {
		return nil, false, err
	}
	if r.code == 2 {
		return nil, false, nil
	}
	if r.code != 0 {
		return nil, false, readFailed("list-needs-owner", r.err, fmt.Sprintf("list-needs-owner failed (rc=%d)", r.code))
	}
	owners, err = c.ownerRecords(r)
	return owners, true, err
}

func (c *collector) ownerRecords(r reply) ([]OwnerEntry, error) {
	list, err := parseArray(r.out, "list-needs-owner --json")
	if err != nil {
		return nil, err
	}
	unverified := strings.Contains(r.err, "talos:marker-authors-unverified")
	var out []OwnerEntry
	for _, it := range list {
		n, ok := positive(it, "n")
		d, _ := it.(object)
		question, isText := d["question"].(string)
		if _, present := d["question"]; !ok || (present && !isText) {
			return nil, &CollectError{Message: "list-needs-owner --json returned an item that is not {n, question, ...}", Read: "list-needs-owner", Cause: "invalid"}
		}
		o := OwnerEntry{N: n, Question: question, Status: "unanswered"}
		if d["answered"] == "yes" {
			o.Status = "answered"
			if c.p.reads.Diagnostics == nil { // nobody could say that the reply's author was not checked
				o.Status = "unverified"
			}
		}
		if unverified {
			o.Status = "unverified"
		}
		if k := text(d["kind"]); k == "pr" || k == "issue" {
			o.Kind = k
		}
		out = append(out, o)
	}
	slices.SortStableFunc(out, func(a, b OwnerEntry) int { return a.N - b.N })
	return out, nil
}

type candidate struct {
	n, issue int
	labels   Labels
}

// classifyPRs finds the pipeline's PRs. A pipeline-style branch is not enough,
// as anyone can open one from a fork: the base must match, and either a Talos
// label (a maintainer applied it) or a listing that says the PR is not from a
// fork. A listing that does not say needs the label.
func classifyPRs(raw []any, talos Labels, claims *claimFilter, base string, branch *regexp.Regexp, withPR map[int]bool) (eligible []candidate, ignored int, blocked []Mark) {
	type item struct {
		n int
		d object
	}
	var items []item
	for _, it := range raw {
		if n, ok := positive(it, "number"); ok {
			items = append(items, item{n: n, d: it.(object)})
		}
	}
	slices.SortStableFunc(items, func(a, b item) int { return a.n - b.n })
	for _, it := range items {
		labels := labelSet(it.d)
		m := branch.FindStringSubmatch(text(it.d["headRefName"]))
		onBase := m != nil && it.d["baseRefName"] == base
		if onBase && (intersects(labels, talos) || it.d["isCrossRepository"] == false) {
			issue, _ := strconv.Atoi(m[1]) // at most nine digits
			withPR[issue] = true
			if owner, theirs := claims.theirsIssues[issue]; theirs {
				claims.theirs = append(claims.theirs, Foreign{Kind: "PR", N: it.n, Issue: issue, Owner: owner})
				continue
			}
			if claims.unassigned[issue] {
				claims.shown[issue] = true
				continue
			}
			eligible = append(eligible, candidate{n: it.n, issue: issue, labels: labels})
		} else if onBase {
			ignored++
		}
		if labels[BlockedLabel] {
			blocked = append(blocked, Mark{Kind: "PR", N: it.n})
		}
	}
	return eligible, ignored, blocked
}

func priorityOf(labels Labels) int {
	best := 3
	for l, p := range priorityLabel {
		if labels[l] {
			best = min(best, p)
		}
	}
	return best
}

// issueLists is the ready queue, the queued issues that wait on the owner, and
// the issues in mid-flight. An issue with an open pipeline PR is never in
// flight: the PR side owns that work, whatever stale label the issue has.
func issueLists(issues map[int]Labels, eligible []candidate) (queued, held, inflight []int) {
	hasPR := map[int]bool{}
	for _, e := range eligible {
		hasPR[e.issue] = true
	}
	for _, n := range slices.Sorted(maps.Keys(issues)) {
		l := issues[n]
		switch {
		case l[ReadyLabel]:
			queued = append(queued, n)
		case !hasPR[n] && !l[BlockedLabel] && !l[NeedsOwnerLabel] && (l[ConfirmedLabel] || l[DevLabel]):
			inflight = append(inflight, n)
		}
	}
	slices.SortStableFunc(queued, func(a, b int) int { return priorityOf(issues[a]) - priorityOf(issues[b]) })
	for _, n := range queued {
		if issues[n][NeedsOwnerLabel] {
			held = append(held, n)
		}
	}
	return queued, held, inflight
}

// readPRs is the state of each PR that will be shown. The line cap decides
// which before any per-PR read, so 300 PRs cost the reads of 40.
func (c *collector) readPRs(eligible []candidate, issues map[int]Labels, ignored int, capped bool, others int, queued bool, raw []any) ([]PR, error) {
	listing := map[int]object{}
	for _, it := range raw {
		if n, ok := positive(it, "number"); ok {
			d := it.(object)
			listing[n] = d
			delete(c.draft, n)
			if draft, ok := d["isDraft"].(bool); ok {
				c.draft[n] = draft
			}
		}
	}
	budget := maxPRLines
	if ignored > 0 {
		budget--
	}
	if capped {
		budget--
	}
	budget = max(budget, minBlockLines)
	if queued {
		others++
	}
	shown := len(eligible)
	if 2+len(eligible)+others > budget {
		shown = min(budget-3, len(eligible))
	}
	enabled := c.policy.Order(prStages, c.o.Roles)
	byDiff := c.policy.RequiredWhen || c.o.RequiredWhen
	var lookups []candidate
	if c.o.Scoped {
		for _, e := range eligible {
			if e.issue == c.o.Issue {
				lookups = append(lookups, e)
			}
		}
	} else {
		lookups = c.lookups(eligible, issues, shown, enabled, byDiff)
	}
	var prs []PR
	for _, e := range lookups {
		listed := listing[e.n]
		head, err := c.prHead(e.n, listed)
		if err != nil {
			return nil, err
		}
		issueLabels := issues[e.issue]
		found, err := c.nextStage(stageInput{
			n: e.n, issue: e.issue, head: head, labels: e.labels, issueLabels: issueLabels,
			known: labelsReadable(listed), waiver: byDiff, enabled: enabled,
		})
		if err != nil {
			return nil, err
		}
		pr := PR{
			N: e.n, Issue: e.issue, Head: head, Stage: found.stage, QAApplicable: found.qaApplicable, CIExempt: found.ciExempt,
			OwnerOn: onWord(e.labels[NeedsOwnerLabel], issueLabels[NeedsOwnerLabel]), Intake: issueLabels.intake(),
		}
		pr.Owner = pr.OwnerOn != ""
		switch found.stage {
		case PRCI:
			pr.Checks, pr.CheckState = found.unmet.names, found.unmet.state
			// A check is missing on the commit it was looked for, on no other.
			if pr.CheckState == "missing" && found.unmet.head != head {
				pr.CheckState = ""
			}
		case PRReady, StageQA:
			pr.Open = c.open[e.n]
		case PRHumanMerge:
			// Until the hand-off the PR waits on Talos, not on the human.
			pr.HandoffDue = !e.labels[ApprovedLabel]
		}
		prs = append(prs, pr)
	}
	return prs, nil
}

// lookups is the PRs the block shows, plus the merge-ready ones past the cap:
// at most as many again.
func (c *collector) lookups(eligible []candidate, issues map[int]Labels, shown int, enabled []string, byDiff bool) []candidate {
	var need []string
	for _, role := range enabled {
		// A conditional role cannot rule out a PR before its condition is read.
		if len(c.policy.When[role]) == 0 && !(byDiff && slices.Contains(reviewRoles, role)) {
			need = append(need, approvalLabel[role])
		}
	}
	out := slices.Clone(eligible[:shown])
	for _, e := range eligible[shown:] {
		if len(out) == 2*shown {
			break
		}
		missing := slices.ContainsFunc(need, func(l string) bool { return !e.labels[l] })
		waits := slices.ContainsFunc([]string{BlockedLabel, NeedsOwnerLabel}, func(l string) bool { return e.labels[l] || issues[e.issue][l] })
		if !missing && !waits {
			out = append(out, e)
		}
	}
	return out
}

func (c *collector) prHead(n int, listed object) (string, error) {
	if head := text(listed["headRefOid"]); shaRE.MatchString(head) {
		return head, nil
	}
	r, err := c.p.must("pr-head", strconv.Itoa(n))
	if err != nil {
		return "", err
	}
	head := strip(r.out)
	if r.code != 0 || !shaRE.MatchString(head) {
		return "", readFailed("pr-head", r.err, fmt.Sprintf("pr-head failed for PR #%d", n))
	}
	return head, nil
}

// ── the stage of a PR ────────────────────────────────────────────────────────

type stageInput struct {
	n, issue    int
	head        string
	labels      Labels
	issueLabels Labels
	known       bool // the PR's labels could be read
	waiver      bool // roles.required_when narrows the review roles
	enabled     []string
}

type stageFound struct {
	stage        string
	qaApplicable *bool
	ciExempt     bool
	unmet        unmetChecks
}

// unmetChecks is what an answer of pr-checks-required that is neither green nor
// red says. state "missing": no run at all on the commit head for these names.
// "unread": the answer proves nothing. With none the names are pending.
type unmetChecks struct {
	state, head, names string
}

const checksLine = "pr-checks-required: "

func parseUnmet(r reply) unmetChecks {
	var lines []string
	unread := r.code != 2
	for _, l := range splitLines(r.err, false) {
		if i := strings.LastIndex(l, checksLine); i >= 0 {
			l = l[i+len(checksLine):]
			lines = append(lines, l)
			unread = unread || strings.HasPrefix(l, "unread:")
		}
	}
	if unread {
		return unmetChecks{state: "unread"}
	}
	if len(lines) == 0 {
		return unmetChecks{}
	}
	kind, names, _ := strings.Cut(lines[len(lines)-1], ": ")
	names = strings.Join(strings.FieldsFunc(names, isSpace), " ")
	switch {
	case names == "":
		return unmetChecks{}
	case kind == "pending or missing":
		return unmetChecks{names: names}
	case kind == "missing":
		sha, rest, _ := strings.Cut(names, " ")
		sha, marked := strings.CutPrefix(sha, "head=")
		if marked && shaRE.MatchString(sha) && rest != "" {
			return unmetChecks{state: "missing", head: sha, names: rest}
		}
	}
	return unmetChecks{}
}

func redChecks(r reply) bool {
	return r.code == 1 && strings.Contains(r.err, "pr-checks-required: failed:")
}

func (c *collector) requiredChecks(n int) (reply, error) {
	return c.p.must("pr-checks-required", append([]string{strconv.Itoa(n)}, c.checked...)...)
}

// conflicting: a PR the provider reads CONFLICTING gets no CI run of its own,
// so a ci wait would never end. It goes to the merge gate, which confirms the
// conflict and answers the developer's merge-base round. Only under merge.auto.
func (c *collector) conflicting(n int) (bool, error) {
	if !c.o.MergeAuto {
		return false, nil
	}
	r, err := c.p.must("pr-mergeable", strconv.Itoa(n))
	return err == nil && r.code == 1, err
}

func (c *collector) landing(n int) string {
	if c.o.MergeAuto && !slices.Contains(c.o.HumanMerge, n) {
		return PRMerge
	}
	return PRHumanMerge
}

// nextStage: the first match wins. Blocked, then the draft or default order over
// the enabled roles; an approval that is stale, or missing and not just a lost
// label, means that role.
func (c *collector) nextStage(in stageInput) (found stageFound, err error) {
	at := func(stage string) (stageFound, error) {
		found.stage = stage
		return found, nil
	}
	id := strconv.Itoa(in.n)
	if in.labels[BlockedLabel] || in.issueLabels[BlockedLabel] {
		return at(PRBlocked)
	}
	draft := false
	if c.o.PRDraft {
		listed, known := c.draft[in.n]
		if known {
			draft = listed
		} else {
			r, err := c.p.must("pr-is-draft", id)
			if err != nil {
				return found, err
			}
			if r.code > 1 || r.code < 0 {
				return at(PRUnverified)
			}
			draft = r.code == 0
		}
	}
	full, err := c.policy.activeRoles(c.p, in)
	if err != nil {
		return found, err
	}
	order := slices.Clone(full)
	if len(c.policy.When[StageQA]) > 0 {
		applies := slices.Contains(order, StageQA)
		found.qaApplicable = &applies
	}
	// On a draft qa is last for the local or candidate gate, else it waits until
	// the PR is ready. It moves only within the applicable stages.
	if i := slices.Index(order, StageQA); i >= 0 && (draft || c.policy.QALast || c.o.FixOnFirstFindings) {
		order = slices.Delete(order, i, i+1)
		if !draft || c.o.ReadyGate == "qa-local" || c.o.QueueCI == "candidate" {
			order = append(order, StageQA)
		}
	}
	stale, lost := map[string]bool{}, map[string]bool{}
	approved := func(role string) bool { return in.labels[approvalLabel[role]] }
	if slices.ContainsFunc(order, approved) {
		r, err := c.p.must("check-approval-sha", id, "--stale-list")
		if err != nil {
			return found, err
		}
		known := true
		for _, l := range splitLines(r.out, false) {
			if m := staleRE.FindStringSubmatch(l); m != nil {
				stale[m[1]] = true
				known = known && slices.Contains(prStages, m[1])
			}
		}
		// Exit 1 is both "stale approvals" (named on stdout) and a failed read.
		if (r.code != 0 && r.code != 1) || (r.code == 1 && len(stale) == 0) || !known {
			return found, readFailed("check-approval-sha", r.err, fmt.Sprintf("check-approval-sha failed for PR #%d (rc=%d)", in.n, r.code))
		}
	}
	// A missing label whose marker still pins this head is a lost stamp, not
	// unfinished work: the gate applies it again.
	if slices.ContainsFunc(order, func(role string) bool { return !approved(role) }) {
		r, err := c.p.must("check-approval-sha", id, "--evidence-list")
		if err != nil {
			return found, err
		}
		if r.code != 0 {
			return found, readFailed("check-approval-sha", r.err, fmt.Sprintf("check-approval-sha --evidence-list failed for PR #%d (rc=%d)", in.n, r.code))
		}
		for _, l := range splitLines(r.out, false) {
			if m := lostRE.FindStringSubmatch(l); m != nil {
				lost[m[1]] = true
			}
		}
	}
	missing := func(role string) bool { return stale[role] || (!approved(role) && !lost[role]) }
	c.open[in.n] = nil
	for _, role := range full {
		// A qa put off past the ready step is still open, whatever its label says.
		if !slices.Contains(order, role) || missing(role) {
			c.open[in.n] = append(c.open[in.n], role)
		}
	}
	for _, role := range order {
		if !missing(role) {
			continue
		}
		if role == StageQA && c.o.CI != nil {
			if draft || c.o.QueueCI == "candidate" {
				found.ciExempt = true
			} else if !c.o.CI.SkipQA {
				w, err := c.o.CI.Store.Load(in.n)
				if err != nil {
					return found, ciFailed(err)
				}
				if w != nil {
					found.stage, found.unmet, err = c.probe(in, true)
					return found, err
				}
			}
		}
		return at(role)
	}
	if draft {
		conflict, err := c.conflicting(in.n)
		if err != nil {
			return found, err
		}
		if conflict {
			return at(PRMerge)
		}
		return at(PRReady)
	}
	if c.o.RequiredChecks {
		if c.o.CI != nil {
			found.stage, found.unmet, err = c.probe(in, false)
			return found, err
		}
		r, err := c.requiredChecks(in.n)
		if err != nil {
			return found, err
		}
		// Only a check that is pending or missing waits. A red one goes on to
		// the merge gate, which reruns CI and then posts ci-failed.
		if r.code != 0 && !redChecks(r) {
			found.unmet = parseUnmet(r)
			conflict, err := c.conflicting(in.n)
			if err != nil {
				return found, err
			}
			if conflict {
				return at(PRMerge)
			}
			return at(PRCI)
		}
	}
	return at(c.landing(in.n))
}

// probe reads CI once for a wait that is due, one process at a time. The
// collect holds no lease, so only the leased driver acts on the answer.
func (c *collector) probe(in stageInput, qa bool) (stage string, unmet unmetChecks, err error) {
	ci := c.o.CI
	release, ok, err := ci.Store.TryLock(in.n)
	if err != nil {
		return "", unmet, ciFailed(err)
	}
	if !ok {
		return PRCI, unmet, nil
	}
	defer release()
	waiting := PRCI
	if qa {
		waiting = StageQA
	}
	w, err := ci.load(in.n, in.issue, in.head)
	if err != nil {
		return "", unmet, err
	}
	if qa && (w == nil || w.Gate == "merge") {
		return StageQA, unmet, nil
	}
	if w != nil && (w.Gate != "merge") == qa {
		if w.Due > ci.Now || ci.visited(w) {
			return waiting, unmet, nil
		}
		// A targeted QA probe belongs to the driver, which counts the checks
		// that stay missing from one retry to the next.
		if qa && c.o.Scoped {
			return StageQA, unmet, nil
		}
	}
	r, err := c.requiredChecks(in.n)
	if err != nil {
		return "", unmet, err
	}
	if r.code == 0 || redChecks(r) {
		if qa {
			return StageQA, unmet, nil
		}
		if w != nil && !c.o.MergeAuto {
			if err := ci.Store.Delete(in.n); err != nil {
				return "", unmet, ciFailed(err)
			}
		}
		return c.landing(in.n), unmet, nil
	}
	unmet = parseUnmet(r)
	if unmet.state == "unread" {
		return waiting, unmet, nil
	}
	if qa {
		m, err := c.p.must("pr-mergeable", strconv.Itoa(in.n))
		if err != nil {
			return "", unmet, err
		}
		if m.code != 1 {
			err = ci.Park(in.n, in.issue, in.head, w.Gate)
		}
		return StageQA, unmet, err
	}
	conflict, err := c.conflicting(in.n)
	if err != nil {
		return "", unmet, err
	}
	if conflict {
		return PRMerge, unmet, nil
	}
	return PRCI, unmet, ci.Park(in.n, in.issue, in.head, "merge")
}

// activeRoles is the enabled PR roles whose conditions hold for this PR. A diff
// that cannot be read disproves no condition.
func (p *StagePolicy) activeRoles(ph *phase, in stageInput) ([]string, error) {
	var order []string
	for _, s := range p.Stages {
		if slices.Contains(in.enabled, s) && p.Matches(s, in.labels, in.known) {
			order = append(order, s)
		}
	}
	if in.waiver && slices.ContainsFunc(order, func(s string) bool { return slices.Contains(reviewRoles, s) }) {
		var err error
		if order, err = p.waived(ph, in, order); err != nil {
			return nil, err
		}
	}
	if len(p.When) == 0 || !in.known || ph == nil {
		return order, nil
	}
	// One diff per decision, never kept for another.
	var files []string
	read := false
	for i := len(order) - 1; i >= 0; i-- {
		for _, cond := range p.When[order[i]] {
			pattern, ok := strings.CutPrefix(cond, "diff_touches:")
			if !ok {
				continue
			}
			if !read {
				r, err := ph.optional("pr-files", strconv.Itoa(in.n))
				if err != nil {
					return nil, err
				}
				if r.code != 0 {
					return order, nil
				}
				for _, l := range splitLines(r.out, false) {
					if l = strings.ToLower(strip(l)); l != "" {
						files = append(files, l)
					}
				}
				read = true
			}
			pattern = strings.ToLower(pattern)
			if !slices.ContainsFunc(files, func(f string) bool { return globMatch(pattern, f) }) {
				order = slices.Delete(order, i, i+1)
				break
			}
		}
	}
	return order, nil
}

// waived narrows the review roles by the provider's required-roles answer. An
// answer that failed, cannot be parsed, contradicts itself or is for another
// head drops nothing.
func (p *StagePolicy) waived(ph *phase, in stageInput, enabled []string) ([]string, error) {
	r, err := ph.must("required-roles", strconv.Itoa(in.n))
	if err != nil {
		return nil, err
	}
	m := waiverRE.FindStringSubmatchIndex(r.out)
	if r.code != 0 || m == nil {
		return enabled, nil
	}
	group := func(i int) string { return r.out[m[2*i]:m[2*i+1]] }
	if group(1) != in.head {
		return enabled, nil
	}
	roles := func(csv string) ([]string, error) {
		if csv == "-" {
			return nil, nil
		}
		list := []any{}
		for _, s := range strings.Split(csv, ",") {
			list = append(list, s)
		}
		return checkedStages(list, reviewRoles)
	}
	needed, errNeeded := roles(group(2))
	skipped, errSkipped := roles(group(3))
	if errNeeded != nil || errSkipped != nil || len(skipped) == 0 || p.IndependentRisk == nil {
		return enabled, nil
	}
	if slices.ContainsFunc(skipped, func(s string) bool { return slices.Contains(needed, s) }) {
		return enabled, nil
	}
	independent := *p.IndependentRisk
	if independent {
		if slices.Contains(skipped, StageReviewer) {
			return enabled, nil
		}
		for _, s := range enabled {
			if slices.Contains(reviewRoles, s) && len(p.When[s]) == 0 && !slices.Contains(needed, s) && !slices.Contains(skipped, s) {
				return enabled, nil // it left out a role with no condition
			}
		}
	}
	if m[8] >= 0 { // a partial waiver names the paths that matched, at most 20
		paths := strings.Split(group(4), ",")
		count, _ := strconv.Atoi(group(5))
		if !independent || slices.Equal(paths, []string{"-"}) || slices.Contains(paths, "") || len(paths) < min(count, 20) {
			return enabled, nil
		}
	}
	return slices.DeleteFunc(slices.Clone(enabled), func(s string) bool { return slices.Contains(skipped, s) }), nil
}

// ActiveRoles is `flow --pr`: the enabled PR roles whose conditions hold for one
// PR. labels nil means that they are not known, which skips nothing. A nil
// receiver reads no diff.
func (r *Reads) ActiveRoles(ctx context.Context, p *StagePolicy, pr int, labels []string) ([]string, error) {
	in := stageInput{n: pr, labels: Labels{}, known: labels != nil, enabled: p.Order(prStages, nil)}
	for _, l := range labels {
		in.labels[l] = true
	}
	var ph *phase
	if r != nil {
		var cancel context.CancelFunc
		ph, cancel = r.begin(ctx)
		defer cancel()
	}
	order, err := p.activeRoles(ph, in)
	if order == nil {
		order = []string{}
	}
	return order, err
}

// globMatch is Python's fnmatch.fnmatchcase: `*` crosses slashes.
func globMatch(pattern, name string) bool {
	return globRunes([]rune(pattern), []rune(name))
}

func globRunes(p, s []rune) bool {
	for len(p) > 0 {
		switch p[0] {
		case '*':
			for len(p) > 0 && p[0] == '*' {
				p = p[1:]
			}
			if len(p) == 0 {
				return true
			}
			for i := 0; i <= len(s); i++ {
				if globRunes(p, s[i:]) {
					return true
				}
			}
			return false
		case '?':
			if len(s) == 0 {
				return false
			}
		case '[':
			end := 1
			if end < len(p) && p[end] == '!' {
				end++
			}
			if end < len(p) && p[end] == ']' {
				end++
			}
			for end < len(p) && p[end] != ']' {
				end++
			}
			if end >= len(p) { // no closing bracket: a plain character
				if len(s) == 0 || s[0] != '[' {
					return false
				}
				break
			}
			if len(s) == 0 || !globClass(p[1:end], s[0]) {
				return false
			}
			p = p[end:]
		default:
			if len(s) == 0 || s[0] != p[0] {
				return false
			}
		}
		p, s = p[1:], s[1:]
	}
	return len(s) == 0
}

func globClass(class []rune, r rune) bool {
	negated := len(class) > 0 && class[0] == '!'
	if negated {
		class = class[1:]
	}
	for i := 0; i < len(class); i++ {
		if i+2 < len(class) && class[i+1] == '-' {
			if class[i] <= r && r <= class[i+2] {
				return !negated
			}
			i += 2
			continue
		}
		if class[i] == r {
			return !negated
		}
	}
	return negated
}

func intersects(a, b Labels) bool {
	for l := range a {
		if a[l] && b[l] {
			return true
		}
	}
	return false
}

func onWord(onPR, onIssue bool) string {
	switch {
	case onPR && onIssue:
		return "both"
	case onPR:
		return "pr"
	case onIssue:
		return "issue"
	}
	return ""
}

// duplicatePRs joins (issue, PRs) pairs and keeps the issues with several PRs.
func duplicatePRs(pairs []Duplicate) []Duplicate {
	byIssue := map[int][]int{}
	for _, p := range pairs {
		for _, n := range p.PRs {
			if !slices.Contains(byIssue[p.Issue], n) {
				byIssue[p.Issue] = append(byIssue[p.Issue], n)
			}
		}
	}
	var out []Duplicate
	for _, issue := range slices.Sorted(maps.Keys(byIssue)) {
		if prs := byIssue[issue]; len(prs) > 1 {
			slices.Sort(prs)
			out = append(out, Duplicate{Issue: issue, PRs: prs})
		}
	}
	return out
}

// ── the sprint ───────────────────────────────────────────────────────────────

// readSprint is the current iteration's issues. A failed, slow or unreadable
// board costs the state its sprint and nothing else.
func (c *collector) readSprint() (current []int, ok bool, err error) {
	r, err := c.p.optional("list-sprint")
	if err != nil || r.code != 0 {
		return nil, false, err
	}
	v, jsonErr := decodeJSON([]byte(r.out))
	d, _ := v.(object)
	list, isList := d["issues"].([]any)
	if jsonErr != nil || !isList {
		return nil, false, nil
	}
	for _, x := range list {
		if n, isInt := asInt(x); isInt && n > 0 {
			current = append(current, n)
		}
	}
	slices.Sort(current)
	return slices.Compact(current), true, nil
}

func unroutable(current []int, labels map[int]Labels, claims *claimFilter, withPR map[int]bool, talos Labels) []Unroutable {
	var out []Unroutable
	for _, n := range current {
		l, open := labels[n]
		if !open {
			continue
		}
		if owner, theirs := claims.theirsIssues[n]; theirs {
			out = append(out, Unroutable{N: n, Why: []string{"theirs"}, Owner: owner})
			continue
		}
		var why []string
		if claims.unassigned[n] {
			why = append(why, "unassigned")
		}
		if !intersects(l, talos) && !withPR[n] {
			why = append(why, "no-label")
		}
		if len(why) > 0 {
			out = append(out, Unroutable{N: n, Why: why})
		}
	}
	return out
}

// SprintItems reads the board's ProjectV2 items pages, one GraphQL response
// after another, and returns repo's open issues whose iteration of field covers
// the day of now in UTC. An empty field means the first iteration field on the
// items. Any payload that cannot be read in full is an error.
func SprintItems(pages []byte, repo, field string, now time.Time) (issues []int, err error) {
	type value struct {
		Type      string   `json:"__typename"`
		StartDate string   `json:"startDate"`
		Duration  *float64 `json:"duration"`
		Field     *struct {
			Name string `json:"name"`
		} `json:"field"`
	}
	type node struct {
		Content *struct {
			Type       string      `json:"__typename"`
			Number     json.Number `json:"number"`
			State      string      `json:"state"`
			Repository *struct {
				Name string `json:"nameWithOwner"`
			} `json:"repository"`
		} `json:"content"`
		FieldValues *struct {
			Nodes []value `json:"nodes"`
		} `json:"fieldValues"`
	}
	unreadable := errors.New("pipeline-next: sprint-items: the board answer is not readable")
	var nodes []node
	dec := json.NewDecoder(strings.NewReader(string(pages)))
	read := 0
	for {
		var page struct {
			Errors json.RawMessage `json:"errors"`
			Data   *struct {
				Owner *struct {
					Project *struct {
						Items *struct {
							Nodes []node `json:"nodes"`
						} `json:"items"`
					} `json:"projectV2"`
				} `json:"repositoryOwner"`
			} `json:"data"`
		}
		if err := dec.Decode(&page); err == io.EOF {
			break
		} else if err != nil {
			return nil, unreadable
		}
		failed := !slices.Contains([]string{"", "null", "[]", "{}", "false", "0", `""`}, string(page.Errors))
		if failed || page.Data == nil || page.Data.Owner == nil || page.Data.Owner.Project == nil ||
			page.Data.Owner.Project.Items == nil || page.Data.Owner.Project.Items.Nodes == nil {
			return nil, unreadable
		}
		nodes = append(nodes, page.Data.Owner.Project.Items.Nodes...)
		read++
	}
	if read == 0 {
		return nil, unreadable
	}
	for i, n := range nodes {
		if n.FieldValues == nil || n.FieldValues.Nodes == nil {
			return nil, unreadable
		}
		nodes[i].FieldValues.Nodes = slices.DeleteFunc(n.FieldValues.Nodes, func(v value) bool {
			return v.Type != "ProjectV2ItemFieldIterationValue"
		})
		for _, v := range nodes[i].FieldValues.Nodes {
			if v.Field == nil {
				return nil, unreadable
			}
			if field == "" {
				field = v.Field.Name
			}
		}
	}
	utc := now.UTC()
	today := time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
	for _, n := range nodes {
		if n.Content == nil || n.Content.Type != "Issue" || n.Content.State != "OPEN" {
			continue
		}
		number, err := strconv.Atoi(n.Content.Number.String())
		if err != nil || number <= 0 {
			continue
		}
		if n.Content.Repository == nil {
			return nil, unreadable
		}
		if !strings.EqualFold(n.Content.Repository.Name, repo) {
			continue
		}
		for _, v := range n.FieldValues.Nodes {
			if v.Field.Name != field {
				continue
			}
			start, err := time.Parse("2006-1-2", v.StartDate)
			if err != nil || v.Duration == nil {
				return nil, unreadable
			}
			days := math.Round(today.Sub(start).Hours() / 24)
			if days >= 0 && days < *v.Duration {
				issues = append(issues, number)
				break
			}
		}
	}
	slices.Sort(issues)
	return slices.Compact(issues), nil
}

// SweepScope is the issues `talos.sh sweep` acts on for the operator me, as
// `,<n>,<m>,` (`,` for none), or `-` when the provider has no assignees. The
// issues are a list-issues answer.
func (r *Reads) SweepScope(ctx context.Context, listIssues []byte, me string) (string, error) {
	list, err := parseArray(string(listIssues), "list-issues")
	if err != nil {
		return "", err
	}
	c := &collector{}
	var cancel context.CancelFunc
	c.p, cancel = r.begin(ctx)
	defer cancel()
	claims := &claimFilter{me: me, theirsIssues: map[int]string{}, unassigned: map[int]bool{}, shown: map[int]bool{}}
	assignees, err := c.readAssignees(claims, nil)
	if err != nil {
		return "", err
	}
	if claims.me == "" {
		return "-", nil
	}
	issues := map[int]Labels{}
	for _, it := range list {
		if n, ok := positive(it, "number"); ok {
			issues[n] = Labels{}
		}
	}
	out := ","
	for _, n := range slices.Sorted(maps.Keys(claims.split(issues, assignees, Labels{}))) {
		out += strconv.Itoa(n) + ","
	}
	return out, nil
}

// Package landing sends a pull request's merge at most once, and settles what
// became of it. It is the native port of Talos v0.29.0's pipeline-landing.sh
// and of the guarded merge handling of talos.sh and pipeline-vcs.sh.
//
// Nothing here starts by itself. A merge needs an Authorization, which only
// Authorize makes, from a merge verdict bound to one pull request, issue, head,
// base and pair of label sets. Before the merge is sent, its intent is written
// and synced to <git common dir>/talos/landing-<base>. An answer that is lost
// or unclear keeps that record: it is settled by reading the pull request,
// never by sending the merge again.
package landing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Client runs one pipeline-vcs verb. An error implements ExitCode() int with
// the verb's exit status, and its text carries the verb's stderr lines. Stdout
// is returned beside an error too: pr-is-draft answers `ready` with status 1.
// Answers must be fresh reads: a cached one is no proof of anything here.
type Client interface {
	Do(context.Context, string, []string, []byte) ([]byte, error)
}

// Lookup answers a configuration key with its resolved value.
type Lookup func(key string) (any, bool)

// Exit statuses of a guarded merge-pr.
const (
	// ExitUnclear: no answer proves the merge or its refusal.
	ExitUnclear = 1
	// ExitRefused: a definite refusal, nothing was written.
	ExitRefused = 5
	// ExitUnverified: accepted, but the completion is not confirmed.
	ExitUnverified = 6
	// ExitRateLimited: a quota limit, nothing was merged.
	ExitRateLimited = 7
	// ExitArmed: nothing merged yet; the provider merges this head once its own
	// rules are met.
	ExitArmed = 8
	// ExitHumanMerge: nothing merged; GitHub refused to arm auto-merge at this
	// head because the repository does not allow it.
	ExitHumanMerge = 9
)

// Git is what a landing needs from the clone.
type Git interface {
	// CommonDir is the absolute path of the git common directory.
	CommonDir(ctx context.Context) (string, error)
	// OriginURL is the URL of the remote origin, as git remote get-url prints it.
	OriginURL(ctx context.Context) (string, error)
	// OriginHead is the branch origin/HEAD names, empty when it is not set.
	OriginHead(ctx context.Context) (string, error)
	// RemoteTip is the commit origin has at a branch now.
	RemoteTip(ctx context.Context, base string) (string, error)
	// FetchBase updates refs/remotes/origin/<base>.
	FetchBase(ctx context.Context, base string) error
	// OnBase reports whether a commit is reachable from refs/remotes/origin/<base>.
	OnBase(ctx context.Context, commit, base string) (bool, error)
	// Tree is the tree of a commit.
	Tree(ctx context.Context, commit string) (string, error)
	// MergeTree is the tree of merging head into the first parent of commit. A
	// conflict is an error.
	MergeTree(ctx context.Context, commit, head string) (string, error)
}

// Workspace does the local work around a landing that belongs to other parts
// of Talos.
type Workspace interface {
	// ToBase returns the checkout to the base branch (pipeline-worktree.sh
	// to-base). landingHead is the only tip at which the issue's branch may be
	// deleted.
	ToBase(ctx context.Context, issue int, landingHead string) Checkout
	// RemoveWorktrees removes the issue's worktrees (pipeline-worktree.sh
	// remove). The strings describe unfinished work it saved.
	RemoveWorktrees(ctx context.Context, issue int) ([]string, error)
	// MoveBoard sets the issue's board status (pipeline-status.sh). A move that
	// cannot be verified is an error.
	MoveBoard(ctx context.Context, issue int, status string) error
	// SyncBase merges the base into a pull request's branch when every conflict
	// is mechanical, and pushes it (pipeline-mergebase.sh).
	SyncBase(ctx context.Context, pr int) error
}

// Approvals answers which required approvals a pull request lacks: the labels
// of the enabled roles required at this head that prLabels does not hold. An
// answer that cannot be established is an error.
type Approvals interface {
	Missing(ctx context.Context, pr int, head string, prLabels, issueLabels []string) ([]string, error)
}

// Pause describes one sleep.
type Pause struct {
	// Reason is landing-busy or merge-confirm.
	Reason   string
	Attempt  int
	Duration time.Duration
	Issue    int
}

// Options are the parts a Service works with.
type Options struct {
	Client    Client
	Config    Lookup
	Git       Git
	Workspace Workspace
	Approvals Approvals
	// Root is the checkout the driver runs in; comment templates are read there.
	Root string
	// RunPID is TALOS_RUN_PID and LeasePID is TALOS_LEASE_PID, zero when unset.
	RunPID   int
	LeasePID int
	// ProviderLocks says that the Client takes <common>/talos-landing itself
	// around merge and label writes, as pipeline-vcs.sh does. When false, this
	// package takes it.
	ProviderLocks bool
	// Sleep replaces the plain timer, so that a driver can print its wait and end
	// it on a stop request. An error ends the wait.
	Sleep func(ctx context.Context, p Pause) error
	// OnDue is called for each due action right after its step is recorded. When
	// nil, the actions are only listed in the result.
	OnDue func(ctx context.Context, d Due) error
}

// Service lands pull requests of one clone.
type Service struct {
	opt Options
	cfg settings
}

// New checks the parts and returns a Service. It makes no call.
func New(opt Options) (*Service, error) {
	switch {
	case opt.Client == nil:
		return nil, errors.New("landing: Options.Client is required")
	case opt.Config == nil:
		return nil, errors.New("landing: Options.Config is required")
	case opt.Git == nil:
		return nil, errors.New("landing: Options.Git is required")
	case opt.Workspace == nil:
		return nil, errors.New("landing: Options.Workspace is required")
	case opt.Approvals == nil:
		return nil, errors.New("landing: Options.Approvals is required")
	case opt.RunPID < 0 || opt.LeasePID < 0:
		return nil, errors.New("landing: a negative process id")
	}
	return &Service{opt: opt, cfg: settings{opt.Config}}, nil
}

// ── configuration ───────────────────────────────────────────────────────────

type settings struct {
	lookup Lookup
}

// The v0.29.0 table defaults of the keys this package reads. A key that is not
// listed is empty by default.
var tableDefaults = map[string]string{
	"vcs.provider":               "github",
	"merge.auto":                 "true",
	"merge.auto_sync":            "true",
	"merge.require_current_base": "true",
	"merge.queue":                "off",
	"board.stage_label":          "false",
	"roles.designer":             "false",
	"comments.header":            "**Agent:** {role} (talos)",
	"comments.templates_dir":     "templates/comments",
	"markers.verify_authors":     "true",
	"verify.timeout_ms":          "600000",
	"verify.ci_wait_s":           "900",
}

// str is the value as `cfg` prints it: a list is one item per line.
func (c settings) str(key string) string {
	v, ok := c.lookup(key)
	if !ok {
		return tableDefaults[key]
	}
	return configText(v)
}

func configText(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case []string:
		return strings.Join(t, "\n")
	case []any:
		parts := make([]string, len(t))
		for i, item := range t {
			parts[i] = configText(item)
		}
		return strings.Join(parts, "\n")
	}
	return fmt.Sprint(v)
}

func (c settings) is(key, want string) bool { return strings.ToLower(c.str(key)) == want }

func (c settings) github() bool {
	p := c.str("vcs.provider")
	return p == "github" || p == "github-api"
}

func (c settings) leaseTTL() int64 {
	timeout, ok1 := parseDigits(c.str("verify.timeout_ms"))
	wait, ok2 := parseDigits(c.str("verify.ci_wait_s"))
	if !ok1 || !ok2 {
		return leaseTTLFloor
	}
	return max(timeout/1000+wait, leaseTTLFloor)
}

func (s *Service) base(ctx context.Context) (string, error) {
	b := s.cfg.str("base_branch")
	if b == "" {
		head, err := s.opt.Git.OriginHead(ctx)
		if err != nil {
			return "", err
		}
		b = head
	}
	if b == "" {
		b = "main"
	}
	if !validBranch(b) {
		return "", fmt.Errorf("landing: %q is not a valid base branch", b)
	}
	return b, nil
}

// validBranch is `git check-ref-format refs/heads/<b>`.
func validBranch(b string) bool {
	if b == "" || strings.HasSuffix(b, ".") || strings.Contains(b, "..") || strings.Contains(b, "@{") {
		return false
	}
	for _, r := range b {
		if r <= ' ' || r == 0x7f || strings.ContainsRune(`~^:?*[\`, r) {
			return false
		}
	}
	for _, part := range strings.Split(b, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func (s *Service) paths(ctx context.Context, base string) (statePaths, error) {
	common, err := s.opt.Git.CommonDir(ctx)
	if err != nil {
		return statePaths{}, err
	}
	return newStatePaths(common, base)
}

func (s *Service) ledger(p statePaths) *ledger {
	return &ledger{file: p.lease, ttl: s.cfg.leaseTTL(), runPID: s.opt.RunPID, leasePID: s.opt.LeasePID}
}

// scope identifies the repository and target a record belongs to.
func (s *Service) scope(ctx context.Context, base string) (string, error) {
	origin, err := s.opt.Git.OriginURL(ctx)
	if err != nil {
		return "", err
	}
	provider := s.cfg.str("vcs.provider")
	parts := []string{origin, base, provider, s.cfg.str("vcs.repo"), s.cfg.str("vcs.tracker"), s.cfg.str("vcs.review")}
	if provider == "azure" {
		// Only the configuration names them: `az devops configure` defaults
		// are never read.
		org := strings.TrimSuffix(s.cfg.str("vcs.azure.org_url"), "/")
		project := s.cfg.str("vcs.azure.project")
		if org == "" || project == "" {
			return "", errors.New("landing: the Azure organization and project are not known — set vcs.azure.org_url and vcs.azure.project")
		}
		parts = append(parts, org, project)
	}
	return scopeHash(parts), nil
}

// ── provider calls ──────────────────────────────────────────────────────────

type reply struct {
	// out is stdout without its trailing newlines.
	out string
	// code is the exit status: 0 only without an error, -1 when none is known.
	code int
	err  error
}

func (r reply) text() string {
	if r.err == nil {
		return ""
	}
	return r.err.Error()
}

func (s *Service) do(ctx context.Context, stdin []byte, verb string, args ...string) reply {
	b, err := s.opt.Client.Do(ctx, verb, args, stdin)
	r := reply{out: strings.TrimRight(string(b), "\n"), err: err}
	if err != nil {
		r.code = -1
		var status interface{ ExitCode() int }
		if errors.As(err, &status) && status.ExitCode() != 0 {
			r.code = status.ExitCode()
		}
	}
	return r
}

// locked runs a provider write that must not overlap a landing's final reads
// under <common>/talos-landing, the lock pipeline-vcs.sh takes for it.
func (s *Service) locked(ctx context.Context, p statePaths, stdin []byte, verb string, args ...string) reply {
	if !s.opt.ProviderLocks {
		lock, err := acquireLock(ctx, p.vcsLock, vcsLockWait)
		if err != nil {
			return reply{code: ExitRefused, err: fmt.Errorf("%s: landing lock unavailable; nothing written: %w", verb, err)}
		}
		defer lock.release()
	}
	return s.do(ctx, stdin, verb, args...)
}

var resetRE = regexp.MustCompile(`(?m)^rate-limited reset=([0-9]{1,12})$`)

// retryAfter reads the last `rate-limited reset=<epoch>` line of an error, else
// answers a minute.
func retryAfter(text string) time.Duration {
	all := resetRE.FindAllStringSubmatch(text, -1)
	if len(all) == 0 {
		return time.Minute
	}
	epoch, err := strconv.ParseInt(all[len(all)-1][1], 10, 64)
	if err != nil || epoch == 0 {
		return time.Minute
	}
	return time.Duration(max(epoch-time.Now().Unix(), 1)) * time.Second
}

func (s *Service) pause(ctx context.Context, p Pause) error {
	if s.opt.Sleep != nil {
		return s.opt.Sleep(ctx, p)
	}
	return sleepContext(ctx, p.Duration)
}

// The JSON helpers match keys exactly and tell an absent value from an empty
// one, which struct decoding does not.

func jsonObject(b []byte) (map[string]json.RawMessage, bool) {
	var m map[string]json.RawMessage
	err := json.Unmarshal(b, &m)
	return m, err == nil && m != nil
}

func jsonArray(b []byte) ([]json.RawMessage, bool) {
	var a []json.RawMessage
	err := json.Unmarshal(b, &a)
	return a, err == nil && a != nil
}

func jsonString(b []byte) (string, bool) {
	var p *string
	if json.Unmarshal(b, &p) != nil || p == nil {
		return "", false
	}
	return *p, true
}

func jsonTrue(b []byte) bool {
	var v bool
	return json.Unmarshal(b, &v) == nil && v
}

// labelNames reads the labels member of a view-pr, view-issue or list-issues
// object. With strict, a missing member or one bad name is an error; without
// it, both are passed over as _talos_labels does.
func labelNames(o map[string]json.RawMessage, strict bool) ([]string, bool) {
	names := []string{}
	items, ok := jsonArray(o["labels"])
	if !ok {
		return names, !strict
	}
	for _, item := range items {
		name, ok := jsonString(item)
		if !ok {
			if l, isObject := jsonObject(item); isObject {
				name, ok = jsonString(l["name"])
			}
		}
		if strict && (!ok || name == "") {
			return nil, false
		}
		if ok && !strings.Contains(name, "\n") {
			names = append(names, name)
		} else if strict {
			return nil, false
		}
	}
	return names, true
}

func has(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x, y := append([]string(nil), a...), append([]string(nil), b...)
	sort.Strings(x)
	sort.Strings(y)
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}

// ── authorization ───────────────────────────────────────────────────────────

const (
	labelBlocked    = "pipeline:blocked"
	labelNeedsOwner = "pipeline:needs-owner"
	labelReady      = "pipeline:ready"
	labelMerged     = "pipeline:merged"
	labelApproved   = "pipeline:approved"
	labelSkipQA     = "skip-qa"
	labelQAPass     = "qa:pass"
)

// ErrUnauthorized is returned for a merge without a valid Authorization.
var ErrUnauthorized = errors.New("landing: the merge is not authorized")

// Grant states what a caller's gate approved.
type Grant struct {
	// Verdict must be VerdictMerge. The zero value authorizes nothing.
	Verdict Verdict
	PR      int
	Issue   int
	// Head is the approved head commit, 40 lowercase hex digits.
	Head string
	// Base is the branch the merge goes to.
	Base string
	// PRLabels and IssueLabels are the two label sets the gate judged. An empty
	// set is valid; a nil one means it was not read, and is refused.
	PRLabels    []string
	IssueLabels []string
	// CIRuns is the CI run count to record, empty when unknown.
	CIRuns string
	// BaseSHA and Tree bind a merge queue's landing to the base commit and the
	// tree its candidate was tested with. Set both or neither.
	BaseSHA string
	Tree    string
}

// Authorization is a caller's explicit go-ahead for one merge of one head. The
// zero value authorizes nothing.
type Authorization struct {
	grant   Grant
	granted bool
}

// Grant returns a copy of what was authorized.
func (a Authorization) Grant() Grant { return a.grant.clone() }

func (g Grant) clone() Grant {
	g.PRLabels = slices.Clone(g.PRLabels)
	g.IssueLabels = slices.Clone(g.IssueLabels)
	return g
}

// Authorize turns a merge verdict into an Authorization. Nothing in this
// package calls it: the decision to merge is the caller's.
func Authorize(g Grant) (Authorization, error) {
	bad := func(why string) (Authorization, error) {
		return Authorization{}, fmt.Errorf("%w: %s", ErrUnauthorized, why)
	}
	switch {
	case g.Verdict != VerdictMerge:
		return bad("the gate's verdict is not merge")
	case g.PR <= 0 || g.Issue <= 0:
		return bad("the pull request or issue number is missing")
	case !shaRE.MatchString(g.Head):
		return bad("the head is not a full commit id")
	case !validBranch(g.Base):
		return bad("the base branch is missing or invalid")
	case g.PRLabels == nil || g.IssueLabels == nil:
		return bad("a label set was not read")
	case g.CIRuns != "" && !digitsRE.MatchString(g.CIRuns):
		return bad("the CI run count is not a number")
	case (g.BaseSHA != "" || g.Tree != "") && !(shaRE.MatchString(g.BaseSHA) && shaRE.MatchString(g.Tree)):
		return bad("a queued merge needs both the base commit and the tested tree")
	}
	for _, name := range append(append([]string{}, g.PRLabels...), g.IssueLabels...) {
		if name == "" || strings.ContainsAny(name, "\x00\r\n") {
			return bad("a label name is unreadable")
		}
		if name == labelBlocked || name == labelNeedsOwner {
			return bad("the pull request or issue carries " + name)
		}
	}
	return Authorization{grant: g.clone(), granted: true}, nil
}

// Snapshot is the landing snapshot of the merge-pr call in progress. A Client
// that can read the raw provider objects repeats the guard on them with it.
type Snapshot struct {
	Issue       int
	PRLabels    []string
	IssueLabels []string
	BaseSHA     string
	Tree        string
}

// Environ is the snapshot as the environment v0.29.0's merge-pr reads. Empty
// values are set, not left out: a partial snapshot is refused there.
func (s Snapshot) Environ() []string {
	return []string{
		"TALOS_MERGE_ISSUE=" + strconv.Itoa(s.Issue),
		"TALOS_MERGE_PR_LABELS=" + strings.Join(s.PRLabels, "\n"),
		"TALOS_MERGE_ISSUE_LABELS=" + strings.Join(s.IssueLabels, "\n"),
		"TALOS_MERGE_BASE_SHA=" + s.BaseSHA,
		"TALOS_MERGE_TREE=" + s.Tree,
	}
}

type snapshotKey struct{}

// SnapshotFrom returns the snapshot of a guarded merge-pr call. Only the
// context of that one call carries it.
func SnapshotFrom(ctx context.Context) (Snapshot, bool) {
	s, ok := ctx.Value(snapshotKey{}).(Snapshot)
	return s, ok
}

// ── the base lock ───────────────────────────────────────────────────────────

// BaseLock is the one landing at a time per base branch. It is held from before
// the record is read or written until the landing is settled.
type BaseLock struct {
	base       string
	paths      statePaths
	lock       *fileLock
	queueScope string // pinned before the queue builds any candidate
}

// Release gives the lock back. A lock taken over by someone else is left alone.
func (l *BaseLock) Release() {
	if l != nil {
		l.lock.release()
	}
}

func (l *BaseLock) held() bool { return l != nil && l.lock.held() }

// HeldFor checks both the branch (distinct branches can share a file-safe
// name) and the exact claim, not just the PID in the lock directory.
func (l *BaseLock) HeldFor(base string) bool { return l != nil && l.base == base && l.lock.held() }

// TryQueueBase takes the queue's exact lock without waiting. Unlike TryBase,
// it admits a pending record: the first action under this lock is RecoverHeld.
func (s *Service) TryQueueBase(ctx context.Context, base, gitDir, path string) (*BaseLock, error) {
	b, err := s.base(ctx)
	if err != nil || b != base {
		return nil, errors.New("landing: queue base does not match the checkout")
	}
	common, err := s.opt.Git.CommonDir(ctx)
	if err != nil || !filepath.IsAbs(common) {
		return nil, errors.New("landing: cannot resolve the queue checkout")
	}
	// The queue resolves symlinks in the common directory, including those
	// in linked worktree paths. Keep the journal on that same directory.
	dir, err := filepath.EvalSymlinks(common)
	if err != nil || dir != gitDir || path != filepath.Join(dir, "talos-queue-"+fileSafe(base)+lockDirSuffix) {
		return nil, errors.New("landing: queue lock does not match the checkout")
	}
	p, err := newStatePaths(dir, base)
	if err != nil {
		return nil, err
	}
	lock, err := acquireLock(ctx, p.baseLock, 0)
	if errors.Is(err, errLockTimeout) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	scope, err := s.scope(ctx, base)
	if err != nil || !lock.held() || ctx.Err() != nil {
		lock.release()
		return nil, errors.New("landing: queue lock or repository identity unavailable")
	}
	return &BaseLock{base: base, paths: p, lock: lock, queueScope: scope}, nil
}

// A queue can hold the lock across a long CI wait. A redirected checkout
// must not use the old clone's journal or its independently held lock.
func (s *Service) queueCheckout(ctx context.Context, lock *BaseLock) bool {
	common, err := s.opt.Git.CommonDir(ctx)
	if err != nil || !filepath.IsAbs(common) {
		return false
	}
	dir, err := filepath.EvalSymlinks(common)
	return err == nil && dir == filepath.Dir(lock.paths.baseLock)
}

// LockState is the answer of AcquireBase.
type LockState int

const (
	// LockBusy: a hard stop, `merge-failed recovery=busy`.
	LockBusy LockState = iota
	// LockHeld: the caller holds the lock and must release it.
	LockHeld
	// LockNotNeeded: not held, and the run can go on without it.
	LockNotNeeded
	// LockWait: another live process is landing, `action=wait
	// reason=landing-busy`. Nothing of this run was sent.
	LockWait
	// LockRegate: the wait before a merge is over and the lock is free again. The
	// old gate answer is no longer good: gate the pull request again.
	LockRegate
)

// LockRequest says who asks for the base lock.
type LockRequest struct {
	// Target is the run's --issue, zero for an untargeted run. A targeted run
	// never waits.
	Target int
	// PR and Issue are set when the lock is taken right before their merge.
	PR    int
	Issue int
	// Retry is --wait-retry: up to five sleeps, from 30 seconds doubling.
	Retry bool
}

// LockResult carries the lock when State is LockHeld.
type LockResult struct {
	State    LockState
	Lock     *BaseLock
	Attempts int
	Warnings []Warning
}

// AcquireBase takes the base lock at the start of a run or right before a merge.
func (s *Service) AcquireBase(ctx context.Context, req LockRequest) (LockResult, error) {
	var res LockResult
	if req.Target < 0 || req.PR < 0 || (req.PR > 0) != (req.Issue > 0) {
		return res, errors.New("landing: invalid lock request")
	}
	base, err := s.base(ctx)
	if err != nil {
		return res, err
	}
	p, err := s.paths(ctx, base)
	if err != nil {
		return res, err
	}
	merging := req.PR > 0
	missed := false
	for {
		var patience time.Duration
		if missed {
			patience = time.Second
		}
		lock, err := acquireLock(ctx, p.baseLock, patience)
		if err == nil {
			if merging && res.Attempts > 0 {
				lock.release()
				res.State = LockRegate
				return res, nil
			}
			res.State = LockHeld
			res.Lock = &BaseLock{base: base, paths: p, lock: lock}
			return res, nil
		}
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if req.Target > 0 {
			if !merging && unrelated(p.record, req.Target) {
				res.State = LockNotNeeded
			}
			return res, nil
		}
		if !merging && absent(p.record) {
			res.State = LockNotNeeded
			return res, nil
		}
		if !landingInProgress(p) {
			// The lock can change hands between the two reads: look once more.
			if missed {
				return res, nil
			}
			missed = true
			continue
		}
		missed = false
		if !req.Retry || res.Attempts == 5 {
			res.State = LockWait
			return res, nil
		}
		if merging && res.Attempts == 0 {
			if err := s.ledger(p).releaseOwn(ctx, req.Issue); err != nil {
				res.Warnings = append(res.Warnings, Warning{Reason: "lease-release-failed", Issue: req.Issue})
			}
		}
		res.Attempts++
		nap := Pause{Reason: "landing-busy", Attempt: res.Attempts, Duration: 30 * time.Second << (res.Attempts - 1), Issue: req.Issue}
		if err := s.pause(ctx, nap); err != nil {
			return res, err
		}
	}
}

// landingInProgress is the proof of an ordinary landing elsewhere: another live
// process owns the base lock, and a record, when there is one, can be read.
func landingInProgress(p statePaths) bool {
	pid, ok := lockHolder(p.baseLock)
	if !ok || pid == strconv.Itoa(os.Getpid()) || !pidLive(pid) {
		return false
	}
	if absent(p.record) {
		return true
	}
	_, err := readRecord(p.record)
	return err == nil
}

// unrelated reports a readable record that does not name the target issue. The
// run can work on that issue, but a second landing cannot begin.
func unrelated(record string, target int) bool {
	if target <= 0 {
		return false
	}
	r, err := readRecord(record)
	return err == nil && !r.Names(target)
}

// CommonDir is the git common directory this service lands from, where the
// driver keeps the state that holds a pull request from landing (#1766).
func (s *Service) CommonDir(ctx context.Context) (string, error) {
	return s.opt.Git.CommonDir(ctx)
}

// Pending returns the base's landing record, nil when there is none. A sweep
// must not close issues or remove worktrees while it answers anything else. A
// record that cannot be read is an error.
func (s *Service) Pending(ctx context.Context) (*Record, error) {
	base, err := s.base(ctx)
	if err != nil {
		return nil, err
	}
	p, err := s.paths(ctx, base)
	if err != nil {
		return nil, err
	}
	if absent(p.record) {
		return nil, nil
	}
	return readRecord(p.record)
}

// ── the merge ───────────────────────────────────────────────────────────────

// Outcome says what a merge call came to.
type Outcome int

const (
	// OutcomeUnverified: the merge may have landed. The record stays; do not
	// send it again. Recover settles it.
	OutcomeUnverified Outcome = iota
	// OutcomeLanded: merged, and all bookkeeping is done.
	OutcomeLanded
	// OutcomeIncomplete: merged, but bookkeeping is left. The record stays, and
	// Recover resumes it.
	OutcomeIncomplete
	// OutcomeRefused: nothing was merged.
	OutcomeRefused
	// OutcomeRateLimited: nothing was merged; try again after RetryAfter.
	OutcomeRateLimited
	// OutcomeNotMerged: the answer was unclear, and the provider then proved that
	// the merge did not land and no longer can.
	OutcomeNotMerged
	// OutcomeBusy: another landing is unresolved or the lock has no proven
	// holder. Nothing was sent.
	OutcomeBusy
	// OutcomeWait: another live process is landing. Nothing was sent.
	OutcomeWait
	// OutcomeRegate: the lock was waited for, or another landing's receipt was
	// settled. Nothing was sent; gate again.
	OutcomeRegate
	// OutcomeArmed: the provider holds the merge of this head until its own rules
	// are met. Nothing is merged, and nothing may be sent again.
	OutcomeArmed
	// OutcomeHumanMerge: nothing was merged, and a person has to.
	OutcomeHumanMerge
)

// Result reports one merge.
type Result struct {
	Outcome Outcome
	// Reason names why nothing was merged or why the landing is unverified.
	Reason string
	// Merged says that the provider confirmed the merge.
	Merged bool
	// Commit is the exact merge commit when confirmed by a tree proof.
	Commit string
	// Pending says that the landing record is still there.
	Pending bool
	// ExitCode is merge-pr's status, -1 when it had none. It is only set when
	// Sent is true.
	ExitCode int
	// Sent says that merge-pr was called. It is called at most once.
	Sent       bool
	RetryAfter time.Duration
	// Gate is the repeated gate's answer when that is what refused the merge.
	Gate *GateResult
	// Post reports the bookkeeping after a confirmed merge.
	Post     *PostMerge
	Warnings []Warning
	// Refusal is the provider's own reason for a refused merge.
	Refusal Refusal
	// Holder is the receipt that was in the way, as first read, Settled what
	// became of it, and Detail why it could not be settled.
	Holder  *Record
	Settled RecoveryState
	Detail  string
}

func refused(reason string) Result { return Result{Outcome: OutcomeRefused, Reason: reason} }

// Land takes the base lock, merges once and releases the lock.
func (s *Service) Land(ctx context.Context, auth Authorization, target int, retry bool) (Result, error) {
	if !auth.granted {
		return refused("unauthorized"), ErrUnauthorized
	}
	got, err := s.AcquireBase(ctx, LockRequest{Target: target, PR: auth.grant.PR, Issue: auth.grant.Issue, Retry: retry})
	if err != nil {
		return Result{Outcome: OutcomeBusy, Reason: "lock-unavailable", Warnings: got.Warnings}, err
	}
	var res Result
	switch got.State {
	case LockHeld:
		defer got.Lock.Release()
		res, err = s.Merge(ctx, got.Lock, auth)
	case LockWait:
		res = Result{Outcome: OutcomeWait, Reason: "landing-busy"}
	case LockRegate:
		res = Result{Outcome: OutcomeRegate, Reason: "landing-busy"}
	default:
		res = Result{Outcome: OutcomeBusy, Reason: "busy"}
	}
	res.Warnings = append(got.Warnings, res.Warnings...)
	return res, err
}

// Merge lands one authorized pull request under a base lock the caller holds. It
// repeats the gate's reads, records the intent, reads head, labels, state and
// base once more, sends merge-pr once, and settles the answer.
func (s *Service) Merge(ctx context.Context, lock *BaseLock, auth Authorization) (Result, error) {
	if !auth.granted {
		return refused("unauthorized"), ErrUnauthorized
	}
	g := auth.grant
	if !lock.held() {
		return Result{Outcome: OutcomeBusy, Reason: "lock-not-held"}, errors.New("landing: the base lock is not held")
	}
	if s.cfg.str("vcs.provider") == "file" {
		return refused("invalid-snapshot"), errors.New("landing: the file provider has no pull requests")
	}
	base, err := s.base(ctx)
	if err != nil {
		return refused("base-unresolved"), err
	}
	if base != lock.base || base != g.Base {
		return refused("base-changed"), fmt.Errorf("%w: it is for base %q, not %q", ErrUnauthorized, g.Base, base)
	}
	if lock.queueScope != "" && (g.Tree == "" || s.queueMode() != queueTalos || s.cfg.str("merge.auto") != "true") {
		return refused("unauthorized"), ErrUnauthorized
	}
	p := lock.paths
	if !absent(p.record) {
		if lock.queueScope != "" {
			return Result{Outcome: OutcomeBusy, Reason: "landing-pending", Pending: true}, nil
		}
		return s.settleHolder(ctx, lock, g), ctx.Err()
	}
	scope, err := s.scope(ctx, base)
	if err != nil {
		return refused("scope-unresolved"), err
	}
	if lock.queueScope != "" && (scope != lock.queueScope || !s.queueCheckout(ctx, lock)) {
		return Result{Outcome: OutcomeBusy, Reason: "landing-scope-changed"}, nil
	}
	if res, ok, err := s.regate(ctx, g); !ok {
		return res, err
	}
	issues, ok := s.batch(ctx, g.Issue)
	if !ok {
		res := refused("batch-members-unreadable")
		res.Warnings = []Warning{{Reason: "batch-members-unreadable", Issue: g.Issue}}
		return res, nil
	}

	rec := &Record{Scope: scope, PR: g.PR, Lead: g.Issue, Head: g.Head, Tree: g.Tree, CIRuns: g.CIRuns, Issues: issues}
	if err := beginRecord(p.record, lock.lock, rec); err != nil {
		if errors.Is(err, errRecordExists) {
			return Result{Outcome: OutcomeBusy, Reason: "landing-pending", Pending: true}, nil
		}
		return Result{Outcome: OutcomeRefused, Reason: "landing-write-failed", Pending: !absent(p.record)}, err
	}
	return s.send(ctx, lock, rec, g)
}

// batch reads the open batch members of the lead while the provider still has
// the open issues. An unsupported, partial or malformed answer is no answer.
func (s *Service) batch(ctx context.Context, lead int) ([]int, bool) {
	r := s.do(ctx, nil, "batch-members", strconv.Itoa(lead))
	if r.code != 0 {
		return nil, false
	}
	issues := []int{lead}
	if r.out == "" {
		return issues, true
	}
	for _, line := range strings.Split(r.out, "\n") {
		n, err := strconv.Atoi(line)
		if err != nil || !numberRE.MatchString(line) {
			return nil, false
		}
		for _, seen := range issues {
			if seen == n {
				return nil, false
			}
		}
		issues = append(issues, n)
	}
	return issues, true
}

// regate repeats the gate at the authorized head and compares its label sets.
// A queued merge was judged on its candidate, so only its approvals are read.
func (s *Service) regate(ctx context.Context, g Grant) (Result, bool, error) {
	if g.Tree != "" {
		reason, wait := s.queuedApprovals(ctx, g)
		if reason == "" {
			return Result{}, true, nil
		}
		res := refused(reason)
		if wait > 0 {
			res.Outcome, res.RetryAfter = OutcomeRateLimited, wait
		}
		return res, false, nil
	}
	gate, err := s.Gate(ctx, GateRequest{PR: g.PR, Issue: g.Issue, Head: g.Head})
	if err != nil {
		var stop *StopError
		if errors.As(err, &stop) {
			return refused(stop.Reason), false, nil
		}
		return refused("gate-failed"), false, err
	}
	res := Result{Outcome: OutcomeRefused, Reason: gate.Reason, Gate: &gate}
	switch {
	case gate.Reason == "rate-limited":
		res.Outcome, res.RetryAfter = OutcomeRateLimited, gate.RetryAfter
	case gate.Verdict != VerdictMerge:
		if res.Reason == "" {
			res.Reason = "verdict-" + gate.Verdict.String()
		}
	case gate.Base != g.Base:
		res.Reason = "base-changed"
	case !sameSet(gate.PRLabels, g.PRLabels) || !sameSet(gate.IssueLabels, g.IssueLabels):
		res.Reason = "labels-changed"
	default:
		return Result{}, true, nil
	}
	return res, false, nil
}

func (s *Service) queuedApprovals(ctx context.Context, g Grant) (string, time.Duration) {
	waived := has(g.PRLabels, labelSkipQA) || has(g.IssueLabels, labelSkipQA)
	if !waived {
		snapshot := g.clone()
		missing, err := s.opt.Approvals.Missing(ctx, g.PR, g.Head, snapshot.PRLabels, snapshot.IssueLabels)
		if err != nil {
			return "approvals-unverified", 0
		}
		if len(missing) > 0 {
			return "approvals-missing", 0
		}
	} else if len(g.PRLabels) == 0 {
		return "", 0
	}
	r := s.do(ctx, nil, "check-approval-sha", strconv.Itoa(g.PR), "--stale-list", "--head", g.Head, "--active-only")
	switch {
	case r.code == 0 || r.code == 3 && waived:
		return "", 0
	case r.code == 1:
		return "approvals-stale", 0
	case r.code == ExitRateLimited:
		return "rate-limited", retryAfter(r.text())
	}
	return "approvals-unverified", 0
}

// send makes the final reads and the one merge-pr call of a recorded landing.
func (s *Service) send(ctx context.Context, lock *BaseLock, rec *Record, g Grant) (Result, error) {
	p := lock.paths
	// drop is for an answer that proves nothing was written.
	drop := func(res Result) (Result, error) {
		if err := removeRecord(p.record, lock.lock, rec); err != nil {
			res.Pending = !absent(p.record)
			res.Warnings = append(res.Warnings, Warning{Reason: "landing-write-failed", Issue: rec.Lead, PR: rec.PR})
			return res, err
		}
		return res, nil
	}
	var vcs *fileLock
	if !s.opt.ProviderLocks {
		var err error
		if vcs, err = acquireLock(ctx, p.vcsLock, vcsLockWait); err != nil {
			return drop(refused("landing-lock-unavailable"))
		}
		defer vcs.release()
	}
	if err := s.guard(ctx, g); err != nil {
		reason := "stale-snapshot"
		switch {
		case errors.Is(err, errBaseMoved):
			reason = "base-moved"
		case errors.Is(err, errBaseUnverified):
			reason = "base-unverified"
		}
		res := refused(reason)
		res.Warnings = []Warning{{Reason: reason, Issue: rec.Lead, PR: rec.PR, Detail: err.Error()}}
		return drop(res)
	}
	if lock.queueScope != "" {
		scope, err := s.scope(ctx, lock.base)
		if err != nil || scope != lock.queueScope || !s.queueCheckout(ctx, lock) {
			return drop(refused("landing-scope-changed"))
		}
	}
	// The locks and the record must still be ours, and nobody asked to stop.
	if !lock.held() || !recordUnchanged(p.record, rec) || !s.opt.ProviderLocks && !vcs.held() || ctx.Err() != nil {
		return drop(refused("landing-interrupted"))
	}

	snapshot := Snapshot{Issue: g.Issue, PRLabels: g.PRLabels, IssueLabels: g.IssueLabels, BaseSHA: g.BaseSHA, Tree: g.Tree}
	pr := strconv.Itoa(g.PR)
	notice := &mergeNotice{pr: pr}
	attempt := context.WithValue(ctx, snapshotKey{}, snapshot)
	attempt = context.WithValue(attempt, noticeKey{}, notice)
	r := s.do(attempt, nil, "merge-pr", pr, "--sha", g.Head)
	branch := notice.finish()
	res := Result{Sent: true, ExitCode: r.code}
	switch r.code {
	case ExitRefused:
		res.Outcome, res.Reason, res.Refusal = OutcomeRefused, "merge-refused", refusalOf(r.text())
		return drop(res)
	case ExitArmed:
		res.Outcome, res.Reason = OutcomeArmed, "auto-merge-armed"
		if err := keepArmed(p, lock.lock, rec); err != nil {
			res.Pending = !absent(p.record)
			res.Warnings = append(res.Warnings, Warning{Reason: "landing-write-failed", Issue: rec.Lead, PR: rec.PR})
			return res, err
		}
		return res, nil
	case ExitHumanMerge:
		res.Outcome, res.Reason, res.Refusal = OutcomeHumanMerge, HumanMergeRefused, refusalOf(r.text())
		if err := keepHuman(p, lock.lock, rec.PR, rec.Head); err != nil {
			res.Outcome = OutcomeRefused
			res.Warnings = append(res.Warnings, Warning{Reason: "landing-write-failed", Issue: rec.Lead, PR: rec.PR})
		}
		return drop(res)
	case ExitRateLimited:
		res.Outcome, res.Reason, res.RetryAfter = OutcomeRateLimited, "rate-limited", retryAfter(r.text())
		return drop(res)
	case 0:
		var confirmed bool
		if res.Commit, confirmed = s.confirmed(ctx, rec, lock.base); !confirmed {
			res.Outcome, res.Reason, res.Pending = OutcomeUnverified, "completion-unverified", true
			return res, nil
		}
	default:
		// Lost or unclear. Only the pull request's own state can settle it.
		var state landingState
		state, res.Commit = s.outcome(ctx, rec, lock.base)
		switch state {
		case landingLanded:
		case landingDead:
			res.Outcome, res.Reason = OutcomeNotMerged, "not-merged"
			return drop(res)
		default:
			res.Outcome, res.Reason, res.Pending = OutcomeUnverified, "merge-failed", true
			return res, nil
		}
	}
	res.Merged = true
	if r.code != 0 || branch == "" {
		branch = branchLeft(r.out)
	}
	if branch != "" {
		res.Warnings = append(res.Warnings, Warning{Reason: "branch-left", Issue: rec.Lead, Detail: branch})
	}
	// The label writes that follow take this lock themselves.
	vcs.release()
	post, done := s.settleMerged(ctx, lock, rec, false)
	res.Post = &post
	res.Outcome = OutcomeLanded
	if !done {
		res.Outcome, res.Reason, res.Pending = OutcomeIncomplete, "bookkeeping-incomplete", true
	}
	return res, nil
}

var branchLeftRE = regexp.MustCompile(`(?m)merge-pr: PR #[0-9]+ merged, but its branch '(.*)' could not be deleted$`)

func branchLeft(out string) string {
	if m := branchLeftRE.FindStringSubmatch(out); m != nil {
		return m[1]
	}
	return ""
}

// The base branch's tip read by guard on GitHub: definitely another commit, or
// not read. Other providers keep the single stale-snapshot refusal.
var (
	errBaseMoved      = errors.New("the base branch is at another commit")
	errBaseUnverified = errors.New("the base branch's commit cannot be read")
)

// guard is the last look before the write: the pull request is open, ready, at
// the authorized head and base, the issue is open, and both label sets are
// exactly the authorized ones. An answer that cannot be read is a refusal.
func (s *Service) guard(ctx context.Context, g Grant) error {
	provider, pr := s.cfg.str("vcs.provider"), strconv.Itoa(g.PR)

	r := s.do(ctx, nil, "view-issue", strconv.Itoa(g.Issue))
	issue, ok := jsonObject([]byte(r.out))
	if r.code != 0 || !ok {
		return errors.New("the issue cannot be read")
	}
	if n, given := issue["number"]; given && string(n) != strconv.Itoa(g.Issue) {
		return errors.New("another issue answered")
	}
	if _, given := issue["pull_request"]; given {
		return errors.New("the issue is a pull request")
	}
	state, ok := jsonString(issue["state"])
	if !ok || !openState(provider, state) {
		return errors.New("the issue is not open")
	}
	labels, ok := labelNames(issue, true)
	if !ok || !sameSet(labels, g.IssueLabels) {
		return errors.New("the issue labels changed")
	}

	r = s.do(ctx, nil, "view-pr", pr)
	view, ok := jsonObject([]byte(r.out))
	if r.code != 0 || !ok || prBase(view) != g.Base {
		return errors.New("the base branch changed or cannot be read")
	}
	if n, given := view["number"]; given && string(n) != pr {
		return errors.New("another pull request answered")
	}
	if jsonTrue(view["merge_when_pipeline_succeeds"]) {
		return errors.New("a merge is already scheduled")
	}
	if g.BaseSHA != "" {
		// GitHub's baseRefOid is the base commit the pull request recorded, which
		// stays behind when the branch advances, so it is no evidence of the tip
		// there: origin's tip is read below, and the provider's by merge-pr.
		github := s.cfg.github()
		if raw, given := view["baseRefOid"]; given && !github {
			if tip, ok := jsonString(raw); !ok || tip != g.BaseSHA {
				return errors.New("the base commit changed")
			}
		}
		if raw, given := view["headRefOid"]; given {
			if head, ok := jsonString(raw); !ok || head != g.Head {
				return errors.New("the pull request head changed")
			}
		}
		if _, given := view["labels"]; given {
			if labels, ok := labelNames(view, true); !ok || !sameSet(labels, g.PRLabels) {
				return errors.New("the pull request labels changed")
			}
		}
		tip, err := s.opt.Git.RemoteTip(ctx, g.Base)
		switch {
		case !github && (err != nil || tip != g.BaseSHA):
			return errors.New("the base commit changed or cannot be read")
		case err != nil || !shaRE.MatchString(tip):
			return errBaseUnverified
		case tip != g.BaseSHA:
			return errBaseMoved
		}
	}
	if r = s.do(ctx, nil, "pr-is-draft", pr); r.code != 1 || r.out != "ready" {
		return errors.New("the pull request is a draft or cannot be read")
	}
	// pr-state --labels fails on a missing label set, where view-pr shows none.
	r = s.do(ctx, nil, "pr-state", pr, "--labels")
	lines := strings.Split(r.out, "\n")
	if r.code != 0 || lines[0] != "open" {
		return errors.New("the pull request is not open")
	}
	if !sameSet(lines[1:], g.PRLabels) {
		return errors.New("the pull request labels changed")
	}
	if r = s.do(ctx, nil, "pr-head", pr); r.code != 0 || r.out != g.Head {
		return errors.New("the head moved or cannot be read")
	}
	return nil
}

func openState(provider, state string) bool {
	switch provider {
	case "gitlab":
		return state == "opened"
	case "azure":
		switch strings.ToLower(strings.TrimSpace(state)) {
		case "", "closed", "done", "removed":
			return false
		}
		return true
	}
	return state == "open"
}

// prBase reads the target branch of a view-pr object in any provider's shape.
func prBase(view map[string]json.RawMessage) string {
	for _, key := range []string{"baseRefName", "target_branch", "targetBranch", "targetRefName"} {
		if name, ok := jsonString(view[key]); ok && name != "" {
			return strings.TrimPrefix(name, "refs/heads/")
		}
	}
	return ""
}

// confirmed checks an acknowledged merge. A queued one must have landed the
// tested tree. A direct one must read as merged, since an adapter can accept a
// merge that the provider only scheduled.
func (s *Service) confirmed(ctx context.Context, rec *Record, base string) (string, bool) {
	if rec.Tree != "" {
		commit, err := s.verifiedCommit(ctx, rec.PR, rec.Tree, base, "")
		return commit, err == nil
	}
	for try := 1; ; try++ {
		r := s.do(ctx, nil, "pr-state", strconv.Itoa(rec.PR))
		if r.code == 0 && r.out == "merged" {
			return "", true
		}
		if try == 3 {
			return "", false
		}
		if s.pause(ctx, Pause{Reason: "merge-confirm", Attempt: try, Duration: time.Second, Issue: rec.Lead}) != nil {
			return "", false
		}
	}
}

// ── settling ────────────────────────────────────────────────────────────────

type landingState int

const (
	landingUnknown landingState = iota
	landingLanded
	landingDead
)

// outcome is what the provider says became of the recorded merge. The head is
// read before the state: once it has moved, the write bound to the recorded
// head is refused, so a later `open` also rules out a landing between the two
// reads. An open pull request still at that head proves nothing, since the
// write may be in flight, nor does a state that contradicts bookkeeping already
// started for a confirmed merge.
func (s *Service) outcome(ctx context.Context, rec *Record, base string) (landingState, string) {
	pr := strconv.Itoa(rec.PR)
	r := s.do(ctx, nil, "pr-head", pr)
	if r.code != 0 || !shaRE.MatchString(r.out) {
		return landingUnknown, ""
	}
	moved := r.out != rec.Head
	if !moved {
		if commit, err := s.verifiedCommit(ctx, rec.PR, rec.Tree, base, ""); err == nil {
			return landingLanded, commit
		}
	}
	r = s.do(ctx, nil, "pr-state", pr)
	if r.code != 0 {
		return landingUnknown, ""
	}
	if r.out == "merged" && moved {
		if commit, err := s.verifiedCommit(ctx, rec.PR, rec.Tree, base, rec.Head); err == nil {
			return landingLanded, commit
		}
		return landingUnknown, ""
	}
	if rec.Steps != noValue {
		return landingUnknown, ""
	}
	if r.out == "closed" || r.out == "open" && moved {
		return landingDead, ""
	}
	return landingUnknown, ""
}

// VerifyTree checks that a merged pull request's commit is on the base branch
// and has the tested tree (`pipeline-landing.sh verify`). On an error, do not
// repeat the merge.
func (s *Service) VerifyTree(ctx context.Context, pr int, tree string) error {
	if !shaRE.MatchString(tree) {
		return errors.New("landing: the tree is not a full object id")
	}
	base, err := s.base(ctx)
	if err != nil {
		return err
	}
	return s.verify(ctx, pr, tree, base, "")
}

// verify identifies a landing by the provider's merge commit, not by whatever
// the branch points to now. With a reviewed head and no tested tree, the landed
// tree must be the one that merging exactly that head produces: ancestry alone
// would accept later commits.
func (s *Service) verify(ctx context.Context, pr int, tree, base, head string) error {
	_, err := s.verifiedCommit(ctx, pr, tree, base, head)
	return err
}

func (s *Service) verifiedCommit(ctx context.Context, pr int, tree, base, head string) (string, error) {
	if pr <= 0 || tree != "" && !shaRE.MatchString(tree) || !validBranch(base) {
		return "", errors.New("landing: nothing to verify against")
	}
	r := s.do(ctx, nil, "pr-merge-commit", strconv.Itoa(pr))
	if r.code != 0 || !shaRE.MatchString(r.out) {
		return "", errors.New("landing: the merge commit cannot be read")
	}
	commit := r.out
	if err := s.opt.Git.FetchBase(ctx, base); err != nil {
		return "", err
	}
	on, err := s.opt.Git.OnBase(ctx, commit, base)
	if err != nil {
		return "", err
	}
	if !on {
		return "", errors.New("landing: the merge commit is not on the base branch")
	}
	if tree == "" {
		if head == "" {
			return commit, nil
		}
		if tree, err = s.opt.Git.MergeTree(ctx, commit, head); err != nil {
			return "", err
		}
	}
	actual, err := s.opt.Git.Tree(ctx, commit)
	if err != nil {
		return "", err
	}
	if actual != tree || !shaRE.MatchString(actual) {
		return "", errors.New("landing: another tree landed")
	}
	return commit, nil
}

// settleMerged runs the bookkeeping of a confirmed merge, and drops the record
// only once all of it went through. One found by a later run is first stored as
// settled.
func (s *Service) settleMerged(ctx context.Context, lock *BaseLock, rec *Record, found bool) (PostMerge, bool) {
	post := s.postMerge(ctx, lock, rec)
	if !post.settled(len(rec.Issues)) {
		return post, false
	}
	var err error
	if found {
		err = logSettled(lock.paths, lock.lock, "landed", rec)
	}
	if err == nil {
		err = removeRecord(lock.paths.record, lock.lock, rec)
	}
	if err != nil {
		post.Warnings = append(post.Warnings, Warning{Reason: "landing-write-failed", Issue: rec.Lead})
		return post, false
	}
	post.Complete = true
	return post, true
}

// ── recovery ────────────────────────────────────────────────────────────────

// RecoveryState is the answer of Recover.
type RecoveryState int

const (
	// RecoveryUnverified: a hard stop, `merge-failed recovery=unverified`.
	RecoveryUnverified RecoveryState = iota
	// RecoveryNone: there is no pending landing.
	RecoveryNone
	// RecoveryDone: the merge had landed and its bookkeeping is now finished.
	RecoveryDone
	// RecoveryRetired: the merge did not land and no longer can. The record is
	// gone and the run goes on.
	RecoveryRetired
	// RecoveryUnrelated: the pending landing does not name the target issue. The
	// run can work on it, but nothing merges until the record is settled.
	RecoveryUnrelated
	// RecoveryBusy: a hard stop, `merge-failed recovery=busy`.
	RecoveryBusy
	// RecoveryWait: another live process is landing.
	RecoveryWait
)

// Recovery reports a settled or unsettled pending landing.
type Recovery struct {
	State RecoveryState
	// Record is the pending record as first read, nil when it is unreadable.
	Record *Record
	Post   *PostMerge
	// Reason is the warning that explains an unverified landing, when one does.
	Reason   string
	Warnings []Warning
}

// Recover settles the landing an earlier run left, taking and releasing the
// base lock. It resumes bookkeeping, never the merge request. target is the
// run's --issue, zero for an untargeted run.
func (s *Service) Recover(ctx context.Context, target int, retry bool) (Recovery, error) {
	base, err := s.base(ctx)
	if err != nil {
		return Recovery{}, err
	}
	p, err := s.paths(ctx, base)
	if err != nil {
		return Recovery{}, err
	}
	if absent(p.record) {
		return Recovery{State: RecoveryNone}, nil
	}
	got, err := s.AcquireBase(ctx, LockRequest{Target: target, Retry: retry})
	if err != nil {
		return Recovery{State: RecoveryBusy, Warnings: got.Warnings}, err
	}
	res := Recovery{State: RecoveryBusy}
	switch got.State {
	case LockHeld:
		defer got.Lock.Release()
		res = s.RecoverHeld(ctx, got.Lock, target)
	case LockNotNeeded:
		res.State = RecoveryNone
		if target > 0 {
			res.State = RecoveryUnrelated
			res.Record, _ = readRecord(p.record)
		}
	case LockWait:
		res.State = RecoveryWait
	}
	res.Warnings = append(got.Warnings, res.Warnings...)
	return res, nil
}

// RecoverHeld is Recover under a base lock the caller holds.
func (s *Service) RecoverHeld(ctx context.Context, lock *BaseLock, target int) Recovery {
	if !lock.held() {
		return Recovery{State: RecoveryBusy}
	}
	if lock.queueScope != "" {
		base, err := s.base(ctx)
		if err != nil || base != lock.base || !s.queueCheckout(ctx, lock) {
			return Recovery{Reason: "landing-scope-changed"}
		}
	}
	path := lock.paths.record
	if absent(path) {
		if lock.queueScope != "" {
			scope, err := s.scope(ctx, lock.base)
			if err != nil || scope != lock.queueScope {
				return Recovery{Reason: "landing-scope-changed"}
			}
		}
		return Recovery{State: RecoveryNone}
	}
	rec, err := readRecord(path)
	if err != nil {
		res := Recovery{Reason: "landing-unreadable"}
		var unknown *MembersUnknownError
		if errors.As(err, &unknown) {
			res.Reason = "landing-members-unknown"
			res.Warnings = []Warning{{Reason: res.Reason, Issue: unknown.Lead}}
		}
		return res
	}
	first := *rec
	res := Recovery{Record: &first}
	other := target > 0 && !rec.Names(target)
	s.settle(ctx, lock, rec, other, &res)
	if res.State == RecoveryUnverified && other && unrelated(path, target) {
		res.State = RecoveryUnrelated
	}
	return res
}

// settle takes the issues' leases for the time of the recovery.
func (s *Service) settle(ctx context.Context, lock *BaseLock, rec *Record, other bool, res *Recovery) {
	// The child doing the writes owns the record: when its parent died, a
	// still-live child is not another run's leftover.
	if rec.PID != os.Getpid() && rec.PID != s.opt.RunPID && pidLive(strconv.Itoa(rec.PID)) {
		res.Reason = "landing-owned"
		return
	}
	leases := s.ledger(lock.paths)
	var fresh []int
	defer func() {
		// A canceled run still gives back what it took.
		for _, n := range fresh {
			if leases.releaseOwn(context.WithoutCancel(ctx), n) != nil {
				res.Warnings = append(res.Warnings, Warning{Reason: "lease-release-failed", Issue: n})
			}
		}
	}()
	for _, n := range rec.Issues {
		took, ok, err := leases.take(ctx, n)
		if took {
			fresh = append(fresh, n)
		}
		if err != nil {
			res.Reason = "lease-unavailable"
			res.Warnings = append(res.Warnings, Warning{Reason: res.Reason, Issue: n})
			return
		}
		if !ok {
			res.Reason = "lease-held"
			return
		}
	}
	s.resume(ctx, lock, rec, other, res)
}

// resume settles the record under the locks. With other, the run is not for
// these issues: it may retire a dead record, never do their bookkeeping.
func (s *Service) resume(ctx context.Context, lock *BaseLock, rec *Record, other bool, res *Recovery) {
	path := lock.paths.record
	if !recordUnchanged(path, rec) {
		res.Reason = "landing-changed"
		return
	}
	scope, err := s.scope(ctx, lock.base)
	if err != nil || scope != rec.Scope || lock.queueScope != "" && scope != lock.queueScope {
		res.Reason = "landing-scope-changed"
		return
	}
	state, _ := s.outcome(ctx, rec, lock.base)
	switch state {
	case landingDead:
		if logSettled(lock.paths, lock.lock, "retired", rec) != nil || removeRecord(path, lock.lock, rec) != nil {
			res.Reason = "landing-write-failed"
			return
		}
		res.State = RecoveryRetired
		return
	case landingLanded:
	default:
		res.Reason = "landing-unverified"
		res.Warnings = append(res.Warnings, Warning{Reason: res.Reason, PR: rec.PR})
		return
	}
	if other {
		res.Reason = "landing-unrelated"
		return
	}
	post, done := s.settleMerged(ctx, lock, rec, true)
	res.Post = &post
	if !done {
		res.Reason = "bookkeeping-incomplete"
		return
	}
	res.State = RecoveryDone
}

// ── git ─────────────────────────────────────────────────────────────────────

// GitCLI is a Git on the installed git program, with the arguments v0.29.0
// uses. Repository hooks are switched off for every call.
type GitCLI struct {
	// Dir is the checkout to run in.
	Dir string
	// Env is the checkout environment. Nil inherits the process environment.
	Env []string
	// Program is the git to run, "git" when empty.
	Program string
}

var _ Git = GitCLI{}

func (g GitCLI) run(ctx context.Context, args ...string) (string, int, error) {
	program := g.Program
	if program == "" {
		program = "git"
	}
	cmd := exec.CommandContext(ctx, program, append([]string{"-c", "core.hooksPath=" + os.DevNull}, args...)...)
	cmd.Dir = g.Dir
	env := g.Env
	if env == nil {
		env = os.Environ()
	}
	cmd.Env = append(env[:len(env):len(env)], "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	text := strings.TrimRight(string(out), "\n")
	if err == nil {
		return text, 0, nil
	}
	code := -1
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	}
	name := args[0]
	if strings.HasPrefix(name, "-") {
		name = args[1]
	}
	// git's own text can quote a remote URL with a credential in it.
	return text, code, fmt.Errorf("landing: git %s failed with status %d", name, code)
}

// CommonDir implements Git.
func (g GitCLI) CommonDir(ctx context.Context) (string, error) {
	out, _, err := g.run(ctx, "rev-parse", "--git-common-dir")
	if err != nil || out == "" {
		return "", errors.New("landing: not in a git repository")
	}
	if filepath.IsAbs(out) {
		return out, nil
	}
	dir, err := filepath.Abs(filepath.Join(g.Dir, filepath.Dir(out)))
	if err != nil {
		return "", err
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.Base(out)), nil
}

// OriginURL implements Git.
func (g GitCLI) OriginURL(ctx context.Context) (string, error) {
	out, _, err := g.run(ctx, "remote", "get-url", "origin")
	return out, err
}

// OriginHead implements Git.
func (g GitCLI) OriginHead(ctx context.Context) (string, error) {
	out, code, err := g.run(ctx, "symbolic-ref", "refs/remotes/origin/HEAD")
	if err != nil {
		if code > 0 {
			return "", nil
		}
		return "", err
	}
	return strings.TrimPrefix(out, "refs/remotes/origin/"), nil
}

// RemoteTip implements Git.
func (g GitCLI) RemoteTip(ctx context.Context, base string) (string, error) {
	out, _, err := g.run(ctx, "ls-remote", "origin", "refs/heads/"+base)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == "refs/heads/"+base && shaRE.MatchString(f[0]) {
			return f[0], nil
		}
	}
	return "", errors.New("landing: origin has no such base branch")
}

// FetchBase implements Git.
func (g GitCLI) FetchBase(ctx context.Context, base string) error {
	_, _, err := g.run(ctx, "fetch", "-q", "--no-tags", "origin", "+refs/heads/"+base+":refs/remotes/origin/"+base)
	return err
}

// OnBase implements Git.
func (g GitCLI) OnBase(ctx context.Context, commit, base string) (bool, error) {
	_, code, err := g.run(ctx, "--no-replace-objects", "merge-base", "--is-ancestor", commit, "refs/remotes/origin/"+base)
	if err != nil && code != 1 {
		return false, err
	}
	return err == nil, nil
}

// Tree implements Git.
func (g GitCLI) Tree(ctx context.Context, commit string) (string, error) {
	out, _, err := g.run(ctx, "--no-replace-objects", "rev-parse", "--verify", commit+"^{tree}")
	return out, err
}

// MergeTree implements Git.
func (g GitCLI) MergeTree(ctx context.Context, commit, head string) (string, error) {
	out, _, err := g.run(ctx, "--no-replace-objects", "merge-tree", "--write-tree", commit+"^1", head)
	if err == nil && !shaRE.MatchString(out) {
		err = errors.New("landing: git merge-tree printed no tree")
	}
	return out, err
}

// Package leases is the issue lease ledger and the operator claim of Talos
// v0.29.0, in Go.
//
// A lease says that one run on this clone works on an issue right now. It is a
// line in "<git common dir>/talos-lease.ledger":
//
//	issue=<N> held=<unix-ts> expires=<unix-ts> pid=<pid>
//
// Every linked worktree shares that file. A run that cannot acquire the lease
// waits and never takes over. A claim says which operator owns the issue across
// machines, and is the issue's assignee at the provider. Neither one implies the
// other: acquiring a lease writes nothing to the provider, and a claim writes
// nothing to the ledger.
//
// A lease ends in one of three ways: its holder releases it, it expires, or its
// holder's process is gone and the line is over the reclaim age. The effective
// lease of an issue is the latest-expiring line that is none of those, so the
// answer never depends on the order of the lines. An issue whose lines cannot be
// read is unavailable, never free.
package leases

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

// Client is the provider port. Its errors implement ExitCode() int.
type Client interface {
	Do(context.Context, string, []string, []byte) ([]byte, error)
}

// Lookup is the config port: the value of a key, and whether it is set.
type Lookup func(key string) (any, bool)

const (
	defaultReclaim  = 10
	defaultLockWait = 10
	minTTL          = 1800
	maxSeconds      = 10 * 366 * 24 * 3600
)

// Options configures a Store. A nil *int64 means the default.
type Options struct {
	// Path is the ledger, from LedgerPath. Required.
	Path string

	// Now is the clock that leases are written and judged by. Required, and
	// safe for concurrent use. Waits and the age of lock files use real time.
	Now func() time.Time

	// Config supplies verify.timeout_ms and verify.ci_wait_s for the TTL, and
	// execution.orchestrator for HolderUnset.
	Config Lookup

	// RunPID is the `run` driver's process (TALOS_RUN_PID); 0 means none. It
	// holds the leases it takes, and they are its own.
	RunPID int

	// LeasePID is a process that lives as long as an LLM session
	// (TALOS_LEASE_PID); 0 means none. It keeps a lease alive when RunPID is
	// unset, and never makes a lease the caller's own.
	LeasePID int

	// TTL overrides the seconds a lease lasts (TALOS_LEASE_TTL_S).
	TTL *int64

	// Reclaim is the age in seconds from which a dead holder's line is no lease
	// (TALOS_LEASE_RECLAIM_S, default 10).
	Reclaim *int64

	// LockWait is how many seconds to wait for the ledger lock
	// (TALOS_LEASE_LOCK_S, default 10).
	LockWait *int64

	// RenewEvery is the seconds between renewals (TALOS_LEASE_RENEW_S, default
	// half the TTL).
	RenewEvery *int64

	// OtherUsersLive counts a process of another user as live. v0.29.0 reads it
	// as dead, which is the default here.
	OtherUsersLive bool
}

// OptionsFromEnv fills the process ids and the overrides from the TALOS_*
// variables, read as v0.29.0 reads them. Path and Now stay the caller's to set.
func OptionsFromEnv(getenv func(string) string, config Lookup) (Options, error) {
	o := Options{Config: config}
	if text := getenv("TALOS_RUN_PID"); text != "" {
		pid := number(text)
		if pid < 1 || pid > math.MaxInt32 {
			return Options{}, usageError("options", "TALOS_RUN_PID is not a process id")
		}
		o.RunPID = int(pid)
	}
	if pid := number(getenv("TALOS_LEASE_PID")); pid > 0 && pid <= math.MaxInt32 {
		o.LeasePID = int(pid)
	}
	o.TTL = seconds(getenv("TALOS_LEASE_TTL_S"))
	o.Reclaim = seconds(getenv("TALOS_LEASE_RECLAIM_S"))
	o.RenewEvery = seconds(getenv("TALOS_LEASE_RENEW_S"))
	if text := getenv("TALOS_LEASE_LOCK_S"); text != "" {
		if o.LockWait = seconds(text); o.LockWait == nil {
			wait := int64(5) // what pipeline-lock.sh makes of a value that is no number
			o.LockWait = &wait
		}
	}
	return o, nil
}

func seconds(text string) *int64 {
	n := number(text)
	if n < 0 || n > maxSeconds {
		return nil
	}
	return &n
}

// Reason says why an operation did not go through.
type Reason string

const (
	// ReasonHeld means that a live lease stands in the way.
	ReasonHeld Reason = "held"
	// ReasonNotHeld means that there is no live lease of the caller's to renew.
	ReasonNotHeld Reason = "not-held"
	// ReasonUnavailable means that the ledger cannot be read or written.
	ReasonUnavailable Reason = "ledger-unavailable"
	// ReasonLockTimeout means that the ledger lock was not free in time.
	ReasonLockTimeout Reason = "lock-timeout"
	// ReasonCanceled means that the context ended first. Nothing was written.
	ReasonCanceled Reason = "canceled"
	// ReasonUsage means an argument that cannot be right.
	ReasonUsage Reason = "usage"
)

// Error is every error of a Store.
type Error struct {
	Op     string
	Issue  int64
	Reason Reason

	// Code is the exit status _talos_lease gives: 1 held or not held, 2 the
	// ledger is unavailable (and any refusal of a release), 3 a lock timeout.
	// A canceled context, which has no status there, is 130.
	Code int

	// Holder is the effective lease that stood in the way, if one did, and Own
	// says that it is this run's.
	Holder *Lease
	Own    bool

	// RetryAfter is the seconds after which to try again.
	RetryAfter int64

	Err error
}

func (e *Error) Error() string {
	text := "leases: " + e.Op
	if e.Issue > 0 {
		text += " #" + strconv.FormatInt(e.Issue, 10)
	}
	text += ": " + string(e.Reason)
	if e.Holder != nil {
		text += fmt.Sprintf(" by pid %d until %d", e.Holder.PID, e.Holder.Expires)
	}
	if e.Err != nil {
		text += ": " + e.Err.Error()
	}
	return text
}

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.Err }

// ExitCode returns Code.
func (e *Error) ExitCode() int { return e.Code }

func usageError(op, text string) *Error {
	return &Error{Op: op, Reason: ReasonUsage, Code: 2, Err: errors.New(text)}
}

// ReasonOf returns the Reason of err, or "" when err is not from a Store.
func ReasonOf(err error) Reason {
	var e *Error
	if errors.As(err, &e) {
		return e.Reason
	}
	return ""
}

// WaitLine is the router's answer to an acquire that failed: the wait that `next`
// prints, and that `run` prints after "stop ". It is "" for an error that is no
// wait, which includes a canceled context.
func WaitLine(err error) string {
	var e *Error
	if !errors.As(err, &e) {
		return ""
	}
	switch e.Reason {
	case ReasonHeld, ReasonUnavailable, ReasonLockTimeout:
		return "action=wait reason=lease retry_after_s=" + strconv.FormatInt(e.RetryAfter, 10)
	}
	return ""
}

// Lease is one ledger line. Held and PID are -1 when the line does not say.
type Lease struct {
	Issue   int64
	Held    int64
	Expires int64
	PID     int64
	Line    string
}

func (e entry) lease() Lease {
	return Lease{Issue: number(e.issue), Held: e.held, Expires: e.expires, PID: e.pid, Line: e.raw}
}

// Grant is a lease the caller now has.
type Grant struct {
	Lease Lease

	// Acquired is false when the caller already had it.
	Acquired bool

	// Reclaimed says that a dead holder's line made way.
	Reclaimed bool
}

// State is the answer of Check.
type State string

const (
	// StateFree means that nobody holds the issue.
	StateFree State = "free"
	// StateOwn means that this run holds it.
	StateOwn State = "own"
	// StateHeld means that another run holds it.
	StateHeld State = "held"
)

// Status is what Check found. Lease is nil when the issue is free.
type Status struct {
	State      State
	Lease      *Lease
	RetryAfter int64
}

// LineState says how one ledger line counts.
type LineState string

const (
	// LineEffective is the issue's lease.
	LineEffective LineState = "effective"
	// LineShadowed is live, but a later-expiring line is the lease.
	LineShadowed LineState = "shadowed"
	// LineExpired is past its expiry.
	LineExpired LineState = "expired"
	// LineDead has a holder that is gone, and is over the reclaim age.
	LineDead LineState = "dead-holder"
	// LineMalformed has no usable expiry, which makes its issue unavailable.
	LineMalformed LineState = "malformed"
	// LineForeign is not a lease line at all. It is always kept.
	LineForeign LineState = "foreign"
)

// Inspection is one ledger line and how it counts.
type Inspection struct {
	Lease      Lease
	State      LineState
	HolderLive bool
	Own        bool
}

// Store works on one ledger. It is safe for concurrent use.
type Store struct {
	path       string
	now        func() time.Time
	config     Lookup
	self       int64
	runPID     int64
	leasePID   int64
	ttlSet     *int64
	reclaim    int64
	lockWait   int64
	renewEvery *int64
	probe      prober
}

// Open checks the options. It reads and writes nothing.
func Open(o Options) (*Store, error) {
	switch {
	case o.Path == "":
		return nil, usageError("options", "Path is required")
	case o.Now == nil:
		return nil, usageError("options", "Now is required")
	case o.RunPID < 0 || o.LeasePID < 0:
		return nil, usageError("options", "a process id is negative")
	}
	for _, v := range []*int64{o.TTL, o.Reclaim, o.LockWait, o.RenewEvery} {
		if v != nil && (*v < 0 || *v > maxSeconds) {
			return nil, usageError("options", "a number of seconds is out of range")
		}
	}
	s := &Store{
		path:       o.Path,
		now:        o.Now,
		config:     o.Config,
		self:       int64(os.Getpid()),
		runPID:     int64(o.RunPID),
		leasePID:   int64(o.LeasePID),
		ttlSet:     o.TTL,
		reclaim:    defaultReclaim,
		lockWait:   defaultLockWait,
		renewEvery: o.RenewEvery,
		probe:      prober{othersLive: o.OtherUsersLive},
	}
	if o.Reclaim != nil {
		s.reclaim = *o.Reclaim
	}
	if o.LockWait != nil {
		s.lockWait = *o.LockWait
	}
	return s, nil
}

// Path is the ledger's path.
func (s *Store) Path() string { return s.path }

// HolderPID is the process that a new lease is tied to: RunPID, else LeasePID,
// else this process.
func (s *Store) HolderPID() int { return int(s.holder()) }

func (s *Store) holder() int64 {
	switch {
	case s.runPID != 0:
		return s.runPID
	case s.leasePID != 0:
		return s.leasePID
	}
	return s.self
}

func (s *Store) own(pid int64) bool {
	return pid == s.self || (s.runPID != 0 && pid == s.runPID)
}

// HolderUnset reports the case of `warn reason=lease-holder-unset`: under
// execution.orchestrator llm and outside `run`, no live LeasePID keeps the lease
// that was just taken.
func (s *Store) HolderUnset() bool {
	return s.runPID == 0 &&
		(s.leasePID == 0 || !s.probe.live(s.leasePID)) &&
		strings.ToLower(configText(s.config, "execution.orchestrator", "code")) == "llm"
}

// TTL is the seconds a new lease lasts: the override, else verify.timeout_ms in
// seconds plus verify.ci_wait_s, and at least 30 minutes.
func (s *Store) TTL() (int64, error) {
	ttl, err := s.ttl(nil)
	if err != nil {
		return 0, s.fail("ttl", 0, ReasonUnavailable, err)
	}
	return ttl, nil
}

func (s *Store) ttl(override *int64) (int64, error) {
	if override == nil {
		override = s.ttlSet
	}
	if override != nil {
		if *override < 0 || *override > maxSeconds {
			return 0, errors.New("the TTL is out of range")
		}
		return *override, nil
	}
	timeout := number(configText(s.config, "verify.timeout_ms", "600000"))
	wait := number(configText(s.config, "verify.ci_wait_s", "900"))
	if timeout < 0 || wait < 0 || timeout/1000 > maxSeconds || wait > maxSeconds {
		return 0, errors.New("verify.timeout_ms or verify.ci_wait_s is not a usable number")
	}
	return max(timeout/1000+wait, minTTL), nil
}

// configText is a config value as text. A key that is not set gives fallback.
func configText(config Lookup, key, fallback string) string {
	if config == nil {
		return fallback
	}
	value, ok := config(key)
	if !ok || value == nil {
		return fallback
	}
	if f, isFloat := value.(float64); isFloat {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return fmt.Sprint(value)
}

func (s *Store) unix() int64 { return s.now().Unix() }

func (s *Store) fail(op string, issue int64, reason Reason, err error) *Error {
	e := &Error{Op: op, Issue: issue, Reason: reason, RetryAfter: s.lockWait, Err: err}
	switch reason {
	case ReasonNotHeld:
		e.Code, e.RetryAfter = 1, 0
	case ReasonLockTimeout:
		e.Code = 3
	case ReasonCanceled:
		e.Code, e.RetryAfter = 130, 0
	default:
		e.Code = 2
	}
	return e
}

// failFor picks the reason from the cause.
func (s *Store) failFor(op string, issue int64, err error) error {
	var known *Error
	switch {
	case errors.As(err, &known):
		return err
	case errors.Is(err, errLockTimeout):
		return s.fail(op, issue, ReasonLockTimeout, err)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return s.fail(op, issue, ReasonCanceled, err)
	}
	return s.fail(op, issue, ReasonUnavailable, err)
}

func (s *Store) heldBy(op string, issue int64, e entry, now int64, code int) *Error {
	lease := e.lease()
	return &Error{
		Op:         op,
		Issue:      issue,
		Reason:     ReasonHeld,
		Code:       code,
		Holder:     &lease,
		Own:        s.own(e.pid),
		RetryAfter: s.retryAfter(e, now),
	}
}

// reclaimable is the one place that decides that a line is no lease because its
// holder is gone. The holder must be dead and the line must be of the reclaim
// age, so age alone never frees a live holder's line. A field that cannot be
// read never frees one either.
func (s *Store) reclaimable(e entry, now int64) bool {
	return e.pid >= 0 && e.held >= 0 && now >= e.held && now-e.held >= s.reclaim &&
		!s.probe.live(e.pid)
}

// retryAfter is the wait for a line that is still a lease: until it expires, or,
// when only the reclaim age still protects it, until that age. At least 1.
func (s *Store) retryAfter(e entry, now int64) int64 {
	if e.expires < 0 {
		return 1
	}
	if e.pid < 0 || e.held < 0 || now < e.held || s.probe.live(e.pid) {
		return max(e.expires-now, 1)
	}
	return max(e.held+s.reclaim-now, 1)
}

// classify judges one line alone; LineShadowed needs the other lines.
func (s *Store) classify(e entry, now int64) LineState {
	switch {
	case e.issue == "":
		return LineForeign
	case e.expires < 0:
		return LineMalformed
	case e.expires <= now:
		return LineExpired
	case s.reclaimable(e, now):
		return LineDead
	}
	return LineEffective
}

// scan finds the effective line of issue, nil when it is free. reclaimed says
// that a dead holder's line was passed over.
func (s *Store) scan(entries []entry, issue string, now int64) (best *entry, reclaimed bool, err error) {
	for i := range entries {
		e := &entries[i]
		if e.issue != issue {
			continue
		}
		switch s.classify(*e, now) {
		case LineMalformed:
			return nil, false, fmt.Errorf("issue %s has a ledger line without a usable expires", issue)
		case LineDead:
			reclaimed = true
		case LineEffective:
			if best == nil || e.expires > best.expires {
				best = e
			}
		}
	}
	return best, reclaimed, nil
}

// txn is one read and at most one write under the ledger lock.
type txn struct {
	ctx     context.Context
	path    string
	lock    *fileLock
	entries []entry
	mode    os.FileMode
}

// commit replaces the ledger. Up to the rename, an ended context or a lost lock
// leaves the ledger as it was.
func (t *txn) commit(lines []string) error {
	return writeLedger(t.path, lines, t.mode, func() error {
		if err := t.ctx.Err(); err != nil {
			return err
		}
		if !t.lock.held() {
			return errLockLost
		}
		return nil
	})
}

// drop returns the lines without those that gone picks, and how many it left out.
func (t *txn) drop(gone func(entry) bool) (kept []string, dropped int) {
	kept = make([]string, 0, len(t.entries)+1)
	for _, e := range t.entries {
		if gone(e) {
			dropped++
			continue
		}
		kept = append(kept, e.raw)
	}
	return kept, dropped
}

func (s *Store) locked(ctx context.Context, op string, issue int64, fn func(*txn) error) error {
	if err := checkLedger(s.path); err != nil {
		return s.failFor(op, issue, err)
	}
	lock, err := acquireLock(ctx, s.path, s.lockWait, s.probe)
	if err != nil {
		return s.failFor(op, issue, err)
	}
	defer lock.release()
	entries, mode, err := readLedger(s.path)
	if err != nil {
		return s.failFor(op, issue, err)
	}
	if err := fn(&txn{ctx: ctx, path: s.path, lock: lock, entries: entries, mode: mode}); err != nil {
		return s.failFor(op, issue, err)
	}
	return nil
}

func issueText(op string, issue int64) (string, error) {
	if issue < 0 {
		return "", usageError(op, "the issue number is negative")
	}
	return strconv.FormatInt(issue, 10), nil
}

// Acquire takes the lease of issue. ttl overrides the TTL in seconds; nil means
// the default. Any live lease refuses it with ReasonHeld, this run's own too, as
// in v0.29.0: Error.Own tells them apart, and Ensure accepts an own one. The
// lines of the issue that are no leases any more make way for the new one.
func (s *Store) Acquire(ctx context.Context, issue int64, ttl *int64) (Grant, error) {
	return s.acquire(ctx, "acquire", issue, ttl, false)
}

// Ensure is Acquire, except that a lease this run already has is good. Release
// afterwards only what Grant.Acquired says was taken here.
func (s *Store) Ensure(ctx context.Context, issue int64, ttl *int64) (Grant, error) {
	return s.acquire(ctx, "ensure", issue, ttl, true)
}

func (s *Store) acquire(ctx context.Context, op string, issue int64, override *int64, ownIsGood bool) (Grant, error) {
	n, err := issueText(op, issue)
	if err != nil {
		return Grant{}, err
	}
	ttl, err := s.ttl(override)
	if err != nil {
		return Grant{}, s.failFor(op, issue, err)
	}
	var grant Grant
	err = s.locked(ctx, op, issue, func(t *txn) error {
		now := s.unix()
		best, reclaimed, err := s.scan(t.entries, n, now)
		if err != nil {
			return err
		}
		if best != nil {
			if ownIsGood && s.own(best.pid) {
				grant = Grant{Lease: best.lease()}
				return nil
			}
			return s.heldBy(op, issue, *best, now, 1)
		}
		line := formatLine(n, now, now+ttl, s.holder())
		lines, _ := t.drop(func(e entry) bool { return e.issue == n })
		if err := t.commit(append(lines, line)); err != nil {
			return err
		}
		grant = Grant{Lease: parseEntry(line).lease(), Acquired: true, Reclaimed: reclaimed}
		return nil
	})
	return grant, err
}

// Renew extends the lease that HolderPID holds on issue to now plus the TTL. It
// never shortens a lease and never creates one: a lease that expired, was taken
// by another run or whose holder is gone is ReasonNotHeld, and nothing is
// written. bound, when not nil, is the stage timeout in seconds: the lease then
// never outlasts held + bound + TTL. Pass nil for a stage without a timeout.
func (s *Store) Renew(ctx context.Context, issue int64, ttl, bound *int64) (Lease, error) {
	const op = "renew"
	n, err := issueText(op, issue)
	if err != nil {
		return Lease{}, err
	}
	if bound != nil && (*bound < 0 || *bound > maxSeconds) {
		return Lease{}, usageError(op, "the bound is out of range")
	}
	length, err := s.ttl(ttl)
	if err != nil {
		return Lease{}, s.failFor(op, issue, err)
	}
	var renewed Lease
	err = s.locked(ctx, op, issue, func(t *txn) error {
		now := s.unix()
		best, _, err := s.scan(t.entries, n, now)
		if err != nil {
			return err
		}
		if best == nil {
			return s.fail(op, issue, ReasonNotHeld, nil)
		}
		if best.pid != s.holder() || !s.probe.live(best.pid) {
			refused := s.fail(op, issue, ReasonNotHeld, nil)
			holder := best.lease()
			refused.Holder, refused.Own = &holder, s.own(best.pid)
			return refused
		}
		if best.held < 0 {
			return errors.New("the lease line has no usable held time")
		}
		expires := now + length
		if bound != nil {
			expires = min(expires, best.held+*bound+length)
		}
		if expires <= best.expires {
			renewed = best.lease()
			return nil
		}
		line := formatLine(n, best.held, expires, best.pid)
		lines, _ := t.drop(func(e entry) bool { return e.issue == n })
		if err := t.commit(append(lines, line)); err != nil {
			return err
		}
		renewed = parseEntry(line).lease()
		return nil
	})
	return renewed, err
}

// Keep renews the lease of issue, or takes it again when it lapsed and nobody
// else took it. Another run's lease is left alone and answers ReasonHeld.
func (s *Store) Keep(ctx context.Context, issue int64) (Grant, error) {
	lease, err := s.Renew(ctx, issue, nil, nil)
	if err == nil {
		return Grant{Lease: lease}, nil
	}
	if ReasonOf(err) != ReasonNotHeld {
		return Grant{}, err
	}
	return s.acquire(ctx, "keep", issue, nil, false)
}

// The releases take no context. They run while a stage or a run ends, often
// because its context ended, and LockWait already bounds them.

// Release removes every line of issue, whoever holds it, as `done` and
// `post-merge` do: under an LLM loop the process that finishes a stage is not
// the one that took the lease. It reports whether there was a line. Where the
// caller still has the Lease it took, ReleaseLease is the narrower call.
func (s *Store) Release(issue int64) (bool, error) {
	return s.release("release", issue, func(t *txn, n string) (func(entry) bool, error) {
		return func(e entry) bool { return e.issue == n }, nil
	})
}

// ReleaseOwn is Release, but refuses while another run's lease is live. The
// refusal is ReasonHeld with Code 2, the status v0.29.0 gives it. A lease that is
// tied to LeasePID is not the caller's own here.
func (s *Store) ReleaseOwn(issue int64) (bool, error) {
	const op = "release-own"
	return s.release(op, issue, func(t *txn, n string) (func(entry) bool, error) {
		now := s.unix()
		best, _, err := s.scan(t.entries, n, now)
		if err != nil {
			return nil, err
		}
		if best != nil && !s.own(best.pid) {
			return nil, s.heldBy(op, issue, *best, now, 2)
		}
		return func(e entry) bool { return e.issue == n }, nil
	})
}

// ReleaseLease removes exactly the lease a Grant gave, also after renewals moved
// its expiry. It reports false when that lease is gone, for example because it
// expired and another run took the issue, whose lease then stays.
func (s *Store) ReleaseLease(lease Lease) (bool, error) {
	return s.release("release-lease", lease.Issue, func(t *txn, n string) (func(entry) bool, error) {
		return func(e entry) bool {
			return e.issue == n && e.pid == lease.PID && e.held == lease.Held
		}, nil
	})
}

func (s *Store) release(op string, issue int64, choose func(*txn, string) (func(entry) bool, error)) (bool, error) {
	n, err := issueText(op, issue)
	if err != nil {
		return false, err
	}
	released := false
	err = s.locked(context.Background(), op, issue, func(t *txn) error {
		gone, err := choose(t, n)
		if err != nil {
			return err
		}
		lines, dropped := t.drop(gone)
		if dropped == 0 {
			return nil
		}
		if err := t.commit(lines); err != nil {
			return err
		}
		released = true
		return nil
	})
	return released, err
}

// ReleaseRun removes every line that the run pid holds, in one write, and
// returns the issues. It is for the end of a run (pid is its own RunPID) and for
// cleaning up after a run that was killed. It does not check that pid is gone.
// A pid of 0 releases nothing.
func (s *Store) ReleaseRun(pid int) ([]int64, error) {
	const op = "release-run"
	if pid < 0 {
		return nil, usageError(op, "the process id is negative")
	}
	if pid == 0 {
		return nil, nil
	}
	if entries, _, err := readLedger(s.path); err == nil && !holdsAny(entries, int64(pid)) {
		return nil, nil
	}
	var issues []int64
	err := s.locked(context.Background(), op, 0, func(t *txn) error {
		var found []int64
		lines, dropped := t.drop(func(e entry) bool {
			if e.issue == "" || e.pid != int64(pid) {
				return false
			}
			found = append(found, number(e.issue))
			return true
		})
		if dropped == 0 {
			return nil
		}
		if err := t.commit(lines); err != nil {
			return err
		}
		issues = found
		return nil
	})
	return issues, err
}

func holdsAny(entries []entry, pid int64) bool {
	for _, e := range entries {
		if e.issue != "" && e.pid == pid {
			return true
		}
	}
	return false
}

// WithUnleased runs remove only while issue has no live lease, including
// this run's own. The ledger stays locked through the local removal, so a
// concurrent acquire cannot slip between the check and deletion. The callback
// must not call the store or contact the provider. False means it did not run.
func (s *Store) WithUnleased(ctx context.Context, issue int64, remove func() error) (bool, error) {
	const op = "cleanup"
	n, err := issueText(op, issue)
	if err != nil {
		return false, err
	}
	var ran bool
	var removeErr error
	err = s.locked(ctx, op, issue, func(t *txn) error {
		best, _, err := s.scan(t.entries, n, s.unix())
		if err != nil || best != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !t.lock.held() {
			return errLockLost
		}
		ran = true
		removeErr = remove()
		return nil
	})
	if err != nil {
		return false, err
	}
	return ran, removeErr
}

// Check answers who holds issue. It takes no lock and writes nothing.
func (s *Store) Check(issue int64) (Status, error) {
	const op = "check"
	n, err := issueText(op, issue)
	if err != nil {
		return Status{}, err
	}
	entries, _, err := readLedger(s.path)
	if err != nil {
		return Status{}, s.failFor(op, issue, err)
	}
	now := s.unix()
	best, _, err := s.scan(entries, n, now)
	if err != nil {
		return Status{}, s.failFor(op, issue, err)
	}
	if best == nil {
		return Status{State: StateFree}, nil
	}
	lease := best.lease()
	status := Status{State: StateHeld, Lease: &lease, RetryAfter: s.retryAfter(*best, now)}
	if s.own(best.pid) {
		status.State = StateOwn
	}
	return status, nil
}

// LiveIssues lists the issues that count against issues.max_parallel: those with
// a live lease that RunPID does not hold, each once, in ledger order. v0.29.0
// counts an unreadable ledger as an empty list, because the cap is only a
// scheduling hint; here the caller gets the error and decides.
func (s *Store) LiveIssues() ([]int64, error) {
	entries, _, err := readLedger(s.path)
	if err != nil {
		return nil, s.failFor("live-issues", 0, err)
	}
	now := s.unix()
	var issues []int64
	seen := map[int64]bool{}
	for _, e := range entries {
		if s.classify(e, now) != LineEffective || (s.runPID != 0 && e.pid == s.runPID) {
			continue
		}
		if n := number(e.issue); n >= 0 && !seen[n] {
			seen[n] = true
			issues = append(issues, n)
		}
	}
	return issues, nil
}

// Inspect lists every ledger line and how it counts. It takes no lock.
func (s *Store) Inspect() ([]Inspection, error) {
	entries, _, err := readLedger(s.path)
	if err != nil {
		return nil, s.failFor("inspect", 0, err)
	}
	now := s.unix()
	lines := make([]Inspection, 0, len(entries))
	best := map[string]int{}
	for i, e := range entries {
		state := s.classify(e, now)
		if state == LineEffective {
			if at, ok := best[e.issue]; !ok {
				best[e.issue] = i
			} else if e.expires > entries[at].expires {
				lines[at].State = LineShadowed
				best[e.issue] = i
			} else {
				state = LineShadowed
			}
		}
		lines = append(lines, Inspection{
			Lease:      e.lease(),
			State:      state,
			HolderLive: e.pid >= 0 && s.probe.live(e.pid),
			Own:        s.own(e.pid),
		})
	}
	return lines, nil
}

// Prune removes every line that no reader counts as a lease and returns the
// issue of each, one per line removed. Lines that are no lease lines stay. With
// nothing to remove the file is not touched. One malformed lease line fails the
// whole prune and leaves the ledger as it was.
func (s *Store) Prune(ctx context.Context) ([]int64, error) {
	var pruned []int64
	err := s.locked(ctx, "prune", 0, func(t *txn) error {
		now := s.unix()
		best := map[string]string{}
		for _, e := range t.entries {
			if e.issue == "" {
				continue
			}
			if _, done := best[e.issue]; done {
				continue
			}
			line, _, err := s.scan(t.entries, e.issue, now)
			if err != nil {
				return err
			}
			best[e.issue] = ""
			if line != nil {
				best[e.issue] = line.raw
			}
		}
		var removed []int64
		lines, dropped := t.drop(func(e entry) bool {
			if e.issue == "" || e.raw == best[e.issue] {
				return false
			}
			removed = append(removed, number(e.issue))
			return true
		})
		if dropped == 0 {
			return nil
		}
		if err := t.commit(lines); err != nil {
			return err
		}
		pruned = removed
		return nil
	})
	return pruned, err
}

// Verb is `talos.sh lease <args>`: its stdout and its exit status. The only
// sub-verb is prune.
func (s *Store) Verb(ctx context.Context, args []string) ([]byte, int) {
	if len(args) != 1 || args[0] != "prune" {
		return []byte("stop reason=usage\n"), 2
	}
	pruned, err := s.Prune(ctx)
	switch ReasonOf(err) {
	case "":
	case ReasonCanceled:
		return nil, 130
	case ReasonLockTimeout:
		return []byte("stop reason=lock-timeout\n"), 1
	default:
		return []byte("stop reason=ledger-unavailable\n"), 1
	}
	var out strings.Builder
	for _, issue := range pruned {
		out.WriteString("pruned issue=" + strconv.FormatInt(issue, 10) + "\n")
	}
	return []byte(out.String()), 0
}

// RenewOptions configures StartRenewing.
type RenewOptions struct {
	// TTL overrides the TTL in seconds.
	TTL *int64

	// Bound is the stage timeout in seconds, as in Renew.
	Bound *int64

	// Waited, when set, is the seconds the stage has queued for a verify slot
	// so far. They extend Bound, because a wait is no part of the work.
	Waited func() int64

	// Reacquire uses Keep, as a run that only waits does, instead of Renew,
	// which a run that waits on a stage uses. TTL and Bound do not apply then.
	Reacquire bool

	// OnResult gets the outcome of every renewal, nil or an error. It is
	// called from the renewing goroutine and must not call Stop.
	OnResult func(error)
}

// Renewer renews one lease until it is stopped.
type Renewer struct {
	cancel context.CancelFunc
	done   chan struct{}
	last   error
}

// StartRenewing renews the lease of issue now and then every RenewEvery seconds
// (default half the TTL, at least 1), until Stop is called or ctx ends. A failed
// renewal does not end it: v0.29.0 lets the stage go on, and what to do about a
// lost lease is the caller's decision, through OnResult or Stop.
func (s *Store) StartRenewing(ctx context.Context, issue int64, o RenewOptions) *Renewer {
	ctx, cancel := context.WithCancel(ctx)
	r := &Renewer{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(r.done)
		every := s.interval(o.TTL)
		for {
			err := s.renewOnce(ctx, issue, o)
			if ReasonOf(err) != ReasonCanceled {
				r.last = err
				if o.OnResult != nil {
					o.OnResult(err)
				}
			}
			if !s.waitInterval(ctx, every) {
				return
			}
		}
	}()
	return r
}

// Stop ends the renewing, waits until no renewal is under way, and returns the
// outcome of the last one. Call it before a release, which a late renewal with
// Reacquire could otherwise undo. It may be called more than once.
func (r *Renewer) Stop() error {
	r.cancel()
	<-r.done
	return r.last
}

func (s *Store) interval(ttl *int64) int64 {
	if s.renewEvery != nil {
		return max(*s.renewEvery, 1)
	}
	length, err := s.ttl(ttl)
	if err != nil {
		length = minTTL
	}
	return max(length/2, 1)
}

func (s *Store) renewOnce(ctx context.Context, issue int64, o RenewOptions) error {
	if o.Reacquire {
		_, err := s.Keep(ctx, issue)
		return err
	}
	bound := o.Bound
	if bound != nil && o.Waited != nil {
		extended := min(*bound+max(o.Waited(), 0), maxSeconds)
		bound = &extended
	}
	_, err := s.Renew(ctx, issue, o.TTL, bound)
	return err
}

// waitInterval waits until every seconds have passed on the caller's clock or on
// the monotonic one, whichever comes first. A machine that was suspended renews
// at once, and a clock that stepped back does not hold the renewal up.
func (s *Store) waitInterval(ctx context.Context, every int64) bool {
	wall, start := s.unix(), time.Now()
	for {
		if sleep(ctx, time.Second) != nil {
			return false
		}
		if s.unix()-wall >= every || time.Since(start) >= time.Duration(every)*time.Second {
			return true
		}
	}
}

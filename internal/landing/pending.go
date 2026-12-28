package landing

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// This file keeps what a landing leaves behind beside its own record: the
// receipt of another pull request, a pull request that GitHub merges later, and
// a head that a person has to merge. Nothing here is deleted before its end is
// stored in <common>/talos/settled-<base>.log.

// Refusal is what a provider said when it refused a merge: a bounded word and
// its own cleaned text.
type Refusal struct {
	Reason string
	Said   string
}

var refusalRE = regexp.MustCompile(`(?m)merge-pr: refused reason=([a-z0-9-]{1,40}) http=[0-9]{3}(?: said=(.*))?$`)

func refusalOf(text string) Refusal {
	m := refusalRE.FindStringSubmatch(text)
	if m == nil {
		return Refusal{}
	}
	return Refusal{Reason: m[1], Said: m[2]}
}

// ── paths ───────────────────────────────────────────────────────────────────

func besideRecord(p statePaths, kind string) string {
	dir, name := filepath.Split(p.record)
	return filepath.Join(dir, kind+"-"+strings.TrimPrefix(name, "landing-"))
}

func (p statePaths) settled() string { return besideRecord(p, "settled") + ".log" }

func (p statePaths) armed(pr int) string {
	return besideRecord(p, "armed") + "-" + strconv.Itoa(pr)
}

func (p statePaths) human(pr int) string {
	return besideRecord(p, "human-merge") + "-" + strconv.Itoa(pr)
}

// logSettled appends the end of a record, synced, before the record may go. A
// line that is already there means an earlier run died right after it.
func logSettled(p statePaths, lock *fileLock, end string, rec *Record) error {
	if !lock.held() {
		return errRecordMoved
	}
	path, line := p.settled(), end+" "+rec.key()
	old, err := os.ReadFile(path)
	created := errors.Is(err, os.ErrNotExist)
	if err != nil && !created {
		return err
	}
	if slices.Contains(strings.Split(string(old), "\n"), line) {
		return nil
	}
	if len(old) > 0 && old[len(old)-1] != '\n' {
		line = "\n" + line // a line cut off by a crash stays a line of its own
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(line + "\n")
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && created {
		err = syncDir(filepath.Dir(path))
	}
	return err
}

func isSettled(p statePaths, end string, rec *Record) bool {
	old, err := os.ReadFile(p.settled())
	return err == nil && slices.Contains(strings.Split(string(old), "\n"), end+" "+rec.key())
}

// ── the receipt of another pull request ─────────────────────────────────────

type sighting struct{ state, head string }

// sight reads a pull request's base, head and state once.
func (s *Service) sight(ctx context.Context, pr int, base string) (seen sighting, why string, wait time.Duration) {
	id := strconv.Itoa(pr)
	read := func(verb string) (string, bool) {
		r := s.do(ctx, nil, verb, id)
		if r.code == ExitRateLimited {
			wait = retryAfter(r.text())
		}
		return r.out, r.code == 0
	}
	out, ok := read("view-pr")
	view, isObject := jsonObject([]byte(out))
	if !ok || !isObject {
		return seen, "pr-unread", wait
	}
	if n, given := view["number"]; given && string(n) != id {
		return seen, "another-pr-answered", 0
	}
	if prBase(view) != base {
		return seen, "base-differs", 0
	}
	if seen.head, ok = read("pr-head"); !ok || !shaRE.MatchString(seen.head) {
		return seen, "head-unread", wait
	}
	if head, given := jsonString(view["headRefOid"]); given && head != "" && head != seen.head {
		return seen, "head-changed", 0
	}
	if seen.state, ok = read("pr-state"); !ok {
		return seen, "state-unread", wait
	}
	return seen, "", 0
}

// proven settles what became of a receipt that this run did not write. Every
// answer has to agree with the receipt and with a second reading: the pull
// request, its base, its head, its state and the merge commit on the base.
func (s *Service) proven(ctx context.Context, rec *Record, base string) (state landingState, why string, wait time.Duration) {
	first, why, wait := s.sight(ctx, rec.PR, base)
	if why != "" {
		return landingUnknown, why, wait
	}
	end := landingUnknown
	switch {
	case first.state == "merged" && first.head != rec.Head:
		return landingUnknown, "head-differs", 0
	case first.state == "merged":
		if _, err := s.verifiedCommit(ctx, rec.PR, rec.Tree, base, ""); err != nil {
			return landingUnknown, "merge-commit-unproven", 0
		}
		end = landingLanded
	case rec.Steps != noValue:
		return landingUnknown, "not-merged-but-booked", 0
	case first.state == "closed", first.state == "open" && first.head != rec.Head:
		end = landingDead
	case first.state == "open":
		return landingUnknown, "still-open", 0
	default:
		return landingUnknown, "state-unread", 0
	}
	second, why, wait := s.sight(ctx, rec.PR, base)
	if why != "" {
		return landingUnknown, why, wait
	}
	if second != first {
		return landingUnknown, "changed-while-reading", 0
	}
	return end, "", 0
}

// settleHolder is called right before a merge that another pull request's
// receipt is in the way of. With proof that the other landing happened, its
// bookkeeping is finished; with proof that it can no longer happen, the receipt
// is retired. Either way the caller has to gate its own pull request again.
// Without proof the receipt stays as it is and nothing is merged.
func (s *Service) settleHolder(ctx context.Context, lock *BaseLock, g Grant) Result {
	path := lock.paths.record
	res := Result{Outcome: OutcomeBusy, Reason: "landing-pending"}
	rec, err := readRecord(path)
	if err != nil {
		res.Pending, res.Detail = true, "receipt-unreadable"
		return res
	}
	first := *rec
	res.Holder = &first
	if rec.PR == g.PR || rec.Names(g.Issue) {
		res.Pending, res.Detail = true, "own-receipt"
		return res
	}
	scope, err := s.scope(ctx, lock.base)
	if err != nil || scope != rec.Scope {
		res.Detail = "scope-differs"
		return res
	}
	state, why, wait := s.proven(ctx, rec, lock.base)
	if state == landingUnknown {
		res.Detail = why
		if wait > 0 {
			res.Outcome, res.Reason, res.RetryAfter = OutcomeRateLimited, "rate-limited", wait
		}
		return res
	}
	var done Recovery
	s.settle(ctx, lock, rec, false, &done)
	res.Post, res.Warnings = done.Post, done.Warnings
	switch done.State {
	case RecoveryDone, RecoveryRetired:
		res.Outcome, res.Reason, res.Settled = OutcomeRegate, "landing-settled", done.State
	default:
		res.Detail = done.Reason
	}
	return res
}

// ClearHolder settles another landing's receipt for a caller that is about to
// hand its own pull request to a person. Without a receipt it does nothing.
func (s *Service) ClearHolder(ctx context.Context, pr, issue int, base string) (Result, error) {
	current, err := s.base(ctx)
	if err != nil {
		return Result{}, err
	}
	p, err := s.paths(ctx, current)
	if err != nil || current != base {
		return Result{}, errors.Join(err, ctx.Err())
	}
	if absent(p.record) {
		return Result{}, nil
	}
	got, err := s.AcquireBase(ctx, LockRequest{Target: issue, PR: pr, Issue: issue})
	if err != nil || got.State != LockHeld {
		return Result{}, err // the caller finds the lock taken
	}
	defer got.Lock.Release()
	if absent(p.record) {
		return Result{}, nil
	}
	return s.settleHolder(ctx, got.Lock, Grant{PR: pr, Issue: issue}), ctx.Err()
}

// ── a pull request that GitHub merges later ─────────────────────────────────

// keepArmed moves the intent of an armed merge out of the way of other
// landings. The rename keeps it whole: it is one file before and after.
func keepArmed(p statePaths, lock *fileLock, rec *Record) error {
	if !lock.held() || !recordUnchanged(p.record, rec) {
		return errRecordMoved
	}
	if err := os.Rename(p.record, p.armed(rec.PR)); err != nil {
		return err
	}
	return syncDir(filepath.Dir(p.record))
}

// ArmedState says what became of an armed pull request.
type ArmedState string

const (
	// ArmedWaiting: still open at the armed head.
	ArmedWaiting ArmedState = "waiting"
	// ArmedLanded: GitHub merged it, and Recovery holds its bookkeeping.
	ArmedLanded ArmedState = "landed"
	// ArmedOff: it is not armed any more, and will not merge by itself.
	ArmedOff ArmedState = "off"
	// ArmedUnclear: nothing could be proven. The intent stays.
	ArmedUnclear ArmedState = "unclear"
)

// Armed is one armed pull request as a later run finds it.
type Armed struct {
	Record   Record
	State    ArmedState
	Detail   string
	Recovery Recovery
}

// SettleArmed looks at every pull request that an earlier run armed on this
// base. One whose head or labels changed is disarmed at once, whatever issue
// this run is for: GitHub compares the head only when it is armed. One that
// GitHub merged gets its bookkeeping from an untargeted run or its own.
func (s *Service) SettleArmed(ctx context.Context, target int) ([]Armed, error) {
	base, err := s.base(ctx)
	if err != nil {
		return nil, err
	}
	p, err := s.paths(ctx, base)
	if err != nil {
		return nil, err
	}
	prefix := filepath.Base(p.armed(0))
	prefix = strings.TrimSuffix(prefix, "0")
	entries, err := os.ReadDir(filepath.Dir(p.record))
	if err != nil {
		return nil, err
	}
	var found []Armed
	var lock *BaseLock
	for _, entry := range entries {
		id, ok := strings.CutPrefix(entry.Name(), prefix)
		if !ok || !numberRE.MatchString(id) {
			continue
		}
		if lock == nil {
			l, err := acquireLock(ctx, p.baseLock, 0)
			if errors.Is(err, errLockTimeout) {
				return nil, nil // the run that holds it looks itself
			}
			if err != nil {
				return nil, err
			}
			lock = &BaseLock{base: base, paths: p, lock: l}
			defer lock.Release()
		}
		path := filepath.Join(filepath.Dir(p.record), entry.Name())
		rec, err := readRecord(path)
		if err != nil || strconv.Itoa(rec.PR) != id {
			n, _ := strconv.Atoi(id)
			found = append(found, Armed{Record: Record{PR: n}, State: ArmedUnclear, Detail: "receipt-unreadable"})
			continue
		}
		one := Armed{Record: *rec}
		one.State, one.Detail = s.settleArmed(ctx, lock, path, rec, target, &one.Recovery)
		found = append(found, one)
		if err := ctx.Err(); err != nil {
			return found, err
		}
	}
	return found, nil
}

func (s *Service) settleArmed(ctx context.Context, lock *BaseLock, path string, rec *Record, target int, out *Recovery) (ArmedState, string) {
	p := lock.paths
	if scope, err := s.scope(ctx, lock.base); err != nil || scope != rec.Scope {
		return ArmedUnclear, "scope-differs"
	}
	drop := func(end string, state ArmedState, detail string) (ArmedState, string) {
		if logSettled(p, lock.lock, end, rec) != nil || !recordUnchanged(path, rec) || os.Remove(path) != nil || syncDir(filepath.Dir(path)) != nil {
			return ArmedUnclear, "landing-write-failed"
		}
		return state, detail
	}
	seen, why, _ := s.sight(ctx, rec.PR, lock.base)
	if why != "" {
		if why != "base-differs" {
			return ArmedUnclear, why
		}
		seen = sighting{state: "open"} // retargeted: it must not merge there
	}
	switch seen.state {
	case "closed":
		return drop("closed", ArmedOff, "closed")
	case "merged":
		if isSettled(p, "landed", rec) {
			return drop("landed", ArmedOff, "settled")
		}
		if target != 0 && !rec.Names(target) || !absent(p.record) {
			return ArmedWaiting, "merged"
		}
		intent := *rec
		if err := beginRecord(p.record, lock.lock, &intent); err != nil {
			return ArmedUnclear, "landing-write-failed"
		}
		*out = s.RecoverHeld(ctx, lock, 0)
		if out.State != RecoveryDone {
			// The record now holds the landing; the next run goes on from it.
			return ArmedUnclear, out.Reason
		}
		return drop("landed", ArmedLanded, "")
	case "open":
	default:
		return ArmedUnclear, "state-unread"
	}
	pr := strconv.Itoa(rec.PR)
	held := seen.head != rec.Head
	detail := "head-changed"
	if !held {
		r := s.do(ctx, nil, "pr-state", pr, "--labels")
		if r.code != 0 {
			return ArmedUnclear, "labels-unread"
		}
		labels := strings.Split(r.out, "\n")[1:]
		if held = has(labels, labelBlocked) || has(labels, labelNeedsOwner); !held {
			return ArmedWaiting, ""
		}
		detail = "blocked-label"
	}
	if why == "base-differs" {
		detail = "base-changed"
	}
	if r := s.do(ctx, nil, "disarm-pr", pr); r.code != 0 {
		return ArmedUnclear, "disarm-failed"
	}
	if after, why, _ := s.sight(ctx, rec.PR, lock.base); why != "base-differs" && (why != "" || after.state == "merged") {
		return ArmedUnclear, "disarm-unproven" // merged in between, perhaps
	}
	return drop("disarmed", ArmedOff, detail)
}

// ── a head that a person has to merge ───────────────────────────────────────

// Why a gate hands a finished pull request to a person.
const (
	HumanMergeConfig  = "merge.auto"
	HumanMergeRepo    = "repo-auto-merge-off"
	HumanMergeRefused = "arming-refused"
)

func keepHuman(p statePaths, lock *fileLock, pr int, head string) error {
	if !lock.held() {
		return errRecordMoved
	}
	path := p.human(pr)
	tmp, err := writeTemp(path, head+"\n")
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return syncDir(filepath.Dir(path))
}

// humanMerge answers whether this repository leaves the merge to a person. A
// setting that cannot be read stops the gate: it is never a yes or a no.
func (g *gate) humanMerge(ctx context.Context) (string, error) {
	if g.s.cfg.str("merge.auto") != "true" {
		return HumanMergeConfig, nil
	}
	mode := g.s.queueMode()
	if !g.s.cfg.github() || mode != queueOff && mode != queueTalos {
		return "", nil // GitHub's own queue keeps its own rules
	}
	base, err := g.s.base(ctx)
	if err != nil {
		return "", stop("base-unresolved")
	}
	p, err := g.s.paths(ctx, base)
	if err != nil {
		return "", stop("state-unavailable")
	}
	if head, err := os.ReadFile(p.human(g.req.PR)); err == nil && string(head) == g.res.Head+"\n" {
		return HumanMergeRefused, nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", stop("state-unavailable")
	}
	refused, err := g.repoRefuses(ctx)
	if err != nil || !refused {
		return "", err
	}
	return HumanMergeRepo, nil
}

func (g *gate) repoRefuses(ctx context.Context) (bool, error) {
	r, err := g.call(ctx, "auto-merge-allowed")
	switch {
	case err != nil:
		return false, err
	case r.code == 0 && r.out == "allowed":
		return false, nil
	case r.code == 0 && r.out == "refused":
		return true, nil
	}
	return false, stop("merge-policy-unread")
}

// AutoMergeRefused reads the repository's own setting for a queue, which lands
// without the gate. It answers false for a provider without such a setting.
func (s *Service) AutoMergeRefused(ctx context.Context) (bool, time.Duration, error) {
	if !s.cfg.github() {
		return false, 0, nil
	}
	g := &gate{s: s}
	refused, err := g.repoRefuses(ctx)
	return refused, g.res.RetryAfter, err
}

// Explain says in one line which receipt holds a landing back.
func (r Result) Explain() string {
	if r.Holder == nil {
		return ""
	}
	h := r.Holder
	return fmt.Sprintf("PR #%d (issue #%d) has an unfinished landing: %s. Nothing was merged, and its receipt is kept. Look at PR #%d, then run: talos run --issue %d",
		h.PR, h.Lead, holderWhy(r.Detail), h.PR, h.Lead)
}

func holderWhy(detail string) string {
	switch detail {
	case "base-differs":
		return "that pull request now targets another base branch than its receipt"
	case "head-differs":
		return "that pull request was merged at another head than its receipt names"
	case "head-changed", "changed-while-reading":
		return "that pull request changed while it was read"
	case "merge-commit-unproven":
		return "its merge commit is not on the base branch as far as this clone and the provider show"
	case "not-merged-but-booked":
		return "its bookkeeping has begun, but the provider does not show it as merged"
	case "still-open":
		return "that pull request is still open at the recorded head, so its merge may still be under way"
	case "scope-differs":
		return "its receipt belongs to another repository or target setting"
	case "lease-held":
		return "another run holds issue work of that landing"
	case "bookkeeping-incomplete":
		return "it was merged, but its bookkeeping could not be finished; the notes above name the step"
	case "landing-unverified":
		return "the provider does not prove whether that pull request was merged"
	case "landing-owned":
		return "the run that started it is still alive"
	case "own-receipt":
		return "it is this pull request's own receipt, written since this run started"
	}
	if detail == "" {
		return "it could not be proven"
	}
	return "it could not be proven (" + detail + ")"
}

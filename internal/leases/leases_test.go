package leases

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The clock starts here, as in tests/test-talos-lease.sh. Every ledger is in a
// temporary folder, and the only processes used are ones a test started.
const t0 = 1000000

type testClock struct {
	mu  sync.Mutex
	now int64
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Unix(c.now, 0)
}

func (c *testClock) set(now int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

func sec(n int64) *int64 { return &n }

func open(t *testing.T, path string, clock *testClock, change func(*Options)) *Store {
	t.Helper()
	o := Options{Path: path, Now: clock.Now, TTL: sec(60), LockWait: sec(2)}
	if change != nil {
		change(&o)
	}
	s, err := Open(o)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func newLedger(t *testing.T) (string, *testClock) {
	t.Helper()
	return filepath.Join(t.TempDir(), LedgerName), &testClock{now: t0}
}

func livePID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd.Process.Pid
}

func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func put(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func text(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func wantText(t *testing.T, path string, lines ...string) {
	t.Helper()
	want := ""
	for _, line := range lines {
		want += line + "\n"
	}
	if got := text(t, path); got != want {
		t.Fatalf("ledger:\n%swant:\n%s", got, want)
	}
}

func wantReason(t *testing.T, err error, reason Reason, code int) *Error {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) || e.Reason != reason || e.ExitCode() != code {
		t.Fatalf("got error %v, want %s with code %d", err, reason, code)
	}
	return e
}

func wantState(t *testing.T, s *Store, issue int64, want State) Status {
	t.Helper()
	status, err := s.Check(issue)
	if err != nil || status.State != want {
		t.Fatalf("check #%d: %+v, %v, want %s", issue, status, err, want)
	}
	return status
}

func line(issue, held, expires int64, pid any) string {
	return fmt.Sprintf("issue=%d held=%d expires=%d pid=%v", issue, held, expires, pid)
}

func TestAcquireWritesTheReferenceLine(t *testing.T) {
	path, clock := newLedger(t)
	a, b := livePID(t), livePID(t)
	first := open(t, path, clock, func(o *Options) { o.RunPID = a })
	second := open(t, path, clock, func(o *Options) { o.RunPID = b })
	ctx := context.Background()

	grant, err := first.Acquire(ctx, 42, sec(900))
	if err != nil || !grant.Acquired || grant.Reclaimed {
		t.Fatalf("acquire: %+v, %v", grant, err)
	}
	held := line(42, t0, t0+900, a)
	wantText(t, path, held)

	e := wantReason(t, second.acquireErr(ctx, 42), ReasonHeld, 1)
	if e.Own || e.Holder.Line != held || e.RetryAfter != 900 {
		t.Fatalf("holder %+v own %v retry %d", e.Holder, e.Own, e.RetryAfter)
	}
	if got := WaitLine(e); got != "action=wait reason=lease retry_after_s=900" {
		t.Fatalf("wait line %q", got)
	}

	// An acquire is not re-entrant, a check and an ensure are.
	if e := wantReason(t, first.acquireErr(ctx, 42), ReasonHeld, 1); !e.Own {
		t.Fatal("the own lease is not marked as own")
	}
	wantState(t, first, 42, StateOwn)
	wantState(t, second, 42, StateHeld)
	if grant, err := first.Ensure(ctx, 42, nil); err != nil || grant.Acquired {
		t.Fatalf("ensure: %+v, %v", grant, err)
	}
	wantText(t, path, held)

	// The TTL frees it, and the new line replaces the old one.
	clock.set(t0 + 900)
	wantState(t, second, 42, StateFree)
	if _, err := second.Acquire(ctx, 42, nil); err != nil {
		t.Fatal(err)
	}
	wantText(t, path, line(42, t0+900, t0+960, b))
	if left, _ := filepath.Glob(path + ".*"); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func (s *Store) acquireErr(ctx context.Context, issue int64) error {
	_, err := s.Acquire(ctx, issue, nil)
	return err
}

func TestHolderAndOwnership(t *testing.T) {
	path, clock := newLedger(t)
	run, session := livePID(t), livePID(t)
	self := open(t, path, clock, nil)
	loop := open(t, path, clock, func(o *Options) {
		o.LeasePID = session
		o.Config = lookup(map[string]any{"execution.orchestrator": "LLM"})
	})
	both := open(t, path, clock, func(o *Options) { o.RunPID, o.LeasePID = run, session })
	if self.HolderPID() != os.Getpid() || loop.HolderPID() != session || both.HolderPID() != run {
		t.Fatal("wrong holder")
	}
	if err := loop.acquireErr(context.Background(), 7); err != nil {
		t.Fatal(err)
	}
	// The session's pid keeps the lease alive and never makes it the caller's.
	clock.set(t0 + 50)
	wantState(t, loop, 7, StateHeld)
	if live, err := loop.LiveIssues(); err != nil || !slices.Equal(live, []int64{7}) {
		t.Fatalf("live issues %v, %v", live, err)
	}
	if loop.HolderUnset() {
		t.Fatal("a live session pid is a holder")
	}
	unset := open(t, path, clock, func(o *Options) {
		o.LeasePID = deadPID(t)
		o.Config = lookup(map[string]any{"execution.orchestrator": "llm"})
	})
	if !unset.HolderUnset() || self.HolderUnset() {
		t.Fatal("holder-unset is for the LLM loop without a live holder")
	}
}

func TestDeadHolderIsReclaimedAtTheAge(t *testing.T) {
	path, clock := newLedger(t)
	dead, live := deadPID(t), livePID(t)
	s := open(t, path, clock, nil)

	young := line(42, t0-9, t0+1800, dead)
	put(t, path, young)
	if status := wantState(t, s, 42, StateHeld); status.RetryAfter != 1 || status.Lease.Line != young {
		t.Fatalf("young dead holder: %+v", status)
	}
	put(t, path, line(42, t0-10, t0+1800, dead), line(43, 1, t0+5, live))
	wantState(t, s, 42, StateFree)
	grant, err := s.Acquire(context.Background(), 42, nil)
	if err != nil || !grant.Reclaimed {
		t.Fatalf("reclaim: %+v, %v", grant, err)
	}
	wantText(t, path, line(43, 1, t0+5, live), line(42, t0, t0+60, os.Getpid()))

	// Age alone never frees a live holder's line.
	wantState(t, s, 43, StateHeld)

	eager := open(t, path, clock, func(o *Options) { o.Reclaim = sec(3) })
	put(t, path, line(42, t0-3, t0+1800, dead))
	wantState(t, eager, 42, StateFree)
	wantState(t, s, 42, StateHeld)
}

func TestUnreadableFieldsNeverFreeALease(t *testing.T) {
	path, clock := newLedger(t)
	dead := deadPID(t)
	s := open(t, path, clock, nil)
	for _, raw := range []string{
		"issue=42 held=999985 expires=1001800 pid=abc",
		"issue=42 held=999985 expires=1001800",
		"issue=42 held=999985 expires=1001800 pid=",
		fmt.Sprintf("issue=42 held=1001000 expires=1002000 pid=%d", dead),
		fmt.Sprintf("issue=42 held=oops expires=1001800 pid=%d", dead),
		fmt.Sprintf("issue=42 held= expires=1001800 pid=%d", dead),
	} {
		put(t, path, raw)
		if status := wantState(t, s, 42, StateHeld); status.RetryAfter != status.Lease.Expires-t0 {
			t.Fatalf("%q: retry after %d", raw, status.RetryAfter)
		}
	}
	put(t, path, "issue=42 held=999985 expires=999000 pid=abc")
	wantState(t, s, 42, StateFree)

	for _, raw := range []string{
		"issue=42 held=1 expires=oops pid=1",
		"issue=42 held=1 pid=1",
		"issue=42",
		"issue=42 held=1 expires=99999999999999999999 pid=1",
	} {
		put(t, path, raw)
		if _, err := s.Check(42); ReasonOf(err) != ReasonUnavailable {
			t.Fatalf("%q: check answered %v", raw, err)
		}
		wantReason(t, s.acquireErr(context.Background(), 42), ReasonUnavailable, 2)
		wantText(t, path, raw)
		// Another issue's unreadable line is kept and is in nobody's way.
		if _, err := s.Ensure(context.Background(), 7, nil); err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		wantText(t, path, raw, line(7, t0, t0+60, os.Getpid()))
	}
}

func TestLatestExpiryIsTheLease(t *testing.T) {
	path, clock := newLedger(t)
	a, b, dead := livePID(t), livePID(t), deadPID(t)
	s := open(t, path, clock, nil)
	late := line(42, t0-15, t0+1800, b)
	for _, first := range []string{
		line(42, t0-15, t0+900, a),
		line(42, t0-15, t0+900, dead),
		line(42, t0-15, t0-1000, a),
	} {
		for _, lines := range [][]string{{first, late}, {late, first}} {
			put(t, path, lines...)
			if status := wantState(t, s, 42, StateHeld); status.Lease.Line != late {
				t.Fatalf("effective line %q", status.Lease.Line)
			}
		}
	}
	// 4 is no prefix match for 42.
	wantState(t, s, 4, StateFree)
}

func TestRenew(t *testing.T) {
	path, clock := newLedger(t)
	a, b := livePID(t), livePID(t)
	mine := open(t, path, clock, func(o *Options) { o.RunPID = a })
	other := open(t, path, clock, func(o *Options) { o.RunPID = b })
	ctx := context.Background()

	_, err := mine.Renew(ctx, 42, nil, nil)
	wantReason(t, err, ReasonNotHeld, 1)
	wantText(t, path)

	if err := mine.acquireErr(ctx, 42); err != nil {
		t.Fatal(err)
	}
	for _, d := range []int64{30, 60, 90, 120} {
		clock.set(t0 + d)
		if lease, err := mine.Renew(ctx, 42, nil, nil); err != nil || lease.Expires != t0+d+60 {
			t.Fatalf("renew at +%d: %+v, %v", d, lease, err)
		}
	}
	held := line(42, t0, t0+180, a)
	wantText(t, path, held)
	clock.set(t0 + 130)
	wantReason(t, other.acquireErr(ctx, 42), ReasonHeld, 1)
	if lease, err := mine.Renew(ctx, 42, sec(1), nil); err != nil || lease.Expires != t0+180 {
		t.Fatalf("a renewal shortened the lease: %+v, %v", lease, err)
	}
	_, err = other.Renew(ctx, 42, nil, nil)
	if e := wantReason(t, err, ReasonNotHeld, 1); e.Holder == nil || e.Holder.PID != int64(a) {
		t.Fatalf("holder %+v", e.Holder)
	}
	clock.set(t0 + 181)
	_, err = mine.Renew(ctx, 42, nil, nil)
	wantReason(t, err, ReasonNotHeld, 1)
	wantText(t, path, held)

	// The stage timeout caps the renewals at held + bound + TTL.
	put(t, path, line(42, t0, t0+60, a))
	for _, d := range []int64{30, 60, 90} {
		clock.set(t0 + d)
		if _, err := mine.Renew(ctx, 42, nil, sec(60)); err != nil {
			t.Fatal(err)
		}
	}
	wantText(t, path, line(42, t0, t0+120, a))

	// A dead holder's line is not renewed, even under its own pid.
	clock.set(t0)
	dead := deadPID(t)
	gone := open(t, path, clock, func(o *Options) { o.RunPID = dead })
	put(t, path, line(42, t0-1, t0+60, dead))
	_, err = gone.Renew(ctx, 42, nil, nil)
	wantReason(t, err, ReasonNotHeld, 1)
}

func TestKeepTakesALapsedLeaseAgain(t *testing.T) {
	path, clock := newLedger(t)
	a, b := livePID(t), livePID(t)
	mine := open(t, path, clock, func(o *Options) { o.RunPID = a })
	other := open(t, path, clock, func(o *Options) { o.RunPID = b })
	ctx := context.Background()
	if err := mine.acquireErr(ctx, 42); err != nil {
		t.Fatal(err)
	}
	clock.set(t0 + 100)
	if grant, err := mine.Keep(ctx, 42); err != nil || !grant.Acquired {
		t.Fatalf("keep: %+v, %v", grant, err)
	}
	clock.set(t0 + 110)
	if grant, err := mine.Keep(ctx, 42); err != nil || grant.Acquired || grant.Lease.Expires != t0+170 {
		t.Fatalf("keep: %+v, %v", grant, err)
	}
	clock.set(t0 + 200)
	if err := other.acquireErr(ctx, 42); err != nil {
		t.Fatal(err)
	}
	_, err := mine.Keep(ctx, 42)
	wantReason(t, err, ReasonHeld, 1)
	wantText(t, path, line(42, t0+200, t0+260, b))
}

func TestReleases(t *testing.T) {
	path, clock := newLedger(t)
	a, b := livePID(t), livePID(t)
	mine := open(t, path, clock, func(o *Options) { o.RunPID = a })
	lines := []string{
		line(1, t0, t0+60, a),
		line(2, t0, t0+60, b),
		line(3, t0, t0+90, b),
		line(3, t0, t0+60, a),
		"a note",
		line(4, t0, t0+60, a),
	}
	put(t, path, lines...)

	_, err := mine.ReleaseOwn(2)
	if e := wantReason(t, err, ReasonHeld, 2); e.Holder.PID != int64(b) {
		t.Fatalf("holder %+v", e.Holder)
	}
	wantText(t, path, lines...)

	issues, err := mine.ReleaseRun(a)
	if err != nil || !slices.Equal(issues, []int64{1, 3, 4}) {
		t.Fatalf("release run: %v, %v", issues, err)
	}
	wantText(t, path, lines[1], lines[2], "a note")
	if issues, err := mine.ReleaseRun(0); err != nil || issues != nil {
		t.Fatalf("release of no run: %v, %v", issues, err)
	}

	// The end of a stage releases whoever holds it, as `done` does.
	if ok, err := mine.Release(2); err != nil || !ok {
		t.Fatalf("release: %v, %v", ok, err)
	}
	if ok, err := mine.Release(2); err != nil || ok {
		t.Fatalf("second release: %v, %v", ok, err)
	}
	wantText(t, path, lines[2], "a note")
}

func TestReleaseLeaseLeavesASuccessor(t *testing.T) {
	path, clock := newLedger(t)
	a, b := livePID(t), livePID(t)
	mine := open(t, path, clock, func(o *Options) { o.LeasePID = a })
	other := open(t, path, clock, func(o *Options) { o.LeasePID = b })
	ctx := context.Background()
	grant, err := mine.Acquire(ctx, 42, nil)
	if err != nil {
		t.Fatal(err)
	}
	clock.set(t0 + 30)
	if _, err := mine.Renew(ctx, 42, nil, nil); err != nil {
		t.Fatal(err)
	}
	clock.set(t0 + 90)
	if err := other.acquireErr(ctx, 42); err != nil {
		t.Fatal(err)
	}
	if ok, err := mine.ReleaseLease(grant.Lease); err != nil || ok {
		t.Fatalf("a late release took the successor's lease: %v, %v", ok, err)
	}
	wantText(t, path, line(42, t0+90, t0+150, b))
	put(t, path, line(42, t0, t0+300, a))
	if ok, err := mine.ReleaseLease(grant.Lease); err != nil || !ok {
		t.Fatalf("release after a renewal: %v, %v", ok, err)
	}
	wantText(t, path)
}

func TestPrune(t *testing.T) {
	path, clock := newLedger(t)
	live, dead := livePID(t), deadPID(t)
	s := open(t, path, clock, nil)
	put(t, path,
		line(11, t0-15, t0, dead),
		line(11, t0-15, t0+1800, live),
		line(12, t0-15, t0+1800, dead),
		"issue=x kept",
		line(13, t0-15, t0+900, live),
		line(13, t0-15, t0+1800, live),
		line(15, t0-2, t0+1800, dead),
	)
	lines, err := s.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	var states []LineState
	for _, l := range lines {
		states = append(states, l.State)
	}
	if want := []LineState{LineExpired, LineEffective, LineDead, LineForeign, LineShadowed, LineEffective, LineEffective}; !slices.Equal(states, want) {
		t.Fatalf("states %v, want %v", states, want)
	}
	if live, err := s.LiveIssues(); err != nil || !slices.Equal(live, []int64{11, 13, 15}) {
		t.Fatalf("live issues %v, %v", live, err)
	}

	out, code := s.Verb(context.Background(), []string{"prune"})
	if code != 0 || string(out) != "pruned issue=11\npruned issue=12\npruned issue=13\n" {
		t.Fatalf("prune: %d %q", code, out)
	}
	wantText(t, path,
		line(11, t0-15, t0+1800, live),
		"issue=x kept",
		line(13, t0-15, t0+1800, live),
		line(15, t0-2, t0+1800, dead),
	)

	// With nothing to remove the file is not even rewritten.
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if out, code := s.Verb(context.Background(), []string{"prune"}); code != 0 || len(out) != 0 {
		t.Fatalf("second prune: %d %q", code, out)
	}
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("the ledger was rewritten: %v", err)
	}

	broken := []string{line(1, 1, 2, dead), "issue=2 held=1 expires=oops pid=1"}
	put(t, path, broken...)
	if out, code := s.Verb(context.Background(), []string{"prune"}); code != 1 || string(out) != "stop reason=ledger-unavailable\n" {
		t.Fatalf("prune of a broken ledger: %d %q", code, out)
	}
	wantText(t, path, broken...)
	for _, args := range [][]string{nil, {"bogus"}, {"prune", "now"}} {
		if out, code := s.Verb(context.Background(), args); code != 2 || string(out) != "stop reason=usage\n" {
			t.Fatalf("%v: %d %q", args, code, out)
		}
	}
}

func holdLock(t *testing.T, path, token string, age time.Duration) string {
	t.Helper()
	dir := path + ".lock.d"
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if token != "none" {
		if err := os.WriteFile(filepath.Join(dir, "pid"), []byte(token), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	backdate(t, dir, age)
	return dir
}

func backdate(t *testing.T, path string, age time.Duration) {
	t.Helper()
	at := time.Now().Add(-age)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupAndAcquireExcludeEachOther(t *testing.T) {
	path, clock := newLedger(t)
	cleaner := open(t, path, clock, nil)
	worker := open(t, path, clock, func(o *Options) { o.LockWait = sec(0) })
	ctx := t.Context()
	ran, err := cleaner.WithUnleased(ctx, 42, func() error {
		// Force the competing acquisition precisely at deletion, not on a
		// timer. It may not become the owner until cleanup has finished.
		result := make(chan error, 1)
		go func() { result <- worker.acquireErr(ctx, 42) }()
		wantReason(t, <-result, ReasonLockTimeout, 3)
		return nil
	})
	if err != nil || !ran {
		t.Fatalf("free checkout not cleaned: ran=%v err=%v", ran, err)
	}
	if _, err := worker.Acquire(ctx, 42, nil); err != nil {
		t.Fatal(err)
	}
	ran, err = cleaner.WithUnleased(ctx, 42, func() error {
		t.Fatal("a lease was acquired after the sweep began")
		return nil
	})
	if err != nil || ran {
		t.Fatalf("lease ignored: ran=%v err=%v", ran, err)
	}
	wantState(t, worker, 42, StateOwn)
}

func TestLockOfALiveHolderIsWaitedFor(t *testing.T) {
	path, clock := newLedger(t)
	s := open(t, path, clock, func(o *Options) { o.LockWait = sec(1) })
	before := line(42, t0, t0+1800, os.Getpid())
	put(t, path, before)
	token := fmt.Sprintf("%d:1\n", livePID(t))
	dir := holdLock(t, path, token, time.Hour)

	e := wantReason(t, s.acquireErr(context.Background(), 7), ReasonLockTimeout, 3)
	if got := WaitLine(e); got != "action=wait reason=lease retry_after_s=1" {
		t.Fatalf("wait line %q", got)
	}
	if out, code := s.Verb(context.Background(), []string{"prune"}); code != 1 || string(out) != "stop reason=lock-timeout\n" {
		t.Fatalf("prune: %d %q", code, out)
	}
	wantText(t, path, before)
	if got := text(t, filepath.Join(dir, "pid")); got != token {
		t.Fatalf("the holder's token is now %q", got)
	}
	wantState(t, s, 42, StateOwn) // a reader needs no lock
}

func TestLockOfADeadHolderIsReclaimed(t *testing.T) {
	dead := deadPID(t)
	for name, c := range map[string]struct {
		token string
		age   time.Duration
		free  bool
	}{
		"dead":           {fmt.Sprintf("%d:9-1\n", dead), 0, true},
		"bare dead pid":  {fmt.Sprintf("%d\n", dead), 0, true},
		"no file, old":   {"none", 2 * time.Minute, true},
		"empty, old":     {"", 2 * time.Minute, true},
		"no file, fresh": {"none", 0, false},
		"empty, fresh":   {"", 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			path, clock := newLedger(t)
			s := open(t, path, clock, func(o *Options) { o.LockWait = sec(1) })
			dir := holdLock(t, path, c.token, c.age)
			err := s.acquireErr(context.Background(), 42)
			if !c.free {
				wantReason(t, err, ReasonLockTimeout, 3)
				if _, err := os.Stat(dir); err != nil {
					t.Fatal(err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if left, _ := filepath.Glob(path + ".*"); len(left) != 0 {
				t.Fatalf("left behind: %v", left)
			}
		})
	}
}

func TestStaleReclaimGateIsCleared(t *testing.T) {
	path, clock := newLedger(t)
	s := open(t, path, clock, func(o *Options) { o.LockWait = sec(1) })
	dir := holdLock(t, path, fmt.Sprintf("%d:1\n", deadPID(t)), 0)
	gate := dir + ".reclaim"
	put(t, gate, "999999:7-1")

	// A fresh gate belongs to a reclaimer at work.
	wantReason(t, s.acquireErr(context.Background(), 42), ReasonLockTimeout, 3)
	if text(t, gate) != "999999:7-1\n" {
		t.Fatal("a fresh gate was touched")
	}

	// An old one, whose first clearer died too, goes along with that marker.
	backdate(t, gate, 2*time.Minute)
	marker := gate + ".clear.999999_7_1.0"
	put(t, marker, "1")
	backdate(t, marker, 2*time.Minute)
	if err := s.acquireErr(context.Background(), 42); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(path + ".*"); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestCancelWritesNothing(t *testing.T) {
	path, clock := newLedger(t)
	s := open(t, path, clock, func(o *Options) { o.LockWait = sec(60) })
	before := line(1, t0, t0+60, os.Getpid())
	put(t, path, before)

	// While it waits for the lock.
	dir := holdLock(t, path, fmt.Sprintf("%d:1\n", livePID(t)), 0)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	e := wantReason(t, s.acquireErr(ctx, 42), ReasonCanceled, 130)
	if WaitLine(e) != "" || !errors.Is(e, context.DeadlineExceeded) {
		t.Fatalf("canceled: %v", e)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}

	// Between the read and the write.
	ctx, cancel = context.WithCancel(context.Background())
	err := s.locked(ctx, "test", 42, func(tx *txn) error {
		cancel()
		return tx.commit([]string{"gone"})
	})
	wantReason(t, err, ReasonCanceled, 130)

	// The lock changed hands before the write.
	err = s.locked(context.Background(), "test", 42, func(tx *txn) error {
		put(t, filepath.Join(dir, "pid"), "1:other")
		return tx.commit([]string{"gone"})
	})
	wantReason(t, err, ReasonUnavailable, 2)
	if text(t, filepath.Join(dir, "pid")) != "1:other\n" {
		t.Fatal("the release took another holder's lock")
	}
	wantText(t, path, before)
	if left, _ := filepath.Glob(path + ".tmp.*"); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestConcurrentAcquires(t *testing.T) {
	path, clock := newLedger(t)
	const workers = 6
	var wg sync.WaitGroup
	won := make([]bool, workers)
	for i := range workers {
		s := open(t, path, clock, func(o *Options) { o.LockWait = sec(60) })
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.acquireErr(context.Background(), int64(100+i)); err != nil {
				t.Error(err)
			}
			switch err := s.acquireErr(context.Background(), 42); ReasonOf(err) {
			case "":
				won[i] = true
			case ReasonHeld:
			default:
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	winners := 0
	for _, w := range won {
		if w {
			winners++
		}
	}
	if winners != 1 {
		t.Errorf("%d runs hold one issue", winners)
	}
	if got := strings.Count(text(t, path), "\n"); got != workers+1 {
		t.Errorf("%d lines, a concurrent write was lost:\n%s", got, text(t, path))
	}
}

func TestRenewerStops(t *testing.T) {
	path, clock := newLedger(t)
	s := open(t, path, clock, func(o *Options) { o.RenewEvery = sec(1) })
	if err := s.acquireErr(context.Background(), 42); err != nil {
		t.Fatal(err)
	}
	clock.set(t0 + 10)
	results := make(chan error, 16)
	r := s.StartRenewing(context.Background(), 42, RenewOptions{
		Bound:    sec(20),
		Waited:   func() int64 { return 5 },
		OnResult: func(err error) { results <- err },
	})
	wait := func() {
		t.Helper()
		select {
		case err := <-results:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("no renewal")
		}
	}
	wait()
	wantText(t, path, line(42, t0, t0+70, os.Getpid()))
	clock.set(t0 + 40)
	wait()
	if err := r.Stop(); err != nil {
		t.Fatal(err)
	}
	// Bound 20 and 5 s in the queue: never past held + 25 + 60.
	wantText(t, path, line(42, t0, t0+85, os.Getpid()))
	if ok, err := s.Release(42); err != nil || !ok {
		t.Fatalf("release: %v, %v", ok, err)
	}
	time.Sleep(1200 * time.Millisecond)
	wantText(t, path)

	// A lease that is gone is reported and never created again.
	lost := s.StartRenewing(context.Background(), 42, RenewOptions{OnResult: func(err error) { results <- err }})
	for ReasonOf(<-results) != ReasonNotHeld {
	}
	wantReason(t, lost.Stop(), ReasonNotHeld, 1)
	wantText(t, path)
}

func TestLedgerMustBeARegularFile(t *testing.T) {
	path, clock := newLedger(t)
	s := open(t, path, clock, nil)
	target := filepath.Join(t.TempDir(), "elsewhere")
	put(t, target, "keep")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	wantReason(t, s.acquireErr(context.Background(), 42), ReasonUnavailable, 2)
	_, err := s.Check(42)
	wantReason(t, err, ReasonUnavailable, 2)
	_, err = s.ReleaseRun(os.Getpid())
	wantReason(t, err, ReasonUnavailable, 2)
	wantText(t, target, "keep")
}

func TestWorktreesShareOneLedger(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mkdir := func(parts ...string) string {
		dir := filepath.Join(append([]string{root}, parts...)...)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	sub := mkdir("main", "src", "deep")
	git := mkdir("main", ".git")
	mkdir("main", ".git", "objects")
	mkdir("main", ".git", "refs")
	put(t, filepath.Join(git, "HEAD"), "ref: refs/heads/main")
	linked := mkdir("main", ".git", "worktrees", "lane")
	put(t, filepath.Join(linked, "HEAD"), "ref: refs/heads/lane")
	put(t, filepath.Join(linked, "commondir"), "../..")
	lane := mkdir("lane")
	put(t, filepath.Join(lane, ".git"), "gitdir: "+linked)
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(lane, alias); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(git, LedgerName)
	for _, dir := range []string{filepath.Join(root, "main"), sub, git, lane, alias} {
		if got, err := LedgerPath(dir, nil); err != nil || got != want {
			t.Errorf("%s: %q, %v, want %q", dir, got, err, want)
		}
	}
	outside := mkdir("outside")
	env := func(key string) string {
		return map[string]string{"GIT_DIR": "../lane/.git"}[key]
	}
	if got, err := LedgerPath(outside, env); err != nil || got != want {
		t.Errorf("GIT_DIR: %q, %v", got, err)
	}
	put(t, filepath.Join(outside, ".git"), "nothing of git's")
	if got, err := LedgerPath(outside, nil); err == nil {
		t.Errorf("a broken .git file gave %q", got)
	}
}

func TestOptions(t *testing.T) {
	env := map[string]string{
		"TALOS_RUN_PID":         "123",
		"TALOS_LEASE_PID":       "x",
		"TALOS_LEASE_RECLAIM_S": "abc",
		"TALOS_LEASE_LOCK_S":    "soon",
		"TALOS_LEASE_TTL_S":     "0",
	}
	o, err := OptionsFromEnv(func(key string) string { return env[key] }, nil)
	if err != nil || o.RunPID != 123 || o.LeasePID != 0 || o.Reclaim != nil || *o.LockWait != 5 || *o.TTL != 0 {
		t.Fatalf("%+v, %v", o, err)
	}
	env["TALOS_RUN_PID"] = "me"
	_, err = OptionsFromEnv(func(key string) string { return env[key] }, nil)
	wantReason(t, err, ReasonUsage, 2)

	path, clock := newLedger(t)
	for _, c := range []struct {
		config map[string]any
		want   int64
	}{
		{nil, 1800},
		{map[string]any{"verify.timeout_ms": 600000, "verify.ci_wait_s": 900}, 1800},
		{map[string]any{"verify.timeout_ms": float64(3600999), "verify.ci_wait_s": "900"}, 4500},
	} {
		s := open(t, path, clock, func(o *Options) { o.TTL, o.Config = nil, lookup(c.config) })
		if got, err := s.TTL(); err != nil || got != c.want {
			t.Errorf("%v: TTL %d, %v, want %d", c.config, got, err, c.want)
		}
	}
	bad := open(t, path, clock, func(o *Options) {
		o.TTL, o.Config = nil, lookup(map[string]any{"verify.ci_wait_s": "long"})
	})
	wantReason(t, bad.acquireErr(context.Background(), 1), ReasonUnavailable, 2)
	wantText(t, path)
}

func TestProcessOfAnotherUser(t *testing.T) {
	if probeAnswer(syscall.EPERM, false) || !probeAnswer(syscall.EPERM, true) {
		t.Fatal("EPERM is dead by default, as in v0.29.0, and live with OtherUsersLive")
	}
	if !probeAnswer(nil, false) || probeAnswer(syscall.ESRCH, true) {
		t.Fatal("wrong answer for a process of this user")
	}
	if (prober{}).live(pidNumber("99999999999999999999")) {
		t.Fatal("no process has that number")
	}
}

func lookup(values map[string]any) Lookup {
	return func(key string) (any, bool) {
		v, ok := values[key]
		return v, ok
	}
}

type codedError int

func (e codedError) Error() string { return fmt.Sprintf("exit %d", int(e)) }
func (e codedError) ExitCode() int { return int(e) }

// fakeProvider is an issue's assignee field, with faults that a test sets.
type fakeProvider struct {
	who       []string
	me        string
	racer     string // another operator's write that lands with ours
	drop      bool   // the assignment is turned down with a warning
	lost      bool   // the write lands and its reply does not
	fail      map[string]error
	failAfter string // reads fail once this verb was called
	calls     []string
}

func (p *fakeProvider) Do(_ context.Context, verb string, args []string, _ []byte) ([]byte, error) {
	if verb == "issue-assignees" && p.failAfter != "" && slices.ContainsFunc(p.calls, func(c string) bool {
		return strings.HasPrefix(c, p.failAfter)
	}) {
		return nil, codedError(1)
	}
	p.calls = append(p.calls, strings.Join(append([]string{verb}, args...), " "))
	if err := p.fail[verb]; err != nil {
		return nil, err
	}
	switch verb {
	case "current-user":
		return []byte(p.me + "\n"), nil
	case "issue-assignees":
		if len(p.who) == 0 {
			return nil, nil
		}
		return []byte(strings.Join(p.who, "\n") + "\n"), nil
	case "assign-issue":
		if p.racer != "" {
			p.who = append(p.who, p.racer)
		}
		if !p.drop {
			p.who = append(p.who, p.me)
		}
		if p.lost {
			return nil, errors.New("connection reset")
		}
		return nil, nil
	case "unassign-issue":
		p.who = slices.DeleteFunc(p.who, func(w string) bool { return w == args[1] })
		return nil, nil
	}
	return nil, codedError(1)
}

func (p *fakeProvider) writes() int {
	n := 0
	for _, call := range p.calls {
		if strings.HasPrefix(call, "assign-issue") || strings.HasPrefix(call, "unassign-issue") {
			n++
		}
	}
	return n
}

func TestClaim(t *testing.T) {
	for name, c := range map[string]struct {
		provider fakeProvider
		out      string
		code     int
		unknown  bool
		writes   int
		who      string
	}{
		"unassigned":       {fakeProvider{me: "alice"}, "claim=taken owner=alice", 0, false, 1, "alice"},
		"already ours":     {fakeProvider{me: "alice", who: []string{"ALICE", "bob"}}, "claim=owned owner=ALICE", 0, false, 0, "ALICE bob"},
		"another's":        {fakeProvider{me: "bob", who: []string{"alice"}}, "claim=lost owner=alice", 0, false, 0, "alice"},
		"race won":         {fakeProvider{me: "alice", racer: "bob"}, "claim=taken owner=alice", 0, false, 1, "bob alice"},
		"race lost":        {fakeProvider{me: "zed", racer: "Amy"}, "claim=lost owner=Amy", 0, false, 2, "Amy"},
		"single assignee":  {fakeProvider{me: "alice", racer: "bob", drop: true}, "claim=lost owner=bob", 0, false, 1, "bob"},
		"not assignable":   {fakeProvider{me: "alice", drop: true}, "claim=unclaimed reason=not-assignable", 0, false, 1, ""},
		"reply lost":       {fakeProvider{me: "alice", lost: true}, "claim=taken owner=alice", 0, false, 1, "alice"},
		"write unknown":    {fakeProvider{me: "alice", lost: true, drop: true}, "stop reason=claim-unknown", 1, true, 1, ""},
		"unreadable":       {fakeProvider{me: "alice", fail: map[string]error{"issue-assignees": codedError(1)}}, "stop reason=claim-unreadable", 1, false, 0, ""},
		"unread after":     {fakeProvider{me: "alice", failAfter: "assign-issue"}, "stop reason=claim-unreadable", 1, true, 1, "alice"},
		"tie not released": {fakeProvider{me: "bob", who: []string{"alice", "bob"}, fail: map[string]error{"unassign-issue": codedError(1)}}, "stop reason=claim-release-failed", 1, true, 1, "alice bob"},
		"hostile login":    {fakeProvider{me: "bob", who: []string{"a\x1b[2J\u202e"}}, `claim=lost owner=a\x1b[2J\u202e`, 0, false, 0, "a\x1b[2J\u202e"},
	} {
		t.Run(name, func(t *testing.T) {
			var seen Claim
			for _, viaVerb := range []bool{false, true} {
				p := c.provider
				p.who = slices.Clone(c.provider.who)
				claimer, err := NewClaimer(&p, nil, "")
				if err != nil {
					t.Fatal(err)
				}
				if viaVerb {
					out, code := claimer.Verb(context.Background(), []string{"9"})
					if string(out) != c.out+"\n" || code != c.code {
						t.Errorf("got %d %q, want %d %q", code, out, c.code, c.out)
					}
				} else {
					seen = claimer.Claim(context.Background(), 9)
				}
				if p.writes() != c.writes || strings.Join(p.who, " ") != c.who {
					t.Errorf("%d writes left %q, want %d and %q (%v)", p.writes(), p.who, c.writes, c.who, p.calls)
				}
			}
			if seen.Unknown != c.unknown {
				t.Errorf("unknown is %v: %+v", seen.Unknown, seen)
			}
		})
	}
}

func TestClaimIdentity(t *testing.T) {
	failing := func(code int) map[string]error {
		return map[string]error{"current-user": codedError(code)}
	}
	for name, c := range map[string]struct {
		config    map[string]any
		fail      map[string]error
		inherited string
		want      string
		lookups   int
	}{
		"default":        {nil, nil, "", "on:alice", 1},
		"disabled":       {map[string]any{"issues.claim": false}, nil, "", "off:disabled", 0},
		"none":           {map[string]any{"issues.assignee": "None"}, nil, "", "off:assignee-none", 0},
		"empty":          {map[string]any{"issues.assignee": ""}, nil, "", "off:assignee-none", 0},
		"named assignee": {map[string]any{"issues.assignee": " dave "}, nil, "", "on:dave", 0},
		"named identity": {map[string]any{"identity.name": "carol"}, nil, "", "on:carol", 0},
		"inherited":      {nil, nil, "on:erin", "on:erin", 0},
		"empty inherit":  {nil, nil, "on:", "on:alice", 1},
		"unresolved":     {nil, failing(1), "", "off:identity-unresolved", 1},
		"refused":        {nil, failing(3), "", "off:identity-refused", 1},
		"failed":         {nil, failing(4), "", "off:identity-failed", 2},
	} {
		t.Run(name, func(t *testing.T) {
			p := &fakeProvider{me: "alice", fail: c.fail}
			claimer, err := NewClaimer(p, lookup(c.config), c.inherited)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if got := claimer.State(context.Background()); got != c.want {
					t.Errorf("state %q, want %q", got, c.want)
				}
			}
			if len(p.calls) != c.lookups {
				t.Errorf("%d lookups, want %d", len(p.calls), c.lookups)
			}
			if reason, off := strings.CutPrefix(c.want, "off:"); off {
				if claim := claimer.Claim(context.Background(), 9); claim.Outcome != ClaimOff || claim.Reason != reason || p.writes() != 0 {
					t.Errorf("claim %+v after %v", claim, p.calls)
				}
			}
		})
	}

	if line, code, ok := IdentityStop("off:identity-refused", "next"); ok || code != 1 || line != "stop reason=identity-refused fix=issues.assignee" {
		t.Errorf("refused: %q %d %v", line, code, ok)
	}
	const wait = "action=wait reason=identity-unavailable retry_after_s=60"
	if line, code, ok := IdentityStop("off:identity-failed", "next"); ok || code != 0 || line != wait {
		t.Errorf("failed in next: %q %d %v", line, code, ok)
	}
	if line, _, ok := IdentityStop("off:identity-failed", "run"); ok || line != "stop "+wait {
		t.Errorf("failed in run: %q %v", line, ok)
	}
	if _, _, ok := IdentityStop("off:disabled", "next"); !ok {
		t.Error("claiming that is off stops nothing")
	}
}

func TestClaimUsage(t *testing.T) {
	p := &fakeProvider{me: "alice"}
	claimer, err := NewClaimer(p, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{nil, {"abc"}, {"-1"}, {"1", "2"}} {
		if out, code := claimer.Verb(context.Background(), args); code != 2 || string(out) != "stop reason=usage\n" {
			t.Errorf("%v: %d %q", args, code, out)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if claim := claimer.Claim(ctx, 9); claim.Outcome != ClaimUnreadable || p.writes() != 0 {
		t.Errorf("a canceled claim wrote: %+v %v", claim, p.calls)
	}
}

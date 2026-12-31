package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Cross-process proof for #1738: admission, stop and reclaim with real OS
// processes. The helpers are this test binary, re-executed with
// TALOS_XPROC_ROLE set; init plays the role before the test framework starts.

func init() {
	role := os.Getenv("TALOS_XPROC_ROLE")
	if role == "" {
		return
	}
	os.Exit(xprocChild(role))
}

var xprocKept *Slot

// xprocChild reads TALOS_XPROC_DIR (slot dir), TALOS_XPROC_OUT (result file)
// and TALOS_XPROC_ARG. It never lives longer than 40s, whatever the parent does.
func xprocChild(role string) int {
	dir, out, arg := os.Getenv("TALOS_XPROC_DIR"), os.Getenv("TALOS_XPROC_OUT"), os.Getenv("TALOS_XPROC_ARG")
	done := func(text string) { _ = os.WriteFile(out, []byte(text), 0o600) }
	linger := func() int { time.Sleep(40 * time.Second); return 3 }
	switch role {
	case "provider": // arg: account=limit; waits for the go file, then takes a slot
		account, limit, _ := strings.Cut(arg, "=")
		n, _ := strconv.Atoi(limit)
		p := Providers{Dir: dir, Slots: map[string]int{strings.TrimPrefix(account, "bare:"): n}}
		for i := 0; i < 800 && !xprocExists(filepath.Join(dir, "go")); i++ {
			time.Sleep(25 * time.Millisecond)
		}
		slot, err := p.Acquire(account)
		switch {
		case errors.Is(err, ErrProviderFull):
			done("full")
			return 0
		case err != nil:
			done("error " + err.Error())
			return 1
		}
		xprocKept = slot
		done("held")
		return linger()
	case "verify-hold": // takes the only verification slot and keeps it
		slot, err := Admission{Dir: dir, Slots: 1, MaxWait: 5 * time.Second}.Acquire(context.Background(), Claim{})
		if err != nil {
			done("error " + err.Error())
			return 1
		}
		xprocKept = slot
		done("held")
		return linger()
	case "verify-wait": // arg: stop file. Queues with a place and a stop file.
		since := time.Now().UnixNano()
		claim := Claim{
			Place:   Place{RunPID: os.Getpid(), Issue: 7},
			Direct:  true,
			WaitDir: filepath.Join(dir, "waits"),
			Stopped: StopFile(arg, since),
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		slot, err := Admission{Dir: dir, Slots: 1, MaxWait: 30 * time.Second}.Acquire(ctx, claim)
		var gave *GaveUpError
		switch {
		case errors.As(err, &gave):
			done("gaveup " + gave.Reason)
		case err != nil:
			done("error " + err.Error())
		default:
			done("held")
			slot.Release()
		}
		return 0
	}
	return 2
}

func xprocExists(path string) bool { _, err := os.Stat(path); return err == nil }

type xprocHelper struct {
	cmd *exec.Cmd
	out string
}

func xprocStart(t *testing.T, role, dir, arg string) *xprocHelper {
	t.Helper()
	out := filepath.Join(t.TempDir(), role+"-"+strconv.Itoa(time.Now().Nanosecond()))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "TALOS_XPROC_ROLE="+role, "TALOS_XPROC_DIR="+dir, "TALOS_XPROC_OUT="+out, "TALOS_XPROC_ARG="+arg)
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	h := &xprocHelper{cmd: cmd, out: out}
	reaped := make(chan struct{})
	go func() { _ = cmd.Wait(); close(reaped) }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		cancel()
		select {
		case <-reaped:
		case <-time.After(10 * time.Second):
			t.Errorf("helper %d was not reaped", cmd.Process.Pid)
		}
	})
	return h
}

// kill sends SIGKILL, so nothing is cleaned up, and waits until it is gone.
func (h *xprocHelper) kill(t *testing.T) {
	t.Helper()
	if err := syscall.Kill(h.cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the killed helper to go", 10*time.Second, func() bool { return !processRunningAlive(h.cmd.Process.Pid) })
}

// processRunningAlive is false once the process is gone or only a zombie.
func processRunningAlive(pid int) bool {
	state, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	s := strings.TrimSpace(string(state))
	return err == nil && s != "" && !strings.HasPrefix(s, "Z")
}

func (h *xprocHelper) result(t *testing.T, within time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(h.out); err == nil {
			return string(data)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("helper %d gave no result within %v", h.cmd.Process.Pid, within)
	return ""
}

func waitFor(t *testing.T, what string, within time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Two processes race for one account with limit 1: exactly one holds the slot,
// the other is refused, and another account is not affected.
func TestCrossProcessProviderSlotContention1738(t *testing.T) {
	dir := t.TempDir()
	a1 := xprocStart(t, "provider", dir, "bare:claude=1")
	a2 := xprocStart(t, "provider", dir, "bare:claude=1")
	b := xprocStart(t, "provider", dir, "bare:codex=1")
	if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got := []string{a1.result(t, 20*time.Second), a2.result(t, 20*time.Second)}
	held := 0
	for _, r := range got {
		switch r {
		case "held":
			held++
		case "full":
		default:
			t.Fatalf("unexpected result %q", r)
		}
	}
	if held != 1 {
		t.Fatalf("want exactly one holder of the claude account, got %v", got)
	}
	equal(t, "the other account", b.result(t, 20*time.Second), "held")

	p := Providers{Dir: dir, Slots: map[string]int{"claude": 1, "codex": 1, "gemini": 1}}
	if _, err := p.Acquire("bare:claude"); !errors.Is(err, ErrProviderFull) {
		t.Errorf("claude should be full across processes: %v", err)
	}
	if _, err := p.Acquire("bare:codex"); !errors.Is(err, ErrProviderFull) {
		t.Errorf("codex is held by its own process: %v", err)
	}
	free, err := p.Acquire("bare:gemini")
	if err != nil || free == nil {
		t.Fatalf("an untouched account: %v", err)
	}
	free.Release()

	// Killing the holder frees only its account.
	holder := a1
	if got[1] == "held" {
		holder = a2
	}
	holder.kill(t)
	slot, err := p.Acquire("bare:claude")
	if err != nil {
		t.Fatalf("the killed holder's slot was not freed: %v", err)
	}
	slot.Release()
	if _, err := p.Acquire("bare:codex"); !errors.Is(err, ErrProviderFull) {
		t.Errorf("codex must still be held: %v", err)
	}
}

// A waiter in another process gives up when the stop file holds a later time,
// takes no slot and records "stop"; an older stop file changes nothing.
func TestCrossProcessStopWhileWaiting1738(t *testing.T) {
	dir := t.TempDir()
	hold, err := Admission{Dir: dir, Slots: 1}.Acquire(context.Background(), Claim{})
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Release()
	stop := filepath.Join(t.TempDir(), "stop")
	stale := strconv.FormatInt(time.Now().Add(-time.Hour).UnixNano(), 10)
	if err := os.WriteFile(stop, []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	waiter := xprocStart(t, "verify-wait", dir, stop)
	waits := filepath.Join(dir, "waits")
	waitFor(t, "the waiter to queue", 10*time.Second, func() bool {
		_, state := WaitStatus(waits)
		return state == "waiting"
	})
	time.Sleep(1200 * time.Millisecond)
	if xprocExists(waiter.out) {
		t.Fatalf("a stale stop file ended the wait: %s", waiter.result(t, time.Second))
	}
	began := time.Now()
	if err := os.WriteFile(stop, []byte(strconv.FormatInt(time.Now().UnixNano(), 10)), 0o600); err != nil {
		t.Fatal(err)
	}
	equal(t, "the waiter", waiter.result(t, 5*time.Second), "gaveup stop")
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("the stop took %v", took)
	}
	seconds, state := WaitStatus(waits)
	if state != "stop" || seconds < 1 {
		t.Errorf("wait record: %ds %q, want >=1s and stop", seconds, state)
	}
	// It took no slot: the parent's is still the only one.
	if _, err := (Admission{Dir: dir, Slots: 1, MaxWait: -1}).Acquire(context.Background(), Claim{}); err == nil {
		t.Error("the slot was free while the parent held it")
	}
	hold.Release()
	waitFor(t, "the stopped waiter to exit", 5*time.Second, func() bool { return !processRunningAlive(waiter.cmd.Process.Pid) })
	// Its kept place belongs to a run that is gone, so it is not counted ahead.
	next, err := Admission{Dir: dir, Slots: 1, MaxWait: 2 * time.Second}.Acquire(context.Background(), Claim{})
	if err != nil {
		t.Fatalf("a dead run's kept place held the slot back: %v", err)
	}
	next.Release()
}

// A holder killed with SIGKILL frees its slot through the kernel, and the
// place of a queued waiter that was killed too is not counted ahead.
func TestCrossProcessReclaimAfterSigkill1738(t *testing.T) {
	dir := t.TempDir()
	holder := xprocStart(t, "verify-hold", dir, "")
	equal(t, "holder", holder.result(t, 10*time.Second), "held")
	if _, err := (Admission{Dir: dir, Slots: 1, MaxWait: -1}).Acquire(context.Background(), Claim{}); err == nil {
		t.Fatal("the slot was not held across processes")
	}
	waiter := xprocStart(t, "verify-wait", dir, filepath.Join(t.TempDir(), "never"))
	waits := filepath.Join(dir, "waits")
	waitFor(t, "the waiter to queue", 10*time.Second, func() bool {
		_, state := WaitStatus(waits)
		return state == "waiting"
	})
	waiter.kill(t) // no cleanup: its ticket stays
	holder.kill(t)
	if matches, _ := filepath.Glob(filepath.Join(dir, "ticket.*")); len(matches) == 0 {
		t.Fatal("the killed waiter left no ticket to test with")
	}
	began := time.Now()
	slot, err := Admission{Dir: dir, Slots: 1, MaxWait: 3 * time.Second}.Acquire(context.Background(), Claim{})
	if err != nil {
		t.Fatalf("no slot after the holder and a queued waiter were killed: %v", err)
	}
	defer slot.Release()
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("reclaim took %v", took)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "ticket.*")); len(matches) != 0 {
		t.Errorf("the dead place was kept: %v", matches)
	}
}

package control

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The test binary is also the driver and the watcher of the tests that need real
// processes. It is started through a link named talos, so its command line is a
// Talos run's. Every process that a test signals is one the test started.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "run-watch":
			if len(os.Args) == 3 {
				go crashOnMark(os.Args[2])
			}
			os.Exit(Watch())
		case "run":
			os.Exit(testDriver(os.Args[2:]))
		}
	}
	os.Exit(m.Run())
}

const (
	envTestDir  = "CONTROL_TEST_DIR"  // where the driver leaves its marks
	envTestMode = "CONTROL_TEST_MODE" // child, stubborn, crash or empty
)

// Only the synthetic process itself sends SIGKILL, never the test to a PID
// read from a record.
func crashOnMark(path string) {
	for !exists(path) {
		time.Sleep(10 * time.Millisecond)
	}
	syscall.Kill(os.Getpid(), syscall.SIGKILL)
}

// testDriver does what the coordinator's driver does around one stage, which lasts
// until the file "release" appears.
func testDriver(args []string) int {
	issue := 0
	for i := range args {
		if args[i] == "--issue" && i+1 < len(args) {
			issue, _ = strconv.Atoi(args[i+1])
		}
	}
	marks, mode := os.Getenv(envTestDir), os.Getenv(envTestMode)
	fail := func(err error) int {
		os.WriteFile(filepath.Join(marks, "error"), []byte(err.Error()), 0o600)
		return 1
	}
	since := time.Now().UnixNano()
	if err := LeadGroup(); err != nil {
		return fail(err)
	}
	state, err := StateDir(context.Background(), "")
	if err != nil {
		return fail(err)
	}
	top, err := Worktree(context.Background(), "")
	if err != nil {
		return fail(err)
	}
	hold, err := TakeCheckout(state, top)
	if err != nil {
		fmt.Println("stop action=wait reason=checkout-in-use")
		return 0
	}
	defer hold.Release()
	store, err := DefaultStore()
	if err != nil {
		return fail(err)
	}
	program := []string{os.Args[0], "run"}
	watcher := []string{os.Args[0], "run-watch"}
	if mode == "crash" {
		watcher = append(watcher, filepath.Join(marks, "kill-watcher"))
		go crashOnMark(filepath.Join(marks, "kill-driver"))
	}
	d, err := store.Start(context.Background(), StartOptions{Issue: issue, Visible: true, Slug: "acme/app", StateDir: state,
		Since: since, Watcher: watcher, Program: program})
	if err != nil {
		if d.Detached() {
			fmt.Println(UnavailableLine)
		}
		return fail(err)
	}
	ctx, restore := d.Signals(context.Background())
	defer restore()
	page := Handoff{Dir: state, Program: program}
	if err := page.Put(Checkpoint{Since: since, Mode: "issue", Root: top, Max: 3, Detach: d.Detached(), Run: d.ID(),
		Stage: "validator", Issue: issue}); err != nil {
		return fail(err)
	}
	if err := d.Stage("validator", issue); err != nil {
		return fail(err)
	}
	if mode == "child" {
		child := exec.Command("sleep", "300")
		if err := child.Start(); err != nil {
			return fail(err)
		}
		os.WriteFile(filepath.Join(marks, "child"), []byte(strconv.Itoa(child.Process.Pid)), 0o600)
	}
	os.WriteFile(filepath.Join(marks, "started"), []byte(d.ID()), 0o600)
	for i := 0; i < 1200 && !exists(filepath.Join(marks, "release")); i++ {
		if ctx.Err() != nil && mode != "stubborn" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	line, status := "stop merged pr=4", 0
	if ctx.Err() != nil {
		line, status = "", ExitCode(context.Cause(ctx), 1)
	} else if d.StopPending() {
		line = "stop reason=stop-requested"
	}
	if err := d.Finish(End{StopLine: line, ExitStatus: status}); err != nil {
		return fail(err)
	}
	result := HandoffResult(strings.TrimPrefix(line, "stop "), status, "", d.Aborted())
	page.Put(Checkpoint{Since: since, WIP: "clean", Result: result})
	return status
}

func until(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(25 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if done() {
			return
		}
	}
	t.Fatalf("timed out: %s", what)
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func alive(pid int) bool {
	_, live := inspectProcess(pid)
	return live
}

// clone is one repository with the marks of its driver.
type clone struct {
	dir, marks, talos string
	store             Store
}

func newClone(t *testing.T, home string) clone {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := clone{dir: filepath.Join(dir, "app"), marks: filepath.Join(dir, "marks"), talos: filepath.Join(dir, "talos"),
		store: Store{Home: home}}
	for _, path := range []string{c.dir, c.marks} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, c.talos); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", c.dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	return c
}

func (c clone) env(mode string) []string {
	return append(os.Environ(), EnvHome+"="+c.store.Home, envTestDir+"="+c.marks, envTestMode+"="+mode)
}

func (c clone) mark(name string) string {
	data, _ := os.ReadFile(filepath.Join(c.marks, name))
	return string(data)
}

func (c clone) status(t *testing.T, id string) Record {
	t.Helper()
	rec, err := c.store.Status(id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func (c clone) detach(t *testing.T, issue int, mode string) Record {
	t.Helper()
	run, err := c.store.Detach(context.Background(), DetachOptions{Program: []string{c.talos, "run"}, Issue: issue,
		MaxIterations: 3, Dir: c.dir, Env: c.env(mode)})
	if err != nil {
		t.Fatalf("detach: %v %s", err, c.mark("error"))
	}
	c.settle(t, run.ID)
	until(t, "the stage started", func() bool { return c.mark("started") == run.ID })
	return c.status(t, run.ID)
}

// settle leaves no process of the run behind, whatever the test did.
func (c clone) settle(t *testing.T, id string) {
	t.Cleanup(func() {
		write(t, filepath.Join(c.marks, "release"), "")
		rec, err := c.store.Status(id)
		if err != nil {
			return
		}
		until(t, "the run left", func() bool { return !alive(rec.PID) && !alive(rec.Watcher) })
	})
}

func (c clone) page(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(c.dir, ".git", "talos", HandoffName))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// ── records ─────────────────────────────────────────────────────────────────

const testID = "0123456789abcdef0123456789abcdef"

// oldRecord writes a record byte for byte as v0.29.0 does.
func oldRecord(t *testing.T) (Store, string) {
	t.Helper()
	store := Store{Home: t.TempDir()}
	dir := filepath.Join(store.base(), testID)
	for _, path := range []string{store.base(), filepath.Join(store.base(), "active"), dir} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(store.base(), "active", testID), "")
	write(t, filepath.Join(dir, "info"), `{"id": "`+testID+`", "slug": "acme/caf\u00e9", "worktree": "/w", "pid": 2147483000, `+
		`"watcher": 2147483001, "issue": 9, "owner": "me", "visible": true, "detached": true, "started": 1700000000000000000}`)
	write(t, filepath.Join(dir, "log"), "admitted 9\n")
	write(t, filepath.Join(dir, "live"), "")
	return store, dir
}

func holdLife(t *testing.T, dir string) func() {
	t.Helper()
	fd, err := lockFile(filepath.Join(dir, "live"), true)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	drop := func() { once.Do(func() { syscall.Close(fd) }) }
	t.Cleanup(drop)
	return drop
}

func TestReadsReferenceRecord(t *testing.T) {
	store, dir := oldRecord(t)
	drop := holdLife(t, dir)
	write(t, filepath.Join(dir, "stage"), "developer 12\n")
	rec, err := store.Status(testID)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id": "` + testID + `", "slug": "acme/caf\u00e9", "worktree": "/w", "pid": 2147483000, "watcher": 2147483001, ` +
		`"issue": 12, "owner": "me", "visible": true, "detached": true, "started": 1700000000000000000, ` +
		`"stage": "developer", "status": "Running", "result": "", "log": "` + dir + `/log"}`
	if rec.JSON() != want {
		t.Errorf("status line\n got %s\nwant %s", rec.JSON(), want)
	}
	if rec.Slug != "acme/café" || !rec.Live() || rec.Seen() != "12:developer" {
		t.Errorf("record %+v", rec)
	}
	var out, errs bytes.Buffer
	if handled, code := (CLI{Store: store, Stdout: &out, Stderr: &errs}).Run(context.Background(), []string{"--list"}); !handled || code != 0 {
		t.Errorf("--list: %v %d", handled, code)
	}
	if out.String() != "["+want+"]\n" {
		t.Errorf("--list printed %s", out.String())
	}
	drop()
	if rec, _ = store.Status(testID); rec.Status != StatusStale || rec.Live() {
		t.Errorf("a record without its watcher is %q", rec.Status)
	}
}

func TestEndedStatus(t *testing.T) {
	for result, want := range map[string]string{
		"": StatusInterrupted, "aborted": StatusStopped, "stop-requested": StatusStopped, "ok:merged": StatusCompleted,
		"failed:agent-failed": StatusFailed,
	} {
		store, dir := oldRecord(t)
		if result != "" {
			write(t, filepath.Join(dir, "result"), result+"\n")
		}
		write(t, filepath.Join(dir, "ended"), "")
		rec, err := store.Status(testID)
		if err != nil || rec.Status != want || rec.Live() {
			t.Errorf("result %q: %q, %v; want %q", result, rec.Status, err, want)
		}
		if err := store.Stop(testID, StopOptions{Now: true}); !errors.Is(err, ErrFinished) {
			t.Errorf("result %q: a stop answered %v", result, err)
		}
		if exists(filepath.Join(dir, "stop")) || exists(filepath.Join(dir, "now")) {
			t.Errorf("result %q: a refused stop left a mark", result)
		}
	}
}

func TestUnsafeRecordsAreRefused(t *testing.T) {
	info := func(dir string) string { return filepath.Join(dir, "info") }
	for name, spoil := range map[string]func(t *testing.T, dir string){
		"readable by others": func(t *testing.T, dir string) { must(t, os.Chmod(info(dir), 0o644)) },
		"open directory":     func(t *testing.T, dir string) { must(t, os.Chmod(dir, 0o755)) },
		"open home":          func(t *testing.T, dir string) { must(t, os.Chmod(filepath.Dir(dir), 0o755)) },
		"second name":        func(t *testing.T, dir string) { must(t, os.Link(info(dir), filepath.Join(dir, "twin"))) },
		"link": func(t *testing.T, dir string) {
			must(t, os.Rename(info(dir), filepath.Join(dir, "real")))
			must(t, os.Symlink("real", info(dir)))
		},
		"pipe": func(t *testing.T, dir string) {
			must(t, os.Remove(info(dir)))
			must(t, syscall.Mkfifo(info(dir), 0o600))
		},
		"half written": func(t *testing.T, dir string) { write(t, info(dir), `{"id": "`+testID+`", "slug": "a`) },
		"other ID": func(t *testing.T, dir string) {
			data, _ := os.ReadFile(info(dir))
			write(t, info(dir), strings.Replace(string(data), testID, strings.Repeat("0", 32), 1))
		},
		"number as a flag": func(t *testing.T, dir string) {
			data, _ := os.ReadFile(info(dir))
			write(t, info(dir), strings.Replace(string(data), "2147483000", "true", 1))
		},
		"group one": func(t *testing.T, dir string) {
			data, _ := os.ReadFile(info(dir))
			write(t, info(dir), strings.Replace(string(data), "2147483000", "1", 1))
		},
		"torn stage":   func(t *testing.T, dir string) { write(t, filepath.Join(dir, "stage"), "developer") },
		"missing lock": func(t *testing.T, dir string) { must(t, os.Remove(filepath.Join(dir, "live"))) },
	} {
		t.Run(name, func(t *testing.T) {
			store, dir := oldRecord(t)
			if len(store.List("", true)) != 1 {
				t.Fatal("the whole record is not listed")
			}
			spoil(t, dir)
			if rec, err := store.Status(testID); err == nil {
				t.Errorf("accepted: %+v", rec)
			}
			if rows := store.List("", false); len(rows) != 0 {
				t.Errorf("listed: %+v", rows)
			}
			if store.Stop(testID, StopOptions{Now: true}) == nil {
				t.Error("stopped")
			}
		})
	}
	store, _ := oldRecord(t)
	for _, id := range []string{"", "../" + testID, testID + "\n", strings.ToUpper(testID), testID[:31]} {
		if _, err := store.Status(id); !errors.Is(err, ErrInvalid) {
			t.Errorf("ID %q: %v", id, err)
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestStopMarks(t *testing.T) {
	store, dir := oldRecord(t)
	holdLife(t, dir)
	channel := filepath.Join(dir, "interrupt")
	must(t, syscall.Mkfifo(channel, 0o600))
	now, stop := filepath.Join(dir, "now"), filepath.Join(dir, "stop")

	if err := store.Stop(testID, StopOptions{Seen: "8:developer"}); !errors.Is(err, ErrFinished) {
		t.Errorf("an old card: %v", err)
	}
	// Nobody listens on the channel: the request fails and leaves no mark.
	if err := store.Stop(testID, StopOptions{Now: true}); !errors.Is(err, syscall.ENXIO) {
		t.Errorf("no watcher: %v", err)
	}
	if exists(now) || exists(stop) {
		t.Error("a failed request left a mark")
	}
	reader, err := openFD(channel, syscall.O_RDWR|syscall.O_NONBLOCK, 0)
	must(t, err)
	defer syscall.Close(reader)
	read := func() int {
		n, _ := syscall.Read(reader, make([]byte, 8))
		return n
	}
	must(t, store.Stop(testID, StopOptions{Seen: "9:admitted"}))
	must(t, store.Stop(testID, StopOptions{}))
	if !exists(stop) || exists(now) || read() > 0 {
		t.Error("a graceful stop interrupted the run")
	}
	if rec, _ := store.Status(testID); rec.Status != StatusStopRequested {
		t.Errorf("status %q", rec.Status)
	}
	// A graceful stop can be hurried, once.
	must(t, store.Stop(testID, StopOptions{Now: true}))
	must(t, store.Stop(testID, StopOptions{Now: true}))
	if !exists(now) || read() != 1 {
		t.Error("stop now did not wake the watcher exactly once")
	}
	for want, err := range map[int]error{202: nil, 403: unsafeError("x"), 409: fs.ErrNotExist, 503: syscall.EIO} {
		if code, _ := StopStatus(err); code != want {
			t.Errorf("StopStatus(%v) = %d, want %d", err, code, want)
		}
	}
}

func TestLogIsBoundedAndWhole(t *testing.T) {
	store, dir := oldRecord(t)
	var whole strings.Builder
	for i := 0; whole.Len() < 3*recordLimit; i++ {
		fmt.Fprintf(&whole, "developer %d\n", i)
	}
	write(t, filepath.Join(dir, "log"), whole.String()+"half")
	first, err := store.Log(testID)
	if err != nil || first != whole.String()[:recordLimit] {
		t.Errorf("Log returned %d bytes, %v", len(first), err)
	}
	var got strings.Builder
	offset := int64(0)
	for {
		text, next, err := store.LogFrom(testID, offset)
		must(t, err)
		if next == offset {
			break
		}
		if len(text) > recordLimit || !strings.HasSuffix(text, "\n") {
			t.Fatalf("a read of %d bytes ends in %q", len(text), text[len(text)-1:])
		}
		got.WriteString(text)
		offset = next
	}
	if got.String() != whole.String() {
		t.Error("following the log lost or repeated a line")
	}
	write(t, filepath.Join(dir, "log"), whole.String()+"half a line\n")
	if text, _, _ := store.LogFrom(testID, offset); text != "half a line\n" {
		t.Errorf("the finished line reads %q", text)
	}
	if _, _, err := store.LogFrom(testID, 1<<30); err == nil {
		t.Error("an offset past the end was accepted")
	}
}

func TestHistoryIsBounded(t *testing.T) {
	store := Store{Home: t.TempDir()}
	base, err := store.root(true)
	must(t, err)
	var ids []string
	for i := 0; i < 15; i++ {
		id := fmt.Sprintf("%032x", i+1)
		ids = append([]string{id}, ids...)
		must(t, indexLive(base, id))
		must(t, indexEnded(base, id))
	}
	text, err := fileText(filepath.Join(base, "recent"))
	must(t, err)
	if text != strings.Join(ids[:recentRuns], "\n") {
		t.Errorf("recent holds %q", text)
	}
	left, _ := os.ReadDir(filepath.Join(base, "active"))
	if len(left) != 0 {
		t.Errorf("%d ended runs are still active", len(left))
	}
}

func TestEndResult(t *testing.T) {
	for want, end := range map[string]End{
		"ok:merged":              {StopLine: "stop merged pr=4"},
		"ok:bookkeeping-pending": {StopLine: "stop merged pr=4 reason=bookkeeping-pending steps=board"}, // #1755
		"ok:merge-failed":        {StopLine: "stop merged pr=4 reason=merge-failed recovery=unverified"},
		"ok:finished":            {StopLine: "stop something else"},
		"ok:ask-owner":           {StopLine: "stop action=ask-owner issue=4"},
		"ok:ci-pending":          {StopLine: "stop action=wait reason=ci-pending pr=4"},
		"failed:provider-failed": {StopLine: "stop reason=provider-failed rc=75 text=$(id)", ExitStatus: 1},
		"stop-requested":         {StopLine: "stop reason=stop-requested"},
		"failed:agent-failed":    {Failure: "agent-failed", ExitStatus: 1},
		"failed:driver-exited":   {ExitStatus: 1},
	} {
		if got := end.Result(false); got != want {
			t.Errorf("%+v: %q, want %q", end, got, want)
		}
		if got := end.Result(true); got != "aborted" {
			t.Errorf("%+v after a stop now: %q", end, got)
		}
	}
	if line := runnerFailure([]byte("Error: secret-token was refused, please log in: 401 Unauthorized")); strings.Contains(line, "secret") ||
		!strings.Contains(line, "noninteractive") {
		t.Errorf("runner failure logs %q", line)
	}
}

func TestUsage(t *testing.T) {
	for _, one := range []struct {
		args    string
		handled bool
		status  int
		out     string
	}{
		{"--issue 9 --max-iterations 3", false, 0, ""},
		{"--status", false, 0, ""},
		{"--stop not-an-id", true, 2, "stop reason=usage\n"},
		{"--stop --now extra", true, 2, "stop reason=usage\n"},
		{"--detach", true, 2, "stop reason=usage\n"},
		{"--detach --issue 0", true, 2, "stop reason=usage\n"},
		{"--detach --issue 9 --wait-retry", true, 2, "stop reason=usage\n"},
		{"--detach --issue 9 --lane /nowhere/at/all", true, 2, "stop reason=usage\n"},
		{"--detach --lane auto --refill 1,2", true, 2, "stop reason=usage\n"},
	} {
		var out, errs bytes.Buffer
		handled, status := CLI{Store: Store{Home: t.TempDir()}, Stdout: &out, Stderr: &errs}.Run(context.Background(), strings.Fields(one.args))
		if handled != one.handled || status != one.status || out.String() != one.out {
			t.Errorf("run %s: %v %d %q", one.args, handled, status, out.String())
		}
	}
	var out, errs bytes.Buffer
	if _, status := (CLI{Store: Store{Home: t.TempDir()}, Stdout: &out, Stderr: &errs}).Run(context.Background(),
		[]string{"--status", testID}); status != 1 || !strings.HasPrefix(errs.String(), "run control unavailable: ") {
		t.Errorf("an unknown run: %d %q", status, errs.String())
	}
}

// ── real processes ──────────────────────────────────────────────────────────

func TestDetachedRun(t *testing.T) {
	c := newClone(t, filepath.Join(t.TempDir(), "home"))
	rec := c.detach(t, 9, "")
	if rec.Status != StatusRunning || !rec.Detached || rec.Stage != "validator" || rec.Issue != 9 || rec.Worktree != c.dir {
		t.Fatalf("record %+v", rec)
	}
	mine, _ := inspectProcess(os.Getpid())
	proc, _ := inspectProcess(rec.PID)
	if proc.PGID != rec.PID || proc.PGID == mine.PGID {
		t.Errorf("the driver is in group %d", proc.PGID)
	}
	_, err := c.store.Detach(context.Background(), DetachOptions{Program: []string{c.talos, "run"}, Issue: 9,
		MaxIterations: 1, Dir: c.dir, Env: c.env("")})
	if err == nil || err.Error() != "stop reason=issue-already-running" {
		t.Errorf("a second run of the issue: %v", err)
	}
	must(t, c.store.Stop(rec.ID, StopOptions{}))
	time.Sleep(300 * time.Millisecond)
	if got := c.status(t, rec.ID); got.Status != StatusStopRequested || !alive(rec.PID) {
		t.Errorf("a graceful stop cut the stage: %+v", got)
	}
	write(t, filepath.Join(c.marks, "release"), "")
	until(t, "the run stopped", func() bool { return !c.status(t, rec.ID).Live() && !alive(rec.Watcher) })
	if got := c.status(t, rec.ID); got.Status != StatusStopped || got.Result != "stop-requested" {
		t.Errorf("ended as %q, %q", got.Status, got.Result)
	}
	if log, _ := c.store.Log(rec.ID); log != "admitted 9\nvalidator 9\nstop-requested\n" {
		t.Errorf("log %q", log)
	}
	if info, err := os.Stat(rec.Log); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("log mode %v, %v", info, err)
	}
	if rows := c.store.List("acme/app", true); len(rows) != 1 || rows[0].ID != rec.ID {
		t.Errorf("recent runs %+v", rows)
	}
}

func TestStopNowEndsOnlyThatRun(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	a, b := newClone(t, home), newClone(t, home)
	one, two := a.detach(t, 9, "child"), b.detach(t, 9, "")
	child, err := strconv.Atoi(a.mark("child"))
	must(t, err)
	must(t, a.store.Stop(one.ID, StopOptions{Now: true}))
	until(t, "the run and its child ended", func() bool { return !alive(one.PID) && !alive(child) && !alive(one.Watcher) })
	if got := a.status(t, one.ID); got.Status != StatusStopped || got.Result != "aborted" {
		t.Errorf("ended as %q, %q", got.Status, got.Result)
	}
	if !strings.Contains(a.page(t), "- Stopped: aborted") {
		t.Errorf("status file:\n%s", a.page(t))
	}
	if got := b.status(t, two.ID); got.Status != StatusRunning || !alive(two.PID) {
		t.Errorf("the other run is %q", got.Status)
	}
}

func TestStopNowKillsWhatIgnoresTerm(t *testing.T) {
	if testing.Short() {
		t.Skip("waits ten seconds for the escalation")
	}
	c := newClone(t, filepath.Join(t.TempDir(), "home"))
	rec := c.detach(t, 9, "stubborn")
	must(t, c.store.Stop(rec.ID, StopOptions{Now: true}))
	time.Sleep(2 * time.Second)
	if got := c.status(t, rec.ID); got.Status != StatusStopRequested {
		t.Errorf("before the escalation the run is %q", got.Status)
	}
	until(t, "the run was killed", func() bool { return !alive(rec.PID) && !alive(rec.Watcher) })
	until(t, "the group is gone", func() bool { return c.status(t, rec.ID).Status == StatusStopped })
	if got := c.status(t, rec.ID); got.Result != "aborted" {
		t.Errorf("result %q", got.Result)
	}
}

func TestDeadDriverIsInterrupted(t *testing.T) {
	c := newClone(t, filepath.Join(t.TempDir(), "home"))
	rec := c.detach(t, 9, "crash")
	write(t, filepath.Join(c.marks, "kill-driver"), "")
	until(t, "the watcher recorded it", func() bool { return !alive(rec.Watcher) })
	if got := c.status(t, rec.ID); got.Status != StatusInterrupted || got.Result != "" {
		t.Errorf("ended as %q, %q", got.Status, got.Result)
	}
	page := c.page(t)
	resume := "cd " + c.dir + " && " + c.talos + " run --detach --issue 9 --max-iterations 3"
	if !strings.Contains(page, "- Stopped: interrupted") || !strings.Contains(page, resume) {
		t.Errorf("status file without the end or %q:\n%s", resume, page)
	}
	if strings.Index(page, "- Before any restart") > strings.Index(page, "- Resume, only after that check") {
		t.Error("the restart comes before the check")
	}
	// The dead run's record does not hold the checkout, and nothing restarted it.
	if rows := c.store.List("", false); len(rows) != 1 {
		t.Errorf("runs %+v", rows)
	}
	if used := inUse(runRecord(filepath.Join(c.dir, ".git", "talos"), c.dir), os.Getpid()); used != nil {
		t.Errorf("the checkout is %v", used)
	}
}

func TestDeadWatcherAndDriver(t *testing.T) {
	c := newClone(t, filepath.Join(t.TempDir(), "home"))
	rec := c.detach(t, 9, "crash")
	write(t, filepath.Join(c.marks, "kill-watcher"), "")
	// On Linux the thread-group leader can be a zombie while another
	// thread still holds the watcher's live lock. Wait for both proofs
	// before killing the driver, so no watcher can write its end.
	until(t, "the watcher left and released its live lock", func() bool {
		return !alive(rec.Watcher) && !c.status(t, rec.ID).Live()
	})
	write(t, filepath.Join(c.marks, "kill-driver"), "")
	until(t, "both are gone", func() bool { return !alive(rec.PID) && !alive(rec.Watcher) })
	if got := c.status(t, rec.ID); got.Status != StatusStale || got.Live() {
		t.Errorf("status %q", got.Status)
	}
	if strings.Contains(c.page(t), "- Stopped:") {
		t.Error("nobody was left to write the end")
	}
	text, err := Handoff{Dir: filepath.Join(c.dir, ".git", "talos")}.Show()
	if err != nil || !strings.Contains(text, "- Stopped: interrupted") || !strings.Contains(c.page(t), "- Stopped: interrupted") {
		t.Errorf("the next read shows %v\n%s", err, text)
	}
}

func TestNoControlNoRun(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	c := newClone(t, home)
	must(t, os.MkdirAll(filepath.Join(home, "run-control"), 0o755))
	must(t, os.Chmod(filepath.Join(home, "run-control"), 0o755))
	_, err := c.store.Detach(context.Background(), DetachOptions{Program: []string{c.talos, "run"}, Issue: 9,
		MaxIterations: 1, Dir: c.dir, Env: c.env("")})
	if !errors.Is(err, fs.ErrPermission) || c.mark("started") != "" {
		t.Errorf("an open home: %v", err)
	}
	// A driver that ends before its admission is named by its own reason.
	must(t, os.Chmod(filepath.Join(home, "run-control"), 0o700))
	script := filepath.Join(c.marks, "refuses")
	must(t, os.WriteFile(script, []byte("#!/bin/sh\necho 'stop reason=config-invalid'\nexit 1\n"), 0o700))
	_, err = c.store.Detach(context.Background(), DetachOptions{Program: []string{script}, Issue: 9, MaxIterations: 1, Dir: c.dir})
	var refused *NotAdmitted
	if !errors.As(err, &refused) || refused.Reason != "config-invalid" {
		t.Errorf("a refused start: %v", err)
	}
	// A run ID that is not this driver's own is no admission.
	must(t, os.WriteFile(script, []byte("#!/bin/sh\necho run_id="+testID+"\nexit 1\n"), 0o700))
	if run, err := c.store.Detach(context.Background(), DetachOptions{Program: []string{script}, Issue: 9, MaxIterations: 1,
		Dir: c.dir}); err == nil {
		t.Errorf("a forged admission was believed: %+v", run)
	}
}

func TestStopCheckout(t *testing.T) {
	c := newClone(t, filepath.Join(t.TempDir(), "home"))
	ctx, state := context.Background(), filepath.Join(c.dir, ".git", "talos")
	record := runRecord(state, c.dir)
	must(t, os.MkdirAll(filepath.Dir(record), 0o700))
	stop := func() (CheckoutStop, string) {
		out, err := c.store.StopCheckout(ctx, c.dir, 3*time.Second, nil, AbortHooks{})
		must(t, err)
		return out, strings.Join(out.Lines(), "\n")
	}
	if out, line := stop(); line != "stop=none" || out.ExitStatus() != 1 {
		t.Errorf("no run: %q, exit %d", line, out.ExitStatus())
	}

	// A record that names a process which is no run: it lives on.
	other := exec.Command("sleep", "300")
	other.Dir = c.dir
	other.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	must(t, other.Start())
	defer func() {
		other.Process.Kill()
		other.Wait()
	}()
	write(t, record, fmt.Sprintf("%d %d\n", other.Process.Pid, other.Process.Pid))
	if _, line := stop(); line != "stop=none" || !alive(other.Process.Pid) {
		t.Errorf("a reused number: %q", line)
	}

	driver := exec.Command(c.talos, "run", "--issue", "9")
	driver.Dir, driver.Env = c.dir, c.env("child")
	must(t, driver.Start())
	exited := make(chan struct{})
	go func() {
		driver.Wait()
		close(exited)
	}()
	defer func() {
		write(t, filepath.Join(c.marks, "release"), "")
		<-exited
	}()
	until(t, "the stage started", func() bool { return c.mark("started") != "" || c.mark("error") != "" })
	if c.mark("error") != "" {
		t.Fatal(c.mark("error"))
	}
	pid, id := driver.Process.Pid, c.mark("started")
	c.settle(t, id)
	child, err := strconv.Atoi(c.mark("child"))
	must(t, err)
	if text, _ := os.ReadFile(record); string(text) != fmt.Sprintf("%d %d\n", pid, pid) {
		t.Errorf("run record %q", text)
	}
	if used := inUse(record, os.Getpid()); used == nil || used.Reason != fmt.Sprintf("claimed pid=%d", pid) || used.Free != stopCommand {
		t.Errorf("the checkout is %+v", used)
	}

	// The same number with another birth is another process: nothing is signalled.
	birth, err := os.ReadFile(birthRecord(record))
	must(t, err)
	write(t, birthRecord(record), fmt.Sprintf("%d another-birth\n", pid))
	if out, _ := stop(); len(out.Aborted) != 0 || !alive(pid) || !alive(child) {
		t.Errorf("a run with another birth: %+v", out)
	}
	write(t, birthRecord(record), string(birth))

	released := 0
	hooks := AbortHooks{ReleaseLeases: func(_ context.Context, pid int) error {
		released = pid
		return nil
	}}
	out, err := c.store.StopCheckout(ctx, c.dir, 3*time.Second, nil, hooks)
	must(t, err)
	if line := strings.Join(out.Lines(), "\n"); line != fmt.Sprintf("stop=aborted pid=%d", pid) || out.ExitStatus() != 0 {
		t.Errorf("stop now: %q, notes %q", line, out.Notes)
	}
	until(t, "the driver and its child ended", func() bool { return !alive(pid) && !alive(child) })
	if released != pid || exists(record) || exists(birthRecord(record)) {
		t.Errorf("leases released for %d, record left: %v", released, exists(record))
	}
	until(t, "the watcher closed the record", func() bool { return c.status(t, id).Status == StatusStopped })
	if !strings.Contains(c.page(t), "- Stopped: aborted") {
		t.Errorf("status file:\n%s", c.page(t))
	}
	if !alive(other.Process.Pid) {
		t.Error("a process outside the run was signalled")
	}
}

func TestStageHoldsCheckout(t *testing.T) {
	record := runRecord(t.TempDir(), "/w")
	must(t, os.MkdirAll(filepath.Dir(record), 0o700))
	stage := exec.Command("sleep", "300")
	stage.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	must(t, stage.Start())
	pid := stage.Process.Pid
	defer func() {
		stage.Process.Kill()
		stage.Wait()
	}()
	proc, _ := inspectProcess(pid)
	path := strings.TrimSuffix(record, ".pid") + fmt.Sprintf(".stage.%d.1700000000.5", pid)
	write(t, path, proc.StageBirth+"\n")
	if used := inUse(record, os.Getpid()); used == nil || used.Reason != fmt.Sprintf("claimed pgid=%d", pid) {
		t.Errorf("a live stage: %v", used)
	}
	write(t, path, "not a birth\n")
	if inUse(record, os.Getpid()) == nil {
		t.Error("an unreadable birth freed the checkout")
	}
	old := "00000000-0000-0000-0000-000000000000/1"
	if psBirth.MatchString(proc.StageBirth) {
		old = "Mon_Jan_1_00:00:00_2001"
	}
	write(t, path, old+"\n")
	if used := inUse(record, os.Getpid()); used != nil || exists(path) {
		t.Errorf("a reused number holds the checkout: %v", used)
	}
}

// ── the repo-wide request and the status file ───────────────────────────────

func TestStopRequest(t *testing.T) {
	state := t.TempDir()
	before := time.Now().UnixNano()
	d := &Driver{state: state, since: before}
	if d.StopPending() {
		t.Error("no request, but one is pending")
	}
	must(t, RequestStop(state))
	if !d.StopPending() {
		t.Error("the request does not reach a run that was there")
	}
	if StopRequested(state, time.Now().UnixNano()) {
		t.Error("the request reaches a run that started later")
	}
	if !exists(stopFile(state)) {
		t.Error("the request was taken away from the other runs")
	}
	write(t, stopFile(state), "soon\n")
	if d.StopPending() {
		t.Error("a torn request counts")
	}
}

func put(t *testing.T, h Handoff, c Checkpoint) {
	t.Helper()
	if err := h.Put(c); err != nil {
		t.Fatal(err)
	}
}

func TestHandoffKeepsWhatMatters(t *testing.T) {
	h := Handoff{Dir: t.TempDir(), Program: []string{"/opt/it's/talos", "run"}}
	var wait sync.WaitGroup
	for n := 1; n <= 20; n++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			if err := h.Put(Checkpoint{Since: int64(n), Mode: "issue", Issue: n, Stage: "qa"}); err != nil {
				t.Error(err)
			}
		}()
	}
	wait.Wait()
	put(t, h, Checkpoint{Since: 50, Issue: 50, Stage: "qa", WIP: "unsaved", Result: "failed:agent-failed"})
	for n := 100; n < 140; n++ {
		put(t, h, Checkpoint{Since: int64(n), Issue: n, Stage: "qa", WIP: "clean", Result: "ok:none"})
	}
	records, usable, err := h.load()
	if err != nil || !usable || len(records) != 33 {
		t.Fatalf("%d records, usable %v, %v", len(records), usable, err)
	}
	seen := map[int64]bool{}
	for _, r := range records {
		seen[r.since] = true
	}
	for n := int64(1); n <= 20; n++ {
		if !seen[n] {
			t.Errorf("live run %d was dropped", n)
		}
	}
	if !seen[50] {
		t.Error("a quiet end pushed out one that needs a look")
	}
	text, err := h.Show()
	must(t, err)
	if !strings.Contains(text, `'/opt/it'"'"'s/talos' run --handoff`) {
		t.Error("the command is not quoted for a shell")
	}
}

func TestHandoffNamesTurnLimit(t *testing.T) {
	t.Run("AC5 the handoff names the turn limit and its next action", func(t *testing.T) {
		h := Handoff{Dir: t.TempDir(), Program: []string{"talos", "run"}}
		put(t, h, Checkpoint{Since: 1, Issue: 7, Stage: "developer", WIP: "clean", Result: "failed:turn-limit",
			Detail: "rc=1 runner=claude model=m-1 attempt=2 elapsed_s=12 turns=91 limit=90"})
		put(t, h, Checkpoint{Since: 2, Issue: 8, Stage: "developer", WIP: "clean", Result: "failed:agent-failed"})
		text, err := h.Show()
		must(t, err)
		for _, want := range []string{"- Stopped: failed, reason turn-limit", "91 turns reported, limit 90",
			"runner claude, model m-1, attempt 2, 12 s", "Raise `--max-turns` in that runner's profile args", "Talos never raises it by itself"} {
			if !strings.Contains(text, want) {
				t.Errorf("the status file lacks %q:\n%s", want, text)
			}
		}
		if n := strings.Count(text, "Turn limit:"); n != 1 {
			t.Errorf("the cause shows %d times; a later failure of another kind must not share it:\n%s", n, text)
		}
		records, usable, err := h.load()
		if err != nil || !usable || len(records) != 2 {
			t.Fatalf("the detail does not round-trip: %d %v %v", len(records), usable, err)
		}
		if err := h.Put(Checkpoint{Since: 2, Issue: 8, Stage: "developer", Result: "failed:turn-limit", Detail: "turns=3 $(id)"}); err == nil {
			t.Error("a detail with other words was kept")
		}
	})
}

func TestHandoffShowsTheDeveloperBrief(t *testing.T) {
	briefs := map[int]Brief{
		7: {WIP: "saved refs/talos/wip/7/developer abc", Evidence: "AC1: go test ./p rc=0", Pending: "the parser", Next: "run the parser test"},
		8: {Reason: "spec-changed", WIP: "saved", Pending: "SECRET-PENDING-TEXT"},
		9: {Reason: "none"},
	}
	h := Handoff{Dir: t.TempDir(), Program: []string{"talos", "run"}, Brief: func(issue int) Brief { return briefs[issue] }}
	for i, issue := range []int{7, 8, 9} {
		put(t, h, Checkpoint{Since: int64(i + 1), Issue: issue, Stage: "developer", WIP: "clean", Result: "failed:turn-limit"})
	}
	text, err := h.Show()
	must(t, err)
	t.Run("AC9 the turn-limit page lines stay as they are", func(t *testing.T) {
		for _, want := range []string{"- Stopped: failed, reason turn-limit", "Talos never raises it by itself"} {
			if !strings.Contains(text, want) {
				t.Errorf("the page lacks %q", want)
			}
		}
	})
	t.Run("AC6 a compatible brief shows its status, evidence, pending work and next step as code", func(t *testing.T) {
		for _, want := range []string{"      unfinished work: saved refs/talos/wip/7/developer abc", "      last check: AC1: go test ./p rc=0",
			"      pending: the parser", "      next safe step: run the parser test"} {
			if !strings.Contains(text, want) {
				t.Errorf("the page lacks %q:\n%s", want, text)
			}
		}
	})
	t.Run("AC6 an incompatible brief is named by its reason and not shown, a missing one says none", func(t *testing.T) {
		for _, want := range []string{"- Developer brief: not used, reason spec-changed", "- Developer brief: none"} {
			if !strings.Contains(text, want) {
				t.Errorf("the page lacks %q:\n%s", want, text)
			}
		}
		if strings.Contains(text, "SECRET-PENDING-TEXT") {
			t.Error("the page shows an incompatible brief")
		}
	})
}

func TestHandoffRefusesWhatItCannotTrust(t *testing.T) {
	h := Handoff{Dir: t.TempDir()}
	path := h.path(HandoffName)
	put(t, h, Checkpoint{Since: 1, Issue: 7, Stage: "qa"})
	put(t, h, Checkpoint{Since: 2, Issue: 8, Stage: "qa"})
	before, _ := os.ReadFile(path)
	for _, c := range []Checkpoint{{Since: 3, Result: "ok:some text"}, {Since: 3, Stage: "$(id)"}, {Since: 3, Run: "token"}, {Since: 3, Issue: -1}} {
		if err := h.Put(c); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", c, err)
		}
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Error("a refused write changed the file")
	}
	write(t, path, strings.Replace(string(before), `"stage": "qa"`, `"stage": "qa; rm -rf /"`, 1))
	var notice bytes.Buffer
	h.Notice = &notice
	text, err := h.Show()
	must(t, err)
	if !strings.Contains(notice.String(), "unusable records dropped") || strings.Contains(text, "rm -rf") {
		t.Errorf("a changed record: notice %q\n%s", notice.String(), text)
	}
	if records, _, _ := h.load(); len(records) != 1 {
		t.Errorf("%d records are left", len(records))
	}
	victim := filepath.Join(t.TempDir(), "victim")
	write(t, victim, "keep\n")
	must(t, os.Remove(path))
	must(t, os.Symlink(victim, path))
	if h.Put(Checkpoint{Since: 9}) == nil {
		t.Error("a link was accepted")
	}
	if data, _ := os.ReadFile(victim); string(data) != "keep\n" {
		t.Error("a link was written through")
	}
}

func TestHandoffReadsReferenceFile(t *testing.T) {
	h := Handoff{Dir: t.TempDir()}
	// The last line as v0.29.0 writes it, of a run on another machine.
	line := `[{"pid": 4242, "since": 5, "birth": "x-1", "where": "elsewhere pid:[1]", "mode": "refill", "root": "/r", "home": "auto", ` +
		`"max": 3, "retry": false, "detach": false, "run": "", "issue": 61, "pr": 0, "stage": "qa", "lane": "", "tree": "", ` +
		`"wip": "unknown", "parked": [[81, "set-aside", true]], "settled": false, "time": 1700000000, "refill": [62, 63], "result": ""}]`
	write(t, h.path(HandoffName), "# Talos run status\n\n"+handoffMark+line+" -->\n")
	records, usable, err := h.load()
	if err != nil || !usable || len(records) != 1 {
		t.Fatalf("%d records, usable %v, %v", len(records), usable, err)
	}
	if got := encodeHand(records); got != line {
		t.Errorf("written back as %s", got)
	}
	text, err := h.Show()
	must(t, err)
	if !strings.Contains(text, "## Not verified") || !strings.Contains(text, "(elsewhere)") || strings.Contains(text, "Resume") {
		t.Errorf("a run of another machine:\n%s", text)
	}
}

func TestHandoffWork(t *testing.T) {
	h := Handoff{Dir: t.TempDir()}
	saved := func(c Checkpoint) handRecord {
		t.Helper()
		c.Since = 700
		put(t, h, c)
		records, _, err := h.load()
		must(t, err)
		return records[0]
	}
	saved(Checkpoint{Issue: 81, Stage: "developer", WIP: "unknown"})
	saved(Checkpoint{Stage: "wait-provider-quota", WIP: "unknown", Kept: "1"})
	saved(Checkpoint{WIP: "clean", Kept: "1"})
	if r := saved(Checkpoint{WIP: "saved"}); r.wip != "saved" {
		t.Fatalf("work %q", r.wip)
	}
	if r := saved(Checkpoint{Issue: 82, Stage: "developer", WIP: "unknown"}); len(r.parked) != 1 || r.parked[0] != (parkedIssue{81, "set-aside", true}) {
		t.Errorf("parked %+v", r.parked)
	}
	saved(Checkpoint{Stage: "ci", WIP: "saved"})
	if r := saved(Checkpoint{WIP: "clean"}); r.wip != "saved" {
		t.Errorf("saved work became %q", r.wip)
	}
	if r := saved(Checkpoint{WIP: "unknown", Result: "interrupted"}); r.wip != "mixed" {
		t.Errorf("an interruption over saved work is %q", r.wip)
	}
	// A merge that may have happened is looked up, never repeated.
	r := handRecord{pid: 5, mode: "issue", issue: 64, pr: 90, stage: "merge", wip: "clean", result: "interrupted"}
	text := strings.Join(h.entry(&r), "\n")
	if !strings.Contains(text, "PR #90 may have been merged") || strings.Contains(text, "Resume") {
		t.Errorf("an unclear merge:\n%s", text)
	}
	r = handRecord{pid: 5, mode: "refill", issue: 70, refill: []int{99}, stage: "qa", wip: "clean", result: "failed:max-fix-attempts"}
	text = strings.Join(h.entry(&r), "\n")
	if !strings.Contains(text, "has to settle #70") || !strings.Contains(text, "--refill 99\n") {
		t.Errorf("an issue on hold:\n%s", text)
	}
}

func TestProjectSlug(t *testing.T) {
	for _, one := range [][7]string{
		{"github", "", "git@github.com:acme/app.git", "", "", "/w/x", "acme/app"},
		{"github", "acme/other", "https://user:pw@github.com/acme/app", "", "", "/w/x", "acme/other"},
		{"gitlab", "", "https://gitlab.com/group/sub/app.git", "", "", "/w/x", "group/sub/app"},
		{"azure", "", "https://dev.azure.com/org/My%20Project/_git/app", "", "", "/w/x", "org/My-Project/app"},
		{"azure", "", "git@ssh.dev.azure.com:v3/org/proj/app", "", "", "/w/x", "org/proj/app"},
		{"azure", "app", "", "https://me@dev.azure.com/org/", "proj", "/w/x", "org/proj/app"},
		{"file", "", "", "", "", "/w/x", "x"},
	} {
		if got := ProjectSlug(one[0], one[1], one[2], one[3], one[4], one[5]); got != one[6] {
			t.Errorf("%v: %q", one[:6], got)
		}
	}
}

// TestRunnerFailedNamesTheRoleOnly1724: the class line carries the stage's role
// and nothing of its text; a role that is not one plain word is left out.
func TestRunnerFailedNamesTheRoleOnly1724(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "log"), "")
	d := &Driver{dir: dir, detached: true}
	must(t, d.RunnerFailed("security", []byte("open /k: permission denied SECRET-1724\n")))
	must(t, d.RunnerFailed("x y\nforged", []byte("Please run /login SECRET-1724")))
	must(t, (&Driver{dir: dir}).RunnerFailed("qa", []byte("permission denied")))
	data, err := os.ReadFile(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	want := "role=security runner permission denied; check executable and checkout access\n" +
		"runner requires noninteractive authentication; check this profile before retrying\n"
	if string(data) != want {
		t.Errorf("log %q", data)
	}
}

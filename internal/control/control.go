// Package control is the local run control of the Talos driver: the private
// records of live and recent runs under <TALOS_HOME>/run-control, the watcher
// that outlives its driver, detached admission, and stop requests.
//
// It keeps the on-disk format of Talos v0.29.0 (scripts/talos_runs.py), so
// either implementation can list, read and stop the runs of the other. There is
// no daemon and nothing here restarts a run: one watcher per live driver sleeps
// in the kernel on the driver's exit and on an interrupt channel, and leaves
// with it.
//
// Only a watcher that is a member of the driver's own process group interrupts a
// run by ID. A number read from a record is never signalled.
package control

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"
)

// The status words of a record. Only the first two are live. Interrupted is a
// driver that died without a result while its watcher looked on; Stale is a
// record whose watcher is gone too. Neither is ever shown as finished.
const (
	StatusRunning       = "Running"
	StatusStopRequested = "Stop requested"
	StatusStopped       = "Stopped"
	StatusCompleted     = "Completed"
	StatusFailed        = "Failed"
	StatusInterrupted   = "Interrupted"
	StatusStale         = "Stale"
	StatusStopFailed    = "Stop failed"
)

// The environment of a run, as v0.29.0 names it.
const (
	EnvHome      = "TALOS_HOME"
	EnvDetached  = "TALOS_DETACHED"
	EnvLaneStop  = "TALOS_LANE_STOP"
	EnvStopGrace = "TALOS_STOP_GRACE_S"
)

// UnavailableLine is what a detached driver prints on stdout before it exits 1
// when Start could not give it independent control.
const UnavailableLine = "stop reason=control-unavailable check=private-home-and-pidfd-or-kqueue"

const (
	recordLimit   = 16384            // what is read of any record, and of the log at a time
	recentRuns    = 12               // ended runs that List still names
	interruptWait = 10 * time.Second // between TERM and KILL
	readyWait     = 10 * time.Second // for the watcher's answer
	watchEnv      = "TALOS_RUN_WATCH"
	readyFD       = 3
	// The descriptor on which a detached driver holds its issue's reservation. It
	// is above the ones os/exec hands out, so it stays open in every child too.
	reservationFD = 20
)

var (
	// ErrInvalid is a wrong ID or a record that cannot be believed.
	ErrInvalid = errors.New("invalid run")
	// ErrFinished is a stop for a run that is not live, or a card that shows an
	// older issue or stage than the run is on.
	ErrFinished = errors.New("stale or finished run")
	// ErrUnavailable wraps every reason Start could not set up control.
	ErrUnavailable = errors.New("run control unavailable")
	// ErrAborted is the cause of a Signals context after a stop now, ErrInterrupted
	// after an interrupt from the terminal.
	ErrAborted     = errors.New("run aborted")
	ErrInterrupted = errors.New("run interrupted")

	runID      = regexp.MustCompile(`^[a-f0-9]{32}$`)
	stageWord  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,79}$`)
	admitted   = regexp.MustCompile(`^run_id=([a-f0-9]{32})\n$`)
	stopReason = regexp.MustCompile(`\breason=([a-z][a-z0-9-]{0,63})\b`)
	endReason  = regexp.MustCompile(`(?:^|\s)reason=([a-z][a-z0-9-]*)`)
	digits     = regexp.MustCompile(`^[0-9]+$`)
)

// refusal is an error with the reference's own words and a kind to test for:
// fs.ErrPermission, ErrInvalid or ErrFinished.
type refusal struct {
	text string
	kind error
}

func (r *refusal) Error() string { return r.text }
func (r *refusal) Unwrap() error { return r.kind }

func unsafeError(text string) error { return &refusal{text, fs.ErrPermission} }

// process is one live or dead process as the platform files read it. Birth is
// the form the status file keeps, StageBirth the one of the stage records; both
// are empty when the start time cannot be told.
type process struct {
	PID, PPID, PGID   int
	Zombie            bool
	Birth, StageBirth string
}

// Store is the run-control directory of one Talos home, an absolute path.
type Store struct {
	Home string
}

// DefaultStore is the store of $TALOS_HOME, else ~/.talos.
func DefaultStore() (Store, error) {
	home, err := homeOf(os.Getenv(EnvHome))
	return Store{Home: home}, err
}

func homeOf(named string) (string, error) {
	if named != "" {
		return filepath.Abs(named)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		who, lookup := user.Current()
		if lookup != nil || who.HomeDir == "" {
			return "", err
		}
		home = who.HomeDir
	}
	return filepath.Abs(filepath.Join(home, ".talos"))
}

func (s Store) base() string { return filepath.Join(s.Home, "run-control") }

func (s Store) root(create bool) (string, error) {
	base := s.base()
	if !filepath.IsAbs(s.Home) {
		return "", &refusal{"the Talos home must be an absolute path", ErrInvalid}
	}
	return base, private(base, create)
}

// private accepts only a real directory of this user with mode 0700.
func private(path string, create bool) error {
	if create {
		if err := os.MkdirAll(path, 0o700); err != nil {
			return err
		}
	}
	var info syscall.Stat_t
	if err := syscall.Lstat(path, &info); err != nil {
		return &os.PathError{Op: "lstat", Path: path, Err: err}
	}
	if info.Mode&syscall.S_IFMT != syscall.S_IFDIR || int(info.Uid) != os.Getuid() || info.Mode&0o7777 != 0o700 {
		return unsafeError("run directory must be private (0700) and owned by you")
	}
	return nil
}

func openFD(path string, flags int, mode uint32) (int, error) {
	for {
		fd, err := syscall.Open(path, flags|syscall.O_CLOEXEC, mode)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return -1, &os.PathError{Op: "open", Path: path, Err: err}
		}
		return fd, nil
	}
}

// ownFile accepts only a regular file of this user with one name and none of the
// <forbidden> permission bits.
func ownFile(fd int, forbidden uint32, text string) error {
	var info syscall.Stat_t
	if err := syscall.Fstat(fd, &info); err != nil {
		return os.NewSyscallError("fstat", err)
	}
	if info.Mode&syscall.S_IFMT != syscall.S_IFREG || int(info.Uid) != os.Getuid() || info.Nlink != 1 ||
		uint32(info.Mode)&forbidden != 0 {
		return unsafeError(text)
	}
	return nil
}

// openPrivate opens a record for reading: never through a link, never waiting on
// a FIFO that was put in its place.
func openPrivate(path string) (*os.File, error) {
	fd, err := openFD(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if err := ownFile(fd, 0o077, "unsafe run record"); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

func fileText(path string) (string, error) {
	file, err := openPrivate(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, recordLimit))
	if err != nil {
		return "", err
	}
	if len(data) == recordLimit { // the limit can cut a character in two
		for i := 1; i < utf8.UTFMax && !utf8.Valid(data); i++ {
			data = data[:len(data)-1]
		}
	}
	if !utf8.Valid(data) {
		return "", &refusal{"run record is not UTF-8 text", ErrInvalid}
	}
	return string(data), nil
}

func flock(fd, how int) error {
	for {
		err := syscall.Flock(fd, how)
		if err != syscall.EINTR {
			return os.NewSyscallError("flock", err)
		}
	}
}

// lockFile takes the lock on <path> without waiting: exclusive when it may
// create the file, shared when it only asks who holds it. A lock held elsewhere
// is syscall.EWOULDBLOCK.
func lockFile(path string, create bool) (int, error) {
	flags, how := syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, syscall.LOCK_SH
	if create {
		flags, how = flags|syscall.O_CREAT, syscall.LOCK_EX
	}
	fd, err := openFD(path, flags, 0o600)
	if err != nil {
		return -1, err
	}
	if err = ownFile(fd, 0o077, "unsafe lock"); err == nil {
		err = flock(fd, how|syscall.LOCK_NB)
	}
	if err != nil {
		syscall.Close(fd)
		return -1, err
	}
	return fd, nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func touch(path string, flags int) error {
	fd, err := openFD(path, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|flags, 0o600)
	if err != nil {
		return err
	}
	return syscall.Close(fd)
}

// replaceFile puts <text> at <path> in one step: a reader sees the old file or
// the whole new one.
func replaceFile(temp, path, text string) error {
	if err := os.Remove(temp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	file, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(text)
	if done := file.Close(); err == nil {
		err = done
	}
	if err == nil {
		err = os.Rename(temp, path)
	}
	if err != nil {
		os.Remove(temp)
	}
	return err
}

func appendLog(dir, line string) error {
	path := filepath.Join(dir, "log")
	fd, err := openFD(path, syscall.O_WRONLY|syscall.O_APPEND|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	if err := ownFile(fd, 0o077, "unsafe run record"); err != nil {
		return err
	}
	_, err = file.WriteString(line + "\n")
	return err
}

// ── records ─────────────────────────────────────────────────────────────────

// Record is one run as `run --status` shows it.
type Record struct {
	ID       string
	Slug     string // the project, as the map and the dashboard name it
	Worktree string
	PID      int // the driver: information, never something to signal
	Watcher  int
	Issue    int
	Owner    string
	Visible  bool // whether the dashboard may show and stop it
	Detached bool
	Started  int64 // Unix time in nanoseconds
	Stage    string
	Status   string
	Result   string // ok:<reason>, failed:<reason>, stop-requested, aborted, or ""
	Log      string // the path of the lifecycle log

	all object // every field in the order `run --status` prints it
}

// Live reports whether the driver is proven alive and has not written its end.
func (r Record) Live() bool {
	return (r.Status == StatusRunning || r.Status == StatusStopRequested) && r.Result == ""
}

// Seen is the "<issue>:<stage>" that a card shows, for StopOptions.Seen.
func (r Record) Seen() string { return strconv.Itoa(r.Issue) + ":" + r.Stage }

// MarshalJSON keeps the field names and order of v0.29.0.
func (r Record) MarshalJSON() ([]byte, error) { return []byte(pythonJSON(r.fields())), nil }

// JSON is the exact line that `run --status` prints.
func (r Record) JSON() string { return pythonJSON(r.fields()) }

func (r Record) fields() object {
	if r.all != nil {
		return r.all
	}
	return append(r.info(), object{{"stage", r.Stage}, {"status", r.Status}, {"result", r.Result}, {"log", r.Log}}...)
}

func (r Record) info() object {
	return object{{"id", r.ID}, {"slug", r.Slug}, {"worktree", r.Worktree}, {"pid", int64(r.PID)},
		{"watcher", int64(r.Watcher)}, {"issue", int64(r.Issue)}, {"owner", r.Owner}, {"visible", r.Visible},
		{"detached", r.Detached}, {"started", r.Started}}
}

func readRecord(dir string) (Record, error) {
	var rec Record
	if err := private(dir, false); err != nil {
		return rec, err
	}
	text, err := fileText(filepath.Join(dir, "info"))
	if err != nil {
		return rec, err
	}
	invalid := &refusal{"invalid run", ErrInvalid}
	value, err := parseJSON([]byte(text))
	if err != nil {
		return rec, invalid
	}
	info, ok := value.(object)
	if !ok {
		return rec, invalid
	}
	good := true
	word := func(key string) string {
		value, ok := info.get(key).(string)
		good = good && ok
		return value
	}
	flag := func(key string) bool {
		value, ok := info.get(key).(bool)
		good = good && ok
		return value
	}
	number := func(key string, low, high int64) int64 {
		value, ok := integer(info.get(key))
		good = good && ok && value >= low && value < high
		return value
	}
	const wide = int64(1)<<53 - 1
	rec = Record{ID: word("id"), Slug: word("slug"), Worktree: word("worktree"), Owner: word("owner"),
		PID: int(number("pid", 2, 1<<31)), Issue: int(number("issue", -(1 << 31), 1<<31)),
		Started: number("started", -1<<63, 1<<63-1), Visible: flag("visible"), Detached: flag("detached")}
	if !good || rec.ID != filepath.Base(dir) {
		return Record{}, invalid
	}
	if watcher, ok := integer(info.get("watcher")); ok && watcher > 0 && watcher < wide {
		rec.Watcher = int(watcher)
	}
	rec.Stage, rec.Status, rec.Log = "admitted", StatusRunning, filepath.Join(dir, "log")

	text, err = fileText(filepath.Join(dir, "stage"))
	switch {
	case err == nil:
		words := strings.Fields(text)
		if len(words) != 2 {
			return Record{}, invalid
		}
		issue, err := strconv.Atoi(words[1])
		if err != nil {
			return Record{}, invalid
		}
		rec.Stage, rec.Issue = words[0], issue
	case !errors.Is(err, fs.ErrNotExist):
		return Record{}, err
	}
	if exists(filepath.Join(dir, "stop")) {
		rec.Status = StatusStopRequested
	}
	text, err = fileText(filepath.Join(dir, "result"))
	if err == nil {
		rec.Result = strings.TrimSpace(text)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Record{}, err
	}
	if err := rec.settle(dir); err != nil {
		return Record{}, err
	}
	info = info.set("issue", int64(rec.Issue))
	for _, extra := range (object{{"stage", rec.Stage}, {"status", rec.Status}, {"result", rec.Result}, {"log", rec.Log}}) {
		info = info.set(extra.key, extra.value)
	}
	rec.all = info
	return rec, nil
}

// settle turns the marks in the directory into the status word.
func (r *Record) settle(dir string) error {
	if exists(filepath.Join(dir, "stop-failed")) {
		r.Status = StatusStopFailed
		return nil
	}
	if exists(filepath.Join(dir, "ended")) {
		switch {
		case r.Result == "stop-requested" || r.Result == "aborted":
			r.Status = StatusStopped
		case strings.HasPrefix(r.Result, "ok:"):
			r.Status = StatusCompleted
		case r.Result != "":
			r.Status = StatusFailed
		default:
			r.Status = StatusInterrupted
		}
		return nil
	}
	// The watcher holds this lock for its whole life. A number that answers
	// kill(pid, 0) would prove nothing: it can be another process by now.
	fd, err := lockFile(filepath.Join(dir, "live"), false)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil
	}
	if err != nil {
		return err
	}
	syscall.Close(fd)
	r.Status = StatusStale
	if exists(filepath.Join(dir, "escalated")) {
		r.Status = StatusStopFailed
		// Existence only, never a signal to a saved identity.
		if groupGone(r.PID) {
			r.Status, r.Result = StatusStopped, "aborted"
		}
	}
	return nil
}

func (s Store) lookup(id string) (string, error) {
	if !runID.MatchString(id) {
		return "", &refusal{"invalid run ID", ErrInvalid}
	}
	base, err := s.root(false)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, id)
	return dir, private(dir, false)
}

// Status reads one run. A record that is unreadable, half-written, linked, or
// open to or owned by someone else is an error, never a guess.
func (s Store) Status(id string) (Record, error) {
	dir, err := s.lookup(id)
	if err != nil {
		return Record{}, err
	}
	return readRecord(dir)
}

// List is every live run of this home and the last twelve that ended, newest
// first. <slug> keeps one project's, <dashboard> only what the dashboard may
// show. A record that cannot be believed is left out; a home that cannot be read
// has no runs.
func (s Store) List(slug string, dashboard bool) []Record {
	base, err := s.root(false)
	if err != nil {
		return nil
	}
	active := filepath.Join(base, "active")
	if private(active, false) != nil {
		return nil
	}
	entries, err := os.ReadDir(active)
	if err != nil {
		return nil
	}
	keys := map[string]bool{}
	for _, entry := range entries {
		keys[entry.Name()] = true
	}
	recent, err := fileText(filepath.Join(base, "recent"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	for _, key := range strings.Split(recent, "\n") {
		keys[key] = true
	}
	var found []Record
	for key := range keys {
		if !runID.MatchString(key) {
			continue
		}
		rec, err := readRecord(filepath.Join(base, key))
		if err == nil && (!dashboard || rec.Visible) && (slug == "" || rec.Slug == slug) {
			found = append(found, rec)
		}
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].Started != found[j].Started {
			return found[i].Started > found[j].Started
		}
		return found[i].ID < found[j].ID
	})
	return found
}

// Log is what `run --logs` prints: the first 16 KiB of the lifecycle log. The
// log holds stages and result codes, never a runner's output.
func (s Store) Log(id string) (string, error) {
	dir, err := s.lookup(id)
	if err != nil {
		return "", err
	}
	return fileText(filepath.Join(dir, "log"))
}

// LogFrom reads at most 16 KiB of the log from <offset> and returns the offset to
// go on from. Only whole lines are returned, so a reader that polls with it loses
// and repeats nothing. No lines and an unchanged offset: nothing new yet.
func (s Store) LogFrom(id string, offset int64) (string, int64, error) {
	dir, err := s.lookup(id)
	if err != nil {
		return "", offset, err
	}
	file, err := openPrivate(filepath.Join(dir, "log"))
	if err != nil {
		return "", offset, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", offset, err
	}
	if offset < 0 || offset > info.Size() {
		return "", offset, &refusal{"log offset out of range", ErrInvalid}
	}
	data := make([]byte, recordLimit)
	n, err := file.ReadAt(data, offset)
	if err != nil && err != io.EOF {
		return "", offset, err
	}
	data = data[:n]
	if end := bytes.LastIndexByte(data, '\n'); end >= 0 {
		data = data[:end+1]
	} else if n < recordLimit {
		data = nil
	}
	return string(data), offset + int64(len(data)), nil
}

// ── stop ────────────────────────────────────────────────────────────────────

// StopOptions: with Now the run is interrupted, else it stops after its stage.
// Seen, when not empty, is the "<issue>:<stage>" on the card that was pressed: a
// run that has moved on, or that the dashboard may not show, is refused.
type StopOptions struct {
	Now  bool
	Seen string
}

// Stop asks one run to stop and signals nothing itself. A graceful stop is a
// mark the driver reads before its next dispatch or within a poll of a wait. Now
// also wakes the run's own watcher, which sends TERM to its own group. A graceful
// stop can still be hurried; repeating a request changes nothing. nil means
// requested, not stopped.
func (s Store) Stop(id string, o StopOptions) error {
	dir, err := s.lookup(id)
	if err != nil {
		return err
	}
	guard, err := openFD(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(guard)
	if err := flock(guard, syscall.LOCK_EX); err != nil {
		return err
	}
	rec, err := readRecord(dir)
	if err != nil {
		return err
	}
	if o.Seen != "" {
		if !rec.Visible {
			return unsafeError("private run")
		}
		if o.Seen != rec.Seen() {
			return &refusal{"stale card", ErrFinished}
		}
	}
	if !rec.Live() {
		return &refusal{"stale or finished run", ErrFinished}
	}
	stop, now := filepath.Join(dir, "stop"), filepath.Join(dir, "now")
	hurried := exists(now)
	if exists(stop) && (!o.Now || hurried) {
		return nil
	}
	if o.Now && !hurried {
		if err := wakeWatcher(filepath.Join(dir, "interrupt"), now); err != nil {
			return err
		}
	}
	return touch(stop, 0)
}

func wakeWatcher(channel, now string) error {
	fd, err := openFD(channel, syscall.O_WRONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err // ENXIO: no watcher has it open
	}
	defer syscall.Close(fd)
	var info syscall.Stat_t
	if err := syscall.Fstat(fd, &info); err != nil {
		return os.NewSyscallError("fstat", err)
	}
	if info.Mode&syscall.S_IFMT != syscall.S_IFIFO || int(info.Uid) != os.Getuid() || info.Nlink != 1 ||
		info.Mode&0o077 != 0 {
		return unsafeError("unsafe channel")
	}
	// The mark first: the driver reads it when the TERM arrives.
	if err := touch(now, syscall.O_EXCL); err != nil {
		return err
	}
	for {
		_, err = syscall.Write(fd, []byte{'!'})
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		os.Remove(now)
		return os.NewSyscallError("write", err)
	}
	return nil
}

// StopStatus is the dashboard's HTTP answer to a Stop: the code and its text.
func StopStatus(err error) (int, string) {
	switch {
	case err == nil:
		return 202, StatusStopRequested
	case errors.Is(err, fs.ErrPermission):
		return 403, "Stop rejected"
	case errors.Is(err, ErrInvalid), errors.Is(err, ErrFinished), errors.Is(err, fs.ErrNotExist):
		return 409, "Stale or finished run"
	}
	return 503, "Stop failed"
}

// ── the driver's side ───────────────────────────────────────────────────────

// StartOptions describe the run that asks for control.
type StartOptions struct {
	Issue    int
	Visible  bool   // map.enabled: whether the dashboard may show and stop it
	Slug     string // see ProjectSlug
	StateDir string // see StateDir: the repo-wide stop request and the status file
	Worktree string // checkout the watcher records; empty inherits the driver's cwd
	Since    int64  // the run's start in Unix nanoseconds
	// Watcher is the program and arguments that end in a call of Watch, such as
	// {exe, "run-watch"}. It is started without a shell, as a child of the driver.
	Watcher []string
	// Program is the program and verb that start a run, such as {exe, "run"}, for
	// the commands in the status file.
	Program []string
}

// Driver is this process as a controlled run. Without a control directory (Start
// failed in a foreground run) only the repo-wide stop request and TERM reach it,
// and its other methods do nothing.
type Driver struct {
	dir, state string
	since      int64
	detached   bool
	term       atomic.Bool
	mu         sync.Mutex
	finished   bool
}

// watchSpec is what the driver tells its watcher, in one environment variable.
type watchSpec struct {
	Home, Slug, StateDir string
	PID, Issue           int
	Since                int64
	Visible, Detached    bool
	Program              []string
}

// LeadGroup makes this process the leader of its own process group, in the same
// session, so that a stop reaches the driver and its stages and nothing else. Call
// it first, before TakeCheckout and before any child is started.
func LeadGroup() error {
	if syscall.Getpgrp() == os.Getpid() {
		return nil
	}
	return os.NewSyscallError("setpgid", syscall.Setpgid(0, 0))
}

// Start gives the running process its watcher and record. A detached driver
// (TALOS_DETACHED) then prints run_id=<id> for the waiting Detach and lets go of
// its output. On an error the Driver can still be used without control: a
// foreground run goes on, a detached one prints UnavailableLine and exits 1.
func (s Store) Start(ctx context.Context, o StartOptions) (*Driver, error) {
	d := &Driver{state: o.StateDir, since: o.Since, detached: os.Getenv(EnvDetached) != ""}
	dir, err := s.startWatcher(ctx, o, d.detached)
	if err != nil {
		return d, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	d.dir = dir
	if d.detached {
		// A closed pipe here ends the process: a run whose admission nobody could
		// read starts no stage.
		if _, err := fmt.Fprintf(os.Stdout, "run_id=%s\n", d.ID()); err != nil {
			return d, fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
		null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		if err != nil {
			return d, fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
		defer null.Close()
		for _, fd := range []int{1, 2} {
			if err := redirect(int(null.Fd()), fd); err != nil {
				return d, fmt.Errorf("%w: %w", ErrUnavailable, err)
			}
		}
	}
	return d, nil
}

func (s Store) startWatcher(ctx context.Context, o StartOptions, detached bool) (string, error) {
	if len(o.Watcher) == 0 {
		return "", errors.New("no watcher program")
	}
	if err := LeadGroup(); err != nil {
		return "", err
	}
	spec, err := json.Marshal(watchSpec{Home: s.Home, Slug: o.Slug, StateDir: o.StateDir, PID: os.Getpid(),
		Issue: o.Issue, Since: o.Since, Visible: o.Visible, Detached: detached, Program: o.Program})
	if err != nil {
		return "", err
	}
	ready, answer, err := os.Pipe()
	if err != nil {
		return "", err
	}
	defer ready.Close()
	cmd := exec.Command(o.Watcher[0], o.Watcher[1:]...)
	cmd.Dir = o.Worktree
	cmd.ExtraFiles = []*os.File{answer} // readyFD
	// Only what it needs: the driver's credentials are none of its business.
	for _, key := range []string{"PATH", "HOME", "USER", "LOGNAME", "TMPDIR"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	cmd.Env = append(cmd.Env, watchEnv+"="+string(spec))
	err = cmd.Start()
	answer.Close()
	if err != nil {
		return "", err
	}
	ready.SetReadDeadline(time.Now().Add(readyWait))
	cancel := context.AfterFunc(ctx, func() { ready.SetReadDeadline(time.Unix(1, 0)) })
	line, err := bufio.NewReader(io.LimitReader(ready, 4096)).ReadString('\n')
	cancel()
	id, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "run ")
	var dir string
	if err == nil && ok {
		dir, err = s.lookup(id)
	}
	if err == nil && ok {
		var rec Record
		if rec, err = readRecord(dir); err == nil && rec.PID != os.Getpid() {
			err = &refusal{"invalid run", ErrInvalid}
		}
	}
	if err != nil || !ok {
		// Our own child, not waited for yet, so its number is still its own.
		cmd.Process.Kill()
		cmd.Wait()
		if why, told := strings.CutPrefix(strings.TrimSpace(line), "error "); told {
			return "", errors.New(why)
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err == nil {
			err = errors.New("the watcher gave no answer")
		}
		return "", err
	}
	go cmd.Wait()
	return dir, nil
}

// Adopt is Start for the next image of the same process: a driver that executed
// itself again after a merge keeps its ID and its watcher. <stopFile> is
// $TALOS_LANE_STOP as the last image left it. A record that is not this very
// process's live one is refused.
func (s Store) Adopt(stopFile, stateDir string, since int64) (*Driver, error) {
	d := &Driver{state: stateDir, since: since, detached: os.Getenv(EnvDetached) != ""}
	id := filepath.Base(filepath.Dir(stopFile))
	dir, err := s.lookup(id)
	if err == nil && filepath.Join(dir, "stop") != filepath.Clean(stopFile) {
		err = &refusal{"not a run of this home", ErrInvalid}
	}
	if err == nil {
		var rec Record
		if rec, err = readRecord(dir); err == nil && (rec.PID != os.Getpid() || !rec.Live()) {
			err = &refusal{"stale or finished run", ErrFinished}
		}
	}
	if err != nil {
		return d, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	d.dir = dir
	return d, nil
}

// ID is the run's ID, or "" without control.
func (d *Driver) ID() string {
	if d.dir == "" {
		return ""
	}
	return filepath.Base(d.dir)
}

// StopFile is the path to export as TALOS_LANE_STOP, so that waits in child
// processes obey a stop too. It is "" without control.
func (d *Driver) StopFile() string {
	if d.dir == "" {
		return ""
	}
	return filepath.Join(d.dir, "stop")
}

// Detached reports whether Detach started this run. Such a run is one bounded
// invocation: it never sleeps on a wait to try again.
func (d *Driver) Detached() bool { return d.detached }

// MoveWorktree keeps StopCheckout's private proof in step with a driver that
// moves its PID record between a lane and the checkout it was launched from.
// Neither the watcher nor its lifetime lock changes.
func (d *Driver) MoveWorktree(from, to string) error {
	if d.dir == "" || from == to {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.finished || !filepath.IsAbs(to) {
		return ErrInvalid
	}
	path := filepath.Join(d.dir, "info")
	text, err := fileText(path)
	if err != nil {
		return err
	}
	value, err := parseJSON([]byte(text))
	info, ok := value.(object)
	if err != nil || !ok {
		return ErrInvalid
	}
	pid, ok := integer(info.get("pid"))
	if !ok || pid != int64(os.Getpid()) || info.get("id") != d.ID() || info.get("worktree") != from {
		return ErrInvalid
	}
	return replaceFile(filepath.Join(d.dir, "info.tmp"), path, pythonJSON(info.set("worktree", to)))
}

// Stage records what the run begins now: a role, ci, merge or wait-<reason>. Call
// it before the dispatch. An error leaves the old stage shown and is no reason to
// end the run.
func (d *Driver) Stage(stage string, issue int) error {
	if d.dir == "" {
		return nil
	}
	if !stageWord.MatchString(stage) || issue < 0 {
		return &refusal{"invalid stage", ErrInvalid}
	}
	line := stage + " " + strconv.Itoa(issue)
	if err := replaceFile(filepath.Join(d.dir, "stage.tmp"), filepath.Join(d.dir, "stage"), line+"\n"); err != nil {
		return err
	}
	return appendLog(d.dir, line)
}

// Aborted reports a stop now for this run.
func (d *Driver) Aborted() bool { return d.dir != "" && exists(filepath.Join(d.dir, "now")) }

// StopPending reports whether the run is to end before its next dispatch or wait:
// a stop of this run, a TERM that Signals noted, or a repo-wide request newer than
// the run. No run removes that request, so one reaches every live run.
func (d *Driver) StopPending() bool {
	return d.term.Load() || (d.dir != "" && exists(d.StopFile())) || StopRequested(d.state, d.since)
}

// Signals catches TERM and INT for the driver. A TERM on its own only makes
// StopPending true, so that a stage that finished is still recorded. After a stop
// now the context ends with ErrAborted, and on INT with ErrInterrupted: end the
// stage, save the unfinished work, call Finish and exit with ExitCode. The second
// result gives the signals back.
func (d *Driver) Signals(parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(parent)
	caught, done := make(chan os.Signal, 8), make(chan struct{})
	signal.Notify(caught, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		for {
			select {
			case sig := <-caught:
				if sig == syscall.SIGINT {
					cancel(ErrInterrupted)
					continue
				}
				d.term.Store(true)
				if d.Aborted() {
					cancel(ErrAborted)
				}
			case <-done:
				return
			}
		}
	}()
	var once sync.Once
	return ctx, func() {
		once.Do(func() {
			signal.Stop(caught)
			close(done)
			cancel(context.Canceled)
		})
	}
}

// ExitCode is the exit status for the cause of a Signals context, else <normal>.
func ExitCode(cause error, normal int) int {
	switch {
	case errors.Is(cause, ErrAborted):
		return 143
	case errors.Is(cause, ErrInterrupted):
		return 130
	}
	return normal
}

// RunnerFailed logs the class of a detached stage's failure, never its text.
func (d *Driver) RunnerFailed(role string, stderr []byte) error {
	if d.dir == "" || !d.detached {
		return nil
	}
	if line := runnerFailure(stderr); line != "" {
		if stageRole.MatchString(role) {
			line = "role=" + role + " " + line
		}
		return appendLog(d.dir, line)
	}
	return nil
}

// A role name is the only stage word the class line carries.
var stageRole = regexp.MustCompile(`^[a-z][a-z_-]{0,31}$`)

var failureClasses = []struct {
	match *regexp.Regexp
	line  string
}{
	{regexp.MustCompile(`(?i)interactive|tty|authentication|login|sign in|api key|401`),
		"runner requires noninteractive authentication; check this profile before retrying"},
	{regexp.MustCompile(`(?i)permission denied|not permitted`),
		"runner permission denied; check executable and checkout access"},
	{regexp.MustCompile(`(?i)not found|no such file|not installed|unavailable`),
		"runner dependency unavailable; check PATH and temporary files"},
}

func runnerFailure(stderr []byte) string {
	for _, class := range failureClasses {
		if class.match.Match(stderr) {
			return class.line
		}
	}
	return ""
}

// End is how a run ended. StopLine is the driver's last whole "stop ..." line, or
// "". Failure is a dispatch failure's reason word. Unsaved says that unfinished
// work could not be saved, Saved that some was.
type End struct {
	StopLine   string
	ExitStatus int
	Failure    string
	Saved      bool
	Unsaved    bool
}

// Result is the code of an end. Only a reason word is ever kept: the rest of the
// line can hold a provider's text.
func (e End) Result(aborted bool) string {
	switch {
	case aborted:
		return "aborted"
	case e.StopLine == "stop reason=stop-requested":
		return "stop-requested"
	case e.StopLine != "":
		reason := "finished"
		if match := endReason.FindStringSubmatch(e.StopLine); match != nil {
			reason = match[1]
		} else if strings.HasPrefix(e.StopLine, "stop merged ") {
			reason = "merged"
		} else if strings.HasPrefix(e.StopLine, "stop action=ask-owner") {
			reason = "ask-owner"
		}
		if e.ExitStatus == 0 {
			return "ok:" + reason
		}
		return "failed:" + reason
	case e.Failure != "" && stageWord.MatchString(e.Failure):
		return "failed:" + e.Failure
	}
	return "failed:driver-exited"
}

// Finish writes the run's result. It belongs in the driver's exit path, before
// the leases go, on every end but an exec of the next image. The watcher closes
// the record once the process has really left. Only the first call counts.
func (d *Driver) Finish(e End) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.dir == "" || d.finished {
		return nil
	}
	d.finished = true
	result := e.Result(d.Aborted())
	var logged error
	if e.Unsaved {
		logged = appendLog(d.dir, "work-unsaved: inspect the checkout before resuming")
	} else if e.Saved {
		logged = appendLog(d.dir, "unfinished work saved for recovery")
	}
	logged = errors.Join(logged, appendLog(d.dir, result))
	if strings.HasPrefix(result, "ok:merged") {
		logged = errors.Join(logged, d.dropResumeLocked())
	}
	return errors.Join(replaceFile(filepath.Join(d.dir, "result.tmp"), filepath.Join(d.dir, "result"), result+"\n"), logged)
}

// ── resuming a run ──────────────────────────────────────────────────────────

// resumeName is the run's pinned policy, for `run --resume` (#1712). It lives in
// the run's private directory, and a stage is refused a change to it as to the
// personal settings it was resolved from.
const resumeName = "resume"

// SaveResume records what a later process needs to go on with this run under
// the same settings. Without a control directory there is nothing to resume.
func (d *Driver) SaveResume(text string) error {
	if d.dir == "" {
		return nil
	}
	return replaceFile(filepath.Join(d.dir, resumeName+".tmp"), filepath.Join(d.dir, resumeName), text)
}

// ResumeFile is the record's path, for the stage guard, or "".
func (d *Driver) ResumeFile() string {
	if d.dir == "" {
		return ""
	}
	return filepath.Join(d.dir, resumeName)
}

func (d *Driver) dropResumeLocked() error {
	err := os.Remove(filepath.Join(d.dir, resumeName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// DropResume ends the run's resumability, such as after a stage changed a
// guarded file or once the issue's work is done.
func (d *Driver) DropResume() error {
	if d.dir == "" {
		return nil
	}
	if err := os.Remove(filepath.Join(d.dir, resumeName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// ErrNotResumable says that a run cannot be gone on with: it is live, it has no
// record of its policy, or it ended where nothing is left to resume.
var ErrNotResumable = errors.New("run not resumable")

// Resume reads an ended run and its policy record. The record must be a private
// file of this user in the run's private directory.
func (s Store) Resume(id string) (Record, string, error) {
	dir, err := s.lookup(id)
	if err != nil {
		return Record{}, "", err
	}
	rec, err := readRecord(dir)
	if err != nil {
		return Record{}, "", err
	}
	if rec.Live() || rec.Result == "" || strings.HasPrefix(rec.Result, "ok:merged") {
		return rec, "", ErrNotResumable
	}
	path := filepath.Join(dir, resumeName)
	fd, err := openFD(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return rec, "", ErrNotResumable
	}
	if err != nil {
		return rec, "", err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	if err := ownFile(fd, 0o077, "the run's resume record must be private (0600) and owned by you"); err != nil {
		return rec, "", err
	}
	data, err := io.ReadAll(io.LimitReader(file, 1<<20))
	if err != nil {
		return rec, "", err
	}
	return rec, string(data), nil
}

// ── detached admission ──────────────────────────────────────────────────────

// DetachOptions describe one independent run.
type DetachOptions struct {
	// Program is the program and verb that start a foreground run, such as {exe,
	// "run"}. It is executed as it is, without a shell.
	Program       []string
	Issue         int
	MaxIterations int
	Lane          string // "", "auto" or a directory
	Dir           string // the checkout; "" is the working directory
	Env           []string
}

// Admission is a detached run that has its checkout and its control.
type Admission struct {
	ID      string
	PID     int
	Elapsed time.Duration
}

// NotAdmitted is why a detached run did not start.
type NotAdmitted struct {
	Reason string
	Hint   string
}

func (n *NotAdmitted) Error() string {
	if n.Hint == "" {
		return "stop reason=" + n.Reason
	}
	return "stop reason=" + n.Reason + ": " + n.Hint
}

// Detach starts one bounded run in a new session, with no terminal and no shell,
// and returns once the run has its checkout and an independent record. One
// detached run per issue and clone: the driver and its children inherit the
// issue's lock, which ends with the last of them. The run's output is read only
// for its admission and kept nowhere. When <ctx> ends first, the run finds its
// output closed at admission and leaves before any stage.
func (s Store) Detach(ctx context.Context, o DetachOptions) (Admission, error) {
	if len(o.Program) == 0 || o.Issue < 1 || o.MaxIterations < 1 {
		return Admission{}, &refusal{"a detached run needs a program, an issue and a pass limit", ErrInvalid}
	}
	if _, err := s.root(true); err != nil {
		return Admission{}, err
	}
	common, err := commonDir(ctx, o.Dir)
	if err != nil {
		return Admission{}, err
	}
	reservation, err := lockFile(filepath.Join(common, fmt.Sprintf("talos-detach-%d.lock", o.Issue)), true)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return Admission{}, &NotAdmitted{Reason: "issue-already-running"}
	}
	if err != nil {
		return Admission{}, err
	}
	// Closing our copy keeps the lock: it lives as long as any inherited one.
	held := os.NewFile(uintptr(reservation), "reservation")
	defer held.Close()

	read, write, err := os.Pipe()
	if err != nil {
		return Admission{}, err
	}
	defer read.Close()
	args := append([]string(nil), o.Program[1:]...)
	args = append(args, "--issue", strconv.Itoa(o.Issue), "--max-iterations", strconv.Itoa(o.MaxIterations))
	if o.Lane != "" {
		args = append(args, "--lane", o.Lane)
	}
	cmd := exec.Command(o.Program[0], args...)
	cmd.Dir = o.Dir
	cmd.Env = s.detachedEnv(o.Env)
	cmd.Stdout, cmd.Stderr = write, write
	cmd.ExtraFiles = make([]*os.File, reservationFD-2)
	cmd.ExtraFiles[reservationFD-3] = held
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	start := time.Now()
	err = cmd.Start()
	write.Close()
	if err != nil {
		return Admission{}, err
	}
	left := make(chan struct{})
	go func() {
		cmd.Wait()
		close(left)
	}()
	defer context.AfterFunc(ctx, func() { read.SetReadDeadline(time.Unix(1, 0)) })()

	reason := "admission-failed"
	lines := bufio.NewReaderSize(read, 4096)
	for {
		line, err := lines.ReadSlice('\n')
		if match := admitted.FindSubmatch(line); match != nil {
			id := string(match[1])
			rec, err := s.Status(id)
			if err == nil && rec.PID == cmd.Process.Pid && rec.Detached {
				return Admission{ID: id, PID: rec.PID, Elapsed: time.Since(start)}, nil
			}
		}
		if bytes.HasPrefix(line, []byte("stop ")) {
			if match := stopReason.FindSubmatch(line); match != nil {
				reason = string(match[1])
			}
		}
		if err != nil && err != bufio.ErrBufferFull {
			break
		}
	}
	if ctx.Err() != nil {
		return Admission{}, ctx.Err()
	}
	select {
	case <-left:
	case <-ctx.Done():
		return Admission{}, ctx.Err()
	}
	if reason == "control-unavailable" {
		return Admission{}, &NotAdmitted{reason, "check private home permissions and pidfd/kqueue support"}
	}
	return Admission{}, &NotAdmitted{reason, "check noninteractive authentication, settings and checkout access"}
}

func (s Store) detachedEnv(env []string) []string {
	if env == nil {
		env = os.Environ()
	}
	named := ""
	for _, pair := range env {
		if value, ok := strings.CutPrefix(pair, EnvHome+"="); ok {
			named = value
		}
	}
	env = append(append([]string(nil), env...), EnvDetached+"=1", "GIT_TERMINAL_PROMPT=0", "GH_PROMPT_DISABLED=1")
	if home, err := homeOf(named); err != nil || home != s.Home {
		env = append(env, EnvHome+"="+s.Home)
	}
	return env
}

// ── the watcher ─────────────────────────────────────────────────────────────

// Watch is the whole life of a watcher process and returns its exit status. The
// program calls it, and nothing else, when it is started with the arguments that
// StartOptions.Watcher names. It takes no request from anyone but its driver.
func Watch() int {
	// It has to outlive its driver by a moment. TERM is also its own signal to the
	// group; the others come from the terminal that the two may share.
	signal.Ignore(syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGHUP)
	raw := os.Getenv(watchEnv)
	if raw == "" {
		fmt.Fprintln(os.Stderr, "run control unavailable: only a driver starts its watcher")
		return 1
	}
	os.Unsetenv(watchEnv)
	syscall.CloseOnExec(readyFD)
	ready := os.NewFile(readyFD, "ready")
	defer ready.Close()
	var spec watchSpec
	err := json.Unmarshal([]byte(raw), &spec)
	if err == nil {
		err = watch(spec, ready)
	}
	if err != nil {
		fmt.Fprintf(ready, "error %s\n", strings.Join(strings.Fields(err.Error()), " "))
		return 1
	}
	return 0
}

func watch(spec watchSpec, ready *os.File) error {
	pid, store := spec.PID, Store{Home: spec.Home}
	if pid < 2 || os.Getppid() != pid || syscall.Getpgrp() != pid {
		return errors.New("driver needs an independent process group")
	}
	base, err := store.root(true)
	if err != nil {
		return err
	}
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return err
	}
	id := hex.EncodeToString(random)
	dir := filepath.Join(base, id)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	kept := false
	defer func() {
		if !kept { // never admitted, so nobody has heard of it
			os.RemoveAll(dir)
		}
	}()
	if err := syscall.Mkfifo(filepath.Join(dir, "interrupt"), 0o600); err != nil {
		return os.NewSyscallError("mkfifo", err)
	}
	// Open for writing too, so that the channel never reads as closed.
	channel, err := openFD(filepath.Join(dir, "interrupt"), syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	driver, err := watchProcess(pid, channel)
	if err != nil {
		return fmt.Errorf("independent process tracking requires pidfd or kqueue: %w", err)
	}
	defer driver.close()
	if os.Getppid() != pid { // it left before it was watched, and the number may be reused
		return errors.New("the driver has exited")
	}
	if err := soleGroup(pid); err != nil {
		return err
	}
	// The proof of life that readers ask for.
	life, err := lockFile(filepath.Join(dir, "live"), true)
	if err != nil {
		return err
	}
	worktree, err := os.Getwd()
	if err != nil {
		return err
	}
	owner := strconv.Itoa(os.Getuid())
	if who, err := user.Current(); err == nil && who.Username != "" {
		owner = who.Username
	}
	rec := Record{ID: id, Slug: spec.Slug, Worktree: worktree, PID: pid, Watcher: os.Getpid(), Issue: spec.Issue,
		Owner: owner, Visible: spec.Visible, Detached: spec.Detached, Started: time.Now().UnixNano()}
	if rec.Slug == "" {
		rec.Slug = filepath.Base(worktree)
	}
	if err := replaceFile(filepath.Join(dir, "info.tmp"), filepath.Join(dir, "info"), pythonJSON(rec.info())); err != nil {
		return err
	}
	if err := replaceFile(filepath.Join(dir, "log.tmp"), filepath.Join(dir, "log"), fmt.Sprintf("admitted %d\n", rec.Issue)); err != nil {
		return err
	}
	// Leave the lane before publishing admission: it may be retired by
	// the driver's exit hooks, and StopCheckout verifies the watcher's cwd.
	if err := os.Chdir(dir); err != nil {
		return err
	}
	if err := indexLive(base, id); err != nil {
		return err
	}
	kept = true
	fmt.Fprintf(ready, "run %s\n", id)
	ready.Close()
	exited, err := driver.wait(true, -1)
	if err != nil {
		return err
	}
	if !exited {
		syscall.Read(channel, make([]byte, 1))
		if os.Getppid() != pid || exists(filepath.Join(dir, "result")) {
			_, err = driver.wait(false, -1)
		} else {
			err = interruptGroup(dir, driver)
		}
		if err != nil {
			return err
		}
	}
	err = touch(filepath.Join(dir, "ended"), 0)
	syscall.Close(life)
	err = errors.Join(err, indexEnded(base, id))
	// A driver that could not write its own end (kill -9) is ended here.
	if spec.StateDir != "" {
		result := "interrupted"
		if exists(filepath.Join(dir, "now")) {
			result = "aborted"
		}
		Handoff{Dir: spec.StateDir, Program: spec.Program}.Close(pid, spec.Since, result)
	}
	return err
}

// soleGroup refuses a group that another job shares: an interactive shell can
// make a pipeline's leader do so, and a group interrupt would end that job too.
func soleGroup(pid int) error {
	if session, err := sessionID(); err == nil && session == pid {
		return nil
	}
	members, err := groupMembers(pid)
	if err != nil {
		return err
	}
	parents := map[int]int{}
	for _, member := range members {
		parents[member.PID] = member.PPID
	}
	if _, ok := parents[pid]; !ok {
		return errors.New("the driver is not in its group")
	}
	for member := range parents {
		for steps := 0; member != pid; steps++ {
			parent, ok := parents[member]
			if !ok || steps > len(parents) {
				return errors.New("shared foreground group")
			}
			member = parent
		}
	}
	return nil
}

// interruptGroup ends the driver's group from inside. This process is still a
// member, so the number cannot have been reused, and it is never read from disk.
// TERM lets the driver save its work and leave; what is left after ten seconds is
// killed, this process with it, and the escalated mark is what tells of it.
func interruptGroup(dir string, driver *processWatch) error {
	if err := syscall.Kill(0, syscall.SIGTERM); err != nil {
		return touch(filepath.Join(dir, "stop-failed"), 0)
	}
	deadline := time.Now().Add(interruptWait)
	exited, err := driver.wait(false, interruptWait)
	if err != nil {
		return errors.Join(err, touch(filepath.Join(dir, "stop-failed"), 0))
	}
	// A stage's child may have ignored TERM although the driver is gone.
	for exited {
		members, err := groupMembers(syscall.Getpgrp())
		if err != nil {
			return touch(filepath.Join(dir, "stop-failed"), 0)
		}
		left := 0
		for _, member := range members {
			if member.PID != os.Getpid() && !member.Zombie {
				left++
			}
		}
		if left == 0 {
			return nil
		}
		if !time.Now().Before(deadline) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err := touch(filepath.Join(dir, "escalated"), 0); err != nil {
		return err
	}
	if err := syscall.Kill(0, syscall.SIGKILL); err != nil {
		return errors.Join(err, touch(filepath.Join(dir, "stop-failed"), 0))
	}
	time.Sleep(time.Second) // not reached: the signal is ours too
	return nil
}

func indexLive(base, id string) error {
	active := filepath.Join(base, "active")
	if err := private(active, true); err != nil {
		return err
	}
	return touch(filepath.Join(active, id), 0)
}

// indexEnded moves a run from the live ones to the last twelve, so that a listing
// never costs more than the live runs do.
func indexEnded(base, id string) error {
	lock, err := openFD(filepath.Join(base, "history.lock"),
		syscall.O_WRONLY|syscall.O_APPEND|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return err
	}
	defer syscall.Close(lock)
	if err := flock(lock, syscall.LOCK_EX); err != nil {
		return err
	}
	history := filepath.Join(base, "recent")
	keys := []string{id}
	text, err := fileText(history)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, key := range strings.Split(text, "\n") {
		if key != "" && key != id && len(keys) < recentRuns {
			keys = append(keys, key)
		}
	}
	if err := replaceFile(filepath.Join(base, ".recent-"+id), history, strings.Join(keys, "\n")); err != nil {
		return err
	}
	return os.Remove(filepath.Join(base, "active", id))
}

// ── the control forms of `run` ──────────────────────────────────────────────

// CLI answers the forms of `run` that start or control a run without being one.
type CLI struct {
	Store   Store
	Dir     string   // the checkout; "" is the working directory
	Program []string // the program and verb that start a run, such as {exe, "run"}
	Env     []string // for a detached run; nil is this process's
	Stdout  io.Writer
	Stderr  io.Writer
	Hooks   AbortHooks
	// ForgetToken drops the cached provider token before a repo-wide stop. May be nil.
	ForgetToken func(context.Context) error
}

// Run handles --list, --status <id>, --logs <id>, --handoff, --stop [<id>]
// [--now] and --detach with its flags. <args> come after `run`. false means that
// the arguments are none of these and belong to a foreground run.
func (c CLI) Run(ctx context.Context, args []string) (handled bool, status int) {
	if len(args) == 0 {
		return false, 0
	}
	switch {
	case args[0] == "--list" && len(args) == 1:
		rows := c.Store.List("", false)
		all := make([]any, len(rows))
		for i, rec := range rows {
			all[i] = rec.fields()
		}
		fmt.Fprintln(c.Stdout, pythonJSON(all))
		return true, 0
	case args[0] == "--status" && len(args) == 2:
		rec, err := c.Store.Status(args[1])
		if err != nil {
			return true, c.unavailable(err)
		}
		fmt.Fprintln(c.Stdout, rec.JSON())
		return true, 0
	case args[0] == "--logs" && len(args) == 2:
		text, err := c.Store.Log(args[1])
		if err != nil {
			return true, c.unavailable(err)
		}
		io.WriteString(c.Stdout, text)
		return true, 0
	case args[0] == "--handoff" && len(args) == 1:
		return true, c.handoff(ctx)
	case args[0] == "--stop":
		return true, c.stop(ctx, args[1:])
	}
	return c.detach(ctx, args)
}

func (c CLI) unavailable(err error) int {
	fmt.Fprintf(c.Stderr, "run control unavailable: %v\n", err)
	return 1
}

func (c CLI) refuse(reason string, status int) int {
	fmt.Fprintf(c.Stdout, "stop reason=%s\n", reason)
	return status
}

func (c CLI) handoff(ctx context.Context) int {
	state, err := StateDir(ctx, c.Dir)
	if err != nil {
		return c.refuse("scratch-unavailable", 1)
	}
	text, err := Handoff{Dir: state, Program: c.Program, Notice: c.Stderr, Brief: c.brief(ctx)}.Show()
	io.WriteString(c.Stdout, text)
	if err != nil {
		fmt.Fprintf(c.Stderr, "%s: %v\n", HandoffName, err)
		return 1
	}
	return 0
}

func (c CLI) stop(ctx context.Context, args []string) int {
	now := len(args) == 2 && args[1] == "--now"
	if (len(args) == 1 || now) && runID.MatchString(args[0]) {
		if err := c.Store.Stop(args[0], StopOptions{Now: now}); err != nil {
			return c.unavailable(err)
		}
		fmt.Fprintln(c.Stdout, StatusStopRequested)
		return 0
	}
	if c.ForgetToken != nil {
		c.ForgetToken(ctx) // best effort: nothing can veto a stop
	}
	switch {
	case len(args) == 0:
		state, err := StateDir(ctx, c.Dir)
		if err == nil {
			err = RequestStop(state)
		}
		if err != nil {
			return c.refuse("scratch-unavailable", 1)
		}
		fmt.Fprintln(c.Stdout, "stop=requested")
		return 0
	case len(args) == 1 && args[0] == "--now":
		out, err := c.Store.StopCheckout(ctx, c.Dir, StopGrace(), c.Program, c.Hooks)
		if err != nil {
			return c.refuse("scratch-unavailable", 1)
		}
		for _, note := range out.Notes {
			fmt.Fprintln(c.Stderr, note)
		}
		for _, line := range out.Lines() {
			fmt.Fprintln(c.Stdout, line)
		}
		return out.ExitStatus()
	}
	return c.refuse("usage", 2)
}

func (c CLI) detach(ctx context.Context, args []string) (bool, int) {
	o := DetachOptions{Program: c.Program, Dir: c.Dir, Env: c.Env}
	issue, passes := "", "20"
	detach, bad := false, false
	for len(args) > 0 {
		flag := args[0]
		args = args[1:]
		var value *string
		switch flag {
		case "--detach":
			detach = true
			continue
		case "--issue":
			value = &issue
		case "--max-iterations":
			value = &passes
		case "--lane":
			value = &o.Lane
		case "--refill":
			value, bad = new(string), true // a list needs a lane that goes on, not one bounded run
		default:
			bad = true // --wait-retry too: a detached run never retries a wait
			continue
		}
		if len(args) == 0 {
			bad = true
			break
		}
		*value = args[0]
		args = args[1:]
	}
	if !detach {
		return false, 0
	}
	var err error
	if !digits.MatchString(issue) || !digits.MatchString(passes) {
		bad = true
	} else if o.Issue, err = strconv.Atoi(issue); err != nil || o.Issue < 1 {
		bad = true
	} else if o.MaxIterations, err = strconv.Atoi(passes); err != nil || o.MaxIterations < 1 {
		bad = true
	}
	if o.Lane != "" && o.Lane != "auto" {
		lane := o.Lane
		if !filepath.IsAbs(lane) {
			lane = filepath.Join(c.Dir, lane)
		}
		if info, err := os.Stat(lane); err != nil || !info.IsDir() {
			bad = true
		}
	}
	if bad {
		return true, c.refuse("usage", 2)
	}
	run, err := c.Store.Detach(ctx, o)
	if err != nil {
		var refused *NotAdmitted
		if errors.As(err, &refused) {
			fmt.Fprintln(c.Stderr, refused)
			return true, 1
		}
		return true, c.unavailable(err)
	}
	fmt.Fprintf(c.Stdout, "run_id=%s admission_ms=%d\n", run.ID, run.Elapsed.Milliseconds())
	return true, 0
}

// ── JSON as v0.29.0 writes it ───────────────────────────────────────────────

// object is a JSON object that keeps its order and the fields it does not know.
type object []member

type member struct {
	key   string
	value any
}

func (o object) get(key string) any {
	for _, field := range o {
		if field.key == key {
			return field.value
		}
	}
	return nil
}

func (o object) set(key string, value any) object {
	for i := range o {
		if o[i].key == key {
			o[i].value = value
			return o
		}
	}
	return append(o, member{key, value})
}

// parseJSON reads one whole value: object, []any, string, bool, json.Number, nil.
func parseJSON(data []byte) (any, error) {
	if !json.Valid(data) { // also bounds the nesting that parseValue descends
		return nil, errors.New("invalid JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return parseValue(decoder)
}

func parseValue(decoder *json.Decoder) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		found := object{}
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			value, err := parseValue(decoder)
			if err != nil {
				return nil, err
			}
			found = found.set(key.(string), value)
		}
		_, err := decoder.Token()
		return found, err
	case json.Delim('['):
		found := []any{}
		for decoder.More() {
			value, err := parseValue(decoder)
			if err != nil {
				return nil, err
			}
			found = append(found, value)
		}
		_, err := decoder.Token()
		return found, err
	}
	return token, nil
}

// integer accepts what Python reads as an int: no fraction, no exponent, no bool.
func integer(value any) (int64, bool) {
	number, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	whole, err := strconv.ParseInt(string(number), 10, 64)
	return whole, err == nil
}

// pythonJSON prints a value as json.dumps does: ", " and ": ", ASCII only.
func pythonJSON(value any) string {
	var out strings.Builder
	writeJSON(&out, value)
	return out.String()
}

func writeJSON(out *strings.Builder, value any) {
	switch value := value.(type) {
	case string:
		writeString(out, value)
	case bool:
		out.WriteString(strconv.FormatBool(value))
	case int64:
		out.WriteString(strconv.FormatInt(value, 10))
	case json.Number:
		out.WriteString(string(value))
	case object:
		out.WriteByte('{')
		for i, field := range value {
			if i > 0 {
				out.WriteString(", ")
			}
			writeString(out, field.key)
			out.WriteString(": ")
			writeJSON(out, field.value)
		}
		out.WriteByte('}')
	case []any:
		out.WriteByte('[')
		for i, item := range value {
			if i > 0 {
				out.WriteString(", ")
			}
			writeJSON(out, item)
		}
		out.WriteByte(']')
	default:
		out.WriteString("null")
	}
}

func writeString(out *strings.Builder, text string) {
	out.WriteByte('"')
	for _, char := range text {
		switch {
		case char == '"' || char == '\\':
			out.WriteByte('\\')
			out.WriteRune(char)
		case char >= ' ' && char <= '~':
			out.WriteRune(char)
		case char == '\n':
			out.WriteString(`\n`)
		case char == '\r':
			out.WriteString(`\r`)
		case char == '\t':
			out.WriteString(`\t`)
		case char == '\b':
			out.WriteString(`\b`)
		case char == '\f':
			out.WriteString(`\f`)
		case char > 0xffff:
			char -= 0x10000
			fmt.Fprintf(out, `\u%04x\u%04x`, 0xd800+(char>>10), 0xdc00+(char&0x3ff))
		default:
			fmt.Fprintf(out, `\u%04x`, char)
		}
	}
	out.WriteByte('"')
}

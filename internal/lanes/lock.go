//go:build darwin || linux

// Package lanes owns the local state that keeps concurrent Talos runs apart:
// advisory locks, lane homes and their claims, run and stage records, and the
// per-issue worktrees with the unfinished work they hold.
//
// The files on disk are the ones Talos v0.29.0 writes, so a shell run and a Go
// run can share one repository. Nothing here talks to a hosted service; the few
// steps that need one go through the Provider the caller supplies.
//
// Two rules hold everywhere. An owner is only dead when that is proven: no such
// process, or another process with a different birth now has its number. Anything
// that cannot be read, or that names another host, is held. And a checkout with
// work in it is never removed: the work is on a remote, under a local ref, or
// still where it was.
package lanes

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	lockPoll  = 200 * time.Millisecond
	lockGrace = time.Minute
)

// ErrLockTimeout is returned by Acquire when the lock stayed held for the whole
// timeout.
var ErrLockTimeout = errors.New("lanes: timed out waiting for the lock")

var errNotRegular = errors.New("not a regular file")

const onLinux = runtime.GOOS == "linux"

// Lock is one held advisory lock. A process that dies without releasing it
// leaves a lock that the next Acquire reclaims.
type Lock struct {
	resource string
	token    string

	mu       sync.Mutex
	released bool
}

// Acquire takes the lock of resource, which is the directory
// "<resource>.lock.d" with the holder's token in its "pid" file. The exclusive
// create of that file is the claim. It polls until timeout and tries at least
// once.
//
// A holder whose process is gone is reclaimed at once, and a lock directory
// without a readable token once it is over a minute old. The lock carries no host
// name, as in v0.29.0, so resource must be on a local file system.
func Acquire(ctx context.Context, resource string, timeout time.Duration) (*Lock, error) {
	dir := lockDir(resource)
	pidFile := filepath.Join(dir, "pid")
	limit := int(timeout / lockPoll)
	if limit < 1 {
		limit = 1
	}
	for tries := 0; ; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		err := os.Mkdir(dir, 0o777)
		if err == nil {
			token := newToken()
			err = createExclusive(pidFile, token+"\n", 0o666)
			if err == nil {
				return &Lock{resource: resource, token: token}, nil
			}
			if !errors.Is(err, fs.ErrExist) && !errors.Is(err, fs.ErrNotExist) {
				_ = os.Remove(dir)
				return nil, fmt.Errorf("lanes: lock %s: %w", resource, err)
			}
		} else if !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("lanes: lock %s: %w", resource, err)
		}
		if reclaimLock(dir, pidFile) {
			continue
		}
		tries++
		if tries >= limit {
			return nil, fmt.Errorf("%w on %s after %s", ErrLockTimeout, resource, timeout)
		}
		if err := sleep(ctx, lockPoll); err != nil {
			return nil, err
		}
	}
}

// Release gives the lock up. It removes the lock only while the token on disk is
// still this holder's, so a late or repeated call never drops another holder's.
func (l *Lock) Release() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.released {
		return nil
	}
	dir := lockDir(l.resource)
	current, err := readToken(filepath.Join(dir, "pid"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("lanes: unlock %s: %w", l.resource, err)
	}
	if err == nil && current == l.token {
		if err := removeLockDir(dir); err != nil {
			return fmt.Errorf("lanes: unlock %s: %w", l.resource, err)
		}
	}
	l.released = true
	return nil
}

// WithLock runs fn under the lock of resource. When the lock cannot be had in
// time, fn runs without it after one warning: a stuck lock must not stop the
// pipeline. Only a done ctx keeps fn from running.
func WithLock(ctx context.Context, resource string, timeout time.Duration, warn func(string), fn func(context.Context) error) error {
	lock, err := Acquire(ctx, resource, timeout)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if warn != nil {
			warn(err.Error() + " -- proceeding without it")
		}
	}
	defer func() {
		if err := lock.Release(); err != nil && warn != nil {
			warn(err.Error())
		}
	}()
	return fn(ctx)
}

func lockDir(resource string) string { return resource + ".lock.d" }

// reclaimLock removes a dead holder's lock and reports whether the claim is
// worth retrying at once. The holder may have changed since it was read, so the
// removal happens under the gate file and only if the same dead token is still
// there: a live lock is never absent for a third process to take.
func reclaimLock(dir, pidFile string) bool {
	holder, dead := lockHolder(dir, pidFile)
	if !dead {
		return false
	}
	gate := dir + ".reclaim"
	mine := newToken()
	if err := createExclusive(gate, mine+"\n", 0o666); err != nil {
		return errors.Is(err, fs.ErrExist) && clearStaleGate(gate)
	}
	defer func() {
		// After a stall past the grace the path may hold another reclaimer's gate.
		if current, err := readToken(gate); err == nil && current == mine {
			_ = os.Remove(gate)
		}
	}()
	now, stillDead := lockHolder(dir, pidFile)
	if !stillDead || now != holder {
		return true
	}
	return removeLockDir(dir) == nil
}

// lockHolder reads the token of a lock and whether its holder is proven dead. A
// token that names no process counts as a holder that died inside the claim, and
// a token that cannot be read proves nothing.
func lockHolder(dir, pidFile string) (token string, dead bool) {
	token, err := readToken(pidFile)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", false
	}
	name, _, _ := strings.Cut(token, ":")
	if pid, ok := parsePID(name); ok {
		return token, processGone(pid)
	}
	return token, olderThan(dir, lockGrace)
}

// clearStaleGate removes a gate that a dead reclaimer left. An exclusive marker
// named after the gate's token makes one waiter the clearer of the one gate that
// was read, so a gate taken since is never removed. A marker over a minute old is
// a dead clearer's and is passed over.
func clearStaleGate(gate string) bool {
	seen, err := gateToken(gate)
	if err != nil || !olderThan(gate, lockGrace) {
		return false
	}
	key := strings.Map(func(c rune) rune {
		if c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' {
			return c
		}
		return '_'
	}, seen)
	if len(key) > 40 {
		key = key[:40]
	}
	marker := func(n int) string { return gate + ".clear." + key + "." + strconv.Itoa(n) }
	n := 0
	for olderThan(marker(n), lockGrace) {
		n++
	}
	if createExclusive(marker(n), strconv.Itoa(os.Getpid())+"\n", 0o666) != nil {
		return false
	}
	cleared := false
	if current, err := gateToken(gate); err == nil && current == seen && olderThan(gate, lockGrace) {
		cleared = os.Remove(gate) == nil
	}
	_ = os.Remove(marker(n))
	for cleared && n > 0 {
		n--
		_ = os.Remove(marker(n))
	}
	return cleared
}

// gateToken is readToken, but a directory, the gate of an older Talos, has the
// empty token.
func gateToken(gate string) (string, error) {
	info, err := os.Lstat(gate)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", nil
	}
	return readToken(gate)
}

// removeLockDir renames the directory aside before it deletes it, so a racer
// that wrote its token into the dying directory cannot be left believing that it
// holds the lock.
func removeLockDir(dir string) error {
	aside := fmt.Sprintf("%s.rm.%d.%s", dir, os.Getpid(), randomDigits())
	if err := os.Rename(dir, aside); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return os.RemoveAll(dir)
	}
	_ = os.RemoveAll(aside)
	return nil
}

var tokenSeq atomic.Uint64

// newToken is "<pid>:<random>-<seq>", never the same twice.
func newToken() string {
	return fmt.Sprintf("%d:%s-%d", os.Getpid(), randomDigits(), tokenSeq.Add(1))
}

func randomDigits() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return strconv.FormatUint(binary.LittleEndian.Uint64(b[:])%10_000_000_000, 10)
}

// ── Files ───────────────────────────────────────────────────────────────────

// createExclusive makes path with data. An existing name, a link included, is
// fs.ErrExist. A file that could not be written whole is removed again.
func createExclusive(path, data string, perm os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, err = f.WriteString(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

// replaceFile writes data beside path and renames it into place.
func replaceFile(path string, data []byte, perm os.FileMode) error {
	tmp := fmt.Sprintf("%s.%d.%s.tmp", path, os.Getpid(), randomDigits())
	if err := createExclusive(tmp, string(data), perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// readSmall reads at most limit bytes of a regular file. It follows no link and
// never waits on a FIFO.
func readSmall(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, &fs.PathError{Op: "read", Path: path, Err: errNotRegular}
	}
	return io.ReadAll(io.LimitReader(f, limit))
}

func readToken(path string) (string, error) {
	data, err := readSmall(path, 256)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(data), "\n"), nil
}

func olderThan(path string, age time.Duration) bool {
	info, err := os.Lstat(path)
	return err == nil && time.Since(info.ModTime()) > age
}

func isRegular(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func lexists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// realPath resolves links like filepath.EvalSymlinks, but keeps the parts of a
// path that do not exist.
func realPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(realPath(parent), filepath.Base(path))
}

// withDirLock runs fn under an flock of dir. The kernel drops it with the
// process, and goroutines of one process exclude each other too.
func withDirLock(ctx context.Context, dir string, fn func() error) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return fn()
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return &fs.PathError{Op: "flock", Path: dir, Err: err}
		}
		if err := sleep(ctx, 20*time.Millisecond); err != nil {
			return err
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// ── Processes ───────────────────────────────────────────────────────────────

var pidText = regexp.MustCompile(`^[1-9][0-9]{0,8}$`)

func parsePID(s string) (int, bool) {
	if !pidText.MatchString(s) {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil
}

// processGone is true only when the kernel says that there is no such process.
// Another user's process answers EPERM and is alive.
func processGone(pid int) bool {
	return pid > 0 && errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

// groupGone is processGone for a whole process group.
func groupGone(pgid int) bool {
	return pgid > 1 && errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH)
}

// The forms in which a process birth is written down. The first is a boot id and
// a start tick from /proc; the others are the start time that ps prints, as a
// stage record and as a lane claim hold it.
var (
	procBirthForm  = regexp.MustCompile(`^[0-9a-f-]{36}/[0-9]+$`)
	psBirthForm    = regexp.MustCompile(`^[A-Z][a-z]{2}_[A-Z][a-z]{2}_[0-9]+_[0-9:]{8}_[0-9]{4}$`)
	claimBirthForm = regexp.MustCompile(`^[0-9]{14}$`)
)

// processBirth identifies pid beyond its number: never the same for a later
// process with that number, and unchanged by an exec. Empty when it cannot be
// read.
func processBirth(pid int) string {
	if birth := procBirth(pid); birth != "" {
		return birth
	}
	return psBirth(pid)
}

func procBirth(pid int) string {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	// The command name is in parentheses and can hold any character.
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	if len(fields) < 20 {
		return ""
	}
	return strings.TrimSpace(string(boot)) + "/" + fields[19]
}

func psBirth(pid int) string {
	out, _, err := runPS("-p", strconv.Itoa(pid), "-o", "lstart=")
	if err != nil {
		return ""
	}
	return strings.Join(strings.Fields(string(out)), "_")
}

// claimBirth is processBirth in the form a lane claim holds.
func claimBirth(pid int) string {
	birth := processBirth(pid)
	if procBirthForm.MatchString(birth) {
		return birth
	}
	return psDigits(birth)
}

func psDigits(birth string) string {
	started, err := time.Parse("Mon Jan 2 15:04:05 2006", strings.ReplaceAll(birth, "_", " "))
	if err != nil {
		return ""
	}
	return started.Format("20060102150405")
}

// proof is what a saved birth says about the process that has the number now.
type proof int

const (
	proofUnknown proof = iota
	proofSame
	proofDifferent
)

func compareBirths(saved, now string) proof {
	if saved == now {
		return proofSame
	}
	return proofDifferent
}

// claimProof compares the birth in a lane claim. Each form is only compared with
// itself.
func claimProof(saved string, pid int) proof {
	switch {
	case procBirthForm.MatchString(saved):
		if now := processBirth(pid); procBirthForm.MatchString(now) {
			return compareBirths(saved, now)
		}
	case claimBirthForm.MatchString(saved):
		if now := psDigits(psBirth(pid)); now != "" {
			return compareBirths(saved, now)
		}
	}
	return proofUnknown
}

// recordProof compares the birth in a run or stage record. On Linux the time ps
// prints for one process moves with the clock, so there it proves nothing.
func recordProof(saved string, pid int) proof {
	now := processBirth(pid)
	if saved != "" && saved == now {
		return proofSame
	}
	if procBirthForm.MatchString(saved) && procBirthForm.MatchString(now) {
		return proofDifferent
	}
	if !onLinux && psBirthForm.MatchString(saved) && psBirthForm.MatchString(now) {
		return proofDifferent
	}
	return proofUnknown
}

// runCommand matches the command line of a Talos driver, shell or Go.
var runCommand = regexp.MustCompile(`talos.*\.sh.* run|(^|/)talos[^/ ]*( .*)? run( |$)`)

type processInfo struct {
	known   bool // ps showed a process that is no zombie
	command string
}

// describeProcess asks ps about pid. The error is for ps itself failing.
func describeProcess(pid int) (processInfo, error) {
	// -ww: a command cut to a terminal width would not look like a run.
	out, code, err := runPS("-ww", "-o", "stat=,command=", "-p", strconv.Itoa(pid))
	if err != nil {
		return processInfo{}, err
	}
	stat, command, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
	command = strings.TrimSpace(command)
	if code != 0 || command == "" || strings.HasPrefix(stat, "Z") {
		return processInfo{}, nil
	}
	return processInfo{known: true, command: command}, nil
}

// maybeRun is false only when ps shows a live process that is no Talos run.
func maybeRun(pid int) bool {
	info, err := describeProcess(pid)
	return err != nil || !info.known || runCommand.MatchString(info.command)
}

// runPS runs ps with a fixed locale and zone. A ps that ran and found nothing is
// a code, not an error.
func runPS(args ...string) (out []byte, code int, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ps", args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC0")
	out, err = cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() >= 0 {
		return out, exit.ExitCode(), nil
	}
	return out, 0, err
}

// processDir is the working directory of pid, or empty.
func processDir(pid int) string {
	if onLinux {
		dir, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
		if err != nil {
			return ""
		}
		return dir
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "lsof", "-a", "-p", strconv.Itoa(pid), "-d", "cwd", "-Fn").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		if dir, ok := strings.CutPrefix(line, "n"); ok {
			return dir
		}
	}
	return ""
}

package leases

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// The ledger lock is the one scripts/pipeline-lock.sh takes: the directory
// "<ledger>.lock.d", claimed by the O_EXCL create of its "pid" file, which holds
// "<pid>:<unique>". The reclaim gate and the clear markers keep the names and
// the rules of that script too, so shell and Go runs exclude each other.
const (
	lockPoll  = 200 * time.Millisecond
	lockGrace = time.Minute
)

var (
	errLockTimeout = errors.New("timed out waiting for the ledger lock")
	errLockLost    = errors.New("the ledger lock was lost before the write")
)

var tokenSeq atomic.Uint64

// prober answers whether a process runs, with signal 0, which is never delivered.
type prober struct {
	othersLive bool
}

func (p prober) live(pid int64) bool {
	if pid < 0 || pid > math.MaxInt32 {
		return false
	}
	return probeAnswer(syscall.Kill(int(pid), 0), p.othersLive)
}

// probeAnswer reads the answer of a signal 0. EPERM means that the process runs
// under another user. v0.29.0 reads that as dead, and so does othersLive=false.
func probeAnswer(err error, othersLive bool) bool {
	return err == nil || (othersLive && errors.Is(err, syscall.EPERM))
}

// fileLock is one held lock. Its token is on disk for as long as it is held.
type fileLock struct {
	dir   string
	token string
}

func randomHex() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func newToken() string {
	return strconv.Itoa(os.Getpid()) + ":" + randomHex() + "-" + strconv.FormatUint(tokenSeq.Add(1), 10)
}

// acquireLock takes the lock of resource. It polls every 0.2 s for wait seconds
// and at least once, and gives up early only when ctx ends or when the lock
// directory cannot be created at all.
func acquireLock(ctx context.Context, resource string, wait int64, probe prober) (*fileLock, error) {
	dir := resource + ".lock.d"
	tries := max(wait*5, 1)
	for n := int64(0); ; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		lock, err := claimLock(dir)
		if lock != nil || err != nil {
			return lock, err
		}
		if reclaimLock(dir, probe) {
			continue
		}
		n++
		if n >= tries {
			return nil, errLockTimeout
		}
		if err := sleep(ctx, lockPoll); err != nil {
			return nil, err
		}
	}
}

// claimLock makes one attempt. Nil and nil mean that somebody else holds the lock.
func claimLock(dir string) (*fileLock, error) {
	if err := os.Mkdir(dir, 0o777); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return nil, nil
		}
		return nil, err
	}
	token := newToken()
	created, err := createExclusive(filepath.Join(dir, "pid"), token)
	switch {
	case created && err == nil:
		return &fileLock{dir: dir, token: token}, nil
	case created:
		// The claim is ours but its token is not whole: give it up at once.
		_ = removeLockDir(dir)
		return nil, err
	case errors.Is(err, fs.ErrExist), errors.Is(err, fs.ErrNotExist):
		return nil, nil
	}
	// Removes the directory only while nobody has claimed it.
	_ = syscall.Rmdir(dir)
	return nil, err
}

// reclaimLock removes a lock whose holder is gone and reports whether it cleared
// anything. A holder that died inside the claim window left no token: that lock
// goes once its directory is over the grace period old. It acts only under the
// reclaim gate and only while the token is still the one it judged.
func reclaimLock(dir string, probe prober) bool {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return false
	}
	pidFile := filepath.Join(dir, "pid")
	holder, readable := readToken(pidFile)
	if !readable {
		return false
	}
	pid, _, _ := strings.Cut(holder, ":")
	if pid != "" {
		if probe.live(pidNumber(pid)) {
			return false
		}
	} else if !olderThanGrace(dir) {
		return false
	}
	gate := dir + ".reclaim"
	token := newToken()
	created, err := createExclusive(gate, token)
	if !created {
		return clearStaleGate(gate)
	}
	if err != nil {
		_ = os.Remove(gate)
		return false
	}
	removed := false
	if now, ok := readToken(pidFile); ok && now == holder && (pid != "" || olderThanGrace(dir)) {
		removed = removeLockDir(dir) == nil
	}
	// After a stall past the grace period the path may hold another gate.
	if now, _ := readToken(gate); now == token {
		_ = os.Remove(gate)
	}
	return removed
}

// clearStaleGate removes a gate left by a reclaimer that died inside it. One
// waiter wins the right to clear the one gate it read, with a marker keyed to
// that gate's token, so a gate taken since is never touched.
func clearStaleGate(gate string) bool {
	seen, _ := readToken(gate)
	if !olderThanGrace(gate) {
		return false
	}
	marker := gate + ".clear." + gateKey(seen) + "."
	n := 0
	for olderThanGrace(marker + strconv.Itoa(n)) {
		n++
	}
	own := marker + strconv.Itoa(n)
	if created, _ := createExclusive(own, strconv.Itoa(os.Getpid())); !created {
		return false
	}
	cleared := false
	if now, _ := readToken(gate); now == seen && olderThanGrace(gate) {
		if info, err := os.Lstat(gate); err == nil && info.IsDir() {
			cleared = syscall.Rmdir(gate) == nil
		} else {
			cleared = syscall.Unlink(gate) == nil
		}
	}
	_ = os.Remove(own)
	for cleared && n > 0 {
		n--
		_ = os.Remove(marker + strconv.Itoa(n))
	}
	return cleared
}

func gateKey(token string) string {
	key := strings.Map(func(r rune) rune {
		if (r >= '0' && r <= '9') || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') {
			return r
		}
		return '_'
	}, token)
	return key[:min(len(key), 40)]
}

// held reports whether this lock's token is still the one on disk.
func (l *fileLock) held() bool {
	token, _ := readToken(filepath.Join(l.dir, "pid"))
	return token == l.token
}

// release removes the lock only while it is still this one.
func (l *fileLock) release() {
	if l.held() {
		_ = removeLockDir(l.dir)
	}
}

// removeLockDir renames the directory aside first, so that a racer which creates
// its pid file late cannot be left holding a lock that is half deleted.
func removeLockDir(dir string) error {
	aside := dir + ".rm." + strconv.Itoa(os.Getpid()) + "." + randomHex()
	if err := os.Rename(dir, aside); err != nil {
		return err
	}
	_ = os.RemoveAll(aside)
	return nil
}

// createExclusive creates path holding content and a newline. created is true
// when this call made the file, also when writing it then failed.
func createExclusive(path, content string) (created bool, err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return false, err
	}
	_, err = f.WriteString(content + "\n")
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return true, err
}

// readToken reads a token file. A missing one is an empty token. ok is false for
// a file that is there and cannot be read, which says nothing about its holder.
func readToken(path string) (token string, ok bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", errors.Is(err, fs.ErrNotExist)
	}
	return strings.TrimRight(string(data), "\n"), true
}

// olderThanGrace compares a file time, so it reads the machine's clock and not
// the caller's.
func olderThanGrace(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && time.Since(info.ModTime()) > lockGrace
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

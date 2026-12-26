package queue

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// ── the local lock (scripts/pipeline-lock.sh) ───────────────────────────────
//
// A lock is the directory <resource>.lock.d with a file `pid` holding
// "<pid>:<token>". The exclusive create of that file is the claim. A lock whose
// process is gone is reclaimed under the gate file <resource>.lock.d.reclaim, so a
// stale reading can never remove a lock that changed hands. v0.29.0 processes and
// this package exclude each other through it.

const (
	lockGrace = time.Minute
	lockSpin  = 200 * time.Millisecond
)

var lockSeq atomic.Int64

func lockToken() string {
	return fmt.Sprintf("%d:%d%d-%d", os.Getpid(), rand.IntN(32768), rand.IntN(32768), lockSeq.Add(1))
}

// FileLock is a local lock the queue took itself.
type FileLock struct {
	dir   string
	token string
}

// Path is the lock directory.
func (l *FileLock) Path() string { return l.dir }

// Token is the text of the lock's pid file while it is held.
func (l *FileLock) Token() string { return l.token }

// Held says whether the lock is still this holder's.
func (l *FileLock) Held() bool {
	return l != nil && l.token != "" && readLockText(filepath.Join(l.dir, "pid")) == l.token
}

// Release removes the lock while it is still this holder's.
func (l *FileLock) Release() {
	if l.Held() {
		removeLockDir(l.dir)
	}
}

// exclusiveCreate is true when this call created the file with the text in it.
func exclusiveCreate(path, text string) bool {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return false
	}
	_, werr := f.WriteString(text + "\n")
	if cerr := f.Close(); werr != nil || cerr != nil {
		_ = os.Remove(path)
		return false
	}
	return true
}

func readLockText(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimRight(string(b), "\n")
}

// pastGrace: the path is over a minute old, by the wall clock its mtime is on.
func pastGrace(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && time.Since(st.ModTime()) > lockGrace
}

// processLive reads a process this user may not signal as live.
func processLive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

// holderPID is the pid in front of a token; 0 when there is none.
func holderPID(text string) int {
	digits, _, _ := strings.Cut(text, ":")
	n, err := strconv.Atoi(strings.TrimSpace(digits))
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// acquireLock takes the lock on resource, or gives up after timeout.
func acquireLock(ctx context.Context, resource string, timeout time.Duration) (*FileLock, bool) {
	dir := resource + ".lock.d"
	pidFile, gate := filepath.Join(dir, "pid"), dir+".reclaim"
	tries := int(timeout / lockSpin)
	if tries < 1 {
		tries = 1
	}
	for try := 0; ; {
		if ctx.Err() != nil {
			return nil, false
		}
		if os.Mkdir(dir, 0o777) == nil {
			if token := lockToken(); exclusiveCreate(pidFile, token) {
				return &FileLock{dir: dir, token: token}, true
			}
		}
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			holder := readLockText(pidFile)
			pid := holderPID(holder)
			dead := false
			if holder != "" {
				dead = pid == 0 || !processLive(pid)
			} else {
				dead = pastGrace(dir)
			}
			if dead {
				mine := lockToken()
				if exclusiveCreate(gate, mine) {
					if readLockText(pidFile) == holder && (holder != "" || pastGrace(dir)) {
						removeLockDir(dir)
					}
					if readLockText(gate) == mine {
						_ = os.Remove(gate)
					}
					continue
				}
				if clearStaleGate(gate) {
					continue
				}
			}
		}
		if try++; try >= tries {
			return nil, false
		}
		if sleepContext(ctx, lockSpin) != nil {
			return nil, false
		}
	}
}

// removeLockDir renames the directory aside first, so a racer that creates its pid
// file in the dying one is not left believing that it holds the lock.
func removeLockDir(dir string) {
	aside := fmt.Sprintf("%s.rm.%d.%d", dir, os.Getpid(), rand.IntN(32768))
	if os.Rename(dir, aside) == nil {
		_ = os.RemoveAll(aside)
		return
	}
	_ = os.RemoveAll(dir)
}

var gateKeyRE = regexp.MustCompile(`[^A-Za-z0-9]`)

// clearStaleGate removes a gate whose taker died inside it. Only the gate that was
// read can go: the right to clear it is an exclusive marker keyed to its token.
func clearStaleGate(gate string) bool {
	seen := readLockText(gate)
	if !pastGrace(gate) {
		return false
	}
	key := gateKeyRE.ReplaceAllString(seen, "_")
	if len(key) > 40 {
		key = key[:40]
	}
	claim := gate + ".clear." + key + "."
	n := 0
	for pastGrace(claim + strconv.Itoa(n)) {
		n++
	}
	if !exclusiveCreate(claim+strconv.Itoa(n), strconv.Itoa(os.Getpid())) {
		return false
	}
	// os.Remove takes the empty directory an older version left, and never a full one.
	cleared := readLockText(gate) == seen && pastGrace(gate) && os.Remove(gate) == nil
	_ = os.Remove(claim + strconv.Itoa(n))
	for i := n - 1; cleared && i >= 0; i-- {
		_ = os.Remove(claim + strconv.Itoa(i))
	}
	return cleared
}

// withWorktreeLock serialises changes to the shared worktree metadata. After ten
// seconds it goes on without the lock: a stuck one must not stop the queue.
func (r *runner) withWorktreeLock(ctx context.Context, change func()) {
	lock, ok := acquireLock(ctx, filepath.Join(r.common, "talos-worktree"), 10*time.Second)
	if !ok && ctx.Err() == nil {
		r.diagnose("pipeline-lock: timed out after 10s waiting for lock on 'talos-worktree' -- proceeding without it")
	}
	change()
	lock.Release()
}

// takeBase takes the base's lock, through the caller when it supplies one. In both
// cases it is the v0.29.0 lock directory, taken without a wait.
func (r *runner) takeBase(ctx context.Context) error {
	resource := filepath.Join(r.common, "talos-queue-"+lockNameRE.ReplaceAllString(r.base, "_"))
	if r.q.opt.AcquireBase == nil {
		lock, ok := acquireLock(ctx, resource, 0)
		if ok {
			r.lock = lock
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !ok {
			return endWith("wait", "queue-busy")
		}
		return nil
	}
	dir := resource + ".lock.d"
	lock, ok, err := r.q.opt.AcquireBase(ctx, LockRequest{Base: r.base, GitDir: r.common, Path: dir})
	if ok && lock != nil {
		r.lock = lock // released on every way out
	}
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	if err != nil {
		r.relay("lock", err.Error())
		return endWith("wait", "queue-busy")
	}
	if r.lock == nil {
		return endWith("wait", "queue-busy")
	}
	// A lock somewhere else would keep no v0.29.0 process out.
	if pid := holderPID(readLockText(filepath.Join(dir, "pid"))); pid == 0 || !processLive(pid) || !r.lock.Held() {
		r.diagnose("queue: the supplied base lock does not hold %s", dir)
		return endWith("wait", "queue-busy")
	}
	return nil
}

// ── the remote lock (merge.queue_lock: remote) ──────────────────────────────
//
// One pass per base across machines: refs/talos/queue-lock/<base> on origin names
// a parentless commit with an empty tree whose message holds the holder, its pid
// and an expiry in epoch seconds. Every write is a compare-and-swap push against
// the commit that was read, so two machines never both hold it.

const seenLockRef = "refs/talos/seen/queue-lock"

type remoteLock struct {
	ref string
	ttl int64
	// sha is the lock commit this pass holds; empty is none.
	sha string
	// tried is the last commit a push offered, for a cancelled acquire.
	tried string
}

type lockHolder struct {
	sha     string
	who     string
	expires int64
}

var (
	lockNameRE   = regexp.MustCompile(`[^A-Za-z0-9._-]`)
	holderCharRE = regexp.MustCompile(`[^A-Za-z0-9@._-]`)
	holderRE     = regexp.MustCompile(`^[A-Za-z0-9@._-]+$`)
	expiresRE    = regexp.MustCompile(`^[1-9][0-9]{0,11}$`)
)

func lockHolderName() string {
	who, host := "unknown", ""
	if u, err := user.Current(); err == nil && u.Username != "" {
		who = u.Username
	}
	if h, err := os.Hostname(); err == nil {
		host, _, _ = strings.Cut(h, ".")
	}
	return holderCharRE.ReplaceAllString(who+"@"+host, "_")
}

// lockMessage is the lock commit's message, byte for byte as v0.29.0 writes it.
func lockMessage(holder string, pid int, expires int64) string {
	return fmt.Sprintf("talos queue lock\n\nholder=%s\npid=%d\nexpires=%d\n", holder, pid, expires)
}

// parseLock reads a lock commit. Anything but exactly one well-formed holder and
// one expiry is unreadable, and an unreadable lock is never an expired one.
func parseLock(commit string) (who string, expires int64, ok bool) {
	var holders, expiries []string
	for _, l := range strings.Split(commit, "\n") {
		if v, found := strings.CutPrefix(l, "holder="); found {
			holders = append(holders, v)
		}
		if v, found := strings.CutPrefix(l, "expires="); found {
			expiries = append(expiries, v)
		}
	}
	if len(holders) != 1 || len(expiries) != 1 || !holderRE.MatchString(holders[0]) || !expiresRE.MatchString(expiries[0]) {
		return "", 0, false
	}
	n, err := strconv.ParseInt(expiries[0], 10, 64)
	return holders[0], n, err == nil
}

func (r *runner) lockCommit(ctx context.Context) (string, bool) {
	tree, code := r.git.raw(ctx, []byte{}, "mktree")
	id := strings.TrimSpace(string(tree))
	if code != 0 || !isSHA(id) {
		return "", false
	}
	g := r.git
	g.env = []string{
		"GIT_AUTHOR_NAME=talos", "GIT_AUTHOR_EMAIL=talos@invalid",
		"GIT_COMMITTER_NAME=talos", "GIT_COMMITTER_EMAIL=talos@invalid",
	}
	message := lockMessage(lockHolderName(), r.q.opt.RunPID, r.q.now().Unix()+r.remote.ttl)
	out, code := g.raw(ctx, []byte(message), "commit-tree", id)
	commit := strings.TrimSpace(string(out))
	return commit, code == 0 && isSHA(commit)
}

// lockPush is one compare-and-swap write: commit replaces expected ("" is no ref
// yet), or the ref is deleted when commit is empty.
func (r *runner) lockPush(ctx context.Context, commit, expected string) bool {
	lease := "--force-with-lease=" + r.remote.ref + ":" + expected
	if commit == "" {
		return r.git.ok(ctx, "push", "-q", lease, "origin", "--delete", r.remote.ref)
	}
	return r.git.ok(ctx, "push", "-q", lease, "origin", commit+":"+r.remote.ref)
}

// lockSHA is the commit origin's lock ref names, "" when it is free.
func (r *runner) lockSHA(ctx context.Context) (string, bool) {
	out, code := r.git.run(ctx, "ls-remote", "--refs", "origin", r.remote.ref)
	if code != 0 {
		return "", false
	}
	if out == "" {
		return "", true
	}
	sha, name, _ := strings.Cut(out, "\t")
	return sha, name == r.remote.ref && isSHA(sha)
}

// lockRead reads origin's lock; ok is false when it cannot be read whole.
func (r *runner) lockRead(ctx context.Context) (h lockHolder, ok bool) {
	h.sha, ok = r.lockSHA(ctx)
	if !ok || h.sha == "" {
		return h, ok
	}
	if !r.git.ok(ctx, "fetch", "-q", "--no-tags", "origin", "+"+r.remote.ref+":"+seenLockRef) {
		return h, false
	}
	commit, code := r.git.run(ctx, "cat-file", "commit", h.sha)
	if code != 0 {
		return h, false
	}
	h.who, h.expires, ok = parseLock(commit)
	return h, ok
}

// acquireRemote takes the remote lock. When it is busy, the `holder=` and
// `retry_after_s=` lines are emitted and held names its expiry. A lock that cannot
// be read ends the pass, or with retry counts as busy.
func (r *runner) acquireRemote(ctx context.Context, retry bool) (got bool, held lockHolder, err error) {
	for try := 0; try < 3; try++ {
		commit, ok := r.lockCommit(ctx)
		if !ok {
			return false, lockHolder{}, ctx.Err()
		}
		r.remote.tried = commit
		if r.lockPush(ctx, commit, "") {
			r.remote.sha = commit
			return true, lockHolder{}, ctx.Err()
		}
		held, ok = r.lockRead(ctx)
		if err := ctx.Err(); err != nil {
			return false, lockHolder{}, err
		}
		if held.sha == commit {
			// The push landed and only its answer was lost.
			r.remote.sha = commit
			return true, lockHolder{}, nil
		}
		if !ok {
			if retry {
				return false, lockHolder{}, nil
			}
			return false, lockHolder{}, endWith("wait", "queue-state-unverified")
		}
		if held.sha == "" {
			continue // released between the push and the read
		}
		now := r.q.now().Unix()
		if held.expires > now {
			r.emit("holder", held.who)
			r.emit("retry_after_s", strconv.FormatInt(held.expires-now, 10))
			return false, held, nil
		}
		took := r.lockPush(ctx, commit, held.sha)
		if !took {
			at, ok := r.lockSHA(ctx)
			took = ok && at == commit
		}
		if took {
			r.remote.sha = commit
			r.emit("note", "reason=queue-lock-reclaimed from="+held.who)
			return true, lockHolder{}, ctx.Err()
		}
	}
	who := held.who
	if who == "" {
		who = "unknown"
	}
	r.emit("holder", who)
	return false, held, ctx.Err()
}

// keepLocks is the heartbeat, at every nap and before each landing. A base lock
// that changed hands, or a lease that cannot be renewed, ends the pass with nothing
// more merged.
func (r *runner) keepLocks(ctx context.Context) error {
	if r.lock != nil && !r.lock.Held() {
		return endWith("wait", "queue-lock-lost")
	}
	if r.remote == nil || r.remote.sha == "" {
		return nil
	}
	was := r.remote.sha
	if commit, ok := r.lockCommit(ctx); ok {
		renewed := r.lockPush(ctx, commit, was)
		if !renewed && ctx.Err() == nil {
			at, ok := r.lockSHA(ctx)
			renewed = ok && at == commit
		}
		if renewed {
			r.remote.sha = commit
			return ctx.Err()
		}
		r.remote.tried = commit
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Nothing is written once the lease is in doubt. What may still be this pass's
	// own lock is given back; the compare-and-swap leaves anyone else's alone.
	r.remote.sha = ""
	r.lockPush(ctx, "", was)
	return endWith("wait", "queue-lock-lost")
}

// releaseRemote deletes the lock while it is still this pass's.
func (r *runner) releaseRemote(ctx context.Context) {
	if r.remote == nil || r.remote.sha == "" {
		return
	}
	if !r.lockPush(ctx, "", r.remote.sha) {
		r.diagnose("warn reason=queue-lock-release-failed ref=%s", r.remote.ref)
	}
	r.remote.sha = ""
}

// relock takes the released remote lock again for the next pass. Another holder is
// waited out as its expiry says, in naps that honour a stop request, for no longer
// than the candidate limit in all.
func (r *runner) relock(ctx context.Context) error {
	deadline := r.q.now().Add(r.limit)
	left := r.limit
	for {
		r.pairs = nil
		if err := r.stopCheck(ctx); err != nil {
			return err
		}
		got, held, err := r.acquireRemote(ctx, true)
		if err != nil {
			return err
		}
		if got {
			if !r.q.now().Before(deadline) {
				r.releaseRemote(ctx)
				return endWith("wait", "queue-busy")
			}
			r.retook = true
			return nil
		}
		if rest := deadline.Sub(r.q.now()); left > rest {
			left = rest
		}
		if left <= 0 {
			return endWith("wait", "queue-busy")
		}
		wait := pollEvery
		if held.expires > 0 {
			wait = time.Duration(held.expires-r.q.now().Unix()) * time.Second
		}
		if wait <= 0 {
			wait = time.Second
		}
		if wait > left {
			wait = left
		}
		left -= wait
		for wait > 0 {
			nap := wait
			if nap > pollEvery {
				nap = pollEvery
			}
			if rest := deadline.Sub(r.q.now()); nap > rest {
				nap = rest
			}
			if nap <= 0 {
				return endWith("wait", "queue-busy")
			}
			if err := r.nap(ctx, nap); err != nil {
				return err
			}
			if !r.q.now().Before(deadline) {
				return endWith("wait", "queue-busy")
			}
			wait -= nap
		}
	}
}

package landing

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// This file holds everything that lives under the git common directory: the
// advisory lock directories of pipeline-lock.sh, the landing record of
// pipeline-landing.sh and the issue lease ledger of talos.sh. All three keep
// the v0.29.0 names and formats, so both versions exclude and recover each
// other in the same clone.

const (
	lockSpin       = 200 * time.Millisecond
	lockGrace      = time.Minute
	vcsLockWait    = 10 * time.Second
	leaseLockWait  = 10 * time.Second
	leaseReclaim   = 10
	leaseTTLFloor  = 1800
	noValue        = "-"
	lockDirSuffix  = ".lock.d"
	lockPIDFile    = "pid"
	gateSuffix     = ".reclaim"
	maxPIDForProbe = math.MaxInt32
)

var (
	numberRE = regexp.MustCompile(`^[1-9][0-9]*$`)
	digitsRE = regexp.MustCompile(`^[0-9]+$`)
	shaRE    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	stepsRE  = regexp.MustCompile(`^-(,[1-9][0-9]*[.][a-z-]+)*$`)
	issuesRE = regexp.MustCompile(`^[1-9][0-9]*(,[1-9][0-9]*)*$`)

	errLockTimeout  = errors.New("landing: timed out waiting for the lock")
	errLeaseLock    = errors.New("landing: lease ledger lock timed out")
	errLeaseLedger  = errors.New("landing: lease ledger unavailable")
	errRecordExists = errors.New("landing: a pending landing record already exists")
	errRecordMoved  = errors.New("landing: the landing record changed or its lock is not held")
	errNoRecord     = errors.New("landing: no readable landing record")
)

// MembersUnknownError reports a record written before the batch snapshot was
// part of the format. It is never upgraded: today's open issues cannot prove
// which members the merge closed.
type MembersUnknownError struct {
	Lead int
}

func (e *MembersUnknownError) Error() string {
	return fmt.Sprintf("landing: the record of issue %d predates batch snapshots", e.Lead)
}

// ── locks ───────────────────────────────────────────────────────────────────

type fileLock struct {
	resource string
	token    string
}

var tokenSeq atomic.Uint64

// newToken is unique per claim: "<pid>:<random>-<seq>". Readers take the text
// before the colon as the holder's pid.
func newToken() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%d:%d-%d", os.Getpid(), binary.BigEndian.Uint64(b[:]), tokenSeq.Add(1))
}

// createExcl is the claim: only the call that creates the file owns it. A file
// left empty by a failed write is a claimant that died inside the window, and
// is reclaimed by age.
func createExcl(path, content string) bool {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return false
	}
	_, werr := f.WriteString(content + "\n")
	cerr := f.Close()
	return werr == nil && cerr == nil
}

func readToken(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimRight(string(b), "\n")
}

func olderThanGrace(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && time.Since(fi.ModTime()) > lockGrace
}

func pathExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// absent is stricter than !pathExists: a path that cannot be examined is not
// known to be missing.
func absent(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist)
}

func isDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// pidLive probes a process with signal 0. A process of another user (EPERM)
// exists, so it counts as live; bash's `kill -0` reads it as dead.
func pidLive(s string) bool {
	if !digitsRE.MatchString(s) {
		return false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n > maxPIDForProbe {
		return false
	}
	err = syscall.Kill(n, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// removeLockDir renames the directory aside first, so a racer that creates its
// pid file in a dying directory is never left believing it holds the lock.
func removeLockDir(dir string) {
	aside := fmt.Sprintf("%s.rm.%d.%d", dir, os.Getpid(), tokenSeq.Add(1))
	if err := os.Rename(dir, aside); err == nil {
		_ = os.RemoveAll(aside)
		return
	}
	_ = os.RemoveAll(dir)
}

// clearStaleGate removes a reclaim gate over a minute old, and only the very
// gate it read: the right to clear it is claimed with a marker keyed to the
// gate's token, and both token and age are checked again under that claim.
func clearStaleGate(gate string) bool {
	seen := readToken(gate)
	if !olderThanGrace(gate) {
		return false
	}
	key := strings.Map(func(r rune) rune {
		if isAlnum(r) {
			return r
		}
		return '_'
	}, seen)
	if len(key) > 40 {
		key = key[:40]
	}
	claim := gate + ".clear." + key
	n := 0
	for olderThanGrace(claim + "." + strconv.Itoa(n)) {
		n++
	}
	if !createExcl(claim+"."+strconv.Itoa(n), strconv.Itoa(os.Getpid())) {
		return false
	}
	cleared := false
	if readToken(gate) == seen && olderThanGrace(gate) {
		// An empty directory is a gate of an older version; Remove takes both.
		cleared = os.Remove(gate) == nil
	}
	_ = os.Remove(claim + "." + strconv.Itoa(n))
	for cleared && n > 0 {
		n--
		_ = os.Remove(claim + "." + strconv.Itoa(n))
	}
	return cleared
}

// acquireLock takes "<resource>.lock.d". It never goes on without the lock:
// after the timeout it returns errLockTimeout. A timeout of zero still tries
// once, and reclaims a dead holder's lock.
func acquireLock(ctx context.Context, resource string, timeout time.Duration) (*fileLock, error) {
	dir := resource + lockDirSuffix
	pidfile := filepath.Join(dir, lockPIDFile)
	tries := int(timeout / lockSpin)
	if tries < 1 {
		tries = 1
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := os.Mkdir(dir, 0o777); err == nil {
			token := newToken()
			if createExcl(pidfile, token) {
				return &fileLock{resource: resource, token: token}, nil
			}
		}
		if isDir(dir) && reclaimLock(dir, pidfile) {
			continue
		}
		tries--
		if tries <= 0 {
			return nil, errLockTimeout
		}
		if err := sleepContext(ctx, lockSpin); err != nil {
			return nil, err
		}
	}
}

// reclaimLock removes the lock of a dead holder. It reports whether the caller
// should try its claim again at once.
func reclaimLock(dir, pidfile string) bool {
	holder := readToken(pidfile)
	pid, _, _ := strings.Cut(holder, ":")
	if pid != "" {
		if pidLive(pid) {
			return false
		}
	} else if !olderThanGrace(dir) {
		return false
	}
	gate := dir + gateSuffix
	token := newToken()
	if !createExcl(gate, token) {
		return clearStaleGate(gate)
	}
	removed := false
	if readToken(pidfile) == holder && (pid != "" || olderThanGrace(dir)) {
		removeLockDir(dir)
		removed = !pathExists(dir)
	}
	// Only our own gate: after a stall past the grace it was cleared, and the
	// path may hold another reclaimer's.
	if readToken(gate) == token {
		_ = os.Remove(gate)
	}
	return removed
}

func (l *fileLock) held() bool {
	return l != nil && l.token != "" && readToken(filepath.Join(l.resource+lockDirSuffix, lockPIDFile)) == l.token
}

func (l *fileLock) release() {
	if l.held() {
		removeLockDir(l.resource + lockDirSuffix)
	}
}

// lockHolder is the text before the colon of the token on disk.
func lockHolder(resource string) (string, bool) {
	pid, rest, ok := strings.Cut(readToken(filepath.Join(resource+lockDirSuffix, lockPIDFile)), ":")
	return pid, ok && rest != "" && numberRE.MatchString(pid)
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func isAlnum(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

// ── paths ───────────────────────────────────────────────────────────────────

type statePaths struct {
	record   string // <common>/talos/landing-<base>
	baseLock string // <common>/talos-queue-<base>
	vcsLock  string // <common>/talos-landing
	lease    string // <common>/talos-lease.ledger
}

// fileSafe replaces each character outside [A-Za-z0-9._-] with one underscore.
func fileSafe(s string) string {
	return strings.Map(func(r rune) rune {
		if isAlnum(r) || r == '.' || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, s)
}

func newStatePaths(common, base string) (statePaths, error) {
	if !filepath.IsAbs(common) || !isDir(common) {
		return statePaths{}, fmt.Errorf("landing: git common directory %q is not an absolute directory", common)
	}
	state := filepath.Join(common, "talos")
	if !isDir(state) {
		if err := os.MkdirAll(state, 0o700); err != nil {
			return statePaths{}, err
		}
	}
	name := fileSafe(base)
	return statePaths{
		record:   filepath.Join(state, "landing-"+name),
		baseLock: filepath.Join(common, "talos-queue-"+name),
		vcsLock:  filepath.Join(common, "talos-landing"),
		lease:    filepath.Join(common, "talos-lease.ledger"),
	}, nil
}

// scopeHash is `printf '%s\0' <parts> | git hash-object --stdin`: the blob id
// of the repository identity a landing belongs to.
func scopeHash(parts []string) string {
	var body strings.Builder
	for _, p := range parts {
		body.WriteString(p)
		body.WriteByte(0)
	}
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", body.Len())
	h.Write([]byte(body.String()))
	return hex.EncodeToString(h.Sum(nil))
}

// ── the landing record ──────────────────────────────────────────────────────

// Step is one recorded piece of bookkeeping of a confirmed landing.
type Step string

const (
	StepRequeued     Step = "requeued"
	StepClosed       Step = "closed"
	StepCloses       Step = "closes"
	StepPartOf       Step = "part-of"
	StepSilent       Step = "silent"
	StepSiblings     Step = "siblings"
	StepRetry        Step = "retry"
	StepLabelled     Step = "labelled"
	StepCleared      Step = "cleared"
	StepStage        Step = "stage"
	StepBoard        Step = "board"
	stepBoardDone    Step = "board-done"
	StepRemoved      Step = "removed"
	StepDesign       Step = "design"
	StepNotice       Step = "notice"
	StepMergedNotice Step = "merged-notice"
	StepClosedNotice Step = "closed-notice"
	StepMergedEvent  Step = "merged-event"
	StepClosedEvent  Step = "closed-event"
	StepSpend        Step = "spend"
)

func (s Step) known() bool {
	switch s {
	case StepRequeued, StepClosed, StepCloses, StepPartOf, StepSilent, StepSiblings, StepRetry,
		StepLabelled, StepCleared, StepStage, StepBoard, stepBoardDone, StepRemoved, StepDesign, StepNotice,
		StepMergedNotice, StepClosedNotice, StepMergedEvent, StepClosedEvent, StepSpend:
		return true
	}
	for _, try := range []string{"-first", "-second", "-last"} {
		if name, ok := strings.CutSuffix(string(s), try); ok {
			switch Step(name) {
			case StepBoard, stepBoardDone, StepStage, StepCleared, StepLabelled:
				return true
			}
		}
	}
	return false
}

// Record is one pending landing: `<scope> <pr> <lead> <head> <tree|-> <ci|->
// <issues> <pid> <steps>` on one line of <common>/talos/landing-<base>.
type Record struct {
	Scope string
	PR    int
	Lead  int
	Head  string
	// Tree is the tested tree of a queued merge, empty for a direct one.
	Tree string
	// CIRuns is the CI run count read before the merge, empty when unknown.
	CIRuns string
	// Issues holds the lead, then its batch members.
	Issues []int
	// PID is the process that wrote the record last.
	PID int
	// Steps is the raw step list: "-", then ",<issue>.<step>" per step.
	Steps string

	line string
}

// Has reports whether a step of an issue is recorded.
func (r *Record) Has(issue int, step Step) bool {
	return strings.Contains(r.Steps+",", ","+strconv.Itoa(issue)+"."+string(step)+",")
}

// Names reports whether the landing covers an issue.
func (r *Record) Names(issue int) bool {
	for _, n := range r.Issues {
		if n == issue {
			return true
		}
	}
	return false
}

// key is the part of the record that never changes during its life.
func (r *Record) key() string {
	return strings.Join([]string{
		r.Scope, strconv.Itoa(r.PR), strconv.Itoa(r.Lead), r.Head,
		orDash(r.Tree), orDash(r.CIRuns), joinInts(r.Issues),
	}, " ")
}

func orDash(s string) string {
	if s == "" {
		return noValue
	}
	return s
}

func undash(s string) string {
	if s == noValue {
		return ""
	}
	return s
}

func joinInts(ns []int) string {
	parts := make([]string, len(ns))
	for i, n := range ns {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ",")
}

// ParseRecord reads the content of a record file. Anything but exactly one
// complete, well-formed line is an error, so nothing is guessed from a damaged
// record. A line without the batch snapshot is a *MembersUnknownError.
func ParseRecord(data []byte) (*Record, error) {
	text := string(data)
	line, rest, ok := strings.Cut(text, "\n")
	if !ok || rest != "" || strings.ContainsRune(line, 0) {
		return nil, errNoRecord
	}
	f := strings.FieldsFunc(line, func(r rune) bool { return r == ' ' || r == '\t' })
	if len(f) < 6 || len(f) > 9 {
		return nil, errNoRecord
	}
	if !numberRE.MatchString(f[1]) || !numberRE.MatchString(f[2]) || !shaRE.MatchString(f[3]) ||
		f[4] != noValue && !shaRE.MatchString(f[4]) || f[5] != noValue && !digitsRE.MatchString(f[5]) {
		return nil, errNoRecord
	}
	r := &Record{Scope: f[0], Head: f[3], Tree: undash(f[4]), CIRuns: undash(f[5]), line: line}
	var err error
	if r.PR, err = strconv.Atoi(f[1]); err != nil {
		return nil, errNoRecord
	}
	if r.Lead, err = strconv.Atoi(f[2]); err != nil {
		return nil, errNoRecord
	}
	if len(f) == 6 {
		return nil, &MembersUnknownError{Lead: r.Lead}
	}
	if len(f) != 9 || !issuesRE.MatchString(f[6]) || !numberRE.MatchString(f[7]) || !stepsRE.MatchString(f[8]) {
		return nil, errNoRecord
	}
	for _, s := range strings.Split(f[6], ",") {
		n, err := strconv.Atoi(s)
		if err != nil || r.Names(n) {
			return nil, errNoRecord
		}
		r.Issues = append(r.Issues, n)
	}
	if r.Issues[0] != r.Lead {
		return nil, errNoRecord
	}
	if r.PID, err = strconv.Atoi(f[7]); err != nil {
		return nil, errNoRecord
	}
	r.Steps = f[8]
	for _, s := range strings.Split(r.Steps, ",")[1:] {
		id, step, _ := strings.Cut(s, ".")
		n, err := strconv.Atoi(id)
		if err != nil || !r.Names(n) || !Step(step).known() {
			return nil, errNoRecord
		}
	}
	return r, nil
}

func readRecord(path string) (*Record, error) {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, errNoRecord
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, errNoRecord
	}
	return ParseRecord(b)
}

// syncDir makes a create, rename or remove in dir durable. A file system that
// has no directory sync answers EINVAL or ENOTSUP; the entry is then as durable
// as that file system makes it.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	_ = d.Close()
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP) {
		return nil
	}
	return err
}

// writeTemp writes content to a new file next to path and syncs it.
func writeTemp(path, content string) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(content)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// beginRecord writes the intent of a merge before the merge is sent. The hard
// link fails when a record exists, so a pending landing is never overwritten.
func beginRecord(path string, lock *fileLock, r *Record) error {
	if !lock.held() {
		return errRecordMoved
	}
	if !absent(path) {
		return errRecordExists
	}
	r.PID = os.Getpid()
	r.Steps = noValue
	line := fmt.Sprintf("%s %d %s", r.key(), r.PID, r.Steps)
	if _, err := ParseRecord([]byte(line + "\n")); err != nil {
		return err
	}
	tmp, err := writeTemp(path, line+"\n")
	if err != nil {
		return err
	}
	err = os.Link(tmp, path)
	_ = os.Remove(tmp)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return errRecordExists
		}
		return err
	}
	r.line = line
	if err := syncDir(filepath.Dir(path)); err != nil {
		// Nothing was sent yet, so the intent can go again.
		_ = os.Remove(path)
		return err
	}
	return nil
}

func recordUnchanged(path string, r *Record) bool {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	line, _, ok := strings.Cut(string(b), "\n")
	return ok && line == r.line
}

// saveRecord replaces the record with new steps, and only while this process
// holds the base lock and the file is still the one it read.
func saveRecord(path string, lock *fileLock, r *Record, steps string) error {
	if !lock.held() || !recordUnchanged(path, r) {
		return errRecordMoved
	}
	line := fmt.Sprintf("%s %d %s", r.key(), os.Getpid(), steps)
	if _, err := ParseRecord([]byte(line + "\n")); err != nil {
		return err
	}
	tmp, err := writeTemp(path, line+"\n")
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	r.line, r.Steps, r.PID = line, steps, os.Getpid()
	return syncDir(filepath.Dir(path))
}

// removeRecord drops the record this process read or wrote last.
func removeRecord(path string, lock *fileLock, r *Record) error {
	if !lock.held() || !recordUnchanged(path, r) {
		return errRecordMoved
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

// ── the issue lease ledger ──────────────────────────────────────────────────

type ledger struct {
	file     string
	ttl      int64
	runPID   int
	leasePID int

	// LeasePID keeps a lease live, but does not grant ownership. A recovery
	// can give back only the exact session lines it wrote through this ledger.
	sessionClaims map[int]string
}

func (l *ledger) holderPID() int {
	switch {
	case l.runPID > 0:
		return l.runPID
	case l.leasePID > 0:
		return l.leasePID
	}
	return os.Getpid()
}

func (l *ledger) own(line string) bool {
	pid, ok := leaseField(line, "pid")
	return ok && (pid == strconv.Itoa(os.Getpid()) || l.runPID > 0 && pid == strconv.Itoa(l.runPID))
}

// leaseField is the text after the last " <name>=", up to the next space.
func leaseField(line, name string) (string, bool) {
	i := strings.LastIndex(line, " "+name+"=")
	if i < 0 {
		return "", false
	}
	v, _, _ := strings.Cut(line[i+len(name)+2:], " ")
	return v, true
}

func parseDigits(s string) (int64, bool) {
	if !digitsRE.MatchString(s) {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}

// leaseGone reports a line whose holder is dead and which is past the age
// guard against pid reuse. Every malformed field keeps the lease.
func leaseGone(line string, now int64) bool {
	pid, _ := leaseField(line, "pid")
	if !digitsRE.MatchString(pid) || pidLive(pid) {
		return false
	}
	text, _ := leaseField(line, "held")
	held, ok := parseDigits(text)
	return ok && now >= held && now-held >= leaseReclaim
}

func (l *ledger) lines() ([]string, error) {
	fi, err := os.Lstat(l.file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !fi.Mode().IsRegular() {
		return nil, errLeaseLedger
	}
	b, err := os.ReadFile(l.file)
	if err != nil {
		return nil, errLeaseLedger
	}
	text := strings.TrimSuffix(string(b), "\n")
	if text == "" {
		return nil, nil
	}
	return strings.Split(text, "\n"), nil
}

// scan returns the effective lease line of an issue, empty when it is free.
func (l *ledger) scan(issue int, now int64) (string, error) {
	lines, err := l.lines()
	if err != nil {
		return "", err
	}
	best, bestExpires := "", int64(0)
	for _, line := range lines {
		if !strings.HasPrefix(line, "issue="+strconv.Itoa(issue)+" ") {
			continue
		}
		text, _ := leaseField(line, "expires")
		expires, ok := parseDigits(text)
		if !ok {
			return "", errLeaseLedger
		}
		if expires <= now || leaseGone(line, now) {
			continue
		}
		if best == "" || expires > bestExpires {
			best, bestExpires = line, expires
		}
	}
	return best, nil
}

// rewrite replaces every line of an issue with add, or drops them.
func (l *ledger) rewrite(issue int, add string) error {
	lines, err := l.lines()
	if err != nil {
		return err
	}
	var out strings.Builder
	for _, line := range lines {
		if !strings.HasPrefix(line, "issue="+strconv.Itoa(issue)+" ") {
			out.WriteString(line + "\n")
		}
	}
	if add != "" {
		out.WriteString(add + "\n")
	}
	tmp, err := writeTemp(l.file, out.String())
	if err != nil {
		return errLeaseLedger
	}
	if err := os.Rename(tmp, l.file); err != nil {
		_ = os.Remove(tmp)
		return errLeaseLedger
	}
	return nil
}

func (l *ledger) locked(ctx context.Context, fn func() error) error {
	lock, err := acquireLock(ctx, l.file, leaseLockWait)
	if err != nil {
		return errLeaseLock
	}
	defer lock.release()
	return fn()
}

// take makes sure this run holds the issue's lease. fresh says that this call
// acquired it, so the caller must release it; ok is false when another run
// holds a live lease.
func (l *ledger) take(ctx context.Context, issue int) (fresh, ok bool, err error) {
	err = l.locked(ctx, func() error {
		now := time.Now().Unix()
		best, err := l.scan(issue, now)
		if err != nil {
			return err
		}
		if best != "" {
			ok = l.own(best)
			return nil
		}
		line := fmt.Sprintf("issue=%d held=%d expires=%d pid=%d", issue, now, now+l.ttl, l.holderPID())
		if err := l.rewrite(issue, line); err != nil {
			return err
		}
		if l.runPID == 0 && l.leasePID > 0 {
			if l.sessionClaims == nil {
				l.sessionClaims = make(map[int]string)
			}
			l.sessionClaims[issue] = line
		}
		fresh, ok = true, true
		return nil
	})
	return fresh, ok, err
}

// releaseOwn drops the issue's lines unless another run holds a live lease.
func (l *ledger) releaseOwn(ctx context.Context, issue int) error {
	return l.locked(ctx, func() error {
		best, err := l.scan(issue, time.Now().Unix())
		if err != nil {
			return err
		}
		if best != "" && !l.own(best) && best != l.sessionClaims[issue] {
			return errLeaseLedger
		}
		if !absent(l.file) {
			if err := l.rewrite(issue, ""); err != nil {
				return err
			}
		}
		delete(l.sessionClaims, issue)
		return nil
	})
}

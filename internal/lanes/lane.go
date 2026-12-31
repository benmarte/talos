//go:build darwin || linux

package lanes

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	homeMarker = ".talos-lane-home" // makes a checkout a lane home
	autoMarker = ".talos-lane-auto" // Talos made this one and retires it
	claimName  = ".talos-lane-claim"
)

// Busy says why a checkout is in use and what frees it. The zero value is free.
type Busy struct {
	Reason string
	Free   string // a command for a person; it is never run here
}

// Held reports whether the checkout is in use.
func (b Busy) Held() bool { return b.Reason != "" }

// BusyError is a checkout that another run or stage is using.
type BusyError struct {
	Path string
	Busy Busy
}

func (e *BusyError) Error() string {
	return fmt.Sprintf("lanes: checkout in use: path=%s reason=%s free=%s", e.Path, e.Busy.Reason, e.Busy.Free)
}

// owned holds the claims and run records of this process. The files name the
// process, which cannot tell two goroutines apart.
var owned = struct {
	sync.Mutex
	paths map[string]bool
}{paths: map[string]bool{}}

func takePath(path string) bool {
	owned.Lock()
	defer owned.Unlock()
	if owned.paths[path] {
		return false
	}
	owned.paths[path] = true
	return true
}

func dropPath(path string) {
	owned.Lock()
	defer owned.Unlock()
	delete(owned.paths, path)
}

func inspectGroup(pgid int) string {
	return fmt.Sprintf("inspect it first (it may not belong to Talos): pgrep -l -g %d", pgid)
}

// ── Run and stage records ───────────────────────────────────────────────────
//
// <state>/runs/<key>.pid holds "<pid> <pgid>" of the run that has a checkout, and
// <state>/runs/<key>.stage.<pgid>.<time>.<owner pid> the birth of the leader of
// one stage's process group, which can outlive its driver. <key> is the start of
// the sha1 of the checkout's top-level path.
//
// A Go driver that leads its process group also writes a stage record of its own
// group, the one whose owner is its leader. The run record alone would not
// identify it: a shell run knows a live driver by its `talos.sh run` command line.

func checkoutKey(top string) string {
	sum := sha1.Sum([]byte(top))
	return hex.EncodeToString(sum[:])[:12]
}

// recordPath is the run record of the checkout this Repo is in.
func (r *Repo) recordPath(ctx context.Context) (string, error) {
	top, err := r.top(ctx)
	if err != nil {
		return "", err
	}
	common, err := r.commonDir(ctx)
	if err != nil {
		return "", err
	}
	return filepath.Join(common, "talos", "runs", checkoutKey(top)+".pid"), nil
}

type stageEntry struct {
	path  string
	group int
	owner string
	ok    bool // the name could be read
}

// ofRun is true for a driver's record of its own group.
func (e stageEntry) ofRun() bool { return e.owner == strconv.Itoa(e.group) }

func stagePrefix(record string) string { return strings.TrimSuffix(record, ".pid") + ".stage." }

func stageEntries(record string) ([]stageEntry, error) {
	dir, prefix := filepath.Split(stagePrefix(record))
	names, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var entries []stageEntry
	for _, name := range names {
		rest, ok := strings.CutPrefix(name.Name(), prefix)
		if !ok {
			continue
		}
		parts := strings.Split(rest, ".")
		entry := stageEntry{path: filepath.Join(dir, name.Name()), owner: parts[len(parts)-1]}
		entry.group, entry.ok = parsePID(parts[0])
		if entry.group == 1 {
			entry.ok = false
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// alive reports whether a member of the recorded group may still be running. Only
// a live process with the leader's number and another birth proves that the number
// was reused; age never does.
func (e stageEntry) alive() bool {
	if groupGone(e.group) {
		return false
	}
	saved, err := readSmall(e.path, 128)
	if err != nil {
		return true
	}
	return recordProof(strings.TrimSpace(string(saved)), e.group) != proofDifferent
}

// stageWriter returns the first live stage of a checkout. Records found free are
// removed: each name is one stage's alone. owner, when not 0, keeps to the stages
// that process started. skip leaves records out.
func stageWriter(record string, owner int, skip func(stageEntry) bool) Busy {
	entries, err := stageEntries(record)
	if err != nil {
		return Busy{"claimed: its stage records cannot be read", "chmod u+rwx " + shellQuote(filepath.Dir(record))}
	}
	for _, e := range entries {
		if owner != 0 && e.owner != strconv.Itoa(owner) {
			continue
		}
		if !e.ok {
			return Busy{"claimed: a stage record cannot be read", "rm " + shellQuote(e.path)}
		}
		if skip(e) {
			continue
		}
		if e.alive() {
			return Busy{fmt.Sprintf("claimed pgid=%d", e.group), inspectGroup(e.group)}
		}
		_ = os.Remove(e.path)
	}
	return Busy{}
}

// StageWriter says why a stage may still be writing in this checkout. The run
// that has the checkout does not count. owner, when not 0, asks only about the
// stages that process started. A check that cannot be made counts as a writer.
func (r *Repo) StageWriter(ctx context.Context, owner int) Busy {
	record, err := r.recordPath(ctx)
	if err != nil {
		return Busy{"claimed: git cannot read it", "git -C " + shellQuote(r.dir) + " status"}
	}
	return stageWriter(record, owner, stageEntry.ofRun)
}

// InUse says why this checkout is in use by any run, this process's included, or
// by a stage of one.
func (r *Repo) InUse(ctx context.Context) Busy {
	record, err := r.recordPath(ctx)
	if err != nil {
		return Busy{"claimed: git cannot read it", "git -C " + shellQuote(r.dir) + " status"}
	}
	busy := inUse(record, 0)
	if busy.Held() && busy.Free == "" {
		busy.Free = stopCommand(r.dir)
	}
	return busy
}

// inUse checks a run record and the stage records beside it. me is the process
// whose own record does not count. A live driver has an empty Free.
func inUse(record string, me int) Busy {
	if busy := runInUse(record, me); busy.Held() {
		return busy
	}
	return stageWriter(record, 0, func(e stageEntry) bool { return e.ofRun() && e.group == me })
}

func runInUse(record string, me int) Busy {
	data, err := readSmall(record, 64)
	if errors.Is(err, fs.ErrNotExist) {
		return Busy{}
	}
	unread := "rm " + shellQuote(record)
	pid, group, ok := parseRunRecord(data)
	if err != nil || !ok {
		return Busy{"claimed: its run record cannot be read", unread}
	}
	if pid == me {
		return Busy{}
	}
	if !processGone(pid) {
		live := Busy{Reason: fmt.Sprintf("claimed pid=%d", pid)}
		if pid == group {
			switch birth, marked := runBirth(record, pid); {
			case marked && birth != proofDifferent:
				return live
			case marked:
				return Busy{} // the number is another process now: the group ended
			}
		}
		info, err := describeProcess(pid)
		if err != nil {
			return Busy{fmt.Sprintf("claimed: pid %d cannot be checked", pid), unread}
		}
		if info.known {
			if runCommand.MatchString(info.command) {
				return live
			}
			if pid == group {
				return Busy{}
			}
		}
	}
	if groupGone(group) {
		return Busy{}
	}
	return Busy{fmt.Sprintf("claimed pgid=%d", group), inspectGroup(group)}
}

func parseRunRecord(data []byte) (pid, group int, ok bool) {
	words := strings.Fields(string(data))
	if len(words) != 2 {
		return 0, 0, false
	}
	pid, okPID := parsePID(words[0])
	group, okGroup := parsePID(words[1])
	return pid, group, okPID && okGroup && pid > 1 && group > 1
}

// runBirth compares pid with the driver that wrote a record of its own group.
func runBirth(record string, pid int) (birth proof, marked bool) {
	entries, err := stageEntries(record)
	if err != nil {
		return proofUnknown, true
	}
	for _, e := range entries {
		if !e.ofRun() || e.group != pid {
			continue
		}
		marked = true
		saved, err := readSmall(e.path, 128)
		if err != nil {
			return proofUnknown, true
		}
		if birth = recordProof(strings.TrimSpace(string(saved)), pid); birth != proofDifferent {
			return birth, true
		}
	}
	return birth, marked
}

// writeStage records a process group for the checkout of a run record.
func writeStage(record string, group, owner int) (string, error) {
	path := fmt.Sprintf("%s%d.%d.%d", stagePrefix(record), group, time.Now().Unix(), owner)
	return path, createExclusive(path, processBirth(group)+"\n", 0o600)
}

// StageRecord marks a stage's process group as working in a checkout.
type StageRecord struct {
	path  string
	group int
}

// RecordStage records the process group of a stage that this process started in
// the checkout. Call it before the stage can write: a driver that dies later then
// still leaves the checkout held until the last member of the group is gone. The
// group must be the stage's own.
func (r *Repo) RecordStage(ctx context.Context, pgid int) (*StageRecord, error) {
	if pgid <= 1 || pgid == syscall.Getpgrp() || pgid == os.Getpid() {
		return nil, refuse("stage", "%d is not a process group of its own", pgid)
	}
	if _, err := r.StateDir(ctx); err != nil {
		return nil, err
	}
	record, err := r.recordPath(ctx)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(record), 0o777); err != nil {
		return nil, err
	}
	path, err := writeStage(record, pgid, os.Getpid())
	if err != nil {
		return nil, err
	}
	return &StageRecord{path: path, group: pgid}, nil
}

// Close removes the record once the group is gone, for which it waits up to two
// seconds. False means that a member is still alive and the record stays; it
// frees itself with the group.
func (s *StageRecord) Close(ctx context.Context) (bool, error) {
	for range 20 {
		if groupGone(s.group) {
			if err := os.Remove(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return false, err
			}
			return true, nil
		}
		if err := sleep(ctx, 100*time.Millisecond); err != nil {
			return false, err
		}
	}
	return false, nil
}

// Run is this process's hold on one checkout.
type Run struct {
	Path   string
	record string
	marker string

	mu       sync.Mutex
	released bool
}

// TakeCheckout records this process as the run of the current checkout, clean or
// not. A checkout that another live run or its stage is using is a *BusyError and
// nothing is written. After an exec the same process takes its own record over.
func (r *Repo) TakeCheckout(ctx context.Context) (*Run, error) { return r.takeRecord(ctx, false) }

// ParkRun records this process at the current checkout beside a run that may have
// it. A run that gave its lane up while it waits stays stoppable that way.
func (r *Repo) ParkRun(ctx context.Context) (*Run, error) { return r.takeRecord(ctx, true) }

func (r *Repo) takeRecord(ctx context.Context, park bool) (*Run, error) {
	if _, err := r.StateDir(ctx); err != nil {
		return nil, err
	}
	top, err := r.top(ctx)
	if err != nil {
		return nil, err
	}
	record, err := r.recordPath(ctx)
	if err != nil {
		return nil, err
	}
	me := os.Getpid()
	if park {
		record = strings.TrimSuffix(record, "pid") + strconv.Itoa(me) + ".pid"
	}
	if !takePath(record) {
		return nil, &BusyError{top, Busy{fmt.Sprintf("claimed pid=%d", me), stopCommand(top)}}
	}
	run := &Run{Path: top, record: record}
	if err := run.write(ctx, me); err != nil {
		dropPath(record)
		return nil, err
	}
	return run, nil
}

func (run *Run) write(ctx context.Context, me int) error {
	dir := filepath.Dir(run.record)
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return err
	}
	return withDirLock(ctx, dir, func() error {
		if busy := inUse(run.record, me); busy.Held() {
			if busy.Free == "" {
				busy.Free = stopCommand(run.Path)
			}
			return &BusyError{run.Path, busy}
		}
		group := syscall.Getpgrp()
		if group == me {
			entries, err := stageEntries(run.record)
			if err != nil {
				return err
			}
			for _, e := range entries {
				if e.ofRun() && e.group == me && e.alive() {
					run.marker = e.path
				}
			}
			if run.marker == "" {
				if run.marker, err = writeStage(run.record, me, me); err != nil {
					return err
				}
			}
		}
		err := replaceFile(run.record, fmt.Appendf(nil, "%d %d\n", me, group), 0o666)
		if err != nil && run.marker != "" {
			_ = os.Remove(run.marker)
		}
		return err
	})
}

// Owns reports whether this is still the active run record of the checkout.
// A parked record is never authority to work in the checkout.
func (run *Run) Owns() bool {
	run.mu.Lock()
	defer run.mu.Unlock()
	if run.released || filepath.Base(run.record) != checkoutKey(run.Path)+".pid" {
		return false
	}
	data, err := readSmall(run.record, 64)
	pid, group, ok := parseRunRecord(data)
	return err == nil && ok && pid == os.Getpid() && group == syscall.Getpgrp()
}

// Release removes the record while it still names this process.
func (run *Run) Release(ctx context.Context) error {
	run.mu.Lock()
	defer run.mu.Unlock()
	if run.released {
		return nil
	}
	if err := dropRecord(ctx, run.record, os.Getpid()); err != nil {
		return err
	}
	if run.marker != "" {
		_ = os.Remove(run.marker)
	}
	run.released = true
	dropPath(run.record)
	return nil
}

// dropRecord removes a run record that still names pid, under the lock it is
// written under: the record of a run that came since stays.
func dropRecord(ctx context.Context, record string, pid int) error {
	err := withDirLock(ctx, filepath.Dir(record), func() error {
		data, err := readSmall(record, 64)
		if err != nil {
			return err
		}
		if words := strings.Fields(string(data)); len(words) == 0 || words[0] != strconv.Itoa(pid) {
			return nil
		}
		return os.Remove(record)
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// ── Stopping ────────────────────────────────────────────────────────────────

// RequestStop asks every live run of the repository to end at its next check. The
// file run.stop holds the time of the request and is never deleted: each run
// obeys a request that is newer than its own start.
func (r *Repo) RequestStop(ctx context.Context) error {
	state, err := r.StateDir(ctx)
	if err != nil {
		return err
	}
	return replaceFile(filepath.Join(state, "run.stop"), fmt.Appendf(nil, "%d\n", time.Now().UnixNano()), 0o666)
}

// StopRequested reports whether a run that started at since should end.
func (r *Repo) StopRequested(ctx context.Context, since time.Time) (bool, error) {
	if private := r.getenv("TALOS_LANE_STOP"); private != "" && isRegular(private) {
		return true, nil
	}
	state, err := r.StateDir(ctx)
	if err != nil {
		return false, err
	}
	data, err := readSmall(filepath.Join(state, "run.stop"), 64)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	at, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	return err == nil && at > since.UnixNano(), nil
}

// StopCheckout stops the other runs of this checkout now: TERM to the process
// group of each, and KILL to what is left after grace. It signals only a process
// that is proven to be the run that a record names, and returns those pids. The
// files of the checkout stay as they are, and so does the lane claim, which the
// next ClaimLane finds dead.
func (r *Repo) StopCheckout(ctx context.Context, grace time.Duration) ([]int, error) {
	record, err := r.recordPath(ctx)
	if err != nil {
		return nil, err
	}
	parked, err := filepath.Glob(globQuote(strings.TrimSuffix(record, "pid")) + "*.pid")
	if err != nil {
		return nil, err
	}
	var stopped []int
	for _, path := range append([]string{record}, parked...) {
		data, err := readSmall(path, 64)
		if err != nil {
			continue
		}
		pid, group, ok := parseRunRecord(data)
		if !ok || pid == os.Getpid() || !r.isRunOf(ctx, pid, group, path) {
			continue
		}
		if err := stopRun(ctx, pid, group, grace); err != nil {
			return stopped, err
		}
		stopped = append(stopped, pid)
		if err := dropRecord(ctx, path, pid); err != nil {
			return stopped, err
		}
	}
	return stopped, nil
}

func globQuote(path string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(path)
}

// isRunOf proves that pid is the run that record names: by the birth its driver
// wrote down, else by its command line together with its working directory.
func (r *Repo) isRunOf(ctx context.Context, pid, group int, record string) bool {
	if processGone(pid) {
		return false
	}
	if pid == group {
		if birth, marked := runBirth(record, pid); marked {
			return birth == proofSame
		}
	}
	info, err := describeProcess(pid)
	if err != nil || !info.known || !runCommand.MatchString(info.command) {
		return false
	}
	dir := processDir(pid)
	if dir == "" {
		return false
	}
	theirs, err := r.at(dir).recordPath(ctx)
	return err == nil && (record == theirs || record == strings.TrimSuffix(theirs, "pid")+strconv.Itoa(pid)+".pid")
}

// stopRun signals the run's group when it leads one, else the run alone.
func stopRun(ctx context.Context, pid, group int, grace time.Duration) error {
	target := pid
	gone := func() bool { return processGone(pid) }
	if pid == group {
		if group == syscall.Getpgrp() {
			return refuse("stop", "pid %d leads the process group of this process", pid)
		}
		target = -group
		gone = func() bool { return groupGone(group) }
	}
	if err := syscall.Kill(target, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("lanes: stop pid %d: %w", pid, err)
	}
	for deadline := time.Now().Add(grace); time.Now().Before(deadline); {
		if gone() {
			return nil
		}
		if err := sleep(ctx, 100*time.Millisecond); err != nil {
			return err
		}
	}
	if err := syscall.Kill(target, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("lanes: stop pid %d: %w", pid, err)
	}
	return nil
}

// ── Lane claims ─────────────────────────────────────────────────────────────

// claimFile is a lane's claim, one line of key=value words: pid, host, started,
// pgid and birth. A claim that is there but cannot be read has no fields.
type claimFile struct {
	exists bool
	fields map[string]string
}

func readClaim(path string) claimFile {
	data, err := readSmall(path, 512)
	if errors.Is(err, fs.ErrNotExist) {
		return claimFile{}
	}
	claim := claimFile{exists: true, fields: map[string]string{}}
	if err != nil || !utf8.Valid(data) {
		return claim
	}
	for _, word := range strings.Fields(string(data)) {
		key, value, _ := strings.Cut(word, "=")
		claim.fields[key] = value
	}
	return claim
}

func (c claimFile) names(pid int, host string) bool {
	return c.exists && c.fields["pid"] == strconv.Itoa(pid) && c.fields["host"] == host
}

// ownedBy is true for the claim of this very process, across its execs.
func (c claimFile) ownedBy(pid int, host string) bool {
	if !c.names(pid, host) {
		return false
	}
	birth, ok := c.fields["birth"]
	return !ok || claimProof(birth, pid) == proofSame
}

// heldFrom reports whether the claim keeps pid out. Another host's claim, an
// unreadable one, and any owner that is not proven dead hold the lane.
func (c claimFile) heldFrom(pid int, host string) bool {
	if !c.exists {
		return false
	}
	holder, ok := parsePID(c.fields["pid"])
	if !ok || c.fields["host"] != host {
		return true
	}
	group := 0
	if text, has := c.fields["pgid"]; has {
		if group, ok = parsePID(text); !ok || group == 1 {
			return true
		}
	}
	switch err := syscall.Kill(holder, 0); {
	case errors.Is(err, syscall.ESRCH):
	case err != nil:
		return true
	default:
		birth := c.fields["birth"]
		if group == 0 || claimProof(birth, holder) != proofDifferent {
			return true
		}
		// Two ps times of one process can differ, so alone they do not prove
		// reuse: the process must be no run either.
		if claimBirthForm.MatchString(birth) && holder != pid && maybeRun(holder) {
			return true
		}
		if holder == group {
			return false // the number was reused, so the former group is gone
		}
	}
	return group != 0 && !groupGone(group)
}

// LaneSkip is a lane home that could not be claimed, why, and the command a
// person can run to free it.
type LaneSkip struct {
	Path   string
	Reason string
	Free   string
}

// NoLaneError is returned when no lane home is free and none could be made.
type NoLaneError struct {
	Lanes  []LaneSkip
	Create error // why no lane was made; nil for a claim of one directory
}

func (e *NoLaneError) Error() string {
	var b strings.Builder
	b.WriteString("lanes: no free lane")
	for _, lane := range e.Lanes {
		fmt.Fprintf(&b, "\nno-free-lane path=%s reason=%s free=%s", lane.Path, lane.Reason, lane.Free)
	}
	if e.Create != nil {
		fmt.Fprintf(&b, "\nno lane was made: %v", e.Create)
	}
	return b.String()
}

func (e *NoLaneError) Unwrap() error { return e.Create }

// ClaimRequest says which lane home to claim.
type ClaimRequest struct {
	Dir   string // one lane home; empty takes any free one, or makes one
	Clean bool   // also pass over a home with untracked files, as after a wait
}

// Lane is a claimed lane home.
type Lane struct {
	Path    string
	Auto    bool // made by Talos, so Cleanup may remove it
	Adopted bool // the claim was this process's own already, from before an exec
	home    *Repo
	source  *Repo
	id      laneID

	mu       sync.Mutex
	released bool
}

// Repo is the lane's checkout.
func (l *Lane) Repo() *Repo { return l.home }

// ClaimLane claims a lane home for this process. Without a directory it tries
// every marked home under the lanes directory in path order, and makes a new lane
// when none is free and fewer than Options.MaxLanes exist. A home that a dead run
// left dirty on an issue's branch is saved under that issue first.
//
// The claim names this host, process, birth and process group. It lasts until
// Release or Cleanup; a claim whose owner is proven dead is taken over. A driver
// should lead its own process group before it claims anything, with
// syscall.Setpgid(0, 0): in a shared group, the claim of a dead driver holds until
// the last other member ends.
func (r *Repo) ClaimLane(ctx context.Context, req ClaimRequest) (*Lane, error) {
	top, err := r.top(ctx)
	if err != nil {
		return nil, err
	}
	if req.Dir != "" {
		dir := req.Dir
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(r.dir, dir)
		}
		lane, skips, err := r.claimFirst(ctx, top, []string{realPath(dir)}, req.Clean)
		if err != nil || lane != nil {
			return lane, err
		}
		return nil, &NoLaneError{Lanes: skips}
	}
	root := r.opts.LanesDir
	if root == "" {
		root = filepath.Dir(top)
	} else if !filepath.IsAbs(root) {
		root = filepath.Join(top, root)
	}
	lane, skips, err := r.claimFirst(ctx, top, laneHomes(root, top), req.Clean)
	if err != nil || lane != nil {
		return lane, err
	}
	lane, err = r.createLane(ctx, root, top)
	if lane != nil {
		return lane, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, &NoLaneError{Lanes: skips, Create: err}
}

// WaitLane is ClaimLane for a run that gave its lane up: it asks again after 60
// seconds, doubling to 15 minutes, until a home is free or ctx is done. A
// directory that no longer exists ends the wait.
func (r *Repo) WaitLane(ctx context.Context, req ClaimRequest) (*Lane, error) {
	req.Clean = true
	for pause := time.Minute; ; pause = min(2*pause, 15*time.Minute) {
		lane, err := r.ClaimLane(ctx, req)
		var none *NoLaneError
		if err == nil || !errors.As(err, &none) {
			return lane, err
		}
		if req.Dir != "" && filepath.IsAbs(req.Dir) && !isDir(req.Dir) {
			return nil, err
		}
		if err := sleep(ctx, pause); err != nil {
			return nil, err
		}
	}
}

// laneHomes lists the marked homes directly under root, and top when it is one.
func laneHomes(root, top string) []string {
	var homes []string
	entries, _ := os.ReadDir(root)
	for _, entry := range entries {
		if path := filepath.Join(root, entry.Name()); isDir(path) && isLaneHome(path) {
			homes = append(homes, realPath(path))
		}
	}
	if isLaneHome(top) {
		homes = append(homes, realPath(top))
	}
	slices.Sort(homes)
	return slices.Compact(homes)
}

// identity is what makes two checkouts one repository: a shared git directory (a
// worktree) or the same origin (a clone).
type identity struct{ common, origin string }

func (r *Repo) identity(ctx context.Context) (identity, error) {
	common, err := r.commonDir(ctx)
	if err != nil {
		return identity{}, err
	}
	origin, err := r.line(ctx, "config", "--get", "remote.origin.url")
	if err != nil {
		origin = ""
	}
	return identity{common, strings.TrimSpace(origin)}, nil
}

func (a identity) same(b identity) bool {
	return a.common == b.common || a.origin != "" && a.origin == b.origin
}

// A name and even an origin URL can be reused while a run sleeps. Bind a
// returning run to the actual directory, worktree metadata and object store.
type laneID struct {
	repo             identity
	top, git, common os.FileInfo
}

func (r *Repo) laneID(ctx context.Context, repo identity) (id laneID, err error) {
	id.repo = repo
	id.top, err = os.Lstat(r.dir)
	if err != nil || !id.top.IsDir() {
		return id, refuse("lane", "not a directory")
	}
	top, err := r.top(ctx)
	if err != nil || top != r.dir {
		return id, refuse("lane", "not a checkout root")
	}
	git, err := r.line(ctx, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return id, err
	}
	id.git, err = os.Stat(git)
	if err == nil {
		id.common, err = os.Stat(repo.common)
	}
	return id, err
}

func (a laneID) same(b laneID) bool {
	return a.repo == b.repo && os.SameFile(a.top, b.top) &&
		os.SameFile(a.git, b.git) && os.SameFile(a.common, b.common)
}

func (l *Lane) sameHome(ctx context.Context) bool {
	repo, err := l.home.identity(ctx)
	if err != nil {
		return false
	}
	id, err := l.home.laneID(ctx, repo)
	return err == nil && l.id.same(id) && l.Auto == isRegular(filepath.Join(l.Path, autoMarker))
}

// Owned checks the original checkout and the live claim, not just the pathname.
func (l *Lane) Owned(ctx context.Context) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.owned(ctx)
}

func (l *Lane) owned(ctx context.Context) bool {
	host, err := os.Hostname()
	return err == nil && !l.released && readClaim(filepath.Join(l.Path, claimName)).ownedBy(os.Getpid(), host) && l.sameHome(ctx)
}

// Reclaim tries only the released home. A retired lane must not be replaced by
// a new checkout at the same path, even if it belongs to the same repository.
func (l *Lane) Reclaim(ctx context.Context) (*Lane, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.released {
		return nil, refuse("reclaim", "lane not released")
	}
	if top, err := os.Lstat(l.Path); err != nil || !os.SameFile(top, l.id.top) {
		return nil, refuse("reclaim", "checkout changed")
	}
	lane, skip, err := l.source.claimOne(ctx, l.id.repo, l.Path, true, l)
	if err != nil || lane != nil {
		return lane, err
	}
	return nil, &NoLaneError{Lanes: []LaneSkip{skip}}
}

// claimFirst claims the first of lanes that is free.
func (r *Repo) claimFirst(ctx context.Context, top string, lanes []string, clean bool) (*Lane, []LaneSkip, error) {
	mine, err := r.at(top).identity(ctx)
	if err != nil {
		return nil, nil, err
	}
	var skips []LaneSkip
	for _, path := range lanes {
		lane, skip, err := r.claimOne(ctx, mine, path, clean, nil)
		if ctx.Err() != nil {
			if lane != nil {
				_ = lane.Release(context.WithoutCancel(ctx))
			}
			return nil, nil, ctx.Err()
		}
		if err != nil {
			fix := "df -h"
			if errors.Is(err, fs.ErrPermission) {
				fix = "chmod u+rwx"
			}
			skip = LaneSkip{path, "unclaimable: " + err.Error(), fix + " " + shellQuote(path)}
		} else if lane != nil {
			return lane, skips, nil
		}
		r.warn("lane skip %s reason=%s", skip.Path, skip.Reason)
		skips = append(skips, skip)
	}
	return nil, skips, nil
}

func (r *Repo) claimOne(ctx context.Context, mine identity, path string, clean bool, previous *Lane) (*Lane, LaneSkip, error) {
	home := r.at(path)
	skip := func(reason, free string) (*Lane, LaneSkip, error) { return nil, LaneSkip{path, reason, free}, nil }
	theirs, err := home.identity(ctx)
	if previous != nil && (err != nil || theirs != mine) {
		return nil, LaneSkip{}, refuse("reclaim", "repository changed")
	}
	if err != nil || !mine.same(theirs) {
		return skip("other-repo", "rm "+shellQuote(filepath.Join(path, homeMarker)))
	}
	host, err := os.Hostname()
	if err != nil {
		return nil, LaneSkip{}, err
	}
	me := os.Getpid()
	file := filepath.Join(path, claimName)
	id, err := home.laneID(ctx, theirs)
	if err != nil {
		return nil, LaneSkip{}, err
	}
	lane := &Lane{Path: path, Auto: isRegular(filepath.Join(path, autoMarker)), home: home, source: r, id: id}
	if previous != nil && (!id.same(previous.id) || lane.Auto != previous.Auto) {
		return nil, LaneSkip{}, refuse("reclaim", "checkout changed")
	}
	if !takePath(file) {
		return skip(fmt.Sprintf("claimed pid=%d", me), stopCommand(path))
	}
	keep := false
	defer func() {
		if !keep {
			dropPath(file)
		}
	}()
	claim := readClaim(file)
	if !clean && claim.ownedBy(me, host) {
		keep, lane.Adopted = true, true
		return lane, LaneSkip{}, nil
	}
	if claim.heldFrom(me, host) {
		reason, free := claim.holder(path, host)
		return skip(reason, free)
	}

	untracked := "--untracked-files=no"
	if clean {
		untracked = "--untracked-files=normal"
	}
	dirty, err := home.dirtyPaths(ctx, untracked)
	if err != nil {
		return skip("unreadable", "git -C "+shellQuote(path)+" status")
	}
	// A run with no claim, and the stage of a run that was killed, work here too.
	record, err := home.recordPath(ctx)
	if err != nil {
		return skip("claimed: git cannot read it", "git -C "+shellQuote(path)+" status")
	}
	if busy := inUse(record, me); busy.Held() {
		if busy.Free == "" {
			busy.Free = stopCommand(path)
		}
		return skip(busy.Reason, busy.Free)
	}
	issue := 0
	if clean && len(dirty) > 0 {
		// Never rescue or reset work left by the intervening holder.
		return skip("dirty", "git -C "+shellQuote(path)+" status")
	}
	if clean {
		if local, err := home.unpushed(ctx, "HEAD"); err != nil || local {
			return skip("unpushed", "git -C "+shellQuote(path)+" status")
		}
	}
	if len(dirty) > 0 {
		branch, err := home.branch(ctx)
		if err == nil {
			issue = issueIn(issueTailForm, branch)
		}
		if issue == 0 {
			return skip("dirty", home.freeing(ctx))
		}
	}

	var lost LaneSkip
	err = withDirLock(ctx, path, func() error {
		if previous != nil && !previous.sameHome(ctx) {
			return refuse("reclaim", "checkout changed")
		}
		claim := readClaim(file)
		if !clean && claim.ownedBy(me, host) {
			return nil
		}
		if claim.heldFrom(me, host) {
			reason, free := claim.holder(path, host)
			lost = LaneSkip{path, reason, free}
			return nil
		}
		if issue != 0 {
			if why := home.rescue(ctx, issue); why != "" {
				lost = LaneSkip{path, "unsaved: " + why, home.freeing(ctx)}
				return nil
			}
		}
		if claim.exists {
			if err := os.Remove(file); err != nil {
				return err
			}
		}
		line := fmt.Sprintf("pid=%d host=%s started=%s pgid=%d", me, host,
			time.Now().UTC().Format("2006-01-02T15:04:05Z"), syscall.Getpgrp())
		if birth := claimBirth(me); birth != "" {
			line += " birth=" + birth
		}
		return createExclusive(file, line+"\n", 0o644)
	})
	if err != nil {
		return nil, LaneSkip{}, err
	}
	if lost.Path != "" {
		return nil, lost, nil
	}
	keep = true
	if previous != nil {
		return lane, LaneSkip{}, nil
	}
	if err := home.ignoreInTree(ctx, claimName); err != nil {
		r.warn("lanes: %v", err)
	}
	return lane, LaneSkip{}, nil
}

// holder says who has the lane and what frees it.
func (c claimFile) holder(path, host string) (reason, free string) {
	if pid, ok := parsePID(c.fields["pid"]); ok && c.fields["host"] == host {
		return fmt.Sprintf("claimed pid=%d", pid), stopCommand(path)
	}
	other := c.fields["host"]
	if other == "" {
		other = "unknown"
	}
	return "claimed host=" + other, "rm " + shellQuote(filepath.Join(path, claimName))
}

// rescue saves the work a dead run left on an issue's branch. It returns why that
// could not be done, or "".
func (r *Repo) rescue(ctx context.Context, issue int) string {
	saved, err := r.Save(ctx, issue, RoleDeveloper)
	var refused *RefusedError
	switch {
	case errors.As(err, &refused):
		return refused.Reason
	case err != nil:
		return "save failed"
	case saved.State == SaveUnsupported:
		return "submodule"
	case saved.State != SaveDone:
		return "save failed"
	}
	r.warn("talos: lane saved issue=%d ref=%s path=%s", issue, saved.Ref, r.dir)
	return ""
}

// freeing is the git command that works on this dirty checkout: `stash push`
// fails on an index lock and on unmerged files, so what is in progress is looked
// for first.
func (r *Repo) freeing(ctx context.Context) string {
	at := "git -C " + shellQuote(r.dir) + " "
	there := func(name string) (string, bool) {
		path, err := r.gitPath(ctx, name)
		return path, err == nil && lexists(path)
	}
	if lock, ok := there("index.lock"); ok {
		return "rm " + shellQuote(lock)
	}
	for _, step := range [][2]string{
		{"rebase-merge", "rebase"}, {"rebase-apply", "rebase"}, {"CHERRY_PICK_HEAD", "cherry-pick"},
		{"REVERT_HEAD", "revert"}, {"sequencer", "cherry-pick"}, {"MERGE_HEAD", "merge"},
	} {
		if _, ok := there(step[0]); ok {
			return at + step[1] + " --abort"
		}
	}
	if unmerged, err := r.git(ctx, "ls-files", "-u"); err == nil && len(unmerged) > 0 {
		return at + "reset --merge"
	}
	if r.submoduleChanged(ctx) {
		// `stash push` leaves a submodule as it is: stash inside each one, on a
		// branch that keeps its commits, then put them back.
		inside := "git branch -f talos-kept-$(git rev-parse --short HEAD) && git stash push --include-untracked"
		return at + "submodule foreach --recursive " + shellQuote(inside) + " && " + at + "stash push && " + at + "submodule update --recursive"
	}
	return at + "stash push"
}

func (r *Repo) submoduleChanged(ctx context.Context) bool {
	links, err := r.submodules(ctx)
	if err != nil || len(links) == 0 {
		return false
	}
	changed, err := r.list(ctx, "diff", "--ignore-submodules=none", "--name-only", "-z", "HEAD")
	return err == nil && slices.ContainsFunc(changed, func(p string) bool { return slices.Contains(links, p) })
}

func stopCommand(path string) string {
	return "(cd " + shellQuote(path) + " && talos run --stop --now)"
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// ── Making a lane ───────────────────────────────────────────────────────────

// createLane makes a detached worktree <repository>-lane-<n> at origin's base
// branch and claims it. One creator works at a time in a lanes directory.
func (r *Repo) createLane(ctx context.Context, root, top string) (*Lane, error) {
	if err := os.MkdirAll(root, 0o777); err != nil {
		return nil, err
	}
	lock, err := Acquire(ctx, filepath.Join(root, ".talos-lane-create"), 300*time.Second)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := lock.Release(); err != nil {
			r.warn("%v", err)
		}
	}()
	prefix := filepath.Join(root, filepath.Base(top)) + "-lane-"
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	count := 0
	for _, entry := range entries {
		path := filepath.Join(root, entry.Name())
		if !strings.HasPrefix(entry.Name(), ".") && !lexists(filepath.Join(path, autoMarker)) && r.abandoned(ctx, top, prefix, path) {
			// A creator died before its first marker (#1687, #1692): nothing
			// else will ever reuse or remove this folder.
			remove := func() error { return r.at(top).removeTree(ctx, path) }
			if names, err := os.ReadDir(path); err == nil && len(names) == 0 {
				remove = func() error { return os.Remove(path) }
			}
			if err := remove(); err != nil {
				r.warn("lanes: %v", err)
			} else {
				r.warn("lanes: removed %s, a lane whose creation did not finish", path)
			}
			continue
		}
		if strings.HasPrefix(entry.Name(), ".") || !isRegular(filepath.Join(path, autoMarker)) {
			continue
		}
		count++
		if !r.unpublished(ctx, top, prefix, path) || createExclusive(filepath.Join(path, homeMarker), "", 0o666) != nil {
			continue
		}
		lane, _, err := r.claimFirst(ctx, top, []string{realPath(path)}, false)
		if err != nil || lane != nil {
			return lane, err
		}
	}
	limit := r.opts.MaxLanes
	if limit < 1 {
		limit = 4
	}
	if count >= limit {
		return nil, refuse("create lane", "%d lanes exist and the limit is %d", count, limit)
	}
	main := r.at(top)
	base, err := main.baseBranch(ctx)
	if err != nil {
		return nil, err
	}
	if base == "" {
		base = "main"
	}
	// Best effort: an unreachable origin leaves the base as it was last seen.
	_ = main.fetchBranch(ctx, base)
	start := "refs/remotes/origin/" + base
	if id, err := main.commit(ctx, start); err != nil {
		return nil, err
	} else if id == "" {
		return nil, refuse("create lane", "origin/%s is unknown", base)
	}
	n := 1
	for lexists(prefix + strconv.Itoa(n)) {
		n++
	}
	path := prefix + strconv.Itoa(n)
	if _, err := main.git(ctx, "worktree", "add", "--detach", path, start); err != nil {
		// The number may belong to a record whose directory is gone.
		path = prefix + strconv.Itoa(n+1)
		if _, err := main.git(ctx, "worktree", "add", "--detach", path, start); err != nil {
			return nil, err
		}
	}
	// The auto marker, the claim, and last the home marker that others look for:
	// whoever finds this home finds it claimed.
	undo := func(err error) error {
		if rerr := main.removeTree(context.WithoutCancel(ctx), path); rerr != nil {
			r.warn("lanes: %v", rerr)
		}
		return err
	}
	if err := main.at(path).ignoreInTree(ctx); err != nil {
		return nil, undo(err)
	}
	if err := createExclusive(filepath.Join(path, autoMarker), "", 0o666); err != nil {
		return nil, undo(err)
	}
	lane, skips, err := r.claimFirst(ctx, top, []string{realPath(path)}, false)
	if merr := createExclusive(filepath.Join(path, homeMarker), "", 0o666); merr != nil {
		if lane != nil {
			_ = lane.Release(context.WithoutCancel(ctx))
		}
		return nil, undo(merr)
	}
	if err == nil && lane == nil {
		err = &NoLaneError{Lanes: skips}
	}
	return lane, err
}

// abandoned is true for a folder a lane creator left before its first marker,
// seen while this process holds the create lock, so no creator is at work. It
// is either empty, or a linked worktree of this repository named like ours,
// detached at a commit origin has, with nothing else in it: removing it loses
// nothing. Anything else in the lanes directory stays as it is.
func (r *Repo) abandoned(ctx context.Context, top, prefix, path string) bool {
	number, ok := strings.CutPrefix(path, prefix)
	if _, isNumber := parsePID(number); !ok || !isNumber || lexists(filepath.Join(path, homeMarker)) {
		return false
	}
	if info, err := os.Lstat(path); err != nil || !info.IsDir() {
		return false
	}
	if names, err := os.ReadDir(path); err == nil && len(names) == 0 {
		return true
	}
	if !isRegular(filepath.Join(path, ".git")) {
		return false
	}
	lane := r.at(path)
	ours, err := r.at(top).commonDir(ctx)
	if err != nil {
		return false
	}
	if theirs, err := lane.commonDir(ctx); err != nil || theirs != ours {
		return false
	}
	if branch, err := lane.branch(ctx); err != nil || branch != "" {
		return false
	}
	if dirty, err := lane.dirtyPaths(ctx, "--untracked-files=normal"); err != nil || len(dirty) > 0 {
		return false
	}
	head, err := lane.commit(ctx, "HEAD")
	if err != nil || head == "" {
		return false
	}
	held, err := lane.git(ctx, "for-each-ref", "--count=1", "--contains", head, "refs/remotes/origin")
	return err == nil && len(held) > 0
}

// unpublished is true for a lane whose creator died between its two markers: a
// linked, detached worktree of this repository with a name of ours.
func (r *Repo) unpublished(ctx context.Context, top, prefix, path string) bool {
	number, ok := strings.CutPrefix(path, prefix)
	if _, isNumber := parsePID(number); !ok || !isNumber || lexists(filepath.Join(path, homeMarker)) {
		return false
	}
	marker, err := os.Lstat(filepath.Join(path, autoMarker))
	if err != nil || !marker.Mode().IsRegular() || marker.Size() != 0 {
		return false
	}
	if info, err := os.Lstat(path); err != nil || !info.IsDir() {
		return false
	}
	if !isRegular(filepath.Join(path, ".git")) {
		return false
	}
	lane := r.at(path)
	if tracked, err := lane.git(ctx, "ls-files", "--", autoMarker, homeMarker); err != nil || len(tracked) > 0 {
		return false
	}
	ours, err := r.at(top).commonDir(ctx)
	if err != nil {
		return false
	}
	if theirs, err := lane.commonDir(ctx); err != nil || theirs != ours {
		return false
	}
	if branch, err := lane.branch(ctx); err != nil || branch != "" {
		return false
	}
	head, err := lane.commit(ctx, "HEAD")
	return err == nil && head != ""
}

// ── Leaving a lane ──────────────────────────────────────────────────────────

// Release drops the claim while it is still this process's, birth included. A
// claim that has to stay is an error; it frees itself when the process ends.
func (l *Lane) Release(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.release(ctx)
}

func (l *Lane) release(ctx context.Context) error {
	if l.released {
		return nil
	}
	file := filepath.Join(l.Path, claimName)
	host, err := os.Hostname()
	if err != nil {
		return err
	}
	me := os.Getpid()
	err = withDirLock(ctx, l.Path, func() error {
		if top, err := os.Lstat(l.Path); err != nil || !os.SameFile(top, l.id.top) {
			return nil
		}
		claim := readClaim(file)
		switch {
		case claim.ownedBy(me, host):
			return os.Remove(file)
		case claim.exists && len(claim.fields) == 0:
			return refuse("release", "the claim is kept, it cannot be read: %s", file)
		case claim.names(me, host):
			return refuse("release", "the claim is kept, its birth differs: saved=%s now=%s path=%s",
				claim.fields["birth"], claimBirth(me), file)
		}
		return nil // gone, or another run's
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	l.released = true
	dropPath(file)
	return nil
}

// Cleanup is the end of a run in this lane. A lane that Talos made and that is
// clean and fully on a remote is removed with the branches it checked out; any
// other is kept as it is. A home made by hand is never removed: clean and pushed,
// it is left detached at the base, so that it holds no pull request's branch.
//
// State is "removed", "detached" or "kept", with the reason. The claim is gone
// with a removed lane; Release is still needed for the others.
func (l *Lane) Cleanup(ctx context.Context) (state, reason string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.released {
		return "", "", refuse("cleanup", "the lane is released")
	}
	if !l.owned(ctx) {
		return "kept", "not-claimed", nil
	}
	if l.home.StageWriter(ctx, 0).Held() {
		return "kept", "in-use", nil
	}
	if !isRegular(filepath.Join(l.Path, autoMarker)) {
		dirty, err := l.home.Dirty(ctx)
		if err != nil || len(dirty) > 0 {
			return "kept", "dirty", ctx.Err()
		}
		if done, err := l.home.detach(ctx); err != nil || !done {
			return "kept", "unpushed", ctx.Err()
		}
		return "detached", "", nil
	}
	branches, why := l.home.removable(ctx)
	if why != "" {
		return "kept", why, ctx.Err()
	}
	trees, err := l.home.Worktrees(ctx)
	if err != nil {
		return "kept", "unpushed", ctx.Err()
	}
	base, err := l.home.baseBranch(ctx)
	if err != nil {
		return "kept", "unpushed", ctx.Err()
	}
	// The markers must be ignored files, or git would refuse the removal.
	if err := l.home.ignoreInTree(ctx, homeMarker, autoMarker, claimName); err != nil {
		return "kept", "remove-failed", nil
	}
	main := l.source.at(trees[0].Path)
	if err := main.removeTree(ctx, l.Path); err != nil {
		l.source.warn("lanes: %v", err)
		return "kept", "remove-failed", ctx.Err()
	}
	l.released = true
	dropPath(filepath.Join(l.Path, claimName))
	ctx = context.WithoutCancel(ctx)
	if _, err := main.git(ctx, "worktree", "prune"); err != nil {
		l.source.warn("lanes: %v", err)
	}
	for branch, tip := range branches {
		if branch == base {
			continue
		}
		if err := main.deleteBranch(ctx, branch, tip); err != nil {
			l.source.warn("lanes: branch %s is kept: %v", branch, err)
		}
	}
	return "removed", "", nil
}

// removable proves that nothing in this lane would be lost with it: no change, no
// new file, and every commit of its HEAD, its branches and the detached HEADs it
// left on a remote. It returns the branches with the tips that were checked. A
// read that fails is a reason to keep the lane.
func (r *Repo) removable(ctx context.Context) (branches map[string]string, why string) {
	dirty, err := r.dirtyPaths(ctx, "--untracked-files=normal")
	if err != nil {
		return nil, "unpushed"
	}
	if len(dirty) > 0 {
		return nil, "dirty"
	}
	branches, err = r.laneBranches(ctx, time.Time{})
	if err != nil {
		return nil, "unpushed"
	}
	if pushed, err := r.lanePushed(ctx, branches, time.Time{}, true); err != nil || !pushed {
		return nil, "unpushed"
	}
	return branches, ""
}

// Detach leaves the lane with no branch checked out, at origin's base branch. It
// reports false, and changes nothing, when HEAD has commits that no remote has.
func (l *Lane) Detach(ctx context.Context) (bool, error) { return l.home.detach(ctx) }

func (r *Repo) detach(ctx context.Context) (bool, error) {
	if local, err := r.unpushed(ctx, "HEAD"); err != nil || local {
		return false, err
	}
	branch, err := r.branch(ctx)
	if err != nil || branch == "" {
		return err == nil, err
	}
	return true, r.checkoutBase(ctx)
}

func (r *Repo) checkoutBase(ctx context.Context) error {
	base, err := r.baseBranch(ctx)
	if err != nil {
		return err
	}
	if base == "" {
		base = "main"
	}
	_, err = r.git(ctx, "checkout", "-q", "--detach", "refs/remotes/origin/"+base, "--")
	return err
}

// Ready rechecks the checkout after admission. A run without a claim could
// have left work between the lane check and the checkout record being taken.
func (l *Lane) Ready(ctx context.Context) bool {
	if l.home.StageWriter(ctx, 0).Held() {
		return false
	}
	_, why := l.home.removable(ctx)
	return why == ""
}

// Yield gives the lane to other runs while this one waits: clean, off its branch,
// and released. False means that the lane holds work, so it stays claimed. Use
// WaitLane to get a lane back.
func (l *Lane) Yield(ctx context.Context) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.owned(ctx) {
		return false, refuse("yield", "lane not owned")
	}
	if !l.Ready(ctx) {
		return false, ctx.Err()
	}
	if done, err := l.home.detach(ctx); err != nil || !done {
		return false, err
	}
	if err := l.release(ctx); err != nil {
		return false, err
	}
	return true, nil
}

var checkoutEntry = regexp.MustCompile(`^checkout: moving from ([^ ]*) to (.*)$`)

type reflogEntry struct {
	commit  string
	at      int64
	message string
}

// reflog is this worktree's own HEAD reflog, newest first. refs/heads is shared
// by every worktree, so only this log says what the lane did.
func (r *Repo) reflog(ctx context.Context) ([]reflogEntry, error) {
	out, err := r.line(ctx, "reflog", "show", "--date=unix", "--format=%H %gd %gs", "HEAD")
	if err != nil {
		return nil, err
	}
	var entries []reflogEntry
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		commit, rest, _ := strings.Cut(line, " ")
		selector, message, _ := strings.Cut(rest, " ")
		at, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(selector, "HEAD@{"), "}"), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("lanes: reflog of %s: %w", r.dir, err)
		}
		entries = append(entries, reflogEntry{commit, at, message})
	}
	if len(entries) == 0 {
		return nil, refuse("reflog", "%s has none, so what was done there is unknown", r.dir)
	}
	return entries, nil
}

// laneBranches maps the local branches this lane checked out since then, and the
// one it is on, to their tips.
func (r *Repo) laneBranches(ctx context.Context, since time.Time) (map[string]string, error) {
	log, err := r.reflog(ctx)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range log {
		if m := checkoutEntry.FindStringSubmatch(entry.message); m != nil && entry.at >= since.Unix() {
			names = append(names, m[2])
		}
	}
	current, err := r.branch(ctx)
	if err != nil {
		return nil, err
	}
	names = append(names, current)
	slices.Sort(names)
	branches := map[string]string{}
	for _, name := range slices.Compact(names) {
		if name == "" || commitID.MatchString(name) || r.checkBranch(ctx, name) != nil {
			continue
		}
		tip, err := r.commit(ctx, "refs/heads/"+name)
		if err != nil {
			return nil, err
		}
		if tip != "" {
			branches[name] = tip
		}
	}
	return branches, nil
}

// lanePushed reports whether the lane's branches, its HEAD when head is set, and
// the commits it made on a detached HEAD and left since then are all on a remote.
func (r *Repo) lanePushed(ctx context.Context, branches map[string]string, since time.Time, head bool) (bool, error) {
	var tips []string
	if head {
		tips = append(tips, "HEAD")
	}
	for _, tip := range branches {
		tips = append(tips, tip)
	}
	for _, tip := range tips {
		if local, err := r.unpushed(ctx, tip); err != nil || local {
			return false, err
		}
	}
	log, err := r.reflog(ctx)
	if err != nil {
		return false, err
	}
	left, taken := leftCommits(log, branches, since)
	if len(left) == 0 {
		return true, nil
	}
	// A commit that a remote-tracking ref had before was pushed, then rebased.
	before, err := r.line(ctx, "rev-list", "-g", "--remotes")
	if err != nil {
		return false, err
	}
	var input strings.Builder
	for _, commit := range left {
		input.WriteString(commit + "\n")
	}
	for _, commit := range append(taken, strings.Fields(before)...) {
		input.WriteString("^" + commit + "\n")
	}
	out, err := r.run(ctx, []byte(input.String()), nil, "rev-list", "--max-count=1", "--stdin", "--not", "--remotes")
	return err == nil && len(out) == 0, err
}

var (
	reflogMoved = regexp.MustCompile(`^reset: |^[^:]*\((?:start|finish|abort)\):`)
	reflogFast  = regexp.MustCompile(`^(?:merge|pull|rebase)[^:]*: Fast-forward$|^cherry-pick: fast-forward$`)
)

// leftCommits finds the commits made on a detached HEAD and then left: no branch
// names them, only the lane's own reflog. A commit that was only visited does not
// count, nor one made on, or taken onto, one of branches, because that branch is
// checked by itself. taken are the latter. log is newest first.
func leftCommits(log []reflogEntry, branches map[string]string, since time.Time) (left, taken []string) {
	made, gone, onto := map[string]bool{}, map[string]bool{}, map[string]bool{}
	onBranch := false
	for _, entry := range log {
		if m := checkoutEntry.FindStringSubmatch(entry.message); m != nil {
			// The entries after this one, which are older, were made on m[1].
			_, onBranch = branches[m[1]]
			if !commitID.MatchString(m[1]) {
				continue
			}
			if _, ok := branches[m[2]]; ok && entry.commit == m[1] {
				onto[m[1]] = true
			} else if entry.at >= since.Unix() {
				gone[m[1]] = true
			}
			continue
		}
		if !onBranch && !reflogMoved.MatchString(entry.message) && !reflogFast.MatchString(entry.message) {
			made[entry.commit] = true
		}
	}
	for commit := range gone {
		if made[commit] && !onto[commit] {
			left = append(left, commit)
		}
	}
	for commit := range onto {
		taken = append(taken, commit)
	}
	slices.Sort(left)
	slices.Sort(taken)
	return left, taken
}

// ── The issue a dirty checkout belongs to ───────────────────────────────────

// dirtyPaths lists the changed paths of the whole checkout, Talos's own markers
// left out.
func (r *Repo) dirtyPaths(ctx context.Context, untracked string) ([]string, error) {
	entries, err := r.list(ctx, "--no-optional-locks", "status", "--porcelain", "-z", "--no-renames", untracked, "--", ":/",
		":(top,exclude)"+homeMarker, ":(top,exclude)"+autoMarker, ":(top,exclude)"+claimName)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(entries))
	for _, entry := range entries {
		if len(entry) > 3 {
			paths = append(paths, entry[3:])
		}
	}
	return paths, nil
}

// Dirty groups untracked directories into single entries for cleanliness checks.
func (r *Repo) Dirty(ctx context.Context) ([]string, error) {
	return r.dirtyPaths(ctx, "--untracked-files=normal")
}

// DirtyFiles expands untracked directories for the run's file count and preview.
func (r *Repo) DirtyFiles(ctx context.Context) ([]string, error) {
	return r.dirtyPaths(ctx, "--untracked-files=all")
}

func (r *Repo) readMark(ctx context.Context) (path string, issue int, err error) {
	if path, err = r.gitPath(ctx, "talos-ci-dirty"); err != nil {
		return "", 0, err
	}
	data, err := readSmall(path, 64)
	if errors.Is(err, fs.ErrNotExist) {
		return path, 0, nil
	}
	if err != nil {
		return "", 0, err
	}
	issue, _ = parsePID(strings.TrimSpace(string(data)))
	return path, issue, nil
}

// MayMark reports, before a stage of issue starts, whether what the stage leaves
// behind is its own: the checkout is clean, or marked for that issue already.
func (r *Repo) MayMark(ctx context.Context, issue int) (bool, error) {
	dirty, err := r.Dirty(ctx)
	if err != nil {
		return false, err
	}
	_, marked, err := r.readMark(ctx)
	return len(dirty) == 0 || marked == issue, err
}

// MarkStage records, after a stage of issue ended, that the dirty checkout belongs
// to that issue. allowed is what MayMark said before the stage. A clean checkout
// drops the mark.
func (r *Repo) MarkStage(ctx context.Context, issue int, allowed bool) error {
	if err := checkIssue(issue); err != nil {
		return err
	}
	dirty, err := r.Dirty(ctx)
	if err != nil {
		return err
	}
	path, _, err := r.readMark(ctx)
	if err != nil {
		return err
	}
	if len(dirty) == 0 {
		return removeFile(path)
	}
	if !allowed {
		return nil
	}
	return replaceFile(path, fmt.Appendf(nil, "%d\n", issue), 0o666)
}

// PinnedIssue returns the issue that a dirty checkout belongs to, or 0. No other
// issue may start among its files. open asks the hosted service whether the issue
// is open with an open pull request; when it fails the pin stays, and when it says
// no the mark goes.
func (r *Repo) PinnedIssue(ctx context.Context, open func(ctx context.Context, issue int) (bool, error)) (int, error) {
	dirty, err := r.Dirty(ctx)
	if err != nil {
		return 0, err
	}
	path, issue, err := r.readMark(ctx)
	if err != nil {
		return 0, err
	}
	if len(dirty) > 0 && issue != 0 {
		if yes, err := open(ctx, issue); err != nil || yes {
			return issue, nil
		}
	}
	return 0, removeFile(path)
}

func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// ── Refill: one lane, several issues ────────────────────────────────────────

// Refill is the list of issues that one lane works through in order. Each is
// started at most once.
type Refill struct {
	Current int
	Rest    []int
}

// ParseRefill reads "<N>,<N>,...", each number once.
func ParseRefill(list string) (Refill, error) {
	var issues []int
	for _, word := range strings.Split(list, ",") {
		n, ok := parsePID(word)
		if !ok || slices.Contains(issues, n) {
			return Refill{}, refuse("refill", "%q is not a list of different issue numbers", list)
		}
		issues = append(issues, n)
	}
	return Refill{Current: issues[0], Rest: issues[1:]}, nil
}

// String is the list as ParseRefill reads it.
func (q Refill) String() string {
	words := []string{strconv.Itoa(q.Current)}
	for _, n := range q.Rest {
		words = append(words, strconv.Itoa(n))
	}
	return strings.Join(words, ",")
}

// RefillState is how one issue of a refill ended. The empty state is an end that
// is not about the issue, such as a cap or a stop request: it ends the lane.
type RefillState string

const (
	RefillFinished RefillState = "finished"
	RefillQueued   RefillState = "queued"
	RefillParked   RefillState = "parked"
)

var (
	mergedLine = regexp.MustCompile(`^merged pr=[0-9]+$`)
	closedLine = regexp.MustCompile(`^reason=issue-closed issue=[0-9]+$`)
)

// The ends that park an issue and let the lane go on, by kind and reason.
var parkedEnds = map[string][]string{
	"action=wait": {"blocked", "owner", "unassigned", "theirs", "dependency", "batched", "human-merge", "auto-merge-armed", "lease",
		"ci", "ci-pending", "none", "base-synced"},
	"verdict=wait": {"base-synced", "ci-rerun", "ci-pending"},
	"reason": {"blocked", "stage-blocked", "spec-unusable", "qa-flaky", "duplicate-pr", "fix-round-unchanged-head",
		"qa-fail-unchanged-head", "same-verdict-same-head"},
	"verdict=ask-owner": {"design-decision", "ci-still-red"},
	"verdict=block": {"forbidden-files", "closing-keyword", "pr-body-checklist", "siblings-capped",
		"roles-decision-mismatch", "queue-left-twice"},
}

// RefillOutcome reads the driver's own stop line. A line that is not listed ends
// the lane, so an end nobody thought of never starts another issue.
func RefillOutcome(stopLine string) (state RefillState, why string) {
	reason := ""
	if _, rest, ok := strings.Cut(" "+stopLine, " reason="); ok {
		reason, _, _ = strings.Cut(rest, " ")
	}
	kind, _, _ := strings.Cut(stopLine, " ")
	is := func(s string) bool { return stopLine == s || strings.HasPrefix(stopLine, s+" ") }
	switch {
	case mergedLine.MatchString(stopLine):
		return RefillFinished, "merged"
	case closedLine.MatchString(stopLine):
		return RefillFinished, "issue-closed"
	case is("queue verdict=merged"):
		// Every batch of the drain merged, and the checkout came back.
		rest := strings.ReplaceAll(stopLine, "verdict=merged", "")
		if strings.Contains(rest, "verdict=") || strings.Contains(rest, " stop ") || strings.Contains(rest, " checkout=failed") {
			return "", ""
		}
		return RefillQueued, "queue-merged"
	case is("action=ask-owner"):
		return RefillParked, "ask-owner"
	case is("verdict=handoff"):
		if reason == "" {
			return RefillParked, "handoff"
		}
		return "", ""
	}
	if kind == "reason="+reason {
		kind = "reason"
	}
	if reason != "" && slices.Contains(parkedEnds[kind], reason) {
		return RefillParked, reason
	}
	return "", ""
}

// HandOver makes the lane ready for its next issue: clean, every commit made in it
// since the run started on a remote, and detached at origin's base branch. False
// means that it holds unfinished work, which stays where it is.
func (l *Lane) HandOver(ctx context.Context, since time.Time) (bool, error) {
	dirty, err := l.home.Dirty(ctx)
	if err != nil || len(dirty) > 0 {
		return false, err
	}
	branches, err := l.home.laneBranches(ctx, since)
	if err != nil {
		return false, err
	}
	if pushed, err := l.home.lanePushed(ctx, branches, since, false); err != nil || !pushed {
		return false, err
	}
	if done, err := l.home.detach(ctx); err != nil || !done {
		return false, err
	}
	return true, l.home.checkoutBase(ctx)
}

// RefillStep is what a refill does after one of its issues ended.
type RefillStep struct {
	Next  int // the issue to start; 0 ends the lane
	State RefillState
	Why   string // why the issue ended, or why the lane ends
}

// NextIssue moves the lane from the issue that just ended to the next one. passes
// and limit are the run's dispatch passes, and since is its start. A Next of 0
// leaves q as it is, with the issues that were not started in Rest.
func (l *Lane) NextIssue(ctx context.Context, q *Refill, stopLine string, passes, limit int, since time.Time) (RefillStep, error) {
	state, why := RefillOutcome(stopLine)
	step := RefillStep{State: state, Why: why}
	if len(q.Rest) == 0 || state == "" {
		return step, nil
	}
	if passes >= limit {
		step.Why = "iterations-exhausted"
		return step, nil
	}
	if stop, err := l.home.StopRequested(ctx, since); err != nil {
		return step, err
	} else if stop {
		step.Why = "stop-requested"
		return step, nil
	}
	if ready, err := l.HandOver(ctx, since); err != nil {
		return step, err
	} else if !ready {
		step.Why = "unfinished-work"
		return step, nil
	}
	q.Current, q.Rest = q.Rest[0], q.Rest[1:]
	step.Next = q.Current
	return step, nil
}

// Resume is the value that carries a refill across an exec of the same process,
// "<pid>:<list>".
func (q Refill) Resume() string { return strconv.Itoa(os.Getpid()) + ":" + q.String() }

// ResumeRefill reads Resume's value. Another process's is refused.
func ResumeRefill(value string) (Refill, error) {
	pid, list, _ := strings.Cut(value, ":")
	if pid != strconv.Itoa(os.Getpid()) {
		return Refill{}, refuse("refill", "the list belongs to process %q", pid)
	}
	return ParseRefill(list)
}

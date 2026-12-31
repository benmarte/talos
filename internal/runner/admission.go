package runner

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	maxSlots        = 64 // the upper bound of every slot count
	sustainSeconds  = 120
	highLoad        = 1.0 // load average per CPU
	lowLoad         = 0.75
	defaultMaxWait  = 5 * time.Minute
	defaultHold     = 2 * time.Minute
	defaultHandover = 5 * time.Second
	heldVariable    = "TALOS_ADMISSION_HELD"
)

// Admission holds a command until one of the host's verification slots is free.
// A slot is a kernel lock on a file, which the command inherits: a killed driver
// frees no slot while its command still runs. Waiters are served in the order
// they queued. The files are the ones that Talos v0.29.0 uses.
type Admission struct {
	// Dir holds the slots. "" is DefaultAdmissionDir.
	Dir string
	// Slots is how many commands run at once, at most 64. 0 admits everything.
	Slots int
	// Adaptive lowers the limit, never below one, while the load stays high.
	Adaptive bool
	// MaxWait is how long a claim queues. 0 is five minutes.
	MaxWait time.Duration
	// Hold is how long the turn of an absent waiter is held. 0 is two minutes,
	// and a negative value holds none.
	Hold time.Duration
	// Handover is the longest wait after which a claim takes its slot itself. 0
	// is five seconds, and a negative value is none. See Claim.Direct.
	Handover time.Duration
}

// Place names a waiter's place in the queue. It outlives one claim: the next
// claim of a waiter that gave up takes it again, and it ends with the run.
type Place struct {
	RunPID   int    // the run that the place belongs to, 0 for none
	Issue    int    // 0: the place ends with its claim
	Checkout string // names the place when there is no run
}

func (p Place) key() string {
	switch {
	case p.Issue <= 0:
		return ""
	case p.RunPID > 0:
		return fmt.Sprintf("%d %d", p.RunPID, p.Issue)
	default:
		return fmt.Sprintf("0 %d %s", p.Issue, p.Checkout)
	}
}

// Claim is one request for a verification slot.
type Claim struct {
	Place Place
	// Direct is for a caller with no timeout of its own to protect. Without it, a
	// claim with a place that queued longer than Handover gives up as "ready" when
	// its turn comes, and the next claim has the slot at once.
	Direct bool
	// WaitDir gets a record of the wait, which Limits.WaitDir reads.
	WaitDir string
	// Stopped is polled while the claim waits. True ends the wait.
	Stopped func() bool
	// Waiting is called once, when the claim first has to wait.
	Waiting func()
}

// GaveUpError reports a claim that ended without a slot: nothing ran. It is
// neither a test failure nor a timeout, and its exit status is ExitGaveUp.
type GaveUpError struct {
	Reason string // "timeout", "stop" or "ready"
	Waited int    // seconds
}

func (e *GaveUpError) Error() string {
	const none = "no verification slot after %ds: nothing ran, exit %d. " +
		"This is neither a test failure nor a timeout: post nothing and add no label. "
	switch e.Reason {
	case "stop":
		return fmt.Sprintf(none+"`run --stop` was asked: end your stage now with "+
			"`BLOCKED: environment: stop-requested`.", e.Waited, ExitGaveUp)
	case "ready":
		return fmt.Sprintf("your turn for a verification slot came after %ds in the queue: nothing ran, "+
			"exit %d, so the wait does not come out of this verification's timeout. This is neither a test "+
			"failure nor a timeout: post nothing and add no label. Run the same command again now.",
			e.Waited, ExitGaveUp)
	default:
		return fmt.Sprintf(none+"Run the same command once more; if that call gets no slot either, end with "+
			"`BLOCKED: environment: verify-slot`.", e.Waited, ExitGaveUp)
	}
}

// Slot is a held slot.
type Slot struct {
	Waited time.Duration
	file   *os.File
}

// File is the locked file. Pass it to the command in Command.Files, so that the
// slot lives as long as the command does.
func (s *Slot) File() *os.File { return s.file }

// Release frees the slot. It unlocks the file as well as closing it, because a
// process that the command left behind may still have it open.
func (s *Slot) Release() {
	if s != nil && s.file != nil {
		unlock(s.file)
		s.file = nil
	}
}

// DefaultAdmissionDir is $TALOS_ADMISSION_DIR, else admission under $TALOS_HOME
// or ~/.talos.
func DefaultAdmissionDir() (string, error) {
	if dir := os.Getenv("TALOS_ADMISSION_DIR"); dir != "" {
		return dir, nil
	}
	if home := os.Getenv("TALOS_HOME"); home != "" {
		return filepath.Join(home, "admission"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".talos", "admission"), nil
}

func admissionDir(dir string) (string, error) {
	if dir == "" {
		var err error
		if dir, err = DefaultAdmissionDir(); err != nil {
			return "", err
		}
	}
	return dir, os.MkdirAll(dir, 0o700)
}

// StopFile is a Claim.Stopped that reads the file of `run --stop`: it is true
// once the file holds a time, in nanoseconds, later than since.
func StopFile(path string, since int64) func() bool {
	return func() bool {
		data, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		at, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
		return err == nil && at > since
	}
}

// WaitStatus sums the waits recorded in dir, in seconds, and gives the state of
// the latest: held, waiting, ready, timeout, stop, or none without a record.
func WaitStatus(dir string) (seconds int, latest string) {
	if dir == "" {
		return 0, "none"
	}
	before, err := os.Lstat(dir)
	if err != nil || !before.IsDir() {
		return 0, "none"
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, "none"
	}
	defer root.Close()
	list, err := root.Open(".")
	if err != nil {
		return 0, "none"
	}
	defer list.Close()
	if info, err := list.Stat(); err != nil || !os.SameFile(info, before) {
		return 0, "none"
	}
	// The stage can write here. A FIFO, link, huge file or directory flood
	// must not hang the driver when its timeout has already expired.
	latest = "none"
	newest := ""
	for scanned := 0; scanned <= 4096; {
		entries, err := list.ReadDir(128)
		scanned += len(entries)
		if scanned > 4096 || err != nil && err != io.EOF {
			return 0, "none"
		}
		for _, entry := range entries {
			name := entry.Name()
			if !entry.Type().IsRegular() || !waitName.MatchString(name) {
				continue
			}
			n, state := readWait(root, name)
			if state == "" {
				continue
			}
			if n > math.MaxInt32-seconds {
				return 0, "none"
			}
			seconds += n
			if name > newest {
				newest, latest = name, state
			}
		}
		if err == io.EOF {
			break
		}
	}
	return seconds, latest
}

var waitName = regexp.MustCompile(`^[0-9]{20}-[1-9][0-9]{0,9}$`)

func readWait(root *os.Root, name string) (int, string) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, ""
	}
	defer f.Close()
	var buf [32]byte
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 || info.Size() >= int64(len(buf)) {
		return 0, ""
	}
	n, err := io.ReadFull(f, buf[:])
	if err != io.ErrUnexpectedEOF || int64(n) != info.Size() {
		return 0, ""
	}
	value, state, ok := strings.Cut(strings.TrimSuffix(string(buf[:n]), "\n"), " ")
	seconds, err := strconv.ParseUint(value, 10, 31)
	if !ok || err != nil {
		return 0, ""
	}
	switch state {
	case "ready", "held", "waiting", "timeout", "stop":
		return int(seconds), state
	}
	return 0, ""
}

// Run runs cmd in a slot, under limits. A command inside one that already holds
// a slot runs at once, because it would wait for its own parent. An unusable
// slot directory also admits: slots pace work, they gate nothing. When the claim
// gives up, nothing runs, the exit code is ExitGaveUp and the error is a
// *GaveUpError.
func (a Admission) Run(ctx context.Context, claim Claim, cmd Command, limits Limits) (Outcome, error) {
	env := cmd.Env
	if env == nil {
		env = os.Environ()
	}
	// These belong to this claim, not to one that the command makes. The wait
	// records too: a test could otherwise extend its stage's timeout.
	cmd.Env = unsetenv(env, "TALOS_ADMISSION_DIRECT", "TALOS_ADMISSION_ISSUE", "TALOS_ADMISSION_WAIT_DIR")
	if a.Slots <= 0 || slices.Contains(strings.Fields(getenv(env, heldVariable)), "verify") {
		return Supervise(ctx, cmd, limits)
	}
	slot, err := a.Acquire(ctx, claim)
	var gaveUp *GaveUpError
	switch {
	case errors.As(err, &gaveUp):
		return Outcome{ExitCode: ExitGaveUp}, err
	case ctx.Err() != nil:
		slot.Release()
		return Outcome{ExitCode: 143, Canceled: true}, context.Cause(ctx)
	case err != nil:
		if cmd.Stderr != nil {
			fmt.Fprintf(cmd.Stderr, "talos:admission unavailable, running unadmitted: %v\n", err)
		}
	default:
		defer slot.Release()
		cmd.Files = append(slices.Clone(cmd.Files), slot.File())
	}
	cmd.Env = setenv(cmd.Env, heldVariable, "verify")
	return Supervise(ctx, cmd, limits)
}

// Acquire waits for a slot. It returns a *GaveUpError when the wait was too long
// or was stopped, and the cause of ctx when that ended it, which also gives up
// the place. Any other error means that the slot directory cannot be used.
func (a Admission) Acquire(ctx context.Context, claim Claim) (slot *Slot, err error) {
	root, err := admissionDir(a.Dir)
	if err != nil {
		return nil, err
	}
	slots := min(max(a.Slots, 1), maxSlots)
	maxWait := orDefault(a.MaxWait, defaultMaxWait)
	hold := orDefault(a.Hold, defaultHold)
	handover := orDefault(a.Handover, defaultHandover)

	began := time.Now()
	record := newWaitRecord(claim.WaitDir, began)
	queue := filepath.Join(root, "queue.lock")
	key := claim.Place.key()
	var ticket string
	var mine *os.File
	err = underLock(queue, func() (err error) {
		ticket, mine, err = place(root, key)
		return err
	})
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		_ = underLock(queue, func() error {
			if keep { // its turn is held from now
				now := time.Now()
				return os.Chtimes(ticket, now, now)
			}
			return os.Remove(ticket)
		})
		unlock(mine)
	}()

	waited, queued := 0, false
	for {
		var file *os.File
		err := underLock(queue, func() error {
			limit := slots
			if a.Adaptive {
				loads, ok := hostLoad(ctx)
				limit = adaptiveLimit(root, slots, loads, ok, time.Now())
			}
			away, head, err := ahead(root, ticket, hold)
			if err != nil || !head {
				return err
			}
			file, err = take(root, limit-away)
			return err
		})
		if err != nil {
			return nil, err
		}
		elapsed := time.Since(began)
		if file != nil {
			if key != "" && !claim.Direct && queued && elapsed > handover {
				unlock(file)
				keep = true
				record.write(waited, "ready")
				return nil, &GaveUpError{Reason: "ready", Waited: waited}
			}
			record.write(waited, "held")
			return &Slot{Waited: time.Duration(waited) * time.Second, file: file}, nil
		}
		waited = int(elapsed/time.Second) + 1
		reason := ""
		if claim.Stopped != nil && claim.Stopped() {
			reason = "stop"
		} else if elapsed >= maxWait {
			reason = "timeout"
		}
		if reason != "" {
			keep = key != ""
			record.write(waited, reason)
			return nil, &GaveUpError{Reason: reason, Waited: waited}
		}
		record.write(waited, "waiting")
		if !queued {
			queued = true
			if claim.Waiting != nil {
				claim.Waiting()
			}
		}
		pause := 500 * time.Millisecond
		if elapsed < 2*time.Second {
			pause = 100 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-time.After(pause):
		}
	}
}

// orDefault reads a duration whose zero value is a default and whose negative
// values are zero.
func orDefault(d, fallback time.Duration) time.Duration {
	if d == 0 {
		return fallback
	}
	return max(d, 0)
}

func flock(file *os.File, how int) error {
	for {
		if err := syscall.Flock(int(file.Fd()), how); err != syscall.EINTR {
			return err
		}
	}
}

// openLocked opens path with an exclusive lock on it. It returns nil without an
// error when wait is false and another holder has the lock.
func openLocked(path string, wait bool) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	return lockOpen(file, wait)
}

func lockOpen(file *os.File, wait bool) (*os.File, error) {
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	if err := flock(file, how); err != nil {
		_ = file.Close()
		if !wait && errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, nil
		}
		return nil, err
	}
	return file, nil
}

// unlock frees the lock at once. A close alone would leave it to a child that
// is being started at this moment and still has a copy of the descriptor.
func unlock(file *os.File) {
	if file != nil {
		_ = flock(file, syscall.LOCK_UN)
		_ = file.Close()
	}
}

func underLock(path string, do func() error) error {
	guard, err := openLocked(path, true)
	if err != nil {
		return err
	}
	defer unlock(guard)
	return do()
}

// take locks a free slot while fewer than limit are held, else returns nil. The
// held ones are counted across every caller's limit, so none of them is passed.
func take(root string, limit int) (*os.File, error) {
	var kept *os.File
	var free []*os.File
	held := 0
	defer func() {
		for _, file := range free {
			unlock(file)
		}
	}()
	for i := range maxSlots {
		file, err := openLocked(filepath.Join(root, "slot."+strconv.Itoa(i)), false)
		if err != nil {
			return nil, err
		}
		if file == nil {
			held++
		} else {
			free = append(free, file)
		}
	}
	if len(free) > 0 && held < limit {
		kept, free = free[0], free[1:]
	}
	return kept, nil
}

func processRunning(pid int) bool {
	return !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

func tickets(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "ticket.") {
			paths = append(paths, filepath.Join(root, entry.Name()))
		}
	}
	return paths, nil
}

// openTicket opens a ticket that is still there. It never creates one: another
// process may remove one at any moment.
func openTicket(path string) (*os.File, string, error) {
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	buffer := make([]byte, 8192)
	n, err := file.ReadAt(buffer, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		_ = file.Close()
		return nil, "", err
	}
	return file, string(buffer[:n]), nil
}

// ahead counts the turns held before ticket for waiters that are away. head is
// false while a waiter is queued before it. A place whose run is gone is
// removed.
func ahead(root, ticket string, hold time.Duration) (away int, head bool, err error) {
	paths, err := tickets(root)
	if err != nil {
		return 0, false, err
	}
	for _, path := range paths {
		if path >= ticket {
			break
		}
		file, key, err := openTicket(path)
		if err != nil {
			return 0, false, err
		}
		if file == nil {
			continue
		}
		if file, err = lockOpen(file, false); err != nil {
			return 0, false, err
		}
		if file == nil {
			return 0, false, nil
		}
		info, err := file.Stat()
		if err != nil {
			unlock(file)
			return 0, false, err
		}
		owner, _, _ := strings.Cut(key, " ")
		pid, err := strconv.Atoi(owner)
		gone := err != nil || pid < 0 || (pid != 0 && !processRunning(pid))
		if !gone && time.Since(info.ModTime()) < hold {
			away++
		} else if gone || pid == 0 {
			_ = os.Remove(path)
		}
		unlock(file)
	}
	return away, true, nil
}

// place returns the ticket that key already has, else a new one at the back,
// with its lock held. The caller holds the queue lock.
func place(root, key string) (string, *os.File, error) {
	if key != "" {
		paths, err := tickets(root)
		if err != nil {
			return "", nil, err
		}
		for _, path := range paths {
			file, found, err := openTicket(path)
			if err != nil {
				return "", nil, err
			}
			if file == nil {
				continue
			}
			if found != key {
				_ = file.Close()
				continue
			}
			// Another claim of this run and issue may be waiting on it.
			if file, err = lockOpen(file, false); err != nil {
				return "", nil, err
			}
			if file != nil {
				return path, file, nil
			}
		}
	}
	counter := filepath.Join(root, "seq")
	next := 1
	if data, err := os.ReadFile(counter); err == nil {
		if last, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
			next = last + 1
		}
	}
	// Renamed into place: a half-written number would restart the order.
	if err := replaceFile(counter, []byte(strconv.Itoa(next)), 0o644); err != nil {
		return "", nil, err
	}
	path := filepath.Join(root, fmt.Sprintf("ticket.%015d", next))
	file, err := openLocked(path, true)
	if err != nil {
		return "", nil, err
	}
	if _, err := file.WriteString(key); err != nil {
		unlock(file)
		_ = os.Remove(path)
		return "", nil, err
	}
	return path, file, nil
}

func replaceFile(path string, data []byte, mode os.FileMode) error {
	if err := os.WriteFile(path+".tmp", data, mode); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// waitRecord is one claim's file in the wait directory. It is best effort.
type waitRecord struct{ path string }

func newWaitRecord(dir string, now time.Time) waitRecord {
	if dir == "" {
		return waitRecord{}
	}
	return waitRecord{filepath.Join(dir, fmt.Sprintf("%020d-%d", now.UnixNano(), os.Getpid()))}
}

func (r waitRecord) write(waited int, state string) {
	if r.path == "" {
		return
	}
	dir, name := filepath.Split(r.path)
	if os.MkdirAll(dir, 0o755) != nil {
		return
	}
	f, err := os.CreateTemp(dir, "."+name+".*")
	if err != nil {
		return
	}
	_, err = fmt.Fprintf(f, "%d %s\n", waited, state)
	if closeErr := f.Close(); err != nil || closeErr != nil || os.Rename(f.Name(), r.path) != nil {
		_ = os.Remove(f.Name())
	}
}

// hostLoad is the 1, 5 and 15 minute load average per CPU.
func hostLoad(ctx context.Context) (loads [3]float64, ok bool) {
	var words []string
	if data, err := os.ReadFile("/proc/loadavg"); err == nil {
		words = strings.Fields(string(data))
	} else {
		// macOS prints "{ 1.20 1.31 1.42 }".
		out, err := exec.CommandContext(ctx, "/usr/sbin/sysctl", "-n", "vm.loadavg").Output()
		if err != nil {
			return loads, false
		}
		words = strings.Fields(strings.Trim(strings.TrimSpace(string(out)), "{}"))
	}
	if len(words) < 3 {
		return loads, false
	}
	for i := range loads {
		load, err := strconv.ParseFloat(strings.ReplaceAll(words[i], ",", "."), 64)
		if err != nil {
			return loads, false
		}
		loads[i] = load / float64(runtime.NumCPU())
	}
	return loads, true
}

// adaptiveLimit is the verification limit after one reading of the load. The 5
// and 15 minute figures say that a level has lasted, however rarely anyone asks.
func adaptiveLimit(root string, slots int, loads [3]float64, ok bool, now time.Time) int {
	path := filepath.Join(root, "adaptive.json")
	limit, changed := slots, 0.0
	var state struct {
		Limit   *float64 `json:"limit"`
		Changed *float64 `json:"changed"`
	}
	if data, err := os.ReadFile(path); err == nil && json.Unmarshal(data, &state) == nil &&
		state.Limit != nil && state.Changed != nil {
		limit, changed = min(slots, max(1, int(*state.Limit))), *state.Changed
	}
	if !ok {
		return limit
	}
	last, at := limit, unixSeconds(now)
	switch {
	case loads[0] > highLoad && loads[1] > highLoad && limit > 1 && at-changed >= sustainSeconds:
		limit--
	case loads[1] < lowLoad && loads[2] < lowLoad && limit < slots && at-changed >= 2*sustainSeconds:
		limit++
	default:
		return limit
	}
	data, err := json.Marshal(map[string]any{"limit": limit, "changed": at})
	if err != nil || replaceFile(path, data, 0o644) != nil {
		return last // not recorded, so not applied: the slots still work
	}
	return limit
}

func unixSeconds(t time.Time) float64 { return float64(t.UnixNano()) / 1e9 }

// ErrProviderFull reports that every slot of a provider account is in use.
var ErrProviderFull = errors.New("runner: provider-slot-full")

// Providers limits how many stages use one provider account at once, across the
// host. A claim never queues: a prompt would be stale by the time it ran.
type Providers struct {
	// Dir holds one directory for each account. "" is DefaultAdmissionDir.
	Dir string
	// Slots is the size of an account by profile name, else by runner. An
	// account without an entry has no limit.
	Slots map[string]int
	// Adaptive lowers an account's limit when it runs out of quota and raises it
	// again after enough active work that ended well.
	Adaptive bool
}

var (
	slotEntry  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}=[1-9][0-9]?$`)
	accountKey = regexp.MustCompile(`^(?:bare|profile:[A-Za-z0-9][A-Za-z0-9_-]{0,31}):[a-z]+$`)
)

// ParseProviderSlots reads the entries of admission.provider_slots, such as
// "claude=3".
func ParseProviderSlots(entries []string) (map[string]int, error) {
	sizes := make(map[string]int, len(entries))
	for _, entry := range entries {
		if !slotEntry.MatchString(entry) {
			return nil, fmt.Errorf("runner: invalid admission.provider_slots entry %q", entry)
		}
		name, value, _ := strings.Cut(entry, "=")
		size, err := strconv.Atoi(value)
		if _, again := sizes[name]; err != nil || size > maxSlots || again {
			return nil, fmt.Errorf("runner: invalid admission.provider_slots limit %q", entry)
		}
		sizes[name] = size
	}
	return sizes, nil
}

func (p Providers) limit(account string) (int, error) {
	if len(p.Slots) == 0 {
		return 0, nil
	}
	if !accountKey.MatchString(account) {
		return 0, fmt.Errorf("runner: invalid account %q", account)
	}
	cut := strings.LastIndexByte(account, ':')
	owner, runner := account[:cut], account[cut+1:]
	if profile, ok := strings.CutPrefix(owner, "profile:"); ok {
		if size, ok := p.Slots[profile]; ok {
			return size, nil
		}
	}
	return p.Slots[runner], nil
}

// Free reports whether a slot of the account could be had now.
func (p Providers) Free(account string) (bool, error) {
	file, limited, err := p.slot(account, "probe", time.Now(), time.Time{}, 0)
	if err != nil {
		return false, err
	}
	unlock(file)
	return !limited || file != nil, nil
}

// Acquire takes a slot of the account, or fails with ErrProviderFull. The slot
// is nil, which Release allows, when the account has no limit.
func (p Providers) Acquire(account string) (*Slot, error) {
	file, limited, err := p.slot(account, "provider", time.Now(), time.Time{}, 0)
	if err != nil || !limited {
		return nil, err
	}
	if file == nil {
		return nil, ErrProviderFull
	}
	return &Slot{file: file}, nil
}

// Quota records that the account ran out of quota, which lowers an adaptive
// limit by one.
func (p Providers) Quota(account string) error {
	if !p.Adaptive {
		return nil
	}
	_, _, err := p.slot(account, "quota", time.Now(), time.Time{}, 0)
	return err
}

// Worked records an admission that ended well: when it started, and how long it
// ran by a clock that leaves out the time a suspended host slept.
func (p Providers) Worked(account string, started time.Time, active time.Duration) error {
	if !p.Adaptive {
		return nil
	}
	_, _, err := p.slot(account, "worked", time.Now(), started, active)
	return err
}

// slot probes or takes a slot, and moves the adaptive limit. The limit rises on
// active seconds of admissions that ended well. One that began before since (the
// last quota, rise or counted end) adds nothing, so work that overlaps is never
// counted twice.
func (p Providers) slot(account, action string, now, started time.Time, worked time.Duration) (file *os.File, limited bool, err error) {
	slots, err := p.limit(account)
	if err != nil || slots <= 0 {
		return nil, false, err
	}
	base, err := admissionDir(p.Dir)
	if err != nil {
		return nil, true, err
	}
	root := filepath.Join(base, account)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, true, err
	}
	err = underLock(filepath.Join(root, "queue.lock"), func() error {
		limit, since, active := slots, 0.0, 0.0
		path := filepath.Join(root, "adaptive.json")
		if p.Adaptive {
			var state struct {
				Limit  *float64 `json:"limit"`
				Since  *float64 `json:"since"`
				Active float64  `json:"active"`
			}
			data, err := os.ReadFile(path)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if err == nil && json.Unmarshal(data, &state) == nil && state.Limit != nil && state.Since != nil {
				limit, since, active = min(slots, max(1, int(*state.Limit))), *state.Since, state.Active
			}
		}
		if action == "probe" || action == "provider" {
			var err error
			if file, err = take(root, limit); err != nil {
				return err
			}
		}
		if !p.Adaptive || action == "probe" {
			return nil
		}
		at := unixSeconds(now)
		switch {
		case action == "quota":
			limit, active = max(1, limit-1), 0
		case limit >= slots:
			return nil
		case action == "worked" && unixSeconds(started) >= since:
			active += max(0, min(worked.Seconds(), at-unixSeconds(started)))
		case file != nil && active >= 2*sustainSeconds:
			limit, active = limit+1, 0
		default:
			return nil
		}
		data, err := json.Marshal(map[string]any{"limit": limit, "since": at, "active": active})
		if err != nil {
			return err
		}
		return replaceFile(path, data, 0o644)
	})
	if err != nil {
		unlock(file)
		file = nil
	}
	return file, true, err
}

// DownMark is one row of .talos/providers.json: a connection, a runner or one
// model of a connection that is not to be used until DownUntil.
type DownMark struct {
	DownUntil string `json:"down_until"`
	Reason    string `json:"reason"`
	Since     string `json:"since"`
	Scope     string `json:"scope,omitempty"` // "bare": not for profiles
}

const (
	markTime      = "2006-01-02T15:04:05Z"
	quotaReason   = "provider-quota"
	defaultDownS  = 900
	marksLockWait = 5 * time.Second
)

// DownMarks is a providers.json file. A missing or corrupt one marks nothing.
type DownMarks struct{ Path string }

// liveMark is a mark that has not expired, with the whole seconds it has left.
type liveMark struct {
	DownMark
	left int
}

func (d DownMarks) rows() (map[string]json.RawMessage, error) {
	data, err := os.ReadFile(d.Path)
	if err != nil {
		return nil, err
	}
	var rows map[string]json.RawMessage
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, err
	}
	if rows == nil {
		return nil, errors.New("not a mapping")
	}
	return rows, nil
}

func (d DownMarks) live(now time.Time) (map[string]liveMark, error) {
	marks := make(map[string]liveMark)
	if d.Path == "" {
		return marks, nil
	}
	rows, err := d.rows()
	if errors.Is(err, os.ErrNotExist) {
		return marks, nil
	}
	for name, row := range rows {
		var mark DownMark
		// A field of the wrong type leaves the others read.
		if err := json.Unmarshal(row, &mark); err != nil && mark.DownUntil == "" {
			continue
		}
		until, err := time.Parse(markTime, mark.DownUntil)
		if err != nil {
			continue
		}
		if left := int(math.Ceil(until.Sub(now).Seconds())); left > 0 {
			marks[name] = liveMark{mark, left}
		}
	}
	return marks, err
}

// Mark records a connection as down. The name is an account ("bare:claude",
// "profile:work:claude"), a runner ("claude"), or a model of an account
// ("model:bare:claude:opus").
func (d DownMarks) Mark(name, reason string, seconds int) error {
	return d.update(func(rows map[string]json.RawMessage, now time.Time) error {
		reason = strings.Map(func(r rune) rune {
			if r < 32 || r == 127 {
				return -1
			}
			return r
		}, reason)
		if text := []rune(reason); len(text) > 200 {
			reason = string(text[:200])
		}
		mark := DownMark{
			DownUntil: now.Add(time.Duration(seconds) * time.Second).Format(markTime),
			Reason:    reason,
			Since:     now.Format(markTime),
		}
		if bare, ok := strings.CutPrefix(name, "bare:"); ok {
			name, mark.Scope = bare, "bare"
		}
		row, err := json.Marshal(mark)
		rows[name] = row
		return err
	})
}

// ClearModel drops the mark of one model of an account, once that model worked.
func (d DownMarks) ClearModel(account, model string) error {
	family := modelFamily(model)
	rows, err := d.rows()
	name := "model:" + account + ":" + family
	if err != nil || family == "" || rows[name] == nil {
		return nil
	}
	return d.update(func(rows map[string]json.RawMessage, _ time.Time) error {
		delete(rows, name)
		return nil
	})
}

// update rewrites the file under its lock and drops the expired rows.
func (d DownMarks) update(change func(map[string]json.RawMessage, time.Time) error) error {
	if err := os.MkdirAll(filepath.Dir(d.Path), 0o755); err != nil {
		return err
	}
	release := lockDirectory(d.Path, marksLockWait)
	defer release()
	now := time.Now().UTC()
	rows, err := d.rows()
	if err != nil {
		rows = make(map[string]json.RawMessage)
	}
	for name, row := range rows {
		var mark DownMark
		_ = json.Unmarshal(row, &mark)
		if until, err := time.Parse(markTime, mark.DownUntil); err != nil || !until.After(now) {
			delete(rows, name)
		}
	}
	if err := change(rows, now); err != nil {
		return err
	}
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", " ")
	if err := encoder.Encode(rows); err != nil {
		return err
	}
	temporary := fmt.Sprintf("%s.tmp.%d.%d", d.Path, os.Getpid(), rand.Uint32())
	if err := os.WriteFile(temporary, text.Bytes(), 0o644); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return os.Rename(temporary, d.Path)
}

// lockDirectory takes the lock that pipeline-lock.sh takes on a resource: the
// exclusive create of <resource>.lock.d/pid. As there, a lock that stays busy is
// passed over in the end, because bookkeeping never blocks a stage.
func lockDirectory(resource string, wait time.Duration) (release func()) {
	dir := resource + ".lock.d"
	holderFile := filepath.Join(dir, "pid")
	token := lockToken()
	for end := time.Now().Add(wait); ; time.Sleep(200 * time.Millisecond) {
		if os.Mkdir(dir, 0o755) == nil && createExclusive(holderFile, token) {
			return func() {
				if readToken(holderFile) == token {
					removeLock(dir)
				}
			}
		}
		if holder := readToken(holderFile); lockAbandoned(dir, holder) {
			// The lock may have changed hands since it was read. It is removed only
			// under the reclaim gate, and only while the dead holder still has it.
			gate, mine := dir+".reclaim", lockToken()
			if createExclusive(gate, mine) {
				if readToken(holderFile) == holder && lockAbandoned(dir, holder) {
					removeLock(dir)
				}
				if readToken(gate) == mine {
					_ = os.Remove(gate)
				}
			}
		}
		if !time.Now().Before(end) {
			return func() {}
		}
	}
}

func lockToken() string {
	return fmt.Sprintf("%d:%d-%d", os.Getpid(), rand.Uint32(), rand.Uint32())
}

func createExclusive(path, text string) bool {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return false
	}
	_, err = file.WriteString(text + "\n")
	return errors.Join(err, file.Close()) == nil
}

func readToken(path string) string {
	data, _ := os.ReadFile(path)
	return strings.TrimRight(string(data), "\n")
}

// lockAbandoned reports whether a lock's holder is dead. A holder that left no
// token died while it took the lock, once the directory is over a minute old.
func lockAbandoned(dir, holder string) bool {
	owner, _, _ := strings.Cut(holder, ":")
	if owner == "" {
		info, err := os.Stat(dir)
		return err == nil && time.Since(info.ModTime()) > time.Minute
	}
	pid, err := strconv.Atoi(owner)
	return err == nil && pid > 0 && !processRunning(pid)
}

// removeLock renames the directory aside first, so that a racer's new token is
// never deleted halfway.
func removeLock(dir string) {
	aside := fmt.Sprintf("%s.rm.%d.%d", dir, os.Getpid(), rand.Uint32())
	if os.Rename(dir, aside) == nil {
		_ = os.RemoveAll(aside)
	}
}

var familyName = regexp.MustCompile(`(?:^|[-_./:])(opus|sonnet|haiku|fable)(?:$|[^a-z])`)

func modelFamily(model string) string {
	if m := familyName.FindStringSubmatch(strings.ToLower(model)); m != nil {
		return m[1]
	}
	return ""
}

// Candidate is a connection that a stage could start on.
type Candidate struct {
	Account string // "bare:<runner>" or "profile:<name>:<runner>"
	Model   string // "" is the connection's default
}

// ProviderWait says why no connection can start now, and when to ask again.
type ProviderWait struct {
	Reason     string // "provider-quota" or "provider-slot"
	RetryAfter int    // seconds
	Account    string // the connection, runner or model that is marked or full
	Until      string // when a quota mark ends
	Model      string // the one model that a quota mark is about
}

func (w ProviderWait) note() string {
	note := " account=" + w.Account
	if w.Until != "" {
		note += " until=" + w.Until
	}
	if w.Model != "" {
		note += " model=" + w.Model
	}
	return note
}

// String is the line that the Talos run driver reads.
func (w ProviderWait) String() string {
	return fmt.Sprintf("action=wait reason=%s retry_after_s=%d%s", w.Reason, w.RetryAfter, w.note())
}

func (w ProviderWait) compare(other ProviderWait) int {
	return cmp.Or(cmp.Compare(w.RetryAfter, other.RetryAfter), cmp.Compare(w.Reason, other.Reason),
		cmp.Compare(w.note(), other.note()))
}

// Availability returns the accounts that could start now, in order. With none,
// it returns the wait that ends first, or nil when only ordinary failures hold
// them, which is no reason to wait.
func (p Providers) Availability(marks DownMarks, candidates []Candidate) ([]string, *ProviderWait, error) {
	live, _ := marks.live(time.Now())
	var ready []string
	var waits, cooldowns []ProviderWait
	for _, candidate := range candidates {
		if mark, name := heldBy(live, candidate, false); name != "" {
			wait := ProviderWait{Reason: quotaReason, RetryAfter: mark.left, Account: name, Until: mark.DownUntil}
			if strings.HasPrefix(name, "model:") {
				wait.Model = name[strings.LastIndexByte(name, ':')+1:]
			}
			// A fallback that failed otherwise may recover before the primary's
			// reset. Its failure alone never makes a quota wait.
			if mark.Reason == quotaReason {
				waits = append(waits, wait)
			} else {
				cooldowns = append(cooldowns, wait)
			}
			continue
		}
		free, err := p.Free(candidate.Account)
		if err != nil {
			return nil, nil, err
		}
		if free {
			ready = append(ready, candidate.Account)
		} else {
			waits = append(waits, ProviderWait{Reason: "provider-slot", RetryAfter: 1, Account: candidate.Account})
		}
	}
	if len(ready) > 0 || len(waits) == 0 {
		return ready, nil, nil
	}
	first := slices.MinFunc(append(waits, cooldowns...), ProviderWait.compare)
	return nil, &first, nil
}

// heldBy returns the mark that holds a candidate longest, and its name. The
// mark's Reason is provider-quota when any of the marks on it is one.
func heldBy(live map[string]liveMark, candidate Candidate, startup bool) (liveMark, string) {
	cut := strings.LastIndexByte(candidate.Account, ':')
	runner := candidate.Account[cut+1:]
	bare := strings.HasPrefix(candidate.Account, "bare:")
	names := []string{runner}
	if !bare {
		names = append(names, candidate.Account)
	}
	prefix := "model:" + candidate.Account + ":"
	if family := modelFamily(candidate.Model); family != "" {
		names = append(names, prefix+family)
	} else if !startup {
		// The default could be any limited model of this connection.
		for name := range live {
			if strings.HasPrefix(name, prefix) {
				names = append(names, name)
			}
		}
	}
	var held liveMark
	heldName, quota := "", false
	for _, name := range names {
		mark, ok := live[name]
		if !ok || (name == runner && !bare && mark.Scope == "bare") {
			continue
		}
		quota = quota || mark.Reason == quotaReason
		if heldName == "" || mark.left > held.left || (mark.left == held.left && name > heldName) {
			held, heldName = mark, name
		}
	}
	if quota {
		held.Reason = quotaReason
	}
	return held, heldName
}

// QuotaHold returns the seconds for which a quota mark holds a whole account,
// whatever model a role would name, and the name of that mark. 0 is no hold.
func (d DownMarks) QuotaHold(account string) (seconds int, name string) {
	live, _ := d.live(time.Now())
	mark, name := heldBy(live, Candidate{Account: account}, true)
	if name == "" || mark.Reason != quotaReason {
		return 0, ""
	}
	return mark.left, name
}

// Watch returns the seconds that the named quota mark has left, 0 when it is
// gone, and -1 when the file cannot be read: a writer that replaces it in place
// (an editor, a script) leaves it empty or partial for a moment, and that proves
// no mark gone, so a wait on the mark must not end on it (#1736).
func (d DownMarks) Watch(name string) int {
	live, err := d.live(time.Now())
	if err != nil {
		return -1
	}
	if mark := live[strings.TrimPrefix(name, "bare:")]; mark.Reason == quotaReason {
		return mark.left
	}
	return 0
}

package runner

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	stageGrace   = 3 * time.Second        // TERM to KILL for a stage
	boundedGrace = 200 * time.Millisecond // TERM to KILL for a bounded command
	recordLinger = 2 * time.Second        // how long an ended group is waited for
)

// ErrUnrecorded reports that a stage's process group could not be recorded, so
// the stage was not left running.
var ErrUnrecorded = errors.New("runner: the stage's process group could not be recorded")

// Command is one external program. Argv is executed as it stands: no shell
// reads it.
type Command struct {
	Argv []string
	Dir  string   // "" is the current directory
	Env  []string // nil is this process's environment
	// Stdin is the child's standard input. Nil, or a character device such as a
	// terminal, is /dev/null: a process group in the background is stopped when
	// it reads a terminal.
	Stdin *os.File
	// Stdout and Stderr get the output. An *os.File is handed to the child as it
	// is. Any other writer is filled when the command has ended, so a process
	// that the command leaves behind never holds the call open.
	Stdout io.Writer
	Stderr io.Writer
	Files  []*os.File // inherited from descriptor 3 on
}

// Limits says how Supervise bounds a command.
type Limits struct {
	// Timeout is the wall-clock limit. 0 is no limit.
	Timeout time.Duration
	// Grace is the longest time between TERM and KILL. 0 is three seconds.
	Grace time.Duration
	// WaitDir holds the verification waits that admission records. What is added
	// there while the command runs is added to Timeout.
	WaitDir string
	// Record is the path prefix of the process group record (see StageMark). ""
	// writes none.
	Record string
}

// Outcome is what became of a command.
type Outcome struct {
	// ExitCode is the command's status, 128+n when signal n ended it, 124 when
	// Supervise timed it out, 143 when Supervise was canceled, and 126 or 127
	// when it could not be started.
	ExitCode int
	Started  bool // false: nothing ran
	TimedOut bool
	Canceled bool
	Group    int // the process group, which is the pid of its leader
	// GroupAlive is true when a process of the group has outlived the leader. A
	// command that ends by itself may leave one behind. It is not killed.
	GroupAlive bool
	Elapsed    time.Duration
}

// Bounded runs a short command, such as a hook, under a wall-clock limit. When
// the limit passes or ctx ends, the command's whole process group gets TERM,
// and KILL 0.2 seconds later. ExitCode is always the command's own status, so
// TimedOut and Canceled say why it ended.
func Bounded(ctx context.Context, limit time.Duration, cmd Command) (Outcome, error) {
	return supervise(ctx, cmd, Limits{Timeout: limit, Grace: boundedGrace}, true)
}

// Supervise runs a command in a process group of its own and waits for it. When
// the limit passes or ctx ends, the group gets TERM, then KILL as soon as its
// leader is gone or the grace is over. The error is the cause of a cancellation,
// or says why the command did not start or its output could not be copied.
func Supervise(ctx context.Context, cmd Command, limits Limits) (Outcome, error) {
	return supervise(ctx, cmd, limits, false)
}

func supervise(ctx context.Context, cmd Command, limits Limits, bounded bool) (Outcome, error) {
	if ctx.Err() != nil {
		return Outcome{ExitCode: 143, Canceled: true}, context.Cause(ctx)
	}
	if len(cmd.Argv) == 0 {
		return Outcome{ExitCode: 127}, errors.New("runner: empty command")
	}
	env := cmd.Env
	if env == nil {
		env = os.Environ()
	}
	path, err := lookPath(cmd.Argv[0], cmd.Dir, env)
	if err != nil {
		code := 127
		if errors.Is(err, os.ErrPermission) {
			code = 126
		}
		return Outcome{ExitCode: code}, fmt.Errorf("runner: %s: %w", cmd.Argv[0], err)
	}
	if limits.Record != "" {
		if err := probeRecord(limits.Record); err != nil {
			return Outcome{ExitCode: 1}, fmt.Errorf("%w: %v", ErrUnrecorded, err)
		}
	}
	stdout, err := openSink(cmd.Stdout)
	if err != nil {
		return Outcome{ExitCode: 1}, err
	}
	defer stdout.close()
	stderr, err := openSink(cmd.Stderr)
	if err != nil {
		return Outcome{ExitCode: 1}, err
	}
	defer stderr.close()

	child := &exec.Cmd{
		Path:        path,
		Args:        cmd.Argv,
		Dir:         cmd.Dir,
		Env:         env,
		ExtraFiles:  cmd.Files,
		SysProcAttr: &syscall.SysProcAttr{Setpgid: true},
	}
	if cmd.Stdin != nil {
		if info, err := cmd.Stdin.Stat(); err == nil && info.Mode()&os.ModeCharDevice == 0 {
			child.Stdin = cmd.Stdin
		}
	}
	if stdout.file != nil {
		child.Stdout = stdout.file
	}
	if stderr.file != nil {
		child.Stderr = stderr.file
	}

	// Waits recorded so far belong to earlier work. They are read before the
	// start, so that one the command records first is still credited.
	credited := slotWaited(limits.WaitDir)
	began := time.Now()
	if err := child.Start(); err != nil {
		return Outcome{ExitCode: 126}, fmt.Errorf("runner: %s: %w", cmd.Argv[0], err)
	}
	out := Outcome{Started: true, Group: child.Process.Pid}
	record := ""
	if limits.Record != "" {
		record, err = writeRecord(limits.Record, out.Group)
		if err != nil {
			signalGroup(out.Group, syscall.SIGKILL)
			_ = child.Wait()
			out.ExitCode = 1
			return out, fmt.Errorf("%w: %v", ErrUnrecorded, err)
		}
	}
	done := make(chan struct{})
	go func() {
		_ = child.Wait() // the status is read from ProcessState
		close(done)
	}()

	var timer *time.Timer
	var expired <-chan time.Time
	if limits.Timeout > 0 {
		timer = time.NewTimer(limits.Timeout)
		defer timer.Stop()
		expired = timer.C
	}
	grace := limits.Grace
	if grace <= 0 {
		grace = stageGrace
	}
	for running := true; running; {
		select {
		case <-done:
			running = false
		case <-ctx.Done():
			running = false
			if !closed(done) {
				out.Canceled = true
				stopGroup(out.Group, done, grace, bounded)
			}
		case <-expired:
			if closed(done) {
				running = false
				continue
			}
			// A wait for a verification slot is not the command's own work.
			if waited := slotWaited(limits.WaitDir); waited > credited {
				timer.Reset(waited - credited)
				credited = waited
				continue
			}
			running = false
			out.TimedOut = true
			stopGroup(out.Group, done, grace, bounded)
		}
	}
	out.Elapsed = time.Since(began)
	out.ExitCode = exitStatus(child.ProcessState)
	if !bounded {
		switch {
		case out.TimedOut:
			out.ExitCode = ExitTimeout
		case out.Canceled:
			out.ExitCode = 143
		}
	}

	out.GroupAlive = groupAlive(out.Group)
	if record != "" || out.TimedOut || out.Canceled {
		for end := time.Now().Add(recordLinger); out.GroupAlive && time.Now().Before(end); {
			time.Sleep(50 * time.Millisecond)
			out.GroupAlive = groupAlive(out.Group)
		}
	}
	if record != "" && !out.GroupAlive {
		_ = os.Remove(record)
	}
	err = errors.Join(stdout.flush(), stderr.flush())
	if out.Canceled {
		err = context.Cause(ctx)
	}
	return out, err
}

func closed(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

func exitStatus(state *os.ProcessState) int {
	if state == nil {
		return 1
	}
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return state.ExitCode()
}

func signalGroup(group int, signal syscall.Signal) {
	if group > 1 {
		_ = syscall.Kill(-group, signal)
	}
}

// groupAlive reports whether any process of the group is left. What cannot be
// told counts as alive.
func groupAlive(group int) bool {
	return group > 1 && !errors.Is(syscall.Kill(-group, 0), syscall.ESRCH)
}

// stopGroup ends a process group and returns once its leader has been reaped.
// With whole, a leader that is gone does not cut the grace of the others short.
func stopGroup(group int, done <-chan struct{}, grace time.Duration, whole bool) {
	signalGroup(group, syscall.SIGTERM)
	for end := time.Now().Add(grace); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if closed(done) && (!whole || !groupAlive(group)) {
			break
		}
	}
	signalGroup(group, syscall.SIGKILL)
	<-done
}

// lookPath finds a program on the PATH of the child's environment. A relative
// PATH entry is passed over, so a checkout cannot supply a runner by accident.
func lookPath(name, dir string, env []string) (string, error) {
	if name == "" {
		return "", exec.ErrNotFound
	}
	if strings.Contains(name, "/") {
		path := name
		if !filepath.IsAbs(path) {
			var err error
			if path, err = filepath.Abs(filepath.Join(dir, name)); err != nil {
				return "", err
			}
		}
		return path, executable(path)
	}
	found := exec.ErrNotFound
	for _, entry := range filepath.SplitList(getenv(env, "PATH")) {
		if !filepath.IsAbs(entry) {
			continue
		}
		path := filepath.Join(entry, name)
		err := executable(path)
		if err == nil {
			return path, nil
		}
		if errors.Is(err, os.ErrPermission) {
			found = os.ErrPermission
		}
	}
	return "", found
}

func executable(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() || info.Mode()&0o111 == 0 {
		return os.ErrPermission
	}
	return nil
}

func lookupEnv(env []string, name string) (string, bool) {
	for _, entry := range slices.Backward(env) {
		if key, value, ok := strings.Cut(entry, "="); ok && key == name {
			return value, true
		}
	}
	return "", false
}

func getenv(env []string, name string) string {
	value, _ := lookupEnv(env, name)
	return value
}

// unsetenv returns a copy of env without the names.
func unsetenv(env []string, names ...string) []string {
	kept := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if key, _, _ := strings.Cut(entry, "="); !slices.Contains(names, key) {
			kept = append(kept, entry)
		}
	}
	return kept
}

func setenv(env []string, name, value string) []string {
	return append(unsetenv(env, name), name+"="+value)
}

// sink is where a child writes: the caller's own file, or a nameless temporary
// one that flush copies to the caller's writer.
type sink struct {
	file *os.File
	dst  io.Writer
}

func openSink(w io.Writer) (*sink, error) {
	if w == nil {
		return &sink{}, nil
	}
	if file, ok := w.(*os.File); ok {
		return &sink{file: file}, nil
	}
	file, err := os.CreateTemp("", "talos-output.*")
	if err != nil {
		return nil, err
	}
	_ = os.Remove(file.Name())
	return &sink{file: file, dst: w}, nil
}

func (s *sink) flush() error {
	if s.dst == nil {
		return nil
	}
	info, err := s.file.Stat()
	if err != nil {
		return err
	}
	// Read by position: a process left behind shares the file's offset.
	_, err = io.Copy(s.dst, io.NewSectionReader(s.file, 0, info.Size()))
	return err
}

func (s *sink) close() {
	if s.dst != nil {
		_ = s.file.Close()
	}
}

// slotWaited sums the seconds that claims have recorded in dir.
func slotWaited(dir string) time.Duration {
	if dir == "" {
		return 0
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var total int64
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		seconds, _, ok := strings.Cut(string(data), " ")
		if n, err := strconv.ParseUint(seconds, 10, 31); ok && err == nil {
			total += int64(n)
		}
	}
	return time.Duration(total) * time.Second
}

// Stage records. A stage's process group outlives a KILL of its driver, so its
// checkout gets a file <mark>.<pgid>.<time>.<driver pid> that holds the birth
// of the group's leader. Talos reads it before it reuses the checkout.

func probeRecord(mark string) error {
	probe, err := os.CreateTemp(filepath.Dir(mark), ".probe.*")
	if err != nil {
		return err
	}
	return errors.Join(probe.Close(), os.Remove(probe.Name()))
}

func writeRecord(mark string, group int) (string, error) {
	path := fmt.Sprintf("%s.%d.%d.%d", mark, group, time.Now().Unix(), os.Getpid())
	// Exclusive: nothing that is already there, a link or a FIFO, is opened.
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, err = file.WriteString(processBirth(group) + "\n")
	if err = errors.Join(err, file.Close()); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

// processBirth names one process for good: a later one with the same pid has
// another birth. The two forms are the ones that Talos v0.29.0 writes.
func processBirth(pid int) string {
	stat, statErr := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	boot, bootErr := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if statErr == nil && bootErr == nil {
		text := string(stat)
		if fields := strings.Fields(text[strings.LastIndex(text, ")")+1:]); len(fields) > 19 {
			return strings.TrimSpace(string(boot)) + "/" + fields[19]
		}
	}
	ps := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "lstart=")
	ps.Env = setenv(setenv(os.Environ(), "LC_ALL", "C"), "TZ", "UTC0")
	out, err := ps.Output()
	if err != nil {
		return ""
	}
	return strings.Join(strings.Fields(string(out)), "_")
}

// errNoCheckout is what StageMark wraps outside a Git checkout.
var errNoCheckout = errors.New("runner: not a git checkout")

// StageMark returns the path prefix of the stage records of the checkout that
// holds dir: <git common dir>/talos/runs/<key>.stage.
func StageMark(ctx context.Context, dir string) (string, error) {
	return stageMark(ctx, dir, os.Environ())
}

func stageMark(ctx context.Context, dir string, env []string) (string, error) {
	top, code := git(ctx, dir, env, "", "rev-parse", "--show-toplevel")
	if code != 0 || top == "" {
		return "", errNoCheckout
	}
	state, err := stateDir(ctx, dir, env)
	if err != nil {
		return "", err
	}
	runs := filepath.Join(state, "runs")
	if err := os.MkdirAll(runs, 0o755); err != nil {
		return "", err
	}
	sum := sha1.Sum([]byte(top))
	return filepath.Join(runs, hex.EncodeToString(sum[:])[:12]+".stage"), nil
}

// commonDir is the repository's common Git directory, shared by its worktrees.
func commonDir(ctx context.Context, dir string, env []string) (string, error) {
	common, code := git(ctx, dir, env, "", "rev-parse", "--git-common-dir")
	if code != 0 || common == "" {
		return "", errNoCheckout
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(dir, common)
	}
	common, err := filepath.Abs(common)
	if err != nil {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(common))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(common)), nil
}

func stateDir(ctx context.Context, dir string, env []string) (string, error) {
	common, err := commonDir(ctx, dir, env)
	if err != nil {
		return "", err
	}
	state := filepath.Join(common, "talos")
	return state, os.MkdirAll(state, 0o700)
}

// git runs one Git command by argument vector. It returns stdout without its
// trailing newlines, and -1 when Git did not run to an end.
func git(ctx context.Context, dir string, env []string, stdin string, args ...string) (string, int) {
	path, err := lookPath("git", dir, env)
	if err != nil {
		return "", -1
	}
	c := exec.CommandContext(ctx, path, args...)
	c.Dir = dir
	c.Env = setenv(env, "GIT_TERMINAL_PROMPT", "0")
	c.WaitDelay = time.Second
	if stdin != "" {
		c.Stdin = strings.NewReader(stdin)
	}
	out, err := c.Output()
	code := 0
	if err != nil {
		code = -1
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		}
	}
	return strings.TrimRight(string(out), "\n"), code
}

// Push proof. Worktrees share refs/remotes, so a sibling's fetch moves the refs
// that show a push. A move is this checkout's push unless its reflog proves
// that it was a fetch of work that is not this checkout's.

// A symbolic ref (origin/HEAD) moves with its target, which is listed itself.
const refFormat = "--format=%(if)%(symref)%(then)%(else)%(objectname) %(refname)%(end)"

var (
	reflogEntry = regexp.MustCompile(`^([0-9a-f]+) \S*?@\{(\d+)\} (.*)$`)
	reflogFetch = regexp.MustCompile(`^(?:fetch|pull)(?: .*)?: (?:storing (?:head|ref)|fast-forward|forced-update)$`)
)

type refSnapshot struct {
	at   int64
	refs map[string]string
}

func remoteRefs(ctx context.Context, dir string, env []string) (map[string]string, bool) {
	out, code := git(ctx, dir, env, "", "for-each-ref", refFormat, "refs/remotes")
	if code != 0 {
		return nil, false
	}
	refs := make(map[string]string)
	for _, line := range lines(out) {
		if sha, ref, ok := strings.Cut(line, " "); ok {
			refs[ref] = sha
		}
	}
	return refs, true
}

func snapshotRefs(ctx context.Context, dir string, env []string) (refSnapshot, bool) {
	at := time.Now().Unix()
	refs, ok := remoteRefs(ctx, dir, env)
	return refSnapshot{at: at, refs: refs}, ok
}

// pushed reports whether this checkout may have pushed since the snapshot. Only
// a proof that it did not makes it false.
func (s refSnapshot) pushed(ctx context.Context, dir string, env []string) bool {
	now, ok := remoteRefs(ctx, dir, env)
	if !ok {
		return true
	}
	var moved []string
	for ref, sha := range now {
		if s.refs[ref] != sha {
			moved = append(moved, ref)
		}
	}
	for ref := range s.refs {
		if _, ok := now[ref]; !ok {
			return true // a deleted ref has no reflog left
		}
	}
	if len(moved) == 0 {
		return false
	}
	branch, ok := headBranch(ctx, dir, env)
	if !ok {
		return true
	}
	for _, ref := range moved {
		if branch != "" && strings.HasSuffix(ref, "/"+branch) {
			return true
		}
		if !s.fetched(ctx, dir, env, ref, now[ref]) {
			return true
		}
	}
	// Commits made here that arrived some other way, such as a push to a URL,
	// are never a sibling's.
	var known, arrivals strings.Builder
	for _, sha := range s.refs {
		known.WriteString("^" + sha + "\n")
	}
	for _, ref := range moved {
		arrivals.WriteString(now[ref] + "\n")
	}
	here, code := git(ctx, dir, env, "", "log", "-g", "--format=%H", "HEAD", "--")
	if code != 0 || here == "" {
		return true
	}
	local, code := git(ctx, dir, env, here+"\n"+known.String(), "rev-list", "--stdin")
	if code != 0 {
		return true
	}
	arrived, code := git(ctx, dir, env, arrivals.String()+known.String(), "rev-list", "--stdin")
	if code != 0 {
		return true
	}
	mine := make(map[string]bool)
	for _, sha := range lines(local) {
		mine[sha] = true
	}
	return slices.ContainsFunc(lines(arrived), func(sha string) bool { return mine[sha] })
}

// fetched reports whether every reflog entry of ref since the snapshot is a
// fetch.
func (s refSnapshot) fetched(ctx context.Context, dir string, env []string, ref, sha string) bool {
	out, code := git(ctx, dir, env, "", "reflog", "show", "--date=unix", "--format=%H %gd %gs", ref, "--")
	entries := lines(out)
	if code != 0 || len(entries) == 0 {
		return false
	}
	parsed := make([][]string, len(entries))
	for i, entry := range entries {
		if parsed[i] = reflogEntry.FindStringSubmatch(entry); parsed[i] == nil {
			return false
		}
	}
	if parsed[0][1] != sha {
		return false
	}
	old, known := s.refs[ref]
	for _, entry := range parsed { // newest first
		at, err := strconv.ParseInt(entry[2], 10, 64)
		if err != nil {
			return false
		}
		if known && entry[1] == old && at <= s.at {
			return true
		}
		if !reflogFetch.MatchString(entry[3]) {
			return false
		}
	}
	return !known
}

// headBranch is the branch checked out in dir, "" on a detached HEAD. It is
// false when Git cannot say.
func headBranch(ctx context.Context, dir string, env []string) (string, bool) {
	name, code := git(ctx, dir, env, "", "symbolic-ref", "-q", "HEAD")
	if branch, ok := strings.CutPrefix(name, "refs/heads/"); ok && code == 0 {
		return branch, true
	}
	// Status 1 is "not a symbolic ref". A second read has to agree.
	if code == 1 {
		if full, again := git(ctx, dir, env, "", "rev-parse", "--symbolic-full-name", "HEAD"); again == 0 && full == "HEAD" {
			return "", true
		}
	}
	return "", false
}

// lines splits text on newlines and drops the empty ones.
func lines(text string) []string {
	return slices.DeleteFunc(strings.Split(text, "\n"), func(line string) bool { return line == "" })
}

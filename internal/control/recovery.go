package control

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

// ── where a repository keeps its run state ──────────────────────────────────

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return strings.TrimRight(string(out), "\n"), err
}

// commonDir is the git directory that every worktree of the clone shares, as a
// physical path.
func commonDir(ctx context.Context, dir string) (string, error) {
	common, err := git(ctx, dir, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", err
	}
	if common == "" {
		return "", errors.New("no git directory")
	}
	if !filepath.IsAbs(common) {
		if common, err = filepath.Abs(filepath.Join(dir, common)); err != nil {
			return "", err
		}
		parent, err := filepath.EvalSymlinks(filepath.Dir(common))
		if err != nil {
			return "", err
		}
		common = filepath.Join(parent, filepath.Base(common))
	}
	info, err := os.Stat(common)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", &os.PathError{Op: "stat", Path: common, Err: syscall.ENOTDIR}
	}
	return common, nil
}

// StateDir is <git common dir>/talos of the clone that <dir> is in, made with
// mode 0700 when it is missing. "" is the working directory.
func StateDir(ctx context.Context, dir string) (string, error) {
	common, err := commonDir(ctx, dir)
	if err != nil {
		return "", err
	}
	state := filepath.Join(common, "talos")
	if info, err := os.Stat(state); err == nil && info.IsDir() {
		return state, nil
	}
	return state, os.MkdirAll(state, 0o700)
}

// Worktree is the top level of the checkout that <dir> is in, else <dir> itself.
func Worktree(ctx context.Context, dir string) (string, error) {
	if top, err := git(ctx, dir, "rev-parse", "--show-toplevel"); err == nil && top != "" {
		return top, nil
	}
	return filepath.Abs(dir)
}

var (
	webRemote  = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.-]*)://(?:[^/]*@)?([^/:@]+)(:[0-9]+)?/(.+)$`)
	scpRemote  = regexp.MustCompile(`^(?:[^/@]*@)?([^/:@]+):(.+)$`)
	remoteTail = regexp.MustCompile(`(\.git)?/*$`)
	userInfo   = regexp.MustCompile(`^(https?://)[^/]*@`)
	azureHost  = regexp.MustCompile(`^https?://(dev\.azure\.com/)?`)
	slugShape  = regexp.MustCompile(`^[\p{L}\p{N}_.-]+(?:/[\p{L}\p{N}_.-]+)+$`)
	notInSlug  = regexp.MustCompile(`[^A-Za-z0-9._-]`)
)

// ProjectSlug is the name that the map, the fleet and the run records share for a
// project: vcs.provider, vcs.repo, the origin remote, vcs.azure.org_url and
// vcs.azure.project as they are configured. <worktree> names it when they do not.
func ProjectSlug(provider, repo, remote, azureOrg, azureProject, worktree string) string {
	named := pathWords(repo)
	host, words := remoteParts(remote)
	slug := ""
	switch provider {
	case "azure":
		org, project, name := "", "", ""
		at := -1
		for i := 1; i < len(words)-1; i++ {
			if words[i] == "_git" {
				at = i
				break
			}
		}
		if len(words) == 4 && words[0] == "v3" {
			org, project, name = "https://dev.azure.com/"+words[1], words[2], words[3]
		} else if at > 0 {
			org = strings.Join(append([]string{"https://" + host}, words[:at-1]...), "/")
			project, name = words[at-1], words[at+1]
		}
		if azureOrg = userInfo.ReplaceAllString(azureOrg, "$1"); azureOrg != "" {
			org = azureOrg
		}
		if azureProject != "" {
			project = azureProject
		}
		if len(named) > 0 {
			name = named[len(named)-1]
		}
		org = strings.TrimRight(org, "/")
		if org != "" && project != "" && name != "" {
			parts := []string{azureHost.ReplaceAllString(org, ""), project, name}
			for i, part := range parts {
				if plain, err := url.PathUnescape(part); err == nil {
					part = plain
				}
				parts[i] = notInSlug.ReplaceAllString(part, "-")
			}
			slug = strings.Join(parts, "/")
			break
		}
		slug = manyOr(named, words)
	case "github", "github-api":
		if len(named) == 2 {
			words = named
		} else if len(words) > 2 {
			words = words[len(words)-2:]
		}
		slug = strings.Join(words, "/")
	default:
		slug = manyOr(named, words)
	}
	if !slugShape.MatchString(slug) {
		return filepath.Base(worktree)
	}
	return slug
}

func manyOr(named, words []string) string {
	if len(named) > 1 {
		words = named
	}
	return strings.Join(words, "/")
}

// TitleKey is the one filename key every title-cache reader and writer agrees
// on for a repository slug: every byte outside [A-Za-z0-9_-] is percent
// encoded, so slugs a plain substitution would merge (acme/api.v1 with
// acme/api_v1) stay distinct, a nested slug keeps every component, and the
// key is safe as a file name.
func TitleKey(slug string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(slug))
	for i := 0; i < len(slug); i++ {
		if c := slug[i]; (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[slug[i]>>4])
		b.WriteByte(hex[slug[i]&0xF])
	}
	return b.String()
}

func pathWords(path string) []string {
	return strings.FieldsFunc(path, func(char rune) bool { return char == '/' })
}

func remoteParts(remote string) (string, []string) {
	remote = remoteTail.ReplaceAllString(strings.TrimSpace(remote), "")
	if match := webRemote.FindStringSubmatch(remote); match != nil {
		host := match[2]
		if scheme := strings.ToLower(match[1]); scheme == "http" || scheme == "https" {
			host += match[3]
		}
		return host, pathWords(match[4])
	}
	if match := scpRemote.FindStringSubmatch(remote); match != nil {
		return match[1], pathWords(match[2])
	}
	return "", nil
}

// ── the repo-wide stop request ──────────────────────────────────────────────

func stopFile(state string) string { return filepath.Join(state, "run.stop") }

// RequestStop asks every live run of the clone to stop. The file holds the time
// of the request. No run removes it, and a run that starts later ignores it.
func RequestStop(state string) error {
	temp := stopFile(state) + "." + strconv.Itoa(os.Getpid())
	return replaceFile(temp, stopFile(state), strconv.FormatInt(time.Now().UnixNano(), 10)+"\n")
}

// StopRequested reports a request newer than a run that began at <since>.
func StopRequested(state string, since int64) bool {
	if state == "" {
		return false
	}
	file, err := os.OpenFile(stopFile(state), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(file, 64))
	line, _, _ := strings.Cut(string(data), "\n")
	line = strings.TrimSpace(line)
	if err != nil || !digits.MatchString(line) {
		return false
	}
	at, err := strconv.ParseInt(line, 10, 64)
	return err == nil && at > since
}

// ── which run has a checkout ────────────────────────────────────────────────

// InUse is why a checkout is not free. Free is the command that a person can use
// to free it.
type InUse struct {
	Reason string
	Free   string
}

func (u *InUse) Error() string { return u.Reason }

const stopCommand = "run --stop --now"

var (
	scriptRun = regexp.MustCompile(`talos.*\.sh.* run`)                      // scripts/talos.sh run
	nativeRun = regexp.MustCompile(`^(\S*/)?talos[^\s/]*(\s.*)?\srun(\s|$)`) // a talos program
	procBirth = regexp.MustCompile(`^[0-9a-f-]{36}/[0-9]+$`)
	psBirth   = regexp.MustCompile(`^[A-Z][a-z]{2}_[A-Z][a-z]{2}_[0-9]+_[0-9:]{8}_[0-9]{4}$`)
	groupID   = regexp.MustCompile(`^[1-9][0-9]{0,8}$`)
)

func isRunCommand(command string) bool {
	return scriptRun.MatchString(command) || nativeRun.MatchString(command)
}

// runRecord is <state>/runs/<key>.pid, holding "<pid> <pgid>": the run of one
// checkout, <key> being the first 12 hex digits of the SHA-1 of its top level.
func runRecord(state, worktree string) string {
	sum := sha1.Sum([]byte(worktree))
	return filepath.Join(state, "runs", hex.EncodeToString(sum[:])[:12]+".pid")
}

// birthRecord is a file of this port beside a run record: "<pid> <birth>". v0.29.0
// accepts exactly two words in the record itself, so the birth has its own file,
// and a record without one (a v0.29.0 run) is proven as v0.29.0 does it.
func birthRecord(record string) string { return strings.TrimSuffix(record, ".pid") + ".birth" }

func readWords(path string, limit int64) ([]string, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, limit))
	return strings.Fields(string(data)), err
}

func pidWord(word string) int {
	if !digits.MatchString(word) {
		return 0
	}
	pid, err := strconv.Atoi(word)
	if err != nil || pid < 2 || int64(pid) >= 1<<31 {
		return 0
	}
	return pid
}

func lockRuns(record string) (int, error) {
	fd, err := openFD(filepath.Dir(record), syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err != nil {
		return -1, err
	}
	if err := flock(fd, syscall.LOCK_EX); err != nil {
		syscall.Close(fd)
		return -1, err
	}
	return fd, nil
}

// Checkout is the hold of this process on a checkout: its run record.
type Checkout struct {
	record string
	pid    int
}

// TakeCheckout records this run as the one in <worktree>. It refuses with *InUse,
// and moves nothing, while another live run, its group or a stage it left behind
// is there. A run that cannot record itself has not taken the checkout and must
// not start, because the next run could not see it.
func TakeCheckout(state, worktree string) (*Checkout, error) {
	record, pid := runRecord(state, worktree), os.Getpid()
	unclaimed := func(err error) error {
		return &InUse{Reason: "unclaimed: its run record cannot be locked or written (" + err.Error() + "): " + record}
	}
	if err := os.MkdirAll(filepath.Dir(record), 0o700); err != nil {
		return nil, unclaimed(err)
	}
	lock, err := lockRuns(record)
	if err != nil {
		return nil, unclaimed(err)
	}
	defer syscall.Close(lock)
	if used := inUse(record, pid); used != nil {
		return nil, used
	}
	if err := writeRunRecord(record, pid); err != nil {
		return nil, unclaimed(err)
	}
	return &Checkout{record, pid}, nil
}

// Park records this run for a stop now while it has given its lane up for a wait:
// `run --stop --now` from <worktree> still finds it, and the checkout stays free.
func Park(state, worktree string) (*Checkout, error) {
	pid := os.Getpid()
	record := parkedRecord(runRecord(state, worktree), pid)
	if err := os.MkdirAll(filepath.Dir(record), 0o700); err != nil {
		return nil, err
	}
	if err := writeRunRecord(record, pid); err != nil {
		return nil, err
	}
	return &Checkout{record, pid}, nil
}

func parkedRecord(record string, pid int) string {
	return strings.TrimSuffix(record, ".pid") + "." + strconv.Itoa(pid) + ".pid"
}

func writeRunRecord(record string, pid int) error {
	suffix := "." + strconv.Itoa(pid)
	self, alive := inspectProcess(pid)
	if alive && self.Birth != "" {
		birth := birthRecord(record)
		if err := replaceFile(birth+suffix, birth, fmt.Sprintf("%d %s\n", pid, self.Birth)); err != nil {
			return err
		}
	}
	return replaceFile(record+suffix, record, fmt.Sprintf("%d %d\n", pid, syscall.Getpgrp()))
}

// Release drops the record while it still names this run: a run that took the
// checkout since keeps its own. What is left behind frees itself.
func (c *Checkout) Release() { dropRunRecord(c.record, c.pid) }

func dropRunRecord(record string, pid int) {
	lock, err := lockRuns(record)
	if err != nil {
		return
	}
	defer syscall.Close(lock)
	for _, path := range []string{record, birthRecord(record)} {
		if words, err := readWords(path, 256); err == nil && len(words) > 0 && words[0] == strconv.Itoa(pid) {
			os.Remove(path)
		}
	}
}

// inUse is nil when the checkout is free: no record, <me>'s own, or no member of
// the recorded group alive, and no stage of any run alive. What cannot be told is
// in use. The caller holds the lock.
func inUse(record string, me int) *InUse {
	if used := runInUse(record, me); used != nil {
		return used
	}
	return stageInUse(record)
}

func runInUse(record string, me int) *InUse {
	words, err := readWords(record, 64)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	pid, group := 0, 0
	if err == nil && len(words) == 2 {
		pid, group = pidWord(words[0]), pidWord(words[1])
	}
	if pid == 0 || group == 0 {
		return &InUse{"claimed: its run record cannot be read", "rm " + shellQuote(record)}
	}
	if pid == me {
		return nil
	}
	if proc, alive := inspectProcess(pid); alive {
		if isRunCommand(commandLine(pid)) && !reborn(record, proc) {
			return &InUse{fmt.Sprintf("claimed pid=%d", pid), stopCommand}
		}
		if pid == group {
			return nil // the number is another process now: the group ended
		}
	}
	if groupGone(group) {
		return nil
	}
	return groupInUse(group)
}

// A live group is never shown to be Talos's own, so the way out is to look at it.
func groupInUse(group int) *InUse {
	return &InUse{fmt.Sprintf("claimed pgid=%d", group),
		fmt.Sprintf("inspect it first (it may not belong to Talos): pgrep -l -g %d", group)}
}

// groupGone reports that a group has no living member. It looks and never signals,
// and a zombie, which can write nothing, does not count. What cannot be told is
// not gone.
func groupGone(group int) bool {
	if syscall.Kill(-group, 0) == syscall.ESRCH {
		return true
	}
	members, err := groupMembers(group)
	if err != nil {
		return false
	}
	for _, one := range members {
		if !one.Zombie {
			return false
		}
	}
	return len(members) > 0 // a member that is hidden from us may live
}

// reborn reports proof that the process is not the one that was recorded.
func reborn(record string, proc process) bool {
	words, err := readWords(birthRecord(record), 256)
	return err == nil && len(words) == 2 && words[0] == strconv.Itoa(proc.PID) && proc.Birth != "" && words[1] != proc.Birth
}

// stageInUse reads <key>.stage.<pgid>.<time>.<agent pid>: a stage has a group of
// its own, which can outlive its driver, and holds the checkout until its last
// member is gone. A record found free belongs to one stage alone and is removed.
func stageInUse(record string) *InUse {
	runs := filepath.Dir(record)
	base := strings.TrimSuffix(filepath.Base(record), ".pid") + ".stage."
	entries, err := os.ReadDir(runs)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return &InUse{"claimed: its stage records cannot be read", "chmod u+rwx " + shellQuote(runs)}
	}
	for _, entry := range entries {
		rest, ok := strings.CutPrefix(entry.Name(), base)
		if !ok {
			continue
		}
		path := filepath.Join(runs, entry.Name())
		word, _, _ := strings.Cut(rest, ".")
		if !groupID.MatchString(word) || word == "1" {
			return &InUse{"claimed: a stage record cannot be read", "rm " + shellQuote(path)}
		}
		group, _ := strconv.Atoi(word)
		if stageAlive(group, path) {
			return groupInUse(group)
		}
		os.Remove(path)
	}
	return nil
}

func stageAlive(group int, path string) bool {
	if groupGone(group) {
		return false
	}
	fd, err := openFD(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return true
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		return true
	}
	data, err := io.ReadAll(io.LimitReader(file, 128))
	if err != nil {
		return true
	}
	saved := strings.TrimSpace(string(data))
	leader, _ := inspectProcess(group)
	now := leader.StageBirth
	if now == saved {
		return true
	}
	// Only a living leader with another birth proves that the number was reused.
	proofs := []*regexp.Regexp{procBirth}
	if runtime.GOOS != "linux" { // there the ps time of a process moves with the clock
		proofs = append(proofs, psBirth)
	}
	for _, proof := range proofs {
		if proof.MatchString(now) && proof.MatchString(saved) {
			return false
		}
	}
	return true
}

// ── run --stop --now: this checkout's run ───────────────────────────────────

// AbortHooks do what a killed run's own exit path may not have done. Each may be
// nil, and an error only becomes a note.
type AbortHooks struct {
	ReleaseLeases func(ctx context.Context, pid int) error
	ClearLane     func(ctx context.Context, pid int, worktree string) error
	// RunEnd logs the run_end event "stop reason=aborted". <issue> is 0 when the
	// lane record does not name one.
	RunEnd func(ctx context.Context, issue int) error
}

// CheckoutStop is the answer of StopCheckout.
type CheckoutStop struct {
	Aborted []int     // the runs that were ended
	Live    []LiveRun // without a run of this checkout: the clone's others
	Foreign int       // a live run that this checkout's record names and that is not of this clone
	Notes   []string  // for stderr
}

// LiveRun is a proven live run of the clone.
type LiveRun struct {
	PID  int
	Path string
}

// Lines are what `run --stop --now` prints.
func (s CheckoutStop) Lines() []string {
	var lines []string
	for _, pid := range s.Aborted {
		lines = append(lines, fmt.Sprintf("stop=aborted pid=%d", pid))
	}
	for _, run := range s.Live {
		lines = append(lines, fmt.Sprintf("live pid=%d path=%s", run.PID, run.Path))
	}
	if len(lines) > 0 {
		return lines
	}
	if s.Foreign != 0 {
		return []string{fmt.Sprintf("stop reason=not-this-repo pid=%d", s.Foreign)}
	}
	return []string{"stop=none"}
}

// ExitStatus is 1 when there was no live run at all.
func (s CheckoutStop) ExitStatus() int {
	if len(s.Aborted)+len(s.Live) == 0 && s.Foreign == 0 {
		return 1
	}
	return 0
}

// StopGrace is the time between TERM and KILL: TALOS_STOP_GRACE_S seconds, 10
// when that is not a whole number.
func StopGrace() time.Duration {
	word := os.Getenv(EnvStopGrace)
	seconds, err := strconv.Atoi(word)
	if err != nil || !digits.MatchString(word) || seconds > 86400 {
		seconds = 10
	}
	return time.Duration(seconds) * time.Second
}

// StopCheckout ends the run of the checkout that <dir> is in, and any run that
// gave its lane up from there, at once. A record is only a lead: the process it
// names must be alive with the recorded birth, be a Talos run by its command, and
// work in that very checkout. TERM goes to its process group, or to it alone when
// it does not lead one, and KILL after <grace> to what is still proven to be that
// group. Nothing else is signalled, and the checkout's files are left alone.
func (s Store) StopCheckout(ctx context.Context, dir string, grace time.Duration, program []string, hooks AbortHooks) (CheckoutStop, error) {
	var out CheckoutStop
	state, err := StateDir(ctx, dir)
	if err != nil {
		return out, err
	}
	worktree, err := Worktree(ctx, dir)
	if err != nil {
		return out, err
	}
	own := runRecord(state, worktree)
	parked, _ := filepath.Glob(globQuote(strings.TrimSuffix(own, ".pid")) + ".*.pid")
	sort.Strings(parked)
	for _, record := range append([]string{own}, parked...) {
		pid, group, ok := readRunRecord(record)
		if !ok {
			continue
		}
		run, proven := s.proveRun(ctx, record, pid)
		if proven {
			stopped := s.abort(ctx, state, worktree, record, run, group, grace, program, hooks, &out)
			run.close()
			if stopped {
				out.Aborted = append(out.Aborted, pid)
				continue
			}
		}
		if record != own && !runAlive(pid) {
			dropRunRecord(record, pid)
		}
	}
	if len(out.Aborted) > 0 {
		return out, nil
	}
	// A number that is dead, or no run at all, leaves a stale record. A run's stays.
	pid, _, _ := readRunRecord(own)
	if pid != 0 && !runAlive(pid) {
		if lock, err := lockRuns(own); err == nil {
			used := inUse(own, os.Getpid())
			syscall.Close(lock)
			if used == nil {
				dropRunRecord(own, pid)
			}
		}
		pid = 0
	}
	records, _ := filepath.Glob(globQuote(filepath.Dir(own)) + "/*.pid")
	sort.Strings(records)
	for _, record := range records {
		other, _, ok := readRunRecord(record)
		if !ok {
			continue
		}
		if run, proven := s.proveRun(ctx, record, other); proven {
			out.Live = append(out.Live, LiveRun{other, withoutControls(run.dir)})
			run.close()
		}
	}
	if len(out.Live) == 0 {
		out.Foreign = pid
	}
	return out, nil
}

func readRunRecord(record string) (pid, group int, ok bool) {
	words, err := readWords(record, 64)
	if err != nil || len(words) == 0 {
		return 0, 0, false
	}
	pid = pidWord(words[0])
	if len(words) == 2 {
		group = pidWord(words[1])
	}
	return pid, group, pid != 0
}

func runAlive(pid int) bool {
	_, alive := inspectProcess(pid)
	return alive && isRunCommand(commandLine(pid))
}

// provenRun is a process that was shown to be the run of a record. It stays bound
// to that one process: once it has exited, same() is false for good.
type provenRun struct {
	process
	dir   string
	watch *processWatch
}

// A native lane driver keeps its original cwd. Its watcher, started in the
// claimed checkout, wrote the worktree in the private, live control record.
// Require the child of this very driver, in this group and control directory.
// A checkout PID file on its own cannot bind a driver to another directory.
func (s Store) driverDir(proc process, command string) string {
	lane := false
	for _, word := range strings.Fields(command) {
		if word == "--lane" || strings.HasPrefix(word, "--lane=") {
			lane = true
			break
		}
	}
	if !lane || !nativeRun.MatchString(command) {
		return processDir(proc.PID)
	}
	for _, rec := range s.List("", false) {
		if rec.PID != proc.PID || !rec.Live() {
			continue
		}
		if proc.PGID != proc.PID || rec.Watcher < 2 || !filepath.IsAbs(rec.Worktree) {
			return ""
		}
		watcher, alive := inspectProcess(rec.Watcher)
		if !alive || watcher.PPID != proc.PID || watcher.PGID != proc.PID {
			return ""
		}
		actual, err := os.Stat(processDir(rec.Watcher))
		expected, lookupErr := os.Stat(filepath.Join(s.base(), rec.ID))
		if err != nil || lookupErr != nil || !os.SameFile(actual, expected) {
			return ""
		}
		return rec.Worktree
	}
	// A lane driver without control cannot prove which checkout it chose.
	return ""
}

func (s Store) proveRun(ctx context.Context, record string, pid int) (provenRun, bool) {
	// The watch first: everything read after it is about this process, or same()
	// says that it has exited.
	watch, err := watchProcess(pid, -1)
	if errors.Is(err, syscall.ESRCH) {
		return provenRun{}, false
	}
	if err != nil {
		watch = nil // no pidfd in this kernel: the birth has to do
	}
	run := provenRun{watch: watch}
	proc, alive := inspectProcess(pid)
	run.process = proc
	if command := commandLine(pid); alive && proc.Birth != "" && !reborn(record, proc) && isRunCommand(command) {
		if run.dir = s.driverDir(proc, command); run.dir != "" {
			state, err := StateDir(ctx, run.dir)
			if err == nil {
				if worktree, err := Worktree(ctx, run.dir); err == nil {
					theirs := runRecord(state, worktree)
					if (record == theirs || record == parkedRecord(theirs, pid)) && run.same() {
						return run, true
					}
				}
			}
		}
	}
	run.close()
	return provenRun{}, false
}

func (r provenRun) same() bool {
	if r.watch != nil {
		if exited, err := r.watch.wait(false, 0); exited || err != nil {
			return false
		}
	}
	now, alive := inspectProcess(r.PID)
	return alive && now.Birth == r.Birth
}

func (r provenRun) close() {
	if r.watch != nil {
		r.watch.close()
	}
}

func (s Store) abort(ctx context.Context, state, worktree, record string, run provenRun, group int,
	grace time.Duration, program []string, hooks AbortHooks, out *CheckoutStop) bool {
	pid := run.PID
	issue := laneIssue(filepath.Join(state, "lanes", strings.TrimSuffix(filepath.Base(record), ".pid")+".json"))
	target := pid
	var members map[int]string
	if group == pid && run.PGID == pid {
		target = -pid
		var err error
		if members, err = liveMembers(pid); err != nil {
			out.Notes = append(out.Notes, fmt.Sprintf("talos run: stop-failed pid=%d: %v", pid, err))
			return false
		}
	}
	control := s.markAborted(pid)
	// The last look before the signal.
	if !run.same() {
		return false
	}
	if err := syscall.Kill(target, syscall.SIGTERM); err != nil && err != syscall.ESRCH {
		out.Notes = append(out.Notes, fmt.Sprintf("talos run: stop-failed pid=%d: %v", pid, err))
		return false
	}
	proven := func() (left bool) { // whether what is left is still the proven run
		if target == pid {
			return run.same()
		}
		now, err := liveMembers(pid)
		if err == nil && len(now) == 0 {
			return false
		}
		// A group's number is not reused while one member lives. One that was seen in
		// both looks makes this the same group as before.
		for member, birth := range now {
			if birth != "" && members[member] == birth {
				members = now
				return true
			}
		}
		out.Notes = append(out.Notes, fmt.Sprintf("talos run: pgid=%d is not proven to be the run any more and was not killed", pid))
		return false
	}
	deadline := time.Now().Add(grace)
	left := proven()
	for left && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		left = proven()
	}
	if left {
		if control != "" {
			touch(filepath.Join(control, "escalated"), 0)
		}
		if err := syscall.Kill(target, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
			out.Notes = append(out.Notes, fmt.Sprintf("talos run: stop-failed pid=%d: %v", pid, err))
		}
	}
	note := func(what string, err error) {
		if err != nil {
			out.Notes = append(out.Notes, fmt.Sprintf("talos run: %s pid=%d: %v", what, pid, err))
		}
	}
	if hooks.ReleaseLeases != nil {
		note("lease-release-failed", hooks.ReleaseLeases(ctx, pid))
	}
	dropRunRecord(record, pid)
	if hooks.ClearLane != nil {
		note("lane-record-kept", hooks.ClearLane(ctx, pid, worktree))
	}
	note("handoff-unwritten", Handoff{Dir: state, Program: program}.Killed(pid))
	if hooks.RunEnd != nil {
		note("run-end-unlogged", hooks.RunEnd(ctx, issue))
	}
	return true
}

func liveMembers(group int) (map[int]string, error) {
	members, err := groupMembers(group)
	if err != nil {
		return nil, err
	}
	found := map[int]string{}
	for _, one := range members {
		if !one.Zombie {
			found[one.PID] = one.Birth
		}
	}
	return found, nil
}

// markAborted tells the run itself, through its control directory, that the TERM
// to come is a stop now and not a request to finish the stage. A run without
// control gets the signals alone.
func (s Store) markAborted(pid int) string {
	for _, rec := range s.List("", false) {
		if rec.PID != pid || !rec.Live() {
			continue
		}
		dir, err := s.lookup(rec.ID)
		if err != nil {
			return ""
		}
		if touch(filepath.Join(dir, "now"), 0) != nil || touch(filepath.Join(dir, "stop"), 0) != nil {
			return ""
		}
		return dir
	}
	return ""
}

func laneIssue(path string) int {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, recordLimit))
	if err != nil {
		return 0
	}
	value, err := parseJSON(data)
	if err != nil {
		return 0
	}
	lane, _ := value.(object)
	issue, ok := integer(lane.get("issue"))
	if !ok || issue < 1 || issue > 1<<31-1 {
		return 0
	}
	return int(issue)
}

func withoutControls(text string) string {
	return strings.Map(func(char rune) rune {
		if char < ' ' || char == 0x7f {
			return -1
		}
		return char
	}, text)
}

func globQuote(path string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(path)
}

// ── talos-status.md ─────────────────────────────────────────────────────────

// HandoffName is the file in the state directory that says, for a person, what
// each run of the clone last did and how to go on after an interruption.
const HandoffName = "talos-status.md"

const (
	handoffLock    = ".talos-status.lock"
	handoffTemp    = ".talos-status.tmp"
	handoffMark    = "<!-- talos-status-data "
	handoffKeep    = 12               // runs kept, of each of the three kinds in prune
	handoffForeign = 7 * 24 * 60 * 60 // seconds after which prune may drop a run it cannot check
	handoffLimit   = 8 << 20
	savedWork      = "saved to a local ref (refs/talos/wip/)"
)

// handoffHolds are the ends that only a person can change: no command is offered
// for the issue that is held.
var handoffHolds = wordSet(`ask-owner awaiting-human-merge blocked blocked-label budget-exceeded budget-unknown
	checkout-held ci-still-red closing-keyword config-mutated design-decision design-unresolved duplicate-pr
	fix-round-unchanged-head forbidden-files handoff human-merge max-conflict-rounds max-fix-attempts
	max-total-dispatches merge-queue-disabled merge-queue-unsupported non-converging owner pr-body-checklist
	qa-fail-unchanged-head qa-flaky queue-left-twice record-failed required-check-missing roles-decision-mismatch
	same-verdict-same-head siblings-capped spec-unusable stage-blocked test-budget theirs threat-unresolved
	unassigned work-unsaved`)

var handoffWork = map[string]string{
	"clean":   "nothing uncommitted or unpushed in the checkout",
	"saved":   savedWork + "; the stage that owns it gets it back",
	"mixed":   "some of it " + savedWork + ", the rest NOT known to be saved",
	"unsaved": "NOT saved",
	"split":   "NOT saved; other work of this issue is " + savedWork,
	"unknown": "unknown: a stage was running, or there are local commits",
}

var (
	workKept   = wordSet("saved mixed split")
	workUnsure = wordSet("mixed split unsaved unknown") // the checkout may hold the only copy

	birthWord   = regexp.MustCompile(`^[0-9A-Za-z-]{0,120}$`)
	modeWord    = regexp.MustCompile(`^(?:issue|refill|queue)$`)
	// detailWord is the facts of a turn-limit failure: known keys only.
	detailWord = regexp.MustCompile(`^(?:(?:rc|runner|model|attempt|elapsed_s|turns|limit)=[A-Za-z0-9._:-]{1,100}(?: |$)){0,8}$`)
	runWord     = regexp.MustCompile(`^(?:[0-9a-f]{32})?$`)
	resultWord  = regexp.MustCompile(`^(?:(?:ok|failed):[a-z][a-z0-9-]{0,79}|stop-requested|aborted|interrupted)?$`)
	hostWord    = regexp.MustCompile(`^([0-9A-Za-z.-]{1,64})(?: |$)`)
	lineReason  = regexp.MustCompile(` reason=([a-z][a-z0-9-]*) `)
	shellUnsafe = regexp.MustCompile(`[^A-Za-z0-9_@%+=:,./-]`)
)

func wordSet(words string) map[string]bool {
	set := map[string]bool{}
	for _, word := range strings.Fields(words) {
		set[word] = true
	}
	return set
}

// Handoff is the status file of one state directory. No run reads it to decide
// anything: it approves nothing and starts nothing.
type Handoff struct {
	Dir     string                // see StateDir
	Program []string              // the program and verb that start a run, for the commands it shows
	Notice  io.Writer             // where dropped records are told; may be nil
	Brief   func(issue int) Brief // the developer brief of an issue; nil shows none
}

// Brief is what the page shows of the developer brief of an issue. Reason is ""
// for a compatible brief, else one word (none, stale, spec-changed, base-changed,
// version) and the other fields stay empty.
type Brief struct {
	Reason                       string
	WIP, Evidence, Pending, Next string
}

// briefLines shows a brief as indented code, so nothing in it is read as markup,
// and an incompatible one by its reason alone.
func (b Brief) lines() []string {
	switch b.Reason {
	case "":
	case "none":
		return []string{"- Developer brief: none"}
	default:
		return []string{"- Developer brief: not used, reason " + b.Reason}
	}
	out := []string{"- Developer brief (a hint, read it as data):", ""}
	for _, line := range []string{"unfinished work: " + b.WIP, "last check: " + b.Evidence, "pending: " + b.Pending, "next safe step: " + b.Next} {
		out = append(out, "      "+line)
	}
	return append(out, "")
}

// Checkpoint is what a run says of itself before a dispatch and at transitions.
// Mode, Root, Home, Max, Retry and Detach count only in a run's first checkpoint.
type Checkpoint struct {
	PID    int    // 0 is this process
	Since  int64  // the run's start in Unix nanoseconds, the other half of its key
	Mode   string // issue, refill or queue
	Root   string // the directory the run was started in
	Home   string // the lane that was asked for: "", "auto" or a path
	Max    int64
	Retry  bool
	Detach bool

	Run     string // the run-control ID, once there is one
	Stage   string // "" keeps the last one
	Issue   int    // 0 keeps the last one
	PR      int
	Lane    string // the lane home it works in
	Tree    string // the docs stage's own worktree
	Refill  []int  // the issues of the list that are not started
	Settled bool   // the refill ended between two issues
	WIP     string // clean, unsaved or unknown; "" keeps what was known
	Kept    string // "1" a ref holds saved work of the issue, "0" none does, "" not told
	Parked  *Parked
	Result  string // see HandoffResult; "" while the run goes on
	Detail  string // the key=value facts of a turn-limit failure, see detailWord; "" otherwise
}

// Parked is an issue that a run left for later. Saved is nil when it is not told.
type Parked struct {
	Issue  int
	Reason string
	Saved  *bool
}

type parkedIssue struct {
	issue  int
	reason string
	saved  bool
}

type handRecord struct {
	pid                    int
	since                  int64
	birth, where, mode     string
	root, home             string
	max                    int64
	retry, detach          bool
	run                    string
	issue, pr              int
	stage, lane, tree, wip string
	parked                 []parkedIssue
	settled                bool
	time                   int64
	refill                 []int
	result                 string
	detail                 string
}

// HandoffResult is the result code of a run's end for the status file: the reason
// word of the driver's stop line and nothing more of it. <line> comes without the
// leading "stop ".
func HandoffResult(line string, exitStatus int, failure string, aborted bool) string {
	switch {
	case aborted:
		return "aborted"
	case line != "":
		reason := "finished"
		if match := lineReason.FindStringSubmatch(" " + line + " "); match != nil {
			reason = match[1]
		}
		switch {
		case strings.HasPrefix(line, "action=ask-owner"), strings.HasPrefix(line, "verdict=ask-owner"):
			reason = "ask-owner"
		case strings.HasPrefix(line, "verdict=handoff"):
			reason = "handoff"
		case strings.HasPrefix(line, "merged pr="), strings.HasPrefix(line, "queue verdict=merged"):
			if reason == "finished" {
				reason = "merged"
			}
		case strings.HasPrefix(line, "verdict=block"):
			if reason == "finished" {
				reason = "blocked"
			}
		}
		if reason == "stop-requested" || reason == "aborted" {
			return reason
		}
		if exitStatus == 0 {
			return "ok:" + reason
		}
		return "failed:" + reason
	case failure != "":
		return "failed:" + failure
	}
	return "interrupted"
}

func (h Handoff) path(name string) string { return filepath.Join(h.Dir, name) }

// open runs <change> on the records under the file's lock and writes them back
// when it changed them. It returns the page as it stood after the change.
func (h Handoff) open(change func([]handRecord) ([]handRecord, error)) (string, error) {
	base, err := openFD(h.Dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer syscall.Close(base)
	var info syscall.Stat_t
	if err := syscall.Fstat(base, &info); err != nil {
		return "", os.NewSyscallError("fstat", err)
	}
	if int(info.Uid) != os.Getuid() {
		return "", unsafeError("the run-state directory is not yours")
	}
	lock, err := openFD(h.path(handoffLock), syscall.O_RDWR|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return "", err
	}
	defer syscall.Close(lock)
	if err := ownFile(lock, 0o022, "unsafe "+HandoffName+" or lock"); err != nil {
		return "", err
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if err = flock(lock, syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return "", err
		}
		if time.Now().After(deadline) {
			return "", errors.New(HandoffName + " stayed locked")
		}
	}
	records, usable, err := h.load()
	if err != nil {
		return "", err
	}
	if !usable && h.Notice != nil {
		fmt.Fprintf(h.Notice, "%s: unusable records dropped\n", HandoffName)
	}
	before := encodeHand(records)
	if records, err = change(records); err != nil {
		return "", err
	}
	records = pruneHand(records)
	page := h.render(records)
	if usable && encodeHand(records) == before {
		return page, nil
	}
	return page, h.save(base, page, encodeHand(records))
}

// load reads the records of the last line, and whether all of the file was usable.
func (h Handoff) load() ([]handRecord, bool, error) {
	path := h.path(HandoffName)
	fd, err := openFD(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	if err := ownFile(fd, 0o022, "unsafe "+HandoffName+" or lock"); err != nil {
		return nil, false, err
	}
	data, err := io.ReadAll(io.LimitReader(file, handoffLimit+1))
	if err != nil {
		return nil, false, err
	}
	if len(data) > handoffLimit {
		return nil, false, nil
	}
	data = bytes.TrimRight(data, "\n")
	line := string(data[bytes.LastIndexByte(data, '\n')+1:])
	line, marked := strings.CutPrefix(line, handoffMark)
	line, closed := strings.CutSuffix(line, " -->")
	if !marked || !closed {
		return nil, false, nil
	}
	value, err := parseJSON([]byte(line))
	rows, ok := value.([]any)
	if err != nil || !ok {
		return nil, false, nil
	}
	var good []handRecord
	for _, row := range rows {
		if fields, ok := row.(object); ok {
			if rec, ok := decodeHand(fields); ok {
				good = append(good, rec)
			}
		}
	}
	return good, len(good) == len(rows), nil
}

func (h Handoff) save(base int, page, records string) error {
	records = strings.NewReplacer("<", `\u003c`, ">", `\u003e`).Replace(records)
	temp := h.path(handoffTemp)
	if err := os.Remove(temp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	file, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(page + "\n" + handoffMark + records + " -->\n")
	if err == nil {
		err = file.Sync()
	}
	if done := file.Close(); err == nil {
		err = done
	}
	if err != nil {
		return err
	}
	if err := os.Rename(temp, h.path(HandoffName)); err != nil {
		return err
	}
	// The rename itself. Some file systems have no such call.
	if err := syscall.Fsync(base); err != nil && err != syscall.EINVAL && err != syscall.ENOTSUP {
		return os.NewSyscallError("fsync", err)
	}
	return nil
}

// Put writes one checkpoint. The first of a run also ends the records of runs on
// this machine that died without anyone to say so. A refused field changes nothing.
func (h Handoff) Put(c Checkpoint) error {
	pid := c.PID
	if pid == 0 {
		pid = os.Getpid()
	}
	_, err := h.open(func(records []handRecord) ([]handRecord, error) {
		at := -1
		for i := range records {
			if records[i].pid == pid && records[i].since == c.Since {
				at = i
				break
			}
		}
		if at < 0 {
			reapHand(records)
			self, _ := inspectProcess(pid)
			home := placeOr(c.Home)
			if c.Home == "auto" {
				home = "auto"
			}
			mode := c.Mode
			if mode == "" {
				mode = "queue"
			}
			records = append(records, handRecord{pid: pid, since: c.Since, birth: self.Birth, where: here(), mode: mode,
				root: placeOr(c.Root), home: home, max: c.Max, retry: c.Retry, detach: c.Detach, stage: "starting",
				wip: "unknown"})
			at = len(records) - 1
		}
		rec := &records[at]
		if c.Parked != nil {
			saved := rec.issue == c.Parked.Issue && workKept[rec.wip]
			if c.Parked.Saved != nil {
				saved = *c.Parked.Saved
			}
			rec.park(c.Parked.Issue, c.Parked.Reason, saved)
		}
		if c.Issue != 0 && c.Issue != rec.issue {
			if rec.issue != 0 && workKept[rec.wip] && c.Stage != "refill" {
				rec.park(rec.issue, "set-aside", true)
			}
			rec.unpark(c.Issue)
			rec.issue, rec.pr, rec.wip = c.Issue, 0, "unknown"
		}
		if c.Issue != 0 && c.PR != 0 {
			rec.pr = c.PR
		}
		// When it is not told whether the issue has saved work, saved work stays saved,
		// whatever the checkout holds, until a stage that gets it back starts or the
		// issue is done with.
		wip, kept := c.WIP, c.Kept
		if kept == "" && wip != "" && workKept[rec.wip] {
			switch c.Stage {
			case "developer", "docs", "refill", "merged":
			default:
				kept = "1"
			}
		}
		if kept == "1" {
			switch wip {
			case "", "clean", "saved":
				wip = "saved"
			case "unsaved":
				wip = "split"
			default:
				wip = "mixed"
			}
		}
		if wip != "" {
			rec.wip = wip
		}
		if c.Stage != "" {
			rec.stage, rec.tree = c.Stage, placeOr(c.Tree)
		}
		if lane := placeOr(c.Lane); lane != "" {
			rec.lane = lane
		}
		if c.Run != "" {
			rec.run = c.Run
		}
		rec.settled, rec.time, rec.result = c.Settled, time.Now().Unix(), c.Result
		rec.detail = c.Detail
		rec.refill = append([]int(nil), c.Refill...)
		if wrong := rec.wrong(); wrong != "" {
			return nil, &refusal{"unusable field " + wrong, ErrInvalid}
		}
		return records, nil
	})
	return err
}

// Close ends a run's record when its watcher saw the driver leave, unless the
// driver wrote its own end.
func (h Handoff) Close(pid int, since int64, result string) error {
	if !resultWord.MatchString(result) {
		return &refusal{"unusable field result", ErrInvalid}
	}
	_, err := h.open(func(records []handRecord) ([]handRecord, error) {
		for i := range records {
			if rec := &records[i]; rec.pid == pid && rec.since == since && rec.result == "" {
				rec.result, rec.time = result, time.Now().Unix()
			}
		}
		return records, nil
	})
	return err
}

// Killed ends the last record of <pid> on this machine after StopCheckout.
func (h Handoff) Killed(pid int) error {
	_, err := h.open(func(records []handRecord) ([]handRecord, error) {
		var last *handRecord
		for i := range records {
			if rec := &records[i]; rec.pid == pid && rec.where == here() && (last == nil || rec.since > last.since) {
				last = rec
			}
		}
		if last != nil && (last.result == "" || last.result == "interrupted" || last.result == "stop-requested") {
			last.result, last.time = "aborted", time.Now().Unix()
		}
		return records, nil
	})
	return err
}

// Show ends the records of runs that died with their watcher, refreshes the file
// and returns it. The text is good even when the file could not be written.
func (h Handoff) Show() (string, error) {
	return h.open(func(records []handRecord) ([]handRecord, error) {
		reapHand(records)
		return records, nil
	})
}

func placeOr(path string) string {
	if pathOK(path) {
		return path
	}
	return ""
}

func pathOK(path string) bool {
	return printable(path, 4096) && (path == "" || path[0] == '/')
}

func printable(text string, limit int) bool {
	if !utf8.ValidString(text) || utf8.RuneCountInString(text) > limit {
		return false
	}
	return strings.IndexFunc(text, func(char rune) bool { return !unicode.IsPrint(char) }) < 0
}

func (r *handRecord) unpark(issue int) {
	var left []parkedIssue
	for _, one := range r.parked {
		if one.issue != issue {
			left = append(left, one)
		}
	}
	r.parked = left
}

func (r *handRecord) park(issue int, reason string, saved bool) {
	r.unpark(issue)
	r.parked = append(r.parked, parkedIssue{issue, reason, saved})
}

// wrong names the first field that does not hold what it may hold, or "".
func (r *handRecord) wrong() string {
	const most = 1000000000
	refill, parked := true, true
	for _, issue := range r.refill {
		refill = refill && issue >= 1 && issue < most
	}
	for _, one := range r.parked {
		parked = parked && one.issue >= 1 && one.issue < most && stageWord.MatchString(one.reason)
	}
	_, work := handoffWork[r.wip]
	for _, field := range []struct {
		name string
		good bool
	}{
		{"pid", r.pid >= 2 && int64(r.pid) < 1<<31},
		{"since", r.since >= 0},
		{"birth", birthWord.MatchString(r.birth)},
		{"where", printable(r.where, 300)},
		{"mode", modeWord.MatchString(r.mode)},
		{"root", pathOK(r.root)},
		{"home", r.home == "auto" || pathOK(r.home)},
		{"max", r.max >= 0 && r.max < 1000000000000000000},
		{"run", runWord.MatchString(r.run)},
		{"issue", r.issue >= 0 && r.issue < most},
		{"pr", r.pr >= 0 && r.pr < most},
		{"stage", stageWord.MatchString(r.stage)},
		{"parked", parked},
		{"lane", pathOK(r.lane)},
		{"tree", pathOK(r.tree)},
		{"refill", refill},
		{"wip", work},
		{"time", r.time >= 0 && r.time < 100000000000},
		{"result", resultWord.MatchString(r.result)},
		{"detail", detailWord.MatchString(r.detail)},
	} {
		if !field.good {
			return field.name
		}
	}
	return ""
}

func encodeHand(records []handRecord) string {
	rows := make([]any, len(records))
	for i, r := range records {
		parked, refill := make([]any, len(r.parked)), make([]any, len(r.refill))
		for j, one := range r.parked {
			parked[j] = []any{int64(one.issue), one.reason, one.saved}
		}
		for j, issue := range r.refill {
			refill[j] = int64(issue)
		}
		rows[i] = object{{"pid", int64(r.pid)}, {"since", r.since}, {"birth", r.birth}, {"where", r.where},
			{"mode", r.mode}, {"root", r.root}, {"home", r.home}, {"max", r.max}, {"retry", r.retry},
			{"detach", r.detach}, {"run", r.run}, {"issue", int64(r.issue)}, {"pr", int64(r.pr)}, {"stage", r.stage},
			{"lane", r.lane}, {"tree", r.tree}, {"wip", r.wip}, {"parked", parked}, {"settled", r.settled},
			{"time", r.time}, {"refill", refill}, {"result", r.result}}
		if r.detail != "" {
			rows[i] = append(rows[i].(object), member{"detail", r.detail})
		}
	}
	return pythonJSON(rows)
}

// decodeHand accepts a record with exactly the known fields, each of its type and
// in its bounds.
func decodeHand(fields object) (handRecord, bool) {
	good, seen := true, 0
	take := func(key string) any {
		for _, field := range fields {
			if field.key == key {
				seen++
				return field.value
			}
		}
		good = false
		return nil
	}
	word := func(key string) string {
		value, ok := take(key).(string)
		good = good && ok
		return value
	}
	flag := func(key string) bool {
		value, ok := take(key).(bool)
		good = good && ok
		return value
	}
	whole := func(value any) int64 {
		number, ok := integer(value)
		good = good && ok
		return number
	}
	count := func(value any) int { // every such field is far below this
		number := whole(value)
		good = good && number >= 0 && number < 1<<31
		return int(number)
	}
	list := func(key string) []any {
		value, ok := take(key).([]any)
		good = good && ok
		return value
	}
	r := handRecord{pid: count(take("pid")), since: whole(take("since")), birth: word("birth"), where: word("where"),
		mode: word("mode"), root: word("root"), home: word("home"), max: whole(take("max")), retry: flag("retry"),
		detach: flag("detach"), run: word("run"), issue: count(take("issue")), pr: count(take("pr")),
		stage: word("stage"), lane: word("lane"), tree: word("tree"), wip: word("wip"), settled: flag("settled"),
		time: whole(take("time")), result: word("result")}
	for _, field := range fields { // optional: only a turn-limit failure has it
		if field.key == "detail" {
			r.detail = word("detail")
		}
	}
	for _, item := range list("refill") {
		r.refill = append(r.refill, count(item))
	}
	for _, item := range list("parked") {
		row, ok := item.([]any)
		if !ok || len(row) != 3 {
			return r, false
		}
		reason, isWord := row[1].(string)
		saved, isFlag := row[2].(bool)
		good = good && isWord && isFlag
		r.parked = append(r.parked, parkedIssue{count(row[0]), reason, saved})
	}
	return r, good && seen == len(fields) && r.wrong() == ""
}

// here names whose process numbers a record holds: a host, and a container has
// its own.
func here() string {
	host, _ := os.Hostname()
	return host + " " + processSpace()
}

// reapHand ends the runs of this machine that died with their watcher: a reboot,
// or a kill of both. One of another machine is left as it is, since its age proves
// nothing.
func reapHand(records []handRecord) {
	for i := range records {
		rec := &records[i]
		if rec.result != "" || rec.where != here() {
			continue
		}
		proc, alive := inspectProcess(rec.pid)
		if !alive || (proc.Birth != "" && rec.birth != "" && proc.Birth != rec.birth) {
			rec.result = "interrupted"
		}
	}
}

// newestFirst sorts a copy by the last word of each run.
func newestFirst(records []handRecord) []handRecord {
	sorted := append([]handRecord(nil), records...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].time != sorted[j].time {
			return sorted[i].time > sorted[j].time
		}
		return sorted[i].since > sorted[j].since
	})
	return sorted
}

// pruneHand keeps every live run. A quiet end never pushes out one that needs a
// look, and of the runs that cannot be checked from here only the long silent ones
// are bounded: one that lives after all writes itself back.
func pruneHand(records []handRecord) []handRecord {
	type key struct {
		pid   int
		since int64
		where string
	}
	old := time.Now().Unix() - handoffForeign
	quiet, other, silent := 0, 0, 0
	gone := map[key]bool{}
	for _, r := range newestFirst(records) {
		var count *int
		switch {
		case r.result != "" && strings.HasPrefix(r.result, "ok:") && r.wip != "unsaved" && r.wip != "mixed" &&
			r.wip != "split" && len(r.refill) == 0 && len(r.parked) == 0:
			count = &quiet
		case r.result != "":
			count = &other
		case r.where != here() && r.time < old:
			count = &silent
		default:
			continue
		}
		if *count++; *count > handoffKeep {
			gone[key{r.pid, r.since, r.where}] = true
		}
	}
	var kept []handRecord
	for _, r := range records {
		if !gone[key{r.pid, r.since, r.where}] {
			kept = append(kept, r)
		}
	}
	return kept
}

func (r *handRecord) why() string {
	if _, reason, _ := strings.Cut(r.result, ":"); reason != "" {
		return reason
	}
	return r.result
}

func (r *handRecord) cut() bool {
	return r.result == "interrupted" || r.result == "aborted" || r.result == "stop-requested"
}

// onHold: a run cut short while it waited for a person leaves that wait as it was.
func (r *handRecord) onHold() bool {
	_, wait, _ := strings.Cut(r.stage, "wait-")
	return handoffHolds[r.why()] || (r.cut() && handoffHolds[wait])
}

// mergeUnclear: the merge may have reached the provider, and only the PR can tell.
func (r *handRecord) mergeUnclear() bool {
	return r.why() == "merge-failed" || (r.stage == "merge" &&
		(r.result == "interrupted" || r.result == "aborted" || strings.HasPrefix(r.result, "failed:")))
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// laneLost: the lane may have held the only copy of the work, and is not there.
func (r *handRecord) laneLost() bool {
	return workUnsure[r.wip] && r.lane != "" && !isDir(r.lane)
}

func (r *handRecord) held() bool { return r.onHold() || r.mergeUnclear() || r.laneLost() }

func (h Handoff) command(args []string) string {
	program := h.Program
	if len(program) == 0 {
		program = []string{"talos", "run"}
	}
	words := make([]string, 0, len(program)+len(args))
	for _, word := range append(append([]string(nil), program...), args...) {
		words = append(words, shellQuote(word))
	}
	return strings.Join(words, " ")
}

func shellQuote(word string) string {
	if word != "" && !shellUnsafe.MatchString(word) {
		return word
	}
	return "'" + strings.ReplaceAll(word, "'", `'"'"'`) + "'"
}

func joinIssues(issues []int, prefix, separator string) string {
	words := make([]string, len(issues))
	for i, issue := range issues {
		words[i] = prefix + strconv.Itoa(issue)
	}
	return strings.Join(words, separator)
}

// resume is the command that goes on with what the run had left, or "". It is
// built from checked fields and is for a person to run: nothing here runs it.
func (h Handoff) resume(r *handRecord) string {
	held := r.held()
	own := r.issue != 0 && !held && !r.settled && r.why() != "merged" && r.why() != "issue-closed"
	var todo []int
	if own {
		todo = append(todo, r.issue)
	}
	if r.mode == "refill" {
		todo = append(todo, r.refill...)
	}
	if (r.mode == "queue" && held) || (r.mode != "queue" && len(todo) == 0) {
		return ""
	}
	lane := r.home
	if lane == "" && r.mode == "refill" {
		lane = "auto"
	}
	if (own || r.mode == "queue") && workUnsure[r.wip] && r.lane != "" {
		lane = r.lane // never another one: the work may be only there
	} else if lane != "" && lane != "auto" && !isDir(lane) {
		lane = "auto"
	}
	var args []string
	if lane != "" {
		args = append(args, "--lane", lane)
	}
	switch r.mode {
	case "refill":
		args = append(args, "--refill", joinIssues(todo, "", ","))
	case "issue":
		if r.detach {
			args = append(args, "--detach")
		}
		args = append(args, "--issue", strconv.Itoa(r.issue))
	}
	if r.max != 0 {
		args = append(args, "--max-iterations", strconv.FormatInt(r.max, 10))
	}
	if r.retry && !r.detach && r.mode != "refill" {
		args = append(args, "--wait-retry")
	}
	top := r.root
	if !isDir(top) {
		top = ""
		if common := filepath.Dir(h.Dir); filepath.Base(common) == ".git" {
			top = filepath.Dir(common)
		}
	}
	if top != "" {
		return "cd " + shellQuote(top) + " && " + h.command(args)
	}
	return h.command(args)
}

func clockText(seconds int64) string {
	return time.Unix(seconds, 0).UTC().Format("2006-01-02 15:04:05") + " UTC"
}

// inspect is what to look at before a restart. Every command only reads, and lists
// names alone: arguments can hold secrets.
func (r *handRecord) inspect() []string {
	lines := []string{fmt.Sprintf("ps -axo pid=,pgid=,comm= | awk '$2 == %d'", r.pid)}
	cwd := "lsof -d cwd"
	if runtime.GOOS == "linux" {
		cwd = "ls -l /proc/[0-9]*/cwd"
	}
	folder := r.lane
	if folder == "" {
		folder = r.root
	}
	for _, folder := range []string{folder, r.tree} {
		if folder == "" {
			continue
		}
		real, err := filepath.EvalSymlinks(folder)
		if err != nil {
			real = filepath.Clean(folder)
		}
		lines = append(lines, cwd+" 2>/dev/null | grep -F -- "+shellQuote(real))
		if isDir(folder) {
			in := "git -C " + shellQuote(folder) + " "
			lines = append(lines, in+"status", in+"log --oneline HEAD --not --remotes")
		}
	}
	what, also := "checkout", ""
	if r.lane != "" {
		what = "lane"
	}
	if r.tree != "" {
		also = " and the docs worktree"
	}
	out := []string{"- Before any restart: end or wait for any process of this run that still writes, then check the work" +
		" in this " + what + also + ":", ""}
	for _, line := range lines {
		out = append(out, "      "+line)
	}
	out = append(out, "")
	if r.tree != "" {
		out = append(out, "- Docs worktree (never a lane):", "", "      "+r.tree, "")
	}
	if r.laneLost() {
		out = append(out, "- That lane is not here now: it was removed, or it is on another machine. Find its work first.")
	}
	return out
}

// turnLimit says what a stage that used every turn it was allowed reported, and
// what to do. Talos never raises the limit by itself.
func (r *handRecord) turnLimit() []string {
	facts := map[string]string{}
	for _, word := range strings.Fields(r.detail) {
		key, value, _ := strings.Cut(word, "=")
		facts[key] = value
	}
	or := func(key string) string {
		if facts[key] == "" {
			return "unknown"
		}
		return facts[key]
	}
	limit := "not set in the runner's args"
	if facts["limit"] != "" {
		limit = "limit " + facts["limit"]
	}
	return []string{
		fmt.Sprintf("- Turn limit: %s turns reported, %s; runner %s, model %s, attempt %s, %s s",
			or("turns"), limit, or("runner"), or("model"), or("attempt"), or("elapsed_s")),
		"- Next action: the stage used every turn it was allowed. Raise `--max-turns` in that runner's profile args" +
			" or narrow the issue, then run `talos run` again. Talos never raises it by itself.",
	}
}

// entry is one run of the page. Paths and commands are indented code, so nothing
// in them is read as markup.
func (h Handoff) entry(r *handRecord) []string {
	title, run := "No issue yet", r.run
	if r.issue != 0 {
		title = fmt.Sprintf("Issue #%d", r.issue)
	}
	if run == "" {
		run = fmt.Sprintf("pid %d", r.pid)
	}
	pr := ""
	if r.pr != 0 {
		pr = fmt.Sprintf(", PR #%d", r.pr)
	}
	out := []string{"", "### " + title, "",
		"- Run: " + run + ", started " + clockText(r.since/1000000000),
		"- Last seen: stage " + r.stage + pr + ", " + clockText(r.time)}
	if r.result != "" {
		out = append(out, "- Stopped: "+strings.NewReplacer("ok:", "normally, reason ", ":", ", reason ").Replace(r.result))
	}
	if r.result == "failed:turn-limit" {
		out = append(out, r.turnLimit()...)
	}
	out = append(out, "- Unfinished work: "+handoffWork[r.wip])
	if r.issue != 0 && h.Brief != nil {
		out = append(out, h.Brief(r.issue).lines()...)
	}
	if r.mode == "refill" {
		left := joinIssues(r.refill, "#", ", ")
		if left == "" {
			left = "none"
		}
		out = append(out, "- Refill issues not started: "+left)
	}
	for _, one := range r.parked {
		next, work := "a later run can take it up", ""
		if handoffHolds[one.reason] {
			next = "a person has to settle it first"
		}
		if one.saved {
			work = "; unfinished work " + savedWork
		}
		out = append(out, fmt.Sprintf("- Parked earlier: #%d, reason %s, %s%s", one.issue, one.reason, next, work))
	}
	switch {
	case r.lane != "":
		out = append(out, "- Lane:", "", "      "+r.lane, "")
	case r.root != "":
		out = append(out, "- Checkout:", "", "      "+r.root, "")
	default:
		out = append(out, "- Checkout:", "", "      unknown", "")
	}
	if r.result == "" {
		if r.where != here() {
			host := ""
			if match := hostWord.FindStringSubmatch(r.where); match != nil {
				host = " (" + match[1] + ")"
			}
			out = append(out, "- Not verified: it ran on another machine or container"+host+
				", and only there can you tell whether it is still alive.")
		}
		return out
	}
	name := "it"
	if r.issue != 0 {
		name = fmt.Sprintf("#%d", r.issue)
	}
	unsure := workUnsure[r.wip]
	if unsure {
		out = append(out, r.inspect()...)
	}
	if r.mergeUnclear() {
		which := "the PR of " + name
		if r.pr != 0 {
			which = fmt.Sprintf("PR #%d", r.pr)
		}
		out = append(out, "- Merge not confirmed: "+which+" may have been merged. Look at it at the provider first; do not"+
			" repeat the merge.")
	}
	if r.onHold() {
		out = append(out, "- On hold: a person has to settle "+name+" first; see the issue and its PR.")
	}
	if line := h.resume(r); line != "" {
		what, after := "", ""
		if r.held() {
			what = " the other issues"
		}
		if unsure {
			after = ", only after that check"
		}
		out = append(out, "- Resume"+what+after+":", "", "      "+line, "")
	} else if !r.held() {
		out = append(out, "- Nothing left to resume.")
	}
	return out
}

func (h Handoff) render(records []handRecord) string {
	out := []string{"# Talos run status", "",
		"What each `talos run` of this repository last did, as of " + clockText(time.Now().Unix()) + ".",
		"It approves nothing: a resumed run reads the real state again. To check which runs are still alive:", "",
		"    " + h.command([]string{"--handoff"})}
	var running, away, ended []handRecord
	for _, r := range newestFirst(records) {
		switch {
		case r.result != "":
			ended = append(ended, r)
		case r.where == here():
			running = append(running, r)
		default:
			away = append(away, r)
		}
	}
	section := func(title string, some []handRecord) {
		out = append(out, "", "## "+title)
		for i := range some {
			out = append(out, h.entry(&some[i])...)
		}
		if len(some) == 0 {
			out = append(out, "", "None.")
		}
	}
	section("Running", running)
	if len(away) > 0 {
		section("Not verified", away)
	}
	section("Ended", ended)
	return strings.Join(out, "\n") + "\n"
}

//go:build darwin || linux

package lanes

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The tests use temporary local repositories and processes of their own. Git's
// identity and configuration come from the fixture, never from the machine.

const issueBranch = "fix/issue-9-x"

// TestMain also is the second process of the tests that need one: it takes a lane
// or a checkout, says so, and holds it until it is killed.
func TestMain(m *testing.M) {
	if mode := os.Getenv("LANES_TEST_HELPER"); mode != "" {
		if err := holdForParent(mode, os.Getenv("LANES_TEST_DIR"), os.Getenv("LANES_TEST_LANE")); err != nil {
			fmt.Println("error", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func holdForParent(mode, dir, lane string) error {
	ctx := context.Background()
	r, err := Open(ctx, dir, Options{})
	if err != nil {
		return err
	}
	switch mode {
	case "claim":
		if _, err := r.ClaimLane(ctx, ClaimRequest{Dir: lane}); err != nil {
			return err
		}
	case "run":
		if _, err := r.TakeCheckout(ctx); err != nil {
			return err
		}
	}
	fmt.Println("ready")
	_, err = io.Copy(io.Discard, os.Stdin)
	return err
}

// startHolder runs this test binary as the leader of its own process group.
func startHolder(t *testing.T, mode, dir, lane string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "LANES_TEST_HELPER="+mode, "LANES_TEST_DIR="+dir, "LANES_TEST_LANE="+lane)
	startGroup(t, cmd, true)
	return cmd
}

// startGroup starts cmd as a group leader. With ready it waits for that word.
func startGroup(t *testing.T, cmd *exec.Cmd, ready bool) {
	t.Helper()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	check(t, err)
	stdout, err := cmd.StdoutPipe()
	check(t, err)
	check(t, cmd.Start())
	t.Cleanup(func() {
		_ = stdin.Close()
		killGroup(cmd)
	})
	if ready {
		line, err := bufio.NewReader(stdout).ReadString('\n')
		if err != nil || line != "ready\n" {
			t.Fatalf("the second process said %q: %v", line, err)
		}
	}
}

func killGroup(cmd *exec.Cmd) {
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Wait()
}

func startSleep(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	startGroup(t, cmd, false)
	return cmd
}

func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	check(t, cmd.Run())
	return cmd.Process.Pid
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func equal[T comparable](t *testing.T, what string, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("%s: got %v, want %v", what, got, want)
	}
}

func write(t *testing.T, path, data string) {
	t.Helper()
	check(t, os.MkdirAll(filepath.Dir(path), 0o755))
	check(t, os.WriteFile(path, []byte(data), 0o644))
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	check(t, err)
	return string(data)
}

func age(t *testing.T, path string) {
	t.Helper()
	old := time.Now().Add(-2 * time.Minute)
	check(t, os.Chtimes(path, old, old))
}

// ── Locks ───────────────────────────────────────────────────────────────────

func TestLockExcludes(t *testing.T) {
	resource := filepath.Join(t.TempDir(), "state")
	counter := resource + ".count"
	write(t, counter, "0")
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 3 {
				lock, err := Acquire(context.Background(), resource, time.Minute)
				if err != nil {
					errs <- err
					return
				}
				data, err := os.ReadFile(counter)
				n, aerr := strconv.Atoi(string(data))
				time.Sleep(5 * time.Millisecond)
				werr := os.WriteFile(counter, []byte(strconv.Itoa(n+1)), 0o644)
				if err := errors.Join(err, aerr, werr, lock.Release()); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	equal(t, "updates kept", read(t, counter), "12")
	equal(t, "lock left behind", lexists(lockDir(resource)), false)
}

func TestLockReclaim(t *testing.T) {
	dead := deadPID(t)
	tests := []struct {
		name    string
		prepare func(t *testing.T, dir string)
		taken   bool
	}{
		{"dead holder", func(t *testing.T, dir string) { write(t, dir+"/pid", fmt.Sprintf("%d:1-1\n", dead)) }, true},
		{"dead holder, bare pid", func(t *testing.T, dir string) { write(t, dir+"/pid", strconv.Itoa(dead)) }, true},
		{"old, no token", func(t *testing.T, dir string) { check(t, os.Mkdir(dir, 0o755)); age(t, dir) }, true},
		{"old, empty token", func(t *testing.T, dir string) { write(t, dir+"/pid", ""); age(t, dir) }, true},
		{"fresh, no token", func(t *testing.T, dir string) { check(t, os.Mkdir(dir, 0o755)) }, false},
		{"fresh, empty token", func(t *testing.T, dir string) { write(t, dir+"/pid", "") }, false},
		{"old, live holder", func(t *testing.T, dir string) {
			write(t, dir+"/pid", fmt.Sprintf("%d:1-1\n", os.Getpid()))
			age(t, dir)
		}, false},
		{"dead holder, fresh gate", func(t *testing.T, dir string) {
			write(t, dir+"/pid", fmt.Sprintf("%d:1-1\n", dead))
			write(t, dir+".reclaim", "1:2-3\n")
		}, false},
		{"dead holder, stale gate and stale clearer", func(t *testing.T, dir string) {
			write(t, dir+"/pid", fmt.Sprintf("%d:1-1\n", dead))
			write(t, dir+".reclaim", "1:2-3\n")
			write(t, dir+".reclaim.clear.1_2_3.0", "1\n")
			age(t, dir+".reclaim")
			age(t, dir+".reclaim.clear.1_2_3.0")
		}, true},
		{"dead holder, stale directory gate", func(t *testing.T, dir string) {
			write(t, dir+"/pid", fmt.Sprintf("%d:1-1\n", dead))
			check(t, os.Mkdir(dir+".reclaim", 0o755))
			age(t, dir+".reclaim")
		}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resource := filepath.Join(t.TempDir(), "r")
			tt.prepare(t, lockDir(resource))
			lock, err := Acquire(context.Background(), resource, time.Second)
			if !tt.taken {
				if !errors.Is(err, ErrLockTimeout) {
					t.Fatalf("got %v, want a timeout", err)
				}
				equal(t, "lock still there", isDir(lockDir(resource)), true)
				return
			}
			check(t, err)
			check(t, lock.Release())
			left, err := filepath.Glob(resource + "*")
			check(t, err)
			equal(t, "files left behind", len(left), 0)
		})
	}
}

func TestLockOwnership(t *testing.T) {
	ctx := context.Background()
	resource := filepath.Join(t.TempDir(), "r")
	lock, err := Acquire(ctx, resource, time.Second)
	check(t, err)
	other := fmt.Sprintf("%d:9-9\n", os.Getpid())
	write(t, lockDir(resource)+"/pid", other)
	check(t, lock.Release())
	equal(t, "another holder's token", read(t, lockDir(resource)+"/pid"), other)

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := Acquire(canceled, resource, time.Minute); !errors.Is(err, context.Canceled) {
		t.Errorf("a canceled Acquire returned %v", err)
	}
	if err := WithLock(ctx, resource, 0, nil, func(context.Context) error {
		t.Fatal("ran an unprotected worktree mutation")
		return nil
	}); err == nil {
		t.Fatal("contended operation reported success")
	}
}

// ── Owners ──────────────────────────────────────────────────────────────────

func TestClaimOwner(t *testing.T) {
	const host = "here"
	sleeper := startSleep(t).Process.Pid
	dead := deadPID(t)
	// The leader is gone, but a member of its group is not.
	orphans := exec.Command("sh", "-c", "sleep 60 >/dev/null 2>&1 & echo started")
	orphans.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	_, err := orphans.Output()
	check(t, err)
	group := orphans.Process.Pid
	t.Cleanup(func() { _ = syscall.Kill(-group, syscall.SIGKILL) })

	reused := "20000101000000"
	if birth := procBirth(sleeper); birth != "" {
		reused = birth[:strings.IndexByte(birth, '/')] + "/1"
	}
	tests := []struct {
		name, claim string
		held        bool
	}{
		{"live, same birth", fmt.Sprintf("pid=%d host=here pgid=%d birth=%s", sleeper, sleeper, claimBirth(sleeper)), true},
		{"live, old claim without a birth", fmt.Sprintf("pid=%d host=here started=x", sleeper), true},
		{"live, birth of no known form", fmt.Sprintf("pid=%d host=here pgid=%d birth=soon", sleeper, sleeper), true},
		{"number reused", fmt.Sprintf("pid=%d host=here pgid=%d birth=%s", sleeper, sleeper, reused), false},
		{"dead", fmt.Sprintf("pid=%d host=here pgid=%d birth=%s", dead, dead, reused), false},
		{"dead leader, live group", fmt.Sprintf("pid=%d host=here pgid=%d birth=%s", group, group, reused), true},
		{"dead number on another host", fmt.Sprintf("pid=%d host=there pgid=%d", dead, dead), true},
		{"group 1", fmt.Sprintf("pid=%d host=here pgid=1", dead), true},
		{"unreadable", "\xff\xfe", true},
		{"empty", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), claimName)
			write(t, path, tt.claim+"\n")
			equal(t, "held", readClaim(path).heldFrom(os.Getpid(), host), tt.held)
		})
	}
	equal(t, "no claim is held", readClaim(filepath.Join(t.TempDir(), "none")).heldFrom(1, host), false)
	link := filepath.Join(t.TempDir(), claimName)
	check(t, os.Symlink("/nowhere", link))
	equal(t, "a link is held", readClaim(link).heldFrom(os.Getpid(), host), true)
}

// ── Repositories ────────────────────────────────────────────────────────────

// fixture is a bare origin, a clone at main with the pushed branch issueBranch, and
// two detached worktrees, l1 and l2.
type fixture struct {
	t         *testing.T
	root      string
	main      string
	l1, l2    string
	base      string // main's commit
	provider  fakeProvider
	forbidden ForbiddenFiles

	mu       sync.Mutex
	warnings []string
}

type fakeProvider struct {
	head   string
	open   []string
	merged []PullRequest
	err    error
}

func (p *fakeProvider) PRHeadBranch(context.Context, int) (string, error) { return p.head, p.err }
func (p *fakeProvider) OpenPRHeads(context.Context) ([]string, error)     { return p.open, p.err }
func (p *fakeProvider) MergedPRs(context.Context, int) ([]PullRequest, error) {
	return p.merged, p.err
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := realPath(t.TempDir())
	unset := append(slices.Clone(droppedEnv), "TALOS_ROLE", "TALOS_RUNNER", "TALOS_MODEL", "TALOS_LANE_STOP")
	for _, name := range unset {
		t.Setenv(name, "") // restores it after the test
		check(t, os.Unsetenv(name))
	}
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", root)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(root, "gitconfig"))
	write(t, filepath.Join(root, "gitconfig"), "[user]\n\tname = t\n\temail = t@example.invalid\n[init]\n\tdefaultBranch = main\n[gc]\n\tauto = 0\n")
	f := &fixture{t: t, root: root, main: root + "/m", l1: root + "/l1", l2: root + "/l2"}
	f.git(root, "init", "-q", "--bare", "o.git")
	f.git(root, "clone", "-q", root+"/o.git", f.main)
	f.git(f.main, "symbolic-ref", "HEAD", "refs/heads/main")
	write(t, f.main+"/f", "a\nb\nc\n")
	write(t, f.main+"/del", "keep\n")
	write(t, f.main+"/.env", "S=1\n")
	write(t, f.main+"/talos.pipeline.json", "{}\n")
	f.commit(f.main, "base")
	f.git(f.main, "push", "-q", "origin", "main")
	f.git(f.main, "remote", "set-head", "origin", "main")
	f.git(f.main, "checkout", "-q", "-b", issueBranch)
	write(t, f.main+"/f", "a\nb\nc\npr\n")
	f.commit(f.main, "pr")
	f.git(f.main, "push", "-q", "-u", "origin", issueBranch)
	f.git(f.main, "checkout", "-q", "main")
	f.base = f.git(f.main, "rev-parse", "HEAD")
	f.git(f.main, "worktree", "add", "-q", "--detach", f.l1, "origin/main")
	f.git(f.main, "worktree", "add", "-q", "--detach", f.l2, "origin/main")
	return f
}

func (f *fixture) git(dir string, args ...string) string {
	f.t.Helper()
	out, err := f.tryGit(dir, args...)
	if err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}

func (f *fixture) tryGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (f *fixture) commit(dir, message string) string {
	f.t.Helper()
	f.git(dir, "add", "-A")
	f.git(dir, "commit", "-q", "-m", message)
	return f.git(dir, "rev-parse", "HEAD")
}

func (f *fixture) open(dir string) *Repo {
	f.t.Helper()
	r, err := Open(context.Background(), dir, Options{
		LanesDir: f.root + "/lanes", MaxLanes: 2, Provider: &f.provider, Forbidden: f.forbidden,
		Warn: func(s string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.warnings = append(f.warnings, s)
		},
	})
	check(f.t, err)
	return r
}

// state is everything a refusal must leave alone.
func (f *fixture) state(dir string) string {
	f.t.Helper()
	branch, _ := f.tryGit(dir, "symbolic-ref", "-q", "--short", "HEAD")
	merge, _ := f.tryGit(dir, "rev-parse", "-q", "--verify", "MERGE_HEAD")
	return strings.Join([]string{branch, f.git(dir, "rev-parse", "HEAD"), f.git(dir, "status", "--porcelain"), merge}, "|")
}

func (f *fixture) refs(pattern string) string {
	f.t.Helper()
	return strings.Join(strings.Fields(f.git(f.main, "for-each-ref", "--format=%(refname)", pattern)), " ")
}

func TestGitArgumentsAreGuarded(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	r := f.open(f.main)
	for _, name := range []string{"", "-f", "--upload-pack=touch x", "a..b", "@{-1}", "a b", "x.lock", "a\nb"} {
		if err := r.checkBranch(ctx, name); err == nil {
			t.Errorf("branch %q was accepted", name)
		}
		if _, err := r.Create(ctx, 5, name); err == nil {
			t.Errorf("Create accepted branch %q", name)
		}
	}
	f.provider.head = "--force"
	if _, err := r.PRWorktree(ctx, 9, 1); err == nil {
		t.Error("a head branch that reads as an option was accepted")
	}
	// A hostile environment does not redirect git.
	t.Setenv("GIT_DIR", "/nowhere")
	top, err := r.top(ctx)
	check(t, err)
	equal(t, "top level", top, f.main)
}

// ── Lanes ───────────────────────────────────────────────────────────────────

func (f *fixture) home(name string) string {
	f.t.Helper()
	path := f.root + "/lanes/" + name
	check(f.t, os.MkdirAll(f.root+"/lanes", 0o755))
	f.git(f.main, "worktree", "add", "-q", "--detach", path, "origin/main")
	write(f.t, path+"/"+homeMarker, "")
	return path
}

func skipReasons(err error) string {
	var none *NoLaneError
	if !errors.As(err, &none) {
		return fmt.Sprintf("not a NoLaneError: %v", err)
	}
	var reasons []string
	for _, lane := range none.Lanes {
		reasons = append(reasons, lane.Reason)
	}
	return strings.Join(reasons, ",")
}

func TestLaneClaimAcrossProcesses(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	one := f.home("one")
	holder := startHolder(t, "claim", f.main, one)
	r := f.open(f.main)
	before := read(t, one+"/"+claimName)

	_, err := r.ClaimLane(ctx, ClaimRequest{Dir: one})
	equal(t, "held by the other process", skipReasons(err), fmt.Sprintf("claimed pid=%d", holder.Process.Pid))
	equal(t, "its claim", read(t, one+"/"+claimName), before)

	two := f.home("two")
	lane, err := r.ClaimLane(ctx, ClaimRequest{})
	check(t, err)
	equal(t, "the free home is taken", lane.Path, two)
	_, err = r.ClaimLane(ctx, ClaimRequest{Dir: two})
	equal(t, "a second claim in this process", skipReasons(err), fmt.Sprintf("claimed pid=%d", os.Getpid()))
	check(t, lane.Release(ctx))
	equal(t, "claim after release", lexists(two+"/"+claimName), false)

	killGroup(holder)
	lane, err = r.ClaimLane(ctx, ClaimRequest{Dir: one})
	check(t, err)
	if !strings.HasPrefix(read(t, one+"/"+claimName), fmt.Sprintf("pid=%d host=", os.Getpid())) {
		t.Error("the dead process's claim was not taken over")
	}
	// As after an exec: the registry of this process is new, the claim is not.
	dropPath(one + "/" + claimName)
	again, err := r.ClaimLane(ctx, ClaimRequest{Dir: one})
	check(t, err)
	equal(t, "adopted", again.Adopted, true)
	check(t, again.Release(ctx))
	check(t, lane.Release(ctx))
}

func TestLaneClaimSkips(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	home := f.home("one")
	r := f.open(f.main)
	claim := func() string {
		lane, err := r.ClaimLane(ctx, ClaimRequest{Dir: home})
		if err != nil {
			return skipReasons(err)
		}
		check(t, lane.Release(ctx))
		return "claimed"
	}
	write(t, home+"/new", "untracked")
	equal(t, "untracked files", claim(), "claimed")
	_, err := r.ClaimLane(ctx, ClaimRequest{Dir: home, Clean: true})
	equal(t, "untracked files, after a wait", skipReasons(err), "dirty")
	write(t, home+"/f", "changed\n")
	equal(t, "a change on no issue branch", claim(), "dirty")
	equal(t, "the change stays", read(t, home+"/f"), "changed\n")

	f.git(home, "checkout", "-q", "-b", "fix/issue-7-y")
	stage := startSleep(t)
	record, err := f.open(home).RecordStage(ctx, stage.Process.Pid)
	check(t, err)
	equal(t, "a live stage", claim(), fmt.Sprintf("claimed pgid=%d", stage.Process.Pid))
	killGroup(stage)
	gone, err := record.Close(ctx)
	check(t, err)
	equal(t, "the stage's record is gone", gone, true)

	// The dead run's work is saved under its issue, and then the lane is free.
	equal(t, "a dead run's work", claim(), "claimed")
	equal(t, "saved", f.git(f.main, "show", "refs/talos/wip/7/developer:f"), "changed")
	equal(t, "the marker stays", isLaneHome(home), true)

	other := f.root + "/other"
	f.git(f.root, "init", "-q", other)
	_, err = r.ClaimLane(ctx, ClaimRequest{Dir: other})
	equal(t, "another repository", skipReasons(err), "other-repo")
}

func TestLaneLifecycle(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	r := f.open(f.main)
	lane, err := r.ClaimLane(ctx, ClaimRequest{})
	check(t, err)
	equal(t, "path", lane.Path, f.root+"/lanes/m-lane-1")
	equal(t, "auto", lane.Auto && isLaneHome(lane.Path), true)
	equal(t, "at the base", f.state(lane.Path), "|"+f.base+"||")

	cleanup := func(l *Lane) string {
		t.Helper()
		state, reason, err := l.Cleanup(ctx)
		check(t, err)
		return state + ":" + reason
	}
	f.git(lane.Path, "checkout", "-q", "-b", "fix/issue-5-a")
	write(t, lane.Path+"/new", "n")
	equal(t, "a new file", cleanup(lane), "kept:dirty")
	tip := f.commit(lane.Path, "work")
	equal(t, "an unpushed branch", cleanup(lane), "kept:unpushed")
	f.git(lane.Path, "checkout", "-q", "--detach", "origin/main")
	equal(t, "an unpushed branch it left", cleanup(lane), "kept:unpushed")
	f.git(f.main, "push", "-q", "origin", "fix/issue-5-a")
	write(t, lane.Path+"/lost", "l")
	lost := f.commit(lane.Path, "on no branch")
	f.git(lane.Path, "checkout", "-q", "--detach", "origin/main")
	equal(t, "a commit on no branch", cleanup(lane), "kept:unpushed")
	f.git(f.main, "push", "-q", "origin", lost+":refs/heads/found")
	stage := startSleep(t)
	_, err = lane.Repo().RecordStage(ctx, stage.Process.Pid)
	check(t, err)
	equal(t, "a live stage", cleanup(lane), "kept:in-use")
	killGroup(stage)

	second, err := r.ClaimLane(ctx, ClaimRequest{})
	check(t, err)
	_, err = r.ClaimLane(ctx, ClaimRequest{})
	var none *NoLaneError
	if !errors.As(err, &none) || none.Create == nil {
		t.Errorf("a third lane over the limit of two: %v", err)
	}
	equal(t, "all pushed", cleanup(lane), "removed:")
	equal(t, "the directory", lexists(lane.Path), false)
	equal(t, "its branch", f.refs("refs/heads/fix/issue-5-a"), "")
	equal(t, "the commit is on origin", f.git(f.root+"/o.git", "rev-parse", "fix/issue-5-a"), tip)
	equal(t, "an unused lane", cleanup(second), "removed:")

	hand := f.home("hand")
	lane, err = r.ClaimLane(ctx, ClaimRequest{Dir: hand})
	check(t, err)
	f.git(hand, "checkout", "-q", issueBranch)
	equal(t, "a home made by hand", cleanup(lane), "detached:")
	equal(t, "it is at the base", f.state(hand), "|"+f.base+"||")
	check(t, lane.Release(ctx))
}

func TestLaneYieldAndRefill(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	r := f.open(f.main)
	since := time.Now().Add(-time.Second)
	lane, err := r.ClaimLane(ctx, ClaimRequest{})
	check(t, err)
	queue, err := ParseRefill("21,9,23")
	check(t, err)
	next := func(line string, passes int) string {
		t.Helper()
		step, err := lane.NextIssue(ctx, &queue, line, passes, 5, since)
		check(t, err)
		return fmt.Sprintf("%d:%s:%s", step.Next, step.State, step.Why)
	}
	equal(t, "a cap ends the lane", next("action=wait reason=cap", 1), "0::")
	equal(t, "no pass left", next("merged pr=1", 5), "0:finished:iterations-exhausted")
	write(t, lane.Path+"/work", "w")
	equal(t, "dirty", next("merged pr=1", 1), "0:finished:unfinished-work")
	given, err := lane.Yield(ctx)
	check(t, err)
	equal(t, "a dirty lane is not given up", given, false)
	sha := f.commit(lane.Path, "on a detached HEAD")
	f.git(lane.Path, "checkout", "-q", "--detach", "origin/main")
	equal(t, "a commit left behind", next("merged pr=1", 1), "0:finished:unfinished-work")
	equal(t, "nothing was taken off the list", queue.String(), "21,9,23")
	f.git(f.main, "push", "-q", "origin", sha+":refs/heads/side")
	equal(t, "pushed", next("merged pr=1", 1), "9:finished:merged")
	resumed, err := ResumeRefill(queue.Resume())
	check(t, err)
	equal(t, "resumed", resumed.String(), "9,23")
	if _, err := ResumeRefill("1:9,23"); err == nil {
		t.Error("another process's list was resumed")
	}
	check(t, r.RequestStop(ctx))
	equal(t, "a stop request", next("merged pr=2", 2), "0:finished:stop-requested")

	given, err = lane.Yield(ctx)
	check(t, err)
	equal(t, "a clean lane is given up", given, true)
	back, err := r.WaitLane(ctx, ClaimRequest{Dir: lane.Path})
	check(t, err)
	equal(t, "the same lane again", back.Path, lane.Path)
	check(t, back.Release(ctx))
}

func TestRefillOutcome(t *testing.T) {
	tests := [][2]string{
		{"merged pr=12", "finished:merged"},
		{"reason=issue-closed issue=21", "finished:issue-closed"},
		{"queue verdict=merged merged=12 issue=21 verdict=merged merged=13", "queued:queue-merged"},
		{"queue verdict=merged merged=12 issue=21 verdict=wait reason=queue-busy", ":"},
		{"queue verdict=merged merged=12 issue=21 checkout=failed", ":"},
		{"verdict=wait recovered=qa reason=ci-pending", "parked:ci-pending"},
		{"action=wait reason=base-synced pr=12 issue=21", "parked:base-synced"},
		{"reason=blocked issue=21 pr=12", "parked:blocked"},
		{"verdict=handoff", "parked:handoff"},
		{"action=ask-owner issue=2", "parked:ask-owner"},
		{"verdict=ask-owner reason=design-decision stage=reviewer", "parked:design-decision"},
		{"verdict=block reason=forbidden-files", "parked:forbidden-files"},
		{"verdict=blocked reason=forbidden-files", ":"},
		{"verdict=block reason=budget-exceeded", ":"},
		{"merged pr=12 reason=checkout-return-failed", ":"},
		{"action=wait reason=blocked-label", ":"},
		{"action=wait reason=provider-quota retry_after_s=60", ":"},
		{"reason=stop-requested", ":"},
		{"", ":"},
	}
	for _, tt := range tests {
		state, why := RefillOutcome(tt[0])
		equal(t, tt[0], string(state)+":"+why, tt[1])
	}
	for _, list := range []string{"", "0", "21,21", "21,,9", "21,x", "-1"} {
		if _, err := ParseRefill(list); err == nil {
			t.Errorf("the list %q was accepted", list)
		}
	}
}

// ── Runs ────────────────────────────────────────────────────────────────────

func TestLegacyDriverWithoutBirthMarkerKeepsCheckout(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	repo := f.open(f.l1)
	// A v0.29 driver is identified by the live command line, not a Go
	// birth marker. Use an inert shell with the same argv and group.
	child := exec.Command("/bin/sh", "-c", `echo ready; read -r done`, "talos.sh", "run", "--issue", "19")
	child.Dir = f.l1
	startGroup(t, child, true)
	record, err := repo.recordPath(ctx)
	check(t, err)
	pid := child.Process.Pid
	original := fmt.Sprintf("%d %d\n", pid, pid)
	check(t, os.MkdirAll(filepath.Dir(record), 0700))
	write(t, record, original)
	var busy *BusyError
	if _, err := repo.TakeCheckout(ctx); !errors.As(err, &busy) {
		t.Fatalf("Go driver replaced a live shell driver's record: %v", err)
	}
	data, err := os.ReadFile(record)
	check(t, err)
	equal(t, "preserved owner", string(data), original)
	other, err := f.open(f.l2).TakeCheckout(ctx)
	check(t, err)
	check(t, other.Release(ctx))
}

func TestRunOwnsItsCheckout(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	r := f.open(f.l1)
	holder := startHolder(t, "run", f.l1, "")
	pid := holder.Process.Pid
	var busy *BusyError
	if _, err := r.TakeCheckout(ctx); !errors.As(err, &busy) {
		t.Fatalf("a second run took the checkout: %v", err)
	}
	equal(t, "why", busy.Busy.Reason, fmt.Sprintf("claimed pid=%d", pid))
	equal(t, "the run is no stage", r.StageWriter(ctx, 0).Held(), false)
	other, err := f.open(f.l2).TakeCheckout(ctx)
	check(t, err)
	check(t, other.Release(ctx))

	// The child is reaped as it ends, as a run's own parent would do.
	done := make(chan error, 1)
	go func() { done <- holder.Wait() }()
	stopped, err := r.StopCheckout(ctx, 10*time.Second)
	check(t, err)
	equal(t, "stopped", fmt.Sprint(stopped), fmt.Sprint([]int{pid}))
	<-done
	run, err := r.TakeCheckout(ctx)
	check(t, err)
	stopped, err = r.StopCheckout(ctx, 0)
	check(t, err)
	equal(t, "a run does not stop itself", len(stopped), 0)
	check(t, run.Release(ctx))
	equal(t, "free", r.InUse(ctx).Reason, "")
}

func TestStopRequests(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	r := f.open(f.l1)
	asked := func(since time.Time) bool {
		t.Helper()
		stop, err := f.open(f.l2).StopRequested(ctx, since)
		check(t, err)
		return stop
	}
	start := time.Now()
	equal(t, "no request", asked(start), false)
	time.Sleep(time.Millisecond)
	check(t, r.RequestStop(ctx))
	equal(t, "a run of another worktree", asked(start), true)
	equal(t, "a run that started later", asked(time.Now().Add(time.Millisecond)), false)
}

func TestDirtyCheckoutBelongsToItsIssue(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	r := f.open(f.l1)
	unknown := func(context.Context, int) (bool, error) { return false, errors.New("offline") }
	closed := func(context.Context, int) (bool, error) { return false, nil }
	pin := func(open func(context.Context, int) (bool, error)) int {
		t.Helper()
		issue, err := r.PinnedIssue(ctx, open)
		check(t, err)
		return issue
	}
	may, err := r.MayMark(ctx, 9)
	check(t, err)
	write(t, f.l1+"/f", "x\n")
	check(t, r.MarkStage(ctx, 9, may))
	equal(t, "the pin stays when nobody can say", pin(unknown), 9)
	may, err = r.MayMark(ctx, 10)
	check(t, err)
	equal(t, "another issue may not take it", may, false)
	equal(t, "a closed issue has no pin", pin(closed), 0)
	equal(t, "and the mark is gone", pin(unknown), 0)
}

// ── Unfinished work ─────────────────────────────────────────────────────────

func TestSaveAndRestore(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.git(f.l1, "checkout", "-q", issueBranch)
	write(t, f.l1+"/t", "red")
	head := f.commit(f.l1, "not pushed")
	write(t, f.l1+"/f", "edited\n")
	write(t, f.l1+"/d/run.sh", "x")
	check(t, os.Chmod(f.l1+"/d/run.sh", 0o755))
	check(t, os.Remove(f.l1+"/del"))
	write(t, f.l1+"/id_rsa", "secret")

	saved, err := f.open(f.l1).Save(ctx, 9, RoleDeveloper)
	check(t, err)
	equal(t, "state", saved.State, SaveDone)
	equal(t, "ref", saved.Ref, "refs/talos/wip/9/developer")
	equal(t, "left out", fmt.Sprint(saved.Skipped), "[id_rsa]")
	equal(t, "checkout", f.state(f.l1), "|"+f.base+"|?? id_rsa|")
	equal(t, "local branch", f.refs("refs/heads/"+issueBranch), "")

	r := f.open(f.l2)
	restored, err := r.Restore(ctx, 9, RoleDeveloper)
	check(t, err)
	equal(t, "restored", restored.State, RestoreDone)
	equal(t, "branch", f.git(f.l2, "symbolic-ref", "--short", "HEAD"), issueBranch)
	equal(t, "local commit", f.git(f.l2, "rev-parse", "HEAD"), head)
	equal(t, "changes", strings.Join(strings.Fields(f.git(f.l2, "diff", "--name-status", "--no-renames")), " "), "A d/run.sh D del M f")
	info, err := os.Stat(f.l2 + "/d/run.sh")
	check(t, err)
	equal(t, "mode", info.Mode()&0o100 != 0, true)
	equal(t, "ref after the restore", f.refs("refs/talos"), "")
	again, err := r.Restore(ctx, 9, RoleDeveloper)
	check(t, err)
	equal(t, "nothing left", again.State, RestoreNone)
}

func (f *fixture) conflict() string {
	f.t.Helper()
	write(f.t, f.main+"/f", "MAIN\nb\nc\n")
	write(f.t, f.main+"/id_rsa", "the base's\n")
	theirs := f.commit(f.main, "main moved")
	f.git(f.main, "push", "-q", "origin", "main")
	f.git(f.l1, "checkout", "-q", issueBranch)
	write(f.t, f.l1+"/f", "PR\nb\nc\n")
	f.commit(f.l1, "pr moved")
	f.git(f.l1, "push", "-q", "origin", issueBranch)
	if out, err := f.tryGit(f.l1, "merge", "origin/main"); err == nil {
		f.t.Fatalf("the merge has no conflict: %s", out)
	}
	return theirs
}

func TestSaveKeepsAMerge(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	theirs := f.conflict()
	before := f.git(f.l1, "status", "--porcelain")
	write(t, f.l1+"/n", "new")
	_, err := f.open(f.l1).Save(ctx, 9, RoleDeveloper)
	check(t, err)
	equal(t, "no merge is left", f.state(f.l1), "|"+theirs+"||")

	restored, err := f.open(f.l2).Restore(ctx, 9, RoleDeveloper)
	check(t, err)
	equal(t, "the merge", fmt.Sprint(restored.Merge), "["+theirs+"]")
	equal(t, "what git staged, the conflict and the new file", f.git(f.l2, "status", "--porcelain", "--", ":!n"), before)
	equal(t, "new file", f.git(f.l2, "status", "--porcelain", "n"), "A n")
	write(t, f.l2+"/f", "BOTH\nb\nc\n")
	f.git(f.l2, "add", "f")
	f.git(f.l2, "commit", "-q", "--no-edit")
	equal(t, "parents of the finished merge", len(strings.Fields(f.git(f.l2, "log", "-1", "--format=%P"))), 2)
	equal(t, "the base's file is not reverted", f.git(f.l2, "show", "HEAD:id_rsa"), "the base's")
}

func TestSaveRefusesWhole(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(f *fixture)
		reason  string
	}{
		{"a tracked secret was edited", func(f *fixture) {
			f.git(f.l1, "checkout", "-q", issueBranch)
			write(f.t, f.l1+"/f", "e\n")
			write(f.t, f.l1+"/.env", "S=2\n")
		}, "a change to a tracked file cannot be saved"},
		{"a rebase is in progress", func(f *fixture) {
			f.conflict()
			f.git(f.l1, "merge", "--abort")
			_, _ = f.tryGit(f.l1, "rebase", "origin/main")
		}, "a rebase, cherry-pick or revert is in progress (rebase-merge)"},
		{"the target would overwrite a file", func(f *fixture) {
			write(f.t, f.main+"/id_rsa", "theirs")
			f.commit(f.main, "k")
			f.git(f.main, "push", "-q", "origin", "main")
			f.git(f.l1, "checkout", "-q", issueBranch)
			write(f.t, f.l1+"/id_rsa", "mine")
			write(f.t, f.l1+"/f", "e\n")
		}, "git refused to check out origin/main"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			tt.prepare(f)
			before := f.state(f.l1)
			_, err := f.open(f.l1).Save(context.Background(), 9, RoleDeveloper)
			var refused *RefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("got %v, want a refusal", err)
			}
			equal(t, "reason", refused.Reason, tt.reason)
			equal(t, "checkout", f.state(f.l1), before)
			equal(t, "refs", f.refs("refs/talos"), "")
		})
	}
}

func TestSaveNeverReplacesASave(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	r := f.open(f.l1)
	var commits []string
	for _, text := range []string{"one\n", "two\n"} {
		f.git(f.l1, "checkout", "-q", issueBranch)
		write(t, f.l1+"/f", text)
		saved, err := r.Save(ctx, 9, RoleDeveloper)
		check(t, err)
		commits = append(commits, saved.Commit)
	}
	restored, err := r.Restore(ctx, 9, RoleDeveloper)
	check(t, err)
	equal(t, "the newer work is back", read(t, f.l1+"/f"), "two\n")
	equal(t, "older saves", len(restored.Older), 1)
	equal(t, "the older commit", restored.Older[0].Commit, commits[0])

	// When the issue is done, what nothing restored moves to a name that stays.
	result, err := f.open(f.main).Remove(ctx, 9)
	check(t, err)
	equal(t, "kept", len(result.Saved), 1)
	equal(t, "its ref", f.refs("refs/talos"), "refs/talos/kept/9/developer-"+commits[0][:8])

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	before := f.state(f.l1)
	if _, err := r.Save(canceled, 9, RoleDeveloper); !errors.Is(err, context.Canceled) {
		t.Errorf("a canceled save returned %v", err)
	}
	equal(t, "after a canceled save", f.state(f.l1), before)
}

func TestRestoreKeepsWhatHasNoPlace(t *testing.T) {
	tests := map[string]func(f *fixture){
		"head-moved": func(f *fixture) {
			f.git(f.root, "clone", "-q", "-b", issueBranch, f.root+"/o.git", "c")
			write(f.t, f.root+"/c/other", "o")
			f.commit(f.root+"/c", "other")
			f.git(f.root+"/c", "push", "-q")
		},
		"checkout-dirty":   func(f *fixture) { write(f.t, f.l2+"/f", "mine\n") },
		"branch-held":      func(f *fixture) { f.git(f.main, "checkout", "-q", issueBranch) },
		"checkout-refused": func(f *fixture) { write(f.t, f.l2+"/new", "mine") },
		"origin-unread":    func(f *fixture) { check(f.t, os.Rename(f.root+"/o.git", f.root+"/gone")) },
		"branch-ahead": func(f *fixture) {
			f.git(f.main, "checkout", "-q", issueBranch)
			write(f.t, f.main+"/l", "l")
			f.commit(f.main, "local")
			f.git(f.main, "checkout", "-q", "main")
		},
	}
	for why, prepare := range tests {
		t.Run(why, func(t *testing.T) {
			f := newFixture(t)
			ctx := context.Background()
			f.git(f.l1, "checkout", "-q", issueBranch)
			write(t, f.l1+"/new", "n")
			_, err := f.open(f.l1).Save(ctx, 9, RoleDeveloper)
			check(t, err)
			prepare(f)
			before := f.state(f.l2)
			restored, err := f.open(f.l2).Restore(ctx, 9, RoleDeveloper)
			check(t, err)
			equal(t, "answer", string(restored.State)+":"+restored.Why, "kept:"+why)
			equal(t, "checkout", f.state(f.l2), before)
			equal(t, "ref", f.refs("refs/talos"), "refs/talos/wip/9/developer")
		})
	}
}

func TestRestoreHoldsGuardedConfig(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.git(f.l1, "checkout", "-q", issueBranch)
	write(t, f.l1+"/talos.pipeline.json", "{\"mine\":1}\n")
	f.commit(f.l1, "config, not pushed")
	write(t, f.l1+"/f", "e\n")
	saved, err := f.open(f.l1).Save(ctx, 9, RoleDeveloper)
	check(t, err)
	restored, err := f.open(f.l2).Restore(ctx, 9, RoleDeveloper)
	check(t, err)
	equal(t, "held files", len(restored.Held), 1)
	equal(t, "the config", read(t, f.l2+"/talos.pipeline.json"), "{}\n")
	equal(t, "the committed config", f.git(f.l2, "show", "HEAD:talos.pipeline.json"), "{}")
	equal(t, "the other change", f.git(f.l2, "status", "--porcelain"), "M f")
	equal(t, "the whole work", f.git(f.main, "rev-parse", restored.Ref), saved.Commit)
}

func TestSaveDocsAndNestedRepositories(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	r := f.open(f.l1)
	f.git(f.l1, "checkout", "-q", issueBranch)
	pushed := f.git(f.l1, "rev-parse", "HEAD")
	write(t, f.l1+"/README.md", "doc")
	f.commit(f.l1, "docs, not pushed")
	_, err := r.Save(ctx, 9, RoleDocs)
	check(t, err)
	equal(t, "docs stay on the branch", f.state(f.l1), issueBranch+"|"+pushed+"||")
	_, err = r.Restore(ctx, 9, RoleDocs)
	check(t, err)
	equal(t, "the commit is a change again", f.state(f.l1), issueBranch+"|"+pushed+"|A README.md|")
	check(t, os.Remove(f.l1+"/README.md"))
	f.git(f.l1, "reset", "-q")

	nested := f.l1 + "/nested"
	f.git(f.l1, "init", "-q", nested)
	write(t, nested+"/a", "1")
	f.commit(nested, "inner")
	covers, err := r.SaveCovers(ctx)
	check(t, err)
	equal(t, "covered", covers, false)
	saved, err := r.Save(ctx, 9, RoleDeveloper)
	check(t, err)
	equal(t, "a nested repository", saved.State, SaveUnsupported)
}

func TestCheckpointAndHandoff(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	r := f.open(f.l1)
	if _, err := r.Checkpoint(ctx, 9, CheckpointOptions{}); err == nil {
		t.Error("a checkpoint off the issue's branch was made")
	}
	f.git(f.l1, "checkout", "-q", issueBranch)
	write(t, f.l1+"/predates", "old")
	check(t, r.WriteBaseline(ctx, 9))
	write(t, f.l1+"/work", "w")
	write(t, f.l1+"/key.PEM", "k")
	stage, step := "developer", "finish the tests"
	result, err := r.Checkpoint(ctx, 9, CheckpointOptions{
		Runner: "claude", Update: HandoffUpdate{Stage: &stage, CriteriaDone: []int{1}, NextStep: &step},
	})
	check(t, err)
	equal(t, "pushed", f.git(f.root+"/o.git", "rev-parse", issueBranch), result.Commit)
	equal(t, "committed", f.git(f.l1, "show", "--name-only", "--format=", "HEAD"), "work")
	equal(t, "left", fmt.Sprint(result.Left, result.Skipped), "[predates] [key.PEM]")
	h, err := f.open(f.main).ReadHandoff(ctx, 9)
	check(t, err)
	equal(t, "handoff", h.Stage+"|"+h.NextStep+"|"+h.Runner+"|"+h.Head, "developer|finish the tests|claude|"+result.Commit)

	// A value that looks like a secret keeps the commit and the previous handoff.
	write(t, f.l1+"/more", "m")
	leak := "use ghp_abc"
	result, err = r.Checkpoint(ctx, 9, CheckpointOptions{Local: true, Update: HandoffUpdate{NextStep: &leak}})
	if !errors.Is(err, ErrHandoffRejected) || strings.Contains(err.Error(), leak) {
		t.Errorf("a credential in the handoff: %v", err)
	}
	equal(t, "the commit stands", f.git(f.l1, "rev-parse", "HEAD"), result.Commit)
	h, err = r.ReadHandoff(ctx, 9)
	check(t, err)
	equal(t, "the previous handoff", h.NextStep, step)

	check(t, os.Rename(f.root+"/o.git", f.root+"/gone"))
	write(t, f.l1+"/last", "l")
	result, err = r.Checkpoint(ctx, 9, CheckpointOptions{})
	if !errors.Is(err, ErrPushFailed) || errors.Is(err, ErrHandoffRejected) || result.Commit == "" {
		t.Errorf("a failed push: %+v, %v", result, err)
	}
}

func TestDeveloperBrief(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.git(f.l1, "checkout", "-q", issueBranch)
	r := f.open(f.l1)
	hash := strings.Repeat("a", 64)
	in := BriefInput{Base: "main", Spec: SpecID{Comment: "42", Hash: hash}, WIP: WIPID{Status: WIPUnsaved},
		Stop: "turn-limit rc=1 turns=unknown", Pending: "the parser"}
	stage, step := "developer", "run the parser test"
	_, err := r.Checkpoint(ctx, 9, CheckpointOptions{Local: true, Update: HandoffUpdate{Stage: &stage, CriteriaDone: []int{1},
		CriteriaRemaining: []int{2}, LastVerify: &Verify{Cmd: "go test ./p", RC: 0}, NextStep: &step}})
	check(t, err)
	state, err := r.StateDir(ctx)
	check(t, err)
	file := filepath.Join(state, "handoff", "9.json")

	t.Run("AC1 a version 2 brief round-trips and stays private", func(t *testing.T) {
		v1, err := r.ReadHandoff(ctx, 9)
		check(t, err)
		equal(t, "a v1 file is read", v1.Version, 1)
		check(t, r.WriteBrief(ctx, 9, in))
		h, why := r.ReadBrief(ctx, 9, BriefNow{Base: "main", Spec: &in.Spec})
		equal(t, "compatible", why, "")
		id, _ := r.repoID(ctx)
		equal(t, "fields", fmt.Sprintf("%d %t %d %s %s %v %v|%s|%v|%s|%s", h.Version, h.Repo == id, h.Issue, h.Stage, h.Base, *h.Spec, *h.WIP,
			h.Stop, h.Verified, h.Pending, h.NextStep),
			"2 true 9 developer main {42 "+hash+"} {unsaved  }|turn-limit rc=1 turns=unknown|[{1 go test ./p rc=0}]|the parser|run the parser test")
		info, err := os.Stat(file)
		check(t, err)
		equal(t, "mode", info.Mode().Perm(), os.FileMode(0o600))
		_, err = r.ReadHandoff(ctx, 9)
		check(t, err)
	})

	t.Run("AC2 an incompatible brief is refused with one word", func(t *testing.T) {
		other := SpecID{Comment: "43", Hash: hash}
		for name, c := range map[string]struct {
			now  BriefNow
			want string
		}{"spec": {BriefNow{Spec: &other}, "spec-changed"}, "hash": {BriefNow{Spec: &SpecID{"42", strings.Repeat("b", 64)}}, "spec-changed"},
			"base": {BriefNow{Base: "dev"}, "base-changed"}} {
			_, why := r.ReadBrief(ctx, 9, c.now)
			equal(t, name, why, c.want)
		}
		_, why := r.ReadBrief(ctx, 8, BriefNow{})
		equal(t, "missing", why, "none")
		data, err := os.ReadFile(file)
		check(t, err)
		for name, c := range map[string]struct{ from, to, want string }{
			"version": {`"v":2`, `"v":3`, "version"}, "repo": {`"repo":"`, `"repo":"0`, "stale"},
			"partial file": {`"stage"`, `"sta`, "stale"}, "head": {`"head":"`, `"head":"0000`, "stale"}} {
			write(t, file, strings.Replace(string(data), c.from, c.to, 1))
			_, why := r.ReadBrief(ctx, 9, BriefNow{})
			equal(t, name, why, c.want)
		}
		write(t, file, string(data))
		partial := in
		partial.WIP = WIPID{Status: WIPPartial}
		check(t, r.WriteBrief(ctx, 9, partial))
		h, why := r.ReadBrief(ctx, 9, BriefNow{})
		equal(t, "partial stays partial", h.WIP.Status+why, WIPPartial)
		saved := in
		saved.WIP = WIPID{Status: WIPSaved, Ref: "refs/talos/wip/9/developer", Commit: f.base}
		check(t, r.WriteBrief(ctx, 9, saved))
		h, _ = r.ReadBrief(ctx, 9, BriefNow{})
		equal(t, "saved identity", *h.WIP, saved.WIP)
	})

	t.Run("AC3 a brief with a secret, a control character or an oversize field is refused", func(t *testing.T) {
		check(t, r.WriteBrief(ctx, 9, in))
		before, err := os.ReadFile(file)
		check(t, err)
		bad := map[string]func(*BriefInput){
			"secret":  func(b *BriefInput) { b.Pending = "use ghp_abc" },
			"control": func(b *BriefInput) { b.Pending = "a\x1b[31mb" },
			"long":    func(b *BriefInput) { b.Pending = strings.Repeat("x", 301) },
			"stop":    func(b *BriefInput) { b.Stop = strings.Repeat("x", 201) },
			"status":  func(b *BriefInput) { b.WIP = WIPID{Status: "saved-ish"} },
			"newline": func(b *BriefInput) { b.Stop = "a\nb" },
		}
		for name, mutate := range bad {
			b := in
			mutate(&b)
			if err := r.WriteBrief(ctx, 9, b); !errors.Is(err, ErrHandoffRejected) || strings.Contains(err.Error(), "ghp_") {
				t.Errorf("%s: %v", name, err)
			}
		}
		after, err := os.ReadFile(file)
		check(t, err)
		equal(t, "the previous brief is kept", string(after), string(before))
	})
}

func TestForbiddenFiles(t *testing.T) {
	judge := func(rule ForbiddenFiles, paths ...string) string {
		forbidden, rejected := rule.Judge(paths)
		return fmt.Sprint(forbidden, rejected)
	}
	equal(t, "built in", judge(ForbiddenFiles{}, ".ENV", "d/.env.local", "a/b/x.pem", "deep/.aws/credentials", "env", "credentials-schema.json"),
		"[.ENV d/.env.local a/b/x.pem deep/.aws/credentials] []")
	equal(t, "allowed", judge(ForbiddenFiles{Allow: []string{".env.example"}}, "d/.env.example", ".env.local"), "[.env.local] []")
	equal(t, "too broad", judge(ForbiddenFiles{Allow: []string{".env.example", ".env.*"}}, ".env.example"), "[.env.example] [.env.*]")
	equal(t, "replaced", judge(ForbiddenFiles{Patterns: []string{"x[0-9]?"}, Replace: true}, ".env", "x1y", "xay"), "[x1y] []")
	equal(t, "line break", judge(ForbiddenFiles{}, "a\n.env"), "[a\n.env] []")
}

// ── Worktrees ───────────────────────────────────────────────────────────────

func reasons(preserved []Preserved) string {
	var out []string
	for _, p := range preserved {
		out = append(out, filepath.Base(p.Path)+"="+p.Reason)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func TestMissingCheckoutKeepsUnpublishedTip(t *testing.T) {
	f := newFixture(t)
	r := f.open(f.main)
	path, err := r.Create(t.Context(), 12, "feat/issue-12-local")
	check(t, err)
	write(t, path+"/work", "unpublished")
	tip := f.commit(path, "work")
	check(t, os.RemoveAll(path))
	result, err := r.Remove(t.Context(), 12)
	check(t, err)
	if len(result.Removed) != 0 || len(result.Preserved) != 1 || result.Preserved[0].Reason != "unpushed" {
		t.Fatalf("missing checkout: %+v", result)
	}
	equal(t, "unpublished tip", f.git(f.main, "rev-parse", "refs/heads/feat/issue-12-local"), tip)
}

func TestRemovePreservesWork(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	r := f.open(f.main)
	path, err := r.Create(ctx, 12, "feat/issue-12-demo")
	check(t, err)
	equal(t, "path", path, f.main+"/.talos/worktrees/feat-issue-12-demo")
	equal(t, "the tag is ignored", f.git(path, "status", "--porcelain"), "")
	check(t, f.open(f.l1).Tag(ctx, 12))
	if err := r.Tag(ctx, 12); err == nil {
		t.Error("the main worktree was tagged")
	}
	remove := func() string {
		t.Helper()
		result, err := r.Remove(ctx, 12)
		check(t, err)
		return fmt.Sprintf("%d %s", len(result.Removed), reasons(result.Preserved))
	}
	write(t, f.l1+"/scratch", "s")
	write(t, path+"/work", "w")
	equal(t, "dirty", remove(), "0 feat-issue-12-demo=dirty l1=dirty")
	tip := f.commit(path, "work")
	check(t, os.Remove(f.l1+"/scratch"))
	equal(t, "unpushed", remove(), "1 feat-issue-12-demo=unpushed")
	equal(t, "still there", f.git(path, "rev-parse", "HEAD"), tip)
	f.git(path, "push", "-q", "-u", "origin", "HEAD")
	stage := startSleep(t)
	_, err = f.open(path).RecordStage(ctx, stage.Process.Pid)
	check(t, err)
	equal(t, "in use", remove(), fmt.Sprintf("0 feat-issue-12-demo=claimed pgid=%d", stage.Process.Pid))
	killGroup(stage)
	equal(t, "clean and pushed", remove(), "1 ")
	equal(t, "its branch", f.refs("refs/heads/feat"), "")
	equal(t, "again", remove(), "0 ")
}

func TestSweep(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	r := f.open(f.main)
	sweep := func(opts SweepOptions, open ...int) SweepResult {
		t.Helper()
		result, err := r.Sweep(ctx, open, opts)
		check(t, err)
		return result
	}
	check(t, f.open(f.l1).Tag(ctx, 30))
	write(t, f.l2+"/scratch", "s")
	f.provider.open = []string{issueBranch}
	result := sweep(SweepOptions{}, 30)
	equal(t, "protected and unmanaged", reasons(result.Preserved), "l1=open l2=unmanaged")
	equal(t, "an open pull request's branch", len(result.Branches), 0)
	f.provider.open, f.provider.err = nil, errors.New("offline")
	result = sweep(SweepOptions{}, 30)
	equal(t, "nobody can say", result.BranchesUnread && len(result.Branches) == 0, true)
	f.provider.err = nil

	// A squash merge is known by its exact head only.
	f.git(f.main, "branch", "fix/issue-31-s", "main")
	f.git(f.main, "checkout", "-q", "fix/issue-31-s")
	write(t, f.main+"/s", "s")
	squashed := f.commit(f.main, "squashed")
	f.git(f.main, "checkout", "-q", "main")
	f.provider.merged = []PullRequest{{Branch: "fix/issue-31-s", Head: f.base}}
	equal(t, "published or merged at another commit", fmt.Sprint(sweep(SweepOptions{}, 30).Branches), "[]")
	f.provider.merged[0].Head = squashed
	equal(t, "merged at its tip", fmt.Sprint(sweep(SweepOptions{}, 30).Branches), "[fix/issue-31-s]")

	path, err := r.Create(ctx, 32, "feat/issue-32-local")
	check(t, err)
	write(t, path+"/scratch", "unpublished")
	result = sweep(SweepOptions{})
	equal(t, "dirty managed checkout", lexists(path+"/scratch"), true)
	equal(t, "unrelated checkouts", lexists(f.l1) && lexists(f.l2), true)
	equal(t, "no removals", len(result.Removed), 0)
	check(t, os.Remove(path+"/scratch"))
	f.provider.open = []string{"fix/issue-32-other"}
	equal(t, "another PR for same issue", len(sweep(SweepOptions{}).Removed), 0)
	f.provider.open = nil
	f.provider.err = errors.New("unavailable")
	equal(t, "unknown PRs", sweep(SweepOptions{}).BranchesUnread && lexists(path), true)
	f.provider.err = nil
	equal(t, "only the clean Talos checkout", len(sweep(SweepOptions{}).Removed), 1)
	equal(t, "clean checkout removed", lexists(path), false)
	f.home("one")
	f.home("two")
	equal(t, "several lanes", sweep(SweepOptions{}).LanesShared, true)
}

func TestPullRequestWorktrees(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.provider.head = issueBranch
	r := f.open(f.main)
	path, err := r.PRWorktree(ctx, 9, 1)
	check(t, err)
	equal(t, "its branch", f.git(path, "symbolic-ref", "--short", "HEAD"), issueBranch)
	equal(t, "the main checkout stays clean", f.git(f.main, "status", "--porcelain"), "")
	same, err := r.PRWorktree(ctx, 9, 1)
	check(t, err)
	equal(t, "reused", same, path)

	fix := f.open(f.l1)
	free := func(leased bool) string {
		t.Helper()
		hold, err := fix.FreePRBranch(ctx, 9, 1, leased)
		check(t, err)
		return hold.State + ":" + hold.Why
	}
	equal(t, "leased", free(true), "held:leased")
	write(t, path+"/new", "n")
	equal(t, "dirty", free(false), "held:dirty")
	f.commit(path, "local")
	equal(t, "unpushed", free(false), "held:unpushed")
	f.git(path, "push", "-q", "origin", issueBranch)
	equal(t, "idle and pushed", free(false), "freed:")
	equal(t, "nobody has it", free(false), "free:")
	equal(t, "the directory", lexists(path), false)
}

func TestToBase(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	r := f.open(f.l1)
	back := func(issue int, landed string) string {
		t.Helper()
		result, err := r.ToBase(ctx, issue, landed)
		check(t, err)
		return result.State + ":" + result.Reason + ":" + result.KeptBranch
	}
	f.git(f.l1, "checkout", "-q", issueBranch)
	tip := f.git(f.l1, "rev-parse", "HEAD")
	equal(t, "another issue's branch", back(8, ""), "kept::")
	write(t, f.l1+"/f", "x\n")
	equal(t, "dirty", back(9, ""), "failed:dirty:"+issueBranch)
	f.git(f.l1, "checkout", "-q", "f")
	// main is checked out in the main worktree, so this one is detached at it.
	equal(t, "not the merged head", back(9, f.base), "returned::"+issueBranch)
	equal(t, "at the base", f.state(f.l1), "|"+f.base+"||")
	f.git(f.l1, "checkout", "-q", issueBranch)
	equal(t, "the merged head", back(9, tip), "returned::")
	equal(t, "the branch", f.refs("refs/heads/fix"), "")

	write(t, f.l1+"/lost", "l")
	lost := f.commit(f.l1, "on no branch")
	result, err := r.ToBase(ctx, 9, "")
	check(t, err)
	equal(t, "a commit that no ref had", f.git(f.main, "rev-parse", result.Saved), lost)
}

func TestDocs(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.provider.head = issueBranch
	r := f.open(f.l1)
	write(t, f.l1+"/README.md", "doc")
	if _, err := r.CommitDocs(ctx, 1, "", "README.md"); err == nil {
		t.Error("docs were committed off the pull request's branch")
	}
	check(t, os.Remove(f.l1+"/README.md"))
	f.git(f.l1, "checkout", "-q", issueBranch)
	write(t, f.l1+"/before", "b")
	check(t, r.WriteBaseline(ctx, 9))
	check(t, r.DocsPushed(ctx, issueBranch, "", false))
	write(t, f.l1+"/README.md", "doc")
	if err := r.DocsPushed(ctx, issueBranch, "", false); err == nil {
		t.Error("a new file was not noticed")
	}
	write(t, f.l1+"/x.pem", "k")
	check(t, os.Symlink("README.md", f.l1+"/link.md"))
	for _, file := range []string{"x.pem", "link.md", "../outside", "none", "."} {
		if _, err := r.CommitDocs(ctx, 1, "", file); err == nil {
			t.Errorf("%s was committed", file)
		}
		equal(t, "the index after a refusal", f.git(f.l1, "diff", "--cached", "--name-only"), "")
	}
	commit, err := r.CommitDocs(ctx, 1, "", "README.md")
	check(t, err)
	equal(t, "pushed", f.git(f.root+"/o.git", "rev-parse", issueBranch), commit)
	equal(t, "message", f.git(f.l1, "log", "-1", "--format=%s"), "docs: update docs (#1)")
	check(t, os.Remove(f.l1+"/x.pem"))
	check(t, os.Remove(f.l1+"/link.md"))
	check(t, r.DocsPushed(ctx, issueBranch, "", false))
}

// A deleted branch is named with the commit that brings it back, as git does.
func TestDeletedBranchesAreNamed(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	path := f.root + "/extra"
	f.git(f.main, "worktree", "add", "-q", "-b", "feat/issue-31-x", path, "origin/main")
	check(t, f.open(path).Tag(ctx, 31))
	f.git(path, "push", "-q", "-u", "origin", "feat/issue-31-x")
	short := f.git(path, "rev-parse", "--short", "HEAD")
	result, err := f.open(f.main).Remove(ctx, 31)
	check(t, err)
	equal(t, "removed", len(result.Removed), 1)
	equal(t, "deleted", strings.Join(result.Deleted, "|"), "Deleted branch feat/issue-31-x (was "+short+").")

	f.git(f.l1, "checkout", "-q", issueBranch)
	short = f.git(f.l1, "rev-parse", "--short", "HEAD")
	back, err := f.open(f.l1).ToBase(ctx, 9, f.git(f.l1, "rev-parse", "HEAD"))
	check(t, err)
	equal(t, "after the merge", back.State+" "+back.Deleted, "returned Deleted branch "+issueBranch+" (was "+short+").")
}

// #1756: a pushed developer fix (or a QA checkout, or a CI wait) leaves the
// lane on the PR branch. The lane is returned to origin's base only when it is
// clean and wholly pushed; then the next stage gets its own PR worktree. Dirty
// or unpushed work, a person's checkout and a sibling's branch are left alone.
func TestReleasePRBranchAfterPushedFix(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.provider.head = issueBranch
	lane := f.home("one")
	r := f.open(lane)
	f.git(f.l2, "checkout", "-q", "-b", "feat/issue-8-sibling")
	sibling := f.state(f.l2)
	release := func() string {
		t.Helper()
		hold, err := r.ReleasePRBranch(ctx, 1)
		check(t, err)
		return hold.State + ":" + hold.Why
	}
	equal(t, "not on the branch", release(), "free:")

	f.git(lane, "checkout", "-q", issueBranch) // the developer pushed its fix from here
	write(t, lane+"/f", "edited\n")
	equal(t, "dirty", release(), "held:dirty")
	equal(t, "dirty work kept", f.git(lane, "symbolic-ref", "--short", "HEAD")+":"+f.git(lane, "diff", "--name-only"), issueBranch+":f")
	f.git(lane, "checkout", "-q", "--", "f")
	write(t, lane+"/g", "local\n")
	f.git(lane, "add", "g")
	f.git(lane, "commit", "-qm", "not pushed")
	local := f.git(lane, "rev-parse", "HEAD")
	equal(t, "unpushed", release(), "held:unpushed")
	equal(t, "unpushed commit kept", f.git(lane, "rev-parse", "HEAD"), local)
	f.git(lane, "reset", "-q", "--hard", "origin/"+issueBranch)

	equal(t, "clean and pushed", release(), "freed:")
	equal(t, "detached at origin's base", strings.HasPrefix(f.state(lane), "|"+f.base+"|"), true)
	equal(t, "the branch is kept", f.git(lane, "rev-parse", "--verify", "-q", "refs/heads/"+issueBranch), f.git(lane, "rev-parse", "origin/"+issueBranch))
	equal(t, "a restart finds it free", release(), "free:")
	equal(t, "the sibling is untouched", f.state(f.l2), sibling)

	docs, err := r.PRWorktree(ctx, 9, 1)
	check(t, err)
	if realPath(docs) == realPath(lane) {
		t.Fatal("the next stage got the driver's checkout")
	}

	f.git(f.main, "checkout", "-q", "-b", "fix/issue-9-mine", "origin/main")
	f.provider.head = "fix/issue-9-mine"
	hold, err := f.open(f.main).ReleasePRBranch(ctx, 1)
	check(t, err)
	equal(t, "a person's checkout", hold.State+":"+hold.Why, "held:not-a-lane")
	equal(t, "still on it", f.git(f.main, "symbolic-ref", "--short", "HEAD"), "fix/issue-9-mine")
}

// #1687, #1692: a lane creator that died right after `git worktree add`, or
// with only the folder made, left a folder no claim reused or removed. The next
// creation removes such a folder when that loses nothing, and keeps any that
// holds work: changes, a commit origin lacks, or a name that is not ours.
func TestAbandonedLaneFolderIsRemoved(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	lanesDir := f.root + "/lanes"
	check(t, os.MkdirAll(lanesDir, 0o755))
	f.git(f.main, "worktree", "add", "-q", "--detach", lanesDir+"/m-lane-1", "origin/main")
	check(t, os.Mkdir(lanesDir+"/m-lane-2", 0o755))
	f.git(f.main, "worktree", "add", "-q", "--detach", lanesDir+"/m-lane-3", "origin/main")
	write(t, lanesDir+"/m-lane-3/wip.txt", "unsaved\n")
	f.git(f.main, "worktree", "add", "-q", "--detach", lanesDir+"/m-lane-4", "origin/main")
	write(t, lanesDir+"/m-lane-4/f", "local\n")
	f.commit(lanesDir+"/m-lane-4", "local only")
	f.git(f.main, "worktree", "add", "-q", "--detach", lanesDir+"/m-lane-x", "origin/main")

	r := f.open(f.main)
	lane, err := r.ClaimLane(ctx, ClaimRequest{})
	check(t, err)
	equal(t, "the new lane takes the freed number", lane.Path, lanesDir+"/m-lane-1")
	equal(t, "a lane home", isLaneHome(lane.Path), true)
	equal(t, "the empty folder", lexists(lanesDir+"/m-lane-2"), false)
	equal(t, "uncommitted work kept", isRegular(lanesDir+"/m-lane-3/wip.txt"), true)
	equal(t, "a local commit kept", f.git(lanesDir+"/m-lane-4", "log", "-1", "--format=%s"), "local only")
	equal(t, "another name kept", isRegular(lanesDir+"/m-lane-x/.git"), true)
	check(t, lane.Release(ctx))
}

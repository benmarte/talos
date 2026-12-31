package lanes

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// lanes (tests/retired-audit.tsv names each one), with the same inputs and
// expected outcomes.

// test-checkpoint-baseline-1116.sh AC1-AC4 (#1116): a checkpoint stages the
// stage's own work, a tracked deletion and a new file whose name has a space,
// and leaves the untracked files that predate the stage. With no baseline, or
// the baseline of another checkout, it stages everything as before; a baseline
// it cannot read is not "no baseline": nothing is staged.
func TestRetiredICheckpointLeavesWhatPredatesTheStage(t *testing.T) {
	ctx := context.Background()
	committed := func(f *fixture) string {
		return f.git(f.l1, "show", "--name-only", "--format=", "HEAD")
	}
	baseline := func(f *fixture, r *Repo) string {
		dir, err := r.StateDir(ctx)
		check(t, err)
		return filepath.Join(dir, "handoff", "9.baseline")
	}

	f := newFixture(t)
	r := f.open(f.l1)
	f.git(f.l1, "checkout", "-q", issueBranch)
	write(t, f.l1+"/old one", "o")
	write(t, f.l1+"/old two", "o")
	check(t, r.WriteBaseline(ctx, 9))
	write(t, f.l1+"/new file", "n")
	check(t, os.Remove(f.l1+"/del"))
	result, err := r.Checkpoint(ctx, 9, CheckpointOptions{Local: true})
	check(t, err)
	equal(t, "AC1/AC2 committed", committed(f), "del\nnew file")
	equal(t, "AC1 left", strings.Join(result.Left, ","), "old one,old two")

	f = newFixture(t)
	r = f.open(f.l1)
	f.git(f.l1, "checkout", "-q", issueBranch)
	write(t, f.l1+"/stray", "s")
	_, err = r.Checkpoint(ctx, 9, CheckpointOptions{Local: true})
	check(t, err)
	equal(t, "AC3 no baseline stages everything", committed(f), "stray")

	f = newFixture(t)
	r = f.open(f.l1)
	f.git(f.l1, "checkout", "-q", issueBranch)
	write(t, f.l1+"/stray", "s")
	check(t, r.WriteBaseline(ctx, 9))
	check(t, os.WriteFile(baseline(f, r), []byte(f.l2+"\x00stray\x00"), 0o600))
	_, err = r.Checkpoint(ctx, 9, CheckpointOptions{Local: true})
	check(t, err)
	equal(t, "AC4 another checkout's baseline is ignored", committed(f), "stray")

	f = newFixture(t)
	r = f.open(f.l1)
	f.git(f.l1, "checkout", "-q", issueBranch)
	head := f.git(f.l1, "rev-parse", "HEAD")
	check(t, r.WriteBaseline(ctx, 9))
	check(t, os.WriteFile(baseline(f, r), []byte("not a baseline"), 0o600))
	write(t, f.l1+"/work", "w")
	if _, err := r.Checkpoint(ctx, 9, CheckpointOptions{Local: true}); err == nil || !strings.Contains(err.Error(), "nothing is staged") {
		t.Errorf("an unreadable baseline: %v", err)
	}
	equal(t, "AC2 nothing staged or committed", f.git(f.l1, "diff", "--cached", "--name-only")+f.git(f.l1, "rev-parse", "HEAD"), head)
}

// test-cloud-session.sh AC5 (#618): a push the remote refuses for want of
// access (as a cloud session's git proxy answers for a branch it may not
// write) keeps the commit and is told apart from any other failed push.
func TestRetiredIRefusedPushIsDenied(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	r := f.open(f.l1)
	f.git(f.l1, "checkout", "-q", issueBranch)
	hook := filepath.Join(f.root, "o.git", "hooks", "pre-receive")
	check(t, os.MkdirAll(filepath.Dir(hook), 0o755))
	check(t, os.WriteFile(hook, []byte("#!/bin/sh\necho 'Permission to acme/widget.git denied to session-bot.' >&2\nexit 1\n"), 0o755))
	write(t, f.l1+"/work", "w")
	result, err := r.Checkpoint(ctx, 9, CheckpointOptions{})
	if !errors.Is(err, ErrPushFailed) || !result.Denied || result.Pushed || result.Commit == "" {
		t.Errorf("a refused push: %+v, %v", result, err)
	}
	equal(t, "the commit is kept", f.git(f.l1, "rev-parse", "HEAD"), result.Commit)

	check(t, os.WriteFile(hook, []byte("#!/bin/sh\necho 'disk full' >&2\nexit 1\n"), 0o755))
	write(t, f.l1+"/more", "m")
	if result, err := r.Checkpoint(ctx, 9, CheckpointOptions{}); !errors.Is(err, ErrPushFailed) || result.Denied {
		t.Errorf("another failed push read as denied: %+v, %v", result, err)
	}
}

// test-lane-marker-exclude.sh (#1318): the lane markers are excluded through
// info/exclude like .talos/. AC4: a checkpoint in a new worktree commits the
// other new file and neither marker, and git status lists neither. AC7: the
// default call appends exactly the three lines once, a second call appends
// nothing, no .gitignore is made, and an exclude without a final newline keeps
// its last rule on its own line. AC8: an explicit pattern appends only itself.
func TestRetiredILaneMarkersAreExcluded(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	path, err := f.open(f.main).Create(ctx, 12, "fix/issue-12-demo")
	check(t, err)
	write(t, path+"/.talos-lane-home", "")
	write(t, path+"/.talos-lane-auto", "")
	write(t, path+"/feature.txt", "work\n")
	_, err = f.open(path).Checkpoint(ctx, 12, CheckpointOptions{Local: true})
	check(t, err)
	equal(t, "AC4 committed", f.git(path, "show", "--name-only", "--format=", "HEAD"), "feature.txt")
	if status := f.git(path, "status", "--porcelain"); strings.Contains(status, ".talos-lane-") {
		t.Errorf("AC4 git status lists a marker: %q", status)
	}

	f = newFixture(t)
	r := f.open(f.main)
	exclude := filepath.Join(f.main, ".git", "info", "exclude")
	before, err := os.ReadFile(exclude)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	check(t, r.ignoreInTree(ctx))
	check(t, r.ignoreInTree(ctx))
	after, err := os.ReadFile(exclude)
	check(t, err)
	equal(t, "AC7 appended once", strings.TrimPrefix(string(after), string(before)), ".talos/\n.talos-lane-home\n.talos-lane-auto\n")
	if _, err := os.Stat(filepath.Join(f.main, ".gitignore")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("AC7 a .gitignore was made: %v", err)
	}
	check(t, os.WriteFile(exclude, []byte(".env"), 0o644))
	check(t, r.ignoreInTree(ctx))
	after, err = os.ReadFile(exclude)
	check(t, err)
	equal(t, "AC7 no final newline", string(after), ".env\n.talos/\n.talos-lane-home\n.talos-lane-auto\n")

	f = newFixture(t)
	r = f.open(f.main)
	exclude = filepath.Join(f.main, ".git", "info", "exclude")
	before, err = os.ReadFile(exclude)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	check(t, r.ignoreInTree(ctx, ".talos-lane-claim"))
	after, err = os.ReadFile(exclude)
	check(t, err)
	equal(t, "AC8 one pattern", strings.TrimPrefix(string(after), string(before)), ".talos-lane-claim\n")

	// AC5: this repository tracks neither marker.
	equal(t, "AC5 tracked markers", f.git("../..", "ls-files", "--", ".talos-lane-home", ".talos-lane-auto"), "")
}

// test-lane-refill.sh (allow-list and handover): the stop lines the shell test
// fed the refill allow-list, with the state and reason it expected; a commit
// left on a branch the stage has left holds the lane; and pushed work whose sha
// a rebase replaced, or a head that was only visited, does not.
func TestRetiredILaneRefillAllowListAndHandover(t *testing.T) {
	for _, tt := range [][2]string{
		{"action=wait reason=blocked issue=21 on=issue", "parked:blocked"},
		{"action=ask-owner issue=23 question=is reason=cap right", "parked:ask-owner"},
		{"action=wait reason=lease retry_after_s=600", "parked:lease"},
		{"action=wait reason=none", "parked:none"},
		{"verdict=wait reason=ci-rerun", "parked:ci-rerun"},
		{"verdict=wait reason=base-synced", "parked:base-synced"},
		{"action=wait reason=cap", ":"},
		{"verdict=block", ":"},
		{"verdict=block reason=max-fix-attempts issue=21 count=3 max=3", ":"},
		{"verdict=block reason=record-failed", ":"},
		{"verdict=ask-owner reason=budget-exceeded", ":"},
		{"reason=test-budget pr=12 issue=21", ":"},
	} {
		state, why := RefillOutcome(tt[0])
		equal(t, tt[0], string(state)+":"+why, tt[1])
	}

	ctx := context.Background()
	side := func(f *fixture, dir string) string {
		return f.git(dir, "commit-tree", "-m", "side", "-p", "refs/remotes/origin/main", "refs/remotes/origin/main^{tree}")
	}
	for name, c := range map[string]struct {
		stage func(f *fixture, dir string)
		want  string
	}{
		"left branch": {func(f *fixture, dir string) {
			f.git(dir, "checkout", "-q", "-b", "fix/left")
			write(t, dir+"/work.txt", "work\n")
			f.commit(dir, "left")
			f.git(dir, "checkout", "-q", "--detach", "refs/remotes/origin/main")
		}, "0:finished:unfinished-work"},
		"pushed, then rebased": {func(f *fixture, dir string) {
			write(t, dir+"/moved.txt", "moved\n")
			old := f.commit(dir, "moved")
			f.git(dir, "update-ref", "refs/remotes/origin/fix/p", "HEAD")
			f.git(dir, "checkout", "-q", "--detach", "refs/remotes/origin/main")
			f.git(dir, "checkout", "-q", "--no-track", "-b", "fix/p", "refs/remotes/origin/fix/p")
			f.git(dir, "rebase", "-q", "--onto", side(f, dir), "refs/remotes/origin/main")
			if f.git(dir, "rev-parse", "HEAD") == old {
				t.Fatal("the rebase kept the sha")
			}
			f.git(dir, "update-ref", "refs/remotes/origin/fix/p", "HEAD")
			f.git(dir, "checkout", "-q", "--detach", "refs/remotes/origin/main")
		}, "9:finished:merged"},
		"taken onto a branch, then rebased": {func(f *fixture, dir string) {
			write(t, dir+"/moved.txt", "moved\n")
			old := f.commit(dir, "moved")
			f.git(dir, "checkout", "-q", "-b", "fix/t")
			f.git(dir, "rebase", "-q", "--onto", side(f, dir), "refs/remotes/origin/main")
			if f.git(dir, "rev-parse", "HEAD") == old {
				t.Fatal("the rebase kept the sha")
			}
			f.git(dir, "update-ref", "refs/remotes/origin/fix/t", "HEAD")
			f.git(dir, "checkout", "-q", "--detach", "refs/remotes/origin/main")
		}, "9:finished:merged"},
		"only visited": {func(f *fixture, dir string) {
			write(t, dir+"/moved.txt", "moved\n")
			f.commit(dir, "moved")
			f.git(dir, "update-ref", "refs/remotes/origin/fix/v", "HEAD")
			f.git(dir, "checkout", "-q", "--detach", side(f, dir))
			f.git(dir, "checkout", "-q", "--detach", "refs/remotes/origin/main")
		}, "9:finished:merged"},
	} {
		f := newFixture(t)
		since := time.Now().Add(-time.Second)
		lane, err := f.open(f.main).ClaimLane(ctx, ClaimRequest{})
		check(t, err)
		queue, err := ParseRefill("21,9")
		check(t, err)
		c.stage(f, lane.Path)
		step, err := lane.NextIssue(ctx, &queue, "merged pr=1", 1, 5, since)
		check(t, err)
		equal(t, name, fmt.Sprintf("%d:%s:%s", step.Next, step.State, step.Why), c.want)
		check(t, lane.Release(ctx))
	}
}

// test-lock-empty-pid-reclaim.sh AC4 (#1011) and test-lock-gate-orphan.sh
// (#1105): a stale reclaim gate is cleared by one waiter only, and a waiter
// never removes a gate that is not the stale one it read: a gate another
// reclaimer has taken since (fresh, or with another token) stays, and so does a
// gate whose clear another waiter has already claimed. Nothing is left behind.
func TestRetiredIStaleGateHasOneClearer(t *testing.T) {
	stale := func(t *testing.T) string {
		t.Helper()
		gate := lockDir(filepath.Join(t.TempDir(), "r")) + ".reclaim"
		write(t, gate, "1:2-3\n")
		age(t, gate)
		return gate
	}
	left := func(t *testing.T, gate string) []string {
		t.Helper()
		files, err := filepath.Glob(gate + "*")
		check(t, err)
		return files
	}

	gate := stale(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	clears := 0
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if clearStaleGate(gate) {
				mu.Lock()
				clears++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	equal(t, "AC4 waiters that cleared the stale gate", strconv.Itoa(clears), "1")
	equal(t, "AC4 files left", strings.Join(left(t, gate), ","), "")

	gate = stale(t)
	write(t, gate, "4:5-6\n") // taken since: fresh, with another token
	equal(t, "a fresh gate cleared", fmt.Sprint(clearStaleGate(gate)), "false")
	equal(t, "a fresh gate kept", read(t, gate), "4:5-6\n")

	gate = stale(t)
	write(t, gate+".clear.1_2_3.0", "1\n") // another waiter is clearing it
	equal(t, "a claimed clear repeated", fmt.Sprint(clearStaleGate(gate)), "false")
	equal(t, "the gate under another clearer kept", read(t, gate), "1:2-3\n")
}

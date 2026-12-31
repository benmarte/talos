package lanes

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// test-run-lane-claim.sh AC3 (#1217): a lane home is this repository when it
// shares the git common dir or the origin URL, so a separate clone of the same
// origin is claimed; a clone of another origin is skipped as other-repo and
// left as it is.
func TestRetiredJ_LaneHomeOfTheSameOriginIsClaimed(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	r := f.open(f.main)
	check(t, os.MkdirAll(f.root+"/lanes", 0o755))
	clone := f.root + "/lanes/clone"
	f.git(f.root, "clone", "-q", f.root+"/o.git", clone)
	write(t, clone+"/"+homeMarker, "")
	lane, err := r.ClaimLane(ctx, ClaimRequest{Dir: clone})
	if err != nil {
		t.Fatalf("a clone of the same origin: %s", skipReasons(err))
	}
	check(t, lane.Release(ctx))

	f.git(f.root, "init", "-q", "--bare", "other.git")
	other := f.root + "/lanes/other"
	f.git(f.root, "clone", "-q", f.root+"/other.git", other)
	write(t, other+"/"+homeMarker, "")
	_, err = r.ClaimLane(ctx, ClaimRequest{Dir: other})
	equal(t, "a clone of another origin", skipReasons(err), "other-repo")
	equal(t, "its claim", lexists(other+"/"+claimName), false)
}

// test-run-lane-lifecycle.sh AC6 and AC7 (#1309): a free hand-marked home is
// claimed before any auto lane is created, and a MaxLanes below 1 caps creation
// at 4: with three auto lanes held the fourth is <repo>-lane-4, and a fifth is
// refused without creating anything.
func TestRetiredJ_HandHomeFirstAndLaneCapBelowOneIsFour(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	hand := f.home("hand")
	lane, err := f.open(f.main).ClaimLane(ctx, ClaimRequest{})
	check(t, err)
	equal(t, "the free hand-marked home", lane.Path, hand)
	equal(t, "no auto lane is created", lexists(f.root+"/lanes/m-lane-1"), false)
	check(t, lane.Release(ctx))
	check(t, os.WriteFile(hand+"/f", []byte("changed\n"), 0o644)) // dirty: skipped from now on

	r, err := Open(ctx, f.main, Options{LanesDir: f.root + "/lanes", MaxLanes: 0, Provider: &f.provider, Forbidden: f.forbidden})
	check(t, err)
	var held []*Lane
	for n := 1; n <= 4; n++ {
		lane, err := r.ClaimLane(ctx, ClaimRequest{})
		if err != nil {
			t.Fatalf("auto lane %d under a limit of 4: %v", n, err)
		}
		equal(t, "lane path", lane.Path, f.root+"/lanes/m-lane-"+string(rune('0'+n)))
		equal(t, "auto", lane.Auto, true)
		held = append(held, lane)
	}
	_, err = r.ClaimLane(ctx, ClaimRequest{})
	var none *NoLaneError
	if !errors.As(err, &none) || none.Create == nil {
		t.Errorf("a fifth lane over the limit of 4: %v", err)
	}
	equal(t, "no fifth lane", lexists(f.root+"/lanes/m-lane-5"), false)
	for _, lane := range held {
		check(t, lane.Release(ctx))
	}
}

// test-run-lane-lifecycle.sh AC20: an auto lane whose creator stopped before
// writing .talos-lane-home is recovered even at the cap: it is claimed and the
// missing marker is completed, instead of a no-free-lane answer.
func TestRetiredJ_InterruptedAutoLaneIsRecoveredAtTheCap(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	check(t, os.MkdirAll(f.root+"/lanes", 0o755))
	path := f.root + "/lanes/m-lane-1"
	f.git(f.main, "worktree", "add", "-q", "--detach", path, "origin/main")
	write(t, path+"/"+autoMarker, "")
	r, err := Open(ctx, f.main, Options{LanesDir: f.root + "/lanes", MaxLanes: 1, Provider: &f.provider, Forbidden: f.forbidden})
	check(t, err)
	lane, err := r.ClaimLane(ctx, ClaimRequest{})
	if err != nil {
		t.Fatalf("the interrupted lane at the cap: %v", err)
	}
	equal(t, "the interrupted lane", lane.Path, path)
	equal(t, "the home marker is completed", isLaneHome(path), true)
	check(t, lane.Release(ctx))
}

// test-pr-worktree-exclude.sh (#1323): pr-worktree's info/exclude append ends
// an unterminated last line first, so /.talos/worktrees/ can never merge onto
// the user's final rule. That rule keeps working, the new worktree is ignored
// by the main checkout (check-ignore, status, add -A), and a terminated file
// gets exactly one /.talos/worktrees/ line and nothing else.
func TestRetiredJ_PRWorktreeExcludeKeepsTheLastRule(t *testing.T) {
	for _, terminated := range []bool{false, true} {
		f := newFixture(t)
		ctx := context.Background()
		f.provider.head = issueBranch
		exclude := filepath.Join(f.main, ".git", "info", "exclude")
		before := "# mine\n*.local\nmy-rule"
		if terminated {
			before += "\n"
		}
		write(t, exclude, before)
		path, err := f.open(f.main).PRWorktree(ctx, 9, 1)
		check(t, err)
		if !strings.HasPrefix(path, f.main+"/.talos/worktrees/") {
			t.Fatalf("terminated=%v: worktree at %s", terminated, path)
		}
		after := read(t, exclude)
		lines := strings.Split(strings.TrimSuffix(after, "\n"), "\n")
		if !strings.HasPrefix(after, "# mine\n*.local\nmy-rule\n") || strings.Count(after, "/.talos/worktrees/") != 1 || !strings.HasSuffix(after, "\n") {
			t.Errorf("terminated=%v: exclude is %q", terminated, after)
		}
		for _, line := range lines {
			if strings.Contains(line, "my-rule") && line != "my-rule" {
				t.Errorf("terminated=%v: the last rule merged into %q", terminated, line)
			}
		}
		// The worktree's own tag adds Talos's per-checkout patterns to the
		// shared file as well; nothing else may appear, each once.
		added := map[string]int{}
		for _, line := range lines[3:] {
			added[line]++
		}
		for _, want := range []string{"/.talos/worktrees/", ".talos/", homeMarker, autoMarker} {
			if added[want] != 1 {
				t.Errorf("terminated=%v: %q appended %d times in %q", terminated, want, added[want], after)
			}
			delete(added, want)
		}
		if len(added) != 0 {
			t.Errorf("terminated=%v: other lines appended: %v", terminated, added)
		}
		write(t, filepath.Join(f.main, "my-rule"), "x\n")
		if _, err := f.tryGit(f.main, "check-ignore", "-q", "my-rule"); err != nil {
			t.Errorf("terminated=%v: the user's last rule stopped working: %v", terminated, err)
		}
		check(t, os.Remove(filepath.Join(f.main, "my-rule")))
		if _, err := f.tryGit(f.main, "check-ignore", "-q", path); err != nil {
			t.Errorf("terminated=%v: the worktree is not ignored: %v", terminated, err)
		}
		equal(t, "status", f.git(f.main, "status", "--porcelain"), "")
		f.git(f.main, "add", "-A")
		equal(t, "staged", f.git(f.main, "diff", "--cached", "--name-only"), "")
	}
}

// Ported from tests/test-runstate-not-committable.sh AC1 (#517): a local
// checkpoint's handoff lands under <git common dir>/talos/handoff, outside
// every checked-out tree (directories 0700, the file 0600), so no path named
// .talos appears, both checkouts stay clean and `git add -A && git commit`
// finds nothing of Talos's to commit.
func TestRetiredJ_RunStateLivesOutsideEveryTree(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.git(f.l1, "checkout", "-q", issueBranch)
	r := f.open(f.l1)
	check(t, r.WriteBaseline(ctx, 9))
	stage := "developer"
	if _, err := r.Checkpoint(ctx, 9, CheckpointOptions{Local: true, Update: HandoffUpdate{Stage: &stage, CriteriaRemaining: []int{2}}}); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(f.main, ".git", "talos")
	for path, want := range map[string]os.FileMode{state: 0o700, state + "/handoff": 0o700, state + "/handoff/9.json": 0o600} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v, want mode %o", path, err, want)
			continue
		}
	}
	for _, dir := range []string{f.main, f.l1} {
		check(t, filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() && d.Name() == ".git" {
				return filepath.SkipDir
			}
			if err == nil && d.Name() == ".talos" {
				t.Errorf("run state reached the tree: %s", path)
			}
			return err
		}))
		equal(t, "status in "+dir, f.git(dir, "status", "--porcelain"), "")
	}
	head := f.git(f.l1, "rev-parse", "HEAD")
	f.git(f.l1, "add", "-A")
	if out, err := f.tryGit(f.l1, "commit", "-qm", "everything"); err == nil {
		t.Errorf("git add -A && git commit found something to commit: %s", out)
	}
	equal(t, "HEAD unchanged", f.git(f.l1, "rev-parse", "HEAD"), head)
}

// Ported from tests/test-runstate-not-committable.sh AC4, AC5 (#517): the
// in-tree .talos/env a tag writes is ignored through info/exclude before the
// write, never through a .gitignore; the exclude gains exactly .talos/ and the
// two lane markers once, a second tag adds nothing, and the worktree stays
// clean. A tracked .talos/ file in the repository stays tracked and untouched.
func TestRetiredJ_InTreeStateSelfIgnoresThroughInfoExclude(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	write(t, f.main+"/.talos/tracked.json", "{\"mine\":true}\n")
	f.git(f.main, "add", "-f", ".talos/tracked.json")
	f.commit(f.main, "a tracked .talos file")
	f.git(f.l1, "checkout", "-q", "--detach", f.git(f.main, "rev-parse", "HEAD"))
	exclude := filepath.Join(f.main, ".git", "info", "exclude")
	before := ""
	if data, err := os.ReadFile(exclude); err == nil {
		before = string(data)
	}
	for range 2 {
		check(t, f.open(f.l1).Tag(ctx, 9))
	}
	if _, err := os.Stat(f.l1 + "/.talos/env"); err != nil {
		t.Fatalf("the tag wrote no .talos/env: %v", err)
	}
	after := read(t, exclude)
	if !strings.HasPrefix(after, before) {
		t.Fatalf("the exclude was rewritten, not appended to: %q -> %q", before, after)
	}
	added := strings.Split(strings.TrimSuffix(strings.TrimPrefix(after, before), "\n"), "\n")
	if want := []string{".talos/", homeMarker, autoMarker}; strings.Join(added, "|") != strings.Join(want, "|") {
		t.Errorf("two tags appended %q, want %q exactly once", added, want)
	}
	if _, err := f.tryGit(f.l1, "check-ignore", "-q", ".talos/env"); err != nil {
		t.Errorf(".talos/env is not ignored: %v", err)
	}
	for _, dir := range []string{f.main, f.l1} {
		if _, err := os.Stat(dir + "/.gitignore"); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a .gitignore appeared in %s: %v", dir, err)
		}
		equal(t, "status in "+dir, f.git(dir, "status", "--porcelain"), "")
	}
	equal(t, "the tracked .talos file stays tracked", f.git(f.l1, "ls-files", "--", ".talos"), ".talos/tracked.json")
	equal(t, "and unchanged", read(t, f.l1+"/.talos/tracked.json"), "{\"mine\":true}\n")
}

// Ported from tests/test-run-fix-round-worktree-1220.sh AC1, AC5, AC6: the PR
// branch held by the current checkout is free; held by the main worktree or a
// lane home it is held and nothing moves; a holder whose directory is gone has
// its record pruned and the branch is freed.
func TestRetiredJ_FreePRBranchHolders(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.provider.head = issueBranch
	free := func(dir string) string {
		t.Helper()
		hold, err := f.open(dir).FreePRBranch(ctx, 9, 1, false)
		check(t, err)
		return hold.State + ":" + hold.Why + ":" + hold.Path
	}

	f.git(f.l1, "checkout", "-q", issueBranch)
	equal(t, "the current checkout holds it", free(f.l1), "free::")
	equal(t, "the current checkout stays on it", f.git(f.l1, "symbolic-ref", "--short", "HEAD"), issueBranch)
	f.git(f.l1, "checkout", "-q", "--detach", "origin/main")

	f.git(f.main, "checkout", "-q", issueBranch)
	equal(t, "the main worktree holds it", free(f.l1), "held:main-worktree:"+f.main)
	equal(t, "the main worktree stays on it", f.git(f.main, "symbolic-ref", "--short", "HEAD"), issueBranch)
	f.git(f.main, "checkout", "-q", "main")

	home := f.home("four")
	f.git(home, "checkout", "-q", issueBranch)
	equal(t, "a lane home holds it", free(f.l1), "held:lane-home:"+home)
	equal(t, "the lane home marker is kept", lexists(home+"/"+homeMarker), true)
	f.git(home, "checkout", "-q", "--detach", "origin/main")

	gone := f.root + "/gone"
	f.git(f.main, "worktree", "add", "-q", gone, issueBranch)
	check(t, os.RemoveAll(gone))
	equal(t, "a holder record with no directory", free(f.l1), "freed::"+gone)
	if strings.Contains(f.git(f.main, "worktree", "list", "--porcelain"), "worktree "+gone+"\n") {
		t.Error("the record of the missing holder is still listed")
	}
	f.git(f.l1, "checkout", "-q", issueBranch)
}

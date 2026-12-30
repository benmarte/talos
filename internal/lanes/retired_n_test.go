//go:build darwin || linux

package lanes

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Ports of the retired shell tests test-worktree-to-base-842.sh,
// test-worktree-commit-docs.sh and test-worktree-checkpoint.sh: the cases the
// lanes tests did not already hold. The fixture sets HOME and git's
// configuration to a temporary directory, so no test reads the machine's.

// advanceOrigin pushes one more commit onto origin's main from a clone of its
// own: the merged pull request, not yet fetched by the checkouts.
func (f *fixture) advanceOrigin(name string) string {
	f.t.Helper()
	seed := f.root + "/seed-" + name
	f.git(f.root, "clone", "-q", "-b", "main", f.root+"/o.git", seed)
	write(f.t, seed+"/"+name, name+"\n")
	tip := f.commit(seed, "merge "+name)
	f.git(seed, "push", "-q", "origin", "main")
	return tip
}

// #842: to-base in a lane while another worktree holds the base branch.
func TestRetiredN_ToBaseWhenTheBaseIsHeldElsewhere(t *testing.T) {
	ctx := context.Background()
	back := func(f *fixture) string {
		t.Helper()
		result, err := f.open(f.l1).ToBase(ctx, 9, "")
		check(t, err)
		return result.State + ":" + result.Reason
	}

	t.Run("AC1-AC3 detached at origin's new base, the merged branch deleted", func(t *testing.T) {
		f := newFixture(t)
		f.git(f.l1, "checkout", "-q", issueBranch)
		merged := f.advanceOrigin("pr842")
		equal(t, "answer", back(f), "returned:")
		equal(t, "detached at the fetched base", f.state(f.l1), "|"+merged+"||")
		equal(t, "the merged branch", f.git(f.l1, "branch", "--list", issueBranch), "")
	})

	t.Run("AC4 a staged change is left alone", func(t *testing.T) {
		f := newFixture(t)
		f.git(f.l1, "checkout", "-q", issueBranch)
		write(t, f.l1+"/f", "edited\n")
		f.git(f.l1, "add", "f")
		before := f.state(f.l1)
		equal(t, "answer", back(f), "failed:dirty")
		equal(t, "branch, HEAD and index", f.state(f.l1), before)
	})

	t.Run("AC6 a free base is switched to and fast-forwarded", func(t *testing.T) {
		f := newFixture(t)
		f.git(f.main, "checkout", "-q", "--detach")
		f.git(f.l1, "checkout", "-q", issueBranch)
		merged := f.advanceOrigin("free")
		equal(t, "answer", back(f), "returned:")
		equal(t, "on the base at origin's tip", f.state(f.l1), "main|"+merged+"||")
	})

	t.Run("AC6 a refused switch keeps the branch", func(t *testing.T) {
		f := newFixture(t)
		f.git(f.main, "checkout", "-q", "--detach")
		f.git(f.l1, "checkout", "-q", issueBranch)
		f.advanceOrigin("clash")
		f.git(f.l1, "fetch", "-q", "origin")
		f.git(f.l1, "branch", "-q", "-f", "main", "origin/main")
		write(t, f.l1+"/clash", "mine\n")
		equal(t, "answer", back(f), "failed:switch-failed")
		equal(t, "branch", f.git(f.l1, "symbolic-ref", "--short", "HEAD"), issueBranch)
	})

	t.Run("AC7 a failed fetch keeps the branch and HEAD", func(t *testing.T) {
		f := newFixture(t)
		f.git(f.l1, "checkout", "-q", issueBranch)
		before := f.state(f.l1)
		f.git(f.l1, "remote", "set-url", "origin", f.root+"/missing.git")
		equal(t, "answer", back(f), "failed:pull-failed")
		equal(t, "branch and HEAD", f.state(f.l1), before)
	})
}

// #607: commit-docs is refused on a base branch whatever the provider says, fails
// closed when the head cannot be read, and never forces a push.
func TestRetiredN_DocsCommitIsRefusedOnTheBaseAndNeverForced(t *testing.T) {
	ctx := context.Background()
	untouched := func(f *fixture, label, dir, head string) {
		t.Helper()
		equal(t, label+": no commit", f.git(dir, "rev-parse", "HEAD"), head)
		equal(t, label+": nothing staged", f.git(dir, "diff", "--cached", "--name-only"), "")
	}

	for _, said := range []string{"main", issueBranch} {
		f := newFixture(t)
		f.provider.head = said
		write(t, f.main+"/README.md", "doc")
		_, err := f.open(f.main).CommitDocs(ctx, 9, "", "README.md")
		if err == nil || !strings.Contains(err.Error(), "a base branch") {
			t.Errorf("on the base branch (PR head %q): %v", said, err)
		}
		untouched(f, "base branch", f.main, f.base)
		equal(t, "origin's base", f.git(f.root+"/o.git", "rev-parse", "main"), f.base)
	}

	f := newFixture(t)
	f.git(f.l1, "checkout", "-q", "-b", "other")
	head := f.git(f.l1, "rev-parse", "HEAD")
	write(t, f.l1+"/README.md", "doc")
	f.provider.head = issueBranch
	if _, err := f.open(f.l1).CommitDocs(ctx, 9, "", "README.md"); err == nil || !strings.Contains(err.Error(), "not the head branch of pull request 9") {
		t.Errorf("a branch that is not the PR's head: %v", err)
	}
	untouched(f, "another branch", f.l1, head)
	f.provider.head, f.provider.err = "", errors.New("offline")
	if _, err := f.open(f.l1).CommitDocs(ctx, 9, "", "README.md"); err == nil {
		t.Error("an unreadable PR head was not refused")
	}
	untouched(f, "unreadable head", f.l1, head)
	f.provider.err = nil
	if _, err := f.open(f.l1).CommitDocs(ctx, 9, "", "README.md"); err == nil {
		t.Error("an empty PR head was not refused")
	}
	untouched(f, "empty head", f.l1, head)

	// The head branch moved on origin: the push fails and origin keeps its commit.
	f = newFixture(t)
	f.provider.head = issueBranch
	f.git(f.root, "clone", "-q", "-b", issueBranch, f.root+"/o.git", f.root+"/c")
	write(t, f.root+"/c/theirs", "t")
	theirs := f.commit(f.root+"/c", "theirs")
	f.git(f.root+"/c", "push", "-q")
	f.git(f.l1, "checkout", "-q", issueBranch)
	write(t, f.l1+"/README.md", "doc")
	commit, err := f.open(f.l1).CommitDocs(ctx, 9, "docs: mine (#42)", "README.md")
	if !errors.Is(err, ErrPushFailed) {
		t.Errorf("a moved head branch: %v", err)
	}
	equal(t, "origin keeps its commit", f.git(f.root+"/o.git", "rev-parse", issueBranch), theirs)
	equal(t, "the commit is kept locally", f.git(f.l1, "rev-parse", "HEAD"), commit)
	equal(t, "its subject", f.git(f.l1, "log", "-1", "--format=%s"), "docs: mine (#42)")
}

// test-worktree.sh: remove and sweep never take a lane home or the checkout they
// run in; a removal deletes the issue's handoff with the worktree.
func TestRetiredN_RemoveAndSweepSpareLaneHomesAndSelf(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	r := f.open(f.main)
	made := func(issue int, branch string) string {
		t.Helper()
		path, err := r.Create(ctx, issue, branch)
		check(t, err)
		f.git(path, "push", "-q", "-u", "origin", "HEAD")
		return path
	}
	remove := func(from *Repo, issue int) string {
		t.Helper()
		result, err := from.Remove(ctx, issue)
		check(t, err)
		return reasons(result.Preserved)
	}

	path := made(12, "feat/issue-12-demo")
	dir, err := r.handoffDir(ctx)
	check(t, err)
	check(t, os.MkdirAll(dir, 0o700))
	write(t, filepath.Join(dir, "12.json"), "{}")
	write(t, path+"/"+homeMarker, "")
	equal(t, "a lane home", remove(r, 12), "feat-issue-12-demo=lane-home")
	equal(t, "the lane home and its marker", lexists(path+"/"+homeMarker), true)
	check(t, os.Remove(path+"/"+homeMarker))
	equal(t, "the checkout it runs in", remove(f.open(path), 12), "feat-issue-12-demo=current-checkout")
	equal(t, "still there", lexists(path), true)
	equal(t, "removed from elsewhere", remove(r, 12), "")
	equal(t, "the worktree", lexists(path), false)
	equal(t, "its handoff", lexists(filepath.Join(dir, "12.json")), false)

	home := made(13, "feat/issue-13-home")
	write(t, home+"/"+homeMarker, "")
	self := made(14, "feat/issue-14-self")
	result, err := f.open(self).Sweep(ctx, nil, SweepOptions{})
	check(t, err)
	equal(t, "sweep from inside", reasons(result.Preserved), "feat-issue-13-home=lane-home feat-issue-14-self=current-checkout l1=unmanaged l2=unmanaged")
	equal(t, "both survive", lexists(home) && lexists(self), true)
}

// #1681 AC26: a save runs no hook of the repository. Work made before the
// issue's branch exists is saved from the detached base and comes back.
func TestRetiredN_SaveRunsNoHookAndKeepsPreBranchWork(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	hooks := f.git(f.l1, "rev-parse", "--path-format=absolute", "--git-common-dir") + "/hooks"
	ran := f.root + "/hook-ran"
	for _, hook := range []string{"pre-commit", "commit-msg", "post-commit", "reference-transaction"} {
		write(t, hooks+"/"+hook, "#!/bin/sh\necho "+hook+" >> "+ran+"\nexit 1\n")
		check(t, os.Chmod(hooks+"/"+hook, 0o755))
	}
	write(t, f.l1+"/early", "before the branch\n")
	saved, err := f.open(f.l1).Save(ctx, 9, RoleDeveloper)
	check(t, err)
	equal(t, "state", saved.State, SaveDone)
	if data, err := os.ReadFile(ran); err == nil {
		t.Errorf("a hook ran during the save: %q", data)
	}
	equal(t, "checkout after the save", f.state(f.l1), "|"+f.base+"||")

	restored, err := f.open(f.l2).Restore(ctx, 9, RoleDeveloper)
	check(t, err)
	equal(t, "restored", restored.State, RestoreDone)
	equal(t, "the early file", read(t, f.l2+"/early"), "before the branch\n")
}

// #517, #419: the handoff lives in the common git directory, outside every tree;
// a symbolic link in its place is refused; a handoff whose head the branch no
// longer has is stale and never read.
func TestRetiredN_HandoffStaysOutsideTheTree(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	r := f.open(f.l1)
	f.git(f.l1, "checkout", "-q", issueBranch)
	write(t, f.l1+"/work", "w")
	step := "go on"
	result, err := r.Checkpoint(ctx, 9, CheckpointOptions{Update: HandoffUpdate{NextStep: &step}})
	check(t, err)
	equal(t, "the tree after a checkpoint", f.git(f.l1, "status", "--porcelain", "--ignored"), "")
	dir, err := r.handoffDir(ctx)
	check(t, err)
	common := f.git(f.l1, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if !strings.HasPrefix(dir, realPath(common)+string(filepath.Separator)) {
		t.Errorf("the handoff directory %s is not under %s", dir, common)
	}
	info, err := os.Stat(filepath.Join(dir, "9.json"))
	check(t, err)
	equal(t, "file mode", info.Mode().Perm(), os.FileMode(0o600))

	// A symbolic link in place of the directory: nothing is written through it.
	outside := t.TempDir()
	check(t, os.RemoveAll(dir))
	check(t, os.Symlink(outside, dir))
	write(t, f.l1+"/more", "m")
	result, err = r.Checkpoint(ctx, 9, CheckpointOptions{Local: true, Update: HandoffUpdate{NextStep: &step}})
	if err == nil {
		t.Error("a handoff was written through a symbolic link")
	}
	equal(t, "the commit stands", f.git(f.l1, "rev-parse", "HEAD"), result.Commit)
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("files written through the link: %v", entries)
	}
	check(t, os.Remove(dir))

	// The branch loses the head the handoff names: the handoff is stale.
	write(t, f.l1+"/last", "l")
	result, err = r.Checkpoint(ctx, 9, CheckpointOptions{Local: true, Update: HandoffUpdate{NextStep: &step}})
	check(t, err)
	f.git(f.l1, "reset", "-q", "--hard", f.base)
	if _, err := r.ReadHandoff(ctx, 9); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Errorf("a handoff whose head %s is gone: %v", result.Commit, err)
	}
}

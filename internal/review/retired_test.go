package review

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// test-approval-sha-base-merge-862.sh and test-approval-own-change-patch-id.sh
// (#862, #1463): an approval survives a base merge into a file both the pull
// request and the base touched when the file merges cleanly; a file that
// conflicts with the base is changed (fail closed); and the approval is stale
// when the pull request's own files cannot be listed.
func TestRetiredApprovalAcrossBaseMergeOfASharedFile(t *testing.T) {
	dir, git := repository(t)
	write := func(file, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(message string) string {
		t.Helper()
		git("add", "-A")
		git("commit", "-q", "-m", message)
		return git("rev-parse", "HEAD")
	}
	write("shared.sh", "one\ntwo\nthree\nfour\nfive\nsix\n")
	write("conf.sh", "value=1\n")
	commit("base")
	git("update-ref", "refs/remotes/origin/main", "HEAD")

	// The PR adds its own line at the top of the shared file: the approval is here.
	git("checkout", "-q", "-b", "feature")
	write("shared.sh", "mine\none\ntwo\nthree\nfour\nfive\nsix\n")
	write("conf.sh", "value=2\n")
	approved := commit("pr")

	// A sibling PR lands on the base and appends at the far end of the file.
	git("checkout", "-q", "main")
	write("shared.sh", "one\ntwo\nthree\nfour\nfive\nsix\nsibling\n")
	commit("sibling")
	git("update-ref", "refs/remotes/origin/main", "HEAD")

	// The PR merges the base: the only change since the approval.
	git("checkout", "-q", "feature")
	git("merge", "-q", "--no-edit", "main")
	merged := git("rev-parse", "HEAD")

	// The base then edits the line the PR edited too, and the PR resolves it by hand.
	git("checkout", "-q", "main")
	write("conf.sh", "value=3\n")
	commit("base edits conf")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	git("checkout", "-q", "feature")
	gitMergeConflict(t, dir)
	write("conf.sh", "value=2\n")
	resolved := commit("resolve conf by hand")

	runner, err := OpenGit(context.Background(), dir, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, head string
		current    bool
	}{
		{"a clean base merge into a shared file", merged, true},
		{"a conflicting file resolved by hand", resolved, false},
	} {
		// A QA verdict is judged like any approval: a hand-resolved conflict that
		// drops the base's edit leaves the own file's blob equal to the approved
		// one, and must still be stale (#1757).
		for role, label := range map[string]string{"reviewer": "review:approved", "qa": "qa:pass"} {
			f := newFake()
			f.head, f.labels = c.head, []string{label}
			f.say(testMe, approvalMarker(approved, role))
			check, err := newTestGate(t, f, nil, func(o *Options) { o.Git = runner }).CheckApproval(context.Background(), testPR, CheckOptions{})
			if err != nil || check.Current != c.current {
				t.Errorf("%s (%s): current=%v stale=%+v err=%v", c.name, role, check.Current, check.Stale, err)
			}
		}
	}

	// Without the base ref the PR's own files cannot be listed: stale.
	git("update-ref", "-d", "refs/remotes/origin/main")
	f := newFake()
	f.head, f.labels = merged, []string{"review:approved"}
	f.say(testMe, approvalMarker(approved, "reviewer"))
	check, err := newTestGate(t, f, nil, func(o *Options) { o.Git = runner }).CheckApproval(context.Background(), testPR, CheckOptions{})
	if err == nil && check.Current {
		t.Errorf("an approval whose own files cannot be listed is current: %+v", check)
	}
}

// gitMergeConflict merges main into the checkout and expects a conflict, which
// the caller resolves.
func gitMergeConflict(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.Command("git", "merge", "-q", "--no-edit", "main")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("the base merge did not conflict:\n%s", out)
	}
}

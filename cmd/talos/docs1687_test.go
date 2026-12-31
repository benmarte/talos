package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDocsWorkAheadOfOriginStops1687: a docs stage that commits its edits and
// does not push them ends the run docs-work-unpushed before docs is recorded
// done, and the commit is kept. An origin that cannot be read at that check is
// no proof of a push either, and stops the same way. The stage approved the
// pushed head before its commit, so a rerun reaches the merge: that stops too,
// naming the saved work, instead of landing the PR without it.
func TestDocsWorkAheadOfOriginStops1687(t *testing.T) {
	for _, flag := range []string{"docsunpushed", "docsorigin"} {
		t.Run(flag, func(t *testing.T) {
			t.Parallel()
			s := laneSide(t)
			s.redHead()
			s.rerun(t)
			s.flag(t, "onbranch", "")
			s.flag(t, flag, "")
			t.Cleanup(func() {
				if path, err := os.ReadFile(filepath.Join(s.root, "origin.path")); err == nil {
					os.Chmod(strings.TrimSpace(string(path)), 0o755)
				}
			})
			got := s.drive(t, laneRun...)
			if path, err := os.ReadFile(filepath.Join(s.root, "origin.path")); err == nil {
				os.Chmod(strings.TrimSpace(string(path)), 0o755)
			}
			if got.exit == "0" || !strings.HasPrefix(got.last(), "stop reason=docs-work-unpushed issue=7 pr=19 path=") ||
				!strings.HasSuffix(got.last(), " recovery=push-the-docs-work-to-the-pr-branch-then-rerun") {
				t.Fatalf("exit %s %q\n%s", got.exit, got.last(), got.stderr)
			}
			if got.count(put19) != 0 {
				t.Errorf("the PR merged:\n%s", got.writes)
			}
			commit, err := os.ReadFile(filepath.Join(s.root, "docs.commit"))
			if err != nil {
				t.Fatal("docs did not commit")
			}
			kept := strings.TrimSpace(string(commit))
			if refs := s.gitIn(t, s.dir, "for-each-ref", "--contains", kept, "--format=%(refname)"); refs == "" {
				t.Errorf("the docs commit %s is on no ref", kept)
			}
			// Its approval still stands, so a rerun goes to the merge, which
			// must not land the PR without the saved docs work.
			again := s.drive(t, laneRun...)
			if flag == "docsorigin" {
				// It was pushed; once the origin reads again the PR merges with it.
				if again.count(put19) != 1 {
					t.Fatalf("pushed docs work: rerun %q", again.last())
				}
				return
			}
			if again.count(put19) != 0 || again.last() != "stop reason=docs-work-unpushed issue=7 pr=19 saved=refs/talos/wip/7/docs recovery=push-the-saved-work-to-the-pr-branch-then-rerun" {
				t.Fatalf("rerun: exit %s %q\n%s", again.exit, again.last(), again.stderr)
			}
		})
	}
}

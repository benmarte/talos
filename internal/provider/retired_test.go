package provider

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// test-assert-sync.sh and test-assert-sync-worktrees.sh (#119): assert-sync
// passes a clean checkout that is level with or ahead of origin/<base>, and
// aborts one that is behind, diverged or dirty, naming what is wrong. Ignored
// lane checkouts under .talos/worktrees/ are not dirt.
func TestRetiredAssertSync(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	for _, base := range []string{"main", "release/v2"} {
		t.Run(base, func(t *testing.T) {
			c := client(t, `{"base_branch":"`+base+`","vcs":{"provider":"file"}}`)
			dir := c.opts.Dir
			origin := filepath.Join(t.TempDir(), "origin.git")
			other := filepath.Join(t.TempDir(), "other")
			git := func(at string, args ...string) string {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-C", at}, args...)...)
				cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
					"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
				return strings.TrimSpace(string(out))
			}
			commit := func(at, file, text string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(at, file), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
				git(at, "add", "-A")
				git(at, "commit", "-q", "-m", file)
			}
			assertSync := func() (string, error) {
				t.Helper()
				out, err := c.Do(t.Context(), "assert-sync", nil, nil)
				return string(out), err
			}
			git(dir, "init", "-q", "-b", base)
			if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".talos/\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			commit(dir, "README", "one\n")
			git(t.TempDir(), "init", "-q", "--bare", origin)
			git(dir, "remote", "add", "origin", origin)
			git(dir, "push", "-q", "origin", base)
			git(filepath.Dir(other), "clone", "-q", "-b", base, origin, other)

			// 1: clean and level, with an ignored lane checkout present.
			if err := os.MkdirAll(filepath.Join(dir, ".talos", "worktrees", "issue-7"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, ".talos", "worktrees", "issue-7", "x"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			if out, err := assertSync(); err != nil || out != "" {
				t.Fatalf("clean and level: %q, %v", out, err)
			}

			// 2: behind origin names both SHAs and the gap.
			commit(other, "later", "two\n")
			git(other, "push", "-q", "origin", base)
			local, remote := git(dir, "rev-parse", "HEAD"), git(other, "rev-parse", "HEAD")
			_, err := assertSync()
			if ExitCode(err) != 1 || !strings.Contains(err.Error(), "behind origin/"+base+" by 1 commit") ||
				!strings.Contains(err.Error(), local) || !strings.Contains(err.Error(), remote) {
				t.Errorf("behind: %v", err)
			}

			// 4: diverged warns against a force-push.
			commit(dir, "mine", "three\n")
			if _, err = assertSync(); ExitCode(err) != 1 || !strings.Contains(err.Error(), "do NOT force-push") {
				t.Errorf("diverged: %v", err)
			}

			// 5: ahead only is not stale.
			git(dir, "reset", "-q", "--hard", "origin/"+base)
			commit(dir, "ahead", "four\n")
			if _, err = assertSync(); err != nil {
				t.Errorf("ahead: %v", err)
			}

			// 3: a dirty tree names both the edited tracked file and the untracked one.
			if err := os.WriteFile(filepath.Join(dir, "README"), []byte("edited\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "stray.txt"), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err = assertSync(); ExitCode(err) != 1 || !strings.Contains(err.Error(), "dirty") ||
				!strings.Contains(err.Error(), "README") || !strings.Contains(err.Error(), "stray.txt") {
				t.Errorf("dirty: %v", err)
			}
		})
	}
}

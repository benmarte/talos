package ghvcs

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func lateGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "init.defaultBranch=main"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// lateRefOrigin (#1742): a bare origin whose main conflicts with old in f.txt
// and merges cleanly with clean, which already holds main's tip; dir fetches it.
func lateRefOrigin(t *testing.T, dir string) (old, clean, bare string) {
	t.Helper()
	work := t.TempDir()
	commit := func(name, text string) string {
		if err := os.WriteFile(filepath.Join(work, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		lateGit(t, work, "add", name)
		lateGit(t, work, "commit", "-qm", name+" "+text)
		return lateGit(t, work, "rev-parse", "HEAD")
	}
	lateGit(t, work, "init", "-q")
	commit("f.txt", "a\n")
	lateGit(t, work, "checkout", "-qb", "old")
	old = commit("f.txt", "pr\n")
	lateGit(t, work, "checkout", "-q", "main")
	commit("f.txt", "main\n")
	lateGit(t, work, "checkout", "-qb", "clean")
	clean = commit("g.txt", "x\n")
	bare = t.TempDir()
	lateGit(t, bare, "clone", "-q", "--bare", work, bare)
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		lateGit(t, dir, "init", "-q")
	}
	lateGit(t, dir, "remote", "add", "origin", bare)
	return old, clean, bare
}

// #1742 AC1-AC5: conflict-files and pr-behind judge the head pr-head gives,
// never a late refs/pull/<n>/head.
func TestLateProviderRefIsNotTheHead(t *testing.T) {
	dir := gitRepository(t)
	old, clean, bare := lateRefOrigin(t, dir)
	f := newFixture(t).on("GET /user", ok(`{"login":"talos-bot"}`))
	a := f.adapter(dir)
	at := func(ref, head string) {
		lateGit(t, bare, "update-ref", "refs/pull/9/head", ref)
		f.on("GET "+repoPath+"/pulls/9", ok(pullJSON(head, "[]")))
	}
	at(old, clean) // AC1, AC4: the late ref conflicts, the head does not
	wantOut(t, do(t, a, "", "conflict-files", "9"), 0, "")
	wantOut(t, do(t, a, "", "pr-behind", "9"), 0, "current\n")
	at(clean, old) // AC2: the head conflicts, the late ref does not
	if got := do(t, a, "", "conflict-files", "9"); got.out != "f.txt\n" || got.code == 2 {
		t.Errorf("AC2: %q exit %d: %s", got.out, got.code, got.message)
	}
	at(clean, strings.Repeat("d", 40)) // AC3: the head cannot be fetched
	if got := do(t, a, "", "conflict-files", "9"); got.code != 2 || got.out != "" {
		t.Errorf("AC3: %q exit %d", got.out, got.code)
	}
	at(clean, clean) // AC5: ref and head agree
	wantOut(t, do(t, a, "", "conflict-files", "9"), 0, "")
	wantOut(t, do(t, a, "", "pr-behind", "9"), 0, "current\n")
}

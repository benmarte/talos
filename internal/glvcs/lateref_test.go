package glvcs

import (
	"io"
	"net/http"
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

// #1742 AC6: GitLab judges the merge request's head, never a late
// refs/merge-requests/<n>/head.
func TestLateProviderRefIsNotTheHead(t *testing.T) {
	l := newLab(t)
	l.json("GET user", `{"username":"talos-bot"}`)
	old, clean, bare := lateRefOrigin(t, l.dir)
	var head string
	l.on("GET "+proj+"/merge_requests/4", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"iid":4,"sha":"`+head+`","source_branch":"clean","target_branch":"main"}`)
	})
	at := func(ref, sha string) {
		lateGit(t, bare, "update-ref", "refs/merge-requests/4/head", ref)
		head = sha
	}
	at(old, clean)
	check(t, l.adapter(), 0, "", "conflict-files", "4")
	at(clean, old)
	if out, err := l.adapter().Do(t.Context(), "conflict-files", []string{"4"}, nil); string(out) != "f.txt\n" || codeOf(t, err) == 2 {
		code := codeOf(t, err)
		t.Errorf("the conflicting head: %q exit %d", out, code)
	}
	at(clean, strings.Repeat("d", 40))
	if out, err := l.adapter().Do(t.Context(), "conflict-files", []string{"4"}, nil); codeOf(t, err) != 2 || len(out) != 0 {
		t.Errorf("an unfetchable head: %q %v", out, err)
	}
}

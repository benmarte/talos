package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/lanes"
)

const wtBranch = "fix/issue-7-docs"

// The only remote is a bare repository inside the test directory. Refuse
// every HTTP request except the read of this fixture's PR or open PR list.
type worktreeHost struct{}

func (worktreeHost) RoundTrip(r *http.Request) (*http.Response, error) {
	var body string
	switch r.Method + " " + r.URL.Host + r.URL.Path {
	case "GET api.github.com/repos/example/widget/pulls/9":
		body = `{"number":9,"head":{"ref":"` + wtBranch + `"}}`
	case "GET api.github.com/repos/example/widget/pulls":
		body = `[]`
	default:
		return nil, fmt.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
	}
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func wtGit(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %q: %v: %s", args, err, data)
	}
	return strings.TrimSuffix(string(data), "\n")
}

func wtWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func worktreeFixture(t *testing.T) string {
	t.Helper()
	// Keep inherited checkout pointers, auth, and dispatch identity out of
	// both the fixture setup and the command under test.
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "GIT_") || strings.HasPrefix(key, "TALOS_") || strings.HasPrefix(key, "PIPELINE_") || strings.HasPrefix(key, "GH_") || strings.HasPrefix(key, "GITHUB_") {
			t.Setenv(key, "")
			if err := os.Unsetenv(key); err != nil {
				t.Fatal(err)
			}
		}
	}
	configDir(t)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	t.Setenv("GH_TOKEN", "offline-fixture")
	previous := http.DefaultTransport
	http.DefaultTransport = worktreeHost{}
	t.Cleanup(func() { http.DefaultTransport = previous })
	wtGit(t, "init", "-q", "--template=", "--initial-branch=main")
	wtGit(t, "config", "user.name", "Offline")
	wtGit(t, "config", "user.email", "offline@example.test")
	wtWrite(t, "talos.pipeline.json", `{"base_branch":"main","vcs":{"provider":"github-api","repo":"example/widget"}}`)
	wtWrite(t, "guide.md", "original\n")
	wtGit(t, "add", "--", "guide.md", "talos.pipeline.json")
	wtGit(t, "commit", "-qm", "seed")
	origin := filepath.Join(t.TempDir(), "origin.git")
	wtGit(t, "init", "--bare", "-q", "--template=", "--initial-branch=main", origin)
	wtGit(t, "remote", "add", "origin", origin)
	wtGit(t, "push", "-qu", "origin", "main")
	return origin
}

func wtCall(t *testing.T, want int, input string, args ...string) (string, string) {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	if _, err := io.WriteString(write, input); err != nil {
		t.Fatal(err)
	}
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	before := os.Stdin
	os.Stdin = read
	defer func() { os.Stdin = before }()
	var out, diag bytes.Buffer
	code := run(t.Context(), append([]string{"worktree"}, args...), &out, &diag)
	if code != want {
		t.Fatalf("worktree %q: exit %d, want %d, stdout %q, stderr %q", args, code, want, out.String(), diag.String())
	}
	return out.String(), diag.String()
}

func TestWorktreeArgumentsBeforeCheckout(t *testing.T) {
	for _, args := range [][]string{
		nil, {"checkpoint", "1", "--runner"}, {"checkpoint", "1", "--model", "--local"}, {"checkpoint", "1", "--force"},
		{"commit-docs", "1", "--"}, {"commit-docs", "1", "--force", "--", "guide.md"}, {"save", "1", "qa"},
		{"remove", "0"}, {"sweep", "7", "-1"}, {"pr-worktree", "1", "x"}, {"free-pr-branch", "1", "2", "--force"},
		{"restore", "1", "developer", "--"}, {"to-base", "7", "other"}, {"save-covers", "x"}, {"list", "--write"},
	} {
		var out, diag bytes.Buffer
		if code := runWorktreeCommand(t.Context(), nil, args, &out, &diag); code != 2 || out.Len() != 0 || !strings.HasPrefix(diag.String(), "usage:") {
			t.Fatalf("%q: exit %d, output %q, diagnostic %q", args, code, out.String(), diag.String())
		}
	}
}

func TestWorktreeCheckpointKeepsPreviousHandoff(t *testing.T) {
	worktreeFixture(t)
	wtGit(t, "checkout", "-qb", wtBranch)
	wtWrite(t, "one.txt", "step one\n")
	wtWrite(t, ".env", "private\n")
	t.Setenv("TALOS_ROLE", "developer")
	t.Setenv("TALOS_ISSUE_NUMBER", "7")
	wtCall(t, 1, "", "checkpoint", "8", "--local")
	out, diag := wtCall(t, 0, `{"criteria_done":[1],"last_verify":{"cmd":"make test","rc":1},"next_step":"fix first"}`, "checkpoint", "7", "--runner", "local", "--local", "--model", "m-1")
	if !strings.Contains(out, " local\n") || !strings.Contains(diag, "not staging path: .env") || wtGit(t, "show", "--format=", "--name-only", "HEAD") != "one.txt" {
		t.Fatalf("checkpoint: %q %q", out, diag)
	}
	first, _ := wtCall(t, 0, "", "handoff", "7")
	var h lanes.Handoff
	if err := json.Unmarshal([]byte(first), &h); err != nil || h.LastVerify == nil || h.Runner != "local" || h.Model != "m-1" || h.Head != wtGit(t, "rev-parse", "HEAD") {
		t.Fatalf("handoff: %q (%v)", first, err)
	}
	wtWrite(t, "two.txt", "step two\n")
	_, diag = wtCall(t, 4, `{"unknown":"sensitive-value"}`, "checkpoint", "7", "--local")
	if strings.Contains(diag, "sensitive-value") || !strings.Contains(diag, "previous kept") || wtGit(t, "show", "HEAD:two.txt") != "step two" {
		t.Fatalf("handoff refusal either leaked input or lost the commit: %q", diag)
	}
	if got, _ := wtCall(t, 0, "", "handoff", "7"); got != first {
		t.Fatalf("invalid update replaced previous handoff: %q", got)
	}
	wtCall(t, 0, `{"last_verify":null,"next_step":"publish"}`, "checkpoint", "7")
	got, _ := wtCall(t, 0, "", "handoff", "7")
	var final lanes.Handoff
	if json.Unmarshal([]byte(got), &final) != nil || final.LastVerify != nil || final.NextStep != "publish" || len(final.CriteriaDone) != 1 || final.CriteriaDone[0] != 1 || final.Head != wtGit(t, "rev-parse", "origin/"+wtBranch) {
		t.Fatalf("clear or partial update failed: %q", got)
	}
}

func TestWorktreeDocsAuthorizationAndLiteralFiles(t *testing.T) {
	origin := worktreeFixture(t)
	wtGit(t, "checkout", "-qb", wtBranch)
	before := wtGit(t, "rev-parse", "HEAD")
	wtWrite(t, "guide.md", "updated\n")
	wtWrite(t, "--help", "literal\n")
	wtWrite(t, "scratch", "untouched\n")
	wtWrite(t, ".env", "never publish\n")
	if err := os.Symlink("guide.md", "link.md"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TALOS_ROLE", "reviewer")
	wtCall(t, 1, "", "commit-docs", "9", "--", "guide.md")
	t.Setenv("TALOS_ROLE", "docs")
	t.Setenv("TALOS_PR", "9")
	wtCall(t, 1, "", "checkpoint", "7", "--local")
	wtCall(t, 1, "", "commit-docs", "8", "--", "guide.md")
	for _, file := range []string{"link.md", ".env", "talos.pipeline.json", ".", "../outside"} {
		wtCall(t, 1, "", "commit-docs", "9", "--", "guide.md", file)
	}
	wtGit(t, "add", "scratch")
	wtCall(t, 1, "", "commit-docs", "9", "--", "guide.md")
	if wtGit(t, "diff", "--cached", "--name-only") != "scratch" || wtGit(t, "rev-parse", "HEAD") != before {
		t.Fatal("refused docs commit changed the index or HEAD")
	}
	wtGit(t, "restore", "--staged", "--", "scratch")
	if err := os.MkdirAll(".git/hooks", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(".git/hooks/pre-commit", []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	wtCall(t, 1, "", "commit-docs", "9", "--", "guide.md")
	if wtGit(t, "diff", "--cached", "--name-only") != "" || wtGit(t, "rev-parse", "HEAD") != before {
		t.Fatal("refusing hook left a commit or a staged change")
	}
	if err := os.Remove(".git/hooks/pre-commit"); err != nil {
		t.Fatal(err)
	}
	out, _ := wtCall(t, 0, "docs: example\n", "commit-docs", "9", "--", "guide.md", "--help")
	if !strings.HasSuffix(out, " pushed\n") || wtGit(t, "log", "-1", "--format=%s") != "docs: example" || wtGit(t, "show", "--format=", "--name-only", "HEAD") != "--help\nguide.md" || wtGit(t, "--git-dir="+origin, "rev-parse", wtBranch) != wtGit(t, "rev-parse", "HEAD") {
		t.Fatalf("wrong docs commit: %q", out)
	}
	if out, _ = wtCall(t, 0, "", "commit-docs", "9", "--", "guide.md"); !strings.Contains(out, "nothing to commit") {
		t.Fatalf("unchanged file reported as a commit: %q", out)
	}
}

func TestWorktreeCleanupPreservesActiveAndDirtyCheckouts(t *testing.T) {
	worktreeFixture(t)
	path, _ := wtCall(t, 0, "", "create", "7", wtBranch)
	path = strings.TrimSuffix(path, "\n")
	if !filepath.IsAbs(path) || wtGit(t, "-C", path, "branch", "--show-current") != wtBranch {
		t.Fatal("create did not return the checked-out branch")
	}
	if got, _ := wtCall(t, 0, "", "pr-worktree", "7", "9"); got != path+"\n" {
		t.Fatalf("PR worktree did not reuse the holder: %q", got)
	}
	if got, _ := wtCall(t, 3, "", "free-pr-branch", "7", "9", "--leased"); !strings.Contains(got, "state=held why=leased") {
		t.Fatalf("leased checkout: %q", got)
	}
	wtWrite(t, filepath.Join(path, "local.txt"), "do not delete")
	if got, _ := wtCall(t, 0, "", "status"); !strings.Contains(got, "worktrees=1 dirty=1") {
		t.Fatalf("status: %q", got)
	}
	for _, args := range [][]string{{"sweep"}, {"remove", "7"}} {
		got, _ := wtCall(t, 0, "", args...)
		data, err := os.ReadFile(filepath.Join(path, "local.txt"))
		if !strings.Contains(got, "dirty") || err != nil || string(data) != "do not delete" {
			t.Fatalf("%q: %q, preserved file %q (%v)", args, got, data, err)
		}
	}
	if err := os.Remove(filepath.Join(path, "local.txt")); err != nil {
		t.Fatal(err)
	}
	if got, _ := wtCall(t, 0, "", "sweep", "7"); !strings.Contains(got, "removed=0 kept=1") {
		t.Fatalf("open worktree lost: %q", got)
	}
	wtWrite(t, ".git/talos/landing-main", "unreadable record")
	if got, _ := wtCall(t, 0, "", "sweep"); !strings.Contains(got, "landing-pending") {
		t.Fatalf("swept through an unresolved landing: %q", got)
	}
	if err := os.Remove(".git/talos/landing-main"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TALOS_NOW", "100")
	wtWrite(t, ".git/talos-lease.ledger", "issue=7 held=99 expires=160 pid=2147483648\n")
	if got, _ := wtCall(t, 0, "", "sweep"); !strings.Contains(got, "removed=0 kept=1") {
		t.Fatalf("swept a leased issue: %q", got)
	}
	wtCall(t, 1, "", "remove", "7")
	if err := os.Remove(".git/talos-lease.ledger"); err != nil {
		t.Fatal(err)
	}
	wtCall(t, 0, "", "remove", "7")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("clean checkout still present: %v", err)
	}
}

func TestWorktreeRejectsRedirectedCreation(t *testing.T) {
	worktreeFixture(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, ".talos"); err != nil {
		t.Fatal(err)
	}
	wtCall(t, 1, "", "create", "7", wtBranch)
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("worktree escaped through a symbolic link: %v (%v)", entries, err)
	}
	if got := wtGit(t, "branch", "--list", wtBranch); got != "" {
		t.Fatalf("refused worktree left a branch behind: %q", got)
	}
}

func TestWorktreeSaveAndRestorePreservesDirtyCheckout(t *testing.T) {
	worktreeFixture(t)
	wtGit(t, "checkout", "-qb", wtBranch)
	wtWrite(t, "guide.md", "unfinished\n")
	wtCall(t, 0, "", "save-covers")
	out, _ := wtCall(t, 0, "", "save", "7", "developer")
	if !strings.Contains(out, "state=saved ref=refs/talos/wip/7/developer") || wtGit(t, "status", "--porcelain") != "" {
		t.Fatalf("save: %q", out)
	}
	wtWrite(t, "guide.md", "newer local edit\n")
	out, _ = wtCall(t, 0, "", "restore", "7", "developer")
	data, err := os.ReadFile("guide.md")
	if err != nil || string(data) != "newer local edit\n" || !strings.Contains(out, "state=kept why=checkout-dirty") {
		t.Fatalf("restore lost newer edit: %q %q %v", out, data, err)
	}
	wtWrite(t, "guide.md", "original\n")
	out, _ = wtCall(t, 0, "", "restore", "7", "developer")
	if !strings.Contains(out, "state=restored") || wtGit(t, "branch", "--show-current") != wtBranch || !strings.Contains(wtGit(t, "diff"), "+unfinished") {
		t.Fatalf("saved edit not restored: %q", out)
	}
	if out, _ = wtCall(t, 0, "", "to-base", "7"); out != "talos:checkout state=failed reason=dirty\n" || !strings.Contains(wtGit(t, "diff"), "+unfinished") {
		t.Fatalf("to-base failed to protect edits: %q", out)
	}
}

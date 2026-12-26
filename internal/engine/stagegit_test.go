package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestStageIdentityIsScopedAndReadOnlyJudgesGetNoToken(t *testing.T) {
	e, _ := leaseEngine(t, `{"vcs":{"repo":"example/project","token_command":"printf fixture-token","token_env":"SESSION_KEY","commit_author":"Fixture Bot <bot@example.invalid>"},"issues":{"assignee":"Operator"}}`, "GH_TOKEN=personal", "GITHUB_TOKEN=personal", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=talos.kept", "GIT_CONFIG_VALUE_0=yes")
	nextGate(t, e, routeReplies{"user-id Operator": "123"})
	hooks := filepath.Join(e.Dir, ".git", "hooks")
	if err := os.Mkdir(hooks, 0700); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), "talos' binary")
	install := t.TempDir()
	observer := slices.Grow(slices.Clone(e.Env), 32)
	env, err := e.stageGit(t.Context(), observer, e.Dir, program, install, false)
	if !slices.Equal(observer, e.Env) || slices.Contains(observer[:cap(observer)], "GH_TOKEN=fixture-token") {
		t.Fatal("identity escaped into observer environment")
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"GH_TOKEN", "GITHUB_TOKEN", "SESSION_KEY"} {
		if envValue(env, key) != "fixture-token" {
			t.Fatal("wrong identity for", key)
		}
	}
	if envValue(e.Env, "GH_TOKEN") != "personal" || envValue(e.Env, "GH_CONFIG_DIR") != "" {
		t.Fatal("driver identity mutated")
	}
	if entries, err := os.ReadDir(envValue(env, "GH_CONFIG_DIR")); err != nil || len(entries) != 0 {
		t.Fatal("gh login was not isolated")
	}
	get := func(key string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", "config", "--get-all", key)
		cmd.Env = env
		cmd.Dir = e.Dir
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	if get("talos.kept") != "yes\n" || !strings.HasPrefix(get("credential.https://github.com.helper"), "\n!'") || !strings.HasSuffix(get("credential.https://github.com.helper"), "' git-credential\n") {
		t.Fatal("missing scoped credential helper or inherited override")
	}
	if envValue(env, "GIT_AUTHOR_NAME") != "Fixture Bot" || envValue(env, "GIT_COMMITTER_EMAIL") != "bot@example.invalid" || envValue(env, "TALOS_COAUTHOR") != "Co-authored-by: Operator <123+Operator@users.noreply.github.com>" {
		t.Fatal("author or trailer is not bound to the configured assignee")
	}
	if got, err := os.Readlink(filepath.Join(strings.TrimSpace(get("core.hooksPath")), "commit-msg")); err != nil || got != program {
		t.Fatal("not using the stage's native hook", err)
	}
	observer = append(observer, "SESSION_KEY=personal")
	restricted, err := e.stageGit(t.Context(), observer, e.Dir, program, install, true)
	if envValue(observer, "SESSION_KEY") != "personal" || envValue(observer, "GH_TOKEN") != "personal" {
		t.Fatal("judge changed observer credentials")
	}
	if err != nil || envValue(restricted, "GH_TOKEN") != "" || envValue(restricted, "SESSION_KEY") != "" || envValue(restricted, "TALOS_COAUTHOR") != "" {
		t.Fatal("parallel judge inherited a write identity")
	}
}

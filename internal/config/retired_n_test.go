package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// retiredGit puts a git first on the sandbox's PATH that answers every call
// with the given exit code and standard error.
func retiredGit(t *testing.T, s *sandbox, code int, stderr string) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "bin")
	script := "#!/bin/sh\nprintf '%s\\n' '" + stderr + "' >&2\nexit " + strconv.Itoa(code) + "\n"
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	s.env["PATH"] = bin + ":/usr/bin:/bin"
	s.env["TALOS_HOME"] = s.home + "/.talos"
	s.env["CLAUDE_CONFIG_DIR"] = s.home + "/.claude"
	s.env["XDG_CONFIG_HOME"] = s.home + "/.config"
}

// test-verify-base-branch-1218.sh AC6/AC10: one repo config serves every
// lane, because PIPELINE_LABEL_FILTER overrides issues.label_filter for the
// run; an empty override leaves the repo file's value.
func TestRetiredN_LabelFilterOverride(t *testing.T) {
	s := newSandbox(t)
	s.git("init", "-q")
	s.project(`{"issues": {"label_filter": "lane:main"}}`)
	want(t, s.load(), "issues.label_filter", "lane:main", "repo")
	s.env["PIPELINE_LABEL_FILTER"] = ""
	want(t, s.load(), "issues.label_filter", "lane:main", "repo")
	s.env["PIPELINE_LABEL_FILTER"] = "lane:next"
	c := s.load()
	if got, _ := c.Text("issues.label_filter"); got != "lane:next" {
		t.Errorf("PIPELINE_LABEL_FILTER=lane:next gave issues.label_filter %q", got)
	}
}

// retiredUser has a projects section, which needs the checkout to be named,
// and a profile with a fallback, which needs the provider-down marks.
const retiredUser = `{"merge": {"auto": false}, "projects": {"o/r": {"agents": {"model": "mine"}}},
	"agents": {"profile": "a", "profiles": {"a": {"runner": "custom", "runner_cmd": "true", "fallback": ["b"]},
	"b": {"runner": "custom", "runner_cmd": "true"}}}}`

// #1425 AC1: a checkout git refuses over its ownership is a partial read, not
// "no checkout": the answer says so, and the provider-down marks are unread
// rather than "nothing down". Outside any repository the answer stays whole.
func TestRetiredN_RefusedCheckoutIsAPartialRead(t *testing.T) {
	s := newSandbox(t)
	s.user(retiredUser)
	retiredGit(t, s, 128, "fatal: detected dubious ownership in repository at '"+s.repo+"'")
	c := s.load()
	text := warningsOf(c)
	for _, want := range []string{
		"reason=partial-read git refused the checkout (ownership)",
		"reason=partial-read the provider-down marks were not read",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("a refused checkout: no warning holds %q:\n%s", want, text)
		}
	}
	want(t, c, "merge.auto", false, "global")

	s = newSandbox(t)
	s.user(retiredUser)
	retiredGit(t, s, 128, "fatal: not a git repository (or any of the parent directories): .git")
	c = s.load()
	if strings.Contains(warningsOf(c), "partial-read") {
		t.Errorf("outside a repository the answer was marked partial:\n%s", warningsOf(c))
	}
	want(t, c, "merge.auto", false, "global")
}

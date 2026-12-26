// Consumer regressions for edge cases where the package and
// scripts/pipeline-config.sh at v0.29.0 answer differently. The expected values
// were derived by reading that script; nothing here runs it.
package config_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/benmarte/talos/internal/config"
)

// parityDirs makes an empty checkout and home, and an environment that reaches
// nothing of the developer's.
func parityDirs(t *testing.T) (repo string, env []string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo = filepath.Join(root, "repo")
	home := filepath.Join(root, "home")
	for _, dir := range []string{repo, home} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return repo, []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"GIT_CEILING_DIRECTORIES=" + root,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
	}
}

func parityWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A PIPELINE_CONFIG pointer skips the project's stray-file check, not the
// user-level one. _cfg_user_problem skips the latter only when the user
// directory is spelled exactly as $PWD, so another spelling of the checkout
// still refuses the stray file.
func TestParityPointerKeepsUserStrayGate(t *testing.T) {
	for _, tt := range []struct {
		name    string
		home    func(repo string) string
		refused bool
	}{
		{"dot", func(string) string { return "." }, true},
		{"trailing slash", func(repo string) string { return repo + "/" }, true},
		{"exactly the working directory", func(repo string) string { return repo }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo, env := parityDirs(t)
			parityWrite(t, filepath.Join(repo, "other.json"), `{}`)
			parityWrite(t, filepath.Join(repo, "talos.pipeline.yml"), "x: 1\n")
			env = append(env, "PIPELINE_CONFIG=other.json", "TALOS_HOME="+tt.home(repo))

			_, err := config.Load(context.Background(), repo, env)
			if !tt.refused {
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				return
			}
			var e *config.Error
			if !errors.As(err, &e) {
				t.Fatalf("Load error = %v, want config-legacy-file", err)
			}
			if e.ExitCode != config.ExitUnreadable || e.Reason != "config-legacy-file" {
				t.Errorf("got exit %d reason %s, want exit %d reason config-legacy-file",
					e.ExitCode, e.Reason, config.ExitUnreadable)
			}
		})
	}
}

// With no config file the reference answers a single-key read from the
// environment in pure shell, as written and unvalidated. Once a file exists the
// validators apply to the same variable.
func TestParityEnvOverrideTextWithoutFiles(t *testing.T) {
	for _, tt := range []struct {
		name, value string
		file        bool
		text        string
		ok          bool
	}{
		{"leading zeros are kept", "0012", false, "0012", true},
		{"a non-number is printed", "abc", false, "abc", true},
		{"a file turns validation on", "abc", true, "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo, env := parityDirs(t)
			if tt.file {
				parityWrite(t, filepath.Join(repo, "talos.pipeline.json"), `{}`)
			}
			c, err := config.Load(context.Background(), repo, append(env, "PIPELINE_PROJECT_NUMBER="+tt.value))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got, ok := c.Text("board.project_number"); got != tt.text || ok != tt.ok {
				t.Errorf("Text = %q, %t; want %q, %t", got, ok, tt.text, tt.ok)
			}
			if got := c.Origin("board.project_number"); got != "env" {
				t.Errorf("Origin = %q, want env", got)
			}
		})
	}
}

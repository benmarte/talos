package landwork

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/config"
)

// retiredIConfig loads text as the repo's talos.pipeline.json in a sandbox.
func retiredIConfig(t *testing.T, text string) *config.Config {
	t.Helper()
	dir, conf := t.TempDir(), filepath.Join(t.TempDir(), "talos.pipeline.json")
	if err := os.WriteFile(conf, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	env := []string{"HOME=" + home, "TALOS_HOME=" + filepath.Join(home, ".talos"), "CLAUDE_CONFIG_DIR=" + filepath.Join(home, ".claude"),
		"XDG_CONFIG_HOME=" + filepath.Join(home, "xdg"), "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull, "PIPELINE_CONFIG=" + conf}
	c, err := config.Load(context.Background(), dir, env)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// test-mergebase.sh (#256, #288, #436) (c2), (d), (d2): the union paths default
// to CHANGELOG.md and config may widen them; an override covering scripts/,
// tests/ or the pipeline config is rejected as non-unionable; one covering
// merge.forbidden_files (default or added, any case) is not mechanical.
func TestRetiredIUnionPathsPolicy(t *testing.T) {
	p, err := Resolve(retiredIConfig(t, `{}`), "", false, nil)
	if err != nil || !p.isUnion("CHANGELOG.md") || p.isUnion("README.md") {
		t.Errorf("default union paths: %+v, %v", p.union, err)
	}
	p, err = Resolve(retiredIConfig(t, `{"merge":{"union_paths":["CHANGELOG.md","README.md"]}}`), "", false, nil)
	if err != nil || !p.isUnion("README.md") {
		t.Errorf("(c2) config union_paths covering README.md: %+v, %v", p.union, err)
	}
	p, err = Resolve(retiredIConfig(t, `{}`), "NOTES.md", false, nil)
	if err != nil || !p.isUnion("NOTES.md") {
		t.Errorf("(c) an override widens the union: %+v, %v", p.union, err)
	}
	for _, bad := range []string{"scripts/**", "scripts/*", "tests/*.sh", "talos.pipeline.json", "scripts"} {
		_, err := Resolve(retiredIConfig(t, `{}`), bad, false, nil)
		if err == nil || !strings.Contains(err.Error(), "non-unionable") {
			t.Errorf("(d) override %q: %v", bad, err)
		}
	}
	for _, bad := range []string{"*.env", ".env", "credentials.json", "Credentials.JSON", ".ENV"} {
		_, err := Resolve(retiredIConfig(t, `{}`), bad, false, nil)
		if !errors.Is(err, ErrNotMechanical) || !strings.Contains(err.Error(), "forbidden") {
			t.Errorf("(d2) override %q: %v", bad, err)
		}
	}
	_, err = Resolve(retiredIConfig(t, `{"merge":{"forbidden_files":["secrets/*.txt"]}}`), "secrets/*.txt", false, nil)
	if !errors.Is(err, ErrNotMechanical) {
		t.Errorf("(d2) an added merge.forbidden_files pattern: %v", err)
	}
}

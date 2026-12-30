package install

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func bundleOptions(t *testing.T) Options {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("TALOS_HOME", filepath.Join(root, `Talos 'quoted' & $(test) "home"`))
	t.Setenv("TALOS_AGENTS_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	o, err := parse([]string{"--global", "--harness=pi,future,pi,codex"}, io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if o.Claude || !slices.Equal(o.Harness, []string{"pi", "generic", "codex"}) {
		t.Fatal("unrecognized adapter selected", o.Harness)
	}
	return o
}

func TestBundlePluginBoundary(t *testing.T) {
	o := bundleOptions(t)
	private := filepath.Join(o.Home, "talos.pipeline.json")
	if err := writeFile(private, []byte(`{"private":true}`), 0600, false); err != nil {
		t.Fatal(err)
	}
	if err := o.bundle(t.Context()); err != nil {
		t.Fatal(err)
	}
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(o.Home, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, name := range []string{"talos.pipeline.json", "bin/talos", ".env", "maps"} {
		if _, err := os.Lstat(filepath.Join(o.Plugin, name)); !os.IsNotExist(err) {
			t.Errorf("non-distribution content in marketplace: %s", name)
		}
	}
	var hook struct {
		Hooks map[string][]struct{ Hooks []struct{ Command string } }
	}
	if err := json.Unmarshal(read("share/plugin/hooks/hooks.json"), &hook); err != nil {
		t.Fatal(err)
	}
	if command := hook.Hooks["SubagentStop"][0].Hooks[0].Command; command != shellQuote(o.Executable)+" usage-hook" || !strings.Contains(command, `'\''`) {
		t.Fatal("unsafe plugin hook", command)
	}
	var buzz struct {
		Host struct {
			Processes []struct {
				Program string
				Args    []string
			}
		}
	}
	if err := json.Unmarshal(read("buzz-plugin/manifest.json"), &buzz); err != nil {
		t.Fatal(err)
	}
	if p := buzz.Host.Processes; len(p) != 1 || p[0].Program != o.Executable || !slices.Equal(p[0].Args, []string{"buzz"}) {
		t.Fatal("Buzz can invoke an unintended command", p)
	}
	home, _ := json.Marshal(o.Home)
	if !bytes.Contains(read("buzz-plugin/plugin.js"), home) {
		t.Fatal("malformed plugin home")
	}
	for _, rel := range []string{
		"agents/developer.md", "skills/setup/SKILL.md", "skills/pipeline/SKILL.md", "skills/pipeline/refs/ci-gate.md",
		"templates/prompts/developer.md", "templates/prompts/designer.md", "templates/prompts/restamp.md", "templates/prompts/_qa-ci.md",
	} {
		body := read(rel)
		if !bytes.Equal(body, read("share/plugin/"+rel)) {
			t.Errorf("playbook differs from plugin: %s", rel)
		}
		if !bytes.Contains(body, []byte(shellQuote(o.Executable))) || bytes.Contains(body, []byte("bash scripts/")) {
			t.Errorf("unresolvable playbook command in %s", rel)
		}
		// repoProgram is the repository's form, which the render replaces.
		for _, bad := range []string{"<talos-checkout>/", "<scripts>", "bash " + shellQuote(o.Executable), repoProgram, "Script location", "pipeline-vcs.sh", "pipeline-verify.sh", "{{SCRIPTS_DIR}}", "<Talos scripts dir>"} {
			if bytes.Contains(body, []byte(bad)) {
				t.Errorf("obsolete command %q in %s", bad, rel)
			}
		}
	}
	if string(read("talos.pipeline.json")) != `{"private":true}` {
		t.Error("installation changed user configuration")
	}
}

func TestBundlePreservesUnownedFilesAndRejectsLinks(t *testing.T) {
	o := bundleOptions(t)
	for _, name := range []string{"", "pi,", ",foo", "claude,,pi", "Claude", "pi;cmd"} {
		if _, err := parse([]string{"--harness", name}, io.Discard, io.Discard); err == nil {
			t.Errorf("accepted malformed harness %q", name)
		}
	}
	original := []byte("managed")
	manifest := map[string]string{}
	for _, name := range []string{"templates/obsolete", "templates/custom", "projects/private", "templates/../private", "skills/retired/SKILL.md", "skills/retired/refs/old.md"} {
		path := filepath.Join(o.Home, name)
		if err := writeFile(path, original, 0600, false); err != nil {
			t.Fatal(err)
		}
		manifest[name] = digest(original)
	}
	data, _ := json.Marshal(manifest)
	if err := writeFile(filepath.Join(o.Home, ".native-manifest.json"), data, 0600, false); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(o.Home, "templates/custom"), []byte("user edits"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := o.bundle(t.Context()); err != nil {
		t.Fatal(err)
	}
	for name := range manifest {
		_, err := os.Stat(filepath.Join(o.Home, name))
		if (name == "templates/obsolete" || name == "skills/retired/refs/old.md") != os.IsNotExist(err) {
			t.Errorf("ownership rule failed for %q: %v", name, err)
		}
	}
	external := t.TempDir()
	link := filepath.Join(o.Home, "linked")
	if err := os.Symlink(external, link); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(filepath.Join(link, "unsafe"), original, 0600, true); err == nil {
		t.Error("followed symlinked destination")
	}
	if _, err := os.Stat(filepath.Join(external, "unsafe")); !os.IsNotExist(err) {
		t.Error("escaped installer root")
	}
}

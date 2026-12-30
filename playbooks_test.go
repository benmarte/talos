package talos

import (
	"bytes"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// shippedSkills are the skill files exactly as the repository ships them: what
// Claude Code reads when it loads the plugin straight from the repository
// (.claude-plugin/marketplace.json, source "./"), without the installer's render.
func shippedSkills(t *testing.T) map[string]string {
	t.Helper()
	skills := map[string]string{}
	for _, pattern := range []string{"skills/*/SKILL.md", "skills/*/refs/*.md"} {
		names, err := fs.Glob(Distribution(), pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			data, err := fs.ReadFile(Distribution(), name)
			if err != nil {
				t.Fatal(err)
			}
			skills[name] = string(data)
		}
	}
	if len(skills) < 3 {
		t.Fatalf("found only %d skill files", len(skills))
	}
	return skills
}

// shippedProfiles are the role profiles exactly as the repository ships them:
// the plugin's talos:<role> subagents carry them unrendered when it is loaded
// straight from the repository.
func shippedProfiles(t *testing.T) map[string]string {
	t.Helper()
	profiles := map[string]string{}
	names, err := fs.Glob(Assets(), "agents/*.md")
	if err != nil || len(names) < 3 {
		t.Fatalf("found only %d role profiles: %v", len(names), err)
	}
	for _, name := range names {
		data, err := fs.ReadFile(Assets(), name)
		if err != nil {
			t.Fatal(err)
		}
		profiles[name] = string(data)
	}
	return profiles
}

var shellScriptName = regexp.MustCompile(`[A-Za-z0-9_.<>/-]*\.sh\b`)

// TestShippedSkillsNameNoMissingScript: the shell scripts of v0.29.0 are gone
// from the repository, so an unrendered skill or role profile that tells an
// agent to run one (or to look for a scripts directory) sends it to nothing, or
// to the scripts an earlier install left behind. Only the bootstrap and the
// project's test runner belong in the playbooks. Local state and fixtures
// must not make an obsolete script look like a shipped command.
func TestShippedSkillsNameNoMissingScript(t *testing.T) {
	present := map[string]bool{}
	for _, path := range []string{"install.sh", "tests/run-tests.sh"} {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			t.Fatalf("missing script %s: %v", path, err)
		}
		present[path] = true
		present[filepath.Base(path)] = true
	}
	playbooks := shippedSkills(t)
	maps.Copy(playbooks, shippedProfiles(t))
	for name, text := range playbooks {
		for _, bad := range []string{"<scripts>", "Script location", "bash scripts/", "Talos scripts:"} {
			if strings.Contains(text, bad) {
				t.Errorf("%s still has %q", name, bad)
			}
		}
		for _, script := range shellScriptName.FindAllString(text, -1) {
			if !present[script] {
				t.Errorf("%s names %q, not a supported script", name, script)
			}
		}
	}
}

// TestShippedSkillsRunTheInstalledProgram: a skill that runs Talos names the
// program the way hooks/hooks.json does, and its one check finds it with or
// without TALOS_HOME, and prints nothing (the skill then says to install it)
// when it is missing or not executable. A v0.29.0 script left in the home is
// never taken for it.
func TestShippedSkillsRunTheInstalledProgram(t *testing.T) {
	const program = `"${TALOS_HOME:-$HOME/.talos}/bin/talos"`
	for _, name := range []string{"skills/pipeline/SKILL.md", "skills/setup/SKILL.md"} {
		text := shippedSkills(t)[name]
		head, rest, ok := strings.Cut(text, "**Talos program:**")
		if !ok || strings.Contains(head, "```") {
			t.Fatalf("%s runs a command before it checks the program, or has no check", name)
		}
		_, block, _ := strings.Cut(rest, "```bash\n")
		check, after, ok := strings.Cut(block, "\n```\n")
		if !ok || !strings.HasPrefix(check, "p="+program+";") {
			t.Fatalf("%s: the check does not resolve %s: %q", name, program, check)
		}
		if !strings.Contains(after, "Talos is not installed") || !strings.Contains(after, "README") || !strings.Contains(after, "Never look for or run Talos shell scripts") {
			t.Errorf("%s does not say to install Talos when the program is missing", name)
		}
		if !strings.Contains(after, program+" ") {
			t.Errorf("%s runs no command through %s", name, program)
		}
		for _, tt := range []struct {
			name, talosHome string // talosHome "" leaves TALOS_HOME unset
			mode            os.FileMode
			found           bool
		}{
			{name: "TALOS_HOME", talosHome: "talos home", mode: 0o700, found: true},
			{name: "default home", mode: 0o700, found: true},
			{name: "not executable", mode: 0o600},
			{name: "missing"},
		} {
			t.Run(filepath.Base(filepath.Dir(name))+" "+tt.name, func(t *testing.T) {
				home := t.TempDir()
				dir := filepath.Join(home, ".talos")
				env := []string{"PATH=/usr/bin:/bin", "HOME=" + home, "CLAUDE_CONFIG_DIR=" + filepath.Join(home, ".claude"),
					"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "XDG_DATA_HOME=" + filepath.Join(home, ".local/share"),
					"XDG_STATE_HOME=" + filepath.Join(home, ".local/state"), "XDG_CACHE_HOME=" + filepath.Join(home, ".cache")}
				if tt.talosHome != "" {
					dir = filepath.Join(home, tt.talosHome)
					env = append(env, "TALOS_HOME="+dir)
				}
				// What v0.29.0 left in the home: never the program.
				for _, script := range []string{"scripts/pipeline-vcs.sh", "scripts/pipeline-config.sh", "scripts/talos.sh"} {
					put(t, filepath.Join(dir, script), 0o700)
				}
				want := ""
				if tt.mode != 0 {
					put(t, filepath.Join(dir, "bin/talos"), tt.mode)
					if tt.found {
						want = filepath.Join(dir, "bin/talos") + "\n"
					}
				}
				cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", check)
				cmd.Dir, cmd.Env = home, env
				var stderr bytes.Buffer
				cmd.Stderr = &stderr
				out, _ := cmd.Output()
				if string(out) != want || stderr.Len() != 0 {
					t.Fatalf("printed %q (stderr %q), want %q", out, &stderr, want)
				}
			})
		}
	}
}

// TestShippedProfilesRunTheInstalledProgram: a role profile that runs Talos
// says up front which program that is and names it in every command, so a
// subagent of a plugin loaded straight from the repository runs the installed
// program; the installer's render and the driver put their own in its place.
func TestShippedProfilesRunTheInstalledProgram(t *testing.T) {
	const program = `"${TALOS_HOME:-$HOME/.talos}/bin/talos"`
	verb := regexp.MustCompile("`(?:bash )?(?:vcs|criteria|config|verify|worktree) [a-z-]+")
	running := 0
	for name, text := range shippedProfiles(t) {
		if !strings.Contains(text, program+" ") {
			if strings.Contains(text, "Talos templates:") {
				t.Errorf("%s points at Talos's templates but runs no command through %s", name, program)
			}
			continue
		}
		running++
		_, body, _ := strings.Cut(strings.TrimPrefix(text, "---\n"), "\n---\n")
		if !strings.HasPrefix(strings.TrimLeft(body, "\n"), "Use the installed Talos executable `"+program+"` below") {
			t.Errorf("%s does not name the program before its first command", name)
		}
		if bare := verb.FindString(text); bare != "" {
			t.Errorf("%s runs %q without the program", name, bare)
		}
	}
	if running < 8 {
		t.Errorf("only %d role profiles run Talos", running)
	}
}

func put(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), mode); err != nil {
		t.Fatal(err)
	}
}

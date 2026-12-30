package install

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// jRepoFile reads a file of this repository, relative to its root.
func jRepoFile(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// test-plugin-install.sh (#35, #37): what a marketplace install of the plugin
// needs from this tree. The manifest declares agent-skills and carries no
// no-op scripts field; the marketplace catalogues agent-skills from upstream
// so the dependency auto-installs; every stage role ships at agents/ with the
// Skill tool; the commands sit in the default skills/ scan path.
func TestRetiredJ_PluginManifestShipsWhatAnInstallNeeds(t *testing.T) {
	var manifest map[string]any
	if err := json.Unmarshal(jRepoFile(t, ".claude-plugin/plugin.json"), &manifest); err != nil {
		t.Fatalf("plugin.json: %v", err)
	}
	deps, _ := manifest["dependencies"].([]any)
	if !slices.Contains(deps, any("agent-skills")) {
		t.Errorf("plugin.json does not declare agent-skills: %v", manifest["dependencies"])
	}
	if _, ok := manifest["scripts"]; ok {
		t.Error("plugin.json carries a scripts field, which Claude Code ignores")
	}

	var market struct {
		Plugins []struct {
			Name   string `json:"name"`
			Source any    `json:"source"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(jRepoFile(t, ".claude-plugin/marketplace.json"), &market); err != nil {
		t.Fatalf("marketplace.json: %v", err)
	}
	found := false
	for _, p := range market.Plugins {
		if p.Name != "agent-skills" {
			continue
		}
		found = true
		src, _ := p.Source.(map[string]any)
		if src["source"] != "github" || src["repo"] != "addyosmani/agent-skills" {
			t.Errorf("agent-skills is not sourced upstream: %v", p.Source)
		}
	}
	if !found {
		t.Error("the marketplace does not catalogue agent-skills")
	}

	tools := regexp.MustCompile(`(?m)^tools:.*\bSkill\b`)
	for _, role := range []string{"validator", "pm", "developer", "qa", "reviewer", "security", "adversarial", "docs", "planner"} {
		if !tools.Match(jRepoFile(t, "agents/"+role+".md")) {
			t.Errorf("agents/%s.md cannot invoke skills", role)
		}
	}
	for _, skill := range []string{"pipeline", "setup"} {
		jRepoFile(t, "skills/"+skill+"/SKILL.md")
	}
}

// test-statusline-hardening.sh AC2 (#600): undo names the command it replaced
// or removed, and a control character in that command prints as ?, so no raw
// escape sequence reaches the terminal.
func TestRetiredJ_StatuslineUndoNoticeCleansTheCommand(t *testing.T) {
	var out bytes.Buffer
	statusNotice(&out, "removed: the statusLine key (it ran: %s)", "bash /home/t/statusline-chain.sh ; echo \x1b[31mextra\u2028")
	if got := out.String(); got != "removed: the statusLine key (it ran: bash /home/t/statusline-chain.sh ; echo ?[31mextra?)\n" {
		t.Errorf("notice %q, want the command with each control character as ?", got)
	}
}

// test-statusline-hardening.sh AC1 (#600): the status line only ever wires an
// absolute Talos executable; a relative one is refused and nothing is written,
// so the harness never runs a path that depends on its working directory.
func TestRetiredJ_StatuslineRefusesARelativeExecutable(t *testing.T) {
	o := statusFixture(t, "claude")
	h := o.statusHook("claude")
	absolute := o.Executable
	o.Executable = filepath.Join("bin", "talos")
	if err := o.Statuslines(t.Context()); err == nil {
		t.Error("a relative executable was accepted")
	}
	if _, err := os.Stat(h.settings); !os.IsNotExist(err) {
		t.Errorf("settings %s were written for a relative executable: %v", h.settings, err)
	}
	// Control: the same options with the absolute executable do wire it.
	statusPut(t, absolute, "")
	if err := os.Chmod(absolute, 0700); err != nil {
		t.Fatal(err)
	}
	o.Executable = absolute
	if err := o.Statuslines(t.Context()); err != nil {
		t.Fatalf("control: %v", err)
	}
	if _, err := os.Stat(h.settings); err != nil {
		t.Errorf("control: the absolute executable wrote no settings: %v", err)
	}
}

// test-statusline-chain.sh AC5 (#585): each part of the chained status line
// fails on its own. A Talos part that fails or prints nothing still leaves the
// original's line; an original that fails still leaves the Talos line; both
// empty print nothing.
func TestRetiredJ_StatuslineChainPartsFailIndependently(t *testing.T) {
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(key, t.TempDir())
	}
	for _, c := range []struct {
		name, original, talos, want string
	}{
		{"a failing Talos part", `printf 'ORIG\n'`, "/usr/bin/false", "ORIG\n"},
		{"an empty Talos part", `printf 'ORIG\n'`, "/usr/bin/true", "ORIG\n"},
		{"a failing original", `exit 3`, "/bin/echo", "status --line\n"},
		{"both parts empty", `true`, "/usr/bin/true", ""},
	} {
		o := statusFixture(t, "cursor")
		h := o.statusHook("cursor")
		h.Executable = c.talos
		prior, err := json.Marshal(map[string]string{"command": c.original})
		if err != nil {
			t.Fatal(err)
		}
		statusPut(t, h.backup, string(prior))
		var out bytes.Buffer
		h.run(t.Context(), digest(prior), strings.NewReader(`{"session_id":"abc"}`+"\n"), &out)
		if got := out.String(); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

package install

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Give migration exactly one removable script and no unrelated work. A
// spurious migration in the preview would start a fresh upgrade every time.
func preservationFixture(t *testing.T, goos, name string) (*serviceFixture, Options, string) {
	t.Helper()
	f := newServiceFixture(t, goos)
	path := filepath.Join(f.talos, "scripts", name)
	f.put(path, fakeScript, 0755)
	shipped := shippedScripts
	shippedScripts = map[string]string{name: digest([]byte(fakeScript))}
	t.Cleanup(func() { shippedScripts = shipped })
	o := Options{UserHome: f.home, Home: f.talos, ClaudeDir: f.claude, Executable: f.exe, GOOS: goos, Out: &f.out, RunService: f.run}
	return f, o, path
}

func TestPreserveScriptsChainedStatusLine(t *testing.T) {
	for _, slot := range []string{"claude", "cursor", "antigravity"} {
		t.Run(slot, func(t *testing.T) {
			f, o, script := preservationFixture(t, "linux", "talos-status.sh")
			h := o.statusHook(slot)
			original := `{"type":"command","command":"bash ~/.talos/scripts/talos-status.sh --line | my-filter"}`
			f.put(h.settings, `{"statusLine":`+original+`}`, 0600)
			if o.leftovers(t.Context()) {
				t.Fatal("preview would remove the script used by the custom command")
			}
			// installGlobal wires the hook before service migration runs.
			o.Harness = []string{slot}
			if err := o.Statuslines(t.Context()); err != nil {
				t.Fatal(err)
			}
			r := f.migrate()
			if !hasEntry(r.Manual, h.backup) || !hasEntry(r.Manual, filepath.Dir(script)) || f.read(script) != fakeScript || f.read(h.backup) != original {
				t.Fatalf("chain lost its dependency or no remedy was reported: %+v", r)
			}
			if o.leftovers(t.Context()) {
				t.Fatal("unchanged chain would start another upgrade")
			}
			// After the user replaces the chain, clean up on the next install.
			f.put(h.settings, `{"statusLine":{"command":"my-filter"}}`, 0600)
			if !o.leftovers(t.Context()) || !hasEntry(f.migrate().Removed, script) {
				t.Fatal("an inactive saved command prevented cleanup")
			}
		})
	}
}

func TestPreserveScriptsLegacyChain(t *testing.T) {
	for _, tc := range []struct {
		name, saved string
		migrate     bool
	}{
		{"custom command", `{"command":"$TALOS_HOME/scripts/talos-status.sh | my-filter"}`, true},
		{"missing backup", "", false},
		{"ambiguous backup", `{"command":"first","command":"second"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, o, script := preservationFixture(t, "linux", "talos-status.sh")
			h := o.statusHook("claude")
			f.put(h.settings, `{"statusLine":{"command":"bash $TALOS_HOME/statusline-chain.sh"}}`, 0600)
			f.put(h.legacy, legacyWrapper+"\n", 0700)
			if tc.saved != "" {
				f.put(h.backup, tc.saved, 0600)
			}
			for _, dry := range []bool{true, false} {
				f.env.DryRun = dry
				r := f.migrate()
				if hasEntry(r.Migrated, h.settings) != tc.migrate || hasEntry(r.Removed, script) || !hasEntry(r.Manual, filepath.Dir(script)) {
					t.Fatalf("dry=%v: %+v", dry, r)
				}
			}
			if strings.Contains(f.read(h.settings), "statusline chain claude") != tc.migrate || f.read(script) != fakeScript || o.leftovers(t.Context()) {
				t.Fatal("legacy chain migration did not converge safely")
			}
		})
	}
}

func TestPreserveScriptsUninspectedIntegrations(t *testing.T) {
	for _, tc := range []struct {
		name, path, content string
		unsafe              bool
	}{
		{"dashboard", ".config/systemd/user/" + DashboardUnit, "ExecStart=~/.talos/scripts/talos.sh ui", true},
		{"quality", ".config/systemd/user/talos-quality-0123456789abcdef-0123456789abcdef.service", "ExecStart=~/.talos/scripts/talos.sh quality due", true},
		{"settings", ".claude/settings.json", `{"hooks":{"command":"~/.talos/scripts/talos.sh"}}`, true},
		{"rc file", ".zshrc", "alias t=~/.talos/scripts/talos.sh", true},
		{"malformed settings", ".claude/settings.local.json", `{"hooks":`, false},
		{"ambiguous status", ".cursor/cli-config.json", `{"statusLine":{"command":"one","command":"two"}}`, false},
		{"local status", ".claude/settings.local.json", `{"statusLine":{"command":"~/.talos/scripts/talos.sh"}}`, false},
		{"duplicate hook", ".claude/settings.json", `{"hooks":{"command":"~/.talos/scripts/talos.sh","command":"two"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, o, script := preservationFixture(t, "linux", "talos.sh")
			path := filepath.Join(f.home, tc.path)
			f.put(path, tc.content, 0600)
			if tc.unsafe {
				if err := os.Chmod(path, 0660); err != nil {
					t.Fatal(err)
				}
			}
			r := f.migrate()
			if !hasEntry(r.Manual, path) || !hasEntry(r.Manual, filepath.Dir(script)) || len(f.calls)+len(f.backups) != 0 || o.leftovers(t.Context()) {
				t.Fatalf("unresolved integration should require only manual work: %+v", r)
			}
			if f.read(path) != tc.content || f.read(script) != fakeScript {
				t.Fatal("integration or its script was changed")
			}
		})
	}
}

func TestPreserveScriptsQuotedPathsAndShippedHelpers(t *testing.T) {
	for _, tc := range []struct {
		name, script, command string
	}{
		{"quoted environment", "talos-usage-hook.sh", `bash "$TALOS_HOME"/scripts/talos-usage-hook.sh`},
		{"split directory", "pipeline-vcs.sh", `bash "${TALOS_HOME}"/"scripts"/"$helper"`},
		{"PATH entry", "pipeline-vcs.sh", `export PATH="$TALOS_HOME/scripts:$PATH"`},
		{"quoted home", "talos-usage.py", `cd "$HOME/.talos"/scripts && python3 "$helper"`},
		{"shell helper", "pipeline-vcs.sh", `bash "$helpers"/pipeline-vcs.sh`},
		{"python helper", "talos_events.py", `python3 talos_events.py`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, o, script := preservationFixture(t, "linux", tc.script)
			h := o.statusHook("claude")
			cmd, err := json.Marshal(tc.command)
			if err != nil {
				t.Fatal(err)
			}
			f.put(h.settings, `{"statusLine":{"command":`+string(cmd)+`}}`, 0600)
			if err := h.update(); err != nil {
				t.Fatal(err)
			}
			if r := f.migrate(); !hasEntry(r.Manual, h.backup) || f.read(script) != fakeScript || o.leftovers(t.Context()) {
				t.Fatalf("saved command lost its dependency: %+v", r)
			}
			// Similar names outside the scripts directory do not use it.
			f.put(h.settings, `{"hooks":{"command":"bash $TALOS_HOME/scripts-old/copy-`+tc.script+`"}}`, 0600)
			if r := f.migrate(); !hasEntry(r.Removed, script) {
				t.Fatalf("unrelated command prevented cleanup: %+v", r)
			}
		})
	}
}

func TestPreserveScriptsWithoutUserPluginRegistration(t *testing.T) {
	for _, entries := range []string{
		`null`, `[]`, `[null]`, `{"scope":"user"}`, `[{"scope":"project"}]`,
		`[{"scope":"local"},{"scope":"project"}]`, `[{"scope":"project","scope":"user"}]`,
	} {
		t.Run(entries, func(t *testing.T) {
			f, o, script := preservationFixture(t, "linux", "talos.sh")
			skill := filepath.Join(f.claude, "skills/pipeline/SKILL.md")
			const alias = "<!-- talos:alias -->\nRun /talos:pipeline.\n"
			f.put(skill, alias, 0600)
			registry := filepath.Join(f.claude, "plugins/installed_plugins.json")
			f.put(registry, `{"version":2,"plugins":{"talos@talos":`+entries+`}}`, 0600)
			if r := f.migrate(); !hasEntry(r.Manual, skill) || f.read(skill) != alias || f.read(script) != fakeScript || o.leftovers(t.Context()) {
				t.Fatalf("bare skill needs a global replacement: %+v", r)
			}
			f.put(registry, `{"version":2,"plugins":{"talos@talos":[{"scope":"project"},{"scope":"user"}]}}`, 0600)
			if r := f.migrate(); !hasEntry(r.Removed, skill) || !hasEntry(r.Removed, script) {
				t.Fatalf("user registration did not release the skill and scripts: %+v", r)
			}
		})
	}
}

func TestPreserveScriptsLinkedLaunchAgents(t *testing.T) {
	f, o, script := preservationFixture(t, "darwin", "talos.sh")
	agents := filepath.Join(f.home, "Library/LaunchAgents")
	outside := t.TempDir()
	// No dashboard: it is the failed directory scan alone that must keep
	// the executable used by the quality job inside the linked directory.
	f.put(filepath.Join(outside, "dev.talos.quality.0123456789abcdef.0123456789abcdef.plist"), "<string>"+script+"</string>", 0600)
	if err := os.Mkdir(filepath.Dir(agents), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, agents); err != nil {
		t.Fatal(err)
	}
	r := f.migrate()
	if !hasEntry(r.Manual, agents) || f.read(script) != fakeScript || len(f.calls)+len(f.backups) != 0 || o.leftovers(t.Context()) {
		t.Fatalf("unchecked LaunchAgents did not protect the script: %+v", r)
	}
}

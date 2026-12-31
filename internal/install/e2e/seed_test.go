package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The names this suite relies on from the upgrade implementation. Each is a
// contract point; if the implementation chooses differently, change it here
// and nowhere else.
const (
	// failAtEnv makes `talos install --global` stop, as if killed, when the
	// upgrade journal reaches the named step. The process exits non-zero and
	// leaves the journal and the half-written state as they are.
	failAtEnv = "TALOS_UPGRADE_FAIL_AT"
	// goosEnv sets the OS layout (launchd or systemd units) the upgrade uses,
	// so both layouts can be covered on any host.
	goosEnv = "TALOS_UPGRADE_GOOS"
	// manifestName is the manifest inside a backup directory: one JSON object
	// per line, appended before the path it names is changed.
	manifestName = "manifest.jsonl"
)

// journalSteps are the upgrade's journal steps, in order.
var journalSteps = []string{"backup", "program", "playbooks", "services", "commit"}

var backupName = regexp.MustCompile(`^upgrade-[0-9A-Za-z:.+-]+-from-v0\.29\.0$`)

// world is a sandbox holding a real v0.29.0 install plus user state around it.
type world struct {
	*sandbox
	goos string
	// Preserved are home-relative paths whose bytes, mode and link target must
	// survive any upgrade, rollback or repeat.
	Preserved []string
	Unit      string // home-relative path of the Talos-owned service unit
}

// userSettings holds only keys the v0.29.0 installer itself keeps (it drops
// unknown top-level keys such as "theme"), so what is asserted after the
// upgrade is the upgrade's behaviour and not the fixture's.
const userSettings = `{
  "env": {"E2E_KEEP": "1"},
  "hooks": {"PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "/usr/local/bin/my-own-hook"}]}]}
}
`

// newWorld installs v0.29.0 from its own tag into a fresh sandbox, then adds
// what a real user accumulates: credentials, history, run state, unfinished
// work, custom files, and a Talos-owned service unit for the given OS layout.
func newWorld(t *testing.T, goos string) *world {
	t.Helper()
	tree := v029Tree(t)
	s := newSandbox(t)
	// A settings file that exists before the install, so the v0.29.0 installer
	// wires its status line and hooks into it as it does for a real user.
	s.Write(".claude/settings.json", userSettings, 0o600)
	s.OldInstall(tree)

	w := &world{sandbox: s, goos: goos}
	keep := func(rel, text string, mode os.FileMode) {
		s.Write(rel, text, mode)
		w.Preserved = append(w.Preserved, rel)
	}
	keep(".claude/.credentials.json", `{"token":"e2e-not-a-secret"}`+"\n", 0o600)
	keep(".talos/.env", "GH_TOKEN=e2e-not-a-secret\n", 0o600)
	keep(".talos/history/2026-01/run-1.jsonl", `{"issue":1,"stage":"merge"}`+"\n", 0o600)
	keep(".talos/state/issue-7/state.json", `{"stage":"review"}`+"\n", 0o600)
	keep(".talos/work/issue-7/unfinished.patch", "--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+b\n", 0o640)
	keep(".talos/skills/my-own/SKILL.md", "---\nname: my-own\n---\nmine\n", 0o644)
	keep(".claude/agents/mine.md", "---\nname: mine\n---\nmy agent\n", 0o644)
	keep(".claude/skills/custom/SKILL.md", "---\nname: custom\n---\ncustom\n", 0o644)
	keep(".claude/CLAUDE.md", "# my own instructions\n", 0o644)
	keep(".claude/settings.local.json", `{"permissions":{"allow":["Bash(ls:*)"]}}`+"\n", 0o600)
	keep(".zshrc", "# not Talos\nexport EDITOR=vi\nalias ll='ls -l'\n", 0o644)
	keep("Library/LaunchAgents/com.example.mine.plist", "<plist><dict><key>Label</key><string>com.example.mine</string></dict></plist>\n", 0o644)
	keep(".config/systemd/user/mine.service", "[Service]\nExecStart=/bin/true\n", 0o644)
	s.Write("elsewhere/target.txt", "link target\n", 0o644)
	if err := os.Symlink("../../elsewhere/target.txt", filepath.Join(s.Claude, "skills", "linked")); err != nil {
		t.Fatal(err)
	}
	w.Preserved = append(w.Preserved, "elsewhere/target.txt", ".claude/skills/linked")

	// The Talos-owned dashboard service, made the way v0.29.0 made it: its own
	// talos-ui-service.sh --install-service from the installed scripts, with
	// `uname` answering for the layout and the fake service managers on PATH.
	// The upgrade proves ownership by that exact text, so a hand-written unit
	// would rightly be left alone.
	if goos == "darwin" {
		w.Unit = "Library/LaunchAgents/dev.talos.ui.plist"
	} else {
		w.Unit = ".config/systemd/user/talos-ui.service"
	}
	uname := filepath.Join(s.Home, "..", "uname-"+goos)
	if err := os.MkdirAll(uname, 0o700); err != nil {
		t.Fatal(err)
	}
	system := map[string]string{"darwin": "Darwin", "linux": "Linux"}[goos]
	if err := os.WriteFile(filepath.Join(uname, "uname"), []byte("#!/bin/sh\necho "+system+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	res := s.Run(s.Home, []string{"PATH=" + uname + string(os.PathListSeparator) + s.Bin + string(os.PathListSeparator) + os.Getenv("PATH")},
		"bash", filepath.Join(s.Talos, "scripts", "talos-ui-service.sh"), "--install-service")
	if res.Code != 0 {
		t.Fatalf("the %s talos-ui-service.sh --install-service failed (%d):\n%s", priorTag, res.Code, res.Out())
	}
	if _, err := os.Stat(filepath.Join(s.Home, w.Unit)); err != nil {
		t.Fatalf("the %s service script wrote no %s: %v\n%s", priorTag, w.Unit, err, res.Out())
	}
	// Only the upgrade's own service-manager calls count from here on.
	if err := os.WriteFile(s.Log, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return w
}

// upgradeEnv is the extra environment of an upgrade run on this world.
func (w *world) upgradeEnv(extra ...string) []string {
	return append([]string{goosEnv + "=" + w.goos}, extra...)
}

// layouts are the two OS layouts every upgrade case runs under. The host's own
// layout always runs; the other needs the installer to honour goosEnv.
func layouts(t *testing.T, run func(t *testing.T, goos string)) {
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			t.Parallel() // each case owns its sandbox
			if goos != hostOS && os.Getenv("E2E_HOST_OS_ONLY") != "" {
				t.Skip("E2E_HOST_OS_ONLY is set; the " + goos + " layout runs on a " + goos + " CI runner")
			}
			run(t, goos)
		})
	}
}

// --- assertions shared by the upgrade, recovery and repeat cases ----------

// requireMigrated proves the Talos-owned items now call the native program and
// that the service manager was driven the way the OS layout needs.
func (w *world) requireMigrated(t *testing.T, calls []string) {
	t.Helper()
	exe := filepath.Join(w.Talos, "bin", "talos")
	if st, err := os.Lstat(exe); err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o700 {
		t.Errorf("native program %s: want a regular 0700 file, got %v (%v)", exe, st, err)
	}
	unit := w.Read(w.Unit)
	if strings.Contains(unit, "/scripts/") || !strings.Contains(unit, exe) {
		t.Errorf("%s still runs the shell scripts or does not run %s:\n%s", w.Unit, exe, unit)
	}
	var settings map[string]any
	if err := json.Unmarshal([]byte(w.Read(".claude/settings.json")), &settings); err != nil {
		t.Fatalf("settings.json is no longer valid JSON: %v", err)
	}
	text := w.Read(".claude/settings.json")
	if env, _ := settings["env"].(map[string]any); env["E2E_KEEP"] != "1" || !strings.Contains(text, "/usr/local/bin/my-own-hook") {
		t.Errorf("settings.json lost the user's own env or hook:\n%s", text)
	}
	// The v0.29.0 installer registers the plugin from its own checkout (here
	// the fixture) and wires the status line to the shell scripts; both must
	// now name the native install.
	if strings.Contains(text, filepath.Join(w.Talos, "scripts")) || strings.Contains(text, v029Tree(t)) {
		t.Errorf("settings.json still points the status line, a hook or the plugin at the %s install:\n%s", priorTag, text)
	}
	if w.goos == "darwin" {
		wantCall(t, calls, "launchctl", "bootout", "dev.talos.ui")
		wantCall(t, calls, "launchctl", "bootstrap", filepath.Join(w.Home, w.Unit))
	} else {
		wantCall(t, calls, "systemctl", "--user", "daemon-reload")
		wantCall(t, calls, "systemctl", "--user", "restart", "talos-ui.service")
	}
}

// wantCall requires one recorded call that contains every word.
func wantCall(t *testing.T, calls []string, words ...string) {
	t.Helper()
	for _, call := range calls {
		ok := true
		for _, w := range words {
			ok = ok && strings.Contains(call, w)
		}
		if ok {
			return
		}
	}
	t.Errorf("no service-manager call with %q; calls: %q", words, calls)
}

// mutating are the service-manager verbs that change something.
var mutating = []string{"bootout", "bootstrap", "kickstart", "enable", "disable", "load", "unload", "daemon-reload", "restart", "start", "stop", "reload"}

func mutatingCalls(calls []string) []string {
	var out []string
	for _, call := range calls {
		for _, word := range strings.Fields(call)[1:] {
			if contains(mutating, word) {
				out = append(out, call)
				break
			}
		}
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// backupDir returns the one upgrade backup, requiring the documented name and
// private mode.
func (w *world) backupDir(t *testing.T) string {
	t.Helper()
	root := filepath.Join(w.Talos, "backups")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("no backups directory: %v", err)
	}
	var found []string
	for _, e := range entries {
		if backupName.MatchString(e.Name()) {
			found = append(found, filepath.Join(root, e.Name()))
		}
	}
	if len(found) != 1 {
		t.Fatalf("want exactly one upgrade-<UTC>-from-v0.29.0 backup in %s, got %d among %v", root, len(found), entries)
	}
	if st, err := os.Lstat(found[0]); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
		t.Errorf("backup %s: want a 0700 directory, got %v (%v)", found[0], st, err)
	}
	return found[0]
}

// manifestEntry is one path's saved state.
type manifestEntry struct {
	Path   string
	SHA    string
	Mode   any
	Link   string
	Absent bool
	Dir    bool
}

// readManifest finds every object with a "path" in the manifest, whatever
// wraps the list.
func readManifest(t *testing.T, dir string) map[string]manifestEntry {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, manifestName))
	if err != nil {
		t.Fatalf("backup has no manifest: %v", err)
	}
	var doc []any
	for i, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
		var v any
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			t.Fatalf("manifest line %d is not JSON: %v", i+1, err)
		}
		doc = append(doc, v)
	}
	out := map[string]manifestEntry{}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			if p, ok := x["path"].(string); ok {
				e := manifestEntry{Path: p, Mode: x["mode"]}
				e.SHA, _ = x["sha256"].(string)
				e.Link, _ = x["link"].(string)
				if e.Link == "" {
					e.Link, _ = x["target"].(string)
				}
				e.Absent, _ = x["absent"].(bool)
				kind, _ := x["kind"].(string)
				e.Absent = e.Absent || kind == "absent"
				e.Dir = kind == "dir"
				if _, seen := out[p]; !seen { // the first entry is the state before the upgrade
					out[p] = e
				}
				return
			}
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(doc)
	return out
}

// requireBackupCovers proves the backup is a complete, honest manifest: every
// path the upgrade changed or removed is recorded with its pre-upgrade hash or
// link target, and every path it created is recorded as absent.
func (w *world) requireBackupCovers(t *testing.T, before, after snapshot) {
	t.Helper()
	dir := w.backupDir(t)
	manifest := readManifest(t, dir)
	if len(manifest) == 0 {
		t.Fatal("the manifest lists no paths")
	}
	for path, e := range manifest {
		if e.SHA == "" && e.Link == "" && !e.Absent && !e.Dir {
			t.Errorf("manifest entry %s has no sha256, link target, directory kind or absent flag", path)
		}
		if e.Mode == nil && !e.Absent {
			t.Errorf("manifest entry %s has no mode", path)
		}
	}
	find := func(rel string) (manifestEntry, bool) {
		for _, p := range []string{filepath.Join(w.Home, rel), rel} {
			if e, ok := manifest[p]; ok {
				return e, true
			}
		}
		return manifestEntry{}, false
	}
	for _, line := range before.FilesOnly().Diff(after.FilesOnly()) {
		kind, rel, _ := strings.Cut(line, ": ")
		rel, _, _ = strings.Cut(rel, ":")
		rel, _, _ = strings.Cut(rel, " (")
		if strings.HasPrefix(rel, ".talos/backups/") || strings.HasPrefix(rel, ".talos/upgrade") {
			continue
		}
		e, ok := find(rel)
		switch {
		case !ok:
			t.Errorf("the upgrade touched %s (%s) but the manifest does not list it", rel, kind)
		case kind == "added" && !e.Absent:
			t.Errorf("%s was created by the upgrade; the manifest must record it as absent", rel)
		case kind != "added" && (before[rel].Kind == "file" && e.SHA != before[rel].SHA || before[rel].Kind == "link" && e.Link != before[rel].Link):
			t.Errorf("%s: manifest records sha256=%.12s link=%q, before the upgrade it was sha256=%.12s link=%q", rel, e.SHA, e.Link, before[rel].SHA, before[rel].Link)
		}
	}
}

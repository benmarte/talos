package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/release029"
)

type serviceFixture struct {
	t                        *testing.T
	env                      UpgradeEnv
	home, talos, claude, exe string
	calls, backups           []string
	loaded                   map[string]bool
	failBootstrap            bool
	out                      bytes.Buffer
}

// newServiceFixture isolates every location the step may look at in a
// temporary HOME and injects a recording service manager; nothing here can
// reach a real launchctl or systemctl.
func newServiceFixture(t *testing.T, goos string) *serviceFixture {
	t.Helper()
	home := t.TempDir()
	f := &serviceFixture{t: t, home: home, talos: filepath.Join(home, ".talos"), claude: filepath.Join(home, ".claude"), loaded: map[string]bool{}}
	t.Setenv("HOME", home)
	t.Setenv("TALOS_HOME", f.talos)
	t.Setenv("CLAUDE_CONFIG_DIR", f.claude)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local/share"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local/state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	f.exe = filepath.Join(f.talos, "bin/talos")
	f.put(f.exe, "native", 0755)
	f.env = UpgradeEnv{UserHome: home, TalosHome: f.talos, ClaudeDir: f.claude, GOOS: goos, Executable: f.exe, Out: &f.out, Backup: f.backup, Run: f.run}
	removal, poll := serviceRemoval, serviceRemovalPoll
	serviceRemoval, serviceRemovalPoll = time.Second, time.Millisecond
	t.Cleanup(func() { serviceRemoval, serviceRemovalPoll = removal, poll })
	return f
}

func (f *serviceFixture) backup(path string) error {
	if !strings.HasPrefix(path, f.home+"/") {
		return fmt.Errorf("outside HOME: %s", path)
	}
	f.backups = append(f.backups, path)
	return nil
}

func (f *serviceFixture) run(_ context.Context, name string, args ...string) (string, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if name != "launchctl" {
		if name == "systemctl" && args[1] == "show" {
			return systemdUnitInfo(filepath.Join(f.home, ".config/systemd/user", args[len(args)-1])), nil
		}
		return "", nil
	}
	switch args[0] {
	case "print":
		if f.loaded[args[1]] {
			return launchdJobInfo(filepath.Join(f.home, "Library/LaunchAgents", filepath.Base(args[1])+".plist")), nil
		}
		return "", os.ErrNotExist
	case "bootout":
		delete(f.loaded, args[1])
	case "bootstrap":
		if f.failBootstrap {
			f.failBootstrap = false
			return "", errors.New("bootstrap failed")
		}
		f.loaded[args[1]+"/"+strings.TrimSuffix(filepath.Base(args[2]), ".plist")] = true
	}
	return "", nil
}

func (f *serviceFixture) put(path, data string, mode os.FileMode) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		f.t.Fatal(err)
	}
}

func (f *serviceFixture) read(path string) string {
	f.t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

func (f *serviceFixture) migrate() ServiceReport {
	f.t.Helper()
	f.calls, f.backups = nil, nil
	report, err := migrateServices(context.Background(), f.env)
	if err != nil {
		f.t.Fatalf("migrateServices: %v\nreport: %+v", err, report)
	}
	return report
}

// snapshot is every path under root with its bytes or link target.
func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch {
		case entry.Type()&fs.ModeSymlink != 0:
			target, _ := os.Readlink(path)
			tree[path] = "-> " + target
		case entry.IsDir():
			tree[path] = "dir"
		default:
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			info, _ := entry.Info()
			tree[path] = info.Mode().String() + " " + string(data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func sameTree(t *testing.T, before, after map[string]string) {
	t.Helper()
	for path, value := range before {
		if after[path] != value {
			t.Errorf("%s changed:\n%q\n->\n%q", path, value, after[path])
		}
	}
	for path := range after {
		if _, ok := before[path]; !ok {
			t.Errorf("%s was created", path)
		}
	}
}

func hasEntry(list []string, path string) bool {
	return slices.ContainsFunc(list, func(entry string) bool { return entry == path || strings.HasPrefix(entry, path+": ") })
}

const fakeScript = "#!/usr/bin/env bash\necho v0.29.0\n"

// legacyInstall lays out what a v0.29.0 `install.sh --global` plus `talos.sh ui
// --install-service` and one quality wakeup left behind, with the shipped
// script list narrowed to the fake talos.sh written here.
func (f *serviceFixture) legacyInstall() (dashboard, quality string) {
	f.t.Helper()
	script := filepath.Join(f.talos, "scripts/talos.sh")
	f.put(script, fakeScript, 0755)
	f.put(filepath.Join(f.talos, "scripts/talos-status.sh"), fakeScript+"#status\n", 0755)
	shipped := shippedScripts
	shippedScripts = map[string]string{"talos.sh": digest([]byte(fakeScript)), "talos-status.sh": digest([]byte(fakeScript + "#status\n"))}
	f.t.Cleanup(func() { shippedScripts = shipped })
	f.put(filepath.Join(f.talos, "logs/ui.log"), "", 0600)

	root := filepath.Join(f.home, "src/app")
	key, scope := serviceScope(root), serviceScope(f.talos)
	if f.env.GOOS == "darwin" {
		agents := filepath.Join(f.home, "Library/LaunchAgents")
		dashboard = filepath.Join(agents, DashboardLabel+".plist")
		f.put(dashboard, string(legacyDashboardPlist(script, "/usr/bin:/bin:/Users/me/bin", f.talos)), 0644)
		label := "dev.talos.quality." + key + "." + scope
		quality = filepath.Join(agents, label+".plist")
		q := qualityPlist{path: ServicePath + ":" + f.home + "/.local/bin", home: f.talos, label: label, root: root, args: []string{"/bin/bash", script, "quality", "due"}, hour: 9, minute: 5}
		f.put(quality, string(q.render()), 0644)
		f.loaded[f.domain()+"/"+DashboardLabel] = true
		f.loaded[f.domain()+"/"+label] = true
	} else {
		dir := filepath.Join(f.home, ".config/systemd/user")
		dashboard = filepath.Join(dir, DashboardUnit)
		f.put(dashboard, string(legacyDashboardUnit(script, "/usr/bin:/bin:/home/me/bin", f.talos)), 0644)
		stem := filepath.Join(dir, "talos-quality-"+key+"-"+scope)
		quality = stem + ".service"
		q := qualityService{cwd: root, path: ServicePath + ":" + f.home + "/.local/bin", home: f.talos, script: script}
		f.put(quality, string(q.render()), 0644)
		f.put(stem+".timer", "[Unit]\nDescription=Talos quality wakeup\n", 0644)
	}

	// Claude Code: v0.29.0's direct status line beside a setting of the user's.
	settings := map[string]any{"model": "opus", "statusLine": map[string]any{"type": "command", "command": "bash " + filepath.Join(f.talos, "scripts/talos-status.sh") + " --line", "padding": 0}}
	data, _ := json.MarshalIndent(settings, "", "  ")
	f.put(filepath.Join(f.claude, "settings.json"), string(data)+"\n", 0600)
	// Cursor: v0.29.0's chain wrapper in front of the user's own command.
	f.put(filepath.Join(f.home, ".cursor/cli-config.json"), `{"editor":"vim","statusLine":{"type":"command","command":"bash '`+filepath.Join(f.talos, "statusline-chain-cursor.sh")+`'"}}`+"\n", 0600)
	f.put(filepath.Join(f.talos, "statusline-chain-cursor.sh"), legacyWrapper+"\nORIG='my-line'\n", 0700)
	f.put(filepath.Join(f.talos, "statusline-previous-cursor.json"), `{"type":"command","command":"my-line"}`, 0600)

	f.put(filepath.Join(f.home, ".pi/agent/extensions/talos-status.ts"), legacyPiMarker+". Do not edit\nconst SCRIPT = \""+filepath.Join(f.talos, "scripts/talos-status.sh")+"\";\n", 0644)

	f.put(filepath.Join(f.claude, "skills/pipeline/SKILL.md"), "---\nname: pipeline\n---\n<!-- talos:alias -->\nRun /talos:pipeline.\n", 0644)
	f.put(filepath.Join(f.claude, "plugins/installed_plugins.json"), `{"version":2,"plugins":{"talos@talos":[{"scope":"user"}]}}`, 0600)

	// The manifest v0.29.0 rendered, from the release's own template.
	template, err := os.ReadFile(filepath.Join(release029.Tree(f.t), buzzTemplate))
	if err != nil {
		f.t.Fatal(err)
	}
	f.put(filepath.Join(f.talos, "buzz-plugin/manifest.json"), strings.ReplaceAll(string(template), "__TALOS_HOME__", f.talos), 0644)
	return dashboard, quality
}

func (f *serviceFixture) domain() string { return fmt.Sprintf("gui/%d", os.Getuid()) }

// requireNativeUnitMode: a migrated unit has the mode the native program
// writes (0600). `talos ui --install-service` and `talos quality` refuse to
// manage a unit that group or others can read, so a v0.29.0 0644 mode kept
// here would leave every later install unable to restart the dashboard.
func requireNativeUnitMode(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %o, want 0600 like the native program's units", path, st.Mode().Perm())
		}
	}
}

func TestMigrateServicesDarwin(t *testing.T) {
	f := newServiceFixture(t, "darwin")
	dashboard, quality := f.legacyInstall()
	report := f.migrate()
	if len(report.Manual) != 0 {
		t.Fatalf("manual: %q", report.Manual)
	}
	for _, path := range []string{dashboard, quality, filepath.Join(f.claude, "settings.json"), filepath.Join(f.home, ".cursor/cli-config.json"), filepath.Join(f.home, ".pi/agent/extensions/talos-status.ts"), filepath.Join(f.talos, "buzz-plugin/manifest.json")} {
		if !hasEntry(report.Migrated, path) {
			t.Errorf("not migrated: %s\n%q", path, report.Migrated)
		}
		if !slices.Contains(f.backups, path) {
			t.Errorf("not backed up before the change: %s", path)
		}
	}
	for _, path := range []string{filepath.Join(f.claude, "skills/pipeline/SKILL.md"), filepath.Join(f.talos, "scripts/talos.sh"), filepath.Join(f.talos, "scripts"), filepath.Join(f.talos, "statusline-chain-cursor.sh")} {
		if !hasEntry(report.Removed, path) {
			t.Errorf("not removed: %s\n%q", path, report.Removed)
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("still there: %s", path)
		}
	}

	// The dashboard: exactly the unit `talos ui --install-service` writes, with
	// the same arguments, TALOS_HOME and log as the v0.29.0 one.
	if got := f.read(dashboard); got != string(DashboardService(true, f.exe, f.talos, "")) {
		t.Fatalf("dashboard plist:\n%s", got)
	}
	requireNativeUnitMode(t, dashboard, quality)
	for _, want := range []string{"<string>" + f.exe + "</string><string>ui</string><string>--no-open</string><string>--service</string>", "<key>TALOS_HOME</key><string>" + f.talos + "</string>", "<key>StandardOutPath</key><string>" + f.talos + "/logs/ui.log</string>"} {
		if !strings.Contains(f.read(dashboard), want) {
			t.Errorf("dashboard plist lacks %s", want)
		}
	}
	q, ok := parseQualityPlist([]byte(f.read(quality)))
	if !ok || !slices.Equal(q.args, []string{f.exe, "quality", "due"}) || q.hour != 9 || q.minute != 5 || q.root != filepath.Join(f.home, "src/app") {
		t.Fatalf("quality plist: %+v\n%s", q, f.read(quality))
	}
	label := strings.TrimSuffix(filepath.Base(quality), ".plist")
	for _, want := range []string{
		"launchctl bootout " + f.domain() + "/" + DashboardLabel, "launchctl bootstrap " + f.domain() + " " + dashboard,
		"launchctl bootout " + f.domain() + "/" + label, "launchctl bootstrap " + f.domain() + " " + quality,
	} {
		if !slices.Contains(f.calls, want) {
			t.Errorf("missing %q in %q", want, f.calls)
		}
	}

	var settings map[string]any
	if err := json.Unmarshal([]byte(f.read(filepath.Join(f.claude, "settings.json"))), &settings); err != nil {
		t.Fatal(err)
	}
	line := settings["statusLine"].(map[string]any)
	if settings["model"] != "opus" || line["padding"] != float64(0) || !strings.HasPrefix(line["command"].(string), shellQuote(f.exe)+" status --line") {
		t.Fatalf("settings: %v", settings)
	}
	cursor := f.read(filepath.Join(f.home, ".cursor/cli-config.json"))
	if !strings.Contains(cursor, `"editor": "vim"`) || !strings.Contains(cursor, shellQuote(f.exe)+" statusline chain cursor ") {
		t.Fatalf("cursor settings: %s", cursor)
	}
	if !strings.HasPrefix(f.read(filepath.Join(f.home, ".pi/agent/extensions/talos-status.ts")), piStatusMarker) {
		t.Fatal("pi extension not native")
	}
	var manifest struct {
		Host struct {
			Processes []struct {
				Program string
				Args    []string
			}
		}
	}
	if err := json.Unmarshal([]byte(f.read(filepath.Join(f.talos, "buzz-plugin/manifest.json"))), &manifest); err != nil || manifest.Host.Processes[0].Program != f.exe || !slices.Equal(manifest.Host.Processes[0].Args, []string{"buzz"}) {
		t.Fatalf("buzz manifest: %+v %v", manifest, err)
	}
	if !strings.Contains(f.out.String(), "ui --install-service once") {
		t.Errorf("no note about the dashboard's own program: %s", f.out.String())
	}

	// Idempotent: nothing left to migrate, remove, run or write.
	before := snapshot(t, f.home)
	again := f.migrate()
	if len(again.Migrated)+len(again.Removed)+len(again.Manual) != 0 || len(f.calls) != 0 || len(f.backups) != 0 {
		t.Fatalf("second run: %+v calls %q backups %q", again, f.calls, f.backups)
	}
	sameTree(t, before, snapshot(t, f.home))
}

func TestMigrateServicesLinux(t *testing.T) {
	f := newServiceFixture(t, "linux")
	dashboard, quality := f.legacyInstall()
	report := f.migrate()
	if len(report.Manual) != 0 || !hasEntry(report.Migrated, dashboard) || !hasEntry(report.Migrated, quality) {
		t.Fatalf("report: %+v", report)
	}
	if got := f.read(dashboard); got != string(DashboardService(false, f.exe, f.talos, "")) {
		t.Fatalf("dashboard unit:\n%s", got)
	}
	requireNativeUnitMode(t, dashboard, quality)
	if got := f.read(dashboard); !strings.Contains(got, "ExecStart=\""+f.exe+"\" ui --no-open --service\n") || !strings.Contains(got, "StandardOutput=append:"+f.talos+"/logs/ui.log\n") {
		t.Fatalf("dashboard unit:\n%s", got)
	}
	// What native `talos quality` writes for the same wakeup.
	want := "[Unit]\nDescription=Talos quality due\n\n[Service]\nType=oneshot\nWorkingDirectory=" + filepath.Join(f.home, "src/app") +
		"\nEnvironment=\"PATH=" + ServicePath + ":" + f.home + "/.local/bin\"\nEnvironment=\"TALOS_HOME=" + f.talos + "\"\nExecStart=\"" + f.exe + "\" quality due\nUMask=0077\n"
	if got := f.read(quality); got != want {
		t.Fatalf("quality service:\n%s\nwant:\n%s", got, want)
	}
	changes := slices.DeleteFunc(f.calls, serviceInspection)
	if want := []string{"systemctl --user daemon-reload", "systemctl --user try-restart " + DashboardUnit, "systemctl --user daemon-reload"}; !slices.Equal(changes, want) {
		t.Fatalf("changes %q, want %q", changes, want)
	}
	if _, err := os.Stat(strings.TrimSuffix(quality, ".service") + ".timer"); err != nil {
		t.Fatal("timer removed")
	}
	before := snapshot(t, f.home)
	if again := f.migrate(); len(again.Migrated)+len(again.Removed) != 0 || len(f.calls) != 0 || len(f.backups) != 0 {
		t.Fatalf("second run: %+v calls %q", again, f.calls)
	}
	sameTree(t, before, snapshot(t, f.home))
}

func TestMigrateServicesDryRunOnlyInspects(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			f := newServiceFixture(t, goos)
			f.legacyInstall()
			f.env.DryRun = true
			before := snapshot(t, f.home)
			report := f.migrate()
			if len(report.Migrated) < 6 || len(report.Removed) < 3 {
				t.Fatalf("dry run planned too little: %+v", report)
			}
			if len(slices.DeleteFunc(f.calls, serviceInspection)) != 0 || len(f.backups) != 0 {
				t.Fatalf("dry run ran %q, backed up %q", f.calls, f.backups)
			}
			sameTree(t, before, snapshot(t, f.home))
		})
	}
}

// A dry run reports a status line as migrated only when the real run can
// rewrite it: leftovers trusts the dry run, and a status line it reports but
// the real run keeps would start the upgrade again on every install.
func TestMigrateServicesDryRunStatusLinesAgreeWithTheRealRun(t *testing.T) {
	wrapper := func(f *serviceFixture) string { return filepath.Join(f.talos, "statusline-chain-cursor.sh") }
	for name, spoil := range map[string]func(f *serviceFixture){
		"an edited wrapper": func(f *serviceFixture) { f.put(wrapper(f), "#!/bin/sh\nmy-line\n", 0700) },
		"a group-readable backup": func(f *serviceFixture) {
			if err := os.Chmod(filepath.Join(f.talos, "statusline-previous-cursor.json"), 0640); err != nil {
				f.t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newServiceFixture(t, "darwin")
			f.legacyInstall()
			spoil(f)
			cursor := filepath.Join(f.home, ".cursor/cli-config.json")
			f.env.DryRun = true
			dry := f.migrate()
			f.env.DryRun = false
			real := f.migrate()
			for _, r := range []ServiceReport{dry, real} {
				for _, item := range r.Migrated {
					if strings.HasPrefix(item, cursor+":") {
						t.Errorf("reported as migrated: %s", item)
					}
				}
				if !slices.ContainsFunc(r.Manual, func(m string) bool { return strings.HasPrefix(m, cursor+":") }) {
					t.Errorf("not left for the user: %q", r.Manual)
				}
			}
		})
	}
}

func TestMigrateServicesLeavesCustomContentAndReportsReferences(t *testing.T) {
	f := newServiceFixture(t, "darwin")
	dashboard, quality := f.legacyInstall()
	// An edited dashboard (an extra variable) and a wakeup of another home.
	f.put(dashboard, strings.Replace(f.read(dashboard), "    <key>TALOS_HOME</key>", "    <key>TALOS_UI_DEBUG</key>\n    <string>1</string>\n    <key>TALOS_HOME</key>", 1), 0644)
	other := filepath.Join(f.home, "other")
	label := "dev.talos.quality." + serviceScope("/x") + "." + serviceScope(other)
	foreign := filepath.Join(filepath.Dir(quality), label+".plist")
	q := qualityPlist{path: "/usr/bin", home: other, label: label, root: "/x", args: []string{"/bin/bash", other + "/scripts/talos.sh", "quality", "due"}, hour: 1, minute: 2}
	f.put(foreign, string(q.render()), 0644)
	// A hook and permission rule of the user's, a foreign status line, the
	// user's own skill of a retired name, and rc files.
	f.put(filepath.Join(f.claude, "settings.json"), `{"statusLine":{"type":"command","command":"starship prompt"},"hooks":{"Stop":[{"hooks":[{"type":"command","command":"~/.talos/scripts/talos-usage-hook.sh"}]}]},"permissions":{"allow":["Bash($TALOS_HOME/scripts/pipeline-vcs.sh:*)"]}}`, 0600)
	f.put(filepath.Join(f.claude, "skills/pipeline-setup/SKILL.md"), "---\nname: pipeline-setup\n---\nMy own setup skill.\n", 0644)
	f.put(filepath.Join(f.home, ".zshrc"), "export PATH=$PATH:~/bin\nalias t=\"$HOME/.talos/scripts/talos.sh\"\n", 0644)
	f.put(filepath.Join(f.home, ".bashrc"), "# talos.sh used to live here\n", 0644)
	f.put(filepath.Join(f.home, ".config/fish/conf.d/talos.fish"), "alias tl 'bash ~/src/talos/scripts/talos.sh'\n", 0644)
	untouched := []string{dashboard, foreign, filepath.Join(f.claude, "settings.json"), filepath.Join(f.claude, "skills/pipeline-setup/SKILL.md"), filepath.Join(f.home, ".zshrc"), filepath.Join(f.home, ".bashrc"), filepath.Join(f.home, ".config/fish/conf.d/talos.fish"), filepath.Join(f.talos, "scripts/talos.sh")}
	before := map[string]string{}
	for _, path := range untouched {
		before[path] = f.read(path)
	}

	report := f.migrate()
	for path, data := range before {
		if f.read(path) != data {
			t.Errorf("custom content changed: %s", path)
		}
		if slices.Contains(f.backups, path) || hasEntry(report.Migrated, path) || hasEntry(report.Removed, path) {
			t.Errorf("custom content touched: %s", path)
		}
	}
	for _, want := range []string{
		dashboard + ": is not the dashboard unit v0.29.0 wrote",
		foreign + ": is a quality wakeup of TALOS_HOME " + other,
		filepath.Join(f.claude, "settings.json") + ": hooks.Stop[0].hooks[0].command, permissions.allow[0] call the v0.29.0 scripts",
		filepath.Join(f.home, ".zshrc") + ": line 2 calls the v0.29.0 shell scripts",
		filepath.Join(f.home, ".config/fish/conf.d/talos.fish") + ": line 1 calls",
		filepath.Join(f.talos, "scripts") + ": kept",
	} {
		if !slices.ContainsFunc(report.Manual, func(line string) bool { return strings.HasPrefix(line, want) }) {
			t.Errorf("manual lacks %q:\n%s", want, strings.Join(report.Manual, "\n"))
		}
	}
	if hasEntry(report.Manual, filepath.Join(f.home, ".bashrc")) {
		t.Error("a comment was reported")
	}
	// The proven items are still migrated.
	if !hasEntry(report.Migrated, quality) {
		t.Errorf("own quality wakeup not migrated: %q", report.Migrated)
	}
	if slices.ContainsFunc(f.calls, func(call string) bool {
		return strings.Contains(call, DashboardLabel) && !strings.Contains(call, "print")
	}) {
		t.Errorf("a custom dashboard job was controlled: %q", f.calls)
	}
}

func TestMigrateServicesKeepsUnprovenScriptsAndUnregisteredSkills(t *testing.T) {
	f := newServiceFixture(t, "linux")
	f.legacyInstall()
	f.put(filepath.Join(f.talos, "scripts/talos-status.sh"), fakeScript+"# my edit\n", 0755)
	f.put(filepath.Join(f.talos, "scripts/mine.sh"), "echo mine\n", 0755)
	report := f.migrate()
	if !hasEntry(report.Removed, filepath.Join(f.talos, "scripts/talos.sh")) || hasEntry(report.Removed, filepath.Join(f.talos, "scripts")) {
		t.Fatalf("removed: %q", report.Removed)
	}
	for _, name := range []string{"talos-status.sh", "mine.sh"} {
		if _, err := os.Stat(filepath.Join(f.talos, "scripts", name)); err != nil {
			t.Errorf("unproven %s removed", name)
		}
	}
	if !slices.ContainsFunc(report.Manual, func(line string) bool {
		return strings.HasPrefix(line, filepath.Join(f.talos, "scripts")+": left in place") && strings.Contains(line, "mine.sh") && strings.Contains(line, "talos-status.sh")
	}) {
		t.Fatalf("manual: %q", report.Manual)
	}

	g := newServiceFixture(t, "darwin")
	g.legacyInstall()
	if err := os.Remove(filepath.Join(g.claude, "plugins/installed_plugins.json")); err != nil {
		t.Fatal(err)
	}
	report = g.migrate()
	skill := filepath.Join(g.claude, "skills/pipeline/SKILL.md")
	if _, err := os.Stat(skill); err != nil || hasEntry(report.Removed, skill) || !hasEntry(report.Manual, skill) {
		t.Fatalf("skill without a registered plugin: %v %+v", err, report)
	}
	if _, err := os.Stat(filepath.Join(g.talos, "scripts/talos.sh")); err != nil {
		t.Fatal("scripts removed while a kept skill may still call them")
	}
}

func TestMigrateServicesRefusesSymlinksLeavingHome(t *testing.T) {
	f := newServiceFixture(t, "darwin")
	outside := t.TempDir()
	plist := filepath.Join(outside, "agents", DashboardLabel+".plist")
	f.put(plist, string(legacyDashboardPlist(filepath.Join(f.talos, "scripts/talos.sh"), "/usr/bin", f.talos)), 0644)
	f.put(filepath.Join(outside, "scripts/talos.sh"), fakeScript, 0755)
	f.put(filepath.Join(outside, "zshrc"), "alias t=~/.talos/scripts/talos.sh\n", 0644)
	if err := os.MkdirAll(filepath.Join(f.home, "Library"), 0700); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		filepath.Join(f.home, "Library/LaunchAgents"): filepath.Join(outside, "agents"),
		filepath.Join(f.talos, "scripts"):             filepath.Join(outside, "scripts"),
		filepath.Join(f.home, ".zshrc"):               filepath.Join(outside, "zshrc"),
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	before := snapshot(t, outside)
	report := f.migrate()
	sameTree(t, before, snapshot(t, outside))
	if len(report.Migrated)+len(report.Removed) != 0 || len(f.calls) != 0 || len(f.backups) != 0 {
		t.Fatalf("followed a link: %+v calls %q backups %q", report, f.calls, f.backups)
	}
	for _, want := range []string{
		filepath.Join(f.home, "Library/LaunchAgents") + ": is or is under the symbolic link",
		filepath.Join(f.talos, "scripts") + ": is or is under the symbolic link",
		filepath.Join(f.home, ".zshrc") + ": is a symbolic link out of HOME and was not read",
	} {
		if !slices.ContainsFunc(report.Manual, func(line string) bool { return strings.HasPrefix(line, want) }) {
			t.Errorf("manual lacks %q:\n%s", want, strings.Join(report.Manual, "\n"))
		}
	}
}

func TestMigrateServicesRestoresDashboardWhenBootstrapFails(t *testing.T) {
	f := newServiceFixture(t, "darwin")
	dashboard, _ := f.legacyInstall()
	old := f.read(dashboard)
	f.failBootstrap = true
	f.calls = nil
	_, err := migrateServices(context.Background(), f.env)
	if err == nil || !strings.Contains(err.Error(), "bootstrap") {
		t.Fatalf("err = %v", err)
	}
	if f.read(dashboard) != old || !f.loaded[f.domain()+"/"+DashboardLabel] {
		t.Fatalf("v0.29.0 dashboard not restored and loaded: %q", f.calls)
	}
}

// The parsers above accept what v0.29.0 really wrote: run its own generators
// (talos-ui-service.sh and talos_quality_service.py from the tag) against fake
// service managers, then migrate the result.
func TestMigrateServicesAcceptsRealV029Units(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			ui, err := exec.Command("git", "show", "v0.29.0:scripts/talos-ui-service.sh").Output()
			if err != nil {
				t.Skip("v0.29.0 tag not available")
			}
			quality, err := exec.Command("git", "show", "v0.29.0:scripts/talos_quality_service.py").Output()
			if err != nil {
				t.Skip("v0.29.0 tag not available")
			}
			python, err := exec.LookPath("python3")
			if err != nil {
				t.Skip("python3 not available")
			}
			f := newServiceFixture(t, goos)
			scripts := filepath.Join(f.talos, "scripts")
			f.put(filepath.Join(scripts, "talos-ui-service.sh"), string(ui), 0755)
			f.put(filepath.Join(scripts, "talos_quality_service.py"), string(quality), 0644)
			f.put(filepath.Join(scripts, "talos.sh"), fakeScript, 0755)
			bin := filepath.Join(t.TempDir(), "bin")
			system := map[string]string{"darwin": "Darwin", "linux": "Linux"}[goos]
			f.put(filepath.Join(bin, "uname"), "#!/bin/sh\necho "+system+"\n", 0755)
			f.put(filepath.Join(bin, "launchctl"), "#!/bin/sh\nexit 0\n", 0755)
			f.put(filepath.Join(bin, "systemctl"), "#!/bin/sh\nexit 0\n", 0755)
			env := append(os.Environ(), "PATH="+bin+":/usr/bin:/bin")
			cmd := exec.Command("bash", filepath.Join(scripts, "talos-ui-service.sh"), "--install-service")
			cmd.Env = env
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("v0.29.0 talos-ui-service.sh: %v\n%s", err, out)
			}
			root := filepath.Join(f.home, "src/app")
			cmd = exec.Command(python, "-I", "-c", `import sys, types
sys.path.insert(0, sys.argv[1])
import talos_quality_service as q
q.sys = types.SimpleNamespace(platform=sys.argv[2])
q.install(sys.argv[3], sys.argv[4], sys.argv[5], "09:05")`, scripts, goos, serviceScope(root), root, f.talos)
			cmd.Env = env
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("v0.29.0 talos_quality_service.py: %v\n%s", err, out)
			}
			report := f.migrate()
			// The fake talos.sh is not the shipped one, so the scripts stay.
			if want := []string{scripts + ": left in place: Talos cannot prove that v0.29.0 shipped these unchanged (talos.sh)"}; !slices.Equal(report.Manual, want) || len(report.Migrated) != 2 {
				t.Fatalf("real v0.29.0 units: %+v", report)
			}
		})
	}
}

// The embedded list is what v0.29.0 shipped.
func TestShippedScriptsMatchV029(t *testing.T) {
	list, err := exec.Command("git", "ls-tree", "-r", "--name-only", "v0.29.0", "--", "../../scripts").Output()
	if err != nil {
		t.Skip("v0.29.0 tag not available")
	}
	count := 0
	for _, path := range strings.Fields(string(list)) {
		path = strings.TrimPrefix(path, "../../")
		name := strings.TrimPrefix(path, "scripts/")
		if strings.Contains(name, "/") || !strings.HasSuffix(name, ".sh") && !strings.HasSuffix(name, ".py") {
			continue
		}
		data, err := exec.Command("git", "show", "v0.29.0:"+path).Output()
		if err != nil {
			t.Fatal(err)
		}
		if shippedScripts[name] != digest(data) {
			t.Errorf("%s: embedded hash differs from v0.29.0", name)
		}
		count++
	}
	if count != len(shippedScripts) {
		t.Errorf("v0.29.0 shipped %d scripts, the list has %d", count, len(shippedScripts))
	}
}

func TestBuzzTemplate029IsTheRelease(t *testing.T) {
	shipped, err := os.ReadFile(filepath.Join(release029.Tree(t), buzzTemplate))
	if err != nil {
		t.Fatal(err)
	}
	if string(shipped) != buzzTemplate029 {
		t.Errorf("buzzTemplate029 is not v0.29.0's %s:\n%s", buzzTemplate, shipped)
	}
}

package e2e

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// REQ isolation: a path outside the sandbox is caught, one inside is not.
func TestIsolationGuard(t *testing.T) {
	s := newSandbox(t)
	if err := within(s.Root, s.Talos); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"/", os.TempDir(), filepath.Dir(s.Root), "relative/path"} {
		if err := within(s.Root, bad); err == nil {
			t.Errorf("within(%q) accepted a path outside the sandbox", bad)
		}
	}
	// A symlink inside the sandbox that leads out of it is outside.
	out := t.TempDir()
	link := filepath.Join(s.Home, "escape")
	if err := os.Symlink(out, link); err != nil {
		t.Fatal(err)
	}
	if err := within(s.Root, filepath.Join(link, "x")); err == nil {
		t.Error("a symlink leaving the sandbox was accepted")
	}
	// The child environment names only sandbox directories.
	for _, kv := range s.Env() {
		if strings.HasPrefix(kv, "HOME=") && kv != "HOME="+s.Home {
			t.Errorf("HOME leaked: %s", kv)
		}
	}
	for _, kv := range s.Env() {
		if strings.HasPrefix(kv, "TALOS_") || strings.HasPrefix(kv, "CLAUDE") && !strings.HasPrefix(kv, "CLAUDE_CONFIG_DIR=") {
			if !strings.Contains(kv, s.Root) {
				t.Errorf("an inherited variable leaked into the child: %s", kv)
			}
		}
	}
}

// REQ isolation: the fake service managers are first on PATH and only log.
func TestFakeServiceManagers(t *testing.T) {
	s := newSandbox(t)
	for _, c := range [][]string{{"launchctl", "bootout", "gui/1/dev.talos.ui"}, {"systemctl", "--user", "daemon-reload"}} {
		if res := s.Run(s.Home, nil, "sh", "-c", "exec "+strings.Join(c, " ")); res.Code != 0 {
			t.Fatalf("%v: %s", c, res.Out())
		}
	}
	calls := s.Calls()
	if len(calls) != 2 || calls[0] != "launchctl bootout gui/1/dev.talos.ui" || calls[1] != "systemctl --user daemon-reload" {
		t.Errorf("fake log = %q", calls)
	}
	if res := s.Run(s.Home, nil, "sh", "-c", "command -v launchctl systemctl"); !strings.Contains(res.Stdout, s.Bin) || strings.Contains(res.Stdout, "/bin/launchctl") {
		t.Errorf("a real service manager is reachable: %q", res.Stdout)
	}
	// launchctl print finds a job only between bootstrap and bootout.
	for _, step := range []struct {
		cmd  string
		code int
	}{
		{"launchctl print gui/1/dev.talos.ui", 113},
		{"launchctl bootstrap gui/1 " + filepath.Join(s.Home, "Library/LaunchAgents/dev.talos.ui.plist"), 0},
		{"launchctl print gui/1/dev.talos.ui", 0},
		{"launchctl bootout gui/1/dev.talos.ui", 0},
		{"launchctl print gui/1/dev.talos.ui", 113},
	} {
		if res := s.Run(s.Home, nil, "sh", "-c", "exec "+step.cmd); res.Code != step.code {
			t.Errorf("%s exited %d, want %d: %s", step.cmd, res.Code, step.code, res.Out())
		}
	}
}

// REQ snapshot: byte, mode, link target and presence are each detected, and
// times are not.
func TestSnapshotDetectsEveryKindOfChange(t *testing.T) {
	s := newSandbox(t)
	file := s.Write("a/file", "one\n", 0o600)
	s.Write("a/other", "two\n", 0o644)
	if err := os.Symlink("file", filepath.Join(s.Home, "a/link")); err != nil {
		t.Fatal(err)
	}
	base := s.Snap()
	requireSame(t, "an untouched tree", base, s.Snap())

	if err := os.Chtimes(file, time.Unix(1, 0), time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "a touched mtime", base, s.Snap())

	mutate := map[string]func(){
		"bytes": func() { os.WriteFile(file, []byte("uno\n"), 0o600) },
		"mode":  func() { os.Chmod(file, 0o644) },
		"link": func() {
			os.Remove(filepath.Join(s.Home, "a/link"))
			os.Symlink("other", filepath.Join(s.Home, "a/link"))
		},
		"remove": func() { os.Remove(filepath.Join(s.Home, "a/other")) },
		"add":    func() { os.WriteFile(filepath.Join(s.Home, "a/new"), nil, 0o600) },
	}
	for name, fn := range mutate {
		fn()
		if diff := base.Diff(s.Snap()); len(diff) != 1 {
			t.Errorf("%s: want exactly one difference, got %q", name, diff)
		}
		// restore
		s.Write("a/file", "one\n", 0o600)
		os.Remove(filepath.Join(s.Home, "a/link"))
		os.Symlink("file", filepath.Join(s.Home, "a/link"))
		s.Write("a/other", "two\n", 0o644)
		os.Remove(filepath.Join(s.Home, "a/new"))
		requireSame(t, "after restoring "+name, base, s.Snap())
	}
}

// REQ fixture: the v0.29.0 tag extracts to a shell-only tree whose own
// installer runs inside the sandbox and writes nothing outside it.
func TestV029FixtureInstalls(t *testing.T) {
	tree := v029Tree(t)
	if _, err := os.Stat(filepath.Join(tree, "go.mod")); err == nil {
		t.Fatal("the fixture has a go.mod: it is not the shell-only v0.29.0 tree")
	}
	s := newSandbox(t)
	s.Write(".claude/settings.json", userSettings, 0o600)
	s.OldInstall(tree)
	for _, rel := range []string{".talos/skills", ".talos/scripts", ".claude/settings.json"} {
		if _, err := os.Stat(filepath.Join(s.Home, rel)); err != nil {
			t.Errorf("the %s install left no %s: %v", priorTag, rel, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(s.Talos, "bin", "talos")); err == nil {
		t.Error("a v0.29.0 install must not contain the native program")
	}
	if got := s.Calls(); len(got) != 0 {
		t.Errorf("the old installer called a service manager: %q", got)
	}
}

// REQ fresh install: on an empty home the native installer installs, in the
// sandbox only.
func TestFreshInstall(t *testing.T) {
	s := newSandbox(t)
	bin := nativeBinary(t, "")
	res := s.Native(bin, nil, "install", "--global")
	if res.Code != 0 {
		t.Fatalf("install --global exited %d:\n%s", res.Code, res.Out())
	}
	exe := filepath.Join(s.Talos, "bin", "talos")
	want, _ := os.ReadFile(bin)
	got, err := os.ReadFile(exe)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("%s is not the program that ran install: %v", exe, err)
	}
	if st, _ := os.Stat(exe); st.Mode().Perm() != 0o700 {
		t.Errorf("native program mode = %v, want 0700", st.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(s.Talos, "skills", "setup", "SKILL.md")); err != nil {
		t.Errorf("no playbooks installed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.Talos, "backups")); err == nil {
		t.Error("a fresh install has nothing to back up, but made a backups directory")
	}
	if calls := mutatingCalls(s.Calls()); len(calls) > 0 {
		t.Errorf("a fresh install changed a service: %q", calls)
	}
}

// REQ repeat: a second install right after changes nothing.
func TestRepeatedFreshInstallChangesNothing(t *testing.T) {
	s := newSandbox(t)
	bin := nativeBinary(t, "")
	if res := s.Native(bin, nil, "install", "--global"); res.Code != 0 {
		t.Fatalf("first install: %s", res.Out())
	}
	first := s.Snap(true)
	calls := len(s.Calls())
	if res := s.Native(bin, nil, "install", "--global"); res.Code != 0 {
		t.Fatalf("second install: %s", res.Out())
	}
	requireSame(t, "a second install --global", first, s.Snap(true))
	if got := s.Calls(); len(got) != calls {
		t.Errorf("the second install called a service manager: %q", got[calls:])
	}
}

// REQ upgrade: a v0.29.0 install becomes the native install as one
// transaction: an inactive 0700 backup with a manifest, Talos-owned items
// migrated, the service manager driven, and everything of the user's
// preserved byte for byte.
func TestUpgradeFromV029(t *testing.T) {
	layouts(t, func(t *testing.T, goos string) {
		w := newWorld(t, goos)
		bin := nativeBinary(t, "")
		before := w.Snap()
		res := w.Native(bin, w.upgradeEnv(), "install", "--global")
		if res.Code != 0 {
			t.Fatalf("install --global exited %d:\n%s", res.Code, res.Out())
		}
		after := w.Snap()
		requirePreserved(t, before, after, w.Preserved)
		w.requireMigrated(t, w.Calls())
		w.requireBackupCovers(t, before, after)
	})
}

// REQ idempotent: an upgrade followed at once by another install
// changes nothing, makes no second backup and calls no service manager.
func TestRepeatAfterUpgradeChangesNothing(t *testing.T) {
	layouts(t, func(t *testing.T, goos string) {
		w := newWorld(t, goos)
		bin := nativeBinary(t, "")
		if res := w.Native(bin, w.upgradeEnv(), "install", "--global"); res.Code != 0 {
			t.Fatalf("upgrade: %s", res.Out())
		}
		first, calls := w.Snap(true), len(w.Calls())
		res := w.Native(bin, w.upgradeEnv(), "install", "--global")
		if res.Code != 0 {
			t.Fatalf("second install exited %d:\n%s", res.Code, res.Out())
		}
		requireSame(t, "a second install --global after the upgrade", first, w.Snap(true))
		if got := mutatingCalls(w.Calls()[calls:]); len(got) > 0 {
			t.Errorf("the second install changed a service: %q", got)
		}
	})
}

// REQ dry run: --dry-run writes nothing and changes no service.
func TestDryRunWritesNothing(t *testing.T) {
	layouts(t, func(t *testing.T, goos string) {
		w := newWorld(t, goos)
		before := w.Snap(true)
		res := w.Native(nativeBinary(t, ""), w.upgradeEnv(), "install", "--global", "--dry-run")
		if res.Code != 0 {
			t.Fatalf("install --global --dry-run exited %d:\n%s", res.Code, res.Out())
		}
		requireSame(t, "--dry-run", before, w.Snap(true))
		if got := mutatingCalls(w.Calls()); len(got) > 0 {
			t.Errorf("--dry-run changed a service: %q", got)
		}
		if strings.TrimSpace(res.Stdout) == "" {
			t.Error("--dry-run printed no plan")
		}
	})
}

const runID = "0123456789abcdef0123456789abcdef"

// REQ refuse while live: a live run stops the upgrade before it
// changes anything.
func TestRefusesWhileRunIsLive(t *testing.T) {
	t.Parallel()
	w := newWorld(t, hostOS)
	w.holdLiveRun(runID)
	before := w.Snap(true)
	res := w.Native(nativeBinary(t, ""), w.upgradeEnv(), "install", "--global")
	if res.Code == 0 {
		t.Fatalf("the upgrade ran while a run was live:\n%s", res.Out())
	}
	if !strings.Contains(res.Stderr, "live run "+runID) || !strings.Contains(res.Stderr, `scripts/talos.sh" run --list`) {
		t.Errorf("the refusal must identify the live run and explain how to list it before the native program is installed: %q", res.Stderr)
	}
	requireSame(t, "a refused upgrade", before, w.Snap(true))
	if got := mutatingCalls(w.Calls()); len(got) > 0 {
		t.Errorf("a refused upgrade changed a service: %q", got)
	}
}

// REQ refuse unresolved work: an interrupted run nobody settled
// stops the upgrade before it changes anything.
func TestRefusesWhileWorkIsUnresolved(t *testing.T) {
	t.Parallel()
	w := newWorld(t, hostOS)
	w.leaveInterruptedRun(runID)
	before := w.Snap(true)
	res := w.Native(nativeBinary(t, ""), w.upgradeEnv(), "install", "--global")
	if res.Code == 0 || !strings.Contains(res.Stderr, "unfinished run "+runID) {
		t.Fatalf("expected refusal for the unfinished run:\n%s", res.Out())
	}
	requireSame(t, "a refused upgrade", before, w.Snap(true))
	if got := mutatingCalls(w.Calls()); len(got) > 0 {
		t.Errorf("a refused upgrade changed a service: %q", got)
	}
}

// REQ rollback: `talos install --rollback` puts the newest backup
// back byte for byte.
func TestRollbackRestoresBackup(t *testing.T) {
	layouts(t, func(t *testing.T, goos string) {
		w := newWorld(t, goos)
		bin := nativeBinary(t, "")
		before := w.Snap()
		if res := w.Native(bin, w.upgradeEnv(), "install", "--global"); res.Code != 0 {
			t.Fatalf("upgrade: %s", res.Out())
		}
		upgraded := len(w.Calls())
		res := w.Native(bin, w.upgradeEnv(), "install", "--rollback")
		if res.Code != 0 {
			t.Fatalf("install --rollback exited %d:\n%s", res.Code, res.Out())
		}
		// Directories the upgrade created may remain empty; every file, mode
		// and link of the old install must be back.
		requireSame(t, "the home after --rollback", before.FilesOnly(), w.Snap().FilesOnly())
		// The service manager still holds the native unit the upgrade loaded
		// until the rollback loads the restored one.
		calls := w.Calls()[upgraded:]
		if goos == "darwin" {
			wantCall(t, calls, "launchctl", "bootout", "dev.talos.ui")
			wantCall(t, calls, "launchctl", "bootstrap", filepath.Join(w.Home, w.Unit))
		} else {
			wantCall(t, calls, "systemctl", "--user", "daemon-reload")
			wantCall(t, calls, "systemctl", "--user", "try-restart", "talos-ui.service")
		}
	})
}

// REQ rollback, no backup: with nothing to restore, --rollback says
// so and changes nothing.
func TestRollbackWithoutBackupChangesNothing(t *testing.T) {
	s := newSandbox(t)
	bin := nativeBinary(t, "")
	if res := s.Native(bin, nil, "install", "--global"); res.Code != 0 {
		t.Fatalf("install: %s", res.Out())
	}
	before := s.Snap(true)
	res := s.Native(bin, nil, "install", "--rollback")
	if res.Code == 0 || strings.TrimSpace(res.Stderr) == "" {
		t.Errorf("--rollback with no backup: exit %d, stderr %q", res.Code, res.Stderr)
	}
	requireSame(t, "--rollback with no backup", before, s.Snap(true))
}

// REQ shell rollback: `bash install.sh --rollback` still swaps back to
// bin/talos.previous, the program the last update replaced. This does not need
// an upgrade: it is the update-to-update path of native installs.
func TestInstallShRollbackSwapsToPrevious(t *testing.T) {
	s := newSandbox(t)
	older, newer := nativeBinary(t, "a"), nativeBinary(t, "b")
	if res := s.Native(older, nil, "install", "--global"); res.Code != 0 {
		t.Fatalf("install older: %s", res.Out())
	}
	if res := s.Native(newer, nil, "install", "--global"); res.Code != 0 {
		t.Fatalf("install newer: %s", res.Out())
	}
	exe := filepath.Join(s.Talos, "bin", "talos")
	read := func(p string) []byte {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if !bytes.Equal(read(exe), read(newer)) || !bytes.Equal(read(exe+".previous"), read(older)) {
		t.Fatal("setup: bin/talos is not the newer program with the older as talos.previous")
	}
	res := s.Run(repoDir, nil, "bash", filepath.Join(repoDir, "install.sh"), "--rollback")
	if res.Code != 0 {
		t.Fatalf("install.sh --rollback exited %d:\n%s", res.Code, res.Out())
	}
	if !bytes.Equal(read(exe), read(older)) || !bytes.Equal(read(exe+".previous"), read(newer)) {
		t.Error("install.sh --rollback did not swap bin/talos and bin/talos.previous")
	}
	// And again: the second --rollback undoes the first.
	if res := s.Run(repoDir, nil, "bash", filepath.Join(repoDir, "install.sh"), "--rollback"); res.Code != 0 {
		t.Fatalf("second install.sh --rollback: %s", res.Out())
	}
	if !bytes.Equal(read(exe), read(newer)) {
		t.Error("a second install.sh --rollback did not undo the first")
	}
}

// REQ interrupted upgrade: an upgrade stopped at any journal step
// is detected on the next run and completed or restored, never left half done.
func TestInterruptedUpgradeRecovers(t *testing.T) {
	for _, step := range journalSteps {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, hostOS)
			bin := nativeBinary(t, "")
			before := w.Snap()
			res := w.Native(bin, w.upgradeEnv(failAtEnv+"="+step), "install", "--global")
			if res.Code == 0 {
				t.Fatalf("%s=%s did not stop the upgrade:\n%s", failAtEnv, step, res.Out())
			}
			// Whatever state it stopped in, the user's own files are intact.
			requirePreserved(t, before, w.Snap(), w.Preserved)

			// A recovery that restores runs the upgrade again, so only its own
			// calls count. One that completes (stopped at "commit", after the
			// switch) changes no service: the interrupted run migrated them.
			interrupted := len(w.Calls())
			if step == "commit" {
				interrupted = 0
			}
			res = w.Native(bin, w.upgradeEnv(), "install", "--global")
			if res.Code != 0 {
				t.Fatalf("the install after the interruption exited %d:\n%s", res.Code, res.Out())
			}
			after := w.Snap()
			requirePreserved(t, before, after, w.Preserved)
			w.requireMigrated(t, w.Calls()[interrupted:])

			// Recovery is itself stable: another run changes nothing.
			settled, calls := w.Snap(true), len(w.Calls())
			if res := w.Native(bin, w.upgradeEnv(), "install", "--global"); res.Code != 0 {
				t.Fatalf("a run after recovery: %s", res.Out())
			}
			requireSame(t, "a run after recovery", settled, w.Snap(true))
			if got := mutatingCalls(w.Calls()[calls:]); len(got) > 0 {
				t.Errorf("a settled install changed a service: %q", got)
			}
		})
	}
}

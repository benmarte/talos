package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Losing the process inside bootout leaves the service manager empty, so a
// fresh print cannot distinguish a stopped job from a job we must restart.
func TestLaunchdBootoutRecovery(t *testing.T) {
	for _, phase := range []string{"upgrade", "rollback"} {
		t.Run(phase, func(t *testing.T) {
			o := transactionHome(t)
			o.GOOS = "darwin"
			script := filepath.Join(o.Home, "scripts/talos.sh")
			putPrivate(t, script, shellEntryHeader+"\n")
			unit := filepath.Join(o.UserHome, "Library/LaunchAgents", DashboardLabel+".plist")
			legacy := string(legacyDashboardPlist(script, "/usr/bin:/bin", o.Home))
			putPrivate(t, unit, legacy)
			target := launchdDomain() + "/" + DashboardLabel
			manager := &serviceFixture{home: o.UserHome, loaded: map[string]bool{target: true}}
			o.RunService = manager.run
			if phase == "rollback" {
				if err := o.apply(t.Context()); err != nil {
					t.Fatal(err)
				}
				o.Rollback = true
			}
			o.RunService = func(ctx context.Context, name string, args ...string) (string, error) {
				out, err := manager.run(ctx, name, args...)
				if args[0] == "bootout" {
					return "", errCrashed
				}
				return out, err
			}
			if err := o.apply(t.Context()); !errors.Is(err, errCrashed) || manager.loaded[target] {
				t.Fatalf("interruption: %v, calls %q", err, manager.calls)
			}

			// Even a second interruption during a journal append must not
			// hide the pending bootstrap from the next recovery attempt.
			path := filepath.Join(o.Home, journalName)
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteString(`{"step":"re`)
			if err := errors.Join(err, f.Close()); err != nil {
				t.Fatal(err)
			}
			o.Rollback = false
			manager.failBootstrap = true
			o.RunService = manager.run
			if err := o.apply(t.Context()); err == nil || !strings.Contains(err.Error(), "bootstrap failed") || !strings.Contains(err.Error(), "bash install.sh --global") {
				t.Fatalf("failed bootstrap did not leave recovery instructions: %v", err)
			}
			var loaded []string
			o.RunService = func(ctx context.Context, name string, args ...string) (string, error) {
				if args[0] == "bootstrap" {
					loaded = append(loaded, statusRead(t, args[2]))
				}
				return manager.run(ctx, name, args...)
			}
			if err := o.apply(t.Context()); err != nil {
				t.Fatal(err)
			}
			want := []string{legacy}
			if phase == "upgrade" {
				want = append(want, string(DashboardService(true, o.Executable, o.Home, "")))
			}
			if !manager.loaded[target] || !slices.Equal(loaded, want) {
				t.Fatalf("jobs bootstrapped from %q, want %q; calls %q", loaded, want, manager.calls)
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("journal after successful recovery: %v", err)
			}
		})
	}
}

// A user can deliberately stop a job between a committed upgrade and a
// rollback. The upgrade's old loaded state must not leak into that rollback.
func TestRollbackDoesNotStartStoppedLaunchdJob(t *testing.T) {
	o := transactionHome(t)
	o.GOOS = "darwin"
	script := filepath.Join(o.Home, "scripts/talos.sh")
	putPrivate(t, script, shellEntryHeader+"\n")
	unit := filepath.Join(o.UserHome, "Library/LaunchAgents", DashboardLabel+".plist")
	legacy := string(legacyDashboardPlist(script, "/usr/bin:/bin", o.Home))
	putPrivate(t, unit, legacy)
	target := launchdDomain() + "/" + DashboardLabel
	manager := &serviceFixture{home: o.UserHome, loaded: map[string]bool{target: true}}
	o.RunService = manager.run
	if err := o.apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	delete(manager.loaded, target)
	o.Rollback = true
	o.RunService = func(context.Context, string, ...string) (string, error) {
		return "", &os.PathError{Op: "exec", Path: "launchctl", Err: os.ErrNotExist}
	}
	if err := o.apply(t.Context()); err == nil || !strings.Contains(err.Error(), "launchctl print") {
		t.Fatalf("missing manager mistaken for unloaded job: %v", err)
	}
	// A retry must not follow a plist redirected between invocations.
	if err := os.Remove(unit); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(script, unit); err != nil {
		t.Fatal(err)
	}
	o.Rollback, o.RunService = false, manager.run
	if err := o.apply(t.Context()); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("unsafe service reload: %v", err)
	}
	if err := os.Remove(unit); err != nil {
		t.Fatal(err)
	}
	putPrivate(t, unit, legacy)
	if err := o.apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	if manager.loaded[target] || statusRead(t, unit) != legacy {
		t.Fatalf("rollback changed a stopped job: %q", manager.calls)
	}
}

func TestServiceReloadAfterRestoredInterruption(t *testing.T) {
	for _, phase := range []string{"abandon", "resume", "rollback"} {
		t.Run(phase, func(t *testing.T) {
			o := transactionHome(t)
			o.GOOS = "linux"
			unit := filepath.Join(o.UserHome, ".config/systemd/user", DashboardUnit)
			other := filepath.Join(o.Home, "scripts/talos.sh")
			putPrivate(t, unit, "shell unit")
			putPrivate(t, other, shellEntryHeader+"\n")
			const name = "upgrade-20260101T000000Z-from-v0.29.0"
			j, err := startJournal(o.Home, journalLine{Kind: "upgrade", Backup: name})
			if err != nil {
				t.Fatal(err)
			}
			b, err := newBackup(o.upgradeEnv(nil, false), name)
			if err != nil {
				t.Fatal(err)
			}
			defer b.close()
			for _, path := range []string{unit, other} {
				if err := b.save(path); err != nil {
					t.Fatal(err)
				}
				putPrivate(t, path, "native")
			}
			if err := j.add(stepServices); err != nil {
				t.Fatal(err)
			}
			upgradeCrash = func(step string) bool { return step == stepRestored }
			switch phase {
			case "abandon":
				err = o.abandon(t.Context(), j, b, errors.New("upgrade failed"))
			case "resume":
				err = o.apply(t.Context())
			case "rollback":
				if err := j.add(stepCommitted); err != nil {
					t.Fatal(err)
				}
				if err := j.finish(o.Home); err != nil {
					t.Fatal(err)
				}
				err = o.rollback(t.Context())
			}
			if !errors.Is(err, errCrashed) || statusRead(t, unit) != "shell unit" {
				t.Fatalf("interruption before reload: %v", err)
			}
			upgradeCrash = nil
			putPrivate(t, other, "user edit")
			var calls []string
			o.RunService = func(_ context.Context, cmd string, args ...string) (string, error) {
				if cmd == "systemctl" && args[1] == "show" {
					return systemdUnitInfo(unit), nil
				}
				calls = append(calls, cmd+" "+strings.Join(args, " "))
				if len(calls) == 1 {
					return "", errors.New("manager offline")
				}
				return "", nil
			}
			o.DryRun = true
			if err := o.apply(t.Context()); err != nil || len(calls) != 0 {
				t.Fatalf("recovery preview: %v, calls %q", err, calls)
			}
			o.DryRun = false
			if err := o.apply(t.Context()); err == nil || !strings.Contains(err.Error(), "manager offline") {
				t.Fatalf("lost reload failure: %v", err)
			}
			j, err = readJournal(o.Home)
			if err != nil {
				t.Fatal(err)
			}
			if err := o.resume(t.Context(), j); err != nil {
				t.Fatal(err)
			}
			want := []string{"systemctl --user daemon-reload", "systemctl --user daemon-reload", "systemctl --user try-restart " + DashboardUnit}
			if !slices.Equal(calls, want) || statusRead(t, other) != "user edit" {
				t.Fatalf("expected only a service retry, got %q and %q", calls, statusRead(t, other))
			}
		})
	}
}

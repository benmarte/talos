package install

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func transactionHome(t *testing.T) Options {
	t.Helper()
	o, _ := upgradeHome(t)
	o.Claude, o.NoStatusline, o.Harness = false, true, []string{"codex"}
	return o
}

func checkInstallBusy(t *testing.T, o Options) {
	t.Helper()
	for _, flags := range []struct{ dry, rollback bool }{{}, {true, false}, {false, true}} {
		o.DryRun, o.Rollback = flags.dry, flags.rollback
		if err := o.apply(t.Context()); err == nil || !strings.Contains(err.Error(), "already in progress") {
			t.Fatalf("concurrent install (dry-run=%v rollback=%v): %v", o.DryRun, o.Rollback, err)
		}
	}
}

func TestInstallLocksFreshAndMissingHomes(t *testing.T) {
	for _, kind := range []string{"empty", "missing", "missing parents"} {
		t.Run(kind, func(t *testing.T) {
			o := transactionHome(t)
			anchor := o.UserHome
			switch kind {
			case "empty":
				if err := os.Mkdir(o.Home, 0700); err != nil {
					t.Fatal(err)
				}
				anchor = o.Home
			case "missing parents":
				o.Home = filepath.Join(o.UserHome, "not", "created", ".talos")
				o.Executable = filepath.Join(o.Home, "bin", "talos")
				o.Plugin = filepath.Join(o.Home, "share", "plugin")
			}
			before := treeOf(t, o.UserHome)
			lock, err := os.Open(anchor)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { lock.Close() })
			if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				t.Fatal(err)
			}
			checkInstallBusy(t, o)
			lock.Close()
			o.DryRun = true
			if err := o.apply(t.Context()); err != nil {
				t.Fatal(err)
			}
			o.DryRun, o.Rollback = false, true
			if err := o.apply(t.Context()); err == nil || !strings.Contains(err.Error(), "no previous native program") {
				t.Fatalf("rollback of fresh home: %v", err)
			}
			if diff := treeDiff(before, treeOf(t, o.UserHome)); len(diff) != 0 {
				t.Fatalf("refusal or dry run wrote files: %v", diff)
			}
			o.Rollback = false
			if err := o.apply(t.Context()); err != nil {
				t.Fatal(err)
			}
			if digestOf(t, o.Executable) != digestOf(t, mustExecutable(t)) {
				t.Fatal("fresh install did not publish the program after the lock was released")
			}
		})
	}
}

func TestStatuslineUndoSharesInstallLock(t *testing.T) {
	o, out := upgradeHome(t)
	args := []string{"--statusline-undo", "--harness=claude"}
	if code := Run(t.Context(), args, out, out, nil); code != 0 {
		t.Fatalf("undo on a fresh home: %s", out)
	}
	if _, err := os.Lstat(o.Home); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("undo created a Talos home: %v", err)
	}

	h := o.statusHook("claude")
	statusPut(t, h.settings, `{"statusLine":{"type":"command","command":"printf mine"}}`)
	if err := o.Statuslines(t.Context()); err != nil {
		t.Fatal(err)
	}
	wired, saved := statusRead(t, h.settings), statusRead(t, h.backup)
	lock, err := o.lockInstallation()
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	code := Run(t.Context(), args, out, out, nil)
	lock.Close()
	if code == 0 || !strings.Contains(out.String(), "already in progress") {
		t.Fatalf("undo during install: exit %d, %s", code, out)
	}
	if statusRead(t, h.settings) != wired || statusRead(t, h.backup) != saved {
		t.Fatal("concurrent undo modified the chain or its saved command")
	}

	o.Global, o.Undo = false, true
	if err := o.apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	if statusCommand(t, h.settings) != "printf mine" {
		t.Fatal("undo did not restore the saved command after the lock was released")
	}
	if _, err := os.Lstat(h.backup); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("undo left the saved command: %v", err)
	}
}

func TestInstallExcludesActiveJournal(t *testing.T) {
	const child = "-test.run=^TestInstallExcludesActiveJournal$"
	if len(os.Args) == 4 && os.Args[1] == child && os.Args[2] == "--" && os.Args[3] == "contend" {
		o, err := parse(append([]string{"--global"}, nativeFlags...), os.Stdout, os.Stderr)
		if err != nil {
			t.Fatal(err)
		}
		checkInstallBusy(t, o)
		return
	}
	o := transactionHome(t)
	statusPut(t, filepath.Join(o.Home, "scripts", "talos.sh"), shellEntryHeader+"\n")
	for _, step := range []string{stepServices, stepRestoring} {
		o.Rollback = step == stepRestoring
		checked := false
		upgradeCrash = func(s string) bool {
			if s == step {
				before := treeOf(t, o.UserHome)
				cmd := exec.CommandContext(t.Context(), mustExecutable(t), child, "--", "contend")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("contender at %s: %v\n%s", step, err, out)
				}
				if diff := treeDiff(before, treeOf(t, o.UserHome)); len(diff) != 0 {
					t.Fatalf("contender changed the active transaction at %s: %v", step, diff)
				}
				checked = true
			}
			return false
		}
		if err := o.apply(t.Context()); err != nil || !checked {
			t.Fatalf("active transaction at %s: checked=%t, err=%v", step, checked, err)
		}
	}
}

func TestInstalledProgramRecovery(t *testing.T) {
	const child = "-test.run=^TestInstalledProgramRecovery$"
	if len(os.Args) == 4 && os.Args[1] == child && os.Args[2] == "--" && os.Args[3] == "recover" {
		o, err := parse(append([]string{"--global"}, nativeFlags...), os.Stdout, os.Stderr)
		if err != nil {
			t.Fatal(err)
		}
		if err := o.apply(t.Context()); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, prior := range []string{"shell", "native"} {
		t.Run(prior, func(t *testing.T) {
			o := transactionHome(t)
			if prior == "shell" {
				statusPut(t, filepath.Join(o.Home, "scripts", "talos.sh"), shellEntryHeader+"\n")
				upgradeCrash = func(s string) bool { return s == stepServices }
				if err := o.apply(t.Context()); !errors.Is(err, errCrashed) {
					t.Fatalf("interrupt after publishing bin/talos: %v", err)
				}
			} else {
				// A finishing upgrade restores an older program instead of
				// removing bin/talos. Reopening the path would silently install it.
				statusPut(t, o.Executable, "earlier program\n")
				const name = "upgrade-20260101T120000Z-from-native"
				b, err := newBackup(o.upgradeEnv(nil, false), name)
				if err != nil {
					t.Fatal(err)
				}
				defer b.close()
				if err := b.save(o.Executable); err != nil {
					t.Fatal(err)
				}
				j, err := startJournal(o.Home, journalLine{Kind: "upgrade", Backup: name})
				if err != nil {
					t.Fatal(err)
				}
				if err := j.add(stepApplied); err != nil {
					t.Fatal(err)
				}
				if err := o.binary(); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.CommandContext(t.Context(), o.Executable, child, "--", "recover")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("recovery using bin/talos: %v\n%s", err, out)
			}
			if state, err := detectHome(o.Home); err != nil || state != homeNative || digestOf(t, o.Executable) != digestOf(t, mustExecutable(t)) {
				t.Fatalf("did not republish the running build after recovery: %v, %v", state, err)
			}
		})
	}
}

func TestNativeRollbackSharesInstallLock(t *testing.T) {
	const child = "-test.run=^TestNativeRollbackSharesInstallLock$"
	if len(os.Args) > 4 && os.Args[1] == child && os.Args[2] == "--" && os.Args[3] == "install" {
		o, err := parse(os.Args[4:], os.Stdout, os.Stderr)
		if err != nil {
			t.Fatal(err)
		}
		if err := o.apply(t.Context()); err != nil {
			t.Fatal(err)
		}
		return
	}
	o := transactionHome(t)
	prev := o.Executable + ".previous"
	statusPut(t, o.Executable, "newer build\n")
	// Forward the install arguments and argv[0] to this test's installer.
	statusPut(t, prev, "#!/bin/bash\nexec -a \"$0\" "+shellQuote(mustExecutable(t))+" "+shellQuote(child)+" -- \"$@\"\n")
	if err := os.Chmod(prev, 0700); err != nil {
		t.Fatal(err)
	}
	o.Rollback = true
	if err := o.apply(t.Context()); err != nil {
		t.Fatalf("native rollback: %v\n%s", err, o.Out)
	}
	if digestOf(t, o.Executable) != digestOf(t, mustExecutable(t)) || statusRead(t, prev) != "newer build\n" {
		t.Fatal("the previous program did not swap the native builds")
	}
}

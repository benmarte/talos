package install

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

func TestRollbackSameSecondUpgrades(t *testing.T) {
	o, _ := upgradeHome(t)
	oldNow := upgradeNow
	t.Cleanup(func() { upgradeNow = oldNow })
	upgradeNow = func() time.Time { return time.Date(2026, 12, 30, 1, 2, 3, 0, time.UTC) }

	// A path changed only by the finishing run must come back, but a path
	// changed by both runs must come from the original shell install.
	shared := filepath.Join(o.Home, "scripts", "shared.sh")
	kept := filepath.Join(o.Home, "scripts", "kept.sh")
	putPrivate(t, shared, "original")
	putPrivate(t, kept, "kept for later")
	archive := func(from string, paths ...string) string {
		t.Helper()
		name, err := uniqueBackupName(o.Home, "upgrade", from)
		if err != nil {
			t.Fatal(err)
		}
		b, err := newBackup(o.upgradeEnv(nil, false), name)
		if err != nil {
			t.Fatal(err)
		}
		defer b.close()
		for _, path := range paths {
			if err := b.save(path); err != nil {
				t.Fatal(err)
			}
		}
		putPrivate(t, filepath.Join(b.dir, "journal"), `{"step":"committed"}`)
		return b.dir
	}
	archive("v0.29.0", shared)
	putPrivate(t, shared, "intermediate")
	archive("native", shared)
	putPrivate(t, shared, "second intermediate")
	archive("native", shared, kept)
	putPrivate(t, shared, "replacement")
	if err := os.Remove(kept); err != nil {
		t.Fatal(err)
	}
	if err := o.rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{shared: "original", kept: "kept for later"} {
		if got := statusRead(t, path); got != want {
			t.Errorf("restored %s = %q, want %q", path, got, want)
		}
	}

	// A fresh shell upgrade in that same second starts a new chain.
	base := archive("v0.29.0", shared)
	finish := archive("native", kept)
	newest, err := newestBackup(o.Home)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := rollbackChain(o.Home, newest); err != nil || !slices.Equal(got, []string{finish, base}) {
		t.Fatalf("new rollback chain = %v, %v; want only %s and %s", got, err, finish, base)
	}
}

func TestRollbackLegacyBackupOrder(t *testing.T) {
	home := t.TempDir()
	add := func(stamp, from, step string) string {
		dir := filepath.Join(home, backupsDir, "upgrade-"+stamp+"-from-"+from)
		putPrivate(t, filepath.Join(dir, "journal"), `{"step":"`+step+`"}`+"\n")
		return dir
	}
	const stamp = "20261230T010203Z"
	add("20261230T010202Z-99", "v0.29.0", stepCommitted)
	base := add(stamp, "v0.29.0", stepCommitted)
	first := add(stamp, "native", stepCommitted)
	second := add(stamp+"-2", "native", stepCommitted)
	tenth := add(stamp+"-10", "native", stepCommitted)
	add(stamp+"-11", "native", stepRestored)
	newest, err := newestBackup(home)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{tenth, second, first, base}
	if got, err := rollbackChain(home, newest); err != nil || !slices.Equal(got, want) {
		t.Fatalf("legacy rollback chain = %v, %v; want %v", got, err, want)
	}
}

func TestBackupNameUnsearchableDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory search permissions")
	}
	home := t.TempDir()
	root := filepath.Join(home, backupsDir)
	if err := os.Mkdir(root, 0400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(root, 0700) })
	if _, err := uniqueBackupName(home, "rollback", "native"); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("got %v, want a search permission error", err)
	}
}

func TestUpgradeBackupDirectoryError(t *testing.T) {
	o, _ := upgradeHome(t)
	putPrivate(t, filepath.Join(o.Home, backupsDir), "not a directory")
	for _, dry := range []bool{true, false} {
		o.DryRun = dry
		if err := o.upgrade(t.Context(), false); !errors.Is(err, syscall.ENOTDIR) {
			t.Fatalf("dry run %v: got %v, want the backups directory error", dry, err)
		}
		if _, err := os.Lstat(filepath.Join(o.Home, journalName)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("dry run %v: expected no journal, got %v", dry, err)
		}
	}
}

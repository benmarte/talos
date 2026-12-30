package install

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The first upgrade drops docs/x. The finishing run reintroduces the same
// name with a different type, so neither upgrade sees an in-place conflict.
func upgradeTypeChange(t *testing.T, wasDir bool) (Options, []string, string, string) {
	t.Helper()
	o, _ := upgradeHome(t)
	x := filepath.Join(o.Home, "oracles", "docs", "x")
	page := filepath.Join(x, "nested", "page.md")
	old, newPath := x, page
	if wasDir {
		old, newPath = page, x
	}
	putPrivate(t, old, "original")
	archive := func(name, path string) string {
		t.Helper()
		b, err := newBackup(o.upgradeEnv(nil, false), name)
		if err != nil {
			t.Fatal(err)
		}
		defer b.close()
		if err := b.save(path); err != nil {
			t.Fatal(err)
		}
		putPrivate(t, filepath.Join(b.dir, "journal"), `{"step":"committed"}`)
		return b.dir
	}
	first := archive("upgrade-20260101T000000Z-from-v0.29.0", x)
	if err := os.RemoveAll(x); err != nil {
		t.Fatal(err)
	}
	finish := archive("upgrade-20260101T000001Z-from-native", newPath)
	putPrivate(t, newPath, "installed")
	return o, []string{finish, first}, old, newPath
}

func TestRollbackChainedTypeChange(t *testing.T) {
	for _, tc := range []struct {
		name   string
		wasDir bool
	}{
		{"file to directory", false},
		{"directory to file", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, chain, old, installed := upgradeTypeChange(t, tc.wasDir)
			if err := o.rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := statusRead(t, old); got != "original" {
				t.Fatalf("rollback restored %q", got)
			}
			// Recovery must also work after an interruption immediately
			// after the parent was restored, before the journal advanced.
			if _, err := restoreChain(chain); err != nil {
				t.Fatal(err)
			}
			snapshots := backups(t, o, "rollback-")
			if len(snapshots) != 1 {
				t.Fatalf("rollback snapshots: %v", snapshots)
			}
			if _, err := restoreBackup(snapshots[0]); err != nil {
				t.Fatal(err)
			}
			if got := statusRead(t, installed); got != "installed" {
				t.Errorf("snapshot restored %q", got)
			}
		})
	}
}

func TestRollbackTypeChangeRefusesUnrelatedDescendant(t *testing.T) {
	o, chain, _, installed := upgradeTypeChange(t, false)
	mine := filepath.Join(filepath.Dir(installed), "mine")
	putPrivate(t, mine, "user data")
	if err := o.rollback(t.Context()); err == nil || !strings.Contains(err.Error(), mine) {
		t.Fatalf("expected refusal naming %s, got %v", mine, err)
	}
	if _, err := os.Lstat(filepath.Join(o.Home, journalName)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("refusal left a pending rollback: %v", err)
	}
	if _, err := restoreChain(chain); err == nil || !strings.Contains(err.Error(), mine) {
		t.Fatalf("recovery did not refuse unrelated data: %v", err)
	}
	for path, want := range map[string]string{mine: "user data", installed: "installed"} {
		if got := statusRead(t, path); got != want {
			t.Errorf("%s changed on refusal: %q", path, got)
		}
	}
}

func TestRestoreFailureResetsDirectoryMode(t *testing.T) {
	o, _ := upgradeHome(t)
	docs := filepath.Join(o.Home, "oracles", "docs")
	other := filepath.Join(o.Home, "other", "missing-parent", "file")
	putPrivate(t, filepath.Join(docs, "page.md"), "original")
	putPrivate(t, other, "separate file")
	b, err := newBackup(o.upgradeEnv(nil, false), "failed")
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	for _, path := range []string{docs, other} {
		if err := b.save(path); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.Chmod(docs, 0700) })
	if err := os.Chmod(docs, 0555); err != nil {
		t.Fatal(err)
	}
	// The other file's parent wasn't managed, so restore can't recreate it.
	if err := os.RemoveAll(filepath.Dir(other)); err != nil {
		t.Fatal(err)
	}
	if _, err := restoreBackup(b.dir); err == nil || !strings.Contains(err.Error(), other) {
		t.Fatalf("expected a failure restoring %s, got %v", other, err)
	}
	st, err := os.Stat(docs)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Mode().Perm(); got != 0555 {
		t.Errorf("failed restore left %s mode %o, want 0555", docs, got)
	}
}

func TestRestoreRestrictedDirectory(t *testing.T) {
	o, _ := upgradeHome(t)
	docs := filepath.Join(o.Home, "oracles", "docs")
	page := filepath.Join(docs, "nested", "page.md")
	putPrivate(t, page, "original")
	modes := map[string]fs.FileMode{docs: 0555, filepath.Dir(page): 0500}
	for path, mode := range modes {
		t.Cleanup(func() { _ = os.Chmod(path, 0700) })
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	b, err := newBackup(o.upgradeEnv(nil, false), "restricted")
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	if err := b.save(docs); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(docs, docs+".displaced"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(docs+".displaced", 0700)
		_ = os.Chmod(filepath.Join(docs+".displaced", "nested"), 0700)
	})
	// First recreate both directories, then retry over the restricted tree.
	for range 2 {
		if _, err := restoreBackup(b.dir); err != nil {
			t.Fatal(err)
		}
		if got := statusRead(t, page); got != "original" {
			t.Fatalf("restored %q", got)
		}
		for path, want := range modes {
			st, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := st.Mode().Perm(); got != want {
				t.Errorf("%s mode = %o, want %o", path, got, want)
			}
		}
	}
}

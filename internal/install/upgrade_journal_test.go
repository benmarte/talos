package install

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitialUpgradeSnapshotNeverReplays(t *testing.T) {
	for _, phase := range []string{"interrupted", "failed"} {
		t.Run(phase, func(t *testing.T) {
			o, out := upgradeHome(t)
			putPrivate(t, filepath.Join(o.Home, "scripts/talos.sh"), shellEntryHeader)
			const name = "upgrade-20261230T010203Z-from-v0.29.0"
			j, err := startJournal(o.Home, journalLine{Kind: "upgrade", Backup: name})
			if err != nil {
				t.Fatal(err)
			}
			b, err := newBackup(o.upgradeEnv(nil, false), name)
			if err != nil {
				t.Fatal(err)
			}
			defer b.close()
			settings := filepath.Join(o.ClaudeDir, "settings.json")
			plugins := filepath.Join(o.ClaudeDir, "plugins", "installed_plugins.json")
			putPrivate(t, settings, "original")
			for _, path := range []string{settings, plugins} {
				if err := b.save(path); err != nil {
					t.Fatal(err)
				}
			}
			// The installer has not written either path. Another process has.
			putPrivate(t, settings, "edited")
			putPrivate(t, plugins, "created")
			if phase == "interrupted" {
				putPrivate(t, j.path, statusRead(t, j.path)+`{"step":"back`)
				j, err = readJournal(o.Home)
				if err != nil {
					t.Fatal(err)
				}
				o.DryRun = true
				if err := o.resume(t.Context(), j); err != nil || !strings.Contains(out.String(), "would close its journal") {
					t.Fatalf("preview: %v\n%s", err, out)
				}
				o.DryRun = false
				if err := o.resume(t.Context(), j); err != nil {
					t.Fatal(err)
				}
			} else {
				cause := errors.New("backup failed")
				if err := o.abandon(t.Context(), j, b, cause); !errors.Is(err, cause) {
					t.Fatalf("lost snapshot failure: %v", err)
				}
			}
			if statusRead(t, settings) != "edited" || statusRead(t, plugins) != "created" {
				t.Fatal("recovery overwrote changes made while the snapshot was incomplete")
			}
			if _, err := os.Lstat(j.path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("initial journal still pending: %v", err)
			}
			if dir, err := newestBackup(o.Home); err != nil || dir != "" {
				t.Fatalf("partial snapshot affected rollback selection: %q, %v", dir, err)
			}
		})
	}
}

func TestRollbackRequiresReadableBackupJournals(t *testing.T) {
	o, _ := upgradeHome(t)
	o.DryRun = true
	base := filepath.Join(o.Home, backupsDir, "upgrade-20261230T010203Z-from-v0.29.0")
	putPrivate(t, filepath.Join(base, "journal"), `{"step":"committed"}`)
	putPrivate(t, filepath.Join(base, manifestName), "")
	newer := filepath.Join(o.Home, backupsDir, "upgrade-20261230T010204Z-from-native")
	if err := os.Mkdir(newer, 0700); err != nil {
		t.Fatal(err)
	}
	// No journal at all is normal for an abandoned initial snapshot.
	if dir, err := newestBackup(o.Home); err != nil || dir != base {
		t.Fatalf("missing journal: newest = %q, %v", dir, err)
	}
	path := filepath.Join(newer, "journal")
	for _, tc := range []struct{ name, data string }{
		{"directory", ""},
		{"link", ""},
		{"empty", ""},
		{"invalid record", "broken\n" + `{"step":"committed"}`},
		{"missing terminal record", `{"step":"begin","kind":"upgrade","backup":"` + filepath.Base(newer) + `"}` + "\n"},
		{"torn final record", `{"step":"begin","kind":"upgrade","backup":"` + filepath.Base(newer) + `"}` + "\n" + `{"step":"com`},
		{"unknown step", `{"step":"not-a-step"}`},
		{"wrong backup", `{"step":"begin","kind":"upgrade","backup":"` + filepath.Base(base) + `"}` + "\n" + `{"step":"committed"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			switch tc.name {
			case "directory":
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			case "link":
				if err := os.Symlink(filepath.Join(base, "journal"), path); err != nil {
					t.Fatal(err)
				}
			default:
				putPrivate(t, path, tc.data)
			}
			t.Cleanup(func() { os.Remove(path) })
			if err := o.rollback(t.Context()); err == nil || !strings.Contains(err.Error(), path) {
				t.Fatalf("rollback did not refuse the damaged journal %s: %v", path, err)
			}
		})
	}
}

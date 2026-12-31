package install

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestRollbackCreatedClaudeDirectory(t *testing.T) {
	for _, tc := range []struct {
		name string
		keep bool
	}{
		{"remove empty parents", false},
		{"leave unrelated contents out of snapshot", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, out := upgradeHome(t)
			if err := os.Mkdir(o.Home, 0700); err != nil {
				t.Fatal(err)
			}
			plugins := filepath.Join(o.ClaudeDir, "plugins")
			first := filepath.Join(plugins, "known_marketplaces.json")
			second := filepath.Join(plugins, "installed_plugins.json")
			// The first upgrade creates both parents, then a finishing
			// upgrade adds another file under the same directory.
			for i, name := range []string{"upgrade-20260101T000000Z-from-v0.29.0", "upgrade-20260101T000001Z-from-native"} {
				b, err := newBackup(o.upgradeEnv(nil, false), name)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(b.close)
				if i == 0 {
					if err := b.save(first); err != nil {
						t.Fatal(err)
					}
					putPrivate(t, first, "marketplaces")
				} else {
					if err := b.save(plugins); err != nil {
						t.Fatal(err)
					}
					if err := b.save(second); err != nil {
						t.Fatal(err)
					}
					putPrivate(t, second, "installed")
				}
				putPrivate(t, filepath.Join(b.dir, "journal"), `{"step":"committed"}`)
			}
			private := []string{filepath.Join(o.ClaudeDir, ".credentials.json"), filepath.Join(plugins, "mine", "data")}
			if tc.keep {
				for _, path := range private {
					putPrivate(t, path, "private")
				}
			}
			if err := o.rollback(t.Context()); err != nil {
				t.Fatalf("rollback: %v\n%s", err, out)
			}
			for _, path := range []string{first, second} {
				if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("managed file %s remains: %v", path, err)
				}
			}
			if tc.keep {
				for _, path := range private {
					if got := statusRead(t, path); got != "private" {
						t.Errorf("unrelated %s changed: %q", path, got)
					}
				}
			} else if _, err := os.Lstat(o.ClaudeDir); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("created directory remains: %v", err)
			}
			snapshots := backups(t, o, "rollback-")
			if len(snapshots) != 1 {
				t.Fatalf("rollback snapshots: %v", snapshots)
			}
			entries, err := readManifest(snapshots[0])
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				switch e.Path {
				case o.ClaudeDir, plugins, first, second:
				default:
					t.Errorf("unrelated path in rollback snapshot: %s", e.Path)
				}
			}
			if _, err := restoreBackup(snapshots[0]); err != nil {
				t.Fatal(err)
			}
			for path, want := range map[string]string{first: "marketplaces", second: "installed"} {
				if got := statusRead(t, path); got != want {
					t.Errorf("restored %s = %q, want %q", path, got, want)
				}
			}
		})
	}
}

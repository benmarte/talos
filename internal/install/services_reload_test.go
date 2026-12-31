package install

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A rollback reloads the service files it restored: a loaded launchd job is
// booted out and bootstrapped from the restored plist, one that is not loaded
// is left alone, and systemd reloads and restarts restored units only if they
// run. Nothing else is touched.
func TestReloadRestoredServices(t *testing.T) {
	home := t.TempDir()
	for _, tc := range []struct {
		goos, path string
		loaded     bool
		want       []string
	}{
		{"darwin", filepath.Join(home, "Library/LaunchAgents/dev.talos.ui.plist"), true,
			[]string{"launchctl print", "launchctl bootout", "launchctl print", "launchctl bootstrap"}},
		{"darwin", filepath.Join(home, "Library/LaunchAgents/dev.talos.ui.plist"), false, []string{"launchctl print"}},
		{"darwin", filepath.Join(home, ".talos/talos.pipeline.json"), true, nil},
		{"linux", filepath.Join(home, ".config/systemd/user/talos-ui.service"), false,
			[]string{"systemctl --user daemon-reload", "systemctl --user try-restart talos-ui.service"}},
		{"linux", filepath.Join(home, ".config/systemd/other/x.service"), false, nil},
	} {
		putPrivate(t, tc.path, "restored unit")
		var calls []string
		loaded := tc.loaded
		env := UpgradeEnv{UserHome: home, TalosHome: filepath.Join(home, ".talos"), GOOS: tc.goos,
			Run: func(_ context.Context, name string, args ...string) (string, error) {
				call := strings.Join(append([]string{name}, args...), " ")
				if name == "systemctl" && args[1] == "show" {
					return systemdUnitInfo(tc.path), nil
				}
				if len(args) > 0 && args[0] == "print" {
					calls = append(calls, "launchctl print")
					if !loaded {
						return "", os.ErrNotExist
					}
					return launchdJobInfo(tc.path), nil
				}
				if len(args) > 0 && args[0] == "bootout" {
					loaded = false
					calls = append(calls, "launchctl bootout")
					return "", nil
				}
				if len(args) > 0 && args[0] == "bootstrap" {
					if args[len(args)-1] != tc.path {
						t.Errorf("bootstrap of %s, want %s", args[len(args)-1], tc.path)
					}
					calls = append(calls, "launchctl bootstrap")
					return "", nil
				}
				calls = append(calls, call)
				return "", nil
			}}
		done, err := reloadRestored(t.Context(), env, []string{tc.path})
		if err != nil {
			t.Fatalf("%s %s: %v", tc.goos, tc.path, err)
		}
		if !slices.Equal(calls, tc.want) {
			t.Errorf("%s %s loaded=%v: calls %q, want %q", tc.goos, tc.path, tc.loaded, calls, tc.want)
		}
		if (len(done) > 0) != (len(tc.want) > 1) {
			t.Errorf("%s %s: reported %v", tc.goos, tc.path, done)
		}
	}
}

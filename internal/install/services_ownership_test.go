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

func launchdJobInfo(unit string) string {
	return "job = {\n\tpath = " + unit + "\n}\n"
}

func systemdUnitInfo(unit string) string {
	return "LoadState=loaded\nFragmentPath=" + unit + "\nDropInPaths=\n"
}

func serviceInspection(call string) bool {
	return strings.HasPrefix(call, "launchctl print ") || strings.HasPrefix(call, "systemctl --user show ")
}

func TestServiceOwnershipPreservesScripts(t *testing.T) {
	for _, tc := range []struct{ name, goos string }{
		{"different plist", "darwin"}, {"unknown plist", "darwin"},
		{"shadowed fragment", "linux"}, {"effective override", "linux"},
		{"pending override", "linux"}, {"native with override", "linux"},
		{"quality override", "linux"}, {"incomplete reply", "linux"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, o, script := preservationFixture(t, tc.goos, "talos.sh")
			unit := filepath.Join(f.home, ".config/systemd/user", DashboardUnit)
			data := legacyDashboardUnit(script, ServicePath, f.talos)
			if tc.goos == "darwin" {
				unit = filepath.Join(f.home, "Library/LaunchAgents", DashboardLabel+".plist")
				data = legacyDashboardPlist(script, ServicePath, f.talos)
			}
			if tc.name == "quality override" {
				root := filepath.Join(f.home, "project")
				unit = filepath.Join(filepath.Dir(unit), "talos-quality-"+serviceScope(root)+"-"+serviceScope(f.talos)+".service")
				q := qualityService{cwd: root, path: ServicePath, home: f.talos, script: script}
				data = q.render()
			}
			if tc.name == "native with override" {
				data = DashboardService(false, f.exe, f.talos, "")
			}
			f.put(unit, string(data), 0600)
			reply := systemdUnitInfo(unit)
			switch tc.name {
			case "different plist":
				reply = launchdJobInfo("/other/job.plist")
			case "unknown plist":
				reply = "job = {\n\t\tpath = " + unit + "\n}\n"
			case "shadowed fragment":
				reply = systemdUnitInfo("/run/user/other/" + DashboardUnit)
			case "effective override", "native with override", "quality override":
				reply = strings.Replace(reply, "DropInPaths=", "DropInPaths=/etc/systemd/user/service.d/local.conf", 1)
			case "pending override":
				f.put(unit+".d/override.conf", "[Service]\nExecStart=\nExecStart="+script+" ui\n", 0600)
			case "incomplete reply":
				reply = strings.TrimSuffix(reply, "DropInPaths=\n")
			}
			f.env.Run = func(_ context.Context, cmd string, args ...string) (string, error) {
				if !serviceInspection(cmd + " " + strings.Join(args, " ")) {
					t.Fatalf("controlled a different service: %s %q", cmd, args)
				}
				return reply, nil
			}
			o.RunService = f.env.Run
			if o.leftovers(t.Context()) {
				t.Fatal("manual service would repeatedly trigger an upgrade")
			}
			r := f.migrate()
			if !hasEntry(r.Manual, unit) || len(f.backups) != 0 || f.read(unit) != string(data) || f.read(script) != fakeScript {
				t.Fatalf("did not protect the unit and its script: %+v", r)
			}
			if _, err := reloadRestored(t.Context(), f.env, []string{unit}); err == nil {
				t.Fatal("recovery silently accepted an unverified job")
			}
		})
	}
}

func TestSystemdOwnershipChangesDuringReload(t *testing.T) {
	f, _, script := preservationFixture(t, "linux", "talos.sh")
	unit := filepath.Join(f.home, ".config/systemd/user", DashboardUnit)
	before := string(legacyDashboardUnit(script, ServicePath, f.talos))
	f.put(unit, before, 0600)
	fragment := unit
	f.env.Run = func(_ context.Context, _ string, args ...string) (string, error) {
		switch args[1] {
		case "show":
			return systemdUnitInfo(fragment), nil
		case "daemon-reload":
			fragment = "/etc/systemd/user/" + DashboardUnit
		default:
			t.Fatalf("restarted a newly shadowed job: %q", args)
		}
		return "", nil
	}
	if _, err := migrateServices(t.Context(), f.env); err == nil || f.read(unit) != before || f.read(script) != fakeScript {
		t.Fatalf("failed to restore after a fragment change: %v", err)
	}
}

func TestRecoveryUsesOriginalSystemdDirectory(t *testing.T) {
	o := transactionHome(t)
	o.GOOS = "linux"
	config := filepath.Join(o.UserHome, "custom config")
	t.Setenv("XDG_CONFIG_HOME", config)
	unit := filepath.Join(config, "systemd/user", DashboardUnit)
	putPrivate(t, filepath.Join(o.Home, "scripts/talos.sh"), shellEntryHeader+"\n")
	putPrivate(t, unit, "shell")
	const name = "upgrade-20260101T010203Z-from-v0.29.0"
	b, err := newBackup(o.upgradeEnv(nil, false), name)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	if err := b.save(unit); err != nil {
		t.Fatal(err)
	}
	putPrivate(t, filepath.Join(b.dir, "journal"), `{"step":"committed"}`)
	putPrivate(t, unit, "native")
	upgradeCrash = func(step string) bool { return step == stepRestored }
	if err := o.rollback(t.Context()); !errors.Is(err, errCrashed) {
		t.Fatal(err)
	}
	upgradeCrash = nil
	t.Setenv("XDG_CONFIG_HOME", "")
	var calls []string
	fragment := filepath.Join(o.UserHome, ".config/systemd/user", DashboardUnit)
	o.RunService = func(_ context.Context, _ string, args ...string) (string, error) {
		if args[1] == "show" {
			return systemdUnitInfo(fragment), nil
		}
		calls = append(calls, strings.Join(args, " "))
		return "", nil
	}
	if err := o.apply(t.Context()); err == nil || len(calls) != 0 {
		t.Fatalf("wrong fragment must keep recovery pending: %v, %q", err, calls)
	}
	fragment = unit
	if err := o.apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(calls, []string{"--user daemon-reload", "--user try-restart " + DashboardUnit}) || statusRead(t, unit) != "shell" {
		t.Fatalf("did not reload original unit: %q", calls)
	}
	if _, err := os.Lstat(filepath.Join(o.Home, journalName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal remains after recovery: %v", err)
	}
}

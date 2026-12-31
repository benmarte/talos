package install

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestUpgradeNoStatuslineDefersOnlyLegacyHooks(t *testing.T) {
	for _, slot := range []string{"claude", "antigravity", "cursor", "pi"} {
		t.Run(slot, func(t *testing.T) {
			f, o, script := preservationFixture(t, "linux", "talos-status.sh")
			h := o.statusHook(slot)
			path := h.settings
			switch slot {
			case "pi":
				path = filepath.Join(f.home, ".pi/agent/extensions/talos-status.ts")
				f.put(path, legacyPiMarker+"\nconst SCRIPT = \""+script+"\";\n", 0644)
			case "cursor":
				f.put(path, `{"statusLine":{"command":"bash $TALOS_HOME/statusline-chain-cursor.sh"}}`, 0600)
				f.put(h.legacy, legacyWrapper+"\n", 0700)
				f.put(h.backup, `{"command":"my-filter"}`, 0600)
			default:
				f.put(path, `{"statusLine":{"command":"bash ~/.talos/scripts/talos-status.sh --line"}}`, 0600)
			}
			before := snapshot(t, f.home)
			o.NoStatusline = true
			for _, dry := range []bool{true, false} {
				f.env = o.upgradeEnv(f.backup, dry)
				r := f.migrate()
				if !hasEntry(r.Manual, path) || !hasEntry(r.Manual, filepath.Dir(script)) || len(r.Migrated)+len(r.Removed)+len(f.backups) != 0 {
					t.Fatalf("dry=%v: skipped hook or script targeted: %+v, backups %v", dry, r, f.backups)
				}
				sameTree(t, before, snapshot(t, f.home))
			}
			if o.leftovers(t.Context()) {
				t.Fatal("repeating --no-statusline would start another upgrade")
			}
			o.NoStatusline = false
			f.env = o.upgradeEnv(f.backup, false)
			if !o.leftovers(t.Context()) {
				t.Fatal("dropping --no-statusline did not resume migration")
			}
			if r := f.migrate(); !hasEntry(r.Migrated, path) || !hasEntry(r.Removed, script) {
				t.Fatalf("deferred work was not completed: %+v", r)
			}
		})
	}
}

func TestUpgradeNoStatuslineStillChecksDependencies(t *testing.T) {
	f, o, script := preservationFixture(t, "linux", "talos.sh")
	h := o.statusHook("claude")
	f.put(h.settings, `{"statusLine":{"command":"bash ~/.talos/scripts/talos.sh status | my-filter"}}`, 0600)
	if err := h.update(); err != nil {
		t.Fatal(err)
	}
	o.NoStatusline = true
	f.env = o.upgradeEnv(f.backup, false)
	if r := f.migrate(); !hasEntry(r.Manual, h.backup) || f.read(script) != fakeScript {
		t.Fatalf("saved command lost its dependency: %+v", r)
	}
	f.put(h.settings, `{"statusLine":{"command":"my-filter"}}`, 0600)
	if r := f.migrate(); !hasEntry(r.Removed, script) {
		t.Fatalf("opt-out prevented unrelated script cleanup: %+v", r)
	}
}

func TestUpgradeDeferredStatusChainSurvivesRollback(t *testing.T) {
	o, out := upgradeHome(t)
	shellLayout(t, o)
	o.NoStatusline, o.Claude, o.Harness = true, false, []string{"cursor"}
	h := o.statusHook("cursor")
	files := map[string]string{
		h.settings: `{"statusLine":{"command":"bash $TALOS_HOME/statusline-chain-cursor.sh"}}`,
		h.legacy:   legacyWrapper + "\n",
		h.backup:   `{"command":"my-filter"}`,
	}
	for path, value := range files {
		statusPut(t, path, value)
	}
	if err := o.apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	putRun(t, o.Home, nil)
	o.NoStatusline = false
	for _, rollback := range []bool{false, true} {
		o.Rollback = rollback
		out.Reset()
		if err := o.apply(t.Context()); err != nil {
			t.Fatalf("rollback=%v: %v\n%s", rollback, err, out)
		}
		if !rollback && !strings.Contains(out.String(), "Deferring") {
			t.Fatalf("migration did not defer: %s", out)
		}
		for path, value := range files {
			if statusRead(t, path) != value {
				t.Errorf("rollback=%v: changed %s", rollback, path)
			}
		}
	}
}

func TestUpgradeNoStatuslineRollbackLeavesSkippedFilesAlone(t *testing.T) {
	o, out := upgradeHome(t)
	shellLayout(t, o)
	o.NoStatusline, o.Claude, o.Harness = true, false, []string{"cursor", "pi"}
	h := o.statusHook("cursor")
	pi := filepath.Join(o.UserHome, ".pi/agent/extensions/talos-status.ts")
	files := map[string]string{
		h.settings: `{"statusLine":{"command":"bash $TALOS_HOME/statusline-chain-cursor.sh"}}`,
		h.legacy:   legacyWrapper + "\n",
		h.backup:   `{"command":"my-filter"}`,
		pi:         legacyPiMarker + "\n",
	}
	for path, value := range files {
		statusPut(t, path, value)
	}
	for _, dry := range []bool{true, false} {
		o.DryRun = dry
		out.Reset()
		if err := o.apply(t.Context()); err != nil {
			t.Fatalf("dry=%v: %v\n%s", dry, err, out)
		}
		if !strings.Contains(out.String(), "--no-statusline") || strings.Contains(out.String(), "adapters and status lines") {
			t.Fatalf("dry=%v: misleading upgrade report: %s", dry, out)
		}
		for path, value := range files {
			if statusRead(t, path) != value {
				t.Fatalf("dry=%v: changed %s", dry, path)
			}
		}
	}
	for path, value := range files {
		statusPut(t, path, value+"\n")
	}
	o.Rollback = true
	if err := o.apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	for path, value := range files {
		if statusRead(t, path) != value+"\n" {
			t.Errorf("rollback overwrote a later edit to skipped %s", path)
		}
	}
}

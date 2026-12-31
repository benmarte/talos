package install

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestUpgradeRollbackOnlyRetiredSkills(t *testing.T) {
	o, _ := upgradeHome(t)
	if err := os.Mkdir(o.Home, 0700); err != nil {
		t.Fatal(err)
	}
	skills := filepath.Join(o.ClaudeDir, "skills")
	alias := filepath.Join(skills, "pipeline", "SKILL.md")
	notes := filepath.Join(skills, "pipeline", "notes.md")
	setup := filepath.Join(skills, "pipeline-setup", "SKILL.md")
	custom := filepath.Join(skills, "talos-resume", "SKILL.md")
	for _, path := range []string{alias, setup} {
		putPrivate(t, path, retiredMarker+"\nold alias\n")
	}
	if err := os.Chmod(filepath.Dir(setup), 0750); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{notes, custom} {
		putPrivate(t, path, "mine")
	}
	b, err := newBackup(o.upgradeEnv(nil, false), "retired-skills")
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	for _, path := range o.externalPaths() {
		if err := b.save(path); err != nil {
			t.Fatal(err)
		}
	}
	func() {
		defer withGuard(&writeGuard{backup: b.save})()
		for dir, name := range map[string]string{"pipeline": "pipeline", "pipeline-setup": "pipeline-setup", "talos-resume": "resume"} {
			if err := o.removeRetiredSkill(dir, name, true); err != nil {
				t.Fatal(err)
			}
		}
	}()
	for _, path := range []string{alias, filepath.Dir(setup)} {
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("retirement left %s: %v", path, err)
		}
	}
	for _, path := range []string{notes, custom} {
		if got := statusRead(t, path); got != "mine" {
			t.Fatalf("retirement changed %s: %q", path, got)
		}
		putPrivate(t, path, "edited after upgrade")
	}
	if err := os.Chmod(filepath.Dir(alias), 0750); err != nil {
		t.Fatal(err)
	}
	if _, err := restoreBackup(b.dir); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{alias, setup} {
		if got := statusRead(t, path); got != retiredMarker+"\nold alias\n" {
			t.Errorf("rollback restored %s as %q", path, got)
		}
		st, err := os.Stat(filepath.Dir(path))
		if err != nil || st.Mode().Perm() != 0750 {
			t.Errorf("wrong directory permissions for %s: %v, %v", path, st, err)
		}
	}
	for _, path := range []string{notes, custom} {
		if got := statusRead(t, path); got != "edited after upgrade" {
			t.Errorf("rollback overwrote %s: %q", path, got)
		}
	}
}

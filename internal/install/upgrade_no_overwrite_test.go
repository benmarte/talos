package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNoOverwriteRefusesShellMigration(t *testing.T) {
	shipped := shippedScripts
	shippedScripts = map[string]string{"pipeline-agent.sh": digest([]byte(fakeScript))}
	t.Cleanup(func() { shippedScripts = shipped })
	for _, kind := range []string{"shell", "deferred", "deferred same build"} {
		t.Run(kind, func(t *testing.T) {
			o := transactionHome(t)
			statusPut(t, filepath.Join(o.Home, "scripts/pipeline-agent.sh"), fakeScript)
			statusPut(t, filepath.Join(o.Home, "agents/developer.md"), "bash scripts/pipeline-agent.sh")
			switch kind {
			case "shell":
				statusPut(t, filepath.Join(o.Home, "scripts/talos.sh"), shellEntryHeader+"\n")
			case "deferred":
				statusPut(t, o.Executable, "installed build\n")
				statusPut(t, o.Executable+".previous", "previous build\n")
			case "deferred same build":
				if err := o.binary(); err != nil {
					t.Fatal(err)
				}
			}
			before := treeOf(t, o.UserHome)
			o.NoOverwrite = true
			for _, dry := range []bool{true, false} {
				o.DryRun = dry
				if err := o.apply(t.Context()); err == nil || !strings.Contains(err.Error(), "without --no-overwrite") {
					t.Fatalf("dry=%v: expected an actionable refusal, got %v", dry, err)
				}
				if diff := treeDiff(before, treeOf(t, o.UserHome)); len(diff) != 0 {
					t.Fatalf("dry=%v: refused migration changed files: %v", dry, diff)
				}
			}
		})
	}
}

func TestNoOverwriteKeepsNativeProgramWithoutMigration(t *testing.T) {
	o, out := upgradeHome(t)
	o.Claude, o.NoStatusline, o.Harness = false, true, []string{"codex"}
	statusPut(t, o.Executable, "installed build\n")
	statusPut(t, filepath.Join(o.Home, "scripts/local.sh"), "echo user script\n")
	o.NoOverwrite, o.DryRun = true, true
	if err := o.apply(t.Context()); err != nil || !strings.Contains(out.String(), "keep "+o.Executable) {
		t.Fatalf("preview: %v\n%s", err, out)
	}
	o.DryRun = false
	if err := o.apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(o.Executable + ".previous"); !os.IsNotExist(err) || statusRead(t, o.Executable) != "installed build\n" || !isRegular(filepath.Join(o.Home, "skills/setup/SKILL.md")) {
		t.Fatal("native install should keep the program and install missing playbooks")
	}
}

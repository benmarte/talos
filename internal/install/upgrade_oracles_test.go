package install

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func upgradeWithOracles(t *testing.T) (Options, *bytes.Buffer) {
	t.Helper()
	o, out := upgradeHome(t)
	source := filepath.Join(o.UserHome, "package")
	for name, text := range oracleFixture {
		statusPut(t, filepath.Join(source, name), text)
	}
	o.Env = append(o.Env, "TALOS_ORACLES_SOURCE="+source)
	o.NoOracles, o.Claude, o.Harness = false, false, []string{"codex"}
	return o, out
}

func TestUpgradeOraclesRestoration(t *testing.T) {
	for _, mode := range []string{"rollback", "failure"} {
		for _, initial := range []string{"absent", "older"} {
			t.Run(mode+"/"+initial, func(t *testing.T) {
				o, out := upgradeWithOracles(t)
				if err := os.Mkdir(o.Home, 0700); err != nil {
					t.Fatal(err)
				}
				tree := filepath.Join(o.Home, "oracles")
				if initial == "older" {
					for name, text := range map[string]string{
						"VERSION":                        "1.0\n",
						"docs/retired.md":                "only in old release",
						"skills/oracles-design/SKILL.md": "changed in new release",
						"notes":                          "unmanaged",
					} {
						statusPut(t, filepath.Join(tree, name), text)
					}
				}
				before := treeOf(t, o.Home, o.noise()...)
				serviceStep = func(context.Context, UpgradeEnv) (ServiceReport, error) {
					name := "skills/oracles-review/SKILL.md"
					if got := statusRead(t, filepath.Join(tree, name)); got != oracleFixture[name] {
						t.Fatalf("new skill not installed: %q\n%s", got, out)
					}
					if mode == "failure" {
						return ServiceReport{}, errors.New("service refused")
					}
					return ServiceReport{}, nil
				}
				err := o.upgrade(t.Context(), false)
				if mode == "failure" {
					if err == nil || !strings.Contains(err.Error(), "service refused") {
						t.Fatalf("expected service failure, got %v\n%s", err, out)
					}
				} else {
					if err != nil {
						t.Fatalf("upgrade: %v\n%s", err, out)
					}
					o.Rollback = true
					if err := o.apply(t.Context()); err != nil {
						t.Fatalf("rollback: %v\n%s", err, out)
					}
				}
				if diff := treeDiff(before, treeOf(t, o.Home, o.noise()...)); len(diff) != 0 {
					t.Fatalf("not restored:\n%s\n%s", strings.Join(diff, "\n"), out)
				}
			})
		}
	}
}

func TestUpgradeOraclesInterruptedSwapCleansOnlyItsStage(t *testing.T) {
	o, out := upgradeWithOracles(t)
	tree := filepath.Join(o.Home, "oracles")
	statusPut(t, filepath.Join(tree, "VERSION"), "1\n")
	statusPut(t, filepath.Join(tree, "docs/old"), "original")
	statusPut(t, filepath.Join(o.Home, ".install-oracles.unrelated/notes"), "keep")
	before := treeOf(t, o.Home, o.noise()...)
	p, err := o.fetchOracles(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var stage string
	upgradeCrash = func(step string) bool {
		if step != stepStaged {
			return false
		}
		// Stop with an old subtree displaced and the new one published,
		// leaving both old and pending package files in the private stage.
		if err := p.saveDestinations(tree); err != nil {
			t.Fatal(err)
		}
		stage, err = newOracleStage(tree)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.stage(filepath.Join(stage, "new")); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(stage, "old"), 0700); err != nil {
			t.Fatal(err)
		}
		docs := filepath.Join(tree, "docs")
		old := filepath.Join(stage, "old/docs")
		if err := os.Rename(docs, old); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(old, 0555); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(stage, "new/docs"), docs); err != nil {
			t.Fatal(err)
		}
		return true
	}
	if err := o.upgrade(t.Context(), false); !errors.Is(err, errCrashed) {
		t.Fatalf("upgrade: %v\n%s", err, out)
	}
	upgradeCrash = nil
	j, err := readJournal(o.Home)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.resume(t.Context(), j); err != nil {
		t.Fatalf("recovery: %v\n%s", err, out)
	}
	if _, err := os.Lstat(stage); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stage survived recovery: %s: %v", stage, err)
	}
	if diff := treeDiff(before, treeOf(t, o.Home, o.noise()...)); len(diff) != 0 {
		t.Fatalf("recovery changed the original tree:\n%s", strings.Join(diff, "\n"))
	}
}

func TestOraclesFailedSwapRestoresEarlierParts(t *testing.T) {
	root := t.TempDir()
	tree, stage := filepath.Join(root, "oracles"), filepath.Join(root, "stage")
	statusPut(t, filepath.Join(tree, "VERSION"), "1\n")
	statusPut(t, filepath.Join(tree, "docs/old"), "original")
	statusPut(t, filepath.Join(stage, "new/VERSION"), "2\n")
	statusPut(t, filepath.Join(stage, "new/skills/new/SKILL.md"), "new")
	// The staged docs are missing after VERSION and skills have moved.
	before := treeOf(t, tree)
	if err, undoErr := replaceOracleParts(tree, stage); !errors.Is(err, os.ErrNotExist) || undoErr != nil {
		t.Fatalf("swap error: %v, undo error: %v", err, undoErr)
	}
	if diff := treeDiff(before, treeOf(t, tree)); len(diff) != 0 {
		t.Fatalf("failed swap left:\n%s", strings.Join(diff, "\n"))
	}
}

func TestUpgradeOraclesIdenticalReinstall(t *testing.T) {
	o, out := upgradeWithOracles(t)
	install := func() {
		t.Helper()
		out.Reset()
		if err := o.apply(t.Context()); err != nil {
			t.Fatalf("install: %v\n%s", err, out)
		}
	}
	install()
	tree := filepath.Join(o.Home, "oracles")
	statusPut(t, filepath.Join(tree, "notes"), "unmanaged")
	file := filepath.Join(tree, "docs/oracle-checklist.md")
	before, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	install()
	after, err := os.Stat(file)
	if err != nil || !os.SameFile(before, after) || !strings.Contains(out.String(), "nothing was changed") {
		t.Fatalf("identical reinstall replaced or reported a change: %v\n%s", err, out)
	}
	// Same version and same length, different bytes.
	statusPut(t, filepath.Join(o.env("TALOS_ORACLES_SOURCE"), "docs/oracle-checklist.md"), "checklist v2\n")
	install()
	if got := statusRead(t, file); got != "checklist v2\n" || strings.Contains(out.String(), "Already up to date") {
		t.Fatalf("changed file: %q\n%s", got, out)
	}
}

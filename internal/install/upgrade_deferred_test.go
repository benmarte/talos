package install

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mixedNativeHome(t *testing.T) (Options, *bytes.Buffer, string, string) {
	t.Helper()
	o, out := upgradeHome(t)
	o.NoStatusline = true
	shipped := shippedScripts
	shippedScripts = map[string]string{"pipeline-agent.sh": digest([]byte(fakeScript))}
	t.Cleanup(func() { shippedScripts = shipped })
	script := filepath.Join(o.Home, "scripts/pipeline-agent.sh")
	statusPut(t, script, fakeScript)
	// Use a recognizable native build distinct from the one being installed.
	statusPut(t, o.Executable, "\x7fELF\x00github.com/benmarte/talos\x00older build")
	if err := os.Chmod(o.Executable, 0700); err != nil {
		t.Fatal(err)
	}
	// Both service migration and the Claude adapter can retire this alias.
	alias := filepath.Join(o.ClaudeDir, "skills/pipeline/SKILL.md")
	statusPut(t, alias, retiredMarker+"\nold alias\n")
	statusPut(t, filepath.Join(o.ClaudeDir, "plugins/installed_plugins.json"), `{"plugins":{"talos@talos":[{"scope":"user"}]}}`)
	statusPut(t, filepath.Join(o.UserHome, "stand-ins/claude"), "#!/bin/sh\necho '[]'\n")
	return o, out, script, alias
}

func TestUpgradeDefersCleanupForDormantWork(t *testing.T) {
	for _, kind := range []string{"stale", "resumable", "dirty", "unmerged"} {
		t.Run(kind, func(t *testing.T) {
			o, out, script, alias := mixedNativeHome(t)
			work := filepath.Join(o.Home, "run-control")
			switch kind {
			case "stale":
				putRun(t, o.Home, nil)
			case "resumable":
				putRun(t, o.Home, map[string]string{"ended": "", "result": "failed:tests", "resume": "policy"})
			case "dirty", "unmerged":
				_, lane := laneProject(t, o)
				work = lane
				statusPut(t, filepath.Join(lane, "work.txt"), "lane changes\n")
				if kind == "unmerged" {
					git(t, lane, "add", "work.txt")
					git(t, lane, "commit", "-q", "-m", "work")
				}
			}
			before := treeOf(t, o.UserHome)
			project := treeOf(t, work)
			old := digestOf(t, o.Executable)
			for _, dry := range []bool{true, false} {
				out.Reset()
				o.DryRun = dry
				if err := o.apply(t.Context()); err != nil || !strings.Contains(out.String(), "Deferring") {
					t.Fatalf("dry=%v: expected deferral, got %v\n%s", dry, err, out)
				}
				if dry {
					if diff := treeDiff(before, treeOf(t, o.UserHome)); len(diff) != 0 {
						t.Fatalf("preview changed files: %v", diff)
					}
				}
			}
			if digestOf(t, o.Executable) != digestOf(t, mustExecutable(t)) || digestOf(t, o.Executable+".previous") != old {
				t.Fatal("native update did not publish the new program and retain the old one")
			}
			if diff := treeDiff(project, treeOf(t, work)); len(diff) != 0 {
				t.Fatalf("native update changed project work: %v", diff)
			}
			if statusRead(t, script) != fakeScript || statusRead(t, alias) != retiredMarker+"\nold alias\n" || len(backups(t, o, "upgrade-")) != 0 {
				t.Fatal("deferred update migrated legacy files or created an upgrade backup")
			}
			if kind == "stale" {
				putRun(t, o.Home, map[string]string{"ended": "", "result": "ok:merged"})
				out.Reset()
				if err := o.apply(t.Context()); err != nil {
					t.Fatalf("finishing upgrade: %v\n%s", err, out)
				}
				for _, path := range []string{script, alias} {
					if _, err := os.Lstat(path); !os.IsNotExist(err) {
						t.Errorf("expected cleanup of %s after work finished, got %v\n%s", path, err, out)
					}
				}
			}
		})
	}
}

func TestUpgradeDeferredCleanupStillRefusesBlockers(t *testing.T) {
	for _, tc := range []struct{ kind, want string }{
		{"live", "live run " + runID},
		{"result before shutdown", "live run " + runID},
		{"ended before shutdown", "live run " + runID},
		{"slot", "holds the admission slot"},
		{"pending", "pending admission queue item"},
		{"unreadable", "project map"},
		{"no-overwrite", "without --no-overwrite"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			o, out, _, _ := mixedNativeHome(t)
			// A stale record must not mask a later hard blocker.
			dir := putRun(t, o.Home, nil)
			switch tc.kind {
			case "live", "result before shutdown", "ended before shutdown":
				if tc.kind != "live" {
					putPrivate(t, filepath.Join(dir, "result"), "failed:tests")
					putPrivate(t, filepath.Join(dir, "resume"), "policy")
				}
				if tc.kind == "ended before shutdown" {
					putPrivate(t, filepath.Join(dir, "ended"), "")
				}
				holdLock(t, filepath.Join(dir, "live"))
			case "slot":
				holdLock(t, filepath.Join(o.Home, "admission/slot.0"))
			case "pending":
				putPrivate(t, filepath.Join(o.Home, "admission/ticket.00000000000000000001-42"), "4242 7")
			case "unreadable":
				putPrivate(t, filepath.Join(o.Home, "maps/index.json"), "{not json")
			case "no-overwrite":
				o.NoOverwrite = true
			}
			before := treeOf(t, o.UserHome)
			for _, dry := range []bool{true, false} {
				o.DryRun = dry
				if err := o.apply(t.Context()); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("dry=%v: expected refusal naming %q, got %v\n%s", dry, tc.want, err, out)
				}
				if diff := treeDiff(before, treeOf(t, o.UserHome)); len(diff) != 0 {
					t.Fatalf("dry=%v: refusal changed files: %v", dry, diff)
				}
			}
		})
	}
}

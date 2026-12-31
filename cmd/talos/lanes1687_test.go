package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoFreeLaneSaysWhyAndRecovers1687: with every lane dirty off any issue
// branch, a run names each lane, why it is not free and the command that frees
// it, says why no lane was made, and waits; nothing in the lanes changes. The
// lanes folder's odd name (a tab, quotes, a command substitution) reaches no
// shell and makes no line of its own. A clean sibling is then taken while the
// dirty lane stays as it is, and a dead run's edit on another issue's branch is
// saved under that issue before its lane is reused.
func TestNoFreeLaneSaysWhyAndRecovers1687(t *testing.T) {
	const odd = "lanes\t'x' $(touch pwned)"
	s := driverSide(t, nil, func(s *oracleSide) {
		s.approved(t, 7, 19)
		s.approved(t, 8, 20)
	}, object{"agents": object{"runner": "custom", "runner_cmd": "false"}},
		object{"run": object{"max_lanes": 2, "lanes_dir": "../" + odd}})
	lanesDir := filepath.Join(filepath.Dir(s.dir), odd)
	file := strings.Fields(s.gitIn(t, s.dir, "ls-files"))[0]
	lane := func(n string) string { return filepath.Join(lanesDir, "widget-lane-"+n) }
	if err := os.MkdirAll(lanesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	makeLane := func(n string) {
		s.gitIn(t, s.dir, "worktree", "add", "-q", "--detach", lane(n), "origin/main")
		for _, marker := range []string{".talos-lane-home", ".talos-lane-auto"} {
			if err := os.WriteFile(filepath.Join(lane(n), marker), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		s.gitIn(t, lane(n), "checkout", "-q", "-b", "scratch-"+n)
		if err := os.WriteFile(filepath.Join(lane(n), file), []byte("work "+n+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	makeLane("1")
	makeLane("2")
	content := func(n string) string {
		data, _ := os.ReadFile(filepath.Join(lane(n), file))
		return string(data)
	}

	full := s.drive(t, "run", "--issue", "7", "--lane", "auto")
	if full.exit != "0" || full.last() != "stop action=wait reason=no-free-lane" {
		t.Fatalf("all dirty: exit %s %q\n%s", full.exit, full.last(), full.stderr)
	}
	for _, n := range []string{"1", "2"} {
		want := "no-free-lane path=<fixture>/" + strings.ReplaceAll(odd, "\t", "?") + "/widget-lane-" + n + " reason=dirty free=git -C '"
		if !strings.Contains(full.stderr, want) || content(n) != "work "+n+"\n" {
			t.Errorf("lane %s: no line %q, or its work changed\n%s", n, want, full.stderr)
		}
	}
	if !strings.Contains(full.stderr, "no-free-lane create=refused detail=") {
		t.Errorf("no reason for not making a lane:\n%s", full.stderr)
	}
	if _, err := os.Stat(filepath.Join(s.root, "pwned")); err == nil {
		t.Error("a lane path reached a shell")
	}
	for _, line := range strings.Split(full.stderr, "\n") {
		if strings.HasPrefix(line, "$(touch") || strings.HasPrefix(line, "'x'") {
			t.Errorf("a path made a line of its own: %q", line)
		}
	}

	// A clean sibling is taken; the dirty lane is left alone.
	s.gitIn(t, lane("2"), "checkout", "-q", "--", file)
	s.gitIn(t, lane("2"), "checkout", "-q", "--detach", "origin/main")
	if got := s.expect(t, "0", "stop merged pr=19", "run", "--issue", "7", "--lane", "auto"); got.count(put19) != 1 {
		t.Errorf("merges: %d", got.count(put19))
	}
	if content("1") != "work 1\n" || s.gitIn(t, lane("1"), "branch", "--show-current") != "scratch-1" {
		t.Errorf("the dirty lane changed: %q", content("1"))
	}

	// A dead run's edit on issue 9's branch is saved under issue 9, then the
	// lane is used; lane 2 is made dirty off any issue so lane 1 is the one.
	s.gitIn(t, lane("1"), "checkout", "-q", "-B", "feat/issue-9-dead")
	if _, err := os.Stat(lane("2")); err == nil {
		t.Fatal("the merged run's lane was expected to retire")
	}
	makeLane("2")
	got := s.drive(t, "run", "--issue", "8", "--lane", "auto")
	if got.exit != "0" || !strings.Contains(got.stderr, "talos: lane saved issue=9 ref=refs/talos/wip/9/developer path=") {
		t.Errorf("no line naming the saved work:\n%s", got.stderr)
	}
	if saved := s.gitIn(t, s.dir, "show", "refs/talos/wip/9/developer:"+file); saved != "work 1" {
		t.Errorf("issue 9's work: %q", saved)
	}
	if content("2") != "work 2\n" {
		t.Errorf("the unsavable lane changed: %q", content("2"))
	}
}

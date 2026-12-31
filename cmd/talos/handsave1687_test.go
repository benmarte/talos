package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestHandStageSavesItsWork1687: a developer stage started by hand
// (`talos agents developer`) whose agent fails, is killed by a signal or runs
// out of time keeps its edit under refs/talos/wip/<N>/developer. The checkout
// is left clean, nothing is pushed, and the next hand dispatch gets the work
// back. Each ending is a real local child process.
func TestHandStageSavesItsWork1687(t *testing.T) {
	policy := oraclePolicy(oracleDirect, object{"agents": object{"runner": "custom", "runner_cmd": "stage", "stage_timeout_s": 60}})
	s := newOracleSide(t, true, policy, func(s *oracleSide, t *testing.T) {
		s.host.issue(8, "Fresh", "New.\n", "pipeline:ready")
		s.program(t, "stage", `mode=$(cat "`+s.root+`/mode")
case $mode in
show) cat work.txt; echo CONFIRMED; exit 0 ;;
esac
echo "$mode" >>work.txt
case $mode in
fail) exit 1 ;;
signal) kill -KILL $$ ;;
hang) sleep 300 ;;
esac`)
		s.env = append(s.env, "TALOS_ISSUE=8", "TALOS_ISSUE_NUMBER=8")
	})
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", s.dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	remote := git("ls-remote", "origin")
	for _, mode := range []string{"fail", "signal", "hang"} {
		if err := os.WriteFile(filepath.Join(s.root, "mode"), []byte(mode), 0o600); err != nil {
			t.Fatal(err)
		}
		got := s.run(t, "agents", "developer", "do the work")
		if got.exit == "0" || !strings.Contains(got.stderr, "talos:unfinished saved role=developer issue=8 ref=refs/talos/wip/8/developer") {
			t.Fatalf("%s: exit %s\n%s", mode, got.exit, got.stderr)
		}
		if status := git("status", "--porcelain", "--untracked-files=all"); status != "" {
			t.Errorf("%s: the checkout is not clean: %q", mode, status)
		}
		if saved := git("show", "refs/talos/wip/8/developer:work.txt"); !strings.HasSuffix(saved, mode) {
			t.Errorf("%s: saved %q", mode, saved)
		}
		if now := git("ls-remote", "origin"); now != remote {
			t.Errorf("%s: the remote moved:\n%s\n%s", mode, remote, now)
		}
	}
	if err := os.WriteFile(filepath.Join(s.root, "mode"), []byte("show"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := s.run(t, "agents", "developer", "do the work")
	if got.exit != "0" || !strings.Contains(got.stdout, "fail\nsignal\nhang\n") {
		t.Errorf("the next dispatch did not get the work back: exit %s\n%s%s", got.exit, got.stdout, got.stderr)
	}
}

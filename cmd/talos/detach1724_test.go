package main

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestDetachedRunSaysWhyItFailed1724: a detached run whose stage child needs
// an interactive sign-in ends as agent-failed, and its private log says what
// to fix in a class line. The child's own words, which may hold a provider's
// or a secret's text, are not copied.
func TestDetachedRunSaysWhyItFailed1724(t *testing.T) {
	policy := oraclePolicy(oracleDirect, object{"agents": object{"runner": "custom", "runner_cmd": "stage"}})
	s := newOracleSide(t, true, policy, func(s *oracleSide, t *testing.T) {
		s.host.issue(8, "Fresh", "New.\n", "pipeline:ready")
		s.program(t, "stage", `echo "Not logged in. Please run /login (token sk-test-SECRET-1724)" >&2; exit 1`)
	})
	started := s.run(t, "run", "--detach", "--issue", "8")
	id := regexp.MustCompile(`run_id=([a-f0-9]{32})`).FindStringSubmatch(started.stdout)
	if started.exit != "0" || id == nil {
		t.Fatalf("detach: exit %s\n%s%s", started.exit, started.stdout, started.stderr)
	}
	var status oracleResult
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		if status = s.run(t, "run", "--status", id[1]); strings.Contains(status.stdout, "failed:") || strings.Contains(status.stdout, "stopped") {
			break
		}
	}
	logs := s.run(t, "run", "--logs", id[1])
	if !strings.Contains(logs.stdout, "runner requires noninteractive authentication; check this profile before retrying") {
		t.Errorf("no actionable reason:\nstatus %s\nlogs %s%s", status.stdout, logs.stdout, logs.stderr)
	}
	if strings.Contains(logs.stdout+status.stdout, "SECRET") || strings.Contains(logs.stdout, "Not logged in") {
		t.Errorf("the child's text reached the log:\n%s", logs.stdout)
	}
}

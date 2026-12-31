package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestResumeKeepsTheStoppedRunsSettings1712: a run of one issue stops at a
// failed stage. The operator then changes a setting. `run --resume <id>` goes on
// with that run in a new process under the settings it was pinned with; a new
// `run --issue` takes the current ones. A resume of another issue, of an unknown
// or tampered record, or of a record open to others is refused, and a stage that
// writes the record ends its run and its resumability.
func TestResumeKeepsTheStoppedRunsSettings1712(t *testing.T) {
	policy := oraclePolicy(oracleDirect, object{"agents": object{"runner": "custom", "runner_cmd": "stage"}})
	s := newOracleSide(t, true, policy, func(s *oracleSide, t *testing.T) {
		s.host.issue(8, "Fresh", "New.\n", "pipeline:ready")
		s.program(t, "stage", `cat >/dev/null
if [ -e "`+s.root+`/tamper" ]; then echo forged >"$TALOS_RUN_RESUME_FILE"; fi
echo "Not logged in" >&2; exit 1`)
	})
	userFile := filepath.Join(s.root, "home", ".talos", "talos.pipeline.json")
	setTimeout := func(n string) {
		if err := os.WriteFile(userFile, []byte(`{"agents": {"stage_timeout_s": `+n+`}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lastRun := func() (id string, record string) {
		t.Helper()
		list := s.run(t, "run", "--list")
		var rows []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(list.stdout), &rows); err != nil || len(rows) == 0 {
			t.Fatalf("run --list: %v\n%s", err, list.stdout)
		}
		id = rows[0].ID
		return id, filepath.Join(s.root, "home", ".talos", "run-control", id, "resume")
	}

	setTimeout("600")
	first := s.run(t, "run", "--issue", "8")
	if first.exit == "0" || !strings.Contains(first.stderr, "timeout_s=600") {
		t.Fatalf("first run: exit %s\n%s%s", first.exit, first.stdout, first.stderr)
	}
	id, record := lastRun()
	if info, err := os.Stat(record); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("resume record %v, %v", info, err)
	}

	setTimeout("900")
	resumed := s.run(t, "run", "--resume", id)
	if !strings.Contains(resumed.stderr, "note resumed="+id+" settings=pinned") || !strings.Contains(resumed.stderr, "timeout_s=600") ||
		strings.Contains(resumed.stderr, "timeout_s=900") {
		t.Fatalf("resume: exit %s\n%s%s", resumed.exit, resumed.stdout, resumed.stderr)
	}
	fresh := s.run(t, "run", "--issue", "8")
	if strings.Contains(fresh.stderr, "resumed=") || !strings.Contains(fresh.stderr, "timeout_s=900") {
		t.Fatalf("a new run: exit %s\n%s%s", fresh.exit, fresh.stdout, fresh.stderr)
	}

	refused := func(why string, want string, args ...string) {
		t.Helper()
		got := s.run(t, args...)
		if got.exit == "0" || !strings.Contains(got.stdout, "stop reason="+want) || strings.Contains(got.stderr, "stage-start") {
			t.Errorf("%s: exit %s\n%s%s", why, got.exit, got.stdout, got.stderr)
		}
	}
	id, record = lastRun()
	refused("another issue", "run-resume-unusable", "run", "--resume", id, "--issue", "9")
	refused("an unknown run", "run-resume-unusable", "run", "--resume", strings.Repeat("0", 32))
	refused("not a run ID", "run-resume-unusable", "run", "--resume", "../x")
	if err := os.Chmod(record, 0o644); err != nil {
		t.Fatal(err)
	}
	refused("a record open to others", "run-resume-unusable", "run", "--resume", id)
	if err := os.Chmod(record, 0o600); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(record)
	if !strings.Contains(string(data), "900") {
		t.Fatalf("the record does not hold the pinned timeout: %s", data)
	}
	if err := os.WriteFile(record, []byte(strings.ReplaceAll(string(data), "900", "960")), 0o600); err != nil {
		t.Fatal(err)
	}
	refused("a tampered record", "run-resume-unusable", "run", "--resume", id)

	// A stage that writes the record ends its run, and the run stays ended.
	if err := os.WriteFile(filepath.Join(s.root, "tamper"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	setTimeout("600")
	written := s.run(t, "run", "--issue", "8")
	if !strings.Contains(written.stdout+written.stderr, "config-mutated") {
		t.Errorf("a stage wrote the record: exit %s\n%s%s", written.exit, written.stdout, written.stderr)
	}
	id, record = lastRun()
	if _, err := os.Stat(record); err == nil {
		t.Error("the written record was kept")
	}
	refused("a run whose record a stage wrote", "run-resume-unusable", "run", "--resume", id)
}

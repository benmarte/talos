package ghvcs

import (
	"strings"
	"testing"
)

// jobLog1762 is a whole GitHub Actions job log, as the job's log address gives it
// when the run's archive has no file for the failed step: setup, the failed step
// with the runner's own output, the step's error line, then post-job cleanup.
func jobLog1762(runner string) string {
	stamp := "2026-12-28T01:00:00.0000000Z "
	lines := []string{
		"##[group]Run actions/checkout@v4", "Syncing repository: acme/widget", "##[endgroup]",
		"##[group]Run make test", "make test", "##[endgroup]",
	}
	lines = append(lines, strings.Split(runner, "\n")...)
	lines = append(lines, "##[error]Process completed with exit code 1.",
		"Post job cleanup.", "[command]/usr/bin/git version", "git version 2.47.1",
		"Temporarily overriding HOME='/home/runner/work/_temp/abc' before making global git config changes",
		"[command]/usr/bin/git config --global --add safe.directory /home/runner/work/widget/widget",
		"Cleaning up orphan processes")
	return stamp + strings.Join(lines, "\n"+stamp) + "\n"
}

// #1762: with only the whole job's log, the excerpt is the failed step's own
// failure lines (Go, pytest, Talos markers) or, for an unknown format, that
// step's last lines: never the post-job cleanup after it. Redaction stays.
func TestFailureLinesFromTheFailedStep1762(t *testing.T) {
	for _, tc := range []struct {
		name, runner string
		want         []string
	}{
		{"go", "=== RUN   TestSave\n--- FAIL: TestSave (0.00s)\n    save_test.go:12: want 2 notes, got 1 (token=ghp_abcdefghijklmnopqrstuvwxyz0123456789)\n=== RUN   TestLoad\n--- PASS: TestLoad (0.00s)\nFAIL\nFAIL\texample.com/widget/notes\t0.012s\nok  \texample.com/widget/other\t0.004s",
			[]string{"--- FAIL: TestSave (0.00s)", "    save_test.go:12: want 2 notes, got 1 (token=[redacted]", "FAIL example.com/widget/notes 0.012s"}},
		{"go panic", "=== RUN   TestRename\npanic: runtime error: index out of range [3] with length 3\ngoroutine 7 [running]:\nFAIL\texample.com/widget/notes\t0.020s",
			[]string{"panic: runtime error: index out of range [3] with length 3", "FAIL example.com/widget/notes 0.020s"}},
		{"pytest", "tests/test_store.py F.                                                   [100%]\n    def test_count():\n>       assert count(store) == 2\nE       assert 1 == 2\n=========================== short test summary info ============================\nFAILED tests/test_store.py::test_count - assert 1 == 2\nERROR tests/test_saver.py - ModuleNotFoundError: No module named 'notes.saver'",
			[]string{"E       assert 1 == 2", "FAILED tests/test_store.py::test_count - assert 1 == 2", "ERROR tests/test_saver.py - ModuleNotFoundError: No module named 'notes.saver'"}},
		{"talos markers", "FAIL  AC3 import is atomic\n  expected: 0 notes | actual: 2 notes\nRESULT: 4 passed, 1 failed",
			[]string{"FAIL  AC3 import is atomic", "  expected: 0 notes | actual: 2 notes", "RESULT: 4 passed, 1 failed"}},
		{"unknown format", "compiling 14 modules\nchecking schema\nschema check: column notes.archived_at does not exist\n3 problems found",
			[]string{"schema check: column notes.archived_at does not exist", "3 problems found"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := strings.Join(failureLines(jobLog1762(tc.runner), 40), "\n")
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("missing %q in\n%s", want, got)
				}
			}
			for _, cleanup := range []string{"Post job cleanup", "git version", "safe.directory", "orphan processes", "Syncing repository", "##[error]"} {
				if strings.Contains(got, cleanup) {
					t.Errorf("%q from outside the failed step in\n%s", cleanup, got)
				}
			}
			if strings.Contains(got, "ghp_abc") {
				t.Errorf("a credential in\n%s", got)
			}
		})
	}
	// A step's own log (the archive's file) has no error line or cleanup: it is
	// read whole, as before.
	step := "=== RUN   TestSave\n--- FAIL: TestSave (0.00s)\n    save_test.go:12: boom\nFAIL"
	if got := strings.Join(failureLines(step, 40), "\n"); !strings.Contains(got, "save_test.go:12: boom") {
		t.Errorf("a step log: %q", got)
	}
	// A whole log with no error line still stops before the post-job steps.
	noError := strings.Replace(jobLog1762("plain output\nlast step line"), "##[error]Process completed with exit code 1.", "", 1)
	if got := strings.Join(failureLines(noError, 40), "\n"); strings.Contains(got, "orphan processes") || !strings.Contains(got, "last step line") {
		t.Errorf("no error line: %q", got)
	}
}

// #1762 through the verb: a linked run whose job log is the whole job's log
// gives the Go failure, not the cleanup.
func TestLinkedRunExcerptGoFailure1762(t *testing.T) {
	f := newFixture(t)
	f.on("GET "+repoPath+"/actions/runs/5", ok(`{"id":5,"status":"completed","conclusion":"failure","head_sha":"`+shaA+`","repository":{"full_name":"acme/widget"}}`))
	f.on("GET "+repoPath+"/actions/runs/5/jobs?filter=latest&per_page=100", ok(`{"total_count":1,"jobs":[{"id":42,"run_id":5,"name":"test","conclusion":"failure"}]}`))
	f.on("GET "+repoPath+"/actions/jobs/42", ok(`{"name":"test","steps":[{"number":2,"name":"make test","conclusion":"failure"}]}`))
	f.on("GET "+repoPath+"/actions/jobs/42/logs", ok(jobLog1762("--- FAIL: TestSave (0.00s)\n    save_test.go:12: want 2 notes, got 1\nFAIL\texample.com/widget/notes\t0.012s")))
	got := do(t, f.adapter(t.TempDir()), "", "ci-failure-excerpt", "--run", "5")
	if got.code != 0 || !strings.Contains(got.out, "--- FAIL: TestSave") || !strings.Contains(got.out, "save_test.go:12: want 2 notes") ||
		strings.Contains(got.out, "orphan processes") || strings.Contains(got.out, "Post job cleanup") {
		t.Fatalf("%d %q", got.code, got.out)
	}
}

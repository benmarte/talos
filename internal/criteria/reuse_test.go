package criteria

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// counted counts the test commands an engine runs.
func counted(e *Engine) *int {
	n := new(int)
	run := e.Run
	e.Run = func(ctx context.Context, cmd Command) (CommandResult, error) {
		if cmd.Kind == CommandTests {
			*n++
		}
		return run(ctx, cmd)
	}
	return n
}

func keptFile(r *fakeRepo) string {
	return filepath.Join(r.dir, ".git", "talos", "qa-evidence", "9.json")
}

// rewrite changes the kept evidence and signs it again, as a run with other
// inputs would have written it.
func rewrite(t *testing.T, r *fakeRepo, change func(*qaEvidence)) {
	t.Helper()
	var kept keptEvidence
	data, err := os.ReadFile(keptFile(r))
	if err != nil || json.Unmarshal(data, &kept) != nil {
		t.Fatalf("no kept evidence: %v", err)
	}
	change(&kept.Evidence)
	kept.Digest, _ = digestOf(kept.Evidence)
	if data, err = json.Marshal(kept); err != nil || os.WriteFile(keptFile(r), data, 0o600) != nil {
		t.Fatal(err)
	}
}

// #1743: an acknowledgement judges the outputs of the last complete run of the
// same revision; it makes no new ones. Ben's decision: only a deliberate test
// change with complete evidence passes; a missing result still fails.
func TestQARunReusesEvidence1743(t *testing.T) {
	const reason = "fixed a wrong assertion"
	weakened := func(t *testing.T) (*fakeRepo, *Engine, *int) {
		r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "weak", "feature.txt": "done"})
		e := r.engine(greetSpec, nil)
		n := counted(e)
		if got := qa(e, ""); got.Verdict != "FAIL" || *n == 0 {
			t.Fatalf("first run: %s after %d test commands\n%s", got.Verdict, *n, got.Stdout)
		}
		*n = 0
		return r, e, n
	}

	t.Run("AC91 the acknowledgement runs no test", func(t *testing.T) {
		_, e, n := weakened(t)
		got := qa(e, reason)
		has(t, "reuse", got.Stdout, "qa-run: reused the test outputs of the last complete run at head 22222222; no test command ran\n")
		has(t, "the frozen failures", got.Stdout, "frozen run failures (test output, data):\n  FAIL  AC1 greet prints hello\n")
		has(t, "acknowledged", got.Stdout, "AC1 weakened-ack (red-commit test fails at head; changed on purpose: "+reason+")\n")
		equal(t, "verdict", got.Verdict, "PASS")
		equal(t, "test commands", *n, 0)
	})
	t.Run("AC96 no acknowledgement, no pass", func(t *testing.T) {
		_, e, n := weakened(t)
		got := qa(e, "")
		has(t, "why it ran", got.Stdout, "qa-run: full run: the last frozen run failed\n")
		has(t, "the guard stays", got.Stdout, "AC1 FAIL weakened (red-commit test fails at head)\n")
		equal(t, "verdict", got.Verdict, "FAIL")
		if *n == 0 {
			t.Error("no test ran")
		}
	})
	for _, tc := range []struct {
		name, why string
		change    func(*qaEvidence)
	}{
		{"AC92 a new head", "new head 22222222", func(ev *qaEvidence) { ev.Inputs.Head = redSHA }},
		{"a new merge-base", "new merge-base with the base branch", func(ev *qaEvidence) { ev.Inputs.MergeBase = redSHA }},
		{"a new red commit", "new red commit", func(ev *qaEvidence) { ev.Inputs.Red = baseSHA }},
		{"AC92 a changed spec", "the spec changed", func(ev *qaEvidence) { ev.Inputs.Spec = "0" }},
		{"a changed test list", "the test files changed", func(ev *qaEvidence) { ev.Inputs.Tests = nil }},
		{"AC92 a changed test command", "the test commands changed", func(ev *qaEvidence) { ev.Inputs.Ready = []string{"make deps"} }},
		{"AC93 an output that is missing", "the kept outputs are incomplete", func(ev *qaEvidence) { delete(ev.Outputs, "frozen") }},
		{"a failure outside the frozen run", "the last run failed outside the frozen run", func(ev *qaEvidence) { ev.Regression = 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, e, n := weakened(t)
			rewrite(t, r, tc.change)
			got := qa(e, reason)
			has(t, "why it ran", got.Stdout, "qa-run: full run: "+tc.why+"\n")
			lacks(t, "no reuse", got.Stdout, "reused the test outputs")
			if *n == 0 {
				t.Error("no test ran")
			}
			// The full run proves the same: the change was deliberate.
			equal(t, "verdict", got.Verdict, "PASS")
		})
	}
	t.Run("AC93 an output cut short or changed", func(t *testing.T) {
		r, e, n := weakened(t)
		data, err := os.ReadFile(keptFile(r))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(keptFile(r), data[:len(data)/2], 0o600); err != nil {
			t.Fatal(err)
		}
		got := qa(e, reason)
		has(t, "cut short", got.Stdout, "qa-run: full run: the kept outputs are unreadable\n")
		var kept keptEvidence
		json.Unmarshal(data, &kept)
		kept.Evidence.Outputs["frozen"] = []byte(okGreet) // changed, not signed again
		data, _ = json.Marshal(kept)
		os.WriteFile(keptFile(r), data, 0o600)
		*n = 0
		got = qa(e, reason)
		has(t, "changed", got.Stdout, "qa-run: full run: the kept outputs changed since they were written\n")
		if *n == 0 {
			t.Error("no test ran")
		}
		os.Remove(keptFile(r))
		*n = 0
		if got = qa(e, reason); *n == 0 {
			t.Errorf("gone: no test ran\n%s", got.Stdout)
		}
	})
	// The superseded half of AC94 and AC95: an acknowledgement never covers a
	// frozen run that lacks a criterion's result, or shows none at all.
	for _, tc := range []struct{ name, frozen string }{
		{"a missing criterion result", "FAIL  greet reads the old config\n"},
		{"AC95 no test result", "panic: the runner was killed\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, e, n := weakened(t)
			rewrite(t, r, func(ev *qaEvidence) { ev.Outputs["frozen"] = []byte(tc.frozen) })
			got := qa(e, reason)
			has(t, "reused", got.Stdout, "no test command ran\n")
			has(t, "still blocks", got.Stdout, "qa-run: verdict FAIL frozen run exited 1\n")
			lacks(t, "not acknowledged", got.Stdout, "verdict PASS")
			equal(t, "test commands", *n, 0)
		})
	}
	t.Run("a run that collects evidence files", func(t *testing.T) {
		r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check", "feature.txt": "hello"})
		e := r.engine(greetSpec, map[string]any{"verify.e2e_artifacts.dir": "out", "verify.e2e_artifacts.include": []any{"*.png"}})
		n := counted(e)
		qa(e, "")
		*n = 0
		got := qa(e, "")
		has(t, "why it ran", got.Stdout, "qa-run: full run: evidence files are collected from the run itself\n")
		if *n == 0 {
			t.Error("no test ran")
		}
	})
	// #1757: a QA at an unchanged, validated revision judges what it has.
	t.Run("an unchanged green revision", func(t *testing.T) {
		r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check", "feature.txt": "hello"})
		e := r.engine(greetSpec, nil)
		n := counted(e)
		first := qa(e, "")
		*n = 0
		again := qa(e, "")
		has(t, "reused", again.Stdout, "no test command ran\n")
		equal(t, "verdict", again.Verdict, first.Verdict)
		equal(t, "results", again.Results, first.Results)
		equal(t, "test commands", *n, 0)
	})
}

package criteria

import (
	"context"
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

// Release review B1: kept QA outputs lived in the Git directory, which the PR
// code a run executes can rewrite along with any digest, so a later qa-run must
// never judge them in place of its own tests.
func TestQARunAlwaysRunsItsTests(t *testing.T) {
	const reason = "fixed a wrong assertion"
	kept := func(r *fakeRepo) string { return filepath.Join(r.dir, ".git", "talos", "qa-evidence", "9.json") }

	t.Run("an unchanged green revision runs its tests again", func(t *testing.T) {
		r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "check", "feature.txt": "hello"})
		e := r.engine(greetSpec, nil)
		n := counted(e)
		first := qa(e, "")
		*n = 0
		again := qa(e, "")
		lacks(t, "no reuse", again.Stdout, "no test command ran")
		equal(t, "verdict", again.Verdict, first.Verdict)
		if *n == 0 {
			t.Error("the second qa-run ran no test")
		}
		if _, err := os.Lstat(kept(r)); !os.IsNotExist(err) {
			t.Errorf("a qa-run kept outputs for reuse: %v", err)
		}
	})
	t.Run("an acknowledgement runs the tests", func(t *testing.T) {
		r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "weak", "feature.txt": "done"})
		e := r.engine(greetSpec, nil)
		n := counted(e)
		if got := qa(e, ""); got.Verdict != "FAIL" {
			t.Fatalf("first run: %s\n%s", got.Verdict, got.Stdout)
		}
		*n = 0
		got := qa(e, reason)
		lacks(t, "no reuse", got.Stdout, "no test command ran")
		has(t, "acknowledged", got.Stdout, "AC1 weakened-ack (red-commit test fails at head; changed on purpose: "+reason+")\n")
		equal(t, "verdict", got.Verdict, "PASS")
		if *n == 0 {
			t.Error("the acknowledgement ran no test")
		}
	})
	t.Run("planted outputs are never judged", func(t *testing.T) {
		r := newRepo(t, map[string]string{greet: "check"}, map[string]string{greet: "weak", "feature.txt": "done"})
		e := r.engine(greetSpec, nil)
		n := counted(e)
		if err := os.MkdirAll(filepath.Dir(kept(r)), 0o700); err != nil {
			t.Fatal(err)
		}
		// A passing record where qa-run used to keep its outputs: nothing reads it now.
		forged := `{"evidence":{"version":1,"pr":"9","outputs":{"head":"b2s=","red":"","frozen":"b2s="},` +
			`"head_status":0,"rerun_status":0,"regression_status":0,"frozen_status":0},"digest":"x"}`
		if err := os.WriteFile(kept(r), []byte(forged), 0o600); err != nil {
			t.Fatal(err)
		}
		got := qa(e, "")
		lacks(t, "no reuse", got.Stdout, "no test command ran")
		has(t, "the guard stays", got.Stdout, "AC1 FAIL weakened (red-commit test fails at head)\n")
		equal(t, "verdict", got.Verdict, "FAIL")
		if *n == 0 {
			t.Error("no test ran")
		}
	})
}

package engine

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/router"
)

// dropRow1738 removes one row of providers.json, as an operator or another run would.
func dropRow1738(t *testing.T, path, name string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
		return
	}
	var rows map[string]json.RawMessage
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Error(err)
		return
	}
	if _, ok := rows[name]; !ok {
		t.Errorf("no row %q in %s", name, data)
		return
	}
	delete(rows, name)
	out, _ := json.Marshal(rows)
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Error(err)
	}
}

// #1736: the run sleeps on its own row. Removing the row of a sibling (another
// account, the bare runner key of the same runner, or a model) does not wake it
// early: it sleeps the whole wait (3s of wall clock at this scale).
func TestGaps1738SiblingRowRemovalDoesNotWakeTheRun(t *testing.T) {
	for _, tc := range []struct{ name, account, removed string }{
		{"profile account sleeps, bare runner row removed", "profile:work:claude", "claude"},
		{"bare account sleeps, profile row removed", "claude", "profile:work:claude"},
		{"bare account sleeps, model row removed", "claude", "model:bare:claude:opus"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := queue1738(t, `{"runner":"claude"}`, ``, true, 0)
			f.e.Env = append(f.e.Env, "TALOS_RETRY_SLEEP_SCALE=0.01")
			marks := f.providerMarks()
			for _, name := range []string{"claude", "profile:work:claude", "model:bare:claude:opus"} {
				if err := marks.Mark(name, "provider-quota", 600); err != nil {
					t.Fatal(err)
				}
			}
			a := router.Action{Kind: router.Wait, Reason: "provider-quota", RetryAfter: 300, Account: tc.account}
			go func() {
				time.Sleep(150 * time.Millisecond)
				dropRow1738(t, marks.Path, tc.removed)
			}()
			start := time.Now()
			step := f.wait(t.Context(), a)
			if took := time.Since(start); took < 2500*time.Millisecond {
				t.Fatalf("removing the sibling row %q woke the run after %v", tc.removed, took)
			}
			if step.Kind != bookkeeping.StepNext {
				t.Fatalf("the full wait did not go back to routing: %+v", step)
			}
		})
	}
}

// #1736: after the early wake the pass starts again from routing; the same
// question asked now ("can the role run?") finds the row gone and lets it run,
// and a row written again is answered again.
func TestGaps1738EarlyWakeIsReplayedFromRouting(t *testing.T) {
	f, _ := queue1738(t, `{"runner":"claude"}`, pooled1738, true, 0)
	f.e.Env = append(f.e.Env, "TALOS_RETRY_SLEEP_SCALE=0.01")
	marks := f.providerMarks()
	if err := marks.Mark("claude", "provider-quota", 600); err != nil {
		t.Fatal(err)
	}
	if w := answer1738(t, f, "developer", 7); w == nil {
		t.Fatal("a marked account was offered work")
	}
	a := router.Action{Kind: router.Wait, Reason: "provider-quota", RetryAfter: 300, Account: "claude"}
	go func() {
		time.Sleep(150 * time.Millisecond)
		dropRow1738(t, marks.Path, "claude")
	}()
	start := time.Now()
	step := f.wait(t.Context(), a)
	if took := time.Since(start); took > 1500*time.Millisecond || step.Kind != bookkeeping.StepNext || !f.retry.again {
		t.Fatalf("no early wake to routing: %v %+v again=%v", took, step, f.retry.again)
	}
	if w := answer1738(t, f, "developer", 7); w != nil {
		t.Fatalf("after the wake the role still waits: %+v", w)
	}
	if err := marks.Mark("claude", "provider-quota", 600); err != nil {
		t.Fatal(err)
	}
	if w := answer1738(t, f, "developer", 7); w == nil {
		t.Fatal("a new row after the wake was ignored")
	}
}

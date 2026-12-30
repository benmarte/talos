package leases

import (
	"context"
	"testing"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// leases (tests/retired-audit.tsv names each one), with the same inputs and
// expected outcomes.

// test-lease-holder-pid.sh AC4/AC5 (#1076): under `run` (TALOS_RUN_PID set,
// alone or with TALOS_LEASE_PID) the lease line carries the run's pid, the lease
// is the run's own (re-entrant) and is not counted in flight, and no
// lease-holder-unset warning is due even with a dead TALOS_LEASE_PID.
func TestRetiredIRunPIDOwnsTheLease(t *testing.T) {
	for _, name := range []string{"HOME", "TALOS_HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	llm := lookup(map[string]any{"execution.orchestrator": "llm"})
	for name, session := range map[string]int{"run alone": 0, "run and session": livePID(t)} {
		path, clock := newLedger(t)
		run := livePID(t)
		s := open(t, path, clock, func(o *Options) { o.RunPID, o.LeasePID, o.Config = run, session, llm })
		if err := s.acquireErr(context.Background(), 7); err != nil {
			t.Fatal(err)
		}
		wantText(t, path, line(7, t0, t0+60, run))
		clock.set(t0 + 1)
		wantState(t, s, 7, StateOwn)
		if live, err := s.LiveIssues(); err != nil || len(live) != 0 {
			t.Errorf("%s: the run's own lease is in flight: %v, %v", name, live, err)
		}
		if s.HolderUnset() {
			t.Errorf("%s: warned lease-holder-unset under run", name)
		}
	}
	path, clock := newLedger(t)
	dead := open(t, path, clock, func(o *Options) { o.RunPID, o.LeasePID, o.Config = livePID(t), deadPID(t), llm })
	if dead.HolderUnset() {
		t.Error("warned lease-holder-unset under run with a dead TALOS_LEASE_PID")
	}
	unset := open(t, path, clock, func(o *Options) { o.Config = llm })
	if !unset.HolderUnset() {
		t.Error("no lease-holder-unset in the LLM loop with TALOS_LEASE_PID unset")
	}
}

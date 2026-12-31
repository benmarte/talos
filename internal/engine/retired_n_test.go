package engine

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/review"
	"github.com/benmarte/talos/internal/router"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// the engine (tests/retired-audit.tsv names each one), with the same inputs
// and expected outcomes.

// reapedPID is the pid of a child that has already exited and been waited for,
// the pid a one-shot `next` leaves behind in the ledger.
func reapedPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

// test-throughput-trial.sh AC61 (the emitter): an engineering handoff needs
// observed evidence. An unmergeable or unreadable PR, and a check answer that
// says it could not be read, are no evidence and end the proof there; a stated
// pending (or missing) answer is evidence that CI is underway, so the proof goes
// on to the spec.
func TestRetiredN_HandoffNeedsReadEvidence(t *testing.T) {
	pr := router.PR{N: 109, Issue: 9, Head: strings.Repeat("a", 40), Stage: router.PRCI}
	for _, c := range []struct {
		name      string
		mergeable error
		checks    error
		goesOn    bool
	}{
		{"unmergeable", &review.ExitError{Code: 1, Message: "CONFLICTING"}, nil, false},
		{"checks unread", nil, &review.ExitError{Code: 2, Message: "pr-checks-required: unread: unit"}, false},
		{"checks failed", nil, &review.ExitError{Code: 1, Message: "pr-checks-required: failed: unit"}, false},
		{"checks pending", nil, &review.ExitError{Code: 2, Message: "pr-checks-required: pending or missing: unit"}, true},
		{"checks green", nil, nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := openEngine(t, t.TempDir(), `{"merge":{"required_checks":["unit"]}}`, nil)
			var calls []string
			nextGate(t, e, nextClient(func(verb string, args []string, _ []byte) ([]byte, error) {
				calls = append(calls, verb)
				switch verb {
				case "pr-mergeable":
					return []byte("MERGEABLE\n"), c.mergeable
				case "pr-checks-required":
					return nil, c.checks
				}
				return nil, &review.ExitError{Code: 4, Message: verb + ": not in this fixture"}
			}))
			if e.handoffProven(t.Context(), &router.State{PRs: []router.PR{pr}}, nil, pr) {
				t.Fatal("proven without a spec")
			}
			after := len(calls) > 2
			if after != c.goesOn {
				t.Errorf("calls %q: the proof went on = %v, want %v", calls, after, c.goesOn)
			}
		})
	}
}

// test-talos-next.sh #522 AC1/AC6: a dead holder's line older than the reclaim
// age is no lease, so `next` answers the normal dispatch and says so exactly
// once as a warning, never on the action line. A live holder still waits and
// nothing is announced.
func TestRetiredN_DeadHolderReclaimIsAnnouncedOnce(t *testing.T) {
	dispatch := router.Result{Action: router.Action{Kind: router.Dispatch, Stage: router.StageValidator, Issue: 7}}
	run := func(t *testing.T, holder int) (router.Result, []string, *leases.Store) {
		t.Helper()
		e, store := leaseEngine(t, `{}`)
		var notes []string
		e.Warn = func(line string) { notes = append(notes, line) }
		// TALOS_NOW is 1060: the line is 60 s old, past the 10 s reclaim age.
		line := fmt.Sprintf("issue=7 held=1000 expires=2800 pid=%d\n", holder)
		if err := os.WriteFile(store.Path(), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		r, err := e.takeRoute(t.Context(), store, &router.State{}, dispatch, "")
		if err != nil {
			t.Fatal(err)
		}
		return r, notes, store
	}

	r, notes, store := run(t, reapedPID(t))
	if r.Action.Kind != router.Dispatch || r.Action.Issue != 7 || strings.Contains(r.String(), "reclaimed") {
		t.Fatalf("a dead holder's lease: %s", r.String())
	}
	if len(notes) != 1 || notes[0] != "talos next: lease reclaimed from dead holder issue=7" {
		t.Errorf("notes = %q, want the one reclaim line", notes)
	}
	wantLease(t, store, leases.StateOwn)

	r, notes, _ = run(t, os.Getppid())
	if r.Action.Kind != router.Wait || r.Action.Reason != router.WaitLease {
		t.Fatalf("a live holder: %s", r.String())
	}
	for _, n := range notes {
		if strings.Contains(n, "reclaimed") {
			t.Errorf("a reclaim was announced for a live holder: %q", n)
		}
	}
}

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// #1766: `talos gate merge` honours a developer question on the PR before any
// read or write: no stamp recovery, no enqueue (Talos queue or the provider's)
// and no merge verdict, though no label holds the PR and every approval is
// current on its unchanged head. Only the hold file the stop left decides it.

type gateHoldCase struct {
	name    string
	policy  string
	env     []string
	args    []string
	free    string // stdout without the hold: what the hold stops
	prepare func(*gateHost)
}

func gateHoldCases() []gateHoldCase {
	return []gateHoldCase{
		{name: "direct merge", policy: `{"pr":{"draft":false}}`, env: []string{"TALOS_RUN_POLICY=pinned", "TALOS_RUN_DRAFT=true"},
			args: []string{"9", "42"}, free: "verdict=merge\nci_runs=3\n"},
		{name: "talos queue", policy: `{"merge":{"queue":"talos"}}`, env: []string{"TALOS_RUN_QUEUE_CI=candidate"},
			args: []string{"9", "42"}, free: "verdict=wait\nreason=queued\n", prepare: func(h *gateHost) {
				if err := os.Mkdir(filepath.Join(h.dir, ".git"), 0o700); err != nil {
					h.t.Fatal(err)
				}
			}},
		{name: "provider queue", policy: `{"merge":{"queue":"native"}}`,
			args: []string{"9", "42", "--head", gatePin}, free: "verdict=wait\nreason=provider-queued\n"},
	}
}

func newHeldGate(t *testing.T, tc gateHoldCase) *gateHost {
	t.Helper()
	h := newGateHost(t, tc.policy)
	h.engine.Env = append(h.engine.Env, tc.env...)
	if tc.prepare != nil {
		tc.prepare(h)
	}
	return h
}

func TestGateMergeHonoursADeveloperQuestion(t *testing.T) {
	for _, tc := range gateHoldCases() {
		for _, state := range []string{"owed\n9\n", "asked\n9\n", "taken\n9\n", "owed\n0\n"} {
			t.Run(tc.name+" "+state[:4], func(t *testing.T) {
				h := newHeldGate(t, tc)
				path := filepath.Join(h.dir, "talos-owner-question.42")
				if err := os.WriteFile(path, []byte(state), 0o600); err != nil {
					t.Fatal(err)
				}
				for range 2 { // a rerun, as after a restart, reads the same hold
					h.check(0, "verdict=wait\nreason=developer-question\n", tc.args...)
				}
				if len(h.calls) != 0 {
					t.Fatalf("the gate touched the provider under the hold: %q", h.calls)
				}
				if raw, err := os.ReadFile(path); err != nil || string(raw) != state {
					t.Fatalf("the gate changed the hold: %q %v", raw, err)
				}
				if state == "owed\n0\n" {
					return // it names no PR: only its own issue's is held
				}
				// The same PR passed under another issue is held too.
				other := append([]string{tc.args[0], "43"}, tc.args[2:]...)
				h.check(0, "verdict=wait\nreason=developer-question\n", other...)
				if len(h.calls) != 0 {
					t.Fatalf("the gate touched the provider under the hold: %q", h.calls)
				}
			})
		}
	}
}

func TestGateMergeWithoutTheQuestionGoesOn(t *testing.T) {
	for _, tc := range gateHoldCases() {
		t.Run(tc.name, func(t *testing.T) {
			h := newHeldGate(t, tc)
			// Another PR of the issue, and a sibling's question, hold nothing here.
			for name, text := range map[string]string{"talos-owner-question.42": "asked\n10\n", "talos-owner-question.5": "asked\n77\n"} {
				if err := os.WriteFile(filepath.Join(h.dir, name), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			h.check(0, tc.free, tc.args...)
		})
	}
}

func TestGateMergeUnreadableQuestionHolds(t *testing.T) {
	for _, tc := range gateHoldCases() {
		t.Run(tc.name, func(t *testing.T) {
			h := newHeldGate(t, tc)
			if err := os.Mkdir(filepath.Join(h.dir, "talos-owner-question.42"), 0o700); err != nil {
				t.Fatal(err)
			}
			h.check(1, "stop reason=state-unavailable\n", tc.args...)
			if len(h.calls) != 0 {
				t.Fatalf("the gate touched the provider: %q", h.calls)
			}
		})
	}
}

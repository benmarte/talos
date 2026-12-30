package landing

import (
	"context"
	"strings"
	"testing"
)

// test-queue-conflict-route-1235.sh AC2 and AC3: a confirmed conflict is read
// ahead of the CI gate, since a conflicting pull request gets no CI run and a
// wait on it would never end; a conflict only in union paths lists no files, so
// once CI is green the gate waits for the sync instead of sending the developer back.
func TestRetiredJ_ConflictIsReadAheadOfPendingCI(t *testing.T) {
	for _, c := range []struct {
		name, files, reason string
		mergeable, ci       int
		verdict             Verdict
		readsCI             bool
	}{
		{"a ready PR with pending checks and a conflict", "a.go", "merge-conflict", 1, 2, VerdictRedispatch, false},
		{"a conflict only in union paths, CI green", "", "base-synced", 1, 0, VerdictWait, true},
		{"pending checks without a conflict", "", "ci-pending", 0, 2, VerdictWait, true},
	} {
		w := newWorld(t)
		w.fail("pr-checks-required", c.ci, "", "")
		w.set("conflict-files", c.files)
		w.fail("pr-mergeable", c.mergeable, "", "")
		res, err := w.service().Gate(context.Background(), GateRequest{PR: 12, Issue: 9})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if res.Verdict != c.verdict || res.Reason != c.reason {
			t.Errorf("%s: %s %q, want %s %q", c.name, res.Verdict, res.Reason, c.verdict, c.reason)
		}
		if got := w.count("pr-checks-required") > 0; got != c.readsCI {
			t.Errorf("%s: read CI = %v, calls %q", c.name, got, w.calls)
		}
	}
}

// test-stage-label-873.sh AC7-AC9: with board.stage_label on, a closing merge
// removes every talos:stage:<role> marker from the issue in one call; a
// part-of merge keeps the marker (the issue is still being worked); with the
// key off (the default) no marker call is made at all.
func TestRetiredJ_ClosingMergeClearsEveryStageMarker(t *testing.T) {
	clear := "label-issue 9"
	for _, role := range []string{"validator", "pm", "designer", "developer", "reviewer", "security", "adversarial", "docs", "qa"} {
		clear += " --remove talos:stage:" + role
	}
	markers := func(w *world) (n int) {
		for _, c := range w.calls {
			if strings.Contains(c, "talos:stage:") {
				n++
			}
		}
		return n
	}
	for _, c := range []struct {
		name    string
		on      bool
		partOf  bool
		cleared bool
	}{
		{"a closing merge with the key on", true, false, true},
		{"a part-of merge with the key on", true, true, false},
		{"the key off", false, false, false},
	} {
		w := newWorld(t)
		if c.on {
			w.config["board.stage_label"] = true
		}
		if c.partOf {
			w.set("pr-closes-issue", "part-of")
		}
		if res := land(t, w); res.Outcome != OutcomeLanded {
			t.Fatalf("%s: landing %+v", c.name, res)
		}
		want := 0
		if c.cleared {
			want = 1
		}
		if got := w.count(clear); got != want || markers(w) != want {
			t.Errorf("%s: %d full clears and %d marker calls, want %d of each; calls %q", c.name, got, markers(w), want, w.calls)
		}
	}
}

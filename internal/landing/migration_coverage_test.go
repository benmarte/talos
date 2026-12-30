package landing

import "testing"

func TestLandingRejectsChangedCIAfterApproval(t *testing.T) {
	for _, tc := range []struct {
		name, message, reason string
		code                  int
	}{
		{"pending", "running", "ci-pending", 2},
		{"unreadable", "pr-checks-required: unread: timeout", "ci-unverified", 2},
		{"failed", "pr-checks-required: failed: unit", "ci-rerun", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			s := w.service()
			gate, err := s.Gate(t.Context(), GateRequest{PR: 12, Issue: 9, Head: headSHA})
			if err != nil || gate.Verdict != VerdictMerge {
				t.Fatalf("initial gate: %+v, %v", gate, err)
			}
			w.fail("pr-checks-required", tc.code, "", tc.message)
			result, err := s.Land(t.Context(), authorize(t, grant()), 0, false)
			if err != nil || result.Outcome != OutcomeRefused || result.Reason != tc.reason || result.Sent || result.Pending || w.count("merge-pr") != 0 || w.recordText() != "" {
				t.Fatalf("changed CI: %+v, %v; calls %v", result, err, w.calls)
			}
		})
	}
}

func TestQueuedApprovalReadFailsBeforeWrite(t *testing.T) {
	for _, tc := range []struct {
		code    int
		reason  string
		outcome Outcome
	}{
		{1, "approvals-stale", OutcomeRefused},
		{2, "approvals-unverified", OutcomeRefused},
		{ExitRateLimited, "rate-limited", OutcomeRateLimited},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			w := newWorld(t)
			w.config["merge.queue"] = "talos"
			s := w.service()
			lock := queueClaim(t, w, s)
			g := grant()
			g.BaseSHA, g.Tree = baseSHA, treeSHA
			w.fail("check-approval-sha", tc.code, "", "unavailable")
			res, err := s.Merge(t.Context(), lock, authorize(t, g))
			if err != nil || res.Outcome != tc.outcome || res.Reason != tc.reason || res.Sent || res.Pending || w.count("merge-pr") != 0 || w.recordText() != "" {
				t.Fatalf("failed approval read: %+v, %v; calls %v", res, err, w.calls)
			}
		})
	}
}

func TestQueueRecoveryMustSettleBeforeNewLanding(t *testing.T) {
	w := newWorld(t)
	w.config["merge.queue"] = "talos"
	s := w.service()
	saved := w.pending("9", "-")
	lock := queueClaim(t, w, s)
	g := grant()
	g.BaseSHA, g.Tree = baseSHA, treeSHA
	auth := authorize(t, g)
	w.fail("pr-merge-commit", 1, "", "no receipt")
	w.fail("pr-state", 1, "closed", "read failed")
	if got := s.RecoverHeld(t.Context(), lock, 0); got.State != RecoveryUnverified || w.recordText() != saved {
		t.Fatalf("retired a record on a failed read: %+v", got)
	}
	res, err := s.Merge(t.Context(), lock, auth)
	if err != nil || res.Outcome != OutcomeBusy || !res.Pending || res.Sent || w.count("merge-pr") != 0 || w.recordText() != saved {
		t.Fatalf("overwrote unresolved landing: %+v, %v", res, err)
	}
	w.set("pr-state", "open")
	w.set("pr-head", movedSHA)
	if got := s.RecoverHeld(t.Context(), lock, 0); got.State != RecoveryRetired || w.recordText() != "" || w.count("close-issue") != 0 {
		t.Fatalf("did not retire superseded landing: %+v", got)
	}
	w.set("pr-state", "open\nqa:pass")
	w.set("view-pr", `{"number":12,"baseRefName":"main","headRefOid":"`+movedSHA+`","labels":[{"name":"qa:pass"}]}`)
	res, err = s.Merge(t.Context(), lock, auth)
	if err != nil || res.Outcome != OutcomeRefused || res.Sent || w.count("merge-pr") != 0 || w.recordText() != "" {
		t.Fatalf("old grant survived recovery at a new head: %+v, %v", res, err)
	}
}

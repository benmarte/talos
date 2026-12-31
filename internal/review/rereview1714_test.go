package review

import (
	"context"
	"strings"
	"testing"
)

// #1714: a fix round that changed only the PR's body leaves a
// re-review marker. From then on the reviewer's and the adversarial reviewer's
// older approvals count nowhere: not as current, not as a lost stamp the gate
// may put back, not as a verdict, not as a duplicate that skips the new post,
// not as a receipt a new spec generation keeps. Security's stays.

func rereviewFake() *fakePull {
	f := newFake()
	f.labels = []string{"review:approved", "security:approved", "adversarial:approved"}
	for _, role := range []string{"reviewer", "security", "adversarial"} {
		f.say(testMe, "good\n"+covered(shaA)+"\n"+approvalMarker(shaA, role))
	}
	return f
}

func rereviewComment() string {
	return "the body changed\n\nround=" + strings.Repeat("e", 32) + "\n" + RereviewMarker(shaA, RereviewRoles)
}

func evidenceStates(t *testing.T, gate *Gate) map[string]string {
	t.Helper()
	rows, _, err := gate.EvidenceList(context.Background(), testPR, shaA)
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]string{}
	for _, row := range rows {
		states[row.Role] = row.State
	}
	return states
}

func TestRereviewMarkerVoidsJudgingApprovals1714(t *testing.T) {
	ctx := context.Background()
	f := rereviewFake()
	gate := newTestGate(t, f, nil, nil)
	check := func() ApprovalCheck {
		t.Helper()
		got, err := gate.CheckApproval(ctx, testPR, CheckOptions{StaleList: true})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	same(t, "before the marker", check().Current, true)

	f.say(testMe, rereviewComment())
	got := check()
	same(t, "code", got.Code, 1)
	var stale []string
	for _, s := range got.Stale {
		stale = append(stale, s.Role)
	}
	same(t, "stale roles", stale, []string{"reviewer", "adversarial"})
	for _, want := range []string{"stale role=reviewer label=review:approved", "stale role=adversarial label=adversarial:approved"} {
		same(t, want, contains(got.Stdout, want), true)
	}
	states := evidenceStates(t, gate)
	same(t, "reviewer evidence", states["reviewer"], "missing")
	same(t, "adversarial evidence", states["adversarial"], "missing")
	same(t, "security evidence", states["security"], "present")

	// With the labels gone, the same-head marker is no lost stamp to restore.
	f.labels = []string{"security:approved"}
	states = evidenceStates(t, gate)
	same(t, "reviewer not lost", states["reviewer"], "missing")
	same(t, "adversarial not lost", states["adversarial"], "missing")
	verdicts, _, err := gate.VerdictList(ctx, testPR)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range verdicts {
		if v.Role == "reviewer" || v.Role == "adversarial" {
			same(t, v.Role+" verdict", v.Kind, "none")
		}
	}
	_, err = gate.PostApproval(ctx, ApprovalRequest{PR: testPR, Role: "reviewer", RecoverOnly: true})
	wantCode(t, "recover-only restores nothing", err, 3)

	// A fresh review at the same head is posted, not taken as a duplicate, and
	// counts; the adversarial one is still owed.
	f.log = nil
	res, err := gate.PostApproval(ctx, ApprovalRequest{PR: testPR, Role: "reviewer", Judgment: Judgment{Head: shaA}, Body: []byte("fresh\n" + covered(shaA))})
	if err != nil || !res.Posted || f.count("comment-pr") != 1 {
		t.Fatalf("the fresh approval was not posted: %+v %v %v", res, err, f.log)
	}
	f.labels = append(f.labels, "adversarial:approved")
	got = check()
	stale = nil
	for _, s := range got.Stale {
		stale = append(stale, s.Role)
	}
	same(t, "only adversarial still stale", stale, []string{"adversarial"})
}

// The control: without the marker the same thread has a lost reviewer stamp,
// and a marker by an untrusted author changes nothing.
func TestRereviewMarkerNeedsTrustedAuthor1714(t *testing.T) {
	f := rereviewFake()
	f.labels = []string{"security:approved", "adversarial:approved"}
	gate := newTestGate(t, f, nil, nil)
	same(t, "lost without a marker", evidenceStates(t, gate)["reviewer"], "lost")
	f.labels = append(f.labels, "review:approved")
	f.say("mallory", rereviewComment())
	got, err := gate.CheckApproval(context.Background(), testPR, CheckOptions{StaleList: true})
	if err != nil || !got.Current {
		t.Fatalf("an untrusted marker voided approvals: %+v %v", got, err)
	}
}

// A new spec generation keeps no approval a re-review marker follows.
func TestRereviewMarkerIsNoRetainedReceipt1714(t *testing.T) {
	trust := Trust{Verify: true, Login: testMe, Identity: IdentityKnown}
	approval := Comment{Author: testMe, Body: covered(shaA) + "\nPolicy " + testKey + "\n" + approvalMarker(shaA, "reviewer")}
	keys := map[string]string{"reviewer": testKey}
	lines, err := NewGeneration([]Comment{approval}, trust, "", shaA, keys)
	if err != nil || len(lines) != 2 {
		t.Fatalf("control: the receipt is not kept: %q %v", lines, err)
	}
	marker := Comment{Author: testMe, Body: rereviewComment()}
	lines, err = NewGeneration([]Comment{approval, marker}, trust, "", shaA, keys)
	if err != nil || len(lines) != 1 {
		t.Errorf("a voided approval was kept: %q %v", lines, err)
	}
}

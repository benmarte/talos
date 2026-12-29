package engine

import (
	"errors"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/router"
)

// #1751: every merge-failed stop line carries a bounded `detail=<word>`.

func detailOf(t *testing.T, line string) string {
	t.Helper()
	i := strings.LastIndex(line, " detail=")
	if i < 0 {
		t.Fatalf("no detail on %q", line)
	}
	d := line[i+len(" detail="):]
	if !safeDetailRE.MatchString(d) {
		t.Fatalf("detail %q is not a safe word on %q", d, line)
	}
	return d
}

var hostile = []string{
	"",
	"https://example.invalid/x?token=abc123",
	"/Users/someone/.config/secret",
	"ghp_0123456789abcdefghijklmnopqrstuvwxyz",
	"line one\nline two",
	"Has Upper Case",
	strings.Repeat("a", 500),
	"1leading-digit",
}

func TestSafeDetailReducesHostileText(t *testing.T) {
	for _, raw := range hostile {
		if got := safeDetail(raw, detailOutcomeUnknown); got != detailOutcomeUnknown {
			t.Errorf("%q leaked as %q", raw, got)
		}
	}
	if got := safeDetail("landing-owned", "x"); got != "landing-owned" {
		t.Fatalf("a fixed word changed: %q", got)
	}
}

func TestMergeFailedLinesAlwaysCarryDetail(t *testing.T) {
	for _, raw := range hostile {
		for name, r := range map[string]landing.Result{
			"unverified": {Outcome: landing.OutcomeUnverified, Pending: true, Reason: raw},
			"refused":    {Outcome: landing.OutcomeRefused, Reason: raw, Refusal: landing.Refusal{Reason: raw, Said: raw}},
			"refused-ok": {Outcome: landing.OutcomeRefused, Reason: "merge-refused"},
			"other":      {Outcome: landing.OutcomeNotMerged, Reason: raw},
		} {
			s := landingStep(13, false, r, nil)
			if !strings.Contains(s.Line, "reason=merge-failed") || s.Exit != 1 {
				t.Fatalf("%s: %+v", name, s)
			}
			detailOf(t, s.Line)
			if strings.Contains(s.Line, "\n") || len(s.Line) > 200 {
				t.Fatalf("%s: unbounded line %q", name, s.Line)
			}
		}
	}
	// A confirmed merge whose completion is unverified keeps its recovery word.
	s := landingStep(13, false, landing.Result{Merged: true, Pending: true, Outcome: landing.OutcomeUnverified}, nil)
	if !strings.HasPrefix(s.Line, "merged pr=13 reason=merge-failed recovery=unverified") || detailOf(t, s.Line) != detailOutcomeUnknown {
		t.Fatalf("%q", s.Line)
	}
}

func TestRefusalDetailFallsBackAndKeepsWords(t *testing.T) {
	if got := refusalDetail(landing.Result{}); got != " detail="+detailMergeRefused {
		t.Fatalf("empty refusal: %q", got)
	}
	if got := refusalDetail(landing.Result{Reason: "merge-refused"}); got != " detail="+detailMergeRefused {
		t.Fatalf("generic refusal: %q", got)
	}
	if got := refusalDetail(landing.Result{Refusal: landing.Refusal{Reason: "not-mergeable"}}); got != " detail=not-mergeable" {
		t.Fatalf("refusal word changed: %q", got)
	}
	if got := refusalDetail(landing.Result{Reason: "labels-changed"}); got != " detail=labels-changed" {
		t.Fatalf("reason word changed: %q", got)
	}
	for _, raw := range hostile[1:] {
		if got := refusalDetail(landing.Result{Refusal: landing.Refusal{Reason: raw}, Reason: raw}); got != " detail="+detailMergeRefused {
			t.Errorf("%q leaked as %q", raw, got)
		}
	}
}

// A refusal word is printed only when it is one a provider adapter writes: a
// well-formed word read back from stderr that Talos never writes is not shown.
func TestRefusalDetailOnlyKnownWords(t *testing.T) {
	for w := range knownRefusals {
		if !safeDetailRE.MatchString(w) {
			t.Errorf("%q is not a safe word", w)
		}
		if got := refusalDetail(landing.Result{Reason: "merge-refused", Refusal: landing.Refusal{Reason: w}}); got != " detail="+w {
			t.Errorf("%q: got %q", w, got)
		}
	}
	for _, w := range []string{"visit-evil-example", "token-abc", "x"} {
		if got := refusalDetail(landing.Result{Reason: "merge-refused", Refusal: landing.Refusal{Reason: w}}); got != " detail="+detailMergeRefused {
			t.Errorf("%q leaked: %q", w, got)
		}
	}
}

func TestAuthorizeRouteRejectionNamesItsCause(t *testing.T) {
	a := router.Action{Kind: router.Merge, PR: 13, Issue: 5}
	head := strings.Repeat("1", 40)
	gate := landing.GateResult{PR: 13, Issue: 5, Verdict: landing.VerdictMerge, Base: "stable", Head: head,
		PRLabels: []string{"qa:pass"}, IssueLabels: []string{}, CIRuns: "7"}
	for want, change := range map[string]func(*landing.GateResult){
		detailBaseChanged:   func(g *landing.GateResult) { g.Base = "main" },
		detailLabelsMissing: func(g *landing.GateResult) { g.IssueLabels = nil },
		detailLabelsBlocked: func(g *landing.GateResult) { g.PRLabels = []string{"qa:pass", "pipeline:blocked"} },
		detailHeadMoved:     func(g *landing.GateResult) { g.Head = strings.Repeat("2", 40) },
		detailApprovalsLack: func(g *landing.GateResult) { g.Missing = []string{"security:approved"} },
		detailSnapshotBad:   func(g *landing.GateResult) { g.PR++ },
	} {
		g := gate
		change(&g)
		_, err := authorizeRoute(a, head, "stable", g)
		if !errors.Is(err, landing.ErrUnauthorized) {
			t.Fatalf("%s: accepted: %v", want, err)
		}
		if got := authorizeDetail(a, head, "stable", g); got != want || !safeDetailRE.MatchString(got) {
			t.Errorf("%s: got %q", want, got)
		}
		if gateSnapshot(g, a.PR, a.Issue, head, "stable") {
			t.Errorf("%s: the snapshot still holds", want)
		}
	}
	// The snapshot holds, so a refusal can only be the grant's own.
	if !gateSnapshot(gate, a.PR, a.Issue, head, "stable") {
		t.Fatal("the base gate should hold")
	}
	if got := authorizeDetail(a, head, "stable", gate); got != detailNotAuthorized {
		t.Fatalf("a grant refusal: %q", got)
	}
	if got := authorizeDetail(router.Action{Kind: router.Merge, PR: 13, Issue: 5}, head, "stable", landing.GateResult{Queue: "q"}); got != detailNotAuthorized {
		t.Fatalf("a queued gate: %q", got)
	}
}

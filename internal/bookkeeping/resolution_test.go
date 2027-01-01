package bookkeeping

import "testing"

// AC2 refuses a closure on everything short of proof, posts the one that is
// proven, and posts it once.
func TestAC2AResolutionIsProvenOrRefused(t *testing.T) {
	fixed := Resolution{Verdict: "ALREADY_FIXED", Issue: 7, Head: headA, Scope: []string{"parser"}, Evidence: []string{"commit abc"}}
	dup := Resolution{Verdict: "DUPLICATE", Issue: 7, Canonical: 9, Head: headA, Scope: []string{"parser"}, Evidence: []string{"commit abc"}}
	proven := Proof{Head: headA, Rows: []string{"parser: green"}, Scope: []string{"parser"}}
	duplicate := Proof{Head: headA, Rows: []string{"parser: green"}, Scope: []string{"parser"}, Distinct: true, Covers: true}

	t.Run("AC2 a model verdict alone is refused", func(t *testing.T) {
		alone := fixed
		alone.Evidence = nil
		refuse(t, "AC2 no evidence", alone, proven, RefuseUnproven)
	})

	t.Run("AC2 a partial scope is refused", func(t *testing.T) {
		partial := proven
		partial.Rows = []string{"lexer: green"}
		refuse(t, "AC2 partial match", fixed, partial, RefusePartial)
	})

	t.Run("AC2 a failing row, a blank scope and canonical zero are refused", func(t *testing.T) {
		failing := proven
		failing.Rows = []string{"parser: FAILED"}
		refuse(t, "AC2 failing row", fixed, failing, RefusePartial)
		blank := proven
		blank.Scope = []string{"   "}
		refuse(t, "AC2 blank scope", fixed, blank, RefusePartial)
		zero := dup
		zero.Canonical = 0
		refuse(t, "AC2 canonical zero", zero, duplicate, RefuseUnproven)
	})

	t.Run("AC2 stale evidence is refused", func(t *testing.T) {
		stale := proven
		stale.Head = headB
		refuse(t, "AC2 stale head", fixed, stale, RefuseStale)
	})

	t.Run("AC2 a failed read is refused", func(t *testing.T) {
		unread := proven
		unread.Unread = true
		refuse(t, "AC2 unread", fixed, unread, RefuseUnread)
	})

	t.Run("AC2 an open implementation PR is refused", func(t *testing.T) {
		open := proven
		open.OpenPRs = 1
		refuse(t, "AC2 open PR", fixed, open, RefuseOpenPR)
	})

	t.Run("AC2 an existing human hold is refused", func(t *testing.T) {
		held := proven
		held.Held = true
		refuse(t, "AC2 held", fixed, held, RefuseHeld)
	})

	t.Run("AC2 a duplicate must be distinct and covering", func(t *testing.T) {
		refuse(t, "AC2 not distinct", dup, proven, RefuseUnproven)
		self := dup
		self.Canonical = self.Issue
		refuse(t, "AC2 itself", self, duplicate, RefuseUnproven)
		refuse(t, "AC2 not covering", dup, Proof{Head: headA, Rows: []string{"parser: green"}, Scope: []string{"parser"}, Distinct: true}, RefuseUnproven)
	})

	t.Run("AC2 a proven resolution posts once", func(t *testing.T) {
		if refusal, ok := Verify(fixed, proven); ok {
			t.Errorf("AC2 a proven resolution must post, refused %q", refusal)
		}
		w := newWorld(t)
		k := w.keeper(t)
		if !k.Mark(Resolved{Verdict: "ALREADY_FIXED", Head: headA}, 7) {
			t.Fatal("AC2 the posted resolution was not recorded")
		}
		again, ok := w.keeper(t).Posted(7)
		if !ok || !again.Same(fixed) {
			t.Errorf("AC2 a repeated delivery must be recognised, got %+v ok=%v", again, ok)
		}
	})
}

func refuse(t *testing.T, what string, r Resolution, p Proof, want Refusal) {
	t.Helper()
	got, ok := Verify(r, p)
	if !ok || got != want {
		t.Errorf("%s: got %q ok=%v want %q", what, got, ok, want)
	}
}
package bookkeeping

import (
	"strings"
	"testing"
)

// #1761: a red commit whose own test files cannot run gets one developer round;
// the same fault again stops with its own reason, on a new head too, while a
// baseline correction that is still broken is a new fault with one more round.
func TestRedUnusableStopsTheRepeat1761(t *testing.T) {
	w := newWorld(t)
	w.say("pr-head", headA)
	var notes []string
	w.env.Note = func(line string) { notes = append(notes, line) }
	k := w.keeper(t)
	run := StageRun{Role: "qa", Issue: 42, PR: 57, Message: []byte("FAIL: red commit unusable"),
		QARun: []byte("AC1 green@head (red: missing)\nred-unusable red@11111111\n")}
	fail := Outcome{Verdict: "FAIL", PR: 57, Message: run.Message}
	said := Result{OK: true, Next: "fix-round stage=qa"}
	if s := k.Settle(t.Context(), run, fail, said); s.Kind != StepRound || s.Round.Head != headA {
		t.Fatalf("first: %+v", s)
	}
	w.answers["pr-head"] = []answer{{out: headB}}
	s := k.Settle(t.Context(), run, fail, said)
	if s.Line != "reason=red-unusable issue=42 pr=57" || !strings.Contains(strings.Join(notes, "\n"), "red-unusable red@11111111") {
		t.Fatalf("the repeat did not stop: %+v %q", s, notes)
	}

	w = newWorld(t)
	w.say("pr-head", headA)
	k = w.keeper(t)
	if s := k.Settle(t.Context(), run, fail, said); s.Kind != StepRound {
		t.Fatalf("first: %+v", s)
	}
	w.answers["pr-head"] = []answer{{out: headB}}
	run.QARun = []byte("red-unusable red@11111111 corrected@cccccccc\n")
	if s := k.Settle(t.Context(), run, fail, said); s.Kind != StepRound || s.Round.Head != headB {
		t.Fatalf("a broken correction is a new fault: %+v", s)
	}

	// A frozen run that errors only at the head is the developer's, as before.
	w = newWorld(t)
	w.say("pr-head", headA)
	k = w.keeper(t)
	run.QARun = []byte("AC1 red@11111111 green@head\n")
	for i := range 2 {
		if s := k.Settle(t.Context(), run, fail, said); i == 0 && s.Kind != StepRound || i == 1 && s.Line != "reason=qa-fail-unchanged-head pr=57 issue=42" {
			t.Fatalf("settle %d: %+v", i, s)
		}
	}
}

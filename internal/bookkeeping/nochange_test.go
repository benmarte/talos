package bookkeeping

import (
	"os"
	"strings"
	"testing"
)

// #1726: the one VERIFIED_NO_CHANGE line may sit among a summary.
func TestCorrectionNoChangeLine(t *testing.T) {
	const want = "VERIFIED_NO_CHANGE: pr=9 spec=abc head=deadbeef verify=PASS"
	for msg, ok := range map[string]bool{
		want:                 true,
		"  " + want + "\r\n": true,
		"Checked every criterion.\n" + want + "\nNothing to push.": true,
		"":                               false,
		"Looks fine, nothing to change.": false,
		want + "\n" + want:               false, // two lines prove nothing
		"VERIFIED_NO_CHANGE: pr=9 spec=abc head=other verify=PASS": false,
		"see " + want: false, // not a line of its own
		want + "\nVERIFIED_NO_CHANGE: pr=8 spec=abc head=deadbeef verify=PASS": false,
	} {
		if got := noChangeLine(msg, want); got != ok {
			t.Errorf("noChangeLine(%q) = %v, want %v", msg, got, ok)
		}
	}
}

// #1714: a fresh round is never resent, a keyed one may be.
func TestFreshAttemptIsNotRepeatable(t *testing.T) {
	if !repeatable("record-attempt", []string{"7", "developer", "--pr", "9"}) {
		t.Error("a replayable round write must stay repeatable")
	}
	if repeatable("record-attempt", []string{"7", "developer", "--pr", "9", "--fresh"}) {
		t.Error("a fresh round could be counted twice by a resent write")
	}
}

// #1726, integrated: Resolve accepts the one exact token in a summary at an
// unchanged head and blocks two of them.
func TestCorrectionUnchangedHeadThroughResolve(t *testing.T) {
	want := "VERIFIED_NO_CHANGE: pr=57 spec=k1 head=" + headA + " verify=PASS"
	run := StageRun{Role: "developer", Shape: "fix-round", Issue: 42, PR: 57, Head: headA, HeadBefore: headA, Fix: &SpecFix{Key: "k1"}}

	w := newWorld(t)
	w.say("pr-head", headA)
	run.Message = []byte("Checked every criterion against the code.\n" + want + "\n")
	o := w.keeper(t).Resolve(t.Context(), run)
	if o.Ended() || o.Verdict != "PR_OPENED" || o.Fix == nil || o.Fix.Head != headA || w.calls("label-pr 57 --add pipeline:blocked") != 0 {
		t.Errorf("a verified unchanged head with a summary: %+v", o)
	}

	w = newWorld(t)
	w.say("pr-head", headA)
	run.Message = []byte(want + "\n" + want + "\n")
	o = w.keeper(t).Resolve(t.Context(), run)
	if !o.Ended() && o.Verdict == "PR_OPENED" {
		t.Errorf("two tokens were accepted: %+v", o)
	}
}

// #1714 / #1745: a plain QA FAIL with the owner's reply opens one counted
// round, and a new run on the same head counts again instead of a free round.
func TestQAFailOwnerReplyCountsEachRun(t *testing.T) {
	w := newWorld(t)
	w.say("pr-head", headA)
	w.say("read-attempt", "stage= count=0 total=0")
	w.say("read-attempt", "stage=qa count=1 total=1 key=qa-"+headA)
	for run, key := range []string{"qa-" + headA, "qa-" + headA + ".2"} {
		r := &Round{Issue: 42, PR: 57, Stage: "qa", QA: true, Answered: true, Head: headA, Summary: []byte("FAIL: AC1\n")}
		if s := w.keeper(t).OpenRound(t.Context(), r); s.Kind != StepDevelop {
			t.Fatalf("run %d: %+v", run+1, s)
		}
		if n := w.calls("record-attempt 42 qa --idempotency-key " + key); n != 1 {
			t.Errorf("run %d: %d rounds counted under %s", run+1, n, key)
		}
	}
}

// #1714: a restart after an uncertain attempt write posts the same saved key:
// the adapter drops it if it landed (no double charge) and posts it if not (no
// free round). Once the round is kept the saved key is gone.
func TestFreshAttemptRestartAfterUncertainWrite(t *testing.T) {
	w := newWorld(t)
	w.say("pr-head", headA)
	w.say("read-attempt", "stage=qa count=1 total=1 key=qa-"+headA)
	w.answers["record-attempt"] = []answer{{err: &failure{code: 1, text: "timeout", unknown: true}}, {out: "stage=qa count=2 total=2\n"}}
	key := "record-attempt 42 qa --idempotency-key qa-" + headA + ".2"
	round := func() *Round {
		return &Round{Issue: 42, PR: 57, Stage: "qa", QA: true, Head: headA, Summary: []byte("FAIL: AC1\n")}
	}
	if s := w.keeper(t).OpenRound(t.Context(), round()); s.Kind == StepDevelop {
		t.Fatalf("an uncertain write dispatched the developer: %+v", s)
	}
	if s := w.keeper(t).OpenRound(t.Context(), round()); s.Kind != StepDevelop {
		t.Fatalf("restart: %+v", s)
	}
	if n, all := w.calls(key), w.calls("record-attempt"); n < 2 || n != all {
		t.Errorf("%d of %d attempt writes used the saved key: %q", n, all, w.journal)
	}
	if n := w.calls("read-attempt"); n != 1 {
		t.Errorf("the restart chose a new key: %d reads", n)
	}
	if path, ok := w.keeper(t).stateFile("talos-attempt-key", 57); !ok {
		t.Fatal("no state path")
	} else if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the saved key outlived the kept round: %v", err)
	}
}

// #1745: a criterion QA could not find is named, and the same missing result at
// an unchanged spec stops without another round.
func TestQAMissingFindingIsNamed(t *testing.T) {
	w := newWorld(t)
	w.say("pr-head", headA)
	w.say("view-issue", `{"body":"spec"}`)
	var notes []string
	w.env.Note = func(line string) { notes = append(notes, line) }
	k := w.keeper(t)
	run := StageRun{Role: "qa", Issue: 42, PR: 57, Message: []byte("FAIL: AC3"), QARun: []byte("AC3 FAIL head=missing\n")}
	fail := Outcome{Verdict: "FAIL", PR: 57, Message: run.Message}
	said := Result{OK: true, Next: "fix-round stage=qa"}
	if s := k.Settle(t.Context(), run, fail, said); s.Kind != StepRound {
		t.Fatalf("first missing result: %+v", s)
	}
	s := k.Settle(t.Context(), run, fail, said)
	if s.Line != "reason=spec-unusable issue=42 pr=57" || !strings.Contains(strings.Join(notes, "\n"), "AC3 FAIL head=missing") {
		t.Errorf("the missing criterion was not named: %+v %q", s, notes)
	}
}

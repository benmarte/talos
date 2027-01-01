package bookkeeping

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A developer that stops on its pull request holds that PR on an owner
// question until a developer round from a trusted reply has run (#1766).

const blockedSecret = "BLOCKED: choose A or B\nstderr: token=ghp_0123456789abcdefghijklmnopqrstuvwxyzAB\n"

func developerBlocked(pr int) (StageRun, Outcome, Result) {
	run := StageRun{Role: "developer", Shape: "fix-round", Issue: 42, PR: pr, Head: headA, HeadBefore: headA, Message: []byte(blockedSecret)}
	return run, Outcome{Verdict: "BLOCKED", PR: pr, Message: run.Message}, Result{OK: true, Next: "stop"}
}

// authored is a thread whose comments carry their own authors.
func authored(t *testing.T, pairs ...string) string {
	t.Helper()
	type author struct {
		Login string `json:"login"`
	}
	type entry struct {
		Author author `json:"author"`
		Body   string `json:"body"`
	}
	doc := struct {
		Comments []entry `json:"comments"`
	}{Comments: []entry{}}
	for i := 0; i+1 < len(pairs); i += 2 {
		doc.Comments = append(doc.Comments, entry{author{pairs[i]}, pairs[i+1]})
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func question57() string { return developerQuestionText(57, 42) + "\n" + markerNeedsOwner }

func ownerFile(t *testing.T, w *world) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(w.env.StateDir, ownerOwed+".42"))
	if err != nil {
		return ""
	}
	return string(raw)
}

func TestDeveloperStopOnItsPRAsksTheOwner(t *testing.T) {
	w := newWorld(t)
	w.commentsOn()
	run, o, r := developerBlocked(57)
	s := w.keeper(t).Settle(context.Background(), run, o, r)
	same(t, "the stop line is unchanged", s.Line, "reason=stage-blocked role=developer")
	same(t, "asked once", w.calls("mark-needs-owner 57 --body-file -"), 1)
	same(t, "PR blocked", w.calls("label-pr 57 --add pipeline:blocked"), 1)
	body := w.bodies["mark-needs-owner 57 --body-file -"]
	if !strings.HasPrefix(body, "Design decision needed: developer blocked PR #57.") {
		t.Errorf("question %q", body)
	}
	for _, leak := range []string{"ghp_", "token=", "stderr", "choose A or B"} {
		if strings.Contains(body, leak) {
			t.Errorf("the question copies the developer's words (%s): %q", leak, body)
		}
	}
	same(t, "held", ownerFile(t, w), "asked\n57\n")
}

func TestDeveloperQuestionSurvivesAnUnblock(t *testing.T) {
	for _, tc := range []struct{ name, thread string }{
		{"no reply", authored(t, "bot", question57())},
		{"a plain comment before the question", authored(t, "bot", "Owner decision (2026-12-29): do both fixes, add tests", "bot", question57())},
		{"an untrusted reply", authored(t, "bot", question57(), "mallory", "Do A")},
		{"a marker comment below it", authored(t, "bot", question57(), "bot", "spend: 3\n<!-- talos:spend -->")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.commentsOn()
			if !w.keeper(t).owe(42, ownerState{"asked", 57}) {
				t.Fatal("state")
			}
			w.say("read-comments", tc.thread)
			// A new run: the labels were taken off, nothing else changed.
			s, held := w.keeper(t).OwnerHold(context.Background(), 57, 42)
			same(t, "held", held, HoldQuestion)
			same(t, "waits", s.Kind, StepNext)
			same(t, "label put back", w.calls("mark-needs-owner 57 --body-file -"), 1)
			same(t, "no round", w.calls("record-attempt"), 0)
			same(t, "still held", ownerFile(t, w), "asked\n57\n")
		})
	}
}

func TestTrustedReplyStartsTheDeveloperAndOnlyItsResultEndsTheHold(t *testing.T) {
	w := newWorld(t)
	w.commentsOn()
	w.say("pr-head", headA)
	w.say("pr-head", headA)
	w.say("pr-head", headA)
	if !w.keeper(t).owe(42, ownerState{"asked", 57}) {
		t.Fatal("state")
	}
	reply := "Do both fixes and add tests for each."
	w.say("read-comments", authored(t, "bot", question57(), "bot", reply))
	k := w.keeper(t)
	s, held := k.OwnerHold(context.Background(), 57, 42)
	if held != HoldQuestion || s.Kind != StepRound || s.Round.Stage != "developer" || !s.Round.Answered || !strings.Contains(string(s.Round.Summary), reply) {
		t.Fatalf("no developer round from the reply: %q %+v", held, s)
	}
	w.say("read-comments", authored(t, "bot", question57(), "bot", reply))
	if open := k.OpenRound(context.Background(), s.Round); open.Kind != StepDevelop {
		t.Fatalf("the round did not open: %+v", open)
	}
	same(t, "counted", w.calls("record-attempt 42 developer"), 1)
	same(t, "question label off", w.calls("label-pr 57 --remove pipeline:needs-owner"), 1)
	same(t, "taken, not gone", ownerFile(t, w), "taken\n57\n")

	// The dispatch never happened (the run died): a resumed run carries the
	// kept round on and never goes past it, whatever approvals the head has.
	again, held := w.keeper(t).OwnerHold(context.Background(), 57, 42)
	if held != HoldQuestion || again.Kind != StepRound || again.Round.Stage != "developer" || !again.Round.Resumed {
		t.Fatalf("resume lost the decision: %q %+v", held, again)
	}
	same(t, "still taken", ownerFile(t, w), "taken\n57\n")

	run := StageRun{Role: "developer", Shape: "fix-round", Issue: 42, PR: 57, Head: headB, HeadBefore: headA}
	w.keeper(t).Settle(context.Background(), run, Outcome{Verdict: "PR_OPENED", PR: 57}, Result{OK: true, Next: "continue"})
	same(t, "done", ownerFile(t, w), "")
	if _, held := w.keeper(t).OwnerHold(context.Background(), 57, 42); held != "" {
		t.Errorf("held after the round: %q", held)
	}
}

func TestNoHoldLostOnFailure(t *testing.T) {
	reply := authored(t, "bot", question57(), "bot", "Do A.")
	t.Run("recording the round", func(t *testing.T) {
		w := newWorld(t)
		w.commentsOn()
		w.say("pr-head", headA)
		w.keeper(t).owe(42, ownerState{"asked", 57})
		w.say("read-comments", reply)
		k := w.keeper(t)
		s, _ := k.OwnerHold(context.Background(), 57, 42)
		w.refuse("record-attempt", 1, "record-attempt: write failed")
		if open := k.OpenRound(context.Background(), s.Round); open.Kind == StepDevelop {
			t.Fatalf("a round that was not counted opened: %+v", open)
		}
		same(t, "labels stay", w.calls("label-pr 57 --remove"), 0)
		same(t, "still asked", ownerFile(t, w), "asked\n57\n")
	})
	t.Run("the trust check", func(t *testing.T) {
		w := newWorld(t)
		w.commentsOn()
		w.answers["current-user"] = nil
		w.refuse("current-user", 2, "current-user: unavailable")
		w.keeper(t).owe(42, ownerState{"asked", 57})
		w.say("read-comments", reply)
		s, held := w.keeper(t).OwnerHold(context.Background(), 57, 42)
		if held != HoldQuestion || s.Kind != StepStop || !strings.Contains(s.Line, "trust-unverified") {
			t.Fatalf("%q %+v", held, s)
		}
		same(t, "still asked", ownerFile(t, w), "asked\n57\n")
	})
	t.Run("an unverifiable author", func(t *testing.T) {
		for name, setup := range map[string]func(w *world){
			"authors unchecked": func(w *world) { w.cfg["markers.verify_authors"] = "false" },
			"no identity":       func(w *world) { w.answers["current-user"] = nil; w.refuse("current-user", 1, "") },
		} {
			w := newWorld(t)
			w.commentsOn()
			setup(w)
			w.keeper(t).owe(42, ownerState{"asked", 57})
			w.say("read-comments", reply)
			s, held := w.keeper(t).OwnerHold(context.Background(), 57, 42)
			if held != HoldQuestion || s.Kind != StepNext || w.calls("record-attempt") != 0 {
				t.Errorf("%s: an unverified reply must hold, not answer or stop: %q %+v", name, held, s)
			}
			w.say("read-comments", reply)
			if routed, _ := w.keeper(t).ParkedRound(context.Background(), 57, 42, true, true); routed.Kind != StepStop || !strings.Contains(routed.Line, "trust-unverified") {
				t.Errorf("%s: the routed answer took an unverified reply: %+v", name, routed)
			}
		}
	})
	t.Run("comments unreadable", func(t *testing.T) {
		w := newWorld(t)
		w.commentsOn()
		w.keeper(t).owe(42, ownerState{"asked", 57})
		w.refuse("read-comments", 1, "read-comments: failed")
		s, held := w.keeper(t).OwnerHold(context.Background(), 57, 42)
		if held != HoldQuestion || s.Kind != StepStop {
			t.Fatalf("%q %+v", held, s)
		}
	})
	t.Run("the state file", func(t *testing.T) {
		w := newWorld(t)
		w.commentsOn()
		if err := os.WriteFile(filepath.Join(w.env.StateDir, ownerOwed+".42"), []byte("maybe\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		s, held := w.keeper(t).OwnerHold(context.Background(), 57, 42)
		if held != HoldQuestion || s.Kind != StepStop || !strings.Contains(s.Line, "owner-question-state") {
			t.Fatalf("%q %+v", held, s)
		}
	})
}

func TestQuestionThatFailedToPostIsAskedNextRun(t *testing.T) {
	w := newWorld(t)
	w.commentsOn()
	w.refuse("mark-needs-owner", 1, "mark-needs-owner: could not post")
	run, o, r := developerBlocked(57)
	w.keeper(t).Settle(context.Background(), run, o, r)
	same(t, "owed", ownerFile(t, w), "owed\n57\n")
	w.answers["mark-needs-owner"] = nil // the provider is back
	s, held := w.keeper(t).OwnerHold(context.Background(), 57, 42)
	same(t, "held", held, HoldQuestion)
	same(t, "waits", s.Kind, StepNext)
	same(t, "asked again", w.calls("mark-needs-owner 57 --body-file -"), 2)
	same(t, "asked", ownerFile(t, w), "asked\n57\n")
}

func TestCommentsOffHoldsAndRecovers(t *testing.T) {
	w := newWorld(t)
	run, o, r := developerBlocked(57)
	s := w.keeper(t).Settle(context.Background(), run, o, r)
	same(t, "line", s.Line, "reason=stage-blocked role=developer")
	same(t, "nothing asked", w.calls("mark-needs-owner"), 0)
	same(t, "PR blocked", w.calls("label-pr 57 --add pipeline:blocked"), 1)
	same(t, "owed", ownerFile(t, w), "owed\n57\n")
	w.journal = nil
	if _, held := w.keeper(t).OwnerHold(context.Background(), 57, 42); held != HoldCommentsOff {
		t.Fatalf("held %q", held)
	}
	same(t, "no provider call", w.journal, []string(nil))
	w.commentsOn()
	if _, held := w.keeper(t).OwnerHold(context.Background(), 57, 42); held != HoldQuestion {
		t.Fatalf("held %q", held)
	}
	same(t, "asked once comments are on", w.calls("mark-needs-owner 57 --body-file -"), 1)
}

func TestFirstDeveloperStopFindsItsPR(t *testing.T) {
	t.Run("no pull request", func(t *testing.T) {
		w := newWorld(t)
		w.commentsOn()
		w.say("find-pr", "")
		run, o, r := developerBlocked(0)
		run.Shape = ""
		s := w.keeper(t).Settle(context.Background(), run, o, r)
		same(t, "line", s.Line, "reason=stage-blocked role=developer")
		same(t, "nothing asked", w.calls("mark-needs-owner"), 0)
		same(t, "no hold", ownerFile(t, w), "")
	})
	t.Run("opened in the same stage", func(t *testing.T) {
		w := newWorld(t)
		w.commentsOn()
		w.say("find-pr", "{\"number\":5}\n{\"number\":9}")
		run, o, r := developerBlocked(0)
		run.Shape, run.OpenBefore, run.OpenKnown = "", []int{5}, true
		w.keeper(t).Settle(context.Background(), run, o, r)
		same(t, "asked on the new PR", w.calls("mark-needs-owner 9 --body-file -"), 1)
		same(t, "held", ownerFile(t, w), "asked\n9\n")
	})
	t.Run("an unreadable list holds the issue", func(t *testing.T) {
		w := newWorld(t)
		w.commentsOn()
		w.refuse("find-pr", 1, "find-pr: failed")
		run, o, r := developerBlocked(0)
		run.Shape = ""
		w.keeper(t).Settle(context.Background(), run, o, r)
		same(t, "owed, no PR yet", ownerFile(t, w), "owed\n0\n")
		w.say("read-comments", authored(t))
		if _, held := w.keeper(t).OwnerHold(context.Background(), 9, 42); held != HoldQuestion {
			t.Fatalf("held %q", held)
		}
		same(t, "asked on the PR it reaches", w.calls("mark-needs-owner 9 --body-file -"), 1)
		same(t, "held", ownerFile(t, w), "asked\n9\n")
	})
}

func TestStopsThatAreNoDecisionAskNothing(t *testing.T) {
	w := newWorld(t)
	w.commentsOn()
	run, o, r := developerBlocked(57)
	run.Message = []byte("BLOCKED: spec: AC2 contradicts AC1")
	o.Message = run.Message
	w.keeper(t).Settle(context.Background(), run, o, r)
	same(t, "spec", w.calls("mark-needs-owner"), 0)
	same(t, "no hold", ownerFile(t, w), "")

	qa := StageRun{Role: "qa", Issue: 42, PR: 57, Message: []byte("BLOCKED: no shell")}
	w.keeper(t).Settle(context.Background(), qa, Outcome{Verdict: "BLOCKED", PR: 57, Message: qa.Message}, Result{OK: true, Next: "stop"})
	same(t, "another role", w.calls("mark-needs-owner"), 0)
	same(t, "no hold", ownerFile(t, w), "")
}

func TestRoutedAnswerToADeveloperQuestion(t *testing.T) {
	w := newWorld(t)
	w.commentsOn()
	w.say("read-comments", authored(t, "bot", question57(), "bot", "Take option B."))
	s, ok := w.keeper(t).ParkedRound(context.Background(), 57, 42, true, true)
	if !ok || s.Kind != StepRound || s.Round.Stage != "developer" || !s.Round.Answered || !strings.Contains(string(s.Round.Summary), "Take option B.") {
		t.Fatalf("%+v %v", s, ok)
	}
}

// A block from before #1766 has no hold: the operator posts the question by
// hand, and the routed answer runs the developer and keeps the hold until its
// result is accepted.
func TestHandPostedQuestionForAnOlderBlock(t *testing.T) {
	w := newWorld(t)
	w.commentsOn()
	w.say("pr-head", headA)
	hand := "Design decision needed: developer blocked PR #57. Owner question for the earlier stop.\n\n" + markerNeedsOwner
	w.say("read-comments", authored(t, "bot", hand, "bot", "Do both fixes."))
	k := w.keeper(t)
	s, ok := k.ParkedRound(context.Background(), 57, 42, true, true)
	if !ok || s.Kind != StepRound || s.Round.Stage != "developer" || !s.Round.Answered {
		t.Fatalf("%+v %v", s, ok)
	}
	w.say("read-comments", authored(t, "bot", hand, "bot", "Do both fixes."))
	if open := k.OpenRound(context.Background(), s.Round); open.Kind != StepDevelop {
		t.Fatalf("%+v", open)
	}
	same(t, "held while the round runs", ownerFile(t, w), "taken\n57\n")
}

func TestDecisionRoundThatStopsKeepsTheHold(t *testing.T) {
	for _, msg := range []string{"BLOCKED: environment: no network", "BLOCKED: spec: AC2 is unclear"} {
		w := newWorld(t)
		w.commentsOn()
		w.keeper(t).owe(42, ownerState{"taken", 57})
		run := StageRun{Role: "developer", Shape: "fix-round", Issue: 42, PR: 57, Head: headA, HeadBefore: headA, EnvRetried: true, Message: []byte(msg)}
		w.keeper(t).Settle(context.Background(), run, Outcome{Verdict: "BLOCKED", PR: 57, Message: run.Message}, Result{OK: true, Next: "stop"})
		same(t, msg, ownerFile(t, w), "taken\n57\n")
		w.say("read-comments", authored(t, "bot", question57(), "bot", "Do A."))
		s, held := w.keeper(t).OwnerHold(context.Background(), 57, 42)
		if held != HoldQuestion || s.Kind != StepRound || s.Round.Stage != "developer" {
			t.Errorf("%s: the decision was dropped: %q %+v", msg, held, s)
		}
	}
}

func TestAHoldStaysOnItsOwnPR(t *testing.T) {
	w := newWorld(t)
	w.commentsOn()
	w.keeper(t).owe(42, ownerState{"asked", 10})
	if _, held := w.keeper(t).OwnerHold(context.Background(), 11, 42); held != "" {
		t.Errorf("a later PR of the issue was held: %q", held)
	}
	same(t, "nothing asked on it", w.calls("mark-needs-owner"), 0)
	same(t, "the hold on #10 stays", ownerFile(t, w), "asked\n10\n")

	w = newWorld(t)
	w.keeper(t).owe(42, ownerState{"owed", 0})
	run := StageRun{Role: "developer", Issue: 42, Message: []byte("PR_OPENED: pr=11")}
	w.keeper(t).Settle(context.Background(), run, Outcome{Verdict: "PR_OPENED", PR: 11, Message: run.Message}, Result{OK: true, Next: "continue"})
	same(t, "a finished first developer ends a hold with no PR", ownerFile(t, w), "")
}

// AC5 diagnoses with what it is permitted to spend, then asks one question, and
// never lifts a hold that belongs to the owner.
func TestAC5BeforeAskingItSpendsAndNeverLifts(t *testing.T) {
	t.Run("AC5 a permitted fallback diagnoses before the question", func(t *testing.T) {
		permitted := Fallback{Available: true, Model: "opus", WithinBudget: true}
		if !permitted.Diagnose() {
			t.Error("AC5 a configured fallback inside the policy must be spent on the diagnosis")
		}
		for _, refused := range []Fallback{
			{},
			{Available: true, Model: "opus"},
			{Model: "opus", WithinBudget: true},
		} {
			if refused.Diagnose() {
				t.Errorf("AC5 no fallback may stand in for a missing one: %+v", refused)
			}
		}
	})

	t.Run("AC5 one concrete question, never a cap raised", func(t *testing.T) {
		body := Escalation{
			Question: "QA timed out three times on PR #57. Re-run QA, or fix the test?",
			Evidence: []string{"verify-timeout at 600s, attempt 3 of 3"},
			Options:  []string{"Re-run QA", "Fix the test"},
			Advice:   "Fix the test",
		}.Body()
		for _, want := range []string{"QA timed out", "attempt 3 of 3", "1. Re-run QA", "Recommendation: Fix the test"} {
			if !strings.Contains(body, want) {
				t.Errorf("AC5 the question is missing %q:\n%s", want, body)
			}
		}
		if strings.Contains(body, blockedSecret) {
			t.Error("AC5 the question must not carry a secret")
		}
	})

	t.Run("AC5 a protected hold survives a restart and a repeat", func(t *testing.T) {
		w := newWorld(t)
		k := w.keeper(t)
		for _, reason := range protectedReasons {
			k.Keep(Record{Kind: DispHold, Reason: reason, Next: "wait for the owner"}, 42)
			for _, later := range []Disposition{DispRetry, DispFix, DispResolved, DispEscalate} {
				if k.Keep(Record{Kind: later, Reason: "provider-quota", Next: "wait"}, 42) {
					t.Errorf("AC5 %q was lifted by %q", reason, later)
				}
			}
			held, ok := w.keeper(t).Disposition(42)
			if !ok || !Protected(held) || held.Reason != reason {
				t.Errorf("AC5 %q did not survive a restart: %+v ok=%v", reason, held, ok)
			}
			if k.Keep(Record{Kind: DispRetry, Reason: reason, Next: "wait"}, 42) {
				t.Errorf("AC5 a retry spoofing the protected reason %q lifted the hold", reason)
			}
			if got := Classify("qa", reason, &Evidence{Verdict: "FAIL", Head: headA}); got != DispHold {
				t.Errorf("AC5 reason %q must classify as a hold, got %q", reason, got)
			}
		}
	})

	t.Run("AC5 an unreadable hold is never overwritten", func(t *testing.T) {
		w := newWorld(t)
		k := w.keeper(t)
		path, _ := k.stateFile(dispositionFile, 43)
		if err := os.WriteFile(path, []byte("{corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}
		if k.Keep(Record{Kind: DispRetry, Reason: "provider-quota", Next: "wait"}, 43) {
			t.Error("AC5 a corrupt record must fail closed")
		}
	})
}

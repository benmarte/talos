package bookkeeping

import (
	"context"
	"strings"
	"testing"
)

func TestDeveloperQuestionOwnerRetryQA(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		reply string
		held  bool
	}{
		{"re-run QA", true},
		{"\n**Rerun QA**: cleanup is fixed", false},
	} {
		t.Run(tc.reply, func(t *testing.T) {
			w := newWorld(t)
			w.commentsOn()
			w.say("pr-head", headA)
			w.say("record-attempt", "stage=qa count=1 total=1")
			w.say("read-comments", authored(t,
				"bot", "**Agent:** reviewer (talos)\n**Review:** APPROVED\n<!-- talos:approval sha="+headA+" role=reviewer -->",
				"bot", "**Agent:** security (talos)\n**Security:** APPROVED\n<!-- talos:approval sha="+headA+" role=security -->",
				"bot", "**Agent:** qa (talos)\n**QA:** PASS\n<!-- talos:approval sha="+headA+" role=qa -->",
				"bot", question57(), "bot", tc.reply))
			k := w.keeper(t)
			var s Step
			if tc.held {
				if !k.owe(42, ownerState{"asked", 57}) {
					t.Fatal("state")
				}
				var held string
				s, held = k.OwnerHold(ctx, 57, 42)
				same(t, "held until retry starts", held, HoldQuestion)
				same(t, "durable hold", ownerFile(t, w), "asked\n57\n")
			} else {
				var ok bool
				s, ok = k.ParkedRound(ctx, 57, 42, true, true)
				if !ok {
					t.Fatal("hand-posted question ignored")
				}
			}
			if s.Kind != StepRetryQA || s.Round == nil || !s.Round.Leased || s.Round.Head != headA {
				t.Fatalf("expected fresh QA at the leased head: %+v", s)
			}
			same(t, "no early unblock", w.calls("label-pr"), 0)
			if start := k.StartRetryQA(ctx, s.Round); start.Kind != StepNext {
				t.Fatalf("start: %+v", start)
			}
			same(t, "old pass invalidated", w.calls("label-pr 57 --remove qa:pass"), 1)
			// A provider wait after admission leaves the question armed. The
			// next lease must reauthorize this retry without a second charge.
			k = w.keeper(t)
			if pending, err := k.PendingRetryQA(42, 57, headA); err == nil || pending != nil {
				t.Fatalf("ordinary QA bypassed owner authorization: %+v %v", pending, err)
			}
			s, _ = k.OwnerHold(ctx, 57, 42)
			if s.Kind != StepRetryQA || s.Round.RetrySource != "owner" {
				t.Fatalf("wait lost owner retry: %+v", s)
			}
			if start := k.StartRetryQA(ctx, s.Round); start.Kind != StepNext {
				t.Fatalf("resume: %+v", start)
			}
			same(t, "only one charge", w.calls("record-attempt 42 qa"), 1)
			if err := k.DispatchRetryQA(ctx, s.Round); err != nil {
				t.Fatal(err)
			}
			same(t, "no approval", w.calls("label-pr 57 --add qa:pass"), 0)
			same(t, "no developer attempt", w.calls("record-attempt 42 developer"), 0)
			if held, err := QuestionHold(w.env.StateDir, 57, 42); err != nil || held != HoldQuestion {
				t.Fatalf("old stamps must not permit merge during fresh QA: %q %v", held, err)
			}
			run := StageRun{Role: "qa", Issue: 42, PR: 57, Head: headA, OwnerRetry: s.Round.RetrySource == "owner"}
			w.say("view-pr", `{"labels":[{"name":"qa:pass"}]}`)
			if r := k.Record(ctx, run, Outcome{PR: 57, Verdict: "PASS", Message: []byte("PASS: verified again")}); !r.OK {
				t.Fatalf("fresh verdict: %+v", r)
			}
			same(t, "owner label removed", w.calls("label-pr 57 --remove pipeline:needs-owner"), 1)
			same(t, "fresh QA released hold", ownerFile(t, w), "")
			again, ok := w.keeper(t).ParkedRound(ctx, 57, 42, true, true)
			if !ok || again.Kind != StepStop || !strings.Contains(again.Line, "qa-environment-retry-exhausted") {
				t.Fatalf("same-head replay: %+v", again)
			}
		})
	}
}

func TestDeveloperQuestionRetryQARequiresExplicitTrustedReply(t *testing.T) {
	for _, tc := range []struct {
		name, thread string
		want         Kind
	}{
		{"untrusted", authored(t, "bot", question57(), "mallory", "re-run QA"), StepNext},
		{"bare", authored(t, "bot", question57(), "bot", "rerun"), StepRound},
		{"prose", authored(t, "bot", question57(), "bot", "Do not rerun QA"), StepRound},
		{"partial", authored(t, "bot", question57(), "bot", "rerun QABot"), StepRound},
		{"superseded", authored(t, "bot", question57(), "bot", "rerun QA", "bot", "Fix the test"), StepRound},
		{"review hold", authored(t, "bot", "**Agent:** reviewer (talos)\n**Review:** CHANGES\nFix this.", "bot", question57(), "bot", "rerun QA"), StepStop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.commentsOn()
			w.say("pr-head", headA)
			w.say("read-comments", tc.thread)
			k := w.keeper(t)
			if !k.owe(42, ownerState{"asked", 57}) {
				t.Fatal("state")
			}
			s, held := k.OwnerHold(context.Background(), 57, 42)
			if held != HoldQuestion || s.Kind != tc.want || s.Kind == StepRound && s.Round.Stage != "developer" {
				t.Fatalf("hold %q: %+v", held, s)
			}
			same(t, "still held", ownerFile(t, w), "asked\n57\n")
			same(t, "no unblock", w.calls("label-pr 57 --remove"), 0)
		})
	}
}

func TestDeveloperQuestionRetryQAFailureCannotRevivePass(t *testing.T) {
	w := newWorld(t)
	w.commentsOn()
	w.say("pr-head", headA)
	w.say("read-comments", authored(t, "bot", "**Agent:** qa (talos)\n**QA:** PASS\n<!-- talos:approval sha="+headA+" role=qa -->",
		"bot", question57(), "bot", "re-run QA"))
	k := w.keeper(t)
	if !k.owe(42, ownerState{"asked", 57}) {
		t.Fatal("state")
	}
	run := StageRun{Role: "qa", Issue: 42, PR: 57, Head: headA, OwnerRetry: true}
	k.Record(context.Background(), run, Outcome{PR: 57, Verdict: "FAIL", Message: []byte("FAIL: test failed")})
	same(t, "old pass remains recoverable, so keep hold", ownerFile(t, w), "asked\n57\n")
	same(t, "owner label retained", w.calls("label-pr 57 --remove pipeline:needs-owner"), 0)
}

func TestDeveloperQuestionRetryQAFailedTransitionKeepsHold(t *testing.T) {
	ctx := context.Background()
	for _, label := range []string{"qa:pass", "pipeline:needs-owner"} {
		t.Run(label, func(t *testing.T) {
			w := newWorld(t)
			w.commentsOn()
			w.say("pr-head", headA)
			w.say("read-comments", authored(t, "bot", question57(), "bot", "rerun QA"))
			w.say("record-attempt", "stage=qa count=1 total=1")
			w.refuse("label-pr 57 --remove "+label, 1, "write refused")
			k := w.keeper(t)
			if !k.owe(42, ownerState{"asked", 57}) {
				t.Fatal("state")
			}
			s, _ := k.OwnerHold(ctx, 57, 42)
			if s.Kind != StepRetryQA {
				t.Fatalf("retry not planned: %+v", s)
			}
			start := k.StartRetryQA(ctx, s.Round)
			if label == "qa:pass" {
				same(t, "failed invalidation stops", start.Kind, StepStop)
			} else {
				same(t, "started", start.Kind, StepNext)
				if err := k.DispatchRetryQA(ctx, s.Round); err != nil {
					t.Fatal(err)
				}
				run := StageRun{Role: "qa", Issue: 42, PR: 57, Head: headA, OwnerRetry: s.Round.RetrySource == "owner"}
				w.say("view-pr", `{"labels":[{"name":"qa:pass"}]}`)
				k.Record(ctx, run, Outcome{PR: 57, Verdict: "PASS", Message: []byte("PASS: verified again")})
				same(t, "attempted owner cleanup", w.calls("label-pr 57 --remove pipeline:needs-owner"), 1)
			}
			same(t, "durable hold", ownerFile(t, w), "asked\n57\n")
		})
	}
}

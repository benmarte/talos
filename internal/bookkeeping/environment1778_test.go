package bookkeeping

import (
	"context"
	"strings"
	"testing"
)

const envFailure1778 = "FAIL: environment: Docker network still in use\nAC1 PASS\n"

func postedEnvironment1778(head string) string {
	return "**Agent:** qa (talos)\n\n**QA:** FAIL — cleanup\n\n" + envFailure1778 +
		"\n<!-- talos:blocked-by=qa -->\n\n<!-- talos:qa-verdict sha=" + head + " digest=" + strings.Repeat("b", 64) + " -->"
}

func TestEnvironmentRetryRecordedOncePerHead1778(t *testing.T) {
	ctx := t.Context()
	w := newWorld(t)
	w.commentsOn()
	w.say("pr-head", headA)
	w.say("read-comments", thread(t, "<!-- talos:approval sha="+headA+" role=qa -->", postedEnvironment1778(headA)))
	w.say("read-attempt", "stage= count=0 total=0")
	w.say("record-attempt", "stage=qa count=1 total=1")
	w.env.Identity = func(context.Context, int, string) (string, error) { return "ctx", nil }
	w.env.Stamp = func(context.Context, string, int) (StageStart, error) {
		return StageStart{Head: headA, Dispatch: "d1"}, nil
	}
	w.env.Effect = func(context.Context, Effect) error { return nil }
	k := w.keeper(t)
	run := StageRun{Issue: 42, PR: 57, Role: "qa", Head: headA, Draft: true,
		Dispatch: &Dispatch{ID: "d1", Head: headA, Context: "ctx"},
		Message:  []byte(`{"version":1,"role":"qa","dispatch":"d1","head":"` + headA + `","verdict":"FAIL","summary":"environment: Docker network still in use","evidence":["AC1 PASS"]}`)}
	o := k.Resolve(ctx, run)
	if o.Ended() || o.Verdict != "FAIL" || o.Effect != "qa-failure" {
		t.Fatalf("not a recorded failure: %+v", o)
	}
	s := k.Settle(ctx, run, o, k.Record(ctx, run, o))
	if s.Kind != StepRetryQA || s.Round.Head != headA || s.Round.RetrySource != "qa" {
		t.Fatalf("expected fresh QA: %+v", s)
	}
	if start := k.StartRetryQA(ctx, s.Round); start.Kind != StepNext || !strings.Contains(start.Output, "reason=qa-environment-retry") || !strings.Contains(start.Output, "count=1 max=1 source=qa") {
		t.Fatalf("start: %+v; %q", start, w.journal)
	}
	for prefix, n := range map[string]int{
		"post-verdict 57 qa": 1, "post-approval": 0, "draft-pr": 0, "comment-pr": 0,
		"record-attempt 42 qa": 1, "record-attempt 42 developer": 0,
		"label-pr 57 --remove qa:pass": 1, "label-pr 57 --remove pipeline:blocked": 1,
		"label-issue 42 --remove pipeline:blocked": 1,
	} {
		same(t, prefix, w.calls(prefix), n)
	}
	if err := k.DispatchRetryQA(ctx, s.Round); err != nil {
		t.Fatal(err)
	}
	// A restart cannot grant another retry, even with no earlier in-memory QA.
	k = w.keeper(t)
	s = k.Settle(ctx, run, o, Result{OK: true, Next: "fix-round stage=qa"})
	if s.Kind != StepStop || !strings.Contains(s.Line, "reason=qa-environment-retry-exhausted") || !strings.Contains(s.Line, "count=1 max=1") || w.calls("record-attempt") != 1 {
		t.Fatalf("second failure: %+v; %q", s, w.journal)
	}
	w.answers["pr-head"] = []answer{{out: headB}}
	run.Head, run.Dispatch = headB, nil
	o.Effect, o.NonConverging = "", true
	s = k.Settle(ctx, run, o, Result{OK: true, Next: "fix-round stage=qa"})
	if s.Kind != StepRetryQA || s.Round.Head != headB {
		t.Fatalf("a new head has its own retry: %+v", s)
	}
	if start := k.StartRetryQA(ctx, s.Round); start.Kind != StepNext {
		t.Fatalf("second head: %+v", start)
	}
	if err := k.DispatchRetryQA(ctx, s.Round); err != nil {
		t.Fatal(err)
	}
	w.answers["pr-head"] = []answer{{out: headA}}
	run.Head = headA
	s = w.keeper(t).Settle(ctx, run, o, Result{OK: true, Next: "fix-round stage=qa"})
	if s.Kind != StepStop || !strings.Contains(s.Line, "qa-environment-retry-exhausted") || w.calls("record-attempt") != 2 {
		t.Fatalf("resetting B to A restored a consumed retry: %+v; %q", s, w.journal)
	}
}

func TestEnvironmentRetryAdmissionSurvivesPreflightWait1778(t *testing.T) {
	ctx := t.Context()
	w := newWorld(t)
	w.commentsOn()
	w.say("pr-head", headA)
	w.say("read-comments", thread(t, postedEnvironment1778(headA)))
	w.say("record-attempt", "stage=qa count=1 total=1")
	k := w.keeper(t)
	round := &Round{Issue: 42, PR: 57, Head: headA, RetrySource: "qa"}
	if start := k.StartRetryQA(ctx, round); start.Kind != StepNext {
		t.Fatalf("admit: %+v", start)
	}
	// No launch: provider availability or the CI wait returned to routing.
	k = w.keeper(t)
	pending, err := k.PendingRetryQA(42, 57, headA)
	if err != nil || pending == nil || pending.RetrySource != "qa" {
		t.Fatalf("pending: %+v %v", pending, err)
	}
	other := *pending
	other.RetrySource = "owner"
	if s := k.StartRetryQA(ctx, &other); s.Kind != StepStop || !strings.Contains(s.Line, "pending-mismatch") {
		t.Fatalf("different source took pending admission: %+v", s)
	}
	if _, err := k.PendingRetryQA(43, 57, headA); err == nil {
		t.Fatal("different issue took pending admission")
	}
	w.env.Budget = func(context.Context, int) (Budget, error) { return Budget{State: "exceeded"}, nil }
	if s := w.keeper(t).StartRetryQA(ctx, pending); s.Kind != StepStop || !strings.Contains(s.Line, "budget-exceeded") {
		t.Fatalf("resume skipped budget: %+v", s)
	}
	if s := k.StartRetryQA(ctx, pending); s.Kind != StepNext {
		t.Fatalf("resume: %+v", s)
	}
	if err := k.DispatchRetryQA(ctx, pending); err != nil {
		t.Fatal(err)
	}
	if s := w.keeper(t).StartRetryQA(ctx, pending); s.Kind != StepStop || !strings.Contains(s.Line, "retry-exhausted") {
		t.Fatalf("launch did not consume retry: %+v", s)
	}
	same(t, "single ledger charge", w.calls("record-attempt 42 qa"), 1)
}

func TestEnvironmentRetryRespectsQAProof1778(t *testing.T) {
	for _, tc := range []struct {
		message, report string
		red, failed     bool
	}{
		{"FAIL: assertion\n" + envFailure1778, "", false, false},
		{"FAIL: environment:  \n", "", false, false},
		{"FAIL: environment: cleanup\nAC2 FAIL head=fail", "", false, false},
		{envFailure1778, "AC1 PASS\nAC2 FAIL head=fail red=fail", false, false},
		{envFailure1778, "AC1 PASS", true, false},
		{envFailure1778, "AC1 PASS", false, true},
		{envFailure1778, "BLOCKED environment: teardown", false, false},
	} {
		w := newWorld(t)
		w.say("pr-head", headA)
		run := StageRun{Issue: 42, PR: 57, Role: "qa", Head: headA, Message: []byte(tc.message), QARun: []byte(tc.report), CIRed: tc.red, QARunFailed: tc.failed}
		k := w.keeper(t)
		o := k.Resolve(t.Context(), run)
		s := k.Settle(t.Context(), run, o, Result{OK: true, Next: "fix-round stage=qa"})
		if strings.HasPrefix(tc.report, "BLOCKED environment:") {
			if s.Kind != StepStop || !strings.HasPrefix(s.Line, "reason=environment ") {
				t.Fatalf("command block was changed: %+v", s)
			}
		} else if s.Kind != StepRound || s.Round.Stage != "qa" {
			t.Errorf("%+v bypassed ordinary failure routing: %+v", tc, s)
		}
	}
}

func TestEnvironmentRetryRefusesUnsafeAdmission1778(t *testing.T) {
	for _, mode := range []string{"head-moved", "recoverable", "limit", "write-failed"} {
		t.Run(mode, func(t *testing.T) {
			w := newWorld(t)
			w.commentsOn()
			w.say("pr-head", headA)
			if mode == "head-moved" {
				w.say("pr-head", headB)
			}
			if mode == "recoverable" {
				w.say("read-comments", thread(t, postedEnvironment1778(headA), "<!-- talos:approval sha="+headA+" role=qa -->"))
			} else {
				w.say("read-comments", thread(t))
			}
			if mode == "limit" {
				w.refuse("record-attempt", 1, "dispatches (4) >= max_total_dispatches (4)")
			}
			if mode == "write-failed" {
				w.refuse("label-pr 57 --remove qa:pass", 1, "denied")
			}
			k := w.keeper(t)
			run := StageRun{Issue: 42, PR: 57, Role: "qa", Head: headA, Message: []byte(envFailure1778)}
			o := k.Resolve(t.Context(), run)
			s := k.Settle(t.Context(), run, o, k.Record(t.Context(), run, o))
			if s.Kind != StepRetryQA {
				t.Fatalf("not planned: %+v", s)
			}
			start := k.StartRetryQA(t.Context(), s.Round)
			if start.Kind == StepNext || w.calls("label-pr 57 --remove pipeline:blocked") != 0 || w.calls("post-approval") != 0 {
				t.Fatalf("unsafe admission: %+v %q", start, w.journal)
			}
			if mode == "limit" && !strings.Contains(start.Line, "max-total-dispatches") {
				t.Fatalf("lost ceiling: %+v", start)
			}
		})
	}
}

// #1787 AC3: a QA verify that hit the harness's 600000 ms foreground cap, and a
// checkout the environment blocked, are faults of the environment and not of the
// pull request: the run ends reason=environment, no developer round starts and no
// attempt is charged against the stage.
func TestQAEnvironmentFaultsCostNoRound1787(t *testing.T) {
	for _, tc := range []struct{ name, message string }{
		{"AC3 the harness-cap verify timeout", "BLOCKED: verify: timed out after 600000 ms\nAC1 PASS\n"},
		{"AC3 a timeout with no driver qa-run keeps verify-timeout", "BLOCKED: verify: timed out after 600000 ms\n"},
		{"AC3 a timeout after QA's own qa-run keeps verify-timeout", "BLOCKED: verify: timed out after 600000 ms\n"},
		{"AC3 an environment checkout block", "BLOCKED: environment: qa-run could not check out the PR\n"},
		{"AC3 an ordinary block still ends the stage", "BLOCKED: the issue is closed\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.commentsOn()
			w.say("pr-head", headA)
			w.say("record-attempt", "stage=qa count=1 total=1")
			k := w.keeper(t)
			run := StageRun{Issue: 42, PR: 57, Role: "qa", Head: headA, Message: []byte(tc.message)}
			switch {
			case strings.Contains(tc.name, "own qa-run"):
				run.QARun = []byte("AC1 PASS\n") // QA's qa-run filled it; the driver made none
			case !strings.Contains(tc.name, "no driver"):
				run.QARun, run.QARunDriver = []byte("AC1 PASS\n"), true
			}
			o := k.Resolve(t.Context(), run)
			if o.Verdict != "BLOCKED" {
				t.Fatalf("not blocked: %+v; %q", o, w.journal)
			}
			s := k.Settle(t.Context(), run, o, Result{OK: true, Next: "stop"})
			if s.Kind != StepStop {
				t.Fatalf("a round started: %+v; %q", s, w.journal)
			}
			if w.calls("record-attempt") != 0 {
				t.Fatalf("an attempt was charged: %q", w.journal)
			}
			if strings.HasPrefix(tc.message, "BLOCKED: the issue") {
				if !strings.Contains(s.Line, "reason=stage-blocked role=qa") {
					t.Fatalf("an ordinary block lost its reason: %q", s.Line)
				}
				return
			}
			if strings.Contains(tc.name, "no driver") || strings.Contains(tc.name, "own qa-run") {
				if !strings.Contains(s.Line, "reason=verify-timeout role=qa") {
					t.Fatalf("lost verify-timeout: %q", s.Line)
				}
				return
			}
			if !strings.Contains(s.Line, "reason=environment") {
				t.Fatalf("not an environment stop: %q", s.Line)
			}
			if strings.Contains(s.Line, "reason=verify-timeout") {
				t.Fatalf("the timeout kept its own reason: %q", s.Line)
			}
		})
	}
}

func TestDeveloperEnvironmentFixRequiresTrustedCurrentQAAndGreenCI1778(t *testing.T) {
	for _, mode := range []string{"green", "legacy", "short", "stale", "review", "superseded", "untrusted", "pending", "other-round", "question"} {
		t.Run(mode, func(t *testing.T) {
			w := newWorld(t)
			w.commentsOn()
			w.say("pr-head", headA)
			run := StageRun{Issue: 42, PR: 57, Role: "developer", Shape: "fix-round", HeadBefore: headA, QAFix: true,
				Repo: "https://github.com/o/r", Message: []byte("DONE: no code change\nhttps://github.com/o/r/pull/57\nCI: green on " + headA)}
			bodies := []string{postedEnvironment1778(headA)}
			switch mode {
			case "legacy":
				run.Message = []byte("done, no code change, no push")
			case "short":
				run.Message = []byte("done, no code change")
			case "stale":
				bodies[0] = postedEnvironment1778(headB)
			case "review":
				bodies = append(bodies, "**Agent:** reviewer (talos)\n\nCHANGES: 1 defect")
			case "superseded":
				bodies = append(bodies, "<!-- talos:approval sha="+headA+" role=qa -->")
			case "untrusted":
				w.answers["current-user"] = []answer{{out: "someone-else"}}
			case "pending":
				w.refuse("pr-checks-required", 2, "pending")
			case "other-round":
				run.QAFix = false
				run.Message = []byte("DONE: no code change")
			case "question":
				run.Message = []byte("BLOCKED: need owner\nDONE: no code change")
			}
			w.say("read-comments", thread(t, bodies...))
			k := w.keeper(t)
			o := k.Resolve(t.Context(), run)
			if mode != "green" && mode != "legacy" && mode != "short" {
				if o.Verdict != "BLOCKED" || o.Retry {
					t.Fatalf("unsafe no-change answer accepted: %+v", o)
				}
				return
			}
			s := k.Settle(t.Context(), run, o, k.Record(t.Context(), run, o))
			if s.Kind != StepRetryQA || s.Round.RetrySource != "developer" || w.calls("pr-checks-required 57") != 1 || w.calls("mark-needs-owner") != 0 || w.calls("post-approval") != 0 {
				t.Fatalf("no fresh QA: %+v %q", s, w.journal)
			}
		})
	}
}

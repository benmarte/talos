package engine

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/router"
	"github.com/benmarte/talos/internal/runner"
)

func TestRunAuthorizationRejectsMismatchedRoute(t *testing.T) {
	a := router.Action{Kind: router.Merge, PR: 13, Issue: 5}
	head := strings.Repeat("1", 40)
	gate := landing.GateResult{PR: 13, Issue: 5, Verdict: landing.VerdictMerge, Base: "stable", Head: head,
		PRLabels: []string{"qa:pass"}, IssueLabels: []string{}, CIRuns: "7"}
	for name, change := range map[string]func(*landing.GateResult){
		"different issue":    func(g *landing.GateResult) { g.Issue++ },
		"different PR":       func(g *landing.GateResult) { g.PR++ },
		"redirected base":    func(g *landing.GateResult) { g.Base = "main" },
		"superseded head":    func(g *landing.GateResult) { g.Head = strings.Repeat("2", 40) },
		"issue labels lost":  func(g *landing.GateResult) { g.IssueLabels = nil },
		"PR labels lost":     func(g *landing.GateResult) { g.PRLabels = nil },
		"labels block":       func(g *landing.GateResult) { g.IssueLabels = []string{"pipeline:blocked"} },
		"missing approval":   func(g *landing.GateResult) { g.Missing = []string{"security:approved"} },
		"stale approval":     func(g *landing.GateResult) { g.Stale = []string{"qa"} },
		"human handoff":      func(g *landing.GateResult) { g.Verdict = landing.VerdictHandoff },
		"queued on provider": func(g *landing.GateResult) { g.Queue = "provider" },
	} {
		t.Run(name, func(t *testing.T) {
			g := gate
			change(&g)
			if _, err := authorizeRoute(a, head, "stable", g); !errors.Is(err, landing.ErrUnauthorized) {
				t.Fatalf("accepted %s: %v", name, err)
			}
		})
	}
	auth, err := authorizeRoute(a, head, "stable", gate)
	if err != nil {
		t.Fatal(err)
	}
	gate.PRLabels[0] = "pipeline:blocked"
	g := auth.Grant()
	if g.IssueLabels == nil || !slices.Equal(g.PRLabels, []string{"qa:pass"}) || g.CIRuns != "7" {
		t.Fatalf("lost the checked snapshot: %+v", g)
	}
}

func TestRunUncertainLandingCannotContinue(t *testing.T) {
	for _, r := range []landing.Result{
		{Outcome: landing.OutcomeUnverified, Sent: true, Pending: true},
		{Outcome: landing.OutcomeNotMerged, Sent: true},
		{Outcome: landing.OutcomeRateLimited, Sent: true, RetryAfter: 20 * time.Second},
		{Outcome: landing.OutcomeRefused, Reason: "labels-changed"},
		{Outcome: landing.OutcomeIncomplete, Merged: true, Pending: true},
	} {
		if s := landingStep(13, false, r, nil); s.Kind != bookkeeping.StepStop || s.Line == "merged pr=13" {
			t.Errorf("continued or claimed settled for %+v: %+v", r, s)
		}
	}
	r := landing.Result{Outcome: landing.OutcomeIncomplete, Merged: true, Pending: true,
		Post: &landing.PostMerge{Checkouts: []landing.Checkout{{Issue: 5, State: landing.CheckoutFailed}}}}
	if s := landingStep(13, false, r, nil); s.Line != "merged pr=13 reason=checkout-return-failed" {
		t.Fatalf("lost confirmed merge when checkout failed: %+v", s)
	}
	r = landing.Result{Outcome: landing.OutcomeLanded, Merged: true, Sent: true}
	if s := landingStep(13, true, r, nil); s.Kind != bookkeeping.StepStop || s.Line != "merged pr=13" {
		t.Fatalf("targeted run continued: %+v", s)
	}
	if s := landingStep(13, false, r, nil); s.Kind != bookkeeping.StepNext {
		t.Fatalf("queue did not advance: %+v", s)
	}
}

func TestRunRefusedAttemptNotTreatedAsQuotaWait(t *testing.T) {
	for _, result := range []runner.Result{
		{Refused: "write-log-unreadable", Quota: &runner.QuotaReset{Seconds: 30}},
		{Class: runner.ClassRefused, ExitCode: runner.ExitUnavailable},
		{Attempts: []runner.Attempt{{GroupAlive: true}}},
		{ExitCode: runner.ExitConfigMutated},
		{Wrote: "wrote:post-approval", Quota: &runner.QuotaReset{Seconds: 30}},
		{Wrote: "write-log-unreadable", ExitCode: runner.ExitGaveUp, Wait: &runner.ProviderWait{Reason: "provider-slot", RetryAfter: 1}},
	} {
		s := executionStop(Execution{Result: result, Message: []byte("PASS: ok")}, nil)
		f := foreground{opt: RunOptions{Stdout: io.Discard, Stderr: io.Discard}}
		if f.finish(s).Exit == 0 || strings.HasPrefix(s.Line, "action=wait") {
			t.Fatalf("refused attempt accepted: %+v", s)
		}
	}
	wait := &runner.ProviderWait{Reason: "provider-slot", RetryAfter: 42, Account: "private-profile"}
	s := executionStop(Execution{Result: runner.Result{ExitCode: runner.ExitGaveUp, Wait: wait}}, nil)
	if s.Line != "action=wait reason=provider-slot retry_after_s=42" || s.Exit != 0 {
		t.Fatalf("wrong wait or leaked connection details: %+v", s)
	}
}

func TestRunSpecRefusalNeedsCurrentMatchingEvidence(t *testing.T) {
	old := []byte(`{"body":"- [ ] AC1 keeps (covered: x)\n"}`)
	wait := "tests-line-missing"
	if got := specRefusal(old, old, wait); !strings.HasPrefix(got, "spec-check: refused tests-line-missing: ") {
		t.Fatalf("missing refusal handoff: %q", got)
	}
	if got := specRefusal(old, old, "criteria-missing"); got != "" {
		t.Fatalf("different gate refusal authorized a write: %q", got)
	}
	newSpec := []byte(`{"body":"- [ ] AC1 another change (covered: x)\n"}`)
	if got := specRefusal(old, newSpec, wait); got != "" {
		t.Fatalf("same fault authorized a park on a newer spec: %q", got)
	}
	bodyOnly := []byte(`{"body":"No PM checklist"}`)
	if got := specRefusal(bodyOnly, bodyOnly, ""); got != "" {
		t.Fatalf("issue body mistaken for a posted PM spec: %q", got)
	}
}

func TestRunEnvironmentRetryRequiresNoEffects(t *testing.T) {
	var run bookkeeping.StageRun
	o := bookkeeping.Outcome{Retry: true}
	var result runner.Result
	if !canRetryEnvironment(&run, &o, &result) {
		t.Fatal("refused first clean environment retry")
	}
	for _, wrote := range []string{"wrote:post-approval", "write-log-unreadable"} {
		if canRetryEnvironment(&run, &o, &runner.Result{Wrote: wrote}) {
			t.Fatalf("retry could duplicate a provider action: %s", wrote)
		}
	}
	if canRetryEnvironment(&run, &bookkeeping.Outcome{Retry: true, Recorded: &bookkeeping.Result{}}, &result) {
		t.Fatal("retry after unreported PR was already recorded")
	}
	run.EnvRetried = true
	if canRetryEnvironment(&run, &o, &result) {
		t.Fatal("accepted a second environment retry")
	}
}

func TestRunPreservesDispatchIdentityAndUnknownUsage(t *testing.T) {
	head := strings.Repeat("b", 40)
	pin := prompt.Dispatch{ID: "17-1", SHA: head, Epoch: strings.Repeat("c", 32)}
	first, tools, last := int64(32), int64(2), int64(12)
	x := Execution{Dispatch: pin, Request: prompt.Request{ResultContext: "pinned"},
		Result: runner.Result{Attempts: []runner.Attempt{
			{Model: "primary", Usage: runner.Usage{Tokens: &first, ToolUses: &tools}},
			{Model: "fallback", Usage: runner.Usage{Tokens: &last}},
		}}}
	var run bookkeeping.StageRun
	bindExecution(&run, x)
	want := bookkeeping.Dispatch{ID: pin.ID, Head: head, Epoch: pin.Epoch, Context: "pinned"}
	if run.Dispatch == nil || *run.Dispatch != want || run.Model != "fallback" || run.Tokens == nil || *run.Tokens != 12 || run.ToolUses != nil {
		t.Fatalf("bad stage record: %+v", run)
	}
	bindExecution(&run, Execution{Dispatch: prompt.Dispatch{ID: "17-2"}})
	if run.Dispatch != nil || run.ID != "17-2" || run.Tokens != nil {
		t.Fatalf("retry inherited stale evidence: %+v", run)
	}
}

func TestRunHeldWriteOverridesSuccessor(t *testing.T) {
	f := foreground{keeper: &bookkeeping.Keeper{}}
	s := f.observe(t.Context(), bookkeeping.Step{Kind: bookkeeping.StepDevelop, Held: []bookkeeping.Held{{Verb: "record-attempt"}}})
	if s.Kind != bookkeeping.StepStop || s.Exit != 1 || !strings.HasSuffix(s.Line, "reason=write-unverified") {
		t.Fatalf("redispatched with an uncertain attempt: %+v", s)
	}
}

func TestRunCancellationAndReadBoundaries(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(control.ErrInterrupted)
	r := runForeground(ctx, &Engine{}, RunOptions{Issue: 5, WaitRetry: true}, nil)
	if r.Passes != 0 || r.Exit != 130 {
		t.Fatalf("started cancelled run: %+v", r)
	}
	f := foreground{e: &Engine{}, opt: RunOptions{Issue: 5, Stderr: io.Discard}}
	if s := f.wait(t.Context(), router.Action{Kind: router.Wait, Reason: router.WaitCI, Issue: 5, PR: 19}); s.Line != "action=wait reason=ci pr=19 issue=5" || s.Exit != 0 {
		t.Fatalf("changed an opt-out wait: %+v", s)
	}
	if s := f.readFailure(t.Context(), &router.Stop{Reason: router.StopDuplicatePR, Issue: 5, PRs: []int{9, 19}}); s.Exit != 0 || !strings.HasSuffix(s.Line, "reason=duplicate-pr issue=5 prs=9,19") {
		t.Fatalf("lost human decision: %+v", s)
	}
	if s := f.readFailure(t.Context(), &router.Stop{Reason: router.StopStateUnavailable}); s.Exit == 0 {
		t.Fatalf("failed read treated as idle: %+v", s)
	}
}

func TestRunDocsAndInflightEvidence(t *testing.T) {
	if s := (&foreground{}).docsPublished(t.Context(), &Execution{}, 5, 19); s.Kind != bookkeeping.StepStop || s.Exit == 0 || !strings.Contains(s.Line, "docs-work-unpushed") {
		t.Fatalf("missing docs checkout accepted as published: %+v", s)
	}
	paths, known := docsPaths("app.go\ndocs/a/b c.md\nREADME.md\n", "docs/*\nREADME.md")
	if !known || !slices.Equal(paths, []string{"docs/a/b c.md", "README.md"}) {
		t.Fatalf("missed nested docs: %v %v", paths, known)
	}
	for _, list := range []string{"", "../outside", "docs/a\x00b", "app.go\r\n"} {
		if _, known := docsPaths(list, "docs/*"); known {
			t.Fatalf("ambiguous path list could auto-stamp: %q", list)
		}
	}
	state := &router.State{Inflight: []int{9, 2, 8}, PRs: []router.PR{{N: 22, Issue: 2}}}
	if got := inflightIssues(state); !slices.Equal(got, []int{9, 8}) {
		t.Fatalf("stale issue label alongside an open PR: %v", got)
	}
}

// #1755: a confirmed merge whose board update failed is reported as merged with
// bookkeeping pending, not as a failed merge; the landing receipt keeps the
// steps for the next run, which never merges again.
func TestMergedWithPendingBoardIsNotAMergeFailure(t *testing.T) {
	r := landing.Result{Outcome: landing.OutcomeIncomplete, Merged: true, Pending: true, Sent: true, Reason: "bookkeeping-incomplete",
		Warnings: []landing.Warning{{Reason: "board-failed", Issue: 5}, {Reason: "landing-retry", Issue: 5, Detail: "step=board"}}}
	s := landingStep(13, false, r, nil)
	if s.Kind != bookkeeping.StepStop || s.Exit != 0 || s.Line != "merged pr=13 reason=bookkeeping-pending steps=board" {
		t.Fatalf("%+v", s)
	}
	r.Outcome, r.Warnings = landing.OutcomeUnverified, nil
	if s := landingStep(13, false, r, nil); !strings.Contains(s.Line, "reason=merge-failed recovery=unverified") {
		t.Fatalf("an unverified merge lost its warning: %+v", s)
	}
}

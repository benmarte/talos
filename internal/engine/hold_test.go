package engine

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/router"
)

func holdFixture(issue int) (*foreground, *bytes.Buffer) {
	f, _ := retryFixture(issue)
	out := new(bytes.Buffer)
	f.opt.WaitRetry, f.opt.Stdout = false, out
	return f, out
}

// An untargeted run holds one issue and goes on; a targeted run keeps its stop.
func TestHoldIssueUntargetedOnly(t *testing.T) {
	stop := loopError("state-unavailable")
	f, out := holdFixture(0)
	if s := f.holdIssue(7, false, "base-synced", stop); s.Kind != bookkeeping.StepNext || !f.retry.again {
		t.Fatalf("transient hold = %+v again=%v", s, f.retry.again)
	}
	f.holdIssue(7, false, "base-synced", stop)
	if want := "warn reason=issue-held issue=7 hold=transient detail=base-synced\n"; out.String() != want {
		t.Errorf("out = %q, want one line %q", out, want)
	}
	f.retry.again = false
	if s := f.holdIssue(8, true, "landing-unverified", stop); s.Kind != bookkeeping.StepNext || f.retry.again {
		t.Fatalf("durable hold = %+v again=%v", s, f.retry.again)
	}
	if got := f.heldIssues(); !slices.Equal(got, []string{"8", "7"}) {
		t.Errorf("held = %v", got)
	}
	// A pass that made progress revisits a transient hold, never a durable one.
	f.retry.reset()
	if got := f.heldIssues(); !slices.Equal(got, []string{"8"}) {
		t.Errorf("after progress held = %v", got)
	}
	g, out := holdFixture(7)
	if s := g.holdIssue(7, false, "base-synced", stop); s.Line != stop.Line || s.Kind != stop.Kind || out.Len() != 0 || len(g.heldIssues()) != 0 {
		t.Errorf("targeted run = %+v %q", s, out)
	}
}

// #1728: a failed issue read before a stage holds that issue in an untargeted
// run; a rate limit or a cancelled run is never an issue fault.
func TestCheckOpenReadFailureHoldsIssue(t *testing.T) {
	e, _ := leaseEngine(t, `{}`)
	nextGate(t, e, nextClient(func(verb string, args []string, _ []byte) ([]byte, error) {
		if verb == "view-issue" {
			return nil, errors.New("connection reset")
		}
		return nil, errors.New("unexpected " + verb)
	}))
	f, out := holdFixture(0)
	f.e = e
	if s := f.checkOpen(t.Context(), 7, 0); s.Kind != bookkeeping.StepNext || !strings.Contains(out.String(), "issue=7 hold=transient detail=issue-read-failed") {
		t.Fatalf("untargeted = %+v %q", s, out)
	}
	g, _ := holdFixture(7)
	g.e = e
	if s := g.checkOpen(t.Context(), 7, 0); s.Kind != bookkeeping.StepStop || len(g.heldIssues()) != 0 {
		t.Fatalf("targeted = %+v", s)
	}
	for _, err := range []error{context.Canceled, &router.Stop{Reason: router.StopIdentityRefused}} {
		if issueScoped(err) {
			t.Errorf("issueScoped(%v) = true", err)
		}
	}
	if !issueScoped(errors.New("read failed")) || !issueScoped(&router.Stop{Reason: router.StopStateUnavailable}) {
		t.Error("a failed read of one issue is issue-scoped")
	}
}

// #1707: an unverified receipt holds every issue it names for the run; a
// receipt without its issue, or a targeted run, does not continue.
func TestHoldLandingHoldsReceiptIssues(t *testing.T) {
	f, _ := holdFixture(0)
	if f.holdLanding(nil) || f.holdLanding(&landing.Record{PR: 3}) {
		t.Fatal("a receipt without its issue was held instead of stopping")
	}
	if !f.holdLanding(&landing.Record{PR: 3, Lead: 5, Issues: []int{5, 6}}) || !slices.Equal(f.held, []int{5, 6}) {
		t.Fatalf("held = %v", f.held)
	}
	g, _ := holdFixture(5)
	if g.holdLanding(&landing.Record{PR: 3, Lead: 5}) {
		t.Error("a targeted run continued past its own unverified landing")
	}
}

// #1726: a PM repair that changed nothing parks the issue like any unusable
// spec (labels and one comment). An untargeted run holds it and goes on; a
// targeted one keeps its stop line.
func TestUnchangedSpecRepairParksIssue(t *testing.T) {
	const spec = `{"body":"issue","comments":[{"body":"**Agent:** pm\n\n**PM spec:** greet\n- [ ] AC1 greets (test)\n\n**Tests:** a new or existing file\n"}]}`
	for _, target := range []int{0, 7} {
		e := executionFixture(t, `{"runner":"custom","runner_cmd":"/bin/cat"}`, "")
		store, err := e.LeaseStore()
		if err != nil {
			t.Fatal(err)
		}
		var writes []string
		nextGate(t, e, nextClient(func(verb string, args []string, _ []byte) ([]byte, error) {
			switch verb {
			case "view-issue":
				if len(args) > 1 && args[1] == "--spec" {
					return []byte(spec), nil
				}
				return []byte(`{"state":"open"}`), nil
			case "label-issue", "comment-issue":
				writes = append(writes, verb+" "+args[0])
				if verb == "label-issue" {
					writes[len(writes)-1] = verb + " " + strings.Join(args, " ")
				}
				return nil, nil
			}
			return nil, errors.New("unexpected " + verb)
		}))
		f, out := holdFixture(target)
		f.e, f.leases = e, store
		repair := mappingRepair{fault: "tests-line-open", result: router.Result{
			Action:   router.Action{Kind: router.Dispatch, Stage: router.StagePM, Reason: "spec-repair", Issue: 7, PR: 19},
			Evidence: router.Evidence{Specs: map[int][]byte{7: []byte(spec)}},
		}}
		s := f.parkUnchangedRepair(t.Context(), &bookkeeping.Round{Issue: 7, PR: 19}, repair)
		want := []string{"label-issue 7 --add " + bookkeeping.LabelBlocked + " --add " + bookkeeping.LabelUnusable, "comment-issue 7"}
		if !slices.Equal(writes, want) {
			t.Errorf("target %d: writes %q, want %q", target, writes, want)
		}
		switch target {
		case 0:
			if s.Kind != bookkeeping.StepNext || !slices.Equal(f.held, []int{7}) || !strings.Contains(out.String(), "issue=7 hold=durable detail=spec-unusable") {
				t.Errorf("untargeted: %+v held=%v %q", s, f.held, out)
			}
		default:
			if s.Kind != bookkeeping.StepStop || s.Line != "reason=spec-unusable issue=7 pr=19" || s.Exit != 0 {
				t.Errorf("targeted: %+v", s)
			}
		}
	}
}

// #1728: under --wait-retry a run whose checkout holds another issue's work
// waits for it instead of ending; without it the run still ends.
func TestCheckoutHeldWaitsUnderWaitRetry(t *testing.T) {
	a := router.Action{Kind: router.Wait, Reason: "checkout-held", Issue: 7, RetryAfter: 60}
	f, log := retryFixture(7)
	if s := f.wait(t.Context(), a); s.Kind != bookkeeping.StepNext || !strings.Contains(log.String(), "reason=checkout-held") {
		t.Fatalf("wait-retry: %+v %q", s, log)
	}
	g, _ := holdFixture(7)
	if s := g.wait(t.Context(), a); s.Kind != bookkeeping.StepStop || !strings.HasPrefix(s.Line, "action=wait reason=checkout-held") {
		t.Fatalf("no wait-retry: %+v", s)
	}
}

// #1728: a QA that followed the developer in the same pass parks its own PR:
// an untargeted run gives the lease up and lets a sibling go first.
func TestQAPendingAfterDeveloperReleasesTheIssue(t *testing.T) {
	e := executionFixture(t, `{"runner":"custom","runner_cmd":"/bin/cat"}`, "")
	f, _ := holdFixture(0)
	f.e = e
	run := bookkeeping.StageRun{Role: "qa", Issue: 7, PR: 19, Head: strings.Repeat("a", 40)}
	s := f.parkQA(t.Context(), run, "qa-pending", "")
	if s.Kind != bookkeeping.StepNext || f.retry.pr != 19 || !slices.Contains(f.retry.visited, 19) || !f.retry.again {
		t.Fatalf("the CI wait kept the issue: %+v pr=%d visited=%v", s, f.retry.pr, f.retry.visited)
	}
}

// #1660: a design request that failed for its own issue holds only that issue;
// a rate limit, a refused identity, a changed policy or a lost lease store end
// the run. A shared account is told how to set up a separate approver.
func TestDesignFailureScope(t *testing.T) {
	local := []error{errDesignIdentity, &router.Stop{Reason: router.StopDesignSyncFailed}, &router.Stop{Reason: router.StopStateUnavailable}}
	for _, err := range local {
		if !designScoped(err) {
			t.Errorf("%v is the issue's own failure", err)
		}
	}
	global := []error{nil, context.Canceled, context.DeadlineExceeded, errors.New("lease store unreadable"),
		&router.Stop{Reason: router.StopIdentityRefused}, &router.Stop{Reason: "config-unreadable"}, router.RateLimitStop("API rate limit exceeded")}
	for _, err := range global {
		if designScoped(err) {
			t.Errorf("%v was held as one issue's failure", err)
		}
	}
	if !errors.Is(errDesignIdentity, errDesignIdentity) || router.StopFor(errDesignIdentity) == nil || !strings.Contains(designIdentityHint, "separate bot account") {
		t.Error("the shared-account failure lost its stop or its hint")
	}
}

// #1756: a held driver checkout names a recovery the operator can run; with no
// pull request or no lanes there is nothing to release.
func TestReleaseCheckoutRecovery(t *testing.T) {
	for why, want := range map[string]string{
		"dirty": "save-or-push-the-work-then-talos-worktree-to-base-7", "unpushed": "save-or-push-the-work-then-talos-worktree-to-base-7",
		"in-use": "wait-for-the-running-stage", "not-a-lane": "talos-worktree-to-base-7-once-the-checkout-is-checked",
	} {
		if got := heldRecovery(why, 7); got != want {
			t.Errorf("%s: %s", why, got)
		}
	}
	f, _ := holdFixture(0)
	if s := f.releaseCheckout(t.Context(), 7, 0); s.Kind != "" {
		t.Fatalf("no PR: %+v", s)
	}
	f.e.Lanes = nil
	if s := f.releaseCheckout(t.Context(), 7, 19); s.Kind != "" {
		t.Fatalf("no lanes: %+v", s)
	}
}

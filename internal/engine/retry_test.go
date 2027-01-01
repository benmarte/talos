package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/router"
	"github.com/benmarte/talos/internal/runner"
)

func retryFixture(issue int) (*foreground, *bytes.Buffer) {
	log := new(bytes.Buffer)
	return &foreground{
		e:   &Engine{Env: []string{"TALOS_RETRY_SLEEP_SCALE=0", "TALOS_NOW=1000"}},
		opt: RunOptions{Issue: issue, WaitRetry: true, MaxIterations: 1, Stderr: log, Stdout: io.Discard},
	}, log
}

func TestRetryPassBudget(t *testing.T) {
	for _, tc := range []struct {
		script string
		max    int
		want   []int
	}{
		{"wwd", 1, []int{60, 120}},
		{"wwwwwwdwm", 2, []int{60, 120, 240, 480, 900, 900, 60}},
		{"wmwd", 2, []int{60, 60}},
		{"wq", 1, []int{60, 60}},
	} {
		f, log := retryFixture(9)
		f.opt.MaxIterations = tc.max
		calls := 0
		got := f.walk(t.Context(), func(ctx context.Context) bookkeeping.Step {
			if calls == len(tc.script) {
				t.Fatal("continued past the last work pass")
			}
			calls++
			switch tc.script[calls-1] {
			case 'w':
				return f.wait(ctx, router.Action{Kind: router.Wait, Reason: router.WaitCap})
			case 'q': // a completed QA verdict parked its head
				f.retry.pr, f.retry.ran = 12, true
				return f.wait(ctx, router.Action{Kind: router.Wait, Reason: router.WaitCIPending, PR: 12, Issue: 9})
			case 'd':
				f.retry.ran = true
			}
			return loopNext()
		})
		var sleeps []int
		for line := range strings.Lines(log.String()) {
			var seconds int
			if _, err := fmt.Sscanf(line, "wait-retry sleep=%d", &seconds); err != nil {
				t.Fatal(err)
			}
			sleeps = append(sleeps, seconds)
		}
		if got.Exit != 0 || got.Passes != tc.max || got.Line != fmt.Sprintf("stop reason=iterations-exhausted max=%d", tc.max) ||
			calls != len(tc.script) || !slices.Equal(sleeps, tc.want) {
			t.Errorf("%s: result=%+v calls=%d sleeps=%v", tc.script, got, calls, sleeps)
		}
	}
}

func TestRetryReadFailuresAreBoundedAndPreserveLastAnswer(t *testing.T) {
	for _, tc := range []struct {
		reason string
		line   string
		exit   int
	}{
		{"state-unavailable", "stop reason=state-unavailable detail=list-prs:deadline", 1},
		{"identity-unavailable", "stop action=wait reason=identity-unavailable retry_after_s=60", 0},
		{"checks-unread", "stop reason=state-unavailable", 1},
	} {
		f, log := retryFixture(9)
		calls := 0
		result := f.walk(t.Context(), func(ctx context.Context) bookkeeping.Step {
			calls++
			if calls > 6 {
				t.Fatal("unbounded failed read")
			}
			switch tc.reason {
			case "identity-unavailable":
				return f.readFailure(ctx, &router.CollectError{Read: "current-user", Cause: "failed"})
			case "checks-unread":
				return f.wait(ctx, router.Action{Kind: router.Wait, Reason: router.WaitCI, PR: 12, Issue: 9, CheckState: "unread"})
			default:
				return f.readFailure(ctx, &router.Stop{Reason: router.StopStateUnavailable, Detail: "list-prs:deadline"})
			}
		})
		var want strings.Builder
		for i := range 5 {
			fmt.Fprintf(&want, "wait-retry sleep=%d reason=%s attempt=%d issue=9\n", 30<<i, tc.reason, i+1)
		}
		if calls != 6 || result.Line != tc.line || result.Exit != tc.exit || want.String() != log.String() {
			t.Errorf("%s: result=%+v calls=%d log=%q", tc.reason, result, calls, log)
		}
	}
	f, log := retryFixture(0)
	for _, reason := range []router.StopReason{router.StopLabelFailed, router.StopRecordFailed, router.StopDesignSyncFailed, router.StopIdentityRefused, router.StopBudgetExceeded} {
		s := f.readFailure(t.Context(), &router.Stop{Reason: reason})
		if s.Kind != bookkeeping.StepStop || s.Exit != 1 || log.Len() != 0 {
			t.Errorf("unsafe retry %s: %+v %s", reason, s, log)
		}
	}
}

func TestRetryDiagnosticsAndDeadlines(t *testing.T) {
	f, log := retryFixture(9)
	for _, a := range []router.Action{
		{Kind: router.Wait, Reason: router.WaitRateLimited, RetryAfter: 5},
		{Kind: router.Wait, Reason: router.WaitLease, RetryAfter: 5000},
		{Kind: router.Wait, Reason: router.WaitBlocked, Hint: "draft-unread", Issue: 9, PR: 12},
		{Kind: router.Wait, Reason: router.WaitOwner, Hint: "reply-unread", Issue: 9, PR: 12},
		{Kind: router.Wait, Reason: "stale-approvals", Issue: 9, PR: 12},
	} {
		if s := f.wait(t.Context(), a); s.Kind != bookkeeping.StepNext {
			t.Fatalf("stopped on %s: %+v", a, s)
		}
	}
	f.retry.pr = 12
	f.readFailure(t.Context(), &router.Stop{Reason: router.StopRateLimited, Reset: 2300})
	want := "wait-retry sleep=5 reason=rate-limited attempt=1 issue=9\n" +
		"wait-retry sleep=900 reason=lease attempt=2\n" +
		"wait-retry sleep=240 reason=blocked attempt=3 issue=9 pr=12 hint=draft-unread\n" +
		"wait-retry sleep=480 reason=owner attempt=4 issue=9 pr=12 hint=reply-unread\n" +
		"wait-retry sleep=0 reason=stale-approvals attempt=5 pr=12 issue=9\n" +
		"wait-retry sleep=1300 reason=rate-limited attempt=6 pr=12 issue=9\n"
	if log.String() != want {
		t.Errorf("retry log:\n%s", log)
	}
}

func TestRetryMissingRequiresConsecutiveHeadAndChecks(t *testing.T) {
	missing := router.Action{Kind: router.Wait, Reason: router.WaitCI, PR: 12, Issue: 9, CheckState: "missing",
		CheckHead: strings.Repeat("a", 40), Checks: "build, test (linux)\nstop reason=not-real"}
	for _, change := range []func(*router.Action){
		func(a *router.Action) { a.CheckHead = strings.Repeat("b", 40) },
		func(a *router.Action) { a.CheckHead = "abc" },
		func(a *router.Action) { a.Checks = "lint" },
		func(a *router.Action) { a.PR++ },
		func(a *router.Action) { a.CheckState = "unread" },
		func(a *router.Action) { a.CheckState = "" },
		func(a *router.Action) { *a = router.Action{Kind: router.Wait, Reason: router.WaitCap} },
	} {
		f, log := retryFixture(9)
		other := missing
		change(&other)
		for i := range 9 {
			a := missing
			if i == 4 {
				a = other
			}
			if s := f.wait(t.Context(), a); s.Kind != bookkeeping.StepNext {
				t.Fatalf("count did not reset on %s: %+v", other, s)
			}
		}
		s := f.wait(t.Context(), missing)
		if s.Exit != 1 || s.Line != `reason=required-check-missing pr=12 checks=build, test (linux)\x0astop reason=not-real` || strings.Count(log.String(), "\n") != 9 {
			t.Fatalf("lost or unescaped check detail: %+v, log=%q", s, log)
		}
	}
	f, _ := retryFixture(0)
	for range 6 {
		if s := f.wait(t.Context(), missing); s.Kind != bookkeeping.StepNext {
			t.Fatalf("one missing check ended queue polling: %+v", s)
		}
	}
	pending := "pr-checks-required: pending or missing: build\n"
	absent := "pr-checks-required: missing: head=" + missing.CheckHead + " build\n"
	if got := f.retry.missingOnHead(pending+absent, missing.CheckHead); got != "build" {
		t.Fatal(got)
	}
	if got := f.retry.missingOnHead(pending+absent, strings.Repeat("b", 40)); got != "" {
		t.Fatalf("trusted missing report at another head: %s", got)
	}
}

func TestRetryHumanWaitAndBlockOwnership(t *testing.T) {
	f, log := retryFixture(9)
	blocked := router.Action{Kind: router.Wait, Reason: router.WaitBlocked, PR: 12, Issue: 9, On: "pr"}
	for _, a := range []router.Action{
		blocked,
		{Kind: router.Wait, Reason: router.WaitOwner, On: "both", PR: 12, Issue: 9},
		{Kind: router.Wait, Reason: router.WaitOwner, On: "issue", Issue: 9, Hint: "design-review"},
		{Kind: router.Wait, Reason: router.WaitNone, Hint: "add-label:pipeline:ready"},
		{Kind: router.Wait, Reason: router.WaitCIPending, Hint: router.HintCIRepeat, PR: 12, Issue: 9},
	} {
		if s := f.wait(t.Context(), a); s.Kind != bookkeeping.StepStop || s.Exit != 0 || s.Line != a.String() {
			t.Errorf("human decision lost: %+v", s)
		}
	}
	for _, msg := range []string{"pipeline:blocked on PR 12", "pipeline:needs-owner) on PR 12 and issue 9", "Add design:approved", "talos run --issue 9"} {
		if !strings.Contains(log.String(), msg) || strings.Contains(log.String(), "wait-retry") {
			t.Fatalf("missing guidance %q: %s", msg, log)
		}
	}
	state := &router.State{PRs: []router.PR{{N: 12, Issue: 9, Stage: router.PRBlocked}}, Blocked: []router.Mark{{Kind: "PR", N: 12}}}
	var r retryState
	r.canResumeBlock(state, router.Action{Kind: router.Wait, Reason: router.WaitCap}, f.opt)
	if !r.canResumeBlock(state, blocked, f.opt) {
		t.Fatal("lost original finding before first work")
	}
	state.Blocked = append(state.Blocked, router.Mark{Kind: "issue", N: 9})
	if r.canResumeBlock(state, blocked, f.opt) {
		t.Fatal("lifted an issue block added during sleep")
	}
	state.Blocked = state.Blocked[:1]
	state.PRs[0].Owner = true
	if r.canResumeBlock(state, blocked, f.opt) {
		t.Fatal("resumed past owner decision")
	}
	state.PRs[0].Owner = false
	r.reset()
	if r.canResumeBlock(state, blocked, f.opt) {
		t.Fatal("resumed an old finding after a dispatch")
	}
}

func TestRetryNoticePerBlock(t *testing.T) {
	f, _ := retryFixture(0)
	var notices int
	// A hosted engine outside a checkout is read-only, even for debug notices.
	// Debug mode prints one payload per configured sink and starts no command.
	f.e = openEngine(t, t.TempDir(), `{"vcs":{"provider":"file"},"notifications":{"cmd":"exit 1"}}`, func(line string) {
		if strings.Contains(line, "[pipeline-notify DEBUG] CMD ") && strings.Contains(line, `{"event": "blocked", `) {
			notices++
		}
	}, "PIPELINE_NOTIFY_DEBUG=1")
	queue := &router.State{Blocked: []router.Mark{{Kind: "issue", N: 5}, {Kind: "issue", N: 8}}}
	owner := router.Action{Kind: router.Wait, Reason: router.WaitOwner, Issue: 5, On: "issue", Also: []int{8}}
	observe := func(a router.Action, wantNew int) {
		t.Helper()
		before := notices
		f.retry.forgetCleared(queue, a)
		f.tellBlocked(t.Context(), queue, a)
		if got := notices - before; got != wantNew {
			t.Fatalf("%s: got %d new blocked notices, want %d", a, got, wantNew)
		}
	}
	observe(owner, 2)
	observe(owner, 0)
	queue.Blocked = queue.Blocked[1:]
	sibling := router.Action{Kind: router.Dispatch, Issue: 9}
	observe(sibling, 0)
	f.retry.reset()
	observe(router.Action{Kind: router.Wait, Reason: router.WaitBlocked, Issue: 8, On: "issue"}, 0)
	queue.Blocked = append(queue.Blocked, router.Mark{Kind: "issue", N: 5})
	observe(owner, 1)
	observe(owner, 0)

	// Design holds aren't listed in Blocked. Sibling work doesn't clear one.
	design := router.Action{Kind: router.Wait, Reason: router.WaitOwner, Issue: 7, On: "issue", Hint: "design-review"}
	observe(design, 1)
	observe(sibling, 0)
	f.retry.reset()
	observe(design, 0)
	queue.Blocked = nil
	observe(router.Action{Kind: router.Wait, Reason: router.WaitNone}, 0)
	observe(design, 1)
	observe(design, 0)
}

func TestRetryReadRecoveryAndUncertainWait(t *testing.T) {
	f, log := retryFixture(9)
	for range 5 {
		f.providerReadFailure(t.Context(), errors.New("read failed"))
	}
	pending := router.Action{Kind: router.Wait, Reason: router.WaitCI, PR: 12, Issue: 9, Checks: "build"}
	f.wait(t.Context(), pending)
	if s := f.providerReadFailure(t.Context(), errors.New("another read")); s.Kind != bookkeeping.StepNext ||
		!strings.HasSuffix(log.String(), "wait-retry sleep=60 reason=ci attempt=1 pr=12 issue=9 checks=build\nwait-retry sleep=30 reason=state-unavailable attempt=1 issue=9\n") {
		t.Fatalf("a readable result did not reset the failed-read budget: %+v %s", s, log)
	}
	log.Reset()
	for _, reason := range []string{"enqueue-failed", "queue-state-unverified", "awaiting-human-merge", "record-failed"} {
		s := f.wait(t.Context(), router.Action{Kind: router.Wait, Reason: reason})
		if s.Kind != bookkeeping.StepStop || log.Len() != 0 {
			t.Errorf("retried %s: %+v %s", reason, s, log)
		}
	}
}

type cancelOnRetry func()

func (cancel cancelOnRetry) Write(p []byte) (int, error) {
	cancel()
	return len(p), nil
}

func TestRetryInterruptAfterRelease(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	store, err := leases.Open(leases.Options{Path: filepath.Join(t.TempDir(), "ledger"), RunPID: os.Getpid(), Now: func() time.Time { return time.Unix(1000, 0) }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Acquire(ctx, 7, nil); err != nil {
		t.Fatal(err)
	}
	f, _ := retryFixture(7)
	f.leases, f.leased = store, 7
	f.opt.Stderr = cancelOnRetry(func() {
		wantLease(t, store, leases.StateFree)
		cancel(control.ErrInterrupted)
	})
	s := f.wait(ctx, router.Action{Kind: router.Wait, Reason: router.WaitCap})
	if s.Line != "reason=stop-requested" || s.Exit != 130 || f.leased != 0 {
		t.Fatalf("continued after cancellation: %+v", s)
	}
	if err := retrySleep(t.Context(), f.e.Env, 900, func() bool { return true }); !errors.Is(err, context.Canceled) {
		t.Fatalf("ignored graceful stop: %v", err)
	}
}

func TestRetryProviderUnknownResetBackoff(t *testing.T) {
	f, log := retryFixture(9)
	for i, want := range []int{900, 1800, 3600, 7200, 14400, 21600, 21600} {
		f.retry.quota = i + 1
		log.Reset()
		a := router.Action{Kind: router.Wait, Reason: "provider-quota", Account: "bare:claude", RetryAfter: 900}
		s := f.wait(t.Context(), a)
		prefix := fmt.Sprintf("wait-retry sleep=%d reason=provider-quota attempt=%d runner=claude until=", want, i+1)
		if s.Kind != bookkeeping.StepNext || !strings.HasPrefix(log.String(), prefix) || !strings.HasSuffix(log.String(), " reset=unread\n") {
			t.Fatalf("unknown reset attempt %d: %+v %s", i+1, s, log)
		}
	}
	log.Reset()
	slot := router.Action{Kind: router.Wait, Reason: "provider-slot", Account: "profile:private:claude", RetryAfter: 1}
	if s := f.wait(t.Context(), slot); s.Kind != bookkeeping.StepNext || log.String() != "wait-retry sleep=1 reason=provider-slot attempt=1\n" {
		t.Fatalf("wrong slot wait: %+v %s", s, log)
	}
}

func TestRetryProviderAndQueueWait(t *testing.T) {
	f, log := retryFixture(0)
	a := providerWait(&runner.ProviderWait{Reason: "provider-quota", Account: "model:profile:private:claude:opus", Model: "opus", Until: "2030-01-01T00:00:00Z", RetryAfter: 3600}).Action
	if s := f.wait(t.Context(), a); s.Kind != bookkeeping.StepNext || log.String() != "wait-retry sleep=3600 reason=provider-quota attempt=1 runner=claude until=2030-01-01T00:00:00Z model=opus\n" {
		t.Fatalf("wrong deadline or exposed profile: %+v %q", s, log)
	}
	log.Reset()
	f.retry.pr = 12
	if s := f.wait(t.Context(), router.Action{Kind: router.Wait, Reason: router.WaitCIPending, PR: 12, Issue: 9}); s.Kind != bookkeeping.StepNext || log.Len() != 0 {
		t.Fatalf("slept before visiting siblings: %+v %s", s, log)
	}
	f.retry.pr = 0
	f.wait(t.Context(), router.Action{Kind: router.Wait, Reason: router.WaitOwner, Issue: 9, On: "issue", Also: []int{10, 11}})
	if log.String() != "wait-retry sleep=60 reason=owner attempt=1 issue=9 on=issue also=10,11\n" {
		t.Fatalf("queue lost blocked siblings: %s", log)
	}
}

// AC3 tells an infrastructure failure from a failure of the change under test,
// and retries only the first, only inside the configured limits.
func TestAC3OnlyTransientFailuresRetryInsideBudget(t *testing.T) {
	budget := bookkeeping.RetryBudget{Attempts: 2, Seconds: 600, Spend: 100}
	spent := bookkeeping.RetrySpent{Attempts: 1, Seconds: 60, Spend: 10}

	t.Run("AC3 a transient failure retries", func(t *testing.T) {
		if !bookkeeping.Retry(budget, spent, "provider-quota") {
			t.Error("AC3 a provider quota failure must be retried")
		}
		if !bookkeeping.Retry(budget, spent, "verify-timeout") {
			t.Error("AC3 a QA timeout is transient, not a failure of the change")
		}
	})

	t.Run("AC3 a genuine failure is never replayed", func(t *testing.T) {
		if bookkeeping.Retry(budget, spent, "test-failed") {
			t.Error("AC3 a failing test must go back to the developer, not be replayed")
		}
		if bookkeeping.Retry(budget, spent, "") {
			t.Error("AC3 a missing reason is a failed read, never a pass")
		}
	})

	t.Run("AC3 the limits are the configuration, never hope", func(t *testing.T) {
		for _, row := range []bookkeeping.RetrySpent{{Attempts: 1}, {Seconds: 599}, {Spend: 99}} {
			if !bookkeeping.Retry(budget, row, "provider-quota") {
				t.Errorf("AC3 below the limit a retry is affordable: %+v", row)
			}
		}
		for _, row := range []bookkeeping.RetrySpent{{Attempts: 2}, {Seconds: 600}, {Spend: 100}, {Attempts: 3}} {
			if bookkeeping.Retry(budget, row, "provider-quota") {
				t.Errorf("AC3 at or past the limit no retry: %+v", row)
			}
		}
		for _, none := range []bookkeeping.RetryBudget{{}, {Attempts: 2, Seconds: 600}, {Attempts: 2, Spend: 100}} {
			if bookkeeping.Retry(none, bookkeeping.RetrySpent{}, "provider-quota") {
				t.Errorf("AC3 an unconfigured limit is no limit to retry under: %+v", none)
			}
		}
	})

	t.Run("AC3 missing evidence is not a pass", func(t *testing.T) {
		if _, ok := bookkeeping.Read(&bookkeeping.Judgment{Verdict: "CONFIRMED"}); ok {
			t.Error("AC3 evidence without a head must not be read as a pass")
		}
	})
}

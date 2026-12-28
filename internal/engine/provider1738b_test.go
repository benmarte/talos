package engine

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/router"
	"github.com/benmarte/talos/internal/runner"
)

const (
	pooled1738 = `,"admission":{"provider_slots":["claude=1"]}`
	// developer on the bare claude account, reviewer on the custom profile "other".
	accounts1738 = `{"runner":"claude","roles":{"reviewer":{"profile":"other"}},"profiles":{"other":{"runner":"custom","runner_cmd":"/bin/cat"}}}`
	// developer on opus, reviewer on sonnet, one account.
	models1738 = `{"runner":"claude","model":"opus","roles":{"reviewer":{"model":"sonnet"}}}`
)

// queue1738 is a queue run (no named issue) with a sealed config and its lease
// store, so that providerMarks is the real providers.json of the checkout.
func queue1738(t *testing.T, agents, extra string, waitRetry bool, issue int) (*foreground, *bytes.Buffer) {
	t.Helper()
	f, log := retryFixture(issue)
	f.e = executionFixture(t, agents, extra)
	f.e.Env = append(f.e.Env, "TALOS_RETRY_SLEEP_SCALE=0", "TALOS_NOW=1000")
	f.opt.WaitRetry = waitRetry
	var err error
	if f.leases, err = f.e.LeaseStore(); err != nil {
		t.Fatal(err)
	}
	// Talos's own state stays out of Git, as the agent's markDown arranges.
	exclude := filepath.Join(filepath.Dir(f.leases.Path()), "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(exclude), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exclude, []byte(".talos/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return f, log
}

func answer1738(t *testing.T, f *foreground, role string, issue int) *runner.ProviderWait {
	t.Helper()
	common := filepath.Dir(f.leases.Path())
	w, err := f.e.providerAnswer(t.Context(), common, router.Action{Kind: router.Dispatch, Stage: role, Issue: issue})
	if err != nil {
		t.Fatalf("%s: %v", role, err)
	}
	return w
}

func quotaExit1738(w *runner.ProviderWait) *Execution {
	return &Execution{Result: runner.Result{ExitCode: runner.ExitGaveUp, Wait: w}}
}

// AC1: a real providers.json row, written by the agent's own DownMarks.Mark in
// bare and profile form, with and without --wait-retry: the queue goes on with
// the sibling that is on another account and does not sleep.
func TestQueueGoesOnWithSiblingOnAnotherAccount1738(t *testing.T) {
	for _, tc := range []struct {
		name, mark, held, free string
	}{
		{"bare account", "bare:claude", router.StageDeveloper, router.StageReviewer},
		{"bare runner key", "claude", router.StageDeveloper, router.StageReviewer},
		{"profile account", "profile:other:custom", router.StageReviewer, router.StageDeveloper},
	} {
		for _, retry := range []bool{false, true} {
			name := tc.name + map[bool]string{false: "", true: " with wait-retry"}[retry]
			t.Run(name, func(t *testing.T) {
				f, log := queue1738(t, accounts1738, pooled1738, retry, 0)
				if err := f.providerMarks().Mark(tc.mark, "provider-quota", 600); err != nil {
					t.Fatal(err)
				}
				w := answer1738(t, f, tc.held, 5)
				if w == nil || w.Reason != "provider-quota" {
					t.Fatalf("the held role is not held: %+v", w)
				}
				if sibling := answer1738(t, f, tc.free, 6); sibling != nil {
					t.Fatalf("the sibling on another account is held: %+v", sibling)
				}
				run := bookkeeping.StageRun{Role: tc.held, Issue: 5}
				step := f.providerRetry(t.Context(), quotaExit1738(w), &run, nil, loopStop("stop"))
				if step.Kind != bookkeeping.StepNext || !f.retry.again || strings.Contains(log.String(), "wait-retry") {
					t.Fatalf("the queue did not go on: %+v again=%v %q", step, f.retry.again, log)
				}
			})
		}
	}
}

// AC1 contrast and AC3: with no pool, no model and no other account to take,
// a quota wait is a wait as today: a stop without --wait-retry, a sleep with it.
func TestQuotaWithoutPoolStillWaits1738(t *testing.T) {
	for _, retry := range []bool{false, true} {
		f, log := queue1738(t, accounts1738, ``, retry, 0)
		if err := f.providerMarks().Mark("bare:claude", "provider-quota", 600); err != nil {
			t.Fatal(err)
		}
		w := answer1738(t, f, router.StageDeveloper, 5)
		if w == nil {
			t.Fatal("a quota mark without a pool was not observed")
		}
		run := bookkeeping.StageRun{Role: router.StageDeveloper, Issue: 5}
		step := f.providerRetry(t.Context(), quotaExit1738(w), &run, nil, loopStop("stop"))
		slept := strings.Contains(log.String(), "wait-retry sleep=")
		if slept != retry || (!retry && step.Kind != bookkeeping.StepStop) {
			t.Fatalf("retry=%v slept=%v step=%+v log=%q", retry, slept, step, log)
		}
	}
}

// #1695: one limited model in a queue (no pool at all). The roles on the other
// model go on, the roles on the limited one are set aside, and a named issue
// still waits.
func TestQueueWithOneLimitedModel1738(t *testing.T) {
	for _, retry := range []bool{false, true} {
		f, log := queue1738(t, models1738, ``, retry, 0)
		if err := f.providerMarks().Mark("model:bare:claude:opus", "provider-quota", 600); err != nil {
			t.Fatal(err)
		}
		w := answer1738(t, f, router.StageDeveloper, 5)
		if w == nil || w.Model != "opus" || w.Account != "model:bare:claude:opus" {
			t.Fatalf("the opus role is not held: %+v", w)
		}
		if other := answer1738(t, f, router.StageReviewer, 6); other != nil {
			t.Fatalf("a limit on opus held the sonnet role: %+v", other)
		}
		run := bookkeeping.StageRun{Role: router.StageDeveloper, Issue: 5}
		if step := f.providerRetry(t.Context(), quotaExit1738(w), &run, nil, loopStop("stop")); step.Kind != bookkeeping.StepNext ||
			strings.Contains(log.String(), "wait-retry") {
			t.Fatalf("retry=%v the queue did not go on: %+v %q", retry, step, log)
		}
		if step := f.deferProvider(t.Context(), deferredStage{role: router.StageDeveloper, issue: 5}, w); step.Kind != bookkeeping.StepNext ||
			len(f.deferred) != 1 || strings.Contains(log.String(), "wait-retry") {
			t.Fatalf("retry=%v the model wait was not deferred: %+v %v %q", retry, step, f.deferred, log)
		}
		// The mark ends: nothing is held, the model's role is dispatched again.
		if err := os.Remove(f.providerMarks().Path); err != nil {
			t.Fatal(err)
		}
		if w := answer1738(t, f, router.StageDeveloper, 5); w != nil {
			t.Fatalf("an ended mark still holds: %+v", w)
		}
	}
	// A named issue has no sibling to take: it waits (or stops) as before.
	f, log := queue1738(t, models1738, ``, false, 5)
	if err := f.providerMarks().Mark("model:bare:claude:opus", "provider-quota", 600); err != nil {
		t.Fatal(err)
	}
	w := answer1738(t, f, router.StageDeveloper, 5)
	if step := f.deferProvider(t.Context(), deferredStage{role: router.StageDeveloper, issue: 5}, w); len(f.deferred) != 0 ||
		step.Kind != bookkeeping.StepStop || strings.Contains(log.String(), "wait-retry") {
		t.Fatalf("a named issue was deferred or slept: %+v %v %q", step, f.deferred, log)
	}
}

// #1736: the run sleeps on a mark, and removing the row (any key form) wakes
// it at once. The wake goes back to routing: a next pass, not a stop and not
// a counted pass of work.
func TestRemovingTheRowWakesTheRun1738(t *testing.T) {
	for _, tc := range []struct {
		name, mark, account string
	}{
		{"bare account row, runner key in the wait", "bare:claude", "claude"},
		{"bare account row, bare name in the wait", "bare:claude", "bare:claude"},
		{"bare runner key", "claude", "claude"},
		{"profile row", "profile:work:claude", "profile:work:claude"},
		{"model row", "model:bare:claude:opus", "model:bare:claude:opus"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, log := queue1738(t, `{"runner":"claude"}`, ``, true, 0)
			f.e.Env = append(f.e.Env, "TALOS_RETRY_SLEEP_SCALE=0.01")
			marks := f.providerMarks()
			if err := marks.Mark(tc.mark, "provider-quota", 600); err != nil {
				t.Fatal(err)
			}
			a := router.Action{Kind: router.Wait, Reason: "provider-quota", RetryAfter: 300, Account: tc.account}
			go func() {
				time.Sleep(150 * time.Millisecond)
				_ = os.Remove(marks.Path)
			}()
			start := time.Now()
			step := f.wait(t.Context(), a)
			if took := time.Since(start); took > 1500*time.Millisecond {
				t.Fatalf("the run slept %v after the row was removed", took)
			}
			if step.Kind != bookkeeping.StepNext || !f.retry.again || f.retry.ran || !strings.Contains(log.String(), "file="+marks.Path) {
				t.Fatalf("the wake did not go back to routing: %+v again=%v ran=%v %q", step, f.retry.again, f.retry.ran, log)
			}
		})
	}
}

package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/router"
)

// #1693: each of these waits ends a run that was not given --wait-retry, with
// the wait as its line, and sleeps and goes back to routing when it was.
func TestGaps1738WaitReasonsWithAndWithoutWaitRetry(t *testing.T) {
	for _, tc := range []struct {
		reason string
		sleep  int
	}{
		{"ci-rerun", 60}, {"approvals-missing", 60}, {"draft-pr", 60}, {"conflict-check-unverified", 60},
		{"base-synced", 60}, {"stale-approvals", 0}, {router.WaitCIPending, 60},
	} {
		a := router.Action{Kind: router.Wait, Reason: tc.reason, PR: 12, Issue: 9}
		t.Run(tc.reason+"/no flag", func(t *testing.T) {
			f, log := retryFixture(9)
			f.opt.WaitRetry = false
			s := f.wait(t.Context(), a)
			if s.Kind != bookkeeping.StepStop || s.Exit != 0 || s.Line != a.String() || log.Len() != 0 || f.retry.again || f.retry.observed {
				t.Fatalf("without --wait-retry: %+v again=%v log=%q", s, f.retry.again, log)
			}
			if want := "action=wait reason=" + tc.reason + " pr=12 issue=9"; s.Line != want {
				t.Fatalf("line %q, want %q", s.Line, want)
			}
		})
		t.Run(tc.reason+"/wait-retry", func(t *testing.T) {
			f, log := retryFixture(9)
			s := f.wait(t.Context(), a)
			prefix := fmt.Sprintf("wait-retry sleep=%d reason=%s attempt=1", tc.sleep, tc.reason)
			if s.Kind != bookkeeping.StepNext || !f.retry.again || !f.retry.observed || !strings.HasPrefix(log.String(), prefix) {
				t.Fatalf("with --wait-retry: %+v again=%v log=%q", s, f.retry.again, log)
			}
		})
	}
}

// #1693: a PR that is waiting for a draft, a rerun, approvals and a conflict
// check is waited for pass after pass with --wait-retry, with the sleeps
// growing, until the pass that merges. Without the flag the run ends at the
// first wait and never reaches the merge.
func TestGaps1738WaitsGoThroughToTheMergeOnlyWithWaitRetry(t *testing.T) {
	script := []string{"draft-pr", "ci-rerun", "approvals-missing", "conflict-check-unverified", "merge"}
	for _, waitRetry := range []bool{false, true} {
		f, log := retryFixture(9)
		f.opt.WaitRetry = waitRetry
		f.opt.MaxIterations = 3
		calls := 0
		got := f.walk(t.Context(), func(ctx context.Context) bookkeeping.Step {
			step := script[calls]
			calls++
			if step == "merge" {
				f.retry.ran = true
				return loopStop("merged pr=12 issue=9")
			}
			return f.wait(ctx, router.Action{Kind: router.Wait, Reason: step, PR: 12, Issue: 9})
		})
		var sleeps []string
		for line := range strings.Lines(log.String()) {
			sleeps = append(sleeps, strings.Fields(line)[1]+" "+strings.Fields(line)[2])
		}
		if !waitRetry {
			if calls != 1 || got.Line != "stop action=wait reason=draft-pr pr=12 issue=9" || got.Exit != 0 || len(sleeps) != 0 {
				t.Errorf("no flag: calls=%d %+v sleeps=%v", calls, got, sleeps)
			}
			continue
		}
		want := []string{"sleep=60 reason=draft-pr", "sleep=120 reason=ci-rerun", "sleep=240 reason=approvals-missing", "sleep=480 reason=conflict-check-unverified"}
		if calls != len(script) || got.Line != "stop merged pr=12 issue=9" || got.Exit != 0 || got.Passes != 1 || !slices.Equal(sleeps, want) {
			t.Errorf("wait-retry: calls=%d %+v sleeps=%v", calls, got, sleeps)
		}
	}
}

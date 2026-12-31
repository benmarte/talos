package engine

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/review"
	"github.com/benmarte/talos/internal/router"
)

// #1728: a failed read of the issue or its PR right before a stage never
// dispatches. A queue run holds that issue alone and works the rest; a
// targeted run stops, or with --wait-retry waits on the read and dispatches
// once it succeeds; a rate limit stays an account-wide wait.

// prereadFixture is a run whose provider answers with do. Each pass of walk
// stands in for one routed dispatch: it routes the first issue of queue that
// routing would not pass over, checks it with checkOpen exactly as admit does,
// and records a dispatch only when checkOpen lets it through.
func prereadFixture(t *testing.T, issue int, retry bool, do func(verb string, args []string) ([]byte, error)) (*foreground, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	e, store := leaseEngine(t, `{}`, "TALOS_RETRY_SLEEP_SCALE=0")
	nextGate(t, e, nextClient(func(verb string, args []string, _ []byte) ([]byte, error) { return do(verb, args) }))
	f, log := retryFixture(issue)
	out := new(bytes.Buffer)
	f.e, f.leases = e, store
	f.opt.WaitRetry, f.opt.Stdout, f.opt.MaxIterations = retry, out, 10
	return f, out, log
}

// dispatchWalk runs walk over queue (one PR per issue, 0 for none) and returns
// the result and every issue dispatched, in order.
func dispatchWalk(t *testing.T, f *foreground, queue []int, prs map[int]int) (RunResult, []int) {
	t.Helper()
	var dispatched []int
	result := f.walk(t.Context(), func(ctx context.Context) bookkeeping.Step {
		held := f.heldIssues()
		for _, issue := range queue {
			if slices.Contains(dispatched, issue) || slices.Contains(held, strconv.Itoa(issue)) {
				continue
			}
			if s := f.checkOpen(ctx, issue, prs[issue]); s.Kind != "" {
				return s
			}
			dispatched = append(dispatched, issue)
			f.retry.ran = true
			return loopNext()
		}
		return loopStop("reason=queue-empty")
	})
	return result, dispatched
}

func readFails(failures *int, verb string) func(string, []string) ([]byte, error) {
	return func(v string, args []string) ([]byte, error) {
		switch {
		case v == verb && *failures > 0:
			*failures--
			return nil, errors.New("connection reset")
		case v == "view-issue":
			return []byte(`{"state":"open"}`), nil
		case v == "pr-state":
			return []byte("open\n"), nil
		}
		return nil, errors.New("unexpected " + v)
	}
}

// A targeted run without --wait-retry stops on one failed issue read and
// dispatches nothing.
func TestPreDispatchReadFailureTargetedStops1728(t *testing.T) {
	failures := 1
	f, out, log := prereadFixture(t, 9, false, readFails(&failures, "view-issue"))
	result, dispatched := dispatchWalk(t, f, []int{9}, nil)
	if result.Line != "stop reason=state-unavailable" || result.Exit != 1 || len(dispatched) != 0 {
		t.Fatalf("result=%+v dispatched=%v", result, dispatched)
	}
	if out.Len() != 0 || log.Len() != 0 || len(f.heldIssues()) != 0 {
		t.Errorf("a targeted run held, warned or waited: out=%q log=%q held=%v", out, log, f.heldIssues())
	}
}

// With --wait-retry a targeted run waits on the read (30 s, doubling) and
// dispatches once, as soon as a read succeeds; five failed waits stop it.
func TestPreDispatchReadFailureTargetedWaitRetry1728(t *testing.T) {
	failures := 2
	f, out, log := prereadFixture(t, 9, true, readFails(&failures, "view-issue"))
	result, dispatched := dispatchWalk(t, f, []int{9}, nil)
	want := "wait-retry sleep=30 reason=state-unavailable attempt=1 issue=9\n" +
		"wait-retry sleep=60 reason=state-unavailable attempt=2 issue=9\n"
	if result.Line != "stop reason=queue-empty" || !slices.Equal(dispatched, []int{9}) || log.String() != want || out.Len() != 0 {
		t.Fatalf("result=%+v dispatched=%v log=%q out=%q", result, dispatched, log, out)
	}

	failures = 100
	f, _, log = prereadFixture(t, 9, true, readFails(&failures, "view-issue"))
	result, dispatched = dispatchWalk(t, f, []int{9}, nil)
	if result.Line != "stop reason=state-unavailable" || result.Exit != 1 || len(dispatched) != 0 ||
		strings.Count(log.String(), "reason=state-unavailable") != 5 || failures != 100-6 {
		t.Fatalf("unbounded or dispatching retry: result=%+v dispatched=%v reads=%d log=%q", result, dispatched, 100-failures, log)
	}
}

// A queue run holds the unreadable issue, runs the other queued issue, and
// reads the held one again after that progress: each dispatched exactly once.
func TestPreDispatchReadFailureQueueHoldsOneIssue1728(t *testing.T) {
	for _, verb := range []string{"view-issue", "pr-state"} {
		for _, retry := range []bool{false, true} {
			failures := 1
			f, out, log := prereadFixture(t, 0, retry, readFails(&failures, verb))
			result, dispatched := dispatchWalk(t, f, []int{7, 8}, map[int]int{7: 12, 8: 13})
			want := "warn reason=issue-held issue=7 hold=transient detail=issue-read-failed\n"
			if result.Line != "stop reason=queue-empty" || result.Exit != 0 || !slices.Equal(dispatched, []int{8, 7}) {
				t.Errorf("%s retry=%v: result=%+v dispatched=%v", verb, retry, result, dispatched)
			}
			if out.String() != want || log.Len() != 0 {
				t.Errorf("%s retry=%v: out=%q log=%q", verb, retry, out, log)
			}
		}
	}
}

// A PR state that is neither open, closed nor merged holds the issue in a
// queue run and stops a targeted run at once, even with --wait-retry.
func TestPreDispatchUnknownPRState1728(t *testing.T) {
	unknown := func(v string, _ []string) ([]byte, error) {
		switch v {
		case "view-issue":
			return []byte(`{"state":"open"}`), nil
		case "pr-state":
			return []byte("locked\n"), nil
		}
		return nil, errors.New("unexpected " + v)
	}
	f, out, _ := prereadFixture(t, 0, false, unknown)
	if s := f.checkOpen(t.Context(), 7, 12); s.Kind != bookkeeping.StepNext || !f.retry.again ||
		out.String() != "warn reason=issue-held issue=7 hold=transient detail=pr-state-unknown\n" {
		t.Fatalf("queue = %+v %q", s, out)
	}
	for _, retry := range []bool{false, true} {
		g, out, log := prereadFixture(t, 7, retry, unknown)
		result, dispatched := dispatchWalk(t, g, []int{7}, map[int]int{7: 12})
		if result.Line != "stop reason=state-unavailable" || result.Exit != 1 || len(dispatched) != 0 || out.Len() != 0 || log.Len() != 0 {
			t.Errorf("targeted retry=%v: result=%+v dispatched=%v out=%q log=%q", retry, result, dispatched, out, log)
		}
	}
	// A failed pr-state read in a targeted run is a failed read, not a hold.
	failures := 1
	g, out, _ := prereadFixture(t, 7, false, readFails(&failures, "pr-state"))
	if result, dispatched := dispatchWalk(t, g, []int{7}, map[int]int{7: 12}); result.Line != "stop reason=state-unavailable" || len(dispatched) != 0 || out.Len() != 0 {
		t.Errorf("targeted pr-state read: result=%+v dispatched=%v out=%q", result, dispatched, out)
	}
}

// A rate limit on the read is the account-wide wait, never an issue hold.
func TestPreDispatchRateLimitIsAccountWait1728(t *testing.T) {
	limited := func(v string, _ []string) ([]byte, error) {
		return nil, &review.ExitError{Code: 7, Message: "rate limited"}
	}
	for _, issue := range []int{0, 7} {
		f, out, log := prereadFixture(t, issue, false, limited)
		result, dispatched := dispatchWalk(t, f, []int{7, 8}, nil)
		if !strings.HasPrefix(result.Line, "stop action=wait reason=rate-limited") || result.Exit != 0 || len(dispatched) != 0 ||
			len(f.heldIssues()) != 0 || out.Len() != 0 || log.Len() != 0 {
			t.Errorf("issue=%d: result=%+v dispatched=%v held=%v out=%q log=%q", issue, result, dispatched, f.heldIssues(), out, log)
		}
	}
	f, out, log := prereadFixture(t, 7, true, limited)
	if s := f.checkOpen(t.Context(), 7, 0); s.Kind != bookkeeping.StepNext || len(f.heldIssues()) != 0 || out.Len() != 0 ||
		!strings.HasPrefix(log.String(), "wait-retry ") || !strings.Contains(log.String(), " reason=rate-limited ") {
		t.Errorf("--wait-retry: %+v held=%v out=%q log=%q", s, f.heldIssues(), out, log)
	}
}

// The delayed-CI proof in one slot: a queue run works one issue at a time. A
// reaches its CI wait with a recorded deadline and parks: its lease is given
// up, nothing sleeps, and the next pass passes over its PR. B runs in that
// slot. A's CI completes while B runs; after B's progress A is routed again
// and resumes exactly once.
func TestDelayedCIParksAndResumesOnce1728(t *testing.T) {
	const a, b, prA = 7, 8, 12
	f, out, log := prereadFixture(t, 0, false, readFails(new(int), ""))
	ciDone := false
	var order []string
	var visited []string
	result := f.walk(t.Context(), func(ctx context.Context) bookkeeping.Step {
		seen := envValue(f.routeEngine().Env, "TALOS_CI_VISITED")
		visited = append(visited, seen)
		switch {
		case !slices.Contains(order, "A-ci") && seen == "":
			// TakeNext leased A; its QA verdict parked the head on CI.
			if _, err := f.leases.Acquire(ctx, a, nil); err != nil {
				t.Fatal(err)
			}
			f.leased, f.retry.pr, f.retry.ran = a, prA, true
			order = append(order, "A-ci")
			s := f.wait(ctx, router.Action{Kind: router.Wait, Reason: router.WaitCIPending, Issue: a, PR: prA})
			wantLease(t, f.leases, leases.StateFree)
			return s
		case !slices.Contains(order, "B") && seen == ","+strconv.Itoa(prA):
			if s := f.checkOpen(ctx, b, 0); s.Kind != "" {
				return s
			}
			order = append(order, "B")
			ciDone = true
			f.retry.ran = true
			return loopNext()
		case !slices.Contains(order, "A-resume") && ciDone && seen == "":
			if s := f.checkOpen(ctx, a, prA); s.Kind != "" {
				return s
			}
			order = append(order, "A-resume")
			f.retry.ran = true
			return loopNext()
		case slices.Contains(order, "A-resume") && slices.Contains(order, "B"):
			return loopStop("reason=queue-empty")
		}
		t.Fatalf("unexpected route: order=%v visited=%q", order, seen)
		return loopError("state-unavailable")
	})
	if result.Line != "stop reason=queue-empty" || result.Exit != 0 {
		t.Fatalf("result=%+v order=%v", result, order)
	}
	if !slices.Equal(order, []string{"A-ci", "B", "A-resume"}) {
		t.Errorf("order = %v, want A parks, B runs, A resumes once", order)
	}
	if !slices.Equal(visited, []string{"", ",12", "", ""}) {
		t.Errorf("visited per pass = %q", visited)
	}
	if log.Len() != 0 || out.Len() != 0 || f.leased != 0 {
		t.Errorf("parking slept, warned or kept a lease: log=%q out=%q leased=%d", log, out, f.leased)
	}
}

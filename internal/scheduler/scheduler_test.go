package scheduler

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/lanes"
)

type outcome struct {
	results []Result
	err     error
}

func start(ctx context.Context, issues []int, opts Options, work func(context.Context, int) Result) <-chan outcome {
	out := make(chan outcome, 1)
	go func() {
		results, err := Run(ctx, issues, opts, work)
		out <- outcome{results, err}
	}()
	return out
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(3 * time.Second):
		t.Fatal("scheduler made no progress")
		var zero T
		return zero
	}
}

func TestRejectWholeListBeforeClaim(t *testing.T) {
	for _, issues := range [][]int{{7, 1, 7}, {7, 0}, {7, -2}, {7, 1000000000}} {
		var called atomic.Bool
		_, err := Run(t.Context(), issues, Options{Workers: 3}, func(context.Context, int) Result {
			called.Store(true)
			return Result{State: lanes.RefillFinished}
		})
		if err == nil || called.Load() {
			t.Errorf("claimed from invalid list %v; error = %v", issues, err)
		}
	}
}

func TestConsumersRefillWithinCapInInputOrder(t *testing.T) {
	for _, opts := range []Options{{Workers: 4, GlobalCap: 2}, {Workers: 2, GlobalCap: 4}} {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		issues := []int{9, 2, 8, 6}
		started := make(chan int, len(issues))
		release := make(map[int]chan struct{})
		for _, issue := range issues {
			release[issue] = make(chan struct{})
		}
		var active atomic.Int32
		out := start(ctx, issues, opts, func(ctx context.Context, issue int) Result {
			if active.Add(1) > 2 {
				t.Error("more than two concurrent claims")
			}
			defer active.Add(-1)
			started <- issue
			select {
			case <-ctx.Done():
				return Result{Err: ctx.Err()}
			case <-release[issue]:
			}
			switch issue {
			case 2:
				return Result{State: lanes.RefillParked, Reason: "owner"}
			case 8:
				return Result{State: lanes.RefillQueued}
			default:
				return Result{State: lanes.RefillFinished}
			}
		})
		first := []int{receive(t, started), receive(t, started)}
		slices.Sort(first)
		if !slices.Equal(first, []int{2, 9}) {
			t.Fatalf("first claims %v", first)
		}
		// Leave the first issue busy while the other consumer refills twice.
		close(release[2])
		for _, issue := range []int{8, 6} {
			if got := receive(t, started); got != issue {
				t.Fatalf("claimed %d instead of %d", got, issue)
			}
			close(release[issue])
		}
		close(release[9])
		got := receive(t, out)
		want := []Result{
			{Issue: 9, Attempts: 1, State: lanes.RefillFinished},
			{Issue: 2, Attempts: 1, State: lanes.RefillParked, Reason: "owner"},
			{Issue: 8, Attempts: 1, State: lanes.RefillQueued},
			{Issue: 6, Attempts: 1, State: lanes.RefillFinished},
		}
		if got.err != nil || !slices.Equal(got.results, want) {
			t.Fatalf("%+v: got %+v, %v", opts, got.results, got.err)
		}
	}
}

func TestStopDrainsAndCancellationInterrupts(t *testing.T) {
	for _, immediate := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stop, release := make(chan struct{}), make(chan struct{})
		started := make(chan int, 2)
		out := start(ctx, []int{5, 1}, Options{Stop: stop}, func(ctx context.Context, issue int) Result {
			started <- issue
			select {
			case <-ctx.Done():
				return Result{Err: ctx.Err()}
			case <-release:
				return Result{State: lanes.RefillFinished, Err: ctx.Err()}
			}
		})
		if receive(t, started) != 5 {
			t.Fatal("wrong initial claim")
		}
		if immediate {
			cancel()
		} else {
			close(stop)
			close(release)
		}
		got := receive(t, out)
		if len(got.results) != 2 || got.results[0].Attempts != 1 || got.results[1] != (Result{Issue: 1}) {
			t.Fatalf("claims after stop: %+v", got.results)
		}
		if immediate {
			if !errors.Is(got.err, context.Canceled) || !errors.Is(got.results[0].Err, context.Canceled) {
				t.Fatalf("interruption lost: %+v, %v", got.results, got.err)
			}
		} else if got.err != nil || got.results[0].State != lanes.RefillFinished {
			t.Fatalf("graceful stop interrupted work: %+v, %v", got.results, got.err)
		}
	}
}

func TestRetryReleasesConsumerAndUsesEarliestReset(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stop := make(chan struct{})
	var calls []int
	var reset time.Time
	out := start(ctx, []int{4, 8, 7}, Options{Workers: 1, Stop: stop, MaxRetries: 1}, func(_ context.Context, issue int) Result {
		calls = append(calls, issue)
		switch issue {
		case 4:
			return Result{RateLimited: true, RetryAfter: time.Hour}
		case 8:
			if reset.IsZero() {
				reset = time.Now().Add(time.Millisecond)
				return Result{RateLimited: true, RetryAfter: time.Millisecond, Reason: "rate-limited"}
			}
			if time.Now().Before(reset) {
				t.Error("retried before reset")
			}
			close(stop)
		}
		return Result{State: lanes.RefillFinished}
	})
	got := receive(t, out)
	if got.err != nil || !slices.Equal(calls, []int{4, 8, 7, 8}) || len(got.results) != 3 ||
		got.results[0].Attempts != 1 || !got.results[0].RateLimited ||
		got.results[1] != (Result{Issue: 8, Attempts: 2, State: lanes.RefillFinished}) {
		t.Fatalf("calls %v, results %+v, error %v", calls, got.results, got.err)
	}
}

func TestCancelWithOnlyDelayedWork(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	second := make(chan struct{})
	out := start(ctx, []int{4, 8}, Options{MaxRetries: 3}, func(_ context.Context, issue int) Result {
		if issue == 8 {
			close(second)
		}
		return Result{RateLimited: true, RetryAfter: time.Hour}
	})
	receive(t, second)
	cancel()
	got := receive(t, out)
	if !errors.Is(got.err, context.Canceled) || len(got.results) != 2 || got.results[0].Attempts != 1 || got.results[1].Attempts != 1 {
		t.Fatalf("lost interrupted waits: %+v, %v", got.results, got.err)
	}
}

func TestBoundedRetriesAndUnsafeEnds(t *testing.T) {
	unknown := errors.New("merge not confirmed")
	for _, tc := range []struct {
		result Result
		calls  int
	}{
		{Result{RateLimited: true, RetryAfter: time.Millisecond}, 3},
		{Result{RateLimited: true}, 1},
		{Result{Reason: "rate-limited", RetryAfter: time.Millisecond}, 1},
		{Result{Reason: "merge-unproven", RateLimited: true, RetryAfter: time.Millisecond}, 1},
		{Result{Err: unknown, RateLimited: true, RetryAfter: time.Millisecond}, 1},
		{Result{State: lanes.RefillFinished, RateLimited: true, RetryAfter: time.Millisecond}, 1},
		{Result{State: lanes.RefillQueued, Err: unknown}, 1},
		{Result{Reason: "unfinished-work"}, 1},
		{Result{State: "unknown"}, 1},
		{Result{}, 1},
	} {
		calls := 0
		results, err := Run(t.Context(), []int{2, 9}, Options{MaxRetries: 2}, func(_ context.Context, issue int) Result {
			if issue == 9 {
				return Result{State: lanes.RefillFinished}
			}
			calls++
			return tc.result
		})
		second := Result{Issue: 9}
		if tc.calls > 1 {
			// A proven wait releases the consumer before the retry budget runs out.
			second.Attempts, second.State = 1, lanes.RefillFinished
		}
		if calls != tc.calls || err != tc.result.Err || len(results) != 2 || results[0].Attempts != tc.calls || results[1] != second {
			t.Errorf("%+v: %d calls, got %+v, %v", tc.result, calls, results, err)
		}
	}
}

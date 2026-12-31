// Package scheduler distributes an ordered issue list among a run's consumers.
// The caller owns the checkouts, leases and decisions about each issue.
package scheduler

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/benmarte/talos/internal/lanes"
)

type Options struct {
	Workers    int             // requested consumers; zero means one
	GlobalCap  int             // ceiling across all consumers; zero adds no further limit
	MaxRetries int             // extra calls per issue for proven waits; zero disables retries
	Stop       <-chan struct{} // close to stop claiming and drain; cancel ctx to interrupt work
}

// Result describes one issue's last call. Run sets Issue and Attempts. A worker
// may return a refill state only after it has safely handed over its checkout.
// A stop, uncertain outcome or unfinished work must leave State empty.
type Result struct {
	Issue    int
	Attempts int
	State    lanes.RefillState
	Reason   string
	Err      error

	// RateLimited certifies that no action took effect and the consumer is
	// free for other work. A reset hint alone never authorizes a replay.
	RateLimited bool
	RetryAfter  time.Duration
}

func (r Result) retryable() bool {
	return r.RateLimited && r.RetryAfter > 0 && r.Err == nil && r.State == "" &&
		(r.Reason == "" || r.Reason == "rate-limited" || r.Reason == "provider-quota")
}

func (r Result) refillable() bool {
	return r.Err == nil && !r.RateLimited && r.RetryAfter == 0 &&
		(r.State == lanes.RefillFinished || r.State == lanes.RefillQueued || r.State == lanes.RefillParked)
}

// Run validates the entire list before making any claims. First claims are in
// list order; ready retries follow them. Results stay in input order, including
// unstarted issues (Attempts == 0). A non-refillable end, including an exhausted
// wait, stops new claims without interrupting other calls. After draining, Run
// returns ctx.Err() or the first worker error in list order. Graceful stops and
// policy decisions without an error are reported through the results alone.
func Run(ctx context.Context, issues []int, opts Options, work func(context.Context, int) Result) ([]Result, error) {
	if opts.Workers < 0 || opts.GlobalCap < 0 || opts.MaxRetries < 0 || work == nil {
		return nil, errors.New("scheduler: invalid options or missing worker")
	}
	seen := make(map[int]bool, len(issues))
	results := make([]Result, len(issues))
	for i, issue := range issues {
		// Same number domain and uniqueness rule as lanes.ParseRefill.
		if issue < 1 || issue > 999999999 || seen[issue] {
			return nil, fmt.Errorf("scheduler: invalid or repeated issue %d", issue)
		}
		seen[issue] = true
		results[i].Issue = issue
	}
	if len(issues) == 0 || ctx.Err() != nil || stopped(opts.Stop) {
		return results, ctx.Err()
	}

	n := min(len(issues), max(1, opts.Workers))
	if opts.GlobalCap > 0 {
		n = min(n, opts.GlobalCap)
	}
	// The dispatcher lends one result slot at a time to a worker. Neither
	// handoff is buffered: a consumer cannot prefetch work past a stop.
	jobs, done := make(chan int), make(chan int)
	var workers sync.WaitGroup
	workers.Add(n)
	for range n {
		go func() {
			defer workers.Done()
			for i := range jobs {
				// The stop and the handoff may have become ready together.
				if ctx.Err() == nil && !stopped(opts.Stop) {
					issue, attempts := results[i].Issue, results[i].Attempts
					r := work(ctx, issue)
					r.Issue, r.Attempts = issue, attempts+1
					results[i] = r
				}
				done <- i
			}
		}()
	}

	var pending waits
	var timer *time.Timer
	next, active := 0, 0
run:
	for next < len(issues) || active > 0 || len(pending) > 0 {
		if ctx.Err() != nil || stopped(opts.Stop) {
			break
		}
		var send chan int
		var wake <-chan time.Time
		index := next
		if active < n {
			switch {
			case next < len(issues):
				send = jobs
			case len(pending) > 0:
				if delay := time.Until(pending[0].at); delay <= 0 {
					index, send = pending[0].index, jobs
				} else {
					if timer == nil {
						timer = time.NewTimer(delay)
					} else {
						timer.Reset(delay)
					}
					wake = timer.C
				}
			}
		}
		select {
		case <-ctx.Done():
			break run
		case <-opts.Stop:
			break run
		case <-wake:
		case send <- index:
			active++
			if index == next {
				next++
			} else {
				heap.Pop(&pending)
			}
		case i := <-done:
			active--
			r := results[i]
			if r.retryable() && r.Attempts <= opts.MaxRetries {
				heap.Push(&pending, wait{index: i, at: time.Now().Add(r.RetryAfter)})
			} else if !r.refillable() {
				break run
			}
		}
	}
	if timer != nil {
		timer.Stop()
	}
	close(jobs)
	for range active {
		<-done
	}
	workers.Wait()
	if err := ctx.Err(); err != nil {
		return results, err
	}
	for i := range results {
		if results[i].Err != nil {
			return results, results[i].Err
		}
	}
	return results, nil
}

func stopped(stop <-chan struct{}) bool {
	select {
	case <-stop:
		return true
	default:
		return false
	}
}

// A single timer serves all delayed issues, without holding a worker per wait.
type wait struct {
	index int
	at    time.Time
}

type waits []wait

func (w waits) Len() int      { return len(w) }
func (w waits) Swap(i, j int) { w[i], w[j] = w[j], w[i] }
func (w waits) Less(i, j int) bool {
	return w[i].at.Before(w[j].at) || w[i].at.Equal(w[j].at) && w[i].index < w[j].index
}
func (w *waits) Push(x any) { *w = append(*w, x.(wait)) }
func (w *waits) Pop() any {
	last := len(*w) - 1
	x := (*w)[last]
	*w = (*w)[:last]
	return x
}

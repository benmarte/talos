package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/router"
)

// The deferred release must follow ownership across any number of waits. In
// particular, never run Cleanup on a lane obtained only partway through resume.
func (p *runProcess) releaseCheckout(parent context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	for _, record := range []*lanes.Run{p.hold, p.park} {
		if record != nil && record.Release(ctx) != nil {
			p.warn("talos: checkout record kept path=" + record.Path)
		}
	}
	if p.lane != nil && p.lane.Release(ctx) != nil {
		p.warn("talos: lane claim kept path=" + p.lane.Path)
	}
}

func (p *runProcess) checkoutWait(ctx context.Context, env []string, reason string, attempt int, stop func() bool) error {
	seconds := min(60<<min(attempt-1, 4), 900)
	if p.driver != nil {
		if err := p.driver.Stage("wait-"+reason, p.opt.Issue); err != nil {
			p.warn("warn reason=control-stage-failed")
		}
		checkpointStage(ctx, "wait-"+reason, p.opt.Issue, p.point.PR)
	}
	p.warn(fmt.Sprintf("wait-retry sleep=%d reason=%s attempt=%d", seconds, reason, attempt))
	return retrySleep(ctx, env, seconds, stop)
}

// A contended directory flock can itself wait longer than one stop tick.
// StopPending deliberately does not cancel a dispatch; while taking locks
// there is no dispatch to finish, so make that wait interruptible too.
func checkoutContext(parent context.Context, stop func() bool) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if stop() {
					cancel()
					return
				}
			}
		}
	}()
	return ctx, cancel
}

// Initial admission has no watcher yet. A busy checkout must not reach seal,
// rescue or the first routing pass, even when the only writer is a left stage.
func (p *runProcess) takeCheckout(ctx context.Context, e *Engine, retry bool) RunResult {
	state, err := e.Lanes.StateDir(ctx)
	if err != nil {
		p.warn("checkout-in-use path=" + e.Dir + " reason=unclaimed: its run record has no place")
		return RunResult{Line: "stop action=wait reason=checkout-in-use"}
	}
	var original os.FileInfo
	stop := func() bool { return control.StopRequested(state, p.since.UnixNano()) }
	ctx, cancel := checkoutContext(ctx, stop)
	defer cancel()
	for attempt := 1; ; attempt++ {
		if ctx.Err() != nil || stop() {
			return RunResult{Line: "stop reason=stop-requested"}
		}
		if original != nil {
			here, err := os.Stat(e.Dir)
			if err != nil || !os.SameFile(original, here) {
				return runRefusal("state-unavailable")
			}
		}
		if p.lane != nil && !p.lane.Owned(ctx) {
			return runRefusal("lane-unavailable")
		}
		hold, err := e.Lanes.TakeCheckout(ctx)
		if err == nil {
			p.hold = hold
			return RunResult{}
		}
		if ctx.Err() != nil || stop() {
			return RunResult{Line: "stop reason=stop-requested"}
		}
		var busy *lanes.BusyError
		if errors.As(err, &busy) {
			p.warn(fmt.Sprintf("checkout-in-use path=%s reason=%s free=%s", busy.Path, busy.Busy.Reason, busy.Busy.Free))
		} else {
			p.warn("checkout-in-use path=" + e.Dir + " reason=unclaimed: its run record cannot be locked or written")
		}
		if !retry {
			return RunResult{Line: "stop action=wait reason=checkout-in-use"}
		}
		if original == nil {
			original, err = os.Stat(e.Dir)
			if err != nil {
				return runRefusal("state-unavailable")
			}
		}
		if err := p.checkoutWait(ctx, e.Env, "checkout-in-use", attempt, stop); err != nil {
			return RunResult{Line: "stop reason=stop-requested"}
		}
	}
}

var (
	errParkPolicy  = errors.New("run policy invalid while parking")
	errLaneRetired = errors.New("lane retired while parked")
)

func parkFailure(err error) bookkeeping.Step {
	switch {
	case errors.Is(err, errParkPolicy):
		return loopError("config-unreadable")
	case errors.Is(err, errLaneRetired):
		return loopStop("action=wait reason=no-free-lane")
	default:
		return loopError("lane-unavailable")
	}
}

// The caller has established a recorded CI deadline and released the issue
// lease. The deadline can cap another reason's wait, not just a ci-pending one.
func parkForRetry(ctx context.Context, e *Engine, a router.Action) (func(context.Context) error, error) {
	p, _ := ctx.Value(checkpointKey{}).(*runProcess)
	if p == nil || p.lane == nil || !p.opt.WaitRetry || p.opt.Refill != "" || p.driver.Detached() || a.Kind != router.Wait || a.Hint == router.HintCIRepeat {
		return nil, nil
	}
	if ctx.Err() != nil || p.driver.StopPending() {
		return nil, context.Canceled
	}
	lane := p.lane
	if p.hold == nil || p.hold.Path != lane.Path || !p.hold.Owns() {
		return nil, errors.New("lost checkout record")
	}
	if err := config.CheckRun(ctx, e.Dir, e.Env); err != nil {
		return nil, errParkPolicy
	}
	given, err := lane.Yield(ctx)
	if err != nil || !given {
		return nil, err
	}
	p.lane = nil
	p.point.WIP = "clean"
	// Publish the private PID record and the watcher's matching worktree
	// before removing the active record. No child runs from the launch root:
	// the engine and its original checkout-bound seal stay together.
	p.park, err = p.origin.ParkRun(ctx)
	if err != nil {
		return nil, err
	}
	if err := p.driver.MoveWorktree(lane.Path, p.park.Path); err != nil {
		return nil, err
	}
	if err := p.hold.Release(ctx); err != nil {
		return nil, err
	}
	p.hold = nil
	return func(ctx context.Context) error {
		return p.resumeLane(ctx, e, lane)
	}, nil
}

func (p *runProcess) resumeLane(ctx context.Context, e *Engine, previous *lanes.Lane) error {
	ctx, cancel := checkoutContext(ctx, p.driver.StopPending)
	defer cancel()
	for attempt := 1; ; attempt++ {
		if ctx.Err() != nil || p.driver.StopPending() {
			return context.Canceled
		}
		if _, err := os.Lstat(previous.Path); errors.Is(err, os.ErrNotExist) {
			return errLaneRetired
		} else if err != nil {
			return err
		}
		reason := "no-free-lane"
		lane, err := previous.Reclaim(ctx)
		var unavailable *lanes.NoLaneError
		if err == nil {
			p.lane = lane
			reason, err = p.resumeCheckout(ctx, e)
			if err != nil || reason == "" {
				return err
			}
			if err := lane.Release(ctx); err != nil {
				return err
			}
			p.lane = nil
		} else if !errors.As(err, &unavailable) {
			return err
		}
		if err := p.checkoutWait(ctx, e.Env, reason, attempt, p.driver.StopPending); err != nil {
			return err
		}
	}
}

// A driver without --lane can win between the claim and the record. Never
// sleep while holding a partial claim; the park record stays until both hold.
func (p *runProcess) resumeCheckout(ctx context.Context, e *Engine) (string, error) {
	hold, err := e.Lanes.TakeCheckout(ctx)
	var busy *lanes.BusyError
	if errors.As(err, &busy) {
		return "checkout-in-use", nil
	}
	if err != nil {
		return "", err
	}
	p.hold = hold
	if hold.Path != p.lane.Path || !hold.Owns() || !p.lane.Owned(ctx) {
		return "", errors.New("lost checkout while resuming")
	}
	if !p.lane.Ready(ctx) {
		if err := hold.Release(ctx); err != nil {
			return "", err
		}
		p.hold = nil
		return "no-free-lane", nil
	}
	if config.CheckRun(ctx, e.Dir, e.Env) != nil {
		return "", errParkPolicy
	}
	if ctx.Err() != nil || p.driver.StopPending() {
		return "", context.Canceled
	}
	if err := p.driver.MoveWorktree(p.park.Path, hold.Path); err != nil {
		return "", err
	}
	if err := p.park.Release(ctx); err != nil {
		return "", err
	}
	p.park = nil
	return "", nil
}

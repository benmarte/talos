package engine

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/projectmap"
	"github.com/benmarte/talos/internal/router"
)

// No provider loads on the reporting path. A routing pass hands its existing
// observation to the map; a completed verdict refreshes only the local page.
func (p *runProcess) refreshMap(ctx context.Context, e *Engine, state *router.State, ending *RunResult) {
	if p.mapOff || p.page.Dir == "" || decisionKey(e.Config, "map.enabled") != "true" || envValue(e.Env, "TALOS_RUN_PID") != strconv.Itoa(os.Getpid()) {
		return
	}
	run := projectmap.Run{PID: os.Getpid(), Started: envValue(e.Env, "TALOS_RUN_STARTED"), Active: ending == nil}
	if ending != nil {
		run.End = ending.Line
	}
	var collect []byte
	if state != nil {
		collect = state.JSON()
	}
	err := projectmap.Update(ctx, p.page.Dir, collect, nil, &run)
	// Never bind a short-lived automatic worktree over a stable checkout.
	if err == nil {
		_, err = projectmap.Publish(ctx, p.root, e.Env, e.Config, false)
	}
	if err != nil && ctx.Err() == nil {
		p.mapOff = true
		p.warn("warn reason=map-failed")
	}
}

func (f *foreground) refreshMap(ctx context.Context, state *router.State) {
	if p, ok := ctx.Value(checkpointKey{}).(*runProcess); ok {
		p.refreshMap(ctx, f.e, state, nil)
	}
}

// redraw draws the page after the `done` of a stage that no run drives, from
// the local records alone. A run redraws after its own.
func (e *Engine) redraw(ctx context.Context) error {
	if envValue(e.Env, "TALOS_RUN_PID") != "" || !e.keepsMap() {
		return nil
	}
	_, err := projectmap.Publish(ctx, e.Dir, e.Env, e.Config, false)
	if errors.Is(err, projectmap.ErrBusy) || err != nil && strings.HasPrefix(err.Error(), mapElsewhere) {
		// Another draw holds the registry, and this page was still written; or
		// the project is registered to another clone, whose page this isn't.
		return nil
	}
	return err
}

// mapElsewhere begins projectmap's refusal to move a registered project to this
// checkout. Only an operator's own `map` may do that, so it is no failed draw.
const mapElsewhere = "registry refused: registered to another checkout"

func (e *Engine) keepsMap() bool {
	return decisionKey(e.Config, "map.enabled") != "false" && envValue(e.Env, "TALOS_RESULT_READONLY") != "1"
}

// Snapshot keeps the state that an operator's `state` or `next` collected, for
// the next draw of the page. It is a record for that page only: whatever goes
// wrong here, the command's own answer stands.
func (e *Engine) Snapshot(ctx context.Context, state *router.State) {
	if state == nil || e.Lanes == nil || !e.keepsMap() {
		return
	}
	dir, err := e.Lanes.StateDir(ctx)
	if err == nil {
		_ = projectmap.Update(ctx, dir, state.JSON(), nil, nil)
	}
}

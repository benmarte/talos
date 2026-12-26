package engine

import (
	"context"
	"os"
	"strconv"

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

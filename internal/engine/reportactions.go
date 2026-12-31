package engine

import (
	"context"

	"github.com/benmarte/talos/internal/analytics"
)

// Hand capabilities to the verb parser, not the other way around. The
// binders do no IO: malformed arguments must not launch models or touch Git.
func (e *Engine) bindReportActions(ctx context.Context, env *analytics.Env) {
	e.bindScore(ctx, env)
	e.bindBench(ctx, env)
	e.bindRetro(ctx, env)
}

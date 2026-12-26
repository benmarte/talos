package engine

import (
	"context"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/review"
)

func reviewOptions(e *Engine) (review.Options, error) {
	pr, err := envNumber(e.Env, "TALOS_PR")
	if err != nil {
		return review.Options{}, err
	}
	return review.Options{
		Client: e.Provider, Pulls: e.Provider, Config: e.Config.Get, Warn: e.Warn,
		ConsolidationOff: consolidationOff(e.Config),
		Dispatch: review.Dispatch{
			PR: pr, Role: envValue(e.Env, "TALOS_ROLE"),
			ID: envValue(e.Env, "TALOS_DISPATCH_ID"), Head: envValue(e.Env, "TALOS_DISPATCH_SHA"),
			Started:       envValue(e.Env, "TALOS_RUN_STARTED") != "",
			ResultContext: envValue(e.Env, "TALOS_RESULT_CONTEXT"),
		},
		ParallelCI: func(ctx context.Context) (bool, error) {
			d, err := resolveDecisions(ctx, e, true, nil)
			return d.ParallelCI, err
		},
		QueueCI: func(ctx context.Context) (string, error) {
			d, err := resolveDecisions(ctx, e, false, nil)
			return d.QueueCI, err
		},
	}, nil
}

// Neither the table default nor a malformed value rejected by Get is an
// explicit opt-out. Only the boolean false in the resolved layer counts.
func consolidationOff(c *config.Config) bool {
	if c.Origin("pipeline.consolidate_roles") == "default" {
		return false
	}
	value, _ := c.Get("pipeline")
	pipeline, _ := value.(map[string]any)
	return pipeline["consolidate_roles"] == false
}

type landingApprovals struct{ gate *review.Gate }

// Landing handles skip-qa on either object and checks the evidence for present
// labels separately. Only PR labels activate stages or satisfy approvals here.
func (a landingApprovals) Missing(ctx context.Context, pr int, head string, prLabels, _ []string) ([]string, error) {
	missing, err := a.gate.MissingApprovals(ctx, pr, prLabels, head)
	if err != nil || len(missing) == 0 {
		return nil, err
	}
	labels := make([]string, len(missing))
	for i, approval := range missing {
		labels[i] = approval.Label
	}
	return labels, nil
}

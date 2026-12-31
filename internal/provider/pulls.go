package provider

import (
	"context"

	"github.com/benmarte/talos/internal/review"
)

var _ review.PullSource = (*Client)(nil)

// Only the selected review adapter may supply evidence for a role waiver.
// Neither a different credential nor a normalized pr-files/view-pr answer is
// a substitute when these GitHub reads fail.
func (c *Client) pullSource(ctx context.Context, pr int) (review.PullSource, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !c.plan.Compatible {
		return nil, failure{2, "reason=" + c.plan.Reason}
	}
	if !github(c.plan.Review) {
		return nil, failure{2, "reason=unsupported-provider"}
	}
	if pr <= 0 {
		return nil, failure{1, "invalid pull request number"}
	}
	a, err := c.adapter(ctx, c.plan.Review, "required-roles")
	if err != nil {
		return nil, err
	}
	source, ok := a.(review.PullSource)
	if !ok {
		return nil, failure{1, "review adapter cannot read raw pull requests"}
	}
	return source, nil
}

// PullFiles reads every page of GitHub file records, including rename sources.
func (c *Client) PullFiles(ctx context.Context, pr int) ([]review.ChangedFile, error) {
	source, err := c.pullSource(ctx, pr)
	if err != nil {
		return nil, err
	}
	return source.PullFiles(ctx, pr)
}

// PullDetail reads fresh head and change metadata after file enumeration.
func (c *Client) PullDetail(ctx context.Context, pr int) (review.PullDetail, error) {
	source, err := c.pullSource(ctx, pr)
	if err != nil {
		return review.PullDetail{}, err
	}
	return source.PullDetail(ctx, pr)
}

package control

import (
	"context"
	"fmt"

	"github.com/benmarte/talos/internal/lanes"
)

// brief reads the developer brief of an issue in the checkout of the command for
// the handoff page. The page does not ask the provider, so the spec and the base
// of the brief are not compared here; the next developer prompt does that.
func (c CLI) brief(ctx context.Context) func(int) Brief {
	repo, err := lanes.Open(ctx, c.Dir, lanes.Options{})
	return func(issue int) Brief {
		if err != nil {
			return Brief{Reason: "none"}
		}
		h, why := repo.ReadBrief(ctx, issue, lanes.BriefNow{})
		if why != "" {
			return Brief{Reason: why}
		}
		b := Brief{WIP: h.WIP.Status, Evidence: "none recorded", Pending: h.Pending, Next: h.NextStep}
		if h.WIP.Status == lanes.WIPSaved {
			b.WIP += " " + h.WIP.Ref + " " + h.WIP.Commit
		}
		if n := len(h.Verified); n > 0 {
			b.Evidence = fmt.Sprintf("AC%d: %s", h.Verified[n-1].Criterion, h.Verified[n-1].Check)
		}
		if b.Pending == "" {
			b.Pending = "none recorded"
		}
		return b
	}
}

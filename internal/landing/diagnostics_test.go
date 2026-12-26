package landing

import (
	"context"
	"strings"
	"testing"
)

const deletionNotice = "pipeline-vcs: merge-pr: PR #12 merged, but its branch 'topic/fix' could not be deleted"

type noticeClient struct {
	*world
	attempt context.Context
}

func (c *noticeClient) Do(ctx context.Context, verb string, args []string, stdin []byte) ([]byte, error) {
	snapshot, guarded := SnapshotFrom(ctx)
	if verb == "merge-pr" && guarded && snapshot.Issue == 9 {
		c.attempt = ctx
		for _, line := range []string{
			"secret " + deletionNotice,
			deletionNotice + "\nsecret",
			strings.Replace(deletionNotice, "#12", "#13", 1),
			strings.Replace(deletionNotice, "topic/fix", "bad\nref", 1),
			strings.Replace(deletionNotice, "topic/fix", strings.Repeat("x", 4096), 1),
		} {
			if ReportDiagnostic(ctx, line) {
				c.t.Fatal("accepted unrelated or malformed diagnostic")
			}
		}
		if !ReportDiagnostic(ctx, deletionNotice) {
			c.t.Fatal("guarded merge lost its branch warning")
		}
	} else if ReportDiagnostic(ctx, deletionNotice) {
		c.t.Fatalf("accepted merge diagnostic during %s", verb)
	}
	return c.world.Do(ctx, verb, args, stdin)
}

func TestMergeBranchLeftDiagnostic(t *testing.T) {
	w := newWorld(t)
	w.set("merge-pr", "Merged PR #12")
	client := &noticeClient{world: w}
	s := w.service()
	s.opt.Client = client
	res, err := s.Land(context.Background(), authorize(t, grant()), 0, false)
	if err != nil || res.Outcome != OutcomeLanded || len(res.Warnings) != 1 {
		t.Fatalf("landing: %+v, %v", res, err)
	}
	if got := res.Warnings[0]; got.Reason != "branch-left" || got.Issue != 9 || got.Detail != "topic/fix" {
		t.Fatalf("warning: %+v", got)
	}
	if client.attempt == nil || ReportDiagnostic(client.attempt, deletionNotice) {
		t.Fatal("expected a completed guarded attempt")
	}
}

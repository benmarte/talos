package queue

import (
	"context"
	"strings"
	"testing"
)

// #1766: a member that Options.Held names (a developer question on its PR) is
// not cut or landed, keeps its marker, and the members it does not hold land.

func TestHeldMemberIsSkippedAndItsSiblingsLand(t *testing.T) {
	f := newFixture(t)
	f.pr(11, "a11.txt", "x\n")
	f.pr(12, "a12.txt", "x\n")
	f.pr(13, "a13.txt", "x\n")
	asked := map[int]int{}
	f.opt.Held = func(_ context.Context, pr, issue int) string {
		if issue != pr+30 {
			t.Errorf("pr %d asked with issue %d", pr, issue)
		}
		asked[pr]++
		if pr == 12 {
			return "developer-question"
		}
		return ""
	}
	queued := f.prs[1].body
	res := f.run()
	wantLines(t, res, "skipped=12 reason=developer-question")
	wantPRs(t, "merged", res.Merged, 11, 13)
	if asked[11] == 0 || asked[12] == 0 || asked[13] == 0 {
		t.Errorf("not every member was asked: %v", asked)
	}
	if a, b := queuedLineRE.FindString(strings.Split(queued, "\n")[2]), strings.Split(f.prs[1].body, "\n")[2]; a != b {
		t.Errorf("the held one lost its place: %q", b)
	}
}

// A question that comes up after the cut, while the candidate is checked,
// still holds the member: nothing lands from that candidate, and the drain
// lands the others without it.
func TestMemberHeldAfterTheCutDoesNotLand(t *testing.T) {
	f := newFixture(t)
	f.pr(11, "a11.txt", "x\n")
	f.pr(12, "a12.txt", "x\n")
	f.pr(13, "a13.txt", "x\n")
	asked := 0
	f.opt.Held = func(_ context.Context, pr, _ int) string {
		if pr != 12 {
			return ""
		}
		if asked++; asked > 1 {
			return "developer-question"
		}
		return ""
	}
	res := f.run()
	wantLines(t, res, "skipped=12 reason=developer-question")
	wantPRs(t, "merged", res.Merged, 11, 13)
}

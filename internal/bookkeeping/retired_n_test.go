package bookkeeping

import (
	"context"
	"strings"
	"testing"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// the run driver's verdict reading (tests/retired-audit.tsv names each one),
// with the same inputs and expected outcomes.

// test-talos-run-fix-rounds.sh (i1b, #647): a fix-round developer whose report
// has no PR link is PR_OPENED only when the PR head moved. An unmoved head, an
// explicit BLOCKED: line and an unreadable head after the dispatch stay
// blocked.
func TestRetiredN_LinklessFixRoundNeedsAMovedHead(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name, message string
		head          func(w *world)
		want          string
	}{
		{"moved head", "All done.", func(w *world) { w.say("pr-head", headB) }, "PR_OPENED"},
		{"unmoved head", "All done.", func(w *world) { w.say("pr-head", headA) }, "BLOCKED"},
		{"explicit block over a moved head", "BLOCKED: cannot", func(w *world) { w.say("pr-head", headB) }, "BLOCKED"},
		{"unreadable head", "All done.", func(w *world) { w.refuse("pr-head", 1, "boom") }, "BLOCKED"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			c.head(w)
			run := StageRun{Role: "developer", Shape: "fix-round", Issue: 42, PR: 57, HeadBefore: headA, Message: []byte(c.message)}
			if o := w.keeper(t).Resolve(ctx, run); o.Verdict != c.want {
				t.Errorf("verdict %q, want %q (%+v)", o.Verdict, c.want, o)
			}
		})
	}
}

// test-talos-run-merge-conflict-850.sh AC1 (#850, #1688): a merge gate's
// redispatch reason=merge-conflict is one developer merge-base round on the
// open PR. Its prior summary says the PR conflicts with the base and names each
// conflicting path; it carries no QA report.
func TestRetiredN_MergeConflictIsADeveloperRound(t *testing.T) {
	w := newWorld(t)
	w.say("conflict-files", "scripts/talos.sh\nREADME.md\n")
	s := w.keeper(t).ConflictRound(context.Background(), 12, 9)
	if s.Kind != StepRound || s.Round == nil {
		t.Fatalf("step %+v, want a round", s)
	}
	r := s.Round
	if r.Stage != "developer" || !r.Conflict || r.PR != 12 || r.Issue != 9 {
		t.Errorf("round %+v, want the developer's conflict round on PR 12", r)
	}
	text := string(r.Summary)
	for _, want := range []string{"conflicts with the base", "- scripts/talos.sh\n", "- README.md\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("summary %q lacks %q", text, want)
		}
	}
	if strings.Contains(text, "qa findings:") {
		t.Errorf("a merge-gate conflict round carries a QA report: %q", text)
	}
	if w.calls("record-attempt") != 0 || w.calls("merge-pr") != 0 {
		t.Errorf("the round wrote before its gate: %q", w.journal)
	}
}

// test-talos-run-fix-rounds.sh (i1c, #656): a first-round developer whose
// report has no PR link is PR_OPENED with the lowest PR that was not open before
// the dispatch. A PR already open before never counts, and a find-pr that fails
// or does not parse, or a list before the dispatch that could not be read,
// applies no override. A fix-round developer never asks find-pr.
func TestRetiredN_LinklessFirstRoundNeedsANewPR(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		before []int
		known  bool
		after  func(w *world)
		want   string
		pr     int
	}{
		{"two new PRs: the lowest", nil, true, func(w *world) { w.say("find-pr", "{\"number\":14}\n{\"number\":13}") }, "PR_OPENED", 13},
		{"no new PR", nil, true, func(w *world) { w.say("find-pr", "") }, "BLOCKED", 0},
		{"open before the dispatch", []int{13}, true, func(w *world) { w.say("find-pr", "{\"number\":13}") }, "BLOCKED", 0},
		{"find-pr fails", nil, true, func(w *world) { w.refuse("find-pr", 1, "boom") }, "BLOCKED", 0},
		{"find-pr does not parse", nil, true, func(w *world) { w.say("find-pr", "not json") }, "BLOCKED", 0},
		{"unreadable before", nil, false, func(w *world) { w.say("find-pr", "{\"number\":13}") }, "BLOCKED", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			c.after(w)
			run := StageRun{Role: "developer", Issue: 9, Message: []byte("All done."), OpenBefore: c.before, OpenKnown: c.known}
			o := w.keeper(t).Resolve(ctx, run)
			if o.Verdict != c.want || c.pr != 0 && o.PR != c.pr {
				t.Errorf("verdict %q pr %d, want %q pr %d", o.Verdict, o.PR, c.want, c.pr)
			}
			if !c.known && w.calls("find-pr") != 0 {
				t.Errorf("find-pr asked although nothing could be proven new: %q", w.journal)
			}
		})
	}
	w := newWorld(t)
	w.say("pr-head", headB)
	w.keeper(t).Resolve(ctx, StageRun{Role: "developer", Shape: "fix-round", Issue: 9, PR: 12, HeadBefore: headA, Message: []byte("All done.")})
	if n := w.calls("find-pr"); n != 0 {
		t.Errorf("a fix-round developer asked find-pr %d times", n)
	}
}

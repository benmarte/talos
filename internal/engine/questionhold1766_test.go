package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/queue"
	"github.com/benmarte/talos/internal/router"
)

// #1766: a developer question holds its PR outside the foreground too: the
// queue lander sends nothing for it and lands the PRs it does not hold, and
// `talos next` answers an owner wait the LLM orchestrator cannot route past,
// writing nothing. The state the stop left behind is all it takes: no label,
// and approvals current on the unchanged head.

func writeHold(t *testing.T, dir, name, text string) []byte {
	t.Helper()
	path := filepath.Join(dir, name)
	if text == "" {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		return nil
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return []byte(text)
}

func wantHoldUnchanged(t *testing.T, dir, name string, want []byte) {
	t.Helper()
	if want == nil {
		return
	}
	got, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil || string(got) != string(want) {
		t.Fatalf("hold %s changed: %q %v, want %q", name, got, err, want)
	}
}

func TestQueueLanderHoldsAMemberWithADeveloperQuestion(t *testing.T) {
	for _, tc := range []struct{ name, file, text string }{
		{"owed", "talos-owner-question.9", "owed\n12\n"},
		{"asked", "talos-owner-question.9", "asked\n12\n"},
		{"taken", "talos-owner-question.9", "taken\n12\n"},
		{"pr not known yet", "talos-owner-question.9", "owed\n0\n"},
		{"unreadable", "talos-owner-question.9", ""},
		{"asked under another issue", "talos-owner-question.5", "asked\n12\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j, q, _ := newQueueJournal(t)
			ctx, m := t.Context(), j.member
			if _, err := q.Recover(ctx, m.Base, m.Lock); err != nil {
				t.Fatal(err)
			}
			kept := writeHold(t, j.dir, tc.file, tc.text)
			got := q.Land(ctx, m)
			if got.Outcome != queue.LandHeld || got.Reason != bookkeeping.HoldQuestion || j.sends != 0 || j.checks != 0 {
				t.Fatalf("held member landed: %+v sends=%d checks=%d", got, j.sends, j.checks)
			}
			// A second pass after a restart reads the same hold.
			if again := q.Land(ctx, m); again.Outcome != queue.LandHeld || j.sends != 0 {
				t.Fatalf("second pass: %+v sends=%d", again, j.sends)
			}
			wantHoldUnchanged(t, j.dir, tc.file, kept)
		})
	}
}

func TestQueueLanderLandsAMemberTheQuestionDoesNotHold(t *testing.T) {
	for _, tc := range []struct{ name, file, text string }{
		{"another PR of the issue", "talos-owner-question.9", "asked\n13\n"},
		{"a sibling issue", "talos-owner-question.5", "asked\n99\n"},
		{"a sibling issue unreadable", "talos-owner-question.5", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j, q, _ := newQueueJournal(t)
			ctx, m := t.Context(), j.member
			j.dirty, j.mergeCommit = true, strings.Repeat("e", 40)
			if _, err := q.Recover(ctx, m.Base, m.Lock); err != nil {
				t.Fatal(err)
			}
			writeHold(t, j.dir, tc.file, tc.text)
			if got := q.Land(ctx, m); got.Outcome != queue.LandLanded || j.sends != 1 {
				t.Fatalf("unaffected member held: %+v sends=%d", got, j.sends)
			}
		})
	}
}

// nextHoldEngine routes issue 7 to its developer with nothing else in the way,
// and records every provider verb it is asked for.
func nextHoldEngine(t *testing.T, replies routeReplies) (*Engine, *leases.Store, *[]string) {
	t.Helper()
	const policy = `{"base_branch":"stable","identity":{"name":"Alice"},"pipeline":{"stages":["validator","developer"],"stage_when":{"validator":["labels:triage"]}}}`
	e, store := leaseEngine(t, policy)
	var verbs []string
	nextGate(t, e, nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
		verbs = append(verbs, verb)
		return replies.Do(t.Context(), verb, args, body)
	}))
	return e, store, &verbs
}

// wantNoWrites fails on a write verb. Reads such as list-assignees and
// issue-assignees are not writes (provider readOnly).
func wantNoWrites(t *testing.T, verbs []string) {
	t.Helper()
	for _, v := range verbs {
		switch {
		case strings.HasPrefix(v, "comment"), strings.HasPrefix(v, "label"), strings.HasPrefix(v, "assign-"), strings.HasPrefix(v, "unassign-"),
			strings.HasPrefix(v, "mark-"), strings.HasPrefix(v, "post-"), strings.HasPrefix(v, "upsert"),
			strings.HasPrefix(v, "merge"), strings.HasPrefix(v, "enqueue"), v == "draft-pr", v == "ready-pr", v == "record-attempt":
			t.Fatalf("next wrote %q under the hold: %v", v, verbs)
		}
	}
}

func TestNextAnswersAHeldIssueAsAnOwnerWaitAndWritesNothing(t *testing.T) {
	for _, state := range []string{"owed\n12\n", "asked\n12\n", "taken\n12\n", "owed\n0\n"} {
		t.Run(strings.SplitN(state, "\n", 2)[0], func(t *testing.T) {
			e, store, verbs := nextHoldEngine(t, routeReplies{
				"list-prs":              `[]`,
				"list-issues --issue 7": `[{"number":7,"labels":[{"name":"pipeline:ready"}],"assignees":[{"login":"alice"}]}]`,
				"view-issue 7":          `{"number":7,"state":"open","labels":[{"name":"pipeline:ready"}],"body":"triage"}`,
				"view-issue 7 --spec":   `{"number":7,"labels":[],"body":"triage","comments":[]}`,
			})
			common := filepath.Dir(store.Path())
			kept := writeHold(t, common, "talos-owner-question.7", state)
			for range 2 { // the same answer again after a restart
				r, err := e.TakeNext(t.Context(), store, 7)
				if err != nil || r.Stop != nil || r.Action.Kind != router.Wait || r.Action.Reason != router.WaitOwner ||
					r.Action.Issue != 7 || r.Action.Hint != bookkeeping.HoldQuestion {
					t.Fatalf("routed past the hold: %s %v", r.String(), err)
				}
			}
			wantLease(t, store, leases.StateFree)
			wantNoWrites(t, *verbs)
			wantHoldUnchanged(t, common, "talos-owner-question.7", kept)
		})
	}
}

func TestNextStopsOnAnUnreadableHold(t *testing.T) {
	e, store, verbs := nextHoldEngine(t, routeReplies{
		"list-prs":              `[]`,
		"list-issues --issue 7": `[{"number":7,"labels":[{"name":"pipeline:ready"}],"assignees":[{"login":"alice"}]}]`,
		"view-issue 7":          `{"number":7,"state":"open","labels":[{"name":"pipeline:ready"}],"body":"triage"}`,
		"view-issue 7 --spec":   `{"number":7,"labels":[],"body":"triage","comments":[]}`,
	})
	writeHold(t, filepath.Dir(store.Path()), "talos-owner-question.7", "")
	r, err := e.TakeNext(t.Context(), store, 7)
	if err != nil || r.Stop == nil || r.Stop.Reason != router.StopStateUnavailable || !strings.Contains(r.String(), "detail=owner-question-state") {
		t.Fatalf("unreadable hold not held: %s %v", r.String(), err)
	}
	wantLease(t, store, leases.StateFree)
	wantNoWrites(t, *verbs)
}

// Without a hold the same fixture dispatches the developer: the tests above
// are not passing on a route that never was.
func TestNextWithoutAHoldStillDispatches(t *testing.T) {
	e, store, _ := nextHoldEngine(t, routeReplies{
		"list-prs":              `[]`,
		"list-issues --issue 7": `[{"number":7,"labels":[{"name":"pipeline:ready"}],"assignees":[{"login":"alice"}]}]`,
		"view-issue 7":          `{"number":7,"state":"open","labels":[{"name":"pipeline:ready"}],"body":"triage"}`,
		"view-issue 7 --spec":   `{"number":7,"labels":[],"body":"triage","comments":[]}`,
	})
	writeHold(t, filepath.Dir(store.Path()), "talos-owner-question.8", "asked\n12\n") // a sibling's
	r, err := e.TakeNext(t.Context(), store, 7)
	if err != nil || r.Action.Kind != router.Dispatch || r.Action.Issue != 7 {
		t.Fatalf("no dispatch without a hold: %s %v", r.String(), err)
	}
}

// A queue-wide next holds only the held issue: a sibling is dispatched, and
// with nothing else to do the held one is named as the owner wait.
func TestNextHoldsOnlyItsIssueInAQueueWideNext(t *testing.T) {
	ready := func(n string) string {
		return `{"number":` + n + `,"title":"t","labels":[{"name":"pipeline:ready"}],"assignees":[{"login":"alice"}]}`
	}
	replies := func(issues ...string) routeReplies {
		r := routeReplies{"list-prs": `[]`, "list-needs-owner --json": `[]`, "current-user": "bot"}
		var list, assignees []string
		for _, n := range issues {
			list = append(list, ready(n))
			assignees = append(assignees, `"`+n+`":["alice"]`)
			r["list-issues --issue "+n] = `[` + ready(n) + `]`
			r["list-needs-owner --issue "+n+" --json"] = `[]`
			r["view-issue "+n] = `{"number":` + n + `,"state":"open","labels":[{"name":"pipeline:ready"}],"body":"triage"}`
			r["view-issue "+n+" --spec"] = `{"number":` + n + `,"labels":[],"body":"triage","comments":[]}`
		}
		r["list-issues"] = `[` + strings.Join(list, ",") + `]`
		r["list-assignees"] = `{` + strings.Join(assignees, ",") + `}`
		return r
	}
	t.Run("sibling", func(t *testing.T) {
		e, store, verbs := nextHoldEngine(t, replies("7", "8"))
		kept := writeHold(t, filepath.Dir(store.Path()), "talos-owner-question.7", "asked\n12\n")
		r, err := e.TakeNext(t.Context(), store, 0)
		if err != nil || r.Action.Kind != router.Dispatch || r.Action.Issue != 8 {
			t.Fatalf("the sibling was not routed: %s %v", r.String(), err)
		}
		wantLease(t, store, leases.StateFree) // issue 7's
		for _, v := range *verbs {
			if strings.HasPrefix(v, "assign-") || strings.HasPrefix(v, "unassign-") || strings.HasPrefix(v, "label") || strings.HasPrefix(v, "comment") {
				t.Fatalf("next wrote %q: %v", v, *verbs)
			}
		}
		wantHoldUnchanged(t, filepath.Dir(store.Path()), "talos-owner-question.7", kept)
	})
	t.Run("alone", func(t *testing.T) {
		e, store, verbs := nextHoldEngine(t, replies("7"))
		writeHold(t, filepath.Dir(store.Path()), "talos-owner-question.7", "owed\n0\n")
		r, err := e.TakeNext(t.Context(), store, 0)
		if err != nil || r.Action.Kind != router.Wait || r.Action.Reason != router.WaitOwner || r.Action.Issue != 7 ||
			r.Action.Hint != bookkeeping.HoldQuestion {
			t.Fatalf("the held issue was not named: %s %v", r.String(), err)
		}
		wantLease(t, store, leases.StateFree)
		wantNoWrites(t, *verbs)
	})
}

func TestNextHoldDecision(t *testing.T) {
	dir := t.TempDir()
	writeHold(t, dir, "talos-owner-question.7", "asked\n12\n")
	for _, tc := range []struct {
		name  string
		holds bool
		a     router.Action
		want  string
	}{
		{"merge", true, router.Action{Kind: router.Merge, Issue: 7, PR: 12}, "action=wait reason=owner issue=7 pr=12 on=pr hint=developer-question"},
		{"qa", true, router.Action{Kind: router.Dispatch, Stage: "qa", Issue: 7, PR: 12}, "action=wait reason=owner issue=7 pr=12 on=pr hint=developer-question"},
		{"developer", true, router.Action{Kind: router.Dispatch, Stage: router.StageDeveloper, Issue: 7, PR: 12}, "action=wait reason=owner issue=7 pr=12 on=pr hint=developer-question"},
		{"ready step", true, router.Action{Kind: router.Wait, Reason: router.WaitDraft, Issue: 7, PR: 12}, "action=wait reason=owner issue=7 pr=12 on=pr hint=developer-question"},
		{"human merge", true, router.Action{Kind: router.Wait, Reason: router.WaitHumanMerge, Issue: 7, PR: 12}, "action=wait reason=owner issue=7 pr=12 on=pr hint=developer-question"},
		{"another PR", true, router.Action{Kind: router.Merge, Issue: 7, PR: 13}, ""},
		{"a sibling", true, router.Action{Kind: router.Merge, Issue: 8, PR: 20}, ""},
		{"foreground", false, router.Action{Kind: router.Merge, Issue: 7, PR: 12}, ""},
	} {
		r, ok := nextHold(tc.holds, dir, tc.a)
		got := ""
		if ok {
			got = r.String()
		}
		if got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	writeHold(t, dir, "talos-owner-question.9", "")
	if r, ok := nextHold(true, dir, router.Action{Kind: router.Merge, Issue: 9, PR: 30}); !ok || r.Stop == nil || r.Stop.Reason != router.StopStateUnavailable {
		t.Errorf("unreadable: %+v %v", r, ok)
	}
}

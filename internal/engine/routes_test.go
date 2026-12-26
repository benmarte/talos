package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/review"
	"github.com/benmarte/talos/internal/router"
)

type routeReplies map[string]string

func (replies routeReplies) Do(_ context.Context, verb string, args []string, _ []byte) ([]byte, error) {
	out, ok := replies[strings.TrimSpace(verb+" "+strings.Join(args, " "))]
	if !ok {
		return nil, &review.ExitError{Code: 4}
	}
	return []byte(out), nil
}

func TestScopedStateAndStageConditions(t *testing.T) {
	ctx := t.Context()
	e := openEngine(t, t.TempDir(), `{
		"base_branch":"stable", "identity":{"name":"Alice"},
		"pipeline":{"stages":["validator","developer"],"stage_when":{"validator":["labels:triage"]}}
	}`, nil)
	replies := routeReplies{
		"list-prs": `[
			{"number":20,"headRefName":"feat/issue-7-fork","baseRefName":"stable","isCrossRepository":true,"labels":[{"name":"triage"}]},
			{"number":21,"headRefName":"fix/issue-7-old","baseRefName":"main","isCrossRepository":false},
			{"number":22,"headRefName":"feat/issue-8-other","baseRefName":"stable","isCrossRepository":false}]`,
		"list-issues --issue 7": `[{"number":7,"labels":[{"name":"pipeline:ready"}],"assignees":[{"login":"alice"}]}]`,
		"view-issue 7":          `{"number":7,"state":"open","labels":[{"name":"pipeline:ready"}],"body":"triage"}`,
	}
	gate, err := review.NewGate(review.Options{Client: replies, Config: e.Config.Get})
	if err != nil {
		t.Fatal(err)
	}
	e.Gate = gate
	s, err := e.Collect(ctx, 7)
	if err != nil || !slices.Equal(s.Queued, []int{7}) || s.Me != "Alice" || len(s.PRs) != 0 || s.Ignored != 1 {
		t.Fatalf("unsafe collect: %+v, %v", s, err)
	}
	result, err := e.Next(ctx, s, 7, nil)
	if err != nil || result.Action.Stage != router.StageDeveloper || result.Action.Issue != 7 {
		t.Fatalf("body text counted as a label: %s, %v", result.String(), err)
	}
	result, err = e.Next(ctx, s, 0, nil)
	if err != nil || result.Stop == nil || result.Stop.Reason != router.StopStateUnavailable {
		t.Fatalf("incomplete state used for an unscoped walk: %s, %v", result.String(), err)
	}
	replies["list-issues --issue 7"] = `[{"number":7,"labels":[{"name":"pipeline:ready"}],"assignees":[]}]`
	// Claim filtering removes the issue before the owner-label shortcut.
	s, err = e.Collect(ctx, 7)
	if stop := router.StopFor(err); s != nil || stop == nil || stop.Detail != "list-needs-owner:failed" {
		t.Fatalf("failed scoped and fallback owner reads returned state: %+v, %v", s, err)
	}
	replies["list-needs-owner --issue 7 --json"] = `[]`
	s, err = e.Collect(ctx, 7)
	if err != nil || len(s.Queued) != 0 || !slices.Equal(s.Unassigned, []int{7}) {
		t.Fatalf("unassigned item offered as work: %+v, %v", s, err)
	}
}

func TestUnknownOperatorStopsBeforeUnfilteredRead(t *testing.T) {
	e := openEngine(t, t.TempDir(), `{}`, nil)
	gate, err := review.NewGate(review.Options{Client: routeReplies{
		"list-prs":                `[]`,
		"list-issues":             `[{"number":7,"labels":[{"name":"pipeline:ready"}]}]`,
		"list-needs-owner --json": `[]`,
	}, Config: e.Config.Get})
	if err != nil {
		t.Fatal(err)
	}
	e.Gate = gate
	s, err := e.Collect(t.Context(), 0)
	if stop := router.StopFor(err); s != nil || stop == nil || stop.Detail != "current-user:failed" {
		t.Fatalf("missing identity broadened operator scope: %+v, %v", s, err)
	}
}

func TestPMGateDoesNotRequireABaseForTriage(t *testing.T) {
	e := openEngine(t, t.TempDir(), `{"roles":{"designer":true},"design":{"approval":"pm"}}`, nil)
	gate, err := review.NewGate(review.Options{Client: routeReplies{
		"view-issue 7": `{"number":7,"state":"open","labels":[{"name":"pipeline:ready"}]}`,
	}, Config: e.Config.Get})
	if err != nil {
		t.Fatal(err)
	}
	e.Gate = gate
	result, err := e.Next(t.Context(), &router.State{Queued: []int{7}}, 7, nil)
	if err != nil || result.Action.Stage != router.StageValidator {
		t.Fatalf("unrelated design evidence blocked triage: %s, %v", result.String(), err)
	}
}

func TestRoutingCapacity(t *testing.T) {
	s := &router.State{PRs: []router.PR{{N: 20, Issue: 7, Stage: router.StageReviewer}}}
	for _, slots := range []string{"", `{"cpu":0,"cpu":1}`, `{"cpu":0}`} {
		e := openEngine(t, t.TempDir(), `{}`, nil, "TALOS_RESOURCE_SLOTS="+slots)
		result, err := e.Next(t.Context(), s, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		if slots == `{"cpu":0}` {
			if result.Action.Reason != router.WaitCap || result.Action.Hint != "resource:cpu" {
				t.Fatalf("exhausted capacity: %s", result.String())
			}
		} else if result.Stop == nil || result.Stop.Reason != router.StopStateUnavailable {
			t.Fatalf("invalid capacity %q: %s", slots, result.String())
		}
	}
	e := openEngine(t, t.TempDir(), `{"issues":{"max_parallel":1}}`, nil)
	result, err := e.Next(t.Context(), s, 0, func(o *router.RouteOptions) { o.Leased = []int{8} })
	if err != nil || result.Action.Reason != router.WaitCap || !slices.Equal(result.Action.Held, []int{8}) {
		t.Fatalf("driver's lease ignored: %s, %v", result.String(), err)
	}
}

func TestCIParkingAcrossDecisions(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	engineFile(t, dir, ".git/HEAD", "ref: refs/heads/topic\n")
	for _, name := range []string{"objects", "refs"} {
		if err := os.Mkdir(filepath.Join(dir, ".git", name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	e := openEngine(t, dir, `{"base_branch":"stable"}`, nil, "TALOS_NOW=1000")
	ci, err := e.ciRun(ctx, "pr")
	if err != nil || ci == nil {
		t.Fatalf("unavailable CI state: %v", err)
	}
	head := strings.Repeat("a", 40)
	if err := ci.Park(20, 7, head, "merge"); err != nil {
		t.Fatal(err)
	}
	s := &router.State{PRs: []router.PR{{N: 20, Issue: 7, Stage: router.PRMerge, Head: head}}}
	result, err := e.Next(ctx, s, 0, nil)
	if err != nil || result.Action.Reason != router.WaitCI || s.PRs[0].Stage != router.PRMerge {
		t.Fatalf("parked merge: %s, %v", result.String(), err)
	}
	e = openEngine(t, dir, `{"base_branch":"main"}`, nil, "TALOS_NOW=1001")
	result, err = e.Next(ctx, s, 0, nil)
	if err != nil || result.Action.Kind != router.Merge || result.Due != nil {
		t.Fatalf("wait leaked across bases: %s, %v", result.String(), err)
	}
	e = openEngine(t, dir, `{"base_branch":"stable"}`, nil, "TALOS_NOW=1060")
	result, err = e.Next(ctx, s, 0, nil)
	if err != nil || result.Action.Kind != router.Merge || result.Due == nil || result.Due.Head != head {
		t.Fatalf("due result missing evidence: %+v, %v", result, err)
	}
}

func TestFileModeKeepsManualPrompts(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	engineFile(t, dir, "templates/prompts/validator.md", "untrusted override")
	e := openEngine(t, dir, `{"vcs":{"provider":"file"},"base_branch":"stable"}`, nil)
	state, err := e.Collect(ctx, 0)
	if stop := router.StopFor(err); state != nil || stop == nil || stop.Detail != "list-prs:invalid" {
		t.Fatalf("plan treated as hosted state: %+v, %v", state, err)
	}
	task, err := e.Render(ctx, prompt.Request{Role: "validator", Issue: 3})
	if err != nil {
		t.Fatal(err)
	}
	text := string(task.Prompt)
	if !strings.Contains(text, "Issue #3") || !strings.Contains(text, "Base branch: stable") || !strings.Contains(text, "VCS provider: file") || strings.Contains(text, "untrusted override") {
		t.Fatalf("unexpected file prompt: %s", text)
	}
}

func TestRenderUsesEffectiveQAPolicy(t *testing.T) {
	e := openEngine(t, t.TempDir(), `{"merge":{"required_checks":["unit"]}}`, nil, "TALOS_RUN_QUEUE_CI=candidate")
	pin := prompt.Dispatch{ID: "1-2-3", SHA: strings.Repeat("a", 40)}
	result, err := e.Render(t.Context(), prompt.Request{Role: "qa", Issue: 3, PR: 4, Dispatch: pin})
	if err != nil {
		t.Fatal(err)
	}
	if result.Dispatch != pin || result.Inline || !strings.Contains(string(result.Prompt), "Merge-queue candidate gate") {
		t.Fatalf("wrong QA scope or lost pin: %+v", result)
	}
}

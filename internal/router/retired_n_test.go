package router

import (
	"strings"
	"testing"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// the issue side of `next` (tests/retired-audit.tsv names each one), with the
// same inputs and expected outcomes.

// test-talos-next.sh #601 AC9: untargeted `next` picks among in-flight and
// ready issues in one order: priority (p0, p1, p2, then unlabelled or out of
// range), then in flight before ready, then the issue number.
func TestRetiredN_InflightAndReadyShareOneOrder(t *testing.T) {
	const ready, confirmed, dev = ReadyLabel, ConfirmedLabel, DevLabel
	for _, c := range []struct {
		name     string
		inflight []int
		queued   []int
		priority map[int]int
		issues   []testIssue
		want     string
	}{
		{"in-flight p0 before a lower-numbered ready p0", []int{30}, []int{20}, map[int]int{20: 0, 30: 0},
			[]testIssue{issue(30, confirmed, "p0"), issue(20, ready, "p0")}, "action=dispatch stage=pm issue=30"},
		{"ready p0 before an in-flight p2", []int{10}, []int{40}, map[int]int{10: 2, 40: 0},
			[]testIssue{issue(40, ready, "p0"), issue(10, dev, "p2")}, "action=dispatch stage=validator issue=40"},
		{"unlabelled in-flight before a lower-numbered unlabelled ready", []int{31}, []int{21}, nil,
			[]testIssue{issue(31, confirmed), issue(21, ready)}, "action=dispatch stage=pm issue=31"},
		{"ready p1 before in-flight p2 and unlabelled", []int{51, 52}, []int{50}, map[int]int{50: 1, 51: 2},
			[]testIssue{issue(50, ready, "p1"), issue(51, dev, "p2"), issue(52, dev)}, "action=dispatch stage=validator issue=50"},
		{"in-flight p2 before unlabelled in-flight", []int{51, 52}, nil, map[int]int{51: 2},
			[]testIssue{issue(51, dev, "p2"), issue(52, dev)}, "action=dispatch stage=developer issue=51"},
		{"same priority and state: lower number first", []int{53, 52}, nil, nil,
			[]testIssue{issue(53, dev), issue(52, dev)}, "action=dispatch stage=developer issue=52"},
		{"a priority outside 0-2 is unlabelled", []int{52}, []int{21}, map[int]int{52: 7},
			[]testIssue{issue(52, dev), issue(21, ready)}, "action=dispatch stage=developer issue=52"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := runIssueCase(t, issueCase{
				state:  State{Inflight: c.inflight, Queued: c.queued, Priority: c.priority},
				issues: c.issues, roles: "validator,pm", max: "1",
			})
			if got[1] != "out: "+c.want {
				t.Errorf("got %s, want %s", got[1], c.want)
			}
		})
	}
}

// test-threat-crlf-1099.sh AC1/AC3: line endings never decide whether a spec
// has a threat model. A `## Threat model` heading ending in CRLF, as the last
// line or with blanks or text below it, routes a risk-area issue to the
// developer, as an LF heading does; without the heading it goes to the threat
// stage.
func TestRetiredN_CRLFThreatHeadingCounts(t *testing.T) {
	for _, c := range []struct{ name, spec, want string }{
		{"LF", "spec\n## Threat model\nok", "action=dispatch stage=developer issue=3"},
		{"CRLF last line", "spec\r\n## Threat model\r\n", "action=dispatch stage=developer issue=3"},
		{"CRLF with text below", "spec\r\n## Threat model\r\n\r\nAttacker: none\r\n", "action=dispatch stage=developer issue=3"},
		{"no heading", "spec\r\nno model\r\n", "action=dispatch stage=threat issue=3"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := runIssueCase(t, issueCase{
				issue: "3", issues: []testIssue{issue(3, DevLabel).text("touches auth code").said(c.spec)}, risk: "auth",
				files: map[string]string{"read-attempt.3.json": "stage= count=0 total=0"},
			})
			if got[1] != "out: "+c.want {
				t.Errorf("got %s, want %s", got[1], c.want)
			}
		})
	}
}

// test-threat-model.sh AC1/AC4 (#837): a risk area named only in the issue
// title routes to the threat stage, and so does a pipeline:confirmed issue
// whose PM is skipped for a usable spec; with no area named it keeps the
// developer route.
func TestRetiredN_ThreatStageBeforeTheDeveloper(t *testing.T) {
	for _, c := range []struct {
		name string
		c    issueCase
		want string
	}{
		{"area in a confirmed body, PM skipped", issueCase{
			issue: "22", issues: []testIssue{issue(22, ConfirmedLabel).text("touches AUTH code").said("spec")}, risk: "auth",
			roles: "pm", pmSkip: true, files: map[string]string{"has-spec.22.rc": "0", "read-attempt.22.json": "stage= count=0 total=0"}},
			"action=dispatch stage=threat issue=22"},
		{"no area, PM skipped", issueCase{
			issue: "22", issues: []testIssue{issue(22, ConfirmedLabel).text("plain").said("spec")}, risk: "auth",
			roles: "pm", pmSkip: true, files: map[string]string{"has-spec.22.rc": "0", "read-attempt.22.json": "stage= count=0 total=0"}},
			"action=dispatch stage=developer issue=22"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := runIssueCase(t, c.c); got[1] != "out: "+c.want {
				t.Errorf("got %s, want %s", got[1], c.want)
			}
		})
	}
	// The title of testIssue.json is "issue <n>": an area named "issue" is in
	// the title only.
	got := runIssueCase(t, issueCase{
		issue: "22", issues: []testIssue{issue(22, DevLabel).text("plain").said("spec")}, risk: "Issue",
		files: map[string]string{"read-attempt.22.json": "stage= count=0 total=0"},
	})
	if got[1] != "out: action=dispatch stage=threat issue=22" {
		t.Errorf("an area in the title only: %s", got[1])
	}
}

// test-talos-next.sh #524 AC2-AC4: a pipeline:epic-decomposed parent is an
// index, never routed to a developer, whether named or named by the in-flight
// list; its open pipeline PR still answers that PR's own stage.
func TestRetiredN_EpicDecomposedParentIsNeverRouted(t *testing.T) {
	const decomposed, done = "pipeline:epic-decomposed", "pipeline:epic-children-done"
	roles := "validator,planner,pm"
	boxes := "- [ ] a\n- [ ] b\n- [ ] c\n- [ ] d\n"
	for _, c := range []struct {
		name  string
		c     issueCase
		want  string
		never string
	}{
		{"children done, named", issueCase{issues: []testIssue{issue(25, decomposed, done)}, issue: "25", roles: roles, max: "1"},
			"action=wait reason=none", "developer"},
		{"the epic beside it goes to the planner", issueCase{
			state:  State{Inflight: []int{26}},
			issues: []testIssue{issue(27, ConfirmedLabel, "epic").text(boxes), issue(26, decomposed)}, issue: "27", roles: roles, max: "1"},
			// The run driver appends ref=planner (Action.Ref); the router's line stops here.
			"action=dispatch stage=planner issue=27", ""},
		{"named parent", issueCase{state: State{Inflight: []int{26}}, issues: []testIssue{issue(26, decomposed)}, issue: "26", roles: roles, max: "1"},
			"action=wait reason=none", "developer"},
		{"untargeted walk over the parent", issueCase{state: State{Inflight: []int{26}}, issues: []testIssue{issue(26, decomposed)}, roles: roles, max: "1"},
			"action=wait reason=none", "developer"},
		{"its open PR answers the PR's stage", issueCase{
			state:  State{PRs: []PR{{N: 19, Issue: 26, Head: headA, Stage: "docs"}}},
			issues: []testIssue{issue(26, decomposed)}, issue: "26", roles: roles, max: "1",
			files: map[string]string{"check-attempt.26.json": "stage=qa count=1 total=2"}},
			"action=dispatch stage=docs pr=19 issue=26", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := runIssueCase(t, c.c)
			if got[1] != "out: "+c.want {
				t.Errorf("got %s, want %s", got[1], c.want)
			}
			if c.never != "" && strings.Contains(got[1], c.never) {
				t.Errorf("a decomposed parent was routed: %s", got[1])
			}
		})
	}
}

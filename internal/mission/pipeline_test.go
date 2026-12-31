package mission

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var nodeTag = regexp.MustCompile(`<div class="mc-node [^"]*" data-stage="([^"]*)">`)

// livePipeline cuts the Live pipeline part, its facts strip included, out of a page.
func livePipeline(t *testing.T, page string) string {
	t.Helper()
	_, rest, ok := strings.Cut(page, `id="part-pipeline">`)
	if !ok {
		t.Fatal("no Live pipeline")
	}
	part, _, _ := strings.Cut(rest, "</section>")
	return part
}

// nodeStages is the data-stage of every node, in order: Merge is "merge", Elsewhere "".
func nodeStages(part string) []string {
	var out []string
	for _, m := range nodeTag.FindAllStringSubmatch(part, -1) {
		out = append(out, m[1])
	}
	return out
}

// node is the markup of one stage's node, or "" when it has none.
func node(part, stage string) string {
	_, rest, ok := strings.Cut(part, fmt.Sprintf(`data-stage="%s">`, stage))
	if !ok {
		return ""
	}
	if end := strings.Index(rest, `<div class="mc-node `); end >= 0 {
		return rest[:end]
	}
	rest, _, _ = strings.Cut(rest, `<dl class="mc-strip-facts">`)
	return rest
}

func sameStages(t *testing.T, part string, want ...string) {
	t.Helper()
	if got := nodeStages(part); !slices.Equal(got, want) {
		t.Errorf("nodes %q, want %q", got, want)
	}
}

// laneAt holds a live lane of this test's process at a stage since began.
func laneAt(t *testing.T, state, name, role string, issue int, ts, began string) {
	t.Helper()
	put(t, filepath.Join(state, "lanes", name+".json"), fmt.Sprintf(`{"issue":%d,"role":%q,"pid":%d,"worktree":%q,"ts":%q,"stage_start":%q}`, issue, role, os.Getpid(), filepath.Join(filepath.Dir(state), name), ts, began))
}

// atReview is an issue held at review: a live lane, a review that took
// seconds and asked for changes, and one observer finding on the review.
func atReview(t *testing.T, state string, issue, seconds int, began string) {
	t.Helper()
	laneAt(t, state, fmt.Sprintf("lane-%d", issue), "reviewer", issue, "2026-12-07T11:59:00Z", began)
	put(t, filepath.Join(state, "events.jsonl"), fmt.Sprintf(`{"ts":"2026-12-07T10:00:00Z","event":"reviewer","role":"reviewer","issue":%d,"verdict":"CHANGES","duration_s":%d,"tokens":777}`+"\n", issue, seconds))
	put(t, filepath.Join(state, "observers", fmt.Sprint(issue), "reviewer", "results", "lint.json"), `{"observer":"lint","role":"reviewer","findings":[{"id":"a"}]}`)
}

// A project's agent turned off by its settings is drawn nowhere in the Live
// pipeline: no node, count, average, badge, chip, fact or Elsewhere entry.
// The run's history of it is still shown where history is.
func TestLivePipelineLeavesOutAnAgentTheSettingsTurnOff(t *testing.T) {
	o := fixture(t)
	put(t, filepath.Join(o.Root, "talos.pipeline.json"), `{"roles":{"reviewer":false}}`)
	atReview(t, o.State, 21, 600, "2026-12-07T09:00:00Z")
	page := Build(t.Context(), o).Dashboard()
	part := livePipeline(t, page)
	// The defaults leave planner, designer and adversarial off, and threat
	// has no risk area to look for.
	sameStages(t, part, "validator", "pm", "developer", "qa", "docs", "security", "merge")
	lacks(t, part, `data-stage="reviewer"`, "Review", "#21", "mc-obs-badge", `data-stage=""`, "10m")
	if !strings.Contains(part, `<div data-fact="oldest"><dt>Oldest in flight</dt><dd><b>none</b>`) || !strings.Contains(part, `<dd><b>0 / 0</b><span>on the issues in flight`) {
		t.Errorf("a fact names the agent that is off:\n%s", part)
	}
	// Gate verdicts and the token analytics keep the run's history.
	if !strings.Contains(page, `<tr data-stage="reviewer">`) || !strings.Contains(page, "777") {
		t.Error("the history of an agent that is off left the other panels")
	}
	// The project's own order holds, and the settings may turn it back on.
	put(t, filepath.Join(o.Root, "talos.pipeline.json"), `{"pipeline":{"stages":["validator","developer","reviewer","qa"]},"roles":{"reviewer":true}}`)
	part = livePipeline(t, Build(t.Context(), o).Dashboard())
	sameStages(t, part, "validator", "developer", "reviewer", "qa", "merge")
	review := node(part, "reviewer")
	for _, want := range []string{`data-count="1"`, `data-avg="600"`, "avg 10m", `data-observer="1"`, `data-issue="21"`} {
		if !strings.Contains(review, want) {
			t.Errorf("the agent turned back on lacks %s:\n%s", want, review)
		}
	}
	if !strings.Contains(part, "#21") || !strings.Contains(part, " in Review") {
		t.Errorf("the facts leave out the agent turned back on:\n%s", part)
	}
}

// Settings layer as the run reads them: a global switch, a repo file over it,
// a role off by default turned on, and threat only with a risk area.
func TestLivePipelineFollowsTheResolvedSwitches(t *testing.T) {
	for _, c := range []struct {
		name, global, repo string
		want               []string
	}{
		{"defaults", "", "", []string{"validator", "pm", "developer", "qa", "docs", "reviewer", "security"}},
		{"global off", `{"roles":{"docs":false}}`, "", []string{"validator", "pm", "developer", "qa", "reviewer", "security"}},
		{"repo over global", `{"roles":{"docs":false}}`, `{"roles":{"docs":"true"}}`, []string{"validator", "pm", "developer", "qa", "docs", "reviewer", "security"}},
		{"default off turned on", "", `{"roles":{"planner":true,"adversarial":true}}`, []string{"validator", "planner", "pm", "developer", "qa", "docs", "reviewer", "security", "adversarial"}},
		{"threat with a risk area", "", `{"pipeline":{"risk_areas":["auth"]}}`, []string{"validator", "pm", "threat", "developer", "qa", "docs", "reviewer", "security"}},
		{"threat with a blank one", "", `{"pipeline":{"risk_areas":[" "]}}`, []string{"validator", "pm", "developer", "qa", "docs", "reviewer", "security"}},
		{"everything off but the builder", "", `{"pipeline":{"stages":["validator","developer","qa"]},"roles":{"validator":false,"qa":false}}`, []string{"developer"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := fixture(t)
			if c.global != "" {
				put(t, filepath.Join(o.Home, "talos.pipeline.json"), c.global)
			}
			if c.repo != "" {
				put(t, filepath.Join(o.Root, "talos.pipeline.json"), c.repo)
			}
			sameStages(t, livePipeline(t, Build(t.Context(), o).Dashboard()), append(c.want, "merge")...)
		})
	}
}

// A conditional role that is on stays drawn with its condition, Merge always
// is, and a stage that no policy knows stays under Elsewhere.
func TestLivePipelineKeepsConditionalUnknownAndMerge(t *testing.T) {
	o := fixture(t)
	put(t, filepath.Join(o.Root, "talos.pipeline.json"), `{"pipeline":{"stages":["developer","security","reviewer"],"stage_when":{"security":["labels:auth"]}},"roles":{"reviewer":false}}`)
	laneAt(t, o.State, "lane-1", "orchestrate-x", 31, "2026-12-07T11:59:00Z", "2026-12-07T11:00:00Z")
	part := livePipeline(t, Build(t.Context(), o).Dashboard())
	sameStages(t, part, "developer", "security", "merge", "")
	if s := node(part, "security"); !strings.Contains(s, "when labels:auth") {
		t.Errorf("the conditional role lost its condition:\n%s", s)
	}
	if !strings.Contains(part, `<div class="mc-node c-cyan conditional" data-stage="security">`) {
		t.Errorf("the conditional role lost its dashed ring:\n%s", part)
	}
	if e := node(part, ""); !strings.Contains(e, `data-issue="31"`) || !strings.Contains(part, " in Orchestrate x") {
		t.Errorf("a stage no policy knows is no longer shown:\n%s", part)
	}
}

// On the Fleet each project counts by its own settings: a review that one
// project turned off gives nothing, the other's gives the whole node. A
// project that is not listed gives nothing at all.
func TestFleetLivePipelineIsTheUnionOfEnabledAgents(t *testing.T) {
	o := fixture(t)
	home := filepath.Dir(o.Root)
	o.Only, o.Root, o.State = "", "", ""
	o.Entries = map[string]Entry{}
	for _, name := range []string{"on", "off", "hidden"} {
		root := filepath.Join(home, name)
		state := filepath.Join(root, ".git", "talos")
		switch name {
		case "on":
			atReview(t, state, 11, 60, "2026-12-07T11:00:00Z")
		case "off":
			put(t, filepath.Join(root, "talos.pipeline.json"), `{"roles":{"reviewer":false,"adversarial":true}}`)
			atReview(t, state, 21, 600, "2026-12-07T09:00:00Z")
		case "hidden":
			put(t, filepath.Join(root, "talos.pipeline.json"), `{"roles":{"designer":true},"pipeline":{"risk_areas":["auth"]}}`)
			laneAt(t, state, "lane-41", "designer", 41, "2026-12-07T11:59:00Z", "2026-12-07T08:00:00Z")
			continue // on disk, never listed
		}
		o.Entries["acme/"+name] = Entry{Root: root, File: "acme-" + name + ".html"}
	}
	part := livePipeline(t, Build(t.Context(), o).Fleet(""))
	sameStages(t, part, "validator", "pm", "developer", "qa", "docs", "reviewer", "security", "adversarial", "merge")
	review := node(part, "reviewer")
	for _, want := range []string{`data-count="1"`, `data-avg="60"`, "avg 1m", `data-observer="1"`, `data-issue="11"`} {
		if !strings.Contains(review, want) {
			t.Errorf("the review node lacks %s:\n%s", want, review)
		}
	}
	lacks(t, part, "#21", `data-stage=""`, "#41", "designer", "threat", "Design")
	if !strings.Contains(part, `<dd><b>#11</b>`) {
		t.Errorf("the oldest in flight is not the review that runs:\n%s", part)
	}
	// The project that runs no review goes on giving the stages it runs.
	if a := node(part, "adversarial"); !strings.Contains(a, `data-count="0"`) {
		t.Errorf("adversarial:\n%s", a)
	}
	// One project selected: the others give nothing, a live lane they share included.
	o.Only, o.Root = "acme/on", o.Entries["acme/on"].Root
	o.Entries["acme/hidden"] = Entry{Root: filepath.Join(home, "hidden"), File: "acme-hidden.html"}
	o.Shared = []SharedLane{{Repo: "acme/hidden", Worktree: filepath.Join(home, "hidden-2"), Issue: 42, Stage: "designer", PID: os.Getpid(), StartedAt: "2026-12-07T07:00:00Z", UpdatedAt: "2026-12-07T11:59:00Z"}}
	part = livePipeline(t, Build(t.Context(), o).Dashboard())
	sameStages(t, part, "validator", "pm", "developer", "qa", "docs", "reviewer", "security", "merge")
	lacks(t, part, "#21", "#41", "#42", "adversarial", "designer")
}

// A pipeline node's badge counts only the projects that run its stage; an
// issue's badge on its lane card counts what it has, as before.
func TestBadgeSkipsProjectsWithTheStageOffOnlyOnANode(t *testing.T) {
	at := func(shown ...string) *project {
		return &project{shown: shown, Facts: Facts{Places: map[int]string{5: "reviewer"}},
			observers: map[observerKey]finding{{5, "reviewer", "lint"}: {count: 2}}}
	}
	on, off := at("developer", "reviewer"), at("developer")
	if got := badge([]*project{on, off}, 0, "reviewer"); !strings.Contains(got, `data-observer="2"`) {
		t.Errorf("node badge %q, want the 2 findings of the project that runs review", got)
	}
	if got := badge([]*project{off}, 0, "reviewer"); got != "" {
		t.Errorf("node badge %q for a project with review off", got)
	}
	if got := badge([]*project{off}, 5, ""); !strings.Contains(got, `data-observer="2"`) {
		t.Errorf("lane badge %q, want it unchanged", got)
	}
}

// Settings that cannot be read, or a flow the router refuses, claim no agent:
// the issues are drawn under Elsewhere and the panel says why.
func TestLivePipelineWithUnreadableOrInvalidSettings(t *testing.T) {
	const away = ` agents are not drawn and its issues in flight are under Elsewhere.</strong>`
	for _, c := range []struct{ name, config, says string }{
		{"unreadable", `{"roles":`, `<strong data-unread>The config of acme/repo could not be read: its` + away},
		{"invalid switch", `{"roles":{"reviewer":"maybe"}}`, `<strong data-flow-invalid>The flow of acme/repo (flow-invalid reason=bad-condition stage=reviewer) is invalid: its` + away},
		{"unknown stage", `{"pipeline":{"stages":["developer","reviewer","bogus"]}}`, `<strong data-flow-invalid>The flow of acme/repo (flow-invalid reason=unknown-stage stage=bogus) is invalid: its` + away},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := fixture(t)
			put(t, filepath.Join(o.Root, "talos.pipeline.json"), c.config)
			atReview(t, o.State, 21, 600, "2026-12-07T09:00:00Z")
			// Work at the stage the flow names and no policy knows.
			laneAt(t, o.State, "lane-23", "bogus", 23, "2026-12-07T11:59:00Z", "2026-12-07T11:00:00Z")
			part := livePipeline(t, Build(t.Context(), o).Dashboard())
			sameStages(t, part, "merge", "")
			if !strings.Contains(part, c.says) {
				t.Errorf("the panel does not say why:\n%s", part)
			}
			if e := node(part, ""); !strings.Contains(e, `data-issue="21"`) || !strings.Contains(e, `data-issue="23"`) {
				t.Errorf("an issue left the pipeline:\n%s", part)
			}
			lacks(t, part, `data-stage="bogus"`, "Review", "mc-obs-badge", "10m")
			if !strings.Contains(part, " in ?") {
				t.Errorf("the oldest in flight names an agent no policy turns on:\n%s", part)
			}
		})
	}
}

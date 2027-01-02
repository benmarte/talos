package mission

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The test-ui-mission-control.sh fixture: the widget checkout's config, run
// records and observer results, as the shell test wrote them.
const retiredQProject = `{"pipeline": {"stages": ["validator", "pm", "developer", "qa", "reviewer"],
              "stage_when": {"qa": ["labels:has-tests"], "pm": ["labels:design"]}},
 "run": {"max_lanes": 3},
 "agents": {"roles": {"validator": {"effort": "low"}, "pm": {"effort": "medium"},
                      "developer": {"effort": "high"}, "qa": {"effort": "max"}}},
 "observers": [{"name": "lint", "collect": "true", "stages": ["developer"],
                "on_findings": {"developer": "fail", "*": "attach"}, "on_error": "warn", "timeout_s": 30},
               {"name": "fmt", "collect": "true", "stages": ["qa"]},
               {"name": "types", "collect": "true", "stages": ["qa"]},
               {"name": "broken", "stages": ["qa"]}],
 "notifications": {"events": ["pr-opened", "merged"]},
 "limits": {"tokens_per_issue": 1000, "warn_at": 0.5}}`

const retiredQEvents = `{"ts": "2026-12-01T10:00:00Z", "event": "merged", "issue": 101, "pr": 201, "role": "developer", "tokens": 100, "duration_s": 10, "cache_read_tokens": 100}
{"ts": "2026-12-02T10:00:00Z", "event": "merged", "issue": 102, "pr": 202, "role": "qa", "tokens": 200, "duration_s": 20}
{"ts": "2026-12-02T09:00:00Z", "event": "adversarial", "issue": 102, "role": "adversarial", "verdict": "FINDINGS"}
{"ts": "2026-12-02T09:30:00Z", "event": "qa", "issue": 102, "role": "qa", "verdict": "CHANGES"}
{"ts": "2026-12-03T10:00:00Z", "event": "merged", "issue": 103, "pr": 203, "role": "reviewer", "tokens": 300, "duration_s": 30, "cache_read_tokens": 100}
{"ts": "2026-12-05T10:00:00Z", "event": "stage", "issue": 104, "role": "qa", "tokens": 50, "duration_s": 40, "verdict": "PASS"}
{"ts": "2026-12-04T10:00:00Z", "event": "blocked", "issue": 108, "summary": "stale, no longer blocked"}
{"ts": ["not a time"], "event": "reviewer", "issue": 109, "role": "reviewer", "verdict": 7}
{"ts": "2026-12-05T11:00:00Z", "event": "stage_complete", "issue": 104, "role": "reviewer", "verdict": "PASS"}
{"ts": "2026-12-05T11:00:01Z", "event": "reviewer", "issue": 104, "role": "reviewer", "verdict": "CHANGES"}
{"ts": "2026-12-05T11:30:00Z", "event": "stage_complete", "issue": 104, "role": "developer", "verdict": "PASS"}
{"ts": "2026-12-05T11:30:01Z", "event": "developer", "issue": 104, "role": "developer", "verdict": "PR_OPENED"}
{"ts": "2026-12-05T11:40:00Z", "event": "stage_complete", "issue": 104, "role": "validator", "verdict": "PASS"}
{"ts": "2026-12-05T11:50:00Z", "event": "qa", "issue": 104, "role": "qa", "verdict": "FAIL", "summary": "PASS: every criterion holds"}
{"ts": "2026-12-05T11:50:01Z", "event": "blocked", "issue": 104, "role": "orchestrator", "summary": "QA failed in PR #204; observer fmt: 1 new finding(s)"}
{"ts": "2026-12-06T10:00:00Z", "event": "blocked", "issue": 105, "summary": "waiting on you"}
{"ts": "2026-12-06T11:00:00Z", "event": "scorer", "issue": 102, "score": 0.8, "stage": "qa", "scorer": "judge", "model": "sonnet", "stage_profile": "judge-prof"}
{"ts": "2026-12-06T12:00:00Z", "event": "scorer", "issue": 103, "score": 0.6, "stage": "reviewer", "scorer": "judge", "model": "haiku", "stage_profile": "judge-prof"}
`

const retiredQState = `{"collect": {"blocked": [["issue", 105], ["PR", 210]], "queued": [106, 107],
             "prs": [{"issue": 103, "n": 203, "stage": "reviewer"}, {"issue": 110, "n": 210, "stage": "blocked"}], "inflight": [103]}}`

func retiredQFixture(t *testing.T) Options {
	t.Helper()
	o := fixture(t)
	put(t, filepath.Join(o.Root, "talos.pipeline.json"), retiredQProject)
	put(t, filepath.Join(o.State, "events.jsonl"), retiredQEvents)
	put(t, filepath.Join(o.State, "state.json"), retiredQState)
	now := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	put(t, filepath.Join(o.State, "lanes", "1.json"), fmt.Sprintf(`{"worktree": %q, "issue": 103, "role": "reviewer", "stage_start": "2026-12-07T11:00:00Z", "ts": %q, "pid": %d}`, o.Root, now, os.Getpid()))
	put(t, filepath.Join(o.State, "lanes", "2.json"), `{"worktree": "/nonexistent/dead-lane", "issue": 999, "role": "qa", "stage_start": "2026-11-01T00:00:00Z", "ts": "2026-11-01T00:00:00Z", "pid": 2147483647}`)
	put(t, filepath.Join(o.State, "lanes", "3.json"), fmt.Sprintf(`{"worktree": %q, "issue": 104, "role": "qa", "stage_start": "2026-12-07T11:50:00Z", "ts": %q, "pid": %d}`, o.Root+"-lane-7", now, os.Getpid()))
	lint := filepath.Join(o.State, "observers", "103", "reviewer", "results", "lint.json")
	put(t, lint, `{"observer": "lint", "role": "reviewer", "findings": [{"id": "a"}, {"id": "b"}]}`)
	old := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local)
	if err := os.Chtimes(lint, old, old); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(o.State, "observers", "104", "last.json"), `{"observer": "lint", "role": "developer", "findings": [{"id": "c"}, {"id": "d"}, {"id": "e"}]}`)
	put(t, filepath.Join(o.State, "observers", "103", "last.json"), `{"observer": "fmt", "role": "qa", "findings": []}`)
	put(t, filepath.Join(o.State, "quality", "latest.json"), `{"version":1,"repo":"acme/repo","period_end":"2026-12-05T16:00:00+00:00","merged":7,"scores":1,
 "judging":{"recorded":1,"skipped":2,"failed":3},"detail":"private-report-text"}`)
	// The origin remote names the issue links; the title cache names #103.
	put(t, filepath.Join(o.Root, ".git", "config"), "[remote \"origin\"]\n\turl = git@github.com:acme/widget.git\n")
	run := filepath.Join(filepath.Dir(o.Home), "run")
	put(t, filepath.Join(run, "talos", "meta", "acme%2Frepo.issue.103"), "Cache the widget list\n")
	o.Env = append(o.Env, "XDG_RUNTIME_DIR="+run)
	return o
}

func retiredQAll(re, text string) string {
	var out []string
	for _, m := range regexp.MustCompile(re).FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	return strings.Join(out, " ")
}

// retiredQCut is text from the first start marker to the next end marker.
func retiredQCut(text, start, end string) string {
	_, tail, ok := strings.Cut(text, start)
	if !ok {
		return ""
	}
	if i := strings.Index(tail, end); i >= 0 {
		tail = tail[:i]
	}
	return tail
}

// retiredQNode is a pipeline node's classes and markup.
func retiredQNode(page, stage string) string {
	head := regexp.MustCompile(`class="mc-node ([^"]*)" data-stage="` + stage + `">`).FindStringSubmatchIndex(page)
	if head == nil {
		return ""
	}
	tail := page[head[1]:]
	if i := strings.Index(tail, `class="mc-node `); i >= 0 {
		tail = tail[:i]
	}
	return page[head[2]:head[3]] + " " + tail
}

func retiredQGate(page, stage string) string {
	return retiredQCut(retiredQCut(page, `data-part="gates"`, `data-part="quality"`), `<tr data-stage="`+stage+`">`, `</tr>`)
}

func retiredQCheck(t *testing.T, name, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s: got %q, want %q", name, got, want)
	}
}

// test-ui-mission-control.sh AC3, R2, R7 and V4-V8 on the Fleet page: the
// aggregates worked out by hand from the fixture's events log.
func TestRetiredQ_FleetAggregatesFromTheEventsLog(t *testing.T) {
	o := retiredQFixture(t)
	o.Entries = map[string]Entry{o.Only: {Root: o.Root, File: "acme-repo.html"}}
	o.Only = ""
	page := Build(t.Context(), o).Fleet("")
	check := func(name, got, want string) { t.Helper(); retiredQCheck(t, name, got, want) }
	check("AC3 merged sparkline", retiredQAll(`data-kpi="merged">.*?data-values="([^"]*)"`, page), "1,1,1,0,0,0,0")
	check("AC3 tokens sparkline", retiredQAll(`data-kpi="tokens">.*?data-values="([^"]*)"`, page), "100,200,300,0,50,0,0")
	check("AC3 Merged 7d", retiredQAll(`data-kpi="merged">.*?<p class="mc-kpi-value"><b>([^<]*)</b>`, page), "3")
	check("AC3 Tokens 7d", retiredQAll(`data-kpi="tokens">.*?<p class="mc-kpi-value"><b>([^<]*)</b>`, page), "650")
	week := retiredQCut(page, `data-range="7D"`, `data-range="14D"`)
	check("AC3 throughput bars", retiredQAll(`data-day="2026-12-0[1-4]" data-count="([0-9]+)"`, week), "1 1 1 0")
	for role, want := range map[string]string{"developer": "100", "qa": "250", "reviewer": "300"} {
		check("AC3 7-day tokens of "+role, retiredQAll(`data-role="`+role+`" data-tokens="([0-9]+)"`, page), want)
	}
	check("AC3 cache share", retiredQAll(`data-cache-share="([0-9]+)"`, page), "24")
	check("AC3 average developer", retiredQAll(`data-avg="([0-9]+)"`, retiredQNode(page, "developer")), "10")
	check("AC3 average qa", retiredQAll(`data-avg="([0-9]+)"`, retiredQNode(page, "qa")), "30")
	check("AC3 merged with no fix round", retiredQAll(`data-fact="no-fix" data-value="([0-9]+)"`, page), "67")
	check("AC3 the project's no-fix bar", retiredQAll(`class="mc-clean"><div><i class="([^"]*)"`, page), "v-67")
	check("V6 each range's total", retiredQAll(`data-range="[0-9]+D".*?data-total="([0-9]+)"`, page), "3 3 3")
	needs := retiredQCut(page, `data-part="needs"`, `data-part="analytics"`)
	check("R2/R7 Needs you: no stale block, a blocked PR shows its issue", retiredQAll(`data-issue="([0-9]+)"`, needs), "105 110")
	check("V4 an issue chip links its issue", retiredQAll(`class="mc-issue-chip[^"]*" data-issue="104"[^>]*><a href="([^"]*)"`, page),
		"https://github.com/acme/widget/issues/104")
	lane := retiredQCut(page, `data-issue="103" data-progress`, `</article>`)
	if !strings.Contains(lane, "Cache the widget list") {
		t.Errorf("V5 the lane card of #103 has no cached title: %s", lane)
	}
	check("V8 scores by profile", retiredQAll(`data-profile="([^"]*" data-score="[^"]*)"`, page), `judge-prof" data-score="0.700`)
	check("V8 scores by model", retiredQAll(`data-model="([^"]*" data-score="[^"]*)"`, page), `haiku" data-score="0.600 sonnet" data-score="0.800`)
}

// test-ui-mission-control.sh AC4-AC9 and V1-V3 on a project's Dashboard: the
// declared flow, conditions, chips, lanes, gate cells, observer badges and
// Quality.
func TestRetiredQ_DashboardDrawsTheProjectsRecords(t *testing.T) {
	o := retiredQFixture(t)
	page := Build(t.Context(), o).Dashboard()
	check := func(name, got, want string) { t.Helper(); retiredQCheck(t, name, got, want) }
	check("AC4 the declared flow, then Merge", retiredQAll(`class="mc-node [^"]*" data-stage="([a-z]+)"`, page), "validator pm developer qa reviewer merge")
	if !strings.Contains(retiredQNode(page, "qa"), "conditional") || strings.Contains(retiredQNode(page, "developer"), "conditional") {
		t.Error("AC5 only a stage with a stage_when condition is conditional")
	}
	check("AC5 the when tag", retiredQAll(`class="mc-when"[^>]*>([^<]*)<`, retiredQNode(page, "qa")), "when labels:has-tests")
	check("AC6 the in-flight chip under reviewer", retiredQAll(`mc-issue-chip[^"]*" data-issue="([0-9]+)"`, retiredQNode(page, "reviewer")), "103")
	check("AC6 no chip under developer", retiredQAll(`mc-issue-chip[^"]*" data-issue="([0-9]+)"`, retiredQNode(page, "developer")), "")
	lanes := retiredQCut(page, `data-part="lanes"`, `data-part="needs"`)
	check("AC6 one card per live lane record; the dead one is not counted", retiredQAll(`class="mc-lane [^"]*" data-lane="[0-9]+" data-issue="([0-9]+)"`, lanes), "103 104")
	check("AC6 one free card per empty slot (3 - 2)", fmt.Sprint(strings.Count(lanes, `data-lane="free"`)), "1")
	qa := retiredQAll(`data-cell="([a-z-]+)"`, retiredQGate(page, "qa"))
	if !strings.Contains(qa, "fix-round") || !strings.Contains(qa, "pass") {
		t.Errorf("AC7 qa cells %q lack a fix-round or a pass", qa)
	}
	if !strings.Contains(retiredQAll(`data-cell="([a-z-]+)"`, retiredQGate(page, "pm")), "skipped") {
		t.Error("AC7 a conditional stage with no run is not skipped")
	}
	check("AC7 the qa pass rate", retiredQAll(`data-rate="([0-9]*)"`, retiredQGate(page, "qa")), "33")
	if strings.Contains(retiredQAll(`data-cell="([a-z-]+)"`, retiredQGate(page, "reviewer")), "pass") {
		t.Error("V1 a stage_complete record is a second verdict beside the role's own")
	}
	check("V1 PR_OPENED is the developer gate's pass", retiredQAll(`data-rate="([0-9]*)"`, retiredQGate(page, "developer")), "100")
	check("V1 stage_complete records alone still show", retiredQAll(`data-rate="([0-9]*)"`, retiredQGate(page, "validator")), "100")
	check("AC8 the reviewer node badges its findings", retiredQAll(`data-observer="([0-9]+)"`, retiredQNode(page, "reviewer")), "2")
	check("AC8 a finished run's last.json badges developer", retiredQAll(`data-observer="([0-9]+)"`, retiredQNode(page, "developer")), "3")
	check("AC8 each lane card badges its own findings", retiredQAll(`data-observer="([0-9]+)"`, lanes), "2 3")
	quality := retiredQCut(page, `data-part="quality"`, `</section>`)
	// The gauge, then the per-stage rows; the profile and model groups follow.
	if got := retiredQAll(`data-score="([0-9.]+)"`, quality); !strings.HasPrefix(got, "0.700 0.800 0.600") {
		t.Errorf("AC9 the gauge and the per-stage rows: got %q, want 0.700 then qa 0.800 and reviewer 0.600", got)
	}
	for _, want := range []string{"Window ending", ">2026-12-05<", "7 merged · 1 score", "1 recorded · 2 skipped · 3 failed", "2 advisory scores · 3 stage runs"} {
		if !strings.Contains(quality, want) {
			t.Errorf("AC9 Quality lacks %q", want)
		}
	}
	if strings.Contains(page, "private-report-text") {
		t.Error("AC9 a report's free text reached the page")
	}
	check("V2 oldest in flight is the earliest stage_start", retiredQAll(`data-fact="oldest"><dt>[^<]*</dt><dd><b>([^<]*)</b>`, page), "#103")
	check("V3 every stage with work in flight is live", retiredQAll(`class="mc-node [^"]*\blive\b[^"]*" data-stage="([a-z]+)"`, page), "qa reviewer")

	empty := Build(t.Context(), fixture(t)).Dashboard()
	if !strings.Contains(empty, `data-empty="scores">No scores yet`) || !strings.Contains(empty, "talos quality run") {
		t.Error("AC9 with no scorer events the empty state and its report hint do not show")
	}
}

func TestRetiredQ_UntrustedMarkupIsText(t *testing.T) {
	o := retiredQFixture(t)
	put(t, filepath.Join(o.State, "events.jsonl"), retiredQEvents+`{"ts":"2026-12-06T14:00:00Z","event":"blocked","issue":105,"summary":"<b>summary-mark"}`)
	put(t, filepath.Join(o.State, "state.json"), `{"collect":{"blocked":[["issue",105]]}}`)
	for _, id := range []string{"103", "105"} {
		put(t, filepath.Join(filepath.Dir(o.Home), "run", "talos", "meta", "acme%2Frepo.issue."+id), "<b>title-mark-"+id+"\n")
	}
	o.Entries = map[string]Entry{o.Only: {Root: o.Root, File: "acme-repo.html"}}
	o.Only = ""
	page := Build(t.Context(), o).Fleet("")
	for _, text := range []string{"summary-mark", "title-mark-103", "title-mark-105"} {
		if strings.Contains(page, "<b>"+text) || !strings.Contains(page, "&lt;b&gt;"+text) {
			t.Errorf("AC55 missing or unescaped %s", text)
		}
	}
}

func TestRetiredQ_EachProjectReadsItsOwnLog(t *testing.T) {
	o := fixture(t)
	root := filepath.Dir(o.Home)
	moved, pointed := filepath.Join(root, "moved"), filepath.Join(root, "pointed")
	cfg := filepath.Join(root, "pointed.json")
	for _, dir := range []string{moved, pointed} {
		put(t, filepath.Join(dir, ".git/talos/events.jsonl"), `{"ts":"2026-12-05T10:00:00Z","event":"merged","issue":9,"pr":19,"role":"qa","tokens":9000}`)
	}
	put(t, filepath.Join(moved, "talos.pipeline.json"), `{"events":{"path":"talos/log/moved.jsonl"},"vcs":{"provider":"gitlab"},"issues":{"label_filter":"go:now"},"run":{"max_lanes":5}}`)
	put(t, filepath.Join(moved, ".git/talos/log/moved.jsonl"), `{"ts":"2026-12-05T10:00:00Z","event":"merged","issue":1,"pr":11,"role":"qa","tokens":70}
{"ts":"2026-12-05T11:00:00Z","event":"stage_complete","issue":2,"role":"developer","tokens":500}`)
	put(t, filepath.Join(moved, ".git/talos/state.json"), `{"collect":{"queued":[8]}}`)
	put(t, cfg, `{"events":{"path":"talos/log/pointed.jsonl"},"run":{"max_lanes":6}}`)
	const event = `{"ts":"2026-12-05T12:00:00Z","event":"stage_complete","issue":3,"role":"qa","tokens":30}`
	put(t, filepath.Join(pointed, ".git/talos/log/pointed.jsonl"), event)
	o.Entries = map[string]Entry{
		"acme/moved":   {Root: moved, File: "acme-moved.html", Raw: []byte(`{"provider":"github","state_read":"2026-11-29T23:00:00Z"}`)},
		"acme/pointed": {Root: pointed, Config: cfg, File: "acme-pointed.html"},
	}
	o.ServerRoot, o.Only = o.Root, ""
	o.Env = append(o.Env, "PIPELINE_CONFIG="+filepath.Join(o.Root, "talos.pipeline.json"), "PIPELINE_LABEL_FILTER=widget:only")
	page := Build(t.Context(), o).Fleet("")
	for key, want := range map[string]string{"tokens": "600", "merged": "1", "lanes": "0 of 11"} {
		retiredQCheck(t, key, retiredQAll(`data-kpi="`+key+`">.*?<p class="mc-kpi-value"><b>([^<]*)</b>`, page), want)
	}
	for _, want := range []string{"waiting in the queue (go:now, pipeline:ready)", `<span>gitlab</span>`, `data-state="stale"`} {
		if !strings.Contains(page, want) {
			t.Errorf("Fleet missing %q", want)
		}
	}
	// Unlike the retired shell renderer, Fleet confines a project's log to
	// its own git directory, even when its registered config lives elsewhere.
	outside := filepath.Join(root, "elsewhere.jsonl")
	put(t, outside, event)
	put(t, cfg, fmt.Sprintf(`{"events":{"path":%q},"run":{"max_lanes":6}}`, outside))
	page = Build(t.Context(), o).Fleet("")
	retiredQCheck(t, "confined tokens", retiredQAll(`data-kpi="tokens">.*?<p class="mc-kpi-value"><b>([^<]*)</b>`, page), "570")
}

func TestRetiredQ_MergePlacementAndStaleResults(t *testing.T) {
	o := fixture(t)
	put(t, filepath.Join(o.State, "state.json"), `{"collect_ts":"2026-12-07T10:00:00Z","collect":{"inflight":[6],"prs":[
		{"issue":1,"n":101,"stage":"merge"},{"issue":2,"n":102,"stage":"ci"},{"issue":3,"n":103,"stage":"ready"},
		{"issue":4,"n":104,"stage":"human-merge"},{"issue":5,"n":105,"stage":"qa"},{"issue":7,"n":107,"stage":"merge"}]}}`)
	put(t, filepath.Join(o.State, "events.jsonl"), `{"ts":"2026-12-07T11:00:00Z","event":"merged","issue":7}`)
	put(t, filepath.Join(o.State, "observers/7/last.json"), `{"observer":"lint","role":"reviewer","findings":[1,2]}`)
	put(t, filepath.Join(o.State, "observers/5/last.json"), `{"observer":"lint","role":"qa","findings":[1,2]}`)
	page := Build(t.Context(), o).Dashboard()
	retiredQCheck(t, "AC5 Merge", retiredQAll(`mc-issue-chip[^"]*" data-issue="([0-9]+)"`, retiredQNode(page, "merge")), "1 2 3 4")
	retiredQCheck(t, "AC8 merged issue", retiredQAll(`data-observer="([0-9]+)"`, retiredQNode(page, "reviewer")), "")
	retiredQCheck(t, "AC8 in flight", retiredQAll(`data-observer="([0-9]+)"`, retiredQNode(page, "qa")), "2")
	if !strings.Contains(page, `data-issue="6"`) {
		t.Error("AC5 an issue in flight with no stage is missing")
	}
}

func TestRetiredQ_FreshCIWaitWithoutALane(t *testing.T) {
	for _, tc := range []struct {
		name, collected, stage, event string
		waiting                       bool
	}{
		{"fresh", "10", "ci", "", true},
		{"stale", "05", "ci", "", false},
		{"moved on", "10", "ci", `{"ts":"2026-12-07T11:00:00Z","event":"developer","role":"developer","issue":1,"verdict":"PR_OPENED"}`, false},
		{"newer wait", "10", "qa", `{"ts":"2026-12-07T11:00:00Z","event":"qa","role":"qa","issue":1,"verdict":"FAIL","reason":"ci-pending"}`, true},
		{"in lane", "10", "ci", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := fixture(t)
			put(t, filepath.Join(o.State, "state.json"), fmt.Sprintf(`{"collect_ts":"2026-12-07T%s:00:00Z","collect":{"prs":[{"issue":1,"n":101,"stage":"%s"}]}}`, tc.collected, tc.stage))
			put(t, filepath.Join(o.State, "events.jsonl"), tc.event)
			if tc.name == "in lane" {
				put(t, filepath.Join(o.State, "lanes/1.json"), fmt.Sprintf(`{"issue":1,"role":"qa","worktree":%q,"ts":%q,"pid":%d}`, o.Root, time.Now().UTC().Format(time.RFC3339), os.Getpid()))
			}
			page := Build(t.Context(), o).Dashboard()
			if strings.Contains(page, "Waiting for CI, no lane held") != tc.waiting {
				t.Errorf("expected waiting=%t", tc.waiting)
			}
			// Only a PR collected in ci sits on the Merge node. A later
			// ci-pending result still belongs to its collected QA stage.
			if tc.stage == "ci" && strings.Contains(page, `data-waiting-ci="1"`) != tc.waiting {
				t.Errorf("expected Merge waiting=%t", tc.waiting)
			}
		})
	}
}

func TestRetiredQ_GuardStopUntilTheNextRead(t *testing.T) {
	for _, tc := range []struct {
		read, reason string
		failed       bool
	}{
		{"09:30", "state-unavailable", true},
		{"11:00", "state-unavailable", false},
		{"09:30", "stop-requested", false},
		{"09:30", "unknown-reason", false},
	} {
		o := fixture(t)
		put(t, filepath.Join(o.State, "events.jsonl"), `{"ts":"2026-12-07T10:00:00Z","event":"run_end","role":"orchestrator"}`)
		put(t, filepath.Join(o.State, "state.json"), fmt.Sprintf(`{"collect_ts":"2026-12-07T%s:00Z","collect":{"blocked":[],"prs":[]},"run":{"active":false,"started":"2026-12-07T09:00:00Z","end":"stop reason=%s detail=/private/secret"}}`, tc.read, tc.reason))
		page := Build(t.Context(), o).Dashboard()
		if strings.Contains(page, "/private/secret") || strings.Contains(page, "Guard stopped") != tc.failed || strings.Contains(page, "talos doctor") != tc.failed {
			t.Errorf("%s at %s: expected failure=%t with sanitized recovery advice", tc.reason, tc.read, tc.failed)
		}
	}
}

func TestRetiredQ_NeedsYouFollowsTheLatestEvent(t *testing.T) {
	const blocked = `"blocked":[["issue",5]]`
	for _, tc := range []struct{ name, state, log, want string }{
		{"owner", `"owners":[{"n":70,"status":"unanswered","question":"Which?"}]`, "", "70"},
		{"merged", blocked, `{"ts":"2026-12-07T11:00:00Z","event":"merged","issue":5}`, ""},
		{"new block", `"blocked":[]`, `{"ts":"2026-12-07T11:00:00Z","event":"blocked","issue":1,"summary":"no access"}`, "1"},
		{"verdict only", `"blocked":[]`, `{"ts":"2026-12-07T11:00:00Z","event":"developer","role":"developer","issue":1,"verdict":"BLOCKED","summary":"BLOCKED: no access"}`, "1"},
		{"out of order", blocked, `{"ts":"2026-12-07T11:00:00Z","event":"qa","role":"qa","issue":9,"verdict":"PASS"}
{"ts":"2026-12-07T07:00:00Z","event":"docs","role":"docs","issue":5}`, "5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := fixture(t)
			put(t, filepath.Join(o.State, "state.json"), `{"collect_ts":"2026-12-07T10:00:00Z","collect":{`+tc.state+`}}`)
			put(t, filepath.Join(o.State, "events.jsonl"), tc.log)
			page := Build(t.Context(), o).Dashboard()
			needs := retiredQCut(page, `data-part="needs"`, `data-part="analytics"`)
			retiredQCheck(t, tc.name, retiredQAll(`data-issue="([0-9]+)"`, needs), tc.want)
		})
	}
}

func TestRetiredQ_WeekBoundaryAndScoreValidation(t *testing.T) {
	o := fixture(t)
	put(t, filepath.Join(o.State, "events.jsonl"), `{"ts":"2026-11-30T18:00:00Z","event":"stage_complete","role":"qa","issue":1,"tokens":100}
{"ts":"2026-12-01T12:00:00Z","event":"stage_complete","role":"qa","issue":1,"tokens":10}
{"ts":"2026-12-05T12:00:00Z","event":"scorer","stage":"qa","issue":1,"score":0.5}
{"ts":"2026-12-05T13:00:00Z","event":"scorer","stage":"qa","issue":1,"score":1e308}
{"ts":"2026-12-05T14:00:00Z","event":"scorer","stage":"qa","issue":1,"score":"x"}`)
	page := Build(t.Context(), o).Dashboard()
	retiredQCheck(t, "tokens this week", retiredQAll(`data-kpi="tokens">.*?<p class="mc-kpi-value"><b>([^<]*)</b>`, page), "10")
	retiredQCheck(t, "QA this week", retiredQAll(`data-role="qa" data-tokens="([0-9]+)"`, page), "10")
	quality := retiredQCut(page, `data-part="quality"`, `</section>`)
	// Quality counts every stage run in the log, not just this week's.
	if !strings.Contains(quality, `data-score="0.500"`) || !strings.Contains(quality, "1 advisory score · 2 stage runs") {
		t.Error("invalid scores must not affect the gauge or the number of scores")
	}
}

func TestRetiredQ_GateHistory(t *testing.T) {
	o := fixture(t)
	var log strings.Builder
	for i := 1; i <= 4; i++ {
		fmt.Fprintf(&log, `{"ts":"2026-12-07T03:00:00Z","event":"stage_complete","issue":%d,"role":"docs","verdict":"PASS"}`+"\n", i)
		verdict := ""
		if i == 4 {
			verdict = `,"verdict":"RESTAMP_FAIL"`
		}
		fmt.Fprintf(&log, `{"ts":"2026-12-07T03:00:00Z","event":"docs","issue":%d,"role":"docs"%s}`+"\n", i, verdict)
	}
	for i := 1; i <= 19; i++ {
		fmt.Fprintf(&log, `{"ts":"2026-12-07T03:00:00Z","event":"qa","issue":%d,"role":"qa","verdict":"PASS"}`+"\n", i)
	}
	log.WriteString(`{"ts":"2026-12-07T04:00:00Z","event":"stage_complete","role":"qa","issue":20,"verdict":"FAIL"}`)
	put(t, filepath.Join(o.State, "events.jsonl"), log.String())
	page := Build(t.Context(), o).Dashboard()
	retiredQCheck(t, "AC7 docs", retiredQAll(`data-cell="([a-z-]+)"`, retiredQGate(page, "docs")), strings.Repeat("no-run ", 10)+"pass pass pass fix-round")
	retiredQCheck(t, "AC7 latest QA cells", retiredQAll(`data-cell="([a-z-]+)"`, retiredQGate(page, "qa")), strings.Repeat("pass ", 13)+"blocked")
}

// retiredQInOrder says every wanted name is in have, in that order.
func retiredQInOrder(have, want []string) bool {
	i := 0
	for _, name := range have {
		if i < len(want) && name == want[i] {
			i++
		}
	}
	return i == len(want)
}

// test-ui-mission-control.sh AC1, AC2, AC18, AC71 and AC72: the Fleet deck's
// parts in the design's order; a project's Dashboard without the three
// fleet-only parts, with no script and with range chips that name targets on
// the page; every link that leaves Talos opens a new tab and no link to a
// Talos page does.
func TestRetiredQ_DeckPartsScriptsAndLinks(t *testing.T) {
	o := retiredQFixture(t)
	dash := Build(t.Context(), o).Dashboard()
	o.Entries = map[string]Entry{o.Only: {Root: o.Root, File: "acme-repo.html"}}
	o.Only, o.Writable = "", true
	fleet := Build(t.Context(), o).Fleet("")

	parts := strings.Fields(retiredQAll(`data-part="([a-z-]+)"`, fleet))
	want := strings.Fields("ticker hero kpis pipeline lanes needs throughput tokens gates quality projects add-project config-files")
	if !retiredQInOrder(parts, want) {
		t.Errorf("AC1 the Fleet parts %q are not %q in order", parts, want)
	}
	dparts := retiredQAll(`data-part="([a-z-]+)"`, dash)
	for _, fleetOnly := range []string{"projects", "add-project", "config-files"} {
		if strings.Contains(" "+dparts+" ", " "+fleetOnly+" ") {
			t.Errorf("AC2 the Dashboard has the fleet-only part %s", fleetOnly)
		}
	}
	if !retiredQInOrder(strings.Fields(dparts), strings.Fields("pipeline quality")) {
		t.Errorf("AC2 the Dashboard does not render the deck: %s", dparts)
	}

	if strings.Contains(dash, "<script") {
		t.Error("AC18 the Dashboard deck holds a script")
	}
	ids := " " + retiredQAll(` id="([^"]+)"`, dash) + " "
	var chips []string
	for _, a := range regexp.MustCompile(`<a [^>]*data-range-chip[^>]*>`).FindAllString(dash, -1) {
		chips = append(chips, retiredQAll(`href="#([^"]+)"`, a))
	}
	if len(chips) == 0 {
		t.Error("AC18 the Dashboard has no range chip")
	}
	for _, target := range chips {
		if !strings.Contains(ids, " "+target+" ") {
			t.Errorf("AC18 the range chip #%s names no element of the page", target)
		}
	}

	for name, page := range map[string]string{"Fleet": fleet, "Dashboard": dash} {
		if regexp.MustCompile(`<(script|link|img)\b[^>]*(src|href)="(https?:)?//`).MatchString(page) {
			t.Errorf("AC19 %s loads an external resource", name)
		}
		for _, a := range regexp.MustCompile(`<a [^>]*>`).FindAllString(page, -1) {
			href := retiredQAll(`href="([^"]*)"`, a)
			external := strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "https://")
			opens := strings.Contains(a, `target="_blank"`) && strings.Contains(a, `rel="noopener noreferrer"`)
			if external && !opens {
				t.Errorf("AC71 an external anchor on the %s page stays in the tab: %s", name, a)
			}
			if !external && strings.Contains(a, "target=") {
				t.Errorf("AC72 a Talos-page anchor on the %s page sets a target: %s", name, a)
			}
		}
	}
}

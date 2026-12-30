package settings

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// test-ui-mission-control.sh's user file: two global profiles, and
// projects.acme/widget picking "local".
const retiredQGlobal = `{"agents": {"profile": "claude",
            "profiles": {"claude": {"runner": "claude", "model": "sonnet"},
                         "local": {"runner": "custom", "runner_cmd": "/bin/true", "model": "qwen3.8",
                                   "base_url": "https://user:secret@gateway.test:8080/v1"}}},
 "projects": {"acme/widget": {"agents": {"profile": "local"}}}}`

// Its project file: a declared flow, two conditions, a project-layer
// profile, four observers and a token cap.
const retiredQProject = `{"pipeline": {"stages": ["validator", "pm", "developer", "qa", "reviewer"],
              "stage_when": {"qa": ["labels:has-tests"], "pm": ["labels:design"]}},
 "run": {"max_lanes": 3},
 "agents": {"profiles": {"repo-prof": {"model": "haiku", "runner_args": "--url https://user:hidden@args.test:81/v1"}},
            "roles": {"validator": {"effort": "low"}, "pm": {"effort": "medium"},
                      "developer": {"effort": "high"}, "qa": {"effort": "max"}}},
 "observers": [{"name": "lint", "collect": "true", "stages": ["developer"],
                "on_findings": {"developer": "fail", "*": "attach"},
                "on_error": "warn", "timeout_s": 30},
               {"name": "fmt", "collect": "true", "stages": ["qa"]},
               {"name": "types", "collect": "true", "stages": ["qa"]},
               {"name": "broken", "stages": ["qa"]}],
 "notifications": {"events": ["pr-opened", "merged"]},
 "limits": {"tokens_per_issue": 1000, "warn_at": 0.5}}`

// retiredQPage renders acme/widget's Settings page over the shell test's
// records. The loader binds the checkout to its registry entry through git,
// so the checkout is a real repository and git is on PATH.
func retiredQPage(t *testing.T, global string) string {
	t.Helper()
	f := setup(t, global, retiredQProject)
	f.lane(f.repo, 103, os.Getpid(), time.Second)
	state := filepath.Join(f.repo, ".git", "talos")
	put(t, filepath.Join(state, "lanes", "3.json"), fmt.Sprintf(`{"worktree": %q, "issue": 104, "role": "qa", "pid": %d, "ts": %q}`,
		f.repo+"-lane-7", os.Getpid(), time.Now().UTC().Format("2006-01-02T15:04:05Z")), 0o600)
	put(t, filepath.Join(state, "state.json"), `{"collect": {"blocked": [["issue", 105], ["PR", 210]], "queued": [106, 107],
 "prs": [{"issue": 103, "n": 203, "stage": "reviewer"}, {"issue": 110, "n": 210, "stage": "blocked"}], "inflight": [103]}}`, 0o600)
	put(t, filepath.Join(state, "events.jsonl"), `{"ts": "2026-12-01T10:00:00Z", "event": "merged", "issue": 101, "pr": 201, "role": "developer", "tokens": 100}
{"ts": "2026-12-02T10:00:00Z", "event": "merged", "issue": 102, "pr": 202, "role": "qa", "tokens": 200}
{"ts": "2026-12-03T10:00:00Z", "event": "merged", "issue": 103, "pr": 203, "role": "reviewer", "tokens": 300}
{"ts": "2026-12-05T10:00:00Z", "event": "stage", "issue": 104, "role": "qa", "tokens": 50, "verdict": "PASS"}
`, 0o600)
	put(t, filepath.Join(state, "observers", "104", "last.json"), `{"observer": "lint", "role": "developer", "findings": [{"id": "c"}, {"id": "d"}, {"id": "e"}]}`, 0o600)
	put(t, filepath.Join(state, "observers", "103", "last.json"), `{"observer": "fmt", "role": "qa", "findings": []}`, 0o600)
	put(t, filepath.Join(f.repo, "skills", "house-style", "SKILL.md"), "x\n", 0o644)
	put(t, filepath.Join(f.home, "skills", "house-style", "SKILL.md"), "x\n", 0o644)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	env := []string{"HOME=" + f.home, "PATH=" + filepath.Dir(git), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(f.repo), "TALOS_PROFILE_RUNNER_OPTIONAL=1"}
	cmd := exec.Command(git, "init", "-q", f.repo)
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	page, err := f.store.Page(context.Background(), PageOptions{Slug: "acme/widget", Writable: true, Env: env})
	if err != nil {
		t.Fatal(err)
	}
	return page
}

func retiredQAll(re, text string) string {
	var out []string
	for _, m := range regexp.MustCompile(re).FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	return strings.Join(out, " ")
}

// retiredQRow is one Settings Stages row.
func retiredQRow(page, stage string) string {
	_, tail, _ := strings.Cut(page, `<tr data-stage="`+stage+`" data-saves-to`)
	row, _, _ := strings.Cut(tail, `</tr>`)
	return row
}

// test-ui-mission-control.sh AC11-AC16, R1, R3, R5, R6, R9, V9 and V10 on a
// project's Settings page: profile cards, the cascade, the Stages table, the
// Observers cards, the save bar, spend and the notification chips.
func TestRetiredQ_SettingsPageReadsTheMergedConfig(t *testing.T) {
	page := retiredQPage(t, retiredQGlobal)
	if regexp.MustCompile(`<(script|link|img)\b[^>]*(src|href)="(https?:)?//`).MatchString(page) {
		t.Error("AC19 Settings loads an external resource")
	}
	check := func(name, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
	profiles := retiredQAll(`data-profile="([^"_][^"]*)"`, page)
	check("AC11 the profile cards are the loader's merged names", strings.Fields(profiles)[0]+" "+strings.Fields(profiles)[1]+" "+strings.Fields(profiles)[2], "claude local repo-prof")
	check("AC11/R6 the endpoints: base_url, and a URL only the runner arguments name, both without user info",
		retiredQAll(`data-field="endpoint"><span>Endpoint</span><b>([^<]*)</b>`, page), "unset https://gateway.test:8080/v1 args.test:81")
	for _, secret := range []string{"user:secret", "user:hidden"} {
		if strings.Contains(page, secret) {
			t.Errorf("R6 the page holds %q", secret)
		}
	}
	check("AC12 one cascade row per layer, each badging its own layer, RESOLVED is the user-project value",
		retiredQAll(`class="mc-cascade-row ([a-z]+ o-[a-z-]+" data-layer="[A-Z]+" data-origin="[a-z-]+" data-value="[^"]*)"`, page),
		`dim o-default" data-layer="DEFAULT" data-origin="default" data-value=" `+
			`set o-global" data-layer="GLOBAL" data-origin="global" data-value="claude `+
			`dim o-repo" data-layer="REPO" data-origin="repo" data-value=" `+
			`win o-user-project" data-layer="PROJECT" data-origin="user-project" data-value="local `+
			`dim o-env" data-layer="ENV" data-origin="env" data-value=" `+
			`win o-resolved" data-layer="RESOLVED" data-origin="user-project" data-value="local`)
	check("AC13 the stage rows follow the flow and save to the repo",
		retiredQAll(`<tr data-stage="([a-z]+" data-saves-to="[a-z]+)"`, page),
		`validator" data-saves-to="repo pm" data-saves-to="repo developer" data-saves-to="repo qa" data-saves-to="repo reviewer" data-saves-to="repo`)
	check("AC13 pm's condition", retiredQAll(`data-col="when"><span class="mc-when">([^<]*)<`, retiredQRow(page, "pm")), "labels:design")
	check("AC13 developer reads always", retiredQAll(`data-col="when"><span class="mc-always">([^<]*)<`, retiredQRow(page, "developer")), "always")
	check("AC13 the repo keys", retiredQAll(`data-repo-keys="([^"]*)"`, page), "pipeline.stages pipeline.stage_when")
	check("V11 a stage row shows the resolved model", retiredQAll(`data-col="model"[^>]*><span class="mc-model-pill[^"]*">([^<]*)<`, retiredQRow(page, "qa")), "qwen3.8")
	for stage, want := range map[string]string{"validator": "1 low", "pm": "2 medium", "developer": "3 high", "qa": "4 max", "reviewer": "0 default"} {
		row := retiredQRow(page, stage)
		lit := fmt.Sprint(strings.Count(retiredQAll(`class="mc-effort"[^>]*>(.*?)</span>`, row), `class="on"`))
		check("R3 "+stage+" effort", lit+" "+retiredQAll(`</span><span>([a-z]+)</span></td>`, row), want)
	}
	check("AC14 one Observers card per entry", retiredQAll(`<article class="mc-observer[^"]*" data-observer="([a-z]+)"`, page), "lint fmt types broken")
	check("AC14 lint's on_findings rules", retiredQAll(`data-rule="([^"]*)"`, page), "* developer")
	check("AC14 each card's newest result", retiredQAll(`class="mc-last">([^<]*)<`, page),
		"3 findings · #104 developer clean · #103 qa no result recorded ignored: collect is missing")
	check("AC15 the save bar: hidden, live, its reason, Save disabled",
		retiredQAll(`(id="savebar" data-part="save-bar" data-live="true" hidden)`, page)+" | "+
			retiredQAll(`id="savebar-live">([^<]*)<`, page)+" | "+retiredQAll(`(id="save" class="btn primary" disabled)`, page),
		`id="savebar" data-part="save-bar" data-live="true" hidden | A run is in flight; save when it ends | id="save" class="btn primary" disabled`)
	check("AC16 a stage switch is a button with aria-pressed", retiredQAll(`class="mc-switch" aria-pressed="([a-z]+)"[^>]*data-stage-switch="qa"`, page), "true")
	if strings.Contains(retiredQRow(page, "developer"), "mc-switch") {
		t.Error("AC16 the developer row has a switch")
	}
	check("R1 Limits & spend lists the in-flight issues only", retiredQAll(`<li data-issue="([0-9]+)" data-tokens`, page), "103 104 110")
	check("R5 the warn line is at limits.warn_at", retiredQAll(`class="(mc-spend v-[0-9]+" data-warn="[0-9]+)"`, page), `mc-spend v-50" data-warn="50`)
	check("R9 the event chips, the configured ones lit", retiredQAll(`data-event="([a-z-]+" aria-pressed="[a-z]+)"`, page),
		`merged" aria-pressed="true blocked" aria-pressed="false pr-opened" aria-pressed="true issue-closed" aria-pressed="false orchestrator" aria-pressed="false info" aria-pressed="false`)
	check("V9 Skills names the winner and what it shadows", retiredQAll(`data-skill="([^"]*" data-scope="[a-z]+)"`, page)+" "+retiredQAll(`data-skill=.*?shadows <s>([a-z]+)</s>`, page),
		`house-style" data-scope="repo global`)
	check("V10 the legend names the five layers", retiredQAll(`data-legend="([a-z-]+)"`, page), "default global repo user-project env")
}

func TestRetiredQ_MaskingAndProfileLayers(t *testing.T) {
	page := retiredQPage(t, `{"agents":{"profile":"local","profiles":{
		"local":{"runner":"claude","max_parallel":1,"base_url":"https://user:8080/p'w@host/v1"},
		"at":{"runner":"claude","base_url":"https://user:p@ss/word@host/v1"},
		"plain":{"runner":"claude","base_url":"http://localhost:9000/v1"},
		"gate":{"runner":"claude","base_url":"https://user:secret@gateway.test/v1"}}},
		"issues":{"max_parallel":3},
		"notifications":{"cmd":"curl -H 'Authorization: Bearer placeholder-value-3' http://localhost:9000/hook"}}`)
	for _, fragment := range []string{"8080/p", "p&#39;w", "p'w", "ss/word", "word@host", "user:secret"} {
		if strings.Contains(page, fragment) {
			t.Errorf("AC51/61 credentials visible: %q", fragment)
		}
	}
	for _, part := range []string{`<b>http://localhost:9000/v1</b>`, `<b>https://gateway.test/v1</b>`,
		`data-fact="issues.max_parallel" data-layer="global"`, `data-resolved-key="issues.max_parallel" data-resolved-layer="global"`} {
		if !strings.Contains(page, part) {
			t.Errorf("AC51/53/61 missing %q", part)
		}
	}
	rows := retiredQAll(`(?s)id="resolved-values">(.*?)</table>`, page)
	if !strings.Contains(rows, `notifications.cmd</th><td>set</td>`) || strings.Contains(rows, "placeholder-value-3") {
		t.Error("AC52 Resolved values should say only that notifications.cmd is set")
	}
}

package settings

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/config"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// the settings pages (tests/retired-audit.tsv names each one), with the same
// inputs and expected outcomes.

// test-dashboard-redesign.sh (#1239) on the fixture it used: the global
// default profile is claude, the user file's projects.acme/widget section
// picks local for this checkout, and local gives one role (adversarial)
// another runner and model.
const retiredIRedesignGlobal = `{"agents": {"profile": "claude",
  "profiles": {"local": {"runner": "custom", "runner_cmd": "/bin/true", "model": "qwen3.8",
                         "roles": {"adversarial": {"runner": "claude", "model": "opus"}}},
               "claude": {"runner": "claude", "model": "sonnet"}}},
 "projects": {"acme/widget": {"agents": {"profile": "local"}}}}`

const retiredIRedesignProject = `{"base_branch": "trunk", "roles": {"adversarial": true}, "agents": {"context_window": 200000}}`

// retiredIRedesignSetup is setup with the checkout's origin at acme/widget, as
// the shell fixture had it.
func retiredIRedesignSetup(t *testing.T, global, project string) *fixture {
	t.Helper()
	return setup(t, global, project, func(f *fixture) {
		put(t, filepath.Join(f.repo, ".git", "config"), "[remote \"origin\"]\n\turl = git@github.com:acme/widget.git\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n", 0o644)
		// git recognises a repository only with a refs directory.
		if err := os.MkdirAll(filepath.Join(f.repo, ".git", "refs", "heads"), 0o755); err != nil {
			t.Fatal(err)
		}
	})
}

// retiredIPage renders a page the way the served dashboard does: git is on
// PATH, so the loader finds the checkout and the user file's projects section
// for it applies. HOME stays the fixture's.
func retiredIPage(f *fixture, opt PageOptions) string {
	f.t.Helper()
	opt.Env = []string{"HOME=" + f.home, "PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "TALOS_PROFILE_RUNNER_OPTIONAL=1"}
	text, err := f.store.Page(context.Background(), opt)
	if err != nil {
		f.t.Fatal(err)
	}
	return text
}

// AC3: the project page's "What runs in this project" summary has the profile
// and model in effect as its heading, a sentence naming exactly the roles whose
// runner or model differ, where the profile was chosen, and the stages-on,
// context window and base branch tiles. With no profile: "No profile, on
// <model>".
func TestRetiredIProjectSummaryNamesWhatRuns(t *testing.T) {
	f := retiredIRedesignSetup(t, retiredIRedesignGlobal, retiredIRedesignProject)
	page := retiredIPage(f, PageOptions{Slug: "acme/widget", Writable: true})
	_, summary, ok := strings.Cut(page, `<section class="card summary" id="summary">`)
	summary, _, _ = strings.Cut(summary, `</section>`)
	if !ok {
		t.Fatal("the project page has no summary")
	}
	for _, want := range []string{
		`<small class="title">What runs in this project</small>`,
		`<h2>local profile, on qwen3.8</h2>`,
		`Every stage runs on custom with qwen3.8, except <span data-differs="adversarial">adversarial on claude with opus</span>.`,
		`The profile is chosen in <span class="where">your user file for this project</span>.`,
		`data-summary="stages"><small>Stages on</small><b>8 / 10</b>`,
		`data-summary="context"><small>Context window</small><b>200000</b>`,
		`data-summary="base"><small>Base branch</small><b>trunk</b>`,
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("AC3: the summary lacks %q:\n%s", want, summary)
		}
	}
	if n := strings.Count(summary, "data-differs="); n != 1 {
		t.Errorf("AC3: %d roles named as differing, want only adversarial", n)
	}

	plain := retiredIRedesignSetup(t, `{"agents": {"model": "haiku"}}`, `{"base_branch": "trunk"}`)
	if page := retiredIPage(plain, PageOptions{Slug: "acme/widget", Writable: true}); !strings.Contains(page, `<h2>No profile, on haiku</h2>`) {
		t.Error("AC3: with no profile the heading is not \"No profile, on haiku\"")
	}
}

// AC4: the Stages table has one row per role, the columns Stage, On, Model,
// Runner, Effort and Timeout, one switch per On cell, no source line on a value
// at its default and exactly one on a value set elsewhere, a dimmed default for
// an unset effort, the default timeouts, and the layer lists hidden behind a
// Show sources toggle.
func TestRetiredIStagesTable(t *testing.T) {
	f := retiredIRedesignSetup(t, retiredIRedesignGlobal, retiredIRedesignProject)
	page := retiredIPage(f, PageOptions{Slug: "acme/widget", Writable: true})
	_, table, ok := strings.Cut(page, `<table class="stages" id="stages">`)
	table, _, _ = strings.Cut(table, `</table>`)
	if !ok {
		t.Fatal("the project page has no Stages table")
	}
	if !strings.Contains(page, `id="show-sources" aria-pressed="false">Show sources</button>`) {
		t.Error("AC4: no Show sources toggle")
	}
	if !strings.HasPrefix(table, `<tr><th>Stage</th><th>On</th><th>Model</th><th>Runner</th><th>Effort</th><th>Timeout</th></tr>`) {
		t.Errorf("AC4: the columns are not Stage|On|Model|Runner|Effort|Timeout: %.200s", table)
	}
	var roles []string
	for _, m := range regexp.MustCompile(`<tr data-role="([a-z]+)">`).FindAllStringSubmatch(table, -1) {
		roles = append(roles, m[1])
	}
	if got := strings.Join(roles, " "); got != "validator pm developer qa reviewer security adversarial docs planner designer" {
		t.Errorf("AC4: rows %q", got)
	}
	row := func(role string) string {
		_, r, _ := strings.Cut(table, `<tr data-role="`+role+`">`)
		r, _, _ = strings.Cut(r, `</tr>`)
		return r
	}
	cell := func(role, col string) string {
		_, c, _ := strings.Cut(row(role), `<td data-col="`+col+`"`)
		c, _, _ = strings.Cut(c, `</td>`)
		return c
	}
	cells := 0
	for _, role := range roles {
		if n := strings.Count(row(role), `role="switch"`); n != 1 {
			t.Errorf("AC4: %s has %d switches in its row, want 1", role, n)
		}
		for _, col := range []string{"on", "model", "runner", "effort", "timeout"} {
			c := cell(role, col)
			cells++
			lines := strings.Count(c, `<small class="src `)
			if strings.HasPrefix(c, ` data-source="default"`) != (lines == 0) || lines > 1 {
				t.Errorf("AC4: %s %s has %d source lines: %q", role, col, lines, c)
			}
			if !strings.Contains(c, `<span class="layers" hidden>`) {
				t.Errorf("AC4: %s %s does not hide its layer list", role, col)
			}
		}
	}
	if cells < 45 {
		t.Errorf("AC4: %d cells", cells)
	}
	if c := cell("adversarial", "model"); !strings.Contains(c, `<span class="value pill">opus</span>`) || !strings.Contains(c, `<small class="src src-set">profile local</small>`) {
		t.Errorf("AC4: adversarial's model cell: %q", c)
	}
	if c := cell("qa", "effort"); !strings.Contains(c, `data-source="default"`) || !strings.Contains(c, `">default</span>`) || !strings.Contains(c, `class="value dim"`) {
		t.Errorf("AC4: an unset effort is not a dimmed default: %q", c)
	}
	if !strings.Contains(cell("developer", "timeout"), `<span class="value pill">21600</span>`) || !strings.Contains(cell("qa", "timeout"), `<span class="value pill">7200</span>`) {
		t.Error("AC4: the default timeouts are not 21600 for developer and 7200 for the rest")
	}
}

// AC6 and AC7: the side menu ends with Advanced and Raw JSON, Advanced keeps
// every key of the defaults table (projects.* and the per-role rows aside, and
// on a project page the user-only keys), and the project page's header carries
// the Saves to picker.
func TestRetiredISettingsMenuAdvancedAndSavesTo(t *testing.T) {
	f := retiredIRedesignSetup(t, retiredIRedesignGlobal, retiredIRedesignProject)
	page := retiredIPage(f, PageOptions{Slug: "acme/widget", Writable: true})
	if !regexp.MustCompile(`<a href="#advanced" data-group="advanced"><span>Advanced</span></a><a href="/json\?project=acme%2Fwidget" data-group="raw"><span>Raw JSON</span></a></nav>`).MatchString(page) {
		t.Error("AC6: the side menu does not end with Advanced and Raw JSON")
	}
	_, advanced, ok := strings.Cut(page, `<section class="card group" id="advanced">`)
	if !ok {
		t.Fatal("AC6: no Advanced section")
	}
	// The old tables are the v0.29.0 defaults table.
	for line := range strings.Lines(config.DefaultsTSV) {
		key, scope := strings.Split(line, "\t")[0], strings.TrimSpace(strings.Split(line, "\t")[5])
		if strings.Contains(key, "*") || strings.HasPrefix(key, "projects.") || strings.HasPrefix(key, "agents.roles.") || scope == "user" {
			continue
		}
		if !strings.Contains(advanced, `<tr data-key="`+key+`">`) {
			t.Errorf("AC6: Advanced does not list %s", key)
		}
	}
	if strings.Contains(advanced, `<tr data-key="projects.`) || strings.Contains(advanced, `<tr data-key="agents.roles.`) {
		t.Error("AC6: Advanced lists projects.* or per-role rows")
	}
	if !regexp.MustCompile(`<label class="saves-to"[^>]*>Saves to <select id="saves-to"[^>]*><option value="repo"[^>]*>this project, committed</option><option value="me"[^>]*>me, in this project</option><option value="all"[^>]*>me, everywhere</option></select></label>`).MatchString(page) {
		t.Error("AC7: the project page has no Saves to picker with its three targets")
	}
}

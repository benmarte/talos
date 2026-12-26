package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/draftcheck"
	"github.com/benmarte/talos/internal/review"
)

func engineFile(t *testing.T, dir, name, body string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func openEngine(t *testing.T, dir, text string, warn func(string), extra ...string) *Engine {
	t.Helper()
	engineFile(t, dir, "talos.pipeline.json", text)
	env := append([]string{"HOME=" + dir, "PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}, extra...)
	c, err := config.Load(t.Context(), dir, env)
	if err != nil {
		t.Fatal(err)
	}
	e, err := Open(t.Context(), dir, env, c, warn)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestEngineLocalDiscovery(t *testing.T) {
	dir := t.TempDir()
	engineFile(t, dir, ".git/HEAD", "ref: refs/heads/topic\n")
	engineFile(t, dir, ".git/refs/remotes/origin/HEAD", "ref: refs/remotes/origin/release/v2\n")
	if err := os.Mkdir(filepath.Join(dir, ".git/objects"), 0700); err != nil {
		t.Fatal(err)
	}
	const policy = `{"vcs":{"repo":"example/project","token_command":"touch credential; exit 1"},"merge":{"queue":"talos","queue_ci":"candidate","required_checks":["unit"]}}`
	e := openEngine(t, dir, policy, nil)
	if e.Base != "release/v2" {
		t.Fatalf("origin/HEAD resolved to %q", e.Base)
	}
	if _, err := e.Gate.Do(t.Context(), "capabilities", nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{".git/talos", "credential"} {
		if _, err := os.Lstat(filepath.Join(dir, path)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("Open or capabilities touched %s: %v", path, err)
		}
	}
	// A run's protection decision survives later credential or network loss.
	e = openEngine(t, dir, policy, nil, "PIPELINE_BASE_BRANCH=stable", "TALOS_RUN_QUEUE_CI=candidate")
	d, err := e.Decisions(t.Context(), 7)
	if err != nil || e.Base != "stable" || d.QueueCI != "candidate" || d.ParallelCI {
		t.Fatalf("base=%q decisions=%+v err=%v", e.Base, d, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "credential")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("re-read protection despite the run's decision")
	}
	// The receipt lives under the common directory, not under the checkout.
	// A new process missing the dispatch env must not silently sign a live head.
	engineFile(t, dir, ".git/talos/stage-start/reviewer-pr7", "1 "+strings.Repeat("a", 40)+" 123\n")
	_, err = e.Gate.Do(t.Context(), "post-approval", []string{"7", "reviewer"}, nil)
	if err == nil || !strings.Contains(err.Error(), "dispatch snapshot") {
		t.Fatalf("manual call bypassed a pending dispatch: %v", err)
	}
}

func TestEngineOutsideCheckout(t *testing.T) {
	dir := t.TempDir()
	e := openEngine(t, dir, `{"vcs":{"provider":"file"}}`, nil)
	out, err := e.Gate.Do(t.Context(), "capabilities", nil, nil)
	if err != nil || !strings.Contains(string(out), `"tracker":"file"`) || !strings.Contains(string(out), `"hosted_review":false`) {
		t.Fatalf("offline plan: %s %v", out, err)
	}
	e = openEngine(t, dir, `{"vcs":{"repo":"invalid"}}`, nil)
	_, err = e.Gate.Do(t.Context(), "label-pr", []string{"1", "--add", "qa:pass"}, nil)
	if err == nil || !strings.Contains(err.Error(), "result-readonly") {
		t.Fatalf("unchecked hosted write was not refused before dispatch: %v", err)
	}
}

func TestEngineDecisions(t *testing.T) {
	const checks = `"merge":{"required_checks":["unit"]}`
	for _, tc := range []struct {
		name, keys, warning string
		want                Decisions
	}{
		{"parallel", checks, "", Decisions{true, "off", "pr", true}},
		{"local", checks + `,"pr":{"ready_gate":"qa-local"}`, "", Decisions{true, "qa-local", "pr", false}},
		{"QA disabled", checks + `,"roles":{"qa":false},"pr":{"ready_gate":"qa-local"}`, "roles.qa is off", Decisions{true, "off", "pr", false}},
		{"no draft", checks + `,"pr":{"draft":false}`, "", Decisions{false, "off", "pr", false}},
		{"explicit parallel", `"ci":{"parallel_with_qa":true}`, "merge.required_checks is empty", Decisions{true, "off", "pr", false}},
		{"API only", `"vcs":{"provider":"github-api"}`, "cannot open draft PRs", Decisions{false, "off", "pr", false}},
		{"file", `"vcs":{"provider":"file"}`, "", Decisions{false, "off", "pr", false}},
		{"native GitLab", `"vcs":{"provider":"gitlab"},"merge":{"queue":"native","queue_ci":"candidate"}`, "merge.queue is not talos", Decisions{true, "off", "pr", false}},
		{"native Azure", `"vcs":{"provider":"azure"},"merge":{"queue":"native","queue_ci":"candidate"}`, "queue-ci-protected base=main", Decisions{true, "off", "pr", false}},
		{"unavailable protection", `"vcs":{"repo":"invalid"},"merge":{"queue":"talos","queue_ci":"candidate","required_checks":["unit"]}`, "queue-ci-protected base=main", Decisions{true, "off", "pr", true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var warnings []string
			e := openEngine(t, t.TempDir(), "{"+tc.keys+"}", func(s string) { warnings = append(warnings, s) })
			d, err := e.Decisions(t.Context(), 0)
			if err != nil || d != tc.want {
				t.Fatalf("decisions=%+v err=%v, want %+v", d, err, tc.want)
			}
			if tc.warning == "" && len(warnings) != 0 || tc.warning != "" && (len(warnings) != 1 || !strings.Contains(warnings[0], tc.warning)) {
				t.Fatalf("warnings=%q, want %q", warnings, tc.warning)
			}
		})
	}
}

func TestEngineProtectionAnswers(t *testing.T) {
	for _, tc := range []struct {
		answer string
		err    error
		want   bool
	}{
		{"open\n", nil, true},
		{"open\n", context.Canceled, false},
		{"checks-bypass\n", &review.ExitError{Code: 1}, true},
		{"checks-bypass\n", &review.ExitError{Code: 2}, false},
		{"checks\n", &review.ExitError{Code: 1}, false},
		{"open\nchecks\n", nil, false},
	} {
		if got := candidateAllowed([]byte(tc.answer), tc.err); got != tc.want {
			t.Errorf("protection %q (%v) allowed=%t", tc.answer, tc.err, got)
		}
	}
}

func TestEngineDraftWorkflow(t *testing.T) {
	dir := t.TempDir()
	const wf = ".github/workflows/"
	const job = "jobs:\n  unit:\n    if: ${{ (a || b) && !github.event.pull_request.draft }}\n"
	engineFile(t, dir, wf+"ready.yaml", "on:\n  pull_request:\n    types: [opened, ready_for_review]\n"+job)
	engineFile(t, dir, wf+"steps.yml", "on: [push, pull_request]\njobs:\n  lint:\n    steps:\n      - if: github.event.pull_request.draft != true\n")
	if got := draftcheck.Check(dir, false); got != draftcheck.NoSkip {
		t.Fatalf("step condition mistaken for a job condition: %v", got)
	}
	engineFile(t, dir, wf+"missing.yml", "on: pull_request\n"+job)
	for _, explicit := range []bool{false, true} {
		text := `{}`
		if explicit {
			text = `{"pr":{"draft":true}}`
		}
		var warning string
		e := openEngine(t, dir, text, func(s string) { warning = s })
		d, err := e.Decisions(t.Context(), 1)
		if err != nil || d.Draft != explicit || !strings.Contains(warning, "ready_for_review") {
			t.Fatalf("explicit=%t draft=%t warning=%q err=%v", explicit, d.Draft, warning, err)
		}
	}
	dir = t.TempDir()
	engineFile(t, dir, wf+"always.yml", "on: pull_request\njobs:\n  t:\n    if: always() || github.event.pull_request.draft != true\n")
	if got := draftcheck.Check(dir, false); got != draftcheck.NoSkip {
		t.Fatalf("disjunction mistaken for required skip: %v", got)
	}
}

func TestEngineConsolidationOptOut(t *testing.T) {
	for _, pipeline := range []string{`{}`, `{"consolidate_roles":false}`, `{"consolidate_roles":"false"}`} {
		// No risk areas: independent review cannot waive security by default.
		e := openEngine(t, t.TempDir(), `{"roles":{"independent_risk":true,"required_when":{"security":["auth/**"]}},"pipeline":`+pipeline+`}`, nil)
		decision := review.DecideRoles(e.Config.Get, consolidationOff(e.Config), review.RoleInput{
			Active: []string{"reviewer", "security"}, Head: strings.Repeat("a", 40),
			FilesRead: true, Files: []review.ChangedFile{{Filename: "README.md", Status: "modified"}},
			Detail: review.PullDetail{ChangedFiles: 1},
		})
		if slices.Contains(decision.Skipped, "security") != (pipeline == `{"consolidate_roles":false}`) {
			t.Fatalf("pipeline=%s: %s", pipeline, decision.Line())
		}
	}
}

func TestEngineLandingApprovals(t *testing.T) {
	e := openEngine(t, t.TempDir(), `{"pipeline":{"stages":["qa","reviewer","security"],"stage_when":{"security":["labels:sensitive"]}}}`, nil)
	a := landingApprovals{e.Gate}
	missing, err := a.Missing(t.Context(), 3, strings.Repeat("a", 40), []string{"qa:pass", "sensitive"}, []string{"review:approved"})
	if err != nil || !slices.Equal(missing, []string{"review:approved", "security:approved"}) {
		t.Fatalf("issue labels must not approve a PR: %q %v", missing, err)
	}
	e = openEngine(t, t.TempDir(), `{"pipeline":{"stages":["qa","qa"]}}`, nil)
	if _, err := (landingApprovals{e.Gate}).Missing(t.Context(), 3, strings.Repeat("a", 40), nil, nil); err == nil {
		t.Fatal("invalid flow treated as no missing approvals")
	}
}

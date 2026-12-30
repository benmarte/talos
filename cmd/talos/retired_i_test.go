package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/config"
)

// These tests carry over the user-visible behaviour of retired shell tests
// (tests/retired-audit.tsv names each one), with the same inputs and expected
// outcomes. The role text they read is what the native installer ships.

// test-buzz-entry-904.sh AC2/AC6/AC9 (#904, #1237): `talos buzz redraw <slug>`
// runs `talos map` in the registered project and reports the page it drew;
// `talos buzz forget <slug>` runs `map --forget`, which takes the project off
// the registry and leaves its page. Every line it prints starts `talos-buzz `,
// and the map command's own output is never echoed.
func TestRetiredIBuzzRedrawAndForgetRunTheMap(t *testing.T) {
	root := eventCheckout(t, `{"vcs":{"provider":"github","repo":"team/demo"},"map":{"enabled":false}}`)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("TALOS_NOW", "1767225600")
	t.Chdir(root)
	// Buzz takes only a home that is its own resolved path.
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TALOS_HOME", home)
	page := filepath.Join(home, "maps", "team-demo.html")
	var stdout, stderr bytes.Buffer
	if code := runMap(t.Context(), nil, &stdout, &stderr); code != 0 || stdout.String() != "map="+page+"\n" {
		t.Fatalf("map: %d %q %q", code, stdout.String(), stderr.String())
	}
	if err := os.Remove(page); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	buzz := func(args ...string) (int, []string) {
		t.Helper()
		var out, diag bytes.Buffer
		code := runBuzz(t.Context(), args, &out, &diag)
		lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
		for _, line := range lines {
			if !strings.HasPrefix(line, "talos-buzz ") {
				t.Errorf("buzz %q: a line without the prefix: %q (stderr %q)", args, line, diag.String())
			}
		}
		return code, lines
	}
	code, lines := buzz("redraw", "team/demo")
	if code != 0 || lines[len(lines)-1] != "talos-buzz done map="+page {
		t.Fatalf("redraw: %d %q", code, lines)
	}
	if _, err := os.Stat(page); err != nil {
		t.Fatalf("redraw drew no page: %v", err)
	}
	code, lines = buzz("forget", "team/demo")
	if code != 0 || lines[len(lines)-1] != "talos-buzz done forgot=team/demo" {
		t.Fatalf("forget: %d %q", code, lines)
	}
	registry, err := os.ReadFile(filepath.Join(home, "maps", "index.json"))
	if err != nil || strings.Contains(string(registry), "team/demo") {
		t.Errorf("the registry still lists the project: %s %v", registry, err)
	}
	if _, err := os.Stat(page); err != nil {
		t.Errorf("forget removed the page: %v", err)
	}
	if code, lines := buzz("redraw", "team/demo"); code != 2 || lines[0] != "talos-buzz error=unknown-slug" {
		t.Errorf("redraw after forget: %d %q", code, lines)
	}
}

// retiredIRead reads a file of the repository.
func retiredIRead(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", path))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// retiredIGlob is the repository's files that match pattern, at least one.
func retiredIGlob(t *testing.T, pattern string) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join("..", "..", pattern))
	if err != nil || len(names) == 0 {
		t.Fatalf("%s: %v %v", pattern, names, err)
	}
	for i, name := range names {
		names[i] = strings.TrimPrefix(filepath.ToSlash(name), "../../")
	}
	return names
}

// retiredIFileArgs is the token after each --<flag> in text, with trailing
// punctuation and markdown taken off, as the retired test's file_args read it.
func retiredIFileArgs(text, flags string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`--(?:`+flags+`) +[^ \n]+`).FindAllString(text, -1) {
		arg := regexp.MustCompile(`^--[a-z-]+ +`).ReplaceAllString(m, "")
		out = append(out, strings.TrimRight(arg, "]`\\.,;:)"))
	}
	return out
}

var retiredIBody = regexp.MustCompile(`^\.talos/[a-z0-9-]+(-<N>)?\.body$`)

// retiredIBadArgs are the arguments that are not `-` or a literal .talos/*.body
// path, and, given a role, not under .talos/<role>-.
func retiredIBadArgs(text, flags, role string) []string {
	var bad []string
	for _, arg := range retiredIFileArgs(text, flags) {
		if arg == "-" {
			continue
		}
		if !retiredIBody.MatchString(arg) || role != "" && !strings.HasPrefix(arg, ".talos/"+role+"-") {
			bad = append(bad, arg)
		}
	}
	return bad
}

// test-body-file-extension.sh AC1-AC3 (#712, #1089, #1540): a project's "no
// stray .md/.txt" hook must not stop a stage from posting. A role with Write
// names only `-` or a literal .talos/<role>-*.body file; a role without Write
// posts from stdin (or the path draft-append prints) and names no .body file.
// No role keeps a placeholder, body variable or mktemp recipe; nothing tells a
// stage to render or post a <template>.md; every commenting role posts with
// `--body-file -`; the planner and llm-loop references use .talos/*.body or -.
func TestRetiredIStageBodyFilesAreHookSafe(t *testing.T) {
	for _, path := range retiredIGlob(t, "agents/*.md") {
		role := strings.TrimSuffix(filepath.Base(path), ".md")
		text := retiredIRead(t, path)
		tools := regexp.MustCompile(`(?m)^tools:.*$`).FindString(text)
		if regexp.MustCompile(`\bWrite\b`).MatchString(tools) {
			if bad := retiredIBadArgs(text, "body-file|summary-file", role); len(bad) > 0 {
				t.Errorf("AC1 %s: --body-file/--summary-file arguments that are not - or .talos/%s-*.body: %q", role, role, bad)
			}
		} else {
			var notStdin []string
			for _, arg := range retiredIFileArgs(text, "body-file|summary-file") {
				if arg != "-" && !(arg == "<path>" && strings.Contains(text, "draft-append")) {
					notStdin = append(notStdin, arg)
				}
			}
			if len(notStdin) > 0 {
				t.Errorf("AC1 %s: no Write tool, yet --body-file/--summary-file arguments %q", role, notStdin)
			}
			if regexp.MustCompile(`\.talos/[a-z0-9-]+\.body`).MatchString(text) {
				t.Errorf("AC1 %s: no Write tool, yet a .talos/*.body path", role)
			}
		}
		for _, banned := range []string{"<verdict-file>", "<summary-file>", "BODY_FILE", "COMMENT_BODY"} {
			if strings.Contains(text, banned) {
				t.Errorf("AC1 %s: %s", role, banned)
			}
		}
		for _, line := range strings.Split(text, "\n") {
			if strings.Contains(line, "mktemp") && !strings.Contains(line, "Scratch scripts") {
				t.Errorf("AC1 %s: a mktemp body-file recipe: %s", role, line)
			}
		}
	}

	template := regexp.MustCompile(`\b([Rr]ender|[Pp]ost)( and post)? ` + "`" + `?[a-z][a-z-]*\.md`)
	for _, pattern := range []string{"agents/*.md", "templates/prompts/*.md", "skills/pipeline/refs/*.md"} {
		for _, path := range retiredIGlob(t, pattern) {
			for i, line := range strings.Split(retiredIRead(t, path), "\n") {
				if template.MatchString(line) {
					t.Errorf("AC2 %s:%d renders or posts a <template>.md: %s", path, i+1, line)
				}
			}
		}
	}
	for _, role := range []string{"developer", "docs", "validator", "reviewer", "security", "qa", "adversarial"} {
		if !strings.Contains(retiredIRead(t, "agents/"+role+".md"), "--body-file -") {
			t.Errorf("AC2 %s: does not post from stdin with --body-file -", role)
		}
	}

	planner := retiredIRead(t, "skills/pipeline/refs/planner.md")
	if strings.Contains(planner, "BODY_FILE") || !strings.Contains(planner, ".talos/planner-sub-issue.body") {
		t.Error("AC3 planner ref: the sub-issue body is not .talos/planner-sub-issue.body")
	}
	for _, path := range append([]string{"skills/pipeline/refs/planner.md"}, retiredIGlob(t, "skills/pipeline/refs/llm-loop*.md")...) {
		text := retiredIRead(t, path)
		if bad := retiredIBadArgs(text, "prior-file|summary-file|title-file|body-file", ""); len(bad) > 0 {
			t.Errorf("AC3 %s: recipes that do not use .talos/*.body or -: %q", path, bad)
		}
		if strings.Contains(text, "mktemp") {
			t.Errorf("AC3 %s: a mktemp recipe", path)
		}
	}
}

// retiredISandbox points the Claude and XDG directories at throwaway ones, on
// top of the HOME and TALOS_HOME that configDir already isolates.
func retiredISandbox(t *testing.T) {
	t.Helper()
	for _, name := range []string{"CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR"} {
		t.Setenv(name, t.TempDir())
	}
}

// test-draft-check.sh (c) (#435): resolve with the GitHub CI check. CI that
// skips drafts with no ready_for_review trigger falls back to the ready flow
// when pr.draft is unset and only warns when it is true; false never runs the
// check; a CI that cannot be read gets one note and stays true; GitLab and
// Azure ignore .github/workflows, and github-api cannot open drafts at all.
func TestRetiredIDraftResolveWithTheCICheck(t *testing.T) {
	const noReady = "on: pull_request\njobs:\n  t:\n    if: github.event.pull_request.draft != true\n    runs-on: x\n"
	const noSkip = "on: pull_request\njobs:\n  t:\n    runs-on: x\n"
	const reusable = "on:\n  pull_request:\n    types: [opened, ready_for_review]\njobs:\n  call:\n    uses: ./shared.yml\n"
	for _, c := range []struct {
		name, workflow, config, out, diag string
	}{
		{"ok CI, key unset", "on:\n  pull_request:\n    types: [opened, ready_for_review]\njobs:\n  t:\n    if: github.event.pull_request.draft != true\n    runs-on: x\n",
			`{"vcs":{"provider":"github"}}`, "true", ""},
		{"no PR workflow, key unset", "on:\n  push:\njobs:\n  t:\n    runs-on: x\n", `{"vcs":{"provider":"github"}}`, "true", ""},
		{"never skips drafts, explicit true", noSkip, `{"vcs":{"provider":"github"},"pr":{"draft":true}}`, "true", "CI does not skip draft PRs"},
		{"no ready trigger, key unset", noReady, `{"vcs":{"provider":"github"}}`, "false",
			"pipeline: CI skips draft PRs but has no ready_for_review trigger, so QA would wait for a run that never starts; using the ready PR flow for this run."},
		{"no ready trigger, explicit true", noReady, `{"vcs":{"provider":"github"},"pr":{"draft":true}}`, "true",
			"pipeline: pr.draft is true but CI skips draft PRs without a ready_for_review trigger; QA will wait for a run that never starts."},
		{"explicit false", noReady, `{"vcs":{"provider":"github"},"pr":{"draft":false}}`, "false", ""},
		{"unreadable CI", reusable, `{"vcs":{"provider":"github"}}`, "true", "pipeline: could not verify that CI skips draft PRs; see templates/ci/github-tests.yml"},
		{"gitlab", noReady, `{"vcs":{"provider":"gitlab"}}`, "true", ""},
		{"azure", noSkip, `{"vcs":{"provider":"azure"}}`, "true", ""},
		{"github-api", noReady, `{"vcs":{"provider":"github-api"}}`, "false", "pipeline: pr.draft ignored: provider github-api cannot open draft PRs"},
	} {
		t.Run(c.name, func(t *testing.T) {
			auxiliaryDir(t)
			retiredISandbox(t)
			auxiliaryFile(t, ".github/workflows/ci.yml", c.workflow)
			auxiliaryFile(t, "talos.pipeline.json", c.config)
			code, out, diag := draftCheck(t, "resolve")
			if code != 0 || out != c.out+"\n" || !strings.Contains(diag, c.diag) || c.diag == "" && diag != "" {
				t.Errorf("exit %d, out %q, diag %q", code, out, diag)
			}
		})
	}
}

// retiredIHook runs one `talos hooks` call that must succeed silently and
// returns what it said on stderr.
func retiredIHook(t *testing.T, args ...string) string {
	t.Helper()
	var out, diag bytes.Buffer
	if code := runHooks(t.Context(), args, strings.NewReader(""), &out, &diag); code != 0 || out.Len() != 0 {
		t.Fatalf("hooks %q: exit %d, stdout %q, stderr %q", args, code, out.String(), diag.String())
	}
	return diag.String()
}

// test-ci-runs-metric.sh (#332): post_stage --ci-runs N reaches the event as
// an integer, an absent or invalid value leaves no ci_runs key (an invalid one
// with a single note), and `events cost` adds a trailing ci_runs column only
// when an event in scope carries one, so the old shape is unchanged otherwise.
func TestRetiredICIRunsMetric(t *testing.T) {
	dir := eventCheckout(t, `{"agents":{"runner":"claude"}}`)
	retiredISandbox(t)
	log := filepath.Join(dir, ".git", "talos", "events.jsonl")
	last := func() map[string]any {
		t.Helper()
		data, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		var row map[string]any
		dec := json.NewDecoder(strings.NewReader(lines[len(lines)-1]))
		dec.UseNumber()
		if err := dec.Decode(&row); err != nil {
			t.Fatal(err)
		}
		return row
	}

	retiredIHook(t, "post_stage", "merged", "orchestrator", "42", "--pr", "57", "--ci-runs", "1")
	if row := last(); row["ci_runs"] != json.Number("1") || row["event"] != "merged" {
		t.Errorf("(a) ci_runs not recorded as an integer: %v", row)
	}
	retiredIHook(t, "post_stage", "merged", "orchestrator", "42", "--pr", "57")
	if row := last(); row["ci_runs"] != nil {
		t.Errorf("(b) an omitted --ci-runs left a key: %v", row)
	} else if _, ok := row["ci_runs"]; ok {
		t.Errorf("(b) an omitted --ci-runs left a null key: %v", row)
	}
	note := retiredIHook(t, "post_stage", "merged", "orchestrator", "42", "--ci-runs", "abc")
	if strings.Count(note, "not a non-negative integer") != 1 {
		t.Errorf("(c) want one note for the invalid value, got %q", note)
	}
	if row := last(); row["ci_runs"] != nil || strings.Contains(fmt.Sprint(row), "abc") {
		t.Errorf("(c) the invalid value reached the log: %v", row)
	}

	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	retiredIHook(t, "post_stage", "qa", "qa", "42", "--verdict", "PASS", "--tokens", "100", "--tool-uses", "2", "--duration-s", "10")
	retiredIHook(t, "post_stage", "merged", "orchestrator", "42", "--pr", "57", "--ci-runs", "2")
	retiredIHook(t, "post_stage", "qa", "qa", "43", "--verdict", "PASS", "--tokens", "50", "--tool-uses", "1", "--duration-s", "5")
	retiredIHook(t, "post_stage", "merged", "orchestrator", "43", "--pr", "58")

	const head = "issue\trole\tevents\ttokens\ttool_uses\tduration_s\tunrecorded\trestamp\tinput_tokens\toutput_tokens\tcache_write_tokens\tcache_read_tokens\tcache_unrecorded"
	const u4 = "\tunrecorded\tunrecorded\tunrecorded\tunrecorded"
	got := invoke(t, 0, "events", "cost", "--issue", "42")
	for _, want := range []string{
		head + "\tci_runs\n",
		"42\torchestrator\t1\t0\t0\t0\t1\t0" + u4 + "\t1\t2\n",
		"42\tqa\t1\t100\t2\t10\t0\t0" + u4 + "\t1\t0\n",
		"TOTAL\t\t2\t100\t2\t10\t0\t0" + u4 + "\t1\t2",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("(d) cost table lacks %q:\n%s", want, got)
		}
	}
	var report struct {
		Rows  []map[string]any `json:"rows"`
		Total map[string]any   `json:"total"`
	}
	raw := invoke(t, 0, "events", "cost", "--issue", "42", "--json")
	if err := json.Unmarshal([]byte(raw), &report); err != nil {
		t.Fatal(err)
	}
	orchestrator := map[string]any{}
	for _, row := range report.Rows {
		if row["role"] == "orchestrator" {
			orchestrator = row
		}
	}
	if orchestrator["ci_runs"] != float64(2) || report.Total["ci_runs"] != float64(2) || !strings.Contains(raw, `"ci_runs": 2}, {`) || !strings.HasSuffix(strings.TrimSpace(raw), `"ci_runs": 2}}`) {
		t.Errorf("(d) cost --json: ci_runs is not a trailing field of 2: %s", raw)
	}

	want := head + "\n" +
		"43\torchestrator\t1\t0\t0\t0\t1\t0" + u4 + "\t1\n" +
		"43\tqa\t1\t50\t1\t5\t0\t0" + u4 + "\t1\n" +
		"TOTAL\t\t2\t50\t1\t5\t0\t0" + u4 + "\t1\n"
	if got := invoke(t, 0, "events", "cost", "--issue", "43"); got != want {
		t.Errorf("(e) without ci_runs the table changed:\n%q\nwant\n%q", got, want)
	}
	if raw := invoke(t, 0, "events", "cost", "--issue", "43", "--json"); strings.Contains(raw, "ci_runs") {
		t.Errorf("(e) cost --json names ci_runs with no such event: %s", raw)
	}
}

// test-config-known-keys-guard.sh (#176, #217): every key of the shipped
// example config is a known key, so `config validate` over it warns about no
// unknown key (a documented key must never read as a typo).
func TestRetiredIExampleConfigHasOnlyKnownKeys(t *testing.T) {
	example := retiredIRead(t, "talos.pipeline.json.example")
	configDir(t)
	retiredISandbox(t)
	if err := os.WriteFile("talos.pipeline.json", []byte(example), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	run(t.Context(), []string{"config", "validate"}, &out, &diag)
	if strings.Contains(diag.String()+out.String(), "unknown config key") {
		t.Errorf("the example config names an unknown key:\n%s%s", &out, &diag)
	}
}

// test-code-driven-default.sh AC5/AC6/AC9 (#602, #1139): the pipeline skill
// is the default flow only: it starts the driver with
// one fenced, foreground command that sends stderr to .talos/run.err, heals
// once with sweep in the driver section before that command, and makes no
// per-stage call. The per-stage loop lives in refs/llm-loop.md and the
// continuation refs only it names. tests/test-skill-size.sh enforces the
// byte limits for both.
func TestRetiredIPipelineSkillIsTheDriverFlow(t *testing.T) {
	const path = "skills/pipeline/SKILL.md"
	const program = `"${TALOS_HOME:-$HOME/.talos}/bin/talos" `
	skill := retiredIRead(t, path)
	for _, verb := range []string{"next", "done", "prompt", "gate", "docs-gate", "post-merge"} {
		if strings.Contains(skill, program+verb) {
			t.Errorf("AC5 %s has a per-stage call: talos %s", path, verb)
		}
	}
	lines := strings.Split(skill, "\n")
	at := func(match func(string) bool) (int, int) {
		first, count := -1, 0
		for i, line := range lines {
			if match(line) {
				count++
				if first < 0 {
					first = i
				}
			}
		}
		return first, count
	}
	head, _ := at(func(l string) bool { return strings.HasPrefix(l, "## Start the driver") })
	sweep, sweeps := at(func(l string) bool { return strings.Contains(l, program+"sweep") })
	run, _ := at(func(l string) bool { return strings.Contains(l, program+"run 2> .talos/run.err") })
	if sweeps != 1 || head < 0 || !(head < sweep && sweep < run) || !strings.Contains(lines[sweep], "heal=") {
		t.Errorf("AC5 sweep: %d lines, heading at %d, sweep at %d, start at %d", sweeps, head, sweep, run)
	}
	var blocks []string
	for _, m := range regexp.MustCompile("(?ms)^```[a-z]*\n(.*?)^```").FindAllStringSubmatch(skill, -1) {
		if strings.Contains(m[1], program+"run") {
			blocks = append(blocks, m[1])
		}
	}
	if len(blocks) != 1 {
		t.Fatalf("AC6 %d fenced blocks run the driver, want 1", len(blocks))
	}
	command := strings.TrimSpace(blocks[0])
	if strings.Contains(command, "\n") || strings.Count(command, program+"run") != 1 ||
		!strings.Contains(command, program+"run 2> .talos/run.err") || strings.HasSuffix(command, "&") {
		t.Errorf("AC6 the start command: %q", command)
	}
	if !strings.Contains(skill, "longest time limit") {
		t.Error("AC6 the start command does not get the harness's longest time limit")
	}

	loop := retiredIRead(t, "skills/pipeline/refs/llm-loop.md")
	text := loop
	files := append([]string{"skills/pipeline/refs/llm-loop.md"}, retiredIGlob(t, "skills/pipeline/refs/llm-loop-*.md")...)
	refs := retiredIGlob(t, "skills/pipeline/refs/*.md")
	for _, file := range files[1:] {
		name := strings.TrimSuffix(filepath.Base(file), ".md")
		if !strings.Contains(loop, name) {
			t.Errorf("AC9 llm-loop.md does not name its continuation ref %s", name)
		}
		for _, other := range append([]string{path}, refs...) {
			if other != file && other != files[0] && strings.Contains(retiredIRead(t, other), name) {
				t.Errorf("AC9 %s names the continuation ref %s", other, name)
			}
		}
		text += retiredIRead(t, file)
	}
	for _, needle := range []string{"next", "done", "prompt", "gate fix-round", "gate merge", "post-merge"} {
		if !strings.Contains(text, program+needle) {
			t.Errorf("AC9 the loop refs lack %q", needle)
		}
	}
	if line, n := at(func(l string) bool { return strings.Contains(l, "llm-loop") }); n != 1 || !strings.Contains(lines[line], "ORCHESTRATOR=llm") {
		t.Errorf("AC9 %s names llm-loop on %d lines", path, n)
	}
}

// retiredINode is the node the Buzz plugin harnesses run under and the shipped
// buzz-plugin/plugin.js, found before a test changes PATH or its folder. The
// retired tests skipped the same way when node 18 or later was not on PATH:
// the plugin is plain JavaScript for Buzz, and Go cannot run it.
func retiredINode(t *testing.T) retiredINodePlugin {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node >= 18 is not on PATH")
	}
	out, err := exec.CommandContext(t.Context(), node, "-p", `process.versions.node.split(".")[0]`).Output()
	if major, _ := strconv.Atoi(strings.TrimSpace(string(out))); err != nil || major < 18 {
		t.Skip("node >= 18 is not on PATH")
	}
	plugin, err := filepath.Abs(filepath.Join("..", "..", "buzz-plugin", "plugin.js"))
	if err != nil {
		t.Fatal(err)
	}
	return retiredINodePlugin{node, plugin}
}

type retiredINodePlugin struct{ node, plugin string }

// retiredIHarness runs a node harness over the shipped plugin with files laid
// out in its work folder. Each harness test prints "ok\t<label>" or
// "FAIL\t<label>\t<detail>"; a FAIL fails this test, and so does a harness
// that ran no test.
func retiredIHarness(t *testing.T, run retiredINodePlugin, harness string, files map[string][]byte) {
	t.Helper()
	node, plugin := run.node, run.plugin
	work := t.TempDir()
	files["harness.mjs"] = []byte(harness)
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(work, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(t.Context(), node, filepath.Join(work, "harness.mjs"), plugin, work)
	cmd.Dir = work
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + work}
	out, err := cmd.CombinedOutput()
	ran := 0
	for _, line := range strings.Split(string(out), "\n") {
		verdict, rest, _ := strings.Cut(line, "\t")
		switch verdict {
		case "ok":
			ran++
		case "FAIL":
			ran++
			t.Errorf("%s", strings.ReplaceAll(rest, "\t", ": "))
		}
	}
	if err != nil || ran == 0 {
		t.Fatalf("the node harness did not run: %v\n%s", err, out)
	}
}

// retiredIHarnessRun runs the queued harness tests, one line each.
const retiredIHarnessRun = `
for (const [label, fn] of tests) {
  const before = unhandled.length;
  try {
    await fn();
    if (unhandled.length > before) throw new Error("unhandled rejection: " + unhandled.slice(before).join("; "));
    console.log("ok\t" + label);
  } catch (e) {
    console.log("FAIL\t" + label + "\t" + String(e && e.message || e).replace(/\s+/g, " ").slice(0, 600));
  }
}
process.exit(0);
`

// retiredIBuzzPrelude is test-buzz-plugin.sh's harness up to its first case:
// a temp TALOS_HOME with maps/, a scripted host (readFile, spawn), a fake
// clock, a minimal React and a mounted page.
const retiredIBuzzPrelude = `import fs from "node:fs";
import path from "node:path";
import { pathToFileURL } from "node:url";

const [pluginFile, work] = process.argv.slice(2);
const HOME = path.join(work, "home");
const rendered = path.join(work, "plugin.rendered.mjs");
fs.writeFileSync(rendered, fs.readFileSync(pluginFile, "utf8").split("__TALOS_HOME__").join(HOME));
const P = await import(pathToFileURL(rendered).href);

const tests = [];
const test = (label, fn) => tests.push([label, fn]);
const check = (cond, detail) => { if (!cond) throw new Error(detail || "assertion failed"); };
const eq = (got, want, what) => {
  if (JSON.stringify(got) !== JSON.stringify(want)) {
    throw new Error((what ? what + ": " : "") + "expected " + JSON.stringify(want) + " got " + JSON.stringify(got));
  }
};
const unhandled = [];
const allSpawns = [];
process.on("unhandledRejection", (e) => unhandled.push(String(e && e.message || e)));
const settle = async (n = 30) => { for (let i = 0; i < n; i++) await new Promise((r) => setImmediate(r)); };

const walk = (n, f) => { if (n && typeof n === "object") { f(n); for (const c of n.children || []) walk(c, f); } };
const all = (tree, pred) => { const r = []; walk(tree, (n) => { if (pred(n)) r.push(n); }); return r; };
const textOf = (n) => (n == null || n === false ? "" : typeof n === "object" ? (n.children || []).map(textOf).join("") : String(n));
const cards = (tree) => all(tree, (n) => n.props && n.props["data-slug"]);
const buttonsIn = (tree, label) => all(tree, (n) => n.type === "button" && textOf(n).trim() === label);
const iframeOf = (tree) => all(tree, (n) => n.type === "iframe")[0];
const click = (btn) => btn.props.onClick({ target: { closest: () => null } });

const MIN = 60e3, HOUR = 3600e3, DAY = 86400e3;
const NOW = Date.parse("2026-11-11T12:00:00Z");
const iso = (ms) => new Date(ms).toISOString().replace(/\.\d+Z$/, "Z");
const mapHtml = (marker) => '<!doctype html><html lang="en"><head><meta charset="utf-8">' +
  '<meta name="viewport" content="width=device-width,initial-scale=1"><meta http-equiv="refresh" content="60">' +
  '<meta http-equiv="Content-Security-Policy" content="default-src \'none\'; style-src \'unsafe-inline\'">' +
  "<title>Talos · " + marker + "</title><style>body{margin:0}</style></head><body><div class=\"wrap\">" + marker + " — é ✓</div></body></html>\n";

function entry(slug, o = {}) {
  return {
    file: o.file === undefined ? slug + ".html" : o.file,
    updated: iso(NOW - (o.updatedAgo === undefined ? HOUR : o.updatedAgo)),
    line: "1 merged",
    provider: o.provider || "github",
    ...(o.noRoot ? {} : { root: "/work/" + slug }),
    tiles: { needs: o.needs || 0, in_flight: o.inFlight || 0, queued: 0, merged_7d: 2, tokens_7d: 10 },
    needs: o.rows || [],
    run: o.run || { going: false, lanes: 0 },
    state_read: o.readAgo === null ? null : iso(NOW - (o.readAgo === undefined ? 10 * MIN : o.readAgo)),
  };
}
const row = (n) => ({ issue: n, title: "Issue " + n, kind: "blocked", since: iso(NOW - 3 * HOUR), why: "why " + n, next: "next " + n, url: "https://github.com/o/r/issues/" + n });

function makeClock() {
  let t = NOW, id = 0;
  const iv = new Map();
  return {
    now: () => t,
    setInterval(fn, ms) { const k = ++id; iv.set(k, { fn, ms, next: t + ms }); return k; },
    clearInterval(k) { iv.delete(k); },
    async advance(ms) {
      const end = t + ms;
      for (;;) {
        let best = null;
        for (const v of iv.values()) if (v.next <= end && (!best || v.next < best.next)) best = v;
        if (!best) break;
        t = best.next; best.next += best.ms; best.fn();
        await settle(4);
      }
      t = end;
      await settle();
    },
  };
}

async function world(o = {}) {
  fs.rmSync(HOME, { recursive: true, force: true });
  fs.mkdirSync(path.join(HOME, "maps", ".refresh"), { recursive: true });
  const w = { reads: [], spawns: [], inflight: 0, maxInflight: 0, clock: makeClock(), registered: [], errors: [] };
  const write = (name, text) => fs.writeFileSync(path.join(HOME, "maps", name), text);
  w.write = write;
  if (o.registryText !== undefined) write("index.json", o.registryText);
  else if (o.entries) write("index.json", JSON.stringify(o.entries));
  for (const slug of Object.keys(o.entries || {})) {
    const f = o.entries[slug].file;
    if (typeof f === "string" && /^[A-Za-z0-9._-]+\.html$/.test(f) && !(o.noMapFor || []).includes(slug)) write(f, mapHtml(slug));
  }
  for (const [name, rec] of Object.entries(o.records || {})) write(".refresh/" + name + ".json", JSON.stringify(rec));
  const replies = o.replies || {};
  w.host = {
    async readFile(p) {
      w.reads.push(p);
      if (o.readFileThrows) throw new Error(o.readFileThrows);
      try { return new Uint8Array(fs.readFileSync(p)); } catch (e) { throw new Error("No such file or directory (os error 2): " + p); }
    },
    spawn(id, opts) {
      if (o.spawnThrows) throw new Error(o.spawnThrows);
      const s = { id, args: opts.args, killed: false };
      s.exited = new Promise((res, rej) => { s.exit = res; s.fail = rej; });
      s.say = (line) => opts.onStdout(new TextEncoder().encode(line + "\n"));
      s.kill = () => { s.killed = true; s.exit(null); };
      s.write = () => {}; s.end = () => {};
      w.inflight++; w.maxInflight = Math.max(w.maxInflight, w.inflight);
      s.exited.then(() => { w.inflight--; }, () => { w.inflight--; });
      w.spawns.push(s);
      allSpawns.push(s);
      const reply = replies[s.args[0]];
      if (o.rejectExited) setImmediate(() => s.fail(new Error(o.rejectExited)));
      else if (reply) setImmediate(() => { for (const l of reply.lines || []) s.say(l); s.exit(reply.rc === undefined ? 0 : reply.rc); });
      return s;
    },
  };
  const store = new Map();
  if (o.last) store.set("talos.map.last", o.last);
  w.storage = { getItem: (k) => (store.has(k) ? store.get(k) : null), setItem: (k, v) => { store.set(k, String(v)); }, removeItem: (k) => { store.delete(k); } };
  w.R = reactFor(w);
  const ctx = { react: w.R.React, pages: { register: (r) => { if (o.registerThrows) throw new Error("register boom"); w.registered.push(r); } }, host: w.host };
  const apply = () => P.apply(ctx, { now: w.clock.now, setInterval: w.clock.setInterval, clearInterval: w.clock.clearInterval, storage: w.storage, visible: () => true, theme: () => o.theme || "dark" });
  w.apply = apply;
  return w;
}
` + retiredIReact + `
async function mountPage(w) {
  w.apply();
  const reg = w.registered[0];
  w.page = w.R.mount(reg.component);
  await settle();
  return reg;
}
const page = (w) => w.page.tree;
const pageText = (w) => textOf(page(w));
`

// retiredIReact is the harnesses' one shared React, whose hooks serve
// whichever root is rendering.
const retiredIReact = `
function reactFor() {
  let current = null;
  const React = {
    createElement(type, props, ...children) { return { type, props: props || {}, children: children.flat(Infinity) }; },
    useState(init) { return current.useState(init); },
    useEffect(fn, deps) { return current.useEffect(fn, deps); },
  };
  return {
    React,
    mount(Component) {
      const hooks = [];
      let idx = 0, tree = null, effects = [], scheduled = false, dead = false;
      const api = {
        useState(init) {
          const i = idx++;
          if (!(i in hooks)) hooks[i] = { v: typeof init === "function" ? init() : init };
          const slot = hooks[i];
          return [slot.v, (nv) => { slot.v = typeof nv === "function" ? nv(slot.v) : nv; schedule(); }];
        },
        useEffect(fn, deps) {
          const i = idx++;
          const prev = hooks[i];
          if (!prev || !deps || deps.length !== prev.deps.length || deps.some((d, j) => d !== prev.deps[j])) {
            effects.push(() => {
              if (prev && prev.cleanup) prev.cleanup();
              const c = fn();
              hooks[i] = { deps, cleanup: typeof c === "function" ? c : null };
            });
          } else hooks[i] = prev;
        },
      };
      function render() {
        scheduled = false;
        if (dead) return;
        const saved = current;
        current = api; idx = 0; effects = [];
        try { tree = Component({}); } finally { current = saved; }
        const run = effects; effects = [];
        current = api;
        try { for (const e of run) e(); } finally { current = saved; }
      }
      function schedule() { if (!scheduled && !dead) { scheduled = true; Promise.resolve().then(render); } }
      render();
      return { get tree() { return tree; }, unmount() { dead = true; for (const h of hooks) if (h && h.cleanup) h.cleanup(); } };
    },
  };
}
`

// test-buzz-plugin.sh AC5-AC13, AC16 (#902): the Buzz plugin registers one
// primary page with a badge summing tiles.needs; orders cards needs-you,
// running, then newest; a stale card removes itself only after a confirm; at
// most 3 needs rows; the frame drops the refresh meta and adds data-theme
// inside sandbox "allow-same-origin allow-scripts"; a file name that is not a
// plain page is never read; freshness spawns redraw/refresh on the fake clock
// (one at a time, 15-minute pause after a failure, no retry on busy, killed on
// unmount); an unchanged re-read keeps srcdoc; edge states show one message
// and never throw; a project with no root spawns nothing; and every spawn is a
// documented `talos buzz` verb. AC12/AC13 read the messages the plugin ships
// now, which name `talos map` where the driver's named `talos.sh map`.
func TestRetiredIBuzzPluginUnderNode(t *testing.T) {
	node := retiredINode(t)
	retiredIHarness(t, node, retiredIBuzzPrelude+retiredIBuzzPluginCases+retiredIHarnessRun, map[string][]byte{})
}

const retiredIBuzzPluginCases = `
test("AC5 apply registers exactly one primary page with a badge", async () => {
  const w = await world({ entries: { a: entry("a", { needs: 2 }) } });
  w.apply();
  eq(w.registered.length, 1, "registrations");
  const r = w.registered[0];
  check(r.primary === true, "primary is not true");
  check(typeof r.badge === "function", "no badge component");
  check(typeof r.component === "function", "no page component");
  check(typeof r.id === "string" && r.id === r.id.toLowerCase(), "id is not a lowercase string");
});

test("AC5 the badge renders the sum of tiles.needs over the registry, nothing at 0", async () => {
  const w = await world({ entries: { a: entry("a", { needs: 2 }), b: entry("b", { needs: 3 }), c: entry("c") } });
  w.apply();
  let b = w.R.mount(w.registered[0].badge);
  await settle();
  eq(textOf(b.tree).trim(), "5", "badge text");
  b.unmount();
  const z = await world({ entries: { a: entry("a"), b: entry("b") } });
  z.apply();
  b = z.R.mount(z.registered[0].badge);
  await settle();
  check(b.tree === null || textOf(b.tree).trim() === "", "badge shows something at 0: " + JSON.stringify(b.tree));
  b.unmount();
});

const four = () => ({
  delta: entry("delta", { updatedAgo: 15 * DAY }),
  gamma: entry("gamma", { updatedAgo: 5 * HOUR }),
  beta: entry("beta", { updatedAgo: 1 * HOUR, run: { going: true, lanes: 1, issue: 12, role: "developer", stage_since: iso(NOW - 5 * MIN) } }),
  alpha: entry("alpha", { updatedAgo: 2 * DAY, needs: 4, rows: [row(1), row(2), row(3)] }),
});
test("AC6 card order is needs-you, then running, then the rest by updated newest first", async () => {
  const w = await world({ entries: four() });
  await mountPage(w);
  eq(cards(page(w)).map((c) => c.props["data-slug"]), ["alpha", "beta", "gamma", "delta"]);
  eq(P.orderEntries(four(), NOW).map((x) => x[0]), ["alpha", "beta", "gamma", "delta"], "orderEntries");
  check(pageText(w).includes("Running · developer on #12 · 5 min"), "run pill missing: " + pageText(w).slice(0, 300));
  check(pageText(w).includes("Idle · map 5 h old"), "idle pill missing");
});

test("AC6 a 15-day-old entry is stale with a Remove from list button that confirms in the card", async () => {
  const w = await world({ entries: four() });
  await mountPage(w);
  const by = (s) => cards(page(w)).find((c) => c.props["data-slug"] === s);
  eq(by("delta").props["data-stale"], "true");
  eq(by("gamma").props["data-stale"], "false");
  check(textOf(by("delta")).includes("Not updated in 15 days"), "stale pill missing");
  eq(buttonsIn(by("gamma"), "Remove from list").length, 0, "fresh card has a Remove button");
  const rm = buttonsIn(by("delta"), "Remove from list");
  eq(rm.length, 1, "stale card Remove buttons");
  click(rm[0]);
  await settle();
  eq(w.spawns.filter((s) => s.args[0] === "forget").length, 0, "forget spawned before the confirm");
  check(buttonsIn(by("delta"), "Remove").length === 1 && buttonsIn(by("delta"), "Cancel").length === 1, "no confirm step in the card");
  click(buttonsIn(by("delta"), "Remove")[0]);
  await settle();
  const f = w.spawns.filter((s) => s.args[0] === "forget");
  eq(f.length, 1, "forget spawns");
  eq(f[0].args, ["forget", "delta"]);
  eq(f[0].id, "talos");
});

test("AC7 a card shows at most 3 needs rows and +K more only above 3", async () => {
  const w = await world({ entries: {
    big: entry("big", { needs: 6, rows: [row(1), row(2), row(3), row(4)], updatedAgo: HOUR }),
    three: entry("three", { needs: 3, rows: [row(5), row(6), row(7)], updatedAgo: 2 * HOUR }),
    one: entry("one", { needs: 1, rows: [row(8)], updatedAgo: 3 * HOUR }),
  } });
  await mountPage(w);
  const by = (s) => cards(page(w)).find((c) => c.props["data-slug"] === s);
  const rows = (c) => all(c, (n) => n.type === "a");
  eq(rows(by("big")).length, 3, "big rows");
  check(textOf(by("big")).includes("+3 more · open map →"), "no +3 more: " + textOf(by("big")));
  eq(rows(by("three")).length, 3, "three rows");
  check(!textOf(by("three")).includes("more"), "+K more on a 3-need card");
  check(!textOf(by("one")).includes("more"), "+K more on a 1-need card");
  eq(rows(by("one"))[0].props.href, "https://github.com/o/r/issues/8", "row link");
});

test("AC8 the prepared frame HTML: no refresh, no base, data-theme, otherwise identical", async () => {
  const src = mapHtml("x");
  const out = P.prepareFrame(src, "dark");
  check(!/http-equiv=["']?refresh/i.test(out), "refresh meta left");
  check(!/<base\b/i.test(out), "a base element was added");
  check(out.includes('<html lang="en" data-theme="dark">'), "data-theme: " + out.slice(0, 80));
  const back = out.replace(' data-theme="dark"', "");
  eq(back, src.replace('<meta http-equiv="refresh" content="60">', ""), "the rest of the file");
  check(P.prepareFrame(src, "light").includes('data-theme="light"'), "light theme");
  check(P.prepareFrame(P.prepareFrame(src, "dark"), "light").includes('data-theme="light"'), "a second prepare switches the theme");
  eq(P.themeFromColor("rgb(20, 20, 24)", false), "dark");
  eq(P.themeFromColor("#fafafa", true), "light");
  eq(P.themeFromColor("", true), "dark", "falls back to prefers-color-scheme");
});

test("AC8 the iframe sandbox is exactly allow-same-origin allow-scripts and carries the prepared map", async () => {
  const w = await world({ entries: { p: entry("p") }, last: "p", theme: "dark" });
  await mountPage(w);
  const f = iframeOf(page(w));
  check(f, "no iframe in the project view");
  eq(f.props.sandbox, "allow-same-origin allow-scripts");
  eq(f.props.srcDoc, P.prepareFrame(mapHtml("p"), "dark"), "srcDoc");
});

test("AC9 a file of ../x.html, a/b.html or x.js is never read and a refused line shows", async () => {
  for (const bad of ["../x.html", "a/b.html", "x.js"]) {
    const w = await world({ entries: { ok: entry("ok", { updatedAgo: HOUR }), bad: entry("bad", { file: bad, updatedAgo: 2 * HOUR }) } });
    await mountPage(w);
    const open = all(cards(page(w)).find((c) => c.props["data-slug"] === "bad"), (n) => n.type === "button" && textOf(n) === "bad")[0];
    click(open);
    await settle();
    check(/refused/i.test(pageText(w)), "no refused line for " + bad + ": " + pageText(w).slice(0, 200));
    check(!iframeOf(page(w)), "a frame for " + bad);
    const base = bad.split("/").pop();
    check(!w.reads.some((p) => path.basename(p) === base || p.split("/").includes("..")), "readFile saw " + bad + ": " + JSON.stringify(w.reads));
  }
  const w = await world({ entries: { ok: entry("ok") }, last: "ok" });
  await mountPage(w);
  check(w.reads.some((p) => p.endsWith("/maps/index.json")), "control: index.json read not recorded");
  check(w.reads.some((p) => p.endsWith("/maps/ok.html")), "control: ok.html read not recorded");
});

const AUTO = { redraw: { lines: ["talos-buzz phase=render", "talos-buzz done map=/m/p.html"] }, refresh: { lines: ["talos-buzz phase=reading", "talos-buzz done map=/m/p.html"] } };
test("AC10 opening a project spawns redraw then refresh when state_read is 2 h old", async () => {
  const w = await world({ entries: { p: entry("p", { readAgo: 2 * HOUR }) }, last: "p", replies: AUTO });
  await mountPage(w);
  await settle();
  eq(w.spawns.map((s) => s.args), [["redraw", "p"], ["refresh", "p"]]);
});
test("AC10 opening a project spawns only redraw when state_read is 10 min old", async () => {
  const w = await world({ entries: { p: entry("p", { readAgo: 10 * MIN }) }, last: "p", replies: AUTO });
  await mountPage(w);
  await settle();
  eq(w.spawns.map((s) => s.args), [["redraw", "p"]]);
});
test("AC10 opening a project with a null state_read spawns redraw then refresh", async () => {
  const w = await world({ entries: { p: entry("p", { readAgo: null }) }, last: "p", replies: AUTO });
  await mountPage(w);
  eq(w.spawns.map((s) => s.args), [["redraw", "p"], ["refresh", "p"]]);
});
test("AC10 the Projects view refreshes stale projects one at a time", async () => {
  const w = await world({ entries: { a: entry("a", { readAgo: 2 * HOUR, updatedAgo: HOUR }), b: entry("b", { readAgo: 3 * HOUR, updatedAgo: 2 * HOUR }), c: entry("c", { readAgo: 5 * HOUR, updatedAgo: 3 * HOUR }), d: entry("d", { readAgo: 5 * MIN, updatedAgo: 4 * HOUR }) } });
  await mountPage(w);
  eq(w.spawns.map((s) => s.args), [["refresh", "a"]], "first");
  w.spawns[0].say("talos-buzz phase=reading");
  await settle();
  check(pageText(w).includes("Reading GitHub…"), "no reading footer: " + pageText(w).slice(0, 300));
  check(pageText(w).includes("refresh queued"), "no refresh queued footer");
  w.spawns[0].say("talos-buzz done map=/m/a.html"); w.spawns[0].exit(0);
  await settle();
  eq(w.spawns.map((s) => s.args.join(" ")), ["refresh a", "refresh b"], "second");
  w.spawns[1].exit(0);
  await settle();
  w.spawns[2].exit(0);
  await settle();
  eq(w.spawns.map((s) => s.args.join(" ")), ["refresh a", "refresh b", "refresh c"], "all three, none for the fresh one");
  eq(w.maxInflight, 1, "max processes at once");
});
const FAIL_AUTH = { refresh: { lines: ["talos-buzz phase=reading", "talos-buzz failed reason=auth detail=gh: not logged in"], rc: 1 }, redraw: AUTO.redraw };
test("AC10 after a failed reason=auth no automatic refresh runs for 15 min, a manual one does", async () => {
  const w = await world({ entries: { p: entry("p", { readAgo: 2 * HOUR }) }, last: "p", replies: FAIL_AUTH });
  await mountPage(w);
  await settle();
  eq(w.spawns.map((s) => s.args[0]), ["redraw", "refresh"], "first open");
  check(pageText(w).includes("gh auth login"), "no login hint: " + pageText(w).slice(0, 400));
  await w.clock.advance(60e3);
  click(buttonsIn(page(w), "← Projects")[0]);
  await settle();
  const open = () => click(all(cards(page(w))[0], (n) => n.type === "button" && textOf(n) === "p")[0]);
  open();
  await settle();
  eq(w.spawns.filter((s) => s.args[0] === "refresh").length, 1, "an automatic refresh ran inside 15 min");
  await w.clock.advance(16 * MIN);
  click(buttonsIn(page(w), "← Projects")[0]);
  await settle();
  check(w.spawns.filter((s) => s.args[0] === "refresh").length >= 2, "no automatic refresh after 15 min: " + JSON.stringify(w.spawns.map((s) => s.args)));
  const m = await world({ entries: { p: entry("p", { readAgo: 2 * HOUR }) }, last: "p", replies: FAIL_AUTH });
  await mountPage(m);
  await settle();
  const before = m.spawns.length;
  const btn = buttonsIn(page(m), "Refresh")[0];
  check(btn && !btn.props.disabled, "Refresh is disabled after a failure");
  click(btn);
  await settle();
  check(m.spawns.length > before && m.spawns.some((s, i) => i >= before && s.args[0] === "refresh"), "a manual Refresh did not run: " + JSON.stringify(m.spawns.map((s) => s.args)));
});
test("AC10 a failed refresh record also pauses automatic refreshes", async () => {
  const w = await world({ entries: { p: entry("p", { readAgo: 2 * HOUR }) }, last: "p", replies: AUTO,
    records: { "p.html": { started: iso(NOW - 8 * MIN), finished: iso(NOW - 5 * MIN), ok: false, reason: "network", detail: "dns" } } });
  await mountPage(w);
  await settle();
  eq(w.spawns.map((s) => s.args[0]), ["redraw"], "spawns with a failed record 5 min old");
});
test("AC10 a busy line causes no retry", async () => {
  const w = await world({ entries: { p: entry("p", { readAgo: 2 * HOUR }) }, last: "p", replies: { redraw: AUTO.redraw, refresh: { lines: ["talos-buzz busy since=" + iso(NOW - 20e3)] } } });
  await mountPage(w);
  await settle();
  eq(w.spawns.map((s) => s.args[0]), ["redraw", "refresh"]);
  check(pageText(w).includes("Reading GitHub… The map updates by itself"), "no already-reading line after the busy line");
  await w.clock.advance(120e3);
  eq(w.spawns.map((s) => s.args[0]), ["redraw", "refresh"], "after 2 min");
  check(pageText(w).includes("Still reading."), "the spinner went away while another process is reading");
});
test("AC10 spawned processes are killed on unmount", async () => {
  const w = await world({ entries: { p: entry("p", { readAgo: 2 * HOUR }) }, last: "p" });
  await mountPage(w);
  eq(w.spawns.length, 1);
  w.page.unmount();
  await settle();
  check(w.spawns[0].killed, "the redraw process was not killed");
});
test("UX the open project is remembered and a refresh shows its progress lines", async () => {
  const w = await world({ entries: { p: entry("p", { readAgo: 2 * HOUR }), q: entry("q", { updatedAgo: 2 * HOUR }) }, replies: { redraw: AUTO.redraw } });
  await mountPage(w);
  click(all(cards(page(w)).find((c) => c.props["data-slug"] === "p"), (n) => n.type === "button" && textOf(n) === "p")[0]);
  await settle();
  eq(w.storage.getItem("talos.map.last"), "p", "remembered");
  w.page.unmount();
  const again = w.R.mount(w.registered[0].component);
  await settle();
  check(iframeOf(again.tree), "the page did not reopen the last project");
  const s = w.spawns.find((x) => x.args[0] === "refresh");
  check(s, "no refresh spawned");
  s.say("talos-buzz phase=reading");
  await settle();
  check(textOf(again.tree).includes("The map updates by itself when it's done."), "no progress line");
  check(all(again.tree, (n) => n.props && n.props.role === "progressbar").length === 1, "no progress bar");
  await w.clock.advance(125e3);
  check(textOf(again.tree).includes("Still reading. It keeps going in the background; you can leave this page."), "no long-read line");
});

test("AC11 an unchanged map re-read does not replace srcdoc, a changed one does", async () => {
  const w = await world({ entries: { p: entry("p", { readAgo: 10 * MIN }) }, last: "p", replies: AUTO });
  await mountPage(w);
  const first = iframeOf(page(w)).props.srcDoc;
  const store = P.createStore({ host: w.host, now: w.clock.now, setInterval: w.clock.setInterval, clearInterval: w.clock.clearInterval, storage: w.storage, theme: () => "dark" });
  store.state.mounted = true;
  await store.loadRegistry();
  await store.openProject("p");
  await settle();
  eq(store.proj("p").swaps, 1, "swaps after the first load");
  await w.clock.advance(30e3);
  eq(iframeOf(page(w)).props.srcDoc, first, "srcDoc after an unchanged poll");
  check(w.reads.filter((p) => p.endsWith("/maps/p.html")).length >= 3, "the map was not re-read");
  await store.openProject("p");
  await settle();
  eq(store.proj("p").swaps, 1, "swaps after an unchanged re-read");
  w.write("p.html", mapHtml("changed"));
  await w.clock.advance(30e3);
  const after = iframeOf(page(w)).props.srcDoc;
  check(after !== first && after.includes("changed"), "srcDoc did not change with the map");
  await store.openProject("p");
  await settle();
  eq(store.proj("p").swaps, 2, "swaps after a changed re-read");
});

test("AC12 no registry shows the empty message", async () => {
  const w = await world({});
  await mountPage(w);
  check(pageText(w).includes("No Talos projects on this Mac yet. Run \x60talos map\x60 in a repo, or start a Talos run there."), pageText(w));
});
test("AC12 a corrupt registry shows one error line and Refresh all stays", async () => {
  const w = await world({ registryText: "{not json" });
  await mountPage(w);
  check(pageText(w).includes("Couldn't read the Talos project list"), pageText(w));
  eq(buttonsIn(page(w), "Refresh all").length, 1, "Refresh all");
  const b = await world({ registryText: "[1,2]" });
  await mountPage(b);
  check(pageText(b).includes("Couldn't read the Talos project list"), "a non-object registry");
  const r = await world({ entries: { a: entry("a") }, readFileThrows: "permission denied" });
  await mountPage(r);
  check(pageText(r).includes("permission denied"), "an unreadable registry");
});
test("AC12 a spawn that throws, or whose exited rejects, shows its message", async () => {
  for (const [opt, word] of [[{ spawnThrows: "no such process" }, "no such process"], [{ rejectExited: "pipe closed" }, "pipe closed"]]) {
    const w = await world({ entries: { p: entry("p", { readAgo: 2 * HOUR }) }, last: "p", ...opt });
    await mountPage(w);
    await settle();
    const text = pageText(w);
    check(text.includes(word) && /Couldn't/.test(text), "no message for " + word + ": " + text.slice(0, 400));
    check(iframeOf(page(w)), "the last map vanished for " + word);
  }
});
test("AC12 a spawn that exits non-zero with no output shows a message", async () => {
  const w = await world({ entries: { p: entry("p", { readAgo: 2 * HOUR }) }, last: "p", replies: { redraw: { lines: [], rc: 3 }, refresh: { lines: [], rc: 1 } } });
  await mountPage(w);
  await settle();
  const text = pageText(w);
  check(text.includes("printed nothing"), "no message: " + text.slice(0, 400));
  check(iframeOf(page(w)), "the last map vanished");
});
test("AC12 nothing throws out of apply, a component or an unhandled rejection", async () => {
  const w = await world({ entries: { p: entry("p") }, registerThrows: true });
  w.apply();
  const bad = { react: null, pages: null, host: null };
  P.apply(bad);
  P.apply(undefined);
  const e = await world({ registryText: '{"p": 5, "q": {"tiles": "x", "needs": "y", "file": 7}}' });
  await mountPage(e);
  const reg = e.registered[0];
  const b = e.R.mount(reg.badge);
  await settle();
  check(b.tree === null || typeof b.tree === "object", "badge");
  check(unhandled.length === 0, "unhandled rejections: " + unhandled.join("; "));
});

test("AC13 an entry with no root shows the last map and the not-redrawn message, spawns nothing", async () => {
  const w = await world({ entries: { old: entry("old", { noRoot: true, readAgo: 3 * HOUR }) }, last: "old", replies: AUTO });
  await mountPage(w);
  await settle();
  check(iframeOf(page(w)), "no last map");
  check(pageText(w).includes("Talos hasn't redrawn this project since the update. It will at its next stage, or run \x60talos map\x60 in the repo once."), "no message: " + pageText(w).slice(0, 300));
  check(buttonsIn(page(w), "Refresh")[0].props.disabled === true, "Refresh is enabled");
  await w.clock.advance(60e3);
  eq(w.spawns.length, 0, "spawns for a project with no root");
  click(buttonsIn(page(w), "← Projects")[0]);
  await settle();
  check(textOf(cards(page(w))[0]).includes("hasn't redrawn this project"), "the card has no message");
  click(buttonsIn(page(w), "Refresh all")[0]);
  await settle();
  eq(w.spawns.length, 0, "Refresh all spawned for a project with no root");
});

test("AC16 the plugin consumes talos buzz's documented verbs and lines as they are", async () => {
  eq(P.parseLine("talos-buzz phase=render"), { kind: "phase", phase: "render" });
  eq(P.parseLine("talos-buzz done map=/m/p.html warn=merged-unavailable"), { kind: "done", map: "/m/p.html", warn: "merged-unavailable" });
  eq(P.parseLine("talos-buzz done forgot=p"), { kind: "done", forgot: "p" });
  eq(P.parseLine("talos-buzz busy since=2026-11-11T12:00:00Z"), { kind: "busy", since: "2026-11-11T12:00:00Z" });
  eq(P.parseLine("talos-buzz failed reason=auth detail=gh auth login"), { kind: "failed", reason: "auth", detail: "gh auth login" });
  eq(P.parseLine("talos-buzz error=root-invalid"), { kind: "error", reason: "root-invalid" });
  eq(P.parseLine("some other output"), null, "a line that is not talos-buzz's");
  check(allSpawns.length > 0, "no spawn was recorded by the earlier tests");
  for (const s of allSpawns) {
    check(s.id === "talos" && s.args.length === 2 && ["redraw", "refresh", "forget", "open"].includes(s.args[0]), "an undocumented spawn: " + JSON.stringify([s.id, s.args]));
  }
});
`

// retiredIMapPage draws the map of a checkout for o/r with `talos map` and
// returns the page and TALOS_HOME. The registry may already list other projects.
func retiredIMapPage(t *testing.T, registry string) (string, []byte) {
	t.Helper()
	root := eventCheckout(t, `{"vcs":{"provider":"github","repo":"o/r"},"map":{"enabled":false}}`)
	retiredISandbox(t)
	t.Setenv("TALOS_NOW", "1767225600")
	t.Chdir(root)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TALOS_HOME", home)
	if registry != "" {
		if err := os.MkdirAll(filepath.Join(home, "maps"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, "maps", "index.json"), []byte(registry), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	page := filepath.Join(home, "maps", "o-r.html")
	var stdout, stderr bytes.Buffer
	if code := runMap(t.Context(), nil, &stdout, &stderr); code != 0 || stdout.String() != "map="+page+"\n" {
		t.Fatalf("map: %d %q %q", code, stdout.String(), stderr.String())
	}
	raw, err := os.ReadFile(page)
	if err != nil {
		t.Fatal(err)
	}
	return home, raw
}

// retiredIBuzzLinksPrelude is test-buzz-plugin-links-917.sh's harness up to its
// first case: the plugin's world with a stand-in frame document.
const retiredIBuzzLinksPrelude = `import fs from "node:fs";
import path from "node:path";
import { pathToFileURL } from "node:url";

const [pluginFile, work] = process.argv.slice(2);
const HOME = path.join(work, "home");
const rendered = path.join(work, "plugin.rendered.mjs");
fs.writeFileSync(rendered, fs.readFileSync(pluginFile, "utf8").split("__TALOS_HOME__").join(HOME));
const P = await import(pathToFileURL(rendered).href);

const tests = [];
const test = (label, fn) => tests.push([label, fn]);
const check = (cond, detail) => { if (!cond) throw new Error(detail || "assertion failed"); };
const eq = (got, want, what) => {
  if (JSON.stringify(got) !== JSON.stringify(want)) {
    throw new Error((what ? what + ": " : "") + "expected " + JSON.stringify(want) + " got " + JSON.stringify(got));
  }
};
const unhandled = [];
process.on("unhandledRejection", (e) => unhandled.push(String(e && e.message || e)));
const settle = async (n = 30) => { for (let i = 0; i < n; i++) await new Promise((r) => setImmediate(r)); };

const walk = (n, f) => { if (n && typeof n === "object") { f(n); for (const c of n.children || []) walk(c, f); } };
const all = (tree, pred) => { const r = []; walk(tree, (n) => { if (pred(n)) r.push(n); }); return r; };
const textOf = (n) => (n == null || n === false ? "" : typeof n === "object" ? (n.children || []).map(textOf).join("") : String(n));
const buttonsIn = (tree, label) => all(tree, (n) => n.type === "button" && textOf(n).trim() === label);
const iframeOf = (tree) => all(tree, (n) => n.type === "iframe")[0];
const needRowsOf = (tree) => all(tree, (n) => n.type === "a" && String(n.props.className || "").includes("tmap-need"));

const MIN = 60e3, HOUR = 3600e3;
const NOW = Date.parse("2026-11-11T12:00:00Z");
const iso = (ms) => new Date(ms).toISOString().replace(/\.\d+Z$/, "Z");
const mapHtml = (marker) => '<!doctype html><html lang="en"><head><meta charset="utf-8"><meta http-equiv="refresh" content="60">' +
  '<meta http-equiv="Content-Security-Policy" content="default-src \'none\'; style-src \'unsafe-inline\'">' +
  "<title>Talos · " + marker +'</title></head><body><a href="https://github.com/o/r/pull/7">PR</a></body></html>\n';
const row = (n) => ({ issue: n, title: "Issue " + n, kind: "blocked", since: iso(NOW - 3 * HOUR), why: "why " + n, next: "next " + n, url: "https://github.com/o/r/issues/" + n });
function entry(slug, o = {}) {
  return {
    file: slug + ".html", updated: iso(NOW - HOUR), line: "1 merged", provider: "github", root: "/work/" + slug,
    tiles: { needs: (o.rows || []).length, in_flight: 0, queued: 0, merged_7d: 2, tokens_7d: 10 },
    needs: o.rows || [], run: { going: false, lanes: 0 }, state_read: iso(NOW - 10 * MIN),
  };
}

function makeClock() {
  let t = NOW, id = 0;
  return { now: () => t, setInterval() { return ++id; }, clearInterval() {} };
}

async function world(o = {}) {
  fs.rmSync(HOME, { recursive: true, force: true });
  fs.mkdirSync(path.join(HOME, "maps", ".refresh"), { recursive: true });
  const w = { spawns: [], clock: makeClock(), registered: [] };
  fs.writeFileSync(path.join(HOME, "maps", "index.json"), JSON.stringify(o.entries));
  for (const slug of Object.keys(o.entries)) fs.writeFileSync(path.join(HOME, "maps", o.entries[slug].file), mapHtml(slug));
  const replies = o.replies || {};
  w.host = {
    async readFile(p) { return new Uint8Array(fs.readFileSync(p)); },
    spawn(id, opts) {
      const s = { id, args: opts.args, killed: false, resolved: false };
      s.exited = new Promise((res, rej) => { s.exit = (v) => { s.resolved = true; res(v); }; s.fail = rej; });
      s.say = (line) => opts.onStdout(new TextEncoder().encode(line + "\n"));
      s.kill = () => { s.killed = true; s.exit(null); };
      w.spawns.push(s);
      const reply = replies[s.args[0]];
      if (reply && reply.reject) setImmediate(() => s.fail(new Error(reply.reject)));
      else if (reply) setImmediate(() => { for (const l of reply.lines || []) s.say(l); s.exit(reply.rc === undefined ? 0 : reply.rc); });
      return s;
    },
  };
  const store = new Map();
  if (o.last) store.set("talos.map.last", o.last);
  w.storage = { getItem: (k) => (store.has(k) ? store.get(k) : null), setItem: (k, v) => { store.set(k, String(v)); }, removeItem: (k) => { store.delete(k); } };
  w.R = reactFor();
  const ctx = { react: w.R.React, pages: { register: (r) => { w.registered.push(r); } }, host: w.host };
  w.apply = () => P.apply(ctx, { now: w.clock.now, setInterval: w.clock.setInterval, clearInterval: w.clock.clearInterval, storage: w.storage, visible: () => true, theme: () => "dark" });
  return w;
}
` + retiredIReact + `
async function mountPage(w) {
  w.apply();
  w.page = w.R.mount(w.registered[0].component);
  await settle();
}
const page = (w) => w.page.tree;
const opens = (w) => w.spawns.filter((s) => s.args[0] === "open-url").map((s) => s.args);

function frameDoc(ids = []) {
  const listeners = {};
  const els = {};
  for (const id of ids) els[id] = { id };
  return {
    listeners, els, location: { hash: "" },
    addEventListener(type, fn) { (listeners[type] = listeners[type] || []).push(fn); },
    getElementById: (id) => els[id] || null,
  };
}
function fire(doc, type, href, extra = {}) {
  const a = href === null ? null : { getAttribute: (n) => (n === "href" ? href : null) };
  const ev = {
    type, button: 0, defaultPrevented: false, preventDefault() { this.defaultPrevented = true; },
    target: { closest: (sel) => (sel === "a[href]" || sel === "a" ? a : null) },
    ...extra,
  };
  for (const fn of doc.listeners[type] || []) fn(ev);
  return ev;
}
function loadFrame(w, doc) {
  const f = iframeOf(page(w));
  check(f && typeof f.props.onLoad === "function", "the map iframe has no onLoad handler");
  const el = { contentDocument: doc };
  f.props.onLoad({ target: el, currentTarget: el });
}
const projectWorld = (o = {}) => world({ entries: { p: entry("p", { rows: [row(5)] }) }, last: "p", ...o });
`

// test-buzz-plugin-links-917.sh (#917, #1391, #1413): in the framed map every
// link goes through `talos buzz`: an http(s) click or middle-click spawns
// open-url with default prevented; mailto:, javascript: and file: spawn
// nothing; a #fragment sets the frame's hash (kept across a replaced document,
// reset for another project); a Talos link spawns open <slug> <page>; a profile
// button opens the dashboard; a page whose head has no script-stopping CSP is
// not framed, while the page `talos map` writes is; needs rows open on click
// and Enter without waiting for a refresh; failures show their message.
func TestRetiredIBuzzPluginLinks(t *testing.T) {
	node := retiredINode(t)
	_, page := retiredIMapPage(t, "")
	retiredIHarness(t, node, retiredIBuzzLinksPrelude+retiredIBuzzLinksCases+retiredIHarnessRun, map[string][]byte{"real.html": page, "map.html": page})
}

const retiredIBuzzLinksCases = `
test("AC9 prepareFrame adds no <base> element", async () => {
  const out = P.prepareFrame(mapHtml("x"), "dark");
  check(!/<base\b/i.test(out), "a <base> is left: " + out.slice(0, 120));
  check(!/http-equiv=["']?refresh/i.test(out), "the refresh meta is left");
  check(out.includes('data-theme="dark"'), "data-theme is gone");
});

test("AC61 the map iframe's sandbox is allow-same-origin allow-scripts, on the page talos map writes", async () => {
  const w = await projectWorld();
  fs.writeFileSync(path.join(HOME, "maps", "p.html"), fs.readFileSync(path.join(work, "real.html"), "utf8"));
  await mountPage(w);
  const f = iframeOf(page(w));
  check(f, "no iframe in the project view");
  eq(f.props.sandbox, "allow-same-origin allow-scripts");
});

test("AC62 a page whose head has no CSP that stops scripts is not framed", async () => {
  const meta = (c) => '<meta http-equiv="Content-Security-Policy" content="' + c + '">';
  const doc = (head, body = "") => '<!doctype html><html lang="en"><head><meta charset="utf-8">' + head + "<title>x</title></head><body>" + body + "</body></html>";
  const good = meta("default-src 'none'; style-src 'unsafe-inline'");
  const bad = {
    "no CSP": doc(""),
    "no default-src 'none'": doc(meta("default-src 'self'")),
    "default-src with a second source": doc(meta("default-src 'none' https:")),
    "script-src too": doc(meta("default-src 'none'; script-src 'unsafe-inline'")),
    "script-src-attr too": doc(meta("default-src 'none'; Script-Src-Attr 'unsafe-inline'")),
    "an entity in the policy": doc(meta("default-src 'none'; &#115;cript-src *")),
    "a second policy with script-src": doc(good + meta("script-src *")),
    "CSP in the body": doc("", good),
    "CSP in a comment": doc("<!-- " + good + " -->"),
    "CSP inside an attribute": doc("<meta name=\"x\" content='" + good + "'>"),
    "a script before the CSP": doc("<script>1</script>" + good),
    "a script before <head>": "<script>1</script>" + doc(good),
    "a handler on <html>": '<html onload="1"><body>' + good,
  };
  for (const [name, html] of Object.entries(bad)) {
    const w = await projectWorld();
    fs.writeFileSync(path.join(HOME, "maps", "p.html"), html);
    await mountPage(w);
    check(!iframeOf(page(w)), name + ": the page was framed");
    check(/doesn't show it/.test(textOf(page(w))), name + ": no error in its place: " + textOf(page(w)).slice(0, 300));
    w.page.unmount();
  }
});

test("AC10 a click on an http(s) link in the frame spawns open-url with the URL, default prevented", async () => {
  const w = await projectWorld();
  await mountPage(w);
  const doc = frameDoc(["needs"]);
  loadFrame(w, doc);
  const ev = fire(doc, "click", "https://github.com/o/r/pull/7");
  check(ev.defaultPrevented, "the default was not prevented");
  eq(opens(w), [["open-url", "p", "https://github.com/o/r/pull/7"]]);
  const http = fire(doc, "click", "http://example.test/x");
  check(http.defaultPrevented, "an http link default was not prevented");
  eq(opens(w).length, 2, "http link spawns");
});

test("AC63 a click on #needs sets the frame's location.hash and spawns nothing", async () => {
  const w = await projectWorld();
  await mountPage(w);
  const doc = frameDoc(["needs", "range-7d"]);
  loadFrame(w, doc);
  eq(doc.location.hash, "", "hash before any click");
  const ev = fire(doc, "click", "#needs");
  check(ev.defaultPrevented, "the default was not prevented");
  eq(doc.location.hash, "#needs");
  fire(doc, "click", "#range-7d");
  eq(doc.location.hash, "#range-7d");
  for (const href of ["#nowhere", "#"]) {
    check(fire(doc, "click", href).defaultPrevented, href + ": the default was not prevented");
    eq(doc.location.hash, "#range-7d", href + " changed the hash");
  }
  eq(w.spawns.filter((s) => s.args[0] === "open" || s.args[0] === "open-url"), [], "spawned");
});

test("AC63 every theme chip on the page talos map writes sets the frame's fragment", async () => {
  const map = fs.readFileSync(path.join(work, "map.html"), "utf8");
  const body = map.slice(map.indexOf("<body"));
  const chips = [...body.matchAll(/href="(#ui-[a-z]+)"/g)].map((m) => m[1]);
  eq(chips, ["#ui-auto", "#ui-light", "#ui-dark"], "the chips on the page");
  const w = await projectWorld();
  await mountPage(w);
  const doc = frameDoc([...body.matchAll(/ id="([^"]+)"/g)].map((m) => m[1]));
  loadFrame(w, doc);
  for (const href of ["#ui-dark", "#ui-auto", "#ui-light", "#ui-auto"]) {
    fire(doc, "click", href);
    eq(doc.location.hash, href);
  }
});

test("AC64 the last fragment is set again in a replaced document; another project starts with none", async () => {
  const w = await world({ entries: { p: entry("p"), q: entry("q") }, last: "p" });
  await mountPage(w);
  const first = frameDoc(["needs"]);
  loadFrame(w, first);
  fire(first, "click", "#needs");
  const second = frameDoc(["needs"]);
  loadFrame(w, second);
  eq(second.location.hash, "#needs", "the replaced document");
  const pick = async (slug) => { all(page(w), (n) => n.type === "select")[0].props.onChange({ target: { value: slug } }); await settle(); };
  await pick("q");
  const other = frameDoc(["needs"]);
  loadFrame(w, other);
  eq(other.location.hash, "", "another project");
  await pick("p");
  const again = frameDoc(["needs"]);
  loadFrame(w, again);
  eq(again.location.hash, "", "back on the first project");
});

test("AC65 a click or middle-click on a Talos link spawns open <slug> <page>", async () => {
  const w = await projectWorld();
  await mountPage(w);
  const doc = frameDoc();
  loadFrame(w, doc);
  const links = [["/", "/"], ["/global", "/global"], ["/project/acme/widget", "/project/acme/widget"],
    ["/map/q.html", "/map/q.html"], ["acme-widget.html", "/map/acme-widget.html"]];
  for (const [href, want] of links) {
    for (const [type, extra] of [["click", {}], ["auxclick", { button: 1 }]]) {
      const n = w.spawns.length;
      check(fire(doc, type, href, extra).defaultPrevented, type + " " + href + ": the default was not prevented");
      eq(w.spawns.slice(n).map((s) => s.args), [["open", "p", want]], type + " " + href);
    }
  }
  const n = w.spawns.length;
  for (const href of ["/other", "//host/x", "mailto:a@b.test", "x.htm", "sub/x.html", "/map/sub/x.html", "/project/", "/global?x=1"]) {
    check(fire(doc, "click", href).defaultPrevented, href + ": the default was not prevented");
    fire(doc, "auxclick", href, { button: 1 });
  }
  eq(w.spawns.slice(n).map((s) => s.args), [], "another link spawned");
});

test("AC6 a profile button in a framed map opens that project's dashboard; a disabled one does nothing", async () => {
  const w = await projectWorld();
  await mountPage(w);
  const doc = frameDoc();
  loadFrame(w, doc);
  const press = (disabled) => {
    const button = { disabled };
    return fire(doc, "click", null, { target: { closest: (sel) => (sel === "button[data-switch-profile]" ? button : null) } });
  };
  const spawned = () => w.spawns.filter((s) => s.args[0] === "open").map((s) => s.args);
  press(true);
  eq(spawned(), [], "a disabled button spawned");
  check(press(false).defaultPrevented, "the default was not prevented");
  eq(spawned(), [["open", "p", "/map/p.html"]]);
});

test("AC66 Open in browser spawns open <slug> and shows the script's reason", async () => {
  const w = await world({ entries: { p: entry("p") }, last: "p",
    replies: { redraw: { lines: ["talos-buzz done map=/m/p.html"] }, open: { lines: ["talos-buzz failed reason=dashboard-unavailable"], rc: 1 } } });
  await mountPage(w);
  buttonsIn(page(w), "Open in browser")[0].props.onClick({});
  await settle();
  eq(w.spawns.filter((s) => s.args[0] === "open").map((s) => s.args), [["open", "p"]]);
  check(textOf(page(w)).includes("dashboard-unavailable"), "no reason shown: " + textOf(page(w)).slice(0, 300));
});

test("AC12 a click on a mailto: link is prevented and spawns nothing", async () => {
  const w = await projectWorld();
  await mountPage(w);
  const doc = frameDoc();
  loadFrame(w, doc);
  for (const href of ["mailto:a@b.test", "javascript:alert(1)", "file:///etc/passwd"]) {
    const ev = fire(doc, "click", href);
    check(ev.defaultPrevented, href + ": the default was not prevented");
  }
  eq(w.spawns.filter((s) => s.args[0] === "open-url"), [], "spawned");
});

test("AC13 auxclick button 1 on an http(s) link opens it; another button does not", async () => {
  const w = await projectWorld();
  await mountPage(w);
  const doc = frameDoc();
  loadFrame(w, doc);
  const mid = fire(doc, "auxclick", "https://github.com/o/r/pull/7", { button: 1 });
  check(mid.defaultPrevented, "middle click default not prevented");
  eq(opens(w), [["open-url", "p", "https://github.com/o/r/pull/7"]]);
  fire(doc, "auxclick", "https://github.com/o/r/pull/7", { button: 2 });
  eq(opens(w).length, 1, "a right button spawned");
});

test("AC14 a second load with a new document attaches the listener again", async () => {
  const w = await projectWorld();
  await mountPage(w);
  loadFrame(w, frameDoc());
  const second = frameDoc();
  loadFrame(w, second);
  const ev = fire(second, "click", "https://github.com/o/r/pull/7");
  check(ev.defaultPrevented, "the default was not prevented in the new document");
  eq(opens(w), [["open-url", "p", "https://github.com/o/r/pull/7"]]);
});

test("AC15 a primary click on a needs row, and Enter on it, open its URL; the href stays", async () => {
  const w = await world({ entries: { p: entry("p", { rows: [row(5)] }) } });
  await mountPage(w);
  const r = needRowsOf(page(w))[0];
  check(r, "no needs row on the projects view");
  eq(r.props.href, "https://github.com/o/r/issues/5", "row href");
  const click = { button: 0, defaultPrevented: false, preventDefault() { this.defaultPrevented = true; } };
  r.props.onClick(click);
  check(click.defaultPrevented, "click default not prevented");
  eq(opens(w), [["open-url", "p", "https://github.com/o/r/issues/5"]]);
  const key = { key: "Enter", defaultPrevented: false, preventDefault() { this.defaultPrevented = true; } };
  r.props.onKeyDown(key);
  check(key.defaultPrevented, "Enter default not prevented");
  eq(opens(w).length, 2, "Enter spawns");
  const other = { key: "a", defaultPrevented: false, preventDefault() { this.defaultPrevented = true; } };
  r.props.onKeyDown(other);
  eq(opens(w).length, 2, "another key spawned");
  eq(needRowsOf(page(w))[0].props.href, "https://github.com/o/r/issues/5", "row href after");
});

test("AC16 a needs-row click spawns open-url before a running refresh resolves", async () => {
  const w = await world({ entries: { p: entry("p", { rows: [row(5)] }) } });
  await mountPage(w);
  buttonsIn(page(w), "Refresh all")[0].props.onClick({});
  await settle();
  const busy = w.spawns.filter((s) => s.args[0] !== "open-url");
  check(busy.length >= 1 && !busy[0].resolved, "fixture: no refresh/redraw spawn is running");
  needRowsOf(page(w))[0].props.onClick({ button: 0, preventDefault() {} });
  const open = w.spawns.filter((s) => s.args[0] === "open-url");
  eq(open.length, 1, "open-url spawns");
  check(!busy[0].resolved, "the earlier spawn resolved first");
});

test("AC17 an open-url that exits non-zero with a failed line shows its message", async () => {
  const w = await world({
    entries: { p: entry("p", { rows: [row(5)] }) },
    replies: { "open-url": { lines: ["talos-buzz failed reason=failed detail=no browser here"], rc: 1 } },
  });
  await mountPage(w);
  needRowsOf(page(w))[0].props.onClick({ button: 0, preventDefault() {} });
  await settle();
  const text = textOf(page(w));
  check(text.includes("no browser here"), "no message on the projects view: " + text.slice(0, 300));
  w.page.unmount();
  const v = await projectWorld({ replies: { "open-url": { lines: ["talos-buzz failed reason=failed detail=no browser here"], rc: 1 } } });
  await mountPage(v);
  const doc = frameDoc();
  loadFrame(v, doc);
  fire(doc, "click", "https://github.com/o/r/pull/7");
  await settle();
  check(textOf(page(v)).includes("no browser here"), "no message on the project view");
});

test("AC17 an open-url spawn that rejects shows a message", async () => {
  const w = await world({
    entries: { p: entry("p", { rows: [row(5)] }) },
    replies: { "open-url": { reject: "spawn exploded" } },
  });
  await mountPage(w);
  needRowsOf(page(w))[0].props.onClick({ button: 0, preventDefault() {} });
  await settle();
  check(textOf(page(w)).includes("spawn exploded"), "no message: " + textOf(page(w)).slice(0, 300));
});
`

// test-buzz-fleet-frame.sh AC1-AC5 (#1440): `talos map` saves maps/fleet.html
// next to the maps, holding a card for every registered project (one whose
// folder is gone too), the CSP, and no script, form or dead Remove button.
// Buzz frames it when it stops scripts, else shows its own cards; in the frame
// a map link shows that map and a project link spawns open <slug> <page>; only
// the container holding the frame grows to fill the page. `map --forget`
// rewrites it without the project. (AC6, the registry lock being free while the
// page is built, is a property of the driver's Python helper: the native draw
// unlocks before it reads the checkouts, internal/projectmap/registry.go.)
func TestRetiredIBuzzFleetFrame(t *testing.T) {
	node := retiredINode(t)
	gone := filepath.Join(t.TempDir(), "nowhere")
	home, _ := retiredIMapPage(t, `{"o/gone":{"root":`+strconv.Quote(gone)+`,"file":"g.html"}}`)
	fleetPath := filepath.Join(home, "maps", "fleet.html")
	fleet, err := os.ReadFile(fleetPath)
	if err != nil {
		t.Fatalf("AC1 maps/fleet.html is not written: %v", err)
	}
	projects := func(page []byte) []string {
		var got []string
		for _, m := range regexp.MustCompile(`data-project="([^"]+)"`).FindAllSubmatch(page, -1) {
			got = append(got, string(m[1]))
		}
		return got
	}
	if got := strings.Join(projects(fleet), " "); got != "o/gone o/r" && got != "o/r o/gone" {
		t.Errorf("AC1 fleet.html cards: %q, want o/gone and o/r", got)
	}
	if !bytes.Contains(fleet, []byte("default-src 'none'")) || bytes.Contains(fleet, []byte("<script")) || bytes.Contains(fleet, []byte("<form")) || regexp.MustCompile(`<button[^>]*data-forget`).Match(fleet) {
		t.Errorf("AC1 fleet.html must hold the CSP and no script, form or Remove button:\n%s", fleet)
	}
	retiredIHarness(t, node, retiredIBuzzLinksPrelude+retiredIBuzzFleetCases+retiredIHarnessRun, map[string][]byte{"fleet.html": fleet})

	var out, diag bytes.Buffer
	if code := runMap(t.Context(), []string{"--forget", "o/gone"}, &out, &diag); code != 0 || out.String() != "forgot=o/gone\n" {
		t.Fatalf("AC5 map --forget: %d %q %q", code, out.String(), diag.String())
	}
	after, err := os.ReadFile(fleetPath)
	if got := projects(after); err != nil || len(got) != 1 || got[0] != "o/r" {
		t.Errorf("AC5 --forget left fleet.html with %q: %v", got, err)
	}
}

const retiredIBuzzFleetCases = `
const FLEET = fs.readFileSync(path.join(work, "fleet.html"), "utf8");
const putFleet = (text) => fs.writeFileSync(path.join(HOME, "maps", "fleet.html"), text);
const fleetWorld = async (text) => {
  const w = await projectWorld({ last: undefined });
  if (text !== null) putFleet(text);
  await mountPage(w);
  return w;
};
const cardsOf = (w) => all(page(w), (n) => String(n.props.className || "") === "tmap-cards").length;

test("AC2 the plugin frames fleet.html when it stops scripts, else shows the cards page", async () => {
  let w = await fleetWorld(FLEET);
  check(iframeOf(page(w)) && iframeOf(page(w)).props.srcDoc.includes('data-project="o/r"'), "the saved Fleet page is not framed");
  eq(cardsOf(w), 0, "cards beside the frame");
  for (const [name, text] of [["missing", null], ["no CSP", FLEET.replace(/<meta http-equiv="Content-Security-Policy"[^>]*>/, "")]]) {
    w = await fleetWorld(text);
    check(!iframeOf(page(w)) && cardsOf(w) === 1, name + ": the cards page is not shown");
  }
});

test("AC3 a map link shows the map and spawns nothing; a project link spawns open <slug> <page>", async () => {
  for (const href of ["/map/p.html", "p.html"]) {
    const w = await fleetWorld(FLEET);
    const doc = frameDoc();
    loadFrame(w, doc);
    check(fire(doc, "click", href).defaultPrevented, href + ": the default was not prevented");
    await settle();
    eq(iframeOf(page(w)).props.title, "Talos project map: p", href);
    eq(w.spawns.length, 0, href + " spawned");
  }
  const w = await fleetWorld(FLEET);
  const doc = frameDoc();
  loadFrame(w, doc);
  fire(doc, "click", "/project/p");
  await settle();
  eq(w.spawns.map((s) => s.args), [["open", "p", "/project/p"]]);
});

test("AC4 only the container that holds the Fleet frame grows to fill the page", async () => {
  for (const [text, want] of [[FLEET, true], [null, false]]) {
    const w = await fleetWorld(text);
    const has = all(page(w), (n) => String(n.props.className || "").split(" ").includes("tmap-projects"))[0].props.className.split(" ");
    const css = textOf(all(page(w), (n) => n.type === "style")[0]);
    const decls = [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)]
      .filter(([, sel]) => /^(\.[\w-]+)+$/.test(sel.trim()) && sel.trim().slice(1).split(".").every((c) => has.includes(c)))
      .map(([, , body]) => body).join(";").split(";");
    eq([decls.includes("flex:1 1 auto"), decls.includes("min-height:0")], [want, want], want ? "fleet frame" : "cards");
  }
});
`

// test-buzz-open-url-917.sh (#917, #1391): `talos buzz open-url <slug> <url>`
// opens only a URL the project's map page links (entity-escaped too) or one of
// its needs[].url; any other https URL is url-not-on-map; javascript:, file:,
// a space, a newline, over 2048 characters, ftp: and the empty string are
// bad-url even when the page links them; an unknown slug is unknown-slug;
// open-url takes 3 arguments, open 2 or 3 (a page, never a URL) and every
// other verb 2. A refusal writes neither the registry nor maps/.refresh/.
// The opener itself (/usr/bin/open or xdg-open, AC1's argv and stdin, AC6, AC8
// on success) has no seam a test may use without launching a browser, so the
// accepted URLs are proved on the guards runBuzz applies before it.
func TestRetiredIBuzzOpenURLGuards(t *testing.T) {
	home := buzzFixture(t)
	const onMap, escaped, needs, offMap = "https://github.com/o/r/issues/12", "https://github.com/o/r/issues/12?a=1&b=2", "https://github.com/o/r/issues/99", "https://github.com/o/r/issues/404"
	long := "https://github.com/" + strings.Repeat("a", 2100)
	space, newline := "https://github.com/o/r/issues/1 2", "https://github.com/o/r/issues/1\n2"
	registry, err := json.Marshal(map[string]any{"a/b": map[string]any{"root": filepath.Join(home, "checkout"), "file": "project.html",
		"needs": []map[string]any{{"issue": 99, "url": needs}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "maps", "index.json"), registry, 0o600); err != nil {
		t.Fatal(err)
	}
	var page strings.Builder
	page.WriteString("<!doctype html><html><body>")
	for _, href := range []string{onMap, "https://github.com/o/r/issues/12?a=1&amp;b=2", "javascript:alert(1)", "file:///etc/passwd", space, long} {
		fmt.Fprintf(&page, `<a href="%s">x</a>`, href)
	}
	page.WriteString(`<a href="#needs">n</a></body></html>` + "\n")
	if err := os.WriteFile(filepath.Join(home, "maps", "project.html"), []byte(page.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	pageBytes := []byte(page.String())
	entry := registry[len(`{"a/b":`) : len(registry)-1]

	// AC1/AC2: the URLs runBuzz lets through to the opener.
	if !buzzURL(onMap) || !buzzHref(pageBytes, onMap) {
		t.Error("AC1 a URL on the map page is not accepted")
	}
	if !buzzURL(escaped) || !buzzHref(pageBytes, escaped) {
		t.Error("AC1 an href written with &amp; does not match after unescape")
	}
	if !buzzURL(needs) || buzzHref(pageBytes, needs) || !buzzNeed(entry, needs) {
		t.Error("AC2 a URL only in needs[].url is not accepted from the entry")
	}

	before, err := os.ReadFile(filepath.Join(home, "maps", "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	refuse := func(what, reason string, args ...string) {
		t.Helper()
		var out, diag bytes.Buffer
		if rc := runBuzz(t.Context(), args, &out, &diag); rc != 2 || out.String() != "talos-buzz error="+reason+"\n" {
			t.Errorf("%s: %q gave %d %q %q, want error=%s", what, args, rc, out.String(), diag.String(), reason)
		}
	}
	refuse("AC3 a URL on neither list", "url-not-on-map", "open-url", "a/b", offMap)
	refuse("AC3 a prefix of a map URL", "url-not-on-map", "open-url", "a/b", "https://github.com/o/r/issues/1")
	refuse("AC3 http for an https href", "url-not-on-map", "open-url", "a/b", "http://github.com/o/r/issues/12")
	for _, bad := range []string{"javascript:alert(1)", "file:///etc/passwd", space, newline, long, "", "ftp://github.com/o/r", onMap + " "} {
		refuse("AC4 a bad URL, even one on the map page", "bad-url", "open-url", "a/b", bad)
	}
	refuse("AC5 an unknown slug", "unknown-slug", "open-url", "no/such", onMap)
	refuse("AC7 open-url with 2 arguments", "usage", "open-url", "a/b")
	refuse("AC7 open-url with 4 arguments", "usage", "open-url", "a/b", onMap, "extra")
	for _, verb := range []string{"redraw", "refresh", "forget"} {
		refuse("AC7 "+verb+" with 3 arguments", "usage", verb, "a/b", onMap)
	}
	refuse("AC7 open with 4 arguments", "usage", "open", "a/b", "/global", "extra")
	refuse("AC7 open with a URL as its page", "bad-page", "open", "a/b", onMap)
	if after, err := os.ReadFile(filepath.Join(home, "maps", "index.json")); err != nil || !bytes.Equal(before, after) {
		t.Errorf("AC8 a refusal changed maps/index.json: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(home, "maps", ".refresh")); err == nil {
		t.Error("AC8 a refusal created maps/.refresh/")
	}
}

// test-events-log.sh Part 1 (c) and Part 3 (#450): with events.enabled false
// post_stage still exits 0 and creates no log; a value-taking flag given as the
// last argument exits 2 naming the flag and printing the usage, for every
// post_stage value flag and the list/tail filters, instead of looping.
func TestRetiredIEventLogOffAndTrailingFlags(t *testing.T) {
	dir := eventCheckout(t, `{"events":{"enabled":false}}`)
	var out, diag bytes.Buffer
	if code := runHooks(t.Context(), []string{"post_stage", "qa", "qa", "1", "--verdict", "PASS"}, nil, &out, &diag); code != 0 {
		t.Fatalf("disabled post_stage: exit %d %s", code, &diag)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "talos", "events.jsonl")); !os.IsNotExist(err) {
		t.Errorf("events disabled, yet the log exists: %v", err)
	}
	for _, flag := range []string{"--pr", "--sha", "--verdict", "--summary", "--summary-file", "--details-file", "--attempt",
		"--duration-s", "--tokens", "--tool-uses", "--ci-runs", "--model", "--runner"} {
		diag.Reset()
		code := runHooks(t.Context(), []string{"post_stage", "qa", "qa", "1", flag}, nil, &out, &diag)
		if code != 2 || !strings.Contains(diag.String(), flag+" needs a value") || !strings.Contains(diag.String(), "Usage: talos hooks") {
			t.Errorf("post_stage %s last: exit %d %q", flag, code, diag.String())
		}
	}
	for _, form := range []string{"list --issue", "list --role", "list --event", "list --last", "tail --issue", "list --json --issue"} {
		diag.Reset()
		code := runEventLog(t.Context(), strings.Fields(form), nil, &out, &diag)
		if code != 2 || !strings.Contains(diag.String(), "needs a value") || !strings.Contains(diag.String(), "Usage: talos events") {
			t.Errorf("events %s: exit %d %q", form, code, diag.String())
		}
	}
}

// test-finding-outcome-event.sh AC1-AC4, AC6 and #1555 AC1/AC2 (#798): a
// malformed finding_outcome call exits 2 with the usage and appends nothing;
// reviewer, security and adversarial each append their event; only Important
// lines of the previous message are findings; a path the next message no
// longer cites is fixed, one it still cites is unclassified; a developer's
// FINDING marker at the line start sets wrong, intentional or not-worth-it (the
// first marker wins, its reason is the note, a listed cause is kept); a marker
// for an unknown site, an unknown word or off the line start changes nothing;
// with events.enabled false nothing is written and the call exits 0.
func TestRetiredIFindingOutcomeVerb(t *testing.T) {
	dir := eventCheckout(t, `{"vcs":{"provider":"file","repo":"owner/project"}}`)
	t.Setenv("TALOS_DISPATCH_SHA", "")
	log := filepath.Join(dir, ".git", "talos", "events.jsonl")
	prev, now, reply := filepath.Join(dir, "prev"), filepath.Join(dir, "now"), filepath.Join(dir, "reply")
	write := func(path string, lines ...string) {
		promptFile(t, dir, filepath.Base(path), strings.Join(lines, "\n")+"\n")
	}
	rows := func() []map[string]any {
		data, err := os.ReadFile(log)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		var out []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var row map[string]any
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatalf("a bad line %q: %v", line, err)
			}
			out = append(out, row)
		}
		return out
	}
	fo := func(role string, extra ...string) ([]map[string]any, int) {
		t.Helper()
		if err := os.Remove(log); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		var diag bytes.Buffer
		args := append([]string{"finding_outcome", role, "9", "--pr", "12", "--prev-file", prev, "--now-file", now}, extra...)
		code := runHooks(t.Context(), args, nil, &bytes.Buffer{}, &diag)
		return rows(), code
	}
	field := func(rows []map[string]any, key string) string {
		var out []string
		for _, r := range rows {
			if v, ok := r[key].(string); ok {
				out = append(out, v)
			} else {
				out = append(out, "null")
			}
		}
		return strings.Join(out, ",")
	}

	write(prev, "CHANGES: 1 finding", "- [Important] scripts/a.sh:3 — a thing")
	write(now, "APPROVED: fine")
	for label, args := range map[string][]string{
		"an unknown role":       {"qa", "9", "--pr", "12", "--prev-file", prev, "--now-file", now},
		"a missing role":        {},
		"a missing --pr":        {"reviewer", "9", "--prev-file", prev, "--now-file", now},
		"a non-digit issue":     {"reviewer", "9x", "--pr", "12", "--prev-file", prev, "--now-file", now},
		"a missing issue":       {"reviewer", "--pr", "12", "--prev-file", prev, "--now-file", now},
		"a non-digit pr":        {"reviewer", "9", "--pr", "x", "--prev-file", prev, "--now-file", now},
		"a missing --prev-file": {"reviewer", "9", "--pr", "12", "--now-file", now},
		"a missing --now-file":  {"reviewer", "9", "--pr", "12", "--prev-file", prev},
		"--pr with no value":    {"reviewer", "9", "--prev-file", prev, "--now-file", now, "--pr"},
		"an unknown option":     {"reviewer", "9", "--pr", "12", "--prev-file", prev, "--now-file", now, "--bogus", "x"},
	} {
		var diag bytes.Buffer
		if code := runHooks(t.Context(), append([]string{"finding_outcome"}, args...), nil, &bytes.Buffer{}, &diag); code != 2 ||
			!strings.Contains(diag.String(), "talos hooks finding_outcome") || len(rows()) != 0 {
			t.Errorf("AC1 %s: exit %d %q, %d rows", label, code, diag.String(), len(rows()))
		}
	}
	for _, role := range []string{"reviewer", "security", "adversarial"} {
		if got, code := fo(role); code != 0 || len(got) != 1 || got[0]["stage"] != role {
			t.Errorf("AC1 %s: exit %d %v", role, code, got)
		}
	}

	write(prev, "CHANGES: 3 findings", "- [Important] scripts/a.sh:3 — the real one", "- [Nit] scripts/b.sh:4 — a nit", "1. scripts/d.sh:6 a numbered line")
	if got, _ := fo("reviewer"); len(got) != 1 || got[0]["finding"] != "scripts/a.sh:3" {
		t.Errorf("AC2 only the Important line: %v", got)
	}
	write(prev, "APPROVED: nothing", "- [Nit] scripts/b.sh:4 — a nit")
	if got, code := fo("reviewer"); code != 0 || len(got) != 0 {
		t.Errorf("AC2 no Important line: exit %d %v", code, got)
	}

	write(prev, "CHANGES: 3 findings", "- [Important] scripts/a.sh:12 — fixed one", "- [Important] scripts/b.sh:7 — still there", "- [Important] scripts/c.sh:3 — also fixed")
	write(now, "CHANGES: 1 finding", "- [Nit] scripts/a.sh:1 — a nit on the fixed path is no finding", "- [Important] scripts/b.sh:20 — moved by the fix")
	if got, _ := fo("reviewer"); field(got, "outcome") != "fixed,unclassified,fixed" {
		t.Errorf("AC3 cited paths: %s", field(got, "outcome"))
	}
	write(now, "APPROVED: all good")
	if got, _ := fo("reviewer"); field(got, "outcome") != "fixed,fixed,fixed" {
		t.Errorf("AC3 APPROVED: %s", field(got, "outcome"))
	}
	write(now, "CLEAR: nothing exploitable")
	if got, _ := fo("security"); field(got, "outcome") != "fixed,fixed,fixed" {
		t.Errorf("AC3 CLEAR: %s", field(got, "outcome"))
	}

	write(prev, "CHANGES: 3 findings", "- [Important] scripts/a.sh:12 — one", "- [Important] scripts/b.sh:7 — two", "- [Important] scripts/c.sh:3 — three")
	write(now, "CHANGES: 1 finding", "- [Important] scripts/b.sh:7 — repeated")
	write(reply, "fixed the rest", "FINDING scripts/a.sh:12 wrong: it is a test fixture",
		"FINDING scripts/b.sh:7 not-worth-it: costs more than it saves", "FINDING scripts/b.sh:7 intentional: a second marker for the same finding")
	if got, _ := fo("reviewer", "--reply-file", reply); field(got, "outcome") != "wrong,not-worth-it,fixed" ||
		field(got, "note") != "it is a test fixture,costs more than it saves,null" {
		t.Errorf("AC4 markers: %s | %s", field(got, "outcome"), field(got, "note"))
	}
	write(reply, "x", "FINDING scripts/a.sh:99 wrong: no previous finding has this line", "FINDING scripts/b.sh:7 fixed: not an outcome a developer may claim",
		"FINDING scripts/c.sh:3 bogus: an unknown word", "see FINDING scripts/c.sh:3 wrong: not at line start", "  FINDING scripts/a.sh:12 wrong: indented")
	if got, _ := fo("reviewer", "--reply-file", reply); field(got, "outcome") != "fixed,unclassified,fixed" {
		t.Errorf("AC4 markers that change nothing: %s", field(got, "outcome"))
	}
	if got, _ := fo("reviewer", "--reply-file", filepath.Join(dir, "no-such-reply")); field(got, "outcome") != "fixed,unclassified,fixed" {
		t.Errorf("AC4 a missing reply file: %s", field(got, "outcome"))
	}
	write(reply, "x", "FINDING scripts/c.sh:3 intentional: kept")
	if got, _ := fo("reviewer", "--reply-file", reply); field(got, "outcome") != "fixed,unclassified,intentional" {
		t.Errorf("AC4 intentional: %s", field(got, "outcome"))
	}

	write(prev, "CHANGES: 5 findings", "- [Important] scripts/a.sh:12 — one", "- [Important] scripts/b.sh:7 — two",
		"- [Important] scripts/c.sh:3 — three", "- [Important] scripts/d.sh:5 — four", "- [Important] scripts/e.sh:1 — five")
	write(now, "CHANGES: 2 findings", "- [Important] scripts/b.sh:7 — again", "- [Important] scripts/d.sh:5 — again")
	write(reply, "x", "FINDING scripts/a.sh:12 wrong missed-case: a listed cause", "FINDING scripts/b.sh:7 not-worth-it: no cause",
		"FINDING scripts/c.sh:3 intentional bogus: an off-list cause")
	if got, _ := fo("reviewer", "--reply-file", reply); field(got, "cause") != "missed-case,null,null,null,null" ||
		field(got, "outcome") != "wrong,not-worth-it,intentional,unclassified,fixed" || got[2]["note"] != "an off-list cause" {
		t.Errorf("#1555 AC1 causes: %s | %s", field(got, "cause"), field(got, "outcome"))
	}
	write(reply, "x", "FINDING scripts/a.sh:12 fixed test-gap: the test missed it", "FINDING scripts/b.sh:7 fixed spec-gap: still cited",
		"FINDING scripts/b.sh:7 wrong: a later marker loses")
	if got, _ := fo("reviewer", "--reply-file", reply); field(got, "cause") != "test-gap,spec-gap,null,null,null" ||
		field(got, "outcome") != "fixed,unclassified,fixed,unclassified,fixed" || got[0]["note"] != "the test missed it" || got[1]["note"] != "still cited" {
		t.Errorf("#1555 AC2 a fixed marker: %s | %s", field(got, "cause"), field(got, "outcome"))
	}

	// AC5: at most 20 events per call; the finding text and the note are cut at 200 characters.
	many := []string{"CHANGES: 25 findings"}
	for i := 1; i <= 25; i++ {
		many = append(many, fmt.Sprintf("- [Important] scripts/f%d.sh:1 — %s", i, strings.Repeat("é", 250)))
	}
	write(prev, many...)
	write(now, "APPROVED")
	write(reply, "FINDING scripts/f1.sh:1 wrong: "+strings.Repeat("n", 250))
	got, _ := fo("reviewer", "--reply-file", reply)
	if len(got) != 20 || len([]rune(got[0]["text"].(string))) != 200 || len([]rune(got[0]["note"].(string))) != 200 {
		t.Errorf("AC5: %d rows", len(got))
	}

	promptFile(t, dir, "talos.pipeline.json", `{"vcs":{"provider":"file","repo":"owner/project"},"events":{"enabled":false}}`)
	if got, code := fo("reviewer", "--reply-file", reply); code != 0 || len(got) != 0 {
		t.Errorf("AC6 events disabled: exit %d, %d rows", code, len(got))
	}
}

// test-evidence-prune-817.sh AC10 and AC11 (#817): `talos evidence` with no
// subcommand, another subcommand or a bad prune flag exits 2 (another
// subcommand stops reason=usage), and help lists `evidence prune` with
// --merged, --older-than and --dry-run.
func TestRetiredIEvidenceVerbUsageAndHelp(t *testing.T) {
	configDir(t)
	t.Setenv("PATH", "")
	for _, args := range []string{"", "bogus", "prune", "prune --frob", "prune --older-than 0"} {
		var out, diag bytes.Buffer
		code := run(t.Context(), append([]string{"evidence"}, strings.Fields(args)...), &out, &diag)
		if code != 2 || args == "bogus" && out.String() != "stop reason=usage\n" {
			t.Errorf("evidence %q: exit %d stdout=%q stderr=%q", args, code, out.String(), diag.String())
		}
	}
	help := invoke(t, 0, "help")
	i := strings.Index(help, "evidence prune")
	if i < 0 {
		t.Fatalf("help does not list evidence prune: %q", help)
	}
	line, _, _ := strings.Cut(help[i:], "\n")
	for _, flag := range []string{"--merged", "--older-than", "--dry-run"} {
		if !strings.Contains(line, flag) {
			t.Errorf("help's evidence prune line %q does not name %s", line, flag)
		}
	}
}

// test-hand-note-event.sh AC1-AC5: `talos events note` appends one hand_note
// per kind (role orchestrator, the repository, issue, pr, body, a UTC stamp)
// and prints nothing; a bad or missing argument exits 2 with the usage and
// appends nothing; the body is data, capped at 500 bytes on a character edge;
// an unwritable or escaping events.path is a note and exit 0, a custom one is
// the file written; no cost form changes after a hand_note.
func TestRetiredIHandNoteVerb(t *testing.T) {
	dir := eventCheckout(t, `{"vcs":{"provider":"file","repo":"acme/widget"}}`)
	log := filepath.Join(dir, ".git", "talos", "events.jsonl")
	note := func(body string, args ...string) (int, string, string) {
		t.Helper()
		var out, diag bytes.Buffer
		code := runEventLog(t.Context(), append([]string{"note"}, args...), strings.NewReader(body), &out, &diag)
		return code, out.String(), diag.String()
	}
	rows := func(path string) []map[string]any {
		t.Helper()
		data, _ := os.ReadFile(path)
		var list []map[string]any
		for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
			if line == "" {
				continue
			}
			var row map[string]any
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatalf("not one JSON line: %q", line)
			}
			list = append(list, row)
		}
		return list
	}
	stamp := regexp.MustCompile(`^20\d\d-\d\d-\d\dT\d\d:\d\d:\d\dZ$`)

	for _, kind := range []string{"spec-revised", "approval-posted", "unblocked", "relabelled", "code-pushed"} {
		os.Remove(log)
		code, out, diag := note("why "+kind, "--issue", "5", "--kind", kind, "--body-file", "-")
		got := rows(log)
		if code != 0 || out != "" || len(got) != 1 {
			t.Fatalf("AC1 %s: exit %d, stdout %q, %d rows (%s)", kind, code, out, len(got), diag)
		}
		r := got[0]
		ts, _ := r["ts"].(string)
		if r["event"] != "hand_note" || r["repo"] != "acme/widget" || r["role"] != "orchestrator" || r["kind"] != kind ||
			r["issue"] != float64(5) || r["pr"] != nil || r["body"] != "why "+kind || !stamp.MatchString(ts) {
			t.Errorf("AC1 %s: %v", kind, r)
		}
	}
	os.Remove(log)
	note("x", "--issue", "5", "--pr", "12", "--kind", "code-pushed", "--body-file", "-")
	note("", "--issue", "5", "--kind", "unblocked")
	if got := rows(log); len(got) != 2 || got[0]["pr"] != float64(12) || got[1]["body"] != nil {
		t.Errorf("AC1 --pr and no body: %v", got)
	}

	os.Remove(log)
	for _, args := range [][]string{
		{"--issue", "5", "--kind", "nope", "--body-file", "-"}, {"--issue", "5", "--body-file", "-"}, {"--kind", "unblocked", "--body-file", "-"},
		{"--issue", "5x", "--kind", "unblocked", "--body-file", "-"}, {"--issue", "", "--kind", "unblocked", "--body-file", "-"},
		{"--issue", "5", "--pr", "x", "--kind", "unblocked", "--body-file", "-"}, {"--kind", "unblocked", "--issue"},
		{"--issue", "5", "--kind", "unblocked", "--pr"}, {"--issue", "5", "--kind"}, {"--issue", "5", "--kind", "unblocked", "--body-file"},
	} {
		if code, _, diag := note("b", args...); code != 2 || !strings.Contains(diag, "Usage: talos events") || !strings.Contains(diag, "note") {
			t.Errorf("AC2 %q: exit %d %q", args, code, diag)
		}
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Errorf("AC2 a refused note was appended: %v", err)
	}

	body := "quote \" back \\ slash `tick` $(touch " + dir + "/pwned) $HOME\nsecond line"
	for _, c := range []struct {
		in    string
		want  string
		bytes int
	}{
		{body, body, len(body)},
		{strings.Repeat("a", 600), strings.Repeat("a", 500), 500},
		{strings.Repeat("a", 499) + "€€€", strings.Repeat("a", 499), 499},
		{strings.Repeat("a", 497) + "€€€", strings.Repeat("a", 497) + "€", 500},
	} {
		os.Remove(log)
		note(c.in, "--issue", "5", "--kind", "spec-revised", "--body-file", "-")
		got := rows(log)
		if len(got) != 1 || got[0]["body"] != c.want || len(c.want) != c.bytes {
			t.Errorf("AC3 body of %d bytes: %v", len(c.in), got)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "pwned")); !os.IsNotExist(err) {
		t.Error("AC3 the body was run")
	}

	promptFile(t, dir, "afile", "")
	for _, c := range []struct{ name, cfg, says string }{
		{"an unwritable path", `{"events":{"path":"` + dir + `/afile/x/events.jsonl"}}`, ""},
		{"an escaping path", `{"events":{"path":"../../escaped.jsonl"}}`, "expected a file inside the Git common directory"},
	} {
		promptFile(t, dir, "talos.pipeline.json", c.cfg)
		code, _, diag := note("x", "--issue", "5", "--kind", "unblocked", "--body-file", "-")
		if code != 0 || strings.Count(strings.TrimRight(diag, "\n"), "\n") != 0 || diag == "" || !strings.Contains(diag, c.says) {
			t.Errorf("AC4 %s: exit %d, stderr %q", c.name, code, diag)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "escaped.jsonl")); !os.IsNotExist(err) {
		t.Error("AC4 written outside the common dir")
	}
	os.Remove(log)
	promptFile(t, dir, "talos.pipeline.json", `{"events":{"path":"`+dir+`/custom.jsonl"}}`)
	note("x", "--issue", "5", "--kind", "unblocked", "--body-file", "-")
	if got := rows(filepath.Join(dir, "custom.jsonl")); len(got) != 1 || got[0]["event"] != "hand_note" {
		t.Errorf("AC4 a custom path: %v", got)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Error("AC4 the default log was written under a custom path")
	}

	promptFile(t, dir, "talos.pipeline.json", `{"vcs":{"provider":"file","repo":"acme/widget"}}`)
	promptFile(t, dir, ".git/talos/events.jsonl", `{"event":"developer","role":"developer","issue":5,"pr":7,"verdict":"PR_OPENED","tokens":1000,"tool_uses":3,"duration_s":9,"ts":"2026-10-01T00:00:00Z"}`+"\n")
	costs := func() string {
		var all strings.Builder
		for _, form := range [][]string{{"cost"}, {"cost", "--json"}, {"cost", "--issue", "5", "--line"}, {"cost", "--issue", "5", "--markdown"}, {"cost", "--summary", "--issue", "5"}} {
			var out, diag bytes.Buffer
			code := run(t.Context(), append([]string{"events"}, form...), &out, &diag)
			fmt.Fprintf(&all, "%v %d\n%s%s", form, code, out.String(), diag.String())
		}
		return all.String()
	}
	before := costs()
	note("x", "--issue", "5", "--pr", "7", "--kind", "approval-posted", "--body-file", "-")
	if after := costs(); after != before {
		t.Errorf("AC5 a hand_note changed a cost form:\nbefore %s\nafter %s", before, after)
	}
}

// test-hand-stage-events-897.sh AC2, AC3, AC5 and AC10: a hand approval logs
// the role's own verdict (APPROVED, CLEAR, PASS, pass, approve) and a hand_note
// that names the stage under role orchestrator; the issue is --issue, else the
// head ref's, and with neither there is no role event; hand_event and
// hand_note --role refuse a bad argument with the usage and append nothing.
func TestRetiredIHandApprovalPerRole(t *testing.T) {
	head := strings.Repeat("c", 40)
	setup := func(t *testing.T) (string, handStep) {
		dir := t.TempDir()
		wtGit(t, "-C", dir, "init", "-q", "--template=", "-b", "main")
		wtWrite(t, dir+"/talos.pipeline.json", `{"vcs":{"provider":"github-api","repo":"acme/widget"}}`)
		t.Chdir(dir)
		for _, key := range []string{"TALOS_ROLE", "TALOS_RUN_STARTED", "TALOS_DISPATCH_ID", "TALOS_RESULT_CONTEXT", "TALOS_RESULT_READONLY", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
			t.Setenv(key, "")
		}
		env := []string{"HOME=" + dir, "TALOS_HOME=" + dir + "/private", "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
		cfg, err := config.Load(t.Context(), dir, env)
		if err != nil {
			t.Fatal(err)
		}
		return dir, handStep{cfg, env, handHost{"feat/no-number", head}, io.Discard}
	}
	rows := func(dir string) []map[string]any {
		data, _ := os.ReadFile(dir + "/.git/talos/events.jsonl")
		var list []map[string]any
		for line := range strings.Lines(string(data)) {
			var row map[string]any
			if err := json.Unmarshal([]byte(line), &row); err == nil {
				list = append(list, row)
			}
		}
		return list
	}
	for role, verdict := range map[string]string{"reviewer": "APPROVED", "security": "CLEAR", "qa": "PASS", "docs": "pass", "adversarial": "approve"} {
		t.Run(role, func(t *testing.T) {
			dir, h := setup(t)
			stamp := "post-approval: PR #12 " + role + " marker posted and label applied; stamp ok\n"
			h.record(t.Context(), "post-approval", []string{"12", role, "--issue", "7"}, "", []byte(stamp))
			var note, event map[string]any
			for _, r := range rows(dir) {
				switch r["event"] {
				case "hand_note":
					note = r
				case role:
					event = r
				}
			}
			if note == nil || note["stage"] != role || note["role"] != "orchestrator" || note["kind"] != "approval-posted" {
				t.Errorf("AC2 hand_note: %v", note)
			}
			if event == nil || event["verdict"] != verdict || event["issue"] != float64(7) || event["source"] != "hand" {
				t.Errorf("AC3 %s event: %v", role, event)
			}
		})
	}

	stamp := []byte("post-approval: PR #12 qa marker posted and qa:pass label applied; stamp ok\n")
	dir, h := setup(t)
	h.record(t.Context(), "post-approval", []string{"12", "qa"}, "", stamp)
	for _, r := range rows(dir) {
		if r["event"] == "qa" {
			t.Errorf("AC5 a head ref with no issue number gave a role event: %v", r)
		}
	}
	dir, h = setup(t)
	h.client = handHost{"fix/issue-9-x", head}
	h.record(t.Context(), "post-approval", []string{"12", "qa", "--issue", "7"}, "", stamp)
	for _, r := range rows(dir) {
		if r["event"] == "qa" && r["issue"] != float64(7) {
			t.Errorf("AC5 --issue does not win over the head ref: %v", r)
		}
	}

	dir = eventCheckout(t, `{"vcs":{"provider":"file","repo":"acme/widget"}}`)
	log := filepath.Join(dir, ".git", "talos", "events.jsonl")
	for _, args := range [][]string{
		{"hand_event", "nope", "qa", "7"}, {"hand_event", "qa", "nope", "7"}, {"hand_event", "qa", "qa"}, {"hand_event", "qa", "qa", "7x"},
		{"hand_event", "qa", "qa", "7", "--pr", "x"}, {"hand_note", "approval-posted", "--role", "orchestrator"}, {"hand_note", "approval-posted", "--role"},
	} {
		var out, diag bytes.Buffer
		if code := runHooks(t.Context(), args, nil, &out, &diag); code != 2 || !strings.Contains(diag.String(), "Usage: talos hooks") {
			t.Errorf("AC10 %q: exit %d %q", args, code, diag.String())
		}
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Errorf("AC10 a refused call appended: %v", err)
	}
	var out, diag bytes.Buffer
	if code := runHooks(t.Context(), []string{"hand_event", "qa", "qa", "7", "--pr", "12", "--sha", head, "--verdict", "PASS"}, nil, &out, &diag); code != 0 {
		t.Fatalf("AC10 a good hand_event: exit %d %s", code, &diag)
	}
	data, _ := os.ReadFile(log)
	if !strings.Contains(string(data), `"source": "hand"`) || !strings.Contains(string(data), `"verdict": "PASS"`) {
		t.Errorf("AC10 hand_event row: %s", data)
	}
}

// test-hooks-model-attribution.sh (#379, #450): post_stage records --model
// over any configuration; without it a RESTAMP_PASS or RESTAMP_FAIL reads the
// role's restamp_model, then agents.restamp_model, then the role's model, then
// agents.model, and any other verdict skips the restamp keys; --model loses
// control characters before a 100-character cap, and a value outside
// [A-Za-z0-9._:-] is dropped with one stderr line while the event is still
// written; nothing configured is null, never a guess.
func TestRetiredIPostStageModelAttribution(t *testing.T) {
	dir := eventCheckout(t, `{}`)
	log := filepath.Join(dir, ".git", "talos", "events.jsonl")
	model := func(agents string, args ...string) (any, string) {
		t.Helper()
		promptFile(t, dir, "talos.pipeline.json", `{"vcs":{"provider":"file"},"agents":`+agents+`}`)
		os.Remove(log)
		var out, diag bytes.Buffer
		if code := runHooks(t.Context(), append([]string{"post_stage", "stage_complete", "qa", "42"}, args...), nil, &out, &diag); code != 0 || out.Len() != 0 {
			t.Fatalf("post_stage %q: exit %d, stdout %q", args, code, out.String())
		}
		data, err := os.ReadFile(log)
		var row map[string]any
		if err != nil || json.Unmarshal(data, &row) != nil {
			t.Fatalf("post_stage %q wrote no event: %v %q", args, err, data)
		}
		return row["model"], diag.String()
	}
	all := `{"model":"cfg-global","restamp_model":"cfg-restamp","roles":{"qa":{"model":"cfg-role","restamp_model":"cfg-role-restamp"}}}`
	x98, x100, x150 := strings.Repeat("x", 98), strings.Repeat("x", 100), strings.Repeat("x", 150)
	for _, c := range []struct {
		name, agents string
		args         []string
		want         any
	}{
		{"--model over a PASS", all, []string{"--verdict", "PASS", "--model", "opus"}, "opus"},
		{"--model over RESTAMP_PASS", all, []string{"--verdict", "RESTAMP_PASS", "--model", "opus"}, "opus"},
		{"--model over RESTAMP_FAIL", all, []string{"--verdict", "RESTAMP_FAIL", "--model", "opus"}, "opus"},
		{"--model with no verdict", all, []string{"--model", "opus"}, "opus"},
		{"--model with no config", `{}`, []string{"--verdict", "PASS", "--model", "opus"}, "opus"},
		{"nothing configured", `{}`, []string{"--verdict", "PASS"}, nil},
		{"role restamp_model first", `{"model":"g-model","restamp_model":"g-restamp","roles":{"qa":{"model":"r-model","restamp_model":"r-restamp"}}}`, []string{"--verdict", "RESTAMP_PASS"}, "r-restamp"},
		{"role restamp_model on RESTAMP_FAIL", `{"model":"g-model","restamp_model":"g-restamp","roles":{"qa":{"model":"r-model","restamp_model":"r-restamp"}}}`, []string{"--verdict", "RESTAMP_FAIL"}, "r-restamp"},
		{"global restamp_model", `{"model":"g-model","restamp_model":"g-restamp","roles":{"qa":{"model":"r-model"}}}`, []string{"--verdict", "RESTAMP_PASS"}, "g-restamp"},
		{"a role without a block", `{"model":"g-model","restamp_model":"g-restamp","roles":{"dev":{"model":"d-model"}}}`, []string{"--verdict", "RESTAMP_PASS"}, "g-restamp"},
		{"role model, no restamp keys", `{"roles":{"qa":{"model":"r-model"}}}`, []string{"--verdict", "RESTAMP_PASS"}, "r-model"},
		{"agents.model last", `{"model":"g-model","roles":{"dev":{"model":"d-model"}}}`, []string{"--verdict", "RESTAMP_PASS"}, "g-model"},
		{"a re-stamp spawns the global model", `{"model":"sonnet","roles":{"qa":{"model":"haiku"}}}`, []string{"--verdict", "RESTAMP_PASS"}, "sonnet"},
		{"a PASS keeps the role model", `{"model":"sonnet","roles":{"qa":{"model":"haiku"}}}`, []string{"--verdict", "PASS"}, "haiku"},
		{"a re-stamp with nothing configured", `{}`, []string{"--verdict", "RESTAMP_PASS"}, nil},
		{"PASS ignores restamp keys", all, []string{"--verdict", "PASS"}, "cfg-role"},
		{"FAIL ignores restamp keys", all, []string{"--verdict", "FAIL"}, "cfg-role"},
		{"no verdict", all, nil, "cfg-role"},
		{"an exact verdict match", all, []string{"--verdict", "RESTAMP_PASS_EXTRA"}, "cfg-role"},
		{"agents.model without a role model", `{"model":"g-model","restamp_model":"g-restamp"}`, []string{"--verdict", "PASS"}, "g-model"},
		{"a newline", `{"model":"g-model","roles":{"qa":{"model":"r-model"}}}`, []string{"--verdict", "PASS", "--model", "a\nb"}, "ab"},
		{"tab, ESC and DEL", `{"model":"g-model","roles":{"qa":{"model":"r-model"}}}`, []string{"--verdict", "PASS", "--model", "a\tb\x1bc\x7fd"}, "abcd"},
		{"an empty --model", `{"model":"g-model","roles":{"qa":{"model":"r-model"}}}`, []string{"--verdict", "PASS", "--model", ""}, "r-model"},
		{"only control characters", `{"model":"g-model","roles":{"qa":{"model":"r-model"}}}`, []string{"--verdict", "PASS", "--model", "\n\t\x1b\x7f"}, "r-model"},
		{"an empty --model on a re-stamp", `{"model":"g-model","roles":{"qa":{"model":"r-model"}}}`, []string{"--verdict", "RESTAMP_PASS", "--model", ""}, "g-model"},
		{"capped at 100", `{}`, []string{"--verdict", "PASS", "--model", x150}, x100},
		{"exactly 100", `{}`, []string{"--verdict", "PASS", "--model", x100}, x100},
		{"stripped before the cap", `{}`, []string{"--verdict", "PASS", "--model", x98 + "\n\n\t\x1byyyyy"}, x98 + "yy"},
		{"the allowed characters", `{}`, []string{"--verdict", "PASS", "--model", "claude-opus-4.5:beta_1"}, "claude-opus-4.5:beta_1"},
		{"a space", `{"roles":{"qa":{"model":"r-model"}}}`, []string{"--verdict", "PASS", "--model", "a b"}, "r-model"},
		{"a slash", `{"roles":{"qa":{"model":"r-model"}}}`, []string{"--verdict", "PASS", "--model", "a/b"}, "r-model"},
	} {
		if got, _ := model(c.agents, c.args...); got != c.want {
			t.Errorf("%s: model %v, want %v", c.name, got, c.want)
		}
	}
	got, diag := model(`{"roles":{"qa":{"model":"r-model"}}}`, "--verdict", "PASS", "--model", "bad model;x")
	if got != "r-model" || strings.Count(strings.TrimRight(diag, "\n"), "\n") != 0 || !strings.Contains(diag, "--model") {
		t.Errorf("a bad character: model %v, stderr %q", got, diag)
	}
	if got, _ := model(`{}`, "--model", "opus", "--verdict", "PASS", "--pr", "5"); got != "opus" {
		t.Errorf("--model before the other flags: %v", got)
	}

	// (e) --model changes no key order; ci_runs sits between tool_uses and ts.
	keys := func(args ...string) string {
		t.Helper()
		model(`{}`, args...)
		data, _ := os.ReadFile(log)
		var order []string
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.Token()
		for dec.More() {
			key, _ := dec.Token()
			order = append(order, key.(string))
			var skip json.RawMessage
			dec.Decode(&skip)
		}
		return strings.Join(order, " ")
	}
	plain, with := keys("--verdict", "PASS"), keys("--verdict", "RESTAMP_PASS", "--model", "opus")
	if plain != with {
		t.Errorf("--model changed the key order:\n%s\n%s", plain, with)
	}
	if ci := keys("--verdict", "PASS", "--model", "opus", "--ci-runs", "2"); !strings.Contains(ci, "tool_uses ci_runs") || !regexp.MustCompile(`ci_runs( .+)? ts$`).MatchString(ci) {
		t.Errorf("ci_runs is not between tool_uses and ts: %s", ci)
	}

	// (f) the usage documents --model.
	var out, usage bytes.Buffer
	runHooks(t.Context(), []string{"bogus"}, nil, &out, &usage)
	if !strings.Contains(usage.String(), "[--model M]") {
		t.Errorf("the usage does not document --model: %q", usage.String())
	}
}

// test-hooks-post-stage.sh (a)-(d) (#182): hooks.post_stage is off without
// the key; a verdict event carries every field, a lifecycle event has null
// verdict, attempt and duration_s and an empty details; --duration-s is an
// integer; a failing or slow hook still exits 0 with one note, and the slow one
// is killed at hooks.timeout_s.
func TestRetiredIPostStageHookPayload(t *testing.T) {
	dir := eventCheckout(t, `{"vcs":{"provider":"file","repo":"acme/widget"},"agents":{"runner":"claude"}}`)
	capture := filepath.Join(dir, "hook-stdin.json")
	post := func(args ...string) (int, string, string) {
		t.Helper()
		var out, diag bytes.Buffer
		code := runHooks(t.Context(), append([]string{"post_stage"}, args...), nil, &out, &diag)
		return code, out.String(), diag.String()
	}
	if code, out, diag := post("qa", "qa", "42", "--verdict", "PASS"); code != 0 || out != "" || diag != "" {
		t.Errorf("(a) disabled: exit %d %q %q", code, out, diag)
	}
	if _, err := os.Stat(capture); !os.IsNotExist(err) {
		t.Error("(a) the hook ran without hooks.post_stage")
	}
	payload := func() map[string]any {
		t.Helper()
		data, err := os.ReadFile(capture)
		var row map[string]any
		if err != nil || json.Unmarshal(data, &row) != nil {
			t.Fatalf("no payload: %v %q", err, data)
		}
		return row
	}

	promptFile(t, dir, "talos.pipeline.json", `{"vcs":{"provider":"file","repo":"acme/widget"},"agents":{"runner":"claude","model":"claude-x","roles":{"qa":{"model":"claude-qa-model"}}},"hooks":{"post_stage":"cat > hook-stdin.json","timeout_s":5}}`)
	details := promptFile(t, dir, "details.txt", "criterion 1: pass\ncriterion 2: pass\n")
	if code, _, diag := post("qa", "qa", "42", "--pr", "57", "--sha", "abc123", "--verdict", "PASS", "--summary", "3 criteria verified", "--details-file", details, "--attempt", "qa:1:3"); code != 0 || diag != "" {
		t.Errorf("(b) exit %d %q", code, diag)
	}
	d := payload()
	ts, _ := d["ts"].(string)
	attempt, _ := d["attempt"].(map[string]any)
	if d["event"] != "qa" || d["role"] != "qa" || d["issue"] != float64(42) || d["pr"] != float64(57) || d["repo"] != "acme/widget" || d["sha"] != "abc123" ||
		d["verdict"] != "PASS" || d["summary"] != "3 criteria verified" || d["details"] != "criterion 1: pass\ncriterion 2: pass" ||
		attempt["stage"] != "qa" || attempt["count"] != float64(1) || attempt["total"] != float64(3) || d["model"] != "claude-qa-model" || d["runner"] != "claude" ||
		d["duration_s"] != nil || !strings.HasSuffix(ts, "Z") {
		t.Errorf("(b) verdict payload: %v", d)
	}
	post("merged", "orchestrator", "42", "--pr", "57", "--sha", "deadbeef", "--summary", "PR #57 merged")
	d = payload()
	for _, key := range []string{"verdict", "attempt", "duration_s"} {
		if v, ok := d[key]; !ok || v != nil {
			t.Errorf("(c) %s is %v (present %v), want null", key, v, ok)
		}
	}
	if d["event"] != "merged" || d["role"] != "orchestrator" || d["pr"] != float64(57) || d["sha"] != "deadbeef" || d["summary"] != "PR #57 merged" || d["details"] != "" {
		t.Errorf("(c) merge payload: %v", d)
	}
	post("stage_complete", "developer", "42", "--verdict", "PASS", "--duration-s", "312")
	if d = payload(); d["duration_s"] != float64(312) {
		t.Errorf("--duration-s: %v", d["duration_s"])
	}

	os.Remove(capture)
	promptFile(t, dir, "talos.pipeline.json", `{"hooks":{"post_stage":"cat > hook-stdin.json; exit 1","timeout_s":5}}`)
	if code, _, diag := post("qa", "qa", "42", "--verdict", "FAIL"); code != 0 || strings.Count(strings.TrimRight(diag, "\n"), "\n") != 0 || diag == "" {
		t.Errorf("(d) failing hook: exit %d %q", code, diag)
	}
	if _, err := os.Stat(capture); err != nil {
		t.Errorf("(d) the failing hook did not run: %v", err)
	}
	promptFile(t, dir, "talos.pipeline.json", `{"hooks":{"post_stage":"echo $$ > hook.pid; exec sleep 60","timeout_s":1}}`)
	start := time.Now()
	code, _, diag := post("qa", "qa", "42", "--verdict", "PASS")
	if took := time.Since(start); code != 0 || diag == "" || took > 20*time.Second {
		t.Errorf("(d) slow hook: exit %d, %s, %q", code, took, diag)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "hook.pid"))
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		t.Fatalf("(d) the slow hook left no pid: %v %q", err, raw)
	}
	gone := false
	for range 50 { // the kill can take a moment to show in the process table
		if p, err := os.FindProcess(pid); err != nil || p.Signal(syscall.Signal(0)) != nil {
			gone = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !gone {
		t.Errorf("(d) the slow hook's process %d is still running", pid)
	}
}

// test-import-usage-911.sh AC13: an imported usage event keeps post_stage's
// order for the keys both share, writes integer figures as numbers and a
// figure the transcript lacks (cache read) as null, and has no pr.
func TestRetiredIUsageEventKeepsPostStageKeyOrder(t *testing.T) {
	dir := eventCheckout(t, `{"vcs":{"provider":"file"}}`)
	promptFile(t, os.Getenv("TALOS_HOME"), "maps/index.json", fmt.Sprintf(`{"owner/repoE":{"root":%q}}`, dir))
	post := []string{"post_stage", "developer", "developer", "12", "--pr", "3", "--model", "m", "--runner", "claude", "--duration-s", "5", "--tokens", "9", "--tool-uses", "2",
		"--input-tokens", "1", "--output-tokens", "2", "--cache-write-tokens", "3", "--cache-read-tokens", "4"}
	var diag bytes.Buffer
	if code := runHooks(t.Context(), post, nil, io.Discard, &diag); code != 0 {
		t.Fatalf("post_stage: exit %d: %s", code, &diag)
	}
	transcript := promptFile(t, dir, "s13/subagents/agent-n1.jsonl", `{"type":"user","timestamp":"2026-11-10T10:00:00Z","message":{"role":"user","content":"You are the Developer for owner/repoE, closes #12."}}
{"type":"assistant","timestamp":"2026-11-10T10:00:11Z","message":{"role":"assistant","id":"m1","model":"claude-sonnet-5-5","usage":{"input_tokens":10,"output_tokens":50,"cache_creation_input_tokens":100},"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}]}}
{"type":"assistant","timestamp":"2026-11-10T10:02:05Z","message":{"role":"assistant","id":"m2","model":"claude-sonnet-5-5","usage":{"input_tokens":20,"output_tokens":30,"cache_creation_input_tokens":0},"content":[{"type":"tool_use","id":"t2","name":"Bash","input":{}}]}}
`)
	var out bytes.Buffer
	if code := runEventLog(t.Context(), []string{"import-usage", "--transcript", transcript}, nil, &out, &diag); code != 0 || !strings.HasPrefix(out.String(), "imported=1 ") {
		t.Fatalf("import: exit %d: %s %s", code, &out, &diag)
	}
	data, err := os.ReadFile(filepath.Join(dir, ".git", "talos", "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	keys := func(line string) []string {
		t.Helper()
		dec := json.NewDecoder(strings.NewReader(line))
		var order []string
		if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
			t.Fatalf("not an object: %q", line)
		}
		for dec.More() {
			tok, err := dec.Token()
			if err != nil {
				t.Fatal(err)
			}
			order = append(order, tok.(string))
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				t.Fatal(err)
			}
		}
		return order
	}
	var stage, usage string
	for line := range strings.Lines(string(data)) {
		var e struct{ Event string }
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		switch {
		case e.Event == "developer":
			stage = line
		case e.Event == "usage" && strings.Contains(line, `"n1"`):
			usage = line
		}
	}
	if stage == "" || usage == "" {
		t.Fatalf("missing post_stage or usage row: %s", data)
	}
	stageKeys, usageKeys := keys(stage), keys(usage)
	var shared, inUsage []string
	for _, k := range stageKeys {
		if slices.Contains(usageKeys, k) {
			shared = append(shared, k)
		}
	}
	for _, k := range usageKeys {
		if slices.Contains(stageKeys, k) {
			inUsage = append(inUsage, k)
		}
	}
	if !slices.Equal(shared, inUsage) {
		t.Errorf("shared keys out of post_stage order:\npost_stage %v\nusage      %v", shared, inUsage)
	}
	var row map[string]any
	dec := json.NewDecoder(strings.NewReader(usage))
	dec.UseNumber()
	if err := dec.Decode(&row); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"issue", "duration_s", "tokens", "tool_uses", "input_tokens", "output_tokens", "cache_write_tokens"} {
		n, ok := row[k].(json.Number)
		if _, err := n.Int64(); !ok || err != nil {
			t.Errorf("%s is not an integer: %v", k, row[k])
		}
	}
	if v, ok := row["cache_read_tokens"]; !ok || v != nil {
		t.Errorf("a missing cache read is %v (present %t), want null", v, ok)
	}
	if v, ok := row["pr"]; !ok || v != nil {
		t.Errorf("pr is %v (present %t), want null", v, ok)
	}
}

// test-isolation.sh step 7 (#98): removing the worktree of an issue that has
// none exits 0 and says the checkout is already clean.
func TestRetiredIWorktreeRemoveWithoutWorktreeIsClean(t *testing.T) {
	worktreeFixture(t)
	for _, name := range []string{"CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	out, _ := wtCall(t, 0, "", "remove", "98")
	if out != "pipeline-worktree: no worktree for issue #98 (already clean)\n" {
		t.Fatalf("remove 98 printed %q, want the already-clean line", out)
	}
}

// test-map-no-runner-907.sh AC1/AC7 (#907): with a profile whose runner is
// claude and no claude on PATH (a profile a stage could not use), `talos map`
// still draws the page and prints map=; an unknown profile still fails the map
// with profile-unknown and draws nothing.
func TestRetiredIMapNeedsNoRunner(t *testing.T) {
	root := eventCheckout(t, `{"vcs":{"provider":"github","repo":"team/demo"},"map":{"enabled":false},
		"agents":{"profile":"p","profiles":{"p":{"runner":"claude","mode":"adapter"}}}}`)
	for _, name := range []string{"CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR"} {
		t.Setenv(name, t.TempDir())
	}
	t.Setenv("TALOS_NOW", "1767225600")
	t.Setenv("TALOS_PROFILE_RUNNER_OPTIONAL", "")
	t.Setenv("TALOS_PROFILE", "")
	if _, err := exec.LookPath("claude"); err == nil {
		t.Fatal("claude is on the fixture PATH")
	}
	if _, err := config.Load(t.Context(), root, os.Environ()); err == nil || !strings.Contains(err.Error(), "profile-unusable") {
		t.Fatalf("control: the profile is usable for a stage: %v", err)
	}
	var stdout, stderr bytes.Buffer
	if code := runMap(t.Context(), nil, &stdout, &stderr); code != 0 || !strings.HasPrefix(stdout.String(), "map=") {
		t.Fatalf("AC1 map with no runner: exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	t.Setenv("TALOS_PROFILE", "gone")
	stdout.Reset()
	stderr.Reset()
	code := runMap(t.Context(), nil, &stdout, &stderr)
	if code == 0 || strings.Contains(stdout.String(), "map=") || !strings.Contains(stdout.String()+stderr.String(), "profile-unknown") {
		t.Errorf("AC7 an unknown profile: exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}

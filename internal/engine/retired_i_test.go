package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/review"
	"github.com/benmarte/talos/internal/router"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// the engine (tests/retired-audit.tsv names each one), with the same inputs
// and expected outcomes.

// test-budget-guard.sh (a)(b) (#382): the per-issue token guard is off when
// limits.tokens_per_issue is unset or 0 (no line, exit 0). With a limit of
// 4000000 and warn_at 0.8 the used tokens of every role of the issue, and no
// other issue, are ok below 80%, warn from exactly 80%, and exceeded (exit 1)
// at the limit.
func TestRetiredIBudgetThresholds(t *testing.T) {
	for _, limits := range []string{`{}`, `{"tokens_per_issue":0}`} {
		dir := t.TempDir()
		e := openEngine(t, dir, `{"limits":`+limits+`}`, nil)
		engineFile(t, dir, ".git/talos/events.jsonl", `{"event":"qa","issue":7,"role":"qa","tokens":99999999}`+"\n")
		if code, line, err := e.Budget(t.Context(), 7); err != nil || code != 0 || line != "" {
			t.Errorf("limits %s: %d %q %v, want the guard off", limits, code, line, err)
		}
	}
	row := func(issue int, role string, tokens int) string {
		return fmt.Sprintf(`{"event":%q,"issue":%d,"role":%q,"tokens":%d}`+"\n", role, issue, role, tokens)
	}
	for _, c := range []struct {
		rows string
		code int
		line string
	}{
		{row(7, "developer", 3100000), 0, "talos:budget ok issue=7 used=3100000 limit=4000000 effective=4000000 pct=77 unrecorded=0"},
		{row(7, "developer", 3200000), 0, "talos:budget warn issue=7 used=3200000 limit=4000000 effective=4000000 pct=80 unrecorded=0"},
		{row(7, "developer", 3300000), 0, "talos:budget warn issue=7 used=3300000 limit=4000000 effective=4000000 pct=82 unrecorded=0"},
		{row(7, "developer", 4000000), 1, "talos:budget exceeded issue=7 used=4000000 limit=4000000 effective=4000000 pct=100 unrecorded=0"},
		{row(7, "developer", 1000000) + row(7, "qa", 600000) + row(7, "qa", 400000) + row(8, "qa", 3000000), 0,
			"talos:budget ok issue=7 used=2000000 limit=4000000 effective=4000000 pct=50 unrecorded=0"},
	} {
		dir := t.TempDir()
		e := openEngine(t, dir, `{"limits":{"tokens_per_issue":4000000,"warn_at":0.8}}`, nil)
		engineFile(t, dir, ".git/talos/events.jsonl", c.rows)
		if code, line, err := e.Budget(t.Context(), 7); err != nil || code != c.code || line != c.line {
			t.Errorf("%s: %d %q %v\nwant %d %q", c.rows, code, line, err, c.code, c.line)
		}
	}
}

// test-code-driven-default.sh AC1-AC4 (#602): `talos env` prints
// ORCHESTRATOR=code by default; llm in any letter case is llm; any other
// value is code with one warning; the file provider forces llm with one
// warning. The code driver prints no ref= line; llm prints ref=llm-loop first.
func TestRetiredIOrchestratorDefaultsToCode(t *testing.T) {
	for _, c := range []struct {
		policy, want, warning string
	}{
		{`{}`, "code", ""},
		{`{"execution":{"orchestrator":"code"}}`, "code", ""},
		{`{"execution":{"orchestrator":"llm"}}`, "llm", ""},
		{`{"execution":{"orchestrator":"LLM"}}`, "llm", ""},
		{`{"execution":{"orchestrator":"Llm"}}`, "llm", ""},
		{`{"execution":{"orchestrator":"robot"}}`, "code", "pipeline: execution.orchestrator: unknown value, reading it as code (use code or llm)"},
		{`{"vcs":{"provider":"file"}}`, "llm", "pipeline: execution.orchestrator is llm for this run: the code driver cannot run vcs.provider file"},
	} {
		var warned []string
		e := openEngine(t, t.TempDir(), c.policy, func(line string) { warned = append(warned, line) })
		var b strings.Builder
		if code := e.Environment(t.Context(), &b); code != 0 {
			t.Fatalf("%s: %s", c.policy, b.String())
		}
		got := b.String()
		if !strings.Contains(got, "\nORCHESTRATOR="+c.want+"\n") {
			t.Errorf("%s: want ORCHESTRATOR=%s in %q", c.policy, c.want, got)
		}
		var want []string
		if c.warning != "" {
			want = []string{c.warning}
		}
		if !slices.Equal(warned, want) {
			t.Errorf("%s: warnings %q, want %q", c.policy, warned, want)
		}
		_, refs, _ := strings.Cut(got, "\nref=")
		switch {
		case c.want == "code" && strings.Contains(got, "\nref="):
			t.Errorf("%s: the code driver printed a ref= line: %q", c.policy, got)
		case c.want == "llm" && !strings.HasPrefix(refs, "llm-loop\n"):
			t.Errorf("%s: the first ref is not llm-loop: %q", c.policy, got)
		}
	}
}

// test-config-base-layer-1219.sh AC4-AC6 (#1219): a run reads the repo layer
// from origin/<base>. An origin it cannot read stops the run with
// config-base-unfetchable; a reachable origin without the base branch runs on
// the checkout's layer with one config-base-absent note; a base copy whose
// base_branch names another branch stops with config-base-mismatch.
func TestRetiredIRunReadsTheRepoLayerFromTheBase(t *testing.T) {
	seal := func(dir string, env []string) (string, string) {
		t.Helper()
		var notes bytes.Buffer
		p := &runProcess{since: time.Now(), opt: RunOptions{Stderr: &notes}}
		initial, reason := discoverRun(t.Context(), dir, env, p.warn)
		if reason != "" {
			t.Fatal(reason)
		}
		_, _, reason = p.seal(t.Context(), initial, dir, filepath.Join(dir, ".git", "talos"))
		return reason, notes.String()
	}

	dir, env, git := processCheckout(t)
	git("remote", "add", "origin", filepath.Join(filepath.Dir(dir), "missing.git"))
	if reason, _ := seal(dir, env); reason != "config-base-unfetchable base=main" {
		t.Errorf("AC4 an unreadable origin: %q", reason)
	}

	dir, env, git = processCheckout(t)
	git("init", "--bare", "-q", "--template=", "--initial-branch=main", "../origin.git")
	git("remote", "add", "origin", filepath.Join(filepath.Dir(dir), "origin.git"))
	git("update-ref", "-d", "refs/remotes/origin/main")
	if reason, notes := seal(dir, env); reason != "" || strings.Count(notes, "config-base-absent") != 1 {
		t.Errorf("AC5 an origin without the base branch: %q, notes %q", reason, notes)
	}

	dir, env, git = processCheckout(t)
	git("init", "--bare", "-q", "--template=", "--initial-branch=main", "../origin.git")
	git("remote", "add", "origin", filepath.Join(filepath.Dir(dir), "origin.git"))
	engineFile(t, dir, "talos.pipeline.json", `{"vcs":{"repo":"example/project"},"base_branch":"release"}`)
	git("commit", "-qam", "another base")
	git("push", "-q", "origin", "main")
	git("reset", "-q", "--hard", "HEAD~1")
	if reason, _ := seal(dir, env); reason != "config-base-mismatch base=main" {
		t.Errorf("AC6 a base copy naming another branch: %q", reason)
	}
}

// test-docs-paths-754.sh AC6/AC7 (#754): the docs gate reads its globs from
// docs.paths, and a glob matches across "/". A repo whose docs live under
// .claude/ names its own: .claude/docs/guide.md counts, README.md alone does
// not. With the default, README.md, docs/x.md and internal/config/defaults.tsv
// count, and every other path does not.
func TestRetiredIDocsPathsAreTheDocsGlobs(t *testing.T) {
	if paths, known := docsPaths(".claude/docs/guide.md\n", ".claude/docs/**"); !known || !slices.Equal(paths, []string{".claude/docs/guide.md"}) {
		t.Errorf("AC6 .claude/docs/guide.md: %q %v", paths, known)
	}
	if paths, known := docsPaths("README.md\n", ".claude/docs/**"); !known || len(paths) != 0 {
		t.Errorf("AC6 README.md alone: %q %v", paths, known)
	}
	defaults, ok := config.DefaultText("docs.paths")
	if !ok {
		t.Fatal("docs.paths has no default")
	}
	for _, path := range []string{"README.md", "docs/x.md", "internal/config/defaults.tsv"} {
		if paths, known := docsPaths(path+"\n", defaults); !known || !slices.Equal(paths, []string{path}) {
			t.Errorf("AC7 %s: %q %v", path, paths, known)
		}
	}
	for _, path := range []string{"app.go", "scripts/talos.sh", "docsx.md", "src/README.md.bak"} {
		if paths, known := docsPaths(path+"\n", defaults); !known || len(paths) != 0 {
			t.Errorf("AC7 %s: %q %v", path, paths, known)
		}
	}
}

// test-env-allowlist.sh (#476): a checkout .env, which can come from a PR
// branch, is only looked up for notification names. A denied name (BASH_ENV,
// PATH) never resolves from it, an allowed one beside it still does, quotes
// are stripped literally, `=` stays in the value, and a value is never
// evaluated. Comments, blanks and lines without `=` are skipped.
func TestRetiredICheckoutDotenvIsParsedNotRun(t *testing.T) {
	e := executionFixture(t, `{"runner":"custom","runner_cmd":"/bin/cat"}`, "")
	marker := filepath.Join(e.Dir, "pwned")
	dotenv := strings.Join([]string{
		"# a comment",
		"",
		"no equals sign here",
		"BASH_ENV=" + filepath.Join(e.Dir, "evil.sh"),
		"PATH=" + filepath.Join(e.Dir, "evil"),
		`export SLACK_WEBHOOK_URL="https://hooks.example.invalid/dq?a=b&c=d"`,
		"DISCORD_WEBHOOK_URL='https://hooks.example.invalid/$(touch " + marker + ")'",
		"TEAMS_WEBHOOK_URL=https://hooks.example.invalid/`touch " + marker + "`",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(e.Dir, ".env"), []byte(dotenv), 0600); err != nil {
		t.Fatal(err)
	}
	resolve := e.noticeSecrets(t.Context())
	for name, want := range map[string]string{
		"SLACK_WEBHOOK_URL":   "https://hooks.example.invalid/dq?a=b&c=d",
		"DISCORD_WEBHOOK_URL": "https://hooks.example.invalid/$(touch " + marker + ")",
		"TEAMS_WEBHOOK_URL":   "https://hooks.example.invalid/`touch " + marker + "`",
		"BASH_ENV":            "",
		"PATH":                "",
	} {
		if got := resolve("notifications.slack.webhook", name); got != want {
			t.Errorf("%s resolved to %q, want %q", name, got, want)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a value in the checkout .env was run")
	}
}

// test-env-allowlist.sh (f): the legacy hermes .env is TALOS_HERMES_ENV when
// set, nothing at all when it is set empty (a sandboxed run reads nothing
// outside), and $HOME/.hermes/.env only when it is unset.
func TestRetiredILegacyHermesEnvIsOverridable(t *testing.T) {
	e := executionFixture(t, `{"runner":"custom","runner_cmd":"/bin/cat"}`, "")
	home, other := t.TempDir(), t.TempDir()
	for dir, url := range map[string]string{filepath.Join(home, ".hermes"): "https://hooks.example.invalid/home", other: "https://hooks.example.invalid/other"} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("TEAMS_WEBHOOK_URL="+url+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var base []string
	for _, kv := range e.Env {
		if !strings.HasPrefix(kv, "HOME=") && !strings.HasPrefix(kv, "TALOS_HERMES_ENV=") {
			base = append(base, kv)
		}
	}
	for _, c := range []struct {
		env  []string
		want string
	}{
		{[]string{"HOME=" + home, "TALOS_HERMES_ENV="}, ""},
		{[]string{"HOME=" + home, "TALOS_HERMES_ENV=" + filepath.Join(other, ".env")}, "https://hooks.example.invalid/other"},
		{[]string{"HOME=" + home}, "https://hooks.example.invalid/home"},
	} {
		e.Env = append(slices.Clip(base), c.env...)
		if got := e.noticeSecrets(t.Context())("notifications.teams.webhook", "TEAMS_WEBHOOK_URL"); got != c.want {
			t.Errorf("%v: %q, want %q", c.env, got, c.want)
		}
	}
}

// test-env-qa-keys.sh AC6 and AC8 (#1095): env prints the effective
// QA_BROWSER and QA_UNVERIFIABLE (off and note by default), an invalid value
// reads as the default with one invalid-value warning and does not stop the
// run, and required_checks with ci_covers false (ci_scope full) warns
// required-checks-skip-verify; nothing else does.
func TestRetiredIEnvQAKeysAndVerifyCoverage(t *testing.T) {
	env := func(policy string) string {
		t.Helper()
		var b strings.Builder
		if code := openEngine(t, t.TempDir(), policy, nil).Environment(t.Context(), &b); code != 0 {
			t.Fatalf("%s: exit %d %q", policy, code, b.String())
		}
		return b.String()
	}
	for policy, want := range map[string][]string{
		`{}`: {"\nQA_BROWSER=off\n", "\nQA_UNVERIFIABLE=note\n"},
		`{"qa":{"browser":"playwright","unverifiable":"fail"}}`: {"\nQA_BROWSER=playwright\n", "\nQA_UNVERIFIABLE=fail\n"},
		`{"qa":{"browser":"chrome","unverifiable":"ignore"}}`:   {"\nQA_BROWSER=off\n", "\nQA_UNVERIFIABLE=note\n", "warn reason=invalid-value key=qa.browser\n", "warn reason=invalid-value key=qa.unverifiable\n"},
	} {
		got := env(policy)
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: no %q in %q", policy, w, got)
			}
		}
		if n := strings.Count(got, "reason=invalid-value"); n != len(want)-2 {
			t.Errorf("%s: %d invalid-value warnings in %q", policy, n, got)
		}
	}
	const req = `"merge":{"required_checks":["viewer-tests"]},`
	for policy, warns := range map[string]bool{
		`{` + req + `"verify":{"commands":["make verify-all"],"ci_covers":false}}`:                      true,
		`{` + req + `"verify":{"commands":["make verify-all"]}}`:                                        false,
		`{` + req + `"verify":{"commands":["make verify-all"],"ci_covers":true}}`:                       false,
		`{` + req + `"verify":{"commands":["make verify-all"],"ci_covers":false,"ci_scope":"changed"}}`: false,
		`{"verify":{"commands":["make verify-all"],"ci_covers":false}}`:                                 false,
	} {
		if got := env(policy); strings.Contains(got, "warn reason=required-checks-skip-verify\n") != warns {
			t.Errorf("%s: want the warning %v, got %q", policy, warns, got)
		}
	}
}

// test-env-refs.sh (#547, #602): under the LLM orchestrator env prints
// ref=llm-loop first and then one ref=<topic> per trigger, in a fixed order;
// every topic it can print is a file in skills/pipeline/refs/; the
// code-driven default prints no ref at all, whatever the triggers.
func TestRetiredIEnvNamesThePlaybookRefs(t *testing.T) {
	const llm = `"execution":{"orchestrator":"llm"}`
	nd := func(member string) string {
		return `{"vcs":{"provider":"github"},"pr":{"draft":false},` + llm + `,` + member + `}`
	}
	for _, c := range []struct {
		policy string
		env    []string
		want   string
	}{
		{`{"vcs":{"provider":"github"},` + llm + `}`, nil, "llm-loop draft-order"},
		{`{"vcs":{"provider":"github"},"pr":{"draft":false},` + llm + `}`, nil, "llm-loop"},
		{nd(`"roles":{"planner":true}`), nil, "llm-loop planner"},
		{nd(`"roles":{"adversarial":true}`), nil, "llm-loop adversarial"},
		{nd(`"merge":{"auto":false}`), nil, "llm-loop human-merge"},
		{nd(`"merge":{"required_checks":["ci / test"]}`), nil, "llm-loop ci-gate"},
		{`{"vcs":{"provider":"file"},"pr":{"draft":false}}`, nil, "llm-loop file-mode"},
		{nd(`"hooks":{"pre_dispatch":"echo hi"}`), nil, "llm-loop hooks"},
		{nd(`"agents":{"runner":"codex"}`), nil, "llm-loop harness"},
		{nd(`"agents":{"roles":{"qa":{"runner":"codex"}}}`), nil, "llm-loop harness"},
		{nd(`"agents":{"subagents":false}`), nil, "llm-loop harness"},
		{nd(`"agents":{"fallback":["codex"]}`), nil, "llm-loop harness"},
		{nd(`"agents":{"runner":"claude"}`), []string{"TALOS_HARNESS=pi"}, "llm-loop harness"},
		{nd(`"agents":{"runner":"claude"}`), []string{"TALOS_HARNESS=claude-code"}, "llm-loop"},
		{`{"vcs":{"provider":"github"},"roles":{"planner":true},"agents":{"runner":"codex"},` + llm + `}`, nil, "llm-loop draft-order planner harness"},
		{`{"vcs":{"provider":"github"}}`, nil, ""},
		{`{"vcs":{"provider":"github"},"merge":{"auto":false},"roles":{"adversarial":true},"agents":{"runner":"codex"}}`, nil, ""},
	} {
		var b strings.Builder
		if code := openEngine(t, t.TempDir(), c.policy, nil, c.env...).Environment(t.Context(), &b); code != 0 {
			t.Fatalf("%s: exit %d %q", c.policy, code, b.String())
		}
		var refs []string
		for _, line := range strings.Split(b.String(), "\n") {
			if ref, ok := strings.CutPrefix(line, "ref="); ok {
				refs = append(refs, ref)
			}
		}
		if got := strings.Join(refs, " "); got != c.want {
			t.Errorf("%s %v: refs %q, want %q", c.policy, c.env, got, c.want)
		}
	}
	for _, topic := range []string{"llm-loop", "draft-order", "planner", "adversarial", "human-merge", "ci-gate", "file-mode", "hooks", "harness"} {
		if _, err := os.Stat(filepath.Join("..", "..", "skills", "pipeline", "refs", topic+".md")); err != nil {
			t.Errorf("env can print ref=%s but there is no ref file: %v", topic, err)
		}
	}
}

// test-hooks-pre-dispatch.sh (#181): hooks.pre_dispatch output leads the
// prompt the runner gets under "## Context"; with no key, or a hook that fails,
// overruns hooks.timeout_s or prints nothing, the prompt has no context block
// and nothing of the hook; the hook reads role, issue, pr, repo, base_branch,
// worktree_path and files_hint on stdin.
func TestRetiredIPreDispatchContext(t *testing.T) {
	message := func(hooks string) string {
		t.Helper()
		e := executionFixture(t, `{"runner":"custom","runner_cmd":"/bin/cat"}`, hooks)
		x, err := e.Execute(t.Context(), prompt.Request{Role: "validator", Issue: 42}, false, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		return string(x.Message)
	}
	if text := message(""); strings.Contains(text, "## Context") || !strings.Contains(text, "Issue #42") {
		t.Errorf("(d) no hook: %.300q", text)
	}
	if text := message(`,"hooks":{"pre_dispatch":"cat > /dev/null; echo MARKER-9f3a","timeout_s":5}`); !strings.HasPrefix(text, "## Context\nMARKER-9f3a\n---") || !strings.Contains(text, "Issue #42") {
		t.Errorf("(a) the hook output does not lead the prompt: %.300q", text)
	}
	// A fast hook under a day-long timeout returns at once: no watchdog of the
	// timeout outlives it and holds the stage up.
	start := time.Now()
	if text := message(`,"hooks":{"pre_dispatch":"cat > /dev/null; echo fast-ok","timeout_s":86400}`); !strings.HasPrefix(text, "## Context\nfast-ok\n") {
		t.Errorf("fast hook: %.300q", text)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("a fast hook held the stage for %s", took)
	}
	for name, hooks := range map[string]string{
		"failing": `,"hooks":{"pre_dispatch":"cat > /dev/null; echo should-not-appear; exit 1","timeout_s":5}`,
		"slow":    `,"hooks":{"pre_dispatch":"cat > /dev/null; sleep 10; echo too-late","timeout_s":1}`,
		"empty":   `,"hooks":{"pre_dispatch":"cat > /dev/null","timeout_s":5}`,
	} {
		start := time.Now()
		text := message(hooks)
		if strings.Contains(text, "## Context") || strings.Contains(text, "should-not-appear") || strings.Contains(text, "too-late") || !strings.Contains(text, "Issue #42") {
			t.Errorf("(b) %s hook changed the prompt: %.300q", name, text)
		}
		if took := time.Since(start); name == "slow" && took > 8*time.Second {
			t.Errorf("(b) the slow hook was not cut at hooks.timeout_s: %s", took)
		}
	}

	e := executionFixture(t, `{"runner":"custom","runner_cmd":"/bin/cat"}`, `,"hooks":{"pre_dispatch":"cat > \"$HOME/hook-stdin.json\"; echo ok","timeout_s":5}`)
	if _, err := e.Execute(t.Context(), prompt.Request{Role: "validator", Issue: 42}, false, io.Discard); err != nil {
		t.Fatal(err)
	}
	home := envValue(e.Env, "HOME")
	data, err := os.ReadFile(filepath.Join(home, "hook-stdin.json"))
	var in map[string]any
	if err != nil || json.Unmarshal(data, &in) != nil {
		t.Fatalf("(c) no stdin captured under %s: %v %q", home, err, data)
	}
	_, hint := in["files_hint"].([]any)
	for _, key := range []string{"base_branch", "repo", "worktree_path", "pr"} {
		if _, ok := in[key]; !ok {
			t.Errorf("(c) stdin lacks %s: %s", key, data)
		}
	}
	if in["role"] != "validator" || in["issue"] != float64(42) || !hint {
		t.Errorf("(c) stdin: %s", data)
	}
}

// test-hand-stage-events-897.sh AC6, past what TestNoticeRecordsHandMergeOnce
// holds: each pull request gets its own merged event; PIPELINE_PR names the PR
// a message does not; no issue or no PR number is no event; another notify
// event writes nothing.
func TestRetiredIHandMergedEventPerPullRequest(t *testing.T) {
	w := newNoticeWorld(t)
	w.file(filepath.Join(w.dir, "talos.pipeline.json"), `{"notifications":{"events":["blocked"]}}`)
	w.notify(nil, "merged", "#7", "PR #12 merged", "7")
	w.notify(nil, "merged", "#7", "PR #13 merged", "7")
	w.notify([]string{"PIPELINE_PR=14"}, "merged", "#7", "merged", "7")
	w.notify(nil, "merged", "#7", "merged, no PR number", "7")
	w.notify(nil, "merged", "no-issue", "PR #15 merged", "no-issue")
	w.notify(nil, "pr-opened", "#7", "PR #16 opened", "7")
	path, err := w.open(nil).eventLogPath()
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	var prs []string
	for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
		if line == "" {
			continue
		}
		if !strings.Contains(line, `"event": "merged"`) || !strings.Contains(line, `"issue": 7`) || !strings.Contains(line, `"source": "hand"`) {
			t.Errorf("unexpected row: %s", line)
		}
		_, rest, _ := strings.Cut(line, `"pr": `)
		pr, _, _ := strings.Cut(rest, ",")
		prs = append(prs, pr)
	}
	if strings.Join(prs, " ") != "12 13 14" {
		t.Errorf("merged events for PRs %q, want 12 13 14", prs)
	}
}

// test-ci-parallel-qa.sh AC1/AC2 (#836): with ci.parallel_with_qa in effect,
// QA on the PR made ready is dispatched with no pr-checks-required call before
// it (CI runs beside QA). With it off, the qa_mode ci wait reads the required
// checks before QA, and a red answer reaches QA as CIRed.
func TestRetiredICIParallelQASkipsTheCIWait(t *testing.T) {
	dir := t.TempDir()
	engineFile(t, dir, ".git/HEAD", "ref: refs/heads/topic\n")
	for _, name := range []string{"objects", "refs"} {
		if err := os.Mkdir(filepath.Join(dir, ".git", name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	e := openEngine(t, dir, `{"base_branch":"stable","verify":{"qa_mode":"ci"},"merge":{"required_checks":["ci-complete"]},"pr":{"draft":true}}`, nil, "TALOS_NOW=1000")
	var verbs []string
	var checks error
	nextGate(t, e, nextClient(func(verb string, args []string, _ []byte) ([]byte, error) {
		verbs = append(verbs, verb)
		switch verb {
		case "pr-mergeable":
			return []byte("MERGEABLE\n"), nil
		case "pr-is-draft":
			return []byte("ready\n"), queueLandStatus(1)
		case "pr-checks-required":
			return nil, checks
		}
		return nil, fmt.Errorf("unexpected verb %s", verb)
	}))
	head := strings.Repeat("a", 40)
	before := func(d Decisions) (bookkeeping.Step, *prompt.Request, *bookkeeping.StageRun) {
		t.Helper()
		verbs = nil
		f := &foreground{e: e, opt: RunOptions{Stdout: io.Discard, Stderr: io.Discard}}
		req := &prompt.Request{Role: "qa", PR: 12, Issue: 7}
		run := &bookkeeping.StageRun{PR: 12, Issue: 7, Head: head}
		return f.beforeQA(t.Context(), d, req, run), req, run
	}

	s, _, _ := before(Decisions{Draft: true, ParallelCI: true})
	if s.Kind != "" || slices.Contains(verbs, "pr-checks-required") {
		t.Errorf("AC1 parallel: step %+v after %v, want QA dispatched with no pr-checks-required", s, verbs)
	}

	s, req, run := before(Decisions{Draft: true})
	if s.Kind != "" || strings.Count(strings.Join(verbs, " "), "pr-checks-required") != 1 || req.RequiredCIRed == nil || *req.RequiredCIRed {
		t.Errorf("AC2 serial green: step %+v after %v, red %v, want one CI read then QA", s, verbs, req.RequiredCIRed)
	}
	checks = &review.ExitError{Code: 1, Message: "pr-checks-required: failed: ci-complete"}
	s, req, run = before(Decisions{Draft: true})
	if s.Kind != "" || !run.CIRed || req.RequiredCIRed == nil || !*req.RequiredCIRed {
		t.Errorf("AC2 serial red: step %+v, CIRed %t, want QA dispatched told CI is red", s, run.CIRed)
	}
}

// test-lease-holder-pid.sh AC5 (#1076): with execution.orchestrator llm and a
// context budget, a dispatch with no readable transcript warns
// context-unknown (TALOS_LEASE_PID alone leaves the check on); under
// TALOS_RUN_PID the context budget check is skipped.
func TestRetiredIContextBudgetSkippedUnderRun(t *testing.T) {
	const policy = `{"execution":{"orchestrator":"llm","context_budget_tokens":100000}}`
	s := &router.State{Queued: []int{7}}
	a := router.Action{Kind: router.Dispatch, Stage: router.StageQA, Issue: 7, PR: 12}
	for name, c := range map[string]struct {
		env  []string
		warn bool
	}{
		"lease pid alone": {[]string{"TALOS_LEASE_PID=" + fmt.Sprint(os.Getpid())}, true},
		"run pid":         {[]string{"TALOS_RUN_PID=" + fmt.Sprint(os.Getpid())}, false},
		"run and lease":   {[]string{"TALOS_RUN_PID=" + fmt.Sprint(os.Getpid()), "TALOS_LEASE_PID=" + fmt.Sprint(os.Getppid())}, false},
	} {
		dir := t.TempDir()
		for _, key := range []string{"TALOS_HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
			t.Setenv(key, t.TempDir())
		}
		var warned []string
		e := openEngine(t, dir, policy, func(w string) { warned = append(warned, w) }, c.env...)
		if stop := e.contextStop(t.Context(), s, a); stop != nil {
			t.Errorf("%s: stopped %s", name, stop)
		}
		if got := strings.Contains(strings.Join(warned, "\n"), "warn reason=context-unknown"); got != c.warn {
			t.Errorf("%s: context-unknown warned %t, want %t (%q)", name, got, c.warn, warned)
		}
	}
}

// test-isolation.sh (#98, #120): execution.isolation defaults to worktree;
// branch is accepted only with issues.max_parallel 1; checkout is refused as
// not yet implemented; an unknown mode lists the valid values; and a
// non-integer max_parallel ("two" or "") is refused in every mode, naming the
// value, before the mode is looked at.
func TestRetiredIIsolationValidation(t *testing.T) {
	for _, tc := range []struct {
		name, policy, isolation string
		want                    []string
	}{
		{"absent config", `{}`, "worktree", nil},
		{"absent isolation, max_parallel 1", `{"issues":{"max_parallel":1}}`, "worktree", nil},
		{"branch, max_parallel 1", `{"execution":{"isolation":"branch"},"issues":{"max_parallel":1}}`, "branch", nil},
		{"branch, max_parallel 2", `{"execution":{"isolation":"branch"},"issues":{"max_parallel":2}}`, "", []string{"max_parallel: 1"}},
		{"checkout", `{"execution":{"isolation":"checkout"}}`, "", []string{"not yet implemented"}},
		{"unknown mode", `{"execution":{"isolation":"bogus"}}`, "", []string{`"bogus"`, "worktree", "branch"}},
		{"branch, max_parallel two", `{"execution":{"isolation":"branch"},"issues":{"max_parallel":"two"}}`, "", []string{"issues.max_parallel", `"two"`}},
		{"branch, max_parallel empty", `{"execution":{"isolation":"branch"},"issues":{"max_parallel":""}}`, "", []string{"issues.max_parallel", `""`}},
		{"worktree, max_parallel two", `{"execution":{"isolation":"worktree"},"issues":{"max_parallel":"two"}}`, "", []string{"issues.max_parallel", `"two"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range []string{"TALOS_HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
				t.Setenv(name, t.TempDir())
			}
			var warned []string
			e := openEngine(t, dir, tc.policy, func(s string) { warned = append(warned, s) })
			var b strings.Builder
			code := e.Environment(t.Context(), &b)
			if tc.want == nil {
				if code != 0 || !strings.Contains(b.String(), "\nISOLATION="+tc.isolation+"\n") {
					t.Fatalf("exit %d, want 0 with ISOLATION=%s: %q (warnings %q)", code, tc.isolation, b.String(), warned)
				}
				return
			}
			text := strings.Join(warned, "\n")
			if code != 1 || b.String() != "stop reason=isolation-invalid\n" {
				t.Fatalf("exit %d stdout %q, want exit 1 isolation-invalid", code, b.String())
			}
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Errorf("diagnostic %q does not contain %q", text, want)
				}
			}
		})
	}
}

// test-notify.sh part 2 (#284, #283): a project template for the platform wins
// over the project's event template, which wins over the shipped one; a template
// substitutes only the documented variables, so it cannot print an exported
// secret.
func TestRetiredINotifyTemplateOrderAndSecrets(t *testing.T) {
	w := newNoticeWorld(t)
	dir := filepath.Join(w.dir, "templates", "notifications")
	posted := func() string {
		s := w.http.String()
		w.http.Reset()
		return s
	}
	w.file(filepath.Join(dir, "validator.md"), "PROJECT-EVENT ${SUMMARY}\n")
	w.notify(goldenSinks["slack-webhook"], "validator", "#42", "Confirmed on main.", "42")
	if got := posted(); !strings.Contains(got, "PROJECT-EVENT") || !strings.Contains(got, "Confirmed on main.") {
		t.Errorf("the project's event template is not used: %s", got)
	}
	w.file(filepath.Join(dir, "slack", "validator.md"), "PROJECT-SLACK ${SUMMARY}\n")
	w.notify(goldenSinks["slack-webhook"], "validator", "#42", "Confirmed on main.", "42")
	if got := posted(); !strings.Contains(got, "PROJECT-SLACK") || strings.Contains(got, "PROJECT-EVENT") {
		t.Errorf("the platform template does not win: %s", got)
	}
	w.file(filepath.Join(dir, "slack", "validator.md"), "LEAK ${SLACK_WEBHOOK_URL} ${TALOS_SECRET_PROBE} ${HOME} ${SUMMARY}\n")
	w.notify(append(goldenSinks["slack-webhook"], "TALOS_SECRET_PROBE=s3cr3t-value"), "validator", "#42", "Confirmed on main.", "42")
	var payload string
	for _, line := range strings.Split(strings.TrimSpace(posted()), "\n") {
		if cols := strings.Split(line, "\t"); len(cols) > 1 {
			payload += cols[1]
		}
	}
	for _, secret := range []string{"hooks.slack.test", "s3cr3t-value", w.home} {
		if strings.Contains(payload, secret) {
			t.Errorf("a template printed %q: %s", secret, payload)
		}
	}
	if !strings.Contains(payload, "LEAK") || !strings.Contains(payload, "Confirmed on main.") {
		t.Errorf("the template or its documented variable is missing: %s", payload)
	}
}

// test-notify-buzz.sh: the Buzz relay and channel come from
// notifications.buzz_relay and notifications.buzz_channel in the config file, and
// an exported BUZZ_RELAY_URL wins over the config value.
func TestRetiredIBuzzRelayFromConfig(t *testing.T) {
	w := newNoticeWorld(t)
	w.file(filepath.Join(w.dir, "talos.pipeline.json"),
		`{"notifications":{"buzz_relay":"wss://config-relay.example","buzz_channel":"chan-from-config"}}`)
	key := []string{"BUZZ_BOT_PRIVATE_KEY=deadbeef"}
	nak := func() string {
		data, err := os.ReadFile(filepath.Join(w.bin, "nak.log"))
		if err != nil {
			t.Fatalf("nak was not run: %v\n%s", err, w.text.String())
		}
		os.Remove(filepath.Join(w.bin, "nak.log"))
		return string(data)
	}
	w.notify(key, "info", "#1", "m", "1")
	if got := nak(); !strings.Contains(got, "wss://config-relay.example") || !strings.Contains(got, "h=chan-from-config") {
		t.Errorf("relay and channel from the config: %s", got)
	}
	w.notify(append(key, "BUZZ_RELAY_URL=wss://env-relay.example"), "info", "#2", "m", "2")
	if got := nak(); !strings.Contains(got, "wss://env-relay.example") || strings.Contains(got, "config-relay") {
		t.Errorf("BUZZ_RELAY_URL does not win over the config: %s", got)
	}
}

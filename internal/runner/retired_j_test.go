package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// test-profile-model-from.sh AC1, AC3, AC9 (#1216): with model auto and
// agents.model_from, claude gets --model <id> and the four ANTHROPIC_*MODEL
// variables, the token goes as a bearer token, and a gateway that is
// unreachable or answers non-2xx stops the stage before any runner starts.
func TestRetiredJ_ModelFromReachesClaude(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/broken":
			w.WriteHeader(http.StatusInternalServerError)
		case r.Header.Get("Authorization") != "Bearer secret-token":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			fmt.Fprint(w, `{"data":[{"id":"local-coder"}]}`)
		}
	}))
	h := newHarness(t)
	h.runner.ModelToken = "secret-token"
	h.runner.Config.Agents = Agents{Model: "auto", ModelFrom: server.URL + "/v1/models"}
	h.run(h.request())
	calls := h.calls("claude")
	if len(calls) != 1 {
		t.Fatalf("claude calls: %d", len(calls))
	}
	if i := slices.Index(calls[0].Args, "--model"); i < 0 || i+1 >= len(calls[0].Args) || calls[0].Args[i+1] != "local-coder" {
		t.Errorf("args %q", calls[0].Args)
	}
	for _, name := range []string{"ANTHROPIC_MODEL", "ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL"} {
		equal(t, name, getenv(calls[0].Env, name), "local-coder")
	}
	if strings.Contains(h.out.String()+h.err.String(), "secret-token") {
		t.Error("the model token was printed")
	}

	broken := server.URL + "/broken"
	server.Close()
	for _, from := range []string{broken, "http://127.0.0.1:1/v1/models"} {
		h := newHarness(t)
		h.runner.Config.Agents = Agents{Model: "auto", ModelFrom: from}
		if result, err := h.runner.Run(context.Background(), h.request()); err == nil && result.ExitCode == 0 {
			t.Errorf("%s: the stage ran: %+v", from, result)
		}
		if n := len(h.calls("claude")); n != 0 {
			t.Errorf("%s: %d runner calls before the model was known", from, n)
		}
	}
}

// test-prompt-cache-ttl.sh AC1, AC3, AC4 (#603): the claude runner starts
// developer and qa stages with CLAUDE_CODE_PROMPT_CACHE_TTL=1h, no other role,
// and never over a value the caller already set; the developer and qa agent
// profiles ask for the 1-hour cache in their frontmatter and no other does.
func TestRetiredJ_PromptCacheTTLOnlyForSuiteWaitingRoles(t *testing.T) {
	for _, c := range []struct {
		role, preset, want string
	}{
		{"developer", "", "1h"},
		{"qa", "", "1h"},
		{"reviewer", "", ""},
		{"pm", "", ""},
		{"docs", "", ""},
		{"qa", "5m", "5m"},
	} {
		h := newHarness(t)
		req := h.request()
		req.Role = c.role
		if c.role != "developer" {
			profile, err := filepath.Abs(filepath.Join("..", "..", "agents", c.role+".md"))
			if err != nil {
				t.Fatal(err)
			}
			req.RoleProfile = profile
		}
		if c.preset != "" {
			req.Env = append(slices.Clone(req.Env), "CLAUDE_CODE_PROMPT_CACHE_TTL="+c.preset)
		}
		h.run(req)
		calls := h.calls("claude")
		if len(calls) != 1 {
			t.Fatalf("%s: claude calls: %d", c.role, len(calls))
		}
		var seen []string
		for _, kv := range calls[0].Env {
			if strings.HasPrefix(kv, "CLAUDE_CODE_PROMPT_CACHE_TTL=") {
				seen = append(seen, kv)
			}
		}
		var want []string
		if c.want != "" {
			want = []string{"CLAUDE_CODE_PROMPT_CACHE_TTL=" + c.want}
		}
		if !slices.Equal(seen, want) {
			t.Errorf("%s (preset %q): cache variables %q, want %q", c.role, c.preset, seen, want)
		}
	}

	agents, err := filepath.Glob(filepath.Join("..", "..", "agents", "*.md"))
	if err != nil || len(agents) < 9 {
		t.Fatalf("agent profiles: %v %v", agents, err)
	}
	for _, path := range agents {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		front, _, _ := strings.Cut(strings.TrimPrefix(string(data), "---\n"), "\n---")
		asks := strings.Contains(front, "experimental:\n  cacheTtl: 1h")
		name := filepath.Base(path)
		if want := name == "developer.md" || name == "qa.md"; asks != want {
			t.Errorf("%s asks for the 1-hour cache: %t, want %t", name, asks, want)
		}
	}
}

// test-provider-quota-json.sh AC1, AC3, AC4, AC5 (#1677): a JSON result whose
// `result` is the monthly-spend-limit line (straight or curly apostrophe) is a
// provider quota; one whose prose only mentions a limit is a task failure. A
// claude stage printing that JSON and exiting 1 ends on the quota wait, and an
// unrecognised failure is kept at <git common dir>/talos/last-failed/<role>.out.
func TestRetiredJ_QuotaInsideTheJSONResultIsAWait(t *testing.T) {
	const spend = "You've hit your monthly spend limit · raise it at claude.ai/settings"
	for text, want := range map[string]string{
		`{"type":"result","result":"` + spend + `"}`:                                  "provider quota",
		`{"type":"result","result":"` + strings.Replace(spend, "'", "’", 1) + `"}`:    "provider quota",
		`{"type":"result","result":"Done. Note: the API has a monthly spend limit."}`: "task ",
	} {
		class, detail := Classify(Claude, 1, "", text)
		equal(t, text, string(class)+" "+detail, want)
	}

	h := newHarness(t)
	h.fake("claude", fake{Exit: 1, Stdout: `{"type":"result","is_error":true,"result":"` + spend + `"}`})
	if result := h.run(h.request()); result.Quota == nil {
		t.Error("a spend limit in the JSON result is no quota wait")
	}
	h.logged("pipeline-agent: provider-quota-exhausted retry_after_s=900")
	// test-provider-quota-wait.sh AC3: the runner is down, for provider-quota,
	// until at least the emitted wait has passed.
	var marks map[string]struct {
		DownUntil time.Time `json:"down_until"`
		Reason    string    `json:"reason"`
	}
	if err := json.Unmarshal([]byte(h.marks()), &marks); err != nil {
		t.Fatalf("providers.json: %v %s", err, h.marks())
	}
	if m := marks["claude"]; m.Reason != "provider-quota" || m.DownUntil.Before(time.Now().Add(890*time.Second)) {
		t.Errorf("claude mark %+v, want provider-quota for at least 900 s", m)
	}

	h = newHarness(t)
	h.fake("claude", fake{Exit: 1, Stdout: `{"type":"result","is_error":true,"result":"something unexpected"}`})
	result := h.run(h.request())
	if result.Quota != nil {
		t.Error("an unrecognised failure waits for a quota")
	}
	if want := filepath.Join("talos", "last-failed", "developer.out"); !strings.HasSuffix(result.FailedOutput, want) {
		t.Errorf("failed output kept at %q, want .../%s", result.FailedOutput, want)
	}
	if kept, err := os.ReadFile(result.FailedOutput); err != nil || !strings.Contains(string(kept), "something unexpected") {
		t.Errorf("the failed output was not kept: %q %v", kept, err)
	}
}

// test-pm-no-suite-rerun-1090.sh: what a PM stage sends is the shipped role
// profile joined with the rendered task, and that text keeps the #1090 rules: a
// criterion's test runs no other test file and not the suite, the verify list
// carries regression safety, and diff or files-touched criteria stay prose.
func TestRetiredJ_PMPromptKeepsTheFocusedTestRule(t *testing.T) {
	h := newHarness(t)
	profile, err := filepath.Abs(filepath.Join("..", "..", "agents", "pm.md"))
	if err != nil {
		t.Fatal(err)
	}
	req := h.request()
	req.Role, req.Issue, req.RoleProfile, req.Task = "pm", 1090, profile, "Issue #1090 has been CONFIRMED."
	h.run(req)
	calls := h.calls("claude")
	if len(calls) != 1 {
		t.Fatalf("claude calls: %d\n%s", len(calls), h.err.String())
	}
	sent := strings.Join(strings.Fields(calls[0].Prompt), " ")
	for _, want := range []string{
		"You are the **Project Manager**. A validator has CONFIRMED",
		"Issue #1090 has been CONFIRMED.",
		"A criterion's test never runs other test files or the whole suite",
		"the `verify` list carries regression safety",
		"files touched, `git diff`, or lint/format/type-check clean is `(prose: ...)`, never `(test)` or `(same)`",
	} {
		if !strings.Contains(sent, want) {
			t.Errorf("the PM prompt lacks %q", want)
		}
	}
}

// test-same-guard-changed-1221.sh AC6, AC7 (#1221): the PM stage's prompt
// (its profile joined with the task) makes a guard whose assertion has to
// change a (test) criterion, not (same), and says the red commit carries its
// updated assertions.
func TestRetiredJ_PMPromptMakesAChangedGuardATest(t *testing.T) {
	h := newHarness(t)
	profile, err := filepath.Abs(filepath.Join("..", "..", "agents", "pm.md"))
	if err != nil {
		t.Fatal(err)
	}
	req := h.request()
	req.Role, req.Issue, req.RoleProfile, req.Task = "pm", 1221, profile, "Issue #1221 has been CONFIRMED."
	h.run(req)
	calls := h.calls("claude")
	if len(calls) != 1 {
		t.Fatalf("claude calls: %d\n%s", len(calls), h.err.String())
	}
	sent := strings.Join(strings.Fields(calls[0].Prompt), " ")
	for _, want := range []string{
		"You are the **Project Manager**.",
		"Issue #1221 has been CONFIRMED.",
		"A guard whose assertion has to change for the fix is a `(test)` criterion, not `(same)`",
		"the red commit carries its updated assertions",
	} {
		if !strings.Contains(sent, want) {
			t.Errorf("the PM prompt lacks %q", want)
		}
	}
}

// test-role-profile.sh AC1-AC3 (#1214): a role borrows one profile's
// connection, one hop only: the borrowed profile's own role redirect is not
// followed; the active profile's allowed tools stay; every other role resolves
// as it does without the key.
func TestRetiredJ_BorrowedProfileIsOneHop(t *testing.T) {
	const profiles = `"profiles":{
		"local":{"runner":"custom","runner_cmd":"local","model":"glm-local","claude_allowed_tools":["Bash(localonlyrule:*)"]%s},
		"remote":{"runner":"custom","runner_cmd":"remote","model":"opus","claude_allowed_tools":["Bash(neverusedrule:*)"],"roles":{"adversarial":{"profile":"third"}}},
		"third":{"runner":"custom","runner_cmd":"third","model":"sonnet"}}`
	resolve := func(redirect string) Config {
		t.Helper()
		cfg, err := ResolveConfig(connectionConfig(t, `{}`, `{"agents":{"profile":"local",`+fmt.Sprintf(profiles, redirect)+`}}`))
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := resolve(`,"roles":{"adversarial":{"profile":"remote"}}`)
	adv, err := cfg.Primary("adversarial", false)
	if err != nil || adv.Account() != "profile:remote:custom" || adv.Command != "remote" || adv.Model != "opus" {
		t.Errorf("the borrowing role: %+v, %v; want remote's connection, not third's", adv, err)
	}
	if got := cfg.Agents.ClaudeAllowedTools; !slices.Equal(got, []string{"Bash(localonlyrule:*)"}) {
		t.Errorf("allowed tools %q, want the active profile's", got)
	}
	plain := resolve("")
	for _, role := range []string{"developer", "qa", "reviewer", "security", "docs"} {
		with, err1 := cfg.Primary(role, false)
		without, err2 := plain.Primary(role, false)
		if err1 != nil || err2 != nil || with.Account() != without.Account() || with.Command != without.Command || with.Model != without.Model {
			t.Errorf("%s changed with another role's redirect: %+v against %+v", role, with, without)
		}
	}
}

// test-role-profile-override.sh: with both a .claude/agents and a neutral
// .agents/talos/agents profile the first wins; a checkout's .talos/agents is no
// candidate, so the install's profile is used; a neutral agents directory that
// is a link is skipped; a role with a digit and a dash is a valid name; a role
// found nowhere is refused, by name.
func TestRetiredJ_RoleProfileOverridePrecedence(t *testing.T) {
	repo, install, outside := t.TempDir(), t.TempDir(), t.TempDir()
	write := func(dir, name string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("---\nname: x\n---\nbody\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	find := func(role string) (string, error) { return FindRoleProfile(repo, install, role) }
	claude := write(repo, ".claude/agents/developer.md")
	write(repo, ".agents/talos/agents/developer.md")
	if got, err := find("developer"); err != nil || got != claude {
		t.Errorf("both: %q, %v; want the .claude/agents profile", got, err)
	}
	installed := write(install, "agents/qa.md")
	write(repo, ".talos/agents/qa.md")
	if got, err := find("qa"); err != nil || got != installed {
		t.Errorf("a checkout .talos/agents: %q, %v; want the install's profile", got, err)
	}
	reviewer := write(install, "agents/reviewer.md")
	write(outside, "agents-dir/reviewer.md")
	if err := os.Remove(filepath.Join(repo, ".agents", "talos", "agents", "developer.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(repo, ".agents", "talos", "agents")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "agents-dir"), filepath.Join(repo, ".agents", "talos", "agents")); err != nil {
		t.Fatal(err)
	}
	if got, err := find("reviewer"); err != nil || got != reviewer {
		t.Errorf("a linked neutral directory: %q, %v; want the install's profile", got, err)
	}
	digit := write(repo, ".claude/agents/dev2-b.md")
	if got, err := find("dev2-b"); err != nil || got != digit {
		t.Errorf("dev2-b: %q, %v", got, err)
	}
	if got, err := find("nosuchrole"); err == nil || got != "" || !strings.Contains(err.Error(), "nosuchrole") {
		t.Errorf("a missing role: %q, %v", got, err)
	}
}

// test-role-profile-context-window.sh AC2-AC6 (#1243): a role that borrows a
// profile takes context_window from that profile's view, its own role entry
// there winning; a window on the borrowing role's own entry wins over both; a
// role with no profile key resolves as before; an exported
// CLAUDE_CODE_AUTO_COMPACT_WINDOW still wins; a borrowed custom runner gets
// the borrowed window as TALOS_CONTEXT_WINDOW.
func TestRetiredJ_BorrowedProfileContextWindow(t *testing.T) {
	window := func(project, role string) int {
		t.Helper()
		cfg, err := ResolveConfig(connectionConfig(t, `{}`, project))
		if err != nil {
			t.Fatal(err)
		}
		c, err := cfg.Primary(role, false)
		if err != nil {
			t.Fatal(err)
		}
		return c.ContextWindow
	}
	// Custom runners: the fixture's PATH holds no claude, which would make a
	// claude profile unusable before any window is read.
	const local = `"local":{"runner":"custom","runner_cmd":"local","context_window":131072,"roles":{"adversarial":{"profile":"remote"%s}}}`
	for _, c := range []struct {
		name, project, role string
		want                int
	}{
		{"the borrowed profile's window", `{"agents":{"profile":"local","profiles":{` + fmt.Sprintf(local, "") +
			`,"remote":{"runner":"custom","runner_cmd":"remote","context_window":200000}}}}`, "adversarial", 200000},
		{"the borrowed profile's role window", `{"agents":{"profile":"local","profiles":{` + fmt.Sprintf(local, "") +
			`,"remote":{"runner":"custom","runner_cmd":"remote","context_window":200000,"roles":{"adversarial":{"context_window":300000}}}}}}`, "adversarial", 300000},
		{"the borrowing role's own window", `{"agents":{"profile":"local","profiles":{` + fmt.Sprintf(local, `,"context_window":50000`) +
			`,"remote":{"runner":"custom","runner_cmd":"remote","context_window":200000}}}}`, "adversarial", 50000},
		{"no profile key, no active profile", `{"agents":{"runner":"custom","runner_cmd":"base","context_window":64000}}`, "developer", 64000},
		{"no profile key, an active profile", `{"agents":{"profile":"local","profiles":{` + fmt.Sprintf(local, "") +
			`,"remote":{"runner":"custom","runner_cmd":"remote","context_window":200000}}}}`, "developer", 131072},
	} {
		if got := window(c.project, c.role); got != c.want {
			t.Errorf("%s: context_window %d, want %d", c.name, got, c.want)
		}
	}

	h := newHarness(t)
	h.runner.Config.Agents = Agents{Runner: Claude, Roles: map[string]Role{"developer": {Profile: "claude"}}}
	h.runner.Config.Profile = "local"
	h.runner.Config.Profiles = map[string]Agents{"local": {Runner: Claude, ContextWindow: 131072}, "claude": {Runner: Claude, ContextWindow: 200000}}
	req := h.request()
	req.Env = append(slices.Clone(h.env), "CLAUDE_CODE_AUTO_COMPACT_WINDOW=7777")
	h.run(req)
	if got := getenv(h.calls("claude")[0].Env, "CLAUDE_CODE_AUTO_COMPACT_WINDOW"); got != "7777" {
		t.Errorf("an exported window was replaced by %q", got)
	}

	h = newHarness(t)
	h.runner.Config.Agents = Agents{Runner: Claude, Roles: map[string]Role{"developer": {Profile: "remote"}}}
	h.runner.Config.Profile = "local"
	h.runner.Config.Profiles = map[string]Agents{"local": {Runner: Claude, ContextWindow: 131072},
		"remote": {Runner: Custom, RunnerCmd: "custom-agent", ContextWindow: 200000}}
	h.run(h.request())
	if got := getenv(h.calls("custom-agent")[0].Env, "TALOS_CONTEXT_WINDOW"); got != "200000" {
		t.Errorf("the borrowed custom runner got TALOS_CONTEXT_WINDOW=%q, want 200000", got)
	}
}

// test-restamp-flush-model-1161.sh AC1-AC3 and AC9: a failed attempt keeps the
// model it ran with when the next entry sets another one or none, the finishing
// attempt names its own, and on a re-stamp a failover profile entry runs on its
// own model, once, not the role's restamp_model.
func TestRetiredJ_EachAttemptNamesItsOwnModel(t *testing.T) {
	for _, c := range []struct {
		name, next, want string
		restamp          bool
	}{
		{"the next entry sets a model", "sonnet", "sonnet", false},
		{"the next entry sets none", "", "", false},
		{"a re-stamp keeps the profile entry's model", "sonnet", "sonnet", true},
	} {
		h := newHarness(t)
		h.runner.Config.Agents = Agents{Runner: Claude, Model: "opus", Fallback: []string{"alt"},
			Roles: map[string]Role{"developer": {RestampModel: "haiku"}}}
		h.runner.Config.Profiles = map[string]Agents{"alt": {Runner: Codex, Model: c.next}}
		h.fake("claude", fake{Exit: 1, Stdout: `{"type":"result","result":"API Error: 429 {}","usage":{"input_tokens":5,"output_tokens":0}}`})
		req := h.request()
		req.Restamp = c.restamp
		result := h.run(req)
		first := "opus"
		if c.restamp {
			first = "haiku"
		}
		if len(result.Attempts) != 2 || result.Attempts[0].Model != first || result.Attempts[1].Model != c.want {
			t.Errorf("%s: attempts %+v, want %s then %q", c.name, result.Attempts, first, c.want)
			continue
		}
		if model, set := lookupEnv(h.calls("codex")[0].Env, "TALOS_MODEL"); model != c.want || set != (c.want != "") {
			t.Errorf("%s: the profile entry ran with TALOS_MODEL=%q (set %v), want %q", c.name, model, set, c.want)
		}
	}
}

// test-runner-usage.sh section 3 (#420): usage capture is opt-out. With
// agents.capture_usage false claude gets no --output-format json, its stdout
// is passed through as it is and the attempt's tokens stay unknown, never 0;
// --output-format given in runner_args is not added a second time.
func TestRetiredJ_ClaudeUsageCaptureIsOptOut(t *testing.T) {
	const raw = `{"type":"result","result":"Done.","usage":{"input_tokens":1,"output_tokens":2}}`
	off := false
	h := newHarness(t)
	h.runner.Config.Agents = Agents{CaptureUsage: &off}
	h.fake("claude", fake{Stdout: raw})
	result := h.run(h.request())
	if args := h.calls("claude")[0].Args; slices.Contains(args, "--output-format") || slices.Contains(args, "json") {
		t.Errorf("capture_usage false still asked for JSON: %q", args)
	}
	equal(t, "stdout passed through", h.out.String(), raw)
	if len(result.Attempts) != 1 || result.Attempts[0].Usage.Tokens != nil {
		t.Errorf("capture_usage false recorded tokens: %+v", result.Attempts)
	}

	h = newHarness(t)
	h.runner.Config.Agents = Agents{RunnerArgs: []string{"--output-format", "stream-json"}}
	h.fake("claude", fake{Stdout: raw})
	h.run(h.request())
	args := h.calls("claude")[0].Args
	if n := slices.Index(args, "--output-format"); n < 0 || slices.Contains(args[n+1:], "--output-format") || slices.Contains(args, "json") {
		t.Errorf("runner_args --output-format: the capture flag was added again: %q", args)
	}
}

// test-runner-conformance.sh (#362): antigravity takes the whole prompt (role
// body and task) as one argument, so a prompt of exactly 131071 bytes, with a
// multibyte character and trailing newlines, is passed whole; one byte more,
// or an embedded NUL, never invokes agy. When the primary fails, such a prompt
// skips an antigravity fallback for the next runner (reason=prompt-too-large),
// which gets the same prompt, NUL and all, on stdin.
func TestRetiredJ_AntigravityArgumentLimitAndFallback(t *testing.T) {
	const body = "You develop.\n---\nKeep this rule.\n\n---\n\n"
	task := func(extra int) string {
		tail := "é\n\n"
		return strings.Repeat("x", maxArgument-len(body)-len(tail)+extra) + tail
	}
	h := newHarness(t)
	h.runner.Config.Agents = Agents{Runner: Antigravity}
	req := h.request()
	req.Task = task(0)
	if result := h.run(req); result.ExitCode != 0 {
		t.Fatalf("an exact-fit prompt: exit %d\n%s", result.ExitCode, h.err.String())
	}
	calls := h.calls("agy")
	if len(calls) != 1 || len(calls[0].Args) == 0 || calls[0].Args[len(calls[0].Args)-1] != body+req.Task {
		t.Fatalf("agy did not get the %d-byte prompt whole as its last argument (%d calls)", maxArgument, len(calls))
	}
	for name, text := range map[string]string{"one byte over": task(1), "embedded NUL": "a\x00b"} {
		h := newHarness(t)
		h.runner.Config.Agents = Agents{Runner: Antigravity}
		req := h.request()
		req.Task = text
		if result := h.run(req); result.ExitCode == 0 || len(h.calls("agy")) != 0 {
			t.Errorf("%s: exit %d with %d agy calls, want a refusal before agy", name, result.ExitCode, len(h.calls("agy")))
		}
	}

	// A provider failure must not strand the prompt at an argv-only fallback.
	h = newHarness(t)
	h.runner.Config.Agents = Agents{Runner: Codex, RunnerCmd: "custom-agent", Fallback: []string{"antigravity", "custom"}}
	h.fake("codex", fake{Exit: 75})
	req = h.request()
	req.Task = task(1) + "\x00tail\r\n\n"
	if result := h.run(req); result.ExitCode != 0 {
		t.Fatalf("the fallback after an oversize prompt: exit %d\n%s", result.ExitCode, h.err.String())
	}
	if len(h.calls("agy")) != 0 {
		t.Error("the argv-only runner was invoked with a prompt it cannot carry")
	}
	if custom := h.calls("custom-agent"); len(custom) != 1 || custom[0].Prompt != body+req.Task {
		t.Errorf("custom did not get the whole prompt on stdin (%d calls)", len(custom))
	}
	h.logged("talos:failover role=developer from=antigravity to=custom reason=prompt-too-large")
}

// test-stage-timeout.sh limits (#540): with no key the developer gets six
// hours and every other role two; a profile's zero disables the default timer
// and that profile's own role value still overrides the zero.
func TestRetiredJ_StageTimeoutDefaultsAndProfileOverrides(t *testing.T) {
	const plain = `{"agents":{"runner":"custom","runner_cmd":"agent"}}`
	const profile = `{"agents":{"profile":"local","profiles":{"local":{"runner":"custom","runner_cmd":"agent","stage_timeout_s":0,"roles":{"qa":{"stage_timeout_s":90}}}}}}`
	for _, c := range []struct {
		name, config, role string
		want               time.Duration
	}{
		{"developer default", plain, "developer", 6 * time.Hour},
		{"QA default", plain, "qa", 2 * time.Hour},
		{"profile zero", profile, "developer", 0},
		{"profile role over profile zero", profile, "qa", 90 * time.Second},
	} {
		cfg, err := ResolveConfig(connectionConfig(t, "", c.config))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		conn, err := cfg.Primary(c.role, false)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if conn.Timeout != c.want {
			t.Errorf("%s: timeout %s, want %s", c.name, conn.Timeout, c.want)
		}
	}
}

// test-stage-timeout.sh (#540): a stage whose checkout record cannot be made
// (the runs directory is a file) fails with reason=stage-unrecorded and its
// runner never starts, so no unclaimed stage can write in a checkout.
func TestRetiredJ_UnrecordedStageNeverStarts(t *testing.T) {
	h := newHarness(t)
	if err := os.MkdirAll(filepath.Join(h.dir, ".git", "talos"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.dir, ".git", "talos", "runs"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.fake("claude", fake{Stdout: "done\n"})
	result := h.run(h.request())
	if result.ExitCode != 1 || len(h.calls("claude")) != 0 {
		t.Errorf("exit %d after %d runner calls, want exit 1 with the runner never started", result.ExitCode, len(h.calls("claude")))
	}
	h.logged("reason=stage-unrecorded role=developer")
}

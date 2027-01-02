package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Every runner in these tests is this test binary under another name. TestMain
// plays the part of the name it was started with, so no real agent, provider or
// remote repository is ever reached.

var fakeNames = []string{"claude", "codex", "gemini", "pi", "agy", "custom-agent", "holder"}

// fake says what a runner does once it has read its prompt.
type fake struct {
	Stdout, Stderr string
	Exit           int
	Journal        string // a verb for $TALOS_WRITE_LOG
	DropJournal    bool
	Usage          string // written to $TALOS_USAGE_FILE
	Append         string // a file to change
	Git            [][]string
	Hold           string // a file that a child process keeps locked
	IgnoreTerm     bool
	SleepMS        int
}

type call struct {
	Name   string
	Args   []string
	Prompt string
	Env    []string
}

func TestMain(m *testing.M) {
	name := filepath.Base(os.Args[0])
	if dir := os.Getenv("FAKE_DIR"); dir != "" && slices.Contains(fakeNames, name) {
		os.Exit(playFake(dir, name))
	}
	os.Exit(m.Run())
}

func playFake(dir, name string) int {
	if name == "holder" {
		if len(os.Args) > 2 {
			signal.Ignore(syscall.SIGTERM)
		}
		file, err := openLocked(os.Args[1], true)
		if err != nil {
			return 1
		}
		if err := os.WriteFile(os.Args[1]+".ready", nil, 0o600); err != nil {
			return 1
		}
		time.Sleep(time.Minute)
		runtime.KeepAlive(file)
		return 0
	}
	key := name
	if name == "claude" && os.Getenv("ANTHROPIC_API_KEY") != "" {
		key = "claude-with-key"
	}
	f := fake{Stdout: name + "-ok\n"}
	if data, err := os.ReadFile(filepath.Join(dir, key+".json")); err == nil {
		f = fake{}
		if json.Unmarshal(data, &f) != nil {
			return 99
		}
	}
	prompt, _ := io.ReadAll(os.Stdin)
	line, _ := json.Marshal(call{Name: name, Args: os.Args[1:], Prompt: string(prompt), Env: os.Environ()})
	appendTo(filepath.Join(dir, "calls"), string(line)+"\n")
	if f.Journal != "" {
		appendTo(os.Getenv("TALOS_WRITE_LOG"), f.Journal+"\n")
	}
	if f.DropJournal {
		_ = os.Remove(os.Getenv("TALOS_WRITE_LOG"))
	}
	if f.Usage != "" {
		appendTo(os.Getenv("TALOS_USAGE_FILE"), f.Usage)
	}
	if f.Append != "" {
		appendTo(f.Append, "changed\n")
	}
	for _, args := range f.Git {
		if exec.Command("git", args...).Run() != nil {
			return 98
		}
	}
	if f.IgnoreTerm {
		signal.Ignore(syscall.SIGTERM)
	}
	if f.Hold != "" {
		args := []string{f.Hold}
		if f.IgnoreTerm {
			args = append(args, "ignore-term")
		}
		if exec.Command("holder", args...).Start() != nil {
			return 97
		}
	}
	fmt.Fprint(os.Stdout, f.Stdout)
	fmt.Fprint(os.Stderr, f.Stderr)
	time.Sleep(time.Duration(f.SleepMS) * time.Millisecond)
	return f.Exit
}

func appendTo(path, text string) {
	if file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_, _ = file.WriteString(text)
		_ = file.Close()
	}
}

// harness is a checkout with the fake runners first on PATH.
type harness struct {
	t      *testing.T
	dir    string
	fakes  string
	env    []string
	runner Runner
	events []Event
	out    bytes.Buffer
	err    bytes.Buffer
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, dir: filepath.Join(root, "repo"), fakes: filepath.Join(root, "fakes")}
	bin := filepath.Join(root, "bin")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{h.fakes, bin, filepath.Join(h.dir, ".claude", "agents")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range fakeNames {
		if err := os.Symlink(self, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	h.env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + root, "FAKE_DIR=" + h.fakes,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid"}
	h.write(".claude/agents/developer.md", "---\nname: developer\nmodel: ignored\n---\nYou develop.\n---\nKeep this rule.\n")
	h.git("init", "-q")
	h.git("commit", "-q", "--allow-empty", "-m", "base")
	h.runner.Observe = func(event Event) { h.events = append(h.events, event) }
	h.runner.Providers.Dir = filepath.Join(root, "admission")
	return h
}

func (h *harness) write(name, text string) string {
	h.t.Helper()
	path := filepath.Join(h.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		h.t.Fatal(err)
	}
	return path
}

func (h *harness) git(args ...string) {
	h.t.Helper()
	c := exec.Command("git", args...)
	c.Dir, c.Env = h.dir, h.env
	if out, err := c.CombinedOutput(); err != nil {
		h.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (h *harness) fake(name string, f fake) {
	h.t.Helper()
	data, err := json.Marshal(f)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.fakes, name+".json"), data, 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) request() Request {
	return Request{Role: "developer", Task: "the task", Issue: 7, Dir: h.dir, Env: h.env, Stdout: &h.out, Stderr: &h.err}
}

func (h *harness) run(req Request) Result {
	h.t.Helper()
	result, err := h.runner.Run(context.Background(), req)
	if err != nil {
		h.t.Fatalf("Run: %v\n%s", err, h.err.String())
	}
	return result
}

func (h *harness) calls(name string) []call {
	h.t.Helper()
	data, _ := os.ReadFile(filepath.Join(h.fakes, "calls"))
	var calls []call
	for _, line := range lines(string(data)) {
		var c call
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			h.t.Fatal(err)
		}
		if c.Name == name {
			calls = append(calls, c)
		}
	}
	return calls
}

func (h *harness) marks() string {
	data, _ := os.ReadFile(filepath.Join(h.dir, ".talos", "providers.json"))
	return string(data)
}

func (h *harness) logged(text string) {
	h.t.Helper()
	if !strings.Contains(h.err.String(), text) {
		h.t.Errorf("stderr lacks %q:\n%s", text, h.err.String())
	}
}

func equal[T comparable](t *testing.T, what string, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("%s: got %v, want %v", what, got, want)
	}
}

func figure(n *int64) string {
	if n == nil {
		return "unknown"
	}
	return strconv.FormatInt(*n, 10)
}

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); !done(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting: %s", what)
		}
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// released reports whether the process that held the lock on path is gone.
func released(path string) bool {
	file, err := openLocked(path, false)
	unlock(file)
	return err == nil && file != nil
}

func TestTemplate(t *testing.T) {
	env := []string{"HOME=/home/x", "TALOS_MODEL=a b;c", "EMPTY="}
	good := []struct {
		text, prompt string
		argv         []string
		settings     []string
	}{
		{text: `agent --model $TALOS_MODEL`, argv: []string{"agent", "--model", "a b;c"}},
		{text: `exec agent "--m=${TALOS_MODEL}" '$HOME' a\ b`, argv: []string{"agent", "--m=a b;c", "$HOME", "a b"}},
		{text: `A=1 B="$TALOS_MODEL" agent`, argv: []string{"agent"}, settings: []string{"A=1", "B=a b;c"}},
		{text: `~/bin/agent "$EMPTY" $EMPTY ${NONE:-low} ${EMPTY-kept}`, argv: []string{"/home/x/bin/agent", "", "low"}},
		{text: `agent --message "$(cat)"`, prompt: "do\n`this`\n\n", argv: []string{"agent", "--message", "do\n`this`"}},
		{text: `sh -c 'echo "$1" | wc' _ "$TALOS_MODEL"`, argv: []string{"sh", "-c", `echo "$1" | wc`, "_", "a b;c"}},
		{text: `sh ~/run.sh $TALOS_MODEL`, argv: []string{"sh", "/home/x/run.sh", "a b;c"}},
	}
	for _, test := range good {
		template, err := ParseTemplate(test.text)
		if err != nil {
			t.Errorf("%s: %v", test.text, err)
			continue
		}
		argv, settings, err := template.Expand(env, test.prompt)
		if err != nil || !slices.Equal(argv, test.argv) || !slices.Equal(settings, test.settings) {
			t.Errorf("%s: got %q %q %v", test.text, argv, settings, err)
		}
		equal(t, test.text+" uses the prompt", template.UsesPrompt(), test.prompt != "")
	}
	for _, text := range []string{`a | b`, `a; b`, `a && b`, `a > f`, `a < f`, "a `b`", `a $(b)`, `a "$(b)"`, `a *.go`,
		"a\nb", `if true`, `cd x`, `exit 75`, `a $1`, `a ${X#y}`, `a # b`, `~user/a`} {
		if _, err := ParseTemplate(text); !errors.Is(err, ErrShellSyntax) {
			t.Errorf("%s: got %v, want ErrShellSyntax", text, err)
		}
	}
	for _, text := range []string{``, `A=1`, `a "b`, `a 'b`} {
		if _, err := ParseTemplate(text); err == nil {
			t.Errorf("%q was accepted", text)
		}
	}
	// A value must never become part of a script.
	template, err := ParseTemplate(`bash -lc "agent $TALOS_MODEL"`)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := template.Expand(env, ""); !errors.Is(err, ErrShellSyntax) {
		t.Errorf("a value reached a shell script: %v", err)
	}
	template, err = ParseTemplate(`agent $(cat)`)
	if err != nil {
		t.Fatal(err)
	}
	for _, prompt := range []string{"a\x00b", strings.Repeat("x", maxArgument+1)} {
		if _, _, err := template.Expand(env, prompt); err == nil {
			t.Error("a prompt that no argument can hold was accepted")
		}
	}
}

func TestEveryRunnerGetsThePrompt(t *testing.T) {
	const prompt = "Context line\nYou develop.\n---\nKeep this rule.\n\n---\n\nthe task\r\n\n"
	tests := []struct {
		id      ID
		program string
		command string
		args    []string
	}{
		{Codex, "codex", "", []string{"exec", "--flag", "-"}},
		{Gemini, "gemini", "", []string{"--flag"}},
		{Pi, "pi", "", []string{"-p", "--flag"}},
		{Antigravity, "agy", "", []string{"--flag", "-p", prompt}},
		{Custom, "custom-agent", `custom-agent "$TALOS_ROLE" "$TALOS_MODEL"`, []string{"developer", "m 1"}},
	}
	for _, test := range tests {
		t.Run(string(test.id), func(t *testing.T) {
			h := newHarness(t)
			h.runner.Config.Agents = Agents{Runner: test.id, RunnerCmd: test.command, RunnerArgs: []string{"--flag"},
				Model: "m 1", Effort: "low", ContextWindow: 9000}
			req := h.request()
			req.Task, req.Context = "the task\r\n\n", []string{"Context line\n"}
			result := h.run(req)
			equal(t, "exit", result.ExitCode, 0)
			equal(t, "stdout", h.out.String(), test.program+"-ok\n")
			calls := h.calls(test.program)
			if len(calls) != 1 {
				t.Fatalf("got %d calls", len(calls))
			}
			if !slices.Equal(calls[0].Args, test.args) {
				t.Errorf("args: got %q, want %q", calls[0].Args, test.args)
			}
			want := prompt
			if test.id == Antigravity {
				want = ""
			}
			equal(t, "stdin", calls[0].Prompt, want)
			env := calls[0].Env
			equal(t, "TALOS_ISSUE_NUMBER", getenv(env, "TALOS_ISSUE_NUMBER"), "7")
			equal(t, "TALOS_WORKTREE_PATH", getenv(env, "TALOS_WORKTREE_PATH"), h.dir)
			equal(t, "TALOS_EFFORT", getenv(env, "TALOS_EFFORT"), "low")
			if test.id == Custom {
				equal(t, "TALOS_CONTEXT_WINDOW", getenv(env, "TALOS_CONTEXT_WINDOW"), "9000")
				if exists(getenv(env, "TALOS_USAGE_FILE")) {
					t.Error("the usage file outlived the attempt")
				}
			}
			h.logged("talos:runner role=developer runner=" + string(test.id) + " timeout_s=21600")
			h.logged("talos:usage runner=" + string(test.id) + " tokens=null input=null output=null cache_write=null cache_read=null")
			left, _ := filepath.Glob(filepath.Join(h.dir, ".git", "talos", "runs", "*.stage.*"))
			equal(t, "stage records left", len(left), 0)
		})
	}
}

func TestClaudeCommandLine(t *testing.T) {
	h := newHarness(t)
	install := filepath.Join(filepath.Dir(h.dir), "install")
	for _, name := range []string{"scripts/pipeline-vcs.sh", "scripts/other.sh", "templates/mcp/playwright.json"} {
		path := filepath.Join(install, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	config := h.write("talos.pipeline.json", "{}\n")
	h.runner.Install, h.runner.Browser = install, true
	h.runner.Verify = []string{"go test ./...", "a | b"}
	h.runner.Config.Agents = Agents{Model: "opus", Effort: "high", RestampModel: "haiku", ContextWindow: 5000,
		ClaudeAllowedTools: []string{"Bash(make:*)", "--evil", "Bad(a,b)"}, ClaudePermissionMode: "acceptEdits"}
	h.fake("claude", fake{Stdout: `{"type":"result","result":"Done.","usage":{"input_tokens":1,"output_tokens":2}}`})
	req := h.request()
	req.GuardFiles, req.Restamp = []string{config}, true
	req.NativeProgram, req.ProfileText = filepath.Join(install, "bin", "talos"), []byte("Develop the change.")
	result := h.run(req)

	equal(t, "stdout", h.out.String(), "Done.\n")
	got := h.calls("claude")[0]
	start := []string{"-p", "--setting-sources", "project", "--model", "haiku", "--effort", "high", "--output-format", "json",
		"--mcp-config", filepath.Join(install, "templates", "mcp", "playwright.json"), "--permission-mode", "acceptEdits",
		"--add-dir", filepath.Join(install, "templates"), "--allowedTools", "Read", "Glob", "Grep"}
	if len(got.Args) < len(start) || !slices.Equal(got.Args[:len(start)], start) {
		t.Errorf("args: got %q", got.Args)
	}
	equal(t, "last argument", got.Args[len(got.Args)-1], "--")
	for _, rule := range []string{"Bash(" + req.NativeProgram + " vcs:*)", "Bash(git:*)", "Edit", "Bash(go test ./...:*)",
		"Bash(make:*)", "mcp__playwright", "--disallowedTools", "Edit(/" + config + ")", "Write(/" + install + "/templates/**)"} {
		if !slices.Contains(got.Args, rule) {
			t.Errorf("args lack %q", rule)
		}
	}
	for _, rule := range []string{"--evil", "Bad(a,b)", "Bash(a | b:*)", "Bash(bash scripts/other.sh:*)", "Bash(bash scripts/pipeline-vcs.sh:*)", "Bash(" + req.NativeProgram + ":*)"} {
		if slices.Contains(got.Args, rule) {
			t.Errorf("args hold %q", rule)
		}
	}
	equal(t, "cache variable", getenv(got.Env, "CLAUDE_CODE_PROMPT_CACHE_TTL"), "1h")
	equal(t, "window variable", getenv(got.Env, "CLAUDE_CODE_AUTO_COMPACT_WINDOW"), "5000")
	attempt := result.Attempts[0]
	equal(t, "model", attempt.Model, "haiku")
	equal(t, "effort", attempt.Effort, "high")
	equal(t, "tokens", figure(attempt.Usage.Tokens), "3")
	equal(t, "cache reads", figure(attempt.Usage.CacheReadTokens), "unknown")

	// The runner's own arguments win.
	h.runner.Config.Agents.RunnerArgs = []string{"--model=mine", "--effort", "low", "--dangerously-skip-permissions", "--output-format=text"}
	h.runner.Browser = false
	h.run(h.request())
	if args := h.calls("claude")[1].Args; !slices.Equal(args, []string{"-p", "--setting-sources", "project", "--model=mine",
		"--effort", "low", "--dangerously-skip-permissions", "--output-format=text", "--"}) {
		t.Errorf("args: got %q", args)
	}
}

func TestConnections(t *testing.T) {
	zero, minute := 0, 60
	config := Config{
		Agents: Agents{Runner: Claude, Model: "base", Effort: "low", RunnerArgs: []string{"--base"}, RunnerCmd: "base-cmd",
			StageTimeoutS: &minute, RestampModel: "restamp", Fallback: []string{"claude", "active", "codex", "local", "custom", "nope"},
			Roles: map[string]Role{
				"qa":       {Model: "qa-model", Fallback: []string{"pi"}, StageTimeoutS: &zero},
				"reviewer": {Profile: "local"},
			}},
		Profile: "active",
		Profiles: map[string]Agents{
			"active": {},
			"local": {Runner: Custom, RunnerCmd: "local-cmd", Model: "qwen", ContextWindow: 32000, ClaudeAPICredits: true,
				Roles: map[string]Role{"reviewer": {Model: "qwen-review"}}},
			"broken": {Unusable: "mode-native-unsupported-by-codex"},
		},
	}
	developer, err := config.Primary("developer", false)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "account", developer.Account(), "profile:active:claude")
	equal(t, "model", developer.Model, "base")
	equal(t, "timeout", developer.Timeout, time.Minute)
	chain, notes := config.Fallbacks("developer", developer)
	equal(t, "dropped entries", len(notes), 2)
	if len(chain) != 4 {
		t.Fatalf("got a chain of %d", len(chain))
	}
	equal(t, "bare account", chain[0].Account(), "bare:codex")
	equal(t, "bare model", chain[0].Model, "")
	equal(t, "bare arguments", len(chain[0].Args), 0)
	equal(t, "profile account", chain[1].Account(), "profile:local:custom")
	equal(t, "profile model", chain[1].Model, "qwen")
	equal(t, "profile timeout", chain[1].Timeout, 6*time.Hour)
	equal(t, "custom command", chain[2].Command, "base-cmd")
	equal(t, "unknown entry", chain[3].Skip, "unknown-runner")

	qa, err := config.Primary("qa", true)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "re-stamp model", qa.Model, "restamp")
	equal(t, "zero is no timeout", qa.Timeout, 0)
	chain, _ = config.Fallbacks("qa", qa)
	equal(t, "the role's chain wins", chain[0].Runner, Pi)

	borrowed, err := config.Primary("reviewer", false)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "borrowed account", borrowed.Account(), "profile:local:custom")
	equal(t, "borrowed model", borrowed.Model, "qwen-review")
	equal(t, "borrowed arguments", len(borrowed.Args), 0)
	equal(t, "own timeout", borrowed.Timeout, time.Minute)

	config.Agents.Roles["reviewer"] = Role{Profile: "broken"}
	var refused *Error
	if _, err = config.Primary("reviewer", false); !errors.As(err, &refused) || refused.Code != ExitIneligible {
		t.Errorf("an unusable borrowed profile: got %v", err)
	}
}

func TestRoleProfile(t *testing.T) {
	h := newHarness(t)
	install := filepath.Join(filepath.Dir(h.dir), "install")
	find := func(role string) string {
		path, err := FindRoleProfile(h.dir, install, role)
		if err != nil {
			return err.Error()
		}
		return path
	}
	equal(t, "checkout first", find("developer"), filepath.Join(h.dir, ".claude", "agents", "developer.md"))
	neutral := h.write(".agents/talos/agents/qa.md", "qa")
	equal(t, "neutral override", find("qa"), neutral)
	if err := os.MkdirAll(filepath.Join(install, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	security := filepath.Join(install, "agents", "security.md")
	if err := os.WriteFile(security, []byte("security"), 0o644); err != nil {
		t.Fatal(err)
	}
	equal(t, "threat falls back", find("threat"), security)
	if err := os.Symlink(security, filepath.Join(h.dir, ".agents", "talos", "agents", "docs.md")); err != nil {
		t.Fatal(err)
	}
	if got := find("docs"); !strings.Contains(got, "not-found") {
		t.Errorf("a neutral profile was read through a link: %s", got)
	}
	if got := find("../qa"); !strings.Contains(got, "invalid-role") {
		t.Errorf("a path was taken for a role: %s", got)
	}
	req := h.request()
	req.RoleProfile = filepath.Join(h.dir, ".agents", "talos", "agents", "docs.md")
	if result, err := h.runner.Run(context.Background(), req); err == nil || result.ExitCode != 1 {
		t.Errorf("a pinned profile that is a link: got %d %v", result.ExitCode, err)
	}
}

func TestClaudeUsage(t *testing.T) {
	tests := []struct {
		name, raw, message, model             string
		tokens, input, output, written, reads string
	}{
		{"one model", `{"type":"result","result":"ok","modelUsage":{"m-1":{"inputTokens":12,"outputTokens":210,"cacheReadInputTokens":14000,"cacheCreationInputTokens":2500}}}`,
			"ok", "m-1", "2722", "12", "210", "2500", "14000"},
		{"the busiest of two", `{"result":"ok","modelUsage":{"small":{"inputTokens":40,"outputTokens":100,"cacheCreationInputTokens":300},"big":{"inputTokens":12,"outputTokens":210,"cacheCreationInputTokens":2500,"cacheReadInputTokens":1}}}`,
			"ok", "big", "3162", "52", "310", "2800", "unknown"},
		{"a tie goes to the first", `{"result":"ok","modelUsage":{"z":{"inputTokens":1,"outputTokens":1},"a":{"inputTokens":1,"outputTokens":1}}}`,
			"ok", "z", "4", "2", "2", "unknown", "unknown"},
		{"top level only", `{"result":"ok","usage":{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0}}`,
			"ok", "", "0", "0", "0", "unknown", "0"},
		{"no usage", `{"result":"ok"}`, "ok", "", "unknown", "unknown", "unknown", "unknown", "unknown"},
		{"a float is unknown", `{"result":"ok","usage":{"input_tokens":1.0,"output_tokens":2}}`,
			"ok", "", "unknown", "unknown", "2", "unknown", "unknown"},
		{"the last result of a list", `[{"type":"system"},{"type":"result","result":"a"},{"type":"result","result":"b"}]`,
			"b", "", "unknown", "unknown", "unknown", "unknown", "unknown"},
	}
	for _, test := range tests {
		message, usage, ok := ParseClaudeResult([]byte(test.raw))
		if !ok {
			t.Errorf("%s: not read", test.name)
			continue
		}
		equal(t, test.name+": message", message, test.message)
		equal(t, test.name+": model", usage.Model, test.model)
		equal(t, test.name+": tokens", figure(usage.Tokens), test.tokens)
		equal(t, test.name+": input", figure(usage.InputTokens), test.input)
		equal(t, test.name+": output", figure(usage.OutputTokens), test.output)
		equal(t, test.name+": cache write", figure(usage.CacheWriteTokens), test.written)
		equal(t, test.name+": cache read", figure(usage.CacheReadTokens), test.reads)
	}
	for _, raw := range []string{``, `plain text`, `{"result":"ok"`, `{"result":"ok"} trailing`, `{"result":3}`, `[]`, "{\"result\":\"\xff\"}"} {
		if _, _, ok := ParseClaudeResult([]byte(raw)); ok {
			t.Errorf("%q was read as a result", raw)
		}
	}
}

func TestUsageFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	for text, want := range map[string]string{
		`{"tokens": 1234, "tool_uses": 7, "model": "qwen2.5-coder"}`: "1234 7 qwen2.5-coder",
		`{"tokens": 0}`:                   "0 unknown ",
		`{}`:                              "unknown unknown ",
		``:                                "unknown unknown ",
		`{"tokens": 87, "tokens": 0}`:     "unknown unknown ",
		`{"tokens": 5} {`:                 "unknown unknown ",
		`{"tokens": -5}`:                  "unknown unknown ",
		`{"tokens": true}`:                "unknown unknown ",
		`{"tokens": "12"}`:                "unknown unknown ",
		`{"tokens": 1000000000000000}`:    "unknown unknown ",
		`{"tokens": 999999999999999}`:     "999999999999999 unknown ",
		`{"tokens": 9, "model": "a b;c"}`: "9 unknown ",
		`{"tokens": 9, "tool_uses": -1}`:  "9 unknown ",
		`{"tokens": 1}` + strings.Repeat(" ", sidecarSize): "unknown unknown ",
	} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		usage := ParseUsageFile(path)
		equal(t, clip(text, 60), figure(usage.Tokens)+" "+figure(usage.ToolUses)+" "+usage.Model, want)
	}
	link := path + ".link"
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if usage := ParseUsageFile(link); usage.Tokens != nil {
		t.Error("a usage file was read through a link")
	}
}

func TestClassify(t *testing.T) {
	const spend = "You've hit your monthly spend limit · raise it at claude.ai/settings"
	tests := []struct {
		runner ID
		code   int
		text   string
		want   string
	}{
		{Claude, 0, "API Error: 429", "ok "},
		{Codex, 75, "", "provider exit75"},
		{Codex, 1, "API Error: 429", "task "},
		{Claude, 1, "API Error: 429 {}", "provider 429"},
		{Claude, 1, "API Error: 529 {}", "provider overloaded"},
		{Claude, 1, "API Error: 401 authentication_error", "provider auth"},
		{Claude, 1, "API Error: Connection error. (getaddrinfo ENOTFOUND x)", "provider network"},
		{Claude, 1, "Credit balance is too low", "provider quota"},
		{Claude, 1, spend, "provider quota"},
		{Claude, 1, strings.Replace(spend, "'", "’", 1), "provider quota"},
		{Claude, 1, "Opus 4.5 limit reached", "provider quota"},
		{Claude, 1, "Retry limit reached", "task "},
		{Claude, 1, "You've hit your limit of 3 retries, so I stopped.", "task "},
		{Claude, 1, "I told the user: " + spend, "task "},
		{Claude, 1, "  API Error: 429 in prose", "task "},
		{Claude, 1, "API Error: 429\n" + strings.Repeat("line\n", 25), "task "},
		{Claude, 1, `{"type":"result","errors":["` + spend + `"]}`, "provider quota"},
		{Claude, 1, "a\xffb\n" + spend, "provider quota"},
		{Claude, 124, "API Error: 429\npipeline-agent: reason=stage-timeout role=qa after_s=1\n", "task timeout"},
		{Claude, 1, "API Error: 429\npipeline-agent: reason=stage-timeout role=qa after_s=1\n", "provider 429"},
	}
	for _, test := range tests {
		class, detail := Classify(test.runner, test.code, "", test.text)
		equal(t, fmt.Sprintf("%s %d %q", test.runner, test.code, clip(test.text, 60)), string(class)+" "+detail, test.want)
	}
}

func TestReadQuotaReset(t *testing.T) {
	now := time.Date(2026, time.December, 26, 12, 0, 0, 0, time.UTC)
	for text, want := range map[string]QuotaReset{
		"You've hit your limit · resets 3pm":                             {Seconds: 3 * 3600, Read: true},
		"You've hit your limit · resets 3:30 pm":                         {Seconds: 3*3600 + 1800, Read: true},
		"You've hit your limit · resets 9am":                             {Seconds: 21 * 3600, Read: true},
		"You've hit your limit · resets 11am":                            {Seconds: 900}, // late, by an hour
		"You've hit your weekly limit · resets Dec 28 at 12am":           {Seconds: 36 * 3600, Read: true},
		"You've hit your weekly limit · resets Jan 2 at 12pm":            {Seconds: 7 * 86400, Read: true},
		"You've hit your weekly limit · resets Feb 28 at 12pm":           {Seconds: 900}, // too far ahead
		"You've hit your limit · resets 3pm (Nowhere/Nothing)":           {Seconds: 900},
		"You've hit your Opus limit · resets 3pm":                        {Seconds: 3 * 3600, Read: true, Model: "opus"},
		"Sonnet 4.5 limit reached":                                       {Seconds: 900, Model: "sonnet"},
		"You've hit your limit":                                          {Seconds: 900},
		`{"type":"result","result":"You've hit your limit\nresets 1pm"}`: {Seconds: 3600, Read: true},
	} {
		equal(t, text, ReadQuotaReset(now, "", text), want)
	}
}

func TestFailover(t *testing.T) {
	h := newHarness(t)
	h.runner.Config.Agents = Agents{Runner: Claude, Model: "opus", RunnerArgs: []string{"--primary-only"},
		Fallback: []string{"custom", "codex", "gemini"}}
	var saved []Checkpoint
	h.runner.Checkpoint = func(_ context.Context, ask Checkpoint) error {
		saved = append(saved, ask)
		return nil
	}
	h.fake("claude", fake{Exit: 1, Stderr: "claude died\n",
		Stdout: `{"type":"result","result":"API Error: 429 {}","usage":{"input_tokens":5,"output_tokens":0}}`})
	result := h.run(h.request())

	equal(t, "exit", result.ExitCode, 0)
	equal(t, "stdout is the last attempt's", h.out.String(), "codex-ok\n")
	equal(t, "attempts", len(result.Attempts), 2)
	equal(t, "failed attempt's tokens", figure(result.Attempts[0].Usage.Tokens), "5")
	equal(t, "failed attempt's class", string(result.Attempts[0].Class)+":"+result.Attempts[0].Detail, "provider:429")
	equal(t, "last attempt", result.Attempts[1].Index, 2)
	equal(t, "gemini calls", len(h.calls("gemini")), 0)
	equal(t, "same prompt", h.calls("codex")[0].Prompt, h.calls("claude")[0].Prompt)
	if slices.Contains(h.calls("codex")[0].Args, "--primary-only") {
		t.Error("the primary's arguments reached a fallback")
	}
	if _, set := lookupEnv(h.calls("codex")[0].Env, "TALOS_MODEL"); set {
		t.Error("the primary's model reached a fallback")
	}
	h.logged("claude died")
	h.logged("talos:failover role=developer from=claude to=custom reason=provider:429")
	h.logged("talos:failover role=developer from=custom to=codex reason=unavailable")
	equal(t, "checkpoints", len(saved), 1)
	equal(t, "checkpoint issue", saved[0].Issue, 7)
	if !strings.Contains(h.marks(), `"claude"`) || !strings.Contains(h.marks(), `"scope": "bare"`) {
		t.Errorf("claude is not marked down: %s", h.marks())
	}
	var kinds []string
	for _, event := range h.events {
		kinds = append(kinds, string(event.Kind))
	}
	equal(t, "events", strings.Join(kinds, " "), "launch attempt failover failover launch attempt")

	// The mark holds the next stage off that connection.
	h.err.Reset()
	h.run(h.request())
	equal(t, "claude calls", len(h.calls("claude")), 1)
	h.logged("from=claude to=codex reason=down-cached")
}

func TestExhaustedChain(t *testing.T) {
	h := newHarness(t)
	h.runner.Config.Agents = Agents{Fallback: []string{"codex"}}
	h.fake("claude", fake{Exit: 75})
	h.fake("codex", fake{Exit: 75, Stdout: "partial"})
	equal(t, "exit", h.run(h.request()).ExitCode, ExitUnavailable)
	equal(t, "stdout", h.out.String(), "")
	h.logged("provider chain exhausted role=developer chain=claude,codex reasons=claude:provider:exit75 codex:provider:exit75")

	// A detached stage reports the failure and changes nothing.
	detached := newHarness(t)
	detached.runner.Config.Agents = h.runner.Config.Agents
	detached.fake("claude", fake{Exit: 75})
	req := detached.request()
	req.Detached = true
	equal(t, "detached exit", detached.run(req).ExitCode, ExitUnavailable)
	equal(t, "detached codex calls", len(detached.calls("codex")), 0)
}

func TestNoRetryAfterAnUncertainWrite(t *testing.T) {
	tests := []struct {
		name   string
		claude fake
		reason string
	}{
		{"a forge write", fake{Journal: "comment-issue"}, "wrote:comment-issue"},
		{"a lost journal", fake{DropJournal: true}, "write-log-unreadable"},
		{"a push", fake{Git: [][]string{{"commit", "-q", "--allow-empty", "-m", "work"},
			{"push", "-q", "origin", "HEAD:refs/heads/work"}}}, "wrote:push"},
		{"a moved ref", fake{Git: [][]string{{"update-ref", "refs/remotes/origin/other", "HEAD"}}}, "wrote:push"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			h := newHarness(t)
			origin := filepath.Join(filepath.Dir(h.dir), "origin.git")
			h.git("init", "-q", "--bare", origin)
			h.git("remote", "add", "origin", origin)
			h.runner.Config.Agents = Agents{Fallback: []string{"codex"}}
			test.claude.Exit = 75
			h.fake("claude", test.claude)
			result := h.run(h.request())
			equal(t, "exit", result.ExitCode, ExitUnavailable)
			equal(t, "class", result.Class, ClassRefused)
			equal(t, "reason", result.Refused, test.reason)
			equal(t, "codex calls", len(h.calls("codex")), 0)
			h.logged("talos:failover-refused role=developer runner=claude reason=" + test.reason)
			if !strings.Contains(h.marks(), `"claude"`) {
				t.Error("the provider is not marked down")
			}
		})
	}
	t.Run("a sibling's fetch is no write", func(t *testing.T) {
		h := newHarness(t)
		root := filepath.Dir(h.dir)
		origin, other, sibling := filepath.Join(root, "origin.git"), filepath.Join(root, "other"), filepath.Join(root, "sibling")
		h.git("init", "-q", "--bare", origin)
		h.git("remote", "add", "origin", origin)
		h.git("push", "-q", "origin", "HEAD:refs/heads/shared")
		h.git("worktree", "add", "-q", "--detach", sibling)
		h.git("clone", "-q", "--branch", "shared", origin, other)
		h.git("-C", other, "commit", "-q", "--allow-empty", "-m", "theirs")
		h.git("-C", other, "push", "-q", "origin", "HEAD:refs/heads/theirs")
		h.runner.Config.Agents = Agents{Fallback: []string{"codex"}}
		h.fake("claude", fake{Exit: 75, Git: [][]string{{"-C", sibling, "fetch", "-q", "origin"}}})
		equal(t, "exit", h.run(h.request()).ExitCode, 0)
		equal(t, "codex calls", len(h.calls("codex")), 1)
	})
	t.Run("a quota end without a fallback", func(t *testing.T) {
		h := newHarness(t)
		h.fake("claude", fake{Exit: 1, Stderr: "Credit balance is too low\n", Journal: "create-pr"})
		result := h.run(h.request())
		equal(t, "exit", result.ExitCode, ExitUnavailable)
		if result.Quota != nil {
			t.Error("a stage that wrote asks to be run again")
		}
	})
}

func TestTaskFailureNeverFailsOver(t *testing.T) {
	h := newHarness(t)
	h.runner.Config.Agents = Agents{Fallback: []string{"codex"}}
	h.fake("claude", fake{Exit: 3, Stdout: "report\n", Stderr: "I handled 429 and rate limits\n"})
	result := h.run(h.request())
	equal(t, "exit", result.ExitCode, 3)
	equal(t, "stdout", h.out.String(), "report\n")
	equal(t, "codex calls", len(h.calls("codex")), 0)
	equal(t, "marks", h.marks(), "")
	kept, _ := os.ReadFile(result.FailedOutput)
	if !strings.Contains(string(kept), "report") {
		t.Errorf("the failed output was not kept: %q", kept)
	}
}

func TestAPICredits(t *testing.T) {
	h := newHarness(t)
	h.runner.CreditsKey = "secret-key"
	h.runner.Config.Agents = Agents{ClaudeAPICredits: true}
	h.fake("claude-with-key", fake{Exit: 1, Stderr: "Credit balance is too low\n"})
	h.fake("claude", fake{Stdout: "plan\n"})
	result := h.run(h.request())
	equal(t, "exit", result.ExitCode, 0)
	equal(t, "stdout", h.out.String(), "plan\n")
	calls := h.calls("claude")
	equal(t, "calls", len(calls), 2)
	equal(t, "first key", getenv(calls[0].Env, "ANTHROPIC_API_KEY"), "secret-key")
	equal(t, "pools", result.Attempts[0].Pool+" "+result.Attempts[1].Pool, "api plan")
	h.logged("talos:failover role=developer from=claude:api to=claude:plan reason=provider:quota")
	if strings.Contains(h.err.String()+strings.Join(calls[0].Args, " "), "secret-key") {
		t.Error("the key was shown")
	}

	h.fake("claude-with-key", fake{Exit: 1, Stderr: "Credit balance is too low\n", Journal: "create-pr"})
	result = h.run(h.request())
	equal(t, "exit after a write", result.ExitCode, ExitUnavailable)
	equal(t, "calls after a write", len(h.calls("claude")), 3)
}

func TestQuotaIsAWait(t *testing.T) {
	h := newHarness(t)
	h.fake("claude", fake{Exit: 1, Stdout: "You've hit your Opus limit\n"})
	result := h.run(h.request())
	equal(t, "exit", result.ExitCode, 1)
	if result.Quota == nil {
		t.Fatal("no quota wait")
	}
	equal(t, "model", result.Quota.Model, "opus")
	h.logged("pipeline-agent: provider-quota-exhausted retry_after_s=900")
	if !strings.Contains(h.marks(), `"model:bare:claude:opus"`) {
		t.Errorf("marks: %s", h.marks())
	}

	// A driven stage does not start on it. Another model still does, and a stage
	// on the marked model that works clears the mark.
	req := h.request()
	req.Driven = true
	h.runner.Config.Agents.Model = "claude-opus-4-5"
	waiting := h.run(req)
	equal(t, "driven exit", waiting.ExitCode, ExitGaveUp)
	equal(t, "driven attempts", len(waiting.Attempts), 0)
	if waiting.Wait == nil || waiting.Wait.Reason != "provider-quota" || waiting.Wait.Model != "opus" {
		t.Errorf("wait: %+v", waiting.Wait)
	}
	h.fake("claude", fake{Stdout: "fine\n"})
	h.runner.Config.Agents.Model = "sonnet"
	equal(t, "another model", h.run(req).ExitCode, 0)
	h.runner.Config.Agents.Model = "opus"
	equal(t, "undriven", h.run(h.request()).ExitCode, 0)
	if strings.Contains(h.marks(), "opus") {
		t.Errorf("the mark was not cleared: %s", h.marks())
	}
}

func TestTimeoutEndsTheGroup(t *testing.T) {
	h := newHarness(t)
	lock := filepath.Join(filepath.Dir(h.dir), "lock")
	two := 2
	h.runner.Config.Agents = Agents{Fallback: []string{"codex"}, StageTimeoutS: &two}
	h.fake("claude", fake{Stderr: "API Error: 429 half a line", Hold: lock, IgnoreTerm: true, SleepMS: 60000})
	result := h.run(h.request())
	equal(t, "exit", result.ExitCode, ExitTimeout)
	equal(t, "class", string(result.Class)+":"+result.Detail, "task:timeout")
	equal(t, "codex calls", len(h.calls("codex")), 0)
	h.logged("\npipeline-agent: reason=stage-timeout role=developer after_s=2\n")
	eventually(t, "the runner's child is gone", func() bool { return released(lock) })
}

func TestCancelEndsTheGroup(t *testing.T) {
	h := newHarness(t)
	lock := filepath.Join(filepath.Dir(h.dir), "lock")
	h.runner.Config.Agents = Agents{Fallback: []string{"codex"}}
	h.fake("claude", fake{Hold: lock, SleepMS: 60000})
	ctx, cancel := context.WithCancelCause(context.Background())
	stop := errors.New("stop asked")
	go func() {
		for end := time.Now().Add(15 * time.Second); !exists(lock+".ready") && time.Now().Before(end); {
			time.Sleep(10 * time.Millisecond)
		}
		cancel(stop)
	}()
	result, err := h.runner.Run(ctx, h.request())
	if !errors.Is(err, stop) {
		t.Errorf("error: got %v", err)
	}
	equal(t, "exit", result.ExitCode, 143)
	equal(t, "canceled", result.Canceled, true)
	equal(t, "codex calls", len(h.calls("codex")), 0)
	eventually(t, "the runner's child is gone", func() bool { return released(lock) })
}

func TestLeftBehindProcess(t *testing.T) {
	h := newHarness(t)
	lock := filepath.Join(filepath.Dir(h.dir), "lock")
	h.runner.Config.Agents = Agents{Runner: Custom, RunnerCmd: "custom-agent", Fallback: []string{"codex"}}
	h.fake("custom-agent", fake{Exit: 75, Hold: lock})
	result := h.run(h.request())
	// The next runner must not write beside the first one's child.
	equal(t, "exit", result.ExitCode, ExitUnavailable)
	equal(t, "reason", result.Refused, "stage-writing")
	equal(t, "codex calls", len(h.calls("codex")), 0)
	records, _ := filepath.Glob(filepath.Join(h.dir, ".git", "talos", "runs", "*.stage.*"))
	if len(records) != 1 {
		t.Fatalf("stage records: %v", records)
	}
	fields := strings.Split(filepath.Base(records[0]), ".")
	group, err := strconv.Atoi(fields[2])
	if err != nil {
		t.Fatal(err)
	}
	signalGroup(group, syscall.SIGKILL)
	eventually(t, "the child is gone", func() bool { return released(lock) })
}

func TestConfigGuard(t *testing.T) {
	h := newHarness(t)
	config := h.write("talos.pipeline.json", "{}\n")
	h.runner.Config.Agents = Agents{Fallback: []string{"codex"}}
	h.fake("claude", fake{Exit: 75, Append: config})
	req := h.request()
	req.GuardFiles = []string{"talos.pipeline.json"}
	result := h.run(req)
	equal(t, "exit", result.ExitCode, ExitConfigMutated)
	equal(t, "file", result.Mutated, config)
	equal(t, "codex calls", len(h.calls("codex")), 0)

	req.GuardAllows = func(path string) bool { return path == config }
	h.fake("claude", fake{Append: config})
	equal(t, "an accepted change", h.run(req).ExitCode, 0)
}

func TestParallelJudge(t *testing.T) {
	h := newHarness(t)
	h.runner.Config.Agents.Model = "opus"
	h.fake("claude", fake{Stdout: `{"result":"PASS"}`})
	req := h.request()
	req.Role = "reviewer"
	req.RoleProfile = h.write("reviewer.md", "You review.")
	req.Parallel = &Parallel{ReadOnly: true, ResultContext: strings.Repeat("a", 40) + ":spec-" + strings.Repeat("b", 16) +
		":" + strings.Repeat("c", 64) + ":" + strings.Repeat("d", 64)}
	h.run(req)
	want := []string{"-p", "--setting-sources", "", "--model", "opus", "--output-format", "json", "--restricted", "--safe-mode",
		"--disable-slash-commands", "--strict-mcp-config", "--no-session-persistence", "--tools", "Read,Grep,Glob",
		"--allowedTools", "Read", "Grep", "Glob", "--"}
	if got := h.calls("claude")[0].Args; !slices.Equal(got, want) {
		t.Errorf("args: got %q", got)
	}
	h.runner.Config.Agents.Fallback = []string{"codex"}
	result, err := h.runner.Run(context.Background(), req)
	if err == nil || result.ExitCode != ExitIneligible || !strings.Contains(err.Error(), "detail=fallback") {
		t.Errorf("a parallel judge with a fallback: got %d %v", result.ExitCode, err)
	}
}

func TestGatewayModel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/moved":
			http.Redirect(w, r, "/v1/models", http.StatusFound)
		case r.Header.Get("Authorization") != "Bearer token":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			fmt.Fprint(w, `{"data":[{"id":"bad id"},{"id":7},{"id":"small"},{"id":"qwen-coder"}]}`)
		}
	}))
	defer server.Close()
	tests := []struct{ path, match, token, want string }{
		{"/v1/models", "", "token", "small"},
		{"/v1/models", "coder$", "token", "qwen-coder"},
		{"/v1/models", "none", "token", "error no-match"},
		{"/v1/models", "(", "token", "error bad-match"},
		{"/v1/models", "", "", "error http-401"},
		{"/moved", "", "token", "error http-302"},
	}
	for _, test := range tests {
		got, err := GatewayModel(context.Background(), server.URL+test.path, test.match, test.token)
		if err != nil {
			got = "error " + err.Error()
		}
		equal(t, fmt.Sprint(test), got, test.want)
	}

	h := newHarness(t)
	h.runner.ModelToken = "token"
	h.runner.Config.Agents = Agents{Runner: Custom, RunnerCmd: `custom-agent "$TALOS_MODEL"`, Model: "auto", ModelFrom: server.URL + "/v1/models"}
	h.run(h.request())
	equal(t, "model argument", h.calls("custom-agent")[0].Args[0], "small")
	equal(t, "alias variable", getenv(h.calls("custom-agent")[0].Env, "ANTHROPIC_DEFAULT_OPUS_MODEL"), "small")
	req := h.request()
	req.Models = map[string]string{"-": "pinned"}
	h.run(req)
	equal(t, "pinned model", h.calls("custom-agent")[1].Args[0], "pinned")
}

func TestBounded(t *testing.T) {
	h := newHarness(t)
	h.fake("custom-agent", fake{Stdout: "out", Stderr: "err", Exit: 4})
	var stdout, stderr bytes.Buffer
	cmd := Command{Argv: []string{"custom-agent"}, Dir: h.dir, Env: h.env, Stdout: &stdout, Stderr: &stderr}
	out, err := Bounded(context.Background(), time.Minute, cmd)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "exit", out.ExitCode, 4)
	equal(t, "output", stdout.String()+stderr.String(), "outerr")
	equal(t, "timed out", out.TimedOut, false)

	lock := filepath.Join(h.fakes, "lock")
	h.fake("custom-agent", fake{Hold: lock, SleepMS: 60000})
	out, err = Bounded(context.Background(), 2*time.Second, cmd)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "timed out", out.TimedOut, true)
	equal(t, "killed by", out.ExitCode, 128+int(syscall.SIGTERM))
	eventually(t, "the child is gone", func() bool { return released(lock) })

	cmd.Argv = []string{"no-such-program-here"}
	out, err = Bounded(context.Background(), time.Minute, cmd)
	if !errors.Is(err, exec.ErrNotFound) || out.ExitCode != 127 || out.Started {
		t.Errorf("a missing program: got %+v %v", out, err)
	}
}

func TestSlotWaitExtendsTheTimeout(t *testing.T) {
	h := newHarness(t)
	waits := filepath.Join(h.fakes, "waits")
	if err := os.Mkdir(waits, 0o755); err != nil {
		t.Fatal(err)
	}
	early := filepath.Join(waits, "00000000000000000001-1")
	if err := os.WriteFile(early, []byte("50 held\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := Command{Argv: []string{"custom-agent"}, Dir: h.dir, Env: h.env}
	h.fake("custom-agent", fake{SleepMS: 30000})
	out, err := Supervise(context.Background(), cmd, Limits{Timeout: time.Second, WaitDir: waits})
	if err != nil || !out.TimedOut || out.ExitCode != ExitTimeout {
		t.Errorf("an earlier wait was credited: %+v %v", out, err)
	}
	h.fake("custom-agent", fake{SleepMS: 3000, Append: filepath.Join(waits, "unread")})
	// The command records a wait of its own while it runs.
	go func() {
		time.Sleep(300 * time.Millisecond)
		_ = os.WriteFile(filepath.Join(waits, "00000000000000000002-1"), []byte("40 held\n"), 0o600)
	}()
	out, err = Supervise(context.Background(), cmd, Limits{Timeout: time.Second, WaitDir: waits})
	if err != nil || out.TimedOut || out.ExitCode != 0 {
		t.Errorf("the wait was not credited: %+v %v", out, err)
	}
	total, latest := WaitStatus(waits)
	equal(t, "status", fmt.Sprint(total, " ", latest), "90 held")
}

func TestWaitStatusRejectsUntrustedRecords(t *testing.T) {
	dir := t.TempDir()
	file := func(i int) string { return filepath.Join(dir, fmt.Sprintf("%020d-1", i)) }
	put := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put(file(1), "7 held\n")
	put(file(2), "3 waiting\n")
	put(file(3), "500 "+strings.Repeat(" ", 256)+"ready\n")
	put(file(4), "42 unknown\n")
	put(file(5), "-1 timeout\n")
	foreign := filepath.Join(t.TempDir(), "foreign")
	put(foreign, "99 stop\n")
	if err := os.Symlink(foreign, file(6)); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(foreign, file(7)); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(file(8), 0600); err != nil {
		t.Fatal(err)
	}
	if total, latest := WaitStatus(dir); total != 10 || latest != "waiting" {
		t.Fatalf("untrusted record counted: %d %s", total, latest)
	}
	if got := slotWaited(dir); got != 10*time.Second {
		t.Fatalf("wrong timeout credit: %v", got)
	}
	link := filepath.Join(t.TempDir(), "wait")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if total, latest := WaitStatus(link); total != 0 || latest != "none" {
		t.Fatal("redirected wait directory supplied stage state")
	}
}

func TestAdmissionIsFirstInFirstOut(t *testing.T) {
	a := Admission{Dir: t.TempDir(), Slots: 1}
	first, err := a.Acquire(context.Background(), Claim{})
	if err != nil {
		t.Fatal(err)
	}
	var mutex sync.Mutex
	var order []int
	var group sync.WaitGroup
	for i := range 4 {
		waiting := make(chan struct{})
		group.Add(1)
		go func() {
			defer group.Done()
			slot, err := a.Acquire(context.Background(), Claim{Waiting: func() { close(waiting) }})
			if err != nil {
				t.Error(err)
				return
			}
			mutex.Lock()
			order = append(order, i)
			mutex.Unlock()
			slot.Release()
		}()
		<-waiting
	}
	first.Release()
	group.Wait()
	if !slices.Equal(order, []int{0, 1, 2, 3}) {
		t.Errorf("order: %v", order)
	}
	left, _ := tickets(a.Dir)
	equal(t, "tickets left", len(left), 0)
}

func TestAdmissionKeepsAPlace(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	now := Admission{Dir: dir, Slots: 1, MaxWait: -1}
	reason := func(a Admission, claim Claim) string {
		slot, err := a.Acquire(ctx, claim)
		slot.Release()
		var gaveUp *GaveUpError
		if errors.As(err, &gaveUp) {
			return gaveUp.Reason
		}
		if err != nil {
			t.Fatal(err)
		}
		return "held"
	}
	one := Claim{Place: Place{RunPID: os.Getpid(), Issue: 1}, Direct: true}
	two := Claim{Place: Place{RunPID: os.Getpid(), Issue: 2}, Direct: true}
	slot, err := now.Acquire(ctx, Claim{})
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "a full host", reason(now, one), "timeout")
	slot.Release()
	equal(t, "a turn that is held", reason(now, two), "timeout")
	impatient := now
	impatient.Hold = -1
	equal(t, "a turn no longer held", reason(impatient, two), "held")
	equal(t, "the place itself", reason(now, one), "held")

	stopped := one
	stopped.Stopped = func() bool { return true }
	slot, err = now.Acquire(ctx, Claim{})
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "a stop", reason(Admission{Dir: dir, Slots: 1}, stopped), "stop")

	// A claim from a tool call hands its slot over to the next one.
	waits := filepath.Join(dir, "waits")
	call := Claim{Place: one.Place, WaitDir: waits, Waiting: slot.Release}
	patient := Admission{Dir: dir, Slots: 1, Handover: -1}
	equal(t, "a claim that queued", reason(patient, call), "ready")
	_, latest := WaitStatus(waits)
	equal(t, "its record", latest, "ready")
	equal(t, "the next claim", reason(patient, Claim{Place: one.Place}), "held")

	// A place ends with its run.
	ended := exec.Command(os.Args[0], "-test.run=^$")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	slot, err = now.Acquire(ctx, Claim{})
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "a run that ends", reason(now, Claim{Place: Place{RunPID: ended.Process.Pid, Issue: 3}}), "timeout")
	slot.Release()
	equal(t, "the claim behind it", reason(now, two), "held")
}

func TestAdmissionRun(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	a := Admission{Dir: filepath.Join(h.fakes, "slots"), Slots: 1, MaxWait: -1}
	cmd := Command{Argv: []string{"custom-agent"}, Dir: h.dir, Env: setenv(h.env, "TALOS_ADMISSION_WAIT_DIR", "/nowhere")}
	out, err := a.Run(ctx, Claim{}, cmd, Limits{})
	if err != nil || out.ExitCode != 0 {
		t.Fatalf("got %+v %v", out, err)
	}
	env := h.calls("custom-agent")[0].Env
	equal(t, "held variable", getenv(env, heldVariable), "verify")
	if _, set := lookupEnv(env, "TALOS_ADMISSION_WAIT_DIR"); set {
		t.Error("the command can write wait records")
	}

	slot, err := a.Acquire(ctx, Claim{})
	if err != nil {
		t.Fatal(err)
	}
	out, err = a.Run(ctx, Claim{}, cmd, Limits{})
	var gaveUp *GaveUpError
	if !errors.As(err, &gaveUp) || out.ExitCode != ExitGaveUp || out.Started {
		t.Errorf("no slot: got %+v %v", out, err)
	}
	equal(t, "calls", len(h.calls("custom-agent")), 1)
	nested := cmd
	nested.Env = setenv(h.env, heldVariable, "verify")
	if out, err := a.Run(ctx, Claim{}, nested, Limits{}); err != nil || out.ExitCode != 0 {
		t.Errorf("a nested command: got %+v %v", out, err)
	}

	// A command keeps the slot when the process that claimed it is gone.
	lock := filepath.Join(h.fakes, "lock")
	holder := exec.Command(filepath.Join(filepath.Dir(h.dir), "bin", "holder"), lock)
	holder.Args[0], holder.Env, holder.ExtraFiles = "holder", h.env, []*os.File{slot.File()}
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	_ = slot.File().Close()
	if _, err := a.Acquire(ctx, Claim{}); !errors.As(err, &gaveUp) {
		t.Errorf("the slot was freed under a live command: %v", err)
	}
	_ = holder.Process.Kill()
	_ = holder.Wait()
	free, err := a.Acquire(ctx, Claim{})
	if err != nil {
		t.Errorf("the slot was not freed: %v", err)
	}
	free.Release()

	// An unusable directory admits.
	blocked := h.write("file", "")
	var notice bytes.Buffer
	cmd.Stderr = &notice
	out, err = Admission{Dir: filepath.Join(blocked, "x"), Slots: 1}.Run(ctx, Claim{}, cmd, Limits{})
	if err != nil || out.ExitCode != 0 || !strings.Contains(notice.String(), "running unadmitted") {
		t.Errorf("an unusable directory: got %+v %v %q", out, err, notice.String())
	}
}

func TestAdaptiveLimit(t *testing.T) {
	loads := map[string][3]float64{"high": {2, 2, 2}, "low": {.1, .1, .1}, "spike": {3, .9, .9}, "mid": {.9, .9, .9}}
	for steps, want := range map[string]string{
		"spike@1000 high@1000 high@1060 high@1120 high@1240 high@9000": "4 3 3 2 1 1",
		"high@1000 low@1100 mid@2000 ?@3000 low@4000":                  "3 3 3 3 4",
		"high@1000 ?@9000 ?@99000":                                     "3 3 3",
	} {
		root := t.TempDir()
		var got []string
		for _, step := range strings.Fields(steps) {
			name, at, _ := strings.Cut(step, "@")
			second, err := strconv.ParseInt(at, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			load, ok := loads[name]
			got = append(got, strconv.Itoa(adaptiveLimit(root, 4, load, ok, time.Unix(second, 0))))
		}
		equal(t, steps, strings.Join(got, " "), want)
	}
}

func TestProviderSlots(t *testing.T) {
	sizes, err := ParseProviderSlots([]string{"claude=2", "work=1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]string{{"claude"}, {"claude=0"}, {"claude=65"}, {"a=1", "a=2"}, {"a b=1"}} {
		if _, err := ParseProviderSlots(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	p := Providers{Dir: t.TempDir(), Slots: sizes}
	work, err := p.Acquire("profile:work:claude")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Acquire("profile:work:claude"); !errors.Is(err, ErrProviderFull) {
		t.Errorf("a full account: got %v", err)
	}
	for _, account := range []string{"bare:claude", "profile:other:claude", "bare:codex"} {
		if free, err := p.Free(account); err != nil || !free {
			t.Errorf("%s: got %v %v", account, free, err)
		}
	}
	if slot, err := p.Acquire("bare:codex"); slot != nil || err != nil {
		t.Errorf("an account without a limit: got %v %v", slot, err)
	}
	work.Release()
	if free, _ := p.Free("profile:work:claude"); !free {
		t.Error("the slot was not released")
	}
	if _, err := p.Acquire("../claude"); err == nil {
		t.Error("a path was taken for an account")
	}
}

func TestAdaptiveProviderLimit(t *testing.T) {
	const account = "bare:claude"
	p := Providers{Dir: t.TempDir(), Slots: map[string]int{"claude": 3}, Adaptive: true}
	at := func(second int64) time.Time { return time.Unix(second, 0) }
	step := func(action string, now, started int64, worked time.Duration) {
		t.Helper()
		file, _, err := p.slot(account, action, at(now), at(started), worked)
		if err != nil {
			t.Fatal(err)
		}
		unlock(file)
	}
	limit := func() int {
		var held []*os.File
		defer func() {
			for _, file := range held {
				unlock(file)
			}
		}()
		for {
			file, _, err := p.slot(account, "probe", at(0), time.Time{}, 0)
			if err != nil {
				t.Fatal(err)
			}
			if file == nil {
				return len(held)
			}
			held = append(held, file)
		}
	}
	equal(t, "at first", limit(), 3)
	step("quota", 1000, 0, 0)
	equal(t, "after a quota end", limit(), 2)
	step("provider", 90000, 0, 0)
	equal(t, "idle time is no headroom", limit(), 2)
	step("worked", 1200, 1000, 200*time.Second)
	step("worked", 1300, 1100, 200*time.Second) // overlaps the one before
	step("provider", 1301, 0, 0)
	equal(t, "overlapping work counts once", limit(), 2)
	step("worked", 9000, 1300, time.Second) // the host slept
	step("provider", 9001, 0, 0)
	equal(t, "a suspended host did not work", limit(), 2)
	step("worked", 9100, 9000, 40*time.Second)
	step("provider", 9101, 0, 0)
	equal(t, "after enough active work", limit(), 3)
}

func TestAvailability(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".talos", "providers.json")
	marks := DownMarks{Path: path}
	mark := func(name, reason string, seconds int) {
		t.Helper()
		if err := marks.Mark(name, reason, seconds); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(candidates ...Candidate) string {
		t.Helper()
		ready, wait, err := Providers{}.Availability(marks, candidates)
		if err != nil {
			t.Fatal(err)
		}
		if wait != nil {
			return fmt.Sprint(wait.Reason, " ", wait.Account, " ", wait.Model, " ", wait.RetryAfter > 0)
		}
		return "ready " + strings.Join(ready, " ")
	}
	bare, work := Candidate{Account: "bare:claude"}, Candidate{Account: "profile:work:claude", Model: "sonnet"}
	equal(t, "no marks", ask(bare, work), "ready bare:claude profile:work:claude")
	mark("bare:claude", quotaReason, 3000)
	equal(t, "a bare mark is not the profile's", ask(bare, work), "ready profile:work:claude")
	mark("model:profile:work:claude:opus", quotaReason, 600)
	equal(t, "a mark on another model", ask(work), "ready profile:work:claude")
	work.Model = ""
	equal(t, "a default model may be any", ask(work), "provider-quota model:profile:work:claude:opus opus true")
	equal(t, "the first reset", ask(bare, work), "provider-quota model:profile:work:claude:opus opus true")
	mark("codex", "provider:429", 60)
	equal(t, "an ordinary failure is no wait", ask(Candidate{Account: "bare:codex"}), "ready ")
	equal(t, "an ordinary failure may end first", ask(bare, Candidate{Account: "bare:codex"}), "provider-quota codex  true")
	if seconds, name := marks.QuotaHold("bare:claude"); seconds <= 0 || name != "claude" {
		t.Errorf("hold: got %d %q", seconds, name)
	}
	if marks.Watch("bare:claude") <= 0 || marks.Watch("codex") != 0 {
		t.Error("watch reads the wrong marks")
	}
	if exists(path + ".lock.d") {
		t.Error("the lock was left behind")
	}

	if err := os.WriteFile(path, []byte("{ not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	equal(t, "a corrupt file marks nothing", ask(bare), "ready bare:claude")

	// A dead holder's lock is taken over.
	ended := exec.Command(os.Args[0], "-test.run=^$")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path+".lock.d", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path+".lock.d", "pid"), fmt.Appendf(nil, "%d:1-1\n", ended.Process.Pid), 0o644); err != nil {
		t.Fatal(err)
	}
	mark("bare:claude", quotaReason, 60)
	if exists(path+".lock.d") || marks.Watch("claude") <= 0 {
		t.Error("a dead holder kept the lock")
	}
}

func TestDrivenProviderSlots(t *testing.T) {
	h := newHarness(t)
	h.runner.Providers.Slots = map[string]int{"claude": 1}
	slot, err := h.runner.Providers.Acquire("bare:claude")
	if err != nil {
		t.Fatal(err)
	}
	req := h.request()
	req.Driven = true
	result := h.run(req)
	equal(t, "exit", result.ExitCode, ExitGaveUp)
	equal(t, "calls", len(h.calls("claude")), 0)
	h.logged("pipeline-agent: provider-wait action=wait reason=provider-slot retry_after_s=1 account=bare:claude")
	equal(t, "an undriven stage takes no slot", h.run(h.request()).ExitCode, 0)
	slot.Release()
	equal(t, "a free account", h.run(req).ExitCode, 0)
	if free, err := h.runner.Providers.Free("bare:claude"); err != nil || !free {
		t.Errorf("the slot was kept: %v %v", free, err)
	}
}

const turnResult = `{"type":"result","subtype":"error_max_turns","is_error":true,"num_turns":91,"usage":{"input_tokens":5,"output_tokens":7},` +
	`"modelUsage":{"claude-sonnet-x":{"inputTokens":5,"outputTokens":7}}}`

func TestClaudeTurnLimit(t *testing.T) {
	attempt := func(t *testing.T, stdout, stderr string, exit int, args ...string) Attempt {
		t.Helper()
		h := newHarness(t)
		h.runner.Config.Agents = Agents{Runner: Claude, RunnerArgs: args}
		h.fake("claude", fake{Exit: exit, Stdout: stdout, Stderr: stderr})
		result := h.run(h.request())
		if len(result.Attempts) != 1 {
			t.Fatalf("attempts: %d", len(result.Attempts))
		}
		return result.Attempts[0]
	}
	compaction := `{"type":"system","subtype":"compact_boundary"}`
	t.Run("AC1 a turn-limit result ends the attempt as a task failure", func(t *testing.T) {
		for _, stdout := range []string{turnResult, `[` + compaction + `,` + turnResult + `]`} {
			a := attempt(t, stdout, "warning: noise\nmore noise", 1, "--max-turns", "90")
			equal(t, "class", string(a.Class)+" "+a.Detail, "task turn-limit")
			equal(t, "turns", figure(a.Turns), "91")
			equal(t, "limit", figure(a.TurnLimit), "90")
			equal(t, "model", a.Model, "claude-sonnet-x")
			equal(t, "tokens", figure(a.Usage.Tokens), "12")
			equal(t, "cache reads unknown, not 0", figure(a.Usage.CacheReadTokens), "unknown")
		}
		equal(t, "--max-turns=N", figure(attempt(t, turnResult, "", 1, "--max-turns=90").TurnLimit), "90")
		equal(t, "no flag, no limit", figure(attempt(t, turnResult, "", 1).TurnLimit), "unknown")
	})
	t.Run("AC2 anything else keeps its class", func(t *testing.T) {
		result := func(fields string) string { return `{"type":"result",` + fields + `}` }
		for name, test := range map[string]struct {
			stdout, stderr, want string
			exit                 int
		}{
			"exit 0":         {turnResult, "", "ok ", 0},
			"timeout":        {turnResult, "pipeline-agent: reason=stage-timeout role=developer after_s=1\n", "task timeout", 124},
			"quota in errors": {result(`"subtype":"error_max_turns","is_error":true,"errors":["Claude AI usage limit reached"]`), "", "provider quota", 1},
			"other subtype":  {result(`"subtype":"error_during_execution","is_error":true,"num_turns":3`), "", "task ", 1},
			"truncated":      {turnResult[:len(turnResult)-10], "", "task ", 1},
			"prose only":     {result(`"subtype":"success","is_error":true,"result":"error_max_turns"`), "", "task ", 1},
			"stderr only":    {"", turnResult, "task ", 1},
			"not a result":   {`{"type":"system","subtype":"error_max_turns","is_error":true}`, "", "task ", 1},
			"is_error false": {result(`"subtype":"error_max_turns","is_error":false`), "", "task ", 1},
		} {
			a := attempt(t, test.stdout, test.stderr, test.exit, "--max-turns", "90")
			equal(t, name, string(a.Class)+" "+a.Detail, test.want)
		}
		for _, turns := range []string{`"91"`, `91.5`, `-1`} {
			a := attempt(t, result(`"subtype":"error_max_turns","is_error":true,"num_turns":`+turns), "", 1)
			equal(t, turns, string(a.Class)+" "+a.Detail+" "+figure(a.Turns), "task turn-limit unknown")
		}
	})
}

package runner

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/events"
)

func TestRoute(t *testing.T) {
	settings := func(env string) []string { return []string{"--settings", `{"env":` + env + `}`} }
	cases := []struct {
		name     string
		c        Connection
		env      []string
		provider string
		source   string
	}{
		{"claude with no key is a native sign-in", Connection{Runner: Claude}, nil, "claude-login", "default"},
		{"claude with a key", Connection{Runner: Claude}, []string{"ANTHROPIC_API_KEY=sk-ant-secret"}, "anthropic", "env"},
		{"key in the profile settings", Connection{Runner: Claude, Profile: "work", Args: settings(`{"ANTHROPIC_API_KEY":"sk-ant-secret"}`)}, nil, "anthropic", "profile"},
		{"bedrock from env", Connection{Runner: Claude}, []string{"CLAUDE_CODE_USE_BEDROCK=1", "AWS_REGION=eu-west-9"}, "bedrock", "env"},
		{"vertex from env", Connection{Runner: Claude}, []string{"CLAUDE_CODE_USE_VERTEX=true", "ANTHROPIC_VERTEX_PROJECT_ID=proj-77"}, "vertex", "env"},
		{"foundry from env", Connection{Runner: Claude}, []string{"CLAUDE_CODE_USE_FOUNDRY=1", "ANTHROPIC_FOUNDRY_RESOURCE=tenant-5"}, "foundry", "env"},
		{"a flag set to 0 is off", Connection{Runner: Claude}, []string{"CLAUDE_CODE_USE_BEDROCK=0"}, "claude-login", "default"},
		{"bedrock from the profile", Connection{Runner: Claude, Profile: "aws", Args: settings(`{"CLAUDE_CODE_USE_BEDROCK":"1"}`)}, nil, "bedrock", "profile"},
		{"bedrock from base settings", Connection{Runner: Claude, Args: settings(`{"CLAUDE_CODE_USE_BEDROCK":1}`)}, nil, "bedrock", "config"},
		{"env beats the profile", Connection{Runner: Claude, Profile: "aws", Args: settings(`{"CLAUDE_CODE_USE_BEDROCK":"1"}`)}, []string{"CLAUDE_CODE_USE_VERTEX=1"}, "vertex", "env"},
		{"gateway from env", Connection{Runner: Claude}, []string{"ANTHROPIC_BASE_URL=https://user:pw@gw.corp.example:8443/v1"}, "gateway", "env"},
		{"gateway from the profile", Connection{Runner: Claude, Profile: "gw", Args: settings(`{"ANTHROPIC_BASE_URL":"https://gw.corp.example"}`)}, nil, "gateway", "profile"},
		{"env url beats the profile url", Connection{Runner: Claude, Profile: "gw", Args: settings(`{"ANTHROPIC_BASE_URL":"https://api.anthropic.com"}`)}, []string{"ANTHROPIC_BASE_URL=https://gw.corp.example"}, "gateway", "env"},
		{"anthropic's own address is not a gateway", Connection{Runner: Claude}, []string{"ANTHROPIC_BASE_URL=https://api.anthropic.com/v1", "ANTHROPIC_API_KEY=k"}, "anthropic", "env"},
		{"a bearer token alone is unknown", Connection{Runner: Claude}, []string{"ANTHROPIC_AUTH_TOKEN=t"}, "unknown", "env"},
		{"a bearer token in the settings is unknown, not the plan", Connection{Runner: Claude, Profile: "p", Args: settings(`{"ANTHROPIC_AUTH_TOKEN":"t"}`)}, nil, "unknown", "profile"},
		{"an inline settings gateway with space before it", Connection{Runner: Claude, Args: []string{"--settings", ` {"env":{"ANTHROPIC_BASE_URL":"https://gw.corp.example"}}`}}, nil, "gateway", "config"},
		{"an inline settings gateway as --settings=", Connection{Runner: Claude, Args: []string{`--settings={"env":{"ANTHROPIC_BASE_URL":"http://10.0.0.9:4000"}}`}}, nil, "gateway", "config"},
		{"a key helper is unknown, not the plan", Connection{Runner: Claude, Args: []string{"--settings", `{"apiKeyHelper":"/bin/give-key"}`}}, nil, "unknown", "config"},
		{"settings that do not parse are unknown, not the plan", Connection{Runner: Claude, Args: []string{"--settings", `{"env":`}}, nil, "unknown", "config"},
		{"a missing settings file is unknown, not the plan", Connection{Runner: Claude, Profile: "p", Args: []string{"--settings", "nowhere.json"}}, nil, "unknown", "profile"},
		{"a key in the env does not outrank settings that cannot be read", Connection{Runner: Claude, Args: []string{"--settings", "nowhere.json"}}, []string{"ANTHROPIC_API_KEY=k"}, "unknown", "config"},
		{"codex", Connection{Runner: Codex}, nil, "openai", "default"},
		{"codex with another model provider", Connection{Runner: Codex, Profile: "p", Args: []string{"-c", "model_provider=mine"}}, nil, "unknown", "profile"},
		{"codex with a base url", Connection{Runner: Codex}, []string{"OPENAI_BASE_URL=http://10.1.2.3:1234"}, "gateway", "env"},
		{"gemini", Connection{Runner: Gemini}, nil, "google", "default"},
		{"gemini on vertex", Connection{Runner: Gemini}, []string{"GOOGLE_GENAI_USE_VERTEXAI=true"}, "vertex", "env"},
		{"pi is not guessed", Connection{Runner: Pi}, []string{"ANTHROPIC_API_KEY=k"}, "unknown", "default"},
		{"a custom command is not guessed", Connection{Runner: Custom}, []string{"CLAUDE_CODE_USE_BEDROCK=1"}, "unknown", "default"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider, source := tc.c.Route(t.TempDir(), tc.env)
			equal(t, "provider", provider, tc.provider)
			equal(t, "source", source, tc.source)
		})
	}
}

// A settings file is read once, bounded, and never waited on: a FIFO, a
// directory or an oversized file is not read, and the route is unknown.
func TestRouteSettingsFilesAreReadBounded(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("gw.json", `{"env":{"ANTHROPIC_BASE_URL":"https://gw.corp.example"}}`)
	write("big.json", `{"env":{"ANTHROPIC_BASE_URL":"https://gw.corp.example"},"pad":"`+strings.Repeat("x", maxSettings)+`"}`)
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "pipe.json"), filepath.Join(dir, "link.json")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ file, provider string }{
		{"gw.json", "gateway"}, {"big.json", "unknown"}, {"pipe.json", "unknown"}, {"link.json", "unknown"}, {".", "unknown"},
	} {
		done := make(chan string, 1)
		go func() {
			p, _ := Connection{Runner: Claude, Profile: "p", Args: []string{"--settings", tc.file}}.Route(dir, nil)
			done <- p
		}()
		select {
		case got := <-done:
			equal(t, tc.file, got, tc.provider)
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the route waited on the file", tc.file)
		}
	}
	if !claudeGateway(dir, nil, []string{"--settings", "gw.json"}) || claudeGateway(dir, nil, []string{"--settings", "pipe.json"}) {
		t.Error("claudeGateway does not share the bounded read")
	}
}

func TestUsageNamesTheBusiestOfSeveralModels(t *testing.T) {
	out := `{"type":"result","result":"ok","modelUsage":{"claude-haiku-x":{"inputTokens":5,"outputTokens":1,"cacheCreationInputTokens":0,"cacheReadInputTokens":0},` +
		`"claude-opus-x":{"inputTokens":50,"outputTokens":10,"cacheCreationInputTokens":0,"cacheReadInputTokens":0}}}`
	h := newHarness(t)
	h.runner.Config.Agents = Agents{Runner: Claude, Model: "claude-sonnet-x"}
	h.fake("claude", fake{Stdout: out})
	a := h.run(h.request()).Attempts[0]
	equal(t, "configured", a.Model+" "+a.ModelSource, "claude-sonnet-x configured")
	equal(t, "reported", a.ReportedModel, "claude-opus-x")
	equal(t, "how many", strconv.Itoa(a.ReportedModels), "2")

	h = newHarness(t)
	h.runner.Config.Agents = Agents{Runner: Claude, Model: "claude-opus-x"}
	h.fake("claude", fake{Stdout: out})
	a = h.run(h.request()).Attempts[0]
	equal(t, "same model is not repeated", a.ReportedModel, "")
	equal(t, "several still counted", strconv.Itoa(a.ReportedModels), "2")
}

func TestLaunchRecordsItsOwnRoute(t *testing.T) {
	const url = "https://gw.secret-host.example:9443/path"
	h := newHarness(t)
	h.runner.Config.Agents = Agents{Runner: Claude, Model: "opus", RunnerArgs: []string{"--primary-only"},
		Fallback: []string{"custom", "codex", "gemini"}}
	h.fake("claude", fake{Exit: 1, Stderr: "claude died\n",
		Stdout: `{"type":"result","result":"API Error: 429 {}","usage":{"input_tokens":5,"output_tokens":0}}`})
	req := h.request()
	req.Env = append(slices.Clone(h.env), "ANTHROPIC_BASE_URL="+url, "AWS_REGION=eu-secret-1")
	result := h.run(req)
	equal(t, "attempts", len(result.Attempts), 2)
	first, second := result.Attempts[0], result.Attempts[1]
	equal(t, "first", first.Provider+" "+first.RouteSource, "gateway env")
	equal(t, "retry", second.Provider+" "+second.RouteSource, "openai default")
	for _, a := range result.Attempts {
		if !slices.Contains(events.Providers, a.Provider) || !slices.Contains(events.RouteSources, a.RouteSource) ||
			strings.ContainsAny(a.Provider+a.RouteSource+a.ModelSource, "/:@.") {
			t.Errorf("an attempt records more than closed words: %+v", a)
		}
	}
}

func TestLaunchRecordsWhereTheModelCameFrom(t *testing.T) {
	const result = `{"type":"result","result":"ok","modelUsage":{"claude-opus-fixture":{"inputTokens":5,"outputTokens":1,"cacheCreationInputTokens":0,"cacheReadInputTokens":0}}}`
	h := newHarness(t)
	h.runner.Config.Agents = Agents{Runner: Claude, Model: "opus"}
	h.fake("claude", fake{Stdout: result})
	a := h.run(h.request()).Attempts[0]
	equal(t, "configured", a.Model+" "+a.ModelSource, "opus configured")

	h = newHarness(t)
	h.runner.Config.Agents = Agents{Runner: Claude}
	h.fake("claude", fake{Stdout: result})
	a = h.run(h.request()).Attempts[0]
	equal(t, "reported", a.Model+" "+a.ModelSource, "claude-opus-fixture reported")

	h = newHarness(t)
	h.runner.Config.Agents = Agents{Runner: Claude}
	h.fake("claude", fake{Stdout: "plain text\n"})
	a = h.run(h.request()).Attempts[0]
	equal(t, "no model", a.Model+"|"+a.ModelSource, "|")
}

func TestAPICreditsRouteFollowsThePool(t *testing.T) {
	h := newHarness(t)
	h.runner.CreditsKey = "secret-key"
	h.runner.Config.Agents = Agents{ClaudeAPICredits: true}
	h.fake("claude-with-key", fake{Exit: 1, Stderr: "Credit balance is too low\n"})
	h.fake("claude", fake{Stdout: "plan\n"})
	result := h.run(h.request())
	equal(t, "api attempt", result.Attempts[0].Provider, "anthropic")
	equal(t, "plan attempt", result.Attempts[1].Provider, "claude-plan")
}

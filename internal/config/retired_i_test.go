package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// the config loader (tests/retired-audit.tsv names each one), with the same
// inputs and expected outcomes.

// test-config-show.sh (#442): an agents value that is no mapping, in the
// global file or the repo file, warns once that agents must be a mapping and
// is ignored, so the agents keys keep their defaults.
func TestRetiredIAgentsMustBeAMapping(t *testing.T) {
	for _, layer := range []string{"global", "repo"} {
		s := newSandbox(t)
		s.git("init", "-q")
		if layer == "global" {
			s.user(`{"agents": "claude"}`)
		} else {
			s.project(`{"agents": ["claude"]}`)
		}
		c := s.load()
		wantWarnings(t, c, 1, "agents must be a mapping")
		want(t, c, "agents.runner", "claude", "default")
	}
}

// test-merge-queue-generated.sh AC4: merge.generate_command is repo config only;
// a user-level value reads as unset and is dropped with one warning naming it.
func TestRetiredIGenerateCommandIsRepoOnly(t *testing.T) {
	s := newSandbox(t)
	s.git("init", "-q")
	s.user(`{"merge": {"generate_command": "make gen"}}`)
	c := s.load()
	if v, ok := c.Get("merge.generate_command"); ok && v != nil && v != "" {
		t.Errorf("a user-level merge.generate_command reads %#v", v)
	}
	wantWarnings(t, c, 1, "merge.generate_command")
	s.project(`{"merge": {"generate_command": "make gen"}}`)
	if v, _ := s.load().Get("merge.generate_command"); v != "make gen" {
		t.Errorf("the repo-level merge.generate_command reads %#v", v)
	}
}

// test-mergesync-skill.sh (#289): merge.auto_sync is a known key that defaults
// to true, and setting it raises no unknown-key warning.
func TestRetiredIAutoSyncDefaultsOn(t *testing.T) {
	s := newSandbox(t)
	s.git("init", "-q")
	want(t, s.load(), "merge.auto_sync", true, "default")
	s.project(`{"merge": {"auto_sync": false}}`)
	c := s.load()
	want(t, c, "merge.auto_sync", false, "repo")
	wantWarnings(t, c, 0, "")
}

// test-docs-149-config-examples.sh (#149, #185, #268): the documented example
// blocks read back their values and a misspelled parent reads nothing; every
// known key appears in talos.pipeline.json.example, as JSON structure or named
// in its prose; and #268's seven keys are real JSON structure, so removing one
// of them is caught even while the prose still names it.
func TestRetiredIExampleConfigDocumentsEveryKey(t *testing.T) {
	for _, c := range []struct{ good, bad, key, value string }{
		{`{"issues": {"label_filter": "team:alice"}}`, `{"issus": {"label_filter": "team:alice"}}`, "issues.label_filter", "team:alice"},
		{`{"execution": {"isolation": "branch"}}`, `{"executon": {"isolation": "branch"}}`, "execution.isolation", "branch"},
		{`{"agents": {"model": "claude-haiku-4-5-20251001", "roles": {"reviewer": {"model": "claude-opus-5"}}}}`,
			`{"agents": {"model": "claude-haiku-4-5-20251001", "role": {"reviewer": {"model": "claude-opus-5"}}}}`, "agents.roles.reviewer.model", "claude-opus-5"},
		{`{"hooks": {"pre_dispatch": "scripts/talos-hook.sh", "post_stage": "scripts/talos-hook.sh", "timeout_s": 45}}`,
			`{"hook": {"pre_dispatch": "scripts/talos-hook.sh"}}`, "hooks.pre_dispatch", "scripts/talos-hook.sh"},
		{`{"events": {"enabled": false, "path": ".talos/custom-events.jsonl"}}`, `{"event": {"path": ".talos/custom-events.jsonl"}}`, "events.path", ".talos/custom-events.jsonl"},
	} {
		s := newSandbox(t)
		s.git("init", "-q")
		s.project(c.good)
		if v, ok := s.load().Get(c.key); !ok || v != c.value {
			t.Errorf("%s from %s: %#v", c.key, c.good, v)
		}
		s.project(c.bad)
		if v, _ := s.load().Get(c.key); v == c.value {
			t.Errorf("%s read from the misspelled %s", c.key, c.bad)
		}
	}

	raw, example := retiredIExample(t)
	seven := []string{"vcs.token_env", "board.status_map.*", "merge.forbidden_files_replace", "merge.forbidden_files_allow",
		"execution.isolation", "notifications.buzz_relay", "limits.max_total_dispatches"}
	for _, key := range seven {
		if !retiredIStructural(example, key) {
			t.Errorf("%s is not JSON structure in the example config", key)
		}
	}
	// The structural check is not vacuous: without vcs.token_env it fails,
	// although the prose still names the key.
	if !retiredINamed(raw, "vcs.token_env") {
		t.Error("the example's prose does not name vcs.token_env")
	}
	delete(example["vcs"].(map[string]any), "token_env")
	if retiredIStructural(example, "vcs.token_env") {
		t.Error("removing vcs.token_env from the example's structure is not caught")
	}
}

// test-docs-149-config-examples.sh (#268): no known key is undocumented in
// talos.pipeline.json.example; each appears as JSON structure or is named in
// its prose.
func TestRetiredIExampleConfigNamesEveryKnownKey(t *testing.T) {
	raw, example := retiredIExample(t)
	for _, key := range Keys() {
		if !retiredIStructural(example, key) && !retiredINamed(raw, key) {
			t.Errorf("the example config does not document %s", key)
		}
	}
}

// retiredIExample is the shipped example config, raw and parsed.
func retiredIExample(t *testing.T) ([]byte, map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "talos.pipeline.json.example"))
	if err != nil {
		t.Fatal(err)
	}
	var example map[string]any
	if err := json.Unmarshal(raw, &example); err != nil {
		t.Fatal(err)
	}
	return raw, example
}

// retiredIStructural says that a dotted key is a path of mappings in doc; a
// "*" segment takes any one entry of a mapping that has one.
func retiredIStructural(doc map[string]any, key string) bool {
	var node any = doc
	for _, seg := range strings.Split(key, ".") {
		m, ok := node.(map[string]any)
		if !ok || len(m) == 0 {
			return false
		}
		if seg == "*" {
			for _, v := range m {
				node = v
				break
			}
			continue
		}
		if node, ok = m[seg]; !ok {
			return false
		}
	}
	return true
}

// retiredINamed says that the text names a key as a whole word, a "*" segment
// written as * or <role>.
func retiredINamed(raw []byte, key string) bool {
	base := regexp.QuoteMeta(strings.TrimSuffix(key, ".*"))
	base = strings.ReplaceAll(base, `\*`, `(?:\*|<role>)`)
	return regexp.MustCompile(`(?:^|[^\w.])` + base + `(?:$|\W)`).Match(raw)
}

// test-dev-tests-832.sh AC1 (#832): verify.dev_tests is a repo-only list,
// empty by default. The repo file's list is read in order; one in the
// user-level file is dropped with one warning naming the key; a list holding a
// non-string or an empty entry reads as empty, with one warning naming it.
func TestRetiredIDevTestsIsARepoOnlyList(t *testing.T) {
	s := newSandbox(t)
	s.git("init", "-q")
	s.project(`{"base_branch": "main"}`)
	c := s.load()
	want(t, c, "verify.dev_tests", []any{}, "default")
	wantWarnings(t, c, 0)

	s.project(`{"verify": {"dev_tests": ["go test ./pkg/a/...", "bash scripts/guards.sh"]}}`)
	c = s.load()
	want(t, c, "verify.dev_tests", []any{"go test ./pkg/a/...", "bash scripts/guards.sh"}, "repo")
	wantWarnings(t, c, 0)

	s.user(`{"verify": {"dev_tests": ["echo from-user"]}}`)
	s.project(`{"base_branch": "main"}`)
	c = s.load()
	want(t, c, "verify.dev_tests", []any{}, "default")
	wantWarnings(t, c, 1, "verify.dev_tests")
	s.user(`{}`)

	for _, bad := range []string{`[1]`, `[""]`, `["go test ./...", 2]`, `["go test ./...", ""]`} {
		s.project(`{"verify": {"dev_tests": ` + bad + `}}`)
		c = s.load()
		if v, _ := c.Get("verify.dev_tests"); v != nil && len(v.([]any)) != 0 {
			t.Errorf("invalid %s reads as %#v", bad, v)
		}
		wantWarnings(t, c, 1, "verify.dev_tests")
	}
}

// retiredIProfileSandbox is a config sandbox whose PATH has stub claude, pi and
// codex CLIs (or only those named), and git.
func retiredIProfileSandbox(t *testing.T, clis ...string) *sandbox {
	t.Helper()
	s := newSandbox(t)
	for _, name := range []string{"TALOS_HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	if len(clis) == 0 {
		clis = []string{"claude", "pi", "codex"}
	}
	bin := t.TempDir()
	for _, name := range clis {
		s.write(filepath.Join(bin, name), "#!/bin/sh\nexit 0\n")
		if err := os.Chmod(filepath.Join(bin, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s.env["PATH"] = bin + ":/usr/bin:/bin"
	s.git("init", "-q")
	return s
}

// test-llm-profiles.sh (#539): named LLM profiles. §1 a profile's roles block
// merges role by role over the base roles (#1215), a profile with no roles key
// keeps them, and a profile key beats base while base fills the rest. §3 an
// unknown agents.profile fails closed naming origin=config and the valid
// profiles; TALOS_PROFILE with no profiles at all names valid=none. §4 the
// harness and mode matrix: pi cannot run a native profile (profile-unusable
// naming why), no harness refuses no mode and reports harness unknown,
// TALOS_HARNESS beats an inherited CLAUDECODE=1, a bad TALOS_HARNESS is
// reported and ignored, a mode-less profile adapts, the first usable fallback
// profile is picked with origin fallback and its keys are the effective config,
// and a profile whose CLI is off PATH is skipped. §6 the profile's runner, mode
// and stage_timeout_s are the effective keys; typos inside a profile warn, a
// profile cannot select a profile, an invalid mode warns and reads unset, an
// invalid profile name warns; a user-level profile is selectable from the repo.
func TestRetiredILLMProfiles(t *testing.T) {
	// §1
	s := retiredIProfileSandbox(t)
	s.project(`{"agents": {"roles": {"security": {"model": "opus"}},
		"profile": "local", "profiles": {"local": {"runner": "pi", "model": "glm-5.3-flash", "roles": {}}}}}`)
	// The shell line said such a block replaces the base roles, but v0.29.0's
	// own loader (pipeline-config.sh, #1215) merges role by role: a role the
	// profile omits keeps its base entry, and null drops it.
	if v, _ := s.load().Get("agents.roles.security.model"); v != "opus" {
		t.Errorf("§1 an omitted role lost its base entry: %v", v)
	}
	s.project(`{"agents": {"roles": {"security": {"model": "opus"}},
		"profile": "local", "profiles": {"local": {"runner": "pi", "model": "glm-5.3-flash", "roles": {"security": null}}}}}`)
	if v, ok := s.load().Get("agents.roles.security.model"); ok {
		t.Errorf("§1 a null role kept the base security model %v", v)
	}
	s.project(`{"agents": {"roles": {"security": {"model": "opus"}},
		"profile": "local", "profiles": {"local": {"runner": "pi", "model": "glm-5.3-flash"}}}}`)
	if v, _ := s.load().Get("agents.roles.security.model"); v != "opus" {
		t.Errorf("§1 a profile with no roles key lost the base roles: %v", v)
	}
	s.project(`{"agents": {"runner": "codex", "model": "base-model", "effort": "low",
		"profile": "p", "profiles": {"p": {"model": "profile-model"}}}}`)
	c := s.load()
	for key, value := range map[string]string{"agents.runner": "codex", "agents.model": "profile-model", "agents.effort": "low"} {
		if got, _ := c.Text(key); got != value {
			t.Errorf("§1 order: %s = %q, want %q", key, got, value)
		}
	}

	// §3
	s = retiredIProfileSandbox(t)
	s.project(`{"agents": {"profile": "typo", "profiles": {"claude": {"model": "sonnet"}}}}`)
	if e := s.loadFails(ExitProfile, "profile-unknown"); !strings.Contains(e.Message, "origin=config valid=claude") {
		t.Errorf("§3 unknown agents.profile: %q", e.Message)
	}
	s = retiredIProfileSandbox(t)
	s.env["TALOS_PROFILE"] = "anything"
	if e := s.loadFails(ExitProfile, "profile-unknown"); !strings.Contains(e.Message, "valid=none") {
		t.Errorf("§3 TALOS_PROFILE with no config: %q", e.Message)
	}

	// §4
	matrix := `{"agents": {"profile": "claude", "profiles": {
		"claude": {"mode": "native", "model": "sonnet"},
		"adapt":  {"runner": "codex", "mode": "adapter", "model": "gpt-x"},
		"inl":    {"runner": "pi", "mode": "inline", "model": "glm"}}}}`
	active := func(s *sandbox, env map[string]string) Profile {
		t.Helper()
		for _, k := range []string{"CLAUDECODE", "TALOS_HARNESS", "TALOS_PROFILE"} {
			delete(s.env, k)
		}
		for k, v := range env {
			s.env[k] = v
		}
		return s.load().Profile()
	}
	s = retiredIProfileSandbox(t)
	s.project(matrix)
	for _, p := range []string{"claude", "adapt", "inl"} {
		if got := active(s, map[string]string{"CLAUDECODE": "1", "TALOS_PROFILE": p}); got.Active != p {
			t.Errorf("§4 Claude Code provides %s: %+v", p, got)
		}
	}
	for _, p := range []string{"adapt", "inl"} {
		if got := active(s, map[string]string{"TALOS_HARNESS": "pi", "TALOS_PROFILE": p}); got.Active != p {
			t.Errorf("§4 pi provides %s: %+v", p, got)
		}
	}
	for _, env := range []map[string]string{{"TALOS_HARNESS": "pi", "TALOS_PROFILE": "claude"}, {"TALOS_HARNESS": "pi", "CLAUDECODE": "1", "TALOS_PROFILE": "claude"}} {
		for _, k := range []string{"CLAUDECODE", "TALOS_HARNESS", "TALOS_PROFILE"} {
			delete(s.env, k)
		}
		for k, v := range env {
			s.env[k] = v
		}
		if e := s.loadFails(ExitProfile, "profile-unusable"); !strings.Contains(e.Message, "claude:mode-native-unsupported-by-pi") {
			t.Errorf("§4 %v: %q", env, e.Message)
		}
	}
	if got := active(s, nil); got.Active != "claude" || got.Harness != "unknown" {
		t.Errorf("§4 no harness: %+v", got)
	}
	if got := active(s, map[string]string{"CLAUDECODE": "1", "TALOS_HARNESS": "pi", "TALOS_PROFILE": "adapt"}); got.Active != "adapt" || got.Harness != "pi" {
		t.Errorf("§4 TALOS_HARNESS wins over CLAUDECODE: %+v", got)
	}
	for _, k := range []string{"TALOS_PROFILE"} {
		delete(s.env, k)
	}
	s.env["TALOS_HARNESS"], s.env["CLAUDECODE"] = "Bad Name!", "1"
	c = s.load()
	if c.Profile().Harness != "claude-code" || !strings.Contains(warningsOf(c), "TALOS_HARNESS is not a harness name") {
		t.Errorf("§4 bad TALOS_HARNESS: %+v, warnings %q", c.Profile(), warningsOf(c))
	}
	s.project(`{"agents": {"profile": "p", "profiles": {"p": {"model": "m"}}}}`)
	if got := active(s, map[string]string{"TALOS_HARNESS": "pi"}); got.Active != "p" {
		t.Errorf("§4 a mode-less profile under pi: %+v", got)
	}
	fallback := `{"agents": {"profile": "claude", "fallback": ["inl", "adapt"], "profiles": {
		"claude": {"mode": "native", "model": "sonnet"},
		"adapt":  {"runner": "codex", "mode": "adapter", "model": "gpt-x"},
		"inl":    {"runner": "pi", "mode": "inline", "model": "glm"}}}}`
	s.project(fallback)
	if got := active(s, map[string]string{"CLAUDECODE": "1"}); got.Active != "claude" || got.Origin != "config" {
		t.Errorf("§4 pick a usable requested profile: %+v", got)
	}
	delete(s.env, "CLAUDECODE")
	s.env["TALOS_HARNESS"] = "pi"
	c = s.load()
	if p := c.Profile(); p.Active != "inl" || p.Origin != "fallback" || len(p.Skipped) != 1 || p.Skipped[0] != (SkippedProfile{"claude", "mode-native-unsupported-by-pi"}) {
		t.Errorf("§4 fallback pick under pi: %+v", p)
	}
	if model, _ := c.Text("agents.model"); model != "glm" {
		t.Errorf("§4 the picked profile's model: %q", model)
	}
	if runner, _ := c.Text("agents.runner"); runner != "pi" {
		t.Errorf("§4 the picked profile's runner: %q", runner)
	}
	s = retiredIProfileSandbox(t, "claude")
	s.project(fallback)
	s.env["TALOS_HARNESS"] = "pi"
	if e := s.loadFails(ExitProfile, "profile-unusable"); !strings.Contains(e.Message, "inl:runner-pi-not-on-path") || !strings.Contains(e.Message, "adapt:runner-codex-not-on-path") {
		t.Errorf("§4 CLIs off PATH: %q", e.Message)
	}

	// §6
	s = retiredIProfileSandbox(t)
	s.project(`{"agents": {"profile": "claude", "profiles": {
		"claude": {"mode": "native", "model": "sonnet"},
		"ollama": {"runner": "custom", "mode": "adapter", "subagents": false, "runner_cmd": "true", "model": "qwen3-coder:480b-cloud", "stage_timeout_s": 60}}}}`)
	if c := s.load(); len(c.Warnings()) != 0 {
		t.Errorf("§6 the example profiles warn: %q", warningsOf(c))
	}
	s.env["TALOS_PROFILE"] = "ollama"
	c = s.load()
	for key, value := range map[string]string{"agents.profile": "ollama", "agents.runner": "custom", "agents.mode": "adapter", "agents.stage_timeout_s": "60"} {
		if got, _ := c.Text(key); got != value {
			t.Errorf("§6 %s = %q, want %q", key, got, value)
		}
	}
	if p := c.Profile(); p.Active != "ollama" || p.Origin != "env" {
		t.Errorf("§6 profile: %+v", p)
	}
	s = retiredIProfileSandbox(t)
	s.project(`{"agents": {"profiles": {"p": {"modle": "x", "model": "m", "roles": {"qa": {"effort": "low"}}}}}}`)
	c = s.load()
	if w := warningsOf(c); !strings.Contains(w, "agents.profiles.p.modle") || strings.Count(w, "unknown config key") != 1 {
		t.Errorf("§6 a typo inside a profile: %q", w)
	}
	s.project(`{"agents": {"profiles": {"p": {"profile": "q"}}}}`)
	if w := warningsOf(s.load()); !strings.Contains(w, "agents.profiles.p.profile") {
		t.Errorf("§6 a profile selecting a profile: %q", w)
	}
	s.project(`{"agents": {"profile": "p", "profiles": {"p": {"mode": "swarm", "model": "m"}, "bad name!": {"model": "x"}}}}`)
	c = s.load()
	if w := warningsOf(c); !strings.Contains(w, "mode must be native, adapter or inline") || !strings.Contains(w, "profile name") {
		t.Errorf("§6 invalid mode and name: %q", w)
	}
	if mode, _ := c.Text("agents.mode"); mode != "" {
		t.Errorf("§6 an invalid mode reads %q", mode)
	}
	s = retiredIProfileSandbox(t)
	s.user(`{"agents": {"profiles": {"home": {"runner": "pi", "model": "from-user"}}}}`)
	s.project(`{"agents": {"profile": "home"}}`)
	want(t, s.load(), "agents.model", "from-user", "global")
}

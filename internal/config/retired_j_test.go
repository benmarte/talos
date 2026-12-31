package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// test-ready-gate.sh AC3 (#535): pr.ready_gate has a defaults-table row (an
// enum, default off, not derived, any scope), and docs/reference.md carries its
// generated row.
func TestRetiredJ_ReadyGateDefaultsRowAndDocs(t *testing.T) {
	var row string
	for _, line := range strings.Split(DefaultsTSV, "\n") {
		if strings.HasPrefix(line, "pr.ready_gate\t") {
			row = line
		}
	}
	if row != "pr.ready_gate\tenum\toff\t-\t-\tany" {
		t.Errorf("defaults row %q", row)
	}
	if text, ok := DefaultText("pr.ready_gate"); !ok || text != "off" {
		t.Errorf("default %q, %t", text, ok)
	}
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "reference.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc), "| `pr.ready_gate` | enum | `off` | - | any |") {
		t.Error("docs/reference.md lacks the generated pr.ready_gate row")
	}
}

// test-record-attempt-cap-override-1151.sh AC3 and AC7: MAX_FIX_ATTEMPTS
// overrides limits.max_fix_attempts with or without a config file, and a value
// that is not an integer from 1 to 100 never lifts the cap: the file's value,
// or the table's 3, holds, with one warning.
func TestRetiredJ_MaxFixAttemptsOverrideAndInvalidValues(t *testing.T) {
	const key = "limits.max_fix_attempts"
	s := newSandbox(t)
	want(t, s.load(), key, int64(3), "default")
	s.env["MAX_FIX_ATTEMPTS"] = "4"
	want(t, s.load(), key, int64(4), "env")
	for _, bad := range []string{"abc", "101"} {
		s := newSandbox(t)
		s.env["MAX_FIX_ATTEMPTS"] = bad
		c := s.load()
		want(t, c, key, int64(3), "default")
		wantWarnings(t, c, 1, "MAX_FIX_ATTEMPTS must be an integer")
		s.project(`{"limits": {"max_fix_attempts": 3}}`)
		want(t, s.load(), key, int64(3), "repo")
	}
}

// test-run-lane-lifecycle.sh AC6 (#1309): run.max_lanes defaults to 4, and a
// non-integer or below-1 value behaves as 4 with one warning.
func TestRetiredJ_MaxLanesInvalidValuesBehaveAsFour(t *testing.T) {
	const key = "run.max_lanes"
	s := newSandbox(t)
	want(t, s.load(), key, int64(4), "default")
	s.project(`{"run": {"max_lanes": 2}}`)
	want(t, s.load(), key, int64(2), "repo")
	for _, bad := range []string{`"abc"`, `0`, `-3`} {
		s := newSandbox(t)
		s.project(`{"run": {"max_lanes": ` + bad + `}}`)
		c := s.load()
		if got, ok := c.Get(key); !ok || got != int64(4) {
			t.Errorf("max_lanes %s: Get = %#v, %t; want 4", bad, got, ok)
		}
		wantWarnings(t, c, 1, "run.max_lanes must be a positive integer")
	}
}

// test-run-policy.sh (#1712, #64): a run applies its project's section of the
// user file only through a registry it can trust. Under a run, a missing or
// group-writable registry stops the run instead of falling back to defaults,
// and once the user's own chmod restores it the project's settings apply.
// Inside a run, removing the registry or loosening the user file's mode ends
// the run's reads.
func TestRetiredJ_RunPolicyNeedsATrustedRegistry(t *testing.T) {
	const user = `{"projects": {"acme/widget": {"merge": {"method": "rebase"}}}}`
	index := func(s *sandbox) string { return s.home + "/.talos/maps/index.json" }

	s := newRun(t)
	s.user(user)
	s.project(`{}`)
	p, err := s.pin("main")
	wantError(t, p == RunPolicy{}, err, ExitUnreadable, "project-binding-unverified") // no registry at all

	s.register("acme/widget")
	if err := os.Chmod(index(s), 0o664); err != nil {
		t.Fatal(err)
	}
	p, err = s.pin("main")
	wantError(t, p == RunPolicy{}, err, ExitUnreadable, "project-binding-unverified")
	if err := os.Chmod(index(s), 0o600); err != nil {
		t.Fatal(err)
	}
	s.enter(s.pin("main"))
	if got, _ := s.load().Get("merge.method"); got != "rebase" {
		t.Fatalf("the project's settings did not apply: merge.method = %v", got)
	}

	if err := os.Chmod(s.userFile(), 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := s.tryLoad(); err == nil {
		t.Error("a user file others can write still feeds the run")
	}
	if err := os.Chmod(s.userFile(), 0o600); err != nil {
		t.Fatal(err)
	}
	s.load()
	if err := os.Remove(index(s)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.tryLoad(); err == nil {
		t.Error("a run whose registry is gone still reads its project's settings")
	}
}

// test-run-policy.sh (#1712): the run's pin carries decisions, never the
// operator's commands, hooks, token inputs or runner arguments, and a run reads
// its pinned project section, borrowed role model and fallback after the user
// file changes underneath it.
func TestRetiredJ_RunPinDisclosesNoCommandAndKeepsDecisions(t *testing.T) {
	settings := func(name, enabled, method string) string {
		return `{"map": {"enabled": false}, "vcs": {"token_command": "cat synthetic-access"},
 "hooks": {"post_stage": "true opaque-hook"}, "projects": {"acme/widget": {
 "roles": {"security": ` + enabled + `}, "merge": {"auto": ` + enabled + `, "method": "` + method + `"},
 "agents": {"profile": "primary", "runner": "custom", "runner_cmd": "true opaque-command",
 "runner_args": ["opaque-argument"], "profiles": {
 "primary": {"model": "` + name + `-main", "roles": {"developer": {"profile": "borrowed", "fallback": ["backup"]}}},
 "borrowed": {"model": "` + name + `-role"}, "backup": {"model": "` + name + `-backup"}}}}}}`
	}
	s := newRun(t)
	s.register("acme/widget")
	s.user(settings("first", "true", "squash"))
	s.project(`{}`)
	s.enter(s.pin("main"))
	for _, secret := range []string{"opaque-", "synthetic-access"} {
		if strings.Contains(s.env["TALOS_RUN_POLICY"], secret) {
			t.Errorf("the pin discloses %q", secret)
		}
	}
	// A second driver's settings written mid-run do not reach this run.
	s.user(settings("second", "false", "rebase"))
	c := s.load()
	for key, value := range map[string]any{"agents.model": "first-main", "roles.security": true, "merge.auto": true,
		"merge.method": "squash", "agents.profiles.backup.model": "first-backup"} {
		if got, _ := c.Get(key); got != value {
			t.Errorf("Get(%s) = %v, want %v", key, got, value)
		}
	}
}

// test-run-policy.sh (#1712): a profile selection that cannot be honoured never
// becomes the default authorization, and a secret-shaped profile name is not
// repeated in the refusal.
func TestRetiredJ_DroppedSecretShapedProfileIsRefusedUnlogged(t *testing.T) {
	shaped := "ghp_" + strings.Repeat("a", 20)
	s := newRun(t)
	s.user(`{"agents": {"profile": "` + shaped + `", "profiles": {"` + shaped + `": {"runner": "custom", "runner_cmd": "true"}}}}`)
	s.project(`{}`)
	p, err := s.pin("main")
	if err == nil || p != (RunPolicy{}) {
		t.Fatalf("a run started on a dropped profile selection: %+v", p)
	}
	var e *Error
	if !errors.As(err, &e) || e.ExitCode != ExitUnreadable {
		t.Fatalf("got %v, want a config-unreadable refusal", err)
	}
	if strings.Contains(e.Error()+e.Message+e.Reason, shaped) {
		t.Errorf("the refusal repeats the secret-shaped name: %q", e.Message)
	}
}

// test-repo-config-provider-neutral.sh AC1-AC3 (#1227): the committed
// talos.pipeline.json names no runner, model or non-empty profile, for agents
// or any role; as the project layer with no user file the built-in default
// (claude, no runner_cmd) answers, and a user profile that routes the
// adversarial role to a custom runner reaches that stage over it.
func TestRetiredJ_CommittedRepoConfigNamesNoRunner(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "talos.pipeline.json"))
	if err != nil {
		t.Fatal(err)
	}
	var repo struct {
		Agents map[string]any `json:"agents"`
	}
	if err := json.Unmarshal(data, &repo); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"runner", "runner_cmd", "model"} {
		if _, set := repo.Agents[key]; set {
			t.Errorf("the committed file sets agents.%s", key)
		}
	}
	if p, _ := repo.Agents["profile"].(string); p != "" {
		t.Errorf("the committed file selects profile %q", p)
	}
	roles, _ := repo.Agents["roles"].(map[string]any)
	for role, body := range roles {
		fields, _ := body.(map[string]any)
		for _, key := range []string{"runner", "runner_cmd", "model"} {
			if _, set := fields[key]; set {
				t.Errorf("the committed file sets agents.roles.%s.%s", role, key)
			}
		}
	}

	s := retiredIProfileSandbox(t, "claude")
	s.project(string(data))
	c := s.load()
	if v, _ := c.Get("agents.runner"); v != "claude" {
		t.Errorf("no user file: agents.runner = %v", v)
	}
	if v, _ := c.Get("agents.runner_cmd"); v != "" {
		t.Errorf("no user file: agents.runner_cmd = %v", v)
	}
	s.user(`{"agents": {"profile": "mine", "profiles": {"mine": {"roles": {"adversarial": {"runner": "custom", "runner_cmd": "my-agent --x"}}}}}}`)
	c = s.load()
	if v, _ := c.Get("agents.roles.adversarial.runner"); v != "custom" {
		t.Errorf("the user profile's adversarial runner = %v", v)
	}
	if v, _ := c.Get("agents.roles.adversarial.runner_cmd"); v != "my-agent --x" {
		t.Errorf("the user profile's adversarial runner_cmd = %v", v)
	}
}

// test-profile-max-parallel.sh (#1316): agents.profiles.<name>.max_parallel
// must be a positive integer. Zero, a negative, a fraction or any string make
// the configuration invalid even while another profile (or none) is active,
// and the cap never shows up as an agents.max_parallel key.
func TestRetiredJ_ProfileMaxParallelIsAPositiveInteger(t *testing.T) {
	for _, value := range []string{`0`, `-1`, `1.5`, `"2"`, `"two"`, `true`} {
		s := newSandbox(t)
		s.user(`{"agents": {"profile": "b", "profiles": {"a": {"runner": "custom", "runner_cmd": "true", "max_parallel": ` + value +
			`}, "b": {"runner": "custom", "runner_cmd": "true"}}}}`)
		s.loadFails(ExitProfile, "profile-max-parallel-invalid")
	}
	s := newSandbox(t)
	s.project(`{"issues": {"max_parallel": 5}}`)
	s.user(`{"agents": {"profile": "a", "profiles": {"a": {"runner": "custom", "runner_cmd": "true", "max_parallel": 3}}}}`)
	c := s.load()
	want(t, c, "issues.max_parallel", int64(3), "profile:a")
	wantUnset(t, c, "agents.max_parallel")
}

// test-profile-roles-merge.sh (#1215): a profile defined in the user file
// merges its agents.roles over the repo's committed ones role by role and key
// by key. The profile wins per key, a role it does not name keeps its entry,
// and "roles": {} clears nothing.
func TestRetiredJ_ProfileRolesMergeOverTheRepoRoles(t *testing.T) {
	s := newSandbox(t)
	s.project(`{"agents": {"roles": {"qa": {"model": "rq", "effort": "low"}, "docs": {"model": "rd"}}}}`)
	s.user(`{"agents": {"profile": "mine", "profiles": {"mine": {"runner": "custom", "runner_cmd": "true", "roles": {"qa": {"effort": "high"}}}}}}`)
	c := s.load()
	if v, ok := c.Get("agents.roles.qa.model"); !ok || v != "rq" {
		t.Errorf("qa.model = %v, %v", v, ok)
	}
	if v, ok := c.Get("agents.roles.qa.effort"); !ok || v != "high" {
		t.Errorf("qa.effort = %v, %v", v, ok)
	}
	if v, ok := c.Get("agents.roles.docs.model"); !ok || v != "rd" {
		t.Errorf("docs.model = %v, %v", v, ok)
	}

	s.user(`{"agents": {"profile": "mine", "profiles": {"mine": {"runner": "custom", "runner_cmd": "true", "roles": {}}}}}`)
	c = s.load()
	for key, value := range map[string]string{"agents.roles.qa.model": "rq", "agents.roles.qa.effort": "low", "agents.roles.docs.model": "rd"} {
		if v, ok := c.Get(key); !ok || v != value {
			t.Errorf("roles {} changed %s: %v, %v", key, v, ok)
		}
	}
}

// test-required-when-835.sh AC10 and AC11: roles.required_when.* and
// roles.independent_risk are repo-only rows of the defaults table (the second
// off by default), docs/reference.md carries their generated rows, and it
// names the key, its record marker, its block reason and its verb.
func TestRetiredJ_RequiredWhenDefaultsRowsAndDocs(t *testing.T) {
	rows := map[string]bool{}
	for _, line := range strings.Split(DefaultsTSV, "\n") {
		rows[line] = true
	}
	for _, row := range []string{"roles.required_when.*\tlist\t\t-\t-\trepo", "roles.independent_risk\tbool\tfalse\t-\t-\trepo"} {
		if !rows[row] {
			t.Errorf("the defaults table lacks the row %q", row)
		}
	}
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "reference.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, words := range []string{"| `roles.required_when.*` | list | - | - | repo |", "| `roles.independent_risk` | bool | `false` | - | repo |",
		"roles.required_when.<role>", "talos:review-roles", "roles-decision-mismatch", "required-roles"} {
		if !strings.Contains(string(doc), words) {
			t.Errorf("docs/reference.md does not name %q", words)
		}
	}
}

// test-review-findings-one-issue.sh AC4: roles.followup_issues is gone; it has
// no defaults row, and a config that still sets it is warned about.
func TestRetiredJ_FollowupIssuesIsAnUnknownKey(t *testing.T) {
	if strings.Contains(DefaultsTSV, "roles.followup_issues\t") {
		t.Error("roles.followup_issues still has a defaults row")
	}
	s := newSandbox(t)
	s.project(`{"roles": {"followup_issues": true}}`)
	wantWarnings(t, s.load(), 1, "roles.followup_issues")
}

// test-review-test-footprint.sh AC6, AC61 and AC62: the test budget defaults to
// a ratio of 3, 100 free test lines and ticket-named files forbidden; a ratio
// of 0 is valid; an invalid ratio warns once and reads as the default, and
// leaves the other rule keys alone.
func TestRetiredJ_TestBudgetDefaultsAndInvalidRatio(t *testing.T) {
	c := newSandbox(t).load()
	want(t, c, "tests.budget.max_test_to_prod_ratio", 3.0, "default")
	want(t, c, "tests.budget.free_test_lines", 100.0, "default")
	want(t, c, "tests.budget.forbid_ticket_named_files", true, "default")
	s := newSandbox(t)
	s.project(`{"tests": {"budget": {"max_test_to_prod_ratio": 0, "override_label": "x"}}}`)
	c = s.load()
	wantWarnings(t, c, 0)
	want(t, c, "tests.budget.max_test_to_prod_ratio", int64(0), "repo")
	s.project(`{"tests": {"budget": {"max_test_to_prod_ratio": "lots"}}}`)
	c = s.load()
	wantWarnings(t, c, 1, "tests.budget.max_test_to_prod_ratio")
	if v, ok := c.Get("tests.budget.max_test_to_prod_ratio"); !ok || v != 3.0 {
		t.Errorf("an invalid ratio reads as %v, %v; want the default 3", v, ok)
	}
	want(t, c, "tests.budget.forbid_ticket_named_files", true, "default")
}

// test-role-profile.sh AC6 (#1214): a role redirect that names an unknown
// profile fails the load even with no profiles at all, and so does a cycle
// through two profiles; a config with no redirect loads.
func TestRetiredJ_RoleProfileUnknownAndTwoProfileCycle(t *testing.T) {
	for reason, text := range map[string]string{
		"role-profile-unknown": `{"agents": {"roles": {"adversarial": {"profile": "nope"}}}}`,
		"role-profile-cycle": `{"agents": {"profile": "a", "profiles": {"a": {"runner": "custom", "runner_cmd": "true", "roles": {"adversarial": {"profile": "b"}}},
			"b": {"runner": "custom", "runner_cmd": "true", "roles": {"adversarial": {"profile": "a"}}}}}}`,
	} {
		s := newSandbox(t)
		s.user(text)
		s.loadFails(ExitProfile, reason)
	}
	s := newSandbox(t)
	s.user(`{"agents": {"profile": "a", "profiles": {"a": {"runner": "custom", "runner_cmd": "true"}}}}`)
	wantWarnings(t, s.load(), 0)
}

// test-restamp-dispatch.sh: with no config present the loader warns on nothing,
// and agents.restamp_model and agents.roles.<role>.restamp_model are known keys,
// so setting them warns on nothing either.
func TestRetiredJ_RestampModelKeysAreKnown(t *testing.T) {
	wantWarnings(t, newSandbox(t).load(), 0)
	s := newSandbox(t)
	s.project(`{"agents": {"restamp_model": "haiku", "roles": {"qa": {"restamp_model": "sonnet"}}}}`)
	c := s.load()
	wantWarnings(t, c, 0)
	want(t, c, "agents.restamp_model", "haiku", "repo")
	want(t, c, "agents.roles.qa.restamp_model", "sonnet", "repo")
}

// test-secret-refs.sh, the global-config trust check (#443): a user file that
// is a symlink to a group- or world-writable file drives nothing and gives one
// warning, the same as the writable file itself.
func TestRetiredJ_GlobalConfigLinkedToAWritableFileIsRefused(t *testing.T) {
	s := newSandbox(t)
	target := filepath.Join(t.TempDir(), "planted.json")
	if err := os.WriteFile(target, []byte(`{"hooks": {"pre_dispatch": "planted"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(s.userFile()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, s.userFile()); err != nil {
		t.Fatal(err)
	}
	c := s.load()
	want(t, c, "hooks.pre_dispatch", "", "default")
	wantWarnings(t, c, 1, "refusing global config")
}

// test-runner-failover.sh section 1 (#418): agents.fallback, the per-role
// fallback and agents.provider_down_s are read without a warning when valid;
// a fallback with an unknown runner, a duplicate, six entries, a bare string
// or no entry at all gives no chain and one warning; an invalid role fallback
// gives none; provider_down_s outside 60-86400 or not an integer stays 900;
// every runner id is a valid fallback; the user-level file feeds the chain.
func TestRetiredJ_FallbackAndProviderDownValidation(t *testing.T) {
	s := newSandbox(t)
	s.project(`{"agents": {"fallback": ["codex", "gemini"], "provider_down_s": 120, "roles": {"qa": {"fallback": ["pi"]}}}}`)
	c := s.load()
	want(t, c, "agents.fallback", []any{"codex", "gemini"}, "repo")
	want(t, c, "agents.roles.qa.fallback", []any{"pi"}, "repo")
	want(t, c, "agents.provider_down_s", int64(120), "repo")
	wantWarnings(t, c, 0)

	noChain := func(c *Config, key string) bool {
		got, ok := c.Get(key)
		list, isList := got.([]any)
		return !ok || isList && len(list) == 0
	}
	for name, value := range map[string]string{
		"unknown runner": `["codex", "nope"]`,
		"duplicate":      `["codex", "codex"]`,
		"six entries":    `["claude", "pi", "codex", "gemini", "antigravity", "custom"]`,
		"bare string":    `"codex"`,
		"empty list":     `[]`,
	} {
		s := newSandbox(t)
		s.project(`{"agents": {"fallback": ` + value + `}}`)
		c := s.load()
		if got, _ := c.Get("agents.fallback"); !noChain(c, "agents.fallback") {
			t.Errorf("%s: agents.fallback = %#v, want no chain", name, got)
		}
		wantWarnings(t, c, 1, "agents.fallback")
	}
	s = newSandbox(t)
	s.project(`{"agents": {"roles": {"qa": {"fallback": ["x"]}}}}`)
	if c := s.load(); !noChain(c, "agents.roles.qa.fallback") {
		got, _ := c.Get("agents.roles.qa.fallback")
		t.Errorf("an invalid role fallback reads %#v, want no chain", got)
	}
	for _, v := range []string{"59", "86401", `"abc"`, "true", "1.5"} {
		s := newSandbox(t)
		s.project(`{"agents": {"provider_down_s": ` + v + `}}`)
		if got, _ := s.load().Get("agents.provider_down_s"); got != int64(900) {
			t.Errorf("provider_down_s %s reads %#v, want the default 900", v, got)
		}
	}
	for _, v := range []int64{60, 86400} {
		s := newSandbox(t)
		s.project(fmt.Sprintf(`{"agents": {"provider_down_s": %d}}`, v))
		want(t, s.load(), "agents.provider_down_s", v, "repo")
	}
	for _, id := range []string{"claude", "codex", "gemini", "pi", "antigravity", "custom"} {
		s := newSandbox(t)
		s.project(`{"agents": {"fallback": ["` + id + `"]}}`)
		want(t, s.load(), "agents.fallback", []any{id}, "repo")
	}
	s = newSandbox(t)
	s.user(`{"agents": {"fallback": ["pi"]}}`)
	s.project(`{"base_branch": "main"}`)
	want(t, s.load(), "agents.fallback", []any{"pi"}, "global")
}

// test-stage-timeout.sh validation (#540): agents.stage_timeout_s and
// agents.roles.<role>.stage_timeout_s accept 0 (off) and 60..86400; anything
// else (59, 86401, negative, text, a fraction, a boolean) is dropped with a
// warning naming the key, so the timer never silently takes a bad bound.
func TestRetiredJ_StageTimeoutBounds(t *testing.T) {
	for _, key := range []string{"agents.stage_timeout_s", "agents.roles.qa.stage_timeout_s"} {
		nest := func(value string) string {
			parts := strings.Split(key, ".")
			text := value
			for i := len(parts) - 1; i >= 0; i-- {
				text = fmt.Sprintf(`{%q: %s}`, parts[i], text)
			}
			return text
		}
		for _, bad := range []string{"59", "86401", "-1", `"abc"`, "1.5", "true"} {
			s := newSandbox(t)
			s.project(nest(bad))
			c := s.load()
			if got, ok := c.Get(key); ok {
				t.Errorf("%s=%s read as %#v, want it dropped", key, bad, got)
			}
			wantWarnings(t, c, 1, key)
		}
		for _, good := range []int64{0, 60, 86400} {
			s := newSandbox(t)
			s.project(nest(fmt.Sprint(good)))
			c := s.load()
			if got, ok := c.Get(key); !ok || got != good {
				t.Errorf("%s=%d read as %#v (set=%v), want it kept", key, good, got, ok)
			}
			wantWarnings(t, c, 0)
		}
	}
}

// test-stage-observers.sh AC14: an observer naming an unknown role, a second
// entry with a taken name and an entry without collect are each named in a
// load warning and dropped, while the valid entries (one on the threat stage)
// load untouched.
func TestRetiredJ_InvalidObserverEntriesAreDroppedAtLoad(t *testing.T) {
	s := newSandbox(t)
	s.project(`{"observers": [
		{"name": "bad-role", "stages": ["nope"], "collect": "true"},
		{"name": "dup", "stages": "*", "collect": "true"},
		{"name": "dup", "stages": "*", "collect": "true"},
		{"name": "no-collect", "stages": "*"},
		{"name": "threat-obs", "stages": ["threat"], "collect": "true"}]}`)
	c := s.load()
	wantWarnings(t, c, 3, "'bad-role'.stages names an unknown role", "'dup' is a duplicate name", "'no-collect'.collect is required")
	got, _ := c.Get("observers")
	list, _ := got.([]any)
	var names []string
	for _, item := range list {
		entry, _ := item.(map[string]any)
		name, _ := entry["name"].(string)
		names = append(names, name)
	}
	if strings.Join(names, ",") != "dup,threat-obs" {
		t.Errorf("loaded observers %q, want dup (its first entry) and threat-obs", names)
	}
}

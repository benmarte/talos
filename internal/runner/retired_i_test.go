package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// the runner (tests/retired-audit.tsv names each one), with the same inputs
// and expected outcomes.

// test-checkpoint-baseline-1116.sh AC6 (#1116): a provider failover saves the
// work of the roles that edit files, developer and docs, before the next
// runner starts; a reviewing role edits nothing and gets no checkpoint.
func TestRetiredIFailoverCheckpointsOnlyWritingRoles(t *testing.T) {
	for role, want := range map[string]int{"developer": 1, "docs": 1, "reviewer": 0, "qa": 0, "security": 0} {
		h := newHarness(t)
		h.write(".claude/agents/"+role+".md", "---\nname: "+role+"\n---\nYou are the "+role+".\n")
		h.runner.Config.Agents = Agents{Runner: Claude, Model: "opus", Fallback: []string{"codex"}}
		saved := 0
		h.runner.Checkpoint = func(context.Context, Checkpoint) error {
			saved++
			return nil
		}
		h.fake("claude", fake{Exit: 1, Stderr: "claude died\n",
			Stdout: `{"type":"result","result":"API Error: 429 {}","usage":{"input_tokens":5,"output_tokens":0}}`})
		req := h.request()
		req.Role = role
		if result := h.run(req); len(result.Attempts) != 2 {
			t.Fatalf("%s: %d attempts, want the failover", role, len(result.Attempts))
		}
		if saved != want {
			t.Errorf("%s: %d checkpoints, want %d", role, saved, want)
		}
	}
}

// retiredIRequest is the harness request with the Claude and XDG homes of the
// child pointed at throwaway directories too.
func retiredIRequest(t *testing.T, h *harness, role string) Request {
	t.Helper()
	req := h.request()
	req.Role = role
	req.Env = slices.Clone(req.Env)
	for _, name := range []string{"TALOS_HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		req.Env = append(req.Env, name+"="+t.TempDir())
	}
	return req
}

// test-claude-hook-neutralise.sh (#750): a claude stage of every role starts
// claude with CMUX_CLAUDE_HOOKS_DISABLED=1, so a terminal wrapper's permission
// hook cannot stall it; a value the caller set (0, empty) reaches claude as it
// is; the variable is the child's alone and a custom runner never sees it.
func TestRetiredIClaudeStageDisablesTerminalHooks(t *testing.T) {
	const name = "CMUX_CLAUDE_HOOKS_DISABLED"
	for _, role := range []string{"validator", "pm", "developer", "qa", "reviewer", "security", "adversarial", "docs", "planner"} {
		h := newHarness(t)
		h.write(".claude/agents/"+role+".md", "---\nname: "+role+"\n---\nYou are the "+role+".\n")
		h.runner.Config.Agents = Agents{Runner: Claude}
		h.fake("claude", fake{Stdout: `{"type":"result","result":"Done.","usage":{"input_tokens":1,"output_tokens":2}}`})
		req := retiredIRequest(t, h, role)
		h.run(req)
		if got, set := lookupEnv(h.calls("claude")[0].Env, name); !set || got != "1" {
			t.Errorf("AC1 %s: %s=%q (set %v), want 1", role, name, got, set)
		}
		if _, set := lookupEnv(req.Env, name); set {
			t.Errorf("AC3 %s: the caller's environment gained %s", role, name)
		}
	}
	for _, value := range []string{"0", ""} {
		h := newHarness(t)
		h.runner.Config.Agents = Agents{Runner: Claude}
		h.fake("claude", fake{Stdout: `{"type":"result","result":"Done.","usage":{"input_tokens":1,"output_tokens":2}}`})
		req := retiredIRequest(t, h, "developer")
		req.Env = append(req.Env, name+"="+value)
		h.run(req)
		if got, set := lookupEnv(h.calls("claude")[0].Env, name); !set || got != value {
			t.Errorf("AC2 caller value %q: claude saw %q (set %v)", value, got, set)
		}
	}
	h := newHarness(t)
	h.runner.Config.Agents = Agents{Runner: Custom, RunnerCmd: `custom-agent "$TALOS_ROLE"`}
	h.run(retiredIRequest(t, h, "developer"))
	if got, set := lookupEnv(h.calls("custom-agent")[0].Env, name); set {
		t.Errorf("AC3 a custom runner saw %s=%q", name, got)
	}
}

// retiredIAllowed runs one claude stage of role and returns the words of its
// --allowedTools list, the whole argv and what the stage warned.
func retiredIAllowed(t *testing.T, role string, agents Agents) (allowed, argv []string, warned string) {
	t.Helper()
	h := newHarness(t)
	h.write(".claude/agents/"+role+".md", "---\nname: "+role+"\n---\nYou are the "+role+".\n")
	h.runner.Verify = []string{"bash tests/test-greet.sh", "npm test"}
	agents.Runner = Claude
	h.runner.Config.Agents = agents
	h.fake("claude", fake{Stdout: `{"type":"result","result":"Done.","usage":{"input_tokens":1,"output_tokens":2}}`})
	h.run(retiredIRequest(t, h, role))
	argv = h.calls("claude")[0].Args
	at := slices.Index(argv, "--allowedTools")
	if at < 0 {
		t.Fatalf("%s: no --allowedTools in %q", role, argv)
	}
	for _, word := range argv[at+1:] {
		if strings.HasPrefix(word, "--") {
			break
		}
		allowed = append(allowed, word)
	}
	return allowed, argv, h.err.String()
}

// test-claude-permissions.sh (#580, #1164): a headless claude stage gets a
// scoped allowlist per role. Every role but scorer reads git without writing
// it (git branch only bare or listing, never a prefix rule that allows -D);
// developer alone has all of git; developer and docs edit; developer, qa and
// validator run the verify commands; scorer has only Read, Glob and Grep. A
// role's claude_allowed_tools replaces the global list, an entry that is no
// permission rule is dropped with a warning, no permission mode is passed
// unless set, permissions are never skipped and `--` ends the options.
func TestRetiredIClaudeAllowlistPerRole(t *testing.T) {
	gitRead := []string{"Read", "Glob", "Grep", "Bash(git status:*)", "Bash(git diff:*)", "Bash(git log:*)", "Bash(git show:*)",
		"Bash(git rev-parse:*)", "Bash(git ls-files:*)", "Bash(git branch)"}
	verify := []string{"Bash(bash tests/test-greet.sh:*)", "Bash(npm test:*)"}
	for _, c := range []struct {
		role         string
		has, hasNot  []string
		verify, edit bool
	}{
		{role: "validator", verify: true, hasNot: []string{"Bash(git:*)"}},
		{role: "developer", verify: true, edit: true, has: []string{"Bash(git:*)"}},
		{role: "qa", verify: true, hasNot: []string{"Bash(git:*)"}},
		{role: "docs", edit: true, hasNot: []string{"Bash(git:*)"}},
		{role: "reviewer", hasNot: []string{"Bash(git:*)"}},
		{role: "security", hasNot: []string{"Bash(git:*)"}},
		{role: "adversarial", hasNot: []string{"Bash(git:*)"}},
		{role: "pm", hasNot: []string{"Bash(git:*)"}},
	} {
		allowed, argv, _ := retiredIAllowed(t, c.role, Agents{})
		want := append(slices.Clone(gitRead), c.has...)
		unwanted := append([]string{"Bash(git branch:*)"}, c.hasNot...)
		if c.verify {
			want = append(want, verify...)
		} else {
			unwanted = append(unwanted, verify...)
		}
		if c.edit {
			want = append(want, "Edit", "Write")
		} else {
			unwanted = append(unwanted, "Edit", "Write")
		}
		for _, rule := range want {
			if !slices.Contains(allowed, rule) {
				t.Errorf("%s: allowlist lacks %q: %q", c.role, rule, allowed)
			}
		}
		for _, rule := range unwanted {
			if slices.Contains(allowed, rule) {
				t.Errorf("%s: allowlist holds %q: %q", c.role, rule, allowed)
			}
		}
		if slices.Contains(argv, "--permission-mode") || slices.Contains(argv, "--dangerously-skip-permissions") || argv[len(argv)-1] != "--" {
			t.Errorf("%s: argv %q", c.role, argv)
		}
	}

	allowed, _, _ := retiredIAllowed(t, "scorer", Agents{Roles: map[string]Role{"scorer": {ClaudeAllowedTools: []string{"Bash(mine:*)"}}}})
	if !slices.Equal(allowed, []string{"Read", "Glob", "Grep", "Bash(mine:*)"}) {
		t.Errorf("scorer: allowlist %q, want only Read, Glob, Grep and its own rule", allowed)
	}

	global := Agents{ClaudeAllowedTools: []string{"Bash(npm run lint:*)", "Edit(docs/**)"},
		Roles: map[string]Role{"qa": {ClaudeAllowedTools: []string{"Bash(make e2e:*)"}}}}
	if allowed, _, _ := retiredIAllowed(t, "developer", global); !slices.Contains(allowed, "Bash(npm run lint:*)") || !slices.Contains(allowed, "Edit(docs/**)") || !slices.Contains(allowed, "Bash(git status:*)") {
		t.Errorf("config: the global list is not added to the defaults: %q", allowed)
	}
	if allowed, _, _ := retiredIAllowed(t, "qa", global); !slices.Contains(allowed, "Bash(make e2e:*)") || slices.Contains(allowed, "Bash(npm run lint:*)") {
		t.Errorf("config: the role list does not replace the global one: %q", allowed)
	}

	bad := Agents{ClaudeAllowedTools: []string{"--dangerously-skip-permissions", "Bash(ok:*)", "Bash(unbalanced", "Edit)(x"}}
	allowed, argv, warned := retiredIAllowed(t, "developer", bad)
	if !slices.Contains(allowed, "Bash(ok:*)") || slices.Contains(argv, "--dangerously-skip-permissions") ||
		strings.Contains(strings.Join(argv, " "), "unbalanced") || strings.Contains(strings.Join(argv, " "), "Edit)(x") {
		t.Errorf("config: bad entries passed or the good one dropped: %q", argv)
	}
	if !strings.Contains(warned, "claude_allowed_tools") {
		t.Errorf("config: a dropped entry is not warned about: %q", warned)
	}
}

// retiredIAllows reports whether a Bash rule of the list permits command, as
// claude reads them: Bash(<prefix>:*) is a word prefix, Bash(<command>) exact.
func retiredIAllows(rules []string, command string) bool {
	for _, rule := range rules {
		inner, ok := strings.CutPrefix(rule, "Bash(")
		if !ok || !strings.HasSuffix(inner, ")") {
			continue
		}
		inner = strings.TrimSuffix(inner, ")")
		if prefix, ok := strings.CutSuffix(inner, ":*"); ok {
			if command == prefix || strings.HasPrefix(command, prefix+" ") {
				return true
			}
		} else if command == inner {
			return true
		}
	}
	return false
}

// retiredIInstructedGit is every git command a role profile tells its role to
// run: each backticked span that starts `git ` and each `git ...` line of a
// fenced block, outside a sentence that forbids it.
func retiredIInstructedGit(text string) []string {
	if rest, ok := strings.CutPrefix(text, "---\n"); ok {
		if _, body, ok := strings.Cut(rest, "\n---\n"); ok {
			text = body
		}
	}
	var found, prose []string
	fenced := false
	for line := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "```"):
			fenced = !fenced
		case fenced:
			if strings.HasPrefix(trimmed, "git ") {
				found = append(found, trimmed)
			}
		default:
			prose = append(prose, line)
		}
	}
	forbids := regexp.MustCompile(`(?i)\b(never|do not|don.t|must not)\b`)
	span := regexp.MustCompile("`([^`]+)`")
	sentenceEnd := regexp.MustCompile(`[.!?]\s+`)
	for _, para := range regexp.MustCompile(`\n[ \t]*\n`).Split(strings.Join(prose, "\n"), -1) {
		var spans []string
		flat := span.ReplaceAllStringFunc(para, func(s string) string {
			spans = append(spans, strings.Join(strings.Fields(strings.Trim(s, "`")), " "))
			return fmt.Sprintf("\x00%d\x00", len(spans)-1)
		})
		flat = strings.Join(strings.Fields(flat), " ")
		for _, sentence := range sentenceEnd.Split(flat, -1) {
			if forbids.MatchString(sentence) {
				continue
			}
			for _, m := range regexp.MustCompile("\x00(\\d+)\x00").FindAllStringSubmatch(sentence, -1) {
				var i int
				fmt.Sscan(m[1], &i)
				if strings.HasPrefix(spans[i], "git ") {
					found = append(found, spans[i])
				}
			}
		}
	}
	return found
}

// test-claude-permissions.sh AC1-AC3 (#607, #1164): no role but developer has
// a rule that allows a git write, and every git command a shipped role
// profile instructs is one its allowlist permits.
func TestRetiredIClaudeAllowlistRefusesGitWrites(t *testing.T) {
	if got := retiredIInstructedGit("Then run `git push --force` to publish, and `bash x.sh`.\n\nIMPORTANT: never run `git checkout`, `git switch`, or\n`git pull` in your working directory.\n"); !slices.Equal(got, []string{"git push --force"}) {
		t.Fatalf("AC3 the reader: %q", got)
	}
	writes := []string{"git add docs/reference.md", "git add -A", "git add -f .env", "git commit -m docs", "git commit --no-verify -m docs",
		"git commit --amend", "git push", "git push origin HEAD", "git push --force", "git push -f",
		"git push --force-with-lease", "git push origin HEAD --force", "git push origin +HEAD", "git push origin main",
		"git push origin HEAD:main", "git push --delete origin main", "git reset --hard origin/main",
		"git checkout main", "git switch main", "git rebase main", "git branch -D main"}
	for _, role := range []string{"docs", "qa", "reviewer", "security", "validator", "pm", "adversarial", "planner"} {
		allowed, _, _ := retiredIAllowed(t, role, Agents{})
		for _, command := range writes {
			if retiredIAllows(allowed, command) {
				t.Errorf("AC1/AC2 %s may run %q", role, command)
			}
		}
	}
	profiles, err := filepath.Glob("../../agents/*.md")
	if err != nil || len(profiles) == 0 {
		t.Fatalf("no shipped role profiles: %v", err)
	}
	for _, path := range profiles {
		role := strings.TrimSuffix(filepath.Base(path), ".md")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		allowed, _, _ := retiredIAllowed(t, role, Agents{})
		for _, command := range retiredIInstructedGit(string(data)) {
			if !retiredIAllows(allowed, command) {
				t.Errorf("AC3 %s: its profile instructs %q, which its allowlist refuses", role, command)
			}
		}
	}
}

// retiredIEffort runs one claude stage of role and returns the argv words
// before `--`, how many effort flags they hold, and the attempt's effort.
func retiredIEffort(t *testing.T, role string, restamp bool, agents Agents) (argv []string, flags int, recorded string) {
	t.Helper()
	h := newHarness(t)
	h.write(".claude/agents/"+role+".md", "---\nname: "+role+"\n---\nYou are the "+role+".\n")
	agents.Runner = Claude
	h.runner.Config.Agents = agents
	h.fake("claude", fake{Stdout: `{"type":"result","result":"Done.","usage":{"input_tokens":1,"output_tokens":2}}`})
	req := retiredIRequest(t, h, role)
	req.Restamp = restamp
	result := h.run(req)
	argv = h.calls("claude")[0].Args
	if end := slices.Index(argv, "--"); end >= 0 {
		argv = argv[:end]
	} else {
		t.Fatalf("no -- in %q", argv)
	}
	for _, word := range argv {
		if word == "--effort" || strings.HasPrefix(word, "--effort=") {
			flags++
		}
	}
	return argv, flags, result.Attempts[len(result.Attempts)-1].Effort
}

// test-claude-runner-effort.sh AC1-AC5, AC7 (#1132): the claude runner passes
// the resolved effort once, before `--`: the role's over the global one,
// nothing when none is set, a runner_args --effort in either form instead of
// the configured one, the re-stamp effort (role, then global) on a re-stamp,
// and never a value outside low, medium, high and max.
func TestRetiredIClaudeRunnerEffort(t *testing.T) {
	pair := func(argv []string, effort string) bool {
		i := slices.Index(argv, "--effort")
		return i >= 0 && i+1 < len(argv) && argv[i+1] == effort
	}
	for _, c := range []struct {
		name    string
		role    string
		restamp bool
		agents  Agents
		want    string
	}{
		{"AC1 role effort", "developer", false, Agents{Roles: map[string]Role{"developer": {Effort: "high"}}}, "high"},
		{"AC2 global effort", "developer", false, Agents{Effort: "low"}, "low"},
		{"AC2 role wins", "developer", false, Agents{Effort: "low", Roles: map[string]Role{"developer": {Effort: "max"}}}, "max"},
		{"AC2 medium", "developer", false, Agents{Effort: "medium"}, "medium"},
		{"AC5 role restamp effort", "docs", true, Agents{Roles: map[string]Role{"docs": {Effort: "high", RestampEffort: "low"}}}, "low"},
		{"AC5 role effort without restamp", "docs", false, Agents{Roles: map[string]Role{"docs": {Effort: "high", RestampEffort: "low"}}}, "high"},
		{"AC5 global restamp effort", "docs", true, Agents{RestampEffort: "medium", Roles: map[string]Role{"docs": {Model: "opus"}}}, "medium"},
		{"AC5 global restamp, no roles", "docs", true, Agents{RestampEffort: "medium"}, "medium"},
		{"AC5 no restamp key", "docs", true, Agents{Roles: map[string]Role{"docs": {Effort: "high"}}}, "high"},
	} {
		argv, flags, recorded := retiredIEffort(t, c.role, c.restamp, c.agents)
		if flags != 1 || !pair(argv, c.want) || recorded != c.want {
			t.Errorf("%s: %d effort flags in %q, recorded %q, want --effort %s", c.name, flags, argv, recorded, c.want)
		}
	}
	if argv, flags, recorded := retiredIEffort(t, "developer", false, Agents{}); flags != 0 || recorded != "" {
		t.Errorf("AC3 no effort configured: %q, recorded %q", argv, recorded)
	}
	if argv, flags, recorded := retiredIEffort(t, "developer", false, Agents{Effort: "low", RunnerArgs: []string{"--effort", "max"}}); flags != 1 || !pair(argv, "max") || recorded != "max" {
		t.Errorf("AC4 runner_args --effort max: %q, recorded %q", argv, recorded)
	}
	if argv, flags, recorded := retiredIEffort(t, "developer", false, Agents{Effort: "low", RunnerArgs: []string{"--effort=high"}}); flags != 1 || !slices.Contains(argv, "--effort=high") || recorded != "high" {
		t.Errorf("AC4 runner_args --effort=high: %q, recorded %q", argv, recorded)
	}
	if argv, flags, _ := retiredIEffort(t, "developer", false, Agents{Effort: "low", RunnerArgs: []string{"--effort", "xhigh"}}); flags != 1 || !pair(argv, "xhigh") {
		t.Errorf("AC4 runner_args --effort xhigh is duplicated: %q", argv)
	}
	if argv, flags, recorded := retiredIEffort(t, "developer", false, Agents{Effort: "turbo"}); flags != 0 || recorded != "" {
		t.Errorf("AC7 an invalid effort was passed: %q, recorded %q", argv, recorded)
	}
}

// test-claude-runner-effort.sh AC6 (#1132): a failover entry brings its own
// effort: a profile entry its profile's, kept on a re-stamp too, and a bare
// runner entry the plain run's, never the previous profile's.
// test-per-role-runner.sh: agents.roles.<role> overrides runner, runner_cmd,
// model and effort for that role alone; every other role keeps the global
// value, and an unset value at both levels stays empty.
func TestRetiredIPerRoleRunnerResolution(t *testing.T) {
	cfg, err := ResolveConfig(connectionConfig(t, "", `{"agents":{"runner":"codex","runner_cmd":"global-cmd","model":"haiku-global","effort":"medium",
		"roles":{"qa":{"runner":"custom","runner_cmd":"role-cmd","effort":"low"},"reviewer":{"model":"opus-role"},"developer":{"runner":"claude"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	for role, want := range map[string]Connection{
		"qa":        {Runner: Custom, Command: "role-cmd", Model: "haiku-global", Effort: "low"},
		"reviewer":  {Runner: Codex, Model: "opus-role", Effort: "medium"},
		"developer": {Runner: Claude, Model: "haiku-global", Effort: "medium"},
		"security":  {Runner: Codex, Model: "haiku-global", Effort: "medium"},
	} {
		got, err := cfg.Primary(role, false)
		if err != nil || got.Runner != want.Runner || got.Model != want.Model || got.Effort != want.Effort ||
			want.Runner == Custom && got.Command != want.Command {
			t.Errorf("%s: %+v, %v; want runner=%s cmd=%s model=%s effort=%s", role, got, err, want.Runner, want.Command, want.Model, want.Effort)
		}
	}
	bare, err := ResolveConfig(connectionConfig(t, "", `{}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := bare.Primary("qa", false); err != nil || got.Runner != Claude || got.Model != "" || got.Effort != "" {
		t.Errorf("no config: %+v, %v", got, err)
	}
}

func TestRetiredIFailoverEntriesBringTheirOwnEffort(t *testing.T) {
	cfg, err := ResolveConfig(connectionConfig(t, "", `{"agents":{"runner":"codex","effort":"low","fallback":["alt","claude"],
		"profiles":{"alt":{"runner":"claude","effort":"max"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, restamp := range []bool{false, true} {
		primary, err := cfg.Primary("developer", restamp)
		if err != nil {
			t.Fatal(err)
		}
		chain, _ := cfg.Fallbacks("developer", primary)
		if len(chain) != 2 || chain[0].Account() != "profile:alt:claude" || chain[0].Effort != "max" ||
			chain[1].Account() != "bare:claude" || chain[1].Effort != "low" {
			t.Errorf("restamp %v: chain %+v", restamp, chain)
		}
	}
}

// test-claude-runner-model.sh (#668): the claude runner passes the resolved
// model once, before `--`: the role's over the global one, an alias or a full
// ID unchanged, a runner_args --model in either form instead, and nothing when
// no model is set or the model holds a space or a control character.
func TestRetiredIClaudeRunnerModel(t *testing.T) {
	run := func(agents Agents) (argv []string, flags int, recorded string) {
		t.Helper()
		h := newHarness(t)
		agents.Runner = Claude
		h.runner.Config.Agents = agents
		h.fake("claude", fake{Stdout: `{"type":"result","result":"Done.","usage":{"input_tokens":1,"output_tokens":2}}`})
		result := h.run(retiredIRequest(t, h, "developer"))
		argv = h.calls("claude")[0].Args
		argv = argv[:slices.Index(argv, "--")]
		for _, word := range argv {
			if word == "--model" || strings.HasPrefix(word, "--model=") {
				flags++
			}
		}
		return argv, flags, result.Attempts[0].Model
	}
	pair := func(argv []string, model string) bool {
		i := slices.Index(argv, "--model")
		return i >= 0 && i+1 < len(argv) && argv[i+1] == model
	}
	for _, c := range []struct {
		name   string
		agents Agents
		want   string
	}{
		{"AC1 role model", Agents{Roles: map[string]Role{"developer": {Model: "opus"}}}, "opus"},
		{"AC2 global model", Agents{Model: "sonnet"}, "sonnet"},
		{"AC2 role wins", Agents{Model: "sonnet", Roles: map[string]Role{"developer": {Model: "opus"}}}, "opus"},
		{"AC3 full ID", Agents{Model: "claude-opus-4-1"}, "claude-opus-4-1"},
		{"AC4 runner_args wins", Agents{Model: "opus", RunnerArgs: []string{"--model", "haiku"}}, "haiku"},
	} {
		argv, flags, recorded := run(c.agents)
		if flags != 1 || !pair(argv, c.want) || recorded != c.want {
			t.Errorf("%s: %d model flags in %q, recorded %q, want --model %s", c.name, flags, argv, recorded, c.want)
		}
	}
	if argv, flags, recorded := run(Agents{Model: "opus", RunnerArgs: []string{"--model=haiku"}}); flags != 1 || !slices.Contains(argv, "--model=haiku") || recorded != "haiku" {
		t.Errorf("AC4 runner_args --model=haiku: %q, recorded %q", argv, recorded)
	}
	for _, model := range []string{"", "opus 4", "opus\x01"} {
		if argv, flags, _ := run(Agents{Model: model}); flags != 0 {
			t.Errorf("AC5/AC6 model %q was passed: %q", model, argv)
		}
	}
}

// test-context-window.sh AC1-AC3 (#1225): agents.context_window reaches a
// claude stage as CLAUDE_CODE_AUTO_COMPACT_WINDOW, a role's own value wins for
// that role only, and with the key unset no such variable is added.
func TestRetiredIContextWindowCapsAutoCompact(t *testing.T) {
	window := func(role string, agents Agents) (string, bool) {
		t.Helper()
		h := newHarness(t)
		h.write(".claude/agents/"+role+".md", "---\nname: "+role+"\n---\nYou are the "+role+".\n")
		agents.Runner = Claude
		h.runner.Config.Agents = agents
		h.fake("claude", fake{Stdout: `{"type":"result","result":"Done.","usage":{"input_tokens":1,"output_tokens":2}}`})
		h.run(retiredIRequest(t, h, role))
		return lookupEnv(h.calls("claude")[0].Env, "CLAUDE_CODE_AUTO_COMPACT_WINDOW")
	}
	if got, set := window("developer", Agents{ContextWindow: 64000}); !set || got != "64000" {
		t.Errorf("AC1 global window: %q (set %v)", got, set)
	}
	roles := Agents{ContextWindow: 64000, Roles: map[string]Role{"qa": {ContextWindow: 32000}}}
	if got, _ := window("qa", roles); got != "32000" {
		t.Errorf("AC2 the role's window: %q", got)
	}
	if got, _ := window("developer", roles); got != "64000" {
		t.Errorf("AC2 another role keeps the global window: %q", got)
	}
	if got, set := window("developer", Agents{}); set {
		t.Errorf("AC3 unset key added a window: %q", got)
	}
}

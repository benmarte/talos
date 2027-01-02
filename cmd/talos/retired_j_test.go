package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos"
	"github.com/benmarte/talos/internal/criteria"
	"github.com/benmarte/talos/internal/events"
)

// test-profile-model-from.sh AC7 (#1216): agents --resolve-roles shows the
// model a loopback agents.model_from answers as model=auto(<id>), picking the
// first id model_match accepts.
func TestRetiredJ_ResolveRolesShowsTheGatewayModel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"small"},{"id":"qwen-coder"}]}`)
	}))
	defer server.Close()
	offlineProject(t, `{"agents":{"runner":"custom","runner_cmd":"agent","model":"auto","model_from":"`+server.URL+`/v1/models","model_match":"coder$"}}`)
	got := invoke(t, 0, "agents", "--resolve-roles", "developer")
	if !strings.Contains(got, "model=auto(qwen-coder)") {
		t.Fatalf("resolve-roles: %q", got)
	}
}

// test-quality-service.sh: the quality wakeup units. launchd: the label is the
// file stem, a calendar interval at the hour and minute, umask 077, no
// KeepAlive. systemd: a persistent OnCalendar timer wanted by timers.target and
// a oneshot service with umask 077 whose % is escaped. Both run `quality due`
// from the checkout with only PATH (absolute, system dirs) and TALOS_HOME, and
// write private files. A failed first enable leaves no unit; a failed stop
// keeps the unit so the stop can be retried.
func TestRetiredJ_QualityWakeupUnits(t *testing.T) {
	ctx := t.Context()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "repo 50%")
			home, user := t.TempDir(), t.TempDir()
			timer, err := qualityUnits(platform, root, home, user, "")
			if err != nil {
				t.Fatal(err)
			}
			var calls []string
			timer.exec = func(_ context.Context, program string, args ...string) error {
				calls = append(calls, program+" "+strings.Join(args, " "))
				return nil
			}
			if err := timer.change(ctx, "09:05"); err != nil {
				t.Fatal(err)
			}
			for _, file := range timer.paths {
				info, err := os.Stat(file)
				if err != nil || info.Mode().Perm()&0o077 != 0 {
					t.Errorf("%s: %v mode %v", file, err, info.Mode())
				}
			}
			first, _ := os.ReadFile(timer.paths[0])
			text := string(first)
			if platform == "darwin" {
				label := strings.TrimSuffix(filepath.Base(timer.paths[0]), ".plist")
				for _, want := range []string{"<key>Label</key><string>" + label + "</string>",
					"<key>StartCalendarInterval</key><dict><key>Hour</key><integer>9</integer><key>Minute</key><integer>5</integer></dict>",
					"<key>Umask</key><integer>63</integer>", "<string>quality</string><string>due</string>",
					"<key>WorkingDirectory</key><string>" + root + "</string>", "<key>TALOS_HOME</key><string>" + home + "</string>"} {
					if !strings.Contains(text, want) {
						t.Errorf("plist lacks %q:\n%s", want, text)
					}
				}
				// Label, ProgramArguments, WorkingDirectory, EnvironmentVariables,
				// PATH, TALOS_HOME, StartCalendarInterval, Hour, Minute, Umask.
				if strings.Contains(text, "KeepAlive") || strings.Count(text, "<key>") != 10 {
					t.Errorf("plist keys:\n%s", text)
				}
			} else {
				service, _ := os.ReadFile(timer.paths[1])
				for _, want := range []string{"OnCalendar=*-*-* 09:05:00", "Persistent=true", "WantedBy=timers.target"} {
					if !strings.Contains(text, want) {
						t.Errorf("timer lacks %q:\n%s", want, text)
					}
				}
				for _, want := range []string{"Type=oneshot", "UMask=0077", "WorkingDirectory=" + strings.ReplaceAll(root, "%", "%%"),
					`Environment="TALOS_HOME=` + home + `"`, " quality due\n"} {
					if !strings.Contains(string(service), want) {
						t.Errorf("service lacks %q:\n%s", want, service)
					}
				}
				if strings.Count(string(service), "Environment=") != 2 || strings.Contains(strings.ReplaceAll(string(service), "%%", ""), "%") {
					t.Errorf("service environment or escaping:\n%s", service)
				}
				text = string(service)
			}
			m := regexp.MustCompile(`PATH(?:</key><string>|=)([^<"]*)`).FindStringSubmatch(text)
			if m == nil {
				t.Fatalf("no PATH in\n%s", text)
			}
			path := m[1]
			dirs := strings.Split(path, ":")
			if !slices.Contains(dirs, "/usr/bin") || !slices.Contains(dirs, "/bin") || slices.Contains(dirs, filepath.Dir(exe)) {
				t.Errorf("PATH %q", path)
			}
			for _, dir := range dirs {
				if !filepath.IsAbs(dir) {
					t.Errorf("PATH entry %q is relative", dir)
				}
			}

			// A failed stop keeps the unit; a later stop removes it.
			timer.exec = func(context.Context, string, ...string) error { return errors.New("manager refused") }
			if err := timer.change(ctx, ""); err == nil {
				t.Error("a refused stop was reported as done")
			}
			if _, err := os.Stat(timer.paths[0]); err != nil {
				t.Errorf("a refused stop removed the unit: %v", err)
			}
			timer.exec = func(context.Context, string, ...string) error { return nil }
			if err := timer.change(ctx, ""); err != nil {
				t.Fatal(err)
			}

			// A refused first enable leaves nothing that could run at login.
			timer.exec = func(_ context.Context, _ string, args ...string) error {
				if args[0] == "bootstrap" || slices.Contains(args, "enable") || slices.Contains(args, "restart") {
					return errors.New("manager refused")
				}
				return nil
			}
			if err := timer.change(ctx, "09:05"); err == nil {
				t.Error("a refused enable was accepted")
			}
			for _, file := range timer.paths {
				if _, err := os.Stat(file); !os.IsNotExist(err) {
					t.Errorf("a refused enable left %s", file)
				}
			}
		})
	}
}

// test-quality-schedule.sh: a schedule needs a valid anchor (a --weekday is no
// option), and disable removes the authorization but keeps the published
// report the dashboard reads.
func TestRetiredJ_QualityDisableKeepsTheReport(t *testing.T) {
	root := configDir(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("TALOS_HARNESS", "codex")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if err := exec.CommandContext(t.Context(), "git", "init", "-q", "--template=").Run(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("talos.pipeline.json", []byte(`{"vcs":{"repo":"example/widget"},"events":{"enabled":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	invoke(t, 2, "quality", "schedule", "--weekday", "fri", "--anchor", "2025-01-01")
	invoke(t, 0, "quality", "schedule", "--anchor", "2020-02-01", "--every-days", "14", "--at", "15:10")
	report := invoke(t, 0, "quality", "due")
	latest := filepath.Join(root, ".git", "talos", "quality", "latest.json")
	invoke(t, 0, "quality", "disable")
	if got := invoke(t, 0, "quality", "status"); !strings.Contains(got, `"schedule": null`) {
		t.Fatalf("status after disable: %s", got)
	}
	if kept, err := os.ReadFile(latest); err != nil || string(kept) != report {
		t.Errorf("disable lost the published report: %v", err)
	}
}

// test-role-profile-override.sh: --resolve-all with no neutral profile warns on
// nothing; with a neutral and a .claude/agents profile for two roles it warns
// once per role that the neutral one is shadowed, never the native-path
// warning, and its stdout is unchanged.
func TestRetiredJ_ResolveAllWarnsOfShadowedNeutralProfiles(t *testing.T) {
	dir := offlineProject(t, `{}`)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "cc"))
	resolveAll := func() (string, string) {
		var out, diag strings.Builder
		if code := agentsCLI(t.Context(), []string{"--resolve-all"}, nil, &out, &diag); code != 0 {
			t.Fatalf("exit %d: %s", code, diag.String())
		}
		return out.String(), diag.String()
	}
	base, diag := resolveAll()
	if diag != "" {
		t.Errorf("no neutral profile: stderr %q", diag)
	}
	for _, role := range []string{"developer", "qa"} {
		promptFile(t, dir, ".agents/talos/agents/"+role+".md", "neutral\n")
		promptFile(t, dir, ".claude/agents/"+role+".md", "claude\n")
	}
	out, diag := resolveAll()
	neutral := filepath.Join(dir, ".agents/talos/agents")
	if strings.Count(diag, "shadowed") != 2 || strings.Contains(diag, "does not read") ||
		!strings.Contains(diag, "[warn] "+neutral+"/developer.md is shadowed by "+filepath.Join(dir, ".claude/agents/developer.md")) ||
		!strings.Contains(diag, neutral+"/qa.md is shadowed by") {
		t.Errorf("shadow warnings: %q", diag)
	}
	if out != base {
		t.Errorf("stdout changed:\n%s\nwant\n%s", out, base)
	}

	// Only neutral profiles: the native Claude path does not read them, which
	// is said once per role that resolves to claude with subagents on.
	for _, c := range []struct {
		name, config string
		roles        []string
	}{
		{"runner claude", `{"agents":{"runner":"claude"}}`, []string{"developer", "qa"}},
		{"runner codex", `{"agents":{"runner":"codex"}}`, nil},
		{"subagents off", `{"agents":{"runner":"claude","subagents":false}}`, nil},
		{"a per-role claude over codex", `{"agents":{"runner":"codex","roles":{"qa":{"runner":"claude"}}}}`, []string{"qa"}},
	} {
		dir := offlineProject(t, c.config)
		t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "cc"))
		for _, role := range []string{"developer", "qa"} {
			promptFile(t, dir, ".agents/talos/agents/"+role+".md", "---\nmodel: x\n---\nneutral\n")
		}
		_, diag := resolveAll()
		if strings.Count(diag, "native Claude path does not read it") != len(c.roles) || strings.Contains(diag, "shadowed") ||
			strings.Contains(diag, "still sets model:") {
			t.Errorf("%s: stderr %q", c.name, diag)
		}
		for _, role := range c.roles {
			if !strings.Contains(diag, filepath.Join(dir, ".agents/talos/agents", role+".md")) || !strings.Contains(diag, filepath.Join(dir, ".claude/agents", role+".md")) {
				t.Errorf("%s: the %s warning names %q", c.name, role, diag)
			}
		}
	}
}

// test-resolve-all.sh AC9: agents --resolve-all prints one row per role, all
// eleven in pipeline order, with each model, re-stamp model and the layer that
// decided it; a role file whose frontmatter still sets model: is warned about
// on stderr, once per file, under the repo and CLAUDE_CONFIG_DIR, but not for a
// model: line in its body; control characters cannot forge a row.
func TestRetiredJ_ResolveAllRowsOriginsAndWarnings(t *testing.T) {
	resolveAll := func(project, user string, files ...string) (string, string) {
		t.Helper()
		dir := offlineProject(t, project)
		if user != "" {
			promptFile(t, os.Getenv("TALOS_HOME"), "talos.pipeline.json", user)
		}
		t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "cc"))
		for i := 0; i+1 < len(files); i += 2 {
			promptFile(t, dir, files[i], files[i+1])
		}
		var out, diag strings.Builder
		if code := agentsCLI(t.Context(), []string{"--resolve-all"}, nil, &out, &diag); code != 0 {
			t.Fatalf("exit %d: %s", code, diag.String())
		}
		return out.String(), diag.String()
	}
	row := func(out, role string) string {
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(line, "role="+role+" ") {
				return line
			}
		}
		return ""
	}
	wantRows := func(name, out string, want ...string) {
		t.Helper()
		var roles []string
		for _, line := range strings.Split(out, "\n") {
			if role, ok := strings.CutPrefix(line, "role="); ok {
				roles = append(roles, strings.Fields(role)[0])
			}
		}
		if order := []string{"validator", "pm", "developer", "qa", "reviewer", "security", "adversarial", "docs", "planner", "threat", "designer"}; !slices.Equal(roles, order) {
			t.Errorf("%s: roles %v, want the eleven in pipeline order", name, roles)
		}
		for _, w := range want {
			if role := strings.Fields(strings.TrimPrefix(w, "role="))[0]; row(out, role) != w {
				t.Errorf("%s: row %q, want %q", name, row(out, role), w)
			}
		}
	}

	out, diag := resolveAll(`{"agents": {"roles": {"qa": {"model": "haiku", "restamp_model": "sonnet"}}}}`,
		`{"agents": {"model": "sonnet", "roles": {"security": {"model": "opus"}}}}`)
	wantRows("layers", out, "role=qa model=haiku restamp_model=sonnet origin=project",
		"role=security model=opus restamp_model=sonnet origin=global", "role=docs model=sonnet restamp_model=sonnet origin=global")
	if diag != "" {
		t.Errorf("a warning with no role file: %q", diag)
	}
	out, _ = resolveAll(`{"agents": {"model": "haiku"}}`, `{"agents": {"model": "sonnet"}}`)
	wantRows("project agents.model", out, "role=pm model=haiku restamp_model=haiku origin=project")
	out, _ = resolveAll(`{}`, "")
	wantRows("no config", out, "role=developer model= restamp_model= origin=session default")
	out, _ = resolveAll(`{"agents": {"roles": {"docs": {"restamp_model": "opus"}}}}`, `{"agents": {"model": "sonnet", "restamp_model": "haiku"}}`)
	wantRows("re-stamp chain", out, "role=docs model=sonnet restamp_model=opus origin=global", "role=qa model=sonnet restamp_model=haiku origin=global")

	out, diag = resolveAll(`{}`, `{"agents": {"model": "sonnet"}}`,
		".claude/agents/qa.md", "---\nname: qa\nmodel: opus\ntools: Read\n---\nbody\n",
		"cc/agents/docs.md", "---\nname: docs\nmodel: haiku\n---\nbody\n",
		".claude/agents/pm.md", "---\nname: pm\ntools: Read\n---\nA body line:\nmodel: opus\n")
	if !strings.Contains(diag, "/.claude/agents/qa.md still sets model:") || !strings.Contains(diag, "/cc/agents/docs.md") ||
		strings.Contains(diag, "pm.md") || strings.Count(diag, "model:") != 2 || strings.Contains(out, "warn") {
		t.Errorf("frontmatter warnings: stderr %q", diag)
	}

	out, _ = resolveAll(`{}`, "{\"agents\": {\"model\": \"sonnet\", \"roles\": {\"qa\": {\"model\": \"evil\\nrole=docs model=forged origin=project\\u001b[31m\"}}}}")
	wantRows("a forged value", out, "role=docs model=sonnet restamp_model=sonnet origin=global")
	if strings.Contains(out, "\x1b") || !strings.Contains(row(out, "qa"), "model=evilrole=docs%20model=forged%20origin=project[31m") {
		t.Errorf("control characters reached the table: %q", row(out, "qa"))
	}
}

// test-run-stop-now-1139.sh AC5, AC6 (#1139): `talos help` documents
// `run --stop --now`; the shipped playbook keeps the hard rules that stop an
// agent from killing other repos' runs, running a named issue any other way or
// sending unpushed commits to base; refs/harness.md documents the Claude Code
// PreToolUse guard.
func TestRetiredJ_StopNowIsDocumentedAndHostKillsForbidden(t *testing.T) {
	var out, errs strings.Builder
	if code := run(t.Context(), []string{"help"}, &out, &errs); code != 0 || !strings.Contains(out.String(), "run --stop --now") {
		t.Errorf("talos help (exit %d) does not document run --stop --now:\n%s%s", code, out.String(), errs.String())
	}
	read := func(name string) string {
		data, err := fs.ReadFile(talos.Distribution(), name)
		if err != nil {
			t.Fatalf("shipped %s: %v", name, err)
		}
		return string(data)
	}
	skill := read("skills/pipeline/SKILL.md")
	for _, rule := range []string{
		"never `kill`, `pkill` or `killall` Talos, claude or pi processes",
		"A named issue is `run --issue <N>`",
		"Never `to-base` a branch with unpushed commits",
	} {
		if !strings.Contains(skill, rule) {
			t.Errorf("skills/pipeline/SKILL.md lost the rule %q", rule)
		}
	}
	if !strings.Contains(read("skills/pipeline/refs/harness.md"), "PreToolUse") {
		t.Error("skills/pipeline/refs/harness.md no longer documents the PreToolUse guard")
	}
}

// test-skill-precedence.sh AC1-AC3 (#1356): a duplicate skill name resolves
// to one skill, never a merge. With no role-scoped copy the repo's beats the
// global one, a global-only skill still resolves, each name is one line; and
// an unsafe role name exits 2 before any path is built, printing none.
func TestRetiredJ_SkillPrecedenceRepoOverGlobalAndUnsafeRoles(t *testing.T) {
	dir := offlineProject(t, `{}`)
	home := os.Getenv("TALOS_HOME")
	repo := promptFile(t, dir, "skills/shared/SKILL.md", "---\nname: shared\n---\n")
	promptFile(t, home, "skills/shared/SKILL.md", "---\nname: shared\n---\n")
	only := promptFile(t, home, "skills/lonely/SKILL.md", "---\nname: lonely\n---\n")
	got := invoke(t, 0, "agents", "--resolve-skills", "developer")
	if got != "skill=lonely scope=global path="+only+"\nskill=shared scope=repo path="+repo+"\n" {
		t.Errorf("--resolve-skills developer = %q, want lonely from global and shared from the repo, once each", got)
	}
	for _, role := range []string{"../escape", "a/b", ""} {
		var out, diag strings.Builder
		if code := run(t.Context(), []string{"agents", "--resolve-skills", role}, &out, &diag); code != 2 || out.Len() != 0 {
			t.Errorf("--resolve-skills %q: exit %d stdout %q, want exit 2 and no path", role, code, out.String())
		}
	}
}

// test-spec-check-stdin-892.sh AC1, AC3, AC4 (#892): `spec-check -` gives the
// line and exit code of `spec-check <file>` for an ok and a refused spec; an
// empty stdin is a usage refusal (exit 2, nothing on stdout, Usage on
// stderr), never ok; a missing file says no such file with exit 2; and no
// argument prints the usage.
func TestRetiredJ_SpecCheckFromStdinMatchesTheFile(t *testing.T) {
	dir := offlineProject(t, `{}`)
	check := func(stdin string, args ...string) (int, string, string) {
		t.Helper()
		in, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer in.Close()
		if _, err := w.WriteString(stdin); err != nil {
			t.Fatal(err)
		}
		w.Close()
		var out, diag strings.Builder
		code := runCriteria(t.Context(), &criteria.Engine{}, append([]string{"spec-check"}, args...), in, &out, &diag)
		return code, out.String(), diag.String()
	}
	const head = "**PM spec:** x\n\n- [ ] AC1 greet prints hello (test)\n- [ ] AC2 the README names it (prose: doc wording)\n\n"
	for name, spec := range map[string]string{
		"ok":      head + "**Tests:** `tests/test-a.sh`\n",
		"missing": head,
		"open":    head + "**Tests:** a new or existing file\n",
	} {
		file := promptFile(t, dir, name+".md", spec)
		fc, fo, _ := check("", file)
		sc, so, _ := check(spec, "-")
		if fc != sc || fo != so || fo == "" {
			t.Errorf("%s: the file form says %d %q, stdin says %d %q", name, fc, fo, sc, so)
		}
	}
	if code, out, diag := check("", "-"); code != 2 || out != "" || !strings.Contains(diag, "Usage:") {
		t.Errorf("an empty stdin: exit %d stdout %q stderr %q, want 2, nothing and the usage", code, out, diag)
	}
	absent := filepath.Join(dir, "absent.md")
	if code, out, diag := check("", absent); code != 2 || out != "" || !strings.Contains(diag, "no such file: "+absent) {
		t.Errorf("a missing file: exit %d stdout %q stderr %q", code, out, diag)
	}
	if code, out, diag := check(""); code != 2 || out != "" || !strings.Contains(diag, "Usage:") {
		t.Errorf("no argument: exit %d stdout %q stderr %q", code, out, diag)
	}
}

// test-spec-check-stdin-892.sh AC6: the PM's byte budget, its profile plus its
// prompt template, stays at or under 6750 bytes, since every PM turn re-reads
// both.
func TestRetiredJ_PMProfileAndTemplateStayInBudget(t *testing.T) {
	size := 0
	for _, name := range []string{"agents/pm.md", "templates/prompts/pm.md"} {
		data, err := fs.ReadFile(talos.Assets(), name)
		if err != nil {
			t.Fatal(err)
		}
		size += len(data)
	}
	if size > 6750 {
		t.Errorf("the pm profile and prompt template are %d bytes, over the 6750 byte budget", size)
	}
}

// test-single-verbs.sh (#549): the shipped role profiles no longer ask for the
// follow-ups the verbs now do themselves: every approving role still posts
// with post-approval but runs no check-approval-sha after it and no worktree
// tag step, and the developer opens its PR with create-pr and no view-pr check.
func TestRetiredJ_ProfilesDropTheFollowUpsTheVerbsDo(t *testing.T) {
	read := func(role string) string {
		t.Helper()
		data, err := fs.ReadFile(talos.Assets(), "agents/"+role+".md")
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(string(data)), " ")
	}
	for _, role := range []string{"qa", "reviewer", "security", "adversarial", "docs"} {
		text := read(role)
		if !strings.Contains(text, "post-approval <PR> "+role+" ") {
			t.Errorf("the %s profile no longer posts its approval with post-approval", role)
		}
		for _, gone := range []string{"check-approval-sha <PR>; echo rc", "pipeline-worktree.sh tag"} {
			if strings.Contains(text, gone) {
				t.Errorf("the %s profile still asks for %q", role, gone)
			}
		}
	}
	if dev := read("developer"); !strings.Contains(dev, "create-pr") || strings.Contains(dev, "view-pr <branch>") {
		t.Error("the developer profile must open the PR with create-pr and not confirm it with view-pr")
	}
}

// test-setup-harness.sh (#368): the setup skill runs under any agent. Its
// frontmatter name is setup (/talos:setup); the Step 7c fences hold nothing
// user-typed (only the allow-listed <harness> placeholder varies) and never
// pass --import-agents-md on the first run; and its one-line write command,
// run twice for every runner id, leaves exactly one Talos block in AGENTS.md and a
// pre-existing CLAUDE.md byte-identical.
func TestRetiredJ_SetupSkillWriteStepRunsForEveryHarness(t *testing.T) {
	data, err := fs.ReadFile(talos.Distribution(), "skills/setup/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	skill := string(data)
	if lines := strings.SplitN(skill, "\n", 3); len(lines) < 2 || lines[1] != "name: setup" {
		t.Errorf("the frontmatter name line is %q, want name: setup", lines[1])
	}
	_, step, ok := strings.Cut(skill, "## Step 7c")
	if !ok {
		t.Fatal("the setup skill has no Step 7c")
	}
	step, _, _ = strings.Cut(step, "\n## ")
	var fenced []string
	for i, part := range strings.Split(step, "```") {
		if i%2 == 1 {
			fenced = append(fenced, strings.TrimPrefix(part, "bash\n"))
		}
	}
	commands := strings.ReplaceAll(strings.Join(fenced, "\n"), "<harness>", "")
	if strings.ContainsAny(commands, "`<>") || strings.Contains(commands, "$(") {
		t.Errorf("the Step 7c fences hold user-typed or shell-expanded text: %q", commands)
	}
	if strings.Contains(commands, "--import-agents-md") {
		t.Error("a Step 7c fence passes --import-agents-md on the first run")
	}
	var write string
	for _, f := range fenced {
		if strings.Contains(f, " instructions write ") {
			write = strings.TrimSpace(f)
		}
	}
	if write == "" || strings.Contains(write, "\n") {
		t.Fatalf("the Step 7c write block is %q, want one command", write)
	}
	args, ok := strings.CutPrefix(write, `"${TALOS_HOME:-$HOME/.talos}/bin/talos" `)
	if !ok {
		t.Fatalf("the write block %q does not call the installed program", write)
	}
	configDir(t)
	for _, id := range []string{"claude", "pi", "codex", "gemini", "antigravity", "custom"} {
		repo := filepath.Join(t.TempDir(), id)
		git := exec.Command("git", "init", "-q", "-b", "main", repo)
		git.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
		if out, err := git.CombinedOutput(); err != nil {
			t.Fatalf("git init: %v %s", err, out)
		}
		claude := filepath.Join(repo, "CLAUDE.md")
		if err := os.WriteFile(claude, []byte("# project rules\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Chdir(repo)
		argv := strings.Fields(strings.ReplaceAll(args, "<harness>", id))
		invoke(t, 0, argv...)
		invoke(t, 0, argv...)
		agents, err := os.ReadFile(filepath.Join(repo, "AGENTS.md"))
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if n := strings.Count("\n"+string(agents)+"\n", "\n<!-- talos:begin -->\n"); n != 1 {
			t.Errorf("%s: AGENTS.md holds %d Talos blocks after two runs, want 1", id, n)
		}
		if got, _ := os.ReadFile(claude); string(got) != "# project rules\n" {
			t.Errorf("%s: CLAUDE.md changed to %q", id, got)
		}
	}
}

// test-statusline-hardening.sh #1443 AC4: the status line reads the repo from
// the harness's stdin JSON, its cwd or else workspace.current_dir, never the
// process's own directory; a relative or missing directory names no repo.
func TestRetiredJ_StatusLineRepoComesFromStdin(t *testing.T) {
	for _, key := range []string{"CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(key, t.TempDir())
	}
	root := configDir(t)
	t.Setenv("TALOS_STATUSLINE_LINKS", "0")
	t.Setenv("TALOS_PROFILE", "local")
	git := exec.CommandContext(t.Context(), "git", "init", "--template=", "-q", "-b", "main")
	git.Dir = root
	if err := git.Run(); err != nil {
		t.Fatal(err)
	}
	promptFile(t, root, "talos.pipeline.json", `{"dashboard":{"autostart":false}}`)
	elsewhere := t.TempDir()
	t.Chdir(elsewhere)
	for input, want := range map[string]string{
		fmt.Sprintf(`{"cwd":%q}`, root):                                        "talos idle · profile: local",
		fmt.Sprintf(`{"workspace":{"current_dir":%q}}`, root):                  "talos idle · profile: local",
		fmt.Sprintf(`{"cwd":"relative","workspace":{"current_dir":%q}}`, root): "talos idle · profile: local",
		`{"cwd":"relative"}`: "",
		fmt.Sprintf(`{"cwd":%q}`, filepath.Join(root, "missing")): "",
	} {
		var buf strings.Builder
		runStatus(t.Context(), strings.NewReader(input), &buf)
		if got := strings.TrimSpace(buf.String()); got != want {
			t.Errorf("stdin %s: got %q, want %q", input, got, want)
		}
	}
}

// test-statusline-links-883.sh AC1-AC4/AC7 (#883, #1237): with no live
// dashboard record the line ends with the plain `dashboard: talos ui` hint (no
// escape sequence); board.url, validated, is an OSC 8 board link on any
// provider; Azure DevOps and GitLab derive one and GitHub has none;
// board.enabled false drops the board part; TALOS_STATUSLINE_LINKS=0 drops
// every link part, the hint too.
func TestRetiredJ_StatusLineBoardAndDashboardParts(t *testing.T) {
	for _, key := range []string{"CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(key, t.TempDir())
	}
	root := configDir(t)
	t.Setenv("TALOS_PROFILE", "")
	oldStart := startStatusUI
	t.Cleanup(func() { startStatusUI = oldStart })
	startStatusUI = func(string, string) bool { t.Error("a draw started a dashboard"); return false }
	for _, args := range [][]string{{"init", "--template=", "-q", "-b", "main"}, {"remote", "add", "origin", "git@gitlab.example.com:acme/widget.git"}} {
		git := exec.CommandContext(t.Context(), "git", args...)
		git.Dir = root
		if err := git.Run(); err != nil {
			t.Fatal(err)
		}
	}
	link := func(url, text string) string { return "\x1b]8;;" + url + "\x1b\\" + text + "\x1b]8;;\x1b\\" }
	const hint = "talos idle · dashboard: talos ui"
	for _, c := range []struct {
		name, config, links, want string
	}{
		{"github has no board", `{"vcs":{"provider":"github"}}`, "", hint},
		{"board.url on any provider", `{"vcs":{"provider":"github"},"board":{"url":"https://example.invalid/boards/1"}}`, "", hint + " · " + link("https://example.invalid/boards/1", "board ↗")},
		{"an unsafe board.url", `{"vcs":{"provider":"github"},"board":{"url":"javascript:alert(1)"}}`, "", hint},
		{"gitlab derives the board", `{"vcs":{"provider":"gitlab"}}`, "", hint + " · " + link("https://gitlab.example.com/acme/widget/-/boards", "board ↗")},
		{"azure derives the board", `{"vcs":{"provider":"azure","azure":{"org_url":"https://dev.azure.com/acme/","project":"Widget App"}},"board":{"azure_team":"Core","azure_board":"Stories"}}`, "",
			hint + " · " + link("https://dev.azure.com/acme/Widget%20App/_boards/board/t/Core/Stories", "board ↗")},
		{"board.enabled false", `{"vcs":{"provider":"gitlab"},"board":{"enabled":false}}`, "", hint},
		{"links off", `{"vcs":{"provider":"gitlab"},"board":{"url":"https://example.invalid/b"}}`, "0", "talos idle"},
	} {
		t.Setenv("TALOS_STATUSLINE_LINKS", c.links)
		text := strings.TrimSuffix(c.config, "}") + `,"dashboard":{"autostart":false}}`
		promptFile(t, root, "talos.pipeline.json", text)
		in, _ := json.Marshal(map[string]string{"cwd": root})
		var out strings.Builder
		runStatus(t.Context(), strings.NewReader(string(in)), &out)
		if got := strings.TrimSuffix(out.String(), "\n"); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// test-statusline-profile.sh AC3-AC5 (#1337): the plain-text profile segment
// names the profile the checkout resolves from the config files the draw
// reads: the user file's projects.<slug>.agents.profile, then the repo file's
// agents.profile, then the user file's agents.profile; with links off it still
// prints, and with no layer setting one the line has no segment.
func TestRetiredJ_StatusLineProfileFromTheConfigLayers(t *testing.T) {
	for _, key := range []string{"CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(key, t.TempDir())
	}
	root := configDir(t)
	t.Setenv("TALOS_PROFILE", "")
	t.Setenv("TALOS_STATUSLINE_LINKS", "0")
	for _, args := range [][]string{{"init", "--template=", "-q", "-b", "main"}, {"remote", "add", "origin", "https://github.com/acme/widget.git"}} {
		git := exec.CommandContext(t.Context(), "git", args...)
		git.Dir = root
		if err := git.Run(); err != nil {
			t.Fatal(err)
		}
	}
	// The map registry binds this checkout to its slug: the one source of the
	// projects layer. Owner-only, as the registry requires.
	index, _ := json.Marshal(map[string]map[string]string{"acme/widget": {"root": root}})
	if err := os.MkdirAll(filepath.Join(os.Getenv("TALOS_HOME"), "maps"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("TALOS_HOME"), "maps", "index.json"), index, 0o600); err != nil {
		t.Fatal(err)
	}
	const profiles = `"profiles":{"local":{"runner":"custom","runner_cmd":"agent"},"team":{"runner":"custom","runner_cmd":"agent"},"mine":{"runner":"custom","runner_cmd":"agent"}}`
	user := filepath.Join(os.Getenv("TALOS_HOME"), "talos.pipeline.json")
	for _, c := range []struct {
		name, user, repo, want string
	}{
		{"the projects layer", `{"agents":{` + profiles + `,"profile":"mine"},"projects":{"acme/widget":{"agents":{"profile":"local"}}}}`, `{"agents":{"profile":"team"}}`, "talos idle · profile: local"},
		{"the repo file", `{"agents":{` + profiles + `,"profile":"mine"}}`, `{"agents":{"profile":"team"}}`, "talos idle · profile: team"},
		{"the user file", `{"agents":{` + profiles + `,"profile":"mine"}}`, `{}`, "talos idle · profile: mine"},
		{"no layer", `{"agents":{` + profiles + `}}`, `{}`, "talos idle"},
	} {
		if err := os.WriteFile(user, []byte(c.user), 0o600); err != nil {
			t.Fatal(err)
		}
		promptFile(t, root, "talos.pipeline.json", c.repo)
		in, _ := json.Marshal(map[string]string{"cwd": root})
		var out strings.Builder
		runStatus(t.Context(), strings.NewReader(string(in)), &out)
		if got := strings.TrimSuffix(out.String(), "\n"); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// test-stage-start.sh (a) (#550): `hooks stage_start <role> <issue> [--pr N]`
// appends one silent stage_start row under role orchestrator (so no spend
// report counts it) with the stage, issue and pr (null without --pr); it never
// runs hooks.post_stage, appends nothing with events.enabled false, and a
// usage error exits 2 and appends nothing.
func TestRetiredJ_StageStartHookWritesOneOrchestratorRow(t *testing.T) {
	for _, key := range []string{"CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(key, t.TempDir())
	}
	dir := eventCheckout(t, `{"vcs":{"provider":"file"},"hooks":{"post_stage":"touch hook-ran"}}`)
	log := filepath.Join(dir, ".git", events.DefaultPath)
	hook := func(want int, args ...string) {
		t.Helper()
		var out, diag strings.Builder
		if code := runHooks(t.Context(), append([]string{"stage_start"}, args...), nil, &out, &diag); code != want || out.Len() != 0 {
			t.Fatalf("stage_start %v: exit %d stdout %q stderr %q, want exit %d and no stdout", args, code, out.String(), diag.String(), want)
		}
	}
	rows := func() []events.Event {
		t.Helper()
		got, _, err := events.Read(log)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		return got
	}
	hook(0, "developer", "5", "--pr", "7")
	hook(0, "qa", "6")
	got := rows()
	if len(got) != 2 {
		t.Fatalf("%d rows, want 2: %v", len(got), got)
	}
	first, second := got[0], got[1]
	if first.Kind() != "stage_start" || first.Role() != "orchestrator" || first["stage"] != "developer" || fmt.Sprint(first["issue"]) != "5" || fmt.Sprint(first["pr"]) != "7" {
		t.Errorf("first row %v, want stage_start orchestrator stage=developer issue=5 pr=7", first)
	}
	if pr, set := second["pr"]; second["stage"] != "qa" || !set || pr != nil {
		t.Errorf("second row %v, want stage=qa with pr null", second)
	}
	if _, err := os.Stat(filepath.Join(dir, "hook-ran")); err == nil {
		t.Error("hooks.post_stage ran for a stage start")
	}
	for _, args := range [][]string{{"developer", "five"}, {}, {"Dev_1", "5"}} {
		hook(2, args...)
	}
	promptFile(t, dir, "talos.pipeline.json", `{"vcs":{"provider":"file"},"events":{"enabled":false}}`)
	hook(0, "developer", "5")
	if n := len(rows()); n != 2 {
		t.Errorf("%d rows after usage errors and events.enabled false, want still 2", n)
	}
}

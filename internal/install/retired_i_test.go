package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos"
)

// These tests carry over the user-visible behaviour of retired shell tests
// (tests/retired-audit.tsv names each one), with the same inputs and expected
// outcomes.

// test-buzz-plugin.sh AC1/AC2 (#902): a global install writes
// buzz-plugin/manifest.json with only the keys Buzz allows, apiVersion 1, id
// talos.map, a name, a description of at most 280 characters, and a host that
// can read files and run exactly one process: this program's `buzz`. The
// installed plugin.js carries the absolute TALOS_HOME, no __TALOS_HOME__
// placeholder and no import.
func TestRetiredIBuzzPluginManifestAndHome(t *testing.T) {
	o := bundleOptions(t)
	for _, name := range []string{"CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	if err := o.bundle(t.Context()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(o.Home, "buzz-plugin", "manifest.json"))
	if err != nil {
		t.Fatalf("AC1 install --global writes no buzz-plugin/manifest.json: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"id": true, "name": true, "apiVersion": true, "description": true, "discovery": true, "host": true}
	for key := range m {
		if !allowed[key] {
			t.Errorf("AC1 manifest.json has the unknown key %q", key)
		}
	}
	if m["apiVersion"] != float64(1) || m["id"] != "talos.map" {
		t.Errorf("AC1 manifest.json apiVersion %v, id %v", m["apiVersion"], m["id"])
	}
	if name, _ := m["name"].(string); name == "" {
		t.Error("AC1 manifest.json has no name")
	}
	if d, _ := m["description"].(string); len(d) == 0 || len(d) > 280 {
		t.Errorf("AC1 manifest.json description is %d characters", len(d))
	}
	want := map[string]any{"files": true, "processes": []any{map[string]any{"id": "talos", "program": o.Executable, "args": []any{"buzz"}}}}
	if !reflect.DeepEqual(m["host"], want) {
		t.Errorf("AC1 manifest.json host %v, want %v", m["host"], want)
	}

	plugin, err := os.ReadFile(filepath.Join(o.Home, "buzz-plugin", "plugin.js"))
	if err != nil {
		t.Fatalf("AC2 install --global writes no buzz-plugin/plugin.js: %v", err)
	}
	text := string(plugin)
	if strings.Contains(text, `"__TALOS_HOME__"`) {
		t.Error("AC2 the installed plugin.js still reads its home from the __TALOS_HOME__ placeholder")
	}
	home, _ := json.Marshal(o.Home)
	if !strings.Contains(text, string(home)) {
		t.Errorf("AC2 the installed plugin.js does not carry the absolute TALOS_HOME %s", home)
	}
	if regexp.MustCompile(`(^|[^A-Za-z0-9_])import([^A-Za-z0-9_]|$)`).MatchString(text) {
		t.Error("AC2 the installed plugin.js has an import")
	}
}

// test-buzz-plugin.sh AC2 (#902), strictly: the installed plugin.js has no
// __TALOS_HOME__ left anywhere, including the header comment.
func TestRetiredIBuzzPluginHasNoPlaceholderLeft(t *testing.T) {
	o := bundleOptions(t)
	if err := o.bundle(t.Context()); err != nil {
		t.Fatal(err)
	}
	plugin, err := os.ReadFile(filepath.Join(o.Home, "buzz-plugin", "plugin.js"))
	if err != nil || strings.Contains(string(plugin), "__TALOS_HOME__") {
		t.Errorf("AC2 the installed plugin.js still has __TALOS_HOME__: %v", err)
	}
}

// test-events-reverts-fixforwards-800.sh AC12 (#800): the shipped PM and
// developer profiles tell the agent to add a `**Regresses:** #<pr>` line, and
// not to use `**Regression:**` for it, since list-regresses reads only that.
func TestRetiredIProfilesCarryTheRegressesLine(t *testing.T) {
	for _, name := range []string{"agents/pm.md", "agents/developer.md"} {
		raw, err := fs.ReadFile(talos.Assets(), name)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"**Regresses:** #<pr>", "not `**Regression:**`"} {
			if !strings.Contains(string(raw), want) {
				t.Errorf("%s does not say %q", name, want)
			}
		}
	}
}

// test-ci-parallel-qa.sh AC4 (#836): the shipped QA profile names the
// `CI per-job results` table the parallel QA verdict carries.
func TestRetiredIQAProfileNamesTheCIPerJobTable(t *testing.T) {
	raw, err := fs.ReadFile(talos.Assets(), "agents/qa.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "CI per-job results") {
		t.Error("agents/qa.md does not name the CI per-job results table")
	}
}

// test-dev-checklist-831.sh AC8 (#831): the shipped developer profile names
// both PR body sections check-pr-body looks for, in the list of step 6 and in
// the example of step 7.
func TestRetiredIDeveloperProfileNamesThePRBodySections(t *testing.T) {
	raw, err := fs.ReadFile(talos.Assets(), "agents/developer.md")
	if err != nil {
		t.Fatal(err)
	}
	step := func(from, to string) string {
		text := string(raw)
		start := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(from)).FindStringIndex(text)
		if start == nil {
			t.Fatalf("agents/developer.md has no step %q", from)
		}
		text = text[start[1]:]
		if end := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(to)).FindStringIndex(text); end != nil {
			text = text[:end[0]]
		}
		return text
	}
	prose, example := step("6. Compose the PR body", "7. "), step("7. ", "8. ")
	for _, want := range []string{"Positive controls", "AC to test map"} {
		if !strings.Contains(prose, want) {
			t.Errorf("the PR body list does not name %s", want)
		}
		if !strings.Contains(example, want+":") {
			t.Errorf("the PR body example does not name %s:", want)
		}
	}
}

// test-designer-stage.sh AC2/AC7: the shipped designer profile is installed
// with the other role profiles (TestClaudeAgentsOwnership installs every
// agents/*.md), and the LLM loop's stage reference dispatches the designer,
// since the loop asks `next` after the PM.
func TestRetiredIDesignerIsShipped(t *testing.T) {
	if profile, err := fs.ReadFile(talos.Assets(), "agents/designer.md"); err != nil || len(profile) == 0 {
		t.Errorf("agents/designer.md is not shipped: %v", err)
	}
	loop, err := fs.ReadFile(talos.Distribution(), "skills/pipeline/refs/llm-loop-stages.md")
	if err != nil || !strings.Contains(string(loop), "prompt designer|threat") {
		t.Errorf("the LLM loop's stage reference does not dispatch the designer: %v", err)
	}
}

// retiredIGlobalInstall runs `install --global` non-interactively in a sandbox
// whose user-level config is what seed leaves there, and returns the output.
func retiredIGlobalInstall(t *testing.T, seed func(c *depsCase)) (*depsCase, string) {
	t.Helper()
	c := newSkills(t)
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(key, filepath.Join(c.root, "xdg", key))
	}
	if seed != nil {
		seed(c)
	}
	t.Chdir(c.repo)
	return c, retiredIInstall(t, "--global")
}

// retiredIInstall runs one `talos install` with the given arguments in the
// sandbox the caller set up and returns its output.
func retiredIInstall(t *testing.T, args ...string) string {
	t.Helper()
	return retiredIInstallAs(t, "--harness=claude", args...)
}

// retiredIInstallAs is retiredIInstall with the harness flag given ("" for
// the installer's default).
func retiredIInstallAs(t *testing.T, harness string, args ...string) string {
	t.Helper()
	args = append(args, "--no-oracles", "--no-agent-skills")
	if harness != "" {
		args = append(args, harness)
	}
	var out, diag bytes.Buffer
	o, err := parse(args, &out, &diag)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	return out.String() + diag.String()
}

// test-global-install.sh (#164, #166, #335, #553), what native install still
// promises: --global puts every role profile in the Talos home and, with the
// ownership marker, in Claude Code's agents directory, and a re-run gives the
// same files; it adds no bare skill aliases; a repository install writes no
// agents, skills or scripts into the repository, and a repository's own
// profile is left to win over the global one.
func TestRetiredIGlobalInstallWritesTheRoleProfiles(t *testing.T) {
	c, _ := retiredIGlobalInstall(t, nil)
	roles := []string{"validator", "pm", "developer", "qa", "reviewer", "security", "adversarial", "docs", "planner", "scorer"}
	check := func(when string) {
		t.Helper()
		for _, role := range roles {
			home, err := os.ReadFile(filepath.Join(c.home, "agents", role+".md"))
			if err != nil {
				t.Errorf("%s: no %s profile in the Talos home: %v", when, role, err)
				continue
			}
			c.want(c.agent(role), strings.TrimSuffix(string(home), "\n")+"\n"+claudeAgentMarker+"\n")
		}
	}
	check("first run")
	before, err := os.ReadFile(c.agent("developer"))
	if err != nil {
		t.Fatal(err)
	}
	retiredIInstall(t, "--global")
	check("re-run")
	c.want(c.agent("developer"), string(before))
	for _, name := range []string{"pipeline", "pipeline-setup", "talos-resume", "resume", "setup"} {
		c.absent(filepath.Join(c.conf, "skills", name))
	}

	override := "---\nname: developer\n---\nTOKEN-REPO-OVERRIDE\n"
	c.put(filepath.Join(c.repo, ".claude/agents/developer.md"), override)
	retiredIInstall(t, c.repo)
	c.want(filepath.Join(c.repo, ".claude/agents/developer.md"), override)
	for _, rel := range []string{".claude/talos/scripts", ".claude/talos/templates", ".claude/agents/qa.md", ".claude/skills/pipeline/SKILL.md"} {
		c.absent(filepath.Join(c.repo, rel))
	}
	c.want(c.agent("developer"), string(before))
}

// test-global-install-model-hint.sh AC8 (#336): a global install never
// creates or rewrites a user-level config, JSON or legacy YAML.
func TestRetiredIGlobalInstallLeavesTheUserConfig(t *testing.T) {
	c, _ := retiredIGlobalInstall(t, nil)
	if _, err := os.Stat(filepath.Join(c.home, "talos.pipeline.json")); !os.IsNotExist(err) {
		t.Errorf("install --global created a user-level config: %v", err)
	}
	for name, text := range map[string]string{
		"talos.pipeline.json": `{"agents": {"effort": "high"}}`,
		"talos.pipeline.yml":  "agents:\n  model: sonnet\n",
	} {
		c, _ := retiredIGlobalInstall(t, func(c *depsCase) { c.put(filepath.Join(c.home, name), text) })
		c.want(filepath.Join(c.home, name), text)
	}
}

// test-global-install-model-hint.sh AC8 (#336): with no model in a user-level
// JSON config ($TALOS_HOME honoured; a legacy .yml and a project config do not
// count), install --global prints one hint line that names /talos:setup.
func TestRetiredIGlobalInstallModelHint(t *testing.T) {
	const hint = "no model set in a user-level Talos config"
	for name, tc := range map[string]struct {
		seed  func(c *depsCase)
		hints int
	}{
		"no user-level file": {nil, 1},
		"no model keys": {func(c *depsCase) {
			c.put(filepath.Join(c.home, "talos.pipeline.json"), `{"agents": {"effort": "high"}}`)
		}, 1},
		"agents.model": {func(c *depsCase) {
			c.put(filepath.Join(c.home, "talos.pipeline.json"), `{"agents": {"model": "sonnet"}}`)
		}, 0},
		"a role model": {func(c *depsCase) {
			c.put(filepath.Join(c.home, "talos.pipeline.json"), `{"agents": {"roles": {"qa": {"model": "haiku"}}}}`)
		}, 0},
		"a legacy .yml": {func(c *depsCase) { c.put(filepath.Join(c.home, "talos.pipeline.yml"), "agents:\n  model: sonnet\n") }, 1},
		"a project config model": {func(c *depsCase) {
			c.put(filepath.Join(c.repo, "talos.pipeline.json"), `{"agents": {"model": "haiku"}}`)
		}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			_, out := retiredIGlobalInstall(t, tc.seed)
			if got := strings.Count(out, hint); got != tc.hints {
				t.Errorf("%d hint lines, want %d:\n%s", got, tc.hints, out)
			}
			for _, line := range strings.Split(out, "\n") {
				if strings.Contains(line, hint) && !strings.Contains(line, "/talos:setup") {
					t.Errorf("the hint does not name the setup wizard: %q", line)
				}
			}
		})
	}
}

// test-import-usage-911.sh AC6: the shipped hooks/hooks.json registers exactly
// one SubagentStop command hook with an integer timeout. TestBundlePluginBoundary
// checks the installed command; this checks the registration around it.
func TestRetiredIShippedHooksRegisterOneSubagentStop(t *testing.T) {
	raw, err := fs.ReadFile(talos.Distribution(), "hooks/hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Hooks map[string][]struct {
			Hooks []map[string]any
		}
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	events := doc.Hooks["SubagentStop"]
	if len(events) != 1 || len(events[0].Hooks) != 1 {
		t.Fatalf("want one SubagentStop entry with one hook: %s", raw)
	}
	hook := events[0].Hooks[0]
	timeout, ok := hook["timeout"].(float64)
	if hook["type"] != "command" || !ok || timeout != float64(int64(timeout)) || timeout <= 0 {
		t.Errorf("the SubagentStop hook is not a command with an integer timeout: %v", hook)
	}
	if command, _ := hook["command"].(string); command == "" {
		t.Error("the SubagentStop hook has no command")
	}
}

// test-install-agent-skills-update.sh AC2: a failed agent-skills update leaves
// one notice that names the manual command and carries the failing output, and
// no success line.
func TestRetiredIAgentSkillsUpdateFailureNotice(t *testing.T) {
	c := newDeps(t)
	t.Setenv("FAKE_FAIL", "update agent-skills@talos")
	out := c.adapter()
	var notices []string
	for line := range strings.Lines(out) {
		if strings.Contains(line, "notice:") && strings.Contains(line, "claude plugin update agent-skills@talos") {
			notices = append(notices, line)
		}
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "could not reach the test host") {
		t.Errorf("want one notice naming the command and the failure, got %q in:\n%s", notices, out)
	}
	c.silent(out, "agent-skills: updated to the latest")
}

// test-install-agent-skills-update.sh AC6: when every upstream skill is the
// user's own, the first install still writes an (empty) manifest, so the
// licence it leaves cannot claim them on the second install.
func TestRetiredIAgentSkillsAllTheUsersOwn(t *testing.T) {
	c := newSkills(t)
	c.upstream()
	skills := filepath.Join(c.repo, ".claude/skills")
	for _, name := range []string{"review", "tdd"} {
		c.put(filepath.Join(skills, name, "SKILL.md"), "my own, no newline")
	}
	for range 2 {
		c.deps(c.repo, "--no-oracles")
		for _, name := range []string{"review", "tdd"} {
			c.want(filepath.Join(skills, name, "SKILL.md"), "my own, no newline")
		}
		c.want(filepath.Join(skills, ".agent-skills-manifest"), "")
	}
}

// test-install-agents-md.sh (#364): a repository install writes the fenced
// AGENTS.md block for every harness, including the default, and says to commit
// it; the block names only Talos-home playbooks, each of which a global install
// put in place; a re-install is byte-identical; --no-agents-md writes none; and
// without --import-agents-md CLAUDE.md is left alone.
func TestRetiredIInstallWritesAgentsMd(t *testing.T) {
	c, _ := retiredIGlobalInstall(t, nil)
	playbook := regexp.MustCompile(`~/\.talos/skills/[A-Za-z0-9_-]+/SKILL\.md`)
	newRepo := func(name string) string {
		repo := filepath.Join(c.root, name)
		c.put(filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
		return repo
	}
	for _, harness := range []string{"", "--harness=claude", "--harness=codex", "--harness=antigravity"} {
		repo := newRepo("h" + strings.TrimPrefix(harness, "--harness="))
		out := retiredIInstallAs(t, harness, repo)
		raw, err := os.ReadFile(filepath.Join(repo, "AGENTS.md"))
		if err != nil {
			t.Errorf("%q: no AGENTS.md: %v", harness, err)
			continue
		}
		agents := string(raw)
		if !strings.Contains(agents, "<!-- talos:begin -->") || strings.Contains(agents, ".claude/skills/pipeline/SKILL.md") {
			t.Errorf("%q: block is not fenced or names a .claude/skills path:\n%s", harness, agents)
		}
		if !strings.Contains(out, "commit AGENTS.md") {
			t.Errorf("%q: output does not say to commit AGENTS.md:\n%s", harness, out)
		}
		paths := playbook.FindAllString(agents, -1)
		if !slices.Contains(paths, "~/.talos/skills/pipeline/SKILL.md") {
			t.Errorf("%q: block does not name the pipeline playbook: %v", harness, paths)
		}
		for _, p := range paths {
			if _, err := os.Stat(filepath.Join(c.home, strings.TrimPrefix(p, "~/.talos/"))); err != nil {
				t.Errorf("%q: the block names %s, which the global install did not put in place: %v", harness, p, err)
			}
		}
		if harness == "--harness=codex" {
			c.put(filepath.Join(repo, "AGENTS.md"), "# My notes\n"+agents)
			out = retiredIInstallAs(t, harness, repo)
			c.want(filepath.Join(repo, "AGENTS.md"), "# My notes\n"+agents)
			if !strings.Contains(out, "up to date") {
				t.Errorf("re-install does not say the block is up to date:\n%s", out)
			}
		}
	}

	optOut := newRepo("optout")
	retiredIInstallAs(t, "--harness=codex", optOut, "--no-agents-md")
	c.absent(filepath.Join(optOut, "AGENTS.md"))

	imports := newRepo("import")
	c.put(filepath.Join(imports, "CLAUDE.md"), "# claude\n")
	retiredIInstallAs(t, "", imports)
	c.want(filepath.Join(imports, "CLAUDE.md"), "# claude\n")
	retiredIInstallAs(t, "", imports, "--import-agents-md")
	if got, _ := os.ReadFile(filepath.Join(imports, "CLAUDE.md")); !bytes.Contains(got, []byte("@AGENTS.md")) || bytes.Contains(got, []byte("talos:begin")) {
		t.Errorf("--import-agents-md: CLAUDE.md is %q, want the import and no block", got)
	}
	c.absent(filepath.Join(imports, "GEMINI.md"))
}

// test-install-agents-skills.sh (#366): the pointer skills a global install
// writes for a pointer harness. A repository install writes none; each pointer
// is short, named after its directory, carries the source description and the
// marker line, points at a playbook the same run installed and copies none of
// it; codex,claude writes the same pointers as codex alone; a re-run rewrites a
// marked pointer, --no-overwrite skips it, a foreign file is named once and
// kept, and a regular file at skills/ is left alone.
func TestRetiredIInstallWritesPointerSkills(t *testing.T) {
	c := newSkills(t)
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(key, filepath.Join(c.root, "xdg", key))
	}
	t.Chdir(c.repo)
	agents := os.Getenv("TALOS_AGENTS_HOME")
	if !strings.HasPrefix(agents, c.root) {
		t.Fatalf("TALOS_AGENTS_HOME %q is outside the fixture", agents)
	}
	retiredIInstallAs(t, "--harness=pi", c.repo, "--no-agents-md")
	c.absent(agents)

	retiredIInstallAs(t, "--harness=codex,claude", "--global")
	srcs := playbooks()
	if len(srcs) < 2 {
		t.Fatalf("too few playbooks: %v", srcs)
	}
	both := map[string][]byte{}
	for _, src := range srcs {
		cmd := filepath.Base(filepath.Dir(src))
		path := filepath.Join(agents, "skills", "talos-"+cmd, "SKILL.md")
		body, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("talos-%s: no pointer: %v", cmd, err)
			continue
		}
		both[cmd] = body
		text := string(body)
		desc, err := pointerDescription(src)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
		if len(lines) < 3 || lines[1] != "name: talos-"+cmd || lines[2] != desc || !slices.Contains(lines, pointerMarker) {
			t.Errorf("talos-%s: frontmatter or marker wrong:\n%s", cmd, text)
		}
		if len(lines) > 15 {
			t.Errorf("talos-%s: %d lines, want at most 15", cmd, len(lines))
		}
		for _, want := range []string{"~/.talos/" + src, "$TALOS_HOME/" + src, "follow it exactly", "Read"} {
			if !strings.Contains(text, want) {
				t.Errorf("talos-%s: missing %q", cmd, want)
			}
		}
		if strings.Contains(text, ".claude") {
			t.Errorf("talos-%s names a path under .claude", cmd)
		}
		source, err := fs.ReadFile(talos.Distribution(), src)
		if err != nil {
			t.Fatal(err)
		}
		// The first non-blank body line of the playbook must not be copied.
		if _, rest, ok := strings.Cut(strings.TrimPrefix(string(source), "---\n"), "\n---\n"); ok {
			for line := range strings.Lines(rest) {
				if line = strings.TrimSpace(line); line != "" {
					if slices.Contains(lines, line) {
						t.Errorf("talos-%s copies the playbook line %q", cmd, line)
					}
					break
				}
			}
		}
		if _, err := os.Stat(filepath.Join(c.home, src)); err != nil {
			t.Errorf("talos-%s points at %s, which the same run did not install: %v", cmd, src, err)
		}
	}
	retiredIInstallAs(t, "--harness=codex", "--global")
	for cmd, want := range both {
		c.want(filepath.Join(agents, "skills", "talos-"+cmd, "SKILL.md"), string(want))
	}

	var out bytes.Buffer
	o := Options{Global: true, AgentsDir: agents, Harness: []string{"codex"}, Out: &out}
	pointers := func(o Options) string {
		t.Helper()
		out.Reset()
		if err := o.Pointers(); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	setup := filepath.Join(agents, "skills", "talos-setup", "SKILL.md")
	c.put(setup, pointerMarker+"\nstale\n")
	noOverwrite := o
	noOverwrite.NoOverwrite = true
	if log := pointers(noOverwrite); !strings.Contains(log, "skip (exists)") {
		t.Errorf("--no-overwrite does not say it skipped the pointer:\n%s", log)
	}
	c.want(setup, pointerMarker+"\nstale\n")
	pointers(o)
	c.want(setup, string(both["setup"]))
	c.put(setup, "foreign\n")
	if log := pointers(noOverwrite); strings.Count(log, setup) != 1 {
		t.Errorf("--no-overwrite names the foreign file %d times, want once:\n%s", strings.Count(log, setup), log)
	}
	c.want(setup, "foreign\n")

	nondir := Options{Global: true, AgentsDir: filepath.Join(c.root, "nondir"), Harness: []string{"codex"}, Out: &out}
	c.put(filepath.Join(nondir.AgentsDir, "skills"), "x\n")
	pointers(nondir)
	c.want(filepath.Join(nondir.AgentsDir, "skills"), "x\n")
}

// test-install-atomic-copy.sh (#977): every installed file goes through
// publish, which writes a temp file beside the destination and renames it
// over. AC1 a handle opened before a reinstall keeps the old bytes while a
// fresh read gives the new; AC2 a failed copy leaves the destination
// byte-identical and no temp file; AC3 a successful global install leaves no
// temp file; AC4 without overwrite an edited file is kept.
func TestRetiredIInstallCopiesAtomically(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pipeline-atomic-fixture.sh")
	write := func(text string, overwrite bool) error {
		return publish(path, 0755, overwrite, func(f *os.File) error {
			_, err := f.WriteString(text)
			return err
		})
	}
	names := func() string {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var list []string
		for _, e := range entries {
			list = append(list, e.Name())
		}
		return strings.Join(list, " ")
	}
	const old, fresh = "#!/usr/bin/env bash\n# marker-old-977\n", "#!/usr/bin/env bash\n# marker-new-977\n"
	if err := write(old, true); err != nil {
		t.Fatal(err)
	}

	// AC1
	handle, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	if err := write(fresh, true); err != nil {
		t.Fatal(err)
	}
	through, err := io.ReadAll(handle)
	if err != nil || string(through) != old {
		t.Errorf("AC1: the handle opened before the install reads %q (%v), want the old content", through, err)
	}
	if got, _ := os.ReadFile(path); string(got) != fresh {
		t.Errorf("AC1: a fresh read gives %q, want the new content", got)
	}

	// AC2: the copy fails half way.
	failed := publish(path, 0755, true, func(f *os.File) error {
		if _, err := f.WriteString("# marker-third"); err != nil {
			return err
		}
		return errors.New("source unreadable")
	})
	if failed == nil {
		t.Error("AC2 control: the failed copy reported success")
	}
	if got, _ := os.ReadFile(path); string(got) != fresh {
		t.Errorf("AC2: a failed copy changed the destination to %q", got)
	}
	if got := names(); got != "pipeline-atomic-fixture.sh" {
		t.Errorf("AC2: the directory holds %q after a failed copy, want only the destination", got)
	}

	// AC4: an edited file is kept without overwrite.
	const edited = "#!/usr/bin/env bash\n# my-edit-977\n"
	if err := os.WriteFile(path, []byte(edited), 0755); err != nil {
		t.Fatal(err)
	}
	if err := write(fresh, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != edited {
		t.Errorf("AC4: without overwrite the edited file became %q", got)
	}

	// AC3: a whole global install, twice, leaves no temp file in the home.
	c, _ := retiredIGlobalInstall(t, nil)
	retiredIInstall(t, "--global")
	err = filepath.WalkDir(c.home, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(d.Name(), ".talos-install-") {
			t.Errorf("AC3: temp file left behind: %s", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// test-install-harness.sh (#365): --harness is an open comma-separated list;
// a known list is taken as is, an unknown name is named once and treated as
// generic, a malformed value is refused; the Claude adapter runs only when the
// list holds claude, or with no list when a Claude signal (the config
// directory, CLAUDE_CONFIG_DIR, claude on PATH) is present. A global
// --harness codex installs the playbooks and the agents copy but writes no
// Claude agents, and leaves an existing Claude tree byte-identical with one
// line saying it was not refreshed.
func TestRetiredIInstallHarnessSelection(t *testing.T) {
	home := t.TempDir()
	empty := t.TempDir()
	stub := t.TempDir()
	toolPath := os.Getenv("PATH")
	if err := os.WriteFile(filepath.Join(stub, "claude"), []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(key, filepath.Join(home, "xdg", key))
	}
	t.Setenv("HOME", home)
	t.Setenv("TALOS_HOME", "")
	t.Setenv("TALOS_AGENTS_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("PATH", empty)
	parsed := func(args ...string) (Options, string, error) {
		t.Helper()
		var out bytes.Buffer
		o, err := parse(append([]string{"--global"}, args...), &out, io.Discard)
		return o, out.String(), err
	}

	for _, list := range []string{"codex", "codex,pi", "claude,codex,gemini", "generic", "cursor,opencode"} {
		o, out, err := parsed("--harness", list)
		if err != nil || strings.Contains(out, "unknown harness") || strings.Join(o.Harness, ",") != list {
			t.Errorf("--harness %s: %v %v %q", list, o.Harness, err, out)
		}
	}
	if o, out, err := parsed("--harness", "mytool"); err != nil || strings.Count(out, "unknown harness \"mytool\"") != 1 || !slices.Equal(o.Harness, []string{"generic"}) {
		t.Errorf("--harness mytool: %v %v %q", o.Harness, err, out)
	}
	if o, _, err := parsed("--harness=codex"); err != nil || !slices.Equal(o.Harness, []string{"codex"}) {
		t.Errorf("--harness=codex: %v %v", o.Harness, err)
	}
	for _, bad := range [][]string{
		{"--harness", ""}, {"--harness", "codex,,pi"}, {"--harness", ",codex"}, {"--harness", "codex,"}, {"--harness", "a b"},
		{"--harness", "Claude"}, {"--harness", "co_dex"}, {"--harness", "codex;ls"}, {"--harness"}, {"--harness="},
	} {
		if _, _, err := parsed(bad...); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}

	claude := filepath.Join(home, ".claude")
	selected := func(args ...string) bool {
		t.Helper()
		o, _, err := parsed(args...)
		if err != nil {
			t.Fatal(err)
		}
		return o.Claude
	}
	for _, list := range []string{"claude", "codex,claude", "pi,claude,generic"} {
		if !selected("--harness", list) {
			t.Errorf("--harness %s does not select the Claude adapter", list)
		}
	}
	if selected() {
		t.Error("no --harness and no Claude signal selects the Claude adapter")
	}
	t.Setenv("PATH", stub)
	if err := os.Mkdir(claude, 0700); err != nil {
		t.Fatal(err)
	}
	for _, list := range []string{"generic", "codex,gemini", "mytool", "codex"} {
		if selected("--harness", list) {
			t.Errorf("--harness %s selects the Claude adapter over the detection signals", list)
		}
	}
	if !selected() {
		t.Error("both signals: not detected")
	}
	t.Setenv("PATH", empty)
	if !selected() {
		t.Error("the ~/.claude directory alone is not detected")
	}
	if err := os.Remove(claude); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stub)
	if !selected() {
		t.Error("claude on PATH alone is not detected")
	}
	t.Setenv("PATH", empty)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "cfg-does-not-exist-yet"))
	if o, _, err := parsed(); err != nil || !o.Claude || o.ClaudeDir != filepath.Join(home, "cfg-does-not-exist-yet") {
		t.Errorf("CLAUDE_CONFIG_DIR alone: claude %t, dir %q, %v", o.Claude, o.ClaudeDir, err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if selected() {
		t.Error("an empty CLAUDE_CONFIG_DIR is a detection signal")
	}

	// A whole global install with --harness codex, over an existing Claude tree.
	// The install itself needs git, so the real tool path comes back.
	t.Setenv("PATH", toolPath)
	c := newSkills(t)
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(key, filepath.Join(c.root, "xdg", key))
	}
	t.Chdir(c.repo)
	retiredIInstallAs(t, "--harness=codex", "--global")
	c.absent(filepath.Join(c.conf, "agents"))
	c.absent(filepath.Join(c.conf, "skills"))
	for _, src := range playbooks() {
		if _, err := os.Stat(filepath.Join(c.home, src)); err != nil {
			t.Errorf("--harness codex did not install %s: %v", src, err)
		}
	}
	if _, err := os.Stat(filepath.Join(c.home, "agents", "developer.md")); err != nil {
		t.Errorf("the Talos-home agents copy is not unconditional: %v", err)
	}
	stale := filepath.Join(c.home, "skills", "oldcmd", "SKILL.md")
	c.put(stale, "mine\n")
	retiredIInstallAs(t, "--harness=claude", "--global")
	c.put(c.agent("developer"), "locally edited\n")
	c.put(c.agent("extra"), "keep me\n")
	snapshot := func() map[string]string {
		t.Helper()
		files := map[string]string{}
		err := filepath.WalkDir(c.conf, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := os.ReadFile(p)
			files[p] = string(data)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return files
	}
	before := snapshot()
	out := retiredIInstallAs(t, "--harness=codex", "--global")
	if after := snapshot(); !reflect.DeepEqual(before, after) {
		t.Error("--harness codex changed the existing Claude tree")
	}
	if n := strings.Count(out, "was not refreshed"); n != 1 {
		t.Errorf("%d lines say the Claude tree was not refreshed, want 1:\n%s", n, out)
	}
	c.want(stale, "mine\n")
}

// test-install-manifest.sh AC4/AC5 (#579, #902): the first install, with no
// previous manifest, removes nothing (a user's file in templates/ survives),
// and the manifest it writes lists exactly the installed files of the managed
// trees (templates/, skills/<cmd>/refs/, buzz-plugin/), each with the digest
// of what is on disk, and never the user's file.
func TestRetiredIInstallManifestListsWhatItInstalled(t *testing.T) {
	o := bundleOptions(t)
	mine := filepath.Join(o.Home, "templates", "my-own.md")
	if err := writeFile(mine, []byte("mine\n"), 0o600, false); err != nil {
		t.Fatal(err)
	}
	if err := o.bundle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(mine); err != nil || string(got) != "mine\n" {
		t.Fatalf("AC5: the user's file is %q, %v", got, err)
	}
	raw, err := os.ReadFile(filepath.Join(o.Home, ".native-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifest := map[string]string{}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	if _, listed := manifest["templates/my-own.md"]; listed {
		t.Error("AC4: the manifest lists the user's file")
	}
	for name, sum := range manifest {
		data, err := os.ReadFile(filepath.Join(o.Home, name))
		if err != nil || digest(data) != sum {
			t.Errorf("AC4: manifest entry %s does not match the installed file (%v)", name, err)
		}
	}
	for _, tree := range []string{"templates", "buzz-plugin", "skills"} {
		err := filepath.WalkDir(filepath.Join(o.Home, tree), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(o.Home, path)
			rel = filepath.ToSlash(rel)
			if !prunable(rel) || rel == "templates/my-own.md" {
				return nil
			}
			if _, ok := manifest[rel]; !ok {
				t.Errorf("AC4: installed %s is not in the manifest", rel)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// test-install-oracles.sh AC5 (#1144): --no-oracles vendors nothing, writes no
// .oracles-manifest, and says so. AC9: the shipped developer and reviewer
// profiles name their oracles skills in a paragraph that applies them only
// when the target repo depends on @tanstack/oracles.
func TestRetiredINoOraclesAndTheProfileGuidance(t *testing.T) {
	c := newDeps(t)
	out := c.deps(c.repo, "--no-oracles", "--no-agent-skills")
	if !strings.Contains(out, "oracles: skipped (--no-oracles)") {
		t.Errorf("AC5: no skip line:\n%s", out)
	}
	c.absent(filepath.Join(c.repo, ".claude", "oracles"))
	c.absent(filepath.Join(c.repo, ".claude", "skills", ".oracles-manifest"))

	for _, pair := range [][2]string{{"developer", "oracles-design"}, {"developer", "oracles-evaluate-review"}, {"reviewer", "oracles-review"}} {
		raw, err := fs.ReadFile(talos.Assets(), "agents/"+pair[0]+".md")
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, para := range strings.Split(string(raw), "\n\n") {
			if strings.Contains(para, "`"+pair[1]+"`") {
				found = true
				if !strings.Contains(strings.Join(strings.Fields(para), " "), "only when the target repo depends on `@tanstack/oracles`") {
					t.Errorf("AC9: agents/%s.md names %s without the dependency condition: %q", pair[0], pair[1], para)
				}
			}
		}
		if !found {
			t.Errorf("AC9: agents/%s.md does not name %s", pair[0], pair[1])
		}
	}
}

// test-install-statusline.sh (a) and (f) (#550): with the Claude adapter a
// fresh Claude settings file gets a statusLine whose command is this program;
// with a harness list that leaves Claude out, no Claude settings file is
// written.
func TestRetiredIStatuslineFreshSettingsAndSkippedAdapter(t *testing.T) {
	o := statusFixture(t, "claude")
	h := o.statusHook("claude")
	if err := o.Statuslines(t.Context()); err != nil {
		t.Fatal(err)
	}
	line, _ := statusObject(t, statusRead(t, h.settings))["statusLine"].(map[string]any)
	if cmd, _ := line["command"].(string); !strings.HasPrefix(cmd, shellQuote(o.Executable)+" ") {
		t.Errorf("(a) the fresh settings file's statusLine is %v", line)
	}

	o = statusFixture(t, "codex")
	if err := o.Statuslines(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(o.statusHook("claude").settings); !os.IsNotExist(err) {
		t.Errorf("(f) --harness codex wrote the Claude settings file: %v", err)
	}
}

// test-install.sh (#164, #526): a per-repo install writes the schema and the
// harness glue but no agents, scripts, templates or pipeline skill into the
// repo; with no talos.pipeline.json it points at the JSON example and never at
// a yml copy; a repo's own talos.pipeline.json is never overwritten, with or
// without --force; a target that does not exist is refused. The plugin
// marketplace manifest names the talos plugin first.
func TestRetiredIPerRepoInstallWritesOnlyConfig(t *testing.T) {
	c := newSkills(t)
	install := func(args ...string) string {
		t.Helper()
		var out, diag bytes.Buffer
		o, err := parse(append([]string{c.repo, "--no-oracles", "--no-agent-skills", "--harness=claude"}, args...), &out, &diag)
		if err != nil {
			t.Fatal(err)
		}
		if err := o.apply(t.Context()); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	out := install()
	if _, err := os.Stat(filepath.Join(c.repo, "talos.pipeline.schema.json")); err != nil {
		t.Errorf("AC4: no talos.pipeline.schema.json: %v", err)
	}
	for _, rel := range []string{".claude/talos/scripts", ".claude/talos/templates", ".claude/agents/validator.md", ".claude/skills/pipeline/SKILL.md"} {
		c.absent(filepath.Join(c.repo, rel))
	}
	if !strings.Contains(out, "talos.pipeline.json.example") || strings.Contains(out, "talos.pipeline.yml") {
		t.Errorf("AC9: the guidance does not name only the JSON example:\n%s", out)
	}
	config := filepath.Join(c.repo, "talos.pipeline.json")
	c.put(config, "{\"x\":1}\n// CUSTOM_CONFIG\n")
	install()
	install("--force")
	c.want(config, "{\"x\":1}\n// CUSTOM_CONFIG\n")

	if _, err := parse([]string{filepath.Join(c.repo, "does-not-exist")}, io.Discard, io.Discard); err == nil {
		t.Error("a missing target was accepted")
	}

	raw, err := os.ReadFile(filepath.Join("..", "..", ".claude-plugin", "marketplace.json"))
	if err != nil {
		t.Fatal(err)
	}
	var market struct{ Plugins []struct{ Name string } }
	if err := json.Unmarshal(raw, &market); err != nil || len(market.Plugins) == 0 || market.Plugins[0].Name != "talos" {
		t.Errorf("marketplace.json: %v %+v", err, market)
	}
}

// test-instructions.sh (#364): the AGENTS.md block starts and ends with its
// markers, names every playbook under ~/.talos, $TALOS_HOME, agents.subagents,
// agents.runner and talos.pipeline, says it is managed by Talos and tells a
// stage agent to ignore it, and holds no machine path or heredoc. Creating the
// file prints the commit line; appending to a file without a block says
// "added", replacing a stale one says "updated"; an unknown subcommand exits 2.
func TestRetiredIInstructionsBlockAndMessages(t *testing.T) {
	dir := instructionFixture(t)
	block, _ := runInstructions(t, "print")
	lines := strings.Split(strings.TrimRight(block, "\n"), "\n")
	if lines[0] != instructionsBegin || lines[len(lines)-1] != instructionsEnd {
		t.Errorf("the block is not fenced by its markers: %q ... %q", lines[0], lines[len(lines)-1])
	}
	for _, want := range []string{"~/.talos/skills/setup/SKILL.md", "~/.talos/skills/pipeline/SKILL.md", "$TALOS_HOME", "agents.subagents", "agents.runner", "talos.pipeline", "managed by Talos", "ignore this section"} {
		if !strings.Contains(block, want) {
			t.Errorf("the block does not name %q", want)
		}
	}
	for _, bad := range []string{".claude/skills/pipeline/SKILL.md", "no native subagents", "<<", dir} {
		if strings.Contains(block, bad) {
			t.Errorf("the block holds %q", bad)
		}
	}
	path := filepath.Join(dir, "AGENTS.md")
	out, _ := runInstructions(t, "write", dir)
	if !strings.Contains(out, "commit AGENTS.md") {
		t.Errorf("creating AGENTS.md: %q", out)
	}
	putInstruction(t, path, "my notes\n")
	out, _ = runInstructions(t, "write", dir)
	if !strings.Contains(out, "added the Talos block") || strings.Contains(out, "updated") || !strings.Contains(out, "commit AGENTS.md") {
		t.Errorf("appending: %q", out)
	}
	putInstruction(t, path, "my notes\n\n"+instructionsBegin+"\nold\n"+instructionsEnd+"\n")
	out, _ = runInstructions(t, "write", dir)
	if !strings.Contains(out, "updated the Talos block") || strings.Contains(out, "added the Talos block") {
		t.Errorf("replacing: %q", out)
	}
	if code := Instructions([]string{"frobnicate"}, io.Discard, io.Discard); code != 2 {
		t.Errorf("an unknown subcommand exits %d, want 2", code)
	}
}

// test-install-harness.sh: "--harness --global" (a flag where the value should
// be) is refused with "--harness needs a value", as v0.29.0 install.sh did.
func TestRetiredIHarnessValueIsNotAFlag(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TALOS_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude"))
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(key, filepath.Join(home, "xdg", key))
	}
	for _, args := range [][]string{
		{"--harness", "--global", "--no-agent-skills"},
		{"--global", "--harness", "--no-agent-skills"},
		{"--global", "--harness", "-x"},
	} {
		if _, err := parse(args, io.Discard, io.Discard); err == nil || err.Error() != "--harness needs a value" {
			t.Errorf("%q: got %v, want --harness needs a value", args, err)
		}
	}
}

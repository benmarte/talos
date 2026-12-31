package install

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos"
)

// adapter publishes the plugin tree and runs the Claude step, as apply does.
func (c *depsCase) adapter(args ...string) string {
	c.t.Helper()
	o := c.options(append([]string{"--global", "--harness=claude"}, args...)...)
	o.PreviousAgents = o.previousAgents()
	if err := o.bundle(c.t.Context()); err != nil {
		c.t.Fatal(err)
	}
	if _, err := o.ClaudeAdapter(c.t.Context()); err != nil {
		c.t.Fatal(err)
	}
	return c.out.String()
}

// verbs are the claude calls without their environment, --help left out.
func (c *depsCase) verbs() []string {
	c.t.Helper()
	var verbs []string
	for _, call := range c.calls() {
		verb, rest, _ := strings.Cut(call, "|")
		if rest != "CONFIG="+c.conf+"|PWD="+c.home {
			c.t.Error("call outside the fixture:", call)
		}
		verb, ok := strings.CutPrefix(verb, "claude plugin ")
		if !ok {
			c.t.Error("unexpected call", call)
		}
		if verb != "--help" {
			verbs = append(verbs, strings.TrimSuffix(verb, " --json"))
		}
	}
	return verbs
}

func (c *depsCase) agent(name string) string { return filepath.Join(c.conf, "agents", name+".md") }

// profile is what Talos writes: the installed native playbook and the marker.
func (c *depsCase) profile(name string) string {
	c.t.Helper()
	raw, err := os.ReadFile(filepath.Join(c.home, "share/plugin/agents", name+".md"))
	if err != nil {
		c.t.Fatal(err)
	}
	return strings.TrimSuffix(string(raw), "\n") + "\n" + claudeAgentMarker + "\n"
}

func TestClaudeAgentsOwnership(t *testing.T) {
	shipped, err := os.ReadFile("../../tests/fixtures/reviewer-shipped-old.md")
	if err != nil {
		t.Fatal(err)
	}
	c := newDeps(t)
	c.put(c.agent("reviewer"), "MY OWN REVIEWER\n")
	c.put(c.agent("extra"), "unrelated")
	c.put(c.agent("qa"), "older text\n"+claudeAgentMarker+"\nedited")
	c.put(c.agent("security"), "quotes "+claudeAgentMarker+" in a line\n")
	c.put(c.agent("developer"), "OLD BODY\n") // both copies of one older run
	c.put(filepath.Join(c.home, "agents/developer.md"), "OLD BODY\n")
	c.put(c.agent("pm"), "OLD BODY, EDITED\n")
	c.put(filepath.Join(c.home, "agents/pm.md"), "OLD BODY\n")
	out := c.adapter()
	c.want(c.agent("reviewer"), "MY OWN REVIEWER\n")
	c.want(c.agent("security"), "quotes "+claudeAgentMarker+" in a line\n")
	c.want(c.agent("pm"), "OLD BODY, EDITED\n")
	c.want(c.agent("extra"), "unrelated")
	c.says(out, "skip (not written by Talos): "+c.agent("reviewer")+"  (pass --force to replace it; for one repo, put your profile in <repo>/.claude/agents/reviewer.md)")
	names, _ := fs.Glob(talos.Assets(), "agents/*.md")
	for _, name := range names {
		role := strings.TrimSuffix(filepath.Base(name), ".md")
		if !slices.Contains([]string{"reviewer", "security", "pm"}, role) {
			c.want(c.agent(role), c.profile(role))
		}
	}
	if raw := c.profile("developer"); strings.Contains(raw, "bash scripts/") || !strings.Contains(raw, shellQuote(filepath.Join(c.home, "bin/talos"))) {
		t.Error("profile does not name the native executable")
	}

	// The home now holds current copies. Only the shipped list can tell that an
	// older unmarked copy in another config is ours, and one edit ends that.
	c.put(c.agent("reviewer"), string(shipped))
	c.put(c.agent("pm"), string(shipped))
	c.adapter()
	c.want(c.agent("reviewer"), c.profile("reviewer"))
	c.want(c.agent("pm"), string(shipped)) // another role's profile
	edited := strings.Replace(string(shipped), "e", "E", 1)
	c.put(c.agent("reviewer"), edited)
	c.adapter()
	c.want(c.agent("reviewer"), edited)
	c.adapter("--no-overwrite")
	c.want(c.agent("reviewer"), edited)
	c.adapter("--force")
	c.want(c.agent("reviewer"), c.profile("reviewer"))

	c.put(c.agent("qa"), "edited\n"+claudeAgentMarker+"\n")
	c.says(c.adapter("--no-overwrite"), "skip (exists): "+c.agent("qa"))
	c.want(c.agent("qa"), "edited\n"+claudeAgentMarker+"\n")
}

func TestClaudeAgentsNeverFollowLinks(t *testing.T) {
	c := newDeps(t)
	target := filepath.Join(c.root, "target.md")
	c.put(target, "outside\n"+claudeAgentMarker+"\n")
	c.link(target, c.agent("reviewer"))
	c.put(filepath.Join(c.agent("qa"), "keep"), "a directory")
	for _, flag := range []string{"--no-statusline", "--force"} {
		c.says(c.adapter(flag), "notice: "+c.agent("reviewer")+" is a symlink or not a regular file", "notice: "+c.agent("qa")+" is a symlink or not a regular file")
		c.want(target, "outside\n"+claudeAgentMarker+"\n")
		if got, err := os.Readlink(c.agent("reviewer")); got != target {
			t.Error("link replaced", got, err)
		}
		c.want(filepath.Join(c.agent("qa"), "keep"), "a directory")
	}
	c = newDeps(t)
	outside := filepath.Join(c.root, "outside")
	c.put(filepath.Join(outside, "mine.md"), "mine")
	c.link(outside, filepath.Join(c.conf, "agents"))
	c.says(c.adapter("--force"), "role profiles were not written", "registered: talos@talos")
	if got := c.names(outside); got != "mine.md" {
		t.Error("wrote through a linked directory:", got)
	}
}

// A changed profile must be listed, or its unmarked copies stop being ours.
func TestShippedHashesCoverEveryProfile(t *testing.T) {
	names, err := fs.Glob(talos.Assets(), "agents/*.md")
	if err != nil || len(names) == 0 {
		t.Fatal(names, err)
	}
	for _, name := range names {
		data, err := fs.ReadFile(talos.Assets(), name)
		if role := strings.TrimSuffix(filepath.Base(name), ".md"); err != nil || !shippedAgent(role, data) || shippedAgent(role+"x", data) {
			t.Errorf("%s is not listed (%v)", name, err)
		}
	}
}

func TestClaudePluginRegistration(t *testing.T) {
	const list, install = "marketplace list", "install talos@talos"
	const remove, update, skills = "marketplace remove talos", "update talos@talos", "update agent-skills@talos"
	add := "marketplace add PLUGIN"
	github := `[{"name":"talos","source":"github","repo":"benmarte/talos"}]`
	moved := `[{"name":"talos","source":"directory","path":"/moved\u001b[31m-checkout"}]`
	same := `[{"name":"talos","source":"directory","path":"PLUGIN"}]`
	home := `[{"name":"talos","source":"directory","path":"HOME"}]`
	for _, test := range []struct {
		name, state, fail string
		args, calls, says []string
	}{
		{"fresh", "", "", nil, []string{list, add, install, update, skills}, []string{"talos added from PLUGIN", "registered: talos@talos (user scope). The marketplace is the local directory PLUGIN", "restart open Claude Code sessions", "agent-skills: updated to the latest", "readFromFolder"}},
		{"no skills", "", "", []string{"--no-agent-skills"}, []string{list, add, install, update}, []string{"even with --no-agent-skills"}},
		{"keep on fresh", "[]", "", []string{"--keep-marketplace"}, []string{list, add, install, update, skills}, nil},
		{"same", same, "", nil, []string{list, install, update, skills}, []string{"The marketplace is the local directory"}},
		{"same local", same, "", []string{"--local-plugin"}, []string{list, install, update, skills}, []string{"claude plugin marketplace add benmarte/talos"}},
		{"moved", moved, "", nil, []string{list, add, install, update, skills}, []string{"repointed from /moved?[31m-checkout to PLUGIN"}},
		{"home", home, "", nil, []string{list, add, install, update, skills}, []string{"repointed from HOME to PLUGIN"}},
		{"moved keep", moved, "", []string{"--keep-marketplace"}, []string{list, install, update, skills}, []string{"left as is (--keep-marketplace)", "from the talos marketplace left as is (/moved?[31m-checkout), not from this installation (PLUGIN)"}},
		{"moved no overwrite", moved, "", []string{"--no-overwrite"}, []string{list, install, update, skills}, []string{"left as is (--no-overwrite)"}},
		{"moved keep local", moved, "", []string{"--keep-marketplace", "--no-overwrite", "--local-plugin"}, []string{list, add, install, update, skills}, []string{"repointed from"}},
		{"github", github, "", []string{"--force"}, []string{list, install, update, skills}, []string{"non-directory source (github); left as is (pass --local-plugin"}},
		{"github local", github, "", []string{"--local-plugin"}, []string{list, remove, add, install, update, skills}, []string{"talos added from PLUGIN"}},
		{"remove fails", github, remove, []string{"--local-plugin"}, []string{list, remove}, []string{"'claude plugin marketplace remove' failed", "could not reach the test host", "claude plugin marketplace add 'QUOTED'"}},
		{"add fails", "", "marketplace add", nil, []string{list, add}, []string{"'claude plugin marketplace add' failed", "could not reach the test host"}},
		{"add fails after remove", github, "marketplace add", []string{"--local-plugin"}, []string{list, remove, add}, []string{"the previous talos registration (source: github) was already removed. To put it back: claude plugin marketplace add benmarte/talos"}},
		{"install fails", "", install, nil, []string{list, add, install}, []string{"'claude plugin install talos@talos' failed: could not reach the test host", "Nothing was deleted."}},
		{"update fails", "", update, nil, []string{list, add, install, update, skills}, []string{"notice: 'claude plugin update talos@talos' failed: could not reach the test host -- to update it yourself: claude plugin update talos@talos", "agent-skills: updated", "claude plugin list --json"}},
		{"skills update fails", "", skills, nil, []string{list, add, install, update, skills}, []string{"to update it yourself: claude plugin update agent-skills@talos", "talos: update check finished"}},
		{"no plugin command", "", "--help", nil, nil, []string{"no 'claude plugin' subcommand", "/plugin marketplace add PLUGIN, then /plugin install talos@talos"}},
		{"list fails", "", list, []string{"--local-plugin"}, []string{list}, []string{"could not read 'claude plugin marketplace list --json'"}},
		{"list null", "null", "", nil, []string{list}, []string{"could not read"}},
		{"list object", "{}", "", nil, []string{list}, []string{"could not read"}},
		{"list text", "[] trailing", "", nil, []string{list}, []string{"could not read"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := newDeps(t)
			plugin := filepath.Join(c.home, "share/plugin")
			text := strings.NewReplacer("PLUGIN", plugin, "HOME", c.home, "QUOTED", strings.Trim(shellQuote(plugin), "'"))
			if test.state != "" {
				c.put(filepath.Join(c.root, "state"), text.Replace(test.state))
			}
			t.Setenv("FAKE_FAIL", test.fail)
			out := c.adapter(test.args...)
			var want []string
			for _, call := range test.calls {
				want = append(want, text.Replace(call))
			}
			if got := c.verbs(); !slices.Equal(got, want) {
				t.Errorf("calls:\n got %q\nwant %q", got, want)
			}
			for _, part := range test.says {
				c.says(out, text.Replace(part))
			}
			c.silent(out, "\x1b")
			c.want(c.agent("developer"), c.profile("developer"))
		})
	}
}

func TestClaudePluginNeedsProgramAndMarketplace(t *testing.T) {
	c := newDeps(t)
	c.deps("--global", "--harness=claude", "--no-oracles")
	o := c.options("--global", "--harness=claude")
	if err := os.MkdirAll(c.home, 0700); err != nil {
		t.Fatal(err)
	}
	// The legacy checkout or the home never stands in for a missing tree.
	if _, err := o.ClaudeAdapter(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.says(c.out.String(), "share/plugin/.claude-plugin/marketplace.json not found")
	if got := c.verbs(); len(got) != 0 {
		t.Error("unexpected calls", got)
	}
	t.Setenv("PATH", filepath.Join(c.root, "empty"))
	c.says(c.adapter(), "claude is not on PATH, so the talos plugin was not registered")
	c.want(c.agent("developer"), c.profile("developer"))

	o = c.options("--global", "--harness=codex")
	if _, err := o.ClaudeAdapter(t.Context()); err != nil || c.out.Len() != 0 {
		t.Error("adapter ran without Claude", err, c.out.String())
	}
}

func TestRetiredSkills(t *testing.T) {
	seed := func(c *depsCase) (alias, own, copied string) {
		alias, own, copied = filepath.Join(c.conf, "skills/pipeline/SKILL.md"), filepath.Join(c.conf, "skills/pipeline-setup/SKILL.md"), filepath.Join(c.conf, "skills/talos-resume/SKILL.md")
		c.put(alias, "---\nname: pipeline\n---\n"+retiredMarker+"\nold alias\n")
		c.put(own, "---\nname: other\n---\nname: pipeline-setup\nUses pipeline-vcs.sh and talos.pipeline.json\n")
		c.put(copied, "---\ndescription: x\nname: \"resume\"\n---\nRun bash scripts/pipeline-vcs.sh\n")
		return
	}
	c := newDeps(t)
	alias, own, copied := seed(c)
	kept := filepath.Join(filepath.Dir(copied), "notes.md")
	c.put(kept, "mine")
	before, _ := os.ReadFile(own)
	c.says(c.adapter(), "removed: "+alias, "removed: "+copied)
	c.absent(filepath.Dir(alias))
	c.absent(copied)
	c.want(kept, "mine")
	c.want(own, string(before))

	c = newDeps(t)
	alias, _, copied = seed(c)
	t.Setenv("FAKE_FAIL", "install talos@talos")
	c.says(c.adapter(), "kept (the talos plugin is not registered, so this is still the only way to run it): "+alias)
	for _, path := range []string{alias, copied} {
		if !isRegular(path) {
			t.Error("removed the only way to run", path)
		}
	}
	t.Setenv("FAKE_FAIL", "")
	outside := filepath.Join(c.root, "outside")
	if err := os.Rename(filepath.Dir(alias), outside); err != nil {
		t.Fatal(err)
	}
	c.link(outside, filepath.Dir(alias))
	c.says(c.adapter("--force"), "/skills/pipeline: is a symlink; left untouched.")
	if !isRegular(filepath.Join(outside, "SKILL.md")) {
		t.Error("removed a skill through a link")
	}
}

// The last lines name a command only when it exists: after a failed registration
// they say so and point at the playbook instead. The install itself goes on.
func TestInstallGuidanceFollowsPluginRegistration(t *testing.T) {
	const run = "run /talos:setup"
	for name, tc := range map[string]struct {
		fail  string
		args  []string
		setup func(*depsCase)
		says  string
		not   string
	}{
		"registered":     {says: "Claude Code: " + run + " in your project, then /talos:pipeline.", not: "not registered"},
		"update failed":  {fail: "update talos@talos", says: run, not: "not registered"},
		"install failed": {fail: "install talos@talos", says: "the talos plugin is not registered", not: run},
		"add failed":     {fail: "marketplace add", says: "the talos plugin is not registered", not: run},
		"list failed":    {fail: "marketplace list", says: "the talos plugin is not registered", not: run},
		"no plugin verb": {fail: "--help", says: "the talos plugin is not registered", not: run},
		"no claude":      {setup: func(c *depsCase) { os.Remove(filepath.Join(c.root, "bin/claude")) }, says: "the talos plugin is not registered", not: run},
		"another agent":  {args: []string{"--harness=codex"}, says: "In another harness", not: "Claude Code:"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newSkills(t)
			t.Setenv("FAKE_FAIL", tc.fail)
			if tc.setup != nil {
				tc.setup(c)
			}
			args := append([]string{"--global", "--no-oracles", "--no-agent-skills"}, tc.args...)
			if len(tc.args) == 0 {
				args = append(args, "--harness=claude")
			}
			var out, diag bytes.Buffer
			o, err := parse(args, &out, &diag)
			if err != nil {
				t.Fatal(err)
			}
			if err := o.apply(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, last, ok := strings.Cut(out.String(), "Playbooks: ")
			if !ok {
				t.Fatalf("no guidance in %q", out.String())
			}
			setup := filepath.Join(c.home, "skills/setup/SKILL.md")
			if !strings.Contains(last, tc.says) || strings.Contains(last, tc.not) || !strings.Contains(last, "In another harness, ask it to read "+setup) {
				t.Errorf("guidance: %s", last)
			}
			if !isRegular(setup) {
				t.Error("the playbook that the guidance names is missing")
			}
		})
	}
}

// The whole installation in both modes: the order of the steps, what each owns,
// and a second run that changes nothing.
func TestInstallEndToEnd(t *testing.T) {
	c := newSkills(t)
	c.upstream()
	c.oracles()
	config := filepath.Join(c.home, "talos.pipeline.json")
	c.put(config, `{"private":true}`)
	if err := os.Chmod(c.home, 0700); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		var out, diag bytes.Buffer
		o, err := parse(args, &out, &diag)
		if err != nil {
			t.Fatal(err)
		}
		if err := o.apply(t.Context()); err != nil {
			t.Fatal(err)
		}
		if diag.Len() != 0 {
			t.Error("unexpected diagnostics:", diag.String())
		}
		return out.String()
	}
	snapshot := func(dir string) map[string]string {
		files := map[string]string{}
		if err := fs.WalkDir(os.DirFS(dir), ".", func(name string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || name == "bin/talos" {
				return err
			}
			raw, err := os.ReadFile(filepath.Join(dir, name))
			files[name] = string(raw)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return files
	}
	run("--global")
	want := []string{"marketplace list", "marketplace add " + filepath.Join(c.home, "share/plugin"), "install talos@talos", "update talos@talos", "update agent-skills@talos"}
	if got := c.verbs(); !slices.Equal(got, want) {
		t.Error("unexpected calls", got)
	}
	c.want(config, `{"private":true}`)
	c.absent(filepath.Join(c.home, "share/plugin/talos.pipeline.json"))
	c.want(filepath.Join(c.home, "oracles/VERSION"), "9.8.7\n")
	home, conf := snapshot(c.home), snapshot(c.conf)
	run("--global")
	for name, dir := range map[string]map[string]string{c.home: home, c.conf: conf} {
		after := snapshot(name)
		if len(after) != len(dir) {
			t.Error("a second run added or removed files in", name)
		}
		for file, text := range dir {
			if after[file] != text {
				t.Error("a second run changed", file)
			}
		}
	}
	c.calls()

	c.says(run(c.repo), "installed: 2 new, updated: 0 skill(s)", "oracles: 9.8.7", "talos bootstrap-labels")
	if got := c.names(filepath.Join(c.repo, ".claude/skills")); got != ".agent-skills-manifest .oracles-manifest AGENT-SKILLS-LICENSE oracles-design oracles-explore oracles-review review tdd" {
		t.Error("unexpected skills:", got)
	}
	if got := c.calls(); len(got) != 0 {
		t.Error("a checkout install started", got)
	}
	repo := snapshot(c.repo)
	run(c.repo)
	for file, text := range snapshot(c.repo) {
		if repo[file] != text {
			t.Error("a second run changed", file)
		}
	}
}

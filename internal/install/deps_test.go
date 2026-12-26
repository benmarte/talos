package install

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Every external tool the installer may start is a local fake that records its
// call. The fakes shadow any real one, and nothing here reaches the network.
const fakeTool = `#!/bin/sh
PATH=/usr/bin:/bin
printf '%s %s|CONFIG=%s|PWD=%s\n' "${0##*/}" "$*" "$CLAUDE_CONFIG_DIR" "$(pwd -P)" >> "$FAKE_LOG"
if [ -n "$FAKE_FAIL" ]; then
  case " ${0##*/} $* " in *" $FAKE_FAIL "*) echo "first line"; echo "could not reach the test host" >&2; exit 1 ;; esac
fi
`

const fakeClaude = fakeTool + `case "$2 $3" in
"marketplace list") if [ -f "$FAKE_STATE" ]; then cat "$FAKE_STATE"; else echo '[]'; fi ;;
"marketplace add") printf '[{"name":"other"},{"name":"talos","source":"directory","path":"%s"}]\n' "$4" > "$FAKE_STATE" ;;
"marketplace remove") echo '[]' > "$FAKE_STATE" ;;
esac
`

const fakeNPM = fakeTool + `cp "$FAKE_TARBALL" "$PWD/tanstack-oracles-9.8.7.tgz"
`

type depsCase struct {
	t                      *testing.T
	root, repo, home, conf string
	out                    bytes.Buffer
}

func newDeps(t *testing.T) *depsCase {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &depsCase{t: t, root: root, repo: filepath.Join(root, "repo"), home: filepath.Join(root, "talos's home"), conf: filepath.Join(root, "claude")}
	bin := filepath.Join(root, "bin")
	for name, script := range map[string]string{"claude": fakeClaude, "npm": fakeNPM, "npx": fakeTool} {
		c.put(filepath.Join(bin, name), script)
		if err := os.Chmod(filepath.Join(bin, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(c.repo, 0700); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		"HOME": filepath.Join(root, "user"), "TALOS_HOME": c.home, "CLAUDE_CONFIG_DIR": c.conf, "TALOS_AGENTS_HOME": filepath.Join(root, "agents"),
		"PATH": bin, "FAKE_LOG": filepath.Join(root, "log"), "FAKE_STATE": filepath.Join(root, "state"), "FAKE_FAIL": "", "FAKE_TARBALL": filepath.Join(root, "missing.tgz"),
		"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull, "GIT_ALLOW_PROTOCOL": "file",
		"TALOS_ORACLES_SOURCE": filepath.Join(root, "no-oracles"), "TALOS_AGENT_SKILLS_REPO": filepath.Join(root, "no-skills"),
	} {
		t.Setenv(key, value)
	}
	return c
}

func (c *depsCase) put(path, text string) {
	c.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		c.t.Fatal(err)
	}
}

func (c *depsCase) link(target, path string) {
	c.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		c.t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		c.t.Fatal(err)
	}
}

func (c *depsCase) options(args ...string) Options {
	c.t.Helper()
	c.out.Reset()
	o, err := parse(args, &c.out, &c.out)
	if err != nil {
		c.t.Fatal(err)
	}
	return o
}

// deps runs only the dependency step, as apply does after its own.
func (c *depsCase) deps(args ...string) string {
	c.t.Helper()
	if err := c.options(args...).Dependencies(c.t.Context()); err != nil {
		c.t.Fatal(err)
	}
	return c.out.String()
}

func (c *depsCase) calls() []string {
	raw, err := os.ReadFile(filepath.Join(c.root, "log"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		c.t.Fatal(err)
	}
	os.Remove(filepath.Join(c.root, "log"))
	var calls []string
	for line := range strings.Lines(string(raw)) {
		calls = append(calls, strings.TrimSpace(line))
	}
	return calls
}

func (c *depsCase) want(path, text string) {
	c.t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != text {
		c.t.Errorf("%s: got %q (%v), want %q", path, raw, err, text)
	}
}

func (c *depsCase) absent(path string) {
	c.t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		c.t.Errorf("%s exists (%v)", path, err)
	}
}

func (c *depsCase) says(out string, parts ...string) {
	c.t.Helper()
	for _, part := range parts {
		if !strings.Contains(out, part) {
			c.t.Errorf("output lacks %q:\n%s", part, out)
		}
	}
}

func (c *depsCase) silent(out string, parts ...string) {
	c.t.Helper()
	for _, part := range parts {
		if strings.Contains(out, part) {
			c.t.Errorf("output has %q:\n%s", part, out)
		}
	}
}

func (c *depsCase) names(dir string) string {
	c.t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		c.t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return strings.Join(names, " ")
}

// upstream is a local Git repository shaped like agent-skills.
func (c *depsCase) upstream() (dir string, git func(args ...string)) {
	c.t.Helper()
	program, err := exec.LookPath("git")
	if err != nil {
		c.t.Skip("git is not installed")
	}
	dir = filepath.Join(c.root, "upstream")
	git = func(args ...string) {
		c.t.Helper()
		cmd := exec.Command(program, append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			c.t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	for _, name := range []string{"review", "tdd"} {
		c.put(filepath.Join(dir, "skills", name, "SKILL.md"), name+" v1\n")
	}
	c.put(filepath.Join(dir, "skills/README.md"), "not a skill\n")
	c.put(filepath.Join(dir, "LICENSE"), "MIT fixture\n")
	git("init", "-q")
	git("add", "-A")
	git("commit", "-qm", "v1")
	c.t.Setenv("TALOS_AGENT_SKILLS_REPO", dir)
	return dir, git
}

// newSkills keeps a real git reachable behind the fakes.
func newSkills(t *testing.T) *depsCase {
	t.Helper()
	program, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	c := newDeps(t)
	t.Setenv("PATH", filepath.Join(c.root, "bin")+string(filepath.ListSeparator)+filepath.Dir(program))
	return c
}

func TestAgentSkillsRefreshOnlyWhatTalosVendored(t *testing.T) {
	c := newSkills(t)
	up, git := c.upstream()
	skills := filepath.Join(c.repo, ".claude/skills")
	manifest := filepath.Join(skills, ".agent-skills-manifest")
	out := c.deps(c.repo, "--no-oracles")
	c.says(out, "Talos installs it for you", "installed: 2 new, updated: 0 skill(s) into "+skills+"/", "source:    "+up+" (MIT, unmodified)")
	c.want(manifest, "review\ntdd\n")
	c.want(filepath.Join(skills, "AGENT-SKILLS-LICENSE"), "MIT fixture\n")

	// A re-install follows upstream without --force and leaves no temp file.
	c.put(filepath.Join(up, "skills/tdd/SKILL.md"), "tdd v2\n")
	git("commit", "-qam", "v2")
	out = c.deps(c.repo, "--no-oracles")
	c.says(out, "installed: 0 new, updated: 2 skill(s)")
	c.silent(out, "skip (exists)")
	c.want(filepath.Join(skills, "tdd/SKILL.md"), "tdd v2\n")
	if got := c.names(skills); got != ".agent-skills-manifest AGENT-SKILLS-LICENSE review tdd" {
		t.Error("unexpected files:", got)
	}
	if got := c.names(filepath.Join(skills, "tdd")); got != "SKILL.md" {
		t.Error("unexpected files:", got)
	}

	// A link the user put there is never written through, not even by --force.
	outside := filepath.Join(c.root, "outside")
	c.put(filepath.Join(outside, "SKILL.md"), "mine")
	if err := os.RemoveAll(filepath.Join(skills, "review")); err != nil {
		t.Fatal(err)
	}
	c.link(outside, filepath.Join(skills, "review"))
	for _, flag := range []string{"--no-overwrite", "--force"} {
		c.says(c.deps(c.repo, "--no-oracles", flag), "skip (symlink): "+skills+"/review/SKILL.md")
		c.want(filepath.Join(outside, "SKILL.md"), "mine")
		c.want(manifest, "review\ntdd\n")
	}

	// A dropped skill stays, on disk and in the list.
	git("rm", "-qr", "skills/tdd")
	git("commit", "-qm", "v3")
	for range 2 {
		c.says(c.deps(c.repo, "--no-oracles"), "agent-skills: no longer upstream: tdd")
		c.want(filepath.Join(skills, "tdd/SKILL.md"), "tdd v2\n")
	}
}

func TestAgentSkillsKeepTheUsersOwn(t *testing.T) {
	c := newSkills(t)
	c.upstream()
	skills := filepath.Join(c.repo, ".claude/skills")
	own := filepath.Join(skills, "tdd/SKILL.md")
	c.put(own, "my own, no newline")
	// Twice: the licence of the first run must not turn it into a vendored one.
	for range 2 {
		c.says(c.deps(c.repo, "--no-oracles"), "skip (exists): "+own)
		c.want(own, "my own, no newline")
		c.want(filepath.Join(skills, ".agent-skills-manifest"), "review\n")
	}
	c.deps(c.repo, "--no-oracles", "--force")
	c.want(own, "tdd v1\n")

	// Before the list existed, a licence marked upstream-named skills as ours.
	legacy := filepath.Join(c.root, "legacy")
	skills = filepath.Join(legacy, ".claude/skills")
	c.put(filepath.Join(skills, "tdd/SKILL.md"), "old copy")
	c.put(filepath.Join(skills, "mine/SKILL.md"), "mine")
	c.put(filepath.Join(skills, "AGENT-SKILLS-LICENSE"), "MIT")
	c.deps(legacy, "--no-oracles")
	c.want(filepath.Join(skills, "tdd/SKILL.md"), "tdd v1\n")
	c.want(filepath.Join(skills, "mine/SKILL.md"), "mine")
	c.want(filepath.Join(skills, ".agent-skills-manifest"), "review\ntdd\n")

	// A shared skills directory behind a link is not ours to fill, and an
	// unreadable list never becomes permission to overwrite.
	for _, name := range []string{"linked", "list"} {
		repo, outside := filepath.Join(c.root, name), filepath.Join(c.root, name+"-outside")
		c.put(filepath.Join(outside, "tdd/SKILL.md"), "shared")
		if name == "linked" {
			c.link(outside, filepath.Join(repo, ".claude/skills"))
		} else {
			c.put(filepath.Join(outside, "list"), "tdd\n")
			c.put(filepath.Join(repo, ".claude/skills/tdd/SKILL.md"), "shared")
			c.link(filepath.Join(outside, "list"), filepath.Join(repo, ".claude/skills/.agent-skills-manifest"))
		}
		c.deps(repo, "--no-oracles", "--force")
		c.want(filepath.Join(repo, ".claude/skills/tdd/SKILL.md"), "shared")
		c.absent(filepath.Join(repo, ".claude/skills/review"))
	}
}

func TestAgentSkillsUntrustedOrMissingUpstream(t *testing.T) {
	c := newSkills(t)
	up, git := c.upstream()
	secret := filepath.Join(c.root, "secret")
	c.put(filepath.Join(secret, "SKILL.md"), "local secret")
	c.link(filepath.Join(secret, "SKILL.md"), filepath.Join(up, "skills/file/SKILL.md"))
	c.link(secret, filepath.Join(up, "skills/dir"))
	c.put(filepath.Join(up, "skills/bad\nname/SKILL.md"), "bad")
	git("add", "-A")
	git("commit", "-qm", "links")
	// A Git hook's environment must not redirect the clone.
	t.Setenv("GIT_DIR", filepath.Join(c.root, "elsewhere"))
	t.Setenv("GIT_WORK_TREE", filepath.Join(c.root, "elsewhere"))
	c.says(c.deps(c.repo, "--no-oracles"), "installed: 2 new", "upstream skill dir was not copied", "upstream skill file was not copied", "upstream skill bad?name was not copied")
	if got := c.names(filepath.Join(c.repo, ".claude/skills")); got != ".agent-skills-manifest AGENT-SKILLS-LICENSE review tdd" {
		t.Error("unexpected files:", got)
	}

	repo := filepath.Join(c.root, "offline")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TALOS_AGENT_SKILLS_REPO", "https://user:token@example.invalid/skills") // refused by GIT_ALLOW_PROTOCOL
	out := c.deps(repo, "--no-oracles")
	c.says(out, "SKIPPED: could not fetch https://example.invalid/skills (offline?)")
	c.silent(out, "token")
	c.says(c.deps(repo, "--no-oracles", "--no-agent-skills"), "agent-skills: skipped (--no-agent-skills).", "embedded instructions")
	t.Setenv("PATH", filepath.Join(c.root, "bin"))
	c.says(c.deps(repo, "--no-oracles"), "SKIPPED: git not found")
	c.absent(filepath.Join(repo, ".claude"))
}

var oracleFixture = map[string]string{
	"package.json":                    `{"name":"@tanstack/oracles","version":"9.8.7"}`,
	"LICENSE":                         "MIT fixture\n",
	"docs/oracle-checklist.md":        "checklist v1\n",
	"skills/oracles-design/SKILL.md":  "---\nname: oracles-design\ndescription: Write: laws & \"histories\" (50% | \\n).\n---\nDesign.\n",
	"skills/oracles-explore/SKILL.md": "---\r\nname: oracles-explore\r\nother: x\r\n  dropped\r\ndescription: >\r\n  First session,\r\n  continued.\r\n---\r\nname: body\r\n",
	"skills/oracles-review/SKILL.md":  "---\nname: oracles-review\ndescription: Challenge it.\n---\nReview.\n",
}

func (c *depsCase) oracles() string {
	dir := filepath.Join(c.root, "package")
	for name, text := range oracleFixture {
		c.put(filepath.Join(dir, name), text)
	}
	c.t.Setenv("TALOS_ORACLES_SOURCE", dir)
	return dir
}

func (c *depsCase) sameTree(got, want string) {
	c.t.Helper()
	for _, dir := range [][2]string{{got, want}, {want, got}} {
		err := fs.WalkDir(os.DirFS(dir[0]), ".", func(name string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			raw, err := os.ReadFile(filepath.Join(dir[0], name))
			if err == nil {
				c.want(filepath.Join(dir[1], name), string(raw))
			}
			return err
		})
		if err != nil {
			c.t.Error(err)
		}
	}
}

func TestOraclesVendorAndPointers(t *testing.T) {
	c := newDeps(t)
	pkg := c.oracles()
	skills, tree := filepath.Join(c.repo, ".claude/skills"), filepath.Join(c.repo, ".claude/oracles")
	manifest := filepath.Join(skills, ".oracles-manifest")
	own := filepath.Join(skills, "oracles-review/SKILL.md")
	c.put(own, "mine")
	c.put(filepath.Join(tree, "notes.md"), "keep")
	out := c.deps(c.repo, "--no-agent-skills")
	c.says(out, "oracles: 9.8.7 (@tanstack/oracles), 2 skill(s) into "+skills+"/", "skip (exists): "+own)
	c.sameTree(filepath.Join(tree, "skills"), filepath.Join(pkg, "skills"))
	c.sameTree(filepath.Join(tree, "docs"), filepath.Join(pkg, "docs"))
	c.want(filepath.Join(tree, "VERSION"), "9.8.7\n")
	c.want(filepath.Join(tree, "LICENSE"), "MIT fixture\n")
	c.want(own, "mine")
	c.want(manifest, "oracles-design\noracles-explore\n")
	c.want(filepath.Join(skills, "oracles-design/SKILL.md"), "---\nname: oracles-design\ndescription: Write: laws & \"histories\" (50% | \\n).\n---\n"+
		"This is a Talos pointer to a TanStack Oracles skill; the skill is not copied here.\n"+
		"When `node_modules/@tanstack/oracles/skills/oracles-design/SKILL.md` exists, read it in full and follow it: it matches the release this repo pins.\n"+
		"Otherwise read `.claude/oracles/skills/oracles-design/SKILL.md` in full and follow it.\n"+
		"Resolve its relative links from the file you read.\n")
	raw, err := os.ReadFile(filepath.Join(skills, "oracles-explore/SKILL.md"))
	if err != nil || !strings.HasPrefix(string(raw), "---\nname: oracles-explore\r\ndescription: >\r\n  First session,\r\n  continued.\r\n---\nThis is") {
		t.Errorf("frontmatter not copied byte for byte: %q %v", raw, err)
	}

	// A re-install rewrites the tree and the listed pointers, drops what the
	// package dropped from the tree, and keeps that pointer.
	c.put(filepath.Join(pkg, "docs/oracle-checklist.md"), "checklist v2\n")
	c.put(filepath.Join(pkg, "skills/oracles-design/SKILL.md"), "---\nname: oracles-design\ndescription: v2\n---\n")
	for _, name := range []string{"skills/oracles-explore", "LICENSE"} {
		if err := os.RemoveAll(filepath.Join(pkg, name)); err != nil {
			t.Fatal(err)
		}
	}
	out = c.deps(c.repo, "--no-agent-skills")
	c.says(out, "oracles: no longer upstream: oracles-explore", ", 1 skill(s)")
	c.sameTree(filepath.Join(tree, "skills"), filepath.Join(pkg, "skills"))
	c.want(filepath.Join(tree, "docs/oracle-checklist.md"), "checklist v2\n")
	if raw, _ := os.ReadFile(filepath.Join(skills, "oracles-design/SKILL.md")); !strings.Contains(string(raw), "description: v2\n") {
		t.Errorf("pointer not refreshed: %q", raw)
	}
	c.want(manifest, "oracles-design\noracles-explore\n")
	if got := c.names(tree); got != "VERSION docs notes.md skills" {
		t.Error("unexpected files:", got)
	}
	if got := c.names(skills); got != ".oracles-manifest oracles-design oracles-explore oracles-review" {
		t.Error("unexpected files:", got)
	}

	// --force takes over a plain file, never a link.
	outside := filepath.Join(c.root, "outside.md")
	c.put(outside, "outside")
	listed := filepath.Join(skills, "oracles-design/SKILL.md")
	if err := os.Remove(listed); err != nil {
		t.Fatal(err)
	}
	c.link(outside, listed)
	c.says(c.deps(c.repo, "--no-agent-skills", "--force"), "skip (symlink): "+listed)
	c.want(outside, "outside")
	if raw, _ := os.ReadFile(own); !strings.Contains(string(raw), "Talos pointer") {
		t.Errorf("--force did not replace the plain file: %q", raw)
	}
}

func TestOraclesRefusePackageOrDestination(t *testing.T) {
	for _, test := range []struct {
		name, why string
		change    func(c *depsCase, pkg string)
	}{
		{"missing", "is not a directory", func(c *depsCase, pkg string) { os.RemoveAll(pkg) }},
		{"version", "no usable version", func(c *depsCase, pkg string) { c.put(filepath.Join(pkg, "package.json"), `{"version":"1\n2"}`) }},
		{"no docs", "has no skills/ and docs/", func(c *depsCase, pkg string) { os.RemoveAll(filepath.Join(pkg, "docs")) }},
		{"license link", "symlink", func(c *depsCase, pkg string) {
			os.Remove(filepath.Join(pkg, "LICENSE"))
			c.link(filepath.Join(c.root, "secret"), filepath.Join(pkg, "LICENSE"))
		}},
		{"docs link", "symlink", func(c *depsCase, pkg string) {
			os.RemoveAll(filepath.Join(pkg, "docs"))
			c.link(c.root, filepath.Join(pkg, "docs"))
		}},
		{"nested link", "symlink", func(c *depsCase, pkg string) { c.link(c.root, filepath.Join(pkg, "docs/a/key.md")) }},
		{"unrelated link", "symlink", func(c *depsCase, pkg string) { c.link(c.root, filepath.Join(pkg, "src/key")) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := newDeps(t)
			test.change(c, c.oracles())
			out := c.deps(c.repo, "--no-agent-skills")
			if strings.Count(out, "oracles: SKIPPED:") != 1 {
				t.Error("expected one SKIPPED line")
			}
			c.says(out, test.why)
			c.absent(filepath.Join(c.repo, ".claude"))
		})
	}
	c := newDeps(t)
	c.oracles()
	tree, outside := filepath.Join(c.repo, ".claude/oracles"), filepath.Join(c.root, "outside")
	c.put(filepath.Join(outside, "docs/mine.md"), "mine")
	c.link(outside, tree)
	c.says(c.deps(c.repo, "--no-agent-skills", "--force"), "is a symlink; nothing was written through it")
	c.want(filepath.Join(outside, "docs/mine.md"), "mine")
	if err := os.Remove(tree); err != nil {
		t.Fatal(err)
	}
	c.put(filepath.Join(tree, "docs/mine.md"), "mine") // no VERSION: not from Talos
	c.says(c.deps(c.repo, "--no-agent-skills"), "Talos did not write it")
	c.want(filepath.Join(tree, "docs/mine.md"), "mine")
	c.says(c.deps(c.repo, "--no-agent-skills", "--no-oracles"), "oracles: skipped (--no-oracles)")
	c.absent(filepath.Join(c.repo, ".claude/skills"))
}

func (c *depsCase) tarball(headers ...tar.Header) {
	c.t.Helper()
	var b bytes.Buffer
	zip := gzip.NewWriter(&b)
	w := tar.NewWriter(zip)
	for name, text := range oracleFixture {
		headers = append(headers, tar.Header{Typeflag: tar.TypeReg, Name: "package/" + name, Mode: 0644, Linkname: text})
	}
	for _, header := range headers {
		text := header.Linkname
		if header.Typeflag == tar.TypeReg {
			header.Linkname, header.Size = "", int64(len(text))
		} else {
			text = ""
		}
		if err := w.WriteHeader(&header); err != nil {
			c.t.Fatal(err)
		}
		if _, err := w.Write([]byte(text)); err != nil {
			c.t.Fatal(err)
		}
	}
	if err := errors.Join(w.Close(), zip.Close()); err != nil {
		c.t.Fatal(err)
	}
	c.put(filepath.Join(c.root, "oracles.tgz"), b.String())
	c.t.Setenv("FAKE_TARBALL", filepath.Join(c.root, "oracles.tgz"))
	c.t.Setenv("TALOS_ORACLES_SOURCE", "")
}

func TestOraclesFetchTarball(t *testing.T) {
	c := newDeps(t)
	c.tarball(tar.Header{Typeflag: tar.TypeDir, Name: "package/", Mode: 0755}, tar.Header{Typeflag: tar.TypeReg, Name: "package/skills/oracles-design/run.sh", Mode: 0755, Linkname: "#!/bin/sh\n"})
	c.says(c.deps(c.repo, "--no-agent-skills"), "oracles: 9.8.7 (@tanstack/oracles), 3 skill(s)")
	calls := c.calls()
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "npm pack @tanstack/oracles@latest|") || strings.Contains(calls[0], c.repo) {
		t.Error("unexpected npm calls", calls)
	}
	tree := filepath.Join(c.repo, ".claude/oracles")
	c.want(filepath.Join(tree, "docs/oracle-checklist.md"), "checklist v1\n")
	c.absent(filepath.Join(tree, "package.json"))
	if st, err := os.Stat(filepath.Join(tree, "skills/oracles-design/run.sh")); err != nil || st.Mode().Perm() != 0755 {
		t.Error("executable bit lost", st, err)
	}

	for name, header := range map[string]tar.Header{
		"symlink":     {Typeflag: tar.TypeSymlink, Name: "package/docs/key", Linkname: "/etc/hosts"},
		"root link":   {Typeflag: tar.TypeSymlink, Name: "package", Linkname: c.root},
		"hard link":   {Typeflag: tar.TypeLink, Name: "package/docs/key", Linkname: "package/LICENSE"},
		"fifo":        {Typeflag: tar.TypeFifo, Name: "package/docs/key"},
		"unsafe path": {Typeflag: tar.TypeReg, Name: "package/../../docs/key", Linkname: "x"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newDeps(t)
			c.tarball(header)
			out := c.deps(c.repo, "--no-agent-skills")
			c.absent(filepath.Join(c.root, "docs"))
			if name == "unsafe path" { // outside package/: ignored, never written
				c.says(out, "3 skill(s)")
				return
			}
			c.says(out, "oracles: SKIPPED: the @tanstack/oracles tarball holds a")
			c.absent(filepath.Join(c.repo, ".claude"))
		})
	}
	c = newDeps(t)
	c.tarball()
	t.Setenv("FAKE_FAIL", "npm pack")
	c.says(c.deps(c.repo, "--no-agent-skills"), "SKIPPED: 'npm pack @tanstack/oracles@latest' failed: first line")
	t.Setenv("FAKE_FAIL", "")
	c.put(filepath.Join(c.root, "oracles.tgz"), "not a tarball")
	c.says(c.deps(c.repo, "--no-agent-skills"), "tarball could not be extracted")
	t.Setenv("PATH", filepath.Join(c.root, "empty"))
	c.says(c.deps(c.repo, "--no-agent-skills"), "oracles: SKIPPED: npm not found")
	c.absent(filepath.Join(c.repo, ".claude"))
}

func TestGlobalDependencies(t *testing.T) {
	c := newDeps(t)
	c.oracles()
	own := filepath.Join(c.conf, "skills/oracles-explore/SKILL.md")
	c.put(own, "mine")
	tree := filepath.Join(c.home, "oracles")
	// A global install overwrites by default, but only what Talos wrote.
	out := c.deps("--global", "--harness=claude")
	c.says(out, ", 2 skill(s) into "+c.conf+"/skills/")
	c.silent(out, "agent-skills")
	c.want(own, "mine")
	raw, err := os.ReadFile(filepath.Join(c.conf, "skills/oracles-design/SKILL.md"))
	if err != nil || !strings.Contains(string(raw), "Otherwise read `"+tree+"/skills/oracles-design/SKILL.md`") {
		t.Errorf("pointer does not name the global copy: %q %v", raw, err)
	}

	c = newDeps(t)
	c.oracles()
	c.put(filepath.Join(c.conf, "agents/developer.md"), "stale")
	out = c.deps("--global", "--harness=codex")
	c.says(out, "no pointer skills (Claude Code adapter skipped)", "was not refreshed", "install --global --harness claude")
	c.want(filepath.Join(c.home, "oracles/VERSION"), "9.8.7\n")
	c.want(filepath.Join(c.conf, "agents/developer.md"), "stale")
	c.absent(filepath.Join(c.conf, "skills"))
	if calls := c.calls(); len(calls) != 0 {
		t.Error("unexpected calls", calls)
	}
	c.says(c.deps(c.repo, "--no-agent-skills", "--no-oracles", "--local-plugin"), "--local-plugin only applies with --global")
}

func TestBrowserIsPinnedAndOptional(t *testing.T) {
	pkg, err := browserPackage()
	if err != nil || !strings.HasPrefix(pkg, "@playwright/mcp@") {
		t.Fatal(pkg, err)
	}
	for _, bad := range []string{"@playwright/mcp@latest", "@playwright/mcp", "@playwright/mcp@^1.2.3", "@playwright/mcp@1.2.3 --x"} {
		if pinnedBrowser.MatchString(bad) {
			t.Error("accepted unpinned package", bad)
		}
	}
	c := newDeps(t)
	c.put(filepath.Join(c.repo, ".npmrc"), "registry=https://example.invalid\n")
	t.Chdir(c.repo)
	c.deps(c.repo, "--no-agent-skills", "--no-oracles")
	if calls := c.calls(); len(calls) != 0 {
		t.Error("browser installed without the flag", calls)
	}
	for _, args := range [][]string{{c.repo}, {"--global", "--harness=codex"}} {
		c.says(c.deps(append(args, "--no-agent-skills", "--no-oracles", "--with-browser")...), "Chromium installed for "+pkg)
		calls := c.calls()
		if len(calls) != 1 || !strings.HasPrefix(calls[0], "npx -y "+pkg+" install-browser chromium|") || strings.Contains(calls[0], c.repo) {
			t.Error("unexpected npx calls", calls)
		}
	}
	t.Setenv("FAKE_FAIL", "install-browser")
	c.says(c.deps(c.repo, "--no-agent-skills", "--no-oracles", "--with-browser"), "notice: Chromium was not installed", "Run it later: npx -y "+pkg+" install-browser chromium")
}

func TestCancelStopsTheWholeCommand(t *testing.T) {
	c := newDeps(t)
	pid := filepath.Join(c.root, "pid")
	c.put(filepath.Join(c.root, "bin/npm"), "#!/bin/sh\n/bin/sleep 60 &\necho $! > '"+pid+"'\nwait\n")
	t.Setenv("TALOS_ORACLES_SOURCE", "")
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for range 200 {
			if raw, _ := os.ReadFile(pid); len(raw) > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	start := time.Now()
	err := c.options(c.repo, "--no-agent-skills", "--with-browser").Dependencies(ctx)
	if !errors.Is(err, context.Canceled) || time.Since(start) > 20*time.Second {
		t.Fatal("cancellation not honored", err, time.Since(start))
	}
	if calls := c.calls(); len(calls) != 0 {
		t.Error("started another tool after cancellation", calls)
	}
	raw, _ := os.ReadFile(pid)
	for range 200 {
		if exec.Command("/bin/kill", "-0", strings.TrimSpace(string(raw))).Run() != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("a child of the cancelled command survived")
}

func TestLookIgnoresRelativePathEntries(t *testing.T) {
	c := newDeps(t)
	t.Chdir(filepath.Join(c.root, "bin"))
	o := Options{Env: []string{"PATH=" + filepath.Join(c.root, "bin"), fmt.Sprintf("PATH=.%c%s", filepath.ListSeparator, c.repo)}}
	if got := o.look("npm"); got != "" {
		t.Error("used a program of the current directory:", got)
	}
	if !slices.Contains(c.options("--global").Env, "PATH="+filepath.Join(c.root, "bin")) {
		t.Error("fixture PATH not in use")
	}
}

package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/benmarte/talos"
)

const agentSkillsRepo = "https://github.com/addyosmani/agent-skills"

// A third-party document larger than this is not a skill.
const maxVendorFile = 8 << 20

// Dependencies installs the optional third-party content: agent-skills in a
// checkout (Claude Code resolves the plugin's own copy), TanStack Oracles in
// both modes, and the QA browser on request. A source that cannot be fetched is
// reported and skipped; only cancellation stops the installation.
func (o Options) Dependencies(ctx context.Context) error {
	if o.Global {
		if !o.Claude && isRegular(filepath.Join(o.ClaudeDir, "agents", "developer.md")) {
			statusNotice(o.Out, "Claude Code adapter skipped: %s was not refreshed (nothing was changed or deleted). To refresh it, run: %s install --global --harness claude (or --harness claude,<others>).", o.ClaudeDir, shellQuote(o.Executable))
		}
		tree, skills := filepath.Join(o.Home, "oracles"), ""
		if o.Claude {
			skills = filepath.Join(o.ClaudeDir, "skills")
		}
		o.oracles(ctx, tree, skills, tree)
	} else {
		if o.LocalPlugin {
			fmt.Fprintln(o.Out, "notice: --local-plugin only applies with --global (it registers the Claude Code plugin); ignored.")
		}
		o.agentSkills(ctx)
		claude := filepath.Join(o.Target, ".claude")
		o.oracles(ctx, filepath.Join(claude, "oracles"), filepath.Join(claude, "skills"), ".claude/oracles")
	}
	o.browser(ctx)
	return ctx.Err()
}

func (o Options) env(key string) string {
	for _, entry := range slices.Backward(o.Env) {
		if value, ok := strings.CutPrefix(entry, key+"="); ok {
			return value
		}
	}
	return ""
}

// look searches the caller's PATH, never a directory relative to a checkout.
func (o Options) look(program string) string {
	for _, dir := range filepath.SplitList(o.env("PATH")) {
		if !filepath.IsAbs(dir) {
			continue
		}
		path := filepath.Join(dir, program)
		if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() && st.Mode()&0111 != 0 {
			return path
		}
	}
	return ""
}

// command runs one external tool in a session of its own: a fetch must neither
// stop for a prompt on the user's terminal nor outlive a cancelled install.
func (o Options) command(ctx context.Context, dir string, stdout, stderr io.Writer, program string, args ...string) error {
	path := o.look(program)
	if path == "" {
		return fmt.Errorf("%s: %w", program, exec.ErrNotFound)
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = make([]string, 0, len(o.Env)+2)
	for _, entry := range o.Env {
		// An installer started from a Git hook must not redirect a clone.
		switch key, _, _ := strings.Cut(entry, "="); key {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_PREFIX", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE":
		default:
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0")
	if dir != "" {
		cmd.Dir, cmd.Env = dir, append(cmd.Env, "PWD="+dir)
	}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil // it exited 0; a helper it left behind kept the pipe open
	}
	return err
}

// outputLine is one line of a tool's output, short enough for a notice.
func outputLine(rows *statusRows, last bool) string {
	line := bytes.Trim(rows.buf.Bytes(), "\r\n")
	if i := bytes.LastIndexByte(line, '\n'); last && i >= 0 {
		line = line[i+1:]
	} else if i := bytes.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	return strings.ToValidUTF8(string(line[:min(len(line), 200)]), "")
}

// scratch is private and has no symlink in its path, so parentDir accepts it.
func scratch() (string, func(), error) {
	dir, err := os.MkdirTemp("", "talos-deps-*")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	path, err := filepath.EvalSymlinks(dir)
	if err != nil {
		cleanup()
		return "", nil, err
	}
	return path, cleanup, nil
}

// sharedDir creates a directory of a checkout or of the Claude config with the
// user's umask. parentDir checks every component and would make it private.
func sharedDir(dir string) error {
	child := filepath.Join(dir, "x")
	err := parentDir(child, false)
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := sharedDir(filepath.Dir(dir)); err != nil {
		return err
	}
	if err := guard.save(dir); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0777); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return parentDir(child, false)
}

// usableDir reports whether dir exists, or can be created, without a link on
// its path. Nothing is created.
func usableDir(dir string) error {
	if err := parentDir(filepath.Join(dir, "x"), false); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// putShared publishes a file in a directory the user also writes to. old is
// what the ownership decision was made on; nil means the path was free.
func putShared(path string, data []byte, old os.FileInfo) error {
	if err := sharedDir(filepath.Dir(path)); err != nil {
		return err
	}
	mode := os.FileMode(0644)
	if old != nil {
		mode = old.Mode()
	}
	return publish(path, mode, true, func(dst *os.File) error {
		current, err := os.Lstat(path)
		if old == nil && !errors.Is(err, os.ErrNotExist) || old != nil && (err != nil || !unchanged(old, current)) {
			return errors.New("file changed while installing")
		}
		_, err = dst.Write(data)
		return err
	})
}

func unchanged(old, current os.FileInfo) bool {
	return os.SameFile(old, current) && old.Size() == current.Size() && old.ModTime().Equal(current.ModTime())
}

func hasLine(data []byte, want string) bool {
	for line := range bytes.Lines(data) {
		if string(bytes.TrimSuffix(line, []byte("\n"))) == want {
			return true
		}
	}
	return false
}

// skillFile inspects <skills>/<name>/SKILL.md without following a link. st is
// nil when the skill is absent; link is set for a link at either level.
func skillFile(skills, name string) (dest string, st os.FileInfo, link bool, err error) {
	dir := filepath.Join(skills, name)
	dest = filepath.Join(dir, "SKILL.md")
	for _, path := range []string{dir, dest} {
		st, err = os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return dest, nil, false, nil
		}
		if err != nil {
			return dest, nil, false, err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return dest, nil, true, nil
		}
		if path == dir && !st.IsDir() || path == dest && !st.Mode().IsRegular() {
			return dest, nil, false, errors.New("not a plain directory with a plain SKILL.md")
		}
	}
	return dest, st, false, nil
}

// A vendorList records which skills of a shared directory Talos wrote. Only a
// listed skill is refreshed without --force, and nothing is ever deleted.
type vendorList struct {
	path       string
	old        os.FileInfo
	prev, kept map[string]bool
}

func readVendorList(path string) (*vendorList, error) {
	v := &vendorList{path: path, prev: map[string]bool{}, kept: map[string]bool{}}
	data, st, err := readInstruction(path)
	if err != nil {
		return nil, err
	}
	if st != nil && !st.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	v.old = st
	for line := range strings.Lines(strings.ReplaceAll(string(data), "\r", "")) {
		name := strings.TrimSuffix(line, "\n")
		if name != "" && name[0] != '.' && !strings.Contains(name, "/") {
			v.prev[name] = true
		}
	}
	return v, nil
}

// keepDropped keeps a listed skill that upstream no longer ships, on disk and
// in the list.
func (v *vendorList) keepDropped(out io.Writer, label string, upstream map[string]bool) {
	for _, name := range slices.Sorted(maps.Keys(v.prev)) {
		if upstream[name] {
			continue
		}
		if _, st, link, _ := skillFile(filepath.Dir(v.path), name); st != nil || link {
			statusNotice(out, "  %s: no longer upstream: %s", label, name)
			v.kept[name] = true
		}
	}
}

func (v *vendorList) save() error {
	var data []byte
	for _, name := range slices.Sorted(maps.Keys(v.kept)) {
		data = append(append(data, name...), '\n')
	}
	return putShared(v.path, data, v.old)
}

var skillName = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*$`)

// readVendored reads one file of a fetched tree. A link in it could name any
// file of this machine, so neither the file nor its parents may be one.
func readVendored(path string) ([]byte, error) {
	if err := parentDir(path, false); err != nil {
		return nil, err
	}
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > maxVendorFile {
		return nil, errors.New("not a regular file of a usable size")
	}
	data, _, err := readInstruction(path)
	return data, err
}

func (o Options) agentSkills(ctx context.Context) {
	fmt.Fprintln(o.Out)
	if o.NoSkills {
		fmt.Fprintln(o.Out, "agent-skills: skipped (--no-agent-skills).")
		fmt.Fprintln(o.Out, "  The role profiles delegate their methodology to these skills; without")
		fmt.Fprintln(o.Out, "  them each stage falls back to its embedded instructions.")
		return
	}
	repo := o.env("TALOS_AGENT_SKILLS_REPO")
	if repo == "" {
		repo = agentSkillsRepo
	}
	label := repo
	if u, err := url.Parse(repo); err == nil && u.User != nil {
		u.User = nil // a token in the address does not belong in an install log
		label = u.String()
	}
	fmt.Fprintln(o.Out, "agent-skills (required by the role profiles -- Talos installs it for you):")
	skills := filepath.Join(o.Target, ".claude", "skills")
	if err := usableDir(skills); err != nil {
		statusNotice(o.Out, "  SKIPPED: %v; nothing was written to %s", err, skills)
		return
	}
	if o.look("git") == "" {
		fmt.Fprintln(o.Out, "  SKIPPED: git not found. Install agent-skills manually:")
		statusNotice(o.Out, "    %s", label)
		return
	}
	tmp, cleanup, err := scratch()
	if err != nil {
		statusNotice(o.Out, "  SKIPPED: %v", err)
		return
	}
	defer cleanup()
	clone := filepath.Join(tmp, "agent-skills")
	// The caller's directory: a fixture override may be a relative path.
	err = o.command(ctx, "", io.Discard, io.Discard, "git", "-c", "core.hooksPath="+os.DevNull, "clone", "--depth", "1", "--quiet", "--", repo, clone)
	if st, statErr := os.Lstat(filepath.Join(clone, "skills")); err != nil || statErr != nil || !st.IsDir() {
		statusNotice(o.Out, "  SKIPPED: could not fetch %s (offline?).", label)
		fmt.Fprintln(o.Out, "           The pipeline still runs; roles fall back to their embedded")
		fmt.Fprintln(o.Out, "           instructions. Re-run this installer when you have network.")
		return
	}
	if err := o.vendorAgentSkills(clone, skills); err != nil {
		statusNotice(o.Out, "  notice: %v", err)
		return
	}
	statusNotice(o.Out, "  source:    %s (MIT, unmodified)", label)
	fmt.Fprintln(o.Out, "  skip with: --no-agent-skills")
}

// vendorAgentSkills copies every upstream skill. With no list, a licence left
// by an installer from before the list means that every upstream-named skill
// was vendored. Any other existing skill is the user's own.
func (o Options) vendorAgentSkills(clone, skills string) error {
	list, err := readVendorList(filepath.Join(skills, ".agent-skills-manifest"))
	if err != nil {
		return fmt.Errorf("%s/.agent-skills-manifest: %w; the skills were left unchanged", skills, err)
	}
	license := filepath.Join(skills, "AGENT-SKILLS-LICENSE")
	legacy := list.old == nil && isRegular(license)
	entries, err := os.ReadDir(filepath.Join(clone, "skills"))
	if err != nil {
		return err
	}
	upstream := map[string]bool{}
	added, updated := 0, 0
	for _, entry := range entries {
		name := entry.Name()
		if name[0] == '.' || entry.Type().IsRegular() {
			continue
		}
		data, err := readVendored(filepath.Join(clone, "skills", name, "SKILL.md"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		upstream[name] = true
		listed := list.prev[name]
		if listed {
			list.kept[name] = true
		}
		if err == nil && !skillName.MatchString(name) {
			err = errors.New("unusable skill name")
		}
		if err != nil {
			statusNotice(o.Out, "  notice: upstream skill %s was not copied: %v", name, err)
			continue
		}
		dest, st, link, err := skillFile(skills, name)
		switch {
		case err != nil:
			statusNotice(o.Out, "  notice: could not write %s: %v", dest, err)
			continue
		case link:
			statusNotice(o.Out, "  skip (symlink): %s", dest)
			continue
		case st != nil && !listed && !legacy && !o.Force:
			statusNotice(o.Out, "  skip (exists): %s  (pass --force to overwrite)", dest)
			continue
		}
		if err := putShared(dest, data, st); err != nil {
			statusNotice(o.Out, "  notice: could not write %s: %v", dest, err)
			if legacy && st != nil {
				list.kept[name] = true
			}
			continue
		}
		list.kept[name] = true
		if st == nil {
			added++
		} else {
			updated++
		}
	}
	list.keepDropped(o.Out, "agent-skills", upstream)
	// The list goes first, even when empty: beside a licence alone, the next
	// run would take a skipped skill for a vendored one.
	if err := list.save(); err != nil {
		statusNotice(o.Out, "  notice: could not write %s: %v", list.path, err)
	} else {
		o.agentSkillsLicense(clone, license)
	}
	statusNotice(o.Out, "  installed: %d new, updated: %d skill(s) into %s/", added, updated, skills)
	return nil
}

func (o Options) agentSkillsLicense(clone, dest string) {
	for _, name := range []string{"LICENSE", "LICENSE.md"} {
		data, err := readVendored(filepath.Join(clone, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		var st os.FileInfo
		if err == nil {
			st, err = os.Lstat(dest)
			if errors.Is(err, os.ErrNotExist) {
				st, err = nil, nil
			}
		}
		if err == nil {
			err = putShared(dest, data, st)
		}
		if err != nil {
			statusNotice(o.Out, "  notice: could not write %s: %v", dest, err)
		}
		return
	}
}

var pinnedBrowser = regexp.MustCompile(`^@playwright/mcp@[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?$`)

// browserPackage is the exact @playwright/mcp release the QA stage starts; the
// shipped MCP template is the only place that names it.
func browserPackage() (string, error) {
	raw, err := fs.ReadFile(talos.Assets(), "templates/mcp/playwright.json")
	if err != nil {
		return "", err
	}
	var config struct {
		Servers map[string]struct {
			Args []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		return "", err
	}
	for _, arg := range config.Servers["playwright"].Args {
		if pinnedBrowser.MatchString(arg) {
			return arg, nil
		}
	}
	return "", errors.New("the Playwright template pins no @playwright/mcp version")
}

func (o Options) browser(ctx context.Context) {
	if !o.Browser {
		return
	}
	fmt.Fprintln(o.Out, "\nBrowser (qa.browser: playwright):")
	pkg, err := browserPackage()
	if err != nil {
		statusNotice(o.Err, "  notice: Chromium was not installed: %v", err)
		return
	}
	// Not the current directory: npx prefers a package and a registry setting
	// that it finds in a checkout.
	tmp, cleanup, err := scratch()
	if err == nil {
		defer cleanup()
		err = o.command(ctx, tmp, o.Out, o.Err, "npx", "-y", pkg, "install-browser", "chromium")
	}
	if err != nil {
		statusNotice(o.Err, "  notice: Chromium was not installed (needs npx and network): %v. Run it later: npx -y %s install-browser chromium", err, pkg)
		return
	}
	fmt.Fprintf(o.Out, "  Chromium installed for %s; set \"qa\": {\"browser\": \"playwright\"} in a repo's talos.pipeline.json to use it.\n", pkg)
}

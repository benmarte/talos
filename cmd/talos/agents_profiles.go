package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode"

	"github.com/benmarte/talos"
	"github.com/benmarte/talos/internal/install"
	"github.com/benmarte/talos/internal/runner"
)

type agentFiles struct {
	dir, home string
}

func agentFilesFor(dir string) agentFiles {
	home := os.Getenv("TALOS_HOME")
	if home == "" {
		if user, err := os.UserHomeDir(); err == nil {
			home = filepath.Join(user, ".talos")
		}
	}
	if home != "" && !filepath.IsAbs(home) {
		home = filepath.Join(dir, home)
	}
	return agentFiles{dir, home}
}

// Role and skill files must not redirect a prompt into another checkout or
// an operator's private files. Check each component below the selected root.
func agentRegular(root, rel string) bool {
	if root == "" || strings.ContainsFunc(root, unicode.IsControl) {
		return false
	}
	for name := rel; name != "."; name = filepath.Dir(name) {
		info, err := os.Lstat(filepath.Join(root, name))
		if err != nil || name == rel && !info.Mode().IsRegular() || name != rel && !info.IsDir() {
			return false
		}
	}
	return true
}

func (f agentFiles) path(role string) string {
	name := role + ".md"
	for _, folder := range []string{".claude/agents", ".agents/talos/agents"} {
		rel := filepath.Join(folder, name)
		if agentRegular(f.dir, rel) {
			return filepath.Join(f.dir, rel)
		}
	}
	roots := []string{f.home}
	if user, err := os.UserHomeDir(); err == nil && filepath.Join(user, ".talos") != f.home {
		roots = append(roots, filepath.Join(user, ".talos"))
	}
	roots = append(roots, os.Getenv("CLAUDE_PLUGIN_ROOT"))
	for {
		rel := filepath.Join("agents", name)
		for _, root := range roots {
			// Beside v0.29.0's scripts, agents/ holds their role files, and the
			// native ones are only in the plugin.
			if native := filepath.Join("share/plugin", rel); filepath.IsAbs(root) && install.ShellScripts(root) && agentRegular(root, native) {
				return filepath.Join(root, native)
			}
			if filepath.IsAbs(root) && agentRegular(root, rel) {
				return filepath.Join(root, rel)
			}
		}
		if local := filepath.Join(".claude/talos", rel); agentRegular(f.dir, local) {
			return filepath.Join(f.dir, local)
		}
		if name != "threat.md" {
			return ""
		}
		name = "security.md"
	}
}

func openAgentFile(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, os.ErrInvalid
	}
	return file, nil
}

func (f agentFiles) read(role, pinned string) ([]byte, error) {
	path := pinned
	if path == "" {
		path = f.path(role)
	}
	if path != "" {
		file, err := openAgentFile(path)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		return io.ReadAll(file)
	}
	if role == "threat" {
		role = "security"
	}
	return fs.ReadFile(talos.Assets(), "agents/"+role+".md")
}

func (f agentFiles) print(ctx context.Context, args []string, out, stderr io.Writer) int {
	role := args[1]
	switch args[0] {
	case "--resolve-skills":
		if err := f.skills(role, out); err != nil {
			fmt.Fprintln(stderr, "agents: cannot list skills")
			return 1
		}
		return 0
	case "--base-profile":
		// The checkout can be on the PR head. The fallback for a judgment
		// must come from the binary, not a working tree or a relative home.
		install, cleanup, err := talos.Materialize("")
		if err != nil {
			return agentError(stderr, err)
		}
		defer cleanup()
		text, err := runner.BaseRoleProfile(ctx, f.dir, install, role, args[2])
		if err != nil {
			return agentError(stderr, err)
		}
		if _, err := io.WriteString(out, text); err != nil {
			return 1
		}
		return 0
	default:
		if path := f.path(role); path != "" {
			return agentLine(out, path)
		}
		fmt.Fprintf(stderr, "pipeline-agent: role definition not found: %s\n  looked in: %q, %q, %q and the plugin's agents directory\n", role,
			filepath.Join(f.dir, ".claude/agents"), filepath.Join(f.dir, ".agents/talos/agents"), filepath.Join(f.home, "agents"))
		return 1
	}
}

func (f agentFiles) skills(role string, out io.Writer) error {
	dir := filepath.Join("agents", role, "skills")
	winners := make(map[string]string)
	for _, scope := range []struct{ root, rel, kind string }{
		{f.dir, dir, "role"}, {f.home, dir, "role"}, {f.dir, "skills", "repo"}, {f.home, "skills", "global"},
	} {
		if scope.root == "" {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(scope.root, scope.rel))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			if !entry.IsDir() || winners[name] != "" || !agentRole.MatchString(name) {
				continue
			}
			rel := filepath.Join(scope.rel, name, "SKILL.md")
			if agentRegular(scope.root, rel) {
				winners[name] = fmt.Sprintf("skill=%s scope=%s path=%s", name, scope.kind, filepath.Join(scope.root, rel))
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(winners)) {
		if _, err := fmt.Fprintln(out, winners[name]); err != nil {
			return err
		}
	}
	return nil
}

func agentFrontmatterModel(path string) bool {
	file, err := openAgentFile(path)
	if err != nil {
		return false
	}
	defer file.Close()
	s := bufio.NewScanner(io.LimitReader(file, 64<<10))
	if !s.Scan() || s.Text() != "---" {
		return false
	}
	for s.Scan() && s.Text() != "---" {
		if strings.HasPrefix(s.Text(), "model:") {
			return true
		}
	}
	return false
}

func (f agentFiles) warnProfiles(role string, native bool, stderr io.Writer) {
	claude := os.Getenv("CLAUDE_CONFIG_DIR")
	if claude == "" && os.Getenv("HOME") != "" {
		claude = filepath.Join(os.Getenv("HOME"), ".claude")
	}
	local := filepath.Join(f.dir, ".claude")
	for _, root := range []string{local, claude} {
		rel := filepath.Join("agents", role+".md")
		path := filepath.Join(root, rel)
		if agentRegular(root, rel) && agentFrontmatterModel(path) {
			fmt.Fprintf(stderr, "pipeline-agent: [warn] %s still sets model: in its frontmatter; it applies whenever the config resolves empty -- remove the line so the Talos config is the only source\n", path)
		}
	}
	rel := filepath.Join(".agents/talos/agents", role+".md")
	if !agentRegular(f.dir, rel) {
		return
	}
	neutral := filepath.Join(f.dir, rel)
	preferred := filepath.Join(local, "agents", role+".md")
	if agentRegular(f.dir, filepath.Join(".claude/agents", role+".md")) {
		fmt.Fprintf(stderr, "pipeline-agent: [warn] %s is shadowed by %s; the adapter and pi inline paths read the .claude/agents file\n", neutral, preferred)
	} else if native {
		fmt.Fprintf(stderr, "pipeline-agent: [warn] %s is read only by the adapter and pi inline paths; the native Claude path does not read it -- put the profile in %s for role %s\n", neutral, preferred, role)
	}
}

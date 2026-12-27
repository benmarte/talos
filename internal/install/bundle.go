package install

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/benmarte/talos"
)

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Only shipped playbooks go through this translation. Issue text, user role
// overrides and configured commands are never rewritten.
func nativePlaybook(text, program string) string {
	if i := strings.Index(text, "**Script location:**"); i >= 0 {
		if j := strings.Index(text[i:], "**Refs.**"); j >= 0 {
			text = text[:i] + text[i+j:]
		} else if j := strings.Index(text[i:], "\n---\n"); j >= 0 {
			text = text[:i] + text[i+j:]
		}
	}
	if i := strings.Index(text, "Wire only when `<scripts>`"); i >= 0 {
		if j := strings.Index(text[i:], "\n\n"); j >= 0 {
			text = text[:i] + "Wire only the installed Talos executable, never a copy from a repository." + text[i+j:]
		}
	}
	run := shellQuote(program)
	pairs := []string{
		"`scripts/` below means the `Talos scripts:` dir of your prompt (`bash <dir>/pipeline-x.sh`)", "Use the installed Talos executable below",
		"`scripts/` is the `Talos scripts:` dir of your prompt (`bash <dir>/pipeline-x.sh`)", "Use the installed Talos executable below",
		`bash "<scripts>/talos-statusline.sh"`, run + " statusline", ` "<scripts>"`, "",
		`bash <scripts>/talos-statusline.sh`, run + " statusline", `bash <talos-checkout>/install.sh`, run + " install",
		"with `<scripts>` the directory resolved at the top, made absolute", "use the installed executable",
		"scripts/pipeline-defaults.sh", run + " config --show",
	}
	for _, entry := range [][2]string{{"talos", ""}, {"install", " install"}, {"pipeline-agent", " agents"}, {"pipeline-config", " config"}, {"pipeline-status", " board"}, {"talos-statusline", " statusline"}, {"bootstrap-board", " bootstrap-board"}, {"bootstrap-labels", " bootstrap-labels"}, {"pipeline-draft-check", " draft-check"}, {"pipeline-criteria", " criteria"}, {"pipeline-vcs", " vcs"}, {"pipeline-notify", " notify"}, {"pipeline-verify", " verify"}, {"pipeline-hooks", " hooks"}, {"pipeline-mergebase", " mergebase"}, {"pipeline-worktree", " worktree"}, {"pipeline-instructions", " instructions"}, {"pipeline-events", " events"}} {
		for _, prefix := range []string{"bash scripts/", "bash ", "scripts/", ""} {
			pairs = append(pairs, prefix+entry[0]+".sh", run+entry[1])
		}
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

// ShellScripts reports whether home still holds the shell scripts of v0.29.0 or
// earlier, by the two files through which those scripts find their role files in
// home/agents. Aliases, timers and runs that began before the upgrade use them.
func ShellScripts(home string) bool {
	return regularFile(filepath.Join(home, "scripts/pipeline-agent.sh")) || regularFile(filepath.Join(home, "scripts/pipeline-vcs.sh"))
}

// The scripts follow links here, so this does too.
func regularFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// shellRole leaves a role file to the scripts that read it. Their permission
// rules allow the scripts and not the native program, so a stage given the
// native text could carry out none of its commands. Only a copy that an earlier
// native install put there is replaced, by the text the scripts shipped with.
func (o Options) shellRole(name string, shipped, native []byte, last string) error {
	file := filepath.Join(o.Home, name)
	data, st, err := readInstruction(file)
	switch {
	case st == nil && err == nil:
		return nil // the scripts say that it is missing
	case err != nil || !st.Mode().IsRegular():
		statusNotice(o.Out, "notice: %s cannot be checked; left unchanged for the shell scripts", file)
		return nil
	case digest(data) != last && !bytes.Equal(data, native):
		if bytes.Contains(data, []byte(shellQuote(o.Executable))) {
			statusNotice(o.Out, "notice: %s has been edited and names the native program, which the shell scripts in %s do not let an agent run; left unchanged", file, filepath.Join(o.Home, "scripts"))
		}
		return nil
	case bytes.Equal(data, shipped):
		return nil
	case o.NoOverwrite:
		statusNotice(o.Out, "notice: %s is the native role file, which the shell scripts in %s cannot carry out; repeat the install without --no-overwrite to put theirs back", file, filepath.Join(o.Home, "scripts"))
		return nil
	}
	if err := writeFile(file, shipped, 0600, true); err != nil {
		return err
	}
	statusNotice(o.Out, "restored for the shell scripts: %s", file)
	return nil
}

func (o Options) render(name string, data []byte) (string, []byte, error) {
	switch name {
	case "buzz-plugin/manifest.template.json":
		var m struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			Version     int    `json:"apiVersion"`
			Description string `json:"description"`
			Host        struct {
				Files     bool `json:"files"`
				Processes []struct {
					ID      string   `json:"id"`
					Program string   `json:"program"`
					Args    []string `json:"args"`
				} `json:"processes"`
			} `json:"host"`
		}
		if json.Unmarshal(data, &m) != nil || len(m.Host.Processes) != 1 || m.Host.Processes[0].ID != "talos" {
			return "", nil, errors.New("invalid Buzz manifest")
		}
		proc := &m.Host.Processes[0]
		proc.Program = o.Executable
		proc.Args = []string{"buzz"}
		body, err := json.MarshalIndent(m, "", "  ")
		return "buzz-plugin/manifest.json", append(body, '\n'), err
	case "buzz-plugin/plugin.js":
		home, err := json.Marshal(o.Home)
		if err != nil {
			return "", nil, err
		}
		data = bytes.ReplaceAll(data, []byte("talos.sh map"), []byte("talos map"))
		data = bytes.ReplaceAll(data, []byte(`"__TALOS_HOME__"`), home)
	case "hooks/hooks.json":
		original, _ := json.Marshal(`"${CLAUDE_PLUGIN_ROOT}/scripts/talos-usage-hook.sh"`)
		cmd, _ := json.Marshal(shellQuote(o.Executable) + " usage-hook")
		if bytes.Count(data, original) != 1 {
			return "", nil, errors.New("invalid usage hook manifest")
		}
		data = bytes.Replace(data, original, cmd, 1)
	default:
		if strings.HasPrefix(name, "skills/") || strings.HasPrefix(name, "agents/") {
			data = []byte(nativePlaybook(string(data), o.Executable))
		}
	}
	return name, data, nil
}

func digest(data []byte) string { v := sha256.Sum256(data); return hex.EncodeToString(v[:]) }

func (o Options) previousAgents() map[string]string {
	result := make(map[string]string)
	files, _ := fs.Glob(talos.Assets(), "agents/*.md")
	for _, name := range files {
		path := filepath.Join(o.Home, name)
		if parentDir(path, false) != nil {
			continue
		}
		if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 {
			continue
		}
		if data, err := os.ReadFile(path); err == nil {
			result[filepath.Base(name)] = digest(data)
		}
	}
	return result
}

func prunable(name string) bool {
	if !fs.ValidPath(name) {
		return false
	}
	if skill, ok := strings.CutPrefix(name, "skills/"); ok {
		_, rest, _ := strings.Cut(skill, "/")
		return strings.HasPrefix(rest, "refs/")
	}
	return strings.HasPrefix(name, "templates/") || strings.HasPrefix(name, "buzz-plugin/") || strings.HasPrefix(name, "share/plugin/")
}

// Own only the native distribution, never a previous shell installation's
// manifest. An obsolete file is pruned only if its last installed hash matches.
func (o Options) bundle(ctx context.Context) error {
	const manifest = ".native-manifest.json"
	previous := map[string]string{}
	installed := map[string]string{}
	file := filepath.Join(o.Home, manifest)
	if st, err := os.Lstat(file); err == nil {
		if !st.Mode().IsRegular() || st.Size() > 1<<20 {
			return errors.New("unsafe native installation manifest")
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		if json.Unmarshal(raw, &previous) != nil || previous == nil {
			return errors.New("invalid native installation manifest")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	put := func(name string, data []byte) error {
		path := filepath.Join(o.Home, name)
		if o.NoOverwrite {
			if err := parentDir(path, true); err != nil {
				return err
			}
			if st, err := os.Lstat(path); err == nil && st.Mode().IsRegular() {
				if old, ok := previous[name]; ok {
					installed[name] = old
				}
				return nil
			}
		}
		if err := writeFile(path, data, 0600, !o.NoOverwrite); err != nil {
			return err
		}
		installed[name] = digest(data)
		return nil
	}
	shell := ShellScripts(o.Home)
	for _, source := range []fs.FS{talos.Assets(), talos.Distribution()} {
		err := fs.WalkDir(source, ".", func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return nil
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if name == "agents/shipped-hashes.txt" {
				return nil
			}
			data, err := fs.ReadFile(source, name)
			if err != nil {
				return err
			}
			shipped := data
			name, data, err = o.render(name, data)
			if err != nil {
				return err
			}
			// The local marketplace root is deliberately separate from the home:
			// Claude may copy the entire plugin into its cache. Never include user
			// config, event logs, the registry, tokens or credential material there.
			pluginOnly := strings.HasPrefix(name, ".claude-plugin/") || strings.HasPrefix(name, "hooks/")
			if pluginOnly || strings.HasPrefix(name, "skills/") || strings.HasPrefix(name, "agents/") || strings.HasPrefix(name, "templates/") {
				if err := put("share/plugin/"+name, data); err != nil {
					return err
				}
			}
			if pluginOnly {
				return nil
			}
			if shell && strings.HasPrefix(name, "agents/") {
				return o.shellRole(name, shipped, data, previous[name])
			}
			return put(name, data)
		})
		if err != nil {
			return err
		}
	}
	if err := writeFile(filepath.Join(o.Home, "talos.pipeline.schema.json"), talos.SettingsSchema(), 0600, true); err != nil {
		return err
	}
	for name, hash := range previous {
		if _, ok := installed[name]; ok {
			continue
		}
		if o.NoOverwrite {
			installed[name] = hash
			continue
		}
		if !prunable(name) {
			continue
		}
		path := filepath.Join(o.Home, name)
		if err := parentDir(path, false); err != nil {
			continue
		}
		st, err := os.Lstat(path)
		if err != nil || !st.Mode().IsRegular() || st.Size() > 16<<20 {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil || digest(raw) != hash {
			continue
		}
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("obsolete asset %s: %w", name, err)
		}
	}
	raw, err := json.MarshalIndent(installed, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(file, append(raw, '\n'), 0600, true)
}

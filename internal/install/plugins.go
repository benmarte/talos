package install

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/benmarte/talos"
)

const (
	claudeAgentMarker = "<!-- talos:agent -->"
	retiredMarker     = "<!-- talos:alias -->"
	talosPlugin       = "talos@talos"
	agentSkillsPlugin = "agent-skills@talos"
)

// ClaudeAdapter owns what a global install writes under the Claude config,
// except the status line and the Oracles pointers: the role profiles in
// agents/, the plugin registration, and the removal of skills from before the
// plugin. Registration is best effort, and registered says whether it worked;
// a profile that cannot be written is an error.
func (o Options) ClaudeAdapter(ctx context.Context) (registered bool, err error) {
	if !o.Global || !o.Claude {
		return false, ctx.Err()
	}
	fmt.Fprintln(o.Out)
	statusNotice(o.Out, "Claude Code adapter (%s):", o.ClaudeDir)
	failed := o.claudeAgents()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	registered = o.claudePlugin(ctx)
	if err := ctx.Err(); err != nil {
		return registered, err
	}
	if o.deferCleanup {
		return registered, failed
	}
	statusNotice(o.Out, "  Retired bare skills (%s/skills):", o.ClaudeDir)
	for _, skill := range [][2]string{{"pipeline", "pipeline"}, {"pipeline-setup", "pipeline-setup"}, {"talos-resume", "resume"}} {
		if err := o.removeRetiredSkill(skill[0], skill[1], registered); err != nil {
			statusNotice(o.Out, "    notice: %s/skills/%s: %v; left untouched.", o.ClaudeDir, skill[0], err)
		}
	}
	return registered, failed
}

// claudeAgents copies the role profiles to where Claude Code discovers
// subagents. The user keeps their own there, so every copy ends with a marker.
func (o Options) claudeAgents() error {
	dir := filepath.Join(o.ClaudeDir, "agents")
	if err := usableDir(dir); err != nil {
		statusNotice(o.Out, "  notice: %v; the role profiles were not written to %s.", err, dir)
		return nil
	}
	names, err := fs.Glob(talos.Assets(), "agents/*.md")
	if err != nil {
		return err
	}
	var failed []error
	for _, name := range names {
		if err := o.claudeAgent(name, filepath.Join(dir, path.Base(name))); err != nil {
			failed = append(failed, fmt.Errorf("role profile %s: %w", path.Base(name), err))
		}
	}
	return errors.Join(failed...)
}

func (o Options) claudeAgent(name, dest string) error {
	old, st, err := readInstruction(dest)
	switch {
	case st != nil && !st.Mode().IsRegular():
		statusNotice(o.Out, "  notice: %s is a symlink or not a regular file; left untouched.", dest)
		return nil
	case err != nil:
		statusNotice(o.Out, "  notice: %s: %v; left untouched.", dest, err)
		return nil
	case st != nil && o.NoOverwrite:
		statusNotice(o.Out, "  skip (exists): %s  (pass --force to overwrite)", dest)
		return nil
	case st != nil && !o.Force && !o.ownsAgent(path.Base(name), old):
		statusNotice(o.Out, "  skip (not written by Talos): %s  (pass --force to replace it; for one repo, put your profile in <repo>/.claude/agents/%s)", dest, path.Base(name))
		return nil
	}
	data, err := fs.ReadFile(talos.Assets(), name)
	if err != nil {
		return err
	}
	if _, data, err = o.render(name, data); err != nil {
		return err
	}
	data = append(terminateInstruction(data), claudeAgentMarker+"\n"...)
	if st == nil || !bytes.Equal(old, data) {
		if err := putShared(dest, data, st); err != nil {
			return err
		}
	}
	statusNotice(o.Out, "  installed: %s", dest)
	return nil
}

// ownsAgent recognizes the marker, or an unedited copy from before the marker:
// what this installation's home held before this run, or any version shipped.
// The second covers another Claude config that shares the home.
func (o Options) ownsAgent(base string, data []byte) bool {
	return hasLine(data, claudeAgentMarker) || digest(data) == o.PreviousAgents[base] || shippedAgent(strings.TrimSuffix(base, ".md"), data)
}

// shipped-hashes.txt lists the first 12 digits of each version's Git blob name.
func shippedAgent(role string, data []byte) bool {
	list, err := fs.ReadFile(talos.Distribution(), "agents/shipped-hashes.txt")
	if err != nil {
		return false
	}
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(data))
	h.Write(data)
	return hasLine(list, role+" "+hex.EncodeToString(h.Sum(nil))[:12])
}

// claude runs `claude plugin <args>` and returns its output. The directory is
// the installation's own, so no checkout's Claude settings take part.
func (o Options) claude(ctx context.Context, args ...string) (*statusRows, error) {
	var rows statusRows
	return &rows, o.command(ctx, o.Home, &rows, &rows, "claude", append([]string{"plugin"}, args...)...)
}

func pluginFailure(rows *statusRows, err error) string {
	if line := outputLine(rows, true); line != "" {
		return line
	}
	return err.Error()
}

// marketplace reports how the Claude config knows the talos marketplace:
// absent, dir (value is its path), other (value is its source), or unknown when
// the list cannot be read. Nothing is guessed from an unreadable list.
func (o Options) marketplace(ctx context.Context) (kind, value string) {
	var rows statusRows
	if o.command(ctx, o.Home, &rows, io.Discard, "claude", "plugin", "marketplace", "list", "--json") != nil {
		return "unknown", ""
	}
	var list []json.RawMessage
	if json.Unmarshal(rows.buf.Bytes(), &list) != nil || list == nil {
		return "unknown", ""
	}
	for _, raw := range list {
		var entry map[string]any
		if json.Unmarshal(raw, &entry) != nil || entry["name"] != "talos" {
			continue
		}
		if dir, ok := entry["path"].(string); ok && dir != "" && entry["source"] == "directory" && !strings.ContainsAny(dir, "\n\t") {
			return "dir", dir
		}
		if source, ok := entry["source"].(string); ok {
			return "other", source
		}
		return "other", "?"
	}
	return "absent", ""
}

func sameDir(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

// claudePlugin registers the isolated plugin tree as the talos marketplace and
// installs talos@talos from it, so /talos:<command> exists. It reports whether
// the install succeeded, which is what allows the retired skills to go. The
// home itself is never registered: Claude may copy a whole marketplace.
func (o Options) claudePlugin(ctx context.Context) bool {
	manual := "register it from inside Claude Code: /plugin marketplace add " + o.Plugin + ", then /plugin install " + talosPlugin
	say := func(format string, args ...any) { statusNotice(o.Out, "    "+format, args...) }
	fmt.Fprintln(o.Out, "  Plugin (/talos:<command>):")
	if o.look("claude") == "" {
		say("notice: claude is not on PATH, so the talos plugin was not registered and there are no /talos:* commands yet; %s.", manual)
		return false
	}
	if _, err := o.claude(ctx, "--help"); err != nil {
		say("notice: this Claude Code has no 'claude plugin' subcommand (update it), so the talos plugin was not registered; %s.", manual)
		return false
	}
	manifest := filepath.Join(o.Plugin, ".claude-plugin", "marketplace.json")
	if parentDir(manifest, false) != nil || !isRegular(manifest) {
		say("notice: %s not found, so the talos plugin was not registered.", manifest)
		return false
	}
	kind, value := o.marketplace(ctx)
	add, kept := true, false
	switch kind {
	case "absent":
	case "dir":
		reason := ""
		switch {
		case sameDir(value, o.Plugin):
			add = false
		case o.LocalPlugin: // an explicit request wins over the other two flags
		case o.KeepMarketplace:
			reason = "--keep-marketplace"
		case o.NoOverwrite:
			reason = "--no-overwrite"
		}
		if reason != "" {
			say("notice: the talos marketplace points at %s, not this installation (%s); left as is (%s), so /talos:* installs from there.", value, o.Plugin, reason)
			add, kept = false, true
		}
	case "other":
		// Another source already provides the namespace, and adding a name from
		// a different source is not known to replace it: remove it first, and
		// only when --local-plugin asks for exactly that.
		if !o.LocalPlugin {
			say("notice: the talos marketplace is already registered from a non-directory source (%s); left as is (pass --local-plugin to track this installation instead).", value)
			add, kept = false, true
		} else if rows, err := o.claude(ctx, "marketplace", "remove", "talos", "--json"); err != nil {
			say("notice: 'claude plugin marketplace remove' failed, so the talos marketplace (%s) and plugin were left as they were: %s", value, pluginFailure(rows, err))
			say("        To track this installation yourself: claude plugin marketplace remove talos, then claude plugin marketplace add %s, then claude plugin install %s.", shellQuote(o.Plugin), talosPlugin)
			return false
		}
	default:
		say("notice: could not read 'claude plugin marketplace list --json', so the talos plugin was not registered; %s.", manual)
		return false
	}
	if o.LocalPlugin {
		say("--local-plugin: the talos marketplace is this installation (%s). To switch back to the GitHub release source:", o.Plugin)
		say("  claude plugin marketplace remove talos")
		say("  claude plugin marketplace add benmarte/talos")
		say("  claude plugin install %s", talosPlugin)
	}
	if add {
		if rows, err := o.claude(ctx, "marketplace", "add", o.Plugin, "--json"); err != nil {
			say("notice: 'claude plugin marketplace add' failed, so the talos plugin was not registered: %s", pluginFailure(rows, err))
			if kind == "other" {
				say("        the previous talos registration (source: %s) was already removed. To put it back: claude plugin marketplace add benmarte/talos, then claude plugin install %s.", value, talosPlugin)
			}
			return false
		}
		if kind == "dir" {
			say("marketplace: talos repointed from %s to %s (pass --keep-marketplace to leave an existing registration as it is)", value, o.Plugin)
		} else {
			say("marketplace: talos added from %s", o.Plugin)
		}
	}
	say("note: installing the plugin also installs its agent-skills dependency (github.com/addyosmani/agent-skills, needs network), even with --no-agent-skills.")
	if rows, err := o.claude(ctx, "install", talosPlugin, "--json"); err != nil {
		say("notice: 'claude plugin install %s' failed: %s", talosPlugin, pluginFailure(rows, err))
		say("        Nothing was deleted. After fixing that, re-run this installer or %s.", manual)
		return false
	}
	if kept {
		say("registered: %s (user scope), from the talos marketplace left as is (%s), not from this installation (%s), so updates here do not reach /talos:*; pass --local-plugin to track this installation instead.", talosPlugin, value, o.Plugin)
	} else {
		say("registered: %s (user scope). The marketplace is the local directory %s; depending on its version, Claude Code reads the plugin from that folder or from a versioned copy, so restart open Claude Code sessions (or run /reload-plugins) to load it.", talosPlugin, o.Plugin)
	}
	// Installing leaves an installed plugin, or dependency, at its version.
	// Exit 0 also means already current, so success claims no change.
	if rows, err := o.claude(ctx, "update", talosPlugin, "--json"); err != nil {
		say("notice: 'claude plugin update %s' failed: %s -- to update it yourself: claude plugin update %[1]s", talosPlugin, pluginFailure(rows, err))
	} else {
		say("talos: update check finished (%s); nothing changes if it was already current", talosPlugin)
	}
	say("to see which files Claude Code uses: claude plugin list --json, %s entry. If readFromFolder is set, it reads the marketplace folder and installPath may be an old copy; if not, it loads the copy at installPath.", talosPlugin)
	if !o.NoSkills {
		if rows, err := o.claude(ctx, "update", agentSkillsPlugin, "--json"); err != nil {
			say("notice: 'claude plugin update %s' failed: %s -- to update it yourself: claude plugin update %[1]s", agentSkillsPlugin, pluginFailure(rows, err))
		} else {
			say("agent-skills: updated to the latest (%s)", agentSkillsPlugin)
		}
	}
	return true
}

// retiredCopy recognizes a full copy from before the alias marker: a skill with
// the old command's name that also uses a Talos script or config. A skill that
// merely has the same name does not qualify.
func retiredCopy(data []byte, name string) bool {
	first, found := true, false
	for line := range bytes.Lines(data) {
		text := string(bytes.TrimSuffix(line, []byte("\n")))
		if first != (text == "---") {
			break
		}
		first = false
		if value, ok := strings.CutPrefix(text, "name:"); ok {
			found = strings.ReplaceAll(strings.TrimLeft(value, " \t"), `"`, "") == name
			break
		}
	}
	if !found {
		return false
	}
	for _, used := range []string{"pipeline-vcs.sh", "pipeline-config.sh", "talos.pipeline."} {
		if bytes.Contains(data, []byte(used)) {
			return true
		}
	}
	return false
}

// removeRetiredSkill removes a bare skill that an older installer wrote, once
// the plugin provides the command. Until then it is the only way to run it.
func (o Options) removeRetiredSkill(dir, name string, registered bool) error {
	skills := filepath.Join(o.ClaudeDir, "skills")
	if err := usableDir(skills); err != nil {
		return err
	}
	dest, st, link, err := skillFile(skills, dir)
	if link {
		return errors.New("is a symlink")
	}
	if err != nil || st == nil {
		return err
	}
	data, st, err := readInstruction(dest)
	if err != nil || st == nil || !hasLine(data, retiredMarker) && !retiredCopy(data, name) {
		return err
	}
	if !registered {
		statusNotice(o.Out, "    kept (the talos plugin is not registered, so this is still the only way to run it): %s", dest)
		return nil
	}
	if current, err := os.Lstat(dest); err != nil || !unchanged(st, current) {
		return errors.New("file changed while installing")
	}
	if err := removeFile(dest); err != nil {
		return err
	}
	// Never back up or restore a user's other files alongside the alias.
	parent := filepath.Dir(dest)
	if names, err := os.ReadDir(parent); err == nil && len(names) == 0 {
		_ = removeFile(parent)
	}
	statusNotice(o.Out, "    removed: %s", dest)
	return nil
}

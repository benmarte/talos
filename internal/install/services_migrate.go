package install

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/benmarte/talos"
)

// migrateServices moves what a v0.29.0 install wired into the user's
// environment over to the native program: the dashboard login service, the
// quality wakeups, the status lines (Claude Code, Antigravity, Cursor, pi),
// the Buzz plugin manifest and the retired bare skills. Afterwards it removes
// the v0.29.0 scripts in TALOS_HOME/scripts, but only files whose bytes match
// what v0.29.0 shipped, and only when nothing found still calls them.
//
// Ownership is proven per item (the exact v0.29.0 text, a Talos marker, or a
// shipped hash); anything else is reported in Manual and left as it is. Shell
// rc files are only ever read. A second run finds nothing left to migrate.
func migrateServices(ctx context.Context, env UpgradeEnv) (ServiceReport, error) {
	m, err := newServiceMigration(ctx, env)
	if err != nil {
		return ServiceReport{}, err
	}
	steps := []func() error{
		m.dashboard, m.quality, m.statusLines, m.piStatus, m.buzz, m.retiredSkills,
		m.marketplace, m.shellRC,
		m.scripts, // last: only once every reference above has been dealt with
	}
	for _, step := range steps {
		if err := ctx.Err(); err != nil {
			return m.report, err
		}
		if err := step(); err != nil {
			return m.report, err
		}
	}
	return m.report, nil
}

type serviceMigration struct {
	ctx    context.Context
	env    UpgradeEnv
	out    io.Writer
	report ServiceReport
	domain string // launchd's gui/<uid>
	// resolvedHome is TalosHome with its links resolved: the quality wakeups
	// named the talos.sh path that Python had resolved.
	resolvedHome string
	// scriptsInUse: something left untouched may still call the v0.29.0
	// scripts, so they stay.
	scriptsInUse bool
	reported     map[string]bool
}

func servicePath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && path != "/" && utf8.ValidString(path) && !strings.ContainsFunc(path, unicode.IsControl)
}

func newServiceMigration(ctx context.Context, env UpgradeEnv) (*serviceMigration, error) {
	for _, path := range []string{env.UserHome, env.TalosHome, env.ClaudeDir, env.Executable} {
		if !servicePath(path) {
			return nil, errors.New("services: expected absolute, clean, printable HOME, TALOS_HOME, Claude and executable paths; nothing was changed")
		}
	}
	if env.Backup == nil || env.Run == nil {
		return nil, errors.New("services: no Backup or Run was given; nothing was changed")
	}
	m := &serviceMigration{ctx: ctx, env: env, out: env.Out, domain: launchdDomain(), reported: map[string]bool{}}
	if m.out == nil {
		m.out = io.Discard
	}
	m.resolvedHome, _ = filepath.EvalSymlinks(env.TalosHome)
	return m, nil
}

// options gives the existing installer code (status lines, pi, Buzz) the
// paths of this upgrade.
func (m *serviceMigration) options() Options {
	return Options{Home: m.env.TalosHome, UserHome: m.env.UserHome, ClaudeDir: m.env.ClaudeDir, Executable: m.env.Executable, Out: m.out, Err: m.out}
}

func (m *serviceMigration) manual(path, format string, args ...any) {
	line := path + ": " + fmt.Sprintf(format, args...)
	if !m.reported[line] {
		m.reported[line] = true
		m.report.Manual = append(m.report.Manual, line)
	}
}

// An unchecked integration is not evidence that the scripts are unused.
func (m *serviceMigration) keepScripts(path, format string, args ...any) {
	m.scriptsInUse = true
	m.manual(path, format, args...)
}

func (m *serviceMigration) native() string { return shellQuote(m.env.Executable) }

// ── paths ────────────────────────────────────────────────────────────────────

var errOutsideHome = errors.New("is outside HOME, where the upgrade does not write; left untouched")

type linkError string

func (e linkError) Error() string {
	return "is or is under the symbolic link " + string(e) + ", which is not followed; left untouched"
}

// inspect lstats path and every directory between HOME and it. Absent: nil,
// nil. A link anywhere on the way is an error and nothing below it is read or
// changed; it is reported only when something is there (a read-only stat).
func (m *serviceMigration) inspect(path string) (os.FileInfo, error) {
	rel, err := filepath.Rel(m.env.UserHome, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, errOutsideHome
	}
	current := m.env.UserHome
	parts := strings.Split(rel, string(filepath.Separator))
	for i, part := range parts {
		current = filepath.Join(current, part)
		st, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) && i < len(parts)-1 {
				return nil, nil
			}
			return nil, linkError(current)
		}
		if i == len(parts)-1 {
			return st, nil
		}
		if !st.IsDir() {
			return nil, nil
		}
	}
	return nil, nil
}

// read returns a regular file's bytes, or reports why it cannot (ok false
// with nothing reported means absent).
func (m *serviceMigration) read(path string) (data []byte, st os.FileInfo, ok bool) {
	st, err := m.inspect(path)
	switch {
	case err != nil:
		m.keepScripts(path, "%v", err)
		return nil, nil, false
	case st == nil:
		return nil, nil, false
	case !st.Mode().IsRegular():
		m.keepScripts(path, "is not a regular file; left untouched")
		return nil, nil, false
	}
	data, _, err = readStatusFile(path)
	if err != nil || data == nil {
		m.keepScripts(path, "cannot be read safely (group or world writable, another user's, or too large); left untouched")
		return nil, nil, false
	}
	return data, st, true
}

// list returns the names in a directory found by inspect, sorted.
func (m *serviceMigration) list(dir string) []string {
	st, err := m.inspect(dir)
	if err != nil {
		m.keepScripts(dir, "%v", err)
		return nil
	}
	if st == nil || !st.IsDir() {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		m.keepScripts(dir, "cannot be listed (%v); Talos items in it were not checked", err)
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// write and remove back the path up first; nothing is changed if that fails.
func (m *serviceMigration) write(path string, data []byte, mode os.FileMode) error {
	if err := m.env.Backup(path); err != nil {
		return fmt.Errorf("services: could not back up %s, so it was not changed: %w", path, err)
	}
	if err := writeFile(path, data, mode.Perm(), true); err != nil {
		return fmt.Errorf("services: could not write %s: %w", path, err)
	}
	return nil
}

func (m *serviceMigration) remove(path string) error {
	if err := m.env.Backup(path); err != nil {
		return fmt.Errorf("services: could not back up %s, so it was not removed: %w", path, err)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("services: could not remove %s: %w", path, err)
	}
	return nil
}

func (m *serviceMigration) run(name string, args ...string) error {
	if _, err := m.env.Run(m.ctx, name, args...); err != nil {
		return fmt.Errorf("services: %s %s failed: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

// A quoted directory and its suffix need not be inside the same quotes.
// Check the directory itself too: PATH or a variable may supply the rest.
func (m *serviceMigration) references(text string) bool {
	for i := 0; ; {
		at := strings.Index(text[i:], "scripts")
		if at < 0 {
			break
		}
		at += i
		i = at + len("scripts")
		if i < len(text) && !scriptNameSeparator(rune(text[i])) {
			continue
		}
		root, ok := strings.CutSuffix(strings.TrimRight(text[:at], `'"`), "/")
		if !ok {
			continue
		}
		root = strings.TrimRight(root, `'"`)
		if strings.HasSuffix(root, m.env.TalosHome) || strings.HasSuffix(root, ".talos") ||
			strings.HasSuffix(root, "$TALOS_HOME") || strings.HasSuffix(root, "${TALOS_HOME}") {
			return true
		}
	}
	// A helper can also be invoked by name, via PATH or an arbitrary
	// directory variable. Match complete shipped basenames, not substrings.
	if strings.Contains(text, ".sh") || strings.Contains(text, ".py") {
		for name := range strings.FieldsFuncSeq(text, scriptNameSeparator) {
			if _, shipped := shippedScripts[name]; shipped {
				return true
			}
		}
	}
	return false
}

func scriptNameSeparator(r rune) bool {
	return r != '-' && r != '_' && r != '.' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

// systemdDirs are the systemd --user unit directories: the one v0.29.0's
// dashboard always used and the one XDG_CONFIG_HOME selects.
func (m *serviceMigration) systemdDirs() []string {
	dirs := []string{filepath.Join(m.env.UserHome, ".config/systemd/user")}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); servicePath(xdg) {
		if dir := filepath.Join(xdg, "systemd/user"); dir != dirs[0] {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// ── service managers ─────────────────────────────────────────────────────────

// serviceRemoval bounds the wait for launchd to finish removing a booted-out
// job before the new plist is bootstrapped (tests shorten it).
var serviceRemoval, serviceRemovalPoll = 30 * time.Second, 100 * time.Millisecond

// nativeUnitMode is the mode the native program gives the units it writes
// (os.CreateTemp). `talos ui --install-service` and `talos quality` refuse to
// manage a unit that group or others can read, so a migrated unit gets this
// mode, not the v0.29.0 one; an undo puts the v0.29.0 mode back.
const nativeUnitMode os.FileMode = 0o600

// replaceLaunchd writes a plist and, when its job was loaded, swaps the job:
// launchd keeps the definition it loaded, so a restart alone would run the
// v0.29.0 program again. On a failure the v0.29.0 plist and job come back.
func (m *serviceMigration) replaceLaunchd(label, unit string, before, after []byte, mode os.FileMode) error {
	// Bootout itself changes the installation, even before the plist
	// changes. Recovery needs the original file and the pending bootstrap.
	if err := m.env.Backup(unit); err != nil {
		return fmt.Errorf("services: could not back up %s, so it was not changed: %w", unit, err)
	}
	loaded, err := m.stopLaunchd(label, unit)
	if err != nil {
		return err
	}
	if err := writeFile(unit, after, nativeUnitMode, true); err != nil {
		err = fmt.Errorf("services: could not write %s: %w", unit, err)
		if loaded {
			err = errors.Join(err, m.run("launchctl", "bootstrap", m.domain, unit))
		}
		return err
	}
	if !loaded {
		return nil
	}
	if err := m.run("launchctl", "bootstrap", m.domain, unit); err != nil {
		undo := writeFile(unit, before, mode.Perm(), true)
		if undo == nil {
			undo = m.run("launchctl", "bootstrap", m.domain, unit)
		}
		return errors.Join(err, undo)
	}
	return nil
}

// replaceSystemd writes a unit, reloads systemd and optionally restarts the
// unit if running. On a failure the v0.29.0 unit comes back.
func (m *serviceMigration) replaceSystemd(unit string, before, after []byte, mode os.FileMode, restart bool) error {
	if err := m.write(unit, after, nativeUnitMode); err != nil {
		return err
	}
	_, err := m.reloadSystemd([]string{unit}, restart)
	if err == nil {
		return nil
	}
	undo := writeFile(unit, before, mode.Perm(), true)
	if undo == nil {
		_, undo = m.reloadSystemd([]string{unit}, restart)
	}
	return errors.Join(err, undo)
}

// ── dashboard ────────────────────────────────────────────────────────────────

func (m *serviceMigration) dashboard() error {
	switch m.env.GOOS {
	case "darwin":
		return m.dashboardUnit(true, filepath.Join(m.env.UserHome, "Library/LaunchAgents", DashboardLabel+".plist"))
	case "linux":
		for _, dir := range m.systemdDirs() {
			if err := m.dashboardUnit(false, filepath.Join(dir, DashboardUnit)); err != nil {
				return err
			}
		}
	}
	return nil
}

// nativeDashboard: written by `talos ui --install-service`, which owns it.
func nativeDashboard(launchd bool, data []byte) bool {
	if launchd {
		return bytes.Contains(data, []byte("<string>ui</string><string>--no-open</string><string>--service</string></array>"))
	}
	return bytes.HasPrefix(data, []byte("[Unit]\nDescription=Talos dashboard (talos ui)\n"))
}

func (m *serviceMigration) dashboardUnit(launchd bool, unit string) error {
	data, st, ok := m.read(unit)
	if !ok {
		return nil
	}
	if nativeDashboard(launchd, data) && !m.references(string(data)) {
		m.checkNativeService(unit)
		return nil
	}
	cmd, _, home, legacy := parseLegacyDashboard(launchd, data)
	switch {
	case !legacy:
		m.keepScripts(unit, "is not the dashboard unit v0.29.0 wrote (edited, or another program's); left untouched. After checking it, run %s ui --install-service", m.native())
		return nil
	case home != m.env.TalosHome:
		m.scriptsInUse = m.scriptsInUse || m.ownScript(cmd)
		m.manual(unit, "serves TALOS_HOME %s, not %s; left untouched", home, m.env.TalosHome)
		return nil
	case cmd != filepath.Join(m.env.TalosHome, "scripts/talos.sh"):
		m.scriptsInUse = m.scriptsInUse || m.references(cmd)
		m.manual(unit, "runs %s, not this installation's scripts; left untouched", cmd)
		return nil
	}
	if !m.serviceOwned(unit) {
		return nil
	}
	// The same arguments, TALOS_HOME and log file: the port and host come
	// from the same configuration as before. A v0.29.0 unit had no
	// TALOS_FLEET_DIR, so neither does this one.
	after := DashboardService(launchd, m.env.Executable, home, "")
	m.report.Migrated = append(m.report.Migrated, unit+": runs "+m.native()+" ui --no-open --service")
	if m.env.DryRun {
		return nil
	}
	if !launchd {
		return m.replaceSystemd(unit, data, after, st.Mode(), true)
	}
	if err := m.replaceLaunchd(DashboardLabel, unit, data, after, st.Mode()); err != nil {
		return err
	}
	fmt.Fprintf(m.out, "services: the dashboard service runs %s; run %s ui --install-service once to give it its own program, which keeps macOS privacy approvals across upgrades\n", m.native(), m.native())
	return nil
}

// ── quality wakeups ──────────────────────────────────────────────────────────

var (
	qualityPlistName   = regexp.MustCompile(`^dev\.talos\.quality\.[0-9a-f]{16}\.([0-9a-f]{16})\.plist$`)
	qualityServiceName = regexp.MustCompile(`^talos-quality-[0-9a-f]{16}-([0-9a-f]{16})\.service$`)
)

// serviceScope is the per-TALOS_HOME part of a quality unit's name.
func serviceScope(home string) string {
	sum := sha256.Sum256([]byte(home))
	return hex.EncodeToString(sum[:])[:16]
}

func (m *serviceMigration) ownScript(path string) bool {
	return path == filepath.Join(m.env.TalosHome, "scripts/talos.sh") ||
		m.resolvedHome != "" && path == filepath.Join(m.resolvedHome, "scripts/talos.sh")
}

func (m *serviceMigration) quality() error {
	switch m.env.GOOS {
	case "darwin":
		dir := filepath.Join(m.env.UserHome, "Library/LaunchAgents")
		for _, name := range m.list(dir) {
			if match := qualityPlistName.FindStringSubmatch(name); match != nil {
				if err := m.qualityPlist(filepath.Join(dir, name), match[1]); err != nil {
					return err
				}
			}
		}
	case "linux":
		for _, dir := range m.systemdDirs() {
			for _, name := range m.list(dir) {
				if match := qualityServiceName.FindStringSubmatch(name); match != nil {
					if err := m.qualityService(filepath.Join(dir, name), match[1]); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// qualityOwned checks a parsed v0.29.0 quality unit against this installation.
func (m *serviceMigration) qualityOwned(path, scope, home, script string) bool {
	switch {
	case home != m.env.TalosHome || scope != serviceScope(home):
		m.scriptsInUse = m.scriptsInUse || m.ownScript(script)
		m.manual(path, "is a quality wakeup of TALOS_HOME %s, not %s; left untouched", home, m.env.TalosHome)
	case !m.ownScript(script):
		m.scriptsInUse = m.scriptsInUse || m.references(script)
		m.manual(path, "runs %s, not this installation's scripts; left untouched", script)
	default:
		return true
	}
	return false
}

func (m *serviceMigration) qualityPlist(path, scope string) error {
	data, st, ok := m.read(path)
	if !ok {
		return nil
	}
	q, legacy := parseQualityPlist(data)
	label := strings.TrimSuffix(filepath.Base(path), ".plist")
	if legacy && q.label == label && len(q.args) == 3 && q.args[0] == m.env.Executable && q.args[1] == "quality" && q.args[2] == "due" {
		m.checkNativeService(path)
		return nil // migrated by an earlier run
	}
	if bytes.Contains(data, []byte("<string>quality</string><string>due</string></array>")) && !m.references(string(data)) {
		m.checkNativeService(path)
		return nil // written by native `talos quality`, which owns it
	}
	if !legacy || q.label != label || len(q.args) != 4 || q.args[0] != "/bin/bash" || q.args[2] != "quality" || q.args[3] != "due" {
		m.keepScripts(path, "is not a quality wakeup v0.29.0 wrote (edited, or another program's); left untouched")
		return nil
	}
	if !m.qualityOwned(path, scope, q.home, q.args[1]) || !m.serviceOwned(path) {
		return nil
	}
	q.args = []string{m.env.Executable, "quality", "due"}
	m.report.Migrated = append(m.report.Migrated, path+": runs "+m.native()+" quality due")
	if m.env.DryRun {
		return nil
	}
	return m.replaceLaunchd(label, path, data, q.render(), st.Mode())
}

func (m *serviceMigration) qualityService(path, scope string) error {
	data, st, ok := m.read(path)
	if !ok {
		return nil
	}
	q, valid := parseQualityService(data)
	if valid && q.script == "" && !m.references(q.program) {
		m.checkNativeService(path)
		return nil // native, from `talos quality` or an earlier run
	}
	if !valid || q.script == "" {
		m.keepScripts(path, "is not a quality wakeup v0.29.0 wrote (edited, or another program's); left untouched")
		return nil
	}
	if !m.qualityOwned(path, scope, q.home, q.script) || !m.serviceOwned(path) {
		return nil
	}
	// The timer is unchanged and the service is a oneshot: a reload is all
	// the next wakeup needs.
	q.script, q.program = "", m.env.Executable
	m.report.Migrated = append(m.report.Migrated, path+": runs "+m.native()+" quality due")
	if m.env.DryRun {
		return nil
	}
	return m.replaceSystemd(path, data, q.render(), st.Mode(), false)
}

// ── status lines ─────────────────────────────────────────────────────────────

// The opt-out skips rewriting a legacy hook, not checking whether its
// scripts can be retired. A native hook alone does not require the scripts.
func (m *serviceMigration) skipLegacyStatus(path string) bool {
	if !m.env.NoStatusline {
		return false
	}
	m.keepScripts(path, "kept the v0.29.0 status line (--no-statusline); run the upgrade without --no-statusline to migrate it")
	return true
}

// statusLines rewrites the statusLine that v0.29.0 wired (its chain wrapper
// or `bash <scripts>/talos-status.sh --line`) with the installer's own code,
// which keeps a chained original and every other setting.
func (m *serviceMigration) statusLines() error {
	o := m.options()
	for _, slot := range []string{"claude", "antigravity", "cursor"} {
		h := o.statusHook(slot)
		doc, mode := m.settings(h.settings, true)
		if doc["statusLine"] == nil {
			continue
		}
		s, err := h.inspect(doc, mode)
		if err != nil {
			m.keepScripts(h.settings, "statusLine cannot be migrated: %v", err)
			continue
		}
		// installGlobal may already have replaced a custom command with a
		// native chain. Its saved command still runs, as does the original
		// of a v0.29.0 chain we are about to migrate.
		if s.original != "" && m.references(s.original) {
			m.keepScripts(h.backup, "the saved %s statusLine still calls the v0.29.0 scripts; undo the chain and update the original command", slot)
		}
		switch s.kind {
		case "legacy":
		case "direct":
			if s.cmd == h.direct() || s.cmd == h.line() {
				continue
			}
		case "foreign":
			if m.references(s.cmd) {
				m.keepScripts(h.settings, "statusLine calls the v0.29.0 scripts in a command Talos did not write; change it to %s status --line", m.native())
			}
			continue
		default:
			continue
		}
		if m.skipLegacyStatus(h.settings) {
			continue
		}
		entry := h.settings + ": statusLine runs " + m.native() + " status --line"
		if m.env.DryRun {
			m.report.Migrated = append(m.report.Migrated, entry)
			continue
		}
		for _, path := range []string{h.settings, h.backup, h.legacy} {
			if err := m.env.Backup(path); err != nil {
				return fmt.Errorf("services: could not back up %s, so the %s status line was not changed: %w", path, slot, err)
			}
		}
		wrapper := isRegular(h.legacy)
		if err := h.apply(s); err != nil {
			m.keepScripts(h.settings, "statusLine was not migrated: %v", err)
			continue
		}
		m.report.Migrated = append(m.report.Migrated, entry)
		if wrapper && !isRegular(h.legacy) {
			m.report.Removed = append(m.report.Removed, h.legacy)
		}
	}
	// This override is never wired by the installer. Check every field,
	// including statusLine, for commands the user still relies on.
	m.settings(filepath.Join(m.env.ClaudeDir, "settings.local.json"), false)
	return nil
}

func (m *serviceMigration) piStatus() error {
	path := filepath.Join(m.env.UserHome, ".pi/agent/extensions/talos-status.ts")
	data, _, ok := m.read(path)
	if !ok {
		return nil
	}
	if !bytes.HasPrefix(data, []byte(legacyPiMarker)) {
		if m.references(string(data)) {
			m.keepScripts(path, "calls the v0.29.0 scripts without the v0.29.0 marker; left untouched")
		}
		return nil
	}
	if m.skipLegacyStatus(path) {
		return nil
	}
	m.report.Migrated = append(m.report.Migrated, path+": runs "+m.native()+" status --line")
	if m.env.DryRun {
		return nil
	}
	if err := m.env.Backup(path); err != nil {
		return fmt.Errorf("services: could not back up %s, so it was not changed: %w", path, err)
	}
	return m.options().piStatus()
}

// ── Buzz plugin ──────────────────────────────────────────────────────────────

const buzzTemplate = "buzz-plugin/manifest.template.json"

// buzzTemplate029 is the Buzz manifest template v0.29.0 shipped, byte for
// byte: the repository's template now runs the native program, so a
// manifest v0.29.0 rendered can only be recognised from this copy.
// TestBuzzTemplate029IsTheRelease checks it against the tag.
const buzzTemplate029 = `{
  "id": "talos.map",
  "name": "Talos",
  "apiVersion": 1,
  "description": "Every Talos project and its map inside Buzz: what needs you, what is running, and the live project map, refreshed with your own gh or az login.",
  "host": {
    "files": true,
    "processes": [
      { "id": "talos", "program": "bash", "args": ["__TALOS_HOME__/scripts/talos-buzz.sh"] }
    ]
  }
}
`

// pythonJSONString is json.dumps(s)[1:-1] as v0.29.0's installer computed it
// (ASCII only, short escapes for the usual controls).
func pythonJSONString(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			switch {
			case r < 0x20 || r > 0x7e && r <= 0xffff:
				fmt.Fprintf(&b, `\u%04x`, r)
			case r > 0xffff:
				r -= 0x10000
				fmt.Fprintf(&b, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
			default:
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

// buzz points the Buzz plugin's one process at the native program, when the
// manifest is exactly the one v0.29.0 rendered for this TALOS_HOME.
func (m *serviceMigration) buzz() error {
	path := filepath.Join(m.env.TalosHome, "buzz-plugin/manifest.json")
	data, st, ok := m.read(path)
	if !ok {
		return nil
	}
	template, err := fs.ReadFile(talos.Distribution(), buzzTemplate)
	if err != nil {
		return err
	}
	legacy := bytes.ReplaceAll([]byte(buzzTemplate029), []byte("__TALOS_HOME__"), []byte(pythonJSONString(m.env.TalosHome)))
	if !bytes.Equal(data, legacy) {
		if !json.Valid(data) {
			m.keepScripts(path, "is not valid JSON; the Buzz commands could not be checked")
		} else if bytes.Contains(data, []byte("talos-buzz.sh")) || m.references(string(data)) {
			m.keepScripts(path, "calls the v0.29.0 scripts but is not the manifest v0.29.0 wrote; left untouched, run %s install --global to replace it", m.native())
		}
		return nil
	}
	_, after, err := m.options().render(buzzTemplate, template)
	if err != nil {
		return err
	}
	m.report.Migrated = append(m.report.Migrated, path+": Buzz runs "+m.native()+" buzz (load the folder again in Buzz)")
	if m.env.DryRun {
		return nil
	}
	return m.write(path, after, st.Mode())
}

// ── retired bare skills ──────────────────────────────────────────────────────

// Only a user-scope registration can replace a global bare skill. A plugin
// enabled for one project leaves the command unavailable everywhere else.
func (m *serviceMigration) pluginRegistered() bool {
	path := filepath.Join(m.env.ClaudeDir, "plugins/installed_plugins.json")
	st, err := m.inspect(path)
	if err != nil || st == nil || !st.Mode().IsRegular() {
		return false
	}
	raw, _, err := readStatusFile(path)
	if err != nil {
		return false
	}
	list, ok := parseStatusObject(raw)
	if !ok {
		return false
	}
	plugins, ok := parseStatusObject(list["plugins"])
	var entries []json.RawMessage
	if !ok || json.Unmarshal(plugins[talosPlugin], &entries) != nil {
		return false
	}
	for _, entry := range entries {
		registration, ok := parseStatusObject(entry)
		var scope string
		if ok && json.Unmarshal(registration["scope"], &scope) == nil && scope == "user" {
			return true
		}
	}
	return false
}

func (m *serviceMigration) retiredSkills() error {
	registered := m.pluginRegistered()
	for _, skill := range [][2]string{{"pipeline", "pipeline"}, {"pipeline-setup", "pipeline-setup"}, {"talos-resume", "resume"}} {
		dir := filepath.Join(m.env.ClaudeDir, "skills", skill[0])
		path := filepath.Join(dir, "SKILL.md")
		data, _, ok := m.read(path)
		if !ok {
			continue
		}
		if !hasLine(data, retiredMarker) && !retiredCopy(data, skill[1]) {
			if m.references(string(data)) {
				m.keepScripts(path, "a custom skill names the v0.29.0 scripts; left untouched")
			}
			continue
		}
		if !registered {
			m.keepScripts(path, "kept: could not confirm a user-scope %s registration in plugins/installed_plugins.json, so this may be the only way to run /%s; run %s install --global, then the upgrade again", talosPlugin, skill[0], m.native())
			continue
		}
		m.report.Removed = append(m.report.Removed, path)
		if m.env.DryRun {
			continue
		}
		if err := m.remove(path); err != nil {
			return err
		}
		// The directory stays when the user keeps something else in it.
		if names, err := os.ReadDir(dir); err == nil && len(names) == 0 && m.env.Backup(dir) == nil {
			_ = os.Remove(dir)
		}
	}
	return nil
}

// ── references reported, never changed ───────────────────────────────────────

// Walk validated JSON tokens rather than decoding nested objects to maps:
// a duplicate key must not hide an earlier reference to a script.
func (m *serviceMigration) jsonReferences(dec *json.Decoder, at string, found *[]string) {
	token, _ := dec.Token()
	switch token {
	case json.Delim('{'):
		for dec.More() {
			key, _ := dec.Token()
			m.jsonReferences(dec, at+"."+key.(string), found)
		}
		_, _ = dec.Token()
	case json.Delim('['):
		for i := 0; dec.More(); i++ {
			m.jsonReferences(dec, fmt.Sprintf("%s[%d]", at, i), found)
		}
		_, _ = dec.Token()
	default:
		if s, ok := token.(string); ok && m.references(s) {
			*found = append(*found, at)
		}
	}
}

// settings checks hooks, permissions and other settings that Talos does
// not manage. Only the harness settings have a separately inspected hook.
func (m *serviceMigration) settings(path string, managedStatus bool) (statusJSON, os.FileMode) {
	raw, st, ok := m.read(path)
	if !ok {
		return nil, 0
	}
	doc, valid := parseStatusObject(raw)
	if !valid {
		m.keepScripts(path, "is not an unambiguous JSON object; commands could not be checked")
		return nil, 0
	}
	var found []string
	for key, value := range doc {
		if managedStatus && key == "statusLine" {
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(value))
		dec.UseNumber()
		m.jsonReferences(dec, key, &found)
	}
	if len(found) > 0 {
		sort.Strings(found)
		if len(found) > 5 {
			found = append(found[:5], fmt.Sprintf("%d more", len(found)-5))
		}
		m.keepScripts(path, "%s call the v0.29.0 scripts; Talos did not write them, so they are left for you to change to %s", strings.Join(found, ", "), m.native())
	}
	return doc, st.Mode().Perm()
}

// marketplace reports a talos marketplace that is still the directory
// install.sh registered (a checkout). Claude Code owns that list; the native
// installer repoints it with `claude plugin`, which this step never runs.
func (m *serviceMigration) marketplace() error {
	path := filepath.Join(m.env.ClaudeDir, "plugins/known_marketplaces.json")
	raw, _, ok := m.read(path)
	if !ok {
		return nil
	}
	var known map[string]struct {
		Source struct {
			Source string `json:"source"`
			Path   string `json:"path"`
		} `json:"source"`
	}
	if json.Unmarshal(raw, &known) != nil {
		return nil
	}
	entry, ok := known["talos"]
	plugin := filepath.Join(m.env.TalosHome, "share/plugin")
	if ok && entry.Source.Source == "directory" && filepath.Clean(entry.Source.Path) != plugin {
		m.manual(path, "the talos marketplace is the directory %s, not %s; run %s install --global to register the native plugin", entry.Source.Path, plugin, m.native())
	}
	return nil
}

// shellRC reports lines of the user's shell start-up files that call the
// v0.29.0 scripts. These files are read, never written.
func (m *serviceMigration) shellRC() error {
	home := m.env.UserHome
	files := []string{".zshrc", ".zprofile", ".zshenv", ".zlogin", ".bashrc", ".bash_profile", ".bash_login", ".profile", ".config/fish/config.fish"}
	for _, name := range m.list(filepath.Join(home, ".config/fish/conf.d")) {
		if strings.HasSuffix(name, ".fish") {
			files = append(files, ".config/fish/conf.d/"+name)
		}
	}
	for _, name := range files {
		path := filepath.Join(home, name)
		st, err := m.inspect(path)
		var data []byte
		switch {
		case err == nil && st == nil:
			continue
		case err == nil && st.Mode().IsRegular():
			data, _, err = readStatusFile(path)
		default:
			// Dotfiles are often links. Reading one is harmless as long as it
			// stays inside HOME.
			target, linkErr := filepath.EvalSymlinks(path)
			if linkErr != nil {
				m.keepScripts(path, "could not be resolved (%v); check it for ~/.talos/scripts or talos.sh yourself", linkErr)
				continue
			}
			if rel, relErr := filepath.Rel(home, target); relErr != nil || rel == ".." || strings.HasPrefix(rel, "../") {
				m.keepScripts(path, "is a symbolic link out of HOME and was not read; check it for ~/.talos/scripts or talos.sh yourself")
				continue
			}
			data, err = readLimited(target, 4<<20)
		}
		if err != nil {
			m.keepScripts(path, "could not be read (%v); check it for ~/.talos/scripts or talos.sh yourself", err)
			continue
		}
		var lines []string
		for i, line := range strings.Split(string(data), "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "#") && m.references(line) {
				lines = append(lines, fmt.Sprint(i+1))
			}
		}
		if len(lines) > 0 {
			m.keepScripts(path, "line %s calls the v0.29.0 shell scripts (~/.talos/scripts or talos.sh); change it to %s (shell start-up files are never edited)", strings.Join(lines, ", "), m.native())
		}
	}
	return nil
}

func readLimited(path string, limit int64) ([]byte, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > limit {
		return nil, errors.New("not a regular file of a readable size")
	}
	return os.ReadFile(path)
}

// ── the v0.29.0 scripts ──────────────────────────────────────────────────────

func (m *serviceMigration) scripts() error {
	dir := filepath.Join(m.env.TalosHome, "scripts")
	st, err := m.inspect(dir)
	switch {
	case err != nil:
		m.manual(dir, "%v", err)
		return nil
	case st == nil:
		return nil
	case !st.IsDir():
		m.manual(dir, "is not a directory; left untouched")
		return nil
	case m.scriptsInUse:
		m.manual(dir, "kept: the items reported above may still call these v0.29.0 scripts; check them and change any references to %s, then run the upgrade again to remove the scripts", m.native())
		return nil
	}
	names := m.list(dir)
	if names == nil {
		return nil // not inspected; do not report that we can remove the directory
	}
	var kept []string
	for _, name := range names {
		path := filepath.Join(dir, name)
		if name == "__pycache__" {
			removed, err := m.pycache(path)
			if err != nil {
				return err
			}
			if !removed {
				kept = append(kept, name)
			}
			continue
		}
		want, shipped := shippedScripts[name]
		info, err := os.Lstat(path)
		if !shipped || err != nil || !info.Mode().IsRegular() {
			kept = append(kept, name)
			continue
		}
		data, _, err := readStatusFile(path)
		if err != nil || digest(data) != want {
			kept = append(kept, name)
			continue
		}
		m.report.Removed = append(m.report.Removed, path)
		if m.env.DryRun {
			continue
		}
		if err := m.remove(path); err != nil {
			return err
		}
	}
	if len(kept) > 0 {
		if len(kept) > 5 {
			kept = append(kept[:5], fmt.Sprintf("%d more", len(kept)-5))
		}
		m.manual(dir, "left in place: Talos cannot prove that v0.29.0 shipped these unchanged (%s)", strings.Join(kept, ", "))
		return nil
	}
	m.removeEmptyDir(dir)
	return nil
}

// removeEmptyDir removes a directory this step emptied. An empty directory is
// harmless, so it stays when it cannot be backed up.
func (m *serviceMigration) removeEmptyDir(dir string) {
	if m.env.DryRun {
		m.report.Removed = append(m.report.Removed, dir)
	} else if m.env.Backup(dir) == nil && os.Remove(dir) == nil {
		m.report.Removed = append(m.report.Removed, dir)
	}
}

var pycacheName = regexp.MustCompile(`^([A-Za-z0-9_]+)\.[a-z]+-[0-9]+(?:\.opt-[12])?\.pyc$`)

// pycache removes the byte cache Python wrote beside the v0.29.0 helpers when
// they ran: only regular files named after a shipped module that start with a
// .pyc magic number. Anything else keeps the whole directory.
func (m *serviceMigration) pycache(dir string) (bool, error) {
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
		return false, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, nil
	}
	var files []string
	for _, entry := range entries {
		match := pycacheName.FindStringSubmatch(entry.Name())
		if match == nil || shippedScripts[match[1]+".py"] == "" || !entry.Type().IsRegular() {
			return false, nil
		}
		path := filepath.Join(dir, entry.Name())
		data, _, err := readStatusFile(path)
		if err != nil || len(data) < 16 || data[2] != '\r' || data[3] != '\n' {
			return false, nil
		}
		files = append(files, path)
	}
	for _, path := range files {
		m.report.Removed = append(m.report.Removed, path)
		if !m.env.DryRun {
			if err := m.remove(path); err != nil {
				return false, err
			}
		}
	}
	m.removeEmptyDir(dir)
	return true, nil
}

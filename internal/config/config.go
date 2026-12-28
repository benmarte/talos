// Package config resolves the Talos pipeline configuration.
//
// Layers, lowest to highest: the schema table's default, the user-level file
// ($TALOS_HOME or $HOME/.talos, talos.pipeline.json), the repository's own
// talos.pipeline.json, the user-level file's projects.<owner/repo> section for
// this checkout, the active LLM profile, and the key's environment variable.
// Mappings merge key by key, scalars and lists replace, and a null never erases
// a lower layer. Files are JSON only, and a stray YAML file stops the load.
//
// The only program the package runs is git, to find the checkout.
package config

import (
	"bytes"
	"context"
	"io"
	"math"
	"math/big"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Exit statuses of the reference script, carried by Error.ExitCode.
const (
	ExitUnreadable   = 3 // the config set is ambiguous, or a sealed run lost its binding
	ExitProfile      = 4 // an LLM profile or a model source cannot be used
	ExitBaseMismatch = 5 // the config names another base branch than the run
)

// Error is a refusal to resolve a configuration. Its text names keys and paths,
// never a value that may be secret.
type Error struct {
	ExitCode int
	Reason   string // the machine-readable token, such as "config-shadowed"
	Message  string
	Warnings []string // what the load had already reported
}

func (e *Error) Error() string { return e.Message }

// Config is one resolved configuration. It never changes after Load, so it may
// be shared between goroutines, and every value it hands out is a copy.
type Config struct {
	sources    Sources
	loadErrors []string
	vcsDropped bool
	warnings   []string

	project, user, userProject *object
	reach                      *object // the operator-selected profiles this load can reach (#1712)
	files                      *object // the merged file layers, for Has
	merged                     *object // everything below the table defaults
	envKeys                    map[string]bool

	profile profileState
	harness [2]string // name, origin
	sealed  bool
	rawEnv  bool // standalone Text reads without files, profile or harness

	leaves map[string]leaf // every non-null leaf of merged, by dotted key
	refs   map[string]string
	pairs  []pair
}

type leaf struct {
	path  []string
	value any
}

type pair struct{ key, text string }

// Sources says where a configuration came from.
type Sources struct {
	Project     string   // the repository layer, or "" for none
	Global      string   // the user-level file, or "" for none
	EnvKeys     []string // names of the override variables that are set
	SecretsPath string   // the user-level secrets file, named even when absent
}

// SkippedProfile is a profile that was passed over, and why.
type SkippedProfile struct {
	Name, Reason string
}

// Profile describes the LLM profile selection.
type Profile struct {
	Aware         bool // profiles exist, one was asked for, or TALOS_HARNESS is set
	Harness       string
	HarnessOrigin string // env, detected or none
	Requested     string
	Active        string
	Origin        string // env, config or fallback; "" with no active profile
	Mode          string // native, adapter or inline
	Names         []string
	Skipped       []SkippedProfile
}

// Load resolves the configuration for the working directory dir and the complete
// environment env (nil means the process environment). It fails, with an *Error,
// when the config set is ambiguous, a requested profile cannot be used, or a
// sealed run no longer matches what it started with. A file that does not parse
// is not such a failure: its layer is absent, Warnings and LoadErrors say so, and
// Has and StagePolicy refuse to answer from it.
func Load(ctx context.Context, dir string, env []string) (*Config, error) {
	return load(ctx, dir, env, false)
}

// LoadGlobal resolves user settings and environment defaults without borrowing
// a repository layer or projects.<slug> from the dashboard's working directory.
func LoadGlobal(ctx context.Context, dir string, env []string) (c *Config, err error) {
	defer catch(&err)
	l, err := newLoader(ctx, dir, env)
	if err != nil {
		return nil, err
	}
	if l.requireSeal() {
		l.reject("sealed-run")
	}
	delete(l.env, "PIPELINE_CONFIG")
	l.globalOnly, l.dirResolved = true, true
	l.gate()
	return l.build(false), nil
}

// LoadFileLayers loads only the file layers for Has, including the normal
// trust and sealed-run checks. An unusable profile cannot prevent a presence
// check. Use Load for resolved values, Show and Dump.
func LoadFileLayers(ctx context.Context, dir string, env []string) (c *Config, err error) {
	defer catch(&err)
	l, err := prepareRead(ctx, dir, env)
	if err != nil {
		return nil, err
	}
	projectPath, userPath := l.projectPath(), l.userPath()
	ls := l.loadLayers(projectPath, userPath)
	l.checkContext()
	return l.fileConfig(projectPath, userPath, ls), nil
}

func load(ctx context.Context, dir string, env []string, save bool) (c *Config, err error) {
	defer catch(&err)
	l, err := prepareRead(ctx, dir, env)
	if err != nil {
		return nil, err
	}
	return l.build(save), nil
}

func prepareRead(ctx context.Context, dir string, env []string) (*loader, error) {
	l, err := newLoader(ctx, dir, env)
	if err != nil {
		return nil, err
	}
	sealed := l.requireSeal()
	l.gate()
	if sealed {
		l.enterRun()
	}
	return l, nil
}

func (l *loader) fileConfig(projectPath, userPath string, ls layers) *Config {
	c := &Config{
		sources:     Sources{Project: projectPath, Global: userPath},
		loadErrors:  l.loadErrors,
		warnings:    l.warnings,
		vcsDropped:  l.vcsDropped,
		project:     ls.project,
		user:        ls.user,
		userProject: l.userProject,
		files:       ls.files,
		merged:      ls.files,
		harness:     [2]string{l.harness, l.harnessOrigin},
		sealed:      l.run != nil,
	}
	if dir := l.userDir(); dir != "" {
		c.sources.SecretsPath = dir + "/.env"
	}
	return c
}

// build resolves the layers and validates every key that is present.
func (l *loader) build(save bool) *Config {
	projectPath, userPath := l.projectPath(), l.userPath()
	save = save && l.run != nil
	var ls layers
	if save {
		view := l.saveView(projectPath, userPath)
		ls = layers{project: newObject(), user: newObject(), files: view, merged: view}
	} else {
		ls = l.loadLayers(projectPath, userPath)
		l.resolve(&ls)
	}
	c := l.fileConfig(projectPath, userPath, ls)
	c.merged = ls.merged
	c.profile = l.profile
	if l.run != nil {
		c.reach = l.opReach
	} else if agents := mapping(ls.files.at("agents")); agents != nil {
		c.reach = l.operatorReach(l.connections(agents, mapping(agents.at("profiles"))), ls.user, l.userProject)
	}
	c.rawEnv = !c.sealed && projectPath == "" && userPath == "" &&
		l.env["TALOS_PROFILE"] == "" && l.env["TALOS_HARNESS"] == ""
	c.envKeys = map[string]bool{}
	c.leaves = map[string]leaf{}
	for _, r := range schema().rows {
		if r.env != "" && l.env[r.env] != "" {
			c.sources.EnvKeys = append(c.sources.EnvKeys, r.env)
			c.envKeys[r.key] = !save
		}
	}
	eachLeaf(c.merged, nil, func(path []string, v any) {
		c.leaves[strings.Join(path, ".")] = leaf{path, v}
	})
	if l.env["TALOS_CONFIG_STRICT_KEYS"] != "0" {
		l.warnUnknownKeys(c)
	}
	c.pairs = l.dumpPairs(c)
	c.refs = l.secretStates(c)
	l.checkContext()
	c.warnings = l.warnings
	return c
}

// eachLeaf visits every value that is neither a mapping nor null, in file order.
func eachLeaf(o *object, path []string, visit func([]string, any)) {
	for _, k := range o.names() {
		sub := append(slices.Clone(path), k)
		switch v := o.vals[k].(type) {
		case nil:
		case *object:
			eachLeaf(v, sub, visit)
		default:
			visit(sub, v)
		}
	}
}

func sortedCopy(list []string) []string {
	out := slices.Clone(list)
	slices.Sort(out)
	return out
}

// ── Reading values ──────────────────────────────────────────────────────────

// Get returns key's validated value, as the single-key read of the reference
// does: the value of the highest layer that sets it, else what is inferred from
// other keys, else the table default. An explicit false or 0 is a value; a null
// is not. A value its validator refuses reads as unset (Load warned about it).
//
// The second result is false when nothing supplies a value: an unknown key, a
// derived key whose default the caller computes, or a number or bool whose table
// default is empty. A value is a bool, int64 (*big.Int past its range), float64,
// string, []any or map[string]any; one from the environment is a string unless
// the key's validator makes it an integer.
//
// A secret-typed key holds a reference, env:NAME. Get does not resolve it, and
// it does not mask a literal someone pasted there; Show does.
func (c *Config) Get(key string) (any, bool) {
	if key == "" {
		return nil, false
	}
	if v := c.lookup(key); v != nil {
		return export(v), true
	}
	return schema().row(key).value()
}

// Text is Get in the form the reference prints: true or false, list items on
// separate lines, and JSON for the structured keys. Standalone reads without
// files or an explicit profile or harness print nonempty overrides verbatim.
func (c *Config) Text(key string) (string, bool) {
	if text, ok := c.resolvedText(key); ok || key == "" {
		return text, ok
	}
	r := schema().row(key)
	if _, ok := r.value(); !ok {
		return "", false
	}
	return strings.ReplaceAll(r.def, `\n`, "\n"), true
}

// ResolvedText is a single-key lookup with no schema fallback. With no
// files, profile or harness, the standalone command only checks the key's
// own environment override before returning the caller's default.
func (c *Config) ResolvedText(key string) (string, bool) {
	if c.rawEnv && !c.envKeys[key] {
		return "", false
	}
	return c.resolvedText(key)
}

func (c *Config) resolvedText(key string) (string, bool) {
	if key == "" {
		return "", false
	}
	if c.rawEnv && c.envKeys[key] {
		if text, ok := c.leaves[key].value.(string); ok {
			return text, true
		}
	}
	if v := c.lookup(key); v != nil {
		return valueText(key, v), true
	}
	return "", false
}

func (c *Config) lookup(key string) any {
	r := resolver{
		cfg: c.merged, profiles: c.profile.names, sealed: c.sealed,
		note: func(string, ...any) {}, reject: func() {},
	}
	return r.lookup(key)
}

func valueText(key string, v any) string {
	switch key {
	case "roles.required_when", "roles.independent_risk", "pipeline.stage_when":
		text, _ := encodeJSON(v, jsonCompact)
		return text
	case "verify.targeted_commands", "observers":
		if list, ok := v.([]any); ok {
			text, _ := encodeJSON(list, jsonSpaced)
			return text
		}
	}
	return flatText(v)
}

func flatText(v any) string {
	switch x := v.(type) {
	case bool:
		return strconv.FormatBool(x)
	case []any:
		items := make([]string, len(x))
		for i, item := range x {
			items[i] = pyStr(item)
		}
		return strings.Join(items, "\n")
	}
	return pyStr(v)
}

// Has reports whether a config file sets key to anything but null; a mapping
// counts, the environment and the table defaults do not. It returns an error
// when the key was not found and a config file did not parse, because then
// "absent" is not known.
func (c *Config) Has(key string) (bool, error) {
	if key == "" {
		return false, nil
	}
	if walk(c.files, strings.Split(key, ".")) != nil {
		return true, nil
	}
	if len(c.loadErrors) > 0 {
		return false, &Error{ExitCode: ExitUnreadable, Reason: "has-unknown",
			Message: "pipeline-config: --has: a config file could not be parsed; cannot tell whether the key is set"}
	}
	return false, nil
}

// Snapshot returns a detached copy of the merged configuration without the table
// defaults. Values are as the layers hold them, neither validated nor masked.
func (c *Config) Snapshot() map[string]any {
	return export(c.merged).(map[string]any)
}

// Sources returns where the configuration came from.
func (c *Config) Sources() Sources {
	s := c.sources
	s.EnvKeys = slices.Clone(s.EnvKeys)
	return s
}

// Warnings returns the diagnostics of the load, in order, as the lines the
// reference writes to stderr.
func (c *Config) Warnings() []string { return slices.Clone(c.warnings) }

// LoadErrors names the layers whose file did not parse: "project", "global".
func (c *Config) LoadErrors() []string { return slices.Clone(c.loadErrors) }

// Profile returns the LLM profile selection.
func (c *Config) Profile() Profile {
	p := Profile{
		Aware: c.profile.aware, Harness: c.harness[0], HarnessOrigin: c.harness[1],
		Requested: c.profile.requested, Active: c.profile.active, Mode: c.profile.mode,
		Names: slices.Clone(c.profile.names), Skipped: slices.Clone(c.profile.skipped),
	}
	if p.Active != "" {
		p.Origin = c.profile.origin
	}
	return p
}

// ProfileStatus reports the loader's availability decision without exposing
// connection settings or probing the CLI a second time.
func (c *Config) ProfileStatus(name string) (mode, runner string, cli bool, reason string) {
	s, ok := c.profile.states[name]
	if !ok {
		return "", "", false, "profile-unknown"
	}
	return s.mode, s.runner, s.cli, s.reason
}

// ProfileView returns a read-only agents.* view for Get, Text and Snapshot,
// and the reason the connection is unusable (empty when usable). An unknown
// name returns nil. Every profile overlays the same base, not the active one.
func (c *Config) ProfileView(name string) (*Config, string) {
	agents := c.profile.resolved[name]
	if agents == nil {
		return nil, "profile-unknown"
	}
	root := newObject()
	root.set("agents", agents)
	return &Config{merged: root, profile: c.profile, sealed: c.sealed}, c.profile.states[name].reason
}

// OperatorCommand reports whether the user-level file holds text as a runner_cmd,
// at its top level or in the section for this checkout. That file is the
// operator's own and no one else can write it, or the load has refused it. A
// repository's file can ask for any command but never makes it the operator's.
// Only the profiles this load can reach and the operator's own layers select
// count: a profile nothing selects, or only a repository, approves nothing
// (#1712).
func (c *Config) OperatorCommand(text string) bool {
	return text != "" && (slices.Contains(runnerCommands(reachableOnly(c.user, c.reach)), text) ||
		slices.Contains(runnerCommands(reachableOnly(c.userProject, c.reach)), text))
}

// String keeps a Config that is printed by accident from showing its values.
func (c *Config) String() string { return "config.Config{...}" }

// GoString does the same for %#v.
func (c *Config) GoString() string { return c.String() }

// ── Origin and Show ─────────────────────────────────────────────────────────

// Origin names the layer that decided key, as Show labels it: "default" (also
// for an inferred value), "global", "repo", "user-project" or "env". An
// issues.max_parallel lowered by the active profile's cap names that profile:
// "profile:<name>", "project-profile:<name>" or "user-project-profile:<name>".
// It is "" for a key that is neither set nor in the table. Origin looks at what
// the layers hold, so a value Get refuses still reports its layer.
func (c *Config) Origin(key string) string {
	if lf, ok := c.leaves[key]; ok {
		return c.layer(key, lf.path)
	}
	if key == "" {
		return ""
	}
	path := strings.Split(key, ".")
	if walk(c.merged, path) != nil {
		return c.layer(key, path)
	}
	if schema().row(key) != nil {
		return "default"
	}
	return ""
}

func (c *Config) layer(key string, path []string) string {
	if c.envKeys[key] {
		return "env"
	}
	in := func(o *object, path []string) bool { return walk(o, path) != nil }
	active := c.profile.active
	if key == "issues.max_parallel" && c.profile.capped {
		limit := []string{"agents", "profiles", active, "max_parallel"}
		switch {
		case in(c.userProject, limit):
			return "user-project-profile:" + active
		case in(c.project, limit):
			return "project-profile:" + active
		case in(c.user, limit):
			return "profile:" + active
		}
	}
	candidates := [][]string{path}
	if active != "" && path[0] == "agents" && key != "agents.profile" {
		// The layer that defines the profile counts before the base key's.
		candidates = [][]string{append([]string{"agents", "profiles", active}, path[1:]...), path}
	}
	for _, p := range candidates {
		switch {
		case in(c.userProject, p):
			return "user-project"
		case in(c.project, p):
			return "repo"
		case in(c.user, p):
			return "global"
		}
	}
	return "default"
}

// Show writes one line per key that starts with prefix: key, value and layer
// separated by tabs, or key and layer with originOnly. It lists every table key,
// with a "*" row standing for the keys present under it, then the unknown keys.
//
// No secret prints. A secret-typed key, an unknown key whose name reads like a
// secret and any value that starts "env:" shows as "env:NAME (set)", "(unset)"
// or "(denied)" when it is a well-formed reference and as "<masked>" otherwise.
// Control characters are escaped, so a value cannot forge a line.
func (c *Config) Show(w io.Writer, prefix string, originOnly bool) error {
	var b bytes.Buffer
	c.show(&b, prefix, originOnly)
	_, err := w.Write(b.Bytes())
	return err
}

// ShowWithProfiles is Show for every key, followed by a sources.profiles line
// that lists the configured profile names when there are any.
func (c *Config) ShowWithProfiles(w io.Writer, originOnly bool) error {
	var b bytes.Buffer
	c.show(&b, "", originOnly)
	if len(c.profile.names) > 0 {
		b.WriteString("sources.profiles\t")
		if !originOnly {
			b.WriteString(escapeText(strings.Join(c.profile.names, ",")) + "\t")
		}
		b.WriteString("profile\n")
	}
	_, err := w.Write(b.Bytes())
	return err
}

func (c *Config) show(b *bytes.Buffer, prefix string, originOnly bool) {
	line := func(key string, r *schemaRow) {
		if !strings.HasPrefix(key, prefix) {
			return
		}
		layer, text := "default", ""
		if lf, ok := c.leaves[key]; ok {
			layer, text = c.layer(key, lf.path), c.shown(key, r, lf.value)
		} else {
			text = escapeText(r.def)
		}
		b.WriteString(escapeText(key) + "\t")
		if !originOnly {
			b.WriteString(text + "\t")
		}
		b.WriteString(layer + "\n")
	}
	present := make([]string, 0, len(c.leaves))
	parents := map[string]bool{}
	for key := range c.leaves {
		present = append(present, key)
		for i, ch := range key {
			if ch == '.' {
				parents[key[:i]] = true
			}
		}
	}
	slices.Sort(present)
	seen := map[string]bool{}
	for _, r := range schema().rows {
		if !r.wildcard() {
			if _, set := c.leaves[r.key]; r.native && !set {
				continue // the release's list, unless it is in use
			}
			// The parent of a present key has no value of its own.
			if !seen[r.key] && !parents[r.key] {
				seen[r.key] = true
				line(r.key, r)
			}
			continue
		}
		for _, key := range present {
			if !seen[key] && matchTemplate(r.parts, strings.Split(key, ".")) {
				seen[key] = true
				line(key, r)
			}
		}
	}
	for _, key := range present {
		if !seen[key] && !isNote(lastSegment(key)) {
			line(key, nil)
		}
	}
}

func lastSegment(key string) string { return key[strings.LastIndex(key, ".")+1:] }

// isNote reports prose that is never config: _note, _note_<key> and $schema.
func isNote(name string) bool {
	return name == "_note" || name == "$schema" || strings.HasPrefix(name, "_note_")
}

var (
	envReference = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^env:([A-Za-z_][A-Za-z0-9_]*)$`)
	})
	secretName = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)token|secret|passw|webhook|api_?key|bot_?key|credential|private`)
	})
)

func refName(v any) (string, bool) {
	s, _ := v.(string)
	if m := envReference().FindStringSubmatch(s); m != nil {
		return m[1], true
	}
	return "", false
}

// shown is the one place a value becomes text for a person.
func (c *Config) shown(key string, r *schemaRow, v any) string {
	items, ok := v.([]any)
	if !ok {
		items = []any{v}
	}
	secret := r == nil && secretName().MatchString(key) || r != nil && r.typ == "secret"
	texts := make([]string, len(items))
	for i, item := range items {
		if b, ok := item.(bool); ok {
			texts[i] = strconv.FormatBool(b)
		} else {
			texts[i] = pyStr(item)
		}
		// A mapping inside a list prints whole, so its own keys decide too.
		secret = secret || strings.HasPrefix(texts[i], "env:") || nestedSecret(item)
		texts[i] = escapeText(texts[i])
	}
	if !secret {
		return strings.Join(texts, `\n`)
	}
	if name, ok := refName(v); ok {
		return "env:" + name + " (" + c.refs[name] + ")"
	}
	return "<masked>"
}

func nestedSecret(v any) bool {
	switch x := v.(type) {
	case *object:
		return slices.ContainsFunc(x.names(), func(k string) bool {
			return secretName().MatchString(k) || nestedSecret(x.vals[k])
		})
	case []any:
		return slices.ContainsFunc(x, nestedSecret)
	}
	return false
}

// escapeText makes untrusted text safe on a terminal: no control character, and
// no Unicode override that reorders what a person reads.
func escapeText(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20 || r >= 0x7f && r <= 0x9f:
			b.WriteString(`\x`)
			b.WriteByte(hexDigits[r>>4])
			b.WriteByte(hexDigits[r&15])
		case r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069:
			b.Write(appendUnit(nil, r))
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ── Whether a secret reference resolves ─────────────────────────────────────

// secretStates looks up every env:NAME reference the way a webhook send does and
// keeps only whether it is set. No value is kept.
func (l *loader) secretStates(c *Config) map[string]string {
	states := map[string]string{}
	var files []secretFile // read on first use only
	deprecated := false
	for _, key := range sortedLeaves(c.leaves) {
		name, ok := refName(c.leaves[key].value)
		if !ok || states[name] != "" {
			continue
		}
		if deniedName(name) {
			states[name] = "denied" // never looked up, so it never tells
			continue
		}
		states[name] = "unset"
		if l.env[name] != "" {
			states[name] = "set"
			continue
		}
		if files == nil {
			files = l.secretFiles()
		}
		for _, f := range files {
			if !f.sets[name] {
				continue
			}
			states[name] = "set"
			if f.legacy && !deprecated {
				deprecated = true
				l.note("pipeline-secrets: reading secrets from ~/.hermes/.env is deprecated; move them to ~/.talos/.env (chmod 600)")
			}
			break
		}
	}
	return states
}

func sortedLeaves(leaves map[string]leaf) []string {
	keys := make([]string, 0, len(leaves))
	for key := range leaves {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

type secretFile struct {
	sets   map[string]bool // the names it gives a value
	legacy bool
}

// secretFiles reads which names the checkout's .env, the user-level .env and the
// legacy ~/.hermes/.env set. The last two must pass the secret-file check.
func (l *loader) secretFiles() []secretFile {
	root := l.dir
	if r := l.git("rev-parse", "--show-toplevel"); r.ok() {
		if top := strings.TrimRight(string(r.out), "\n"); top != "" {
			root = top
		}
	}
	files := []secretFile{{sets: dotenvNames(root + "/.env")}}
	add := func(path string, legacy bool) {
		full := l.abs(path)
		if !exists(full) {
			return
		}
		if p := trustProblem(full, true); p != nil {
			l.note("pipeline-secrets: refusing .env %s: %s; %s -- ignoring it", printablePath(path), p.why, p.fix)
			return
		}
		files = append(files, secretFile{dotenvNames(full), legacy})
	}
	if dir := l.userDir(); dir != "" {
		add(dir+"/.env", false)
	}
	legacy, moved := l.env["TALOS_HERMES_ENV"]
	if home := l.env["HOME"]; !moved && home != "" {
		legacy = home + "/.hermes/.env"
	}
	if legacy != "" {
		add(legacy, true)
	}
	return files
}

// dotenvNames parses NAME=value lines and reports each name whose first
// assignment is not empty. The file is never evaluated.
func dotenvNames(path string) map[string]bool {
	set := map[string]bool{}
	if !isFile(path) {
		return set
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return set
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimPrefix(strings.TrimSuffix(line, "\r"), "export ")
		name, value, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		if n := len(value); n >= 2 && value[0] == value[n-1] && (value[0] == '"' || value[0] == '\'') {
			value = value[1 : n-1]
		}
		if _, dup := set[name]; !dup {
			set[name] = value != ""
		}
	}
	return set
}

// deniedName reports a variable no config file may point at: shell start-up
// files, search paths, git, proxies, Talos's own controls and the credentials
// Talos itself holds.
func deniedName(name string) bool {
	switch name {
	case "BASH_ENV", "ENV", "PATH", "IFS", "PROMPT_COMMAND", "SHELLOPTS", "BASHOPTS", "HOME", "TMPDIR",
		"SHELL", "CDPATH", "GLOBIGNORE":
		return true
	}
	for _, p := range []string{"BASH_", "LD_", "DYLD_", "PYTHON", "GIT_", "TALOS_", "NODE_", "PERL", "RUBY",
		"CURL_", "SSL_", "GH_", "GITHUB_", "GITLAB_", "AZURE_", "ANTHROPIC_", "AWS_"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return len(name) == 3 && strings.HasPrefix(name, "PS") && isDigit(name[2]) ||
		strings.HasSuffix(name, "_PROXY") || strings.HasSuffix(name, "_proxy")
}

// ── Unknown keys ────────────────────────────────────────────────────────────

func knownKey(parts []string) bool {
	known := func(parts []string) bool {
		return slices.ContainsFunc(schema().rows, func(r *schemaRow) bool { return matchTemplate(r.parts, parts) })
	}
	if known(parts) {
		return true
	}
	if len(parts) < 4 || parts[0] != "agents" || parts[1] != "profiles" {
		return false
	}
	if len(parts) == 4 && parts[3] == "max_parallel" {
		return true // a key only a profile has
	}
	// A profile holds any agents.* key but cannot select or define profiles.
	return parts[3] != "profile" && parts[3] != "profiles" &&
		known(append([]string{"agents"}, parts[3:]...))
}

func (l *loader) warnUnknownKeys(c *Config) {
	report := func(display string, parts []string) {
		candidates := make([]string, 0, len(schema().rows))
		for _, r := range schema().rows {
			name := slices.Clone(r.parts)
			if len(name) == len(parts) {
				for i, p := range name {
					if p == "*" {
						name[i] = parts[i]
					}
				}
			}
			candidates = append(candidates, strings.Join(name, "."))
		}
		hint := ""
		if match := closest(strings.Join(parts, "."), candidates); match != "" {
			hint = " (did you mean " + pyRepr(match) + "?)"
		}
		l.note("pipeline-config: [warn] unknown config key %s%s", pyRepr(display), hint)
	}
	// Matched on the dotted text, as the reference does, so a literal "a.b" key
	// is judged by the name it reads as.
	eachLeaf(c.merged, nil, func(path []string, _ any) {
		key := strings.Join(path, ".")
		parts := strings.Split(key, ".")
		if isNote(lastSegment(key)) || parts[0] == "projects" || knownKey(parts) {
			return
		}
		if walk(l.userProject, parts) != nil {
			return // reported below, under the path the user wrote
		}
		report(key, parts)
	})
	eachLeaf(l.userProject, nil, func(path []string, _ any) {
		key := strings.Join(path, ".")
		parts := strings.Split(key, ".")
		if !isNote(lastSegment(key)) && !knownKey(parts) {
			report(l.userProjectKey+"."+key, parts)
		}
	})
}

// closest is the candidate most like word, or "" when none reaches the 0.6 ratio
// of Python's difflib.get_close_matches. A tie goes to the later name.
func closest(word string, candidates []string) string {
	best, bestScore := "", 0.6
	b := []rune(word)
	for _, cand := range candidates {
		a := []rune(cand)
		total := len(a) + len(b)
		if total == 0 || 2*float64(min(len(a), len(b)))/float64(total) < bestScore {
			continue
		}
		score := 2 * float64(matching(a, b)) / float64(total)
		if score > bestScore || score == bestScore && cand > best {
			best, bestScore = cand, score
		}
	}
	return best
}

// matching counts the characters in the matching blocks of a and b: the longest
// common run, then the same on each side of it.
func matching(a, b []rune) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	atA, atB, size := 0, 0, 0
	prev := make([]int, len(b)+1)
	for i := range a {
		cur := make([]int, len(b)+1)
		for j := range b {
			if a[i] != b[j] {
				continue
			}
			cur[j+1] = prev[j] + 1
			if n := cur[j+1]; n > size {
				atA, atB, size = i-n+1, j-n+1, n
			}
		}
		prev = cur
	}
	if size == 0 {
		return 0
	}
	return size + matching(a[:atA], b[:atB]) + matching(a[atA+size:], b[atB+size:])
}

// ── Validators and inferred values ──────────────────────────────────────────

// resolver validates and infers single keys. An invalid value reads as absent
// after one note; inside a sealed run it is a refusal instead.
type resolver struct {
	cfg      *object
	profiles []string
	sealed   bool
	note     func(format string, args ...any)
	reject   func()
}

func (r *resolver) refuse(format string, args ...any) {
	if r.sealed {
		r.reject()
		return
	}
	r.note("pipeline-config: "+format, args...)
}

func (r *resolver) at(key string) any { return walk(r.cfg, strings.Split(key, ".")) }

func (r *resolver) lookup(key string) any {
	v := r.checkShape(key, r.at(key))
	role := strings.HasPrefix(key, "agents.roles.")
	switch {
	case key == "verify":
		if m := mapping(v); m != nil {
			v = verifyCommands(m)
		}
	case key == "verify.qa_mode":
		v = r.qaMode(v)
	case key == "agents.restamp_model" || role && strings.HasSuffix(key, ".restamp_model"):
		v = r.restampModel(v)
	case isEffortKey(key):
		v = r.effort(key, v)
	case key == "agents.restamp_effort":
		v = r.restampEffort()
	case role && strings.HasSuffix(key, ".restamp_effort"):
		if v = r.effort(key, v); v == nil {
			v = r.restampEffort()
		}
	}
	return r.fallback(key, r.spend(key, r.integer(key, v)))
}

// checkShape runs the validators of the keys whose value has a fixed structure.
func (r *resolver) checkShape(key string, v any) any {
	if v == nil {
		return nil
	}
	switch {
	case key == "verify.dev_tests":
		return r.devTests(v)
	case key == "tests.e2e_journeys":
		return r.journeys(v)
	case key == "pipeline.role_pilot_issues":
		return r.pilotIssues(v)
	case key == "observers":
		return r.observers(v)
	case strings.HasPrefix(key, "tests.budget."):
		return r.budget(key, v)
	}
	return v
}

// verifyCommands reads the mapping form of verify as its command list.
func verifyCommands(m *object) any {
	if v, ok := m.get("commands"); ok {
		return v
	}
	return []any{}
}

// qaMode is "ci" when merge.required_checks names checks and "local" otherwise.
// An explicit "ci" with nothing to poll would pass QA vacuously, so it is local.
func (r *resolver) qaMode(v any) any {
	checks, _ := r.at("merge.required_checks").([]any)
	if r.sealed && v != nil && v != "ci" && v != "local" {
		r.reject()
	}
	if v == nil {
		if len(checks) > 0 {
			return "ci"
		}
		return "local"
	}
	if v == "ci" && len(checks) == 0 {
		r.refuse("verify.qa_mode=ci with empty/absent merge.required_checks -- resolving to 'local' " +
			"(ci mode would pass QA vacuously with no required checks to poll)")
		return "local"
	}
	return v
}

// restampModel falls back from a role's own value to the global one and then to
// agents.model.
func (r *resolver) restampModel(own any) any {
	for _, key := range []string{"agents.restamp_model", "agents.model"} {
		if own != nil && own != "" {
			break
		}
		own = r.at(key)
	}
	return own
}

func isEffortKey(key string) bool {
	return key == "agents.effort" || strings.HasPrefix(key, "agents.roles.") && strings.HasSuffix(key, ".effort")
}

func (r *resolver) effort(key string, v any) any {
	if v == nil || v == "" {
		return nil
	}
	if s, ok := v.(string); ok && slices.Contains([]string{"low", "medium", "high", "max"}, s) {
		return s
	}
	r.refuse("%s must be one of low, medium, high, max -- got: %s -- using default", key, pyRepr(v))
	return nil
}

// restampEffort is agents.restamp_effort, else agents.effort.
func (r *resolver) restampEffort() any {
	if v := r.effort("agents.restamp_effort", r.at("agents.restamp_effort")); v != nil {
		return v
	}
	return r.effort("agents.effort", r.at("agents.effort"))
}

type intRange struct {
	unit   string
	lo, hi int64
}

var intRanges = map[string]intRange{
	"verify.timeout_ms":                 {"milliseconds", 1, 86400000},
	"verify.ci_wait_s":                  {"seconds", 1, 86400},
	"hooks.timeout_s":                   {"seconds", 1, 86400},
	"notifications.cmd_timeout_s":       {"seconds", 1, 86400},
	"notifications.buzz_timeout_s":      {"seconds", 1, 3600},
	"limits.max_fix_attempts":           {"attempts", 1, 100},
	"limits.max_total_dispatches":       {"dispatches", 1, 1000},
	"limits.max_conflict_rounds":        {"rounds", 1, 100},
	"limits.same_area_rounds":           {"rounds", 1, 100},
	"execution.worktree_warn_threshold": {"worktrees", 0, 10000},
	"execution.context_budget_tokens":   {"tokens", 0, 100000000},
	"board.project_number":              {"project number", 1, 2147483647},
	"agents.stage_timeout_s":            {"seconds", 60, 86400},
	"agents.context_window":             {"tokens", 1024, 100000000},
	"verify.e2e_artifacts.max_files":    {"files", 1, 1000},
	"verify.e2e_artifacts.max_mb":       {"megabytes", 1, 10240},
	"verify.walk.max_mb":                {"megabytes", 1, 10240},
	"dashboard.port":                    {"port", 1024, 65535},
	"run.max_lanes":                     {"lanes", 1, 1000},
	"admission.verify_slots":            {"slots", 0, 64},
	"retro.every_merges":                {"merges", 1, 100000},
}

func intRangeOf(key string) (intRange, bool) {
	if parts := strings.Split(key, "."); len(parts) == 4 && parts[0] == "agents" && parts[1] == "roles" &&
		(parts[3] == "stage_timeout_s" || parts[3] == "context_window") {
		key = "agents." + parts[3] // a role's limit has the global key's range
	}
	spec, ok := intRanges[key]
	return spec, ok
}

// integer bounds the integer keys. It takes an integer, a whole float or a
// string of digits, never a bool. A stage timeout of 0 is allowed: no timeout.
func (r *resolver) integer(key string, v any) any {
	spec, ok := intRangeOf(key)
	if !ok || v == nil {
		return v
	}
	n, isInt := wholeValue(v)
	if s, ok := v.(string); ok {
		if s = strip(s); s != "" && len(s) <= 18 && allBytes(s, isDigit) {
			n, isInt = new(big.Int).SetString(s, 10)
		}
	}
	if isInt {
		if n.Sign() == 0 && strings.HasSuffix(key, ".stage_timeout_s") ||
			n.Cmp(big.NewInt(spec.lo)) >= 0 && n.Cmp(big.NewInt(spec.hi)) <= 0 {
			return n.Int64()
		}
	}
	if r.sealed && key == "run.max_lanes" {
		return nil // the default was already applied when the run was admitted
	}
	switch {
	case isInt && n.Cmp(big.NewInt(spec.hi)) > 0:
		r.refuse("%s must be at most %d (%s) -- got: %s -- using default", key, spec.hi, spec.unit, pyRepr(v))
	case spec.lo >= 1:
		r.refuse("%s must be a positive integer (%s) -- got: %s -- using default", key, spec.unit, pyRepr(v))
	default:
		r.refuse("%s must be a non-negative integer (%s) -- got: %s -- using default", key, spec.unit, pyRepr(v))
	}
	return nil
}

var (
	integerText = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[+-]?[0-9]+(?:_[0-9]+)*$`)
	})
	decimalText = sync.OnceValue(func() *regexp.Regexp {
		const digits = `[0-9]+(?:_[0-9]+)*`
		return regexp.MustCompile(`^[+-]?(?:` + digits + `(?:\.(?:` + digits + `)?)?|\.` + digits + `)(?:[eE][+-]?` + digits + `)?$`)
	})
)

// spend validates the per-issue spend guard and the strict switches.
func (r *resolver) spend(key string, v any) any {
	if v == nil {
		return nil
	}
	switch key {
	case "limits.tokens_per_issue":
		n, ok := wholeValue(v)
		if s, isText := v.(string); isText {
			if s = strip(s); integerText().MatchString(s) {
				n, ok = new(big.Int).SetString(strings.ReplaceAll(s, "_", ""), 10)
			}
		}
		if !ok || n.Sign() < 0 {
			r.refuse("%s must be a positive integer (tokens) -- got: %s -- treating the guard as off", key, pyRepr(v))
			return nil
		}
		if n.Sign() == 0 {
			return nil // an explicit off reads the same as unset
		}
		return normInt(n)
	case "limits.warn_at":
		f := math.NaN()
		switch x := v.(type) {
		case float64:
			f = x
		case int64:
			f = float64(x)
		case string:
			if s := strip(x); decimalText().MatchString(s) {
				if n, err := strconv.ParseFloat(strings.ReplaceAll(s, "_", ""), 64); err == nil {
					f = n
				}
			}
		}
		if !(f > 0 && f <= 1) {
			r.refuse("%s must be a number greater than 0 and at most 1 -- got: %s -- using default", key, pyRepr(v))
			return nil
		}
		return f
	case "spend.comment", "pipeline.consolidate_roles":
		if _, ok := v.(bool); !ok {
			r.refuse("%s must be true or false -- got: %s -- using default", key, pyRepr(v))
			return nil
		}
	}
	return v
}

func isFallbackKey(key string) bool {
	parts := strings.Split(key, ".")
	return key == "agents.fallback" ||
		len(parts) == 4 && parts[0] == "agents" && parts[1] == "roles" && parts[3] == "fallback"
}

func (r *resolver) fallback(key string, v any) any {
	if v == nil {
		return nil
	}
	shown := func() string {
		s := pyRepr(v)
		if short := cut(s, 80); short != s {
			return cut(s, 77) + "..."
		}
		return s
	}
	if key == "agents.provider_down_s" {
		n, ok := intValue(v)
		if s, isText := v.(string); isText && len(s) >= 1 && len(s) <= 6 && allBytes(s, isDigit) {
			n, ok = new(big.Int).SetString(s, 10)
		}
		if !ok || n.Cmp(big.NewInt(60)) < 0 || n.Cmp(big.NewInt(86400)) > 0 {
			r.refuse("%s must be an integer from 60 to 86400 (seconds) -- got: %s -- ignoring it", key, shown())
			return nil
		}
		return n.Int64()
	}
	if !isFallbackKey(key) {
		return v
	}
	list, _ := v.([]any)
	names := stringsIn(list)
	valid := len(list) >= 1 && len(list) <= 5 && len(names) == len(list)
	for i, name := range names {
		if !slices.Contains(runnerIDs, name) && !slices.Contains(r.profiles, name) || slices.Contains(names[:i], name) {
			valid = false
		}
	}
	if !valid {
		r.refuse("%s must be a list of 1-5 distinct runners from %s or profile names -- got: %s -- ignoring it",
			key, strings.Join(runnerIDs, "|"), shown())
		return nil
	}
	return v
}

func (r *resolver) devTests(v any) any {
	list, ok := v.([]any)
	names := stringsIn(list)
	if ok && len(names) == len(list) && !slices.ContainsFunc(names, func(s string) bool { return strip(s) == "" }) {
		return v
	}
	r.refuse("verify.dev_tests must be a list of non-empty command strings -- got: %s -- reading it as empty", pyRepr(v))
	return nil
}

func (r *resolver) journeys(v any) any {
	list, ok := v.([]any)
	names := stringsIn(list)
	bad := func(s string) bool {
		return s == "" || strings.HasPrefix(s, "/") || slices.Contains(strings.Split(s, "/"), "..") ||
			!allBytes(s, func(c byte) bool { return isNameByte(c) || strings.IndexByte("/()[]", c) >= 0 })
	}
	if ok && len(names) == len(list) && !slices.ContainsFunc(names, bad) {
		return v
	}
	r.refuse("tests.e2e_journeys must be a list of repo-relative spec paths -- got: %s -- reading it as unset", pyRepr(v))
	return nil
}

func (r *resolver) pilotIssues(v any) any {
	list, ok := v.([]any)
	seen := map[string]bool{}
	for _, item := range list {
		n, isInt := intValue(item)
		if !isInt || n.Sign() < 1 || seen[n.String()] {
			ok = false
			break
		}
		seen[n.String()] = true
	}
	if ok {
		return v
	}
	r.refuse("pipeline.role_pilot_issues must be a list of distinct positive issue numbers -- got: %s -- reading it as unset", pyRepr(v))
	return nil
}

func (r *resolver) budget(key string, v any) any {
	var ok bool
	want := "true or false"
	switch name := lastSegment(key); name {
	case "max_test_to_prod_ratio", "free_test_lines":
		switch x := v.(type) {
		case int64:
			ok = x >= 0
		case *big.Int:
			ok = x.Sign() >= 0
		case float64:
			ok = x >= 0 && !math.IsInf(x, 1)
		}
		want = "a number (0 turns the ratio rule off)"
		if name == "free_test_lines" {
			want = "a number of lines (0 judges from the first test line)"
		}
	case "override_label":
		s, _ := v.(string)
		ok = s != "" && strip(s) == s && !strings.ContainsAny(s, ",\n")
		want = "a label name"
	default:
		_, ok = v.(bool)
	}
	if ok {
		return v
	}
	r.refuse("%s must be %s -- got: %s -- reading it as unset", key, want, pyRepr(v))
	return nil
}

var observerRoles = []string{
	"validator", "pm", "planner", "designer", "threat", "developer", "reviewer",
	"security", "adversarial", "qa", "docs",
}

func validObserverName(s string) bool {
	return s != "" && len(s) <= 40 && s[0] != '-' && allBytes(s, func(c byte) bool {
		return isDigit(c) || c >= 'a' && c <= 'z' || c == '-'
	})
}

// observers keeps the collectors that can be run. A bad entry is dropped with a
// note that names it; the rest still load.
func (r *resolver) observers(v any) any {
	list, ok := v.([]any)
	if !ok {
		r.note("pipeline-config: observers must be a list of objects -- reading it as empty")
		return []any{}
	}
	out := []any{}
	seen := map[string]bool{}
	for i, item := range list {
		if o := r.observer(i, item, seen); o != nil {
			out = append(out, o)
		}
	}
	return out
}

func (r *resolver) observer(i int, item any, seen map[string]bool) *object {
	o := mapping(item)
	if o == nil {
		r.note("pipeline-config: observers[%d] must be an object -- dropped", i)
		return nil
	}
	name, _ := o.at("name").(string)
	if !validObserverName(name) {
		r.note("pipeline-config: observers[%d].name is invalid -- dropped", i)
		return nil
	}
	if seen[name] {
		r.note("pipeline-config: observers '%s' is a duplicate name -- dropped", name)
		return nil
	}
	if stages := o.at("stages"); stages != "*" {
		names, _ := stages.([]any)
		if len(names) == 0 || slices.ContainsFunc(names, func(v any) bool {
			s, ok := v.(string)
			return !ok || !slices.Contains(observerRoles, s)
		}) {
			r.note("pipeline-config: observers '%s'.stages names an unknown role -- dropped", name)
			return nil
		}
	}
	if cmd, _ := o.at("collect").(string); strip(cmd) == "" {
		r.note("pipeline-config: observers '%s'.collect is required -- dropped", name)
		return nil
	}
	if v := o.at("on_findings"); v != nil {
		rules := mapping(v)
		if rules == nil || slices.ContainsFunc(rules.names(), func(role string) bool {
			action := rules.vals[role]
			return role != "*" && !slices.Contains(observerRoles, role) ||
				action != "fail" && action != "warn" && action != "attach"
		}) {
			r.note("pipeline-config: observers '%s'.on_findings is invalid -- dropped", name)
			return nil
		}
	}
	if v := o.at("on_error"); v != nil && v != "fail" && v != "warn" {
		r.note("pipeline-config: observers '%s'.on_error is not fail or warn -- dropped", name)
		return nil
	}
	if v := o.at("timeout_s"); v != nil {
		if n, ok := intValue(v); !ok || n.Sign() < 1 {
			r.note("pipeline-config: observers '%s'.timeout_s must be a positive integer -- using 60", name)
			o = o.clone()
			o.set("timeout_s", int64(60))
		}
	}
	for _, key := range []string{"start", "stop"} {
		if v := o.at(key); v != nil {
			if _, ok := v.(string); !ok {
				r.note("pipeline-config: observers '%s'.%s must be a command string -- ignored", name, key)
				o = o.clone()
				o.set(key, "")
			}
		}
	}
	seen[name] = true
	return o
}

// ── The dump ────────────────────────────────────────────────────────────────

// Dump writes every resolved key as NUL-terminated key and value pairs, the
// stream `pipeline-config.sh --dump` hands to its cache: a sources.* header, the
// profile rows of a profile-aware run, then each key a layer sets or infers. The
// table defaults are not in it, and secret references are not masked.
func (c *Config) Dump(w io.Writer) error {
	var b bytes.Buffer
	for _, p := range c.pairs {
		b.WriteString(p.key)
		b.WriteByte(0)
		b.WriteString(p.text)
		b.WriteByte(0)
	}
	_, err := w.Write(b.Bytes())
	return err
}

// dumpPairs validates every present key, which is where the load's warnings
// about bad values come from, and lays the result out for Dump.
func (l *loader) dumpPairs(c *Config) []pair {
	var out []pair
	emit := func(key string, v any) {
		text := flatText(v)
		if c.sealed && (!printable(key) || strings.ContainsAny(text, "\x00\x1f")) {
			l.reject("")
		}
		out = append(out, pair{key, text})
	}
	emit("sources.project", c.sources.Project)
	emit("sources.global", c.sources.Global)
	emit("sources.env_keys", strings.Join(c.sources.EnvKeys, " "))
	emit("sources.secrets_path", c.sources.SecretsPath)
	if l.env["_TALOS_VCS_POLICY"] == "1" {
		emit("sources.vcs_policy", c.vcsPolicy())
	}
	if !c.sealed && c.sources.Project == "" && c.sources.Global == "" &&
		l.env["TALOS_PROFILE"] == "" && l.env["TALOS_HARNESS"] == "" {
		// With no config at all only the environment has anything to say.
		for _, r := range schema().rows {
			if r.env != "" && l.env[r.env] != "" {
				emit(r.key, l.env[r.env])
			}
		}
		return out
	}
	r := &resolver{cfg: c.merged, profiles: c.profile.names, sealed: c.sealed,
		note: l.note, reject: func() { l.reject("") }}
	flat := r.flatten()
	if c.profile.aware {
		l.dumpProfiles(c, r, emit)
	}
	for _, key := range flat.names() {
		emit(key, flat.vals[key])
	}
	return out
}

// put stores a validated value, or removes the key when nothing is left of it.
func put(flat *object, key string, v any) {
	if v == nil {
		flat.del(key)
	} else {
		flat.set(key, v)
	}
}

func (r *resolver) flatten() *object {
	flat := newObject()
	eachLeaf(r.cfg, nil, func(path []string, v any) { flat.set(strings.Join(path, "."), v) })

	if m := mapping(r.cfg.at("verify")); m != nil {
		flat.set("verify", verifyCommands(m))
	}
	flat.set("verify.qa_mode", r.qaMode(r.at("verify.qa_mode")))
	if list, ok := flat.at("verify.targeted_commands").([]any); ok {
		flat.set("verify.targeted_commands", valueText("verify.targeted_commands", list))
	}
	if v, ok := flat.get("observers"); ok {
		kept := r.observers(v)
		if r.sealed && pyRepr(kept) != pyRepr(v) {
			r.reject()
		}
		flat.set("observers", valueText("observers", kept))
	}
	if v, ok := flat.get("verify.dev_tests"); ok {
		put(flat, "verify.dev_tests", r.devTests(v))
	}
	// Judged on the nested value: a refused mapping was flattened into keys of
	// its own, and those go too, as does a literal "a.b" key of the same name.
	for _, key := range []string{"tests.e2e_journeys", "pipeline.consolidate_roles", "pipeline.role_pilot_issues"} {
		v := r.spend(key, r.checkShape(key, r.at(key)))
		for _, name := range slices.Clone(flat.names()) {
			if name == key || strings.HasPrefix(name, key+".") {
				flat.del(name)
			}
		}
		put(flat, key, v)
	}
	for _, name := range []string{"max_test_to_prod_ratio", "free_test_lines", "forbid_ticket_named_files",
		"forbid_ticket_named_funcs", "browser_specs_only_for_journeys", "override_label"} {
		key := "tests.budget." + name
		if flat.has(key) && r.checkShape(key, r.at(key)) == nil {
			flat.del(key)
		}
	}
	r.applyRanges(flat)
	for _, key := range []string{"limits.tokens_per_issue", "limits.warn_at", "spend.comment"} {
		if v, ok := flat.get(key); ok {
			put(flat, key, r.spend(key, v))
		}
	}
	for _, key := range slices.Clone(flat.names()) {
		if isFallbackKey(key) || key == "agents.provider_down_s" {
			put(flat, key, r.fallback(key, flat.vals[key]))
		}
	}

	// The re-stamp keys are inferred for the run and for every role that has a
	// block; a role without one resolves through the same chain on its own.
	roles := mapping(r.at("agents.roles"))
	infer := func(key string, v any) {
		if v == "" {
			v = nil
		}
		put(flat, key, v)
	}
	infer("agents.restamp_model", r.restampModel(r.at("agents.restamp_model")))
	for _, role := range roles.names() {
		infer("agents.roles."+role+".restamp_model", r.restampModel(mapping(roles.vals[role]).at("restamp_model")))
	}
	r.applyEfforts(flat)
	shared := r.effort("agents.restamp_effort", r.at("agents.restamp_effort"))
	if shared == nil {
		shared = flat.at("agents.effort")
	}
	infer("agents.restamp_effort", shared)
	for _, role := range roles.names() {
		key := "agents.roles." + role + ".restamp_effort"
		v := r.effort(key, mapping(roles.vals[role]).at("restamp_effort"))
		if v == nil {
			v = shared
		}
		infer(key, v)
	}
	return flat
}

func (r *resolver) applyRanges(flat *object) {
	for _, key := range slices.Clone(flat.names()) {
		if _, ok := intRangeOf(key); ok {
			put(flat, key, r.integer(key, flat.vals[key]))
		}
	}
}

func (r *resolver) applyEfforts(flat *object) {
	for _, key := range slices.Clone(flat.names()) {
		if isEffortKey(key) {
			put(flat, key, r.effort(key, flat.vals[key]))
		}
	}
}

// dumpProfiles emits the selection and, for every profile, its resolved keys as
// profile.<name>.<key>.
func (l *loader) dumpProfiles(c *Config, base *resolver, emit func(string, any)) {
	p := c.Profile()
	skipped := make([]string, len(p.Skipped))
	for i, s := range p.Skipped {
		skipped[i] = s.Name + ":" + s.Reason
	}
	emit("sources.harness", p.Harness)
	emit("sources.harness_origin", p.HarnessOrigin)
	emit("sources.profile", p.Active)
	emit("sources.profile_origin", p.Origin)
	emit("sources.profile_requested", p.Requested)
	emit("sources.profile_mode", p.Mode)
	emit("sources.profiles", strings.Join(p.Names, ","))
	emit("sources.profile_skipped", strings.Join(skipped, "\n"))

	type frame struct {
		prefix string
		body   *object
	}
	for _, name := range p.Names {
		flat := newObject()
		stack := []frame{{"", c.profile.resolved[name]}}
		for len(stack) > 0 {
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			for _, k := range top.body.names() {
				key := top.prefix + "." + k
				switch v := top.body.vals[k].(type) {
				case nil:
				case *object:
					stack = append(stack, frame{key, v})
				default:
					flat.set("agents"+key, v)
				}
			}
		}
		check := *base
		if name == p.Active {
			check.note = func(string, ...any) {} // already said about the live config
		}
		check.applyRanges(flat)
		check.applyEfforts(flat)
		st := c.profile.states[name]
		flat.set("agents.mode", st.mode)
		flat.set("agents.runner", st.runner)
		flat.set("agents.cli", "missing")
		if st.cli {
			flat.set("agents.cli", "present")
		}
		flat.set("agents.usable", "yes")
		if st.reason != "" {
			flat.set("agents.usable", "no")
		}
		flat.set("agents.reason", st.reason)
		for _, key := range flat.names() {
			emit("profile."+name+strings.TrimPrefix(key, "agents"), flat.vals[key])
		}
	}
}

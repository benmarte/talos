package settings

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ── answers ──────────────────────────────────────────────────────────────────

// Entry is one complaint about a draft. Message never holds a value from a file
// or a request.
type Entry struct {
	Key     *string `json:"key"`
	Kind    string  `json:"kind,omitempty"` // "json" or "schema"; else read from the message
	Line    *int    `json:"line,omitempty"`
	Message string  `json:"message"`
	file    string
}

// Refused is a request that was turned down. Nothing was written, unless the
// reason is "write-incomplete", which names the files that were.
//
// Reasons, as v0.29.0 names them: bad-request (400), unknown-project,
// other-file, changed-on-disk, run-going, run-unknown and active-profile (409),
// invalid (422). This package adds busy (409), read-only (403) and
// write-incomplete (500).
type Refused struct {
	Status   int
	Reason   string
	Errors   []Entry
	Warnings []Entry
	checked  bool // refused by a check that ran to its end
}

func (r *Refused) Error() string {
	if len(r.Errors) == 0 {
		return "settings: " + r.Reason
	}
	return "settings: " + r.Reason + ": " + r.Errors[0].Message
}

func refuse(status int, reason, message string, key ...string) error {
	entry := Entry{Message: scrub(message)}
	if len(key) > 0 {
		name := scrub(key[0])
		entry.Key = &name
	}
	return &Refused{Status: status, Reason: reason, Errors: []Entry{entry}}
}

func bad(message string, key ...string) error {
	return refuse(422, "invalid", message, key...)
}

// ── the loader's rules (pipeline-config.sh --dump --strict) ──────────────────
//
// The same guards and validators, in the same order and in the same words, over
// drafts in memory. One difference: a line that says "got:" names the type of
// the value, never the value.

const (
	linePrefix  = "pipeline-config: "
	warnPrefix  = linePrefix + "[warn] "
	unknownLine = warnPrefix + "unknown config key "
	partialLine = warnPrefix + "reason=partial-read "

	maxLayerDepth = 64
	maxLayerNodes = 100000
	maxSuggested  = 200
)

var (
	profileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)
	harnessName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)
	unsafeName  = regexp.MustCompile(`[^A-Za-z0-9._-]`)

	profileModes = []string{"native", "adapter", "inline"}
	effortValues = []string{"low", "medium", "high", "max"}
	runnerNames  = []string{"claude", "pi", "codex", "gemini", "antigravity", "custom"}
	runnerCLI    = map[string]string{"claude": "claude", "pi": "pi", "codex": "codex",
		"gemini": "gemini", "antigravity": "agy"}
	observerRoles = []string{"validator", "pm", "planner", "designer", "threat", "developer",
		"reviewer", "security", "adversarial", "qa", "docs"}
)

func oneOf(value any, names []string) bool {
	for _, name := range names {
		if value == name {
			return true
		}
	}
	return false
}

// errStopped is the loader's early exit: the rules after it were not checked.
var errStopped = errors.New("the check stopped early")

type loader struct {
	schema    *Schema
	getenv    func(string) string
	available func(string) bool
	trust     string // why the user file is refused whole, or empty
	lenient   bool   // a profile whose runner is not here is no error

	lines      []string
	harness    string
	declared   bool // the harness comes from TALOS_HARNESS
	names      []string
	resolved   map[string]*object
	active     string
	section    *object
	sectionKey string
}

func (l *loader) say(format string, args ...any) {
	l.lines = append(l.lines, linePrefix+fmt.Sprintf(format, args...))
}

func (l *loader) warn(format string, args ...any) {
	l.say("[warn] "+format, args...)
}

func (l *loader) stop(format string, args ...any) error {
	l.say(format, args...)
	return errStopped
}

// run checks both files as one config. slug names the projects section of the
// user file that applies, or is empty.
func (l *loader) run(globalPath, projectPath string, global any, hasGlobal bool, project any, slug string) error {
	l.readHarness()
	what := "config " + repr(projectPath)
	file, ok := project.(*object)
	if !ok {
		file = newObject()
	}
	file = l.checkAgents(l.dropShaped(file, what), what)
	file = l.dropUserOnly(l.dropAllowList(file, what), what)
	file.del("projects")
	user := newObject()
	if hasGlobal {
		user = l.userLayer(globalPath, global, slug)
	}
	section := l.section
	if section == nil {
		section = newObject()
	}
	merged := merge(merge(user, file), section)
	if err := l.checkModelFrom(merged, merge(user, section)); err != nil {
		return err
	}
	merged, err := l.applyProfile(merged)
	if err != nil {
		return err
	}
	merged = l.applyEnv(merged)
	if l.active != "" {
		if agents := digObject(merged, "agents"); agents != nil {
			agents.set("profile", l.active)
		}
	}
	l.unknownKeys(merged)
	l.validate(merged)
	return nil
}

func (l *loader) readHarness() {
	l.harness = "unknown"
	if text := strings.ToLower(l.getenv("TALOS_HARNESS")); text != "" {
		switch {
		case text == "claude" || text == "claudecode":
			l.harness, l.declared = "claude-code", true
			return
		case harnessName.MatchString(text):
			l.harness, l.declared = text, true
			return
		}
		l.warn("TALOS_HARNESS is not a harness name (1-32 of a-z 0-9 . _ -) -- ignoring it")
	}
	if l.getenv("CLAUDECODE") == "1" {
		l.harness = "claude-code"
	}
}

func (l *loader) userLayer(path string, raw any, slug string) *object {
	shown := repr(path)
	what := "user-level config " + shown
	if l.trust != "" {
		l.warn("refusing global config %s: %s -- using defaults", shown, l.trust)
		return newObject()
	}
	if raw == nil {
		l.warn("%s is empty -- ignoring it", what)
		return newObject()
	}
	file, ok := raw.(*object)
	if !ok {
		l.warn("%s must be a mapping -- ignoring it", what)
		return newObject()
	}
	file = l.dropRepoOnly(l.checkAgents(l.dropShaped(file, what), what), nil, shown)
	l.takeSection(file, slug, shown)
	return file
}

func (l *loader) takeSection(user *object, slug, shown string) {
	if !user.has("projects") {
		return
	}
	value := user.get("projects")
	user.del("projects")
	if value == nil {
		return
	}
	sections, ok := value.(*object)
	if !ok {
		l.warn("user-level config %s: projects must be a mapping of \"owner/repo\" slugs -- ignoring it", shown)
		return
	}
	if slug == "" || !sections.has(slug) {
		return
	}
	body, ok := sections.get(slug).(*object)
	if !ok {
		l.warn("user-level config %s: projects.%s must be a mapping -- ignoring it", shown, cut(repr(slug), 60))
		return
	}
	label := fmt.Sprintf("%s: projects.%s", shown, cut(repr(slug), 60))
	what := "user-level config " + label
	body = l.dropRepoOnly(l.checkAgents(l.dropShaped(body, what), what), nil, label)
	body = l.dropUserOnly(body, what)
	if body.has("projects") {
		l.warn("%s: projects is read one level deep only -- ignoring it", what)
		body.del("projects")
	}
	if len(body.keys) > 0 {
		l.section, l.sectionKey = body, joinKey([]string{"projects", slug})
	}
}

// dropShaped copies a file layer without its secret-shaped strings.
func (l *loader) dropShaped(layer *object, what string) *object {
	type kept struct {
		value any
		size  int
		gone  bool
	}
	drop := func(where, why string) kept {
		l.warn("%s: key %s %s -- ignoring it", what, cut(repr(where), 80), why)
		return kept{gone: true}
	}
	var walk func(node any, where string, depth int) kept
	walk = func(node any, where string, depth int) kept {
		size := 1
		var out any
		switch v := node.(type) {
		case *object:
			if depth >= maxLayerDepth {
				return drop(where, "is nested too deeply")
			}
			copied := newObject()
			for _, key := range v.keys {
				path := key
				if where != "" {
					path = where + "." + key
				}
				one := walk(v.vals[key], path, depth+1)
				size += one.size
				if !one.gone {
					copied.set(key, one.value)
				}
			}
			out = copied
		case []any:
			if depth >= maxLayerDepth {
				return drop(where, "is nested too deeply")
			}
			copied := []any{}
			for i, item := range v {
				one := walk(item, fmt.Sprintf("%s[%d]", where, i), depth+1)
				size += one.size
				if !one.gone {
					copied = append(copied, one.value)
				}
			}
			out = copied
		case string:
			if label := secretShape(v); label != "" {
				return drop(where, "holds "+label+"; move the value to ~/.talos/.env and reference it as env:NAME")
			}
			return kept{value: v, size: 1}
		default:
			return kept{value: v, size: 1}
		}
		if size > maxLayerNodes {
			return drop(where, "expands to too many values (nested too deep)")
		}
		return kept{value: out, size: size}
	}
	if out, ok := walk(layer, "", 0).value.(*object); ok {
		return out
	}
	return newObject()
}

func (l *loader) checkAgents(layer *object, what string) *object {
	value := layer.get("agents")
	if value == nil {
		return layer
	}
	agents, ok := value.(*object)
	if !ok {
		l.warn("%s: agents must be a mapping -- ignoring it", what)
		layer.del("agents")
		return layer
	}
	if mode := agents.get("mode"); mode != nil && !oneOf(mode, profileModes) {
		l.warn("%s: agents.mode must be native, adapter or inline -- got: %s -- ignoring it", what, kindName(mode))
		agents.del("mode")
	}
	value = agents.get("profiles")
	if value == nil {
		return layer
	}
	profiles, ok := value.(*object)
	if !ok {
		l.warn("%s: agents.profiles must be a mapping -- ignoring it", what)
		agents.del("profiles")
		return layer
	}
	clean := newObject()
	for _, name := range profiles.keys {
		profile, isObject := profiles.vals[name].(*object)
		switch {
		case !profileName.MatchString(name):
			l.warn("%s: ignoring profile name %s (1-32 characters of A-Z a-z 0-9 _ -, starting with a letter or digit)",
				what, cut(repr(name), 40))
		case !isObject:
			l.warn("%s: agents.profiles.%s must be a mapping -- ignoring it", what, name)
		default:
			if mode := profile.get("mode"); mode != nil && !oneOf(mode, profileModes) {
				l.warn("%s: agents.profiles.%s.mode must be native, adapter or inline -- got: %s -- ignoring it",
					what, name, kindName(mode))
				profile.del("mode")
			}
			clean.set(name, profile)
		}
	}
	agents.set("profiles", clean)
	return layer
}

func (l *loader) dropRepoOnly(layer *object, parts []string, shown string) *object {
	out := newObject()
	for _, key := range layer.keys {
		value := layer.vals[key]
		sub := append(parts[:len(parts):len(parts)], key)
		if inner, ok := value.(*object); ok {
			kept := l.dropRepoOnly(inner, sub, shown)
			if len(kept.keys) > 0 || len(inner.keys) == 0 {
				out.set(key, kept)
			}
		} else if l.schema.repoOnly(sub) {
			if value != nil {
				l.warn("user-level config %s: ignoring repo-only key %s (set it in the repo's config file, not the user-level one)",
					shown, cut(repr(strings.Join(sub, ".")), 80))
			}
		} else {
			out.set(key, value)
		}
	}
	return out
}

func (l *loader) dropAllowList(layer *object, what string) *object {
	agents := digObject(layer, "agents")
	if agents == nil {
		return layer
	}
	if agents.has("model_from_allow") {
		agents.del("model_from_allow")
		l.warn("%s: ignoring agents.model_from_allow (honoured from the user-level file only)", what)
	}
	if profiles := digObject(agents, "profiles"); profiles != nil {
		for _, name := range profiles.keys {
			if profile, ok := profiles.vals[name].(*object); ok && profile.has("model_from_allow") {
				profile.del("model_from_allow")
				l.warn("%s: ignoring agents.profiles.%s.model_from_allow (honoured from the user-level file only)",
					what, cut(repr(name), 40))
			}
		}
	}
	return layer
}

func (l *loader) dropUserOnly(layer *object, what string) *object {
	for _, key := range l.schema.keys {
		if key.Scope != "user" || len(key.parts) != 2 {
			continue // a deeper key goes with its section's own row
		}
		if body := digObject(layer, key.parts[0]); body != nil && body.has(key.parts[1]) {
			body.del(key.parts[1])
			l.warn("%s: ignoring key '%s' (honoured from the user-level file's top level only)", what, key.Key)
		}
	}
	return layer
}

// merge lays over on top of base, key by key. A null never erases a value.
func merge(base, over *object) *object {
	out := shallow(base)
	for _, key := range over.keys {
		value := over.vals[key]
		if value == nil && out.has(key) {
			continue
		}
		top, isObject := value.(*object)
		under, hasObject := out.get(key).(*object)
		if isObject && hasObject {
			out.set(key, merge(under, top))
		} else {
			out.set(key, value)
		}
	}
	return out
}

func (l *loader) checkModelFrom(merged, user *object) error {
	allow := map[string]bool{}
	if hosts, ok := dig(user, []string{"agents", "model_from_allow"}).([]any); ok {
		for _, host := range hosts {
			if name, ok := host.(string); ok && strings.TrimSpace(name) != "" {
				allow[strings.ToLower(strings.TrimSpace(name))] = true
			}
		}
	}
	type site struct {
		key string
		url any
	}
	sites := []site{{"agents.model_from", dig(merged, []string{"agents", "model_from"})}}
	if profiles := digObject(merged, "agents", "profiles"); profiles != nil {
		for _, name := range profiles.keys {
			if profile, ok := profiles.vals[name].(*object); ok {
				sites = append(sites, site{"agents.profiles." + name + ".model_from", profile.get("model_from")})
			}
		}
	}
	for _, one := range sites {
		text, isString := one.url.(string)
		if one.url == nil || (isString && strings.TrimSpace(text) == "") {
			continue
		}
		why := "scheme"
		if isString {
			why = modelFromProblem(text, allow)
		}
		if why != "" {
			return l.stop("reason=model-from-refused key=%s why=%s", cut(unsafeName.ReplaceAllString(one.key, "?"), 80), why)
		}
	}
	return nil
}

func modelFromProblem(text string, allow map[string]bool) string {
	parsed, ok := parseURL(text)
	switch {
	case !ok:
		return "host-not-allowed"
	case parsed.scheme != "http" && parsed.scheme != "https":
		return "scheme"
	case strings.Contains(parsed.netloc, "@"):
		return "userinfo"
	case parsed.host == "localhost":
		return ""
	}
	if address, err := netip.ParseAddr(parsed.host); err == nil && address.IsLoopback() {
		return ""
	}
	if parsed.host != "" && allow[parsed.host] {
		return ""
	}
	return "host-not-allowed"
}

// ── profiles ─────────────────────────────────────────────────────────────────

type roleRef struct {
	owner, role, name string
}

// roleRefs lists the roles that borrow another profile's connection.
func roleRefs(owner string, roles any) []roleRef {
	var out []roleRef
	entries, ok := roles.(*object)
	if !ok {
		return nil
	}
	for _, role := range entries.keys {
		if name, ok := dig(entries.vals[role], []string{"profile"}).(string); ok && strings.TrimSpace(name) != "" {
			out = append(out, roleRef{owner, role, strings.TrimSpace(name)})
		}
	}
	return out
}

func safeRole(role string) string {
	return cut(unsafeName.ReplaceAllString(role, "?"), 40)
}

func (l *loader) checkRoleProfiles(agents, profiles *object, active string) error {
	sites := roleRefs(active, agents.get("roles"))
	for _, name := range l.names {
		sites = append(sites, roleRefs(name, dig(profiles, []string{name, "roles"}))...)
	}
	for _, one := range sites {
		if !oneOf(one.name, l.names) {
			return l.stop("reason=role-profile-unknown role=%s name=%s valid=%s",
				safeRole(one.role), cut(repr(one.name), 40), l.valid())
		}
		if one.name == one.owner {
			owner := one.owner
			if owner == "" {
				owner = "base"
			}
			return l.stop("reason=role-profile-cycle role=%s name=%s owner=%s", safeRole(one.role), one.name, owner)
		}
		for _, back := range roleRefs(one.name, dig(profiles, []string{one.name, "roles"})) {
			if back.role == one.role && (back.name == one.name || back.name == one.owner) {
				return l.stop("reason=role-profile-cycle role=%s name=%s via=%s", safeRole(one.role), one.name, back.name)
			}
		}
	}
	return nil
}

func (l *loader) valid() string {
	if len(l.names) == 0 {
		return "none"
	}
	return strings.Join(l.names, ",")
}

func (l *loader) applyProfile(merged *object) (*object, error) {
	agents := digObject(merged, "agents")
	if agents == nil {
		agents = newObject()
	}
	profiles := digObject(agents, "profiles")
	if profiles == nil {
		profiles = newObject()
	}
	l.names = nil
	for _, name := range profiles.keys {
		if _, ok := profiles.vals[name].(*object); ok && profileName.MatchString(name) {
			l.names = append(l.names, name)
		}
	}
	if err := l.checkRoleProfiles(agents, profiles, ""); err != nil {
		return nil, err
	}
	for _, name := range l.names {
		profile := digObject(profiles, name)
		if !profile.has("max_parallel") {
			continue
		}
		value := profile.get("max_parallel")
		if n, ok := wholeNumber(value); !ok || n < 1 {
			return nil, l.stop("reason=profile-max-parallel-invalid key=agents.profiles.%s.max_parallel value=(%s)",
				safeRole(name), kindName(value))
		}
	}
	requested, origin := strings.TrimSpace(l.getenv("TALOS_PROFILE")), "env"
	if requested == "" {
		name, _ := agents.get("profile").(string)
		requested, origin = strings.TrimSpace(name), "config"
	}
	if len(l.names) == 0 && requested == "" && !l.declared {
		return merged, nil
	}
	base := shallow(agents)
	base.del("profile")
	base.del("profiles")
	l.resolved = map[string]*object{}
	for _, name := range l.names {
		l.resolved[name] = resolveProfile(base, digObject(profiles, name))
	}
	if requested == "" {
		return merged, nil
	}
	if _, ok := l.resolved[requested]; !ok {
		return nil, l.stop("reason=profile-unknown name=%s origin=%s valid=%s", cut(repr(requested), 40), origin, l.valid())
	}
	candidates := []string{requested}
	if fallback, ok := l.resolved[requested].get("fallback").([]any); ok {
		for _, one := range fallback {
			if name, ok := one.(string); ok && name != requested && l.resolved[name] != nil {
				candidates = append(candidates, name)
			}
		}
	}
	var skipped []string
	onlyRunner := true
	for _, name := range candidates {
		reason, runner := l.profileProblem(l.resolved[name])
		if reason == "" {
			l.active = name
			break
		}
		skipped = append(skipped, name+":"+reason)
		onlyRunner = onlyRunner && runner
	}
	if l.active == "" && (l.lenient || (onlyRunner && l.getenv("TALOS_PROFILE_RUNNER_OPTIONAL") == "1")) {
		l.active = requested
	}
	if l.active == "" {
		return nil, l.stop("reason=profile-unusable requested=%s harness=%s skipped=%s",
			cut(repr(requested), 40), l.harness, strings.Join(skipped, ","))
	}
	view := shallow(agents)
	chosen := l.resolved[l.active]
	for _, key := range chosen.keys {
		if key != "max_parallel" { // a key of the profile alone
			view.set(key, chosen.vals[key])
		}
	}
	if err := l.checkRoleProfiles(view, profiles, l.active); err != nil {
		return nil, err
	}
	out := shallow(merged)
	out.set("agents", view)
	return out, nil
}

// resolveProfile lays a profile over the base agents keys; its roles merge role
// by role, and a null drops the role.
func resolveProfile(base, profile *object) *object {
	out := shallow(base)
	for _, key := range profile.keys {
		if key == "profile" || key == "profiles" {
			continue
		}
		value := clone(profile.vals[key])
		over, isObject := value.(*object)
		under, hasObject := out.get(key).(*object)
		if key != "roles" || !isObject || !hasObject {
			out.set(key, value)
			continue
		}
		roles, _ := clone(under).(*object)
		for _, role := range over.keys {
			entry := over.vals[role]
			top, topOK := entry.(*object)
			low, lowOK := roles.get(role).(*object)
			switch {
			case entry == nil:
				roles.del(role)
			case topOK && lowOK:
				roles.set(role, merge(low, top))
			default:
				roles.set(role, entry)
			}
		}
		out.set(key, roles)
	}
	return out
}

// profileProblem says why a profile cannot run here, or is empty. runner is
// true when all that is wrong is a runner missing from PATH.
func (l *loader) profileProblem(profile *object) (reason string, runner bool) {
	name, _ := profile.get("runner").(string)
	if name == "" {
		name = "claude"
	}
	mode := l.profileMode(profile, name)
	if l.harness != "unknown" && l.harness != "claude-code" && mode == "native" {
		return "mode-native-unsupported-by-" + l.harness, false
	}
	if name == "custom" {
		if value := profile.get("runner_cmd"); empty(value) || strings.TrimSpace(scalarText(value)) == "" {
			return "runner-custom-has-no-runner_cmd", false
		}
		return "", false
	}
	if cli := runnerCLI[name]; cli != "" && l.available(cli) {
		return "", false
	}
	return "runner-" + cut(unsafeName.ReplaceAllString(name, "?"), 20) + "-not-on-path", true
}

func (l *loader) profileMode(profile *object, runner string) string {
	if mode := profile.get("mode"); oneOf(mode, profileModes) {
		return scalarText(mode)
	}
	subagents := "auto"
	if profile.has("subagents") {
		subagents = strings.ToLower(strings.TrimSpace(scalarText(profile.get("subagents"))))
	}
	if subagents == "true" {
		return "native"
	}
	if subagents != "false" && (l.harness == "claude-code" || (l.harness == "unknown" && runner == "claude")) {
		return "native"
	}
	if runner == "pi" {
		return "inline"
	}
	return "adapter"
}

func scalarText(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return dumps(value)
}

// applyEnv lays the keys' environment variables over the files.
func (l *loader) applyEnv(merged *object) *object {
	out, _ := clone(merged).(*object)
	for _, key := range l.schema.keys {
		if key.Env == "" || strings.Contains(key.Key, "*") {
			continue
		}
		value := l.getenv(key.Env)
		if value == "" {
			continue
		}
		if key.Env == "MAX_FIX_ATTEMPTS" {
			n, err := strconv.ParseUint(value, 10, 16)
			if err != nil || len(value) > 3 || n < 1 || n > 100 {
				l.say("MAX_FIX_ATTEMPTS must be an integer from 1 to 100 -- ignoring it")
				continue
			}
		}
		node := out
		for _, part := range key.parts[:len(key.parts)-1] {
			next, ok := node.get(part).(*object)
			if !ok {
				next = newObject()
				node.set(part, next)
			}
			node = next
		}
		node.set(key.parts[len(key.parts)-1], value)
	}
	return out
}

// ── unknown keys and the per-key validators ──────────────────────────────────

// flatten lists every value below a mapping under its dotted path; a list is
// one value, and null is no value.
func flatten(value any, prefix string, out *object) {
	if node, ok := value.(*object); ok {
		for _, key := range node.keys {
			path := key
			if prefix != "" {
				path = prefix + "." + key
			}
			flatten(node.vals[key], path, out)
		}
	} else if value != nil {
		out.set(prefix, value)
	}
}

func (l *loader) unknownKeys(merged *object) {
	if l.getenv("TALOS_CONFIG_STRICT_KEYS") == "0" {
		return
	}
	count := 0
	report := func(display string, parts []string) {
		count++
		suggestion := ""
		if count <= maxSuggested {
			suggestion = l.schema.suggest(parts)
		}
		if suggestion == "" {
			l.warn("unknown config key %s", repr(display))
		} else {
			l.warn("unknown config key %s (did you mean %s?)", repr(display), repr(suggestion))
		}
	}
	check := func(from *object, prefix string) {
		flat := newObject()
		flatten(from, "", flat)
		for _, key := range flat.keys {
			parts := strings.Split(key, ".")
			if isNote(parts[len(parts)-1]) || l.schema.known(parts) {
				continue
			}
			if prefix == "" && (parts[0] == "projects" || (l.section != nil && dig(l.section, parts) != nil)) {
				continue
			}
			report(prefix+key, parts)
		}
	}
	check(merged, "")
	if l.section != nil {
		check(l.section, l.sectionKey+".")
	}
}

func (l *loader) validate(merged *object) {
	at := func(key string) any { return dig(merged, strings.Split(key, ".")) }
	flat := newObject()
	flatten(merged, "", flat)

	checks, _ := at("merge.required_checks").([]any)
	if at("verify.qa_mode") == "ci" && len(checks) == 0 {
		l.say("verify.qa_mode=ci with empty/absent merge.required_checks -- resolving to 'local' (ci mode would " +
			"pass QA vacuously with no required checks to poll)")
	}
	l.observers(flat.get("observers"))
	if value := flat.get("verify.dev_tests"); value != nil && !eachString(value, func(text string) bool {
		return strings.TrimSpace(text) != ""
	}) {
		l.say("verify.dev_tests must be a list of non-empty command strings -- got: %s -- reading it as empty", kindName(value))
	}
	if value := at("tests.e2e_journeys"); value != nil && !eachString(value, isRepoPath) {
		l.say("tests.e2e_journeys must be a list of repo-relative spec paths -- got: %s -- reading it as unset", kindName(value))
	}
	if value := at("pipeline.consolidate_roles"); value != nil {
		if _, ok := value.(bool); !ok {
			l.say("pipeline.consolidate_roles must be true or false -- got: %s -- using default", kindName(value))
		}
	}
	if value := at("pipeline.role_pilot_issues"); value != nil && !isIssueList(value) {
		l.say("pipeline.role_pilot_issues must be a list of distinct positive issue numbers -- got: %s -- reading it as unset",
			kindName(value))
	}
	l.budget(flat)
	l.integers(flat)
	l.spend(flat)
	l.fallbacks(flat)
	l.efforts(flat)
	for _, name := range l.names {
		if resolved := l.resolved[name]; resolved != nil && name != l.active {
			view := newObject()
			flatten(resolved, "agents", view)
			l.integers(view)
			for _, key := range view.keys {
				if isEffortKey(key) {
					l.effort(key, view.vals[key])
				}
			}
		}
	}
}

func eachString(value any, fits func(string) bool) bool {
	items, ok := value.([]any)
	if !ok {
		return false
	}
	for _, item := range items {
		if text, ok := item.(string); !ok || !fits(text) {
			return false
		}
	}
	return true
}

var specPath = regexp.MustCompile(`^[A-Za-z0-9_./()\[\]-]+$`)

func isRepoPath(text string) bool {
	return specPath.MatchString(text) && !strings.HasPrefix(text, "/") && !oneOf("..", strings.Split(text, "/"))
}

func isIssueList(value any) bool {
	items, ok := value.([]any)
	if !ok {
		return false
	}
	seen := map[string]bool{}
	for _, item := range items {
		if n, whole := wholeNumber(item); !isInt(item) || !whole || n <= 0 || seen[dumps(item)] {
			return false
		}
		seen[dumps(item)] = true
	}
	return true
}

var observerName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

func (l *loader) observers(value any) {
	if value == nil {
		return
	}
	items, ok := value.([]any)
	if !ok {
		l.say("observers must be a list of objects -- reading it as empty")
		return
	}
	seen := map[string]bool{}
	for i, item := range items {
		one, ok := item.(*object)
		if !ok {
			l.say("observers[%d] must be an object -- dropped", i)
			continue
		}
		name, _ := one.get("name").(string)
		if !observerName.MatchString(name) {
			l.say("observers[%d].name is invalid -- dropped", i)
			continue
		}
		if seen[name] {
			l.say("observers '%s' is a duplicate name -- dropped", name)
			continue
		}
		stages, _ := one.get("stages").([]any)
		if one.get("stages") != "*" && (len(stages) == 0 || !eachString(one.get("stages"), func(text string) bool {
			return oneOf(text, observerRoles)
		})) {
			l.say("observers '%s'.stages names an unknown role -- dropped", name)
			continue
		}
		if text, _ := one.get("collect").(string); strings.TrimSpace(text) == "" {
			l.say("observers '%s'.collect is required -- dropped", name)
			continue
		}
		if value := one.get("on_findings"); value != nil {
			verdicts, ok := value.(*object)
			for _, role := range keysOf(verdicts) {
				ok = ok && (role == "*" || oneOf(role, observerRoles)) &&
					oneOf(verdicts.vals[role], []string{"fail", "warn", "attach"})
			}
			if !ok {
				l.say("observers '%s'.on_findings is invalid -- dropped", name)
				continue
			}
		}
		if value := one.get("on_error"); value != nil && !oneOf(value, []string{"fail", "warn"}) {
			l.say("observers '%s'.on_error is not fail or warn -- dropped", name)
			continue
		}
		if value := one.get("timeout_s"); value != nil {
			if n, _ := wholeNumber(value); !isInt(value) || n <= 0 {
				l.say("observers '%s'.timeout_s must be a positive integer -- using 60", name)
			}
		}
		for _, key := range []string{"start", "stop"} {
			if value := one.get(key); value != nil {
				if _, ok := value.(string); !ok {
					l.say("observers '%s'.%s must be a command string -- ignored", name, key)
				}
			}
		}
		seen[name] = true
	}
}

func keysOf(o *object) []string {
	if o == nil {
		return nil
	}
	return o.keys
}

func (l *loader) budget(flat *object) {
	for _, one := range []struct{ name, kind, want string }{
		{"max_test_to_prod_ratio", "number", "a number (0 turns the ratio rule off)"},
		{"free_test_lines", "number", "a number of lines (0 judges from the first test line)"},
		{"forbid_ticket_named_files", "bool", "true or false"},
		{"forbid_ticket_named_funcs", "bool", "true or false"},
		{"browser_specs_only_for_journeys", "bool", "true or false"},
		{"override_label", "label", "a label name"},
	} {
		key := "tests.budget." + one.name
		value := flat.get(key)
		if value == nil {
			continue
		}
		fits := false
		switch v := value.(type) {
		case bool:
			fits = one.kind == "bool"
		case number:
			f, err := strconv.ParseFloat(v.text, 64)
			fits = one.kind == "number" && err == nil && f >= 0 && !math.IsInf(f, 0)
		case string:
			fits = one.kind == "label" && v != "" && strings.TrimSpace(v) == v && !strings.ContainsAny(v, ",\n")
		}
		if !fits {
			l.say("%s must be %s -- got: %s -- reading it as unset", key, one.want, kindName(value))
		}
	}
}

type intRange struct {
	unit   string
	lo, hi int64
}

var intKeys = map[string]intRange{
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

var digitText = regexp.MustCompile(`^\s*[0-9]{1,18}\s*$`)

func intSpec(key string) (intRange, bool) {
	parts := strings.Split(key, ".")
	if len(parts) == 4 && parts[0] == "agents" && parts[1] == "roles" &&
		(parts[3] == "stage_timeout_s" || parts[3] == "context_window") {
		key = "agents." + parts[3]
	}
	spec, ok := intKeys[key]
	return spec, ok
}

func (l *loader) integers(flat *object) {
	for _, key := range flat.keys {
		spec, ok := intSpec(key)
		if !ok {
			continue
		}
		value := flat.vals[key]
		n, whole := wholeNumber(value)
		if text, isString := value.(string); isString && digitText.MatchString(text) {
			n, _ = strconv.ParseInt(strings.TrimSpace(text), 10, 64)
			whole = true
		}
		switch {
		case whole && n == 0 && strings.HasSuffix(key, ".stage_timeout_s"):
		case whole && n >= spec.lo && n <= spec.hi:
		case whole && n > spec.hi:
			l.say("%s must be at most %d (%s) -- got: %s -- using default", key, spec.hi, spec.unit, kindName(value))
		default:
			what := "a positive integer"
			if spec.lo < 1 {
				what = "a non-negative integer"
			}
			l.say("%s must be %s (%s) -- got: %s -- using default", key, what, spec.unit, kindName(value))
		}
	}
}

var pythonInt = regexp.MustCompile(`^\s*\+?[0-9]+(?:_[0-9]+)*\s*$`)

func (l *loader) spend(flat *object) {
	if value := flat.get("limits.tokens_per_issue"); value != nil {
		n, whole := wholeNumber(value)
		text, isString := value.(string)
		if !(whole && n >= 0) && !(isString && pythonInt.MatchString(text)) {
			l.say("limits.tokens_per_issue must be a positive integer (tokens) -- got: %s -- treating the guard as off", kindName(value))
		}
	}
	if value := flat.get("limits.warn_at"); value != nil {
		text, fits := "", false
		switch v := value.(type) {
		case number:
			text = v.text
		case string:
			text = strings.TrimSpace(v)
		}
		if f, err := strconv.ParseFloat(text, 64); err == nil {
			fits = f > 0 && f <= 1
		}
		if !fits {
			l.say("limits.warn_at must be a number greater than 0 and at most 1 -- got: %s -- using default", kindName(value))
		}
	}
	if value := flat.get("spend.comment"); value != nil {
		if _, ok := value.(bool); !ok {
			l.say("spend.comment must be true or false -- got: %s -- using default", kindName(value))
		}
	}
}

var shortDigits = regexp.MustCompile(`^[0-9]{1,6}$`)

func (l *loader) fallbacks(flat *object) {
	for _, key := range flat.keys {
		value := flat.vals[key]
		if key == "agents.provider_down_s" {
			n, _ := wholeNumber(value)
			fits := isInt(value)
			if text, ok := value.(string); ok && shortDigits.MatchString(text) {
				n, _ = strconv.ParseInt(text, 10, 64)
				fits = true
			}
			if !fits || n < 60 || n > 86400 {
				l.say("%s must be an integer from 60 to 86400 (seconds) -- got: %s -- ignoring it", key, kindName(value))
			}
			continue
		}
		parts := strings.Split(key, ".")
		if key != "agents.fallback" &&
			!(len(parts) == 4 && parts[0] == "agents" && parts[1] == "roles" && parts[3] == "fallback") {
			continue
		}
		items, _ := value.([]any)
		seen := map[string]bool{}
		fits := len(items) >= 1 && len(items) <= 5 && eachString(value, func(text string) bool {
			first := !seen[text]
			seen[text] = true
			return first && (oneOf(text, runnerNames) || oneOf(text, l.names))
		})
		if !fits {
			l.say("%s must be a list of 1-5 distinct runners from %s or profile names -- got: %s -- ignoring it",
				key, strings.Join(runnerNames, "|"), kindName(value))
		}
	}
}

func isEffortKey(key string) bool {
	return key == "agents.effort" || (strings.HasPrefix(key, "agents.roles.") && strings.HasSuffix(key, ".effort"))
}

func (l *loader) effort(key string, value any) {
	if !empty(value) && !oneOf(value, effortValues) {
		l.say("%s must be one of low, medium, high, max -- got: %s -- using default", key, kindName(value))
	}
}

func (l *loader) efforts(flat *object) {
	for _, key := range flat.keys {
		if isEffortKey(key) || key == "agents.restamp_effort" ||
			(strings.HasPrefix(key, "agents.roles.") && strings.HasSuffix(key, ".restamp_effort")) {
			l.effort(key, flat.vals[key])
		}
	}
}

// ── one check of both files ──────────────────────────────────────────────────

// LoaderFiles is what a LoaderCheck checks: the bytes a save would write. A nil
// slice is a file that does not exist.
type LoaderFiles struct {
	GlobalPath  string
	Global      []byte
	ProjectPath string
	Project     []byte
}

type checkInput struct {
	project                     *Project
	globalBefore, globalAfter   []byte
	projectBefore, projectAfter []byte
	trust                       string
	everyProblem                bool // list the schema's old complaints too
}

func parseOrNil(data []byte) any {
	if data == nil {
		return nil
	}
	value, err := parseBytes(data)
	if err != nil {
		return nil
	}
	return value
}

// check runs every rule over the drafts: its warnings, or Refused with every
// complaint.
func (s *Store) check(ctx context.Context, in checkInput) ([]Entry, error) {
	projectPath := ""
	if in.project != nil {
		projectPath = in.project.Path
	}
	newLoader := func(lenient bool) *loader {
		return &loader{schema: s.schema, getenv: s.getenv, available: s.available, trust: in.trust, lenient: lenient}
	}
	if strings.HasSuffix(projectPath, ".yml") || strings.HasSuffix(projectPath, ".yaml") {
		folder := projectPath[:strings.LastIndex(projectPath, "/")+1]
		return nil, bad(fmt.Sprintf("%sreason=config-legacy-file %s -- convert it by hand to %stalos.pipeline.json "+
			"(the YAML converter is in git history, #553)", linePrefix, projectPath, folder))
	}
	global, project := parseOrNil(in.globalAfter), parseOrNil(in.projectAfter)
	if !utf8.ValidString(dumps(global)) || !utf8.ValidString(dumps(project)) {
		return nil, bad("the check did not finish: a file holds text that is not valid Unicode")
	}

	base := newLoader(false)
	finished := base.run(s.globalPath, projectPath, global, in.globalAfter != nil, project, "") == nil
	lines := base.lines
	// The reference checks no projects section, because its temp copy is no
	// registered checkout. A section this draft changes is checked here as the
	// checkout it is for would read it.
	if sections := digObject(global, "projects"); finished && sections != nil {
		before := parseOrNil(in.globalBefore)
		for _, slug := range sections.keys {
			if dumps(sections.vals[slug]) == dumps(dig(before, []string{"projects", slug})) {
				continue
			}
			one := newLoader(true)
			if in.project != nil && slug == in.project.Slug {
				finished = one.run(s.globalPath, projectPath, global, true, project, slug) == nil && finished
			} else {
				one.userLayer(s.globalPath, global, slug)
			}
			lines = append(lines, one.lines...)
		}
	}
	warnings, errs := classify(lines)
	if len(errs) == 0 && s.loaderCheck != nil {
		more, err := s.loaderCheck(ctx, LoaderFiles{GlobalPath: s.globalPath, Global: in.globalAfter,
			ProjectPath: projectPath, Project: in.projectAfter})
		if err != nil {
			errs = append(errs, Entry{Message: "the config loader did not finish checking the files"})
			finished = false
		}
		hide := s.schema.hider(global, project)
		for _, line := range more {
			lines = append(lines, hide(line))
		}
		var found []Entry
		warnings, found = classify(lines)
		errs = append(errs, found...)
	}

	for _, one := range []struct {
		name          string
		before, after any
	}{{"global", parseOrNil(in.globalBefore), global}, {"project", parseOrNil(in.projectBefore), project}} {
		after, ok := one.after.(*object)
		if !ok {
			continue
		}
		old := map[string]bool{}
		if before, ok := one.before.(*object); ok {
			for _, entry := range s.schema.typeProblems(before) {
				old[entry.Message] = true
			}
		}
		for _, entry := range s.schema.typeProblems(after) {
			entry.file = one.name
			entry.Message = scrub(entry.Message)
			switch {
			case !old[entry.Message] && s.strictSchema:
				errs = append(errs, entry)
			case !old[entry.Message] || in.everyProblem:
				warnings = append(warnings, entry)
			}
		}
	}
	if len(errs) > 0 {
		return nil, &Refused{Status: 422, Reason: "invalid", Errors: errs, Warnings: warnings, checked: finished}
	}
	return warnings, nil
}

// classify splits the loader's lines: every one refuses a save but an unknown
// key, and a partial read, which is about the load and not the files.
func classify(lines []string) (warnings, errs []Entry) {
	seen := map[string]bool{}
	for _, line := range lines {
		line = scrub(line)
		if seen[line] {
			continue
		}
		seen[line] = true
		entry := Entry{Key: namedKey(line), Message: line}
		if strings.HasPrefix(line, unknownLine) {
			warnings = append(warnings, entry)
		} else if strings.HasPrefix(line, linePrefix) && !strings.HasPrefix(line, partialLine) {
			errs = append(errs, entry)
		}
	}
	return warnings, errs
}

var (
	ignoredName = regexp.MustCompile(`ignoring profile name '([^']*)'`)
	namedKeys   = []*regexp.Regexp{
		regexp.MustCompile(`\bkey '([^']*)'`),
		regexp.MustCompile(`\bmodel-from-refused key=([A-Za-z0-9._?-]+)`),
		regexp.MustCompile(`: (agents(?:\.[\w-]+)*) must be`),
		regexp.MustCompile(`^pipeline-config: (\w+(?:\.[\w-]+)+)(?: must be|=)`),
	}
	listIndex = regexp.MustCompile(`\[\d+\].*`)
)

// namedKey is the config key a loader line is about, or nil.
func namedKey(line string) *string {
	key := ""
	if strings.Contains(line, "reason=profile-") {
		key = "agents.profile"
	} else if found := ignoredName.FindStringSubmatch(line); found != nil {
		key = "agents.profiles." + found[1]
	} else {
		for _, rx := range namedKeys {
			if found := rx.FindStringSubmatch(line); found != nil {
				key = listIndex.ReplaceAllString(found[1], "")
				break
			}
		}
	}
	if key == "" {
		return nil
	}
	return &key
}

// hider removes from a line every string of the drafts that may not be shown.
func (s *Schema) hider(values ...any) func(string) string {
	var pairs []string
	var walk func(path []string, value any, hide bool)
	walk = func(path []string, value any, hide bool) {
		hide = hide || s.hidden(path, value)
		switch v := value.(type) {
		case *object:
			for _, key := range v.keys {
				walk(append(path[:len(path):len(path)], key), v.vals[key], hide)
			}
		case []any:
			for _, item := range v {
				walk(path, item, hide)
			}
		case string:
			if hide && len(v) >= 4 {
				pairs = append(pairs, v, Masked)
			}
		}
	}
	for _, value := range values {
		walk(nil, value, false)
	}
	return strings.NewReplacer(pairs...).Replace
}

// ── the problems list of a draft (POST /json/check) ──────────────────────────

// Problem is one complaint as the raw editor lists it.
type Problem struct {
	Severity   string  `json:"severity"` // error or warning
	Kind       string  `json:"kind"`     // json, secret, profile, repo-only, unknown, schema or other
	File       *string `json:"file"`     // global or project
	Path       *string `json:"path"`
	Key        *string `json:"key"`
	Line       *int    `json:"line"`
	Message    string  `json:"message"`
	Suggestion *string `json:"suggestion"`
}

// CheckState is one line of the checks list: ok, warning, failed or "not
// checked". A check that did not run is never ok.
type CheckState struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	State string `json:"state"`
}

var checkNames = [][2]string{
	{"json", "valid JSON"},
	{"secret", "no secret-shaped values"},
	{"profile", "profile names valid and the active profile present"},
	{"repo-only", "no repo-only key in the global file"},
	{"unknown", "unknown keys"},
}

func kindOf(entry Entry) string {
	message := entry.Message
	switch {
	case entry.Kind != "":
		return entry.Kind
	case strings.HasPrefix(message, unknownLine):
		return "unknown"
	case strings.Contains(message, "ignoring repo-only key "):
		return "repo-only"
	case strings.Contains(message, "; move the value to ~/.talos/.env"):
		return "secret"
	case strings.Contains(message, "reason=profile-") || strings.Contains(message, "profile name ") ||
		strings.Contains(message, "agents.profile"):
		return "profile"
	}
	return "other"
}

type draftFile struct {
	name string
	data *object
	text string // as it may be shown
}

// locate finds a named key as this file writes it: the loader names a key of
// the active profile, or of a projects section, by the plain key it sets.
func locate(data *object, key, slug string) []string {
	parts := strings.Split(key, ".")
	if named, ok := splitKey(key); ok && named[0] == "projects" {
		parts = named
	}
	candidates := [][]string{parts}
	add := func(lead []string) {
		if parts[0] != "agents" {
			return
		}
		for _, name := range keysOf(digObject(data, append(append([]string{}, lead...), "agents", "profiles")...)) {
			candidates = append(candidates, append(append(append([]string{}, lead...), "agents", "profiles", name), parts[1:]...))
		}
	}
	add(nil)
	if slug != "" {
		lead := []string{"projects", slug}
		candidates = append(candidates, append(append([]string{}, lead...), parts...))
		add(lead)
	}
	for _, one := range candidates {
		if holds(data, one) {
			return one
		}
	}
	return nil
}

// lineOf is the line of a key's name: for each segment the first "<segment>":
// after its parent's; 0 when the text does not spell it that way.
func lineOf(text string, parts []string) int {
	at, start := 0, 0
	for _, part := range parts {
		quoted := dumps(part)
		for {
			i := strings.Index(text[at:], quoted)
			if i < 0 {
				return 0
			}
			start = at + i
			at = start + len(quoted)
			if strings.HasPrefix(strings.TrimLeft(text[at:], " \t\r\n"), ":") {
				break
			}
		}
	}
	return strings.Count(text[:start], "\n") + 1
}

var didYouMean = regexp.MustCompile(`\(did you mean '([^']*)'\?\)`)

// suggestionOf is the loader's suggestion as a key this file can be renamed to.
func suggestionOf(message, named string, actual []string) []string {
	found := didYouMean.FindStringSubmatch(message)
	if found == nil || strings.Contains(found[1], "*") {
		return nil
	}
	parts := strings.Split(found[1], ".")
	lead := actual
	if len(lead) > 2 && lead[0] == "projects" {
		lead = lead[:2]
	} else {
		lead = nil
	}
	rest := actual[len(lead):]
	if len(rest) > 3 && rest[0] == "agents" && rest[1] == "profiles" {
		if parts[0] == "agents" && strings.Join(rest, ".") != strings.TrimPrefix(named, joinKey(lead)+".") {
			parts = append(append([]string{}, rest[:3]...), parts[1:]...)
		}
		if len(parts) < 4 || !matches(rest[:3], parts[:3]) {
			return nil // the rename would move the key out of its profile
		}
	}
	return append(append([]string{}, lead...), parts...)
}

func (s *Store) problem(entry Entry, severity string, project *Project, drafts []draftFile) Problem {
	out := Problem{Severity: severity, Kind: kindOf(entry), Key: entry.Key, Line: entry.Line, Message: entry.Message}
	slug := ""
	if project != nil {
		slug = project.Slug
	}
	file := entry.file
	var actual []string
	if entry.Key != nil {
		for _, draft := range drafts {
			switch {
			case entry.file != "" && draft.name != entry.file:
				continue
			case strings.Contains(entry.Message, "user-level config ") || strings.Contains(entry.Message, "global config "):
				if draft.name != "global" {
					continue
				}
			case project != nil && strings.Contains(entry.Message, "config "+repr(project.Path)):
				if draft.name != "project" {
					continue
				}
			}
			if actual = locate(draft.data, *entry.Key, slug); actual != nil {
				key := joinKey(actual)
				file, out.Key = draft.name, &key
				if line := lineOf(draft.text, actual); line > 0 {
					out.Line = &line
				}
				if out.Kind == "unknown" {
					if to := suggestionOf(entry.Message, *entry.Key, actual); to != nil && !taken(draft.data, to) {
						suggestion := joinKey(to)
						out.Suggestion = &suggestion
					}
				}
				break
			}
		}
	}
	if file != "" {
		path := s.globalPath
		if file == "project" && project != nil {
			path = project.Path
		}
		out.File, out.Path = &file, &path
	}
	return out
}

func textOf(text *string) string {
	if text == nil {
		return ""
	}
	return *text
}

// distinct lists an unknown key of the active profile once: the loader names it
// twice.
func distinct(problems []Problem) []Problem {
	out := []Problem{}
	at := map[string]int{}
	for _, one := range problems {
		id := one.Message
		if one.Kind == "unknown" {
			id = "\x00" + textOf(one.File) + "\x00" + textOf(one.Key)
		}
		if i, ok := at[id]; ok {
			if out[i].Suggestion == nil {
				out[i].Suggestion = one.Suggestion
			}
			continue
		}
		at[id] = len(out)
		out = append(out, one)
	}
	return out
}

func checksOf(problems []Problem, parsed, checked bool) []CheckState {
	out := []CheckState{}
	for _, check := range checkNames {
		state := "not checked"
		if (check[0] == "json" && parsed) || (check[0] != "json" && checked) {
			state = "ok"
		}
		for _, one := range problems {
			if one.Kind != check[0] {
				continue
			}
			if one.Severity == "error" {
				state = "failed"
				break
			}
			state = "warning"
		}
		out = append(out, CheckState{Name: check[0], Label: check[1], State: state})
	}
	return out
}

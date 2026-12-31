package config

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unicode"
)

// This file holds the typed policies other stages consume, the digest the
// config guard compares, and the seal that keeps one run on one configuration.

// ── Adapter selection ───────────────────────────────────────────────────────

var (
	vcsKeys      = []string{"provider", "source", "tracker", "review", "ci"}
	vcsProviders = []string{"github", "github-api", "gitlab", "azure", "file"}
)

func (c *Config) vcsPolicy() string {
	return vcsPolicy(c.merged, slices.Contains(c.loadErrors, "project"), c.vcsDropped)
}

// vcsPolicy selects the adapters on typed values: a list or a control character
// must not become a valid provider by being flattened to text.
func vcsPolicy(cfg *object, malformed, dropped bool) string {
	if malformed {
		return "malformed"
	}
	vcs := newObject()
	if v, ok := cfg.get("vcs"); ok {
		vcs = mapping(v)
	}
	if dropped || vcs == nil || slices.ContainsFunc(vcsKeys, func(k string) bool { return cfg.has("vcs." + k) }) {
		return "unreadable"
	}
	or := func(k string, fallback any) any {
		if v, ok := vcs.get(k); ok {
			return v
		}
		return fallback
	}
	host := or("provider", "github")
	review := or("review", host)
	words := make([]string, 0, len(vcsKeys)+1)
	for i, v := range []any{host, or("source", "git"), or("tracker", host), review, or("ci", review)} {
		allowed := vcsProviders
		if vcsKeys[i] == "source" {
			allowed = []string{"git"}
		}
		if s, ok := v.(string); ok && slices.Contains(allowed, s) {
			words = append(words, s)
		} else {
			words = append(words, "invalid")
		}
	}
	checks := "none"
	if list, _ := mapping(cfg.at("merge")).at("required_checks").([]any); len(list) > 0 &&
		!slices.ContainsFunc(list, func(v any) bool { return !validCheck(v) }) {
		checks = "checks"
	}
	return strings.Join(append(words, checks), " ")
}

func validCheck(v any) bool {
	s, ok := v.(string)
	return ok && strip(s) != "" && allBytes(s, func(c byte) bool { return c >= 0x20 })
}

// VCSPolicy returns the adapter selection as one line of six words: provider,
// source, tracker, review, ci, and "checks" or "none" for a usable
// merge.required_checks. A selection that is not a known adapter reads
// "invalid". The whole line is "malformed" when the repository file did not
// parse, and "unreadable" when a vcs value was dropped or is not a mapping.
func (c *Config) VCSPolicy() string { return c.vcsPolicy() }

// RunnerPolicy is VCSPolicy followed by the runner and where its model comes
// from (configured, inherited or runner-default), the line that
// `pipeline-config.sh --vcs-policy` prints.
func (c *Config) RunnerPolicy() string {
	line := c.vcsPolicy()
	if line == "malformed" || line == "unreadable" {
		return line
	}
	agents := mapping(c.merged.at("agents"))
	runner := "claude"
	if v, ok := agents.get("runner"); ok {
		if runner, _ = v.(string); !slices.Contains(runnerIDs, runner) {
			runner = "invalid"
		}
	}
	model := "runner-default"
	if truthy(agents.at("model")) {
		model = "configured"
	} else if truthy(agents.at("model_from")) {
		model = "inherited"
	}
	return line + " " + runner + " " + model
}

// ── Risk policy and role consolidation ──────────────────────────────────────

func isWord(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) }

// riskAreas is pipeline.risk_areas folded for comparison, or empty when the list
// is missing or holds an entry that no text could match.
func riskAreas(pipeline *object) []string {
	out := []string{}
	list, ok := pipeline.at("risk_areas").([]any)
	if !ok {
		return out
	}
	for _, v := range list {
		s, ok := v.(string)
		if !ok || s == "" {
			return []string{}
		}
		letter := false
		for _, r := range s {
			if !isWord(r) && !strings.ContainsRune(" ./:@+-", r) {
				return []string{}
			}
			letter = letter || r != '_' && isWord(r) && !unicode.IsDigit(r)
		}
		s = strip(s)
		if !letter || slices.Contains([]string{"none", "null", "true", "false"}, strings.ToLower(s)) {
			return []string{}
		}
		out = append(out, foldCase(s))
	}
	return out
}

// foldCase is Python's casefold for the letters where it differs from a plain
// lower-casing in common use.
func foldCase(s string) string {
	return strings.NewReplacer("ß", "ss", "ς", "σ").Replace(strings.ToLower(s))
}

// riskPolicy reports the complete risk policy that turns an unset
// pipeline.consolidate_roles on. Any doubt is false.
func (l *loader) riskPolicy(cfg *object) bool {
	return len(l.loadErrors) == 0 && completeRiskPolicy(cfg, l.vcsDropped)
}

func completeRiskPolicy(cfg *object, vcsDropped bool) bool {
	pipeline, roles := mapping(cfg.at("pipeline")), mapping(cfg.at("roles"))
	if pipeline == nil || roles == nil || roles.at("independent_risk") != true {
		return false
	}
	words := strings.Fields(vcsPolicy(cfg, false, vcsDropped))
	if len(words) <= 4 {
		return false
	}
	for _, i := range []int{0, 2, 3} { // provider, tracker, review
		if words[i] != "github" && words[i] != "github-api" {
			return false
		}
	}
	for _, role := range []string{"reviewer", "qa"} {
		if v := roles.at(role); v != nil && v != true {
			return false
		}
	}
	if v, ok := pipeline.get("stages"); ok {
		stages, isList := v.([]any)
		if !isList || len(stages) > 0 && !(slices.Contains(stringsIn(stages), "reviewer") &&
			slices.Contains(stringsIn(stages), "qa")) {
			return false
		}
	}
	if v, ok := pipeline.get("stage_when"); ok {
		when := mapping(v)
		if when == nil || when.has("reviewer") || when.has("qa") {
			return false
		}
	}
	if len(riskAreas(pipeline)) == 0 {
		return false
	}
	required := mapping(roles.at("required_when"))
	if required.size() == 0 {
		return false
	}
	for _, role := range required.names() {
		globs, _ := required.vals[role].([]any)
		if !slices.Contains([]string{"reviewer", "security", "adversarial"}, role) || len(globs) == 0 {
			return false
		}
		for _, g := range globs {
			if s, ok := g.(string); !ok || !validGlob(s) {
				return false
			}
		}
	}
	return true
}

func stringsIn(list []any) []string {
	var out []string
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func validGlob(g string) bool {
	if g != strip(g) || !printable(g) || strings.Contains(g, `\`) || strings.Count(g, "**/") > 6 {
		return false
	}
	for _, segment := range strings.Split(g, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

// StagePolicy is the typed flow and role snapshot the stage resolver reads. Its
// JSON form is what `pipeline-config.sh --stage-policy` prints.
type StagePolicy struct {
	Stages any `json:"stages"`
	When   any `json:"when"`
	// AutoAreas is nil when automatic role selection is off, and empty when it
	// is on with no usable risk policy.
	AutoAreas    []string       `json:"auto_areas"`
	Roles        map[string]any `json:"roles"`
	RequiredWhen bool           `json:"required_when"`
}

// StagePolicy resolves the stage and role switches. It fails when a config file
// did not parse, or when pipeline or roles is not a mapping, because then a
// missing switch cannot be told from a lost one.
func (c *Config) StagePolicy() (StagePolicy, error) {
	section := func(key string) (*object, bool) {
		v, ok := c.merged.get(key)
		if !ok {
			return newObject(), true
		}
		m := mapping(v)
		return m, m != nil
	}
	pipeline, pok := section("pipeline")
	roles, rok := section("roles")
	if len(c.loadErrors) > 0 || !pok || !rok {
		return StagePolicy{}, &Error{ExitCode: ExitUnreadable, Reason: "stage-policy-unreadable",
			Message: "pipeline-config: --stage-policy: the config could not be read whole"}
	}
	p := StagePolicy{Stages: []any{}, When: map[string]any{}, Roles: map[string]any{}}
	if v, ok := pipeline.get("stages"); ok {
		p.Stages = export(v)
	}
	if v, ok := pipeline.get("stage_when"); ok {
		p.When = export(v)
	}
	for _, r := range schema().rows {
		if r.parts[0] != "roles" || r.typ != "bool" {
			continue
		}
		role := strings.Join(r.parts[1:], ".")
		if v := roles.at(role); v != nil {
			p.Roles[role] = export(v)
		} else {
			p.Roles[role] = r.def == "true"
		}
	}
	// Under independent_risk only an explicit false is off; otherwise only an
	// explicit (or inferred) true is on.
	auto := pipeline.at("consolidate_roles")
	if auto == true || auto != false && roles.at("independent_risk") == true {
		p.AutoAreas = []string{}
		if auto == true && completeRiskPolicy(c.merged, c.vcsDropped) {
			p.AutoAreas = riskAreas(pipeline)
		}
	}
	if v := roles.at("required_when"); v != nil {
		m, ok := v.(*object)
		p.RequiredWhen = !ok || m.size() > 0
	}
	return p, nil
}

// ── The config guard ────────────────────────────────────────────────────────

// ProjectLayer returns the bytes of the project config file as this checkout
// locates it, or nil when there is none. It runs before the stray-file gate: a
// file that is gone is the guard's to judge, not a read error.
func ProjectLayer(ctx context.Context, dir string, env []string) (raw []byte, err error) {
	defer catch(&err)
	l, err := newLoader(ctx, dir, env)
	if err != nil {
		return nil, err
	}
	l.requireSeal()
	path := l.projectPath()
	if path == "" || l.env["TALOS_RUN_BASE_BLOB"] != "" {
		return nil, nil
	}
	return os.ReadFile(l.abs(path))
}

// GuardDigest returns "<state>:<sha256>" of what this checkout resolves from
// userFile over the given project layer text. The state is "ok", "untrusted"
// when the trust check refuses userFile, or "noslug" when the map registry has
// no entry for the checkout. The digest covers the registry slug, the merged
// files and every reachable profile, but not which provider is up.
func GuardDigest(ctx context.Context, dir string, env []string, projectLayer []byte, userFile string) (string, error) {
	view, err := ReadGuard(ctx, dir, env, projectLayer, userFile)
	if err != nil {
		return "", err
	}
	return view.State + ":" + view.Digest, nil
}

// GuardView is what a checkout resolves from the user-level file: what
// GuardDigest prints, with the parts that tell one kind of change from another.
type GuardView struct {
	State string // "ok", "untrusted" or "noslug"
	Slug  string // the registry's entry for the checkout, "" for none
	// Digest covers the slug and the settings, as v0.29.0 hashes them.
	Digest string
	// Settings covers the settings without the slug, and the runner commands
	// that the user-level file approves for a shell, so that a stage cannot add
	// one.
	Settings string
}

// ReadGuard reads the GuardView of dir. Its arguments are GuardDigest's.
func ReadGuard(ctx context.Context, dir string, env []string, projectLayer []byte, userFile string) (view GuardView, err error) {
	defer catch(&err)
	l, err := newLoader(ctx, dir, env)
	if err != nil {
		return view, err
	}
	if l.sealed() {
		l.reject("") // inside a run the seal itself is the guard
	}
	if p := l.userProblem(); p != nil {
		l.fail(ExitUnreadable, p.reason, "%s", p.text)
	}
	v, err := parseJSON(projectLayer, false)
	project := mapping(v)
	if err != nil || project == nil {
		l.loadErrors = append(l.loadErrors, "project")
	}
	project = l.guardProject(project, "/dev/stdin")
	user := l.loadUser(userFile, "")
	merged := deepMerge(deepMerge(user, project), l.userProject)
	reach := newObject()
	if agents := mapping(merged.at("agents")); agents != nil {
		profiles := mapping(agents.at("profiles"))
		agents = agents.clone()
		agents.del("profiles")
		if profiles.size() > 0 {
			names := profiles.names()
			l.checkRoleRefs(agents, profiles, names, "")
			l.checkProfileCaps(profiles, names)
			if used := l.connections(agents, profiles); used.size() > 0 {
				agents.set("profiles", used)
				reach = l.operatorReach(used, user, l.userProject)
			}
		}
		merged = merged.clone()
		if agents.size() > 0 {
			merged.set("agents", agents)
		} else {
			merged.del("agents")
		}
	}
	slug := ""
	if userFile != "" {
		slug = l.checkoutSlug(userFile, "", "")
	}
	state := "ok"
	if trustProblem(l.abs(userFile), false) != nil {
		state = "untrusted"
	} else {
		raw, _, err := readOwned(l.abs(userFile))
		var v any
		if err == nil {
			v, err = parseJSON(raw, false)
		}
		file := mapping(v)
		readable := err == nil && file != nil
		if p, ok := file.get("projects"); ok && mapping(p) == nil {
			readable = false
		}
		if !readable {
			// A failed read, not a change: the caller tries again.
			l.fail(1, "guard-unreadable", "reason=guard-unreadable the user-level file could not be read")
		}
		if slug == "" {
			state = "noslug"
		}
	}
	text, _ := encodeJSON([]any{slug, merged}, jsonGuard)
	settings, _ := encodeJSON([]any{merged, operatorCommands(merged, reach, user, l.userProject)}, jsonGuard)
	return GuardView{State: state, Slug: slug, Digest: sha256Hex(text), Settings: sha256Hex(settings)}, nil
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// runnerCommands lists every runner_cmd below agents, whichever role or profile
// it belongs to.
func runnerCommands(o *object) []string {
	var found []string
	eachLeaf(mapping(o.at("agents")), nil, func(path []string, v any) {
		if text, ok := v.(string); ok && path[len(path)-1] == "runner_cmd" {
			found = append(found, text)
		}
	})
	return found
}

// operatorCommands are the runner commands of the user-level layers that decide
// what may use a shell: those that cfg holds too, word for word, and those with
// shell syntax that nothing in cfg asks for yet. A stage that adds one of the
// latter would approve a command before a repository asks for it. Only the
// profiles in reach count (#1712): a profile the run never uses neither
// approves a command nor changes the run when it is added, edited or removed.
func operatorCommands(cfg, reach *object, layers ...*object) []any {
	used := runnerCommands(cfg)
	var own []string
	for _, layer := range layers {
		own = append(own, runnerCommands(reachableOnly(layer, reach))...)
	}
	approved := []any{}
	for _, text := range slices.Compact(sortedCopy(own)) {
		if slices.Contains(used, text) || strings.ContainsAny(text, "|&;<>()`$\n") {
			approved = append(approved, text)
		}
	}
	return approved
}

// operatorReach is the part of effective, the profiles a dispatch can reach,
// that the operator's own layers select: the selected profile, the roles' and
// the fallbacks, as user and userProject name them. A profile only a
// repository selects is used, but its command is not the operator's: a stage
// that writes one into the user-level file cannot have a repository pick it up
// with a shell later on.
func (l *loader) operatorReach(effective, user, userProject *object) *object {
	own := mapping(deepMerge(user, userProject).at("agents"))
	if own == nil || effective.size() == 0 {
		return newObject()
	}
	return l.connections(own, effective)
}

// reachableOnly is layer without the profiles that reach does not name.
func reachableOnly(layer, reach *object) *object {
	agents := mapping(layer.at("agents"))
	profiles := mapping(agents.at("profiles"))
	if profiles.size() == 0 {
		return layer
	}
	kept := newObject()
	for _, name := range profiles.names() {
		if reach.has(name) {
			kept.set(name, profiles.vals[name])
		}
	}
	agents = agents.clone()
	agents.set("profiles", kept)
	out := layer.clone()
	out.set("agents", agents)
	return out
}

// connections are the profiles a dispatch could reach: the selected one, every
// role's, and every fallback's, followed until nothing new turns up.
func (l *loader) connections(agents, profiles *object) *object {
	used := newObject()
	var pending []any
	if name := strip(l.env["TALOS_PROFILE"]); name != "" {
		pending = append(pending, name)
	} else {
		pending = append(pending, agents.at("profile"))
	}
	add := func(owner *object) {
		roles := mapping(owner.at("roles"))
		for _, ref := range roleRefs(roles) {
			pending = append(pending, ref.profile)
		}
		fallbacks := func(v any) {
			list, _ := mapping(v).at("fallback").([]any)
			pending = append(pending, list...)
		}
		fallbacks(owner)
		for _, role := range roles.names() {
			fallbacks(roles.vals[role])
		}
	}
	add(agents)
	for len(pending) > 0 {
		name, _ := pending[len(pending)-1].(string)
		pending = pending[:len(pending)-1]
		name = strip(name)
		if v, ok := profiles.get(name); ok && !used.has(name) {
			used.set(name, v)
			add(mapping(v))
		}
	}
	return used
}

// ── Sealed runs ─────────────────────────────────────────────────────────────

// maxPolicy is the longest policy a child environment may carry.
const maxPolicy = 65536

// RunPolicy is the immutable snapshot of one run: Policy is the canonical JSON
// text of the pinned settings and Seal its digest. The policy never holds a
// command, a hook or any other opaque value; those only enter its digest.
type RunPolicy struct {
	Policy string
	Seal   string
}

// Env returns the two assignments that put a process inside the run. Load then
// answers from the snapshot and refuses anything that changed under it.
func (p RunPolicy) Env() []string {
	return []string{"TALOS_RUN_POLICY=" + p.Policy, "TALOS_RUN_SEAL=" + p.Seal}
}

type runState struct {
	creating bool
	pin      *object
	blob     string
	slug     string

	source   string // the project layer the run is bound to
	identity any    // what that file was when it was read
	resumed  []any  // the identity an ended run was pinned for (ResumeRun)
}

func (l *loader) reject(reason string) {
	if reason == "" {
		reason = "run-policy-unreadable"
	}
	l.fail(ExitUnreadable, reason, "reason=%s -- restart the run", reason)
}

// sealed reports an environment that belongs to a run, complete or not.
func (l *loader) sealed() bool {
	for _, name := range []string{"TALOS_RUN_POLICY", "TALOS_RUN_SEAL", "TALOS_RUN_BASE_BLOB",
		"TALOS_RUN_PROJECT", "TALOS_RUN_DRAFT"} {
		if l.isSet(name) {
			return true
		}
	}
	return l.env["TALOS_RUN_STARTED"] != "" && l.env["TALOS_RUN_PID"] != ""
}

// requireSeal refuses a run environment that lost its policy or its seal: the
// defaults must never stand in for them.
func (l *loader) requireSeal() bool {
	if !l.sealed() {
		return false
	}
	if l.env["TALOS_RUN_POLICY"] == "" || l.env["TALOS_RUN_SEAL"] == "" {
		l.reject("")
	}
	return true
}

// enterRun puts the loader inside the sealed run its environment describes.
func (l *loader) enterRun() {
	run := &runState{blob: l.env["TALOS_RUN_BASE_BLOB"]}
	l.run = run
	v, err := parseJSON([]byte(l.env["TALOS_RUN_POLICY"]), true)
	run.pin = mapping(v)
	if err != nil || run.pin.size() == 0 || l.digest(run.pin) != l.env["TALOS_RUN_SEAL"] {
		l.reject("")
	}
	pinned, _ := run.pin.at("harness").([]any)
	if len(pinned) != 2 {
		l.reject("")
	}
	if l.harnessOrigin != "env" && pinned[1] != "env" {
		name, nameOK := pinned[0].(string)
		origin, originOK := pinned[1].(string)
		if !nameOK || !originOK {
			l.reject("")
		}
		l.harness, l.harnessOrigin = name, origin
	}
	if v, ok := run.pin.get("decisions"); ok && v != l.digest(l.decisions()) {
		l.reject("")
	}
}

// digest hashes the canonical JSON of v, the form both the seal and the live
// bindings use.
func (l *loader) digest(v any) string {
	text, err := encodeJSON(v, jsonPolicy)
	if err != nil {
		l.reject("")
	}
	return sha256Hex(text)
}

// envValue is a variable's value, or nil (JSON null) when it is not set.
func (l *loader) envValue(name string) any {
	if v, ok := l.env[name]; ok {
		return v
	}
	return nil
}

func (l *loader) decisions() []any {
	return []any{l.envValue("TALOS_RUN_DRAFT"), l.envValue("TALOS_RUN_QUEUE_CI"),
		l.envValue("TALOS_RUN_QUEUE_CI_NOTE"), l.envValue("TALOS_RUN_MODELS")}
}

func (l *loader) pinString(key string) string {
	s, ok := l.run.pin.at(key).(string)
	if !ok {
		l.reject("")
	}
	return s
}

func (l *loader) pinBool(key string) bool {
	b, ok := l.run.pin.at(key).(bool)
	if !ok {
		l.reject("")
	}
	return b
}

func (l *loader) pinSettings() *object {
	m := mapping(l.run.pin.at("settings"))
	if m == nil {
		l.reject("")
	}
	return m
}

func unsigned(n uint64) any {
	v, _ := parseJSON(strconv.AppendUint(nil, n, 10), false)
	return v
}

func sameFile(a, b string) bool {
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}

var objectID = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
})

// beginRun binds the load to the run: the live process, this checkout, the two
// files, the registry entry and the variables that choose settings. A new run
// records the binding, a later read must match it.
func (l *loader) beginRun(project, user string) string {
	run := l.run
	run.source = project
	if run.blob != "" && (!objectID().MatchString(run.blob) || project != "git:"+run.blob) {
		l.reject("")
	}
	id := []any{}
	for _, name := range []string{"TALOS_RUN_PID", "TALOS_RUN_STARTED", "PIPELINE_RUN_ID"} {
		if l.env[name] == "" {
			l.reject("")
		}
		id = append(id, l.env[name])
	}
	pid, err := strconv.Atoi(l.env["TALOS_RUN_PID"])
	if err != nil || pid <= 0 || !allBytes(l.env["TALOS_RUN_PID"], isDigit) || syscall.Kill(pid, 0) != nil {
		l.reject("")
	}
	root := l.gitText("rev-parse", "--show-toplevel")
	common := l.gitText("rev-parse", "--git-common-dir")
	if root == "" || common == "" {
		l.reject("project-binding-unverified")
	}
	root, common = realpath(l.abs(root)), realpath(l.abs(common))

	here := l.digest(root)
	lane, checkout := here, here
	if !run.creating {
		lane = l.pinString("lane")
		checkout = lane
		if run.pin.has("checkout") {
			checkout = l.pinString("checkout")
		}
	}
	if here != checkout && (root != l.env["TALOS_RUN_STAGE"] || exists(root+"/.talos-lane-home")) {
		l.reject("project-binding-lost")
	}
	if run.blob == "" {
		bound := l.env["TALOS_RUN_PROJECT"]
		if !l.isSet("TALOS_RUN_PROJECT") || (project != "") != (bound != "" && exists(l.abs(bound))) {
			l.reject("")
		}
	}
	dir := l.userDir()
	if dir == "" {
		l.reject("")
	}
	home := realpath(l.abs(dir))
	personal := home + "/" + configFile
	if (user != "") != exists(personal) || user != "" && realpath(l.abs(user)) != realpath(personal) {
		l.reject("")
	}
	if project != "" && run.blob == "" && user != "" && sameFile(l.abs(project), l.abs(user)) {
		l.reject("")
	}
	// The slug is never guessed from a remote address or a same-named clone. A
	// checkout registered for the first time during the run gains no layer.
	run.slug = l.checkoutSlug(personal, root, common)
	if secretLabel(run.slug) != "" || secretLabel(l.harness) != "" ||
		l.env["TALOS_HARNESS"] != "" && l.harnessOrigin != "env" {
		l.reject("")
	}
	if !run.creating && !l.pinBool("slug") {
		run.slug = ""
	}
	info, err := os.Stat(common)
	if err != nil {
		l.reject("")
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		l.reject("")
	}
	choices := []any{}
	for _, r := range schema().rows {
		if r.env != "" {
			choices = append(choices, l.envValue(r.env))
		}
	}
	harness := []any{l.harness, l.harnessOrigin}
	authority := l.digest([]any{id, lane, common, unsigned(uint64(st.Ino)), home, run.slug,
		l.envValue("PIPELINE_CONFIG"), l.envValue("TALOS_RUN_PROJECT"), run.blob, harness,
		"\n" + DefaultsTSV, l.gitText("remote", "get-url", "origin"), choices})
	if run.creating {
		run.pin.set("lane", lane)
		run.pin.set("slug", run.slug != "")
		run.pin.set("user", user != "")
		run.pin.set("authority", authority)
		run.pin.set("harness", harness)
	} else if run.resumed != nil {
		// The same place as the ended run, which only the process differs from.
		before := l.digest([]any{run.resumed, lane, common, unsigned(uint64(st.Ino)), home, run.slug,
			l.envValue("PIPELINE_CONFIG"), l.envValue("TALOS_RUN_PROJECT"), run.blob, harness,
			"\n" + DefaultsTSV, l.gitText("remote", "get-url", "origin"), choices})
		if l.pinString("authority") != before || l.pinBool("user") != (user != "") {
			l.reject("run-resume-elsewhere")
		}
		run.pin.set("authority", authority)
	} else if l.pinString("authority") != authority || l.pinBool("user") != (user != "") {
		l.reject("project-binding-lost")
	}
	if run.pin.has("tracked") {
		run.source = l.env["TALOS_RUN_PROJECT"]
	}
	return run.source
}

// gitBytes is the exact output of a git command that must succeed.
func (l *loader) gitBytes(args ...string) []byte {
	r := l.git(append([]string{"--no-replace-objects"}, args...)...)
	if !r.ok() {
		l.reject("")
	}
	return r.out
}

// parseSealed reads the project layer of a run, from the pinned blob or from the
// bound file.
func (l *loader) parseSealed(path string) any {
	run := l.run
	var raw []byte
	if run.blob != "" {
		raw = l.gitBytes("cat-file", "blob", run.blob)
		run.identity = []any{run.blob, sha256Hex(string(raw))}
	} else {
		var identity any
		full := l.abs(path)
		present := !run.pin.has("tracked") || exists(full)
		if present {
			data, st, err := readOwned(full)
			if err != nil {
				l.reject("")
			}
			raw = data
			identity = l.digest([]any{
				[]any{realpath(full), unsigned(uint64(st.Dev)), unsigned(uint64(st.Ino))},
				sha256Hex(string(raw)),
			})
		}
		raw, run.identity = l.trackedCopy(full, raw, present, identity)
	}
	v, err := parseJSON(raw, true)
	if err != nil || mapping(v) == nil {
		l.reject("")
	}
	return v
}

// trackedCopy keeps a run on the project layer it started with when a checkout
// moves HEAD to another commit. Only a clean tracked original has a Git object
// to go back to; an edited file is refused.
func (l *loader) trackedCopy(path string, raw []byte, present bool, identity any) ([]byte, any) {
	run := l.run
	dir := filepath.Dir(path)
	info, err := os.Lstat(path)
	link := err == nil && info.Mode()&os.ModeSymlink != 0
	tracked := []any{nil, nil, nil}
	if run.creating {
		if filepath.Base(path) != configFile || link || l.digest(realpath(dir)) != l.pinString("lane") {
			return raw, identity
		}
	} else {
		if !run.pin.has("tracked") {
			return raw, identity
		}
		list, _ := run.pin.at("tracked").([]any)
		if len(list) != 3 {
			l.reject("")
		}
		if tracked = list; identity == tracked[2] {
			return raw, identity
		}
	}
	head := l.gitText("-C", dir, "--no-replace-objects", "rev-parse", "--verify", "HEAD")
	if run.creating && head == "" {
		return raw, identity
	}
	if head == "" || head == tracked[0] || link {
		l.reject("")
	}
	row := string(l.gitBytes("-C", dir, "ls-tree", head, "--", configFile))
	oid := ""
	if strings.HasPrefix(row, "100644 blob ") || strings.HasPrefix(row, "100755 blob ") {
		oid = strings.Fields(row)[2]
	}
	if run.creating {
		if oid != "" && string(raw) == string(l.gitBytes("cat-file", "blob", oid)) {
			run.pin.set("tracked", []any{head, oid, identity})
		}
		return raw, identity
	}
	switch {
	case row == "" && present:
		l.reject("")
	case row != "" && (oid == "" || !present || string(raw) != string(l.gitBytes("cat-file", "blob", oid))):
		l.reject("")
	}
	original, ok := tracked[1].(string)
	if !ok || !objectID().MatchString(original) {
		l.reject("")
	}
	return l.gitBytes("cat-file", "blob", original), tracked[2]
}

// checkSealedUser refuses per-project settings a run cannot bind to a checkout.
func (l *loader) checkSealedUser(user *object) {
	v, ok := user.get("projects")
	if !ok {
		return
	}
	projects := mapping(v)
	if projects == nil || projects.size() > 0 && l.run.slug == "" {
		l.reject("project-binding-unverified")
	}
	if body, ok := projects.get(l.run.slug); ok && mapping(body) == nil {
		l.reject("")
	}
}

// Only typed switches, counts, connection names and named policy lists may enter
// the pin. A new or opaque key goes to the digest, however harmless its name.
var (
	pinnedNames = []string{
		"agents.model", "agents.restamp_model", "agents.profile", "issues.assignee",
		"agents.roles.*.profile", "agents.roles.*.model", "agents.roles.*.restamp_model",
		"merge.queue_branch_prefix", "issues.findings_label",
	}
	pinnedLists = []string{
		"agents.fallback", "agents.roles.*.fallback", "merge.queue_solo_labels",
		"merge.queue_solo_paths", "docs.paths", "notifications.events",
		"merge.forbidden_files", "merge.forbidden_files_allow",
	}
)

func pinnedType(key string) string {
	if r := schema().exact[key]; r != nil && r.scope == "any" {
		switch r.typ {
		case "bool", "enum", "int", "float":
			return r.typ
		}
	}
	return ""
}

// splitPolicy separates the settings a run pins from the live rest.
func (l *loader) splitPolicy(o *object, prefix string) (saved, live *object) {
	saved, live = newObject(), newObject()
	for _, name := range o.names() {
		if isNote(name) {
			continue
		}
		if name == "" || strings.Contains(name, ".") || !printable(name) || secretLabel(name) != "" {
			l.reject("")
		}
		v := o.vals[name]
		key := name
		if prefix != "" {
			key = prefix + "." + name
		}
		switch prefix {
		case "agents.profiles":
			key = "agents"
		case "agents.roles":
			if !allBytes(name, func(c byte) bool { return isNameByte(c) && c != '.' }) {
				l.reject("")
			}
			key = "agents.roles.*"
		}
		typ := pinnedType(key)
		named, listed := slices.Contains(pinnedNames, key), slices.Contains(pinnedLists, key)
		m := mapping(v)
		switch {
		case key == "hooks":
			live.set(name, v)
		case m != nil:
			if typ != "" || named || listed {
				l.reject("")
			}
			s, rest := l.splitPolicy(m, key)
			if s.size() > 0 || prefix == "agents.profiles" || prefix == "agents.roles" {
				saved.set(name, s)
			}
			if rest.size() > 0 {
				live.set(name, rest)
			}
		case listed:
			list, ok := v.([]any)
			if !ok || len(stringsIn(list)) != len(list) || slices.ContainsFunc(stringsIn(list), func(s string) bool {
				return !printable(s) || strings.HasPrefix(s, "env:")
			}) {
				l.reject("")
			}
			saved.set(name, v)
		case named || typ != "" || key == "agents.max_parallel" || key == "merge.forbidden_files_replace":
			if !pinnable(v) {
				l.reject("")
			}
			if typ == "bool" || key == "merge.forbidden_files_replace" {
				if s := strings.ToLower(pyStr(v)); s != "true" && s != "false" {
					l.reject("")
				}
			}
			saved.set(name, v)
		case key == "agents.roles.*" && v == nil:
			saved.set(name, nil)
		default:
			live.set(name, v)
		}
	}
	return saved, live
}

// pinnable reports a scalar that may be written into the policy.
func pinnable(v any) bool {
	switch x := v.(type) {
	case string:
		return !strings.HasPrefix(x, "env:") && allBytes(x, func(c byte) bool {
			return isNameByte(c) || strings.IndexByte("/:@+ ", c) >= 0
		})
	case []any, *object:
		return false
	}
	return true
}

// mergeRun checks the file layers of a run and replaces their switches with the
// pinned ones. A changed command, hook or other live value ends the run.
func (l *loader) mergeRun(merged, user *object) *object {
	run := l.run
	if len(l.loadErrors) > 0 || l.vcsDropped {
		l.reject("")
	}
	section := func(o *object, key string) *object {
		v, ok := o.get(key)
		if !ok {
			return newObject()
		}
		m := mapping(v)
		if m == nil {
			l.reject("")
		}
		return m
	}
	agents := section(merged, "agents")
	profiles := section(agents, "profiles")
	markers := section(merged, "markers")
	if v, ok := markers.get("verify_authors"); ok {
		if _, isBool := v.(bool); !isBool {
			l.reject("")
		}
	}
	stringList := func(o *object, key string, valid func(string) bool) {
		v, ok := o.get(key)
		if !ok {
			return
		}
		list, isList := v.([]any)
		names := stringsIn(list)
		if !isList || len(names) != len(list) ||
			slices.ContainsFunc(names, func(s string) bool { return !valid(s) }) {
			l.reject("")
		}
	}
	stringList(markers, "trusted_authors", func(s string) bool { return strip(s) != "" })
	for _, key := range []string{"roles", "limits", "vcs"} {
		section(merged, key)
	}
	stringList(section(merged, "merge"), "required_checks", func(s string) bool { return strip(s) != "" && printable(s) })
	if v, ok := section(merged, "pr").get("ready_gate"); ok && v != "off" && v != "qa-local" {
		l.reject("")
	}
	if merged.has("sources") || merged.has("profile") {
		l.reject("")
	}

	// A new run keeps every profile it could reach. A later read keeps exactly
	// those: a profile created since then is unrelated, a missing one is revoked.
	var keep *object
	if run.creating {
		keep = l.connections(agents, profiles)
	} else {
		keep = mapping(mapping(l.pinSettings().at("agents")).at("profiles"))
		for _, name := range keep.names() {
			if !profiles.has(name) {
				l.reject("run-profile-revoked")
			}
		}
	}
	if profiles.size() > 0 {
		kept := newObject()
		for _, name := range keep.names() {
			kept.set(name, profiles.vals[name])
		}
		merged = withEntry(merged, "agents", "profiles", kept)
	}
	// The operator's selection is pinned with the rest: editing it changes a
	// later run, never this one.
	effective := mapping(mapping(merged.at("agents")).at("profiles"))
	if run.creating {
		l.opReach = l.operatorReach(effective, user, l.userProject)
		names := []any{}
		for _, name := range l.opReach.names() {
			names = append(names, name)
		}
		run.pin.set("operator_profiles", names)
	} else {
		list, ok := run.pin.at("operator_profiles").([]any)
		if !ok {
			l.reject("")
		}
		l.opReach = newObject()
		for _, v := range list {
			name, _ := v.(string)
			if !effective.has(name) {
				l.reject("run-profile-revoked")
			}
			l.opReach.set(name, effective.vals[name])
		}
	}
	saved, live := l.splitPolicy(merged, "")
	bound := []any{run.identity, live}
	// Whose command it is decides how it runs, so a stage that copies one from
	// the repository into the user-level file has changed the run's policy.
	if approved := operatorCommands(merged, l.opReach, user, l.userProject); len(approved) > 0 {
		bound = append(bound, approved)
	}
	binding := l.digest(bound)
	if run.creating {
		run.pin.set("settings", saved)
		run.pin.set("binding", binding)
	} else if l.pinString("binding") != binding {
		l.reject("run-policy-input-changed")
	}
	return deepMerge(live, l.pinSettings())
}

// pinAvailability pins which profiles were usable when the run started, and the
// base branch it resolved.
func (l *loader) pinAvailability(merged *object) *object {
	available := newObject()
	for _, name := range l.profile.names {
		if st, ok := l.profile.states[name]; ok {
			available.set(name, st.reason == "")
		}
	}
	if l.run.creating {
		l.run.pin.set("available", available)
		return merged
	}
	if l.digest(available) != l.digest(l.run.pin.at("available")) {
		l.reject("run-profile-unavailable")
	}
	out := merged.clone()
	out.set("base_branch", l.pinString("base"))
	return out
}

// saveView is the little a rescue needs after the project file was edited: the
// save target and the original file-denial rules, without reading the edit.
func (l *loader) saveView(project, user string) *object {
	l.beginRun(project, user)
	deny := mapping(l.pinSettings().at("merge"))
	kept := newObject()
	for _, k := range deny.names() {
		switch k {
		case "forbidden_files", "forbidden_files_allow", "forbidden_files_replace":
			kept.set(k, deny.vals[k])
		}
	}
	out := newObject()
	out.set("base_branch", l.pinString("base"))
	out.set("merge", kept)
	return out
}

func (l *loader) emitPolicy() RunPolicy {
	text, err := encodeJSON(l.run.pin, jsonPolicy)
	// The whole text is checked again: a name or an environment choice in it did
	// not pass the loader's own scan.
	if err != nil || secretLabel(text) != "" {
		l.reject("")
	}
	if len(text) > maxPolicy {
		l.reject("run-policy-too-large")
	}
	return RunPolicy{Policy: text, Seal: sha256Hex(text)}
}

// PinRun starts a run: it resolves the whole configuration, refuses anything the
// ordinary load would only warn about, and returns the snapshot. env must carry
// TALOS_RUN_PID, TALOS_RUN_STARTED and PIPELINE_RUN_ID, and either
// TALOS_RUN_PROJECT or TALOS_RUN_BASE_BLOB. base is the resolved base branch; a
// config that names another one is an Error with ExitCode ExitBaseMismatch.
func PinRun(ctx context.Context, dir string, env []string, base string) (policy RunPolicy, err error) {
	defer catch(&err)
	l, err := newLoader(ctx, dir, env)
	if err != nil {
		return RunPolicy{}, err
	}
	if l.isSet("TALOS_RUN_POLICY") || l.isSet("TALOS_RUN_SEAL") {
		l.reject("")
	}
	l.gate()
	l.run = &runState{creating: true, pin: newObject(), blob: l.env["TALOS_RUN_BASE_BLOB"]}
	cfg := l.build(false)
	configured := cfg.merged.at("base_branch")
	if !truthy(configured) && l.run.blob != "" {
		configured = "main"
		if remote := l.gitText("symbolic-ref", "-q", "refs/remotes/origin/HEAD"); remote != "" {
			configured = strings.TrimPrefix(remote, "refs/remotes/origin/")
		}
	}
	if base == "" || truthy(configured) && configured != base {
		l.baseMismatch(base)
	}
	if !allBytes(base, func(c byte) bool { return isNameByte(c) || c == '/' || c == '+' }) || secretLabel(base) != "" {
		l.reject("")
	}
	l.run.pin.set("active", l.profile.active)
	l.run.pin.set("base", base)
	return l.emitPolicy(), nil
}

func (l *loader) baseMismatch(base string) {
	l.fail(ExitBaseMismatch, "config-base-mismatch", "reason=config-base-mismatch base=%s", safePath(base))
}

// SealRun closes the snapshot over the decisions the driver took after PinRun:
// TALOS_RUN_DRAFT, TALOS_RUN_QUEUE_CI, TALOS_RUN_QUEUE_CI_NOTE and
// TALOS_RUN_MODELS, read from env beside the pinned policy.
func SealRun(ctx context.Context, dir string, env []string, base string) (policy RunPolicy, err error) {
	defer catch(&err)
	l, err := newLoader(ctx, dir, env)
	if err != nil {
		return RunPolicy{}, err
	}
	l.mustEnter()
	l.build(false)
	if base == "" {
		l.baseMismatch(base)
	}
	draft, queue := l.env["TALOS_RUN_DRAFT"], l.env["TALOS_RUN_QUEUE_CI"]
	if l.run.pin.has("decisions") || draft != "true" && draft != "false" || queue != "pr" && queue != "candidate" {
		l.reject("")
	}
	if models := strings.TrimSuffix(l.env["TALOS_RUN_MODELS"], "\n"); models != "" {
		for _, row := range strings.Split(models, "\n") {
			f := strings.Fields(row)
			if len(f) != 2 || secretLabel(f[1]) != "" || strings.HasPrefix(f[1], "env:") {
				l.reject("")
			}
		}
	}
	l.run.pin.set("decisions", l.digest(l.decisions()))
	return l.emitPolicy(), nil
}

// ResumeRun goes on with an ended run in this process (#1712). prior is its
// sealed policy and priorID the process it was pinned for: TALOS_RUN_PID,
// TALOS_RUN_STARTED and PIPELINE_RUN_ID. env carries this process's identity and
// the run's own decisions and project binding, as they were recorded. Every check
// of a read inside the run applies, against the earlier process: the same lane,
// checkout, home, origin and harness, the same live commands and project input,
// the same operator profiles. Only then is the authority rebound to this process;
// the pinned settings are kept, whatever the files say now.
func ResumeRun(ctx context.Context, dir string, env []string, prior RunPolicy, priorID [3]string) (policy RunPolicy, err error) {
	defer catch(&err)
	for _, kv := range env {
		if strings.HasPrefix(kv, "TALOS_RUN_POLICY=") || strings.HasPrefix(kv, "TALOS_RUN_SEAL=") {
			return RunPolicy{}, &Error{ExitCode: ExitUnreadable, Reason: "run-policy-unreadable"}
		}
	}
	if prior.Policy == "" || len(prior.Policy) > maxPolicy || sha256Hex(prior.Policy) != prior.Seal {
		return RunPolicy{}, &Error{ExitCode: ExitUnreadable, Reason: "run-resume-unusable"}
	}
	l, err := newLoader(ctx, dir, append(slices.Clone(env), prior.Env()...))
	if err != nil {
		return RunPolicy{}, err
	}
	l.mustEnter()
	if !l.run.pin.has("decisions") || l.run.pin.has("checkout") {
		l.reject("run-resume-unusable")
	}
	pid, err := strconv.Atoi(priorID[0])
	if err != nil || pid <= 0 || !allBytes(priorID[0], isDigit) || priorID[1] == "" || priorID[2] == "" ||
		priorID[0] == l.env["TALOS_RUN_PID"] && priorID[1] == l.env["TALOS_RUN_STARTED"] {
		l.reject("run-resume-unusable")
	}
	l.run.resumed = []any{priorID[0], priorID[1], priorID[2]}
	l.build(false)
	return l.emitPolicy(), nil
}

// mustEnter enters the run of a call that makes no sense outside one.
func (l *loader) mustEnter() {
	if !l.requireSeal() {
		l.reject("")
	}
	l.gate()
	l.enterRun()
}

// CheckRun verifies that a sealed run still resolves what it started with.
func CheckRun(ctx context.Context, dir string, env []string) (err error) {
	defer catch(&err)
	_, err = checkRun(ctx, dir, env)
	return err
}

func checkRun(ctx context.Context, dir string, env []string) (*loader, error) {
	l, err := newLoader(ctx, dir, env)
	if err != nil {
		return nil, err
	}
	l.mustEnter()
	if !l.run.pin.has("decisions") {
		l.reject("")
	}
	ls := l.loadLayers(l.projectPath(), l.userPath())
	l.resolve(&ls)
	return l, nil
}

// MoveRun checks the run and rebinds its active checkout to destination, which
// must be a worktree of the same repository. The lane it started in stays part
// of its authority.
func MoveRun(ctx context.Context, dir string, env []string, destination string) (policy RunPolicy, err error) {
	defer catch(&err)
	l, err := checkRun(ctx, dir, env)
	if err != nil {
		return RunPolicy{}, err
	}
	to := l.abs(destination)
	target := l.gitText("-C", to, "rev-parse", "--show-toplevel")
	common := l.gitText("-C", to, "rev-parse", "--git-common-dir")
	own := l.gitText("rev-parse", "--git-common-dir")
	if common != "" && !strings.HasPrefix(common, "/") {
		common = to + "/" + common
	}
	if target == "" || common == "" || own == "" || !sameFile(common, l.abs(own)) {
		l.reject("project-binding-lost")
	}
	l.run.pin.set("checkout", l.digest(realpath(l.abs(target))))
	return l.emitPolicy(), nil
}

// LoadForSave loads only the pinned base branch and file-denial rules, for a
// rescue commit after the project config itself was edited. Outside a run it is
// Load.
func LoadForSave(ctx context.Context, dir string, env []string) (*Config, error) {
	return load(ctx, dir, env, true)
}

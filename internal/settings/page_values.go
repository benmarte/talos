package settings

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/edge"
	"github.com/benmarte/talos/internal/runner"
)

// The defaults table keeps the form's order, type names (including enum and
// path), literal default hints, environment names and scope in one place.
var pageRows, pageIndex = func() ([]Key, map[string]Key) {
	var rows []Key
	index := make(map[string]Key)
	for line := range strings.Lines(config.DefaultsTSV) {
		f := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		row := Key{Key: f[0], Type: f[1], Default: f[2], Derived: f[3] == "derived", Env: f[4], Scope: f[5], parts: strings.Split(f[0], ".")}
		rows = append(rows, row)
		index[row.Key] = row
	}
	return rows, index
}()

func pageRow(key string) Key {
	if r, ok := pageIndex[key]; ok {
		return r
	}
	parts := strings.Split(key, ".")
	if len(parts) > 1 {
		if r, ok := pageIndex[key[:strings.LastIndexByte(key, '.')]+".*"]; ok {
			return r
		}
		if len(parts) == 4 && parts[0] == "agents" && parts[1] == "roles" {
			if r, ok := pageIndex["agents.roles.*."+parts[3]]; ok {
				return r
			}
		}
	}
	return Key{Key: key, Type: "str", Default: "", Scope: "any", Env: "-", parts: parts}
}

func defaultText(key string) string {
	// v0.29.0 took any free port without this key, and says "unset". The table's
	// own default stays empty, as talos config show prints it.
	if key == "dashboard.port" {
		return strconv.Itoa(edge.EditorPort)
	}
	row := pageRow(key)
	if text, _ := row.Default.(string); text != "" {
		return strings.ReplaceAll(text, `\n`, ", ")
	}
	if strings.HasSuffix(key, "model") {
		return "session default"
	}
	if row.Derived {
		return "derived"
	}
	return "unset"
}

func complexList(items []any) bool {
	for _, item := range items {
		switch item.(type) {
		case []any, *object:
			return true
		}
	}
	return false
}

func listText(items []any, sep string) string {
	var b strings.Builder
	for i, v := range items {
		if i > 0 {
			b.WriteString(sep)
		}
		b.WriteString(display(v))
	}
	return b.String()
}

func display(value any) string {
	switch v := value.(type) {
	case string:
		return cmp.Or(v, "(empty)")
	case nil:
		return "None"
	case []any:
		if !complexList(v) {
			return cmp.Or(listText(v, ", "), "(empty)")
		}
	}
	return dumps(value)
}

type setting struct{ text, layer string }
type foundValue struct {
	value      any
	layer, key string
}

// show is precisely the loader's answer; keys is its sorted non-default
// subset. A hint excludes a single target, not every layer of a setting.
type values struct {
	page                        *page
	show                        map[string]setting
	keys                        []string
	active, omitKey, omitTarget string
}

var referenceNote = regexp.MustCompile(` \((?:set|unset|denied)\)$`)

func (v *values) readShow(cfg *config.Config, prefix string) {
	var out strings.Builder
	if prefix == "" {
		_ = cfg.ShowWithProfiles(&out, false)
	} else {
		_ = cfg.Show(&out, prefix, false)
	}
	v.show = make(map[string]setting)
	for line := range strings.Lines(out.String()) {
		key, rest, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		text, layer, _ := strings.Cut(rest, "\t")
		// --show annotates env references. The page shows one as the file
		// holds it, and never prints a resolved secret or URL userinfo.
		text = referenceNote.ReplaceAllString(text, "")
		if strings.HasSuffix(key, ".base_url") {
			text = displayURL(text)
		}
		ref, _, _ := strings.Cut(text, " ")
		if layer != "default" && !IsReference(ref) && v.page.store.schema.hidden(strings.Split(key, "."), text) {
			text = Masked
		}
		v.show[key] = setting{text, layer}
		if layer != "default" {
			v.keys = append(v.keys, key)
		}
	}
	slices.Sort(v.keys)
}

// The resolved list shows an endpoint URL, unlike the editor's host-only
// fact. A slash in a password is ambiguous: withhold the entire remainder.
func displayURL(text string) string {
	scheme, rest, ok := strings.Cut(text, "://")
	if !ok {
		return text
	}
	authority, tail := rest, ""
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		authority, tail = rest[:end], rest[end:]
	}
	if strings.Contains(tail, "@") {
		return scheme + "://[withheld]"
	}
	return scheme + "://" + authority[strings.LastIndexByte(authority, '@')+1:] + tail
}

func (p *page) fileData(file string) *object {
	if file == "project" {
		return p.repo
	}
	return p.global
}

func (p *page) layerValue(layer, key string) any {
	row := pageRow(key)
	if layer == "env" {
		if row.Env != "-" && p.env[row.Env] != "" {
			return p.store.schema.mask(row.parts, p.env[row.Env])
		}
		return nil
	}
	kind, profile, _ := strings.Cut(layer, ":")
	data := p.global
	if kind == "project" || kind == "project-profile" {
		if row.Scope == "user" {
			return nil
		}
		data = p.repo
	} else if row.Scope == "repo" {
		return nil
	}
	parts := strings.Split(key, ".")
	if profile != "" {
		if !profileKey(parts) {
			return nil
		}
		parts = append([]string{"agents", "profiles", profile}, parts[1:]...)
	}
	return fieldValue(data, parts)
}

func fieldValue(data *object, parts []string) any {
	value := dig(data, parts)
	if len(parts) == 1 && parts[0] == "verify" {
		if o, ok := value.(*object); ok {
			return o.get("commands")
		}
	}
	return value
}

func profileKey(parts []string) bool {
	return len(parts) > 1 && parts[0] == "agents" && parts[1] != "profile" && parts[1] != "profiles"
}

// Annotate a file origin with the profile responsible for it. This does not
// change the winning value or its layer, both decided by the loader.
func (v *values) origin(key, layer string) string {
	if layer == "repo" {
		layer = "project"
	}
	if v.active == "" || !strings.HasPrefix(key, "agents.") {
		return layer
	}
	parts := strings.Split(key, ".")
	if !profileKey(parts) {
		return layer
	}
	var data *object
	var kind string
	switch layer {
	case "global":
		data, kind = v.page.global, "profile:"
	case "project":
		data, kind = v.page.repo, "project-profile:"
	case "user-project":
		data, kind = v.page.mine, "user-project-profile:"
	default:
		return layer
	}
	if dig(digObject(data, "agents", "profiles", v.active), parts[1:]) != nil {
		return kind + v.active
	}
	return layer
}

func (v *values) hit(key string) (string, string) {
	h := v.show[key]
	if h.layer == "" || h.layer == "default" {
		return "", ""
	}
	layer := v.origin(key, h.layer)
	if v.omitTarget == layer && (key == v.omitKey || strings.HasPrefix(key, v.omitKey+".")) {
		return "", ""
	}
	if ref, _, ok := strings.Cut(h.text, " "); ok && IsReference(ref) {
		return ref, layer
	}
	return h.text, layer
}

func (v *values) lookup(key string) foundValue {
	text, layer := v.hit(key)
	if key == "verify" && layer == "" {
		text, layer = v.hit("verify.commands")
	}
	if layer != "" {
		if pageRow(key).Type == "list" && !strings.HasPrefix(text, "{") {
			var items []any
			if text != "" {
				for item := range strings.SplitSeq(text, `\n`) {
					items = append(items, item)
				}
			}
			return foundValue{items, layer, key}
		}
		return foundValue{text, layer, key}
	}
	// Mapping-valued list rows are flattened into leaves by --show.
	prefix := key + "."
	start, _ := slices.BinarySearch(v.keys, prefix)
	var tree *object
	for _, name := range v.keys[start:] {
		if !strings.HasPrefix(name, prefix) {
			break
		}
		value, source := v.hit(name)
		if source == "" {
			continue
		}
		if tree == nil {
			tree, layer = newObject(), source
		}
		node := tree
		parts := strings.Split(name[len(prefix):], ".")
		for _, part := range parts[:len(parts)-1] {
			next := digObject(node, part)
			if next == nil {
				next = newObject()
				node.set(part, next)
			}
			node = next
		}
		node.set(parts[len(parts)-1], value)
	}
	if tree != nil {
		return foundValue{tree, layer, key}
	}
	return foundValue{}
}

func roleChain(role, name string) []string {
	keys := []string{"agents.roles." + role + "." + name, "agents." + name}
	if name == "restamp_model" || name == "restamp_effort" {
		keys = append(keys, "agents."+strings.TrimPrefix(name, "restamp_"))
	}
	return keys
}

func (v *values) find(keys ...string) foundValue {
	last := keys[len(keys)-1]
	if v.show == nil {
		return foundValue{"-", "unavailable", last}
	}
	for _, key := range keys {
		f := v.lookup(key)
		if f.layer == "" {
			continue
		}
		if items, ok := f.value.([]any); len(keys) == 1 || !(f.value == "" || ok && len(items) == 0) {
			return f
		}
	}
	return foundValue{defaultText(last), "default", last}
}

func (v *values) effective(key string) foundValue {
	switch key {
	case "agents.restamp_model":
		return v.find(key, "agents.model")
	case "agents.restamp_effort":
		return v.find(key, "agents.effort")
	case "verify.qa_mode":
		f := v.find(key)
		checks, _ := v.lookup("merge.required_checks").value.([]any)
		if f.layer == "default" && len(checks) > 0 {
			return foundValue{"ci", "derived", key}
		}
		if f.value == "ci" && len(checks) == 0 {
			return foundValue{"local", "derived", key}
		}
		return f
	}
	return v.find(key)
}

func (v values) inherited(file string, keys []string, profile string) foundValue {
	v.omitKey, v.omitTarget = keys[0], file
	if profile != "" {
		v.omitTarget = flag(file == "project", "project-") + "profile:" + profile
	}
	if len(keys) == 1 {
		return v.effective(keys[0])
	}
	return v.find(keys...)
}

func (p *page) source(f foundValue) string {
	kind, profile, _ := strings.Cut(f.layer, ":")
	switch kind {
	case "env":
		return "env " + pageRow(f.key).Env
	case "user-project", "user-project-profile":
		kind = "user file projects." + cmp.Or(p.Slug, "-")
	case "profile":
		kind = "global"
	case "project-profile":
		kind = "project"
	case "derived":
		kind = "derived from merge.required_checks"
	}
	return kind + flag(profile != "", " (profile "+profile+")")
}

func (p *page) brief(f foundValue) string {
	if _, name, ok := strings.Cut(f.layer, ":"); ok {
		return "profile " + name
	}
	switch f.layer {
	case "user-project":
		return "your user file"
	case "project":
		return "this project"
	}
	return p.source(f)
}

func (p *page) chip(f foundValue) string {
	kind, _, _ := strings.Cut(f.layer, ":")
	switch kind {
	case "user-project":
		kind = "project"
	case "project-profile":
		kind = "profile"
	case "project", "profile", "default", "env":
	default:
		kind = "global"
	}
	return `<span class="chip ` + kind + `">inherited · ` + esc(p.brief(f)) + `</span>`
}

func (p *page) sourceLine(f foundValue) string {
	if f.layer == "default" {
		return ""
	}
	kind, _, _ := strings.Cut(f.layer, ":")
	class := "src-inh"
	if kind == "profile" || kind == "project-profile" || kind == "env" || kind == p.file {
		class = "src-set"
	}
	return `<small class="src ` + class + `">` + esc(p.brief(f)) + `</small>`
}

func (p *page) valueSpan(f foundValue) string {
	kind, _, _ := strings.Cut(f.layer, ":")
	class := "inherited"
	if kind == p.file || p.project == nil && kind == "profile" || p.project != nil && kind == "project-profile" {
		class = "set"
	}
	return `<span class="value ` + class + `">` + esc(display(f.value)) + `</span>`
}

type roleAnswer struct{ model, runner, effort string }

func (p *page) resolveRoles() {
	if p.cfg == nil {
		return
	}
	resolved, err := runner.ResolveConfig(p.cfg)
	if err != nil {
		code := 1
		if e, ok := err.(*runner.Error); ok {
			code = e.Code
		}
		p.problems = append(p.problems, fmt.Sprintf("talos agents --resolve-roles failed (exit %d)", code))
		return
	}
	p.resolved = make(map[string]roleAnswer, len(pageRoles))
	for _, role := range pageRoles {
		c, err := resolved.Primary(role, false)
		if err != nil {
			continue
		}
		model := p.store.schema.mask([]string{"agents", "model"}, c.Model).(string)
		p.resolved[role] = roleAnswer{model, string(c.Runner), c.Effort}
	}
}

func (p *page) roleOn(role string) bool {
	key := "roles." + role
	_, exists := pageIndex[key]
	return !exists || strings.EqualFold(display(p.find(key).value), "true")
}

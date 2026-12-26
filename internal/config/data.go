package config

import (
	"errors"
	"math"
	"math/big"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// This file holds the two things every other file reads: the schema table and
// the value model (JSON in, Python-compatible text out).

// ── The schema table ────────────────────────────────────────────────────────

// DefaultsTSV is the config schema table, copied byte for byte from the heredoc
// in scripts/pipeline-defaults.sh at v0.29.0: 219 rows of six tab-separated
// columns (key, type, default, derived, env override, scope). "*" stands for
// one dynamic path segment, and a list default joins its items with the two
// characters \n.
const DefaultsTSV = `base_branch	str		derived	PIPELINE_BASE_BRANCH	repo
repo	str		derived	-	repo
vcs.provider	enum	github	-	-	repo
vcs.source	enum	git	-	-	repo
vcs.tracker	enum		derived	-	repo
vcs.review	enum		derived	-	repo
vcs.ci	enum		derived	-	repo
vcs.repo	str		derived	PIPELINE_REPO	repo
vcs.token_env	str		-	-	any
vcs.token_command	str		-	-	any
vcs.commit_author	str		-	-	any
vcs.azure.org_url	str		-	-	repo
vcs.azure.project	str		-	-	repo
vcs.azure.work_item_type	str	Product Backlog Item	-	-	repo
vcs.azure.area_path	str		-	-	repo
vcs.file.source.path	path	plan.md	-	-	repo
board.enabled	bool	true	-	-	repo
board.stage_label	bool	false	-	-	repo
board.url	str		-	-	repo
board.project_number	int		-	PIPELINE_PROJECT_NUMBER	repo
board.owner	str		derived	PIPELINE_BOARD_OWNER	repo
board.token_command	str		-	-	any
board.status_field	str	Status	-	PIPELINE_STATUS_FIELD	repo
board.iteration_field	str		-	-	repo
board.statuses.*	str		derived	-	repo
board.status_map.*	str		derived	-	repo
board.azure_team	str		-	-	repo
board.azure_board	str		-	-	repo
board.azure_columns.*	str		-	-	repo
board.azure_states.ready	str	New	-	-	repo
board.azure_states.in_progress	str	Committed	-	-	repo
board.azure_states.in_review	str	Committed	-	-	repo
board.azure_states.done	str	Done	-	-	repo
board.azure_states.*	str		derived	-	repo
verify	list		-	-	repo
verify.commands	list		-	-	repo
verify.qa_mode	enum	local	-	-	repo
verify.targeted	bool	true	-	-	any
verify.ci_scope	enum	full	-	-	repo
verify.ci_covers	bool	true	-	-	repo
verify.targeted_commands	list		-	-	repo
verify.dev_tests	list		-	-	repo
verify.e2e	str		-	-	repo
verify.guide	str	VERIFY.md	-	-	repo
review.guide	str	REVIEW.md	-	-	repo
developer.checklist	str		-	-	repo
verify.e2e_artifacts.dir	str		-	-	repo
verify.e2e_artifacts.include	list		-	-	repo
verify.e2e_artifacts.max_files	int	12	-	-	repo
verify.e2e_artifacts.max_mb	int	25	-	-	repo
verify.walk.specs	list		-	-	repo
verify.walk.max_mb	int	50	-	-	repo
verify.walk.require_video	bool	false	-	-	repo
verify.walk.ui_paths	list		-	-	repo
verify.ready	list		-	-	repo
verify.teardown	list		-	-	repo
verify.ci_wait_s	int	900	-	-	any
verify.ci_requeue_stuck	bool	true	-	-	any
verify.timeout_ms	int	600000	-	-	any
tests.e2e_journeys	list		-	-	repo
tests.budget.max_test_to_prod_ratio	float	3	-	-	repo
tests.budget.free_test_lines	float	100	-	-	repo
tests.budget.forbid_ticket_named_files	bool	true	-	-	repo
tests.budget.forbid_ticket_named_funcs	bool		-	-	repo
tests.budget.browser_specs_only_for_journeys	bool		-	-	repo
tests.budget.override_label	str		-	-	repo
merge.auto	bool	true	-	-	any
merge.method	enum	squash	-	-	any
merge.required_checks	list		-	-	repo
merge.forbidden_files	list		derived	-	repo
merge.forbidden_files_replace	bool	false	-	-	repo
merge.forbidden_files_allow	list		-	-	repo
merge.approval_waiver_paths	list		derived	-	repo
merge.union_paths	list		derived	-	repo
merge.generated_paths	list		-	-	repo
merge.generate_command	str		-	-	repo
merge.auto_sync	bool	true	-	-	any
merge.require_current_base	bool	true	-	-	any
merge.queue	enum	off	-	-	any
merge.queue_ci	enum	pr	-	-	any
merge.queue_batch	int	1	-	-	any
merge.queue_parallel	int	1	-	-	any
merge.queue_branch_prefix	str	talos/queue/	-	-	any
merge.queue_timeout_s	int		derived	-	any
merge.queue_timeout_factor	int	2	-	-	any
merge.queue_retry	int	1	-	-	any
merge.queue_lock	enum	local	-	-	any
merge.queue_lock_ttl_s	int	600	-	-	any
merge.queue_solo_labels	list		-	-	any
merge.queue_solo_paths	list		-	-	any
merge.queue_precheck	str		-	-	repo
merge.queue_precheck_timeout_s	int	300	-	-	any
issues.label_filter	str	pipeline:ready	-	PIPELINE_LABEL_FILTER	repo
issues.skip_labels	list	pipeline:blocked\nwontfix	-	-	repo
issues.findings_label	str	talos:findings	-	-	any
issues.max_parallel	int	1	-	-	any
issues.assignee	str	self	-	-	any
issues.claim	bool	true	-	-	any
issues.prefer_current_sprint	bool	false	-	-	any
pipeline.consolidate_roles	bool	false	-	-	repo
pipeline.role_pilot_issue	int		-	-	repo
pipeline.role_pilot_issues	list		-	-	repo
pipeline.risk_areas	list		-	-	repo
pipeline.stages	list		-	-	repo
pipeline.stage_when.*	list		-	-	repo
identity.name	str		-	-	any
execution.isolation	enum	worktree	-	-	any
execution.worktree_warn_threshold	int	10	-	-	any
execution.orchestrator	enum	code	-	-	any
execution.context_budget_tokens	int	150000	-	-	any
roles.validator	bool	true	-	-	any
roles.pm	bool	true	-	-	any
roles.pm_skip_when_spec_present	bool	true	-	-	any
roles.qa	bool	true	-	-	any
roles.reviewer	bool	true	-	-	any
roles.security	bool	true	-	-	any
roles.adversarial	bool	false	-	-	any
roles.docs	bool	true	-	-	any
roles.docs_mode	enum	auto	-	-	any
roles.planner	bool	false	-	-	any
roles.designer	bool	false	-	-	any
roles.fix_on_first_findings	bool	false	-	-	any
roles.independent_risk	bool	false	-	-	repo
roles.required_when.*	list		-	-	repo
design.approval	enum	none	-	-	any
design.approvers	list		-	-	any
qa.unverifiable	enum	note	-	-	repo
qa.browser	enum	off	-	-	repo
docs.paths	list	README.md\ndocs/*\nscripts/pipeline-defaults.sh	-	-	any
comments.enabled	bool	true	-	-	any
comments.header	str	**Agent:** {role} (talos)	-	-	any
comments.templates_dir	path	templates/comments	-	-	any
notifications.slack_channel	str		-	PIPELINE_SLACK_CHANNEL	any
notifications.discord_channel	str		-	PIPELINE_DISCORD_CHANNEL	any
notifications.buzz_channel	str		-	PIPELINE_BUZZ_CHANNEL	any
notifications.buzz_relay	str		-	PIPELINE_BUZZ_RELAY	any
notifications.buzz_timeout_s	int	15	-	-	any
notifications.slack.webhook	secret		-	-	any
notifications.discord.webhook	secret		-	-	any
notifications.teams.webhook	secret		-	-	any
notifications.slack.bot_token	secret		-	-	any
notifications.discord.bot_token	secret		-	-	any
notifications.buzz.bot_key	secret		-	-	any
notifications.templates_dir	path	templates/notifications	-	-	any
notifications.threading	bool	true	-	-	any
notifications.events	list		-	-	any
notifications.cmd	str		-	-	any
notifications.cmd_timeout_s	int	10	-	-	any
agents.runner	enum	claude	-	-	any
agents.subagents	enum	auto	-	-	any
agents.runner_args	str		-	-	any
agents.runner_cmd	str		-	-	any
agents.claude_allowed_tools	list		-	-	any
agents.claude_permission_mode	enum		-	-	any
agents.model	str		-	-	any
agents.model_from	str		-	-	any
agents.model_match	str		-	-	any
agents.model_from_allow	list		-	-	any
agents.restamp_model	str		derived	-	any
agents.effort	enum		-	-	any
agents.restamp_effort	enum		derived	-	any
agents.roles.*.model	str		derived	-	any
agents.roles.*.runner	enum		derived	-	any
agents.roles.*.runner_cmd	str		derived	-	any
agents.roles.*.profile	str		derived	-	any
agents.roles.*.claude_allowed_tools	list		derived	-	any
agents.roles.*.claude_permission_mode	enum		derived	-	any
agents.roles.*.restamp_model	str		derived	-	any
agents.roles.*.effort	enum		derived	-	any
agents.roles.*.restamp_effort	enum		derived	-	any
agents.fallback	list		-	-	any
agents.roles.*.fallback	list		derived	-	any
agents.provider_down_s	int	900	-	-	any
agents.stage_timeout_s	int		-	-	any
agents.roles.*.stage_timeout_s	int		derived	-	any
agents.context_window	int		-	-	any
agents.roles.*.context_window	int		derived	-	any
agents.capture_usage	bool	true	-	-	any
agents.claude_api_credits	bool	false	-	-	any
agents.profile	str		-	TALOS_PROFILE	any
agents.mode	enum		-	-	any
projects.*	map		-	-	any
limits.max_fix_attempts	int	3	-	MAX_FIX_ATTEMPTS	any
limits.max_total_dispatches	int	8	-	-	any
limits.max_conflict_rounds	int	3	-	-	any
limits.same_area_rounds	int	2	-	-	any
limits.max_retries	int	5	-	-	any
limits.tokens_per_issue	int		-	-	any
limits.warn_at	float	0.8	-	-	any
spend.comment	bool	true	-	-	any
pr.draft	bool		derived	-	any
pr.ready_gate	enum	off	-	-	any
ci.parallel_with_qa	bool	true	-	-	any
ci.known_flakes	list		-	-	repo
markers.trusted_authors	list		-	-	repo
markers.verify_authors	bool	true	-	-	repo
hooks.pre_dispatch	str		-	-	any
hooks.post_stage	str		-	-	any
hooks.timeout_s	int	30	-	-	any
observers	list		-	-	repo
events.enabled	bool	true	-	-	any
events.path	path	talos/events.jsonl	-	-	any
map.enabled	bool	true	-	-	any
dashboard.autostart	bool	true	-	-	any
dashboard.port	int		-	-	user
dashboard.remote	map		-	-	user
dashboard.remote.port	int		-	-	user
dashboard.remote.team	str		-	-	user
dashboard.remote.aud	str		-	-	user
dashboard.remote.emails	list		-	-	user
dashboard.remote.certs_url	str		-	-	user
run.lanes_dir	path		-	-	any
run.max_lanes	int	4	-	-	any
run.on_wait	enum	exit	-	-	any
admission.mode	enum	static	-	-	any
admission.provider_slots	list		-	-	any
admission.verify_slots	int	0	-	-	any
retro.propose	bool	false	-	-	repo
retro.every_merges	int		-	-	repo
`

type schemaRow struct {
	key     string
	parts   []string
	typ     string
	def     string
	derived bool
	native  bool   // not in v0.29.0
	env     string // "" when the key has no environment override
	scope   string
}

func (r *schemaRow) wildcard() bool { return strings.Contains(r.key, "*") }

// nativeTSV holds the keys that v0.29.0 does not have, in the same columns. The
// release's table above stays as it is. The settings form is drawn from that
// table, so these two are written in the user file or in its Raw JSON page.
const nativeTSV = `dashboard.remote.issuer	str		-	-	user
dashboard.remote.assertion_header	str		-	-	user
`

type schemaTable struct {
	rows  []*schemaRow
	exact map[string]*schemaRow
}

// schema parses the table on first use, so importing the package does nothing.
var schema = sync.OnceValue(func() *schemaTable {
	t := &schemaTable{exact: map[string]*schemaRow{}}
	for _, line := range strings.Split(DefaultsTSV+nativeTSV, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 6 || f[0] == "" {
			continue
		}
		r := &schemaRow{
			key: f[0], parts: strings.Split(f[0], "."), typ: f[1], def: f[2],
			derived: f[3] == "derived", env: f[4], scope: f[5],
		}
		r.native = len(t.rows) >= strings.Count(DefaultsTSV, "\n")
		if r.env == "-" {
			r.env = ""
		}
		t.rows = append(t.rows, r)
		t.exact[r.key] = r
	}
	return t
})

// row finds key's row: the exact key first, then the first "*" template with
// the same number of segments. It returns nil for a key the table lacks.
func (t *schemaTable) row(key string) *schemaRow {
	if key == "" {
		return nil
	}
	if r, ok := t.exact[key]; ok {
		return r
	}
	parts := strings.Split(key, ".")
	for _, r := range t.rows {
		if r.wildcard() && matchTemplate(r.parts, parts) {
			return r
		}
	}
	return nil
}

func matchTemplate(tmpl, parts []string) bool {
	if len(tmpl) != len(parts) {
		return false
	}
	for i, t := range tmpl {
		if t != "*" && t != parts[i] {
			return false
		}
	}
	return true
}

// value is the row's default as a typed value. The second result is false when
// the table states none: a derived key, a mapping, or an empty number or bool.
func (r *schemaRow) value() (any, bool) {
	if r == nil || r.derived {
		return nil, false
	}
	switch r.typ {
	case "bool":
		if r.def == "true" || r.def == "false" {
			return r.def == "true", true
		}
		return nil, false
	case "int":
		n, err := strconv.ParseInt(r.def, 10, 64)
		if err != nil {
			return nil, false
		}
		return n, true
	case "float":
		f, err := strconv.ParseFloat(r.def, 64)
		if err != nil {
			return nil, false
		}
		return f, true
	case "list":
		out := []any{}
		if r.def != "" {
			for _, item := range strings.Split(r.def, `\n`) {
				out = append(out, item)
			}
		}
		return out, true
	case "map":
		return nil, false
	}
	return r.def, true
}

// DefaultText returns key's table default as `pipeline-config.sh KEY` prints it
// when no layer sets the key: list items on separate lines, and an empty string
// for a derived key. The second result is false when the table has no such key.
func DefaultText(key string) (string, bool) {
	r := schema().row(key)
	if r == nil {
		return "", false
	}
	if r.derived {
		return "", true
	}
	return strings.ReplaceAll(r.def, `\n`, "\n"), true
}

// Keys returns every key of the schema table, in table order. A "*" segment
// stands for a dynamic name.
func Keys() []string {
	rows := schema().rows
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.key
	}
	return out
}

// ── Values ──────────────────────────────────────────────────────────────────
//
// A loaded value is one of nil, bool, int64, *big.Int (an integer outside
// int64), float64, string, []any or *object. Nothing changes a value in place
// once it is part of a layer: a step that edits a mapping clones it first.

// object is a JSON object that keeps the order its keys were written in.
type object struct {
	keys []string
	vals map[string]any
}

func newObject() *object { return &object{vals: map[string]any{}} }

func (o *object) get(k string) (any, bool) {
	if o == nil {
		return nil, false
	}
	v, ok := o.vals[k]
	return v, ok
}

// at is get without the presence flag: nil for an absent key.
func (o *object) at(k string) any {
	v, _ := o.get(k)
	return v
}

func (o *object) has(k string) bool {
	_, ok := o.get(k)
	return ok
}

func (o *object) size() int {
	if o == nil {
		return 0
	}
	return len(o.keys)
}

func (o *object) names() []string {
	if o == nil {
		return nil
	}
	return o.keys
}

func (o *object) set(k string, v any) {
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
}

func (o *object) del(k string) {
	if _, ok := o.vals[k]; !ok {
		return
	}
	delete(o.vals, k)
	for i, name := range o.keys {
		if name == k {
			o.keys = append(o.keys[:i:i], o.keys[i+1:]...)
			return
		}
	}
}

// clone copies the mapping itself and shares the values.
func (o *object) clone() *object {
	out := &object{vals: make(map[string]any, o.size())}
	for _, k := range o.names() {
		out.set(k, o.vals[k])
	}
	return out
}

// mapping returns v as an object, or nil when it is anything else.
func mapping(v any) *object {
	o, _ := v.(*object)
	return o
}

// walk follows parts through nested mappings; nil when the path is not there.
func walk(o *object, parts []string) any {
	var cur any = o
	for _, p := range parts {
		m := mapping(cur)
		v, ok := m.get(p)
		if !ok {
			return nil
		}
		cur = v
	}
	if m, ok := cur.(*object); ok && m == nil {
		return nil
	}
	return cur
}

// deepMerge lays over on top of base: mappings merge, everything else replaces,
// and a null never erases a value that is already there.
func deepMerge(base, over *object) *object {
	out := base.clone()
	for _, k := range over.names() {
		v := over.vals[k]
		old, exists := out.get(k)
		if v == nil && exists {
			continue
		}
		vm, om := mapping(v), mapping(old)
		if vm != nil && om != nil {
			out.set(k, deepMerge(om, vm))
		} else {
			out.set(k, v)
		}
	}
	return out
}

// export makes a detached copy of a value for a caller: map[string]any for a
// mapping, []any for a list, scalars as they are.
func export(v any) any {
	switch x := v.(type) {
	case *object:
		out := make(map[string]any, x.size())
		for _, k := range x.names() {
			out[k] = export(x.vals[k])
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = export(item)
		}
		return out
	case *big.Int:
		return new(big.Int).Set(x)
	}
	return v
}

func normInt(n *big.Int) any {
	if n.IsInt64() {
		return n.Int64()
	}
	return n
}

// intValue is v as an integer when v is one; a bool or a float is not.
func intValue(v any) (*big.Int, bool) {
	switch x := v.(type) {
	case int64:
		return big.NewInt(x), true
	case *big.Int:
		return x, true
	}
	return nil, false
}

// wholeValue is intValue that also takes a finite float with no fraction.
func wholeValue(v any) (*big.Int, bool) {
	if f, ok := v.(float64); ok {
		if math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
			return nil, false
		}
		n, _ := new(big.Float).SetFloat64(f).Int(nil)
		return n, true
	}
	return intValue(v)
}

// truthy is Python's bool(v).
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case int64:
		return x != 0
	case *big.Int:
		return x.Sign() != 0
	case float64:
		return x != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case *object:
		return x.size() > 0
	}
	return true
}

// ── JSON ────────────────────────────────────────────────────────────────────

var (
	errJSON = errors.New("JSONDecodeError")
	errUTF8 = errors.New("UnicodeDecodeError")
)

const (
	maxJSONDepth  = 990  // Python's parser gives up near its recursion limit
	maxIntegerLen = 4300 // and refuses a longer integer literal
)

type jsonParser struct {
	s      string
	i      int
	unique bool // refuse a key that appears twice in one object
}

// parseJSON reads one JSON document the way Python's json module does: integers
// keep their type and precision, a repeated key takes its last value (unless
// unique is set), and NaN and the infinities are accepted. An error never
// carries any of the text.
func parseJSON(raw []byte, unique bool) (any, error) {
	if !utf8.Valid(raw) {
		return nil, errUTF8
	}
	p := &jsonParser{s: string(raw), unique: unique}
	v, err := p.value(0)
	if err != nil {
		return nil, err
	}
	p.space()
	if p.i != len(p.s) {
		return nil, errJSON
	}
	return v, nil
}

func (p *jsonParser) space() {
	for p.i < len(p.s) {
		switch p.s[p.i] {
		case ' ', '\t', '\n', '\r':
			p.i++
		default:
			return
		}
	}
}

// take consumes lit when the input continues with it.
func (p *jsonParser) take(lit string) bool {
	if strings.HasPrefix(p.s[p.i:], lit) {
		p.i += len(lit)
		return true
	}
	return false
}

func (p *jsonParser) value(depth int) (any, error) {
	if depth > maxJSONDepth {
		return nil, errJSON
	}
	p.space()
	if p.i >= len(p.s) {
		return nil, errJSON
	}
	switch c := p.s[p.i]; {
	case c == '{':
		p.i++
		return p.object(depth)
	case c == '[':
		p.i++
		return p.array(depth)
	case c == '"':
		p.i++
		return p.str()
	case p.take("null"):
		return nil, nil
	case p.take("true"):
		return true, nil
	case p.take("false"):
		return false, nil
	case p.take("NaN"):
		return math.NaN(), nil
	case p.take("Infinity"):
		return math.Inf(1), nil
	case p.take("-Infinity"):
		return math.Inf(-1), nil
	case c == '-' || isDigit(c):
		return p.number()
	}
	return nil, errJSON
}

func (p *jsonParser) object(depth int) (any, error) {
	out := newObject()
	p.space()
	if p.take("}") {
		return out, nil
	}
	for {
		p.space()
		if !p.take(`"`) {
			return nil, errJSON
		}
		k, err := p.str()
		if err != nil {
			return nil, err
		}
		if p.unique && out.has(k) {
			return nil, errJSON
		}
		p.space()
		if !p.take(":") {
			return nil, errJSON
		}
		v, err := p.value(depth + 1)
		if err != nil {
			return nil, err
		}
		out.set(k, v)
		p.space()
		if p.take("}") {
			return out, nil
		}
		if !p.take(",") {
			return nil, errJSON
		}
	}
}

func (p *jsonParser) array(depth int) (any, error) {
	out := []any{}
	p.space()
	if p.take("]") {
		return out, nil
	}
	for {
		v, err := p.value(depth + 1)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
		p.space()
		if p.take("]") {
			return out, nil
		}
		if !p.take(",") {
			return nil, errJSON
		}
	}
}

// str reads the rest of a string whose opening quote is already consumed.
func (p *jsonParser) str() (string, error) {
	var b strings.Builder
	for p.i < len(p.s) {
		c := p.s[p.i]
		p.i++
		switch {
		case c == '"':
			return b.String(), nil
		case c < 0x20:
			return "", errJSON
		case c != '\\':
			b.WriteByte(c)
			continue
		}
		if p.i >= len(p.s) {
			return "", errJSON
		}
		c = p.s[p.i]
		p.i++
		switch c {
		case '"', '\\', '/':
			b.WriteByte(c)
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'u':
			r, ok := p.hex4()
			if !ok {
				return "", errJSON
			}
			if r >= 0xD800 && r < 0xE000 {
				// Only a proper pair is a character; half of one has no UTF-8
				// form, so the document is refused rather than altered.
				if r >= 0xDC00 || !p.take(`\u`) {
					return "", errJSON
				}
				low, ok := p.hex4()
				if !ok || low < 0xDC00 || low >= 0xE000 {
					return "", errJSON
				}
				r = 0x10000 + (r-0xD800)<<10 + (low - 0xDC00)
			}
			b.WriteRune(r)
		default:
			return "", errJSON
		}
	}
	return "", errJSON
}

func (p *jsonParser) hex4() (rune, bool) {
	if p.i+4 > len(p.s) {
		return 0, false
	}
	var r rune
	for _, c := range []byte(p.s[p.i : p.i+4]) {
		switch {
		case isDigit(c):
			r = r<<4 + rune(c-'0')
		case c >= 'a' && c <= 'f':
			r = r<<4 + rune(c-'a'+10)
		case c >= 'A' && c <= 'F':
			r = r<<4 + rune(c-'A'+10)
		default:
			return 0, false
		}
	}
	p.i += 4
	return r, true
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func (p *jsonParser) digits() int {
	start := p.i
	for p.i < len(p.s) && isDigit(p.s[p.i]) {
		p.i++
	}
	return p.i - start
}

func (p *jsonParser) number() (any, error) {
	start := p.i
	p.take("-")
	if !p.take("0") && p.digits() == 0 {
		return nil, errJSON
	}
	isFloat := false
	if mark := p.i; p.take(".") {
		if p.digits() == 0 {
			p.i = mark // "1." is the number 1 and then a stray dot
		} else {
			isFloat = true
		}
	}
	if mark := p.i; p.take("e") || p.take("E") {
		if !p.take("+") {
			p.take("-")
		}
		if p.digits() == 0 {
			p.i = mark
		} else {
			isFloat = true
		}
	}
	text := p.s[start:p.i]
	if isFloat {
		// A literal out of range is an infinity, as in Python.
		f, err := strconv.ParseFloat(text, 64)
		if err != nil && !math.IsInf(f, 0) {
			return nil, errJSON
		}
		return f, nil
	}
	if len(text) > maxIntegerLen {
		return nil, errJSON
	}
	n, ok := new(big.Int).SetString(text, 10)
	if !ok {
		return nil, errJSON
	}
	return normInt(n), nil
}

// jsonStyle selects how encodeJSON lays a document out.
type jsonStyle struct {
	item, key string // the separators
	sorted    bool   // sort the keys of every object
	strict    bool   // refuse NaN and the infinities
}

var (
	jsonSpaced  = jsonStyle{item: ", ", key: ": "}
	jsonCompact = jsonStyle{item: ",", key: ":"}
	jsonGuard   = jsonStyle{item: ", ", key: ": ", sorted: true}
	jsonPolicy  = jsonStyle{item: ",", key: ":", sorted: true, strict: true}
)

// encodeJSON writes v exactly as Python's json.dumps does (ASCII only), because
// digests of the text are compared with ones the reference scripts made.
func encodeJSON(v any, style jsonStyle) (string, error) {
	b, err := appendJSON(nil, v, style)
	return string(b), err
}

func appendJSON(b []byte, v any, style jsonStyle) ([]byte, error) {
	switch x := v.(type) {
	case nil:
		return append(b, "null"...), nil
	case bool:
		return strconv.AppendBool(b, x), nil
	case int64:
		return strconv.AppendInt(b, x, 10), nil
	case *big.Int:
		return x.Append(b, 10), nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			if style.strict {
				return b, errJSON
			}
			switch {
			case x > 0:
				return append(b, "Infinity"...), nil
			case x < 0:
				return append(b, "-Infinity"...), nil
			}
			return append(b, "NaN"...), nil
		}
		return append(b, floatText(x)...), nil
	case string:
		return appendJSONString(b, x), nil
	case []any:
		b = append(b, '[')
		var err error
		for i, item := range x {
			if i > 0 {
				b = append(b, style.item...)
			}
			if b, err = appendJSON(b, item, style); err != nil {
				return b, err
			}
		}
		return append(b, ']'), nil
	case *object:
		b = append(b, '{')
		var err error
		keys := x.names()
		if style.sorted {
			keys = sortedCopy(keys)
		}
		for i, k := range keys {
			if i > 0 {
				b = append(b, style.item...)
			}
			b = appendJSONString(b, k)
			b = append(b, style.key...)
			if b, err = appendJSON(b, x.vals[k], style); err != nil {
				return b, err
			}
		}
		return append(b, '}'), nil
	}
	return b, errJSON
}

const hexDigits = "0123456789abcdef"

func appendUnit(b []byte, u rune) []byte {
	return append(b, '\\', 'u', hexDigits[u>>12&15], hexDigits[u>>8&15], hexDigits[u>>4&15], hexDigits[u&15])
}

func appendJSONString(b []byte, s string) []byte {
	b = append(b, '"')
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n == 1:
			b = appendUnit(b, 0xDC00+rune(s[i])) // Python's surrogateescape
		case r == '"' || r == '\\':
			b = append(b, '\\', byte(r))
		case r == '\n':
			b = append(b, `\n`...)
		case r == '\r':
			b = append(b, `\r`...)
		case r == '\t':
			b = append(b, `\t`...)
		case r == '\f':
			b = append(b, `\f`...)
		case r == '\b':
			b = append(b, `\b`...)
		case r >= 0x20 && r < 0x7f:
			b = append(b, byte(r))
		case r >= 0x10000:
			b = appendUnit(b, 0xD800+(r-0x10000)>>10)
			b = appendUnit(b, 0xDC00+(r-0x10000)&0x3ff)
		default:
			b = appendUnit(b, r)
		}
		i += n
	}
	return append(b, '"')
}

// ── Python text ─────────────────────────────────────────────────────────────

// floatText is Python's repr of a float: the shortest digits that read back,
// with an exponent only below 1e-4 and from 1e16 up.
func floatText(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	if a := math.Abs(f); a != 0 && (a < 1e-4 || a >= 1e16) {
		return strconv.FormatFloat(f, 'e', -1, 64)
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// pyStr is Python's str(v).
func pyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return pyRepr(v)
}

// pyRepr is Python's repr(v).
func pyRepr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case int64:
		return strconv.FormatInt(x, 10)
	case *big.Int:
		return x.String()
	case float64:
		return floatText(x)
	case string:
		return reprString(x)
	case []any:
		items := make([]string, len(x))
		for i, item := range x {
			items[i] = pyRepr(item)
		}
		return "[" + strings.Join(items, ", ") + "]"
	case *object:
		items := make([]string, 0, x.size())
		for _, k := range x.names() {
			items = append(items, reprString(k)+": "+pyRepr(x.vals[k]))
		}
		return "{" + strings.Join(items, ", ") + "}"
	}
	return "?"
}

func reprString(s string) string {
	quote := '\''
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		quote = '"'
	}
	var b strings.Builder
	b.WriteRune(quote)
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n == 1:
			b.Write(appendUnit(nil, 0xDC00+rune(s[i])))
		case r == quote || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case unicode.IsPrint(r):
			b.WriteRune(r)
		case r < 0x100:
			b.WriteString(`\x`)
			b.WriteByte(hexDigits[r>>4&15])
			b.WriteByte(hexDigits[r&15])
		case r < 0x10000:
			b.Write(appendUnit(nil, r))
		default:
			b.WriteString(`\U`)
			for shift := 28; shift >= 0; shift -= 4 {
				b.WriteByte(hexDigits[r>>shift&15])
			}
		}
		i += n
	}
	b.WriteRune(quote)
	return b.String()
}

// cut keeps the first n characters of s.
func cut(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

// printable is Python's str.isprintable.
func printable(s string) bool {
	for i, r := range s {
		if r == utf8.RuneError {
			if _, n := utf8.DecodeRuneInString(s[i:]); n == 1 {
				return false
			}
		}
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// strip is Python's str.strip.
func strip(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f
	})
}

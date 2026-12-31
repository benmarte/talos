package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ChangedFile is one entry of GitHub's pull request files answer.
type ChangedFile struct {
	Filename string
	Status   string
	// Previous is the old name. HasPrevious is true whenever the entry carries
	// one, readable or not.
	Previous    string
	HasPrevious bool
}

// PullDetail is what an uncached read of the pull request says after its file
// list was read.
type PullDetail struct {
	Head string
	// ChangedFiles is the pull request's own count, -1 when it gives none.
	ChangedFiles int
	Title        string
	Labels       []string
	// LabelsRead is false when any label is malformed or the list is absent.
	LabelsRead bool
}

// PullSource answers the two GitHub REST reads required-roles needs and no
// shared verb carries: `GET pulls/<n>/files`, every page, and `GET pulls/<n>`,
// never from a cache.
type PullSource interface {
	PullFiles(ctx context.Context, pr int) ([]ChangedFile, error)
	PullDetail(ctx context.Context, pr int) (PullDetail, error)
}

// ParsePullFiles reads the REST array of changed files, all pages joined.
func ParsePullFiles(data []byte) ([]ChangedFile, error) {
	var rows []json.RawMessage
	if err := json.Unmarshal(data, &rows); err != nil || rows == nil {
		return nil, errors.New("the changed files are not a list")
	}
	files := make([]ChangedFile, 0, len(rows))
	for _, raw := range rows {
		// An entry that is no object keeps an empty name, which classifies nothing.
		var row map[string]any
		if json.Unmarshal(raw, &row) != nil {
			row = nil
		}
		file := ChangedFile{Filename: textOf(row, "filename"), Status: textOf(row, "status"), Previous: textOf(row, "previous_filename")}
		file.HasPrevious = row["previous_filename"] != nil
		files = append(files, file)
	}
	return files, nil
}

// ParsePullDetail reads the REST pull request object.
func ParsePullDetail(data []byte) (PullDetail, error) {
	doc, err := decodeObject(data)
	if err != nil {
		return PullDetail{}, err
	}
	head, _ := doc["head"].(map[string]any)
	detail := PullDetail{Head: textOf(head, "sha"), ChangedFiles: -1, Title: textOf(doc, "title")}
	var counted struct {
		ChangedFiles json.RawMessage `json:"changed_files"`
	}
	if json.Unmarshal(data, &counted) == nil {
		// Only a JSON integer is a count: not true, not "2".
		if n, err := strconv.Atoi(string(counted.ChangedFiles)); err == nil && n >= 0 {
			detail.ChangedFiles = n
		}
	}
	if list, ok := doc["labels"].([]any); ok {
		detail.LabelsRead = true
		for _, item := range list {
			label, _ := item.(map[string]any)
			name, isText := label["name"].(string)
			detail.LabelsRead = detail.LabelsRead && isText
			detail.Labels = append(detail.Labels, name)
		}
	}
	return detail, nil
}

var (
	issueStages = []string{"validator", "planner", "pm", "designer", "threat", "developer"}
	prStages    = []string{"qa", "docs", "reviewer", "security", "adversarial"}
	gateNames   = []string{"merge", "ready", "ci", "human-merge", "blocked", "unverified"}
	reviewRoles = []string{"reviewer", "security", "adversarial"}
	offByRole   = []string{"planner", "designer", "adversarial"}
	stageLabels = []string{
		"pipeline:ready", "pipeline:confirmed", "pipeline:dev", "pipeline:review", "pipeline:approved", "pipeline:blocked",
		"pipeline:spec-unusable", "pipeline:needs-owner", "pipeline:merged", "pipeline:epic-decomposed", "pipeline:epic-children-done",
	}
	changedStatuses = []string{"added", "removed", "modified", "renamed", "copied", "changed", "unchanged"}
)

var (
	labelValueRE  = regexp.MustCompile(`\A[A-Za-z0-9._:/-]+\z`)
	globValueRE   = regexp.MustCompile(`\A[A-Za-z0-9._*?\[\]/-]+\z`)
	stageNameRE   = regexp.MustCompile(`\A[A-Za-z0-9._-]+\z`)
	areaTextRE    = regexp.MustCompile(`\A[\p{L}\p{N}_ ./:@+-]+\z`)
	areaLetterRE  = regexp.MustCompile(`[\p{L}\p{Nl}\p{No}]`)
	decisionRE    = regexp.MustCompile(`\Arequired-roles head=([0-9a-f]{40}|[0-9a-f]{64}) roles=([a-z,-]+) skipped=([a-z,-]+) reason=([a-z-]+) matched=(.*) matched_count=([0-9]+)\z`)
	countRE       = regexp.MustCompile(`\A(?:[1-9][0-9]{0,2}|[12][0-9]{3})\z`)
	recordRE      = regexp.MustCompile(`(?m)^<!-- talos:review-roles head=([0-9a-f]{40}|[0-9a-f]{64}|-) required=([a-z,-]+) skipped=([a-z,-]+) reason=([a-z-]+) -->$`)
	findingTextRE = regexp.MustCompile(`talos:reviewed|\*\*Blocked\*\*|\b(?:CHANGES|FINDINGS)\b`)
	issueBranchRE = regexp.MustCompile(`\A(?:fix|feat|refactor|chore|docs|test|perf|ci|build|style)/issue-([0-9]{1,9})(?:-|\z)`)
)

// flow is the declared stages, their conditions and the role switches.
type flow struct {
	stages  []string
	when    map[string][]string
	enabled map[string]bool
}

func flowInvalid(reason, stage string) error {
	if !stageNameRE.MatchString(stage) {
		stage = "-"
	}
	return refuse(1, "flow-invalid reason=%s stage=%s", reason, stage)
}

func (s settings) flow() (flow, error) {
	f := flow{when: map[string][]string{}, enabled: map[string]bool{}}
	known := append(append([]string{}, issueStages...), prStages...)
	declared, valid := s.decoded("pipeline.stages")
	list, isList := declared.([]any)
	if !valid || (declared != nil && declared != "" && !isList) {
		return f, flowInvalid("unknown-stage", "-")
	}
	for _, item := range list {
		stage, _ := item.(string)
		switch {
		case contains(gateNames, stage):
			return f, flowInvalid("not-a-stage", stage)
		case !contains(known, stage):
			return f, flowInvalid("unknown-stage", stage)
		case contains(f.stages, stage):
			return f, flowInvalid("cycle", stage)
		}
		f.stages = append(f.stages, stage)
	}
	if len(f.stages) == 0 {
		f.stages = known
	}
	declared, valid = s.decoded("pipeline.stage_when")
	when, isMap := declared.(map[string]any)
	if !valid || (declared != nil && declared != "" && !isMap) {
		return f, flowInvalid("bad-condition", "-")
	}
	for stage, raw := range when {
		if !contains(f.stages, stage) {
			if contains(gateNames, stage) {
				return f, flowInvalid("not-a-stage", stage)
			}
			return f, flowInvalid("unknown-stage", stage)
		}
		conditions, ok := raw.([]any)
		if !ok {
			return f, flowInvalid("bad-condition", stage)
		}
		f.when[stage] = []string{}
		for _, item := range conditions {
			condition, _ := item.(string)
			if !validCondition(condition, stage) {
				return f, flowInvalid("bad-condition", stage)
			}
			f.when[stage] = append(f.when[stage], condition)
		}
	}
	for _, stage := range f.stages {
		if stage == "developer" || stage == "threat" {
			f.enabled[stage] = true
			continue
		}
		on, ok := s.boolean("roles."+stage, !contains(offByRole, stage))
		if !ok {
			return f, flowInvalid("bad-condition", stage)
		}
		f.enabled[stage] = on
	}
	return f, nil
}

func validCondition(condition, stage string) bool {
	kind, value, ok := strings.Cut(condition, ":")
	if !ok || value == "" {
		return false
	}
	switch kind {
	case "labels":
		return labelValueRE.MatchString(value)
	case "diff_touches":
		return contains(prStages, stage) && globValueRE.MatchString(value)
	}
	return false
}

func (f flow) conditional() bool {
	for _, conditions := range f.when {
		if len(conditions) > 0 {
			return true
		}
	}
	return false
}

// approvals is the enabled approval stages in declared order.
func (f flow) approvals() []string {
	roles := []string{}
	for _, stage := range f.stages {
		if contains(prStages, stage) && f.enabled[stage] {
			roles = append(roles, stage)
		}
	}
	return roles
}

// ActiveApprovals is the approval roles that apply to a pull request: the
// enabled ones whose pipeline.stage_when conditions hold. known is false when
// its labels could not be read. Unknown labels, or a changed-files read that
// fails, never drop a stage.
func (g *Gate) ActiveApprovals(ctx context.Context, pr int, labels []string, known bool) ([]string, error) {
	f, err := g.config.flow()
	if err != nil {
		return nil, err
	}
	roles := f.approvals()
	if !known || !f.conditional() {
		return roles, nil
	}
	have := map[string]bool{}
	for _, label := range labels {
		for _, part := range strings.Split(label, ",") {
			have[part] = true
		}
	}
	active := []string{}
	for _, role := range roles {
		matches := true
		for _, condition := range f.when[role] {
			if label, ok := strings.CutPrefix(condition, "labels:"); ok && !have[label] {
				matches = false
			}
		}
		if matches {
			active = append(active, role)
		}
	}
	// One diff per decision.
	var files []string
	read := false
	for i := len(active) - 1; i >= 0; i-- {
		for _, condition := range f.when[active[i]] {
			pattern, ok := strings.CutPrefix(condition, "diff_touches:")
			if !ok {
				continue
			}
			if !read {
				out, err := g.do(ctx, "pr-files", strconv.Itoa(pr))
				if err != nil {
					return active, nil
				}
				read = true
				for _, file := range splitLines(string(out)) {
					if file = strings.ToLower(strip(file)); file != "" {
						files = append(files, file)
					}
				}
			}
			touched := false
			for _, file := range files {
				touched = touched || fnmatch(file, strings.ToLower(pattern))
			}
			if !touched {
				active = append(active[:i], active[i+1:]...)
				break
			}
		}
	}
	return active, nil
}

// RolesDecision is one answer of required-roles.
type RolesDecision struct {
	// Head is the commit the decision is about, empty when it is about none: such
	// an answer waives nothing and replaces no recorded decision.
	Head    string
	Roles   []string
	Skipped []string
	Reason  string
	// Matched lists at most 20 matching paths, comma-separated, or "-".
	Matched      string
	MatchedCount int
}

// Line is the verb's one stdout line, without the newline.
func (d RolesDecision) Line() string {
	head, matched := d.Head, d.Matched
	if head == "" {
		head = "-"
	}
	if matched == "" {
		matched = "-"
	}
	return fmt.Sprintf("required-roles head=%s roles=%s skipped=%s reason=%s matched=%s matched_count=%d",
		head, csv(d.Roles), csv(d.Skipped), d.Reason, matched, d.MatchedCount)
}

func csv(items []string) string {
	if len(items) == 0 {
		return "-"
	}
	return strings.Join(items, ",")
}

// ParseRolesDecision reads a required-roles line. A waiver is only a disjoint,
// well-formed no-match or partial decision at head (empty for any), and a
// partial one names its paths and never skips the reviewer. On an error every
// enabled role stays required.
func ParseRolesDecision(line, head string) (RolesDecision, error) {
	bad := func(why string) (RolesDecision, error) {
		return RolesDecision{}, errors.New("review: unusable required-roles answer: " + why)
	}
	if strings.Contains(line, "\n") {
		return bad("more than one line")
	}
	m := decisionRE.FindStringSubmatch(line)
	if m == nil {
		return bad("malformed")
	}
	if head != "" && m[1] != head {
		return bad("another head")
	}
	d := RolesDecision{Head: m[1], Reason: m[4], Matched: m[5]}
	seen := map[string]bool{}
	for i, list := range []string{m[2], m[3]} {
		if list == "-" {
			continue
		}
		names := strings.Split(list, ",")
		for _, name := range names {
			if !isReviewRole(name) || seen[name] {
				return bad("role list")
			}
			seen[name] = true
		}
		if i == 0 {
			d.Roles = names
		} else {
			d.Skipped = names
		}
	}
	count, err := strconv.Atoi(m[6])
	if err != nil {
		return bad("count")
	}
	d.MatchedCount = count
	if d.Reason == "partial" {
		paths := strings.Split(d.Matched, ",")
		if len(d.Skipped) == 0 || contains(d.Skipped, "reviewer") || d.Matched == "-" || contains(paths, "") ||
			!countRE.MatchString(m[6]) || len(paths) < min(count, 20) {
			return bad("partial waiver")
		}
	} else if len(d.Skipped) > 0 && (d.Reason != "no-match" || d.Matched != "-" || m[6] != "0") {
		return bad("waiver")
	}
	return d, nil
}

// usable: the decision may waive a role at head.
func (d RolesDecision) usable(head string) bool {
	_, err := ParseRolesDecision(d.Line(), head)
	return err == nil && head != ""
}

// RoleInput is what a required-roles decision is made from.
type RoleInput struct {
	// Active is the approval roles that apply to the pull request.
	Active []string
	Head   string
	// Files is the whole changed-files list. FilesRead is false when it, or the
	// source for it, could not be read.
	Files     []ChangedFile
	FilesRead bool
	Detail    PullDetail
	// History is asked last, and only when a waiver in automatic mode depends on
	// it: whether trusted findings stand on two or more earlier heads. An error
	// means unknown. nil is unknown too.
	History func() (repeated bool, err error)
}

// rolePolicy is the roles.required_when rule with everything that bounds it.
type rolePolicy struct {
	set         bool
	entries     map[string][]string
	valid       bool
	independent bool
	// auto is on when a waiver also needs the risk areas to be clear.
	auto        bool
	areas       []string
	conditional bool
}

// rolePolicy reads the rule. explicitOff says that the project itself switched
// pipeline.consolidate_roles off: a lookup that answers its default looks the
// same, and the default never relaxes the policy.
func (s settings) rolePolicy(explicitOff bool) rolePolicy {
	var p rolePolicy
	raw, readable := s.decoded("roles.required_when")
	if text, isText := raw.(string); isText {
		// A lookup may answer the map as its JSON text.
		raw = nil
		if text = strip(text); text != "" && json.Unmarshal([]byte(text), &raw) != nil {
			raw = text
		}
	}
	globs, isMap := raw.(map[string]any)
	if readable && (raw == nil || (isMap && len(globs) == 0)) {
		return p
	}
	p.set = true
	independent := s.raw("roles.independent_risk")
	on, isBool := independent.(bool)
	p.independent = on
	p.valid = isMap && (isBool || independent == nil)
	p.entries = map[string][]string{}
	for role, raw := range globs {
		list, isList := raw.([]any)
		p.valid = p.valid && isReviewRole(role) && isList && len(list) > 0
		for _, item := range list {
			glob, _ := item.(string)
			if !cleanPath(glob) || glob != strip(glob) || strings.Count(glob, "**/") > 6 {
				p.valid = false
			}
			p.entries[role] = append(p.entries[role], glob)
		}
	}
	f, err := s.flow()
	if err != nil {
		p.valid = false
		return p
	}
	_, p.conditional = f.when["reviewer"]
	complete := p.valid && s.completeRiskPolicy(f, p)
	consolidate, isBool := s.raw("pipeline.consolidate_roles").(bool)
	switch {
	case s.raw("pipeline.consolidate_roles") == nil || (isBool && !consolidate && !explicitOff):
		p.auto = p.independent
		if complete {
			p.areas = s.riskAreas()
		}
	case isBool && !consolidate:
	case isBool:
		p.auto = true
		if complete {
			p.areas = s.riskAreas()
		}
	default:
		p.auto = p.independent
	}
	return p
}

// completeRiskPolicy: independent risk on GitHub, the reviewer and QA always on
// and unconditional, usable risk areas and paths that Git can hold.
func (s settings) completeRiskPolicy(f flow, p rolePolicy) bool {
	if !p.independent || !s.github() || len(s.riskAreas()) == 0 {
		return false
	}
	for _, key := range []string{"vcs.tracker", "vcs.review"} {
		if provider := s.text(key, ""); provider != "" && provider != "github" && provider != "github-api" {
			return false
		}
	}
	for _, role := range []string{"reviewer", "qa"} {
		if raw := s.raw("roles." + role); raw != nil && raw != true {
			return false
		}
		if _, conditional := f.when[role]; conditional || !contains(f.stages, role) {
			return false
		}
	}
	for _, globs := range p.entries {
		for _, glob := range globs {
			blank := strings.IndexFunc(glob, func(r rune) bool { return r != ' ' && unicode.Is(unicode.Z, r) })
			if blank >= 0 || !segmentsOK(glob) {
				return false
			}
		}
	}
	return true
}

func (s settings) riskAreas() []string {
	raw, _ := s.decoded("pipeline.risk_areas")
	list, _ := raw.([]any)
	var areas []string
	for _, item := range list {
		area, _ := item.(string)
		name := strip(area)
		if !areaTextRE.MatchString(area) || !areaLetterRE.MatchString(area) ||
			contains([]string{"none", "null", "true", "false"}, strings.ToLower(name)) {
			return nil
		}
		areas = append(areas, foldCase(name))
	}
	return areas
}

// cleanPath: a repository path that needs no guess.
func cleanPath(file string) bool {
	if file == "" || strings.HasPrefix(file, "/") || strings.Contains(file, `\`) || !utf8.ValidString(file) {
		return false
	}
	for _, r := range file {
		if r == utf8.RuneError || !unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Z) {
			return false
		}
	}
	return !contains(strings.Split(file, "/"), "..")
}

// segmentsOK: Git has no empty or `.` segment.
func segmentsOK(file string) bool {
	segments := strings.Split(file, "/")
	return !contains(segments, "") && !contains(segments, ".")
}

// globVariants: a `**` segment also matches no directory, so `**/x` matches `x`
// and `a/**/b` matches `a/b`.
func globVariants(glob string) []string {
	segments := strings.Split(glob, "/")
	variants := []string{""}
	for i, segment := range segments {
		var next []string
		for _, head := range variants {
			if segment == "**" && i < len(segments)-1 {
				next = append(next, head)
			}
			next = append(next, head+segment+"/")
		}
		variants = next
	}
	for i := range variants {
		variants[i] = strings.TrimSuffix(variants[i], "/")
	}
	return variants
}

// DecideRoles says which review roles a change needs under roles.required_when.
// Every enabled one is required unless the rule is set and, at this very head,
// the whole file list proves that a role's paths are untouched. Anything unclear
// requires them all and names why. config is read as Options.Config is;
// explicitOff is Options.ConsolidationOff.
func DecideRoles(config Lookup, explicitOff bool, in RoleInput) RolesDecision {
	s := settings{lookup: config}
	policy := s.rolePolicy(explicitOff)
	var enabled []string
	for _, role := range reviewRoles {
		if contains(in.Active, role) {
			enabled = append(enabled, role)
		}
	}
	head := in.Head
	if !shaRE.MatchString(head) && !digestRE.MatchString(head) {
		head = ""
	}
	say := func(roles, skipped []string, reason string, matched []string) RolesDecision {
		shown := matched
		if len(shown) > 20 {
			shown = shown[:20]
		}
		return RolesDecision{Head: head, Roles: roles, Skipped: skipped, Reason: reason, Matched: csv(shown), MatchedCount: len(matched)}
	}
	every := func(reason string) RolesDecision { return say(enabled, nil, reason, nil) }
	if !policy.set {
		return every("config-absent")
	}
	if !s.github() {
		return every("unsupported-provider")
	}
	// A caller judges a conditional reviewer on its own later read, and could
	// drop it after the specialists were skipped here.
	if !policy.valid || (policy.auto &&
		(len(policy.areas) == 0 || !policy.independent || !contains(enabled, "reviewer") || policy.conditional)) {
		return every("config-invalid")
	}
	globs := map[string][]string{}
	for role, list := range policy.entries {
		for _, glob := range list {
			if policy.independent && !segmentsOK(glob) {
				return every("config-invalid")
			}
			for _, variant := range globVariants(glob) {
				globs[role] = append(globs[role], strings.ToLower(variant))
			}
		}
	}
	hits := func(file string) map[string]bool {
		low, roles := strings.ToLower(file), map[string]bool{}
		for role, list := range globs {
			for _, glob := range list {
				if fnmatch(low, glob) {
					roles[role] = true
					break
				}
			}
		}
		return roles
	}
	risky := func(text string, file bool) bool {
		if !policy.auto {
			return false
		}
		low := foldCase(text)
		if file && strings.Contains(low, "migrat") {
			return true
		}
		for _, area := range policy.areas {
			if strings.Contains(low, area) {
				return true
			}
		}
		return false
	}
	// GitHub lists at most 3000 files: a list that long may be cut short.
	if !in.FilesRead || len(in.Files) == 0 || len(in.Files) >= 3000 ||
		(policy.independent && (head == "" || in.Detail.ChangedFiles != len(in.Files))) {
		return every("files-unreadable")
	}
	if policy.auto {
		if !in.Detail.LabelsRead || strip(in.Detail.Title) == "" || risky(in.Detail.Title, false) {
			return every("unclassified")
		}
		for _, label := range in.Detail.Labels {
			own := contains(stageLabels, label) || roleOf(label) != ""
			if strip(label) == "" || (!own && risky(label, false)) {
				return every("unclassified")
			}
		}
	}
	placed := func(file string) bool {
		return cleanPath(file) && (!policy.independent || segmentsOK(file)) && !risky(file, true)
	}
	hit := map[string]map[string]bool{}
	var order []string
	for _, file := range in.Files {
		if !placed(file.Filename) {
			return every("unclassified")
		}
		if file.Status == "renamed" || file.Status == "copied" || file.HasPrevious {
			if !placed(file.Previous) || len(hits(file.Previous)) > 0 {
				return every("unclassified")
			}
		}
		if policy.independent && !contains(changedStatuses, file.Status) {
			return every("unclassified")
		}
		if _, twice := hit[file.Filename]; !twice {
			order = append(order, file.Filename)
		}
		hit[file.Filename] = hits(file.Filename)
	}
	if policy.independent && len(hit) != len(in.Files) {
		return every("files-unreadable")
	}
	keep := map[string]bool{}
	var matched []string
	for _, file := range order {
		if len(hit[file]) > 0 {
			matched = append(matched, file)
		}
		for role := range hit[file] {
			keep[role] = true
		}
	}
	if policy.independent {
		keep["reviewer"] = true
	} else if len(matched) > 0 {
		for _, role := range reviewRoles {
			keep[role] = true
		}
	}
	var needed, skipped []string
	for _, role := range enabled {
		if _, listed := policy.entries[role]; listed && !keep[role] {
			skipped = append(skipped, role)
		} else {
			needed = append(needed, role)
		}
	}
	if policy.auto && len(skipped) > 0 {
		repeated, err := true, errors.New("no review history")
		if in.History != nil {
			repeated, err = in.History()
		}
		if err != nil {
			// No decision about this head: like a failed read, it replaces no record.
			head = ""
			return say(enabled, nil, "history-unreadable", matched)
		}
		if repeated {
			return say(enabled, nil, "repeat-findings", matched)
		}
	}
	reason := "no-match"
	switch {
	case len(matched) > 0 && len(skipped) == 0:
		reason = "matched"
	case len(matched) > 0:
		reason = "partial"
	}
	return say(needed, skipped, reason, matched)
}

// RequiredRoles decides which review roles a pull request needs. active is the
// approval roles that apply to it, nil to resolve them here.
func (g *Gate) RequiredRoles(ctx context.Context, pr int, active []string) (RolesDecision, error) {
	if active == nil {
		var labels []string
		known := false
		f, err := g.config.flow()
		if err != nil {
			return RolesDecision{}, err
		}
		if f.conditional() {
			if out, err := g.do(ctx, "view-pr", strconv.Itoa(pr)); err == nil {
				if snap, err := parsePull(out); err == nil {
					labels, known = snap.Labels, true
				}
			}
		}
		if active, err = g.ActiveApprovals(ctx, pr, labels, known); err != nil {
			return RolesDecision{}, err
		}
	}
	in := RoleInput{Active: active, Detail: PullDetail{ChangedFiles: -1}}
	policy := g.config.rolePolicy(g.opts.ConsolidationOff)
	if policy.set && g.config.github() && g.opts.Pulls != nil {
		if out, err := g.do(ctx, "pr-head", strconv.Itoa(pr)); err == nil {
			in.Head = strip(string(out))
		}
		var err error
		if in.Files, err = g.opts.Pulls.PullFiles(ctx, pr); err == nil {
			in.FilesRead = true
		} else {
			// A failed read is no new decision about this head.
			in.Head = ""
		}
		// Read the pull request again: the list must be whole and of this head.
		if policy.independent && in.FilesRead {
			detail, err := g.opts.Pulls.PullDetail(ctx, pr)
			if err != nil {
				detail = PullDetail{ChangedFiles: -1}
			}
			if detail.Head != in.Head {
				in.Head = ""
			}
			in.Detail = detail
		}
	}
	in.History = func() (bool, error) { return g.repeatedFindings(ctx, pr, in.Head) }
	return DecideRoles(g.opts.Config, g.opts.ConsolidationOff, in), nil
}

// repeatedFindings: trusted review comments signed with a last-line reviewed
// marker name two or more distinct heads other than head. Findings that no
// marker ties to one head, or an unresolved login, make the history unknown.
func (g *Gate) repeatedFindings(ctx context.Context, pr int, head string) (bool, error) {
	if on, valid := g.config.boolean("comments.enabled", true); !on || !valid {
		return false, errors.New("comments are off")
	}
	comments, err := g.comments(ctx, pr)
	if err != nil {
		return false, err
	}
	return RepeatedFindings(comments, g.Trust(ctx), g.config.header(), head)
}

// RepeatedFindings is the escalation from trusted history: it reports whether
// the thread holds findings on two or more heads other than head.
func RepeatedFindings(comments []Comment, trust Trust, header, head string) (bool, error) {
	header = strip(header)
	if !strings.Contains(header, "{role}") {
		return false, errors.New("the comment header names no role")
	}
	if trust.Verify && (trust.empty() || trust.Identity == IdentityFailed || (trust.Login == "" && !trust.refused())) {
		return false, errors.New("the authors of the findings cannot be verified")
	}
	titles := map[string]bool{}
	for _, role := range reviewRoles {
		title := strings.ReplaceAll(header, "{role}", role)
		titles[title], titles[title+restampSuffix] = true, true
	}
	heads := map[string]bool{}
	for _, c := range comments {
		if trust.Verify && !trust.trusted(c.Author) {
			continue
		}
		if c.NoBody {
			return false, errors.New("a comment has no body")
		}
		if !titles[firstLine(c.Body)] {
			continue
		}
		last := lastLine(c.Body)
		if m := reviewedRE.FindStringSubmatch(last); m != nil && m[0] == last && len(reviewedAnyRE.FindAllString(c.Body, -1)) == 1 {
			heads[m[1]] = true
		} else if !strings.HasPrefix(last, "<!-- talos:approval ") && findingTextRE.MatchString(c.Body) {
			return false, errors.New("findings no marker ties to one head")
		}
	}
	delete(heads, head)
	return len(heads) > 1, nil
}

// waiver asks for the decision and keeps it only when it may narrow the active
// roles at head: independent risk alone allows a partial one, and an answer that
// leaves out an enabled unconditional review role is malformed.
func (g *Gate) waiver(ctx context.Context, pr int, head string) (RolesDecision, bool) {
	d, err := g.RequiredRoles(ctx, pr, nil)
	if err != nil {
		return d, false
	}
	if head == "" {
		head = d.Head
	}
	if !d.usable(head) {
		return d, false
	}
	if len(d.Skipped) == 0 {
		return d, true
	}
	independent, isBool := g.config.raw("roles.independent_risk").(bool)
	if !isBool && g.config.raw("roles.independent_risk") != nil {
		return d, false
	}
	if !independent {
		return d, d.Reason == "no-match"
	}
	f, err := g.config.flow()
	if err != nil || contains(d.Skipped, "reviewer") {
		return d, false
	}
	for _, role := range reviewRoles {
		if f.enabled[role] && len(f.when[role]) == 0 && !contains(d.Roles, role) && !contains(d.Skipped, role) {
			return d, false
		}
	}
	return d, true
}

// requiredWhenSet: roles.required_when is set, or cannot be read.
func (g *Gate) requiredWhenSet() bool {
	return g.config.rolePolicy(g.opts.ConsolidationOff).set
}

// RolesRecord is the decision RecordRoles left on the pull request. Usable is
// false when no decision was made: nothing is recorded and every enabled role is
// required. Mismatch names the roles that the previous record for this head
// skips and the new decision requires: the merge gate blocks on it.
type RolesRecord struct {
	Decision RolesDecision
	Usable   bool
	Mismatch []string
	Posted   bool
}

// RecordRoles decides the review roles and posts the decision for people to
// read, unless the newest trusted record already holds this head and decision.
// The record is never read back as a waiver. An error is a record that could not
// be read or posted, which v0.29.0 only warns about: the decision stands.
func (g *Gate) RecordRoles(ctx context.Context, pr int, head string) (RolesRecord, error) {
	var rec RolesRecord
	if rec.Decision, rec.Usable = g.waiver(ctx, pr, head); !rec.Usable {
		return rec, nil
	}
	d, trust := rec.Decision, g.Trust(ctx)
	comments, err := g.comments(ctx, pr)
	if err != nil {
		return rec, refuse(1, "pipeline-vcs: read-comments: could not fetch PR #%d data", pr).because(err)
	}
	var newest []string
	for _, c := range comments {
		if trust.Enforced() && !trust.trusted(c.Author) {
			continue
		}
		if rows := recordRE.FindAllStringSubmatch(c.Body, -1); len(rows) > 0 {
			newest = rows[len(rows)-1]
		}
	}
	if newest != nil && newest[1] == d.Head {
		for _, role := range strings.Split(newest[3], ",") {
			if contains(d.Roles, role) {
				rec.Mismatch = append(rec.Mismatch, role)
			}
		}
		if newest[2] == csv(d.Roles) && newest[3] == csv(d.Skipped) && newest[4] == d.Reason {
			return rec, nil
		}
	}
	if err = g.comment(ctx, pr, rolesComment(d)); err != nil {
		return rec, refuse(1, "talos: the review roles of PR #%d could not be recorded", pr).because(err)
	}
	rec.Posted = true
	return rec, nil
}

func rolesComment(d RolesDecision) string {
	needed := "none"
	if len(d.Roles) > 0 {
		needed = strings.Join(d.Roles, ", ")
	}
	var b strings.Builder
	b.WriteString("**Reviews this PR needs:** " + needed + ".\n")
	if len(d.Skipped) > 0 {
		b.WriteString("\nNot needed: " + strings.Join(d.Skipped, ", ") +
			". No changed file matches the `roles.required_when` paths for a skipped review.\n")
	}
	if d.Matched != "-" && d.Matched != "" {
		fmt.Fprintf(&b, "\nMatched paths (%d, at most 20 shown):\n", d.MatchedCount)
		for _, file := range strings.Split(d.Matched, ",") {
			// A path is data: in a code span, with no backtick to end it.
			b.WriteString("- `" + strings.ReplaceAll(file, "`", "'") + "`\n")
		}
	}
	b.WriteString("\n<!-- talos:review-roles head=" + d.Head + " required=" + csv(d.Roles) + " skipped=" + csv(d.Skipped) +
		" reason=" + d.Reason + " -->\n")
	return b.String()
}

// neededApprovals is the active approval roles less what a proven waiver at head
// skips.
func (g *Gate) neededApprovals(ctx context.Context, pr int, labels []string, head string) ([]Approval, error) {
	active, err := g.ActiveApprovals(ctx, pr, labels, true)
	if err != nil {
		return nil, err
	}
	var skipped []string
	if g.requiredWhenSet() {
		if d, ok := g.waiver(ctx, pr, head); ok {
			skipped = d.Skipped
		}
	}
	var needed []Approval
	for _, a := range Approvals() {
		if contains(active, a.Role) && !contains(skipped, a.Role) {
			needed = append(needed, a)
		}
	}
	return needed, nil
}

// MissingApprovals is the approvals a pull request needs at head and whose
// labels it does not carry, in contract order.
func (g *Gate) MissingApprovals(ctx context.Context, pr int, labels []string, head string) ([]Approval, error) {
	needed, err := g.neededApprovals(ctx, pr, labels, head)
	if err != nil {
		return nil, err
	}
	var missing []Approval
	for _, a := range needed {
		if !contains(labels, a.Label) {
			missing = append(missing, a)
		}
	}
	return missing, nil
}

// RecoverStamps applies again the missing labels whose exact marker still pins
// the live head. never is the roles with no such evidence. A failed evidence
// read recovers nothing and names no role; a label that could not be applied
// stays missing.
func (g *Gate) RecoverStamps(ctx context.Context, pr int, missing []Approval) (recovered, never []string) {
	rows, _, err := g.EvidenceList(ctx, pr, "")
	if err != nil {
		return nil, nil
	}
	for _, row := range rows {
		if !hasRole(missing, row.Role) {
			continue
		}
		switch row.State {
		case "lost":
			if _, err := g.PostApproval(ctx, ApprovalRequest{PR: pr, Role: row.Role, RecoverOnly: true}); err == nil {
				recovered = append(recovered, row.Role)
			}
		case "missing":
			never = append(never, row.Role)
		}
	}
	return recovered, never
}

func hasRole(list []Approval, role string) bool {
	for _, a := range list {
		if a.Role == role {
			return true
		}
	}
	return false
}

// LandingApproval is the approval half of the merge gate at one exact head.
// Reason is empty when Approved, else approvals-missing, approvals-stale or
// approvals-unverified.
type LandingApproval struct {
	Approved bool
	Reason   string
	Missing  []Approval
	Stale    []StaleApproval
}

// LandingApprovals judges the approvals right before a merge of head. issue is
// the pull request's issue: its labels count for skip-qa. That label waives an
// absent approval only, never the evidence of a present one. An error is a read
// that failed and approves nothing.
func (g *Gate) LandingApprovals(ctx context.Context, pr, issue int, head string) (LandingApproval, error) {
	unverified := LandingApproval{Reason: "approvals-unverified"}
	if !shaRE.MatchString(head) {
		return unverified, refuse(1, "pipeline-vcs: check-approval-sha: --head needs a 40-hex commit sha")
	}
	out, err := g.do(ctx, "view-pr", strconv.Itoa(pr))
	if err != nil {
		return unverified, err
	}
	snap, err := parsePull(out)
	if err != nil {
		return unverified, err
	}
	all := append([]string{}, snap.Labels...)
	if issue > 0 {
		if out, err = g.do(ctx, "view-issue", strconv.Itoa(issue)); err != nil {
			return unverified, err
		}
		doc, err := decodeObject(out)
		if err != nil {
			return unverified, err
		}
		names, err := labelNames(doc)
		if err != nil {
			return unverified, err
		}
		all = append(all, names...)
	}
	if !contains(all, "skip-qa") {
		missing, err := g.MissingApprovals(ctx, pr, snap.Labels, head)
		if err != nil {
			return unverified, err
		}
		if len(missing) > 0 {
			return LandingApproval{Reason: "approvals-missing", Missing: missing}, nil
		}
	} else if len(snap.Labels) == 0 {
		return LandingApproval{Approved: true}, nil
	}
	check, err := g.CheckApproval(ctx, pr, CheckOptions{Head: head, ActiveOnly: true, StaleList: true})
	if err != nil {
		return unverified, err
	}
	if check.Code != 0 {
		return LandingApproval{Reason: "approvals-stale", Stale: check.Stale}, nil
	}
	return LandingApproval{Approved: true}, nil
}

// GatesAnswer is the talos-gates status of a pull request.
type GatesAnswer struct {
	OK bool
	// Reasons are `missing role=<r>`, `stale role=<r>` and `blocked`, or
	// `unreadable` alone.
	Reasons []string
	// Notes say for a person which label is missing or stale, and why.
	Notes []string
}

// Line is the status line, without the newline.
func (a GatesAnswer) Line() string {
	if a.OK {
		return "talos-gates: ok"
	}
	return "talos-gates: fail " + strings.Join(a.Reasons, " ")
}

// Gates says whether a pull request holds every required approval at head (empty
// for the live one) and neither it nor its issue is blocked. Anything that
// cannot be read is a failure, with the cause in the error.
func (g *Gate) Gates(ctx context.Context, pr int, head string) (GatesAnswer, error) {
	unreadable := GatesAnswer{Reasons: []string{"unreadable"}}
	check, err := g.CheckApproval(ctx, pr, CheckOptions{Head: head, RequireRoles: true, StaleList: true})
	noCheck := refuse(1, "pipeline-gates: check-approval-sha could not read PR #%d", pr)
	if err != nil {
		return unreadable, noCheck.because(err)
	}
	answer := GatesAnswer{Notes: check.Stderr}
	unreadable.Notes = check.Stderr
	for _, a := range check.Missing {
		answer.Reasons = append(answer.Reasons, "missing role="+a.Role)
	}
	for _, s := range check.Stale {
		answer.Reasons = append(answer.Reasons, "stale role="+s.Role)
	}
	if check.Current == (len(answer.Reasons) > 0) {
		return unreadable, noCheck
	}
	read := func(verb, number, what string) (doc map[string]any, labels []string, err error) {
		out, err := g.do(ctx, verb, number)
		if err == nil {
			doc, err = decodeObject(out)
		}
		if err == nil {
			labels, err = labelNames(doc)
		}
		if err != nil {
			return nil, nil, refuse(1, "pipeline-gates: could not read %s #%s", what, number).because(err)
		}
		return doc, labels, nil
	}
	doc, labels, err := read("view-pr", strconv.Itoa(pr), "PR")
	if err != nil {
		return unreadable, err
	}
	blocked := contains(labels, labelBlocked)
	branch := textOf(doc, "headRefName")
	for _, name := range []string{textOf(doc, "source_branch"), strings.TrimPrefix(textOf(doc, "sourceRefName"), "refs/heads/")} {
		if branch == "" {
			branch = name
		}
	}
	if m := issueBranchRE.FindStringSubmatch(branch); m != nil && !blocked {
		if _, labels, err = read("view-issue", m[1], "issue"); err != nil {
			return unreadable, err
		}
		blocked = contains(labels, labelBlocked)
	}
	if blocked {
		answer.Reasons = append(answer.Reasons, "blocked")
	}
	answer.OK = len(answer.Reasons) == 0
	return answer, nil
}

// ReviewsDue is what a fix round for one review role still waits for: Due is the
// other needed review roles with no verdict on the head, in review order, and
// Finders those whose newest verdict there is findings. The developer then fixes
// what every needed review found. An error means unknown: v0.29.0 lets the round
// run then, with a warning.
type ReviewsDue struct {
	Head    string
	Due     []string
	Finders []string
}

// ReviewsDue reads the pull request once and judges its newest verdicts.
func (g *Gate) ReviewsDue(ctx context.Context, pr int, stage string) (ReviewsDue, error) {
	var due ReviewsDue
	// With comments off no review posts a marker to wait for.
	on, valid := g.config.boolean("comments.enabled", true)
	if !isReviewRole(stage) || !on || !valid || g.config.header() == "" {
		return due, nil
	}
	snap, err := g.Snapshot(ctx, pr)
	if err != nil {
		return due, err
	}
	reader, err := newMarkerReader(snap.Comments, g.Trust(ctx), g.config.header())
	if err != nil {
		return due, err
	}
	needed, err := g.neededApprovals(ctx, pr, snap.Labels, snap.Head)
	if err != nil {
		return due, err
	}
	due.Head = snap.Head
	verdicts := map[string]Verdict{}
	for _, v := range reader.verdicts() {
		verdicts[v.Role] = v
	}
	for _, role := range reviewRoles {
		if role == stage || !hasRole(needed, role) {
			continue
		}
		v := verdicts[role]
		switch {
		case v.SHA != snap.Head || v.Kind == "none":
			due.Due = append(due.Due, role)
		case v.Kind == "reviewed":
			due.Finders = append(due.Finders, role)
		}
	}
	return due, nil
}

// foldCase folds text for comparisons only. Every fold that can turn another
// character into ASCII is covered, so no spelling of a protected path passes.
func foldCase(text string) string {
	var b strings.Builder
	for _, r := range text {
		if wide, ok := wideFolds[r]; ok {
			b.WriteString(wide)
			continue
		}
		least := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			if next < least {
				least = next
			}
		}
		b.WriteRune(unicode.ToLower(least))
	}
	return b.String()
}

var wideFolds = map[rune]string{
	'ß': "ss", 'ẞ': "ss", 'İ': "i\u0307", 'ŉ': "\u02bcn", 'ǰ': "j\u030c", 'ẖ': "h\u0331", 'ẗ': "t\u0308",
	'ẘ': "w\u030a", 'ẙ': "y\u030a", 'ẚ': "a\u02be", 'ﬀ': "ff", 'ﬁ': "fi", 'ﬂ': "fl", 'ﬃ': "ffi", 'ﬄ': "ffl",
	'ﬅ': "st", 'ﬆ': "st",
}

type globToken struct {
	star   bool
	negate bool
	ranges [][2]rune
}

func (t globToken) holds(r rune) bool {
	for _, span := range t.ranges {
		if r >= span[0] && r <= span[1] {
			return !t.negate
		}
	}
	return t.negate
}

// fnmatch is Python's fnmatchcase: `*` crosses slashes and the whole name must
// match.
func fnmatch(name, pattern string) bool {
	text, tokens := []rune(name), globTokens(pattern)
	i, t, star, resume := 0, 0, -1, 0
	for i < len(text) {
		switch {
		case t < len(tokens) && tokens[t].star:
			star, resume = t, i
			t++
		case t < len(tokens) && tokens[t].holds(text[i]):
			i++
			t++
		case star >= 0:
			resume++
			i, t = resume, star+1
		default:
			return false
		}
	}
	for t < len(tokens) && tokens[t].star {
		t++
	}
	return t == len(tokens)
}

func globTokens(pattern string) []globToken {
	var tokens []globToken
	runes := []rune(pattern)
	for i := 0; i < len(runes); {
		r := runes[i]
		i++
		switch r {
		case '*':
			tokens = append(tokens, globToken{star: true})
		case '?':
			tokens = append(tokens, globToken{negate: true})
		case '[':
			end := i
			if end < len(runes) && runes[end] == '!' {
				end++
			}
			if end < len(runes) && runes[end] == ']' {
				end++
			}
			for end < len(runes) && runes[end] != ']' {
				end++
			}
			if end >= len(runes) {
				tokens = append(tokens, globToken{ranges: [][2]rune{{'[', '['}}})
				continue
			}
			tokens = append(tokens, bracketToken(runes[i:end]))
			i = end + 1
		default:
			tokens = append(tokens, globToken{ranges: [][2]rune{{r, r}}})
		}
	}
	return tokens
}

// bracketToken reads the inside of `[...]`: a leading `!` negates, `a-z` is a
// range, and a range that runs backwards holds nothing.
func bracketToken(inside []rune) globToken {
	var token globToken
	if len(inside) > 1 && inside[0] == '!' {
		token.negate = true
		inside = inside[1:]
	}
	for i := 0; i < len(inside); {
		if i+2 < len(inside) && inside[i+1] == '-' {
			if inside[i] <= inside[i+2] {
				token.ranges = append(token.ranges, [2]rune{inside[i], inside[i+2]})
			}
			i += 3
			continue
		}
		token.ranges = append(token.ranges, [2]rune{inside[i], inside[i]})
		i++
	}
	return token
}

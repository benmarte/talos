package router

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// ── options ──────────────────────────────────────────────────────────────────

// BudgetCheck is `pipeline-budget.sh check --issue <N>`: its exit code and
// stdout. Exit 1 is an exceeded budget. An error is a check that did not run.
type BudgetCheck func(ctx context.Context, issue int) (exitCode int, stdout string, err error)

// Criteria judges a spec. The router has no opinion of its own about one.
type Criteria interface {
	// SpecUsable is `pipeline-criteria.sh spec-usable [--no-mapping] <issue>
	// [<document>]`: 0 usable, 4 unusable. doc is nil when the caller has not
	// asked for evidence; the check then reads the issue itself.
	SpecUsable(ctx context.Context, issue int, doc []byte, noMapping bool) (exitCode int, stdout string, err error)
	// SpecCheck is `pipeline-criteria.sh spec-check` on the text of a spec.
	SpecCheck(ctx context.Context, body string) (exitCode int, stdout string, err error)
}

// RouteOptions is what one decision needs besides the state and the policy. The
// zero value starts nothing new: MaxParallel is 0.
type RouteOptions struct {
	// Issue pins the decision to one issue; 0 walks the PRs and the queue.
	Issue int

	// Leased holds the issues other runs hold a lease of, MaxParallel is
	// issues.max_parallel.
	Leased      []int
	MaxParallel int
	// Deferred holds the issues whose provider or runner cannot take them now.
	Deferred []int

	LabelFilter string   // issues.label_filter; empty is pipeline:ready
	SkipLabels  []string // issues.skip_labels and issues.findings_label

	// Roles replaces the policy's issue role switches when it is not nil.
	Roles []string
	// PMSkip is roles.pm_skip_when_spec_present. A nil Criteria finds no spec
	// usable, so the PM runs.
	PMSkip   bool
	Criteria Criteria

	// RiskAreas is pipeline.risk_areas; empty switches the threat stage off.
	RiskAreas []string
	// HighRiskFirst breaks ties between ready issues by their risk.
	HighRiskFirst bool

	// DesignApproval is design.approval: "pm", "owner", or none. The provider
	// must then answer view-issue --spec with the design comments, the label
	// events and the identity; a gate that misses one stays closed.
	DesignApproval string
	// BaseTree is the committed base branch. The PM's gate needs it to check
	// that a UI design cites an existing component.
	BaseTree fs.FS
	// DesignSynced holds the issues whose request note and labels the driver
	// brought in line since this decision began (see DesignSync).
	DesignSynced []int

	// Budget is asked before a fix round; nil has no limit. BudgetStrict is
	// TALOS_BUDGET_STRICT=1.
	Budget       BudgetCheck
	BudgetStrict bool

	// Slots is the free capacity by resource (provider, inference, cpu, memory,
	// ci) after the load there is. nil is unrestricted; see ParseSlots.
	Slots map[string]int

	CI *CIRun

	// Evidence keeps what the answer rests on, for the driver to compare or
	// reuse under the issue's lease.
	Evidence bool
	// Explain receives the reasons of the scheduling, one line at a time.
	Explain func(string)
}

func (o *RouteOptions) explain(format string, args ...any) {
	if o.Explain != nil {
		o.Explain("schedule " + fmt.Sprintf(format, args...))
	}
}

// Evidence is what a decision read.
type Evidence struct {
	Specs         map[int][]byte // the view-issue --spec documents
	DesignGates   map[int]string // the DesignGate.Key of each issue the owner's gate judged
	DesignMembers map[int]string // for a batch lead: one `<member> <key>` line per member
	SpecDeclined  []int          // the PM runs again on these, to repair an unusable spec
	Bodies        map[int]string // the body of each issue document read while routing
}

// Result is one decision. Stop is nil when there is an action.
type Result struct {
	Action   Action
	Stop     *Stop
	Evidence Evidence
	// Due is the CI wait the action rests on. Confirm it once the issue's lease
	// is held (CIRun.Confirm).
	Due *CIWait
}

// String is the machine line of the decision.
func (r Result) String() string {
	if r.Stop != nil {
		return r.Stop.String()
	}
	return r.Action.String()
}

// Resolved is what the configuration alone does not say.
type Resolved struct {
	Me         string // the operator's login while claiming is on
	PRDraft    bool   // the effective pr.draft (pipeline-draft-check.sh resolve)
	ReadyGate  string // the effective pr.ready_gate
	QueueCI    string // the effective merge.queue_ci
	BaseBranch string // used when base_branch is not set; "main" when empty too
	Issue      int    // scopes the collect to one issue when not 0
	Summary    bool   // a state summary, which shows the sprint
}

// CollectOptionsFromLookup reads the rest of the collect's options.
func CollectOptionsFromLookup(get Lookup, r Resolved) (CollectOptions, error) {
	policy, err := PolicyFromLookup(get)
	if err != nil {
		return CollectOptions{}, err
	}
	o := CollectOptions{
		Policy: policy, Me: r.Me, PRDraft: r.PRDraft, ReadyGate: r.ReadyGate, QueueCI: r.QueueCI,
		MergeAuto:      strings.ToLower(lookupText(get, "merge.auto", "true")) != "false",
		RequiredChecks: strip(lookupText(get, "merge.required_checks", "")) != "",
		TalosLabels:    DefaultTalosLabels(), BranchPrefixes: DefaultBranchPrefixes(),
		BaseBranch: cmp.Or(lookupText(get, "base_branch", ""), r.BaseBranch, "main"),
		Scoped:     r.Issue != 0, Issue: r.Issue,
		PreferSprint: strings.ToLower(lookupText(get, "issues.prefer_current_sprint", "false")) == "true",
	}
	o.Sprint = !o.Scoped && (o.PreferSprint || r.Summary) &&
		strings.ToLower(lookupText(get, "board.enabled", "true")) != "false" && lookupText(get, "board.project_number", "") != ""
	return o, nil
}

// RouteOptionsFromLookup reads the options of a decision that are configuration.
// An issues.max_parallel that is no number, and a design.approval that nothing
// can hold, are a *Stop.
func RouteOptionsFromLookup(get Lookup) (RouteOptions, error) {
	o := RouteOptions{
		LabelFilter:    lookupText(get, "issues.label_filter", ReadyLabel),
		SkipLabels:     lookupList(get, "issues.skip_labels", BlockedLabel, "wontfix"),
		PMSkip:         strings.ToLower(lookupText(get, "roles.pm_skip_when_spec_present", "true")) == "true",
		RiskAreas:      lookupList(get, "pipeline.risk_areas"),
		DesignApproval: lookupText(get, "design.approval", "none"),
	}
	if l := lookupText(get, "issues.findings_label", "talos:findings"); l != "" {
		o.SkipLabels = append(o.SkipLabels, l)
	}
	n, err := strconv.Atoi(strip(cmp.Or(lookupText(get, "issues.max_parallel", "1"), "1")))
	if err != nil {
		return o, &Stop{Reason: StopStateUnavailable}
	}
	o.MaxParallel = n
	invalid := &Stop{Reason: StopConfigInvalid, Detail: "bad-condition:" + StageDesigner}
	switch o.DesignApproval {
	case "", "none", "pm":
	case "owner":
		// A plan file has no accounts and no label history to prove a decision.
		if lookupText(get, "vcs.provider", "") == "file" || lookupText(get, "vcs.tracker", "") == "file" {
			return o, invalid
		}
	default:
		return o, invalid
	}
	return o, nil
}

func lookupText(get Lookup, key, fallback string) string {
	v, ok := get(key)
	if !ok || v == nil {
		return fallback
	}
	if list, isList := toStrings(v); isList {
		return strings.Join(list, "\n")
	}
	return fmt.Sprint(v)
}

func lookupList(get Lookup, key string, fallback ...string) []string {
	v, ok := get(key)
	if !ok || v == nil {
		return fallback
	}
	if list, isList := toStrings(v); isList {
		return slices.Clone(list)
	}
	return strings.Split(fmt.Sprint(v), "\n")
}

// ParseIssue reads an issue number given as text; anything else is StopUsage.
func ParseIssue(s string) (int, error) {
	if n, err := strconv.Atoi(s); err == nil && n > 0 && s[0] != '+' {
		return n, nil
	}
	return 0, &Stop{Reason: StopUsage}
}

// ── resources ────────────────────────────────────────────────────────────────

var resources = []string{"provider", "inference", "cpu", "memory", "ci"}

// ParseSlots reads TALOS_RESOURCE_SLOTS, a JSON object such as
// {"provider":2,"ci":0}. Capacity that cannot be read is a *Stop, never
// unrestricted.
func ParseSlots(raw string) (map[string]int, error) {
	invalid := &Stop{Reason: StopStateUnavailable}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, invalid
	}
	slots := map[string]int{}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, invalid
		}
		name, _ := key.(string)
		value, err := dec.Token()
		if err != nil {
			return nil, invalid
		}
		n, ok := asInt(value)
		if _, twice := slots[name]; twice || !ok {
			return nil, invalid
		}
		slots[name] = n
	}
	if _, err := dec.Token(); err != nil {
		return nil, invalid
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, invalid
	}
	if _, err := ResourceLimit(slots); err != nil {
		return nil, err
	}
	return slots, nil
}

// ResourceLimit is the first exhausted resource in a fixed order, or "". nil
// slots are unrestricted; an empty map, an unknown name or a negative number is
// a *Stop.
func ResourceLimit(slots map[string]int) (string, error) {
	if slots == nil {
		return "", nil
	}
	if len(slots) == 0 {
		return "", &Stop{Reason: StopStateUnavailable}
	}
	for name, n := range slots {
		if n < 0 || !slices.Contains(resources, name) {
			return "", &Stop{Reason: StopStateUnavailable}
		}
	}
	for _, name := range resources {
		if n, known := slots[name]; known && n == 0 {
			return name, nil
		}
	}
	return "", nil
}

func (o *RouteOptions) limit() (string, error) {
	if o.Slots == nil {
		return "", nil
	}
	limit, err := ResourceLimit(o.Slots)
	if err != nil {
		o.explain("resources=invalid")
		return "", err
	}
	o.explain("resources=%s", cmp.Or(limit, "available"))
	return limit, nil
}

func resourceWait(limit string) Action {
	return Action{Kind: Wait, Reason: WaitCap, Hint: "resource:" + limit}
}

// admit withholds an action that needs capacity there is none of. Even a merge
// or a hand-off can become a developer dispatch on a changed spec.
func admit(a Action, limit string) Action {
	if limit != "" && (a.Kind == Dispatch || a.Kind == Merge || a.waits(WaitDraft, WaitHumanMerge)) {
		return resourceWait(limit)
	}
	return a
}

func (o *RouteOptions) capWait() Action {
	o.explain("lanes=full")
	held := slices.Clone(o.Leased)
	slices.Sort(held)
	return Action{Kind: Wait, Reason: WaitCap, Held: slices.Compact(held)}
}

// ── the PR side ──────────────────────────────────────────────────────────────

func personWait(reason string, issue, pr int, on, hint string) Action {
	return Action{Kind: Wait, Reason: reason, Issue: issue, PR: pr, On: on, Hint: hint}
}

func blockedOn(s *State, issue, pr int) string {
	return onWord(slices.Contains(s.Blocked, Mark{"PR", pr}), slices.Contains(s.Blocked, Mark{"issue", issue}))
}

var stageWordRE = regexp.MustCompile(`\A[a-z-]+\z`)

// StageAction is the action of a PR at its stage. A stage this version does not
// know is a *Stop, never a guess. So is a stage the policy (when not nil) has
// switched off since the collect.
func StageAction(p PR, s *State, policy *StagePolicy) (Action, error) {
	at := func(a Action) (Action, error) {
		a.PR, a.Issue = p.N, p.Issue
		return a, nil
	}
	if slices.Contains(prStages, p.Stage) {
		if policy != nil && !policy.Enabled[p.Stage] {
			return Action{}, &Stop{Reason: StopStateUnavailable}
		}
		return at(Action{Kind: Dispatch, Stage: p.Stage})
	}
	switch p.Stage {
	case PRMerge:
		return at(Action{Kind: Merge})
	case PRReady:
		return at(Action{Kind: Wait, Reason: WaitDraft})
	case PRCI:
		if p.CI != nil && (p.CI.Gate == "qa" || p.CI.Gate == "qa-pending") {
			a := Action{Kind: Wait, Reason: WaitCIPending}
			if p.CI.Repeat { // no sleep of this run ends it
				a.Hint = HintCIRepeat
			}
			return at(a)
		}
		a := Action{Kind: Wait, Reason: WaitCI, Checks: p.Checks}
		if p.CheckState == "unread" {
			a.CheckState = "unread"
		} else if p.CheckState == "missing" && shaRE.MatchString(p.Head) {
			a.CheckState, a.CheckHead = "missing", p.Head
		}
		return at(a)
	case PRHumanMerge:
		return at(Action{Kind: Wait, Reason: WaitHumanMerge})
	case PRBlocked:
		return personWait(WaitBlocked, p.Issue, p.N, blockedOn(s, p.Issue, p.N), ""), nil
	case PRUnverified:
		return personWait(WaitBlocked, p.Issue, p.N, "", "draft-unread"), nil
	}
	name := "unknown"
	if stageWordRE.MatchString(p.Stage) {
		name = p.Stage
	}
	return Action{}, &Stop{Reason: StopUnsupportedVerb, Verb: name}
}

// ownersOn is the owner entries on objects of kind ("pr" or "issue") by number.
// An entry with no kind may be on either, so it counts for both.
func ownersOn(s *State, kind string) map[int]OwnerEntry {
	out := map[int]OwnerEntry{}
	for _, o := range s.Owners {
		if o.Kind == "" || o.Kind == kind {
			out[o.N] = o
		}
	}
	return out
}

// answeredPRs is the owner-flagged PRs whose question has its reply. Such a PR
// no longer waits for the owner, unless its issue is parked on its own spec.
func answeredPRs(s *State) map[int]bool {
	entries := ownersOn(s, "pr")
	out := map[int]bool{}
	for _, p := range s.PRs {
		if p.Owner && entries[p.N].Status == "answered" && !slices.Contains(s.SpecParked, p.Issue) {
			out[p.N] = true
		}
	}
	return out
}

// answeredAction sends the developer on: it continues from the owner's reply.
func answeredAction(p PR) Action {
	return Action{Kind: Dispatch, Stage: StageDeveloper, PR: p.N, Issue: p.Issue}
}

// duplicateStop stops on the lowest issue with several open pipeline PRs, or on
// the named one alone.
func duplicateStop(s *State, issue int) error {
	duplicates := s.Duplicates
	if duplicates == nil {
		var pairs []Duplicate
		for _, p := range s.PRs {
			if p.N > 0 && p.Issue > 0 {
				pairs = append(pairs, Duplicate{Issue: p.Issue, PRs: []int{p.N}})
			}
		}
		duplicates = duplicatePRs(pairs)
	}
	for _, d := range duplicates {
		if issue == 0 || issue == d.Issue {
			return &Stop{Reason: StopDuplicatePR, Issue: d.Issue, PRs: d.PRs}
		}
	}
	return nil
}

// PRDecision is the PR side's answer.
type PRDecision struct {
	// Action is nil when no PR answers. With IssueSide it is the answer of the
	// lowest passed-over PR, for when the issue side has nothing to start.
	Action    *Action
	PR        PR
	IssueSide bool // the issue side decides first
}

// Lines is the machine form: an action line, `issue-side`, or both.
func (d PRDecision) Lines() []string {
	var out []string
	if d.IssueSide {
		out = append(out, "issue-side")
	}
	if d.Action != nil {
		out = append(out, d.Action.String())
	}
	return out
}

// pickPR is the lowest PR that answers. Below the cap a PR whose issue another
// run leases is passed over, and so is a parked one. At the cap nothing is, as
// whatever came next would be one issue more than the cap. A PR whose CI wait
// repeats is over for this run and is named only when it is all there is.
func pickPR(s *State, policy *StagePolicy, o *RouteOptions) (PRDecision, error) {
	if err := duplicateStop(s, 0); err != nil {
		return PRDecision{}, err
	}
	answered := answeredPRs(s)
	var prs []PR
	for _, p := range s.PRs {
		if !slices.Contains(o.Deferred, p.Issue) && (!p.Owner || answered[p.N]) {
			prs = append(prs, p)
		}
	}
	if len(prs) == 0 {
		return PRDecision{IssueSide: true}, nil
	}
	slices.SortStableFunc(prs, func(a, b PR) int { return a.N - b.N })
	busy := map[int]bool{}
	for _, n := range o.Leased {
		busy[n] = true
	}
	room := len(busy) < o.MaxParallel
	repeats := func(p PR) bool { return p.CI != nil && p.CI.Repeat }
	free := slices.IndexFunc(prs, func(p PR) bool {
		parked := slices.Contains(parkedStages, p.Stage) && !p.HandoffDue && !answered[p.N]
		return !repeats(p) && !(room && (busy[p.Issue] || parked))
	})
	at := free
	if at < 0 {
		at = max(slices.IndexFunc(prs, func(p PR) bool { return !repeats(p) }), 0)
	}
	p := prs[at]
	a := answeredAction(p)
	if !answered[p.N] {
		var err error
		if a, err = StageAction(p, s, policy); err != nil {
			return PRDecision{}, err
		}
	}
	// A wait starts nothing and is kept; the draft wait leases the issue and
	// goes on to qa, so it is not.
	if !room && !busy[p.Issue] && (a.Kind != Wait || a.Reason == WaitDraft) {
		a = o.capWait()
	}
	return PRDecision{Action: &a, PR: p, IssueSide: free < 0}, nil
}

func prSide(s *State, policy *StagePolicy, o *RouteOptions) (d PRDecision, limit string, err error) {
	if d, err = pickPR(s, policy, o); err != nil {
		return PRDecision{}, "", err
	}
	if limit, err = o.limit(); err != nil || d.Action == nil {
		return d, limit, err
	}
	admitted := admit(*d.Action, limit)
	if limit == "ci" && !reflect.DeepEqual(admitted, *d.Action) && len(s.Inflight) > 0 {
		d.IssueSide = true // a stage before the developer may still run
	}
	d.Action = &admitted
	return d, limit, nil
}

// PRSide is the PR half of the decision. It reads nothing; the error is a *Stop.
// Pass the state through ApplyCIWaits first when CI waits are kept.
func PRSide(s *State, policy *StagePolicy, o RouteOptions) (PRDecision, error) {
	d, _, err := prSide(s, policy, &o)
	return d, err
}

// ── the order of the issues ──────────────────────────────────────────────────

// PickOrder is the one order of the issue side: the current sprint when it is
// preferred, then priority, in flight before ready, and the issue number. Ready
// issues of one priority keep the order they were collected in.
func PickOrder(s *State, inflight, ready []int) []int {
	var out []int
	add := func(n int) error {
		out = append(out, n)
		return nil
	}
	_ = pickOrder(s, inflight, ready, nil, nil, add) // add never fails
	return out
}

// pickOrder visits the issues in that order, the ready ones another run leases
// after all others. rank may reorder ready issues that are otherwise tied; it is
// asked only when the walk gets to them.
func pickOrder(s *State, inflight, ready []int, busy map[int]bool, rank func([]int) error, visit func(int) error) error {
	flight, position := map[int]bool{}, map[int]int{}
	for _, n := range inflight {
		flight[n] = true
	}
	for i, n := range ready {
		position[n] = i
	}
	group := func(n int) [4]int {
		var g [4]int
		if !flight[n] && busy[n] {
			g[0] = 1
		}
		if s.Sprint == nil || !s.Sprint.Prefer || !slices.Contains(s.Sprint.Current, n) {
			g[1] = 1
		}
		g[2] = 3
		if p, ok := s.Priority[n]; ok && p >= 0 && p <= 2 {
			g[2] = p
		}
		if !flight[n] {
			g[3] = 1
		}
		return g
	}
	place := func(n int) int {
		if flight[n] {
			return n
		}
		return position[n]
	}
	order := slices.Sorted(maps.Keys(flight))
	for _, n := range ready {
		if !flight[n] && !slices.Contains(order, n) {
			order = append(order, n)
		}
	}
	slices.SortStableFunc(order, func(a, b int) int {
		x, y := group(a), group(b)
		return cmp.Or(slices.Compare(x[:], y[:]), place(a)-place(b))
	})
	for len(order) > 0 {
		g := group(order[0])
		end := 1
		for end < len(order) && group(order[end]) == g {
			end++
		}
		tied := slices.Clone(order[:end])
		order = order[end:]
		if g[3] == 1 && len(tied) > 1 && rank != nil {
			if err := rank(tied); err != nil {
				return err
			}
		}
		for _, n := range tied {
			if err := visit(n); err != nil {
				return err
			}
		}
	}
	return nil
}

// ── the issue side ───────────────────────────────────────────────────────────

// Router decides over a collected state.
type Router struct {
	Policy  *StagePolicy // nil: DefaultPolicy
	Reads   *Reads
	Options RouteOptions
}

// Next is `talos.sh next` without its lease: both sides over one state and one
// policy. A pinned issue bypasses the PR walk. When the issue walk only waits,
// the first passed-over PR still answers. The error is a cancelled context or a
// wrong set of options; everything else is in the Result.
func (r *Router) Next(ctx context.Context, s *State) (Result, error) {
	return r.decide(ctx, s, r.Options.Issue == 0)
}

// IssueSide is the issue half alone.
func (r *Router) IssueSide(ctx context.Context, s *State) (Result, error) {
	return r.decide(ctx, s, false)
}

func (r *Router) decide(ctx context.Context, s *State, prs bool) (Result, error) {
	o := r.Options
	policy := r.Policy
	if policy == nil {
		policy = DefaultPolicy()
	}
	if o.Roles != nil {
		if err := CheckRoles(o.Roles, true); err != nil {
			return settle(err)
		}
	}
	s, due, err := ApplyCIWaits(s, o.CI, false)
	if err != nil {
		return settle(err)
	}
	var fallback *Action
	var limit string
	if prs {
		d, l, err := prSide(s, policy, &o)
		if err != nil {
			return settle(err)
		}
		limit = l
		if !d.IssueSide {
			return withDue(Result{Action: *d.Action}, due), nil
		}
		fallback = d.Action
	} else {
		if limit, err = o.limit(); err != nil {
			return settle(err)
		}
		if o.Issue == 0 {
			if err := duplicateStop(s, 0); err != nil {
				return settle(err)
			}
		}
	}
	ph, cancel := r.Reads.begin(ctx)
	defer cancel()
	w := newWalker(ph, s, policy, &o, limit, fallback)
	if w.reviewDesign && o.BaseTree == nil {
		return Result{}, errors.New("router: design.approval pm needs RouteOptions.BaseTree")
	}
	result, err := settle(w.run())
	result.Evidence = w.evidence
	return withDue(result, due), err
}

func withDue(r Result, due map[int]CIWait) Result {
	a := r.Action
	if r.Stop == nil && (a.Kind == Merge || (a.Kind == Dispatch && a.Stage == StageQA)) {
		if w, ok := due[a.PR]; ok {
			r.Due = &w
		}
	}
	return r
}

// final carries the one answer out of the walk; passed carries a wait that is
// not the answer yet, while the walk tries other candidates.
type final struct{ a Action }
type passed struct{ a Action }

func (f *final) Error() string  { return f.a.String() }
func (p *passed) Error() string { return p.a.String() }

func settle(err error) (Result, error) {
	var f *final
	if errors.As(err, &f) {
		return Result{Action: f.a}, nil
	}
	if stop := StopFor(err); stop != nil {
		return Result{Stop: stop}, nil
	}
	if err == nil {
		err = errors.New("router: the walk gave no answer")
	}
	return Result{}, err
}

type docKey struct {
	n    string
	spec bool
}

type walker struct {
	p        *phase
	s        *State
	policy   *StagePolicy
	o        *RouteOptions
	limit    string  // the exhausted resource, or ""
	fallback *Action // the passed-over PR's answer, or nil

	order        []string // the issue stages in effect
	reviewDesign bool
	ownerDesign  bool
	riskAreas    []string

	queued, held             map[int]bool
	theirs, unassigned       map[int]bool
	prOwner, issueOwner      map[int]OwnerEntry
	asked                    map[int]bool // the issues with an open question of their own
	answered                 map[int]bool // PRs
	prIssues                 map[int]bool
	blockedPRs, blockedIssue map[int]bool
	parkedIssues             map[int]bool

	// people are the issues that wait for a person; they hold no other issue.
	people      map[int]bool
	needsPerson bool
	found       map[int]bool // the ones the walk itself meets
	// far and unsure are questions that may be on a PR past the collect's line
	// cap. Its issue would look like work nobody started, so ownerWait holds.
	far, unsure map[int]bool
	ownerWait   bool

	docs     map[docKey]object // successful view-issue reads, once per decision
	evidence Evidence

	walking        bool
	busy, flight   map[int]bool
	ready          []int
	busyFiles      []Footprint
	busyFilesRead  bool
	capacityKnown  bool
	free           int
	resumeDeferred bool
	depBlocked     bool
	batchedWait    bool
	designBlocked  int            // the lowest issue whose design gate is blocked
	designWaits    map[int]Action // the owner gate's waits the walk met
	readyWait      *Action        // the wait that ends the ready walk
	newBlock       *Action        // the first ready candidate a person took since the collect
}

func newWalker(p *phase, s *State, policy *StagePolicy, o *RouteOptions, limit string, fallback *Action) *walker {
	w := &walker{
		p: p, s: s, policy: policy, o: o, limit: limit, fallback: fallback,
		order:  policy.Order(issueStages, o.Roles),
		queued: setOf(s.Queued), held: setOf(s.Held), unassigned: setOf(s.Unassigned), theirs: map[int]bool{},
		prOwner: ownersOn(s, "pr"), issueOwner: ownersOn(s, "issue"), asked: map[int]bool{}, answered: answeredPRs(s),
		prIssues: map[int]bool{}, blockedPRs: map[int]bool{}, blockedIssue: map[int]bool{}, parkedIssues: map[int]bool{},
		people: map[int]bool{}, found: map[int]bool{}, far: map[int]bool{}, unsure: map[int]bool{},
		docs: map[docKey]object{}, designWaits: map[int]Action{}, busy: setOf(o.Leased), flight: map[int]bool{},
	}
	w.reviewDesign = o.DesignApproval == "pm" && slices.Contains(w.order, StageDesigner)
	// The owner's gate holds every design, whoever wrote it: also with the
	// designer off.
	w.ownerDesign = o.DesignApproval == "owner"
	for _, a := range o.RiskAreas {
		if a = strings.ToLower(strip(a)); a != "" {
			w.riskAreas = append(w.riskAreas, a)
		}
	}
	for _, t := range s.Theirs {
		w.theirs[t.Issue] = true
	}
	for n, e := range w.issueOwner {
		if e.Status != "answered" {
			w.asked[n] = true
		}
	}
	for _, m := range s.Blocked {
		if m.Kind == "PR" {
			w.blockedPRs[m.N] = true
		} else {
			w.blockedIssue[m.N] = true
			w.people[m.N] = true
		}
	}
	w.needsPerson = len(s.Blocked) > 0 || len(s.Owners) > 0
	issueOf := map[int]int{}
	for _, p := range s.PRs {
		issueOf[p.N] = p.Issue
		w.prIssues[p.Issue] = true
		w.needsPerson = w.needsPerson || p.Owner || p.Stage == PRBlocked
		if p.Stage == PRBlocked || (p.Owner && !w.answered[p.N]) {
			w.people[p.Issue] = true
		}
		if p.Owner || slices.Contains(parkedStages, p.Stage) {
			w.parkedIssues[p.Issue] = true
		}
	}
	for n := range w.blockedPRs {
		if _, listed := issueOf[n]; !listed {
			w.far[n] = true
		}
	}
	for n, e := range w.prOwner {
		issue, listed := issueOf[n]
		switch {
		case listed && !w.answered[n]:
			w.people[issue] = true
		case !listed && e.Kind != "":
			w.far[n] = true
		case !listed && !w.prIssues[n] && !w.queued[n] && !w.blockedIssue[n]:
			w.unsure[n] = true
		}
	}
	for n, e := range w.issueOwner {
		if _, listed := issueOf[n]; e.Kind != "" || !listed {
			w.people[n] = true
		}
	}
	w.ownerWait = s.PRTotal > len(s.PRs) && len(w.far)+len(w.unsure) > 0
	return w
}

func setOf(ns []int) map[int]bool {
	out := map[int]bool{}
	for _, n := range ns {
		out[n] = true
	}
	return out
}

func lowest(ns map[int]bool) int {
	if len(ns) == 0 {
		return 0
	}
	return slices.Min(slices.Collect(maps.Keys(ns)))
}

// ── answers and reads ──

// say gives an answer. It always returns an error value: the caller returns it.
func (w *walker) say(a Action) error {
	if a.Kind == Wait {
		if w.walking {
			return &passed{a}
		}
		// No issue can start: the first parked or leased PR answers. A repeated
		// CI wait does not hide a wait that others can still end.
		if w.fallback != nil && !(w.fallback.Hint == HintCIRepeat && a.waits(WaitCap, WaitBlocked, WaitOwner)) {
			a = *w.fallback
		}
		if w.o.Issue == 0 && a.waits(WaitBlocked, WaitOwner) {
			rest := maps.Clone(w.people)
			maps.Copy(rest, w.found)
			delete(rest, a.Issue)
			a.Also = slices.Sorted(maps.Keys(rest))
		}
	}
	return &final{a}
}

func (w *walker) wait(reason, hint string) error {
	return w.say(Action{Kind: Wait, Reason: reason, Hint: hint})
}

// personLine is the owner wait of a walk with nothing to start: the lowest issue
// that waits for a person, else a blocked PR of no issue the state holds.
func (w *walker) personLine() Action {
	if len(w.people) == 0 {
		far := maps.Clone(w.far)
		maps.Copy(far, w.blockedPRs)
		pr := lowest(far)
		return personWait(WaitOwner, 0, pr, onWord(pr != 0, false), "")
	}
	n := lowest(w.people)
	for _, p := range w.s.PRs {
		if p.Issue == n && p.Owner {
			return w.askedLine(p)
		}
		if p.Issue == n && p.Stage == PRBlocked {
			return personWait(WaitOwner, n, p.N, blockedOn(w.s, n, p.N), "")
		}
	}
	// Past the line cap the number may be a PR's: then nothing says where it is.
	return personWait(WaitOwner, n, 0, onWord(false, !(w.ownerWait && w.unsure[n])), "")
}

// askedLine is the owner wait of an owner-flagged PR. One whose question has its
// reply waits only for the block on its spec-parked issue. One whose reply has
// an author nobody could check is not known to need a person.
func (w *walker) askedLine(p PR) Action {
	e, ok := w.prOwner[p.N]
	if !ok {
		e = w.issueOwner[p.Issue]
	}
	if e.Status == "answered" && slices.Contains(w.s.SpecParked, p.Issue) {
		return personWait(WaitOwner, p.Issue, p.N, "issue", "spec-unusable")
	}
	if e.Status == "unverified" {
		return personWait(WaitOwner, p.Issue, p.N, "", "reply-unread")
	}
	return personWait(WaitOwner, p.Issue, p.N, p.OwnerOn, "")
}

func (w *walker) vcs(verb string, args ...string) (reply, error) {
	r, err := w.p.run(verb, args...)
	var dead *notRunError
	if errors.As(err, &dead) {
		return reply{}, &Stop{Reason: StopStateUnavailable}
	}
	if err != nil {
		return reply{}, err
	}
	if r.code == rateLimitedCode {
		return reply{}, &Stop{Reason: StopRateLimited, Reset: rateLimitReset(r.err)}
	}
	return r, nil
}

// refused is the Stop of a verb that failed: the provider lacks it, or it could
// not be read.
func refused(verb string, r reply) *Stop {
	if unsupportedRE.MatchString(r.err) {
		return &Stop{Reason: StopUnsupportedVerb, Verb: verb}
	}
	return &Stop{Reason: StopStateUnavailable}
}

// document reads an issue once per decision. For a dependency an unreadable
// issue is (nil, nil): the caller fails closed on it.
func (w *walker) document(n string, spec, dependency bool) (object, error) {
	key := docKey{n, spec}
	if d, ok := w.docs[key]; ok {
		return d, nil
	}
	args := []string{n}
	if spec {
		args = append(args, "--spec")
	}
	r, err := w.vcs("view-issue", args...)
	if err != nil {
		return nil, err
	}
	if r.code != 0 {
		stop := refused("view-issue", r)
		if dependency && stop.Reason != StopUnsupportedVerb {
			return nil, nil
		}
		return nil, stop
	}
	d, err := parseDoc([]byte(r.out))
	if err != nil {
		if dependency {
			return nil, nil
		}
		return nil, &Stop{Reason: StopStateUnavailable}
	}
	if w.o.Evidence {
		if number, err := strconv.Atoi(n); err == nil {
			if body := text(d["body"]); body != "" {
				if w.evidence.Bodies == nil {
					w.evidence.Bodies = map[int]string{}
				}
				w.evidence.Bodies[number] = body
			}
		}
	}
	if spec && w.o.Evidence {
		if w.evidence.Specs == nil {
			w.evidence.Specs = map[int][]byte{}
		}
		if number, err := strconv.Atoi(n); err == nil {
			w.evidence.Specs[number] = []byte(r.out)
		}
	}
	w.docs[key] = d
	return d, nil
}

func (w *walker) spec(n int) (object, error) { return w.document(strconv.Itoa(n), true, false) }

func (w *walker) viewIssue(n int) (Labels, string, error) {
	d, err := w.document(strconv.Itoa(n), false, false)
	if err != nil {
		return nil, "", err
	}
	return labelSet(d), text(d["body"]), nil
}

// expectedFiles is nil when the issue cannot be read: a preference of order
// never fails the walk.
func (w *walker) expectedFiles(n int) (*Footprint, error) {
	var stop *Stop
	labels, body, err := w.viewIssue(n)
	if errors.As(err, &stop) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	f := &Footprint{Files: filesList(body)}
	if len(f.Files) == 0 {
		d, err := w.spec(n)
		if err != nil && !errors.As(err, &stop) {
			return nil, err
		}
		if err == nil { // the area labels can still inform the order
			f.Files = filesList(latestSpec(d))
		}
	}
	for _, l := range slices.Sorted(maps.Keys(labels)) {
		if strings.HasPrefix(l, "area:") {
			f.Areas = append(f.Areas, l)
		}
	}
	return f, nil
}

// riskSignal is a preference only: never a condition, an approval or a waiver.
func (w *walker) riskSignal(f *Footprint) string {
	if f == nil {
		return "unknown"
	}
	if slices.ContainsFunc(f.Files, isMigration) {
		return "migration"
	}
	names := func(s string) bool {
		s = strings.ToLower(s)
		return slices.ContainsFunc(w.riskAreas, func(a string) bool { return strings.Contains(s, a) })
	}
	if slices.ContainsFunc(f.Files, names) {
		return "path"
	}
	if slices.ContainsFunc(f.Areas, func(l string) bool { return names(strings.TrimPrefix(l, "area:")) }) {
		return "area"
	}
	return "none"
}

// ── the owner ──

func (w *walker) askOwner(n int) error {
	q := cmp.Or(w.issueOwner[n].Question, "the pipeline needs an owner decision on this issue")
	return w.say(Action{Kind: AskOwner, Issue: n, Question: q})
}

// ownerState is what an issue's owner answers before any label does. nil means
// that the issue is the operator's and nothing is asked.
func (w *walker) ownerState(n int) error {
	if w.theirs[n] {
		return w.wait(WaitTheirs, "")
	}
	if w.unassigned[n] {
		return w.wait(WaitUnassigned, "claim:"+strconv.Itoa(n))
	}
	if _, open := w.issueOwner[n]; open || w.held[n] {
		return w.askOwner(n)
	}
	// Its open PR is the PR side's: an owner-flagged one waits, or goes on from
	// the reply. Only a PR of this issue is ever consulted.
	var waiting, replied *PR
	for i := range w.s.PRs {
		p := &w.s.PRs[i]
		if p.Issue != n || !p.Owner {
			continue
		}
		if waiting == nil || p.N < waiting.N {
			waiting = p
		}
		if w.answered[p.N] && (replied == nil || p.N < replied.N) {
			replied = p
		}
	}
	if replied != nil {
		return w.say(admit(answeredAction(*replied), w.limit))
	}
	if waiting != nil {
		return w.say(w.askedLine(*waiting))
	}
	return nil
}

// ── the fix round and the spec stages ──

// fixRoundGate asks the budget, then the attempt ceilings. It records nothing.
func (w *walker) fixRoundGate(n int) error {
	if w.o.Budget != nil {
		code, out, err := w.o.Budget(w.p.ctx, n)
		if err != nil {
			if parentErr := w.p.parent.Err(); parentErr != nil {
				return parentErr
			}
			return &Stop{Reason: StopStateUnavailable}
		}
		if code == 1 && (strings.HasPrefix(out, "talos:budget exceeded ") || !w.o.BudgetStrict) {
			return &Stop{Reason: StopBudgetExceeded}
		}
		if code != 0 && w.o.BudgetStrict {
			return &Stop{Reason: StopStateUnavailable}
		}
	}
	r, err := w.vcs("check-attempt", strconv.Itoa(n))
	if err != nil || r.code == 0 {
		return err
	}
	stop := refused("check-attempt", r)
	switch {
	case stop.Reason == StopUnsupportedVerb || r.code != 1:
		return stop
	case strings.Contains(r.err, "max_total_dispatches"):
		return &Stop{Reason: StopMaxTotalDispatches}
	case strings.Contains(r.err, "max_fix_attempts"):
		return &Stop{Reason: StopMaxFixAttempts}
	}
	return &Stop{Reason: StopRecordFailed}
}

// stageRan: is the issue's latest attempt record this stage's run on this spec?
func (w *walker) stageRan(n int, stage, key string) (bool, error) {
	r, err := w.vcs("read-attempt", strconv.Itoa(n))
	if err != nil {
		return false, err
	}
	if r.code != 0 {
		return false, refused("read-attempt", r)
	}
	ran := regexp.MustCompile(`(?m)^stage=` + stage + ` count=[0-9]+ total=[0-9]+(?: conflicts=[0-9]+)? key=` + regexp.QuoteMeta(key) + `$`)
	return ran.MatchString(r.out), nil
}

// needsDesign: a designer that already ran on this spec is never sent on it
// again; that stops design-unresolved.
func (w *walker) needsDesign(n int) (bool, error) {
	d, err := w.spec(n)
	if err != nil {
		return false, err
	}
	key := sectionKey(designRE, d)
	if key == "" {
		return false, nil
	}
	ran, err := w.stageRan(n, StageDesigner, key)
	if err != nil {
		return false, err
	}
	if ran {
		return false, &Stop{Reason: StopDesignUnresolved, Issue: n}
	}
	return true, nil
}

// needsThreat: the issue names a risk area and its spec has no threat model yet.
func (w *walker) needsThreat(n int) (bool, error) {
	if len(w.riskAreas) == 0 {
		return false, nil
	}
	d, err := w.spec(n)
	if err != nil {
		return false, err
	}
	key := sectionKey(threatModelRE, d)
	if key == "" {
		return false, nil
	}
	all := strings.ToLower(text(d["title"]) + "\n" + text(d["body"]) + "\n" + latestSpec(d))
	if !slices.ContainsFunc(w.riskAreas, func(a string) bool { return strings.Contains(all, a) }) {
		return false, nil
	}
	ran, err := w.stageRan(n, StageThreat, key)
	if err != nil {
		return false, err
	}
	if ran {
		return false, &Stop{Reason: StopThreatUnresolved, Issue: n}
	}
	return true, nil
}

// blockedDesign is the answer of a design gate nobody can pass yet.
const blockedDesign = "blocked"

// pmDesignStage is the stage the PM's gate asks for: "" releases the issue. Only
// a PM approval clears it; a Design heading alone proves nothing.
func (w *walker) pmDesignStage(n int, labels Labels) (string, error) {
	if !w.policy.Enabled[StagePM] || !slices.Contains(w.order, StagePM) || !w.policy.Matches(StagePM, labels, true) {
		return blockedDesign, nil
	}
	d, err := w.spec(n)
	if err != nil {
		return "", err
	}
	g, err := checkedPMGate(d, w.o.BaseTree)
	if err != nil {
		return "", &Stop{Reason: StopStateUnavailable}
	}
	switch g.State {
	case DesignApproved:
		return "", nil
	case DesignAwaitsReview:
		return StagePM, nil
	case DesignHasChanges:
		return StageDesigner, nil
	case DesignMissing:
		if need, err := w.needsDesign(n); err != nil || need {
			return StageDesigner, err
		}
	}
	return blockedDesign, nil
}

// The owner-gate waits that no person has to end.
var designRetryHints = []string{"design-sync", "design-events-unread", "design-identity", "design-changed"}

// ownerDesignStage is the owner's gate, read only: a stage ("" releases the
// issue), or a wait that holds it. A request note or label that is out of date
// ends the pass with DesignSync.
func (w *walker) ownerDesignStage(n int, labels Labels) (stage string, hold *Action, err error) {
	d, err := w.spec(n)
	if err != nil {
		return "", nil, err
	}
	g := ownerGate(d)
	if w.o.Evidence {
		if w.evidence.DesignGates == nil {
			w.evidence.DesignGates = map[int]string{}
		}
		w.evidence.DesignGates[n] = g.Key()
	}
	designer := slices.Contains(w.order, StageDesigner) && w.policy.Matches(StageDesigner, labels, true)
	hint := g.Hint
	switch g.State {
	case DesignApproved:
		return "", nil, nil
	case DesignMissing:
		if !designer {
			return "", nil, nil
		}
		need, err := w.needsDesign(n)
		if err != nil || !need {
			return "", nil, err
		}
		return StageDesigner, nil, nil
	case DesignHasChanges:
		if designer {
			return StageDesigner, nil, nil
		}
		hint = "design-disabled"
	case DesignOutOfSync:
		if !slices.Contains(w.o.DesignSynced, n) {
			return "", nil, w.say(Action{Kind: DesignSync, Issue: n})
		}
		hint = "design-sync"
	case DesignWaiting:
	default:
		return blockedDesign, nil, nil
	}
	a := personWait(WaitOwner, n, 0, onWord(false, !slices.Contains(designRetryHints, hint)), hint)
	return "", &a, nil
}

var memberRE = regexp.MustCompile(`\A[1-9][0-9]*\z`)

// memberDesignWait is the wait that keeps a batch lead from the developer, or
// nil. A member is never routed while its lead is open, so nobody would ask for
// the review of a design of its own. A failed read is never "no design".
func (w *walker) memberDesignWait(n int) (*Action, error) {
	r, err := w.vcs("batch-members", strconv.Itoa(n))
	if err != nil {
		return nil, err
	}
	hold := func(on, hint string) (*Action, error) {
		a := personWait(WaitOwner, n, 0, on, hint)
		return &a, nil
	}
	var members []string
	for _, l := range strings.Split(r.out, "\n") {
		if l == "" {
			continue
		}
		if !memberRE.MatchString(l) {
			return hold("", "design-members-unread")
		}
		members = append(members, l)
	}
	if r.code != 0 {
		return hold("", "design-members-unread")
	}
	rows, unread, held := "", "", ""
	for _, m := range members {
		d, err := w.document(m, true, true)
		if err != nil {
			return nil, err
		}
		if d == nil {
			unread = cmp.Or(unread, m)
			continue
		}
		g := ownerGate(d)
		rows += m + " " + g.Key() + "\n"
		if g.Hint == "design-events-unread" {
			unread = cmp.Or(unread, m)
		} else if g.State != DesignApproved && g.State != DesignMissing {
			held = cmp.Or(held, m)
		}
	}
	if held != "" {
		return hold("issue", "design-member:"+held)
	}
	if unread != "" {
		return hold("", "design-member-unread:"+unread)
	}
	if w.o.Evidence {
		if w.evidence.DesignMembers == nil {
			w.evidence.DesignMembers = map[int]string{}
		}
		w.evidence.DesignMembers[n] = rows
	}
	return nil, nil
}

// holdDesign answers a wait of the owner's gate. In the walk it holds only this
// issue.
func (w *walker) holdDesign(n int, a Action) error {
	if !w.walking {
		return w.say(a)
	}
	w.designWaits[n] = a
	if a.On != "" {
		w.found[n] = true
	}
	return nil
}

// specReady is roles.pm_skip_when_spec_present: there is a spec, and it is
// usable. Any other answer sends the PM.
func (w *walker) specReady(n int) (bool, error) {
	r, err := w.vcs("has-spec", strconv.Itoa(n))
	if err != nil {
		return false, err
	}
	if r.code != 0 {
		stop := refused("has-spec", r)
		if stop.Reason == StopUnsupportedVerb || r.code != 1 {
			return false, stop
		}
		return false, nil
	}
	labels, _, err := w.viewIssue(n)
	if err != nil {
		return false, err
	}
	// Without qa only the faults of the Tests: line are moot.
	noMapping := !(w.policy.Enabled[StageQA] && w.policy.Matches(StageQA, labels, true))
	if w.o.Criteria == nil {
		return false, nil
	}
	var doc []byte
	if w.o.Evidence {
		if _, err := w.spec(n); err != nil {
			return false, err
		}
		doc = w.evidence.Specs[n]
	}
	code, _, err := w.o.Criteria.SpecUsable(w.p.ctx, n, doc, noMapping)
	if err != nil {
		if parentErr := w.p.parent.Err(); parentErr != nil {
			return false, parentErr
		}
		if w.p.ctx.Err() != nil {
			return false, &timeoutError{verb: "spec-usable"}
		}
		return false, nil
	}
	if code == 4 && w.o.Evidence { // an unusable spec, not a failed check
		w.evidence.SpecDeclined = append(w.evidence.SpecDeclined, n)
	}
	return code == 0, nil
}

// ── the stage of one issue ──

// route walks the declared order once. Labels decide which stages are still
// eligible; conditions and role switches never advance the labels themselves.
func (w *walker) route(n int, labels Labels) error {
	if labels[BlockedLabel] {
		pr := 0
		for _, p := range w.s.PRs {
			if p.Issue == n && (pr == 0 || p.N < pr) {
				pr = p.N
			}
		}
		return w.say(personWait(WaitBlocked, n, pr, onWord(w.blockedPRs[pr], true), ""))
	}
	dev, confirmed := labels[DevLabel], labels[ConfirmedLabel]
	if !dev && !confirmed && !labels[ReadyLabel] {
		managed := false
		for l := range labels {
			managed = managed || strings.HasPrefix(l, "pipeline:")
		}
		if !w.walking && !managed {
			return w.wait(WaitNone, "add-label:"+ReadyLabel)
		}
		return w.wait(WaitNone, "")
	}

	fix := w.prIssues[n]
	pmDue := !fix && w.reviewDesign && w.policy.Matches(StageDesigner, labels, true)
	ownerDue := !fix && w.ownerDesign
	for _, stage := range w.order {
		// An open PR never goes back through the spec stages. A developer
		// dispatch there is a fix round and must pass the attempt ceilings.
		if fix && stage != StageDeveloper {
			continue
		}
		if dev && slices.Contains([]string{StageValidator, StagePlanner, StagePM}, stage) {
			continue
		}
		if confirmed && stage == StageValidator {
			continue
		}
		if !w.policy.Matches(stage, labels, true) {
			continue
		}
		if stage == StagePlanner && !labels["epic"] {
			continue
		}
		if stage == StagePM && w.o.PMSkip {
			ready, err := w.specReady(n)
			if err != nil {
				return err
			}
			if ready {
				continue
			}
		}
		// A custom order may put the developer first: the gate is resolved once,
		// at the first applicable design or implementation stage.
		shape := ""
		gated := (pmDue && (stage == StageDesigner || stage == StageDeveloper)) ||
			(ownerDue && (stage == StageDesigner || stage == StageThreat || stage == StageDeveloper))
		if gated {
			var next string
			var hold *Action
			var err error
			if ownerDue {
				next, hold, err = w.ownerDesignStage(n, labels)
			} else {
				next, err = w.pmDesignStage(n, labels)
			}
			if err != nil {
				return err
			}
			pmDue, ownerDue = false, false
			if hold != nil {
				return w.holdDesign(n, *hold)
			}
			if next == blockedDesign {
				if w.walking { // it holds only this issue
					if w.designBlocked == 0 || n < w.designBlocked {
						w.designBlocked = n
					}
					w.found[n] = true
					return nil
				}
				return w.say(personWait(WaitBlocked, n, 0, "issue", HintDesign))
			}
			if next != "" {
				stage = next
			} else if stage == StageDesigner {
				continue
			}
			if next == StagePM {
				shape = "design-review"
			}
		} else if stage == StageDesigner {
			if w.ownerDesign { // the owner's gate has answered for it already
				continue
			}
			need, err := w.needsDesign(n)
			if err != nil {
				return err
			}
			if !need {
				continue
			}
		}
		if stage == StageThreat {
			need, err := w.needsThreat(n)
			if err != nil {
				return err
			}
			if !need {
				continue
			}
		}
		if w.limit != "" {
			// Only CI can be exhausted here, and only on a resume: the developer
			// may push a branch or open a PR, which starts it.
			if stage == StageDeveloper {
				w.resumeDeferred = true
				return w.say(resourceWait(w.limit))
			}
			w.o.explain("issue=%d resume=pre-developer", n)
		}
		if stage == StageDeveloper && w.ownerDesign && !fix {
			hold, err := w.memberDesignWait(n)
			if err != nil {
				return err
			}
			if hold != nil {
				return w.holdDesign(n, *hold)
			}
		}
		if fix {
			if err := w.fixRoundGate(n); err != nil {
				return err
			}
		}
		return w.say(Action{Kind: Dispatch, Stage: stage, Shape: shape, Issue: n})
	}
	return w.wait(WaitNone, "")
}

// ── the gates of a candidate ──

// isOpen fails closed: an issue that cannot be read counts as open.
func (w *walker) isOpen(n string) (bool, error) {
	d, err := w.document(n, false, true)
	if err != nil || d == nil {
		return true, err
	}
	return !slices.Contains([]string{"closed", "done", "removed"}, strings.ToLower(text(d["state"]))), nil
}

// depGated: a `Depends on: #<N>` line whose issue is still open.
func (w *walker) depGated(body string) (bool, error) {
	for _, m := range dependsRE.FindAllStringSubmatch(body, -1) {
		if open, err := w.isOpen(m[1]); err != nil || open {
			return open, err
		}
	}
	return false, nil
}

// batched: a member of a batch rides its lead's branch and PR while the lead is
// open.
func (w *walker) batched(body string) (bool, error) {
	m := batchedRE.FindStringSubmatch(body)
	if m == nil {
		return false, nil
	}
	return w.isOpen(m[1])
}

// adopt resumes an issue's open PR at its own stage. nil means there is none.
func (w *walker) adopt(n int) error {
	var mine *PR
	for i := range w.s.PRs {
		if p := &w.s.PRs[i]; p.Issue == n && !p.Owner && (mine == nil || p.N < mine.N) {
			mine = p
		}
	}
	if mine == nil {
		return nil
	}
	a, err := StageAction(*mine, w.s, w.policy)
	if err != nil {
		return err
	}
	return w.say(admit(a, w.limit))
}

// routeNamed is the pinned issue, and each in-flight candidate of the walk.
func (w *walker) routeNamed(n int) error {
	if err := w.ownerState(n); err != nil {
		return err
	}
	if w.queued[n] {
		if err := w.adopt(n); err != nil {
			return err
		}
		if !w.busy[n] && w.capacity() <= 0 {
			return w.say(w.o.capWait())
		}
	}
	if w.limit != "" && (w.limit != "ci" || w.queued[n] || w.prIssues[n]) {
		if err := w.adopt(n); err != nil {
			return err
		}
		return w.say(resourceWait(w.limit))
	}
	labels, body, err := w.viewIssue(n)
	if err != nil {
		return err
	}
	// Some trackers list questions only on PRs: the live label still protects
	// an issue that is past ready.
	if labels[NeedsOwnerLabel] {
		return w.say(personWait(WaitOwner, n, 0, "issue", ""))
	}
	member, err := w.batched(body)
	if err != nil {
		return err
	}
	if member {
		return w.wait(WaitBatched, "")
	}
	// The developer leaves its issue with no pipeline label once the PR is open:
	// the PR owns the work. Only its own label keeps the fix-round routing.
	if !labels[DevLabel] {
		if err := w.adopt(n); err != nil {
			return err
		}
	}
	// Still ready but not queued: the collect's filter or cap skipped it.
	if !w.queued[n] && labels[ReadyLabel] {
		return w.wait(WaitNone, "")
	}
	return w.route(n, labels)
}

// ── the walk ──

// pick finds the candidates. Neither list holds the issue of a parked PR unless
// another run leases it. A held issue answers first.
func (w *walker) pick() error {
	if len(w.held) > 0 {
		return w.askOwner(lowest(w.held))
	}
	parked := func(n int) bool {
		return (w.parkedIssues[n] && !w.busy[n]) || slices.Contains(w.o.Deferred, n)
	}
	for _, n := range w.s.Inflight {
		if !parked(n) {
			w.flight[n] = true
		}
	}
	for _, n := range w.s.Queued {
		if !w.blockedIssue[n] && !w.asked[n] && !w.flight[n] && !parked(n) {
			w.ready = append(w.ready, n)
		}
	}
	return nil
}

// rankReady orders only the next tie: an issue that overlaps work in progress
// goes last, then, when asked for, the risky ones go first.
func (w *walker) rankReady(tied []int) error {
	if w.readyWait != nil {
		return nil
	}
	if !w.busyFilesRead {
		w.busyFilesRead = true
		active := maps.Clone(w.flight)
		maps.Copy(active, w.busy)
		for _, n := range slices.Sorted(maps.Keys(active)) {
			f, err := w.expectedFiles(n)
			if err != nil {
				return err
			}
			if f != nil {
				w.busyFiles = append(w.busyFiles, *f)
			}
		}
	}
	weight := map[int]int{}
	for _, n := range tied {
		f, err := w.expectedFiles(n)
		if err != nil {
			return err
		}
		if f != nil && slices.ContainsFunc(w.busyFiles, f.Overlaps) {
			w.o.explain("issue=%d overlap=demoted", n)
			weight[n] += 2
		}
		if w.o.HighRiskFirst {
			signal := w.riskSignal(f)
			w.o.explain("issue=%d risk=%s", n, signal)
			if signal == "none" || signal == "unknown" {
				weight[n]++
			}
		}
	}
	slices.SortStableFunc(tied, func(a, b int) int { return weight[a] - weight[b] })
	return nil
}

// capacity is max-parallel less the leases other runs hold.
func (w *walker) capacity() int {
	w.capacityKnown = true
	w.free = w.o.MaxParallel - len(w.o.Leased)
	return w.free
}

// routeReady: a ready candidate passes every filter of the queue first.
func (w *walker) routeReady(n int) error {
	labels, body, err := w.viewIssue(n)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(w.o.SkipLabels, func(l string) bool { return labels[l] }) {
		return nil
	}
	if filter := cmp.Or(w.o.LabelFilter, ReadyLabel); filter != ReadyLabel && !labels[filter] {
		return nil
	}
	// A ready label left behind must neither restart the issue nor hold the
	// queue: the PR side owns its PR.
	if w.prIssues[n] && !labels[DevLabel] {
		return nil
	}
	member, err := w.batched(body)
	if err != nil {
		return err
	}
	if member {
		w.batchedWait = true
		return nil
	}
	if slices.Contains(w.order, StagePlanner) {
		gated, err := w.depGated(body)
		if err != nil {
			return err
		}
		if gated {
			w.depBlocked = true
			return nil
		}
	}
	if labels[NeedsOwnerLabel] {
		return w.say(personWait(WaitOwner, n, 0, "issue", ""))
	}
	return w.route(n, labels)
}

// visit tries one candidate. An in-flight one that waits, or that another run
// leases, is passed over. So is a ready one that a person took since the
// collect. Any other wait of a ready candidate ends the ready walk.
func (w *walker) visit(n int) error {
	var err error
	switch {
	case w.flight[n] && w.busy[n]:
		return nil
	case w.flight[n]:
		err = w.routeNamed(n)
	case w.readyWait != nil:
		return nil
	default:
		err = w.routeReady(n)
	}
	var pass *passed
	if !errors.As(err, &pass) {
		return err
	}
	if w.flight[n] {
		return nil
	}
	if pass.a.waits(WaitBlocked, WaitOwner) {
		w.found[n] = true
		if w.newBlock == nil {
			w.newBlock = &pass.a
		}
	} else {
		w.readyWait = &pass.a
	}
	return nil
}

func (w *walker) walk() error {
	// The cap and the owner wait hold new work, not a resume. When nothing can
	// start, no body or spec is read just to rank the queue.
	var ready []int
	if len(w.ready) > 0 && !w.ownerWait && w.capacity() > 0 && w.limit == "" {
		ready = w.ready
	}
	if w.limit != "" && w.limit != "ci" {
		for n := range w.flight {
			w.resumeDeferred = w.resumeDeferred || !w.busy[n]
		}
		return nil
	}
	var rank func([]int) error
	if len(ready) > 1 && (len(w.flight) > 0 || len(w.busy) > 0 || w.o.HighRiskFirst) {
		rank = w.rankReady
	}
	w.walking = true
	err := pickOrder(w.s, slices.Collect(maps.Keys(w.flight)), ready, w.busy, rank, w.visit)
	w.walking = false
	return err
}

// finish is the wait of a walk that started nothing.
func (w *walker) finish() error {
	idle := Action{Kind: Wait, Reason: WaitNone}
	if w.needsPerson {
		idle = w.personLine()
	}
	if w.designBlocked != 0 {
		idle = personWait(WaitBlocked, w.designBlocked, 0, "issue", HintDesign)
	} else if len(w.designWaits) > 0 && !w.needsPerson {
		// A design a person has to decide on is named before one that clears by
		// itself.
		waits := slices.Sorted(maps.Keys(w.designWaits))
		at := max(slices.IndexFunc(waits, func(n int) bool { return w.found[n] }), 0)
		idle = w.designWaits[waits[at]]
	}
	switch {
	case w.resumeDeferred:
		return w.say(resourceWait(w.limit))
	case w.ownerWait:
		return w.say(w.personLine())
	case len(w.ready) == 0:
		return w.say(idle)
	case w.capacityKnown && w.free <= 0:
		return w.say(w.o.capWait())
	case w.limit != "":
		return w.say(resourceWait(w.limit))
	case w.readyWait != nil:
		return w.say(*w.readyWait)
	case w.newBlock != nil:
		return w.say(*w.newBlock)
	case w.batchedWait:
		return w.wait(WaitBatched, "")
	case w.depBlocked:
		return w.wait(WaitDependency, "")
	}
	return w.say(idle)
}

func (w *walker) run() error {
	if n := w.o.Issue; n != 0 {
		if err := duplicateStop(w.s, n); err != nil {
			return err
		}
		return w.routeNamed(n)
	}
	if err := w.pick(); err != nil {
		return err
	}
	if err := w.walk(); err != nil {
		return err
	}
	return w.finish()
}

// ── where: the summary of a state ────────────────────────────────────────────

var (
	shortWordRE = regexp.MustCompile(`\A[a-z-]{1,20}\z`)
	loginRE     = regexp.MustCompile(`\A[A-Za-z0-9._@+\[\]-]{1,64}\z`)
)

func some(items []string, limit int) string {
	if len(items) > limit {
		items = append(slices.Clone(items[:limit]), fmt.Sprintf("+%d more", len(items)-limit))
	}
	return strings.Join(items, ", ")
}

func each[T any](items []T, format func(T) string) []string {
	out := make([]string, len(items))
	for i, x := range items {
		out[i] = format(x)
	}
	return out
}

func hash(n int) string { return "#" + strconv.Itoa(n) }

// Where is `state --summary`: three lines (in flight, waiting, next), then the
// items of other operators, the unassigned issues and the sprint's unroutable
// ones when there are any. It prints numbers, fixed words and checked logins,
// never a question or other free text. Pass the state through ApplyCIWaits with
// summary first when CI waits are kept.
func Where(s *State) []string {
	word := func(w string) string {
		if shortWordRE.MatchString(w) {
			return w
		}
		return "?"
	}
	login := func(l string) string {
		if loginRE.MatchString(l) {
			return l
		}
		return "?"
	}
	d, err := pickPR(s, nil, &RouteOptions{MaxParallel: 1})
	named := err == nil && d.Action != nil && !d.PR.Owner // an answered owner PR is not named here

	prs := slices.Clone(s.PRs)
	slices.SortStableFunc(prs, func(a, b PR) int { return a.N - b.N })
	var at, ci []string
	for _, p := range prs {
		if p.Stage == PRCI && p.CI != nil { // a recorded CI wait
			if len(ci) < 4 {
				ci = append(ci, fmt.Sprintf("CI PR #%d (#%d) %ds", p.N, p.Issue, p.CI.Seconds))
			}
			continue
		}
		stage := p.Stage
		if !shortWordRE.MatchString(stage) {
			stage = "unknown"
		}
		at = append(at, fmt.Sprintf("PR #%d (#%d) at %s", p.N, p.Issue, stage))
	}
	var parts []string
	if len(at) > 0 {
		parts = append(parts, some(at, 4))
	}
	if len(s.Inflight) > 0 {
		label := "issue "
		if len(s.Inflight) > 1 {
			label = "issues "
		}
		parts = append(parts, label+some(each(s.Inflight, hash), 5))
	}
	out := []string{"in flight: " + cmp.Or(strings.Join(parts, "; "), "nothing")}

	var waiting []string
	if len(s.Blocked) > 0 {
		waiting = append(waiting, "blocked "+some(each(s.Blocked, func(m Mark) string {
			if m.Kind == "PR" {
				return "PR " + hash(m.N)
			}
			return "issue " + hash(m.N)
		}), 5))
	}
	asked := slices.Clone(s.Held)
	for _, o := range s.Owners {
		asked = append(asked, o.N)
	}
	slices.Sort(asked)
	asked = slices.Compact(asked)
	if len(asked) > 0 {
		waiting = append(waiting, "owner "+some(each(asked, hash), 5))
	}
	waiting = append(waiting, ci...)
	out = append(out, "waiting: "+cmp.Or(strings.Join(waiting, "; "), "nothing"))

	// The issue an untargeted decision works first: one order over both lists.
	free := slices.DeleteFunc(slices.Clone(s.Queued), func(n int) bool { return slices.Contains(s.Held, n) })
	order := PickOrder(s, s.Inflight, free)
	next := "nothing queued"
	switch {
	case named && d.Action.Kind == Dispatch:
		next = fmt.Sprintf("dispatch %s on PR #%d (#%d)", word(d.Action.Stage), d.PR.N, d.PR.Issue)
	case named && d.Action.Kind == Merge:
		next = fmt.Sprintf("merge PR #%d (#%d)", d.PR.N, d.PR.Issue)
	case named && d.Action.Kind == Wait:
		next = fmt.Sprintf("wait (%s) on PR #%d (#%d)", word(d.Action.Reason), d.PR.N, d.PR.Issue)
	case len(order) > 0 && slices.Contains(s.Inflight, order[0]):
		next = "continue issue " + hash(order[0])
	case len(order) > 0:
		next = "start issue " + hash(order[0])
	case len(asked) > 0:
		next = "waiting on the owner"
	}
	out = append(out, "next: "+next)

	theirs := map[int]string{}
	for _, t := range s.Theirs {
		if _, listed := theirs[t.Issue]; !listed && t.Issue != 0 {
			theirs[t.Issue] = login(t.Owner)
		}
	}
	if len(theirs) > 0 {
		out = append(out, "theirs: "+some(each(slices.Sorted(maps.Keys(theirs)), func(n int) string {
			return hash(n) + " (@" + theirs[n] + ")"
		}), 5))
	}
	nobody := slices.Clone(s.Unassigned)
	slices.Sort(nobody)
	if nobody = slices.Compact(nobody); len(nobody) > 0 {
		out = append(out, "unassigned: "+some(each(nobody, hash), 5))
	}
	if s.Sprint != nil && len(s.Sprint.Unroutable) > 0 {
		out = append(out, "sprint: "+some(each(s.Sprint.Unroutable, func(u Unroutable) string {
			var why []string
			if slices.Contains(u.Why, "theirs") {
				why = []string{"@" + login(u.Owner)}
			} else {
				if slices.Contains(u.Why, "unassigned") {
					why = append(why, "unassigned")
				}
				if slices.Contains(u.Why, "no-label") {
					why = append(why, "no label")
				}
			}
			return hash(u.N) + " (" + strings.Join(why, ", ") + ")"
		}), 5))
	}
	return out
}

// ── the combined triage and specification pilot ──────────────────────────────

var (
	pathBreakRE  = regexp.MustCompile("[" + pySpace + "`'\"(),]+")
	unmappedRE   = regexp.MustCompile(`\Aspec-usable: BLOCKED spec: (?:[1-9][0-9]* test criteria and no Tests: line|Tests: line refused \(.+\))\z`)
	openMappedRE = regexp.MustCompile(`\Aspec-check: refused (?:tests-line-open|criterion-multi-file): `)
)

// PilotTriage says whether the validator of an issue may also be offered to
// write its spec. It never decides that a stage can be skipped, and any doubt or
// failed read is false. auto is true when nobody vouched for the issue by
// number. The error is only a cancelled context.
func (r *Router) PilotTriage(ctx context.Context, issue int, auto bool) (bool, error) {
	o, policy := &r.Options, r.Policy
	if policy == nil {
		policy = DefaultPolicy()
	}
	required := []string{StageValidator, StagePM, StageDeveloper, StageQA, StageReviewer}
	for _, s := range required {
		if !policy.Enabled[s] {
			return false, nil
		}
	}
	authors := slices.DeleteFunc(slices.Clone(policy.Stages), func(s string) bool { return !slices.Contains(required[:3], s) })
	if !slices.Equal(authors, required[:3]) || issue <= 0 || o.Criteria == nil {
		return false, nil
	}
	ph, cancel := r.Reads.begin(ctx)
	defer cancel()
	id := strconv.Itoa(issue)
	view, err := ph.optional("view-issue", id, "--spec")
	if err != nil || view.code != 0 {
		return false, err
	}
	doc, err := parseDoc([]byte(view.out))
	if err != nil {
		return false, nil
	}
	comments, isList := doc["comments"].([]any)
	title, body := text(doc["title"]), text(doc["body"])
	if !isList || len(comments) > 0 || !labelsReadable(doc) || strip(title) == "" || strip(body) == "" {
		return false, nil
	}
	labels := labelSet(doc)
	if !labels[ReadyLabel] || intersects(labels, Labels{"epic": true, "design": true, BlockedLabel: true, ConfirmedLabel: true, DevLabel: true}) ||
		batchedRE.MatchString(body) || (policy.Enabled[StageDesigner] && policy.Matches(StageDesigner, labels, true)) {
		return false, nil
	}
	all := title + "\n" + body
	for _, l := range slices.Sorted(maps.Keys(labels)) {
		if strings.HasPrefix(l, "epic:") || strings.HasPrefix(l, "design:") {
			return false, nil
		}
		all += "\n" + l
	}
	for _, s := range required {
		if !policy.Matches(s, labels, true) {
			return false, nil
		}
	}
	lower := strings.ToLower(all)
	for _, a := range o.RiskAreas {
		if a = strings.ToLower(strip(a)); a != "" && strings.Contains(lower, a) {
			return false, nil
		}
	}
	if auto {
		folded := casefold(all)
		if len(policy.AutoAreas) == 0 ||
			slices.ContainsFunc(policy.AutoAreas, func(a string) bool { return strings.Contains(folded, a) }) ||
			slices.ContainsFunc(pathBreakRE.Split(lower, -1), isMigration) {
			return false, nil
		}
	}
	spec, err := ph.optional("has-spec", id)
	if err != nil || spec.code != 0 {
		return false, err
	}
	members, err := ph.optional("batch-members", id)
	if err != nil || members.code != 0 || strip(members.out) != "" {
		return false, err
	}
	// A usable issue body is never replaced. Only a concrete refusal of its test
	// mapping, not a failed read, invites the validator to write the spec.
	code, reason, err := o.Criteria.SpecUsable(ph.ctx, issue, []byte(view.out), false)
	if err != nil {
		return false, ctx.Err()
	}
	if code != 0 {
		return code == 4 && unmappedRE.MatchString(strip(reason)), nil
	}
	code, reason, err = o.Criteria.SpecCheck(ph.ctx, body+"\n")
	if err != nil {
		return false, ctx.Err()
	}
	return code == 1 && openMappedRE.MatchString(reason), nil
}

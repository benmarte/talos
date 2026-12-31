// Package router decides what the Talos pipeline does next. It is the native
// port of scripts/pipeline-next.py at v0.29.0.
//
// Reading and deciding are separate. Reads.Collect reads the provider into a
// State. PRSide, Where, PickOrder and StageAction decide from typed inputs
// alone and read nothing. Router.IssueSide and Router.Next also decide from a
// State, and read the few issue documents a decision depends on through the
// same Client, in the order and number of v0.29.0.
//
// The package only reads the provider: a verb outside the fixed list of read
// verbs is refused before it reaches the Client. Its one local record is the CI
// wait of a pull request (CIStore), which the caller switches on.
package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Client runs one provider verb. A verb that exits non-zero returns an error
// that has ExitCode() int, together with whatever the verb wrote to stdout:
// check-approval-sha --stale-list answers on stdout with exit code 1.
//
// The router reads the verb's stderr from the error: from a Stderr() string or
// Stderr() []byte method when the error has one, else from Error().
type Client interface {
	Do(context.Context, string, []string, []byte) ([]byte, error)
}

// Lookup reads one resolved configuration key. ok is false for a key that is
// not set; the router then uses the v0.29.0 default. Lists and maps keep their
// shape: pipeline.stages is a list, pipeline.stage_when and roles.required_when
// are maps of lists.
type Lookup func(key string) (any, bool)

// The labels the router routes by.
const (
	BlockedLabel    = "pipeline:blocked"
	SpecParkLabel   = "pipeline:spec-unusable"
	ReadyLabel      = "pipeline:ready"
	DevLabel        = "pipeline:dev"
	ConfirmedLabel  = "pipeline:confirmed"
	NeedsOwnerLabel = "pipeline:needs-owner"
	ApprovedLabel   = "pipeline:approved"
)

// The stages a role runs. The first six are issue stages, the rest PR stages.
const (
	StageValidator   = "validator"
	StagePlanner     = "planner"
	StagePM          = "pm"
	StageDesigner    = "designer"
	StageThreat      = "threat"
	StageDeveloper   = "developer"
	StageQA          = "qa"
	StageDocs        = "docs"
	StageReviewer    = "reviewer"
	StageSecurity    = "security"
	StageAdversarial = "adversarial"
)

// The places a PR can stand at that no role runs.
const (
	PRBlocked    = "blocked"
	PRUnverified = "unverified"
	PRReady      = "ready"
	PRCI         = "ci"
	PRMerge      = "merge"
	PRHumanMerge = "human-merge"
)

var (
	issueStages = []string{StageValidator, StagePlanner, StagePM, StageDesigner, StageThreat, StageDeveloper}
	prStages    = []string{StageQA, StageDocs, StageReviewer, StageSecurity, StageAdversarial}
	flowDefault = slices.Concat(issueStages, prStages)
	// The roles roles.required_when may skip: qa and docs never are.
	reviewRoles = []string{StageReviewer, StageSecurity, StageAdversarial}
	// Risk areas, not a role switch, govern threat.
	untoggled = []string{StageDeveloper, StageThreat}
	// The names a stage list may never hold.
	gateNames = []string{PRMerge, PRReady, PRCI, PRHumanMerge, PRBlocked, PRUnverified}
	// A PR at one of these waits on someone else and holds no lane.
	parkedStages = []string{PRBlocked, PRUnverified, PRCI, PRHumanMerge}

	approvalLabel = map[string]string{
		StageQA: "qa:pass", StageDocs: "docs:done", StageReviewer: "review:approved",
		StageSecurity: "security:approved", StageAdversarial: "adversarial:approved",
	}
	priorityLabel = map[string]int{"p0": 0, "p1": 1, "p2": 2}

	// The role switches of the defaults table.
	roleDefault = map[string]bool{
		StageValidator: true, StagePM: true, StageQA: true, StageReviewer: true, StageSecurity: true, StageDocs: true,
		StageAdversarial: false, StagePlanner: false, StageDesigner: false,
		"fix_on_first_findings": false, "independent_risk": false,
	}
)

// ── actions ──────────────────────────────────────────────────────────────────

// ActionKind is what an Action asks the driver to do.
type ActionKind string

// The kinds of action. DesignSync asks the driver to bring the owner's design
// request and labels in line (see OwnerPlan) and to decide again with the issue
// in RouteOptions.DesignSynced; it is never an answer for a person.
const (
	Dispatch   ActionKind = "dispatch"
	Merge      ActionKind = "merge"
	Wait       ActionKind = "wait"
	AskOwner   ActionKind = "ask-owner"
	DesignSync ActionKind = "design-sync"
)

// The reasons of a Wait.
const (
	WaitNone        = "none"
	WaitCap         = "cap"
	WaitCI          = "ci"
	WaitCIPending   = "ci-pending"
	WaitDraft       = "draft"
	WaitHumanMerge  = "human-merge"
	WaitBlocked     = "blocked"
	WaitOwner       = "owner"
	WaitTheirs      = "theirs"
	WaitUnassigned  = "unassigned"
	WaitBatched     = "batched"
	WaitDependency  = "dependency"
	WaitRateLimited = "rate-limited"
	WaitLease       = "lease"
	WaitIdentity    = "identity-unavailable"
	WaitSpecUnread  = "spec-stamp-unread"
	WaitSpecFault   = "spec-unusable"
)

// Hints of a Wait that a driver compares with.
const (
	HintCIRepeat = "ci-repeat"
	HintDesign   = "design"
)

// Action is one machine answer. A zero field is absent from the line.
type Action struct {
	Kind       ActionKind
	Stage      string // the role of a Dispatch
	Shape      string // "design-review": the PM reviews a proposed design
	Reason     string // reason for a wait or a spec correction
	Fault      string // parser refusal slug, never the refused text
	Held       []int  // the leased issues that fill issues.max_parallel
	PR         int
	Issue      int
	RetryAfter int    // seconds
	Account    string // the marked or full provider account
	Until      string // end of the provider's quota mark
	Model      string // a model-specific mark
	Hint       string // what else has to change, or could not be read
	Question   string // provider text: String escapes it
	On         string // where a person has to act: pr, issue or both
	Also       []int  // the other issues of the walk that wait for a person
	CheckState string // "unread" or "missing" for a ci wait
	CheckHead  string // the commit a check is missing on
	Checks     string // the check names of a ci wait: provider text
}

func (a Action) waits(reasons ...string) bool {
	return a.Kind == Wait && slices.Contains(reasons, a.Reason)
}

// String is the machine line of v0.29.0, `action=<kind> key=value ...`, on one
// line whatever provider text it holds.
func (a Action) String() string {
	var b strings.Builder
	b.WriteString(string(a.Kind))
	put := func(key, value string) {
		if value != "" {
			b.WriteString(" " + key + "=" + value)
		}
	}
	number := func(key string, n int) {
		if n != 0 {
			put(key, strconv.Itoa(n))
		}
	}
	put("stage", a.Stage)
	put("shape", a.Shape)
	put("reason", a.Reason)
	put("fault", a.Fault)
	if a.waits(WaitBlocked, WaitOwner) {
		number("issue", a.Issue)
		number("pr", a.PR)
		put("on", a.On)
		put("hint", a.Hint)
		put("also", joinInts(a.Also))
		return "action=" + escapeValue(b.String())
	}
	put("held", joinInts(a.Held))
	if a.Kind == Dispatch && a.Stage == StagePM && a.Reason == "spec-repair" {
		number("resume", a.PR)
	} else {
		number("pr", a.PR)
	}
	if a.PR != 0 && a.Issue == 0 {
		put("issue", "0")
	}
	number("issue", a.Issue)
	if a.Reason == WaitLease {
		put("retry_after_s", strconv.Itoa(a.RetryAfter))
	} else {
		number("retry_after_s", a.RetryAfter)
	}
	put("account", a.Account)
	put("until", a.Until)
	put("model", a.Model)
	put("hint", a.Hint)
	put("question", a.Question)
	put("state", a.CheckState)
	put("head", a.CheckHead)
	put("checks", a.Checks)
	return "action=" + escapeValue(b.String())
}

// Ref is the playbook topic `talos.sh next` appends as ` ref=<topic>`, or "".
func (a Action) Ref() string {
	switch {
	case a.Kind == Dispatch && a.Stage == StagePlanner:
		return "planner"
	case a.Kind == Dispatch && a.Stage == StageAdversarial:
		return "adversarial"
	case a.waits(WaitDraft):
		return "draft-order"
	}
	return ""
}

func joinInts(ns []int) string {
	out := make([]string, len(ns))
	for i, n := range ns {
		out[i] = strconv.Itoa(n)
	}
	return strings.Join(out, ",")
}

const valueCap = 8192

// escapeValue is the output sanitiser of talos.sh: provider text can add no
// line, hide no character and fake no cut marker.
func escapeValue(s string) string {
	var b strings.Builder
	b.Grow(min(len(s), valueCap))
	count := 0
	for _, r := range s {
		count++
		if count > valueCap {
			break
		}
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r < 32 || (r >= 0x7f && r <= 0x9f):
			fmt.Fprintf(&b, `\x%02x`, r)
		case hiddenRune(r) && r < 0x10000:
			fmt.Fprintf(&b, `\u%04x`, r)
		case hiddenRune(r):
			fmt.Fprintf(&b, `\U%08x`, r)
		default:
			b.WriteRune(r)
		}
	}
	out := strings.ReplaceAll(b.String(), "[truncated]", `\x5btruncated]`)
	if count > valueCap {
		out += "[truncated]"
	}
	return out
}

func hiddenRune(r rune) bool {
	switch {
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r >= 0xe0000 && r <= 0xe007f, r >= 0x200b && r <= 0x200f:
		return true
	}
	switch r {
	case 0x061c, 0x2060, 0x00ad, 0x2028, 0x2029, 0xfeff:
		return true
	}
	return false
}

// ── stops ────────────────────────────────────────────────────────────────────

// StopReason is why the router gives no action.
type StopReason string

// The stop reasons.
const (
	StopStateUnavailable   StopReason = "state-unavailable"
	StopConfigInvalid      StopReason = "config-invalid"
	StopUsage              StopReason = "usage"
	StopUnsupportedVerb    StopReason = "unsupported-verb"
	StopRateLimited        StopReason = "rate-limited"
	StopDuplicatePR        StopReason = "duplicate-pr"
	StopBudgetExceeded     StopReason = "budget-exceeded"
	StopMaxFixAttempts     StopReason = "max-fix-attempts"
	StopMaxTotalDispatches StopReason = "max-total-dispatches"
	StopRecordFailed       StopReason = "record-failed"
	StopDesignUnresolved   StopReason = "design-unresolved"
	StopThreatUnresolved   StopReason = "threat-unresolved"
	StopContextBudget      StopReason = "context-budget"
	StopIdentityRefused    StopReason = "identity-refused"
	StopLabelFailed        StopReason = "label-failed"
	StopDesignSyncFailed   StopReason = "design-sync-failed"
)

// StopClass groups the stop reasons by what can end them.
type StopClass string

// The classes of failure.
const (
	ClassRetry    StopClass = "retry"    // the provider's rate limit: wait and decide again
	ClassState    StopClass = "state"    // something could not be read, so nothing was decided
	ClassConfig   StopClass = "config"   // the call or the configuration is wrong
	ClassProvider StopClass = "provider" // the provider or this version lacks a verb or stage
	ClassCeiling  StopClass = "ceiling"  // a budget or attempt limit is reached
	ClassPerson   StopClass = "person"   // two PRs of one issue, or a stage that ran without its result
)

// Stop is an answer that starts nothing. It is also the error value of the
// decision functions that have no other result.
type Stop struct {
	Reason StopReason
	Verb   string // the verb or stage of StopUnsupportedVerb
	Issue  int
	PRs    []int  // the PRs of StopDuplicatePR
	Reset  int64  // the epoch of StopRateLimited; 0 when the provider named none
	Size   int64  // current context size for StopContextBudget
	Budget int64  // configured context budget
	Detail string // `<read>:<cause>` or `<flow reason>:<stage>`
}

// String is the machine line, `stop reason=...`.
func (s *Stop) String() string {
	out := string(s.Reason)
	switch s.Reason {
	case StopUnsupportedVerb:
		out += ":" + s.Verb
	case StopRateLimited:
		out += " reset=" + strconv.FormatInt(s.Reset, 10)
	case StopContextBudget:
		out += " size=" + strconv.FormatInt(s.Size, 10) + " budget=" + strconv.FormatInt(s.Budget, 10)
	case StopIdentityRefused:
		out += " fix=issues.assignee"
	case StopDuplicatePR:
		out += " issue=" + strconv.Itoa(s.Issue) + " prs=" + joinInts(s.PRs)
	case StopDesignUnresolved, StopThreatUnresolved:
		out += " issue=" + strconv.Itoa(s.Issue)
	}
	if s.Detail != "" {
		out += " detail=" + s.Detail
	}
	return "stop reason=" + escapeValue(out)
}

func (s *Stop) Error() string { return s.String() }

// RateLimitStop decodes the provider's diagnostic for a read outside the
// router. Use the same reset parser and retry bounds as for router reads.
func RateLimitStop(diagnostic string) *Stop {
	return &Stop{Reason: StopRateLimited, Reset: rateLimitReset(diagnostic)}
}

// Class says what can end this stop.
func (s *Stop) Class() StopClass {
	switch s.Reason {
	case StopRateLimited:
		return ClassRetry
	case StopConfigInvalid, StopUsage, StopIdentityRefused:
		return ClassConfig
	case StopUnsupportedVerb:
		return ClassProvider
	case StopBudgetExceeded, StopContextBudget, StopMaxFixAttempts, StopMaxTotalDispatches:
		return ClassCeiling
	case StopDuplicatePR, StopDesignUnresolved, StopThreatUnresolved:
		return ClassPerson
	}
	return ClassState
}

// RetryAction is the wait `talos.sh next` answers for a rate limit at `now`
// (an epoch): the seconds to the reset, at least 1, and 60 with no reset.
func (s *Stop) RetryAction(now int64) (Action, bool) {
	if s.Reason != StopRateLimited {
		return Action{}, false
	}
	seconds := int64(60)
	if s.Reset != 0 {
		seconds = max(s.Reset-now, 1)
	}
	return Action{Kind: Wait, Reason: WaitRateLimited, RetryAfter: int(seconds)}, true
}

// StopFor is the Stop a failed read or an invalid flow ends a pass with. It
// returns nil for any other error, such as a cancelled context.
func StopFor(err error) *Stop {
	var stop *Stop
	var failed *CollectError
	var limited *RateLimited
	var flow *FlowError
	var late *timeoutError
	switch {
	case errors.As(err, &stop):
		return stop
	case errors.As(err, &limited):
		return &Stop{Reason: StopRateLimited, Reset: limited.Reset}
	case errors.As(err, &failed):
		return &Stop{Reason: StopStateUnavailable, Detail: failed.Detail()}
	case errors.As(err, &flow):
		return &Stop{Reason: StopConfigInvalid, Detail: flow.Reason + ":" + flow.Stage}
	case errors.As(err, &late):
		return &Stop{Reason: StopStateUnavailable}
	}
	return nil
}

// ── the state ────────────────────────────────────────────────────────────────

// PR is one open pipeline PR as the collect saw it.
type PR struct {
	N            int
	Issue        int
	Head         string
	Owner        bool   // the PR or its issue carries pipeline:needs-owner
	OwnerOn      string // where that label is: pr, issue or both
	Stage        string
	QAApplicable *bool // set only when pipeline.stage_when holds a qa condition
	CIExempt     bool  // the PR's QA does not wait for CI
	CheckState   string
	Checks       string
	Open         []string // the roles with no current approval on this head
	HandoffDue   bool     // a human-merge PR that was not handed off yet

	// Intake is the label of the spec stage the PR's issue still waits for, or
	// empty. Like CI it is never part of the state's JSON.
	Intake string

	// CI is the recorded CI wait that ApplyCIWaits put on this copy of the
	// state. It is never part of the state's JSON.
	CI *PRWait
}

// PRWait is a recorded CI wait as the decision sees it.
type PRWait struct {
	Due     int64
	Gate    string
	Parked  bool // the PR's stage was replaced by ci
	Seconds int64
	Repeat  bool
}

// Mark is a blocked object. Kind is "PR" or "issue".
type Mark struct {
	Kind string
	N    int
}

// OwnerEntry is one open question to the owner. Kind is "pr", "issue", or ""
// when the provider did not say; it then counts for both.
type OwnerEntry struct {
	N        int
	Kind     string
	Status   string // answered, unanswered or unverified
	Question string
}

// Foreign is an item of another operator. Kind is "issue" or "PR".
type Foreign struct {
	Kind  string
	N     int
	Issue int
	Owner string
}

// Unroutable is a sprint issue Talos cannot route, and why.
type Unroutable struct {
	N     int
	Why   []string // theirs; or unassigned and no-label
	Owner string
}

// Sprint is the current iteration of the board.
type Sprint struct {
	Current    []int
	Prefer     bool
	Unroutable []Unroutable
}

// Duplicate is an issue with more than one open pipeline PR.
type Duplicate struct {
	Issue int
	PRs   []int
}

// State is one collected snapshot of the provider.
type State struct {
	PRs      []PR
	PRTotal  int
	Ignored  int
	Blocked  []Mark
	Queued   []int
	Held     []int
	Inflight []int
	Owners   []OwnerEntry
	// OwnersUnsupported is a provider that cannot list owner questions: the
	// state's `owners` is then null, not an empty list.
	OwnersUnsupported bool
	Capped            []string
	Priority          map[int]int // 0, 1 or 2 for each queued or in-flight issue with a p-label
	SpecParked        []int
	SpecUnblocked     []int
	// Scoped is true when only issue Scope's own PRs were looked up.
	Scoped bool
	Scope  int
	// Duplicates is set only when the collect did not look up every PR.
	Duplicates []Duplicate
	Me         string // the operator while claiming is on, else ""
	Theirs     []Foreign
	Unassigned []int
	Sprint     *Sprint
}

// JSON is the state in the bytes v0.29.0 prints: the same keys, in the same
// order, with the same spacing.
func (s *State) JSON() []byte {
	var b bytes.Buffer
	b.WriteString(`{"prs": [`)
	for i, p := range s.PRs {
		comma(&b, i)
		p.writeJSON(&b)
	}
	fmt.Fprintf(&b, `], "pr_total": %d, "ignored": %d, "blocked": [`, s.PRTotal, s.Ignored)
	for i, m := range s.Blocked {
		comma(&b, i)
		fmt.Fprintf(&b, `[%s, %d]`, quoteJSON(m.Kind, true), m.N)
	}
	fmt.Fprintf(&b, `], "queued": %s, "held": %s, "inflight": %s, "owners": `, intsJSON(s.Queued), intsJSON(s.Held), intsJSON(s.Inflight))
	if s.OwnersUnsupported {
		b.WriteString("null")
	} else {
		b.WriteByte('[')
		for i, o := range s.Owners {
			comma(&b, i)
			fmt.Fprintf(&b, `{"n": %d`, o.N)
			if o.Kind != "" {
				b.WriteString(`, "kind": ` + quoteJSON(o.Kind, true))
			}
			fmt.Fprintf(&b, `, "status": %s, "question": %s}`, quoteJSON(o.Status, true), quoteJSON(o.Question, true))
		}
		b.WriteByte(']')
	}
	b.WriteString(`, "capped": ` + stringsJSON(s.Capped) + `, "priority": {`)
	for i, n := range s.priorityOrder() {
		comma(&b, i)
		fmt.Fprintf(&b, `"%d": %d`, n, s.Priority[n])
	}
	b.WriteByte('}')
	if len(s.SpecParked) > 0 {
		b.WriteString(`, "spec_parked": ` + intsJSON(s.SpecParked))
	}
	if len(s.SpecUnblocked) > 0 {
		b.WriteString(`, "spec_unblocked": ` + intsJSON(s.SpecUnblocked))
	}
	if s.Scoped {
		fmt.Fprintf(&b, `, "scope": %d`, s.Scope)
	}
	if len(s.Duplicates) > 0 {
		b.WriteString(`, "duplicate_prs": [`)
		for i, d := range s.Duplicates {
			comma(&b, i)
			fmt.Fprintf(&b, `[%d, %s]`, d.Issue, intsJSON(d.PRs))
		}
		b.WriteByte(']')
	}
	if s.Me != "" {
		b.WriteString(`, "me": ` + quoteJSON(s.Me, true) + `, "theirs": [`)
		for i, t := range s.Theirs {
			comma(&b, i)
			fmt.Fprintf(&b, `{"kind": %s, "n": %d, "issue": %d, "owner": %s}`, quoteJSON(t.Kind, true), t.N, t.Issue, quoteJSON(t.Owner, true))
		}
		b.WriteString(`], "unassigned": ` + intsJSON(s.Unassigned))
	}
	if s.Sprint != nil {
		fmt.Fprintf(&b, `, "sprint": {"current": %s, "prefer": %t, "unroutable": [`, intsJSON(s.Sprint.Current), s.Sprint.Prefer)
		for i, u := range s.Sprint.Unroutable {
			comma(&b, i)
			fmt.Fprintf(&b, `{"n": %d, "why": %s`, u.N, stringsJSON(u.Why))
			if u.Owner != "" {
				b.WriteString(`, "owner": ` + quoteJSON(u.Owner, true))
			}
			b.WriteByte('}')
		}
		b.WriteString("]}")
	}
	b.WriteByte('}')
	return b.Bytes()
}

// Line is the state command's escaped answer, including its warning when the
// JSON exceeds the wire limit. JSON uses ensure_ascii, so bytes count as runes.
func (s *State) Line() string {
	raw := s.JSON()
	// One extra byte is enough for escapeValue to detect truncation.
	line := "state=" + escapeValue(string(raw[:min(len(raw), valueCap+1)]))
	if len(raw) > valueCap {
		line += "\nwarn reason=value-truncated key=state"
	}
	return line
}

// MarshalJSON has the content of JSON, without its spacing.
func (s *State) MarshalJSON() ([]byte, error) { return s.JSON(), nil }

// priorityOrder is the order of the state's priority object: queued, in flight.
func (s *State) priorityOrder() []int {
	var out []int
	seen := map[int]bool{}
	add := func(ns []int) {
		for _, n := range ns {
			if _, ok := s.Priority[n]; ok && !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	add(s.Queued)
	add(s.Inflight)
	add(slices.Sorted(maps.Keys(s.Priority)))
	return out
}

func (p PR) writeJSON(b *bytes.Buffer) {
	b.WriteByte('{')
	if p.QAApplicable != nil {
		fmt.Fprintf(b, `"qa_applicable": %t, `, *p.QAApplicable)
	}
	if p.CIExempt {
		b.WriteString(`"ci_exempt": true, `)
	}
	fmt.Fprintf(b, `"n": %d, "issue": %d, "head": %s, "owner": %t, "stage": %s`,
		p.N, p.Issue, quoteJSON(p.Head, true), p.Owner, quoteJSON(p.Stage, true))
	if p.OwnerOn != "" {
		b.WriteString(`, "owner_on": ` + quoteJSON(p.OwnerOn, true))
	}
	if p.CheckState != "" {
		b.WriteString(`, "checks_state": ` + quoteJSON(p.CheckState, true))
	}
	if p.Checks != "" {
		b.WriteString(`, "checks": ` + quoteJSON(p.Checks, true))
	}
	if len(p.Open) > 0 {
		b.WriteString(`, "open": ` + stringsJSON(p.Open))
	}
	if p.HandoffDue {
		b.WriteString(`, "handoff_due": true`)
	}
	b.WriteByte('}')
}

// ParseState reads a state that JSON (or v0.29.0's collect) wrote. An entry a
// decision depends on and cannot read is an error, never a missing entry.
func ParseState(data []byte) (*State, error) {
	v, err := decodeJSON(data)
	if err != nil {
		return nil, fmt.Errorf("router: the state is not JSON: %w", err)
	}
	d, ok := v.(object)
	if !ok {
		return nil, errors.New("router: the state is not an object")
	}
	r := stateReader{d: d}
	s := &State{
		PRTotal: r.number("pr_total"), Ignored: r.number("ignored"),
		Queued: r.ints("queued"), Held: r.ints("held"), Inflight: r.ints("inflight"),
		SpecParked: r.ints("spec_parked"), SpecUnblocked: r.ints("spec_unblocked"), Unassigned: r.ints("unassigned"),
		Me: text(d["me"]),
	}
	for _, v := range r.list("prs") {
		s.PRs = append(s.PRs, r.pr(v))
	}
	for _, v := range r.list("blocked") {
		pair, _ := v.([]any)
		if len(pair) != 2 {
			r.fail("blocked")
			break
		}
		n, ok := asInt(pair[1])
		if !ok {
			r.fail("blocked")
		}
		s.Blocked = append(s.Blocked, Mark{Kind: text(pair[0]), N: n})
	}
	if owners, present := d["owners"]; present && owners == nil {
		s.OwnersUnsupported = true
	}
	for _, v := range r.list("owners") {
		o, _ := v.(object)
		n, ok := asInt(o["n"])
		if !ok {
			r.fail("owners")
		}
		s.Owners = append(s.Owners, OwnerEntry{N: n, Kind: text(o["kind"]), Status: text(o["status"]), Question: text(o["question"])})
	}
	for _, v := range r.list("capped") {
		s.Capped = append(s.Capped, text(v))
	}
	if prio, ok := d["priority"].(object); ok {
		s.Priority = map[int]int{}
		for key, v := range prio {
			n, err := strconv.Atoi(key)
			p, ok := asInt(v)
			if err == nil && ok && p >= 0 && p <= 2 { // anything else is an unlabelled issue
				s.Priority[n] = p
			}
		}
	}
	if _, present := d["scope"]; present {
		s.Scoped, s.Scope = true, r.number("scope")
	}
	for _, v := range r.list("duplicate_prs") {
		pair, _ := v.([]any)
		if len(pair) != 2 {
			r.fail("duplicate_prs")
			break
		}
		n, ok := asInt(pair[0])
		if !ok {
			r.fail("duplicate_prs")
		}
		s.Duplicates = append(s.Duplicates, Duplicate{Issue: n, PRs: r.intList("duplicate_prs", pair[1])})
	}
	for _, v := range r.list("theirs") {
		t, _ := v.(object)
		n, _ := asInt(t["n"])
		issue, ok := asInt(t["issue"])
		if !ok {
			r.fail("theirs")
		}
		s.Theirs = append(s.Theirs, Foreign{Kind: text(t["kind"]), N: n, Issue: issue, Owner: text(t["owner"])})
	}
	if sp, ok := d["sprint"].(object); ok {
		inner := stateReader{d: sp}
		s.Sprint = &Sprint{Current: inner.ints("current"), Prefer: sp["prefer"] == true}
		for _, v := range inner.list("unroutable") {
			u, _ := v.(object)
			n, _ := asInt(u["n"])
			entry := Unroutable{N: n, Owner: text(u["owner"])}
			if why, ok := u["why"].([]any); ok {
				for _, w := range why {
					entry.Why = append(entry.Why, text(w))
				}
			}
			s.Sprint.Unroutable = append(s.Sprint.Unroutable, entry)
		}
		if inner.err != nil {
			r.err = inner.err
		}
	}
	if r.err != nil {
		return nil, r.err
	}
	return s, nil
}

// UnmarshalJSON is ParseState.
func (s *State) UnmarshalJSON(data []byte) error {
	parsed, err := ParseState(data)
	if err != nil {
		return err
	}
	*s = *parsed
	return nil
}

// stateReader reads typed members of an object and keeps the first failure.
type stateReader struct {
	d   object
	err error
}

func (r *stateReader) fail(key string) {
	if r.err == nil {
		r.err = fmt.Errorf("router: the state's %s cannot be read", key)
	}
}

func (r *stateReader) number(key string) int {
	v, present := r.d[key]
	if !present || v == nil {
		return 0
	}
	n, ok := asInt(v)
	if !ok {
		r.fail(key)
	}
	return n
}

func (r *stateReader) list(key string) []any {
	v, present := r.d[key]
	if !present || v == nil {
		return nil
	}
	l, ok := v.([]any)
	if !ok {
		r.fail(key)
	}
	return l
}

func (r *stateReader) ints(key string) []int {
	return r.intList(key, r.d[key])
}

func (r *stateReader) intList(key string, v any) []int {
	if v == nil {
		return nil
	}
	l, ok := v.([]any)
	if !ok {
		r.fail(key)
		return nil
	}
	out := make([]int, 0, len(l))
	for _, x := range l {
		n, ok := asInt(x)
		if !ok {
			r.fail(key)
			return nil
		}
		out = append(out, n)
	}
	return out
}

func (r *stateReader) pr(v any) PR {
	d, ok := v.(object)
	if !ok {
		r.fail("prs")
		return PR{}
	}
	n, okN := asInt(d["n"])
	issue, okIssue := asInt(d["issue"])
	if !okN || !okIssue {
		r.fail("prs")
	}
	p := PR{
		N: n, Issue: issue, Head: text(d["head"]), Owner: d["owner"] == true, OwnerOn: text(d["owner_on"]),
		Stage: text(d["stage"]), CIExempt: d["ci_exempt"] == true, CheckState: text(d["checks_state"]),
		Checks: text(d["checks"]), HandoffDue: d["handoff_due"] == true,
	}
	if q, ok := d["qa_applicable"].(bool); ok {
		p.QAApplicable = &q
	}
	if open, ok := d["open"].([]any); ok {
		for _, role := range open {
			p.Open = append(p.Open, text(role))
		}
	}
	return p
}

// ── the stage flow (pipeline.stages, pipeline.stage_when) ────────────────────

// FlowError is an invalid stage declaration.
type FlowError struct {
	Reason string // unknown-stage, not-a-stage, cycle or bad-condition
	Stage  string
}

func flowError(reason, stage string) *FlowError {
	if !stageNameRE.MatchString(stage) {
		stage = "-"
	}
	return &FlowError{Reason: reason, Stage: stage}
}

func (e *FlowError) Error() string {
	return "flow-invalid reason=" + e.Reason + " stage=" + e.Stage
}

var (
	stageNameRE  = regexp.MustCompile(`\A[A-Za-z0-9._-]+\z`)
	labelValueRE = regexp.MustCompile(`\A[A-Za-z0-9._:/-]+\z`)
	globValueRE  = regexp.MustCompile(`\A[A-Za-z0-9._*?\[\]/-]+\z`)
	riskAreaRE   = regexp.MustCompile(`\A[\p{L}\p{N}_ ./:@+-]+\z`)
	letterRE     = regexp.MustCompile(`\p{L}`)
)

// StagePolicy is the declared order, the conditions and the role switches of
// one configuration snapshot. Stages decides order; Enabled decides who runs.
type StagePolicy struct {
	Stages  []string
	When    map[string][]string
	Enabled map[string]bool
	// QALast is roles.fix_on_first_findings: qa runs after the review roles.
	QALast bool
	// RequiredWhen is true when roles.required_when narrows the review roles.
	RequiredWhen bool
	// IndependentRisk is roles.independent_risk, or nil when it is no boolean.
	// nil never lets a review role be skipped.
	IndependentRisk *bool
	// Auto is pipeline.consolidate_roles, set or inferred. AutoAreas is empty
	// when it is on with no usable risk policy.
	Auto      bool
	AutoAreas []string
}

// DefaultPolicy is the policy of a project that declares nothing.
func DefaultPolicy() *StagePolicy {
	p, err := PolicyFromLookup(func(string) (any, bool) { return nil, false })
	if err != nil {
		panic("router: the default stage policy is invalid: " + err.Error())
	}
	return p
}

// PolicyFromLookup resolves the policy, or returns a *FlowError. A declaration
// that cannot be read is an error, never the default order.
func PolicyFromLookup(get Lookup) (*StagePolicy, error) {
	value := func(key string) any {
		if v, ok := get(key); ok {
			return v
		}
		return nil
	}
	p := &StagePolicy{Stages: slices.Clone(flowDefault), When: map[string][]string{}, Enabled: map[string]bool{}}
	if v := value("pipeline.stages"); v != nil {
		list, ok := toList(v)
		if !ok {
			return nil, flowError("unknown-stage", "-")
		}
		stages, err := checkedStages(list, flowDefault)
		if err != nil {
			return nil, err
		}
		if len(stages) > 0 {
			p.Stages = stages
		}
	}
	if v := value("pipeline.stage_when"); v != nil {
		when, ok := toMap(v)
		if !ok {
			return nil, flowError("bad-condition", "-")
		}
		for _, stage := range slices.Sorted(maps.Keys(when)) {
			if !slices.Contains(p.Stages, stage) {
				if slices.Contains(gateNames, stage) {
					return nil, flowError("not-a-stage", stage)
				}
				return nil, flowError("unknown-stage", stage)
			}
			conds, ok := toStrings(when[stage])
			if !ok {
				return nil, flowError("bad-condition", stage)
			}
			for _, c := range conds {
				if !conditionOK(c, stage) {
					return nil, flowError("bad-condition", stage)
				}
			}
			p.When[stage] = conds
		}
	}
	for _, stage := range p.Stages {
		on := true
		if !slices.Contains(untoggled, stage) {
			var err error
			if on, err = roleSwitch(value, stage); err != nil {
				return nil, err
			}
		}
		if on {
			p.Enabled[stage] = true
		}
	}
	var err error
	if p.QALast, err = roleSwitch(value, "fix_on_first_findings"); err != nil {
		return nil, err
	}
	switch v := value("roles.independent_risk").(type) {
	case nil:
		p.IndependentRisk = new(bool)
	case bool:
		p.IndependentRisk = &v
	}
	required := value("roles.required_when")
	p.RequiredWhen = required != nil && !emptyMap(required)

	usable := riskPolicy(value)
	consolidate := value("pipeline.consolidate_roles")
	if consolidate == nil && usable {
		consolidate = true
	}
	independent := p.IndependentRisk != nil && *p.IndependentRisk
	p.Auto = consolidate == true || (consolidate != false && independent)
	if consolidate == true && usable {
		p.AutoAreas = riskAreas(value)
	}
	return p, nil
}

func roleSwitch(value func(string) any, role string) (bool, error) {
	switch v := value("roles." + role).(type) {
	case nil:
		return roleDefault[role], nil
	case bool:
		return v, nil
	case string:
		switch strings.ToLower(v) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
	}
	return false, flowError("bad-condition", role)
}

func checkedStages(declared []any, allowed []string) ([]string, error) {
	var out []string
	for _, v := range declared {
		stage, ok := v.(string)
		if !ok {
			return nil, flowError("unknown-stage", "-")
		}
		if !slices.Contains(allowed, stage) {
			if slices.Contains(gateNames, stage) {
				return nil, flowError("not-a-stage", stage)
			}
			return nil, flowError("unknown-stage", stage)
		}
		if slices.Contains(out, stage) {
			return nil, flowError("cycle", stage)
		}
		out = append(out, stage)
	}
	return out, nil
}

// CheckRoles validates a list of roles given in place of the policy's switches.
// issueSide says which half of the stages it may name.
func CheckRoles(roles []string, issueSide bool) error {
	allowed := prStages
	if issueSide {
		allowed = issueStages
	}
	list := make([]any, len(roles))
	for i, role := range roles {
		list[i] = role
	}
	_, err := checkedStages(list, allowed)
	return err
}

func conditionOK(c, stage string) bool {
	kind, value, found := strings.Cut(c, ":")
	if !found || value == "" {
		return false
	}
	switch kind {
	case "labels":
		return labelValueRE.MatchString(value)
	case "diff_touches":
		return slices.Contains(prStages, stage) && globValueRE.MatchString(value)
	}
	return false
}

// Order filters the declared stages to `context` and to the enabled roles, or
// to `roles` when that is not nil.
func (p *StagePolicy) Order(context, roles []string) []string {
	var out []string
	for _, s := range p.Stages {
		on := p.Enabled[s]
		if roles != nil {
			on = slices.Contains(roles, s)
		}
		if slices.Contains(context, s) && (on || slices.Contains(untoggled, s)) {
			out = append(out, s)
		}
	}
	return out
}

// Matches says whether the label conditions of a stage hold. Labels that could
// not be read (known is false) keep the stage.
func (p *StagePolicy) Matches(stage string, labels Labels, known bool) bool {
	if !known {
		return true
	}
	for _, c := range p.When[stage] {
		if name, ok := strings.CutPrefix(c, "labels:"); ok && !labels[name] {
			return false
		}
	}
	return true
}

// FlowLines is what `pipeline-next.py flow` prints. active is the answer of
// Reads.ActiveRoles for one PR, or nil without a PR.
func (p *StagePolicy) FlowLines(active []string) []string {
	out := []string{"stages=" + strings.Join(p.Stages, ",")}
	for _, s := range p.Stages {
		if len(p.When[s]) > 0 {
			out = append(out, "when="+s+"="+strings.Join(p.When[s], "+"))
		}
	}
	list := func(roles []string) string {
		if len(roles) == 0 {
			return "-"
		}
		return strings.Join(roles, ",")
	}
	out = append(out, "enabled="+list(p.Order(prStages, nil)))
	if active != nil {
		out = append(out, "active="+list(active))
	}
	return out
}

// StageApplies says whether an issue stage (or qa) is on and its conditions
// hold for a view-issue document. An unreadable document is an error; labels
// that cannot be read keep the stage.
func (p *StagePolicy) StageApplies(stage string, viewIssue []byte) (bool, error) {
	if _, err := checkedStages([]any{stage}, append(slices.Clone(issueStages), StageQA)); err != nil {
		return false, err
	}
	if !p.Enabled[stage] {
		return false, nil
	}
	v, err := decodeJSON(viewIssue)
	if err != nil {
		return false, err
	}
	doc, ok := v.(object)
	if !ok {
		return false, errors.New("router: the issue document is not an object")
	}
	return p.Matches(stage, labelSet(doc), labelsReadable(doc)), nil
}

// riskAreas is nil when pipeline.risk_areas is missing or holds an entry that
// no text could match.
func riskAreas(value func(string) any) []string {
	list, ok := toList(value("pipeline.risk_areas"))
	if !ok {
		return nil
	}
	out := []string{}
	for _, v := range list {
		a, ok := v.(string)
		if !ok || !riskAreaRE.MatchString(a) || !letterRE.MatchString(a) {
			return nil
		}
		switch strings.ToLower(strip(a)) {
		case "none", "null", "true", "false":
			return nil
		}
		out = append(out, casefold(strip(a)))
	}
	return out
}

// riskPolicy is the complete risk policy that turns an unset
// pipeline.consolidate_roles on.
func riskPolicy(value func(string) any) bool {
	if value("roles.independent_risk") != true {
		return false
	}
	host := value("vcs.provider")
	if host == nil {
		host = "github"
	}
	for _, key := range []string{"vcs.provider", "vcs.tracker", "vcs.review"} {
		v := value(key)
		if v == nil {
			v = host
		}
		if v != "github" && v != "github-api" {
			return false
		}
	}
	for _, role := range []string{StageReviewer, StageQA} {
		if v := value("roles." + role); v != nil && v != true {
			return false
		}
	}
	if v := value("pipeline.stages"); v != nil {
		stages, ok := toStrings(v)
		if !ok || (len(stages) > 0 && !(slices.Contains(stages, StageReviewer) && slices.Contains(stages, StageQA))) {
			return false
		}
	}
	if v := value("pipeline.stage_when"); v != nil {
		when, ok := toMap(v)
		if !ok {
			return false
		}
		if _, held := when[StageReviewer]; held {
			return false
		}
		if _, held := when[StageQA]; held {
			return false
		}
	}
	if len(riskAreas(value)) == 0 {
		return false
	}
	globs, ok := toMap(value("roles.required_when"))
	if !ok || len(globs) == 0 {
		return false
	}
	for role, v := range globs {
		list, ok := toStrings(v)
		if !ok || len(list) == 0 || !slices.Contains(reviewRoles, role) {
			return false
		}
		for _, g := range list {
			if g != strip(g) || strings.ContainsFunc(g, func(r rune) bool { return !unicode.IsPrint(r) }) ||
				strings.Contains(g, `\`) || strings.Count(g, "**/") > 6 {
				return false
			}
			for _, part := range strings.Split(g, "/") {
				if part == "" || part == "." || part == ".." {
					return false
				}
			}
		}
	}
	return true
}

// ── generic values ───────────────────────────────────────────────────────────

type object = map[string]any

// Labels is a set of label names.
type Labels map[string]bool

func decodeJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("more than one JSON value")
	}
	return v, nil
}

func asInt(v any) (int, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.Atoi(n.String())
	return i, err == nil
}

// positive is the member `key` of an item when it is a positive integer.
func positive(item any, key string) (int, bool) {
	d, ok := item.(object)
	if !ok {
		return 0, false
	}
	n, ok := asInt(d[key])
	return n, ok && n > 0
}

func text(v any) string {
	s, _ := v.(string)
	return s
}

func labelName(l any) (string, bool) {
	if d, ok := l.(object); ok {
		l = d["name"]
	}
	s, ok := l.(string)
	return s, ok
}

// labelsReadable: no labels is a known empty list, not a missing answer.
func labelsReadable(item object) bool {
	list, ok := item["labels"].([]any)
	if !ok {
		return false
	}
	for _, l := range list {
		if _, ok := labelName(l); !ok {
			return false
		}
	}
	return true
}

func labelSet(item object) Labels {
	out := Labels{}
	list, _ := item["labels"].([]any)
	for _, l := range list {
		if name, ok := labelName(l); ok {
			out[name] = true
		}
	}
	return out
}

// intake is the spec-stage label an issue still carries: ready before the
// validator, confirmed before the PM. pipeline:dev says that both are done.
func (l Labels) intake() string {
	switch {
	case l[DevLabel]:
		return ""
	case l[ConfirmedLabel]:
		return ConfirmedLabel
	case l[ReadyLabel]:
		return ReadyLabel
	}
	return ""
}

func toList(v any) ([]any, bool) {
	if v == nil {
		return nil, false
	}
	if l, ok := v.([]any); ok {
		return l, true
	}
	r := reflect.ValueOf(v)
	if r.Kind() != reflect.Slice {
		return nil, false
	}
	out := make([]any, r.Len())
	for i := range out {
		out[i] = r.Index(i).Interface()
	}
	return out, true
}

func toStrings(v any) ([]string, bool) {
	list, ok := toList(v)
	if !ok {
		return nil, false
	}
	out := make([]string, len(list))
	for i, x := range list {
		if out[i], ok = x.(string); !ok {
			return nil, false
		}
	}
	return out, true
}

func toMap(v any) (map[string]any, bool) {
	if v == nil {
		return nil, false
	}
	if m, ok := v.(map[string]any); ok {
		return m, true
	}
	r := reflect.ValueOf(v)
	if r.Kind() != reflect.Map || r.Type().Key().Kind() != reflect.String {
		return nil, false
	}
	out := make(map[string]any, r.Len())
	for _, k := range r.MapKeys() {
		out[k.String()] = r.MapIndex(k).Interface()
	}
	return out, true
}

func emptyMap(v any) bool {
	r := reflect.ValueOf(v)
	return r.Kind() == reflect.Map && r.Len() == 0
}

// ── text, as Python reads and writes it ──────────────────────────────────────

func comma(b *bytes.Buffer, i int) {
	if i > 0 {
		b.WriteString(", ")
	}
}

func intsJSON(ns []int) string {
	out := make([]string, len(ns))
	for i, n := range ns {
		out[i] = strconv.Itoa(n)
	}
	return "[" + strings.Join(out, ", ") + "]"
}

func stringsJSON(ss []string) string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = quoteJSON(s, true)
	}
	return "[" + strings.Join(out, ", ") + "]"
}

// quoteJSON writes a string as json.dumps does; ascii is its ensure_ascii.
func quoteJSON(s string, ascii bool) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r < 0x20 || (ascii && r >= 0x7f && r < 0x10000):
			fmt.Fprintf(&b, `\u%04x`, r)
		case ascii && r >= 0x10000:
			r -= 0x10000
			fmt.Fprintf(&b, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// isSpace is Python's str.isspace for one character.
func isSpace(r rune) bool {
	return (r >= '\t' && r <= '\r') || (r >= 0x1c && r <= ' ') || r == 0x85 || unicode.In(r, unicode.Z)
}

func strip(s string) string  { return strings.TrimFunc(s, isSpace) }
func lstrip(s string) string { return strings.TrimLeftFunc(s, isSpace) }
func rstrip(s string) string { return strings.TrimRightFunc(s, isSpace) }

// splitLines is Python's str.splitlines; keep leaves the line ends on.
func splitLines(s string, keep bool) []string {
	var out []string
	for len(s) > 0 {
		end, size := len(s), 0
		for i, r := range s {
			if (r >= '\n' && r <= '\r') || (r >= 0x1c && r <= 0x1e) || r == 0x85 || r == 0x2028 || r == 0x2029 {
				end, size = i, utf8.RuneLen(r)
				if r == '\r' && strings.HasPrefix(s[i+1:], "\n") {
					size = 2
				}
				break
			}
		}
		if keep {
			out = append(out, s[:end+size])
		} else {
			out = append(out, s[:end])
		}
		s = s[end+size:]
	}
	return out
}

// casefold is Python's str.casefold for the letters an area name can hold.
func casefold(s string) string {
	return strings.NewReplacer("ß", "ss", "ſ", "s", "ς", "σ").Replace(strings.ToLower(s))
}

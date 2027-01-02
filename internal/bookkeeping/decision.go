package bookkeeping

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ── the decision about a blocker ─────────────────────────────────────────────
//
// Every blocked outcome the driver records gets one decision, kept before the
// issue is parked and shown on the issue, the pull request and the run. A kind
// is named by the action it authorizes, never by the verdict that produced it.
// It is read from what the driver itself holds: the stage's opening line, the
// run's own fields and the head or dispatch it judged. Prose is never evidence.
// Classifying never closes anything; acting on a decision is another change.

// DecisionKind is what the driver will do about one blocked outcome.
type DecisionKind string

const (
	// KindResolved is proven: the work is done. Only a later proof writes it.
	KindResolved DecisionKind = "resolved"
	// KindRetry is transient: the operation is safe and still within budget.
	KindRetry DecisionKind = "retry"
	// KindFix is a failure of the change under test; the developer fixes it.
	KindFix DecisionKind = "fix"
	// KindDecompose is too large for one run; it splits into children.
	KindDecompose DecisionKind = "decompose"
	// KindEscalate needs a decision the driver does not have.
	KindEscalate DecisionKind = "escalate"
	// KindHold belongs to the owner alone. A hold is recorded, never inferred.
	KindHold DecisionKind = "hold"
)

// Kinds names every kind.
var Kinds = []DecisionKind{KindResolved, KindRetry, KindFix, KindDecompose, KindEscalate, KindHold}

// transientReasons are the reasons the driver's own reads returned that are not
// a failure of the change under test.
var transientReasons = []string{"provider-quota", "provider-slot", "rate-limited", "verify-timeout", "environment"}

// protectedReasons are the outcomes that belong to the owner alone.
var protectedReasons = []string{"owner-stop", "manual-only", "approval-required", "security", "permission"}

// Basis is everything a classification reads: driver data only.
type Basis struct {
	Role, Verdict string
	// Reason is the driver's own read of the stage's opening line; empty when
	// it read none.
	Reason string
	// Head is the head a PR stage was read at; Dispatch names a stage that ran
	// before any PR existed.
	Head, Dispatch string
	PR             int
}

func preStage(role string, pr int) bool {
	return pr == 0 && (role == "validator" || role == "planner")
}

func verdictReason(verdict string) string {
	return strings.ToLower(strings.ReplaceAll(verdict, "_", "-"))
}

// Classify names the kind of one outcome and the reason shown with it. An empty
// kind means the outcome is no blocker.
func Classify(b Basis) (DecisionKind, string) {
	reason := b.Reason
	show := func(def string) string {
		if reason != "" {
			return reason
		}
		return def
	}
	switch {
	case slices.Contains(protectedReasons, reason):
		return KindHold, reason // an owner's decision, whatever else was read
	case b.Verdict != "" && !failing(b.Verdict):
		return "", "" // CONFIRMED or a passing verdict
	case slices.Contains(transientReasons, reason):
		return KindRetry, reason
	case b.Verdict == "":
		return KindEscalate, "no-verdict"
	case reason == "spec-unusable":
		return KindEscalate, reason
	case preStage(b.Role, b.PR):
		if b.Dispatch == "" {
			return KindEscalate, show("no-evidence")
		}
		switch {
		case b.Role == "planner":
			return KindDecompose, show("stage-blocked")
		case b.Verdict == "SECURITY_THREAT":
			return KindHold, "security-threat"
		case b.Verdict == "BLOCKED":
			return KindEscalate, show("stage-blocked")
		}
		// ALREADY_FIXED and DUPLICATE are a model's claim, not proof: the owner
		// confirms, and nothing closes on them.
		return KindEscalate, verdictReason(b.Verdict)
	case b.Head == "":
		return KindEscalate, "no-head" // no head means no evidence
	case b.Verdict == "BLOCKED":
		return KindEscalate, show("stage-blocked") // a reason the driver cannot read is a question
	case b.Role == "validator" && b.Verdict == "SECURITY_THREAT":
		return KindHold, "security-threat"
	case b.Role == "validator":
		return KindEscalate, verdictReason(b.Verdict)
	}
	return KindFix, verdictReason(b.Verdict)
}

// blockReason is the driver's own read of why a stage did not judge the change:
// the opening line it ended on, never text further down the message.
func blockReason(role, verdict string, message []byte) string {
	if verdict != "BLOCKED" {
		return ""
	}
	for _, r := range protectedReasons {
		if opens(message, "BLOCKED: "+r+":") {
			return r
		}
	}
	switch {
	case role == "qa" && opens(message, "BLOCKED: spec:"):
		return "spec-unusable"
	case opens(message, "BLOCKED: environment: rate-limited"):
		return "rate-limited"
	case opens(message, "BLOCKED: environment: provider-quota"):
		return "provider-quota"
	case opens(message, "BLOCKED: environment: provider-slot"):
		return "provider-slot"
	case opens(message, "BLOCKED: environment:"):
		return "environment"
	case role == "qa" && opens(message, "BLOCKED: verify: timed out after "):
		return "verify-timeout"
	}
	return ""
}

// nextAction names what follows each kind, as one word for a line.
func nextAction(k DecisionKind) string {
	switch k {
	case KindResolved:
		return "verify-then-close"
	case KindRetry:
		return "retry-within-limits"
	case KindFix:
		return "developer-fix"
	case KindDecompose:
		return "split-into-children"
	case KindHold:
		return "wait-for-owner"
	}
	return "ask-owner"
}

// Decision is what the driver persisted about one blocked issue. Head is set for
// a PR stage and empty for a stage that ran before any PR; Dispatch is the
// driver's id of the stage. It is written before the issue is parked.
type Decision struct {
	Issue    int      `json:"issue"`
	Kind     DecisionKind `json:"kind"`
	Reason   string   `json:"reason"`
	Evidence []string `json:"evidence,omitempty"`
	Next     string   `json:"next"`
	Head     string   `json:"head"`
	Dispatch string   `json:"dispatch,omitempty"`
	At       int64    `json:"at"`
}

// Protected reports whether a record is one nothing but the owner lifts.
func (d Decision) Protected() bool { return d.Kind == KindHold }

// Fields is the decision as a notice and an event summary carry it.
func (d Decision) Fields() string {
	return "decision=" + string(d.Kind) + " reason=" + d.Reason + " next=" + d.Next
}

// Line is the decision as the run prints it.
func (d Decision) Line() string {
	return "issue=" + num(d.Issue) + " kind=" + string(d.Kind) + " reason=" + d.Reason + " next=" + d.Next
}

func (d Decision) marker() string {
	id := d.Dispatch
	if id == "" {
		id = d.Head
	}
	return "<!-- talos:decision dispatch=" + id + " -->"
}

func (d Decision) comment() string {
	ev := "none"
	if len(d.Evidence) > 0 {
		ev = strings.Join(d.Evidence, ", ")
	}
	return "**Blocker decision:** " + string(d.Kind) + "\n\n- **Reason:** " + d.Reason +
		"\n- **Evidence:** " + ev + "\n- **Next:** " + d.Next + "\n\n" + d.marker()
}

const decisionFile = "talos-decision"

var safeID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

type decisionState int

const (
	decisionNone decisionState = iota
	decisionOK
	decisionBad
)

// readDecision tells an absent record from a readable one and from one that
// exists but cannot be read or understood.
func (k *Keeper) readDecision(path string) (Decision, decisionState) {
	var d Decision
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return d, decisionNone
	}
	if err != nil || json.Unmarshal(raw, &d) != nil || !slices.Contains(Kinds, d.Kind) {
		return Decision{}, decisionBad
	}
	return d, decisionOK
}

// DecisionOf reads back the decision kept for one issue. ok is false when there
// is none or it cannot be read: an unreadable record is no record.
func (k *Keeper) DecisionOf(issue int) (Decision, bool) {
	path, ok := k.stateFile(decisionFile, issue)
	if !ok {
		return Decision{}, false
	}
	d, state := k.readDecision(path)
	return d, state == decisionOK
}

// keepDecision persists the decision of one issue. It reports false when it
// could not: a decision that was not kept is never acted on as one. A hold is
// never replaced by another kind, and an unreadable record is left alone.
func (k *Keeper) keepDecision(d Decision) bool {
	path, ok := k.stateFile(decisionFile, d.Issue)
	if d.Issue < 1 || !ok || !slices.Contains(Kinds, d.Kind) {
		return false
	}
	before, state := k.readDecision(path)
	switch {
	case state == decisionBad:
		return false // an unreadable hold is still a hold: fail closed
	case state == decisionOK && before.Protected() && !d.Protected():
		return false
	case state == decisionOK && before.Kind == d.Kind && before.Reason == d.Reason &&
		before.Head == d.Head && before.Dispatch == d.Dispatch:
		return true // the same outcome delivered again
	}
	if d.At == 0 {
		now := time.Now
		if k.env.Now != nil {
			now = k.env.Now
		}
		d.At = now().Unix()
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return false
	}
	return k.writeState(path, decisionFile+"."+num(d.Issue)+".*", append(raw, '\n')) == nil
}

// LiftDecision ends the decision kept for an issue once the owner's unblock is
// read back: the issue, and the pull request when there is one, are readable
// and carry no blocked label. A failed or ambiguous read keeps the record, so
// only a verified unblock lets a later blocker be classified fresh.
func (k *Keeper) LiftDecision(ctx context.Context, issue, pr int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, ok := k.stateFile(decisionFile, issue); !ok {
		return
	}
	c := k.runCall(issue)
	reads := [][]string{{"view-issue", num(issue)}}
	if pr > 0 {
		reads = append(reads, []string{"view-pr", num(pr)})
	}
	for _, read := range reads {
		r, err := c.ask(ctx, read[0], read[1])
		if err != nil || !r.ok() {
			return
		}
		if labels, known := decodeLabels(r.out); !known || contains(labels, LabelBlocked) {
			return
		}
	}
	c.lift(issue)
}

// lift ends the decision kept for an issue. It runs only when the owner's
// unblock starts a round, so a resolved hold never labels a later blocker.
func (c *call) lift(issue int) {
	if path, ok := c.k.stateFile(decisionFile, issue); ok {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			c.warn("decision-unlifted", "issue="+num(issue))
		}
	}
}

// decide classifies the blocked outcome being closed and persists the decision
// before the issue is parked. It is nil when the outcome is no driver blocker.
func (s *closing) decide() *Decision {
	d := &s.d
	if !d.Driver || d.Retrying || s.k.env.StateDir == "" {
		return nil // a Done the driver did not build classifies nothing
	}
	head, dispatch := d.Head, d.Dispatch
	if !safeID.MatchString(dispatch) {
		dispatch = ""
	}
	if preStage(d.Role, d.PR) {
		head = "" // never a head that does not exist
	}
	kind, reason := Classify(Basis{Role: d.Role, Verdict: d.Verdict, Reason: d.Reason, Head: head, Dispatch: dispatch, PR: d.PR})
	if kind == "" {
		return nil
	}
	rows := []string{"role=" + d.Role, "verdict=" + d.Verdict}
	if d.Reason != "" {
		rows = append(rows, "read="+d.Reason)
	}
	if d.PR > 0 {
		rows = append(rows, "pr="+num(d.PR))
	}
	rec := Decision{Issue: d.Issue, Kind: kind, Reason: reason, Evidence: rows, Next: nextAction(kind), Head: head, Dispatch: dispatch}
	if !s.k.keepDecision(rec) {
		if held, ok := s.k.DecisionOf(d.Issue); ok && held.Protected() {
			return &held
		}
		s.warn("decision-unkept", "issue="+num(d.Issue))
		rec.Kind, rec.Next = KindEscalate, nextAction(KindEscalate)
	}
	return &rec
}

// showDecision posts the decision once per target and reports it to the run.
func (s *closing) showDecision(ctx context.Context, r *Decision) {
	s.decision, s.decisionKind = r.Line(), r.Kind
	body := r.comment()
	s.commentDecision(ctx, "comment-issue", true, s.d.Issue, r, body)
	if s.d.PR > 0 {
		s.commentDecision(ctx, "comment-pr", false, s.d.PR, r, body)
	}
}

func (s *closing) commentDecision(ctx context.Context, verb string, issue bool, id int, r *Decision, body string) {
	marker := r.marker()
	there, read := s.postedWhere(ctx, issue, id, func(b string) bool { return strings.Contains(b, marker) })
	if there {
		return
	}
	if !read || !s.say(ctx, verb, id, body) {
		s.warn("decision-comment-failed", "issue="+num(s.d.Issue))
	}
}

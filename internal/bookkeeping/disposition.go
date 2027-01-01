package bookkeeping

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
)

// ── the disposition of a blocker ─────────────────────────────────────────────
//
// Every blocked outcome is one of six things, and the driver says which before
// it acts on it. A kind is named by the action it authorizes, never by the
// verdict that produced it, so one verdict can reach several dispositions and
// one disposition is reached from several verdicts.
//
// The classification reads structured evidence only: a Judgment bound to a
// dispatch, a head and an epoch. Free text in a comment is never evidence, so a
// verdict word in prose classifies nothing (#1789).

// Disposition is what the driver will do about one blocked outcome.
type Disposition string

const (
	// DispResolved is proven: the work is done, or it belongs to another issue.
	DispResolved Disposition = "resolved"
	// DispRetry is transient: the operation is safe and still within budget.
	DispRetry Disposition = "retry"
	// DispFix is a failure of the change under test; the developer fixes it.
	DispFix Disposition = "fix"
	// DispDecompose is too large for one run; it splits into children.
	DispDecompose Disposition = "decompose"
	// DispEscalate needs a decision the driver does not have.
	DispEscalate Disposition = "escalate"
	// DispHold belongs to the owner alone. A hold is recorded, never inferred.
	DispHold Disposition = "hold"
)

// Dispositions names every kind, in the order the driver reaches for them.
var Dispositions = []Disposition{DispResolved, DispRetry, DispFix, DispDecompose, DispEscalate, DispHold}

// Evidence is one trusted result: the verdict a stage returned, the head it was
// read at, and the rows it stands on. It is a Judgment and nothing else.
type Evidence struct {
	Verdict string
	Head    string
	Rows    []string
}

// Read keeps the evidence of a judgment that was read in full. A nil judgment,
// or one that carries no verdict or no head, is no evidence at all.
func Read(j *Judgment) (Evidence, bool) {
	if j == nil || j.Verdict == "" || j.Head == "" {
		return Evidence{}, false
	}
	return Evidence{Verdict: j.Verdict, Head: j.Head, Rows: slices.Clone(j.Rows)}, true
}

// transientReasons are the reasons the driver's own reads returned that are not
// a failure of the change under test. A reason that is not here is a failure,
// and a reason that is empty is a failed read: neither may be retried (#1787).
var transientReasons = []string{"provider-quota", "provider-slot", "rate-limited", "provider-failed",
	"verify-timeout", "config-mutated", "environment", "qa-flaky"}

// Transient reports whether a reason is infrastructure rather than a failure of
// the change under test. Only these may be retried.
func Transient(reason string) bool {
	return slices.Contains(transientReasons, reason)
}

// Classify names the disposition of one outcome. `reason` is the driver's own
// read of what went wrong, and is empty when a stage answered; `e` is the
// structured evidence of that answer, and is nil when there is none. Without
// evidence the outcome escalates: prose never resolves, retries or fixes.
func Classify(role, reason string, e *Evidence) Disposition {
	if e == nil || e.Verdict == "" {
		return DispEscalate
	}
	if e.Verdict == "CONFIRMED" {
		return "" // not a blocker at all
	}
	switch role {
	case "validator":
		switch e.Verdict {
		case "ALREADY_FIXED", "DUPLICATE":
			return DispResolved
		case "SECURITY_THREAT":
			return DispHold // a security decision is the owner's alone
		}
		return DispEscalate
	case "planner":
		return DispDecompose
	}
	if Transient(reason) {
		return DispRetry
	}
	return DispFix
}

// ── what a retry may spend ───────────────────────────────────────────────────
//
// A retry is bounded by the configuration, never by hope. Only a transient
// reason earns another attempt, and only while the attempt, time and spend
// limits still hold (#1789 AC3).

// RetryBudget is what one issue may spend on bounded retries. A zero field is
// no limit of its own; the configured limits fill it.
type RetryBudget struct {
	Attempts int
	Seconds  int
	Spend    int
}

// RetrySpent is what the issue has spent on them so far.
type RetrySpent struct {
	Attempts int
	Seconds  int
	Spend    int
}

// Within reports whether the spent figures are still inside the budget. A
// figure the budget does not set is never exceeded.
func (b RetryBudget) Within(s RetrySpent) bool {
	if s.Attempts > b.Attempts && b.Attempts > 0 {
		return false
	}
	if s.Seconds > b.Seconds && b.Seconds > 0 {
		return false
	}
	return s.Spend <= b.Spend || b.Spend == 0
}

// Retry reports whether one more attempt at a failed operation is affordable:
// only for a transient reason, only inside the budget. A failure of the change
// under test is never retried, and neither is a retry that would spend past
// the policy.
func Retry(b RetryBudget, s RetrySpent, reason string) bool {
	if !Transient(reason) || !b.Within(s) {
		return false
	}
	return true
}

// ── asking the owner ─────────────────────────────────────────────────────────
//
// Before a repeated failure is put to a person, the driver spends what it is
// permitted to on diagnosing it: a stronger configured fallback, when one
// exists and is still inside the budget. It never raises a cap, switches
// provider or bypasses a gate to do so (#1789 AC5).

// Fallback is a permitted stronger connection a diagnosis may use.
type Fallback struct {
	// Available says a stronger configured fallback exists and is permitted.
	Available bool
	// Model names it, for the question the driver posts when there is none.
	Model string
	// WithinBudget says spending it stays inside the policy.
	WithinBudget bool
}

// Diagnose reports whether the fallback may be spent on a diagnosis. It is
// false when there is none, or when spending it would leave the policy.
func (f Fallback) Diagnose() bool { return f.Available && f.WithinBudget }

// Escalation is the one concrete question the driver puts to the owner: what
// happened, on what evidence, the options and what it recommends.
type Escalation struct {
	Question string
	Evidence []string
	Options  []string
	Advice   string
}

// Body renders the question for the issue or pull request. It never carries a
// secret: the evidence rows are the driver's own read results.
func (e Escalation) Body() string {
	var out strings.Builder
	out.WriteString(e.Question)
	if len(e.Evidence) > 0 {
		out.WriteString("\n\nEvidence:\n")
		for _, row := range e.Evidence {
			out.WriteString("- " + row + "\n")
		}
	}
	if len(e.Options) > 0 {
		out.WriteString("\nOptions:\n")
		for i, option := range e.Options {
			out.WriteString(num(i + 1) + ". " + option + "\n")
		}
	}
	if e.Advice != "" {
		out.WriteString("\nRecommendation: " + e.Advice + "\n")
	}
	return out.String()
}

// protectedReasons are the outcomes that belong to the owner alone. A hold on
// one of them is never lifted by a disposition, a restart or a repeat.
var protectedReasons = []string{"owner-stop", "manual-only", "approval-required", "security", "permission"}

// Protected reports whether a record is one no disposition may lift.
func Protected(r Record) bool {
	return r.Kind == DispHold || slices.Contains(protectedReasons, r.Reason)
}

// dispositionFile is the state file that keeps one issue's disposition.
const dispositionFile = "talos-disposition"

// Record is what the driver persisted about one blocked issue: the kind, the
// reason, the evidence it stands on and the next action. It is written before
// the issue is parked, so a restart reads the same answer instead of guessing
// again.
type Record struct {
	Kind     Disposition `json:"kind"`
	Reason   string      `json:"reason"`
	Evidence []string    `json:"evidence,omitempty"`
	Next     string      `json:"next"`
	Head     string      `json:"head,omitempty"`
	At       int64       `json:"at"`
}

// Line is the disposition as run reporting shows it: one line, no secrets.
func (r Record) Line() string {
	line := "disposition=" + string(r.Kind)
	if r.Reason != "" {
		line += " reason=" + r.Reason
	}
	if r.Next != "" {
		line += " next=" + r.Next
	}
	return line
}

// Keep persists the disposition of one issue. It reports false when the state
// could not be written: a disposition that was not persisted is not a
// resolution, and nothing may act on it as one.
//
// A protected hold is never overwritten by anything else. An owner stop, a
// manual-only decision or a security question stays until the owner lifts it,
// across a restart and however many dispositions arrive after it.
func (k *Keeper) Keep(r Record, issue int) bool {
	if issue < 1 || r.Kind == "" || !slices.Contains(Dispositions, r.Kind) {
		return false
	}
	path, ok := k.stateFile(dispositionFile, issue)
	if !ok {
		return false
	}
	if before, held := k.Disposition(issue); held && Protected(before) && !Protected(r) {
		return false
	}
	if r.At == 0 && k.env.Now != nil {
		r.At = k.env.Now().Unix()
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return false
	}
	return k.writeState(path, dispositionFile+"."+num(issue)+".*", append(raw, '\n')) == nil
}

// Disposition reads back the disposition persisted for one issue. ok is false
// when there is none, or when the file cannot be read: an unreadable record is
// no record, and never a resolution.
func (k *Keeper) Disposition(issue int) (Record, bool) {
	var r Record
	path, ok := k.stateFile(dispositionFile, issue)
	if !ok {
		return r, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return r, false
	}
	if json.Unmarshal(raw, &r) != nil || !slices.Contains(Dispositions, r.Kind) {
		return Record{}, false
	}
	return r, true
}
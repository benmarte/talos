package bookkeeping

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
)

// ── a verified resolution ────────────────────────────────────────────────────
//
// ALREADY_FIXED and DUPLICATE close an issue, and a close is a write the driver
// does not undo. So the closure is refused on everything short of proof: a
// model verdict alone, a partial scope match, evidence from a stale head, a read
// that failed, an implementation PR still open, or a hold a human already put on
// the issue. Missing evidence is gathered first, never assumed (#1789 AC2).

// Refusal is why a resolution was not posted.
type Refusal string

const (
	// RefuseUnproven is a verdict with nothing behind it, or a duplicate that is
	// not a distinct issue that covers the same scope.
	RefuseUnproven Refusal = "unproven"
	// RefusePartial is a scope the evidence only partly covers.
	RefusePartial Refusal = "partial"
	// RefuseStale is evidence read at an earlier head than the base revision.
	RefuseStale Refusal = "stale"
	// RefuseUnread is a read the closure depends on that failed.
	RefuseUnread Refusal = "unread"
	// RefuseOpenPR is an implementation PR still open on the issue.
	RefuseOpenPR Refusal = "open-pr"
	// RefuseHeld is a hold a human already put on the issue.
	RefuseHeld Refusal = "held"
)

// Resolution is the closure of one validator verdict.
type Resolution struct {
	Verdict string // ALREADY_FIXED or DUPLICATE
	Issue   int
	// Canonical is the issue a DUPLICATE names. 0 for ALREADY_FIXED.
	Canonical int
	// Head is the base revision the evidence was read at.
	Head string
	// Scope is the current scope of the issue, one row per piece.
	Scope []string
	// Evidence is what the verdict stands on, one row per proof.
	Evidence []string
}

// Proof is everything a closure may be refused on. Every field is read from the
// provider or from persisted state; none is inferred from a comment.
type Proof struct {
	// Head is the current configured base revision.
	Head string
	// Rows is the regression evidence, read fresh.
	Rows []string
	// Scope is the current scope, read fresh. An empty scope proves nothing.
	Scope []string
	// OpenPRs is the count of implementation PRs still open on the issue.
	OpenPRs int
	// Held is true when a human already holds the issue.
	Held bool
	// Distinct is true when a DUPLICATE's canonical issue is a different issue.
	Distinct bool
	// Covers is true when that canonical issue covers the same scope.
	Covers bool
	// Unread is true when a read the closure depends on failed.
	Unread bool
}

// Verify refuses a resolution that is not proven in full, and returns the first
// refusal it finds. ok is false when there is none.
func Verify(r Resolution, p Proof) (Refusal, bool) {
	if r.Verdict != "ALREADY_FIXED" && r.Verdict != "DUPLICATE" {
		return RefuseUnproven, true
	}
	if p.Unread {
		return RefuseUnread, true
	}
	if len(r.Evidence) == 0 || len(p.Rows) == 0 {
		return RefuseUnproven, true
	}
	if p.Head == "" || r.Head == "" || r.Head != p.Head {
		return RefuseStale, true
	}
	if len(p.Scope) == 0 {
		return RefuseUnproven, true
	}
	if !covers(p.Rows, p.Scope) {
		return RefusePartial, true
	}
	if p.OpenPRs > 0 {
		return RefuseOpenPR, true
	}
	if p.Held {
		return RefuseHeld, true
	}
	if r.Verdict == "DUPLICATE" && (r.Canonical < 1 || !p.Distinct || r.Canonical == r.Issue || !p.Covers) {
		return RefuseUnproven, true
	}
	return "", false
}

// covers reports whether the evidence rows carry every scope row. A partial
// match is not a resolution: the driver does not close what it only partly
// proved.
func covers(rows, scope []string) bool {
	for _, want := range scope {
		want = strings.ToLower(strings.TrimSpace(want))
		if want == "" || !slices.ContainsFunc(rows, func(have string) bool { return passes(have, want) }) {
			return false // a blank scope proves nothing
		}
	}
	return true
}

// passes reports whether a row "<scope>: <status>" is a passing result for
// exactly this scope; a failing status never proves it.
func passes(row, scope string) bool {
	name, status, ok := strings.Cut(strings.ToLower(row), ":")
	if !ok || strings.TrimSpace(name) != scope {
		return false
	}
	return slices.Contains([]string{"pass", "passed", "green", "ok"}, strings.TrimSpace(status))
}

// resolutionFile is the state file that keeps one issue's posted resolution.
const resolutionFile = "talos-resolution"

// Resolved is what was posted, so that a second delivery of the same verdict
// posts nothing again.
type Resolved struct {
	Verdict   string `json:"verdict"`
	Canonical int    `json:"canonical,omitempty"`
	Head      string `json:"head"`
	At        int64  `json:"at"`
}

// Mark records that the resolution of one issue was posted. It reports false
// when the state could not be written, because a close that was not recorded
// would be posted again.
func (k *Keeper) Mark(r Resolved, issue int) bool {
	if issue < 1 || r.Head == "" {
		return false
	}
	path, ok := k.stateFile(resolutionFile, issue)
	if !ok {
		return false
	}
	if r.At == 0 && k.env.Now != nil {
		r.At = k.env.Now().Unix()
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return false
	}
	return k.writeState(path, resolutionFile+"."+num(issue)+".*", append(raw, '\n')) == nil
}

// Resolution reads back the resolution posted for one issue, so that a repeated
// delivery of the same verdict is refused instead of posted twice.
func (k *Keeper) Posted(issue int) (Resolved, bool) {
	var r Resolved
	path, ok := k.stateFile(resolutionFile, issue)
	if !ok {
		return r, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return r, false
	}
	if json.Unmarshal(raw, &r) != nil || r.Head == "" {
		return Resolved{}, false
	}
	return r, true
}

// Same reports whether a repeated verdict carries the same evidence as the one
// already posted: the same verdict at the same head, for the same canonical
// issue. A different answer is a new resolution, not a repeat.
func (s Resolved) Same(r Resolution) bool {
	return s.Verdict == r.Verdict && s.Head == r.Head && s.Canonical == r.Canonical
}
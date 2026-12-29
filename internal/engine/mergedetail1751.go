package engine

import (
	"regexp"

	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/router"
)

// #1751: every `reason=merge-failed` stop line names a bounded cause. The
// words are fixed lower-case words; whatever else arrives (a provider's text, a
// path, a URL, a token, several lines) is replaced by the fallback and never
// printed.

const (
	detailOutcomeUnknown  = "outcome-unknown"      // the merge may or may not have happened
	detailMergeRefused    = "merge-refused"        // the provider refused and gave no usable word
	detailStateUnresolved = "state-unresolved"     // the base or the receipt paths cannot be resolved
	detailBaseChanged     = "base-changed"         // the gate's base is not the run's base
	detailLabelsMissing   = "labels-missing"       // the gate read no usable label set
	detailLabelsBlocked   = "labels-blocked"       // a label set holds pipeline:blocked, needs-owner or an unusable label
	detailHeadMoved       = "head-moved"           // the gate's head is not the run's head
	detailApprovalsLack   = "approvals-incomplete" // a role is missing, stale or never approved
	detailSnapshotBad     = "snapshot-rejected"    // the gate snapshot is for another PR or issue, or the gate still has work
	detailNotAuthorized   = "not-authorized"       // the grant itself was refused
	detailHolderUnread    = "holder-unverified"    // the receipt of another landing could not be cleared
)

var safeDetailRE = regexp.MustCompile(`^[a-z][a-z-]{0,39}$`)

// safeDetail returns word when it is a bounded lower-case word, else fallback.
func safeDetail(word, fallback string) string {
	if safeDetailRE.MatchString(word) {
		return word
	}
	return fallback
}

// authorizeDetail names why authorizeRoute refused a gate that said merge: the
// snapshot's own fault where it has one, else the grant was refused.
func authorizeDetail(a router.Action, head, base string, gate landing.GateResult) string {
	if a.Kind == router.Merge && head != "" && gate.Queue == "" {
		if w := snapshotFault(gate, a.PR, a.Issue, head, base); w != "" {
			return w
		}
	}
	return detailNotAuthorized
}

// knownRefusals are the words a provider adapter writes on its
// `merge-pr: refused reason=<word>` line (internal/ghvcs automerge.go). The line
// is read back from the command's stderr, so only these words are printed: any
// other word, even a well-formed one, is not Talos's own and becomes
// merge-refused.
var knownRefusals = map[string]bool{
	"auto-merge-armed": true, "auto-merge-not-allowed": true, "auto-merge-unread": true,
	"base-modified": true, "base-moved": true, "base-unverified": true, "branch-protection": true,
	"credentials": true, "head-moved": true, "mergeability-unknown": true, "method-not-allowed": true,
	"no-permission": true, "no-reason-given": true, "not-found": true, "not-mergeable": true,
	"unrecognized": true,
}

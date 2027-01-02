package review

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// TrustedInputs is the trusted-inputs proof: everything a QA verdict depends on
// besides the commit it was earned at. A base sync that only moves the merge
// commit keeps the verdict alive while every field is unchanged; a field that
// moves, or that cannot be proven, names itself and the verdict is spent. The
// zero value proves nothing, so it never keeps a verdict alive.
//
// Each field is a digest, empty when that input could not be read. An empty
// field is a change, never a match: nothing is proven without it.
type TrustedInputs struct {
	// Tree is the merged content of the files the pull request changes.
	Tree string
	// Generation is the spec generation the verdict was judged under, empty
	// when the thread carries no spec stamp.
	Generation string
	// Policy is the waiver and review policy the verdict was judged under.
	Policy string
	// Evidence is the evidence set at the verdict's head.
	Evidence string
	// Checks is the required-checks state at the verdict's head.
	Checks string
}

// proofInputs names the proof's fields in the order ChangedInput reports them:
// the tree the verdict judged first, then the spec, policy, evidence and checks
// that must all still hold. optional marks the one field that may legitimately
// be empty -- a thread with no spec stamp -- and so compares equal to itself.
var proofInputs = []struct {
	name     string
	optional bool
	at       func(TrustedInputs) string
}{
	{"tree", false, func(p TrustedInputs) string { return p.Tree }},
	{"spec generation", true, func(p TrustedInputs) string { return p.Generation }},
	{"policy", false, func(p TrustedInputs) string { return p.Policy }},
	{"evidence", false, func(p TrustedInputs) string { return p.Evidence }},
	{"required checks", false, func(p TrustedInputs) string { return p.Checks }},
}

// ChangedInput names the first input that moved between two proofs, or "" when
// every field is identical. A field that is empty on either side is a change --
// tree, policy, evidence and checks must each be proven -- so an empty or
// unreadable proof never keeps a verdict alive.
func (p TrustedInputs) ChangedInput(other TrustedInputs) string {
	for _, input := range proofInputs {
		mine, theirs := input.at(p), input.at(other)
		if mine != theirs {
			return input.name
		}
		if mine == "" && !input.optional {
			return input.name
		}
	}
	return ""
}

// InputsProof builds the trusted-inputs proof at head for pull request pr: the
// merged content of its own files, the spec generation, the policy, the evidence
// set and the required checks. A field that cannot be read is left empty, which
// ChangedInput reports as a change, so an unreadable proof fails closed.
func (g *Gate) InputsProof(ctx context.Context, pr int, head string) (TrustedInputs, error) {
	snap, err := g.Snapshot(ctx, pr)
	if err != nil {
		return TrustedInputs{}, err
	}
	if head != "" {
		snap.Head = head
	}
	proof := TrustedInputs{}
	proof.Tree = g.treeProof(ctx, snap)
	proof.Generation = g.generationProof(ctx, snap)
	proof.Policy = g.policyProof(ctx, snap.Head)
	proof.Evidence = g.evidenceProof(ctx, pr, snap)
	proof.Checks = g.checksProof(ctx, pr)
	return proof, nil
}

// ApprovalHead is the head the named role's approval marker pins, "" when the
// role carries no trusted marker at the pull request. This is the head a QA
// verdict was earned at: the proof below is compared against it, never against a
// guess. An unreadable thread is an empty head, so the verdict is never reused.
func (g *Gate) ApprovalHead(ctx context.Context, pr int, role string) (string, error) {
	snap, err := g.Snapshot(ctx, pr)
	if err != nil {
		return "", err
	}
	reader, err := newMarkerReader(snap.Comments, g.Trust(ctx), g.config.header())
	if err != nil {
		return "", err
	}
	sha, _ := reader.find(role, false)
	reader.finish()
	return sha, nil
}

// QAInputsChanged reports whether a QA verdict earned at verdictHead still
// covers pull request pr, naming the first trusted input that moved -- or the
// first that cannot be proven, so an unreadable proof fails closed. It returns
// "" only when every input the verdict depends on -- the merged tree, spec
// generation, policy, evidence and required checks -- is unchanged, meaning the
// verdict may be reused. A missing verdict head, an unreadable proof or a moved
// input all name themselves; none carries a stale verdict forward.
//
// The verdict-time proof is derived from verdictHead, never from a read taken
// later: the tree and the policy files are read from Git at that head. The spec
// generation and evidence are judged where the verdict is judged (a marker the
// current generation no longer honors, or a lost QA label, leaves the evidence
// unproven), and required checks are proven only by green checks on the current
// head. Each must be provable, so none is carried forward on a claim.
func (g *Gate) QAInputsChanged(ctx context.Context, pr int, verdictHead string) (string, error) {
	if !shaRE.MatchString(verdictHead) {
		return "verdict head", nil
	}
	snap, err := g.Snapshot(ctx, pr)
	if err != nil {
		return "", fmt.Errorf("trusted-inputs proof at the verdict head: %w", err)
	}
	current, err := g.InputsProof(ctx, pr, "")
	if err != nil {
		return "", fmt.Errorf("trusted-inputs proof at the current head: %w", err)
	}
	snap.Head = verdictHead
	verdict := current
	verdict.Tree = g.treeProof(ctx, snap)
	verdict.Policy = g.policyProof(ctx, verdictHead)
	return current.ChangedInput(verdict), nil
}

// RequiredChecksSettled waits up to the configured CI budget for the required
// checks on the current head, and reports false while they are still pending. A
// reuse decision is evaluated only once the new head's checks have settled.
func (g *Gate) RequiredChecksSettled(ctx context.Context, pr int) bool {
	kind, _ := g.readCI(ctx, pr, g.ciWait())
	return kind != ciPending
}

// treeProof is the merged content of the files the pull request changes: a
// digest of each own file's blob at head. A base sync that merges the base into
// a file the pull request owns changes that blob, and the proof with it.
func (g *Gate) treeProof(ctx context.Context, snap Snapshot) string {
	if g.opts.Git == nil || snap.Base == "" || !shaRE.MatchString(snap.Head) {
		return ""
	}
	delta := &deltaReader{git: g.opts.Git, base: snap.Base, head: snap.Head, own: map[string]ownFiles{}}
	own := delta.ownAt(ctx, snap.Head)
	if !own.ok || len(own.files) == 0 {
		return ""
	}
	var names []string
	for file := range own.files {
		names = append(names, file)
	}
	sort.Strings(names)
	out, err := delta.run(ctx, 0, append([]string{"ls-tree", "-r", "-z", snap.Head, "--"}, names...)...)
	if err != nil {
		return ""
	}
	var rows []string
	for _, record := range strings.Split(string(out), "\x00") {
		meta, path, ok := strings.Cut(record, "\t")
		if !ok || !own.files[path] {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 {
			continue
		}
		rows = append(rows, path+":"+fields[2])
	}
	if len(rows) == 0 {
		return ""
	}
	return hexDigest([]byte(strings.Join(rows, "\n")))
}

// generationProof is the spec generation the thread's trusted stamp carries,
// empty when it carries none.
func (g *Gate) generationProof(ctx context.Context, snap Snapshot) string {
	judgments, err := newJudgments(snap.Comments, g.Trust(ctx), g.config.header())
	if err != nil || judgments == nil {
		return ""
	}
	return judgments.epoch
}

// policyFiles are the repository files that carry review and verify policy.
var policyFiles = []string{"talos.pipeline.json", "talos.pipeline.yml", "talos.pipeline.yaml", ".claude-pipeline.yaml"}

// policyProof is the waiver and review policy in force at head: the configured
// waiver entries and guide names, plus the blob of each file that carries the
// repository's policy (the pipeline config and the guides) as it stands at head.
// A policy edit on the pull request or its base moves a blob, so the proof read
// at the verdict head differs from the one at the current head. An unreadable
// file, or no local checkout, leaves the proof empty.
func (g *Gate) policyProof(ctx context.Context, head string) string {
	policy, _, err := g.waivers()
	if err != nil || g.opts.Git == nil || !shaRE.MatchString(head) {
		return ""
	}
	rows := append([]string{}, policy.entries...)
	files := append([]string{}, policyFiles...)
	for guide := range policy.guides {
		rows = append(rows, guide)
		files = append(files, guide)
	}
	for _, file := range files {
		out, exit, err := g.opts.Git.Git(ctx, "rev-parse", "--verify", "-q", head+":"+file)
		switch {
		case err != nil:
			return ""
		case exit == 0:
			rows = append(rows, file+"="+strip(string(out)))
		case exit == 1:
			rows = append(rows, file+"=absent")
		default:
			return ""
		}
	}
	sort.Strings(rows)
	return hexDigest([]byte(strings.Join(rows, "\n")))
}

// evidenceProof is the evidence set at the head: every role's label state. A
// read that fails, or a head that cannot be resolved, leaves it empty.
func (g *Gate) evidenceProof(ctx context.Context, pr int, snap Snapshot) string {
	rows, _, err := g.EvidenceList(ctx, pr, snap.Head)
	if err != nil {
		return ""
	}
	var parts []string
	for _, row := range rows {
		// The QA verdict is the evidence being reused: without it (no label, or a
		// marker the spec generation no longer judges) nothing is proven.
		if row.Role == "qa" && row.State != "present" {
			return ""
		}
		parts = append(parts, row.Role+"="+row.Label+":"+row.State)
	}
	sort.Strings(parts)
	return hexDigest([]byte(strings.Join(parts, "\n")))
}

// checksProof is the required-checks state at the head. Only green is proof: a
// pending, missing or failed read is empty, so it never keeps a verdict alive.
func (g *Gate) checksProof(ctx context.Context, pr int) string {
	kind, names := g.readCI(ctx, pr, -1)
	if kind != ciGreen {
		return ""
	}
	return hexDigest([]byte(kind + "\n" + names))
}

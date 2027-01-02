//go:build darwin || linux

package lanes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The developer brief is a version 2 handoff, written by the driver when a
// developer stage ends and read back as a hint, never as an instruction.

// BriefNow is what this run knows of its own inputs. An empty field is not
// compared.
type BriefNow struct {
	Base string
	Spec *SpecID
}

// BriefPosition is where a developer stage left its checkout: the issue branch
// and its head. Saving the work moves the checkout off both, so it is read first.
type BriefPosition struct {
	Branch, Head string
}

// Position reads the branch and head of the checkout of r for a developer stage
// of the issue. A checkout that is not on an issue branch has none.
func (r *Repo) Position(ctx context.Context, issue int) (BriefPosition, error) {
	var p BriefPosition
	if err := checkIssue(issue); err != nil {
		return p, err
	}
	branch, err := r.branch(ctx)
	if err != nil {
		return p, err
	}
	if issueIn(issueBranchForm, branch) != issue {
		return p, refuse("handoff", "the current branch %q is not an issue-%d branch", branch, issue)
	}
	p.Branch = branch
	p.Head, err = r.commit(ctx, "HEAD")
	return p, err
}

// BriefInput is what the driver knows of a stopped developer stage.
type BriefInput struct {
	Position BriefPosition
	Base    string
	Spec    SpecID
	WIP     WIPID
	Stop    string
	Pending string
}

// headOnBranch is true when the handoff's head is on its branch, the local one
// first, else the one on origin.
func (r *Repo) headOnBranch(ctx context.Context, h Handoff) bool {
	for _, ref := range []string{"refs/heads/" + h.Branch, "refs/remotes/origin/" + h.Branch} {
		tip, err := r.commit(ctx, ref)
		if err != nil {
			return false
		}
		if tip == "" {
			continue
		}
		_, err = r.git(ctx, "merge-base", "--is-ancestor", h.Head, tip)
		return err == nil
	}
	return false
}

// repoID names this clone without naming its path.
func (r *Repo) repoID(ctx context.Context) (string, error) {
	common, err := r.commonDir(ctx)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(common))
	return hex.EncodeToString(sum[:8]), nil
}

// WriteBrief writes the version 2 handoff of a developer stage that stopped, in
// the checkout of r on its issue branch. It keeps the criteria and the last check
// the developer recorded with checkpoint, and calls a criterion verified only when
// that check passed. It makes no VCS call; a rejected brief keeps the previous one.
func (r *Repo) WriteBrief(ctx context.Context, issue int, in BriefInput) error {
	if err := checkIssue(issue); err != nil {
		return err
	}
	branch, head := in.Position.Branch, in.Position.Head
	top, err := r.top(ctx)
	if err != nil {
		return err
	}
	w := r.at(top)
	dir, err := w.handoffDir(ctx)
	if err != nil {
		return err
	}
	id, err := w.repoID(ctx)
	if err != nil {
		return err
	}
	return w.worktreeLock(ctx, func(context.Context) error {
		h, err := w.loadHandoff(dir, issue)
		if err != nil || h.Branch != branch {
			h = Handoff{CriteriaDone: []int{}, CriteriaRemaining: []int{}, Decisions: []string{}}
		}
		h.Version, h.Issue, h.Branch, h.Head, h.Stage = 2, issue, branch, head, "developer"
		h.Repo, h.Base, h.Stop, h.Pending = id, in.Base, in.Stop, in.Pending
		spec, wip := in.Spec, in.WIP
		h.Spec, h.WIP = &spec, &wip
		h.Verified = nil
		if v := h.LastVerify; v != nil && v.RC == 0 && len(v.Failing) == 0 {
			for _, n := range h.CriteriaDone {
				h.Verified = append(h.Verified, Evidence{n, fmt.Sprintf("%s rc=0", v.Cmd)})
			}
		}
		if h.Pending == "" && len(h.CriteriaRemaining) > 0 {
			left := make([]string, len(h.CriteriaRemaining))
			for i, n := range h.CriteriaRemaining {
				left[i] = "AC" + strconv.Itoa(n)
			}
			h.Pending = "criteria left: " + strings.Join(left, ", ")
		}
		if h.NextStep == "" {
			h.NextStep = "continue from the work on the branch; run the spec's Tests: files first"
		}
		h.Time = time.Now().UTC().Format("2006-01-02T15:04:05Z")
		if err := w.handoffCheck().handoff(h, issue); err != nil {
			return fmt.Errorf("%w: %w", ErrHandoffRejected, err)
		}
		data, err := encodeHandoff(h)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrHandoffRejected, err)
		}
		path := filepath.Join(dir, strconv.Itoa(issue)+".json")
		if err := privateDir(dir, path); err != nil {
			return err
		}
		return replaceFile(path, data, 0o600)
	})
}

// ReadBrief returns the brief of an issue when it fits this run, else one word
// for why not: none, version, stale, base-changed or spec-changed. The WIP
// status is returned as written: partial and unsaved are never turned into saved.
func (r *Repo) ReadBrief(ctx context.Context, issue int, now BriefNow) (Handoff, string) {
	if checkIssue(issue) != nil {
		return Handoff{}, "none"
	}
	dir, err := r.handoffDir(ctx)
	if err != nil {
		return Handoff{}, "stale"
	}
	h, err := r.loadHandoff(dir, issue)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Handoff{}, "none"
	case h.Version != 2 && h.Version != 0:
		return Handoff{}, "version"
	case err != nil || h.Version != 2:
		return Handoff{}, "stale"
	}
	id, err := r.repoID(ctx)
	switch {
	case err != nil || h.Repo != id:
		return Handoff{}, "stale"
	case now.Base != "" && h.Base != now.Base:
		return Handoff{}, "base-changed"
	case now.Spec != nil && *now.Spec != *h.Spec:
		return Handoff{}, "spec-changed"
	case !r.headOnBranch(ctx, h):
		return Handoff{}, "stale"
	}
	return h, ""
}

// BriefLines is the brief as plain text lines for a person or a prompt.
func (h Handoff) BriefLines() []string {
	wip := "unknown"
	if h.WIP != nil {
		wip = h.WIP.Status
		if h.WIP.Status == WIPSaved {
			wip += " ref=" + h.WIP.Ref + " commit=" + h.WIP.Commit
		}
	}
	out := []string{"stage: " + h.Stage + ", branch " + h.Branch + ", head " + h.Head, "unfinished work: " + wip}
	if h.Stop != "" {
		out = append(out, "stopped: "+h.Stop)
	}
	if len(h.Verified) == 0 {
		out = append(out, "verified: none recorded")
	}
	for _, v := range h.Verified {
		out = append(out, fmt.Sprintf("verified AC%d: %s", v.Criterion, v.Check))
	}
	if h.Pending != "" {
		out = append(out, "pending: "+h.Pending)
	}
	return append(out, "next safe step: "+h.NextStep)
}

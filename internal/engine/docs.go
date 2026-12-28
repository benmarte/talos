package engine

import (
	"context"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/benmarte/talos"
	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/review"
)

func (f *foreground) docsPublished(ctx context.Context, x *Execution, issue, pr int) bookkeeping.Step {
	// A detached checkout or a switch to another branch is not evidence
	// that this PR got the docs. Do not compare with the pre-stage head:
	// publishing the edits should have moved it.
	if x.work != nil {
		branch, err := NewRepository(x.work.Dir(), f.e.Env).git(ctx, "symbolic-ref", "-q", "HEAD")
		if err == nil {
			ref, err := f.e.Provider.PRHeadBranch(ctx, pr)
			if err == nil && string(branch) == "refs/heads/"+ref+"\n" && x.work.DocsPushed(ctx, ref, "", false) == nil {
				return bookkeeping.Step{}
			}
		}
	}
	if ctx.Err() != nil {
		return f.stopped(ctx)
	}
	line := "docs-work-unpushed issue=" + strconv.Itoa(issue) + " pr=" + strconv.Itoa(pr)
	if x.work != nil {
		line += " path=" + driverLine(x.work.Dir())
	}
	// No approval was recorded: once origin has the work, a rerun goes on.
	return loopError(line + " recovery=push-the-docs-work-to-the-pr-branch-then-rerun")
}

// docsWorkKept names saved docs work of the issue that the head does not hold:
// local commits outside it, or edits on top of them. A docs stage can approve
// the pushed head and commit after that; its approval then still stands, so the
// merge is where that work would be lost (#1687). Unreadable is not published.
func (f *foreground) docsWorkKept(ctx context.Context, issue int, head string) string {
	saved, err := f.e.Lanes.SavedWork(ctx, issue)
	if err != nil {
		return "unreadable"
	}
	repo := NewRepository(f.e.Dir, f.e.Env)
	for _, s := range saved {
		name := s.Ref[strings.LastIndexByte(s.Ref, '/')+1:]
		if name != "docs" && !strings.HasPrefix(name, "docs-") {
			continue
		}
		if _, err := repo.git(ctx, "merge-base", "--is-ancestor", s.Commit+"^1", head); err != nil {
			return s.Ref
		}
		if _, err := repo.git(ctx, "diff", "--quiet", s.Commit+"^1", s.Commit); err != nil {
			return s.Ref
		}
	}
	return ""
}

// docs.paths uses case globs, so a star also consumes slashes. Neither a
// malformed pattern nor a path that cannot be represented one-per-line is
// evidence that docs has nothing to check.
func docsPaths(list, patterns string) ([]string, bool) {
	if !utf8.ValidString(list) || strings.ContainsAny(list, "\x00\r") {
		return nil, false
	}
	globs := strings.Split(strings.ReplaceAll(patterns, "/", "\x00"), "\n")
	var hits []string
	for name := range strings.SplitSeq(strings.TrimSuffix(list, "\n"), "\n") {
		if !gitPath(name) || name == "" || strings.HasPrefix(name, `"`) {
			return nil, false
		}
		key := strings.ReplaceAll(name, "/", "\x00")
		for _, glob := range globs {
			if glob == "" {
				continue
			}
			// Unrecognized shell character classes require the full stage.
			if strings.Contains(glob, "[!") || strings.Contains(glob, "[:") {
				return nil, false
			}
			match, err := path.Match(glob, key)
			if err != nil {
				return nil, false
			}
			if match {
				hits = append(hits, name)
				break
			}
		}
	}
	return hits, true
}

func (f *foreground) docs(ctx context.Context, req *prompt.Request, head string) bookkeeping.Step {
	if decisionKey(f.e.Config, "roles.docs_mode") != "always" {
		if s := f.docsGate(ctx, req, head); s.Kind != "" {
			return s
		}
	}
	// Full docs may commit. Never put it on the driver's base checkout, and
	// never let the driver's checkout keep the branch it needs (#1756).
	if s := f.releaseCheckout(ctx, req.Issue, req.PR); s.Kind != "" {
		return s
	}
	worktree, err := f.e.Lanes.PRWorktree(ctx, req.Issue, req.PR)
	if err != nil || worktree == "" {
		return loopError("worktree-unavailable role=docs")
	}
	if req.Shape == prompt.Restamp {
		local, err := NewRepository(worktree, f.e.Env).Commit(ctx, "HEAD")
		if err != nil || local != head {
			return dispatchFailed("head-moved")
		}
	}
	req.Worktree, req.EmbedChange = worktree, req.Shape == prompt.First
	return bookkeeping.Step{}
}

func (f *foreground) docsGate(ctx context.Context, req *prompt.Request, head string) bookkeeping.Step {
	decision := f.e.docsDecision(ctx, req, head)
	if decision.stop != "" {
		return loopError(decision.stop)
	}
	if decision.summary != "" {
		return f.stampDocs(ctx, req, head, decision.summary)
	}
	return bookkeeping.Step{}
}

type docsDecision struct {
	reason, summary, stop string
}

// Both orchestrators use the same refusal history and stale-stamp evidence.
// A summary is authorization to try a skip stamp at the supplied head only.
func (e *Engine) docsDecision(ctx context.Context, req *prompt.Request, head string) docsDecision {
	scripts, err := e.scriptsDir()
	if err != nil {
		return docsDecision{stop: "state-unavailable"}
	}
	renderer, err := prompt.New(prompt.Options{
		Files: talos.Assets(), Client: promptClient{e.Gate}, Config: e.Config.Get,
		Repo: NewRepository(e.Dir, e.Env), DefaultBranch: e.Base, ScriptsDir: scripts, Checkout: e.Dir,
		ChangeMaxBytes: promptCap(e.Env, "TALOS_PROMPT_CHANGE_MAX_BYTES"),
	})
	if err != nil {
		return docsDecision{stop: "state-unavailable"}
	}
	if renderer.DocsRefusal(ctx, req.PR) != "" {
		return docsDecision{reason: "docs-refusal"}
	}
	files, err := e.Gate.Do(ctx, "pr-files", []string{strconv.Itoa(req.PR)}, nil)
	if err != nil {
		return docsDecision{reason: "fetch-failed"}
	}
	patterns, ok := e.Config.Text("docs.paths")
	if !ok {
		return docsDecision{stop: "config-invalid"}
	}
	paths, known := docsPaths(string(files), patterns)
	if !known {
		return docsDecision{reason: "fetch-failed"}
	}
	if len(paths) == 0 {
		if head == "" {
			return docsDecision{reason: "fetch-failed"}
		}
		return docsDecision{reason: "no-docs-paths", summary: "**No docs change needed.** Nothing in this PR affects the documentation.\n"}
	}
	// A delta only exists relative to a stale stamp on this PR. A missing
	// label, comment, commit, or diff is never a reason to skip the stage.
	full := func() docsDecision {
		req.DocsPaths = []byte(strings.Join(paths, "\n") + "\n")
		return docsDecision{reason: "docs-paths"}
	}
	if head == "" {
		return full()
	}
	check, err := e.Gate.CheckApproval(ctx, req.PR, review.CheckOptions{StaleList: true})
	if err != nil || check.Head != head {
		return full()
	}
	i := slices.IndexFunc(check.Stale, func(a review.StaleApproval) bool {
		return a.Role == "docs" && a.Label == "docs:done" && landing.ValidHead(a.SHA) && a.SHA != head
	})
	if i < 0 {
		return full()
	}
	inputs, state, err := renderer.DocsDelta(ctx, check.Stale[i].SHA, head, paths)
	if err != nil {
		return docsDecision{stop: "state-unavailable"}
	}
	switch state {
	case "ok":
		req.Shape, req.RestampInputs = prompt.Restamp, inputs
		return docsDecision{reason: "docs-delta"}
	case "none":
		return docsDecision{reason: "no-docs-delta", summary: "**No docs change needed.** Nothing changed since the last docs check affects the documentation.\n"}
	default:
		return full()
	}
}

func (f *foreground) stampDocs(ctx context.Context, req *prompt.Request, head, why string) bookkeeping.Step {
	if s := f.beforeWrite(ctx, req.Issue); s.Kind != "" {
		return s
	}
	body := []byte(why)
	stamp, err := f.e.Gate.PostApproval(ctx, review.ApprovalRequest{
		PR: req.PR, Issue: req.Issue, Role: req.Role, Body: body, Judgment: review.Judgment{Head: head},
	})
	if err != nil {
		if checks, ok := strings.CutPrefix(err.Error(), "post-approval: docs refused: required CI failed: "); ok && !stamp.Posted {
			return roundStep(bookkeeping.DocsRound(req.PR, req.Issue, checks))
		}
		return loopError("stamp-failed")
	}
	if !stamp.Stamped || stamp.Head != head {
		return loopError("stamp-failed")
	}
	r := f.keeper.Done(ctx, bookkeeping.Done{Role: req.Role, Issue: req.Issue, PR: req.PR, Summary: body,
		Driver: true, DocsSkip: true, Draft: req.Draft})
	if len(r.Held) != 0 {
		return loopError("write-unverified")
	}
	if !r.OK || r.Next != "continue" {
		return loopError("done-failed")
	}
	return bookkeeping.Step{Kind: bookkeeping.StepNext, Output: r.Output}
}

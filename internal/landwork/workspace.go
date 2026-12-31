// Package landwork connects the landing service to the checkout and board.
package landwork

import (
	"context"
	"fmt"

	"github.com/benmarte/talos/internal/board"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/provider"
)

type Workspace struct {
	repo   *lanes.Repo
	cfg    *config.Config
	client landing.Client
	board  *board.Board
	env    []string
	// Regenerate returns a checked tree, never a commit or a pushed ref.
	Regenerate func(ctx context.Context, pr int, head, tree string, paths []string) (string, error)
	// Note is told what the checkout and the board have to say beside their
	// answer, under the name of the script that said it. Optional.
	Note func(ctx context.Context, name, text string)
}

func (w *Workspace) note(ctx context.Context, name, text string) {
	if w.Note != nil && text != "" {
		w.Note(ctx, name, text)
	}
}

var _ landing.Workspace = (*Workspace)(nil)

// New uses a Repo opened with GitEnv, so checkout, pull and worktree cleanup
// have the same hook policy as the branch sync.
func New(repo *lanes.Repo, c *config.Config, client *provider.Client, b *board.Board, env []string) *Workspace {
	return &Workspace{repo: repo, cfg: c, client: client, board: b, env: lanes.GitEnv(env)}
}

func (w *Workspace) ToBase(ctx context.Context, issue int, landingHead string) landing.Checkout {
	out := landing.Checkout{Issue: issue, State: landing.CheckoutFailed}
	if landingHead == "" {
		out.Reason = "head-unverified"
		return out
	}
	r, err := w.repo.ToBase(ctx, issue, landingHead)
	if err != nil {
		out.Reason = "switch-failed"
		return out
	}
	w.note(ctx, "worktree", r.Deleted)
	out.State, out.Reason, out.KeptBranch = landing.CheckoutState(r.State), r.Reason, r.KeptBranch != ""
	return out
}

func (w *Workspace) RemoveWorktrees(ctx context.Context, issue int) ([]string, error) {
	r, err := w.repo.Remove(ctx, issue)
	var saved []string
	for _, ref := range r.Saved {
		saved = append(saved, fmt.Sprintf("%s: %s (%s)", ref.Ref, ref.Commit, ref.Why))
	}
	for _, kept := range r.Preserved {
		saved = append(saved, fmt.Sprintf("%s: %s", kept.Path, kept.Reason))
	}
	return saved, err
}

func (w *Workspace) MoveBoard(ctx context.Context, issue int, status string) error {
	moveCtx := ctx
	if w.Note != nil {
		moveCtx = provider.WithNotices(ctx, func(line string) { w.note(ctx, "board", line) })
	}
	err := w.board.Move(moveCtx, issue, status)
	if err == nil {
		w.note(ctx, "board", w.board.Skipped(issue, status))
	}
	return err
}

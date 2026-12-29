package engine

import (
	"context"
	"errors"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/router"
)

var errHoldUnread = errors.New("engine: developer question state unavailable")

// questionHold is the developer-question hold of pull request pr (#1766), read
// from the git common directory the landing service merges from, where the
// foreground keeps it. It only reads. A hold that cannot be read holds the PR:
// the word is then HoldQuestion and err says why.
func (e *Engine) questionHold(ctx context.Context, pr, issue int) (string, error) {
	if e.Landing == nil {
		return bookkeeping.HoldQuestion, errHoldUnread
	}
	dir, err := e.Landing.CommonDir(ctx)
	if err != nil {
		return bookkeeping.HoldQuestion, errHoldUnread
	}
	held, err := bookkeeping.QuestionHold(dir, pr, issue)
	if err != nil {
		return bookkeeping.HoldQuestion, err
	}
	return held, nil
}

// nextHold is the answer of `talos next` for an action that would take a
// held PR on: its dispatch, merge, ready step or human-merge handoff (#1766).
// The state is read in common, the directory of the lease ledger, as the
// foreground's keeper does. A held PR is an owner wait; one whose hold cannot
// be read is a stop. ok is false when nothing holds it.
func nextHold(holds bool, common string, a router.Action) (router.Result, bool) {
	if !holds || a.Issue <= 0 {
		return router.Result{}, false
	}
	switch {
	case a.Kind == router.Dispatch, a.Kind == router.Merge:
	case a.Kind == router.Wait && (a.Reason == router.WaitDraft || a.Reason == router.WaitHumanMerge):
	default:
		return router.Result{}, false
	}
	held, err := bookkeeping.QuestionHold(common, a.PR, a.Issue)
	switch {
	case err != nil:
		return router.Result{Stop: &router.Stop{Reason: router.StopStateUnavailable, Issue: a.Issue, Detail: "owner-question-state"}}, true
	case held == "":
		return router.Result{}, false
	}
	on := "pr"
	if a.PR == 0 {
		on = "issue"
	}
	return router.Result{Action: router.Action{Kind: router.Wait, Reason: router.WaitOwner, Issue: a.Issue, PR: a.PR, On: on, Hint: held}}, true
}

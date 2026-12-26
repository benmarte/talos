package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/provider"
	"github.com/benmarte/talos/internal/queue"
)

// filePlan says that the issues are the items of a checklist file: there is no
// host, so no pull request, label or comment to read or to write.
func (e *Engine) filePlan() bool { return decisionKey(e.Config, "vcs.provider") == "file" }

// planNote relays a provider's diagnostic, one escaped line at a time.
func planNote(w io.Writer, key, verb, text string) {
	planNotes(key, verb, text, func(line string) { fmt.Fprintln(w, line) })
}

func planNotes(key, verb, text string, tell func(string)) {
	for line := range strings.SplitSeq(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			tell(strings.TrimSuffix(bookkeeping.Render([]bookkeeping.Line{{Key: "note", Value: key + "=" + verb + " msg=" + line}}), "\n"))
		}
	}
}

// planMerge is the local half of post-merge. A plan cannot show that a pull
// request landed, or that it closes the item. So the item stays open, nothing
// is recorded and nobody is told. The checkout and the item's worktrees are
// the only things put away, under the base lock and this run's own lease.
type planMerge struct {
	e         *Engine
	out, diag io.Writer
}

func (e *Engine) planPostMerge(ctx context.Context, req landing.ManualRequest, stdout, stderr io.Writer) int {
	if req.Handoff {
		// The human's pull request can't be found, so there is nothing to hand over.
		fmt.Fprintln(stdout, "stop reason=handoff-unverified")
		return 1
	}
	if err := e.checkRoute(ctx); err != nil {
		fmt.Fprintln(stdout, "stop reason=config-unreadable")
		return 1
	}
	store, err := e.LeaseStore()
	if err != nil {
		fmt.Fprintln(stdout, "stop reason=lease-unavailable")
		return 1
	}
	release, ok := takePlanLease(ctx, store, req.Issue, !req.Heal)
	if !ok {
		fmt.Fprintln(stdout, "stop reason=lease-held")
		return 1
	}
	p := planMerge{e: e, out: stdout, diag: stderr}
	fmt.Fprintln(stdout, "post_merge=done")
	p.issue(ctx, req.PR, req.Issue, req.Heal)
	members, err := p.do(ctx, "batch-members", strconv.Itoa(req.Issue))
	if provider.ExitCode(err) == 3 {
		p.warn("batch-members-unreadable", fmt.Sprintf("issue=%d", req.Issue))
	}
	for _, field := range strings.Fields(string(members)) {
		n, err := strconv.Atoi(field)
		if err != nil || n <= 0 || n == req.Issue || ctx.Err() != nil {
			continue
		}
		// A member another run works on is that run's to put away.
		done, ok := takePlanLease(ctx, store, n, false)
		if !ok {
			p.warn("lease-held", fmt.Sprintf("issue=%d pr=%d", n, req.PR))
			continue
		}
		p.issue(ctx, req.PR, n, true)
		if !done() {
			p.warn("lease-release-failed", fmt.Sprintf("issue=%d", n))
		}
	}
	if !release() {
		p.warn("lease-release-failed", fmt.Sprintf("issue=%d", req.Issue))
	}
	if ctx.Err() != nil {
		return 1
	}
	return 0
}

// takePlanLease takes the item's lease, or keeps the one this run has. Only a
// lease taken here, or this run's own at the end of its work, is released.
func takePlanLease(ctx context.Context, store *leases.Store, issue int, finished bool) (release func() bool, ok bool) {
	grant, err := store.Ensure(ctx, int64(issue), nil)
	if err != nil {
		return nil, false
	}
	return func() bool {
		if !grant.Acquired && !finished {
			return true
		}
		_, err := store.ReleaseLease(grant.Lease)
		return err == nil
	}, true
}

func (p planMerge) warn(reason, detail string) {
	fmt.Fprintf(p.out, "warn reason=%s %s\n", reason, detail)
}

func (p planMerge) note(verb, text string) { planNote(p.diag, "post-merge", verb, text) }

func (p planMerge) do(ctx context.Context, verb string, args ...string) ([]byte, error) {
	out, err := p.e.Gate.Do(provider.WithNotices(ctx, func(line string) { p.note(verb, line) }), verb, args, nil)
	if err != nil && ctx.Err() == nil {
		p.note(verb, err.Error())
	}
	return out, err
}

func (p planMerge) issue(ctx context.Context, pr, issue int, heal bool) {
	at := fmt.Sprintf("issue=%d", issue)
	if !heal && p.e.syncsSiblings() {
		var rows []json.RawMessage
		if out, err := p.do(ctx, "list-prs"); err != nil || json.Unmarshal(out, &rows) != nil {
			p.warn("siblings-unlisted", at)
		}
	}
	if t := p.e.Gate.Trust(ctx); t.Verify && t.Login == "" && len(t.Authors) == 0 {
		p.warn("trust-unverified", at)
	}
	if _, err := p.do(ctx, "read-comments", strconv.Itoa(issue)); err != nil {
		p.warn("comments-unreadable", at)
	}
	// Whatever a plan would answer here, it isn't the state of a pull request.
	_, _ = p.do(ctx, "pr-closes-issue", strconv.Itoa(pr), strconv.Itoa(issue))
	p.warn("closing-unverified", fmt.Sprintf("%s pr=%d", at, pr))
	fmt.Fprintln(p.out, "recorded=no")
	if ctx.Err() != nil {
		return
	}
	p.checkout(ctx, pr, issue)
	p.remove(ctx, pr, issue)
}

func (e *Engine) syncsSiblings() bool {
	switch decisionKey(e.Config, "merge.queue") {
	case "talos", "github", "native":
		return false
	}
	return decisionKey(e.Config, "merge.auto_sync") == "true"
}

func (p planMerge) checkout(ctx context.Context, pr, issue int) {
	at := fmt.Sprintf("issue=%d", issue)
	failed := func(reason string) {
		fmt.Fprintln(p.out, "checkout=failed")
		p.warn("checkout-return-failed", at+" reason="+reason)
	}
	if err := p.e.WorktreeAccess(ctx, "to-base", issue, pr, ""); err != nil {
		p.note("worktree", "pipeline-worktree: to-base: "+err.Error())
		failed("busy")
		return
	}
	r, err := p.e.Lanes.ToBase(ctx, issue, p.e.landedTip(ctx))
	if err != nil {
		p.note("worktree", "pipeline-worktree: to-base: "+err.Error())
		failed("no-state-line")
		return
	}
	if r.State == "failed" {
		from := r.KeptBranch
		if from == "" {
			from = "the detached HEAD"
		}
		base := p.e.Base
		if base == "" {
			base = "the base branch (none resolved)"
		}
		text := map[string]string{
			"dirty":         from + " has changes to tracked files; checkout left as it is",
			"switch-failed": "could not switch from " + from + " to " + base,
			"pull-failed":   "git pull --ff-only failed on " + base + "; " + from + " kept",
		}[r.Reason]
		detail := r.Detail
		if i := strings.Index(detail, "fatal: "); i > 0 {
			detail = detail[i:] // Git's own words, without the command line
		}
		p.note("worktree", detail)
		p.note("worktree", "pipeline-worktree: to-base: "+text)
		failed(r.Reason)
		return
	}
	p.note("worktree", r.Deleted)
	if r.KeptBranch != "" {
		p.note("worktree", "pipeline-worktree: to-base: kept branch "+r.KeptBranch+" (busy or not merged into the base)")
		p.warn("branch-left", at)
	}
	if r.Saved != "" {
		p.note("worktree", "pipeline-worktree: to-base: local commits kept at "+r.Saved)
	}
	fmt.Fprintln(p.out, "checkout="+r.State)
}

// landedTip is the commit that may lose its branch once the checkout is back
// on the base: HEAD, when the base already has it. With no pull request to
// name the landed head, any other tip keeps its branch, so answer a commit it
// isn't at. (Not the zero ID: Git reads that one as "delete unchecked".)
func (e *Engine) landedTip(ctx context.Context) string {
	repo := NewRepository(e.Dir, e.Env)
	tip, err := repo.oid(ctx, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return strings.Repeat("f", 40)
	}
	for _, ref := range []string{"refs/heads/" + e.Base, "refs/remotes/origin/" + e.Base} {
		if _, err := repo.git(ctx, "merge-base", "--is-ancestor", tip, ref); err == nil {
			return tip
		}
	}
	return strings.Repeat("f", len(tip))
}

func (p planMerge) remove(ctx context.Context, pr, issue int) {
	err := p.e.WorktreeAccess(ctx, "remove", issue, pr, "")
	if err == nil {
		r, rerr := p.e.Lanes.Remove(ctx, issue)
		err = rerr
		for _, ref := range r.Saved {
			name := filepath.Base(ref.Ref)
			io.WriteString(p.out, bookkeeping.Render([]bookkeeping.Line{{Key: "saved_work", Value: fmt.Sprintf(
				"kept why=unrestored ref=%s commit=%s restore=git checkout -b talos-kept-%d-%s %s", ref.Ref, ref.Commit, issue, name, ref.Ref)}}))
		}
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		p.note("worktree", "pipeline-worktree: remove: "+err.Error())
		p.warn("worktree-remove-failed", fmt.Sprintf("issue=%d", issue))
	}
}

// PromptNote is the provider's answer behind a prompt that has no pull request
// head to pin, or "".
func (e *Engine) PromptNote(err error) string {
	var refusal *prompt.Stop
	if !e.filePlan() || !errors.As(err, &refusal) || refusal.Reason != "head-unresolved" || refusal.Err == nil {
		return ""
	}
	var lines []string
	planNotes("gate", "pr-head", refusal.Err.Error(), func(line string) { lines = append(lines, line) })
	return strings.Join(lines, "\n")
}

// queueNotes tells the operator what the provider said beside an answer the
// queue used. The queue itself tells of the calls that failed. A plan has no
// signed-in user, which is a fact of the provider and not a failed lookup, so
// that answer stays quiet.
type queueNotes struct {
	queue.Client
	plan bool
	diag io.Writer
}

func (c queueNotes) Do(ctx context.Context, verb string, args []string, stdin []byte) ([]byte, error) {
	out, err := c.Client.Do(provider.WithNotices(ctx, func(line string) { planNote(c.diag, "gate", verb, line) }), verb, args, stdin)
	if c.plan && verb == "current-user" && provider.ExitCode(err) == 1 {
		err = noPlanUser{}
	}
	return out, err
}

type noPlanUser struct{}

func (noPlanUser) Error() string { return "" }
func (noPlanUser) ExitCode() int { return 1 }

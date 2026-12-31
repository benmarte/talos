package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/router"
)

const worktreeUsage = "usage: talos worktree <remove <n> | sweep [<open-id>...] | list | create <n> <branch> | tag <n> | checkpoint <n> [--local] [--runner R] [--model M] | handoff <n> | save <n> <developer|docs> | save-covers | restore <n> <developer|docs> | to-base <n> | commit-docs <pr> -- <file>... | docs-pushed <branch> [<sha>] | pr-worktree <n> <pr> | free-pr-branch <n> <pr> [--leased] | status>"

type worktreeArgs struct {
	verb       string
	issue, pr  int
	branch     string
	head       string
	stage      lanes.Role
	open       []int
	files      []string
	leased     bool
	checkpoint lanes.CheckpointOptions
}

func parseWorktree(args []string) (a worktreeArgs, ok bool) {
	if len(args) == 0 {
		return a, false
	}
	a.verb, args = args[0], args[1:]
	number := func(s string) int {
		n, err := router.ParseIssue(s)
		if err != nil || n > 999999999 {
			return 0
		}
		return n
	}
	switch a.verb {
	case "list", "status", "save-covers":
		return a, len(args) == 0
	case "sweep":
		for _, raw := range args {
			n := number(raw)
			if n == 0 {
				return a, false
			}
			a.open = append(a.open, n)
		}
		return a, true
	case "docs-pushed":
		if len(args) == 2 {
			a.head = args[1]
		}
		if len(args) < 1 || len(args) > 2 || args[0] == "" {
			return a, false
		}
		a.branch = args[0]
		return a, true
	case "commit-docs":
		if len(args) < 3 || args[1] != "--" {
			return a, false
		}
		a.pr, a.files = number(args[0]), args[2:]
		return a, a.pr != 0
	}
	if len(args) == 0 {
		return a, false
	}
	a.issue, args = number(args[0]), args[1:]
	if a.issue == 0 {
		return a, false
	}
	switch a.verb {
	case "tag", "remove", "handoff", "to-base":
		return a, len(args) == 0
	case "create":
		if len(args) != 1 || args[0] == "" {
			return a, false
		}
		a.branch = args[0]
	case "save", "restore":
		if len(args) != 1 {
			return a, false
		}
		a.stage = lanes.Role(args[0])
		return a, a.stage == lanes.RoleDeveloper || a.stage == lanes.RoleDocs
	case "pr-worktree", "free-pr-branch":
		if a.verb == "free-pr-branch" && len(args) == 2 && args[1] == "--leased" {
			a.leased, args = true, args[:1]
		}
		if len(args) != 1 {
			return a, false
		}
		a.pr = number(args[0])
		return a, a.pr != 0
	case "checkpoint":
		for len(args) > 0 {
			flag := args[0]
			args = args[1:]
			switch flag {
			case "--local":
				a.checkpoint.Local = true
			case "--runner", "--model":
				if len(args) == 0 || strings.HasPrefix(args[0], "--") {
					return a, false
				}
				if flag == "--runner" {
					a.checkpoint.Runner = args[0]
				} else {
					a.checkpoint.Model = args[0]
				}
				args = args[1:]
			default:
				return a, false
			}
		}
	default:
		return a, false
	}
	return a, true
}

// The optional message or handoff may inherit an idle pipe. Go doesn't
// necessarily register inherited descriptors with the poller; use a duplicate
// for the deadline and restore the original descriptor's blocking mode.
func worktreeInput(ctx context.Context, f *os.File) ([]byte, error) {
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice != 0 {
		return nil, err
	}
	if info.Mode()&(os.ModeNamedPipe|os.ModeSocket) != 0 {
		deadline := time.Now().Add(2 * time.Second)
		if err := f.SetReadDeadline(deadline); errors.Is(err, os.ErrNoDeadline) {
			fd, err := syscall.Dup(int(f.Fd()))
			if err != nil {
				return nil, err
			}
			syscall.CloseOnExec(fd)
			if err := syscall.SetNonblock(fd, true); err != nil {
				syscall.Close(fd)
				return nil, err
			}
			f = os.NewFile(uintptr(fd), "worktree-stdin")
			defer f.Close()
			defer syscall.SetNonblock(fd, false)
			if err := f.SetReadDeadline(deadline); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		} else {
			defer f.SetReadDeadline(time.Time{})
		}
		defer context.AfterFunc(ctx, func() { f.SetReadDeadline(time.Unix(1, 0)) })()
	}
	data, err := io.ReadAll(io.LimitReader(f, 16385))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if len(data) == 0 && errors.Is(err, os.ErrDeadlineExceeded) {
		return nil, nil
	}
	return bytes.TrimRight(data, "\n"), err
}

// Validate only the input envelope here. Lanes validates the merged handoff,
// including credentials and size, *after* committing and attempting the push.
// Do not echo the input or a decoder error: either could contain a secret.
func handoffUpdate(data []byte, u *lanes.HandoffUpdate) bool {
	if len(bytes.TrimSpace(data)) == 0 {
		return true
	}
	var fields map[string]json.RawMessage
	if len(data) > 8192 || !utf8.Valid(data) || json.Unmarshal(data, &fields) != nil || fields == nil {
		return false
	}
	for key, raw := range fields {
		var dst any
		switch key {
		case "stage":
			dst = &u.Stage
		case "criteria_done":
			dst = &u.CriteriaDone
		case "criteria_remaining":
			dst = &u.CriteriaRemaining
		case "next_step":
			dst = &u.NextStep
		case "decisions":
			dst = &u.Decisions
		case "last_verify":
			if string(raw) == "null" {
				u.ClearLastVerify = true
				continue
			}
			var v map[string]json.RawMessage
			if json.Unmarshal(raw, &v) != nil || v["cmd"] == nil || v["rc"] == nil {
				return false
			}
			for name, value := range v {
				if name != "cmd" && name != "rc" && name != "failing" || string(value) == "null" {
					return false
				}
			}
			dst = &u.LastVerify
		default:
			return false
		}
		if string(raw) == "null" || json.Unmarshal(raw, dst) != nil {
			return false
		}
		// encoding/json otherwise silently converts null array items to "".
		if key == "decisions" {
			var entries []json.RawMessage
			if json.Unmarshal(raw, &entries) != nil {
				return false
			}
			for _, item := range entries {
				if string(item) == "null" {
					return false
				}
			}
		}
	}
	return true
}

func runWorktreeCommand(ctx context.Context, e *engine.Engine, args []string, stdout, stderr io.Writer) int {
	a, ok := parseWorktree(args)
	if !ok {
		fmt.Fprintln(stderr, worktreeUsage)
		return 2
	}
	if err := e.WorktreeAccess(ctx, a.verb, a.issue, a.pr, a.stage); err != nil {
		return a.failure(ctx, stderr, err)
	}
	// Buffer just the protocol lines, not Git or provider output.
	var out strings.Builder
	code, err := a.run(ctx, e, &out, stderr)
	if err != nil {
		code = a.failure(ctx, stderr, err)
	}
	if out.Len() == 0 {
		return code
	}
	if _, err := io.WriteString(stdout, out.String()); err != nil && code == 0 {
		return 1
	}
	return code
}

func (a worktreeArgs) failure(ctx context.Context, stderr io.Writer, err error) int {
	if ctx.Err() != nil {
		return 130
	}
	if a.verb == "save-covers" {
		return 1
	}
	var refused *lanes.RefusedError
	var git *lanes.GitError
	msg := err.Error()
	switch {
	case errors.As(err, &refused):
		msg = refused.Reason
	case errors.As(err, &git):
		// Neither a commit message nor an authenticated origin belongs here.
		msg = fmt.Sprintf("git failed (exit %d)", git.Code)
	case errors.Is(err, lanes.ErrNoHandoff):
		msg = fmt.Sprintf("no handoff for #%d", a.issue)
	}
	if a.verb == "handoff" && !errors.Is(err, lanes.ErrNoHandoff) {
		msg = fmt.Sprintf("invalid handoff for #%d (%s)", a.issue, msg)
	}
	fmt.Fprintf(stderr, "pipeline-worktree: %s: %s\n", a.verb, worktreeText(msg))
	return 1
}

func worktreeText(s string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, s)
}

func worktreeSize(n int64) string {
	units := "KMGT"
	value := float64((n + 1023) / 1024)
	for value >= 1024 && len(units) > 1 {
		value /= 1024
		units = units[1:]
	}
	precision := 1
	if value == float64(int64(value)) {
		precision = 0
	}
	return strconv.FormatFloat(value, 'f', precision, 64) + units[:1]
}

func (a worktreeArgs) run(ctx context.Context, e *engine.Engine, out, diag io.Writer) (int, error) {
	r := e.Lanes
	switch a.verb {
	case "status":
		s, err := r.Status(ctx)
		if err == nil {
			fmt.Fprintf(out, "pipeline-worktree: status worktrees=%d dirty=%d branches=%d size=%s\n", s.Worktrees, s.Dirty, s.Branches, worktreeSize(s.Bytes))
		}
		return 0, err
	case "list":
		list, err := r.List(ctx)
		if err != nil {
			return 1, err
		}
		for _, harness := range []bool{false, true} {
			for _, w := range list.Worktrees {
				if strings.HasPrefix(w.Branch, "worktree-agent-") != harness {
					continue
				}
				id := "-"
				if !harness {
					id = strconv.Itoa(w.Issue)
				}
				fmt.Fprintf(out, "%s\t%s\t%s\n", id, worktreeText(w.Path), worktreeText(w.Branch))
			}
		}
		if list.Warn {
			limit, _ := e.Config.Text("execution.worktree_warn_threshold")
			fmt.Fprintf(out, "pipeline-worktree: WARNING: %d stale worktrees exceed threshold %s\n", list.Stale, limit)
		}
	case "create", "pr-worktree":
		var path string
		var err error
		if a.verb == "create" {
			path, err = r.Create(ctx, a.issue, a.branch)
		} else {
			path, err = r.PRWorktree(ctx, a.issue, a.pr)
		}
		if err != nil {
			return 1, err
		}
		if strings.ContainsAny(path, "\r\n\t") {
			return 1, errors.New("unsafe worktree path")
		}
		fmt.Fprintln(out, path)
	case "tag":
		top, err := e.WorktreeRoot(ctx)
		if err != nil {
			return 1, err
		}
		if err = r.Tag(ctx, a.issue); err != nil {
			return 1, err
		}
		fmt.Fprintf(out, "pipeline-worktree: tagged %s for issue #%d\n", top, a.issue)
	case "remove":
		result, err := r.Remove(ctx, a.issue)
		for _, w := range result.Preserved {
			printPreserved(out, a.verb, w)
		}
		for _, line := range result.Deleted {
			fmt.Fprintln(out, worktreeText(line))
		}
		for _, w := range result.Removed {
			fmt.Fprintf(out, "pipeline-worktree: removed worktree for issue #%d (%s, %s)\n", a.issue, worktreeText(w.Path), worktreeText(w.Branch))
		}
		if len(result.Removed) == 0 && len(result.Preserved) == 0 && err == nil {
			fmt.Fprintf(out, "pipeline-worktree: no worktree for issue #%d (already clean)\n", a.issue)
		}
		for _, s := range result.Saved {
			fmt.Fprintf(out, "talos:saved-work state=kept why=unrestored ref=%s commit=%s restore=git checkout -b talos-kept-%d-%s %s\n", s.Ref, s.Commit, a.issue, filepath.Base(s.Ref), s.Ref)
		}
		return 0, err
	case "sweep":
		result, err := e.SweepWorktrees(ctx, a.open)
		if errors.Is(err, engine.ErrLandingPending) {
			fmt.Fprintln(out, "sweep=skipped\nwarn reason=landing-pending")
			return 0, nil
		}
		if err != nil {
			return 1, err
		}
		printSweep(out, result)
	case "free-pr-branch":
		hold, err := e.FreePRBranch(ctx, a.issue, a.pr, a.leased)
		if err != nil {
			return 1, err
		}
		fmt.Fprintf(out, "talos:pr-branch state=%s", hold.State)
		if hold.Why != "" {
			fmt.Fprint(out, " why="+hold.Why)
		}
		if hold.Path != "" {
			fmt.Fprint(out, " path="+worktreeText(hold.Path))
		}
		fmt.Fprintln(out)
		if hold.State == "held" {
			return 3, nil
		}
	case "checkpoint", "commit-docs":
		data, err := worktreeInput(ctx, os.Stdin)
		if err != nil {
			return 1, err
		}
		if a.verb == "checkpoint" {
			return a.doCheckpoint(ctx, r, data, out, diag)
		}
		sha, changed, err := e.CommitDocs(ctx, a.pr, string(data), a.files)
		if errors.Is(err, lanes.ErrPushFailed) {
			fmt.Fprintln(diag, "pipeline-worktree: commit-docs: push failed; the commit is kept locally")
			return 3, nil
		}
		if err != nil {
			return 1, err
		}
		state := "nothing to commit"
		if changed {
			state = "pushed"
		}
		fmt.Fprintf(out, "pipeline-worktree: commit-docs #%d %.8s %s\n", a.pr, sha, state)
	case "docs-pushed":
		return 0, e.DocsPushed(ctx, a.branch, a.head)
	case "handoff":
		h, err := r.ReadHandoff(ctx, a.issue)
		if err == nil {
			err = json.NewEncoder(out).Encode(h)
		}
		return 0, err
	case "save-covers":
		if ok, err := r.SaveCovers(ctx); !ok || err != nil {
			return 1, err
		}
	case "save":
		s, err := r.Save(ctx, a.issue, a.stage)
		if err != nil {
			return 1, err
		}
		fmt.Fprintf(out, "talos:saved-work state=%s", s.State)
		switch s.State {
		case lanes.SaveDone:
			fmt.Fprintf(out, " ref=%s commit=%s", s.Ref, s.Commit)
		case lanes.SaveUnsupported:
			fmt.Fprint(out, " why=submodule")
		}
		fmt.Fprintln(out)
	case "restore":
		s, err := r.Restore(ctx, a.issue, a.stage)
		if err != nil {
			return 1, err
		}
		printRestore(out, s)
	case "to-base":
		result, err := e.WorktreeToBase(ctx, a.issue)
		if err != nil {
			return 1, err
		}
		fmt.Fprintf(out, "talos:checkout state=%s", result.State)
		if result.Reason != "" {
			fmt.Fprint(out, " reason="+result.Reason)
			if result.Reason == "dirty" {
				from := result.KeptBranch
				if from == "" {
					from = "the detached HEAD"
				}
				fmt.Fprintf(diag, "pipeline-worktree: to-base: %s has changes to tracked files; checkout left as it is\n", worktreeText(from))
			} else {
				fmt.Fprintf(diag, "pipeline-worktree: to-base: %s; checkout left for recovery\n", result.Reason)
			}
		}
		fmt.Fprintln(out)
		if result.Deleted != "" {
			fmt.Fprintln(diag, worktreeText(result.Deleted))
		}
		if result.Saved != "" {
			fmt.Fprintln(diag, "pipeline-worktree: to-base: kept local commits under", result.Saved)
		}
		if result.State == "returned" && result.KeptBranch != "" {
			fmt.Fprintln(diag, "pipeline-worktree: to-base: kept branch", worktreeText(result.KeptBranch), "(busy or tip not verified at the merged head)")
		}
	}
	return 0, nil
}

func (a worktreeArgs) doCheckpoint(ctx context.Context, r *lanes.Repo, data []byte, out, diag io.Writer) (int, error) {
	a.checkpoint.InvalidUpdate = !handoffUpdate(data, &a.checkpoint.Update)
	result, err := r.Checkpoint(ctx, a.issue, a.checkpoint)
	if err != nil && !errors.Is(err, lanes.ErrPushFailed) && !errors.Is(err, lanes.ErrHandoffRejected) {
		return 1, err
	}
	state, code := "local", 0
	if result.Pushed {
		state = "pushed"
	} else if errors.Is(err, lanes.ErrPushFailed) {
		state, code = "push-failed", 3
		if result.Denied {
			fmt.Fprintln(diag, "pipeline-worktree: checkpoint: push refused: no push access to origin for", worktreeText(result.Branch))
		} else {
			fmt.Fprintln(diag, "pipeline-worktree: checkpoint: push failed; the commit is kept locally")
		}
	}
	fmt.Fprintf(out, "pipeline-worktree: checkpoint #%d %.8s %s\n", a.issue, result.Commit, state)
	if errors.Is(err, lanes.ErrHandoffRejected) {
		why := "could not write the handoff"
		var refused *lanes.RefusedError
		if errors.As(err, &refused) {
			why = refused.Reason
		}
		fmt.Fprintln(diag, "pipeline-worktree: checkpoint: handoff rejected (advisory), previous kept:", worktreeText(why))
		code = 4
	}
	return code, nil
}

func printRestore(out io.Writer, s lanes.RestoreResult) {
	fmt.Fprintf(out, "talos:saved-work state=%s", s.State)
	switch s.State {
	case lanes.RestoreKept:
		fmt.Fprintf(out, " why=%s ref=%s commit=%s", s.Why, s.Ref, s.Commit)
	case lanes.RestoreDone:
		branch := s.Branch
		if branch == "" {
			branch = "none"
		}
		fmt.Fprintf(out, " commit=%s branch=%s", s.Commit, worktreeText(branch))
		if len(s.Merge) > 0 {
			fmt.Fprint(out, " merge="+s.Merge[0])
		}
	}
	fmt.Fprintln(out)
	for _, held := range s.Held {
		fmt.Fprintf(out, "talos:saved-work state=held why=guarded-config path=%s base=%s ref=%s commit=%s\n", worktreeText(held.Path), held.From, s.Ref, s.Commit)
	}
	for _, old := range s.Older {
		fmt.Fprintf(out, "talos:saved-work state=kept why=older ref=%s commit=%s\n", old.Ref, old.Commit)
	}
}

func printPreserved(out io.Writer, verb string, w lanes.Preserved) {
	path := worktreeText(w.Path)
	switch w.Reason {
	case "current-checkout":
		fmt.Fprintf(out, "pipeline-worktree: refusing to %s the current checkout (%s)\n", verb, path)
	case "lane-home":
		fmt.Fprintf(out, "pipeline-worktree: refusing to %s lane home %s (.talos-lane-home present)\n", verb, path)
	case "open":
		fmt.Fprintf(out, "pipeline-worktree: keeping worktree for issue #%d (%s) — open\n", w.Issue, path)
	default:
		reason := strings.ReplaceAll(w.Reason, "status-failed", "status failed")
		fmt.Fprintf(out, "pipeline-worktree: preserving worktree for issue #%d (%s, %s) — reason: %s\n", w.Issue, path, worktreeText(w.Branch), worktreeText(reason))
	}
}

func printSweep(out io.Writer, s lanes.SweepResult) {
	if s.LanesShared {
		fmt.Fprintln(out, "pipeline-worktree: multiple lanes share this repo — skipping sweep. To override: TALOS_SWEEP_ALL_LANES=1 talos worktree sweep ...")
		return
	}
	for _, w := range s.Removed {
		if w.Issue == 0 {
			fmt.Fprintf(out, "pipeline-worktree: swept unidentified worktree (%s)\n", worktreeText(w.Path))
		} else {
			fmt.Fprintf(out, "pipeline-worktree: swept worktree for issue #%d (%s)\n", w.Issue, worktreeText(w.Path))
		}
	}
	kept := 0
	for _, w := range s.Preserved {
		printPreserved(out, "sweep", w)
		if w.Reason != "lane-home" && w.Reason != "current-checkout" {
			kept++
		}
	}
	if s.BranchesUnread {
		fmt.Fprintln(out, "pipeline-worktree: sweep: could not list open PRs -- skipping stale local-branch cleanup")
	}
	for _, branch := range s.Branches {
		fmt.Fprintln(out, "pipeline-worktree: deleted stale local branch", worktreeText(branch))
	}
	fmt.Fprintf(out, "talos:worktree-sweep removed=%d kept=%d freed=%s branches_deleted=%d", len(s.Removed), kept, worktreeSize(s.Freed), len(s.Branches))
	if len(s.Branches) != 0 {
		fmt.Fprint(out, " branches="+worktreeText(strings.Join(s.Branches, ",")))
	}
	fmt.Fprintln(out)
}

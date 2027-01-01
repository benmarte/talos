package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/criteria"
	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/router"
)

func writeClaim(out io.Writer, claim leases.Claim) int {
	if claim.Unknown && claim.Outcome == leases.ClaimLost {
		// A lost reply might yet assign the issue to us as well.
		return pipelineStop(out, "claim-unknown", 1)
	}
	var value string
	switch claim.Outcome {
	case leases.ClaimOff:
		value = "off reason=" + claim.Reason
	case leases.ClaimTaken, leases.ClaimOwned, leases.ClaimLost:
		value = string(claim.Outcome) + " owner=" + claim.Owner
	case leases.ClaimUnclaimed:
		value = "unclaimed reason=not-assignable"
	case leases.ClaimUnreadable, leases.ClaimReleaseFailed, leases.ClaimUnknown:
		return pipelineStop(out, "claim-"+string(claim.Outcome), 1)
	default:
		return pipelineStop(out, "state-unavailable", 1)
	}
	if _, err := io.WriteString(out, bookkeeping.Render([]bookkeeping.Line{{Key: "claim", Value: value}})); err != nil {
		return 1
	}
	return 0
}

func writeNext(out io.Writer, r router.Result) int {
	if r.Stop != nil {
		if _, err := fmt.Fprintln(out, r.Stop); err != nil {
			return 1
		}
		switch r.Stop.Reason {
		case router.StopUsage:
			return 2
		case router.StopDuplicatePR:
			return 0
		case router.StopContextBudget:
			if _, err := fmt.Fprintln(out, "resume=/talos:pipeline"); err != nil {
				return 1
			}
			return 0
		}
		return 1
	}
	line := r.Action.String()
	if ref := r.Action.Ref(); ref != "" {
		line += " ref=" + ref
	}
	if strings.HasSuffix(line, "[truncated]") {
		line += "\nwarn reason=value-truncated key=action"
	}
	if _, err := fmt.Fprintln(out, line); err != nil {
		return 1
	}
	return 0
}

func fixRoundArgs(args []string) (bookkeeping.GateAsk, bool) {
	var ask bookkeeping.GateAsk
	if len(args) != 2 && len(args) != 4 && len(args) != 5 {
		return ask, false
	}
	issue, err := router.ParseIssue(args[0])
	if err != nil {
		return ask, false
	}
	ask.Issue, ask.Stage = issue, args[1]
	switch ask.Stage {
	case "developer", "qa", "reviewer", "security", "docs", "validator", "pm", "adversarial":
	default:
		return ask, false
	}
	if len(args) > 2 {
		ask.PR, err = router.ParseIssue(args[3])
		if err != nil || args[2] != "--pr" {
			return ask, false
		}
		ask.Answered = os.Getenv("TALOS_GATE_OWNER_PR") == args[3]
		if reviewed := os.Getenv("TALOS_GATE_REVIEWED"); reviewed != "" {
			ask.Reviewed = strings.Split(reviewed, ",")
		}
	}
	if len(args) == 5 {
		if args[4] != "--conflict" || ask.Stage != "developer" {
			return ask, false
		}
		ask.Conflict = true
	}
	return ask, true
}

type manualAction struct {
	issue int
	done  *bookkeeping.Done
	file  string
	gate  *bookkeeping.GateAsk
}

func (a manualAction) run(ctx context.Context, e *engine.Engine, verb string, args []string, stdout, stderr io.Writer) int {
	if a.done != nil {
		if a.file == "-" {
			text, err := readSummary(a.file, os.Stdin)
			if err != nil {
				return pipelineStop(stdout, "file-unreadable", 1)
			}
			a.done.Summary = text
		}
		if len(a.done.Summary) == 0 {
			return pipelineStop(stdout, "summary-empty", 1)
		}
		a.done.Dispatch = os.Getenv("TALOS_DISPATCH_ID")
		a.done.FixRound = os.Getenv("TALOS_DONE_SHAPE") == "fix-round"
	}
	store, err := e.LeaseStore()
	if err != nil {
		return pipelineStop(stdout, "ledger-unavailable", 1)
	}
	switch verb {
	case "lease":
		out, code := store.Verb(ctx, args)
		if _, err := stdout.Write(out); err != nil && code == 0 {
			return 1
		}
		return code
	case "next":
		// Protocol warnings accompany an action; diagnostics (notably a
		// reclaimed dead holder) stay on stderr even if routing later stops.
		var warnings []bookkeeping.Line
		e.Warn = func(line string) {
			if value, ok := strings.CutPrefix(line, "warn reason="); ok {
				warnings = append(warnings, bookkeeping.Line{Key: "warn", Value: "reason=" + value})
			} else {
				fmt.Fprintln(stderr, line)
			}
		}
		r, err := e.TakeNext(ctx, store, a.issue)
		if ctx.Err() != nil {
			return pipelineStop(stdout, "interrupted", 130)
		}
		if err != nil {
			if stop := router.StopFor(err); stop != nil {
				return writeNext(stdout, router.Result{Stop: stop})
			}
			return pipelineStop(stdout, "state-unavailable", 1)
		}
		if len(warnings) != 0 && (r.Stop == nil || r.Stop.Reason == router.StopContextBudget) {
			if _, err := io.WriteString(stdout, bookkeeping.Render(warnings)); err != nil {
				return 1
			}
		}
		return writeNext(stdout, r)
	}
	k, err := e.Bookkeeper(ctx, store)
	if err != nil {
		return pipelineStop(stdout, "state-unavailable", 1)
	}
	// Keep accepts the session PID of an LLM loop, unlike Ensure, and never
	// replaces another operator's grant. A one-shot gate only borrows a lease;
	// an existing session keeps its lease across the correction.
	grant, err := store.Keep(ctx, int64(a.issue))
	if err != nil {
		if ctx.Err() != nil {
			return pipelineStop(stdout, "interrupted", 130)
		}
		if wait := leases.WaitLine(err); wait != "" {
			fmt.Fprintln(stdout, "stop "+wait)
			return 1
		}
		return pipelineStop(stdout, "lease-unavailable", 1)
	}
	var output string
	var code int
	var held []bookkeeping.Held
	keep := false
	if grant.Acquired {
		defer func() {
			if !keep {
				if _, err := store.ReleaseLease(grant.Lease); err != nil {
					fmt.Fprintln(stderr, "warn reason=lease-release-failed issue="+strconv.Itoa(a.issue))
				}
			}
		}()
	}
	status, err := store.Check(int64(a.issue))
	if err != nil || status.Lease == nil || status.Lease.PID != grant.Lease.PID || status.Lease.Held != grant.Lease.Held {
		return pipelineStop(stdout, "lease-lost", 1)
	}
	if ctx.Err() != nil {
		return pipelineStop(stdout, "interrupted", 130)
	}
	if a.done != nil {
		r := k.Done(ctx, *a.done)
		// Done releases the lease on completion, except for a redispatch
		// which deliberately retains it. Do not race the next holder.
		keep = r.OK
		output, code, held = r.Output, r.Exit, r.Held
	} else {
		r := k.Gate(ctx, *a.gate)
		output, code, held = r.Output, r.Exit, r.Held
	}
	if len(held) != 0 || len(k.Held()) != 0 {
		keep = true
		return pipelineStop(stdout, "write-unverified", 1)
	}
	if ctx.Err() != nil {
		return pipelineStop(stdout, "interrupted", 130)
	}
	if _, err := io.WriteString(stdout, output); err != nil && code == 0 {
		return 1
	}
	return code
}

func readSummary(name string, stdin *os.File) ([]byte, error) {
	f := stdin
	if name != "-" {
		var err error
		f, err = os.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return nil, err
		}
		defer f.Close()
	}
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice != 0 || name != "-" && !info.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	return io.ReadAll(io.LimitReader(f, 65536))
}

func criteriaStdin(args []string) bool {
	if len(args) != 2 {
		return false
	}
	switch args[0] {
	case "spec-check":
		switch args[1] {
		case "-", "--document", "/dev/stdin", "/dev/fd/0", "/proc/self/fd/0":
			return true
		}
	case "marker-rows":
		return args[1] == "-"
	case "revise-spec":
		return args[1] != "" && strings.Trim(args[1], "0123456789") == ""
	}
	return false
}

func runCriteria(ctx context.Context, c *criteria.Engine, args []string, stdin *os.File, stdout, stderr io.Writer) int {
	var input []byte
	if ctx.Err() != nil {
		return 130
	}
	if criteriaStdin(args) {
		info, err := stdin.Stat()
		if err != nil || info.Mode()&os.ModeCharDevice != 0 {
			fmt.Fprintln(stderr, "pipeline-criteria: pipe the input on stdin")
			return 1
		}
		input, err = io.ReadAll(stdin)
		if err != nil {
			fmt.Fprintln(stderr, "pipeline-criteria: unreadable stdin")
			return 1
		}
	}
	var result criteria.Transcript
	if path := os.Getenv("TALOS_QA_RESULTS"); path != "" && len(args) > 0 && args[0] == "qa-run" {
		result = qaWithResults(ctx, c, args, path)
	} else {
		result = c.Verb(ctx, args, input)
	}
	if _, err := io.WriteString(stderr, result.Stderr); err != nil && result.ExitCode == 0 {
		result.ExitCode = 1
	}
	if _, err := io.WriteString(stdout, result.Stdout); err != nil && result.ExitCode == 0 {
		return 1
	}
	return result.ExitCode
}

// runQA is the test seam for the one qa-run a call makes.
var runQA = func(ctx context.Context, c *criteria.Engine, req criteria.QARunRequest) criteria.QARun {
	return c.QARun(ctx, req)
}

// Verb projects QARun onto its transcript. When a driver needs the raw lines,
// keep the typed result from the same invocation, never re-run a test command.
func qaWithResults(ctx context.Context, c *criteria.Engine, args []string, path string) criteria.Transcript {
	usage := func() criteria.Transcript { return c.Verb(ctx, args[:1], nil) }
	if len(args) < 3 || len(args)%2 == 0 {
		return usage()
	}
	req := criteria.QARunRequest{Issue: args[1], PR: args[2]}
	for i := 3; i < len(args); i += 2 {
		switch args[i] {
		case "--base":
			req.Base = args[i+1]
		case "--ack-changed":
			req.AckChanged = args[i+1]
			if !criteria.ValidAckReason(req.AckChanged) {
				return usage()
			}
		default:
			return usage()
		}
	}
	refuse := criteria.Transcript{Stderr: "pipeline-criteria: qa-run: unsafe or unwritable results file\n", ExitCode: criteria.ExitFail}
	if path != filepath.Clean(path) || !filepath.IsAbs(path) && !filepath.IsLocal(path) {
		return refuse
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(c.Dir, path)
	}
	// TALOS_QA_RESULTS names a private per-dispatch directory. Each call
	// claims the next number before any test runs and publishes only to the
	// result file of that claim, so a second call never meets the first's file.
	root, err := realDirectory(path, c.Dir)
	if err != nil {
		return refuse
	}
	defer root.Close()
	// Pin a private scratch directory before the PR's own commands run.
	// No pre-existing file (including a link or stale result) is overwritten.
	info, err := root.Stat(".")
	if err != nil || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return refuse
	}
	call, err := claimQACall(root)
	if err != nil {
		return refuse
	}
	result := filepath.Join(path, "result."+strconv.Itoa(call))
	r := runQA(ctx, c, req)
	if r.Results != "" {
		// Tests can move the directory or relax its permissions. Don't
		// report a verdict whose driver would consume a different file.
		reopened, err := realDirectory(path, c.Dir)
		if err != nil {
			return refuse
		}
		current, err := reopened.Stat(".")
		reopened.Close()
		if err != nil || !os.SameFile(info, current) || current.Mode().Perm()&0077 != 0 || current.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return refuse
		}
		if err := publishQAResults(root, result, r.Results); err != nil {
			return refuse
		}
	}
	return r.Transcript
}

// claimQACall reserves the next call number with an exclusive, link-refusing
// create. It runs before any test, so a killed call still counts as the latest.
func claimQACall(root *os.Root) (int, error) {
	for range 64 {
		dir, err := root.Open(".")
		if err != nil {
			return 0, err
		}
		names, err := dir.Readdirnames(-1)
		dir.Close()
		if err != nil {
			return 0, err
		}
		next := 1
		for _, name := range names {
			if n, ok := strings.CutPrefix(name, "call."); ok {
				if v, err := strconv.Atoi(n); err == nil && v >= next {
					next = v + 1
				}
			}
		}
		f, err := root.OpenFile("call."+strconv.Itoa(next), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
		if err == nil {
			return next, f.Close()
		}
		if !os.IsExist(err) {
			return 0, err
		}
	}
	return 0, os.ErrExist
}

// Link the finished file, not an open writer. Unlike rename this fails if
// anything appeared at the target while QA was running.
func publishQAResults(root *os.Root, path, text string) error {
	temp := ".talos-qa." + rand.Text()
	f, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(temp)
	written, err := f.Stat()
	if err == nil {
		_, err = f.WriteString(text)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	// Go 1.24 has no Root.Link. Match both names against the descriptor
	// created inside the pinned directory.
	source := filepath.Join(filepath.Dir(path), temp)
	if named, err := os.Lstat(source); err != nil || !os.SameFile(written, named) {
		return os.ErrInvalid
	}
	if err := os.Link(source, path); err != nil {
		return err
	}
	if named, err := root.Lstat(filepath.Base(path)); err != nil || !os.SameFile(written, named) {
		return os.ErrInvalid
	}
	return nil
}

// Descend by pinned descriptors: a checkout must not redirect a scratch write
// or a lane cleanup through any intermediate symlink.
// When checkout is set, the directory must also be outside every worktree.
func realDirectory(path, checkout string) (*os.Root, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, os.ErrInvalid
	}
	var forbidden os.FileInfo
	if checkout != "" {
		var err error
		forbidden, err = os.Stat(checkout)
		if err != nil {
			return nil, err
		}
	}
	if runtime.GOOS == "darwin" && (path == "/tmp" || strings.HasPrefix(path, "/tmp/") || strings.HasPrefix(path, "/var/")) {
		path = "/private" + path
	}
	root, err := os.OpenRoot("/")
	if err != nil {
		return nil, err
	}
	for part := range strings.SplitSeq(strings.TrimPrefix(path, "/"), "/") {
		info, err := root.Lstat(part)
		if err != nil {
			root.Close()
			return nil, err
		}
		if !info.IsDir() || forbidden != nil && os.SameFile(forbidden, info) {
			root.Close()
			return nil, os.ErrInvalid
		}
		next, err := root.OpenRoot(part)
		root.Close()
		if err != nil {
			return nil, err
		}
		if pinned, err := next.Stat("."); err != nil || !os.SameFile(info, pinned) {
			next.Close()
			return nil, os.ErrInvalid
		}
		if forbidden != nil {
			if _, err := next.Lstat(".git"); !os.IsNotExist(err) {
				next.Close()
				return nil, os.ErrInvalid
			}
		}
		root = next
	}
	return root, nil
}

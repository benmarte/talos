package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/leases"
)

// RunOptions describes one driver process, not a worker pool. A refill uses
// the same checkout, control record, policy and pass budget for its entire list.
type RunOptions struct {
	Issue, MaxIterations int
	Lane, Refill         string
	Resume               string // the ID of an ended run to go on with, under its pinned settings (#1712)
	WaitRetry            bool
	Program              string
	Stdout, Stderr       io.Writer
}

type RunResult struct {
	Line                string
	Failure             string // why a stage could not be run, in one word
	Detail              string // a turn-limit failure's key=value facts, else ""
	Exit, Passes, Issue int
}

type runProcess struct {
	opt     RunOptions
	root    string
	since   time.Time
	lane    *lanes.Lane
	origin  *lanes.Repo
	hold    *lanes.Run
	park    *lanes.Run
	pending []int
	page    control.Handoff
	point   control.Checkpoint
	driver  *control.Driver
	leases  *leases.Store
	mapOff  bool
	noted   []string // the configuration's warnings, each told once a run
	resume  *resumeRecord
}

func driverLine(line string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, line)
}

func (p *runProcess) warn(line string) {
	fmt.Fprintln(p.opt.Stderr, driverLine(line))
}

func runRefusal(reason string) RunResult {
	return RunResult{Line: "stop reason=" + driverLine(reason), Exit: 1}
}

func (p *runProcess) prepare(detached bool) bool {
	o := &p.opt
	if o.MaxIterations == 0 {
		o.MaxIterations = 20
	}
	if o.MaxIterations < 1 || o.Issue < 0 || o.Issue > 999999999 || detached && (o.Issue == 0 || o.WaitRetry) {
		return false
	}
	if o.Lane != "" && o.Lane != "auto" {
		if !filepath.IsAbs(o.Lane) {
			o.Lane = filepath.Join(p.root, o.Lane)
		}
		if info, err := os.Stat(o.Lane); err != nil || !info.IsDir() {
			return false
		}
	}
	if o.Refill != "" {
		if o.Lane == "" || o.Issue != 0 || o.WaitRetry || detached {
			return false
		}
		q, err := lanes.ParseRefill(o.Refill)
		if err != nil {
			return false
		}
		p.pending = append([]int{q.Current}, q.Rest...)
		o.Issue = q.Current
	}
	return true
}

// Admission catches signals before the first lane claim. After Start, Signals
// handles TERM as a graceful stop unless this driver's watcher requested now.
func admissionSignals(parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(parent)
	caught := make(chan os.Signal, 1)
	signal.Notify(caught, os.Interrupt, syscall.SIGTERM, syscall.SIGPIPE)
	go func() {
		select {
		case sig := <-caught:
			if sig == os.Interrupt {
				cancel(control.ErrInterrupted)
			} else {
				cancel(control.ErrAborted)
			}
		case <-ctx.Done():
		}
	}()
	return ctx, func() {
		signal.Stop(caught)
		cancel(context.Canceled)
	}
}

func interruptedRun(ctx context.Context, r RunResult) RunResult {
	if ctx.Err() == nil {
		return r
	}
	r.Exit = control.ExitCode(context.Cause(ctx), 1)
	if !strings.HasPrefix(r.Line, "stop reason=work-unsaved") {
		r.Line = "stop reason=interrupted"
		if errors.Is(context.Cause(ctx), control.ErrAborted) {
			r.Line = "stop reason=aborted"
		}
	}
	return r
}

// Run owns the process group for one invocation. All repository operations
// receive the selected directory explicitly, including the control watcher.
func Run(parent context.Context, dir string, env []string, opt RunOptions) (result RunResult) {
	if opt.Stdout == nil {
		opt.Stdout = io.Discard
	}
	if opt.Stderr == nil {
		opt.Stderr = io.Discard
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return runRefusal("state-unavailable")
	}
	if env == nil {
		env = os.Environ()
	}
	detached := envValue(env, control.EnvDetached) != ""
	p := &runProcess{opt: opt, root: root, since: time.Now()}
	if !p.prepare(detached) {
		return RunResult{Line: "stop reason=usage", Exit: 2}
	}
	if len(p.pending) != 0 {
		defer p.reportRemaining()
	}
	if parent.Err() != nil {
		return interruptedRun(parent, RunResult{})
	}
	if detached != (os.Getenv(control.EnvDetached) != "") {
		return RunResult{Line: control.UnavailableLine, Exit: 1}
	}
	// Refuse a nested stage before stripping the inherited dispatch identity.
	if (&Engine{Env: env}).mergeReadOnly() {
		return runRefusal("result-readonly")
	}
	env, ok := runEnvironment(root, env)
	if !ok {
		return runRefusal("config-unreadable")
	}
	if err := control.LeadGroup(); err != nil {
		return RunResult{Line: control.UnavailableLine, Exit: 1}
	}
	admit, restore := admissionSignals(parent)
	defer restore()
	defer func() {
		if p.driver == nil {
			result = interruptedRun(admit, result)
		}
	}()
	e, reason := p.discover(admit, root, env, p.warn)
	if reason != "" {
		return runRefusal(reason)
	}
	if p.opt.Resume != "" {
		if reason := p.loadResume(e, root); reason != "" {
			return runRefusal(reason)
		}
	}
	defer p.releaseCheckout(parent)
	if p.opt.Lane != "" {
		p.origin = e.Lanes
		req := lanes.ClaimRequest{}
		if p.opt.Lane != "auto" {
			req.Dir = p.opt.Lane
		}
		p.lane, err = e.Lanes.ClaimLane(admit, req)
		if err != nil {
			var none *lanes.NoLaneError
			if !errors.As(err, &none) {
				return runRefusal("lane-unavailable")
			}
			for _, skipped := range none.Lanes {
				p.warn(fmt.Sprintf("no-free-lane path=%s reason=%s free=%s", skipped.Path, skipped.Reason, skipped.Free))
			}
			if none.Create != nil {
				// Why no new lane was made, such as the lane limit (#1687).
				p.warn("no-free-lane create=refused detail=" + none.Create.Error())
			}
			return RunResult{Line: "stop action=wait reason=no-free-lane"}
		}
		if p.lane.Path != e.Dir {
			e, reason = p.discover(admit, p.lane.Path, env, p.warn)
			if reason != "" {
				return runRefusal(reason)
			}
		}
	}
	// TakeCheckout writes the common run record AND the driver's group birth.
	// control.TakeCheckout is an alternative writer of that same PID file.
	retry := !detached && p.opt.Refill == "" && (opt.WaitRetry || decisionKey(e.Config, "run.on_wait") == "retry")
	if refusal := p.takeCheckout(admit, e, retry); refusal.Line != "" {
		return refusal
	}
	state, err := e.Lanes.StateDir(admit)
	if err != nil {
		return runRefusal("scratch-unavailable")
	}
	if control.StopRequested(state, p.since.UnixNano()) {
		return RunResult{Line: "stop reason=stop-requested"}
	}
	e, remote, reason := p.seal(admit, e, p.hold.Path, state)
	if reason != "" {
		return runRefusal(reason)
	}
	if p.lane != nil {
		defer p.leaveLane(parent, e)
	}
	p.opt.WaitRetry = !detached && p.opt.Refill == "" && (opt.WaitRetry || decisionKey(e.Config, "run.on_wait") == "retry")
	p.leases, err = e.LeaseStore()
	if err != nil {
		return runRefusal("lease-unavailable")
	}
	if reason := p.rescue(admit, e); reason != "" {
		return runRefusal(reason)
	}
	if config.CheckRun(admit, e.Dir, e.Env) != nil {
		return runRefusal("config-unreadable")
	}
	if control.StopRequested(state, p.since.UnixNano()) {
		return RunResult{Line: "stop reason=stop-requested"}
	}
	start := p.controlOptions(e, p.hold.Path, state, remote)
	store := control.Store{Home: filepath.Dir(e.Config.Sources().SecretsPath)}
	p.driver, err = store.Start(admit, start)
	ctx, stop := p.driver.Signals(parent)
	defer stop()
	if admit.Err() != nil {
		ctx = admit
	}
	defer func() {
		result = interruptedRun(ctx, result)
		if strings.Contains(result.Line, "config-mutated") {
			// A stage changed a guarded file: its record may be one of them.
			_ = p.driver.DropResume()
		}
		p.finish(context.WithoutCancel(parent), e, result)
		// Unlike cleanup, an optional retrospective must still honor
		// cancellation. Its diagnostics never change the driver's verdict.
		if result.Exit == 0 && p.page.Dir != "" && strings.HasPrefix(result.Line, "stop ") &&
			result.Line != "stop reason=stop-requested" && !p.driver.StopPending() &&
			decisionKey(e.Config, "retro.every_merges") != "" && decisionKey(e.Config, "events.enabled") == "true" &&
			config.CheckRun(ctx, e.Dir, e.Env) == nil {
			e.retroEveryMerges(ctx, p.opt.Stderr, p.opt.Stderr)
		}
	}()
	if err != nil {
		if detached {
			return RunResult{Line: control.UnavailableLine, Exit: 1}
		}
		if len(start.Watcher) != 0 || !e.filePlan() {
			p.warn("talos: run control unavailable; use run --stop for this clone")
		}
	}
	if ctx.Err() != nil {
		return interruptedRun(ctx, RunResult{})
	}
	if path := p.driver.StopFile(); path != "" {
		e.Env = append(e.Env, control.EnvLaneStop+"="+path)
	}
	p.saveResume(e)
	p.beginHandoff(start)
	ctx = context.WithValue(ctx, checkpointKey{}, p)
	if p.opt.Refill != "" {
		return p.refill(ctx, e)
	}
	return runForeground(ctx, e, p.opt, p.driver)
}

func (p *runProcess) controlOptions(e *Engine, top, state, remote string) control.StartOptions {
	text := func(key string) string { s, _ := e.Config.Text(key); return s }
	o := control.StartOptions{Issue: p.opt.Issue, StateDir: state, Worktree: top, Since: p.since.UnixNano(),
		Visible: text("map.enabled") == "true", Slug: control.ProjectSlug(text("vcs.provider"), text("vcs.repo"), remote,
			text("vcs.azure.org_url"), text("vcs.azure.project"), top)}
	if filepath.IsAbs(p.opt.Program) {
		// A plan's run ends at its first read, before any stage. In the
		// foreground there is nothing to interrupt, so no process is started to
		// watch it. A detached run answers through its watcher.
		if !e.filePlan() || os.Getenv(control.EnvDetached) != "" {
			o.Watcher = []string{p.opt.Program, "_watch"}
		}
		o.Program = []string{p.opt.Program, "run"}
	}
	return o
}

func (p *runProcess) leaveLane(parent context.Context, e *Engine) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 30*time.Second)
	defer cancel()
	if p.park != nil || p.lane == nil || p.hold == nil || !p.hold.Owns() {
		return
	}
	why := "config-unreadable"
	if config.CheckRun(ctx, e.Dir, e.Env) == nil {
		state, reason, err := p.lane.Cleanup(ctx)
		if err == nil && state != "kept" {
			return
		}
		why = reason
		if err != nil {
			why = "cleanup-failed"
		}
	}
	p.warn("talos: lane kept why=" + why + " path=" + p.lane.Path)
	// Cleanup also checks branches and left detached commits. A clean HEAD
	// alone must not direct a resume away from a lane that holds such work.
	if p.lane.Auto && p.point.WIP == "clean" {
		p.point.WIP = "unknown"
		p.checkpoint()
	}
}

var rescueBranch = regexp.MustCompile(`^(?:fix|feat|refactor|chore|docs|test|perf|ci|build|style)/issue-([0-9]+)(?:-|$)`)

func (p *runProcess) rescue(ctx context.Context, e *Engine) string {
	r := NewRepository(e.Dir, e.Env)
	branch, _ := r.git(ctx, "symbolic-ref", "-q", "--short", "HEAD")
	if parts := rescueBranch.FindStringSubmatch(strings.TrimSuffix(string(branch), "\n")); parts != nil {
		issue, err := strconv.Atoi(parts[1])
		tracked, readErr := r.git(ctx, "status", "--porcelain", "--untracked-files=no")
		if err != nil || issue < 1 || readErr != nil {
			return "state-unavailable"
		}
		if len(tracked) != 0 {
			saved, err := e.Lanes.Save(ctx, issue, lanes.RoleDeveloper)
			if err != nil || saved.State != lanes.SaveDone || len(saved.Skipped) != 0 {
				return fmt.Sprintf("work-unsaved issue=%d path=%s", issue, e.Dir)
			}
			p.warn(fmt.Sprintf("talos: lane saved issue=%d ref=%s path=%s", issue, saved.Ref, e.Dir))
		}
	}
	dirty, err := e.Lanes.DirtyFiles(ctx)
	if err != nil {
		return "state-unavailable"
	}
	if len(dirty) > 0 {
		p.warn(fmt.Sprintf("warn reason=checkout-dirty files=%d first=%s", len(dirty), strings.Join(dirty[:min(3, len(dirty))], ",")))
	}
	return ""
}

type checkpointKey struct{}

func (p *runProcess) beginHandoff(o control.StartOptions) {
	p.page = control.Handoff{Dir: o.StateDir, Program: o.Program, Notice: p.opt.Stderr}
	p.point = control.Checkpoint{Since: o.Since, Root: p.root, Home: p.opt.Lane, Max: int64(p.opt.MaxIterations),
		Retry: p.opt.WaitRetry, Detach: p.driver.Detached(), Run: p.driver.ID(), Issue: o.Issue, Mode: "queue"}
	if p.lane != nil {
		p.point.Lane = p.lane.Path
	}
	if len(p.pending) != 0 {
		p.point.Mode, p.point.Refill = "refill", p.pending[1:]
	} else if o.Issue != 0 {
		p.point.Mode = "issue"
	}
	p.checkpoint()
}

func (p *runProcess) checkpoint() {
	if err := p.page.Put(p.point); err != nil {
		p.warn("talos: handoff-unwritten")
	}
	p.point.Parked = nil
}

func checkpointStage(ctx context.Context, stage string, issue, pr int) {
	if p, ok := ctx.Value(checkpointKey{}).(*runProcess); ok {
		p.point.Stage, p.point.Issue, p.point.PR = stage, issue, pr
		if p.park == nil {
			p.point.WIP, p.point.Kept = "unknown", ""
		}
		p.checkpoint()
	}
}

func (p *runProcess) workState(ctx context.Context, e *Engine) {
	p.point.WIP, p.point.Kept = "unknown", ""
	if p.point.Issue > 0 {
		if refs, err := e.Lanes.SavedWork(ctx, p.point.Issue); err == nil {
			p.point.Kept = "0"
			if len(refs) > 0 {
				p.point.Kept = "1"
			}
		}
	}
	if dirty, err := e.Lanes.Dirty(ctx); err == nil {
		if len(dirty) > 0 {
			p.point.WIP = "unsaved"
		} else if out, err := NewRepository(e.Dir, e.Env).git(ctx, "rev-list", "-1", "HEAD", "--not", "--remotes"); err == nil && len(out) == 0 {
			p.point.WIP = "clean"
		}
	}
}

func (p *runProcess) finish(parent context.Context, e *Engine, r RunResult) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	defer p.refreshMap(ctx, e, nil, &r)
	line := r.Line
	if r.Failure != "" {
		line = "" // which stage it was is no reason; the failure is
	}
	end := control.End{StopLine: line, Failure: r.Failure, ExitStatus: r.Exit, Unsaved: strings.HasPrefix(r.Line, "stop reason=work-unsaved")}
	if p.page.Dir != "" {
		if r.Issue > 0 && p.opt.Refill == "" {
			p.point.Issue = r.Issue
		}
		if p.park == nil && p.hold != nil && p.hold.Owns() && (p.opt.Lane == "" || p.lane != nil && p.lane.Owned(ctx)) {
			p.workState(ctx, e)
		}
		if end.Unsaved {
			p.point.WIP = "unsaved"
		}
		end.Saved = p.point.Kept == "1"
		p.point.Detail = r.Detail
		p.point.Result = control.HandoffResult(strings.TrimPrefix(line, "stop "), r.Exit, r.Failure, p.driver.Aborted())
		p.checkpoint()
	}
	if err := p.driver.Finish(end); err != nil {
		p.warn("talos: control result unwritten")
	}
	if _, err := p.leases.ReleaseRun(os.Getpid()); err != nil {
		p.warn("talos: lease-release-failed")
	}
	if p.page.Dir == "" || r.Line == "" || decisionKey(e.Config, "events.enabled") == "false" {
		return
	}
	var issue *int64
	// The stop line names the issue it is about. Otherwise only a run that was
	// started for one issue ends for it, not for the last one it happened to see.
	if p.point.Issue > 0 && p.point.Mode != "queue" {
		issue = events.Count(int64(p.point.Issue))
	}
	repo, _ := e.Config.Text("vcs.repo")
	row, err := events.RunEnd(r.Line, issue, repo, events.Identity{RunID: envValue(e.Env, "PIPELINE_RUN_ID")}, time.Now())
	name, _ := e.Config.Text("events.path")
	path, pathErr := events.ResolvePath(filepath.Dir(p.page.Dir), name)
	if err != nil || pathErr != nil || events.Append(ctx, path, row) != nil {
		p.warn("talos: run-end-unlogged")
	}
}

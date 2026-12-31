package engine

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/benmarte/talos/internal/analytics"
	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/provider"
	"github.com/benmarte/talos/internal/router"
)

// ReportSource supplies checkout policy on demand. A saved snapshot needs
// neither these fields nor an Engine, even in a broken or untrusted checkout.
type ReportSource struct {
	Dir        string
	Env        []string
	LoadConfig func() (*config.Config, int)
	Quality    analytics.QualityState
}

func reportStop(out io.Writer, reason string, code int) int {
	fmt.Fprintln(out, "stop reason="+reason)
	return code
}

// Run accepts a report verb followed by its arguments. Grant actions only to
// the explicit operator commands, never to a cost, JSON or snapshot report.
func (s ReportSource) Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if ctx.Err() != nil {
		return reportStop(stdout, "interrupted", 130)
	}
	if len(args) == 0 {
		return reportStop(stdout, "usage", 2)
	}
	verb, rest := args[0], args[1:]
	eventsOnly := verb == "events" && len(rest) > 0 && rest[0] == "retro"
	if eventsOnly {
		verb, rest = rest[0], rest[1:]
		if slices.Contains(rest, "--propose") {
			fmt.Fprintln(stderr, "pipeline-events: unknown option '--propose'")
			return 2
		}
	}
	env := analytics.Env{ReadLog: readReportLog, ReadFile: readReportFile}
	if verb == "bench" && s.Dir != "" && s.Dir != "." {
		env.ReadFile = func(path string) ([]byte, error) {
			if !filepath.IsAbs(path) {
				path = filepath.Join(s.Dir, path)
			}
			return readReportFile(path)
		}
	}
	run := func() int { return analytics.Run(env, verb, rest, stdout, stderr) }
	var issues []int
	switch verb {
	case "replay", "effectiveness":
		return run()
	case "summary":
		for _, arg := range rest {
			n, err := router.ParseIssue(arg)
			if err != nil {
				return reportStop(stdout, "usage", 2)
			}
			issues = append(issues, n)
		}
	case "evidence":
		if !pruneRequestValid(rest) {
			return run() // analytics owns argument diagnostics
		}
	case "score", "bench":
		// Let analytics check the entire command (including every bench
		// prompt) before loading policy, opening Git or granting actions.
		actions := func() (analytics.Env, int) {
			cfg, code := s.LoadConfig()
			if code != 0 {
				return analytics.Env{}, code
			}
			e, code := s.operator(ctx, cfg, stdout, stderr)
			if code != 0 {
				return analytics.Env{}, code
			}
			live := analytics.Env{Now: time.Now(), Repo: e.reportRepo(ctx), ReadLog: readReportLog, ReadFile: readReportFile}
			live.Quality = s.Quality
			e.bindReportActions(ctx, &live)
			return live, 0
		}
		env.Judge = func(args []string, out, diag io.Writer) int {
			live, code := actions()
			if code != 0 {
				return code
			}
			return live.Judge(args, out, diag)
		}
		env.RunBench = func(suite *analytics.Suite, path string, out, diag io.Writer) int {
			live, code := actions()
			if code != 0 {
				return code
			}
			return live.RunBench(suite, path, out, diag)
		}
		return run()
	case "retro", "scoreboard", "cost":
	default:
		return reportStop(stdout, "unknown-verb", 2)
	}
	cfg, code := s.LoadConfig()
	if code != 0 {
		return code
	}
	local := &Engine{Dir: s.Dir, Config: cfg, Env: s.Env, Warn: func(line string) { fmt.Fprintln(stderr, line) }}
	env.Now = time.Now()
	if verb == "retro" {
		enabled, _ := cfg.Get("retro.propose")
		env.ProposeEnabled = enabled == true
		if !retroRequestValid(rest) || slices.Contains(rest, "--propose") && !env.ProposeEnabled {
			return run()
		}
	}
	if verb == "cost" || verb == "scoreboard" || verb == "retro" || verb == "summary" && len(issues) != 0 {
		path, err := local.eventLogPath()
		if err != nil {
			fmt.Fprintln(stderr, "pipeline-events: could not resolve the events log path (not a git repo?)")
			return 1
		}
		var snapshot *budgetLog
		if verb == "cost" && (slices.Contains(rest, "--line") || slices.Contains(rest, "--markdown")) {
			snapshot = &budgetLog{}
			env.Budget = func(issue string) string { return local.reportBudget(ctx, issue, snapshot) }
		}
		env.Log, err = loadReportLog(path, snapshot)
		if err != nil {
			fmt.Fprintln(stderr, "pipeline-events: unreadable or unsafe events log")
			return 1
		}
	}
	if verb == "cost" && slices.Contains(rest, "--summary") || verb == "summary" && len(issues) != 0 {
		env.Session = reportSession(envValue(s.Env, "TALOS_TRANSCRIPT_PATH"))
	}
	if ctx.Err() != nil {
		return reportStop(stdout, "interrupted", 130)
	}
	switch verb {
	case "cost":
		if slices.Contains(rest, "--markdown") {
			env.Header = spendHeader(cfg)
			if (&stageLog{env: s.Env}).laneSecret(env.Header) {
				env.Header = "<redacted>"
			}
			env.WarnAt, _ = cfg.Text("limits.warn_at")
		}
		return run()
	case "scoreboard":
		local.bindReportHistory(ctx, &env)
		return run()
	case "retro":
		env.Repo = local.reportRepo(ctx)
		propose := slices.Contains(rest, "--propose")
		if eventsOnly || !propose && (slices.Contains(rest, "--json") || slices.Contains(rest, "--merges")) {
			return run()
		}
		ledger, err := local.reportLedger()
		if err != nil {
			fmt.Fprintln(stderr, "retro: unreadable or unsafe proposal ledger")
			return 1
		}
		env.Ledger, env.HasLedger = ledger.Events, !ledger.Missing
		if !propose && !env.HasLedger {
			return run()
		}
	case "summary":
		// A read-only caller can still obtain cost figures. With no local
		// lane and landing guard, leave Worktrees nil: no sweep was made.
		if !local.mergeReadOnly() {
			e, err := Open(ctx, s.Dir, s.Env, cfg, local.Warn)
			if err == nil && e.Lanes != nil && e.Landing != nil {
				env.Worktrees = e.summaryWorktrees(ctx, issues, stderr)
			}
		}
		if ctx.Err() != nil {
			return reportStop(stdout, "interrupted", 130)
		}
		return run()
	}
	e, code := s.operator(ctx, cfg, stdout, stderr)
	if code != 0 {
		return code
	}
	if verb == "evidence" {
		return e.pruneEvidence(ctx, rest[1:], stdout, stderr)
	}
	e.bindReportHistory(ctx, &env)
	e.bindReportActions(ctx, &env)
	return run()
}

func (s ReportSource) operator(ctx context.Context, cfg *config.Config, out, diag io.Writer) (*Engine, int) {
	if (&Engine{Env: s.Env}).mergeReadOnly() {
		return nil, reportStop(out, "result-readonly", 1)
	}
	e, err := Open(ctx, s.Dir, s.Env, cfg, func(line string) { fmt.Fprintln(diag, line) })
	if ctx.Err() != nil {
		return nil, reportStop(out, "interrupted", 130)
	}
	if err != nil {
		return nil, reportStop(out, "state-unavailable", 1)
	}
	if e.mergeReadOnly() {
		return nil, reportStop(out, "result-readonly", 1)
	}
	if err := e.checkRoute(ctx); err != nil {
		return nil, reportStop(out, "config-unreadable", 1)
	}
	return e, 0
}

func (e *Engine) summaryWorktrees(ctx context.Context, issues []int, diag io.Writer) *analytics.WorktreeResult {
	var result analytics.WorktreeResult
	if e.filePlan() {
		// The worktrees to keep are this run's and those of every open pull
		// request. A plan can't name the second kind, so nothing is swept.
		client := provider.WithNotices(ctx, func(line string) { planNote(diag, "summary", "list-prs", line) })
		_, _ = e.Gate.Do(client, "list-prs", nil, nil)
		result.PRsUnlisted = true
		e.staleWorktrees(ctx, &result)
		return &result
	}
	// SweepWorktrees holds the base lock and checks all open PR heads and
	// live leases. A separate pre-read here would authorize a stale list.
	sweep, err := e.SweepWorktrees(ctx, issues)
	switch {
	case err != nil:
		result.SweepFailed = true
		return &result
	case sweep.BranchesUnread:
		result.PRsUnlisted = true
	case !sweep.LanesShared:
		result.Sweep = sweepSummary(sweep)
	}
	e.staleWorktrees(ctx, &result)
	return &result
}

func (e *Engine) staleWorktrees(ctx context.Context, result *analytics.WorktreeResult) {
	if list, err := e.Lanes.List(ctx); err == nil && list.Warn {
		limit, _ := e.Config.Text("execution.worktree_warn_threshold")
		result.Warning = fmt.Sprintf("pipeline-worktree: WARNING: %d stale worktrees exceed threshold %s", list.Stale, limit)
		result.NotifyFailed = e.notice(ctx, bookkeeping.Notice{Name: "info", Ref: "worktrees", Text: result.Warning}) != nil
	}
}

// RunRetro can file issues. Only pass it a command in one of the two
// supported forms; leave invalid requests to the offline usage renderer.
func retroRequestValid(args []string) bool {
	propose := slices.Contains(args, "--propose")
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--propose", "--dry-run":
			if !propose {
				return false
			}
		case "--json", "--merges":
			if propose {
				return false
			}
		case "--after", "--until":
			i++
			if propose || i >= len(args) {
				return false
			}
		case "--since":
			i++
			if i >= len(args) {
				return false
			}
			if propose && args[i] == "" {
				continue
			}
			if len(args[i]) != len(time.DateOnly) || !reportDate(args[i]) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// Validate before opening a credentialed adapter. Its generic --dry-run
// describes calls, while the report requests a real read-only listing.
func pruneRequestValid(args []string) bool {
	if len(args) == 0 || args[0] != "prune" {
		return false
	}
	selected := false
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--list", "--dry-run":
		case "--merged":
			selected = true
		case "--older-than":
			i++
			if i >= len(args) {
				return false
			}
			days, err := strconv.Atoi(args[i])
			if err != nil || days <= 0 || days > 999999999 || strconv.Itoa(days) != args[i] {
				return false
			}
			selected = true
		default:
			return false
		}
	}
	return selected
}

func (e *Engine) pruneEvidence(ctx context.Context, args []string, out, diag io.Writer) int {
	if slices.Contains(args, "--dry-run") {
		args = slices.Clone(args)
		for i, arg := range args {
			if arg == "--dry-run" {
				args[i] = "--list"
			}
		}
	}
	data, err := e.Provider.Do(provider.WithNotices(ctx, e.Warn), "evidence-prune", args, nil)
	if len(data) > 0 {
		if _, writeErr := out.Write(data); writeErr != nil {
			return 1
		}
	}
	if err != nil {
		fmt.Fprintln(diag, "evidence-prune:", err)
		return provider.ExitCode(err)
	}
	return 0
}

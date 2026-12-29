// Package engine composes the Talos services for one checkout and resolved policy.
package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/board"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/landwork"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/provider"
	"github.com/benmarte/talos/internal/review"
)

// Engine has no lanes and no landing service outside a checkout. The provider
// and review gate remain usable for reads, including the offline file tracker.
// A file plan has the service for its base lock, though never a merge to land.
type Engine struct {
	Dir      string
	Env      []string
	Config   *config.Config
	Provider *provider.Client
	Gate     *review.Gate
	Lanes    *lanes.Repo
	Landing  *landing.Service
	Board    *board.Board
	Base     string
	Warn     func(string)
	// hold, when set, holds one issue of an untargeted walk (hold.go).
	hold func(issue int, reason string)

	titles *titleReads // the live notice titles; nil outside Open
}

// Open does only local discovery. In particular, it neither creates a state
// directory nor resolves credentials or base protection.
func Open(ctx context.Context, dir string, env []string, c *config.Config, warn func(string)) (*Engine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || c == nil {
		return nil, fmt.Errorf("engine: need a directory and a resolved configuration")
	}
	if env == nil {
		env = os.Environ()
	} else {
		env = slices.Clone(env)
	}
	gitEnv := lanes.GitEnv(env)
	local, gitErr := review.OpenGit(ctx, dir, gitEnv)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	host, _ := c.Get("vcs.provider")
	if gitErr != nil && host != "file" {
		// Without the common directory we cannot check dispatch receipts or
		// serialize writes. Never turn a failed checkout probe into a manual stamp.
		env = append(env, "TALOS_RESULT_READONLY=1")
	}
	e := &Engine{Dir: dir, Env: env, Config: c, Warn: warn, titles: new(titleReads)}
	e.Provider, err = provider.Open(ctx, dir, env, c)
	if err != nil {
		return nil, err
	}
	// Board construction checks the client's offline capabilities, including
	// compatibility of the tracker, host, review and CI selections.
	e.Board, err = board.New(dir, env, c, e.Provider)
	if err != nil {
		return nil, err
	}
	// A pipeline issue the pipeline creates goes on the board (#1770).
	e.Provider.MirrorIssues(e.Board.AddIssue)
	git := landing.GitCLI{Dir: dir, Env: gitEnv}
	e.Base, _ = c.Text("base_branch")
	if e.Base == "" && gitErr == nil {
		e.Base, err = git.OriginHead(ctx)
		if err != nil {
			return nil, err
		}
	}
	if e.Base == "" {
		e.Base = "main"
	}
	opts, err := reviewOptions(e)
	if err != nil {
		return nil, err
	}
	if gitErr == nil {
		common, err := git.CommonDir(ctx)
		if err != nil {
			return nil, err
		}
		opts.Git = local
		opts.StateDir = filepath.Join(common, "talos")
		e.Lanes, err = lanes.Open(ctx, dir, laneOptions(e, gitEnv))
		if err != nil {
			return nil, err
		}
	}
	e.Gate, err = review.NewGate(opts)
	if err != nil {
		return nil, err
	}
	if e.Lanes != nil {
		run, err := envNumber(env, "TALOS_RUN_PID")
		if err != nil {
			return nil, err
		}
		lease, err := envNumber(env, "TALOS_LEASE_PID")
		if err != nil {
			return nil, err
		}
		work := landwork.New(e.Lanes, c, e.Provider, e.Board, env)
		if decisionKey(c, "merge.generate_command") != "" {
			work.Regenerate = e.regenerateTree
		}
		var client landing.Client = e.Gate
		if warn != nil {
			client = landingNotes{e.Gate, warn}
			work.Note = func(ctx context.Context, verb, text string) { note(ctx, verb, text, warn) }
		}
		e.Landing, err = landing.New(landing.Options{
			Client: client, Config: c.Get, Git: git, Root: dir,
			Workspace: work,
			Sleep:     landingPause,
			Approvals: landingApprovals{e.Gate}, ProviderLocks: e.Provider.ProviderLocks(),
			RunPID: run, LeasePID: lease, OnDue: e.Deliver,
		})
		if err != nil {
			return nil, err
		}
	}
	return e, nil
}

func laneOptions(e *Engine, gitEnv []string) lanes.Options {
	c := e.Config
	dir, _ := c.Text("run.lanes_dir")
	limit, _ := c.Get("run.max_lanes")
	threshold, _ := c.Get("execution.worktree_warn_threshold")
	maxLanes, _ := limit.(int64)
	stale, _ := threshold.(int64)
	patterns, _ := c.Text("merge.forbidden_files")
	allow, _ := c.Text("merge.forbidden_files_allow")
	replace, _ := c.Get("merge.forbidden_files_replace")
	opts := lanes.Options{
		BaseBranch: e.Base, LanesDir: dir, MaxLanes: int(maxLanes), StaleThreshold: int(stale),
		Provider: e.Provider, Env: gitEnv, Warn: e.Warn,
		Forbidden: lanes.ForbiddenFiles{
			Patterns: strings.Split(patterns, "\n"), Allow: strings.Split(allow, "\n"),
			Replace: replace == true || replace == "true",
		},
	}
	sources := c.Sources()
	opts.GuardedFiles = []string{"talos.pipeline.json"}
	for _, path := range []string{sources.Project, sources.Global} {
		if path != "" {
			opts.GuardedFiles = append(opts.GuardedFiles, path)
		}
	}
	return opts
}

func envValue(env []string, name string) string {
	prefix := name + "="
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], prefix); ok {
			return value
		}
	}
	return ""
}

func envNumber(env []string, name string) (int, error) {
	text := envValue(env, name)
	if text == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(text)
	if err != nil || n <= 0 || strconv.Itoa(n) != text {
		return 0, fmt.Errorf("engine: invalid %s", name)
	}
	return n, nil
}

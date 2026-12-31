package main

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/dashboard"
	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/hostauth"
	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/router"
)

func controlCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "--list", "--status", "--logs", "--handoff", "--stop":
		return true
	}
	return slices.Contains(args, "--detach")
}

func driverOptions(args []string) (engine.RunOptions, bool) {
	opt := engine.RunOptions{MaxIterations: 20}
	detach := false
	for len(args) > 0 {
		flag := args[0]
		args = args[1:]
		switch flag {
		case "--wait-retry":
			opt.WaitRetry = true
			continue
		case "--detach":
			detach = true
			continue
		}
		if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "--") {
			return opt, false
		}
		value := args[0]
		args = args[1:]
		switch flag {
		case "--issue":
			n, err := router.ParseIssue(value)
			if err != nil || n > 999999999 {
				return opt, false
			}
			opt.Issue = n
		case "--max-iterations":
			n, err := strconv.ParseUint(value, 10, strconv.IntSize-1)
			if err != nil || n == 0 {
				return opt, false
			}
			opt.MaxIterations = int(n)
		case "--lane":
			opt.Lane = value
		case "--refill":
			opt.Refill = value
		case "--resume":
			opt.Resume = value
		default:
			return opt, false
		}
	}
	if detach && (opt.Issue == 0 || opt.WaitRetry || opt.Resume != "") || opt.Refill != "" && (opt.Lane == "" || opt.Issue != 0 || opt.WaitRetry || opt.Resume != "") {
		return opt, false
	}
	return opt, true
}

func runDriver(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var opt engine.RunOptions
	controlOnly := controlCommand(args)
	if !controlOnly || slices.Contains(args, "--detach") {
		var ok bool
		opt, ok = driverOptions(args)
		if !ok {
			return pipelineStop(stdout, "usage", 2)
		}
	}
	if os.Getenv("TALOS_RESULT_READONLY") == "1" && (!controlOnly || args[0] == "--stop" || args[0] == "--handoff" || slices.Contains(args, "--detach")) {
		return pipelineStop(stdout, "result-readonly", 1)
	}
	if controlOnly && ctx.Err() != nil {
		return pipelineStop(stdout, "interrupted", 130)
	}
	exe, err := os.Executable()
	if err != nil || !filepath.IsAbs(exe) {
		fmt.Fprintln(stdout, control.UnavailableLine)
		return 1
	}
	if controlOnly {
		// Controls must work even if the run's policy or profile is broken.
		store, err := control.DefaultStore()
		if err != nil {
			fmt.Fprintln(stdout, control.UnavailableLine)
			return 1
		}
		cli := control.CLI{
			Store: store, Dir: ".", Program: []string{exe, "run"}, Stdout: stdout, Stderr: stderr,
			Hooks: control.AbortHooks{ReleaseLeases: releaseStoppedLeases, ClearLane: clearStoppedLane, RunEnd: logStoppedRun},
		}
		if args[0] == "--stop" && (len(args) == 1 || len(args) == 2 && args[1] == "--now") {
			cli.ForgetToken = forgetStopToken
		}
		if slices.Contains(args, "--detach") {
			cli.Env = pipelineEnvironment(false)
		}
		if handled, code := cli.Run(ctx, args); handled {
			return code
		}
		return pipelineStop(stdout, "usage", 2)
	}
	opt.Program, opt.Stdout, opt.Stderr = exe, stdout, stderr
	r := engine.Run(ctx, ".", pipelineEnvironment(false), opt)
	if r.Line != "" {
		if _, err := fmt.Fprintln(stdout, r.Line); err != nil && r.Exit == 0 {
			return 1
		}
	}
	return r.Exit
}

// Drop cached credentials before the stop, even when --now finds no live
// driver. Control treats a stale pin or unreadable profile as best effort.
func forgetStopToken(ctx context.Context) error {
	env := slices.DeleteFunc(pipelineEnvironment(false), func(v string) bool { return strings.HasPrefix(v, "TALOS_RUN_") })
	cfg, err := config.Load(ctx, ".", env)
	if err != nil {
		return err
	}
	return hostauth.Forget(ctx, ".", env, cfg)
}

// The watcher can outlive a killed driver. Cleanup runs only for a PID the
// control store proved belonged to this checkout, never one from CLI input.
func releaseStoppedLeases(_ context.Context, pid int) error {
	path, err := leases.LedgerPath(".", nil)
	if err != nil {
		return err
	}
	store, err := leases.Open(leases.Options{Path: path, Now: time.Now, OtherUsersLive: true})
	if err != nil {
		return err
	}
	_, err = store.ReleaseRun(pid)
	return err
}

func clearStoppedLane(ctx context.Context, pid int, worktree string) error {
	state, err := control.StateDir(ctx, ".")
	if err != nil {
		return err
	}
	sum := sha1.Sum([]byte(worktree))
	if err := clearLaneRecord(filepath.Join(state, "lanes"), fmt.Sprintf("%x.json", sum[:6]), pid, worktree); err != nil {
		return err
	}
	if fleet := dashboard.FleetDir(os.LookupEnv); fleet != "" {
		return clearLaneRecord(fleet, fmt.Sprintf("lane-%d.json", pid), pid, worktree)
	}
	return nil
}

// Serialize with lane publication and never remove a successor's record.
func clearLaneRecord(dir, name string, pid int, worktree string) error {
	root, err := realDirectory(dir, "")
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	lock, err := root.Open(".")
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 16384 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return os.ErrInvalid
	}
	var row struct {
		PID      int    `json:"pid"`
		Worktree string `json:"worktree"`
	}
	data, err := io.ReadAll(io.LimitReader(f, info.Size()+1))
	if err != nil || int64(len(data)) != info.Size() || json.Unmarshal(data, &row) != nil {
		return os.ErrInvalid
	}
	if row.PID != pid || row.Worktree != worktree {
		return nil
	}
	if current, err := root.Lstat(name); err != nil || !os.SameFile(info, current) {
		return os.ErrInvalid
	}
	// The launch sidecar beside a lane file the caller just proved is the stopped run's.
	if err := root.Remove(strings.TrimSuffix(name, ".json") + ".launch"); err != nil && !os.IsNotExist(err) {
		return err
	}
	return root.Remove(name)
}

func logStoppedRun(ctx context.Context, issue int) error {
	cfg, err := config.Load(ctx, ".", os.Environ())
	if err != nil {
		return err
	}
	if len(cfg.LoadErrors()) != 0 {
		return os.ErrInvalid
	}
	if enabled, _ := cfg.Text("events.enabled"); enabled == "false" {
		return nil
	}
	common, err := events.CommonDir(".")
	if err != nil {
		return err
	}
	name, _ := cfg.Text("events.path")
	path, err := events.ResolvePath(common, name)
	if err != nil {
		return err
	}
	var n *int64
	if issue > 0 {
		n = events.Count(int64(issue))
	}
	repo, _ := cfg.Text("vcs.repo")
	row, err := events.RunEnd("stop reason=aborted", n, repo, events.Identity{}, time.Now())
	if err != nil {
		return err
	}
	return events.Append(ctx, path, row)
}

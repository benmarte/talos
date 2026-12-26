package engine

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/criteria"
	"github.com/benmarte/talos/internal/runner"
)

// VerifyOptions describes a role's verify invocation. Worktree is the exported
// identity, not permission to change the directory or the effective config.
type VerifyOptions struct {
	Issue, Worktree, Role, Base string
	All, Guards                 bool
	Command                     []string
}

// Verification inputs are checkout-controlled. Never follow links, wait on a
// pipe or device, or silently accept just the prefix of an identity file.
func verificationFile(root *os.Root, name string, limit int64) ([]byte, error) {
	if !regularBelow(root, name) {
		if _, err := root.Lstat(name); err != nil {
			return nil, err
		}
		return nil, fs.ErrInvalid
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 || info.Size() > limit {
		return nil, fs.ErrInvalid
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, fs.ErrInvalid
	}
	return data, nil
}

func verificationGuards(ctx context.Context, c *criteria.Engine, dir string, stdout io.Writer) int {
	if dir == "" {
		dir = c.Dir
	} else if !filepath.IsAbs(dir) {
		dir = filepath.Join(c.Dir, dir)
	}
	tracked, err := c.Git(ctx, dir, []string{"ls-files", "-z"})
	if ctx.Err() != nil {
		return 130
	}
	if err != nil || tracked.ExitCode != 0 {
		return 0 // no tracked guards outside a checkout
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0
	}
	defer root.Close()
	guards := criteria.GuardTests(func(yield func(criteria.TreeFile) bool) {
		for raw := range bytes.SplitSeq(tracked.Stdout, []byte{0}) {
			if ctx.Err() != nil {
				return
			}
			name := string(raw)
			if !criteria.IsGuardName(name) || !fs.ValidPath(name) || strings.ContainsAny(name, "\r\n") {
				continue
			}
			data, err := verificationFile(root, name, 16<<20)
			if err == nil && !yield(criteria.TreeFile{Path: name, Data: data}) {
				return
			}
		}
	})
	if ctx.Err() != nil {
		return 130
	}
	for _, name := range guards {
		if _, err := fmt.Fprintln(stdout, name); err != nil {
			return 1
		}
	}
	return 0
}

func verificationIssue(value string) bool {
	return value != "" && strings.Trim(value, "0123456789") == ""
}

// Validate every line, including values superseded by a single explicit flag.
// Only the pair of flags bypasses an untrusted .talos/env entirely.
func (o *VerifyOptions) readIdentity(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	data, err := verificationFile(root, ".talos/env", 64<<10)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var issue, worktree string
	for line := range strings.SplitSeq(string(data), "\n") {
		if line == "" {
			continue
		}
		key, value, _ := strings.Cut(line, "=")
		switch key {
		case "TALOS_ISSUE_NUMBER":
			if !verificationIssue(value) {
				return fs.ErrInvalid
			}
			issue = value
		case "TALOS_WORKTREE_PATH":
			if !filepath.IsAbs(value) || strings.ContainsAny(value, "\x00\r") {
				return fs.ErrInvalid
			}
			if info, err := os.Stat(value); err != nil || !info.IsDir() {
				return fs.ErrInvalid
			}
			worktree = value
		default:
			return fs.ErrInvalid
		}
	}
	o.Issue = cmp.Or(o.Issue, issue)
	o.Worktree = cmp.Or(o.Worktree, worktree)
	return nil
}

func verificationArgv(argv []string) bool {
	if len(argv) == 0 || len(argv) > 4096 || argv[0] == "" {
		return false
	}
	remaining := 128 << 10
	for _, arg := range argv {
		if len(arg) >= remaining || strings.IndexByte(arg, 0) >= 0 {
			return false
		}
		remaining -= len(arg) + 1
	}
	return true
}

// The standalone command, unlike the driver, may continue when a regular
// file blocks creation of its admission directory. Never mistake a denied
// claim, bad policy, symlink or permissions problem for that storage failure.
func verificationStorageBlocked(err error) bool {
	var path *os.PathError
	if !errors.As(err, &path) || path.Op != "mkdir" || !errors.Is(path, syscall.ENOTDIR) {
		return false
	}
	info, statErr := os.Lstat(path.Path)
	return statErr == nil && info.Mode().IsRegular() && info.Mode().Perm()&0022 == 0 &&
		info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

// Verify runs one literal argument vector or the effective verify list in the
// caller's directory. One admission covers the complete list, not each line.
func (e *Engine) Verify(ctx context.Context, o VerifyOptions, stdout, stderr io.Writer) int {
	c := e.Criteria()
	if o.Guards {
		return verificationGuards(ctx, c, o.Worktree, stdout)
	}
	if ctx.Err() != nil {
		return 130
	}
	if len(e.Config.LoadErrors()) != 0 || e.checkRoute(ctx) != nil {
		fmt.Fprintln(stderr, "talos verify: configuration unavailable")
		return 1
	}
	top := e.Dir
	git, err := c.Git(ctx, e.Dir, []string{"rev-parse", "--show-toplevel"})
	if ctx.Err() != nil {
		return 130
	}
	if err == nil && git.ExitCode == 0 {
		top = strings.TrimSuffix(string(git.Stdout), "\n")
		cwd, resolveErr := filepath.EvalSymlinks(e.Dir)
		rel, relErr := filepath.Rel(top, cwd)
		if resolveErr != nil || relErr != nil || !filepath.IsLocal(rel) || strings.ContainsAny(top, "\r\n") {
			fmt.Fprintln(stderr, "talos verify: invalid checkout root")
			return 2
		}
	}
	if (o.Issue == "" || o.Worktree == "") && o.readIdentity(top) != nil {
		fmt.Fprintf(stderr, "talos verify: malformed %s: expected only TALOS_ISSUE_NUMBER=<digits> or TALOS_WORKTREE_PATH=<existing absolute dir>\n", filepath.Join(top, ".talos/env"))
		return 2
	}
	o.Issue = cmp.Or(o.Issue, envValue(e.Env, "TALOS_ISSUE_NUMBER"))
	o.Worktree = cmp.Or(o.Worktree, envValue(e.Env, "TALOS_WORKTREE_PATH"))
	o.Role = cmp.Or(o.Role, c.Stage.Role)
	o.Base = cmp.Or(o.Base, e.Base)
	if o.Issue != "" && !verificationIssue(o.Issue) || strings.ContainsAny(o.Worktree, "\r\n\x00") || strings.ContainsAny(o.Role, "\r\n\x00") || strings.ContainsAny(o.Base, "\r\n\x00") {
		fmt.Fprintln(stderr, "talos verify: invalid verification identity")
		return 2
	}
	env := e.verifyEnv(e.Dir, top, o.Worktree, o.Issue, o.Base, func(key string) {
		fmt.Fprintln(stderr, "talos:verify: ignoring unsafe observer variable", key)
	})
	fmt.Fprintf(stderr, "talos:verify issue=%s worktree=%s\n", o.Issue, o.Worktree)
	if why := criteria.VerifyRefusal(o.Role, o.All, len(o.Command) != 0); why != "" {
		why = strings.ReplaceAll(why, "pipeline-verify.sh", "talos verify")
		fmt.Fprintln(stderr, strings.ReplaceAll(why, "pipeline-verify:", "talos verify:"))
		return 2
	}
	if o.Role != "" {
		env = append(env, "TALOS_ROLE="+o.Role)
	}
	if len(o.Command) != 0 && !verificationArgv(o.Command) {
		fmt.Fprintln(stderr, "talos verify: invalid or oversized command")
		return 2
	}
	slots, _ := strconv.Atoi(decisionKey(e.Config, "admission.verify_slots"))
	slot, err := e.VerifySlot(ctx, cmp.Or(o.Issue, envValue(e.Env, "TALOS_ISSUE")), slots)
	if err != nil {
		if ctx.Err() != nil {
			return 130
		}
		var stopped *runner.GaveUpError
		switch {
		case errors.As(err, &stopped):
			fmt.Fprintln(stderr, "talos:verify:", stopped)
			return criteria.ExitNoSlot
		case verificationStorageBlocked(err):
			fmt.Fprintln(stderr, "talos:admission unavailable, running unadmitted")
		default:
			fmt.Fprintln(stderr, "talos:verify: admission unavailable; nothing ran")
			return criteria.ExitNoSlot
		}
	}
	child := runner.Command{Dir: e.Dir, Env: env}
	if slot != nil {
		child.Files = []*os.File{slot.File()}
	}
	if slots > 0 || c.AdmissionHeld {
		child.Env = append(child.Env, "TALOS_ADMISSION_HELD=verify")
	}
	timeout := e.VerifyTimeout()
	var started, timedOut bool
	defer func() {
		slot.Release()
		if started && (timedOut || ctx.Err() != nil) {
			e.verificationTeardown(context.WithoutCancel(ctx), env, timeout, stderr)
		}
	}()
	run := func(argv []string) int {
		if ctx.Err() != nil {
			return 130
		}
		if e.checkRoute(ctx) != nil {
			fmt.Fprintln(stderr, "talos verify: configuration changed")
			return 1
		}
		child.Argv = argv
		started = true
		out, err := runCheck(ctx, child, timeout, false)
		if ctx.Err() != nil {
			return 130
		}
		if errors.Is(err, context.DeadlineExceeded) {
			timedOut = true
			fmt.Fprintln(stderr, "talos verify: timed out")
			return runner.ExitTimeout
		}
		if err != nil {
			fmt.Fprintln(stderr, "talos verify: could not run command or capture output")
			return cmp.Or(out.ExitCode, 1)
		}
		if e.checkRoute(ctx) != nil {
			fmt.Fprintln(stderr, "talos verify: configuration changed")
			return 1
		}
		if _, err := stdout.Write(out.Stdout); err != nil {
			return 1
		}
		if _, err := stderr.Write(out.Stderr); err != nil {
			return 1
		}
		if ctx.Err() != nil {
			return 130
		}
		return out.ExitCode
	}
	if len(o.Command) != 0 {
		return run(o.Command)
	}
	commands, _ := e.Config.Text("verify")
	for line := range strings.SplitSeq(commands, "\n") {
		if line == "" {
			continue
		}
		argv := []string{"bash", "-c", line}
		if !verificationArgv(argv) {
			fmt.Fprintln(stderr, "talos verify: invalid or oversized project command")
			return 2
		}
		if code := run(argv); code != 0 {
			return code
		}
	}
	return 0
}

// Cleanup is best effort, bounded independently of the interrupted command.
// It never waits for admission or exposes a command, its output or its secrets.
func (e *Engine) verificationTeardown(ctx context.Context, env []string, timeout time.Duration, stderr io.Writer) {
	commands, _ := e.Config.Text("verify.teardown")
	if commands == "" {
		return
	}
	cmd := runner.Command{Dir: e.Dir, Env: append(env, "TALOS_ADMISSION_HELD=verify")}
	ordinal := 0
	for line := range strings.SplitSeq(commands, "\n") {
		if line == "" {
			continue
		}
		if e.checkRoute(ctx) != nil {
			fmt.Fprintln(stderr, "talos: verify.teardown: configuration changed")
			return
		}
		ordinal++
		cmd.Argv = []string{"bash", "-c", line}
		code := 2
		if verificationArgv(cmd.Argv) {
			out, err := runner.Supervise(ctx, cmd, runner.Limits{Timeout: timeout, Grace: 200 * time.Millisecond})
			code = out.ExitCode
			if err != nil && code == 0 {
				code = 1
			}
		}
		if code != 0 {
			fmt.Fprintf(stderr, "talos: verify.teardown: command %d exited %d\n", ordinal, code)
		}
	}
}

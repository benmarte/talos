package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/criteria"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/runner"
)

// VerifyTimeout is per project command. Waiting for admission is separate.
func (e *Engine) VerifyTimeout() time.Duration {
	ms, err := strconv.ParseUint(decisionKey(e.Config, "verify.timeout_ms"), 10, 63)
	if err != nil || ms == 0 || ms > uint64((1<<63-1)/time.Millisecond) {
		return 10 * time.Minute
	}
	return time.Duration(ms) * time.Millisecond
}

func (e *Engine) slotDuration(key string, fallback time.Duration) time.Duration {
	seconds, err := strconv.ParseUint(envValue(e.Env, key), 10, 32)
	if err == nil {
		fallback = time.Duration(seconds) * time.Second
	}
	if fallback == 0 {
		return -1 // runner reserves zero for its own default
	}
	return fallback
}

func (e *Engine) slotStopped() bool {
	if path := envValue(e.Env, "TALOS_LANE_STOP"); path != "" {
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	raw, path, ok := strings.Cut(envValue(e.Env, "TALOS_ADMISSION_STOP"), " ")
	since, err := strconv.ParseInt(raw, 10, 64)
	if !ok || err != nil || !filepath.IsAbs(path) {
		return false
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > 64 {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(f, 65))
	when, parseErr := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	return err == nil && parseErr == nil && when > since
}

func (e *Engine) verifyHeld() bool {
	return slices.Contains(strings.Fields(envValue(e.Env, "TALOS_ADMISSION_HELD")), "verify")
}

// VerifySlot uses the same on-disk queue as other stages and other checkouts.
// A nil slot means no claim is required; an error never authorizes a run.
func (e *Engine) VerifySlot(ctx context.Context, issue string, slots int) (*runner.Slot, error) {
	return e.verifySlot(ctx, issue, slots, false)
}

func (e *Engine) verifySlot(ctx context.Context, issue string, slots int, driver bool) (*runner.Slot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if slots <= 0 || e.verifyHeld() {
		return nil, nil
	}
	dir := envValue(e.Env, "TALOS_ADMISSION_DIR")
	if dir == "" {
		home := envValue(e.Env, "TALOS_HOME")
		if home == "" {
			if root := envValue(e.Env, "HOME"); root != "" {
				home = filepath.Join(root, ".talos")
			} else {
				return nil, errors.New("verify: no admission directory")
			}
		}
		dir = filepath.Join(home, "admission")
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(e.Dir, dir)
	}
	a := runner.Admission{
		Dir: dir, Slots: slots, Adaptive: decisionKey(e.Config, "admission.mode") == "adaptive",
		MaxWait:  e.slotDuration("TALOS_ADMISSION_WAIT_S", (min(e.VerifyTimeout(), 10*time.Minute) / 2).Truncate(time.Second)),
		Hold:     e.slotDuration("TALOS_ADMISSION_HOLD_S", 2*time.Minute),
		Handover: e.slotDuration("TALOS_ADMISSION_HANDOVER_S", 5*time.Second),
	}
	pid, err := envNumber(e.Env, "TALOS_RUN_PID")
	if err == nil && pid == 0 {
		pid, err = envNumber(e.Env, "TALOS_LEASE_PID")
	}
	if err != nil {
		return nil, err
	}
	n, _ := strconv.Atoi(issue)
	claim := runner.Claim{
		Place:   runner.Place{RunPID: pid, Issue: n, Checkout: e.Dir},
		Direct:  driver || envValue(e.Env, "TALOS_ADMISSION_DIRECT") != "",
		WaitDir: envValue(e.Env, "TALOS_ADMISSION_WAIT_DIR"), Stopped: e.slotStopped,
	}
	if claim.Stopped() {
		return nil, &runner.GaveUpError{Reason: "stop"}
	}
	slot, err := a.Acquire(ctx, claim)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil || claim.Stopped() {
		slot.Release()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &runner.GaveUpError{Reason: "stop"}
	}
	return slot, nil
}

var verifySecret = regexp.MustCompile(`(?i)(TOKEN|SECRET|PASSWORD|PASSWD|PRIVATE_KEY|API_?KEY|CREDENTIAL|WEBHOOK|_PAT$|^SSH_|^AWS_|^AZURE_|^ANTHROPIC_|^GITHUB_|^GH_|^GITLAB_|^OPENAI_)`)

func observerAllowed(key string) bool {
	if strings.HasSuffix(key, "_PROXY") || len(key) == 3 && strings.HasPrefix(key, "PS") && key[2] >= '0' && key[2] <= '9' {
		return false
	}
	switch key {
	case "ENV", "PATH", "IFS", "PROMPT_COMMAND", "SHELLOPTS", "BASHOPTS", "HOME", "TMPDIR", "SHELL", "CDPATH", "GLOBIGNORE", "PWD", "OLDPWD":
		return false
	}
	for _, prefix := range []string{"BASH_", "LD_", "DYLD_", "PYTHON", "GIT_", "TALOS_", "NODE_", "PERL", "RUBY", "CURL_", "SSL_"} {
		if strings.HasPrefix(key, prefix) {
			return false
		}
	}
	return true
}

// Read only the stage's regular file. The checkout can supply data, never a
// sourced shell fragment, interpreter startup file or Git override.
func observerAssignments(dir string, add func(string), rejected func(string)) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer root.Close()
	const name = ".talos/observers.env"
	if !regularBelow(root, name) {
		return
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return
	}
	defer f.Close()
	const limit = 1 << 20
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 || info.Size() > limit {
		return
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok || !observerVariable.MatchString(key) || strings.HasPrefix(key, "TALOS_") ||
			len(value) > 2048 || strings.ContainsAny(value, "\r\x00") {
			continue
		}
		if !observerAllowed(key) {
			if rejected != nil {
				rejected(key)
			}
			continue
		}
		add(line)
	}
}

// VerifyEnv supplies the checkout identity without giving project code the
// driver's credential, policy, dispatch or result-file channels.
func (e *Engine) VerifyEnv(dir, issue, base string) []string {
	return e.verifyEnv(dir, dir, dir, issue, base, nil)
}

// The CLI can run from a subdirectory and export an explicit --worktree.
// Neither that argument nor observer data chooses where commands run.
func (e *Engine) verifyEnv(dir, observerRoot, worktree, issue, base string, rejected func(string)) []string {
	token, _ := e.Config.Text("vcs.token_env")
	private := map[string]bool{token: true}
	for _, name := range []string{"slack.webhook", "discord.webhook", "teams.webhook", "slack.bot_token", "discord.bot_token", "buzz.bot_key"} {
		if ref, _ := e.Config.Text("notifications." + name); strings.HasPrefix(ref, "env:") {
			private[ref[4:]] = true
		}
	}
	env := make([]string, 0, len(e.Env)+8)
	add := func(entry string) {
		key, _, _ := strings.Cut(entry, "=")
		if private[key] || verifySecret.MatchString(key) || strings.HasPrefix(key, "GIT_") || strings.HasPrefix(key, "BASH_") || strings.HasPrefix(key, "LD_") || strings.HasPrefix(key, "DYLD_") {
			return
		}
		switch key {
		case "ENV", "SHELLOPTS", "BASHOPTS", "IFS", "PROMPT_COMMAND", "CDPATH", "GLOBIGNORE", "PWD", "OLDPWD", "PIPELINE_CONFIG":
			return
		case "TALOS_ROLE", "TALOS_PR", "TALOS_RESULT_READONLY", "TALOS_BIN", "TALOS_HOME":
		default:
			if strings.HasPrefix(key, "TALOS_") {
				return
			}
		}
		env = append(env, entry)
	}
	for _, entry := range e.Env {
		add(entry)
	}
	observerAssignments(observerRoot, add, rejected)
	return lanes.GitEnv(append(env, "PWD="+dir, "TALOS_ISSUE_NUMBER="+issue, "TALOS_WORKTREE_PATH="+worktree, "TALOS_BASE_BRANCH="+base,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0"))
}

// Capture through pipes rather than unbounded temporary files. When a command
// overruns the cap, terminate the group and discard even the prefix: it could
// contain a passing line followed by a failing one beyond the limit.
type checkStream struct {
	bytes.Buffer
	read, write *os.File
	done        chan error
}

func (s *checkStream) start(limit int64, cancel context.CancelFunc) error {
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	s.read, s.write, s.done = r, w, make(chan error, 1)
	go func() {
		n, err := io.Copy(&s.Buffer, io.LimitReader(r, limit+1))
		if n > limit {
			err = errors.New("verification output exceeds limit")
		}
		if err != nil {
			cancel()
		}
		s.done <- err
	}()
	return nil
}

func (s *checkStream) finish() error {
	s.write.Close()
	// A background descendant may still own a copy of the descriptor.
	_ = s.read.SetReadDeadline(time.Now().Add(time.Second))
	err := <-s.done
	s.read.Close()
	return err
}

func runCheck(ctx context.Context, cmd runner.Command, timeout time.Duration, combined bool) (criteria.GitResult, error) {
	return boundedCheck(ctx, cmd, timeout, combined, 16<<20)
}

func boundedCheck(ctx context.Context, cmd runner.Command, timeout time.Duration, combined bool, limit int64) (criteria.GitResult, error) {
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	var stdout, stderr checkStream
	if err := stdout.start(limit, cancel); err != nil {
		return criteria.GitResult{}, err
	}
	cmd.Stdout, cmd.Stderr = stdout.write, stdout.write
	if !combined {
		if err := stderr.start(64<<10, cancel); err != nil {
			_ = stdout.finish()
			return criteria.GitResult{}, err
		}
		cmd.Stderr = stderr.write
	}
	out, err := runner.Supervise(work, cmd, runner.Limits{Timeout: timeout, Grace: 200 * time.Millisecond})
	readErr := stdout.finish()
	if !combined {
		readErr = errors.Join(readErr, stderr.finish())
	}
	if readErr != nil {
		return criteria.GitResult{}, readErr
	}
	if err != nil {
		return criteria.GitResult{ExitCode: out.ExitCode}, err
	}
	if out.TimedOut {
		return criteria.GitResult{ExitCode: out.ExitCode}, context.DeadlineExceeded
	}
	return criteria.GitResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes(), ExitCode: out.ExitCode}, nil
}

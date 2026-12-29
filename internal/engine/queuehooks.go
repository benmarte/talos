package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/queue"
	"github.com/benmarte/talos/internal/runner"
)

func (e *Engine) bindQueue(opt *queue.Options) {
	opt.Env = lanes.GitEnv(e.Env)
	opt.Approvals = func(ctx context.Context, req queue.ApprovalRequest) ([]string, error) {
		if err := e.checkRoute(ctx); err != nil {
			return nil, err
		}
		return landingApprovals{e.Gate}.Missing(ctx, req.PR, req.Head, req.PRLabels, req.Labels)
	}
	// A member whose developer stopped on its PR waits for the owner's answer
	// (#1766); one whose hold cannot be read waits too.
	opt.Held = func(ctx context.Context, pr, issue int) string {
		held, _ := e.questionHold(ctx, pr, issue)
		return held
	}
	opt.ForbiddenPatterns = func(ctx context.Context) ([]string, error) {
		if err := e.checkRoute(ctx); err != nil {
			return nil, err
		}
		// An exception for committing a file is not permission to union it.
		return laneOptions(e, nil).Forbidden.DenyPatterns(), nil
	}
	opt.DraftPRs = func(ctx context.Context) (bool, error) {
		d, err := resolveDecisions(ctx, e, false, nil)
		return d.Draft, err
	}
	opt.Stage = func(ctx context.Context, v queue.StageEvent) error {
		if err := e.checkRoute(ctx); err != nil {
			return err
		}
		s := events.Stage{Event: v.Event, Role: "orchestrator", Issue: events.Count(int64(v.Issue)), SHA: v.SHA}
		if v.PR > 0 {
			s.PR = events.Count(int64(v.PR))
		}
		if v.Event == "queue_enqueue" {
			s.CI = v.CI
		} else {
			s.DurationS, s.BatchSize = events.Count(v.DurationS), events.Count(int64(v.BatchSize))
		}
		return e.postStage(ctx, s, events.Identity{}, true)
	}
	opt.Notify = func(ctx context.Context, n queue.Notice) error {
		return e.notice(ctx, bookkeeping.Notice{Name: n.Kind, Ref: "#" + strconv.Itoa(n.Issue), Issue: n.Issue, Text: n.Message})
	}
	opt.Precheck = func(ctx context.Context, req queue.PrecheckRequest) (queue.PrecheckResult, error) {
		return e.queueProjectCommand(ctx, "merge.queue_precheck", req.Command, req.Dir, req.Timeout)
	}
	opt.Generate = func(ctx context.Context, req queue.GenerateRequest) error {
		out, err := e.queueProjectCommand(ctx, "merge.generate_command", req.Command, req.Dir, req.Timeout)
		if err != nil {
			return err
		}
		if out.TimedOut {
			return context.DeadlineExceeded
		}
		if out.ExitCode != 0 {
			return fmt.Errorf("generator exited %d", out.ExitCode)
		}
		return nil
	}
}

// Only the trusted checkout's configured command is executable. The cut can
// contain arbitrary project code, so neither observer assignments, credentials
// nor the driver's home, result channels or Git transports travel with it.
func (e *Engine) queueProjectCommand(ctx context.Context, key, command, dir string, timeout time.Duration) (queue.PrecheckResult, error) {
	var result queue.PrecheckResult
	if err := e.checkRoute(ctx); err != nil {
		return result, err
	}
	argv := []string{"bash", "-c", command}
	configured, _ := e.Config.Text(key)
	if e.mergeReadOnly() || !filepath.IsAbs(dir) || filepath.Clean(dir) == e.Dir || strings.TrimSpace(command) == "" || command != configured || !verificationArgv(argv) {
		return result, errors.New("queue: refused project command")
	}
	// A generator limit rounded down to zero must not disable supervision.
	if timeout <= 0 {
		return queue.PrecheckResult{TimedOut: true}, nil
	}
	home, err := os.MkdirTemp(envValue(e.Env, "TMPDIR"), "talos-queue-home-*")
	if err != nil {
		return result, errors.New("queue: cannot prepare command environment")
	}
	defer os.RemoveAll(home)
	env := criteriaGitEnv([]string{"PATH=" + envValue(e.Env, "PATH"), "HOME=" + home})
	env = append(env, "TMPDIR="+home, "PWD="+dir, "TALOS_RESULT_READONLY=1", "TALOS_BASE_BRANCH="+e.Base, "TALOS_WORKTREE_PATH="+dir)
	cmd := runner.Command{Argv: argv, Dir: dir, Env: env}
	// Only a failed precheck needs an excerpt. Use one unlinked descriptor
	// for both streams, not a pipe a background process can keep open.
	var log *os.File
	if key == "merge.queue_precheck" {
		log, err = os.CreateTemp(home, "precheck-*")
		if err != nil {
			return result, errors.New("queue: cannot capture precheck")
		}
		defer log.Close()
		if os.Remove(log.Name()) != nil {
			return result, errors.New("queue: cannot isolate precheck output")
		}
		cmd.Stdout, cmd.Stderr = log, log
	}
	out, err := runner.Supervise(ctx, cmd, runner.Limits{Timeout: timeout, Grace: 200 * time.Millisecond})
	if out.GroupAlive {
		// Supervise kills the group on cancellation and timeout. Also reap
		// descendants left by an otherwise completed command before the push.
		if kill := syscall.Kill(-out.Group, syscall.SIGKILL); kill != nil && !errors.Is(kill, syscall.ESRCH) {
			return result, errors.New("queue: command group still running")
		}
	}
	if guard := e.checkRoute(ctx); guard != nil {
		return result, guard
	}
	if err != nil {
		return result, errors.New("queue: could not run project command")
	}
	result.ExitCode, result.TimedOut = out.ExitCode, out.TimedOut
	if log == nil || out.ExitCode == 0 || out.TimedOut {
		return result, nil
	}
	// One byte beyond the excerpt cap tells the queue to discard the
	// fragment of the first line before redaction and publication.
	info, err := log.Stat()
	if err != nil {
		return result, errors.New("queue: cannot inspect precheck output")
	}
	n := min(info.Size(), (1<<20)+1)
	result.Output = make([]byte, n)
	if _, err := log.ReadAt(result.Output, info.Size()-n); err != nil {
		return queue.PrecheckResult{}, errors.New("queue: cannot read precheck output")
	}
	return result, nil
}

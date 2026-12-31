package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/prompt"
)

// RecordDispatch publishes a successful render before handing it to an agent.
// A missing judgment receipt must stop the dispatch. The display markers are
// best effort and never authorize a judgment.
func (e *Engine) RecordDispatch(ctx context.Context, req prompt.Request, rendered *prompt.Result) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !slices.Contains(prompt.Roles(), req.Role) {
		return &prompt.Stop{Reason: "unknown-role", Code: 2}
	}
	if req.Issue <= 0 || req.PR < 0 || rendered == nil || len(rendered.Prompt) == 0 {
		return &prompt.Stop{Reason: "usage", Code: 2}
	}
	at := time.Now()
	pin := req.Dispatch
	judge := req.Role == "qa" || req.Role == "reviewer" || req.Role == "security" || req.Role == "adversarial" ||
		req.Role == "docs" && req.ResultContext != ""
	if judge {
		pin = rendered.Dispatch
		if req.PR == 0 || !receiptID.MatchString(pin.ID) || !receiptSHA.MatchString(pin.SHA) ||
			pin.Epoch != "" && !receiptEpoch.MatchString(pin.Epoch) ||
			rendered.Inline != (req.Dispatch.ID == "") || !rendered.Inline && pin != req.Dispatch {
			return &prompt.Stop{Reason: "head-unresolved", Code: 1}
		}
		if err := e.recordJudgment(ctx, req.Role+"-pr"+strconv.Itoa(req.PR), pin, at); err != nil {
			return err
		}
	} else if rendered.Dispatch != (prompt.Dispatch{}) {
		return &prompt.Stop{Reason: "usage", Code: 2}
	}
	if req.Role == "developer" {
		if err := e.clearDeveloperBody(ctx, req.Issue); err != nil {
			return err
		}
	}
	// A prompt-only adapter still needs the pin when it posts the verdict.
	// An inherited driver ID always records a start, even under that adapter.
	if envValue(e.Env, "TALOS_PROMPT_ONLY") == "1" && req.Dispatch.ID == "" {
		return nil
	}
	if decisionKey(e.Config, "events.enabled") != "false" {
		var pr *int64
		if req.PR != 0 {
			pr = events.Count(int64(req.PR))
		}
		id := events.Identity{RunID: envValue(e.Env, "PIPELINE_RUN_ID"), DispatchID: pin.ID, InputSHA: pin.SHA, ResultContext: req.ResultContext}
		start, err := events.StageStart(req.Role, int64(req.Issue), pr, id, at)
		if err == nil {
			var path string
			path, err = e.eventLogPath()
			if err == nil {
				err = events.Append(ctx, path, start)
			}
		}
		if err != nil && !errors.Is(err, events.ErrNoRepository) && e.Warn != nil {
			e.Warn(fmt.Sprintf("warn reason=stage-start-failed issue=%d", req.Issue))
		}
	}
	if err := e.Board.StageLabel(ctx, req.Issue, req.Role); err != nil && e.Warn != nil {
		e.Warn(fmt.Sprintf("warn reason=stage-label-failed issue=%d", req.Issue))
	}
	return nil
}

func (e *Engine) eventLogPath() (string, error) {
	path, _ := e.Config.Text("events.path")
	if filepath.IsAbs(path) {
		return filepath.Clean(path), nil
	}
	common, err := events.CommonDir(e.Dir)
	if err != nil {
		return "", err
	}
	return events.ResolvePath(common, path)
}

// These are the fields accepted by review.LoadJudgment. In particular an
// inherited epoch must not inject another field or a second receipt line.
var (
	receiptID    = regexp.MustCompile(`^[0-9][0-9-]{0,79}$`)
	receiptSHA   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	receiptEpoch = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

func (e *Engine) recordJudgment(ctx context.Context, name string, pin prompt.Dispatch, at time.Time) error {
	if e.Lanes == nil {
		return events.ErrNoRepository
	}
	state, err := e.Lanes.StateDir(ctx)
	if err != nil {
		return err
	}
	dir := filepath.Join(state, "stage-start")
	for _, path := range []string{state, dir} {
		if path == dir {
			if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
		}
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0o022 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return errors.New("engine: unsafe dispatch directory")
		}
	}
	path := filepath.Join(dir, name)
	if info, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) && (err != nil || !info.Mode().IsRegular()) {
		return errors.New("engine: unsafe dispatch receipt")
	}
	f, err := os.CreateTemp(dir, ".start.*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	epoch := pin.Epoch
	if epoch != "" {
		epoch = " " + epoch
	}
	if err = f.Chmod(0o600); err == nil {
		_, err = fmt.Fprintf(f, "%d %s %s%s\n", at.Unix(), pin.SHA, pin.ID, epoch)
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// A developer must not send a PR body left by another dispatch. Unlink the
// body itself (including a link), but never follow a linked .talos directory.
func (e *Engine) clearDeveloperBody(ctx context.Context, issue int) error {
	top := e.Dir
	if e.Lanes != nil {
		out, err := NewRepository(e.Dir, e.Env).git(ctx, "rev-parse", "--show-toplevel")
		if err != nil {
			return err
		}
		top = strings.TrimSuffix(string(out), "\n")
	}
	root, err := os.OpenRoot(top)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Lstat(".talos")
	if errors.Is(err, os.ErrNotExist) || err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	if err != nil {
		return err
	}
	body := fmt.Sprintf(".talos/developer-pr-%d.body", issue)
	if info, err := root.Lstat(body); err == nil && info.IsDir() {
		return errors.New("engine: developer body is a directory")
	}
	if err := root.Remove(body); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

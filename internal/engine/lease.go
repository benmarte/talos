package engine

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/provider"
	"github.com/benmarte/talos/internal/router"
)

// LeaseStore uses the same checkout as the engine, not GIT_DIR or a caller's
// working directory. Linked worktrees must all contend on the same ledger.
func (e *Engine) LeaseStore() (*leases.Store, error) {
	o, err := leases.OptionsFromEnv(func(key string) string { return envValue(e.Env, key) }, e.Config.Get)
	if err != nil {
		return nil, err
	}
	o.Path, err = leases.LedgerPath(e.Dir, nil)
	if err != nil {
		return nil, err
	}
	o.Now = time.Now
	if raw := envValue(e.Env, "TALOS_NOW"); raw != "" {
		seconds, err := strconv.ParseUint(raw, 10, 63)
		if err != nil {
			return nil, errors.New("engine: invalid TALOS_NOW")
		}
		at := time.Unix(int64(seconds), 0)
		o.Now = func() time.Time { return at }
	}
	o.OtherUsersLive = true
	return leases.Open(o)
}

func (e *Engine) checkRoute(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if envValue(e.Env, "TALOS_RUN_POLICY") != "" || envValue(e.Env, "TALOS_RUN_SEAL") != "" ||
		envValue(e.Env, "TALOS_RUN_PID") != "" && envValue(e.Env, "TALOS_RUN_STARTED") != "" {
		if err := config.CheckRun(ctx, e.Dir, e.Env); err != nil {
			return &router.Stop{Reason: "config-unreadable"}
		}
	}
	return nil
}

// Claim is a separate, explicit provider operation. Merely asking for work
// must never assign an unassigned issue.
func (e *Engine) Claim(ctx context.Context, issue int) leases.Claim {
	if err := e.checkRoute(ctx); err != nil {
		return leases.Claim{Outcome: leases.ClaimUnreadable, Err: err}
	}
	c, err := leases.NewClaimer(e.Gate, e.Config.Get, envValue(e.Env, "TALOS_CLAIM_STATE"))
	if err != nil {
		return leases.Claim{Outcome: leases.ClaimUnreadable, Err: err}
	}
	return c.Claim(ctx, int64(issue))
}

func leaseWait(seconds int64) router.Result {
	return router.Result{Action: router.Action{Kind: router.Wait, Reason: router.WaitLease, RetryAfter: int(seconds)}}
}

func leaseFailure(err error) (router.Result, error) {
	var failure *leases.Error
	if errors.As(err, &failure) {
		switch failure.Reason {
		case leases.ReasonHeld, leases.ReasonUnavailable, leases.ReasonLockTimeout:
			return leaseWait(failure.RetryAfter), nil
		}
	}
	return router.Result{}, err
}

// A lease PID can be the session's, not this invocation's. Bind both checks
// and cleanup to the grant, so even a slow provider read cannot authorize a
// write under a replacement lease or cause us to drop one.
type routeLease struct {
	store *leases.Store
	lease leases.Lease
}

func (l routeLease) check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s, err := l.store.Check(l.lease.Issue)
	if err != nil {
		return err
	}
	if s.Lease == nil || s.Lease.PID != l.lease.PID || s.Lease.Held != l.lease.Held {
		return &leases.Error{Reason: leases.ReasonHeld, Issue: l.lease.Issue, RetryAfter: max(s.RetryAfter, 1)}
	}
	return nil
}

func (e *Engine) releaseRoute(l routeLease) {
	if _, err := l.store.ReleaseLease(l.lease); err != nil {
		decisionWarning(e.Warn, fmt.Sprintf("warn reason=lease-release-failed issue=%d", l.lease.Issue))
	}
}

// Only this function transfers a lease to the caller. Every other path,
// including cancellation during a read and a failed label write, releases it.
func (e *Engine) takeRoute(ctx context.Context, store *leases.Store, s *router.State, result router.Result, askKey string) (router.Result, error) {
	a := result.Action
	grant, err := store.Acquire(ctx, int64(a.Issue), nil)
	if err != nil {
		return leaseFailure(err)
	}
	l := routeLease{store, grant.Lease}
	transfer := false
	defer func() {
		if !transfer {
			e.releaseRoute(l)
		}
	}()
	if grant.Reclaimed {
		decisionWarning(e.Warn, fmt.Sprintf("talos next: lease reclaimed from dead holder issue=%d", a.Issue))
	}
	if err := l.check(ctx); err != nil {
		return leaseFailure(err)
	}
	if ok, err := e.designStill(ctx, s, result); err != nil || !ok {
		if ctx.Err() != nil || provider.ExitCode(err) == 7 {
			return e.nextFailure(ctx, err)
		}
		return router.Result{Action: router.Action{Kind: router.Wait, Reason: router.WaitOwner, Issue: a.Issue, Hint: "design-changed"}}, nil
	}
	if w := result.Due; w != nil {
		ci, err := e.ciRun(ctx, "pr")
		if err != nil {
			return e.nextFailure(ctx, err)
		}
		if ci == nil || w.PR != a.PR || w.Issue != a.Issue {
			return routeFailure(&router.Stop{Reason: router.StopStateUnavailable})
		}
		out, err := e.Gate.Do(ctx, "pr-head", []string{strconv.Itoa(a.PR)}, nil)
		if ctx.Err() != nil || provider.ExitCode(err) == 7 {
			return e.nextFailure(ctx, err)
		}
		head := strings.TrimRight(string(out), "\n")
		confirmed := false
		if err == nil && head == w.Head && receiptSHA.MatchString(head) {
			if err := l.check(ctx); err != nil {
				return leaseFailure(err)
			}
			confirmed, err = ci.Confirm(*w, head)
		}
		if err != nil || !confirmed {
			return router.Result{Action: router.Action{Kind: router.Wait, Reason: router.WaitCIPending, RetryAfter: 1}}, nil
		}
	}
	if err := e.checkRoute(ctx); err != nil {
		return e.nextFailure(ctx, err)
	}
	if slices.Contains(s.SpecUnblocked, a.Issue) {
		if err := l.check(ctx); err != nil {
			return leaseFailure(err)
		}
		args := []string{strconv.Itoa(a.Issue), "--remove", router.SpecParkLabel}
		if _, err := e.Gate.Do(ctx, "label-issue", args, nil); err != nil {
			// Never turn an uncertain write into a retryable read wait.
			return e.nextFailure(ctx, &router.Stop{Reason: router.StopLabelFailed})
		}
	}
	if a.Stage == router.StageQA && a.PR > 0 {
		if err := l.check(ctx); err != nil {
			return leaseFailure(err)
		}
		if err := recordAskedSpec(ctx, filepath.Dir(store.Path()), a.PR, askKey); err != nil {
			decisionWarning(e.Warn, fmt.Sprintf("warn reason=spec-stamp-failed issue=%d", a.Issue))
			return e.nextFailure(ctx, &router.Stop{Reason: "spec-stamp-failed"})
		}
	}
	if store.HolderUnset() {
		decisionWarning(e.Warn, "warn reason=lease-holder-unset")
	}
	if err := l.check(ctx); err != nil {
		return leaseFailure(err)
	}
	transfer = true
	return result, nil
}

// Do not leave a previous QA's question in force when the current one has
// none. Rename rather than truncate: the target must never direct a write.
func recordAskedSpec(ctx context.Context, common string, pr int, key string) error {
	path := filepath.Join(common, "talos-spec-qa."+strconv.Itoa(pr))
	if key == "" {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("engine: invalid QA spec record")
		}
		return os.Remove(path)
	}
	f, err := os.CreateTemp(common, ".talos-spec-qa.*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(key + "\n")
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func (e *Engine) contextStop(ctx context.Context, s *router.State, a router.Action) *router.Stop {
	if envValue(e.Env, "TALOS_RUN_PID") != "" || decisionKey(e.Config, "execution.orchestrator") != "llm" && decisionKey(e.Config, "vcs.provider") != "file" {
		return nil
	}
	budget, err := strconv.ParseInt(decisionKey(e.Config, "execution.context_budget_tokens"), 10, 64)
	if err != nil || budget <= 0 {
		return nil
	}
	size, ok := sessionContext(ctx, envValue(e.Env, "TALOS_TRANSCRIPT_PATH"))
	if !ok {
		decisionWarning(e.Warn, "warn reason=context-unknown")
	} else if size >= budget && a.Kind == router.Dispatch && (a.PR == 0 || a.Reason == "spec-repair") && slices.Contains(s.Queued, a.Issue) {
		return &router.Stop{Reason: router.StopContextBudget, Size: size, Budget: budget}
	}
	return nil
}

// Only this session's latest call counts. A streamed update replaces that
// call's usage without moving an older message to the front of the queue.
func sessionContext(ctx context.Context, path string) (int64, bool) {
	if !filepath.IsAbs(path) || !strings.HasSuffix(path, ".jsonl") {
		return 0, false
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return 0, false
	}
	const limit = 64 << 20
	start := max(info.Size()-limit, 0)
	s := bufio.NewScanner(io.NewSectionReader(f, start, info.Size()-start))
	s.Buffer(nil, limit+1)
	if start > 0 {
		s.Scan() // the first record may have been split
	}
	seen := make(map[string]bool)
	var last string
	var size int64
	var known bool
	for s.Scan() {
		if ctx.Err() != nil {
			return 0, false
		}
		if !bytes.Contains(s.Bytes(), []byte(`"usage"`)) {
			continue
		}
		row, _ := events.ParseRow(s.Bytes())
		msg, _ := row["message"].(map[string]any)
		usage, ok := msg["usage"].(map[string]any)
		if !ok {
			continue
		}
		id, _ := events.Event(msg).Key("id")
		if id != "" {
			if seen[id] && id != last {
				continue
			}
			seen[id] = true
		}
		known, last, size = true, id, 0
		for _, key := range []string{"input_tokens", "cache_read_input_tokens", "cache_creation_input_tokens"} {
			if v, ok := events.Event(usage).Amount(key); ok {
				if v >= float64(math.MaxInt64-size) {
					size = math.MaxInt64
					break
				}
				size += int64(v)
			}
		}
	}
	return size, known && s.Err() == nil
}

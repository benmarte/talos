package engine

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/runner"
	"github.com/benmarte/talos/internal/scheduler"
)

// A run is not a child dispatch or a continuation of an inherited run. In
// particular, dropping just the seal could turn a stale binding into defaults.
func runEnvironment(root string, env []string) ([]string, bool) {
	if envValue(env, "TALOS_RUN_PID") != "" && envValue(env, "TALOS_RUN_STARTED") != "" {
		return nil, false
	}
	out := lanes.GitEnv(env)
	kept := out[:0]
	for _, entry := range out {
		key, value, _ := strings.Cut(entry, "=")
		switch key {
		case "TALOS_RUN_PROJECT", "TALOS_RUN_BASE_BLOB", "TALOS_RUN_POLICY", "TALOS_RUN_SEAL":
			return nil, false
		case "TALOS_LEASE_PID", "TALOS_REVIEW_KEY", "TALOS_CLAIM_STATE", "TALOS_LANE_STOP", "TALOS_ADMISSION_STOP",
			"TALOS_ADMISSION_HELD", "TALOS_ADMISSION_DIRECT", "TALOS_ADMISSION_WAIT_DIR", "TALOS_ADMISSION_ISSUE",
			"TALOS_CI_REPEAT", "TALOS_CI_VISITED", "TALOS_HUMAN_MERGE", "TALOS_PROVIDER_DEFERRED", "TALOS_SPRINT_CALLER",
			"TALOS_ISSUE", "TALOS_ISSUE_NUMBER", "TALOS_DISPATCH_EPOCH", "TALOS_RESULT_EFFECT",
			"TALOS_RESULT_DIGEST", "TALOS_WRITE_LOG", "TALOS_QA_RESULTS",
			"TALOS_PR", "TALOS_ROLE", "TALOS_DISPATCH_ID", "TALOS_DISPATCH_SHA", "TALOS_RESULT_CONTEXT":
			continue
		case "TALOS_HOME", "PIPELINE_CONFIG":
			if value != "" && !filepath.IsAbs(value) {
				entry = key + "=" + root + "/" + value
			}
		}
		if !strings.HasPrefix(key, "TALOS_RUN_") {
			kept = append(kept, entry)
		}
	}
	return kept, true
}

// Open and capabilities are offline. Do not fetch, claim a lane, resolve
// credentials or run anything against an incompatible tracker.
func discoverRun(ctx context.Context, dir string, env []string, warn func(string)) (*Engine, string) {
	return new(runProcess).discover(ctx, dir, env, warn)
}

func (p *runProcess) discover(ctx context.Context, dir string, env []string, warn func(string)) (*Engine, string) {
	tell := func(line string) {
		if warn != nil {
			warn(line)
		}
	}
	c, err := config.Load(ctx, dir, env)
	if err != nil {
		policyNote(err, tell)
		return nil, "config-unreadable"
	}
	// The checkout is read again once it is sealed, and again in its lane.
	for _, note := range ConfigNotes(c) {
		if !slices.Contains(p.noted, note) {
			p.noted = append(p.noted, note)
			tell(note)
		}
	}
	if layers := c.LoadErrors(); len(layers) != 0 {
		tell("config: unreadable configuration: " + strings.Join(layers, ", "))
		return nil, "config-unreadable"
	}
	e, err := Open(ctx, dir, env, c, warn)
	if err != nil {
		return nil, "config-invalid"
	}
	if e.Lanes == nil || e.Landing == nil {
		return nil, "state-unavailable"
	}
	return e, ""
}

// policyNote says that a run's own settings were refused. Another refusal can
// name a profile or quote a value, so only the reason is given for those.
func policyNote(err error, warn func(string)) {
	var refusal *config.Error
	if errors.As(err, &refusal) && refusal.Reason == "run-policy-unreadable" {
		warn(refusal.Message)
	}
}

// baseBlob distinguishes a reachable remote without that branch/file from an
// unreadable one. The latter cannot silently authorize the checkout's commands.
func baseBlob(ctx context.Context, e *Engine, git landing.GitCLI) (string, error) {
	branch := "refs/heads/" + e.Base
	cmd := exec.CommandContext(ctx, "git", "ls-remote", "--exit-code", "origin", branch)
	cmd.Dir = e.Dir
	cmd.Env = append(git.Env[:len(git.Env):len(git.Env)], "GIT_TERMINAL_PROMPT=0")
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 2 && ctx.Err() == nil {
			return "", nil
		}
		return "", err
	}
	if err := git.FetchBase(ctx, e.Base); err != nil {
		return "", err
	}
	out, err := NewRepository(e.Dir, e.Env).git(ctx, "ls-tree", "--full-tree", "refs/remotes/origin/"+e.Base, "--", "talos.pipeline.json")
	if err != nil || len(out) == 0 {
		return "", err
	}
	fields := strings.Fields(string(out))
	if len(fields) != 4 || fields[3] != "talos.pipeline.json" || !objectID.MatchString(fields[2]) {
		return "", errors.New("invalid base tree entry")
	}
	if fields[1] != "blob" || fields[0] != "100644" && fields[0] != "100755" {
		return "", nil
	}
	return fields[2], nil
}

func (p *runProcess) seal(ctx context.Context, initial *Engine, top, state string) (*Engine, string, string) {
	if p.resume != nil {
		return p.resumeSeal(ctx, initial, state)
	}
	dir, base := initial.Dir, initial.Base
	env := initial.Env
	git := landing.GitCLI{Dir: dir, Env: env}
	remote, remoteErr := git.OriginURL(ctx)
	blob := ""
	if envValue(env, "PIPELINE_CONFIG") == "" {
		if remoteErr != nil {
			// A broken origin is not the same thing as no origin.
			remotes, err := NewRepository(dir, env).git(ctx, "remote")
			if err != nil || slices.Contains(strings.Fields(string(remotes)), "origin") {
				return nil, "", "config-base-unfetchable base=" + base
			}
		} else {
			var err error
			blob, err = baseBlob(ctx, initial, git)
			if err != nil {
				return nil, "", "config-base-unfetchable base=" + base
			}
			if blob == "" {
				p.warn("note reason=config-base-absent base=" + base)
			}
		}
	}
	if blob != "" {
		env = append(env, "TALOS_RUN_BASE_BLOB="+blob)
	} else {
		project := initial.Config.Sources().Project
		if project == "" {
			if envValue(env, "PIPELINE_CONFIG") != "" {
				return nil, "", "config-unreadable"
			}
			project = filepath.Join(top, "talos.pipeline.json")
		} else if !filepath.IsAbs(project) {
			project = filepath.Join(dir, project)
		}
		env = append(env, "TALOS_RUN_PROJECT="+project)
	}
	pid := strconv.Itoa(os.Getpid())
	env = append(env, "TALOS_RUN_PID="+pid, "TALOS_RUN_STARTED="+p.since.UTC().Format(time.RFC3339),
		"TALOS_ADMISSION_STOP="+strconv.FormatInt(p.since.UnixNano(), 10)+" "+filepath.Join(state, "run.stop"))
	if envValue(env, "PIPELINE_RUN_ID") == "" {
		env = append(env, "PIPELINE_RUN_ID="+pid+"-"+p.since.UTC().Format("20060102T150405Z"))
	}
	pin, err := config.PinRun(ctx, dir, env, base)
	if err != nil {
		var failed *config.Error
		if errors.As(err, &failed) && failed.ExitCode == config.ExitBaseMismatch {
			return nil, "", "config-base-mismatch base=" + base
		}
		policyNote(err, p.warn)
		return nil, "", "config-unreadable"
	}
	provisional := append(env, pin.Env()...)
	note := ""
	e, reason := p.discover(ctx, dir, provisional, func(line string) {
		if value, ok := strings.CutPrefix(line, "note reason=queue-ci-protected base="); ok && queueNoteBase.MatchString(value) {
			note = value
		} else {
			p.warn(line)
		}
	})
	if reason != "" {
		return nil, "", reason
	}
	models, err := pinModels(ctx, e.Config)
	if err != nil {
		return nil, "", "model-resolve-failed"
	}
	decisions, err := e.Decisions(ctx, p.opt.Issue)
	if err != nil {
		return nil, "", "config-unreadable"
	}
	// Only the final seal is exported to a stage. Replace both assignments,
	// rather than depending on consumers to pick the last of duplicate keys.
	provisional = append(provisional, "TALOS_RUN_DRAFT="+strconv.FormatBool(decisions.Draft),
		"TALOS_RUN_QUEUE_CI="+decisions.QueueCI, "TALOS_RUN_QUEUE_CI_NOTE="+note, "TALOS_RUN_MODELS="+models)
	sealed, err := config.SealRun(ctx, dir, provisional, base)
	if err != nil {
		policyNote(err, p.warn)
		return nil, "", "config-unreadable"
	}
	copy(provisional[len(env):], sealed.Env())
	if err := config.CheckRun(ctx, dir, provisional); err != nil {
		policyNote(err, p.warn)
		return nil, "", "config-unreadable"
	}
	e, reason = p.discover(ctx, dir, provisional, p.warn)
	return e, remote, reason
}

var modelName = regexp.MustCompile(`^[a-zA-Z0-9_./:+@-]{1,256}$`)

func wantsModel(c runner.Connection) bool {
	if c.Skip != "" || c.Model != "" && c.Model != "auto" {
		return false
	}
	if c.Runner == runner.Claude {
		var previous, model string
		for _, arg := range c.Args {
			if value, ok := strings.CutPrefix(arg, "--model="); ok {
				model = value
			} else if previous == "--model" {
				model = arg
			}
			previous = arg
		}
		return model == ""
	}
	return true
}

// Resolve only reachable gateways, once per URL and selection pattern. Neither
// the address nor the token travels in the policy or in a diagnostic.
func pinModels(ctx context.Context, c *config.Config) (string, error) {
	r, err := runner.ResolveConfig(c)
	if err != nil {
		return "", err
	}
	if r.Agents.ModelFrom == "" {
		anyGateway := false
		for _, profile := range r.Profiles {
			anyGateway = anyGateway || profile.ModelFrom != ""
		}
		if !anyGateway {
			return "", nil
		}
	}
	var token string
	var rows []string
	seen := make(map[string]bool)
	answers := make(map[[2]string]string)
	resolve := func(owner string, conn runner.Connection, view runner.Agents) error {
		if seen[owner] || view.ModelFrom == "" || !wantsModel(conn) {
			return nil
		}
		key := [2]string{view.ModelFrom, view.ModelMatch}
		id, ok := answers[key]
		if !ok {
			if len(answers) == 0 {
				token = userSecret(c.Sources().SecretsPath, "MODEL_FROM_TOKEN")
			}
			var err error
			id, err = runner.GatewayModel(ctx, key[0], key[1], token)
			if err != nil || !modelName.MatchString(id) || strings.HasPrefix(id, "env:") {
				return errors.New("model-resolve-failed")
			}
			answers[key] = id
		}
		seen[owner] = true
		rows = append(rows, owner+" "+id)
		return nil
	}
	for _, role := range prompt.Roles() {
		primary, err := r.Primary(role, false)
		if err != nil {
			return "", err
		}
		owner, view := "-", r.Agents
		if name := r.Agents.Roles[role].Profile; name != "" {
			owner, view = name, r.Profiles[name]
		}
		if err := resolve(owner, primary, view); err != nil {
			return "", err
		}
		chain, _ := r.Fallbacks(role, primary)
		for _, next := range chain {
			if next.Profile != "" {
				if err := resolve(next.Profile, next, r.Profiles[next.Profile]); err != nil {
					return "", err
				}
			}
		}
	}
	return strings.Join(rows, "\n"), nil
}

// userSecret reads only the private user-level .env named by config.Sources.
// Never consult process variables or a checkout, follow the file through a
// link, or interpret a value as shell input.
func userSecret(path, key string) string {
	if !filepath.IsAbs(path) || filepath.Base(path) != ".env" || key == "" {
		return ""
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return ""
	}
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); !errors.Is(err, os.ErrNotExist) {
			return ""
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	f, err := os.OpenFile(filepath.Join(dir, ".env"), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Mode() != 0600 || info.Size() > 1<<20 {
		return ""
	}
	st := info.Sys().(*syscall.Stat_t)
	if st.Uid != uint32(os.Getuid()) || st.Nlink != 1 {
		return ""
	}
	named, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, named) {
		return ""
	}
	return dotenvValue(f, info.Size(), key)
}

func dotenvValue(f *os.File, size int64, key string) string {
	scan := bufio.NewScanner(io.LimitReader(f, size))
	for scan.Scan() {
		name, value, ok := strings.Cut(strings.TrimPrefix(scan.Text(), "export "), "=")
		if !ok || name != key {
			continue
		}
		if n := len(value); n >= 2 && (value[0] == '\'' || value[0] == '"') && value[n-1] == value[0] {
			value = value[1 : n-1]
		}
		if strings.ContainsFunc(value, unicode.IsControl) {
			return ""
		}
		return value
	}
	return ""
}

func (p *runProcess) reportRemaining() {
	if len(p.pending) > 0 {
		left := lanes.Refill{Current: p.pending[0], Rest: p.pending[1:]}
		p.warn("talos: lane refill not-started=" + left.String())
	}
}

// A claim names a PID, not a goroutine. One claim therefore admits exactly
// one consumer, even when max_lanes or issues.max_parallel permits more runs.
// Only NextIssue's proof of a safe handover lets the scheduler send more work.
func (p *runProcess) refill(ctx context.Context, e *Engine) RunResult {
	q := lanes.Refill{Current: p.pending[0], Rest: p.pending[1:]}
	var last RunResult
	used := 0
	_, err := scheduler.Run(ctx, p.pending, scheduler.Options{Workers: 1, GlobalCap: 1}, func(ctx context.Context, issue int) scheduler.Result {
		if p.driver.StopPending() {
			last = RunResult{Line: "stop reason=stop-requested"}
			return scheduler.Result{}
		}
		if config.CheckRun(ctx, e.Dir, e.Env) != nil {
			last = runRefusal("config-unreadable")
			return scheduler.Result{}
		}
		o := p.opt
		o.Issue, o.MaxIterations = issue, o.MaxIterations-used
		last = runForeground(ctx, e, o, p.driver)
		used += last.Passes
		return p.nextIssue(ctx, e, &q, used, &last)
	})
	if err != nil && ctx.Err() == nil {
		last = runRefusal("refill-failed")
	}
	last.Passes = used
	return interruptedRun(ctx, last)
}

func (p *runProcess) nextIssue(ctx context.Context, e *Engine, q *lanes.Refill, used int, last *RunResult) scheduler.Result {
	issue := q.Current
	line, stop := strings.CutPrefix(last.Line, "stop ")
	state, why := lanes.RefillOutcome(line)
	if last.Passes > 0 || stop && state != "" {
		p.pending = q.Rest
	}
	if !stop || state == "" || last.Exit != 0 || len(q.Rest) == 0 || ctx.Err() != nil {
		if strings.HasPrefix(last.Line, "stop reason=iterations-exhausted ") {
			last.Line = fmt.Sprintf("stop reason=iterations-exhausted max=%d", p.opt.MaxIterations)
		}
		return scheduler.Result{}
	}
	if config.CheckRun(ctx, e.Dir, e.Env) != nil {
		*last = runRefusal("config-unreadable")
		return scheduler.Result{}
	}
	// A lease wait is a valid parked end. Never try to release that other
	// owner's lease: only this driver's own records are given back.
	if _, err := p.leases.ReleaseRun(os.Getpid()); err != nil {
		*last = runRefusal("lease-release-failed")
		return scheduler.Result{}
	}
	p.workState(ctx, e)
	step := lanes.RefillStep{Why: "stop-requested"}
	if !p.driver.StopPending() {
		var err error
		step, err = p.lane.NextIssue(ctx, q, line, used, p.opt.MaxIterations, p.since)
		if err != nil || step.Why == "unfinished-work" {
			p.warn(fmt.Sprintf("talos: lane refill held issue=%d why=unfinished-work path=%s", issue, p.lane.Path))
			return scheduler.Result{}
		}
	}
	if state == lanes.RefillParked {
		saved := p.point.Kept == "1"
		p.point.Parked = &control.Parked{Issue: issue, Reason: why, Saved: &saved}
	}
	next := "none"
	if step.Next > 0 {
		next = strconv.Itoa(step.Next)
	}
	p.warn(fmt.Sprintf("talos: lane refill issue=%d state=%s why=%s next=%s", issue, state, why, next))
	if step.Next == 0 {
		p.point.Settled = true
		last.Line = "stop reason=" + step.Why
		if step.Why == "iterations-exhausted" {
			last.Line += " max=" + strconv.Itoa(p.opt.MaxIterations)
		}
		return scheduler.Result{}
	}
	p.point.Stage, p.point.Issue, p.point.PR = "refill", step.Next, 0
	p.point.WIP, p.point.Kept, p.point.Refill = "clean", "", q.Rest
	p.checkpoint()
	return scheduler.Result{State: step.State, Reason: step.Why}
}

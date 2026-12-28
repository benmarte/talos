package engine

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/runner"
)

// AgentModels shares one discovery per URL and pattern across a batch. The
// driver's provisional --run-models emits each owner only once; ordinary
// queries inside a run can only read its already sealed model choices.
func (e *Engine) AgentModels(ctx context.Context, cfg runner.Config, pin bool) func(string, runner.Connection) (string, string, error) {
	type answer struct {
		id  string
		err error
	}
	var cache map[[2]string]answer
	var token string
	var pinned map[string]string
	var pinErr error
	if !pin && envValue(e.Env, "TALOS_RUN_POLICY") != "" {
		pinned, pinErr = e.runModels()
	}
	seen := map[string]bool{}
	return func(role string, c runner.Connection) (string, string, error) {
		owner := cfg.Agents.Roles[role].Profile
		if c.Entry != "" {
			owner = c.Profile
			if owner == "" {
				return "", "", nil
			}
		}
		view := cfg.Agents
		if owner != "" {
			view = cfg.Profiles[owner]
		}
		owner = cmp.Or(owner, "-")
		if view.ModelFrom == "" || !wantsModel(c) || pin && seen[owner] {
			return "", "", nil
		}
		failure := &runner.Error{Code: runner.ExitIneligible, Reason: "model-resolve-failed"}
		if pinErr != nil {
			return owner, "", failure
		}
		if pinned != nil {
			if pinned[owner] == "" {
				return owner, "", failure
			}
			return owner, pinned[owner], nil
		}
		key := [2]string{view.ModelFrom, view.ModelMatch}
		value, ok := cache[key]
		if !ok {
			if cache == nil {
				cache = make(map[[2]string]answer)
				token = userSecret(e.Config.Sources().SecretsPath, "MODEL_FROM_TOKEN")
			}
			value.id, value.err = runner.GatewayModel(ctx, key[0], key[1], token)
			if value.err != nil || !modelName.MatchString(value.id) || strings.HasPrefix(value.id, "env:") || token != "" && strings.Contains(value.id, token) {
				value.id, value.err = "", failure
			}
			cache[key] = value
		}
		seen[owner] = true
		return owner, value.id, value.err
	}
}

// AgentAvailability does not materialize a prompt, start a hook or resolve a
// token. A failure to read the policy or to probe a slot is not availability.
func (e *Engine) AgentAvailability(ctx context.Context, req prompt.Request) (string, error) {
	if err := e.checkRoute(ctx); err != nil {
		return "", err
	}
	r, err := e.stageRunner()
	if err != nil {
		return "", err
	}
	ask := runner.Request{Dir: e.Dir, Env: e.Env, Role: req.Role, Issue: req.Issue, Restamp: req.Shape == prompt.Restamp}
	if envValue(e.Env, "TALOS_RUN_POLICY") != "" {
		if ask.Models, err = e.runModels(); err != nil {
			return "", err
		}
	}
	if flag := envValue(e.Env, "TALOS_PARALLEL_CHILD"); flag != "" {
		if flag != "1" {
			return "", &runner.Error{Code: runner.ExitIneligible, Reason: "parallel-ineligible", Detail: "detail=flag"}
		}
		observers, _ := e.Config.Get("observers")
		list, _ := observers.([]any)
		ask.RoleProfile = envValue(e.Env, "TALOS_ROLE_PROFILE")
		ask.Parallel = &runner.Parallel{ReadOnly: envValue(e.Env, "TALOS_RESULT_READONLY") == "1", ResultContext: envValue(e.Env, "TALOS_RESULT_CONTEXT"),
			Hooks: decisionKey(e.Config, "hooks.pre_dispatch") != "" || decisionKey(e.Config, "hooks.post_stage") != "", Observers: len(list) != 0}
	}
	common, err := events.CommonDir(e.Dir)
	if err != nil && !errors.Is(err, events.ErrNoRepository) {
		return "", err
	}
	ready, wait, err := r.ReadyAccounts(ask, common)
	switch {
	case err != nil:
		return "", err
	case wait != nil:
		return wait.String(), nil
	case len(ready) > 0:
		return "ready " + strings.Join(ready, " "), nil
	default:
		return "down", nil
	}
}

// A hand dispatch has no driver seal. Pin the files before any hook, and accept
// a user-file edit only if the effective configuration is identical. Without an
// edit, what the file means here must still be the same (userGuard).
func (e *Engine) guardAgent(ctx context.Context, ask *runner.Request) error {
	sources := e.Config.Sources()
	var checkout func(string) bool
	var err error
	if e.Lanes != nil {
		ask.GuardFiles, checkout, err = e.stageGuard(ctx, e.Dir, "")
		if err != nil {
			return err
		}
	} else {
		ask.GuardFiles = []string{filepath.Join(e.Dir, "talos.pipeline.json")}
	}
	global := sources.Global
	if global == "" && sources.SecretsPath != "" {
		global = filepath.Join(filepath.Dir(sources.SecretsPath), "talos.pipeline.json")
	}
	for _, path := range []string{global, sources.Project} {
		if path = e.guardFile(path); path != "" && !slices.Contains(ask.GuardFiles, path) {
			ask.GuardFiles = append(ask.GuardFiles, path)
		}
	}
	ask.PinGuard()
	var user *userGuard
	file := e.guardFile(sources.Global)
	if file != "" {
		if user, err = e.newUserGuard(ctx, sources.Global); err != nil {
			return err
		}
		ask.GuardView = func() string {
			if user.changed(ctx) {
				return file
			}
			return ""
		}
	}
	ask.GuardAllows = func(path string) bool {
		if user != nil && path == file {
			return user.allows(ctx)
		}
		return checkout != nil && checkout(path)
	}
	return nil
}

// RunAgent dispatches a task already rendered by an orchestrator. In
// particular it cannot manufacture a judgment receipt from untrusted stdin.
func (e *Engine) RunAgent(ctx context.Context, req prompt.Request, profile []byte, task string, stdout, stderr io.Writer) (runner.Result, error) {
	var result runner.Result
	if err := e.checkRoute(ctx); err != nil {
		return result, err
	}
	// A stage started by the driver must use Execute, with its existing
	// receipt, sealed run policy and pinned base profile. Never reinterpret
	// a clipped driver environment as an ordinary hand dispatch.
	for _, key := range []string{"TALOS_RUN_POLICY", "TALOS_RUN_SEAL", "TALOS_RUN_STARTED", "TALOS_RUN_PID", "TALOS_RUN_SAVES", "TALOS_RUN_STAGE", "TALOS_DISPATCH_ID", "TALOS_DISPATCH_SHA", "TALOS_RESULT_CONTEXT", "TALOS_PARALLEL_CHILD"} {
		if envValue(e.Env, key) != "" {
			return result, &runner.Error{Code: runner.ExitIneligible, Reason: "nested-dispatch"}
		}
	}
	if req.Issue > 0 {
		if err := e.DispatchBudget(ctx, req.Issue); err != nil {
			return result, err
		}
	}
	r, err := e.stageRunner()
	if err != nil {
		return result, err
	}
	primary, err := r.Config.Primary(req.Role, req.Shape == prompt.Restamp)
	if err != nil {
		return result, err
	}
	if err := primary.CheckCommand(); err != nil {
		return result, &prompt.Stop{Reason: "runner-command-invalid", Code: 1, Err: err}
	}
	program, err := os.Executable()
	if err != nil || !filepath.IsAbs(program) || len(profile) == 0 {
		return result, &prompt.Stop{Reason: "role-profile", Code: 1}
	}
	scripts, err := e.scriptsDir()
	if err != nil {
		return result, err
	}
	install, cleanup, err := talos.Materialize("")
	if err != nil {
		return result, err
	}
	defer cleanup()
	r.Install = install
	x := Execution{Request: req}
	env := x.stageEnv(e.Env, e.Dir, program)
	env = slices.DeleteFunc(env, func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "TALOS_ROLE_PROFILE", "TALOS_SHAPE", "TALOS_CONTEXT_WINDOW", "TALOS_MODEL", "TALOS_USAGE_FILE", "TALOS_EFFORT":
			return true
		case "TALOS_ISSUE", "TALOS_ISSUE_NUMBER":
			return req.Issue == 0
		}
		return false
	})
	env = append(env, "TALOS_EFFORT="+primary.Effort)
	ask := runner.Request{Dir: e.Dir, Role: req.Role, Issue: req.Issue, Restamp: req.Shape == prompt.Restamp,
		NativeProgram: program, ProfileText: []byte(nativeCommands(program, scripts, install).Replace(string(profile))),
		Task: task, Stdout: stdout, Stderr: stderr, CheckPolicy: e.checkRoute}
	if err := e.guardAgent(ctx, &ask); err != nil {
		return result, err
	}
	if e.Lanes != nil && req.Issue > 0 {
		if err := x.restore(ctx, e, r, e.Dir); err != nil {
			return result, &prompt.Stop{Reason: "work-unsaved", Code: 1, Err: err}
		}
		ask.SavedNote = string(x.Request.SavedWork)
	}
	if agentNeedsGateway(r.Config, req.Role, primary) {
		r.ModelToken = userSecret(e.Config.Sources().SecretsPath, "MODEL_FROM_TOKEN")
	}
	if r.Config.Agents.ClaudeAPICredits || hasCreditProfile(r.Config) {
		r.CreditsKey = userSecret(e.Config.Sources().SecretsPath, "CLAUDE_API_CREDITS_KEY")
	}
	log := stageLog{e: e, ctx: ctx, dir: e.Dir, req: req, env: env}
	log.standaloneCheck = func(ctx context.Context) error {
		if ask.ChangedFile() != "" {
			return &runner.Error{Code: runner.ExitConfigMutated, Reason: "config-mutated"}
		}
		return e.checkRoute(ctx)
	}
	if req.Issue > 0 && slices.Contains(prompt.Roles(), req.Role) {
		// This identity belongs only to the event log. Passing it to a child
		// as a driver dispatch would give a hand-rendered prompt authority.
		var nonce [8]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return result, err
		}
		log.req.Dispatch.ID = fmt.Sprintf("%d-%d-%d-%d", time.Now().Unix(), os.Getpid(), binary.BigEndian.Uint32(nonce[:4]), binary.BigEndian.Uint32(nonce[4:]))
		log.env = append(env[:len(env):len(env)], "PIPELINE_RUN_ID=standalone-"+log.req.Dispatch.ID)
	}
	started := false
	r.Observe = func(event runner.Event) {
		if event.Kind == runner.EventLaunch && !started && log.req.Dispatch.ID != "" {
			started = true
			row, err := events.StageStart(req.Role, int64(req.Issue), log.pr(), log.identity(), time.Now())
			if err == nil {
				log.append(ctx, row)
			}
			if err := e.Board.StageLabel(ctx, req.Issue, req.Role); err != nil {
				log.warn("warn reason=stage-label-failed issue=" + strconv.Itoa(req.Issue))
			}
		}
		log.observe(event)
	}
	if err := log.start(&ask); err != nil {
		return result, err
	}
	defer log.stop()
	ask.Env, err = e.stageGit(ctx, env, e.Dir, program, install, false)
	if err != nil {
		return result, err
	}
	result, err = r.Run(ctx, ask)
	// No driver saves a stage started by hand (#1687): a developer or docs stage
	// that ends without success keeps its edits under the issue's local ref, as
	// a driven stage's do, and the next dispatch of that role restores them.
	if x.work != nil && (err != nil || result.Canceled || ctx.Err() != nil || result.ExitCode != 0 || result.Mutated != "") {
		x.Result = result
		x.handSave(ctx, stderr)
	}
	if result.Canceled || ctx.Err() != nil {
		return result, context.Cause(ctx)
	}
	if result.Mutated == "" && !slices.ContainsFunc(result.Attempts, func(a runner.Attempt) bool { return a.GroupAlive }) {
		if observerErr := log.finish(); observerErr != nil && result.ExitCode == 0 {
			result.ExitCode, result.Class, err = 1, runner.ClassTask, observerErr
		}
	}
	if seconds, parseErr := strconv.ParseUint(envValue(env, "TALOS_STAGE_DURATION_S"), 10, 33); parseErr == nil {
		result.Elapsed = time.Duration(seconds) * time.Second
	}
	log.complete(result)
	if result.Mutated == "" && ask.ChangedFile() != "" {
		return runner.Result{}, &runner.Error{Code: runner.ExitConfigMutated, Reason: "config-mutated"}
	}
	return result, err
}

func agentNeedsGateway(cfg runner.Config, role string, primary runner.Connection) bool {
	view := cfg.Agents
	if name := view.Roles[role].Profile; name != "" {
		view = cfg.Profiles[name]
	}
	if view.ModelFrom != "" && wantsModel(primary) {
		return true
	}
	chain, _ := cfg.Fallbacks(role, primary)
	for _, c := range chain {
		if c.Profile != "" && cfg.Profiles[c.Profile].ModelFrom != "" && wantsModel(c) {
			return true
		}
	}
	return false
}

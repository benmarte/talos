package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/benmarte/talos"
	"github.com/benmarte/talos/internal/analytics"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/runner"
)

func (e *Engine) bindBench(ctx context.Context, env *analytics.Env) {
	env.RunBench = func(suite *analytics.Suite, measurements string, stdout, stderr io.Writer) int {
		fail := func(code int, reason string) int {
			if ctx.Err() != nil {
				return 130
			}
			fmt.Fprintln(stderr, "bench: "+reason)
			return code
		}
		if e.mergeReadOnly() {
			return reportStop(stdout, "result-readonly", 1)
		}
		plan, err := suite.PlanBench(e.readBenchPrompt, measurements != "")
		if err != nil {
			return fail(2, err.Error())
		}
		if e.checkRoute(ctx) != nil || len(e.Config.LoadErrors()) != 0 {
			return fail(1, "config unreadable")
		}
		common, err := events.CommonDir(e.Dir)
		if err != nil {
			return fail(1, "not a git repository")
		}
		inside, err := NewRepository(e.Dir, e.Env).git(ctx, "rev-parse", "--is-inside-work-tree")
		if err != nil || string(inside) != "true\n" {
			return fail(1, "not a git repository")
		}
		user, err := e.benchUser()
		if err != nil {
			return fail(1, "cannot isolate user configuration")
		}
		var id analytics.BenchIdentity
		var receipts io.WriteCloser
		if measurements != "" {
			id, err = e.benchIdentity(ctx)
			if err != nil {
				return fail(2, err.Error())
			}
			file, err := e.openBenchExport(measurements, common)
			if err != nil {
				return fail(2, err.Error())
			}
			receipts = file
		}
		err = e.runBench(ctx, common, user, suite.Stage, plan, id, stdout, receipts)
		if receipts != nil {
			err = errors.Join(err, receipts.Close())
		}
		if err != nil || ctx.Err() != nil {
			return fail(1, "benchmark I/O or policy check failed")
		}
		return 0
	}
}

func (e *Engine) runBench(ctx context.Context, common string, user []byte, stage string, plan *analytics.BenchPlan, id analytics.BenchIdentity, stdout, receipts io.Writer) (err error) {
	root, err := benchRoot(common)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(root)) }()
	program, err := os.Executable()
	if err != nil {
		return err
	}
	tokenEnv, _ := e.Config.Text("vcs.token_env")
	baseEnv := benchEnv(e.Env, tokenEnv)
	return plan.Run(id, stdout, receipts, func(c analytics.BenchConfiguration, task analytics.BenchTask, data []byte) (run analytics.BenchRun, err error) {
		if err := e.checkRoute(ctx); err != nil {
			return run, err
		}
		private, err := os.MkdirTemp(root, ".bench+config-")
		if err != nil {
			return run, err
		}
		defer func() { err = errors.Join(err, os.RemoveAll(private)) }()
		parent := filepath.Join(root, benchComponent(c.Name))
		dir := filepath.Join(parent, benchComponent(task.ID))
		if err := os.Mkdir(parent, 0o700); err != nil {
			return analytics.BenchRun{NoWorktree: true}, nil
		}
		defer func() { err = errors.Join(err, os.RemoveAll(parent)) }()
		if err := benchCheckout(ctx, baseEnv, common, private, dir, task.Base); err != nil {
			return analytics.BenchRun{NoWorktree: true}, ctx.Err()
		}
		local, err := benchStage(ctx, baseEnv, private, dir, program, c.Profile, user)
		if err != nil {
			return analytics.BenchRun{NotStarted: true}, ctx.Err()
		}
		r, err := local.stageRunner()
		if err != nil {
			return analytics.BenchRun{NotStarted: true}, nil
		}
		scripts, err := local.scriptsDir()
		if err != nil {
			return run, err
		}
		renderer, err := prompt.New(prompt.Options{Files: talos.Assets(), Config: local.Config.Get, Client: e.Gate, Checkout: dir, ScriptsDir: scripts})
		if err != nil {
			return run, err
		}
		// Both roles use the pinned tree, never the checkout or a fetched PR.
		profile, _, err := local.stageProfile(ctx, renderer, dir, stage, false)
		if err != nil {
			return analytics.BenchRun{NotStarted: true}, ctx.Err()
		}
		sources := local.Config.Sources()
		guard := []string{sources.Project, filepath.Join(dir, "talos.pipeline.json")}
		if sources.Global != "" {
			guard = append(guard, sources.Global)
		}
		ask := runner.Request{
			Dir: dir, Env: local.Env, Role: stage, Task: string(data), NativeProgram: program,
			ProfileText: []byte(nativeCommands(program, scripts, "").Replace(string(profile))),
			GuardFiles:  guard, CheckPolicy: e.checkRoute,
		}
		ask.PinGuard()
		if err := e.checkRoute(ctx); err != nil {
			return run, err
		}
		start := time.Now()
		result, stageErr := r.Run(ctx, ask)
		if err := e.checkRoute(ctx); err != nil {
			return run, err
		}
		run = benchResult(result, stageErr)
		if !run.NotStarted {
			if run.StageExit == 0 && task.Verify != nil {
				local.benchVerify(ctx, *task.Verify, receipts != nil, &run)
				if err := e.checkRoute(ctx); err != nil {
					return run, err
				}
				if ask.ChangedFile() != "" {
					run.VerifyExit = nil
				}
			}
			elapsed := time.Since(start)
			run.Elapsed = &elapsed
		}
		return run, nil
	})
}

// Rebuild only the driver's structured usage records. Neither the model's
// reply nor arbitrary tool stderr can supply a talos:usage marker.
func benchResult(result runner.Result, err error) analytics.BenchRun {
	run := analytics.BenchRun{NotStarted: true, StageExit: result.ExitCode}
	figure := func(n *int64) string {
		if n == nil {
			return "null"
		}
		return strconv.FormatInt(*n, 10)
	}
	for _, attempt := range result.Attempts {
		if attempt.Launched {
			run.NotStarted = false
		}
		if attempt.GroupAlive || attempt.Canceled || attempt.TimedOut {
			run.StageExit = 1
		}
		u := attempt.Usage
		run.Stderr = fmt.Appendf(run.Stderr, "talos:usage tokens=%s input=%s output=%s cache_write=%s cache_read=%s\n",
			figure(u.Tokens), figure(u.InputTokens), figure(u.OutputTokens), figure(u.CacheWriteTokens), figure(u.CacheReadTokens))
	}
	if err != nil || result.Mutated != "" || result.Canceled || result.Wrote != "" {
		run.StageExit = 1
	}
	return run
}

func benchCPU() (time.Duration, error) {
	var usage syscall.Rusage
	err := syscall.Getrusage(syscall.RUSAGE_CHILDREN, &usage)
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano()), err
}

func (e *Engine) benchVerify(ctx context.Context, command string, measure bool, run *analytics.BenchRun) {
	var before time.Duration
	var cpuErr error
	if measure {
		before, cpuErr = benchCPU()
	}
	out, err := runner.Supervise(ctx, runner.Command{Dir: e.Dir, Env: e.Env, Argv: []string{"bash", "-c", command}}, runner.Limits{Timeout: e.VerifyTimeout()})
	if !out.Started {
		return
	}
	if measure {
		run.TestElapsed = &out.Elapsed
		if after, err := benchCPU(); cpuErr == nil && err == nil && after >= before {
			cpu := after - before
			run.TestCPU = &cpu
		}
	}
	if out.GroupAlive {
		_ = syscall.Kill(-out.Group, syscall.SIGKILL)
	}
	if err == nil && !out.GroupAlive && !out.TimedOut && !out.Canceled {
		run.VerifyExit = &out.ExitCode
	}
}

// Do not promote an untrusted global file to trusted by copying its contents
// into a new, privately owned file. Never link the operator's home or .env.
func (e *Engine) benchUser() ([]byte, error) {
	path := e.Config.Sources().Global
	if path == "" {
		return nil, nil
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(e.Dir, path)
	}
	file, _, err := openReportFile(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0o022 != 0 {
		return nil, os.ErrPermission
	}
	var user map[string]json.RawMessage
	data, err := io.ReadAll(file)
	if err != nil || json.Unmarshal(data, &user) != nil || user == nil {
		return nil, errors.New("invalid user configuration")
	}
	for _, key := range []string{"projects", "hooks", "events", "observers"} {
		delete(user, key)
	}
	return json.Marshal(user)
}

func benchStage(ctx context.Context, env []string, private, dir, program, profile string, user []byte) (*Engine, error) {
	home := filepath.Join(private, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		return nil, err
	}
	const name = "talos.pipeline.json"
	if user != nil {
		if err := os.WriteFile(filepath.Join(home, name), user, 0o600); err != nil {
			return nil, err
		}
	}
	project := make(map[string]json.RawMessage)
	data, err := readReportFile(filepath.Join(dir, name))
	if err == nil {
		if json.Unmarshal(data, &project) != nil || project == nil {
			return nil, errors.New("invalid project configuration")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	delete(project, "projects")
	project["hooks"] = json.RawMessage(`{"pre_dispatch":"","post_stage":""}`)
	project["observers"] = json.RawMessage(`[]`)
	project["events"], err = json.Marshal(map[string]any{"enabled": false, "path": filepath.Join(private, "events.jsonl")})
	if err != nil {
		return nil, err
	}
	data, err = json.Marshal(project)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(private, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return nil, err
	}
	env = append(env, "PIPELINE_CONFIG="+path, "TALOS_HOME="+home, "TALOS_BIN="+program, "PWD="+dir, "TMPDIR="+private)
	if profile != "" {
		env = append(env, "TALOS_PROFILE="+profile)
	}
	cfg, err := config.Load(ctx, dir, env)
	if err != nil {
		return nil, err
	}
	if _, err := cfg.StagePolicy(); err != nil {
		return nil, err
	}
	return &Engine{Dir: dir, Env: env, Config: cfg}, nil
}

func (e *Engine) benchIdentity(ctx context.Context) (analytics.BenchIdentity, error) {
	id := analytics.BenchIdentity{EnvID: envValue(e.Env, "TALOS_VERIFY_ENV_ID")}
	if strings.TrimSpace(id.EnvID) == "" {
		return id, errors.New("--measurements requires TALOS_VERIFY_ENV_ID")
	}
	id.Repo = e.benchOrigin(ctx)
	if id.Repo == "" {
		return id, errors.New("--measurements requires one unambiguous origin repo slug")
	}
	var uname bytes.Buffer
	out, err := runner.Bounded(ctx, 5*time.Second, runner.Command{Argv: []string{"uname", "-srm"}, Dir: e.Dir, Env: e.Env, Stdout: &uname})
	fields := strings.Fields(uname.String())
	if err != nil || out.ExitCode != 0 || out.TimedOut || len(fields) != 3 {
		return id, errors.New("verification environment unknown")
	}
	id.System, id.Release, id.Machine = fields[0], fields[1], fields[2]
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return id, errors.New("cannot identify benchmark run")
	}
	id.RunID = fmt.Sprintf("%x", nonce)
	return id, nil
}

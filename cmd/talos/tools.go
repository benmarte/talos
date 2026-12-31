package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/analytics"
	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/review"
)

// The three commands that v0.29.0 has as scripts of their own and not as verbs
// of talos.sh, so its help text does not name them.
const toolsUsage = `
Measuring and commit status:
  talos gates PR [--head SHA]
    one line and an exit status for a commit status: talos-gates: ok (0), or
    talos-gates: fail REASONS (1). It reads only and posts nothing.
  talos eval candidates | list
  talos eval add --pr N --issue I --role reviewer|security|qa (--bug PATH:LINE | --clean) --confirmed-by NAME
  talos eval run [--role R] [--max-cases N] [--tolerance N] | compare [--role R] [A B]
  talos throughput report --log LOG --since TS --until TS [--as-of TS]
  talos throughput compare --log PILOT --since TS --until TS --baseline-since TS --baseline-until TS [...]
  talos throughput record ci_timing | trial_backlog --issue N TIMES...
`

func runTools(ctx context.Context, args []string, stdout, stderr io.Writer) (int, bool) {
	switch args[0] {
	case "gates":
		return runGates(ctx, args[1:], stdout, stderr), true
	case "eval":
		return runEval(ctx, args[1:], stdout, stderr), true
	case "throughput":
		if len(args) > 1 && args[1] == "record" {
			return runTrialRecord(ctx, args[2:], stdout, stderr), true
		}
		return engine.ThroughputReport(args[1:], stdout, stderr), true
	}
	return 0, false
}

const gatesUsage = "usage: talos gates <pr> [--head <40-hex sha>]"

var (
	gatesNumber = regexp.MustCompile(`^(?:0|[1-9][0-9]*)$`)
	gatesHead   = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// runGates answers for the `talos-gates` commit status. Whatever cannot be read
// is a failure, never a pass, and the one line on stdout is always printed.
func runGates(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprintln(stdout, gatesUsage)
		return 0
	}
	answer, err := gatesAnswer(ctx, args, stderr)
	for _, line := range answer.Notes {
		fmt.Fprintln(stderr, line)
	}
	if err != nil {
		// The failed read first, then what could not be judged without it.
		var refusal *review.ExitError
		told := []string{"pipeline-gates: " + strings.TrimPrefix(err.Error(), "pipeline-gates: ")}
		for cause := err; errors.As(cause, &refusal) && refusal.Err != nil; told = append(told, cause.Error()) {
			cause = refusal.Err
		}
		for _, line := range slices.Backward(told) {
			fmt.Fprintln(stderr, line)
		}
		answer = review.GatesAnswer{Reasons: []string{"unreadable"}}
	}
	if _, err := fmt.Fprintln(stdout, answer.Line()); err != nil || !answer.OK {
		return 1
	}
	return 0
}

func gatesAnswer(ctx context.Context, args []string, stderr io.Writer) (answer review.GatesAnswer, err error) {
	misuse := errors.New(gatesUsage)
	if len(args) != 1 && len(args) != 3 || !gatesNumber.MatchString(args[0]) {
		return answer, misuse
	}
	pr, err := strconv.Atoi(args[0])
	if err != nil {
		return answer, misuse
	}
	head := ""
	if len(args) == 3 {
		if head = args[2]; args[1] != "--head" || !gatesHead.MatchString(head) {
			return answer, misuse
		}
	}
	// It starts no stage: a CI machine has none of the agent programs.
	env := pipelineEnvironment(true)
	cfg, code := loadConfig(ctx, env, stderr, true)
	if code != 0 {
		return answer, errors.New("the configuration is unreadable")
	}
	e, err := engine.Open(ctx, ".", env, cfg, func(line string) { fmt.Fprintln(stderr, line) })
	if err != nil {
		return answer, err
	}
	return e.Gate.Gates(ctx, pr, head)
}

func runEval(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	set := analytics.EvalSet{Now: time.Now, ReadOnly: !operatorContext()}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		return set.Run(args, stdout, stderr)
	}
	var err error
	if set.Cases, set.Runs, err = engine.EvalFolders("."); err != nil {
		fmt.Fprintln(stderr, "pipeline-eval: could not resolve the Talos state directory (not a git repo?)")
		return 1
	}
	env := lanes.GitEnv(pipelineEnvironment(true))
	local := func() *engine.Engine {
		cfg, code := loadConfig(ctx, env, stderr, true)
		if code != 0 {
			return nil
		}
		return &engine.Engine{Dir: ".", Env: env, Config: cfg}
	}
	set.Log = func() (analytics.Log, error) {
		if e := local(); e != nil {
			return e.EvalLog()
		}
		return analytics.Log{}, errors.New("the configuration is unreadable")
	}
	set.Repo = func() string {
		if e := local(); e != nil {
			return e.EvalRepo(ctx)
		}
		return ""
	}
	set.Open = engine.EvalRunFile
	set.Interrupted = func() bool { return ctx.Err() != nil }
	// The provider and the stage runner are the two commands `talos vcs` and
	// `talos agents`, with all that those check and refuse. What they say on
	// stderr is theirs: a case only counts their answer.
	call := func(run func(out io.Writer) int) ([]byte, error) {
		var out bytes.Buffer
		if code := run(&out); code != 0 {
			return nil, fmt.Errorf("exit status %d", code)
		}
		return out.Bytes(), nil
	}
	set.VCS = func(args ...string) ([]byte, error) {
		return call(func(out io.Writer) int { return runVCS(ctx, args, os.Stdin, out, io.Discard) })
	}
	set.Stage = func(role, prompt string) (string, error) {
		answer, err := call(func(out io.Writer) int {
			return agentsCLI(ctx, []string{role, "-"}, strings.NewReader(prompt), out, io.Discard)
		})
		return string(answer), err
	}
	set.Resolve = func(role string) (string, error) {
		line, err := call(func(out io.Writer) int {
			return agentsCLI(ctx, []string{"--resolve", role}, strings.NewReader(""), out, io.Discard)
		})
		return string(line), err
	}
	return set.Run(args, stdout, stderr)
}

// runTrialRecord writes one of the two records that the throughput reports read
// and nothing else in Talos writes. Only the operator may: a stage could make its
// own work look faster.
func runTrialRecord(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	rec, path, help, err := analytics.TrialRecord(args, time.Now())
	if help {
		fmt.Fprint(stdout, analytics.ThroughputUsage)
		return 0
	}
	if err != nil {
		fmt.Fprint(stderr, analytics.ThroughputUsage)
		fmt.Fprintln(stderr, "talos-throughput: error:", err)
		return 2
	}
	if !operatorContext() {
		return pipelineStop(stdout, "result-readonly", 1)
	}
	env := lanes.GitEnv(pipelineEnvironment(true))
	cfg, code := loadConfig(ctx, env, stderr, true)
	if code != 0 {
		return code
	}
	if repo, _ := cfg.Text("repo"); repo != "" {
		rec["repo"] = repo
	} else if repo, _ := cfg.Text("vcs.repo"); repo != "" {
		rec["repo"] = repo
	}
	if path != "" {
		path, err = filepath.Abs(path)
	} else {
		if enabled, _ := cfg.Text("events.enabled"); enabled != "true" {
			fmt.Fprintln(stderr, "talos-throughput: events.enabled is off; nothing recorded")
			return 1
		}
		configured, _ := cfg.Text("events.path")
		path, err = checkoutLog(ctx, ".", env, configured)
	}
	if err == nil {
		err = events.Append(ctx, path, events.Event(rec))
	}
	if ctx.Err() != nil {
		return 130
	}
	if err != nil {
		fmt.Fprintln(stderr, "talos-throughput:", err)
		return 1
	}
	if _, err := fmt.Fprintf(stdout, "recorded=%s issue=%d ts=%s\n", rec["event"], rec["issue"], rec["ts"]); err != nil {
		return 1
	}
	return 0
}

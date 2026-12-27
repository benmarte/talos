package main

import (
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

	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/runner"
)

var agentRole = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

const agentUsage = `usage: talos agents ROLE TASK|-
       talos agents --resolve|--resolve-profile|--resolve-skills|--check-effort|--availability ROLE
       talos agents --resolve-all | --resolve-roles ROLE... | --base-profile ROLE BRANCH
       talos agents --classify RUNNER STATUS FILE|- | --mark-down RUNNER REASON | --down-rows [--profiles]`

func validAgentArgs(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "--resolve", "--resolve-profile", "--resolve-skills", "--check-effort", "--availability":
		return len(args) == 2 && agentRole.MatchString(args[1])
	case "--resolve-all":
		return len(args) == 1
	case "--resolve-roles", "--run-models":
		return len(args) > 1 && !slices.ContainsFunc(args[1:], func(s string) bool { return !agentRole.MatchString(s) })
	case "--base-profile":
		return len(args) == 3 && agentRole.MatchString(args[1]) && args[2] != "" && !strings.HasPrefix(args[2], "-") && !strings.ContainsAny(args[2], ":*?[]\\ \t\r\n")
	case "--classify":
		return len(args) == 4 && runner.ID(args[1]).Valid() && args[3] != ""
	case "--mark-down":
		return len(args) == 3 && runner.ID(args[1]).Valid() && args[2] != ""
	case "--down-rows":
		return len(args) == 1 || len(args) == 2 && args[1] == "--profiles"
	default:
		return len(args) == 2 && agentRole.MatchString(args[0]) && args[1] != ""
	}
}

func agentNumber(key string) (int, error) {
	s := os.Getenv(key)
	if s == "" {
		return 0, nil
	}
	n, err := strconv.ParseUint(s, 10, strconv.IntSize-1)
	return int(n), err
}

func agentsCLI(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if !validAgentArgs(args) {
		fmt.Fprintln(stderr, agentUsage)
		return 2
	}
	verb := args[0]
	if verb == "--classify" {
		return agentClassify(args, stdin, stdout, stderr)
	}
	if verb == "--down-rows" {
		return agentMarks(args, 0, stdout, stderr)
	}
	dispatch := !strings.HasPrefix(verb, "--")
	if dispatch || verb == "--mark-down" || verb == "--base-profile" {
		// No nested dispatch from a stage: it would inherit the authority of
		// its parent while getting a different role's permission rules.
		for _, key := range []string{"TALOS_RESULT_READONLY", "TALOS_RUN_STAGE", "TALOS_DISPATCH_ID", "TALOS_RESULT_CONTEXT", "TALOS_WRITE_LOG", "TALOS_PARALLEL_CHILD"} {
			if os.Getenv(key) != "" {
				fmt.Fprintln(stderr, "agents: stage operation refused:", key)
				return runner.ExitIneligible
			}
		}
	}
	if ctx.Err() != nil {
		return 130
	}
	dir, err := os.Getwd()
	if err != nil {
		return agentError(stderr, err)
	}
	files := agentFilesFor(dir)
	switch verb {
	case "--resolve-profile", "--resolve-skills", "--base-profile":
		return files.print(ctx, args, stdout, stderr)
	}
	var req prompt.Request
	if dispatch || verb == "--availability" {
		req.Role = verb
		if !dispatch {
			req.Role = args[1]
		}
		for _, field := range []struct {
			key string
			dst *int
		}{{"TALOS_ISSUE", &req.Issue}, {"TALOS_PR", &req.PR}} {
			if *field.dst, err = agentNumber(field.key); err != nil {
				fmt.Fprintln(stderr, "agents:", field.key, "must be a plain integer")
				return 2
			}
		}
		req.Shape = prompt.Shape(os.Getenv("TALOS_SHAPE"))
	}
	env := pipelineEnvironment(false)
	cfg, code := loadConfig(ctx, env, stderr, true)
	if code != 0 {
		return code
	}
	if verb == "--mark-down" {
		seconds, _ := cfg.Get("agents.provider_down_s")
		n, _ := seconds.(int64)
		return agentMarks(args, int(n), stdout, stderr)
	}
	if verb == "--availability" {
		e := engine.Engine{Config: cfg, Dir: dir, Env: env}
		line, err := e.AgentAvailability(ctx, req)
		if err != nil {
			return agentError(stderr, err)
		}
		return agentLine(stdout, line)
	}
	if !dispatch {
		return files.resolve(ctx, cfg, env, args, stdout, stderr)
	}
	profile, err := files.read(req.Role, os.Getenv("TALOS_ROLE_PROFILE"))
	if err != nil {
		fmt.Fprintln(stderr, "agents: cannot read role profile for", req.Role)
		return 1
	}
	task := args[1]
	if task == "-" {
		var b strings.Builder
		if _, err := io.Copy(&b, stdin); err != nil {
			fmt.Fprintln(stderr, "agents: cannot read task on stdin")
			return 1
		}
		task = b.String()
	}
	if task == "" || strings.IndexByte(task, 0) >= 0 {
		fmt.Fprintln(stderr, "agents: a nonempty text task is required")
		return 2
	}
	e, err := engine.Open(ctx, dir, env, cfg, func(line string) { fmt.Fprintln(stderr, line) })
	if err != nil {
		fmt.Fprintln(stderr, "agents: project unavailable")
		return 1
	}
	result, err := e.RunAgent(ctx, req, profile, task, stdout, stderr)
	if ctx.Err() != nil {
		return 130
	}
	if result.ExitCode != 0 {
		return result.ExitCode
	}
	if err != nil {
		var stop *prompt.Stop
		if errors.As(err, &stop) {
			fmt.Fprintln(stderr, "agents:", stop.Reason)
			if stop.Reason == "runner-command-invalid" && stop.Err != nil {
				fmt.Fprintln(stderr, "agents:", stop.Err)
			}
			return stop.Code
		}
		return agentError(stderr, err)
	}
	return 0
}

func agentLine(out io.Writer, line string) int {
	if _, err := fmt.Fprintln(out, line); err != nil {
		return 1
	}
	return 0
}

func agentClassify(args []string, input io.Reader, out, stderr io.Writer) int {
	status, err := strconv.ParseUint(args[2], 10, strconv.IntSize-1)
	if err != nil {
		fmt.Fprintln(stderr, "agents: --classify: status must be an integer")
		return 2
	}
	if args[3] != "-" {
		f, err := os.Open(args[3])
		if err != nil {
			fmt.Fprintln(stderr, "agents: --classify: cannot open file")
			return 2
		}
		defer f.Close()
		input = f
	}
	class, err := runner.ClassifyReader(runner.ID(args[1]), int(status), input)
	if err != nil {
		fmt.Fprintln(stderr, "agents: --classify: cannot read transcript")
		return 2
	}
	return agentLine(out, string(class))
}

func agentMarks(args []string, seconds int, out, stderr io.Writer) int {
	common, err := events.CommonDir(".")
	if errors.Is(err, events.ErrNoRepository) && args[0] == "--down-rows" {
		return 0
	}
	if err == nil {
		state := filepath.Join(filepath.Dir(common), ".talos")
		marks := runner.DownMarks{Path: filepath.Join(state, "providers.json")}
		if info, statErr := os.Lstat(state); statErr == nil && !info.IsDir() {
			err = os.ErrInvalid
		} else if info, statErr := os.Lstat(marks.Path); statErr == nil && !info.Mode().IsRegular() {
			err = os.ErrInvalid
		} else if args[0] == "--down-rows" {
			err = marks.DownRows(out, len(args) == 2)
		} else if seconds > 0 {
			err = marks.Mark(args[1], args[2], seconds)
		} else {
			err = os.ErrInvalid
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, "agents: provider marks unavailable")
		return 3
	}
	return 0
}

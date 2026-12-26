package main

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/runner"
)

var agentModel = regexp.MustCompile(`^[a-zA-Z0-9._:/@+-]*$`)

// The adapter executes the resolved command itself. No consumer needs its
// arguments, credentials or environment assignments to select the runner.
func agentCommand(cmd string) string {
	if cmd != "" {
		return "<masked>"
	}
	return ""
}

func agentColumn(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
	return strings.ReplaceAll(strings.ReplaceAll(s, "%", "%25"), " ", "%20")
}

func agentModelField(s string, table bool) string {
	if strings.HasPrefix(strings.TrimSpace(s), "env:") || strings.Contains(s, "://") || !table && !agentModel.MatchString(s) {
		return "<masked>"
	}
	if table {
		return agentColumn(s)
	}
	return s
}

func fallbackNames(resolved runner.Config, role string, primary runner.Connection) string {
	chain, _ := resolved.Fallbacks(role, primary)
	var names strings.Builder
	for _, entry := range chain {
		if names.Len() != 0 {
			names.WriteByte(',')
		}
		names.WriteString(entry.Entry)
	}
	return names.String()
}

func (f agentFiles) notice(role string, primary runner.Connection) string {
	if primary.Runner != runner.Claude || primary.Effort == "" {
		return ""
	}
	data, err := f.read(role, "")
	if err != nil {
		return engine.EffortNotice(role, primary.Effort, nil)
	}
	return engine.EffortNotice(role, primary.Effort, bytes.NewReader(data))
}

func (f agentFiles) resolve(ctx context.Context, cfg *config.Config, env, args []string, out, stderr io.Writer) int {
	resolved, err := runner.ResolveConfig(cfg)
	if err != nil {
		return agentError(stderr, err)
	}
	switch args[0] {
	case "--resolve-all":
		return f.table(cfg, resolved, out, stderr)
	case "--check-effort":
		primary, err := resolved.Primary(args[1], false)
		if err != nil {
			return agentError(stderr, err)
		}
		if line := f.notice(args[1], primary); line != "" {
			return agentLine(out, line)
		}
		return 0
	case "--run-models":
		if os.Getenv("TALOS_RUN_POLICY") == "" {
			fmt.Fprintln(stderr, "agents: run policy required")
			return config.ExitUnreadable
		}
	}
	e := engine.Engine{Config: cfg, Env: env, Dir: f.dir}
	models := e.AgentModels(ctx, resolved, args[0] == "--run-models")
	for _, role := range args[1:] {
		primary, err := resolved.Primary(role, false)
		if err == nil && args[0] == "--run-models" {
			chain, _ := resolved.Fallbacks(role, primary)
			for _, entry := range append([]runner.Connection{primary}, chain...) {
				owner, id, err := models(role, entry)
				if err != nil {
					return agentError(stderr, err)
				}
				if id != "" && agentLine(out, owner+" "+id) != 0 {
					return 1
				}
			}
			continue
		}
		var line, check, notice string
		status := 0
		if err == nil {
			model := agentModelField(primary.Model, false)
			_, id, probeErr := models(role, primary)
			if probeErr != nil {
				// As in the adapter protocol, auto without an ID is an
				// unresolved preview, never a model pin for dispatch.
				model = "auto"
				fmt.Fprintf(stderr, "pipeline-agent: [warn] reason=model-resolve-failed role=%s\n", role)
			} else if id != "" {
				model = "auto(" + id + ")"
			}
			line = fmt.Sprintf("runner=%s runner_cmd=%s model=%s effort=%s", primary.Runner, agentCommand(primary.Command), model, primary.Effort)
			if fb := fallbackNames(resolved, role, primary); fb != "" {
				line += " fallback=" + agentColumn(fb)
			}
			if borrowed := resolved.Agents.Roles[role].Profile; borrowed != "" {
				line += " profile=" + agentColumn(borrowed) + " origin=role-profile"
			}
			if args[0] == "--resolve" {
				return agentLine(out, line)
			}
			check, notice = "0", f.notice(role, primary)
		} else {
			status = agentError(stderr, err)
			if args[0] != "--resolve-roles" {
				return status
			}
		}
		if _, err := fmt.Fprintf(out, "%s\x00%d\x00%s\x00%s\x00%s\x00", role, status, line, check, notice); err != nil {
			return 1
		}
	}
	return 0
}

func agentOrigin(cfg *config.Config, role, key string, own bool) string {
	path := "agents." + key
	if own {
		path = "agents.roles." + role + "." + key
	}
	switch cfg.Origin(path) {
	case "repo":
		return "project"
	case "global":
		return "global"
	}
	return ""
}

func (f agentFiles) table(cfg *config.Config, resolved runner.Config, out, stderr io.Writer) int {
	if p := cfg.Profile(); p.Aware {
		if _, err := fmt.Fprintf(out, "profile=%s profile_origin=%s harness=%s\n", agentColumn(cmp.Or(p.Active, "none")), cmp.Or(p.Origin, "none"), agentColumn(p.Harness)); err != nil {
			return 1
		}
		for _, skip := range p.Skipped {
			fmt.Fprintf(stderr, "pipeline-agent: [warn] profile '%s' skipped: %s\n", agentColumn(skip.Name), agentColumn(skip.Reason))
		}
	}
	subagents, _ := cfg.Text("agents.subagents")
	for _, role := range prompt.Roles() {
		primary, err := resolved.Primary(role, false)
		if err != nil {
			return agentError(stderr, err)
		}
		own, base := resolved.Agents.Roles[role], resolved.Agents
		origin := "session default"
		if own.Model != "" || base.Model != "" {
			origin = agentOrigin(cfg, role, "model", own.Model != "")
		}
		restamp := cmp.Or(own.RestampModel, base.RestampModel, base.Model)
		var row strings.Builder
		fmt.Fprintf(&row, "role=%s model=%s restamp_model=%s origin=%s", role, agentModelField(primary.Model, true), agentModelField(restamp, true), origin)
		if layer := agentOrigin(cfg, role, "runner", own.Runner != ""); own.Runner != "" || layer != "" {
			fmt.Fprintf(&row, " runner=%s runner_origin=%s", agentColumn(string(cmp.Or(own.Runner, base.Runner))), layer)
		}
		cmd := cmp.Or(own.RunnerCmd, base.RunnerCmd)
		if cmd != "" {
			fmt.Fprintf(&row, " runner_cmd_origin=%s", agentOrigin(cfg, role, "runner_cmd", own.RunnerCmd != ""))
		}
		if fb := fallbackNames(resolved, role, primary); fb != "" {
			fmt.Fprintf(&row, " fallback=%s fallback_origin=%s", agentColumn(fb), agentOrigin(cfg, role, "fallback", len(own.Fallback) != 0))
		}
		if cmd != "" {
			fmt.Fprintf(&row, "\trunner_cmd=%s", agentCommand(cmd))
		}
		if agentLine(out, row.String()) != 0 {
			return 1
		}
		f.warnProfiles(role, primary.Runner == runner.Claude && subagents != "false", stderr)
	}
	return 0
}

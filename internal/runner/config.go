package runner

import (
	"maps"
	"slices"
	"strings"

	"github.com/benmarte/talos/internal/config"
)

// ResolveConfig builds the active connection and the independent views used by
// borrowed roles and failover. Selection, availability and validation come from
// the same config load; no runner is probed or invoked here.
func ResolveConfig(c *config.Config) (Config, error) {
	if layers := c.LoadErrors(); len(layers) != 0 {
		return Config{}, refusal(config.ExitUnreadable, "config-unreadable", "layers=%s", strings.Join(layers, ","))
	}
	selection := c.Profile()
	active, err := readAgents(c)
	if err != nil {
		return Config{}, err
	}
	out := Config{Agents: active, Profile: selection.Active}
	if len(selection.Names) != 0 {
		out.Profiles = make(map[string]Agents, len(selection.Names))
	}
	for _, name := range selection.Names {
		view, reason := c.ProfileView(name)
		agents := active
		if name != selection.Active {
			agents, err = readAgents(view)
			if err != nil {
				return Config{}, err
			}
		}
		agents.Unusable = reason
		out.Profiles[name] = agents
	}
	for _, view := range append(slices.Collect(maps.Values(out.Profiles)), active) {
		commands := []string{view.RunnerCmd}
		for _, role := range view.Roles {
			commands = append(commands, role.RunnerCmd)
		}
		for _, text := range commands {
			if c.OperatorCommand(text) && !slices.Contains(out.Operator, text) {
				out.Operator = append(out.Operator, text)
			}
		}
	}
	return out, nil
}

// The base and each role share these keys. Use Get for validated numbers and
// the inferred restamp chains, not the raw entries in the roles mapping.
type agentKeys struct {
	c      *config.Config
	prefix string
}

func (k agentKeys) text(key string) string {
	v, _ := k.c.Get(k.prefix + key)
	s, _ := v.(string)
	return s
}

func (k agentKeys) number(key string) int {
	v, _ := k.c.Get(k.prefix + key)
	n, _ := v.(int64)
	return int(n)
}

func (k agentKeys) role() (Role, error) {
	tools, err := k.list("claude_allowed_tools")
	if err != nil {
		return Role{}, err
	}
	fallback, err := k.list("fallback")
	if err != nil {
		return Role{}, err
	}
	r := Role{
		Runner:               ID(k.text("runner")),
		RunnerCmd:            k.text("runner_cmd"),
		Model:                k.text("model"),
		Effort:               k.text("effort"),
		RestampModel:         k.text("restamp_model"),
		RestampEffort:        k.text("restamp_effort"),
		ContextWindow:        k.number("context_window"),
		Fallback:             fallback,
		ClaudeAllowedTools:   tools,
		ClaudePermissionMode: k.text("claude_permission_mode"),
	}
	if v, ok := k.c.Get(k.prefix + "stage_timeout_s"); ok {
		seconds := int(v.(int64))
		r.StageTimeoutS = &seconds
	}
	return r, nil
}

// A scalar uses the legacy one-argument-per-line form. A JSON array already
// has argument boundaries: never split an element or interpret shell syntax.
func (k agentKeys) list(key string) ([]string, error) {
	path := k.prefix + key
	v, ok := k.c.Get(path)
	if !ok {
		return nil, nil
	}
	switch value := v.(type) {
	case string:
		if !strings.ContainsRune(value, 0) {
			return lines(value), nil
		}
	case []any:
		items := make([]string, 0, len(value))
		for _, item := range value {
			s, ok := item.(string)
			if !ok || strings.ContainsRune(s, 0) {
				return nil, refusal(ExitIneligible, "invalid-agent-list", "key=%s", path)
			}
			if s != "" {
				items = append(items, s)
			}
		}
		return items, nil
	}
	return nil, refusal(ExitIneligible, "invalid-agent-list", "key=%s", path)
}

func readAgents(c *config.Config) (Agents, error) {
	keys := agentKeys{c, "agents."}
	base, err := keys.role()
	if err != nil {
		return Agents{}, err
	}
	args, err := keys.list("runner_args")
	if err != nil {
		return Agents{}, err
	}
	usage, _ := c.Text("agents.capture_usage")
	capture := usage != "false"
	credits, _ := c.Text("agents.claude_api_credits")
	a := Agents{
		Runner:               base.Runner,
		RunnerCmd:            base.RunnerCmd,
		RunnerArgs:           args,
		Model:                base.Model,
		ModelFrom:            keys.text("model_from"),
		ModelMatch:           keys.text("model_match"),
		Effort:               base.Effort,
		RestampModel:         base.RestampModel,
		RestampEffort:        base.RestampEffort,
		ContextWindow:        base.ContextWindow,
		StageTimeoutS:        base.StageTimeoutS,
		Fallback:             base.Fallback,
		ProviderDownS:        keys.number("provider_down_s"),
		CaptureUsage:         &capture,
		ClaudeAPICredits:     credits == "true",
		ClaudeAllowedTools:   base.ClaudeAllowedTools,
		ClaudePermissionMode: base.ClaudePermissionMode,
	}
	entries, _ := c.Get("agents.roles")
	roles, _ := entries.(map[string]any)
	if len(roles) != 0 {
		a.Roles = make(map[string]Role, len(roles))
	}
	for name := range roles {
		if !roleName.MatchString(name) {
			continue
		}
		keys := agentKeys{c, "agents.roles." + name + "."}
		role, err := keys.role()
		if err != nil {
			return Agents{}, err
		}
		role.Profile = strings.TrimSpace(keys.text("profile"))
		a.Roles[name] = role
	}
	return a, nil
}

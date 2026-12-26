package provider

import (
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/filevcs"
)

// These names are a private channel from the resolver to an adapter, not
// configuration overrides. Strip them even from the token command's input.
func reserved(entry string) bool {
	key, _, _ := strings.Cut(entry, "=")
	return strings.HasPrefix(key, "TALOS_CFG_") || key == filevcs.EnvRequiredChecks ||
		key == filevcs.EnvTemplatesDir || key == "TALOS_BOARD_TOKEN" || key == "TALOS_DESIGN_SYNC"
}

// Use exact nested paths with Get. Neither the raw snapshot nor a flattened
// dump is suitable: unknown keys (including literal dots and underscores) can
// alias a policy name, and commands and secret settings must stay private.
func (c *Client) settings(cfg *config.Config) bool {
	env := make([]string, 0, len(c.env)+24)
	for _, entry := range c.env {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "PIPELINE_REPO", "PIPELINE_BASE_BRANCH", "PIPELINE_PROJECT_NUMBER", "PIPELINE_BOARD_OWNER", "MAX_FIX_ATTEMPTS":
			continue // already resolved, including validation of numeric overrides
		case "GITHUB_TOKEN", "GH_TOKEN", "GITLAB_TOKEN", "GITLAB_ACCESS_TOKEN", "OAUTH_TOKEN", "AZURE_DEVOPS_EXT_PAT", c.tokenEnv:
			continue // selected separately; never an adapter child environment
		}
		env = append(env, entry)
	}
	checks, ok := stringList(cfg, "merge.required_checks")
	if !ok && c.plan.Compatible {
		return false
	}
	c.checks = checks
	if c.plan.Host == "file" {
		dir, _ := cfg.Get("comments.templates_dir")
		path, ok := dir.(string)
		if !ok || strings.ContainsRune(path, 0) {
			return false
		}
		c.opts.Env = append(env, filevcs.EnvRequiredChecks+"="+strings.Join(checks, "\n"), filevcs.EnvTemplatesDir+"="+path)
		return true
	}

	put := func(key, value string) {
		name := strings.ToUpper(strings.ReplaceAll(key, ".", "_"))
		env = append(env, "TALOS_CFG_"+name+"="+value)
	}
	put("merge.required_checks", strings.Join(checks, "\n"))
	for _, key := range []string{"merge.forbidden_files", "merge.forbidden_files_allow", "markers.trusted_authors", "design.approvers"} {
		items, ok := stringList(cfg, key)
		if !ok {
			return false
		}
		if items != nil {
			put(key, strings.Join(items, "\n"))
		}
	}
	for _, key := range []string{
		"comments.header", "comments.templates_dir", "identity.name", "issues.assignee", "merge.method", "design.approval",
		"board.owner", "board.iteration_field", "board.azure_board", "board.azure_team", "board.azure_columns.done",
		"board.azure_states.done", "vcs.azure.area_path", "vcs.azure.work_item_type",
	} {
		// An absent state asks Azure to discover the board column first.
		if key == "board.azure_states.done" {
			if set, _ := cfg.Has(key); !set {
				continue
			}
		}
		value, set := cfg.Get(key)
		if !set {
			continue
		}
		s, ok := value.(string)
		if !ok || strings.ContainsRune(s, 0) ||
			key == "merge.method" && s != "" && s != "squash" && s != "rebase" && s != "merge" ||
			key == "design.approval" && s != "" && s != "none" && s != "owner" && s != "pm" {
			return false
		}
		put(key, s)
	}
	for _, key := range []string{"board.enabled", "comments.enabled", "markers.verify_authors", "merge.forbidden_files_replace", "verify.ci_requeue_stuck"} {
		value, _ := cfg.Get(key)
		switch value {
		case true, "true":
			put(key, "true")
		case false, "false":
			put(key, "false")
		default:
			return false
		}
	}
	for _, key := range []string{"board.project_number", "limits.max_fix_attempts", "limits.max_total_dispatches", "limits.max_conflict_rounds", "limits.max_retries"} {
		value, set := cfg.Get(key)
		if !set {
			continue
		}
		n, ok := value.(int64)
		if s, text := value.(string); text && digits.MatchString(s) {
			var err error
			n, err = strconv.ParseInt(s, 10, 64)
			ok = err == nil
		}
		if !ok || n < 0 {
			return false
		}
		put(key, strconv.FormatInt(n, 10))
	}
	c.opts.Env = env
	return true
}

// One item per line is a wire format, not an invitation to turn a malformed
// item into two names (or silently drop a required check).
func stringList(cfg *config.Config, key string) ([]string, bool) {
	value, set := cfg.Get(key)
	if !set {
		return nil, true
	}
	items, ok := value.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, len(items))
	for i, item := range items {
		s, ok := item.(string)
		if !ok || hasControl(s) || strings.ContainsAny(s, "\u0085\u2028\u2029") {
			return nil, false
		}
		out[i] = strings.TrimSpace(s)
		if out[i] == "" {
			return nil, false
		}
	}
	return out, true
}

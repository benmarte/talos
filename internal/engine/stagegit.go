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
	"unicode"

	"github.com/benmarte/talos/internal/hostauth"
	"github.com/benmarte/talos/internal/prompt"
)

var (
	authorPattern  = regexp.MustCompile(`^([^<>]*[^<>\s])\s*<([^<>\s]+@[^<>\s]+)>$`)
	accountPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,99}(?:\[bot\])?$`)
	accountID      = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
	tokenVariable  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

func stageGitOption(env []string, key, value string) ([]string, error) {
	count, err := envNumber(env, "GIT_CONFIG_COUNT")
	if envValue(env, "GIT_CONFIG_COUNT") == "0" {
		count, err = 0, nil
	}
	if err != nil || count < 0 || count > len(env)/2 {
		return nil, errors.New("invalid Git configuration count")
	}
	n := strconv.Itoa(count)
	return append(env, "GIT_CONFIG_KEY_"+n+"="+key, "GIT_CONFIG_VALUE_"+n+"="+value, "GIT_CONFIG_COUNT="+strconv.Itoa(count+1)), nil
}

// Only the model process and its Git children get this identity. Provider
// calls and hooks outside the stage keep the driver's environment.
func (e *Engine) stageGit(ctx context.Context, env []string, dir, program, install string, parallel bool) ([]string, error) {
	if parallel {
		alias, _ := e.Config.Text("vcs.token_env")
		return slices.DeleteFunc(slices.Clone(env), func(v string) bool {
			k, _, _ := strings.Cut(v, "=")
			switch k {
			case "GH_TOKEN", "GITHUB_TOKEN", "GITLAB_TOKEN", "GITLAB_ACCESS_TOKEN", "OAUTH_TOKEN", "AZURE_DEVOPS_EXT_PAT", alias:
				return true
			}
			return false
		}), nil
	}
	if command, _ := e.Config.Text("vcs.token_command"); command != "" {
		refused := &prompt.Stop{Reason: "token-command-failed", Code: 1}
		alias, _ := e.Config.Text("vcs.token_env")
		if alias != "" && (!tokenVariable.MatchString(alias) || noticeDenied.MatchString(alias) && alias != "GH_TOKEN" && alias != "GITHUB_TOKEN" && alias != "GITLAB_TOKEN" && alias != "GITLAB_ACCESS_TOKEN" && alias != "AZURE_DEVOPS_EXT_PAT") {
			return nil, refused
		}
		host, err := hostauth.Host(ctx, e.Dir, e.Env, e.Config)
		if err != nil || host == "" || strings.ContainsAny(host, "/\\@?# \t\r\n") {
			return nil, refused
		}
		gh := filepath.Join(install, "gh")
		if os.Mkdir(gh, 0700) != nil {
			return nil, refused
		}
		key := "credential.https://" + host + ".helper"
		// The stage log and observer hooks still own the original backing array.
		// Appending Git options or compacting it must not expose fork-only secrets.
		env = slices.Clone(env)
		env, err = stageGitOption(env, key, "")
		if err != nil {
			return nil, err
		}
		env, err = stageGitOption(env, key, "!'"+strings.ReplaceAll(program, "'", `'\''`)+"' git-credential")
		if err != nil {
			return nil, err
		}
		value, err := hostauth.CommandToken(ctx, e.Dir, e.Env, e.Config, command)
		if err != nil || value == "" || strings.ContainsFunc(value, unicode.IsControl) {
			return nil, refused
		}
		env = slices.DeleteFunc(env, func(pair string) bool {
			key, _, _ := strings.Cut(pair, "=")
			return key == "GH_CONFIG_DIR" || key == "GH_TOKEN" || key == "GITHUB_TOKEN" || key == alias
		})
		env = append(env, "GH_CONFIG_DIR="+gh, "GH_TOKEN="+value, "GITHUB_TOKEN="+value)
		if alias != "" && alias != "GH_TOKEN" && alias != "GITHUB_TOKEN" {
			env = append(env, alias+"="+value)
		}
	}
	author, _ := e.Config.Text("vcs.commit_author")
	if author == "" {
		return env, nil
	}
	match := authorPattern.FindStringSubmatch(strings.TrimSpace(author))
	if match == nil || strings.ContainsFunc(author, unicode.IsControl) {
		decisionWarning(e.Warn, "vcs.commit_author must be Name <email>; keeping the Git author")
		return env, nil
	}
	env = append(env, "GIT_AUTHOR_NAME="+match[1], "GIT_COMMITTER_NAME="+match[1], "GIT_AUTHOR_EMAIL="+match[2], "GIT_COMMITTER_EMAIL="+match[2])
	login, _ := e.Config.Text("issues.assignee")
	login = strings.TrimSpace(login)
	if login == "" || strings.EqualFold(login, "none") {
		return env, nil
	}
	if strings.EqualFold(login, "self") {
		login, _ = e.Config.Text("identity.name")
		login = strings.TrimSpace(login)
		if login == "" {
			raw, err := e.Gate.Do(ctx, "current-user", nil, nil)
			if err == nil {
				login = strings.TrimSpace(string(raw))
			}
		}
	}
	var id string
	if accountPattern.MatchString(login) {
		if raw, err := e.Gate.Do(ctx, "user-id", []string{login}, nil); err == nil {
			id = strings.TrimSpace(string(raw))
		}
	}
	if !accountID.MatchString(id) {
		decisionWarning(e.Warn, "vcs.commit_author: no GitHub id for the assignee; skipping co-author trailer")
		return env, nil
	}
	// Ignore our own hook-free Git plumbing settings when locating the real
	// hooks. Preserve already configured hook behavior only for explicit commits.
	cmdEnv := slices.DeleteFunc(slices.Clone(e.Env), func(s string) bool { return strings.HasPrefix(s, "GIT_CONFIG_COUNT=") })
	repo := &Repository{dir: dir, env: append(cmdEnv, "GIT_CONFIG_COUNT=0")}
	raw, err := repo.git(ctx, "rev-parse", "--path-format=absolute", "--git-path", "hooks")
	original := strings.TrimSuffix(string(raw), "\n")
	if err != nil || !filepath.IsAbs(original) || strings.ContainsFunc(original, unicode.IsControl) {
		return env, nil
	}
	entries, err := os.ReadDir(original)
	if err != nil {
		decisionWarning(e.Warn, "vcs.commit_author: no repository hooks directory; skipping co-author trailer")
		return env, nil
	}
	hooks := filepath.Join(install, "hooks")
	if err := os.Mkdir(hooks, 0700); err != nil {
		return nil, err
	}
	for _, item := range entries {
		n := item.Name()
		if n == "commit-msg" || strings.Contains(n, ".") {
			continue
		}
		src := filepath.Join(original, n)
		if info, err := os.Stat(src); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
			if err := os.Symlink(src, filepath.Join(hooks, n)); err != nil {
				return nil, err
			}
		}
	}
	if err := os.Symlink(program, filepath.Join(hooks, "commit-msg")); err != nil {
		return nil, err
	}
	trailer := fmt.Sprintf("Co-authored-by: %s <%s+%s@users.noreply.github.com>", login, id, login)
	env = append(env, "TALOS_COMMIT_HOOK="+filepath.Join(original, "commit-msg"), "TALOS_COAUTHOR="+trailer)
	return stageGitOption(env, "core.hooksPath", hooks)
}

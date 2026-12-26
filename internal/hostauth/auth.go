// Package hostauth resolves Talos credentials without depending on a provider
// adapter. In particular, a Git subprocess and an API client share one token
// policy, and neither needs to start another Talos process.
package hostauth

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/lanes"
)

var (
	errToken  = errors.New("reason=token-command-failed")
	errTarget = errors.New("invalid credential target")
	errConfig = errors.New("unreadable credential configuration")
)

type checkout struct {
	dir string
	env []string
	cfg *config.Config
}

func (c checkout) getenv(key string) string {
	if c.env == nil {
		return os.Getenv(key)
	}
	for i := len(c.env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(c.env[i], key+"="); ok {
			return v
		}
	}
	return ""
}

func (c checkout) provider() (string, error) {
	if c.cfg == nil || len(c.cfg.LoadErrors()) != 0 || c.getenv("PIPELINE_CONFIG") != "" && c.cfg.Sources().Project == "" {
		return "", errConfig
	}
	for _, w := range c.cfg.Warnings() {
		if strings.Contains(w, "refusing global config ") || strings.HasSuffix(w, "-- ignoring it") &&
			(strings.Contains(w, "user-level config ") || strings.Contains(w, "key 'vcs.") || strings.Contains(w, "key 'board.token_command'")) {
			return "", errConfig
		}
	}
	policy := strings.Fields(c.cfg.VCSPolicy())
	if len(policy) != 6 || policy[1] != "git" || policy[0] == "invalid" {
		return "", errConfig
	}
	return policy[0], nil
}

// Never look up an executable relative to a checkout, nor on the calling
// process's PATH when the caller supplied a different environment.
func (c checkout) program(name string) string {
	for _, dir := range filepath.SplitList(c.getenv("PATH")) {
		if filepath.IsAbs(dir) {
			p := filepath.Join(dir, name)
			if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0111 != 0 {
				return p
			}
		}
	}
	return ""
}

const limit = 64 << 10

type boundedOutput struct{ buffer bytes.Buffer }

func (b *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > limit-b.buffer.Len() {
		return 0, errToken
	}
	return b.buffer.Write(p)
}

// Never propagate a subprocess's stderr or an *exec.ExitError (which can
// contain it). Kill the whole command group on timeout, including shell jobs.
func (c checkout) output(ctx context.Context, input io.Reader, path string, args ...string) ([]byte, error) {
	if path == "" {
		return nil, errToken
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir, cmd.Env, cmd.Stdin = c.dir, c.env, input
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	var out boundedOutput
	cmd.Stdout = &out
	if cmd.Run() != nil {
		return nil, errToken
	}
	return out.buffer.Bytes(), nil
}

func (c checkout) git(ctx context.Context, args ...string) string {
	c.env = lanes.GitEnv(c.env)
	out, err := c.output(ctx, nil, c.program("git"), args...)
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(string(out), "\n")
}

var domainLabel = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

func validHost(host string) bool {
	if host == "" || strings.HasSuffix(host, ":") || strings.ContainsAny(host, "*/@\\?#%") {
		return false
	}
	u, err := url.Parse("https://" + host)
	if err != nil || u.Host != host || u.Hostname() == "" {
		return false
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return false
		}
	}
	if strings.HasPrefix(host, "[") {
		return net.ParseIP(u.Hostname()) != nil && strings.Contains(u.Hostname(), ":")
	}
	for label := range strings.SplitSeq(u.Hostname(), ".") {
		if !domainLabel.MatchString(label) {
			return false
		}
	}
	return true
}

// Host is the exact authority (including any explicit HTTPS port) for which
// the stage may configure a credential helper. Never interpolate a raw remote
// or a URL containing a userinfo component into Git configuration.
func Host(ctx context.Context, dir string, env []string, cfg *config.Config) (string, error) {
	c := checkout{dir, env, cfg}
	provider, err := c.provider()
	if err != nil || provider == "file" {
		return "", errTarget
	}
	host := "github.com"
	switch provider {
	case "gitlab":
		host = "gitlab.com"
	case "azure":
		host = "dev.azure.com"
	case "github":
		if v := c.getenv("GH_HOST"); v != "" {
			host = v
		}
	}
	remote := c.git(ctx, "remote", "get-url", "origin")
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if strings.HasPrefix(remote, "https:") || strings.HasPrefix(remote, "http:") {
		u, err := url.Parse(remote)
		if err != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
			return "", errTarget
		}
		host = u.Host
	}
	command, _ := cfg.Get("vcs.token_command")
	s, ok := command.(string)
	if !ok || !validHost(host) || (provider == "github-api" || strings.Contains(s, "github-app")) && !strings.EqualFold(host, "github.com") {
		return "", errTarget
	}
	return strings.ToLower(host), nil
}

// GitCredential answers only Git's get request, not arbitrary stdin. Ignore
// unmatched targets without evaluating (or looking up) the credential command.
func GitCredential(ctx context.Context, dir string, env []string, cfg *config.Config, in io.Reader, out io.Writer) error {
	var host, protocol string
	s := bufio.NewScanner(in)
	for s.Scan() {
		line := s.Text()
		if line == "" {
			break
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.ContainsAny(line, "\r\x00") {
			return nil
		}
		switch k {
		case "protocol":
			if protocol != "" || v != "https" {
				return nil
			}
			protocol = v
		case "host":
			if host != "" || !validHost(v) {
				return nil
			}
			host = v
		case "url":
			return nil // never accept a second, implicit authority
		}
	}
	if s.Err() != nil || protocol == "" || host == "" {
		return nil
	}
	value, _ := cfg.Get("vcs.token_command")
	command, ok := value.(string)
	if !ok {
		return errConfig
	}
	if command == "" {
		return nil
	}
	want, err := Host(ctx, dir, env, cfg)
	if err != nil {
		return err
	}
	if !strings.EqualFold(host, want) {
		return nil
	}
	token, err := CommandToken(ctx, dir, env, cfg, command)
	if err != nil {
		return errToken
	}
	if _, err = fmt.Fprintf(out, "username=x-access-token\npassword=%s\n", token); err != nil {
		return errors.New("credential response failed")
	}
	return nil
}

// Trusted token commands are shell programs, not argument lists. Feed the
// program on stdin (not argv), with the program's own stdin redirected away
// from Git's request. Ignore inherited shell start-up code and trace settings.
func (c checkout) shell(ctx context.Context, command string, input []byte) ([]byte, error) {
	c.env = slices.DeleteFunc(lanes.GitEnv(c.env), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return strings.HasPrefix(key, "BASH_FUNC_") || key == "BASH_ENV" || key == "ENV" || key == "SHELLOPTS" || key == "BASHOPTS" || key == "TALOS_BOARD_TOKEN" || strings.HasPrefix(key, "TALOS_CFG_")
	})
	script := "{\n" + command + "\n} </dev/null\n"
	if input != nil {
		script = "{\n" + command + "\n} <<'TALOS_MANIFEST'\n" + string(input) + "\nTALOS_MANIFEST\n"
	}
	return c.output(ctx, strings.NewReader(script), "/bin/bash", "--noprofile", "--norc", "-s")
}

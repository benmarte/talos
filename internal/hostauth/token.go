package hostauth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/benmarte/talos/internal/config"
)

var errPrivate = errors.New("credential storage must be private and owned by this user")

// Never chmod through an existing link, read a FIFO, or accept a hard link to
// a different file. Both cache and App files live below a checked directory.
func owned(fi os.FileInfo) bool {
	s, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(s.Uid) == os.Geteuid()
}

func privateDir(base string, create bool, dirs ...string) (string, error) {
	if !filepath.IsAbs(base) || strings.Contains(base+"/", "/../") {
		return "", errPrivate
	}
	base = filepath.Clean(base)
	for i := -1; i < len(dirs); i++ {
		if i >= 0 {
			base = filepath.Join(base, dirs[i])
		}
		fi, err := os.Lstat(base)
		if os.IsNotExist(err) && create {
			if err := os.Mkdir(base, 0700); err != nil && !os.IsExist(err) {
				return "", errPrivate
			}
			fi, err = os.Lstat(base)
		}
		if os.IsNotExist(err) {
			return "", os.ErrNotExist
		}
		if err != nil || !fi.IsDir() || !owned(fi) || fi.Mode().Perm()&0022 != 0 || i == len(dirs)-1 && fi.Mode().Perm() != 0700 {
			return "", errPrivate
		}
	}
	return base, nil
}

func readPrivate(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if os.IsNotExist(err) {
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, errPrivate
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Mode() != 0600 || !owned(fi) || fi.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nil, errPrivate
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return nil, errPrivate
	}
	return data, nil
}

func writePrivate(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".credential-*")
	if err != nil {
		return errPrivate
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if closeErr := f.Close(); err != nil || closeErr != nil || os.Rename(f.Name(), path) != nil {
		return errPrivate
	}
	return nil
}

func (c checkout) cacheDir(create bool) (string, error) {
	if runtime := c.getenv("XDG_RUNTIME_DIR"); runtime != "" {
		return privateDir(runtime, create, "talos", "token")
	}
	return privateDir(c.getenv("HOME"), create, ".cache", "talos", "token")
}

func (c checkout) appDir(create bool) (string, error) {
	if home := c.getenv("TALOS_HOME"); home != "" {
		return privateDir(home, create, "github-app")
	}
	return privateDir(c.getenv("HOME"), create, ".talos", "github-app")
}

// Common-dir identity shares a cache across linked worktrees but not clones.
// Also bind the current target: changing origin or PIPELINE_REPO must never
// deliver an old installation token to a new destination.
func (c checkout) cacheFile(ctx context.Context, dir, command string) string {
	common := c.git(ctx, "rev-parse", "--git-common-dir")
	if !filepath.IsAbs(common) {
		common = filepath.Join(c.dir, common)
	}
	common, err := filepath.EvalSymlinks(common)
	if err != nil {
		return ""
	}
	common, err = filepath.Abs(common)
	if err != nil {
		return ""
	}
	provider, _ := c.cfg.Text("vcs.provider")
	repo, _ := c.cfg.Text("vcs.repo")
	h := sha256.New()
	for _, part := range []string{common, command, provider, repo, c.git(ctx, "remote", "get-url", "origin"), c.getenv("GH_HOST"), c.getenv("GITLAB_HOST"), c.getenv("TALOS_HOME")} {
		io.WriteString(h, part)
		io.WriteString(h, "\x00")
	}
	return filepath.Join(dir, fmt.Sprintf("%x.token", h.Sum(nil)))
}

// Forget clears only this repository's selected commands, without invoking
// either command, signing anything, or creating a missing cache.
func Forget(ctx context.Context, dir string, env []string, cfg *config.Config) error {
	c := checkout{dir, env, cfg}
	cache, err := c.cacheDir(false)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var failure error
	for _, key := range []string{"vcs.token_command", "board.token_command"} {
		v, _ := cfg.Get(key)
		if command, _ := v.(string); command != "" {
			file := c.cacheFile(ctx, cache, command)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
				failure = errPrivate
			}
		}
	}
	return failure
}

// Support the public token_command spelling, including old installations and
// quoted executable paths. An ambiguous Talos invocation is never a reason to
// fall through to bash and run the old implementation.
var appCommand = regexp.MustCompile(`^[ \t]*(?:(?:/bin/)?bash[ \t]+)?` +
	`(?:(?:[A-Za-z0-9_./~+-]*/)?talos(?:\.sh)?|'(?:[^'\r\n]*/)?talos(?:\.sh)?'|"(?:[^"\r\n]*/)?talos(?:\.sh)?")` +
	`[ \t]+github-app[ \t]+token(?:[ \t]+--repo[ \t]+([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+))?[ \t]*$`)

func validToken(token string) bool {
	if token == "" || len(token) > limit-32 {
		return false
	}
	for i := range len(token) {
		if token[i] < 0x21 || token[i] > 0x7e {
			return false
		}
	}
	return true
}

func (c checkout) now() int64 {
	if n, err := strconv.ParseInt(c.getenv("TALOS_NOW"), 10, 64); err == nil && n > 0 {
		return n
	}
	return time.Now().Unix()
}

func cachedToken(path string, now int64) string {
	data, err := readPrivate(path)
	if err != nil {
		return ""
	}
	line, rest, ok := bytes.Cut(data, []byte("\n"))
	at, err := strconv.ParseInt(string(line), 10, 64)
	if !ok || err != nil || now >= at {
		return ""
	}
	token := string(bytes.TrimSuffix(rest, []byte("\n")))
	if !validToken(token) {
		return ""
	}
	return token
}

// CommandToken consumes an already selected, trusted command. Never cache a
// pinned run: every credential use must see revocations immediately.
func CommandToken(ctx context.Context, dir string, env []string, cfg *config.Config, command string) (string, error) {
	c := checkout{dir, env, cfg}
	provider, err := c.provider()
	if err != nil || ctx.Err() != nil || strings.TrimSpace(command) == "" || strings.ContainsRune(command, 0) {
		return "", errToken
	}
	app := appCommand.FindStringSubmatch(command)
	if app != nil {
		if provider != "github" || app[1] != "" && !validRepo(app[1]) {
			return "", errToken
		}
	} else if strings.Contains(command, "talos.sh") || strings.Contains(command, "github-app") {
		return "", errToken
	}
	now := c.now()
	var file string
	if c.getenv("TALOS_RUN_POLICY") == "" && c.getenv("TALOS_RUN_SEAL") == "" {
		if cache, err := c.cacheDir(true); err == nil {
			file = c.cacheFile(ctx, cache, command)
			if ctx.Err() != nil {
				return "", errToken
			}
			if file != "" {
				if token := cachedToken(file, now); token != "" {
					return token, nil
				}
			}
		}
	}
	var token string
	var expiry int64
	if app != nil {
		token, expiry, err = c.github().repositoryToken(ctx, app[1])
		if err != nil {
			return "", errToken
		}
	} else {
		data, err := c.shell(ctx, command, nil)
		if err != nil {
			return "", errToken
		}
		line, rest, _ := bytes.Cut(data, []byte("\n"))
		token = string(bytes.TrimSpace(line))
		line, _, _ = bytes.Cut(rest, []byte("\n"))
		if text := strings.TrimSpace(string(line)); text != "" {
			expiry, err = strconv.ParseInt(text, 10, 64)
			if err != nil || expiry <= 0 {
				return "", errToken
			}
		}
	}
	if !validToken(token) || expiry != 0 && expiry <= now || ctx.Err() != nil {
		return "", errToken
	}
	at := now + 3000
	if expiry != 0 {
		at = expiry - 300
	}
	if file != "" && at > now {
		// Caching is optional. An unavailable private store must not force
		// the caller back onto a different login.
		_ = writePrivate(file, []byte(fmt.Sprintf("%d\n%s\n", at, token)))
	}
	return token, nil
}

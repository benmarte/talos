package engine

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/lanes"
)

// The native runner derives its provider marks and Git exclusions from the
// common directory. A worktree added directly to the source repo would still
// write those files, and share refs and remotes with the operator. Instead give
// every case its own Git database with only the pinned commit and its history.
// The local object transfer creates no origin, alternates or shared hard links.
func benchCheckout(ctx context.Context, env []string, common, private, dir, base string) error {
	store := filepath.Join(private, "repo.git")
	repo := NewRepository(private, env)
	if _, err := repo.git(ctx, "init", "--bare", "--quiet", "--template=", store); err != nil {
		return err
	}
	repo.dir = store
	base = strings.ToLower(base)
	transfer := *repo
	transfer.env = append(repo.env, "GIT_ALLOW_PROTOCOL=file")
	if _, err := transfer.git(ctx, "fetch", "--quiet", "--no-recurse-submodules", "--no-tags", "--no-write-fetch-head", "--no-auto-maintenance", common, base+":refs/bench/base"); err != nil {
		return err
	}
	if commit, err := repo.Commit(ctx, "refs/bench/base"); err != nil || commit != base {
		return errors.New("benchmark base is not a commit")
	}
	_, err := repo.git(ctx, "worktree", "add", "--quiet", "--detach", dir, base)
	return err
}

func benchEnv(env []string, tokenEnv string) []string {
	clean := make([]string, 0, len(env)+8)
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "TALOS_HARNESS", "TALOS_VERIFY_ENV_ID":
		case tokenEnv, "PIPELINE_CONFIG", "PWD", "OLDPWD", "TMPDIR", "BASH_ENV", "ENV", "SSH_AUTH_SOCK",
			"GH_TOKEN", "GITHUB_TOKEN", "GITLAB_TOKEN", "GITLAB_ACCESS_TOKEN", "OAUTH_TOKEN", "AZURE_DEVOPS_EXT_PAT":
			continue
		default:
			if strings.HasPrefix(name, "TALOS_") || strings.HasPrefix(name, "GIT_") || strings.HasPrefix(name, "BASH_FUNC_") {
				continue
			}
		}
		clean = append(clean, entry)
	}
	return lanes.GitEnv(append(clean, "TALOS_RESULT_READONLY=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=", "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1"))
}

var benchPart = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// '+' is not part of an unchanged label, so an escaped label cannot shadow a
// literal one. Never give a suite label authority over a filesystem path.
func benchComponent(label string) string {
	if len(label) <= 200 && benchPart.MatchString(label) && label != "." && label != ".." && !strings.EqualFold(label, ".git") {
		return label
	}
	return fmt.Sprintf("+%x", sha256.Sum256([]byte(label)))
}

func benchRoot(common string) (string, error) {
	dir := common
	for _, part := range []string{"talos", "bench"} {
		dir = filepath.Join(dir, part)
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0o022 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return "", os.ErrPermission
		}
	}
	return os.MkdirTemp(dir, "run-")
}

var benchRemote = regexp.MustCompile(`^(?:(?:https?|ssh)://(?:[^/@\s]+@)?[^/:@\s]+(?::[0-9]+)?/|[^/:@\s]+@[^/:@\s]+:)[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)+/?$`)

func (e *Engine) benchOrigin(ctx context.Context) string {
	raw, err := NewRepository(e.Dir, e.Env).git(ctx, "remote", "get-url", "--all", "origin")
	remote := strings.TrimSuffix(string(raw), "\n")
	if err != nil || !benchRemote.MatchString(remote) || strings.ContainsFunc(remote, unicode.IsSpace) {
		return ""
	}
	slug := control.ProjectSlug("", "", remote, "", "", "")
	if !strings.Contains(slug, "/") || (&stageLog{env: e.Env}).laneSecret(slug) {
		return ""
	}
	for part := range strings.SplitSeq(slug, "/") {
		if part == "." || part == ".." || !benchPart.MatchString(part) {
			return ""
		}
	}
	return slug
}

// Walk and pin the directory one component at a time. A path that changed
// between Lstat and OpenRoot must not redirect either a prompt or an export.
func benchDirectory(dir string) (*os.Root, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if runtime.GOOS == "darwin" && (abs == "/tmp" || abs == "/var" || strings.HasPrefix(abs, "/tmp/") || strings.HasPrefix(abs, "/var/")) {
		abs = "/private" + abs
	}
	root, err := os.OpenRoot("/")
	if err != nil {
		return nil, err
	}
	for part := range strings.SplitSeq(strings.TrimPrefix(abs, "/"), "/") {
		if part == "" {
			continue
		}
		info, err := root.Lstat(part)
		if err != nil || !info.IsDir() {
			root.Close()
			return nil, os.ErrPermission
		}
		next, err := root.OpenRoot(part)
		root.Close()
		if err != nil {
			return nil, err
		}
		after, err := next.Stat(".")
		if err != nil || !os.SameFile(info, after) {
			next.Close()
			return nil, os.ErrPermission
		}
		root = next
	}
	return root, nil
}

func (e *Engine) readBenchPrompt(path string) ([]byte, error) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(e.Dir, path)
	}
	root, err := benchDirectory(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	name := filepath.Base(path)
	before, err := root.Lstat(name)
	if err != nil || !before.Mode().IsRegular() {
		return nil, os.ErrPermission
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) {
		return nil, os.ErrPermission
	}
	return io.ReadAll(io.NewSectionReader(f, 0, info.Size()))
}

func (e *Engine) openBenchExport(path, common string) (*os.File, error) {
	const unsafe = "unsafe --measurements path"
	name := filepath.Base(path)
	if filepath.Ext(name) != ".jsonl" || name == ".jsonl" || !strings.HasSuffix(path, name) || !utf8.ValidString(path) || strings.IndexFunc(path, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return nil, errors.New(unsafe)
	}
	for part := range strings.SplitSeq(path, "/") {
		if part == ".." || strings.EqualFold(part, ".git") {
			return nil, errors.New(unsafe)
		}
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(e.Dir, path)
	}
	root, err := benchDirectory(filepath.Dir(path))
	if err != nil {
		return nil, errors.New("unsafe --measurements directory")
	}
	defer root.Close()
	if rel, err := filepath.Rel(common, root.Name()); err != nil || filepath.IsLocal(rel) {
		return nil, errors.New("cannot write measurements inside git metadata")
	}
	// Even a not-yet-created, absolute project event log is not a benchmark
	// destination. The default relative log is already inside git metadata.
	log, _ := e.Config.Text("events.path")
	if filepath.IsAbs(log) {
		parent, err := filepath.EvalSymlinks(filepath.Dir(log))
		if err == nil && strings.EqualFold(filepath.Join(parent, filepath.Base(log)), filepath.Join(root.Name(), name)) {
			return nil, errors.New(unsafe)
		}
	}
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, errors.New("--measurements requires a new file in an existing directory")
	}
	return file, nil
}

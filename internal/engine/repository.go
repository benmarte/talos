package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/landwork"
	"github.com/benmarte/talos/internal/prompt"
)

// Repository reads the checkout's index and local object database. It never
// fetches missing objects or materializes a tree in the working directory.
type Repository struct {
	dir string
	env []string
}

var _ prompt.Repository = (*Repository)(nil)

func NewRepository(dir string, env []string) *Repository {
	// Keep the same checkout isolation and hook/fsmonitor policy as landing.
	// A partial clone, replace ref or graft must not change review evidence.
	env = append(landwork.GitEnv(env),
		"GIT_ALLOW_PROTOCOL=", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_NO_REPLACE_OBJECTS=1", "GIT_GRAFT_FILE="+os.DevNull,
		"GIT_OPTIONAL_LOCKS=0", "GIT_GLOB_PATHSPECS=0", "GIT_NOGLOB_PATHSPECS=0", "GIT_ICASE_PATHSPECS=0")
	return &Repository{dir: dir, env: env}
}

func (r *Repository) git(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--literal-pathspecs", "-c", "core.commitGraph=false"}, args...)...)
	cmd.Dir, cmd.Env = r.dir, r.env
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("repository: git %s: %w", args[0], err)
	}
	return out, nil
}

var objectID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

func (r *Repository) oid(ctx context.Context, args ...string) (string, error) {
	out, err := r.git(ctx, args...)
	if err != nil {
		return "", err
	}
	id := strings.TrimSuffix(string(out), "\n")
	if !objectID.MatchString(id) {
		return "", fmt.Errorf("repository: git %s returned an invalid object ID", args[0])
	}
	return id, nil
}

func (r *Repository) Commit(ctx context.Context, rev string) (string, error) {
	// A colon would address the index or turn the peel suffix into a path.
	if rev == "" || strings.HasPrefix(rev, "-") || strings.Contains(rev, ":") {
		return "", errors.New("repository: expected a commit revision")
	}
	return r.oid(ctx, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
}

// Resolve names before putting them into a range or a command's option space.
// Already-pinned IDs (the common case) can be peeled by the reader itself.
func (r *Repository) commitArg(ctx context.Context, rev string) (string, error) {
	if objectID.MatchString(rev) {
		return rev + "^{commit}", nil
	}
	return r.Commit(ctx, rev)
}

func (r *Repository) pair(ctx context.Context, a, b string) (string, string, error) {
	a, err := r.commitArg(ctx, a)
	if err != nil {
		return "", "", err
	}
	b, err = r.commitArg(ctx, b)
	return a, b, err
}

func (r *Repository) IsAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	a, b, err := r.pair(ctx, ancestor, descendant)
	if err != nil {
		return false, err
	}
	_, err = r.git(ctx, "merge-base", "--is-ancestor", a, b)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}

func (r *Repository) MergeBase(ctx context.Context, a, b string) (string, error) {
	a, b, err := r.pair(ctx, a, b)
	if err != nil {
		return "", err
	}
	return r.oid(ctx, "merge-base", a, b)
}

func nulPaths(out []byte, err error) ([]string, error) {
	if err != nil || len(out) == 0 {
		return nil, err
	}
	if out[len(out)-1] != 0 {
		return nil, errors.New("repository: incomplete Git path list")
	}
	return strings.Split(string(out[:len(out)-1]), "\x00"), nil
}

func (r *Repository) TrackedFiles(ctx context.Context, dir string) ([]string, error) {
	checkout := *r
	checkout.dir = dir
	return nulPaths(checkout.git(ctx, "ls-files", "-z", "--"))
}

// Only compare two commits. No worktree conversion, external diff driver,
// textconv, or recursive diff command in an untrusted submodule.
func (r *Repository) diff(ctx context.Context, args ...string) ([]byte, error) {
	return r.git(ctx, append([]string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-relative", "--submodule=short", "--ignore-submodules=none"}, args...)...)
}

func (r *Repository) ChangedPaths(ctx context.Context, from, to string) ([]string, error) {
	a, b, err := r.pair(ctx, from, to)
	if err != nil {
		return nil, err
	}
	return nulPaths(r.diff(ctx, "--name-only", "--no-renames", "-z", a, b, "--"))
}

// Unlike fs.ValidPath, Git path names need not be UTF-8.
func gitPath(name string) bool {
	return name != "." && name != ".." && !path.IsAbs(name) && !strings.HasPrefix(name, "../") && path.Clean(name) == name
}

func (r *Repository) Diff(ctx context.Context, from, to string, paths []string) ([]byte, error) {
	if len(paths) == 0 {
		return nil, errors.New("repository: missing diff paths")
	}
	for _, name := range paths {
		if !gitPath(name) {
			return nil, errors.New("repository: invalid diff path")
		}
	}
	a, b, err := r.pair(ctx, from, to)
	if err != nil {
		return nil, err
	}
	return r.diff(ctx, append([]string{"--no-renames", a + ".." + b, "--"}, paths...)...)
}

func (r *Repository) RangeDiff(ctx context.Context, base, head string, abbrev int) ([]byte, error) {
	a, b, err := r.pair(ctx, base, head)
	if err != nil {
		return nil, err
	}
	if abbrev == 0 {
		return r.diff(ctx, a+"..."+b, "--")
	}
	return r.diff(ctx, "--abbrev="+strconv.Itoa(abbrev), a+"..."+b, "--")
}

func (r *Repository) Blob(ctx context.Context, rev, name string) (string, []byte, error) {
	if !gitPath(name) {
		return "", nil, errors.New("repository: invalid blob path")
	}
	commit, err := r.commitArg(ctx, rev)
	if err != nil {
		return "", nil, err
	}
	id, err := r.oid(ctx, "rev-parse", "--verify", "--end-of-options", commit+":"+name)
	if err != nil {
		return "", nil, err
	}
	// Read the resolved object, not the moving ref. For a symlink this is
	// the stored target string, not the file it names.
	data, err := r.git(ctx, "cat-file", "blob", id)
	if err != nil {
		return "", nil, err
	}
	return id, data, nil
}

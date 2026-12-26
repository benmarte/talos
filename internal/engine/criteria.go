package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/criteria"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/provider"
	"github.com/benmarte/talos/internal/runner"
)

// Criteria returns one invocation's ports. In particular the checkout, claim
// and stage identity never live in process globals or on the shared engine.
func (e *Engine) Criteria() *criteria.Engine {
	return e.criteriaForRun(nil)
}

func (e *Engine) criteriaForRun(waited *bool) *criteria.Engine {
	c := &criteria.Engine{
		Dir: e.Dir, Config: e.Config.Get, Client: e.Gate,
		ConfigPath: e.Config.Sources().Project, HideCommands: envValue(e.Env, "TALOS_RUN_POLICY") != "",
		AdmissionHeld: e.verifyHeld(), TempDir: envValue(e.Env, "TMPDIR"),
		Stage: criteria.Stage{Role: envValue(e.Env, "TALOS_ROLE"), PR: envValue(e.Env, "TALOS_PR"), HeadSHA: envValue(e.Env, "TALOS_DISPATCH_SHA")},
	}
	if c.TempDir != "" && !filepath.IsAbs(c.TempDir) {
		c.TempDir = filepath.Join(e.Dir, c.TempDir)
	}
	if e.Lanes != nil {
		c.TagWorktree = func(ctx context.Context, issue string) error {
			n, err := strconv.Atoi(issue)
			if err != nil {
				return err
			}
			return e.Lanes.Tag(ctx, n)
		}
	}
	git := criteriaGit{env: criteriaGitEnv(e.Env)}
	c.Git = git.run
	c.Attach = e.attachCriteria
	var slot *runner.Slot
	c.Admit = func(ctx context.Context, req criteria.AdmitRequest) (func(), error) {
		held, err := e.verifySlot(ctx, req.Issue, req.Slots, waited != nil)
		if err != nil || held == nil {
			return nil, err
		}
		if waited != nil && held.Waited > 0 {
			*waited = true
		}
		slot = held
		return func() {
			slot = nil
			held.Release()
		}, nil
	}
	c.Run = func(ctx context.Context, cmd criteria.Command) (criteria.CommandResult, error) {
		// criteria owns selection and quoting. Never rebuild the command as
		// a shell string: the Tests: paths and filters must remain argv.
		if err := e.checkRoute(ctx); err != nil {
			return criteria.CommandResult{}, err
		}
		if len(e.Config.LoadErrors()) != 0 || !criteriaCommand(cmd) {
			return criteria.CommandResult{}, errors.New("verify: invalid project command or configuration")
		}
		slots, _ := strconv.Atoi(decisionKey(e.Config, "admission.verify_slots"))
		if cmd.Kind != criteria.CommandTeardown && !c.AdmissionHeld && slot == nil && slots > 0 {
			return criteria.CommandResult{}, errors.New("verify: missing slot")
		}
		env := e.VerifyEnv(cmd.Dir, cmd.Issue, cmd.Base)
		env = append(env, "TALOS_ROLE="+c.Stage.Role, "TALOS_PR="+c.Stage.PR, "TALOS_ADMISSION_HELD=verify")
		child := runner.Command{Argv: cmd.Argv, Dir: cmd.Dir, Env: env}
		if slot != nil {
			child.Files = []*os.File{slot.File()}
		}
		r, err := runCheck(ctx, child, e.VerifyTimeout(), true)
		if guard := e.checkRoute(ctx); guard != nil {
			return criteria.CommandResult{}, guard
		}
		return criteria.CommandResult{Output: r.Stdout, ExitCode: r.ExitCode}, err
	}
	return c
}

// Only forms produced by the criteria package can cross this command port.
// In particular the repository-native test driver must be a local file.
func criteriaCommand(cmd criteria.Command) bool {
	if len(cmd.Argv) < 3 || cmd.Argv[0] != "bash" || !filepath.IsAbs(cmd.Dir) {
		return false
	}
	switch cmd.Kind {
	case criteria.CommandTeardown, criteria.CommandReady, criteria.CommandTargeted, criteria.CommandE2E:
		return len(cmd.Argv) == 3 && cmd.Argv[1] == "-c"
	case criteria.CommandTests:
		if cmd.Argv[1] == "-c" {
			return len(cmd.Argv) > 4 && cmd.Argv[3] == "talos-qa"
		}
		if cmd.Argv[1] != "tests/run-tests.sh" || cmd.Argv[2] != "--for" {
			return false
		}
		root, err := os.OpenRoot(cmd.Dir)
		if err != nil {
			return false
		}
		defer root.Close()
		return regularBelow(root, cmd.Argv[1])
	}
	return false
}

func (e *Engine) attachCriteria(ctx context.Context, pr, head string, files []string) error {
	role, pinnedPR := envValue(e.Env, "TALOS_ROLE"), envValue(e.Env, "TALOS_PR")
	pin, tested := envValue(e.Env, "TALOS_DISPATCH_SHA"), envValue(e.Env, "TALOS_EVIDENCE_HEAD")
	if !objectID.MatchString(head) || len(files) == 0 || envValue(e.Env, "TALOS_RESULT_READONLY") == "1" ||
		role != "" && role != "qa" || pinnedPR != "" && pinnedPR != pr ||
		pin != "" && pin != head || tested != "" && tested != head {
		return errors.New("criteria: no authorized evidence")
	}
	if err := e.checkRoute(ctx); err != nil {
		return err
	}
	live, err := e.Gate.Do(ctx, "pr-head", []string{pr}, nil)
	if err != nil || strings.TrimRight(string(live), "\n") != head {
		return errors.New("criteria: evidence head unverified")
	}
	// The provider also checks the tested SHA at the actual upload boundary.
	_, err = e.Gate.Do(provider.WithEvidenceHead(ctx, head), "attach-files", append([]string{pr}, files...), nil)
	return err
}

// Only Git's own fetch verb should be able to open a transport. Ignore
// command-scope Git settings as well as index, alternate and checkout overrides.
func criteriaGitEnv(source []string) []string {
	env := []string{"PATH=" + envValue(source, "PATH"), "HOME=" + envValue(source, "HOME"), "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_ATTR_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=",
		"GIT_NO_REPLACE_OBJECTS=1", "GIT_GRAFT_FILE=" + os.DevNull, "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0"}
	return lanes.GitEnv(env)
}

type criteriaGit struct {
	env []string
	// Only the disposable worktree registered by this invocation may be
	// force-removed. A stale record elsewhere can belong to another run.
	tree string
	info os.FileInfo
}

func (g *criteriaGit) run(ctx context.Context, dir string, args []string) (criteria.GitResult, error) {
	if len(args) > 0 && args[0] == "--literal-pathspecs" {
		args = args[1:]
	}
	if len(args) == 0 || !filepath.IsAbs(dir) {
		return criteria.GitResult{}, errors.New("criteria: invalid git command")
	}
	argv := []string{"git", "--literal-pathspecs", "-c", "core.commitGraph=false", "-c", "submodule.recurse=false"}
	verb := args[0]
	var add string
	switch verb {
	case "worktree":
		switch {
		case len(args) == 6 && slices.Equal(args[:4], []string{"worktree", "add", "-q", "--detach"}) && objectID.MatchString(args[5]):
			add = args[4]
			if g.tree != "" || !filepath.IsAbs(add) || filepath.Base(add) != "wt" || !strings.HasPrefix(filepath.Base(filepath.Dir(add)), "talos-red-check.") {
				return criteria.GitResult{}, errors.New("criteria: unexpected scratch worktree")
			}
			if _, err := os.Lstat(add); !errors.Is(err, os.ErrNotExist) {
				return criteria.GitResult{}, errors.New("criteria: scratch worktree already exists")
			}
		case len(args) == 4 && slices.Equal(args[:3], []string{"worktree", "remove", "--force"}) && args[3] == g.tree && g.info != nil:
			info, err := os.Lstat(g.tree)
			if err != nil || !os.SameFile(g.info, info) {
				return criteria.GitResult{}, errors.New("criteria: scratch worktree changed")
			}
		default:
			// In particular never forward an unscoped worktree prune.
			return criteria.GitResult{}, errors.New("criteria: refusing unrelated worktree operation")
		}
	case "diff", "diff-tree":
		argv = append(argv, args[0], "--no-ext-diff", "--no-textconv", "--no-color")
		args = args[1:]
	case "fetch":
		if len(args) != 4 || args[1] != "-q" || args[2] != "origin" || strings.HasPrefix(args[3], "-") || strings.ContainsAny(args[3], ":*+\r\n") {
			return criteria.GitResult{}, errors.New("criteria: invalid fetch ref")
		}
	case "merge-base":
		if len(args) != 3 || strings.HasPrefix(args[1], "-") || strings.HasPrefix(args[2], "-") {
			return criteria.GitResult{}, errors.New("criteria: invalid base ref")
		}
	case "ls-files", "rev-parse", "cat-file", "rev-list", "status", "show", "symbolic-ref", "checkout", "reset":
	default:
		return criteria.GitResult{}, errors.New("criteria: unexpected git verb")
	}
	env := g.env
	if verb == "fetch" {
		env = append(slices.Clip(env), "GIT_ALLOW_PROTOCOL=https:ssh:file")
	}
	result, err := runCheck(ctx, runner.Command{Dir: dir, Env: env, Argv: append(argv, args...)}, time.Minute, false)
	if err == nil && result.ExitCode == 0 && verb == "worktree" {
		if add != "" {
			info, statErr := os.Lstat(add)
			if statErr != nil || !info.IsDir() {
				return criteria.GitResult{}, errors.New("criteria: scratch worktree unavailable")
			}
			g.tree, g.info = add, info
		} else {
			g.tree, g.info = "", nil
		}
	}
	return result, err
}

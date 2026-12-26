// Package landwork connects the landing service to the checkout and board.
package landwork

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/board"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/provider"
)

type Workspace struct {
	repo   *lanes.Repo
	cfg    *config.Config
	client *provider.Client
	board  *board.Board
	env    []string
}

var _ landing.Workspace = (*Workspace)(nil)

// New uses a Repo opened with GitEnv, so checkout, pull and worktree cleanup
// have the same hook policy as the branch sync.
func New(repo *lanes.Repo, c *config.Config, client *provider.Client, b *board.Board, env []string) *Workspace {
	return &Workspace{repo: repo, cfg: c, client: client, board: b, env: GitEnv(env)}
}

// GitEnv appends command-scope settings after the caller's Git settings.
// Leave Git a fatal configuration error rather than drop a malformed count
// and silently run with a different configuration.
func GitEnv(env []string) []string {
	if env == nil {
		env = os.Environ()
	}
	out := make([]string, 0, len(env)+5)
	count := 0
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		switch key {
		case "GIT_CONFIG_COUNT":
			n, err := strconv.ParseUint(value, 10, 31)
			if err != nil || n > uint64(len(env)/2) {
				return append(out, "GIT_CONFIG_COUNT=invalid")
			}
			count = int(n)
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_PREFIX", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE", "GIT_CONFIG_PARAMETERS":
			continue
		default:
			out = append(out, entry)
		}
	}
	for _, setting := range [][2]string{{"core.hooksPath", os.DevNull}, {"core.fsmonitor", "false"}} {
		i := strconv.Itoa(count)
		out = append(out, "GIT_CONFIG_KEY_"+i+"="+setting[0], "GIT_CONFIG_VALUE_"+i+"="+setting[1])
		count++
	}
	return append(out, "GIT_CONFIG_COUNT="+strconv.Itoa(count))
}

func (w *Workspace) ToBase(ctx context.Context, issue int, landingHead string) landing.Checkout {
	out := landing.Checkout{Issue: issue, State: landing.CheckoutFailed}
	if landingHead == "" {
		out.Reason = "head-unverified"
		return out
	}
	r, err := w.repo.ToBase(ctx, issue, landingHead)
	if err != nil {
		out.Reason = "switch-failed"
		return out
	}
	out.State, out.Reason, out.KeptBranch = landing.CheckoutState(r.State), r.Reason, r.KeptBranch != ""
	return out
}

func (w *Workspace) RemoveWorktrees(ctx context.Context, issue int) ([]string, error) {
	r, err := w.repo.Remove(ctx, issue)
	var saved []string
	for _, ref := range r.Saved {
		saved = append(saved, fmt.Sprintf("%s: %s (%s)", ref.Ref, ref.Commit, ref.Why))
	}
	for _, kept := range r.Preserved {
		saved = append(saved, fmt.Sprintf("%s: %s", kept.Path, kept.Reason))
	}
	return saved, err
}

func (w *Workspace) MoveBoard(ctx context.Context, issue int, status string) error {
	return w.board.Move(ctx, issue, status)
}

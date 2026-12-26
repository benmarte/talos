package landing_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/landing"
)

// parityDeadPID is above every pid Linux and macOS give out.
const parityDeadPID = 2147483646

// parityProvider answers verbs from a map and records every call. An unlisted
// verb succeeds with no output.
type parityProvider struct {
	answers map[string]string
	calls   []string
}

func (p *parityProvider) Do(_ context.Context, verb string, _ []string, _ []byte) ([]byte, error) {
	p.calls = append(p.calls, verb)
	return []byte(p.answers[verb] + "\n"), nil
}

func (p *parityProvider) count(verb string) int {
	n := 0
	for _, c := range p.calls {
		if c == verb {
			n++
		}
	}
	return n
}

type parityLocal struct{}

func (parityLocal) ToBase(_ context.Context, issue int, _ string) landing.Checkout {
	return landing.Checkout{Issue: issue, State: landing.CheckoutKept}
}
func (parityLocal) RemoveWorktrees(context.Context, int) ([]string, error) { return nil, nil }
func (parityLocal) MoveBoard(context.Context, int, string) error           { return nil }
func (parityLocal) SyncBase(context.Context, int) error                    { return nil }
func (parityLocal) Missing(context.Context, int, string, []string, []string) ([]string, error) {
	return nil, nil
}

// parityCommon is a Git that only knows where the common directory is.
type parityCommon struct {
	landing.Git
	dir string
}

func (g parityCommon) CommonDir(context.Context) (string, error) { return g.dir, nil }

func parityWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Before a merge's first wait, v0.29.0 gives the issue's lease back with
// `_talos_lease release-own`. That refuses a live lease whose pid is neither the
// process's own nor TALOS_RUN_PID, TALOS_LEASE_PID included, and warns
// lease-release-failed. The session's lease has to survive the wait.
//
// v0.29.0 reaches this wait from `run`, which sets TALOS_RUN_PID. The case here
// is a consumer of the Go API that sets only Options.LeasePID.
func TestParitySessionLeaseSurvivesLandingWait(t *testing.T) {
	common := t.TempDir()
	// The parent of the test process is live and is not this process.
	other := os.Getppid()
	parityWrite(t, filepath.Join(common, "talos-queue-main.lock.d", "pid"), fmt.Sprintf("%d:held\n", other))
	now := time.Now().Unix()
	lease := fmt.Sprintf("issue=9 held=%d expires=%d pid=%d\n", now, now+1800, other)
	ledger := filepath.Join(common, "talos-lease.ledger")
	parityWrite(t, ledger, lease)

	stop := errors.New("end the wait")
	s, err := landing.New(landing.Options{
		Client:    &parityProvider{},
		Git:       parityCommon{dir: common},
		Workspace: parityLocal{},
		Approvals: parityLocal{},
		Config: func(key string) (any, bool) {
			return "main", key == "base_branch"
		},
		LeasePID: other,
		Sleep:    func(context.Context, landing.Pause) error { return stop },
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := s.AcquireBase(context.Background(), landing.LockRequest{PR: 12, Issue: 9, Retry: true})
	got.Lock.Release()
	if !errors.Is(err, stop) {
		t.Fatalf("the merge did not wait: state %d, %v", got.State, err)
	}
	if b, err := os.ReadFile(ledger); err != nil || string(b) != lease {
		t.Errorf("the session's lease was dropped: ledger %q, %v", b, err)
	}
	warned := false
	for _, w := range got.Warnings {
		warned = warned || w.Reason == "lease-release-failed" && w.Issue == 9
	}
	if !warned {
		t.Errorf("no lease-release-failed warning: %v", got.Warnings)
	}
}

// A record left by v0.29.0 is recovered from a linked worktree, with the base
// taken from origin/HEAD, on real Git objects. The head branch moved after the
// merge, so only the landed tree says whether the reviewed head is what landed.
// The record's scope is computed here by git itself, as the shell computes it.
func TestParityShellRecordRecoveryOnLocalGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	for _, c := range []struct {
		name  string
		extra bool
		want  landing.RecoveryState
	}{
		{"the reviewed head landed", false, landing.RecoveryDone},
		{"more than the reviewed head landed", true, landing.RecoveryUnverified},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE",
				"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT"} {
				t.Setenv(key, "") // restores the variable after the test
				if err := os.Unsetenv(key); err != nil {
					t.Fatal(err)
				}
			}
			for key, value := range map[string]string{
				"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
				"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.test",
				"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.test",
			} {
				t.Setenv(key, value)
			}

			dir := t.TempDir()
			origin, clone, linked := filepath.Join(dir, "origin.git"), filepath.Join(dir, "clone"), filepath.Join(dir, "linked")
			git := func(stdin string, args ...string) string {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-c", "core.hooksPath=" + os.DevNull}, args...)...)
				cmd.Dir = dir
				cmd.Stdin = strings.NewReader(stdin)
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("git %v: %v", args, err)
				}
				return strings.TrimSpace(string(out))
			}
			add := func(name string) {
				t.Helper()
				parityWrite(t, filepath.Join(clone, name), name+"\n")
				git("", "-C", clone, "add", name)
			}
			commit := func(message string) string {
				t.Helper()
				git("", "-C", clone, "commit", "-qm", message)
				return git("", "-C", clone, "rev-parse", "HEAD")
			}

			git("", "init", "-q", "--bare", origin)
			git("", "init", "-q", clone)
			git("", "-C", clone, "symbolic-ref", "HEAD", "refs/heads/release/1.x")
			git("", "-C", clone, "remote", "add", "origin", origin)
			add("a")
			commit("first")
			git("", "-C", clone, "push", "-q", "origin", "release/1.x")
			git("", "-C", clone, "remote", "set-head", "origin", "release/1.x")
			git("", "-C", clone, "checkout", "-qb", "topic")
			add("b")
			head := commit("reviewed")
			git("", "-C", clone, "checkout", "-q", "release/1.x")
			git("", "-C", clone, "merge", "-q", "--squash", "topic")
			if c.extra {
				add("unreviewed")
			}
			landed := commit("squash")
			git("", "-C", clone, "push", "-q", "origin", "release/1.x")
			git("", "-C", clone, "worktree", "add", "-q", "--detach", linked)

			// printf '%s\0' origin base provider repo tracker review | git hash-object --stdin
			url := git("", "-C", clone, "remote", "get-url", "origin")
			scope := git(url+"\x00release/1.x\x00github\x00\x00\x00\x00", "-C", clone, "hash-object", "--stdin")
			record := filepath.Join(clone, ".git", "talos", "landing-release_1.x")
			line := fmt.Sprintf("%s 12 9 %s - 3 9 %d -\n", scope, head, parityDeadPID)
			parityWrite(t, record, line)

			provider := &parityProvider{answers: map[string]string{
				"pr-head":         strings.Repeat("b", 40),
				"pr-state":        "merged",
				"pr-merge-commit": landed,
				"list-issues":     `[{"number":9,"labels":[]}]`,
				"pr-closes-issue": "closes",
				"read-comments":   `{"comments":[]}`,
				"current-user":    "bot",
				"list-prs":        "[]",
			}}
			s, err := landing.New(landing.Options{
				Client:    provider,
				Git:       landing.GitCLI{Dir: linked},
				Workspace: parityLocal{},
				Approvals: parityLocal{},
				Root:      linked,
				Config:    func(string) (any, bool) { return nil, false },
			})
			if err != nil {
				t.Fatal(err)
			}

			got, err := s.Recover(context.Background(), 0, false)
			if err != nil {
				t.Fatal(err)
			}
			if got.State != c.want {
				t.Fatalf("state %d (%s), want %d", got.State, got.Reason, c.want)
			}
			if n := provider.count("merge-pr"); n != 0 {
				t.Errorf("recovery sent %d merges", n)
			}
			after, err := os.ReadFile(record)
			switch c.want {
			case landing.RecoveryDone:
				if !errors.Is(err, os.ErrNotExist) || provider.count("close-issue") != 1 {
					t.Errorf("record %q, %v, calls %q", after, err, provider.calls)
				}
			default:
				if string(after) != line || provider.count("close-issue")+provider.count("comment-issue") != 0 {
					t.Errorf("record %q, %v, calls %q", after, err, provider.calls)
				}
			}
		})
	}
}

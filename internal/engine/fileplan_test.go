package engine_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/leases"
)

const planPolicy = `{"vcs":{"provider":"file","file":{"source":{"path":"plan.md"}}},"base_branch":"main"}`

// newPlan is a file plan whose checkout has a local origin, so that a return
// to the base can really be made. Nothing in it can reach a host.
func newPlan(t *testing.T, policy string) (offlineCheckout, *engine.Engine, *offlineTransport) {
	t.Helper()
	network := goOffline(t)
	c := newOfflineCheckout(t)
	c.publish(t, policy)
	c.git(t, "branch", "-q", "--set-upstream-to=origin/main", "main")
	c.write(t, filepath.Join(c.dir, "plan.md"), "- [ ] Greet <!-- id: 7 -->\n- [ ] Next <!-- id: 8 -->\n")
	return c, c.open(t), network
}

func (c offlineCheckout) write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (c offlineCheckout) open(t *testing.T) *engine.Engine {
	t.Helper()
	cfg, err := config.Load(t.Context(), c.dir, c.env)
	if err != nil || len(cfg.LoadErrors()) != 0 {
		t.Fatal(err, cfg.LoadErrors())
	}
	e, err := engine.Open(t.Context(), c.dir, c.env, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (c offlineCheckout) commit(t *testing.T, branch, file string) {
	t.Helper()
	c.git(t, "checkout", "-q", "-B", branch)
	c.write(t, filepath.Join(c.dir, file), file+"\n")
	c.git(t, "add", "--", file)
	c.git(t, "commit", "-qm", file)
}

func postMerge(t *testing.T, e *engine.Engine, req landing.ManualRequest) (int, string, string) {
	t.Helper()
	var out, diag bytes.Buffer
	code := e.PostMerge(t.Context(), req, &out, &diag)
	return code, out.String(), diag.String()
}

const planUnverified = `post_merge=done
warn reason=siblings-unlisted issue=7
warn reason=trust-unverified issue=7
warn reason=comments-unreadable issue=7
warn reason=closing-unverified issue=7 pr=9
recorded=no
`

func TestPlanPostMergeReturnsTheCheckout(t *testing.T) {
	for _, tc := range []struct {
		name   string
		landed bool
		want   string
		branch string
	}{
		{"landed", true, "checkout=returned\n", ""},
		// The scripts delete this branch with its only copy of the commit.
		{"not on the base", false, "warn reason=branch-left issue=7\ncheckout=returned\n", "feat/issue-7-greet\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, e, network := newPlan(t, planPolicy)
			c.commit(t, "feat/issue-7-greet", "greet")
			if tc.landed {
				c.git(t, "push", "-q", "origin", "HEAD:main")
				c.git(t, "fetch", "-q", "origin")
			}
			before, _ := os.ReadFile(filepath.Join(c.dir, "plan.md"))
			code, out, diag := postMerge(t, e, landing.ManualRequest{PR: 9, Issue: 7})
			if code != 0 || out != planUnverified+tc.want {
				t.Errorf("exit %d\n%s\n%s", code, out, diag)
			}
			if head := c.git(t, "symbolic-ref", "--short", "HEAD"); head != "main\n" {
				t.Errorf("checkout is on %q", head)
			}
			if left := c.git(t, "for-each-ref", "--format=%(refname:short)", "refs/heads/feat"); left != tc.branch {
				t.Errorf("branches left: %q", left)
			}
			// The item isn't closed on the word of a caller.
			if after, _ := os.ReadFile(filepath.Join(c.dir, "plan.md")); !bytes.Equal(before, after) {
				t.Errorf("plan changed:\n%s", after)
			}
			if held, err := lease(t, e).Check(7); err != nil || held.State != leases.StateFree {
				t.Errorf("lease left behind: %+v, %v", held, err)
			}
			c.nothingStarted(t)
			if got := network.requests(); len(got) != 0 {
				t.Errorf("a plan reached the network: %q", got)
			}
		})
	}
}

func lease(t *testing.T, e *engine.Engine) *leases.Store {
	t.Helper()
	store, err := e.LeaseStore()
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestPlanPostMergeWorktrees(t *testing.T) {
	c, e, _ := newPlan(t, planPolicy)
	for _, branch := range []string{"fix/issue-7-pushed", "fix/issue-7-local", "fix/issue-8-other"} {
		dir := filepath.Join(c.root, filepath.Base(branch))
		c.git(t, "worktree", "add", "-q", "-b", branch, dir)
		wt := c
		wt.dir = dir
		if branch != "fix/issue-7-pushed" {
			wt.commit(t, branch, "work")
		}
	}
	code, out, diag := postMerge(t, e, landing.ManualRequest{PR: 9, Issue: 7})
	if code != 0 || out != planUnverified+"checkout=synced\n" {
		t.Errorf("exit %d\n%s\n%s", code, out, diag)
	}
	for name, kept := range map[string]bool{"issue-7-pushed": false, "issue-7-local": true, "issue-8-other": true} {
		if _, err := os.Stat(filepath.Join(c.root, name)); (err == nil) != kept {
			t.Errorf("%s: kept is %v, want %v", name, err == nil, kept)
		}
	}
}

// Another run's lease covers the item's checkout and worktrees as well.
func TestPlanPostMergeRefusals(t *testing.T) {
	t.Run("leased", func(t *testing.T) {
		c, e, _ := newPlan(t, planPolicy)
		c.commit(t, "feat/issue-7-greet", "greet")
		other := leases.Options{Path: lease(t, e).Path(), Now: time.Now, LeasePID: os.Getppid(), OtherUsersLive: true}
		store, err := leases.Open(other)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Acquire(t.Context(), 7, nil); err != nil {
			t.Fatal(err)
		}
		code, out, _ := postMerge(t, e, landing.ManualRequest{PR: 9, Issue: 7})
		if code != 1 || out != "stop reason=lease-held\n" {
			t.Errorf("exit %d: %s", code, out)
		}
		if head := c.git(t, "symbolic-ref", "--short", "HEAD"); head != "feat/issue-7-greet\n" {
			t.Errorf("another run's checkout moved to %q", head)
		}
	})
	t.Run("busy base", func(t *testing.T) {
		_, e, _ := newPlan(t, planPolicy)
		lock, err := e.Landing.TryBase(t.Context())
		if err != nil || lock == nil {
			t.Fatal(lock, err)
		}
		defer lock.Release()
		if code, out, _ := postMerge(t, e, landing.ManualRequest{PR: 9, Issue: 7}); code != 1 || out != "stop reason=landing-pending\n" {
			t.Errorf("exit %d: %s", code, out)
		}
	})
	t.Run("handoff", func(t *testing.T) {
		_, e, _ := newPlan(t, planPolicy)
		if code, out, _ := postMerge(t, e, landing.ManualRequest{PR: 9, Issue: 7, Handoff: true}); code != 1 || out != "stop reason=handoff-unverified\n" {
			t.Errorf("exit %d: %s", code, out)
		}
	})
	t.Run("stage", func(t *testing.T) {
		c, _, _ := newPlan(t, planPolicy)
		c.env = append(c.env, "TALOS_ROLE=qa")
		if code, out, _ := postMerge(t, c.open(t), landing.ManualRequest{PR: 9, Issue: 7}); code != 1 || out != "stop reason=result-readonly\n" {
			t.Errorf("exit %d: %s", code, out)
		}
	})
}

// A plan lists no pull requests, so a sweep judges a worktree by its own state:
// what is dirty, local only or somebody's stays.
func TestPlanSweep(t *testing.T) {
	c, e, network := newPlan(t, planPolicy)
	c.git(t, "worktree", "add", "-q", "-b", "fix/issue-8-local", filepath.Join(c.root, "local"))
	wt := c
	wt.dir = filepath.Join(c.root, "local")
	wt.commit(t, "fix/issue-8-local", "work")
	c.git(t, "branch", "-q", "fix/issue-7-landed")
	c.git(t, "branch", "-q", "someone/else")
	var out, diag bytes.Buffer
	if code := e.Sweep(t.Context(), nil, &out, &diag); code != 0 {
		t.Errorf("exit %d", code)
	}
	want := "sweep=done\nworktree_sweep=talos:worktree-sweep removed=0 kept=1 freed=0K branches_deleted=1 branches=fix/issue-7-landed\n" +
		"warn reason=prs-unlisted\nwarn reason=trust-unverified issue=\nblocked_issues=0\nblocked_prs=0\n"
	if out.String() != want {
		t.Errorf("got:\n%swant:\n%s%s", &out, want, &diag)
	}
	if note := "note sweep=list-prs msg=file mode: list-prs not applicable in file mode\n"; diag.String() != note {
		t.Errorf("diagnostics: %q", &diag)
	}
	if left := c.git(t, "for-each-ref", "--format=%(refname:short)", "refs/heads"); left != "fix/issue-8-local\nmain\nsomeone/else\n" {
		t.Errorf("branches left: %q", left)
	}
	c.nothingStarted(t)
	if got := network.requests(); len(got) != 0 {
		t.Errorf("a plan reached the network: %q", got)
	}
}

func TestPlanQueueSaysWhyItHasNoState(t *testing.T) {
	_, e, _ := newPlan(t, planPolicy)
	for _, verb := range []string{"list", "status"} {
		var out, diag bytes.Buffer
		if code := e.Queue(t.Context(), []string{verb}, &out, &diag); code != 1 || out.String() != "stop reason=queue-state-unverified\n" ||
			diag.String() != "note gate=list-prs msg=file mode: list-prs not applicable in file mode\n" {
			t.Errorf("%s: exit %d, %q, %q", verb, code, &out, &diag)
		}
	}
}

// The configuration names the key. What was put there may be a secret.
func TestConfigNotesWithholdValues(t *testing.T) {
	c := newOfflineCheckout(t)
	c.publish(t, `{"vcs":{"provider":"file"},"base_branch":"main",
		"agents":{"effort":"hunter2 hunter2"},"limits":{"max_fix_attempts":"sideways","max_total_dispatches":-3},
		"pr":{"draft":{"password":"swordfish"}},"xoxb1234567890abcdefghijkl":{"a":1},"nested":{"note":"s3cret"}}`)
	cfg, err := config.Load(t.Context(), c.dir, c.env)
	if err != nil {
		t.Fatal(err)
	}
	notes := strings.Join(engine.ConfigNotes(cfg), "\n")
	for _, secret := range []string{"hunter2", "swordfish", "xoxb1234567890abcdefghijkl", "s3cret"} {
		if strings.Contains(notes, secret) {
			t.Errorf("%q is shown:\n%s", secret, notes)
		}
	}
	for _, want := range []string{
		"agents.effort must be one of low, medium, high, max -- got: <withheld> -- using default",
		"limits.max_fix_attempts must be a positive integer (attempts) -- got: 'sideways' -- using default",
		"-- got: -3 --", "unknown config key 'nested.note'", "unknown config key '<withheld>.a'",
	} {
		if !strings.Contains(notes, want) {
			t.Errorf("no %q in:\n%s", want, notes)
		}
	}
	for _, note := range engine.ConfigNotes(cfg) {
		if strings.ContainsAny(note, "\r\n") {
			t.Errorf("not one line: %q", note)
		}
	}
}

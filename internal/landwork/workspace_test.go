package landwork

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/lanes"
)

func TestHookPolicy(t *testing.T) {
	dir := t.TempDir()
	env := []string{"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=core.hooksPath", "GIT_CONFIG_VALUE_0=bad", "GIT_CONFIG_KEY_1=talos.test", "GIT_CONFIG_VALUE_1=kept"}
	read := func(key string, env []string) (string, error) {
		cmd := exec.Command("git", "config", "--get", key)
		cmd.Dir, cmd.Env = dir, lanes.GitEnv(env)
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	for key, want := range map[string]string{"core.hooksPath": os.DevNull, "talos.test": "kept"} {
		if got, err := read(key, env); err != nil || got != want {
			t.Fatalf("%s = %q, %v", key, got, err)
		}
	}
	if _, err := read("core.hooksPath", append(env, "GIT_CONFIG_COUNT=broken")); err == nil {
		t.Fatal("malformed Git environment accepted")
	}
}

// host answers the two reads that prove a pull request is still this one.
type host func(verb string, args []string) ([]byte, error)

func (h host) Do(_ context.Context, verb string, args []string, _ []byte) ([]byte, error) {
	return h(verb, args)
}

func sameRepository(r request) host {
	return func(verb string, args []string) ([]byte, error) {
		switch verb {
		case "list-prs":
			return []byte(fmt.Sprintf(`[{"number":%d,"headRefName":%q,"baseRefName":%q,"isCrossRepository":false}]`, r.Number, r.Branch, r.Base)), nil
		case "pr-head":
			return []byte(r.Head + "\n"), nil
		}
		return nil, fmt.Errorf("unexpected %s %v", verb, args)
	}
}

func syncPull(ctx context.Context, w *Workspace, r request, check func(context.Context, string) error) error {
	policy, err := Resolve(w.cfg, "", false, nil)
	if err != nil {
		return err
	}
	return w.sync(ctx, r, &policy, check, new(Receipt))
}

func TestSync(t *testing.T) {
	ctx := t.Context()
	dir, remote := t.TempDir(), t.TempDir()
	env := []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@local", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@local", "PIPELINE_BASE_BRANCH=main"}
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir, cmd.Env = dir, env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0700); err != nil {
			t.Fatal(err)
		}
	}
	run("init", "--bare", "--template=", remote)
	run("init", "--template=", "-b", "main")
	run("remote", "add", "origin", remote)
	write("CHANGELOG.md", "original\n")
	write("code", "original\n")
	run("add", ".")
	run("commit", "-m", "initial")
	run("checkout", "-b", "feature")
	write("CHANGELOG.md", "feature\noriginal\n")
	run("commit", "-am", "feature")
	head := run("rev-parse", "HEAD")
	run("checkout", "-b", "unsafe")
	write("code", "unreviewed\n")
	run("commit", "-am", "unsafe")
	unsafe := run("rev-parse", "HEAD")
	run("checkout", "main")
	write("CHANGELOG.md", "base\noriginal\n")
	write("code", "base\n")
	run("commit", "-am", "base")
	tip := run("rev-parse", "HEAD")
	run("push", "origin", "feature", "unsafe", "main")
	write("code", "staged\n")
	run("add", "code")
	write("code", "unstaged\n")
	write("draft", "untracked\n")
	write("pre-push", "#!/bin/sh\nexit 1\n")
	run("config", "core.hooksPath", dir)
	cfg, err := config.Load(ctx, dir, env)
	if err != nil {
		t.Fatal(err)
	}
	repo, err := lanes.Open(ctx, dir, lanes.Options{Env: lanes.GitEnv(env)})
	if err != nil {
		t.Fatal(err)
	}
	feature := request{Branch: "feature", Base: "main", Head: head, Tip: tip}
	for _, tc := range []struct {
		pr  request
		pin string
	}{
		{request{Branch: "unsafe", Base: "main", Head: unsafe, Tip: tip}, ""},
		{feature, "TALOS_SYNC_HEAD=" + tip},
		{feature, "TALOS_SYNC_BASE=" + head},
		{feature, "TALOS_SYNC_TREE=" + run("rev-parse", "HEAD^{tree}")},
	} {
		w := New(repo, cfg, nil, nil, append(env, tc.pin))
		w.client = sameRepository(tc.pr)
		if err := syncPull(ctx, w, tc.pr, nil); err == nil {
			t.Fatalf("unsafe push allowed: %+v", tc)
		}
		if got := run("--git-dir", remote, "rev-parse", "refs/heads/"+tc.pr.Branch); got != tc.pr.Head {
			t.Fatalf("remote changed to %s", got)
		}
	}
	w := New(repo, cfg, nil, nil, env)
	w.client = sameRepository(feature)
	if err := syncPull(ctx, w, feature, nil); err != nil {
		t.Fatal(err)
	}
	if got := run("--git-dir", remote, "show", "feature:CHANGELOG.md"); got != "feature\nbase\noriginal" {
		t.Fatalf("union: %q", got)
	}
	if got := run("--git-dir", remote, "show", "-s", "--format=%P", "feature"); got != head+" "+tip {
		t.Fatalf("parents: %q", got)
	}
	if run("rev-parse", "HEAD") != tip || run("rev-parse", "feature") != head || run("show", ":code") != "staged" {
		t.Fatal("local refs or index changed")
	}
	for file, want := range map[string]string{"code": "unstaged\n", "draft": "untracked\n"} {
		if got, err := os.ReadFile(filepath.Join(dir, file)); err != nil || string(got) != want {
			t.Fatalf("%s: %q, %v", file, got, err)
		}
	}
}

// TestSyncUsesTheFetchedBaseNotTheRecordedOne: GitHub's view-pr baseRefOid is
// the base commit the pull request recorded, still the old one after the base
// advanced. Sync goes by the base it fetched, refuses one that moved from the
// queue's (TALOS_SYNC_BASE), and GitLab and Azure compare baseRefOid as before.
func TestSyncUsesTheFetchedBaseNotTheRecordedOne(t *testing.T) {
	configs := map[string]string{
		"github":     `{"vcs":{"provider":"github"}}`,
		"github-api": `{"vcs":{"provider":"github-api"}}`,
		"gitlab":     `{"vcs":{"provider":"gitlab"}}`,
		"azure":      `{"vcs":{"provider":"azure","azure":{"org_url":"https://dev.example.test/acme/","project":"widget"}}}`,
	}
	for provider, text := range configs {
		t.Run(provider, func(t *testing.T) {
			ctx := t.Context()
			dir, remote, conf := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "talos.pipeline.json")
			if err := os.WriteFile(conf, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			env := []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
				"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@local", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@local",
				"PIPELINE_BASE_BRANCH=main", "PIPELINE_CONFIG=" + conf}
			run := func(args ...string) string {
				t.Helper()
				cmd := exec.CommandContext(ctx, "git", args...)
				cmd.Dir, cmd.Env = dir, env
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v: %s", args, err, out)
				}
				return strings.TrimSpace(string(out))
			}
			write := func(name, text string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			run("init", "--bare", "--template=", remote)
			run("init", "--template=", "-b", "main")
			run("remote", "add", "origin", remote)
			write("code", "original\n")
			run("add", ".")
			run("commit", "-m", "initial")
			old := run("rev-parse", "HEAD")
			run("checkout", "-b", "feature")
			write("feature.txt", "feature\n")
			run("add", ".")
			run("commit", "-m", "feature")
			head := run("rev-parse", "HEAD")
			run("checkout", "main")
			write("base.txt", "an earlier member merged\n")
			run("add", ".")
			run("commit", "-m", "base")
			tip := run("rev-parse", "HEAD")
			run("push", "origin", "feature", "main")
			cfg, err := config.Load(ctx, dir, env)
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := cfg.Text("vcs.provider"); got != provider {
				t.Fatalf("provider %q", got)
			}
			repo, err := lanes.Open(ctx, dir, lanes.Options{Env: lanes.GitEnv(env)})
			if err != nil {
				t.Fatal(err)
			}
			recorded := old
			same := sameRepository(request{Number: 7, Branch: "feature", Base: "main", Head: head})
			client := host(func(verb string, args []string) ([]byte, error) {
				if verb == "view-pr" {
					return []byte(fmt.Sprintf(`{"number":7,"headRefName":"feature","baseRefName":"main","headRefOid":%q,"baseRefOid":%q,"isCrossRepository":false}`,
						head, recorded)), nil
				}
				return same(verb, args)
			})
			sync := func(pin ...string) error {
				w := New(repo, cfg, nil, nil, append(slices.Clone(env), pin...))
				w.client = client
				policy, err := Resolve(cfg, "", false, nil)
				if err != nil {
					return err
				}
				_, err = w.Sync(ctx, 7, policy, nil)
				return err
			}
			remoteHead := func() string { return run("--git-dir", remote, "rev-parse", "refs/heads/feature") }
			if provider == "gitlab" || provider == "azure" {
				if err := sync(); err == nil || remoteHead() != head {
					t.Fatalf("synced despite a different baseRefOid: %v", err)
				}
				recorded = tip // the same sync goes through once it is the fetched base
				if err := sync(); err != nil {
					t.Fatal(err)
				}
				return
			}
			if err := sync("TALOS_SYNC_BASE=" + old); err == nil || remoteHead() != head {
				t.Fatalf("synced onto a base the queue did not expect: %v", err)
			}
			if err := sync(); err != nil {
				t.Fatalf("stale recorded base refused the sync: %v", err)
			}
			if got := run("--git-dir", remote, "show", "-s", "--format=%P", "feature"); got != head+" "+tip {
				t.Fatalf("parents: %q", got)
			}
		})
	}
}

func TestTimingConflict(t *testing.T) {
	got, err := timings([3][]byte{[]byte("1 old\n5 both\n"), []byte("3 new\n8 both\n"), []byte("9 old\n7 both\n")})
	if err != nil || string(got) != "7 both\n3 new\n" {
		t.Fatalf("timings: %q, %v", got, err)
	}
}

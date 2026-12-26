package engine_test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/router"
)

// offlineTransport refuses every request and remembers what was asked for.
type offlineTransport struct {
	mu   sync.Mutex
	seen []string
}

func (o *offlineTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.seen = append(o.seen, r.Method+" "+r.URL.Scheme+"://"+r.URL.Host+r.URL.Path)
	if r.Body != nil {
		r.Body.Close()
	}
	return nil, errors.New("offline test: network blocked")
}

func (o *offlineTransport) requests() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.seen)
}

// The tests using this must not be parallel: the transport is process-wide.
func goOffline(t *testing.T) *offlineTransport {
	t.Helper()
	old := http.DefaultTransport
	o := &offlineTransport{}
	http.DefaultTransport = o
	t.Cleanup(func() { http.DefaultTransport = old })
	return o
}

// offlineCheckout has no ambient HOME or credentials. Every agent and provider
// CLI that could be found first on PATH records that it was started.
type offlineCheckout struct {
	root, dir, started string
	env                []string
}

func newOfflineCheckout(t *testing.T) offlineCheckout {
	t.Helper()
	root := t.TempDir()
	c := offlineCheckout{root: root, dir: filepath.Join(root, "checkout"), started: filepath.Join(root, "started")}
	bin := filepath.Join(root, "bin")
	for _, dir := range []string{c.dir, bin, filepath.Join(root, "home"), filepath.Join(root, "tmp")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// talos is the harmless Program: never let Run default to the test binary.
	for _, name := range []string{"claude", "codex", "gemini", "agy", "pi", "gh", "glab", "az", "curl", "talos"} {
		script := "#!/bin/sh\necho " + name + " >> '" + c.started + "'\nexit 1\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	home := filepath.Join(root, "home")
	c.env = []string{
		"HOME=" + home, "TALOS_HOME=" + filepath.Join(home, ".talos"),
		"TMPDIR=" + filepath.Join(root, "tmp"),
		"PATH=" + bin + ":/usr/bin:/bin", "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=file",
		"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid",
	}
	return c
}

func (c offlineCheckout) git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "core.hooksPath=" + os.DevNull}, args...)...)
	cmd.Dir, cmd.Env = c.dir, c.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

// publish commits the policy and pushes it to a bare repository on this disk.
func (c offlineCheckout) publish(t *testing.T, policy string) {
	t.Helper()
	c.git(t, "init", "--quiet", "--template=", "--initial-branch=main")
	c.git(t, "init", "--quiet", "--bare", "--template=", "--initial-branch=main", "../origin.git")
	if err := os.WriteFile(filepath.Join(c.dir, "talos.pipeline.json"), []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	c.git(t, "add", "--", "talos.pipeline.json")
	c.git(t, "commit", "-qm", "fixture")
	c.git(t, "remote", "add", "origin", filepath.Join(c.root, "origin.git"))
	c.git(t, "push", "-q", "origin", "main")
}

func (c offlineCheckout) run(t *testing.T, opt engine.RunOptions) (engine.RunResult, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var stdout, stderr bytes.Buffer
	opt.Program = filepath.Join(c.root, "bin", "talos")
	opt.Stdout, opt.Stderr = &stdout, &stderr
	result := engine.Run(ctx, c.dir, slices.Clone(c.env), opt)
	if err := ctx.Err(); err != nil {
		t.Fatalf("Run did not stop on its own: %v", err)
	}
	return result, "stdout:\n" + stdout.String() + "stderr:\n" + stderr.String()
}

func (c offlineCheckout) nothingStarted(t *testing.T) {
	t.Helper()
	data, err := os.ReadFile(c.started)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("an agent, provider CLI or Program was started: %q, %v", data, err)
	}
}

// v0.29.0 seals the run's policy before any pass: a config that does not parse
// is config-unreadable there, never a fall back to the default agent and host.
func TestRunMalformedConfigNeitherDispatchesNorPublishes(t *testing.T) {
	for name, policy := range map[string]string{
		"truncated": `{"vcs":{"repo":"example/project"},`,
		"not a map": `["vcs"]`,
	} {
		t.Run(name, func(t *testing.T) {
			network := goOffline(t)
			c := newOfflineCheckout(t)
			c.publish(t, policy)
			c.env = append(c.env, "GITHUB_TOKEN=test-token")
			refs := func() string {
				return c.git(t, "for-each-ref") + c.git(t, "--git-dir=../origin.git", "for-each-ref")
			}
			before := refs()
			result, output := c.run(t, engine.RunOptions{Issue: 1, MaxIterations: 1})
			if result.Exit == 0 || !strings.Contains(result.Line, "reason=config-unreadable") {
				t.Errorf("result=%+v\n%s", result, output)
			}
			c.nothingStarted(t)
			if got := network.requests(); len(got) != 0 {
				t.Errorf("unreadable policy reached the network: %q", got)
			}
			if after := refs(); after != before {
				t.Errorf("refs changed:\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

// The v0.29.0 code driver cannot run vcs.provider file: there are no PRs to
// gate on. An explicit ready issue must not tempt it into a validator dispatch.
func TestRunFileModeDoesNotDispatch(t *testing.T) {
	for name, issue := range map[string]int{"queue": 0, "targeted": 1} {
		t.Run(name, func(t *testing.T) {
			network := goOffline(t)
			c := newOfflineCheckout(t)
			c.publish(t, `{"vcs":{"provider":"file"},"base_branch":"main"}`)
			result, output := c.run(t, engine.RunOptions{Issue: issue, MaxIterations: 1})
			if result.Exit == 0 || !strings.Contains(result.Line, "reason=") {
				t.Errorf("unsupported mode reported as a clean run: %+v\n%s", result, output)
			}
			c.nothingStarted(t)
			if got := network.requests(); len(got) != 0 {
				t.Errorf("file mode reached the network: %q", got)
			}
		})
	}
}

// These are refused by v0.29.0's argument checks with "stop reason=usage" and
// status 2, before a lane is claimed or any state is read.
func TestRunRefusesInvalidOptionsBeforeSideEffects(t *testing.T) {
	for _, tc := range []struct {
		name string
		opt  engine.RunOptions
	}{
		{"negative issue", engine.RunOptions{Issue: -1}},
		{"negative pass cap", engine.RunOptions{MaxIterations: -1}},
		{"missing lane directory", engine.RunOptions{Lane: "no-such-lane"}},
		{"refill without lane", engine.RunOptions{Refill: "1,2"}},
		{"refill with issue", engine.RunOptions{Lane: "auto", Refill: "1,2", Issue: 1}},
		{"refill with retry", engine.RunOptions{Lane: "auto", Refill: "1,2", WaitRetry: true}},
		{"duplicate refill", engine.RunOptions{Lane: "auto", Refill: "2,1,2"}},
		{"zero refill", engine.RunOptions{Lane: "auto", Refill: "0"}},
		{"trailing comma", engine.RunOptions{Lane: "auto", Refill: "1,"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			network := goOffline(t)
			c := newOfflineCheckout(t)
			c.publish(t, `{"vcs":{"repo":"example/project"},"base_branch":"main"}`)
			worktrees := c.git(t, "worktree", "list", "--porcelain")
			result, output := c.run(t, tc.opt)
			if result.Exit != 2 || !strings.Contains(result.Line, "reason=usage") || result.Passes != 0 {
				t.Errorf("result=%+v\n%s", result, output)
			}
			c.nothingStarted(t)
			if got := network.requests(); len(got) != 0 {
				t.Errorf("invalid options reached the network: %q", got)
			}
			if got := c.git(t, "worktree", "list", "--porcelain"); got != worktrees {
				t.Errorf("invalid options claimed a lane:\n%s", got)
			}
		})
	}
}

// A failed scoped collect is an error, never an empty (idle) state, and a
// cancelled one does not start reading.
func TestScopedCollectOfflineGitHub(t *testing.T) {
	network := goOffline(t)
	c := newOfflineCheckout(t) // deliberately not a Git checkout
	policy := `{"vcs":{"provider":"github","repo":"example/project"},"base_branch":"main","issues":{"claim":false}}`
	if err := os.WriteFile(filepath.Join(c.dir, "talos.pipeline.json"), []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	env := append(c.env, "GITHUB_TOKEN=test-token")
	cfg, err := config.Load(t.Context(), c.dir, env)
	if err != nil {
		t.Fatal(err)
	}
	e, err := engine.Open(t.Context(), c.dir, env, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := network.requests(); len(got) != 0 {
		t.Fatalf("Open reached the network: %q", got)
	}

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if state, err := e.Collect(cancelled, 7); state != nil || !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled collect: %+v, %v", state, err)
	}
	if got := network.requests(); len(got) != 0 {
		t.Fatalf("cancelled collect reached the network: %q", got)
	}

	ctx, stop := context.WithTimeout(t.Context(), time.Minute)
	defer stop()
	state, err := e.Collect(ctx, 7)
	if s := router.StopFor(err); state != nil || s == nil || s.Detail != "list-prs:failed" {
		t.Errorf("unread PR list: state=%+v err=%v", state, err)
	}
	got := network.requests()
	if len(got) == 0 {
		t.Fatal("the GitHub read did not go through the blocked transport")
	}
	for _, request := range got {
		if !strings.HasPrefix(request, "GET https://api.github.com/") && request != "POST https://api.github.com/graphql" {
			t.Errorf("unexpected request from a read: %s", request)
		}
	}
	c.nothingStarted(t)
}

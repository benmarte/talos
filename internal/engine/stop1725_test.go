package engine

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/leases"
)

// stopDeveloper is the offline agent with a developer that leaves an
// uncommitted file in its checkout and then hangs until it is stopped.
func stopDeveloper(t *testing.T) string {
	t.Helper()
	const done = "    git add greeting.txt\n" +
		"    git commit -qm 'Add the requested greeting'\n" +
		"    git push -q origin HEAD:refs/heads/feat/issue-7-greeting HEAD:refs/pull/19/head\n" +
		"    git rev-parse HEAD > \"$HOME/pr-19.head\"\n" +
		"    echo 'PR_OPENED: https://github.com/example/project/pull/19'\n"
	if !strings.Contains(offlineAgent, done) {
		t.Fatal("the offline agent changed; update this fixture")
	}
	return strings.Replace(offlineAgent, done, "    echo started > \"$HOME/dev-started\"\n    exec sleep 60\n", 1)
}

// #1725: a graceful stop (TERM to the driver, which only makes StopPending
// true) that arrives while the validator is working lets that stage finish
// and be recorded, and the run stops at the next dispatch (loop.go stopped)
// without starting the developer. The TERM is caught by Driver.Signals, so it
// does not end the test process.
func TestGracefulStopIsPickedUpAtTheNextDispatch(t *testing.T) {
	dir, env, git := processCheckout(t)
	home := filepath.Dir(dir)
	env = append(env, "TMPDIR="+home, "GH_TOKEN=offline-fixture", "TALOS_STAGE_RESULTS=1")
	agent := strings.Replace(stopDeveloper(t), "    echo 'CONFIRMED: greeting.txt is missing'\n", "    sleep 2\n    echo 'CONFIRMED: greeting.txt is missing'\n", 1)
	engineFile(t, home, "agent", agent)
	engineFile(t, dir, "talos.pipeline.json", `{
		"base_branch":"main", "vcs":{"provider":"github-api","repo":"example/project"},
		"board":{"enabled":false}, "pr":{"draft":false}, "spend":{"comment":false},
		"pipeline":{"stages":["validator","developer"]},
		"roles":{"pm":false,"qa":false,"docs":false,"security":false,"reviewer":false},
		"agents":{"runner":"custom","runner_cmd":"/bin/sh ~/agent"}
	}`)
	git("commit", "-qam", "Pin offline pipeline policy")
	origin := filepath.Join(home, "origin.git")
	git("init", "--bare", "-q", "--template=", "--initial-branch=main", origin)
	git("remote", "add", "origin", origin)
	git("push", "-qu", "origin", "main")
	host := &offlineGitHub{home: home, origin: origin, env: env, base: git("rev-parse", "HEAD")}
	previous := http.DefaultTransport
	http.DefaultTransport = host
	t.Cleanup(func() { http.DefaultTransport = previous })

	var out, log bytes.Buffer
	p := &runProcess{root: dir, since: time.Now(), opt: RunOptions{Issue: 7, MaxIterations: 4, Stdout: &out, Stderr: &log}}
	initial, reason := discoverRun(t.Context(), dir, env, p.warn)
	if reason != "" {
		t.Fatal(reason)
	}
	e, _, reason := p.seal(t.Context(), initial, dir, filepath.Join(dir, ".git", "talos"))
	if reason != "" {
		t.Fatalf("seal: %s: %s", reason, &log)
	}
	if claim := e.Claim(t.Context(), 7); !host.claimed {
		t.Fatalf("claim: %+v host=%v", claim, host.failure)
	}
	driver := &control.Driver{}
	ctx, restore := driver.Signals(t.Context())
	defer restore()
	go func() {
		for ctx.Err() == nil {
			if host.agentFile("stages") == "validator" {
				_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	got := runForeground(ctx, e, p.opt, driver)
	if host.failure != nil || host.agentFile("stages") != "validator" || host.agentFile("issue-7.label") != "pipeline:confirmed" {
		t.Fatalf("validator not finished alone: host=%v stages=%q run=%+v\n%s", host.failure, host.agentFile("stages"), got, &log)
	}
	if got.Line != "stop reason=stop-requested" || got.Exit != 0 || !driver.StopPending() {
		t.Fatalf("not a graceful stop at the dispatch: %+v pending=%t\n%s", got, driver.StopPending(), &log)
	}
}

// #1725: Stop now during a developer stage with uncommitted edits. The engine
// receives a context cancelled with control.ErrAborted (what a stop now gives
// the Signals context). The unfinished work is saved by saveWork under
// refs/talos/wip/7/developer, the run ends as aborted (exit 143, not as
// work-unsaved), and the checkpoint written at the end of the run records the
// work as kept, the value process.go sets End.Saved from.
func TestStopNowDuringDeveloperSavesWorkAndRecordsIt(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	dir, env, git := processCheckout(t)
	home := filepath.Dir(dir)
	env = append(env, "TMPDIR="+home, "GH_TOKEN=offline-fixture", "TALOS_STAGE_RESULTS=1")
	engineFile(t, home, "agent", stopDeveloper(t))
	engineFile(t, dir, "talos.pipeline.json", `{
		"base_branch":"main", "vcs":{"provider":"github-api","repo":"example/project"},
		"board":{"enabled":false}, "pr":{"draft":false}, "spend":{"comment":false},
		"pipeline":{"stages":["validator","developer"]},
		"roles":{"pm":false,"qa":false,"docs":false,"security":false,"reviewer":false},
		"agents":{"runner":"custom","runner_cmd":"/bin/sh ~/agent"}
	}`)
	git("commit", "-qam", "Pin offline pipeline policy")
	origin := filepath.Join(home, "origin.git")
	git("init", "--bare", "-q", "--template=", "--initial-branch=main", origin)
	git("remote", "add", "origin", origin)
	git("push", "-qu", "origin", "main")
	host := &offlineGitHub{home: home, origin: origin, env: env, base: git("rev-parse", "HEAD")}
	previous := http.DefaultTransport
	http.DefaultTransport = host
	t.Cleanup(func() { http.DefaultTransport = previous })

	var out, log bytes.Buffer
	p := &runProcess{root: dir, since: time.Now(), driver: &control.Driver{}, opt: RunOptions{Issue: 7, MaxIterations: 4, Stdout: &out, Stderr: &log}}
	initial, reason := discoverRun(ctx, dir, env, p.warn)
	if reason != "" {
		t.Fatal(reason)
	}
	state := filepath.Join(dir, ".git", "talos")
	e, _, reason := p.seal(ctx, initial, dir, state)
	if reason != "" {
		t.Fatalf("seal: %s: %s", reason, &log)
	}
	if claim := e.Claim(ctx, 7); !host.claimed {
		t.Fatalf("claim: %+v host=%v", claim, host.failure)
	}
	var err error
	if p.leases, err = leases.Open(leases.Options{Path: filepath.Join(state, "leases"), RunPID: os.Getpid(), Now: time.Now}); err != nil {
		t.Fatal(err)
	}
	p.beginHandoff(p.controlOptions(e, dir, state, ""))
	if p.hold, err = e.Lanes.TakeCheckout(ctx); err != nil {
		t.Fatal(err)
	}
	go func() { // the stop arrives while the developer is working
		for ctx.Err() == nil {
			if _, err := os.Stat(filepath.Join(home, "dev-started")); err == nil {
				cancel(control.ErrAborted)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	done := make(chan RunResult, 1)
	go func() { done <- runForeground(ctx, e, p.opt, nil) }()
	var got RunResult
	select {
	case got = <-done:
	case <-time.After(40 * time.Second):
		t.Fatal("the stop did not end the run")
	}
	got = interruptedRun(ctx, got)
	if host.failure != nil || host.agentFile("stages") != "validator\ndeveloper" {
		t.Fatalf("host=%v stages=%q run=%+v\n%s", host.failure, host.agentFile("stages"), got, &log)
	}
	if got.Exit != 143 || !strings.HasPrefix(got.Line, "stop reason=aborted") || strings.Contains(got.Line, "work-unsaved") {
		t.Fatalf("run did not end as an aborted stop with its work kept: %+v\n%s", got, &log)
	}
	refs := git("for-each-ref", "--format=%(refname)", "refs/talos/wip/7/")
	if refs != "refs/talos/wip/7/developer" {
		t.Fatalf("unfinished work not in the developer wip ref: %q\n%s", refs, &log)
	}
	if kept := git("show", "refs/talos/wip/7/developer:greeting.txt"); kept != "hello" {
		t.Fatalf("saved commit lacks the edit: %q", kept)
	}
	p.finish(context.WithoutCancel(ctx), e, got) // as Run calls it (process.go:278)
	if p.point.Kept != "1" || p.point.WIP == "unsaved" {
		t.Fatalf("end of run does not record the kept work: kept=%q wip=%q\n%s", p.point.Kept, p.point.WIP, &log)
	}
	t.Logf("engine log:\n%s", &log)
}

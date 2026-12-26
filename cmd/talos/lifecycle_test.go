package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/control"
)

const lifecycleTest = "-test.run=^TestRunLifecycle$"

// Only the isolated child publishes a run. It owns no provider, runner or
// credentials. Its watcher and every CLI invocation enter through main.
func publishLifecycleRun(t *testing.T, other string) {
	ctx := t.Context()
	state, err := control.StateDir(ctx, ".")
	if err != nil {
		t.Fatal(err)
	}
	// The other clone has a misleading claim with a genuine PID, group,
	// birth and Talos command line. Only this checkout owns the process.
	for _, dir := range []string{".", other} {
		s, err := control.StateDir(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		top, err := control.Worktree(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		hold, err := control.TakeCheckout(s, top)
		if err != nil {
			t.Fatal(err)
		}
		defer hold.Release()
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	since := time.Now().UnixNano()
	store := control.Store{Home: os.Getenv("TALOS_HOME")}
	d, err := store.Start(ctx, control.StartOptions{
		Issue: 37, Slug: "local/demo", StateDir: state, Since: since,
		Watcher: []string{exe, lifecycleTest, "--", "_watch"}, Program: []string{exe, "run"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Catch even a stray TERM that the driver would normally defer to a
	// stage boundary. Neither a foreign nor a graceful stop may send one.
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, syscall.SIGTERM, os.Interrupt)
	defer signal.Stop(interrupt)
	if err := d.Stage("reviewer", 37); err != nil {
		t.Fatal(err)
	}
	page := control.Handoff{Dir: state}
	if err := page.Put(control.Checkpoint{Since: since, Mode: "issue", Run: d.ID(), Issue: 37, Stage: "reviewer", PR: 42, WIP: "clean"}); err != nil {
		t.Fatal(err)
	}
	fmt.Println(d.ID())
	if sig := <-interrupt; sig != syscall.SIGTERM || !d.Aborted() {
		t.Fatalf("unexpected interrupt: %v", sig)
	}
	if err := d.Finish(control.End{ExitStatus: 1}); err != nil {
		t.Fatal(err)
	}
	if err := page.Close(os.Getpid(), since, "aborted"); err != nil {
		t.Fatal(err)
	}
}

func TestRunLifecycle(t *testing.T) {
	if len(os.Args) >= 4 && os.Args[1] == lifecycleTest && os.Args[2] == "--" {
		if len(os.Args) == 6 && os.Args[3] == "publish" && os.Args[4] == "run" {
			publishLifecycleRun(t, os.Args[5])
			return
		}
		os.Args = append(os.Args[:1], os.Args[3:]...)
		main()
		return
	}
	for _, target := range []string{"id", "checkout"} {
		t.Run(target, func(t *testing.T) { exerciseRunControls(t, target) })
	}
}

func exerciseRunControls(t *testing.T, target string) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	home, private := t.TempDir(), t.TempDir()
	env := []string{
		"HOME=" + home, "TALOS_HOME=" + private, "PATH=/usr/bin:/bin", "TMPDIR=" + home,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=file",
		"TALOS_STOP_GRACE_S=2", "GORACE=atexit_sleep_ms=0",
	}
	clone := func() string {
		t.Helper()
		dir := t.TempDir()
		for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", t.TempDir()}} {
			cmd := exec.CommandContext(ctx, "/usr/bin/git", args...)
			cmd.Dir, cmd.Env = dir, env
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %q: %v: %s", args, err, out)
			}
		}
		return dir
	}
	dir, other := clone(), clone()
	command := func(cwd string, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, exe, lifecycleTest, "--")
		cmd.Args = append(cmd.Args, args...)
		cmd.Dir, cmd.Env = cwd, env
		return cmd
	}
	cli := func(cwd string, args ...string) string {
		t.Helper()
		cmd := command(cwd, "run")
		cmd.Args = append(cmd.Args, args...)
		var diag bytes.Buffer
		cmd.Stderr = &diag
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("run %q: %v; stdout=%q stderr=%q", args, err, out, diag.String())
		}
		return string(out)
	}
	// No process outside this child session can receive a group interrupt.
	child := command(dir, "publish", "run", other)
	child.Args[0] = "talos"
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	pipe, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if child.ProcessState == nil {
			cancel()
			child.Wait()
		}
	}()
	line, err := bufio.NewReader(pipe).ReadString('\n')
	id := strings.TrimSpace(line)
	if err != nil || len(id) != 32 {
		t.Fatalf("publishing run: %q (%v)", line, err)
	}
	pid := child.Process.Pid
	if target == "id" {
		// A bad policy must not strand a live run or hide it from its owner.
		if err := os.WriteFile(filepath.Join(dir, "talos.pipeline.json"), []byte(`{"vcs":`), 0o600); err != nil {
			t.Fatal(err)
		}
		var rows []control.Record
		if got := cli(other, "--list"); json.Unmarshal([]byte(got), &rows) != nil || len(rows) != 1 || rows[0].ID != id || rows[0].PID != pid || rows[0].Status != "Running" {
			t.Fatalf("home-wide run list: %s", got)
		}
		if got := cli(other, "--handoff"); strings.Contains(got, id) {
			t.Fatalf("another clone exposed the run's handoff: %s", got)
		}
		if got := cli(dir, "--handoff"); !strings.Contains(got, id) || !strings.Contains(got, "Issue #37") || !strings.Contains(got, "stage reviewer, PR #42") {
			t.Fatalf("missing active checkpoint: %s", got)
		}
		if got := cli(other, "--stop", "--now"); got != fmt.Sprintf("stop reason=not-this-repo pid=%d\n", pid) {
			t.Fatalf("foreign checkout claimed the run: %q", got)
		}
		if got := cli(dir, "--stop", id); got != "Stop requested\n" {
			t.Fatalf("graceful stop: %q", got)
		}
		var row control.Record
		if got := cli(dir, "--status", id); json.Unmarshal([]byte(got), &row) != nil || row.ID != id || row.Status != "Stop requested" || row.Stage != "reviewer" || row.Issue != 37 || row.Result != "" {
			t.Fatalf("graceful stop did not leave the stage running: %s", got)
		}
		if got := cli(dir, "--stop", id, "--now"); got != "Stop requested\n" {
			t.Fatalf("escalating stop: %q", got)
		}
	} else {
		if got := cli(dir, "--stop"); got != "stop=requested\n" || !control.StopRequested(filepath.Join(dir, ".git", "talos"), 0) || control.StopRequested(filepath.Join(other, ".git", "talos"), 0) {
			t.Fatalf("stop was not scoped to this clone: %q", got)
		}
		if got := cli(dir, "--stop", "--now"); got != fmt.Sprintf("stop=aborted pid=%d\n", pid) {
			t.Fatalf("checkout stop: %q", got)
		}
	}
	if err := child.Wait(); err != nil {
		t.Fatalf("controlled process did not observe the interrupt: %v", err)
	}
	// The watcher finalizes the record after the process exits.
	store := control.Store{Home: private}
	for {
		r, err := store.Status(id)
		if err != nil || ctx.Err() != nil {
			t.Fatalf("waiting for final status: %s (%v, %v)", r.Status, err, ctx.Err())
		}
		if r.Status == control.StatusStopped {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	var ended control.Record
	if got := cli(dir, "--status", id); json.Unmarshal([]byte(got), &ended) != nil || ended.Status != "Stopped" || ended.Result != "aborted" {
		t.Fatalf("wrong final status: %s", got)
	}
	if got := cli(dir, "--logs", id); got != "admitted 37\nreviewer 37\naborted\n" {
		t.Fatalf("lifecycle log: %q", got)
	}
	if got := cli(dir, "--handoff"); !strings.Contains(got, "Stopped: aborted") || !strings.Contains(got, " run --issue 37") {
		t.Fatalf("missing recovery command: %s", got)
	}
}

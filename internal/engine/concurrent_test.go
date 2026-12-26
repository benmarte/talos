package engine

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/control"
)

// Each real driver needs its own process group and OS-level checkout identity.
// Pause only at a hosted read; no request leaves the isolated test child.
type heldRead struct {
	once   sync.Once
	cancel context.CancelCauseFunc
}

func (h *heldRead) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != "GET" {
		return nil, fmt.Errorf("unexpected %s", r.Method)
	}
	h.once.Do(func() {
		fmt.Println("reading")
		go func() { io.Copy(io.Discard, os.Stdin); h.cancel(control.ErrInterrupted) }()
	})
	<-r.Context().Done()
	return nil, r.Context().Err()
}

func TestConcurrentDriverAdmissions(t *testing.T) {
	if raw := os.Getenv("TALOS_TEST_HELD_READ"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		http.DefaultTransport = &heldRead{cancel: cancel}
		result := Run(ctx, ".", os.Environ(), RunOptions{Lane: "auto", Issue: n, MaxIterations: 1, Stderr: os.Stderr})
		fmt.Println(result.Line)
		if n == 3 {
			if result.Line != "stop action=wait reason=no-free-lane" || result.Exit != 0 {
				t.Fatal(result)
			}
		} else if result.Line != "stop reason=interrupted" || result.Exit != 130 {
			t.Fatal(result)
		}
		return
	}
	dir, env, git := processCheckout(t)
	engineFile(t, dir, "talos.pipeline.json", `{"base_branch":"main","vcs":{"provider":"github-api","repo":"example/project"},"agents":{"runner":"custom","runner_cmd":"/usr/bin/false"},"pr":{"draft":false},"run":{"max_lanes":2},"issues":{"max_parallel":2},"execution":{"isolation":"worktree"}}`)
	git("commit", "-qam", "Two isolated lanes")
	git("init", "--bare", "-q", "--template=", "--initial-branch=main", "../origin.git")
	git("remote", "add", "origin", filepath.Join(filepath.Dir(dir), "origin.git"))
	git("push", "-qu", "origin", "main")
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	start := func(n int) func() {
		t.Helper()
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestConcurrentDriverAdmissions$")
		cmd.Dir = dir
		cmd.Env = append(env, "GH_TOKEN=offline-fixture", "TMPDIR="+filepath.Dir(dir), "TALOS_TEST_HELD_READ="+strconv.Itoa(n), "GORACE=atexit_sleep_ms=0")
		var diag bytes.Buffer
		cmd.Stderr = &diag
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		input, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		reader := bufio.NewReader(out)
		finish := sync.OnceFunc(func() {
			input.Close()
			rest, _ := io.ReadAll(reader)
			if err := cmd.Wait(); err != nil {
				t.Errorf("driver %d: %v: %s %s", n, err, rest, &diag)
			}
		})
		t.Cleanup(finish)
		line, err := reader.ReadString('\n')
		expected := "reading\n"
		if n == 3 {
			expected = "stop action=wait reason=no-free-lane\n"
		}
		if err != nil || line != expected {
			finish()
			t.Fatalf("driver %d: %q (%v) %s", n, line, err, &diag)
		}
		return finish
	}
	one := start(1)
	two := start(2)
	homes := func() int { return strings.Count(git("worktree", "list", "--porcelain"), "worktree ") }
	if homes() != 3 {
		t.Fatal("concurrent drivers did not claim distinct homes")
	}
	start(3)()
	one()
	if homes() != 2 {
		t.Fatal("cancelled driver left a lane or removed its sibling")
	}
	replacement := start(4)
	if homes() != 3 {
		t.Fatal("released capacity not usable")
	}
	two()
	replacement()
	if homes() != 1 {
		t.Fatal("automatic home not released")
	}
}

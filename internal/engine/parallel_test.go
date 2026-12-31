package engine

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/runner"
)

func TestParallelReviewIdentityAndGuards(t *testing.T) {
	e := executionFixture(t, `{"runner":"custom","runner_cmd":"/bin/cat"}`, "")
	req := prompt.Request{Role: "reviewer", Draft: true, Shape: prompt.First, Issue: 2, PR: 3, ResultContext: "proof"}
	run := bookkeeping.StageRun{}
	if e.mayOverlap(req, run) {
		t.Fatal("overlap without opt-in")
	}
	e.Env = append(e.Env, "TALOS_PARALLEL_REVIEWS=1", "TALOS_STAGE_RESULTS=1")
	if !e.mayOverlap(req, run) {
		t.Fatal("eligible draft not considered for parallel review")
	}
	for _, extra := range []string{"TALOS_RESOURCE_SLOTS=", "TALOS_BUDGET_STRICT=1"} {
		prior := e.Env
		e.Env = append(e.Env, extra)
		if e.mayOverlap(req, run) {
			t.Fatal("bypassed " + extra)
		}
		e.Env = prior
	}
	x := Execution{Request: req, Dispatch: prompt.Dispatch{SHA: strings.Repeat("a", 40), Epoch: "epoch", ID: "1"}}
	y := x
	y.Dispatch.ID = "2"
	if !sameReview(x, y) {
		t.Fatal("fresh verification generated a new dispatch ID, not new inputs")
	}
	for _, modify := range []func(*Execution){func(x *Execution) { x.Request.PR++ }, func(x *Execution) { x.Request.Issue++ }, func(x *Execution) { x.Request.ResultContext = "new spec" }, func(x *Execution) { x.Dispatch.Epoch = "reset" }, func(x *Execution) { x.Dispatch.SHA = strings.Repeat("b", 40) }, func(x *Execution) { x.Request.Role = "security" }, func(x *Execution) { x.Request.ReviewKey = "another" }} {
		z := y
		modify(&z)
		if sameReview(x, z) {
			t.Fatal("stale speculative answer accepted")
		}
	}
}

func TestOnlyReadOnlyReviewInferenceOverlaps(t *testing.T) {
	e := executionFixture(t, `{"runner":"custom","runner_cmd":"/bin/cat"}`, ` ,"events":{"enabled":false},"map":{"enabled":false}`)
	bin := t.TempDir()
	fifo := filepath.Join(bin, "rendezvous")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	// Neither command can finish until its sibling starts. No sleep or
	// throughput assumptions; PATH is confined to the synthetic executable.
	fake := `#!/bin/sh
set -eu
case " $* " in *" --restricted --safe-mode "*" --tools Read,Grep,Glob "*) ;; *) exit 11 ;; esac
[ "$TALOS_RESULT_READONLY" = 1 ]
/bin/cat >/dev/null
if [ "$TALOS_ROLE" = reviewer ]; then echo go > "$SYNC"; else read -r go < "$SYNC"; fi
printf '{"result":"%s"}\n' "$TALOS_ROLE"
`
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var jobs []preparedReview
	for _, role := range []string{"reviewer", "security"} {
		pin := strings.Repeat("a", 40) + ":spec-" + strings.Repeat("b", 16) + ":" + strings.Repeat("c", 64) + ":" + strings.Repeat("d", 64)
		r := &runner.Runner{}
		r.Config.Agents.Runner = runner.Claude
		r.Config.Agents.Model = "opus"
		env := append(slices.Clone(e.Env), "PATH="+bin+":/usr/bin:/bin", "SYNC="+fifo, "TALOS_RESULT_READONLY=1", "TALOS_RESULT_CONTEXT="+pin)
		ask := runner.Request{Role: role, Issue: 7, NativeProgram: "/private/talos", Dir: e.Dir, Env: env, Driven: true, Parallel: &runner.Parallel{ReadOnly: true, ResultContext: pin}, CheckPolicy: func(ctx context.Context) error { return config.CheckRun(ctx, e.Dir, env) }}
		x := Execution{Request: prompt.Request{Issue: 7, Role: role, ResultContext: pin, PR: 19}}
		jobs = append(jobs, preparedReview{x, stagePlan{runner: r, ask: ask, env: env, dir: e.Dir, program: ask.NativeProgram, scripts: "/private/scripts", profile: []byte("Review the change."), rendered: &prompt.Result{Prompt: []byte("Review as " + role)}}})
	}
	answers := parallelJudgments(ctx, jobs, io.Discard, e)
	for i, a := range answers {
		if a.err != nil || strings.TrimSpace(string(a.x.Message)) != jobs[i].x.Request.Role {
			t.Fatalf("role %s: output %q, error %v, result %+v", jobs[i].x.Request.Role, a.x.Message, a.err, a.x.Result)
		}
	}
}

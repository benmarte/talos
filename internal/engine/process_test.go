package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/leases"
)

func TestRunInterruptBeforeClaimKeepsEntireList(t *testing.T) {
	for _, tc := range []struct {
		cause error
		exit  int
	}{
		{control.ErrInterrupted, 130},
		{control.ErrAborted, 143},
	} {
		ctx, cancel := context.WithCancelCause(t.Context())
		cancel(tc.cause)
		var stderr bytes.Buffer
		dir := t.TempDir()
		got := Run(ctx, dir, []string{"HOME=" + dir}, RunOptions{Lane: "auto", Refill: "31,5,7", Stderr: &stderr})
		if got.Exit != tc.exit || got.Passes != 0 || !strings.Contains(stderr.String(), "not-started=31,5,7") {
			t.Errorf("cancelled refill: %+v, %q", got, stderr.String())
		}
		if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
			t.Errorf("cancelled run left state: %v, %v", files, err)
		}
	}
}

func TestRunRefusesInheritedAuthority(t *testing.T) {
	dir := t.TempDir()
	for _, extra := range [][]string{{"TALOS_RUN_POLICY="}, {"TALOS_RUN_SEAL=stale"}, {"TALOS_RUN_BASE_BLOB="},
		{"TALOS_RUN_PROJECT=/other"}, {"TALOS_RUN_STARTED=old", "TALOS_RUN_PID=4"}} {
		if _, ok := runEnvironment(dir, extra); ok {
			t.Errorf("admitted an inherited or partial policy: %q", extra)
		}
	}
	input := []string{"TALOS_HOME=home", "PIPELINE_CONFIG=policy.json", "TALOS_RUN_QUEUE_CI=candidate",
		"TALOS_REVIEW_KEY=old", "TALOS_LEASE_PID=17", "TALOS_LANE_STOP=/other", "GIT_DIR=/other"}
	before := slices.Clone(input)
	env, ok := runEnvironment(dir, input)
	if !ok || !slices.Equal(input, before) || envValue(env, "TALOS_HOME") != filepath.Join(dir, "home") ||
		envValue(env, "PIPELINE_CONFIG") != filepath.Join(dir, "policy.json") {
		t.Fatal("run replaced the caller's environment or lost its paths")
	}
	for _, key := range []string{"TALOS_RUN_QUEUE_CI", "TALOS_REVIEW_KEY", "TALOS_LEASE_PID", "TALOS_LANE_STOP", "GIT_DIR"} {
		if envValue(env, key) != "" {
			t.Errorf("inherited %s", key)
		}
	}
}

func TestUserSecretRefusesUnsafeSources(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	engineFile(t, dir, ".env", "export MODEL_FROM_TOKEN='literal$(noop)'\r\nMODEL_FROM_TOKEN=other\nBAD=broken\tline\n")
	if got := userSecret(path, "MODEL_FROM_TOKEN"); got != "literal$(noop)" || userSecret(path, "BAD") != "" {
		t.Fatal("dotenv was interpreted, a duplicate overrode the first value, or a control byte survived")
	}
	linked := filepath.Join(t.TempDir(), ".env")
	if err := os.Symlink(path, linked); err != nil {
		t.Fatal(err)
	}
	if userSecret(linked, "MODEL_FROM_TOKEN") != "" {
		t.Fatal("followed a linked secret file")
	}
	if err := os.Chmod(path, 0640); err != nil {
		t.Fatal(err)
	}
	if userSecret(path, "MODEL_FROM_TOKEN") != "" {
		t.Fatal("accepted a group-readable credential")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	engineFile(t, dir, ".git", "gitdir: elsewhere\n")
	if userSecret(path, "MODEL_FROM_TOKEN") != "" {
		t.Fatal("used a checkout's credential file")
	}
}

// Local Git objects only. A remote-tracking ref gives handover a real proof
// that the checked-out commit is published, without a provider or credentials.
func processCheckout(t *testing.T) (string, []string, func(...string) string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "fixture")
	engineFile(t, dir, "talos.pipeline.json", `{"vcs":{"repo":"example/project"},"base_branch":"main","pr":{"draft":false}}`)
	env, ok := runEnvironment(dir, []string{
		"HOME=" + root, "TALOS_HOME=" + filepath.Join(root, "private"), "PATH=/usr/bin:/bin", "LC_ALL=C",
		"GIT_ALLOW_PROTOCOL=file", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid",
	})
	if !ok {
		t.Fatal("invalid fixture environment")
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir, cmd.Env = dir, env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "--template=", "--initial-branch=main")
	git("add", "talos.pipeline.json")
	git("commit", "-qm", "seed")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	return dir, env, git
}

func TestRunAutoAtCapacityPreservesWholeQueue(t *testing.T) {
	dir, env, git := processCheckout(t)
	// An existing automatic home belonging to another repository is not
	// ours to reuse, but it consumes the one configured creation slot.
	engineFile(t, dir, "talos.pipeline.json", `{"vcs":{"repo":"example/project"},"run":{"lanes_dir":"pool","max_lanes":1}}`)
	pool := filepath.Join(dir, "pool")
	other := filepath.Join(pool, "other")
	engineFile(t, other, ".talos-lane-auto", "")
	engineFile(t, other, ".talos-lane-home", "")
	git("-C", other, "init", "-q", "--template=", "--initial-branch=main")
	before := git("worktree", "list", "--porcelain")
	var notes bytes.Buffer
	r := Run(t.Context(), dir, env, RunOptions{Lane: "auto", Refill: "42,4", Stderr: &notes})
	if r.Exit != 0 || r.Line != "stop action=wait reason=no-free-lane" || r.Passes != 0 ||
		!strings.Contains(notes.String(), "not-started=42,4") {
		t.Fatalf("capacity refusal: %+v, %s", r, notes.String())
	}
	if after := git("worktree", "list", "--porcelain"); before != after {
		t.Fatalf("created a worktree past the cap: %s", after)
	}
	if _, err := os.Lstat(filepath.Join(other, ".talos-lane-claim")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("touched a foreign claim: %v", err)
	}
}

func TestAdmissionPinsCommittedBaseAndRejectsChangedDecision(t *testing.T) {
	dir, env, git := processCheckout(t)
	git("init", "--bare", "-q", "--template=", "--initial-branch=main", "../origin.git")
	git("remote", "add", "origin", filepath.Join(filepath.Dir(dir), "origin.git"))
	git("push", "-q", "origin", "main")
	want := git("rev-parse", "HEAD:talos.pipeline.json")
	engineFile(t, dir, "talos.pipeline.json", `{"vcs":{"repo":"example/project"},"base_branch":"main","pr":{"draft":true}}`)
	ctx := t.Context()
	p := &runProcess{since: time.Now(), opt: RunOptions{Stderr: io.Discard}}
	initial, reason := discoverRun(ctx, dir, env, p.warn)
	if reason != "" {
		t.Fatal(reason)
	}
	e, _, reason := p.seal(ctx, initial, dir, filepath.Join(dir, ".git", "talos"))
	if reason != "" {
		t.Fatal(reason)
	}
	if envValue(e.Env, "TALOS_RUN_PID") != strconv.Itoa(os.Getpid()) || envValue(e.Env, "TALOS_RUN_BASE_BLOB") != want ||
		envValue(e.Env, "TALOS_RUN_DRAFT") != "false" || decisionKey(e.Config, "pr.draft") != "false" {
		t.Fatal("the driver used the checkout instead of the committed base")
	}
	changed := append(slices.Clone(e.Env), "TALOS_RUN_DRAFT=true")
	if config.CheckRun(ctx, dir, changed) == nil || config.CheckRun(ctx, dir, e.Env) != nil {
		t.Fatal("the seal did not bind the effective draft decision")
	}
}

func TestRefillHandoverAndSharedCap(t *testing.T) {
	dir, env, _ := processCheckout(t)
	ctx := t.Context()
	var notes bytes.Buffer
	p := &runProcess{root: dir, since: time.Now(), driver: &control.Driver{},
		opt: RunOptions{Lane: dir, Refill: "31,5,7", MaxIterations: 2, Stderr: &notes}}
	if !p.prepare(false) {
		t.Fatal("refused the ordered refill")
	}
	initial, reason := discoverRun(ctx, dir, env, p.warn)
	if reason != "" {
		t.Fatal(reason)
	}
	var err error
	p.lane, err = initial.Lanes.ClaimLane(ctx, lanes.ClaimRequest{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer p.lane.Release(ctx)
	state, err := initial.Lanes.StateDir(ctx)
	if err != nil {
		t.Fatal(err)
	}
	e, _, reason := p.seal(ctx, initial, dir, state)
	if reason != "" {
		t.Fatal(reason)
	}
	p.leases, err = leases.Open(leases.Options{Path: filepath.Join(state, "leases"), RunPID: os.Getpid(), Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	p.beginHandoff(p.controlOptions(e, dir, state, ""))
	q := lanes.Refill{Current: p.pending[0], Rest: p.pending[1:]}
	park := RunResult{Line: "stop action=wait reason=owner issue=31", Issue: 31, Passes: 1}
	r := p.nextIssue(ctx, e, &q, 1, &park)
	if r.State != lanes.RefillParked || q.Current != 5 || !slices.Equal(q.Rest, []int{7}) {
		t.Fatalf("did not park and hand over in order: %+v, %v; %s", r, q, notes.String())
	}
	closed := RunResult{Line: "stop reason=issue-closed issue=5", Issue: 5, Passes: 1}
	r = p.nextIssue(ctx, e, &q, 2, &closed)
	p.reportRemaining()
	if r.State != "" || closed.Line != "stop reason=iterations-exhausted max=2" || !strings.Contains(notes.String(), "not-started=7") {
		t.Fatalf("refill outran its pass budget or lost the suffix: %+v, %+v; %s", r, closed, notes.String())
	}
	p.finish(ctx, e, closed)
	page, err := p.page.Show()
	if err != nil || !strings.Contains(page, "--refill 7") || strings.Contains(page, "--refill 5,7") {
		t.Fatalf("handoff would retry a settled issue: %v\n%s", err, page)
	}
}

func TestUncertainEndsDoNotRefill(t *testing.T) {
	for _, r := range []RunResult{
		{Line: "stop action=wait reason=owner issue=4", Exit: 1, Passes: 1},
		{Line: "stop queue verdict=merged checkout=failed", Passes: 1},
		{Line: "stop reason=work-unsaved issue=4", Exit: 1, Passes: 1},
		{Line: "stop action=wait reason=rate-limited", Passes: 1},
		{Line: "reason=dispatch-failed role=developer", Exit: 1, Passes: 1},
	} {
		p := &runProcess{pending: []int{4, 8}}
		q := lanes.Refill{Current: 4, Rest: p.pending[1:]}
		before := r
		got := p.nextIssue(t.Context(), nil, &q, 1, &r)
		if got.State != "" || q.Current != 4 || !slices.Equal(p.pending, []int{8}) || r != before {
			t.Errorf("ambiguous end moved the lane: %+v, %v, %+v", got, q, r)
		}
	}
}

func TestRefillStopsOnPolicyEditBeforeAnyPass(t *testing.T) {
	dir, env, _ := processCheckout(t)
	ctx := t.Context()
	p := &runProcess{since: time.Now(), driver: &control.Driver{}, pending: []int{9, 1}, opt: RunOptions{Stderr: io.Discard}}
	e, reason := discoverRun(ctx, dir, env, p.warn)
	if reason != "" {
		t.Fatal(reason)
	}
	e, _, reason = p.seal(ctx, e, dir, filepath.Join(dir, ".git", "talos"))
	if reason != "" {
		t.Fatal(reason)
	}
	engineFile(t, dir, "talos.pipeline.json", `{"hooks":{"pre_dispatch":"changed"}}`)
	got := p.refill(ctx, e)
	if got.Exit == 0 || got.Passes != 0 || got.Line != "stop reason=config-unreadable" || !slices.Equal(p.pending, []int{9, 1}) {
		t.Fatalf("edited policy reached a pass: %+v; remaining=%v", got, p.pending)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "talos", "runs")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("unexpected claim: %v", err)
	}
}

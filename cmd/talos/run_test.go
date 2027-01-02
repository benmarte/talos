package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/benmarte/talos/internal/criteria"
	"github.com/benmarte/talos/internal/leases"
	"github.com/benmarte/talos/internal/router"
)

func commandResult(t *testing.T, status int, want string, args ...string) {
	t.Helper()
	var out, diag bytes.Buffer
	if code := run(t.Context(), args, &out, &diag); code != status || out.String() != want {
		t.Fatalf("%q: code=%d stdout=%q stderr=%q, want %d %q", args, code, out.String(), diag.String(), status, want)
	}
}

func TestDriverControlsAndUsageDoNotDependOnProjectConfig(t *testing.T) {
	offlineProject(t, `{"vcs":`)
	t.Setenv("TALOS_RESULT_READONLY", "")
	commandResult(t, 0, "[]\n", "run", "--list")
	for _, args := range [][]string{
		{"run", "--issue", "0"}, {"run", "--max-iterations", "-1"}, {"run", "--max-iterations", "0"},
		{"run", "--detach"}, {"run", "--issue", "7", "--wait-retry", "--detach"},
		{"run", "--refill", "1,2"}, {"run", "--lane", "auto", "--refill", "2,3", "--issue", "9"},
		{"run", "--status"}, {"run", "--stop", "not-an-id"}, {"run", "--list", "--now"},
		{"next", "--issue"}, {"next", "7"}, {"claim", "+7"}, {"lease", "prune", "7"},
		{"queue"}, {"queue", "status", "run"}, {"queue", "unknown"},
		{"gate", "fix-round", "7", "developer", "--conflict"}, {"gate", "fix-round", "7", "qa", "--pr", "8", "--conflict"},
		{"gate", "fix-round", "7", "developer", "--pr", "0"}, {"gate", "fix-round", "7", "orchestrator"},
		{"done", "qa", "--issue", "7", "--verdict", "PASS", "--summary-file", "-"},
	} {
		commandResult(t, 2, "stop reason=usage\n", args...)
	}
	commandResult(t, 2, "stop reason=verdict-invalid\n", "done", "qa", "--issue", "7", "--pr", "1", "--verdict", "SKIP", "--summary-file", "-")
	for _, verb := range []string{"run", "lease", "claim", "next", "done", "criteria", "worktree", "sweep", "verify"} {
		if got := invoke(t, 0, verb, "--help"); !strings.Contains(got, "talos "+verb+" ") || strings.Contains(got, "_watch") {
			t.Fatalf("incorrect public help for %s", verb)
		}
	}
}

func TestAgentCannotLandThroughRawVCS(t *testing.T) {
	offlineProject(t, `{"vcs":`)
	t.Setenv("TALOS_DISPATCH_ID", "synthetic")
	for _, verb := range []string{"enqueue-pr", "merge-pr"} {
		invoke(t, 2, "vcs", verb, "9")
	}
}

func TestResultReadonlyRefusesWritesBeforeReadingInput(t *testing.T) {
	offlineProject(t, `{"vcs":`)
	t.Setenv("TALOS_RESULT_READONLY", "1")
	for _, args := range [][]string{
		{"run"}, {"run", "--stop", "--now"}, {"run", "--handoff"}, {"run", "--issue", "1", "--detach"},
		{"claim", "7"}, {"lease", "prune"}, {"next"}, {"gate", "fix-round", "1", "developer"},
		{"done", "qa", "--issue", "7", "--pr", "8", "--verdict", "PASS", "--summary-file", "-"},
		{"worktree", "remove", "1"}, {"sweep"}, {"post-merge", "19", "7"}, {"criteria", "qa-run", "1", "2"},
		{"queue", "run"},
		{"test-audit", "--file-issues"},
		{"criteria", "test-audit", "--file-issues"}, {"criteria", "red-check", "7"},
	} {
		commandResult(t, 1, "stop reason=result-readonly\n", args...)
	}
	commandResult(t, 0, "[]\n", "run", "--list")
}

func TestCanceledForegroundDoesNotStartAControlRecord(t *testing.T) {
	offlineProject(t, `{"vcs":{"provider":"file"}}`)
	t.Setenv("TALOS_RESULT_READONLY", "")
	t.Setenv("TALOS_DETACHED", "")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var out bytes.Buffer
	if code := run(ctx, []string{"run", "--issue", "31", "--max-iterations", "1"}, &out, io.Discard); code == 0 || out.String() != "stop reason=interrupted\n" {
		t.Fatalf("cancelled driver: %d %q", code, out.String())
	}
	if _, err := os.Lstat(filepath.Join(os.Getenv("TALOS_HOME"), "run-control")); !os.IsNotExist(err) {
		t.Fatalf("cancelled run touched controls: %v", err)
	}
}

func TestManualLeaseFenceAndExplicitClaim(t *testing.T) {
	dir := offlineProject(t, `{"vcs":{"provider":"file"},"issues":{"claim":false}}`)
	for _, key := range []string{"TALOS_RESULT_READONLY", "TALOS_LEASE_PID", "TALOS_RUN_PID", "TALOS_CLAIM_STATE", "TALOS_LEASE_TTL_S"} {
		t.Setenv(key, "")
	}
	t.Setenv("TALOS_NOW", "100")
	t.Setenv("TALOS_LEASE_RECLAIM_S", "10")
	for _, name := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(dir, ".git", name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	promptFile(t, dir, ".git/HEAD", "ref: refs/heads/main\n")
	const held = "issue=7 held=99 expires=160 pid=2147483648\n"
	path := promptFile(t, dir, filepath.Join(".git", leases.LedgerName), held+"issue=8 held=10 expires=99 pid=1234\n")
	commandResult(t, 0, "claim=off reason=disabled\n", "claim", "7")
	commandResult(t, 0, "pruned issue=8\n", "lease", "prune")
	summary := promptFile(t, dir, "summary", "stage answer")
	for _, args := range [][]string{
		{"gate", "fix-round", "7", "developer"},
		{"done", "qa", "--issue", "7", "--pr", "8", "--verdict", "PASS", "--summary-file", summary},
	} {
		commandResult(t, 1, "stop action=wait reason=lease retry_after_s=9\n", args...)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != held {
		t.Fatalf("manual command replaced another holder: %q, %v", data, err)
	}
}

func TestNextAndClaimAreSingleMachineAnswers(t *testing.T) {
	var out bytes.Buffer
	for _, tc := range []struct {
		stop router.Stop
		want string
	}{
		{router.Stop{Reason: router.StopContextBudget, Size: 71, Budget: 70}, "stop reason=context-budget size=71 budget=70\nresume=/talos:pipeline\n"},
		{router.Stop{Reason: router.StopDuplicatePR, Issue: 3, PRs: []int{5, 8}}, "stop reason=duplicate-pr issue=3 prs=5,8\n"},
	} {
		out.Reset()
		if code := writeNext(&out, router.Result{Stop: &tc.stop}); code != 0 || out.String() != tc.want {
			t.Fatalf("orderly stop: %d %q", code, out.String())
		}
	}
	for _, r := range []struct {
		a    router.Action
		want string
	}{
		{router.Action{Kind: router.Dispatch, Stage: router.StageAdversarial, Issue: 7, PR: 8}, "action=dispatch stage=adversarial pr=8 issue=7 ref=adversarial\n"},
		{router.Action{Kind: router.Wait, Reason: router.WaitDraft, PR: 8, Issue: 7}, "action=wait reason=draft pr=8 issue=7 ref=draft-order\n"},
	} {
		out.Reset()
		if code := writeNext(&out, router.Result{Action: r.a}); code != 0 || out.String() != r.want {
			t.Fatalf("route %d %q", code, out.String())
		}
	}
	out.Reset()
	if code := writeClaim(&out, leases.Claim{Outcome: leases.ClaimLost, Owner: "alice\nclaim=taken"}); code != 0 || out.String() != "claim=lost owner=alice\\x0aclaim=taken\n" {
		t.Fatalf("unescaped answer: %d %q", code, out.String())
	}
	out.Reset()
	if code := writeClaim(&out, leases.Claim{Outcome: leases.ClaimLost, Owner: "alice", Unknown: true}); code != 1 || out.String() != "stop reason=claim-unknown\n" {
		t.Fatalf("ambiguous write: %d %q", code, out.String())
	}
}

func TestCriteriaReadsOnlyNamedStdinAndPreservesRefusals(t *testing.T) {
	dir := offlineProject(t, `{"vcs":`)
	file := promptFile(t, dir, "spec", "- [ ] AC1 (test) works\n- [ ] AC2 (same) stays green\n")
	commandResult(t, 0, "AC1 test\nAC2 same\n", "criteria", "ids", file)
	in, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if _, err := w.WriteString(`{"body":""}`); err != nil {
		t.Fatal(err)
	}
	w.Close()
	var out, diag bytes.Buffer
	c := &criteria.Engine{}
	if code := runCriteria(t.Context(), c, []string{"spec-check", "-", "extra"}, in, &out, &diag); code != 2 || out.Len() != 0 {
		t.Fatalf("bad syntax: code %d, %q", code, out.String())
	}
	if code := runCriteria(t.Context(), c, []string{"spec-check", "--document"}, in, &out, &diag); code != 1 || !strings.HasPrefix(out.String(), "spec-check: refused criteria-missing:") {
		t.Fatalf("spec stdin consumed or refusal lost: code %d, %q", code, out.String())
	}
}

func TestQAResultsArePrivateSinglePublication(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := realDirectory(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const evidence = "AC1 FAIL flaky\nAC2 pass\n"
	file := filepath.Join(dir, "qa.7")
	if err := publishQAResults(root, file, evidence); err != nil {
		t.Fatal(err)
	}
	if err := publishQAResults(root, file, "PASS"); err == nil {
		t.Fatal("replaced an existing result")
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("unsafe permissions: %v %v", info, err)
	}
	if err := os.Symlink(file, filepath.Join(dir, "redirect")); err != nil {
		t.Fatal(err)
	}
	if err := publishQAResults(root, filepath.Join(dir, "redirect"), "PASS"); err == nil {
		t.Fatal("followed sidecar link")
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != evidence {
		t.Fatalf("altered evidence: %q %v", data, err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	if redirected, err := realDirectory(alias, t.TempDir()); err == nil {
		redirected.Close()
		t.Fatal("followed scratch directory symlink")
	}
}

func TestQAResultsPerCall(t *testing.T) {
	t.Run("AC1 an acknowledgement rerun publishes its own result", qaSecondCall)
}

func qaSecondCall(t *testing.T) {
	results := filepath.Join(t.TempDir(), "qa.results")
	if err := os.Mkdir(results, 0700); err != nil {
		t.Fatal(err)
	}
	c := &criteria.Engine{Dir: t.TempDir()}
	calls := 0
	runQA = func(_ context.Context, _ *criteria.Engine, req criteria.QARunRequest) criteria.QARun {
		calls++
		return criteria.QARun{Results: "AC1 run " + strconv.Itoa(calls) + " " + req.AckChanged + "\n"}
	}
	t.Cleanup(func() { runQA = func(ctx context.Context, c *criteria.Engine, req criteria.QARunRequest) criteria.QARun { return c.QARun(ctx, req) } })
	args := []string{"qa-run", "7", "8"}
	if r := qaWithResults(t.Context(), c, args, results); r.ExitCode != 0 {
		t.Fatalf("first call: %+v", r)
	}
	first, err := os.ReadFile(filepath.Join(results, "result.1"))
	if err != nil {
		t.Fatal(err)
	}
	if r := qaWithResults(t.Context(), c, append(args, "--ack-changed", "fixed a wrong assertion"), results); r.ExitCode != 0 || strings.Contains(r.Stderr, "unsafe") {
		t.Fatalf("AC1 second call refused: %+v", r)
	}
	second, err := os.ReadFile(filepath.Join(results, "result.2"))
	if err != nil || !strings.Contains(string(second), "fixed a wrong assertion") {
		t.Fatalf("AC1 second result: %q %v", second, err)
	}
	if again, _ := os.ReadFile(filepath.Join(results, "result.1")); string(again) != string(first) {
		t.Fatalf("AC1 first result changed: %q", again)
	}
}

func TestQASidecarOutsideCheckoutOnly(t *testing.T) {
	checkout := t.TempDir()
	dir := filepath.Join(checkout, "scratch")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "qa.7")
	c := &criteria.Engine{Dir: checkout}
	args := []string{"qa-run", "7", "8"}
	if r := qaWithResults(t.Context(), c, append(args, "--ack-changed", ""), path); r.ExitCode != criteria.ExitUsage {
		t.Fatalf("accepted empty acknowledgement: %+v", r)
	}
	if r := qaWithResults(t.Context(), c, args, path); r.ExitCode != criteria.ExitFail || !strings.Contains(r.Stderr, "unsafe") {
		t.Fatalf("accepted in-checkout results path: %+v", r)
	}
	promptFile(t, checkout, ".git", "gitdir: elsewhere\n")
	if root, err := realDirectory(dir, t.TempDir()); err == nil {
		root.Close()
		t.Fatal("accepted sidecar inside a linked worktree")
	}
}

func TestDoneSummaryRefusesFIFOAndLimitsUntrustedText(t *testing.T) {
	dir := t.TempDir()
	pipe := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(pipe, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readSummary(pipe, nil); err == nil {
		t.Fatal("a named pipe cannot be a summary file")
	}
	file := promptFile(t, dir, "answer", strings.Repeat("x", 65536)+"extra")
	if text, err := readSummary(file, nil); err != nil || len(text) != 65536 {
		t.Fatalf("summary: %d bytes, %v", len(text), err)
	}
}

func TestHardStopPreservesSuccessorLane(t *testing.T) {
	dir := t.TempDir()
	file := promptFile(t, dir, "lane.json", `{"pid":22,"worktree":"/lane"}`)
	if err := clearLaneRecord(dir, "lane.json", 21, "/lane"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatal("removed the next driver's lane")
	}
	if err := clearLaneRecord(dir, "lane.json", 22, "/lane"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("stopped driver's lane remained")
	}
}

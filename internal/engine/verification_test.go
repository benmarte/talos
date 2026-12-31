package engine

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/criteria"
	"github.com/benmarte/talos/internal/runner"
)

func verifyOutput(ctx context.Context, e *Engine, opt VerifyOptions) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := e.Verify(ctx, opt, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestVerificationIdentityAndObserversAtCheckoutRoot(t *testing.T) {
	dir, _, _ := processCheckout(t)
	sub := filepath.Join(dir, "nested")
	other := filepath.Join(dir, "worktree with spaces")
	engineFile(t, dir, ".talos/env", "TALOS_ISSUE_NUMBER=77\nTALOS_WORKTREE_PATH="+other)
	engineFile(t, other, ".talos/observers.env", "TRACE=wrong")
	engineFile(t, dir, ".talos/observers.env", "TRACE=$(touch injected)\nPATH=private-value\nBASH_ENV=private-value\nTALOS_ROLE=qa\n")
	engineFile(t, sub, ".talos/env", "malformed")
	e := openEngine(t, sub, `{"base_branch":"main","vcs":{"token_env":"CUSTOM_LOGIN"}}`, nil,
		"TALOS_ISSUE_NUMBER=1", "TALOS_WORKTREE_PATH=stale", "TALOS_ROLE=developer", "PIPELINE_BASE_BRANCH=release/X",
		"CUSTOM_LOGIN=private-value", "GH_TOKEN=private-value", "TALOS_QA_RESULTS=private-value")
	opt := VerifyOptions{Command: []string{"bash", "-c", `test -f .talos/env && printf '%s|%s|%s|%s|%s|%s' "$TALOS_ISSUE_NUMBER" "$TALOS_WORKTREE_PATH" "$TALOS_ROLE" "$TALOS_BASE_BRANCH" "$TRACE" "$CUSTOM_LOGIN$GH_TOKEN$TALOS_QA_RESULTS"`}}
	code, out, diag := verifyOutput(t.Context(), e, opt)
	if code != 0 || out != "77|"+other+"|developer|release/X|$(touch injected)|" || strings.Contains(diag, "private-value") ||
		!strings.Contains(diag, "ignoring unsafe observer variable PATH") || !strings.Contains(diag, "talos:verify issue=77 worktree="+other+"\n") {
		t.Fatalf("checkout identity or secret boundary: %d %q %q", code, out, diag)
	}
	opt.Worktree = "export only"
	code, out, _ = verifyOutput(t.Context(), e, opt)
	if code != 0 || out != "77|export only|developer|release/X|$(touch injected)|" {
		t.Fatalf("--worktree redirected cwd, observer source or config: %d %q", code, out)
	}
	if _, err := os.Stat(filepath.Join(sub, "injected")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("observer variable ran shell: %v", err)
	}
}

func TestVerificationMalformedIdentityNeverPartiallyTrusted(t *testing.T) {
	dir := t.TempDir()
	e := openEngine(t, dir, `{"vcs":{"provider":"file"}}`, nil, "TALOS_ISSUE_NUMBER=8", "TALOS_WORKTREE_PATH=ambient")
	opt := VerifyOptions{Command: []string{"bash", "-c", `printf '%s/%s' "$TALOS_ISSUE_NUMBER" "$TALOS_WORKTREE_PATH"`}}
	if code, out, _ := verifyOutput(t.Context(), e, opt); code != 0 || out != "8/ambient" {
		t.Fatalf("ambient identity: %d %q", code, out)
	}
	opt.Issue = "9"
	path := filepath.Join(dir, ".talos/env")
	for _, line := range []string{"TALOS_ISSUE_NUMBER=bad", "TALOS_WORKTREE_PATH=relative", "TALOS_WORKTREE_PATH=" + dir + "/missing", "export TOKEN=private-value", "TALOS_ISSUE_NUMBER=1; touch injected"} {
		engineFile(t, dir, ".talos/env", "TALOS_ISSUE_NUMBER=1\n"+line)
		code, out, diag := verifyOutput(t.Context(), e, opt)
		if code != 2 || out != "" || !strings.Contains(diag, path) || strings.Contains(diag, "private-value") {
			t.Fatalf("bad identity: %d %q %q", code, out, diag)
		}
	}
	outside := t.TempDir()
	engineFile(t, outside, "env", "TALOS_WORKTREE_PATH="+outside)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "env"), path); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := verifyOutput(t.Context(), e, opt); code != 2 || out != "" {
		t.Fatalf("read linked identity: %d %q", code, out)
	}
	opt.Worktree = "explicit"
	if code, out, _ := verifyOutput(t.Context(), e, opt); code != 0 || out != "9/explicit" {
		t.Fatalf("both flags must bypass the file: %d %q", code, out)
	}
}

func TestVerificationGuardsOnlyReadTrackedRegularFiles(t *testing.T) {
	dir, _, git := processCheckout(t)
	engineFile(t, dir, ".talos/env", "malformed")
	engineFile(t, dir, "tests/test-walk.sh", "for f in src/*.go; do :; done")
	engineFile(t, dir, "a_test.go", "go/parser")
	engineFile(t, dir, "b_test.go", "not a guard")
	engineFile(t, dir, "other.go", "go/ast")
	if err := os.Symlink("other.go", filepath.Join(dir, "link_test.go")); err != nil {
		t.Fatal(err)
	}
	git("add", "tests", "a_test.go", "b_test.go", "other.go", "link_test.go")
	engineFile(t, dir, "untracked_test.go", "go/parser")
	outside := t.TempDir()
	admission := filepath.Join(outside, "admission")
	e := openEngine(t, outside, `{"admission":{"verify_slots":1},"verify":["echo should-not-run"]}`, nil, "TALOS_ADMISSION_DIR="+admission)
	code, out, diag := verifyOutput(t.Context(), e, VerifyOptions{Guards: true, Worktree: dir})
	if code != 0 || out != "a_test.go\ntests/test-walk.sh\n" || diag != "" {
		t.Fatalf("guards: %d %q %q", code, out, diag)
	}
	if _, err := os.Stat(admission); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("guard discovery claimed admission: %v", err)
	}
}

func TestVerificationAllHoldsOneSlotAndStopsAtFailure(t *testing.T) {
	dir := t.TempDir()
	const policy = `{"vcs":{"provider":"file"},"verify":{"commands":["echo First:$TALOS_ADMISSION_HELD", "echo Second:$TALOS_BASE_BRANCH >&2; exit 7", "touch never"]},"admission":{"verify_slots":1}}`
	e := openEngine(t, dir, policy, nil, "TALOS_ROLE=qa", "TALOS_ADMISSION_DIR="+t.TempDir(), "TALOS_ADMISSION_WAIT_S=0")
	opt := VerifyOptions{All: true, Issue: "7", Base: "release/V2"}
	other, err := e.VerifySlot(t.Context(), "8", 1)
	if err != nil || other == nil {
		t.Fatalf("claim slot: %v", err)
	}
	code, out, diag := verifyOutput(t.Context(), e, opt)
	other.Release()
	if code != criteria.ExitNoSlot || out != "" || !strings.Contains(diag, "BLOCKED: environment: verify-slot") {
		t.Fatalf("unadmitted: %d %q %q", code, out, diag)
	}
	code, out, diag = verifyOutput(t.Context(), e, opt)
	if code != 7 || out != "First:verify\n" || !strings.HasSuffix(diag, "Second:release/V2\n") {
		t.Fatalf("configured commands: %d %q %q", code, out, diag)
	}
	if _, err := os.Stat(filepath.Join(dir, "never")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("executed after failure: %v", err)
	}
	slot, err := e.VerifySlot(t.Context(), "7", 1)
	if err != nil || slot == nil {
		t.Fatalf("failure leaked a slot: %v", err)
	}
	defer slot.Release()
	e.Env = append(e.Env, "TALOS_ADMISSION_HELD=verify")
	code, out, _ = verifyOutput(t.Context(), e, VerifyOptions{Command: []string{"bash", "-c", "echo nested:$TALOS_ADMISSION_HELD"}})
	if code != 0 || out != "nested:verify\n" {
		t.Fatalf("nested verify reclaimed its own slot: %d %q", code, out)
	}
}

func TestVerificationStalePolicyCannotRunCheckoutCommands(t *testing.T) {
	dir := t.TempDir()
	e := openEngine(t, dir, `{"vcs":{"provider":"file"},"verify":["touch never"]}`, nil)
	e.Env = append(e.Env, "TALOS_RUN_POLICY=invalid-policy", "TALOS_RUN_SEAL=private-seal")
	for _, opt := range []VerifyOptions{{All: true}, {Command: []string{"touch", "never"}}} {
		code, out, diag := verifyOutput(t.Context(), e, opt)
		if code != 1 || out != "" || strings.Contains(diag, "private-seal") {
			t.Fatalf("stale policy: %d %q %q", code, out, diag)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "never")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("executed with stale policy: %v", err)
	}
}

func TestVerificationUnavailableAdmissionStorage(t *testing.T) {
	dir := t.TempDir()
	engineFile(t, dir, "regular", "not a directory")
	const policy = `{"vcs":{"provider":"file"},"admission":{"verify_slots":1}}`
	e := openEngine(t, dir, policy, nil, "TALOS_ADMISSION_DIR="+filepath.Join(dir, "regular", "slots"))
	opt := VerifyOptions{Command: []string{"bash", "-c", "echo $TALOS_ADMISSION_HELD"}}
	code, out, diag := verifyOutput(t.Context(), e, opt)
	if code != 0 || out != "verify\n" || strings.Count(diag, "admission unavailable") != 1 {
		t.Fatalf("unusable directory: %d %q %q", code, out, diag)
	}
	e.Env = append(e.Env, "TALOS_RUN_PID=invalid")
	if code, out, _ := verifyOutput(t.Context(), e, opt); code != criteria.ExitNoSlot || out != "" {
		t.Fatalf("invalid admission identity bypassed slot policy: %d %q", code, out)
	}
}

type cancelOnVerifyOutput struct{ cancel context.CancelFunc }

func (w cancelOnVerifyOutput) Write(p []byte) (int, error) {
	if len(p) != 0 {
		w.cancel()
	}
	return len(p), nil
}

func TestVerificationInterruptedBetweenCommands(t *testing.T) {
	dir := t.TempDir()
	e := openEngine(t, dir, `{"vcs":{"provider":"file"},"verify":{"commands":["echo one","touch never"],"teardown":["echo down >> cleanup"]}}`, nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var diag bytes.Buffer
	code := e.Verify(ctx, VerifyOptions{}, cancelOnVerifyOutput{cancel}, &diag)
	if code != 130 {
		t.Fatalf("interrupted: %d %q", code, diag.String())
	}
	if content, err := os.ReadFile(filepath.Join(dir, "cleanup")); err != nil || string(content) != "down\n" {
		t.Fatalf("cleanup should run once: %q %v", content, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "never")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("executed after interruption: %v", err)
	}
}

func TestVerificationTimeoutTearsDownWithoutExposingCommand(t *testing.T) {
	dir := t.TempDir()
	e := openEngine(t, dir, `{"vcs":{"provider":"file"},"verify":{"timeout_ms":300,"commands":["echo partial; exec sleep 20", "touch never"],"teardown":["echo private-value; exit 3", "echo $TALOS_ISSUE_NUMBER:$TALOS_ADMISSION_HELD > cleanup"]}}`, nil)
	opt := VerifyOptions{Issue: "12"}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if code, _, _ := verifyOutput(ctx, e, opt); code != 130 {
		t.Fatalf("cancelled before start: %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "cleanup")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("teardown ran without a command: %v", err)
	}
	code, out, diag := verifyOutput(t.Context(), e, opt)
	if code != runner.ExitTimeout || out != "" || strings.Contains(diag, "private-value") || !strings.Contains(diag, "verify.teardown: command 1 exited 3") {
		t.Fatalf("timeout: %d %q %q", code, out, diag)
	}
	if content, err := os.ReadFile(filepath.Join(dir, "cleanup")); err != nil || string(content) != "12:verify\n" {
		t.Fatalf("teardown stopped early or lost identity: %q %v", content, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "never")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("executed after timeout: %v", err)
	}
}

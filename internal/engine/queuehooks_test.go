package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/queue"
)

func TestQueueCommandsUseOnlyTheCutAndPinnedCommand(t *testing.T) {
	const precheck = `[[ "$PWD" -ef "$TALOS_WORKTREE_PATH" && ! -e "$HOME/private" && -z "$CUSTOM_LOGIN$GH_TOKEN$GIT_DIR$TALOS_QA_RESULTS$OBSERVED" ]] || exit 9
if [[ -f slow ]]; then exec sleep 5; fi
echo first; echo last >&2; exit 124`
	const generate = `[[ -f fail ]] && { echo private-output >&2; exit 2; }; printf generated > result`
	policy := fmt.Sprintf(`{"vcs":{"token_env":"CUSTOM_LOGIN"},"merge":{"queue_precheck":%q,"generate_command":%q}}`, precheck, generate)
	e, _ := leaseEngine(t, policy, "CUSTOM_LOGIN=private", "GH_TOKEN=private", "TALOS_QA_RESULTS=private")
	engineFile(t, e.Dir, "private", "driver home")
	cut := t.TempDir()
	engineFile(t, cut, ".talos/observers.env", "OBSERVED=from-cut\n")
	engineFile(t, cut, "talos.pipeline.json", `{"merge":{"queue_precheck":"exit 0"}}`)
	var opt queue.Options
	e.bindQueue(&opt)
	req := queue.PrecheckRequest{Dir: cut, Command: precheck, Timeout: time.Second}
	out, err := opt.Precheck(t.Context(), req)
	if err != nil || out.TimedOut || out.ExitCode != 124 || string(out.Output) != "first\nlast\n" {
		t.Fatalf("precheck lost status or leaked driver state: %+v %v", out, err)
	}
	engineFile(t, cut, "slow", "")
	req.Timeout = 30 * time.Millisecond
	if out, err := opt.Precheck(t.Context(), req); err != nil || !out.TimedOut {
		t.Fatalf("timeout could blame the candidate: %+v %v", out, err)
	}
	gen := queue.GenerateRequest{Dir: cut, Command: generate, Timeout: time.Second}
	if err := opt.Generate(t.Context(), gen); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(cut, "result")); err != nil || string(got) != "generated" {
		t.Fatalf("generator missed the cut: %q %v", got, err)
	}
	engineFile(t, cut, "fail", "")
	if err := opt.Generate(t.Context(), gen); err == nil || strings.Contains(err.Error(), "private-output") {
		t.Fatalf("generator failure not kept private: %v", err)
	}
	gen.Command = "touch injected"
	if err := opt.Generate(t.Context(), gen); err == nil {
		t.Fatal("accepted a command outside checkout policy")
	}
	if _, err := os.Stat(filepath.Join(cut, "injected")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("ran a command outside checkout policy")
	}
}

func TestQueuePolicyDistinguishesIssueApprovalAndFileAllowlist(t *testing.T) {
	const policy = `{"pipeline":{"stages":["qa","reviewer"]},"merge":{"forbidden_files":["*.private"],"forbidden_files_allow":["sample.private"]}}`
	e, _ := leaseEngine(t, policy)
	var opt queue.Options
	e.bindQueue(&opt)
	missing, err := opt.Approvals(t.Context(), queue.ApprovalRequest{PR: 7, Head: strings.Repeat("a", 40),
		PRLabels: []string{"qa:pass"}, Labels: []string{"qa:pass", "review:approved"}})
	if err != nil || !slices.Equal(missing, []string{"review:approved"}) {
		t.Fatalf("issue label approved a queued PR: %v %v", missing, err)
	}
	deny, err := opt.ForbiddenPatterns(t.Context())
	if err != nil || !slices.Contains(deny, "*.private") || !slices.Contains(deny, "*.pem") || slices.Contains(deny, "sample.private") {
		t.Fatalf("unsafe mechanical merge policy: %v %v", deny, err)
	}
}

func TestQueueProtectionNoteOnlyOnceBeforeBusyBase(t *testing.T) {
	e := sweepEngine(t, `{"base_branch":"main","merge":{"queue":"talos","queue_ci":"candidate","queue_timeout_s":30}}`,
		nextClient(func(verb string, _ []string, _ []byte) ([]byte, error) {
			t.Fatalf("re-probed a pinned decision: %s", verb)
			return nil, nil
		}), "TALOS_RUN_QUEUE_CI=pr", "TALOS_RUN_QUEUE_CI_NOTE=main")
	lock, err := e.Landing.TryBase(t.Context())
	if err != nil || lock == nil {
		t.Fatalf("lock: %v", err)
	}
	defer lock.Release()
	q, err := e.newQueue(t.Context(), "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := q.Run(t.Context())
	if err != nil || res.Reason != "queue-busy" || strings.Count(res.Output(), "note reason=queue-ci-protected base=main") != 1 {
		t.Fatalf("lost or repeated the protection decision: %q %v", res.Output(), err)
	}
}

func TestQueueEnqueueHonorsHeldHeadAndRecordsOneGateDecision(t *testing.T) {
	const policy = `{"base_branch":"main","merge":{"queue":"talos"},"hooks":{"post_stage":"cat >> hooks.jsonl"}}`
	writes := 0
	comments := `{"comments":[]}`
	e := sweepEngine(t, policy, nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
		switch verb {
		case "current-user":
			return []byte("owner"), nil
		case "read-comments":
			return []byte(comments), nil
		case "list-prs":
			return []byte(`[]`), nil
		case "upsert-pr-comment":
			writes++
			comments = fmt.Sprintf(`{"comments":[{"author":{"login":"owner"},"body":%q}]}`, string(body)+"\n<!-- talos:queue -->")
			return []byte("comment=created"), nil
		}
		t.Fatalf("unexpected provider request: %s %v", verb, args)
		return nil, nil
	}))
	// Neither ambient Git discovery nor a different executable search path
	// may hide an unconfirmed landing in the caller's own repository.
	t.Setenv("GIT_DIR", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	ctx := t.Context()
	req := queue.EnqueueRequest{PR: 12, Issue: 9, Head: strings.Repeat("a", 40)}
	engineFile(t, e.Dir, ".git/talos/queue-unconfirmed-main", "12 "+req.Head+" -\n")
	q, err := e.newQueue(ctx, "candidate", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := q.Enqueue(ctx, req); err != nil || res.Reason != "queue-state-unverified" || writes != 0 {
		t.Fatalf("ignored held landing: %+v %v", res, err)
	}
	req.Head = strings.Repeat("b", 40)
	bad, err := e.newQueue(ctx, "invalid", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bad.Enqueue(ctx, req); err == nil || writes != 0 {
		t.Fatal("invalid gate published a marker")
	}
	for range 2 {
		if res, err := q.Enqueue(ctx, req); err != nil || res.Reason != "queued" || writes != 1 {
			t.Fatalf("enqueue not idempotent: %+v %v writes=%d", res, err, writes)
		}
	}
	for _, path := range []string{".git/talos/events.jsonl", "hooks.jsonl"} {
		data, err := os.ReadFile(filepath.Join(e.Dir, path))
		var event map[string]any
		if err != nil || json.Unmarshal(data, &event) != nil || event["event"] != "queue_enqueue" || event["ci"] != "candidate" || event["sha"] != req.Head || event["duration_s"] != nil {
			t.Fatalf("expected one enqueue with the gate's CI in %s: %s %v", path, data, err)
		}
	}
}

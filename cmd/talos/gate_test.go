package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/landing"
	"github.com/benmarte/talos/internal/review"
)

const gatePin = "0123456789abcdef0123456789abcdef01234567"

// The landing service is real. Its only external inputs are a temporary common
// dir and a synthetic provider that rejects any unexpected verb, including merge.
type gateHost struct {
	landing.Git
	landing.Workspace
	t       *testing.T
	dir     string
	engine  *engine.Engine
	calls   []string
	answers map[string]string
	fail    map[string]error
	missing []string
	body    string
}

func newGateHost(t *testing.T, policy string) *gateHost {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "talos.pipeline.json"), []byte(policy), 0600); err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + dir, "PATH=" + dir, "PIPELINE_BASE_BRANCH=main"}
	cfg, err := config.Load(t.Context(), dir, env)
	if err != nil {
		t.Fatal(err)
	}
	h := &gateHost{t: t, dir: dir, answers: map[string]string{
		"view-pr": `{"baseRefName":"main","labels":[]}`, "view-issue": `{"labels":[]}`,
		"pr-head": gatePin, "pr-is-draft": "ready", "pr-ci-runs": "3", "current-user": "bot", "auto-merge-allowed": "allowed",
		"list-prs": `[]`, "read-comments": `{"comments":[]}`, "upsert-pr-comment": "upserted pr=9 comment=created",
		"enqueue-pr": "Queued PR #9",
	}, fail: map[string]error{"pr-is-draft": &review.ExitError{Code: 1}}}
	gate, err := review.NewGate(review.Options{Client: h, Config: cfg.Get})
	if err != nil {
		t.Fatal(err)
	}
	s, err := landing.New(landing.Options{Client: h, Config: cfg.Get, Git: h, Workspace: h, Approvals: h, ProviderLocks: true})
	if err != nil {
		t.Fatal(err)
	}
	h.engine = &engine.Engine{Dir: dir, Env: env, Config: cfg, Gate: gate, Landing: s, Base: "main"}
	return h
}

func (h *gateHost) CommonDir(context.Context) (string, error) { return h.dir, nil }

func (h *gateHost) Missing(context.Context, int, string, []string, []string) ([]string, error) {
	return h.missing, nil
}

func (h *gateHost) Do(ctx context.Context, verb string, args []string, body []byte) ([]byte, error) {
	h.t.Helper()
	if _, ok := landing.SnapshotFrom(ctx); ok {
		h.t.Fatal("gate dispatched a guarded merge")
	}
	h.calls = append(h.calls, strings.TrimSpace(verb+" "+strings.Join(args, " ")))
	switch verb {
	case "view-pr", "view-issue", "pr-head", "pr-is-draft", "check-approval-sha", "check-pr-files", "check-closing-keyword",
		"batch-members", "conflict-files", "pr-checks-required", "pr-mergeable", "pr-behind", "pr-ci-runs", "current-user", "auto-merge-allowed",
		"read-comments", "list-prs", "enqueue-pr", "rerun-ci", "draft-pr", "label-pr":
	case "post-approval":
		if h.fail[verb] == nil {
			h.missing = nil
		}
	case "upsert-pr-comment", "comment-pr":
		h.body = string(body)
	default:
		h.t.Fatalf("unexpected provider call %q", verb)
	}
	return []byte(h.answers[verb]), h.fail[verb]
}

func (h *gateHost) check(code int, want string, args ...string) {
	h.t.Helper()
	var out, diag bytes.Buffer
	req, ok := mergeArgs(args)
	if !ok {
		h.t.Fatalf("invalid gate request: %q", args)
	}
	if got := runMergeGate(h.t.Context(), h.engine, req, &out, &diag); got != code || out.String() != want {
		h.t.Fatalf("%q: exit=%d stdout=%q stderr=%q calls=%q", args, got, out.String(), diag.String(), h.calls)
	}
}

func TestMergeGateArgumentsBeforeProvider(t *testing.T) {
	offlineProject(t, `{"vcs":`)
	for _, args := range [][]string{nil, {"1"}, {"+1", "2"}, {"1", "-1"}, {"0", "1"}, {"1", "2", "--head"},
		{"1", "2", "--head", ""}, {"1", "2", "--head", strings.ToUpper(gatePin)}, {"1", "2", "--head", gatePin, "--merge"}} {
		commandResult(t, 2, "stop reason=usage\n", append([]string{"gate", "merge"}, args...)...)
	}
	h := newGateHost(t, `{}`)
	h.engine.Landing = nil
	h.check(1, "stop reason=state-unavailable\n", "1", "2")
}

func TestMergeGateRecoversOnceAndRechecksBoundHead(t *testing.T) {
	h := newGateHost(t, `{"pr":{"draft":false}}`)
	h.engine.Env = append(h.engine.Env, "TALOS_RUN_POLICY=pinned", "TALOS_RUN_DRAFT=true")
	h.missing = []string{"qa:pass"}
	h.answers["check-approval-sha"] = "evidence role=qa label=qa:pass state=lost"
	h.check(0, "verdict=merge\nrecovered=qa\nci_runs=3\n", "9", "42")
	if strings.Count(strings.Join(h.calls, "\n"), "pr-head 9") != 1 || !slices.Contains(h.calls, "post-approval 9 qa --recover-only") ||
		!slices.Contains(h.calls, "check-approval-sha 9 --stale-list --head "+gatePin+" --active-only") {
		t.Fatalf("recovery or pin lost: %q", h.calls)
	}
	h.missing = []string{"qa:pass", "review:approved"}
	h.answers["check-approval-sha"] += "\nevidence role=reviewer label=review:approved state=missing"
	h.fail["post-approval"] = &review.ExitError{Code: 1}
	h.check(0, "verdict=wait\nreason=approvals-missing\nmissing=qa:pass,review:approved\nnever_approved=reviewer\n", "9", "42")
}

func TestMergeGateWriteOutcomesAndStopIsolation(t *testing.T) {
	h := newGateHost(t, `{"merge":{"auto":false}}`)
	h.fail["label-pr"] = &review.ExitError{Code: 1, Message: "\nverdict=merge"}
	h.check(1, "stop reason=handoff-label-failed\n", "9", "42")
	h.fail["check-approval-sha"] = &review.ExitError{Code: 1}
	h.answers["check-approval-sha"] = "stale role=security label=security:approved\nstale role=qa label=qa:pass"
	h.fail["comment-pr"] = &review.ExitError{Code: 1}
	h.check(0, "verdict=redispatch\nwarn reason=label-failed\nwarn reason=label-failed\nwarn reason=comment-failed\nreason=stale-approvals\nstale=qa,security\n", "9", "42")
	delete(h.fail, "check-approval-sha")
	h.fail["pr-checks-required"] = &review.ExitError{Code: 1, Message: "pr-checks-required: failed: build"}
	h.fail["rerun-ci"] = &review.ExitError{Code: 2}
	h.check(0, "verdict=wait\nreason=rerun-unsupported\n", "9", "42")
	h.fail["pr-checks-required"] = &review.ExitError{Code: 7}
	h.check(0, "verdict=wait\nreason=rate-limited\nretry_after_s=60\n", "9", "42")
}

func TestMergeGateRedCIUsesEffectiveDraftWindow(t *testing.T) {
	h := newGateHost(t, `{"pr":{"draft":true,"ready_gate":"off"},"merge":{"required_checks":["unit"]},"ci":{"parallel_with_qa":true}}`)
	const marker = `{"author":{"login":"bot"},"body":"<!-- talos:ci-rerun ` + gatePin + ` -->"}`
	h.answers["read-comments"] = `{"comments":[` + marker + `,` + marker + `]}`
	h.fail["pr-checks-required"] = &review.ExitError{Code: 1, Message: "pr-checks-required: failed: unit"}
	h.fail["draft-pr"] = &review.ExitError{Code: 1}
	h.check(1, "stop reason=draft-pr-failed\n", "9", "42")
	delete(h.fail, "draft-pr")
	h.check(0, "verdict=redispatch\nreason=ci-failed\n", "9", "42")
	h.engine.Env = append(h.engine.Env, "TALOS_RUN_POLICY=pinned", "TALOS_RUN_DRAFT=false")
	h.calls = nil
	h.check(0, "verdict=wait\nreason=ci-failed\n", "9", "42")
	if slices.Contains(h.calls, "draft-pr 9") {
		t.Fatal("converted a ready PR back to draft outside the effective draft flow")
	}
}

func TestMergeGateProviderQueueOnlyAtApprovedPin(t *testing.T) {
	for _, tc := range []struct {
		code int
		want string
	}{
		{0, "wait\nreason=provider-queued"}, {1, "wait\nreason=enqueue-failed"}, {2, "block\nreason=merge-queue-unsupported"},
		{3, "block\nreason=merge-queue-disabled"}, {4, "wait\nreason=provider-dropped"},
	} {
		h := newGateHost(t, `{"merge":{"queue":"native"}}`)
		if tc.code != 0 {
			h.fail["enqueue-pr"] = &review.ExitError{Code: tc.code}
		}
		h.answers["pr-head"] = strings.Repeat("f", 40)
		h.check(0, "verdict="+tc.want+"\n", "9", "42", "--head", gatePin)
		if slices.Contains(h.calls, "pr-head 9") || strings.Count(strings.Join(h.calls, "\n"), "enqueue-pr") != 1 ||
			h.calls[len(h.calls)-1] != "enqueue-pr 9 --sha "+gatePin {
			t.Fatalf("unsafe enqueue calls: %q", h.calls)
		}
	}
}

func TestMergeGateQueueRequiresVerifiedReads(t *testing.T) {
	h := newGateHost(t, `{"merge":{"queue":"talos"}}`)
	h.fail["pr-checks-required"] = &review.ExitError{Code: 2}
	h.check(0, "verdict=wait\nreason=ci-pending\n", "9", "42")
	delete(h.fail, "pr-checks-required")
	h.fail["current-user"] = &review.ExitError{Code: 7}
	h.check(0, "verdict=wait\nreason=rate-limited\nretry_after_s=60\n", "9", "42")
	h.fail["current-user"] = &review.ExitError{Code: 2}
	h.check(1, "stop reason=trust-unverified\n", "9", "42")
	delete(h.fail, "current-user")
	h.answers["read-comments"] = `{}`
	h.check(1, "stop reason=comments-unreadable\n", "9", "42")
	if h.body != "" {
		t.Fatalf("posted without proof: %q", h.body)
	}
}

func TestMergeGateQueueEventRequiresAcknowledgedChange(t *testing.T) {
	h := newGateHost(t, `{"merge":{"queue":"talos"}}`)
	h.engine.Env = append(h.engine.Env, "TALOS_RUN_QUEUE_CI=candidate")
	common := filepath.Join(h.dir, ".git")
	if err := os.Mkdir(common, 0700); err != nil {
		t.Fatal(err)
	}
	h.fail["upsert-pr-comment"] = &review.ExitError{Code: 1}
	h.check(0, "verdict=wait\nreason=queue-state-unverified\n", "9", "42")
	delete(h.fail, "upsert-pr-comment")
	h.check(0, "verdict=wait\nreason=queued\n", "9", "42")
	h.answers["upsert-pr-comment"] = "upserted pr=9 comment=unchanged"
	h.check(0, "verdict=wait\nreason=queued\n", "9", "42")
	rows, _, err := events.Read(filepath.Join(common, events.DefaultPath))
	if err != nil || len(rows) != 1 || rows[0]["event"] != "queue_enqueue" || rows[0]["sha"] != gatePin || rows[0]["ci"] != "candidate" {
		t.Fatalf("queue event: %+v, %v", rows, err)
	}
}

func TestMergeGateQueueMarkers(t *testing.T) {
	const policy = `{"merge":{"queue":"talos"},"events":{"enabled":false}}`
	const queued = "queue: base=main head=" + gatePin + " eligible=2026-01-01T12:00:00Z"
	const ejected = "queue: ejected base=main head=" + gatePin
	comment := func(user, at, data string) string {
		return fmt.Sprintf(`{"author":{"login":%q},"updatedAt":%q,"body":%q}`, user, at, data+"\n<!-- talos:queue -->")
	}
	for _, tc := range []struct{ data, want string }{
		{queued, "wait\nreason=queued"},
		{queued + "\n" + queued, "wait\nreason=queue-state-unverified"},
		{strings.Replace(queued, "01-01", "02-31", 1), "wait\nreason=queue-state-unverified"},
		{ejected + "\n```\nState: ejected. Reason: apply failed", "redispatch\nreason=queue-ejected"},
		{ejected + " left=2\nState: ejected. Reason: merge conflict", "block\nreason=queue-left-twice"},
	} {
		h := newGateHost(t, policy)
		h.answers["read-comments"] = `{"comments":[` + comment("bot", "2026-03-04T00:00:00Z", tc.data) + "," +
			comment("bot", "2026-03-04T01:00:00+02:00", ejected) + "," + comment("other", "", "corrupt") + `]}`
		h.check(0, "verdict="+tc.want+"\n", "9", "42")
		if strings.Contains(strings.Join(h.calls, "\n"), "upsert-pr-comment") {
			t.Fatalf("overwrote current marker %q", tc.data)
		}
	}
	h := newGateHost(t, policy)
	h.engine.Env = append(h.engine.Env, "TALOS_RUN_QUEUE_CI=pr", "TALOS_RUN_QUEUE_CI_NOTE=main")
	h.answers["read-comments"] = `{"comments":[` + comment("bot", "2026-03-05T00:00:00Z", queued) + "," +
		comment("bot", "", ejected+"\nState: ejected. Reason: apply failed") + `]}`
	h.check(0, "verdict=wait\nnote reason=queue-ci-protected base=main\nreason=queued\n", "9", "42")
	if !strings.Contains(h.body, "queue: base=main head="+gatePin+" eligible=") || !strings.HasSuffix(h.body, "Z left=1\nState: queued, position 1.\n") {
		t.Fatalf("requeue lost the pin or leave count: %q", h.body)
	}
}

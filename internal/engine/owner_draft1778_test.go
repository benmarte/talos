package engine

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/bookkeeping"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/review"
)

func TestOwnerRetryDraftWaitsForCI1778(t *testing.T) {
	const policy = `{"base_branch":"main","vcs":{"provider":"github","repo":"example/project"},"verify":{"qa_mode":"ci"},"merge":{"required_checks":["unit"]},
		"pr":{"draft":true,"ready_gate":"off"},"issues":{"claim":false},
		"roles":{"pm":false,"qa":true,"docs":false,"reviewer":true,"security":false,"adversarial":false}}`
	ctx := t.Context()
	head := strings.Repeat("c", 40)
	checks := &jChecks{draft: "draft", answers: []error{&review.ExitError{Code: 2, Message: "pr-checks-required: pending or missing: unit"}, nil}}
	jRefuseNetwork(t)
	e, _ := jSealedRun(t, policy, time.Now())
	f := &foreground{e: e, opt: RunOptions{Issue: 9, Stdout: io.Discard, Stderr: io.Discard}}
	ready := 0
	labels := `{"name":"pipeline:needs-owner"}`
	nextGate(t, f.e, nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
		switch verb {
		case "view-issue":
			return []byte(`{"number":9,"state":"open","labels":[{"name":"pipeline:review"}],"body":"body","comments":[]}`), nil
		case "list-prs":
			return []byte(`[{"number":12,"headRefName":"fix/issue-9-x","headRefOid":"` + head + `","baseRefName":"main","isCrossRepository":false,"isDraft":true,"labels":[` + labels + `]}]`), nil
		case "list-issues", "list-needs-owner":
			return []byte("[]"), nil
		case "read-comments":
			if strings.Contains(labels, "review:approved") {
				return []byte(`{"comments":[{"author":{"login":"bot"},"body":"ok\n<!-- talos:approval sha=` + head + ` role=reviewer -->"}]}`), nil
			}
			return []byte(`{"comments":[]}`), nil
		case "diff-pr":
			return []byte("diff --git a/src/app.go b/src/app.go\n--- a/src/app.go\n+++ b/src/app.go\n@@ -1 +1 @@\n-a\n+b\n"), nil
		case "view-pr":
			return []byte(`{"number":12,"baseRefName":"main","labels":[` + labels + `],"comments":[]}`), nil
		case "current-user":
			return []byte("bot"), nil
		case "pr-state":
			return []byte("open"), nil
		case "pr-head":
			return []byte(head), nil
		case "ready-pr":
			ready++
			checks.draft = "ready"
			return nil, nil
		}
		return checks.Do(ctx, verb, args, body)
	}))
	store, err := f.e.LeaseStore()
	if err != nil {
		t.Fatal(err)
	}
	f.leases = store
	if s := f.acquire(ctx, 9); s.Kind != "" {
		t.Fatalf("lease: %+v", s)
	}
	req := prompt.Request{Role: "qa", PR: 12, Issue: 9}
	run := bookkeeping.StageRun{Role: "qa", PR: 12, Issue: 9, Head: head, OwnerRetry: true}
	d := Decisions{Draft: true, ReadyGate: "off", ParallelCI: true}
	for _, local := range []Decisions{{Draft: true, ReadyGate: "qa-local"}, {Draft: true, QueueCI: "candidate"}} {
		localRun := run
		if s := f.beforeQA(ctx, local, &req, &localRun); s.Kind != "" || !localRun.QABeforeCI || ready != 0 || checks.count("pr-checks-required") != 0 {
			t.Fatalf("pre-CI QA must leave the draft alone: %+v ready=%d calls=%v", s, ready, checks.calls)
		}
	}
	s := f.beforeQA(ctx, d, &req, &run)
	if !strings.Contains(s.Line, "reason=qa-retry-draft-not-ready") || ready != 0 {
		t.Fatalf("missing review must prevent promotion: %+v ready=%d calls=%v", s, ready, checks.calls)
	}
	labels += `,{"name":"review:approved"}`
	s = f.beforeQA(ctx, d, &req, &run)
	if s.Kind != bookkeeping.StepStop || !strings.Contains(s.Line, "reason=ci-pending") || ready != 1 || checks.count("pr-checks-required") != 1 {
		t.Fatalf("owner retry must start CI and wait: %+v ready=%d calls=%v", s, ready, checks.calls)
	}
	s = f.beforeQA(ctx, d, &req, &run)
	if s.Kind != "" || ready != 1 || req.RequiredCIRed == nil || *req.RequiredCIRed || checks.count("pr-checks-required") != 2 {
		t.Fatalf("green CI must admit fresh QA: %+v ready=%d calls=%v", s, ready, checks.calls)
	}
}

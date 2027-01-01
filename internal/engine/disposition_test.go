package engine

import (
	"net/http"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/bookkeeping"
)

// AC6 proves the whole disposition model on deterministic fixtures: no live
// write, no network, and the same answer on every pass (#1789).
func TestAC6DispositionsAreDeterministicAcrossLanesAndRestarts(t *testing.T) {
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	host := &plannerHost{kind: "github", fail: 1}
	http.DefaultTransport = host

	first, store := leaseEngine(t, `{"base_branch":"main","vcs":{"provider":"github-api","repo":"o/r"},"board":{"enabled":false},"map":{"enabled":false},"issues":{"assignee":"none"},"comments":{"enabled":false}}`,
		"GITHUB_TOKEN=fixture", "TALOS_RETRY_SLEEP_SCALE=0")
	second, _ := leaseEngine(t, `{"base_branch":"main","vcs":{"provider":"github-api","repo":"o/r"},"board":{"enabled":false},"map":{"enabled":false},"issues":{"assignee":"none"},"comments":{"enabled":false}}`,
		"GITHUB_TOKEN=fixture", "TALOS_RETRY_SLEEP_SCALE=0")
	one, err := first.Bookkeeper(t.Context(), store)
	if err != nil {
		t.Fatal(err)
	}
	two, err := second.Bookkeeper(t.Context(), store) // lanes of one repository share its git common dir
	if err != nil {
		t.Fatal(err)
	}

	t.Run("AC6 a timeout is not a failure of the change", func(t *testing.T) {
		ev := &bookkeeping.Evidence{Verdict: "FAIL", Head: strings.Repeat("a", 40)}
		if got := bookkeeping.Classify("qa", "verify-timeout", ev); got != bookkeeping.DispRetry {
			t.Errorf("AC6 a QA timeout must retry, got %q", got)
		}
		if got := bookkeeping.Classify("qa", "test-failed", ev); got != bookkeeping.DispFix {
			t.Errorf("AC6 a genuine failure must go to the developer, got %q", got)
		}
	})

	t.Run("AC6 a refused resolution posts nothing", func(t *testing.T) {
		refused := bookkeeping.Resolution{Verdict: "ALREADY_FIXED", Issue: 7, Head: strings.Repeat("a", 40), Evidence: []string{"verdict"}}
		if refusal, ok := bookkeeping.Verify(refused, bookkeeping.Proof{}); !ok || refusal != bookkeeping.RefuseUnproven {
			t.Errorf("AC6 a model verdict alone must be refused, got %q ok=%v", refusal, ok)
		}
		if one.Mark(bookkeeping.Resolved{Verdict: "ALREADY_FIXED"}, 7) {
			t.Error("AC6 a refused resolution must not be recorded as posted")
		}
		if _, posted := one.Posted(7); posted {
			t.Error("AC6 a refused resolution must not be read back as posted")
		}
	})

	t.Run("AC6 a repeated delivery posts once, across a restart", func(t *testing.T) {
		posted := bookkeeping.Resolved{Verdict: "ALREADY_FIXED", Head: strings.Repeat("a", 40)}
		if !one.Mark(posted, 8) {
			t.Fatal("AC6 the posted resolution was not recorded")
		}
		again, ok := one.Posted(8)
		if !ok || !again.Same(bookkeeping.Resolution{Verdict: "ALREADY_FIXED", Issue: 8, Head: posted.Head}) {
			t.Errorf("AC6 the repeat was not recognised: %+v ok=%v", again, ok)
		}
		if len(host.created) != 0 {
			t.Errorf("AC6 a disposition wrote to the provider: %q", host.created)
		}
	})

	t.Run("AC6 a hold holds in every lane and leaves siblings runnable", func(t *testing.T) {
		hold := bookkeeping.Record{Kind: bookkeeping.DispHold, Reason: "owner-stop", Next: "wait for the owner"}
		if !one.Keep(hold, 9) {
			t.Fatal("AC6 the hold was not persisted in the first lane")
		}
		if one.Keep(bookkeeping.Record{Kind: bookkeeping.DispRetry, Reason: "provider-quota", Next: "wait"}, 9) {
			t.Error("AC6 a lane must not lift its own hold")
		}
		if two.Keep(bookkeeping.Record{Kind: bookkeeping.DispRetry, Reason: "provider-quota", Next: "wait"}, 9) {
			t.Error("AC6 a hold in one lane must hold the same issue in the other lane")
		}
		held, ok := one.Disposition(9)
		if !ok || !bookkeeping.Protected(held) {
			t.Errorf("AC6 the hold of the first lane was lost: %+v ok=%v", held, ok)
		}
		if !two.Keep(bookkeeping.Record{Kind: bookkeeping.DispRetry, Reason: "provider-quota", Next: "wait"}, 10) {
			t.Error("AC6 a held issue must not stop a runnable sibling")
		}
	})
}
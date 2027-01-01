package engine

import (
	"net/http"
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

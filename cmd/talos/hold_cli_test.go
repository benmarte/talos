package main

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// failGet answers 500 to every GET of path and counts them.
func failGet(path string, n *atomic.Int32) func(*http.Request, []byte) (int, any) {
	return func(r *http.Request, _ []byte) (int, any) {
		if r.Method == "GET" && r.URL.Path == path {
			n.Add(1)
			return 500, object{"message": "Server Error"}
		}
		return 0, nil
	}
}

// An untargeted run holds the issue whose read fails and lands the other; a run
// that targets the held issue stops on it and touches nothing else (#1728).
func TestHoldTwoIssuesReadFailure(t *testing.T) {
	t.Parallel()
	s := driverSide(t, nil, func(s *oracleSide) { s.approved(t, 7, 19); s.approved(t, 8, 20) })
	var reads atomic.Int32
	s.host.before = failGet("/repos/offline/widget/issues/8", &reads)

	r := s.drive(t, "run", "--issue", "8")
	if r.exit != "1" || r.count("PUT ") != 0 || reads.Load() == 0 {
		t.Fatalf("a targeted run on the held issue: exit %s, %d merges, %d reads", r.exit, r.count("PUT "), reads.Load())
	}
	reads.Store(0)
	r = s.drive(t, "run")
	if r.count(put19) != 1 || r.count(put20) != 0 {
		t.Errorf("B did not land once while A was held: %d/%d", r.count(put19), r.count(put20))
	}
	if !strings.Contains(r.stdout, "warn reason=issue-held issue=8 hold=transient detail=issue-read-failed") || r.exit != "0" {
		t.Errorf("A was not held: exit %s\n%s", r.exit, r.stdout)
	}
	if n := reads.Load(); n == 0 || n > 4 {
		t.Errorf("%d reads of the held issue: it spun or was never tried", n)
	}
}

// An unverified receipt holds its own issue and the merge it blocks; the run
// ends without a second write, and the receipt is kept (#1707).
func TestHoldTwoIssuesUnverifiedReceipt(t *testing.T) {
	t.Parallel()
	s := driverSide(t, nil, func(s *oracleSide) { s.approved(t, 8, 20) })
	s.host.before = failOn("POST", "/issues/8/comments")
	s.drive(t, "run", "--issue", "8")
	s.approved(t, 7, 19)
	receipt := s.stateText("landing-dev")
	if receipt == "" {
		t.Fatal("no receipt was left")
	}
	var reads atomic.Int32
	s.host.before = failGet("/repos/offline/widget/pulls/20", &reads)

	r := s.drive(t, "run", "--issue", "7")
	if r.exit != "1" || !strings.HasPrefix(r.last(), "stop reason=merge-failed recovery=") || r.count("PUT ") != 0 {
		t.Errorf("a targeted run past the receipt: exit %s %q", r.exit, r.last())
	}
	r = s.drive(t, "run")
	if r.count("PUT ") != 0 || s.stateText("landing-dev") != receipt {
		t.Errorf("wrote past an unverified receipt: %d merges, receipt %q", r.count("PUT "), s.stateText("landing-dev"))
	}
	if r.exit != "0" || !strings.Contains(r.stdout, "issue=8 hold=durable detail=landing-unverified") {
		t.Errorf("the run did not hold only the receipt's issue: exit %s\n%s", r.exit, r.stdout)
	}
	if n := reads.Load(); n > 8 {
		t.Errorf("%d reads of the receipt's PR: it spun", n)
	}
}

package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/review"
)

// actionLine is the routing answer of `talos next`: its first action or stop
// line.
func actionLine(stdout string) string {
	for line := range strings.SplitSeq(stdout, "\n") {
		if strings.HasPrefix(line, "action=") || strings.HasPrefix(line, "stop ") {
			return line
		}
	}
	return ""
}

// #1714 through the real router, the merge gate's and the queue's approval
// reads, each a new process with nothing in memory: a fully approved head whose
// thread then gets the re-review marker of a verified metadata-only round goes
// back to the reviewer and then the adversarial reviewer at that same head,
// never to merge, and every approval read the merge gate and the queue make
// refuses it until both reviewed it again. Security's approval stays.
func TestRereview1714RouterAfterRestart(t *testing.T) {
	var head string
	s := driverSide(t, nil, func(s *oracleSide) { head = s.approved(t, 7, 19) })
	// Each `next` is a restart: a new process, no TALOS_LEASE_PID, so the lease
	// it takes is tied to its own pid, which is gone once it exits. A restarted
	// run reclaims a gone holder's line once it is TALOS_LEASE_RECLAIM_S old;
	// the oracle's clock stands still (TALOS_NOW), so that age is 0 here. A
	// live holder's lease is never reclaimed by this.
	s.env = append(s.env, "TALOS_LEASE_RECLAIM_S=0")
	next := func() string {
		t.Helper()
		return actionLine(s.drive(t, "next", "--issue", "7").stdout)
	}
	note := func(body string) {
		s.host.mu.Lock()
		defer s.host.mu.Unlock()
		s.host.note(19, oracleOwner, body)
	}
	approve := func(role, title string) {
		note(fmt.Sprintf("%s\n\nCoverage %s | behavior=fix.txt:1 right | callers=fix.txt:1 none | boundary=fix.txt:1 none | edges=fix.txt:1 none\n\n<!-- talos:approval sha=%s role=%s -->", title, head, head, role))
	}
	queueRead := []string{"vcs", "check-approval-sha", "19", "--require-roles", "--stale-list", "--head", head}
	gateRead := []string{"vcs", "check-approval-sha", "19", "--stale-list", "--head", head, "--active-only"}
	stale := func(args []string, want ...string) {
		t.Helper()
		r := s.drive(t, args...)
		for _, role := range []string{"reviewer", "security", "adversarial"} {
			if strings.Contains(r.stdout, "stale role="+role+" ") != slices.Contains(want, role) {
				t.Errorf("%v: stale %s should be %v: exit %s %q", args, role, slices.Contains(want, role), r.exit, r.stdout)
			}
		}
		if (r.exit == "0") != (len(want) == 0) {
			t.Errorf("%v: exit %s with stale %v", args, r.exit, want)
		}
	}

	control := next()
	if control == "" || strings.Contains(control, "stage=reviewer") || strings.Contains(control, "stage=adversarial") {
		t.Fatalf("the approved head is not past review: %q", control)
	}
	stale(queueRead)

	// What a verified metadata round leaves on the pull request.
	note("**Talos:** the PR body changed at " + head + " to answer review findings, with no new commit (#1714).\n\nround=" +
		strings.Repeat("e", 32) + "\n" + review.RereviewMarker(head, review.RereviewRoles))
	stale(queueRead, "reviewer", "adversarial")
	stale(gateRead, "reviewer", "adversarial")
	for restart := 0; restart < 2; restart++ {
		if got := next(); !strings.HasPrefix(got, "action=dispatch stage=reviewer pr=19 issue=7") {
			t.Fatalf("restart %d: not the reviewer at the same head: %q", restart, got)
		}
	}

	approve("reviewer", "**Reviewer:** APPROVED")
	if got := next(); !strings.HasPrefix(got, "action=dispatch stage=adversarial pr=19 issue=7") {
		t.Fatalf("not the adversarial reviewer next: %q", got)
	}
	stale(queueRead, "adversarial")
	stale(gateRead, "adversarial")

	approve("adversarial", "**Adversarial:** CLEAR")
	if got := next(); got != control {
		t.Fatalf("fresh reviews did not route as before: %q, want %q", got, control)
	}
	stale(queueRead)
	stale(gateRead)
}

package review

import (
	"context"
	"strings"
	"testing"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// the review rules (tests/retired-audit.tsv names each one), with the same
// inputs and expected outcomes.

// test-gate-same-head.sh AC1, AC4 and AC6 (#710): adjacent findings comments
// whose reviewed heads are both known and equal are one round, so two on one
// file at one head do not ask the owner; a comment with no reviewed marker has
// an unknown head and is its own round (fail open); with three rounds allowed,
// heads A, A, B collapse to two rounds and A, B, C are three, which asks.
func TestRetiredISameHeadIsOneRound(t *testing.T) {
	trust := Trust{Verify: true, Login: testMe, Identity: IdentityKnown}
	say := func(bodies ...string) []Comment {
		var out []Comment
		for _, b := range bodies {
			out = append(out, Comment{Author: testMe, Body: b})
		}
		return out
	}
	unmarked := testHeader + "\n\n**Blocked** — see below\n" + loopLine
	for _, c := range []struct {
		name     string
		comments []Comment
		rounds   int
		want     string
		count    int
	}{
		{"AC1 one head twice", say(findings(shaA, loopLine), findings(shaA, loopLine)), 2, "", 0},
		{"AC2 two heads", say(findings(shaA, loopLine), findings(shaB, loopLine)), 2, "ask", 2},
		{"AC4 no marker on either", say(unmarked, unmarked), 2, "ask", 2},
		{"AC4 one marked, one unmarked", say(findings(shaA, loopLine), unmarked), 2, "ask", 2},
		{"AC6 heads A, A, B", say(findings(shaA, loopLine), findings(shaA, loopLine), findings(shaB, loopLine)), 3, "", 0},
		{"AC6 heads A, B, C", say(findings(shaA, loopLine), findings(shaB, loopLine), findings(shaC, loopLine)), 3, "ask", 3},
	} {
		area := CheckSameArea(c.comments, trust, "", "reviewer", c.rounds, "")
		if area.State != c.want || c.want == "ask" && len(area.Rounds) != c.count {
			t.Errorf("%s: state %q, %d rounds %v; want %q with %d", c.name, area.State, len(area.Rounds), area.Rounds, c.want, c.count)
		}
	}
}

// test-ci-parallel-qa.sh AC5-AC8 (#836): in parallel mode post-approval qa
// refuses on a failed, pending or missing required check with a line naming
// it and writes no marker and no label, and posts when the checks are green.
// With parallel mode off a pending check does not hold the stamp but a red one
// still refuses it (#1137). check-approval-sha --require-ci exits 1 with a
// "ci:" line and no stale line; without it pending CI never fails a current
// approval. A known flake alone gets one re-run; a name outside the list, a
// flake beside another failure, or a re-run marker already on the head get
// none and are refused.
func TestRetiredICIParallelQAApproval(t *testing.T) {
	ctx := context.Background()
	req := ApprovalRequest{PR: testPR, Role: "qa"}
	parallel := func(o *Options) { o.ParallelCI = func(context.Context) (bool, error) { return true, nil } }
	required := map[string]any{"merge.required_checks": []any{"e2e"}}
	failed := codeError{1, "pr-checks-required: failed: e2e"}
	pending := codeError{2, "pr-checks-required: pending or missing: e2e"}
	missing := codeError{1, "pr-checks-required: no check reported"}
	writes := func(f *fakePull) int { return f.count("comment-pr") + f.count("label-pr") }

	for _, tc := range []struct {
		name  string
		check error
		want  string
	}{
		{"failed", failed, "post-approval: qa refused: required CI failed: e2e"},
		{"pending", pending, "post-approval: qa refused: required CI pending: e2e"},
		{"missing", missing, "post-approval: qa refused: required CI"},
	} {
		f := newFake()
		f.checks = []error{tc.check}
		_, err := newTestGate(t, f, required, parallel).PostApproval(ctx, req)
		if err == nil || exitCode(err) != 1 || !strings.Contains(err.Error(), tc.want) || writes(f) != 0 {
			t.Errorf("AC5 %s: %v (status %d), %d writes; want status 1 naming %q and no writes", tc.name, err, exitCode(err), writes(f), tc.want)
		}
	}
	f := newFake()
	res, err := newTestGate(t, f, required, parallel).PostApproval(ctx, req)
	if err != nil || !res.Stamped || !contains(f.labels, "qa:pass") || len(f.comments) != 1 || !strings.Contains(f.comments[0].Body, "talos:approval sha="+shaA+" role=qa") {
		t.Fatalf("AC5 green: %+v %v labels %v comments %v; want the marker and qa:pass", res, err, f.labels, f.comments)
	}

	// AC6 and AC8 on the PR just stamped.
	gate := newTestGate(t, f, required, parallel)
	for _, tc := range []struct {
		name  string
		check error
		want  string
	}{
		{"failed", failed, "check-approval-sha: ci: failed: e2e"},
		{"pending", pending, "check-approval-sha: ci: pending: e2e"},
		{"missing", missing, "check-approval-sha: ci:"},
	} {
		f.checks = []error{tc.check}
		check, err := gate.CheckApproval(ctx, testPR, CheckOptions{RequireCI: true, StaleList: true})
		all := strings.Join(append(append([]string{}, check.Stdout...), check.Stderr...), "\n")
		if err != nil || check.Code != 1 || !strings.Contains(all, tc.want) || strings.Contains(all, "stale role=") {
			t.Errorf("AC6 %s: code %d %v, output %q; want 1 with %q and no stale line", tc.name, check.Code, err, all, tc.want)
		}
	}
	if check, err := gate.CheckApproval(ctx, testPR, CheckOptions{RequireCI: true}); err != nil || check.Code != 0 || !check.Current {
		t.Errorf("AC6 green: %+v %v, want a current pass", check, err)
	}
	reads := f.count("pr-checks-required")
	f.checks = []error{pending}
	if check, err := gate.CheckApproval(ctx, testPR, CheckOptions{}); err != nil || check.Code != 0 || !check.Current || f.count("pr-checks-required") != reads {
		t.Errorf("AC8 without --require-ci: %+v %v, want a current pass with no CI read", check, err)
	}
	if !contains(f.labels, "qa:pass") {
		t.Error("AC8: qa:pass was stripped")
	}

	// AC5 with parallel mode off.
	f = newFake()
	f.checks = []error{pending}
	if res, err := newTestGate(t, f, required, nil).PostApproval(ctx, req); err != nil || !res.Stamped {
		t.Errorf("AC5 off, pending: %+v %v, want the stamp as before", res, err)
	}
	f = newFake()
	f.checks = []error{failed}
	if _, err := newTestGate(t, f, required, nil).PostApproval(ctx, req); err == nil || exitCode(err) != 1 || writes(f) != 0 {
		t.Errorf("AC5 off, red: %v with %d writes, want refused with none (#1137)", err, writes(f))
	}

	// AC7: what gets no re-run.
	flaky := map[string]any{"merge.required_checks": []any{"e2e", "lint"}, "ci.known_flakes": []any{"e2e"}}
	for _, tc := range []struct {
		name   string
		check  error
		marker bool
	}{
		{"a name outside the list", codeError{1, "pr-checks-required: failed: lint"}, false},
		{"a flake beside another failure", codeError{1, "pr-checks-required: failed: e2e, lint"}, false},
		{"a re-run marker already on the head", failed, true},
	} {
		f := newFake()
		if tc.marker {
			f.say(testMe, "CI re-run 1 of 2 for this head (a known flake).\n<!-- talos:ci-rerun "+shaA+" -->")
		}
		f.checks = []error{tc.check}
		_, err := newTestGate(t, f, flaky, parallel).PostApproval(ctx, req)
		if err == nil || exitCode(err) != 1 || f.count("rerun-ci") != 0 || f.count("label-pr") != 0 {
			t.Errorf("AC7 %s: %v, %d re-runs, %d labels; want refused with no re-run", tc.name, err, f.count("rerun-ci"), f.count("label-pr"))
		}
	}
	// The one re-run posts its marker for the head before the approval.
	f = newFake()
	f.checks = []error{failed}
	if res, err := newTestGate(t, f, flaky, parallel).PostApproval(ctx, req); err != nil || !res.Stamped || f.count("rerun-ci") != 1 ||
		len(f.comments) != 2 || !strings.Contains(f.comments[0].Body, "<!-- talos:ci-rerun "+shaA+" -->") || !strings.Contains(f.comments[1].Body, "role=qa") {
		t.Errorf("AC7 known flake: %+v %v, %d re-runs, comments %v", res, err, f.count("rerun-ci"), f.comments)
	}
}

// test-marker-author-trust.sh (#187): (b) markers.trusted_authors adds to the
// current user, never replaces it; (c) markers.verify_authors false accepts a
// stranger's marker with no warning; (e) a bot login is rejected unless listed;
// (a)/(f) several rejected markers give exactly one aggregated
// talos:marker-authors-rejected line, and the login is looked up once.
func TestRetiredIMarkerAuthorTrust(t *testing.T) {
	good := approvalMarker(shaA, "reviewer")
	check := func(config map[string]any, author string) ApprovalCheck {
		t.Helper()
		f := newFake()
		f.labels = []string{"review:approved"}
		f.say(author, "fine\n"+good)
		res, err := newTestGate(t, f, config, nil).CheckApproval(context.Background(), testPR, CheckOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	listed := map[string]any{"markers.trusted_authors": []any{"alice"}}
	for _, author := range []string{"alice", testMe} {
		if res := check(listed, author); !res.Current {
			t.Errorf("(b) %s's marker with trusted_authors [alice]: %+v", author, res)
		}
	}
	res := check(map[string]any{"markers.verify_authors": false}, "mallory")
	if !res.Current || strings.Contains(strings.Join(append(res.Stdout, res.Stderr...), "\n"), "talos:marker-authors-") {
		t.Errorf("(c) verify_authors false: %+v", res)
	}
	if res := check(nil, "talos-ci[bot]"); res.Current {
		t.Errorf("(e) an unlisted bot was trusted: %+v", res)
	}
	if res := check(map[string]any{"markers.trusted_authors": []any{"talos-ci[bot]"}}, "talos-ci[bot]"); !res.Current {
		t.Errorf("(e) a listed bot was refused: %+v", res)
	}

	f := newFake()
	f.labels = []string{"review:approved", "security:approved"}
	f.say("mallory", "x\n"+good)
	f.say("mallory", "y\n"+approvalMarker(shaA, "security"))
	f.say("eve", "z\n"+good)
	res, err := newTestGate(t, f, nil, nil).CheckApproval(context.Background(), testPR, CheckOptions{})
	if err != nil {
		t.Fatal(err)
	}
	lines := 0
	for _, line := range res.Stderr {
		if strings.HasPrefix(line, "talos:marker-authors-rejected ") {
			lines++
			if line != "talos:marker-authors-rejected authors=mallory,eve" && line != "talos:marker-authors-rejected authors=eve,mallory" {
				t.Errorf("(a) rejection line %q", line)
			}
		}
	}
	if lines != 1 || res.Current || res.Code == 0 {
		t.Errorf("(a)/(g) %d rejection lines, result %+v", lines, res)
	}
	if n := f.count("current-user"); n != 1 {
		t.Errorf("(f) the login was looked up %d times, want 1", n)
	}
}

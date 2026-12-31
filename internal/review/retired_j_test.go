package review

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// test-queue-sync-then-batch.sh AC6 and AC7 (#1539): the queue's sync asks
// `check-approval-sha <n> --head <sha>` with no --stale-list. That form is
// judged against the given head, not the provider's: docs over the stamp is
// current, a code change at the given head is stale (exit 1) with no stale line.
func TestRetiredJ_CheckApprovalAtTheGivenHead(t *testing.T) {
	dir, git := repository(t)
	commit := func(file, text string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", "-A")
		git("commit", "-q", "-m", file)
		return git("rev-parse", "HEAD")
	}
	base := commit("q7-base.txt", "q7 base\n")
	git("update-ref", "refs/remotes/origin/main", base)
	docs := commit("q7-readme.md", "readme\n")
	code := commit("src_core.js", "source\n")
	runner, err := OpenGit(context.Background(), dir, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, live, given string
		code              int
	}{
		{"the stamp itself, the provider ahead", code, docs, 0},
		{"a code change at the given head, the provider at the stamp", docs, code, 1},
	} {
		f := newFake()
		f.head, f.labels = c.live, []string{"qa:pass"}
		f.say(testMe, approvalMarker(docs, "qa"))
		gate := newTestGate(t, f, nil, func(o *Options) { o.Git = runner })
		out, err := gate.Do(context.Background(), "check-approval-sha", []string{"9", "--head", c.given}, nil)
		if c.code == 0 && err != nil {
			t.Errorf("%s: %v\n%s", c.name, err, out)
		}
		if c.code != 0 {
			wantCode(t, c.name, err, c.code)
		}
		if strings.Contains(string(out), "stale role=") {
			t.Errorf("%s: a stale line without --stale-list:\n%s", c.name, out)
		}
	}
}

// test-post-approval-body.sh AC4 (#661): a reviewer or security body older
// than the start of this stage is refused as stale and posts nothing; a body
// written after the start is accepted, marker and review text both posted.
func TestRetiredJ_PostApprovalRefusesAStaleBody(t *testing.T) {
	ctx := context.Background()
	start := time.Unix(1_000_000, 0)
	for _, role := range []string{"reviewer", "security"} {
		f := newFake()
		gate := newTestGate(t, f, nil, nil)
		req := ApprovalRequest{PR: testPR, Role: role, Body: []byte("the review text\n" + covered(shaA)),
			Judgment: Judgment{Started: start.Unix(), Head: shaA}, BodyModified: start.Add(-time.Second)}
		_, err := gate.PostApproval(ctx, req)
		wantCode(t, role+" stale body", err, 1)
		if err == nil || !strings.Contains(err.Error(), "stale") {
			t.Errorf("%s: the reason does not name staleness: %v", role, err)
		}
		same(t, role+" nothing written", f.count("comment-pr")+f.count("label-pr"), 0)

		req.BodyModified = start.Add(time.Second)
		if res, err := gate.PostApproval(ctx, req); err != nil || !res.Posted {
			t.Fatalf("%s fresh body: %+v %v", role, res, err)
		}
		if len(f.comments) != 1 || !strings.Contains(f.comments[0].Body, "the review text") || !strings.Contains(f.comments[0].Body, "<!-- talos:approval") {
			t.Errorf("%s: posted %+v", role, f.comments)
		}
	}
}

// test-post-approval.sh AC8 (#146): with no approval labels, check-approval-sha
// says how many approval markers sit in the comments, so a marker posted
// without its label is visible; with no markers the line is plain.
func TestRetiredJ_CheckApprovalCountsMarkersWithoutLabels(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	gate := newTestGate(t, f, nil, nil)
	out, err := gate.Do(ctx, "check-approval-sha", []string{"7"}, nil)
	same(t, "plain", []any{string(out), err}, []any{"check-approval-sha: no approval labels present\n", error(nil)})
	f.say(testMe, "QA: PASS\n"+approvalMarker(shaA, "qa"))
	f.say(testMe, "Looks good\n"+approvalMarker(shaA, "reviewer"))
	out, err = gate.Do(ctx, "check-approval-sha", []string{"7"}, nil)
	same(t, "with markers", []any{string(out), err}, []any{"check-approval-sha: no approval labels present (but 2 approval marker(s) found in comments - did a stage post a marker without applying its label?)\n", error(nil)})
}

// test-post-approval.sh AC2, AC9-AC13 (#146): post-approval refuses, before
// any write, an unknown role (naming the valid set in ASCII), a missing role, a
// missing or non-integer PR and a provider it cannot post on; a dry run prints
// one diagnostic line and exits 0.
func TestRetiredJ_PostApprovalRefusesBadArguments(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	gate := newTestGate(t, f, nil, nil)
	_, err := gate.Do(ctx, "post-approval", []string{"7", "approver"}, nil)
	wantCode(t, "unknown role", err, 1)
	if err == nil || !strings.Contains(err.Error(), "(valid: adversarial, docs, qa, reviewer, security)") || strings.ContainsFunc(err.Error(), func(r rune) bool { return r > 127 }) {
		t.Errorf("unknown role message: %v", err)
	}
	for name, args := range map[string][]string{"missing role": {"7"}, "missing PR": {}, "non-integer PR": {"seven", "qa"}} {
		_, err := gate.Do(ctx, "post-approval", args, nil)
		wantCode(t, name, err, 1)
	}
	file := newTestGate(t, f, map[string]any{"vcs.provider": "file"}, nil)
	_, err = file.Do(ctx, "post-approval", []string{"7", "qa"}, nil)
	wantCode(t, "file provider", err, 1)
	same(t, "nothing reached the provider", len(f.log), 0)

	out, err := gate.Do(ctx, "post-approval", []string{"7", "qa", "--dry-run"}, nil)
	if err != nil || !strings.HasPrefix(string(out), "[dry-run] post-approval: ") || strings.Count(string(out), "\n") != 1 {
		t.Errorf("dry run: %q %v", out, err)
	}
	same(t, "a dry run wrote nothing", f.count("comment-pr")+f.count("label-pr"), 0)
}

// test-post-approval-stdin.sh (#699): --body-file - and /dev/stdin read the
// review text from stdin once. The text is posted with the role's marker, an
// empty or whitespace-only stdin is refused before any write, and a stdin body
// is never stale.
func TestRetiredJ_PostApprovalReadsTheBodyFromStdin(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct{ role, file string }{{"reviewer", "/dev/stdin"}, {"security", "-"}, {"reviewer", "-"}, {"security", "/dev/stdin"}} {
		f := newFake()
		gate := newTestGate(t, f, nil, nil)
		for _, empty := range []string{"", " \n\t\n"} {
			_, err := gate.Do(ctx, "post-approval", []string{"7", c.role, "--body-file", c.file}, []byte(empty))
			wantCode(t, c.role+" "+c.file+" empty stdin", err, 1)
		}
		same(t, c.role+" "+c.file+" nothing written", f.count("comment-pr")+f.count("label-pr"), 0)
		if _, err := gate.Do(ctx, "post-approval", []string{"7", c.role, "--body-file", c.file}, []byte("heredoc review text\n"+covered(shaA)+"\n")); err != nil {
			t.Fatalf("%s %s: %v", c.role, c.file, err)
		}
		if len(f.comments) != 1 || !strings.Contains(f.comments[0].Body, "heredoc review text") || !contains(f.labels, labelOf(c.role)) {
			t.Errorf("%s %s: posted %+v labels %v", c.role, c.file, f.comments, f.labels)
		}

		// A stdin body has no modification time, so a recorded start never
		// makes it stale.
		g := newTestGate(t, newFake(), nil, nil)
		req := ApprovalRequest{PR: testPR, Role: c.role, Body: []byte("text\n" + covered(shaA)), Judgment: Judgment{Started: time.Now().Unix() + 3600, Head: shaA}}
		if res, err := g.PostApproval(ctx, req); err != nil || !res.Posted {
			t.Errorf("%s stdin body after the start: %+v %v", c.role, res, err)
		}
	}

	// AC7: the reviewer and security profiles give the stdin form, fed by a
	// heredoc, and no longer ask for a review file.
	for _, role := range []string{"reviewer", "security"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "agents", role+".md"))
		if err != nil {
			t.Fatal(err)
		}
		profile := string(data)
		for _, want := range []string{"post-approval <PR> " + role + " --body-file - --issue <issue-n>", "<<'TALOS_<rand>'"} {
			if !strings.Contains(profile, want) {
				t.Errorf("agents/%s.md lacks %q", role, want)
			}
		}
		for _, gone := range []string{"to a path unique", "--body-file <review-file>", "--body-file <signoff-file>"} {
			if strings.Contains(profile, gone) {
				t.Errorf("agents/%s.md still says %q", role, gone)
			}
		}
	}
}

// jLogin answers current-user with no login, or with err; every other verb is
// the fake's.
type jLogin struct {
	*fakePull
	err error
}

func (j jLogin) Do(ctx context.Context, verb string, args []string, stdin []byte) ([]byte, error) {
	if verb == "current-user" {
		return []byte("\n"), j.err
	}
	return j.fakePull.Do(ctx, verb, args, stdin)
}

// test-qa-ci-pending-no-block.sh AC2/AC3 (#1063): a QA PASS removes
// pipeline:blocked from the PR and the issue only when QA's own trusted FAIL
// set it. A block from a gate or a human, one left beside a ci-pending FAIL,
// one set again after QA's PASS cleared QA's block, one beside a FAIL comment
// by another author, and any block when the login cannot be read, all stay.
func TestRetiredJ_QAPassClearsOnlyQAsOwnBlock(t *testing.T) {
	ctx := context.Background()
	defect := VerdictRequest{PR: testPR, Issue: 3, Body: []byte("AC2 rejects an expired token: got 200\n\nThe handler never reads the expiry.")}
	pass := ApprovalRequest{PR: testPR, Role: "qa", Issue: 3}
	blocked := func(f *fakePull) []bool {
		return []bool{contains(f.labels, labelBlocked), contains(f.issue, labelBlocked)}
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f *fakePull, g *Gate)
		want  []bool
	}{
		{"QA's own FAIL, then a PASS at the next head (AC2)", func(t *testing.T, f *fakePull, g *Gate) {
			f.labels, f.issue = nil, nil
			if _, err := g.PostVerdict(ctx, defect); err != nil {
				t.Fatal(err)
			}
			if got := blocked(f); !got[0] || !got[1] {
				t.Fatalf("the defect FAIL did not block the PR and the issue: %v", got)
			}
			f.head = shaB
		}, []bool{false, false}},
		{"a gate's or a human's block", func(*testing.T, *fakePull, *Gate) {}, []bool{true, true}},
		{"beside a ci-pending FAIL", func(t *testing.T, f *fakePull, g *Gate) {
			if _, err := g.PostVerdict(ctx, VerdictRequest{PR: testPR, Issue: 3, Body: []byte("FAIL: ci-pending required check test was still pending")}); err != nil {
				t.Fatal(err)
			}
			f.head = shaB
		}, []bool{true, true}},
		{"set again after QA's PASS cleared QA's block", func(t *testing.T, f *fakePull, g *Gate) {
			f.labels, f.issue = nil, nil
			if _, err := g.PostVerdict(ctx, defect); err != nil {
				t.Fatal(err)
			}
			f.head = shaB
			if _, err := g.PostApproval(ctx, pass); err != nil {
				t.Fatal(err)
			}
			if got := blocked(f); got[0] || got[1] {
				t.Fatalf("QA's PASS left QA's block: %v", got)
			}
			f.labels, f.issue = append(f.labels, labelBlocked), append(f.issue, labelBlocked)
			f.head = shaC
		}, []bool{true, true}},
		{"beside a FAIL comment by another author", func(t *testing.T, f *fakePull, g *Gate) {
			if _, err := g.PostVerdict(ctx, defect); err != nil {
				t.Fatal(err)
			}
			for i := range f.comments {
				f.comments[i].Author = "mallory"
			}
			f.head = shaB
		}, []bool{true, true}},
		{"no login and no trusted authors", func(t *testing.T, f *fakePull, g *Gate) {
			if _, err := g.PostVerdict(ctx, defect); err != nil {
				t.Fatal(err)
			}
			f.head = shaB
		}, []bool{true, true}},
		{"the login lookup fails", func(t *testing.T, f *fakePull, g *Gate) {
			if _, err := g.PostVerdict(ctx, defect); err != nil {
				t.Fatal(err)
			}
			f.head = shaB
		}, []bool{true, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.labels, f.issue = []string{labelBlocked, labelReview}, []string{labelBlocked}
			g := newTestGate(t, f, nil, nil)
			tc.setup(t, f, g)
			// The gate keeps the login it read; the PASS of these two cases is
			// a later process, which cannot read one.
			switch tc.name {
			case "no login and no trusted authors":
				g = newTestGate(t, f, nil, func(o *Options) { o.Client = jLogin{f, nil} })
			case "the login lookup fails":
				g = newTestGate(t, f, nil, func(o *Options) { o.Client = jLogin{f, codeError{1, "HTTP 503"}} })
			}
			_, _ = g.PostApproval(ctx, pass) // a refused PASS must clear nothing either
			if got := blocked(f); got[0] != tc.want[0] || got[1] != tc.want[1] {
				t.Errorf("after the PASS pipeline:blocked on the PR, the issue = %v, want %v", got, tc.want)
			}
		})
	}
}

// test-qa-fail-verdict-814.sh AC1-AC4/AC7 (#814): post-verdict <pr> qa --fail
// posts one comment rendered from the built-in template (the qa header first,
// "**QA:** FAIL — <summary>", the details, the talos:qa-verdict marker at the
// head last), blocks the PR and the issue and drops pipeline:review. The same
// call again posts nothing but still applies the labels. A wrong role, no
// --fail, a non-numeric --issue or an empty body is refused with the verb's
// own reason, before any write. post-approval qa then posts the approval
// marker and qa:pass.
func TestRetiredJ_PostVerdictRendersOnceAndRefusesBadCalls(t *testing.T) {
	ctx := context.Background()
	body := []byte("Two criteria failed.\n\n- AC2 rejects an expired token: got 200\n- AC3 logs the refusal: no log line\n")
	args := []string{"7", "qa", "--fail", "--issue", "5", "--body-file", "-"}
	f := newFake()
	f.labels = []string{labelReview}
	gate := newTestGate(t, f, nil, nil)
	if _, err := gate.Do(ctx, "post-verdict", args, body); err != nil {
		t.Fatal(err)
	}
	same(t, "comments", len(f.comments), 1)
	lines := strings.Split(strings.TrimRight(f.comments[0].Body, "\n"), "\n")
	same(t, "first line", lines[0], "**Agent:** qa (talos)")
	text := f.comments[0].Body
	if !strings.Contains(text, "\n**QA:** FAIL — Two criteria failed.\n") || !strings.Contains(text, "- AC3 logs the refusal: no log line\n") {
		t.Errorf("rendered comment:\n%s", text)
	}
	if last := lines[len(lines)-1]; !strings.HasPrefix(last, "<!-- talos:qa-verdict sha="+shaA+" digest=") || !strings.HasSuffix(last, " -->") {
		t.Errorf("last line %q is not the qa-verdict marker at the head", last)
	}
	same(t, "PR labels", f.labels, []string{labelBlocked})
	same(t, "issue labels", f.issue, []string{labelBlocked})

	f.labels, f.issue = nil, nil
	if _, err := gate.Do(ctx, "post-verdict", args, body); err != nil {
		t.Fatalf("a repeat at the same head: %v", err)
	}
	same(t, "a repeat posts no second comment", len(f.comments), 1)
	same(t, "a repeat still blocks", []bool{contains(f.labels, labelBlocked), contains(f.issue, labelBlocked)}, []bool{true, true})

	for _, c := range []struct {
		name  string
		args  []string
		stdin string
	}{
		{"a wrong role", []string{"7", "reviewer", "--fail", "--issue", "5", "--body-file", "-"}, string(body)},
		{"no --fail", []string{"7", "qa", "--issue", "5", "--body-file", "-"}, string(body)},
		{"a non-numeric --issue", []string{"7", "qa", "--fail", "--issue", "five", "--body-file", "-"}, string(body)},
		{"an empty body", args, ""},
	} {
		f := newFake()
		_, err := newTestGate(t, f, nil, nil).Do(ctx, "post-verdict", c.args, []byte(c.stdin))
		wantCode(t, c.name, err, 1)
		if err == nil || !strings.Contains(err.Error(), "post-verdict: ") {
			t.Errorf("%s: the refusal is not the verb's own: %v", c.name, err)
		}
		if n := f.count("comment-pr") + f.count("label-pr") + f.count("label-issue"); n != 0 {
			t.Errorf("%s: %d writes", c.name, n)
		}
	}

	f = newFake()
	if _, err := newTestGate(t, f, nil, nil).Do(ctx, "post-approval", []string{"7", "qa", "--issue", "5"}, nil); err != nil {
		t.Fatal(err)
	}
	same(t, "approval comments", len(f.comments), 1)
	approval := strings.Split(strings.TrimRight(f.comments[0].Body, "\n"), "\n")
	same(t, "approval marker", approval[len(approval)-1], "<!-- talos:approval sha="+shaA+" role=qa -->")
	if !contains(f.labels, "qa:pass") {
		t.Errorf("qa:pass not applied: %v", f.labels)
	}
}

// test-qa-verdict-digest-1109.sh AC1/AC2/AC4/AC5 (#1109): the FAIL's last
// line is the qa-verdict marker at the head with the SHA-256 of the text above
// it (trailing whitespace dropped); a different body, or the same body with a
// different --summary, at the same head posts again with its own digest and
// ensures the blocked labels; a legacy sha-only marker is no duplicate.
func TestRetiredJ_QAVerdictDedupsOnHeadAndContent(t *testing.T) {
	ctx := context.Background()
	env := []byte("AC1 could not run: the browser failed to start\n\nNo code change needed.")
	real := []byte("AC3 the layout overflows at 375 px\n\nFix: max-width: 100% on .card.")
	marker := func(t *testing.T, body string) string {
		t.Helper()
		text := strings.TrimRight(body, "\n")
		i := strings.LastIndex(text, "\n")
		last, above := text[i+1:], text[:i]
		want := "<!-- talos:qa-verdict sha=" + shaA + " digest=" + hexDigest([]byte(strings.TrimRight(above, " \t\n\r\v\f"))) + " -->"
		if last != want {
			t.Errorf("last line %q, want %q", last, want)
		}
		return last
	}
	f := newFake()
	gate := newTestGate(t, f, nil, nil)
	if _, err := gate.PostVerdict(ctx, VerdictRequest{PR: testPR, Issue: 5, Body: env}); err != nil {
		t.Fatal(err)
	}
	first := marker(t, f.comments[0].Body)
	f.labels, f.issue = nil, nil
	if res, err := gate.PostVerdict(ctx, VerdictRequest{PR: testPR, Issue: 5, Body: real}); err != nil || !res.Posted {
		t.Fatalf("a different body: %+v %v", res, err)
	}
	if len(f.comments) != 2 || !strings.Contains(f.comments[1].Body, "overflows at 375 px") || marker(t, f.comments[1].Body) == first {
		t.Errorf("a different body at the same head: %d comments", len(f.comments))
	}
	same(t, "labels ensured", []bool{contains(f.labels, labelBlocked), contains(f.issue, labelBlocked)}, []bool{true, true})
	if res, err := gate.PostVerdict(ctx, VerdictRequest{PR: testPR, Issue: 5, Body: real, Summary: "another summary"}); err != nil || !res.Posted || len(f.comments) != 3 {
		t.Errorf("a different --summary: %+v %v, %d comments", res, err, len(f.comments))
	}

	f = newFake()
	f.say(testMe, "**Agent:** qa (talos)\n\n**QA:** FAIL — AC1 could not run: the browser failed to start\n\n<!-- talos:qa-verdict sha="+shaA+" -->")
	if res, err := newTestGate(t, f, nil, nil).PostVerdict(ctx, VerdictRequest{PR: testPR, Issue: 5, Body: env}); err != nil || !res.Posted || len(f.comments) != 2 {
		t.Fatalf("beside a legacy marker: %+v %v, %d comments", res, err, len(f.comments))
	}
	marker(t, f.comments[1].Body)
}

// test-qa-unverifiable.sh AC1/AC2 (#1095): under qa.unverifiable note a QA
// PASS lists an unverified prose criterion once under "Needs a human", keeps
// the approval marker last and adds qa:pass; a real failure beside it posts a
// FAIL whose summary is that failure, the criterion under the heading only; a
// ci-pending wait beside it blocks nothing. Under fail the same input is a
// plain FAIL that blocks the PR and the issue, and post-approval refuses it,
// naming the key, with no qa:pass.
func TestRetiredJ_UnverifiedProseUnderEachPolicy(t *testing.T) {
	ctx := context.Background()
	const unver = "AC2 prose unverified (no browser: Playwright is not configured)"
	only := "AC1 red@abc12345 green@head\n" + unver

	recovered := "qa-run: e2e Docker teardown busy after green tests; retrying verify.e2e once\nqa-run: e2e ok\n" + only
	clean := newFake()
	if _, err := newTestGate(t, clean, nil, nil).PostVerdict(ctx, VerdictRequest{PR: testPR, Issue: 5, Body: []byte(recovered)}); err == nil || len(clean.comments) != 0 {
		t.Fatal("a recovered teardown was accepted as a product failure")
	}

	f := newFake()
	if _, err := newTestGate(t, f, nil, nil).PostApproval(ctx, ApprovalRequest{PR: testPR, Role: "qa", Issue: 5, Body: []byte(only)}); err != nil {
		t.Fatal(err)
	}
	body := f.comments[0].Body
	lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
	if !strings.Contains(body, "### Needs a human\n\n- "+unver+"\n") || strings.Count(body, unver) != 1 ||
		lines[len(lines)-1] != "<!-- talos:approval sha="+shaA+" role=qa -->" || !contains(f.labels, "qa:pass") {
		t.Errorf("note approval: labels %v\n%s", f.labels, body)
	}

	f = newFake()
	res, err := newTestGate(t, f, nil, nil).PostVerdict(ctx, VerdictRequest{PR: testPR, Issue: 5, Body: []byte("AC1 FAIL head=fail red=fail: greet prints nothing\n" + unver)})
	if err != nil || !res.Posted {
		t.Fatalf("a real failure beside unverified prose: %+v %v", res, err)
	}
	body = f.comments[0].Body
	if !strings.Contains(body, "**QA:** FAIL — AC1 FAIL head=fail") || !strings.Contains(body, "### Needs a human\n\n- "+unver) || strings.Count(body, unver) != 1 {
		t.Errorf("real failure comment:\n%s", body)
	}

	f = newFake()
	if _, err := newTestGate(t, f, nil, nil).PostVerdict(ctx, VerdictRequest{PR: testPR, Issue: 5, Body: []byte("FAIL: ci-pending build\n" + unver)}); err != nil {
		t.Errorf("a ci-pending wait beside unverified prose: %v", err)
	}
	if len(f.comments) != 1 || contains(f.labels, labelBlocked) || contains(f.issue, labelBlocked) {
		t.Errorf("ci-pending wait: %d comments, labels %v %v", len(f.comments), f.labels, f.issue)
	}

	strict := map[string]any{"qa.unverifiable": "fail"}
	f = newFake()
	if res, err := newTestGate(t, f, strict, nil).PostVerdict(ctx, VerdictRequest{PR: testPR, Issue: 5, Body: []byte(only)}); err != nil || !res.Posted {
		t.Fatalf("fail policy verdict: %+v %v", res, err)
	}
	body = f.comments[0].Body
	if !strings.Contains(body, "**QA:** FAIL") || !strings.Contains(body, unver) || strings.Contains(body, "Needs a human") ||
		!contains(f.labels, labelBlocked) || !contains(f.issue, labelBlocked) {
		t.Errorf("fail policy verdict: labels %v %v\n%s", f.labels, f.issue, body)
	}
	f = newFake()
	_, err = newTestGate(t, f, strict, nil).PostApproval(ctx, ApprovalRequest{PR: testPR, Role: "qa", Issue: 5, Body: []byte(only)})
	wantCode(t, "fail policy approval", err, 1)
	if err == nil || !strings.Contains(err.Error(), "qa.unverifiable") || len(f.comments) != 0 || contains(f.labels, "qa:pass") {
		t.Errorf("fail policy approval: %v, %d comments, labels %v", err, len(f.comments), f.labels)
	}
}

// test-repo-guides-789.sh AC10: the default *.md waiver never waives the review
// and verify guides, a guide at a configured path, or a REVIEW.md in a sub
// folder, so an approval does not survive a change to the rules it was read by.
func TestRetiredJ_GuidesAreNeverWaived(t *testing.T) {
	for _, c := range []struct {
		file   string
		config map[string]any
		waived bool
	}{
		{"REVIEW.md", nil, false},
		{"VERIFY.md", nil, false},
		{"sub/REVIEW.md", nil, false},
		{"docs/rules.md", map[string]any{"review.guide": "docs/rules.md"}, false},
		{"docs/rules.md", nil, true},
		{"NOTES.md", nil, true},
	} {
		policy, _, err := newTestGate(t, newFake(), c.config, nil).waivers()
		if err != nil {
			t.Fatal(err)
		}
		if got := !policy.protected(c.file) && policy.waives(c.file); got != c.waived {
			t.Errorf("%s with %v: waived=%v, want %v", c.file, c.config, got, c.waived)
		}
	}
}

// test-require-roles-848.sh AC1-AC8: --require-roles fails a pull request on an
// absent label: one missing line per required role, a role required_when skips
// or the flow leaves out is never required, all fresh passes, a stale label
// still fails, the verb without the flag is unchanged, and the flag with a list
// is a usage error.
func TestRetiredJ_RequireRolesNamesTheAbsentLabels(t *testing.T) {
	when := map[string]any{"roles.required_when": map[string]any{"security": []any{"auth/**"}}}
	reviewerOnly := map[string]any{"pipeline.stages": []any{"developer", "reviewer"}}
	run := func(config map[string]any, files []string, fresh []string, args ...string) (string, error) {
		t.Helper()
		f := newFake()
		f.head, f.files = shaA, changes(files...)
		for _, a := range Approvals() {
			if contains(fresh, a.Role) {
				f.labels = append(f.labels, a.Label)
				f.say(testMe, approvalMarker(shaA, a.Role))
			} else if contains(fresh, "stale-"+a.Role) {
				f.labels = append(f.labels, a.Label)
				f.say(testMe, approvalMarker(shaB, a.Role))
			}
		}
		out, err := newTestGate(t, f, config, nil).Do(context.Background(), "check-approval-sha", append([]string{"9"}, args...), nil)
		return string(out), err
	}
	missing := func(out string) []string {
		var roles []string
		for _, line := range strings.Split(out, "\n") {
			if role, ok := strings.CutPrefix(line, "missing role="); ok {
				roles = append(roles, strings.Fields(role)[0])
			}
		}
		return roles
	}
	for _, c := range []struct {
		name         string
		config       map[string]any
		files, fresh []string
		missing      []string
		code         int
		want         string
	}{
		{"no labels", nil, []string{"lib/a.go"}, nil, []string{"qa", "reviewer", "security", "docs"}, 1, ""},
		{"one fresh label", nil, []string{"lib/a.go"}, []string{"reviewer"}, []string{"qa", "security", "docs"}, 1, ""},
		{"required_when skips security", when, []string{"lib/a.go"}, []string{"qa", "reviewer", "docs"}, nil, 0, allCurrent},
		{"required_when matches security", when, []string{"auth/a.go"}, []string{"qa", "reviewer", "docs"}, []string{"security"}, 1, ""},
		{"a role the flow leaves out", reviewerOnly, []string{"lib/a.go"}, []string{"reviewer"}, nil, 0, allCurrent},
		{"every required role fresh", nil, []string{"lib/a.go"}, []string{"qa", "reviewer", "security", "docs"}, nil, 0, allCurrent},
		{"a stale label", reviewerOnly, []string{"lib/a.go"}, []string{"stale-reviewer"}, nil, 1, "stale role=reviewer"},
	} {
		out, err := run(c.config, c.files, c.fresh, "--require-roles", "--stale-list")
		if c.code == 0 && err != nil || c.code != 0 && exitCode(err) != c.code {
			t.Errorf("%s: error %v, want status %d", c.name, err, c.code)
		}
		if !slices.Equal(missing(out), c.missing) || !strings.Contains(out, c.want) {
			t.Errorf("%s: out %q, want missing %v and %q", c.name, out, c.missing, c.want)
		}
	}

	out, err := run(nil, []string{"lib/a.go"}, nil)
	if err != nil || strings.Contains(out, "missing role=") || strings.Contains(out, allCurrent) {
		t.Errorf("no labels without the flag: %q, %v; want status 0 and no pass", out, err)
	}
	out, err = run(nil, []string{"lib/a.go"}, []string{"reviewer"}, "--require-roles", "--evidence-list")
	wantCode(t, "--require-roles with --evidence-list", err, 2)
	if strings.Contains(out, allCurrent) {
		t.Errorf("a usage error printed %q", out)
	}
}

// test-required-when-835.sh AC9: roles.required_when leaves check-approval-sha
// as it was: --stale-list prints the same with the key set, and the approval of
// a role the key skips is still judged against the head.
func TestRetiredJ_CheckApprovalIgnoresRequiredWhen(t *testing.T) {
	run := func(config map[string]any) (string, error) {
		f := newFake()
		f.head, f.files = shaA, changes("lib/a.go")
		f.labels = []string{"review:approved", "security:approved"}
		f.say(testMe, approvalMarker(shaA, "reviewer"))
		f.say(testMe, approvalMarker(shaB, "security"))
		out, err := newTestGate(t, f, config, nil).Do(context.Background(), "check-approval-sha", []string{"9", "--stale-list"}, nil)
		return string(out), err
	}
	off, offErr := run(nil)
	on, onErr := run(map[string]any{"roles.required_when": map[string]any{"security": []any{"auth/**"}}})
	if on != off || exitCode(onErr) != exitCode(offErr) {
		t.Errorf("the key changed the answer: %q (%v) against %q (%v)", on, onErr, off, offErr)
	}
	if !strings.Contains(on, "stale role=security label=security:approved") || exitCode(onErr) != 1 {
		t.Errorf("a skipped role's approval was not judged against the head: %q, %v", on, onErr)
	}
}

// test-review-convergence.sh AC34: the history of findings holds the same
// tagged finding from reviewer, security and adversarial as one task, first
// unresolved, then duplicates; a slug-less finding and a path with a space are
// each recorded; findings that cannot be read are recorded as unreadable,
// never as reviewed.
func TestRetiredJ_FindingHistoryOfEveryReviewRole(t *testing.T) {
	const one = "- [Important] app.py:10-20 — the timer fires twice [cause=timer-expiry; fix=cancel; test=reload-once]"
	record := func(log *string, role string, lines ...string) []FindingOutcome {
		rows := Outcomes(OutcomeInput{Repo: "acme/widget", Issue: 9, PR: 12, Role: role, Head: shaA, Lines: lines,
			Now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), History: ReadHistory(strings.NewReader(*log), "acme/widget", 9, 12)})
		for _, r := range rows {
			*log += r.Line() + "\n"
		}
		return rows
	}
	log := ""
	var got []string
	tasks := map[string]bool{}
	for _, role := range []string{"reviewer", "security", "adversarial"} {
		verdict := "FINDINGS: 1"
		if role == "reviewer" {
			verdict = "CHANGES: 1 finding"
		}
		for _, r := range record(&log, role, verdict, one) {
			got = append(got, r.Stage+":"+r.Outcome)
			tasks[r.Task] = true
		}
	}
	if !slices.Equal(got, []string{"reviewer:unresolved", "security:duplicate", "adversarial:duplicate"}) || len(tasks) != 1 {
		t.Errorf("history %v over %d tasks, want one task with three reporters", got, len(tasks))
	}

	log = ""
	rows := record(&log, "security", "FINDINGS: 2", "- [Important] app.py:3 — no slugs here", "- [Important] docs/user guide.md:7 — a stale step")
	if len(rows) != 2 || rows[0].Outcome != "unresolved" || rows[1].Outcome != "unresolved" {
		t.Errorf("slug-less and spaced findings: %+v", rows)
	}
	log = ""
	rows = record(&log, "security", "FINDINGS: 1", "- [Important] app.py — the timer fires twice")
	if len(rows) != 1 || rows[0].Outcome != "unreadable" {
		t.Errorf("unreadable findings: %+v", rows)
	}
}

// jLostLabel is a provider that accepts a label write and never applies it.
type jLostLabel struct{ *fakePull }

func (j jLostLabel) Do(ctx context.Context, verb string, args []string, stdin []byte) ([]byte, error) {
	if verb == "label-pr" {
		j.log = append(j.log, verb)
		return nil, nil
	}
	return j.fakePull.Do(ctx, verb, args, stdin)
}

// test-single-verbs.sh (#549): post-approval verifies its own stamp and says
// so in ONE result line. A good stamp ends "; stamp ok"; another role's
// approval stale at an older head is that role's to clear, so the line reads
// "stamp ok (stale elsewhere: qa)"; the duplicate path (marker already there)
// verifies too; and a label that never lands is "stamp FAILED", exit 1, on a
// line that names the role.
func TestRetiredJ_PostApprovalVerifiesItsOwnStamp(t *testing.T) {
	ctx := context.Background()
	oneLine := func(what, line string) {
		t.Helper()
		if line == "" || strings.Contains(line, "\n") {
			t.Errorf("%s: the result is %q, want one line", what, line)
		}
	}
	f := newFake()
	gate := newTestGate(t, f, nil, nil)
	if _, err := gate.PostApproval(ctx, ApprovalRequest{PR: testPR, Role: "qa", Issue: 3}); err != nil {
		t.Fatal(err)
	}
	f.head = shaB
	req := ApprovalRequest{PR: testPR, Role: "reviewer", Body: []byte("looks good\n" + covered(shaB)), Judgment: Judgment{Head: shaB}}
	res, err := gate.PostApproval(ctx, req)
	if err != nil || !res.Stamped || !strings.HasSuffix(res.Line, "; stamp ok (stale elsewhere: qa)") || strings.Contains(res.Line, "FAILED") {
		t.Errorf("another role's stale approval: %+v %v, want stamp ok (stale elsewhere: qa)", res, err)
	}
	oneLine("stale elsewhere", res.Line)
	res, err = gate.PostApproval(ctx, req)
	if err != nil || res.Posted || !res.Stamped || !strings.Contains(res.Line, "already present") || !strings.Contains(res.Line, "stamp ok") {
		t.Errorf("the duplicate path: %+v %v, want already present and stamp ok", res, err)
	}
	oneLine("duplicate", res.Line)

	lost := jLostLabel{newFake()}
	gate, err = NewGate(Options{Client: lost, Config: lookup(nil), Pulls: lost.fakePull, RetryDelay: -1,
		ParallelCI: func(context.Context) (bool, error) { return false, nil },
		DocsPushed: func(context.Context, string, string) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	res, err = gate.PostApproval(ctx, ApprovalRequest{PR: testPR, Role: "qa", Issue: 3})
	wantCode(t, "a label that never lands", err, 1)
	if res.Stamped || !strings.Contains(res.Line, "stamp FAILED") || strings.Contains(res.Line, "stamp ok") || !strings.Contains(res.Line, "qa") {
		t.Errorf("a label that never lands: %+v, want a stamp FAILED line naming qa", res)
	}
	oneLine("failed stamp", res.Line)
}

// test-stamp-recovery.sh NG: with no spec generation, a trusted QA FAIL as
// its comment's last line, at the same head, spends the PASS before it: the
// PASS is no longer recoverable evidence until a fresh trusted PASS follows.
// A FAIL from before digests spends it too; a stranger's PASS, a PASS quoted
// inside the FAIL, or a PASS quoted above other text after the FAIL restores
// nothing.
func TestRetiredJ_SameHeadQAFailSpendsThePass(t *testing.T) {
	pass := approvalMarker(shaA, "qa")
	failed := "AC1 failed\n\n<!-- talos:qa-verdict sha=" + shaA + " digest=" + strings.Repeat("0", 64) + " -->"
	oldFail := "AC1 failed\n\n<!-- talos:qa-verdict sha=" + shaA + " -->"
	type say struct{ who, body string }
	for _, c := range []struct {
		name   string
		thread []say
		want   string
	}{
		{"a lone PASS", []say{{testMe, pass}}, "lost"},
		{"PASS then FAIL", []say{{testMe, pass}, {testMe, failed}}, "missing"},
		{"a fresh PASS after the FAIL", []say{{testMe, pass}, {testMe, failed}, {testMe, pass}}, "lost"},
		{"a FAIL from before digests", []say{{testMe, pass}, {testMe, oldFail}}, "missing"},
		{"a stranger's PASS after the FAIL", []say{{testMe, pass}, {testMe, failed}, {"eve", pass}}, "missing"},
		{"a FAIL quoting the PASS on its own line", []say{{testMe, pass}, {testMe, pass + "\n" + failed}}, "missing"},
		{"a PASS quoted after the FAIL", []say{{testMe, pass}, {testMe, failed}, {testMe, pass + "\nquoted above"}}, "missing"},
	} {
		f := newFake()
		for _, s := range c.thread {
			f.say(s.who, s.body)
		}
		rows, _, err := newTestGate(t, f, nil, nil).EvidenceList(context.Background(), testPR, shaA)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		state := "absent"
		for _, r := range rows {
			if r.Role == "qa" {
				state = r.State
			}
		}
		if state != c.want {
			t.Errorf("%s: QA evidence %s, want %s", c.name, state, c.want)
		}
	}
}

// test-stamp-recovery.sh AC1/AC2 (#521): the evidence list names every
// contract approval role once: present when its label is on the PR, lost when
// the label is gone but the exact marker post-approval writes, by a trusted
// author, as its comment's last line, pins the current head; missing
// otherwise. A marker not last, from a stranger, with an abbreviated sha or at
// an older head is no evidence.
func TestRetiredJ_EvidenceListTellsPresentLostAndMissing(t *testing.T) {
	list := func(f *fakePull) map[string]string {
		t.Helper()
		rows, _, err := newTestGate(t, f, nil, nil).EvidenceList(context.Background(), testPR, shaA)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, r := range rows {
			if _, twice := got[r.Role]; twice {
				t.Errorf("role %s listed twice", r.Role)
			}
			got[r.Role] = r.Label + " " + r.State
		}
		return got
	}
	f := newFake()
	f.labels = []string{"qa:pass"}
	f.say(testMe, "good\n"+approvalMarker(shaA, "reviewer"))
	got := list(f)
	for role, want := range map[string]string{"qa": "qa:pass present", "reviewer": "review:approved lost", "security": "security:approved missing"} {
		if got[role] != want {
			t.Errorf("role %s: %q, want %q (all %v)", role, got[role], want, got)
		}
	}
	if len(got) != 5 {
		t.Errorf("%d roles listed (%v), want the five contract approval roles", len(got), got)
	}

	f = newFake()
	f.say(testMe, "good\n"+approvalMarker(shaA, "reviewer")+"\nan added line")
	f.say("mallory", "good\n"+approvalMarker(shaA, "security"))
	f.say(testMe, "good\n"+approvalMarker(shaA[:7], "docs"))
	f.say(testMe, "good\n"+approvalMarker(shaB, "adversarial"))
	f.say(testMe, "good\n"+approvalMarker(shaA, "qa"))
	got = list(f)
	for role, why := range map[string]string{"reviewer": "a marker that is not its comment's last line", "security": "a stranger's marker",
		"docs": "an abbreviated sha", "adversarial": "a marker at an older head"} {
		if !strings.HasSuffix(got[role], " missing") {
			t.Errorf("%s gave %s %q, want missing", why, role, got[role])
		}
	}
	if got["qa"] != "qa:pass lost" {
		t.Errorf("control: the qa marker at the head gave %q, want lost", got["qa"])
	}
}

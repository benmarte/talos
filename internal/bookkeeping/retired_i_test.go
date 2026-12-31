package bookkeeping

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// bookkeeping (tests/retired-audit.tsv names each one), with the same inputs
// and expected outcomes.

const retiredIHeader = "**Agent:** {role} (talos)"

// said is a stage comment of role: the header, a blank line and the body.
func retiredISaid(role, body string) string { return "**Agent:** " + role + " (talos)\n\n" + body }

// parked reads a blocked pull request's thread as `talos run --issue` does
// before it resumes: every comment is the bot's, nobody answered a question.
func retiredIParked(t *testing.T, bodies ...string) Parked {
	t.Helper()
	var list []comment
	for _, b := range bodies {
		list = append(list, comment{login: "bot", body: b, text: true})
	}
	p, err := readParked(list, trust{on: true, logins: map[string]bool{"bot": true}}, retiredIHeader, false)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

const retiredIFinding = "- [Important] scripts/x.sh:12 — asserts nothing (the-blocked-finding)"

// test-blocked-resume-freeform-1129.sh AC1-AC5 (#1129): a review-blocked pull
// request resumes from any review role's free-form finding: a "changes needed"
// heading or bold line in any case, a bare `FINDINGS: n` or `CHANGES: n` line
// with n above zero, and not only from the last stage comment. A role's newer
// APPROVED supersedes its finding, and a finding another stage already followed
// is not taken again.
func TestRetiredIBlockedResumeReadsFreeFormFindings(t *testing.T) {
	for _, c := range []struct {
		name   string
		thread []string
		role   string
	}{
		{"AC1 a '## Review: changes needed' heading", []string{retiredISaid("reviewer", "## Review: changes needed (draft review, 2 findings)\n"+retiredIFinding)}, "reviewer"},
		{"AC1 a bold '**Review: changes needed**'", []string{retiredISaid("reviewer", "**Review: changes needed**\n"+retiredIFinding)}, "reviewer"},
		{"AC1 'Changes Needed' in any case", []string{retiredISaid("reviewer", "## Review: Changes Needed\n"+retiredIFinding)}, "reviewer"},
		{"AC2 a bare 'FINDINGS: 2' line", []string{retiredISaid("adversarial", "FINDINGS: 2\n"+retiredIFinding)}, "adversarial"},
		{"AC2 a bare 'CHANGES: 1' line", []string{retiredISaid("reviewer", "Draft review of the head.\nCHANGES: 1\n"+retiredIFinding)}, "reviewer"},
		{"AC2 a bare 'FINDINGS: 0' line", []string{retiredISaid("security", "FINDINGS: 0")}, ""},
		{"AC3 a later adversarial note does not hide the reviewer finding", []string{
			retiredISaid("reviewer", "**Review:** CHANGES — 1 finding\n"+retiredIFinding), retiredISaid("adversarial", "A free-form note on the head, no verdict line.")}, "reviewer"},
		{"AC3 the first review role with a finding wins", []string{
			retiredISaid("reviewer", "**Review:** CHANGES — 1 finding"), retiredISaid("security", "**Security:** FINDINGS — 1 finding\n"+retiredIFinding),
			retiredISaid("adversarial", "A free-form note.")}, "reviewer"},
		{"AC4 a reviewer CHANGES then APPROVED", []string{
			retiredISaid("reviewer", "**Review:** CHANGES — 1 finding\n"+retiredIFinding), retiredISaid("reviewer", "**Review:** APPROVED — fixed")}, ""},
		{"AC5 a finding followed by a developer stage comment", []string{
			retiredISaid("reviewer", "**Review:** CHANGES — 1 finding\n"+retiredIFinding), retiredISaid("developer", "Fixed the finding and pushed.")}, ""},
	} {
		p := retiredIParked(t, c.thread...)
		if p.Role != c.role {
			t.Errorf("%s: role %q, want %q", c.name, p.Role, c.role)
		}
		if c.role != "" && strings.Contains(c.thread[0], "the-blocked-finding") && !strings.Contains(string(p.Summary), "(the-blocked-finding)") {
			t.Errorf("%s: the finding text is not handed over: %q", c.name, p.Summary)
		}
	}
}

// test-blocked-resume-first-role-1163.sh (#1163): the resumed round is the
// first review role with findings, in reviewer, security, adversarial order,
// and the developer gets every such role's findings, each under its own
// "<role> findings:" line in that order. A role whose newer approval replaced
// its finding adds nothing.
func TestRetiredIBlockedResumeTakesTheFirstRoleWithFindings(t *testing.T) {
	rev := "**Review:** CHANGES — 1 finding\n\n- [Important] scripts/x.sh:12 — asserts nothing (the-reviewer-marker)"
	sec := "**Security:** FINDINGS — 1 finding\n\n- [Important] scripts/y.sh:3 — leaks a token (the-security-marker)"
	adv := "**Adversarial:** FINDINGS — 1 finding\n\n- [Important] scripts/z.sh:9 — races (the-adversarial-marker)"

	p := retiredIParked(t, retiredISaid("reviewer", rev), retiredISaid("security", sec), retiredISaid("adversarial", "A free-form note on the head, no verdict line."))
	text := string(p.Summary)
	if p.Role != "reviewer" {
		t.Errorf("AC1: role %q, want reviewer", p.Role)
	}
	at := []int{strings.Index(text, "reviewer findings:"), strings.Index(text, "(the-reviewer-marker)"),
		strings.Index(text, "security findings:"), strings.Index(text, "(the-security-marker)")}
	for i, n := range at {
		if n < 0 || i > 0 && n < at[i-1] {
			t.Errorf("AC3: the findings are not each under their role line in role order: %v in %q", at, text)
			break
		}
	}
	if strings.Contains(text, "A free-form note on the head") {
		t.Errorf("AC3: a role with no finding added a block: %q", text)
	}

	if p := retiredIParked(t, retiredISaid("security", sec), retiredISaid("adversarial", adv)); p.Role != "security" {
		t.Errorf("AC2: role %q, want security", p.Role)
	}

	p = retiredIParked(t, retiredISaid("reviewer", rev), retiredISaid("reviewer", "**Review:** APPROVED — fixed"), retiredISaid("security", sec))
	if p.Role != "security" || strings.Contains(string(p.Summary), "(the-reviewer-marker)") {
		t.Errorf("AC4: role %q, summary %q", p.Role, p.Summary)
	}
}

// test-board-sync.sh AC6 (#523): the fix-round redispatch moves the card back
// to In progress; a board write that fails or cannot be verified is one
// `warn reason=board-failed` line and leaves the verdict a redispatch.
func TestRetiredIFixRoundBoardFailureIsOneWarn(t *testing.T) {
	for name, board := range map[string]func() (BoardAnswer, error){
		"a failed write":     func() (BoardAnswer, error) { return BoardAnswer{}, errors.New("board write refused") },
		"an unverified move": func() (BoardAnswer, error) { return BoardAnswer{Unverified: true}, nil },
	} {
		w := newWorld(t)
		w.env.Board = func(_ context.Context, issue int, column string) (BoardAnswer, error) {
			w.log("board %d %s", issue, column)
			return board()
		}
		w.say("record-attempt", "stage=qa count=1 total=3")
		a := w.keeper(t).Gate(context.Background(), GateAsk{Issue: 42, Stage: "qa", PR: 57})
		if !strings.HasPrefix(a.Output, "verdict=redispatch\n") || strings.Count(a.Output, "warn reason=board-failed issue=42") != 1 {
			t.Errorf("%s: output %q", name, a.Output)
		}
		if w.calls("board 42 In progress") != 1 {
			t.Errorf("%s: journal %q", name, w.journal)
		}
	}
}

// render fills a comment template of the repository the way the stages do.
func retiredIRender(t *testing.T, name string, values map[string]string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "templates", "comments", name+".md"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(os.Expand(string(data), func(key string) string {
		v, ok := values[key]
		if !ok {
			t.Fatalf("%s.md uses ${%s}, which the test does not fill", name, key)
		}
		return v
	}))
}

// test-blocked-template-resume.sh AC1, AC3-AC5 (#711, #639): the comment bodies
// the profiles post, rendered from templates/comments, are read as findings:
// blocked.md, a security-signoff FINDINGS and a review-signoff CHANGES resume,
// as do the free-form bold and heading shapes agents write. A review-signoff
// APPROVED, a developer's Blocked comment and an APPROVED whose notes mention
// FINDINGS do not. (AC2, the owner's answer, is TestParkedQuestion.)
func TestRetiredIBlockedResumeReadsTheTemplates(t *testing.T) {
	const finding = "1. scripts/x.sh:12 asserts nothing (the-blocked-finding)"
	fill := func(role, verdict, summary string) map[string]string {
		return map[string]string{
			"HEADER": "**Agent:** " + role + " (talos)", "ISSUE": "9", "PR": "12", "VERDICT": verdict, "SUMMARY": summary,
			"DETAILS": finding, "BLOCKED_BY": "scripts/x.sh:12 (interpreted)", "ATTENTION_REPORT": "scripts/x.sh:12 asserts nothing",
		}
	}
	for _, c := range []struct {
		name, body, role string
	}{
		{"AC1 blocked.md from the reviewer", retiredIRender(t, "blocked", fill("reviewer", "", "2 findings: scripts/x.sh:12 asserts nothing")), "reviewer"},
		{"AC3 review-signoff APPROVED", retiredIRender(t, "review-signoff", fill("reviewer", "APPROVED", "looks fine")), ""},
		{"AC3 blocked.md from the developer", retiredIRender(t, "blocked", fill("developer", "", "1 finding: the build needs a secret")), ""},
		{"AC4 security-signoff FINDINGS", retiredIRender(t, "security-signoff", fill("security", "FINDINGS", "1 finding")), "security"},
		{"AC4 review-signoff CHANGES", retiredIRender(t, "review-signoff", fill("reviewer", "CHANGES", "1 finding")), "reviewer"},
		{"AC5 '**Adversarial review: FINDINGS (1 blocking)**'", "**Agent:** adversarial (talos)\n**Adversarial review: FINDINGS (1 blocking)** on draft head a4f9.\n" + finding, "adversarial"},
		{"AC5 '## Security review: FINDINGS (1)'", "**Agent:** security (talos)\n## Security review: FINDINGS (1)\n" + finding, "security"},
		{"AC5 APPROVED with notes that mention FINDINGS", "**Agent:** reviewer (talos)\n**Review:** APPROVED, 0 blocking findings.\n**Non-blocking notes:**\n- [Nit] a note that mentions FINDINGS in passing", ""},
	} {
		p := retiredIParked(t, c.body)
		if p.Role != c.role {
			t.Errorf("%s: role %q, want %q", c.name, p.Role, c.role)
		}
		if c.role != "" && !strings.Contains(string(p.Summary), "(the-blocked-finding)") {
			t.Errorf("%s: the finding text is not handed over: %q", c.name, p.Summary)
		}
	}
}

// test-design-reply-fix-round.sh (#1424): the owner's reply to a "Design
// decision needed" question reaches the developer's fix round as data, after
// the blocking findings; a stranger's comment after the question never does,
// and a fix round with no question gets no reply block.
func TestRetiredIOwnerReplyFollowsTheFindings(t *testing.T) {
	review := retiredISaid("reviewer", "**Review:** CHANGES — 1 finding\n\n- [Important] scripts/x.sh:12 — asserts nothing (the-reviewer-marker)")
	question := "Design decision needed: reviewer blocked PR #12 on scripts/x.sh in 2 rounds running. Which design should the next fix round implement?\n\n<!-- talos:needs-owner -->"
	reply := "Use the second design: keep the parser (the-owner-reply)."
	parked := func(answered bool, thread ...[2]string) Parked {
		t.Helper()
		var list []comment
		for _, c := range thread {
			list = append(list, comment{login: c[0], body: c[1], text: true})
		}
		p, err := readParked(list, trust{on: true, logins: map[string]bool{"owner": true}}, retiredIHeader, answered)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := parked(true, [2]string{"owner", review}, [2]string{"owner", question}, [2]string{"stranger", "the-stranger-text"}, [2]string{"owner", reply})
	text := string(p.Summary)
	findings, answer, said := strings.Index(text, "(the-reviewer-marker)"), strings.Index(text, "The owner answered the design question:"), strings.Index(text, reply)
	if p.Role != "reviewer" || findings < 0 || answer < findings || said < answer {
		t.Errorf("AC1 the findings, then the owner's reply: role %q, %q", p.Role, text)
	}
	if strings.Contains(text, "the-stranger-text") {
		t.Errorf("AC3 a stranger's reply is in the round: %q", text)
	}
	p = parked(false, [2]string{"owner", review})
	if text := string(p.Summary); p.Role != "reviewer" || !strings.Contains(text, "(the-reviewer-marker)") || strings.Contains(text, "The owner answered the design question:") {
		t.Errorf("AC4 a round with no question: role %q, %q", p.Role, text)
	}
}

// test-designer-stage.sh AC6 (#1658): `done designer` takes no verdict; a run
// that added the design records no attempt, one that left the spec without a
// design records one (so the router does not send the designer on that spec
// again); the spec is checked as done pm checks it, unless there is no PM in
// the flow to send a refusal back to.
func TestRetiredIDoneDesignerOneRunPerSpec(t *testing.T) {
	const spec = "**PM spec:** login\n\n**Acceptance criteria:**\n- [ ] AC1 a login with a bad MFA code is refused (test)\n\n**Tests:** `tests/test-login.sh`"
	const design = "\n\n## Design\nkind: flow\n\n```mermaid\nflowchart LR\n  login --> mfa{code ok?}\n```\n\nThe MFA check moves before the session."
	done := func(body string, verdict string, pm bool, check string) (*world, Result) {
		t.Helper()
		w := newWorld(t)
		doc, err := json.Marshal(map[string]any{"body": "Plain body.", "labels": []any{}, "comments": []any{map[string]any{"body": body}}})
		if err != nil {
			t.Fatal(err)
		}
		w.say("view-issue", string(doc))
		w.env.StageApplies = func(_ context.Context, stage string, _ []byte) (bool, error) { return stage != "pm" || pm, nil }
		checked := 0
		w.env.SpecCheck = func(context.Context, []byte, bool) (Check, error) {
			checked++
			if check != "" {
				return Check{Code: 1, Out: "spec-check: refused " + check + ": no tests line\n"}, nil
			}
			return Check{Out: "spec-check: ok\n"}, nil
		}
		r := w.keeper(t).Done(context.Background(), Done{Role: "designer", Issue: 22, Verdict: verdict, Summary: []byte("design: done")})
		if !pm && checked != 0 {
			t.Errorf("a spec was checked with no PM in the flow: %d checks", checked)
		}
		return w, r
	}
	if _, r := done(spec+design, "CLEAR", true, ""); r.Stop != "reason=verdict-invalid" || r.Exit != 2 {
		t.Errorf("done designer takes no verdict: %+v", r)
	}
	if w, r := done(spec+design, "", true, ""); !r.OK || w.calls("record-attempt") != 0 {
		t.Errorf("a run that added the design: %+v, journal %q", r, w.journal)
	}
	if _, r := done(spec+design, "", true, "tests-line-missing"); r.SpecCheck != "tests-line-missing" {
		t.Errorf("done designer checks the spec as done pm does: %+v", r)
	}
	if w, r := done(spec, "", true, ""); !r.OK || w.calls("record-attempt 22 designer") != 1 {
		t.Errorf("a run that left no design: %+v, journal %q", r, w.journal)
	}
	if w, r := done("**PM spec:**\n\nPlain body."+design, "", false, "tests-line-missing"); r.SpecCheck != "" || w.calls("record-attempt 22 pm") != 0 {
		t.Errorf("done designer sends nothing back to an absent PM: %+v, journal %q", r, w.journal)
	}
}

// test-fix-on-first-findings.sh AC2 and AC5 (#833): with
// roles.fix_on_first_findings on, a review role's findings on a non-draft PR
// answer next=batch (one fix round for every finding), as on a draft; with the
// key off they answer a fix round of that stage.
func TestRetiredIFixOnFirstFindingsBatchesTheReview(t *testing.T) {
	for role, verdict := range map[string]string{"reviewer": "CHANGES", "security": "FINDINGS", "adversarial": "FINDINGS"} {
		for key, want := range map[any]string{true: "batch", false: "fix-round stage=" + role, nil: "fix-round stage=" + role} {
			w := newWorld(t)
			if key != nil {
				w.cfg["roles.fix_on_first_findings"] = key
			}
			r := w.keeper(t).Done(context.Background(), Done{Role: role, Issue: 42, PR: 57, Verdict: verdict, Summary: []byte("findings\n")})
			if !r.OK || r.Next != want {
				t.Errorf("%s with the key %v: %+v, want next=%s", role, key, r, want)
			}
		}
	}
}

// test-next-review-before-fix.sh (#1673) AC2, AC3: a needed role with no
// verdict at all is reviewed before the fix round and nothing is counted; with
// every needed role's verdict on the head the gate goes to the fix round.
func TestRetiredIReviewBeforeTheFixRound(t *testing.T) {
	gate := func(verdicts string) (*world, GateAnswer) {
		w := newWorld(t)
		w.commentsOn()
		w.say("pr-head", headA)
		w.say("view-pr", `{"labels":[]}`)
		w.say("check-approval-sha", verdicts)
		return w, w.keeper(t).Gate(context.Background(), GateAsk{Issue: 42, Stage: "reviewer", PR: 57})
	}
	w, a := gate("verdict role=reviewer kind=reviewed sha=" + headA)
	if a.Output != "verdict=review-first\nstage=security\n" || w.calls("record-attempt") != 0 {
		t.Errorf("AC2 no security verdict at all: %q, %d attempts", a.Output, w.calls("record-attempt"))
	}
	w, a = gate("verdict role=reviewer kind=reviewed sha=" + headA + "\nverdict role=security kind=approval sha=" + headA)
	if strings.Contains(a.Output, "review-first") || w.calls("record-attempt") != 1 {
		t.Errorf("AC3 every verdict on the head: %q, %d attempts", a.Output, w.calls("record-attempt"))
	}
}

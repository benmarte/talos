package prompt

import (
	"strings"
	"testing"
)

const checklistSpec1722 = "**PM spec:** x\n- [ ] AC1 Title is at most 10 characters and 12 bytes\n- [ ] AC2 Retry after a state change"

// AC31 scope: the checklist is the developer's first-pass block only. Every
// other role's first prompt and a developer fix round carry none, and ask for
// no spec read at all (a spec that would yield a checklist is on offer each
// time). A developer first prompt carries the block once, after the template
// body, for exactly one extra view-issue --spec call.
func TestRiskChecklistOnlyInDeveloperFirstPrompt1722(t *testing.T) {
	others := []struct {
		name string
		req  Request
	}{
		{"reviewer", Request{Role: "reviewer", PR: 77, Issue: 468}},
		{"security", Request{Role: "security", PR: 77, Issue: 468}},
		{"validator", Request{Role: "validator", Issue: 468}},
		{"qa", Request{Role: "qa", PR: 77, Issue: 468, QA: &QAPolicy{}}},
		{"docs", Request{Role: "docs", PR: 77, Issue: 468}},
		{"developer fix round", Request{Role: "developer", Issue: 468, PR: 77, Shape: FixRound, Prior: []byte("x")}},
	}
	for _, c := range others {
		b := newBench(t)
		b.client.answers["view-issue"] = say(asJSON(t, fields{"body": checklistSpec1722}))
		text := string(b.render(t, c.req).Prompt)
		hasNot(t, text, "Risk checklist", "<ID> test:", "R1-")
		if n := b.client.count("view-issue"); n != 0 {
			t.Errorf("%s: %d view-issue calls, want none", c.name, n)
		}
	}

	b := newBench(t)
	b.client.answers["view-issue"] = say(asJSON(t, fields{"body": checklistSpec1722}))
	text := string(b.render(t, Request{Role: "developer", Issue: 468}).Prompt)
	if n := strings.Count(text, "Risk checklist"); n != 1 {
		t.Errorf("developer first prompt has %d checklist blocks, want 1", n)
	}
	if n := b.client.count("view-issue"); n != 1 {
		t.Errorf("developer first render made %d view-issue calls, want 1", n)
	}
	// The same render without criteria is the template body alone; the block
	// is appended after it and nothing of the body moved.
	plain := newBench(t)
	plain.client.answers["view-issue"] = say(`{"number":468,"body":"stub body","comments":[]}`)
	body := strings.TrimRight(string(plain.render(t, Request{Role: "developer", Issue: 468}).Prompt), "\n")
	if at := strings.Index(text, "Risk checklist"); at < len(body) || !strings.HasPrefix(text, body) {
		t.Errorf("block at %d, body is %d bytes; the block does not follow the body", at, len(body))
	}
}

// AC31: the developer brief of a first pass carries the bounded checklist the
// spec's criteria yield, read through the existing view-issue read (no model
// round); a spec without criteria, an unreadable spec and a fix round add none.
func TestDeveloperBriefCarriesRiskChecklist1722(t *testing.T) {
	spec := "**PM spec:** x\n- [ ] AC1 Title is at most 10 characters and 12 bytes\n- [ ] AC2 Retry after a state change"
	b := newBench(t)
	b.client.answers["view-issue"] = say(asJSON(t, fields{"body": spec}))
	text := string(b.render(t, Request{Role: "developer", Issue: 468}).Prompt)
	has(t, text, "Risk checklist (at most 6", "- R1-", "AC1 Title is at most 10 characters and 12 bytes", "<ID> test: <test name>")

	for _, answer := range []answer{say(`{"number":468,"body":"stub body","comments":[]}`), fails(1, "")} {
		b := newBench(t)
		b.client.answers["view-issue"] = answer
		hasNot(t, string(b.render(t, Request{Role: "developer", Issue: 468}).Prompt), "Risk checklist")
	}
	b = newBench(t)
	b.client.answers["view-issue"] = say(asJSON(t, fields{"body": spec}))
	hasNot(t, string(b.render(t, Request{Role: "developer", Issue: 468, PR: 77, Shape: FixRound, Prior: []byte("x")}).Prompt), "Risk checklist")
}

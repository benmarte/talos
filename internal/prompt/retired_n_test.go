package prompt

import (
	"strings"
	"testing"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// the stage prompts (tests/retired-audit.tsv names each one), with the same
// inputs and expected outcomes.

// test-verify-timeout-cap.sh AC1-AC4 (#674): a claude stage's prompt never
// states a verify timeout above the harness's 600000 ms foreground cap, and
// says so once in a warning; at the cap, or on another runner, the configured
// value stands and nothing is said.
func TestRetiredN_VerifyTimeoutIsClampedForClaude(t *testing.T) {
	for _, c := range []struct {
		name, timeout, runner, want string
		warned                      bool
	}{
		{"claude over the cap", "900000", "claude", "600000", true},
		{"claude at the cap", "600000", "claude", "600000", false},
		{"claude under the cap", "300000", "claude", "300000", false},
		{"codex over the cap", "900000", "codex", "900000", false},
	} {
		for _, role := range []string{"qa", "developer"} {
			b := newBench(t)
			b.config["verify.timeout_ms"] = c.timeout
			b.config["agents.runner"] = c.runner
			req := Request{Role: role, Issue: 22, PR: 77, QA: &QAPolicy{}}
			if role == "developer" {
				req.PR = 0
			}
			res := b.render(t, req)
			text := string(res.Prompt)
			if !strings.Contains(text, c.want) || c.want != c.timeout && strings.Contains(text, c.timeout) {
				t.Errorf("%s, %s: the prompt does not state %s", c.name, role, c.want)
			}
			warnings := 0
			for _, w := range res.Warnings {
				if strings.Contains(w, "foreground cap of 600000 ms") {
					warnings++
				}
			}
			if c.warned && warnings != 1 || !c.warned && warnings != 0 {
				t.Errorf("%s, %s: %d cap warnings: %q", c.name, role, warnings, res.Warnings)
			}
		}
	}
}

// test-threat-spec-1088.sh AC1/AC6: the threat prompt asks for no comment
// header (the comment it causes must start with **PM spec:** or the router
// never sees the spec and dispatches the threat stage again), while the other
// commenting roles keep their Comment header line.
func TestRetiredN_ThreatPromptHasNoCommentHeader(t *testing.T) {
	b := newBench(t)
	b.config["comments.header"] = "**Agent:** {role} (talos)"
	text := string(b.render(t, Request{Role: "threat", Issue: 22}).Prompt)
	if strings.Contains(text, "Comment header:") || strings.Contains(text, "**Agent:** threat") {
		t.Errorf("the threat prompt hands out a comment header:\n%s", text)
	}
	if !strings.Contains(text, "first line is `**PM spec:**`") {
		t.Errorf("the threat prompt does not say the comment starts with **PM spec:**:\n%s", text)
	}
	for _, role := range []string{"validator", "reviewer", "security"} {
		b := newBench(t)
		b.config["comments.header"] = "**Agent:** {role} (talos)"
		req := Request{Role: role, Issue: 22}
		if role != "validator" {
			req.PR = 77
		}
		if text := string(b.render(t, req).Prompt); !strings.Contains(text, "Comment header: **Agent:** "+role+" (talos)") {
			t.Errorf("the %s prompt lost its Comment header line", role)
		}
	}
}

package prompt

import (
	"strings"
	"testing"
)

// #1714: a developer fix round whose every finding is a reviewer PR-body
// finding is told to correct the body, read it back and commit nothing. Any
// other fix round keeps the v0.29.0 line, and no round is told to edit a title.
func TestBodyOnlyFixRoundPrompt1714(t *testing.T) {
	const prior = "reviewer findings:\n- [Important] PR-body:3 — the revert step is wrong\n"
	render := func(bodyOnly bool) string {
		t.Helper()
		req := Request{Role: "developer", Issue: 468, PR: 77, Shape: FixRound, Prior: []byte(prior), BodyOnly: bodyOnly}
		return string(newBench(t).render(t, req).Prompt)
	}

	got := render(true)
	for _, want := range []string{
		"Fix round: PR #77 is already open. Open no new PR. Every finding is a reviewer `PR-body:<line>` finding:",
		"/pipeline-vcs.sh edit-pr-body 77 --body-file .talos/developer-pr-468.body`",
		"/pipeline-vcs.sh view-pr 77`",
		"Make no code change and no commit, never an empty one.",
		"Answer in the usual response format; a fresh independent review follows.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the body-only round lacks %q", want)
		}
	}
	for _, never := range []string{"Push the fix to its existing branch", "PR-title"} {
		if strings.Contains(got, never) {
			t.Errorf("the body-only round says %q", never)
		}
	}

	plain := render(false)
	if !strings.Contains(plain, "Fix round: PR #77 is already open. Push the fix to its existing branch and open no new PR.") {
		t.Error("another fix round lost the v0.29.0 line")
	}
	for _, never := range []string{"edit-pr-body 77", "no commit", "PR-title"} {
		if strings.Contains(plain, never) {
			t.Errorf("another fix round says %q", never)
		}
	}
}

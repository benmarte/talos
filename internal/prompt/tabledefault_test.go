package prompt

import "testing"

// TestTableDefaultsAreThePromptDefaults: the prompts fall back to the config
// schema table for these keys only, with the values they carried as a copy of
// that table before the copy was dropped.
func TestTableDefaultsAreThePromptDefaults(t *testing.T) {
	want := map[string]string{
		"vcs.provider":                    "github",
		"verify.qa_mode":                  "local",
		"verify.targeted":                 "true",
		"verify.ci_scope":                 "full",
		"verify.ci_covers":                "true",
		"verify.guide":                    "VERIFY.md",
		"review.guide":                    "REVIEW.md",
		"verify.ci_wait_s":                "900",
		"verify.timeout_ms":               "600000",
		"pipeline.consolidate_roles":      "false",
		"execution.isolation":             "worktree",
		"roles.designer":                  "false",
		"roles.pm_skip_when_spec_present": "true",
		"design.approval":                 "none",
		"comments.enabled":                "true",
		"comments.header":                 "**Agent:** {role} (talos)",
		"comments.templates_dir":          "templates/comments",
		"agents.runner":                   "claude",
		"markers.verify_authors":          "true",
	}
	if len(defaulted) != len(want) {
		t.Errorf("%d keys fall back to the table, want %d", len(defaulted), len(want))
	}
	for key, value := range want {
		if got := tableDefault(key); got != value {
			t.Errorf("%s falls back to %q, want %q", key, got, value)
		}
	}
	// Keys with a table default that prompts never took from the table.
	for _, key := range []string{"docs.paths", "verify.dev_tests", "issues.skip_labels", "no.such.key"} {
		if got := tableDefault(key); got != "" {
			t.Errorf("%s falls back to %q, want nothing", key, got)
		}
	}
}

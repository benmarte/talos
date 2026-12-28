package ghvcs

import (
	"strings"
	"testing"
)

func TestRefusalReasons(t *testing.T) {
	for _, tc := range []struct {
		status int
		said   string
		want   string
	}{
		{401, "Bad credentials", "credentials"},
		{403, "Resource not accessible by integration", "no-permission"},
		{404, "Not Found", "not-found"},
		{405, "Pull Request is not mergeable", "not-mergeable"},
		{405, "Base branch was modified. Review and try the merge again.", "base-modified"},
		{405, "At least 1 approving review is required by reviewers with write access.", "branch-protection"},
		{405, "Squash merges are not allowed on this repository.", "method-not-allowed"},
		{405, "", noProviderReason},
		{405, "Something new", "unrecognized"},
		{409, "Head branch was modified. Review and try the merge again.", "head-moved"},
		// The words of an arming refusal in the answer to a merge are no policy.
		{405, "Auto merge is not allowed for this repository", "unrecognized"},
	} {
		if got := refusalReason(tc.status, tc.said); got != tc.want {
			t.Errorf("%d %q: %s, want %s", tc.status, tc.said, got, tc.want)
		}
	}
}

func TestCleanSaid(t *testing.T) {
	for in, want := range map[string]string{
		"token: abcdef0123 was refused":                  "token: [redacted] was refused",
		"Authorization: Bearer abc.def-123 no":           "Authorization: [redacted] no",
		"see https://user:pw@example.test/x?key=1 there": "see [link] there",
		"ask a.b@c.example now":                          "ask [address] now",
		"hook in /Users/someone/work failed":             "hook in [path] failed",
		"used ghp_" + strings.Repeat("Z", 36):            "used [redacted]",
		"two\nlines\x1b[31m\tand more":                   "two lines [31m and more",
		"5 of 6 required checks are expected.":           "5 of 6 required checks are expected.",
	} {
		if got := cleanSaid(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if got := cleanSaid(strings.Repeat("é", 500)); len([]rune(got)) != saidLimit+3 {
		t.Errorf("%d runes", len([]rune(got)))
	}
}

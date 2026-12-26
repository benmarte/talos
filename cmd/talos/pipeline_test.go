package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/router"
)

func TestPipelineHelpAndUsageBeforeConfig(t *testing.T) {
	offlineProject(t, `{"vcs":`)
	for _, args := range [][]string{
		{"state", "--help"}, {"prompt", "validator", "--issue", "1", "-h"},
		{"gate", "merge", "8", "9", "--help"}, {"vcs", "post-approval", "7", "qa", "--help"},
	} {
		if got := invoke(t, 0, args...); !strings.Contains(got, "talos "+args[0]+" ") {
			t.Errorf("%q omitted its usage", args)
		}
	}
	for _, args := range [][]string{
		{"state", "--issue", "5"}, {"state", "--summary", "--summary"}, {"gate"}, {"gate", "not-a-gate"},
	} {
		var out, diag bytes.Buffer
		if code := run(t.Context(), args, &out, &diag); code != 2 || out.String() != "stop reason=usage\n" || diag.Len() != 0 {
			t.Errorf("%q: exit %d, stdout=%q stderr=%q", args, code, out.String(), diag.String())
		}
	}
	var out, diag bytes.Buffer
	if code := run(t.Context(), []string{"state"}, &out, &diag); code != 1 || out.String() != "stop reason=config-unreadable\n" {
		t.Fatalf("invalid config: exit %d, stdout=%q stderr=%q", code, out.String(), diag.String())
	}
}

func TestFilePlanDoesNotImplyEmptyHostedState(t *testing.T) {
	offlineProject(t, `{"vcs":{"provider":"file"}}`)
	t.Setenv("TALOS_PR", "")
	for _, args := range [][]string{{"state"}, {"state", "--summary"}} {
		var out, diag bytes.Buffer
		if code := run(t.Context(), args, &out, &diag); code != 1 || out.String() != "stop reason=state-unavailable detail=list-prs:invalid\n" {
			t.Fatalf("%q: exit %d, stdout=%q stderr=%q", args, code, out.String(), diag.String())
		}
	}
	// Manual file commands keep their own verdicts even without a valid
	// hosted dispatch identity.
	t.Setenv("TALOS_PR", "not-a-number")
	var out, diag bytes.Buffer
	args := []string{"vcs", "check-approval-sha", "7", "--require-ci"}
	if code := run(t.Context(), args, &out, &diag); code != 1 || !strings.Contains(diag.String(), "ci: missing") {
		t.Fatalf("file approval check: exit %d, stdout=%q stderr=%q", code, out.String(), diag.String())
	}
}

func TestStateOutputSeparatesOwnerTextFromSummary(t *testing.T) {
	state := &router.State{
		Owners: []router.OwnerEntry{{N: 2, Status: "unanswered", Question: "private\nwhere=spoof [truncated]"}},
		Queued: []int{2, 7}, Held: []int{2},
	}
	var out bytes.Buffer
	if err := writeState(&out, state, false, ""); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.HasPrefix(got, "state={") || strings.Count(got, "\n") != 1 ||
		!strings.Contains(got, `private\\nwhere=spoof \x5btruncated]`) {
		t.Fatalf("unsafe machine answer: %q", got)
	}
	out.Reset()
	if err := writeState(&out, state, true, ""); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "where=in flight: nothing\nwhere=waiting: owner #2\nwhere=next: start issue #7\n" {
		t.Fatalf("summary: %q", got)
	}
	state.Owners[0].Question = strings.Repeat("a", 9000)
	out.Reset()
	if err := writeState(&out, state, false, ""); err != nil {
		t.Fatal(err)
	}
	if first, rest, _ := strings.Cut(out.String(), "[truncated]"); len(first) != len("state=")+8192 || rest != "\nwarn reason=value-truncated key=state\n" {
		t.Fatalf("missing or misplaced truncation notice: %d bytes before %q", len(first), rest)
	}
}

func TestStateRateLimitAndSummaryQuota(t *testing.T) {
	t.Setenv("TALOS_NOW", "100")
	var out bytes.Buffer
	if code := stateFailure(&out, &router.RateLimited{Reset: 125}); code != 0 || out.String() != "wait reason=rate-limited retry_after_s=25\n" {
		t.Fatalf("rate limit: exit %d, stdout=%q", code, out.String())
	}
	for _, tc := range []struct{ data, want string }{
		{`{"core":{"limit":100,"remaining":10,"reset":110},"graphql":{"limit":40,"remaining":4,"reset":120}}`, ""},
		{`{"core":{"limit":100,"remaining":10,"reset":110},"graphql":{"limit":40,"remaining":3,"reset":120}}`, "quota: core 10/100, graphql 3/40 (resets in 20 s)"},
		{`{"core":{"limit":100,"remaining":1,"reset":110},"graphql":{"limit":40,"remaining":3,"reset":99}}`, "quota: core 1/100, graphql 3/40 (resets in 0 s)"},
		{`{"core":{"limit":100,"remaining":1,"reset":110}}`, ""},
	} {
		if got := quotaSummary([]byte(tc.data), 100); got != tc.want {
			t.Errorf("quota %s: %q, want %q", tc.data, got, tc.want)
		}
	}
}

func TestReviewChecksDispatchBeforeHostedWrite(t *testing.T) {
	offlineProject(t, `{"vcs":{"provider":"github-api"}}`)
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("TALOS_RESULT_READONLY", "")
	t.Setenv("TALOS_ROLE", "qa")
	t.Setenv("TALOS_PR", "4")
	var out, diag bytes.Buffer
	args := []string{"vcs", "post-approval", "7", "qa"}
	if code := run(t.Context(), args, &out, &diag); code != 1 || out.Len() != 0 || !strings.Contains(diag.String(), "does not match the dispatched stage") {
		t.Fatalf("mismatched approval: exit %d, stdout=%q stderr=%q", code, out.String(), diag.String())
	}
	invoke(t, 2, "vcs", "post-approval", "4", "qa", "--dry-run")
	t.Setenv("TALOS_RESULT_READONLY", "1")
	invoke(t, 2, "vcs", "post-verdict", "4", "qa", "--fail")
	t.Setenv("TALOS_PR", "not-a-number")
	got := invoke(t, 0, "vcs", "capabilities")
	var caps struct {
		HostedReview bool `json:"hosted_review"`
	}
	if json.Unmarshal([]byte(got), &caps) != nil || !caps.HostedReview {
		t.Fatalf("offline capabilities: %q", got)
	}
}

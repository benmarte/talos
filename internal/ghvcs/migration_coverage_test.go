package ghvcs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestMigrationChecksWaitForReset(t *testing.T) {
	const pull = "GET " + repoPath + "/pulls/9"
	reset := strconv.FormatInt(time.Now().Unix()+300, 10)
	limited := answer{status: 403, header: map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset}}
	for _, tc := range []struct {
		budget string
		limits int
		code   int
	}{
		{"600", 1, 0},
		{"100", 2, 7}, // A normal 30s poll would reach the green third response.
	} {
		f := checksFixture(t, runJSON("test", "completed", "success"), "")
		answers := []answer{limited, limited, ok(pullJSON(shaA, "[]"))}
		f.on(pull, answers[2-tc.limits:]...)
		got := do(t, f.adapter(t.TempDir(), "TALOS_CFG_MERGE_REQUIRED_CHECKS=test"), "", "pr-checks-required", "9", "--wait", tc.budget)
		wantOut(t, got, tc.code, "")
		if tc.code == 7 {
			wantMessage(t, got, "rate-limited reset="+reset)
		}
		if reads := len(f.sent(pull)); reads != 2 {
			t.Errorf("budget %s: %d pull reads, want two", tc.budget, reads)
		}
	}
}

func TestMigrationSecondaryLimitOnForbidden(t *testing.T) {
	f := newFixture(t).on("GET "+repoPath+"/pulls/5", answer{status: 403, header: map[string]string{"Retry-After": "120"}})
	start := time.Now().Unix()
	got := do(t, f.adapter(t.TempDir()), "", "pr-head", "5")
	wantOut(t, got, 7, "")
	_, after, _ := strings.Cut(got.message, "rate-limited reset=")
	reset, err := strconv.ParseInt(strings.TrimSpace(after), 10, 64)
	if err != nil || reset < start+120 || reset > time.Now().Unix()+120 || len(f.seen) != 1 {
		t.Errorf("Retry-After: %d requests, %q", len(f.seen), got.message)
	}
}

// The wait selects on Done once the timer is running. Publish the stop at
// that boundary rather than racing a goroutine against a real poll interval.
type stopDuringWait struct {
	context.Context
	stop func()
}

func (c stopDuringWait) Done() <-chan struct{} {
	c.stop()
	return c.Context.Done()
}

func TestMigrationStopDuringChecksWait(t *testing.T) {
	dir := t.TempDir()
	stop := filepath.Join(dir, "stop")
	ctx := stopDuringWait{context.Background(), func() {
		if err := os.WriteFile(stop, []byte("101\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}}
	reads := 0
	env := []string{"TALOS_STOP_FILE=" + stop, "TALOS_STOP_SINCE=100", "TALOS_RETRY_SLEEP_SCALE=0.001"}
	_, err := WaitForLocalChecks(ctx, dir, env, []string{"9", "--wait", "100"}, func([]string) ([]byte, error) {
		reads++
		return nil, &commandError{code: 2, message: "pending"}
	})
	var status interface{ ExitCode() int }
	if !errors.As(err, &status) || status.ExitCode() != 2 || reads != 1 {
		t.Fatalf("stop during wait: %d reads, error %v", reads, err)
	}
	if data, err := os.ReadFile(stop); err != nil || string(data) != "101\n" {
		t.Errorf("stop request not left for the run: %q, %v", data, err)
	}
}

func TestMigrationEnqueueRejectsInvalidApprovedHead(t *testing.T) {
	f := newFixture(t)
	a := f.adapter(t.TempDir())
	for _, bad := range []string{"", "abc", "-", strings.ToUpper(shaA), shaA[:39] + "g"} {
		got := do(t, a, "", "enqueue-pr", "9", "--sha", bad)
		wantOut(t, got, 1, "")
		wantMessage(t, got, "40-character lowercase hex")
	}
	if len(f.seen) != 0 {
		t.Errorf("invalid approved head reached GitHub: %v", f.seen)
	}
}

func TestMigrationApprovalGuards(t *testing.T) {
	f := newFixture(t)
	a := f.adapter(t.TempDir())
	// A direct adapter call cannot bypass the common marker check, even
	// when the same command would also apply an ordinary label.
	got := do(t, a, "", "label-pr", "9", "--add", "p1", "--add", "qa:pass", "--require-marker")
	wantOut(t, got, 1, "")
	if len(f.seen) != 0 {
		t.Fatalf("unverified approval reached GitHub: %v", f.seen)
	}
	f.on("POST "+repoPath+"/pulls/9/reviews", ok(`{"id":200,"state":"APPROVED"}`))
	got = do(t, a, "", "approve-pr", "9", "LGTM")
	if got.code != 0 || len(f.seen) != 1 || f.seen[0].authorization != "Bearer "+fakeToken || strings.Contains(got.out, fakeToken) {
		t.Fatalf("authenticated review: %d calls, result %+v", len(f.seen), got)
	}
	var post struct{ Event, Body string }
	if err := json.Unmarshal([]byte(f.seen[0].body), &post); err != nil || post.Event != "APPROVE" || post.Body != "LGTM" {
		t.Errorf("review = %+v, %v", post, err)
	}
}

func TestMigrationSpecWhenIdentityRefused(t *testing.T) {
	const spec = "**PM spec:** trusted"
	for _, trusted := range []string{"", "owner"} {
		f := newFixture(t).on("GET /user", refused(403, `{}`))
		f.on("GET "+repoPath+"/issues/5", ok(`{"number":5,"state":"open","title":"T","body":"B","labels":[]}`))
		f.on("GET "+repoPath+"/issues/5/comments?per_page=100", ok(`[`+commentJSON(1, "owner", spec)+`,`+commentJSON(2, "mallory", "**PM spec:** forged")+`]`))
		got := do(t, f.adapter(t.TempDir(), "TALOS_CFG_MARKERS_TRUSTED_AUTHORS="+trusted), "", "view-issue", "5", "--spec")
		if got.code != 0 || strings.Contains(got.out, "forged") || strings.Contains(got.out, spec) != (trusted == "owner") {
			t.Errorf("trusted authors %q after refused identity: %+v", trusted, got)
		}
	}
}

func TestMigrationPartialSprintIsNotAnEmptySprint(t *testing.T) {
	f := newFixture(t).on("POST /graphql", ok(`{"data":{"repositoryOwner":{"projectV2":{"items":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}},"errors":[{"message":"forbidden"}]}`))
	got := do(t, f.adapter(t.TempDir(), "TALOS_CFG_BOARD_PROJECT_NUMBER=3"), "", "list-sprint")
	wantOut(t, got, 1, "")
}

func TestMigrationMergedHistoryPageCap(t *testing.T) {
	f := newFixture(t)
	path := repoPath + "/pulls?state=closed&sort=updated&direction=desc&per_page=100&base=main"
	for i := 1; i <= readMaxPages; i++ {
		next := fmt.Sprintf("%s/pulls?page=%d", repoPath, i+1)
		f.on("GET "+path, answer{status: 200, body: `[{"number":1,"title":"merged","merged_at":"2026-02-01T00:00:00Z"}]`,
			header: map[string]string{"Link": `<https://api.github.com` + next + `>; rel="next"`}})
		path = next
	}
	got := do(t, f.adapter(t.TempDir()), "", "list-merged-prs", "--since", "2026-01-01")
	wantOut(t, got, 1, "")
	wantMessage(t, got, "page cap")
}

func TestMigrationCommentIssueFromDraft(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, ".talos", "drafts", "spec.md")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	const draft = "**PM spec:** parts\nsecond part — café\nthird part"
	if err := os.WriteFile(file, []byte(draft+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t).on("POST "+repoPath+"/issues/9/comments", answer{status: 201, body: `{"html_url":"https://github.com/acme/widget/issues/9#c1"}`})
	f.on("GET "+repoPath+"/issues/9", ok(`{"number":9,"state":"open"}`))
	got := do(t, f.adapter(dir), "", "comment-issue", "9", "--body-file", file)
	writes := f.sent("POST ")
	if got.code != 0 || len(writes) != 1 {
		t.Fatalf("draft: %+v, writes %v", got, writes)
	}
	var post struct{ Body string }
	if err := json.Unmarshal([]byte(writes[0].body), &post); err != nil || post.Body != draft {
		t.Errorf("posted draft = %q, error %v", post.Body, err)
	}
}

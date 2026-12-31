package azvcs

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These tests carry over the user-visible behaviour of the retired shell tests
// for the azure adapter (tests/retired-audit.tsv names each one). Each case
// keeps the inputs and the expected outcome of the shell case it replaces.

// threadsJSON is one PR thread holding one comment.
func threadsJSON(login, content string) string {
	data, _ := json.Marshal(content)
	return `{"value":[{"id":3,"comments":[{"id":1,"content":` + string(data) + `,"author":{"uniqueName":"` + login +
		`"},"publishedDate":"2026-01-01T00:00:00Z"}]}]}`
}

// test-azure-approval-verbs.sh AC1-AC3 (#684): the approval check reads the head
// and the PR's comments through pr-head and read-comments.
func TestRetiredAzurePRHeadAndThreadComments(t *testing.T) {
	a, _ := adapter(t, nil, func(r seen) reply {
		if strings.Contains(r.url, "/threads?") {
			return reply{body: threadsJSON("bot@example.com", "**Reviewer:** APPROVED\n\n<!-- talos:approval sha="+headA+" role=reviewer -->")}
		}
		return reply{body: prJSON(5, "active", strings.ToUpper(headA))}
	})
	if out, code, message := run(t, a, "pr-head", "5"); code != 0 || out != headA+"\n" {
		t.Errorf("pr-head = %q, %d: %s", out, code, message)
	}
	out, code, message := run(t, a, "read-comments", "5")
	if code != 0 {
		t.Fatalf("read-comments: %d %s", code, message)
	}
	var got struct {
		Comments []struct {
			Author struct{ Login string }
			Body   string
		}
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("read-comments is not JSON: %v\n%s", err, out)
	}
	if len(got.Comments) != 1 || got.Comments[0].Author.Login != "bot@example.com" ||
		!strings.Contains(got.Comments[0].Body, "<!-- talos:approval sha="+headA+" role=reviewer -->") {
		t.Errorf("read-comments = %s", out)
	}
	// AC2: a PR without a head prints nothing and fails.
	a, _ = adapter(t, nil, fixed(`{"pullRequestId":5,"status":"active"}`))
	if out, code, _ := run(t, a, "pr-head", "5"); code != 1 || out != "" {
		t.Errorf("pr-head without a head = %q, %d", out, code)
	}
}

// test-azure-attempt-verbs.sh AC5/AC6 (#685): a marker from another account, or
// from an author with no uniqueName, is never trusted.
func TestRetiredAzureAttemptUntrustedAuthors(t *testing.T) {
	for _, author := range []string{`"createdBy":{"uniqueName":""}`, `"createdBy":{}`, `"createdBy":{"uniqueName":"other@example.com"}`} {
		a, _ := adapter(t, nil, func(r seen) reply {
			if strings.Contains(r.url, "connectionData") {
				return reply{body: account}
			}
			return reply{body: `{"comments":[{"id":1,"text":"<p>x</p>\n<!-- talos:attempt stage=qa count=3 total=9 -->",` + author +
				`,"createdDate":"2026-01-01T00:00:00Z"}]}`}
		})
		if out, code, message := run(t, a, "read-attempt", "7"); code != 0 || out != "stage= count=0 total=0\n" {
			t.Errorf("read-attempt with %s = %q, %d: %s", author, out, code, message)
		}
	}
}

// test-azure-at-file-tags-body-1194.sh and test-azure-title-at-file-1192.sh: a
// title, a create-issue label or a create-pr body that az would have read as a
// local file is refused before any request; an ordinary value is sent.
func TestRetiredAzureAtFileValuesAreRefused(t *testing.T) {
	a, fake := adapter(t, nil, fixed(`{}`))
	if err := os.WriteFile(filepath.Join(a.opts.Dir, "body.md"), []byte("Body text\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.opts.Dir, "at.md"), []byte("@secrets.txt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"create-issue", "Title", "body.md", "--label", "@secrets.txt"},
		{"create-issue", "Title", "body.md", "--label", "tags=@secrets.txt"},
		{"create-issue", "--dry-run", "Title", "body.md", "--label", "@secrets.txt"},
		{"create-pr", "feat/issue-7-x", "@secrets.txt", "body.md"},
		{"create-pr", "feat/issue-7-x", "a=@secrets.txt", "body.md"},
		{"create-pr", "feat/issue-7-x", "Title", "at.md"},
		{"create-pr", "--dry-run", "feat/issue-7-x", "Title", "at.md"},
	} {
		out, code, message := run(t, a, args[0], args[1:]...)
		if code != 2 || out != "" || !strings.Contains(message, "refusing") || !strings.Contains(message, "@<file>") {
			t.Errorf("%v = %q, %d: %s", args, out, code, message)
		}
	}
	if len(fake.calls) != 0 {
		t.Fatalf("%d requests for refused values", len(fake.calls))
	}
	// 1192 AC5: an @ elsewhere in the title, with no =@, is an ordinary title.
	if _, code, message := run(t, a, "create-issue", "Ping me@home", "body.md", "--label", "pipeline:ready"); code != 0 || len(fake.calls) == 0 {
		t.Errorf("an ordinary title = %d after %d requests: %s", code, len(fake.calls), message)
	}
}

// test-azure-gate-verbs.sh (#304): check-epic-acceptance lists the unticked
// boxes and fails, so the epic sweep never closes such an epic.
func TestRetiredAzureEpicAcceptance(t *testing.T) {
	for _, c := range []struct {
		description string
		code        int
		out         string
	}{
		{`<ul><li>[x] parser</li><li>[ ] act path</li></ul>`, 1, "act path\n"},
		{`<ul><li>[x] parser</li><li>[x] act path</li></ul>`, 0, ""},
	} {
		data, _ := json.Marshal(c.description)
		a, _ := adapter(t, nil, fixed(`{"id":8,"fields":{"System.Description":`+string(data)+`}}`))
		if out, code, message := run(t, a, "check-epic-acceptance", "8"); code != c.code || out != c.out {
			t.Errorf("check-epic-acceptance on %s = %q, %d: %s", c.description, out, code, message)
		}
	}
	a, _ := adapter(t, nil, func(seen) reply { return reply{status: 500, body: `{}`} })
	if _, code, _ := run(t, a, "check-epic-acceptance", "8"); code != 1 {
		t.Errorf("an unreadable epic = %d, want 1 (not closing)", code)
	}
}

// test-azure-normalised-shapes.sh AC2 and test-azure-view-issue-comments.sh AC1/AC2
// (#696): view-issue has the GitHub-shaped keys and the work item's comments,
// oldest first, as markdown, with deleted comments left out.
func TestRetiredAzureViewIssueShapeAndComments(t *testing.T) {
	a, _ := adapter(t, nil, func(r seen) reply {
		if strings.Contains(r.url, "/comments") {
			return reply{body: `{"comments":[` +
				`{"id":2,"text":"<p><strong>PM spec:</strong> later</p>","createdBy":{"uniqueName":"a@example.com"},"createdDate":"2026-01-02T00:00:00Z"},` +
				`{"id":3,"text":"<p>gone</p>","isDeleted":true,"createdDate":"2026-01-03T00:00:00Z"},` +
				`{"id":1,"text":"<p>first</p>","createdBy":{"uniqueName":"a@example.com"},"createdDate":"2026-01-01T00:00:00Z"}]}`}
		}
		return reply{body: `{"id":7,"fields":{"System.Title":"Seven","System.State":"New","System.Tags":"pipeline:ready; epic:x","System.Description":"<div>Do it</div>"}}`}
	})
	out, code, message := run(t, a, "view-issue", "7")
	if code != 0 {
		t.Fatalf("view-issue: %d %s", code, message)
	}
	var issue struct {
		ID       int
		Fields   map[string]any
		Number   int
		Title    string
		State    string
		Body     string
		Labels   []struct{ Name string }
		Comments []struct {
			Author struct{ Login string }
			Body   string
		}
	}
	if err := json.Unmarshal([]byte(out), &issue); err != nil {
		t.Fatalf("view-issue is not JSON: %v\n%s", err, out)
	}
	// The GitHub-shaped keys sit beside the raw azure ones, which stay.
	if issue.Number != 7 || issue.Title != "Seven" || issue.State != "New" || strings.TrimSpace(issue.Body) != "Do it" ||
		len(issue.Labels) != 2 || issue.Labels[0].Name != "pipeline:ready" || issue.ID != 7 || issue.Fields["System.Title"] != "Seven" {
		t.Errorf("view-issue = %s", out)
	}
	if len(issue.Comments) != 2 || issue.Comments[0].Body != "first" || issue.Comments[1].Body != "**PM spec:** later" ||
		issue.Comments[1].Author.Login != "a@example.com" {
		t.Errorf("comments = %+v", issue.Comments)
	}
}

// test-azure-pr-labels.sh AC1/AC2 (#702): view-pr reads the labels from the PR
// labels API, and a failed labels read fails view-pr.
func TestRetiredAzureViewPRLabelsFromTheLabelsAPI(t *testing.T) {
	labels := reply{body: `{"value":[{"id":"1","name":"review:approved","active":true}]}`}
	answer := func(r seen) reply {
		if strings.Contains(r.url, "/labels?") {
			return labels
		}
		return reply{body: strings.Replace(prJSON(5, "active", headA), `"isDraft":false`, `"isDraft":false,"labels":null`, 1)}
	}
	a, _ := adapter(t, nil, answer)
	out, code, message := run(t, a, "view-pr", "5")
	if code != 0 {
		t.Fatalf("view-pr: %d %s", code, message)
	}
	var pr struct{ Labels []struct{ Name string } }
	if err := json.Unmarshal([]byte(out), &pr); err != nil || len(pr.Labels) != 1 || pr.Labels[0].Name != "review:approved" {
		t.Errorf("view-pr = %s (%v)", out, err)
	}
	labels = reply{status: 500, body: `{}`}
	a, _ = adapter(t, nil, answer)
	if out, code, _ := run(t, a, "view-pr", "5"); code == 0 || out != "" {
		t.Errorf("view-pr with an unreadable label list = %q, %d", out, code)
	}
}

// test-azure-pr-comment-verbs.sh AC12-AC14 (#709): merge.method decides the
// completion options of merge-pr and create-pr.
func TestRetiredAzureMergeMethod(t *testing.T) {
	for method, want := range map[string]string{"squash": `"squashMerge":true`, "merge": `"squashMerge":false`, "rebase": `"completionOptions":{}`} {
		a, fake := adapter(t, setEnv("TALOS_CFG_MERGE_METHOD="+method), fixed(prJSON(5, "completed", headA)))
		if _, code, message := run(t, a, "merge-pr", "5", "--sha", headA); code != 0 {
			t.Fatalf("merge-pr with %s: %d %s", method, code, message)
		}
		if body := fake.last(t, http.MethodPatch).body; !strings.Contains(body, want) {
			t.Errorf("merge-pr with %s sent %s, want %s", method, body, want)
		}
	}
	for method, squash := range map[string]bool{"squash": true, "merge": false} {
		a, fake := adapter(t, setEnv("TALOS_CFG_MERGE_METHOD="+method), fixed(prJSON(5, "active", headA)))
		if err := os.WriteFile(filepath.Join(a.opts.Dir, "body.md"), []byte("Closes #7\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, code, message := run(t, a, "create-pr", "feat/issue-7-cart", "Add cart", "body.md"); code != 0 {
			t.Fatalf("create-pr with %s: %d %s", method, code, message)
		}
		sent := fake.last(t, http.MethodPatch).body
		if strings.Contains(sent, `"squashMerge":true`) != squash {
			t.Errorf("create-pr with %s set %s", method, sent)
		}
	}
}

// test-azure-record-attempt-url-765.sh AC1/AC3: record-attempt names the work
// item it posted to; a failed post still fails, with no URL.
func TestRetiredAzureRecordAttemptNamesTheWorkItem(t *testing.T) {
	post := reply{body: `{"id":9}`}
	a, _ := adapter(t, nil, func(r seen) reply {
		switch {
		case strings.Contains(r.url, "connectionData"):
			return reply{body: account}
		case r.method == http.MethodPost:
			return post
		}
		return reply{body: `{"comments":[]}`}
	})
	notes := []string{}
	ctx := WithNotes(context.Background(), func(line string) { notes = append(notes, line) })
	if _, err := a.Do(ctx, "record-attempt", []string{"7", "qa"}, nil); err != nil {
		t.Fatalf("record-attempt: %v", err)
	}
	if !strings.Contains(strings.Join(notes, "\n"), "/Web%20Shop/_workitems/edit/7") {
		t.Errorf("notes = %q, want the work item URL", notes)
	}
	post = reply{status: 400, body: `{"message":"no"}`}
	out, code, message := run(t, a, "record-attempt", "7", "qa")
	if code == 0 || strings.Contains(out+message, "_workitems/edit/") {
		t.Errorf("a failed post = %q, %d: %s", out, code, message)
	}
}

// test-azure-stuck-policy-764.sh: a build evaluation queued with no build is
// requeued once per PR, evaluation and head; the second stuck read fails it; a
// queued one with a build is plain pending; the config key switches it off.
func TestRetiredAzureStuckPolicyIsRequeuedOnce(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	const evaluationID = "0f0f0f0f-1111-2222-3333-444444444444"
	build := func(context string) string {
		return `{"count":1,"value":[{"evaluationId":"` + evaluationID + `","status":"queued","context":` + context +
			`,"configuration":{"isBlocking":true,"type":{"id":"` + buildPolicy + `"},"settings":{"displayName":"Build"}}}]}`
	}
	newAdapter := func(t *testing.T, records string, env ...string) (*Adapter, *service) {
		t.Helper()
		env = append(env, "TALOS_CFG_MERGE_REQUIRED_CHECKS=Build")
		a, fake := adapter(t, setEnv(env...), func(r seen) reply {
			switch {
			case strings.Contains(r.url, "/policy/evaluations?"):
				return reply{body: records}
			case r.method == http.MethodPatch:
				return reply{body: `{}`}
			}
			return reply{body: prJSON(5, "active", headA)}
		})
		if out, err := exec.Command("git", "init", "-q", a.opts.Dir).CombinedOutput(); err != nil {
			t.Fatalf("git init: %v %s", err, out)
		}
		return a, fake
	}
	a, fake := newAdapter(t, build("null"))
	if _, code, message := run(t, a, "pr-checks-required", "5"); code != 2 || fake.count(http.MethodPatch, "/policy/evaluations/"+evaluationID) != 1 {
		t.Fatalf("the first stuck read = %d after %d requeues: %s", code, fake.count(http.MethodPatch, ""), message)
	}
	if _, code, message := run(t, a, "pr-checks-required", "5"); code != 1 || !strings.Contains(message, "stuck: Build") ||
		fake.count(http.MethodPatch, "") != 1 {
		t.Errorf("the second stuck read = %d after %d requeues: %s", code, fake.count(http.MethodPatch, ""), message)
	}
	a, fake = newAdapter(t, build(`{"buildId":42}`))
	if _, code, _ := run(t, a, "pr-checks-required", "5"); code != 2 || fake.count(http.MethodPatch, "") != 0 {
		t.Errorf("queued with a build = %d after %d requeues", code, fake.count(http.MethodPatch, ""))
	}
	a, fake = newAdapter(t, build("null"), "TALOS_CFG_VERIFY_CI_REQUEUE_STUCK=false")
	if _, code, _ := run(t, a, "pr-checks-required", "5"); code != 2 || fake.count(http.MethodPatch, "") != 0 {
		t.Errorf("requeue switched off = %d after %d requeues", code, fake.count(http.MethodPatch, ""))
	}
}

// test-azure-write-fails-closed.sh #1629: close-issue stops at its first failed
// write, so a refused comment leaves the work item open and its tags alone.
func TestRetiredAzureCloseIssueStopsAtTheFirstFailedWrite(t *testing.T) {
	a, fake := adapter(t, nil, func(r seen) reply {
		if r.method == http.MethodPost {
			return reply{status: 400, body: `{"message":"refused"}`}
		}
		return reply{body: `{"id":5,"fields":{"System.Tags":"bug; pipeline:qa"}}`}
	})
	if _, code, message := run(t, a, "close-issue", "5", "merged"); code != 1 || fake.count(http.MethodPatch, "") != 0 {
		t.Errorf("close-issue after a refused comment = %d with %d patches: %s", code, fake.count(http.MethodPatch, ""), message)
	}
}

// test-azure-write-verbs-quiet-783.sh AC1-AC5: label-issue and close-issue print
// nothing on stdout on success; a failing PATCH exits non-zero with nothing on
// stdout.
func TestRetiredAzureWriteVerbsAreQuiet(t *testing.T) {
	a, _ := adapter(t, setEnv("TALOS_CFG_BOARD_AZURE_STATES_DONE=Closed"), fixed(`{"id":7,"fields":{"System.Tags":"b"}}`))
	for _, args := range [][]string{{"label-issue", "7", "--add", "a"}, {"close-issue", "7", "--no-comment"}} {
		if out, code, message := run(t, a, args[0], args[1:]...); code != 0 || out != "" {
			t.Errorf("%v = %q, %d: %s", args, out, code, message)
		}
	}
	a, _ = adapter(t, nil, func(r seen) reply {
		if r.method == http.MethodPatch {
			return reply{status: 400, body: `{"message":"TF401320: rule error"}`}
		}
		return reply{body: `{"id":7,"fields":{"System.Tags":"b"}}`}
	})
	if out, code, message := run(t, a, "label-issue", "7", "--add", "a"); code == 0 || out != "" || !strings.Contains(message, "TF401320") {
		t.Errorf("a failing PATCH = %q, %d: %s", out, code, message)
	}
}

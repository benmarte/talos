package azvcs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// test-pr-draft.sh (b), (c): on Azure DevOps create-pr --draft creates the PR
// with isDraft true, a plain create-pr sends no isDraft, and ready-pr and
// draft-pr update isDraft to false and true.
func TestRetiredJ_AzureDraftPullRequests(t *testing.T) {
	answer := fixed(prJSON(5, "active", strings.Repeat("a", 40)))
	for _, draft := range []bool{false, true} {
		a, fake := adapter(t, nil, answer)
		if err := os.WriteFile(filepath.Join(a.opts.Dir, "body.md"), []byte("Closes #7\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		args := []string{"fix/cart", "Add cart", "body.md"}
		if draft {
			args = append(args, "--draft")
		}
		if out, code, message := run(t, a, "create-pr", args...); code != 0 || out == "" {
			t.Fatalf("create-pr draft=%v: %q %d %s", draft, out, code, message)
		}
		var created string
		for _, call := range fake.calls {
			if call.method == http.MethodPost && strings.Contains(call.url, "/pullrequests?") {
				created = call.body
			}
		}
		if created == "" {
			t.Fatalf("create-pr draft=%v posted no pull request: %v", draft, fake.calls)
		}
		if has := strings.Contains(created, `"isDraft":true`); has != draft {
			t.Errorf("create-pr draft=%v sent %s", draft, created)
		}
	}
	for verb, want := range map[string]string{"ready-pr": `"isDraft":false`, "draft-pr": `"isDraft":true`} {
		a, fake := adapter(t, nil, answer)
		if _, code, message := run(t, a, verb, "5"); code != 0 {
			t.Fatalf("%s: %d %s", verb, code, message)
		}
		if patch := fake.last(t, http.MethodPatch); !strings.Contains(patch.body, want) || !strings.Contains(strings.ToLower(patch.url), "/pullrequests/5?") {
			t.Errorf("%s: %s %s", verb, patch.url, patch.body)
		}
	}
}

// jPatch is one json-patch operation of a work item write.
type jPatch struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value"`
}

func jPatches(t *testing.T, body string) []jPatch {
	t.Helper()
	var ops []jPatch
	if err := json.Unmarshal([]byte(body), &ops); err != nil {
		t.Fatalf("not a json-patch list: %v\n%s", err, body)
	}
	return ops
}

// jNotes runs a verb and returns its stdout, exit status and every note it
// said, the error's text included.
func jNotes(t *testing.T, a *Adapter, verb string, args ...string) (string, int, []string) {
	t.Helper()
	notes := []string{}
	ctx := WithNotes(context.Background(), func(line string) { notes = append(notes, line) })
	out, err := a.Do(ctx, verb, args, nil)
	if err == nil {
		return string(out), 0, notes
	}
	var status interface{ ExitCode() int }
	if !errors.As(err, &status) || status.ExitCode() == 0 {
		t.Fatalf("%s: error %v has no exit status", verb, err)
	}
	return string(out), status.ExitCode(), append(notes, err.Error())
}

// test-providers.sh #278 and #171: list-issues sends a WIQL query that starts
// with the select list and has no TOP clause (ADO rejects one with TF51006);
// a result of exactly 20000 work items, ADO's flat-query ceiling, warns that it
// is capped, and a smaller one does not.
func TestRetiredJ_AzureListIssuesWIQLHasNoTopAndWarnsAtTheCeiling(t *testing.T) {
	for _, n := range []int{20000, 5} {
		a, fake := adapter(t, nil, func(r seen) reply {
			if r.method == http.MethodPost {
				refs := make([]string, n)
				for i := range refs {
					refs[i] = fmt.Sprintf(`{"id":%d}`, i+1)
				}
				return reply{body: `{"workItems":[` + strings.Join(refs, ",") + `]}`}
			}
			u, err := url.Parse(r.url)
			if err != nil {
				return reply{status: 400}
			}
			rows := []string{}
			for _, id := range strings.Split(u.Query().Get("ids"), ",") {
				rows = append(rows, `{"id":`+id+`,"fields":{"System.Title":"t`+id+`","System.State":"New"}}`)
			}
			return reply{body: `{"value":[` + strings.Join(rows, ",") + `]}`}
		})
		out, code, notes := jNotes(t, a, "list-issues")
		if code != 0 {
			t.Fatalf("list-issues with %d items: %d %v", n, code, notes)
		}
		var rows []struct{ Number int }
		if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != n || rows[n-1].Number != n {
			t.Fatalf("list-issues with %d items printed %d rows (%v)", n, len(rows), err)
		}
		var query struct{ Query string }
		if err := json.Unmarshal([]byte(fake.calls[0].body), &query); err != nil {
			t.Fatalf("wiql body = %s (%v)", fake.calls[0].body, err)
		}
		if upper := strings.ToUpper(query.Query); !strings.HasPrefix(query.Query, "SELECT [System.Id],") || strings.Contains(upper, " TOP ") {
			t.Errorf("wiql = %q, want the select list first and no TOP clause", query.Query)
		}
		warned := strings.Contains(strings.Join(notes, "\n"), "WARNING result capped at 20000")
		if warned != (n == 20000) {
			t.Errorf("list-issues with %d items: warned=%v, notes %q", n, warned, notes)
		}
	}
}

// test-providers.sh #171: list-prs reads past the first page of 1000; an
// unreadable later page, or more records than the safety limit, fails with
// nothing printed, so no partial list is routed.
func TestRetiredJ_AzureListPRsReadsEveryPageOrNothing(t *testing.T) {
	page := func(from, count int) string {
		rows := make([]string, count)
		for i := range rows {
			rows[i] = fmt.Sprintf(`{"pullRequestId":%d,"title":"t","status":"active","sourceRefName":"refs/heads/fix/issue-%d"}`, from+i, from+i)
		}
		return `{"value":[` + strings.Join(rows, ",") + `]}`
	}
	lists := func(later func(skip, top int) reply) func(seen) reply {
		return func(r seen) reply {
			u, err := url.Parse(r.url)
			if err != nil {
				return reply{status: 400}
			}
			skip, _ := strconv.Atoi(u.Query().Get("$skip"))
			top, _ := strconv.Atoi(u.Query().Get("$top"))
			if skip == 0 {
				return reply{body: page(1, 1000)}
			}
			return later(skip, top)
		}
	}
	a, _ := adapter(t, nil, lists(func(int, int) reply { return reply{body: page(1001, 1)} }))
	out, code, message := run(t, a, "list-prs")
	var rows []struct{ Number int }
	if err := json.Unmarshal([]byte(out), &rows); code != 0 || err != nil || len(rows) != 1001 || rows[1000].Number != 1001 {
		t.Fatalf("list-prs over two pages = %d rows, %d: %s (%v)", len(rows), code, message, err)
	}
	a, _ = adapter(t, nil, lists(func(int, int) reply { return reply{body: `{"message":"error"}`} }))
	if out, code, _ := run(t, a, "list-prs"); code != 1 || out != "" {
		t.Errorf("list-prs with an unreadable later page = %q, %d", out, code)
	}
	a, _ = adapter(t, nil, lists(func(skip, top int) reply { return reply{body: page(skip+1, top)} }))
	if out, code, _ := run(t, a, "list-prs"); code != 1 || out != "" {
		t.Errorf("list-prs over the safety limit = %d bytes, %d", len(out), code)
	}
}

// test-providers.sh #298 and #1633 AC1/AC6: close-issue posts its comment on
// the work item (the project's space percent-encoded), moves it to
// board.azure_states.done, and replaces System.Tags with every pipeline:* tag
// dropped; --no-comment does the same without a comment; with no configured
// state and no readable board the terminal state is Done.
func TestRetiredJ_AzureCloseIssueMovesToTheDoneStateAndStripsPipelineTags(t *testing.T) {
	closing := func(t *testing.T, env []string, tags string, args ...string) *service {
		t.Helper()
		a, fake := adapter(t, setEnv(env...), func(r seen) reply {
			switch {
			case strings.Contains(r.url, "/_apis/projects/"):
				return reply{status: 500, body: `{"message":"no board"}`}
			case r.method == http.MethodPost:
				return reply{body: `{"id":1}`}
			}
			return reply{body: `{"id":157,"fields":{"System.Tags":"` + tags + `"}}`}
		})
		if _, code, message := run(t, a, "close-issue", args...); code != 0 {
			t.Fatalf("close-issue %v: %d %s", args, code, message)
		}
		return fake
	}
	state := func(t *testing.T, fake *service) (string, string) {
		t.Helper()
		var states, tags []string
		for _, call := range fake.calls {
			if call.method != http.MethodPatch {
				continue
			}
			for _, op := range jPatches(t, call.body) {
				switch op.Path {
				case "/fields/System.State":
					states = append(states, fmt.Sprint(op.Value))
				case "/fields/System.Tags":
					if op.Op != "replace" {
						t.Errorf("tags written with %q, want replace", op.Op)
					}
					tags = append(tags, fmt.Sprint(op.Value))
				}
			}
		}
		if len(states) != 1 || len(tags) > 1 {
			t.Fatalf("state writes %q, tag writes %q", states, tags)
		}
		if len(tags) == 0 {
			return states[0], "<none>"
		}
		return states[0], tags[0]
	}
	fake := closing(t, []string{"TALOS_CFG_BOARD_AZURE_STATES_DONE=Closed"}, "pipeline:review; bug; pipeline:qa", "157", "merged")
	if got := fake.count(http.MethodPost, "/Web%20Shop/_apis/wit/workItems/157/comments"); got != 1 {
		t.Errorf("%d comments posted on the encoded work-item URL: %+v", got, fake.calls)
	}
	if s, tags := state(t, fake); s != "Closed" || tags != "bug" {
		t.Errorf("close-issue set state %q and tags %q, want Closed and bug", s, tags)
	}
	fake = closing(t, nil, "bug; pipeline:qa", "5", "--no-comment")
	if fake.count(http.MethodPost, "/comments") != 0 {
		t.Errorf("close-issue --no-comment posted a comment")
	}
	if s, tags := state(t, fake); s != "Done" || tags != "bug" {
		t.Errorf("close-issue --no-comment set state %q and tags %q, want Done and bug", s, tags)
	}
	fake = closing(t, nil, "bug", "5", "merged")
	if s, tags := state(t, fake); s != "Done" || tags != "<none>" {
		t.Errorf("close-issue without pipeline tags set state %q and tags %q", s, tags)
	}
}

// test-providers.sh create-pr and #298: the PR is created in the configured
// repository; a fix/issue-N-* or */issue-N branch links work item N and
// transitions it on completion, and a branch without issue-N links none.
func TestRetiredJ_AzureCreatePRLinksTheBranchWorkItem(t *testing.T) {
	for branch, want := range map[string]string{"feature/x": "", "fix/issue-157-guard": "157", "feat/issue-1570": "1570"} {
		a, fake := adapter(t, nil, fixed(prJSON(5, "active", headA)))
		if err := os.WriteFile(filepath.Join(a.opts.Dir, "body.txt"), []byte("pr body\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, code, message := run(t, a, "create-pr", branch, "PR title", "body.txt"); code != 0 {
			t.Fatalf("create-pr %s: %d %s", branch, code, message)
		}
		var created, options string
		for _, call := range fake.calls {
			switch {
			case call.method == http.MethodPost && strings.Contains(call.url, "/Web%20Shop/_apis/git/repositories/shop/pullrequests?"):
				created = call.body
			case call.method == http.MethodPatch:
				options = call.body
			}
		}
		var sent struct {
			SourceRefName string
			WorkItemRefs  []struct{ ID string }
		}
		if err := json.Unmarshal([]byte(created), &sent); err != nil || sent.SourceRefName != "refs/heads/"+branch {
			t.Fatalf("create-pr %s posted %q to the repository (%v)", branch, created, err)
		}
		var completion struct {
			CompletionOptions struct{ TransitionWorkItems bool }
		}
		if err := json.Unmarshal([]byte(options), &completion); err != nil {
			t.Fatalf("create-pr %s completion options %q (%v)", branch, options, err)
		}
		linked := ""
		if len(sent.WorkItemRefs) == 1 {
			linked = sent.WorkItemRefs[0].ID
		}
		if len(sent.WorkItemRefs) > 1 || linked != want || completion.CompletionOptions.TransitionWorkItems != (want != "") {
			t.Errorf("create-pr %s linked %q (transition %v), want %q", branch, linked, completion.CompletionOptions.TransitionWorkItems, want)
		}
	}
}

// test-providers.sh create-issue and AC3: create-issue opens a work item of
// vcs.azure.work_item_type in vcs.azure.area_path with --label as a tag, and
// converts a markdown body to HTML (headings, bold, inline code, tables, task
// boxes); an HTML body passes through unescaped; a work-item comment is
// converted too.
func TestRetiredJ_AzureCreateIssueTypeAreaTagsAndHTMLBody(t *testing.T) {
	env := setEnv("TALOS_CFG_VCS_AZURE_WORK_ITEM_TYPE=Product Backlog Item", "TALOS_CFG_VCS_AZURE_AREA_PATH=TeamAreaPath")
	create := func(t *testing.T, body string) map[string]string {
		t.Helper()
		a, fake := adapter(t, env, fixed(`{"id":42,"url":"https://dev.azure.com/acme/_apis/wit/workItems/42"}`))
		if err := os.WriteFile(filepath.Join(a.opts.Dir, "body.md"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, code, message := run(t, a, "create-issue", "New work item", "body.md", "--label", "pipeline:ready"); code != 0 {
			t.Fatalf("create-issue: %d %s", code, message)
		}
		call := fake.last(t, http.MethodPost)
		if !strings.Contains(call.url, "/Web%20Shop/_apis/wit/workitems/$Product%20Backlog%20Item?") {
			t.Errorf("create-issue posted to %s, want the configured work-item type", call.url)
		}
		fields := map[string]string{}
		for _, op := range jPatches(t, call.body) {
			fields[op.Path] = fmt.Sprint(op.Value)
		}
		return fields
	}
	fields := create(t, "# Heading\n\nSome **bold** and `code`.\n\n- [ ] T1 do a thing\n- [x] T2 done\n\n| ID | Task |\n| --- | --- |\n| T1 | seed |\n")
	if fields["/fields/System.AreaPath"] != "TeamAreaPath" || fields["/fields/System.Tags"] != "pipeline:ready" || fields["/fields/System.Title"] != "New work item" {
		t.Errorf("create-issue fields = %v", fields)
	}
	description := fields["/fields/System.Description"]
	for _, want := range []string{"<h1>Heading</h1>", "<strong>bold</strong>", "<code>code</code>", "<table", "☐ T1", "☑ T2"} {
		if !strings.Contains(description, want) {
			t.Errorf("description lacks %q:\n%s", want, description)
		}
	}
	if got := create(t, "<h1>Already HTML</h1>\n<p>keep</p>")["/fields/System.Description"]; !strings.Contains(got, "<h1>Already HTML</h1>") || strings.Contains(got, "&lt;h1") {
		t.Errorf("an HTML body became %q", got)
	}
	a, fake := adapter(t, nil, fixed(`{"id":1}`))
	if _, code, message := run(t, a, "comment-issue", "5", "**Agent:** validator — CONFIRMED"); code != 0 {
		t.Fatalf("comment-issue: %d %s", code, message)
	}
	call := fake.last(t, http.MethodPost)
	var comment struct{ Text string }
	if err := json.Unmarshal([]byte(call.body), &comment); err != nil || !strings.Contains(call.url, "/Web%20Shop/_apis/wit/workItems/5/comments") ||
		!strings.Contains(comment.Text, "<strong>Agent:</strong>") {
		t.Errorf("comment-issue sent %s to %s (%v)", call.body, call.url, err)
	}
}

// test-providers.sh PR-review verbs and #1633 AC2: label-pr adds on the PR
// labels endpoint of the encoded project and removes a label by its id (ADO
// refuses ':' in the path); comment-pr posts a thread; diff-pr diffs target
// against source through git; checkout-pr detaches at FETCH_HEAD.
func TestRetiredJ_AzurePRReviewVerbs(t *testing.T) {
	a, fake := adapter(t, nil, func(r seen) reply {
		if r.method == http.MethodGet && strings.Contains(r.url, "/labels?") {
			return reply{body: `{"value":[{"id":"abc-1","name":"pipeline:review","active":true}]}`}
		}
		return reply{body: `{}`}
	})
	if _, code, message := run(t, a, "label-pr", "7", "--add", "qa:pass", "--remove", "pipeline:review"); code != 0 {
		t.Fatalf("label-pr: %d %s", code, message)
	}
	labels := "/Web%20Shop/_apis/git/repositories/shop/pullRequests/7/labels"
	if call := fake.last(t, http.MethodPost); !strings.Contains(call.url, labels+"?") || !strings.Contains(call.body, `"name":"qa:pass"`) {
		t.Errorf("label-pr add = %s %s", call.url, call.body)
	}
	if call := fake.last(t, http.MethodDelete); !strings.Contains(call.url, labels+"/abc-1?") || strings.Contains(call.url, "pipeline") {
		t.Errorf("label-pr remove = %s, want the label id in the path", call.url)
	}
	if _, code, message := run(t, a, "comment-pr", "7", "looks good"); code != 0 || fake.count(http.MethodPost, "/pullRequests/7/threads?") != 1 {
		t.Errorf("comment-pr: %d %s", code, message)
	}
	a, _ = adapter(t, nil, fixed(prJSON(7, "active", headA)))
	if out, code, message := run(t, a, "diff-pr", "7", "--dry-run"); code != 0 || !strings.Contains(out, "git diff origin/main...origin/fix/issue-7-cart") {
		t.Errorf("diff-pr --dry-run = %q, %d: %s", out, code, message)
	}
	if out, code, message := run(t, a, "checkout-pr", "7", "--dry-run"); code != 0 || !strings.Contains(out, "git checkout --detach FETCH_HEAD") {
		t.Errorf("checkout-pr --dry-run = %q, %d: %s", out, code, message)
	}
}

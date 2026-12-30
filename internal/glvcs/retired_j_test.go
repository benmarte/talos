package glvcs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// test-pr-draft.sh (c): on GitLab draft-pr makes the merge request a draft
// again (GitLab keeps the state in the title), and a non-numeric id reaches no
// request.
func TestRetiredJ_GitLabDraftPR(t *testing.T) {
	l := newLab(t)
	l.on("GET "+proj+"/merge_requests/4", answer(http.StatusOK, `{"iid":4,"title":"thing","draft":false,"web_url":"https://git.example.test/4"}`))
	l.json("PUT "+proj+"/merge_requests/4", `{"iid":4,"title":"Draft: thing","draft":true,"web_url":"https://git.example.test/4"}`)
	check(t, l.adapter(), 0, "https://git.example.test/4\n", "draft-pr", "4")
	if w := l.writes(); len(w) != 1 || w[0].body != `{"title": "Draft: thing"}` {
		t.Fatalf("writes = %+v", w)
	}
	check(t, l.adapter(), 2, "", "draft-pr", "abc")
	if w := l.writes(); len(w) != 1 {
		t.Errorf("a non-numeric id wrote: %+v", w)
	}
}

// test-providers.sh [gitlab]: comment-issue posts its body as an issue note;
// label-issue --add and --remove change the issue's labels; close-issue posts
// its note first and then closes the issue; approve-pr approves the head it
// read and posts its body as a separate note.
func TestRetiredJ_GitLabIssueAndApprovalWrites(t *testing.T) {
	l := newLab(t)
	l.json("GET "+proj+"/issues/5", `{"iid":5,"web_url":"https://git.example.test/i/5"}`)
	l.on("POST "+proj+"/issues/5/notes", answer(http.StatusCreated, `{"id":31}`))
	l.json("PUT "+proj+"/issues/5", `{"iid":5,"web_url":"https://git.example.test/i/5"}`)
	l.json("GET "+proj+"/merge_requests/7", `{"iid":7,"sha":"`+shaA+`","web_url":"https://git.example.test/mr/7"}`)
	l.on("POST "+proj+"/merge_requests/7/approve", answer(http.StatusCreated, `{}`))
	l.on("POST "+proj+"/merge_requests/7/notes", answer(http.StatusCreated, `{"id":32}`))
	steps := []struct {
		args   []string
		writes []sent
	}{
		{[]string{"comment-issue", "5", "findings body"}, []sent{{method: "POST", path: proj + "/issues/5/notes", body: `{"body": "findings body"}`}}},
		{[]string{"label-issue", "5", "--add", "pipeline:review"}, []sent{{method: "PUT", path: proj + "/issues/5", body: `{"add_labels": "pipeline:review"}`}}},
		{[]string{"label-issue", "5", "--remove", "pipeline:dev"}, []sent{{method: "PUT", path: proj + "/issues/5", body: `{"remove_labels": "pipeline:dev"}`}}},
		{[]string{"close-issue", "5", "resolved"}, []sent{
			{method: "POST", path: proj + "/issues/5/notes", body: `{"body": "resolved"}`},
			{method: "PUT", path: proj + "/issues/5", body: `{"state_event": "close"}`}}},
		{[]string{"approve-pr", "7", "LGTM"}, []sent{
			{method: "POST", path: proj + "/merge_requests/7/approve", body: `{"sha": "` + shaA + `"}`},
			{method: "POST", path: proj + "/merge_requests/7/notes", body: `{"body": "LGTM"}`}}},
	}
	for _, step := range steps {
		before := len(l.writes())
		if _, err := l.adapter().Do(context.Background(), step.args[0], step.args[1:], nil); err != nil {
			t.Fatalf("%v: %v", step.args, err)
		}
		got := l.writes()[before:]
		if len(got) != len(step.writes) {
			t.Fatalf("%v wrote %+v, want %+v", step.args, got, step.writes)
		}
		for i, want := range step.writes {
			if got[i].method != want.method || got[i].path != want.path || got[i].body != want.body {
				t.Errorf("%v write %d = %+v, want %+v", step.args, i, got[i], want)
			}
		}
	}
}

// test-providers.sh: a complete GitLab answer can hold exactly 100 records;
// list-issues and list-prs return the last one and do not call such a page
// truncated.
func TestRetiredJ_GitLabFullPageIsNotTruncated(t *testing.T) {
	rows := make([]string, 100)
	for i := range rows {
		rows[i] = fmt.Sprintf(`{"iid":%d}`, i+1)
	}
	page := "[" + strings.Join(rows, ",") + "]"
	for _, verb := range []string{"list-issues", "list-prs"} {
		l := newLab(t)
		l.json("GET "+proj+"/issues", page)
		l.json("GET "+proj+"/merge_requests", page)
		a := l.adapter()
		out, err := a.Do(context.Background(), verb, nil, nil)
		if err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		var got []struct{ Number int }
		if err := json.Unmarshal(out, &got); err != nil || len(got) != 100 || got[99].Number != 100 {
			t.Errorf("%s returned %d rows (%v)", verb, len(got), err)
		}
		if notices := strings.Join(a.TakeNotices(), "\n"); strings.Contains(notices, "capped") || strings.Contains(notices, "truncat") {
			t.Errorf("%s called a complete page truncated: %s", verb, notices)
		}
	}
}

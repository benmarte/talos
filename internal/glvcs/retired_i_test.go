package glvcs

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// These tests carry over the user-visible behaviour of retired shell tests for
// the GitLab adapter (tests/retired-audit.tsv names each one), with the same
// inputs and expected outcomes.

// test-batching-834.sh AC1 (#834): batch-members prints the open epic issues
// whose own line reads `Batched into: #<lead>`, one per line in order. #5 does
// not match #50 or the reverse, a mention elsewhere or a missing epic label is
// no member, a lead with no member prints nothing, and an unreadable list exits
// 3 with nothing on stdout.
func TestRetiredIBatchMembersMatchTheLeadLine(t *testing.T) {
	type issue struct {
		IID         int      `json:"iid"`
		Title       string   `json:"title"`
		State       string   `json:"state"`
		Labels      []string `json:"labels"`
		Description string   `json:"description"`
	}
	epic := func(iid int, description string) issue {
		return issue{iid, "t", "opened", []string{"epic:7"}, description}
	}
	list, err := json.Marshal([]issue{
		epic(11, "Batched into: #5"), epic(9, "intro\nBatched into: #5\nmore"), epic(7, "Batched into: #5 (small)"),
		epic(12, "Batched into: #50"), epic(13, "Batched into: #6"), epic(14, "no batch line, mentions #5"),
		epic(5, "the lead itself"), {15, "t", "opened", []string{}, "Batched into: #5"},
	})
	if err != nil {
		t.Fatal(err)
	}
	l := newLab(t)
	l.json("GET "+proj+"/issues", string(list))
	a := l.adapter()
	check(t, a, 0, "7\n9\n11\n", "batch-members", "5")
	check(t, a, 0, "12\n", "batch-members", "50")
	check(t, a, 0, "", "batch-members", "99")
	for _, s := range l.sent(http.MethodGet) {
		if !strings.Contains(s.query, "state=opened") {
			t.Errorf("the list read was not of open issues: %+v", s)
		}
	}

	l = newLab(t)
	l.on("GET "+proj+"/issues", answer(http.StatusInternalServerError, `{"message":"boom"}`))
	check(t, l.adapter(), 3, "", "batch-members", "5")
}

// test-current-user-transient-gitlab-azure.sh (#1497): a current-user lookup
// that got no reliable answer (a 5xx) exits 4 with nothing on stdout; a 401
// stays a refused lookup, exit 3; a good answer prints the login.
func TestRetiredICurrentUserTellsTransientFromRefused(t *testing.T) {
	for status, code := range map[int]int{http.StatusBadGateway: 4, http.StatusServiceUnavailable: 4, http.StatusUnauthorized: 3} {
		l := newLab(t)
		l.on("GET user", answer(status, `{"message":"no"}`), answer(status, `{"message":"no"}`), answer(status, `{"message":"no"}`), answer(status, `{"message":"no"}`))
		check(t, l.adapter(), code, "", "current-user")
	}
	l := newLab(t)
	l.json("GET user", `{"username":"ann"}`)
	check(t, l.adapter(), 0, "ann\n", "current-user")
}

// test-closing-keyword-siblings-cap.sh (#319): the GitLab sibling read
// follows every page, so a sibling only on page 2 blocks the merge, and an
// unparseable page fails open with the marker rather than reading as none.
func TestRetiredIClosingKeywordReadsEveryGitLabPage(t *testing.T) {
	first := []string{`{"iid":9,"source_branch":"fix/issue-42","description":"Closes #42"}`}
	for n := 1000; n < 1099; n++ {
		first = append(first, `{"iid":`+strconv.Itoa(n)+`,"source_branch":"feat/other","description":"unrelated"}`)
	}
	paged := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Next-Page", "2")
		answer(http.StatusOK, "["+strings.Join(first, ",")+"]")(w, r)
	}
	l := newLab(t)
	l.json("GET "+proj+"/merge_requests/9", `{"iid":9,"description":"Closes #42"}`)
	l.on("GET "+proj+"/merge_requests", paged, answer(http.StatusOK, `[{"iid":11,"source_branch":"fix/issue-42-b","description":"Part of #42"}]`))
	text := check(t, l.adapter(), 1, "", "check-closing-keyword", "9", "42")
	if !strings.Contains(text, "reference the same issue: #11") {
		t.Errorf("page-2 sibling not named: %q", text)
	}
	if reads := l.sent(http.MethodGet); len(reads) < 3 || !strings.Contains(reads[len(reads)-1].query, "page=2") {
		t.Errorf("page 2 not read: %+v", reads)
	}

	l = newLab(t)
	l.json("GET "+proj+"/merge_requests/9", `{"iid":9,"description":"Closes #42"}`)
	l.on("GET "+proj+"/merge_requests", paged, answer(http.StatusOK, `[{"iid":11`))
	check(t, l.adapter(), 0, "talos:closing-keyword-unverified pr=9 issue=42 reason=sibling-fetch-failed\n", "check-closing-keyword", "9", "42")
}

// test-design-providers.sh, "GitLab: a line of text that changes labels": with
// design.approval: owner a comment whose quick action would move a design gate
// label is refused before anything is written; a quick action that leaves the
// gate alone, or one inside a closed code block, is posted. With pm the text
// is not looked at.
func TestRetiredIQuickActionsCannotMoveTheDesignGate(t *testing.T) {
	l := newLab(t)
	l.json("GET "+proj+"/issues/22", `{"iid":22,"web_url":"https://git.example.test/i/22"}`)
	l.on("POST "+proj+"/issues/22/notes", answer(http.StatusCreated, `{"id":31}`))
	owner := l.adapter("TALOS_CFG_DESIGN_APPROVAL=owner")
	// posted runs one verb and gives its exit code, the writes it made and its error.
	posted := func(a *Adapter, verb string, args ...string) (int, int, string) {
		before := len(l.writes())
		_, err := a.Do(context.Background(), verb, args, nil)
		text := ""
		if err != nil {
			text = err.Error()
		}
		return codeOf(t, err), len(l.writes()) - before, text
	}
	for _, line := range []string{
		"/copy_metadata #5", "/copy_metadata !7", `/label ~"design:approved"`, "/label ~design:approved",
		`/label ~bug ~"design:changes"`, `  /LABEL ~"Design:Review"`, "/label ~123", "/labels ~design:approved",
		"/relabel ~bug", "/relabel", "/unlabel", `/unlabel ~"design:changes"`, "/remove_label ~design:changes",
		`/label ~bug,~"design:approved"`, `/label "bug","design:approved"`, `/board_move ~"design:approved"`,
		`/board_move ~bug,~"design:changes"`, `/board_move "bug,design:review"`, `/board_move ~"In progress"`,
		"  /Board_Move ~doing", "/board_move ~123",
	} {
		if code, writes, _ := posted(owner, "comment-issue", "22", "Done.\n"+line); code != 1 || writes != 0 {
			t.Errorf("refused: %s: exit %d, %d writes", line, code, writes)
		}
	}
	for _, line := range []string{
		"/label ~bug", `/unlabel ~"needs work"`, "/assign @owner", `Use /label ~"design:approved" to approve.`,
		"The design:approved label is missing.", "/labelled is no action", `/label ~bug,~"needs work"`,
		"/board_move", "/board_moved ~doing is no action", `Use /board_move ~"design:approved" to move it.`,
		"> /board_move ~doing",
	} {
		if code, writes, err := posted(owner, "comment-issue", "22", "Done.\n"+line); code != 0 || writes != 1 {
			t.Errorf("posted: %s: exit %d, %d writes (%s)", line, code, writes, err)
		}
	}
	fence := "```"
	if code, writes, err := posted(owner, "comment-issue", "22", "Example:\n"+fence+"\n/label ~design:approved\n/board_move ~doing\n"+fence); code != 0 || writes != 1 {
		t.Errorf("an example in a closed code block: exit %d, %d writes (%s)", code, writes, err)
	}
	if code, writes, _ := posted(owner, "comment-issue", "22", "Example:\n"+fence+"\n/label ~design:approved"); code != 1 || writes != 0 {
		t.Errorf("the same in a block that is never closed: exit %d, %d writes", code, writes)
	}

	body := filepath.Join(l.dir, "body.md")
	if err := os.WriteFile(body, []byte("Text.\n\n/label ~\"design:approved\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, v := range [][]string{{"create-issue", "New", body}, {"create-pr", "fix/issue-22-x", "Fix", body}, {"comment-pr", "7", "--body-file", body}} {
		if code, writes, err := posted(owner, v[0], v[1:]...); code != 1 || writes != 0 || !strings.Contains(err, "only the owner decides") {
			t.Errorf("refused in %s too: exit %d, %d writes (%s)", v[0], code, writes, err)
		}
	}
	if code, writes, _ := posted(owner, "label-issue", "22", "--add", `bug,"design:approved"`); code != 1 || writes != 0 {
		t.Errorf("a quoted name in a list, which glab would split: exit %d, %d writes", code, writes)
	}
	pm := l.adapter("TALOS_CFG_DESIGN_APPROVAL=pm")
	if code, writes, err := posted(pm, "comment-issue", "22", `/label ~"design:approved"`); code != 0 || writes != 1 {
		t.Errorf("with pm the text is not looked at: exit %d, %d writes (%s)", code, writes, err)
	}
}

// test-design-providers.sh, "the history": the design label history is read to
// its last page and keeps only design:* labels; half a history, one that
// cannot be read, a garbled event or a rate limit that outlasts the retries is
// no history at all, so no decision counts.
func TestRetiredIDesignHistoryIsReadWholeOrNotAtAll(t *testing.T) {
	route := "GET " + proj + "/issues/22/resource_label_events"
	event := func(label, action, who, at string) string {
		return `{"action":"` + action + `","label":{"name":"` + label + `"},"user":{"username":"` + who + `"},"created_at":"` + at + `"}`
	}
	next := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Next-Page", "2")
			answer(http.StatusOK, body)(w, r)
		}
	}
	events := func(l *lab) ([]any, error) {
		c := &call{a: l.adapter(), ctx: context.Background(), out: &bytes.Buffer{}, errb: &bytes.Buffer{}}
		return c.designEvents("22")
	}
	l := newLab(t)
	l.on(route, next("["+event("bug", "add", "owner", "2026-10-03T00:01:00Z")+","+event("design:review", "add", "talos", "2026-10-03T00:02:00Z")+"]"),
		answer(http.StatusOK, "["+event("design:approved", "add", "owner", "2026-10-03T00:03:00Z")+"]"))
	got, err := events(l)
	if err != nil || len(got) != 2 || !strings.Contains(asText(asObject(got[1]).get("label")), "design:approved") {
		t.Fatalf("a history of two pages: %v, %v", got, err)
	}
	for name, last := range map[string]http.HandlerFunc{
		"page 2 fails": answer(http.StatusBadGateway, `{"message":"down"}`),
		"denied":       answer(http.StatusForbidden, `{"message":"403 Forbidden"}`),
		"garbage":      answer(http.StatusOK, `[{"action":"add"}]`),
		"rate limited": answer(http.StatusTooManyRequests, `{"message":"slow down"}`),
	} {
		l := newLab(t)
		l.on(route, next("["+event("design:approved", "add", "owner", "2026-10-03T00:03:00Z")+"]"), last)
		if got, err := events(l); err == nil {
			t.Errorf("%s: read as %v", name, got)
		}
	}
}

// test-dev-checklist-831.sh AC5 (#831), GitLab: check-pr-body passes a
// description with both the positive-control list and the AC to test map,
// names each missing section on a line of its own, refuses a non-numeric MR
// with exit 2 and fails closed when the description cannot be fetched.
func TestRetiredICheckPRBody(t *testing.T) {
	for _, c := range []struct {
		name, body string
		code       int
		missing    []string
	}{
		{"both sections filled in", "Summary\n\nPositive controls:\n- t.sh: guard lets valid input through\n\nAC to test map:\n- AC1: t.sh - AC1 works\n", 0, nil},
		{"no Positive controls section", "Summary\n\nAC to test map:\n- AC1: t.sh - AC1 works\n", 1, []string{"positive-control list"}},
		{"no AC to test map section", "Summary\n\nPositive controls:\n- t.sh: guard lets valid input through\n", 1, []string{"AC to test map"}},
		{"both labels with nothing under them", "Summary\n\nPositive controls:\n\nAC to test map:\n", 1, []string{"positive-control list", "AC to test map"}},
		{"heading, bold and quote marks, any case", "## **Positive controls**:\n> - one\n### ac-to-test map\n- AC1: x\n", 0, nil},
		{"a label whose next line is the other label", "Positive controls:\nAC to test map: AC1 is t.sh\n", 1, []string{"positive-control list"}},
		{"a longer word or a mid-line mention", "Positive controlsX: no\nNo AC to test map here\n", 1, []string{"positive-control list", "AC to test map"}},
	} {
		l := newLab(t)
		l.json("GET "+proj+"/merge_requests/9", `{"iid":9,"description":`+strconv.Quote(c.body)+`}`)
		_, err := l.adapter().Do(context.Background(), "check-pr-body", []string{"9"}, nil)
		want := []string{}
		for _, m := range c.missing {
			want = append(want, "check-pr-body: missing "+m)
		}
		if code := codeOf(t, err); code != c.code || (code != 0 && err.Error() != strings.Join(want, "\n")) {
			t.Errorf("%s: exit %d, %v", c.name, code, err)
		}
	}
	check(t, newLab(t).adapter(), 2, "", "check-pr-body", "abc")
	l := newLab(t)
	l.on("GET "+proj+"/merge_requests/9", answer(http.StatusInternalServerError, `{"message":"down"}`))
	check(t, l.adapter(), 1, "", "check-pr-body", "9")
}

// test-diff-pr-stat-gitlab-azure-766.sh AC4 (#766), GitLab: diff-pr --stat
// counts the hunk lines of the MR diffs API as GitHub prints them: a rename
// under its new path, a deletion as all deletions (a removed line that starts
// with "--" included), a new binary file as +0 -0. A failed diffs fetch prints
// nothing and exits 1.
func TestRetiredIDiffPRStat(t *testing.T) {
	diffs := `[{"old_path":"a.txt","new_path":"a.txt","diff":"@@ -1,3 +1,4 @@\n l1\n-l2\n+l2x\n l3\n+l4\n"},` +
		`{"old_path":"bin.dat","new_path":"bin.dat","new_file":true,"diff":""},` +
		`{"old_path":"gone.txt","new_path":"gone.txt","deleted_file":true,"diff":"@@ -1,2 +0,0 @@\n-g1\n--- g2\n"},` +
		`{"old_path":"old.txt","new_path":"new.txt","renamed_file":true,"diff":"@@ -5 +5 @@\n-5\n+five\n"}]`
	l := newLab(t)
	l.json("GET "+proj+"/merge_requests/9/diffs", diffs)
	check(t, l.adapter(), 0, " a.txt | +2 -1\n bin.dat | +0 -0\n gone.txt | +0 -2\n new.txt | +1 -1\n 4 files changed, 3 insertions(+), 4 deletions(-)\n", "diff-pr", "9", "--stat")
	l = newLab(t)
	l.on("GET "+proj+"/merge_requests/9/diffs", answer(http.StatusInternalServerError, `{"message":"down"}`))
	check(t, l.adapter(), 1, "", "diff-pr", "9", "--stat")
}

// test-events-reverts-fixforwards-800.sh AC2 and AC4 (#800): on GitLab
// list-default-commits prints the same [{sha, subject, date}] shape, pages
// merged, from repository/commits with --since passed on; list-regresses prints
// one entry per `**Regresses:** #<n>` line for issues (kind issue) and merge
// requests (kind pr), a null description being none.
func TestRetiredIRevertAndFixForwardReads(t *testing.T) {
	l := newLab(t)
	l.on("GET "+proj+"/repository/commits", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Next-Page", "2")
		answer(http.StatusOK, `[{"id":"aaa111","title":"Revert \"feat: x (#799) (#804)\"","message":"Revert \"feat: x (#799) (#804)\"\n\nbody","committed_date":"2026-10-14T10:00:00.000+00:00"}]`)(w, r)
	}, answer(http.StatusOK, `[{"id":"bbb222","title":"feat: y (#805)","message":"feat: y (#805)\n","committed_date":"2026-10-13T10:00:00.000+00:00"}]`))
	check(t, l.adapter(), 0, `[{"sha": "aaa111", "subject": "Revert \"feat: x (#799) (#804)\"", "date": "2026-10-14T10:00:00.000+00:00"}, {"sha": "bbb222", "subject": "feat: y (#805)", "date": "2026-10-13T10:00:00.000+00:00"}]`+"\n",
		"list-default-commits", "--since", "2026-10-01")
	if got := l.sent(http.MethodGet); len(got) != 2 || !strings.Contains(got[0].query, "since=2026-10-01") {
		t.Errorf("AC2 the commit reads: %+v", got)
	}
	body1 := "intro\n**Regresses:** #804 and more words\nmore"
	l = newLab(t)
	l.json("GET "+proj+"/issues", `[{"iid":820,"created_at":"2026-10-17T08:00:00.000Z","description":`+strconv.Quote(body1)+`}]`)
	l.json("GET "+proj+"/merge_requests", `[{"iid":821,"created_at":"2026-10-19T08:00:00.000Z","description":"**Regresses:** #804"},{"iid":822,"created_at":"2026-10-19T09:00:00.000Z","description":null}]`)
	check(t, l.adapter(), 0, `[{"number": 820, "kind": "issue", "date": "2026-10-17T08:00:00.000Z", "regresses": 804}, {"number": 821, "kind": "pr", "date": "2026-10-19T08:00:00.000Z", "regresses": 804}]`+"\n",
		"list-regresses")
}

// test-evidence-branch-810.sh AC7-AC9 (#810), GitLab: on an evidence branch
// that already holds this head's folder, the one commit updates the existing
// paths and creates the new one, with no start_branch; the note shows a
// screenshot inline and a video as a link, both to the -/raw/ URL; a refused
// commit still posts the note, listing every file as not attached with the
// reason, and exits 0.
func TestRetiredIEvidenceBranchOnGitLab(t *testing.T) {
	lab := func(commit http.HandlerFunc) *lab {
		l := newLab(t)
		l.json("GET user", `{"username":"talos-bot"}`)
		l.json("GET "+proj, `{"web_url":"https://git.example.test/group/sub/app","default_branch":"main"}`)
		l.json("GET "+proj+"/merge_requests/4", `{"iid":4,"sha":"`+shaA+`"}`)
		l.json("GET "+proj+"/merge_requests/4/notes", `[]`)
		l.json("GET "+proj+"/repository/branches/talos-evidence", `{"name":"talos-evidence"}`)
		l.json("GET "+proj+"/repository/tree", `[{"path":"pr-4/aaaaaaaa/a.png"},{"path":"pr-4/aaaaaaaa/b.webm"}]`)
		l.on("POST "+proj+"/repository/commits", commit)
		l.on("POST "+proj+"/merge_requests/4/notes", answer(http.StatusCreated, `{"id":9}`))
		for name, data := range map[string]string{"a.png": "\x89PNG-a", "b.webm": "WEBM\x00", "c.png": "\x89PNG-c"} {
			if err := os.WriteFile(filepath.Join(l.dir, name), []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return l
	}
	l := lab(answer(http.StatusCreated, `{}`))
	check(t, l.adapter(), 0, "upserted pr=4 comment=created\n", "attach-files", "4", "a.png", "b.webm", "c.png")
	w := l.writes()
	if len(w) != 2 {
		t.Fatalf("writes = %+v", w)
	}
	var commit struct {
		Start   *string             `json:"start_branch"`
		Actions []map[string]string `json:"actions"`
	}
	if err := json.Unmarshal([]byte(w[0].body), &commit); err != nil || commit.Start != nil {
		t.Errorf("AC7 the commit on a present branch: %s %v", w[0].body, err)
	}
	var got []string
	for _, a := range commit.Actions {
		got = append(got, a["action"]+":"+a["file_path"])
	}
	if want := "update:pr-4/aaaaaaaa/a.png update:pr-4/aaaaaaaa/b.webm create:pr-4/aaaaaaaa/c.png"; strings.Join(got, " ") != want {
		t.Errorf("AC7 actions %q, want %q", got, want)
	}
	raw := "https://git.example.test/group/sub/app/-/raw/talos-evidence/pr-4/aaaaaaaa/"
	note := w[1].body
	if !strings.Contains(note, "![a.png]("+raw+"a.png)") || !strings.Contains(note, "[b.webm]("+raw+"b.webm)") || strings.Contains(note, "![b.webm]") {
		t.Errorf("AC8 the note: %s", note)
	}

	l = lab(answer(http.StatusForbidden, `{"message":"403 Forbidden - you cannot push"}`))
	check(t, l.adapter(), 0, "upserted pr=4 comment=created\n", "attach-files", "4", "a.png", "b.webm")
	w = l.writes()
	if len(w) != 2 || !strings.Contains(w[1].path, "notes") {
		t.Fatalf("AC9 a refused commit: writes = %+v", w)
	}
	for _, name := range []string{"a.png", "b.webm"} {
		if !strings.Contains(w[1].body, name+": not attached (") || !strings.Contains(w[1].body, "403") {
			t.Errorf("AC9 %s is not listed as not attached with the reason: %s", name, w[1].body)
		}
	}
	if strings.Contains(w[1].body, "![a.png](") {
		t.Errorf("AC9 a refused file has an image: %s", w[1].body)
	}
}

// test-evidence-prune-817.sh AC3, AC4 and AC6-AC9 (#817), GitLab:
// evidence-prune --merged is one repository/commits POST on talos-evidence with
// a delete action for every file of the merged and closed MR folders only;
// --older-than goes by the newest evidence commit and never touches an open
// MR; a missing branch or an empty selection says so with no write; a refused
// commit exits 1 naming gitlab, the status and the message; an MR whose state
// cannot be read keeps its folder.
func TestRetiredIEvidencePrune(t *testing.T) {
	old := time.Now().UTC().Add(-60 * 24 * time.Hour).Format(time.RFC3339)
	young := time.Now().UTC().Add(-5 * 24 * time.Hour).Format(time.RFC3339)
	files := []string{"pr-1/01234567/a.png", "pr-1/01234567/b.webm", "pr-2/89abcdef/c.png", "pr-2/89abcdef/d.png",
		"pr-3/01234567/e.png", "pr-4/01234567/f.png", "pr-9/01234567/g.png", "README.md", "notes/x.txt"}
	mr := func(state string) http.HandlerFunc { return answer(http.StatusOK, `{"iid":1,"state":"`+state+`"}`) }
	none := answer(http.StatusNotFound, `{"message":"404 Not found"}`)
	three := map[string]http.HandlerFunc{"1": mr("merged"), "2": mr("closed"), "3": mr("opened"), "4": none, "9": none}
	dates := map[string]string{"pr-1": old, "pr-2": young, "pr-3": old}
	world := func(branch bool, mrs map[string]http.HandlerFunc, commit http.HandlerFunc) *lab {
		l := newLab(t)
		if !branch {
			l.on("GET "+proj+"/repository/branches/talos-evidence", none)
			return l
		}
		l.json("GET "+proj+"/repository/branches/talos-evidence", `{"name":"talos-evidence"}`)
		var entries []string
		for _, p := range files {
			entries = append(entries, `{"path":"`+p+`","type":"blob"}`)
		}
		l.json("GET "+proj+"/repository/tree", "["+strings.Join(entries, ",")+"]")
		for n, h := range mrs {
			l.on("GET "+proj+"/merge_requests/"+n, h)
		}
		l.on("GET "+proj+"/repository/commits", func(w http.ResponseWriter, r *http.Request) {
			date, ok := dates[r.URL.Query().Get("path")]
			if !ok {
				answer(http.StatusOK, `[]`)(w, r)
				return
			}
			answer(http.StatusOK, `[{"committed_date":"`+date+`"}]`)(w, r)
		})
		l.on("POST "+proj+"/repository/commits", commit)
		return l
	}
	deleted := func(l *lab) string {
		var out []string
		for _, w := range l.writes() {
			var commit struct {
				Branch  string              `json:"branch"`
				Actions []map[string]string `json:"actions"`
			}
			if err := json.Unmarshal([]byte(w.body), &commit); err != nil || commit.Branch != "talos-evidence" {
				t.Errorf("the commit %s: %v", w.body, err)
			}
			for _, a := range commit.Actions {
				if a["action"] != "delete" {
					t.Errorf("a %s action in the prune", a["action"])
				}
				out = append(out, a["file_path"])
			}
		}
		return strings.Join(out, " ")
	}
	created := answer(http.StatusCreated, `{"id":"c1"}`)

	l := world(true, three, created)
	out, err := l.adapter().Do(context.Background(), "evidence-prune", []string{"--merged"}, nil)
	if err != nil || !strings.Contains(string(out), "pruned folders=2 files=4") || len(l.writes()) != 1 ||
		deleted(l) != "pr-1/01234567/a.png pr-1/01234567/b.webm pr-2/89abcdef/c.png pr-2/89abcdef/d.png" {
		t.Errorf("AC3: %q %v, %d writes", out, err, len(l.writes()))
	}
	l = world(true, three, created)
	out, err = l.adapter().Do(context.Background(), "evidence-prune", []string{"--older-than", "30"}, nil)
	if err != nil || deleted(l) != "pr-1/01234567/a.png pr-1/01234567/b.webm" || !strings.Contains(string(out), "pruned pr=1 reason=older") || strings.Contains(string(out), "pr=3") {
		t.Errorf("AC4: %q %v", out, err)
	}
	l = world(false, nil, created)
	check(t, l.adapter(), 0, "evidence-prune: no talos-evidence branch\n", "evidence-prune", "--merged")
	l = world(true, map[string]http.HandlerFunc{"1": mr("opened"), "2": mr("opened"), "3": mr("opened"), "4": none, "9": none}, created)
	check(t, l.adapter(), 0, "evidence-prune: nothing to prune\n", "evidence-prune", "--merged")
	l2 := world(true, three, created)
	check(t, l2.adapter(), 0, "evidence-prune: nothing to prune\n", "evidence-prune", "--older-than", "90")
	if len(l.writes())+len(l2.writes()) != 0 {
		t.Error("AC7 an empty selection wrote")
	}
	l = world(true, three, answer(http.StatusBadRequest, `{"message":"A file with this name doesn't exist"}`))
	if msg := check(t, l.adapter(), 1, "", "evidence-prune", "--merged"); !strings.Contains(msg, "evidence-prune: gitlab refused (400): A file with this name doesn't exist") {
		t.Errorf("AC8: %q", msg)
	}
	l = world(true, map[string]http.HandlerFunc{"1": mr("merged"), "2": mr("closed"), "3": mr("opened"), "4": answer(http.StatusInternalServerError, `{"message":"down"}`), "9": none}, created)
	if _, err := l.adapter().Do(context.Background(), "evidence-prune", []string{"--merged"}, nil); err != nil ||
		deleted(l) != "pr-1/01234567/a.png pr-1/01234567/b.webm pr-2/89abcdef/c.png pr-2/89abcdef/d.png" {
		t.Errorf("AC9: %v, deleted %q", err, deleted(l))
	}
}

// test-gitlab-assignee-cli.sh (#299, #305): create-issue prints only the new
// issue's address and assigns it to the operator, reporting the verified
// assignment on stderr; an issue someone already holds is left alone; an empty
// issues.assignee means none, said once and with no request at all; none is
// silent.
func TestRetiredIGitLabAssigneeOnCreate(t *testing.T) {
	notices := func(a *Adapter) string { return strings.Join(a.TakeNotices(), "\n") }
	body := func(l *lab) string {
		path := filepath.Join(l.dir, "body.md")
		if err := os.WriteFile(path, []byte("Body line\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	link := "https://git.example.test/group/sub/app/-/issues/42"

	l := newLab(t)
	l.on("POST "+proj+"/issues", answer(http.StatusCreated, `{"iid":42,"web_url":"`+link+`"}`))
	l.json("GET user", `{"username":"operator1"}`)
	l.json("GET users", `[{"id":77,"username":"operator1"}]`)
	l.on("GET "+proj+"/issues/42",
		answer(http.StatusOK, `{"iid":42,"assignees":[]}`),
		answer(http.StatusOK, `{"iid":42,"assignees":[]}`),
		answer(http.StatusOK, `{"iid":42,"assignees":[{"id":77,"username":"operator1"}]}`))
	l.json("PUT "+proj+"/issues/42", `{"iid":42}`)
	a := l.adapter("TALOS_CFG_ISSUES_ASSIGNEE=self")
	check(t, a, 0, link+"\n", "create-issue", "t305", body(l), "--label", "pipeline:ready")
	if w := l.writes(); len(w) != 2 || w[0].path != proj+"/issues" || w[1].body != `{"assignee_ids": [77]}` {
		t.Errorf("self: writes = %+v", w)
	}
	if got := notices(a); !strings.Contains(got, "assign-issue: #42 assigned to operator1") {
		t.Errorf("self: notices = %q", got)
	}

	l = newLab(t)
	l.json("GET user", `{"username":"operator1"}`)
	l.json("GET "+proj+"/issues/42", `{"iid":42,"assignees":[{"id":5,"username":"human"}]}`)
	a = l.adapter("TALOS_CFG_ISSUES_ASSIGNEE=self")
	check(t, a, 0, "", "assign-issue", "42")
	if n := len(l.writes()); n != 0 {
		t.Errorf("preserve: %d writes, want none", n)
	}
	if got := notices(a); !strings.Contains(got, "#42 already assigned to human; preserving") {
		t.Errorf("preserve: notices = %q", got)
	}

	notice := "pipeline-vcs: assign-issue: issues.assignee is empty -- treating it as 'none' (not assigning); remove the key for 'self'"
	l = newLab(t)
	l.on("POST "+proj+"/issues", answer(http.StatusCreated, `{"iid":42,"web_url":"`+link+`"}`))
	a = l.adapter("TALOS_CFG_ISSUES_ASSIGNEE=")
	check(t, a, 0, link+"\n", "create-issue", "t305", body(l), "--label", "pipeline:ready")
	if s := l.sent(""); len(s) != 1 || s[0].method != http.MethodPost {
		t.Errorf("empty: requests = %+v, want only the create", s)
	}
	if got := notices(a); got != notice {
		t.Errorf("empty: notices = %q, want exactly %q", got, notice)
	}
	check(t, a, 0, "", "assign-issue", "42")
	if n := len(l.sent("")); n != 1 {
		t.Errorf("empty: assign-issue made %d requests, want none", n-1)
	}
	if got := notices(a); got != notice {
		t.Errorf("empty: assign-issue notices = %q, want the notice once", got)
	}

	l = newLab(t)
	a = l.adapter("TALOS_CFG_ISSUES_ASSIGNEE=none")
	check(t, a, 0, "", "assign-issue", "42")
	if s, got := l.sent(""), notices(a); len(s) != 0 || got != "" {
		t.Errorf("none: requests %+v, notices %q; want a silent no-op", s, got)
	}
}

// test-gitlab-attempt-verbs.sh (#736) AC4-AC6 and AC11: record-attempt,
// read-attempt and check-attempt on GitLab. The approval half (AC7-AC10) is
// not the adapter's: it refuses those verbs to the shared review layer.
func TestRetiredIGitLabAttemptVerbs(t *testing.T) {
	limits := []string{"TALOS_CFG_MARKERS_TRUSTED_AUTHORS=bot", "TALOS_CFG_LIMITS_MAX_FIX_ATTEMPTS=3", "TALOS_CFG_LIMITS_MAX_TOTAL_DISPATCHES=10"}
	marker := func(author, stage, counts string) string {
		return `[` + note(1, author, "Talos attempt record\n<!-- talos:attempt stage="+stage+" "+counts+" -->") + `]`
	}
	world := func(login string, notes ...http.HandlerFunc) *lab {
		l := newLab(t)
		l.json("GET user", `{"username":"`+login+`"}`)
		l.json("GET "+proj+"/issues/5", `{"iid":5,"web_url":"https://git.example.test/5"}`)
		l.on("GET "+proj+"/issues/5/notes", notes...)
		l.on("POST "+proj+"/issues/5/notes", answer(http.StatusCreated, `{"id":8}`))
		return l
	}
	notesAre := func(body string) http.HandlerFunc { return answer(http.StatusOK, body) }

	// AC4: a round trip, counted on from the newest marker.
	l := world("bot", notesAre(`[]`), notesAre(marker("bot", "developer", "count=1 total=1")))
	a := l.adapter(limits...)
	check(t, a, 0, "stage=developer count=1 total=1\n", "record-attempt", "5", "developer")
	if w := l.writes(); len(w) != 1 || !strings.HasSuffix(w[0].body, `\n<!-- talos:attempt stage=developer count=1 total=1 -->"}`) {
		t.Errorf("AC4 the marker is not the last line of the one note: %+v", w)
	}
	check(t, a, 0, "stage=developer count=1 total=1\n", "read-attempt", "5")
	check(t, a, 0, "stage=developer count=2 total=2\n", "record-attempt", "5", "developer")

	l = world("bot", notesAre(marker("bot", "qa", "count=1 total=1 key=abc.1")))
	a = l.adapter(limits...)
	if msg := check(t, a, 1, "", "record-attempt", "5", "bad stage!"); !strings.Contains(msg, "stage may only use letters, digits") {
		t.Errorf("AC4 bad stage: %q", msg)
	}
	check(t, a, 1, "", "record-attempt", "abc", "developer")
	if msg := check(t, a, 1, "", "record-attempt", "5", "developer", "--pr", "9", "--idempotency-key", "abc"); !strings.Contains(msg, "mutually exclusive") {
		t.Errorf("AC4 --pr with a key: %q", msg)
	}
	check(t, a, 0, "stage=qa count=1 total=1\n", "record-attempt", "5", "qa", "--idempotency-key", "abc.1")
	if got := strings.Join(a.TakeNotices(), "\n"); !strings.Contains(got, "duplicate --idempotency-key 'abc.1'") {
		t.Errorf("AC4 a replayed key: notices %q", got)
	}
	if n := len(l.writes()); n != 0 {
		t.Errorf("AC4 refusals and the replay wrote %d notes", n)
	}

	// AC5: only a trusted author's marker counts; a failed read is no count.
	for _, c := range []struct{ name, login, notes, want string }{
		{"no marker", "bot", `[]`, "stage= count=0 total=0\n"},
		{"an untrusted author", "bot", marker("mallory", "developer", "count=2 total=2"), "stage= count=0 total=0\n"},
		{"a trusted author", "ci-user", marker("bot", "developer", "count=2 total=2"), "stage=developer count=2 total=2\n"},
		{"the API user", "ci-user", marker("ci-user", "developer", "count=2 total=2"), "stage=developer count=2 total=2\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			check(t, world(c.login, notesAre(c.notes)).adapter(limits...), 0, c.want, "read-attempt", "5")
		})
	}
	check(t, world("bot", answer(http.StatusInternalServerError, `{"message":"down"}`)).adapter(limits...), 1, "", "read-attempt", "5")
	check(t, world("bot").adapter(limits...), 1, "", "read-attempt")

	// AC6: each ceiling is named; check-attempt never writes.
	for _, c := range []struct {
		counts string
		code   int
		says   string
	}{
		{"count=3 total=4", 1, "check-attempt: BLOCKED — developer consecutive attempts (3) >= max_fix_attempts (3)"},
		{"count=1 total=10", 1, "check-attempt: BLOCKED — total dispatches (10) >= max_total_dispatches (10)"},
		{"count=1 total=2", 0, "check-attempt: ok (stage=developer count=1 total=2"},
	} {
		l = world("bot", notesAre(marker("bot", "developer", c.counts)))
		out, err := l.adapter(limits...).Do(context.Background(), "check-attempt", []string{"5"}, nil)
		said := string(out)
		if err != nil {
			said += err.Error()
		}
		if codeOf(t, err) != c.code || !strings.Contains(said, c.says) || len(l.writes()) != 0 {
			t.Errorf("AC6 %s: exit %d, said %q, %d writes", c.counts, codeOf(t, err), said, len(l.writes()))
		}
	}

	// AC11: a dry run plans and sends nothing.
	for _, v := range [][]string{{"read-attempt", "5"}, {"check-attempt", "5"}, {"record-attempt", "5", "developer"}} {
		l = world("bot", notesAre(`[]`))
		out, err := l.adapter(limits...).Do(context.Background(), v[0], append(v[1:], "--dry-run"), nil)
		if err != nil || !strings.HasPrefix(string(out), "[dry-run]") || len(l.sent("")) != 0 {
			t.Errorf("AC11 %s: %q, %v, %d requests", v[0], out, err, len(l.sent("")))
		}
	}
}

// test-gitlab-comment-verbs.sh (#736) AC1-AC3 and AC11: pr-head prints the
// head lowercased, falling back to diff_refs; read-comments reads every page
// oldest first and drops system notes; has-spec accepts a checklist under an
// acceptance-criteria heading or spec:ready. Every failed read prints nothing.
func TestRetiredIGitLabCommentVerbs(t *testing.T) {
	mr := proj + "/merge_requests/9"
	head := func(body string) *lab {
		l := newLab(t)
		l.on("GET "+mr, answer(http.StatusOK, body))
		return l
	}
	check(t, head(`{"iid":9,"sha":"`+strings.ToUpper(shaA)+`","diff_refs":{"head_sha":"`+shaB+`"}}`).adapter(), 0, shaA+"\n", "pr-head", "9")
	check(t, head(`{"iid":9,"diff_refs":{"head_sha":"`+strings.ToUpper(shaB)+`"}}`).adapter(), 0, shaB+"\n", "pr-head", "9")
	check(t, newLab(t).adapter(), 1, "", "pr-head", "9")
	check(t, head(`{"iid":9,"state":"opened"}`).adapter(), 1, "", "pr-head", "9")
	check(t, head(`{"sha":"`+shaA+`"}`).adapter(), 1, "", "pr-head", "abc")
	check(t, head(`{"sha":"`+shaA+`"}`).adapter(), 1, "", "pr-head")

	first := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Next-Page", "2")
		answer(http.StatusOK, `[`+note(1, "alice", "first")+`,{"id":2,"body":"assigned to @bob","system":true,"author":{"username":"alice"},"created_at":"2026-10-16T00:00:02Z"}]`)(w, r)
	}
	l := newLab(t)
	l.on("GET "+mr+"/notes", first, answer(http.StatusOK, `[`+note(3, "bob", "third")+`]`))
	check(t, l.adapter(), 0,
		`{"comments": [{"id": 1, "body": "first", "author": {"login": "alice"}, "createdAt": "2026-01-02T03:04:05Z", "updatedAt": ""}, `+
			`{"id": 3, "body": "third", "author": {"login": "bob"}, "createdAt": "2026-01-02T03:04:05Z", "updatedAt": ""}]}`+"\n", "read-comments", "9")
	reads := l.sent(http.MethodGet)
	if len(reads) != 2 || !strings.Contains(reads[0].query, "order_by=created_at") || !strings.Contains(reads[0].query, "sort=asc") || !strings.Contains(reads[1].query, "page=2") {
		t.Errorf("AC2 not every page, oldest first: %+v", reads)
	}
	l = newLab(t)
	l.json("GET "+proj+"/merge_requests", `[{"iid":7,"title":"sibling","state":"opened"}]`)
	l.json("GET "+mr+"/notes", `[]`)
	check(t, l.adapter(), 0, `{"comments": []}`+"\n", "read-comments", "9")
	l = newLab(t)
	l.on("GET "+mr+"/notes", answer(http.StatusInternalServerError, `{"message":"down"}`))
	check(t, l.adapter(), 1, "", "read-comments", "9")
	l = newLab(t)
	l.json("GET "+mr+"/notes", `{"message":"404 Not Found"}`)
	check(t, l.adapter(), 1, "", "read-comments", "9")
	check(t, l.adapter(), 1, "", "read-comments")
	check(t, l.adapter(), 1, "", "read-comments", "x;9")

	issue := func(description string, labels ...string) *lab {
		l := newLab(t)
		names, _ := json.Marshal(labels)
		text, _ := json.Marshal(description)
		l.json("GET "+proj+"/issues/5", `{"iid":5,"title":"t","description":`+string(text)+`,"labels":`+string(names)+`}`)
		return l
	}
	check(t, issue("## Acceptance criteria\n- [ ] it works").adapter(), 0, "", "has-spec", "5")
	check(t, issue("just prose", "spec:ready").adapter(), 0, "", "has-spec", "5")
	check(t, issue("## Problem\nno checklist here", "bug").adapter(), 1, "", "has-spec", "5")
	if msg := check(t, newLab(t).adapter(), 1, "", "has-spec", "5"); !strings.Contains(msg, "could not fetch issue #5") {
		t.Errorf("AC3 failed fetch: %q", msg)
	}

	for _, v := range [][]string{{"pr-head", "9"}, {"read-comments", "9"}, {"has-spec", "5"}} {
		l = newLab(t)
		out, err := l.adapter().Do(context.Background(), v[0], []string{v[1], "--dry-run"}, nil)
		if err != nil || !strings.HasPrefix(string(out), "[dry-run]") || len(l.sent("")) != 0 {
			t.Errorf("AC11 %s: %q, %v, %d requests", v[0], out, err, len(l.sent("")))
		}
	}
}

// test-gitlab-gate-verbs.sh (#303): the merge-gate and sweep verbs are real,
// not a stub that passed. pr-files reads every page and fails on a failed or
// empty read; check-pr-files fails closed; a GitLab closing keyword closes
// every reference of its list on that line, also in a sibling and in find-pr
// merged; check-epic-acceptance and rerun-ci fail closed. The scan of a 1 MB
// description stays fast.
func TestRetiredIGitLabGateVerbs(t *testing.T) {
	diffs := proj + "/merge_requests/9/diffs"
	page := func(next, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Next-Page", next)
			answer(http.StatusOK, body)(w, r)
		}
	}
	l := newLab(t)
	l.on("GET "+diffs, page("2", `[{"old_path":"a.txt","new_path":"a.txt"},{"old_path":"old/b.sh","new_path":"new/b.sh","renamed_file":true},{"old_path":"c.md","new_path":"c.md","new_file":true}]`),
		answer(http.StatusOK, `[{"new_path":"y"}]`))
	check(t, l.adapter(), 0, "a.txt\nnew/b.sh\nc.md\ny\n", "pr-files", "9")
	l = newLab(t)
	l.on("GET "+diffs, answer(http.StatusInternalServerError, `{"message":"down"}`))
	check(t, l.adapter(), 1, "", "pr-files", "9")
	if msg := check(t, l.adapter(), 1, "", "check-pr-files", "9"); strings.Contains(msg, "no forbidden files") || !strings.Contains(msg, "failing closed") {
		t.Errorf("check-pr-files on a failed read: %q", msg)
	}
	l = newLab(t)
	l.on("GET "+diffs, answer(http.StatusOK, ``))
	check(t, l.adapter(), 1, "", "pr-files", "9")
	l = newLab(t)
	l.json("GET "+diffs, `[{"new_path":"src/app.py"},{"new_path":"README.md"}]`)
	if out, err := l.adapter().Do(context.Background(), "check-pr-files", []string{"9"}, nil); err != nil || !strings.Contains(string(out), "\nno forbidden files") {
		t.Errorf("check-pr-files clean: %q, %v", out, err)
	}

	siblings := `[{"iid":9,"title":"fix: a","state":"opened","source_branch":"fix/issue-42-a","description":"Closes #42"},` +
		`{"iid":11,"title":"fix: b","state":"opened","source_branch":"fix/issue-42-b","description":"Part of #42"}]`
	gate := func(body, list string) (string, string) {
		t.Helper()
		l := newLab(t)
		text, _ := json.Marshal(body)
		l.json("GET "+proj+"/merge_requests/9", `{"iid":9,"description":`+string(text)+`}`)
		l.json("GET "+proj+"/merge_requests", list)
		out, err := l.adapter().Do(context.Background(), "check-closing-keyword", []string{"9", "42"}, nil)
		code := strconv.Itoa(codeOf(t, err))
		return code, string(out)
	}
	if code, out := gate("Closes #42", `[{"iid":9,"source_branch":"fix/issue-42-a","description":"Closes #42"}]`); code != "0" || strings.Contains(out, "unverified") {
		t.Errorf("the only MR: exit %s, %q", code, out)
	}
	if code, _ := gate("Part of #42", siblings); code != "0" {
		t.Errorf("no closing keyword: exit %s", code)
	}
	for body, want := range map[string]string{
		"Implements #42":          "1",
		"Closing #42":             "1",
		"Closes #40, #41 and #42": "1",
		"Fixes #40 #42":           "1",
		"Closes issues #40, group/sub/app#41, #42": "1",
		"Implements #40,#42":                       "1",
		"Closes #40 and see #42":                   "0",
		"Closes #40\n#42":                          "0",
	} {
		if code, _ := gate(body, siblings); code != want {
			t.Errorf("%q: exit %s, want %s", body, code, want)
		}
	}
	if code, _ := gate("Closes #42", `[{"iid":9,"source_branch":"a","description":"Closes #42"},{"iid":11,"source_branch":"b","description":"Closes #7, #42"}]`); code != "1" {
		t.Errorf("a sibling closing #42 later in a list: exit %s", code)
	}

	merged := func(description string) *lab {
		l := newLab(t)
		text, _ := json.Marshal(description)
		l.json("GET "+proj+"/merge_requests", `[{"iid":14,"title":"feat: y","state":"merged","source_branch":"feature/y","description":`+string(text)+`}]`)
		return l
	}
	host := strings.TrimPrefix(newLab(t).srv.URL, "http://")
	l = merged("Closes #60, #61 and issue #62. Depends on #63. Resolving http://" + host + "/group/sub/app/-/issues/51. Closes http://" + host + "/other/proj/-/issues/52")
	for n, hit := range map[string]bool{"60": true, "61": true, "62": true, "51": true, "63": false, "52": false} {
		want := ""
		if hit {
			want = `{"number": 14, "state": "MERGED", "title": "feat: y", "headRefName": "feature/y"}` + "\n"
		}
		check(t, l.adapter(), 0, want, "find-pr", n, "merged")
	}
	check(t, merged("Closes https://gitlab.evil.example/group/sub/app/-/issues/53").adapter(), 0, "", "find-pr", "53", "merged")

	big := strings.Repeat("fix#1 ", 174763)[:1048576]
	start := time.Now()
	if code, _ := gate(big, `[{"iid":9,"source_branch":"b9","description":"Closes #42"},{"iid":11,"source_branch":"b11","description":`+strconv.Quote(big)+`}]`); code != "0" {
		t.Errorf("a 1 MB 'fix#1 ' body: exit %s", code)
	}
	check(t, merged(big).adapter(), 0, "", "find-pr", "42", "merged")
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("the closing scan of 1 MB descriptions took %s", took)
	}

	epic := func(body string) *lab {
		l := newLab(t)
		l.json("GET "+proj+"/issues/42", body)
		return l
	}
	check(t, epic(`{"iid":42,"description":"Epic.\n\n- [ ] Ship the adapter\n- [x] Write the README"}`).adapter(), 1, "Ship the adapter\n", "check-epic-acceptance", "42")
	check(t, epic(`{"iid":42,"description":"- [x] Ship the adapter\n- [X] Write the README"}`).adapter(), 0, "", "check-epic-acceptance", "42")
	check(t, epic(`{"iid":42}`).adapter(), 1, "", "check-epic-acceptance", "42")
	check(t, newLab(t).adapter(), 1, "", "check-epic-acceptance", "42")

	l = newLab(t)
	l.json("GET "+proj+"/merge_requests/9", `{"iid":9,"head_pipeline":{"id":555,"status":"failed"}}`)
	l.on("POST "+proj+"/pipelines/555/retry", answer(http.StatusCreated, `{"id":555}`))
	check(t, l.adapter(), 0, "rerun-ci: retried pipeline 555 for MR !9\n", "rerun-ci", "9")
	if w := l.writes(); len(w) != 1 || w[0].path != proj+"/pipelines/555/retry" {
		t.Errorf("rerun-ci writes = %+v", w)
	}
	l = newLab(t)
	l.json("GET "+proj+"/merge_requests/9", `{"iid":9,"head_pipeline":null}`)
	check(t, l.adapter(), 1, "", "rerun-ci", "9")
	l = newLab(t)
	l.json("GET "+proj+"/merge_requests/9", `{"iid":9,"head_pipeline":{"id":555}}`)
	l.on("POST "+proj+"/pipelines/555/retry", answer(http.StatusForbidden, `{"message":"403 Forbidden"}`))
	check(t, l.adapter(), 1, "", "rerun-ci", "9")
}

// test-gitlab-normalised-shapes.sh (#735): the lists and view-issue add the
// GitHub-shaped keys the router reads next to GitLab's own; a merge request
// that does not prove it is from this project is cross-repository; a list that
// is not a list, or a bad later page, is an error with no partial output;
// view-issue lists its notes oldest first without system notes, and --spec and
// --since-stage cut them as on GitHub.
func TestRetiredIGitLabNormalisedShapes(t *testing.T) {
	decode := func(t *testing.T, a *Adapter, verb string, args ...string) any {
		t.Helper()
		out, err := a.Do(context.Background(), verb, args, nil)
		if err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		var v any
		if err := json.Unmarshal(out, &v); err != nil {
			t.Fatalf("%s: %q is no JSON: %v", verb, out, err)
		}
		return v
	}
	field := func(v any, path ...any) any {
		for _, p := range path {
			switch k := p.(type) {
			case int:
				v = v.([]any)[k]
			case string:
				v = v.(map[string]any)[k]
			}
		}
		return v
	}
	same := func(name string, got, want any) {
		t.Helper()
		if g, w := strconv.Quote(jsonText(got)), strconv.Quote(jsonText(want)); g != w {
			t.Errorf("%s = %s, want %s", name, g, w)
		}
	}

	l := newLab(t)
	l.json("GET "+proj+"/issues", `[{"iid":5,"title":"Add login","state":"opened","description":"the body","labels":["pipeline:ready","bug"],"web_url":"https://x/5"},`+
		`{"iid":6,"title":"No body","state":"opened","description":null,"labels":[]},{"iid":7,"labels":[{"name":"x"}]}]`)
	issues := decode(t, l.adapter(), "list-issues")
	same("AC1 number", field(issues, 0, "number"), 5)
	same("AC1 body", field(issues, 0, "body"), "the body")
	same("AC1 null body", field(issues, 1, "body"), "")
	same("AC1 labels", field(issues, 0, "labels"), []any{map[string]any{"name": "pipeline:ready"}, map[string]any{"name": "bug"}})
	same("AC1 no labels", field(issues, 1, "labels"), []any{})
	same("AC1 {name} label kept", field(issues, 2, "labels", 0, "name"), "x")
	same("AC1 raw keys", []any{field(issues, 0, "iid"), field(issues, 0, "web_url"), field(issues, 0, "state")}, []any{5, "https://x/5", "opened"})

	l = newLab(t)
	l.json("GET "+proj+"/merge_requests", `[{"iid":9,"title":"fix: guard","state":"opened","draft":true,"labels":["pipeline:review"],"source_branch":"fix/issue-5-guard","target_branch":"main","source_project_id":1,"target_project_id":1},`+
		`{"iid":10,"source_branch":"feat/x","target_branch":"main","source_project_id":1,"target_project_id":1},{"iid":11,"sourceBranch":"fix/issue-6-x","targetBranch":"main"},`+
		`{"iid":1,"source_project_id":5,"target_project_id":4},{"iid":2,"target_project_id":4},{"iid":3,"source_project_id":4},{"iid":4}]`)
	prs := decode(t, l.adapter(), "list-prs")
	same("AC2 keys", []any{field(prs, 0, "number"), field(prs, 0, "headRefName"), field(prs, 0, "baseRefName"), field(prs, 0, "labels", 0, "name"), field(prs, 0, "source_branch")},
		[]any{9, "fix/issue-5-guard", "main", "pipeline:review", "fix/issue-5-guard"})
	same("AC2 isDraft", []any{field(prs, 0, "isDraft"), field(prs, 1, "isDraft")}, []any{true, false})
	same("AC2 camel-case branches", []any{field(prs, 2, "headRefName"), field(prs, 2, "baseRefName")}, []any{"fix/issue-6-x", "main"})
	same("AC3 isCrossRepository", []any{field(prs, 1, "isCrossRepository"), field(prs, 3, "isCrossRepository"), field(prs, 4, "isCrossRepository"),
		field(prs, 5, "isCrossRepository"), field(prs, 6, "isCrossRepository")}, []any{false, true, true, true, true})

	for _, bad := range []string{"not json at all", `{"message":"401 Unauthorized"}`} {
		l = newLab(t)
		l.json("GET "+proj+"/issues", bad)
		l.json("GET "+proj+"/merge_requests", bad)
		check(t, l.adapter(), 1, "", "list-issues")
		check(t, l.adapter(), 1, "", "list-prs")
	}

	var full []string
	for i := 1; i <= 100; i++ {
		full = append(full, `{"iid":`+strconv.Itoa(i)+`}`)
	}
	first := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Next-Page", "2")
		answer(http.StatusOK, "["+strings.Join(full, ",")+"]")(w, r)
	}
	paged := func(second string) *lab {
		l := newLab(t)
		l.on("GET "+proj+"/issues", first, answer(http.StatusOK, second))
		l.on("GET "+proj+"/merge_requests", first, answer(http.StatusOK, strings.Replace(second, "101", "102", 1)))
		return l
	}
	l = paged(`[{"iid":101,"source_branch":"fix/issue-101-x","state":"opened","assignees":[{"username":"owner"}]}]`)
	same("AC5 both issue pages", []any{field(decode(t, l.adapter(), "list-issues", "--no-body"), 100, "number")}, []any{101})
	l = paged(`[{"iid":101,"source_branch":"fix/issue-101-x","state":"opened","assignees":[{"username":"owner"}]}]`)
	same("AC5 assignee on page two", field(decode(t, l.adapter(), "list-assignees"), "101"), []any{"owner"})
	l = paged(`[{"iid":101,"source_branch":"fix/issue-101-x","state":"opened"}]`)
	same("AC5 MR on page two", field(decode(t, l.adapter(), "list-prs"), 100, "headRefName"), "fix/issue-101-x")
	l = paged(`[{"iid":101,"source_branch":"fix/issue-101-x","state":"opened"}]`)
	same("AC5 find-pr on page two", field(decode(t, l.adapter(), "find-pr", "101"), "number"), 102)
	for _, v := range [][]string{{"list-issues"}, {"list-assignees"}, {"list-prs"}, {"find-pr", "101"}} {
		check(t, paged(`{"error":"bad page"}`).adapter(), 1, "", v[0], v[1:]...)
	}

	view := func() *lab {
		l := newLab(t)
		l.json("GET user", `{"username":"talos"}`) // the stage comments are the adapter's own
		l.json("GET "+proj+"/issues/42", `{"iid":42,"title":"Epic","state":"opened","description":"Body text","labels":["spec:ready","p2"],"web_url":"https://x/42"}`)
		l.on("GET "+proj+"/issues/42/notes", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Next-Page", "2")
			answer(http.StatusOK, `[{"id":1,"body":"first human","system":false,"author":{"username":"alice"},"created_at":"2026-10-01T10:00:00Z"},`+
				`{"id":2,"body":"assigned to @bob","system":true,"author":{"username":"alice"},"created_at":"2026-10-01T11:00:00Z"}]`)(w, r)
		}, answer(http.StatusOK, `[{"id":3,"body":"**PM spec:** the spec v1","author":{"username":"talos"},"created_at":"2026-10-02T10:00:00Z"},`+
			`{"id":4,"body":"**PM spec:** the spec v2","author":{"username":"talos"},"created_at":"2026-10-03T10:00:00Z"},`+
			`{"id":5,"body":"later human","author":{"username":"bob"},"created_at":"2026-10-04T10:00:00Z"}]`))
		return l
	}
	bodies := func(v any) []string {
		var out []string
		for _, c := range field(v, "comments").([]any) {
			out = append(out, field(c, "body").(string))
		}
		return out
	}
	issue := decode(t, view().adapter(), "view-issue", "42")
	same("AC7 keys", []any{field(issue, "number"), field(issue, "title"), field(issue, "state"), field(issue, "body"), field(issue, "labels", 1, "name"), field(issue, "web_url")},
		[]any{42, "Epic", "opened", "Body text", "p2", "https://x/42"})
	same("AC7 comments", bodies(issue), []string{"first human", "**PM spec:** the spec v1", "**PM spec:** the spec v2", "later human"})
	same("AC7 a note's shape", []any{field(issue, "comments", 0, "author", "login"), field(issue, "comments", 0, "createdAt")}, []any{"alice", "2026-10-01T10:00:00Z"})

	spec := decode(t, view().adapter(), "view-issue", "42", "--spec")
	keys := []string{}
	for k := range spec.(map[string]any) {
		keys = append(keys, k)
	}
	same("AC8 --spec keys", len(keys), 4)
	same("AC8 --spec fields", []bool{field(spec, "title") != nil, field(spec, "body") != nil, field(spec, "labels") != nil}, []bool{true, true, true})
	same("AC8 --spec keeps the latest PM spec", bodies(spec), []string{"**PM spec:** the spec v2"})
	since := decode(t, view().adapter(), "view-issue", "42", "--since-stage")
	same("AC9 --since-stage", bodies(since), []string{"**PM spec:** the spec v2", "later human"})
	same("AC9 earlier_comments", field(since, "earlier_comments"), 1)

	l = newLab(t)
	l.json("GET "+proj+"/merge_requests/9/notes", `[{"id":7,"body":"m","system":false,"author":{"username":"bot"},"created_at":"2026-10-01T10:00:00.000+02:00","updated_at":"2026-10-02T10:00:00.123+02:00"}]`)
	same("AC6 #1514 updatedAt", field(decode(t, l.adapter(), "read-comments", "9"), "comments", 0, "updatedAt"), "2026-10-02T10:00:00.123+02:00")

	l = newLab(t)
	l.on("GET "+proj+"/issues/42/notes", answer(http.StatusOK, `[]`))
	check(t, l.adapter(), 1, "", "view-issue", "42")
	l = newLab(t)
	l.json("GET "+proj+"/issues/42", `{"iid":42}`)
	l.on("GET "+proj+"/issues/42/notes", answer(http.StatusInternalServerError, `{"message":"down"}`))
	check(t, l.adapter(), 1, "", "view-issue", "42")
	check(t, l.adapter(), 1, "", "view-issue", "42", "--spec")
	check(t, l.adapter(), 1, "", "view-issue", "x;1")
	l = newLab(t)
	l.json("GET "+proj+"/issues/42", `[1,2]`)
	l.json("GET "+proj+"/issues/42/notes", `[]`)
	check(t, l.adapter(), 1, "", "view-issue", "42")

	l = newLab(t)
	for verb, want := range map[string][]string{
		"list-issues": {"glab api --paginate " + proj + "/issues?state=opened"},
		"list-prs":    {"glab api --paginate " + proj + "/merge_requests?state=opened"},
		"view-issue":  {"glab issue view 42 --output json", "issues/42/notes"},
	} {
		args := []string{"--dry-run"}
		if verb == "view-issue" {
			args = append(args, "42")
		}
		out, err := l.adapter().Do(context.Background(), verb, args, nil)
		for _, w := range want {
			if err != nil || !strings.Contains(string(out), w) || strings.Contains(string(out), "not implemented") {
				t.Errorf("AC11 %s: %q, %v; want %q", verb, out, err, w)
			}
		}
	}
	if n := len(l.sent("")); n != 0 {
		t.Errorf("AC11 the dry runs made %d requests", n)
	}
}

// test-gitlab-owner-verbs.sh (#763, #1649): upsert-pr-comment rewrites only
// the newest of the adapter's own marker notes and writes nothing when it
// cannot tell whose notes are whose; mark-needs-owner labels only after its
// question is posted, and with --work-item works on the issue; list-needs-owner
// is ordered by number and clears nothing when the list cannot be read.
func TestRetiredIGitLabOwnerVerbs(t *testing.T) {
	notes := proj + "/merge_requests/9/notes"
	mark := "<!-- talos:spend -->"
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, []byte("Spend line"), 0o644); err != nil {
		t.Fatal(err)
	}
	upsert := []string{"9", "--marker", "spend", "--body-file", file}
	world := func(user string, list ...string) *lab {
		l := newLab(t)
		if user != "" {
			l.json("GET user", user)
		}
		l.json("GET "+notes, "["+strings.Join(list, ",")+"]")
		l.on("POST "+notes, answer(http.StatusCreated, `{"id":50}`))
		l.json("PUT "+notes+"/11", `{"id":11}`)
		return l
	}
	bot := `{"username":"bot"}`

	l := world(bot, note(10, "bot", "Older\n\n"+mark), note(11, "bot", "Old\n\n"+mark), note(12, "owner", "Theirs\n\n"+mark))
	check(t, l.adapter(), 0, "upserted pr=9 comment=updated\n", "upsert-pr-comment", upsert...)
	if w := l.writes(); len(w) != 1 || w[0].method != http.MethodPut || w[0].path != notes+"/11" || w[0].body != `{"body": "Spend line\n\n<!-- talos:spend -->"}` {
		t.Errorf("AC2 not the newest own note: %+v", w)
	}
	l = world(bot, note(11, "owner", "Old\n\n"+mark))
	check(t, l.adapter(), 0, "upserted pr=9 comment=created\n", "upsert-pr-comment", upsert...)
	if w := l.writes(); len(w) != 1 || w[0].method != http.MethodPost {
		t.Errorf("AC3 another user's note: %+v", w)
	}
	for name, l := range map[string]*lab{
		"a failed identity lookup": world(""),
		"an empty username":        world(`{"username":""}`),
	} {
		if msg := check(t, l.adapter(), 1, "", "upsert-pr-comment", upsert...); !strings.Contains(msg, "pipeline-vcs: upsert-pr-comment:") || len(l.writes()) != 0 {
			t.Errorf("AC4 %s: %q, %d writes", name, msg, len(l.writes()))
		}
	}
	l = newLab(t)
	l.json("GET user", bot)
	l.on("GET "+notes, answer(http.StatusInternalServerError, `{"message":"down"}`))
	if msg := check(t, l.adapter(), 1, "", "upsert-pr-comment", upsert...); !strings.Contains(msg, "pipeline-vcs: upsert-pr-comment:") || len(l.writes()) != 0 {
		t.Errorf("AC4 an unreadable list: %q", msg)
	}
	l = newLab(t)
	l.json("GET user", bot)
	l.json("GET "+notes, `[]`)
	l.on("POST "+notes, answer(http.StatusForbidden, `{"message":"403 Forbidden"}`))
	if msg := check(t, l.adapter(), 1, "", "upsert-pr-comment", upsert...); !strings.Contains(msg, "pipeline-vcs: upsert-pr-comment:") {
		t.Errorf("AC4 a failed write: %q", msg)
	}

	owner := func(kind string, posted http.HandlerFunc, list ...string) *lab {
		l := newLab(t)
		l.json("GET user", bot)
		base := proj + "/" + kind + "/9"
		l.json("GET "+base, `{"iid":9,"web_url":"https://git.example.test/9"}`)
		l.json("GET "+base+"/notes", "["+strings.Join(list, ",")+"]")
		l.on("POST "+base+"/notes", posted)
		l.json("PUT "+base, `{"iid":9}`)
		return l
	}
	created := answer(http.StatusCreated, `{"id":8}`)
	labelled := func(l *lab, kind string) bool {
		for _, w := range l.writes() {
			if w.method == http.MethodPut && w.path == proj+"/"+kind+"/9" && strings.Contains(w.body, `"add_labels": "`+needsOwnerLabel+`"`) {
				return true
			}
		}
		return false
	}
	l = owner("merge_requests", created)
	if out, err := l.adapter().Do(context.Background(), "mark-needs-owner", []string{"9", "Which option?"}, nil); err != nil || !strings.HasSuffix(string(out), "marked n=9 comment=posted\n") {
		t.Errorf("AC5: %q, %v", out, err)
	}
	if w := l.writes(); len(w) != 2 || w[0].method != http.MethodPost || w[0].body != `{"body": "Which option?\n\n`+needsOwnerMarker+`"}` || !labelled(l, "merge_requests") {
		t.Errorf("AC5 post then label: %+v", w)
	}
	l = owner("merge_requests", answer(http.StatusForbidden, `{"message":"403 Forbidden"}`))
	check(t, l.adapter(), 1, "", "mark-needs-owner", "9", "Which option?")
	if labelled(l, "merge_requests") {
		t.Error("AC6 a failed post still labelled")
	}
	l = newLab(t)
	l.json("GET user", bot)
	l.on("GET "+notes, answer(http.StatusInternalServerError, `{"message":"down"}`))
	check(t, l.adapter(), 1, "", "mark-needs-owner", "9", "Which option?")
	if n := len(l.writes()); n != 0 {
		t.Errorf("AC6 a failed read wrote %d times", n)
	}

	question := filepath.Join(t.TempDir(), "q")
	if err := os.WriteFile(question, []byte("Which epic split?"), 0o644); err != nil {
		t.Fatal(err)
	}
	for form, args := range map[string][]string{
		"positional": {"9", "Which epic split?", "--work-item"},
		"file":       {"9", "--body-file", question, "--work-item"},
	} {
		l = owner("issues", created)
		out, err := l.adapter().Do(context.Background(), "mark-needs-owner", args, nil)
		if err != nil || !strings.HasSuffix(string(out), "marked n=9 comment=posted\n") || !labelled(l, "issues") {
			t.Errorf("#1649 %s: %q, %v, writes %+v", form, out, err, l.writes())
		}
		for _, s := range l.sent("") {
			if strings.Contains(s.path, "merge_requests") {
				t.Errorf("#1649 %s touched a merge request: %+v", form, s)
			}
		}
	}
	l = owner("issues", created, note(20, "bot", "Which epic split?\n\n"+needsOwnerMarker))
	if out, err := l.adapter().Do(context.Background(), "mark-needs-owner", []string{"9", "Which epic split?", "--work-item"}, nil); err != nil ||
		!strings.HasSuffix(string(out), "marked n=9 comment=existing\n") {
		t.Errorf("#1649 asked twice: %q, %v", out, err)
	}

	lists := func(mrs http.HandlerFunc) *lab {
		l := newLab(t)
		l.json("GET user", bot)
		l.on("GET "+proj+"/merge_requests", mrs)
		l.json("GET "+proj+"/merge_requests/12/notes", `[`+note(30, "bot", "Q twelve?\n\n"+needsOwnerMarker)+`,`+note(31, "owner", "Go with A")+`]`)
		l.json("GET "+proj+"/merge_requests/5/notes", `[`+note(40, "bot", "Q five?\n\n"+needsOwnerMarker)+`]`)
		l.json("PUT "+proj+"/merge_requests/12", `{"iid":12}`)
		return l
	}
	three := answer(http.StatusOK, `[{"iid":12,"labels":["`+needsOwnerLabel+`","bug"]},{"iid":8,"labels":["bug"]},{"iid":5,"labels":["`+needsOwnerLabel+`"]}]`)
	trusted := "TALOS_CFG_MARKERS_TRUSTED_AUTHORS=bot\nowner"
	check(t, lists(three).adapter(trusted), 0, "needs-owner n=5 kind=pr answered=no question=Q five?\nneeds-owner n=12 kind=pr answered=yes question=Q twelve?\n", "list-needs-owner")
	check(t, lists(three).adapter(trusted), 0, `[{"n": 5, "kind": "pr", "answered": "no", "question": "Q five?"}, {"n": 12, "kind": "pr", "answered": "yes", "question": "Q twelve?"}]`+"\n", "list-needs-owner", "--json")
	l = lists(three)
	out2, err := l.adapter(trusted).Do(context.Background(), "list-needs-owner", []string{"--clear-answered"}, nil)
	if w := l.writes(); err != nil || len(w) != 1 || w[0].path != proj+"/merge_requests/12" || !strings.Contains(string(out2), "cleared n=12") || strings.Contains(string(out2), "cleared n=5") {
		t.Errorf("AC8 clear: %q, %v, writes %+v", out2, err, w)
	}
	l = lists(answer(http.StatusInternalServerError, `{"message":"down"}`))
	check(t, l.adapter(trusted), 1, "", "list-needs-owner", "--clear-answered")
	if n := len(l.writes()); n != 0 {
		t.Errorf("AC8 a failed list cleared %d", n)
	}

	for _, v := range [][]string{append([]string{"upsert-pr-comment"}, upsert...), {"mark-needs-owner", "9", "text"}, {"list-needs-owner", "--clear-answered"}} {
		l = newLab(t)
		out, err := l.adapter().Do(context.Background(), v[0], append(v[1:], "--dry-run"), nil)
		want := "merge_requests/9/notes"
		if v[0] == "list-needs-owner" {
			want = "merge_requests"
		}
		if err != nil || !strings.Contains(string(out), "[dry-run]") || !strings.Contains(string(out), want) || len(l.sent("")) != 0 {
			t.Errorf("AC9 %s: %q, %v, %d requests", v[0], out, err, len(l.sent("")))
		}
	}
}

// test-gitlab-pr-checks-fallback.sh (#737, #1689): with no named checks the
// head pipeline decides; with names, the latest run of each named job of the
// head pipeline decides. Only a finished pipeline of the MR's own head proves a
// job missing; anything unproven is pending, and a failed read is a failure.
func TestRetiredIGitLabRequiredChecksFallback(t *testing.T) {
	head, old := strings.Repeat("1", 40), strings.Repeat("2", 40)
	mr := func(status, sha string) string {
		pipe := "null"
		if status != "" {
			pipe = `{"id":501,"status":"` + status + `"`
			if sha != "-" {
				pipe += `,"sha":"` + sha + `"`
			}
			pipe += "}"
		}
		return `{"iid":9,"sha":"` + head + `","head_pipeline":` + pipe + `}`
	}
	job := func(id int, name, status string) string {
		return `{"id":` + strconv.Itoa(id) + `,"name":"` + name + `","status":"` + status + `"}`
	}
	jobs := func(list ...string) string { return "[" + strings.Join(list, ",") + "]" }
	run := func(t *testing.T, required, mrBody string, jobPages ...http.HandlerFunc) (int, string, *lab) {
		t.Helper()
		l := newLab(t)
		if mrBody != "" {
			l.on("GET "+proj+"/merge_requests/9", answer(http.StatusOK, mrBody))
		}
		if len(jobPages) > 0 {
			l.on("GET "+proj+"/pipelines/501/jobs", jobPages...)
		}
		a := l.adapter("TALOS_CFG_MERGE_REQUIRED_CHECKS=" + required)
		out, err := a.Do(context.Background(), "pr-checks-required", []string{"9"}, nil)
		said := string(out) + strings.Join(a.TakeNotices(), "\n")
		if err != nil {
			said += err.Error()
		}
		return codeOf(t, err), said, l
	}
	okJobs := func(body string) http.HandlerFunc { return answer(http.StatusOK, body) }
	for _, c := range []struct {
		name, required, mr, jobs string
		code                     int
		says, never              string
	}{
		{"AC1 a successful head pipeline", "", mr("success", head), "", 0, "pr-checks-required: all required checks passed: ", ""},
		{"AC2 a failed head pipeline", "", mr("failed", head), "", 1, "pr-checks-required: failed:", "merge.required_checks is empty"},
		{"AC2 canceled", "", mr("canceled", head), "", 1, "", ""},
		{"AC3 running", "", mr("running", head), "", 2, "pr-checks-required: pending or missing:", ""},
		{"AC3 pending", "", mr("pending", head), "", 2, "pr-checks-required: pending or missing:", ""},
		{"AC3 created", "", mr("created", head), "", 2, "pr-checks-required: pending or missing:", ""},
		{"AC3 skipped", "", mr("skipped", head), "", 2, "", ""},
		{"AC3 manual", "", mr("manual", head), "", 2, "", ""},
		{"AC3 an unknown status", "", mr("bogus", head), "", 1, "", ""},
		{"AC4 a null head pipeline", "", mr("", "-"), "", 2, "", ""},
		{"AC4 no head_pipeline field", "", `{"iid":9,"sha":"` + head + `"}`, "", 2, "", ""},
		{"AC5 an older commit's pipeline", "", mr("success", old), "", 2, "", ""},
		{"AC5 a pipeline with no sha", "", mr("success", "-"), "", 0, "", ""},
		{"AC6 every named job passed", "build\ntest", mr("running", head), jobs(job(1, "build", "success"), job(2, "test", "success"), job(3, "lint", "failed")), 0, "pr-checks-required: all required checks passed: build, test", ""},
		{"AC7 a failed named job beside a running one", "build\ntest", mr("running", head), jobs(job(1, "build", "failed"), job(2, "test", "running")), 1, "pr-checks-required: failed: build", ""},
		{"AC7 a pending named job", "build\ntest", mr("running", head), jobs(job(1, "build", "success"), job(2, "test", "pending")), 2, "", ""},
		{"AC7 absent from a running pipeline", "build\ntest", mr("running", head), jobs(job(1, "build", "success")), 2, "pr-checks-required: pending or missing: test", "required: missing:"},
		{"#1689 absent from a finished pipeline", "build\ntest", mr("success", head), jobs(job(1, "build", "success")), 2, "pr-checks-required: missing: head=" + head + " test", ""},
		{"#1689 unproven: unknown status", "build\ntest", mr("bogus", head), jobs(job(1, "build", "success")), 2, "", "required: missing:"},
		{"#1689 unproven: canceling", "build\ntest", mr("canceling", head), jobs(job(1, "build", "success")), 2, "", "required: missing:"},
		{"#1689 unproven: skipped", "build\ntest", mr("skipped", head), jobs(job(1, "build", "success")), 2, "", "required: missing:"},
		{"#1689 unproven: no pipeline sha", "build\ntest", mr("success", "-"), jobs(job(1, "build", "success")), 2, "", "required: missing:"},
		{"#1689 unproven: no MR sha", "build\ntest", strings.Replace(mr("success", head), `"sha":"`+head+`","head`, `"head`, 1), jobs(job(1, "build", "success")), 2, "", "required: missing:"},
		{"AC7 an unnamed failed job", "build\ntest", mr("running", head), jobs(job(1, "build", "success"), job(2, "test", "success"), job(3, "deploy", "failed")), 0, "", ""},
		{"AC8 a passed retry", "build\ntest", mr("running", head), jobs(job(1, "build", "failed"), job(4, "build", "success"), job(2, "test", "success")), 0, "", ""},
		{"AC8 the highest id in any order", "build\ntest", mr("running", head), jobs(job(7, "build", "success"), job(4, "build", "failed"), job(2, "test", "success")), 0, "", ""},
		{"AC8 a failed latest retry", "build\ntest", mr("running", head), jobs(job(9, "build", "failed"), job(4, "build", "success"), job(2, "test", "success")), 1, "", ""},
		{"AC8 exact names", "build\ntest", mr("running", head), jobs(job(1, "Build", "success"), job(2, "build-all", "success"), job(3, "test", "success")), 2, "", ""},
		{"AC9 no head pipeline", "build\ntest", mr("", "-"), "", 2, "pr-checks-required: missing: head=" + head + " build, test", ""},
		{"#1689 no head_pipeline key", "build\ntest", `{"iid":9,"sha":"` + head + `"}`, "", 2, "", "required: missing:"},
		{"AC10 unparseable MR", "", "not json", "", 1, "pipeline-vcs: pr-checks-required:", ""},
		{"AC10 unparseable MR, named", "build", "not json", "", 1, "pipeline-vcs: pr-checks-required:", ""},
		{"AC10 unparseable jobs", "build", mr("running", head), "not json", 1, "pipeline-vcs: pr-checks-required:", ""},
		{"AC12 an MR that cannot be read", "", "", "", 1, "pipeline-vcs: pr-checks-required:", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			var pages []http.HandlerFunc
			if c.jobs != "" {
				pages = append(pages, okJobs(c.jobs))
			}
			code, said, _ := run(t, c.required, c.mr, pages...)
			if code != c.code || !strings.Contains(said, c.says) || (c.never != "" && strings.Contains(said, c.never)) {
				t.Errorf("exit %d, said %q; want exit %d saying %q, never %q", code, said, c.code, c.says, c.never)
			}
		})
	}

	first := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Next-Page", "2")
		okJobs(jobs(job(1, "build", "success")))(w, r)
	}
	if code, said, l := run(t, "build\ntest", mr("running", head), first, okJobs(jobs(job(2, "test", "success")))); code != 0 || len(l.sent(http.MethodGet)) != 3 {
		t.Errorf("AC9 every page of jobs: exit %d %q, reads %+v", code, said, l.sent(http.MethodGet))
	}
	if code, said, _ := run(t, "build", mr("running", head), answer(http.StatusInternalServerError, `{"message":"down"}`)); code != 1 || !strings.Contains(said, "pipeline-vcs: pr-checks-required:") {
		t.Errorf("AC10 a failed jobs read: exit %d %q", code, said)
	}
	check(t, newLab(t).adapter(), 1, "", "pr-checks-required", "x;1")
	l := newLab(t)
	if out, err := l.adapter().Do(context.Background(), "pr-checks-required", []string{"9", "--dry-run"}, nil); err != nil || !strings.Contains(string(out), "[dry-run]") || len(l.sent("")) != 0 {
		t.Errorf("AC10 dry run: %q, %v, %d requests", out, err, len(l.sent("")))
	}
	l = newLab(t)
	l.json("GET "+proj+"/merge_requests/9", mr("running", head))
	check(t, l.adapter(), 2, "", "pr-checks-required", "9", "--wait", "60")
	if n := len(l.sent(http.MethodGet)); n > 1 {
		t.Errorf("AC11 --wait read the MR %d times; GitLab does not poll", n)
	}
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// test-design-built-providers.sh AC14 (#1661): pr-merge-commit of a squash
// merge, where GitLab leaves merge_commit_sha null, names the squash commit on
// the target branch, never the MR head.
func TestRetiredIPRMergeCommitOfASquashMerge(t *testing.T) {
	const head, merge = "0123456789abcdef0123456789abcdef01234567", "fedcba9876543210fedcba9876543210fedcba98"
	l := newLab(t)
	l.json("GET "+proj+"/merge_requests/5", `{"iid":5,"state":"merged","sha":"`+head+`","merge_commit_sha":null,"squash_commit_sha":"`+merge+`"}`)
	check(t, l.adapter(), 0, merge+"\n", "pr-merge-commit", "5")
}

// test-map-refresh-889.sh AC1/AC2 on GitLab (#889): list-merged-prs prints
// number, issue (null when unknown), title and merge time, newest first, merged
// only and since the date: 14 names no issue, 11 closes #7 by keyword, 10 is on
// the branch of issue 5; 12 was closed unmerged and 13 merged before the date.
// A failed read exits 1 and prints nothing; a malformed --since exits 1.
func TestRetiredIGitLabListMergedPRs(t *testing.T) {
	l := newLab(t)
	l.json("GET "+proj+"/merge_requests", `[
		{"iid":14,"title":"chore","state":"merged","merged_at":"2026-11-12T10:00:00Z","source_branch":"chore/x","description":""},
		{"iid":12,"title":"dropped","state":"closed","merged_at":null,"source_branch":"fix/issue-3-y","description":""},
		{"iid":11,"title":"fix it","state":"merged","merged_at":"2026-11-11T10:00:00Z","source_branch":"topic","description":"Closes #7"},
		{"iid":10,"title":"feature","state":"merged","merged_at":"2026-11-10T10:00:00Z","source_branch":"feat/issue-5-z","description":""},
		{"iid":13,"title":"old","state":"merged","merged_at":"2026-10-01T10:00:00Z","source_branch":"feat/issue-8-o","description":""}]`)
	check(t, l.adapter(), 0, `[{"number": 14, "issue": null, "title": "chore", "mergedAt": "2026-11-12T10:00:00Z"}, `+
		`{"number": 11, "issue": 7, "title": "fix it", "mergedAt": "2026-11-11T10:00:00Z"}, `+
		`{"number": 10, "issue": 5, "title": "feature", "mergedAt": "2026-11-10T10:00:00Z"}]`+"\n",
		"list-merged-prs", "--since", "2026-11-01")

	l = newLab(t)
	l.on("GET "+proj+"/merge_requests", answer(http.StatusInternalServerError, `{"message":"boom"}`))
	check(t, l.adapter(), 1, "", "list-merged-prs", "--since", "2026-11-01")
	check(t, l.adapter(), 1, "", "list-merged-prs", "--since", "yesterday")
}

// test-merge-queue-929.sh AC12: upsert-pr-comment --marker queue on GitLab.
func TestRetiredIGitLabUpsertQueueMarker(t *testing.T) {
	l := newLab(t)
	l.json("GET user", `{"username":"talos-bot"}`)
	l.json("GET "+proj+"/merge_requests/4/notes", `[`+note(5, "talos-bot", "old\n\n<!-- talos:queue -->")+`]`)
	l.json("PUT "+proj+"/merge_requests/4/notes/5", `{"id":5}`)
	out, err := l.adapter().Do(context.Background(), "upsert-pr-comment", []string{"4", "--marker", "queue", "--body-file", "-"}, []byte("queue: base=main"))
	if err != nil || string(out) != "upserted pr=4 comment=updated\n" {
		t.Fatalf("upsert = %q, %v", out, err)
	}
}

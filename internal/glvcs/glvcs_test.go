package glvcs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const (
	fakeToken = "fake-token-for-tests"
	proj      = "projects/group%2Fsub%2Fapp"
	shaA      = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaB      = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type sent struct {
	method, path, query, body string
}

// lab is a GitLab on localhost, served under a sub-path. A route is
// "METHOD path" and answers with its handlers in turn, the last one for good.
type lab struct {
	t      *testing.T
	srv    *httptest.Server
	dir    string
	mu     sync.Mutex
	routes map[string][]http.HandlerFunc
	seen   []sent
}

func newLab(t *testing.T) *lab {
	t.Helper()
	l := &lab{t: t, dir: t.TempDir(), routes: map[string][]http.HandlerFunc{}}
	l.srv = httptest.NewServer(http.HandlerFunc(l.serve))
	t.Cleanup(l.srv.Close)
	return l
}

func (l *lab) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/gitlab/api/v4/")
	key := r.Method + " " + path
	l.mu.Lock()
	l.seen = append(l.seen, sent{r.Method, path, r.URL.RawQuery, string(body)})
	list := l.routes[key]
	if len(list) > 1 {
		l.routes[key] = list[1:]
	}
	l.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+fakeToken {
		http.Error(w, `{"message":"401 Unauthorized"}`, http.StatusUnauthorized)
		return
	}
	if len(list) == 0 {
		http.Error(w, `{"message":"404 Not found"}`, http.StatusNotFound)
		return
	}
	list[0](w, r)
}

func answer(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func (l *lab) on(route string, handlers ...http.HandlerFunc) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.routes[route] = append(l.routes[route], handlers...)
}

func (l *lab) json(route, body string) { l.on(route, answer(http.StatusOK, body)) }

func (l *lab) sent(method string) []sent {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []sent
	for _, s := range l.seen {
		if method == "" || s.method == method {
			out = append(out, s)
		}
	}
	return out
}

func (l *lab) writes() []sent {
	var out []sent
	for _, s := range l.sent("") {
		if s.method != http.MethodGet {
			out = append(out, s)
		}
	}
	return out
}

// adapter makes an Adapter with an environment of its own.
func (l *lab) adapter(env ...string) *Adapter {
	l.t.Helper()
	base := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + l.dir,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(l.dir),
		"TALOS_RETRY_SLEEP_SCALE=0",
		"TALOS_CFG_ISSUES_ASSIGNEE=none",
	}
	a, err := New(Options{
		Dir:      l.dir,
		Repo:     "group/sub/app",
		Base:     "main",
		Endpoint: l.srv.URL + "/gitlab",
		Token:    fakeToken,
		Env:      append(base, env...),
	})
	if err != nil {
		l.t.Fatalf("New: %v", err)
	}
	return a
}

func codeOf(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	var coded interface{ ExitCode() int }
	if !errors.As(err, &coded) {
		t.Fatalf("the error has no ExitCode: %v", err)
	}
	if strings.Contains(err.Error(), fakeToken) {
		t.Fatalf("the error shows the token: %v", err)
	}
	return coded.ExitCode()
}

// check runs one verb and compares its status and stdout.
func check(t *testing.T, a *Adapter, code int, stdout string, verb string, args ...string) string {
	t.Helper()
	out, err := a.Do(context.Background(), verb, args, nil)
	if got := codeOf(t, err); got != code {
		t.Fatalf("%s %q: exit %d, want %d (%v)", verb, args, got, code, err)
	}
	if string(out) != stdout {
		t.Fatalf("%s %q: stdout %q, want %q", verb, args, out, stdout)
	}
	if err == nil {
		return ""
	}
	return err.Error()
}

func gitInit(t *testing.T, dir string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	cmd := exec.Command("git", "init", "-q", dir)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
}

// ── Addresses, options and the transport ─────────────────────────────────────

func TestSplitRemote(t *testing.T) {
	for raw, want := range map[string]remote{
		"group/sub/app": {path: "group/sub/app"},
		"https://git.example.test:8443/group/sub/app.git":      {scheme: "https", host: "git.example.test", port: "8443", path: "group/sub/app"},
		"https://someone@Git.Example.Test/group/sub/app/":      {scheme: "https", host: "git.example.test", path: "group/sub/app"},
		"ssh://git@git.example.test:22/group/sub/deep/app.git": {scheme: "ssh", host: "git.example.test", port: "22", path: "group/sub/deep/app"},
		"git@git.example.test:group/sub/app.git":               {scheme: "ssh", host: "git.example.test", path: "group/sub/app"},
	} {
		if got := splitRemote(raw); got != want {
			t.Errorf("splitRemote(%q) = %+v, want %+v", raw, got, want)
		}
	}
}

func TestEndpoint(t *testing.T) {
	for raw, want := range map[string]string{
		"git.example.test":                        "https://git.example.test",
		"https://git.example.test/gitlab/":        "https://git.example.test/gitlab",
		"https://git.example.test:8443/api/v4":    "https://git.example.test:8443",
		"http://git.example.test/sub/dir/api/v4/": "http://git.example.test/sub/dir",
		"ftp://git.example.test":                  "",
		"https://name@git.example.test":           "",
		"https://git.example.test/?page=1":        "",
	} {
		srv, err := parseEndpoint(raw)
		got := ""
		if err == nil {
			got = srv.root
		}
		if got != want {
			t.Errorf("parseEndpoint(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestTargetFromRemoteURL(t *testing.T) {
	a, err := New(Options{Dir: t.TempDir(), Repo: "https://git.example.test:8443/group/sub/app.git", Token: fakeToken, Env: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	c := &call{a: a, ctx: context.Background(), out: &bytes.Buffer{}, errb: &bytes.Buffer{}}
	where, err := c.target()
	if err != nil {
		t.Fatal(err)
	}
	if where.server.root != "https://git.example.test:8443" || where.ref != "group%2Fsub%2Fapp" || where.host != "git.example.test" {
		t.Fatalf("target = %+v on %+v", where, where.server)
	}
}

func TestNewRefusesBadOptions(t *testing.T) {
	for name, opts := range map[string]Options{
		"token with a line break": {Token: "fake\ntoken", Env: []string{}},
		"endpoint with a login":   {Endpoint: "https://name@git.example.test", Env: []string{}},
		"missing directory":       {Dir: filepath.Join(t.TempDir(), "none"), Env: []string{}},
	} {
		if _, err := New(opts); codeOf(t, err) != 1 {
			t.Errorf("%s: New gave %v", name, err)
		}
	}
}

func TestPaginationUsesOwnHostOnly(t *testing.T) {
	l := newLab(t)
	l.on("GET "+proj+"/issues",
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Link", `<https://elsewhere.example.test/api/v4/x?state=opened&per_page=100&page=2>; rel="next", <https://elsewhere.example.test/x?page=1>; rel="first"`)
			answer(http.StatusOK, `[{"iid":1,"labels":["a"],"description":"one","author":{"username":"ann"}}]`)(w, r)
		},
		answer(http.StatusOK, `[{"iid":2,"title":"é"}]`))
	check(t, l.adapter(), 0, `[{"iid": 1, "labels": [{"name": "a"}], "description": "one", "author": {"username": "ann", "login": "ann"}, "number": 1, "body": "one"}, `+
		`{"iid": 2, "title": "\u00e9", "number": 2, "body": "", "labels": []}]`+"\n", "list-issues")
	reads := l.sent(http.MethodGet)
	if len(reads) != 2 || reads[1].query != "state=opened&per_page=100&page=2" {
		t.Fatalf("reads = %+v", reads)
	}
}

func TestFailedPageIsNoPartialList(t *testing.T) {
	l := newLab(t)
	l.on("GET "+proj+"/merge_requests",
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Next-Page", "2")
			answer(http.StatusOK, `[{"iid":1}]`)(w, r)
		},
		answer(http.StatusBadGateway, `{"message":"down"}`))
	check(t, l.adapter(), 1, "", "list-prs")
}

func TestRedirects(t *testing.T) {
	l := newLab(t)
	var leaked []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = append(leaked, r.Header.Get("Authorization"))
		answer(http.StatusOK, `{"username":"mallory"}`)(w, r)
	}))
	defer other.Close()
	to := func(address string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, address, http.StatusTemporaryRedirect)
		}
	}
	l.on("GET user", to(other.URL+"/gitlab/api/v4/user"))
	check(t, l.adapter(), 3, "", "current-user")
	l.on("GET "+proj+"/merge_requests/5", to(l.srv.URL+"/gitlab/api/v4/projects/9/merge_requests/5"))
	l.json("GET projects/9/merge_requests/5", `{"iid":5,"sha":"`+shaA+`"}`)
	check(t, l.adapter(), 0, shaA+"\n", "pr-head", "5")
	l.on("POST "+proj+"/issues", to(l.srv.URL+"/gitlab/api/v4/projects/9/issues"))
	body := filepath.Join(l.dir, "body.md")
	if err := os.WriteFile(body, []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	check(t, l.adapter(), 1, "", "create-issue", "title", body)
	if len(leaked) != 0 {
		t.Fatalf("another host was asked, with %q", leaked)
	}
	if n := len(l.writes()); n != 1 {
		t.Fatalf("%d writes, want 1", n)
	}
}

func TestWritesAreNotRepeated(t *testing.T) {
	l := newLab(t)
	l.json("GET "+proj+"/issues/7", `{"iid":7,"web_url":"https://git.example.test/i/7"}`)
	l.on("POST "+proj+"/issues/7/notes", answer(http.StatusInternalServerError, `{"message":"boom `+fakeToken+`"}`))
	text := check(t, l.adapter(), 1, "", "comment-issue", "7", "hello there")
	if n := len(l.writes()); n != 1 {
		t.Fatalf("%d writes, want 1", n)
	}
	if !strings.Contains(text, "outcome is unknown") || !strings.Contains(text, "[redacted]") {
		t.Fatalf("error = %q", text)
	}
}

func TestRateLimitIsWaitedOut(t *testing.T) {
	l := newLab(t)
	l.json("GET "+proj+"/issues/7", `{"iid":7,"web_url":"https://git.example.test/i/7"}`)
	l.on("POST "+proj+"/issues/7/notes",
		answer(http.StatusTooManyRequests, `{"message":"slow down"}`),
		answer(http.StatusCreated, `{"id":31}`))
	journal := filepath.Join(l.dir, "journal")
	a := l.adapter("TALOS_WRITE_LOG=" + journal)
	check(t, a, 0, "https://git.example.test/i/7#note_31\n", "comment-issue", "7", "hello there")
	if notices := a.TakeNotices(); len(notices) != 1 || !strings.Contains(notices[0], "rate-limited, retry 1/5") {
		t.Fatalf("notices = %q", notices)
	}
	if data, _ := os.ReadFile(journal); string(data) != "comment-issue\n" {
		t.Fatalf("journal = %q", data)
	}
	l.on("GET "+proj+"/merge_requests/8", answer(http.StatusTooManyRequests, `{}`))
	check(t, l.adapter("TALOS_CFG_LIMITS_MAX_RETRIES=2"), 1, "", "view-pr", "8")
	count := 0
	for _, s := range l.sent(http.MethodGet) {
		if strings.HasSuffix(s.path, "/merge_requests/8") {
			count++
		}
	}
	if count != 3 {
		t.Fatalf("%d reads, want 3", count)
	}
}

// ── Dispatch ─────────────────────────────────────────────────────────────────

func TestRefusals(t *testing.T) {
	l := newLab(t)
	for _, tc := range []struct {
		code int
		args []string
		says string
	}{
		{1, []string{""}, "Usage"},
		{1, []string{"no-such-verb"}, "unknown verb: no-such-verb"},
		{1, []string{"pr-behind", "1"}, "unknown verb: pr-behind"},
		{1, []string{"user-id", "ann"}, "unknown verb: user-id"},
		{1, []string{"base-protection"}, "unknown verb: base-protection"},
		{2, []string{"pr-ci-runs", "1"}, "not supported for provider gitlab"},
		{2, []string{"list-sprint"}, "not implemented for provider 'gitlab'"},
		{2, []string{"cancel-pr-runs", "1"}, "not implemented for provider 'gitlab'"},
		{2, []string{"post-approval", "1", "qa"}, "shared layer"},
		{2, []string{"list-issues", "--issue", "3"}, "--issue is not implemented"},
		{1, []string{"pr-head", "abc"}, "expected a numeric MR iid"},
		{2, []string{"edit-pr-body", "1", "text"}, "only from --body-file"},
	} {
		text := check(t, l.adapter(), tc.code, "", tc.args[0], tc.args[1:]...)
		if !strings.Contains(text, tc.says) {
			t.Errorf("%q says %q, want %q", tc.args, text, tc.says)
		}
	}
	check(t, l.adapter("TALOS_RESULT_READONLY=1"), 2, "", "comment-pr", "1", "some text")
	if n := len(l.sent("")); n != 0 {
		t.Fatalf("%d requests, want none", n)
	}
}

func TestDryRunPlans(t *testing.T) {
	l := newLab(t)
	for _, tc := range [][]string{
		{"[dry-run] glab mr note 4 --message two words -R group/sub/app\n", "comment-pr", "4", "two words"},
		{"[dry-run] glab mr merge 4 --sha " + shaA + " -R group/sub/app\n", "merge-pr", "4", "--sha", shaA},
		{"[dry-run] glab issue update 3 --label a b --unlabel c -R group/sub/app\n", "label-issue", "3", "--add", "a b", "--remove", "c"},
		{"[dry-run] glab api --paginate " + proj + "/merge_requests?state=opened&per_page=100\n", "list-prs"},
	} {
		check(t, l.adapter(), 0, tc[0], tc[1], append(tc[2:], "--dry-run")...)
	}
	if n := len(l.sent("")); n != 0 {
		t.Fatalf("%d requests, want none", n)
	}
}

// ── Merge requests ───────────────────────────────────────────────────────────

func TestViewPR(t *testing.T) {
	l := newLab(t)
	mr := `{"iid":4,"state":"opened","labels":["x"],"source_branch":"issue-9","target_branch":"main","draft":true,"source_project_id":1,"target_project_id":1}`
	l.json("GET "+proj+"/merge_requests/4", mr)
	l.json("GET "+proj+"/merge_requests", `[`+mr+`]`)
	want := `{"iid": 4, "state": "opened", "labels": [{"name": "x"}], "source_branch": "issue-9", "target_branch": "main", "draft": true, ` +
		`"source_project_id": 1, "target_project_id": 1, "number": 4, "body": "", "headRefName": "issue-9", "baseRefName": "main", "isDraft": true, "isCrossRepository": false}` + "\n"
	check(t, l.adapter(), 0, want, "view-pr", "4")
	check(t, l.adapter(), 0, want, "view-pr", "issue-9")
	check(t, l.adapter(), 0, "draft\n", "pr-is-draft", "4")
	check(t, l.adapter(), 0, "open\nx\n", "pr-state", "4", "--labels")
}

func TestMergeable(t *testing.T) {
	for _, tc := range []struct {
		body, out string
		code      int
	}{
		{`{"merge_status":"can_be_merged"}`, "MERGEABLE\n", 0},
		{`{"merge_status":"can_be_merged","has_conflicts":true}`, "CONFLICTING\n", 1},
		{`{"merge_status":"unchecked","detailed_merge_status":"conflict"}`, "CONFLICTING\n", 1},
		{`{"merge_status":"checking"}`, "UNKNOWN\n", 2},
	} {
		l := newLab(t)
		l.json("GET "+proj+"/merge_requests/4", tc.body)
		check(t, l.adapter(), tc.code, tc.out, "pr-mergeable", "4")
	}
	check(t, newLab(t).adapter(), 2, "UNKNOWN\n", "pr-mergeable", "4")
}

func TestMergePinsTheHead(t *testing.T) {
	l := newLab(t)
	l.json("GET "+proj+"/merge_requests/4", `{"iid":4,"state":"opened","sha":"`+shaA+`"}`)
	l.json("PUT "+proj+"/merge_requests/4/merge", `{"iid":4,"state":"merged"}`)
	check(t, l.adapter(), 0, "Merged PR #4\n", "merge-pr", "4")
	if w := l.writes(); len(w) != 1 || w[0].body != `{"sha": "`+shaA+`", "auto_merge": false}` {
		t.Fatalf("writes = %+v", w)
	}
	check(t, l.adapter(), 1, "", "merge-pr", "4", "--sha", "abc")
}

func TestMergeOutcomes(t *testing.T) {
	for _, tc := range []struct {
		status, guarded, open int
		body                  string
	}{
		{http.StatusMethodNotAllowed, 5, 1, `{"message":"405 Method Not Allowed"}`},
		{http.StatusTooManyRequests, 5, 1, `{}`},
		{http.StatusConflict, 1, 1, `{"message":"SHA does not match HEAD of source branch"}`},
		{http.StatusBadGateway, 1, 1, ``},
		{http.StatusOK, 6, 6, `{"iid":4,"state":"opened"}`},
		{http.StatusOK, 6, 6, `not json`},
	} {
		l := newLab(t)
		gitInit(t, l.dir)
		l.json("GET "+proj+"/merge_requests/4", `{"iid":4,"state":"opened","sha":"`+shaA+`","target_branch":"main","labels":["b","a"]}`)
		l.json("GET "+proj+"/issues/9", `{"iid":9,"state":"opened","labels":[]}`)
		l.on("PUT "+proj+"/merge_requests/4/merge", answer(tc.status, tc.body))
		guard := []string{"TALOS_MERGE_ISSUE=9", "TALOS_MERGE_PR_LABELS=a\nb", "TALOS_MERGE_ISSUE_LABELS="}
		check(t, l.adapter(guard...), tc.guarded, "", "merge-pr", "4", "--sha", shaA)
		check(t, l.adapter(), tc.open, "", "merge-pr", "4", "--sha", shaA)
		if n := len(l.writes()); n != 2 {
			t.Fatalf("HTTP %d: %d writes, want one a call", tc.status, n)
		}
	}
}

func TestMergeGuardRefusesAStaleSnapshot(t *testing.T) {
	mr := func(change string) string {
		return `{"iid":4,"state":"opened","sha":"` + shaA + `","target_branch":"main","labels":["a"]` + change + `}`
	}
	issue := `{"iid":9,"state":"opened","labels":["b"]}`
	guard := []string{"TALOS_MERGE_ISSUE=9", "TALOS_MERGE_PR_LABELS=a", "TALOS_MERGE_ISSUE_LABELS=b"}
	for name, tc := range map[string]struct {
		mr, issue, sha string
		env            []string
	}{
		"moved head":      {mr(""), issue, shaB, guard},
		"draft":           {mr(`,"draft":true`), issue, shaA, guard},
		"armed merge":     {mr(`,"merge_when_pipeline_succeeds":true`), issue, shaA, guard},
		"closed issue":    {mr(""), `{"iid":9,"state":"closed","labels":["b"]}`, shaA, guard},
		"blocked issue":   {mr(""), `{"iid":9,"state":"opened","labels":["pipeline:blocked"]}`, shaA, append(guard[:2:2], "TALOS_MERGE_ISSUE_LABELS=pipeline:blocked")},
		"new label":       {mr(""), `{"iid":9,"state":"opened","labels":["b","c"]}`, shaA, guard},
		"no labels field": {mr(""), `{"iid":9,"state":"opened"}`, shaA, append(guard[:2:2], "TALOS_MERGE_ISSUE_LABELS=")},
		"half a snapshot": {mr(""), issue, shaA, guard[:2]},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t)
			gitInit(t, l.dir)
			l.json("GET "+proj+"/merge_requests/4", tc.mr)
			l.json("GET "+proj+"/issues/9", tc.issue)
			check(t, l.adapter(tc.env...), 5, "", "merge-pr", "4", "--sha", tc.sha)
			if n := len(l.writes()); n != 0 {
				t.Fatalf("%d writes, want none", n)
			}
		})
	}
}

func TestGuardedMergeNeedsTheLock(t *testing.T) {
	l := newLab(t)
	check(t, l.adapter("TALOS_MERGE_ISSUE=9", "TALOS_MERGE_PR_LABELS=", "TALOS_MERGE_ISSUE_LABELS="), 5, "", "merge-pr", "4", "--sha", shaA)
	if n := len(l.sent("")); n != 0 {
		t.Fatalf("%d requests outside a checkout, want none", n)
	}
}

func TestEnqueue(t *testing.T) {
	train := proj + "/merge_trains"
	setup := func(t *testing.T, on, notes string) *lab {
		l := newLab(t)
		l.json("GET "+proj, `{"merge_trains_enabled":`+on+`}`)
		l.json("GET "+proj+"/merge_requests/4", `{"iid":4,"state":"opened","sha":"`+shaA+`","target_branch":"main"}`)
		l.json("GET "+train, `[]`)
		l.json("GET "+proj+"/merge_requests/4/notes", notes)
		l.on("POST "+train+"/merge_requests/4", answer(http.StatusCreated, `[]`))
		return l
	}
	l := setup(t, "true", `[]`)
	check(t, l.adapter(), 0, "Queued PR #4\n", "enqueue-pr", "4")
	if w := l.writes(); len(w) != 1 || w[0].body != `{"sha": "`+shaA+`"}` {
		t.Fatalf("writes = %+v", w)
	}
	check(t, l.adapter(), 1, "", "enqueue-pr", "4", "--sha", shaB)
	check(t, setup(t, "false", `[]`).adapter(), 3, "", "enqueue-pr", "4")
	dropped := `[{"id":1,"system":true,"body":"added 1 commit"},{"id":2,"system":true,"body":"removed this merge request from the merge train because of conflicts"}]`
	check(t, setup(t, "true", dropped).adapter(), 4, "", "enqueue-pr", "4")
}

func TestDraftTitles(t *testing.T) {
	l := newLab(t)
	l.on("GET "+proj+"/merge_requests/4", answer(http.StatusOK, `{"iid":4,"title":"Draft: WIP: thing","draft":true,"web_url":"https://git.example.test/4"}`))
	l.json("PUT "+proj+"/merge_requests/4", `{"iid":4,"title":"thing","draft":false,"web_url":"https://git.example.test/4"}`)
	check(t, l.adapter(), 0, "https://git.example.test/4\n", "ready-pr", "4", "--issue", "9")
	if w := l.writes(); len(w) != 1 || w[0].body != `{"title": "thing"}` {
		t.Fatalf("writes = %+v", w)
	}
	check(t, l.adapter(), 2, "", "ready-pr", "abc")
}

func TestCreatePR(t *testing.T) {
	l := newLab(t)
	l.on("POST "+proj+"/merge_requests", answer(http.StatusCreated, `{"iid":12,"web_url":"https://git.example.test/12"}`))
	if err := os.WriteFile(filepath.Join(l.dir, "body.md"), []byte("Closes #3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := l.adapter().Do(context.Background(), "create-pr", []string{"issue-3", "-", "body.md", "--draft"}, []byte("\n A title \n"))
	if err != nil || string(out) != "https://git.example.test/12\n" {
		t.Fatalf("create-pr = %q, %v", out, err)
	}
	want := `{"source_branch": "issue-3", "target_branch": "main", "title": "Draft: A title", "description": "Closes #3"}`
	if w := l.writes(); len(w) != 1 || w[0].body != want {
		t.Fatalf("writes = %+v", w)
	}
	check(t, l.adapter(), 1, "", "create-pr", "issue-3", "title", "missing.md")
}

func TestDiffs(t *testing.T) {
	l := newLab(t)
	l.json("GET "+proj+"/merge_requests/4/diffs", `[{"old_path":"a.go","new_path":"b.go","diff":"@@ -1 +1,2 @@\n-x\n+y\n+z\n"},{"old_path":"n","new_path":"n","new_file":true,"diff":""}]`)
	check(t, l.adapter(), 0, " b.go | +2 -1\n n | +0 -0\n 2 files changed, 2 insertions(+), 1 deletions(-)\n", "diff-pr", "4", "--stat")
	git := "diff --git a/a.go b/b.go\n--- a/a.go\n+++ b/b.go\n@@ -1 +1,2 @@\n-x\n+y\n+z\ndiff --git a/n b/n\nnew file mode 100644\n"
	check(t, l.adapter(), 0, git, "diff-pr", "4", "--git")
	check(t, l.adapter(), 0, git, "diff-pr", "4")
	check(t, l.adapter(), 0, "b.go\nn\n", "pr-files", "4")
	l = newLab(t)
	l.json("GET "+proj+"/merge_requests/4/diffs", `[{"old_path":"a","new_path":"a","diff":"","too_large":true}]`)
	check(t, l.adapter(), 1, "", "diff-pr", "4", "--git")
}

func TestForbiddenFiles(t *testing.T) {
	l := newLab(t)
	l.json("GET "+proj+"/merge_requests/4/diffs", `[{"new_path":"src/app.go"},{"new_path":"config/.ENV"}]`)
	out, err := l.adapter().Do(context.Background(), "check-pr-files", []string{"4"}, nil)
	if codeOf(t, err) != 1 || !strings.HasSuffix(string(out), "review required before merge:\n  config/.ENV\n") {
		t.Fatalf("check-pr-files = %q, %v", out, err)
	}
	text := ""
	if _, err := l.adapter("TALOS_CFG_MERGE_FORBIDDEN_FILES_ALLOW=*.env").Do(context.Background(), "check-pr-files", []string{"4"}, nil); err != nil {
		text = err.Error()
	}
	if !strings.Contains(text, "would exempt") {
		t.Fatalf("a wide allow entry gave %q", text)
	}
}

// ── Checks ───────────────────────────────────────────────────────────────────

func TestChecks(t *testing.T) {
	l := newLab(t)
	l.json("GET "+proj+"/merge_requests/4", `{"iid":4,"sha":"`+shaA+`","head_pipeline":{"id":70,"sha":"`+shaA+`","status":"success"}}`)
	l.json("GET "+proj+"/pipelines/70/jobs", `[{"id":9,"name":"test","status":"success","duration":65.4,"web_url":"https://git.example.test/j/9"},`+
		`{"id":3,"name":"test","status":"failed"},{"id":5,"name":"deploy","status":"manual"}]`)
	rows := "test\tpass\t1m5s\thttps://git.example.test/j/9\ndeploy\tpending\t0\t\n"
	check(t, l.adapter(), 8, rows, "pr-checks", "4")
	check(t, l.adapter("TALOS_CFG_MERGE_REQUIRED_CHECKS=test"), 0, "", "pr-checks-required", "4", "--wait", "0090")
	check(t, l.adapter("TALOS_CFG_MERGE_REQUIRED_CHECKS=test\ndeploy"), 2, "", "pr-checks-required", "4")
	text := check(t, l.adapter("TALOS_CFG_MERGE_REQUIRED_CHECKS=test\nlint"), 2, "", "pr-checks-required", "4")
	if !strings.HasSuffix(text, "pr-checks-required: missing: head="+shaA+" lint") {
		t.Fatalf("error = %q", text)
	}
	check(t, l.adapter(), 0, "", "pr-checks-required", "4")
	check(t, l.adapter(), 2, "", "pr-checks-required", "4", "--wait", "3601")
	check(t, l.adapter(), 1, "", "pr-checks-required", "5")
}

func TestStalePipelineIsPending(t *testing.T) {
	l := newLab(t)
	l.json("GET "+proj+"/merge_requests/4", `{"iid":4,"sha":"`+shaA+`","head_pipeline":{"id":70,"sha":"`+shaB+`","status":"success"}}`)
	l.json("GET "+proj+"/merge_requests/5", `{"iid":5,"sha":"`+shaA+`"}`)
	for _, n := range []string{"4", "5"} {
		text := check(t, l.adapter("TALOS_CFG_MERGE_REQUIRED_CHECKS=test"), 2, "", "pr-checks-required", n)
		if strings.Contains(text, "missing: head=") {
			t.Errorf("MR %s: absence is claimed without proof: %q", n, text)
		}
		check(t, l.adapter(), 8, "", "pr-checks", n)
	}
}

func TestRefChecks(t *testing.T) {
	l := newLab(t)
	l.json("GET "+proj+"/repository/commits/release%2F1.0", `{"id":"`+shaA+`"}`)
	l.json("GET "+proj+"/pipelines", `[{"id":70}]`)
	l.json("GET "+proj+"/pipelines/70/jobs", `[{"id":1,"name":"test","status":"failed"},{"id":2,"name":"other","status":"success"}]`)
	required := "TALOS_CFG_MERGE_REQUIRED_CHECKS=test"
	check(t, l.adapter(required), 1, "test\tfail\t0\t\n", "ref-checks-required", "release/1.0")
	check(t, l.adapter(required), 3, "", "ref-checks-required", "gone")
	check(t, l.adapter(required), 3, "", "ref-checks-required", "a..b")
	check(t, l.adapter(), 3, "", "ref-checks-required", "release/1.0")
}

// ── Issues, notes and markers ────────────────────────────────────────────────

func TestClosingReferences(t *testing.T) {
	ref := issueRef{number: "42", repo: "group/sub/app", host: "git.example.test"}
	for text, want := range map[string]bool{
		"Closes #42":                true,
		"closing: #42":              true,
		"Implements #7, #42":        true,
		"Fixes #7 and #42":          true,
		"Closes Group/Sub/App#42":   true,
		"Closes GH-42":              true,
		"Closes other/app#42":       false,
		"Closes #421":               false,
		"See #42":                   false,
		"Closes #7. Depends on #42": false,
		"Resolves issue #42":        true,
		"Part of #42":               false,
		"Closes https://git.example.test/group/sub/app/-/issues/42":       true,
		"Closes https://git.example.test:8443/group/sub/app/issues/42":    true,
		"Closes https://elsewhere.example.test/group/sub/app/-/issues/42": false,
	} {
		if got := ref.closes(text, false); got != want {
			t.Errorf("closes(%q) = %v, want %v", text, got, want)
		}
	}
	if !ref.isPart("Part of #42") || ref.isPart("counterpart of #42") {
		t.Error("isPart is wrong")
	}
	if got := closedIssue("feature", "Fix: Fixes #0042 and more", "group/sub/app"); got != "0042" {
		t.Errorf("closedIssue = %q", got)
	}
}

func TestClosingKeywordGate(t *testing.T) {
	l := newLab(t)
	l.json("GET "+proj+"/merge_requests/4", `{"iid":4,"description":"Closes #42"}`)
	l.on("GET "+proj+"/merge_requests",
		answer(http.StatusOK, `[{"iid":4,"source_branch":"issue-42"},{"iid":5,"source_branch":"x","description":"Part of #42"},{"iid":6,"source_branch":"y","description":"see #42"}]`),
		answer(http.StatusInternalServerError, `{}`))
	text := check(t, l.adapter(), 1, "", "check-closing-keyword", "4", "42")
	if !strings.Contains(text, "same issue: #5 ") {
		t.Fatalf("error = %q", text)
	}
	check(t, l.adapter(), 0, "talos:closing-keyword-unverified pr=4 issue=42 reason=sibling-fetch-failed\n", "check-closing-keyword", "4", "42")
	check(t, l.adapter(), 0, "talos:closing-keyword-unverified pr=8 issue=42 reason=pr-fetch-failed\n", "check-closing-keyword", "8", "42")
	check(t, l.adapter(), 0, "closes\n", "pr-closes-issue", "4", "42")
	check(t, l.adapter(), 0, "part-of\n", "pr-closes-issue", "4", "7")
	check(t, l.adapter(), 2, "", "pr-closes-issue", "8", "42")
}

func note(id int, login, body string) string {
	text, _ := json.Marshal(body)
	number, _ := json.Marshal(id)
	return `{"id":` + string(number) + `,"body":` + string(text) + `,"author":{"username":"` + login + `"},"created_at":"2026-01-02T03:04:05Z"}`
}

func TestReadComments(t *testing.T) {
	l := newLab(t)
	l.json("GET "+proj+"/issues/3/notes", `[`+note(1, "ann", "hi")+`,{"id":2,"system":true,"body":"changed"}]`)
	check(t, l.adapter(), 0, `{"comments": [{"id": 1, "body": "hi", "author": {"login": "ann"}, "createdAt": "2026-01-02T03:04:05Z", "updatedAt": ""}]}`+"\n",
		"read-comments", "3", "--work-item")
	check(t, l.adapter(), 1, "", "read-comments", "3")
}

func TestAttempts(t *testing.T) {
	marker := func(login, stage, counts string) string {
		return note(1, login, "text\n<!-- talos:attempt stage="+stage+" "+counts+" -->")
	}
	setup := func(t *testing.T, notes ...string) *lab {
		l := newLab(t)
		l.json("GET user", `{"username":"talos-bot"}`)
		l.json("GET "+proj+"/issues/3", `{"iid":3,"web_url":"https://git.example.test/3"}`)
		l.json("GET "+proj+"/issues/3/notes", `[`+strings.Join(notes, ",")+`]`)
		l.json("GET "+proj+"/merge_requests/4", `{"iid":4,"sha":"`+shaA+`"}`)
		l.on("POST "+proj+"/issues/3/notes", answer(http.StatusCreated, `{"id":8}`))
		return l
	}
	l := setup(t, marker("talos-bot", "qa", "count=1 total=4"), marker("stranger", "qa", "count=3 total=9"))
	check(t, l.adapter(), 0, "stage=qa count=1 total=4\n", "read-attempt", "3")
	check(t, l.adapter(), 0, "talos:marker-authors-rejected authors=stranger\nstage=qa count=2 total=5\n", "record-attempt", "3", "qa", "--pr", "4")
	w := l.writes()
	if len(w) != 1 || !strings.HasSuffix(w[0].body, `\n<!-- talos:attempt stage=qa count=2 total=5 key=qa-`+shaA+` -->"}`) {
		t.Fatalf("writes = %+v", w)
	}
	l = setup(t, marker("talos-bot", "qa", "count=3 total=4 key=qa-"+shaA))
	check(t, l.adapter(), 1, "", "record-attempt", "3", "qa")
	check(t, l.adapter(), 0, "stage=qa count=3 total=4\n", "record-attempt", "3", "qa", "--pr", "4")
	check(t, l.adapter(), 1, "", "check-attempt", "3")
	check(t, l.adapter(), 2, "", "record-attempt", "3", "chef")
	if n := len(l.writes()); n != 0 {
		t.Fatalf("%d writes, want none", n)
	}
	check(t, setup(t, marker("talos-bot", "qa", "count=x total=4")).adapter(), 1, "", "read-attempt", "3")
}

func TestNeedsOwner(t *testing.T) {
	question := note(5, "talos-bot", "Which one?\n\n"+needsOwnerMarker)
	setup := func(t *testing.T, notes ...string) *lab {
		l := newLab(t)
		l.json("GET user", `{"username":"talos-bot"}`)
		l.json("GET "+proj+"/merge_requests", `[{"iid":4,"labels":["`+needsOwnerLabel+`"]}]`)
		l.json("GET "+proj+"/merge_requests/4", `{"iid":4,"web_url":"https://git.example.test/4"}`)
		l.json("GET "+proj+"/merge_requests/4/notes", `[`+strings.Join(notes, ",")+`]`)
		l.on("POST "+proj+"/merge_requests/4/notes", answer(http.StatusCreated, `{"id":8}`))
		l.json("PUT "+proj+"/merge_requests/4", `{"iid":4,"web_url":"https://git.example.test/4"}`)
		return l
	}
	l := setup(t, question)
	check(t, l.adapter(), 0, "https://git.example.test/4\nmarked n=4 comment=existing\n", "mark-needs-owner", "4", "Which one?")
	check(t, l.adapter(), 0, "https://git.example.test/4#note_8\nhttps://git.example.test/4\nmarked n=4 comment=posted\n", "mark-needs-owner", "4", "And this?")
	check(t, l.adapter(), 0, "needs-owner n=4 kind=pr answered=no question=Which one?\n", "list-needs-owner")
	check(t, setup(t, question, note(6, "stranger", "the first")).adapter(), 0,
		"needs-owner n=4 kind=pr answered=no question=Which one?\n", "list-needs-owner", "--clear-answered")
	l = setup(t, question, note(6, "owner", "the first"))
	check(t, l.adapter("TALOS_CFG_MARKERS_TRUSTED_AUTHORS=owner"), 0,
		"needs-owner n=4 kind=pr answered=yes question=Which one?\ncleared n=4\n", "list-needs-owner", "--clear-answered")
	if w := l.writes(); len(w) != 1 || w[0].body != `{"remove_labels": "`+needsOwnerLabel+`"}` {
		t.Fatalf("writes = %+v", w)
	}
}

func TestUpsertComment(t *testing.T) {
	l := newLab(t)
	l.json("GET user", `{"username":"talos-bot"}`)
	line := "<!-- talos:spend -->"
	l.json("GET "+proj+"/merge_requests/4/notes", `[`+note(5, "Talos-Bot", "old\n\n"+line)+`,`+note(6, "stranger", "mine\n\n"+line)+`]`)
	l.json("GET "+proj+"/merge_requests/5/notes", `[]`)
	l.json("PUT "+proj+"/merge_requests/4/notes/5", `{"id":5}`)
	l.on("POST "+proj+"/merge_requests/5/notes", answer(http.StatusCreated, `{"id":9}`))
	run := func(n, body, want string) {
		t.Helper()
		out, err := l.adapter().Do(context.Background(), "upsert-pr-comment", []string{n, "--marker", "spend", "--body-file", "-"}, []byte(body))
		if err != nil || string(out) != "upserted pr="+n+" comment="+want+"\n" {
			t.Fatalf("upsert %s = %q, %v", n, out, err)
		}
	}
	run("4", "old", "unchanged")
	run("4", "new", "updated")
	run("5", "new", "created")
	if n := len(l.writes()); n != 2 {
		t.Fatalf("%d writes, want 2", n)
	}
	check(t, l.adapter(), 2, "", "upsert-pr-comment", "4", "--marker", "nonsense", "--body-file", "-")
	// talos:rereview is append-only (#1714): no upsert may replace one.
	check(t, l.adapter(), 2, "", "upsert-pr-comment", "4", "--marker", "rereview", "--body-file", "-")
}

func TestAttachFiles(t *testing.T) {
	l := newLab(t)
	l.json("GET user", `{"username":"talos-bot"}`)
	l.json("GET "+proj, `{"web_url":"https://git.example.test/group/sub/app","default_branch":"main"}`)
	l.json("GET "+proj+"/merge_requests/4", `{"iid":4,"sha":"`+shaA+`"}`)
	l.json("GET "+proj+"/merge_requests/4/notes", `[]`)
	l.on("POST "+proj+"/repository/commits", answer(http.StatusCreated, `{}`))
	l.on("POST "+proj+"/merge_requests/4/notes", answer(http.StatusCreated, `{"id":9}`))
	if err := os.WriteFile(filepath.Join(l.dir, "shot.png"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	check(t, l.adapter(), 0, "upserted pr=4 comment=created\n", "attach-files", "4", "shot.png")
	w := l.writes()
	if len(w) != 2 {
		t.Fatalf("writes = %+v", w)
	}
	if want := `{"branch": "talos-evidence", "commit_message": "QA evidence for PR #4 at aaaaaaaa", "actions": [{"action": "create", ` +
		`"file_path": "pr-4/aaaaaaaa/shot.png", "encoding": "base64", "content": "eA=="}], "start_branch": "main"}`; w[0].body != want {
		t.Fatalf("commit = %s", w[0].body)
	}
	if !strings.Contains(w[1].body, "![shot.png](https://git.example.test/group/sub/app/-/raw/talos-evidence/pr-4/aaaaaaaa/shot.png)") {
		t.Fatalf("comment = %s", w[1].body)
	}
	check(t, l.adapter("TALOS_EVIDENCE_HEAD="+shaB), 1, "", "attach-files", "4", "shot.png")
	check(t, l.adapter(), 1, "", "attach-files", "4", "gone.png")
	if n := len(l.writes()); n != 2 {
		t.Fatalf("%d writes after the refusals, want 2", n)
	}
}

func TestAssignment(t *testing.T) {
	l := newLab(t)
	l.json("GET user", `{"username":"talos-bot"}`)
	l.json("GET users", `[{"id":77,"username":"talos-bot"}]`)
	l.on("GET "+proj+"/issues/3",
		answer(http.StatusOK, `{"iid":3,"assignees":[]}`),
		answer(http.StatusOK, `{"iid":3,"assignees":[]}`),
		answer(http.StatusOK, `{"iid":3,"assignees":[{"id":77,"username":"talos-bot"}]}`))
	l.json("PUT "+proj+"/issues/3", `{"iid":3}`)
	a := l.adapter("TALOS_CFG_ISSUES_ASSIGNEE=self")
	check(t, a, 0, "assign-issue: #3 assigned to talos-bot\n", "assign-issue", "3")
	if w := l.writes(); len(w) != 1 || w[0].body != `{"assignee_ids": [77]}` {
		t.Fatalf("writes = %+v", w)
	}
	check(t, a, 0, "", "assign-issue", "3")
	if notices := a.TakeNotices(); len(notices) != 1 || !strings.Contains(notices[0], "preserving") {
		t.Fatalf("notices = %q", notices)
	}
	check(t, l.adapter(), 0, "talos-bot\n", "issue-assignees", "3")
}

func TestCloseIssue(t *testing.T) {
	l := newLab(t)
	l.json("GET "+proj+"/issues/3", `{"iid":3,"web_url":"https://git.example.test/3"}`)
	l.on("POST "+proj+"/issues/3/notes", answer(http.StatusForbidden, `{"message":"403 Forbidden"}`))
	l.json("PUT "+proj+"/issues/3", `{"iid":3,"web_url":"https://git.example.test/3"}`)
	text := check(t, l.adapter(), 1, "", "close-issue", "3", "all done")
	if !strings.Contains(text, "issue left open") || len(l.writes()) != 1 {
		t.Fatalf("error = %q, writes = %+v", text, l.writes())
	}
	check(t, l.adapter(), 0, "https://git.example.test/3\n", "close-issue", "3", "--no-comment")
}

func TestDesignGuard(t *testing.T) {
	l := newLab(t)
	owner := "TALOS_CFG_DESIGN_APPROVAL=owner"
	check(t, l.adapter(owner), 1, "", "label-issue", "3", "--add", "design:approved")
	check(t, l.adapter(owner), 1, "", "comment-issue", "3", "fine\n/label ~\"design:approved\"")
	if n := len(l.sent("")); n != 0 {
		t.Fatalf("%d requests, want none", n)
	}
}

func TestDesignCommentKeepsItsState(t *testing.T) {
	marker := "<!-- talos:design -->"
	first := designCall{mode: "plain", widths: map[string]int{"a.png": 390}}
	body := "### Design for #3\n\n![a.png](https://git.example.test/a.png)\n\n" + marker
	one, same, err := first.update(nil, body, marker)
	if err != nil || same {
		t.Fatalf("first update: %v, %v", same, err)
	}
	merged := designCall{mode: "merged", line: "Built in PR !4 (aaaaaaaa)"}
	two, same, err := merged.update(&one, "### Design for #3\n\n"+marker, marker)
	if err != nil || same || !strings.Contains(two, "![a.png]") || !strings.Contains(two, merged.line) {
		t.Fatalf("merged update = %q, %v, %v", two, same, err)
	}
	if _, same, err = merged.update(&two, "### Design for #3\n\n"+marker, marker); err != nil || !same {
		t.Fatalf("a repeated update is not the same: %v, %v", same, err)
	}
}

func TestPythonJSON(t *testing.T) {
	in := `{"b":1.0,"a":[true,null,"\u00e9<\ud83d\ude00"],"n":12345678901234567890}`
	v, err := parseJSON([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := dumps(v), `{"b": 1.0, "a": [true, null, "\u00e9<\ud83d\ude00"], "n": 12345678901234567890}`; got != want {
		t.Fatalf("dumps = %s, want %s", got, want)
	}
	if _, err := parseJSON([]byte(`[1][2]`)); err == nil {
		t.Fatal("two values were read as one")
	}
}

// #1714: a fresh round on a head that already had one is counted; a replay is not.
func TestAttemptFreshRoundOnSameHeadIsCounted(t *testing.T) {
	key := "developer-" + shaA
	setup := func(t *testing.T, marker string) *lab {
		l := newLab(t)
		l.json("GET user", `{"username":"talos-bot"}`)
		l.json("GET "+proj+"/issues/3", `{"iid":3,"web_url":"https://git.example.test/3"}`)
		l.json("GET "+proj+"/issues/3/notes", `[`+note(1, "talos-bot", "x\n<!-- talos:attempt "+marker+" -->")+`]`)
		l.json("GET "+proj+"/merge_requests/4", `{"iid":4,"sha":"`+shaA+`"}`)
		l.on("POST "+proj+"/issues/3/notes", answer(http.StatusCreated, `{"id":8}`))
		return l
	}
	l := setup(t, "stage=developer count=1 total=1 key="+key)
	check(t, l.adapter(), 0, "stage=developer count=1 total=1\n", "record-attempt", "3", "developer", "--pr", "4")
	if n := len(l.writes()); n != 0 {
		t.Fatalf("the replay of a kept round was recorded: %d writes", n)
	}
	check(t, l.adapter(), 0, "stage=developer count=2 total=2\n", "record-attempt", "3", "developer", "--pr", "4", "--fresh")
	if w := l.writes(); len(w) != 1 || !strings.Contains(w[0].body, "key="+key+".2 ") {
		t.Fatalf("a new run on the same head was not counted: %+v", w)
	}
	l = setup(t, "stage=developer count=2 total=2 key="+key+".2")
	check(t, l.adapter(), 0, "stage=developer count=2 total=2\n", "record-attempt", "3", "developer", "--pr", "4")
	check(t, l.adapter(), 1, "", "record-attempt", "3", "developer", "--fresh")
	if n := len(l.writes()); n != 0 {
		t.Fatalf("%d writes, want none", n)
	}
}

package azvcs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	fakeToken = "fake-token-for-tests"
	headA     = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	headB     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	projectID = "11111111-2222-3333-4444-555555555555"
	repoID    = "66666666-7777-8888-9999-000000000000"
	account   = `{"authenticatedUser":{"id":"me","properties":{"Account":{"$value":"bot@example.com"}}}}`
)

// reply is one canned answer; err stands for a connection that broke.
type reply struct {
	status   int
	body     string
	media    string
	location string
	err      error
}

// seen is one request that the adapter made.
type seen struct{ method, url, auth, media, body string }

// service answers every request in memory: no test opens a connection.
type service struct {
	calls  []seen
	answer func(seen) reply
}

func (s *service) RoundTrip(req *http.Request) (*http.Response, error) {
	call := seen{method: req.Method, url: req.URL.String(), auth: req.Header.Get("Authorization"), media: req.Header.Get("Content-Type")}
	if req.Body != nil {
		data, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		call.body = string(data)
	}
	s.calls = append(s.calls, call)
	out := s.answer(call)
	if out.err != nil {
		return nil, out.err
	}
	if out.status == 0 {
		out.status = http.StatusOK
	}
	header := http.Header{"Content-Type": {"application/json"}}
	if out.media != "" {
		header.Set("Content-Type", out.media)
	}
	if out.location != "" {
		header.Set("Location", out.location)
	}
	return &http.Response{StatusCode: out.status, Header: header, Body: io.NopCloser(strings.NewReader(out.body)), Request: req}, nil
}

// count returns how many requests of a method hit a URL that holds part.
func (s *service) count(method, part string) int {
	n := 0
	for _, call := range s.calls {
		if call.method == method && strings.Contains(call.url, part) {
			n++
		}
	}
	return n
}

// last returns the newest request of a method.
func (s *service) last(t *testing.T, method string) seen {
	t.Helper()
	for _, call := range slices.Backward(s.calls) {
		if call.method == method {
			return call
		}
	}
	t.Fatalf("no %s request was made", method)
	return seen{}
}

func adapter(t *testing.T, change func(*Options), answer func(seen) reply) (*Adapter, *service) {
	t.Helper()
	fake := &service{answer: answer}
	opts := Options{Dir: t.TempDir(), Repo: "shop", Base: "main", Org: "https://dev.azure.com/acme", Project: "Web Shop",
		Token: fakeToken, Env: []string{"TALOS_RETRY_SLEEP_SCALE=0"}, Client: &http.Client{Transport: fake}}
	if change != nil {
		change(&opts)
	}
	a, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return a, fake
}

func setEnv(entries ...string) func(*Options) {
	return func(o *Options) { o.Env = append(o.Env, entries...) }
}

func run(t *testing.T, a *Adapter, verb string, args ...string) (string, int, string) {
	t.Helper()
	out, err := a.Do(context.Background(), verb, args, nil)
	if err == nil {
		return string(out), 0, ""
	}
	var status interface{ ExitCode() int }
	if !errors.As(err, &status) || status.ExitCode() == 0 {
		t.Fatalf("%s: error %v has no exit status", verb, err)
	}
	return string(out), status.ExitCode(), err.Error()
}

func ambiguous(t *testing.T, a *Adapter, verb string, args ...string) bool {
	t.Helper()
	_, err := a.Do(context.Background(), verb, args, nil)
	var held interface{ Ambiguous() bool }
	return errors.As(err, &held) && held.Ambiguous()
}

func prJSON(id int, status, head string) string {
	return fmt.Sprintf(`{"pullRequestId":%d,"status":%q,"title":"Add cart","description":"text","isDraft":false,"mergeStatus":"succeeded",
"sourceRefName":"refs/heads/fix/issue-7-cart","targetRefName":"refs/heads/main","lastMergeSourceCommit":{"commitId":%q},
"repository":{"id":%q,"name":"shop","project":{"id":%q,"name":"Web Shop"}}}`, id, status, head, repoID, projectID)
}

func fixed(body string) func(seen) reply { return func(seen) reply { return reply{body: body} } }

func TestNewRefusesUnsafeOrganizations(t *testing.T) {
	for _, org := range []string{"http://dev.azure.com/acme", "https://user@dev.azure.com/acme", "https://dev.azure.com/acme?x=1", "../acme"} {
		if _, err := New(Options{Org: org, Env: []string{}}); err == nil {
			t.Errorf("New accepted %q", org)
		}
	}
	if _, err := New(Options{Org: "http://127.0.0.1:8080/acme", Env: []string{}}); err != nil {
		t.Errorf("a loopback organization was refused: %v", err)
	}
}

func TestConfiguredRepositoryNameIsLiteral(t *testing.T) {
	a, fake := adapter(t, func(o *Options) { o.Repo = "Web Shop/My%20Repo" }, fixed(`{"value":[]}`))
	if out, code, message := run(t, a, "list-prs"); code != 0 || out != "[]\n" {
		t.Fatalf("list-prs = %q, %d, %s", out, code, message)
	}
	if want := "/Web%20Shop/_apis/git/repositories/My%2520Repo/pullrequests?"; !strings.Contains(fake.calls[0].url, want) {
		t.Errorf("url %s does not hold %s", fake.calls[0].url, want)
	}
}

func TestOriginRepositoryNameIsDecodedOnce(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	for origin, want := range map[string]string{"https://dev.azure.com/acme/Web%20Shop/_git/My%20Repo": "/repositories/My%20Repo/",
		"git@ssh.dev.azure.com:v3/acme/Web%20Shop/A%2520B": "/repositories/A%2520B/"} {
		work := filepath.Join(dir, fmt.Sprint(len(origin)))
		for _, args := range [][]string{{"init", "-q", work}, {"-C", work, "remote", "add", "origin", origin}} {
			if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
		}
		a, fake := adapter(t, func(o *Options) { o.Repo, o.Dir = "", work }, fixed(`{"value":[]}`))
		if _, code, message := run(t, a, "list-prs"); code != 0 {
			t.Fatalf("list-prs: %d %s", code, message)
		}
		if !strings.Contains(fake.calls[0].url, want) {
			t.Errorf("url %s does not hold %s", fake.calls[0].url, want)
		}
	}
}

func TestFindPRNeedsTheSameRepositoryAndProject(t *testing.T) {
	links := `{"id":7,"fields":{},"relations":[
{"rel":"ArtifactLink","url":"vstfs:///Git/PullRequestId/p%2Fr%2F11"},{"rel":"ArtifactLink","url":"vstfs:///Git/PullRequestId/p%2Fr%2F12"}]}`
	foreign := strings.Replace(prJSON(11, "active", headA), `"name":"Web Shop"`, `"name":"Other"`, 1)
	a, _ := adapter(t, nil, func(r seen) reply {
		switch {
		case strings.Contains(r.url, "/workItems/7"):
			return reply{body: links}
		case strings.Contains(r.url, "/pullrequests/11"):
			return reply{body: foreign}
		}
		return reply{body: prJSON(12, "active", headA)}
	})
	out, code, _ := run(t, a, "find-pr", "7")
	if want := `{"number": 12, "state": "OPEN", "title": "Add cart", "headRefName": "fix/issue-7-cart"}` + "\n"; code != 0 || out != want {
		t.Errorf("find-pr = %q, %d", out, code)
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	a, fake := adapter(t, nil, func(seen) reply { return reply{status: 302, location: "https://elsewhere.example/login"} })
	_, code, message := run(t, a, "pr-head", "5")
	if code != 1 || len(fake.calls) != 1 || !strings.Contains(message, "HTTP 302") {
		t.Errorf("pr-head = %d after %d calls: %s", code, len(fake.calls), message)
	}
}

func TestSignInPageIsAFailure(t *testing.T) {
	for _, page := range []reply{{status: 203, body: `{}`}, {status: 200, body: "<html>Sign in</html>", media: "text/html"}} {
		a, _ := adapter(t, nil, func(seen) reply { return page })
		if out, code, _ := run(t, a, "read-comments", "5"); code != 1 || out != "" {
			t.Errorf("read-comments = %q, %d for a sign-in page", out, code)
		}
	}
}

func TestErrorsHoldNoToken(t *testing.T) {
	a, fake := adapter(t, nil, func(r seen) reply {
		return reply{status: 401, body: `{"message":"bad token ` + fakeToken + ` in ` + r.auth + `"}`}
	})
	_, _, message := run(t, a, "pr-state", "5")
	if strings.Contains(message, fakeToken) || strings.Contains(message, basicCredentials(fakeToken)) {
		t.Errorf("the token is in the error: %s", message)
	}
	if want := "Basic " + basicCredentials(fakeToken); fake.calls[0].auth != want {
		t.Errorf("authorization = %q", fake.calls[0].auth)
	}
}

func TestOnlyARateLimitIsRepeated(t *testing.T) {
	tries := 0
	a, fake := adapter(t, nil, func(seen) reply {
		if tries++; tries < 3 {
			return reply{status: 429, body: `{"message":"slow down"}`}
		}
		return reply{body: `{}`}
	})
	if _, code, message := run(t, a, "comment-pr", "5", "hello"); code != 0 || len(fake.calls) != 3 {
		t.Errorf("comment-pr = %d after %d calls: %s", code, len(fake.calls), message)
	}
	for _, broken := range []reply{{status: 503, body: `{"message":"rate limited"}`}, {err: errors.New("connection reset")}, {status: 200, body: `{"id":`}} {
		a, fake = adapter(t, nil, func(seen) reply { return broken })
		if !ambiguous(t, a, "comment-pr", "5", "hello") || len(fake.calls) != 1 {
			t.Errorf("a write without an answer was not held: %d calls for %+v", len(fake.calls), broken)
		}
	}
}

func TestTextThatStartsWithAtIsText(t *testing.T) {
	a, fake := adapter(t, nil, fixed(`{}`))
	if _, code, message := run(t, a, "comment-pr", "5", "@team see notes"); code != 0 {
		t.Fatalf("comment-pr: %d %s", code, message)
	}
	if body := fake.last(t, http.MethodPost).body; !strings.Contains(body, `"content":"@team see notes"`) {
		t.Errorf("body = %s", body)
	}
	for _, args := range [][]string{{"@secrets.txt", "body.md"}, {"x=@secrets.txt", "body.md"}} {
		if _, code, message := run(t, a, "create-issue", args...); code != 2 || !strings.Contains(message, "refusing title") {
			t.Errorf("create-issue %v = %d %s", args, code, message)
		}
	}
}

func TestWorkItemCommentsFollowTheContinuationToken(t *testing.T) {
	a, fake := adapter(t, nil, func(r seen) reply {
		if strings.Contains(r.url, "continuationToken=next%2Fpage") {
			return reply{body: `{"comments":[{"id":1,"text":"<p>first <b>one</b></p>","createdBy":{"uniqueName":"a@example.com"},"createdDate":"2026-01-01T00:00:00Z"}]}`}
		}
		return reply{body: `{"continuationToken":"next/page","comments":[{"id":2,"text":"<p>second</p>","createdDate":"2026-01-01T00:00:00.5Z"},{"id":3,"isDeleted":true}]}`}
	})
	out, code, message := run(t, a, "read-comments", "7", "--work-item")
	want := `{"comments": [{"author": {"login": "a@example.com"}, "body": "first **one**", "createdAt": "2026-01-01T00:00:00Z"}, ` +
		`{"author": {"login": ""}, "body": "second", "createdAt": "2026-01-01T00:00:00.5Z"}]}` + "\n"
	if code != 0 || out != want || len(fake.calls) != 2 {
		t.Errorf("read-comments = %q, %d after %d calls: %s", out, code, len(fake.calls), message)
	}
	a, _ = adapter(t, nil, fixed(`{"continuationToken":"same","comments":[]}`))
	if out, code, _ := run(t, a, "read-comments", "7", "--work-item"); code != 1 || out != "" {
		t.Errorf("an endless list = %q, %d", out, code)
	}
}

func TestListIssuesNormalisesWorkItems(t *testing.T) {
	a, _ := adapter(t, nil, func(r seen) reply {
		if r.method == http.MethodPost {
			return reply{body: `{"asOf":"2026-01-01T00:00:00Z","workItems":[{"id":9},{"id":7}]}`}
		}
		return reply{body: `{"value":[{"id":7,"fields":{"System.Title":"Seven","System.State":"New","System.Tags":"epic:x; pipeline:ready","System.Description":"<div>Batched into: #9</div>","System.CreatedBy":{"uniqueName":"a@example.com"}}},{"id":9,"fields":{"System.Title":"Nine"}}]}`}
	})
	out, code, message := run(t, a, "list-issues")
	if code != 0 {
		t.Fatalf("list-issues: %d %s", code, message)
	}
	var rows []struct {
		Number int
		Title  string
		Body   string
		Labels []struct{ Name string }
		Author struct{ Login string }
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Number != 9 || rows[1].Labels[1].Name != "pipeline:ready" || rows[1].Author.Login != "a@example.com" ||
		strings.TrimSpace(rows[1].Body) != "Batched into: #9" {
		t.Errorf("list-issues = %s", out)
	}
	if out, code, _ = run(t, a, "batch-members", "9"); code != 0 || out != "7\n" {
		t.Errorf("batch-members = %q, %d", out, code)
	}
}

func TestLabelIssueReplacesTheTagField(t *testing.T) {
	a, fake := adapter(t, nil, fixed(`{"id":7,"fields":{"System.Tags":"b; pipeline:ready"}}`))
	if _, code, message := run(t, a, "label-issue", "7", "--add", "a", "--remove", "pipeline:ready"); code != 0 {
		t.Fatalf("label-issue: %d %s", code, message)
	}
	call := fake.last(t, http.MethodPatch)
	if call.body != `[{"op":"replace","path":"/fields/System.Tags","value":"a; b"}]` || call.media != "application/json-patch+json" {
		t.Errorf("patch = %s (%s)", call.body, call.media)
	}
	if _, code, message := run(t, a, "label-issue", "7", "--add"); code != 2 || !strings.Contains(message, "--add needs a value") {
		t.Errorf("label-issue --add = %d %s", code, message)
	}
}

func TestCloseIssueUsesTheBoardState(t *testing.T) {
	a, fake := adapter(t, nil, func(r seen) reply {
		switch {
		case strings.Contains(r.url, "/_apis/projects/"):
			return reply{body: `{"defaultTeam":{"id":"team"}}`}
		case strings.Contains(r.url, "/backlogs"):
			return reply{body: `{"value":[{"type":"requirement","name":"Backlog items"}]}`}
		case strings.Contains(r.url, "/columns"):
			return reply{body: `{"value":[{"name":"Closed","stateMappings":{"Product Backlog Item":"Finished"}}]}`}
		}
		return reply{body: `{"id":7,"fields":{"System.Tags":"keep"}}`}
	})
	if _, code, message := run(t, a, "close-issue", "7", "--no-comment"); code != 0 {
		t.Fatalf("close-issue: %d %s", code, message)
	}
	if body := fake.last(t, http.MethodPatch).body; !strings.Contains(body, `"value":"Finished"`) || fake.count(http.MethodPatch, "") != 1 {
		t.Errorf("patch = %s", body)
	}
}

func TestDraftGate(t *testing.T) {
	a, _ := adapter(t, nil, fixed(prJSON(5, "active", headA)))
	if out, code, _ := run(t, a, "pr-is-draft", "5"); out != "ready\n" || code != 1 {
		t.Errorf("pr-is-draft = %q, %d", out, code)
	}
	if out, code, _ := run(t, a, "pr-is-draft", "5", "--dry-run"); out != "" || code != 2 {
		t.Errorf("pr-is-draft --dry-run = %q, %d", out, code)
	}
	a, _ = adapter(t, nil, fixed(`{"pullRequestId":5}`))
	if out, code, _ := run(t, a, "pr-is-draft", "5"); out != "" || code != 2 {
		t.Errorf("pr-is-draft without isDraft = %q, %d", out, code)
	}
}

func TestMergeIsTiedToTheSourceCommit(t *testing.T) {
	for _, c := range []struct {
		name    string
		answer  reply
		guarded bool
		code    int
	}{
		{"completed", reply{body: prJSON(5, "completed", headA)}, true, 0},
		{"still active", reply{body: prJSON(5, "active", headA)}, true, 6},
		{"another PR", reply{body: prJSON(6, "completed", headA)}, true, 6},
		{"sign-in page", reply{status: 203, body: "<html></html>"}, true, 6},
		{"stale head", reply{status: 409, body: `{"typeKey":"GitPullRequestStaleException"}`}, true, 5},
		{"other conflict", reply{status: 409, body: `{"typeKey":"Other"}`}, true, 1},
		{"refused", reply{status: 403, body: `{"message":"no"}`}, true, 5},
		{"rate limit", reply{status: 429, body: `{"message":"slow down"}`}, true, 5},
		{"server error", reply{status: 500, body: `{}`}, true, 1},
		{"broken", reply{err: errors.New("connection reset")}, true, 1},
		{"unguarded refusal", reply{status: 409, body: `{}`}, false, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			change := setEnv()
			if c.guarded {
				change = setEnv("TALOS_MERGE_ISSUE=7", "TALOS_MERGE_PR_LABELS=qa:pass", "TALOS_MERGE_ISSUE_LABELS=a\nb")
			}
			a, fake := adapter(t, change, func(r seen) reply {
				switch {
				case r.method == http.MethodPatch:
					return c.answer
				case strings.Contains(r.url, "/labels?"):
					return reply{body: `{"value":[{"id":"1","name":"qa:pass"}]}`}
				case strings.Contains(r.url, "/workItems/7"):
					return reply{body: `{"id":7,"fields":{"System.State":"Active","System.Tags":"b; a"}}`}
				}
				return reply{body: prJSON(5, "active", headA)}
			})
			out, code, message := run(t, a, "merge-pr", "5", "--sha", headA)
			if code != c.code || (out == "Merged PR #5\n") != (code == 0) {
				t.Errorf("merge-pr = %q, %d: %s", out, code, message)
			}
			if n := fake.count(http.MethodPatch, ""); n != 1 {
				t.Errorf("%d merge requests", n)
			}
			if body := fake.last(t, http.MethodPatch).body; !strings.Contains(body, `"lastMergeSourceCommit":{"commitId":"`+headA+`"}`) {
				t.Errorf("body = %s", body)
			}
		})
	}
}

func TestStaleLandingSnapshotSendsNoMerge(t *testing.T) {
	guard := []string{"TALOS_MERGE_ISSUE=7", "TALOS_MERGE_PR_LABELS=", "TALOS_MERGE_ISSUE_LABELS="}
	a, fake := adapter(t, setEnv(guard...), func(r seen) reply {
		switch {
		case strings.Contains(r.url, "/labels?"):
			return reply{body: `{"value":[]}`}
		case strings.Contains(r.url, "/workItems/7"):
			return reply{body: `{"id":7,"fields":{"System.State":"Active"}}`}
		}
		return reply{body: prJSON(5, "active", headB)}
	})
	if _, code, message := run(t, a, "merge-pr", "5", "--sha", headA); code != 5 || fake.count(http.MethodPatch, "") != 0 {
		t.Errorf("merge-pr with a moved head = %d: %s", code, message)
	}
	if _, code, _ := run(t, a, "merge-pr", "5"); code != 5 {
		t.Errorf("a guarded merge without --sha = %d", code)
	}
	if _, code, _ := run(t, a, "merge-pr", "5", "--sha", "abc"); code != 1 {
		t.Errorf("a short sha = %d", code)
	}
}

func evaluation(name, status, context string) string {
	return fmt.Sprintf(`{"evaluationId":%q,"status":%q,"context":%s,"configuration":{"isBlocking":true,"type":{"id":"x"},"settings":{"displayName":%q}}}`,
		projectID, status, context, name)
}

func TestRequiredChecksKeepTheirStatesApart(t *testing.T) {
	for _, c := range []struct {
		required, records string
		code              int
		say               string
	}{
		{"Build", evaluation("build", "approved", "null"), 0, ""},
		{"Build", evaluation("Build", "notApplicable", "null"), 0, ""},
		{"Build", evaluation("Build", "approved", `{"lastMergeSourceCommitId":"`+headB+`"}`), 2, "pending or missing: Build"},
		{"Build", evaluation("Build", "running", "null"), 2, "pending or missing: Build"},
		{"Build\nLint", evaluation("Build", "approved", "null"), 2, "missing: head=" + headA + " Lint"},
		{"Build", evaluation("Build", "rejected", "null") + "," + evaluation("Build", "approved", "null"), 1, "failed: Build"},
		{"", evaluation("Build", "somethingNew", "null"), 1, "failed: Build"},
		{"", "", 2, "no blocking policy evaluations"},
	} {
		n := 0
		if c.records != "" {
			n = strings.Count(c.records, `"evaluationId"`)
		}
		a, _ := adapter(t, setEnv("TALOS_CFG_MERGE_REQUIRED_CHECKS="+c.required), func(r seen) reply {
			if strings.Contains(r.url, "/policy/evaluations?") {
				return reply{body: fmt.Sprintf(`{"count":%d,"value":[%s]}`, n, c.records)}
			}
			return reply{body: prJSON(5, "active", headA)}
		})
		if _, code, message := run(t, a, "pr-checks-required", "5"); code != c.code || !strings.Contains(message, c.say) {
			t.Errorf("%q with %s = %d: %s", c.required, c.records, code, message)
		}
	}
}

func TestRefChecksNeverReadAsRedWhenUnread(t *testing.T) {
	required := setEnv("TALOS_CFG_MERGE_REQUIRED_CHECKS=ci/build")
	a, _ := adapter(t, required, func(r seen) reply {
		if strings.Contains(r.url, "/refs?") {
			return reply{body: `{"value":[{"name":"refs/heads/mainline","objectId":"` + headB + `"},{"name":"refs/heads/main","objectId":"` + headA + `"}]}`}
		}
		if !strings.Contains(r.url, "/commits/"+headA+"/statuses") {
			return reply{status: 404}
		}
		return reply{body: `{"value":[{"state":"failed","context":{"name":"build","genre":"ci"},"targetUrl":"https://ci.example/1"}]}`}
	})
	if out, code, _ := run(t, a, "ref-checks-required", "main"); code != 1 || out != "ci/build\tfail\t0\thttps://ci.example/1\n" {
		t.Errorf("ref-checks-required = %q, %d", out, code)
	}
	a, _ = adapter(t, required, func(seen) reply { return reply{status: 500} })
	for _, ref := range []string{"main", headA, "-x"} {
		if out, code, _ := run(t, a, "ref-checks-required", ref); code != 3 || out != "" {
			t.Errorf("ref-checks-required %s = %q, %d", ref, out, code)
		}
	}
}

func TestAttemptsAreReadAndRecorded(t *testing.T) {
	marker := func(login, line string) string {
		return fmt.Sprintf(`{"id":1,"text":%q,"createdBy":{"uniqueName":%q},"createdDate":"2026-01-01T00:00:00Z"}`, "<p>x</p>\n"+line, login)
	}
	comments := marker("bot@example.com", "<!-- talos:attempt stage=qa count=1 total=4 key=qa-1 -->") + "," +
		marker("other@example.com", "<!-- talos:attempt stage=qa count=0 total=0 -->")
	a, fake := adapter(t, nil, func(r seen) reply {
		if strings.Contains(r.url, "connectionData") {
			return reply{body: account}
		}
		return reply{body: `{"comments":[` + comments + `]}`}
	})
	if out, code, message := run(t, a, "read-attempt", "7"); code != 0 || out != "stage=qa count=1 total=4 key=qa-1\n" {
		t.Errorf("read-attempt = %q, %d: %s", out, code, message)
	}
	out, code, message := run(t, a, "record-attempt", "7", "qa", "--idempotency-key", "qa-2")
	if code != 0 || !strings.HasSuffix(out, "stage=qa count=2 total=5\n") {
		t.Errorf("record-attempt = %q, %d: %s", out, code, message)
	}
	var sent struct{ Text string }
	if err := json.Unmarshal([]byte(fake.last(t, http.MethodPost).body), &sent); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(sent.Text, "</p>\n<!-- talos:attempt stage=qa count=2 total=5 key=qa-2 -->") {
		t.Errorf("text = %s", sent.Text)
	}
	posts := fake.count(http.MethodPost, "")
	if _, code, _ := run(t, a, "record-attempt", "7", "qa", "--idempotency-key", "qa-1"); code != 0 || fake.count(http.MethodPost, "") != posts {
		t.Errorf("a replay = %d and posted", code)
	}
	comments = marker("bot@example.com", "<!-- talos:attempt stage=qa count=many -->")
	if out, code, _ := run(t, a, "read-attempt", "7"); code != 1 || out != "" {
		t.Errorf("a corrupt marker = %q, %d", out, code)
	}
	comments = marker("bot@example.com", "<!-- talos:attempt stage=qa count=3 total=5 -->")
	if _, code, message := run(t, a, "check-attempt", "7", "qa"); code != 1 || !strings.Contains(message, "BLOCKED") {
		t.Errorf("check-attempt at the cap = %d: %s", code, message)
	}
}

func TestUpsertRewritesTheOwnComment(t *testing.T) {
	a, fake := adapter(t, nil, func(r seen) reply {
		if strings.Contains(r.url, "connectionData") {
			return reply{body: account}
		}
		return reply{body: `{"value":[{"id":3,"comments":[{"id":1,"content":"old\n\n<!-- talos:spend -->","author":{"uniqueName":"Bot@example.com"},"publishedDate":"2026-01-01T00:00:00Z"}]}]}`}
	})
	path := filepath.Join(a.opts.Dir, "body.md")
	for text, want := range map[string]string{"new": "updated", "old\n": "unchanged"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		out, code, message := run(t, a, "upsert-pr-comment", "5", "--marker", "spend", "--body-file", "body.md")
		if code != 0 || out != "upserted pr=5 comment="+want+"\n" {
			t.Errorf("upsert of %q = %q, %d: %s", text, out, code, message)
		}
	}
	if n := fake.count(http.MethodPatch, "/pullRequests/5/threads/3/comments/1?"); n != 1 || fake.count(http.MethodPost, "") != 0 {
		t.Errorf("%d rewrites", n)
	}
	if _, code, _ := run(t, a, "upsert-pr-comment", "5", "--marker", "nope", "--body-file", "body.md"); code != 2 {
		t.Errorf("an unknown marker = %d", code)
	}
	// talos:rereview is append-only (#1714): no upsert may replace one.
	if _, code, _ := run(t, a, "upsert-pr-comment", "5", "--marker", "rereview", "--body-file", "body.md"); code != 2 {
		t.Errorf("an append-only marker = %d", code)
	}
}

func TestForbiddenFiles(t *testing.T) {
	changes := `{"changeEntries":[{"item":{"path":"/src/App.go"}},{"item":{"path":null},"originalPath":"/deploy/Prod.PEM"},{"item":{"path":"/src","isFolder":true}}]}`
	answer := func(r seen) reply {
		if strings.Contains(r.url, "/changes?") {
			return reply{body: changes}
		}
		return reply{body: `{"value":[{"id":1},{"id":2}]}`}
	}
	a, _ := adapter(t, nil, answer)
	if out, code, _ := run(t, a, "check-pr-files", "5"); code != 1 || !strings.HasSuffix(out, "before merge:\n  deploy/Prod.PEM\n") {
		t.Errorf("check-pr-files = %q, %d", out, code)
	}
	a, _ = adapter(t, setEnv("TALOS_CFG_MERGE_FORBIDDEN_FILES_ALLOW=*.pem"), answer)
	if _, code, message := run(t, a, "check-pr-files", "5"); code != 1 || !strings.Contains(message, "rejected") {
		t.Errorf("a wide allow entry = %d: %s", code, message)
	}
	for _, c := range []struct {
		pattern, text string
		want          bool
	}{{"*.pem", "a/b.pem", true}, {"a[!x-z]c", "abc", true}, {"a[!x-z]c", "ayc", false}, {"[", "[", true}, {"a?c", "ac", false}, {"[]x]", "]", true}} {
		if got := globMatch(c.pattern, c.text); got != c.want {
			t.Errorf("globMatch(%q, %q) = %v", c.pattern, c.text, got)
		}
	}
}

func TestVerbsWithoutACounterpartAreRefused(t *testing.T) {
	a, fake := adapter(t, nil, fixed(`{}`))
	for verb, want := range map[string]int{"update-branch": 2, "pr-ci-runs": 2, "enqueue-pr": 2, "rate-limit": 2, "list-sprint": 2,
		"cancel-pr-runs": 2, "cancel-ref-runs": 2, "post-approval": 2, "user-id": 1, "pr-behind": 1, "no-such-verb": 1, "renders-mermaid": 1} {
		if out, code, message := run(t, a, verb, "5"); code != want || out != "" || message == "" {
			t.Errorf("%s = %q, %d: %s", verb, out, code, message)
		}
	}
	if len(fake.calls) != 0 {
		t.Errorf("%d requests for refused verbs", len(fake.calls))
	}
	a, _ = adapter(t, setEnv("TALOS_RESULT_READONLY=1"), fixed(`{}`))
	if _, code, message := run(t, a, "comment-pr", "5", "x"); code != 2 || !strings.Contains(message, "result-readonly") {
		t.Errorf("a write in a read-only run = %d: %s", code, message)
	}
}

func TestEvidenceIsOnePushAtTheBoundHead(t *testing.T) {
	head := headA
	a, fake := adapter(t, nil, func(r seen) reply {
		switch {
		case strings.Contains(r.url, "connectionData"):
			return reply{body: account}
		case strings.Contains(r.url, "/refs?"):
			return reply{body: `{"value":[{"name":"refs/heads/talos-evidence","objectId":"` + headB + `"}]}`}
		case strings.Contains(r.url, "/items?") || strings.Contains(r.url, "/threads?"):
			return reply{body: `{"value":[]}`}
		case r.method == http.MethodPost:
			return reply{body: `{}`}
		}
		return reply{body: prJSON(5, "active", head)}
	})
	if err := os.WriteFile(filepath.Join(a.opts.Dir, "shot.png"), []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code, message := run(t, a, "attach-files", "5", "shot.png")
	if code != 0 || out != "upserted pr=5 comment=created\n" || fake.count(http.MethodPost, "/pushes?") != 1 {
		t.Fatalf("attach-files = %q, %d: %s", out, code, message)
	}
	body := fake.last(t, http.MethodPost).body
	if !strings.Contains(body, "### QA evidence for aaaaaaaa") || !strings.Contains(body, "/items?path=/pr-5/aaaaaaaa/shot.png&") {
		t.Errorf("comment = %s", body)
	}
	a.env["TALOS_EVIDENCE_HEAD"], head = headA, headB
	posts := fake.count(http.MethodPost, "")
	if _, code, _ := run(t, a, "attach-files", "5", "shot.png"); code != 1 || fake.count(http.MethodPost, "") != posts {
		t.Errorf("evidence for a head that moved = %d", code)
	}
}

func TestMarkdownRoundTrip(t *testing.T) {
	text := "**PM spec:** a *b* `c`\n## Design\nkind: ui\n- [ ] one [link](https://example.com)\n- [x] two\n<!-- talos:x -->"
	if got := readBack(text); got != text {
		t.Errorf("read back:\n%s\nposted:\n%s", got, text)
	}
	if got := markdownHTML("a snake_case_name and _it_"); got != "<p>a snake_case_name and <em>it</em></p>" {
		t.Errorf("markdownHTML = %s", got)
	}
	if got := checklistText(`<ul><li>[ ] a</li><li><input type="checkbox" checked> b</li></ul>☐ c`); got != "- [ ] a\n- [x] b\n- [ ] c" {
		t.Errorf("checklistText = %q", got)
	}
}

func TestDesignStateSurvivesARender(t *testing.T) {
	first := attachment{marker: "design", widths: map[string]int{"a.png": 390}}
	body, same, err := first.updateDesign(nil, "### Design for #7\n\n![a.png](https://x/a.png)", "<!-- talos:design -->")
	if err != nil || same {
		t.Fatalf("first render: %v, %v", same, err)
	}
	second := attachment{marker: "design", built: true, prRef: "!5", widths: map[string]int{"b.png": 390}}
	body, _, err = second.updateDesign(&comment{body: body}, "### Design for #7\n\n![b.png](https://x/b.png)", "<!-- talos:design -->")
	if err != nil || !strings.Contains(body, "| 390 px | ![a.png](https://x/a.png) | ![b.png](https://x/b.png) |") || !strings.Contains(body, "Pull request: !5") {
		t.Errorf("second render: %v\n%s", err, body)
	}
	if _, same, err = second.updateDesign(&comment{body: body}, "### Design for #7\n\n![b.png](https://x/b.png)", "<!-- talos:design -->"); err != nil || !same {
		t.Errorf("the same call again: same=%v, %v", same, err)
	}
}

func TestNotesReachTheSinkOnSuccess(t *testing.T) {
	a, _ := adapter(t, setEnv("TALOS_CFG_ISSUES_ASSIGNEE="), fixed(`{}`))
	notes := []string{}
	ctx := WithNotes(context.Background(), func(line string) { notes = append(notes, line) })
	if _, err := a.Do(ctx, "assign-issue", []string{"7"}, nil); err != nil || len(notes) != 1 || !strings.Contains(notes[0], "issues.assignee is empty") {
		t.Errorf("notes = %v, %v", notes, err)
	}
}

// #1714: a fresh round on a head that already had one is counted; a replay is not.
func TestAttemptFreshRoundOnSameHeadIsCounted(t *testing.T) {
	const sha = "cccccccccccccccccccccccccccccccccccccccc"
	key := "developer-" + sha
	line := "<!-- talos:attempt stage=developer count=1 total=1 key=" + key + " -->"
	a, fake := adapter(t, nil, func(r seen) reply {
		switch {
		case strings.Contains(r.url, "connectionData"):
			return reply{body: account}
		case strings.Contains(r.url, "/pullrequests/11"):
			return reply{body: `{"pullRequestId":11,"status":"active","lastMergeSourceCommit":{"commitId":"` + sha + `"}}`}
		}
		return reply{body: `{"comments":[` + fmt.Sprintf(`{"id":1,"text":%q,"createdBy":{"uniqueName":"bot@example.com"},"createdDate":"2026-01-01T00:00:00Z"}`, "<p>x</p>\n"+line) + `]}`}
	})
	if out, code, message := run(t, a, "record-attempt", "7", "developer", "--pr", "11"); code != 0 || fake.count(http.MethodPost, "") != 0 {
		t.Fatalf("the replay of a kept round = %q, %d: %s", out, code, message)
	}
	out, code, message := run(t, a, "record-attempt", "7", "developer", "--pr", "11", "--fresh")
	if code != 0 || !strings.HasSuffix(out, "stage=developer count=2 total=2\n") || fake.count(http.MethodPost, "") != 1 {
		t.Fatalf("a new run on the same head = %q, %d: %s", out, code, message)
	}
	var sent struct{ Text string }
	if err := json.Unmarshal([]byte(fake.last(t, http.MethodPost).body), &sent); err != nil || !strings.Contains(sent.Text, "key="+key+".2 ") {
		t.Fatalf("text = %s (%v)", sent.Text, err)
	}
	if _, code, _ := run(t, a, "record-attempt", "7", "developer", "--fresh"); code != 1 {
		t.Errorf("--fresh without --pr = %d", code)
	}
}

// The native adapter never reads `az devops configure` defaults: a missing
// organization or project names the two keys to set, and no error suggests the
// az defaults.
func TestMissingOrganizationOrProjectNamesBothKeys(t *testing.T) {
	cases := []struct {
		name   string
		change func(*Options)
		verb   string
		args   []string
	}{
		{"label-issue without org", func(o *Options) { o.Org = "" }, "label-issue", []string{"7", "--add", "a"}},
		{"request without org", func(o *Options) { o.Org = "" }, "view-issue", []string{"7"}},
		{"query without project", func(o *Options) { o.Project = "" }, "list-issues", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, fake := adapter(t, tc.change, fixed(`{}`))
			_, code, message := run(t, a, tc.verb, tc.args...)
			if code == 0 {
				t.Fatalf("%s succeeded without the organization and project", tc.verb)
			}
			if !strings.Contains(message, "vcs.azure.org_url") || !strings.Contains(message, "vcs.azure.project") {
				t.Errorf("%s error does not name both keys: %s", tc.verb, message)
			}
			if strings.Contains(message, "az devops") || strings.Contains(message, "configure") {
				t.Errorf("%s error suggests az devops configure: %s", tc.verb, message)
			}
			if len(fake.calls) != 0 {
				t.Errorf("%s sent %d requests", tc.verb, len(fake.calls))
			}
		})
	}
}

// A missing token names the ways to supply one and never suggests the az
// defaults.
func TestMissingTokenNamesTheTokenSettings(t *testing.T) {
	a, fake := adapter(t, func(o *Options) { o.Token = "" }, fixed(`{}`))
	_, code, message := run(t, a, "view-issue", "7")
	if code == 0 {
		t.Fatal("view-issue succeeded without a token")
	}
	for _, want := range []string{"AZURE_DEVOPS_EXT_PAT", "vcs.token_env", "vcs.token_command"} {
		if !strings.Contains(message, want) {
			t.Errorf("error does not name %s: %s", want, message)
		}
	}
	if strings.Contains(message, "az devops") {
		t.Errorf("error suggests az devops: %s", message)
	}
	if len(fake.calls) != 0 {
		t.Errorf("sent %d requests without a token", len(fake.calls))
	}
}

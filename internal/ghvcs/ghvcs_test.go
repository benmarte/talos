package ghvcs

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Every test answers from memory: no listener is opened and no host is reached.

const (
	fakeToken = "not-a-real-token"
	shaA      = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaB      = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	repoPath  = "/repos/acme/widget"
)

type answer struct {
	status int
	body   string
	header map[string]string
	err    error
}

func ok(body string) answer { return answer{status: 200, body: body} }

func refused(status int, body string) answer { return answer{status: status, body: body} }

type request struct{ key, body, authorization string }

// fixture is a transport that knows its answers. An answer list is used up one by
// one; its last entry stays.
type fixture struct {
	t       *testing.T
	mu      sync.Mutex
	answers map[string][]answer
	seen    []request
}

func newFixture(t *testing.T) *fixture {
	return &fixture{t: t, answers: map[string][]answer{}}
}

func (f *fixture) on(key string, answers ...answer) *fixture {
	f.answers[key] = answers
	return f
}

func (f *fixture) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body := ""
	if req.Body != nil {
		data, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		req.Body.Close()
		body = string(data)
	}
	key := req.Method + " " + req.URL.RequestURI()
	if req.URL.Host != "api.github.com" {
		key = req.Method + " " + req.URL.String()
	}
	f.seen = append(f.seen, request{key, body, req.Header.Get("Authorization")})
	list := f.answers[key]
	if len(list) == 0 {
		f.t.Errorf("unexpected request: %s", key)
		return nil, errors.New("no fixture")
	}
	now := list[0]
	if len(list) > 1 {
		f.answers[key] = list[1:]
	}
	if now.err != nil {
		return nil, now.err
	}
	header := http.Header{}
	for name, value := range now.header {
		header.Set(name, value)
	}
	return &http.Response{
		StatusCode: now.status, Status: strconv.Itoa(now.status), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: header, Body: io.NopCloser(strings.NewReader(now.body)), ContentLength: int64(len(now.body)), Request: req,
	}, nil
}

// sent are the requests whose key starts with prefix.
func (f *fixture) sent(prefix string) []request {
	var out []request
	for _, req := range f.seen {
		if strings.HasPrefix(req.key, prefix) {
			out = append(out, req)
		}
	}
	return out
}

func (f *fixture) adapter(dir string, env ...string) *Adapter {
	f.t.Helper()
	a, err := New(Options{
		Dir: dir, Repo: "acme/widget", Base: "main", Token: fakeToken,
		Env:    append([]string{"TALOS_RETRY_SLEEP_SCALE=0"}, env...),
		Client: &http.Client{Transport: f},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return a
}

type result struct {
	out, message string
	code         int
	unknown      bool
}

func do(t *testing.T, a *Adapter, stdin string, verb string, args ...string) result {
	t.Helper()
	out, err := a.Do(context.Background(), verb, args, []byte(stdin))
	res := result{out: string(out)}
	if err != nil {
		var failed interface {
			error
			ExitCode() int
			OutcomeUnknown() bool
		}
		if !errors.As(err, &failed) {
			t.Fatalf("%s: the error has no exit code: %v", verb, err)
		}
		res.message, res.code, res.unknown = failed.Error(), failed.ExitCode(), failed.OutcomeUnknown()
		if strings.Contains(res.message, fakeToken) {
			t.Errorf("%s: the error names the token", verb)
		}
	}
	return res
}

func wantOut(t *testing.T, got result, code int, out string) {
	t.Helper()
	if got.code != code || got.out != out {
		t.Errorf("got status %d and %q (%s)\nwant status %d and %q", got.code, got.out, got.message, code, out)
	}
}

func wantMessage(t *testing.T, got result, part string) {
	t.Helper()
	if !strings.Contains(got.message, part) {
		t.Errorf("message %q lacks %q", got.message, part)
	}
}

func TestNew(t *testing.T) {
	for name, opts := range map[string]Options{
		"plain http":     {Repo: "acme/widget", Endpoint: "http://api.example.test", Env: []string{}},
		"credentials":    {Repo: "acme/widget", Endpoint: "https://user@api.example.test", Env: []string{}},
		"another host":   {Repo: "acme/widget", Env: []string{"GH_HOST=git.example.test"}},
		"bad repository": {Repo: "acme/widget/more", Env: []string{}},
		"parent folder":  {Repo: "../widget", Env: []string{}},
	} {
		if _, err := New(opts); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	a, err := New(Options{Repo: "acme/widget", Endpoint: "https://git.example.test/api/v3/", Env: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if a.root != "https://git.example.test/api/v3" || a.graphql != "https://git.example.test/api/graphql" || a.web != "git.example.test" {
		t.Errorf("enterprise roots: %q %q %q", a.root, a.graphql, a.web)
	}
}

func TestListIssuesReadsEveryPage(t *testing.T) {
	f := newFixture(t)
	f.on("GET "+repoPath+"/issues?state=open&per_page=100", answer{status: 200,
		body:   `[{"number":1,"title":"Caf\u00e9","body":null,"labels":[{"name":"bug","color":"f00"}],"user":{"login":"ann"}},{"number":2,"title":"a PR","pull_request":{}}]`,
		header: map[string]string{"Link": `<https://api.github.com` + repoPath + `/issues?state=open&per_page=100&page=2>; rel="next"`}})
	f.on("GET "+repoPath+"/issues?state=open&per_page=100&page=2", ok(`[{"number":3,"title":"b","body":"x\ny","labels":[],"user":{"login":"bob"}}]`))
	got := do(t, f.adapter(t.TempDir()), "", "list-issues")
	wantOut(t, got, 0, `[{"number": 1, "title": "Caf\u00e9", "labels": [{"name": "bug"}], "body": "", "author": {"login": "ann"}}, `+
		`{"number": 3, "title": "b", "labels": [], "body": "x\ny", "author": {"login": "bob"}}]`+"\n")
	for _, req := range f.seen {
		if req.authorization != "Bearer "+fakeToken {
			t.Errorf("%s: authorization %q", req.key, req.authorization)
		}
	}
}

func TestPaginationStaysOnTheConfiguredHost(t *testing.T) {
	for _, link := range []string{
		"https://api.evil.test" + repoPath + "/issues?page=2",
		"http://api.github.com" + repoPath + "/issues?page=2",
		"https://api.github.com:8443" + repoPath + "/issues?page=2",
		"https://api.github.com@evil.test/issues?page=2",
	} {
		f := newFixture(t)
		f.on("GET "+repoPath+"/issues?state=open&per_page=100", answer{status: 200, body: `[]`, header: map[string]string{"Link": "<" + link + `>; rel="next"`}})
		got := do(t, f.adapter(t.TempDir()), "", "list-issues")
		wantOut(t, got, 1, "")
		wantMessage(t, got, "refusing to follow pagination link")
		if len(f.seen) != 1 {
			t.Errorf("%s: %d requests", link, len(f.seen))
		}
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	f := newFixture(t)
	f.on("GET "+repoPath+"/pulls/5", answer{status: 302, header: map[string]string{"Location": "https://evil.test/"}})
	got := do(t, f.adapter(t.TempDir()), "", "pr-head", "5")
	wantOut(t, got, 1, "")
	wantMessage(t, got, "github: HTTP 302 on pr-head")
	if len(f.seen) != 1 {
		t.Errorf("%d requests", len(f.seen))
	}
}

func TestRateLimit(t *testing.T) {
	reset := strconv.FormatInt(time.Now().Unix()+3600, 10)
	f := newFixture(t)
	f.on("GET "+repoPath+"/pulls/5", answer{status: 403, body: `{"message":"API rate limit exceeded"}`,
		header: map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset}})
	got := do(t, f.adapter(t.TempDir()), "", "pr-head", "5")
	wantOut(t, got, 7, "")
	wantMessage(t, got, "rate-limited reset="+reset)
	if len(f.seen) != 1 {
		t.Errorf("a limit that lifts late was retried: %d requests", len(f.seen))
	}

	f = newFixture(t)
	f.on("GET "+repoPath+"/pulls/5", answer{status: 429, header: map[string]string{"Retry-After": "1"}}, ok(`{"head":{"sha":"`+shaA+`"}}`))
	wantOut(t, do(t, f.adapter(t.TempDir()), "", "pr-head", "5"), 0, shaA+"\n")

	f = newFixture(t)
	f.on("GET "+repoPath+"/pulls/5", refused(403, `{"message":"Resource not accessible"}`))
	wantOut(t, do(t, f.adapter(t.TempDir()), "", "pr-head", "5"), 1, "")
	if len(f.seen) != 1 {
		t.Errorf("an ordinary refusal was retried: %d requests", len(f.seen))
	}
}

func TestWriteWithUnknownOutcomeIsSentOnce(t *testing.T) {
	for name, lost := range map[string]answer{
		"bad gateway": refused(502, ""),
		"no answer":   {err: errors.New("connection reset near " + fakeToken)},
	} {
		f := newFixture(t)
		f.on("GET "+repoPath+"/issues/7", ok(`{"state":"open"}`))
		f.on("POST "+repoPath+"/issues/7/comments", lost)
		got := do(t, f.adapter(t.TempDir()), "", "comment-issue", "7", "a note")
		wantOut(t, got, 1, "")
		wantMessage(t, got, "is unknown; check it before repeating the call")
		if !got.unknown || len(f.sent("POST ")) != 1 {
			t.Errorf("%s: unknown=%t, %d writes", name, got.unknown, len(f.sent("POST ")))
		}
	}
}

func TestComments(t *testing.T) {
	f := newFixture(t)
	f.on("GET "+repoPath+"/issues/7", ok(`{"state":"closed"}`))
	got := do(t, f.adapter(t.TempDir()), "", "comment-issue", "7", "a note")
	wantOut(t, got, 1, "")
	wantMessage(t, got, "comment-issue: issue #7 is CLOSED (use --allow-closed to override)")

	f.on("POST "+repoPath+"/issues/7/comments", answer{status: 201, body: `{"html_url":"https://github.com/acme/widget/issues/7#c1"}`})
	got = do(t, f.adapter(t.TempDir()), "line\n\n", "comment-issue", "7", "--body-file", "-", "--allow-closed")
	wantOut(t, got, 0, "https://github.com/acme/widget/issues/7#c1\n")
	if writes := f.sent("POST "); len(writes) != 1 || writes[0].body != `{"body": "line"}` {
		t.Errorf("writes: %v", writes)
	}

	f = newFixture(t)
	a := f.adapter(t.TempDir())
	for _, args := range [][]string{{"7", "-"}, {"7", "--stdin"}, {"7", "text with ${VERDICT} left"}} {
		if got := do(t, a, "", "comment-issue", args...); got.code != 1 {
			t.Errorf("%q: status %d", args, got.code)
		}
	}
	if len(f.seen) != 0 {
		t.Errorf("a refused body made %d requests", len(f.seen))
	}

	f.on("GET "+repoPath+"/issues/7/comments?per_page=100", ok(`[{"id":1,"body":"hi","user":{"login":"ann"},"created_at":"2026-01-02T03:04:05Z"}]`))
	wantOut(t, do(t, a, "", "read-comments", "7"), 0, `{"comments": [{"id": 1, "body": "hi", "user": {"login": "ann"}, "created_at": "2026-01-02T03:04:05Z", `+
		`"author": {"login": "ann"}, "createdAt": "2026-01-02T03:04:05Z", "updatedAt": ""}]}`)
}

func TestLabels(t *testing.T) {
	f := newFixture(t)
	f.on("POST "+repoPath+"/issues/7/labels", ok(`[]`))
	f.on("DELETE "+repoPath+"/issues/7/labels/area%2Fold%20one", refused(404, `{"message":"Label does not exist"}`))
	got := do(t, f.adapter(t.TempDir()), "", "label-issue", "7", "--add", "bug", "--remove", "area/old one")
	wantOut(t, got, 0, "Labels updated on issue #7\n")
	if writes := f.sent("POST "); len(writes) != 1 || writes[0].body != `{"labels": ["bug"]}` {
		t.Errorf("writes: %v", writes)
	}
	if got := do(t, f.adapter(t.TempDir()), "", "label-pr", "7", "--add"); got.code != 2 {
		t.Errorf("a flag without its value: status %d", got.code)
	}
}

// cleanFields is what GitHub shows of a pull request that its own rules let anyone merge.
const cleanFields = `"mergeable":true,"mergeable_state":"clean"`

func pullJSON(sha, labels string) string { return pullWith(sha, labels, cleanFields) }

// pullWith is a pull request with the given extra top-level members, as raw JSON.
// Like GitHub it shows "auto_merge":null unless the members name auto_merge.
func pullWith(sha, labels, fields string) string {
	if !strings.Contains(fields, `"auto_merge"`) {
		fields = strings.TrimPrefix(fields+`,"auto_merge":null`, ",")
	}
	fields += ","
	return `{"number":9,"state":"open","draft":false,` + fields + `"title":"t","node_id":"PR_1","labels":` + labels +
		`,"head":{"sha":"` + sha + `","ref":"feature/x","repo":{"full_name":"acme/widget"}}` +
		`,"base":{"ref":"main","sha":"` + shaB + `","repo":{"full_name":"acme/widget","default_branch":"main"}}}`
}

func TestMergeIsPinnedToTheHead(t *testing.T) {
	f := newFixture(t)
	f.on("GET "+repoPath+"/pulls/9", ok(pullJSON(shaA, "[]")))
	f.on("PUT "+repoPath+"/pulls/9/merge", ok(`{"merged":true}`))
	f.on("DELETE "+repoPath+"/git/refs/heads/feature/x", answer{status: 204})
	got := do(t, f.adapter(t.TempDir()), "", "merge-pr", "9", "--sha", shaA)
	wantOut(t, got, 0, "Merged PR #9\n")
	if writes := f.sent("PUT "); len(writes) != 1 || writes[0].body != `{"merge_method": "squash", "sha": "`+shaA+`"}` {
		t.Errorf("writes: %v", writes)
	}
	f = newFixture(t)
	got = do(t, f.adapter(t.TempDir()), "", "merge-pr", "9", "--sha", "abc")
	wantOut(t, got, 1, "")
	wantMessage(t, got, "nothing merged")
}

func gitRepository(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command("git", "init", "-q", dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("git is not usable here: %v: %s", err, out)
	}
	return dir
}

func TestGuardedMerge(t *testing.T) {
	const good, labels = `[{"name":"review:approved"}]`, "review:approved"
	issue := `{"number":7,"state":"open","labels":[{"name":"bug"}]}`
	for name, c := range map[string]struct {
		pull    string
		merge   answer
		saved   string
		code    int
		unknown bool
		puts    int
	}{
		"merged":          {pullJSON(shaA, good), ok(`{"merged":true}`), labels, 0, false, 1},
		"moved head":      {pullJSON(shaB, good), ok(`{}`), labels, 5, false, 0},
		"changed labels":  {pullJSON(shaA, good), ok(`{}`), "", 5, false, 0},
		"no labels field": {strings.Replace(pullJSON(shaA, good), `"labels"`, `"other"`, 1), ok(`{}`), "", 5, false, 0},
		"refused":         {pullJSON(shaA, good), refused(409, `{}`), labels, 5, false, 1},
		"not merged":      {pullJSON(shaA, good), ok(`{"merged":false}`), labels, 5, false, 1},
		"lost answer":     {pullJSON(shaA, good), refused(504, ``), labels, 1, true, 1},
		"odd answer":      {pullJSON(shaA, good), ok(`{}`), labels, 1, true, 1},
	} {
		f := newFixture(t)
		f.on("GET "+repoPath+"/pulls/9", ok(c.pull))
		f.on("GET "+repoPath+"/issues/7", ok(issue))
		f.on("PUT "+repoPath+"/pulls/9/merge", c.merge)
		f.on("DELETE "+repoPath+"/git/refs/heads/feature/x", answer{status: 204})
		a := f.adapter(gitRepository(t), "TALOS_MERGE_ISSUE=7", "TALOS_MERGE_PR_LABELS="+c.saved, "TALOS_MERGE_ISSUE_LABELS=bug")
		got := do(t, a, "", "merge-pr", "9", "--sha", shaA)
		if got.code != c.code || got.unknown != c.unknown || len(f.sent("PUT ")) != c.puts {
			t.Errorf("%s: status %d, unknown %t, %d merge calls: %s", name, got.code, got.unknown, len(f.sent("PUT ")), got.message)
		}
	}
	f := newFixture(t)
	got := do(t, f.adapter(t.TempDir(), "TALOS_MERGE_ISSUE=7"), "", "merge-pr", "9", "--sha", shaA)
	wantOut(t, got, 5, "")
	wantMessage(t, got, "invalid landing snapshot; nothing merged")
}

func checksFixture(t *testing.T, runs, statuses string) *fixture {
	count := func(list string) int { return strings.Count(list, `"mark"`) }
	f := newFixture(t)
	f.on("GET "+repoPath+"/pulls/9", ok(pullJSON(shaA, "[]")))
	f.on("GET "+repoPath+"/commits/"+shaA+"/check-runs?per_page=100", ok(fmt.Sprintf(`{"total_count":%d,"check_runs":[%s]}`, count(runs), runs)))
	f.on("GET "+repoPath+"/commits/"+shaA+"/status", ok(fmt.Sprintf(`{"total_count":%d,"statuses":[%s]}`, count(statuses), statuses)))
	f.on("GET "+repoPath+"/actions/runs?head_sha="+shaA+"&per_page=100", ok(`{"total_count":1,"workflow_runs":[{"id":1,"status":"completed"}]}`))
	return f
}

func runJSON(name, status, conclusion string) string {
	return `{"mark":1,"id":4,"name":"` + name + `","status":"` + status + `","conclusion":"` + conclusion + `",` +
		`"started_at":"2026-01-02T03:04:05Z","completed_at":"2026-01-02T04:05:07Z","html_url":"https://github.com/acme/widget/actions/runs/1/job/4"}`
}

func TestChecks(t *testing.T) {
	const link = "\thttps://github.com/acme/widget/actions/runs/1/job/4\n"
	pass, fail, wait := runJSON("test", "completed", "success"), runJSON("lint", "completed", "failure"), runJSON("slow", "queued", "")
	wantOut(t, do(t, checksFixture(t, pass, "").adapter(t.TempDir()), "", "pr-checks", "9"), 0, "test\tpass\t1h1m2s"+link)
	wantOut(t, do(t, checksFixture(t, pass+","+wait, "").adapter(t.TempDir()), "", "pr-checks", "9"), 8, "test\tpass\t1h1m2s"+link+"slow\tpending\t1h1m2s"+link)
	wantOut(t, do(t, checksFixture(t, wait+","+fail, "").adapter(t.TempDir()), "", "pr-checks", "9"), 1, "slow\tpending\t1h1m2s"+link+"lint\tfail\t1h1m2s"+link)

	required := func(f *fixture, names string) result {
		return do(t, f.adapter(t.TempDir(), "TALOS_CFG_MERGE_REQUIRED_CHECKS="+names), "", "pr-checks-required", "9")
	}
	wantOut(t, required(checksFixture(t, pass+","+fail, ""), "test"), 0, "")
	got := required(checksFixture(t, pass+","+fail, ""), "test\nlint")
	wantOut(t, got, 1, "")
	wantMessage(t, got, "failed: lint")
	got = required(checksFixture(t, pass+","+wait, ""), "test\nslow")
	wantOut(t, got, 2, "")
	if strings.Contains(got.message, "missing: head=") {
		t.Errorf("a pending check reads as missing: %s", got.message)
	}
	got = required(checksFixture(t, pass, ""), "test\nabsent")
	wantOut(t, got, 2, "")
	wantMessage(t, got, "pr-checks-required: missing: head="+shaA+" absent")
	got = required(checksFixture(t, pass, `{"mark":1,"context":"legacy","state":"success"}`), "test\nlegacy")
	wantOut(t, got, 0, "")
	got = required(newFixture(t), "")
	wantOut(t, got, 1, "")
	wantMessage(t, got, "refusing to vacuously pass")

	broken := checksFixture(t, pass, "").on("GET "+repoPath+"/commits/"+shaA+"/check-runs?per_page=100", refused(500, ""))
	got = required(broken, "test")
	wantOut(t, got, 2, "")
	wantMessage(t, got, "unread:")
}

func TestWaitForChecks(t *testing.T) {
	f := checksFixture(t, runJSON("test", "queued", ""), "")
	a := f.adapter(t.TempDir(), "TALOS_CFG_MERGE_REQUIRED_CHECKS=test")
	if got := do(t, a, "", "pr-checks-required", "9", "--wait", "100"); got.code != 2 {
		t.Errorf("status %d: %s", got.code, got.message)
	}
	// 0 s, 30 s, 90 s and the end of the budget.
	if reads := len(f.sent("GET " + repoPath + "/pulls/9")); reads != 4 {
		t.Errorf("%d polls", reads)
	}
	if got := do(t, a, "", "pr-checks-required", "9", "--wait", "3601"); got.code != 2 {
		t.Errorf("a wait over the limit: status %d", got.code)
	}
}

func TestRefChecksRequired(t *testing.T) {
	const env = "TALOS_CFG_MERGE_REQUIRED_CHECKS=test"
	f := checksFixture(t, runJSON("test", "completed", "cancelled")+","+runJSON("other", "completed", "success"), "")
	f.on("GET "+repoPath+"/commits/queue%2Fone", ok(`{"sha":"`+shaA+`"}`))
	got := do(t, f.adapter(t.TempDir(), env), "", "ref-checks-required", "queue/one")
	wantOut(t, got, 1, "test\tcancel\t1h1m2s\thttps://github.com/acme/widget/actions/runs/1/job/4\n")
	f = newFixture(t).on("GET "+repoPath+"/commits/gone", refused(404, `{}`))
	wantOut(t, do(t, f.adapter(t.TempDir(), env), "", "ref-checks-required", "gone"), 3, "")
	wantOut(t, do(t, f.adapter(t.TempDir(), env), "", "ref-checks-required", "-x"), 3, "")
	wantOut(t, do(t, f.adapter(t.TempDir()), "", "ref-checks-required", "main"), 3, "")
}

func TestDraftAnswersFailClosed(t *testing.T) {
	f := newFixture(t).on("GET "+repoPath+"/pulls/9", ok(`{"draft":true}`), ok(`{"draft":false}`), ok(`{"draft":null}`), refused(500, ""))
	a := f.adapter(t.TempDir())
	wantOut(t, do(t, a, "", "pr-is-draft", "9"), 0, "draft\n")
	wantOut(t, do(t, a, "", "pr-is-draft", "9"), 1, "ready\n")
	wantOut(t, do(t, a, "", "pr-is-draft", "9"), 2, "")
	wantOut(t, do(t, a, "", "pr-is-draft", "9"), 2, "")
	got := do(t, a, "", "pr-is-draft", "9", "--dry-run")
	wantOut(t, got, 2, "")
	wantMessage(t, got, "[dry-run] GET repos/acme/widget/pulls/9 (.draft)")

	f = newFixture(t).on("GET "+repoPath+"/pulls/9", ok(pullJSON(shaA, "[]")))
	f.on("POST /graphql", ok(`{"data":{"markPullRequestReadyForReview":{}}}`), ok(`{"errors":[{"message":"no"}]}`), refused(403, `{}`))
	f.on("POST "+repoPath+"/pulls/9/ccr/ready_for_review", ok(`{}`))
	a = f.adapter(t.TempDir())
	wantOut(t, do(t, a, "", "ready-pr", "9", "--issue", "7"), 0, "PR #9 is ready for review\n")
	wantOut(t, do(t, a, "", "ready-pr", "9"), 2, "")
	wantOut(t, do(t, a, "", "ready-pr", "9"), 0, "PR #9 is ready for review\n")
}

func TestClosingKeywords(t *testing.T) {
	for body, closes := range map[string]bool{
		"Closes #7":           true,
		"fixes acme/widget#7": true,
		"resolved GH-7.":      true,
		"Fixes https://github.com/acme/widget/issues/7": true,
		"Closes #70":            false,
		"Closes other/widget#7": false,
		"Part of #7":            false,
	} {
		f := newFixture(t).on("GET "+repoPath+"/pulls/9", ok(`{"body":`+dumps(body)+`}`))
		want := "part-of\n"
		if closes {
			want = "closes\n"
		}
		if got := do(t, f.adapter(t.TempDir()), "", "pr-closes-issue", "9", "7"); got.out != want || got.code != 0 {
			t.Errorf("%q: %q, status %d", body, got.out, got.code)
		}
	}
	const list = "GET " + repoPath + "/pulls?state=open&per_page=100"
	f := newFixture(t).on("GET "+repoPath+"/pulls/9", ok(`{"body":"Closes #7"}`))
	f.on(list, ok(`[{"number":9,"title":"me","body":"Closes #7"},{"number":10,"title":"b","body":"Part of #7","head":{"ref":"x"}},`+
		`{"number":11,"title":"c","body":"See #7","head":{"ref":"y"}},{"number":12,"title":"d","head":{"ref":"feat/issue-7-z"}}]`))
	got := do(t, f.adapter(t.TempDir()), "", "check-closing-keyword", "9", "7")
	wantOut(t, got, 1, "")
	wantMessage(t, got, "the same issue: #10 #12 ")
	f.on(list, refused(500, ""))
	wantOut(t, do(t, f.adapter(t.TempDir()), "", "check-closing-keyword", "9", "7"), 0,
		"talos:closing-keyword-unverified pr=9 issue=7 reason=sibling-fetch-failed\n")
	f.on("GET "+repoPath+"/pulls/9", refused(404, ""))
	wantOut(t, do(t, f.adapter(t.TempDir()), "", "check-closing-keyword", "9", "7"), 0,
		"talos:closing-keyword-unverified pr=9 issue=7 reason=pr-fetch-failed\n")
}

func commentJSON(id int, login, body string) string {
	return fmt.Sprintf(`{"id":%d,"user":{"login":%q},"body":%s,"created_at":"2026-01-02T03:04:05Z","html_url":"https://github.com/acme/widget/issues/7#c%d"}`,
		id, login, dumps(body), id)
}

func TestAttempts(t *testing.T) {
	const list = "GET " + repoPath + "/issues/7/comments?per_page=100"
	f := newFixture(t).on("GET /user", ok(`{"login":"talos-bot"}`))
	f.on("POST "+repoPath+"/issues/7/comments", answer{status: 201, body: `{"html_url":"https://github.com/acme/widget/issues/7#c9"}`})
	f.on(list, ok(`[]`))
	a := f.adapter(t.TempDir())
	wantOut(t, do(t, a, "", "read-attempt", "7"), 0, "stage= count=0 total=0\n")
	wantOut(t, do(t, a, "", "record-attempt", "7", "qa"), 0, "stage=qa count=1 total=1\n")
	if writes := f.sent("POST "); len(writes) != 1 || !strings.HasSuffix(writes[0].body, `\n<!-- talos:attempt stage=qa count=1 total=1 -->"}`) {
		t.Errorf("writes: %v", writes)
	}

	marker := "text\n<!-- talos:attempt stage=qa count=3 total=5 -->"
	f.on(list, ok(`[`+commentJSON(1, "talos-bot", marker)+`,`+commentJSON(2, "stranger", "x\n<!-- talos:attempt stage=qa count=1 total=1 -->")+`]`))
	wantOut(t, do(t, a, "", "read-attempt", "7"), 0, "stage=qa count=3 total=5\n")
	if got := do(t, a, "", "check-attempt", "7", "qa"); got.code != 1 {
		t.Errorf("a spent stage: status %d", got.code)
	}
	if got := do(t, a, "", "check-attempt", "7", "reviewer"); got.code != 0 {
		t.Errorf("another stage: status %d: %s", got.code, got.message)
	}
	got := do(t, a, "", "record-attempt", "7", "qa")
	if got.code != 1 || len(f.sent("POST ")) != 1 {
		t.Errorf("a round over the limit was recorded: status %d", got.code)
	}
	f.on(list, ok(`[`+commentJSON(1, "talos-bot", "<!-- talos:attempt stage=qa count=x -->")+`]`))
	wantOut(t, do(t, a, "", "read-attempt", "7"), 1, "")
	if got := do(t, a, "", "record-attempt", "7", "nobody"); got.code != 2 {
		t.Errorf("an unknown stage: status %d", got.code)
	}
}

func TestNeedsOwner(t *testing.T) {
	const list = "GET " + repoPath + "/issues/7/comments?per_page=100"
	item := `{"number":7,"state":"open","labels":[{"name":"pipeline:needs-owner"}]}`
	asked := commentJSON(1, "talos-bot", "Which color?\n\n<!-- talos:needs-owner -->")
	f := newFixture(t).on("GET /user", ok(`{"login":"talos-bot"}`))
	f.on("GET "+repoPath+"/issues?state=open&labels=pipeline%3Aneeds-owner&per_page=100", ok(`[`+item+`]`))
	f.on(list, ok(`[`+asked+`,`+commentJSON(2, "stranger", "blue")+`]`))
	a := f.adapter(t.TempDir(), "TALOS_CFG_MARKERS_TRUSTED_AUTHORS=owner")
	wantOut(t, do(t, a, "", "list-needs-owner"), 0, "needs-owner n=7 kind=issue answered=no question=Which color?\n")
	f.on(list, ok(`[`+asked+`,`+commentJSON(2, "owner", "blue")+`]`))
	f.on("DELETE "+repoPath+"/issues/7/labels/pipeline%3Aneeds-owner", ok(`[]`))
	wantOut(t, do(t, a, "", "list-needs-owner", "--clear-answered"), 0, "needs-owner n=7 kind=issue answered=yes question=Which color?\ncleared n=7\n")

	f.on(list, ok(`[`+asked+`]`))
	f.on("POST "+repoPath+"/issues/7/labels", ok(`[]`))
	wantOut(t, do(t, a, "", "mark-needs-owner", "7", "Which color?"), 0, "marked n=7 comment=existing\n")
	if len(f.sent("POST "+repoPath+"/issues/7/comments")) != 0 {
		t.Error("the same question was posted twice")
	}
}

func TestUpsertEditsTheOwnComment(t *testing.T) {
	const marker = "\n\n<!-- talos:spend -->"
	f := newFixture(t).on("GET /user", ok(`{"login":"talos-bot"}`))
	f.on("GET "+repoPath+"/issues/7/comments?per_page=100",
		ok(`[`+commentJSON(1, "talos-bot", "old"+marker)+`,`+commentJSON(2, "stranger", "fake"+marker)+`]`))
	f.on("PATCH "+repoPath+"/issues/comments/1", ok(`{"html_url":"https://github.com/acme/widget/issues/7#c1"}`))
	a := f.adapter(t.TempDir())
	wantOut(t, do(t, a, "new", "upsert-pr-comment", "7", "--marker", "spend", "--body-file", "-"), 0,
		"https://github.com/acme/widget/issues/7#c1\nupserted pr=7 comment=updated\n")
	wantOut(t, do(t, a, "old\n", "upsert-pr-comment", "7", "--marker", "spend", "--body-file", "-"), 0,
		"https://github.com/acme/widget/issues/7#c1\nupserted pr=7 comment=unchanged\n")
	if len(f.sent("PATCH ")) != 1 {
		t.Errorf("%d edits", len(f.sent("PATCH ")))
	}
	if got := do(t, a, "x", "upsert-pr-comment", "7", "--marker", "made-up", "--body-file", "-"); got.code != 2 {
		t.Errorf("an unknown marker: status %d", got.code)
	}
	// talos:rereview is append-only (#1714): no upsert may replace one.
	if got := do(t, a, "x", "upsert-pr-comment", "7", "--marker", "rereview", "--body-file", "-"); got.code != 2 {
		t.Errorf("an append-only marker: status %d", got.code)
	}
}

func TestAttachFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "shot one.png"), []byte("pixels"), 0o600); err != nil {
		t.Fatal(err)
	}
	const stored = "pr-9/aaaaaaaa/shot-one.png"
	f := newFixture(t).on("GET /user", ok(`{"login":"talos-bot"}`))
	f.on("GET "+repoPath+"/pulls/9", ok(pullJSON(shaA, "[]")))
	f.on("GET "+repoPath, ok(`{"default_branch":"main","html_url":"https://github.com/acme/widget"}`))
	f.on("GET "+repoPath+"/git/ref/heads/talos-evidence", ok(`{"object":{"sha":"`+shaB+`"}}`))
	f.on("GET "+repoPath+"/contents/"+stored+"?ref=talos-evidence", refused(404, `{}`))
	f.on("PUT "+repoPath+"/contents/"+stored, answer{status: 201, body: `{}`})
	f.on("GET "+repoPath+"/issues/9/comments?per_page=100", ok(`[]`))
	f.on("POST "+repoPath+"/issues/9/comments", answer{status: 201, body: `{"html_url":"https://github.com/acme/widget/pull/9#c1"}`})
	got := do(t, f.adapter(dir), "", "attach-files", "9", "shot one.png")
	wantOut(t, got, 0, "https://github.com/acme/widget/pull/9#c1\nupserted pr=9 comment=created\n")
	want := dumps(newObject("body", "### QA evidence for aaaaaaaa\n\n![shot-one.png](https://github.com/acme/widget/blob/talos-evidence/"+stored+"?raw=true)\n\n<!-- talos:qa-evidence -->"))
	if writes := f.sent("POST "); len(writes) != 1 || writes[0].body != want {
		t.Errorf("writes: %v\nwant %s", writes, want)
	}
	got = do(t, f.adapter(dir, "TALOS_ROLE=qa", "TALOS_DISPATCH_ID=1", "TALOS_DISPATCH_SHA="+shaB), "", "attach-files", "9", "shot one.png")
	wantOut(t, got, 1, "")
	wantMessage(t, got, "the head is no longer "+shaB)
}

func TestDiffOverTheLimit(t *testing.T) {
	const files = "GET " + repoPath + "/pulls/9/files?per_page=100"
	f := newFixture(t).on("GET "+repoPath+"/pulls/9", refused(406, `{}`))
	f.on(files, ok(`[{"filename":"b","previous_filename":"a","status":"renamed","additions":1,"deletions":1,"patch":"@@ -1 +1 @@\n-x\n+y"},{"filename":"n","status":"added","additions":1,"patch":"@@ -0,0 +1 @@\n+z"}]`))
	wantOut(t, do(t, f.adapter(t.TempDir()), "", "diff-pr", "9"), 0,
		"diff --git a/a b/b\n--- a/a\n+++ b/b\n@@ -1 +1 @@\n-x\n+y\ndiff --git a/n b/n\nnew file mode 100644\n--- /dev/null\n+++ b/n\n@@ -0,0 +1 @@\n+z\n")
	wantOut(t, do(t, f.adapter(t.TempDir()), "", "diff-pr", "9", "--stat"), 0, " b | +1 -1\n n | +1 -0\n 2 files changed, 2 insertions(+), 1 deletions(-)\n")
	f.on(files, ok(`[{"filename":"big","status":"modified","additions":9}]`))
	got := do(t, f.adapter(t.TempDir()), "", "diff-pr", "9")
	wantOut(t, got, 1, "")
	wantMessage(t, got, "GitHub withholds the patch of big")
}

func TestForbiddenFiles(t *testing.T) {
	f := newFixture(t).on("GET "+repoPath+"/pulls/9/files?per_page=100", ok(`[{"filename":"src/a.go"},{"filename":"conf/.env.local"},{"filename":".env.example"}]`))
	wantOut(t, do(t, f.adapter(t.TempDir()), "", "pr-files", "9"), 0, "src/a.go\nconf/.env.local\n.env.example\n")
	got := do(t, f.adapter(t.TempDir(), "TALOS_CFG_MERGE_FORBIDDEN_FILES_ALLOW=.env.example"), "", "check-pr-files", "9")
	if got.code != 1 || !strings.HasSuffix(got.out, "human review required before merge:\n  conf/.env.local\n") {
		t.Errorf("status %d: %q", got.code, got.out)
	}
	if got := do(t, f.adapter(t.TempDir(), "TALOS_CFG_MERGE_FORBIDDEN_FILES_ALLOW=*"), "", "check-pr-files", "9"); got.code != 1 {
		t.Errorf("an allow list that exempts secrets: status %d", got.code)
	}
}

func TestListMergedPRs(t *testing.T) {
	f := newFixture(t).on("GET "+repoPath+"/pulls?state=closed&sort=updated&direction=desc&per_page=100&base=main", ok(
		`[{"number":1,"title":"a","merged_at":"2026-02-01T00:00:00Z","head":{"ref":"feat/issue-4-x"}},`+
			`{"number":2,"title":"b","merged_at":"2026-02-03T00:00:00Z","body":"Fixes: #5","head":{"ref":"y"}},`+
			`{"number":3,"title":"c","merged_at":null},{"number":4,"title":"d","merged_at":"2025-12-31T23:59:59Z"},`+
			`{"number":5,"title":"e","merged_at":"2026-02-02T00:00:00Z","body":"See #6"}]`))
	wantOut(t, do(t, f.adapter(t.TempDir()), "", "list-merged-prs", "--since", "2026-01-01"), 0,
		`[{"number": 2, "issue": 5, "title": "b", "mergedAt": "2026-02-03T00:00:00Z"}, `+
			`{"number": 5, "issue": null, "title": "e", "mergedAt": "2026-02-02T00:00:00Z"}, `+
			`{"number": 1, "issue": 4, "title": "a", "mergedAt": "2026-02-01T00:00:00Z"}]`+"\n")
	if got := do(t, f.adapter(t.TempDir()), "", "list-merged-prs", "--since", "yesterday"); got.code != 1 {
		t.Errorf("a bad date: status %d", got.code)
	}
}

func TestBaseProtection(t *testing.T) {
	const branch = "GET " + repoPath + "/branches/main"
	const classic, rules = branch + "/protection/required_status_checks", "GET " + repoPath + "/rules/branches/main"
	open := newFixture(t).on(branch, ok(`{"protected":false}`)).on(rules, ok(`[]`))
	wantOut(t, do(t, open.adapter(t.TempDir()), "", "base-protection", "main"), 0, "open\n")
	ruled := newFixture(t).on(branch, ok(`{"protected":true}`)).on(classic, refused(404, `{"message":"Branch not protected"}`))
	ruled.on(rules, ok(`[{"type":"required_status_checks","ruleset_id":3,"parameters":{"required_status_checks":[{"context":"test"}]}}]`))
	ruled.on("GET "+repoPath, ok(`{"permissions":{"admin":true}}`))
	ruled.on("GET "+repoPath+"/rulesets/3", ok(`{"bypass_actors":[{"actor_type":"RepositoryRole","actor_id":5}]}`), ok(`{"bypass_actors":[]}`))
	wantOut(t, do(t, ruled.adapter(t.TempDir()), "", "base-protection", "main"), 1, "checks-bypass\n")
	wantOut(t, do(t, ruled.adapter(t.TempDir()), "", "base-protection", "main"), 1, "checks\n")
	hidden := newFixture(t).on(branch, ok(`{"protected":true}`)).on(classic, refused(403, `{}`))
	wantOut(t, do(t, hidden.adapter(t.TempDir()), "", "base-protection", "main"), 2, "")
}

func TestQueueAndRuns(t *testing.T) {
	f := newFixture(t).on("GET "+repoPath+"/pulls/9", ok(pullJSON(shaA, "[]")))
	f.on("POST /graphql", ok(`{"data":{"repository":{"mergeQueue":null},"node":{"isInMergeQueue":false}}}`),
		ok(`{"data":{"repository":{"mergeQueue":{"id":"q"}},"node":{"isInMergeQueue":false}}}`),
		ok(`{"data":{"enqueuePullRequest":{"mergeQueueEntry":{"id":"e"}}}}`))
	a := f.adapter(t.TempDir())
	wantOut(t, do(t, a, "", "enqueue-pr", "9"), 3, "")
	wantOut(t, do(t, a, "", "enqueue-pr", "9", "--sha", shaA), 0, "Queued PR #9\n")
	got := do(t, a, "", "enqueue-pr", "9", "--sha", shaB)
	wantOut(t, got, 1, "")
	wantMessage(t, got, "nothing queued")

	f.on("GET "+repoPath+"/actions/runs?head_sha="+shaA+"&per_page=100", ok(`{"total_count":3,"workflow_runs":[`+
		`{"id":1,"workflow_id":8,"run_number":1,"status":"completed","conclusion":"cancelled"},`+
		`{"id":2,"workflow_id":8,"run_number":2,"status":"completed","conclusion":"success"},`+
		`{"id":3,"workflow_id":9,"run_number":1,"status":"completed","conclusion":"failure"}]}`))
	f.on("POST "+repoPath+"/actions/runs/3/rerun-failed-jobs", answer{status: 201, body: `{}`})
	wantOut(t, do(t, a, "", "rerun-ci", "9"), 0, "rerun-ci: re-ran failed runs for PR #9 ("+shaA+")\n")
}

func TestFailureExcerpt(t *testing.T) {
	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	for name, text := range map[string]string{
		"test/1_Setup.txt":     "2026-01-02T03:04:05.0000000Z FAIL  not this step\n",
		"test/2_Run tests.txt": "2026-01-02T03:04:05.0000000Z quiet\n2026-01-02T03:04:05.0000000Z FAIL  adds <!-- x -->\n2026-01-02T03:04:05.0000000Z   expected: 1 | actual: 2\n",
	} {
		w, err := z.Create(name)
		if err == nil {
			_, err = io.WriteString(w, text)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	const logs = "https://logs.example.test/run.zip?signature=short-lived"
	f := checksFixture(t, runJSON("test", "completed", "failure"), "")
	f.on("GET "+repoPath+"/actions/jobs/4", ok(`{"name":"test","steps":[{"number":1,"conclusion":"success"},{"number":2,"conclusion":"failure"}]}`))
	f.on("GET "+repoPath+"/actions/runs/1/logs", answer{status: 302, header: map[string]string{"Location": logs}})
	f.on("GET "+logs, ok(archive.String()))
	got := do(t, f.adapter(t.TempDir(), "TALOS_CFG_MERGE_REQUIRED_CHECKS=test"), "", "ci-failure-excerpt", "9")
	wantOut(t, got, 0, "job test (run 1):\nFAIL  adds <!- - x - ->\n  expected: 1 | actual: 2\n")
	if fetched := f.sent("GET " + logs); len(fetched) != 1 || fetched[0].authorization != "" {
		t.Errorf("the log host got: %v", fetched)
	}
	got = do(t, newFixture(t).adapter(t.TempDir()), "", "ci-failure-excerpt", "9")
	wantOut(t, got, 0, "ci-failure-excerpt: unavailable (merge.required_checks is empty)\n")
}

func TestRefusals(t *testing.T) {
	f := newFixture(t)
	a := f.adapter(t.TempDir())
	got := do(t, a, "", "make-coffee")
	wantOut(t, got, 1, "")
	if got.message != "pipeline-vcs: unknown verb: make-coffee" {
		t.Errorf("message %q", got.message)
	}
	for verb, code := range commonVerbs {
		if got := do(t, a, "", verb, "9"); got.code != code || got.out != "" {
			t.Errorf("%s: status %d, %q", verb, got.code, got.out)
		}
	}
	frozen := f.adapter(t.TempDir(), "TALOS_RESULT_READONLY=1")
	got = do(t, frozen, "", "close-issue", "7")
	wantOut(t, got, 2, "")
	wantMessage(t, got, "reason=result-readonly")
	owned := f.adapter(t.TempDir(), "TALOS_CFG_DESIGN_APPROVAL=owner")
	got = do(t, owned, "", "label-issue", "7", "--add", "Design:Approved")
	wantOut(t, got, 1, "")
	wantMessage(t, got, "only the owner decides on a design")
	if len(f.seen) != 0 {
		t.Errorf("a refusal made %d requests", len(f.seen))
	}
}

func TestDryRunNeedsNoToken(t *testing.T) {
	f := newFixture(t)
	a, err := New(Options{Repo: "acme/widget", Base: "main", Env: []string{}, Client: &http.Client{Transport: f}})
	if err != nil {
		t.Fatal(err)
	}
	wantOut(t, do(t, a, "", "merge-pr", "9", "--dry-run"), 0,
		"[dry-run] GET repos/acme/widget/pulls/9; PUT repos/acme/widget/pulls/9/merge merge_method=squash; DELETE the head branch ref\n")
	got := do(t, a, "", "pr-head", "9")
	wantOut(t, got, 1, "")
	wantMessage(t, got, "GITHUB_TOKEN or GH_TOKEN required")
	if len(f.seen) != 0 {
		t.Errorf("%d requests", len(f.seen))
	}
}

func TestDiagnosticsOfASuccess(t *testing.T) {
	f := newFixture(t).on("POST "+repoPath+"/issues", answer{status: 201, body: `{"number":7,"html_url":"https://github.com/acme/widget/issues/7"}`})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "body.md"), []byte("one\r\ntwo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := f.adapter(dir, "TALOS_CFG_ISSUES_ASSIGNEE=none", "TALOS_CFG_BOARD_PROJECT_NUMBER=3")
	var said bytes.Buffer
	out, err := a.Do(WithDiagnostics(context.Background(), &said), "create-issue", []string{"a title", "body.md", "--label", "pipeline:ready"}, nil)
	if err != nil || string(out) != "https://github.com/acme/widget/issues/7\n" {
		t.Fatalf("%q, %v", out, err)
	}
	// No board code wired in (#1770): the issue stands, the warn says why.
	if said.String() != "warn reason=board-add-failed issue=7 cause=board-unavailable\n" {
		t.Errorf("diagnostics %q", said.String())
	}
	if want := `{"title": "a title", "body": "one\ntwo\n", "labels": ["pipeline:ready"]}`; f.seen[0].body != want {
		t.Errorf("payload %s", f.seen[0].body)
	}
}

// #1714: a fresh round on a head that already had one is counted; the replay
// of a kept round (no --fresh) is not.
func TestAttemptFreshRoundOnSameHeadIsCounted(t *testing.T) {
	const list = "GET " + repoPath + "/issues/7/comments?per_page=100"
	key := "developer-" + shaA
	f := newFixture(t).on("GET /user", ok(`{"login":"talos-bot"}`))
	f.on("GET "+repoPath+"/pulls/9", ok(pullJSON(shaA, "[]")))
	f.on("POST "+repoPath+"/issues/7/comments", answer{status: 201, body: `{"html_url":"https://github.com/acme/widget/issues/7#c9"}`})
	f.on(list, ok(`[`+commentJSON(1, "talos-bot", "<!-- talos:attempt stage=developer count=1 total=1 key="+key+" -->")+`]`))
	a := f.adapter(t.TempDir())

	wantOut(t, do(t, a, "", "record-attempt", "7", "developer", "--pr", "9"), 0, "stage=developer count=1 total=1\n")
	if n := len(f.sent("POST ")); n != 0 {
		t.Fatalf("the replay of a kept round was recorded again: %d writes", n)
	}
	wantOut(t, do(t, a, "", "record-attempt", "7", "developer", "--pr", "9", "--fresh"), 0, "stage=developer count=2 total=2\n")
	if w := f.sent("POST "); len(w) != 1 || !strings.Contains(w[0].body, "key="+key+".2 ") {
		t.Fatalf("a new run on the same head was not counted: %v", w)
	}

	f.on(list, ok(`[`+commentJSON(1, "talos-bot", "<!-- talos:attempt stage=developer count=2 total=2 key="+key+".2 -->")+`]`))
	wantOut(t, do(t, a, "", "record-attempt", "7", "developer", "--pr", "9"), 0, "stage=developer count=2 total=2\n")
	if n := len(f.sent("POST ")); n != 1 {
		t.Errorf("the replay of the fresh round was counted again: %d writes", n)
	}
	if got := do(t, a, "", "check-attempt", "7", "developer", "--pr", "9"); got.code != 0 {
		t.Errorf("check-attempt of the kept round: status %d: %s", got.code, got.message)
	}
	if got := do(t, a, "", "record-attempt", "7", "developer", "--fresh"); got.code != 1 {
		t.Errorf("--fresh without --pr: status %d", got.code)
	}
}

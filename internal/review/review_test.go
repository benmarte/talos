package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	testMe     = "talos-bot"
	testPR     = 7
	testHeader = "**Agent:** reviewer (talos)"
	loopLine   = "- [Important] src/a.go:12 — the loop never ends [cause=bad-loop; fix=stop-early; test=loop-ends]"
	nameLine   = "- [Important] src/b.go:3 — the name lies [cause=bad-name; fix=rename-it; test=name-fits]"
)

var (
	shaA    = strings.Repeat("a", 40)
	shaB    = strings.Repeat("b", 40)
	shaC    = strings.Repeat("c", 40)
	testKey = strings.Repeat("1", 64)
)

type codeError struct {
	code int
	text string
}

func (e codeError) Error() string { return e.text }
func (e codeError) ExitCode() int { return e.code }

// fakePull is one pull request and its issue behind the shared client interface.
type fakePull struct {
	head, base, branch string
	labels, issue      []string
	comments           []Comment
	files              []ChangedFile
	detail             PullDetail
	fail               map[string]error
	checks             []error
	log                []string
}

func newFake() *fakePull {
	return &fakePull{head: shaA, base: "main", branch: "fix/issue-3-loop", fail: map[string]error{}}
}

func (f *fakePull) say(author, body string) {
	f.comments = append(f.comments, Comment{Author: author, Body: body})
}

func edit(labels []string, args []string) []string {
	for i := 1; i+1 < len(args); i += 2 {
		labels = without(labels, args[i+1])
		if args[i] == "--add" {
			labels = append(labels, args[i+1])
		}
	}
	return labels
}

func (f *fakePull) Do(_ context.Context, verb string, args []string, stdin []byte) ([]byte, error) {
	f.log = append(f.log, verb)
	if err := f.fail[verb]; err != nil {
		return nil, err
	}
	named := func(names []string) []map[string]string {
		rows := []map[string]string{}
		for _, name := range names {
			rows = append(rows, map[string]string{"name": name})
		}
		return rows
	}
	switch verb {
	case "current-user":
		return []byte(testMe + "\n"), nil
	case "view-pr":
		return json.Marshal(map[string]any{
			"headRefOid": f.head, "baseRefName": f.base, "headRefName": f.branch, "labels": named(f.labels),
		})
	case "view-issue":
		return json.Marshal(map[string]any{"labels": named(f.issue)})
	case "pr-head":
		return []byte(f.head + "\n"), nil
	case "pr-head-ref":
		return []byte(f.branch + "\n"), nil
	case "pr-files":
		var names []string
		for _, file := range f.files {
			names = append(names, file.Filename)
		}
		return []byte(strings.Join(names, "\n") + "\n"), nil
	case "read-comments":
		rows := []map[string]any{}
		for _, c := range f.comments {
			rows = append(rows, map[string]any{"author": map[string]string{"login": c.Author}, "body": c.Body})
		}
		return json.Marshal(map[string]any{"comments": rows})
	case "comment-pr":
		f.say(testMe, string(stdin))
		return nil, nil
	case "label-pr":
		f.labels = edit(f.labels, args)
		return nil, nil
	case "label-issue":
		f.issue = edit(f.issue, args)
		return nil, nil
	case "pr-checks-required":
		if len(f.checks) == 0 {
			return nil, nil
		}
		err := f.checks[0]
		f.checks = f.checks[1:]
		return nil, err
	case "rerun-ci":
		return nil, nil
	}
	return nil, codeError{2, "unsupported verb " + verb}
}

func (f *fakePull) PullFiles(context.Context, int) ([]ChangedFile, error) {
	return f.files, f.fail["files"]
}

func (f *fakePull) PullDetail(context.Context, int) (PullDetail, error) {
	return f.detail, f.fail["detail"]
}

func (f *fakePull) count(verb string) int {
	n := 0
	for _, have := range f.log {
		if have == verb {
			n++
		}
	}
	return n
}

func lookup(values map[string]any) Lookup {
	return func(key string) (any, bool) {
		value, ok := values[key]
		return value, ok
	}
}

func newTestGate(t *testing.T, f *fakePull, config map[string]any, more func(*Options)) *Gate {
	t.Helper()
	opts := Options{
		Client: f, Config: lookup(config), Pulls: f, RetryDelay: -1,
		ParallelCI: func(context.Context) (bool, error) { return false, nil },
		DocsPushed: func(context.Context, string, string) error { return nil },
	}
	if more != nil {
		more(&opts)
	}
	gate, err := NewGate(opts)
	if err != nil {
		t.Fatal(err)
	}
	return gate
}

func TestPreviewStopsBeforeAnyProviderOperation(t *testing.T) {
	f := newFake()
	g := newTestGate(t, f, map[string]any{"vcs.provider": "github-api"}, nil)
	for _, tc := range []struct {
		verb string
		args []string
		want string
	}{
		{"post-verdict", []string{"5", "qa", "--fail", "--body-file", "-", "--dry-run"}, "ci-pending: no block"},
		{"check-approval-sha", []string{"5", "--require-ci", "--dry-run"}, "current head SHA"},
		{"post-approval", []string{"--dry-run", "5", "reviewer", "--body-file", "-"}, "role=reviewer"},
		{"required-roles", []string{"5", "--dry-run"}, "read roles.required_when"},
	} {
		raw, err := g.Do(t.Context(), tc.verb, tc.args, []byte("FAIL: ci-pending\n"))
		if err != nil || !strings.Contains(string(raw), tc.want) {
			t.Errorf("%s preview: %s %v", tc.verb, raw, err)
		}
	}
	if len(f.log) != 0 {
		t.Fatalf("preview reached the provider: %v", f.log)
	}
}

func covered(head string) string {
	return "Coverage " + head + " | behavior=a.go:1 works | callers=b.go:2 checked | boundary=c.go:3 held | edges=d.go:4 tried"
}

func findings(head string, lines ...string) string {
	return testHeader + "\n\n**Blocked** — see below\n" + strings.Join(lines, "\n") + "\n\n<!-- talos:reviewed sha=" + head + " -->"
}

func same(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: got %#v, want %#v", what, got, want)
	}
}

func wantCode(t *testing.T, what string, err error, code int) {
	t.Helper()
	if err == nil || exitCode(err) != code {
		t.Errorf("%s: got error %v with status %d, want status %d", what, err, exitCode(err), code)
	}
}

func TestReadFindings(t *testing.T) {
	found, unread := ReadFindings([]string{
		loopLine,
		"- [Important] src/a.go:14 — untagged text",
		"- [Important] src/a.go:15 — vague [cause=unknown; fix=stop-early; test=loop-ends]",
		"- [Important] src/a.go — no line number",
		"- [Important] src/a.go:1, src/b.go:2 — two sites",
		"[Important] elsewhere in prose",
		"plain text",
	})
	if len(found) != 3 || unread != 3 {
		t.Fatalf("got %d findings and %d unread lines: %+v", len(found), unread, found)
	}
	same(t, "site", found[0].Site, "src/a.go:12")
	same(t, "tagged", []bool{found[0].Tagged(), found[1].Tagged(), found[2].Tagged()}, []bool{true, false, false})
}

func TestCoverageIsBoundToOneHead(t *testing.T) {
	line := covered(shaA)
	same(t, "own head", Coverage("text\n"+line+"\n", shaA), true)
	same(t, "other head", Coverage(line, shaB), false)
	same(t, "twice", Coverage(line+"\n"+line, shaA), false)
	same(t, "no line number", Coverage(strings.Replace(line, "a.go:1", "a.go", 1), shaA), false)
	same(t, "the format is no evidence", Coverage(CoverageFormat(shaA), shaA), false)
	body := line + "\nPolicy " + testKey
	same(t, "reusable", Reusable(body, shaA, testKey), true)
	same(t, "other policy", Reusable(body, shaA, strings.Repeat("2", 64)), false)
	same(t, "unprovable key", ReviewKey("reviewer", 7, "base:spec:policy", shaA, ""), "")
}

func TestOutstandingNeedsATrustedAnswer(t *testing.T) {
	raised := Review{Head: shaA, Body: loopLine}
	answer := "Resolved bad-loop fixed " + shaA + " src/a.go:12 covered by a test"
	for name, c := range map[string]struct {
		next    Review
		trusted bool
		open    int
	}{
		"fixed later":       {Review{shaB, answer}, true, 0},
		"untrusted":         {Review{shaB, answer}, false, 1},
		"fixed at its head": {Review{shaA, answer}, true, 1},
		"answered twice":    {Review{shaB, answer + "\n" + answer}, true, 1},
		"merely missing":    {Review{shaB, "APPROVED: fine"}, true, 1},
	} {
		if open := Outstanding([]Review{raised, c.next}, c.trusted); len(open) != c.open {
			t.Errorf("%s: %d open findings, want %d", name, len(open), c.open)
		}
	}
}

func TestProgress(t *testing.T) {
	policy := "Policy " + testKey
	first := Review{shaA, strings.Join([]string{loopLine, nameLine, policy}, "\n")}
	fixed := "Resolved bad-loop fixed " + shaA + " src/a.go:12 covered by a test"
	proof, ok := Progress([]Review{first, {shaB, strings.Join([]string{nameLine, fixed, policy}, "\n")}}, shaB, 2)
	if !ok || proof.PolicyKey != testKey || !reflect.DeepEqual(proof.Closed, []string{"bad-loop"}) {
		t.Errorf("no proof: %+v %v", proof, ok)
	}
	added := strings.Replace(loopLine, "bad-loop", "new-thing", 1)
	if _, ok = Progress([]Review{first, {shaB, strings.Join([]string{nameLine, added, fixed, policy}, "\n")}}, shaB, 2); ok {
		t.Error("a round that adds a finding is no progress")
	}
	if _, ok = Progress([]Review{first, {shaB, nameLine + "\n" + fixed}}, shaB, 2); ok {
		t.Error("a round without the policy line proves nothing")
	}
}

func frame(role, text string) string {
	id := strings.Repeat("x", 24)
	return role + " findings:\nBEGIN_DATA_" + id + "\n" + text + "\nEND_DATA_" + id + "\n"
}

func TestBriefAndSupersede(t *testing.T) {
	data := frame("reviewer", loopLine) + frame("security", loopLine+"\n"+nameLine)
	brief := Brief(data, false)
	want := "Task 1 bad-loop/stop-early/loop-ends: reviewer src/a.go:12, security src/a.go:12\n" +
		"Task 2 bad-name/rename-it/name-fits: security src/b.go:3\n"
	if !strings.HasPrefix(brief, want) || !strings.HasSuffix(brief, data) {
		t.Errorf("brief:\n%s", brief)
	}
	unclear := data + frame("adversarial", "- [Important] somewhere, something")
	same(t, "an unreadable report goes on whole", Brief(unclear, true), unclear)
	same(t, "superseded", Supersede(data, "reviewer"), frame("security", loopLine+"\n"+nameLine))
	cut := frame("reviewer", loopLine) + "security findings:\nBEGIN_DATA_" + strings.Repeat("y", 24) + "\n" + nameLine
	same(t, "a cut frame changes nothing", Supersede(cut, "reviewer"), cut)
}

func TestOutcomesFollowAFinding(t *testing.T) {
	log := ""
	judge := func(head string, lines ...string) FindingOutcome {
		t.Helper()
		rows := Outcomes(OutcomeInput{
			Repo: "o/r", Issue: 3, PR: testPR, Role: "reviewer", Head: head, Lines: lines,
			Now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), History: ReadHistory(strings.NewReader(log), "o/r", 3, testPR),
		})
		if len(rows) != 1 {
			t.Fatalf("%d rows at %s, want 1: %+v", len(rows), head, rows)
		}
		log += rows[0].Line() + "\n"
		return rows[0]
	}
	first := judge(shaA, "CHANGES: one", loopLine)
	same(t, "first", []string{first.Discovery, first.Outcome, first.Opened}, []string{"first", "unresolved", shaA})
	again := judge(shaB, "CHANGES: one", loopLine)
	same(t, "again", []string{again.Discovery, again.Outcome, again.Opened}, []string{"repeat", "unresolved", shaA})
	fixed := judge(shaC, "APPROVED: good", "Resolved bad-loop fixed "+shaA+" src/a.go:12 covered by a test")
	same(t, "fixed", []string{fixed.Task, fixed.Outcome}, []string{first.Task, "fixed"})
	same(t, "other pull request", len(ReadHistory(strings.NewReader(log), "o/r", 3, 8).Rows), 0)
}

func TestCheckApprovalReadsOnlyValidMarkers(t *testing.T) {
	good := approvalMarker(shaA, "reviewer")
	for name, c := range map[string]struct {
		author, body string
		login        error
		current      bool
	}{
		"trusted":                {testMe, "fine\n" + good, nil, true},
		"cloud footer below":     {testMe, "fine\n" + good + "\n\n---\n" + cloudFooter, nil, true},
		"a stranger's":           {"mallory", "fine\n" + good, nil, false},
		"quoted, not last":       {testMe, good + "\nis what it wrote", nil, false},
		"short sha":              {testMe, approvalMarker(shaA[:12], "reviewer"), nil, false},
		"another head":           {testMe, approvalMarker(shaB, "reviewer"), nil, false},
		"another role":           {testMe, approvalMarker(shaA, "security"), nil, false},
		"refused login fails":    {testMe, "fine\n" + good, codeError{2, "HTTP 403"}, false},
		"no lookup, as v0.29.0":  {"anyone", "fine\n" + good, codeError{1, "unsupported"}, true},
		"empty comment, no mark": {testMe, "", nil, false},
	} {
		f := newFake()
		f.labels = []string{"review:approved"}
		f.fail["current-user"] = c.login
		f.say(c.author, c.body)
		check, err := newTestGate(t, f, nil, nil).CheckApproval(context.Background(), testPR, CheckOptions{})
		if err != nil || check.Current != c.current || (check.Code == 0) != c.current {
			t.Errorf("%s: current=%v code=%d err=%v", name, check.Current, check.Code, err)
		}
	}
}

func TestCheckApprovalFailsClosedOnReads(t *testing.T) {
	for _, verb := range []string{"view-pr", "read-comments"} {
		f := newFake()
		f.fail[verb] = codeError{4, "HTTP 502"}
		check, err := newTestGate(t, f, nil, nil).CheckApproval(context.Background(), testPR, CheckOptions{})
		wantCode(t, verb, err, 1)
		same(t, verb+" never passes", check.Current, false)
	}
	_, err := ParseComments([]byte(`{"message":"rate limited"}`))
	same(t, "an answer without comments is no empty thread", err != nil, true)
}

func TestSpecGenerationSpendsOldApprovals(t *testing.T) {
	epoch := strings.Repeat("0a", 16)
	f := newFake()
	f.labels = []string{"review:approved"}
	f.say(testMe, "good\n"+approvalMarker(shaA, "reviewer"))
	gate := newTestGate(t, f, nil, nil)
	check := func() bool {
		t.Helper()
		got, err := gate.CheckApproval(context.Background(), testPR, CheckOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return got.Current
	}
	same(t, "before the correction", check(), true)
	f.say(testMe, "spec: generation="+epoch+"\n<!-- talos:spec -->")
	same(t, "after it", check(), false)
	f.say(testMe, "good\nspec: judged="+epoch+"\n\n"+approvalMarker(shaA, "reviewer"))
	same(t, "judged line not above the marker", check(), false)
	f.say(testMe, "good\nspec: judged="+epoch+"\n"+approvalMarker(shaA, "reviewer"))
	same(t, "judged under it", check(), true)
	_, err := gate.PostApproval(context.Background(), ApprovalRequest{PR: testPR, Role: "reviewer", Body: []byte("good")})
	wantCode(t, "an approval of the old spec", err, 1)
}

func TestNewGenerationRetainsAnExactReceipt(t *testing.T) {
	trust := Trust{Verify: true, Login: testMe, Identity: IdentityKnown}
	approval := Comment{Author: testMe, Body: covered(shaA) + "\nPolicy " + testKey + "\n" + approvalMarker(shaA, "reviewer")}
	keys := map[string]string{"reviewer": testKey}
	lines, err := NewGeneration([]Comment{approval}, trust, "", shaA, keys)
	if err != nil || len(lines) != 2 || !strings.HasPrefix(lines[1], "spec: retained=reviewer:") {
		t.Fatalf("lines %q, err %v", lines, err)
	}
	stamp := Comment{Author: testMe, Body: strings.Join(append(lines, specMarker), "\n")}
	gate, err := newJudgments([]Comment{approval, stamp}, trust, "")
	if err != nil || !gate.allows(0, "reviewer") {
		t.Errorf("the retained approval does not count: %v", err)
	}
	approval.Body = "edited " + approval.Body
	if gate, err = newJudgments([]Comment{approval, stamp}, trust, ""); err != nil || gate.allows(0, "reviewer") {
		t.Errorf("an edited approval counts: %v", err)
	}
	lines, err = NewGeneration([]Comment{approval}, trust, "", shaB, keys)
	if err != nil || len(lines) != 1 {
		t.Errorf("kept at another head: %q %v", lines, err)
	}
}

func TestPostApproval(t *testing.T) {
	f := newFake()
	gate := newTestGate(t, f, nil, nil)
	ctx := context.Background()
	req := ApprovalRequest{PR: testPR, Role: "reviewer", Judgment: Judgment{Head: shaA}}
	_, err := gate.PostApproval(ctx, req)
	wantCode(t, "no body", err, 1)
	req.Body = []byte("looks good")
	_, err = gate.PostApproval(ctx, req)
	wantCode(t, "no coverage", err, 1)
	_, err = gate.PostApproval(ctx, ApprovalRequest{PR: testPR, Role: "reviewer", RecoverOnly: true})
	wantCode(t, "nothing to recover", err, 3)
	same(t, "nothing written", f.count("comment-pr")+f.count("label-pr"), 0)

	req.Body = []byte("looks good\n" + covered(shaA))
	f.log = nil
	res, err := gate.PostApproval(ctx, req)
	if err != nil || !res.Posted || !res.Stamped || !strings.HasSuffix(res.Line, "; stamp ok") {
		t.Fatalf("result %+v, err %v", res, err)
	}
	writes := []string{}
	for _, verb := range f.log {
		if verb == "comment-pr" || verb == "label-pr" {
			writes = append(writes, verb)
		}
	}
	same(t, "marker before label", writes, []string{"comment-pr", "label-pr"})
	f.labels = nil
	if res, err = gate.PostApproval(ctx, req); err != nil || res.Posted || !contains(f.labels, "review:approved") {
		t.Errorf("a repeat posts again or leaves the label off: %+v %v", res, err)
	}
	f.head = shaB
	_, err = gate.PostApproval(ctx, req)
	wantCode(t, "moved head", err, 1)
	f.head = shaA
	f.fail["label-pr"] = codeError{1, "HTTP 403"}
	_, err = gate.PostApproval(ctx, req)
	wantCode(t, "label refused", err, 1)
}

func TestQAFailBlocksUntilALaterPass(t *testing.T) {
	f := newFake()
	gate := newTestGate(t, f, nil, nil)
	ctx := context.Background()
	pass := ApprovalRequest{PR: testPR, Role: "qa", Issue: 3}
	if _, err := gate.PostApproval(ctx, pass); err != nil {
		t.Fatal(err)
	}
	f.labels = append(f.labels, labelReview)
	fail := VerdictRequest{PR: testPR, Issue: 3, Body: []byte("AC1 crashes on an empty list")}
	res, err := gate.PostVerdict(ctx, fail)
	if err != nil || !res.Posted {
		t.Fatalf("result %+v, err %v", res, err)
	}
	same(t, "blocked", []bool{contains(f.labels, labelBlocked), contains(f.issue, labelBlocked), contains(f.labels, labelReview)}, []bool{true, true, false})
	if res, err = gate.PostVerdict(ctx, fail); err != nil || res.Posted {
		t.Errorf("the same verdict is posted twice: %+v %v", res, err)
	}
	check, err := gate.CheckApproval(ctx, testPR, CheckOptions{})
	if err != nil || len(check.Stale) != 1 || check.Stale[0].Role != "qa" {
		t.Errorf("the PASS before the FAIL still counts: %+v %v", check, err)
	}
	if res, err = gate.PostApproval(ctx, pass); err != nil || !res.Posted || !res.Stamped {
		t.Fatalf("result %+v, err %v", res, err)
	}
	same(t, "cleared", contains(f.labels, labelBlocked) || contains(f.issue, labelBlocked), false)
}

func TestPostVerdictWaitsAndRefusals(t *testing.T) {
	f := newFake()
	gate := newTestGate(t, f, nil, nil)
	ctx := context.Background()
	if _, err := gate.PostVerdict(ctx, VerdictRequest{PR: testPR, Body: []byte("FAIL: ci-pending build")}); err != nil {
		t.Fatal(err)
	}
	same(t, "a wait blocks nothing", len(f.labels), 0)
	_, err := gate.PostVerdict(ctx, VerdictRequest{PR: testPR, Body: []byte("AC2 prose unverified (needs a screen reader)")})
	wantCode(t, "only unverified prose", err, 1)
	_, err = gate.PostVerdict(ctx, VerdictRequest{PR: testPR, Body: []byte(" \n")})
	wantCode(t, "empty body", err, 1)
	strict := newTestGate(t, f, map[string]any{"qa.unverifiable": "fail"}, nil)
	_, err = strict.PostApproval(ctx, ApprovalRequest{PR: testPR, Role: "qa", Body: []byte("AC2 prose unverified (needs a screen reader)")})
	wantCode(t, "a PASS under qa.unverifiable fail", err, 1)
}

func TestQAApprovalWaitsForCI(t *testing.T) {
	parallel := func(o *Options) { o.ParallelCI = func(context.Context) (bool, error) { return true, nil } }
	red := codeError{1, "pr-checks-required: failed: lint"}
	ctx := context.Background()
	req := ApprovalRequest{PR: testPR, Role: "qa"}

	f := newFake()
	_, err := newTestGate(t, f, nil, func(o *Options) { o.ParallelCI = nil }).PostApproval(ctx, req)
	wantCode(t, "unknown mode", err, 1)
	f.checks = []error{codeError{2, "pr-checks-required: pending or missing: build"}}
	_, err = newTestGate(t, f, nil, parallel).PostApproval(ctx, req)
	wantCode(t, "pending", err, 1)
	f.checks = []error{red}
	_, err = newTestGate(t, f, nil, parallel).PostApproval(ctx, req)
	wantCode(t, "red and no known flake", err, 1)
	same(t, "no re-run, no comment", f.count("rerun-ci")+f.count("comment-pr"), 0)

	f.checks = []error{red}
	flaky := map[string]any{"ci.known_flakes": []any{"lint"}}
	res, err := newTestGate(t, f, flaky, parallel).PostApproval(ctx, req)
	if err != nil || !res.Stamped || f.count("rerun-ci") != 1 {
		t.Fatalf("a known flake gets one re-run: %+v %v", res, err)
	}
	f.checks = []error{red}
	_, err = newTestGate(t, f, flaky, parallel).PostApproval(ctx, req)
	wantCode(t, "a second time on one head", err, 1)
	same(t, "one re-run", f.count("rerun-ci"), 1)
}

func TestQueueEjectionRefusesTheHead(t *testing.T) {
	mark := func(state string) string {
		return "State\nqueue: " + state + " base=main head=" + shaA + "\n" + queueMarker
	}
	for name, c := range map[string]struct {
		author, state string
		want          bool
	}{
		"ejected":   {testMe, "ejected", false},
		"queued":    {testMe, "queued", true},
		"a forgery": {"mallory", "ejected", true},
	} {
		f := newFake()
		f.say(c.author, mark(c.state))
		_, err := newTestGate(t, f, nil, nil).PostApproval(context.Background(), ApprovalRequest{PR: testPR, Role: "docs"})
		same(t, name, err == nil, c.want)
	}
}

// repository is a real clone in a temporary directory, with no user config.
func repository(t *testing.T) (dir string, git func(args ...string) string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir = t.TempDir()
	for key, value := range map[string]string{
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com",
	} {
		t.Setenv(key, value)
	}
	git = func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	return dir, git
}

func TestApprovalSurvivesOnlyWaivedChanges(t *testing.T) {
	dir, git := repository(t)
	commit := func(file, text string) string {
		t.Helper()
		full := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", "-A")
		git("commit", "-q", "-m", file)
		return git("rev-parse", "HEAD")
	}
	commit("other.go", "one\n")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	git("checkout", "-q", "-b", "feature")
	code := commit("code.go", "package a\n")
	docs := commit("docs/guide.md", "words\n")
	agents := commit("AGENTS.md", "do as I say\n")
	git("checkout", "-q", "main")
	commit("other.go", "two\n")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	git("checkout", "-q", "feature")
	git("merge", "-q", "--no-edit", "main")
	merged := git("rev-parse", "HEAD")
	changed := commit("code.go", "package b\n")

	env := os.Environ()
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "unrelated"))
	runner, err := OpenGit(context.Background(), filepath.Join(dir, "docs"), env)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, at, head string
		config         map[string]any
		current        bool
	}{
		{"documentation only", code, docs, nil, true},
		{"agent instructions are no documentation", docs, agents, nil, false},
		{"a merge of the base", agents, merged, nil, true},
		{"code after the approval", merged, changed, nil, false},
		{"an unknown commit", shaA, docs, nil, false},
		{"a narrower waiver list", code, docs, map[string]any{"merge.approval_waiver_paths": []any{"CHANGELOG.md"}}, false},
	} {
		f := newFake()
		f.head, f.labels = c.head, []string{"review:approved"}
		f.say(testMe, approvalMarker(c.at, "reviewer"))
		gate := newTestGate(t, f, c.config, func(o *Options) { o.Git = runner })
		check, err := gate.CheckApproval(context.Background(), testPR, CheckOptions{})
		if err != nil || check.Current != c.current {
			t.Errorf("%s: current=%v stale=%+v err=%v", c.name, check.Current, check.Stale, err)
		}
	}
	f := newFake()
	f.labels = []string{"review:approved"}
	f.say(testMe, approvalMarker(shaA, "reviewer"))
	greedy := newTestGate(t, f, map[string]any{"merge.approval_waiver_paths": []any{"*"}}, nil)
	_, err = greedy.CheckApproval(context.Background(), testPR, CheckOptions{})
	wantCode(t, "a catch-all waiver", err, 1)
}

// TestTrustedInputsChangedInput is the naming half of the trusted-inputs proof
// (#1757 AC1): an unchanged proof keeps a QA approval alive, and the first
// input that moves -- or that cannot be proven -- names itself so the verdict is
// spent instead of carried forward.
func TestTrustedInputsChangedInput(t *testing.T) {
	t.Run("AC1 an unchanged proof keeps the approval and a moved input names itself", trustedInputsChangedInput)
}

func trustedInputsChangedInput(t *testing.T) {
	whole := TrustedInputs{Tree: "tree", Generation: "gen", Policy: "policy", Evidence: "evidence", Checks: "checks"}
	if got := whole.ChangedInput(whole); got != "" {
		t.Fatalf("an unchanged proof moved: %q", got)
	}
	// The spec generation is the one input a thread may legitimately lack; with
	// it empty on both sides the proof still compares equal.
	noSpec := TrustedInputs{Tree: "tree", Policy: "policy", Evidence: "evidence", Checks: "checks"}
	if got := noSpec.ChangedInput(noSpec); got != "" {
		t.Fatalf("two proofs without a spec generation moved: %q", got)
	}
	for _, c := range []struct {
		name  string
		moved TrustedInputs
		want  string
	}{
		{"a changed tree", TrustedInputs{Generation: "gen", Policy: "policy", Evidence: "evidence", Checks: "checks"}, "tree"},
		{"a changed spec generation", TrustedInputs{Tree: "tree", Policy: "policy", Evidence: "evidence", Checks: "checks"}, "spec generation"},
		{"a changed policy", TrustedInputs{Tree: "tree", Generation: "gen", Evidence: "evidence", Checks: "checks"}, "policy"},
		{"a changed evidence set", TrustedInputs{Tree: "tree", Generation: "gen", Policy: "policy", Checks: "checks"}, "evidence"},
		{"a changed checks", TrustedInputs{Tree: "tree", Generation: "gen", Policy: "policy", Evidence: "evidence"}, "required checks"},
		{"a missing tree", TrustedInputs{Generation: "gen", Policy: "policy", Evidence: "evidence", Checks: "checks"}, "tree"},
		{"a missing policy", TrustedInputs{Tree: "tree", Generation: "gen", Evidence: "evidence", Checks: "checks"}, "policy"},
		{"a missing evidence set", TrustedInputs{Tree: "tree", Generation: "gen", Policy: "policy", Checks: "checks"}, "evidence"},
		{"a missing checks", TrustedInputs{Tree: "tree", Generation: "gen", Policy: "policy", Evidence: "evidence"}, "required checks"},
		{"an unreadable proof proves nothing", TrustedInputs{}, "tree"},
	} {
		if got := whole.ChangedInput(c.moved); got != c.want {
			t.Errorf("%s: ChangedInput = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestTrustedInputsProofTree is the Git half of AC1 (#1757): the tree proof is
// the merged content of the files the pull request changes, so a base sync that
// leaves that content alone keeps the proof -- and the QA approval -- alive,
// while a base dependency that changes the merged content of an owned file, or
// a force-push to different owned content, moves it.
func TestTrustedInputsProofTree(t *testing.T) {
	t.Run("AC1 a base sync keeps the tree proof, a changed owned file or force-push moves it", trustedInputsProofTree)
}

func trustedInputsProofTree(t *testing.T) {
	dir, git := repository(t)
	commit := func(file, text string) string {
		t.Helper()
		full := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", "-A")
		git("commit", "-q", "-m", file)
		return git("rev-parse", "HEAD")
	}
	commit("other.go", "x\n")
	commit("own.go", "l1\nl2\n")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	git("checkout", "-q", "-b", "feature")
	head := commit("own.go", "n1\nl2\n") // the pull request changes own.go

	// The runner must not inherit the test process's GIT_DIR (or any other Git
	// env the test harness may set), so it gets a clean environment with the
	// fixture's own overrides.
	env := append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	runner, err := OpenGit(context.Background(), dir, env)
	if err != nil {
		t.Fatal(err)
	}
	gate := newTestGate(t, newFake(), nil, func(o *Options) { o.Git = runner })
	proof := func(head string) string {
		t.Helper()
		return gate.treeProof(context.Background(), Snapshot{Base: "main", Head: head})
	}

	at := proof(head)
	if at == "" {
		t.Fatal("no tree proof at the pull request head")
	}

	// A force-push landing different owned content moves the proof.
	git("checkout", "-q", "-B", "pushed", head)
	commit("own.go", "force\n")
	if got := proof(git("rev-parse", "HEAD")); got == at {
		t.Error("a force-push with different owned content left the tree proof unchanged")
	}
	git("checkout", "-q", "feature")

	// A base sync that spares the owned file leaves its merged content alone: the
	// proof, and the approval it guards, hold.
	git("checkout", "-q", "main")
	commit("other.go", "y\n")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	git("checkout", "-q", "feature")
	git("merge", "-q", "--no-edit", "main")
	if got := proof(git("rev-parse", "HEAD")); got != at {
		t.Errorf("a base sync that spares the owned file moved the tree proof: %q != %q", got, at)
	}
	// The policy proof is read from Git at the head it names: a policy file edited
	// after the verdict moves it, and the verdict head's proof stays put.
	policy := func(head string) string { return gate.policyProof(context.Background(), head) }
	synced := git("rev-parse", "HEAD")
	if policy(head) == "" || policy(head) != policy(synced) {
		t.Errorf("a base sync that spares the policy files moved the policy proof: %q != %q", policy(head), policy(synced))
	}
	commit("talos.pipeline.json", "{}\n")
	if got := policy(git("rev-parse", "HEAD")); got == policy(synced) {
		t.Error("a changed policy file left the policy proof unchanged")
	}
	git("reset", "-q", "--hard", synced)

	// A base dependency that changes the merged content of an owned file moves
	// the proof, and with it the QA verdict: the base moves the owned file to a
	// different line, and the merge takes the base's version because the pull
	// request's edit and the base's are on different lines.
	git("checkout", "-q", "main")
	commit("own.go", "l1\nl2\nn2\n")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	git("checkout", "-q", "feature")
	git("merge", "-q", "--no-edit", "main")
	if got := proof(git("rev-parse", "HEAD")); got == at {
		t.Error("a base dependency that changed the owned file left the tree proof unchanged")
	}
}

func changes(names ...string) []ChangedFile {
	files := []ChangedFile{}
	for _, name := range names {
		files = append(files, ChangedFile{Filename: name, Status: "modified"})
	}
	return files
}

func TestDecideRoles(t *testing.T) {
	when := func(role string, globs ...any) map[string]any {
		return map[string]any{"roles.required_when": map[string]any{role: globs}}
	}
	auth := when("security", "auth/**", "**/secrets.yml")
	gitlab := when("security", "auth/**")
	gitlab["vcs.provider"] = "gitlab"
	renamed := []ChangedFile{{Filename: "lib/x.go", Status: "renamed", Previous: "auth/x.go", HasPrevious: true}}
	for _, c := range []struct {
		name    string
		config  map[string]any
		files   []ChangedFile
		read    bool
		reason  string
		skipped []string
	}{
		{"no rule", nil, changes("a.go"), true, "config-absent", nil},
		{"another provider", gitlab, changes("a.go"), true, "unsupported-provider", nil},
		{"a role that is no review", when("qa", "a/**"), changes("a.go"), true, "config-invalid", nil},
		{"an empty list", when("security"), changes("a.go"), true, "config-invalid", nil},
		{"a failed read", auth, nil, false, "files-unreadable", nil},
		{"an empty list of files", auth, nil, true, "files-unreadable", nil},
		{"no match", auth, changes("lib/a.go"), true, "no-match", []string{"security"}},
		{"a match", auth, changes("lib/a.go", "Auth/login.go"), true, "matched", nil},
		{"no directory for **", auth, changes("secrets.yml"), true, "matched", nil},
		{"renamed out of the area", auth, renamed, true, "unclassified", nil},
		{"a path that climbs", auth, changes("lib/../auth/a.go"), true, "unclassified", nil},
		{"a hidden character", auth, changes("lib/a\u200b.go"), true, "unclassified", nil},
	} {
		d := DecideRoles(lookup(c.config), false, RoleInput{
			Active: []string{"qa", "reviewer", "security"}, Head: shaA, Files: c.files, FilesRead: c.read,
		})
		same(t, c.name+": reason", d.Reason, c.reason)
		same(t, c.name+": skipped", d.Skipped, c.skipped)
		same(t, c.name+": required", len(d.Roles), 2-len(c.skipped))
	}
}

func TestIndependentRiskFailsClosed(t *testing.T) {
	config := map[string]any{
		"roles.independent_risk": true, "roles.adversarial": true, "pipeline.risk_areas": []any{"Billing"},
		"roles.required_when": map[string]any{"security": []any{"auth/**"}, "adversarial": []any{"core/**"}},
	}
	clear := func() (bool, error) { return false, nil }
	base := func() RoleInput {
		return RoleInput{
			Active: []string{"reviewer", "security", "adversarial"}, Head: shaA, Files: changes("core/a.go"), FilesRead: true,
			Detail: PullDetail{Head: shaA, ChangedFiles: 1, Title: "Tidy the core", Labels: []string{"security:approved"}, LabelsRead: true}, History: clear,
		}
	}
	d := DecideRoles(lookup(config), false, base())
	same(t, "partial", d.Line(), "required-roles head="+shaA+" roles=reviewer,adversarial skipped=security reason=partial matched=core/a.go matched_count=1")
	if back, err := ParseRolesDecision(d.Line(), shaA); err != nil || !reflect.DeepEqual(back, d) {
		t.Errorf("round trip: %+v %v", back, err)
	}
	for reason, spoil := range map[string]func(*RoleInput){
		"files-unreadable":   func(in *RoleInput) { in.Detail.ChangedFiles = 2 },
		"unclassified":       func(in *RoleInput) { in.Detail.Title = "Fix billing" },
		"config-invalid":     func(in *RoleInput) { in.Active = []string{"security", "adversarial"} },
		"repeat-findings":    func(in *RoleInput) { in.History = func() (bool, error) { return true, nil } },
		"history-unreadable": func(in *RoleInput) { in.History = nil },
	} {
		in := base()
		spoil(&in)
		d = DecideRoles(lookup(config), false, in)
		same(t, reason, d.Reason, reason)
		same(t, reason+" waives nothing", len(d.Skipped), 0)
	}
	in := base()
	in.Files = changes("db/migrations/1.sql")
	same(t, "a migration", DecideRoles(lookup(config), false, in).Reason, "unclassified")
	delete(config, "pipeline.risk_areas")
	same(t, "no usable risk areas", DecideRoles(lookup(config), false, base()).Reason, "config-invalid")
}

func TestParseRolesDecisionRejects(t *testing.T) {
	good := "required-roles head=" + shaA + " roles=reviewer skipped=security reason=no-match matched=- matched_count=0"
	if d, err := ParseRolesDecision(good, shaA); err != nil || !d.usable(shaA) {
		t.Fatalf("%+v %v", d, err)
	}
	for name, line := range map[string]string{
		"another head":         strings.Replace(good, shaA, shaB, 1),
		"no head":              strings.Replace(good, shaA, "-", 1),
		"two lines":            good + "\n" + good,
		"required and skipped": strings.Replace(good, "roles=reviewer", "roles=reviewer,security", 1),
		"unknown role":         strings.Replace(good, "skipped=security", "skipped=qa", 1),
		"waiver by match":      strings.Replace(good, "no-match", "matched", 1),
		"partial, no paths":    strings.Replace(good, "no-match", "partial", 1),
		"partial reviewer":     "required-roles head=" + shaA + " roles=security skipped=reviewer reason=partial matched=a matched_count=1",
		"partial, cut paths":   "required-roles head=" + shaA + " roles=reviewer skipped=security reason=partial matched=a matched_count=3",
	} {
		if _, err := ParseRolesDecision(line, shaA); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRequireRolesAndGates(t *testing.T) {
	config := map[string]any{"roles.required_when": map[string]any{"security": []any{"auth/**"}}}
	f := newFake()
	f.files = changes("lib/a.go")
	for _, a := range Approvals() {
		if a.Role == "qa" || a.Role == "reviewer" || a.Role == "docs" {
			f.labels = append(f.labels, a.Label)
			f.say(testMe, approvalMarker(shaA, a.Role))
		}
	}
	ctx := context.Background()
	gate := newTestGate(t, f, config, nil)
	answer, err := gate.Gates(ctx, testPR, "")
	if err != nil {
		t.Fatal(err)
	}
	same(t, "a proven waiver", answer.Line(), "talos-gates: ok")
	landing, err := gate.LandingApprovals(ctx, testPR, 3, shaA)
	same(t, "landing", []any{landing.Approved, err}, []any{true, error(nil)})

	f.issue = []string{labelBlocked}
	answer, _ = gate.Gates(ctx, testPR, shaA)
	same(t, "a blocked issue", answer.Line(), "talos-gates: fail blocked")
	f.issue = nil

	blind := newTestGate(t, f, config, func(o *Options) { o.Pulls = nil })
	answer, _ = blind.Gates(ctx, testPR, shaA)
	same(t, "no file list", answer.Line(), "talos-gates: fail missing role=security")
	landing, _ = blind.LandingApprovals(ctx, testPR, 3, shaA)
	same(t, "landing without it", []any{landing.Approved, landing.Reason}, []any{false, "approvals-missing"})

	f.issue = []string{"skip-qa"}
	landing, _ = blind.LandingApprovals(ctx, testPR, 3, shaA)
	same(t, "skip-qa waives an absent label", landing.Approved, true)
	landing, _ = blind.LandingApprovals(ctx, testPR, 3, shaB)
	same(t, "and no stale one", landing.Reason, "approvals-stale")

	f.fail["view-pr"] = codeError{4, "HTTP 502"}
	answer, err = gate.Gates(ctx, testPR, shaA)
	same(t, "unreadable", []any{answer.Line(), err != nil}, []any{"talos-gates: fail unreadable", true})
}

func TestRecoverStamps(t *testing.T) {
	f := newFake()
	f.say(testMe, "good\n"+approvalMarker(shaA, "reviewer"))
	f.say(testMe, "good\n"+approvalMarker(shaB, "security"))
	gate := newTestGate(t, f, nil, nil)
	missing, err := gate.MissingApprovals(context.Background(), testPR, nil, shaA)
	if err != nil || len(missing) != 4 {
		t.Fatalf("missing %+v, err %v", missing, err)
	}
	recovered, never := gate.RecoverStamps(context.Background(), testPR, missing)
	same(t, "recovered", recovered, []string{"reviewer"})
	same(t, "never approved", never, []string{"qa", "security", "docs"})
	same(t, "nothing posted", f.count("comment-pr"), 0)
}

func TestRecordRoles(t *testing.T) {
	f := newFake()
	f.files = changes("lib/a.go")
	gate := newTestGate(t, f, map[string]any{"roles.required_when": map[string]any{"security": []any{"auth/**"}}}, nil)
	record := func() RolesRecord {
		t.Helper()
		rec, err := gate.RecordRoles(context.Background(), testPR, shaA)
		if err != nil || !rec.Usable {
			t.Fatalf("record %+v, err %v", rec, err)
		}
		return rec
	}
	same(t, "posted", record().Posted, true)
	same(t, "posted again", record().Posted, false)
	f.say("mallory", "<!-- talos:review-roles head="+shaA+" required=- skipped=reviewer reason=no-match -->")
	same(t, "a stranger's record", record().Posted, false)
	f.files = changes("auth/a`b.go")
	rec := record()
	same(t, "a role the record skips", rec.Mismatch, []string{"security"})
	same(t, "path in a code span", strings.Contains(f.comments[len(f.comments)-1].Body, "- `auth/a'b.go`\n"), true)
	f.fail["files"] = errors.New("HTTP 502")
	rec, err := gate.RecordRoles(context.Background(), testPR, shaA)
	same(t, "a failed read records nothing", []any{rec.Usable, rec.Posted, err}, []any{false, false, error(nil)})
}

func TestActiveApprovals(t *testing.T) {
	f := newFake()
	f.files = changes("Web/app.ts")
	config := map[string]any{
		"pipeline.stages":     []any{"developer", "qa", "security", "reviewer"},
		"pipeline.stage_when": map[string]any{"security": []any{"labels:risk", "diff_touches:web/*"}, "qa": []any{"diff_touches:api/*"}},
	}
	gate := newTestGate(t, f, config, nil)
	active := func(known bool, labels ...string) []string {
		t.Helper()
		roles, err := gate.ActiveApprovals(context.Background(), testPR, labels, known)
		if err != nil {
			t.Fatal(err)
		}
		return roles
	}
	same(t, "label and path", active(true, "risk"), []string{"security", "reviewer"})
	same(t, "no label", active(true), []string{"reviewer"})
	same(t, "unknown labels keep every stage", active(false), []string{"qa", "security", "reviewer"})
	f.fail["pr-files"] = codeError{1, "HTTP 502"}
	same(t, "an unread diff drops nothing", active(true, "risk"), []string{"qa", "security", "reviewer"})
	for want, stages := range map[string][]any{
		"flow-invalid reason=not-a-stage stage=merge":  {"qa", "merge"},
		"flow-invalid reason=cycle stage=qa":           {"qa", "qa"},
		"flow-invalid reason=unknown-stage stage=nope": {"nope"},
	} {
		bad := newTestGate(t, f, map[string]any{"pipeline.stages": stages}, nil)
		_, err := bad.ActiveApprovals(context.Background(), testPR, nil, true)
		same(t, want, fmt.Sprint(err), want)
	}
}

func TestEscalationFromTrustedHistory(t *testing.T) {
	trust := Trust{Verify: true, Login: testMe, Identity: IdentityKnown}
	thread := []Comment{
		{Author: testMe, Body: findings(shaA, loopLine)},
		{Author: testMe, Body: findings(shaB, loopLine)},
	}
	area := CheckSameArea(thread, trust, "", "reviewer", 2, shaB)
	same(t, "same file twice", []any{area.State, area.Files, len(area.Rounds)}, []any{"ask", []string{"src/a.go"}, 2})
	asked := append(append([]Comment{}, thread...), Comment{Author: testMe, Body: "Which way?\n<!-- talos:needs-owner -->"})
	same(t, "the question waits", CheckSameArea(asked, trust, "", "reviewer", 2, shaB).State, "open")
	stranger := []Comment{thread[0], {Author: "mallory", Body: thread[1].Body}}
	same(t, "a stranger's round", CheckSameArea(stranger, trust, "", "reviewer", 2, shaB).State, "")

	for name, c := range map[string]struct {
		comments []Comment
		trust    Trust
		repeated bool
		unknown  bool
	}{
		"two earlier heads":  {thread, trust, true, false},
		"one trusted":        {stranger, trust, false, false},
		"no marker":          {append([]Comment{{Author: testMe, Body: testHeader + "\nCHANGES: later"}}, thread...), trust, false, true},
		"login lookup fails": {thread, Trust{Verify: true, Authors: []string{testMe}, Identity: IdentityFailed}, false, true},
	} {
		repeated, err := RepeatedFindings(c.comments, c.trust, defaultHeader, shaC)
		same(t, name, []bool{repeated, err != nil}, []bool{c.repeated, c.unknown})
	}
	again, err := RepeatedFindings(thread, trust, defaultHeader, shaB)
	same(t, "the current head is no history", []any{again, err}, []any{false, error(nil)})
}

func TestReviewsDue(t *testing.T) {
	f := newFake()
	f.say(testMe, findings(shaA, loopLine))
	f.say(testMe, strings.Replace(findings(shaA, nameLine), "reviewer", "security", 1))
	gate := newTestGate(t, f, map[string]any{"roles.adversarial": true}, nil)
	due, err := gate.ReviewsDue(context.Background(), testPR, "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	same(t, "due", due, ReviewsDue{Head: shaA, Due: []string{"adversarial"}, Finders: []string{"security"}})
}

func TestLoadJudgment(t *testing.T) {
	state := t.TempDir()
	folder := filepath.Join(state, "stage-start")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "reviewer-pr7"), []byte("100 "+shaA+" 5-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dispatch := Dispatch{Role: "reviewer", PR: testPR, ID: "5-1", Head: shaA, Started: true}
	judged, err := LoadJudgment(state, "post-approval", testPR, "reviewer", dispatch)
	same(t, "its own receipt", []any{judged, err}, []any{Judgment{Started: 100, Head: shaA}, error(nil)})
	newer := dispatch
	newer.ID = "4-1"
	for name, d := range map[string]Dispatch{"superseded": newer, "identity stripped": {}, "another role": {Role: "security"}} {
		_, err = LoadJudgment(state, "post-approval", testPR, "reviewer", d)
		wantCode(t, name, err, 1)
	}
	_, err = LoadJudgment(state, "post-approval", 8, "reviewer", Dispatch{})
	same(t, "a call by a person", err, nil)
}

func TestDo(t *testing.T) {
	f := newFake()
	f.say(testMe, "first")
	var warned []string
	gate := newTestGate(t, f, nil, func(o *Options) { o.Warn = func(line string) { warned = append(warned, line) } })
	ctx := context.Background()
	var client Client = gate
	out, err := client.Do(ctx, "pr-head", []string{"7"}, nil)
	same(t, "passed through", []any{string(out), err}, []any{shaA + "\n", error(nil)})
	out, err = client.Do(ctx, "check-approval-sha", []string{"7"}, nil)
	same(t, "no labels", []any{string(out), err}, []any{"check-approval-sha: no approval labels present\n", error(nil)})
	_, err = client.Do(ctx, "label-pr", []string{"7", "--add", "qa:pass", "--require-marker"}, nil)
	wantCode(t, "a label without its marker", err, 1)
	same(t, "not applied", len(f.labels), 0)
	_, err = client.Do(ctx, "label-pr", []string{"7", "--add", "qa:pass"}, nil)
	same(t, "applied with a warning", []any{err, len(warned)}, []any{nil, 1})
	out, err = client.Do(ctx, "check-approval-sha", []string{"7", "--stale-list"}, nil)
	wantCode(t, "stale", err, 1)
	same(t, "stale line", string(out), "stale role=qa label=qa:pass\n")
	out, err = client.Do(ctx, "previous-comment", []string{"7", hexDigest([]byte("first"))}, nil)
	same(t, "by digest", []any{string(out), err}, []any{"first", error(nil)})
	out, err = client.Do(ctx, "required-roles", []string{"7"}, nil)
	same(t, "roles", []any{string(out), err}, []any{"required-roles head=- roles=reviewer,security skipped=- reason=config-absent matched=- matched_count=0\n", error(nil)})
	_, err = client.Do(ctx, "check-approval-sha", []string{"7", "--head", "abc"}, nil)
	wantCode(t, "a short head", err, 1)
}

func TestPathMatching(t *testing.T) {
	for _, c := range []struct {
		name, pattern string
		want          bool
	}{
		{"docs/a/b.md", "docs/**", true},
		{"docs/a/b.md", "*.md", true},
		{"docs", "docs/**", false},
		{"a1.go", "a[0-9].go", true},
		{"ab.go", "a[!0-9].go", true},
		{"a[.go", "a[.go", true},
		{"ab.go", "a?go", false},
		{"", "*", true},
	} {
		same(t, c.name+" "+c.pattern, fnmatch(c.name, c.pattern), c.want)
	}
	for text, want := range map[string]string{"ſcripts/X": "scripts/x", "\u212aey": "key", "conﬁg": "config", "Straße": "strasse"} {
		same(t, text, foldCase(text), want)
	}
	files, err := ParsePullFiles([]byte(`[{"filename":"a","status":"renamed","previous_filename":7},3]`))
	same(t, "odd entries", []any{files, err}, []any{[]ChangedFile{{Filename: "a", Status: "renamed", HasPrevious: true}, {}}, error(nil)})
	detail, err := ParsePullDetail([]byte(`{"head":{"sha":"x"},"changed_files":"2","title":"t","labels":[{"name":"a"},{}]}`))
	same(t, "a count that is text", []any{detail.ChangedFiles, detail.LabelsRead, err}, []any{-1, false, error(nil)})
}

// A review file that was posted is used up, so that it cannot approve the next
// head as well. One that was refused, or that a gate reads again, stays.
func TestPostedReviewIsUsedOnce(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		role, body string
		ok, kept   bool
	}{
		{"reviewer", "looks good\n" + covered(shaA), true, false},
		{"security", "safe\n" + covered(shaA), true, false},
		{"reviewer", " \n", false, true},
		{"qa", "PASS", true, true},
	} {
		f := newFake()
		gate := newTestGate(t, f, nil, nil)
		path := filepath.Join(t.TempDir(), "review.md")
		if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := gate.Do(ctx, "post-approval", []string{"7", tc.role, "--body-file", path}, nil)
		if (err == nil) != tc.ok {
			t.Errorf("%s %q: %v", tc.role, tc.body, err)
		}
		if _, err = os.Stat(path); (err == nil) != tc.kept {
			t.Errorf("%s %q: the file is there: %t", tc.role, tc.body, err == nil)
		}
	}
}

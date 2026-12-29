package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The fixtures are a bare local origin, a seed clone that plays the developers and
// the other machine, and a checkout for the queue. The provider and the Lander are
// in memory. Nothing here reaches a network, an account or a project command.

const (
	shaA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type verbError struct {
	code int
	text string
}

func (e verbError) Error() string { return e.text }
func (e verbError) ExitCode() int { return e.code }

type fakePR struct {
	number, issue int
	branch        string
	labels        []string
	issueLabels   []string
	files         string
	body          string
	closed        bool
	commit        string
}

type fixture struct {
	t      *testing.T
	origin string
	seed   string
	work   string
	config map[string]any
	prs    []*fakePR
	calls  []string
	now    time.Time
	events []StageEvent
	// checks judges a candidate; the default is green.
	checks func(sha string) (int, string)
	// answer overrides one verb; handled is false to go on with the default.
	answer func(verb string, args []string) (out string, err error, handled bool)
	// before runs ahead of a landing, outcome replaces its answer.
	before  func(req LandRequest)
	outcome func(req LandRequest) *LandResult
	landed  []LandRequest
	// settling is the lock Recover was called with.
	settling BaseLock
	opt      Options
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	f := &fixture{
		t: t, origin: filepath.Join(root, "origin.git"), seed: filepath.Join(root, "seed"), work: filepath.Join(root, "work"),
		now: time.Unix(1790000000, 0),
		config: map[string]any{
			"base_branch": "main", "vcs.provider": "github", "merge.queue": "talos", "merge.queue_batch": 3,
			"merge.queue_timeout_s": 300, "merge.queue_retry": 0, "merge.method": "squash",
		},
	}
	gitIn(t, root, "init", "-q", "--bare", f.origin)
	gitIn(t, f.origin, "symbolic-ref", "HEAD", "refs/heads/main")
	gitIn(t, root, "init", "-q", f.seed)
	gitIn(t, f.seed, "symbolic-ref", "HEAD", "refs/heads/main")
	f.write("base.txt", "base\n")
	f.write("CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n- old entry\n")
	f.commit("base")
	gitIn(t, f.seed, "remote", "add", "origin", f.origin)
	gitIn(t, f.seed, "push", "-q", "origin", "main")
	gitIn(t, root, "clone", "-q", f.origin, f.work)
	return f
}

func (f *fixture) write(name, text string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.seed, name), []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) commit(message string) {
	f.t.Helper()
	gitIn(f.t, f.seed, "add", "-A")
	gitIn(f.t, f.seed, "commit", "-q", "-m", message)
}

// pr queues one pull request that writes text to name, eligible in call order.
func (f *fixture) pr(number int, name, text string) *fakePR {
	f.t.Helper()
	p := &fakePR{number: number, issue: number + 30, branch: fmt.Sprintf("feat/issue-%d-q", number+30)}
	gitIn(f.t, f.seed, "checkout", "-q", "-B", p.branch, "main")
	f.write(name, text)
	f.commit(fmt.Sprintf("pr%d", number))
	gitIn(f.t, f.seed, "push", "-q", "-f", "origin", p.branch)
	gitIn(f.t, f.seed, "checkout", "-q", "main")
	p.body = marked(queuedBody("main", f.head(p), fmt.Sprintf("2026-11-01T00:00:%02dZ", len(f.prs)), "queued.", 0, 0))
	f.prs = append(f.prs, p)
	return p
}

func (f *fixture) mainCommit(name, text string) {
	f.t.Helper()
	gitIn(f.t, f.seed, "checkout", "-q", "main")
	f.write(name, text)
	f.commit("main " + name)
	gitIn(f.t, f.seed, "push", "-q", "origin", "main")
}

func (f *fixture) head(p *fakePR) string {
	return gitIn(f.t, f.origin, "rev-parse", "refs/heads/"+p.branch)
}

func (f *fixture) find(number string) *fakePR {
	for _, p := range f.prs {
		if strconv.Itoa(p.number) == number {
			return p
		}
	}
	return nil
}

func marked(body string) string { return strings.TrimRight(body, "\n") + "\n\n" + queueMark }

func labelsJSON(names []string) string {
	type label struct {
		Name string `json:"name"`
	}
	list := []label{}
	for _, n := range names {
		list = append(list, label{n})
	}
	b, _ := json.Marshal(list)
	return string(b)
}

func (f *fixture) Do(ctx context.Context, verb string, args []string, stdin []byte) ([]byte, error) {
	f.calls = append(f.calls, strings.Join(append([]string{verb}, args...), " "))
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.answer != nil {
		if out, err, handled := f.answer(verb, args); handled {
			return []byte(out), err
		}
	}
	var p *fakePR
	if len(args) > 0 {
		p = f.find(args[0])
	}
	switch verb {
	case "current-user":
		return []byte("owner\n"), nil
	case "list-prs":
		list := []map[string]any{}
		for _, p := range f.prs {
			if !p.closed {
				list = append(list, map[string]any{"number": p.number, "baseRefName": "main", "headRefName": p.branch, "isCrossRepository": false})
			}
		}
		return json.Marshal(list)
	case "pr-head":
		return []byte(f.head(p) + "\n"), nil
	case "read-comments":
		comments := []map[string]any{}
		if p.body != "" {
			comments = append(comments, map[string]any{"author": map[string]any{"login": "owner"}, "body": p.body})
		}
		return json.Marshal(map[string]any{"comments": comments})
	case "upsert-pr-comment":
		p.body = marked(string(stdin))
		return []byte("upserted pr=" + args[0] + " comment=updated\n"), nil
	case "view-pr":
		return []byte(fmt.Sprintf(`{"number": %d, "headRefName": %q, "baseRefName": "main", "labels": %s}`, p.number, p.branch, labelsJSON(p.labels))), nil
	case "view-issue":
		for _, p := range f.prs {
			if strconv.Itoa(p.issue) == args[0] {
				return []byte(`{"labels": ` + labelsJSON(p.issueLabels) + `}`), nil
			}
		}
	case "pr-files":
		return []byte(p.files), nil
	case "base-protection":
		return []byte("open\n"), nil
	case "forbidden-files-patterns":
		return []byte(".github/workflows/*\n*.pem\n"), nil
	case "ref-checks-required":
		code, out := 0, "unit\tpass\t1m\thttps://ci.example/1\n"
		if f.checks != nil {
			code, out = f.checks(args[0])
		}
		if code != 0 {
			return []byte(out), verbError{code, "exit " + strconv.Itoa(code)}
		}
		return []byte(out), nil
	case "check-approval-sha", "label-pr", "comment-pr", "cancel-ref-runs", "rerun-ci":
		return nil, nil
	case "ci-failure-excerpt":
		return []byte("ci-failure-excerpt: unavailable (test)\n"), nil
	case "pr-merge-commit":
		if p.commit != "" {
			return []byte(p.commit + "\n"), nil
		}
	}
	return nil, verbError{1, "no answer for " + verb}
}

func (f *fixture) Recover(_ context.Context, _ string, lock BaseLock) (Recovered, error) {
	f.settling = lock
	return Recovered{}, nil
}

// Land squashes the head onto origin's main, as a provider does.
func (f *fixture) Land(_ context.Context, req LandRequest) LandResult {
	if f.before != nil {
		f.before(req)
	}
	f.landed = append(f.landed, req)
	if f.outcome != nil {
		if res := f.outcome(req); res != nil {
			return *res
		}
	}
	if at := gitIn(f.t, f.origin, "rev-parse", "main"); at != req.BaseSHA {
		return LandResult{Outcome: LandRefused}
	}
	p := f.find(strconv.Itoa(req.PR))
	gitIn(f.t, f.seed, "fetch", "-q", "origin")
	gitIn(f.t, f.seed, "checkout", "-q", "main")
	gitIn(f.t, f.seed, "reset", "-q", "--hard", "origin/main")
	gitIn(f.t, f.seed, "merge", "-q", "--squash", req.Head)
	gitIn(f.t, f.seed, "commit", "-q", "--allow-empty", "-m", fmt.Sprintf("squash #%d", req.PR))
	gitIn(f.t, f.seed, "push", "-q", "origin", "main")
	p.commit, p.closed = gitIn(f.t, f.seed, "rev-parse", "HEAD"), true
	return LandResult{Outcome: LandLanded, Commit: p.commit}
}

func (f *fixture) queue() *Queue {
	f.t.Helper()
	opt := f.opt
	opt.Dir, opt.Client, opt.Lander = f.work, f, f
	opt.Lookup = func(key string) (any, bool) { v, ok := f.config[key]; return v, ok }
	opt.Stage = func(_ context.Context, e StageEvent) error { f.events = append(f.events, e); return nil }
	q, err := New(opt)
	if err != nil {
		f.t.Fatal(err)
	}
	q.now = func() time.Time { return f.now }
	q.sleep = func(ctx context.Context, d time.Duration) error { f.now = f.now.Add(d); return ctx.Err() }
	return q
}

func (f *fixture) run() Result {
	f.t.Helper()
	res, err := f.queue().Run(context.Background())
	if err != nil {
		f.t.Fatalf("Run: %v", err)
	}
	f.clean()
	return res
}

// clean checks that a call left nothing behind.
func (f *fixture) clean() {
	f.t.Helper()
	if left := gitIn(f.t, f.origin, "for-each-ref", "--format=%(refname)", "refs/heads/talos/"); left != "" {
		f.t.Errorf("candidate branches left on origin: %s", left)
	}
	if n := strings.Count(gitIn(f.t, f.work, "worktree", "list"), "\n"); n != 0 {
		f.t.Errorf("%d worktrees left", n)
	}
	if _, err := os.Stat(filepath.Join(f.work, ".git", "talos-queue-main.lock.d")); !errors.Is(err, os.ErrNotExist) {
		f.t.Errorf("the base lock is left: %v", err)
	}
}

func (f *fixture) count(prefix string) int {
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *fixture) originHas(rev, path string) bool {
	cmd := exec.Command("git", "cat-file", "-e", rev+":"+path)
	cmd.Dir = f.origin
	return cmd.Run() == nil
}

func (f *fixture) lockRef() string {
	return gitIn(f.t, f.origin, "for-each-ref", "--format=%(objectname)", "refs/talos/queue-lock/main")
}

// plantLock is another machine's lock on origin.
func (f *fixture) plantLock(message string) string {
	f.t.Helper()
	tree := gitIn(f.t, f.seed, "hash-object", "-t", "tree", "-w", os.DevNull)
	sha := gitIn(f.t, f.seed, "commit-tree", tree, "-m", message)
	gitIn(f.t, f.seed, "push", "-q", "-f", "origin", sha+":refs/talos/queue-lock/main")
	return sha
}

func hasLine(res Result, want string) bool {
	for _, l := range res.Lines {
		if l == want {
			return true
		}
	}
	return false
}

func wantLines(t *testing.T, res Result, want ...string) {
	t.Helper()
	for _, w := range want {
		if !hasLine(res, w) {
			t.Errorf("no line %q in:\n%s", w, res.Output())
		}
	}
}

func wantPRs(t *testing.T, what string, got []int, want ...int) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func red(name string) string { return name + "\tfail\t1m\thttps://ci.example/77\n" }

// ── markers and text ────────────────────────────────────────────────────────

func commentsJSON(t *testing.T, comments ...map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"comments": comments})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func comment(login, body, updated string) map[string]any {
	c := map[string]any{"author": map[string]any{"login": login}, "body": body}
	if updated != "" {
		c["updatedAt"] = updated
	}
	return c
}

func TestParseMarker(t *testing.T) {
	queued := func(head, extra string) string {
		return "x\n\nqueue: base=main head=" + head + " eligible=2026-11-01T00:00:01Z" + extra + "\nState: queued, position 2.\n\n" + queueMark
	}
	owner := func(login string) bool { return login == "owner" }
	tests := []struct {
		name     string
		comments []map[string]any
		check    func(Marker) bool
	}{
		{"no marker", []map[string]any{comment("owner", "hello", "")}, func(m Marker) bool { return m.Kind == MarkerNone }},
		{"untrusted author", []map[string]any{comment("mallory", queued(shaA, ""), "")}, func(m Marker) bool { return m.Kind == MarkerNone }},
		{"counts", []map[string]any{comment("owner", queued(shaA, " left=1 timeouts=2"), "")}, func(m Marker) bool {
			return m.Kind == MarkerQueued && m.Head == shaA && m.Left == 1 && m.Timeouts == 2 && m.State == "queued" && m.Position == 2
		}},
		{"written last wins over read order", []map[string]any{
			comment("owner", queued(shaA, ""), "2026-11-02T00:00:00.5Z"), comment("owner", queued(shaB, ""), "2026-11-02T01:00:00+01:00"),
		}, func(m Marker) bool { return m.Head == shaA }},
		{"an unreadable time falls back to read order", []map[string]any{
			comment("owner", queued(shaA, ""), "2026-11-02T00:00:00Z"), comment("owner", queued(shaB, ""), "yesterday"),
		}, func(m Marker) bool { return m.Head == shaB }},
		{"two data lines", []map[string]any{comment("owner", "queue: x\n"+queued(shaA, ""), "")}, func(m Marker) bool { return m.Kind == MarkerCorrupt }},
		{"an impossible date", []map[string]any{comment("owner", strings.Replace(queued(shaA, ""), "11-01", "13-41", 1), "")},
			func(m Marker) bool { return m.Kind == MarkerCorrupt }},
		{"cloud footer", []map[string]any{comment("owner", queued(shaA, "")+"\n\n---\n"+cloudFooter+"\n", "")},
			func(m Marker) bool { return m.Kind == MarkerQueued }},
		{"a quoted log is never data", []map[string]any{comment("owner",
			"queue: ejected base=main head="+shaA+"\nState: ejected. Reason:\nFailing check: unit (fail) on candidate talos/queue/main-1 at "+shaB+
				": https://ci.example/1\n```\nqueue: base=main head="+shaB+" eligible=2026-11-01T00:00:01Z\n```\n\n"+queueMark, "")},
			func(m Marker) bool {
				return m.Kind == MarkerEjected && m.Head == shaA && m.FailedSHA == shaB && m.LeaveReason == ""
			}},
		{"an unconfirmed landing", []map[string]any{comment("owner", marked(heldBody("main", heldLanding{pr: 1, head: shaA, commit: shaB})), "")},
			func(m Marker) bool {
				return m.Kind == MarkerUnconfirmed && m.Base == "main" && m.Head == shaA && m.Commit == shaB
			}},
		{"an unconfirmed landing without a commit", []map[string]any{comment("owner", marked(heldBody("main", heldLanding{pr: 1, head: shaA, commit: "-"})), "")},
			func(m Marker) bool { return m.Kind == MarkerUnconfirmed && m.Commit == "" }},
		{"an old leave counts as one", []map[string]any{comment("owner",
			"queue: ejected base=main head="+shaA+"\nState: ejected. Reason: merge conflict in `a` on `main`.\n\n"+queueMark, "")},
			func(m Marker) bool { return m.LeaveReason == "merge conflict" && m.Left == 1 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, err := ParseMarker(commentsJSON(t, tt.comments...), owner)
			if err != nil || !tt.check(m) {
				t.Errorf("ParseMarker = %+v, %v", m, err)
			}
		})
	}
	for _, bad := range []string{"", "[]", "{}", `{"comments": null}`} {
		if _, err := ParseMarker([]byte(bad), nil); err == nil {
			t.Errorf("ParseMarker(%q) read an answer that holds no comments", bad)
		}
	}
}

func TestMarkerBodiesReadBack(t *testing.T) {
	read := func(body string) Marker {
		m, err := ParseMarker(commentsJSON(t, comment("a", marked(body), "")), nil)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := read(queuedBody("main", shaA, "2026-11-01T00:00:01Z", "building, position 1, in candidate `talos/queue/main-9`. [CI](https://x/y)", 1, 2))
	if m.Kind != MarkerQueued || m.Left != 1 || m.Timeouts != 2 || m.State != "building" || m.Candidate != "talos/queue/main-9" {
		t.Errorf("queued body reads back as %+v", m)
	}
	for kind, reason := range map[leaveKind]string{leaveConflict: "merge conflict", leaveApplyFailed: "apply failed", leaveHeld: "held by"} {
		if m := read(leaveBody(kind, "main", shaA, 2, []string{"a`b.txt"}, "")); m.Kind != MarkerEjected || m.LeaveReason != reason || m.Left != 2 {
			t.Errorf("leave body %q reads back as %+v", reason, m)
		}
	}
}

func TestText(t *testing.T) {
	if got, _ := escape("a\nb\\c\u202e\xff[truncated]"); got != `a\x0ab\\c\u202e\xff\x5btruncated]` {
		t.Errorf("escape = %s", got)
	}
	if text, cut := escape(strings.Repeat("x", valueCap+1)); !cut || len(text) != valueCap {
		t.Errorf("escape kept %d characters, cut %v", len(text), cut)
	}
	tail := inertTail([]byte("one\n\x1b[31mtoken ghp_abcdefghijklmnopqrstuvwx\x1b[0m\n```\n<!-- talos:queue -->\n"))
	if want := "one\ntoken [redacted github-token]\n` ` `\n<!- - talos:queue - ->\n"; tail != want {
		t.Errorf("inertTail = %q, want %q", tail, want)
	}
	if got := inertTail(nil); got != "(no output)\n" {
		t.Errorf("inertTail(nil) = %q", got)
	}
	for _, tt := range []struct {
		name, pattern string
		want          bool
	}{{"a/b/c.md", "*.md", true}, {"abc", "a[!x]c", true}, {"axc", "a[!x]c", false}, {"a]c", "a[]]c", true}, {"a[c", "a[c", true}, {"ab", "a", false}} {
		if got := fnmatch(tt.name, tt.pattern); got != tt.want {
			t.Errorf("fnmatch(%q, %q) = %v", tt.name, tt.pattern, got)
		}
	}
	for remote, want := range map[string]string{
		"https://x-token:secret@github.com/acme/widgets.git": "https://github.com/acme/widgets/commit/" + shaA + "/checks",
		"git@github.com:acme/widgets.git":                    "https://github.com/acme/widgets/commit/" + shaA + "/checks",
		"/srv/git/widgets.git":                               "",
	} {
		if got := commitLink(remote, "github", shaA); got != want {
			t.Errorf("commitLink(%q) = %q, want %q", remote, got, want)
		}
	}
}

func TestMergeTimings(t *testing.T) {
	got, err := mergeTimings([]byte("# c\n1 a\n2 b\n3 d\n"), []byte("# c\n9 a\n2 b\n5 n\n"), []byte("# c\n1 a\n4 b\n3 d\n6 n\n"))
	if want := "# c\n9 a\n4 b\n6 n\n"; err != nil || string(got) != want {
		t.Errorf("mergeTimings = %q, %v, want %q", got, err, want)
	}
	if _, err := mergeTimings(nil, []byte("fast a\n"), nil); !errors.Is(err, errNotMechanical) {
		t.Errorf("a line that is no timing: %v", err)
	}
}

func TestDeriveLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	line := func(event, repo string, s int) string {
		return fmt.Sprintf(`{"event":%q,"repo":%q,"duration_s":%d}`+"\n", event, repo, s)
	}
	write := func(text string) {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var log strings.Builder
	for i := 1; i <= 10; i++ {
		log.WriteString(line("queue_batch_pass", "a/b", i*100) + line("queue_batch_pass", "other/repo", 9000) + "not json\n")
	}
	write(log.String() + line("queue_batch_pass", "a/b", 5))
	if got := deriveLimit(path, "a/b", 2); got != 1800 {
		t.Errorf("p90 limit = %d, want 1800", got)
	}
	write(log.String() + line("queue_batch_timeout", "a/b", 1800))
	if got := deriveLimit(path, "a/b", 2); got != 3600 {
		t.Errorf("limit after a timeout = %d, want 3600", got)
	}
	if got := deriveLimit(path+".none", "a/b", 2); got != 3600 {
		t.Errorf("limit without a log = %d, want 3600", got)
	}
}

// ── enqueue ─────────────────────────────────────────────────────────────────

func TestEnqueueMarker(t *testing.T) {
	f := newFixture(t)
	f.pr(11, "a11.txt", "x\n")
	p := f.pr(12, "a12.txt", "x\n")
	p.body = ""
	req := EnqueueRequest{PR: 12, Issue: 42, Head: f.head(p)}
	enqueue := func() Result {
		t.Helper()
		res, err := f.queue().Enqueue(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := enqueue(); res.Output() != "verdict=wait\nreason=queued\n" {
		t.Errorf("enqueue = %q", res.Output())
	}
	if !strings.Contains(p.body, "State: queued, position 2.") || len(f.events) != 1 || f.events[0].CI != "pr" {
		t.Errorf("marker %q, events %+v", p.body, f.events)
	}
	writes := f.count("upsert-pr-comment")
	if res := enqueue(); res.Reason != "queued" || f.count("upsert-pr-comment") != writes {
		t.Errorf("the same head was written again: %q", res.Output())
	}
	p.body = marked(leaveBody(leaveConflict, "main", req.Head, 1, nil, ""))
	if res := enqueue(); res.Reason != "queued" || !strings.Contains(p.body, " left=1\n") {
		t.Errorf("after one leave: %q, marker %q", res.Output(), p.body)
	}
	p.body = marked(leaveBody(leaveConflict, "main", req.Head, 2, nil, ""))
	if res := enqueue(); res.Verdict != "block" || res.Reason != "queue-left-twice" || f.count("label-pr 12 --add pipeline:blocked") != 1 {
		t.Errorf("after two leaves: %q", res.Output())
	}
	p.body = marked("queue: ejected base=main head=" + req.Head + "\nState: ejected. Reason:\nFailing check: x")
	if res := enqueue(); res.Verdict != "redispatch" || res.Reason != "queue-ejected" {
		t.Errorf("after an eject: %q", res.Output())
	}
	// A write that names no result is not a queued pull request.
	p.body, f.events = "", nil
	f.answer = func(verb string, _ []string) (string, error, bool) {
		return "[dry-run] nothing was written", nil, verb == "upsert-pr-comment"
	}
	if res := enqueue(); res.Reason != "queue-state-unverified" || len(f.events) != 0 {
		t.Errorf("an unconfirmed write: %q, events %v", res.Output(), f.events)
	}
}

func TestEnqueueProviderNeedsProof(t *testing.T) {
	tests := []struct {
		out      string
		err      error
		verdict  string
		reason   string
		dispatch Dispatch
	}{
		{"Queued PR #12\n", nil, "wait", "provider-queued", DispatchConfirmed},
		{"PR #12 already queued\n", nil, "wait", "provider-queued", DispatchConfirmed},
		{"PR #12 merged by the merge train\n", nil, "wait", "provider-queued", DispatchConfirmed},
		{"Queued PR #13\n", nil, "wait", "enqueue-failed", DispatchUnconfirmed},
		{"[dry-run] POST graphql\n", nil, "wait", "enqueue-failed", DispatchUnconfirmed},
		{"", errors.New("connection reset"), "wait", "enqueue-failed", DispatchUnconfirmed},
		{"", verbError{1, "refused"}, "wait", "enqueue-failed", DispatchUnconfirmed},
		{"", verbError{2, "unsupported"}, "block", "merge-queue-unsupported", DispatchRejected},
		{"", verbError{3, "no queue"}, "block", "merge-queue-disabled", DispatchRejected},
		{"", verbError{4, "dropped"}, "wait", "provider-dropped", DispatchRejected},
	}
	for _, tt := range tests {
		f := &fixture{t: t, config: map[string]any{"merge.queue": "native", "vcs.provider": "gitlab", "base_branch": "main"}}
		f.answer = func(verb string, args []string) (string, error, bool) {
			if got := strings.Join(args, " "); verb != "enqueue-pr" || got != "12 --sha "+shaA {
				t.Errorf("%s %s", verb, got)
			}
			return tt.out, tt.err, true
		}
		res, err := f.queue().Enqueue(context.Background(), EnqueueRequest{PR: 12, Issue: 42, Head: shaA})
		if err != nil || res.Verdict != tt.verdict || res.Reason != tt.reason || res.Dispatch != tt.dispatch {
			t.Errorf("%q, %v: %+v, %v", tt.out, tt.err, res, err)
		}
	}
}

func TestMode(t *testing.T) {
	for _, tt := range []struct {
		queue, provider string
		want            Mode
		fallback        string
	}{
		{"off", "github", ModeOff, ""}, {"talos", "gitlab", ModeTalos, ""}, {"github", "github-api", ModeProvider, ""},
		{"github", "gitlab", ModeUnsupported, ""}, {"native", "gitlab", ModeProvider, ""}, {"native", "azure", ModeTalos, "azure"},
	} {
		f := &fixture{t: t, config: map[string]any{"merge.queue": tt.queue, "vcs.provider": tt.provider}}
		if mode, fallback := f.queue().Mode(); mode != tt.want || fallback != tt.fallback {
			t.Errorf("%s on %s = %s, %q", tt.queue, tt.provider, mode, fallback)
		}
	}
}

// ── passes ──────────────────────────────────────────────────────────────────

func TestRunLandsTheTestedTreeInOrder(t *testing.T) {
	for _, method := range []string{"squash", "merge", "rebase"} {
		t.Run(method, func(t *testing.T) {
			f := newFixture(t)
			f.config["merge.method"] = method
			for n := 11; n <= 14; n++ {
				f.pr(n, fmt.Sprintf("a%d.txt", n), "x\n")
			}
			tested := map[string]string{}
			f.checks = func(sha string) (int, string) {
				tested[sha] = gitIn(t, f.origin, "rev-parse", sha+"^{tree}")
				return 0, ""
			}
			res := f.run()
			wantPRs(t, "merged", res.Merged, 11, 12, 13, 14)
			if res.Verdict != "merged" || len(tested) != 2 {
				t.Errorf("%d candidates:\n%s", len(tested), res.Output())
			}
			if got := tested[f.landed[2].CandidateSHA]; got != f.landed[2].Tree {
				t.Errorf("the last member of the first candidate lands tree %s, CI saw %s", f.landed[2].Tree, got)
			}
			if got := gitIn(t, f.origin, "rev-parse", "main^{tree}"); got != tested[f.landed[3].CandidateSHA] {
				t.Errorf("main holds %s, which no candidate had", got)
			}
			if f.landed[1].BaseSHA != f.prs[0].commit {
				t.Errorf("PR 12 landed on %s, not on PR 11's merge commit", f.landed[1].BaseSHA)
			}
		})
	}
}

func TestRunOffAndEmpty(t *testing.T) {
	f := newFixture(t)
	if res := f.run(); res.Output() != "verdict=empty\n" || res.ExitCode != 0 {
		t.Errorf("an empty queue: %q", res.Output())
	}
	f.config["merge.queue"], f.calls = "github", nil
	if res := f.run(); res.Output() != "verdict=off\n" || len(f.calls) != 0 {
		t.Errorf("another queue: %q, calls %v", res.Output(), f.calls)
	}
}

func TestRunRefusesConfiguration(t *testing.T) {
	for key, v := range map[string]any{
		"merge.queue_batch": 0, "merge.queue_retry": 4, "merge.queue_parallel": "01", "merge.queue_timeout_s": 29,
		"merge.queue_lock": "elsewhere", "merge.method": "octopus", "merge.queue_branch_prefix": "--upload-pack=x/", "merge.queue_precheck": "make check",
	} {
		f := newFixture(t)
		f.pr(11, "a.txt", "x\n")
		f.config[key] = v
		if res := f.run(); res.Output() != "stop reason=config-unreadable\n" || res.ExitCode != 1 || len(f.landed) != 0 {
			t.Errorf("%s=%v: %q", key, v, res.Output())
		}
	}
}

func TestRedCandidateIsBisected(t *testing.T) {
	f := newFixture(t)
	for n := 11; n <= 13; n++ {
		f.pr(n, fmt.Sprintf("a%d.txt", n), "x\n")
	}
	f.checks = func(sha string) (int, string) {
		if f.originHas(sha, "a12.txt") {
			return 1, "lint\tpass\t1m\tu\n" + red("unit")
		}
		return 0, ""
	}
	res := f.run()
	wantPRs(t, "ejected", res.Ejected, 12)
	wantPRs(t, "merged", res.Merged, 11, 13)
	m, err := f.queue().ReadMarker(context.Background(), 12)
	if err != nil || m.Kind != MarkerEjected || m.Head != f.head(f.prs[1]) || !isSHA(m.FailedSHA) {
		t.Errorf("the culprit's marker = %+v, %v", m, err)
	}
	if !strings.Contains(f.prs[1].body, "Failing check: unit (fail) on candidate talos/queue/main-") ||
		!strings.Contains(f.prs[1].body, "https://ci.example/77") {
		t.Errorf("the comment does not name the check: %s", f.prs[1].body)
	}
}

func TestCandidateReRuns(t *testing.T) {
	f := newFixture(t)
	f.pr(11, "a.txt", "x\n")
	f.config["ci.known_flakes"], f.config["merge.queue_retry"] = []string{"e2e"}, 1
	reads := 0
	f.checks = func(string) (int, string) {
		if reads++; reads <= 2 {
			return 1, red("e2e")
		}
		return 0, ""
	}
	res := f.run()
	wantPRs(t, "merged", res.Merged, 11)
	sha := f.landed[0].CandidateSHA
	wantLines(t, res, "flake_rerun="+sha+" checks=e2e", "rerun=1 sha="+sha)
	if got := f.count("rerun-ci --sha " + sha); got != 2 {
		t.Errorf("%d re-runs, want the flake's own and one retry", got)
	}
}

func TestChecksThatNeverAnswer(t *testing.T) {
	tests := []struct {
		name   string
		checks func(read int) int
		reason string
		reads  int
	}{
		{"pending to the limit", func(int) int { return 2 }, "candidate-timeout", 10},
		{"three failed reads in a row", func(int) int { return 3 }, "checks-unverified", 3},
		{"failed reads that alternate", func(n int) int { return 2 + n%2 }, "candidate-timeout", 10},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.pr(11, "a.txt", "x\n")
			reads := 0
			f.checks = func(string) (int, string) { reads++; return tt.checks(reads), "" }
			res := f.run()
			if res.Verdict != "wait" || res.Reason != tt.reason || reads != tt.reads || len(f.landed) != 0 || len(res.Ejected) != 0 {
				t.Errorf("%d reads:\n%s", reads, res.Output())
			}
		})
	}
}

func TestThirdTimeoutAloneEjects(t *testing.T) {
	f := newFixture(t)
	p := f.pr(11, "a.txt", "x\n")
	f.pr(12, "b.txt", "x\n")
	p.body = marked(queuedBody("main", f.head(p), "2026-11-01T00:00:00Z", "queued.", 0, 2))
	f.checks = func(sha string) (int, string) {
		if f.originHas(sha, "a.txt") {
			return 2, ""
		}
		return 0, ""
	}
	res := f.run()
	wantLines(t, res, "solo=11")
	wantPRs(t, "ejected", res.Ejected, 11)
	wantPRs(t, "merged", res.Merged, 12)
	if m, _ := f.queue().ReadMarker(context.Background(), 11); m.Failure != "timeout" {
		t.Errorf("marker = %+v", m)
	}
}

func TestMovedHeadsNeverLand(t *testing.T) {
	f := newFixture(t)
	f.pr(11, "a11.txt", "x\n")
	p := f.pr(12, "a12.txt", "x\n")
	f.before = func(req LandRequest) {
		if req.PR == 11 {
			gitIn(t, f.seed, "push", "-q", "-f", "origin", "main:refs/heads/"+p.branch)
		}
	}
	res := f.run()
	wantPRs(t, "merged", res.Merged, 11)
	wantLines(t, res, "reason=head-moved", "pr=12")
	if len(f.landed) != 1 {
		t.Errorf("landings: %+v", f.landed)
	}
}

func TestStaleCandidateIsCutAgain(t *testing.T) {
	f := newFixture(t)
	f.pr(11, "a.txt", "x\n")
	reads := 0
	f.checks = func(string) (int, string) {
		if reads++; reads == 1 {
			f.mainCommit("moved.txt", "x\n")
			return 2, ""
		}
		return 0, ""
	}
	res := f.run()
	wantPRs(t, "merged", res.Merged, 11)
	stale := regexp.MustCompile(`(?m)^stale=talos/queue/main-[0-9]+$`)
	if !stale.MatchString(res.Output()) || f.landed[0].BaseSHA != gitIn(t, f.seed, "rev-parse", "main~1") {
		t.Errorf("the candidate was not cut on the moved base:\n%s", res.Output())
	}
}

func TestConflictLeavesTheQueue(t *testing.T) {
	f := newFixture(t)
	f.pr(11, "base.txt", "pr11\n")
	f.pr(12, "a12.txt", "x\n")
	f.mainCommit("base.txt", "main\n")
	res := f.run()
	wantLines(t, res, "conflict=11 action=developer")
	wantPRs(t, "merged", res.Merged, 12)
	if !strings.Contains(f.prs[0].body, "merge conflict in `base.txt` on `main`") || !strings.Contains(f.prs[0].body, "left=1") {
		t.Errorf("marker: %s", f.prs[0].body)
	}
}

func TestConflictWithABatchPeerIsOnlySkipped(t *testing.T) {
	f := newFixture(t)
	f.pr(11, "shared.txt", "one\n")
	f.pr(12, "shared.txt", "two\n")
	f.checks = func(sha string) (int, string) {
		if gitIn(t, f.origin, "show", sha+":shared.txt") == "one" {
			return 1, red("unit")
		}
		return 0, ""
	}
	res := f.run()
	wantLines(t, res, "skipped=12 reason=batch-conflict")
	wantPRs(t, "ejected", res.Ejected, 11)
	wantPRs(t, "merged", res.Merged, 12)
}

func TestUnionMembersAreSyncedToTheTestedTree(t *testing.T) {
	f := newFixture(t)
	entry := func(line string) string {
		return "# Changelog\n\n## [Unreleased]\n" + line + "\n- old entry\n"
	}
	f.pr(11, "CHANGELOG.md", entry("- pr11 entry"))
	p := f.pr(12, "CHANGELOG.md", entry("- pr12 entry"))
	old := f.head(p)
	res := f.run()
	wantPRs(t, "merged", res.Merged, 11, 12)
	if f.landed[1].Head == old || f.landed[1].Head != f.head(p) {
		t.Errorf("PR 12 landed at %s: queued at %s, synced to %s", f.landed[1].Head, old, f.head(p))
	}
	if got := gitIn(t, f.origin, "rev-parse", "main^{tree}"); got != f.landed[1].Tree {
		t.Errorf("main holds %s, CI tested %s", got, f.landed[1].Tree)
	}
	log := gitIn(t, f.origin, "show", "main:CHANGELOG.md")
	if !strings.Contains(log, "- pr11 entry") || !strings.Contains(log, "- pr12 entry") {
		t.Errorf("an entry was lost:\n%s", log)
	}
}

func TestGeneratedFilesComeFromTheCaller(t *testing.T) {
	f := newFixture(t)
	f.config["merge.generated_paths"], f.config["merge.generate_command"] = []string{"gen.txt"}, "make gen"
	f.mainCommit("gen.txt", "base\n")
	f.pr(11, "gen.txt", "one\n")
	f.pr(12, "gen.txt", "two\n")
	stray := false
	f.opt.Generate = func(_ context.Context, req GenerateRequest) error {
		if req.Command != "make gen" {
			t.Errorf("command = %q", req.Command)
		}
		if stray {
			return os.WriteFile(filepath.Join(req.Dir, "stray.txt"), []byte("x\n"), 0o644)
		}
		return os.WriteFile(filepath.Join(req.Dir, "gen.txt"), []byte("one and two\n"), 0o644)
	}
	res := f.run()
	wantLines(t, res, "regenerated=12")
	wantPRs(t, "merged", res.Merged, 11, 12)
	if got := gitIn(t, f.origin, "show", "main:gen.txt"); got != "one and two" {
		t.Errorf("main's gen.txt = %q", got)
	}
	stray = true
	f.pr(13, "gen.txt", "three\n")
	f.pr(14, "gen.txt", "four\n")
	res = f.run()
	wantLines(t, res, "conflict=14 action=generate-failed")
	wantPRs(t, "merged", res.Merged, 13)
}

func TestHoldsAndUnreadableLabels(t *testing.T) {
	f := newFixture(t)
	f.pr(11, "a11.txt", "x\n").issueLabels = []string{"pipeline:needs-owner"}
	f.pr(12, "a12.txt", "x\n")
	f.pr(13, "a13.txt", "x\n")
	f.answer = func(verb string, args []string) (string, error, bool) {
		if verb == "view-pr" && args[0] == "12" {
			return "", verbError{1, "no labels"}, true
		}
		return "", nil, false
	}
	queued := f.prs[1].body
	res := f.run()
	wantLines(t, res, "left=11 reason=needs-owner", "skipped=12 reason=labels-unreadable")
	wantPRs(t, "merged", res.Merged, 13)
	if !strings.Contains(f.prs[0].body, "held by `pipeline:needs-owner`") || !strings.Contains(f.prs[0].body, "left=0") {
		t.Errorf("the held marker: %s", f.prs[0].body)
	}
	if a, b := queuedLineRE.FindString(strings.Split(queued, "\n")[2]), strings.Split(f.prs[1].body, "\n")[2]; a != b {
		t.Errorf("the unreadable one lost its place: %q", b)
	}
}

func TestApprovalsAreJudgedAtTheLandingHead(t *testing.T) {
	for _, tt := range []struct {
		out    string
		err    error
		reason string
	}{
		{"missing role=qa label=qa:pass\n", verbError{1, "missing"}, "approvals-missing"},
		{"stale role=qa label=qa:pass\n", verbError{1, "stale"}, "approvals-stale"},
		{"", verbError{2, "cannot be read"}, "approvals-unverified"},
	} {
		f := newFixture(t)
		p := f.pr(11, "a.txt", "x\n")
		f.answer = func(verb string, args []string) (string, error, bool) {
			if verb == "check-approval-sha" && !strings.Contains(strings.Join(args, " "), "--head "+f.head(p)) {
				t.Errorf("not bound to the head: %v", args)
			}
			return tt.out, tt.err, verb == "check-approval-sha"
		}
		if res := f.run(); res.Reason != tt.reason || len(f.landed) != 0 {
			t.Errorf("%q: %s", tt.out, res.Output())
		}
	}
}

func TestLandOutcomesStayApart(t *testing.T) {
	for _, tt := range []struct {
		res   LandResult
		lines []string
	}{
		{LandResult{}, []string{"verdict=block", "reason=merge-failed", "pr=11", "warn reason=landing-unverified pr=11"}},
		{LandResult{Outcome: LandRefused}, []string{"verdict=wait", "reason=queue-state-unverified", "pr=11"}},
		{LandResult{Outcome: LandRefused, Reason: "base-moved"},
			[]string{"verdict=wait", "reason=queue-state-unverified", "pr=11", "warn reason=base-moved pr=11"}},
		{LandResult{Outcome: LandRefused, Reason: "base-unverified"},
			[]string{"verdict=wait", "reason=queue-state-unverified", "pr=11", "warn reason=base-unverified pr=11"}},
		{LandResult{Outcome: LandRateLimited, RetryAfter: 90 * time.Second}, []string{"verdict=wait", "reason=rate-limited", "retry_after_s=90"}},
		{LandResult{Outcome: LandHeld, Reason: "batch-members-unreadable"},
			[]string{"verdict=wait", "reason=queue-state-unverified", "warn reason=batch-members-unreadable issue=41"}},
		// Said to have landed, at a commit that is not on the base.
		{LandResult{Outcome: LandLanded, Commit: shaB}, []string{"verdict=block", "reason=merge-failed", "warn reason=landing-unverified pr=11"}},
	} {
		f := newFixture(t)
		f.pr(11, "a11.txt", "x\n")
		f.pr(12, "a12.txt", "x\n")
		f.outcome = func(LandRequest) *LandResult { return &tt.res }
		res := f.run()
		wantLines(t, res, tt.lines...)
		if len(f.landed) != 1 {
			t.Errorf("%s: %d landings were sent", tt.res.Outcome, len(f.landed))
		}
		wantPRs(t, "merged", res.Merged)
		if tt.res.Outcome == LandUnknown || tt.res.Outcome == LandLanded {
			wantPRs(t, "unconfirmed", res.Unconfirmed, 11)
		} else {
			wantPRs(t, "unconfirmed", res.Unconfirmed)
		}
	}
}

// saysMerged finds any claim that a pull request merged.
func (f *fixture) saysMerged(res Result, p *fakePR) bool {
	for _, e := range f.events {
		if e.Event == "queue_merge" && e.PR == p.number {
			return true
		}
	}
	return hasLine(res, fmt.Sprintf("merged=%d issue=%d", p.number, p.issue)) || strings.Contains(p.body, "State: merged") ||
		strings.Contains(p.body, "Merged into")
}

func (f *fixture) sent(pr int) int {
	n := 0
	for _, req := range f.landed {
		if req.PR == pr {
			n++
		}
	}
	return n
}

func TestUnprovenLandingIsNeitherMergedNorLandedAgain(t *testing.T) {
	f := newFixture(t)
	p := f.pr(11, "a11.txt", "x\n")
	other := f.pr(12, "a12.txt", "x\n")
	f.outcome = func(req LandRequest) *LandResult {
		if req.PR == 11 {
			return &LandResult{Outcome: LandLanded, Commit: shaB}
		}
		return nil
	}
	res := f.run()
	wantPRs(t, "merged", res.Merged)
	wantPRs(t, "unconfirmed", res.Unconfirmed, 11)
	wantLines(t, res, "verdict=block", "reason=merge-failed", "warn reason=landing-unverified pr=11")
	if f.saysMerged(res, p) || !strings.Contains(p.body, "queue: unconfirmed base=main head="+f.head(p)+" commit="+shaB+"\n") {
		t.Errorf("lines:\n%s\nevents: %+v\ncomment: %s", res.Output(), f.events, p.body)
	}

	// The next call leaves it out and lands the other one.
	res = f.run()
	wantLines(t, res, "skipped=11 reason=landing-unverified")
	wantPRs(t, "merged", res.Merged, 12)
	if f.sent(11) != 1 || f.saysMerged(res, p) || !f.saysMerged(res, other) {
		t.Errorf("PR 11 was sent %d times:\n%s", f.sent(11), res.Output())
	}
	if res = f.run(); res.Verdict != "wait" || res.Reason != "queue-state-unverified" || f.sent(11) != 1 {
		t.Errorf("only the unproven one is left: %q", res.Output())
	}

	// The gate does not queue the same head again, until a person removes the comment.
	enqueue := func() Result {
		t.Helper()
		res, err := f.queue().Enqueue(context.Background(), EnqueueRequest{PR: 11, Issue: p.issue, Head: f.head(p)})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	before := p.body
	if res := enqueue(); res.Reason != "queue-state-unverified" || p.body != before {
		t.Errorf("enqueue of an unproven landing: %q", res.Output())
	}
	p.body = ""
	if res := enqueue(); res.Reason != "queued" || !strings.Contains(p.body, "State: queued") {
		t.Errorf("enqueue after the comment is gone: %q", res.Output())
	}
}

func TestUnprovenLandingIsHeldWithoutItsComment(t *testing.T) {
	f := newFixture(t)
	p := f.pr(11, "a11.txt", "x\n")
	file := filepath.Join(f.work, ".git", "talos", "queue-unconfirmed-main")
	down := false
	f.before = func(LandRequest) { down = true }
	f.outcome = func(LandRequest) *LandResult { return &LandResult{Outcome: LandLanded, Commit: shaB} }
	f.answer = func(verb string, _ []string) (string, error, bool) {
		return "", verbError{1, "down"}, down && verb == "upsert-pr-comment"
	}
	res := f.run()
	wantLines(t, res, "warn reason=queue-comment-failed pr=11")
	wantPRs(t, "unconfirmed", res.Unconfirmed, 11)
	if text := readLockText(file); text != "11 "+f.head(p)+" "+shaB {
		t.Errorf("the record holds %q", text)
	}
	// Its comment still queues it, and it is held all the same.
	if m, err := f.queue().ReadMarker(context.Background(), 11); err != nil || m.Kind != MarkerQueued {
		t.Errorf("marker = %+v, %v", m, err)
	}
	res = f.run()
	wantLines(t, res, "skipped=11 reason=landing-unverified", "reason=queue-state-unverified")
	if res, err := f.queue().Enqueue(context.Background(), EnqueueRequest{PR: 11, Issue: p.issue, Head: f.head(p)}); err != nil || res.Reason != "queue-state-unverified" {
		t.Errorf("enqueue: %q, %v", res.Output(), err)
	}
	down = false
	f.run()
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) || !strings.Contains(p.body, "State: unconfirmed.") {
		t.Errorf("the comment was not written later: %v, %s", err, p.body)
	}
	// Lines that cannot be read hold everything on the base.
	f.pr(12, "a12.txt", "x\n")
	if err := os.WriteFile(file, []byte("11\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if res = f.run(); res.Reason != "queue-state-unverified" || len(f.landed) != 1 {
		t.Errorf("an unreadable record: %q, %d landings", res.Output(), len(f.landed))
	}
}

func TestForbiddenPatternsFromTheCaller(t *testing.T) {
	tests := []struct {
		name     string
		patterns []string
		err      error
		line     string
		merged   []int
	}{
		{"readable", []string{"*.pem"}, nil, "verdict=merged", []int{11}},
		{"covers the union path", []string{"changelog.md"}, nil, "conflict=11 action=developer", nil},
		{"none", nil, nil, "conflict=11 action=unverified", nil},
		{"an error", []string{"*.pem"}, errors.New("config is broken"), "conflict=11 action=unverified", nil},
		{"two lines in one", []string{"*.pem\n*.key"}, nil, "conflict=11 action=unverified", nil},
		{"a pattern that cannot be read", []string{"*.pem", "[z-a]"}, nil, "conflict=11 action=unverified", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.opt.ForbiddenPatterns = func(context.Context) ([]string, error) { return tt.patterns, tt.err }
			f.pr(11, "CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n- pr11 entry\n- old entry\n")
			f.mainCommit("CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n- main entry\n- old entry\n")
			res := f.run()
			wantLines(t, res, tt.line)
			wantPRs(t, "merged", res.Merged, tt.merged...)
			if f.count("forbidden-files-patterns") != 0 {
				t.Error("the provider was asked too")
			}
		})
	}
	// Without the callback a provider that refuses the verb leaves nothing mechanical.
	f := newFixture(t)
	f.pr(11, "CHANGELOG.md", "one\n")
	f.mainCommit("CHANGELOG.md", "two\n")
	f.answer = func(verb string, _ []string) (string, error, bool) {
		return "", verbError{2, "unsupported"}, verb == "forbidden-files-patterns"
	}
	res := f.run()
	wantLines(t, res, "conflict=11 action=unverified")
	wantPRs(t, "merged", res.Merged)
}

func TestSpeculativeCandidateIsTakenOver(t *testing.T) {
	f := newFixture(t)
	f.config["merge.queue_batch"], f.config["merge.queue_parallel"] = 1, 2
	for n := 11; n <= 13; n++ {
		f.pr(n, fmt.Sprintf("a%d.txt", n), "x\n")
	}
	var branches string
	f.checks = func(string) (int, string) {
		if branches == "" {
			branches = gitIn(t, f.origin, "for-each-ref", "--format=%(objectname)", "refs/heads/talos/")
		}
		return 0, ""
	}
	res := f.run()
	wantPRs(t, "merged", res.Merged, 11, 12, 13)
	shas := strings.Fields(branches)
	if len(shas) != 2 || f.landed[1].CandidateSHA != shas[1] {
		t.Errorf("candidates at the first read: %v, PR 12 landed from %s", shas, f.landed[1].CandidateSHA)
	}
}

func TestRedDropsWhatWasBuiltOnIt(t *testing.T) {
	f := newFixture(t)
	f.config["merge.queue_batch"], f.config["merge.queue_parallel"] = 1, 2
	f.pr(11, "a11.txt", "x\n")
	f.pr(12, "a12.txt", "x\n")
	f.checks = func(sha string) (int, string) {
		if f.originHas(sha, "a11.txt") {
			return 1, red("unit")
		}
		return 0, ""
	}
	res := f.run()
	wantPRs(t, "ejected", res.Ejected, 11)
	wantPRs(t, "merged", res.Merged, 12)
	if f.count("cancel-ref-runs") < 2 {
		t.Errorf("the dropped candidates' runs were not cancelled: %v", f.calls)
	}
}

func TestPrecheckBlamesTheShortestFailingPrefix(t *testing.T) {
	f := newFixture(t)
	f.config["merge.queue_precheck"] = "make check"
	for n := 11; n <= 13; n++ {
		f.pr(n, fmt.Sprintf("a%d.txt", n), "x\n")
	}
	f.opt.Precheck = func(_ context.Context, req PrecheckRequest) (PrecheckResult, error) {
		if _, err := os.Stat(filepath.Join(req.Dir, "a12.txt")); err == nil {
			return PrecheckResult{ExitCode: 3, Output: []byte("a12 is broken\n")}, nil
		}
		return PrecheckResult{}, nil
	}
	res := f.run()
	wantLines(t, res, "precheck=fail prs=11,12,13 exit=3")
	wantPRs(t, "ejected", res.Ejected, 12)
	wantPRs(t, "merged", res.Merged, 11, 13)
	if !strings.Contains(f.prs[1].body, "(exit 3) on the local cut of #11,#12\n") || !strings.Contains(f.prs[1].body, "a12 is broken") {
		t.Errorf("marker: %s", f.prs[1].body)
	}
}

// ── ends and locks ──────────────────────────────────────────────────────────

func TestStopRequestAndCancelLeaveNothing(t *testing.T) {
	f := newFixture(t)
	f.config["merge.queue_lock"] = "remote"
	f.pr(11, "a.txt", "x\n")
	f.checks = func(string) (int, string) {
		stop := filepath.Join(f.work, ".git", "talos", "run.stop")
		if err := os.WriteFile(stop, []byte("9000000000000000000\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return 2, ""
	}
	res := f.run()
	if res.Reason != "stop-requested" || len(f.landed) != 0 || f.lockRef() != "" {
		t.Errorf("a stop request: %q, lock %q", res.Output(), f.lockRef())
	}

	f = newFixture(t)
	f.config["merge.queue_lock"], f.config["merge.queue_parallel"], f.config["merge.queue_batch"] = "remote", 2, 1
	f.pr(11, "a.txt", "x\n")
	f.pr(12, "b.txt", "x\n")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.checks = func(string) (int, string) { cancel(); return 2, "" }
	if _, err := f.queue().Run(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled call returned %v", err)
	}
	f.clean()
	if f.lockRef() != "" || len(f.landed) != 0 {
		t.Errorf("lock %q, landings %v", f.lockRef(), f.landed)
	}
}

// callerLock is a base lock of the caller's own type.
type callerLock struct {
	*FileLock
	released int
}

func (l *callerLock) Release() {
	l.released++
	l.FileLock.Release()
}

func TestCallerSuppliesTheBaseLock(t *testing.T) {
	var lock *callerLock
	setup := func(resource func(LockRequest) string) *fixture {
		f := newFixture(t)
		f.pr(11, "a.txt", "x\n")
		lock = nil
		f.opt.AcquireBase = func(ctx context.Context, req LockRequest) (BaseLock, bool, error) {
			own, ok := acquireLock(ctx, resource(req), 0)
			if !ok {
				return nil, false, nil
			}
			lock = &callerLock{FileLock: own}
			return lock, true, nil
		}
		return f
	}
	asked := func(req LockRequest) string { return strings.TrimSuffix(req.Path, ".lock.d") }

	f := setup(asked)
	res := f.run()
	wantPRs(t, "merged", res.Merged, 11)
	if got, ok := f.landed[0].Lock.(*callerLock); !ok || got != lock || f.settling != BaseLock(lock) || lock.released != 1 {
		t.Errorf("the Lander got %T, Recover %T, released %d times", f.landed[0].Lock, f.settling, lock.released)
	}
	if want := filepath.Join("work", ".git", "talos-queue-main.lock.d"); !strings.HasSuffix(lock.Path(), want) {
		t.Errorf("the lock was asked for at %s", lock.Path())
	}

	// The queue's own lock and the caller's keep each other out.
	f = setup(asked)
	held, ok := acquireLock(context.Background(), filepath.Join(f.work, ".git", "talos-queue-main"), 0)
	if !ok {
		t.Fatal("no lock")
	}
	res, err := f.queue().Run(context.Background())
	if err != nil || res.Reason != "queue-busy" || len(f.landed) != 0 || !held.Held() {
		t.Errorf("a busy base: %q, %v", res.Output(), err)
	}
	held.Release()

	// A lock in another place protects nothing, and is given back.
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	f = setup(func(LockRequest) string { return elsewhere })
	if res = f.run(); res.Reason != "queue-busy" || len(f.landed) != 0 || lock.released != 1 {
		t.Errorf("a lock elsewhere: %q", res.Output())
	}

	f = setup(asked)
	f.opt.AcquireBase = func(context.Context, LockRequest) (BaseLock, bool, error) {
		return nil, false, errors.New("no state directory")
	}
	if res = f.run(); res.Reason != "queue-busy" || len(f.landed) != 0 {
		t.Errorf("a lock that failed: %q", res.Output())
	}

	// A lock that changes hands during the wait ends the pass and stays the other's.
	f = setup(asked)
	f.checks = func(string) (int, string) {
		if err := os.WriteFile(filepath.Join(lock.Path(), "pid"), []byte("1:other\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return 2, ""
	}
	res, err = f.queue().Run(context.Background())
	if err != nil || res.Reason != "queue-lock-lost" || len(f.landed) != 0 || readLockText(filepath.Join(lock.Path(), "pid")) != "1:other" {
		t.Errorf("a lost lock: %q, %v", res.Output(), err)
	}
}

func TestRemoteLock(t *testing.T) {
	setup := func() *fixture {
		f := newFixture(t)
		f.config["merge.queue_lock"] = "remote"
		f.pr(11, "a.txt", "x\n")
		return f
	}
	f := setup()
	live := f.plantLock(lockMessage("other@host", 1, f.now.Unix()+500))
	res := f.run()
	wantLines(t, res, "verdict=wait", "reason=queue-busy", "holder=other@host", "retry_after_s=500")
	if f.lockRef() != live || len(f.landed) != 0 {
		t.Errorf("a live lock was touched: %q", f.lockRef())
	}

	f = setup()
	f.plantLock(lockMessage("other@host", 1, f.now.Unix()-5))
	res = f.run()
	wantLines(t, res, "note reason=queue-lock-reclaimed from=other@host")
	wantPRs(t, "merged", res.Merged, 11)
	if f.lockRef() != "" {
		t.Errorf("the reclaimed lock is not released: %q", f.lockRef())
	}

	f = setup()
	odd := f.plantLock("talos queue lock\n\nholder=other@host\npid=1\nexpires=1\nexpires=9999999999\n")
	res = f.run()
	wantLines(t, res, "reason=queue-state-unverified")
	if f.lockRef() != odd {
		t.Errorf("an ambiguous expiry was taken as expired: %q", f.lockRef())
	}

	f = setup()
	thief := ""
	f.checks = func(string) (int, string) {
		if thief == "" {
			thief = f.plantLock(lockMessage("thief", 1, 9999999999))
		}
		return 2, ""
	}
	res = f.run()
	wantLines(t, res, "reason=queue-lock-lost")
	if f.lockRef() != thief || len(f.landed) != 0 {
		t.Errorf("after a lost lease: lock %q, want the thief's %q; landings %v", f.lockRef(), thief, f.landed)
	}
}

func TestLockMessageIsShared(t *testing.T) {
	if got, want := lockMessage("ben@mac", 7, 1790000600), "talos queue lock\n\nholder=ben@mac\npid=7\nexpires=1790000600\n"; got != want {
		t.Errorf("lockMessage = %q", got)
	}
	commit := "tree " + shaA + "\nauthor talos <talos@invalid> 1 +0000\n\n" + lockMessage("ben@mac", 7, 1790000600)
	if who, at, ok := parseLock(commit); !ok || who != "ben@mac" || at != 1790000600 {
		t.Errorf("parseLock = %q, %d, %v", who, at, ok)
	}
	for _, bad := range []string{"holder=a\n", "holder=a\nexpires=012\n", "holder=a b\nexpires=1\n", "holder=a\nexpires=1x\n"} {
		if _, _, ok := parseLock(bad); ok {
			t.Errorf("parseLock(%q) was read", bad)
		}
	}
}

func TestLocalLock(t *testing.T) {
	resource := filepath.Join(t.TempDir(), "talos-queue-main")
	pid := filepath.Join(resource+".lock.d", "pid")
	first, ok := acquireLock(context.Background(), resource, 0)
	if !ok || readLockText(pid) != first.token {
		t.Fatalf("the first claim failed: %v", first)
	}
	if _, ok := acquireLock(context.Background(), resource, 0); ok {
		t.Error("a live holder's lock was taken")
	}
	first.Release()
	if _, err := os.Stat(resource + ".lock.d"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the lock is left: %v", err)
	}
	// A holder whose process is gone. Pids stay far below this on macOS and Linux.
	if err := os.Mkdir(resource+".lock.d", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pid, []byte("2147483646:1-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, ok := acquireLock(context.Background(), resource, 0)
	if !ok {
		t.Fatal("a dead holder's lock was not reclaimed")
	}
	first.Release()
	if readLockText(pid) != second.token {
		t.Error("an earlier holder's release removed the new holder's lock")
	}
	second.Release()
	// A claim that was never finished is only taken over after its grace.
	if err := os.Mkdir(resource+".lock.d", 0o700); err != nil {
		t.Fatal(err)
	}
	if _, ok := acquireLock(context.Background(), resource, 0); ok {
		t.Error("a claim in progress was taken")
	}
}

func TestBusyBase(t *testing.T) {
	f := newFixture(t)
	f.pr(11, "a.txt", "x\n")
	lock, ok := acquireLock(context.Background(), filepath.Join(f.work, ".git", "talos-queue-main"), 0)
	if !ok {
		t.Fatal("no lock")
	}
	defer lock.Release()
	res, err := f.queue().Run(context.Background())
	if err != nil || res.Output() != "verdict=wait\nreason=queue-busy\n" || f.count("list-prs") != 0 {
		t.Errorf("a second runner: %q, %v", res.Output(), err)
	}
}

func TestListAndStatus(t *testing.T) {
	f := newFixture(t)
	f.pr(12, "b.txt", "x\n")
	f.pr(11, "a.txt", "x\n")
	broken := f.pr(13, "c.txt", "x\n")
	broken.body = marked("queue: nonsense")
	f.prs[1].body = marked(queuedBody("main", f.head(f.prs[1]), "2026-11-01T00:00:00Z", "building, position 1, in candidate `talos/queue/main-7`.", 0, 0))
	verb := func(name string) string {
		t.Helper()
		res, err := f.queue().Verb(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		return res.Output()
	}
	want := fmt.Sprintf("queued pr=11 head=%s eligible=2026-11-01T00:00:00Z\nqueued pr=12 head=%s eligible=2026-11-01T00:00:00Z\nskipped pr=13 reason=marker-unreadable\n",
		f.head(f.prs[1]), f.head(f.prs[0]))
	if got := verb("list"); got != want {
		t.Errorf("list = %q, want %q", got, want)
	}
	want = "position=1 pr=11 state=building candidate=talos/queue/main-7\nposition=2 pr=12 state=queued candidate=-\nskipped pr=13 reason=marker-unreadable\n"
	if got := verb("status"); got != want {
		t.Errorf("status = %q, want %q", got, want)
	}
	if f.count("upsert-pr-comment") != 0 {
		t.Error("list or status wrote a comment")
	}
	f.answer = func(verb string, _ []string) (string, error, bool) {
		return "", verbError{1, "down"}, verb == "list-prs"
	}
	if got := verb("list"); got != "stop reason=queue-state-unverified\n" {
		t.Errorf("a list that cannot be read = %q", got)
	}
	res, err := f.queue().Verb(context.Background(), "drop")
	if err != nil || res.Output() != "stop reason=usage\n" || res.ExitCode != 2 {
		t.Errorf("an unknown verb: %q, exit %d, %v", res.Output(), res.ExitCode, err)
	}
}

// A red answer says which check it means. A bare exit status says nothing.
func TestRedAnswerIsToldToTheOperator(t *testing.T) {
	for text, want := range map[string]string{
		"pr-checks-required: failed: unit":                 "note gate=ref-checks-required msg=pr-checks-required: failed: unit\n",
		"pipeline-vcs: ref-checks-required: exit status 1": "",
	} {
		var diag strings.Builder
		q := &Queue{opt: Options{Stderr: &diag, Client: failing{verbError{1, text}}}}
		if rep := (&session{q: q}).do(t.Context(), nil, "ref-checks-required", "main"); rep.code != 1 || diag.String() != want {
			t.Errorf("%q: exit %d, told %q", text, rep.code, diag.String())
		}
	}
}

type failing struct{ err error }

func (f failing) Do(context.Context, string, []string, []byte) ([]byte, error) { return nil, f.err }

package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// The transcript that v0.29.0 checks its own router against. The fixtures of
// golden.py, next to it, are rebuilt below; every block of the file is covered.
const goldenFile = "../../tests/fixtures/next-router-golden/next.golden"

var headA = strings.Repeat("a", 40)

// ── the provider of golden.py ────────────────────────────────────────────────

type exitError struct {
	code   int
	stderr string
}

func (e *exitError) Error() string  { return "exit status " + strconv.Itoa(e.code) }
func (e *exitError) ExitCode() int  { return e.code }
func (e *exitError) Stderr() string { return e.stderr }

// fakeProvider answers a verb from `<verb>[.<arg>[.<arg>]].{json,err,rc}` and
// logs every call, as the stub of golden.py does.
type fakeProvider struct {
	files map[string]string
	calls []string
	last  string // the stderr of the last verb that succeeded
	hang  string // a verb that never answers
}

func (f *fakeProvider) Do(ctx context.Context, verb string, args []string, _ []byte) ([]byte, error) {
	f.last = ""
	f.calls = append(f.calls, verb+" "+strings.Join(args, " "))
	if verb == f.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	var first, second string
	if len(args) > 0 {
		first = args[0]
	}
	if len(args) > 1 {
		second = strings.TrimPrefix(args[1], "--")
	}
	for _, key := range []string{verb + "." + first + "." + second, verb + "." + first, verb} {
		out, hasOut := f.files[key+".json"]
		stderr, hasErr := f.files[key+".err"]
		rc, hasRC := f.files[key+".rc"]
		if !hasOut && !hasErr && !hasRC {
			continue
		}
		if code, _ := strconv.Atoi(rc); code != 0 {
			return []byte(out), &exitError{code, stderr}
		}
		f.last = stderr
		return []byte(out), nil
	}
	return nil, &exitError{1, "pipeline-vcs: " + verb + ": unknown verb"}
}

func (f *fakeProvider) SpecUsable(_ context.Context, issue int, _ []byte, noMapping bool) (int, string, error) {
	call := "spec-usable "
	if noMapping {
		call += "--no-mapping "
	}
	f.calls = append(f.calls, call+strconv.Itoa(issue))
	return 0, "", nil
}

func (f *fakeProvider) SpecCheck(context.Context, string) (int, string, error) { return 0, "", nil }

func (f *fakeProvider) reads() *Reads {
	return &Reads{Client: f, Diagnostics: func() string { return f.last }, RequeueStuckChecks: true}
}

func (f *fakeProvider) count(prefix string) int {
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *fakeProvider) callLines() []string {
	return each(f.calls, func(c string) string { return "call: " + c })
}

// ── fixtures ─────────────────────────────────────────────────────────────────

func asJSON(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(data)
}

func labelRows(names []string) []map[string]any {
	out := []map[string]any{}
	for _, n := range names {
		out = append(out, map[string]any{"name": n})
	}
	return out
}

type testIssue struct {
	n        int
	labels   []string
	state    string
	body     string
	comments []string
}

func issue(n int, labels ...string) testIssue { return testIssue{n: n, labels: labels, state: "open"} }

func (i testIssue) closed() testIssue                 { i.state = "closed"; return i }
func (i testIssue) text(body string) testIssue        { i.body = body; return i }
func (i testIssue) said(comments ...string) testIssue { i.comments = comments; return i }

func (i testIssue) json() string {
	comments := []map[string]any{}
	for _, c := range i.comments {
		comments = append(comments, map[string]any{"body": c})
	}
	return asJSON(map[string]any{
		"number": i.n, "title": fmt.Sprintf("issue %d", i.n), "labels": labelRows(i.labels),
		"state": i.state, "body": i.body, "comments": comments,
	})
}

func provider(issues []testIssue, files map[string]string) *fakeProvider {
	f := &fakeProvider{files: map[string]string{}}
	for _, i := range issues {
		f.files[fmt.Sprintf("view-issue.%d.json", i.n)] = i.json()
	}
	for name, text := range files {
		f.files[name] = text
	}
	return f
}

func onePR(n, issue int, stage string) PR { return PR{N: n, Issue: issue, Head: headA, Stage: stage} }

func askedPR(n, issue int, stage string) PR {
	p := onePR(n, issue, stage)
	p.Owner = true
	return p
}

func ask(n int, kind, status, question string) OwnerEntry {
	return OwnerEntry{N: n, Kind: kind, Status: status, Question: question}
}

func touches(paths ...string) string {
	return "spec\n\n## Files touched\n" + strings.Join(each(paths, func(p string) string { return "- `" + p + "`\n" }), "")
}

// config is a Lookup over the text of a talos.pipeline.json.
func config(text string) Lookup {
	var root any
	if err := json.Unmarshal([]byte(text), &root); err != nil {
		panic(err)
	}
	return func(key string) (any, bool) {
		v := root
		for _, part := range strings.Split(key, ".") {
			m, ok := v.(map[string]any)
			if !ok {
				return nil, false
			}
			if v, ok = m[part]; !ok {
				return nil, false
			}
		}
		return v, true
	}
}

func policyOf(t *testing.T, text string) *StagePolicy {
	t.Helper()
	p, err := PolicyFromLookup(config(text))
	if err != nil {
		t.Fatalf("policy %s: %v", text, err)
	}
	return p
}

func equalLines(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n got: %s\nwant: %s", what, strings.Join(got, "\n      "), strings.Join(want, "\n      "))
	}
}

func equalText(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s:\n got: %s\nwant: %s", what, got, want)
	}
}

// answer is the line of a decision; it fails the test on an error that is no
// answer.
func answer(t *testing.T, r Result, err error) string {
	t.Helper()
	if err != nil {
		t.Fatalf("the decision failed: %v", err)
	}
	return r.String()
}

// ── the golden transcript ────────────────────────────────────────────────────

type goldenBlock struct {
	name  string
	lines []string
}

func goldenBlocks(t *testing.T) []goldenBlock {
	t.Helper()
	data, err := os.ReadFile(goldenFile)
	if err != nil {
		t.Fatalf("the golden transcript is not in the repository: %v", err)
	}
	var out []goldenBlock
	for _, l := range strings.Split(string(data), "\n") {
		if name, ok := strings.CutPrefix(l, "## "); ok {
			out = append(out, goldenBlock{name: name})
		} else if len(out) > 0 {
			last := &out[len(out)-1]
			last.lines = append(last.lines, l)
		}
	}
	for i := range out {
		for n := len(out[i].lines); n > 0 && out[i].lines[n-1] == ""; n-- {
			out[i].lines = out[i].lines[:n-1]
		}
	}
	return out
}

func golden(t *testing.T) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, b := range goldenBlocks(t) {
		out[b.name] = b.lines
	}
	return out
}

// goldenRuns: every case is decided this often, since the order of a Go map
// differs from one run to the next.
const goldenRuns = 5

// TestGoldenCoverage lists the cases of the transcript that no test here covers.
func TestGoldenCoverage(t *testing.T) {
	var want, got []string
	for _, b := range goldenBlocks(t) {
		want = append(want, b.name)
	}
	for _, c := range goldenIssueCases() {
		got = append(got, c.name)
	}
	for _, c := range goldenStates() {
		got = append(got, c.name, "pr-side "+c.name)
	}
	for _, c := range goldenCollectCases() {
		got = append(got, c.name)
	}
	if len(want) != 145 {
		t.Errorf("the transcript has %d cases, the one of v0.29.0 has 145", len(want))
	}
	equalLines(t, "the covered cases", got, want)
}

type issueCase struct {
	name    string
	state   State
	issues  []testIssue
	files   map[string]string
	issue   string
	roles   string // empty is validator, "-" is none
	max     string // empty is 4, "-" is empty
	filter  string
	skip    string
	risk    string
	leased  []int
	pmSkip  bool
	budget  bool
	spentRC int // the exit code of the budget check
}

func goldenIssueCases() []issueCase {
	const (
		ready, confirmed, dev, blocked = ReadyLabel, ConfirmedLabel, DevLabel, BlockedLabel
		boxes                          = "- [ ] a\n- [ ] b\n- [ ] c\n- [ ] d"
		both                           = "validator,planner"
		lead                           = "Batched into: #5"
		dep                            = "Depends on: #8"
	)
	long := strings.Repeat("x", 2000)
	ns := func(n ...int) []int { return n }
	list := func(i ...testIssue) []testIssue { return i }
	prs := func(p ...PR) State { return State{PRs: p} }
	queue := func(n ...int) State { return State{Queued: n} }
	type files = map[string]string
	noAttempt := files{"read-attempt.3.json": "stage= count=0 total=0"}
	fixRound := State{Inflight: ns(3), PRs: []PR{onePR(20, 3, "qa")}}
	attemptOK := files{"check-attempt.3.rc": "0"}
	cases := []issueCase{
		// ready queue
		{name: "ready-queue-validator", state: queue(3), issues: list(issue(3, ready))},
		{name: "ready-queue-empty"},
		{name: "ready-queue-priority-order", state: State{Queued: ns(4, 3), Inflight: ns(8), Priority: map[int]int{3: 0, 4: 1, 8: 2}},
			issues: list(issue(3, ready), issue(4, ready), issue(8, dev))},
		{name: "ready-queue-p-order-no-inflight", state: State{Queued: ns(4, 3, 5), Priority: map[int]int{3: 2, 4: 0}},
			issues: list(issue(3, ready), issue(4, ready), issue(5, ready))},
		{name: "ready-no-validator-role", state: queue(3), issues: list(issue(3, ready)), roles: "-"},
		{name: "skip-labels", state: queue(3, 4), issues: list(issue(3, ready, "skip-me"), issue(4, ready)), skip: "skip-me"},
		{name: "label-filter-collapse", state: queue(3, 4), issues: list(issue(3, ready), issue(4, ready, "only")), filter: "only"},
		// cap
		{name: "cap-reached", state: queue(3), issues: list(issue(3, ready)), leased: ns(9), max: "1"},
		{name: "cap-reached-default-one", state: queue(3), issues: list(issue(3, ready)), leased: ns(9), max: "-"},
		{name: "cap-room", state: queue(3), issues: list(issue(3, ready)), leased: ns(9), max: "2"},
		{name: "cap-bad-number", state: queue(3), issues: list(issue(3, ready)), max: "x"},
		// owner
		{name: "owner-wait-blocked-issue", state: State{Queued: ns(3), Blocked: []Mark{{"issue", 7}}}, issues: list(issue(3, ready))},
		{name: "owner-wait-owner-entry", state: State{Queued: ns(3), Owners: []OwnerEntry{ask(9, "", "unanswered", "q")}}, issues: list(issue(3, ready))},
		{name: "owner-wait-owner-pr", state: State{Queued: ns(3), PRs: []PR{askedPR(20, 9, "qa")}}, issues: list(issue(3, ready))},
		{name: "held-ask-owner", state: State{Queued: ns(3), Held: ns(3), Owners: []OwnerEntry{ask(3, "", "unanswered", "which db?")}},
			issues: list(issue(3, ready))},
		{name: "held-ask-owner-no-question", state: State{Queued: ns(3), Held: ns(3)}, issues: list(issue(3, ready))},
		{name: "named-ask-owner", state: State{Owners: []OwnerEntry{ask(3, "", "unanswered", "which db?")}}, issues: list(issue(3, confirmed)), issue: "3"},
		{name: "named-held", state: State{Queued: ns(3), Held: ns(3)}, issues: list(issue(3, ready)), issue: "3"},
		{name: "named-owner-pr-waits", state: prs(askedPR(20, 3, "qa")), issues: list(issue(3, confirmed)), issue: "3"},
		{name: "named-owner-pr-answered", state: State{PRs: []PR{askedPR(20, 3, "qa")}, Owners: []OwnerEntry{ask(20, "", "answered", "")}},
			issues: list(issue(3, confirmed)), issue: "3"},
		{name: "named-owner-pr-unverified", state: State{PRs: []PR{askedPR(20, 3, "qa")}, Owners: []OwnerEntry{ask(20, "", "unverified", "")}},
			issues: list(issue(3, confirmed)), issue: "3"},
		// named
		{name: "named-theirs", state: State{Me: "me", Theirs: []Foreign{{Kind: "issue", N: 3, Issue: 3, Owner: "bob"}}}, issues: list(issue(3, confirmed)), issue: "3"},
		{name: "named-unassigned", state: State{Me: "me", Unassigned: ns(3)}, issues: list(issue(3, confirmed)), issue: "3"},
		{name: "named-usage", issue: "abc"},
		{name: "named-blocked-label", issues: list(issue(3, dev, blocked)), issue: "3"},
		{name: "named-no-labels", issues: list(issue(3)), issue: "3"},
		{name: "named-ready-not-queued", issues: list(issue(3, ready)), issue: "3"},
		{name: "named-ready-queued", state: queue(3), issues: list(issue(3, ready)), issue: "3"},
		{name: "named-dev-no-pr", issues: list(issue(3, dev)), issue: "3"},
		{name: "named-confirmed-no-pm", issues: list(issue(3, confirmed)), issue: "3"},
		{name: "named-adopt-queued", state: State{Queued: ns(3), PRs: []PR{onePR(20, 3, "reviewer")}}, issues: list(issue(3, ready)), issue: "3"},
		{name: "named-adopt-merge", state: prs(onePR(20, 3, "merge")), issues: list(issue(3, confirmed)), issue: "3"},
		{name: "named-adopt-ready-draft", state: prs(onePR(20, 3, "ready")), issues: list(issue(3, confirmed)), issue: "3"},
		{name: "named-adopt-two-prs", state: prs(onePR(22, 3, "qa"), onePR(20, 3, "docs")), issues: list(issue(3, confirmed)), issue: "3"},
		{name: "named-adopt-unknown-stage", state: prs(onePR(20, 3, "bogus")), issues: list(issue(3, confirmed)), issue: "3"},
		{name: "named-dev-label-with-pr-skips-adopt", state: prs(onePR(20, 3, "qa")), issues: list(issue(3, dev)), issue: "3", files: attemptOK},
	}
	// fix round
	for _, g := range []issueCase{
		{name: "ok", files: attemptOK},
		{name: "max-fix", files: files{"check-attempt.3.rc": "1", "check-attempt.3.err": "max_fix_attempts reached"}},
		{name: "max-total", files: files{"check-attempt.3.rc": "1", "check-attempt.3.err": "max_total_dispatches reached"}},
		{name: "record-failed", files: files{"check-attempt.3.rc": "1", "check-attempt.3.err": "other"}},
		{name: "rc2", files: files{"check-attempt.3.rc": "2"}},
		{name: "unsupported", files: files{"check-attempt.3.rc": "1", "check-attempt.3.err": "not implemented for provider x"}},
		{name: "budget-exceeded", files: attemptOK, budget: true, spentRC: 1},
		{name: "budget-ok", files: attemptOK, budget: true},
		{name: "budget-other-rc", files: attemptOK, budget: true, spentRC: 3},
	} {
		g.name, g.state, g.issues, g.issue = "fix-round-"+g.name, fixRound, list(issue(3, dev)), "3"
		cases = append(cases, g)
	}
	threat := func(name string, body string, extra issueCase, comments ...string) issueCase {
		extra.name, extra.issue, extra.issues = "threat-"+name, "3", list(issue(3, dev).text(body).said(comments...))
		if extra.risk == "" {
			extra.risk = "auth"
		}
		return extra
	}
	cases = append(cases, []issueCase{
		{name: "fix-round-untargeted-walk", state: fixRound, issues: list(issue(3, dev)), files: attemptOK},
		{name: "fix-round-untargeted-walk-ceiling", state: fixRound, issues: list(issue(3, dev)),
			files: files{"check-attempt.3.rc": "1", "check-attempt.3.err": "max_fix_attempts"}},
		// pm, planner, spec
		{name: "confirmed-pm", issues: list(issue(3, confirmed)), issue: "3", roles: "pm"},
		{name: "confirmed-pm-skip-spec", issues: list(issue(3, confirmed)), issue: "3", roles: "pm", pmSkip: true, files: files{"has-spec.3.rc": "0"}},
		{name: "confirmed-pm-skip-nospec", issues: list(issue(3, confirmed)), issue: "3", roles: "pm", pmSkip: true, files: files{"has-spec.3.rc": "1"}},
		{name: "confirmed-pm-skip-unsupported", issues: list(issue(3, confirmed)), issue: "3", roles: "pm", pmSkip: true,
			files: files{"has-spec.3.rc": "1", "has-spec.3.err": "unknown verb"}},
		{name: "confirmed-pm-skip-rc2", issues: list(issue(3, confirmed)), issue: "3", roles: "pm", pmSkip: true, files: files{"has-spec.3.rc": "2"}},
		{name: "confirmed-planner-epic-label", issues: list(issue(3, confirmed, "epic")), issue: "3", roles: "planner,pm"},
		{name: "confirmed-planner-checkboxes", issues: list(issue(3, confirmed, "epic").text(boxes)), issue: "3", roles: "planner,pm"},
		{name: "confirmed-planner-long-body", issues: list(issue(3, confirmed, "epic").text(long)), issue: "3", roles: "planner,pm"},
		{name: "confirmed-checkboxes-no-label", issues: list(issue(3, confirmed).text(boxes)), issue: "3", roles: "planner,pm"},
		{name: "confirmed-long-body-no-label", issues: list(issue(3, confirmed).text(long)), issue: "3", roles: "planner,pm"},
		{name: "confirmed-planner-small", issues: list(issue(3, confirmed).text("small")), issue: "3", roles: "planner,pm"},
		// threat
		threat("needed", "touches auth code", issueCase{risk: "auth\ncrypto", files: noAttempt}, "spec"),
		threat("done", "touches auth code", issueCase{}, "spec\n## Threat model\nok"),
		threat("no-area", "plain", issueCase{}, "spec"),
		threat("in-spec", "plain", issueCase{risk: "crypto", files: noAttempt}, "uses CRYPTO"),
		threat("with-pr-is-fix-round", "auth", issueCase{state: prs(onePR(20, 3, "qa")), files: attemptOK}),
		threat("unsupported", "auth", issueCase{files: files{"view-issue.3.spec.rc": "1", "view-issue.3.spec.err": "not implemented for provider x"}}),
		threat("spec-unreadable", "auth", issueCase{files: files{"view-issue.3.spec.rc": "1"}}),
		threat("spec-not-json", "auth", issueCase{files: files{"view-issue.3.spec.json": "not json"}}),
		threat("spec-not-object", "auth", issueCase{files: files{"view-issue.3.spec.json": "[1]"}}),
		// dependency, batch
		{name: "dep-open", state: queue(3), issues: list(issue(3, ready).text(dep), issue(8, confirmed)), roles: both},
		{name: "dep-closed", state: queue(3), issues: list(issue(3, ready).text(dep), issue(8).closed()), roles: both},
		{name: "dep-unreadable-is-open", state: queue(3), issues: list(issue(3, ready).text(dep)), roles: both, files: files{"view-issue.8.rc": "1"}},
		{name: "dep-unsupported", state: queue(3), issues: list(issue(3, ready).text(dep)), roles: both,
			files: files{"view-issue.8.rc": "1", "view-issue.8.err": "unknown verb"}},
		{name: "dep-not-json-is-open", state: queue(3), issues: list(issue(3, ready).text(dep)), roles: both, files: files{"view-issue.8.json": "nope"}},
		{name: "dep-ignored-without-planner", state: queue(3), issues: list(issue(3, ready).text(dep), issue(8, confirmed))},
		{name: "dep-then-ready-second", state: queue(3, 4), issues: list(issue(3, ready).text(dep), issue(4, ready), issue(8, confirmed)), roles: both},
		{name: "batched-open-lead", state: queue(6), issues: list(issue(6, ready).text("x\n"+lead+"\n"), issue(5, confirmed))},
		{name: "batched-closed-lead", state: queue(6), issues: list(issue(6, ready).text(lead), issue(5).closed())},
		{name: "batched-named", state: queue(6), issues: list(issue(6, ready).text(lead), issue(5, confirmed)), issue: "6"},
		{name: "batched-then-dep-both", state: queue(6, 7), roles: both,
			issues: list(issue(6, ready).text(lead), issue(7, ready).text("Depends on: #5"), issue(5, confirmed))},
		// walk past a wait
		{name: "walk-blocked-candidate-is-skipped", state: queue(3, 4), issues: list(issue(3, ready, blocked), issue(4, ready))},
		{name: "walk-none-candidate", state: queue(3, 4), issues: list(issue(3), issue(4, ready)), roles: "-"},
		{name: "walk-inflight-then-ready", state: State{Queued: ns(4), Inflight: ns(6)}, issues: list(issue(6, dev), issue(4, ready)),
			files: files{"check-attempt.6.rc": "0"}},
		{name: "walk-inflight-busy-skipped", state: State{Queued: ns(4), Inflight: ns(6)}, issues: list(issue(6, dev), issue(4, ready)), leased: ns(6)},
		{name: "walk-inflight-waits-passed", state: State{Queued: ns(4), Inflight: ns(6)}, issues: list(issue(6, dev, blocked), issue(4, ready))},
		{name: "walk-inflight-theirs", state: State{Queued: ns(4), Inflight: ns(6), Me: "me", Theirs: []Foreign{{Kind: "issue", N: 6, Issue: 6, Owner: "bob"}}},
			issues: list(issue(6, dev), issue(4, ready))},
		{name: "walk-inflight-confirmed-pm", state: State{Inflight: ns(6)}, issues: list(issue(6, confirmed)), roles: "pm"},
		{name: "walk-inflight-adopt-pr", state: State{Inflight: ns(6), PRs: []PR{onePR(21, 6, "qa")}}, issues: list(issue(6, confirmed))},
		{name: "walk-cap-with-inflight-first", state: State{Queued: ns(4), Inflight: ns(6)}, issues: list(issue(6, confirmed), issue(4, ready)),
			leased: ns(9), roles: "pm,validator"},
		{name: "walk-owner-blocks-ready-not-inflight", state: State{Queued: ns(4), Inflight: ns(6), Blocked: []Mark{{"PR", 30}}},
			issues: list(issue(6, dev), issue(4, ready)), files: files{"check-attempt.6.rc": "0"}},
	}...)
	// overlap ordering
	for _, o := range []issueCase{
		{name: "demoted", issues: list(issue(1, dev).text(touches("scripts/a.sh")), issue(2, ready).text(touches("scripts/a.sh")),
			issue(3, ready).text(touches("scripts/b.sh")))},
		{name: "leased-only", state: queue(2, 3), issues: list(issue(1, dev).text(touches("scripts/a.sh")), issue(2, ready).text(touches("scripts/a.sh")),
			issue(3, ready).text(touches("scripts/b.sh")))},
		{name: "from-spec-comment", issues: list(issue(1, dev).said(touches("x/y")), issue(2, ready).said(touches("x/y")),
			issue(3, ready).text(touches("b")))},
		{name: "area-labels", issues: list(issue(1, dev, "area:ui"), issue(2, ready, "area:ui"), issue(3, ready, "area:api"))},
		{name: "unreadable-ignored", issues: list(issue(1, dev).text(touches("a")), issue(3, ready).text(touches("a")))},
		{name: "migrations-share-a-slot", issues: list(issue(1, dev).text(touches("db/migrations/001_a.sql")),
			issue(2, ready).text(touches("db/migrations/002_b.sql")), issue(3, ready).text(touches("c")))},
	} {
		if o.state.Queued == nil {
			o.state = State{Queued: ns(2, 3), Inflight: ns(1)}
		}
		o.name, o.leased = "overlap-"+o.name, ns(1)
		cases = append(cases, o)
	}
	// read failures
	return append(cases, []issueCase{
		{name: "view-issue-fails", state: queue(3), files: files{"view-issue.3.rc": "1"}},
		{name: "view-issue-unsupported", state: queue(3), files: files{"view-issue.3.rc": "1", "view-issue.3.err": "unknown verb"}},
		{name: "view-issue-not-json", state: queue(3), files: files{"view-issue.3.json": "nope"}},
		{name: "view-issue-not-object", state: queue(3), files: files{"view-issue.3.json": "[]"}},
		{name: "view-issue-rate-limited", state: queue(3), files: files{"view-issue.3.rc": "7", "view-issue.3.err": "rate-limited reset=1790000000"}},
		{name: "view-issue-rate-limited-no-reset", state: queue(3), files: files{"view-issue.3.rc": "7"}},
		{name: "named-view-issue-fails", issue: "3", files: files{"view-issue.3.rc": "1"}},
	}...)
}

func splitRoles(s, fallback string) []string {
	switch s {
	case "":
		return strings.Split(fallback, ",")
	case "-":
		return []string{}
	}
	return strings.Split(s, ",")
}

func runIssueCase(t *testing.T, c issueCase) []string {
	t.Helper()
	f := provider(c.issues, c.files)
	s, err := ParseState(c.state.JSON()) // a decision reads the state a collect printed
	if err != nil {
		t.Fatal(err)
	}
	limit := map[string]string{"": "4", "-": ""}
	if _, special := limit[c.max]; !special {
		limit[c.max] = c.max
	}
	filter := c.filter
	if filter == "" {
		filter = ReadyLabel
	}
	o, err := RouteOptionsFromLookup(config(asJSON(map[string]any{
		"issues": map[string]any{
			"max_parallel": limit[c.max], "label_filter": filter, "skip_labels": strings.Split(c.skip, "\n"), "findings_label": "",
		},
		"roles":    map[string]any{"pm_skip_when_spec_present": c.pmSkip},
		"pipeline": map[string]any{"risk_areas": strings.Split(c.risk, "\n")},
	})))
	if err == nil && c.issue != "" {
		o.Issue, err = ParseIssue(c.issue)
	}
	var result Result
	if err != nil {
		result.Stop = StopFor(err)
	} else {
		o.Roles, o.Leased, o.Criteria = splitRoles(c.roles, "validator"), c.leased, f
		if c.budget {
			o.Budget = func(context.Context, int) (int, string, error) { return c.spentRC, "", nil }
		}
		r := &Router{Reads: f.reads(), Options: o}
		if result, err = r.IssueSide(context.Background(), s); err != nil {
			t.Fatal(err)
		}
	}
	rc := "rc=0"
	if result.Stop != nil {
		rc = "rc=1"
	}
	return append([]string{rc, "out: " + result.String()}, f.callLines()...)
}

func TestGoldenIssueSide(t *testing.T) {
	want := golden(t)
	for _, c := range goldenIssueCases() {
		t.Run(c.name, func(t *testing.T) {
			for range goldenRuns {
				equalLines(t, c.name, runIssueCase(t, c), want[c.name])
			}
		})
	}
}

type goldenState struct {
	name  string
	state State
}

func goldenStates() []goldenState {
	many := State{Inflight: []int{50, 51, 52, 53, 54, 55, 56, 57}}
	for n := 1; n < 9; n++ {
		many.PRs = append(many.PRs, onePR(n, n+100, "qa"))
	}
	return []goldenState{
		{"where-empty", State{}},
		{"where-busy", State{
			PRs:      []PR{onePR(20, 3, "qa"), onePR(21, 4, "merge"), askedPR(22, 5, "ci")},
			Inflight: []int{6, 7}, Queued: []int{8, 9}, Held: []int{9}, Blocked: []Mark{{"PR", 30}, {"issue", 31}},
			Owners: []OwnerEntry{{N: 5}}, Priority: map[int]int{8: 0, 6: 1},
			Me: "me", Theirs: []Foreign{{Kind: "issue", N: 40, Issue: 40, Owner: "bob"}}, Unassigned: []int{41, 42},
		}},
		{"where-wait-pr", State{PRs: []PR{onePR(20, 3, "ready")}}},
		{"where-queued-only", State{Queued: []int{8, 9}, Inflight: []int{7}, Priority: map[int]int{9: 0}}},
		{"where-owner-only", State{Held: []int{9}, Queued: []int{9}}},
		{"where-many", many},
		{"where-answered-owner-pr", State{PRs: []PR{askedPR(20, 3, "qa")}, Owners: []OwnerEntry{ask(20, "", "answered", "")}}},
	}
}

func TestGoldenWhereAndPRSide(t *testing.T) {
	want := golden(t)
	for _, c := range goldenStates() {
		t.Run(c.name, func(t *testing.T) {
			s, err := ParseState(c.state.JSON())
			if err != nil {
				t.Fatal(err)
			}
			for range goldenRuns {
				equalLines(t, c.name, append([]string{"rc=0"}, Where(s)...), want[c.name])
				d, err := PRSide(s, DefaultPolicy(), RouteOptions{MaxParallel: 1})
				if err != nil {
					t.Fatal(err)
				}
				equalLines(t, "pr-side "+c.name, append([]string{"rc=0"}, d.Lines()...), want["pr-side "+c.name])
			}
		})
	}
}

type row = map[string]any

func prRow(n int, branch string, labels ...string) row {
	return row{"number": n, "headRefName": branch, "baseRefName": "main", "labels": labelRows(labels), "title": fmt.Sprintf("pr %d", n)}
}

func with(r row, key string, value any) row {
	r[key] = value
	return r
}

func issueRow(n int, labels ...string) row {
	return row{"number": n, "title": fmt.Sprintf("issue %d", n), "labels": labelRows(labels)}
}

type collectCase struct {
	name        string
	prs, issues []row // nil is the common fixture
	me, roles   string
	files       map[string]string
	set         func(*CollectOptions)
	titles      bool
}

func goldenCollectCases() []collectCase {
	type files = map[string]string
	needs := func(items ...row) files {
		return files{"list-needs-owner.rc": "0", "list-needs-owner.json": asJSON(items)}
	}
	also := func(f files, key, value string) files {
		f[key] = value
		return f
	}
	waiver := "required-roles head=%s roles=%s skipped=%s reason=docs matched=x matched_count=1\n"
	assignees := asJSON(row{
		"3": []string{"Me"}, "4": []string{"bob"}, "5": []string{}, "6": []string{"bob", "alice"}, "8": []string{"me", "bob"},
		"9": []string{"me"}, "20": []string{"me"}, "21": []string{"me"}, "22": []string{"me"},
	})
	checks := func(o *CollectOptions) { o.RequiredChecks = true }
	narrow := func(o *CollectOptions) { o.RequiredWhen = true }
	var many, plain, ready, questions []row
	for n := 100; n < 160; n++ {
		many = append(many, prRow(n, fmt.Sprintf("fix/issue-%d-x", n), "qa:pass"))
		plain = append(plain, issueRow(n))
		if n < 130 {
			ready = append(ready, issueRow(n, ReadyLabel))
		}
		if n < 120 {
			questions = append(questions, row{"n": n, "question": "q", "answered": "no"})
		}
	}
	many = append(many, prRow(300, "fix/issue-300-x", "qa:pass", "review:approved"))
	return []collectCase{
		{name: "collect-basic", titles: true},
		{name: "collect-basic-no-roles", roles: "-"},
		{name: "collect-capped", files: files{"list-prs.err": "result capped at 100", "list-issues.err": "result capped at 100"}},
		{name: "collect-draft-gate-checks", set: func(o *CollectOptions) {
			o.PRDraft, o.ReadyGate, o.RequiredChecks, o.FixOnFirstFindings = true, "qa-local", true, true
		}},
		{name: "collect-draft-unverified", set: func(o *CollectOptions) { o.PRDraft = true }, files: files{"pr-is-draft.rc": "3"}},
		{name: "collect-ci-red", set: checks, files: files{"pr-checks-required.rc": "1", "pr-checks-required.err": "pr-checks-required: failed: x"}},
		{name: "collect-ci-pending", set: checks, files: files{"pr-checks-required.rc": "2", "pr-mergeable.rc": "0"}},
		{name: "collect-stale-approval", files: files{
			"check-approval-sha.10.stale-list.rc":      "1",
			"check-approval-sha.10.stale-list.json":    "stale role=qa label=qa:pass\n",
			"check-approval-sha.10.evidence-list.json": "evidence role=reviewer label=review:approved state=lost\n",
		}},
		{name: "collect-stale-read-fails", files: files{"check-approval-sha.10.stale-list.rc": "3"}},
		{name: "collect-evidence-read-fails", files: files{"check-approval-sha.10.evidence-list.rc": "3"}},
		{name: "collect-required-when", set: narrow, roles: "qa,reviewer,security",
			files: files{"required-roles.10.json": fmt.Sprintf(waiver, headA, "qa,reviewer", "security")}},
		{name: "collect-required-when-other-head", set: narrow, roles: "qa,reviewer,security",
			files: files{"required-roles.10.json": fmt.Sprintf(waiver, strings.Repeat("b", 40), "qa", "reviewer,security")}},
		{name: "collect-bad-pr-head", files: files{"pr-head.rc": "1"}},
		{name: "collect-bad-pr-head-sha", files: files{"pr-head.json": "nothex"}},
		{name: "collect-list-prs-fails", files: files{"list-prs.rc": "1"}},
		{name: "collect-list-prs-not-array", files: files{"list-prs.json": "{}"}},
		{name: "collect-list-issues-fails", files: files{"list-issues.rc": "1"}},
		{name: "collect-list-issues-not-json", files: files{"list-issues.json": "x"}},
		{name: "collect-owners", files: needs(row{"n": 22, "question": "which?", "answered": "no"}, row{"n": 5, "question": "again", "answered": "yes"})},
		{name: "collect-owners-unverified", files: also(needs(row{"n": 5, "question": "again", "answered": "yes"}),
			"list-needs-owner.err", "talos:marker-authors-unverified")},
		{name: "collect-owners-bad-item", files: needs(row{"q": 1})},
		{name: "collect-owners-fails", files: files{"list-needs-owner.rc": "1"}},
		{name: "collect-me", me: "me", files: also(needs(row{"n": 22, "question": "q", "answered": "no"}, row{"n": 6, "question": "x", "answered": "no"}),
			"list-assignees.json", assignees)},
		{name: "collect-me-file-mode", me: "me", files: files{"list-assignees.rc": "2"}},
		{name: "collect-me-fails", me: "me", files: files{"list-assignees.rc": "1"}},
		{name: "collect-me-not-json", me: "me", files: files{"list-assignees.json": "nope"}},
		{name: "collect-me-not-object", me: "me", files: files{"list-assignees.json": "[]"}},
		{name: "collect-past-the-cap", prs: many, issues: append(slices.Clone(plain), issueRow(300))},
		{name: "collect-past-the-cap-capped-ignored", roles: "qa", issues: plain, files: files{"list-prs.err": "result capped at 100"},
			prs: append(slices.Clone(many), with(prRow(301, "fix/issue-301-x", ReadyLabel), "baseRefName", "dev"), prRow(302, "fix/issue-302-x"))},
		{name: "collect-many-owners-queued", roles: "-", prs: many[:30], issues: ready, files: needs(questions...)},
	}
}

func runCollectCase(t *testing.T, c collectCase) []string {
	t.Helper()
	if c.prs == nil {
		c.prs = []row{
			prRow(10, "fix/issue-3-x", "qa:pass"), prRow(11, "feat/issue-4-y", BlockedLabel), prRow(12, "fix/issue-5-z"),
			with(prRow(13, "fix/issue-6-w"), "isCrossRepository", false), with(prRow(14, "fix/issue-7-v", "qa:pass"), "baseRefName", "dev"),
			prRow(15, "feature/other", "qa:pass"), prRow(16, "fix/issue-8-u", "qa:pass", "review:approved"),
		}
		c.issues = []row{
			issueRow(3, DevLabel), issueRow(4, BlockedLabel), issueRow(5), issueRow(6, ReadyLabel, "p1"), issueRow(8, ReadyLabel, "p0"),
			issueRow(9, ReadyLabel, NeedsOwnerLabel), issueRow(20, ConfirmedLabel, "p2"), issueRow(21, DevLabel, BlockedLabel),
			issueRow(22, ConfirmedLabel, NeedsOwnerLabel), issueRow(23, ReadyLabel),
		}
	}
	f := provider(nil, map[string]string{
		"list-prs.json": asJSON(c.prs), "list-issues.json": asJSON(c.issues), "list-needs-owner.rc": "2",
		"pr-head.json": headA + "\n", "pr-is-draft.rc": "1", "check-approval-sha.rc": "0", "pr-checks-required.rc": "0",
	})
	for name, text := range c.files {
		f.files[name] = text
	}
	o := CollectOptions{
		Me: c.me, MergeAuto: true, Roles: splitRoles(c.roles, "qa,reviewer"), BaseBranch: "main", BranchPrefixes: []string{"fix", "feat"},
		TalosLabels: []string{ReadyLabel, ConfirmedLabel, DevLabel, BlockedLabel, NeedsOwnerLabel, "pipeline:review",
			"qa:pass", "review:approved", "p0", "p1", "p2"},
	}
	if c.set != nil {
		c.set(&o)
	}
	var cached []string
	if c.titles {
		o.Titles = func(titles []IssueTitle) {
			cached = append(cached, "meta.args: --repo a/b cache-titles")
			for _, x := range titles {
				cached = append(cached, fmt.Sprintf("meta.in: %d %s", x.Issue, x.Title))
			}
		}
	}
	out := []string{"rc=0"}
	s, err := f.reads().Collect(context.Background(), o)
	if err != nil {
		out = []string{"rc=1", "err: " + err.Error()}
	} else {
		out = append(out, "out: "+string(s.JSON()))
		again, err := ParseState(s.JSON())
		if err != nil {
			t.Fatal(err)
		}
		equalText(t, "the state read back", string(again.JSON()), string(s.JSON()))
	}
	return slices.Concat(out, f.callLines(), cached)
}

func TestGoldenCollect(t *testing.T) {
	want := golden(t)
	for _, c := range goldenCollectCases() {
		t.Run(c.name, func(t *testing.T) {
			for range goldenRuns {
				equalLines(t, c.name, runCollectCase(t, c), want[c.name])
			}
		})
	}
}

// ── parked PRs, capacity and the owner (test-next-parked-prs-1166.sh) ────────

func TestParkedPRs(t *testing.T) {
	const start81 = "action=dispatch stage=validator issue=81"
	blockedPR, ownerPR := onePR(12, 9, PRBlocked), askedPR(14, 11, StageQA)
	handedOff, onCI := onePR(20, 18, PRHumanMerge), onePR(22, 19, PRCI)
	due := onePR(20, 18, PRHumanMerge)
	due.HandoffDue = true
	on12 := []Mark{{"PR", 12}, {"issue", 9}}
	which := func(n int, kind, status string) []OwnerEntry { return []OwnerEntry{ask(n, kind, status, "which db?")} }
	n := func(ns ...int) []int { return ns }
	for _, c := range []struct {
		name   string
		state  State
		issues []testIssue
		leased []int
		max    int // 0 is 4
		issue  int
		want   string
	}{
		{name: "blocked and owner PRs hold no lane",
			state: State{PRs: []PR{blockedPR, ownerPR}, Queued: n(81), Blocked: on12, Owners: which(11, "", "unanswered")}, want: start81},
		{name: "ci and human-merge PRs hold no lane", state: State{PRs: []PR{handedOff, onCI}, Queued: n(81)}, want: start81},
		{name: "the issue of a parked PR is not started again", state: State{PRs: []PR{handedOff, onCI}, Queued: n(18, 81)},
			issues: []testIssue{issue(18, ReadyLabel)}, want: start81},
		{name: "a full cap names its holders", state: State{Queued: n(81)}, leased: n(5, 3), max: 2, want: "action=wait reason=cap held=3,5"},
		{name: "a full cap names its holders on the PR side", state: State{PRs: []PR{onePR(70, 7, StageQA)}}, leased: n(5, 3), max: 2,
			want: "action=wait reason=cap held=3,5"},
		{name: "the lowest passed-over PR answers", state: State{PRs: []PR{handedOff, onCI}}, want: "action=wait reason=human-merge pr=20 issue=18"},
		{name: "a blocked PR alone", state: State{PRs: []PR{blockedPR}, Blocked: on12}, want: "action=wait reason=blocked issue=9 pr=12 on=both"},
		{name: "an owner PR alone", state: State{PRs: []PR{ownerPR}, Owners: which(11, "", "unanswered")}, want: "action=wait reason=owner issue=11 pr=14"},
		{name: "a blocked issue holds only itself", state: State{Queued: n(81), Blocked: []Mark{{"issue", 5}}}, want: start81},
		{name: "a blocked issue alone is named", state: State{Blocked: []Mark{{"issue", 5}}}, want: "action=wait reason=owner issue=5 on=issue"},
		{name: "everyone who waits for a person is named",
			state: State{PRs: []PR{blockedPR}, Blocked: append(slices.Clone(on12), Mark{"issue", 5}), Owners: which(3, "", "unanswered")},
			want:  "action=wait reason=blocked issue=9 pr=12 on=both also=3,5"},
		{name: "a block on a PR past the line cap holds the queue", state: State{Queued: n(81), Blocked: []Mark{{"PR", 50}}, PRTotal: 41},
			want: "action=wait reason=owner pr=50 on=pr"},
		{name: "PR 81 does not hold issue 81",
			state: State{PRs: []PR{onePR(81, 4, PRBlocked)}, Queued: n(81), Blocked: []Mark{{"PR", 81}}, Owners: which(81, "pr", "unanswered")}, want: start81},
		{name: "PR 81 does not hold the named issue 81", issue: 81,
			state: State{PRs: []PR{onePR(81, 4, PRBlocked)}, Queued: n(81), Blocked: []Mark{{"PR", 81}}, Owners: which(81, "pr", "unanswered")}, want: start81},
		{name: "a reply on issue 9 does not answer PR 9", state: State{PRs: []PR{askedPR(9, 4, StageQA)}, Owners: which(9, "issue", "answered")},
			want: "action=wait reason=owner issue=4 pr=9 also=9"},
		{name: "an open question holds its issue without the label", state: State{Queued: n(9, 81), Owners: which(9, "issue", "unanswered")}, want: start81},
		{name: "that issue alone is named", state: State{Queued: n(9), Owners: which(9, "issue", "unanswered")}, want: "action=wait reason=owner issue=9 on=issue"},
		{name: "a candidate blocked since the collect is skipped", state: State{Queued: n(8, 81)}, issues: []testIssue{issue(8, BlockedLabel)}, want: start81},
		{name: "a candidate asked about since the collect is skipped", state: State{Queued: n(8, 81)}, issues: []testIssue{issue(8, NeedsOwnerLabel)}, want: start81},
		{name: "a candidate asked about since the collect is named", state: State{Queued: n(8)}, issues: []testIssue{issue(8, NeedsOwnerLabel)},
			want: "action=wait reason=owner issue=8 on=issue"},
		{name: "the live label protects a named issue", issue: 8, issues: []testIssue{issue(8, NeedsOwnerLabel)}, want: "action=wait reason=owner issue=8 on=issue"},
		{name: "an answered question on a spec-parked issue", issue: 11,
			state: State{PRs: []PR{ownerPR}, Blocked: []Mark{{"issue", 11}}, Owners: which(14, "", "answered"), SpecParked: n(11)},
			want:  "action=wait reason=owner issue=11 pr=14 on=issue hint=spec-unusable"},
		{name: "a held issue is asked about first",
			state: State{PRs: []PR{blockedPR, ownerPR}, Queued: n(81, 82), Held: n(82), Blocked: on12, Owners: which(82, "", "unanswered")},
			want:  "action=ask-owner issue=82 question=which db?"},
		{name: "a full cap passes over no human-merge PR", state: State{PRs: []PR{handedOff}, Queued: n(81)}, leased: n(3, 5), max: 2,
			want: "action=wait reason=human-merge pr=20 issue=18"},
		{name: "a full cap passes over no blocked PR", state: State{PRs: []PR{blockedPR}, Queued: n(81), Blocked: on12}, leased: n(3, 5), max: 2,
			want: "action=wait reason=blocked issue=9 pr=12 on=both"},
		{name: "a named blocked PR", issue: 9, issues: []testIssue{issue(9, BlockedLabel)},
			state: State{PRs: []PR{blockedPR, ownerPR}, Queued: n(81), Blocked: on12, Owners: which(14, "", "unanswered")},
			want:  "action=wait reason=blocked issue=9 pr=12 on=both"},
		{name: "a named owner PR", issue: 11, state: State{PRs: []PR{blockedPR, ownerPR}, Queued: n(81), Blocked: on12, Owners: which(14, "", "unanswered")},
			want: "action=wait reason=owner issue=11 pr=14"},
		{name: "a question on the named issue itself", issue: 11,
			state: State{PRs: []PR{blockedPR, ownerPR}, Queued: n(81), Blocked: on12, Owners: which(11, "", "unanswered")},
			want:  "action=ask-owner issue=11 question=which db?"},
		{name: "a draft that is ready is not passed over", state: State{PRs: []PR{onePR(20, 18, PRReady), onePR(22, 19, StageQA)}, Queued: n(81)},
			want: "action=wait reason=draft pr=20 issue=18"},
		{name: "a due hand-off behind a blocked PR", state: State{PRs: []PR{blockedPR, due}, Blocked: on12}, want: "action=wait reason=human-merge pr=20 issue=18"},
		{name: "a due hand-off before ready work", state: State{PRs: []PR{due}, Queued: n(81)}, want: "action=wait reason=human-merge pr=20 issue=18"},
		{name: "a leased PR is passed over", state: State{PRs: []PR{onePR(20, 18, StageQA), onePR(22, 19, StageDocs)}}, leased: n(18),
			want: "action=dispatch stage=docs pr=22 issue=19"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := provider(append([]testIssue{issue(81, ReadyLabel)}, c.issues...), map[string]string{"view-issue.json": `{"body": ""}`})
			if c.max == 0 {
				c.max = 4
			}
			r := &Router{Reads: f.reads(), Options: RouteOptions{Issue: c.issue, MaxParallel: c.max, Leased: c.leased}}
			for range goldenRuns {
				got, err := r.Next(context.Background(), &c.state)
				equalText(t, "next", answer(t, got, err), c.want)
			}
		})
	}
	where := Where(&State{PRs: []PR{blockedPR, due}, Blocked: on12})
	equalText(t, "where", where[len(where)-1], "next: wait (human-merge) on PR #20 (#18)")
}

// ── the stage of a PR ────────────────────────────────────────────────────────

const allApprovals = "qa:pass,docs:done,review:approved,security:approved,adversarial:approved"

// stageCase is PR 7 of issue 3 under one configuration.
type stageCase struct {
	name   string
	config string // empty declares nothing
	labels string
	roles  string // empty is the policy's own
	draft  bool
	set    func(*CollectOptions)
	files  map[string]string
	want   string
	never  string // a verb that must not be read
	once   string // a call that must be made exactly once
}

func (c stageCase) collect(t *testing.T) (PR, *fakeProvider) {
	t.Helper()
	var labels []string
	if c.labels != "" {
		labels = strings.Split(c.labels, ",")
	}
	pr := with(with(prRow(7, "fix/issue-3", labels...), "headRefOid", headA), "isCrossRepository", false)
	f := provider(nil, map[string]string{
		"list-prs.json": asJSON([]row{with(pr, "isDraft", c.draft)}), "list-issues.json": "[]", "list-needs-owner.json": "[]",
		"check-approval-sha.rc": "0", "pr-mergeable.rc": "0", "pr-checks-required.rc": "0", "pr-files.rc": "0", "required-roles.rc": "0",
	})
	for name, text := range c.files {
		f.files[name] = text
	}
	text := c.config
	if text == "" {
		text = "{}"
	}
	o := CollectOptions{
		Policy: policyOf(t, text), MergeAuto: true, PRDraft: c.draft, BaseBranch: "main",
		TalosLabels: DefaultTalosLabels(), BranchPrefixes: DefaultBranchPrefixes(),
	}
	if c.roles != "" {
		o.Roles = splitRoles(c.roles, "")
	}
	if c.set != nil {
		c.set(&o)
	}
	s, err := f.reads().Collect(context.Background(), o)
	if err != nil {
		t.Fatalf("%s: %v", c.name, err)
	}
	if len(s.PRs) != 1 {
		t.Fatalf("%s: %d PRs", c.name, len(s.PRs))
	}
	return s.PRs[0], f
}

func (c stageCase) check(t *testing.T) {
	t.Helper()
	p, f := c.collect(t)
	equalText(t, "the stage", p.Stage, c.want)
	if c.never != "" && f.count(c.never) != 0 {
		t.Errorf("%s was read: %q", c.never, f.calls)
	}
	if c.once != "" && f.count(c.once) != 1 {
		t.Errorf("%s was read %d times", c.once, f.count(c.once))
	}
}

// The cases of test-stage-flow.sh and test-required-when-835.sh.
func TestStageFlow(t *testing.T) {
	const (
		every    = "qa,docs,reviewer,security,adversarial"
		qaLast   = `"stages": ["validator", "pm", "developer", "docs", "reviewer", "qa"]`
		docsDiff = `{"pipeline": {` + qaLast + `, "stage_when": {"docs": ["diff_touches:docs/**"]}}}`
		needsQA  = `{"pipeline": {` + qaLast + `, "stage_when": {"qa": ["labels:needs-qa"]}}}`
		review   = `{"pipeline": {"stages": ["reviewer"], "stage_when": {"reviewer": ["labels:needs-review"]}}, "roles": {"required_when": {"reviewer": ["src/**"]}}}`
		noDocs   = `{"pipeline": {"stages": ["developer", "docs"]}, "roles": {"docs": false}}`
		narrowed = `{"roles": {"docs": false, "required_when": {"security": ["src/**"]}}}`
		noQA     = "docs:done,review:approved,security:approved,adversarial:approved"
	)
	type files = map[string]string
	local := func(o *CollectOptions) { o.ReadyGate = "qa-local" }
	fixFirst := func(o *CollectOptions) { o.FixOnFirstFindings = true }
	manual := func(o *CollectOptions) { o.MergeAuto = false }
	waiver := func(head, skipped string) files {
		return files{"required-roles.json": "required-roles head=" + head + " roles=reviewer skipped=" + skipped + " reason=no-match matched=- matched_count=0\n"}
	}
	for _, c := range []stageCase{
		{name: "the default order starts with qa", roles: every, want: "qa"},
		{name: "a declared order is honoured", config: `{"pipeline": {` + qaLast + `}}`, roles: "qa,docs,reviewer", want: "docs"},
		{name: "an omitted stage is not dispatched", config: `{"pipeline": {"stages": ["validator", "pm", "developer", "reviewer", "qa"]}}`,
			labels: "qa:pass,review:approved,security:approved,adversarial:approved", roles: every, want: "merge"},
		{name: "a diff condition that does not match skips", config: docsDiff, roles: "qa,docs,reviewer", files: files{"pr-files.json": "src/app.ts\n"},
			want: "reviewer", once: "pr-files 7"},
		{name: "a diff condition that matches keeps", config: docsDiff, roles: "qa,docs,reviewer", files: files{"pr-files.json": "docs/guide.md\n"}, want: "docs"},
		{name: "a failed diff read never skips", config: docsDiff, roles: "qa,docs,reviewer", files: files{"pr-files.rc": "1", "pr-files.json": "src/app.ts\n"}, want: "docs"},
		{name: "two conditions share one diff", roles: "docs,reviewer", files: files{"pr-files.json": "src/app.ts\n"}, want: "reviewer", once: "pr-files 7",
			config: `{"pipeline": {"stages": ["docs", "reviewer"], "stage_when": {"docs": ["diff_touches:docs/**"], "reviewer": ["diff_touches:src/**"]}}}`},
		{name: "a draft that misses only qa is ready", labels: noQA, roles: every, draft: true, want: "ready"},
		{name: "qa-local runs qa on that draft", labels: noQA, roles: every, draft: true, set: local, want: "qa"},
		{name: "a qa condition skips the local gate", config: needsQA, labels: noQA, roles: every, draft: true, set: local, want: "ready"},
		{name: "a qa condition that holds keeps the local gate", config: needsQA, labels: "needs-qa," + noQA, roles: every, draft: true, set: local, want: "qa"},
		{name: "a qa condition skips qa when it is last", config: needsQA, labels: noQA, roles: every, set: fixFirst, want: "merge"},
		{name: "a qa condition that holds keeps qa when it is last", config: needsQA, labels: "needs-qa," + noQA, roles: every, set: fixFirst, want: "qa"},
		{name: "an omitted qa does not return through the draft gate", config: noDocs, roles: "qa", draft: true, set: local, want: "ready"},
		{name: "an omitted qa does not return as the last stage", config: noDocs, roles: "qa", set: fixFirst, want: "merge"},
		{name: "old labels reactivate nothing", config: noDocs, labels: "qa:pass,docs:done", roles: "-", want: "merge", never: "check-approval-sha"},
		{name: "a review its labels exclude needs no waiver", config: review, want: "merge", never: "required-roles"},
		{name: "a review its labels include looks for a waiver", config: review, labels: "needs-review", want: "reviewer", once: "required-roles 7"},
		{name: "a waiver skips the role it names", config: narrowed, labels: "qa:pass,review:approved", files: waiver(headA, "security"), want: "merge"},
		{name: "a waiver of another head skips nothing", config: narrowed, labels: "qa:pass,review:approved",
			files: waiver(strings.Repeat("b", 40), "security"), want: "security"},
		{name: "a waiver that contradicts itself skips nothing", config: narrowed, labels: "qa:pass,review:approved",
			files: waiver(headA, "reviewer,security"), want: "security"},
		{name: "a blocked PR", labels: BlockedLabel + "," + allApprovals, want: "blocked", never: "check-approval-sha"},
		{name: "merge.auto off ends at the human", labels: allApprovals, set: manual, want: "human-merge"},
		{name: "an older version's hand-off no longer parks a merge.auto PR", labels: allApprovals + "," + ApprovedLabel, want: "merge"},
	} {
		t.Run(c.name, c.check)
	}

	// A human-merge PR waits on Talos until it carries pipeline:approved.
	p, _ := stageCase{labels: allApprovals, set: manual}.collect(t)
	q, _ := stageCase{labels: allApprovals + "," + ApprovedLabel, set: manual}.collect(t)
	if !p.HandoffDue || q.HandoffDue {
		t.Errorf("the hand-off is due: %t before pipeline:approved, %t after", p.HandoffDue, q.HandoffDue)
	}

	ctx := context.Background()
	active := func(text, diff string, labels []string) string {
		f := provider(nil, map[string]string{"pr-files.json": diff})
		policy := policyOf(t, text)
		roles, err := f.reads().ActiveRoles(ctx, policy, 7, labels)
		if err != nil {
			t.Fatal(err)
		}
		lines := policy.FlowLines(roles)
		return lines[len(lines)-1]
	}
	equalText(t, "a diff that does not match", active(docsDiff, "src/app.ts\n", []string{}), "active=reviewer,qa")
	equalText(t, "a diff that matches", active(docsDiff, "docs/guide.md\n", []string{}), "active=docs,reviewer,qa")
	optIn := `{"pipeline": {"stages": ["qa", "docs", "adversarial"], "stage_when": {"adversarial": ["labels:review"]}},
		"roles": {"qa": false, "docs": false, "adversarial": true}}`
	equalText(t, "known labels", active(optIn, "", []string{}), "active=-")
	equalText(t, "unknown labels skip nothing", active(optIn, "", nil), "active=adversarial")
}

// The cases of test-queue-conflict-route-1235.sh and
// test-conflict-draft-no-qa-1258.sh.
func TestConflictRouting(t *testing.T) {
	type files = map[string]string
	required := func(o *CollectOptions) { o.RequiredChecks = true }
	manual := func(o *CollectOptions) { o.MergeAuto, o.RequiredChecks = false, true }
	cases := []stageCase{
		{name: "a conflicting PR with pending checks", set: required, files: files{"pr-checks-required.rc": "2", "pr-mergeable.rc": "1"}, want: "merge", once: "pr-mergeable 7"},
		{name: "a conflicting draft", draft: true, files: files{"pr-mergeable.rc": "1"}, want: "merge", once: "pr-mergeable 7"},
		{name: "a conflicting draft that misses qa", labels: "docs:done,review:approved,security:approved", draft: true, files: files{"pr-mergeable.rc": "1"}, want: "merge"},
		{name: "merge.auto off reads no conflict", set: manual, files: files{"pr-checks-required.rc": "2", "pr-mergeable.rc": "1"}, want: "ci", never: "pr-mergeable"},
		{name: "merge.auto off reads no conflict of a draft", draft: true, set: manual, files: files{"pr-mergeable.rc": "1"}, want: "ready", never: "pr-mergeable"},
		{name: "green checks", set: required, files: files{"pr-mergeable.rc": "1"}, want: "merge", never: "pr-mergeable"},
		{name: "red checks", set: required, want: "merge", never: "pr-mergeable",
			files: files{"pr-mergeable.rc": "1", "pr-checks-required.rc": "1", "pr-checks-required.err": "pr-checks-required: failed: build\n"}},
	}
	for _, rc := range []string{"0", "2", "3"} {
		cases = append(cases,
			stageCase{name: "pending checks, pr-mergeable exit " + rc, set: required, files: files{"pr-checks-required.rc": "2", "pr-mergeable.rc": rc}, want: "ci"},
			stageCase{name: "a draft, pr-mergeable exit " + rc, draft: true, files: files{"pr-mergeable.rc": rc}, want: "ready"})
	}
	for _, c := range cases {
		if c.labels == "" {
			c.labels = allApprovals
		}
		t.Run(c.name, c.check)
	}

	// What the unfinished checks are is on the line.
	for _, c := range []struct{ rc, stderr, want string }{
		{"2", "pr-checks-required: pending or missing: build, lint\n", " checks=build, lint"},
		{"2", "pr-checks-required: pending or missing: build\npr-checks-required: missing: head=" + headA + " build\n", " state=missing head=" + headA + " checks=build"},
		{"2", "pr-checks-required: missing: head=" + strings.Repeat("b", 40) + " build\n", " checks=build"},
		{"2", "pr-checks-required: unread: the answer was cut\n", " state=unread"},
		{"4", "", " state=unread"},
		{"2", "", ""},
	} {
		p, _ := stageCase{labels: allApprovals, set: required, files: files{"pr-checks-required.rc": c.rc, "pr-checks-required.err": c.stderr}}.collect(t)
		a, err := StageAction(p, &State{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		equalText(t, c.stderr, a.String(), "action=wait reason=ci pr=7 issue=3"+c.want)
	}
}

// ── the issue stages ─────────────────────────────────────────────────────────

func TestInvalidFlowStops(t *testing.T) {
	for text, want := range map[string]string{
		`{"pipeline": {"stages": "qa"}}`:                                                      "unknown-stage stage=-",
		`{"pipeline": {"stages": ["qa", "", "docs"]}}`:                                        "unknown-stage stage=-",
		`{"pipeline": {"stages": ["qa\nsecurity"]}}`:                                          "unknown-stage stage=-",
		`{"pipeline": {"stages": ["validator", "merge"]}}`:                                    "not-a-stage stage=merge",
		`{"pipeline": {"stages": ["validator", "nope"]}}`:                                     "unknown-stage stage=nope",
		`{"pipeline": {"stages": ["validator", "qa", "qa"]}}`:                                 "cycle stage=qa",
		`{"pipeline": {"stage_when": {"qa": "labels:x"}}}`:                                    "bad-condition stage=qa",
		`{"pipeline": {"stage_when": {"pm": ["diff_touches:src/**"]}}}`:                       "bad-condition stage=pm",
		`{"pipeline": {"stage_when": {"docs": ["nokind:x"]}}}`:                                "bad-condition stage=docs",
		`{"pipeline": {"stages": ["validator", "qa"], "stage_when": {"docs": ["labels:x"]}}}`: "unknown-stage stage=docs",
		`{"roles": {"qa": "unknown"}}`:                                                        "bad-condition stage=qa",
	} {
		_, err := PolicyFromLookup(config(text))
		if err == nil {
			t.Errorf("%s is accepted", text)
			continue
		}
		equalText(t, text, err.Error(), "flow-invalid reason="+want)
	}
	_, err := PolicyFromLookup(config(`{"pipeline": {"stages": ["validator", "qw"]}}`))
	equalText(t, "the stop line", StopFor(err).String(), "stop reason=config-invalid detail=unknown-stage:qw")

	// A PR that stood at a stage before it was switched off is not dispatched.
	off := policyOf(t, `{"roles": {"qa": false}}`)
	if _, err = PRSide(&State{PRs: []PR{onePR(7, 3, StageQA)}}, off, RouteOptions{MaxParallel: 1}); err == nil {
		t.Fatal("a stage that is off is dispatched")
	}
	equalText(t, "a stage that is off", err.Error(), "stop reason=state-unavailable")
	f := provider(nil, nil)
	for _, roles := range [][]string{{"pm", "pm"}, {"unrecognized"}, {"qa"}} {
		r := &Router{Reads: f.reads(), Options: RouteOptions{MaxParallel: 1, Roles: roles}}
		got, err := r.Next(context.Background(), &State{Queued: []int{3}})
		if line := answer(t, got, err); !strings.HasPrefix(line, "stop reason=config-invalid detail=") {
			t.Errorf("roles %v: %s", roles, line)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("an invalid flow reads the provider: %q", f.calls)
	}
}

// The issue-side cases of test-stage-flow.sh.
func TestIssueStageOrder(t *testing.T) {
	const pmDev = `{"pipeline": {"stages": ["pm", "developer"]}}`
	validate := `{"pipeline": {"stage_when": {"validator": ["labels:validate"]}}}`
	for _, c := range []struct {
		name, config string
		labels       []string
		walk         bool // an untargeted walk
		spec         string
		state        State
		want         string
		never        string
		calls        []string // all of them, when set
	}{
		{name: "a condition that skips pm", config: `{"pipeline": {"stages": ["pm", "developer"], "stage_when": {"pm": ["labels:epic"]}}}`,
			labels: []string{ConfirmedLabel}, want: "developer issue=3", never: "has-spec"},
		{name: "a usable spec skips pm", config: pmDev, labels: []string{ConfirmedLabel}, want: "developer issue=3",
			calls: []string{"view-issue 3", "has-spec 3", "spec-usable --no-mapping 3"}},
		{name: "a usable spec with QA requires mapping", config: `{"pipeline": {"stages": ["pm", "developer", "qa"]}}`,
			labels: []string{ConfirmedLabel}, want: "developer issue=3",
			calls: []string{"view-issue 3", "has-spec 3", "spec-usable 3"}},
		{name: "a skipped validator goes on to the planner", config: validate, labels: []string{ReadyLabel, "epic"}, walk: true,
			want: "planner issue=3", calls: []string{"view-issue 3"}},
		{name: "a validator whose condition holds", config: validate, labels: []string{ReadyLabel, "epic", "validate"}, want: "validator issue=3"},
		{name: "a ready issue goes on to the designer", config: validate, labels: []string{ReadyLabel}, want: "designer issue=3"},
		{name: "a ready issue with an open PR leaves the lane free", config: validate, labels: []string{ReadyLabel, "epic"}, walk: true,
			state: State{Queued: []int{3, 4}, PRs: []PR{onePR(19, 3, StageQA)}}, want: "planner issue=4"},
		{name: "a declared threat pass before the design", config: `{"pipeline": {"stages": ["threat", "designer", "developer"]}}`,
			labels: []string{DevLabel}, want: "threat issue=3"},
		{name: "finished spec stages", config: `{"pipeline": {"stages": ["threat", "designer", "developer"]}}`, spec: "## Threat model\n## Design",
			labels: []string{DevLabel}, want: "developer issue=3", calls: []string{"view-issue 3", "view-issue 3 --spec"}},
		{name: "a designer without a developer", config: `{"pipeline": {"stages": ["designer", "pm"]}}`, labels: []string{ConfirmedLabel},
			want: "designer issue=3", never: "has-spec"},
		{name: "a developer that comes first", config: `{"pipeline": {"stages": ["developer", "pm", "designer", "threat"]}}`, labels: []string{ConfirmedLabel},
			want: "developer issue=3", calls: []string{"view-issue 3"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.spec == "" {
				c.spec = "auth"
			}
			if c.state.Queued == nil {
				c.state = State{Queued: []int{3}}
			}
			f := provider(nil, map[string]string{
				"view-issue.json": asJSON(row{"labels": c.labels}), "has-spec.rc": "0", "read-attempt.json": "stage= count=0 total=0\n",
				"view-issue.3.spec.json": asJSON(row{"comments": []row{{"body": c.spec}}}),
			})
			r := &Router{Policy: policyOf(t, c.config), Reads: f.reads(), Options: RouteOptions{
				Issue: 3, MaxParallel: 1, PMSkip: true, Criteria: f, RiskAreas: []string{"auth"},
				Roles: []string{StageValidator, StagePlanner, StagePM, StageDesigner},
			}}
			if c.walk {
				r.Options.Issue = 0
			}
			got, err := r.IssueSide(context.Background(), &c.state)
			equalText(t, "the stage", answer(t, got, err), "action=dispatch stage="+c.want)
			if c.never != "" && f.count(c.never) != 0 {
				t.Errorf("%s was read: %q", c.never, f.calls)
			}
			if c.calls != nil {
				trimmed := each(f.calls, func(s string) string { return strings.TrimSuffix(s, " ") })
				equalLines(t, "the calls", trimmed, c.calls)
			}
		})
	}

	// For an epic with no spec, the first enabled role owns the next step.
	order := []string{StageValidator, StagePlanner, StagePM, StageDesigner}
	for mask := 0; mask < 1<<len(order); mask++ {
		roles, want := row{}, StageDeveloper
		for i, role := range order {
			on := mask&(1<<i) != 0
			roles[role] = on
			if on && want == StageDeveloper {
				want = role
			}
		}
		f := provider(nil, map[string]string{
			"view-issue.json": asJSON(row{"labels": []string{ReadyLabel, "epic"}}), "read-attempt.json": "stage= count=0 total=0\n",
			"view-issue.3.spec.json": `{"comments": [{"body": "auth"}]}`,
		})
		r := &Router{Policy: policyOf(t, asJSON(row{"roles": roles})), Reads: f.reads(), Options: RouteOptions{Issue: 3, MaxParallel: 1}}
		got, err := r.IssueSide(context.Background(), &State{Queued: []int{3}})
		equalText(t, fmt.Sprint(roles), answer(t, got, err), "action=dispatch stage="+want+" issue=3")
	}

	// A stage that already ran on this very spec without a result is a person's.
	spec := asJSON(row{"title": "t", "body": "auth", "labels": []string{DevLabel}, "comments": []row{{"body": "auth"}}})
	key, err := ThreatKey([]byte(spec))
	if err != nil {
		t.Fatal(err)
	}
	f := provider(nil, map[string]string{"view-issue.json": spec, "read-attempt.json": "stage=threat count=1 total=4 key=" + key + "\n"})
	r := &Router{Reads: f.reads(), Options: RouteOptions{Issue: 3, MaxParallel: 1, RiskAreas: []string{"auth"}}}
	got, err := r.Next(context.Background(), &State{})
	equalText(t, "a threat pass without a result", answer(t, got, err), "stop reason=threat-unresolved issue=3")
	equalText(t, "its class", string(got.Stop.Class()), string(ClassPerson))
}

// ── resource slots and risk (test-parallel-overlap-830.sh) ───────────────────

func TestResourceSlots(t *testing.T) {
	ctx := context.Background()
	free := func(raw string) map[string]int {
		slots, err := ParseSlots(raw)
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		return slots
	}
	for _, raw := range []string{"not-json", "{}", "[]", `{"inference":true}`, `{"cpu":-1}`, `{"memory":0.5}`, `{"ci":"1"}`,
		`{"provider":0,"provider":1}`, `{"secret-key":1}`, `{"cpu":1} {}`} {
		if slots, err := ParseSlots(raw); err == nil {
			t.Errorf("%s is read as %v", raw, slots)
		}
	}
	busy := &State{Queued: []int{2, 3}, Inflight: []int{1}}
	for _, name := range []string{"provider", "inference", "cpu", "memory", "ci"} {
		f, why := provider(nil, nil), []string{}
		r := &Router{Reads: f.reads(), Options: RouteOptions{MaxParallel: 4, Leased: []int{1}, HighRiskFirst: true,
			Slots: free(`{"` + name + `":0}`), Explain: func(l string) { why = append(why, l) }}}
		got, err := r.IssueSide(ctx, busy)
		equalText(t, name, answer(t, got, err), "action=wait reason=cap hint=resource:"+name)
		equalLines(t, "the reason of "+name, why, []string{"schedule resources=" + name})
		if len(f.calls) != 0 {
			t.Errorf("nothing can start, yet it reads %q", f.calls)
		}
	}

	walk := func(s *State, o RouteOptions, issues ...testIssue) (string, []string, *fakeProvider) {
		t.Helper()
		f, why := provider(issues, nil), []string{}
		o.Explain = func(l string) { why = append(why, l) }
		if o.Roles == nil {
			o.Roles = []string{StageValidator}
		}
		r := &Router{Reads: f.reads(), Options: o}
		got, err := r.IssueSide(ctx, s)
		return answer(t, got, err), why, f
	}
	one := issue(1, DevLabel).text(touches("scripts/a.sh"))
	two := issue(2, ReadyLabel).text(touches("scripts/b.sh"))
	three := issue(3, ReadyLabel).text(touches("db/migrations/0042_private.sql"))
	risky := RouteOptions{MaxParallel: 2, Leased: []int{1}, HighRiskFirst: true, Slots: free(`{"ci":1,"cpu":1,"memory":1,"provider":1,"inference":1}`)}
	got, why, f := walk(busy, risky, one, two, three)
	equalText(t, "a migration wins a tie", got, "action=dispatch stage=validator issue=3")
	equalLines(t, "one read per issue", f.calls, []string{"view-issue 1", "view-issue 2", "view-issue 3"})
	if !slices.Contains(why, "schedule issue=3 risk=migration") || strings.Contains(strings.Join(why, "\n"), "private") {
		t.Errorf("the reasons: %q", why)
	}
	got, why, _ = walk(busy, risky, one.text(touches("db/migrations/0041_a.sql")), two, three)
	equalText(t, "an overlap demotes a risky issue", got, "action=dispatch stage=validator issue=2")
	if !slices.Contains(why, "schedule issue=3 overlap=demoted") {
		t.Errorf("the reasons: %q", why)
	}
	byArea := RouteOptions{MaxParallel: 2, HighRiskFirst: true, RiskAreas: []string{"auth"}}
	queued := &State{Queued: []int{2, 3}}
	page := issue(2, ReadyLabel).text(touches("web/index.html"))
	got, why, _ = walk(queued, byArea, page, issue(3, ReadyLabel, "area:AUTH").text(touches("web/login.html")))
	equalText(t, "an area label is a risk", got, "action=dispatch stage=validator issue=3")
	if !slices.Contains(why, "schedule issue=3 risk=area") {
		t.Errorf("the reasons: %q", why)
	}
	got, _, f = walk(&State{Queued: []int{2, 3}, Priority: map[int]int{2: 0, 3: 1}}, byArea, page, issue(3, ReadyLabel).text(touches("src/auth.py")))
	equalText(t, "risk never jumps priority", got, "action=dispatch stage=validator issue=2")
	equalLines(t, "an untied choice is read alone", f.calls, []string{"view-issue 2"})

	resumes := &State{Queued: []int{2, 3}, Inflight: []int{1, 4}}
	four := issue(4, ConfirmedLabel)
	got, _, _ = walk(resumes, RouteOptions{MaxParallel: 4, Slots: free(`{"ci":0,"inference":0}`)}, one, four)
	equalText(t, "a hard limit comes before ci", got, "action=wait reason=cap hint=resource:inference")
	noCI := RouteOptions{MaxParallel: 4, Slots: free(`{"ci":0}`), Roles: []string{StagePM}}
	got, _, f = walk(resumes, noCI, one, four)
	equalText(t, "spec work goes on without ci", got, "action=dispatch stage=pm issue=4")
	equalLines(t, "no reads to rank the queue", f.calls, []string{"view-issue 1", "view-issue 4"})
	got, _, _ = walk(&State{Inflight: []int{1}}, noCI, one)
	equalText(t, "a developer waits for ci", got, "action=wait reason=cap hint=resource:ci")
	noCI.Issue = 1
	got, _, _ = walk(&State{Inflight: []int{1}}, noCI, one)
	equalText(t, "a pin does not get past ci", got, "action=wait reason=cap hint=resource:ci")
}

// ── reads that fail ──────────────────────────────────────────────────────────

type notStarted struct{}

func (notStarted) Do(context.Context, string, []string, []byte) ([]byte, error) {
	return nil, errors.New("no such file")
}

func TestReadsFailClosed(t *testing.T) {
	ctx := context.Background()
	o := CollectOptions{TalosLabels: DefaultTalosLabels(), BranchPrefixes: DefaultBranchPrefixes(), BaseBranch: "main"}
	stop := func(r *Reads) string {
		t.Helper()
		s, err := r.Collect(ctx, o)
		if err == nil || s != nil {
			t.Fatalf("a failed collect gave %v, %v", s, err)
		}
		return StopFor(err).String()
	}
	empty := map[string]string{"list-prs.json": "[]", "list-issues.json": "[]", "list-needs-owner.json": "[]"}

	slow := provider(nil, empty)
	slow.hang = "list-prs"
	r := slow.reads()
	r.PhaseDeadline = 20 * time.Millisecond
	equalText(t, "a read past the deadline", stop(r), "stop reason=state-unavailable detail=list-prs:deadline")
	r.PhaseDeadline, r.CallTimeout = time.Minute, 20*time.Millisecond
	equalText(t, "a read past its own limit", stop(r), "stop reason=state-unavailable detail=list-prs:deadline")
	for _, c := range []struct{ verb, rc, stderr, want string }{
		{"list-issues", "1", "gh: stub (HTTP 500)", "stop reason=state-unavailable detail=list-issues:failed"},
		{"list-prs", "1", "gh: stub (HTTP 401)", "stop reason=state-unavailable detail=list-prs:auth"},
		{"list-prs", "7", "x: rate-limited reset=1790000000", "stop reason=rate-limited reset=1790000000"},
	} {
		f := provider(nil, empty)
		f.files[c.verb+".rc"], f.files[c.verb+".err"] = c.rc, c.stderr
		equalText(t, c.stderr, stop(f.reads()), c.want)
	}
	equalText(t, "a verb that did not start", stop(&Reads{Client: notStarted{}}), "stop reason=state-unavailable detail=list-prs:failed")

	limited := &Stop{Reason: StopRateLimited, Reset: 1790000000}
	wait, ok := limited.RetryAction(1789999990)
	equalText(t, "the wait of a rate limit", wait.String(), "action=wait reason=rate-limited retry_after_s=10")
	if !ok || limited.Class() != ClassRetry {
		t.Errorf("a rate limit is class %s", limited.Class())
	}

	// A spec check that hangs is not an issue without a spec.
	f := provider([]testIssue{issue(3, ConfirmedLabel)}, nil)
	f.hang = "has-spec"
	r = f.reads()
	r.PhaseDeadline = 20 * time.Millisecond
	router := &Router{Reads: r, Options: RouteOptions{Issue: 3, MaxParallel: 1, PMSkip: true, Criteria: f}}
	got, err := router.Next(ctx, &State{})
	equalText(t, "a spec check that hangs", answer(t, got, err), "stop reason=state-unavailable")

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := provider(nil, empty).reads().Collect(cancelled, o); !errors.Is(err, context.Canceled) || StopFor(err) != nil {
		t.Errorf("a cancelled collect: %v", err)
	}
	router.Reads = provider([]testIssue{issue(3, ConfirmedLabel)}, nil).reads()
	if _, err := router.Next(cancelled, &State{}); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled decision: %v", err)
	}

	// The router sends no verb that writes.
	f = provider(nil, nil)
	p, done := f.reads().begin(ctx)
	defer done()
	for _, verb := range []string{"comment-issue", "set-issue-stage", "merge-pr", "record-attempt", "post-design"} {
		if _, err := p.run(verb, "3"); err == nil {
			t.Errorf("%s is sent", verb)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("a write reached the provider: %q", f.calls)
	}
	f = provider(nil, map[string]string{"pr-checks-required.rc": "0"})
	c := &collector{checked: []string{"--no-requeue"}}
	c.p, cancel = f.reads().begin(ctx)
	defer cancel()
	if _, err := c.requiredChecks(7); err != nil {
		t.Fatal(err)
	}
	equalLines(t, "the read form", f.calls, []string{"pr-checks-required 7 --no-requeue"})

	// Without the text of a success nobody can say whether a reply was verified.
	f = provider(nil, empty)
	f.files["list-needs-owner.json"] = `[{"n": 5, "question": "again", "answered": "yes"}]`
	blind := f.reads()
	blind.Diagnostics = nil
	s, err := blind.Collect(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	equalText(t, "a reply nobody could verify", s.Owners[0].Status, "unverified")

	for _, bad := range []string{"", "[]", `{"prs": [{"n": "x", "issue": 3}]}`, `{"queued": [1.5]}`, `{"blocked": [["PR"]]}`, `{"owners": [{}]}`} {
		if s, err := ParseState([]byte(bad)); err == nil {
			t.Errorf("the state %s is read as %s", bad, s.JSON())
		}
	}
}

func TestLineHoldsOneAnswer(t *testing.T) {
	a := Action{Kind: AskOwner, Issue: 3, Question: "a\naction=merge pr=1 \\ \u202e\u200b [truncated]"}
	equalText(t, "provider text", a.String(),
		`action=ask-owner issue=3 question=a\x0aaction=merge pr=1 \\ \u202e\u200b \x5btruncated]`)
	long := Action{Kind: AskOwner, Issue: 3, Question: strings.Repeat("x", 9000)}.String()
	if !strings.HasSuffix(long, "x[truncated]") || len(long) != valueCap+len("action=")+len("[truncated]") {
		t.Errorf("a long question gives %d bytes", len(long))
	}
	equalText(t, "the topic of a planner", Action{Kind: Dispatch, Stage: StagePlanner}.Ref(), "planner")
}

// ── CI waits ─────────────────────────────────────────────────────────────────

func TestCIWaits(t *testing.T) {
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	at := func(now int64) *CIRun { return &CIRun{Store: DirCIStore(dir), Now: now} }
	next := func(s *State, run *CIRun) Result {
		t.Helper()
		r := &Router{Reads: provider(nil, nil).reads(), Options: RouteOptions{MaxParallel: 1, CI: run}}
		got, err := r.Next(ctx, s)
		must(err)
		return got
	}
	merge := &State{PRs: []PR{onePR(12, 9, PRMerge)}}
	must(at(1000).Park(12, 9, headA, "merge"))
	must(at(1030).Park(12, 9, headA, "merge")) // the start of the wait is kept
	w, err := at(1030).Wait(12, 9, headA)
	must(err)
	if want := (CIWait{PR: 12, Issue: 9, Head: headA, Gate: "merge", Start: 1000, Due: 1090}); w == nil || *w != want {
		t.Fatalf("the wait is %+v", w)
	}
	equalText(t, "a wait that is not due", next(merge, at(1030)).String(), "action=wait reason=ci pr=12 issue=9")
	if merge.PRs[0].Stage != PRMerge {
		t.Error("the caller's state was changed")
	}
	two := &State{PRs: []PR{onePR(12, 9, PRMerge), onePR(14, 11, StageDocs)}}
	equalText(t, "a parked PR is passed over", next(two, at(1030)).String(), "action=dispatch stage=docs pr=14 issue=11")
	equalText(t, "a merge wait does not hold qa", next(&State{PRs: []PR{onePR(12, 9, StageQA)}}, at(1030)).String(),
		"action=dispatch stage=qa pr=12 issue=9")
	got := next(merge, at(1100))
	equalText(t, "a wait that is due", got.String(), "action=merge pr=12 issue=9")
	if got.Due == nil || *got.Due != *w {
		t.Fatalf("the due wait is %+v", got.Due)
	}
	sleep := func(now int64) string {
		t.Helper()
		seconds, ok, err := at(now).SleepCap(merge, 0)
		must(err)
		return fmt.Sprint(seconds, ok)
	}
	equalText(t, "the sleep before a wait is due", sleep(1080), "10 true")
	equalText(t, "the sleep after it is due", sleep(1100), "60 true")
	still := func(want bool) {
		t.Helper()
		ok, err := at(1100).Confirm(*got.Due, headA)
		must(err)
		if ok != want {
			t.Errorf("the selected wait confirms as %t", ok)
		}
	}
	still(true)
	must(at(1100).Clear(12, 9, headA))
	still(false)
	equalText(t, "the sleep without a wait", sleep(1080), "0 false")

	pending := &State{PRs: []PR{onePR(12, 9, StageQA)}}
	must(at(1000).Park(12, 9, headA, "qa-pending"))
	equalText(t, "a qa that found ci pending", next(pending, at(1030)).String(), "action=wait reason=ci-pending pr=12 issue=9")
	repeat := at(1100)
	repeat.Ended = []CIHead{{12, headA}, {12, headA}}
	equalText(t, "a third qa of one head", next(pending, repeat).String(), "action=wait reason=ci-pending pr=12 issue=9 hint=ci-repeat")
	skip := at(1030)
	skip.SkipQA = true
	equalText(t, "a qa that does not wait for ci", next(pending, skip).String(), "action=dispatch stage=qa pr=12 issue=9")

	// A push ends the wait of the old head.
	w, err = at(1030).Wait(12, 9, strings.Repeat("b", 40))
	must(err)
	if _, statErr := os.Stat(filepath.Join(dir, "12")); w != nil || !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("the wait of an old head is kept: %+v, %v", w, statErr)
	}

	store := DirCIStore(dir)
	release, ok, err := store.TryLock(12)
	must(err)
	if _, again, err := store.TryLock(12); !ok || again || err != nil {
		t.Errorf("two holders of one lock: %t, %t, %v", ok, again, err)
	}
	release()

	must(os.WriteFile(filepath.Join(dir, "12"), []byte("x"), 0o600))
	equalText(t, "a record nobody can read", next(merge, at(1030)).String(), "stop reason=state-unavailable detail=ci-wait:failed")
}

// ── the sprint (test-next.sh) ────────────────────────────────────────────────

func TestSprint(t *testing.T) {
	value := func(field, start string, days int) row {
		return row{"__typename": "ProjectV2ItemFieldIterationValue", "startDate": start, "duration": days, "field": row{"name": field}}
	}
	item := func(n int, kind, state, repo string, values ...row) row {
		return row{
			"content":     row{"__typename": kind, "number": n, "state": state, "repository": row{"nameWithOwner": repo}},
			"fieldValues": row{"nodes": append([]row{{"__typename": "ProjectV2ItemFieldTextValue"}}, values...)},
		}
	}
	open := func(n int, values ...row) row { return item(n, "Issue", "OPEN", "acme/widget", values...) }
	page := func(items ...row) string {
		return asJSON(row{"data": row{"repositoryOwner": row{"projectV2": row{"items": row{"nodes": items}}}}}) + "\n"
	}
	now, past := value("Sprint", "2026-12-01", 14), value("Sprint", "2026-11-17", 14)
	quarter := value("Quarter", "2026-10-01", 90)
	pages := page(open(11, now), item(13, "Issue", "CLOSED", "acme/widget", now), item(14, "PullRequest", "OPEN", "acme/widget", now),
		row{"content": row{"__typename": "DraftIssue"}, "fieldValues": row{"nodes": []row{now}}},
		item(15, "Issue", "OPEN", "other/repo", now), open(16, past)) +
		page(open(17, value("Sprint", "2026-12-15", 14)), open(18, past, quarter), open(19), open(12, now),
			open(20, value("Sprint", "2026-12-05", 7)), open(21, value("Sprint", "2026-11-28", 7)), open(22, quarter))
	noon := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	for field, want := range map[string][]int{"": {11, 12, 20}, "Quarter": {18, 22}} {
		got, err := SprintItems([]byte(pages), "acme/widget", field, noon)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("field %q: %v, %v, want %v", field, got, err, want)
		}
	}
	for _, bad := range []string{"", `{"errors": [{"message": "no"}]}`, pages + "{", `{"data": {}}`} {
		if got, err := SprintItems([]byte(bad), "acme/widget", "", noon); err == nil {
			t.Errorf("an unreadable board reads as %v", got)
		}
	}

	issues := []row{}
	for n := 1; n < 6; n++ {
		if n == 4 {
			issues = append(issues, issueRow(n, ReadyLabel))
		} else {
			issues = append(issues, issueRow(n))
		}
	}
	pr := with(with(with(prRow(50, "fix/issue-5-x"), "isCrossRepository", false), "headRefOid", headA), "isDraft", false)
	collect := func(board map[string]string, sprint bool) (*State, *fakeProvider) {
		t.Helper()
		f := provider(nil, map[string]string{
			"list-issues.json": asJSON(issues), "list-prs.json": asJSON([]row{pr}), "list-needs-owner.json": "[]", "check-approval-sha.rc": "0",
			"list-assignees.json": `{"2": ["me"], "3": ["bob"], "4": ["me"], "5": ["me"]}`,
		})
		for name, text := range board {
			f.files[name] = text
		}
		s, err := f.reads().Collect(context.Background(), CollectOptions{
			Me: "me", Roles: []string{StageQA}, MergeAuto: true, BaseBranch: "main", Sprint: sprint,
			TalosLabels: []string{ReadyLabel, DevLabel, "qa:pass"}, BranchPrefixes: []string{"fix", "feat"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return s, f
	}
	s, _ := collect(map[string]string{"list-sprint.json": `{"issues": [1, 2, 3, 4, 5]}`}, true)
	const want = `"sprint": {"current": [1, 2, 3, 4, 5], "prefer": false, "unroutable": [{"n": 1, "why": ["unassigned", "no-label"]}, ` +
		`{"n": 2, "why": ["no-label"]}, {"n": 3, "why": ["theirs"], "owner": "bob"}]}}`
	if !strings.HasSuffix(string(s.JSON()), want) {
		t.Errorf("the state is %s", s.JSON())
	}
	where := Where(s)
	equalText(t, "the sprint line", where[len(where)-1], "sprint: #1 (unassigned, no label), #2 (no label), #3 (@bob)")
	base, f := collect(nil, false)
	if f.count("list-sprint") != 0 {
		t.Error("the board is read without being asked for")
	}
	for _, board := range []map[string]string{{"list-sprint.rc": "1"}, {"list-sprint.json": "not json"}} {
		s, f = collect(board, true)
		equalText(t, "a board that fails", string(s.JSON()), string(base.JSON()))
		if f.count("list-sprint") != 1 {
			t.Error("the board was not read")
		}
	}
	equalLines(t, "the preferred sprint goes first",
		each(PickOrder(&State{Priority: map[int]int{8: 0}, Sprint: &Sprint{Current: []int{9}, Prefer: true}}, []int{7}, []int{8, 9}), strconv.Itoa),
		[]string{"9", "8", "7"})
}

// ── the design gates (test-design-approval.sh, test-design-label.sh) ─────────

const designSpec = "**PM spec:** login\n\n**Acceptance criteria:**\n\n- [ ] AC1 a valid login starts a session (test)\n\n**Tests:** `tests/test-login.sh`"

func flowDesign(step string) string {
	return "\n\n## Design\nkind: flow\n```mermaid\nflowchart TD\n    login --> " + step + "\n```\nThe login ends in " + step + "."
}

// designIssue is the view-issue --spec document of issue 22.
type designIssue struct {
	labels                         []string
	specs, notes, events, feedback []row
	trust                          bool
	hidden                         bool // the label history could not be read
}

func said(who string, minute int, body string) row {
	return row{"author": row{"login": who}, "createdAt": fmt.Sprintf("2026-10-03T00:%02d:00Z", minute), "body": body}
}

func (d *designIssue) act(who string, minute int, action, label string) {
	d.events = append(d.events, row{"at": fmt.Sprintf("2026-10-03T00:%02d:30Z", minute), "label": label, "action": action, "actor": who, "human": true})
	d.labels = slices.DeleteFunc(d.labels, func(l string) bool { return l == label })
	if action == "add" {
		d.labels = append(d.labels, label)
	}
}

func (d *designIssue) json() string {
	doc := row{
		"number": 22, "title": "Login", "body": "Login flow.", "author": row{"login": "reporter"}, "labels": labelRows(d.labels), "state": "open",
		"comments": d.specs[max(len(d.specs)-1, 0):], "spec_comments": append([]row{}, d.specs...), "design_comments": append([]row{}, d.notes...),
		"design_feedback": append([]row{}, d.feedback...),
		"design_owner":    row{"agent": "talos", "trust": d.trust, "refused": false, "approvers": []string{"owner"}},
	}
	if !d.hidden {
		doc["design_events"] = append([]row{}, d.events...)
	}
	return asJSON(doc)
}

func (d *designIssue) gate(t *testing.T) DesignGate {
	t.Helper()
	g, err := OwnerDesignGate([]byte(d.json()))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func (d *designIssue) expect(t *testing.T, what string, state DesignState, hint string) {
	t.Helper()
	if g := d.gate(t); g.State != state || g.Hint != hint {
		t.Errorf("%s: %s %q (%s), want %s %q", what, g.State, g.Hint, g.Reason, state, hint)
	}
}

// sync does what the driver does with OwnerPlan and returns the note.
func (d *designIssue) sync(t *testing.T, minute int, afterDesigner bool) string {
	t.Helper()
	note, remove, add, err := OwnerPlan([]byte(d.json()), afterDesigner)
	if err != nil {
		t.Fatal(err)
	}
	if note != "" {
		d.notes = append(d.notes, said("talos", minute, note))
	}
	for _, l := range remove {
		d.act("talos", minute, "remove", l)
	}
	for _, l := range add {
		d.act("talos", minute, "add", l)
	}
	return note
}

func newDesignIssue(step string) *designIssue {
	return &designIssue{labels: []string{DevLabel}, trust: true, specs: []row{said("talos", 1, designSpec+flowDesign(step))}}
}

func requestedDesign(t *testing.T) *designIssue {
	t.Helper()
	d := newDesignIssue("session")
	d.expect(t, "a new design", DesignOutOfSync, "")
	if note := d.sync(t, 2, false); !strings.Contains(note, "<!-- talos:owner-design request="+d.gate(t).SHA+" -->") {
		t.Fatalf("the request is %q", note)
	}
	d.expect(t, "a requested design", DesignWaiting, "design-review")
	if note := d.sync(t, 3, false); note != "" {
		t.Fatalf("a second request: %q", note)
	}
	return d
}

func TestOwnerDesignGate(t *testing.T) {
	const threat = "\n\n## Threat model\nNone beyond the session."
	plain := &designIssue{trust: true, specs: []row{said("talos", 1, designSpec)}}
	plain.expect(t, "a spec with no design", DesignMissing, "")

	d := requestedDesign(t)
	d.act("owner", 3, "add", designApprove)
	d.expect(t, "the owner's label", DesignApproved, "")
	d.specs = append(d.specs, said("talos", 4, designSpec+flowDesign("session")+threat))
	d.expect(t, "a threat model below it", DesignApproved, "")
	d.hidden = true
	d.expect(t, "a history nobody could read", DesignWaiting, "design-events-unread")
	d.hidden = false
	d.act("owner", 5, "add", designChanges)
	d.expect(t, "changes with no word on them", DesignWaiting, "design-feedback")
	d.feedback = append(d.feedback, said("stranger", 6, "Make it purple."))
	d.expect(t, "a stranger's word on them", DesignWaiting, "design-feedback")
	d.feedback = append(d.feedback, said("owner", 7, "Ask for a second factor first."))
	d.expect(t, "the owner's word on them", DesignHasChanges, "")
	if note := d.sync(t, 8, true); !strings.HasPrefix(note, "**The design did not change.**") {
		t.Errorf("the note of an unchanged design is %q", note)
	}
	d.expect(t, "an unchanged design", DesignWaiting, "design-unchanged")
	d.feedback = append(d.feedback, said("owner", 9, "Drop the second sentence."))
	d.expect(t, "new feedback", DesignHasChanges, "")

	d = requestedDesign(t)
	d.act("stranger", 3, "add", designApprove)
	d.expect(t, "a stranger's label", DesignWaiting, "design-approver")

	d = requestedDesign(t)
	d.act("owner", 3, "add", designApprove)
	d.specs[0]["body"], d.specs[0]["updatedAt"] = designSpec+flowDesign("admin"), "2026-10-03T00:05:00Z"
	d.expect(t, "a design edited after its approval", DesignOutOfSync, "")
	if note := d.sync(t, 6, false); note == "" || slices.Contains(d.labels, designApprove) {
		t.Errorf("an edited design: note %q, labels %q", note, d.labels)
	}
	d.expect(t, "the new request", DesignWaiting, "design-review")

	d = newDesignIssue("session")
	d.act("owner", 1, "add", designApprove)
	d.sync(t, 2, false)
	d.expect(t, "a label older than the request", DesignWaiting, "design-review")

	d = newDesignIssue("session")
	d.trust = false
	d.expect(t, "an adapter that knows nobody", DesignWaiting, "design-identity")
	d = newDesignIssue("session")
	d.specs[0]["body"] = designSpec + flowDesign("one") + flowDesign("two")
	d.expect(t, "two designs", DesignBlocked, "")
	d = newDesignIssue("session")
	d.labels = append(d.labels, NeedsOwnerLabel)
	d.expect(t, "an issue on hold", DesignBlocked, "")
}

func TestOwnerDesignRouting(t *testing.T) {
	policy := policyOf(t, `{"roles": {"designer": true, "pm_skip_when_spec_present": false}}`)
	route := func(d *designIssue, s State, synced ...int) string {
		t.Helper()
		f := provider(nil, map[string]string{
			"view-issue.22.json": d.json(), "batch-members.rc": "0", "check-attempt.rc": "0", "read-attempt.json": "stage= count=0 total=0\n",
		})
		r := &Router{Policy: policy, Reads: f.reads(), Options: RouteOptions{
			Issue: 22, MaxParallel: 4, DesignApproval: "owner", DesignSynced: synced, Evidence: true}}
		got, err := r.Next(context.Background(), &s)
		line := answer(t, got, err)
		if d.gate(t).State == DesignApproved && len(s.PRs) == 0 && got.Evidence.DesignGates[22] != d.gate(t).Key() {
			t.Errorf("the evidence is %q", got.Evidence.DesignGates)
		}
		return line
	}
	plain := &designIssue{labels: []string{DevLabel}, trust: true, specs: []row{said("talos", 1, designSpec)}}
	equalText(t, "no design yet", route(plain, State{}), "action=dispatch stage=designer issue=22")
	d := newDesignIssue("session")
	equalText(t, "a request to post", route(d, State{}), "action=design-sync issue=22")
	equalText(t, "a request that did not arrive", route(d, State{}, 22), "action=wait reason=owner issue=22 hint=design-sync")
	d.sync(t, 2, false)
	equalText(t, "an undecided design", route(d, State{}), "action=wait reason=owner issue=22 on=issue hint=design-review")
	equalText(t, "a fix round is past the gate", route(d, State{PRs: []PR{onePR(12, 22, StageQA)}}), "action=dispatch stage=developer issue=22")
	d.act("owner", 3, "add", designApprove)
	equalText(t, "an approved design", route(d, State{}), "action=dispatch stage=developer issue=22")
	d.specs[0]["body"] = designSpec + flowDesign("one") + flowDesign("two")
	equalText(t, "two designs", route(d, State{}), "action=wait reason=blocked issue=22 on=issue hint=design")

	if _, err := RouteOptionsFromLookup(config(`{"design": {"approval": "boss"}}`)); err == nil {
		t.Error("an unknown approval is accepted")
	}
	if _, err := RouteOptionsFromLookup(config(`{"design": {"approval": "owner"}, "vcs": {"provider": "file"}}`)); err == nil {
		t.Error("a plan file has no accounts, yet the owner's gate is accepted")
	}
}

func TestPMDesignGate(t *testing.T) {
	d := newDesignIssue("session")
	gate := func() DesignGate {
		t.Helper()
		g, err := PMDesignGate([]byte(d.json()), nil)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	receipt := func(verdict, sha string) row {
		return said("talos", 5, "PM design review: "+verdict+" · Design\n\nThe flow is complete.\n\n<!-- talos:pm-design revision="+sha+
			" spec="+digest(designSpec)+" -->\n\n"+pmMark)
	}
	g := gate()
	equalText(t, "a new design", string(g.State), string(DesignAwaitsReview))
	d.notes = []row{receipt("CHANGES", g.SHA)}
	equalText(t, "changes", string(gate().State), string(DesignHasChanges))
	d.notes = append(d.notes, receipt("APPROVED", g.SHA))
	equalText(t, "an approval", string(gate().State), string(DesignApproved))
	d.specs[0]["body"] = designSpec + flowDesign("admin")
	equalText(t, "a changed design", string(gate().State), string(DesignAwaitsReview))
	d.specs[0]["body"] = designSpec
	equalText(t, "no design", string(gate().State), string(DesignMissing))

	const cites = "Components: `src/button.tsx` — primary and ghost variants"
	shadcn := &fstest.MapFile{Data: []byte(`{"$schema": "` + schemaURL + `"}`)}
	source := &fstest.MapFile{Data: []byte("x")}
	link := &fstest.MapFile{Data: []byte("x"), Mode: fs.ModeSymlink}
	for _, c := range []struct {
		name, design string
		tree         fstest.MapFS
		want         bool
	}{
		{"a cited component", cites, fstest.MapFS{"components.json": shadcn, "src/button.tsx": source}, true},
		{"a component that does not exist", cites, fstest.MapFS{"components.json": shadcn}, false},
		{"a link", cites, fstest.MapFS{"components.json": shadcn, "src/button.tsx": link}, false},
		{"no component", "kind: ui", fstest.MapFS{"components.json": shadcn, "src/button.tsx": source}, false},
		{"a base branch without shadcn", "kind: ui", fstest.MapFS{"src/button.tsx": source}, true},
	} {
		got, err := componentReference(c.tree, c.design)
		if err != nil || got != c.want {
			t.Errorf("%s: %t, %v", c.name, got, err)
		}
	}
}

// ── specs and plans ──────────────────────────────────────────────────────────

// The cases of test-spec-changed-fix-round-1230.sh.
func TestSpecMarkers(t *testing.T) {
	const old = "**PM spec:** greeting\n\n**Acceptance criteria:**\n- [ ] AC1 `greet` prints hello (test)\n" +
		"- [ ] AC2 the README names it (prose: doc wording)\n\n**Tests:** `tests/test-greet.sh`\n"
	doc := func(body string) []byte { return []byte(asJSON(row{"comments": []row{{"body": body}}})) }
	change := func(from, to string) string { return strings.Replace(old, from, to, 1) }
	same := "(same: green at the red commit, found by red-check)"
	note := "** revised by the driver after red-check: AC1 is (same) (green at the red commit)\n\ngreeting"
	key, tests, err := SpecMarkers(doc(old))
	if err != nil {
		t.Fatal(err)
	}
	equalLines(t, "the (test) criteria", tests, []string{"AC1"})
	flipped := change("(test)", same)
	noted := strings.Replace(flipped, "** greeting", note, 1)
	for name, c := range map[string]struct {
		body string
		want bool
	}{
		"no change":                {old, true},
		"a kind marker":            {flipped, true},
		"the driver's note":        {noted, true},
		"(prose) became (covered)": {change("(prose: doc wording)", "(covered: the README names it)"), true},
		"AC2 became (test)":        {change("(prose: doc wording)", "(test)"), false},
		"the text of a criterion":  {change("prints hello", "prints goodbye"), false},
		"a criterion added":        {change("\n\n**Tests:**", "\n- [ ] AC3 the changelog names it (test)\n\n**Tests:**"), false},
		"a criterion removed":      {change("- [ ] AC2 the README names it (prose: doc wording)\n", ""), false},
		"the Tests: line":          {change("test-greet.sh", "test-greet-2.sh"), false},
		"the words of the header":  {change("** greeting", "** greeting, and greet must also print goodbye"), false},
		"words added to the note":  {strings.Replace(noted, "red commit)\n", "red commit), and greet must also print goodbye\n", 1), false},
	} {
		if got := MarkerOnlyChange(doc(c.body), key, tests); got != c.want {
			t.Errorf("%s: a change of markers only is %t", name, got)
		}
	}
	bare := "**Acceptance criteria:**\n- [ ] greet prints hello\n- [ ] the README names it\n"
	one, _, _ := SpecMarkers(doc(bare))
	two, _, _ := SpecMarkers(doc(strings.Replace(bare, "greet", "(test) greet", 1)))
	equalText(t, "an explicit (test) on a bare line", two, one)

	stamp, err := SpecKey(doc(old))
	if err != nil {
		t.Fatal(err)
	}
	if brief, ok := SpecBrief(doc(old), 9, stamp); !ok || !strings.Contains(brief, old) {
		t.Errorf("the pinned spec is %q", brief)
	}
	if _, ok := SpecBrief(doc(flipped), 9, stamp); ok {
		t.Error("another spec is pinned under the key")
	}
}

// The cases of test-planner-driver-1127.sh.
func TestParsePlan(t *testing.T) {
	const good = "Some notes before the plan.\n  PLAN:\n1. Add the parser\n   Context: Parse the plan\n   of the planner.\n\n" +
		"2. Add the act path\n   Context: Create the sub-issues.\n   Depends on: 1\n\n" +
		"3. Add the docs note\n   Context: Document it.\n   Batch into: 1\n\n" +
		"4. Add the wiring\n   Context: Wire it.\n   Depends on: 1, 2"
	tasks, err := ParsePlan(good)
	if err != nil {
		t.Fatal(err)
	}
	equalText(t, "the plan", PlanJSON(tasks), `{"tasks": [`+
		`{"i": 1, "title": "Add the parser", "context": "Parse the plan of the planner.", "depends_on": [], "batch_into": null}, `+
		`{"i": 2, "title": "Add the act path", "context": "Create the sub-issues.", "depends_on": [1], "batch_into": null}, `+
		`{"i": 3, "title": "Add the docs note", "context": "Document it.", "depends_on": [], "batch_into": 1}, `+
		`{"i": 4, "title": "Add the wiring", "context": "Wire it.", "depends_on": [1, 2], "batch_into": null}]}`)

	task := func(i int, fields ...string) string {
		s := fmt.Sprintf("%d. Add part %d\n   Context: Part %d.\n", i, i, i)
		for _, f := range fields {
			s += "   " + f + "\n"
		}
		return s
	}
	plan := func(tasks ...string) string { return "PLAN:\n" + strings.Join(tasks, "") }
	upTo := func(first, last int, fields ...string) string {
		s := ""
		for i := first; i <= last; i++ {
			s += task(i, fields...)
		}
		return s
	}
	for name, message := range map[string]string{
		"no PLAN: line":                    task(1),
		"zero tasks":                       "PLAN:",
		"more than 10 tasks":               plan(upTo(1, 11)),
		"numbering starts at 2":            plan(task(2)),
		"numbering has a gap":              plan(task(1), task(3)),
		"numbering repeats":                plan(task(1), task(1)),
		"an empty title":                   plan("1.\n   Context: x.\n"),
		"depends on a missing task":        plan(task(1), task(2, "Depends on: 7")),
		"depends on itself":                plan(task(1), task(2, "Depends on: 2")),
		"depends on a later task":          plan(task(1, "Depends on: 2"), task(2)),
		"depends on no number":             plan(task(1), task(2, "Depends on: the first one")),
		"batch into a missing task":        plan(task(1), task(2, "Batch into: 0")),
		"batch into a later task":          plan(task(1, "Batch into: 2"), task(2)),
		"a lead that is a member":          plan(task(1), task(2, "Batch into: 1"), task(3, "Batch into: 2")),
		"a member that depends on a task":  plan(task(1), task(2), task(3, "Batch into: 1", "Depends on: 2")),
		"5 members on one lead":            plan(task(1), upTo(2, 6, "Batch into: 1")),
		"a task in another shape":          plan(task(1), "**2. Add part 2**\n"),
		"a title that is a flag":           plan("1. --dry-run\n"),
		"a title that names a file":        plan("1. @/etc/hosts\n"),
		"a title with a value from a file": plan("1. note=@/etc/hosts\n"),
	} {
		if tasks, err := ParsePlan(message); err == nil {
			t.Errorf("%s: accepted as %s", name, PlanJSON(tasks))
		}
	}
	for name, message := range map[string]string{
		"10 tasks":                plan(upTo(1, 10)),
		"4 members on one lead":   plan(task(1), upTo(2, 5, "Batch into: 1")),
		"a title with an @ in it": plan("1. Bump @types/node, notes @ docs\n"),
	} {
		if _, err := ParsePlan(message); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, err = ParsePlan(plan("1. note=@/etc/hosts\n"))
	equalText(t, "the refusal", fmt.Sprint(err), "plan-invalid reason=title-at-file")
}

type pilotCriteria struct {
	code   int
	reason string
}

func (p pilotCriteria) SpecUsable(context.Context, int, []byte, bool) (int, string, error) {
	return p.code, p.reason, nil
}
func (p pilotCriteria) SpecCheck(context.Context, string) (int, string, error) { return 0, "", nil }

func TestPilotTriage(t *testing.T) {
	unmapped := pilotCriteria{4, "spec-usable: BLOCKED spec: 2 test criteria and no Tests: line\n"}
	files := map[string]string{"has-spec.rc": "0", "batch-members.rc": "0"}
	for _, c := range []struct {
		name     string
		issue    testIssue
		files    map[string]string
		criteria Criteria
		auto     bool
		want     bool
	}{
		{"criteria without tests", issue(3, ReadyLabel).text("Do it."), files, unmapped, false, true},
		{"a usable body is kept", issue(3, ReadyLabel).text("Do it."), files, pilotCriteria{}, false, false},
		{"an epic", issue(3, ReadyLabel, "epic").text("Do it."), files, unmapped, false, false},
		{"a risk area", issue(3, ReadyLabel).text("Change the AUTH code."), files, unmapped, false, false},
		{"an issue with a spec comment", issue(3, ReadyLabel).text("Do it.").said("spec"), files, unmapped, false, false},
		{"a failed read", issue(3, ReadyLabel).text("Do it."), map[string]string{"has-spec.rc": "0"}, unmapped, false, false},
		{"nobody vouched for it", issue(3, ReadyLabel).text("Do it."), files, unmapped, true, false},
	} {
		r := &Router{Reads: provider([]testIssue{c.issue}, c.files).reads(), Options: RouteOptions{Criteria: c.criteria, RiskAreas: []string{"auth"}}}
		got, err := r.PilotTriage(context.Background(), 3, c.auto)
		if err != nil || got != c.want {
			t.Errorf("%s: %t, %v", c.name, got, err)
		}
	}
}

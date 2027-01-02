package main

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// oraclePolicy is a small flow with one review, whose merge the caller picks.
func oraclePolicy(merge object, more ...object) object {
	policy := object{
		"base_branch": "main", "vcs": object{"provider": "github-api", "repo": oracleRepo},
		"board": object{"enabled": false}, "dashboard": object{"autostart": false}, "pr": object{"draft": false},
		"pipeline": object{"stages": []string{"validator", "developer", "reviewer"}},
		"roles":    object{"pm": false, "qa": false, "docs": false, "security": false},
		"agents":   object{"runner": "custom", "runner_cmd": "false"},
		"merge":    merge,
	}
	for _, section := range more {
		for key, value := range section {
			policy[key] = value
		}
	}
	return policy
}

const (
	oracleQueueMark = "**Approved and waiting to merge into `main`.** Talos merges it by itself when its turn comes.\n\nqueue: base=main head=%s eligible=2026-12-01T00:00:%02dZ\nState: queued\n\n<!-- talos:queue -->"
	oracleApproval  = "**Reviewer:** APPROVED\n\nCoverage %[1]s | behavior=x:1 | callers=x:1 | boundary=x:1 | edges=x:1\n\n<!-- talos:approval sha=%[1]s role=reviewer -->"
)

// ready is an issue with an open pull request that passed its review.
func (s *oracleSide) ready(t *testing.T, issue, pr int) string {
	t.Helper()
	branch := fmt.Sprintf("feat/issue-%d-part", issue)
	head := s.branch(t, branch, fmt.Sprintf("part-%d.txt", issue))
	s.host.issue(issue, fmt.Sprintf("Part %d", issue), "Add the part.\n\n**Acceptance criteria:**\n- [ ] AC1 (prose: wording) The part exists\n", "pipeline:dev")
	s.host.pull(pr, branch, fmt.Sprintf("Add part %d", issue), fmt.Sprintf("Closes #%d", issue), "review:approved")
	s.host.note(pr, oracleOwner, fmt.Sprintf(oracleApproval, head))
	return head
}

func (s *oracleSide) queued(t *testing.T, issue, pr int) string {
	t.Helper()
	head := s.ready(t, issue, pr)
	s.host.note(pr, oracleOwner, fmt.Sprintf(oracleQueueMark, head, pr))
	return head
}

var (
	oracleDirect = object{"auto": true, "method": "squash", "required_checks": []string{"unit"}}
	oracleQueue  = object{"auto": true, "method": "squash", "required_checks": []string{"unit"}, "queue": "talos"}
)

var (
	oracleHandMerge = regexp.MustCompile(`(?m)^\{[^\n]*"event":"merged"[^\n]*"source":"hand"[^\n]*\n`)
	oracleClosed    = regexp.MustCompile(`(?m)^(?:POST /repos/offline/widget/issues/[0-9]+/comments \{"body":"closed by PR #[0-9]+"\} = 201|  operator: closed by PR #[0-9]+)\n`)
	oracleHandoff   = regexp.MustCompile(`(?:\\n|\n    )(?:<|\\u003c)!-- talos:handoff issue=[0-9]+ head=[0-9a-f]{40} --(?:>|\\u003e)`)
	oracleFailedEnd = regexp.MustCompile(`(?m)^\{[^\n]*"event":"run_end"[^\n]*"line":"reason=[^\n]*\n`)
	oracleDriver    = regexp.MustCompile(`(?m)^(?:talos(?:\.sh)? run: |note gate= msg=)`)
	oraclePlanned   = regexp.MustCompile(`(?m)^spend=talos: #8 planner done [^\n]*\n`)
	oracleScript    = regexp.MustCompile("(?:bash [^ `\n]*/scripts/|\\b)pipeline-(vcs|criteria|verify)\\.sh")
	oracleInstall   = regexp.MustCompile(`(?m)^Talos (?:scripts|templates|executable): .*\n`)
	oracleBinding   = regexp.MustCompile(`(TALOS_DISPATCH_ID=|\nPolicy )[0-9a-f-]+`)
)

// known takes out the differences that this package keeps, each for the reason
// given with it and only on the side that has it. Anything else still fails.
var oracleRiskChecklist = regexp.MustCompile(`(?m)\n?^Risk checklist \(at most [^\n]*\n(?:- R[0-9]+-[0-9a-f]{4} [^\n]*\n)*`)

var oracleCoverageRefusal = regexp.MustCompile(`(?m)^Each Coverage field is one path:N[^\n]*\n`)

func known(call string, want, got *oracleResult) {
	// The scripts tell the log of one merge twice: once as a person's and once
	// as the orchestrator's. Here there is one event for one merge.
	want.events = oracleHandMerge.ReplaceAllString(want.events, "")
	// The issue already has the marked comment that says it was closed. The
	// scripts add a second one without a marker, which a retry would repeat.
	want.writes = oracleClosed.ReplaceAllString(want.writes, "")
	want.host = oracleClosed.ReplaceAllString(want.host, "")
	// The hand-off comment has a marker, so that asking again does not repeat it.
	got.writes = oracleHandoff.ReplaceAllString(got.writes, "")
	got.host = oracleHandoff.ReplaceAllString(got.host, "")
	// It says what is needed, in the words of report #1753.
	got.writes = strings.ReplaceAll(got.writes, "all stages passed — needs a human merge", "all stages passed — ready for human merge")
	got.host = strings.ReplaceAll(got.host, "all stages passed — needs a human merge", "all stages passed — ready for human merge")
	// A run that a failed stage ended has its end in the log too.
	got.events = oracleFailedEnd.ReplaceAllString(got.events, "")
	// The driver also says on its output what a stage cost (AUDIT83, L1).
	got.stdout = oraclePlanned.ReplaceAllString(got.stdout, "")
	// A developer's first pass carries the bounded risk checklist of #1722 after
	// its template, which the scripts never had.
	if strings.HasPrefix(call, "prompt developer") {
		got.stdout = oracleRiskChecklist.ReplaceAllString(got.stdout, "")
	}
	// A review prompt tells the reviewer what to do when post-approval refuses a
	// Coverage field (#1777), which the scripts never said.
	got.stdout = oracleCoverageRefusal.ReplaceAllString(got.stdout, "")
	// The scripts log a block lifted by hand for every label verb of their own
	// fix round, though nobody lifted one. Only a person's call is logged here.
	if strings.HasPrefix(call, "gate fix-round") {
		want.events = regexp.MustCompile(`(?m)^\{[^\n]*"event":"hand_note"[^\n]*"kind":"unblocked"[^\n]*\n`).ReplaceAllString(want.events, "")
	}
	// The card moved once. A second call finds that recorded, so that a card
	// somebody has moved since stays where they put it.
	if strings.HasPrefix(got.stdout, "post_merge=done\nrecorded=yes") {
		want.stderr = regexp.MustCompile(`(?m)^note post-merge=board msg=.*\n`).ReplaceAllString(want.stderr, "")
	}
	// A prompt names the program that wrote it. The digest of the review policy
	// covers the paths of the installation, so only its place is compared.
	if exe, err := os.Executable(); err == nil {
		got.stdout = strings.ReplaceAll(got.stdout, exe, "<talos>")
	}
	want.stdout = oracleScript.ReplaceAllString(want.stdout, "<talos> $1")
	verb, _, _ := strings.Cut(call, " ")
	for _, r := range []*oracleResult{want, got} {
		switch verb {
		case "prompt":
			r.stdout = oracleInstall.ReplaceAllString(r.stdout, "")
			r.stdout = oracleBinding.ReplaceAllString(r.stdout, "$1<bound>")
		case "post-merge": // the checkout is safe before the board moves, not after
			lines := strings.SplitAfter(r.stderr, "\n")
			slices.Sort(lines)
			r.stderr = strings.Join(lines, "")
		case "run": // the driver signs its own lines
			r.stderr = oracleDriver.ReplaceAllString(r.stderr, "")
		}
	}
}

func with(base object, more object) object {
	out := maps.Clone(base)
	maps.Copy(out, more)
	return out
}

const oracleSpec = `**PM spec:** Local output

**Acceptance criteria**
- [ ] AC1 (test) Shows a greeting
- [ ] AC2 (prose: copy) Documents the greeting

**Tests:** ` + "`tests/test-greet.sh`" + `
`

func TestOracle(t *testing.T) {
	none := func(*oracleSide, *testing.T) {}
	one := func(s *oracleSide, t *testing.T) { s.ready(t, 7, 19) }
	two := func(s *oracleSide, t *testing.T) { s.queued(t, 7, 19); s.queued(t, 8, 20) }
	red := func(s *oracleSide, t *testing.T) {
		s.queued(t, 7, 19)
		s.queued(t, 8, 20)
		s.host.red = func(sha string) bool { return s.host.git("ls-tree", "--name-only", sha, "part-8.txt") != "" }
	}
	open := func(s *oracleSide, t *testing.T) { // issues in every state a sweep looks at
		s.ready(t, 7, 19)
		s.host.merge(19, object{"merge_method": "squash"})
		s.host.issue(8, "Waits", "Depends on: #7\n")
		s.host.issue(9, "Held", "Held.\n", "pipeline:blocked")
		s.host.issue(10, "Fresh", "New.\n", "pipeline:ready")
		s.git(t, "fetch", "-q", "origin")
		s.git(t, "reset", "-q", "--hard", "origin/main")
		s.branch(t, "feat/issue-11-landed", "eleven.txt")
		s.git(t, "push", "-q", "origin", "feat/issue-11-landed:main")
	}
	spec := func(s *oracleSide, t *testing.T) {
		s.host.issue(7, "Greet", "Add a greeting.\n", "pipeline:dev")
		s.host.note(7, oracleOwner, oracleSpec)
		s.host.issue(8, "Refused", "Add another.\n", "pipeline:dev")
		s.host.note(8, oracleOwner, "**PM spec:** no list\n\n**Tests:** none yet\n")
		s.branch(t, "feat/issue-7-part", "part-7.txt")
		s.host.pull(19, "feat/issue-7-part", "Greet", "Closes #7")
		s.write(t, ".talos-summary", "All done.\n")
		s.write(t, ".gitignore", ".talos/\n.talos-summary\n")
	}
	hand := func(s *oracleSide, t *testing.T) {
		s.ready(t, 7, 19)
		s.ready(t, 8, 20)
		for _, n := range []int{7, 19} {
			s.host.issues[n]["labels"] = oracleLabels([]string{"pipeline:blocked", "pipeline:review"})
		}
		s.host.notes[19] = nil
		s.write(t, ".talos-summary", "Coverage "+s.host.tip("feat/issue-7-part")+" | behavior=x:1 | callers=x:1 | boundary=x:1 | edges=x:1\n")
	}
	gate := func(s *oracleSide, t *testing.T) {
		s.ready(t, 7, 19)
		s.ready(t, 8, 20)
		s.host.notes[20] = nil // the label without the approval it stands for
		s.ready(t, 9, 21)
		s.host.issues[21]["labels"] = oracleLabels([]string{"review:approved", "pipeline:blocked"})
		s.ready(t, 10, 22)
		s.host.red = func(sha string) bool { return sha == s.host.tip("feat/issue-10-part") }
	}
	unlabelled := func(s *oracleSide, t *testing.T) { // the pull request carries the work now
		one(s, t)
		s.host.issues[7]["labels"] = oracleLabels(nil)
	}
	session := func(s *oracleSide, t *testing.T) { // one person at one terminal, whose process holds the leases
		s.env = append(s.env, "TALOS_LEASE_PID="+strconv.Itoa(os.Getpid()))
		one(s, t)
		s.host.issue(8, "Fresh", "New.\n", "pipeline:ready")
		s.write(t, ".talos-summary", "All done.\n")
		s.write(t, ".gitignore", ".talos/\n.talos-summary\n")
	}
	onBranch := func(s *oracleSide, t *testing.T) {
		one(s, t)
		s.git(t, "checkout", "-q", "feat/issue-7-part")
	}
	epic := func(s *oracleSide, t *testing.T) {
		s.host.issue(8, "Plan it", "A parser and its act path.\n", "epic", "pipeline:confirmed")
		s.program(t, "stage", "cat >/dev/null\nprintf '%s\\n' PLAN: '1. Add the parser' 'Context: Parse the plan.' '2. Add the act path' 'Context: Create the sub-issues.' 'Depends on: 1'")
	}
	planner := oraclePolicy(oracleDirect, object{
		"pipeline": object{"stages": []string{"validator", "planner", "developer", "reviewer"}},
		"roles":    object{"planner": true, "pm": false, "qa": false, "docs": false, "security": false},
		"agents":   object{"runner": "custom", "runner_cmd": "stage"}})
	const done = " --summary-file .talos-summary"
	for _, tc := range []struct {
		name   string
		policy object
		seed   func(s *oracleSide, t *testing.T)
		calls  []string
		want   string // what the last call must print on the scripts' side
	}{
		{"queue", oraclePolicy(oracleQueue), two, []string{"queue list", "queue status", "queue run", "queue list"}, ""},
		{"queue batch", oraclePolicy(with(oracleQueue, object{"queue_batch": 4})), two, []string{"queue run"}, "merged=20 issue=8"},
		{"queue red", oraclePolicy(with(oracleQueue, object{"queue_batch": 4, "queue_retry": 0})), red, []string{"queue run", "queue list"}, ""},
		{"queue empty", oraclePolicy(oracleQueue), none, []string{"queue run"}, "verdict=empty"},
		{"queue off", oraclePolicy(oracleDirect), two, []string{"queue run"}, "verdict=off"},
		{"enqueue", oraclePolicy(oracleQueue), one, []string{"gate merge 19 7", "queue run"}, "verdict=merged"},
		{"merge", oraclePolicy(oracleDirect), onBranch, []string{"gate merge 19 7", "vcs merge-pr 19", "post-merge 19 7", "post-merge 19 7"}, "recorded=yes"},
		{"run lane", oraclePolicy(oracleDirect), one, []string{"run --lane auto"}, "stop"},
		{"run lane queue", oraclePolicy(oracleQueue), two, []string{"run --lane auto"}, "stop"},
		{"run issue", oraclePolicy(oracleDirect), unlabelled, []string{"run --issue 7"}, "stop merged pr=19"},
		{"run stage", oraclePolicy(oracleDirect), one, []string{"run --issue 7"}, "reason=dispatch-failed role=developer"},
		{"run planner", planner, epic, []string{"run --issue 8 --max-iterations 1"}, "reason=iterations-exhausted max=1"},
		{"gates", oraclePolicy(oracleDirect), gate, []string{"gate merge 19 7 --head " + strings.Repeat("a", 40), "gate merge 20 8", "gate merge 21 9", "gate merge 22 10", "gate fix-round 7 developer --pr 19"}, ""},
		{"handoff", oraclePolicy(with(oracleDirect, object{"auto": false})), one, []string{"gate merge 19 7", "post-merge 19 7 --handoff", "next"}, ""},
		{"sweep", oraclePolicy(oracleDirect), open, []string{"sweep", "sweep"}, "sweep=done"},
		{"done issue", oraclePolicy(oracleDirect), spec, []string{"done pm --issue 7" + done, "done pm --issue 8" + done, "done validator --issue 8 --verdict NEEDS_MORE_INFO" + done}, "next=stop"},
		{"done pull", oraclePolicy(oracleDirect), spec, []string{"done developer --issue 7 --pr 19 --verdict PR_OPENED" + done, "done qa --issue 7 --pr 19 --verdict PASS" + done, "done reviewer --issue 7 --pr 19 --verdict CHANGES" + done}, "next=fix-round"},
		{"queue candidate", oraclePolicy(with(oracleQueue, object{"queue_ci": "candidate"})), one, []string{"gate merge 19 7", "queue run"}, "verdict=merged"},
		{"by hand", oraclePolicy(oracleDirect), hand, []string{"vcs label-issue 7 --remove pipeline:blocked", "vcs label-pr 19 --add x --remove pipeline:blocked", "vcs label-issue 7 --add pipeline:dev",
			"vcs post-approval 19 reviewer --body-file .talos-summary", "vcs post-approval 20 qa --issue 9"}, ""},
		{"prompts", oraclePolicy(oracleDirect), one, []string{"prompt developer --issue 7", "prompt reviewer --issue 7 --pr 19", "prompt security --issue 7 --pr 19", "prompt qa --issue 7 --pr 19"}, "prompt_file="},
		{"worktrees", oraclePolicy(oracleDirect), onBranch, []string{"worktree create 9 feat/issue-9-x", "worktree list", "worktree remove 9", "worktree tag 7", "worktree to-base 7"}, "state=returned"},
		{"session", oraclePolicy(oracleDirect), session, []string{"claim 8", "next --issue 8", "done validator --issue 8 --verdict CONFIRMED" + done, "next --issue 7", "done developer --issue 7 --pr 19 --verdict PR_OPENED" + done, "next --issue 7", "state"}, "\"stage\": \"merge\""},
		{"reads", oraclePolicy(oracleDirect), one, []string{"state", "state --summary", "map --refresh", "summary 7", "claim 7", "next --issue 7", "next"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ref, own := newOracleSide(t, false, tc.policy, tc.seed), newOracleSide(t, true, tc.policy, tc.seed)
			var last string
			for _, call := range tc.calls {
				at := time.Now()
				want := ref.run(t, strings.Fields(call)...)
				half := time.Now()
				got := own.run(t, strings.Fields(call)...)
				t.Logf("%s: exit %s, scripts %.1f s, native %.1f s\n%s%s", call, want.exit, half.Sub(at).Seconds(), time.Since(half).Seconds(), want.stdout, want.stderr)
				known(call, &want, &got)
				oracleLaunchTelemetry(t, call, &got)
				for i, part := range want.parts() {
					if other := got.parts()[i]; part[1] != other[1] {
						t.Errorf("%s: %s\n%s", call, part[0], oracleDiff(part[1], other[1]))
					}
				}
				last = want.stdout
			}
			if !strings.Contains(last, tc.want) {
				t.Errorf("the scripts did not answer %q:\n%s", tc.want, last)
			}
		})
	}
}

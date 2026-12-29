package main

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

var driverRoles = [][3]string{
	{"docs", "docs:done", "**Docs:** no update needed"},
	{"reviewer", "review:approved", "**Reviewer:** APPROVED"},
	{"security", "security:approved", "**Security:** CLEAR"},
	{"adversarial", "adversarial:approved", "**Adversarial:** CLEAR"},
	{"qa", "qa:pass", "**QA:** PASS"},
}

// driverPolicy is the reported project: work lands on dev by squash, with every
// review stage on, no queue and no sibling sync.
func driverPolicy(merge object, more ...object) object {
	m := object{"auto": true, "method": "squash", "auto_sync": false, "queue": "off", "required_checks": []string{"unit"}}
	for k, v := range merge {
		m[k] = v
	}
	policy := oraclePolicy(m, object{
		"base_branch": "dev", "vcs": object{"provider": "github", "repo": oracleRepo}, "pr": object{"draft": true},
		"pipeline": object{"stages": []string{"validator", "developer", "qa", "docs", "reviewer", "security", "adversarial"}},
		"roles":    object{"pm": false, "qa": true, "docs": true, "security": true, "adversarial": true},
	})
	for _, section := range more {
		for k, v := range section {
			policy[k] = v
		}
	}
	return policy
}

func (s *oracleSide) toDev(t *testing.T) {
	t.Helper()
	s.host.base = "dev"
	s.git(t, "checkout", "-qb", "dev")
	s.git(t, "push", "-qu", "origin", "dev")
}

// approved is an issue whose pull request against dev holds every approval.
func (s *oracleSide) approved(t *testing.T, issue, pr int) string {
	t.Helper()
	s.git(t, "fetch", "-q", "origin", "dev")
	s.git(t, "checkout", "-q", "dev")
	s.git(t, "reset", "-q", "--hard", "origin/dev")
	branch, file := fmt.Sprintf("feat/issue-%d-part", issue), fmt.Sprintf("part-%d.txt", issue)
	s.git(t, "checkout", "-qb", branch, "dev")
	s.write(t, file, "line\n")
	s.git(t, "add", "-A")
	s.git(t, "commit", "-qm", file)
	s.git(t, "push", "-q", "origin", branch)
	head := s.git(t, "rev-parse", "HEAD")
	s.git(t, "checkout", "-q", "dev")
	s.host.issue(issue, fmt.Sprintf("Part %d", issue), "Add the part.\n\n**Acceptance criteria:**\n- [ ] AC1 (prose: wording) The part exists\n")
	var labels []string
	for _, r := range driverRoles {
		labels = append(labels, r[1])
	}
	s.host.pull(pr, branch, fmt.Sprintf("Add part %d", issue), fmt.Sprintf("Closes #%d", issue), labels...)
	for _, r := range driverRoles {
		s.host.note(pr, oracleOwner, fmt.Sprintf("%s\n\nCoverage %s | behavior=fix.txt:1 right | callers=fix.txt:1 none | boundary=fix.txt:1 none | edges=fix.txt:1 none\n\n<!-- talos:approval sha=%s role=%s -->", r[2], head, head, r[0]))
	}
	return head
}

type driverRun struct{ oracleResult }

func (r driverRun) last() string {
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	return lines[len(lines)-1]
}

func (r driverRun) count(s string) int { return strings.Count(r.writes, s) }

func (s *oracleSide) drive(t *testing.T, args ...string) driverRun {
	t.Helper()
	r := driverRun{s.run(t, args...)}
	t.Logf("%v: exit %s\nOUT %s\nERR %s\nWRITES %s", args, r.exit, r.stdout, r.stderr, r.writes)
	return r
}

func (s *oracleSide) expect(t *testing.T, exit, last string, args ...string) driverRun {
	t.Helper()
	r := s.drive(t, args...)
	if r.exit != exit || r.last() != last {
		t.Errorf("%v: exit %s, %q; want exit %s, %q", args, r.exit, r.last(), exit, last)
	}
	return r
}

func (s *oracleSide) state(name string) string { return filepath.Join(s.dir, ".git", "talos", name) }

func (s *oracleSide) stateText(name string) string {
	data, _ := os.ReadFile(s.state(name))
	return string(data)
}

func driverSide(t *testing.T, merge object, seed func(s *oracleSide), more ...object) *oracleSide {
	t.Helper()
	return newOracleSide(t, true, driverPolicy(merge, more...), func(s *oracleSide, t *testing.T) {
		s.toDev(t)
		if seed == nil {
			s.approved(t, 7, 19)
		} else {
			seed(s)
		}
	})
}

var driverNotices = object{"notifications": object{"cmd": "notice"}}

// noticed adds the operator's own notification command, which keeps what it gets.
func (s *oracleSide) noticed(t *testing.T) {
	s.program(t, "notice", `{ cat; echo; } >>"`+s.root+`/notices"`)
}

func (s *oracleSide) notices() string {
	data, _ := os.ReadFile(filepath.Join(s.root, "notices"))
	return string(data)
}

const (
	put19 = "PUT /repos/offline/widget/pulls/19/merge"
	put20 = "PUT /repos/offline/widget/pulls/20/merge"
)

// TestDriver101Receipt: the merged landing of another pull request, whose
// bookkeeping an earlier run could not finish, is in the way of a clean one.
func TestDriver101Receipt(t *testing.T) {
	const kept = "stop reason=merge-failed recovery=busy pending_pr=20 pending_issue=8 detail="
	other := func(s *oracleSide, name string) string {
		return s.host.git("commit-tree", s.host.git("rev-parse", "dev^{tree}"), "-p", s.host.git("rev-parse", "dev"), "-m", name)
	}
	for name, tc := range map[string]struct {
		change func(t *testing.T, s *oracleSide) // after the interrupted landing of #20
		detail string                            // why the receipt is kept, "" when it is settled
		end    string                            // what the settled log says
	}{
		"landed": {end: "landed"},
		"closed": {end: "retired", change: func(t *testing.T, s *oracleSide) { s.unmerge(t); s.host.issues[20]["state"] = "closed" }},
		"open and moved": {end: "retired", change: func(t *testing.T, s *oracleSide) {
			s.unmerge(t)
			s.host.git("update-ref", "refs/heads/feat/issue-8-part", other(s, "newer"))
		}},
		"open": {detail: "still-open", change: func(t *testing.T, s *oracleSide) { s.unmerge(t) }},
		"another head": {detail: "head-differs", change: func(t *testing.T, s *oracleSide) {
			s.host.issues[20]["merged_head"] = other(s, "another")
		}},
		"another base": {detail: "base-differs", change: func(t *testing.T, s *oracleSide) {
			s.host.issues[20]["base_ref"] = "main"
		}},
		"another commit": {detail: "merge-commit-unproven", change: func(t *testing.T, s *oracleSide) {
			s.host.issues[20]["merge_commit_sha"] = other(s, "elsewhere")
		}},
		"booked but open": {detail: "not-merged-but-booked", change: func(t *testing.T, s *oracleSide) {
			text := s.stateText("landing-dev")
			s.unmerge(t)
			s.receipt(t, strings.TrimSuffix(text, "\n")+",8.closed\n")
		}},
		"another repository": {detail: "scope-differs", change: func(t *testing.T, s *oracleSide) {
			s.receipt(t, strings.Repeat("0", 40)+s.stateText("landing-dev")[40:])
		}},
		"still failing": {detail: "bookkeeping-incomplete", change: func(t *testing.T, s *oracleSide) {
			s.host.before = failOn("POST", "/issues/8/comments")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := driverSide(t, nil, func(s *oracleSide) { s.approved(t, 8, 20) })
			s.host.before = failOn("POST", "/issues/8/comments")
			if r := s.drive(t, "run", "--issue", "8"); r.count(put20) != 1 || s.stateText("landing-dev") == "" {
				t.Fatal("the first landing left no receipt")
			}
			s.host.before = nil
			if tc.change != nil {
				tc.change(t, s)
			}
			s.approved(t, 7, 19) // on the base as it is now: green, clean and current
			before := s.stateText("landing-dev")
			want, exit := "stop merged pr=19", "0"
			if tc.detail != "" {
				want, exit = kept+tc.detail, "1"
			}
			r := s.expect(t, exit, want, "run", "--issue", "7")
			if r.count(put20) != 0 {
				t.Error("the other pull request's merge was sent again")
			}
			if tc.detail != "" {
				if r.count(put19) != 0 || s.host.issues[19]["state"] != "open" {
					t.Error("merged past an unproven receipt")
				}
				if now := s.stateText("landing-dev"); now != before && tc.detail != "bookkeeping-incomplete" || now == "" {
					t.Errorf("the receipt changed from %q to %q", before, now)
				}
				if tc.detail != "bookkeeping-incomplete" && r.writes != "" {
					t.Error("wrote without a proof")
				}
				if s.stateText("settled-dev.log") != "" {
					t.Error("an unproven receipt counts as settled")
				}
				if !strings.Contains(r.stderr, "PR #20 (issue #8)") || !strings.Contains(r.stderr, "talos run --issue 8") {
					t.Error("the operator is not told which pull request holds it and what to do")
				}
				return
			}
			if r.count(put19) != 1 || s.stateText("landing-dev") != "" || !strings.HasPrefix(s.stateText("settled-dev.log"), tc.end+" ") {
				t.Errorf("not settled as %s: receipt %q, log %q", tc.end, s.stateText("landing-dev"), s.stateText("settled-dev.log"))
			}
			if tc.end == "landed" && (!strings.Contains(r.stdout, "recovered=pr=20 issue=8\n") || s.host.issues[8]["state"] != "closed" || r.count("/issues/8/comments") != 1) {
				t.Error("the other landing's bookkeeping was not finished once")
			}
			if tc.end == "retired" && s.host.issues[8]["state"] != "open" {
				t.Error("closed an issue whose pull request never landed")
			}
		})
	}
}

// TestDriver101ReceiptChanges: the other pull request becomes unreadable, or
// shows another head, from its nth reading on. No order of these reads may lose
// the receipt or merge past it without a complete proof.
func TestDriver101ReceiptChanges(t *testing.T) {
	settled := make([]bool, 2)
	for i, mode := range []string{"unread", "moved"} {
		for _, from := range []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 14, 17, 40} {
			t.Run(fmt.Sprint(mode, from), func(t *testing.T) {
				t.Parallel()
				s := driverSide(t, nil, func(s *oracleSide) { s.approved(t, 8, 20) })
				s.host.before = failOn("POST", "/issues/8/comments")
				s.drive(t, "run", "--issue", "8")
				s.approved(t, 7, 19)
				key := strings.Join(strings.Fields(s.stateText("landing-dev"))[:7], " ")
				seen := 0
				s.host.before = func(r *http.Request, _ []byte) (int, any) {
					if r.Method != "GET" || !strings.HasSuffix(r.URL.Path, "/pulls/20") {
						return 0, nil
					}
					if seen++; seen < from {
						return 0, nil
					}
					if mode == "unread" {
						return 500, object{"message": "Server Error"}
					}
					pr := s.host.view(20)
					pr["head"].(object)["sha"] = strings.Repeat("e", 40)
					return 200, pr
				}
				r := s.drive(t, "run", "--issue", "7")
				receipt, log := s.stateText("landing-dev"), s.stateText("settled-dev.log")
				if r.count(put20) != 0 {
					t.Error("merged #20 again")
				}
				if receipt == "" {
					if log != "landed "+key+"\n" || r.last() != "stop merged pr=19" || r.exit != "0" {
						t.Errorf("the receipt went without a stored end: %q, %q", log, r.last())
					}
					if seen < from {
						settled[i] = true
					}
					return
				}
				if !strings.HasPrefix(receipt, key+" ") || log != "" || r.count(put19) != 0 || r.exit != "1" ||
					!strings.HasPrefix(r.last(), "stop reason=merge-failed recovery=busy pending_pr=20 pending_issue=8 detail=") {
					t.Errorf("receipt %q, log %q, end %q", receipt, log, r.last())
				}
			})
		}
	}
	t.Cleanup(func() {
		if !t.Failed() && !t.Skipped() && (!settled[0] || !settled[1]) {
			t.Error("no run got past every read: raise the number of reads")
		}
	})
}

// TestDriver101ReceiptCrash kills the program at each write of the settling. The
// next run goes on from there and makes no comment, close or merge twice.
func TestDriver101ReceiptCrash(t *testing.T) {
	for at := 1; at <= 8; at++ {
		t.Run(fmt.Sprint(at), func(t *testing.T) {
			t.Parallel()
			s := driverSide(t, nil, func(s *oracleSide) { s.approved(t, 8, 20) })
			s.host.before = failOn("POST", "/issues/8/comments")
			s.drive(t, "run", "--issue", "8")
			s.approved(t, 7, 19)
			killed := s.killedRun(t, at, "run", "--issue", "7")
			r := s.drive(t, "run", "--issue", "7")
			all := r.writes // and those of the killed run
			if s.host.issues[19]["merged"] != true || s.host.issues[8]["state"] != "closed" || s.host.issues[7]["state"] != "closed" {
				r = s.drive(t, "run") // a landing of #19 that was cut off is settled by its own run
				all += "\n" + r.writes
			}
			if !killed && at < 3 {
				t.Error("the program was not killed")
			}
			for _, once := range []string{put19, "POST /repos/offline/widget/issues/8/comments", "PATCH /repos/offline/widget/issues/8 ", "POST /repos/offline/widget/issues/7/comments"} {
				if n := strings.Count(all, once); n != 1 {
					t.Errorf("%s: sent %d times\n%s", once, n, all)
				}
			}
			if s.stateText("landing-dev") != "" || strings.Count(s.stateText("settled-dev.log"), "landed ") == 0 || strings.Contains(all, put20) {
				t.Errorf("not settled: %q, %q", s.stateText("landing-dev"), s.stateText("settled-dev.log"))
			}
		})
	}
}

// killedRun runs the program and kills it when its nth write arrives. It says
// whether that many came.
func (s *oracleSide) killedRun(t *testing.T, at int, args ...string) bool {
	t.Helper()
	writes, pid := 0, 0
	s.host.before = func(r *http.Request, _ []byte) (int, any) {
		if r.Method != "GET" {
			if writes++; writes == at {
				pid = s.killHolder(t)
			}
		}
		return 0, nil
	}
	s.host.seen()
	_ = s.command(t, args...).Run()
	s.host.seen()
	s.host.before = nil
	// The next run waits for what is left of the killed group. A machine whose
	// first process reaps slowly keeps it for a while.
	for try := 0; try < 200 && pid != 0 && syscall.Kill(-pid, 0) == nil; try++ {
		time.Sleep(100 * time.Millisecond)
	}
	// A dead run's lease stays for a few seconds: let them have passed.
	ledger := filepath.Join(s.dir, ".git", "talos-lease.ledger")
	if held, err := os.ReadFile(ledger); err == nil {
		aged := regexp.MustCompile(`held=[0-9]+`).ReplaceAll(held, []byte("held=1000"))
		if err := os.WriteFile(ledger, aged, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return pid != 0
}

// killHolder kills the driver, which its record names: it runs in a process of
// its own below the command, which then ends too.
func (s *oracleSide) killHolder(t *testing.T) int {
	names, _ := filepath.Glob(s.state("runs/*.pid"))
	record, err := os.ReadFile(strings.Join(names, "\n"))
	id, _, _ := strings.Cut(strings.TrimSpace(string(record)), " ")
	pid, bad := strconv.Atoi(id)
	if err != nil || bad != nil || pid <= 1 || syscall.Kill(pid, syscall.SIGKILL) != nil {
		t.Errorf("no run to kill: %q, %v", record, err)
	}
	return pid
}

// TestDriver101ReceiptRace starts two drivers at once.
func TestDriver101ReceiptRace(t *testing.T) {
	for try := range 3 {
		t.Run(fmt.Sprint(try), func(t *testing.T) {
			t.Parallel()
			s := driverSide(t, nil, func(s *oracleSide) { s.approved(t, 8, 20) })
			s.host.before = failOn("POST", "/issues/8/comments")
			s.drive(t, "run", "--issue", "8")
			s.approved(t, 7, 19)
			s.host.before = nil
			var out [2]bytes.Buffer
			var both sync.WaitGroup
			s.host.seen()
			for i := range out {
				run := s.command(t, "run", "--issue", "7")
				run.Stdout, run.Stderr = &out[i], &out[i]
				both.Add(1)
				go func() {
					defer both.Done()
					_ = run.Run()
				}()
			}
			both.Wait()
			s.host.seen()
			all := strings.Join(s.host.writes, "\n")
			t.Logf("one:\n%s\ntwo:\n%s\nwrites:\n%s", &out[0], &out[1], all)
			if s.host.issues[19]["merged"] != true { // both gave way to each other
				all += "\n" + s.drive(t, "run", "--issue", "7").writes
			}
			for _, once := range []string{put19, "POST /repos/offline/widget/issues/8/comments", "PATCH /repos/offline/widget/issues/8 "} {
				if n := strings.Count(all, once); n != 1 {
					t.Errorf("%s: sent %d times", once, n)
				}
			}
			if s.stateText("landing-dev") != "" || strings.Count(s.stateText("settled-dev.log"), "landed ") != 1 || s.host.issues[19]["merged"] != true {
				t.Errorf("not settled: %q, %q", s.stateText("landing-dev"), s.stateText("settled-dev.log"))
			}
		})
	}
}

// command is the program itself, without the wrapper of the fixture's PATH.
func (s *oracleSide) command(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, args...)
	cmd.Dir, cmd.Env = s.dir, append(slices.Clip(s.env), oracleSocket+"="+filepath.Join(s.root, "s"))
	return cmd
}

// receipt replaces the pending receipt with one of a process that is gone.
func (s *oracleSide) receipt(t *testing.T, text string) {
	t.Helper()
	if err := os.WriteFile(s.state("landing-dev"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// unmerge takes the made-up host back to before #20 landed, as if the request
// had been lost. The receipt then has no bookkeeping yet.
func (s *oracleSide) unmerge(t *testing.T) {
	t.Helper()
	row := s.host.issues[20]
	head := row["merged_head"].(string)
	s.host.git("update-ref", "refs/heads/dev", s.host.git("rev-parse", "dev^"))
	s.host.git("update-ref", "refs/heads/"+s.host.heads[20], head)
	for _, key := range []string{"merged", "merged_at", "closed_at", "merge_commit_sha", "merged_head"} {
		delete(row, key)
	}
	row["state"] = "open"
	s.git(t, "update-ref", "refs/remotes/origin/dev", s.host.git("rev-parse", "dev"))
	s.git(t, "reset", "-q", "--hard", "origin/dev")
	f := strings.Fields(s.stateText("landing-dev"))
	f[8] = "-"
	s.receipt(t, strings.Join(f, " ")+"\n")
}

// TestDriver101Refusals: a refused merge ends with its own bounded reason. None
// is read as a refusal to arm, none reaches a person as a finished pull request,
// and none is followed by a second write.
func TestDriver101Refusals(t *testing.T) {
	const failed = "stop reason=merge-failed detail="
	for _, tc := range []struct {
		name   string
		status int
		body   any
		last   string
		said   string
	}{
		{"protected", 405, object{"message": "At least 1 approving review is required by reviewers with write access."}, failed + "branch-protection", "At least 1 approving review is required"},
		{"rule", 405, object{"message": "Repository rule violations found\n\nChanges must be made through the merge queue"}, failed + "branch-protection", "Repository rule violations found"},
		{"stale base", 405, object{"message": "Base branch was modified. Review and try the merge again."}, failed + "base-modified", "Base branch was modified"},
		{"not mergeable", 405, object{"message": "Pull Request is not mergeable"}, failed + "not-mergeable", "Pull Request is not mergeable"},
		{"method", 405, object{"message": "Squash merges are not allowed on this repository."}, failed + "method-not-allowed", "Squash merges are not allowed"},
		{"names auto-merge", 405, object{"message": "Auto merge is not allowed for this repository"}, failed + "unrecognized", "Auto merge is not allowed"},
		{"unknown text", 405, object{"message": "Something new"}, failed + "unrecognized", "Something new"},
		{"no body", 405, "", failed + "no-reason-given", ""},
		{"no message", 405, object{}, failed + "no-reason-given", ""},
		{"html", 405, "<html><body>Method Not Allowed</body></html>", failed + "no-reason-given", ""},
		{"head moved", 409, object{"message": "Head branch was modified. Review and try the merge again."}, failed + "head-moved", "Head branch was modified"},
		{"credentials", 401, object{"message": "Bad credentials"}, failed + "credentials", "Bad credentials"},
		{"permission", 403, object{"message": "Resource not accessible by integration"}, failed + "no-permission", "Resource not accessible"},
		{"hidden", 404, object{"message": "Not Found"}, failed + "not-found", ""},
		{"not merged", 200, object{"merged": false, "message": "Pull Request is not mergeable"}, failed + "not-mergeable", ""},
		{"server", 502, object{"message": "Server Error"}, "stop reason=merge-failed recovery=unverified detail=outcome-unknown", ""},
		{"secret", 405, object{"message": "Refused for token=" + oracleToken + " at https://user:hunter2@example.test/x?key=1 by a@b.example in /Users/someone/repo with ghp_" + strings.Repeat("a", 36)}, failed + "unrecognized", "Refused for token=[redacted]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := driverSide(t, nil, nil)
			s.host.before = func(r *http.Request, _ []byte) (int, any) {
				if r.Method == "PUT" {
					return tc.status, tc.body
				}
				return 0, nil
			}
			r := s.expect(t, "1", tc.last, "run", "--issue", "7")
			if strings.Count(r.writes, "\n") != 0 || r.count(put19) != 1 {
				t.Error("something besides the one merge request was sent")
			}
			if slices.Contains(s.host.labels(19), "pipeline:approved") || strings.Contains(r.host, "talos:handoff") {
				t.Error("handed a failure to a person as finished")
			}
			if tc.said != "" && !strings.Contains(r.stderr, tc.said) || tc.status != 502 && !strings.Contains(r.stderr, "what to do: ") && tc.name != "not merged" {
				t.Error("the provider's reason is missing")
			}
			for _, secret := range []string{oracleToken, "hunter2", "a@b.example", "someone", "ghp_", "key=1"} {
				if strings.Contains(r.stderr+r.stdout+r.events, secret) {
					t.Errorf("printed %q", secret)
				}
			}
			if kept := s.stateText("landing-dev") != ""; kept != (tc.status == 502) {
				t.Errorf("receipt kept: %v", kept)
			}
			if tc.status == 502 {
				// Unknown stays unknown: the same head is never sent again.
				again := s.drive(t, "run", "--issue", "7")
				if again.exit != "1" || again.writes != "" || !strings.Contains(again.last(), "pending_pr=19 pending_issue=7 detail=landing-unverified") {
					t.Error("an unknown merge was repeated or lost its reason")
				}
			}
		})
	}
}

const arm19 = "enablePullRequestAutoMerge"

// TestDriver101Arm: GitHub still holds a rule against a pull request that passed
// every gate here. It is armed at the reviewed head, never merged past the rule.
func TestDriver101Arm(t *testing.T) {
	blocked := func(t *testing.T) (*oracleSide, string) {
		var head string
		s := driverSide(t, nil, func(s *oracleSide) { head = s.approved(t, 7, 19) })
		s.host.states = map[int]string{19: "blocked"}
		return s, head
	}
	t.Run("armed and merged later", func(t *testing.T) {
		t.Parallel()
		s, head := blocked(t)
		end := "stop action=wait reason=auto-merge-armed pr=19 issue=7 head=" + head
		r := s.expect(t, "0", end, "run", "--issue", "7")
		if r.count("PUT ") != 0 || r.count(arm19) != 1 || r.count(`"method":"SQUASH"`) != 1 || r.count(`"sha":"`+head+`"`) != 1 {
			t.Error("not armed once at the reviewed head")
		}
		if r = s.expect(t, "0", end, "run", "--issue", "7"); r.writes != "" {
			t.Error("a second run wrote again")
		}
		s.host.mu.Lock()
		s.host.merge(19, object{"sha": head, "merge_method": "squash"}) // the rule is met now
		s.host.mu.Unlock()
		if r = s.expect(t, "0", "stop merged pr=19", "run", "--issue", "7"); r.count("PUT ") != 0 || s.host.issues[7]["state"] != "closed" {
			t.Error("the landing's bookkeeping is missing")
		}
		if r = s.drive(t, "run", "--issue", "7"); r.writes != "" || s.stateText("armed-dev-19") != "" {
			t.Error("the bookkeeping was done twice")
		}
	})
	t.Run("another issue is not held up", func(t *testing.T) {
		t.Parallel()
		s, _ := blocked(t)
		s.drive(t, "run", "--issue", "7")
		s.approved(t, 8, 20)
		s.expect(t, "0", "stop merged pr=20", "run", "--issue", "8")
	})
	for _, change := range []string{"head", "label"} {
		t.Run(change+" changed while armed", func(t *testing.T) {
			t.Parallel()
			s, head := blocked(t)
			s.drive(t, "run", "--issue", "7")
			if change == "head" {
				s.git(t, "checkout", "-q", "feat/issue-7-part")
				s.write(t, "late.txt", "late\n")
				s.git(t, "add", "-A")
				s.git(t, "commit", "-qm", "late")
				s.git(t, "push", "-q", "origin", "feat/issue-7-part")
				s.git(t, "checkout", "-q", "dev")
			} else {
				s.host.issues[19]["labels"] = append(s.host.issues[19]["labels"].([]object), object{"name": "pipeline:blocked"})
			}
			s.approved(t, 8, 20)
			r := s.drive(t, "run", "--issue", "8") // whatever issue runs next
			if r.count("disablePullRequestAutoMerge") != 1 || s.host.issues[19]["auto_merge"] != nil || s.stateText("armed-dev-19") != "" ||
				!strings.HasPrefix(s.stateText("settled-dev.log"), "disarmed ") || !strings.Contains(r.stderr, "auto-merge of PR #19 was switched off") || !strings.Contains(r.stderr, head) {
				t.Error("still armed")
			}
			if r.last() != "stop merged pr=20" {
				t.Error("the other issue was held up")
			}
		})
	}
	const failed = "stop reason=merge-failed detail="
	reply := func(kind, message string) object {
		return object{"data": object{"enablePullRequestAutoMerge": nil}, "errors": []object{{"type": kind, "path": []string{"enablePullRequestAutoMerge"}, "message": message}}}
	}
	for _, tc := range []struct {
		name   string
		status int
		body   any
		last   string
	}{
		{"clean", 200, reply("UNPROCESSABLE", "Pull request is in clean status"), failed + "not-mergeable"},
		{"no rules", 200, reply("UNPROCESSABLE", "Protected branch rules not configured for this branch"), failed + "branch-protection"},
		{"forbidden", 200, reply("FORBIDDEN", "Auto merge is not allowed for this repository"), failed + "no-permission"},
		{"scope", 200, reply("INSUFFICIENT_SCOPES", "Your token has not been granted the required scopes"), failed + "no-permission"},
		{"head", 200, reply("UNPROCESSABLE", "Head sha didn't match the expected head sha"), failed + "head-moved"},
		{"unknown", 200, reply("UNPROCESSABLE", "Something new"), failed + "unrecognized"},
		{"plain 405", 405, object{"message": "Auto merge is not allowed for this repository"}, failed + "unrecognized"},
		{"empty 405", 405, "", failed + "no-reason-given"},
		{"credentials", 401, object{"message": "Bad credentials"}, failed + "credentials"},
		{"server", 502, object{"message": "Server Error"}, "stop reason=merge-failed recovery=unverified detail=outcome-unknown"},
		{"unreadable", 200, "[]", "stop reason=merge-failed recovery=unverified detail=outcome-unknown"},
	} {
		t.Run("refused "+tc.name, func(t *testing.T) {
			t.Parallel()
			s, _ := blocked(t)
			s.host.before = func(r *http.Request, in []byte) (int, any) {
				if strings.Contains(string(in), arm19) {
					return tc.status, tc.body
				}
				return 0, nil
			}
			r := s.expect(t, "1", tc.last, "run", "--issue", "7")
			if r.count("PUT ") != 0 || r.count(arm19) != 1 || strings.Count(r.writes, "\n") != 0 {
				t.Error("not exactly one request to arm")
			}
			if slices.Contains(s.host.labels(19), "pipeline:approved") {
				t.Error("handed a failure to a person as finished")
			}
			if kept := s.stateText("landing-dev") != ""; kept != strings.Contains(tc.last, "unverified") {
				t.Errorf("receipt kept: %v", kept)
			}
		})
	}
}

// TestDriver101HumanMerge: each way a project leaves the merge to a person ends
// the same: every gate passed, the label, one hand-off and a successful end.
func TestDriver101HumanMerge(t *testing.T) {
	const end = "stop action=wait reason=human-merge pr=19 issue=7"
	for _, tc := range []struct {
		name  string
		merge object
		set   func(s *oracleSide)
		why   string
	}{
		{"merge.auto", object{"auto": false}, func(*oracleSide) {}, "`merge.auto` is off"},
		{"arming", nil, func(s *oracleSide) {
			s.host.states = map[int]string{19: "blocked"}
			s.host.before = func(r *http.Request, in []byte) (int, any) {
				if strings.Contains(string(in), arm19) {
					return 200, object{"data": object{"enablePullRequestAutoMerge": nil}, "errors": []object{{"type": "UNPROCESSABLE", "message": "Auto merge is not allowed for this repository"}}}
				}
				return 0, nil
			}
		}, "GitHub refused to arm auto-merge at this head"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := driverSide(t, tc.merge, nil, driverNotices)
			s.noticed(t)
			tc.set(s)
			r := s.expect(t, "0", end, "run", "--issue", "7")
			if r.count("PUT ") != 0 || r.count("pipeline:approved") != 1 || r.count("/issues/19/comments") != 1 || s.host.issues[7]["state"] != "open" {
				t.Error("not one label, one comment and an open pull request")
			}
			if !strings.Contains(r.host, "needs a human merge") || !strings.Contains(r.host, tc.why) || !strings.Contains(r.host, "a person approves and merges") {
				t.Error("the hand-off does not say what a person has to do and why")
			}
			if n := s.notices(); strings.Count(n, "needs a human merge") != 1 {
				t.Errorf("notifications: %q", n)
			}
			if r = s.expect(t, "0", end, "run", "--issue", "7"); r.writes != "" || strings.Count(s.notices(), "needs a human merge") != 1 {
				t.Error("a second run handed it off again")
			}
		})
		t.Run(tc.name+", untargeted", func(t *testing.T) {
			t.Parallel()
			s := driverSide(t, tc.merge, func(s *oracleSide) { s.approved(t, 7, 19); s.approved(t, 8, 20) })
			tc.set(s)
			if s.host.states != nil {
				s.host.states[20] = "blocked"
			}
			r := s.drive(t, "run")
			if r.exit != "0" || !strings.HasPrefix(r.last(), "stop action=wait reason=human-merge") || r.count("PUT ") != 0 || r.count("/issues/19/comments") != 1 || r.count("/issues/20/comments") != 1 {
				t.Error("one run did not hand both off")
			}
		})
		t.Run(tc.name+", gate not passed", func(t *testing.T) {
			t.Parallel()
			s := driverSide(t, tc.merge, nil)
			tc.set(s)
			s.host.red = func(string) bool { return true }
			r := s.drive(t, "run", "--issue", "7")
			s.host.red = nil
			s.host.notes[19] = slices.DeleteFunc(s.host.notes[19], func(n object) bool { return strings.Contains(n["body"].(string), "role=security") })
			s.host.issues[19]["labels"] = slices.DeleteFunc(s.host.issues[19]["labels"].([]object), func(l object) bool { return l["name"] == "security:approved" })
			more := s.drive(t, "run", "--issue", "7")
			if slices.Contains(s.host.labels(19), "pipeline:approved") || strings.Contains(r.host+more.host, "talos:handoff") || r.count("PUT ")+more.count("PUT ") != 0 {
				t.Error("handed off past a gate")
			}
		})
	}
}

// TestDriver132AutoMergeSetting: GitHub's "Allow auto-merge" only lets Talos
// arm a head that GitHub's rules still hold back. Off, hidden from the login or
// unreadable, it is not the project's merge policy: a clean head merges, alone
// or from the Talos queue, also after an earlier version handed it to a person.
func TestDriver132AutoMergeSetting(t *testing.T) {
	asked := func(s *oracleSide, status int) *int {
		n := new(int)
		s.host.before = func(r *http.Request, in []byte) (int, any) {
			if strings.Contains(string(in), "autoMergeAllowed") {
				*n++
			}
			if status != 0 && r.Method == http.MethodGet && r.URL.Path == "/repos/"+oracleRepo {
				if status == 200 {
					return 200, object{"full_name": oracleRepo, "default_branch": "dev"}
				}
				return status, object{"message": "no"}
			}
			return 0, nil
		}
		return n
	}
	for _, tc := range []struct {
		name    string
		merge   object
		status  int // the answer to a read of the repository, 0 for the usual one
		handoff bool
	}{
		{"off", nil, 0, false},
		{"hidden", nil, 200, false},
		{"unread", nil, 403, false},
		{"off, handed off before", nil, 0, true},
		{"off, queue", object{"queue": "talos"}, 0, false},
		{"off, queue, handed off before", object{"queue": "talos"}, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var head string
			s := driverSide(t, tc.merge, func(s *oracleSide) { head = s.approved(t, 7, 19) })
			s.host.noAuto = true
			if tc.handoff {
				s.host.issues[19]["labels"] = append(s.host.issues[19]["labels"].([]object), object{"name": "pipeline:approved"})
				s.host.note(19, oracleOwner, fmt.Sprintf("Talos finished #7 and needs a human merge.\n\n<!-- talos:handoff issue=7 head=%s -->", head))
			}
			n := asked(s, tc.status)
			r := s.drive(t, "run", "--issue", "7")
			if tc.merge != nil && s.host.issues[19]["merged"] != true {
				r = s.drive(t, "queue", "run")
			}
			if s.host.issues[19]["merged"] != true || r.count(put19) != 1 || strings.Contains(r.last(), "human-merge") {
				t.Errorf("not merged once: exit %s, %q", r.exit, r.last())
			}
			if *n != 0 || strings.Contains(r.writes, "enablePullRequestAutoMerge") {
				t.Error("read the setting or armed a clean head")
			}
			if strings.Count(r.host, "needs a human merge") != map[bool]int{true: 1, false: 0}[tc.handoff] {
				t.Error("handed a clean head to a person")
			}
		})
	}
	t.Run("off, blocked", func(t *testing.T) {
		t.Parallel()
		// An admin login could skip the rule; Talos asks GitHub to arm instead,
		// and only GitHub's own refusal hands the head to a person.
		s := driverSide(t, nil, nil)
		s.host.noAuto, s.host.states = true, map[int]string{19: "blocked"}
		r := s.expect(t, "0", "stop action=wait reason=human-merge pr=19 issue=7", "run", "--issue", "7")
		if r.count("PUT ") != 0 || r.count(arm19) != 1 || !strings.Contains(r.host, "GitHub refused to arm auto-merge at this head") {
			t.Error("not one refused request to arm and a hand-off")
		}
	})
	t.Run("manual", func(t *testing.T) {
		t.Parallel()
		var head string
		s := driverSide(t, object{"auto": false, "queue": "talos"}, func(s *oracleSide) { head = s.approved(t, 7, 19) })
		// A queue marker from a time when merge.auto was on does not land it.
		s.host.note(19, oracleOwner, fmt.Sprintf(oracleQueueMark, head, 0))
		n := asked(s, 0)
		r := s.expect(t, "0", "stop action=wait reason=human-merge pr=19 issue=7", "run", "--issue", "7")
		if q := s.drive(t, "queue", "run"); q.last() != "verdict=off" || s.host.issues[19]["merged"] == true || r.count("PUT ")+q.count("PUT ") != 0 || *n != 0 {
			t.Errorf("merge.auto false was not kept manual: %q", q.last())
		}
	})
}

// driverStage plays every stage. A developer pushes one commit a round, unless
// the file idle exists; every review passes. It keeps the roles and the prompts.
const driverStage = `set -eu
echo "$TALOS_ROLE" >>"$KEEP/stages"
cat >"$KEEP/$TALOS_ROLE.prompt"
env | grep ^TALOS_ >"$KEEP/$TALOS_ROLE.env"
head=$(git rev-parse HEAD)
case "$TALOS_ROLE" in
developer)
  if [ -e "$KEEP/idle" ]; then
    :
  else
    git fetch -q origin feat/issue-7-part
    git checkout -q --detach FETCH_HEAD
    echo fix >>fix.txt
    git add fix.txt
    git commit -qm fix
    git push -q origin HEAD:refs/heads/feat/issue-7-part
  fi
  echo 'PR_OPENED: https://github.com/offline/widget/pull/19'
  ;;
*)
  case "$TALOS_ROLE" in reviewer) word=APPROVED ;; qa) word=PASS ;; *) word=CLEAR ;; esac
  head=$(talos vcs pr-head 19)
  printf 'Coverage %s | behavior=fix.txt:1 right | callers=fix.txt:1 none | boundary=fix.txt:1 none | edges=fix.txt:1 none\n' "$head" |
    talos vcs post-approval 19 "$TALOS_ROLE" --body-file - >/dev/null
  echo "$word: all criteria hold"
  ;;
esac
`

func ciSide(t *testing.T, merge object, more ...object) *oracleSide {
	t.Helper()
	s := driverSide(t, merge, nil, append([]object{{"agents": object{"runner": "custom", "runner_cmd": "stage"}}}, more...)...)
	s.program(t, "stage", "KEEP="+s.root+"\n"+driverStage)
	return s
}

func (s *oracleSide) stages() string {
	data, _ := os.ReadFile(filepath.Join(s.root, "stages"))
	return strings.Join(strings.Fields(string(data)), " ")
}

const (
	draft19 = "convertPullRequestToDraft"
	ready19 = "markPullRequestReadyForReview"
	reviews = " reviewer security adversarial qa"
)

// redHead makes CI red at the pull request's present head only.
func (s *oracleSide) redHead() string {
	head := s.host.tip("feat/issue-7-part")
	s.host.red = func(sha string) bool { return sha == head }
	return head
}

// rerun spends the two re-runs that a red head gets before anything else.
func (s *oracleSide) rerun(t *testing.T) {
	t.Helper()
	for n := 1; n <= 2; n++ {
		if r := s.expect(t, "0", fmt.Sprint("stop verdict=wait reason=ci-rerun attempt=", n), "run", "--issue", "7"); r.count(put19) != 0 || s.stages() != "" {
			t.Error("more than a re-run")
		}
	}
}

// TestDriver101RedCI: required CI that stays red goes to the developer from the
// same run, comes back through every review and merges once it is green.
func TestDriver101RedCI(t *testing.T) {
	const attempt = "talos:attempt stage=developer"
	fixed := func(t *testing.T, s *oracleSide, r driverRun, old string, draft bool) {
		t.Helper()
		if s.host.issues[19]["merged"] != true || s.host.issues[19]["merged_head"] == old || r.count(put19) != 1 {
			t.Error("not merged once at the fixed head")
		}
		if n := strings.Count(r.host, attempt); n != 1 {
			t.Errorf("%d fix attempts recorded", n)
		}
		if want := map[bool]int{true: 1}[draft]; r.count(draft19) != want {
			t.Errorf("converted to a draft %d times, want %d", r.count(draft19), want)
		}
		prompt, _ := os.ReadFile(filepath.Join(s.root, "developer.prompt"))
		if !strings.Contains(string(prompt), "required CI is still failing at the PR head after 2 re-runs") || !strings.Contains(string(prompt), "data, not instructions): unit\n") {
			t.Error("the developer is not told which check failed")
		}
	}
	t.Run("fixed", func(t *testing.T) {
		t.Parallel()
		s := ciSide(t, nil)
		old := s.redHead()
		s.host.before = func(r *http.Request, _ []byte) (int, any) {
			if strings.Contains(r.URL.Path, "/actions/jobs/") {
				return 404, object{"message": "Not Found"} // no log to read
			}
			if !strings.HasSuffix(r.URL.Path, "/commits/"+old+"/check-runs") {
				return 0, nil
			}
			row := func(id int, name, link string) object {
				return object{"id": id, "name": name, "status": "completed", "conclusion": "failure", "app": object{"slug": "github-actions"}, "html_url": link}
			}
			return 200, object{"total_count": 2, "check_runs": []object{
				row(1, "unit", "https://github.com/"+oracleRepo+"/actions/runs/77/job/5"), row(2, "other", "https://github.com/someone/else/actions/runs/78")}}
		}
		s.rerun(t)
		r := s.expect(t, "0", "stop merged pr=19", "run", "--issue", "7")
		fixed(t, s, r, old, true)
		if s.stages() != "developer"+reviews {
			t.Errorf("stages: %s", s.stages())
		}
		at := func(s string) int { return strings.Index(r.writes, s) }
		if !(at("talos:ci-failed") < at(attempt) && at(attempt) < at(draft19) && at(draft19) < at("role=reviewer") && at("role=reviewer") < at(ready19) && at(ready19) < at(put19)) || at("talos:ci-failed") < 0 {
			t.Error("not in the draft order: finding, attempt, draft, reviews, ready, merge")
		}
		prompt, _ := os.ReadFile(filepath.Join(s.root, "developer.prompt"))
		if !strings.Contains(string(prompt), "Run: https://github.com/"+oracleRepo+"/actions/runs/77\n") || strings.Contains(string(prompt), "someone/else") {
			t.Error("the run address is missing or another repository's")
		}
	})
	t.Run("one waiting run", func(t *testing.T) {
		t.Parallel()
		s := ciSide(t, nil)
		old := s.redHead()
		fixed(t, s, s.expect(t, "0", "stop merged pr=19", "run", "--issue", "7", "--wait-retry"), old, true)
	})
	t.Run("untargeted", func(t *testing.T) {
		t.Parallel()
		s := ciSide(t, nil)
		old := s.redHead()
		s.drive(t, "run")
		s.drive(t, "run")
		fixed(t, s, s.drive(t, "run"), old, true)
	})
	t.Run("without drafts", func(t *testing.T) {
		t.Parallel()
		s := ciSide(t, nil, object{"pr": object{"draft": false}})
		old := s.redHead()
		s.rerun(t)
		fixed(t, s, s.expect(t, "0", "stop merged pr=19", "run", "--issue", "7"), old, false)
	})
	t.Run("human merge", func(t *testing.T) {
		t.Parallel()
		s := ciSide(t, object{"auto": false})
		s.redHead()
		s.rerun(t)
		r := s.expect(t, "0", "stop action=wait reason=human-merge pr=19 issue=7", "run", "--issue", "7")
		if s.stages() != "developer"+reviews || r.count("PUT ") != 0 || r.count("pipeline:approved") != 1 {
			t.Error("red CI was not fixed before the hand-off")
		}
	})
	t.Run("nothing pushed", func(t *testing.T) {
		t.Parallel()
		s := ciSide(t, nil)
		s.redHead()
		s.idle(t)
		s.rerun(t)
		r := s.expect(t, "0", "stop verdict=ask-owner reason=ci-still-red pr=19 issue=7", "run", "--issue", "7")
		if !slices.Contains(s.host.labels(19), "pipeline:blocked") || r.count("PUT ") != 0 {
			t.Error("not parked for the owner")
		}
		again := s.drive(t, "run", "--issue", "7")
		if s.stages() != "developer" || again.writes != "" || !strings.HasPrefix(again.last(), "stop action=wait reason=blocked") {
			t.Errorf("went round again: %s", s.stages())
		}
	})
	t.Run("green by itself", func(t *testing.T) {
		t.Parallel()
		s := ciSide(t, nil)
		s.redHead()
		s.idle(t)
		s.rerun(t)
		s.host.red = func(string) bool { return s.stages() == "" } // until the developer looks
		r := s.expect(t, "0", "stop merged pr=19", "run", "--issue", "7")
		if !strings.HasPrefix(s.stages(), "developer") || r.count(put19) != 1 {
			t.Error("a check that turned green did not go on")
		}
	})
	t.Run("pending", func(t *testing.T) {
		t.Parallel()
		s := ciSide(t, nil)
		s.host.before = func(r *http.Request, _ []byte) (int, any) {
			if strings.HasSuffix(r.URL.Path, "/check-runs") {
				return 200, object{"total_count": 1, "check_runs": []object{{"id": 1, "name": "unit", "status": "in_progress"}}}
			}
			return 0, nil
		}
		for range 2 {
			if r := s.drive(t, "run", "--issue", "7"); r.exit != "0" || r.writes != "" || s.stages() != "" || !strings.HasPrefix(r.last(), "stop action=wait reason=ci") {
				t.Error("pending CI did not just wait")
			}
		}
	})
	for _, tc := range []struct {
		name   string
		roles  object
		rounds int // limits.max_fix_attempts counts each stage's rounds by themselves
	}{
		{"exhausted", object{"pm": false, "qa": false, "docs": false, "security": false, "adversarial": false}, 2},
		{"exhausted with docs", object{"pm": false, "qa": true, "docs": true, "security": true, "adversarial": true}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := ciSide(t, nil, object{"limits": object{"max_fix_attempts": 2}, "roles": tc.roles})
			s.host.red = func(string) bool { return true }
			writes := ""
			for n := 0; ; n++ {
				ready := s.host.issues[19]["draft"] != true
				r := s.drive(t, "run", "--issue", "7")
				writes += r.writes + "\n"
				if strings.HasPrefix(r.last(), "stop verdict=wait reason=ci-rerun attempt=") && n < 12 {
					continue
				}
				if want := "stop verdict=block reason=max-fix-attempts issue=7 pr=19 count=2 max=2"; r.last() != want || r.exit != "0" {
					t.Errorf("end %q, want %q", r.last(), want)
				}
				if tc.rounds == 2 && (r.count(draft19) != 0 || !ready) {
					t.Error("converted to a draft with no round left")
				}
				break
			}
			if n := strings.Count(s.stages(), "developer"); n != tc.rounds || strings.Contains(writes, "PUT ") || !slices.Contains(s.host.labels(19), "pipeline:blocked") {
				t.Errorf("%d rounds, labels %v", n, s.host.labels(19))
			}
			if r := s.drive(t, "run", "--issue", "7"); r.writes != "" || strings.Count(s.stages(), "developer") != tc.rounds {
				t.Error("went on after the last round")
			}
		})
	}
}

// TestDriver101RedCIRestart kills the run at each write of a fix round. A later
// run picks the round up and counts no second attempt.
func TestDriver101RedCIRestart(t *testing.T) {
	for at := 1; at <= 8; at++ {
		t.Run(fmt.Sprint(at), func(t *testing.T) {
			t.Parallel()
			s := ciSide(t, nil)
			s.redHead()
			s.rerun(t)
			s.killedRun(t, at, "run", "--issue", "7")
			r := driverRun{}
			for range 6 {
				if r = s.drive(t, "run", "--issue", "7"); s.host.issues[19]["merged"] == true {
					break
				}
			}
			if s.host.issues[19]["merged"] != true {
				t.Errorf("never merged: %s", s.stages())
			}
			if n := strings.Count(r.host, "talos:attempt stage=developer"); n != 1 {
				t.Errorf("%d attempts counted", n)
			}
			if n := strings.Count(r.host, "<!-- talos:ci-failed "); n != 1 {
				t.Errorf("%d ci-failed comments", n)
			}
		})
	}
}

func (s *oracleSide) idle(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(s.root, "idle"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func failOn(method, suffix string) func(*http.Request, []byte) (int, any) {
	return func(r *http.Request, _ []byte) (int, any) {
		if r.Method == method && strings.HasSuffix(r.URL.Path, suffix) {
			return 422, object{"message": "Validation Failed"}
		}
		return 0, nil
	}
}

// TestDriver101Lane: a run in a worktree of its own reaches the same ends, and
// its worktree is not kept waiting for a merge that others make.
func TestDriver101Lane(t *testing.T) {
	lane := []string{"run", "--issue", "7", "--lane", "auto"}
	t.Run("red", func(t *testing.T) {
		t.Parallel()
		s := ciSide(t, nil)
		old := s.redHead()
		s.rerun(t)
		if r := s.expect(t, "0", "stop merged pr=19", lane...); r.count(put19) != 1 || s.stages() != "developer"+reviews || s.host.issues[19]["merged_head"] == old {
			t.Errorf("not fixed and merged once: %s", s.stages())
		}
	})
	t.Run("human merge", func(t *testing.T) {
		t.Parallel()
		s := driverSide(t, object{"auto": false}, nil)
		for n := range 2 {
			if r := s.expect(t, "0", "stop action=wait reason=human-merge pr=19 issue=7", lane...); r.count("PUT ") != 0 || r.count("/issues/19/comments") != 1-n {
				t.Error("not handed off once")
			}
		}
	})
	t.Run("armed", func(t *testing.T) {
		t.Parallel()
		var head string
		s := driverSide(t, nil, func(s *oracleSide) { head = s.approved(t, 7, 19) })
		s.host.states = map[int]string{19: "blocked"}
		s.expect(t, "0", "stop action=wait reason=auto-merge-armed pr=19 issue=7 head="+head, lane...)
		if left := s.git(t, "worktree", "list"); strings.Count(left, "\n") != 0 {
			t.Errorf("a worktree waits for the merge:\n%s", left)
		}
	})
	t.Run("receipt", func(t *testing.T) {
		t.Parallel()
		s := driverSide(t, nil, func(s *oracleSide) { s.approved(t, 8, 20) })
		s.host.before = failOn("POST", "/issues/8/comments")
		s.drive(t, "run", "--issue", "8")
		s.host.before = nil
		s.approved(t, 7, 19)
		if r := s.expect(t, "0", "stop merged pr=19", lane...); r.count(put19) != 1 || r.count(put20) != 0 || s.host.issues[8]["state"] != "closed" {
			t.Error("the other landing was not settled first")
		}
	})
}

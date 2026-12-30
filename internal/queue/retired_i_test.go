package queue

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Ports of tests/test-merge-queue-929.sh (v0.29.0) that the native suite did not
// already assert.

// AC4: a trusted marker at an older head, or for another base, is rewritten at the
// current head. AC9: a failed marker read or write never reports the PR queued.
func TestRetiredIQueueMarkerFollowsTheHead(t *testing.T) {
	f := newFixture(t)
	p := f.pr(12, "a12.txt", "x\n")
	req := EnqueueRequest{PR: 12, Issue: 42, Head: f.head(p)}
	enqueue := func() Result {
		t.Helper()
		res, err := f.queue().Enqueue(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	for _, old := range []string{
		marked(queuedBody("main", shaA, "2026-11-01T00:00:00Z", "queued.", 0, 0)),
		marked(queuedBody("develop", req.Head, "2026-11-01T00:00:00Z", "queued.", 0, 0)),
	} {
		p.body = old
		writes := f.count("upsert-pr-comment")
		if res := enqueue(); res.Reason != "queued" {
			t.Errorf("stale marker: %q", res.Output())
		}
		if f.count("upsert-pr-comment") != writes+1 {
			t.Errorf("a stale marker was not rewritten:\n%s", old)
		}
		if !strings.Contains(p.body, "queue: base=main head="+req.Head+" ") {
			t.Errorf("the rewritten marker does not name the current head and base:\n%s", p.body)
		}
	}

	for _, verb := range []string{"read-comments", "upsert-pr-comment"} {
		p.body = ""
		f.answer = func(v string, _ []string) (string, error, bool) {
			return "", verbError{1, "HTTP 502"}, v == verb
		}
		res, err := f.queue().Enqueue(context.Background(), req)
		if err == nil && (res.Reason == "queued" || res.Verdict == "merge") {
			t.Errorf("a failed %s queued the PR: %q", verb, res.Output())
		}
		if f.count("merge") != 0 || len(f.landed) != 0 {
			t.Errorf("a failed %s merged", verb)
		}
	}
}

// test-merge-queue-930.sh AC14: origin refuses the candidate push, so no check is
// read and nothing lands. AC16: a failed list-prs or pr-head never cuts a candidate.
func TestRetiredIQueueRunNeedsAReadableQueueAndPush(t *testing.T) {
	f := newFixture(t)
	for n := 11; n <= 13; n++ {
		f.pr(n, fmt.Sprintf("a%d.txt", n), "x\n")
	}
	hook := filepath.Join(f.origin, "hooks", "pre-receive")
	script := "#!/bin/sh\nwhile read -r o n r; do\n  case \"$r\" in refs/heads/talos/queue/*) echo refused >&2; exit 1 ;; esac\ndone\nexit 0\n"
	if err := os.WriteFile(hook, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	res := f.run()
	if res.Verdict != "wait" || res.Reason != "candidate-unverified" || f.count("ref-checks-required") != 0 || len(f.landed) != 0 {
		t.Errorf("AC14 a refused push:\n%s", res.Output())
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}

	for _, verb := range []string{"list-prs", "pr-head"} {
		f.calls, f.landed = nil, nil
		f.answer = func(v string, args []string) (string, error, bool) {
			return "", verbError{1, "HTTP 502"}, v == verb && (verb == "list-prs" || args[0] == "12")
		}
		res := f.run()
		if res.Verdict != "wait" || res.Reason != "queue-state-unverified" || len(f.landed) != 0 || f.count("ref-checks-required") != 0 {
			t.Errorf("AC16 a failed %s:\n%s", verb, res.Output())
		}
	}
}

// ejectedMarkers counts the PRs whose queue marker says ejected.
func ejectedMarkers(f *fixture) int {
	n := 0
	for _, p := range f.prs {
		if strings.Contains(p.body, "queue: ejected") {
			n++
		}
	}
	return n
}

// test-merge-queue-931.sh AC4-AC9: bisection of a red candidate. A lone red PR
// and an all-red batch are ejected in order; a failed or pending check read
// mid-bisection, a red answer without a fail row, or a failed eject write merges
// and ejects nothing; a cancel row is a failed check.
func TestRetiredIQueueBisectionEdges(t *testing.T) {
	setup := func(t *testing.T, prs []int, bad ...string) *fixture {
		f := newFixture(t)
		for _, n := range prs {
			f.pr(n, fmt.Sprintf("a%d.txt", n), "x\n")
		}
		f.checks = func(sha string) (int, string) {
			for _, b := range bad {
				if f.originHas(sha, b) {
					return 1, red("unit")
				}
			}
			return 0, ""
		}
		return f
	}
	t.Run("AC4 a batch of one red PR", func(t *testing.T) {
		f := setup(t, []int{12}, "a12.txt")
		res := f.run()
		wantPRs(t, "ejected", res.Ejected, 12)
		if res.Verdict != "ejected" || len(f.landed) != 0 {
			t.Errorf("%s", res.Output())
		}
	})
	t.Run("AC5 every check red", func(t *testing.T) {
		f := setup(t, []int{11, 12, 13}, "a11.txt", "a12.txt", "a13.txt")
		res := f.run()
		wantPRs(t, "ejected", res.Ejected, 11, 12, 13)
		if res.Verdict != "ejected" || len(f.landed) != 0 {
			t.Errorf("%s", res.Output())
		}
	})
	for code, reason := range map[int]string{3: "checks-unverified", 2: "candidate-timeout"} {
		t.Run(fmt.Sprintf("AC6/AC7 sub-candidate exit %d", code), func(t *testing.T) {
			f := setup(t, []int{11, 12, 13})
			reads := 0
			f.checks = func(string) (int, string) {
				if reads++; reads == 1 {
					return 1, red("unit")
				}
				return code, ""
			}
			res := f.run()
			if res.Verdict != "wait" || res.Reason != reason || len(f.landed) != 0 || len(res.Ejected) != 0 || ejectedMarkers(f) != 0 {
				t.Errorf("%d reads:\n%s", reads, res.Output())
			}
		})
	}
	t.Run("AC8 a red answer naming no failed check", func(t *testing.T) {
		f := setup(t, []int{11, 12, 13})
		f.checks = func(sha string) (int, string) {
			if f.originHas(sha, "a12.txt") {
				return 1, "unit-tests\tpass\t1m\thttps://ci.example/ok\nlint\tpending\t0s\thttps://ci.example/p\n"
			}
			return 0, ""
		}
		res := f.run()
		if res.Verdict != "wait" || res.Reason != "checks-unverified" || len(f.landed) != 0 || ejectedMarkers(f) != 0 {
			t.Errorf("%s", res.Output())
		}
	})
	t.Run("AC8 a cancel row is a failed check", func(t *testing.T) {
		f := setup(t, []int{12})
		f.checks = func(string) (int, string) { return 1, "unit-tests\tcancel\t1m\thttps://ci.example/c\n" }
		res := f.run()
		wantPRs(t, "ejected", res.Ejected, 12)
		if !strings.Contains(f.prs[0].body, "https://ci.example/c") {
			t.Errorf("the eject comment lacks the cancel row's url:\n%s", f.prs[0].body)
		}
	})
	t.Run("AC9 the eject write fails", func(t *testing.T) {
		f := setup(t, []int{11, 12, 13}, "a12.txt")
		f.answer = func(verb string, _ []string) (string, error, bool) {
			return "", verbError{1, "HTTP 502"}, verb == "upsert-pr-comment"
		}
		res := f.run()
		if res.Verdict != "wait" || res.Reason != "queue-state-unverified" || len(f.landed) != 0 || !hasLine(res, "pr=12") {
			t.Errorf("%s", res.Output())
		}
		for _, e := range f.events {
			if e.Event == "queue_eject" {
				t.Errorf("a queue_eject event after a failed write: %+v", e)
			}
		}
	})
}

// test-merge-queue-checks-retry.sh AC1, AC2, AC4: a failed check read counts as
// pending and warns once per read; a success in between resets the count; a
// failed read during bisection is retried and ejects only the culprit.
func TestRetiredIQueueFailedCheckReadsAreRetried(t *testing.T) {
	seq := func(f *fixture, codes ...int) *int {
		reads := 0
		f.checks = func(sha string) (int, string) {
			c := codes[min(reads, len(codes)-1)]
			reads++
			if c == 1 {
				return 1, red("unit")
			}
			return c, ""
		}
		return &reads
	}
	warns := func(res Result) int {
		n := 0
		for _, l := range res.Lines {
			if strings.HasPrefix(l, "warn reason=checks-read-failed sha=") {
				n++
			}
		}
		return n
	}
	three := func(t *testing.T) *fixture {
		f := newFixture(t)
		for n := 11; n <= 13; n++ {
			f.pr(n, fmt.Sprintf("a%d.txt", n), "x\n")
		}
		return f
	}

	f := three(t)
	reads := seq(f, 3, 0)
	res := f.run()
	wantPRs(t, "AC1 merged", res.Merged, 11, 12, 13)
	if res.Verdict != "merged" || warns(res) != 1 || *reads != 2 {
		t.Errorf("AC1 one failed read then green: %d reads\n%s", *reads, res.Output())
	}

	f = three(t)
	reads = seq(f, 3, 3, 2, 3, 3, 0)
	res = f.run()
	wantPRs(t, "AC2 merged", res.Merged, 11, 12, 13)
	if res.Verdict != "merged" || warns(res) != 4 {
		t.Errorf("AC2 a pending answer resets the count: %d reads\n%s", *reads, res.Output())
	}

	f = newFixture(t)
	f.pr(11, "a11.txt", "x\n")
	f.pr(12, "a12.txt", "x\n")
	read := 0
	f.checks = func(sha string) (int, string) {
		read++
		if read == 2 {
			return 3, ""
		}
		if f.originHas(sha, "a12.txt") {
			return 1, red("unit")
		}
		return 0, ""
	}
	res = f.run()
	wantPRs(t, "AC4 ejected", res.Ejected, 12)
	wantPRs(t, "AC4 merged", res.Merged, 11)
	if warns(res) != 1 {
		t.Errorf("AC4 a failed bisection read:\n%s", res.Output())
	}
}

// test-merge-queue-ci-candidate.sh AC2 and test-merge-queue-ci-candidate-gates.sh
// AC4: under merge.queue_ci candidate the queue marks a draft member ready before
// it lands, merges a ready member and a draft member, and a failed ready-pr blocks
// and merges nothing.
func TestRetiredIQueueCandidateReadiesDraftMembers(t *testing.T) {
	setup := func(t *testing.T, readyCode int, prs ...int) *fixture {
		f := newFixture(t)
		for _, n := range prs {
			f.pr(n, fmt.Sprintf("a%d.txt", n), "x\n")
		}
		f.opt.QueueCI = func(context.Context, string) (string, bool, error) { return "candidate", false, nil }
		f.answer = func(verb string, args []string) (string, error, bool) {
			switch verb {
			case "pr-is-draft":
				if args[0] != "11" || len(f.prs) == 1 {
					return "draft\n", nil, true
				}
				return "ready\n", verbError{1, "ready"}, true
			case "ready-pr":
				if readyCode != 0 {
					return "", verbError{readyCode, "refused"}, true
				}
				return "", nil, true
			case "cancel-pr-runs":
				return "", nil, true
			}
			return "", nil, false
		}
		return f
	}
	f := setup(t, 0, 11, 12)
	readyAt := -1
	f.before = func(req LandRequest) {
		if req.PR == 12 && f.count("ready-pr 12") == 1 {
			readyAt = len(f.calls)
		}
	}
	res := f.run()
	wantPRs(t, "merged", res.Merged, 11, 12)
	if f.count("ready-pr 12") != 1 || f.count("ready-pr 11") != 0 || f.count("cancel-pr-runs 11") != 0 || readyAt < 0 {
		t.Errorf("ready-pr before PR 12 lands, none for PR 11: %v\n%s", f.calls, res.Output())
	}
	cancel := -1
	for i, c := range f.calls {
		if strings.HasPrefix(c, "cancel-pr-runs 12") {
			cancel = i
		}
	}
	if cancel < readyAt {
		t.Errorf("cancel-pr-runs 12 at %d, PR 12 landed after call %d: %v", cancel, readyAt, f.calls)
	}
	f = setup(t, 1, 11)
	res = f.run()
	if res.Verdict != "block" || res.Reason != "ready-pr-failed" || len(f.landed) != 0 {
		t.Errorf("a failed ready-pr: %d landed\n%s", len(f.landed), res.Output())
	}
}

// test-merge-queue-drain.sh AC2, AC3: the lock holder drains the queue pass after
// pass, but stops after merge.queue_batch * 4 PRs and at a pass that ends wait.
func TestRetiredIQueueDrainIsBounded(t *testing.T) {
	f := newFixture(t)
	f.config["merge.queue_batch"] = 1
	for n := 11; n <= 16; n++ {
		f.pr(n, fmt.Sprintf("a%d.txt", n), "x\n")
	}
	cands := 0
	f.checks = func(string) (int, string) { cands++; return 0, "" }
	res := f.run()
	wantPRs(t, "AC3 merged", res.Merged, 11, 12, 13, 14)
	if res.Verdict != "merged" || cands != 4 {
		t.Errorf("AC3 %d candidates:\n%s", cands, res.Output())
	}

	f = newFixture(t)
	f.config["merge.queue_batch"] = 1
	f.pr(11, "a11.txt", "x\n")
	f.pr(12, "a12.txt", "x\n")
	seen := map[string]bool{}
	f.checks = func(sha string) (int, string) { seen[sha] = true; return 2, "" }
	res = f.run()
	if res.Verdict != "wait" || res.Reason != "candidate-timeout" || len(seen) != 1 || len(f.landed) != 0 {
		t.Errorf("AC2 a timed-out pass started another: %d candidates\n%s", len(seen), res.Output())
	}
}

// test-merge-queue-generated.sh AC2, AC3, AC5: a generator that fails, leaves a
// conflict marker or changes a tracked file outside merge.generated_paths leaves
// the PR out as generate-failed; with only one of the two keys set the conflict is
// the developer's, as without keys.
func TestRetiredIQueueGeneratedFailures(t *testing.T) {
	run := func(t *testing.T, keys map[string]any, gen func(dir string) error) Result {
		f := newFixture(t)
		for k, v := range keys {
			f.config[k] = v
		}
		f.mainCommit("gen.txt", "base\n")
		f.mainCommit("other.txt", "keep\n")
		f.pr(11, "gen.txt", "one\n")
		p := f.pr(12, "gen.txt", "two\n")
		old := f.head(p)
		f.opt.Generate = func(_ context.Context, req GenerateRequest) error { return gen(req.Dir) }
		res := f.run()
		wantPRs(t, "merged", res.Merged, 11)
		if f.head(p) != old {
			t.Errorf("a PR left out was pushed")
		}
		return res
	}
	both := map[string]any{"merge.generated_paths": []string{"gen.txt"}, "merge.generate_command": "make gen"}
	for name, gen := range map[string]func(string) error{
		"AC2 a failing generator": func(string) error { return fmt.Errorf("exit 1") },
		"AC3 a conflict marker left": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "gen.txt"), []byte("<<<<<<< ours\none\n=======\ntwo\n>>>>>>> theirs\n"), 0o644)
		},
		"AC3 a tracked file outside the paths": func(dir string) error {
			if err := os.WriteFile(filepath.Join(dir, "gen.txt"), []byte("one and two\n"), 0o644); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(dir, "other.txt"), []byte("changed\n"), 0o644)
		},
	} {
		t.Run(name, func(t *testing.T) {
			wantLines(t, run(t, both, gen), "conflict=12 action=generate-failed")
		})
	}
	ok := func(dir string) error {
		return os.WriteFile(filepath.Join(dir, "gen.txt"), []byte("one and two\n"), 0o644)
	}
	for name, keys := range map[string]map[string]any{
		"AC5 keys unset":           {},
		"AC5 only the paths set":   {"merge.generated_paths": []string{"gen.txt"}},
		"AC5 only the command set": {"merge.generate_command": "make gen"},
	} {
		t.Run(name, func(t *testing.T) {
			wantLines(t, run(t, keys, ok), "conflict=12 action=developer")
		})
	}
}

// test-merge-queue-known-flakes.sh AC1-AC3: a red candidate whose only failed
// checks are known flakes gets one re-run of its CI apart from merge.queue_retry;
// a flake that fails again is ejected; a flake beside another failure is not
// re-run.
func TestRetiredIQueueKnownFlakes(t *testing.T) {
	setup := func(t *testing.T, redReads int, failed string) (*fixture, Result) {
		f := newFixture(t)
		f.pr(11, "a.txt", "x\n")
		f.config["ci.known_flakes"], f.config["merge.queue_retry"] = []string{"e2e"}, 0
		reads := 0
		f.checks = func(string) (int, string) {
			if reads++; reads <= redReads {
				return 1, "unit\tpass\t1m\tu\n" + failed
			}
			return 0, ""
		}
		return f, f.run()
	}
	f, res := setup(t, 1, red("e2e"))
	wantPRs(t, "AC1 merged", res.Merged, 11)
	sha := f.landed[0].CandidateSHA
	wantLines(t, res, "flake_rerun="+sha+" checks=e2e")
	if f.count("rerun-ci --sha "+sha) != 1 || len(res.Ejected) != 0 {
		t.Errorf("AC1 one flake re-run of the candidate:\n%s", res.Output())
	}
	for _, l := range res.Lines {
		if strings.HasPrefix(l, "rerun=") {
			t.Errorf("AC1 a merge.queue_retry re-run under retry 0: %q", l)
		}
	}

	f, res = setup(t, 99, red("e2e"))
	wantPRs(t, "AC2 ejected", res.Ejected, 11)
	if res.Verdict != "ejected" || len(f.landed) != 0 {
		t.Errorf("AC2 the flake failed again:\n%s", res.Output())
	}

	f, res = setup(t, 99, red("e2e")+red("lint"))
	wantPRs(t, "AC3 ejected", res.Ejected, 11)
	if f.count("rerun-ci") != 0 || strings.Contains(res.Output(), "flake_rerun=") {
		t.Errorf("AC3 a flake beside another failure was re-run:\n%s", res.Output())
	}
}

// test-merge-queue-parallel.sh AC4, AC6, AC7: parallel 5 has five candidates on
// origin at the first check read and drains five PRs; a rate-limited head read
// while building the chain ends only the chain; the culprit's eject comment links
// the failing run.
func TestRetiredIQueueParallelChain(t *testing.T) {
	f := newFixture(t)
	f.config["merge.queue_batch"], f.config["merge.queue_parallel"] = 1, 5
	for n := 11; n <= 15; n++ {
		f.pr(n, fmt.Sprintf("a%d.txt", n), "x\n")
	}
	first := -1
	f.checks = func(string) (int, string) {
		if first < 0 {
			first = len(strings.Fields(gitIn(t, f.origin, "for-each-ref", "--format=%(refname)", "refs/heads/talos/")))
		}
		return 0, ""
	}
	res := f.run()
	wantPRs(t, "AC7 merged", res.Merged, 11, 12, 13, 14, 15)
	if first != 5 {
		t.Errorf("AC7 %d candidates on origin at the first check read", first)
	}

	f = newFixture(t)
	f.config["merge.queue_batch"], f.config["merge.queue_parallel"] = 1, 2
	for n := 11; n <= 13; n++ {
		f.pr(n, fmt.Sprintf("a%d.txt", n), "x\n")
	}
	heads := 0
	f.answer = func(verb string, args []string) (string, error, bool) {
		if verb == "pr-head" && args[0] == "12" {
			if heads++; heads == 2 {
				return "", verbError{7, "rate-limited reset=1"}, true
			}
		}
		return "", nil, false
	}
	res = f.run()
	wantPRs(t, "AC6 merged", res.Merged, 11, 12, 13)
	if heads < 2 {
		t.Errorf("AC6 the rate-limited read was never made (%d reads of PR 12's head)", heads)
	}

	f = newFixture(t)
	f.config["merge.queue_batch"], f.config["merge.queue_parallel"] = 1, 2
	f.pr(11, "a11.txt", "x\n")
	f.pr(12, "a12.txt", "x\n")
	f.checks = func(sha string) (int, string) {
		if f.originHas(sha, "a11.txt") {
			return 1, "unit\tfail\t1m\thttps://ci.example/run/77\n"
		}
		return 0, ""
	}
	res = f.run()
	wantPRs(t, "AC4 ejected", res.Ejected, 11)
	if !strings.Contains(f.prs[0].body, "https://ci.example/run/77") {
		t.Errorf("AC4 the eject comment does not link the failing run:\n%s", f.prs[0].body)
	}
}

// test-merge-queue-remote-lock-1140.sh AC3: the remote lock ref is released on
// every exit: merged, empty, a timed-out candidate and an ejected PR.
func TestRetiredIQueueRemoteLockReleasedOnEveryExit(t *testing.T) {
	for name, c := range map[string]struct {
		prs     int
		code    int
		verdict string
	}{
		"merged": {1, 0, "merged"}, "empty": {0, 0, "empty"}, "timeout": {1, 2, "wait"}, "ejected": {1, 1, "ejected"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.config["merge.queue_lock"] = "remote"
			for n := 0; n < c.prs; n++ {
				f.pr(11+n, "a.txt", "x\n")
			}
			f.checks = func(string) (int, string) {
				if c.code == 1 {
					return 1, red("unit")
				}
				return c.code, ""
			}
			res := f.run()
			if res.Verdict != c.verdict || f.lockRef() != "" {
				t.Errorf("lock %q after:\n%s", f.lockRef(), res.Output())
			}
		})
	}
}

// test-merge-queue-retry-950.sh AC1-AC4: a red candidate is re-run up to
// merge.queue_retry times (default 1) at the same sha before bisection; red on
// every re-run is ejected; retry 0 ejects at once.
func TestRetiredIQueueRetryRerunsTheSameCandidate(t *testing.T) {
	for _, c := range []struct {
		name     string
		retry    any
		red      int
		verdict  string
		reruns   int
		checkRds int
	}{
		{"AC1 default, red once", nil, 1, "merged", 1, 2},
		{"AC2 default, red twice", nil, 99, "ejected", 1, 2},
		{"AC3 retry 0", 0, 99, "ejected", 0, 1},
		{"AC1 retry 3, red three times", 3, 3, "merged", 3, 4},
		{"AC2 retry 2, always red", 2, 99, "ejected", 2, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			if c.retry == nil {
				delete(f.config, "merge.queue_retry")
			} else {
				f.config["merge.queue_retry"] = c.retry
			}
			f.pr(11, "a.txt", "x\n")
			var shas []string
			f.checks = func(sha string) (int, string) {
				shas = append(shas, sha)
				if len(shas) <= c.red {
					return 1, red("unit")
				}
				return 0, ""
			}
			res := f.run()
			if res.Verdict != c.verdict || f.count("rerun-ci") != c.reruns || len(shas) != c.checkRds {
				t.Errorf("%d re-runs, %d reads:\n%s", f.count("rerun-ci"), len(shas), res.Output())
			}
			for _, s := range shas {
				if s != shas[0] {
					t.Errorf("AC4 a re-run read another sha: %v", shas)
				}
			}
			if c.reruns > 0 && f.count("rerun-ci --sha "+shas[0]) != c.reruns {
				t.Errorf("AC4 rerun-ci does not name the candidate sha: %v", f.calls)
			}
			if f.count("label-pr")+f.count("comment-pr") != 0 && c.verdict == "merged" {
				t.Errorf("AC4 a PR label or comment changed: %v", f.calls)
			}
		})
	}
}

// test-merge-queue-solo.sh AC1-AC4: a PR that changes a solo path, carries a
// solo label, or whose changed files cannot be read is batched alone; with only
// labels set no changed-files read is made; with neither key nothing changes.
func TestRetiredIQueueSoloMembers(t *testing.T) {
	cands := func(res Result) []string {
		var out []string
		for _, l := range res.Lines {
			if i := strings.Index(l, " prs="); strings.HasPrefix(l, "candidate=") && i > 0 {
				out = append(out, l[i+5:])
			}
		}
		return out
	}
	solos := func(res Result) int {
		n := 0
		for _, l := range res.Lines {
			if l == "solo=12" {
				n++
			}
		}
		return n
	}
	setup := func(t *testing.T, keys map[string]any, mod func(f *fixture)) (*fixture, Result) {
		f := newFixture(t)
		for k, v := range keys {
			f.config[k] = v
		}
		for n := 11; n <= 13; n++ {
			p := f.pr(n, fmt.Sprintf("a%d.txt", n), "x\n")
			p.files = fmt.Sprintf("a%d.txt\n", n)
		}
		if mod != nil {
			mod(f)
		}
		return f, f.run()
	}
	alone := "11 12 13"
	f, res := setup(t, map[string]any{"merge.queue_solo_paths": []string{"db/migrations/*"}}, func(f *fixture) {
		f.prs[1].files = "db/migrations/001.sql\n"
	})
	if got := strings.Join(cands(res), " "); got != alone || solos(res) == 0 {
		t.Errorf("AC1 a solo path: candidates %q\n%s", got, res.Output())
	}
	wantPRs(t, "AC1 merged", res.Merged, 11, 12, 13)

	f, res = setup(t, map[string]any{"merge.queue_solo_labels": []string{"solo"}}, func(f *fixture) {
		f.prs[1].labels = []string{"solo"}
	})
	if got := strings.Join(cands(res), " "); got != alone || solos(res) == 0 || f.count("pr-files") != 0 {
		t.Errorf("AC2 a solo label: candidates %q, %d pr-files\n%s", got, f.count("pr-files"), res.Output())
	}
	_, res = setup(t, map[string]any{"merge.queue_solo_labels": []string{"solo"}}, nil)
	if got := strings.Join(cands(res), " "); got != "11,12,13" {
		t.Errorf("AC2 no PR carries the label: candidates %q", got)
	}

	_, res = setup(t, map[string]any{"merge.queue_solo_paths": []string{"db/migrations/*"}}, func(f *fixture) {
		f.answer = func(verb string, args []string) (string, error, bool) {
			return "", verbError{1, "HTTP 502"}, verb == "pr-files" && args[0] == "12"
		}
	})
	if got := strings.Join(cands(res), " "); got != alone || solos(res) == 0 {
		t.Errorf("AC3 an unreadable changed-files list: candidates %q\n%s", got, res.Output())
	}

	f, res = setup(t, nil, nil)
	if got := strings.Join(cands(res), " "); got != "11,12,13" || f.count("pr-files") != 0 || solos(res) != 0 {
		t.Errorf("AC4 no solo keys: candidates %q, %d pr-files", got, f.count("pr-files"))
	}
}

// test-merge-queue-timeout-946.sh AC2-AC6: merge.queue_timeout_s sets how many
// 30 s check reads a candidate gets: 7200 s is 240, green on read 200 merges, 30
// and 59 are one read, a bad value stops before anything is read, and a timeout
// during bisection ejects nothing. test-merge-queue-status.sh AC1 (timeout): a
// dropped candidate's PR is shown queued again.
func TestRetiredIQueueTimeoutBoundsTheReads(t *testing.T) {
	for _, c := range []struct {
		timeout any
		green   int
		reads   int
		verdict string
	}{
		{7200, 0, 240, "wait"}, {7200, 200, 200, "merged"}, {30, 0, 1, "wait"}, {59, 0, 1, "wait"},
	} {
		t.Run(fmt.Sprint(c.timeout, "/", c.green), func(t *testing.T) {
			f := newFixture(t)
			f.config["merge.queue_timeout_s"] = c.timeout
			f.pr(11, "a.txt", "x\n")
			reads := 0
			f.checks = func(string) (int, string) {
				if reads++; c.green > 0 && reads >= c.green {
					return 0, ""
				}
				return 2, ""
			}
			res := f.run()
			if res.Verdict != c.verdict || reads != c.reads {
				t.Errorf("%d reads:\n%s", reads, res.Output())
			}
			if c.verdict == "wait" && !strings.Contains(f.prs[0].body, "State: queued, position 1.") {
				t.Errorf("status AC1: the dropped candidate's PR is not queued again:\n%s", f.prs[0].body)
			}
		})
	}
	for _, bad := range []any{"abc", 0, -1, "30s"} {
		f := newFixture(t)
		f.config["merge.queue_timeout_s"] = bad
		f.pr(11, "a.txt", "x\n")
		res := f.run()
		if res.Output() != "stop reason=config-unreadable\n" || f.count("ref-checks-required") != 0 {
			t.Errorf("AC5 queue_timeout_s=%v: %q", bad, res.Output())
		}
	}

	f := newFixture(t)
	f.config["merge.queue_timeout_s"] = 60
	for n := 11; n <= 13; n++ {
		f.pr(n, fmt.Sprintf("a%d.txt", n), "x\n")
	}
	reads := 0
	f.checks = func(string) (int, string) {
		if reads++; reads == 1 {
			return 1, red("unit")
		}
		return 2, ""
	}
	res := f.run()
	if res.Reason != "candidate-timeout" || reads != 3 || len(res.Ejected) != 0 || ejectedMarkers(f) != 0 {
		t.Errorf("AC6 a bisection timeout: %d reads\n%s", reads, res.Output())
	}
}

// test-merge-queue-930.sh AC15: an empty queue deletes the stale candidates of its
// own base and no other branch.
func TestRetiredIQueueRunDeletesOnlyItsStaleCandidates(t *testing.T) {
	f := newFixture(t)
	for _, b := range []string{"talos/queue/main-1", "talos/queue/main-2", "talos/queue/develop-1", "talos/queue-x", "feature/x"} {
		gitIn(t, f.seed, "push", "-q", "origin", "main:refs/heads/"+b)
	}
	res, err := f.queue().Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != "empty" {
		t.Errorf("verdict = %q", res.Output())
	}
	wantLines(t, res, "cleanup=talos/queue/main-1", "cleanup=talos/queue/main-2")
	got := strings.Fields(gitIn(t, f.origin, "for-each-ref", "--format=%(refname:short)", "refs/heads/"))
	sort.Strings(got)
	if want := "feature/x main talos/queue-x talos/queue/develop-1"; strings.Join(got, " ") != want {
		t.Errorf("branches left = %v, want %s", got, want)
	}
}

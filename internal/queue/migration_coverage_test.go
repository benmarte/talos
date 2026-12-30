package queue

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestQueueRetryWhileJobsSettle(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answers []int
		verdict string
	}{
		{"settled then transient read failure", []int{2, 2, 0}, "merged"},
		{"never settled", []int{2, 2, 2}, "wait"},
		{"rerun refused", []int{1}, "ejected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.config["merge.queue_retry"], f.config["merge.queue_timeout_s"] = 1, 90
			f.pr(11, "a.txt", "x\n")
			var sha string
			var start time.Time
			asks := 0
			f.answer = func(verb string, args []string) (string, error, bool) {
				if verb != "rerun-ci" {
					return "", nil, false
				}
				if asks >= len(tc.answers) || !slices.Equal(args, []string{"--sha", sha}) || f.now.Sub(start) != time.Duration(asks)*30*time.Second {
					t.Fatalf("rerun %d at %v: %v", asks+1, f.now.Sub(start), args)
				}
				code := tc.answers[asks]
				asks++
				return "", verbError{code, "rerun unavailable"}, code != 0
			}
			f.checks = func(at string) (int, string) {
				if sha == "" {
					sha, start = at, f.now
					return 1, red("unit")
				}
				if at != sha || tc.verdict != "merged" {
					t.Fatalf("unexpected check of %s", at)
				}
				switch f.now.Sub(start) {
				case 90 * time.Second:
					return 3, ""
				case 120 * time.Second:
					return 0, ""
				default:
					t.Fatalf("checked after %v", f.now.Sub(start))
					return 0, ""
				}
			}
			res := f.run()
			if asks != len(tc.answers) || res.Verdict != tc.verdict {
				t.Fatalf("%d rerun requests: %s", asks, res.Output())
			}
			switch tc.verdict {
			case "merged":
				wantLines(t, res, "rerun=1 sha="+sha, "warn reason=checks-read-failed sha="+sha+" attempt=1")
				wantPRs(t, "merged", res.Merged, 11)
				wantPRs(t, "ejected", res.Ejected)
			case "wait":
				wantLines(t, res, "reason=candidate-timeout")
				wantPRs(t, "ejected", res.Ejected)
			case "ejected":
				wantPRs(t, "ejected", res.Ejected, 11)
			}
			if tc.verdict != "merged" && (len(f.landed) != 0 || strings.Contains(res.Output(), "rerun=")) {
				t.Fatalf("unstarted retry counted or landed: %s", res.Output())
			}
		})
	}
}

func TestQueuePendingMemberDisappears(t *testing.T) {
	f := newFixture(t)
	p := f.pr(11, "a.txt", "x\n")
	f.pr(12, "b.txt", "y\n")
	var checked []string
	f.checks = func(sha string) (int, string) {
		checked = append(checked, sha)
		if len(checked) == 1 {
			p.closed = true
			return 2, ""
		}
		return 0, ""
	}
	res := f.run()
	wantPRs(t, "merged", res.Merged, 12)
	if len(checked) != 2 || checked[0] == checked[1] || len(f.landed) != 1 || f.landed[0].CandidateSHA != checked[1] || f.originHas("main", "a.txt") {
		t.Fatalf("stale candidate reused: checked %v, landed %+v", checked, f.landed)
	}
}

func TestQueueHeadChangesDuringChecks(t *testing.T) {
	for _, result := range []string{"green", "red", "unreadable head"} {
		t.Run(result, func(t *testing.T) {
			f := newFixture(t)
			p := f.pr(11, "a.txt", "x\n")
			f.checks = func(string) (int, string) {
				if result == "unreadable head" {
					head := f.head(p)
					f.answer = func(verb string, _ []string) (string, error, bool) {
						return head, verbError{1, "unavailable"}, verb == "pr-head"
					}
				} else {
					gitIn(t, f.seed, "push", "-q", "-f", "origin", "main:refs/heads/"+p.branch)
				}
				if result == "green" {
					return 0, ""
				}
				return 1, red("unit")
			}
			res := f.run()
			if len(f.landed) != 0 || len(res.Ejected) != 0 || strings.Contains(p.body, "State: ejected") {
				t.Fatalf("applied an old CI result: %s\n%s", res.Output(), p.body)
			}
			switch result {
			case "green":
				wantLines(t, res, "reason=head-moved")
			case "red":
				wantLines(t, res, "skipped=11 reason=head-changed")
			default:
				wantLines(t, res, "reason=queue-state-unverified")
			}
		})
	}
}

func TestQueueMissingObjectDoesNotEvictMember(t *testing.T) {
	f := newFixture(t)
	p := f.pr(11, "a.txt", "x\n")
	original := strings.ReplaceAll(p.body, f.head(p), shaA)
	p.body = original
	f.pr(12, "b.txt", "y\n")
	f.answer = func(verb string, args []string) (string, error, bool) {
		return shaA, nil, verb == "pr-head" && args[0] == "11"
	}
	res := f.run()
	wantLines(t, res, "skipped=11 reason=head-missing")
	wantPRs(t, "merged", res.Merged, 12)
	if p.body != original || len(res.Ejected) != 0 || f.originHas("main", "a.txt") {
		t.Fatalf("missing member lost its place: %s\n%s", res.Output(), p.body)
	}
}

func TestQueueRebaseConflictCanReenter(t *testing.T) {
	f := newFixture(t)
	f.config["merge.method"] = "rebase"
	p := f.pr(11, "base.txt", "intermediate\n")
	gitIn(t, f.seed, "checkout", "-q", p.branch)
	f.write("base.txt", "base\n")
	f.write("a.txt", "final\n")
	f.commit("restore base file")
	old := f.head(p)
	gitIn(t, f.seed, "push", "-q", "origin", p.branch)
	head := f.head(p)
	p.body = strings.ReplaceAll(p.body, old, head)
	f.mainCommit("base.txt", "changed on main\n")
	res := f.run()
	wantLines(t, res, "conflict=11 action=mergebase")
	if len(f.landed) != 0 || len(res.Ejected) != 0 {
		t.Fatalf("a conflicting intermediate commit was landed or blamed on CI: %s", res.Output())
	}
	// The net diff is clean, so the mechanical sync can push a new head.
	synced := f.head(p)
	if synced == head || !strings.Contains(p.body, "left=1") {
		t.Fatalf("no sync or departure at the old head: %s", p.body)
	}
	res, err := f.queue().Enqueue(t.Context(), EnqueueRequest{PR: 11, Issue: 41, Head: synced})
	if err != nil || res.Reason != "queued" || !strings.Contains(p.body, "head="+synced) || strings.Contains(p.body, "left=1") {
		t.Fatalf("reentry: %v %s\n%s", err, res.Output(), p.body)
	}
}

func TestQueueDrainTrustStop(t *testing.T) {
	for _, when := range []string{"initial", "after landing"} {
		t.Run(when, func(t *testing.T) {
			f := newFixture(t)
			f.config["merge.queue_batch"] = 1
			f.pr(11, "a.txt", "x\n")
			f.pr(12, "b.txt", "y\n")
			f.answer = func(verb string, _ []string) (string, error, bool) {
				return "", verbError{2, "identity unavailable"}, verb == "current-user" && (when == "initial" || len(f.landed) > 0)
			}
			res := f.run()
			const stop = "stop reason=trust-unverified"
			if res.ExitCode != 1 || res.Stop != "trust-unverified" || !strings.HasSuffix(res.Output(), stop+"\n") {
				t.Fatalf("trust failure: %+v", res)
			}
			if when == "initial" {
				if res.Output() != stop+"\n" || len(f.landed) != 0 {
					t.Fatalf("initial stop: %+v", res)
				}
				return
			}
			wantPRs(t, "merged", res.Merged, 11)
			wantLines(t, res, "merged=11 issue=41")
			if res.Lines[0] != "verdict=merged" || strings.Count(res.Output(), "verdict=") != 1 {
				t.Fatalf("completed pass lost: %s", res.Output())
			}
		})
	}
}

func TestQueueRemoteContentionBetweenPasses(t *testing.T) {
	for _, scenario := range []string{"busy", "expired", "unreadable", "released after failed read", "drained elsewhere", "stop"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFixture(t)
			f.config["merge.queue_lock"], f.config["merge.queue_batch"], f.config["merge.queue_timeout_s"] = "remote", 1, 60
			f.opt.LaneStop = filepath.Join(t.TempDir(), "lane.stop")
			first := f.pr(11, "a.txt", "x\n")
			second := f.pr(12, "b.txt", "y\n")
			var other string
			f.answer = func(verb string, _ []string) (string, error, bool) {
				if verb == "list-prs" && first.closed && other == "" {
					if f.lockRef() != "" {
						t.Fatal("remote lease not released between passes")
					}
					msg := lockMessage("other@host", 1, f.now.Unix()+500)
					switch scenario {
					case "expired", "drained elsewhere":
						msg = lockMessage("other@host", 1, f.now.Unix()+15)
					case "unreadable", "released after failed read":
						msg = "malformed lease"
					}
					other = f.plantLock(msg)
				}
				return "", nil, false
			}
			q := f.queue()
			sleep := q.sleep
			q.sleep = func(ctx context.Context, d time.Duration) error {
				switch scenario {
				case "released after failed read":
					gitIn(t, f.origin, "update-ref", "-d", "refs/talos/queue-lock/main", other)
				case "drained elsewhere":
					second.closed = true
				case "stop":
					if err := os.WriteFile(f.opt.LaneStop, nil, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				return sleep(ctx, d)
			}
			start := f.now
			res, err := q.Run(t.Context())
			if err != nil || other == "" || res.Lines[0] != "verdict=merged" {
				t.Fatalf("first pass: %v %+v", err, res)
			}
			f.clean()
			switch scenario {
			case "expired", "released after failed read":
				wantPRs(t, "merged", res.Merged, 11, 12)
				if f.lockRef() != "" || !f.now.After(start) || f.now.Sub(start) >= time.Minute {
					t.Fatalf("did not resume within the budget: %s", res.Output())
				}
			case "drained elsewhere":
				wantPRs(t, "merged", res.Merged, 11)
				if strings.Count(res.Output(), "verdict=") != 1 || f.count("ref-checks-required") != 1 || f.lockRef() != "" {
					t.Fatalf("drained while waiting: %s", res.Output())
				}
			default:
				wantPRs(t, "merged", res.Merged, 11)
				wantLines(t, res, "verdict=wait")
				if scenario == "stop" {
					wantLines(t, res, "reason=stop-requested")
				} else {
					wantLines(t, res, "reason=queue-busy")
					if f.now.Sub(start) != time.Minute {
						t.Fatalf("waited %v, want 60s", f.now.Sub(start))
					}
				}
				if f.lockRef() != other || f.count("ref-checks-required") != 1 || len(f.landed) != 1 {
					t.Fatalf("interfered with another holder: %s", res.Output())
				}
			}
		})
	}
}

func TestQueueSpeculativeTimeoutLeavesFrontIntact(t *testing.T) {
	p := &jPrecheck{hang: "(11 12)"}
	f := jPrechecked(t, p)
	f.config["merge.queue_parallel"], f.config["merge.queue_batch"] = 2, 1
	res := f.run()
	wantPRs(t, "merged", res.Merged, 11)
	wantLines(t, res, "reason=precheck-timeout")
	if !slices.Equal(p.runs, []string{"(11)", "(11 12)", "(11 12)"}) || f.count("ref-checks-required") != 1 || len(res.Ejected) != 0 {
		t.Fatalf("prechecks %v: %s", p.runs, res.Output())
	}
}

func TestQueueSpeculativeDurationStartsAtPush(t *testing.T) {
	f := newFixture(t)
	f.config["merge.queue_batch"], f.config["merge.queue_parallel"] = 1, 2
	f.pr(11, "a.txt", "x\n")
	f.pr(12, "b.txt", "y\n")
	f.config["merge.queue_precheck"] = "make check"
	f.opt.Precheck = func(context.Context, PrecheckRequest) (PrecheckResult, error) {
		f.now = f.now.Add(10 * time.Second)
		return PrecheckResult{}, nil
	}
	f.checks = func(string) (int, string) {
		f.now = f.now.Add(30 * time.Second)
		return 0, ""
	}
	f.before = func(LandRequest) { f.now = f.now.Add(time.Minute) }
	res := f.run()
	wantPRs(t, "merged", res.Merged, 11, 12)
	var durations []int64
	for _, e := range f.events {
		if e.Event == "queue_batch_pass" {
			durations = append(durations, e.DurationS)
		}
	}
	// The first push precedes the speculative precheck. The second push
	// precedes both CI reads, the first landing and the fresh front precheck.
	if !slices.Equal(durations, []int64{40, 130}) {
		t.Fatalf("CI durations since push: %v; events %+v", durations, f.events)
	}
}

func TestQueueFailedReloadRestoresPositions(t *testing.T) {
	f := newFixture(t)
	f.config["merge.queue_parallel"], f.config["merge.queue_batch"] = 2, 1
	first := f.pr(11, "a.txt", "x\n")
	second := f.pr(12, "b.txt", "y\n")
	failed := false
	f.answer = func(verb string, _ []string) (string, error, bool) {
		if verb == "list-prs" && first.closed {
			failed = true
			return "", verbError{1, "reload unavailable"}, true
		}
		return "", nil, false
	}
	f.before = func(LandRequest) {
		if !strings.Contains(second.body, "State: building, position 2") {
			t.Fatalf("not built: %s", second.body)
		}
	}
	res := f.run()
	wantPRs(t, "merged", res.Merged, 11)
	if !failed || res.Verdict != "merged" || !strings.Contains(first.body, "State: merged.") || !strings.Contains(second.body, "State: queued, position 1.") {
		t.Fatalf("reload: %s\n%s\n%s", res.Output(), first.body, second.body)
	}
}

func TestQueueUnionSyncFailureRestoresPositions(t *testing.T) {
	for _, failure := range []string{"merge-failed", "ready-pr-failed"} {
		t.Run(failure, func(t *testing.T) {
			f := newFixture(t)
			entry := func(s string) string { return "# Changelog\n\n## [Unreleased]\n- " + s + "\n- old entry\n" }
			first := f.pr(11, "CHANGELOG.md", entry("first"))
			second := f.pr(12, "CHANGELOG.md", entry("second"))
			third := f.pr(13, "a.txt", "x\n")
			original := f.head(second)
			if failure == "ready-pr-failed" {
				f.opt.QueueCI = func(context.Context, string) (string, bool, error) { return "candidate", false, nil }
				f.answer = func(verb string, args []string) (string, error, bool) {
					switch verb {
					case "pr-is-draft":
						if args[0] == "11" {
							return "ready", verbError{1, "ready"}, true
						}
						return "draft", nil, true
					case "ready-pr":
						return "", verbError{1, "refused"}, true
					}
					return "", nil, false
				}
			} else {
				f.outcome = func(req LandRequest) *LandResult {
					if req.PR == 12 {
						return &LandResult{Outcome: LandUnknown}
					}
					return nil
				}
			}
			res := f.run()
			wantPRs(t, "merged", res.Merged, 11)
			wantLines(t, res, "reason="+failure, "pr=12")
			if head := f.head(second); head == original || !strings.Contains(second.body, "head="+head) || !strings.Contains(second.body, "State: queued, position 1.") || !strings.Contains(third.body, "State: queued, position 2.") || !strings.Contains(first.body, "State: merged.") {
				t.Fatalf("positions after sync: %s\n%s\n%s\n%s", res.Output(), first.body, second.body, third.body)
			}
		})
	}
}

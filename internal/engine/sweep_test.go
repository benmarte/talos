package engine

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/review"
)

// Real checkout locks and ledger, with no provider for local branch pruning.
func sweepEngine(t *testing.T, policy string, client review.Client, env ...string) *Engine {
	t.Helper()
	e, _ := leaseEngine(t, policy, env...)
	local, err := lanes.Open(t.Context(), e.Dir, lanes.Options{Env: e.Env, BaseBranch: e.Base})
	if err != nil {
		t.Fatal(err)
	}
	e.Lanes = local
	nextGate(t, e, client)
	return e
}

func runSweep(t *testing.T, e *Engine) string {
	t.Helper()
	var out strings.Builder
	if rc := e.Sweep(t.Context(), []int{7}, &out, io.Discard); rc != 0 {
		t.Fatalf("sweep exited %d: %s", rc, out.String())
	}
	return out.String()
}

func TestSweepBusyOrUnreadableLandingDoesNothing(t *testing.T) {
	e := sweepEngine(t, `{"base_branch":"main"}`, nextClient(func(verb string, _ []string, _ []byte) ([]byte, error) {
		t.Fatalf("provider called during landing: %s", verb)
		return nil, nil
	}))
	lock, err := e.Landing.TryBase(t.Context())
	if err != nil || lock == nil {
		t.Fatalf("acquiring base: %v", err)
	}
	const skipped = "sweep=skipped\nwarn reason=landing-pending\n"
	if got := runSweep(t, e); got != skipped {
		t.Fatalf("busy base: %q", got)
	}
	lock.Release()
	path := filepath.Join(e.Dir, ".git/talos/landing-main")
	if err := os.Symlink("missing", path); err != nil {
		t.Fatal(err)
	}
	if got := runSweep(t, e); got != skipped {
		t.Fatalf("dangling journal: %q", got)
	}
	if target, err := os.Readlink(path); err != nil || target != "missing" {
		t.Fatalf("sweep altered pending journal: %q %v", target, err)
	}
}

func TestSweepScopeAndBacklog(t *testing.T) {
	const issues = `[
		{"number":12,"labels":["pipeline:blocked"]},
		{"number":2,"labels":[{"name":"pipeline:blocked"}]},
		{"number":5,"body":"Part of #10","labels":["pipeline:dev"]},
		{"number":10,"labels":["pipeline:epic-decomposed"]},
		{"number":6,"body":"Depends on: #5","author":"bot"},
		{"number":7,"body":"Depends on: #50","author":"bot"},
		{"number":8,"body":"Depends on: #50","author":"stranger"},
		{"number":9,"body":"Depends on: #50","author":"bot"},
		{"number":11,"body":"Depends on: #50","author":{"login":"helper"}}]`
	const pulls = `[
		{"number":7,"headRefName":"fix/issue-7-x","baseRefName":"main","isCrossRepository":false},
		{"number":8,"headRefName":"fix/issue-11","baseRefName":"main","isCrossRepository":true},
		{"number":9,"headRefName":"feat/issue-9-x","baseRefName":"main","labels":["pipeline:blocked"]},
		{"number":10,"headRefName":"fix/issue-11-other","baseRefName":"old","labels":["pipeline:blocked"]}]`
	replies := routeReplies{
		"current-user":   "bot",
		"list-assignees": `{"2":["BOT"],"5":["other"],"6":["bot"],"7":["bot"],"8":["bot"],"10":["bot"],"11":["bot","other"]}`,
		"list-issues":    issues,
		"list-prs":       pulls,
	}
	var actions []string
	e := sweepEngine(t, `{"base_branch":"main","roles":{"planner":true},"markers":{"trusted_authors":["helper"]}}`, nextClient(func(verb string, args []string, _ []byte) ([]byte, error) {
		if answer, ok := replies[verb]; ok {
			return []byte(answer), nil
		}
		actions = append(actions, verb+" "+strings.Join(args, " "))
		return nil, nil
	}))
	out := runSweep(t, e)
	want := []string{"find-pr 2 merged", "find-pr 10 merged", "label-issue 11 --add pipeline:ready"}
	if !slices.Equal(actions, want) || !strings.Contains(out, "blocked_issues=1\nblocked_prs=1\nunblocked=11\n") {
		t.Fatalf("scope, trust, PR or child evidence lost: %v\n%s", actions, out)
	}
}

func TestSweepUnknownReadsNeverGrantWrites(t *testing.T) {
	for _, tc := range []struct{ verb, reply, warning string }{
		{"current-user", "", "identity-unavailable"},
		{"list-assignees", "[]", "assignees-unlisted"},
		{"list-issues", `[{"number":7,"body":"Depends on: #5","author":"bot"},null]`, "issues-unlisted"},
		{"list-prs", "null", "prs-unlisted"},
		{"list-prs", `[{"number":42,"headRefName":"fix/issue-7-x"}]`, "prs-unlisted"},
	} {
		t.Run(tc.verb, func(t *testing.T) {
			replies := routeReplies{
				"current-user": "bot", "list-assignees": `{"7":["bot"]}`,
				"list-issues": `[{"number":7,"body":"Depends on: #5","author":"bot"}]`, "list-prs": `[]`,
			}
			replies[tc.verb] = tc.reply
			e := sweepEngine(t, `{"base_branch":"main"}`, nextClient(func(verb string, _ []string, _ []byte) ([]byte, error) {
				if data, ok := replies[verb]; ok {
					return []byte(data), nil
				}
				t.Fatalf("unexpected %s after unknown %s", verb, tc.verb)
				return nil, nil
			}))
			if out := runSweep(t, e); !strings.Contains(out, "warn reason="+tc.warning) || !strings.Contains(out, "worktree_sweep=") {
				t.Fatalf("lost warning or skipped independent cleanup: %s", out)
			}
		})
	}
}

func TestSweepBatchAndUnverifiedFind(t *testing.T) {
	const issues = `[
		{"number":2,"body":"Batched into: #1","labels":["epic:10"]},
		{"number":3,"body":"Batched into: #1"},
		{"number":4,"body":"Batched into: #12","labels":["epic:10"]},
		{"number":5,"body":"Batched into: #12","labels":["epic:10"]},
		{"number":12,"labels":["pipeline:merged"]},
		{"number":13,"body":"Depends on: #12","author":"bot"}]`
	plan := readSweepIssues([]byte(issues))
	plan.scope(",2,3,4,12,13,")
	if members := plan.members[12]; len(members) != 1 || members[0].Number != 4 {
		t.Fatalf("open lead included another operator's member: %v", members)
	}
	var lookups []string
	e, _ := leaseEngine(t, `{}`)
	nextGate(t, e, nextClient(func(verb string, args []string, _ []byte) ([]byte, error) {
		if verb != "find-pr" {
			t.Fatalf("unverified merge triggered %s", verb)
		}
		lookups = append(lookups, strings.Join(args, " "))
		if args[0] == "1" {
			return []byte(`{"number":8}`), &review.ExitError{Code: 2}
		}
		return []byte("{\"number\":7,\"state\":\"OPEN\"}\n{\"number\":8}\n"), nil
	}))
	var out strings.Builder
	s := hostedSweep{e: e, out: &out, diag: io.Discard}
	if !s.heal(t.Context(), plan) || !slices.Equal(lookups, []string{"1 merged", "12 merged"}) ||
		out.String() != "warn reason=find-pr-unverified issue=2\nwarn reason=find-pr-failed issue=12\n" {
		t.Fatalf("lookups %v, output %s", lookups, out.String())
	}
	_, _, ready := plan.rest(readSweepPulls([]byte(`[]`), "main"), review.Trust{Verify: true, Login: "bot"}, false)
	if len(ready) != 0 {
		t.Fatalf("unverified dependency advanced: %v", ready)
	}
}

func TestSweepEpicCommentsAreDataAndFailedCloseKeepsMarker(t *testing.T) {
	const item = "ship $(false) ${PRIVATE_SETTING}\nunblocked=999"
	const issues = `[
		{"number":1,"labels":["pipeline:epic-decomposed"]},
		{"number":2,"labels":["pipeline:epic-decomposed","pipeline:epic-children-done"]},
		{"number":3,"labels":["pipeline:epic-decomposed","pipeline:epic-children-done"]}]`
	var writes []string
	e := sweepEngine(t, `{"base_branch":"main","roles":{"planner":true},"issues":{"claim":false}}`, nextClient(func(verb string, args []string, body []byte) ([]byte, error) {
		switch verb {
		case "list-issues":
			return []byte(issues), nil
		case "list-prs":
			return []byte(`[]`), nil
		case "current-user":
			return []byte("bot"), nil
		case "find-pr":
			return nil, nil
		case "check-epic-acceptance":
			if args[0] != "3" {
				return []byte(item), &review.ExitError{Code: 1}
			}
			return nil, nil
		}
		writes = append(writes, verb+" "+strings.Join(args, " "))
		if verb == "close-issue" {
			return nil, &review.ExitError{Code: 1}
		}
		if verb == "comment-issue" && (!strings.Contains(string(body), item) || !strings.Contains(string(body), "orchestrator")) {
			t.Fatalf("unsafe or absent comment: %q", body)
		}
		return nil, nil
	}), "PRIVATE_SETTING=secret")
	out := runSweep(t, e)
	want := []string{"label-issue 1 --add pipeline:epic-children-done", "comment-issue 1 --body-file -", "close-issue 3 All sub-issues resolved."}
	if !slices.Equal(writes, want) || strings.Contains(out, "unblocked=") || !strings.Contains(out, "epic=1 action=pending\nepic=2 action=waiting\nwarn reason=epic-close-failed issue=3\n") {
		t.Fatalf("unexpected effects: %v\n%s", writes, out)
	}
}

func TestSweepRateLimitDoesNotReplayOrAdvance(t *testing.T) {
	var writes []string
	e := sweepEngine(t, `{"base_branch":"main","issues":{"claim":false}}`, nextClient(func(verb string, args []string, _ []byte) ([]byte, error) {
		switch verb {
		case "list-issues":
			return []byte(`[{"number":7,"body":"Depends on: #5","author":"bot"},{"number":8,"body":"Depends on: #5","author":"bot"}]`), nil
		case "list-prs":
			return []byte(`[]`), nil
		case "current-user":
			return []byte("bot"), nil
		}
		writes = append(writes, verb+" "+strings.Join(args, " "))
		return nil, &review.ExitError{Code: 7, Message: "rate-limited reset=1100"}
	}))
	out := runSweep(t, e)
	if !slices.Equal(writes, []string{"label-issue 7 --add pipeline:ready"}) || !strings.HasSuffix(out, "wait reason=rate-limited retry_after_s=40\n") {
		t.Fatalf("throttled write: %v\n%s", writes, out)
	}
}

func TestSweepObserversHonorsLiveUnknownAndConfiguredStop(t *testing.T) {
	own := strconv.Itoa(os.Getpid())
	e, _ := leaseEngine(t, `{"observers":[{"name":"alerts","stages":["qa"],"collect":"true","stop":"echo $TALOS_ISSUE_NUMBER >> stops"}]}`, "TALOS_LEASE_PID="+own)
	for i, pid := range []string{own, "unknown", "1"} {
		n := strconv.Itoa(i + 7)
		path := ".git/talos/observers/" + n + "/qa/alerts"
		record, err := json.Marshal(map[string]any{
			"issue": n, "role": "qa", "name": "alerts", "id": n + "-qa-alerts-1060", "worktree": e.Lanes.Dir(),
			"open": true, "stage_pid": pid, "stop_cmd": "echo untrusted >> stops", "state_dir": e.Dir,
		})
		if err != nil {
			t.Fatal(err)
		}
		engineFile(t, e.Dir, path+".json", string(record))
		engineFile(t, e.Dir, path+".state/observer.env", fmt.Sprintf("TRACE=%s\n", n))
	}
	engineFile(t, e.Dir, ".talos/observers.env", "TRACE=7\nTRACE=8\nTRACE=9\n")
	e.sweepObservers(t.Context())
	e.sweepObservers(t.Context())
	for path, want := range map[string]string{"stops": "7\n", ".talos/observers.env": "TRACE=8\nTRACE=9\n"} {
		if body, err := os.ReadFile(filepath.Join(e.Dir, path)); err != nil || string(body) != want {
			t.Fatalf("%s = %q %v", path, body, err)
		}
	}
}

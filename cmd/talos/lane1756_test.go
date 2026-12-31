package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// laneStage is driverStage with the developer's ways of leaving its checkout:
// on the PR branch (onbranch), with an untracked file (dirty), with a commit no
// remote has (unpushed), or with another checkout taking the branch (sibling).
const laneStage = `set -eu
echo "$TALOS_ROLE" >>"$KEEP/stages"
cat >"$KEEP/$TALOS_ROLE.prompt"
pwd >"$KEEP/$TALOS_ROLE.pwd"
case "$TALOS_ROLE" in
developer)
  git fetch -q origin feat/issue-7-part
  if [ -e "$KEEP/onbranch" ]; then git checkout -q -B feat/issue-7-part FETCH_HEAD; else git checkout -q --detach FETCH_HEAD; fi
  echo fix >>fix.txt
  git add fix.txt
  git commit -qm fix
  git push -q origin HEAD:refs/heads/feat/issue-7-part
  if [ -e "$KEEP/dirty" ]; then echo wip >wip.txt; fi
  if [ -e "$KEEP/unpushed" ]; then echo local >local.txt; git add local.txt; git commit -qm local; fi
  if [ -e "$KEEP/sibling" ]; then
    git checkout -q --detach
    git -C "$(cat "$KEEP/sibling")" checkout -q feat/issue-7-part
    echo mine >"$(cat "$KEEP/sibling")/mine.txt"
  fi
  if [ -e "$KEEP/blocked" ]; then echo 'BLOCKED: the fix needs an owner decision'; exit 0; fi
  echo 'PR_OPENED: https://github.com/offline/widget/pull/19'
  ;;
*)
  case "$TALOS_ROLE" in reviewer) word=APPROVED ;; qa) word=PASS ;; docs) word=RESTAMP_PASS ;; *) word=CLEAR ;; esac
  head=$(talos vcs pr-head 19)
  printf 'Coverage %s | behavior=fix.txt:1 right | callers=fix.txt:1 none | boundary=fix.txt:1 none | edges=fix.txt:1 none\n' "$head" |
    talos vcs post-approval 19 "$TALOS_ROLE" --body-file - >/dev/null
  if [ "$TALOS_ROLE" = docs ] && { [ -e "$KEEP/docsunpushed" ] || [ -e "$KEEP/docsorigin" ]; }; then
    echo "documented" >>DOCS.md
    git add DOCS.md
    git commit -qm "docs: describe the fix"
    git rev-parse HEAD >"$KEEP/docs.commit"
    if [ -e "$KEEP/docsorigin" ]; then
      git push -q origin HEAD:refs/heads/feat/issue-7-part
      origin=$(git remote get-url origin); echo "$origin" >"$KEEP/origin.path"; chmod 000 "$origin"
    fi
  fi
  touch "$KEEP/$TALOS_ROLE.done"
  echo "$word: all criteria hold"
  ;;
esac
`

func laneSide(t *testing.T) *oracleSide {
	t.Helper()
	s := driverSide(t, nil, nil, object{"agents": object{"runner": "custom", "runner_cmd": "stage"}},
		object{"roles": object{"pm": false, "qa": true, "docs": true, "security": true, "adversarial": true, "docs_mode": "always"}})
	s.program(t, "stage", "KEEP="+s.root+"\n"+laneStage)
	return s
}

func (s *oracleSide) flag(t *testing.T, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(s.root, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

var laneRun = []string{"run", "--issue", "7", "--lane", "auto"}

func (s *oracleSide) gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return s.git(t, append([]string{"-C", dir}, args...)...)
}

func (s *oracleSide) stagePwd(t *testing.T, role string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(s.root, role+".pwd"))
	if err != nil {
		t.Fatalf("%s did not run: %v", role, err)
	}
	return strings.TrimSpace(string(data))
}

// TestLaneAfterPushedFix1756: a developer repair pushed from the PR branch
// leaves the lane on that branch. Docs then runs from the same lane in a
// worktree of its own, a CI wait leaves the lane clean, and a restart merges
// once. Work that is not safe to move stays where it is, and so does a
// person's checkout that takes the branch meanwhile.
func TestLaneAfterPushedFix1756(t *testing.T) {
	t.Run("docs on the same lane, CI wait, restart", func(t *testing.T) {
		t.Parallel()
		s := laneSide(t)
		old := s.redHead()
		s.rerun(t)
		s.flag(t, "onbranch", "")
		pending := true
		s.host.before = func(r *http.Request, _ []byte) (int, any) {
			// CI at the fixed head turns pending once the reviews are in.
			if _, err := os.Stat(filepath.Join(s.root, "qa.done")); pending && err == nil && strings.HasSuffix(r.URL.Path, "/check-runs") && !strings.Contains(r.URL.Path, old) {
				return 200, object{"total_count": 1, "check_runs": []object{{"id": 1, "name": "unit", "status": "in_progress"}}}
			}
			return 0, nil
		}
		r := s.drive(t, laneRun...)
		if r.exit != "0" || !strings.HasPrefix(r.last(), "stop action=wait reason=ci") || r.count(put19) != 0 {
			t.Fatalf("not a CI wait: exit %s %q", r.exit, r.last())
		}
		lane := s.stagePwd(t, "developer")
		if docs := s.stagePwd(t, "docs"); docs == lane || !strings.Contains(r.stderr, "checkout state=released pr=19") {
			t.Fatalf("docs ran in %s, the lane is %s", docs, lane)
		}
		if _, err := os.Stat(lane); err == nil {
			if branch := s.gitIn(t, lane, "branch", "--show-current"); branch != "" {
				t.Errorf("the lane waits on %s", branch)
			}
		}
		pending = false
		for i, kv := range s.env { // an hour later: the recorded CI wait is over
			if strings.HasPrefix(kv, "TALOS_NOW=") {
				s.env[i] = "TALOS_NOW=" + strconv.Itoa(oracleEpoch+3600)
			}
		}
		again := s.expect(t, "0", "stop merged pr=19", laneRun...)
		if n := strings.Count(s.stages(), "developer"); n != 1 || r.count(put19)+again.count(put19) != 1 {
			t.Errorf("restart: %d developer rounds, stages %s", n, s.stages())
		}
		if strings.Contains(r.stdout+r.stderr+again.stdout+again.stderr, "worktree-unavailable") {
			t.Error("a stage found no worktree")
		}
	})
	for _, tc := range []struct{ name, flag, why string }{{"dirty", "dirty", "dirty"}, {"unpushed", "unpushed", "unpushed"}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := laneSide(t)
			s.redHead()
			s.rerun(t)
			s.flag(t, "onbranch", "")
			s.flag(t, tc.flag, "")
			r := s.drive(t, laneRun...)
			want := "stop reason=worktree-unavailable pr=19 why=" + tc.why + " path="
			if r.exit != "1" || !strings.HasPrefix(r.last(), want) || !strings.HasSuffix(r.last(), "recovery=save-or-push-the-work-then-talos-worktree-to-base-7") {
				t.Fatalf("exit %s %q, want %q...", r.exit, r.last(), want)
			}
			lane := s.stagePwd(t, "developer")
			if branch := s.gitIn(t, lane, "branch", "--show-current"); branch != "feat/issue-7-part" {
				t.Errorf("the lane was moved to %q", branch)
			}
			switch tc.flag {
			case "dirty":
				if data, err := os.ReadFile(filepath.Join(lane, "wip.txt")); err != nil || string(data) != "wip\n" {
					t.Errorf("the dirty work is gone: %v", err)
				}
			case "unpushed":
				if subject := s.gitIn(t, lane, "log", "-1", "--format=%s"); subject != "local" {
					t.Errorf("the unpushed commit is gone: %s", subject)
				}
			}
			if r.count("PUT ") != 0 || strings.Contains(s.stages(), "docs") {
				t.Error("went on past held work")
			}
		})
	}
	// The field report: a developer that stops blocked after pushing from the
	// PR branch ends the run there. Clean and on origin, the lane is given back;
	// dirty or unpushed, it is kept as it is and the warning says what to do.
	for _, tc := range []struct{ name, flag, why string }{{"blocked, clean", "", ""}, {"blocked, dirty", "dirty", "dirty"}, {"blocked, unpushed", "unpushed", "unpushed"}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := laneSide(t)
			s.redHead()
			s.rerun(t)
			s.flag(t, "onbranch", "")
			s.flag(t, "blocked", "")
			if tc.flag != "" {
				s.flag(t, tc.flag, "")
			}
			r := s.drive(t, laneRun...)
			if r.exit != "0" || r.last() != "stop reason=stage-blocked role=developer" || r.count("PUT ") != 0 {
				t.Fatalf("exit %s %q", r.exit, r.last())
			}
			lane := s.stagePwd(t, "developer")
			if tc.why == "" {
				// Released, a clean lane may also be put away after the run.
				if !strings.Contains(r.stderr, "checkout state=released pr=19") {
					t.Fatalf("not released: %s", r.stderr)
				}
				if _, err := os.Stat(lane); err == nil {
					if branch := s.gitIn(t, lane, "branch", "--show-current"); branch != "" {
						t.Errorf("the clean lane stays on %q", branch)
					}
				}
				if s.git(t, "rev-parse", "--verify", "-q", "refs/remotes/origin/feat/issue-7-part") == "" {
					t.Error("the pushed fix is not on origin")
				}
				return
			}
			branch := s.gitIn(t, lane, "branch", "--show-current")
			want := "warn reason=checkout-kept pr=19 why=" + tc.why + " path="
			if branch != "feat/issue-7-part" || !strings.Contains(r.stderr, want) || !strings.Contains(r.stderr, "recovery=save-or-push-the-work-then-talos-worktree-to-base-7") {
				t.Fatalf("lane on %q, stderr %s", branch, r.stderr)
			}
			if tc.flag == "dirty" {
				if data, err := os.ReadFile(filepath.Join(lane, "wip.txt")); err != nil || string(data) != "wip\n" {
					t.Errorf("the dirty work is gone: %v", err)
				}
			} else if subject := s.gitIn(t, lane, "log", "-1", "--format=%s"); subject != "local" {
				t.Errorf("the unpushed commit is gone: %s", subject)
			}
		})
	}
	t.Run("a person's checkout keeps the branch", func(t *testing.T) {
		t.Parallel()
		s := laneSide(t)
		s.redHead()
		s.rerun(t)
		s.flag(t, "sibling", s.dir)
		r := s.drive(t, laneRun...)
		if r.exit != "1" || r.last() != "stop reason=worktree-unavailable role=docs" || strings.Contains(s.stages(), "docs") {
			t.Fatalf("exit %s %q", r.exit, r.last())
		}
		if branch := s.git(t, "branch", "--show-current"); branch != "feat/issue-7-part" {
			t.Errorf("the person's checkout was moved to %q", branch)
		}
		if data, err := os.ReadFile(filepath.Join(s.dir, "mine.txt")); err != nil || string(data) != "mine\n" {
			t.Errorf("the person's work is gone: %v", err)
		}
	})
}

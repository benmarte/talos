#!/usr/bin/env bash
# test-criteria-collision-scope.sh -- #1303: an `AC<n>` id is resolved among the
# test cases the branch *adds or changes*, not anywhere in the `Tests:` files, so
# a criterion becomes a case inside the feature's existing test instead of a new
# top-level test (or file) per ticket. Each assertion label starts with its AC id.
#   AC1  red-check: a merge-base label the branch leaves untouched is no collision;
#        an id added or changed in two `Tests:` files still is
#   AC2  spec-check: no id-collision refusal for a `Tests:` file that already labels it
#   AC3  placement: diff-scoped; a subtest label on an added line is in scope
#   AC4  per-case selection: the verify runner is invoked once per selectable file
#        with `-run '^Func$/^(AC1|AC2)([^0-9]|$)'` (Go), `-t '\bAC1\b|...'` (vitest),
#        `-g ...` (Playwright); a subtest criterion is red at base, green at head
#   AC5  the #773 droppable shape gives `red-check: ok` with no drop-file/to-prose/
#        REVISE, and revise-spec still flips a kind-mismatch
# No GitHub write, no LLM call, no network.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

REPO="$SANDBOX/repo"
RAN="$SANDBOX/ran.log"
ARGV="$SANDBOX/argv.log"
export QA_SPEC_FILE="$SANDBOX/qa-spec.md"
export ARGV_LOG="$ARGV"
CRIT="$TALOS_ROOT/scripts/pipeline-criteria.sh"

# ── fixtures ───────────────────────────────────────────────────────────────────
# tf PATH ID:state... -- a shell test file printing one label per id (ok|fail),
# appending its own path to $RAN when it runs.
tf() {
  local p="$1" a id st
  shift
  {
    printf '#!/usr/bin/env bash\n'
    printf 'echo "%s" >> "%s"\n' "$p" "$RAN"
    for a in "$@"; do
      id="${a%%:*}"; st="${a#*:}"
      if [ "$st" = ok ]; then printf 'printf "  ok  %s label\\n"\n' "$id"
      elif [ "$st" = fail ]; then printf 'printf "FAIL  %s label\\n"\n' "$id"; fi
    done
  } > "$p"
}
repo_init() {  # shared git scaffold; the caller adds the runner and commits base
  rm -rf "${REPO:?}" "$RAN" "$ARGV"; mkdir -p "$REPO/scripts" "$REPO/tests"
  cd "$REPO" || exit 1
  git init -q -b main
  git remote add origin git@github.com:acme/widget.git
  git config user.email t@t.invalid
  git config user.name t
  cp "$TALOS_ROOT"/scripts/* scripts/
  cat > scripts/pipeline-vcs.sh <<'TALOS_VcsStub_v6Gp2'
#!/usr/bin/env bash
case "$1" in
  view-issue)
    python3 -I -c 'import json, sys
print(json.dumps({"title": "t", "body": "issue body", "labels": [],
                  "comments": [{"body": open(sys.argv[1]).read()}]}))' "$QA_SPEC_FILE" ;;
  pr-mergeable) echo MERGEABLE ;;
  checkout-pr) : ;;
  *) echo "stub pipeline-vcs: unexpected verb: $*" >&2; exit 99 ;;
esac
TALOS_VcsStub_v6Gp2
  printf 'base\n' > README.md
}
new_repo() {  # $1 = optional function that adds files before the base commit
  repo_init
  cat > tests/run-tests.sh <<'TALOS_RtRunner7cQm'
#!/usr/bin/env bash
while [ $# -gt 0 ]; do
  case "$1" in --for) bash "$2"; shift 2 ;; *) shift ;; esac
done
TALOS_RtRunner7cQm
  [ -z "${1:-}" ] || "$1"
  git add -A
  git commit -q -m base
  git update-ref refs/remotes/origin/main HEAD
  git checkout -q -b feat/issue-7-greet
}
# new_verify_repo: no tests/run-tests.sh -- the runner is verify.commands, the
# stub runner below, which journals its argv and honours a per-case selector.
new_verify_repo() {
  repo_init
  printf '%s\n' '{"vcs":{"provider":"github"},"verify":{"commands":["bash teststub.sh"]}}' > talos.pipeline.json
  cat > teststub.sh <<'TALOS_StubRunner4xKe'
#!/usr/bin/env bash
# A fake test runner behind verify.commands (#1303). Journals its argv, then
# prints one label per AC id a selector (-run/-t/-g) selects in each test file on
# its command line -- every id in the file when no selector was given. Green when
# feature.txt exists, red when it does not.
{
  printf 'run'
  for a in "$@"; do printf ' [%s]' "$a"; done
  printf '\n'
} >> "$ARGV_LOG"
sel="" prev="" files=""
for a in "$@"; do
  case "$prev" in
    -run|-t|-g) sel="$sel $(printf '%s' "$a" | grep -oE 'AC[0-9]+' | tr '\n' ' ')" ;;
  esac
  case "$a" in -*) : ;; *) files="$files $a" ;; esac
  prev="$a"
done
shown=""
for f in $files; do
  [ -f "$f" ] || continue
  for id in $(grep -oE "[\"']AC[0-9]+" "$f" | tr -d "\"'" | sort -u); do
    if [ -n "$sel" ]; then
      case " $sel " in *" $id "*) : ;; *) continue ;; esac
    fi
    shown="$shown $id"
    if [ -f feature.txt ]; then printf '  ok  %s label\n' "$id"
    else printf 'FAIL  %s label\n' "$id"; fi
  done
done
{
  printf 'ran'
  for id in $shown; do printf ' [%s]' "$id"; done
  printf '\n'
} >> "$ARGV_LOG"
TALOS_StubRunner4xKe
  [ -z "${1:-}" ] || "$1"
  git add -A
  git commit -q -m base
  git update-ref refs/remotes/origin/main HEAD
  git checkout -q -b feat/issue-7-greet
}
red_commit() { git add -A; git commit -q -m "test(#7): red first"; }
feature_commit() { printf 'done\n' > feature.txt; git add -A; git commit -q -m "feat(#7): greet"; }
spec() {  # $@ = the checklist lines and any Tests: line
  printf '**PM spec:** greeting\n\n**Acceptance criteria**\n' > "$QA_SPEC_FILE"
  printf '%s\n' "$@" >> "$QA_SPEC_FILE"
}
rc_run() { OUT="$(bash scripts/pipeline-criteria.sh red-check "$@" 2>/dev/null)"; RC=$?; }
qa_run() { OUT="$(bash scripts/pipeline-criteria.sh qa-run 7 9 2>&1)"; RC=$?; }
pl_run() { OUT="$(bash scripts/pipeline-criteria.sh placement 7 2>/dev/null)"; RC=$?; }
argv() { ARGVS="$(cat "$ARGV" 2>/dev/null)"; }
T1='- [ ] AC1 greet prints hello (test)'
T2='- [ ] AC2 greet takes a name (test)'
T3='- [ ] AC3 farewell prints goodbye (test)'
T4='- [ ] AC4 greet says hello again (test)'
T5='- [ ] AC5 greet takes a name again (test)'
T6='- [ ] AC6 farewell says goodbye again (test)'
TL='**Tests:** `tests/test-greet.sh`'

# ── AC1 red-check scopes a collision to the cases the branch adds or changes ────
# The feature's existing test already labels AC1 on the base branch; the branch
# adds its own AC1 case to the same file and leaves that first label line
# byte-identical. The merge-base label is out of scope, so nothing collides.
existing_ac1() { tf tests/test-greet.sh AC1:ok; }
new_repo existing_ac1
tf tests/test-greet.sh AC1:ok AC1:fail
red_commit; feature_commit
spec "$T1" '' "$TL"
rc_run 7
assert_eq "red-check: ok" "$OUT" "AC1 a merge-base label the branch leaves untouched is no collision"
assert_eq "0" "$RC" "AC1 an untouched merge-base label exits 0"
assert_not_contains "$OUT" "id-collision" "AC1 no id-collision line is printed"

# Positive control: the same id added in two Tests: files still collides.
new_repo
tf tests/test-a.sh AC1:fail; tf tests/test-b.sh AC1:fail
red_commit; feature_commit
spec "$T1" '' '**Tests:** `tests/test-a.sh` `tests/test-b.sh`'
rc_run 7
assert_eq "id-collision AC1 file=tests/test-a.sh
id-collision AC1 file=tests/test-b.sh
red-check: COLLISION 2" "$OUT" "AC1 an id added in two Tests: files still collides, one line per file"
assert_eq "4" "$RC" "AC1 a collision between two added cases exits 4"

# Positive control: a label the branch *changes* in two files still collides.
both_label_ac1() { tf tests/test-a.sh AC1:ok; tf tests/test-b.sh AC1:ok; }
new_repo both_label_ac1
tf tests/test-a.sh AC1:fail; tf tests/test-b.sh AC1:fail
red_commit; feature_commit
spec "$T1" '' '**Tests:** `tests/test-a.sh` `tests/test-b.sh`'
rc_run 7
assert_contains "$OUT" "red-check: COLLISION 2" "AC1 an id whose label the branch changes in two files still collides"
assert_eq "4" "$RC" "AC1 a changed label in two files exits 4"

# The user's own diff settings must not empty the scope: the same fixture again.
git config color.diff always; git config diff.external true
rc_run 7
assert_contains "$OUT" "red-check: COLLISION 2" "AC1 color.diff and diff.external do not hide the changed labels"

# ── AC2 spec-check no longer refuses an id a Tests: file already labels ─────────
FIX="$SANDBOX/checkout"; mkdir -p "$FIX/tests" || exit 1
cat > "$FIX/tests/test-old.sh" <<'TALOS_OldLabel_z9Wd3'
assert_eq "a" "a" "AC2 an earlier issue's criterion"
TALOS_OldLabel_z9Wd3
spec "$T1" "$T2" '' '**Tests:** `tests/test-old.sh`'
OUT="$(cd "$FIX" && bash "$CRIT" spec-check "$QA_SPEC_FILE" 2>/dev/null)"; RC=$?
assert_eq "0:spec-check: ok" "$RC:$OUT" "AC2 spec-check accepts a Tests: file that already labels the id"
assert_not_contains "$OUT" "id-collision" "AC2 spec-check prints no id-collision refusal"

# ── AC3 placement is diff-scoped, and a subtest label counts ───────────────────
# The file still labels AC1 at head, but that line predates the branch: the id is
# in no case the branch adds, so placement finds no scope for it.
predating_ac1() { tf tests/test-greet.sh AC1:ok; }
new_repo predating_ac1
tf tests/test-greet.sh AC1:ok AC2:fail
red_commit; feature_commit
spec "$T1" "$T2" '' "$TL"
pl_run
assert_eq "AC1 not-in-tests-files
placement: GAP 1" "$OUT" "AC3 a label that predates the branch is not in scope for placement"
assert_eq "1" "$RC" "AC3 a predating-only label is a placement gap"

# The ids are the first word of subtest labels on lines the branch adds: Go t.Run,
# a Go table row, and a vitest/Playwright it().
new_repo
cat > tests/greet_test.go <<'TALOS_GoRun_k2Fp8'
package greet

import "testing"

func TestGreeting(t *testing.T) {
	t.Run("AC1 greet prints hello", func(t *testing.T) {})
}
TALOS_GoRun_k2Fp8
cat > tests/cases_test.go <<'TALOS_GoTable_m7Vx1'
package greet

var cases = []struct{ name string }{
	{name: "AC2 greet takes a name"},
}
TALOS_GoTable_m7Vx1
cat > tests/greet.test.js <<'TALOS_ItLabel_q4Hn6'
it("AC3 farewell prints goodbye", () => {})
TALOS_ItLabel_q4Hn6
red_commit; feature_commit
spec "$T1" "$T2" "$T3" '' '**Tests:** `tests/greet_test.go` `tests/cases_test.go` `tests/greet.test.js`'
pl_run
assert_eq "placement: ok" "$OUT" "AC3 a subtest label on a line the branch adds is in scope"
assert_eq "0" "$RC" "AC3 the subtest-label placement exits 0"

# The same three files, but their subtest labels predate the branch and the
# branch adds its own cases under new ids. A whole-file grep (the old placement)
# finds every id and says ok; the diff-scoped rule finds only the added ones, so
# this is the assertion that proves placement's scope for the subtest shape.
predating_subtests() {
  cat > tests/greet_test.go <<'TALOS_GoPredA_r4Wq7'
package greet

import "testing"

func TestLegacy(t *testing.T) {
	t.Run("AC1 an earlier issue's case", func(t *testing.T) {})
}
TALOS_GoPredA_r4Wq7
  cat > tests/cases_test.go <<'TALOS_GoPredB_t8Zc1'
package greet

var cases = []struct{ name string }{
	{name: "AC2 an earlier issue's row"},
}
TALOS_GoPredB_t8Zc1
  cat > tests/greet.test.js <<'TALOS_GoPredC_u5Yd9'
it("AC3 an earlier issue's case", () => {})
TALOS_GoPredC_u5Yd9
}
new_repo predating_subtests
cat >> tests/greet_test.go <<'TALOS_GoPredD_v2Xe4'

func TestGreeting(t *testing.T) {
	t.Run("AC4 greet says hello again", func(t *testing.T) {})
}
TALOS_GoPredD_v2Xe4
cat >> tests/cases_test.go <<'TALOS_GoPredE_w7Kf2'

var more = []struct{ name string }{
	{name: "AC5 greet takes a name again"},
}
TALOS_GoPredE_w7Kf2
cat >> tests/greet.test.js <<'TALOS_GoPredF_x3Jg6'

it("AC6 farewell says goodbye again", () => {})
TALOS_GoPredF_x3Jg6
red_commit; feature_commit
spec "$T1" "$T2" "$T3" "$T4" "$T5" "$T6" '' '**Tests:** `tests/greet_test.go` `tests/cases_test.go` `tests/greet.test.js`'
pl_run
assert_eq "AC1 not-in-tests-files
AC2 not-in-tests-files
AC3 not-in-tests-files
placement: GAP 3" "$OUT" "AC3 a predating subtest label is out of scope; the added ones are in scope"
assert_eq "1" "$RC" "AC3 the predating-subtest placement exits 1"

# ── AC4 per-case selection on the verify runner ────────────────────────────────
# Go: the branch adds its cases to the feature's existing test file, which holds
# another issue's TestLegacy (AC9) that the branch never touches.
go_base() {
  cat > tests/greet_test.go <<'TALOS_GoBase_b3Jy5'
package greet

import "testing"

func TestLegacy(t *testing.T) {
	t.Run("AC9 an earlier case", func(t *testing.T) {})
}
TALOS_GoBase_b3Jy5
}
go_add() {
  cat >> tests/greet_test.go <<'TALOS_GoAdd_n8Rc2'

func TestGreeting(t *testing.T) {
	t.Run("AC1 greet prints hello", func(t *testing.T) {
		t.Fatal("not implemented")
	})
	t.Run("AC2 greet takes a name", func(t *testing.T) {
		t.Fatal("not implemented")
	})
}

func TestFarewell(t *testing.T) {
	t.Run("AC3 farewell prints goodbye", func(t *testing.T) {
		t.Fatal("not implemented")
	})
}
TALOS_GoAdd_n8Rc2
}
new_verify_repo go_base
go_add; red_commit; feature_commit
spec "$T1" "$T2" "$T3" '' '**Tests:** `tests/greet_test.go`'
rc_run 7
assert_eq "red-check: ok" "$OUT" "AC4 a Go Tests file whose cases the branch adds is red-check: ok"
assert_eq "0" "$RC" "AC4 the Go red-check exits 0"
argv
assert_contains "$ARGVS" "run [tests/greet_test.go] [-run] [^TestGreeting$/^(AC1|AC2)([^0-9]|$)]" "AC4 a Go Tests file runs with -run, the enclosing func and the id alternation"
assert_contains "$ARGVS" "run [tests/greet_test.go] [-run] [^TestFarewell$/^AC3([^0-9]|$)]" "AC4 the runner runs once per enclosing func"
assert_not_contains "$ARGVS" "[AC9]" "AC4 a case the branch did not add is never selected"

qa_run
assert_contains "$OUT" "qa-run: verdict PASS" "AC4 qa-run is PASS: a subtest criterion is red at the red commit and green at head"
assert_eq "0" "$RC" "AC4 the per-case qa-run exits 0"
argv
assert_contains "$ARGVS" "ran [AC1] [AC2]" "AC4 the head run selects the cases of one func together"
assert_contains "$ARGVS" "ran [AC3]" "AC4 the head run selects the other func's case"
assert_not_contains "$ARGVS" "[AC9]" "AC4 the head run never selects a case the branch did not add"

# The same id in two funcs: the file already labels AC1 in TestLegacy at the
# merge-base (the shape #1303 makes normal), and the branch adds its own AC1
# case in TestGreeting. The selector must name the func of the label line the
# branch added -- the file's first label of the id belongs to the older case,
# and selecting it would satisfy the red gate without the branch's case ever
# running.
go_dup_base() {
  cat > tests/greet_test.go <<'TALOS_GoDupA_y9Lh3'
package greet

import "testing"

func TestLegacy(t *testing.T) {
	t.Run("AC1 an earlier issue's case", func(t *testing.T) {})
}
TALOS_GoDupA_y9Lh3
}
go_dup_add() {
  cat >> tests/greet_test.go <<'TALOS_GoDupB_z6Mi8'

func TestGreeting(t *testing.T) {
	t.Run("AC1 greet prints hello", func(t *testing.T) {
		t.Fatal("not implemented")
	})
}
TALOS_GoDupB_z6Mi8
}
new_verify_repo go_dup_base
go_dup_add; red_commit; feature_commit
spec "$T1" '' '**Tests:** `tests/greet_test.go`'
rc_run 7
assert_eq "red-check: ok" "$OUT" "AC4 a repeated id in a new func still red-checks ok"
assert_eq "0" "$RC" "AC4 the repeated-id red-check exits 0"
argv
assert_contains "$ARGVS" "run [tests/greet_test.go] [-run] [^TestGreeting$/^AC1([^0-9]|$)]" "AC4 the selector names the func of the added label, not the file's first label of the id"
assert_not_contains "$ARGVS" "TestLegacy" "AC4 the func holding only the predating label is never selected"
qa_run
assert_contains "$OUT" "qa-run: verdict PASS" "AC4 qa-run is PASS: the repeated-id case is red at the red commit and green at head"
assert_eq "0" "$RC" "AC4 the repeated-id qa-run exits 0"

# The user's diff.interHunkContext must not merge the -U0 hunks: the context
# lines between them would shift the added line numbers onto TestLegacy's label.
new_verify_repo go_dup_base
awk '/^func TestLegacy/{print "// greeting tests"} {print}' tests/greet_test.go > tests/greet_test.go.new
mv tests/greet_test.go.new tests/greet_test.go
go_dup_add; red_commit; feature_commit
git config diff.interHunkContext 20
rc_run 7
argv
assert_contains "$ARGVS" "run [tests/greet_test.go] [-run] [^TestGreeting$/^AC1([^0-9]|$)]" "AC4 diff.interHunkContext does not shift the selector off the added case"
assert_not_contains "$ARGVS" "TestLegacy" "AC4 diff.interHunkContext never selects the predating case"

# A *.test.sh file is a shell script, not a JS spec: it runs whole, with no -t
# selector (a shell runner would read -t as an argument).
sh_spec_base() {
  cat > tests/greet.test.sh <<'TALOS_ShSpecA_a4Nj7'
#!/usr/bin/env bash
echo "AC9 an earlier case"
TALOS_ShSpecA_a4Nj7
}
new_verify_repo sh_spec_base
cat >> tests/greet.test.sh <<'TALOS_ShSpecB_b7Pk5'
echo "AC1 greet prints hello"
TALOS_ShSpecB_b7Pk5
red_commit; feature_commit
spec "$T1" '' '**Tests:** `tests/greet.test.sh`'
rc_run 7
assert_eq "red-check: ok" "$OUT" "AC4 a *.test.sh file is red-check: ok"
argv
assert_contains "$ARGVS" "run [tests/greet.test.sh]" "AC4 the *.test.sh file runs"
assert_not_contains "$ARGVS" "[-t]" "AC4 a *.test.sh file gets no -t selector"

# vitest: a *.test.* file gets -t with the id word boundaries.
js_base() {
  cat > tests/greet.test.js <<'TALOS_JsBase_d6Tq9'
describe("legacy", () => {
  it("AC9 an earlier case", () => {})
})
TALOS_JsBase_d6Tq9
}
js_add() {
  cat >> tests/greet.test.js <<'TALOS_JsAdd_h5Lw3'

describe("greeting", () => {
  it("AC1 greet prints hello", () => {})
  it("AC2 greet takes a name", () => {})
})
TALOS_JsAdd_h5Lw3
}
new_verify_repo js_base
js_add; red_commit; feature_commit
spec "$T1" "$T2" '' '**Tests:** `tests/greet.test.js`'
rc_run 7
assert_eq "red-check: ok" "$OUT" "AC4 a vitest spec file is red-check: ok"
argv
assert_contains "$ARGVS" "run [tests/greet.test.js] [-t] [\bAC1\b|\bAC2\b]" "AC4 a vitest spec file runs with -t and the id word boundaries"
assert_not_contains "$ARGVS" "[AC9]" "AC4 the vitest run never selects a case the branch did not add"

# Playwright: a *.spec.* file in a repo with a playwright.config.* gets -g.
pw_base() {
  printf 'export default {};\n' > playwright.config.ts
  cat > tests/greet.spec.js <<'TALOS_PwBase_r2Xm7'
test("AC9 an earlier case", async () => {})
TALOS_PwBase_r2Xm7
}
pw_add() {
  cat >> tests/greet.spec.js <<'TALOS_PwAdd_t9Cb4'

test("AC1 greet prints hello", async () => {})
test("AC2 greet takes a name", async () => {})
TALOS_PwAdd_t9Cb4
}
new_verify_repo pw_base
pw_add; red_commit; feature_commit
spec "$T1" "$T2" '' '**Tests:** `tests/greet.spec.js`'
rc_run 7
assert_eq "red-check: ok" "$OUT" "AC4 a Playwright spec file is red-check: ok"
argv
assert_contains "$ARGVS" "run [tests/greet.spec.js] [-g] [\bAC1\b|\bAC2\b]" "AC4 a Playwright spec file runs with -g instead of -t"

# The talos runner path runs as today: no selector is passed to run-tests.sh.
new_repo
tf tests/test-greet.sh AC1:fail
red_commit; feature_commit
spec "$T1" '' "$TL"
rc_run 7
assert_eq "red-check: ok" "$OUT" "AC4 the talos runner path is unchanged"
assert_eq "tests/test-greet.sh" "$(cat "$RAN" 2>/dev/null)" "AC4 the talos runner still runs the Tests: file, with no selector"

# ── AC5 the #773 droppable shape is plain ok ───────────────────────────────────
OLD='tests/test-old.sh'
NEW='tests/test-new.sh'
base_old() { tf "$OLD" AC1:ok AC3:ok; }
new_repo base_old
tf "$NEW" AC1:fail AC2:fail
red_commit; feature_commit
spec "$T1" "$T2" '' "**Tests:** \`$OLD\` \`$NEW\`"
rc_run 7
assert_eq "red-check: ok" "$OUT" "AC5 a pre-existing label plus a new file labelling the id is red-check: ok"
assert_eq "0" "$RC" "AC5 the droppable shape exits 0"
assert_not_contains "$OUT" "drop-file" "AC5 no drop-file line is printed"
assert_not_contains "$OUT" "to-prose" "AC5 no to-prose line is printed"
assert_not_contains "$OUT" "REVISE" "AC5 no REVISE verdict is printed"

# revise-spec still flips a kind-mismatch finding.
new_repo
tf tests/test-greet.sh AC1:ok; red_commit; feature_commit
spec "$T1" '' "$TL"
OUT="$(printf 'kind-mismatch AC1 want=same\n' | bash scripts/pipeline-criteria.sh revise-spec 7 2>&1)"; RC=$?
assert_contains "$OUT" "- [ ] AC1 greet prints hello (same: green at the red commit, found by red-check)" "AC5 revise-spec still flips a kind-mismatch finding"
assert_eq "0" "$RC" "AC5 a kind-mismatch revise-spec exits 0"

# A drop-file line is no longer a finding, so there is nothing to apply -- even
# when the named file is on the Tests: line, where #773 rewrote the spec.
spec "$T1" "$T3" '' "**Tests:** \`$OLD\` \`$NEW\`"
OUT="$(printf 'drop-file %s reason=id-collision-with-%s\n' "$OLD" "$NEW" | bash scripts/pipeline-criteria.sh revise-spec 7 2>&1)"; RC=$?
assert_eq "1" "$RC" "AC5 a drop-file line leaves revise-spec with nothing to apply"
assert_contains "$OUT" "revise-spec: no finding to apply" "AC5 revise-spec says there is no finding to apply"

finish

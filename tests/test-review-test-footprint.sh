#!/usr/bin/env bash
# test-review-test-footprint.sh -- `pipeline-criteria.sh test-footprint` (#1305).
# The reviewer's test-footprint helper: added test/production line counts, the
# new test files and the added top-level test functions of a PR diff, read
# through a stubbed `pipeline-vcs.sh diff-pr` (never a checkout).
# Each assertion label starts with its AC id:
#   AC2  the two added-line counts, usage validation and the diff-pr failure path
#   AC3  one new-test-file line per new test file, none for the rest
#   AC4  one new-test-func line per added top-level test function
#   AC5  an unknown subcommand still prints usage on stderr and exits 2 (same)
#   AC13 (same, #1311) the whole four-field output is unchanged when the
#        classifier moves out of this script into pipeline_footprint.py
#   AC61/62/63/64/65 (#1405) the default test limit: free_test_lines, the
#        defaults on, ratio 0 off, no-production-line not judged, --branch, and
#        the driver gate on by default
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

REPO="$SANDBOX/repo"
DIFF="$SANDBOX/diff.txt"
export FOOTPRINT_DIFF="$DIFF"

# ── fixture: the unified diff of a PR ──────────────────────────────────────────
# tests/test_greet.py       new test file, 6 added lines: two column-0 defs
#                           (test_one, test_two) and one indented nested def
# tests/issue-99-greet.sh   new test file by its tests/ component, 2 added lines
# src/app.py                new NON-test file, 2 added lines, one column-0
#                           non-test def (helper)
# tests/test_existing.py    modified (not new) test file, 1 added column-0 def
# Hand counts: test-lines 9 (6+2+1), prod-lines 2.
cat > "$DIFF" <<'TALOS_Fd7Kq2Wn9Xm4'
diff --git a/tests/test_greet.py b/tests/test_greet.py
new file mode 100644
index 0000000..1111111
--- /dev/null
+++ b/tests/test_greet.py
@@ -0,0 +1,6 @@
+def test_one():
+    return "hi"
+def test_two():
+    pass
+    def test_inner():
+        pass
diff --git a/tests/issue-99-greet.sh b/tests/issue-99-greet.sh
new file mode 100644
index 0000000..2222222
--- /dev/null
+++ b/tests/issue-99-greet.sh
@@ -0,0 +1,2 @@
+#!/usr/bin/env bash
+echo hi
diff --git a/src/app.py b/src/app.py
new file mode 100644
index 0000000..3333333
--- /dev/null
+++ b/src/app.py
@@ -0,0 +1,2 @@
+def helper():
+    return 1
diff --git a/tests/test_existing.py b/tests/test_existing.py
index 4444444..5555555 100644
--- a/tests/test_existing.py
+++ b/tests/test_existing.py
@@ -1,2 +1,3 @@
 import os
+def test_added():
 import sys
TALOS_Fd7Kq2Wn9Xm4

# ── sandbox repo: the real scripts, pipeline-vcs.sh replaced by a diff stub ───
mkdir -p "$REPO/scripts" || exit 1
cd "$REPO" || exit 1
git init -q -b main
git config user.email t@t.invalid
git config user.name t
cp "$TALOS_ROOT"/scripts/* scripts/
cat > scripts/pipeline-vcs.sh <<'TALOS_Nb5yR1dXf7Lp'
#!/usr/bin/env bash
case "$1" in
  diff-pr)
    if [ "${FOOTPRINT_DIFF_FAIL:-}" = 1 ]; then
      echo "stub pipeline-vcs: diff-pr: no such PR: $2" >&2
      exit 1
    fi
    cat "$FOOTPRINT_DIFF"
    ;;
  *) echo "stub pipeline-vcs: unexpected verb: $*" >&2; exit 99 ;;
esac
TALOS_Nb5yR1dXf7Lp
chmod +x scripts/pipeline-vcs.sh

run_fp() {  # args... -> OUT, ERR, RC
  OUT="$(bash scripts/pipeline-criteria.sh "$@" 2>"$SANDBOX/err.txt")"; RC=$?
  ERR="$(cat "$SANDBOX/err.txt")"
}
count_of() { grep "^$1 " <<<"$OUT" | head -1; }   # the field's printed line
field_lines() { grep "^$1" <<<"$OUT"; }           # every line of the field

# ── AC2 the two added-line counts on the fixture diff ──────────────────────────
run_fp test-footprint 42
assert_eq "0" "$RC" "AC2 test-footprint exits 0 on a readable diff"
assert_eq "test-lines 9" "$(count_of test-lines)" "AC2 test-lines counts the added lines of test files"
assert_eq "prod-lines 2" "$(count_of prod-lines)" "AC2 prod-lines counts the added lines of non-test files"

# AC2 usage validation: a non-numeric PR is a usage error (exit 2).
run_fp test-footprint abc
assert_eq "2" "$RC" "AC2 a non-numeric PR exits 2"
assert_contains "$ERR" "Usage:" "AC2 a non-numeric PR prints usage on stderr"

# AC2 the diff-pr failure path: exit 1 with a message on stderr, no stdout.
export FOOTPRINT_DIFF_FAIL=1
run_fp test-footprint 42
unset FOOTPRINT_DIFF_FAIL
assert_eq "1" "$RC" "AC2 a failing diff-pr exits 1"
assert_contains "$ERR" "test-footprint" "AC2 a failing diff-pr names the verb on stderr"
assert_eq "" "$OUT" "AC2 a failing diff-pr prints nothing on stdout"

# ── AC3 new-test-file lines ────────────────────────────────────────────────────
run_fp test-footprint 42
assert_eq "new-test-file tests/test_greet.py
new-test-file tests/issue-99-greet.sh" "$(field_lines new-test-file)" \
  "AC3 one new-test-file line per new test file, in diff order"
assert_not_contains "$OUT" "new-test-file src/app.py" "AC3 no new-test-file line for a new non-test file"
assert_not_contains "$OUT" "new-test-file tests/test_existing.py" "AC3 no new-test-file line for a modified test file"

# ── AC4 new-test-func lines ────────────────────────────────────────────────────
run_fp test-footprint 42
assert_eq "new-test-func test_one
new-test-func test_two
new-test-func test_added" "$(field_lines new-test-func)" \
  "AC4 one new-test-func line per added top-level test function, in diff order"
assert_not_contains "$OUT" "new-test-func test_inner" "AC4 no new-test-func line for an indented nested def"
assert_not_contains "$OUT" "new-test-func helper" "AC4 no new-test-func line for a non-test function def"

# ── AC13 (same) the whole four-field output, after the classifier moves to a module ──
run_fp test-footprint 42
assert_eq "test-lines 9
prod-lines 2
new-test-file tests/test_greet.py
new-test-file tests/issue-99-greet.sh
new-test-func test_one
new-test-func test_two
new-test-func test_added" "$OUT" \
  "AC13 test-footprint prints the same four fields, in the same order, on the same fixture"

# ── AC5 (same) the usage fallback survives the new dispatch case ───────────────
run_fp definitely-not-a-subcommand
assert_eq "2" "$RC" "AC5 an unknown subcommand exits 2"
assert_contains "$ERR" "Usage:" "AC5 an unknown subcommand prints usage on stderr"

# ── test-budget (#1374): the tests.budget gate on the same classifier ─────────
# newf PATH LINE...  -- the diff section of a new file.
# modf PATH HUNKLINE... -- the section of a changed file (each line carries its sign).
newf() {
  local p="$1" l; shift
  printf 'diff --git a/%s b/%s\nnew file mode 100644\n--- /dev/null\n+++ b/%s\n@@ -0,0 +1,%s @@\n' "$p" "$p" "$p" "$#"
  for l in "$@"; do printf '+%s\n' "$l"; done
}
modf() {
  local p="$1" l; shift
  printf 'diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1 +1 @@\n' "$p" "$p" "$p" "$p"
  for l in "$@"; do printf '%s\n' "$l"; done
}
budget_cfg() { printf '{"tests": %s}\n' "$1" > "$REPO/talos.pipeline.json"; }
budget() { run_fp test-budget 42; }

# AC1/AC63 the ratio rule: over only above N, judged only past free_test_lines
# (0 here to test the ratio at small scale); a PR that adds no production line
# is never judged by it (#1405).
budget_cfg '{"budget": {"max_test_to_prod_ratio": 3, "free_test_lines": 0}}'
{ newf src/a.py 'x = 1'; modf tests/test_a.py '+a' '+b' '+c'; } > "$DIFF"
budget
assert_eq "0|" "$RC|$OUT" "AC1 exactly N test lines per production line is within budget"
{ newf src/a.py 'x = 1'; modf tests/test_a.py '+a' '+b' '+c' '+d'; } > "$DIFF"
budget
assert_eq "1|over ratio test-lines=4 prod-lines=1 max=3" "$RC|$OUT" "AC1 more than N test lines per production line is over ratio"
modf tests/test_a.py '-a' '-b' '+c' '+d' > "$DIFF"
budget
assert_eq "0|" "$RC|$OUT" "AC63 no production line and as many test lines removed as added passes"
modf tests/test_a.py '-a' '+c' '+d' > "$DIFF"
budget
assert_eq "0|" "$RC|$OUT" "AC63 a PR that adds no production line is not judged by the ratio, even net-positive"
# AC61 the default free_test_lines (100): the ratio is not judged until the PR
# adds more than 100 test lines.
budget_cfg '{"budget": {"max_test_to_prod_ratio": 3}}'
{ newf src/a.py 'x = 1'; printf 'diff --git a/tests/t.py b/tests/t.py\n--- a/tests/t.py\n+++ b/tests/t.py\n@@ -1 +1,100 @@\n'; for i in $(seq 1 100); do printf '+t%s\n' "$i"; done; } > "$DIFF"
budget
assert_eq "0|" "$RC|$OUT" "AC61 100 test lines for 1 production line is within the default free allowance"
{ newf src/a.py 'x = 1'; printf 'diff --git a/tests/t.py b/tests/t.py\n--- a/tests/t.py\n+++ b/tests/t.py\n@@ -1 +1,101 @@\n'; for i in $(seq 1 101); do printf '+t%s\n' "$i"; done; } > "$DIFF"
budget
assert_eq "1|over ratio test-lines=101 prod-lines=1 max=3" "$RC|$OUT" "AC61 101 test lines for 1 production line is over once past the free allowance"
{ printf 'diff --git a/a.py b/a.py\nnew file mode 100644\n--- /dev/null\n+++ b/a.py\n@@ -0,0 +1,100 @@\n'; for i in $(seq 1 100); do printf '+p%s\n' "$i"; done; printf 'diff --git a/tests/t.py b/tests/t.py\nnew file mode 100644\n--- /dev/null\n+++ b/tests/t.py\n@@ -0,0 +1,300 @@\n'; for i in $(seq 1 300); do printf '+t%s\n' "$i"; done; } > "$DIFF"
budget
assert_eq "0|" "$RC|$OUT" "AC61 300 test lines for 100 production lines is within 3x"
export FOOTPRINT_DIFF_FAIL=1; budget; unset FOOTPRINT_DIFF_FAIL
assert_eq "5|" "$RC|$OUT" "AC1 an unreadable diff exits 5"

# AC2 ticket-named new test files and new test functions; changed files are not.
mkdir -p "$REPO/tests"; printf 'echo\n' > "$REPO/tests/test-greet.sh"
git -C "$REPO" add tests/test-greet.sh
budget_cfg '{"budget": {"forbid_ticket_named_files": true, "forbid_ticket_named_funcs": true}}'
{ newf tests/test-greet-123.sh 'echo'
  newf tests/test_new.py 'def test_AC2_greets():' 'def test_issue_4567():' 'def test_greets():'
  modf tests/test-old-999.sh '+echo'
  modf tests/test_old.py '-def test_moved_321():' '+def test_moved_321():' '+def test_late_555():'
} > "$DIFF"
budget
assert_eq "1" "$RC" "AC2 ticket-named additions are over budget"
assert_eq "over ticket-file tests/test-greet-123.sh target=tests/test-greet.sh
over ticket-func test_AC2_greets file=tests/test_new.py
over ticket-func test_issue_4567 file=tests/test_new.py
over ticket-func test_late_555 file=tests/test_old.py" "$OUT" \
  "AC2 the new ticket-named file with its test-audit fold target and each new ticket or AC named function, not a changed file or a moved def"

# AC1 (#1432) only a whole `AC<n>` or 3+ digit token is a ticket name.
while IFS='|' read -r f want; do
  newf "$f" 'x' > "$DIFF"; budget
  assert_eq "$want" "$(grep -c '^over ticket-file' <<<"$OUT")" "AC1 $f ticket-file lines: $want"
done <<'TALOS_Fq3Lw8Zn5Vc2'
tests/test_sha256.py|0
tests/test_http404.py|0
src/iso8601.test.ts|0
test/test_x509.rb|0
tests/test_1405.py|1
tests/issue-1405.test.ts|1
tests/test_AC3.py|1
TALOS_Fq3Lw8Zn5Vc2

# AC2 (#1432) data files under a test path are neither test nor production lines.
budget_cfg '{"budget": {"max_test_to_prod_ratio": 3, "free_test_lines": 0}}'
bigf() {  # PATH N -- the diff section of a new file of N lines
  printf 'diff --git a/%s b/%s\nnew file mode 100644\n--- /dev/null\n+++ b/%s\n@@ -0,0 +1,%s @@\n' "$1" "$1" "$1" "$2"
  seq 1 "$2" | sed 's/^/+l/'
}
for data in tests/fixtures/big.json tests/__snapshots__/x.snap; do
  { bigf src/a.py 20; bigf "$data" 300; } > "$DIFF"; budget
  assert_eq "0|" "$RC|$OUT" "AC2 300 lines of $data are within the limit"
done
{ bigf src/a.py 20; bigf tests/test_big.py 300; } > "$DIFF"; budget
assert_eq "1|over ratio test-lines=300 prod-lines=20 max=3" "$RC|$OUT" "AC2 the same lines in a test file are over"

# AC3 new browser specs must be declared journeys.
{ newf e2e/checkout.spec.ts 'x'; newf e2e/sign-in.spec.ts 'x'; newf src/greet.spec.ts 'x'; newf e2e/helpers.ts 'x'; } > "$DIFF"
budget_cfg '{"budget": {"browser_specs_only_for_journeys": true}, "e2e_journeys": ["e2e/sign-in.spec.ts"]}'
budget
assert_eq "1|over browser-spec e2e/checkout.spec.ts" "$RC|$OUT" "AC3 only the new browser spec that is off the journey list is reported"
budget_cfg '{"budget": {"browser_specs_only_for_journeys": true}}'
budget
assert_eq "0|" "$RC|$OUT" "AC3 with no journey list the rule reports nothing"

# AC2 on gitlab: the real adapter builds the headers the parser needs from the
# MR diffs API, so a new file is seen as new.
printf '{"vcs": {"provider": "gitlab", "repo": "acme/widget"}, "tests": {"budget": {"forbid_ticket_named_files": true}}}\n' > "$REPO/talos.pipeline.json"
gl_budget() {
  OUT="$(STUB_GITLAB_MR_DIFFS="$1" bash "$TALOS_ROOT/scripts/pipeline-criteria.sh" test-budget 9 2>"$SANDBOX/err.txt")"; RC=$?
}
gl_budget '[{"old_path":"tests/test-greet-123.sh","new_path":"tests/test-greet-123.sh","new_file":true,"diff":"@@ -0,0 +1 @@\n+echo\n"}]'
assert_eq "1|over ticket-file tests/test-greet-123.sh target=tests/test-greet.sh" "$RC|$OUT" "AC2 a new ticket-named file in a GitLab MR is reported"
gl_budget '[{"old_path":"tests/test-big.sh","new_path":"tests/test-big.sh","new_file":true,"too_large":true,"diff":""}]'
assert_eq "5|" "$RC|$OUT" "AC2 a file GitLab will not show reads as an unreadable diff, never as within budget"
# AC3 on github: a diff GitHub refuses with 406 (too large) is rebuilt from the files API, not unreadable.
printf '{"vcs": {"provider": "github-api", "repo": "acme/widget"}, "tests": {"budget": {"forbid_ticket_named_files": true}}}\n' > "$REPO/talos.pipeline.json"
printf '%s\n' '406:{"message":"Sorry, the diff exceeded the maximum number of files (300)."}' \
  '[{"filename":"tests/test-greet-123.sh","status":"added","additions":1,"deletions":0,"patch":"@@ -0,0 +1 @@\n+echo"}]' > "$CURL_QUEUE"
OUT="$(GITHUB_TOKEN=t bash "$TALOS_ROOT/scripts/pipeline-criteria.sh" test-budget 9 2>"$SANDBOX/err.txt")"; RC=$?
assert_eq "1|over ticket-file tests/test-greet-123.sh target=tests/test-greet.sh" "$RC|$OUT" "AC3 a GitHub PR whose diff gets 406 is judged from the files API, not stopped as unreadable"

# AC62 the config layer: repo-only keys, the defaults, invalid reads as unset.
assert_eq "3" "$(bash scripts/pipeline-config.sh tests.budget.max_test_to_prod_ratio 2>&1)" "AC62 an unset ratio reads the default 3"
assert_eq "100" "$(bash scripts/pipeline-config.sh tests.budget.free_test_lines 2>&1)" "AC61 an unset free_test_lines reads the default 100"
assert_eq "true" "$(bash scripts/pipeline-config.sh tests.budget.forbid_ticket_named_files 2>&1)" "AC62 forbid_ticket_named_files defaults on"
budget_cfg '{"budget": {"max_test_to_prod_ratio": 0}}'
assert_eq "0" "$(bash scripts/pipeline-config.sh tests.budget.max_test_to_prod_ratio 2>/dev/null)" "AC62 a ratio of 0 is a valid value (the rule is off)"
{ newf src/a.py 'x = 1'; modf tests/test_a.py '+a' '+b' '+c' '+d' '+e' '+f'; } > "$DIFF"
budget
assert_eq "0|" "$RC|$OUT" "AC62 a ratio of 0 turns the ratio rule off"
# AC1 with no free allowance, ratio 0 passes 50 test lines for 1 production line and ratio 3 does not.
{ newf src/a.py 'x = 1'; newf tests/t50.py $(seq 1 50); } > "$DIFF"
budget_cfg '{"budget": {"max_test_to_prod_ratio": 0, "free_test_lines": 0}}'
budget
assert_eq "0|" "$RC|$OUT" "AC1 ratio 0 and free 0: 50 test lines for 1 production line is within the limit"
budget_cfg '{"budget": {"max_test_to_prod_ratio": 3, "free_test_lines": 0}}'
budget
assert_eq "1|over ratio test-lines=50 prod-lines=1 max=3" "$RC|$OUT" "AC1 ratio 3 and free 0: the same branch is over"
budget_cfg '{"budget": {"forbid_ticket_named_files": false, "forbid_ticket_named_funcs": false}}'
{ newf tests/test-greet-123.sh 'echo'; } > "$DIFF"
budget
assert_eq "0|" "$RC|$OUT" "AC62 forbid_ticket_named_files: false turns that rule off"
budget_cfg '{"budget": {"max_test_to_prod_ratio": "lots", "forbid_ticket_named_files": true}}'
assert_eq "3" "$(bash scripts/pipeline-config.sh tests.budget.max_test_to_prod_ratio 2>"$SANDBOX/err.txt")" "AC6 an invalid value reads as unset, then as the default"
assert_eq "1" "$(grep -c '^pipeline-config: tests\.budget\.max_test_to_prod_ratio' "$SANDBOX/err.txt")" "AC6 an invalid value warns once"
assert_eq "true" "$(bash scripts/pipeline-config.sh tests.budget.forbid_ticket_named_files 2>/dev/null)" "AC6 each rule key stands alone"
budget_cfg '{"budget": {"max_test_to_prod_ratio": 3.0, "forbid_ticket_named_files": true, "forbid_ticket_named_funcs": true, "browser_specs_only_for_journeys": true, "override_label": "tests:justified"}}'
assert_eq "" "$(bash scripts/pipeline-config.sh tests.budget.override_label x 2>&1 >/dev/null)" "AC6 the keys are known: the resolved config accepts them with no warning"
python3 -I "$TALOS_ROOT/tests/gen-config-schema.py" --validate "$REPO/talos.pipeline.json" >/dev/null 2>&1
assert_eq "0" "$?" "AC6 the generator's schema accepts the keys"
assert_contains "$(cat "$TALOS_ROOT/talos.pipeline.schema.json")" '"max_test_to_prod_ratio"' "AC6 the shipped JSON schema names the keys"
git -C "$REPO" remote add origin git@github.com:acme/widget.git
PAGE="$(python3 -I -B - "$TALOS_ROOT/scripts" 2>&1 <<'TALOS_Qd8Lm3Vx6Tn2'
import importlib.util, os, sys
sys.path.insert(0, sys.argv[1])
spec = importlib.util.spec_from_file_location("m", os.path.join(sys.argv[1], "talos-settings.py"))
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)
scope = mod.Scope(mod.load_table(), mod.find_project(None), {})
print(mod.render(scope, "/project/acme/widget", {}))
TALOS_Qd8Lm3Vx6Tn2
)"
assert_contains "$PAGE" "tests.budget.max_test_to_prod_ratio" "AC6 the settings page offers the budget keys"

# ── AC4/AC5 the driver on stubs ───────────────────────────────────────────────
cd "$SANDBOX" || exit 1
export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
export TALOS_RETRY_SLEEP_SCALE=0
ERR="$SANDBOX/stderr"
GS="$SANDBOX/gs"
export STUB_DIR="$SANDBOX/stub"
mkdir -p "$GS" "$SANDBOX/templates"
cp "$TALOS_ROOT"/scripts/* "$GS/"
cp -R "$TALOS_ROOT/templates/prompts" "$TALOS_ROOT/templates/comments" "$SANDBOX/templates/"
STUB_BODY='#!/usr/bin/env bash
d="${STUB_DIR:?}"
n="$(basename "$0" .sh)"; n="${n#pipeline-}"
if [ "$n" = "vcs" ]; then key="$1"; else key="$n"; fi
printf "%s %s\n" "$n" "$*" >> "$d/journal"
if [ -f "$d/hook.$key" ]; then . "$d/hook.$key"; fi
if [ "$key" = "list-prs" ] || [ "$key" = "list-needs-owner" ] || [ "$key" = "list-issues" ]; then printf "[]"; exit 0; fi
a1="${2:-}"
if [ -f "$d/$key.$a1" ]; then cat "$d/$key.$a1"; elif [ -f "$d/$key" ]; then cat "$d/$key"; fi
exit 0
'
for s in pipeline-vcs.sh pipeline-notify.sh pipeline-hooks.sh pipeline-budget.sh pipeline-events.sh pipeline-status.sh; do
  printf '%s' "$STUB_BODY" > "$GS/$s"
done
cat > "$GS/pipeline-agent.sh" <<'TALOS_Zr4Nc8Wb1Kf6'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
cat > /dev/null
printf "agent %s\n" "$1" >> "$d/journal"
cnt="$(grep -c "^agent $1\$" "$d/journal")"
if [ -f "$d/message.$1" ]; then cat "$d/message.$1"; fi
if [ -f "$d/hook.$1.$cnt" ]; then . "$d/hook.$1.$cnt"; fi
exit 0
TALOS_Zr4Nc8Wb1Kf6
cat > "$GS/pipeline-status-file.sh" <<'TALOS_Hm2Pj7Xs9Cv3'
#!/usr/bin/env bash
cat "${STUB_DIR:?}/collect.json"
TALOS_Hm2Pj7Xs9Cv3
mv "$GS/pipeline-criteria.sh" "$GS/pipeline-criteria-real.sh"
cat > "$GS/pipeline-criteria.sh" <<'TALOS_Ub5Dq1Gy8Ln4'
#!/usr/bin/env bash
printf "criteria %s\n" "$*" >> "${STUB_DIR:?}/journal"
if [ "$1" = red-check ]; then exit 0; fi
exec bash "$(dirname "$0")/pipeline-criteria-real.sh" "$@"
TALOS_Ub5Dq1Gy8Ln4

export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
BUDGET='{"budget": {"max_test_to_prod_ratio": 3, "free_test_lines": 0, "override_label": "tests:justified"}}'
OVER="$({ newf src/a.py 'x = 1'; modf tests/test_a.py '+a' '+b' '+c' '+d'; })"
WITHIN="$({ newf src/a.py 'x = 1'; modf tests/test_a.py '+a'; })"
journal() { cat "$STUB_DIR/journal" 2>/dev/null; }
count() { journal | grep -c -e "$1"; }
line_of() { journal | grep -n -m 1 -e "$1" | cut -d: -f1 | grep . || echo 0; }
prs() { printf '{"prs":[%s],"pr_total":1,"ignored":0,"blocked":[],"queued":[],"held":[],"owners":[],"capped":[]}' "$1"; }
AT_REVIEW="$(prs '{"n":12,"issue":9,"head":"a4f9","owner":false,"stage":"reviewer"}')"
# world <tests-config>: a first-round developer opens PR 12 (an over-budget
# diff); the next pass finds it at the reviewer stage.
world() {
  rm -rf "${STUB_DIR:?}"; mkdir -p "$STUB_DIR"
  rm -f "$SANDBOX/.git/talos-lease.ledger"
  printf '{"vcs": {"provider": "%s"}, "issues": {"max_parallel": 1}, "roles": {"reviewer": true}, "pr": {"draft": false}, "comments": {"enabled": false}%s}' \
    "${VCS_P:-github}" "${1:+, \"tests\": $1}" > "$PIPELINE_CONFIG"
  printf 'bot\n' > "$STUB_DIR/current-user"
  printf '{"number":9,"title":"t","body":"- [ ] an item\\nTests: `tests/test_a.py`","labels":[{"name":"pipeline:dev"}],"state":"open","comments":[]}' > "$STUB_DIR/view-issue.9"
  printf '{"number":12,"labels":[]}' > "$STUB_DIR/view-pr.12"
  printf '{"comments":[]}' > "$STUB_DIR/read-comments.12"
  printf '{"comments":[]}' > "$STUB_DIR/read-comments.9"
  printf '%s\n' "$OVER" > "$STUB_DIR/diff-pr.12"
  printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' > "$STUB_DIR/pr-head.12"
  printf '{"prs":[],"pr_total":0,"ignored":0,"blocked":[],"queued":[],"held":[],"owners":[],"capped":[]}' > "$STUB_DIR/collect.json"
  printf '%s' "$AT_REVIEW" > "$STUB_DIR/collect.dev"
  # The developer's done moves the issue off pipeline:dev; the PR is at reviewer.
  printf '{"number":9,"title":"t","body":"- [ ] an item\\nTests: `tests/test_a.py`","labels":[],"state":"open","comments":[]}' > "$STUB_DIR/view-issue.9.after"
  printf 'cp "$d/collect.dev" "$d/collect.json"; cp "$d/view-issue.9.after" "$d/view-issue.9"\n' > "$STUB_DIR/hook.developer.1"
  printf 'printf bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb > "$d/pr-head.12"\n' > "$STUB_DIR/hook.developer.2"
  printf 'https://github.com/acme/widget/pull/12\nopened\n' > "$STUB_DIR/message.developer"
  printf 'APPROVED: fine\n' > "$STUB_DIR/message.reviewer"
  # The posted marker comment is what a later read returns.
  cat > "$STUB_DIR/hook.comment-pr" <<'TALOS_Sk6Rw2Fm9Jt5'
python3 -I -c 'import json, sys
json.dump({"comments": [{"body": open(sys.argv[1]).read(), "author": {"login": "bot"}}]}, open(sys.argv[2], "w"))' "$4" "$d/read-comments.$2"
TALOS_Sk6Rw2Fm9Jt5
  printf 'if [ "$2" = test-budget-skipped ]; then cat > "$d/skip.stdin"; fi\n' > "$STUB_DIR/hook.hooks"
}
drv() { OUT="$(TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 bash "$GS/talos.sh" run --issue 9 --max-iterations 2 2>"$ERR")"; RC=$?; }
stop_line() { printf '%s\n' "$OUT" | grep '^stop '; }

# AC4 over budget twice: one fix round through the gate, then the block.
world "$BUDGET"
drv
assert_eq "stop reason=test-budget pr=12 issue=9" "$(stop_line)" "AC4 a second over-budget result ends stop reason=test-budget"
assert_eq "2" "$(count '^agent developer$')" "AC4 the PR goes back to the developer once"
assert_eq "1" "$(count '^vcs record-attempt 9 developer --pr 12')" "AC4 the round goes through gate fix-round"
assert_eq "0" "$(count '^agent reviewer$')" "AC4 no reviewer stage starts before the budget passes"
assert_contains "$(journal)" "vcs label-pr 12 --add pipeline:blocked" "AC4 the PR is blocked"
assert_contains "$(journal)" "vcs label-issue 9 --add pipeline:blocked" "AC4 the issue is blocked"
assert_contains "$(cat "$ERR")" "over ratio test-lines=4" "AC4 the stop relays the over lines"
assert_contains "$(cat "$ERR")" "tests.budget.override_label" "AC3 the stop names the override label"
assert_contains "$(cat "$ERR")" "tests-justified:" "AC3 the stop names the tests-justified comment"

# AC4 a later run on the same PR blocks without a developer or a review stage.
: > "$STUB_DIR/journal"
rm -f "$SANDBOX/.git/talos-lease.ledger"
drv
assert_eq "stop reason=test-budget pr=12 issue=9" "$(stop_line)" "AC4 a later run's over-budget result blocks too"
assert_eq "0" "$(count '^agent ')" "AC4 the later run dispatches no stage"

# AC4 the fix round that gets within budget goes on to the reviewer.
world "$BUDGET"
printf '%s\n' "$WITHIN" > "$STUB_DIR/diff.within"
printf 'cp "$d/diff.within" "$d/diff-pr.12"\n' >> "$STUB_DIR/hook.developer.2"
drv
GATE="$(line_of '^vcs record-attempt 9 developer')"; REV="$(line_of '^agent reviewer$')"
assert_eq "yes" "$([ "$GATE" -gt 0 ] && [ "$REV" -gt "$GATE" ] && echo yes || echo "no gate=$GATE rev=$REV")" "AC4 the reviewer starts after the budget passes"

# AC5 the override needs the label and a trusted justification.
world "$BUDGET"
printf '{"number":12,"labels":[{"name":"tests:justified"}]}' > "$STUB_DIR/view-pr.12"
printf '{"comments":[{"body":"tests-justified: generated fixtures","author":{"login":"bot"}}]}' > "$STUB_DIR/read-comments.9"
drv
assert_eq "1|1" "$(count '^agent developer$')|$(count '^agent reviewer$')" "AC5 a justified PR skips the gate"
assert_contains "$(cat "$STUB_DIR/skip.stdin" 2>/dev/null)" "tests-justified: generated fixtures" "AC5 the run log records the skip with the reason"

world "$BUDGET"
printf '{"number":12,"labels":[{"name":"tests:justified"}]}' > "$STUB_DIR/view-pr.12"
printf '{"comments":[{"body":"tests-justified: trust me","author":{"login":"stranger"}}]}' > "$STUB_DIR/read-comments.9"
drv
assert_eq "stop reason=test-budget pr=12 issue=9" "$(stop_line)" "AC5 an untrusted comment does not justify"
assert_contains "$(cat "$ERR")" "reason is missing" "AC5 with the label and no comment the output says the reason is missing"

# #1642: gitlab and azure number MRs/PRs apart, so only the issue leg takes --work-item.
for p in gitlab azure github; do
  VCS_P="$p" world "$BUDGET"
  printf '{"number":12,"labels":[{"name":"tests:justified"}]}' > "$STUB_DIR/view-pr.12"
  printf '{"comments":[{"body":"tests-justified: generated fixtures","author":{"login":"bot"}}]}' > "$STUB_DIR/read-comments.9"
  flag=''
  if [ "$p" != github ]; then
    flag=' --work-item'
    # without the flag the id names the MR/PR of that number, which has no justification
    cat > "$STUB_DIR/hook.read-comments" <<'TALOS_Gv3Ns8Rk1Qp6'
if [ "$2" = 9 ] && [ "${3:-}" != --work-item ]; then echo '{"comments":[]}'; exit 0; fi
TALOS_Gv3Ns8Rk1Qp6
  fi
  drv
  assert_eq "1|1" "$(count '^agent developer$')|$(count '^agent reviewer$')" "AC2 $p: a justification on the issue skips the gate"
  assert_eq "vcs read-comments 12
vcs read-comments 9$flag" "$(journal | grep -E '^vcs read-comments (12|9)( |$)' | sort -u)" "AC4 $p: the PR leg has no --work-item"
done

# AC65 the default limits are on: an unset budget still runs the gate, and a
# small diff (under free_test_lines=100) goes on with no extra stage.
world ""
drv
assert_eq "1" "$(count '^criteria test-budget')" "AC3 a within-default-limit PR head calls criteria test-budget exactly once"
assert_eq "1" "$(count '^agent reviewer$')" "AC65 a within-default-limit PR goes on to the reviewer"

# AC65 a PR over the DEFAULT limit (more than 100 test lines and more than 3x
# production) is sent back to the developer once, with no repo config at all.
world ""
python3 -I -c "
import sys
sys.stdout.write('diff --git a/a.py b/a.py\nnew file mode 100644\n--- /dev/null\n+++ b/a.py\n@@ -0,0 +1,10 @@\n')
for i in range(10): sys.stdout.write('+p%d\n' % i)
sys.stdout.write('diff --git a/tests/t.py b/tests/t.py\nnew file mode 100644\n--- /dev/null\n+++ b/tests/t.py\n@@ -0,0 +1,200 @@\n')
for i in range(200): sys.stdout.write('+t%d\n' % i)
" > "$STUB_DIR/diff-pr.12"
drv
assert_eq "2" "$(count '^agent developer$')" "AC65 an over-default-limit PR goes back to the developer once"
assert_contains "$(cat "$ERR")" "over ratio test-lines=200 prod-lines=10 max=3" "AC65 the default limit relays the over line"

# AC1/AC2 (#1429) a ratio of 0 is off: with no bool rule on there is no diff
# read to fail; a bool rule alone still runs the gate.
world '{"budget": {"max_test_to_prod_ratio": 0, "forbid_ticket_named_files": false}}'
printf 'exit 1\n' > "$STUB_DIR/hook.diff-pr"
drv
assert_eq "0" "$(count '^criteria test-budget')" "AC1 ratio 0 with every bool rule off never calls criteria test-budget"
assert_not_contains "$(stop_line)" "reason=state-unavailable" "AC1 a failing diff read does not stop the run"
assert_eq "1" "$(count '^agent reviewer$')" "AC1 the PR goes on to the reviewer"
world '{"budget": {"max_test_to_prod_ratio": 0, "forbid_ticket_named_files": true}}'
drv
assert_eq "1" "$(count '^criteria test-budget')" "AC2 a bool rule alone runs test-budget once for the PR head"

# AC64 test-budget --branch judges the checkout with a local git diff against
# its merge-base and makes no provider call.
BRT="$SANDBOX/branchrepo"
mkdir -p "$BRT/tests"
git -C "$BRT" init -q -b main
git -C "$BRT" -c user.email=t@t -c user.name=t commit -q --allow-empty -m base
git -C "$BRT" remote add origin "$BRT"
git -C "$BRT" update-ref refs/remotes/origin/main HEAD
printf '{"tests": {"budget": {"max_test_to_prod_ratio": 3, "free_test_lines": 0, "forbid_ticket_named_files": false}}}\n' > "$BRT/talos.pipeline.json"
printf 'x\n' > "$BRT/src_a.py"; printf 'y\n' > "$BRT/tests/t.py"
git -C "$BRT" add src_a.py tests/t.py
OUT="$(cd "$BRT" && PIPELINE_CONFIG="$BRT/talos.pipeline.json" bash "$TALOS_ROOT/scripts/pipeline-criteria.sh" test-budget --branch 2>/dev/null)"; RC=$?
assert_eq "0|" "$RC|$OUT" "AC64 --branch judges a within-limit branch (1 test, 1 prod, ratio 3)"
printf 'y\nz\nw\nv\n' > "$BRT/tests/t.py"; git -C "$BRT" add tests/t.py
OUT="$(cd "$BRT" && PIPELINE_CONFIG="$BRT/talos.pipeline.json" bash "$TALOS_ROOT/scripts/pipeline-criteria.sh" test-budget --branch 2>/dev/null)"; RC=$?
assert_eq "1" "$RC" "AC64 --branch reports an over-limit branch (4 test, 1 prod, ratio 3, free 0)"
assert_contains "$OUT" "over ratio test-lines=4 prod-lines=1 max=3" "AC64 --branch prints the same over line as <pr>"
# AC1 the developer's git settings (colour, an external diff) never change the count.
git -C "$BRT" config color.ui always; git -C "$BRT" config diff.external /usr/bin/true
OUT="$(cd "$BRT" && PIPELINE_CONFIG="$BRT/talos.pipeline.json" bash "$TALOS_ROOT/scripts/pipeline-criteria.sh" test-budget --branch 2>/dev/null)"; RC=$?
assert_eq "1|over ratio test-lines=4 prod-lines=1 max=3" "$RC|$(printf '%s' "$OUT" | grep -o 'over ratio.*')" "AC1 --branch ignores color.ui and diff.external"
git -C "$BRT" config --unset color.ui; git -C "$BRT" config --unset diff.external
# AC2 a committed and a staged test file count; an unstaged edit does not.
git -C "$BRT" -c user.email=t@t -c user.name=t commit -q -m work
printf 'q\n' > "$BRT/tests/u.py"; git -C "$BRT" add tests/u.py
printf 'y\nz\nw\nv\n1\n2\n3\n4\n5\n' > "$BRT/tests/t.py"
OUT="$(cd "$BRT" && PIPELINE_CONFIG="$BRT/talos.pipeline.json" bash "$TALOS_ROOT/scripts/pipeline-criteria.sh" test-budget --branch 2>/dev/null)"; RC=$?
assert_contains "$OUT" "test-lines=5 prod-lines=1" "AC2 --branch counts committed and staged tests, not an unstaged edit"
# AC2 with the same diff committed, --branch prints the same line and status as <pr>, and calls no provider.
git -C "$BRT" add -A; git -C "$BRT" -c user.email=t@t -c user.name=t commit -q -m more
mkdir -p "$SANDBOX/nobin"
for c in gh glab curl; do printf '#!/bin/sh\necho "$0 $*" >> "%s/provider-calls"\nexit 1\n' "$SANDBOX" > "$SANDBOX/nobin/$c"; chmod +x "$SANDBOX/nobin/$c"; done
BOUT="$(cd "$BRT" && PATH="$SANDBOX/nobin:$PATH" PIPELINE_CONFIG="$BRT/talos.pipeline.json" bash "$TALOS_ROOT/scripts/pipeline-criteria.sh" test-budget --branch 2>/dev/null)"; BRC=$?
git -C "$BRT" -c color.ui=never diff --no-ext-diff refs/remotes/origin/main HEAD > "$DIFF"
POUT="$(cd "$REPO" && PIPELINE_CONFIG="$BRT/talos.pipeline.json" bash scripts/pipeline-criteria.sh test-budget 42 2>/dev/null)"; PRC=$?
assert_eq "$PRC|$POUT" "$BRC|$BOUT" "AC2 a committed --branch run prints the same over line and status as <pr>"
assert_eq "1|0" "$BRC|$([ -e "$SANDBOX/provider-calls" ] && echo 1 || echo 0)" "AC2 the --branch run is over and made no provider call"
# A branch with no merge-base is a clear error, never a silent pass.
git -C "$BRT" update-ref -d refs/remotes/origin/main
git -C "$BRT" branch -m main renamed-base
( cd "$BRT" && PIPELINE_CONFIG="$BRT/talos.pipeline.json" bash "$TALOS_ROOT/scripts/pipeline-criteria.sh" test-budget --branch > /dev/null 2>&1 ); RC=$?
assert_eq "5" "$RC" "AC64 --branch with no merge-base exits 5, never a silent within-budget"

finish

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

finish

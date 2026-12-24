#!/usr/bin/env bash
# test-talos-test-audit.sh -- `talos.sh test-audit` (#1311): the read-only test
# suite bloat report, the ticket-named test files it wants folded into a
# behaviour-named file, and the cleanup issues `--file-issues` files through a
# stubbed provider (never a real one).
# Each assertion label starts with its AC id:
#   AC6  the four totals and the ratio on a fixture repo, exit 0, the audited
#        tree byte-identical, `ratio n/a` with no production lines, the verb
#        reachable through talos.sh and listed in its help
#   AC7  one ticket-file line per ticket-named test file, with the fold target
#        (longest stem run, else a `new:` sibling, else `new:...-uncategorized`;
#        a ticket-named file at the repo root proposes a root-level sibling)
#   AC8  one ticket-func line per flagged top-level test def, none for a plain,
#        nested, fixture or binary-named one
#   AC9  test-footprint and test-audit classify paths and test functions alike
#   AC10 --file-issues --max N files at most N issues, titled and bodied as the
#        spec fixes, with no label argument at all; an unparsable or empty
#        list-issues output fails the run and files nothing (fail closed)
#   AC11 a target whose audit issue is still open prints one skip line and is
#        not filed again; the other targets still file
#   AC12 a bad flag is usage: exit 2, usage on stderr, nothing filed
#   AC31 spec-check accepts the body of a filed issue: no `new:` on the
#        `Tests:` line, and no `Tests:` line for an uncategorized target
#   AC32 a proposed sibling keeps the file's own name without its ticket number
#   AC33 a Go file name's GOOS/GOARCH constraint is not a ticket number
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

REPO="$SANDBOX/audited"
REPO2="$SANDBOX/agree"
REPO3="$SANDBOX/notests"
SRCDIR="$SANDBOX/runner"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR
AUDIT_ISSUES="$STUB_DIR/issues.json"
export AUDIT_ISSUES
AGREE_DIFF="$STUB_DIR/agree.diff"
export AGREE_DIFF
ERR_FILE="$SANDBOX/err.txt"

export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
printf '{"vcs": {"provider": "github", "repo": "acme/widget"}}\n' > "$PIPELINE_CONFIG" \
  || exit 1

# ── fixture: the audited tree ──────────────────────────────────────────────────
# Non-ticket candidates (fold targets):
#   tests/test_greet.py        4 lines, two plain defs
#   tests/test_helpers.py      2 lines, one def whose NAME carries 3 digits
#   tests/test_red_check.py    2 lines, plain
#   tests/test_check_more.py   2 lines, plain (shares only the token "check")
#   tests/test_ui.spec.js      2 lines, one `function test…` def with 3 digits
#   tests/test_api_test.go     4 lines, two `func Test…` defs, one with digits
# Ticket-named candidates:
#   tests/test_greet_747.py    9 lines -> stem [greet] -> tests/test_greet.py
#   tests/test_greet_900.py    2 lines -> stem [greet] -> tests/test_greet.py
#   tests/test_red_check_777.py 2 lines -> stem [red,check] -> the LONGER run
#                              wins over tests/test_check_more.py's [check]
#   tests/test-alpha-111.sh    2 lines -> stem [alpha], no candidate shares it
#                              -> new:tests/test-alpha.sh
#   tests/test-zeta-222.sh     2 lines -> new:tests/test-zeta.sh
#   tests/test_747.py          2 lines -> empty stem -> new:tests/test-uncategorized.py
# Never a candidate:
#   tests/fixtures/test_sample_333.py  a fixtures/ component (no lines at all)
#   tests/test_binary_555.py           a NUL in its first 8 KiB (skipped whole)
# Production: src/app.py (2 lines), README.md (1 line).
# Hand counts: test-files 12, test-lines 35, prod-lines 3, ratio 35/3 = 11.67.
mkdir -p "$REPO/tests/fixtures" "$REPO/src" "$STUB_DIR" || exit 1
cd "$REPO" || exit 1
git init -q -b main
git config user.email t@t.invalid
git config user.name t

printf 'def test_one():\n    return "hi"\ndef test_two():\n    pass\n' > tests/test_greet.py
printf 'def test_helper_123():\n    pass\n' > tests/test_helpers.py
printf 'def test_red():\n    pass\n' > tests/test_red_check.py
printf 'def test_more():\n    pass\n' > tests/test_check_more.py
printf 'function testWidget_999() {}\nfunction testPlain() {}\n' > tests/test_ui.spec.js
printf 'func Test_Issue_1234(t *testing.T) {\n}\nfunc TestPlain(t *testing.T) {\n}\n' > tests/test_api_test.go
printf 'def test_AC2_rejects_expired():\n    pass\n\ndef test_plain():\n    pass\n\nclass Holder:\n    def test_inner_999(self):\n        pass\n' > tests/test_greet_747.py
printf 'def test_greet_900():\n    pass\n' > tests/test_greet_900.py
printf 'def test_rc_777():\n    pass\n' > tests/test_red_check_777.py
printf '#!/usr/bin/env bash\necho alpha\n' > tests/test-alpha-111.sh
printf '#!/usr/bin/env bash\necho zeta\n' > tests/test-zeta-222.sh
printf 'def test_seven():\n    pass\n' > tests/test_747.py
printf 'def test_sample_333():\n    pass\n' > tests/fixtures/test_sample_333.py
printf 'def helper():\n    return 1\n' > src/app.py
printf '# fixture\n' > README.md
python3 -I -c 'open("tests/test_binary_555.py", "wb").write(b"def test_bin_555():\n    pass\n\x00\n")' \
  || exit 1
git add -A && git commit -qm fixture || exit 1

# A tree with test files only: prod-lines 0 makes the ratio undefined.
mkdir -p "$REPO3/tests" || exit 1
cd "$REPO3" || exit 1
git init -q -b main
git config user.email t@t.invalid
git config user.name t
printf 'def test_only():\n    pass\n' > tests/test_only.py
git add -A && git commit -qm fixture || exit 1

# A second tree for AC9: every test file is ticket-named and every top-level
# test def is flagged, so the audit's ticket-file/ticket-func sets are exactly
# the footprint's new-test-file/new-test-func sets on the same content's diff.
mkdir -p "$REPO2/tests" "$REPO2/src" || exit 1
cd "$REPO2" || exit 1
git init -q -b main
git config user.email t@t.invalid
git config user.name t
printf '# seed\n' > README.md
git add -A && git commit -qm seed || exit 1
printf 'def test_AC1_one():\n    pass\n' > tests/test_a1_100.py
printf 'def test_AC2_two():\n    pass\n' > tests/test_b2_200.py
printf 'def helper():\n    pass\n' > src/main.py
git add -A && git commit -qm add || exit 1
git diff HEAD~1 HEAD > "$AGREE_DIFF" || exit 1

# A third tree: the ticket-named file sits at the repo ROOT. Its `new:` target
# must propose a sibling in the root, not a directory named after the file
# itself (a root path has no "/" to split on).
REPOR="$SANDBOX/rootfile"
mkdir -p "$REPOR/src" || exit 1
cd "$REPOR" || exit 1
git init -q -b main
git config user.email t@t.invalid
git config user.name t
printf 'def test_root_101():\n    pass\n' > test_root_101.py
printf 'def helper():\n    return 1\n' > src/app.py
git add -A && git commit -qm fixture || exit 1

# ── runner: the real scripts, pipeline-vcs.sh replaced by a provider stub ──────
# list-issues answers with $AUDIT_ISSUES (a JSON array; `[]` when unset, the
# zero-issue answer every real provider prints -- an empty response is a broken
# read, not an empty board, and the audit must fail closed on it);
# create-issue records `<verb>\t<title>\t<extra args>` per call in
# $STUB_DIR/create.log, copies the body file to $STUB_DIR/body.<n> and prints a
# URL. diff-pr answers with $AGREE_DIFF. Any other verb fails loudly.
mkdir -p "$SRCDIR" || exit 1
cp "$TALOS_ROOT"/scripts/*.{sh,py} "$SRCDIR/" || exit 1
: > "$STUB_DIR/create.log"
printf '0\n' > "$STUB_DIR/create.count"
cat > "$SRCDIR/pipeline-vcs.sh" <<'TALOS_AuditVcsStub7Kq2Lm'
#!/usr/bin/env bash
FX="${STUB_DIR:?}"
case "$1" in
  list-issues)
    if [ -f "${AUDIT_ISSUES:-}" ]; then cat "$AUDIT_ISSUES"; else printf '[]'; fi
    exit 0 ;;
  create-issue)
    title="$2"; body="$3"; shift 3
    n=$(( $(cat "$FX/create.count") + 1 ))
    printf '%s\n' "$n" > "$FX/create.count"
    printf 'create-issue\t%s\t%s\n' "$title" "$*" >> "$FX/create.log"
    cp "$body" "$FX/body.$n" || exit 1
    echo "https://example.invalid/talos/issues/$n"
    exit 0 ;;
  diff-pr) cat "$AGREE_DIFF" ;;
  *) echo "stub pipeline-vcs: unexpected verb: $*" >&2; exit 99 ;;
esac
TALOS_AuditVcsStub7Kq2Lm
chmod +x "$SRCDIR/pipeline-vcs.sh"

run_audit() {  # args... (in the audited tree) -> OUT, ERR, RC
  OUT="$(cd "$REPO" && bash "$SRCDIR/pipeline-criteria.sh" test-audit "$@" 2>"$ERR_FILE")"; RC=$?
  ERR="$(cat "$ERR_FILE")"
}
run_talos() {  # args... through the talos.sh verb router -> OUT, ERR, RC
  OUT="$(cd "$REPO" && bash "$SRCDIR/talos.sh" "$@" 2>"$ERR_FILE")"; RC=$?
  ERR="$(cat "$ERR_FILE")"
}
creates() { cat "$STUB_DIR/create.log"; }
n_creates() { wc -l < "$STUB_DIR/create.log" | tr -d ' '; }

# ── AC6 the totals, read-only, through the talos.sh verb ───────────────────────
BEFORE="$(cd "$REPO" && git status --porcelain -uall)"
assert_eq "" "$BEFORE" "AC6 the fixture tree is clean before the audit"

run_talos test-audit
assert_eq "0" "$RC" "AC6 talos.sh test-audit exits 0 on a fixture repo"
assert_contains "$OUT" "test-files 12" "AC6 test-files counts the candidate test files"
assert_contains "$OUT" "test-lines 35" "AC6 test-lines counts their lines"
assert_contains "$OUT" "prod-lines 3" "AC6 prod-lines counts the lines of every other file"
assert_contains "$OUT" "ratio 11.67" "AC6 ratio is test-lines over prod-lines, two decimals"
assert_eq "" "$(cd "$REPO" && git status --porcelain -uall)" "AC6 the audit leaves the audited tree byte-identical"
assert_eq "0" "$(find "$SRCDIR" -name '*.pyc' | wc -l | tr -d ' ')" "AC6 the audit writes no bytecode cache"

# ratio has no denominator when the tree holds no production lines.
OUT="$(cd "$REPO3" && bash "$SRCDIR/pipeline-criteria.sh" test-audit 2>/dev/null)"
assert_contains "$OUT" "ratio n/a" "AC6 the ratio is n/a when prod-lines is 0"

# Outside a git repository there is nothing to audit: a scratch dir under TMPDIR,
# outside the sandbox's own repository.
NOREPO="$(safe_mktemp_dir "${TMPDIR:-/tmp}/talos-audit-norepo.XXXXXX")" || exit 1
OUT="$(cd "$NOREPO" && bash "$SRCDIR/pipeline-criteria.sh" test-audit 2>"$ERR_FILE")"; RC=$?
ERR="$(cat "$ERR_FILE")"
rm -rf "${NOREPO:?}"
assert_eq "1" "$RC" "AC6 outside a git repository the audit exits 1"
assert_contains "$ERR" "test-audit: not a git repository" "AC6 outside a git repository it says so on stderr"

# The verb is reachable and described.
run_talos help
assert_contains "$OUT" "test-audit" "AC6 talos.sh help lists test-audit"

# ── AC7 ticket-file lines and their fold targets ───────────────────────────────
run_audit
assert_eq "ticket-file tests/test-alpha-111.sh target=new:tests/test-alpha.sh
ticket-file tests/test_747.py target=new:tests/test-uncategorized.py
ticket-file tests/test-zeta-222.sh target=new:tests/test-zeta.sh
ticket-file tests/test_greet_747.py target=tests/test_greet.py
ticket-file tests/test_greet_900.py target=tests/test_greet.py
ticket-file tests/test_red_check_777.py target=tests/test_red_check.py" \
  "$(grep '^ticket-file ' <<<"$OUT")" \
  "AC7 one ticket-file line per ticket-named test file, sorted by target then path"
assert_contains "$OUT" "ticket-file tests/test_red_check_777.py target=tests/test_red_check.py" \
  "AC7 the target is the candidate sharing the longest stem run"
assert_not_contains "$OUT" "ticket-file tests/test_red_check_777.py target=tests/test_check_more.py" \
  "AC7 a shorter stem run does not win the target"
assert_not_contains "$OUT" "ticket-file tests/test_greet.py" \
  "AC7 a non-ticket test file prints no ticket-file line"
assert_not_contains "$OUT" "ticket-file tests/fixtures/test_sample_333.py" \
  "AC7 a fixtures/ file is never a candidate"
assert_not_contains "$OUT" "ticket-file tests/test_binary_555.py" \
  "AC7 a file with a NUL byte is skipped entirely"

# A ticket-named file at the repo root: the proposed `new:` sibling lives in
# the root too -- the file's own name is not a directory.
ROOTOUT="$(cd "$REPOR" && bash "$SRCDIR/pipeline-criteria.sh" test-audit 2>/dev/null)"
assert_eq "ticket-file test_root_101.py target=new:test_root.py" \
  "$(grep '^ticket-file ' <<<"$ROOTOUT")" \
  "AC7 a ticket-named file at the repo root gets a new: target with no bogus directory"

# ── AC8 ticket-func lines ──────────────────────────────────────────────────────
assert_eq "ticket-func tests/test_api_test.go Test_Issue_1234
ticket-func tests/test_greet_747.py test_AC2_rejects_expired
ticket-func tests/test_greet_900.py test_greet_900
ticket-func tests/test_helpers.py test_helper_123
ticket-func tests/test_red_check_777.py test_rc_777
ticket-func tests/test_ui.spec.js testWidget_999" \
  "$(grep '^ticket-func ' <<<"$OUT")" \
  "AC8 one ticket-func line per flagged top-level test def, sorted by path then name"
assert_not_contains "$OUT" "test_plain" "AC8 no ticket-func line for a plain test name"
assert_not_contains "$OUT" "test_inner_999" "AC8 no ticket-func line for an indented nested def"
assert_not_contains "$OUT" "ticket-func tests/test_ui.spec.js testPlain" \
  "AC8 no ticket-func line for a plain function test def"
assert_not_contains "$OUT" "test_sample_333" "AC8 no ticket-func line for a fixtures/ def"
assert_not_contains "$OUT" "test_bin_555" "AC8 no ticket-func line for a def in a NUL-byte file"

# ── AC9 the two verbs classify alike ───────────────────────────────────────────
FP="$(cd "$REPO2" && bash "$SRCDIR/pipeline-criteria.sh" test-footprint 42 2>/dev/null)"
AU="$(cd "$REPO2" && bash "$SRCDIR/pipeline-criteria.sh" test-audit 2>/dev/null)"
assert_eq "2" "$(grep -c '^new-test-file ' <<<"$FP")" "AC9 the footprint fixture has two new test files"
assert_eq "$(grep '^new-test-file ' <<<"$FP" | cut -d' ' -f2 | sort)" \
  "$(grep '^ticket-file ' <<<"$AU" | cut -d' ' -f2 | sort)" \
  "AC9 test-footprint and test-audit call the same paths test files"
assert_eq "$(grep '^new-test-func ' <<<"$FP" | cut -d' ' -f2 | sort)" \
  "$(grep '^ticket-func ' <<<"$AU" | awk '{print $3}' | sort)" \
  "AC9 test-footprint and test-audit call the same top-level defs test functions"
assert_not_contains "$AU" "src/main.py" "AC9 neither verb calls a production file a test file"

# ── AC10 --file-issues --max N files at most N issues ──────────────────────────
run_audit --file-issues --max 2
assert_eq "0" "$RC" "AC10 --file-issues exits 0 when every issue is created"
assert_eq "issue https://example.invalid/talos/issues/1 tests/test_greet.py
issue https://example.invalid/talos/issues/2 new:tests/test-alpha.sh" "$OUT" \
  "AC10 one issue line per folded target, largest fold first, --max respected"
assert_eq "2" "$(n_creates)" "AC10 --max 2 creates exactly two issues"
assert_eq "test suite cleanup: fold 2 ticket-named test files into tests/test_greet.py" \
  "$(sed -n '1p' "$STUB_DIR/create.log" | cut -f2)" "AC10 the title names the fold count and the target"
assert_eq "" "$(cut -f3- "$STUB_DIR/create.log")" "AC10 no label argument is passed to create-issue"
assert_not_contains "$(creates)" "test-zeta" "AC10 a target past --max is not filed"
assert_not_contains "$(creates)" "test_red_check.py" "AC10 a target past --max is not filed (second group)"
assert_eq "- tests/test_greet_747.py
- tests/test_greet_900.py" "$(grep '^- tests/' "$STUB_DIR/body.1")" \
  "AC10 the body lists the folded files one per line"
assert_contains "$(cat "$STUB_DIR/body.1")" "**Tests:** tests/test_greet.py" \
  "AC10 the body names the target on its Tests line"
assert_eq "3" "$(grep -c '^- \[ \] AC[0-9]* (prose:' "$STUB_DIR/body.1")" \
  "AC10 the body carries the three fold criteria as prose checklist lines"
assert_eq '<!-- talos:test-audit target=tests/test_greet.py -->' "$(tail -1 "$STUB_DIR/body.1")" \
  "AC10 the body ends with the dedup marker for its target"
assert_eq '<!-- talos:test-audit target=new:tests/test-alpha.sh -->' "$(tail -1 "$STUB_DIR/body.2")" \
  "AC10 the marker carries a new: target verbatim"
assert_contains "$(cat "$STUB_DIR/body.2")" "**Tests:** tests/test-alpha.sh" \
  "AC31 the Tests line of a new: target names the path without new:"
assert_eq "spec-check: ok" "$(bash "$SRCDIR/pipeline-criteria.sh" spec-check "$STUB_DIR/body.2" 2>&1)" \
  "AC31 spec-check accepts the issue filed for a new: target"

# ── AC11 an open audit issue makes its target skip ─────────────────────────────
# The two issues AC10 filed, as the provider would list them (bodies verbatim,
# marker line included). No bodies at all -- AC10 did not file -- is an empty
# list, so AC11 fails on its own assertions instead of aborting the file.
if [ -f "$STUB_DIR/body.1" ] && [ -f "$STUB_DIR/body.2" ]; then
  python3 -I -c '
import json, sys
d = sys.argv[1]
print(json.dumps([{"number": int(n), "title": "cleanup %s" % n, "labels": [],
                   "body": open("%s/body.%s" % (d, n)).read()} for n in sys.argv[2:]]))' \
    "$STUB_DIR" 1 2 > "$AUDIT_ISSUES" || exit 1
else
  printf '[]\n' > "$AUDIT_ISSUES"
fi
BEFORE_N="$(n_creates)"
run_audit --file-issues --max 2
assert_eq "skip tests/test_greet.py open=1
skip new:tests/test-alpha.sh open=2" "$OUT" \
  "AC11 a second --file-issues run prints one skip line per open target"
assert_eq "$BEFORE_N" "$(n_creates)" "AC11 the second run files nothing for the open targets"

# The skip is per target: the groups that follow still file.
run_audit --file-issues --max 4
assert_eq "skip tests/test_greet.py open=1
skip new:tests/test-alpha.sh open=2
issue https://example.invalid/talos/issues/3 new:tests/test-uncategorized.py
issue https://example.invalid/talos/issues/4 new:tests/test-zeta.sh" "$OUT" \
  "AC11 an open target skips without stopping the other targets"
assert_not_contains "$OUT" "test_red_check.py" "AC11 --max still bounds the skipped run"

# An unparsable open-issue list is not "no open issues": the run fails closed
# and files nothing, rather than risk a duplicate cleanup (#1335 review).
printf 'not json\n' > "$AUDIT_ISSUES"
BEFORE_N="$(n_creates)"
run_audit --file-issues --max 2
assert_eq "1" "$RC" "AC10 an unparsable list-issues output exits 1"
assert_contains "$ERR" "open issues unparsable" "AC10 an unparsable list-issues output says so on stderr"
assert_eq "" "$OUT" "AC10 an unparsable list-issues output prints no issue or skip lines"
assert_eq "$BEFORE_N" "$(n_creates)" "AC10 an unparsable list-issues output files nothing"

# Empty stdout is equally unparsable: the real providers print `[]` for none.
: > "$AUDIT_ISSUES"
run_audit --file-issues --max 2
assert_eq "1" "$RC" "AC10 an empty list-issues output exits 1"
assert_contains "$ERR" "open issues unparsable" "AC10 an empty list-issues output says so on stderr"
assert_eq "$BEFORE_N" "$(n_creates)" "AC10 an empty list-issues output files nothing"

# ── AC12 usage errors file nothing ─────────────────────────────────────────────
BEFORE_N="$(n_creates)"
for bad in "--bogus" "--file-issues --max abc" "--file-issues --max -1" \
           "--file-issues --max" "--max 2" "--file-issues --max 2 extra"; do
  run_audit $bad
  assert_eq "2" "$RC" "AC12 test-audit $bad exits 2"
  assert_contains "$ERR" "Usage:" "AC12 test-audit $bad prints usage on stderr"
  assert_contains "$ERR" "test-audit" "AC12 test-audit $bad prints the test-audit usage entry"
  assert_eq "" "$OUT" "AC12 test-audit $bad prints nothing on stdout"
done
assert_eq "$BEFORE_N" "$(n_creates)" "AC12 a usage error files nothing"

# ── AC21-AC24 fold targets stay in their own directory (#1390) ─────────────────
# Two Go packages plus a third with no behaviour word, and a directory whose
# files share only words that name a kind of test.
REPOG="$SANDBOX/gopkgs"
mkdir -p "$REPOG/a/assist" "$REPOG/a/auto" "$REPOG/a/conn" "$REPOG/k" "$REPOG/z" "$REPOG/l" || exit 1
cd "$REPOG" || exit 1
git init -q -b main
git config user.email t@t.invalid
git config user.name t
for f in a/assist/collect_dbtest_test.go a/auto/stop_on_error_inventory_1770_dbtest_test.go \
         a/conn/dial_dbtest_test.go a/conn/issue_1801_dbtest_test.go \
         k/test_beta_live_e2e.py k/test_alpha_live_e2e_1901.py \
         k/test_retry.py k/test_retry_live_1902.py \
         z/zone_dbtest_test.go z/zone_test.go z/zone_edge_1770_test.go \
         z/retry.e2e.test.ts z/retry.test.ts z/retry_1771.test.ts \
         l/retry_linux_1770_test.go l/dial_darwin_1771_test.go l/poll_1772_windows_test.go; do
  printf '// fixture\n' > "$f"
done
git add -A && git commit -qm fixture || exit 1

gopkgs_audit() {  # [--groups] -> the module's output on the Go fixture
  (cd "$REPOG" && python3 -I "$SRCDIR/pipeline_test_audit.py" "$@")
}

OUT="$(gopkgs_audit)"
assert_contains "$OUT" "ticket-file a/auto/stop_on_error_inventory_1770_dbtest_test.go target=new:a/auto/" \
  "AC21 a file of the second package targets its own directory"
assert_contains "$OUT" "ticket-file a/conn/issue_1801_dbtest_test.go target=new:a/conn/" \
  "AC21 a file of the third package targets its own directory"
MIXED="$(gopkgs_audit --groups | awk -F'\t' '{ d = ""; for (i = 3; i <= NF; i++) {
  p = $i; sub(/\/[^\/]*$/, "", p); if (d != "" && p != d) print; d = p } }')"
assert_eq "" "$MIXED" "AC21 no --groups line holds files from two directories"

assert_contains "$OUT" "ticket-file a/auto/stop_on_error_inventory_1770_dbtest_test.go target=new:a/auto/stop_on_error_inventory_dbtest_test.go" \
  "AC22 with no matching file a Go file's sibling keeps its name without the ticket number"

assert_contains "$OUT" "ticket-file k/test_alpha_live_e2e_1901.py target=new:k/test_alpha_live_e2e.py" \
  "AC23 live, e2e and test match nothing, and stay in the proposed name"
assert_contains "$OUT" "ticket-file k/test_retry_live_1902.py target=k/test_retry.py" \
  "AC23 a shared behaviour word still matches"

assert_contains "$OUT" "ticket-file z/zone_edge_1770_test.go target=z/zone_test.go" \
  "AC23 on an equal match the file of the same kind of test wins over a tagged one"
assert_contains "$OUT" "ticket-file z/retry_1771.test.ts target=z/retry.test.ts" \
  "AC23 on an equal match a unit file does not fold into the e2e one"

assert_contains "$OUT" "ticket-file l/retry_linux_1770_test.go target=new:l/retry_linux_cases_test.go" \
  "AC22 dropping the ticket number adds no Go OS build constraint"
assert_contains "$OUT" "ticket-file l/dial_darwin_1771_test.go target=new:l/dial_darwin_cases_test.go" \
  "AC22 dropping glued digits adds no Go OS build constraint"
assert_contains "$OUT" "ticket-file l/poll_1772_windows_test.go target=new:l/poll_windows_test.go" \
  "AC22 a constraint the name already has is kept"

assert_contains "$OUT" "ticket-file a/conn/issue_1801_dbtest_test.go target=new:a/conn/test-uncategorized.go" \
  "AC24 a name with no behaviour word is uncategorized in its own directory, dbtest matching nothing"
printf '[]\n' > "$AUDIT_ISSUES"
: > "$STUB_DIR/create.log"
printf '0\n' > "$STUB_DIR/create.count"
REPO="$REPOG" run_audit --file-issues --max 9
assert_contains "$OUT" "new:a/conn/test-uncategorized.go" "AC24 the uncategorized group is filed"
N="$(grep -l 'target=new:a/conn/test-uncategorized.go' "$STUB_DIR"/body.* | head -1)"
N="${N##*.}"
TITLE="$(sed -n "${N}p" "$STUB_DIR/create.log" | cut -f2)"
assert_contains "$TITLE" "pick the feature file" "AC24 the title says to pick the feature file"
assert_not_contains "$TITLE" "uncategorized" "AC24 the title does not name the placeholder path"
assert_contains "$(sed -n '1p' "$STUB_DIR/body.$N")" "pick the feature file for each listed file" \
  "AC24 the first paragraph says to pick the feature file"
assert_not_contains "$(grep -v -e '^\*\*Tests:' -e '^<!-- ' "$STUB_DIR/body.$N")" "uncategorized" \
  "AC24 the placeholder path is not presented as a file to create"
assert_not_contains "$(cat "$STUB_DIR/body.$N")" "**Tests:**" \
  "AC31 the issue for an uncategorized target has no Tests line"
assert_eq "spec-check: ok" "$(bash "$SRCDIR/pipeline-criteria.sh" spec-check "$STUB_DIR/body.$N" 2>&1)" \
  "AC31 spec-check accepts the issue filed for an uncategorized target"
assert_eq '<!-- talos:test-audit target=new:a/conn/test-uncategorized.go -->' "$(tail -1 "$STUB_DIR/body.$N")" \
  "AC24 the dedup marker keeps the target"

# AC22, the other half: the sibling exists, so it is the target.
printf '// fixture\n' > "$REPOG/a/auto/stop_on_error_inventory_dbtest_test.go"
git -C "$REPOG" add -A && git -C "$REPOG" commit -qm sibling || exit 1
assert_contains "$(gopkgs_audit)" "ticket-file a/auto/stop_on_error_inventory_1770_dbtest_test.go target=a/auto/stop_on_error_inventory_dbtest_test.go" \
  "AC22 the sibling in the same directory is the target when it exists"

# ── AC32-AC33 proposed names, and Go architecture words ────────────────────────
REPON="$SANDBOX/names"
mkdir -p "$REPON/js" "$REPON/tsx" "$REPON/py" "$REPON/pys" "$REPON/x86" "$REPON/s390" "$REPON/both" "$REPON/n" || exit 1
cd "$REPON" || exit 1
git init -q -b main
git config user.email t@t.invalid
git config user.name t
for f in js/login_1234.spec.ts tsx/cart-1234.test.tsx py/test_root_101.py pys/retry_1802_test.py \
         x86/dial_386_test.go x86/dial_1771_test.go s390/dial_s390x_test.go s390/dial_1772_test.go \
         both/dial_386_1234_test.go n/dial_1234_386_test.go n/dial_1234_linux_386_test.go \
         n/dial_1234_arm64_test.go; do
  printf '// fixture\n' > "$f"
done
git add -A && git commit -qm fixture || exit 1
OUT="$(python3 -I "$SRCDIR/pipeline_test_audit.py")"

for pair in js/login_1234.spec.ts:js/login.spec.ts tsx/cart-1234.test.tsx:tsx/cart.test.tsx \
            py/test_root_101.py:py/test_root.py pys/retry_1802_test.py:pys/retry_test.py; do
  assert_contains "$OUT" "ticket-file ${pair%:*} target=new:${pair#*:}" \
    "AC32 ${pair%:*} is proposed under its own name without the ticket number"
done
assert_not_contains "$OUT" "ticket-file x86/dial_386_test.go" "AC33 dial_386_test.go is not ticket-named"
assert_not_contains "$OUT" "ticket-file s390/dial_s390x_test.go" "AC33 dial_s390x_test.go is not ticket-named"
assert_contains "$OUT" "ticket-file x86/dial_1771_test.go target=x86/dial_386_test.go" \
  "AC33 dial_386_test.go is a fold candidate"
assert_contains "$OUT" "ticket-file s390/dial_1772_test.go target=s390/dial_s390x_test.go" \
  "AC33 dial_s390x_test.go is a fold candidate"
assert_contains "$OUT" "ticket-file both/dial_386_1234_test.go " \
  "AC33 a ticket number beside an architecture word is still ticket-named"

assert_contains "$OUT" "ticket-file n/dial_1234_386_test.go target=new:n/dial_386_test.go" \
  "AC61 a 386 constraint is kept and only the ticket number goes"
assert_contains "$OUT" "ticket-file n/dial_1234_linux_386_test.go target=new:n/dial_linux_386_test.go" \
  "AC61 a linux_386 constraint is kept and only the ticket number goes"
assert_contains "$OUT" "ticket-file n/dial_1234_arm64_test.go target=new:n/dial_arm64_test.go" \
  "AC62 an arm64 file is proposed as before"

finish

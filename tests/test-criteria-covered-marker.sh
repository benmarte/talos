#!/usr/bin/env bash
# test-criteria-covered-marker.sh -- the `(covered: <test name>)` criterion kind
# (a criterion an existing test already proves: green at the head only, no red
# proof) and the two advisory `spec-usable` warnings. Each assertion label starts
# with its AC id.
#   AC2  ids prints `covered`; spec-check counts it like a test criterion
#   AC3  report / qa-run check it at head, by the test name in the marker
#   AC4  spec-usable warns on a ticket-named test file and on the (test) cap
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

BASE_DIR="$SANDBOX"
BR=feat/issue-7-greet
trap '_is_trap_owner && :; _sandbox_cleanup' EXIT
CRIT="$TALOS_ROOT/scripts/pipeline-criteria.sh"
SHA=abcdef12

# ── AC2 ids ──────────────────────────────────────────────────────────────────
S="$SANDBOX/ids.md"
cat > "$S" <<'TALOS_Vm4qJ8xHs2dK'
- [ ] AC1 keeps parsing (covered: parses a header)
- [ ] AC2 (covered: rejects (an) empty body) keeps rejecting
- [ ] AC3 adds a flag (test)
- [ ] AC4 quotes `(covered: some test)` as text (test)
- [ ] AC5 quotes `(covered: some test)` and has no other marker
TALOS_Vm4qJ8xHs2dK
assert_eq "AC1 covered
AC2 covered
AC3 test
AC4 test
AC5 test" "$(bash "$CRIT" ids "$S")" "AC2 ids: covered for a trailing or leading (covered: name), never for one inside backticks"

printf '%s\n' '- [ ] AC1 keeps the report (covered: report prints (prose) lines)' \
  '- [ ] AC2 (covered: rejects (test: a) rows) keeps rejecting' \
  '- [ ] AC3 the README (prose: how (covered: x) reads)' > "$S"
assert_eq "AC1 covered
AC2 covered
AC3 prose" "$(bash "$CRIT" ids "$S")" "AC2 ids: marker-like text inside another marker's parentheses is its text, not the kind"

SC="$SANDBOX/check.md"
printf -- '- [ ] AC1 keeps parsing (covered: parses a header)\n- [ ] AC2 the README (prose: wording)\n' > "$SC"
assert_eq "spec-check: refused tests-line-missing: 1 test criteria and no usable Tests: line (put the test paths on the Tests: line or in a bullet list right under it)" "$(bash "$CRIT" spec-check "$SC")" "AC2 spec-check: only a covered criterion and no Tests: line is refused tests-line-missing"
printf -- '- [ ] AC1 keeps parsing (covered: parses a header)\n\n**Tests:** `tests/test-keep.sh`\n' > "$SC"
assert_eq "spec-check: ok" "$(bash "$CRIT" spec-check "$SC")" "AC2 spec-check: a covered criterion with a Tests: line is ok"

# ── AC3 report ───────────────────────────────────────────────────────────────
SP="$SANDBOX/report-spec.md"
printf -- '- [ ] AC1 keeps parsing (covered: parses a header)\n' > "$SP"
out_of() {  # $1=red-output $2=head-output ; sets OUT, RC
  printf '%s' "$1" > "$SANDBOX/red.out"; printf '%s' "$2" > "$SANDBOX/head.out"
  OUT="$(bash "$CRIT" report --spec "$SP" --red "$SANDBOX/red.out" --head "$SANDBOX/head.out" --red-sha "$SHA" 2>&1)"; RC=$?
}
OKL='  ok  parses a header
'
FAILL='FAIL  parses a header
'
out_of "$FAILL" "$OKL"
assert_eq "AC1 PASS covered green@head" "$OUT" "AC65 report: a Talos ok line for the named test is PASS covered, whatever red says"
assert_eq "0" "$RC" "AC3 report: exit 0"
out_of "$OKL" "$OKL"
assert_eq "AC1 PASS covered green@head" "$OUT" "AC3 report: green at red is neither vacuous nor a guard"
out_of "" '  ok  parses a header with a colon
'
assert_eq "AC1 PASS covered green@head" "$OUT" "AC3 report: a label starting with the name and a space matches"
out_of "$OKL" "$FAILL"
assert_eq "AC1 FAIL covered head=fail" "$OUT" "AC3 report: the named test failing at head is FAIL covered"
assert_eq "1" "$RC" "AC3 report: fail at head exits 1"
out_of "$OKL" '  ok  parses a headerless file
        ok  parses a header
'
assert_eq "AC1 FAIL covered head=missing" "$OUT" "AC3 report: a longer word or a line quoted in a diagnostic is not the named test"
assert_eq "1" "$RC" "AC3 report: missing at head exits 1"

printf -- '- [ ] AC1 a new flag (test)\n- [ ] AC2 old behaviour (test)\n- [ ] AC3 keeps parsing (covered: parses a header)\n' > "$SP"
out_of 'FAIL  AC1 a new flag
  ok  AC2 old behaviour
  ok  parses a header
' '  ok  AC1 a new flag
  ok  AC2 old behaviour
  ok  parses a header
'
assert_contains "$OUT" "AC2 guard green@head" "AC3 report: a covered criterion beside red-then-green leaves the guard rule as it was"
printf -- '- [ ] AC1 old behaviour (test)\n- [ ] AC2 keeps parsing (covered: parses a header)\n' > "$SP"
out_of '  ok  AC1 old behaviour
FAIL  parses a header
' '  ok  AC1 old behaviour
  ok  parses a header
'
assert_contains "$OUT" "AC1 FAIL vacuous" "AC3 report: a covered criterion red at red does not count as red-then-green"

# ── AC1..AC3 Go verbose result lines resolve a covered name (#1334) ─────────
printf -- '- [ ] AC1 keeps parsing (covered: TestFoo)\n' > "$SP"
out_of "" '--- PASS: TestFoo (0.01s)
'
assert_eq "AC1 PASS covered green@head" "$OUT" "AC1 report: a Go PASS result line resolves the covered name"
assert_eq "0" "$RC" "AC1 report: a Go PASS result line exits 0"
out_of "" '--- PASS: TestFooBar (0.01s)
'
assert_eq "AC1 FAIL covered head=missing" "$OUT" "AC1 report: a longer Go test name is not the covered name"
assert_eq "1" "$RC" "AC1 report: a longer Go test name exits 1"

printf -- '- [ ] AC2 keeps parsing (covered: TestFoo)\n' > "$SP"
out_of "" '--- FAIL: TestFoo (0.01s)
'
assert_eq "AC2 FAIL covered head=fail" "$OUT" "AC65 report: a Go FAIL result line fails the covered name"
assert_eq "1" "$RC" "AC2 report: a Go FAIL result line exits 1"
out_of "" '--- SKIP: TestFoo (0.00s)
'
assert_eq "AC2 FAIL covered head=missing" "$OUT" "AC2 report: a Go SKIP result line is neither pass nor fail"
assert_eq "1" "$RC" "AC2 report: a Go SKIP result line exits 1"

printf -- '- [ ] AC3 keeps parsing (covered: TestParent/sub)\n' > "$SP"
out_of "" '    --- PASS: TestParent/sub (0.00s)
'
assert_eq "AC3 PASS covered green@head" "$OUT" "AC3 report: an indented Go subtest line resolves the whole path"
printf -- '- [ ] AC3 keeps parsing (covered: sub)\n' > "$SP"
out_of "" '    --- PASS: TestParent/sub (0.00s)
'
assert_eq "AC3 FAIL covered head=missing" "$OUT" "AC3 report: the last path segment alone is not the subtest"
assert_eq "1" "$RC" "AC3 report: the last path segment alone exits 1"

# ── AC61..AC64 lists of names, Vitest and Jest result lines (#1400) ─────────
covered() {  # $1=marker text ; $2=head output -> the report line, AC1 dropped
  printf -- '- [ ] AC1 keeps it (covered: %s)\n' "$1" > "$SP"
  out_of "" "$2"
  printf '%s rc=%s\n' "${OUT#AC1 }" "$RC"
}
assert_eq "PASS covered green@head rc=0
FAIL covered head=fail (TestB) rc=1
FAIL covered head=missing (TestB) rc=1
FAIL covered head=fail (TestC) rc=1" "$(
  covered 'TestA, TestB' '--- PASS: TestA (0.00s)
--- PASS: TestB (0.00s)
'
  covered '`TestA`, `TestB`' '--- PASS: TestA (0.00s)
--- FAIL: TestB (0.00s)
'
  covered 'TestA, TestB' '--- PASS: TestA (0.00s)
'
  covered 'TestA, TestB, TestC' '  ok  TestA
FAIL  TestC
')" "AC61 report: a comma-separated list passes only when every name passes, and a FAIL names the one"

assert_eq "PASS covered green@head rc=0
FAIL covered head=fail rc=1" "$(
  covered 'rejects a, b and c' '  ok  rejects a, b and c
'
  covered 'rejects a, b and c' 'FAIL  rejects a, b and c
  ok  rejects a
  ok  b and c
')" "AC62 report: the whole marker text is tried as one name before it is split"

V=' ✓ src/b.test.tsx > Button — refetches after a run > AC5 dry run 12ms
'
assert_eq "PASS covered green@head rc=0
PASS covered green@head rc=0
PASS covered green@head rc=0
PASS covered green@head rc=0
FAIL covered head=fail rc=1
FAIL covered head=fail rc=1
PASS covered green@head rc=0" "$(
  covered 'Button — refetches after a run' "$V"
  covered 'Button — refetches after a run > AC5 dry run' "$V"
  covered 'adds numbers' '    ✓ adds numbers (5 ms)
'
  covered 'adds numbers' '  √ adds numbers (1.2 s)
'
  covered 'Button' '   × src/b.test.tsx > Button > renders 1.20s
'
  covered 'adds numbers' '    ✕ adds numbers
'
  covered 'times out after 500ms' ' ✓ a.test.ts > times out after 500ms
'
)" "AC63 report: Vitest and Jest result lines match whole segments, duration ignored"

assert_eq "FAIL covered head=fail rc=1
FAIL covered head=missing rc=1
FAIL covered head=missing rc=1
PASS covered green@head rc=0
FAIL covered head=missing rc=1" "$(
  covered 'Button' ' ✓ b.test.tsx > Button > renders 1ms
 × b.test.tsx > Button > clicks 2ms
'
  covered 'refetches' "$V"
  covered 'adds numbers' ' ↓ b.test.ts > adds numbers
 □ b.test.ts > adds numbers
    ○ skipped adds numbers
    ✎ todo adds numbers
'
  covered 'Button' ' ✓ b.test.tsx > Button > renders 1ms
 ↓ b.test.tsx > Button > clicks
'
  covered 'waits' ' ✓ a.test.ts > waits 2.5s
'
)" "AC64 report: every matching line must pass; part of a segment and skipped or todo lines are no result"

PW='  ✓  1 [chromium] › e2e/a.spec.ts:201:1 › opens the fleet view (15.1s)
'
assert_eq "PASS covered green@head rc=0
PASS covered green@head rc=0
FAIL covered head=missing rc=1" "$(
  covered 'opens the fleet view' "$PW"
  covered 'Fleet › opens the fleet view' '  ✓  2 [chromium] › e2e/a.spec.ts:9:3 › Fleet › opens the fleet view (350ms)
'
  covered 'opens the fleet' "$PW"
)" "AC71 report: Playwright list lines match whole segments"

assert_eq "FAIL covered head=fail rc=1
FAIL covered head=fail rc=1" "$(
  covered 'saves a profile' '  ✘  3 [chromium] › e2e/a.spec.ts:40:1 › saves a profile (2.0s)
'
  covered 'saves a profile' '  ✘  3 [chromium] › e2e/a.spec.ts:40:1 › saves a profile (2.0s)
  ✓  4 [chromium] › e2e/a.spec.ts:40:1 › saves a profile (retry #1) (1.0s)
'
)" "AC72 report: a Playwright fail line fails the name, even with a passing retry"

assert_eq "PASS covered green@head rc=0
PASS covered green@head rc=0
PASS covered green@head rc=0
PASS covered green@head rc=0
PASS covered green@head rc=0
PASS covered green@head rc=0" "$(
  covered 'syncs' '  ✓  1 a.spec.ts:1:1 › syncs (1.2m)
'
  covered 'syncs' '  ✓  1 a.spec.ts:1:1 › syncs (retry #1)
'
  covered 'syncs' '  ✓  1 a.spec.ts:1:1 › syncs (4.1s) (retry #1)
'
  covered 'syncs' '  ✓  1 a.spec.ts:1:1 › syncs (retry #1) (4.1s)
'
  covered 'waits (1.2m)' '  ✓  1 a.spec.ts:1:1 › waits (1.2m)
'
  covered 'survives (retry #1)' '  ✓  1 a.spec.ts:1:1 › survives (retry #1) (2.0s)
'
)" "AC73 report: minutes durations and retry suffixes are ignored, and kept when part of the title"

assert_eq "PASS covered green@head rc=0
PASS covered green@head rc=0" "$(
  covered 'adds numbers' ' ✓ a.test.ts > adds numbers 12ms
'
  covered 'TestA, adds numbers' '--- PASS: TestA (0.00s)
  ok  adds numbers
'
)" "AC74 report: Vitest, Go, ok labels and comma lists read as before"

# ── AC3 qa-run on a stub repo (as tests/test-criteria-same-715.sh) ───────────
write_test() {  # $1=path $2=green|red -- the pre-existing case "greet prints hello"
  {
    printf '#!/usr/bin/env bash\n'
    if [ "$2" = green ]; then printf 'printf "  ok  greet prints hello\\n"; exit 0\n'
    else printf 'printf "FAIL  greet prints hello\\n"; exit 1\n'; fi
  } > "$1"
}
new_repo() {  # $1=head state, $2=state at the red commit: green|red
  cd "$BASE_DIR" || exit 1
  rm -rf "${BASE_DIR:?}"/* "${BASE_DIR:?}"/.git "${BASE_DIR:?}"/.talos
  git init -q -b main
  git remote add origin git@github.com:acme/widget.git
  git config user.email t@t.invalid
  git config user.name t
  mkdir scripts tests
  cp "$TALOS_ROOT"/scripts/* scripts/
  cp "$TALOS_ROOT/tests/run-tests.sh" tests/run-tests.sh
  cat > scripts/pipeline-vcs.sh <<'TALOS_Gx9rT3bNw6fL'
#!/usr/bin/env bash
case "$1" in
  view-issue)
    python3 -I -c 'import json, sys
print(json.dumps({"title": "t", "body": "issue body", "labels": [],
                  "comments": [{"body": open(sys.argv[1]).read()}]}))' "$QA_SPEC_FILE" ;;
  pr-mergeable) echo MERGEABLE ;;
  checkout-pr) : ;;
  batch-members) : ;;
  *) echo "stub pipeline-vcs: unexpected verb: $*" >&2; exit 99 ;;
esac
TALOS_Gx9rT3bNw6fL
  printf 'base\n' > README.md
  git add -A
  git commit -q -m "base"
  git update-ref refs/remotes/origin/main HEAD
  git checkout -q -b "$BR"
  write_test tests/test-greet.sh "$2"
  git add tests
  git commit -q -m "test(#7): greet (first commit)"
  write_test tests/test-greet.sh "$1"
  printf 'done\n' > feature.txt
  git add -A
  git commit -q -m "feat(#7): greet"
  export QA_SPEC_FILE="$BASE_DIR/.git/qa-spec.md"
}
spec() {  # $@ = the checklist lines and any Tests: line
  printf '**PM spec:** greeting\n\n**Acceptance criteria**\n' > "$QA_SPEC_FILE"
  printf '%s\n' "$@" >> "$QA_SPEC_FILE"
}
qa_run() { OUT="$(bash scripts/pipeline-criteria.sh qa-run 7 9 2>&1)"; RC=$?; }

new_repo green green
spec '- [ ] AC1 greet keeps printing hello (covered: greet prints hello)' '' '**Tests:** `tests/test-greet.sh`'
qa_run
assert_eq "0" "$RC" "AC3 qa-run: a covered criterion green at red and at head exits 0"
assert_contains "$OUT" "AC1 PASS covered green@head" "AC3 qa-run: prints the PASS covered line"

new_repo red green
spec '- [ ] AC1 greet keeps printing hello (covered: greet prints hello)' '' '**Tests:** `tests/test-greet.sh`'
qa_run
assert_eq "1" "$RC" "AC3 qa-run: a covered test red at head exits 1"
assert_contains "$OUT" "AC1 FAIL covered head=fail" "AC3 qa-run: prints the FAIL covered line"

# ── AC4 spec-usable warnings ─────────────────────────────────────────────────
new_repo green green
usable() { OUT="$(bash scripts/pipeline-criteria.sh spec-usable 7 2>&1)"; RC=$?; }
TICKET_W='spec-usable: warning ticket-named-test-file tests/test-greet-7.sh (name it by behaviour, or give a New file: reason line)'
CAP_W='spec-usable: warning test-cap 4 (test) criteria, more than 3 and no Test cap: reason line'
four=('- [ ] AC1 a (test)' '- [ ] AC2 b (test)' '- [ ] AC3 c (test)' '- [ ] AC4 d (test)')

spec '- [ ] AC1 greet prints hello (test)' '' '**Tests:** `tests/test-greet-7.sh`, `tests/test-greet-70.sh`, `tests/v17/test-greet.sh`'
usable
assert_eq "$TICKET_W
spec-usable: ok" "$OUT" "AC4 spec-usable: only the path whose file name holds the issue number as a whole digit run warns"
assert_eq "0" "$RC" "AC4 spec-usable: a warning keeps exit 0"

spec '- [ ] AC1 greet prints hello (test)' '' '**Tests:** `tests/test-greet-7.sh`' '**New file:** a new package'
usable
assert_eq "spec-usable: ok" "$OUT" "AC4 spec-usable: a New file: reason line silences the ticket-name warning"
spec '- [ ] AC1 greet prints hello (test)' '' '**Tests:** `tests/test-greet-7.sh`' '**New file:**'
usable
assert_contains "$OUT" "$TICKET_W" "AC4 spec-usable: a New file: line with no text is no reason"

spec "${four[@]}" '' '**Tests:** `tests/test-greet.sh`'
usable
assert_eq "$CAP_W
spec-usable: ok" "$OUT" "AC4 spec-usable: more than 3 (test) criteria and no reason warns"
assert_eq "0" "$RC" "AC4 spec-usable: the cap warning keeps exit 0"
spec "${four[@]}" '' '**Tests:** `tests/test-greet.sh`' 'Test cap: four separate attacks'
usable
assert_eq "spec-usable: ok" "$OUT" "AC4 spec-usable: a Test cap: reason line silences the cap warning"
spec '- [ ] AC1 a (test)' '- [ ] AC2 b (test)' '- [ ] AC3 c (test)' '- [ ] AC4 d (same)' '- [ ] AC5 e (covered: greet prints hello)' '- [ ] AC6 f (prose: wording)' '' '**Tests:** `tests/test-greet.sh`'
usable
assert_eq "spec-usable: ok" "$OUT" "AC4 spec-usable: same, covered and prose criteria do not count toward the cap"

spec "${four[@]}"
usable
assert_eq "spec-usable: BLOCKED spec: 4 test criteria and no Tests: line" "$OUT" "AC4 spec-usable: a blocked spec prints no warning"

spec '- [ ] AC1 greet keeps printing hello (covered: greet prints hello)'
usable
assert_eq "spec-usable: BLOCKED spec: 1 test criteria and no Tests: line" "$OUT" "AC2 spec-usable: a covered criterion with no Tests: line is blocked, as a test one is"

# ── AC3 a covered PASS line is no failure in a QA verdict ────────────────────
# A FAIL naming only an unverified prose criterion is refused (#1095), also when
# it copies the covered line `report` prints.
use_stubs
printf -- '- [ ] AC1 keeps parsing (covered: parses a header)\n' > "$SP"
out_of "" "$OKL"
printf '{"vcs": {"provider": "github"}}' > "$BASE_DIR/cfg.json"
printf '[]' > "$BASE_DIR/cs.json"
printf '%s\n' "$OUT" 'AC2 prose unverified (no browser)' |
  PIPELINE_CONFIG="$BASE_DIR/cfg.json" STUB_COMMENT_STORE="$BASE_DIR/cs.json" STUB_CURRENT_USER=bot \
  STUB_PR_HEAD_SHA=aabb1122ccdd3344eeff556677889900aabb1122 \
  bash "$TALOS_ROOT/scripts/pipeline-vcs.sh" post-verdict 9 qa --fail --issue 7 --body-file - >/dev/null 2>"$BASE_DIR/pv.err"; RC=$?
assert_eq "1" "$RC" "AC3 post-verdict: a FAIL with only a covered PASS line and unverified prose is refused"
assert_contains "$(cat "$BASE_DIR/pv.err")" "the body names no failure" "AC3 post-verdict: it is refused because the covered PASS line is no failure"

finish

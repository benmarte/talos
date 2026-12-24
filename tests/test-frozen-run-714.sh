#!/usr/bin/env bash
# test-frozen-run-714.sh -- the frozen run of `qa-run` (#714): the red commit's
# version of each changed Tests: file, run against the head code, so a fix round
# cannot weaken a test after the red proof. Each assertion label starts with its
# AC id.
#   AC1  report --frozen: red, green, frozen green     AC6  qa-run: changed file, frozen green
#   AC2  report --frozen: frozen red is weakened       AC7  qa-run: unchanged file, no frozen run
#   AC3  report --frozen on a (same) criterion         AC8  qa-run --ack-changed
#   AC4  report without --frozen is as before          AC9  qa-run leaves the tree as the head
#   AC5  qa-run: a weakened test is a FAIL verdict     AC10 qa-run with no red commit, no frozen run
#   AC61 only older cases fail in the frozen run: PASS with a note
#   AC62 a criterion with no frozen result, or none in the files, is still FAIL
#   AC63 a criterion failing in the frozen run is still weakened
#   AC64 a `›` covered name with no result is found by its last segment
#   AC65 fewer runner result lines for a covered name than at red is a FAIL
#   AC75 a Vitest file passing whole owes no omitted covered lines
#   AC76 a Vitest file passing whole may list none of a covered name's lines
#   AC77 a still-failing Vitest file listing fewer covered lines is still a FAIL
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

BASE_DIR="$SANDBOX"
BR=feat/issue-7-greet
trap '_is_trap_owner && :; _sandbox_cleanup' EXIT
CRIT="$TALOS_ROOT/scripts/pipeline-criteria.sh"
SHA=abcdef12

# ── AC1-AC4 report ───────────────────────────────────────────────────────────
SP="$SANDBOX/report-spec.md"
cat > "$SP" <<'TALOS_Jt4mQz8vNc2R'
- [ ] AC1 greet prints hello (test)
- [ ] AC2 greet keeps its flag (same: refactor)
- [ ] AC3 the README names it (prose: wording)
TALOS_Jt4mQz8vNc2R
OKL='  ok  AC1 greet prints hello
  ok  AC2 greet keeps its flag
'
FAILL='FAIL  AC1 greet prints hello
FAIL  AC2 greet keeps its flag
'
MIXED='FAIL  AC1 greet prints hello
  ok  AC2 greet keeps its flag
'
rep() {  # $1=red $2=head $3=frozen (omitted: no --frozen) ; sets OUT, RC
  printf '%s' "$1" > "$SANDBOX/red.out"; printf '%s' "$2" > "$SANDBOX/head.out"
  if [ $# -ge 3 ]; then
    printf '%s' "$3" > "$SANDBOX/frozen.out"
    OUT="$(bash "$CRIT" report --spec "$SP" --red "$SANDBOX/red.out" --head "$SANDBOX/head.out" --red-sha "$SHA" --frozen "$SANDBOX/frozen.out" 2>&1)"; RC=$?
  else
    OUT="$(bash "$CRIT" report --spec "$SP" --red "$SANDBOX/red.out" --head "$SANDBOX/head.out" --red-sha "$SHA" 2>&1)"; RC=$?
  fi
}

rep "$MIXED" "$OKL" "$OKL"
assert_contains "$OUT" "AC1 red@abcdef12 green@head frozen@head" "AC1 report --frozen: red at red, green at head and in frozen prints the frozen@head column"
assert_not_contains "$OUT" "weakened" "AC1 report --frozen: a green frozen run is not weakened"
assert_eq "0" "$RC" "AC1 report --frozen: exit 0"

rep "$FAILL" "$OKL" "$FAILL"
assert_contains "$OUT" "AC1 FAIL weakened (red-commit test fails at head)" "AC2 report --frozen: green at head and red in frozen is FAIL weakened"
assert_eq "1" "$RC" "AC2 report --frozen: weakened exits 1"
rep "$FAILL" "$FAILL" "$FAILL"
assert_contains "$OUT" "AC1 FAIL head=fail red=fail" "AC2 report --frozen: an existing FAIL (head=fail) wins over weakened"
rep "$OKL" "$OKL" "$FAILL"
assert_contains "$OUT" "AC1 FAIL vacuous (green at red@abcdef12)" "AC2 report --frozen: an existing FAIL (vacuous) wins over weakened"
rep "$MIXED" "$OKL" "FAIL  AC1 greet prints hello
"
assert_contains "$OUT" "AC1 FAIL weakened (red-commit test fails at head)" "AC2 report --frozen: the failing id alone is weakened"
assert_contains "$OUT" "AC2 PASS same red@abcdef12 green@head
" "AC2 report --frozen: an id absent from the frozen output gets no frozen column"

rep "$MIXED" "$OKL" "$OKL"
assert_contains "$OUT" "AC2 PASS same red@abcdef12 green@head frozen@head" "AC3 report --frozen: a (same) criterion with frozen green prints PASS same ... frozen@head"
rep "$MIXED" "$OKL" "$FAILL"
assert_contains "$OUT" "AC2 FAIL weakened (red-commit test fails at head)" "AC3 report --frozen: a (same) criterion with frozen red prints the FAIL weakened line"
assert_eq "1" "$RC" "AC3 report --frozen: a (same) criterion with frozen red exits 1"

rep "$MIXED" "$OKL"
assert_eq "AC1 red@abcdef12 green@head
AC2 PASS same red@abcdef12 green@head
AC3 prose hand-checked" "$OUT" "AC4 report without --frozen: test, same and prose lines are as before"
assert_eq "0" "$RC" "AC4 report without --frozen: exit 0"
rep "$OKL" "$FAILL"
assert_eq "AC1 FAIL head=fail red=pass
AC2 FAIL same red=pass head=fail
AC3 prose hand-checked" "$OUT" "AC4 report without --frozen: the FAIL lines are as before"
rep "" "$OKL"
assert_eq "AC1 green@head (red: missing)
AC2 PASS same green@head (red: missing)
AC3 prose hand-checked" "$OUT" "AC4 report without --frozen: the red-missing lines are as before"
rep "$OKL" "$OKL"
assert_eq "AC1 FAIL vacuous (green at red@abcdef12)
AC2 PASS same red@abcdef12 green@head
AC3 prose hand-checked" "$OUT" "AC4 report without --frozen: the vacuous line is as before"

# ── AC5-AC10 on a stub repo (as tests/test-criteria-same-715.sh) ─────────────
write_test() {  # $1=path $2=check|tight|weak
  {
    printf '#!/usr/bin/env bash\n'
    case "$2" in
      weak) printf 'printf "  ok  AC1 greet prints hello\\n"; exit 0\n' ;;
      *) printf 'if grep -q hello feature.txt 2>/dev/null; then printf "  ok  AC1 greet prints hello\\n"; exit 0; fi\n'
         printf 'printf "FAIL  AC1 greet prints hello\\n"; exit 1\n' ;;
    esac
    [ "$2" != tight ] || printf '# asserts the greeting too\n'
  } > "$1"
}
new_repo() {  # $1=test at the red commit, $2=test at the head, $3=feature.txt, $4=nontest: the red commit also touches README.md
  cd "$BASE_DIR" || exit 1
  rm -rf "${BASE_DIR:?}"/* "${BASE_DIR:?}"/.git "${BASE_DIR:?}"/.talos
  git init -q -b main
  git remote add origin git@github.com:acme/widget.git
  git config user.email t@t.invalid
  git config user.name t
  mkdir scripts tests
  cp "$TALOS_ROOT"/scripts/* scripts/
  cp "$TALOS_ROOT/tests/run-tests.sh" tests/run-tests.sh
  cat > scripts/pipeline-vcs.sh <<'TALOS_Bv7sKe3yLm9Q'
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
TALOS_Bv7sKe3yLm9Q
  printf 'base\n' > README.md
  git add -A
  git commit -q -m "base"
  git update-ref refs/remotes/origin/main HEAD
  git checkout -q -b "$BR"
  write_test tests/test-greet.sh "$1"
  [ "${4:-}" != nontest ] || printf 'more\n' >> README.md
  git add -A
  git commit -q -m "test(#7): AC1 greet (red first)"
  RED8="$(git rev-parse HEAD | cut -c1-8)"
  write_test tests/test-greet.sh "$2"
  printf '%s\n' "$3" > feature.txt
  git add -A
  git commit -q -m "feat(#7): greet"
  export QA_SPEC_FILE="$BASE_DIR/.git/qa-spec.md"
}
spec() {  # $@ = the checklist lines and any Tests: line
  printf '**PM spec:** greeting\n\n**Acceptance criteria**\n' > "$QA_SPEC_FILE"
  printf '%s\n' "$@" >> "$QA_SPEC_FILE"
}
qa_run() { OUT="$(bash scripts/pipeline-criteria.sh qa-run 7 9 "$@" 2>&1)"; RC=$?; }
TL='**Tests:** `tests/test-greet.sh`'

# AC5: the fix round weakened the test (head passes, the red version fails at head)
new_repo check weak done
spec '- [ ] AC1 greet prints hello (test)' '' "$TL"
qa_run
assert_contains "$OUT" "AC1 FAIL weakened (red-commit test fails at head)" "AC5 qa-run: a test weakened after the red commit prints the weakened line"
assert_contains "$OUT" "note: frozen run: tests/test-greet.sh differs from red commit $RED8" "AC5 qa-run: the note names the changed file and the red commit"
assert_contains "$OUT" "qa-run: verdict FAIL" "AC5 qa-run: the verdict is FAIL"
assert_eq "1" "$RC" "AC5 qa-run: exit 1"
assert_contains "$OUT" "frozen run failures" "AC5 qa-run: the frozen run's own failure lines are printed"

# AC6: changed after the red commit, the red version still passes at the head
new_repo check tight hello
spec '- [ ] AC1 greet prints hello (test)' '- [ ] AC2 the README names it (prose: wording)' '' "$TL"
qa_run
assert_contains "$OUT" "AC1 red@$RED8 green@head frozen@head" "AC6 qa-run: a changed file whose red version passes at head prints frozen@head"
assert_contains "$OUT" "note: frozen run: tests/test-greet.sh differs from red commit $RED8" "AC6 qa-run: the note names the changed file"
assert_contains "$OUT" "qa-run: verdict PASS (1 test criteria green, 1 prose to hand-check)" "AC6 qa-run: the verdict is PASS"
assert_eq "0" "$RC" "AC6 qa-run: exit 0"
# AC9 on the same repo
assert_eq "" "$(git status --porcelain --untracked-files=no)" "AC9 qa-run: the tracked tree is clean after a frozen run"
assert_eq "$(git show HEAD:tests/test-greet.sh)" "$(cat tests/test-greet.sh)" "AC9 qa-run: the Tests file equals the head's after a frozen run"
assert_eq "$BR" "$(git symbolic-ref -q --short HEAD)" "AC9 qa-run: the checkout is back on the branch"

# AC7: no Tests file changed since the red commit
new_repo check check hello
spec '- [ ] AC1 greet prints hello (test)' '' "$TL"
qa_run
assert_contains "$OUT" "AC1 red@$RED8 green@head" "AC7 qa-run: an unchanged file keeps the red@<sha8> green@head line"
assert_not_contains "$OUT" "frozen@head" "AC7 qa-run: an unchanged file adds no frozen@head column"
assert_not_contains "$OUT" "frozen run" "AC7 qa-run: an unchanged file adds no frozen run note"
assert_contains "$OUT" "qa-run: verdict PASS (1 test criteria green, 0 prose to hand-check)" "AC7 qa-run: the verdict is as today"
assert_eq "0" "$RC" "AC7 qa-run: exit 0"

# AC8: --ack-changed
new_repo check weak done
spec '- [ ] AC1 greet prints hello (test)' '' "$TL"
qa_run --ack-changed "fixed a wrong assertion"
assert_contains "$OUT" "AC1 weakened-ack (red-commit test fails at head; changed on purpose: fixed a wrong assertion)" "AC8 qa-run --ack-changed: the weakened criterion prints the weakened-ack line"
assert_contains "$OUT" "frozen run failures" "AC8 qa-run --ack-changed: the frozen failure is still printed"
assert_contains "$OUT" "qa-run: verdict PASS" "AC8 qa-run --ack-changed: the verdict is PASS"
assert_eq "0" "$(grep -cE '^AC[0-9]+ FAIL ' <<<"$OUT")" "AC8 qa-run --ack-changed: no criterion line is FAIL"
assert_eq "0" "$RC" "AC8 qa-run --ack-changed: exit 0"
assert_eq "" "$(git status --porcelain --untracked-files=no)" "AC9 qa-run --ack-changed: the tracked tree is clean"
qa_run --ack-changed ""
assert_eq "2" "$RC" "AC8 qa-run --ack-changed with an empty reason exits 2"
assert_contains "$OUT" "Usage:" "AC8 qa-run --ack-changed with an empty reason prints usage"
qa_run --ack-changed "$(printf 'a\tb')"
assert_eq "2" "$RC" "AC8 qa-run --ack-changed with a tab exits 2"
qa_run --ack-changed "$(printf 'a\nAC9 FAIL forged\nb')"
assert_eq "2" "$RC" "AC8 qa-run --ack-changed with an embedded newline exits 2"
qa_run --ack-changed "$(printf 'caf\303\251')"
assert_eq "2" "$RC" "AC8 qa-run --ack-changed with a non-ASCII character exits 2"
qa_run --ack-changed "$(printf 'a%.0s' $(seq 1 201))"
assert_eq "2" "$RC" "AC8 qa-run --ack-changed over 200 characters exits 2"
qa_run --ack-changed
assert_eq "2" "$RC" "AC8 qa-run --ack-changed with no value exits 2"

# AC10: the red commit is not tests-only: the fallback red tree (#1153) already
# holds the head's tests, so nothing is frozen; the weakened head test is vacuous
new_repo check weak done nontest
spec '- [ ] AC1 greet prints hello (test)' '' "$TL"
MB8="$(git rev-parse origin/main | cut -c1-8)"
qa_run
assert_contains "$OUT" "red proof from $MB8+tests" "AC10 qa-run: the fallback red proof is noted"
assert_not_contains "$OUT" "frozen" "AC10 qa-run: no frozen run, no frozen column, no frozen note"
assert_contains "$OUT" "AC1 FAIL vacuous (green at red@$MB8+tests)" "AC10 qa-run: the head test is vacuous on the fallback tree"
assert_contains "$OUT" "qa-run: verdict FAIL" "AC10 qa-run: the verdict is FAIL"
assert_eq "1" "$RC" "AC10 qa-run: exit 1"

# ── AC61-AC63 older cases beside the criteria in one changed file (#1411) ─────
# write_cases $1=path $2=mode. Every mode but `new` also holds older cases the fix
# has to change: they need `legacy` in feature.txt, which the head code drops.
#   old    both criteria report, then two older cases fail
#   new    the head's version: the older cases pass
#   silent once the code is there, exit 2 before any result (a compile error)
#   part   AC1 reports, then exit 2 before AC2
#   both   AC2 needs `legacy` too and fails beside an older case
#   half   both ids report, then exit 2 before AC1's second assertion
#   halfold  as half, with an older case failing before the stop
#   halfweak  as half, with an extra AC1 failure before the stop
#   big    as part with an older case failing first, and 200 KB of code after AC2
LONG="$(printf 'x%.0s' $(seq 1 300))"
write_cases() {
  {
    printf '#!/usr/bin/env bash\nrc=0\n'
    printf 'has() { grep -q "$1" feature.txt 2>/dev/null; }\n'
    [ "$2" != silent ] || printf '! has hello || has legacy || exit 2\n'
    printf 'if has hello; then echo "  ok  AC1 greet prints hello"; else echo "FAIL  AC1 greet prints hello"; rc=1; fi\n'
    [ "$2" != halfweak ] || printf 'if has legacy; then echo "  ok  AC1 legacy"; else echo "FAIL  AC1 legacy"; rc=1; fi\n'
    [ "$2" != part ] || printf '! has hello || has legacy || exit 2\n'
    [ "$2" != big ] || printf 'has legacy || { echo "FAIL  greet reads the old config"; rc=1; }\n! has hello || has legacy || exit 2\n'
    case "$2" in
      both) printf 'if has legacy; then echo "  ok  AC2 greet keeps its flag"; else echo "FAIL  AC2 greet keeps its flag"; rc=1; fi\n' ;;
      *) printf 'if has hello; then echo "  ok  AC2 greet keeps its flag"; else echo "FAIL  AC2 greet keeps its flag"; rc=1; fi\n' ;;
    esac
    [ "$2" != halfold ] || printf 'has legacy || { echo "FAIL  greet reads the old config"; rc=1; }\n'
    case "$2" in
      half|halfold|halfweak)
        printf '! has hello || has legacy || exit 2\n'
        printf 'if has hello; then echo "  ok  AC1 greet ends its line"; else echo "FAIL  AC1 greet ends its line"; rc=1; fi\n' ;;
    esac
    if [ "$2" = new ]; then
      printf 'echo "  ok  greet reads the old config"\n'
    else
      printf 'has legacy || { echo "FAIL  greet reads the old config"; echo "FAIL  greet %s"; rc=1; }\n' "$LONG"
    fi
    printf 'exit $rc\n'
    [ "$2" != big ] || awk 'BEGIN { for (i = 0; i < 4000; i++) print ": pad-pad-pad-pad-pad-pad-pad-pad-pad-pad-pad" }'
  } > "$1"
}
two_spec() { spec '- [ ] AC1 greet prints hello (test)' '- [ ] AC2 greet keeps its flag (test)' '' "$TL"; }
covered_spec() { spec '- [ ] AC1 greet prints hello (test)' '- [ ] AC2 keeps the flag (covered: AC2 greet keeps its flag)' '' "$TL"; }
list_spec() { spec '- [ ] AC1 greet prints hello (test)' '- [ ] AC2 keeps the flag (covered: AC1 greet prints hello, AC2 greet keeps its flag)' '' "$TL"; }
from_base() {  # a fresh repo with the branch back on the base, for its own commits
  new_repo check check hello
  git checkout -q -B "$BR" origin/main
}
commit_all() { git add -A; git commit -q -m "$1"; }
cases_repo() {  # $1=mode at the red commit, $2=mode at the head
  from_base
  write_cases tests/test-greet.sh "$1"
  commit_all "test(#7): AC1 AC2 (red first)"
  RED8="$(git rev-parse HEAD | cut -c1-8)"
  write_cases tests/test-greet.sh "$2"
  printf 'hello\n' > feature.txt
  commit_all "feat(#7): greet"
}

cases_repo old new; two_spec; qa_run
assert_contains "$OUT" "AC1 red@$RED8 green@head frozen@head" "AC61 qa-run: a criterion green in the frozen run keeps its frozen@head column"
assert_contains "$OUT" "note: frozen run: exited 1 with every criterion passing; older cases that failed" "AC61 qa-run: a note says older cases failed"
assert_contains "$OUT" "
  greet reads the old config
" "AC61 qa-run: the note names the older case"
assert_contains "$OUT" "
  greet ${LONG:0:194}
" "AC61 qa-run: a long case name is cut to 200 characters"
assert_contains "$OUT" "qa-run: verdict PASS (2 test criteria green, 0 prose to hand-check)" "AC61 qa-run: the verdict is PASS"
assert_eq "0" "$RC" "AC61 qa-run: exit 0"
assert_eq "" "$(git status --porcelain --untracked-files=no)" "AC61 qa-run: the tracked tree is clean"

cases_repo silent new; two_spec; qa_run
assert_contains "$OUT" "qa-run: verdict FAIL frozen run exited 1" "AC62 qa-run: no result for any criterion (a compile error) is a FAIL"
assert_not_contains "$OUT" "older cases that failed" "AC62 qa-run: a run that did not finish gets no older-cases note"
assert_eq "1" "$RC" "AC62 qa-run: exit 1"
qa_run --ack-changed "changed on purpose"
assert_contains "$OUT" "qa-run: verdict FAIL frozen run exited 1" "AC62 qa-run --ack-changed does not pass a run with no results"
cases_repo part new; two_spec; qa_run
assert_contains "$OUT" "qa-run: verdict FAIL frozen run exited 1" "AC62 qa-run: a crash after AC1 and before AC2 is a FAIL"

# One result for an id is not every result it has: the run stops between two.
cases_repo half new; two_spec; qa_run
assert_contains "$OUT" "qa-run: verdict FAIL frozen run exited 1" "AC62 qa-run: a stop with no failed case named is a FAIL"
assert_eq "1" "$RC" "AC62 qa-run: a silent stop exits 1"
cases_repo halfold new; two_spec; qa_run
assert_contains "$OUT" "qa-run: verdict FAIL frozen run exited 1" "AC62 qa-run: fewer results for AC1 than at red is a FAIL"
assert_eq "1" "$RC" "AC62 qa-run: fewer results than at red exits 1"
cases_repo halfweak new; two_spec; qa_run --ack-changed "legacy was removed"
assert_contains "$OUT" "AC1 weakened-ack" "QA acknowledges the reported AC1 failure"
assert_contains "$OUT" "qa-run: verdict FAIL frozen run exited 1" "Acknowledging AC1 cannot excuse its missing last assertion"
assert_eq "1" "$RC" "Incomplete acknowledged proof exits 1"

# The red count is the changed files' own: an unchanged file's AC1 is not owed.
from_base
write_cases tests/test-greet.sh old
printf '#!/usr/bin/env bash\nif grep -q hello feature.txt 2>/dev/null; then echo "  ok  AC1 more"; else echo "FAIL  AC1 more"; exit 1; fi\n' > tests/test-more.sh
commit_all "test(#7): AC1 AC2 (red first)"
write_cases tests/test-greet.sh new
printf 'hello\n' > feature.txt
commit_all "feat(#7): greet"
spec '- [ ] AC1 greet prints hello (test)' '- [ ] AC2 greet keeps its flag (test)' '' '**Tests:** `tests/test-greet.sh` `tests/test-more.sh`'
qa_run
assert_contains "$OUT" "qa-run: verdict PASS" "AC61 qa-run: an unchanged file's results are not owed by the frozen run"

# GNU grep stops at its first match when stdout is /dev/null, so a writer piped
# into it dies of SIGPIPE; this grep does the same on every host.
REAL_GREP="$(command -v grep)"
GNUGREP="$(safe_mktemp_dir "${TMPDIR:-/tmp}/talos-gnugrep.XXXXXX")" || exit 1
printf '#!/usr/bin/env bash\n[ /dev/stdout -ef /dev/null ] && exec %q -q "$@"\nexec %q "$@"\n' "$REAL_GREP" "$REAL_GREP" > "$GNUGREP/grep"
chmod +x "$GNUGREP/grep"
OLD_PATH="$PATH"
for how in two_spec covered_spec list_spec; do
  cases_repo big new; "$how"
  PATH="$GNUGREP:$OLD_PATH"; qa_run; PATH="$OLD_PATH"
  assert_contains "$OUT" "qa-run: verdict FAIL frozen run exited 1" "AC62 qa-run ($how):a long frozen file still names the criterion with no result"
done
rm -rf "${GNUGREP:?}"

# The only changed file holds no criterion's label.
from_base
printf '#!/usr/bin/env bash\ngrep -q legacy feature.txt 2>/dev/null || { echo "FAIL  greet reads the old config"; exit 1; }\n' > tests/test-old.sh
commit_all "older test"
git update-ref refs/remotes/origin/main HEAD
write_test tests/test-greet.sh check
printf '# changed\n' >> tests/test-old.sh
commit_all "test(#7): AC1 greet (red first)"
printf 'echo "  ok  greet reads the config"\n' > tests/test-old.sh
printf 'hello\n' > feature.txt
commit_all "feat(#7): greet"
spec '- [ ] AC1 greet prints hello (test)' '' '**Tests:** `tests/test-greet.sh` `tests/test-old.sh`'
qa_run
assert_contains "$OUT" "note: frozen run: tests/test-old.sh differs" "AC62 qa-run: only the older file is frozen"
assert_contains "$OUT" "qa-run: verdict FAIL frozen run exited 1" "AC62 qa-run: no criterion in the changed files is a FAIL"
assert_eq "1" "$RC" "AC62 qa-run: no criterion in the changed files exits 1"

cases_repo both new; two_spec; qa_run
assert_contains "$OUT" "AC2 FAIL weakened (red-commit test fails at head)" "AC63 qa-run: a criterion failing beside older cases is still weakened"
assert_contains "$OUT" "qa-run: verdict FAIL 1 test criteria FAIL" "AC63 qa-run: the verdict is FAIL"
assert_not_contains "$OUT" "with every criterion passing" "AC63 qa-run: no older-cases note"

# A guard or covered criterion loosened after the red commit: the red version
# fails at the head.
loose_repo() {  # $1=always|crash (crash: the red version stops before AC2)
  from_base
  printf 'legacy\n' > feature.txt
  commit_all "legacy flag"
  git update-ref refs/remotes/origin/main HEAD
  { printf '#!/usr/bin/env bash\nrc=0\nhas() { grep -q "$1" feature.txt 2>/dev/null; }\n'
    printf 'if has hello; then echo "  ok  AC1 greet prints hello"; else echo "FAIL  AC1 greet prints hello"; rc=1; fi\n'
    [ "$1" != crash ] || printf 'has legacy || exit 2\n'
    printf 'if has legacy; then echo "  ok  AC2 greet keeps its flag"; else echo "FAIL  AC2 greet keeps its flag"; rc=1; fi\n'
    printf 'exit $rc\n'; } > tests/test-greet.sh
  commit_all "test(#7): AC1 (red first)"
  { printf '#!/usr/bin/env bash\n'
    printf 'echo "  ok  AC1 greet prints hello"\necho "  ok  AC2 greet keeps its flag"\n'; } > tests/test-greet.sh
  printf 'hello\n' > feature.txt
  commit_all "feat(#7): greet"
}
loose_repo always; two_spec; qa_run
assert_contains "$OUT" "AC2 FAIL weakened (red-commit test fails at head)" "AC63 qa-run: a loosened guard criterion is weakened"
assert_not_contains "$OUT" "with every criterion passing" "AC63 qa-run: a loosened guard is no older case"
assert_eq "1" "$RC" "AC63 qa-run: a loosened guard exits 1"
qa_run --ack-changed "the flag is gone on purpose"
assert_contains "$OUT" "AC2 weakened-ack" "AC63 qa-run --ack-changed: a loosened guard is weakened-ack"
assert_eq "0" "$RC" "AC63 qa-run --ack-changed: a loosened guard passes with a reason"

loose_repo always; covered_spec; qa_run
assert_contains "$OUT" "AC2 FAIL weakened (red-commit test fails at head)" "AC63 qa-run: a loosened covered test is weakened"
assert_eq "1" "$RC" "AC63 qa-run: a loosened covered test exits 1"
loose_repo crash; covered_spec; qa_run
assert_contains "$OUT" "qa-run: verdict FAIL frozen run exited 1" "AC62 qa-run: a crash before a covered test is a FAIL"
# A marker that lists names is judged name by name (#1400).
cases_repo old new; list_spec; qa_run
assert_contains "$OUT" "qa-run: verdict PASS" "AC61 qa-run: every listed name passing beside older cases is PASS"
loose_repo always; list_spec; qa_run
assert_contains "$OUT" "AC2 FAIL weakened (red-commit test fails at head)" "AC63 qa-run: one loosened name of a list is weakened"

# A label that is part of an identifier (TestAC2_...) is a label too.
ident_test() {  # $1=path $2=old|new|crash $3=how AC1 is labelled: quoted|ident
  { printf '#!/usr/bin/env bash\nrc=0\nhas() { grep -q "$1" feature.txt 2>/dev/null; }\n'
    [ "$3" != quoted ] || printf ': "AC1 greets"\n'
    printf 'TestAC1_greets() { if has hello; then echo "--- PASS: TestAC1_greets (0.00s)"; else echo "--- FAIL: TestAC1_greets (0.00s)"; rc=1; fi; }\n'
    printf 'TestAC2_keeps() { if has hello; then echo "--- PASS: TestAC2_keeps (0.00s)"; else echo "--- FAIL: TestAC2_keeps (0.00s)"; rc=1; fi; }\n'
    printf 'TestAC1_greets\n'
    # An older case fails, then a stop at red and head alike: AC2 has no result
    # anywhere, so only its name in the source says the file holds it.
    [ "$2" != crash ] || printf 'has legacy || { echo "--- FAIL: TestOldConfig (0.00s)"; exit 2; }\n'
    printf 'TestAC2_keeps\n'
    [ "$2" = new ] || printf 'has legacy || { echo "--- FAIL: TestOldConfig (0.00s)"; rc=1; }\n'
    printf 'exit $rc\n'; } > "$1"
}
ident_repo() {  # $1=mode at the red commit, $2=how AC1 is labelled
  from_base
  printf '%s' '{"verify":{"targeted_commands":[{"match":"tests/*_test.go","run":"bash {file}","pass":"--- PASS: TestAC{n}_","fail":"--- FAIL: TestAC{n}_"}]}}' > talos.pipeline.json
  commit_all "config"
  git update-ref refs/remotes/origin/main HEAD
  ident_test tests/greet_test.go "$1" "$2"
  commit_all "test(#7): AC1 AC2 (red first)"
  ident_test tests/greet_test.go new "$2"
  printf 'hello\n' > feature.txt
  commit_all "feat(#7): greet"
  spec '- [ ] AC1 greet prints hello (test)' '- [ ] AC2 greet keeps its flag (test)' '' '**Tests:** `tests/greet_test.go`'
}
ident_repo crash quoted; qa_run
assert_contains "$OUT" "qa-run: verdict FAIL frozen run exited 2" "AC62 qa-run: a crash before a TestAC2_ case is a FAIL"
qa_run --ack-changed "old configuration removed"
assert_contains "$OUT" "
  TestOldConfig
" "An incomplete Go run shows the failed case for diagnosis"
assert_contains "$OUT" "qa-run: verdict FAIL frozen run exited 2" "A named Go failure cannot excuse missing AC2"
assert_eq "1" "$RC" "Incomplete Go proof exits 1"
ident_repo old ident; qa_run
assert_contains "$OUT" "
  TestOldConfig
" "AC61 qa-run: identifier labels only, the older case is named"
assert_contains "$OUT" "qa-run: verdict PASS" "AC61 qa-run: identifier labels only, every criterion passing is PASS"

# The same rule on results read through verify.targeted_commands (Go and Vitest).
go_test() {  # $1=path $2=old|new
  {
    printf '#!/usr/bin/env bash\n# t.Run(`AC1 greet prints hello`, ...)\nrc=0\n'
    printf 'has() { grep -q "$1" feature.txt 2>/dev/null; }\n'
    printf 'if has hello; then echo "    --- PASS: TestGreet/AC1_greet (0.00s)"; else echo "    --- FAIL: TestGreet/AC1_greet (0.00s)"; rc=1; fi\n'
    if [ "$2" = old ]; then
      printf 'has legacy || { echo "    --- FAIL: TestGreet/reads_old_config (0.00s)"; echo "   × greet > reads old flags 3ms"; echo "  ✕ greet reads jest flags (3 ms)"; printf "FAIL\\texample.com/greet\\t0.1s\\n"; rc=1; }\n'
    fi
    printf 'exit $rc\n'
  } > "$1"
}
go_repo() {  # $1=the feature the head code holds
  from_base
  printf '%s' '{"verify":{"targeted_commands":[{"match":"tests/*_test.go","run":"bash {file}","pass":"--- PASS: [^ ]*/AC{n}_","fail":"--- FAIL: [^ ]*/AC{n}_"}]}}' > talos.pipeline.json
  commit_all "config"
  git update-ref refs/remotes/origin/main HEAD
  go_test tests/greet_test.go old
  commit_all "test(#7): AC1 greet (red first)"
  go_test tests/greet_test.go new
  printf '%s\n' "$1" > feature.txt
  commit_all "feat(#7): greet"
  spec '- [ ] AC1 greet prints hello (test)' '' '**Tests:** `tests/greet_test.go`'
}
go_repo hello; qa_run
assert_contains "$OUT" "
  TestGreet/reads_old_config
" "AC61 targeted_commands: the note names a Go case"
assert_contains "$OUT" "
  greet > reads old flags 3ms
" "AC61 targeted_commands: the note names a Vitest case"
assert_contains "$OUT" "
  greet reads jest flags (3 ms)
" "AC61 targeted_commands: the note names a Jest case"
assert_not_contains "$OUT" "  example.com/greet" "AC61 targeted_commands: Go's package line is no case"
assert_contains "$OUT" "qa-run: verdict PASS" "AC61 targeted_commands: the verdict is PASS"
go_repo nothing; qa_run
assert_contains "$OUT" "AC1 FAIL" "AC63 targeted_commands: a criterion failing at head stays a FAIL"
assert_eq "1" "$RC" "AC63 targeted_commands: exit 1"

# pytest's short summary lines (#1709), read through verify.targeted_commands.
py_test() {  # $1=path $2=the lines the red version adds beside AC1's; empty: the head's version
  { printf '#!/usr/bin/env bash\nrc=0\nhas() { grep -q "$1" feature.txt 2>/dev/null; }\n'
    if [ -z "$2" ]; then
      printf 'echo "PASSED tests/x.py::test_AC1_greets"\n'
    else
      printf 'if has hello; then echo "PASSED tests/x.py::test_AC1_greets"; else echo "FAILED tests/x.py::test_AC1_greets - assert False"; rc=1; fi\n'
      printf "has legacy || { rc=1; cat <<'END'\n%s\nEND\n}\n" "$2"
    fi
    printf 'exit $rc\n'; } > "$1"
}
py_run() {  # $1=the feature the head code holds $2=the red version's added lines
  from_base
  printf '%s' '{"verify":{"targeted_commands":[{"match":"tests/*_test.py","run":"bash {file}","pass":"^PASSED [^ ]*::test_AC{n}_","fail":"^FAILED [^ ]*::test_AC{n}_"}]}}' > talos.pipeline.json
  commit_all "config"
  git update-ref refs/remotes/origin/main HEAD
  py_test tests/greet_test.py "$2"
  commit_all "test(#7): AC1 greet (red first)"
  RED8="$(git rev-parse HEAD | cut -c1-8)"
  py_test tests/greet_test.py ""
  printf '%s\n' "$1" > feature.txt
  commit_all "feat(#7): greet"
  spec '- [ ] AC1 greet prints hello (test)' '' '**Tests:** `tests/greet_test.py`'
  qa_run
}
OLD_PY='FAILED tests/x.py::test_reads_old_config - OSError: disk full
FAILED tests/x.py::TestOld::test_reads_old_flag'
py_run hello "$OLD_PY"
assert_contains "$OUT" "qa-run: verdict PASS" "AC81 pytest: only older cases failing in the frozen run is PASS"
assert_contains "$OUT" "older cases that failed" "AC81 pytest: a note says older cases failed"
assert_contains "$OUT" "
  tests/x.py::test_reads_old_config
" "AC81 pytest: an older case is listed as its node id, without the message"
assert_contains "$OUT" "
  tests/x.py::TestOld::test_reads_old_flag
" "AC81 pytest: an older case with no message is listed"
py_run done "$OLD_PY"
assert_contains "$OUT" "AC1 FAIL weakened (red-commit test fails at head)" "AC82 pytest: a criterion's own FAILED line is still weakened"
assert_contains "$OUT" "qa-run: verdict FAIL" "AC82 pytest: the verdict is FAIL"
assert_not_contains "$OUT" "older cases that failed" "AC82 pytest: no older-cases note"
py_run hello 'FAILED (failures=1)'
assert_contains "$OUT" "qa-run: verdict FAIL frozen run exited 1" "AC83 unittest: a FAILED line with no node id names no case"
py_run hello 'ERROR tests/x.py::test_reads_old_config - OSError: disk full'
assert_contains "$OUT" "qa-run: verdict FAIL frozen run exited 1" "AC83 pytest: an ERROR line names no failed case"
py_run hello "$OLD_PY
ERROR tests/x.py::test_AC1_greets - teardown failed"
assert_contains "$OUT" "qa-run: verdict FAIL frozen run exited 1" "mixed pytest PASSED, ERROR and older FAILED is not a pass"
assert_not_contains "$OUT" "older cases that failed" "an unrelated failure cannot explain away an error"

# A covered name as a runner prints it (a Vitest ` > ` path, a Go path) is
# seldom literal in the source: a result at red says the frozen files hold it.
path_repo() {  # $1=head (the old version reaches the covered line at red) | both (never); $2=the line that prints it
  from_base
  { printf '#!/usr/bin/env bash\nrc=0\nhas() { grep -q "$1" feature.txt 2>/dev/null; }\n'
    printf 'if has hello; then echo "  ok  AC1 greet prints hello"; else echo "FAIL  AC1 greet prints hello"; rc=1; fi\n'
    printf 'has legacy || { echo "FAIL  greet reads the old config"; rc=1; }\n'
    case "$1" in
      head) printf '! has hello || has legacy || exit 2\n' ;;
      both) printf 'has legacy || exit 2\n' ;;
    esac
    printf '%s\nexit $rc\n' "$2"; } > tests/test-greet.sh
  commit_all "test(#7): AC1 (red first)"
  printf '#!/usr/bin/env bash\necho "  ok  AC1 greet prints hello"\n%s\n' "$2" > tests/test-greet.sh
  printf 'hello\n' > feature.txt
  commit_all "feat(#7): greet"
}
cov_spec() { spec '- [ ] AC1 greet prints hello (test)' "- [ ] AC2 an older test (covered: $1)" '' "$TL"; }
stops() {  # $1=covered marker $2=label
  cov_spec "$1"; qa_run
  assert_contains "$OUT" "qa-run: verdict FAIL frozen run exited 1" "$2"
}
# The name is assembled by printf, so no search of the source can find it.
path_repo head "printf ' ✓ session > exp%s 1ms\\n' ires"
stops 'session > expires' "AC62 qa-run: a Vitest path with a result at red only is owed by the frozen run"
stops 'AC1 greet prints hello, session > expires' "AC62 qa-run: a listed Vitest path with no frozen result is a FAIL"
# No result at red either: the last segment of the path is searched for.
path_repo both "printf ' ✓ session > %s 1ms\\n' expires"
stops 'session > expires' "AC62 qa-run: a Vitest path with no result anywhere is found by its last segment"
path_repo both "printf -- '--- PASS: TestSession/%s (0.00s)\\n' \"\$(echo 'keeps old flag' | tr ' ' _)\""
stops 'TestSession/keeps_old_flag' "AC62 qa-run: a Go path with no result anywhere is found by its subtest name"
path_repo both "name='redirects to /'; printf ' ✓ routes > %s 1ms\\n' \"\$name\""
stops 'routes > redirects to /' "AC62 qa-run: a name that ends in a slash is still searched for"
path_repo both "name=opens; printf ' ✓ greet › Fleet › %s 1ms\\n' \"\$name\""
stops 'greet › Fleet › opens' "AC64 qa-run: a Playwright path with no result anywhere is found by its last segment"

# Two result lines at red, one in the frozen run: it stopped between them.
from_base
line='echo "  ✓ greet › Fleet › opens (5ms)"'
{ printf '#!/usr/bin/env bash\nrc=0\nhas() { grep -q "$1" feature.txt 2>/dev/null; }\n'
  printf 'if has hello; then echo "  ok  AC1 greet prints hello"; else echo "FAIL  AC1 greet prints hello"; rc=1; fi\n'
  printf 'has legacy || { echo "FAIL  greet reads the old config"; rc=1; }\n'
  printf '%s\n! has hello || has legacy || exit 2\n%s\nexit $rc\n' "$line" "$line"; } > tests/test-greet.sh
commit_all "test(#7): AC1 (red first)"
printf '#!/usr/bin/env bash\necho "  ok  AC1 greet prints hello"\n%s\n%s\n' "$line" "$line" > tests/test-greet.sh
printf 'hello\n' > feature.txt
commit_all "feat(#7): greet"
stops 'greet › Fleet › opens' "AC65 qa-run: fewer Playwright result lines than at red is a FAIL"

# Playwright's retry lines are attempts of one test, not further results.
from_base
cat > tests/test-greet.sh <<'TALOS_Vn3kPq8wRz5T'
#!/usr/bin/env bash
rc=0
has() { grep -q "$1" feature.txt 2>/dev/null; }
t="greet › Fleet › opens"
if has hello; then echo "  ok  AC1 greet prints hello"; echo "  ✓ $t (5ms)"
else
  echo "FAIL  AC1 greet prints hello"; rc=1
  for r in "" " (retry #1)" " (retry #2)"; do echo "  ✘ $t$r (5ms)"; done
fi
has legacy || { echo "FAIL  greet reads the old config"; rc=1; }
exit $rc
TALOS_Vn3kPq8wRz5T
commit_all "test(#7): AC1 (red first)"
printf '#!/usr/bin/env bash\necho "  ok  AC1 greet prints hello"\necho "  ✓ greet › Fleet › opens (5ms)"\n' > tests/test-greet.sh
printf 'hello\n' > feature.txt
commit_all "feat(#7): greet"
spec '- [ ] AC1 greet prints hello (test)' '- [ ] AC2 opens (covered: greet › Fleet › opens)' '' "$TL"; qa_run
assert_contains "$OUT" "qa-run: verdict PASS" "AC65 qa-run: Playwright retry lines at red are not owed by the frozen run"

# A covered describe block matches every test under it: its retry lines are
# attempts of one test, not further results.
from_base
cat > tests/test-greet.sh <<'TALOS_X7mQ2vR9pL4wZk'
#!/usr/bin/env bash
rc=0
has() { grep -q "$1" feature.txt 2>/dev/null; }
if has hello; then
  echo "  ok  AC1 greet prints hello"
  echo "  ✓ greet › Fleet › opens (5ms)"
  echo "  ✓ greet › Fleet › closes (5ms)"
else
  echo "FAIL  AC1 greet prints hello"; rc=1
  for r in "" " (retry #1)" " (retry #2)"; do echo "  ✘ greet › Fleet › opens$r (5ms)"; done
  echo "  ✓ greet › Fleet › closes (5ms)"
fi
has legacy || { echo "FAIL  greet reads the old config"; exit 2; }
exit $rc
TALOS_X7mQ2vR9pL4wZk
commit_all "test(#7): AC1 (red first)"
printf '#!/usr/bin/env bash\necho "  ok  AC1 greet prints hello"\necho "  ✓ greet › Fleet › opens (5ms)"\necho "  ✓ greet › Fleet › closes (5ms)"\n' > tests/test-greet.sh
printf 'hello\n' > feature.txt
commit_all "feat(#7): greet"
spec '- [ ] AC1 greet prints hello (test)' '- [ ] AC2 opens (covered: greet › Fleet)' '' "$TL"; qa_run
assert_contains "$OUT" "qa-run: verdict PASS" "AC65 qa-run: Playwright retry lines in a covered describe block are not owed by the frozen run"

# Vitest lists every test of a failing file but, for a file passing whole, only
# its header and its slow tests: the omitted lines are not owed (#1487).
vitest_repo() {  # $1=slow|none (the file passes whole) | stop (it still fails, then the run stops)
  from_base
  { printf '#!/usr/bin/env bash\nmode=%s\n' "$1"; cat <<'TALOS_Hc6rWm2kYt9QpB'
rc=0
has() { grep -q "$1" feature.txt 2>/dev/null; }
if has hello; then echo "  ok  AC1 greet prints hello"; else echo "FAIL  AC1 greet prints hello"; rc=1; fi
if ! has hello; then
  echo " ❯ src/fleet.test.ts (3 tests | 3 failed) 12ms"
  for t in opens closes docks; do echo "   × Fleet > $t 4ms"; done
elif [ "$mode" = stop ]; then
  echo " ❯ src/fleet.test.ts (4 tests | 1 failed) 12ms"; echo "   ✓ Fleet > opens 2ms"; echo "   × Old > reads legacy 3ms"; exit 1
else
  echo " ✓ src/fleet.test.ts (3 tests) 412ms"
  [ "$mode" = none ] || echo "   ✓ Fleet > opens 310ms"
fi
has legacy || { echo " ❯ src/old.test.ts (1 test | 1 failed) 3ms"; echo "   × Old > reads legacy 3ms"; rc=1; }
exit $rc
TALOS_Hc6rWm2kYt9QpB
  } > tests/test-greet.sh
  commit_all "test(#7): AC1 (red first)"
  printf '#!/usr/bin/env bash\necho "  ok  AC1 greet prints hello"\necho " ✓ src/fleet.test.ts (3 tests) 9ms"\necho "   ✓ Fleet > opens 310ms"\n' > tests/test-greet.sh
  printf 'hello\n' > feature.txt
  commit_all "feat(#7): greet"
  spec '- [ ] AC1 greet prints hello (test)' '- [ ] AC2 the fleet (covered: Fleet)' '' "$TL"; qa_run
}
vitest_repo slow
assert_contains "$OUT" "qa-run: verdict PASS" "AC75 qa-run: a Vitest file passing whole owes no omitted covered lines"
assert_contains "$OUT" "older cases that failed" "AC75 qa-run: the older case in another file is a note"
assert_not_contains "$OUT" "frozen run exited" "AC75 qa-run: a finished Vitest run is not read as stopped"
vitest_repo none
assert_contains "$OUT" "qa-run: verdict PASS" "AC76 qa-run: a Vitest file passing whole may list none of a covered name's lines"
assert_not_contains "$OUT" "frozen run exited" "AC76 qa-run: no covered line under a whole-passing file is no stop"
vitest_repo stop
assert_contains "$OUT" "qa-run: verdict FAIL frozen run exited 1" "AC77 qa-run: a still-failing Vitest file listing fewer covered lines than at red is a FAIL"
# Retry lines alone at red, under no Vitest file, and a frozen run that crashes
# before the name: no Vitest file vouches for it, so it is still a stop.
from_base
cat > tests/test-greet.sh <<'TALOS_Rk4vNw8qYm2pXt'
#!/usr/bin/env bash
has() { grep -q "$1" feature.txt 2>/dev/null; }
if has hello; then echo "  ok  AC1 greet prints hello"
else echo "FAIL  AC1 greet prints hello"; echo "  ✘ greet › Fleet › opens (retry #1) (5ms)"; fi
has legacy || echo "FAIL  greet reads the old config"
exit 1
TALOS_Rk4vNw8qYm2pXt
commit_all "test(#7): AC1 (red first)"
printf '#!/usr/bin/env bash\necho "  ok  AC1 greet prints hello"\necho "  ✓ greet › Fleet › opens (5ms)"\n' > tests/test-greet.sh
printf 'hello\n' > feature.txt
commit_all "feat(#7): greet"
spec '- [ ] AC1 greet prints hello (test)' '- [ ] AC2 opens (covered: greet › Fleet › opens)' '' "$TL"; qa_run
assert_contains "$OUT" "qa-run: verdict FAIL frozen run exited 1" "AC77 qa-run: retry lines alone at red with a crashed frozen run are a FAIL"

# The last segment is matched as a word: \`validConfig\` is not the test \`valid\`,
# which lives in a file the PR did not change.
from_base
printf '#!/usr/bin/env bash\necho "%s"\n' '--- PASS: TestConfig/valid (0.00s)' > tests/test-config.sh
write_cases tests/test-greet.sh old
printf 'validConfig=1\n' >> tests/test-greet.sh
commit_all "test(#7): AC1 AC2 (red first)"
write_cases tests/test-greet.sh new
printf 'hello\n' > feature.txt
commit_all "feat(#7): greet"
spec '- [ ] AC1 greet prints hello (test)' '- [ ] AC2 greet keeps its flag (test)' \
  '- [ ] AC3 the config is read (covered: TestConfig/valid)' '' '**Tests:** `tests/test-greet.sh` `tests/test-config.sh`'
qa_run
assert_contains "$OUT" "qa-run: verdict PASS" "AC61 qa-run: a covered name inside a longer word of a changed file is not owed"

# An ack reason that says "FAIL weakened" is no weakened line: the stop before
# AC1 still fails. AC1's label is assembled, so only its red result can say so.
from_base
{ printf '#!/usr/bin/env bash\nrc=0\nhas() { grep -q "$1" feature.txt 2>/dev/null; }\n'
  printf 'if has legacy; then echo "  ok  AC2 greet keeps its flag"; else echo "FAIL  AC2 greet keeps its flag"; rc=1; fi\n'
  printf '! has hello || has legacy || exit 2\n'
  printf 'if has hello; then m="  ok "; else m="FAIL "; rc=1; fi; printf "%%s AC%%s greet prints hello\\n" "$m" 1\n'
  printf 'exit $rc\n'; } > tests/test-greet.sh
commit_all "test(#7): AC1 AC2 (red first)"
printf '#!/usr/bin/env bash\necho "  ok  AC1 greet prints hello"\necho "  ok  AC2 greet keeps its flag"\n' > tests/test-greet.sh
printf 'hello\n' > feature.txt
commit_all "feat(#7): greet"
two_spec; qa_run --ack-changed "no FAIL weakened here"
assert_contains "$OUT" "AC2 weakened-ack" "AC62 qa-run --ack-changed: the changed criterion is acked"
assert_contains "$OUT" "qa-run: verdict FAIL frozen run exited 1" "AC62 qa-run --ack-changed: an ack reason does not hide a stop before AC1"

finish

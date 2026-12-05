#!/usr/bin/env bash
# The fallback red tree (#1153): when the first commit after the merge-base is no
# usable red commit (it also holds code, or it is the only commit), `qa-run` and
# `red-check` run the Tests files on the merge-base plus the head's test-path
# files, labelled `<mb8>+tests`. Each case builds a throwaway repo: a base with a
# function, a PR branch that changes it, a stub pipeline-vcs.sh.
# Each assertion label starts with its AC id.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

REPO="$SANDBOX/repo"
BR=feat/issue-7-greet
export QA_SPEC_FILE="$SANDBOX/qa-spec.md"

# new_repo -- main holds lib/greet.sh (says hi) and the runner; leaves the repo
# on $BR with nothing committed yet.
new_repo() {
  cd "$SANDBOX" || exit 1
  rm -rf "${REPO:?}"
  mkdir -p "$REPO/scripts" "$REPO/tests" "$REPO/lib"
  cd "$REPO" || exit 1
  git init -q -b main
  git remote add origin git@github.com:acme/widget.git
  git config user.email t@t.invalid
  git config user.name t
  cp "$TALOS_ROOT"/scripts/* scripts/
  cat > tests/run-tests.sh <<'TALOS_q7Lm2Xc9Vd4R'
#!/usr/bin/env bash
rc=0
while [ $# -gt 0 ]; do
  case "$1" in --for) bash "$2" || rc=1; shift 2 ;; *) shift ;; esac
done
exit "$rc"
TALOS_q7Lm2Xc9Vd4R
  cat > scripts/pipeline-vcs.sh <<'TALOS_w3Hk8Rt5Ny1B'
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
TALOS_w3Hk8Rt5Ny1B
  printf 'greet() { echo hi; }\n' > lib/greet.sh
  git add -A
  git commit -q -m base
  git update-ref refs/remotes/origin/main HEAD
  MB8="$(git rev-parse HEAD | cut -c1-8)"
  git checkout -q -b "$BR"
}
# label_test FILE ID CONDITION [SETUP] -- a test printing `ok  ID` when CONDITION
# holds, else `FAIL  ID`; SETUP runs first (a source that may fail).
label_test() {
  {
    printf '#!/usr/bin/env bash\n. lib/greet.sh\n%s\n' "${4:-:}"
    printf 'if %s; then printf "  ok  %s label\\n"; exit 0; fi\n' "$3" "$2"
    printf 'printf "FAIL  %s label\\n"\nexit 1\n' "$2"
  } > "$1"
}
HELLO='[ "$(greet)" = hello ]'
change_code() { printf 'greet() { echo hello; }\n' > lib/greet.sh; }
commit() { git add -A; git commit -q -m "$1"; }
second_commit() { printf 'done\n' > feature.txt; commit "docs(#7): note"; }
# mixed ID CONDITION -- the first commit holds code and test; a second follows.
mixed() {
  new_repo
  change_code; label_test tests/test-greet.sh "$1" "$2"; commit "feat(#7): greet"
  FIRST8="$(git rev-parse HEAD | cut -c1-8)"
  second_commit
  spec "$1"
}
spec() {  # $1 = the one (test) criterion id; $2 = its kind marker
  printf '**PM spec:** greeting\n\n**Acceptance criteria**\n- [ ] %s greet says hello (%s)\n\n**Tests:** `tests/test-greet.sh`\n' \
    "$1" "${2:-test}" > "$QA_SPEC_FILE"
}
qa_run() { OUT="$(bash scripts/pipeline-criteria.sh qa-run 7 9 2>&1)"; RC=$?; }
rc_run() { OUT="$(bash scripts/pipeline-criteria.sh red-check 7 2>/dev/null)"; RC=$?; }
state() {
  printf '%s|%s|%s|%s' "$(git rev-parse HEAD)" "$(git symbolic-ref -q HEAD)" \
    "$(git status --porcelain)" "$(git worktree list | wc -l | tr -d ' ')"
}

# ── AC1 a mixed first commit: the proof comes from the merge-base plus tests ──
mixed AC1 "$HELLO"
qa_run
assert_contains "$OUT" "note: red commit $FIRST8 is not tests-only (lib/greet.sh); red proof from $MB8+tests" "AC1 the note names why and the fallback tree"
assert_contains "$OUT" "AC1 red@$MB8+tests green@head" "AC1 a test that fails on the base code is red on the fallback tree, green at head"
assert_contains "$OUT" "qa-run: verdict PASS" "AC1 the verdict is PASS"
assert_eq "0" "$RC" "AC1 qa-run exits 0"

# ── AC2 the test also passes on the base code: vacuous ────────────────────────
mixed AC2 'type greet >/dev/null'
qa_run
assert_contains "$OUT" "AC2 FAIL vacuous (green at red@$MB8+tests)" "AC2 a test green on the fallback tree is FAIL vacuous"
assert_eq "1" "$RC" "AC2 qa-run exits 1"

# ── AC4 red-check on the same fixture checks kinds on the fallback tree ───────
rc_run
assert_eq "kind-mismatch AC2 want=same
red-check: MISMATCH 1" "$OUT" "AC4 red-check prints the kind-mismatch from the fallback tree, not skipped"
assert_eq "1" "$RC" "AC4 red-check exits 1"

# ── AC3 a single commit after the merge-base ──────────────────────────────────
new_repo
change_code; label_test tests/test-greet.sh AC3 "$HELLO"; commit "feat(#7): greet"
spec AC3
qa_run
assert_contains "$OUT" "note: no red commit found after the merge-base with main; red proof from $MB8+tests" "AC3 a single mixed commit is noted and uses the fallback tree"
assert_contains "$OUT" "AC3 red@$MB8+tests green@head" "AC3 the criterion is red on the fallback tree, green at head"
assert_eq "0" "$RC" "AC3 qa-run exits 0"
spec AC3 'same: kept'
rc_run
assert_eq "kind-mismatch AC3 want=test
red-check: MISMATCH 1" "$OUT" "AC3 red-check takes the same fallback proof for a single commit"

# ── AC5 a helper the PR adds under a test path is copied into the tree ────────
new_repo
change_code
mkdir -p tests/helpers
printf 'want() { echo hello; }\n' > 'tests/helpers/[fx].sh'
label_test tests/test-greet.sh AC5 '[ "$(greet)" = "$(want)" ]' '. "tests/helpers/[fx].sh" || exit 2'
commit "feat(#7): greet"
second_commit
spec AC5
qa_run
assert_contains "$OUT" "AC5 red@$MB8+tests green@head" "AC5 the added test helper is in the fallback tree: red there, not missing"
assert_eq "0" "$RC" "AC5 qa-run exits 0"

# ── AC6 a test that cannot build on the base code is missing, not a failure ──
new_repo
change_code
printf 'added() { :; }\n' > lib/added.sh
label_test tests/test-greet.sh AC6 added '. lib/added.sh || exit 2'
commit "feat(#7): greet"
second_commit
spec AC6
qa_run
assert_contains "$OUT" "red proof from $MB8+tests" "AC6 the fallback run was taken"
assert_contains "$OUT" "AC6 green@head (red: missing)" "AC6 no per-id output on the base code is the red: missing note"
assert_eq "0" "$RC" "AC6 qa-run does not exit 1 for that line"

# ── AC7 the caller's checkout is as it was ────────────────────────────────────
mixed AC1 "$HELLO"
printf 'mine\n' > untracked.txt
before="$(state)"
qa_run
assert_contains "$OUT" "AC1 red@$MB8+tests green@head" "AC7 qa-run took the fallback proof"
assert_eq "$before" "$(state)" "AC7 qa-run leaves HEAD, branch, status and worktrees as before"
spec AC1 'same: kept'
rc_run
assert_contains "$OUT" "kind-mismatch AC1 want=test" "AC7 red-check took the fallback proof"
assert_eq "$before" "$(state)" "AC7 red-check leaves HEAD, branch, status and worktrees as before"

# ── AC8 a tests-only red commit keeps today's proof and line format ───────────
new_repo
label_test tests/test-greet.sh AC8 "$HELLO"; commit "test(#7): red first"
RED8="$(git rev-parse HEAD | cut -c1-8)"
change_code; commit "feat(#7): greet"
spec AC8
qa_run
assert_contains "$OUT" "AC8 red@$RED8 green@head" "AC8 a tests-only red commit is the red proof, in today's format"
assert_not_contains "$OUT" "+tests" "AC8 no fallback tree is named"
assert_eq "0" "$RC" "AC8 qa-run exits 0"

# ── a fallback tree that cannot be built is never a pass and never a skip ──────
# A git on PATH that refuses the one call holding $SHIM_FAIL; the rest pass on.
mkdir -p "$SANDBOX/shim"
cat > "$SANDBOX/shim/git" <<'TALOS_b9Tn4Wq6Ze2J'
#!/usr/bin/env bash
case " $* " in *"${SHIM_FAIL:?}"*) echo "shim: git refused" >&2; exit 128 ;; esac
exec "${SHIM_REAL_GIT:?}" "$@"
TALOS_b9Tn4Wq6Ze2J
chmod +x "$SANDBOX/shim/git"
REAL_GIT="$(command -v git)"
broken() {  # $1 = the git call to refuse; the rest = the pipeline-criteria call
  local refuse="$1"; shift
  OUT="$(SHIM_FAIL="$refuse" SHIM_REAL_GIT="$REAL_GIT" PATH="$SANDBOX/shim:$PATH" \
    TALOS_QA_RESULTS="$SANDBOX/qa-results" bash scripts/pipeline-criteria.sh "$@" 2>&1)"; RC=$?
}
mixed AC1 "$HELLO"
printf '.talos/\n' >> .git/info/exclude  # a blocked run keeps its raw output there
before="$(state)"
BASE_SHA="$(git rev-parse main)"
for refuse in '--diff-filter=d' '--literal-pathspecs checkout' "checkout -q --detach $BASE_SHA"; do
  what="${refuse% "$BASE_SHA"}"
  rm -f "$SANDBOX/qa-results"
  broken "$refuse" qa-run 7 9
  assert_contains "$OUT" "qa-run: verdict BLOCKED environment: build the fallback red tree $MB8+tests exited " "AC1 qa-run is BLOCKED when git refuses: $what"
  assert_not_contains "$OUT" "verdict PASS" "AC1 no PASS without a red proof: $what"
  assert_eq "5" "$RC" "AC1 qa-run exits 5: $what"
  assert_contains "$(cat "$SANDBOX/qa-results" 2>/dev/null)" "BLOCKED environment: build the fallback red tree" "AC1 the driver's results file says BLOCKED: $what"
  assert_eq "$before" "$(state)" "AC7 the checkout is back after the blocked run: $what"
done
for refuse in '--diff-filter=d' '--literal-pathspecs checkout' 'worktree add'; do
  broken "$refuse" red-check 7
  assert_contains "$OUT" "red-check: FAIL could not build the fallback red tree $MB8+tests" "AC4 red-check names the fault when git refuses: $refuse"
  assert_not_contains "$OUT" "skipped" "AC4 red-check does not report a skip: $refuse"
  assert_eq "1" "$RC" "AC4 red-check exits 1: $refuse"
  assert_eq "$before" "$(state)" "AC7 red-check leaves no worktree behind: $refuse"
done

finish

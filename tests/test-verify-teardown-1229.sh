#!/usr/bin/env bash
# A verify killed by the timeout no longer leaves the issue's environment up
# for the next run (#1229).
#   AC1  verify.teardown is a repo-only list key
#   AC2  `talos.sh run`: a QA `BLOCKED: verify: timed out after <n> ms` runs every
#        teardown command, in order, from QA's checkout with the issue's identity,
#        before any pipeline:blocked label; the stop line is unchanged
#   AC3  the driver's teardown is best effort: bounded, a failure is one line
#   AC4  `qa-run` runs every teardown command once, before the first
#        verify.ready and the head run, never again in the same call
#   AC5  a failing teardown inside qa-run is one line; the run goes on unchanged
#   AC6  unset: no teardown line anywhere, the default path is unchanged
# AC7 and AC8 are prose. The qa-run cases build a throwaway repo with the real
# scripts and a stub pipeline-vcs.sh (as tests/test-qa-environment-751.sh does);
# the driver cases run on stubs (as tests/test-verify-timeout-cap.sh does).
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

BASE_DIR="$SANDBOX/repo"
BR=feat/issue-7-greet
CFG_SH="$TALOS_ROOT/scripts/pipeline-config.sh"
DEFAULTS_SH="$TALOS_ROOT/scripts/pipeline-defaults.sh"
trap '_is_trap_owner && _sandbox_cleanup' EXIT
export TALOS_RETRY_SLEEP_SCALE=0
export TMPDIR="$SANDBOX/tmp"
mkdir -p "$BASE_DIR" "$TMPDIR" || exit 1

# ── AC1: the config key ──────────────────────────────────────────────────────
PROJ="$SANDBOX/project"; GHOME="$SANDBOX/talos-home"
mkdir -p "$PROJ" "$GHOME" || exit 1
printf '%s' '{"verify":{"teardown":["PLANTED-down-9"]}}' > "$GHOME/talos.pipeline.json"
TD_VAL="$(cd "$PROJ" && TALOS_HOME="$GHOME" bash "$CFG_SH" verify.teardown SENT 2>"$SANDBOX/err")"
assert_eq "verify.teardown	list		-	-	repo" "$(grep -E '^verify\.teardown	' "$DEFAULTS_SH")" "AC1 verify.teardown is a defaults-table row: list, empty default, scope repo"
assert_eq "SENT" "$TD_VAL" "AC1 a value in the user-level file does not apply"
assert_contains "$(cat "$SANDBOX/err")" "verify.teardown" "AC1 the repo-only note names the key"
assert_not_contains "$(cat "$SANDBOX/err")" "PLANTED-down-9" "AC1 the note never prints the value"

# ── qa-run fixtures ──────────────────────────────────────────────────────────
# new_repo KIND [frozen] -- a sandbox repo with the real scripts, a stub
# pipeline-vcs.sh, a red commit holding only tests/test-greet.sh and a green
# commit adding feature.txt; `frozen` adds a later commit that edits the test
# file. KIND: stable (green at head) or flaky (fails the first head run). Every
# test run logs `run` to .git/qa-runs.log; tools/ready.sh logs `ready` there;
# tools/down.sh NAME RC logs `down:NAME` there and `pwd|issue` to .git/down.log,
# then exits RC. tests/test-keep.sh (base commit) logs `keep`.
new_repo() {
  local kind="$1"
  cd "$BASE_DIR" || exit 1
  rm -rf "${BASE_DIR:?}"/* "${BASE_DIR:?}"/.git "${BASE_DIR:?}"/.talos "${BASE_DIR:?}"/talos.pipeline.json
  git init -q -b main
  git remote add origin git@github.com:acme/widget.git
  git config user.email t@t.invalid
  git config user.name t
  mkdir scripts tools tests
  cp "$TALOS_ROOT"/scripts/* scripts/
  cp "$TALOS_ROOT/tests/run-tests.sh" tests/run-tests.sh
  cat > scripts/pipeline-vcs.sh <<'TALOS_vt1229q8Zm3Kd2'
#!/usr/bin/env bash
case "$1" in
  view-issue)
    python3 -I -c 'import json, sys
print(json.dumps({"title": "t", "body": "issue body", "labels": [],
                  "comments": [{"body": open(sys.argv[1]).read()}]}))' "$QA_SPEC_FILE" ;;
  pr-mergeable) echo MERGEABLE ;;
  checkout-pr) : ;;
  pr-head) git rev-parse feat/issue-7-greet ;;
  pr-head-ref) echo feat/issue-7-greet ;;
  *) echo "stub pipeline-vcs: unexpected verb: $*" >&2; exit 99 ;;
esac
TALOS_vt1229q8Zm3Kd2
  QA_LOG="$BASE_DIR/.git/qa-runs.log"
  DOWN_LOG="$BASE_DIR/.git/down.log"
  HEAD_LOG="$BASE_DIR/.git/qa-head.log"
  cat > tools/ready.sh <<'TALOS_vt1229r4Wp7Nx1'
#!/usr/bin/env bash
g="$(git rev-parse --git-common-dir)"
echo ready >> "$g/qa-runs.log"
TALOS_vt1229r4Wp7Nx1
  cat > tools/down.sh <<'TALOS_vt1229d6Hs2Qv9'
#!/usr/bin/env bash
g="$(git rev-parse --git-common-dir)"
echo "down:$1" >> "$g/qa-runs.log"
printf '%s|%s\n' "$(pwd -P)" "${TALOS_ISSUE_NUMBER:-}" >> "$g/down.log"
exit "${2:-0}"
TALOS_vt1229d6Hs2Qv9
  printf '#!/usr/bin/env bash\necho keep >> "%s"\nprintf "  ok  keep\\n"\n' "$QA_LOG" > tests/test-keep.sh
  printf 'base\n' > README.md
  git add -A
  git commit -q -m "base"
  git update-ref refs/remotes/origin/main HEAD
  git checkout -q -b "$BR"
  {
    printf '#!/usr/bin/env bash\n'
    printf 'echo run >> "%s"\n' "$QA_LOG"
    printf 'if [ ! -f feature.txt ]; then printf "FAIL  AC1 greet prints hello\\n"; exit 1; fi\n'
    case "$kind" in
      stable) printf 'printf "  ok  AC1 greet prints hello\\n"; exit 0\n' ;;
      flaky)
        printf 'n=$(grep -c . "%s")\n' "$HEAD_LOG"
        printf 'echo x >> "%s"\n' "$HEAD_LOG"
        printf 'if [ "$n" -eq 0 ]; then printf "FAIL  AC1 greet prints hello\\n"; exit 1; fi\n'
        printf 'printf "  ok  AC1 greet prints hello\\n"; exit 0\n' ;;
    esac
  } > tests/test-greet.sh
  git add -A
  git commit -q -m "test(#7): AC1 greet (red first)"
  printf 'done\n' > feature.txt
  git add feature.txt
  git commit -q -m "feat(#7): greet"
  if [ "${2:-}" = frozen ]; then
    printf '# reworded\n' >> tests/test-greet.sh
    git add -A
    git commit -q -m "test(#7): reword"
  fi
  export QA_SPEC_FILE="$BASE_DIR/.git/qa-spec.md"
  rm -f "$QA_LOG" "$DOWN_LOG"
  : > "$HEAD_LOG"
}

spec() {  # [regression]
  {
    printf '**PM spec:** greeting\n\n**Acceptance criteria**\n'
    printf -- '- [ ] AC1 `greet` prints hello (test)\n'
    printf -- '- [ ] AC2 the README names it (prose: doc wording)\n\n'
    printf '%s\n' '**Tests:** `tests/test-greet.sh`'
    [ "${1:-}" != regression ] || printf '%s\n' '**Regression:** `tests/test-keep.sh`'
  } > "$QA_SPEC_FILE"
}
cfg_file() { printf '%s' "$1" > "$BASE_DIR/talos.pipeline.json"; }
TD_CFG='{"verify":{"ready":["bash tools/ready.sh"],"teardown":["bash tools/down.sh one","bash tools/down.sh two"]}}'
qa_run() {
  rm -f "$BASE_DIR/.git/qa-results"
  OUT="$(TALOS_QA_RESULTS="$BASE_DIR/.git/qa-results" bash scripts/pipeline-criteria.sh qa-run 7 9 2>&1)"; RC=$?
}
qa_log() { tr '\n' ' ' < "$QA_LOG" 2>/dev/null; }
root_real() { (cd "$BASE_DIR" && pwd -P); }
verdict() { printf '%s\n' "$OUT" | grep '^qa-run: verdict'; }

# ── AC4: once, first, never again (head, flaky re-run, red run) ──────────────
new_repo flaky
spec
cfg_file "$TD_CFG"
qa_run
assert_eq "down:one down:two ready run ready run ready run " "$(qa_log)" "AC4 teardown runs in order before the first ready and the head run, not before the re-run or the red run"
assert_eq "$(root_real)|7" "$(sed -n 1p "$DOWN_LOG")" "AC4 the first command ran from the repo root with TALOS_ISSUE_NUMBER=7"
assert_eq "$(root_real)|7" "$(sed -n 2p "$DOWN_LOG")" "AC4 the second command ran from the repo root with TALOS_ISSUE_NUMBER=7"
assert_eq "2" "$(grep -c . "$DOWN_LOG")" "AC4 two commands, each once per call"

# ... the frozen run
new_repo stable frozen
spec
cfg_file "$TD_CFG"
qa_run
assert_eq "down:one down:two ready run ready run ready run " "$(qa_log)" "AC4 teardown does not run again before the frozen run"

# ... the regression run
new_repo stable
spec regression
cfg_file "$TD_CFG"
qa_run
assert_eq "1" "$(grep -c '^down:one$' "$QA_LOG")" "AC4 teardown does not run again before the regression run"
assert_contains "$(qa_log)" "keep" "AC4 ... and the regression run did run"
assert_eq "down:one" "$(sed -n 1p "$QA_LOG")" "AC4 ... the teardown still came first"

# ── AC5: a failing teardown is a line, the run goes on ───────────────────────
new_repo stable
spec
cfg_file '{"verify":{"ready":["bash tools/ready.sh"],"teardown":["bash tools/down.sh one 4","bash tools/down.sh two"]}}'
qa_run
assert_eq "0" "$RC" "AC5 a failing teardown: qa-run still exits 0"
assert_contains "$OUT" "qa-run: verify.teardown: bash tools/down.sh one 4 exited 4" "AC5 the failure is one line naming the command and its exit code"
assert_eq "down:one down:two ready run ready run " "$(qa_log)" "AC5 the later command, verify.ready and the Tests files still ran"
assert_eq "qa-run: verdict PASS (1 test criteria green, 1 prose to hand-check)" "$(verdict)" "AC5 the verdict line is unchanged"
assert_not_contains "$OUT" "BLOCKED environment" "AC5 a teardown failure is never BLOCKED environment"
assert_not_contains "$(cat "$BASE_DIR/.git/qa-results" 2>/dev/null)" "BLOCKED environment" "AC5 the results file is not BLOCKED environment"
LONG="bash tools/down.sh long 3 # $(printf 'y%.0s' $(seq 1 200))"
new_repo stable
spec
cfg_file "{\"verify\":{\"teardown\":[\"$LONG\\t\"]}}"
qa_run
TDL="$(printf '%s\n' "$OUT" | grep '^qa-run: verify.teardown: ')"
assert_eq "qa-run: verify.teardown: $(printf '%s' "$LONG" | cut -c1-120) exited 3" "$TDL" "AC5 the command is cut to 120 printable characters"
assert_eq "0" "$RC" "AC5 ... and the run still exits 0"

# ── AC6 (qa-run): unset or empty prints nothing ──────────────────────────────
new_repo stable
spec
qa_run
assert_eq "0" "$RC" "AC6 unset: exit 0"
assert_eq "run run " "$(qa_log)" "AC6 unset: only the head and red runs"
assert_not_contains "$OUT" "verify.teardown" "AC6 unset: no verify.teardown line"
cfg_file '{"verify":{"teardown":[]}}'
: > "$QA_LOG"
qa_run
assert_eq "run run " "$(qa_log)" "AC6 empty: nothing extra ran"
assert_not_contains "$OUT" "verify.teardown" "AC6 empty: no verify.teardown line"

# ── the driver (AC2, AC3, AC6) ───────────────────────────────────────────────
cd "$SANDBOX" || exit 1
GS="$SANDBOX/gs"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR CLAUDE_CONFIG_DIR="$SANDBOX/cc"
mkdir -p "$GS" "$STUB_DIR" "$SANDBOX/templates"
cp "$TALOS_ROOT"/scripts/* "$GS/"
cp -R "$TALOS_ROOT/templates/prompts" "$SANDBOX/templates/"
cp -R "$TALOS_ROOT/templates/comments" "$SANDBOX/templates/" 2>/dev/null
cat > "$SANDBOX/stub-body" <<'TALOS_vt1229s3Bn8Ty5'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
n="$(basename "$0" .sh)"; n="${n#pipeline-}"
if [ "$n" = "vcs" ]; then key="$1"; else key="$n"; fi
printf "%s %s\n" "$n" "$*" >> "$d/journal"
if [ -f "$d/hook.$key" ]; then . "$d/hook.$key"; fi
if [ "$key" = "list-prs" ] || [ "$key" = "list-needs-owner" ] || [ "$key" = "list-issues" ]; then printf "[]"; exit 0; fi
if [ "$n" = "hooks" ]; then cat > "$d/hooks.stdin"; fi
if [ "$n" = "notify" ] && [ "${3:-}" = "-" ]; then cat > "$d/notify.stdin"; fi
a1="${2:-}"
if [ -f "$d/$key.$a1.err" ]; then cat "$d/$key.$a1.err" >&2; elif [ -f "$d/$key.err" ]; then cat "$d/$key.err" >&2; fi
if [ -f "$d/$key.$a1.out" ]; then cat "$d/$key.$a1.out"
elif [ -f "$d/$key.$a1" ]; then cat "$d/$key.$a1"
elif [ -f "$d/$key.out" ]; then cat "$d/$key.out"
elif [ -f "$d/$key" ]; then cat "$d/$key"; fi
rc=0
if [ -f "$d/$key.$a1.rc" ]; then rc="$(cat "$d/$key.$a1.rc")"; elif [ -f "$d/$key.rc" ]; then rc="$(cat "$d/$key.rc")"; fi
exit "$rc"
TALOS_vt1229s3Bn8Ty5
for s in pipeline-vcs.sh pipeline-notify.sh pipeline-hooks.sh pipeline-budget.sh pipeline-events.sh pipeline-status.sh; do
  cp "$SANDBOX/stub-body" "$GS/$s"
done
cat > "$GS/pipeline-agent.sh" <<'TALOS_vt1229a7Kc4Lr6'
#!/usr/bin/env bash
[ "$1" != --base-profile ] || { printf 'stub profile\n'; exit 0; }
d="${STUB_DIR:?}"
role="$1"
cat > "$d/agent.stdin"
printf "agent %s\n" "$role" >> "$d/journal"
cnt="$(grep -c "^agent $role\$" "$d/journal")"
if [ -f "$d/message.$role.$cnt" ]; then cat "$d/message.$role.$cnt"; fi
exit 0
TALOS_vt1229a7Kc4Lr6
cat > "$GS/pipeline-status-file.sh" <<'TALOS_vt1229f2Gx9Pj5'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
printf 'status-file collect\n' >> "$d/journal"
printf '%s' "$(cat "$d/collect.json" 2>/dev/null || echo '{}')"
TALOS_vt1229f2Gx9Pj5
# td.sh NAME RC [SLEEP]: one teardown command; journals `teardown NAME <issue> <pwd>`.
TD="$SANDBOX/td.sh"
cat > "$TD" <<'TALOS_vt1229t5Rm1Ez8'
#!/usr/bin/env bash
printf 'teardown %s %s %s\n' "$1" "${TALOS_ISSUE_NUMBER:-}" "$(pwd -P)" >> "${STUB_DIR:?}/journal"
date +%s > "$STUB_DIR/start.$1"
[ -z "${3:-}" ] || sleep "$3"
exit "${2:-0}"
TALOS_vt1229t5Rm1Ez8

RUN="$GS/talos.sh"
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
LEASE="$SANDBOX/.git/talos-lease.ledger"
ERR="$SANDBOX/stderr"
journal() { cat "$STUB_DIR/journal" 2>/dev/null; }
# drv_cfg TIMEOUT_MS TEARDOWN_JSON_LIST
drv_cfg() {
  printf '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"validator": true, "qa": true, "docs": true, "reviewer": true, "security": true}, "pr": {"draft": true}, "comments": {"enabled": false}, "verify": {"timeout_ms": %s, "ci_wait_s": 900, "qa_mode": "local"%s}}' \
    "$1" "${2:+, \"teardown\": $2}" > "$SANDBOX/talos.pipeline.json"
}
qa_fixture() {  # TIMEOUT_MS TEARDOWN_JSON_LIST; QA ends with a verify timeout
  rm -rf "${STUB_DIR:?}"; mkdir -p "$STUB_DIR"
  rm -f "$LEASE" "${LEASE:?}.lock.d"
  drv_cfg "$1" "${2:-}"
  printf '0\n' > "$STUB_DIR/events.cost.line.rc"; printf 'spend: 12 tokens' > "$STUB_DIR/events.cost.line.out"
  printf '{"prs":[{"n":12,"issue":9,"head":"a4f9","owner":false,"stage":"ready"}],"pr_total":1,"ignored":0,"blocked":[],"queued":[],"held":[],"owners":[],"capped":[]}' > "$STUB_DIR/collect.json"
  printf '{"number":9,"state":"open","labels":[],"body":"- [ ] AC1 verify timeout (prose: fixture)","comments":[]}' > "$STUB_DIR/view-issue.9"
  printf '{"comments":[]}' > "$STUB_DIR/read-comments.12"
  printf ready > "$STUB_DIR/pr-is-draft.12"; printf 1 > "$STUB_DIR/pr-is-draft.12.rc"
  printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' > "$STUB_DIR/pr-head.12"
  printf '%s\n' 'BLOCKED: verify: timed out after 600000 ms' > "$STUB_DIR/message.qa.1"
}
rn() { OUT="$(TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 bash "$RUN" run --max-iterations 1 2>"$ERR")"; RC=$?; }
stop_line() { printf '%s\n' "$OUT" | grep '^stop '; }
# line_of PATTERN: the first journal line number matching the ERE, or 0.
line_of() { journal | grep -n -E -m 1 "$1" | cut -d: -f1 | grep . || echo 0; }
SB_REAL="$(cd "$SANDBOX" && pwd -P)"

# ── AC2: in order, from QA's checkout, before the labels ─────────────────────
qa_fixture 600000 "[\"bash $TD one 0\", \"bash $TD two 0\"]"
rn
assert_eq "0" "$RC" "AC2 verify timeout with teardown: the run exits 0"
assert_eq "stop reason=verify-timeout role=qa pr=12" "$(stop_line)" "AC2 the stop line is exactly the verify-timeout stop"
assert_contains "$(journal)" "teardown one 9 $SB_REAL" "AC2 the first command ran from QA's checkout with TALOS_ISSUE_NUMBER=9"
assert_contains "$(journal)" "teardown two 9 $SB_REAL" "AC2 the second command ran too"
L1="$(line_of '^teardown one ')"; L2="$(line_of '^teardown two ')"
LP="$(line_of '^vcs label-pr 12 --add pipeline:blocked')"; LI="$(line_of '^vcs label-issue 9 --add pipeline:blocked')"
assert_eq "yes" "$([ "$L1" -gt 0 ] && [ "$L1" -lt "$L2" ] && echo yes || echo "no ($L1 $L2)")" "AC2 the commands ran in order"
assert_eq "yes" "$([ "$LP" -gt "$L2" ] && [ "$LI" -gt "$L2" ] && echo yes || echo "no ($L2 $LP $LI)")" "AC2 every teardown command ran before any pipeline:blocked label call"
assert_not_contains "$OUT" "teardown " "AC2 the teardown's output never reaches the driver's stdout"

# ── AC3: best effort ─────────────────────────────────────────────────────────
qa_fixture 600000 "[\"bash $TD one 3\", \"bash $TD two 0\"]"
rn
assert_eq "stop reason=verify-timeout role=qa pr=12" "$(stop_line)" "AC3 a failing command: the stop is still verify-timeout"
assert_contains "$(cat "$ERR")" "talos: verify.teardown: command 1 exited 3" "AC3 the failure names the command number and its exit code"
assert_contains "$(journal)" "teardown two 9 " "AC3 the next command still ran"
qa_fixture 1000 "[\"bash $TD slow 0 30\", \"bash $TD two 0\"]"
rn
# Measure the teardown itself, not admission, the QA dispatch and the label writes.
T0="$(cat "$STUB_DIR/start.slow")"
T1="$(cat "$STUB_DIR/start.two")"
assert_eq "yes" "$([ -n "$T0" ] && [ -n "$T1" ] && [ "$T1" -ge "$T0" ] && [ $(( T1 - T0 )) -lt 20 ] && echo yes || echo "no ($T0 to $T1)")" "AC3 a hung command is killed at verify.timeout_ms"
assert_eq "1" "$(grep -c -E '^talos: verify\.teardown: command 1 exited [1-9][0-9]*$' "$ERR")" "AC3 a killed command prints its line with a non-zero code"
assert_contains "$(journal)" "teardown two 9 " "AC3 the command after a killed one still ran"
assert_eq "stop reason=verify-timeout role=qa pr=12" "$(stop_line)" "AC3 a killed command: the stop is still verify-timeout"
LONGD="bash $TD long 3 # $(printf 'z%.0s' $(seq 1 200))"
qa_fixture 600000 "[\"$LONGD\\t\"]"
rn
assert_not_contains "$(cat "$ERR")" "bash $TD long" "AC3 the driver's log does not contain the configured command"

# ── AC6 (driver): unset or empty, the stop is today's ────────────────────────
qa_fixture 600000
rn
assert_eq "stop reason=verify-timeout role=qa pr=12" "$(stop_line)" "AC6 unset: the verify-timeout stop"
assert_not_contains "$(cat "$ERR")" "verify.teardown" "AC6 unset: no verify.teardown line"
assert_not_contains "$(journal)" "teardown " "AC6 unset: nothing ran"
qa_fixture 600000 "[]"
rn
assert_eq "stop reason=verify-timeout role=qa pr=12" "$(stop_line)" "AC6 empty: the verify-timeout stop"
assert_not_contains "$(cat "$ERR")" "verify.teardown" "AC6 empty: no verify.teardown line"

finish

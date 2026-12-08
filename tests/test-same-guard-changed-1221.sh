#!/usr/bin/env bash
# test-same-guard-changed-1221.sh -- a `(same)` guard whose assertion had to
# change for the fix is a spec fault, not a fix round (#1221).
#   AC1  report --frozen: (same) pass/pass/frozen-fail is weakened + same-guard-changed
#   AC2  report --frozen: the (test) weakened line is unchanged
#   AC3  report --frozen --ack-changed: the (same) ack line is unchanged
#   AC4  talos.sh run: only same-guard-changed FAIL lines stop spec-unusable
#   AC5  talos.sh run: a mixed FAIL shape keeps the fix rounds
#   AC6  the PM prompt: a guard whose assertion changes is (test), not (same)
#   AC7  the PM prompt: the red commit carries its updated assertions
# Each assertion label starts with its AC id. No GitHub write, no LLM call.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
export TALOS_RETRY_SLEEP_SCALE=0
export TMPDIR="$SANDBOX/tmp"
mkdir -p "$TMPDIR"
CRIT="$TALOS_ROOT/scripts/pipeline-criteria.sh"
SHA=abcdef12

# ── AC1-AC3 report (as tests/test-frozen-run-714.sh AC3) ─────────────────────
SP="$SANDBOX/report-spec.md"
cat > "$SP" <<'TALOS_Rq8vLm2xKw5Z'
- [ ] AC1 greet prints hello (test)
- [ ] AC2 teardown keeps removing its files (same: guard)
TALOS_Rq8vLm2xKw5Z
RED='FAIL  AC1 greet prints hello
  ok  AC2 teardown keeps removing its files
'
HEAD_OK='  ok  AC1 greet prints hello
  ok  AC2 teardown keeps removing its files
'
FROZEN_SAME='  ok  AC1 greet prints hello
FAIL  AC2 teardown keeps removing its files
'
FROZEN_TEST='FAIL  AC1 greet prints hello
  ok  AC2 teardown keeps removing its files
'
rep() {  # $1=frozen output, then extra report args; sets OUT, RC
  printf '%s' "$RED" > "$SANDBOX/red.out"; printf '%s' "$HEAD_OK" > "$SANDBOX/head.out"
  printf '%s' "$1" > "$SANDBOX/frozen.out"; shift
  OUT="$(bash "$CRIT" report --spec "$SP" --red "$SANDBOX/red.out" --head "$SANDBOX/head.out" \
    --red-sha "$SHA" --frozen "$SANDBOX/frozen.out" "$@" 2>&1)"; RC=$?
}

rep "$FROZEN_SAME"
assert_eq "AC2 FAIL weakened (red-commit test fails at head) same-guard-changed" \
  "$(grep '^AC2 ' <<<"$OUT")" "AC1 report --frozen: a (same) pass/pass/frozen-fail criterion prints the same-guard-changed line"
assert_eq "1" "$RC" "AC1 report --frozen: the same-guard-changed line exits 1"

rep "$FROZEN_TEST"
assert_eq "AC1 FAIL weakened (red-commit test fails at head)" \
  "$(grep '^AC1 ' <<<"$OUT")" "AC2 report --frozen: the (test) weakened line has nothing after it"
assert_eq "1" "$RC" "AC2 report --frozen: the (test) weakened line exits 1"

rep "$FROZEN_SAME" --ack-changed "the command gained -v"
assert_eq "AC2 weakened-ack (red-commit test fails at head; changed on purpose: the command gained -v)" \
  "$(grep '^AC2 ' <<<"$OUT")" "AC3 report --frozen --ack-changed: the (same) ack line is unchanged"
assert_eq "0" "$RC" "AC3 report --frozen --ack-changed: exit 0"

# ── AC4-AC5 talos.sh run (the stub harness of tests/test-qa-spec-fault-678.sh) ─
ERR="$SANDBOX/stderr"
GS="$SANDBOX/gs"
STUB_DIR="$SANDBOX/stub"
export STUB_DIR
mkdir -p "$GS" "$STUB_DIR" "$SANDBOX/templates"
cp "$TALOS_ROOT"/scripts/* "$GS/"
cp -R "$TALOS_ROOT/templates/prompts" "$SANDBOX/templates/"
cp -R "$TALOS_ROOT/templates/comments" "$SANDBOX/templates/" 2>/dev/null
STUB_BODY='#!/usr/bin/env bash
d="${STUB_DIR:?}"
n="$(basename "$0" .sh)"; n="${n#pipeline-}"
if [ "$n" = "vcs" ]; then key="$1"; else key="$n"; fi
printf "%s %s\n" "$n" "$*" >> "$d/journal"
if [ -f "$d/hook.$key" ]; then . "$d/hook.$key"; fi
if [ "$key" = "list-prs" ] || [ "$key" = "list-needs-owner" ] || [ "$key" = "list-issues" ]; then printf "[]"; exit 0; fi
prev=""
for a in "$@"; do
  if [ "$prev" = "--body-file" ] && [ -f "$a" ]; then cat "$a" > "$d/body"; fi
  prev="$a"
done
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
'
for s in pipeline-vcs.sh pipeline-notify.sh pipeline-hooks.sh pipeline-budget.sh pipeline-events.sh pipeline-status.sh; do
  printf '%s' "$STUB_BODY" > "$GS/$s"
done
# The QA stub leaves results.qa.<n> in the file qa-run is told to write.
cat > "$GS/pipeline-agent.sh" <<'TALOS_stubagent1221Hn7Pw'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
role="$1"
cat > "$d/agent.stdin"
printf "agent %s\n" "$role" >> "$d/journal"
cnt="$(grep -c "^agent $role\$" "$d/journal")"
if [ -f "$d/message.$role.$cnt" ]; then cat "$d/message.$role.$cnt"; fi
if [ "$role" = qa ] && [ -f "$d/results.qa.$cnt" ] && [ -n "$TALOS_QA_RESULTS" ]; then
  cat "$d/results.qa.$cnt" > "$TALOS_QA_RESULTS"
fi
if [ -f "$d/hook.$role.$cnt" ]; then . "$d/hook.$role.$cnt"; fi
exit 0
TALOS_stubagent1221Hn7Pw
cat > "$GS/pipeline-status-file.sh" <<'TALOS_stubstatus1221Tz4Qc'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
printf 'status-file collect\n' >> "$d/journal"
printf '%s' "$(cat "$d/collect.json" 2>/dev/null || echo '{}')"
TALOS_stubstatus1221Tz4Qc

RUN="$GS/talos.sh"
SAVED_CONFIG="${PIPELINE_CONFIG-}"
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
LEASE="$SANDBOX/.git/talos-lease.ledger"
journal() { cat "$STUB_DIR/journal" 2>/dev/null; }
set_stub() { printf '%s\n' "$2" > "$STUB_DIR/$1.rc"; printf '%s' "${3:-}" > "$STUB_DIR/$1.out"; printf '%s' "${4:-}" > "$STUB_DIR/$1.err"; }
reset_stubs() {
  rm -rf "${STUB_DIR:?}"; mkdir -p "$STUB_DIR"
  rm -f "$LEASE" "${LEASE:?}.lock.d"
  printf '%s' '{"vcs": {"provider": "github"}, "issues": {"max_parallel": 1}, "roles": {"validator": true, "qa": true, "docs": true, "reviewer": true, "security": true}, "pr": {"draft": true}, "comments": {"enabled": false}, "verify": {"timeout_ms": 600000, "ci_wait_s": 900}}' \
    > "$SANDBOX/talos.pipeline.json"
  set_stub events.cost.line 0 "spend: 12 tokens"
}

# Issue 9's PM spec (AC1 test; AC2 same; AC3 prose) as view-issue 9's answer.
spec() {
  {
    printf '**PM spec:** teardown\n\n**Acceptance criteria:**\n'
    printf -- '- [ ] AC1 `teardown` lists what it removes (test)\n'
    printf -- '- [ ] AC2 `teardown` still removes its files (same: guard)\n'
    printf -- '- [ ] AC3 the README names it (prose: doc wording)\n\n'
    printf '%s\n' '**Tests:** `tests/test-a.sh`'
  } > "$SANDBOX/spec.md"
  python3 -I -c 'import json, sys
print(json.dumps({"number": 9, "title": "t", "body": "- [ ] an item", "labels": [{"name": "pipeline:ready"}], "state": "open",
                  "comments": [{"body": open(sys.argv[1]).read()}]}))' "$SANDBOX/spec.md" > "$STUB_DIR/view-issue.9"
}

rn() { OUT="$(TALOS_LEASE_TTL_S=1800 TALOS_NOW=12000 bash "$RUN" run --max-iterations 5 2>"$ERR")"; RC=$?; }
# run_fixture RESULTS: the lines qa-run left for the driver.
run_fixture() {
  reset_stubs
  printf '{"prs":[{"n":12,"issue":9,"head":"a4f9","owner":false,"stage":"ready"}],"pr_total":1,"ignored":0,"blocked":[],"queued":[],"held":[],"owners":[],"capped":[]}' > "$STUB_DIR/collect.json"
  printf ready > "$STUB_DIR/pr-is-draft.12"; printf 1 > "$STUB_DIR/pr-is-draft.12.rc"
  printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' > "$STUB_DIR/pr-head.12"
  spec
  printf 'https://github.com/acme/widget/pull/12\nfixed\n' > "$STUB_DIR/message.developer.1"
  printf 'https://github.com/acme/widget/pull/12\nfixed again\n' > "$STUB_DIR/message.developer.2"
  printf 'FAIL: the frozen run failed.\n' > "$STUB_DIR/message.qa.1"
  printf 'FAIL: the frozen run failed.\n' > "$STUB_DIR/message.qa.2"
  printf '%s\n' "$1" > "$STUB_DIR/results.qa.1"
  printf '%s\n' "$1" > "$STUB_DIR/results.qa.2"
  printf 'printf bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb > "$d/pr-head.12"\n' > "$STUB_DIR/hook.developer.1"
  printf 'printf cccccccccccccccccccccccccccccccccccccccc > "$d/pr-head.12"\n' > "$STUB_DIR/hook.developer.2"
}
devs() { journal | grep -c '^agent developer$'; }
SGC='AC2 FAIL weakened (red-commit test fails at head) same-guard-changed'

run_fixture "AC1 red@416530e9 green@head
$SGC
AC3 prose hand-checked"
rn
assert_eq "stop reason=spec-unusable detail=same-guard-changed issue=9 pr=12" "$(printf '%s\n' "$OUT" | grep '^stop ')" \
  "AC4 only same-guard-changed FAIL lines: stop spec-unusable detail=same-guard-changed"
assert_eq "0" "$RC" "AC4 only same-guard-changed FAIL lines: exit 0"
assert_contains "$(journal)" "vcs label-pr 12 --add pipeline:blocked" "AC4 only same-guard-changed FAIL lines: the PR is blocked"
assert_contains "$(journal)" "vcs label-issue 9 --add pipeline:blocked" "AC4 only same-guard-changed FAIL lines: the issue is blocked"
assert_contains "$(cat "$ERR")" "$SGC" "AC4 only same-guard-changed FAIL lines: the line is relayed"
assert_not_contains "$(journal)" "record-attempt" "AC4 only same-guard-changed FAIL lines: no attempt is recorded"
assert_eq "0" "$(devs)" "AC4 only same-guard-changed FAIL lines: no developer fix round"

run_fixture "AC1 FAIL head=fail red=fail
$SGC
AC3 prose hand-checked"
rn
assert_not_contains "$OUT" "detail=same-guard-changed" "AC5 a mixed FAIL shape: no same-guard-changed stop"
assert_eq "2" "$(devs)" "AC5 a mixed FAIL shape: both fix rounds run"
assert_contains "$(journal)" "record-attempt 9 qa" "AC5 a mixed FAIL shape: the fix round records its attempt"

# ── AC6-AC7 the rendered PM prompt (as tests/test-pm-no-suite-rerun-1090.sh) ─
if [ -n "$SAVED_CONFIG" ]; then export PIPELINE_CONFIG="$SAVED_CONFIG"; else unset PIPELINE_CONFIG; fi
GOT="$SANDBOX/pm-got.txt"
printf '{"vcs": {"provider": "github"}, "agents": {"runner": "custom", "runner_cmd": "cat > %s"}}' "$GOT" \
  > "$SANDBOX/talos.pipeline.json"
bash "$TALOS_ROOT/scripts/talos.sh" prompt pm --issue 1221 > "$SANDBOX/out" 2> "$SANDBOX/err"
assert_eq_ctx "0" "$?" "control: talos.sh prompt pm renders" "$(cat "$SANDBOX/out" "$SANDBOX/err")"
PF="$(sed -n 's/^prompt_file=//p' "$SANDBOX/out")"
[ -n "$PF" ] && [ -f "$PF" ] || { fail "control: talos.sh prompt pm names a prompt file"; finish; exit 1; }
bash "$TALOS_ROOT/scripts/pipeline-agent.sh" pm - < "$PF" > "$SANDBOX/agent.out" 2> "$SANDBOX/err"
assert_eq_ctx "0" "$?" "control: the pm stage runs on the stub runner" "$(cat "$SANDBOX/err")"
rm -f "${PF:?}"
[ -f "$GOT" ] || { fail "control: the stub runner received the pm prompt"; finish; exit 1; }
PROMPT="$(tr '\n' ' ' < "$GOT" | tr -s ' ')"
assert_contains "$PROMPT" 'You are the **Project Manager**.' "control: the role profile is in the prompt"
assert_contains "$PROMPT" 'Issue #1221 has been CONFIRMED.' "control: the rendered task is in the prompt"

assert_contains "$PROMPT" 'A guard whose assertion has to change for the fix is a `(test)` criterion, not `(same)`' \
  "AC6 the pm prompt makes a guard whose assertion changes a (test) criterion, not (same)"
assert_contains "$PROMPT" 'the red commit carries its updated assertions' \
  "AC7 the pm prompt says the red commit carries the guard's updated assertions"

finish

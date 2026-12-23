#!/usr/bin/env bash
# test-record-attempt-cap-override-1151.sh -- a PR at limits.max_fix_attempts can
# get one more fix round (#1151): a record-attempt replay of an already-recorded
# idempotency key is judged against the limits in force now, and MAX_FIX_ATTEMPTS
# overrides limits.max_fix_attempts. An invalid value never lifts the cap.
#
# AC1/AC2/AC6/AC7 drive _vcs_shared_record_attempt directly (as
# test-vcs-shared-markers.sh does); AC4/AC5 run `talos.sh gate fix-round` under
# the real scripts. Everything runs on the gh stub: no GitHub write.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs
unset TALOS_PROFILE TALOS_HARNESS
export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
export TALOS_RETRY_SLEEP_SCALE=0

VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"
CFG_SH="$TALOS_ROOT/scripts/pipeline-config.sh"
TALOS="$TALOS_ROOT/scripts/talos.sh"
SCRIPT_DIR="$TALOS_ROOT/scripts"   # _vcs_shared_record_attempt recurses via this
cfg() { bash "$CFG_SH" "$@"; }
_TALOS_CFG=""

# Only the shared-helper function definitions (see test-vcs-shared-markers.sh).
_shared_src="$(awk '/^_github\(\) \{/{exit} /^_vcs_shared_read_attempt\(\) \{/{flag=1} flag{print}' "$VCS")"
[ -n "$_shared_src" ] || fail "setup: extracted shared-helper source is non-empty"
eval "$_shared_src"

HEAD_SHA="0123456789abcdef0123456789abcdef01234567"
NEW_SHA="fedcba9876543210fedcba9876543210fedcba98"
# Four adversarial attempts, one over the cap of 3 below (the cap was lowered),
# the newest keyed on the current head. A replay of a round within the cap runs (#1688).
AT_CAP="[{\"body\":\"<!-- talos:attempt stage=adversarial count=2 total=4 key=adversarial-aaa -->\"},
{\"body\":\"<!-- talos:attempt stage=adversarial count=3 total=5 key=adversarial-bbb -->\"},
{\"body\":\"<!-- talos:attempt stage=adversarial count=4 total=6 key=adversarial-$HEAD_SHA -->\"}]"
export STUB_ISSUE_COMMENTS_JSON="$AT_CAP"

CONFIG="$SANDBOX/talos.pipeline.json"
config_cap() {  # <max_fix_attempts>
  # Comments off: no review posts a verdict marker, so the gate runs no review top-up (#1673).
  printf '{"comments": {"enabled": false}, "limits": {"max_fix_attempts": %s, "max_total_dispatches": 8}}\n' "$1" > "$CONFIG"
}

POST_LOG="$SANDBOX/post_fn.log"
_stub_post_ok() {
  printf '%s\t%s\n' "$1" "$2" > "$POST_LOG"
  printf 'https://example.invalid/comment/1'
}
ERR="$SANDBOX/stderr"
replay() {  # replays the recorded key; sets OUT, RC and ERRTXT
  : > "$POST_LOG"
  OUT="$(_vcs_shared_record_attempt 42 adversarial _stub_post_ok --idempotency-key "adversarial-$HEAD_SHA" 2>"$ERR")"; RC=$?
  OUT="$(grep '^stage=' <<< "$OUT")"
  ERRTXT="$(cat "$ERR")"
}
CAP3_LINE="BLOCKED — adversarial consecutive attempts (4) >= max_fix_attempts (3)"

# ── AC1: over the cap, a replay blocks like a fresh record ───────────────────
config_cap 3
replay
assert_eq "1" "$RC" "AC1 a replay of a recorded key over the cap exits 1"
assert_eq "stage=adversarial count=4 total=6" "$OUT" "AC1 the replay reprints the unincremented counts"
assert_contains "$ERRTXT" "$CAP3_LINE" "AC1 the replay prints the BLOCKED line a fresh record prints"
assert_eq "" "$(cat "$POST_LOG")" "AC1 the replay posts no second marker"

# ── AC2: the cap raised, the same replay proceeds ────────────────────────────
export MAX_FIX_ATTEMPTS=4
replay
assert_eq "0" "$RC" "AC2 MAX_FIX_ATTEMPTS=4 lets the replay at 4 attempts exit 0"
assert_eq "stage=adversarial count=4 total=6" "$OUT" "AC2 the replay still reprints the unincremented counts"
assert_not_contains "$ERRTXT" "BLOCKED" "AC2 no BLOCKED line under the raised cap"
assert_eq "" "$(cat "$POST_LOG")" "AC2 the replay posts no second marker"

# ── AC3: every reader of the key sees the override ───────────────────────────
assert_eq "4" "$(bash "$CFG_SH" limits.max_fix_attempts)" "AC3 pipeline-config.sh prints the env value over the config file's 3"
out="$(MAX_FIX_ATTEMPTS=5 bash "$VCS" check-attempt 42 2>"$ERR")"; rc=$?
assert_eq_ctx "0" "$rc" "AC3 check-attempt passes at stage=adversarial count=4 under the raised cap" "$(cat "$ERR")"
assert_contains "$out" "max_stage=5" "AC3 check-attempt judged the count against 5"
unset MAX_FIX_ATTEMPTS
rm -f "$CONFIG"
assert_eq "3" "$(bash "$CFG_SH" limits.max_fix_attempts)" "AC3 with no config file and no env the table default answers"
assert_eq "4" "$(MAX_FIX_ATTEMPTS=4 bash "$CFG_SH" limits.max_fix_attempts)" "AC3 the env override applies with no config file too"

# ── AC4/AC5: gate fix-round under the real scripts ───────────────────────────
export STUB_PR_HEAD_SHA="$HEAD_SHA"
config_cap 3
fix_round() {  # sets OUT; GH_LOG holds this call's gh traffic only
  : > "$GH_LOG"
  OUT="$(bash "$TALOS" gate fix-round 42 adversarial --pr 9 2>"$ERR")"
}
markers_posted() { grep -c 'talos:attempt' "$GH_LOG"; }

export MAX_FIX_ATTEMPTS=4
fix_round
assert_contains "$OUT" "verdict=redispatch" "AC4 the raised cap redispatches a PR whose current head is already recorded"
assert_contains "$OUT" "count=4" "AC4 the round runs on the recorded count of 4"
assert_eq "0" "$(markers_posted)" "AC4 no new attempt marker is posted"
# Positive control: a head with no marker yet does post one, and the log shows it.
export STUB_PR_HEAD_SHA="$NEW_SHA" MAX_FIX_ATTEMPTS=5
fix_round
assert_eq "1" "$(markers_posted)" "AC4 control: a new head posts exactly one marker the log check can see"
export STUB_PR_HEAD_SHA="$HEAD_SHA"
unset MAX_FIX_ATTEMPTS

fix_round
assert_contains "$OUT" "verdict=block" "AC5 with the cap unchanged the same PR is still blocked"
assert_contains "$OUT" "reason=max-fix-attempts" "AC5 the block names the cap"
assert_eq "1" "$(grep -c '^count=' <<<"$OUT")" "AC13 a refused replay prints count= once"
assert_not_contains "$OUT" "reason=record-failed" "AC5 a recorded key is never record-failed"
assert_eq "0" "$(markers_posted)" "AC5 no new attempt marker is posted"
unset STUB_PR_HEAD_SHA

# ── AC6: under the cap a replay is what it always was ────────────────────────
config_cap 3
export STUB_ISSUE_COMMENTS_JSON="[{\"body\":\"<!-- talos:attempt stage=adversarial count=1 total=1 key=adversarial-$HEAD_SHA -->\"}]"
replay
assert_eq "0" "$RC" "AC6 a replay under the cap with no env override exits 0"
assert_eq "stage=adversarial count=1 total=1" "$OUT" "AC6 it reprints the recorded counts"
assert_eq "" "$(cat "$POST_LOG")" "AC6 it calls no post-fn"
export STUB_ISSUE_COMMENTS_JSON="$AT_CAP"

# ── AC7: an invalid MAX_FIX_ATTEMPTS never lifts the cap ─────────────────────
for bad in abc 101; do
  export MAX_FIX_ATTEMPTS="$bad"
  config_cap 3
  replay
  assert_eq "1" "$RC" "AC7 MAX_FIX_ATTEMPTS=$bad with a config cap of 3: the replay exits 1"
  assert_contains "$ERRTXT" "$CAP3_LINE" "AC7 MAX_FIX_ATTEMPTS=$bad with a config cap of 3: the BLOCKED line names 3"
  rm -f "$CONFIG"
  replay
  assert_eq "1" "$RC" "AC7 MAX_FIX_ATTEMPTS=$bad with no config file: the replay exits 1"
  assert_contains "$ERRTXT" "$CAP3_LINE" "AC7 MAX_FIX_ATTEMPTS=$bad with no config file: the table default 3 holds"
  # The real verb reads the whole config at once (--dump), a second shell path.
  bash "$VCS" record-attempt 42 adversarial --idempotency-key "adversarial-$HEAD_SHA" >/dev/null 2>"$ERR"; rc=$?
  assert_eq "1" "$rc" "AC7 MAX_FIX_ATTEMPTS=$bad with no config file: the record-attempt verb exits 1"
  assert_contains "$(cat "$ERR")" "$CAP3_LINE" "AC7 MAX_FIX_ATTEMPTS=$bad with no config file: the verb blocks at 3"
done
# A rejected value leaves a stricter file cap in place, not the table default.
export MAX_FIX_ATTEMPTS=abc
config_cap 2
assert_eq "2" "$(bash "$CFG_SH" limits.max_fix_attempts 2>/dev/null)" "AC7 an invalid value leaves the config file's stricter cap of 2"
unset MAX_FIX_ATTEMPTS

# ── #1688: a cap of N allows N rounds, and a refused round records nothing ───
export STUB_COMMENT_STORE="$SANDBOX/comments.json" STUB_CURRENT_USER=bot NOTIFY_LOG="$SANDBOX/notify.log"
printf '[]' > "$STUB_COMMENT_STORE"
cap_with_notify() {  # <max_fix_attempts>
  printf '{"comments": {"enabled": false}, "notifications": {"cmd": "echo sent >> \\"$NOTIFY_LOG\\""}, "limits": {"max_fix_attempts": %s}}\n' "$1" > "$CONFIG"
}
round() { export STUB_PR_HEAD_SHA="$(printf '%040d' "$1")"; : > "$NOTIFY_LOG"; fix_round; }
recorded() { grep -o 'talos:attempt stage=' "$STUB_COMMENT_STORE" | wc -l | tr -d ' '; }
cap_with_notify 3
for h in 1 2 3; do
  round "$h"
  assert_contains "$OUT" "verdict=redispatch" "AC12 cap 3: round $h runs"
done
round 4
assert_contains "$OUT" "verdict=block" "AC12 cap 3: the fourth round is refused"
assert_eq "3" "$(recorded)" "AC12 the refused round posts no attempt marker"
for field in reason=max-fix-attempts issue=42 pr=9 count=3 max=3; do
  assert_contains "$OUT" "$field" "AC13 the refusal's output holds $field"
done
said="$(python3 -I -c 'import json, sys; print(json.load(open(sys.argv[1]))[-1]["body"])' "$STUB_COMMENT_STORE")"
for word in "#42" "#9" "3 of 3" "limits.max_fix_attempts" "to 4"; do
  assert_contains "$said" "$word" "AC13 the refusal comment names $word"
done
assert_eq "1" "$(grep -c sent "$NOTIFY_LOG")" "AC13 the refusal sends one notification"
# `#9` is an issue or work item on GitLab and Azure DevOps: the PR is `!9` there.
fn="$(sed -n '/^_talos_attempt_refused() {/,/^}/p' "$TALOS")"
for p in gitlab:'!' azure:'!' github:'#'; do
  got="$( eval "$fn"; cfg() { printf '%s' "${p%%:*}"; }; _vcs() { cat "$4"; }
    _talos_warn() { :; }; SCRIPT_DIR="$SANDBOX/none" _CFG_CACHE_DIR="$SANDBOX"
    _talos_attempt_refused 42 9 'BLOCKED qa attempts (3) >= max_fix_attempts (3)' 2>/dev/null
    cat "$SANDBOX/body" )"
  assert_contains "$got" "(PR ${p#*:}9)" "AC13 on ${p%%:*} the refusal comment writes the PR as ${p#*:}9"
done
cp "$STUB_COMMENT_STORE" "$SANDBOX/refused.json"
cap_with_notify 4
for head in 4 5; do  # the refused head, then a new one
  cp "$SANDBOX/refused.json" "$STUB_COMMENT_STORE"
  round "$head"
  assert_contains "$OUT" "verdict=redispatch" "AC12 cap 4: one more round runs on head $head"
  round 6
  assert_contains "$OUT" "verdict=block" "AC12 cap 4: only one more round runs after head $head"
done

finish

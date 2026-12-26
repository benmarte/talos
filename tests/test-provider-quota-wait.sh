#!/usr/bin/env bash
# tests/test-provider-quota-wait.sh -- when every Claude pool is out of quota,
# `talos.sh run` ends on a provider-quota wait with retry_after_s (#1207):
#   AC1  quota on both API-credits pools, no fallback: the run prints
#        `stop action=wait reason=provider-quota retry_after_s=<s>` with a
#        positive integer and exits 0
#   AC2  retry_after_s is the seconds to the next local occurrence of the clock
#        time named by `resets <H|H:MM><am|pm>`; a quota failure naming no
#        reset emits 900
#   AC3  the exhausted run records the runner that ran as down in
#        .talos/providers.json with reason provider-quota and a down_until at
#        least the emitted retry_after_s seconds out
#   AC4  a second run inside the window prints the same wait line without
#        invoking the stub runner again and without a routing pass
#   AC5  the wait run writes no pipeline:blocked label and records no attempt
#   AC6  a non-quota task failure still ends dispatch-failed, exit 1
#   AC7  a chain exhaustion that is not quota still ends provider-failed, exit 1
# AC8 is prose: docs/reference.md describes the wait next to the rate-limited
# row of the run end-state table. The #1681 blocks at the end carry the ids of
# that issue's spec:
#   AC28  a limit on one model marks no runner down
#   AC29  `<window> limit reached` is a quota failure, `Retry limit reached` not
#   AC30  a listed fallback that cannot start: nothing is pushed
# Harness: `talos.sh run` driven on the stub vcs/hooks journal as
# tests/test-stage-rate-limit-1189.sh does, but with the REAL
# scripts/pipeline-agent.sh and the stub tests/stubs/claude runner as
# tests/test-runner-failover.sh does; the two API-credits pools are enabled
# with agents.claude_api_credits and a test key in the user-level .env the way
# tests/test-api-credits.sh does, agents.fallback empty. No GitHub call, no
# real LLM call. The reset clock time is picked at least two hours ahead so the
# AC4 window cannot lapse mid-test, and TALOS_NOW is not pinned on the runs
# whose retry_after_s is asserted (the providers.json clock is the wall clock).
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

# The sandbox repo encloses the sandbox HOME, and a user-level .env inside a
# git work tree is refused (the pipeline-secrets.sh trust check). Drop that
# repo and work from a project repo of its own, as tests/test-api-credits.sh
# does: HOME and TALOS_HOME sit outside every work tree, and the project repo
# is where providers.json lands.
rm -rf "${SANDBOX:?}/.git"
PROJ="$SANDBOX/proj"
TH="$SANDBOX/th"
mkdir -p "$PROJ" "$TH"
git -C "$PROJ" init -q
git -C "$PROJ" remote add origin git@github.com:acme/widget.git
cd "$PROJ" || exit 1
export TALOS_HOME="$TH"
KEYV="crk$RANDOM$RANDOM$RANDOM-$RANDOM"
printf 'CLAUDE_API_CREDITS_KEY=%s\n' "$KEYV" > "$TH/.env"
chmod 600 "$TH/.env"

export CLAUDE_CONFIG_DIR="$SANDBOX/cc" TALOS_RETRY_SLEEP_SCALE=0
GS="$SANDBOX/stub"
STUB_DIR="$SANDBOX/stub-journal"
export STUB_DIR
export RUNNER_LOG="$SANDBOX/runner.log"
mkdir -p "$GS" "$STUB_DIR" "$SANDBOX/templates" "$SANDBOX/agents"
cp "$TALOS_ROOT"/scripts/* "$GS/"
cp -R "$TALOS_ROOT/templates/prompts" "$SANDBOX/templates/"
cp -R "$TALOS_ROOT/templates/comments" "$SANDBOX/templates/"
cp -R "$TALOS_ROOT/agents/." "$SANDBOX/agents/"
# The vcs/hooks/status collaborators are stubbed to a journal (#1189 pattern);
# pipeline-agent.sh stays the real script: the classification, the
# providers.json write and the quota marker are what this test drives.
cat > "$SANDBOX/stub-body" <<'TALOS_stubbody1207Vq3Zk'
#!/usr/bin/env bash
d="${STUB_DIR:?}"
n="$(basename "$0" .sh)"; n="${n#pipeline-}"
if [ "$n" = "vcs" ]; then key="$1"; else key="$n"; fi
printf "%s %s\n" "$n" "$*" >> "$d/journal"
if [ "$key" = "list-prs" ] || [ "$key" = "list-needs-owner" ] || [ "$key" = "list-issues" ]; then printf "[]"; exit 0; fi
if [ "$n" = "hooks" ]; then cat > "$d/hooks.stdin"; fi
if [ "$n" = "notify" ] && [ "${3:-}" = "-" ]; then cat > "$d/notify.stdin"; fi
a1="${2:-}"
if [ -f "$d/$key.$a1" ]; then cat "$d/$key.$a1"; elif [ -f "$d/$key.out" ]; then cat "$d/$key.out"; fi
rc=0
if [ -f "$d/$key.$a1.rc" ]; then rc="$(cat "$d/$key.$a1.rc")"; elif [ -f "$d/$key.rc" ]; then rc="$(cat "$d/$key.rc")"; fi
exit "$rc"
TALOS_stubbody1207Vq3Zk
for s in pipeline-vcs.sh pipeline-notify.sh pipeline-hooks.sh pipeline-budget.sh pipeline-events.sh pipeline-status.sh; do
  cp "$SANDBOX/stub-body" "$GS/$s"
done
cat > "$GS/pipeline-criteria.sh" <<'TALOS_stubcrit1207Wm6Xd'
#!/usr/bin/env bash
printf "criteria %s\n" "$*" >> "${STUB_DIR:?}/journal"
exit 0
TALOS_stubcrit1207Wm6Xd
cat > "$GS/pipeline-status-file.sh" <<'TALOS_stubstatus1207Tn2Hp'
#!/usr/bin/env bash
cat "${STUB_DIR:?}/collect.json"
TALOS_stubstatus1207Tn2Hp
cat > "$GS/pipeline-worktree.sh" <<'TALOS_stubwt1207Ry8Gc'
#!/usr/bin/env bash
[ "$1" = pr-worktree ] && printf '%s\n' "${SANDBOX:?}"
[ "$1" != handoff ] || exit 1
exit 0
TALOS_stubwt1207Ry8Gc
export SANDBOX

LEASE="$PROJ/.git/talos-lease.ledger"
PROV="$PROJ/.talos/providers.json"
ERR="$SANDBOX/stderr"
journal() { cat "$STUB_DIR/journal" 2>/dev/null; }
claude_calls() { grep -c '^CLAUDE ARGS' "$RUNNER_LOG" 2>/dev/null || true; }

# fixture [AGENTS-JSON] -- issue 9 at the developer stage, the two API-credits
# pools on and no fallback unless the caller's agents JSON adds one. No state
# survives a fixture: no journal, no runner log, no providers.json, no lease.
fixture() {
  local agents="${1:-\"claude_api_credits\": true}"
  rm -rf "${STUB_DIR:?}" "${PROJ:?}/.talos" "${PROJ:?}/.git/talos"
  rm -f "$LEASE" "${LEASE:?}.lock.d" "$RUNNER_LOG"
  mkdir -p "$STUB_DIR"
  : > "$RUNNER_LOG"
  printf '%s' "{\"vcs\": {\"provider\": \"github\"}, \"issues\": {\"max_parallel\": 1, \"claim\": false}, \"roles\": {\"validator\": false, \"pm\": false, \"qa\": true, \"docs\": true, \"reviewer\": true, \"security\": true, \"adversarial\": true}, \"pr\": {\"draft\": false}, \"comments\": {\"enabled\": false}, \"verify\": {\"timeout_ms\": 600000, \"ci_wait_s\": 900}, \"agents\": {$agents}}" \
    > "$PROJ/talos.pipeline.json"
  printf '%s' '{"prs":[],"pr_total":0,"ignored":0,"blocked":[],"queued":[],"inflight":[9],"held":[],"owners":[],"capped":[]}' > "$STUB_DIR/collect.json"
  printf '{"number": 9, "title": "t", "body": "- [ ] an item", "state": "open", "labels": [{"name": "pipeline:dev"}], "comments": []}' \
    > "$STUB_DIR/view-issue.9"
  unset STUB_CLAUDE_EXIT STUB_CLAUDE_STDERR STUB_CLAUDE_STDOUT STUB_CLAUDE_HOOK \
        STUB_PI_EXIT STUB_PI_STDERR
}

rn() { OUT="$(bash "$GS/talos.sh" run --issue 9 --max-iterations 1 2>"$ERR")"; RC=$?; }
stop_line() { printf '%s\n' "$OUT" | grep '^stop '; }
# pq_s -- the provider-quota wait's retry_after_s from the run's output (empty
# when the run did not end on the wait).
pq_s() { printf '%s\n' "$OUT" | sed -n 's/^stop action=wait reason=provider-quota retry_after_s=\([0-9]\{1,\}\)$/\1/p'; }

# secs_to <clock> -- seconds from now to the next local occurrence of
# <H|H:MM><am|pm>, the same rule the implementation applies.
secs_to() {
  python3 -I -c 'import datetime, re, sys
m = re.search(r"(?i)^(1[0-2]|0?[1-9])(?::([0-5]\d))?\s*([ap])m$", sys.argv[1])
if not m:
    sys.exit("bad clock label: " + sys.argv[1])
h = int(m.group(1)); mi = int(m.group(2) or 0); ap = m.group(3).lower()
if ap == "p" and h != 12: h += 12
if ap == "a" and h == 12: h = 0
now = datetime.datetime.now().astimezone()
t = now.replace(hour=h, minute=mi, second=0, microsecond=0)
if t <= now: t += datetime.timedelta(days=1)
print(int((t - now).total_seconds()))' "$1"
}
# reset_clock <hours-ahead> [bare-hour] -- a clock time that far ahead, as the
# quota message would name it (at least an hour ahead so the window cannot
# lapse mid-test).
reset_clock() {
  python3 -I -c 'import datetime, sys
t = datetime.datetime.now() + datetime.timedelta(hours=int(sys.argv[1]))
if sys.argv[2] == "bare": t = t.replace(minute=0)
fmt = "%I%p" if sys.argv[2] == "bare" else "%I:%M%p"
print(t.strftime(fmt).lstrip("0").lower())' "$1" "${2:-min}"
}
# prov_row -- "<reason>\t<seconds left on the down mark>" for claude in
# providers.json (empty reason / -999999 when there is no entry).
prov_row() {
  python3 -I - "$PROV" <<'TALOS_prov1207Uz5Bn'
import datetime, json, sys
try:
    ent = json.load(open(sys.argv[1])).get("claude") or {}
except Exception:
    ent = {}
why = ent.get("reason", "")
rem = -999999
try:
    until = datetime.datetime.strptime(ent["down_until"], "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=datetime.timezone.utc)
    rem = int((until - datetime.datetime.now(datetime.timezone.utc)).total_seconds())
except Exception:
    pass
print("%s\t%s" % (why, rem))
TALOS_prov1207Uz5Bn
}

# The quota message: the real Claude Code shape, with a reset clock time.
RESET_TIME="$(reset_clock 2)"
QUOTA_MSG="You've hit your limit · resets $RESET_TIME"

# ── AC1 / AC2 / AC3 / AC5: the exhausted run ends on the wait ───────────────
fixture
export STUB_CLAUDE_STDERR="$QUOTA_MSG" STUB_CLAUDE_EXIT=1
lo="$(secs_to "$RESET_TIME")"
rn
hi="$(secs_to "$RESET_TIME")"
assert_eq "0" "$RC" "AC1 exit 0: the quota wait is a clean end, not a stop" "$(cat "$ERR")"
assert_eq "1" "$([ "$(printf '%s\n' "$OUT" | grep -c '^stop ')" -eq 1 ] && echo 1 || echo 0)" "AC1 exactly one stop line" "$(printf '%s\n' "$OUT" | head -n 20)"
s="$(pq_s "$OUT")"
assert_contains "$OUT" "stop action=wait reason=provider-quota retry_after_s=" "AC1 the provider-quota wait line" "$(printf '%s\n' "$OUT" | head -n 20)"
if [ -n "$s" ] && [ "$s" -ge 1 ] 2>/dev/null; then pass "AC1 retry_after_s is a positive integer ($s)"; else fail "AC1 retry_after_s is a positive integer" "got: '$s'"; fi
assert_eq "2" "$(claude_calls)" "AC1 both API-credits pools were attempted" "$(cat "$ERR")"
# AC2: the seconds to the named clock time (measured around the run).
if [ -n "$s" ] && [ "$s" -le "$lo" ] && [ "$s" -ge "$((hi - 5))" ] 2>/dev/null; then
  pass "AC2 retry_after_s is the seconds to the named reset ($s in [$((hi - 5)), $lo])"
else
  fail "AC2 retry_after_s is the seconds to the named reset" "got: '$s' expected in [$((hi - 5)), $lo]"
fi
# AC3: the runner that ran is recorded down until at least the emitted wait.
row="$(prov_row)"
assert_eq "provider-quota" "$(printf '%s' "$row" | cut -f1)" "AC3 claude is recorded down with reason provider-quota" "$row"
rem="$(printf '%s' "$row" | cut -f2)"
if [ "$rem" -ge "$((s - 30))" ] 2>/dev/null; then
  pass "AC3 down_until is at least the emitted retry_after_s out ($rem s left, $s s emitted)"
else
  fail "AC3 down_until is at least the emitted retry_after_s out" "left: $rem emitted: $s"
fi
# AC5: no pipeline:blocked on the issue or its PR, and no attempt recorded.
assert_not_contains "$(journal)" "--add pipeline:blocked" "AC5 neither the issue nor the PR is blocked" "$(journal)"
assert_not_contains "$(journal)" "record-attempt" "AC5 no attempt is recorded" "$(journal)"

# ── AC4: a second run inside the window waits before it dispatches ──────────
: > "$STUB_DIR/journal"; : > "$RUNNER_LOG"
rn
assert_eq "0" "$RC" "AC4 exit 0: the in-window run waits" "$(cat "$ERR")"
assert_contains "$OUT" "stop action=wait reason=provider-quota retry_after_s=" "AC4 the same wait line" "$(printf '%s\n' "$OUT" | head -n 20)"
s2="$(pq_s "$OUT")"
if [ -n "$s2" ] && [ "$s2" -ge 1 ] && [ "$s2" -le "$s" ] 2>/dev/null; then
  pass "AC4 retry_after_s is the remaining window ($s2 s, was $s s)"
else
  fail "AC4 retry_after_s is the remaining window" "got: '$s2' emitted before: $s"
fi
assert_eq "0" "$(claude_calls)" "AC4 the stub runner is not invoked again"
# No routing pass: the wait ends the run before `next` (vcs view-issue) or the
# collect read; only the run's own end-of-run bookkeeping may appear.
assert_not_contains "$(journal)" "vcs " "AC4 no routing pass: no next or collect read" "$(journal)"
assert_not_contains "$(journal)" "hooks pre_dispatch" "AC4 no stage dispatch" "$(journal)"

# ── AC2: a quota failure naming no reset waits the 900 s default ────────────
fixture
export STUB_CLAUDE_STDERR="You've hit your limit" STUB_CLAUDE_EXIT=1
rn
assert_eq "0" "$RC" "AC2 exit 0 with no reset named" "$(cat "$ERR")"
assert_eq "900" "$(pq_s "$OUT")" "AC2 a quota failure naming no reset emits retry_after_s=900" "$(printf '%s\n' "$OUT" | head -n 20)"

# AC2: the bare-hour form `resets <H><am|pm>`.
RESET_TIME2="$(reset_clock 3 bare)"
fixture
export STUB_CLAUDE_STDERR="You've hit your limit · resets $RESET_TIME2" STUB_CLAUDE_EXIT=1
lo2="$(secs_to "$RESET_TIME2")"
rn
hi2="$(secs_to "$RESET_TIME2")"
s3="$(pq_s "$OUT")"
if [ -n "$s3" ] && [ "$s3" -le "$lo2" ] && [ "$s3" -ge "$((hi2 - 5))" ] 2>/dev/null; then
  pass "AC2 the bare-hour form resolves to the named clock time ($s3 in [$((hi2 - 5)), $lo2])"
else
  fail "AC2 the bare-hour form resolves to the named clock time" "got: '$s3' expected in [$((hi2 - 5)), $lo2]"
fi

# ── AC6: a plain task failure is not a quota wait ────────────────────────────
fixture
export STUB_CLAUDE_STDERR="the task failed: the spec is unreadable" STUB_CLAUDE_EXIT=1
rn
assert_eq "1" "$RC" "AC6 exit 1: a task failure is still a failed run" "$(cat "$ERR")"
assert_contains "$OUT" "reason=dispatch-failed role=developer" "AC6 a non-quota error still ends dispatch-failed" "$(printf '%s\n' "$OUT" | head -n 20)"
assert_not_contains "$OUT" "reason=provider-quota" "AC6 a plain task failure is not a quota wait"

# ── AC7: a chain exhaustion that is not quota keeps the #418 contract ───────
# Both runners exit 75 (the provider contract): the chain exhausts with the
# final classification provider:exit75, which is not a quota wait.
fixture '"claude_api_credits": true, "fallback": ["pi"]'
export STUB_CLAUDE_EXIT=75 STUB_PI_EXIT=75
rn
assert_eq "1" "$RC" "AC7 exit 1: an exhausted chain is still a failed run" "$(cat "$ERR")"
assert_eq "stop reason=provider-failed rc=69 role=developer" "$(stop_line)" "AC7 a non-quota chain exhaustion still ends provider-failed" "$(printf '%s\n' "$OUT" | head -n 20)"
assert_not_contains "$OUT" "reason=provider-quota" "AC7 a non-quota exhaustion is not a quota wait"

# A quota wait retries the stage too. An already-written stage must stop,
# whether the write happened before failover or on the very last pool.
for shape in single primary fallback plan; do
  case "$shape" in
    single)   fixture '"claude_api_credits": false' ;;
    primary)  fixture '"fallback": ["pi"]' ;;
    fallback) fixture '"runner": "pi", "fallback": ["claude"]'; export STUB_PI_EXIT=75 ;;
    plan)     fixture ;;
  esac
  export STUB_CLAUDE_STDERR="$QUOTA_MSG" STUB_CLAUDE_EXIT=1
  export STUB_CLAUDE_HOOK='echo comment-issue >> "$TALOS_WRITE_LOG"'
  if [ "$shape" = plan ]; then
    export STUB_CLAUDE_HOOK='[ -n "${ANTHROPIC_API_KEY:-}" ] || echo comment-issue >> "$TALOS_WRITE_LOG"'
  fi
  rn
  assert_eq "1" "$RC" "$shape: quota after a write fails the run" "$(cat "$ERR")"
  assert_eq "stop reason=provider-failed rc=69 role=developer" "$(stop_line)" "$shape: no quota wait after a write"
  assert_contains "$(cat "$ERR")" "talos:failover-refused role=developer runner=claude reason=wrote:comment-issue" "$shape: the driver reports the refusal"
  assert_not_contains "$(prov_row)" "provider-quota" "$shape: no quota wait on the next run"
  assert_not_contains "$(journal)" "record-attempt" "$shape: refusal is not a verdict"
  if [ "$shape" = primary ]; then
    assert_eq 0 "$(grep -c '^PI ARGS' "$RUNNER_LOG")" "primary: the fallback did not run"
  fi
done

# ── #1681 AC28: a limit on one model leaves the runner's other models usable ─
_reset="$(LC_ALL=C python3 -I -c 'import datetime; t = datetime.datetime.now() + datetime.timedelta(days=2); print(t.strftime("%b ") + str(t.day))') at 11pm"
fixture
export STUB_CLAUDE_STDERR="You've hit your Opus limit · resets $_reset" STUB_CLAUDE_EXIT=1
rn
assert_contains "$OUT" "stop action=wait reason=provider-quota retry_after_s=" "AC28 the run that hit it waits" "$(cat "$ERR")"
assert_eq "" "$(prov_row | cut -f1)" "AC28 a limit on one model leaves no claude row"
fixture
export STUB_CLAUDE_STDERR="You've hit your limit · resets $_reset" STUB_CLAUDE_EXIT=1
rn
assert_eq "provider-quota" "$(prov_row | cut -f1)" "AC28 the account-wide wording still does" "$(cat "$ERR")"

# Exercise the real queue, agent and row writer. The sibling's successful
# developer turn advances the fake provider to the reset, without a sleep.
# Review dispatch reads its trusted role profile from the base branch.
git commit -qm base --allow-empty && git push -q "$SANDBOX_ORIGIN_REPO" HEAD:refs/heads/main || exit 1
model_queue() {
  fixture '"model":"sonnet","roles":{"adversarial":{"model":"opus"}},"capture_usage":false'
  printf '%s' '{"prs":[{"n":12,"issue":8,"head":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","stage":"adversarial","owner":false}],"pr_total":1,"inflight":[9],"queued":[],"held":[],"owners":[],"blocked":[],"capped":[],"ignored":0}' > "$STUB_DIR/collect.json"
  printf '%s' '{"number":8,"title":"review","body":"- [ ] an item","state":"open","labels":[]}' > "$STUB_DIR/view-issue.8"
  printf '%s' '{"state":"open","labels":[]}' > "$STUB_DIR/view-pr.12"
  printf '%s' aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa > "$STUB_DIR/pr-head.12"
  printf '%s' bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb > "$STUB_DIR/pr-head.13"
  printf 'open\n' > "$STUB_DIR/pr-state.12"
}
model_queue
export STUB_CLAUDE_HOOK='
echo "$TALOS_ROLE:$TALOS_MODEL" >> "$STUB_DIR/order"
case "$TALOS_ROLE" in
  adversarial)
    if [ "$(grep -c ^developer "$STUB_DIR/order")" -lt 2 ]; then
      echo "You have hit your Opus limit" >&2; exit 1
    fi
    echo "CLEAR: reviewed" ;;
  developer)
    cp .talos/providers.json "$STUB_DIR/before-reset"
    sed -E "s/\"down_until\": \"[^\"]*\"/\"down_until\": \"2000-01-01T00:00:00Z\"/" "$STUB_DIR/before-reset" > .talos/providers.json
    echo "https://github.com/acme/widget/pull/13" ;;
esac'
# Stop a broken implementation at its first wait rather than sleeping 900s.
mkdir -p "$SANDBOX/no-wait"
cat > "$SANDBOX/no-wait/sleep" <<'SLEEP'
#!/bin/sh
if grep -q '^wait-retry ' "$SANDBOX/stderr"; then
  bash "$SANDBOX/stub/talos.sh" run --stop >/dev/null
else
  /bin/sleep "$@"
fi
SLEEP
chmod +x "$SANDBOX/no-wait/sleep"
OUT="$(PATH="$SANDBOX/no-wait:$PATH" TALOS_RETRY_SLEEP_SCALE=1 bash "$GS/talos.sh" run --wait-retry --max-iterations 3 2>"$ERR")"
assert_eq "adversarial:opus developer:sonnet adversarial:opus developer:sonnet adversarial:opus " "$(tr '\n' ' ' < "$STUB_DIR/order")" \
  "AC20 a model reset parks only the affected issue and the queue takes it back" "$OUT $(cat "$ERR")"
assert_not_contains "$(cat "$ERR")" "wait-retry sleep=" "AC20 no sleep while another model can work"
assert_contains "$(cat "$STUB_DIR/before-reset")" "model:bare:claude:opus" "AC20 the model has its own row"

model_queue
STUB_CLAUDE_EXIT=1 STUB_CLAUDE_STDERR="You have hit your Opus limit" bash "$GS/pipeline-agent.sh" adversarial test >/dev/null 2>&1
assert_contains "$(bash "$GS/talos.sh" next --issue 8)" "model=opus" "AC20 next names the limited model"
assert_contains "$(bash "$GS/talos.sh" next --issue 8)" "until=" "AC20 next names the reset"
bash "$GS/pipeline-agent.sh" developer test >/dev/null 2>&1
assert_contains "$(cat "$PROV")" "model:bare:claude:opus" "AC21 a different model cannot clear the mark"
bash "$GS/pipeline-agent.sh" adversarial test >/dev/null 2>&1
assert_not_contains "$(cat "$PROV")" "model:bare:claude:opus" "AC21 success clears just its own mark"
STUB_CLAUDE_EXIT=1 STUB_CLAUDE_STDERR="You have hit your limit" bash "$GS/pipeline-agent.sh" adversarial test >/dev/null 2>&1
assert_contains "$(bash "$GS/talos.sh" next)" "reason=provider-quota" "AC21 an account reset holds both models"

# ── #1695: a role with no model named runs on a default Talos cannot know ─────
# marks <key>=<seconds left>...: the only rows in providers.json.
marks() {
  mkdir -p "$PROJ/.talos"
  python3 -I - "$PROV" "$@" <<'TALOS_marks1695Gk7Yd'
import datetime, json, sys
now = datetime.datetime.now(datetime.timezone.utc)
rows = {}
for item in sys.argv[2:]:
    key, _, left = item.partition("=")
    until = now + datetime.timedelta(seconds=int(left))
    rows[key] = {"down_until": until.strftime("%Y-%m-%dT%H:%M:%SZ"), "reason": "provider-quota"}
with open(sys.argv[1], "w") as f:
    json.dump(rows, f)
TALOS_marks1695Gk7Yd
}
avail() { bash "$GS/pipeline-agent.sh" --availability "$1" 2>"$ERR"; }
_other='"profiles":{"other":{"runner":"claude","mode":"native"}}'
_roles='"capture_usage":false,"roles":{"adversarial":{"model":"opus"},"docs":{"model":"haiku"}}'
fixture "$_roles,$_other"
marks model:bare:claude:opus=1000 model:bare:claude:sonnet=5000
out="$(avail developer)"
assert_contains "$out" "action=wait reason=provider-quota" "#1695 the default model honors a model cooldown" "$(cat "$ERR")"
assert_contains "$out" "account=model:bare:claude:sonnet" "#1695 with several limits it waits for the last one"
assert_contains "$(avail adversarial)" "account=model:bare:claude:opus" "#1695 a named model waits for its own limit only"
assert_eq "ready bare:claude" "$(avail docs)" "#1695 another named model is not held" "$(cat "$ERR")"
assert_eq "" "$(python3 -I "$GS/pipeline-admission.py" default "$PROV" bare:claude)" \
  "#1695 a model cooldown does not hold a run before a role is known"
marks model:profile:other:claude:opus=1000 model:bare:claude:opus=-10
assert_eq "ready bare:claude" "$(avail developer)" "#1695 another connection's limit and an expired one do not hold it" "$(cat "$ERR")"
fixture "$_roles,$_other,\"fallback\":[\"other\"]"
marks model:bare:claude:opus=1000
assert_eq "ready profile:other:claude" "$(avail developer)" "#1695 a fallback connection without a limit is used" "$(cat "$ERR")"

# ── #1681 AC29: the wording an older CLI and other windows use ───────────────
for _msg in "5-hour limit reached · resets $RESET_TIME" "Weekly limit reached"; do
  fixture
  export STUB_CLAUDE_STDERR="$_msg" STUB_CLAUDE_EXIT=1
  rn
  assert_contains "$OUT" "stop action=wait reason=provider-quota retry_after_s=" "AC29 '${_msg%% · *}' is the wait" "$(cat "$ERR")"
done
fixture
export STUB_CLAUDE_STDERR="Retry limit reached, so I stopped" STUB_CLAUDE_EXIT=1
rn
assert_contains "$OUT" "reason=dispatch-failed role=developer" "AC29 'Retry limit reached' is a task failure" "$(cat "$ERR")"

# ── #1681 AC30: a fallback that is listed but cannot start ───────────────────
# `custom` with no agents.runner_cmd. The real worktree script, and a remote that
# takes a push.
cp "$TALOS_ROOT/scripts/pipeline-worktree.sh" "$GS/"
{ printf '%s\n' '#!/usr/bin/env bash' "[ \"\$1\" != forbidden-files-judge ] || exec bash '$TALOS_ROOT/scripts/pipeline-vcs.sh' \"\$@\""; cat "$SANDBOX/stub-body"; } > "$GS/pipeline-vcs.sh"
git init -q --bare "$SANDBOX/origin.git"
git remote set-url origin "$SANDBOX/origin.git"
printf '.talos/\ntalos.pipeline.json\n' >> .git/info/exclude
git checkout -q -b main 2>/dev/null
printf 'one\n' > work.txt; git add work.txt; git commit -qm init; git push -q origin main
git branch fix/issue-9-x; git push -q origin fix/issue-9-x
fixture '"claude_api_credits": false, "fallback": ["custom"]'
export STUB_CLAUDE_STDERR="$QUOTA_MSG" STUB_CLAUDE_EXIT=1
export STUB_CLAUDE_HOOK='git checkout -q fix/issue-9-x; printf "two\n" >> work.txt'
rn
assert_contains "$OUT" "stop action=wait reason=provider-quota" "AC30 the run ends on the wait" "$(cat "$ERR")"
assert_eq "$(git rev-parse main)" "$(git -C "$SANDBOX/origin.git" rev-parse refs/heads/fix/issue-9-x)" "AC30 the remote branch head is unchanged" "$(cat "$ERR")"
assert_eq "|refs/talos/wip/9/developer" "$(git status --porcelain)|$(git for-each-ref --format='%(refname)' refs/talos)" "AC30 the work is saved by the run"

# ── #1681 AC32: restored work is never committed or pushed by the agent script ─
# The next developer gets that work back; its agent is killed, or its chain ends
# on a provider error that is no usage limit.
for _case in 'killed:' 'a failed chain:"pi"'; do
  _how="${_case%%:*}"
  fixture '"claude_api_credits": false, "fallback": ['"${_case#*:}"']'
  if [ "$_how" = killed ]; then export STUB_CLAUDE_HOOK='kill -TERM $$'
  else export STUB_CLAUDE_EXIT=75 STUB_PI_EXIT=75; fi
  rn
  assert_eq "$(git rev-parse main)" "$(git -C "$SANDBOX/origin.git" rev-parse refs/heads/fix/issue-9-x)" "AC32 $_how: the restored work is not pushed" "$(cat "$ERR")"
  assert_eq "|refs/talos/wip/9/developer two" "$(git status --porcelain)|$(git for-each-ref --format='%(refname)' refs/talos) $(git show refs/talos/wip/9/developer:work.txt | tail -n 1)" "AC32 $_how: it is under the ref again, the checkout is clean" "$(cat "$ERR")"
done

# ── #1681 AC38: a checkout the save cannot cover, no fallback that can start ──
# The run stores nothing there, so the checkpoint pushes the work, as before.
git update-ref -d refs/talos/wip/9/developer
git init -q nest; git -C nest -c user.name=t -c user.email=t@t commit -q --allow-empty -m nest
fixture '"claude_api_credits": false, "fallback": ["custom"]'
export STUB_CLAUDE_STDERR="$QUOTA_MSG" STUB_CLAUDE_EXIT=1
export STUB_CLAUDE_HOOK='git checkout -q fix/issue-9-x; printf "two\n" >> work.txt'
rn
assert_contains "$OUT" "stop action=wait reason=provider-quota" "AC38 nested repository: the run ends on the wait" "$(cat "$ERR")"
assert_eq "two|" "$(git -C "$SANDBOX/origin.git" show refs/heads/fix/issue-9-x:work.txt | tail -n 1)|$(git for-each-ref --format='%(refname)' refs/talos)" "AC38 nested repository: the work is pushed by the checkpoint" "$(cat "$ERR")"

finish

#!/usr/bin/env bash
# test-budget-guard.sh -- covers issue #382 (sub-task 5 of epic #334):
# scripts/pipeline-budget.sh check, the opt-in per-issue token guard.
#   (a) limit unset / 0 / invalid / out of range -> no output, exit 0, and the
#       events log is never read (stub pipeline-events.sh + marker file; a
#       chmod 000 log as a second check, skipped as root)
#   (b) ok / warn / exceeded thresholds against limit 4000000, warn_at 0.8
#   (c) a budget-blocked event grants one more full limit; the marker event is
#       not counted in unrecorded
#   (d) no log / no events for N / events tool failure -> unknown, exit 0
#   (e) usage errors exit 2 (non-numeric or empty N, unknown args)
#   (f) --json fields, warn_at parsed as a float (1.0, 1e-05), leading zeros
#   (g) read-only (log byte-identical), never calls pipeline-vcs.sh, -I python
#   (h) a 10k-event log answers well under CI headroom
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

unset TALOS_BUDGET_STRICT
BUDGET="$TALOS_ROOT/scripts/pipeline-budget.sh"
ERR="$SANDBOX/err.txt"

set_cfg() { printf '%s\n' "$1" > talos.pipeline.json; }
# reset_log -- empty the sandbox events log (guarded: only ever the sandbox's).
reset_log() { [ -n "${SANDBOX:-}" ] && rm -rf "${SANDBOX:?}/.git/talos"; }
# seed ISSUE ROLE TOKENS [EVENT] -- append one event line (TOKENS "null" = unrecorded).
# (printf, not a python3 per event: ISSUE and TOKENS are plain integers or null.)
seed() {
  mkdir -p .git/talos
  printf '{"ts": "2026-10-03T00:00:00Z", "event": "%s", "role": "%s", "issue": %s, "pr": null, "verdict": "PASS", "tokens": %s, "tool_uses": null, "duration_s": null}\n' \
    "${4:-qa}" "$2" "$1" "$3" >> .git/talos/events.jsonl
}
# run_check <args...> -- stdout in $OUT, rc in $RC, stderr in $ERR.
run_check() { OUT="$(bash "$BUDGET" "$@" 2>"$ERR")"; RC=$?; }

set_cfg '{"limits": {"tokens_per_issue": 4000000, "warn_at": 0.8}}'

# ── (b) thresholds ──────────────────────────────────────────────────────────
reset_log; seed 7 dev 3100000
run_check check --issue 7
assert_eq "talos:budget ok issue=7 used=3100000 limit=4000000 effective=4000000 pct=77 unrecorded=0" "$OUT" "3.1M: ok line"
assert_eq "0" "$RC" "3.1M: exit 0"

reset_log; seed 7 dev 3300000
run_check check --issue 7
assert_eq "talos:budget warn issue=7 used=3300000 limit=4000000 effective=4000000 pct=82 unrecorded=0" "$OUT" "3.3M: warn line"
assert_eq "0" "$RC" "3.3M: exit 0"

reset_log; seed 7 dev 3200000
run_check check --issue 7
assert_contains "$OUT" "talos:budget warn" "exactly warn_at x effective (3.2M) is warn"

reset_log; seed 7 dev 4000000
run_check check --issue 7
assert_eq "talos:budget exceeded issue=7 used=4000000 limit=4000000 effective=4000000 pct=100 unrecorded=0" "$OUT" "4.0M: exceeded line"
assert_eq "1" "$RC" "4.0M: exit 1"

# Tokens sum across roles and rows; other issues are not counted.
reset_log; seed 7 dev 1000000; seed 7 qa 1000000; seed 8 dev 9000000
run_check check --issue 7
assert_contains "$OUT" "used=2000000 " "used sums every role for the issue only"

# ── (c) grants ──────────────────────────────────────────────────────────────
reset_log; seed 7 dev 4000000; seed 7 orchestrator null budget-blocked
run_check check --issue 7
assert_eq "talos:budget ok issue=7 used=4000000 limit=4000000 effective=8000000 pct=50 unrecorded=0" "$OUT" "one budget-blocked grant: 4.0M is ok against 8M (marker not in unrecorded)"
assert_eq "0" "$RC" "one grant: exit 0"

seed 7 orchestrator null budget-blocked
seed 7 dev 8000000
run_check check --issue 7
assert_contains "$OUT" "talos:budget exceeded issue=7 used=12000000 limit=4000000 effective=12000000" "two grants: effective is limit x 3"
assert_eq "1" "$RC" "two grants, used at effective: exit 1"

reset_log; seed 7 dev 100; seed 8 orchestrator null budget-blocked
run_check check --issue 7
assert_contains "$OUT" "effective=4000000" "another issue's grant does not count"

# unrecorded counts null-token events, not the orchestrator marker.
reset_log; seed 7 dev 500; seed 7 reviewer null; seed 7 security null; seed 7 orchestrator null budget-blocked
run_check check --issue 7
assert_contains "$OUT" "unrecorded=2" "unrecorded=2 (two null stage events, marker excluded)"

# ── (d) unknown ─────────────────────────────────────────────────────────────
reset_log
run_check check --issue 7
assert_eq "talos:budget unknown issue=7 reason=no-events" "$OUT" "no log: unknown"
assert_eq "0" "$RC" "no log: exit 0"

seed 8 dev 500
run_check check --issue 7
assert_eq "talos:budget unknown issue=7 reason=no-events" "$OUT" "no events for N: unknown"

reset_log; seed 7 orchestrator null budget-blocked
run_check check --issue 7
assert_eq "talos:budget unknown issue=7 reason=no-events" "$OUT" "only a budget-blocked marker reads as no-events"
assert_eq "0" "$RC" "marker-only: exit 0"

run_check check --issue 7 --json
assert_eq "unknown" "$(printf '%s' "$OUT" | python3 -c 'import json,sys; print(json.load(sys.stdin)["status"])')" "unknown --json status"

# Events tool failing (outside a git repo) never blocks.
NOGIT="$SANDBOX/nogit"; mkdir -p "$NOGIT"
cp talos.pipeline.json "$NOGIT/talos.pipeline.json"
OUT="$(cd "$NOGIT" && GIT_CEILING_DIRECTORIES="$SANDBOX" bash "$BUDGET" check --issue 7 2>"$ERR")"; RC=$?
assert_eq "0" "$RC" "not a git repo: exit 0"
assert_contains "$OUT" "talos:budget unknown issue=7" "not a git repo: unknown"

# ── (e) usage ───────────────────────────────────────────────────────────────
for bad in "" "abc" "7x" "-1" "1.5" "--json"; do
  run_check check --issue "$bad"
  assert_eq "2" "$RC" "usage: --issue '$bad' exits 2"
  assert_eq "" "$OUT" "usage: --issue '$bad' prints nothing on stdout"
done
run_check check;                       assert_eq "2" "$RC" "usage: missing --issue exits 2"
run_check check --issue;               assert_eq "2" "$RC" "usage: --issue without value exits 2"
run_check;                             assert_eq "2" "$RC" "usage: no subcommand exits 2"
run_check bogus --issue 7;             assert_eq "2" "$RC" "usage: unknown subcommand exits 2"
run_check check --issue 7 --bogus;     assert_eq "2" "$RC" "usage: unknown option exits 2"
# A usage error is reported even when the guard is off.
set_cfg '{"agents": {"runner": "claude"}}'
run_check check --issue abc
assert_eq "2" "$RC" "usage error exits 2 with the guard off"
set_cfg '{"limits": {"tokens_per_issue": 4000000, "warn_at": 0.8}}'

# ── (f) --json, warn_at parsing, leading zeros ──────────────────────────────
reset_log; seed 7 dev 3300000; seed 7 reviewer null
run_check check --issue 7 --json
assert_eq "0" "$RC" "--json warn: exit 0"
J="$(printf '%s' "$OUT" | python3 -c '
import json, sys
d = json.load(sys.stdin)
print(d["status"], d["issue"], d["used"], d["limit"], d["effective"], d["pct"], d["unrecorded"])')"
assert_eq "warn 7 3300000 4000000 4000000 82 1" "$J" "--json carries the same fields as the line"
reset_log; seed 7 dev 4000000
run_check check --issue 7 --json
assert_eq "1" "$RC" "--json exceeded: exit 1"

reset_log; seed 7 dev 3999999
set_cfg '{"limits": {"tokens_per_issue": 4000000, "warn_at": 1}}'
run_check check --issue 7
assert_contains "$OUT" "talos:budget ok " "warn_at 1 (prints 1.0): just under the limit is ok"
reset_log; seed 7 dev 4000000
run_check check --issue 7
assert_contains "$OUT" "talos:budget exceeded " "warn_at 1: at the limit is exceeded"
set_cfg '{"limits": {"tokens_per_issue": 4000000, "warn_at": 0.00001}}'
reset_log; seed 7 dev 40
run_check check --issue 7
assert_contains "$OUT" "talos:budget warn " "warn_at 1e-05 parsed as a number"
set_cfg '{"limits": {"tokens_per_issue": 4000000}}'
reset_log; seed 7 dev 3200000
run_check check --issue 7
assert_contains "$OUT" "talos:budget warn " "warn_at unset defaults to 0.8"
set_cfg '{"limits": {"tokens_per_issue": 4000000, "warn_at": 5}}'
run_check check --issue 7
assert_contains "$OUT" "talos:budget warn " "invalid warn_at falls back to 0.8"
set_cfg '{"limits": {"tokens_per_issue": 4000000, "warn_at": 0.8}}'

reset_log; seed 7 dev 3300000
run_check check --issue 007
assert_contains "$OUT" "talos:budget warn issue=7 " "leading zeros normalise (007 -> 7)"

# ── (a) guard off: silent no-op that never reads the log ────────────────────
STUBDIR="$SANDBOX/scripts-copy"
cp -R "$TALOS_ROOT/scripts" "$STUBDIR"
MARKER="$SANDBOX/events-called"
cat > "$STUBDIR/pipeline-events.sh" <<STUB
#!/usr/bin/env bash
: > "$MARKER"
exit 0
STUB
chmod +x "$STUBDIR/pipeline-events.sh"

off_case() {  # $1=label $2=config json
  set_cfg "$2"; rm -f "$MARKER"
  OUT="$(bash "$STUBDIR/pipeline-budget.sh" check --issue 7 2>"$ERR")"; RC=$?
  assert_eq "" "$OUT" "$1: no stdout"
  assert_eq "0" "$RC" "$1: exit 0"
  if [ -e "$MARKER" ]; then fail "$1: events log was not read" "marker exists"; else pass "$1: events log was not read"; fi
}
off_case "limit unset" '{"agents": {"runner": "claude"}}'
off_case "limit 0" '{"limits": {"tokens_per_issue": 0}}'
off_case "limit invalid (negative)" '{"limits": {"tokens_per_issue": -5}}'
off_case "limit invalid (string)" '{"limits": {"tokens_per_issue": "lots"}}'
off_case "limit out of range (1e300)" '{"limits": {"tokens_per_issue": 1e300}}'
assert_contains "$(cat "$ERR")" "tokens_per_issue" "out of range: one warning names the key"
assert_eq "1" "$(wc -l < "$ERR" | tr -d ' ')" "out of range: exactly one warning line"
off_case "limit just above the cap" '{"limits": {"tokens_per_issue": 1000000000000001}}'
OUT="$(bash "$STUBDIR/pipeline-budget.sh" check --issue 7 --json 2>/dev/null)"
assert_eq "" "$OUT" "guard off with --json: still no output"

set_cfg '{"limits": {"tokens_per_issue": 1000000000000000}}'; rm -f "$MARKER"
bash "$STUBDIR/pipeline-budget.sh" check --issue 7 >/dev/null 2>&1
if [ -e "$MARKER" ]; then pass "limit at the cap (10^15) is a valid limit"; else fail "limit at the cap (10^15) is a valid limit"; fi
set_cfg '{"limits": {"tokens_per_issue": 4000000}}'; rm -f "$MARKER"
bash "$STUBDIR/pipeline-budget.sh" check --issue 7 >/dev/null 2>&1
if [ -e "$MARKER" ]; then pass "limit set: the events tool is consulted"; else fail "limit set: the events tool is consulted"; fi

# Second check: an unreadable log with the guard off. Skipped as root.
set_cfg '{"agents": {"runner": "claude"}}'
reset_log; seed 7 dev 1
if [ "$(id -u)" -ne 0 ]; then
  chmod 000 .git/talos/events.jsonl
  run_check check --issue 7
  assert_eq "" "$OUT" "chmod 000 log, guard off: no stdout"
  assert_eq "0" "$RC" "chmod 000 log, guard off: exit 0"
  assert_eq "" "$(cat "$ERR")" "chmod 000 log, guard off: no stderr"
  chmod 644 .git/talos/events.jsonl
else
  pass "chmod 000 check skipped (running as root)"
fi

# ── (i) per-attempt validation and strict coverage ─────────────────────────
set_cfg '{"limits": {"tokens_per_issue": 4000000, "warn_at": 0.8}}'
reset_log; seed 7 dev 1000; seed 7 dev -999999999; seed 7 dev 0.25; seed 7 reviewer NaN
run_check check --issue 7
assert_eq "talos:budget ok issue=7 used=1000 limit=4000000 effective=4000000 pct=0 unrecorded=3" "$OUT" "invalid counts cannot erase valid usage for the same role"
assert_eq "0" "$RC" "incomplete usage by default: exit 0"

export TALOS_BUDGET_STRICT=1
run_check check --issue 7 --before-dispatch --json
assert_eq "1" "$RC" "strict: partial usage blocks another dispatch"
assert_contains "$OUT" '"reason": "usage-unrecorded"' "strict: a coverage gap is not a known overage"
assert_contains "$OUT" '"used": 1000' "strict: still reports the recorded subtotal"
reset_log
run_check check --issue 7 --before-dispatch
assert_eq "0" "$RC" "strict: first dispatch in a new checkout is allowed"
TALOS="$TALOS_ROOT/scripts/talos.sh"
out="$(bash "$TALOS" prompt validator --issue 72 2>"$ERR")"; rc=$?
assert_eq "0" "$rc" "strict: first prompt starts without prior usage"
pf="$(printf '%s\n' "$out" | sed -n 's/^prompt_file=//p')"
[ -z "$pf" ] || rm -f "$pf"
seed 73 developer null stage_complete
seed 74 developer 4000000 stage_complete
before="$(cksum < .git/talos/events.jsonl)"
for pair in 73:budget-unknown 74:budget-exceeded; do
  out="$(bash "$TALOS" prompt validator --issue "${pair%:*}" 2>"$ERR")"; rc=$?
  assert_eq "1|stop reason=${pair#*:}" "$rc|$out" "strict: pre-dispatch refusal for $pair"
done
out="$(bash "$TALOS" gate fix-round 73 qa --pr 9 2>"$ERR")"; rc=$?
assert_eq "1|stop reason=budget-unknown" "$rc|$out" "strict: missing usage stops a fix round without an overage grant"
assert_eq "$before" "$(cksum < .git/talos/events.jsonl)" "strict: refusal neither starts a stage nor grants another budget"
reset_log
seed 8 dev null
run_check check --issue 7 --before-dispatch
assert_eq "0" "$RC" "strict: another issue's missing usage is irrelevant"
run_check check --issue 7
assert_eq "1" "$RC" "strict: a fix round needs evidence of previous usage"
seed 7 qa null stage_complete
run_check check --issue 7 --before-dispatch
assert_eq "1" "$RC" "strict: no known usage blocks"
assert_not_contains "$OUT" "used=0" "strict: no known usage is not zero"
reset_log; seed 7 qa 0 stage_complete
run_check check --issue 7 --before-dispatch
assert_eq "0" "$RC" "strict: recorded zero is allowed"
assert_contains "$OUT" "used=0 " "strict: recorded zero is shown"

cat >> .git/talos/events.jsonl <<'JSON'
{"issue":7,"event":"stage_start","role":"orchestrator","stage":"developer","dispatch_id":"1"}
{"issue":7,"event":"stage_attempt","role":"developer","runner":"custom","model":"local","tokens":1000000}
JSON
run_check check --issue 7 --before-dispatch
assert_eq "1" "$RC" "strict: failed attempt is not a completion of the started dispatch"
cat >> .git/talos/events.jsonl <<'JSON'
{"issue":7,"event":"stage_complete","role":"developer","dispatch_id":"1","runner":"claude","model":"sonnet","tokens":2000000,"cache_read_tokens":5000000}
{"issue":7,"event":"developer","role":"developer","dispatch_id":"1","pr":9,"tokens":null}
JSON
run_check check --issue 7 --before-dispatch
assert_eq "0" "$RC" "strict: usage-less done verdict folds into its completion"
assert_contains "$OUT" "used=3000000 " "strict: custom retry and named completion counted once without cache reads"
seed 7 qa null stage_attempt
seed 7 qa 12 stage_complete
run_check check --issue 7 --before-dispatch
assert_eq "1" "$RC" "strict: successful retry cannot hide an unknown earlier attempt"
assert_contains "$OUT" "unrecorded=1" "strict: only the missing attempt is unrecorded"
seed 7 qa 1000000 stage_complete
run_check check --issue 7 --before-dispatch
assert_contains "$OUT" "talos:budget exceeded" "strict: known overage takes precedence over missing usage"
reset_log; mkdir -p .git/talos
for i in 1 2; do
  printf '%s\n' '{"issue":7,"event":"stage_start","role":"orchestrator","stage":"qa"}' >> .git/talos/events.jsonl
done
seed 7 qa 0 stage_complete
run_check check --issue 7 --before-dispatch
assert_eq "1" "$RC" "strict: one completion cannot cover two legacy starts"
assert_contains "$OUT" "unrecorded=1" "strict: one legacy start still has no usage"
reset_log; seed 7 qa 0
printf 'truncated\n' >> .git/talos/events.jsonl
run_check check --issue 7 --before-dispatch
assert_eq "1" "$RC" "strict: unreadable record prevents proof of complete coverage"
reset_log; seed 7 qa 0
set_cfg '{"limits":{"tokens_per_issue":100},"events":{"enabled":false}}'
run_check check --issue 7 --before-dispatch
assert_eq "1" "$RC" "strict: disabled logging cannot rely on a stale log"
assert_contains "$OUT" "reason=events-unavailable" "strict: disabled log reason"
set_cfg '{}'
run_check check --issue 7 --before-dispatch
assert_eq "0" "$RC" "strict: no configured budget stays off"
assert_eq "" "$OUT" "strict: no configured budget stays silent"
unset TALOS_BUDGET_STRICT

# ── (g) read-only, no vcs calls, python -I ──────────────────────────────────
set_cfg '{"limits": {"tokens_per_issue": 4000000, "warn_at": 0.8}}'
reset_log; seed 7 dev 3300000; seed 7 orchestrator null budget-blocked
BEFORE="$(cksum < .git/talos/events.jsonl)"
run_check check --issue 7
run_check check --issue 7 --json
assert_eq "$BEFORE" "$(cksum < .git/talos/events.jsonl)" "the events log is byte-identical after a check"

# Behaviour, not a source grep: a recording pipeline-vcs.sh in the copied scripts dir
# (the real events script back in place) must never be called by a check.
VCS_MARK="$SANDBOX/vcs-called"
cp "$TALOS_ROOT/scripts/pipeline-events.sh" "$STUBDIR/pipeline-events.sh"
printf '#!/usr/bin/env bash\n: > "%s"\nexit 0\n' "$VCS_MARK" > "$STUBDIR/pipeline-vcs.sh"
rm -f "$VCS_MARK"
bash "$STUBDIR/pipeline-budget.sh" check --issue 7 >/dev/null 2>&1
bash "$STUBDIR/pipeline-budget.sh" check --issue 7 --json >/dev/null 2>&1
if [ -e "$VCS_MARK" ]; then fail "never calls pipeline-vcs.sh" "a check ran the vcs script"; else pass "never calls pipeline-vcs.sh"; fi
NOCODE="$(grep -v '^[[:space:]]*#' "$BUDGET")"
if printf '%s\n' "$NOCODE" | grep -E 'python3( |$)' | grep -v 'python3 -I' >/dev/null; then
  fail "every python3 call uses -I"
else
  pass "every python3 call uses -I"
fi
if [ -x "$BUDGET" ]; then pass "script is executable"; else fail "script is executable"; fi

# ── (h) 10k-event log: the read is linear in the log ───────────────────────
# Judged by its growth from a 625-event log (1/16) timed in the same run (#593),
# not by a fixed number of seconds that a loaded machine misses.
reset_log; mkdir -p .git/talos
mklog() {  # n events -> the log
  python3 - "$1" <<'PY' > .git/talos/events.jsonl
import json, sys
for i in range(int(sys.argv[1])):
    print(json.dumps({"ts": "2026-10-03T00:00:00Z", "event": "qa", "role": "qa" if i % 2 else "dev",
                      "issue": 7 if i % 10 == 0 else 100 + i % 50, "pr": None, "verdict": "PASS",
                      "tokens": 1000, "tool_uses": 1, "duration_s": 1}))
PY
}
mklog 625
T0="$(wall_s)"
run_check check --issue 7
SMALL="$(since_s "$T0")"
mklog 10000
T0="$(wall_s)"
run_check check --issue 7
ELAPSED="$(since_s "$T0")"
assert_contains "$OUT" "talos:budget ok issue=7 used=1000000 " "10k-event log: correct answer"
assert_linear "10k-event log answers in linear time (${ELAPSED}s; ${SMALL}s for 625 events)" "$SMALL" "$ELAPSED" 16

finish

#!/usr/bin/env bash
# test-vcs-wait-stop-1134.sh -- `pr-checks-required --wait` ends at a `run --stop`
# request (#1134): with TALOS_STOP_FILE set (the run's CI wait sets it), the poll
# loop answers 2 (still pending) as soon as the file exists, instead of polling to
# its budget. Without the file it polls as before (control).
#
# curl stub only (github-api), a sleep stub on PATH: no network, no real sleep.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1
use_stubs

export CLAUDE_CONFIG_DIR="$SANDBOX/cc"
VCS="$TALOS_ROOT/scripts/pipeline-vcs.sh"
ERR="$SANDBOX/stderr"
export PIPELINE_CONFIG="$SANDBOX/talos.pipeline.json"
github_leg curl ',"merge": {"required_checks": ["build"]}, "pr": {"draft": false}'
mv talos.pipeline.json "$PIPELINE_CONFIG"
export STUB_CURRENT_USER="operator1"
STOP="$SANDBOX/run.stop"

# A sleep stub that logs its argument and, with MAKE_STOP set, creates the stop file.
mkdir -p "$SANDBOX/sleepbin"
cat > "$SANDBOX/sleepbin/sleep" <<STUB
#!/bin/sh
printf '%s\n' "\$*" >> "$SANDBOX/sleep.log"
[ -z "\${MAKE_STOP:-}" ] || : > "$STOP"
STUB
chmod +x "$SANDBOX/sleepbin/sleep"

PR_JSON='{"number":9,"head":{"sha":"1111111111111111111111111111111111111111"},"state":"open"}'
PENDING='{"check_runs":[{"name":"build","status":"in_progress","conclusion":null,"started_at":"2026-10-11T10:00:00Z","html_url":"https://x/1","id":1}]}'
queue_pending() {  # <n>: n pending reads (PR + runs each)
  : > "$CURL_QUEUE"
  for _ in $(seq 1 "$1"); do printf '%s\n%s\n' "$PR_JSON" "$PENDING" >> "$CURL_QUEUE"; done
}

# ── control: no stop file, the wait polls to its budget ─────────────────────
rm -f "$STOP"; : > "$CURL_LOG"; : > "$SANDBOX/sleep.log"; queue_pending 8
TALOS_STOP_FILE="$STOP" TALOS_RETRY_SLEEP_SCALE=1 PATH="$SANDBOX/sleepbin:$PATH" bash "$VCS" pr-checks-required 9 --wait 300 >/dev/null 2>"$ERR"; RC=$?
assert_eq "2" "$RC" "control: still pending at the budget is 2"
C1="$(grep -c '/pulls/9' "$CURL_LOG" | tr -d ' ')"
if [ "$C1" -ge 3 ]; then pass "control: the wait polls several times ($C1 reads)"; else fail "control: the wait polls several times" "reads: $C1"; fi

# ── AC1: the stop file appears during the first sleep -> 2 at once ─────────
rm -f "$STOP"; : > "$CURL_LOG"; : > "$SANDBOX/sleep.log"; queue_pending 8
MAKE_STOP=1 TALOS_STOP_FILE="$STOP" TALOS_RETRY_SLEEP_SCALE=1 PATH="$SANDBOX/sleepbin:$PATH" bash "$VCS" pr-checks-required 9 --wait 300 >/dev/null 2>"$ERR"; RC=$?
assert_eq "2" "$RC" "AC1 a stop request ends the wait as still pending (2)"
assert_eq "1" "$(grep -c '/pulls/9' "$CURL_LOG" | tr -d ' ')" "AC1 no read after the stop request"
assert_eq "1" "$(grep -c . "$SANDBOX/sleep.log")" "AC1 no further sleep after the stop request"
assert_file_exists "$STOP" "AC1 the request is left for the run"

# ── AC2: a stop file already there ends the wait before its first sleep ─────
: > "$STOP"; : > "$CURL_LOG"; : > "$SANDBOX/sleep.log"; queue_pending 8
TALOS_STOP_FILE="$STOP" TALOS_RETRY_SLEEP_SCALE=1 PATH="$SANDBOX/sleepbin:$PATH" bash "$VCS" pr-checks-required 9 --wait 300 >/dev/null 2>"$ERR"; RC=$?
assert_eq "2|0" "$RC|$(grep -c . "$SANDBOX/sleep.log")" "AC2 a request already present: 2 after one read, no sleep"

# ── AC3: TALOS_STOP_FILE unset (any other caller) ignores a stop file ───────
: > "$STOP"; : > "$CURL_LOG"; : > "$SANDBOX/sleep.log"; queue_pending 8
TALOS_RETRY_SLEEP_SCALE=1 PATH="$SANDBOX/sleepbin:$PATH" bash "$VCS" pr-checks-required 9 --wait 300 >/dev/null 2>"$ERR"; RC=$?
C3="$(grep -c '/pulls/9' "$CURL_LOG" | tr -d ' ')"
if [ "$C3" -ge 3 ]; then pass "AC3 without TALOS_STOP_FILE the wait polls as before"; else fail "AC3 without TALOS_STOP_FILE the wait polls as before" "reads: $C3"; fi

finish

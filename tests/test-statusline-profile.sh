#!/usr/bin/env bash
# tests/test-statusline-profile.sh -- the status line's stage label and profile
# segment (#1337).
#
#   talos #7 stage: qa ●●●●◐○ 3.41M · cache read 48.20M · profile: local · dashboard ↗ · board ↗
#   talos idle · profile: claude · dashboard ↗
#
# The stage name is labelled `stage: <name>`; the profile segment is plain text
# (not a link, so it prints with TALOS_STATUSLINE_LINKS=0 too) and names the
# profile this checkout resolves, in process, from the config files the draw
# already reads: TALOS_PROFILE, then the user file's projects.<slug>.agents.profile,
# then the repo file's agents.profile, then the user file's agents.profile.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

STATUS="$TALOS_ROOT/scripts/talos-status.sh"
TALOS="$TALOS_ROOT/scripts/talos.sh"
LOG="$SANDBOX/.git/talos/events.jsonl"
ERR="$SANDBOX/err.txt"
mkdir -p "$SANDBOX/.git/talos"
export TALOS_HOME="$HOME/.talos"
unset COLUMNS NO_COLOR TALOS_STATUS_DEBUG TALOS_STATUSLINE_LINKS TALOS_PROFILE TALOS_HARNESS CLAUDECODE \
      PIPELINE_CONFIG TALOS_RUN_BASE_CONFIG
ROOT="$(cd "$SANDBOX" && pwd -P)"
ESC=$'\033'
SLUG="acme/widget"
# A usable profile: a custom runner needs only a non-empty runner_cmd, and an
# unknown harness refuses no mode.
PROFILES='{"local": {"runner": "custom", "runner_cmd": "/bin/true", "mode": "inline"}}'

ts_ago() { python3 -I -c 'import datetime as d,sys; print((d.datetime.now(d.timezone.utc)-d.timedelta(seconds=int(sys.argv[1]))).strftime("%Y-%m-%dT%H:%M:%SZ"))' "$1"; }
# event EVENT ROLE ISSUE VERDICT TOKENS CACHE_READ AGO
event() {
  printf '{"event":"%s","role":"%s","issue":%s,"verdict":"%s","tokens":%s,"cache_read_tokens":%s,"ts":"%s"}\n' \
    "$1" "$2" "$3" "$4" "$5" "$6" "$(ts_ago "${7:-100}")" >> "$LOG"
}
start_ev() {
  printf '{"event":"stage_start","role":"orchestrator","stage":"%s","issue":%s,"ts":"%s"}\n' \
    "$1" "$2" "$(ts_ago "${3:-50}")" >> "$LOG"
}
reset() {
  rm -rf "${TALOS_HOME:?}" "${SANDBOX:?}/talos.pipeline.json"
  mkdir -p "$TALOS_HOME"
  : > "$LOG"
  unset TALOS_PROFILE TALOS_STATUSLINE_LINKS
}
user_json() { printf '%s\n' "$1" > "$TALOS_HOME/talos.pipeline.json"; }
proj_json() { printf '%s\n' "$1" > "$SANDBOX/talos.pipeline.json"; }
# The map registry: this checkout's slug, the one source of the projects layer.
registry() {
  mkdir -p "$TALOS_HOME/maps"
  python3 -I -c 'import json,sys; print(json.dumps({sys.argv[1]: {"root": sys.argv[2]}}))' "$SLUG" "$ROOT" \
    > "$TALOS_HOME/maps/index.json"
}
run_status() {
  OUT="$(cd "$SANDBOX" && printf '%s' "${STDIN_TEXT:-}" | bash "$STATUS" "$@" 2>"$ERR")"
  RC=$?
}
# The profile segment's name, "" when the line has none.
seg() { printf '%s' "$OUT" | sed -n 's/.* · profile: \([^ ·]*\).*/\1/p'; }
# The PROFILE `talos.sh env` reports for the same fixture, "" when it prints none.
env_profile() { (cd "$SANDBOX" && bash "$TALOS" env 2>/dev/null) | sed -n 's/^PROFILE=//p' | head -n 1; }

# ── AC1: the idle line carries the project's profile, before the link parts ──
reset
registry
user_json "{\"projects\": {\"$SLUG\": {\"agents\": {\"profile\": \"local\"}}}}"
run_status --line
assert_eq "talos idle · profile: local · dashboard: talos.sh ui" "$OUT" \
  "AC1 the idle line prints talos idle · profile: local, then the link parts"

# ── AC2: the active line's segment sits after the cache read, before the links ─
reset
registry
user_json "{\"projects\": {\"$SLUG\": {\"agents\": {\"profile\": \"local\"}}}}"
event validator validator 7 CONFIRMED 100 null 300
event pm pm 7 "" 100 null 250
event developer developer 7 PR_OPENED 1000 20000 200
run_status --line
assert_eq "talos #7 stage: reviewer ●●●○○○ 1k · cache read 20k · profile: local · dashboard: talos.sh ui" "$OUT" \
  "AC2 the segment follows the cache-read part and precedes the link parts"

# ── AC3: one layer each names the profile talos.sh env reports as PROFILE ────
reset
proj_json "{\"agents\": {\"profiles\": $PROFILES}, \"dashboard\": {\"autostart\": false}}"
export TALOS_PROFILE=local
run_status --line
assert_eq "local" "$(env_profile)" "AC3 TALOS_PROFILE: talos.sh env reports the profile"
assert_eq "$(env_profile)" "$(seg)" "AC3 TALOS_PROFILE: the status line names the same profile"
reset

reset
registry
user_json "{\"agents\": {\"profiles\": $PROFILES}, \"projects\": {\"$SLUG\": {\"agents\": {\"profile\": \"local\"}}}}"
run_status --line
assert_eq "local" "$(env_profile)" "AC3 projects.<slug>.agents.profile: talos.sh env reports the profile"
assert_eq "$(env_profile)" "$(seg)" "AC3 projects.<slug>.agents.profile: the status line names the same profile"

reset
proj_json "{\"agents\": {\"profile\": \"local\", \"profiles\": $PROFILES}, \"dashboard\": {\"autostart\": false}}"
run_status --line
assert_eq "local" "$(env_profile)" "AC3 the repo file's agents.profile: talos.sh env reports the profile"
assert_eq "$(env_profile)" "$(seg)" "AC3 the repo file's agents.profile: the status line names the same profile"

reset
user_json "{\"agents\": {\"profile\": \"local\", \"profiles\": $PROFILES}}"
run_status --line
assert_eq "local" "$(env_profile)" "AC3 the user file's agents.profile: talos.sh env reports the profile"
assert_eq "$(env_profile)" "$(seg)" "AC3 the user file's agents.profile: the status line names the same profile"

# ── AC4: links off keeps the segment and prints no escape byte ───────────────
reset
registry
user_json "{\"projects\": {\"$SLUG\": {\"agents\": {\"profile\": \"local\"}}}}"
export TALOS_STATUSLINE_LINKS=0
run_status --line
assert_eq "talos idle · profile: local" "$OUT" "AC4 links off: the profile segment still prints"
case "$OUT" in
  *"$ESC"*) fail "AC4 links off: the line contains no escape byte" "actual: $OUT" ;;
  *) pass "AC4 links off: the line contains no escape byte" ;;
esac
unset TALOS_STATUSLINE_LINKS

# ── AC5: no layer sets a profile: no segment ────────────────────────────────
reset
proj_json '{"roles": {"pm": true}, "dashboard": {"autostart": false}}'
run_status --line
assert_not_contains "$OUT" "profile:" "AC5 no layer sets a profile: the line has no profile segment"

# ── AC6: the running stage is labelled stage: <name> ────────────────────────
reset
proj_json '{"dashboard": {"autostart": false}}'
event validator validator 7 CONFIRMED 100 null 300
event pm pm 7 "" 100 null 250
start_ev developer 7
run_status --line
assert_contains "$OUT" "talos #7 stage: developer ○○◐○○○" \
  "AC6 the line reads talos #<n> stage: developer followed by the stage dots"
assert_not_contains "$OUT" "talos #7 developer" "AC6 no unlabelled stage name"

finish

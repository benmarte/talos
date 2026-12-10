#!/usr/bin/env bash
# test-dashboard-port-setting.sh -- #1296: `dashboard.port` pins the dashboard
# to a port the user chooses.
#   AC1 a row in the defaults table (int, empty default), in the key reference.
#   AC2 the global file's port is bound, over the saved one.
#   AC3 `--port` outranks it.
#   AC4 held by a non-Talos listener: the start fails, nothing else is bound.
#   AC5 a repo file's or a projects.<slug> entry's value is ignored.
#   AC6 a bad value is a config error naming the key.
#   AC7 the status line says `dashboard: port N busy` and starts nothing.
#   AC8 the Global settings page offers the key, a project's page does not.
#   AC9 unset: the saved port, else a free one (#1287).
#
# Sandboxed: TALOS_HOME and the fixture repo live under $SANDBOX, every server
# is killed by the trap, and every port is picked by the test.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
STATUS="$TALOS_ROOT/scripts/talos-status.sh"
CFG_SH="$TALOS_ROOT/scripts/pipeline-config.sh"
GHOME="$SANDBOX/talos-home"
REPO="$SANDBOX/repo"
GLOBAL="$GHOME/talos.pipeline.json"
UI_JSON="$GHOME/ui.json"
BIND="$GHOME/ui.bind.json"
LOCK="$GHOME/ui.start.lock"
FAKE_TOKEN="$(printf 'a%.0s' $(seq 64))"
mkdir -p "$GHOME" "$REPO" || exit 1
git -c init.defaultBranch=main -C "$REPO" init -q || exit 1
git -C "$REPO" -c user.name=talos -c user.email=talos@example.com commit -q --allow-empty -m init || exit 1
git -C "$REPO" remote add origin git@github.com:acme/widget.git || exit 1
mkdir -p "$REPO/.git/talos"
printf '{"event":"developer","role":"developer","issue":7,"pr":null,"verdict":"PR_OPENED","tokens":1000,"ts":"2026-12-01T00:00:00Z"}\n' \
  > "$REPO/.git/talos/events.jsonl" || exit 1
REPO_REAL="$(cd "$REPO" && pwd -P)" || exit 1
SANDBOX_REAL="$(cd "$SANDBOX" && pwd -P)" || exit 1

export TALOS_HOME="$GHOME"
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_SETTINGS_IDLE_S \
      TALOS_SETTINGS_NO_OPEN TALOS_STATUSLINE_LINKS TALOS_STATUS_DEBUG

# ── fixtures ──────────────────────────────────────────────────────────────────
# global_cfg JSON / repo_cfg JSON -- the two config files.
global_cfg() { printf '%s\n' "$1" > "$GLOBAL"; chmod 600 "$GLOBAL"; }
repo_cfg() { printf '%s\n' "$1" > "$REPO/talos.pipeline.json"; }
PLAIN_REPO='{"vcs": {"provider": "github", "repo": "acme/widget"}}'

# free_port -- a port nothing listens on right now.
free_port() {
  python3 -I -c 'import socket
s = socket.socket()
s.bind(("127.0.0.1", 0))
print(s.getsockname()[1])
s.close()'
}
# write_bind PORT -- the saved address, as the server writes it.
write_bind() {
  python3 -I -c 'import json,os,sys
with open(sys.argv[1], "w") as handle:
    json.dump({"port": int(sys.argv[2]), "token": sys.argv[3]}, handle)
os.chmod(sys.argv[1], 0o600)' "$BIND" "$1" "$FAKE_TOKEN"
}

server_pids() { pgrep -f "talos-settings\.py.*--repo ${SANDBOX_REAL}" 2>/dev/null | tr '\n' ' '; }
server_count() { printf '%s' "$(server_pids)" | wc -w | tr -d ' '; }
gone() { [ -z "$(server_pids)" ]; }
PIDS=""
SRV_PID=""
SQUAT_PID=""
kill_pids() {
  local p
  for p in $PIDS $(server_pids); do kill "$p" 2>/dev/null; done
  for p in $PIDS; do wait "$p" 2>/dev/null || :; done
  wait_until 10 gone || :
  PIDS=""
}
unsquat() {
  [ -n "$SQUAT_PID" ] || return 0
  kill "$SQUAT_PID" 2>/dev/null
  wait "$SQUAT_PID" 2>/dev/null
  SQUAT_PID=""
}
trap '_is_trap_owner && { kill_pids; unsquat; }; _sandbox_cleanup' EXIT

# squat -- a listener that is not a Talos server. Sets SQUAT_PID, SQUAT_PORT.
squat() {
  : > "$SANDBOX/squat.out"
  python3 -I -c 'import socket,time
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("127.0.0.1", 0))
s.listen(5)
print(s.getsockname()[1], flush=True)
time.sleep(120)' > "$SANDBOX/squat.out" 2> "$SANDBOX/squat.err" &
  SQUAT_PID=$!
  wait_until 10 squat_line || return 1
  SQUAT_PORT="$(head -1 "$SANDBOX/squat.out")"
}
squat_line() { [ -s "$SANDBOX/squat.out" ]; }

# start_ui [ARGS...] -- `talos.sh ui --no-open`, waiting for its first line or
# its exit. Sets SRV_PID, SRV_PORT, SRV_OUT, SRV_ERR.
start_ui() {
  SRV_OUT="$SANDBOX/ui.out"
  SRV_ERR="$SANDBOX/ui.err"
  : > "$SRV_OUT"
  ( cd "$REPO" && exec bash "$TALOS" ui --no-open --repo "$REPO_REAL" "$@" ) > "$SRV_OUT" 2> "$SRV_ERR" &
  SRV_PID=$!
  PIDS="$PIDS $SRV_PID"
  wait_until 20 started_or_exited
  SRV_PORT="$(sed -n 's/^ui=http:\/\/127\.0\.0\.1:\([0-9]*\)\/.*/\1/p' "$SRV_OUT" | head -1)"
}
started_or_exited() { grep -q '^ui=' "$SRV_OUT" || ! kill -0 "$SRV_PID" 2>/dev/null; }
# ui_fails -- start, expect an exit; sets SRV_RC.
ui_fails() {
  start_ui "$@"
  if grep -q '^ui=' "$SRV_OUT"; then
    SRV_RC=0  # it listens: not a failure
  else
    wait "$SRV_PID" 2>/dev/null
    SRV_RC=$?
  fi
}
reset_state() {
  kill_pids
  unsquat
  rm -f "$UI_JSON" "$BIND" "$LOCK" "$GLOBAL"
  repo_cfg "$PLAIN_REPO"
}
run_status() { OUT="$(cd "$REPO" && printf '' | bash "$STATUS" --line 2>"$SANDBOX/status.err")"; RC=$?; }

# ── AC1: the key is in the table and the reference ───────────────────────────
reset_state
_row="$( . "$TALOS_ROOT/scripts/pipeline-defaults.sh"; _talos_defaults_row dashboard.port && printf '%s|%s|%s' "$_TD_TYPE" "$_TD_DEFAULT" "$_TD_SCOPE" )"
assert_eq "int||user" "$_row" "AC1 dashboard.port is an int row with an empty default, user-level only"
assert_contains "$(cat "$TALOS_ROOT/docs/reference.md")" '| `dashboard.port` | int |' "AC1 docs/reference.md's key reference documents dashboard.port"

# ── AC2: the global file's port wins over the saved one ──────────────────────
reset_state
P="$(free_port)"; SAVED="$(free_port)"
global_cfg "{\"dashboard\": {\"port\": $P}}"
write_bind "$SAVED"
start_ui
assert_eq "$P" "$SRV_PORT" "AC2 with dashboard.port set the server binds it, not the saved port"
assert_contains "$(cat "$SRV_OUT")" "ui=http://127.0.0.1:$P/" "AC2 the ui= URL is on the configured port"

# ── AC3: --port outranks dashboard.port ──────────────────────────────────────
reset_state
P="$(free_port)"; Q="$(free_port)"
global_cfg "{\"dashboard\": {\"port\": $P}}"
start_ui --port "$Q"
assert_eq "$Q" "$SRV_PORT" "AC3 --port outranks dashboard.port"

# ── AC4: a busy configured port fails the start ──────────────────────────────
reset_state
squat || fail "AC4 fixture: a listener holds a port" "squat failed"
global_cfg "{\"dashboard\": {\"port\": $SQUAT_PORT}}"
ui_fails
assert_eq "1" "$SRV_RC" "AC4 a busy dashboard.port makes ui exit non-zero"
assert_contains "$(cat "$SRV_ERR")" "settings: cannot listen on 127.0.0.1:$SQUAT_PORT (dashboard.port): " "AC4 the line names the port and dashboard.port"
assert_eq "0" "$(server_count)" "AC4 no server is left listening on any port"
assert_file_absent "$UI_JSON" "AC4 nothing is written to ui.json"
assert_file_absent "$BIND" "AC4 and no other address is saved"

# ── AC5: a repo or projects.<slug> value is ignored ──────────────────────────
reset_state
SAVED="$(free_port)"; OTHER="$(free_port)"
repo_cfg "{\"vcs\": {\"provider\": \"github\", \"repo\": \"acme/widget\"}, \"dashboard\": {\"port\": $OTHER}}"
write_bind "$SAVED"
start_ui
assert_eq "$SAVED" "$SRV_PORT" "AC5 a repo file's dashboard.port is ignored: the saved port"
reset_state
SAVED="$(free_port)"; OTHER="$(free_port)"
global_cfg "{\"projects\": {\"acme/widget\": {\"dashboard\": {\"port\": $OTHER}}}}"
write_bind "$SAVED"
start_ui
assert_eq "$SAVED" "$SRV_PORT" "AC5 a projects.<slug> dashboard.port is ignored: the saved port"
_shown="$(cd "$REPO" && bash "$CFG_SH" --show dashboard.port 2>/dev/null)"
assert_contains "$_shown" "$(printf 'dashboard.port\t\tdefault')" "AC5 the loader drops the projects.<slug> value too"
repo_cfg "{\"dashboard\": {\"port\": $OTHER}}"
assert_eq "" "$(cd "$REPO" && bash "$CFG_SH" dashboard.port 2>/dev/null)" "AC5 the loader reads no dashboard.port from the repo file"

# ── AC6: a bad value is a config error ───────────────────────────────────────
for _bad in 80 70000 '"abc"'; do
  reset_state
  global_cfg "{\"dashboard\": {\"port\": $_bad}}"
  ui_fails
  assert_eq "1" "$SRV_RC" "AC6 dashboard.port $_bad stops ui"
  assert_contains "$(cat "$SRV_ERR")" "dashboard.port must be an integer 1024-65535" "AC6 dashboard.port $_bad: the error names the key"
  assert_file_absent "$UI_JSON" "AC6 dashboard.port $_bad: no server recorded itself"
done

# ── AC7: the status line reports a busy port and starts nothing ──────────────
reset_state
squat || fail "AC7 fixture: a listener holds a port" "squat failed"
global_cfg "{\"dashboard\": {\"port\": $SQUAT_PORT}}"
run_status
assert_eq "0" "$RC" "AC7 the draw exits 0"
assert_contains "$OUT" "dashboard: port $SQUAT_PORT busy" "AC7 the status line says the port is busy"
assert_file_absent "$LOCK" "AC7 no start is taken"
assert_eq "0" "$(server_count)" "AC7 no server is started"
reset_state
global_cfg '{"dashboard": {"port": 80}}'
run_status
assert_contains "$OUT" "dashboard: talos.sh ui" "AC6 a bad value: the status line shows the plain command"
assert_file_absent "$LOCK" "AC6 a bad value: the status line starts nothing"

# ── AC8: global page offers the key, a project page does not ─────────────────
reset_state
P="$(free_port)"
global_cfg "{\"dashboard\": {\"port\": $P}}"
start_ui
TOKEN="$(sed -n 's/^ui=.*?t=//p' "$SRV_OUT" | head -1)"
page() { curl -s --max-time 20 --noproxy '*' -H "Cookie: talos_settings=$TOKEN" "http://127.0.0.1:$SRV_PORT$1"; }
GPAGE="$(page /global)"
assert_contains "$GPAGE" 'data-path="dashboard.port" data-type="int"' "AC8 the Global settings page edits dashboard.port"
assert_contains "$GPAGE" 'data-path="dashboard.autostart"' "AC8 beside dashboard.autostart"
PPAGE="$(page /project/acme/widget)"
assert_contains "$PPAGE" 'data-path="dashboard.autostart"' "AC8 control: the project page lists the other dashboard key"
assert_not_contains "$PPAGE" 'data-path="dashboard.port"' "AC8 the project page does not offer dashboard.port"

# ── AC9: unset keeps the #1287 behaviour ─────────────────────────────────────
reset_state
SAVED="$(free_port)"
write_bind "$SAVED"
start_ui
assert_eq "$SAVED" "$SRV_PORT" "AC9 unset: the saved port is reused"
reset_state
squat || fail "AC9 fixture: a listener holds a port" "squat failed"
write_bind "$SQUAT_PORT"
start_ui
if [ -n "$SRV_PORT" ] && [ "$SRV_PORT" != "$SQUAT_PORT" ]; then
  pass "AC9 unset: a taken saved port gives a free one"
else
  fail "AC9 unset: a taken saved port gives a free one" "bound '$SRV_PORT'"
fi

reset_state
finish

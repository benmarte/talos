#!/usr/bin/env bash
# test-ui-autostart-status.sh -- #1287: the status line starts the dashboard when
# it is down, and the dashboard keeps its URL across restarts.
#   AC1 no ui.json in a repo with a Talos config: one draw of the status line
#       returns in under 2 s and starts a server; within 10 s <TALOS_HOME>/ui.json
#       passes talos_ui_record.read(); the next draw links `dashboard ↗` at that
#       record's port and token. A checkout without its own talos.pipeline.json
#       (a global config alone) draws the plain hint and starts nothing: no
#       unrelated repo is adopted into the fleet by a status-line draw (#1290).
#   AC2 two draws at the same time with no ui.json leave exactly one listening
#       server (the start lock).
#   AC3 dashboard.autostart false in the global file: no server, the plain hint
#       `dashboard: talos.sh ui`.
#   AC4 TALOS_STATUSLINE_LINKS=0: no dashboard segment and no server.
#   AC5 a server that exits idle, then `talos.sh ui --no-open` again: the same
#       port and the same token -- the previous `ui=` URL answers 200.
#   AC6 the saved port is held by another listener: a different port is bound,
#       printed in `ui=` and saved; the saved file is mode 0600; a symlinked or
#       non-0600 saved file is ignored and replaced.
#   AC7 a live ui.json: the draw links the running server and starts nothing.
#
# Sandboxed: TALOS_HOME and the fixture repo live under $SANDBOX, so the real
# ~/.talos is never read or written, and every server this file starts is killed
# by its own trap. TALOS_SETTINGS_IDLE_S is kept small so the whole file stays
# well under a minute.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
STATUS="$TALOS_ROOT/scripts/talos-status.sh"
GHOME="$SANDBOX/talos-home"
REPO="$SANDBOX/repo"
ERR="$SANDBOX/err.txt"
UI_JSON="$GHOME/ui.json"
BIND="$GHOME/ui.bind.json"
LOCK="$GHOME/ui.start.lock"
mkdir -p "$GHOME" "$REPO" || exit 1
git -c init.defaultBranch=main -C "$REPO" init -q || exit 1
git -C "$REPO" -c user.name=talos -c user.email=talos@example.com commit -q --allow-empty -m init || exit 1
git -C "$REPO" remote add origin git@github.com:acme/widget.git || exit 1
mkdir -p "$REPO/.git/talos"
printf '{"event":"developer","role":"developer","issue":7,"pr":null,"verdict":"PR_OPENED","tokens":1000,"ts":"2026-12-01T00:00:00Z"}\n' \
  > "$REPO/.git/talos/events.jsonl" || exit 1
printf '%s\n' '{"vcs": {"provider": "github", "repo": "acme/widget"}}' > "$REPO/talos.pipeline.json" || exit 1
# REPO_REAL -- the physical path: the server is handed `git rev-parse --show-toplevel`,
# which resolves the /var -> /private/var symlink macOS mktemp returns.
REPO_REAL="$(cd "$REPO" && pwd -P)" || exit 1
# SANDBOX_REAL -- the same resolution for the sandbox root: every server this
# file starts (either fixture repo, either way in) carries a --repo path under
# it, so one pattern counts them all.
SANDBOX_REAL="$(cd "$SANDBOX" && pwd -P)" || exit 1

export TALOS_HOME="$GHOME"
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_SETTINGS_IDLE_S \
      TALOS_SETTINGS_NO_OPEN TALOS_STATUSLINE_LINKS TALOS_STATUS_DEBUG

# ── fixtures ──────────────────────────────────────────────────────────────────
ESC=$'\033'
DASH='dashboard ↗'
HINT='dashboard: talos.sh ui'
FAKE_TOKEN="$(printf 'a%.0s' $(seq 64))"    # 64 hex digits, the length the gate wants
osc() { printf '%s]8;;%s%s\\%s%s]8;;%s\\' "$ESC" "$1" "$ESC" "$2" "$ESC" "$ESC"; }
# assert_not_eq EXPECTED ACTUAL LABEL -- helpers.sh has no "not equal"; this is the
# shape the port tests need (a bound port must be some other port).
assert_not_eq() {
  if [ "$1" = "$2" ]; then
    fail "$3" "expected anything but '$1'"
  else
    pass "$3"
  fi
}

# run_status ARGS... -- talos-status.sh --line inside the fixture checkout.
run_status() { OUT="$(cd "$REPO" && printf '' | bash "$STATUS" "$@" 2>"$ERR")"; RC=$?; }
# tail_part -- the dashboard segment: everything after the first ` · ` (the line
# carries no cache segment and this repo names no board link, so it is the tail).
tail_part() { printf '%s' "${OUT#* · }"; }

# ui_record PID PORT TOKEN -- write <TALOS_HOME>/ui.json by hand, mode 0600.
ui_record() {
  mkdir -p "$GHOME"
  python3 -I -c 'import json,os,sys
path = os.path.join(sys.argv[1], "ui.json")
with open(path, "w") as handle:
    json.dump({"pid": int(sys.argv[2]), "port": int(sys.argv[3]), "token": sys.argv[4]}, handle)
os.chmod(path, 0o600)' "$GHOME" "$1" "$2" "$3"
}
# record_ok -- the gate accepts <TALOS_HOME>/ui.json (talos_ui_record.read()).
# -B on both helpers: importing from the real scripts dir must write no
# __pycache__ there (the repo convention; test-spend-format.sh asserts the dir
# stays clean and shares a CI shard with this file).
record_ok() {
  python3 -I -B -c 'import sys
sys.path.insert(0, sys.argv[1])
import talos_ui_record as u
sys.exit(0 if u.read(u.path(sys.argv[2])) else 1)' "$TALOS_ROOT/scripts" "$GHOME"
}
# record_field KEY -- one field of the record the gate accepts ("" when none).
record_field() {
  python3 -I -B -c 'import sys
sys.path.insert(0, sys.argv[1])
import talos_ui_record as u
rec = u.read(u.path(sys.argv[2]))
print(rec[sys.argv[3]] if rec else "")' "$TALOS_ROOT/scripts" "$GHOME" "$1"
}
# write_bind PATH PORT TOKEN MODE -- a saved-bind file the fixture controls.
write_bind() {
  python3 -I -c 'import json,os,sys
with open(sys.argv[1], "w") as handle:
    json.dump({"port": int(sys.argv[2]), "token": sys.argv[3]}, handle)
os.chmod(sys.argv[1], int(sys.argv[4], 8))' "$1" "$2" "$3" "$4"
}
# bind_field KEY -- one field of the saved-bind file, however invalid it is.
bind_field() {
  python3 -I -c 'import json,os,sys
try:
    rec = json.load(open(sys.argv[1]))
except (OSError, ValueError):
    rec = {}
print(rec.get(sys.argv[2], ""))' "$BIND" "$1"
}
# file_kind PATH -- "link", "regular" or "absent", with the mode: what the gate sees.
file_kind() {
  python3 -I -c 'import os,stat,sys
try:
    st = os.lstat(sys.argv[1])
except OSError:
    print("absent")
    raise SystemExit
print("link" if stat.S_ISLNK(st.st_mode) else "regular %s" % oct(stat.S_IMODE(st.st_mode)))' "$1"
}

# server_pids -- the pids of the dashboard servers serving EITHER fixture repo
# (both live under the sandbox). The status line spawns `talos.sh ui --no-open
# --repo <toplevel>` and start_ui below names the repo the same way, so the
# exec'd server carries the path in its argv and one pid per server is counted
# whichever way it was started.
server_pids() { pgrep -f "talos-settings\.py.*--repo ${SANDBOX_REAL}" 2>/dev/null | tr '\n' ' '; }
server_count() { printf '%s' "$(server_pids)" | wc -w | tr -d ' '; }
gone() { [ -z "$(server_pids)" ]; }
any_server() { [ -n "$(server_pids)" ]; }

# ── the server harness (direct starts: AC5, AC6) ──────────────────────────────
PIDS=""
SRV_PID=""
kill_pids() {
  local p
  for p in $PIDS $(server_pids); do kill "$p" 2>/dev/null; done
  for p in $PIDS $(server_pids); do wait "$p" 2>/dev/null || :; done
  wait_until 10 gone || :
  PIDS=""
}
trap '_is_trap_owner && { kill_pids; [ -n "${SQUAT_PID:-}" ] && kill "$SQUAT_PID" 2>/dev/null; }; _sandbox_cleanup' EXIT

# start_ui NAME [ARGS...] -- `talos.sh ui --no-open --repo <fixture>` and wait for
# its first line. Sets SRV_PID, SRV_URL, SRV_PORT, SRV_TOKEN.
start_ui() {
  local name="$1"
  shift
  SRV_OUT="$SANDBOX/$name.out"
  : > "$SRV_OUT"
  ( cd "$REPO" && exec bash "$TALOS" ui --no-open --repo "$REPO_REAL" "$@" ) > "$SRV_OUT" 2> "$SANDBOX/$name.err" &
  SRV_PID=$!
  PIDS="$PIDS $SRV_PID"
  wait_until 20 started_line
  SRV_URL="$(sed -n 's/^ui=//p' "$SRV_OUT" | head -1)"
  _hostpart="${SRV_URL#*://}"
  SRV_PORT="${_hostpart%%/*}"
  SRV_PORT="${SRV_PORT##*:}"
  SRV_TOKEN="${SRV_URL##*\?t=}"
}
started_line() { grep -q '^ui=' "$SRV_OUT" || exited; }
exited() { [ -z "$SRV_PID" ] || ! kill -0 "$SRV_PID" 2>/dev/null; }
stop_ui() { [ -n "$SRV_PID" ] || return 0; kill "$SRV_PID" 2>/dev/null; wait "$SRV_PID" 2>/dev/null; SRV_PID=""; wait_until 10 gone || :; }
code() { curl -s --max-time 10 --noproxy '*' -o /dev/null -w '%{http_code}' "$@"; }

# reset_state -- the home as a fresh checkout's: no server, no record, no bind, no lock.
reset_state() {
  kill_pids
  rm -f "$UI_JSON" "$BIND" "$LOCK"
}

# squat -- hold one port with a listener that is not a Talos server. Sets SQUAT_PID, SQUAT_PORT.
squat() {
  python3 -I -c 'import socket,sys,time
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("127.0.0.1", 0))
s.listen(5)
print(s.getsockname()[1], flush=True)
time.sleep(300)' > "$SANDBOX/squat.out" 2> "$SANDBOX/squat.err" &
  SQUAT_PID=$!
  wait_until 10 squat_line || return 1
  SQUAT_PORT="$(head -1 "$SANDBOX/squat.out")"
  [ -n "$SQUAT_PORT" ]
}
squat_line() { [ -s "$SANDBOX/squat.out" ]; }
# free_port -- print a port nothing listens on (bind :0, read it, let go). The
# two untrusted-saved-file fixtures below point their file at such a port, so
# a removed file gate would read it, bind it and hand back its token: the
# token assertion is what notices the gate is gone (#1290 review).
free_port() {
  python3 -I -c 'import socket
s = socket.socket()
s.bind(("127.0.0.1", 0))
print(s.getsockname()[1])
s.close()'
}
unsquat() { [ -n "${SQUAT_PID:-}" ] && kill "$SQUAT_PID" 2>/dev/null; wait "${SQUAT_PID:-0}" 2>/dev/null; SQUAT_PID=""; }

# ── positive control: the counter sees a server this file starts ──────────────
reset_state
start_ui control
assert_eq "1" "$(server_count)" "control: server_pids counts the one server running"
assert_file_exists "$UI_JSON" "control: it recorded itself in ui.json"
stop_ui
assert_eq "0" "$(server_count)" "control: and reports none once it is killed"

# ── AC1: the draw starts the dashboard, the next draw links it ────────────────
reset_state
# The spec's "returns in under 2 s" is a load-tolerance claim, so it is judged
# against this machine's own numbers, not a literal second (#593): BASE is the
# same draw with the link segment off -- the AC4 switch, which reads the config
# and starts nothing -- and the uncut wait is the server start-up the draw
# declines to wait for, measured here and now.
TB="$(wall_s)"
TALOS_STATUSLINE_LINKS=0 run_status --line
BASE="$(since_s "$TB")"
T0="$(wall_s)"
run_status --line
ELAPSED="$(since_s "$T0")"
assert_eq "0" "$RC" "AC1 the draw exits 0"
assert_contains "$OUT" "dashboard: starting" "AC1 that draw says dashboard: starting"
if wait_until 10 record_ok; then
  pass "AC1 ui.json passes talos_ui_record.read() within 10 s"
else
  fail "AC1 ui.json passes talos_ui_record.read() within 10 s" "no live record appeared"
fi
# A draw that waited for its server would take the start-up itself; one that
# only spawns it returns at a plain draw's cost.
assert_cut_short "AC1 the draw that starts the dashboard returns without waiting for it" \
  "$ELAPSED" "$BASE" "$(since_s "$T0")"
REC_PORT="$(record_field port)"
REC_TOKEN="$(record_field token)"
run_status --line
assert_contains "$OUT" "${ESC}]8;;http://127.0.0.1:${REC_PORT}/" "AC1 the next draw links the record's port"
assert_contains "$OUT" "?t=${REC_TOKEN}" "AC1 and the record's token"
assert_contains "$OUT" "$DASH" "AC1 with the dashboard ↗ link text"
assert_not_contains "$OUT" "starting" "AC1 the link replaces the starting note"
assert_not_contains "$OUT" "$HINT" "AC1 and the plain hint"
stop_ui

# ── AC1 scope: a checkout without its own config starts nothing ───────────────
# A global talos.pipeline.json alone draws the idle line, but a draw must not
# adopt an unrelated checkout into the fleet: the start is for a repo with its
# own talos.pipeline.json (#1290 review).
reset_state
REPO2="$SANDBOX/repo2"
mkdir -p "$REPO2" || exit 1
git -c init.defaultBranch=main -C "$REPO2" init -q || exit 1
git -C "$REPO2" -c user.name=talos -c user.email=talos@example.com commit -q --allow-empty -m init || exit 1
git -C "$REPO2" remote add origin git@github.com:acme/unrelated.git || exit 1
printf '%s\n' '{"vcs": {"provider": "github"}}' > "$GHOME/talos.pipeline.json" || exit 1
OUT2="$(cd "$REPO2" && printf '' | bash "$STATUS" --line 2>"$SANDBOX/err2.txt")"; RC2=$?
assert_eq "0" "$RC2" "AC1 a config-less checkout still draws the idle line"
assert_contains "$OUT2" "$HINT" "AC1 and keeps the plain hint there"
# the spawn is detached: give it a moment, then assert the absence is real.
wait_until 3 any_server || :
assert_eq "0" "$(server_count)" "AC1 a checkout without its own talos.pipeline.json starts no server"
assert_file_absent "$LOCK" "AC1 and takes no start lock"
rm -f "$GHOME/talos.pipeline.json"

# ── AC2: two simultaneous draws, one server ───────────────────────────────────
reset_state
( cd "$REPO" && printf '' | bash "$STATUS" --line >/dev/null 2>&1 ) & FIRST=$!
( cd "$REPO" && printf '' | bash "$STATUS" --line >/dev/null 2>&1 ) & SECOND=$!
wait "$FIRST" 2>/dev/null; wait "$SECOND" 2>/dev/null
if wait_until 15 record_ok; then
  pass "AC2 the simultaneous draws left a live record"
else
  fail "AC2 the simultaneous draws left a live record" "no live record appeared"
fi
assert_eq "1" "$(server_count)" "AC2 exactly one listening server"
assert_eq "200" "$(code -L -b "talos_settings=$(record_field token)" \
  "http://127.0.0.1:$(record_field port)/?t=$(record_field token)")" "AC2 it answers"
stop_ui

# ── AC3: dashboard.autostart false in the global file ─────────────────────────
reset_state
printf '%s\n' '{"dashboard": {"autostart": false}}' > "$GHOME/talos.pipeline.json" || exit 1
run_status --line
assert_eq "$HINT" "$(tail_part)" "AC3 autostart false: the plain hint"
assert_eq "0" "$(server_count)" "AC3 autostart false: no server started"
assert_file_absent "$LOCK" "AC3 autostart false: the start lock is not taken"
rm -f "$GHOME/talos.pipeline.json"

# ── AC4: TALOS_STATUSLINE_LINKS=0 starts nothing ──────────────────────────────
reset_state
TALOS_STATUSLINE_LINKS=0 run_status --line
assert_not_contains "$OUT" "dashboard" "AC4 links off: no dashboard segment at all"
assert_eq "0" "$(server_count)" "AC4 links off: no server started"
assert_file_absent "$LOCK" "AC4 links off: the start lock is not taken"

# ── AC5: the URL survives the idle exit ───────────────────────────────────────
reset_state
export TALOS_SETTINGS_IDLE_S=2
start_ui before-idle
FIRST_URL="$SRV_URL" FIRST_PORT="$SRV_PORT" FIRST_TOKEN="$SRV_TOKEN"
assert_eq "1" "$(server_count)" "AC5 the first server is listening"
if wait_until 15 exited; then
  pass "AC5 TALOS_SETTINGS_IDLE_S=2: the server exits idle"
else
  fail "AC5 TALOS_SETTINGS_IDLE_S=2: the server exits idle" "still running"
  stop_ui
fi
assert_file_absent "$UI_JSON" "AC5 the idle exit removes the record"
start_ui after-idle
assert_eq "$FIRST_PORT" "$SRV_PORT" "AC5 the next server listens on the saved port"
assert_eq "$FIRST_TOKEN" "$SRV_TOKEN" "AC5 and with the saved token"
assert_eq "200" "$(code -L -b "talos_settings=$FIRST_TOKEN" "$FIRST_URL")" \
  "AC5 the previous ui= URL still answers 200"
unset TALOS_SETTINGS_IDLE_S
stop_ui

# ── AC6: a saved port that is taken, and a saved file that is not trusted ─────
reset_state
squat || { fail "AC6 the fixture holds the saved port" "no squatter"; exit 1; }
SAVED_TOKEN="$(printf 'b%.0s' $(seq 64))"
write_bind "$BIND" "$SQUAT_PORT" "$SAVED_TOKEN" 600 || exit 1
start_ui taken-port
assert_not_eq "$SQUAT_PORT" "$SRV_PORT" "AC6 a taken saved port: another one is bound"
# the published URL was saved-port + saved-token: whoever holds that port now
# reads the token off any old link followed there, so a moved server must not
# keep serving under it (#1290 review).
assert_not_eq "$SAVED_TOKEN" "$SRV_TOKEN" "AC6 a server moved off the saved port mints a fresh token"
assert_contains "$SRV_URL" ":${SRV_PORT}/" "AC6 the new port is the one printed in ui="
assert_eq "$SRV_PORT" "$(bind_field port)" "AC6 and the new port is saved for the next start"
assert_eq "$SRV_TOKEN" "$(bind_field token)" "AC6 with the fresh token, not the published one"
assert_eq "regular 0o600" "$(file_kind "$BIND")" "AC6 the saved file is mode 0600"
stop_ui

# a symlinked saved file is not read, and is replaced by a private regular
# file. Its port is free on purpose: were the gate removed the file would be
# read, the port bound, and the token below come back in the URL.
FREE_PORT="$(free_port)" || exit 1
rm -f "$BIND"
write_bind "$SANDBOX/real-bind.json" "$FREE_PORT" "$SAVED_TOKEN" 600 || exit 1
ln -s "$SANDBOX/real-bind.json" "$BIND" || exit 1
start_ui symlinked
assert_not_eq "$SAVED_TOKEN" "$SRV_TOKEN" "AC6 a symlinked saved file is ignored (its token is not reused)"
assert_eq "regular 0o600" "$(file_kind "$BIND")" "AC6 and replaced by a private regular file"
stop_ui

# a group- or world-readable saved file is not read, and is replaced at 0600
rm -f "$BIND"
write_bind "$BIND" "$FREE_PORT" "$SAVED_TOKEN" 644 || exit 1
start_ui world-readable
assert_not_eq "$SAVED_TOKEN" "$SRV_TOKEN" "AC6 a mode-0644 saved file is ignored (its token is not reused)"
assert_eq "regular 0o600" "$(file_kind "$BIND")" "AC6 and replaced by a mode-0600 file"
stop_ui
unsquat
reset_state

# ── AC7: a live record is linked, nothing is started ──────────────────────────
reset_state
ui_record "$$" 1234 "$FAKE_TOKEN"
run_status --line
assert_contains "$OUT" "${ESC}]8;;http://127.0.0.1:1234/" "AC7 a live record: the running server is linked"
assert_not_contains "$OUT" "starting" "AC7 no starting note"
assert_not_contains "$OUT" "$HINT" "AC7 no plain hint"
assert_eq "0" "$(server_count)" "AC7 and no second server is started"
assert_file_absent "$LOCK" "AC7 the start lock is not taken"
rm -f "$UI_JSON"

# The spec asks this file to stay under about a minute: it is a status-line
# test, and a slow one gets skipped. Not asserted -- a self-timed budget is
# the load-dependent literal #593 bans (test-timing-guard.sh AC3), and the
# file's runtime is carried where runtimes live: its weight in
# tests/timings.txt.

finish

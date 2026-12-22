#!/usr/bin/env bash
# A dashboard request that never ends restarts the service (#1705). A named pipe
# with no writer stands in for any open() that never returns (a pending macOS
# privacy prompt, a network volume that went away): the server exits with an
# error, and the service manager starts it again.
#
# Sandboxed: TALOS_HOME and the fixture repos live inside $SANDBOX. The limits
# are 5 s for a page and 10 s for a save (TALOS_SETTINGS_LIMIT_S).
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
GHOME="$SANDBOX/talos-home"
REPO="$SANDBOX/fixture"
ADD="$SANDBOX/fixture2"
mkdir -p "$GHOME" "$REPO" "$ADD" || exit 1
git -C "$REPO" init -q || exit 1
git -C "$REPO" remote add origin git@github.com:acme/widget.git || exit 1
git -C "$ADD" init -q || exit 1
git -C "$ADD" remote add origin git@github.com:acme/gadget.git || exit 1

export TALOS_HOME="$GHOME" TALOS_SETTINGS_NO_OPEN=1 TALOS_HERMES_ENV="$SANDBOX/hermes.env"
export TALOS_SETTINGS_LIMIT_S=5
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_SETTINGS_IDLE_S
unset PIPELINE_REPO PIPELINE_PROJECT_NUMBER PIPELINE_BOARD_OWNER PIPELINE_STATUS_FIELD
unset PIPELINE_SLACK_CHANNEL PIPELINE_DISCORD_CHANNEL PIPELINE_BUZZ_CHANNEL PIPELINE_BUZZ_RELAY

( cd "$REPO" && bash "$TALOS" map ) > "$SANDBOX/map.out" 2>&1 || exit 1
# The page opens the events log as it is: a pipe there blocks the request.
EVENTS="$REPO/.git/talos/events.jsonl"
mkdir -p "${EVENTS%/*}" || exit 1

PIDS=""
trap '_is_trap_owner && { [ -z "$PIDS" ] || kill -9 $PIDS 2>/dev/null; }; _sandbox_cleanup' EXIT

SRV_OUT="$SANDBOX/ui.out"; SRV_ERR="$SANDBOX/ui.err"
gone() { ! kill -0 "$SRV_PID" 2>/dev/null; }
started() { grep -q '^ui=' "$SRV_OUT" || gone; }
# serve [--service]: a dashboard on a port of its own.
serve() {
  : > "$SRV_OUT"
  ( cd "$REPO" && exec bash "$TALOS" ui --no-open --port 0 "$@" ) > "$SRV_OUT" 2> "$SRV_ERR" &
  SRV_PID=$!
  PIDS="$PIDS $SRV_PID"
  wait_until 20 started
  address "$(sed -n 's/^ui=//p' "$SRV_OUT" | head -1)"
}
# address <url>: where the requests of the cases below go.
address() {
  URL="$1"
  _hostpart="${URL#*://}"
  BASE="http://${_hostpart%%/*}"
  PORT="${BASE##*:}"
  TOKEN="${URL##*\?t=}"
}
# A server that does not end is killed: a failing case must not hang the file.
stop() {
  kill "$SRV_PID" 2>/dev/null
  wait_until 5 gone || kill -9 "$SRV_PID" 2>/dev/null
  wait "$SRV_PID" 2>/dev/null
}
# get <path> / add <folder>: the status of the answer, 000 when there was none.
get() { curl -s --max-time 30 --noproxy '*' -o /dev/null -w '%{http_code}' -b "talos_settings=$TOKEN" "$BASE$1"; }
add() {
  curl -s --max-time 30 --noproxy '*' -o /dev/null -w '%{http_code}' -b "talos_settings=$TOKEN" \
    -H "Origin: $BASE" --data "$(printf '{"path": "%s"}' "$1")" "$BASE/add"
}
# release <pipe>: a normal file takes its place, and whoever waits on it reads
# the end of the pipe.
release() {
  mv "$1" "$1.held" && : > "$1" || return 1
  python3 -I -c 'import os, sys
try:
    os.close(os.open(sys.argv[1], os.O_WRONLY | os.O_NONBLOCK))
except OSError:
    pass' "$1.held"
  rm -f "$1.held"
}
# ends <label> <seconds> <status>: the server ends by itself, with that status.
ends() {
  if wait_until "$2" gone; then
    wait "$SRV_PID"
    assert_eq "$3" "$?" "$1"
  else
    fail "$1" "still running after $2 s"
    stop
  fi
}
# exited <label> <kind>: the server ends by itself with an error, after one line
# that names the kind of request and the code line and holds no token.
exited() {
  ends "$1: the server exits with an error" 30 1
  LINE="$(grep 'request ran over' "$SRV_ERR")"
  assert_eq "1" "$(grep -c 'request ran over' "$SRV_ERR")" "$1: it prints one line"
  assert_contains "$LINE" "a $2 request ran over" "$1: the line names the kind of request"
  if grep -qE 'stuck at talos[A-Za-z_-]*\.py:[0-9]+' <<<"$LINE"; then
    pass "$1: and the code line"
  else
    fail "$1: and the code line" "line: $LINE"
  fi
  assert_not_contains "$(cat "$SRV_ERR")" "$TOKEN" "$1: and holds no token"
}

# ── AC1: within the limit nothing changes ────────────────────────────────────
serve
mkfifo "$EVENTS" || exit 1
get / > "$SANDBOX/slow.code" &
SLOW=$!
# A client that takes longer than the limit to send its body: that is its own
# pace, not a request the server is stuck on.
python3 -I -c 'import socket, sys, time
port, token = int(sys.argv[1]), sys.argv[2]
s = socket.create_connection(("127.0.0.1", port), timeout=30)
s.sendall(("PUT / HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nCookie: talos_settings=%s\r\n"
           "Content-Length: 2\r\n\r\n{" % (port, token)).encode())
time.sleep(7)
s.sendall(b"}")
print(s.recv(100).split()[1].decode())' "$PORT" "$TOKEN" > "$SANDBOX/body.code" 2>&1 &
BODY=$!
sleep 1
release "$EVENTS" || exit 1
wait "$SLOW" "$BODY"
assert_eq "200" "$(cat "$SANDBOX/slow.code")" "AC1 a request that waited and got its file is answered"
assert_eq "405" "$(cat "$SANDBOX/body.code")" "AC1 a client slow to send its body is answered"
assert_eq "200" "$(get /)" "AC1 and the server still serves, past the limit"
assert_not_contains "$(cat "$SRV_ERR")" "request ran over" "AC1 with no line about it"

# ── AC1: a request that never ends ───────────────────────────────────────────
rm -f "$EVENTS" && mkfifo "$EVENTS" || exit 1
assert_eq "000" "$(get /)" "AC1 the stuck request gets no page"
exited "AC1 a stuck page" page
assert_contains "$LINE" "start it again with: talos.sh ui" "AC1 a server started by hand says how to start it again"
assert_eq "absent" "$([ -e "$GHOME/ui.json" ] && echo there || echo absent)" "AC1 and removes its record"

# ── AC3: started again with the pipe gone ────────────────────────────────────
rm -f "$EVENTS"
serve
assert_eq "200" "$(get /)" "AC3 started again after the pipe is gone, the server serves the page"
stop

# ── AC2: many stuck requests, under the service manager ──────────────────────
serve --service
mkfifo "$EVENTS" || exit 1
REQS=""
for _ in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do
  get / > /dev/null &
  REQS="$REQS $!"
done
exited "AC2 20 stuck requests" page
assert_contains "$LINE" "the service manager starts it again" "AC2 a service says the manager restarts it"
wait $REQS
rm -f "$EVENTS"

# ── AC2: the stuck request holds the save lock ───────────────────────────────
# Adding a checkout runs `talos.sh map` under the lock, and that reads every
# project's events log; a second save waits for the lock. `stopping`: a stop
# arrives meanwhile, and the close must not wait for that lock for ever.
for how in running stopping; do
  serve
  mkfifo "$EVENTS" || exit 1
  : > "$SANDBOX/add.code"
  add "$ADD" > "$SANDBOX/add.code" &
  REQS=$!
  sleep 1
  add "$ADD" > /dev/null &
  REQS="$REQS $!"
  sleep 6
  assert_eq "running, unanswered" "$(gone && echo gone || echo running), $(grep -q . "$SANDBOX/add.code" && echo "answered $(cat "$SANDBOX/add.code")" || echo unanswered)" \
    "AC2 ($how) a save has longer than a page"
  [ "$how" = running ] || kill -TERM "$SRV_PID"
  exited "AC2 ($how) a stuck save holding the lock" save
  release "$EVENTS" || exit 1
  wait $REQS
  rm -f "$EVENTS"
done

# ── AC2: a stop while a page is stuck ────────────────────────────────────────
# The fleet page reads each project in a thread pool, which a normal exit joins.
serve
mkfifo "$EVENTS" || exit 1
get / > /dev/null &
REQS=$!
sleep 1
kill -TERM "$SRV_PID"
ends "AC2 a stop ends the process while a page is stuck" 3 0
release "$EVENTS" || exit 1
wait $REQS
rm -f "$EVENTS"

# ── AC6: nobody reads the output any more ────────────────────────────────────
# Each line the server still writes fails on a broken pipe: the exit does not.
# A save writes such a line after the file, and POST /shutdown one for a
# ui.stopped it cannot write (a directory stands there).
save_body() {
  python3 -I -c 'import hashlib, json, os, sys
path = sys.argv[1]
print(json.dumps({"files": [{"file": "global", "path": path,
    "sha256": hashlib.sha256(open(path, "rb").read()).hexdigest() if os.path.exists(path) else "",
    "changes": [{"op": "set", "key": "agents.roles.qa.stage_timeout_s", "value": 1800}]}]}))' "$GHOME/talos.pipeline.json"
}
mkfifo "$SANDBOX/ui.pipe" || exit 1
for how in limit signal shutdown; do
  ( cd "$REPO" && exec bash "$TALOS" ui --no-open --port 0 ) > "$SANDBOX/ui.pipe" 2>&1 &
  SRV_PID=$!
  PIDS="$PIDS $SRV_PID"
  address "$(grep -m1 '^ui=' "$SANDBOX/ui.pipe" | cut -c4-)"  # and the reader goes
  [ "$how" != limit ] || assert_eq "200" "$(curl -s --max-time 30 --noproxy '*' -o /dev/null -w '%{http_code}' \
    -b "talos_settings=$TOKEN" -H "Origin: $BASE" --data "$(save_body)" "$BASE/save")" \
    "AC6 output gone: a save is still answered"
  mkfifo "$EVENTS" || exit 1
  get / > /dev/null &
  REQS=$!
  [ "$how" = limit ] || sleep 1
  case "$how" in
    limit) ends "AC6 output gone: a stuck page still ends the server with an error" 30 1 ;;
    signal) kill -TERM "$SRV_PID"
            ends "AC6 output gone: a stop still ends the process" 3 0 ;;
    shutdown) mkdir "$GHOME/ui.stopped" || exit 1
              assert_eq "200" "$(curl -s --max-time 10 --noproxy '*' -o /dev/null -w '%{http_code}' \
                -H "X-Talos-Token: $TOKEN" --data "" "$BASE/shutdown")" "AC6 output gone: POST /shutdown is answered"
              ends "AC6 output gone and no marker: POST /shutdown still ends the process" 5 0
              rmdir "$GHOME/ui.stopped" ;;
  esac
  assert_eq "absent" "$([ -e "$GHOME/ui.json" ] && echo there || echo absent)" "AC6 ($how) and its record is removed"
  release "$EVENTS" || exit 1
  wait $REQS
  rm -f "$EVENTS"
done

# ── AC6: the main loop itself fails while a page is stuck ────────────────────
# A `python3` that runs the server with a `select` that fails once the marker is
# there. 3 s is inside the page's limit: the error itself ends the process.
mkdir -p "$SANDBOX/broken" || exit 1
cat > "$SANDBOX/broken/loop.py" <<'PY'
import os, runpy, selectors, sys
marker, sys.argv = sys.argv[1], sys.argv[2:]
real = selectors.DefaultSelector.select
def select(self, timeout=None):
    if os.path.exists(marker):
        raise OSError("broken")
    return real(self, timeout)
selectors.DefaultSelector.select = select
runpy.run_path(sys.argv[0], run_name="__main__")
PY
printf '#!/bin/sh\ncase "$2" in *talos-settings.py) shift; set -- -I "%s" "%s" "$@" ;; esac\nexec "%s" "$@"\n' \
  "$SANDBOX/broken/loop.py" "$SANDBOX/break-loop" "$(command -v python3)" > "$SANDBOX/broken/python3"
chmod +x "$SANDBOX/broken/python3" || exit 1
PATH="$SANDBOX/broken:$PATH" serve
mkfifo "$EVENTS" || exit 1
get / > /dev/null &
REQS=$!
sleep 1
: > "$SANDBOX/break-loop"
ends "AC6 a failed main loop ends the process with an error" 3 1
assert_eq "absent" "$([ -e "$GHOME/ui.json" ] && echo there || echo absent)" "AC6 and its record is removed"
release "$EVENTS" || exit 1
wait $REQS
rm -f "$EVENTS" "$SANDBOX/break-loop"

# ── AC1: helper calls that do not answer ─────────────────────────────────────
# A `bash` that waits 3 s while the marker is there stands in for slow resolvers:
# two calls, each inside the 5 s limit, together over it.
mkdir -p "$SANDBOX/bin" || exit 1
printf '#!/bin/sh\n[ ! -e "%s" ] || case "$*" in *--show*) sleep 3 ;; esac\nexec "%s" "$@"\n' \
  "$SANDBOX/slow-helpers" "$(command -v bash)" > "$SANDBOX/bin/bash"
chmod +x "$SANDBOX/bin/bash" || exit 1
PATH="$SANDBOX/bin:$PATH" serve
: > "$SANDBOX/slow-helpers"
assert_eq "200" "$(get /)" "AC1 slow helper calls end inside the limit and the page is served"
assert_not_contains "$(cat "$SRV_ERR")" "request ran over" "AC1 and nothing restarts"
rm -f "$SANDBOX/slow-helpers"
stop

finish

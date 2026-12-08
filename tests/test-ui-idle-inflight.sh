#!/usr/bin/env bash
# Tests for #1264: the ui/settings server counts requests in flight and closes
# as idle only when none is in flight and the last one ended at least
# TALOS_SETTINGS_IDLE_S seconds ago -- a render slower than the idle window is
# answered instead of being killed mid-request.
#   AC1 idle=1, a project page whose `pipeline-config.sh --show` takes ~2 s:
#       the GET with the session cookie answers 200, and the server is still
#       running right after the reply
#   AC2 after that reply, with no further requests, the server exits 0 within
#       the idle window plus 2 s and prints `settings: closed reason=idle`
#   AC3 the same slow render, but `--show` then exits non-zero: the GET is still
#       answered (200 with the --show failed banner, or 500), and afterwards the
#       server exits 0 idle within the idle window plus 2 s
#   AC4 a request turned away early (GET / with no cookie and no token, 403)
#       leaves nothing in flight: the server exits 0 idle within 1 + 2 s
#   AC5 a server that receives no request exits 0 idle within 1 + 2 s
#
# The server runs from a copied scripts directory whose pipeline-config.sh is a
# stub: it sleeps on `--show` only, then runs the real script kept beside it
# (or exits 3 when STUB_SHOW_FAIL=1). One server per criterion, one at a time
# (a live ui.json record would make the next start point at the old server).
#
# Sandboxed: TALOS_HOME and the fixture repo live inside $SANDBOX, so the real
# ~/.talos is never read. Every request goes to 127.0.0.1 only.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

GHOME="$SANDBOX/talos-home"
REPO="$SANDBOX/fixture"
COPY="$SANDBOX/scripts-copy"
mkdir -p "$GHOME" "$REPO" || exit 1
git -C "$REPO" init -q || exit 1
git -C "$REPO" remote add origin git@github.com:acme/widget.git || exit 1

export TALOS_HOME="$GHOME"
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_SETTINGS_NO_OPEN STUB_SHOW_FAIL
unset PIPELINE_REPO PIPELINE_PROJECT_NUMBER PIPELINE_BOARD_OWNER PIPELINE_STATUS_FIELD
unset PIPELINE_SLACK_CHANNEL PIPELINE_DISCORD_CHANNEL PIPELINE_BUZZ_CHANNEL PIPELINE_BUZZ_RELAY
export TALOS_PROFILE_RUNNER_OPTIONAL=1  # what talos.sh exports before the server
export TALOS_SETTINGS_IDLE_S=1

# The map registry names this checkout, so /project/acme/widget resolves.
mkdir -p "$GHOME/maps" || exit 1
printf '%s' "{\"acme/widget\": {\"root\": \"$REPO\"}}" > "$GHOME/maps/index.json"

# The copied scripts tree: CONFIG_SH (HERE/pipeline-config.sh) is the stub.
cp -R "$TALOS_ROOT/scripts" "$COPY" || exit 1
mv "$COPY/pipeline-config.sh" "$COPY/pipeline-config-real.sh" || exit 1
cat > "$COPY/pipeline-config.sh" <<'STUB' || exit 1
#!/usr/bin/env bash
# Test stub (#1264): a slow `--show`, optionally failing; every other call is
# the real script's.
if [ "${1:-}" = "--show" ]; then
  sleep 2
  [ "${STUB_SHOW_FAIL:-}" = 1 ] && { echo "stub: --show refused" >&2; exit 3; }
fi
exec bash "$(dirname "$0")/pipeline-config-real.sh" "$@"
STUB
chmod +x "$COPY/pipeline-config.sh" || exit 1

PIDS=""
trap '_is_trap_owner && { [ -z "$PIDS" ] || kill $PIDS 2>/dev/null; }; _sandbox_cleanup' EXIT

exited() { ! kill -0 "$SRV_PID" 2>/dev/null; }
started() { grep -q '^settings=' "$SRV_OUT" || exited; }
# start <name>: run the copied server in the fixture repo, wait for its first
# line. Sets SRV_PID, SRV_OUT, BASE, TOKEN.
start() {
  SRV_OUT="$SANDBOX/$1.out"
  : > "$SRV_OUT"
  ( cd "$REPO" && exec python3 -I "$COPY/talos-settings.py" --no-open --port 0 ) \
    > "$SRV_OUT" 2> "$SANDBOX/$1.err" &
  SRV_PID=$!
  PIDS="$PIDS $SRV_PID"
  wait_until 10 started
  local url hostport
  url="$(sed -n 's/^settings=//p' "$SRV_OUT" | head -1)"
  hostport="${url#*://}"; hostport="${hostport%%/*}"
  BASE="http://$hostport"
  TOKEN="${url##*\?t=}"
}
stop() { kill "$SRV_PID" 2>/dev/null; wait "$SRV_PID" 2>/dev/null; }
req() { curl -s --max-time 10 --noproxy '*' "$@"; }
# closes_idle <label>: the server exits 0 within the idle window plus 2 s and
# prints the idle close line; a server still up is stopped.
closes_idle() {
  if wait_until 3 exited; then
    local rc=0
    wait "$SRV_PID" || rc=$?
    assert_eq "0" "$rc" "$1 exits 0 within the idle window plus 2 s"
  else
    fail "$1 exits 0 within the idle window plus 2 s" "still running"
    stop
  fi
  assert_contains "$(cat "$SRV_OUT")" "settings: closed reason=idle" "$1 prints settings: closed reason=idle"
}

# ── AC1 + AC2: a render slower than the idle window is answered ──────────────
start slow
P="$SANDBOX/slow.html"
CODE="$(req -o "$P" -w '%{http_code}' -b "talos_settings=$TOKEN" "$BASE/project/acme/widget")"
if exited; then ALIVE=no; else ALIVE=yes; fi
assert_eq "200" "$CODE" "AC1 the slow GET /project/<slug> answers 200"
assert_eq "yes" "$ALIVE" "AC1 the server is still running right after the slow reply"
if [ "$CODE" = 200 ]; then
  closes_idle "AC2 after the slow reply, with no further requests, the server"
else
  fail "AC2 after the slow reply the server closes idle" "no slow reply was received (got: $CODE)"
  stop
fi

# ── AC3: a slow render that fails is answered, and nothing stays in flight ───
export STUB_SHOW_FAIL=1
start failing
P="$SANDBOX/failing.html"
CODE="$(req -o "$P" -w '%{http_code}' -b "talos_settings=$TOKEN" "$BASE/project/acme/widget")"
unset STUB_SHOW_FAIL
case "$CODE" in
  200)
    if grep -q 'pipeline-config.sh --show failed' "$P"; then
      pass "AC3 the failing slow GET is answered (200 with the --show failed banner)"
    else
      fail "AC3 the failing slow GET is answered (200 with the --show failed banner)" \
        "200 without the banner"
    fi ;;
  500) pass "AC3 the failing slow GET is answered (500)" ;;
  *) fail "AC3 the failing slow GET is answered (200 with the banner, or 500)" "got: $CODE" ;;
esac
case "$CODE" in
  200|500) closes_idle "AC3 afterwards, with no further requests, the server" ;;
  *) fail "AC3 afterwards the server closes idle" "the failing slow GET was not answered"; stop ;;
esac

# ── AC4: an early 403 leaves nothing in flight ───────────────────────────────
start forbidden
assert_eq "403" "$(req -o /dev/null -w '%{http_code}' "$BASE/")" \
  "AC4 GET / with no cookie and no token is 403"
closes_idle "AC4 after the 403, with no further requests, the server"

# ── AC5: an untouched server still closes idle ───────────────────────────────
start untouched
closes_idle "AC5 with no request at all the server"

finish

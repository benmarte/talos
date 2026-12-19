#!/usr/bin/env bash
# The dashboard stays up (#1585): no idle exit unless TALOS_SETTINGS_IDLE_S asks
# for one, `talos.sh ui --stop` (POST /shutdown with the record's token), the
# <TALOS_HOME>/ui.stopped marker that keeps the status-line autostart and
# `ui --service` from starting it again, and the Fleet view's Turn off button.
# Sandboxed: TALOS_HOME and the fixture repo live under $SANDBOX; every server
# this file starts is stopped by the test or killed by the trap.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
GHOME="$SANDBOX/home"
REPO="$SANDBOX/repo"
MARK="$GHOME/ui.stopped"
mkdir -p "$GHOME" "$REPO" || exit 1
git -c init.defaultBranch=main -C "$REPO" init -q || exit 1
git -C "$REPO" remote add origin git@github.com:acme/widget.git || exit 1
printf '%s\n' '{"vcs": {"provider": "github", "repo": "acme/widget"}}' > "$REPO/talos.pipeline.json" || exit 1
export TALOS_HOME="$GHOME"
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_SETTINGS_IDLE_S \
      TALOS_SETTINGS_NO_OPEN TALOS_STATUSLINE_LINKS TALOS_STATUS_DEBUG

REPO_REAL="$(cd "$REPO" && pwd -P)" || exit 1
PIDS=""
# The trap also stops a detached server a status-line draw started for this repo.
trap '_is_trap_owner && { kill $PIDS $(pgrep -f "talos-settings\.py.*--repo $REPO_REAL") 2>/dev/null; }; _sandbox_cleanup' EXIT
exited() { ! kill -0 "$SRV" 2>/dev/null; }
started() { grep -q '^ui=' "$OUT" || exited; }
# serve NAME CMD...: start a server (or a start that may not serve) in the
# fixture repo and wait for its ui= line or its exit. Sets SRV OUT BASE TOKEN.
serve() {
  OUT="$SANDBOX/$1.out"
  shift
  ( cd "$REPO" && exec "$@" ) > "$OUT" 2>&1 < /dev/null &
  SRV=$!
  PIDS="$PIDS $SRV"
  wait_until 20 started
  local url hp
  url="$(sed -n 's/^ui=//p' "$OUT" | head -1)"
  hp="${url#http://}"
  BASE="http://${hp%%/*}"
  TOKEN="${url##*\?t=}"
}
direct() { serve "$1" python3 -I "$TALOS_ROOT/scripts/talos-settings.py" --ui --no-open --port 0; }
# ended: END is the exit code the server ended with within 10 s; one still up is killed.
ended() {
  END=0
  if wait_until 10 exited; then wait "$SRV" || END=$?
  else kill "$SRV" 2>/dev/null; wait "$SRV" 2>/dev/null; END=running; fi
}
post() { curl -s --max-time 10 --noproxy '*' -o "$SANDBOX/post.out" -w '%{http_code}' -X POST "$@" "$BASE/shutdown"; }
alive_code() { curl -s --max-time 10 --noproxy '*' -o /dev/null -w '%{http_code}' -b "talos_settings=$TOKEN" "$BASE/alive"; }
mode() { python3 -I -c 'import os,stat,sys; print(oct(stat.S_IMODE(os.lstat(sys.argv[1]).st_mode)))' "$1" 2>/dev/null; }

# ── AC1: no idle exit by default; a positive TALOS_SETTINGS_IDLE_S still has one ─
direct quiet
sleep 3
assert_eq "204" "$(alive_code)" "AC1 with TALOS_SETTINGS_IDLE_S unset the server answers after a quiet period"

# ── AC5: /shutdown without the token header or the cookie is 403 ─────────────
assert_eq "403" "$(post -H "Origin: $BASE")" "AC5 a POST to /shutdown with neither X-Talos-Token nor the cookie is 403"
assert_eq "403" "$(post -H "X-Talos-Token: $(printf 'b%.0s' $(seq 64))")" "AC5 a POST with a wrong X-Talos-Token is 403"
assert_eq "204" "$(alive_code)" "AC5 the server keeps running after the refused POSTs"

# ── AC4: the Fleet view's Turn off control and its write checks ──────────────
FLEET="$(curl -s --max-time 30 --noproxy '*' -b "talos_settings=$TOKEN" "$BASE/")"
assert_contains "$FLEET" 'action="/shutdown"' "AC4 the Fleet view holds a form that posts to /shutdown"
assert_contains "$FLEET" "Turn off dashboard" "AC4 the Fleet view holds a Turn off dashboard control"
assert_eq "403" "$(post -H "Origin: http://evil.example")" "AC4 a POST without the cookie is 403"
assert_eq "403" "$(post -b "talos_settings=$TOKEN" -H "Origin: http://evil.example")" "AC4 a POST with another Origin is 403"
assert_eq "204" "$(alive_code)" "AC4 the refused POSTs leave the server running"
rm -f "$MARK"
assert_eq "200" "$(post -b "talos_settings=$TOKEN" -H "Origin: $BASE")" "AC4 a POST with the cookie and the server's Origin is 200"
assert_contains "$(cat "$SANDBOX/post.out")" "Dashboard turned off. Start it again with talos.sh ui." "AC4 the answer says how to start it again"
ended; assert_eq "0" "$END" "AC4 the button stops the server with exit 0"
assert_contains "$(cat "$OUT")" "settings: closed reason=stopped" "AC4 the server prints settings: closed reason=stopped"
assert_eq "0o600" "$(mode "$MARK")" "AC4 the button writes ui.stopped"

export TALOS_SETTINGS_IDLE_S=2
direct idle
ended; assert_eq "0" "$END" "AC1 with TALOS_SETTINGS_IDLE_S=2 the server exits 0"
assert_contains "$(cat "$OUT")" "settings: closed reason=idle" "AC1 with TALOS_SETTINGS_IDLE_S=2 it prints settings: closed reason=idle"
unset TALOS_SETTINGS_IDLE_S

# ── AC2: talos.sh ui --stop ──────────────────────────────────────────────────
rm -f "$MARK"
direct stopped
STOP="$(cd "$REPO" && bash "$TALOS" ui --stop < /dev/null 2>&1)"; RC=$?
assert_eq "0 ui: stopped" "$RC $STOP" "AC2 ui --stop prints ui: stopped and exits 0"
ended; assert_eq "0" "$END" "AC2 the live server exits 0"
assert_contains "$(cat "$OUT")" "settings: closed reason=stopped" "AC2 the server prints settings: closed reason=stopped"
assert_eq "0o600" "$(mode "$MARK")" "AC2 ui --stop writes ui.stopped at mode 0600"
STOP="$(cd "$REPO" && bash "$TALOS" ui --stop < /dev/null 2>&1)"; RC=$?
assert_eq "0 ui: not running" "$RC $STOP" "AC2 with no live server ui --stop prints ui: not running and exits 0"

# ── AC3: what the marker does to starts ──────────────────────────────────────
LINE="$(cd "$REPO" && printf '' | bash "$TALOS_ROOT/scripts/talos-status.sh" 2>/dev/null)"
assert_contains "$LINE" "dashboard: stopped (talos.sh ui)" "AC3 the status line draws dashboard: stopped"
assert_file_absent "$GHOME/ui.start.lock" "AC3 the status-line autostart starts no server"
serve service bash "$TALOS" ui --service --no-open --port 0
ended; assert_eq "0" "$END" "AC3 ui --service exits 0 while ui.stopped exists"
assert_eq "ui: stopped by the user; run talos.sh ui to start it" "$(grep -v '^settings: ' "$OUT" | tail -1)" \
  "AC3 ui --service says the user stopped it and binds no port"
serve plain bash "$TALOS" ui --no-open --port 0
assert_eq "204" "$(alive_code)" "AC3 a plain talos.sh ui serves"
assert_file_absent "$MARK" "AC3 a plain talos.sh ui removes ui.stopped"
kill "$SRV" 2>/dev/null; wait "$SRV" 2>/dev/null

finish

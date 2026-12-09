#!/usr/bin/env bash
# test-one-dashboard-ui-link.sh -- #1237: one dashboard, the served one.
#   AC1 a valid <TALOS_HOME>/ui.json makes `talos-status.sh --line` end with an
#       OSC 8 `dashboard ↗` link to http://127.0.0.1:<port>/map/<file>?t=<token>
#   AC2 no ui.json, a dead pid, a symlink, a mode other than 0600, unparsable
#       JSON: no dashboard link, no `file://` text, the plain hint
#       `dashboard: talos.sh ui`
#   AC3 the server writes ui.json (mode 0600, its own pid, the port it bound,
#       its token) once it is listening; removes it on SIGTERM and on the idle
#       exit; leaves a record naming another pid alone
#   AC4 a second `talos.sh ui --no-open` and a second `talos.sh settings
#       --no-open` while a server is live print that server's URL (its port and
#       token) for their own repo, start no listener, and exit 0
#   AC5 `/` is the fleet view: one card per registry project linking
#       /map/<file> and /project/<slug>; `/projects` answers 404; the served map
#       page's "All projects" link is href="/"
#   AC6 `talos.sh map` writes no maps/index.html and prints no index= line; its
#       page and the served pages contain no `file://` and no `talos.sh ui --repo`
#   AC7 guard greps: the gear command block and the index.html writer are gone
#       from talos-map.py, the markers from talos_ui.py, the marker rewrite and
#       gear_links from talos-settings.py, the /projects page from
#       talos_settings_projects.py, the file:// map link from talos-status.sh
#   AC8 TALOS_STATUSLINE_LINKS=0 prints no link parts at all; the board link is
#       unchanged and independent of ui.json
#
# Sandboxed: TALOS_HOME and the fixture repos live under $SANDBOX, so the real
# ~/.talos is never read. Every request goes to 127.0.0.1 only.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
STATUS="$TALOS_ROOT/scripts/talos-status.sh"
GHOME="$SANDBOX/talos-home"
REPO="$SANDBOX/fixture"
REPO2="$SANDBOX/fixture2"
# Outside the sandbox on purpose: a directory with no git checkout at all, for
# the settings URL of a repo the registry does not know.
PLAIN="${SANDBOX}-plain"
ERR="$SANDBOX/err.txt"
mkdir -p "$GHOME" "$REPO" "$REPO2" "$PLAIN" || exit 1
git -C "$REPO" init -q || exit 1
git -C "$REPO" remote add origin git@github.com:acme/widget.git || exit 1
git -C "$REPO2" init -q || exit 1
git -C "$REPO2" remote add origin git@github.com:acme/gadget.git || exit 1

export TALOS_HOME="$GHOME"
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_SETTINGS_IDLE_S \
      TALOS_SETTINGS_NO_OPEN TALOS_STATUSLINE_LINKS
unset PIPELINE_REPO PIPELINE_PROJECT_NUMBER PIPELINE_BOARD_OWNER PIPELINE_STATUS_FIELD
unset PIPELINE_SLACK_CHANNEL PIPELINE_DISCORD_CHANNEL PIPELINE_BUZZ_CHANNEL PIPELINE_BUZZ_RELAY
printf '%s\n' '{"vcs": {"provider": "github", "repo": "acme/widget"}}' > "$REPO/talos.pipeline.json" || exit 1
# This file pins the link draw and the record lifecycle, not the status line
# starting a server. dashboard.autostart: false (#1287) is the off switch: with
# it, a draw that finds no live record prints the plain hint and starts nothing,
# which is exactly the draw these assertions were written against.
printf '%s\n' '{"dashboard": {"autostart": false}}' > "$GHOME/talos.pipeline.json" || exit 1

# The dashboards exist before anything reads the registry: the statusline link
# and the fleet page are built from what `talos.sh map` registered.
( cd "$REPO2" && bash "$TALOS" map ) > "$SANDBOX/map2.out" 2> "$SANDBOX/map2.err" || exit 1
( cd "$REPO" && bash "$TALOS" map ) > "$SANDBOX/map1.out" 2> "$SANDBOX/map1.err" || exit 1
MAP_FILE="$(sed -n 's/^map=//p' "$SANDBOX/map1.out")"
MAP2_FILE="$(sed -n 's/^map=//p' "$SANDBOX/map2.out")"
NAME="$(basename "$MAP_FILE")"
NAME2="$(basename "$MAP2_FILE")"
[ -f "$MAP_FILE" ] && [ -f "$MAP2_FILE" ] || exit 1
NAME_RE="$(printf '%s' "$NAME" | sed 's/\./\\./g')"
NAME2_RE="$(printf '%s' "$NAME2" | sed 's/\./\\./g')"
UI_JSON="$GHOME/ui.json"

# ── statusline fixtures ───────────────────────────────────────────────────────
ESC=$'\033'
DASH='dashboard ↗'
BOARD='board ↗'
HINT='talos idle · dashboard: talos.sh ui'
FAKE_TOKEN="$(printf 'a%.0s' $(seq 64))"    # 64 hex digits
osc() { printf '%s]8;;%s%s\\%s%s]8;;%s\\' "$ESC" "$1" "$ESC" "$2" "$ESC" "$ESC"; }

sleep 0 & DEAD_PID=$!
wait "$DEAD_PID" 2>/dev/null                 # a pid this shell reaped: certainly dead

# ui_record PID PORT TOKEN [MODE] -- write <TALOS_HOME>/ui.json by hand.
ui_record() {
  python3 -I -c 'import json,os,sys
path = os.path.join(sys.argv[1], "ui.json")
with open(path, "w") as handle:
    json.dump({"pid": int(sys.argv[2]), "port": int(sys.argv[3]), "token": sys.argv[4]}, handle)
os.chmod(path, int(sys.argv[5], 8))' "$GHOME" "$1" "$2" "$3" "${4:-600}"
}

# run_status ARGS... -- talos-status.sh --line inside the fixture checkout.
run_status() { OUT="$(cd "$REPO" && printf '' | bash "$STATUS" "$@" 2>"$ERR")"; RC=$?; }

# ── AC1: a live record links the served dashboard ─────────────────────────────
ui_record "$$" 1234 "$FAKE_TOKEN"
run_status --line
assert_eq "talos idle · $(osc "http://127.0.0.1:1234/map/$NAME?t=$FAKE_TOKEN" "$DASH")" "$OUT" \
  "AC1 a valid ui.json links dashboard ↗ to the served page"
assert_eq "0" "$RC" "AC1 exit 0"
assert_not_contains "$OUT" "file://" "AC1 the line carries no file:// text"

# ── AC2: no live record: the plain hint, never a file:// link ─────────────────
rm -f "$UI_JSON"
run_status --line
assert_eq "$HINT" "$OUT" "AC2 no ui.json: the plain hint"
ui_record "$DEAD_PID" 1234 "$FAKE_TOKEN"
run_status --line
assert_eq "$HINT" "$OUT" "AC2 a dead pid: the plain hint"
rm -f "$UI_JSON"
ui_record "$$" 1234 "$FAKE_TOKEN"
mv "$UI_JSON" "$SANDBOX/real-ui.json" && ln -s "$SANDBOX/real-ui.json" "$UI_JSON"
run_status --line
assert_eq "$HINT" "$OUT" "AC2 a symlink: the plain hint"
rm -f "$UI_JSON"
ui_record "$$" 1234 "$FAKE_TOKEN" 644
run_status --line
assert_eq "$HINT" "$OUT" "AC2 mode 0644: the plain hint"
ui_record "$$" 1234 "$FAKE_TOKEN"
printf '%s\n' '{not json' > "$UI_JSON"
chmod 600 "$UI_JSON"
run_status --line
assert_eq "$HINT" "$OUT" "AC2 unparsable JSON: the plain hint"
assert_not_contains "$OUT" "file://" "AC2 the line carries no file:// text"
assert_not_contains "$OUT" "$ESC" "AC2 the plain hint carries no OSC 8 escape"
rm -f "$UI_JSON"

# ── the server harness ────────────────────────────────────────────────────────
PIDS=""
trap '_is_trap_owner && { [ -z "$PIDS" ] || kill $PIDS 2>/dev/null; rm -rf "${PLAIN:?}"; }; _sandbox_cleanup' EXIT
exited() { ! kill -0 "$SRV_PID" 2>/dev/null; }
# start_ui NAME [DIR]: run `talos.sh ui --no-open --port 0` in DIR (default the
# fixture) and wait for its first line. Sets SRV_PID, SRV_OUT, URL, BASE, PORT, TOKEN.
start_ui() {
  local dir="${2:-$REPO}"
  SRV_OUT="$SANDBOX/$1.out"
  : > "$SRV_OUT"
  ( cd "$dir" && exec bash "$TALOS" ui --no-open --port 0 ) > "$SRV_OUT" 2> "$SANDBOX/$1.err" &
  SRV_PID=$!
  PIDS="$PIDS $SRV_PID"
  wait_until 15 started_line
  URL="$(sed -n 's/^ui=//p' "$SRV_OUT" | head -1)"
  _hostpart="${URL#*://}"
  BASE="http://${_hostpart%%/*}"
  PORT="${BASE##*:}"
  TOKEN="${URL##*\?t=}"
}
started_line() { grep -q '^ui=' "$SRV_OUT" || exited; }
stop_ui() { kill "$SRV_PID" 2>/dev/null; wait "$SRV_PID" 2>/dev/null; }
req() { curl -s --max-time 10 --noproxy '*' "$@"; }
code() { req -o /dev/null -w '%{http_code}' "$@"; }
page() { req -o "$2" -b "talos_settings=$TOKEN" "$BASE$1"; [ -f "$2" ] || : > "$2"; }
# probe -- ui.json as key=value lines: its mode, its shape and its fields. An
# absent file reports mode=absent rather than a traceback.
probe() {
  python3 -I -c 'import json,os,stat,sys
try:
    st = os.lstat(sys.argv[1])
except OSError:
    print("mode=absent"); print("reg=False"); print("link=False")
    print("pid="); print("port="); print("token=")
    raise SystemExit
try:
    rec = json.load(open(sys.argv[1]))
except ValueError:
    rec = {}
print("mode=%s" % oct(stat.S_IMODE(st.st_mode)))
print("reg=%s" % stat.S_ISREG(st.st_mode))
print("link=%s" % stat.S_ISLNK(st.st_mode))
print("pid=%s" % rec.get("pid"))
print("port=%s" % rec.get("port"))
print("token=%s" % rec.get("token"))' "$UI_JSON"
}

# ── AC3: the server's own record ──────────────────────────────────────────────
start_ui rec "$REPO"
PROBE="$(probe)"
assert_eq "mode=0o600" "$(grep '^mode=' <<<"$PROBE")" "AC3 ui.json is mode 0600"
assert_eq "reg=True" "$(grep '^reg=' <<<"$PROBE")" "AC3 ui.json is a regular file"
assert_eq "link=False" "$(grep '^link=' <<<"$PROBE")" "AC3 ui.json is no symlink"
assert_eq "pid=$SRV_PID" "$(grep '^pid=' <<<"$PROBE")" "AC3 ui.json names the server's own pid"
assert_eq "port=$PORT" "$(grep '^port=' <<<"$PROBE")" "AC3 ui.json names the port it bound"
assert_eq "token=$TOKEN" "$(grep '^token=' <<<"$PROBE")" "AC3 ui.json names the server's token"
kill -TERM "$SRV_PID"
if wait_until 8 exited; then
  wait "$SRV_PID" 2>/dev/null
  assert_file_absent "$UI_JSON" "AC3 SIGTERM removes the record"
else
  fail "AC3 SIGTERM stops the server" "still running"
  kill -9 "$SRV_PID" 2>/dev/null; wait "$SRV_PID" 2>/dev/null
fi

export TALOS_SETTINGS_IDLE_S=1
start_ui idle "$REPO"
if wait_until 10 exited; then
  rc=0; wait "$SRV_PID" 2>/dev/null || rc=$?
  assert_eq "0" "$rc" "AC3 the idle exit is clean"
else
  fail "AC3 the idle exit stops the server" "still running"
  kill "$SRV_PID" 2>/dev/null; wait "$SRV_PID" 2>/dev/null
fi
assert_file_absent "$UI_JSON" "AC3 the idle exit removes the record"
unset TALOS_SETTINGS_IDLE_S

start_ui foreign "$REPO"
ui_record "$$" "$PORT" "$TOKEN"              # the record now names this shell
kill -TERM "$SRV_PID"
wait_until 8 exited || { fail "AC3 the foreign-pid server stops" "still running"; kill -9 "$SRV_PID" 2>/dev/null; }
wait "$SRV_PID" 2>/dev/null
assert_file_exists "$UI_JSON" "AC3 a record naming another pid survives its exit"
assert_eq "pid=$$" "$(grep '^pid=' <<<"$(probe)")" "AC3 it is left exactly as it was"
rm -f "$UI_JSON"

# ── AC4: one server at a time ─────────────────────────────────────────────────
start_ui first "$REPO"
ui_record "$$" 1234 "$FAKE_TOKEN"            # positive control: the probe reads
assert_eq "pid=$$" "$(grep '^pid=' <<<"$(probe)")" "AC4 fixture: probe reads ui.json"
ui_record "$SRV_PID" "$PORT" "$TOKEN"
SECOND="$SANDBOX/second.out"
run_bounded 20 sh -c 'cd "$1" && exec bash "$2" ui --no-open' _ "$REPO2" "$TALOS" \
  > "$SECOND" 2> "$SANDBOX/second.err"
RC2=$?
assert_eq "0" "$RC2" "AC4 the second talos.sh ui exits 0"
assert_eq "1" "$(grep -c . "$SECOND")" "AC4 it prints one line"
if grep -qE "^ui=http://127\.0\.0\.1:${PORT}/map/${NAME2_RE}\?t=${TOKEN}$" "$SECOND"; then
  pass "AC4 it prints the first server's port and token with its own dashboard"
else
  fail "AC4 it prints the first server's port and token with its own dashboard" "got: $(head -c 300 "$SECOND")"
fi
THIRD="$SANDBOX/third.out"
run_bounded 20 sh -c 'cd "$1" && exec bash "$2" settings --no-open' _ "$REPO" "$TALOS" \
  > "$THIRD" 2> "$SANDBOX/third.err"
RC3=$?
assert_eq "0" "$RC3" "AC4 the second talos.sh settings exits 0"
if grep -qE "^settings=http://127\.0\.0\.1:${PORT}/project/acme/widget\?t=${TOKEN}$" "$THIRD"; then
  pass "AC4 settings prints the first server's settings page for this repo"
else
  fail "AC4 settings prints the first server's settings page for this repo" "got: $(head -c 300 "$THIRD")"
fi
FOURTH="$SANDBOX/fourth.out"
run_bounded 20 sh -c 'cd "$1" && exec bash "$2" settings --no-open' _ "$PLAIN" "$TALOS" \
  > "$FOURTH" 2> "$SANDBOX/fourth.err"
assert_eq "0" "$?" "AC4 settings in an unknown checkout exits 0"
if grep -qE "^settings=http://127\.0\.0\.1:${PORT}/global\?t=${TOKEN}$" "$FOURTH"; then
  pass "AC4 an unknown checkout is sent to the global settings page"
else
  fail "AC4 an unknown checkout is sent to the global settings page" "got: $(head -c 300 "$FOURTH")"
fi
assert_eq "pid=$SRV_PID" "$(grep '^pid=' <<<"$(probe)")" "AC4 the second invocations left the record alone"
stop_ui
rm -f "$UI_JSON"

# ── AC5: / is the fleet, /projects is gone ────────────────────────────────────
start_ui fleet "$REPO"
assert_eq "200" "$(code -b "talos_settings=$TOKEN" "$BASE/")" "AC5 / answers 200"
FLEET="$SANDBOX/fleet.html"
page / "$FLEET"
BODY="$(cat "$FLEET")"
assert_contains "$BODY" "href=\"/map/$NAME\"" "AC5 the fleet page links acme/widget's dashboard"
assert_contains "$BODY" "href=\"/map/$NAME2\"" "AC5 the fleet page links acme/gadget's dashboard"
assert_contains "$BODY" "href=\"/project/acme/widget\"" "AC5 the fleet page links acme/widget's settings"
assert_contains "$BODY" "href=\"/project/acme/gadget\"" "AC5 the fleet page links acme/gadget's settings"
assert_eq "404" "$(code -b "talos_settings=$TOKEN" "$BASE/projects")" "AC5 /projects answers 404"
SERVED_MAP="$SANDBOX/served-map.html"
page "/map/$NAME" "$SERVED_MAP"
assert_contains "$(cat "$SERVED_MAP")" 'href="/"' "AC5 the served map page's All projects link is /"
assert_not_contains "$(cat "$SERVED_MAP")" 'href="index.html"' "AC5 the served map page links no index.html"

# ── AC6: no index.html, no file://, no command text ───────────────────────────
# A home an older Talos wrote holds a stale fleet page; a map run leaves none.
printf '%s\n' '<html>a fleet page an older Talos wrote</html>' > "$GHOME/maps/index.html" || exit 1
( cd "$REPO" && bash "$TALOS" map ) > "$SANDBOX/map6.out" 2> "$SANDBOX/map6.err" || exit 1
assert_file_absent "$GHOME/maps/index.html" "AC6 talos.sh map leaves no maps/index.html, old or new"
assert_not_contains "$(cat "$SANDBOX/map6.out")" "index=" "AC6 talos.sh map prints no index= line"
assert_contains "$(cat "$SANDBOX/map6.out")" "map=" "AC6 positive control: it still prints map="
assert_not_contains "$(cat "$MAP_FILE")" "file://" "AC6 the dashboard file carries no file:// link"
assert_not_contains "$(cat "$MAP_FILE")" "talos.sh ui --repo" "AC6 the dashboard file shows no command text"
assert_not_contains "$BODY" "file://" "AC6 the fleet page carries no file:// link"
assert_not_contains "$(cat "$SERVED_MAP")" "file://" "AC6 the served map page carries no file:// link"
stop_ui

# ── AC7: the removed surfaces stay removed ────────────────────────────────────
guard() {  # guard LABEL FILE PATTERN -- the pattern must not appear in FILE
  local hits
  hits="$(grep -n -- "$3" "$2" 2>/dev/null)"
  if [ -z "$hits" ]; then pass "$1"; else fail "$1" "$(printf '%s\n' "$hits" | head -3)"; fi
}
S="$TALOS_ROOT/scripts"
guard "AC7 talos-map.py builds no gear command" "$S/talos-map.py" 'talos.sh ui --repo'
guard "AC7 talos-map.py carries no gear markers" "$S/talos-map.py" 'GEAR_OPEN\|GEAR_CLOSE\|talos:gear'
# The old page builder is gone; AC6 checks behaviour, that a map run leaves no
# such file. Dropping a legacy index.html is the one thing talos-map.py may say
# that name about.
guard "AC7 talos-map.py builds no index page" "$S/talos-map.py" 'index_page'
guard "AC7 talos_ui.py defines no gear markers" "$S/talos_ui.py" 'GEAR_OPEN\|GEAR_CLOSE\|GEAR_RE'
guard "AC7 talos-settings.py rewrites no gear markers" "$S/talos-settings.py" 'GEAR_RE\|GEAR_OPEN\|talos:gear\|gear_links'
guard "AC7 talos_settings_projects.py serves no /projects page" "$S/talos_settings_projects.py" '/projects'
guard "AC7 talos-status.sh links no file:// map" "$S/talos-status.sh" 'file://'

# ── AC8: links off, and the board link independent of ui.json ─────────────────
printf '%s\n' '{"vcs": {"provider": "github", "repo": "acme/widget"}, "board": {"url": "https://example.com/b/1"}}' \
  > "$REPO/talos.pipeline.json" || exit 1
ui_record "$$" 1234 "$FAKE_TOKEN"
TALOS_STATUSLINE_LINKS=0 run_status --line
unset TALOS_STATUSLINE_LINKS
assert_eq "talos idle" "$OUT" "AC8 links off: no link parts at all"
assert_not_contains "$OUT" "$ESC" "AC8 links off: no OSC 8 escape"
assert_not_contains "$OUT" "dashboard" "AC8 links off: no dashboard hint either"
rm -f "$UI_JSON"
run_status --line
assert_eq "talos idle · dashboard: talos.sh ui · $(osc https://example.com/b/1 "$BOARD")" "$OUT" \
  "AC8 the board link is unchanged with no ui.json"
ui_record "$$" 1234 "$FAKE_TOKEN"
run_status --line
assert_eq "talos idle · $(osc "http://127.0.0.1:1234/map/$NAME?t=$FAKE_TOKEN" "$DASH") · $(osc https://example.com/b/1 "$BOARD")" "$OUT" \
  "AC8 a live record: the dashboard link and the board link together"
rm -f "$UI_JSON"

finish

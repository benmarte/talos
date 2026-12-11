#!/usr/bin/env bash
# test-ui-starting-link.sh -- #1338: the status line draw that starts the
# dashboard links the address the next server will answer on, while the server
# starts, instead of printing a plain `dashboard: starting`.
#   AC1 no ui.json, a valid ui.bind.json (0600 regular file, integer port, hex
#       token), a fresh ui.start.lock (the start is stubbed: the draw reports a
#       start in flight and spawns nothing) and a map registry naming this repo's
#       page: the dashboard segment is an OSC 8 link to
#       http://127.0.0.1:<saved port>/map/<file>?t=<saved token>, text
#       `dashboard ↗ starting`.
#   AC2 the same draw when the registry names no page of this repo: the link is
#       the fleet view http://127.0.0.1:<saved port>/?t=<saved token>, text still
#       `dashboard ↗ starting`.
#   AC3 a ui.bind.json that fails the gate -- mode 0644, a symlink, a non-integer
#       port -- is ignored: plain `dashboard: starting`, no link carrying that
#       file's port.
#   AC4 no ui.json and no ui.bind.json: plain `dashboard: starting`, no link.
#   AC5 a live ui.json (this test process's pid) and a valid ui.bind.json: the
#       draw links the live record's port and token, text `dashboard ↗`, and
#       prints no `starting`.
#
# The saved-address link is a pure draw assertion: a fresh start lock stubs the
# start, so no server is spawned and nothing here needs a live one.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

STATUS="$TALOS_ROOT/scripts/talos-status.sh"
GHOME="$SANDBOX/talos-home"
LOG="$SANDBOX/.git/talos/events.jsonl"
ERR="$SANDBOX/err.txt"
mkdir -p "$GHOME" "$SANDBOX/.git/talos" || exit 1

export TALOS_HOME="$GHOME"
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_STATUSLINE_LINKS TALOS_STATUS_DEBUG

printf '%s\n' '{"vcs": {"provider": "github", "repo": "acme/widget"}}' > "$SANDBOX/talos.pipeline.json" || exit 1
printf '{"event":"developer","role":"developer","issue":7,"pr":null,"verdict":"PASS","tokens":2000,"ts":"2026-12-01T00:00:00Z"}\n' > "$LOG" || exit 1

ESC=$'\033'
START_TEXT='dashboard ↗ starting'
LIVE_TEXT='dashboard ↗'
HINT='dashboard: starting'
TOKEN="$(printf 'a%.0s' $(seq 64))"       # 64 hex digits, the length the gate wants
LIVE_TOKEN="$(printf 'b%.0s' $(seq 64))"
PORT=4567
LIVE_PORT=4568

# osc URL TEXT -- the OSC 8 link, ST being ESC followed by a backslash.
osc() { printf '%s]8;;%s%s\\%s%s]8;;%s\\' "$ESC" "$1" "$ESC" "$2" "$ESC" "$ESC"; }
map_url() { printf 'http://127.0.0.1:%s/map/acme-widget.html?t=%s' "$1" "$2"; }
fleet_url() { printf 'http://127.0.0.1:%s/?t=%s' "$1" "$2"; }

run_status() { OUT="$(cd "$SANDBOX" && printf '' | bash "$STATUS" "$@" 2>"$ERR")"; RC=$?; }

# set_map SLUG FILE [create] -- the registry entry (and the page file).
set_map() {
  mkdir -p "$GHOME/maps"
  python3 -I -c 'import json,sys; json.dump({sys.argv[1]: {"file": sys.argv[2], "updated": "x", "line": "x"}}, open(sys.argv[3], "w"))' \
    "$1" "$2" "$GHOME/maps/index.json"
  [ "${3:-create}" = create ] && : > "$GHOME/maps/$2"
  return 0
}
# write_bind PATH PORT TOKEN MODE -- a saved-address file the fixture controls.
write_bind() {
  python3 -I -c 'import json,os,sys
with open(sys.argv[1], "w") as handle:
    json.dump({"port": int(sys.argv[2]), "token": sys.argv[3]}, handle)
os.chmod(sys.argv[1], int(sys.argv[4], 8))' "$1" "$2" "$3" "$4"
}
# ui_record PID PORT TOKEN -- write <TALOS_HOME>/ui.json by hand, mode 0600.
ui_record() {
  python3 -I -c 'import json,os,sys
path = os.path.join(sys.argv[1], "ui.json")
with open(path, "w") as handle:
    json.dump({"pid": int(sys.argv[2]), "port": int(sys.argv[3]), "token": sys.argv[4]}, handle)
os.chmod(path, 0o600)' "$GHOME" "$1" "$2" "$3"
}
# fresh_lock -- a start lock a moment old: the draw reports the start in flight
# and spawns nothing.
fresh_lock() { : > "$GHOME/ui.start.lock"; }
reset() { rm -f "$GHOME/ui.json" "$GHOME/ui.bind.json" "$GHOME/ui.start.lock"; rm -rf "${GHOME:?}/maps"; }

# ── AC1: the starting draw links the saved map page ───────────────────────────
reset
set_map acme/widget acme-widget.html
write_bind "$GHOME/ui.bind.json" "$PORT" "$TOKEN" 600
fresh_lock
run_status --line
assert_eq "0" "$RC" "AC1 the draw exits 0"
assert_contains "$OUT" "$(osc "$(map_url "$PORT" "$TOKEN")" "$START_TEXT")" \
  "AC1 the starting draw links the saved address's map page with text dashboard ↗ starting"
assert_not_contains "$OUT" "$HINT" "AC1 the link replaces the plain starting note"
assert_file_absent "$GHOME/ui.json" "AC1 the stubbed start spawned nothing"

# ── AC2: no page of this repo in the registry: the fleet view ────────────────
reset
set_map other/repo other-repo.html
write_bind "$GHOME/ui.bind.json" "$PORT" "$TOKEN" 600
fresh_lock
run_status --line
assert_contains "$OUT" "$(osc "$(fleet_url "$PORT" "$TOKEN")" "$START_TEXT")" \
  "AC2 with no page for this repo the starting link is the fleet view"
assert_not_contains "$OUT" "/map/" "AC2 and carries no map page"

# ── AC3: an invalid saved address is ignored ────────────────────────────────
reset
set_map acme/widget acme-widget.html
write_bind "$GHOME/ui.bind.json" "$PORT" "$TOKEN" 644
fresh_lock
run_status --line
assert_contains "$OUT" "$HINT" "AC3 a mode-0644 saved address: the plain starting note"
assert_not_contains "$OUT" ":$PORT" "AC3 and no link built from that file"

reset
set_map acme/widget acme-widget.html
write_bind "$SANDBOX/real-bind.json" "$PORT" "$TOKEN" 600
ln -s "$SANDBOX/real-bind.json" "$GHOME/ui.bind.json"
fresh_lock
run_status --line
assert_contains "$OUT" "$HINT" "AC3 a symlinked saved address: the plain starting note"
assert_not_contains "$OUT" ":$PORT" "AC3 and no link built from that file"

reset
set_map acme/widget acme-widget.html
python3 -I -c 'import json,os,sys
with open(sys.argv[1], "w") as handle:
    json.dump({"port": "4567", "token": sys.argv[2]}, handle)
os.chmod(sys.argv[1], 0o600)' "$GHOME/ui.bind.json" "$TOKEN"
fresh_lock
run_status --line
assert_contains "$OUT" "$HINT" "AC3 a non-integer saved port: the plain starting note"
assert_not_contains "$OUT" ":$PORT" "AC3 and no link built from that file"

# ── AC4: no saved address at all ────────────────────────────────────────────
reset
fresh_lock
run_status --line
assert_contains "$OUT" "$HINT" "AC4 no ui.json and no ui.bind.json: the plain starting note"
assert_not_contains "$OUT" "$ESC" "AC4 and no dashboard link"

# ── AC5: a live record is linked as today ───────────────────────────────────
reset
set_map acme/widget acme-widget.html
ui_record "$$" "$LIVE_PORT" "$LIVE_TOKEN"
write_bind "$GHOME/ui.bind.json" "$PORT" "$TOKEN" 600
fresh_lock
run_status --line
assert_contains "$OUT" "$(osc "$(map_url "$LIVE_PORT" "$LIVE_TOKEN")" "$LIVE_TEXT")" \
  "AC5 a live record links its own port and token with text dashboard ↗"
assert_not_contains "$OUT" "starting" "AC5 and prints no starting note"

finish

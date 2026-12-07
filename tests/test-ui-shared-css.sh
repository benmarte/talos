#!/usr/bin/env bash
# The shared design system under one served dashboard (#1237): the map page --
# still written as a self-contained file -- embeds the ONE token block from
# scripts/talos_ui.py (no duplicated palette); the fleet view at `/` and the
# settings pages are served by talos-settings.py and take the same module from
# /style.css instead of inlining it. Nothing loads anything external (system
# fonts, no url(), no @import, no remote src), and the security posture holds:
# the map page stays script-free with its original CSP, the served pages run
# only same-origin JS.
#
# There is no maps/index.html any more: the fleet view is served, so its
# markup is checked by fetching `/` from a running `talos.sh ui` server -- the
# one server this file starts, which also serves the settings page AC4 reads.
#
# Sandboxed: TALOS_HOME and the fixture repo live inside $SANDBOX.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
MAPPY="$TALOS_ROOT/scripts/talos-map.py"
unset PIPELINE_CONFIG TALOS_ROLE TALOS_RUN_STARTED TALOS_RUN_PID TALOS_PROFILE TALOS_HARNESS CLAUDECODE
unset PIPELINE_REPO TALOS_SETTINGS_IDLE_S TALOS_SETTINGS_NO_OPEN

H="$SANDBOX/home"; REPO="$SANDBOX/repo"; SD="$SANDBOX/state"
mkdir -p "$H" "$REPO" "$SD" || exit 1
git -C "$REPO" init -q || exit 1
git -C "$REPO" remote add origin git@github.com:acme/widget.git || exit 1
printf '%s\n' '{"event":"merged","role":"orchestrator","issue":5,"pr":50,"ts":"2026-01-01T00:00:00Z"}' > "$SD/events.jsonl"
printf '%s\n' '{"ts":"2026-01-01T00:00:00Z","run":{},"collect":{}}' > "$SD/state.json"

echo "git@github.com:acme/widget.git" | python3 -I "$MAPPY" --events "$SD/events.jsonl" \
  --state "$SD/state.json" --home "$H" --provider github --repo acme/widget > "$SANDBOX/map.out" 2> "$SANDBOX/map.err"
assert_eq "0" "$?" "the map renders" "$(cat "$SANDBOX/map.err")"
PAGE="$H/maps/acme-widget.html"
IDX="$H/maps/index.html"
assert_file_exists "$PAGE" "the map page exists"
assert_file_absent "$IDX" "the fleet index is no longer written as a file (#1237)"

# The server reads this home: the global config gives the profile chip its
# profile, the registry it holds lists the one project.
printf '%s\n' '{"agents": {"profile": "p1", "model": "sonnet", "profiles": {"p1": {"runner": "claude"}}}}' > "$H/talos.pipeline.json"
export TALOS_HOME="$H"

# ── one server: `talos.sh ui` serves `/` (the fleet) and the settings pages ───
PIDS=""
trap '_is_trap_owner && { [ -z "$PIDS" ] || kill $PIDS 2>/dev/null; }; _sandbox_cleanup' EXIT
exited() { ! kill -0 "$SRV_PID" 2>/dev/null; }
# start_ui NAME [DIR]: run `talos.sh ui --no-open --port 0` in DIR (default the
# fixture) and wait for its first line. Sets SRV_PID, SRV_OUT, URL, BASE, TOKENQ.
start_ui() {
  local dir="${2:-$REPO}"
  SRV_OUT="$SANDBOX/$1.out"
  : > "$SRV_OUT"
  ( cd "$dir" && exec bash "$TALOS" ui --no-open --port 0 ) > "$SRV_OUT" 2> "$SANDBOX/$1.err" &
  SRV_PID=$!
  PIDS="$PIDS $SRV_PID"
  wait_until 15 started_line
  URL="$(sed -n 's/^ui=//p' "$SRV_OUT" | head -1)"
  # Origin only: in ui mode the URL carries the dashboard path before the token.
  _hostpart="${URL#*://}"
  BASE="http://${_hostpart%%/*}"
  TOKENQ="${URL##*\?t=}"
}
started_line() { grep -q '^ui=' "$SRV_OUT" || exited; }
stop_ui() { kill "$SRV_PID" 2>/dev/null; wait "$SRV_PID" 2>/dev/null; }
req() { curl -s --max-time 10 --noproxy '*' -b "talos_settings=$TOKENQ" "$@"; }
page() { req -o "$2" "$BASE$1"; [ -f "$2" ] || : > "$2"; }

start_ui srv "$REPO"
grep -q '^ui=' "$SRV_OUT" || { fail "the ui server starts" "$(cat "$SANDBOX/srv.err")"; exit 1; }
FLEET="$SANDBOX/fleet.html"
page / "$FLEET"
page /project/acme/widget "$SANDBOX/s.html"
page /style.css "$SANDBOX/s.css"
page /ui.js "$SANDBOX/ui.js"

# ── AC1: one token block, shared, embedded once per page ─────────────────────
TOKEN='--bg:#f4f4f7'
MARK='--glow:0 0 0 1px rgba(79,95,240,.35)'   # a token only talos_ui defines
assert_eq "1" "$(grep -c -- "$TOKEN" "$PAGE")" "AC1 the light token block appears exactly once in the map page"
assert_contains "$(cat "$PAGE")" "$MARK" "AC1 the map page embeds the shared token block"
assert_eq "0" "$(grep -c -- "$TOKEN" "$FLEET")" "AC1 the fleet page inlines no token block (the shared /style.css is the single source)"
assert_contains "$(cat "$FLEET")" 'href="/style.css"' "AC1 the fleet page loads the shared stylesheet"

# ── AC2: nothing external is loaded ──────────────────────────────────────────
# Links to provider pages are content; loaded resources are what must stay local.
assert_eq "0" "$(grep -cE 'url\(|@import|@font-face|<script|src="http|stylesheet[^>]*http' "$PAGE")" \
  "AC2 the map page loads no external resource, font or script"
# The fleet view is a served settings page: it runs the shared same-origin JS
# (AC4 pins /ui.js), so the script-free pin stays on the map page file and the
# served page is pinned to nothing external.
assert_eq "0" "$(grep -cE 'url\(|@import|@font-face|src="http|stylesheet[^>]*http' "$FLEET")" \
  "AC2 the fleet page loads no external resource or font"
assert_contains "$(cat "$PAGE")" "default-src 'none'; style-src 'unsafe-inline'" \
  "AC2 the map page keeps its script-free CSP"

# ── AC3: the switcher, the theme links and the fleet view ────────────────────
assert_contains "$(cat "$PAGE")" '<details class="dd"' "AC3 the map header carries the project switcher"
assert_contains "$(cat "$PAGE")" 'href="/"' "AC3 the switcher links the fleet view at /"
assert_contains "$(cat "$PAGE")" 'href="#ui-dark"' "AC3 the map theme switch is the CSS-only fragment link"
assert_contains "$(cat "$FLEET")" '<a href="/map/acme-widget.html">acme/widget</a>' "AC3 the Fleet card keeps the registry link shape"
assert_contains "$(cat "$FLEET")" '<div class="fleet">' "AC3 / is the Fleet view"

# ── AC4: the settings page embeds the same module and serves the shared JS ───
assert_eq "0" "$(grep -c -- "$TOKEN" "$SANDBOX/s.html")" "AC4 the settings page inlines no token block (the shared /style.css is the single source)"
assert_contains "$(cat "$SANDBOX/s.css")" "$MARK" "AC4 /style.css is the shared module's CSS"
assert_eq "1" "$(grep -c -- "$TOKEN" "$SANDBOX/s.css")" "AC4 the token block appears once in /style.css"
assert_contains "$(cat "$SANDBOX/s.html")" 'class="profile-chip"' "AC4 the header carries the profile chip"
assert_contains "$(cat "$SANDBOX/s.html")" 'id="ui-themes"' "AC4 the header carries the theme toggle"
assert_contains "$(cat "$SANDBOX/s.html")" 'id="toast"' "AC4 the page carries the toast element"
assert_contains "$(cat "$SANDBOX/s.html")" 'src="/ui.js"' "AC4 the shared JS is served same-origin"
assert_contains "$(cat "$SANDBOX/ui.js")" "talos-ui-theme" "AC4 /ui.js is the shared theme/toast/chip script"
assert_eq "0" "$(grep -cE 'url\(|@import|@font-face|https?://' "$SANDBOX/s.css")" "AC4 the shared CSS loads nothing external"
assert_contains "$(req -D - -o /dev/null "$BASE/project/acme/widget" 2>/dev/null)" "default-src 'self'" "AC4 the settings CSP header is unchanged"
stop_ui

finish

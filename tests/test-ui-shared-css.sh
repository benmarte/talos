#!/usr/bin/env bash
# The shared design system (console redesign): the map page, the Fleet index
# and the settings page all embed the ONE token block from scripts/talos_ui.py
# (no duplicated palette), load nothing external (system fonts, no url(), no
# @import, no remote src), and keep their security posture: the map page stays
# script-free with its original CSP, and the settings page serves its shared
# JS same-origin.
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
assert_file_exists "$IDX" "the index page exists"

# ── AC1: one token block, shared, embedded once per page ─────────────────────
TOKEN='--bg:#f4f4f7'
MARK='--glow:0 0 0 1px rgba(79,95,240,.35)'   # a token only talos_ui defines
for f in "$PAGE" "$IDX"; do
  assert_eq "1" "$(grep -c -- "$TOKEN" "$f")" "AC1 the light token block appears exactly once in $(basename "$f")"
  assert_contains "$(cat "$f")" "$MARK" "AC1 $(basename "$f") embeds the shared token block"
done

# ── AC2: nothing external is loaded ──────────────────────────────────────────
# Links to provider pages are content; loaded resources are what must stay local.
for f in "$PAGE" "$IDX"; do
  assert_eq "0" "$(grep -cE 'url\(|@import|@font-face|<script|src="http|stylesheet[^>]*http' "$f")" \
    "AC2 $(basename "$f") loads no external resource, font or script"
done
assert_contains "$(cat "$PAGE")" "default-src 'none'; style-src 'unsafe-inline'" \
  "AC2 the map page keeps its script-free CSP"

# ── AC3: the switcher, the theme links and the Fleet index ───────────────────
assert_contains "$(cat "$PAGE")" '<details class="dd"' "AC3 the map header carries the project switcher"
assert_contains "$(cat "$PAGE")" 'href="index.html"' "AC3 the switcher links the Fleet index"
assert_contains "$(cat "$PAGE")" 'href="#ui-dark"' "AC3 the map theme switch is the CSS-only fragment link"
assert_contains "$(cat "$IDX")" '<a href="acme-widget.html">acme/widget</a>' "AC3 the Fleet card keeps the registry link shape"
assert_contains "$(cat "$IDX")" 'Fleet' "AC3 the index is the Fleet view"

# ── AC4: the settings page embeds the same module and serves the shared JS ───
GHOME="$SANDBOX/ghome"; SREPO="$SANDBOX/srepo"
mkdir -p "$GHOME" "$SREPO" || exit 1
git -C "$SREPO" init -q && git -C "$SREPO" remote add origin git@github.com:acme/widget.git || exit 1
printf '%s\n' '{"agents": {"profile": "p1", "model": "sonnet", "profiles": {"p1": {"runner": "claude"}}}}' > "$GHOME/talos.pipeline.json"
export TALOS_HOME="$GHOME"
SRV_OUT="$SANDBOX/srv.out"; : > "$SRV_OUT"
( cd "$SREPO" && exec bash "$TALOS" settings --no-open --port 0 ) > "$SRV_OUT" 2> "$SANDBOX/srv.err" &
SRV_PID=$!
PIDS="${PIDS:-} $SRV_PID"
for _ in 1 2 3 4 5 6 7 8 9 10; do grep -q '^settings=' "$SRV_OUT" && break; sleep 0.5; done
grep -q '^settings=' "$SRV_OUT" || { fail "AC4 the settings server starts" "$(cat "$SANDBOX/srv.err")"; exit 1; }
URL="$(sed -n 's/^settings=//p' "$SRV_OUT")"
BASE="${URL%%/\?t=*}"; TOKENQ="${URL##*\?t=}"
req() { curl -s --max-time 10 --noproxy '*' -b "talos_settings=$TOKENQ" "$@"; }
CK=(-b "talos_settings=$TOKENQ")
req -o "$SANDBOX/s.html" "$BASE/"
req -o "$SANDBOX/s.css" "$BASE/style.css"
req -o "$SANDBOX/ui.js" "$BASE/ui.js"
assert_eq "0" "$(grep -c -- "$TOKEN" "$SANDBOX/s.html")" "AC4 the settings page inlines no token block (the shared /style.css is the single source)"
assert_contains "$(cat "$SANDBOX/s.css")" "$MARK" "AC4 /style.css is the shared module's CSS"
assert_eq "1" "$(grep -c -- "$TOKEN" "$SANDBOX/s.css")" "AC4 the token block appears once in /style.css"
assert_contains "$(cat "$SANDBOX/s.html")" 'class="profile-chip"' "AC4 the header carries the profile chip"
assert_contains "$(cat "$SANDBOX/s.html")" 'id="ui-themes"' "AC4 the header carries the theme toggle"
assert_contains "$(cat "$SANDBOX/s.html")" 'id="toast"' "AC4 the page carries the toast element"
assert_contains "$(cat "$SANDBOX/s.html")" 'src="/ui.js"' "AC4 the shared JS is served same-origin"
assert_contains "$(cat "$SANDBOX/ui.js")" "talos-ui-theme" "AC4 /ui.js is the shared theme/toast/chip script"
assert_eq "0" "$(grep -cE 'url\(|@import|@font-face|https?://' "$SANDBOX/s.css")" "AC4 the shared CSS loads nothing external"
assert_contains "$(curl -s --max-time 10 --noproxy '*' -D - -o /dev/null "${CK[@]}" "$BASE/" 2>/dev/null)" "default-src 'self'" "AC4 the settings CSP header is unchanged"
kill "$SRV_PID" 2>/dev/null; wait "$SRV_PID" 2>/dev/null

finish

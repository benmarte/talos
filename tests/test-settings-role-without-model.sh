#!/usr/bin/env bash
# test-settings-role-without-model.sh -- #1291: a stage override that sets no
# model must not crash the settings pages. The #1288 stage-chip join guarded
# with fmt(v.get("model", "")) not in ("", model), but fmt("") is "(empty)",
# never "", so a role without a model always took the "own" branch and read
# v["model"] -- KeyError: 'model', and every settings page answered with no
# response at all. A role with no model of its own now gets a plain chip.
#
# Fixture (the spec's): the global file sets agents.model "haiku" and defines
# one profile, alpha (runner claude, model sonnet, roles pm.model "opus" and
# docs.effort "low" with no model). The project file selects agents.profile
# "alpha".
#
# Sandboxed: TALOS_HOME and the fixture repo live inside $SANDBOX, so the real
# ~/.talos is never read or written. One short-lived server, two GETs; every
# request goes to 127.0.0.1 only and no provider is called.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
GHOME="$SANDBOX/talos-home"
REPO="$SANDBOX/fixture"
mkdir -p "$GHOME" "$REPO" || exit 1
git -C "$REPO" init -q || exit 1
git -C "$REPO" remote add origin git@github.com:acme/widget.git || exit 1
REPO="$(cd "$REPO" && pwd -P)"

export TALOS_HOME="$GHOME"
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_SETTINGS_IDLE_S TALOS_SETTINGS_NO_OPEN
unset TALOS_CONFIG_STRICT_KEYS PIPELINE_REPO PIPELINE_PROJECT_NUMBER PIPELINE_BOARD_OWNER PIPELINE_STATUS_FIELD
unset PIPELINE_SLACK_CHANNEL PIPELINE_DISCORD_CHANNEL PIPELINE_BUZZ_CHANNEL PIPELINE_BUZZ_RELAY

cat > "$GHOME/talos.pipeline.json" <<'JSON'
{"agents": {"model": "haiku", "profiles": {
  "alpha": {"runner": "claude", "model": "sonnet",
            "roles": {"pm": {"model": "opus"}, "docs": {"effort": "low"}}}}}}
JSON
cat > "$REPO/talos.pipeline.json" <<'JSON'
{"agents": {"profile": "alpha"}}
JSON

# card.py <html-file> <profile> <part> [role]: the whole card body, or one
# stage chip's full <li>, as served markup.
cat > "$SANDBOX/card.py" <<'PY'
import os, re, sys

if not os.path.exists(sys.argv[1]):
    print("NO-PAGE")  # the page was never served: the AC1/AC2 status pins say why
    sys.exit(0)
with open(sys.argv[1], encoding="utf-8") as f:
    html = f.read()
name, part = sys.argv[2], sys.argv[3]
card = re.search(r'<div class="pcard[^"]*" data-profile="%s">(.*?)<div class="pfoot">'
                 % re.escape(name), html, re.S)
if not card:
    print("NO-CARD")
    sys.exit(0)
if part == "card":
    print(card.group(1))
    sys.exit(0)
if part == "chip":
    chip = re.search(r'<li class="rchip[^"]*">%s(?:<i>.*?</i>)?</li>'
                     % re.escape(sys.argv[4]), card.group(1), re.S)
    print(chip.group(0) if chip else "NO-CHIP")
PY
card() { python3 -I "$SANDBOX/card.py" "$@"; }

PIDS=""
trap '_is_trap_owner && { [ -z "$PIDS" ] || kill $PIDS 2>/dev/null; }; _sandbox_cleanup' EXIT

exited() { ! kill -0 "$SRV_PID" 2>/dev/null; }
started() { grep -q '^settings=' "$SRV_OUT" || exited; }
SRV_OUT="$SANDBOX/server.out"
: > "$SRV_OUT"
( cd "$REPO" && exec bash "$TALOS" settings --no-open --port 0 ) > "$SRV_OUT" 2> "$SANDBOX/server.err" &
SRV_PID=$!
PIDS="$SRV_PID"
wait_until 10 started
URL="$(sed -n 's/^settings=//p' "$SRV_OUT")"
HOSTPORT="${URL#*://}"; HOSTPORT="${HOSTPORT%%/*}"
BASE="http://$HOSTPORT"
TOKEN="${URL##*\?t=}"
req() { curl -s --max-time 30 --noproxy '*' -b "talos_settings=$TOKEN" "$@"; }
G="$SANDBOX/global.html"
P="$SANDBOX/project.html"

# ── AC1: the global page renders, with the alpha card ────────────────────────
CODE_G="$(req -o "$G" -w '%{http_code}' "$BASE/global")"
assert_eq "200" "$CODE_G" "AC1 the global settings page answers 200 for a role override without a model"
assert_contains "$(cat "$G")" 'data-profile="alpha"' "AC1 the alpha card is present on the global page"

# ── AC2: the project page renders too ────────────────────────────────────────
CODE_P="$(req -o "$P" -w '%{http_code}' "$BASE/project/acme/widget")"
assert_eq "200" "$CODE_P" "AC2 the project settings page answers 200 for the fixture project"
assert_contains "$(cat "$P")" 'data-profile="alpha"' "AC2 the alpha card is present on the project page"

# ── AC3: the docs chip is plain, and the card never reads (empty) ────────────
# The exact <li> pins both halves at once: no "own" class and no model text.
assert_eq '<li class="rchip">docs</li>' "$(card "$G" alpha chip docs)" \
  "AC3 the docs stage chip has no own class and shows no model"
assert_not_contains "$(card "$G" alpha card)" "(empty)" \
  "AC3 the text (empty) appears nowhere on the alpha card"

# ── AC4: the pm chip keeps its own model ─────────────────────────────────────
PM_CHIP="$(card "$G" alpha chip pm)"
assert_contains "$PM_CHIP" 'class="rchip own"' "AC4 the pm stage chip has the own class"
assert_contains "$PM_CHIP" "<i>opus</i>" "AC4 the pm stage chip shows opus"

finish

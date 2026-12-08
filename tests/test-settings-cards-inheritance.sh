#!/usr/bin/env bash
# test-settings-cards-inheritance.sh -- #1288: every profile card answers with
# the loader run WITH THAT PROFILE chosen, never with the active profile's
# answer. An inactive profile's unset field shows the value that profile would
# run with, marked inherited with a chip naming its source; an unset Endpoint
# reads `none` with the inherited marker, never a bare dash. The suite also
# pins the redesign's structure: the Stages table's src-set/src-inh source
# lines, one summary run row per distinct runner+model, the larger type and the
# stacked phone layout in the stylesheet, and the card hooks.
#
# Fixture (the spec's): the global file sets agents.model "haiku" and defines
# profiles alpha (runner claude, mode native, model sonnet, roles.pm.model
# opus) and beta (runner pi, mode adapter only). The project file selects
# alpha and overrides alpha's mode with "adapter". agents.effort "low" in the
# global file gives one Stages cell a value the viewed scope did not set, so
# the src-inh class has a witness; effort is on no profile card.
#
# Sandboxed: TALOS_HOME and the fixture repo live inside $SANDBOX, so the real
# ~/.talos is never read or written. One short-lived server, one GET of the
# project page; every request goes to 127.0.0.1 only and no provider is called.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
CFG_SH="$TALOS_ROOT/scripts/pipeline-config.sh"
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
{"agents": {"model": "haiku", "effort": "low", "profiles": {
  "alpha": {"runner": "claude", "mode": "native", "model": "sonnet",
            "roles": {"pm": {"model": "opus"}}},
  "beta": {"runner": "pi", "mode": "adapter"}}}}
JSON
cat > "$REPO/talos.pipeline.json" <<'JSON'
{"agents": {"profile": "alpha", "profiles": {"alpha": {"mode": "adapter"}}}}
JSON

# card.py <html-file> <profile> <part> [text]: one profile card's model line,
# one fact's <dd>, or its roles block, as served markup (or tag-stripped).
cat > "$SANDBOX/card.py" <<'PY'
import re, sys

with open(sys.argv[1], encoding="utf-8") as f:
    html = f.read()
name, part = sys.argv[2], sys.argv[3]
card = re.search(r'<div class="pcard[^"]*" data-profile="%s">(.*?)<div class="pfoot">'
                 % re.escape(name), html, re.S)
if not card:
    print("NO-CARD")
    sys.exit(0)
hit = {
    "model": r'<div class="pmodel"><small>Model</small><b>(.*?)</b></div>',
    "Runner": r"<dt>Runner</dt><dd>(.*?)</dd>",
    "Mode": r"<dt>Mode</dt><dd>(.*?)</dd>",
    "Endpoint": r"<dt>Endpoint</dt><dd>(.*?)</dd>",
    "roles": r'<div class="proles">(.*?)</div>',
}.get(part)
found = re.search(hit, card.group(1), re.S) if hit else None
out = found.group(1) if found else "NO-FACT"
if len(sys.argv) > 4 and sys.argv[4] == "text":
    out = re.sub(r"\s+", " ", re.sub(r"<[^>]+>", " ", out)).strip()
print(out)
PY
card() { python3 -I "$SANDBOX/card.py" "$@"; }

# runs.py <html-file>: the summary's run rows, one per line as
# "<model>\t<runner>\t<comma-separated stage chips>".
cat > "$SANDBOX/runs.py" <<'PY'
import re, sys

with open(sys.argv[1], encoding="utf-8") as f:
    html = f.read()
for model, runner, chips in re.findall(
        r'<div class="run[^"]*"><span class="runon"><b>(.*?)</b><em>(.*?)</em></span><ul>(.*?)</ul>',
        html, re.S):
    stages = re.findall(r'<li class="(?:on|off)">([^<]*)</li>', chips)
    print("%s\t%s\t%s" % (re.sub(r"<[^>]+>", "", model), runner, ",".join(stages)))
PY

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
req() { curl -s --max-time 30 --noproxy '*' "$@"; }
P="$SANDBOX/project.html"
G="$SANDBOX/global.html"
req -b "talos_settings=$TOKEN" "$BASE/project/acme/widget" > "$P"
CSS="$(req -b "talos_settings=$TOKEN" "$BASE/style.css")"

# ── AC1: an inactive card answers for ITS profile ────────────────────────────
# The loader itself is the reference: with beta chosen, agents.model is the
# global file's haiku. Display-only, exactly as the page asks it: a runner CLI
# missing from this machine does not make a profile unanswerable.
BETA_SHOW="$( cd "$REPO" && TALOS_PROFILE=beta TALOS_PROFILE_RUNNER_OPTIONAL=1 \
    bash "$CFG_SH" --show agents.model 2>/dev/null | awk -F'\t' '$1=="agents.model"{print $2}' )"
assert_eq "haiku" "$BETA_SHOW" "AC1 fixture: --show with beta chosen answers the global file's haiku"
BETA_MODEL="$(card "$P" beta model)"
assert_contains "$BETA_MODEL" "haiku" "AC1 the inactive beta card shows the model beta would run with"
assert_contains "$BETA_MODEL" "$BETA_SHOW" "AC1 the beta card's model is the loader's own answer for beta"
assert_contains "$BETA_MODEL" "inherited" "AC1 that value is marked inherited"
case "$BETA_MODEL" in
  *"inherited · global"*|*"inherited · default"*)
    pass "AC1 its chip names the global file or the default layer" ;;
  *)
    fail "AC1 its chip names the global file or the default layer" "beta model line: $BETA_MODEL" ;;
esac
assert_not_contains "$BETA_MODEL" "sonnet" "AC1 the beta card never shows the active profile's model"
assert_not_contains "$BETA_MODEL" "profile alpha" "AC1 the beta card never carries a chip naming the active profile"
# The other fields beta does set answer for beta, not for alpha: the card reads
# its own profile, in both directions.
assert_contains "$(card "$P" beta Runner)" "pi" "AC1 the beta card shows beta's own runner"

# The same rule with NO profile selected anywhere (the global page): every card
# is then an inactive one, and each still answers for itself.
req -b "talos_settings=$TOKEN" "$BASE/global" > "$G"
assert_contains "$(card "$G" beta model)" "haiku" "AC1 the global page's beta card shows beta's model too"
assert_contains "$(card "$G" alpha model)" "sonnet" "AC1 the global page's alpha card shows the model alpha sets"
assert_contains "$(card "$G" beta Endpoint)" "none" "AC2 the global page reads Endpoint none as well"

# ── AC2: an unset Endpoint reads none, marked inherited ──────────────────────
BETA_EP="$(card "$P" beta Endpoint)"
assert_contains "$BETA_EP" "none" "AC2 a profile with no URL shows Endpoint none"
assert_contains "$BETA_EP" "inherited" "AC2 ... marked inherited"
assert_not_contains "$BETA_EP" "-" "AC2 ... and not a dash"
for name in alpha beta; do
  for part in model Runner Mode Endpoint; do
    value="$(card "$P" "$name" "$part" text)"
    case "$value" in
      "-"|""|"NO-CARD"|"NO-FACT")
        fail "AC2 no card shows a bare dash ($name $part)" "extracted: [$value]" ;;
      *)
        pass "AC2 no card shows a bare dash ($name $part)" ;;
    esac
  done
done

# ── AC3: the active card keeps its own values, with the file chips ───────────
ALPHA_MODEL="$(card "$P" alpha model)"
assert_contains "$ALPHA_MODEL" "sonnet" "AC3 the alpha card shows the model alpha sets"
assert_contains "$ALPHA_MODEL" "global file" "AC3 ... with the chip naming the file that set it"
ALPHA_MODE="$(card "$P" alpha Mode)"
assert_contains "$ALPHA_MODE" "adapter" "AC3 the alpha card shows the mode the project file overrides"
assert_contains "$ALPHA_MODE" "project file" "AC3 ... with the project-file chip"

# ── AC4: a profile that sets no roles says so ────────────────────────────────
assert_contains "$(card "$P" beta roles)" "Uses the base stage settings" \
  "AC4 beta's card reads Uses the base stage settings"

# ── AC5: the Stages table marks set values and inherited ones differently ────
# The model cells follow the active profile (alpha decides agents.model); the
# effort cells follow the global file, which the project scope did not set.
if grep -q '<small class="src src-set">profile alpha</small>' "$P"; then
  pass "AC5 a profile-sourced Stages value carries the src-set class"
else
  fail "AC5 a profile-sourced Stages value carries the src-set class" \
    "no src-set profile alpha line in the served page"
fi
if grep -q '<small class="src src-inh">global</small>' "$P"; then
  pass "AC5 a value the viewed scope did not set carries the src-inh class"
else
  fail "AC5 a value the viewed scope did not set carries the src-inh class" \
    "no src-inh global line in the served page"
fi
assert_contains "$CSS" '.src.src-inh::before{content:"inherited from "}' \
  "AC5 the stylesheet words src-inh as inherited from"
assert_contains "$CSS" '.src.src-set::before{content:"set in "}' \
  "AC5 the stylesheet words src-set as set in"

# ── AC6: the summary lists one row per distinct runner and model ─────────────
RUNS="$(python3 -I "$SANDBOX/runs.py" "$P")"
assert_eq "2" "$(printf '%s\n' "$RUNS" | grep -c '[^[:space:]]')" \
  "AC6 one run row per distinct runner+model (sonnet and opus)"
assert_eq "claude" "$(printf '%s\n' "$RUNS" | awk -F'\t' '$1=="sonnet"{print $2}')" \
  "AC6 the sonnet row names its runner"
assert_eq "claude" "$(printf '%s\n' "$RUNS" | awk -F'\t' '$1=="opus"{print $2}')" \
  "AC6 the opus row names its runner"
assert_eq "pm" "$(printf '%s\n' "$RUNS" | awk -F'\t' '$1=="opus"{print $3}')" \
  "AC6 the opus row's chips name exactly the stage the profile moved"
SONNET_STAGES="$(printf '%s\n' "$RUNS" | awk -F'\t' '$1=="sonnet"{print $3}')"
assert_contains "$SONNET_STAGES" "developer" "AC6 the sonnet row's chips name the stages that run on it"
case ",$SONNET_STAGES," in
  *,pm,*) fail "AC6 pm is on the opus row, not the sonnet row" "sonnet chips: $SONNET_STAGES" ;;
  *) pass "AC6 pm is on the opus row, not the sonnet row" ;;
esac

# ── AC7: the larger type and the stacked phone layout ────────────────────────
if printf '%s' "$CSS" | grep -q 'main{[^}]*font-size:15px'; then
  pass "AC7 the stylesheet sets main to 15px"
else
  fail "AC7 the stylesheet sets main to 15px" "no font-size:15px on the main rule"
fi
if printf '%s' "$CSS" | grep -q '\.pmodel b{[^}]*20px'; then
  pass "AC7 the card model line is 20px"
else
  fail "AC7 the card model line is 20px" "no 20px on the .pmodel b rule"
fi
if printf '%s' "$CSS" | grep -q '@media (max-width:600px){\.pcards{grid-template-columns:1fr'; then
  pass "AC7 at 600px the profile cards stack to one column"
else
  fail "AC7 at 600px the profile cards stack to one column" "no 600px rule putting .pcards in one column"
fi
if printf '%s' "$CSS" | grep -q 'table\.stages tr{[^}]*display:block'; then
  pass "AC7 at 600px the Stages rows stack to blocks"
else
  fail "AC7 at 600px the Stages rows stack to blocks" "no 600px rule stacking table.stages rows"
fi

# ── AC8: the card hooks the page script needs ────────────────────────────────
PAGE="$(cat "$P")"
assert_contains "$PAGE" 'data-profile="alpha"' "AC8 every card carries its data-profile"
assert_contains "$PAGE" 'data-choose-profile="beta"' "AC8 the project page offers a choose button per profile"

finish

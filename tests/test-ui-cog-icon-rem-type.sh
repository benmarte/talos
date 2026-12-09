#!/usr/bin/env bash
# tests/test-ui-cog-icon-rem-type.sh — #1300: the Settings icon is a cog, and the
# dashboard's type is a 1rem body with every other text size in rem.
#
#   AC1 the fleet view, a project map page and a project settings page each carry
#       the cog on their Settings link, and none of them carries the sun icon's
#       `<circle cx="8" cy="8" r="2.4"/>`
#   AC2 the shared stylesheet sets the body (and the settings main) to 1rem and
#       never sets a font size on html or :root
#   AC3 no font size is written in px: every size is rem or em, none below 0.75rem
#   AC4 table text is 0.9375rem and every label/secondary size is >= 0.8125rem
#
# Pages are rendered in-process (importlib on talos-settings.py) plus one
# talos-map.py run, so the file stays well under its 30 s budget. The CSS is read
# from talos_ui itself: SETTINGS_CSS is what /style.css serves, MAP_CSS is what
# talos-map.py embeds, and both are BASE + COMPONENTS + their own rules.
#
# Sandboxed: TALOS_HOME and the fixture repo both live inside $SANDBOX.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

SCRIPTS="$TALOS_ROOT/scripts"
H="$SANDBOX/home"
SD="$SANDBOX/state"
mkdir -p "$H/maps" "$SD" || exit 1
export TALOS_HOME="$H"

# $SANDBOX is itself a git repo whose origin is acme/widget (make_sandbox), which
# is what find_project() resolves the settings page against.
printf '%s\n' '{"agents":{"profile":"p1","profiles":{"p1":{"runner":"claude"}}}}' > talos.pipeline.json
printf '%s\n' '{"event":"merged","role":"orchestrator","issue":5,"pr":50,"ts":"2026-01-01T00:00:00Z"}' > "$SD/events.jsonl"
printf '%s\n' '{"ts":"2026-01-01T00:00:00Z","run":{},"collect":{}}' > "$SD/state.json"
printf '%s\n' '{"acme/widget":{"root":"'"$SANDBOX"'","file":"acme-widget.html","provider":"github","tiles":{"needs":0,"in_flight":0,"merged_7d":0,"tokens_7d":0,"queued":0},"needs":[],"state_read":"2026-01-01T00:00:00Z","updated":"2026-01-01T00:00:00Z","line":"x","run":{"going":false,"lanes":0}}}' > "$H/maps/index.json"

# --- render the pages under test -------------------------------------------------
MAP="$H/maps/acme-widget.html"
echo "git@github.com:acme/widget.git" \
  | python3 -I -B "$SCRIPTS/talos-map.py" --events "$SD/events.jsonl" --state "$SD/state.json" \
             --home "$H" --provider github --repo acme/widget \
  > "$SANDBOX/map.out" 2> "$SANDBOX/map.err"
assert_eq "0" "$?" "the map page renders" "$(cat "$SANDBOX/map.err")"
assert_file_exists "$MAP" "the map page exists"

python3 -I -B - "$SCRIPTS" "$SANDBOX" > "$SANDBOX/pages.out" 2> "$SANDBOX/pages.err" <<'PY'
import importlib.util, os, sys

scripts, box = sys.argv[1], sys.argv[2]
sys.path.insert(0, scripts)
spec = importlib.util.spec_from_file_location("talos_settings_mod",
                                              os.path.join(scripts, "talos-settings.py"))
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)
os.chdir(box)  # find_project() resolves the fixture repo from the cwd
scope = mod.Scope(mod.load_table(), mod.find_project(None), {})
for path, name in (("/", "fleet.html"), ("/global", "global.html"),
                   ("/project/acme/widget", "settings.html")):
    page = mod.render(scope, path, {})
    if not page:
        sys.exit("render(%s) returned nothing" % path)
    with open(os.path.join(box, name), "w", encoding="utf-8") as handle:
        handle.write(page)
print("pages rendered")
PY
assert_eq "0" "$?" "the fleet, global and project settings pages render" "$(cat "$SANDBOX/pages.err")"

CSS="$(python3 -I -B -c 'import sys; sys.path.insert(0, sys.argv[1]); import talos_ui;
sys.stdout.write(talos_ui.BASE + talos_ui.COMPONENTS + talos_ui.MAP_CSS + talos_ui.SETTINGS_CSS)' "$SCRIPTS")"
[ -n "$CSS" ] || { echo "FAIL  the shared stylesheet reads empty" >&2; exit 1; }

# --- the checkers ----------------------------------------------------------------
cat > "$SANDBOX/check.py" <<'PY'
"""Read the dashboard CSS on stdin, print one line per violation of MODE.

px     a font size written in px (font-size: or the font shorthand)
unit   a font size that is neither rem nor em
min    the smallest rem size anywhere in the sheet (one line, or "none")
root   a rule that sets a font size on html or :root
label  a label/secondary rule sized below 0.8125rem
"""
import re
import sys

mode = sys.argv[1]
css = sys.stdin.read()
RULE = re.compile(r"([^{}]*)\{([^{}]*)\}")
SIZE = re.compile(r"([0-9]+(?:\.[0-9]+)?)(px|rem|em)")
LABELS = ("tag", "badge", "pill", "livepill", "key", "meta", "sub", "desc", "src", "owner",
          "date", "hint", "why", "do", "ask", "layers", "here", "now", "sintro", "choice",
          "foot", "small")


def sizes(decls):
    """Every font size a rule's declarations carry, from font-size: and from the
    font shorthand (the only length in it)."""
    out = []
    for pattern in (r"font-size\s*:\s*([^;}]+)", r"(?<![-\w])font\s*:\s*([^;}]+)"):
        for found in re.finditer(pattern, decls):
            hit = SIZE.search(found.group(1))
            if hit:
                out.append((float(hit.group(1)), hit.group(2)))
    return out


for selector, decls in RULE.findall(css):
    selector = selector.strip().splitlines()[-1] if selector.strip() else ""
    for value, unit in sizes(decls):
        if mode == "px" and unit == "px":
            print("%s -> %spx" % (selector, value))
        elif mode == "unit" and unit not in ("rem", "em"):
            print("%s -> %s%s" % (selector, value, unit))
        elif mode == "root" and (":root" in selector or re.search(r"(^|[\s,])html\b", selector)):
            print("%s -> %s%s" % (selector, value, unit))
        elif mode == "label" and unit == "rem" and value < 0.8125:
            if any(re.search(r"\b" + token + r"\b", selector) for token in LABELS):
                print("%s -> %srem" % (selector, value))
        elif mode == "min" and unit == "rem":
            print("%s" % value)
PY

smallest() {  # $1=css: the smallest rem font size in the sheet
  python3 -I "$SANDBOX/check.py" min <<< "$1" | sort -g | head -1
}

tab_inner() {  # $1=page file: the Settings tab's inner markup (icon + label)
  python3 -I -c 'import re, sys
page = open(sys.argv[1], encoding="utf-8").read()
hit = re.search(r"<a class=\"tab\" data-tab=\"(?:settings|global)\"[^>]*>(.*?)</a>", page)
sys.stdout.write(hit.group(1) if hit else "")' "$1"
}

is_cog() {  # $1=inner markup: a cog is a closed many-segment outline, not a hub plus rays
  python3 -I -c 'import re, sys
inner = sys.argv[1]
paths = re.findall(r"<path[^>]*\sd=\"([^\"]+)\"", inner)
teeth = [d for d in paths if d.rstrip().endswith("Z") and d.count("L") >= 16]
sys.exit(0 if teeth and "stroke=\"currentColor\"" in inner and "aria-hidden=\"true\"" in inner
         else 1)' "$1"
}

# --- AC1: the cog on every Settings link, the sun nowhere -------------------------
for page in "$MAP" "$SANDBOX/fleet.html" "$SANDBOX/settings.html"; do
    name="$(basename "$page")"
    inner="$(tab_inner "$page")"
    if [ -n "$inner" ]; then
        pass "AC1 $name has a Settings tab link"
    else
        fail "AC1 $name has a Settings tab link" "no <a class=\"tab\" data-tab=\"settings|global\"> found"
        continue
    fi
    if is_cog "$inner"; then
        pass "AC1 $name carries the cog on its Settings link"
    else
        fail "AC1 $name carries the cog on its Settings link" "tab markup is: $inner"
    fi
    assert_contains "$inner" 'viewBox="0 0 16 16"' "AC1 $name's cog keeps the 16x16 viewBox"
    if grep -qF '<circle cx="8" cy="8" r="2.4"/>' "$page"; then
        fail "AC1 $name carries no sun icon" "the sun hub <circle cx=\"8\" cy=\"8\" r=\"2.4\"/> is still in the page"
    else
        pass "AC1 $name carries no sun icon"
    fi
done

# --- AC2: a 1rem body, a 1rem settings main, no root font size --------------------
if grep -qE 'body\{[^}]*font(-size)?:1rem' <<< "$CSS"; then
    pass "AC2 the body text is 1rem"
else
    fail "AC2 the body text is 1rem" "no body{...font:1rem...} rule in the shared CSS"
fi
if grep -qE 'main\{[^}]*font-size:1rem' <<< "$CSS"; then
    pass "AC2 the settings main is 1rem"
else
    fail "AC2 the settings main is 1rem" "no main{...font-size:1rem...} rule in the shared CSS"
fi
ROOTS="$(python3 -I "$SANDBOX/check.py" root <<< "$CSS")"
assert_eq "" "$ROOTS" "AC2 no font size is set on html or :root" "$ROOTS"

# --- AC3: rem/em only, nothing under 0.75rem --------------------------------------
PXS="$(python3 -I "$SANDBOX/check.py" px <<< "$CSS")"
assert_eq "" "$PXS" "AC3 no font size is written in px" "$PXS"
assert_eq "0" "$(grep -oE 'font(-size)?:[^;}]*[0-9](\.[0-9])?px' <<< "$CSS" | wc -l | tr -d ' ')" \
          "AC3 no font shorthand carries a px size" ""
UNITS="$(python3 -I "$SANDBOX/check.py" unit <<< "$CSS")"
assert_eq "" "$UNITS" "AC3 every font size is rem or em" "$UNITS"
SMALLEST="$(smallest "$CSS")"
if [ -n "$SMALLEST" ] && python3 -I -c 'import sys; sys.exit(0 if float(sys.argv[1]) >= 0.75 else 1)' "$SMALLEST"; then
    pass "AC3 the smallest rem size is >= 0.75rem ($SMALLEST)"
else
    fail "AC3 the smallest rem size is >= 0.75rem" "smallest rem size found: ${SMALLEST:-none}"
fi

# --- AC4: table text 0.9375rem, labels >= 0.8125rem --------------------------------
if grep -qE '(^|[;} ])table\{[^}]*font-size:0\.9375rem' <<< "$CSS"; then
    pass "AC4 table text is 0.9375rem"
else
    fail "AC4 table text is 0.9375rem" "no table{...font-size:0.9375rem...} rule in the shared CSS"
fi
if grep -qE 'main table\{[^}]*font-size:0\.9375rem' <<< "$CSS"; then
    pass "AC4 the settings table text is 0.9375rem"
else
    fail "AC4 the settings table text is 0.9375rem" "no main table{...font-size:0.9375rem...} rule"
fi
LABELS="$(python3 -I "$SANDBOX/check.py" label <<< "$CSS")"
assert_eq "" "$LABELS" "AC4 no label/secondary size is below 0.8125rem" "$LABELS"

# --- positive controls: each checker must be able to fail --------------------------
SUN='<svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" '
SUN="$SUN"'stroke-width="1.5" aria-hidden="true"><circle cx="8" cy="8" r="2.4"/>'
SUN="$SUN"'<path d="M8 1.5v2M8 12.5v2M1.5 8h2M12.5 8h2"/></svg>'
if is_cog "$SUN"; then
    fail "positive control: the cog check rejects the sun icon" "is_cog accepted the sun markup"
else
    pass "positive control: the cog check rejects the sun icon"
fi
COY='<svg viewBox="0 0 16 16" stroke="currentColor" aria-hidden="true">'
COY="$COY"'<path d="M15 6.9L15 9.1L12.9 9.4L12.5 10.5L13.7 12.2L12.2 13.7L10.5 12.5L9.4 12.9'
COY="$COY"'L9.1 15L6.9 15L6.6 12.9L5.5 12.5L3.8 13.7L2.3 12.2L3.5 10.5L3.1 9.4L1 9.1L1 6.9'
COY="$COY"'L3.1 6.6L3.5 5.5L2.3 3.8L3.8 2.3L5.5 3.5L6.6 3.1L6.9 1L9.1 1L9.4 3.1L10.5 3.5'
COY="$COY"'L12.2 2.3L13.7 3.8L12.5 5.5L12.9 6.6Z"/><circle cx="8" cy="8" r="2.3"/></svg>'
if is_cog "$COY"; then
    pass "positive control: the cog check accepts a cog outline"
else
    fail "positive control: the cog check accepts a cog outline" "is_cog rejected a known-good cog"
fi
PX_MUT="$(sed 's/border-collapse:collapse/border-collapse:collapse;font-size:11px/' <<< "$CSS")"
assert_contains "$(python3 -I "$SANDBOX/check.py" px <<< "$PX_MUT")" "11.0px" \
                "positive control: the px check catches an injected font-size:11px"
# Anchored on the body rule's font declaration in px or rem, so the mutation
# bites both while the stylesheet is px (the red commit's run) and once it is
# rem (the green and frozen replays of this same file).
BODY_MUT="$(sed -E 's%(body[{][^}]*font(-size)?:)[0-9.]+(px|rem)%\1 13.5px%' <<< "$CSS")"
if [[ -z "$BODY_MUT" ]]; then
    fail "positive control: the body check catches a px body" "the body mutation produced no CSS"
elif grep -qE 'body\{[^}]*font(-size)?:1rem' <<< "$BODY_MUT"; then
    fail "positive control: the body check catches a px body" "13.5px body still read as 1rem"
else
    pass "positive control: the body check catches a px body"
fi
ROOT_MUT="$CSS"'html{font-size:16px}'
assert_contains "$(python3 -I "$SANDBOX/check.py" root <<< "$ROOT_MUT")" "html" \
                "positive control: the root check catches html{font-size:16px}"
LABEL_MUT="$CSS"'.tag{font-size:0.5rem}'
assert_contains "$(python3 -I "$SANDBOX/check.py" label <<< "$LABEL_MUT")" "0.5rem" \
                "positive control: the label check catches .tag{font-size:0.5rem}"
MIN_MUT="$CSS"'.x{font-size:0.6rem}'
assert_eq "0.6" "$(smallest "$MIN_MUT")" "positive control: the min check finds a 0.6rem size" ""

finish

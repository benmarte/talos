#!/usr/bin/env bash
# tests/test-ui-touch-targets.sh — #1308: 44px touch targets on the dashboard.
#
#   AC1 the dashboard stylesheet has an @media (pointer: coarse) block that
#       sets min-height of at least 44px on the dashboard's buttons (.btn),
#       the header tabs (.tabs .tab) and the theme buttons (.themes a,
#       .themes button)
#   AC2 in that block, the links in the tables (td a) get a hit area at least
#       44px tall (the spec allows 44px rows instead; the links themselves are
#       the tighter reading, so the test checks the links)
#   AC3 outside that block the sheet sets no min-height anywhere: the
#       pointer:fine layout is unchanged
#
# The CSS is read from talos_ui itself, for BOTH sheets: MAP_CSS is what
# talos-map.py embeds and SETTINGS_CSS is what /style.css serves, so the block
# must reach both (they share COMPONENTS) — the dashboard is the fleet view,
# the map pages and the settings pages together. In-process import only, no
# pages rendered: the file stays far under its 30 s budget.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

SCRIPTS="$TALOS_ROOT/scripts"

css_of() {  # $1 = talos_ui constant name: the sheet as the page gets it
  python3 -I -B -c 'import sys; sys.path.insert(0, sys.argv[1]); import talos_ui;
sys.stdout.write(getattr(talos_ui, sys.argv[2]))' "$SCRIPTS" "$1"
}

cat > "$SANDBOX/check.py" <<'PY'
"""Read one dashboard stylesheet on stdin, print one line per violation.

ac1   the @media (pointer:coarse) block is missing, or a control it must
      enlarge (a button, a tab, a theme button) has no min-height >= 44px
ac2   no table-link/row rule inside the block reaches a 44px hit area
ac3   a min-height outside the coarse block: the pointer:fine layout moved
"""
import re
import sys

mode = sys.argv[1]
css = sys.stdin.read()

# The controls AC1 names, by the selector a reader would look for.
AC1 = [".btn", ".tabs .tab", ".themes a", ".themes button"]
# AC2 accepts either reading of the spec: the links themselves, or the rows.
AC2 = ["td a", "tbody tr", "tr:has(a)"]


def coarse_spans(text):
    """(start, end) of every @media (pointer:coarse) block, outer braces in."""
    for m in re.finditer(r"@media[^{}]*pointer:\s*coarse[^{}]*\{", text):
        depth, i = 1, m.end()
        while i < len(text) and depth:
            if text[i] == "{":
                depth += 1
            elif text[i] == "}":
                depth -= 1
            i += 1
        yield m.start(), i


def inside(text):
    return "".join(text[s:e] for s, e in coarse_spans(text))


def outside(text):
    out, last = [], 0
    for s, e in coarse_spans(text):
        out.append(text[last:s])
        last = e
    out.append(text[last:])
    return "".join(out)


def rules(text):
    for sel, decls in re.findall(r"([^{}]*)\{([^{}]*)\}", text):
        yield sel, decls


def min_height(decls):
    m = re.search(r"min-height\s*:\s*([0-9.]+)(px|rem)", decls)
    if not m:
        return None
    return float(m.group(1)) * (16.0 if m.group(2) == "rem" else 1.0)


def tallest(text, wanted):
    """The largest min-height declared on a rule naming `wanted` exactly."""
    best = None
    for sel, decls in rules(text):
        parts = [p.strip() for p in sel.split(",")]
        if wanted in parts:
            h = min_height(decls)
            if h is not None and (best is None or h > best):
                best = h
    return best


if mode == "ac1":
    block = inside(css)
    if not block:
        print("no @media (pointer: coarse) block in the sheet")
    else:
        for want in AC1:
            h = tallest(block, want)
            if h is None or h < 44:
                print("%s -> %s" % (want, "no min-height" if h is None else "%.1fpx" % h))
elif mode == "ac2":
    block = inside(css)
    got = max((h for h in (tallest(block, w) for w in AC2) if h is not None), default=None)
    if got is None or got < 44:
        print("td a -> %s" % ("no min-height" if got is None else "%.1fpx" % got))
elif mode == "ac2box":
    block = inside(css)
    for want in ("td a", ".sub a", "h3.name a"):
        h = tallest(block, want)
        boxed = any(want in [p.strip() for p in sel.split(",")]
                    and re.search(r"display\s*:\s*(inline-)?(flex|block)", decls)
                    for sel, decls in rules(block))
        if h is None or h < 44 or not boxed:
            print("%s -> %s%s" % (want, "no min-height" if h is None else "%.1fpx" % h,
                                  "" if boxed else ", no box"))
elif mode == "ac1centre":
    # A flex box starts its label at the left; a stretched .btn must centre it.
    # The menu rows (.ddp a) must stay left-aligned.
    def centred(want):
        return any(want in [p.strip() for p in sel.split(",")]
                   and re.search(r"justify-content\s*:\s*center", decls)
                   for sel, decls in rules(inside(css)))
    if not centred(".btn"):
        print(".btn -> label not centred")
    if centred(".ddp a"):
        print(".ddp a -> menu rows centred")
elif mode == "ac3":
    for sel, decls in rules(outside(css)):
        if re.search(r"min-height\s*:", decls):
            print("%s -> min-height outside the coarse block" % sel.strip()[:60])
else:
    sys.exit("unknown mode: %s" % mode)
PY

check() {  # $1=mode $2=css
  python3 -I "$SANDBOX/check.py" "$1" <<< "$2"
}

# --- the two dashboard sheets ---------------------------------------------------
for sheet in MAP_CSS SETTINGS_CSS; do
    CSS="$(css_of "$sheet")"
    if [ -z "$CSS" ]; then
        fail "AC1 $sheet reads as a non-empty stylesheet" "the import returned nothing"
        continue
    fi
    assert_eq "" "$(check ac1 "$CSS")" "AC1 $sheet: coarse block gives 44px to buttons, tabs and theme buttons"
    assert_eq "" "$(check ac1centre "$CSS")" "AC1 $sheet: a stretched button keeps its label centred on touch"
    assert_eq "" "$(check ac2 "$CSS")" "AC2 $sheet: coarse block gives table links a 44px hit area"
    assert_eq "" "$(check ac2box "$CSS")" "AC2 $sheet: table, .sub and card-name links get a 44px box"
    assert_eq "" "$(check ac3 "$CSS")" "AC3 $sheet: no min-height outside the coarse block"
done

# --- positive controls: each checker can fail ------------------------------------
CSS="$(css_of SETTINGS_CSS)"

# A coarse block with a 20px button: AC1 must name .btn.
MUT_SMALL="$(sed 's/min-height:2\.75rem/min-height:20px/' <<< "$CSS")"
assert_contains "$(check ac1 "$MUT_SMALL")" ".btn" \
                "positive control: AC1 rejects a 20px min-height on .btn"
# The table-link rule renamed away: AC2 must flag it.
MUT_TD="${CSS//td a/zz a}"
assert_contains "$(check ac2 "$MUT_TD")" "td a" \
                "positive control: AC2 rejects a sheet with no table-link hit area"
# The display rule dropped: a min-height on an inline link reaches nothing.
MUT_BOX="${CSS//display:inline-flex;align-items:center/color:inherit}"
assert_contains "$(check ac2box "$MUT_BOX")" "td a -> 44.0px, no box" \
                "positive control: AC2 rejects links with a min-height but no box"
# A min-height added outside the block: AC3 must flag it.
MUT_OUT="$CSS"'.zz{min-height:50px}'
assert_contains "$(check ac3 "$MUT_OUT")" ".zz" \
                "positive control: AC3 rejects a min-height outside the coarse block"

finish

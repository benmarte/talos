#!/usr/bin/env bash
# test-buzz-fleet-frame.sh -- Buzz shows the Fleet view from a saved copy next to the maps (#1440).
#   AC1 talos-map.py writes maps/fleet.html: the served cards, the CSP, no script, no form
#   AC2 the plugin frames fleet.html when it stops scripts, else shows the cards page
#   AC3 in the framed Fleet page a map link shows the map; a project link spawns `open`
# The node harness is the one of test-buzz-plugin-links-917.sh (its helpers, up to the first
# case), reused here so the stand-in react, host and frame document are kept in one place.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS_ROOT="${TALOS_ROOT:-$(cd "$(dirname "$0")/.." && pwd)}"
SRC="$TALOS_ROOT/tests/test-buzz-plugin-links-917.sh"

if ! command -v node >/dev/null 2>&1 || [ "$(node -p 'process.versions.node.split(".")[0]' 2>/dev/null || echo 0)" -lt 18 ]; then
  echo "  skip  AC1-AC3: node >= 18 is not on PATH"
  finish
  exit 0
fi

WORK="$(safe_mktemp_dir "${TMPDIR:-/tmp}/talos-buzzfleet.XXXXXX")" || exit 1
trap '_is_trap_owner && { rm -rf "${WORK:?}"; _sandbox_cleanup; }' EXIT
: > "$WORK/events.jsonl"
mkdir -p "$WORK/checkout"
MAPS="$WORK/maphome/maps"
# A registered project whose folder is gone: its card must not carry a dead button.
mkdir -p "$MAPS"
printf '{"o/gone": %s"root": "%s", "file": "g.html"%s}\n' '{' "$WORK/nowhere" '}' > "$MAPS/index.json"
python3 -I -B "$TALOS_ROOT/scripts/talos-map.py" --events "$WORK/events.jsonl" --home "$WORK/maphome" \
  --repo o/r --root "$WORK/checkout" --scripts "$TALOS_ROOT/scripts" >/dev/null 2>&1 || fail "AC1 talos-map.py did not render"

FLEET="$MAPS/fleet.html"
if [ ! -f "$FLEET" ]; then
  fail "AC1 maps/fleet.html is not written"
else
  served="$(python3 -I -B -c '
import re, sys, datetime
sys.path.insert(0, sys.argv[1])
import talos_mission_control as mc
deck = mc.Deck(sys.argv[2], datetime.datetime.now(datetime.timezone.utc), config_sh=sys.argv[1] + "/pipeline-config.sh")
print(" ".join(sorted(re.findall(r"data-project=\"([^\"]+)\"", deck.projects_html()))))
' "$TALOS_ROOT/scripts" "$WORK/maphome")"
  saved="$(grep -o 'data-project="[^"]*"' "$FLEET" | sed 's/data-project="//; s/"$//' | sort | tr '\n' ' ' | sed 's/ $//')"
  if [ "$served" = "o/gone o/r" ] && [ "$saved" = "$served" ] && grep -q "default-src 'none'" "$FLEET" \
     && ! grep -q '<script' "$FLEET" && ! grep -q '<form' "$FLEET" && ! grep -q '<button[^>]*data-forget' "$FLEET"; then
    pass "AC1 fleet.html holds the served cards, the CSP, no script, no form and no dead button"
  else
    fail "AC1 fleet.html does not match" "served=[$served] saved=[$saved]"
  fi
fi
cp "$FLEET" "$WORK/fleet.html" 2>/dev/null || : > "$WORK/fleet.html"

{
  sed -n '/^cat > .*harness.mjs/,/^TALOS_NODE_HARNESS_L917$/p' "$SRC" | sed '1d;$d' | sed '/^\/\/ ── AC9/,$d'
  cat <<'TALOS_NODE_CASES_L1440'
const FLEET = fs.readFileSync(path.join(work, "fleet.html"), "utf8");
const putFleet = (text) => fs.writeFileSync(path.join(HOME, "maps", "fleet.html"), text);
const fleetWorld = async (text) => {
  const w = await projectWorld({ last: undefined });
  if (text !== null) putFleet(text);
  await mountPage(w);
  return w;
};
const cardsOf = (w) => all(page(w), (n) => String(n.props.className || "") === "tmap-cards").length;

test("AC2 the plugin frames fleet.html when it stops scripts, else shows the cards page", async () => {
  let w = await fleetWorld(FLEET);
  check(iframeOf(page(w)) && iframeOf(page(w)).props.srcDoc.includes('data-project="o/r"'), "the saved Fleet page is not framed");
  eq(cardsOf(w), 0, "cards beside the frame");
  for (const [name, text] of [["missing", null], ["no CSP", FLEET.replace(/<meta http-equiv="Content-Security-Policy"[^>]*>/, "")]]) {
    w = await fleetWorld(text);
    check(!iframeOf(page(w)) && cardsOf(w) === 1, name + ": the cards page is not shown");
  }
});

test("AC3 a map link shows the map and spawns nothing; a project link spawns open <slug> <page>", async () => {
  for (const href of ["/map/p.html", "p.html"]) {
    const w = await fleetWorld(FLEET);
    const doc = frameDoc();
    loadFrame(w, doc);
    check(fire(doc, "click", href).defaultPrevented, href + ": the default was not prevented");
    await settle();
    eq(iframeOf(page(w)).props.title, "Talos project map: p", href);
    eq(w.spawns.length, 0, href + " spawned");
  }
  const w = await fleetWorld(FLEET);
  const doc = frameDoc();
  loadFrame(w, doc);
  fire(doc, "click", "/project/p");
  await settle();
  eq(w.spawns.map((s) => s.args), [["open", "p", "/project/p"]]);
});

TALOS_NODE_CASES_L1440
  sed -n '/^for (const \[label, fn\] of tests)/,/^process.exit(0);/p' "$SRC"
} > "$WORK/harness.mjs"

OUT="$(cd "$WORK" && node "$WORK/harness.mjs" "$TALOS_ROOT/buzz-plugin/plugin.js" "$WORK" 2>&1)"; RC=$?
if [ "$RC" -ne 0 ] && ! grep -q '^ok	\|^FAIL	' <<<"$OUT"; then
  fail "AC2-AC3 the node harness did not run (exit $RC)" "$(printf '%s' "$OUT" | head -5)"
fi
while IFS=$'\t' read -r verdict label detail; do
  case "$verdict" in
    ok) pass "$label" ;;
    FAIL) fail "$label" "$detail" ;;
  esac
done <<<"$OUT"

finish

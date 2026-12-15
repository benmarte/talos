#!/usr/bin/env bash
# test-ui-dropdowns-close.sh -- an open dropdown closes on a click outside it, on every page.
#   D1 the served pages' /menus.js closes an open dropdown on a click outside it
#   D2 a click inside the open dropdown leaves it open
#   D3 a fold (Show more, Earlier fleet layout) is not a dropdown: it stays open
#   D4 every dropdown kind closes: dd, picker, menu, mc-menu
#   D5 the Buzz plugin's map frame (a static page that runs no script) closes them the same way
#   D6 the plugin's selector is the page script's selector
# Both scripts run under node with a stand-in document; jsdom is not needed.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS_ROOT="${TALOS_ROOT:-$(cd "$(dirname "$0")/.." && pwd)}"
if ! command -v node >/dev/null 2>&1 || [ "$(node -p 'process.versions.node.split(".")[0]' 2>/dev/null || echo 0)" -lt 18 ]; then
  echo "  skip  D1-D6: node >= 18 is not on PATH"
  finish
  exit 0
fi

python3 -I -B -c '
import sys
sys.path.insert(0, sys.argv[1])
import talos_ui
sys.stdout.write(getattr(talos_ui, "MENU_JS", ""))
' "$TALOS_ROOT/scripts" > "$SANDBOX/menus.js"

cat > "$SANDBOX/harness.mjs" <<'TALOS_NODE_HARNESS_MENUS'
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";
import { pathToFileURL } from "node:url";

const [menusFile, pluginFile, work] = process.argv.slice(2);
const out = (ok, id, label, detail) => console.log((ok ? "PASS" : "FAIL") + "\t" + id + " " + label + (ok ? "" : "\t" + detail));

// A stand-in element: a <details> with a class, holding children; contains() walks them.
function el(cls, open, children = []) {
  const e = { tagName: "DETAILS", className: cls, open, children };
  e.contains = (t) => t === e || children.some((c) => c === t || (c.contains && c.contains(t)));
  return e;
}
function page() {
  const inner = { tagName: "A" };
  const kinds = { dd: el("dd", true, [inner]), picker: el("picker", true), menu: el("menu", true), "mc-menu": el("mc-menu icon", true) };
  const fold = el("mc-fold", true);
  const more = el("", true);
  const nodes = [...Object.values(kinds), fold, more];
  const listeners = {};
  const doc = {
    addEventListener: (type, fn) => { (listeners[type] = listeners[type] || []).push(fn); },
    querySelectorAll: (sel) => nodes.filter((n) => sel.split(",").some((s) => {
      const m = s.trim().match(/^details\.([A-Za-z0-9_-]+)$/);
      return m && n.className.split(/\s+/).includes(m[1]);
    })),
    click: (target) => (listeners.click || []).forEach((fn) => fn({ target, preventDefault() {} })),
  };
  return { doc, kinds, fold, more, inner, outside: { tagName: "MAIN" } };
}

// D1-D4: the served page script
const src = fs.readFileSync(menusFile, "utf8");
{
  const p = page();
  try { vm.runInNewContext(src, { document: p.doc, window: {} }); } catch (e) { /* judged below */ }
  p.doc.click(p.inner);
  out(p.kinds.dd.open === true, "D2", "a click inside the open dropdown leaves it open", "dd closed");
  p.doc.click(p.outside);
  out(p.kinds.dd.open === false, "D1", "a click outside closes the open dropdown", "dd still open");
  out(Object.values(p.kinds).every((k) => !k.open), "D4", "dd, picker, menu and mc-menu all close",
      JSON.stringify(Object.fromEntries(Object.entries(p.kinds).map(([k, v]) => [k, v.open]))));
  out(p.fold.open && p.more.open, "D3", "folds stay open", "fold " + p.fold.open + " more " + p.more.open);
}

// D5-D6: the Buzz plugin, on the frame's document
const rendered = path.join(work, "plugin.rendered.mjs");
fs.writeFileSync(rendered, fs.readFileSync(pluginFile, "utf8").split("__TALOS_HOME__").join(path.join(work, "home")));
const P = await import(pathToFileURL(rendered).href);
{
  const p = page();
  P.attachFrameClicks(p.doc, { url() {}, page() {}, fragment() {} });
  p.doc.click(p.inner);
  const kept = p.kinds.dd.open;
  p.doc.click(p.outside);
  out(kept && Object.values(p.kinds).every((k) => !k.open) && p.fold.open && p.more.open, "D5",
      "the plugin's frame closes dropdowns on an outside click, keeps folds",
      JSON.stringify({ kept, ...Object.fromEntries(Object.entries(p.kinds).map(([k, v]) => [k, v.open])), fold: p.fold.open }));
}
const pageSel = (src.match(/MENUS\s*=\s*"([^"]+)"/) || [])[1];
out(!!pageSel && P.MENUS === pageSel, "D6", "the plugin's selector is the page script's", "page " + pageSel + " plugin " + P.MENUS);
TALOS_NODE_HARNESS_MENUS

while IFS=$'\t' read -r verdict label detail; do
  case "$verdict" in
    PASS) pass "$label" ;;
    FAIL) fail "$label" "$detail" ;;
    *) fail "harness output" "$verdict $label $detail" ;;
  esac
done < <(node "$SANDBOX/harness.mjs" "$SANDBOX/menus.js" "$TALOS_ROOT/buzz-plugin/plugin.js" "$SANDBOX" 2>&1)
finish

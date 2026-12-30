package webui

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// retiredMenuHarness is the retired test's node harness: stand-in <details>
// elements and a document whose click listeners the scripts register.
const retiredMenuHarness = `import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";
import { pathToFileURL } from "node:url";

const [menusFile, pluginFile, work] = process.argv.slice(2);
const out = (ok, id, label, detail) => console.log((ok ? "PASS" : "FAIL") + "\t" + id + " " + label + (ok ? "" : "\t" + detail));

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
`

// retiredLiveHarness is the keep-alive file's node harness: the served page
// script on a clock the test moves, against a server that goes away.
const retiredLiveHarness = `import fs from "node:fs";
import vm from "node:vm";

let now = 0, id = 0, up = true, stamp = "1";
const timers = new Map(), listeners = {}, asked = [];
const add = (fn, ms, every) => { timers.set(++id, { fn, at: now + ms, every }); return id; };
async function advance(ms) {
  const end = now + ms;
  for (;;) {
    for (let i = 0; i < 20; i++) await new Promise(setImmediate);
    const next = [...timers].filter(([, t]) => t.at <= end).sort((a, b) => a[1].at - b[1].at)[0];
    if (!next) break;
    now = next[1].at;
    if (next[1].every) next[1].at += next[1].every; else timers.delete(next[0]);
    next[1].fn();
  }
  now = end;
}
const node = () => ({ setAttribute() {}, remove() {} });
const document = {
  hidden: false, activeElement: null, body: { dataset: { stamp }, append() {} },
  createElement: node, querySelectorAll: () => [],
  addEventListener: (type, run) => (listeners[type] ||= []).push(run),
};
const show = (hidden) => { document.hidden = hidden; for (const run of listeners.visibilitychange) run(); };
vm.runInNewContext(fs.readFileSync(process.argv[2], "utf8"), {
  document, location: { pathname: "/", reload: () => asked.push({ url: "reload", at: now }) },
  window: { addEventListener() {}, getSelection: () => null }, AbortSignal, encodeURIComponent, Date,
  DOMParser: class { parseFromString() { return document; } },
  setTimeout: (fn, ms) => add(fn, ms), setInterval: (fn, ms) => add(fn, ms, ms), clearTimeout: (k) => timers.delete(k),
  fetch: async (url) => {
    asked.push({ url, at: now });
    if (!up) throw new TypeError("fetch failed");
    return { ok: true, json: async () => ({ stamp }), text: async () => "" };
  },
});
const say = (ok, label) => console.log((ok ? "ok\t" : "FAIL\t") + label);

await advance(5000);
show(true);
const from = now, before = asked.length;
await advance(600000);
const hidden = asked.slice(before);
const times = [from, ...hidden.map((a) => a.at), now];
say(times.every((at, i) => i === 0 || at - times[i - 1] <= 60000) && hidden.length <= 11
  && hidden.every((a) => a.url === "/alive"), "AC1 a hidden tab sends only a keep-alive, at least once every 60 s");

show(false);
up = false;
await advance(10000);
const lost = asked.length;
await advance(60000);
const tries = asked.length - lost;
say(tries >= 2 && tries <= 12, "AC3 a lost server is retried at a slow interval (" + tries + " in 60 s)");
up = true;
stamp = "2";
const back = asked.length;
await advance(15000);
const after = asked.slice(back).map((a) => a.url);
say(after.includes("/") && !after.includes("reload"), "AC3 it resumes updating when the server answers, without a reload");
`

// retiredNode runs a harness under node with a private home, or skips as the
// retired files did when node is not on PATH.
func retiredNode(t *testing.T, harness string, args ...string) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH; the retired file skipped the same way")
	}
	work := t.TempDir()
	file := filepath.Join(work, "harness.mjs")
	if err := os.WriteFile(file, []byte(harness), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), node, append([]string{file}, args...)...)
	cmd.Dir = work
	cmd.Env = []string{"HOME=" + work, "TALOS_HOME=" + work, "CLAUDE_CONFIG_DIR=" + work, "XDG_CONFIG_HOME=" + work, "XDG_DATA_HOME=" + work, "XDG_STATE_HOME=" + work, "XDG_CACHE_HOME=" + work, "PATH=" + filepath.Dir(node)}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the harness failed: %v\n%s", err, out)
	}
	return string(out)
}

// The keep-alive file, AC1 and AC3: a hidden tab only keeps the server
// alive, at least once a minute; a lost server is retried slowly, and the
// page resumes updating when it answers again, without a reload.
func TestRetiredN_LivePageKeepsAliveAndRecovers(t *testing.T) {
	live := filepath.Join(t.TempDir(), "live.js")
	if err := os.WriteFile(live, []byte(LiveJS), 0600); err != nil {
		t.Fatal(err)
	}
	out := retiredNode(t, retiredLiveHarness, live)
	passed := 0
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.HasPrefix(line, "ok\t") {
			passed++
		} else {
			t.Error(line)
		}
	}
	if passed != 3 {
		t.Errorf("%d of 3 checks passed:\n%s", passed, out)
	}
}

// The dropdowns file: on every page, and in the Buzz plugin's map frame, an
// open dropdown closes on a click outside it and stays open for a click
// inside; folds are not dropdowns. Like the retired file, it needs node.
func TestRetiredN_DropdownsCloseOnAnOutsideClick(t *testing.T) {
	work := t.TempDir()
	menus := filepath.Join(work, "menus.js")
	plugin, err := filepath.Abs(filepath.Join("..", "..", "buzz-plugin", "plugin.js"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(menus, []byte(MenuJS), 0600); err != nil {
		t.Fatal(err)
	}
	out := retiredNode(t, retiredMenuHarness, menus, plugin, work)
	passed := 0
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.HasPrefix(line, "PASS\t") {
			passed++
		} else {
			t.Error(line)
		}
	}
	if passed != 6 {
		t.Errorf("%d of D1-D6 passed:\n%s", passed, out)
	}
}

var (
	retiredRule = regexp.MustCompile(`([^{}]*)\{([^{}]*)\}`)
	// A leading dot (.875rem) is a size too: minified sheets write it so.
	retiredSize      = regexp.MustCompile(`([0-9]*\.?[0-9]+)(px|rem|em)`)
	retiredFontSize  = regexp.MustCompile(`font-size\s*:\s*([^;}]+)`)
	retiredFontShort = regexp.MustCompile(`(?:^|[^-\w])font\s*:\s*([^;}]+)`)
	retiredRoot      = regexp.MustCompile(`(^|[\s,])html\b`)
)

type retiredFont struct {
	selector string
	value    float64
	unit     string
}

// retiredFonts lists every font size a sheet sets, from font-size: and from
// the font shorthand, where the size is the only length.
func retiredFonts(css string) []retiredFont {
	var out []retiredFont
	for _, rule := range retiredRule.FindAllStringSubmatch(css, -1) {
		selector := strings.TrimSpace(rule[1])
		for _, pattern := range []*regexp.Regexp{retiredFontSize, retiredFontShort} {
			for _, found := range pattern.FindAllStringSubmatch(rule[2], -1) {
				if hit := retiredSize.FindStringSubmatch(found[1]); hit != nil {
					value, _ := strconv.ParseFloat(hit[1], 64)
					out = append(out, retiredFont{selector, value, hit[2]})
				}
			}
		}
	}
	return out
}

// #1359 AC17 and AC19-AC21, on the sheet /style.css serves: motion turns off
// for a reduced-motion user, nothing remote is loaded, no font size is under
// 0.75rem, and every interactive control is at least 44 px high.
func TestRetiredN_ServedSheetGuards(t *testing.T) {
	css := SettingsCSS + MissionCSS + ServedCSS
	for _, want := range []string{"@media (prefers-reduced-motion:reduce)", "animation:none!important", "min-height:44px;min-width:44px"} {
		if !strings.Contains(css, want) {
			t.Errorf("the served sheet lacks %q", want)
		}
	}
	for _, refused := range []string{"@import", "url(http"} {
		if strings.Contains(css, refused) {
			t.Errorf("the served sheet holds %q", refused)
		}
	}
	small := regexp.MustCompile(`font(?:-size)?\s*:\s*(?:[^;{}]*?\s)?([0-9.]+)(rem|px)`)
	for _, m := range small.FindAllStringSubmatch(css, -1) {
		size, _ := strconv.ParseFloat(m[1], 64)
		if m[2] == "px" {
			size /= 16
		}
		if size < 0.75-1e-9 {
			t.Errorf("AC20 %q is under 0.75rem", m[0])
		}
	}
}

// #1359 AC21: no interactive control on the served sheet is declared smaller
// than 44 px.
func TestRetiredN_NoServedControlUnder44px(t *testing.T) {
	css := SettingsCSS + MissionCSS + ServedCSS
	control := regexp.MustCompile(`(^|[,\s>+~])(a|button|summary|input|select)([,\s.:\[]|$)`)
	for _, rule := range retiredRule.FindAllStringSubmatch(css, -1) {
		if !control.MatchString(rule[1]) {
			continue
		}
		for _, m := range retiredMinHeight.FindAllStringSubmatch(rule[2], -1) {
			if retiredHeightPX(m) < 44 {
				t.Errorf("AC21 %s declares %s", strings.TrimSpace(rule[1]), m[0])
			}
		}
	}
	// A narrow-screen override alone leaves larger touchscreens uncovered.
	// Both lane variants need the target before any media query applies.
	_, base := retiredSplitMedia(css, regexp.MustCompile(`@media[^{}]*\{`))
	for _, selector := range []string{".mc-lane.held h3 a", ".mc-lane.loose h3 a"} {
		if retiredTallest(base, selector) < 44 {
			t.Errorf("AC21 %s has no 44px target", selector)
		}
	}
}

var retiredCoarse = regexp.MustCompile(`@media[^{}]*pointer:\s*coarse[^{}]*\{`)

// retiredSplitMedia returns matching media blocks, outer braces included,
// and the rest of the sheet.
func retiredSplitMedia(css string, media *regexp.Regexp) (inside, outside string) {
	last := 0
	for _, m := range media.FindAllStringIndex(css, -1) {
		if m[0] < last {
			continue
		}
		depth, i := 1, m[1]
		for ; i < len(css) && depth > 0; i++ {
			switch css[i] {
			case '{':
				depth++
			case '}':
				depth--
			}
		}
		outside += css[last:m[0]]
		inside += css[m[0]:i]
		last = i
	}
	return inside, outside + css[last:]
}

var retiredMinHeight = regexp.MustCompile(`min-height\s*:\s*([0-9.]+)(px|rem)`)

// retiredRulesNaming yields the declarations of each rule that names want as
// one of its selectors.
func retiredRulesNaming(css, want string) []string {
	var out []string
	for _, rule := range retiredRule.FindAllStringSubmatch(css, -1) {
		for _, part := range strings.Split(rule[1], ",") {
			if strings.TrimSpace(part) == want {
				out = append(out, rule[2])
				break
			}
		}
	}
	return out
}

func retiredHeightPX(match []string) float64 {
	h, _ := strconv.ParseFloat(match[1], 64)
	if match[2] == "rem" {
		h *= 16
	}
	return h
}

// retiredTallest is the largest min-height, in px, on a rule naming want, or
// -1 when there is none.
func retiredTallest(css, want string) float64 {
	best := -1.0
	for _, decls := range retiredRulesNaming(css, want) {
		if m := retiredMinHeight.FindStringSubmatch(decls); m != nil {
			best = max(best, retiredHeightPX(m))
		}
	}
	return best
}

// retiredTouchFaults lists what #1308 refuses in one dashboard sheet.
func retiredTouchFaults(css string) []string {
	var faults []string
	inside, outside := retiredSplitMedia(css, retiredCoarse)
	if inside == "" {
		return []string{"no @media (pointer: coarse) block"}
	}
	for _, want := range []string{".btn", ".tabs .tab", ".themes a", ".themes button"} {
		if h := retiredTallest(inside, want); h < 44 {
			faults = append(faults, "AC1 "+want+" is under 44px on touch")
		}
	}
	centred := func(want string) bool {
		for _, decls := range retiredRulesNaming(inside, want) {
			if regexp.MustCompile(`justify-content\s*:\s*center`).MatchString(decls) {
				return true
			}
		}
		return false
	}
	if !centred(".btn") {
		faults = append(faults, "AC1 a stretched .btn does not centre its label")
	}
	if centred(".ddp a") {
		faults = append(faults, "AC1 the menu rows (.ddp a) are centred")
	}
	if max(retiredTallest(inside, "td a"), retiredTallest(inside, "tbody tr"), retiredTallest(inside, "tr:has(a)")) < 44 {
		faults = append(faults, "AC2 table links get no 44px hit area")
	}
	box := regexp.MustCompile(`display\s*:\s*(inline-)?(flex|block)`)
	for _, want := range []string{"td a", ".sub a", "h3.name a"} {
		boxed := false
		for _, decls := range retiredRulesNaming(inside, want) {
			boxed = boxed || box.MatchString(decls)
		}
		if retiredTallest(inside, want) < 44 || !boxed {
			faults = append(faults, "AC2 "+want+" gets no 44px box")
		}
	}
	for _, rule := range retiredRule.FindAllStringSubmatch(outside, -1) {
		if strings.Contains(rule[2], "min-height") {
			faults = append(faults, "AC3 "+strings.TrimSpace(rule[1])+" sets a min-height outside the coarse block")
		}
	}
	return faults
}

// #1308 AC1/AC2: on touch, the map and settings sheets give buttons, tabs,
// theme buttons and table links a 44px target.
func TestRetiredN_TouchTargets(t *testing.T) {
	for name, css := range map[string]string{"MapCSS": MapCSS, "SettingsCSS": SettingsCSS} {
		for _, fault := range retiredTouchFaults(css) {
			if !strings.HasPrefix(fault, "AC3 ") {
				t.Errorf("%s: %s", name, fault)
			}
		}
	}
	coarse, _ := retiredSplitMedia(SettingsCSS, retiredCoarse)
	if retiredTallest(coarse, "#pick-search") < 44 {
		t.Error("the settings project search is under 44px on touch")
	}
	// Each check can fail.
	for fault, sheet := range map[string]string{
		"AC1 .btn":      strings.ReplaceAll(SettingsCSS, "min-height:2.75rem", "min-height:20px"),
		"AC2 table":     strings.ReplaceAll(SettingsCSS, "td a", "zz a"),
		"AC2 td a gets": strings.ReplaceAll(SettingsCSS, "display:inline-flex;align-items:center", "color:inherit"),
		"AC3 .zz":       SettingsCSS + ".zz{min-height:50px}",
		"no @media":     strings.ReplaceAll(SettingsCSS, "pointer:coarse", "pointer:fine"),
	} {
		if !strings.Contains(strings.Join(retiredTouchFaults(sheet), "\n"), fault) {
			t.Errorf("the check missed %q", fault)
		}
	}
}

// #1308 AC3: outside the coarse block the sheets set no min-height, so the
// pointer:fine layout is unchanged.
func TestRetiredN_FinePointerLayoutHasNoMinHeight(t *testing.T) {
	for name, css := range map[string]string{"MapCSS": MapCSS, "SettingsCSS": SettingsCSS} {
		for _, fault := range retiredTouchFaults(css) {
			if strings.HasPrefix(fault, "AC3 ") {
				t.Errorf("%s: %s", name, fault)
			}
		}
	}
}

// The shared-css file (#1237) AC1/AC2: the map page's sheet and the served
// settings sheet each carry the one token block once, and neither loads
// anything from elsewhere.
func TestRetiredN_SheetsShareOneTokenBlockAndLoadNothing(t *testing.T) {
	for name, css := range map[string]string{"MapCSS": MapCSS, "SettingsCSS": SettingsCSS} {
		if n := strings.Count(css, ":root{--bg:"); n != 1 {
			t.Errorf("%s holds the token block %d times", name, n)
		}
		for _, refused := range []string{"@import", "url(", "@font-face"} {
			if strings.Contains(css, refused) {
				t.Errorf("%s holds %q", name, refused)
			}
		}
	}
	if a, b := MapCSS[strings.Index(MapCSS, ":root{--bg:"):], SettingsCSS[strings.Index(SettingsCSS, ":root{--bg:"):]; a[:strings.Index(a, "}")] != b[:strings.Index(b, "}")] {
		t.Error("the map and settings sheets carry different token blocks")
	}
}

// #1237 AC5: a project switcher item wraps a long slug instead of cutting it
// off, on the map page and the settings pages alike.
func TestRetiredN_SwitcherNamesWrap(t *testing.T) {
	for name, css := range map[string]string{"MapCSS": MapCSS, "SettingsCSS": SettingsCSS} {
		rules := retiredRulesNaming(css, ".ddp .nm")
		if len(rules) == 0 {
			t.Errorf("%s has no .ddp .nm rule", name)
		}
		for _, decls := range rules {
			if !strings.Contains(decls, "overflow-wrap:anywhere") || strings.Contains(decls, "text-overflow") || strings.Contains(decls, "white-space:nowrap") {
				t.Errorf("%s: .ddp .nm{%s} does not wrap", name, decls)
			}
		}
	}
}

// #1300 AC1: the Settings icon is a cog (a closed many-toothed outline), not
// the sun of a hub and rays.
func TestRetiredN_SettingsIconIsACog(t *testing.T) {
	paths := regexp.MustCompile(`<path[^>]*\sd="([^"]+)"`).FindAllStringSubmatch(Gear, -1)
	teeth := 0
	for _, d := range paths {
		if strings.HasSuffix(strings.TrimSpace(d[1]), "Z") && strings.Count(d[1], "L") >= 16 {
			teeth++
		}
	}
	if teeth == 0 || !strings.Contains(Gear, `stroke="currentColor"`) || !strings.Contains(Gear, `aria-hidden="true"`) {
		t.Errorf("the Settings icon is not a cog: %s", Gear)
	}
	if !strings.Contains(Gear, `viewBox="0 0 16 16"`) {
		t.Error("the cog lost its 16x16 viewBox")
	}
	if strings.Contains(Gear, `<circle cx="8" cy="8" r="2.4"/>`) {
		t.Error("the Settings icon still carries the sun's hub")
	}
}

// #1300 AC2-AC4: the shared sheets set a 1rem body and settings main, never
// size html or :root, write every font size in rem or em, keep tables at
// 0.9375rem and put no text below the 0.8125rem label floor.
func TestRetiredN_TypeIsRemWithALabelFloor(t *testing.T) {
	css := MapCSS + SettingsCSS
	if !regexp.MustCompile(`body\{[^}]*font(-size)?:1rem`).MatchString(css) {
		t.Error("AC2 the body text is not 1rem")
	}
	if !regexp.MustCompile(`main\{[^}]*font-size:1rem`).MatchString(css) {
		t.Error("AC2 the settings main is not 1rem")
	}
	if !regexp.MustCompile(`(^|[;} ])table\{[^}]*font-size:0\.9375rem`).MatchString(css) {
		t.Error("AC4 table text is not 0.9375rem")
	}
	if !regexp.MustCompile(`main table\{[^}]*font-size:0\.9375rem`).MatchString(css) {
		t.Error("AC4 the settings table text is not 0.9375rem")
	}
	fonts := retiredFonts(css)
	if len(fonts) == 0 {
		t.Fatal("no font size found: the checker reads nothing")
	}
	for _, f := range fonts {
		if strings.Contains(f.selector, ":root") || retiredRoot.MatchString(f.selector) {
			t.Errorf("AC2 %s sets a root font size %v%s", f.selector, f.value, f.unit)
		}
		if f.unit != "rem" && f.unit != "em" {
			t.Errorf("AC3 %s sets %v%s, not rem or em", f.selector, f.value, f.unit)
		}
		if f.unit == "rem" && f.value < 0.8125 {
			t.Errorf("AC3/AC4 %s sets %vrem, below the 0.8125rem floor", f.selector, f.value)
		}
	}
	// The checker can fail: each injected fault is seen.
	for _, fault := range []string{`.zz{font-size:11px}`, `html{font-size:1rem}`, `.zz{font:600 .5rem x}`} {
		bad := retiredFonts(fault)
		if len(bad) != 1 || bad[0].unit == "rem" && bad[0].value >= 0.8125 && bad[0].selector != "html" {
			t.Errorf("the checker missed %s: %+v", fault, bad)
		}
	}
}

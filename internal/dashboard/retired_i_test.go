package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/webui"
)

// These tests carry over the user-visible behaviour of retired shell tests
// (tests/retired-audit.tsv names each one), with the same inputs and expected
// outcomes.

// retiredIHarness runs a node harness, whose source writes ˋ for a JavaScript
// backtick, with files laid out in its work folder and their paths as its
// arguments. Each harness test prints "ok\t<label>" or "FAIL\t<label>\t<detail>";
// a FAIL fails this test, and so does a harness that ran no test. The retired
// tests skipped the same way when node 18 or later was not on PATH: the served
// scripts are browser JavaScript, and Go cannot run them.
func retiredIHarness(t *testing.T, harness string, files []string, data map[string]string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node >= 18 is not on PATH")
	}
	out, err := exec.CommandContext(t.Context(), node, "-p", `process.versions.node.split(".")[0]`).Output()
	if major, _ := strconv.Atoi(strings.TrimSpace(string(out))); err != nil || major < 18 {
		t.Skip("node >= 18 is not on PATH")
	}
	work := t.TempDir()
	args := []string{filepath.Join(work, "harness.mjs")}
	data["harness.mjs"] = strings.ReplaceAll(harness, "ˋ", "`")
	for name, text := range data {
		if err := os.WriteFile(filepath.Join(work, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range files {
		args = append(args, filepath.Join(work, name))
	}
	cmd := exec.CommandContext(t.Context(), node, args...)
	cmd.Dir = work
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + work}
	out, err = cmd.CombinedOutput()
	ran := 0
	for _, line := range strings.Split(string(out), "\n") {
		verdict, rest, _ := strings.Cut(line, "\t")
		switch verdict {
		case "ok":
			ran++
		case "FAIL":
			ran++
			t.Errorf("%s", strings.ReplaceAll(rest, "\t", ": "))
		}
	}
	if err != nil || ran == 0 {
		t.Fatalf("the node harness did not run: %v\n%s", err, out)
	}
}

// retiredIDocument is test-dashboard-live-update.sh's stand-in document, its
// clock and its page loader: the served scripts run in a vm context over it.
const retiredIDocument = `import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";

const [liveFile, appFile] = process.argv.slice(2);
const LIVE = fs.readFileSync(liveFile, "utf8");
const APP = fs.readFileSync(appFile, "utf8");

const VOID = new Set(["meta", "link", "br", "input", "hr", "img"]);
const decode = (s) => s.replace(/&(amp|lt|gt|quot|#x27|#39);/g,
  (_, n) => ({ amp: "&", lt: "<", gt: ">", quot: '"', "#x27": "'", "#39": "'" })[n]);
const encode = (s) => s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");

class Node {
  constructor() { this.parentNode = null; this.childNodes = []; this.ownerDocument = null; }
  get parentElement() { return this.parentNode instanceof Element ? this.parentNode : null; }
  get isConnected() {
    for (let n = this; n; n = n.parentNode) if (n === this.ownerDocument.documentElement) return true;
    return false;
  }
  contains(other) { for (let n = other; n; n = n.parentNode) if (n === this) return true; return false; }
  remove() {
    const parent = this.parentNode;
    if (!parent) return;
    // A browser may move the page when content goes: the worst case.
    if (this.isConnected && this.ownerDocument.view) this.ownerDocument.view.scrollY = 0;
    parent.childNodes.splice(parent.childNodes.indexOf(this), 1);
    this.parentNode = null;
  }
  adopt(nodes, at) {
    for (let node of nodes) {
      if (typeof node === "string") node = new Text(node, this.ownerDocument);
      const before = at === null ? null : this.childNodes[at];
      node.remove();
      const index = before ? this.childNodes.indexOf(before) : this.childNodes.length;
      this.childNodes.splice(index, 0, node);
      node.parentNode = this;
      if (at !== null) at = index + 1;
    }
  }
  append(...nodes) { this.adopt(nodes, null); }
  appendChild(node) { this.adopt([node], null); return node; }
  before(...nodes) { this.parentNode.adopt(nodes, this.parentNode.childNodes.indexOf(this)); }
  after(...nodes) { this.parentNode.adopt(nodes, this.parentNode.childNodes.indexOf(this) + 1); }
  replaceWith(...nodes) { this.before(...nodes); this.remove(); }
  replaceChildren(...nodes) { for (const child of [...this.childNodes]) child.remove(); this.append(...nodes); }
}

class Text extends Node {
  constructor(data, doc) { super(); this.data = data; this.ownerDocument = doc; }
  get textContent() { return this.data; }
  get outerHTML() { return encode(this.data); }
  cloneNode() { return new Text(this.data, this.ownerDocument); }
}

class Element extends Node {
  constructor(tag, doc) {
    super();
    this.tag = tag; this.ownerDocument = doc; this.attrs = new Map(); this.listeners = {};
    this.scrollTop = 0; this.scrollLeft = 0;
  }
  get tagName() { return this.tag.toUpperCase(); }
  get children() { return this.childNodes.filter((n) => n instanceof Element); }
  get firstElementChild() { return this.children[0] || null; }
  getAttribute(n) { return this.attrs.has(n) ? this.attrs.get(n) : null; }
  setAttribute(n, v) { this.attrs.set(n, String(v)); }
  removeAttribute(n) { this.attrs.delete(n); }
  hasAttribute(n) { return this.attrs.has(n); }
  getAttributeNames() { return [...this.attrs.keys()]; }
  get id() { return this.getAttribute("id") || ""; }
  set id(v) { this.setAttribute("id", v); }
  get className() { return this.getAttribute("class") || ""; }
  set className(v) { this.setAttribute("class", v); }
  get classList() {
    const list = () => this.className.split(/\s+/).filter(Boolean);
    const put = (items) => { this.className = items.join(" "); };
    return {
      contains: (c) => list().includes(c),
      add: (c) => put([...new Set([...list(), c])]),
      remove: (c) => put(list().filter((one) => one !== c)),
      toggle: (c, on) => put(on === false || (on === undefined && list().includes(c))
        ? list().filter((one) => one !== c) : [...new Set([...list(), c])]),
    };
  }
  get dataset() {
    const attr = (key) => "data-" + String(key).replace(/[A-Z]/g, (c) => "-" + c.toLowerCase());
    return new Proxy({}, {
      get: (_, key) => this.getAttribute(attr(key)) ?? undefined,
      set: (_, key, value) => { this.setAttribute(attr(key), value); return true; },
      has: (_, key) => this.hasAttribute(attr(key)),
      deleteProperty: (_, key) => { this.removeAttribute(attr(key)); return true; },
    });
  }
  get hidden() { return this.hasAttribute("hidden"); }
  set hidden(v) { v ? this.setAttribute("hidden", "") : this.removeAttribute("hidden"); }
  get disabled() { return this.hasAttribute("disabled"); }
  set disabled(v) { v ? this.setAttribute("disabled", "") : this.removeAttribute("disabled"); }
  get open() { return this.hasAttribute("open"); }
  get type() { return this.getAttribute("type") || (this.tag === "input" ? "text" : ""); }
  set type(v) { this.setAttribute("type", v); }
  get defaultValue() { return this.tag === "textarea" ? this.textContent : this.getAttribute("value") || ""; }
  get value() { return this.typed ?? this.defaultValue; }
  set value(v) { this.typed = String(v); }
  get defaultChecked() { return this.hasAttribute("checked"); }
  get checked() { return this.ticked ?? this.defaultChecked; }
  set checked(v) { this.ticked = v; }
  get options() { return this.querySelectorAll("option"); }
  get defaultSelected() { return this.hasAttribute("selected"); }
  get selected() { return this.picked ?? this.defaultSelected; }
  get selectedIndex() {
    const at = this.options.findIndex((o) => o.selected);
    return at >= 0 ? at : this.options.length ? 0 : -1;
  }
  get textContent() { return this.childNodes.map((n) => n.textContent).join(""); }
  set textContent(v) {
    for (const child of this.childNodes) child.parentNode = null;
    this.childNodes = [];
    if (v !== "") this.append(new Text(String(v), this.ownerDocument));
  }
  get outerHTML() {
    const attrs = [...this.attrs].map(([n, v]) => ˋ ${n}="${encode(v)}"ˋ).join("");
    return VOID.has(this.tag) ? ˋ<${this.tag}${attrs}>ˋ
      : ˋ<${this.tag}${attrs}>${this.childNodes.map((n) => n.outerHTML).join("")}</${this.tag}>ˋ;
  }
  cloneNode(deep) {
    const copy = new Element(this.tag, this.ownerDocument);
    copy.attrs = new Map(this.attrs);
    if (deep) copy.append(...this.childNodes.map((n) => n.cloneNode(true)));
    return copy;
  }
  matches(selector) { return selector.split(",").some((one) => matchChain(this, parts(one))); }
  closest(selector) { for (let n = this; n; n = n.parentElement) if (n.matches(selector)) return n; return null; }
  querySelectorAll(selector) {
    const found = [];
    const walk = (node) => {
      for (const child of node.children) {
        if (child.matches(selector)) found.push(child);
        walk(child);
      }
    };
    walk(this);
    return found;
  }
  querySelector(selector) { return this.querySelectorAll(selector)[0] || null; }
  addEventListener(type, run) { (this.listeners[type] ||= []).push(run); }
  focus() { this.ownerDocument.activeElement = this; }
  scrollIntoView() {}
}

const parts = (selector) => selector.trim().match(/(?:\[[^\]]*\]|[^\s\[])+/g);
function matchCompound(el, compound) {
  const bits = compound.match(/^[a-zA-Z*][\w-]*|#[\w-]+|\.[\w-]+|\[[^\]]*\]|:[\w-]+/g) || [];
  return bits.every((bit) => {
    if (bit[0] === "#") return el.id === bit.slice(1);
    if (bit[0] === ".") return el.classList.contains(bit.slice(1));
    if (bit[0] === ":") return bit === ":target" ? el.ownerDocument.target === el : false;
    if (bit[0] === "[") {
      const [, n, v] = bit.match(/^\[([\w-]+)(?:=["']?([^"'\]]*)["']?)?\]$/);
      return v === undefined ? el.hasAttribute(n) : el.getAttribute(n) === v;
    }
    return bit === "*" || el.tag === bit;
  });
}
function matchChain(el, chain) {
  if (!matchCompound(el, chain[chain.length - 1])) return false;
  let left = chain.length - 2;
  for (let n = el.parentElement; n && left >= 0; n = n.parentElement) if (matchCompound(n, chain[left])) left -= 1;
  return left < 0;
}

function parse(html) {
  const doc = {
    listeners: {}, hidden: false, target: null, view: null,
    addEventListener(type, run) { (this.listeners[type] ||= []).push(run); },
    createElement: (tag) => new Element(tag, doc),
    importNode(node) { const copy = node.cloneNode(true); adopt(copy, doc); return copy; },
    querySelectorAll(selector) {
      return (doc.documentElement.matches(selector) ? [doc.documentElement] : [])
        .concat(doc.documentElement.querySelectorAll(selector));
    },
    querySelector(selector) { return doc.querySelectorAll(selector)[0] || null; },
    getElementById(id) { return doc.querySelector("#" + id); },
  };
  const top = new Element("#top", doc);
  const open = [top];
  const token = /<!--[\s\S]*?-->|<![^>]*>|<\/([\w-]+)\s*>|<([a-zA-Z][\w-]*)((?:\s+[^\s"'<>\/=]+(?:\s*=\s*(?:"[^"]*"|'[^']*'|[^\s"'>]+))?)*)\s*(\/?)>|[^<]+|</g;
  let found;
  while ((found = token.exec(html))) {
    const [all, closed, opened, attrs, self] = found;
    const here = open[open.length - 1];
    if (opened) {
      const el = new Element(opened.toLowerCase(), doc);
      for (const a of attrs.matchAll(/([^\s"'<>\/=]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+)))?/g)) {
        el.setAttribute(a[1], decode(a[2] ?? a[3] ?? a[4] ?? ""));
      }
      here.append(el);
      if (el.tag === "script" || el.tag === "style") {
        const end = html.indexOf("</" + el.tag + ">", token.lastIndex);
        el.append(new Text(html.slice(token.lastIndex, end), doc));
        token.lastIndex = end + el.tag.length + 3;
      } else if (!self && !VOID.has(el.tag)) open.push(el);
    } else if (closed) {
      const at = open.map((n) => n.tag).lastIndexOf(closed.toLowerCase());
      if (at > 0) open.length = at;
    } else if (!all.startsWith("<!")) {
      here.append(new Text(decode(all), doc));
    }
  }
  doc.documentElement = top.querySelector("html");
  doc.documentElement.parentNode = null;
  doc.body = doc.documentElement.querySelector("body");
  doc.activeElement = doc.body;
  return doc;
}
function adopt(node, doc) { node.ownerDocument = doc; for (const child of node.childNodes) adopt(child, doc); }

function fire(doc, type, target) {
  const event = { type, target: target || doc.body, defaultPrevented: false, preventDefault() { this.defaultPrevented = true; } };
  for (let n = event.target; n; n = n.parentNode) for (const run of n.listeners[type] || []) run(event);
  for (const run of doc.listeners[type] || []) run(event);
  for (const run of (doc.view && doc.view.listeners[type]) || []) run(event);
}

const flush = async () => { for (let i = 0; i < 20; i++) await new Promise((done) => setImmediate(done)); };
function fakeClock() {
  let now = Date.parse("2026-12-14T09:30:00Z"), id = 0;
  const timers = new Map();
  class FakeDate extends Date {
    constructor(...a) { super(...(a.length ? a : [now])); }
    static now() { return now; }
  }
  return {
    Date: FakeDate,
    setTimeout: (fn, ms = 0) => { timers.set(++id, { fn, at: now + ms }); return id; },
    setInterval: (fn, ms) => { timers.set(++id, { fn, at: now + ms, every: ms }); return id; },
    clearTimeout: (k) => { timers.delete(k); },
    async advance(ms) {
      const end = now + ms;
      await flush();
      for (;;) {
        let next = null;
        for (const [k, t] of timers) if (t.at <= end && (!next || t.at < next[1].at)) next = [k, t];
        if (!next) break;
        now = next[1].at;
        if (next[1].every) next[1].at += next[1].every; else timers.delete(next[0]);
        next[1].fn();
        await flush();
      }
      now = end;
    },
  };
}

function load(html, { fetch, clock, pathname = "/", scripts = [LIVE] }) {
  const document = parse(html);
  const loads = [];
  const window = {
    scrollX: 0, scrollY: 0, listeners: {}, selected: null,
    scrollTo(x, y) { this.scrollX = x; this.scrollY = y; },
    addEventListener(type, run) { (this.listeners[type] ||= []).push(run); },
    getSelection() {
      const node = this.selected;
      return { isCollapsed: !node, rangeCount: node ? 1 : 0,
        getRangeAt: () => ({ intersectsNode: (other) => other.contains(node) || node.contains(other) }) };
    },
  };
  document.view = window;
  const store = new Map();
  const context = vm.createContext({
    window, document, fetch, console,
    location: { pathname, hash: "", reload: () => loads.push("reload"), assign: (u) => loads.push(u) },
    sessionStorage: { getItem: (k) => store.get(k) ?? null, setItem: (k, v) => store.set(k, v), removeItem: (k) => store.delete(k) },
    DOMParser: class { parseFromString(text) { return parse(text); } },
    Date: clock ? clock.Date : Date,
    setTimeout: clock ? clock.setTimeout : setTimeout,
    setInterval: clock ? clock.setInterval : (fn, ms) => setInterval(fn, ms).unref(),
    clearTimeout: clock ? clock.clearTimeout : clearTimeout,
    AbortSignal, encodeURIComponent,
  });
  for (const script of scripts) vm.runInContext(script, context);
  return { document, window, loads };
}

const tests = [];
const test = (label, run) => tests.push([label, run]);
const check = (ok, detail) => { if (!ok) throw new Error(detail); };
`

// retiredIDocumentRun runs the queued harness tests, one line each.
const retiredIDocumentRun = `
for (const [label, run] of tests) {
  let timer;
  try {
    await Promise.race([run(), new Promise((_, no) => { timer = setTimeout(() => no(new Error("timed out")), 90000); })]);
    console.log("ok\t" + label);
  } catch (error) {
    console.log("FAIL\t" + label + "\t" + String(error && error.message || error).replace(/\s+/g, " ").slice(0, 600));
  }
  clearTimeout(timer);
}
process.exit(0);
`

// test-dashboard-live-update.sh AC2-AC6 and #1725 (#1415): the served
// /live.js updates an open page part by part: a part in use (an open menu or
// popup, typed text, focus, a selection, a press) is left alone and catches up
// afterwards; scroll, the chosen chart range, the theme and opened details
// survive and the refreshed buttons still work; an unchanged part is not
// touched while running times count up; a hidden tab fetches nothing and
// updates as soon as it is shown; an unreachable or failing server is said,
// the content is kept, and it recovers; a pending stop request keeps its card.
// (AC1's server side, a lane or event changing the stamp an open page polls,
// is internal/dashboard/lanes_test.go and stamp_test.go; AC7/AC8 are
// internal/dashboard/stamp_test.go:TestLiveStampCustomLogsAndScope and
// internal/dashboard/readonly_test.go.)
func TestRetiredILiveUpdateScript(t *testing.T) {
	retiredIHarness(t, retiredIDocument+retiredILiveCases+retiredIDocumentRun, []string{"live.js", "app.js"},
		map[string]string{"live.js": webui.LiveJS, "app.js": webui.AppJS})
}

const retiredILiveCases = `
function world(made, options = {}) {
  const w = { stamp: "1", parts: made, up: true, status: 200, asked: [], clock: fakeClock() };
  w.html = () => ˋ<!doctype html><html lang="en"><head><title>t</title></head><body data-stamp="${w.stamp}" data-files="{}" data-gates="" data-project="">ˋ
    + Object.entries(w.parts).map(([n, inner]) => ˋ<section data-part="${n}" id="part-${n}">${inner}</section>ˋ).join("")
    + "</body></html>";
  w.fetch = async (url) => {
    w.asked.push(url);
    if (!w.up) throw new TypeError("fetch failed");
    const body = url.startsWith("/changed") ? { stamp: w.stamp }
      : url === "/choose-folder" ? w.choice : null;
    return { ok: w.status === 200, status: w.status, json: async () => body, text: async () => w.html() };
  };
  Object.assign(w, load(w.html(), { fetch: w.fetch, clock: w.clock, ...options }));
  w.part = (n) => w.document.getElementById("part-" + n);
  w.shows = (n, text) => Boolean(w.part(n)) && w.part(n).textContent.includes(text);
  w.change = (parts) => { w.parts = parts; w.stamp = String(Number(w.stamp) + 1); };
  return w;
}

test("AC2 a part in use is left alone, and catches up once it is not", async () => {
  const at = (v) => ({
    menu: ˋ<details><summary>Run</summary><p>${v}</p></details>ˋ,
    popup: ˋ<button aria-expanded="false">Browse</button><p>${v}</p>ˋ,
    field: ˋ<input name="path"><p>${v}</p>ˋ,
    choice: ˋ<select><option>a</option><option>b</option></select><p>${v}</p>ˋ,
    focus: ˋ<button>Go</button><p>${v}</p>ˋ,
    text: ˋ<p>${v}</p>ˋ,
    press: ˋ<a href="/x">open</a><p>${v}</p>ˋ,
    other: ˋ<p>${v}</p>ˋ,
  });
  const w = world(at("old"));
  const q = (s) => w.document.querySelector(s);
  const held = ["menu", "popup", "field", "focus", "text", "press"];
  const before = Object.fromEntries(held.map((n) => [n, w.part(n)]));
  q("#part-menu details").setAttribute("open", "");
  q("#part-popup button").setAttribute("aria-expanded", "true");
  q("#part-field input").value = "/half/a/pa";
  q("#part-focus button").focus();
  const button = w.document.activeElement;
  w.window.selected = q("#part-text p").childNodes[0];
  fire(w.document, "pointerdown", q("#part-press a"));
  w.change(at("new"));
  await w.clock.advance(4500);
  check(w.shows("other", "new") && w.shows("choice", "new"), "a part nobody uses did not update");
  for (const n of held) check(w.part(n) === before[n] && w.shows(n, "old"), "the part in use was replaced: " + n);
  check(q("#part-field input").value === "/half/a/pa", "typed text was lost");
  check(w.document.activeElement === button && button.isConnected, "the focus was lost");
  check(w.window.selected.isConnected, "the selection was lost");
  q("#part-menu details").removeAttribute("open");
  q("#part-popup button").setAttribute("aria-expanded", "false");
  q("#part-field input").value = "";
  w.document.activeElement = w.document.body;
  w.window.selected = null;
  fire(w.document, "pointerup", q("#part-press a"));
  await w.clock.advance(2500);
  for (const n of held) check(w.shows(n, "new"), "the part did not catch up: " + n);
});

test("AC3 scroll, chart choice, theme and opened details survive an update, and buttons still work", async () => {
  const at = (v) => ({
    chart: ˋ<nav><a href="#range-7d">7D</a></nav><div class="mc-range standing" id="range-14d"><p>${v}</p></div>ˋ
      + ˋ<div class="mc-range" id="range-7d"><p>${v}</p></div>ˋ,
    list: ˋ<ul class="drop"><li>${v}</li></ul>ˋ,
    add: ˋ<form id="add"><input name="path"><button type="button" id="browse-btn">Choose folder</button>ˋ
      + ˋ<p class="error"></p></form><p>${v}</p>ˋ,
    switcher: ˋ<input id="pick-search" value=""><p id="pick-title"></p><ul id="pick-list"></ul>ˋ,
    notes: ˋ<details><summary>more</summary><p>same</p></details>ˋ,
  });
  const w = world(at("old"), { scripts: [LIVE, APP] });
  const q = (s) => w.document.querySelector(s);
  w.document.documentElement.setAttribute("data-theme", "dark");
  w.document.target = q("#range-7d");
  const chosen = w.document.target;
  q(".drop").scrollTop = 40;
  w.window.scrollY = 300;
  q("#part-notes details").setAttribute("open", "");
  const oldButton = q("#browse-btn");
  w.change(at("new"));
  await w.clock.advance(2500);
  check(q("#browse-btn") !== oldButton && w.shows("chart", "new") && w.shows("list", "new"), "the parts did not update");
  check(w.document.target === chosen && chosen.isConnected && chosen.textContent === "new", "the chosen chart range was lost");
  check(w.window.scrollY === 300, "the page scrolled to " + w.window.scrollY);
  check(q(".drop").scrollTop === 40, "a list scrolled back");
  check(w.document.documentElement.getAttribute("data-theme") === "dark", "the theme changed");
  check(q("#part-notes details").open, "an opened details closed");
  w.choice = { ok: true, path: "/second/François repo" };
  fire(w.document, "click", q("#browse-btn"));
  await w.clock.advance(100);
  check(q("#add input").value === w.choice.path, "selected checkout did not reach the refreshed form");
  w.choice = { ok: true, path: null };
  fire(w.document, "click", q("#browse-btn"));
  await w.clock.advance(100);
  check(q("#add input").value === "/second/François repo", "cancel cleared the selection");
  w.choice = { ok: false, errors: [{ message: "Enter a path" }] };
  fire(w.document, "click", q("#browse-btn"));
  await w.clock.advance(100);
  check(q("#add .error").textContent === "Enter a path" && !q("#browse-btn").disabled, "picker error blocked retry");
  check(!w.asked.includes("/add"), "choosing a folder registered a project without confirmation");
});

test("AC4 an unchanged part is not touched and running times count up", async () => {
  const w = world({});
  const start = Math.floor(w.clock.Date.now() / 1000);
  const at = (shown, v) => ({
    same: ˋ<p>unchanged</p>ˋ,
    run: ˋ<p>In stage <talos-since data-since="${start}" data-form="long">${shown}</talos-since></p>ˋ,
    moved: ˋ<p>${v}</p>ˋ,
  });
  w.parts = at("0s", "old");
  Object.assign(w, load(w.html(), { fetch: w.fetch, clock: w.clock }));
  const same = w.part("same"), run = w.part("run");
  w.change(at("2s", "new"));
  await w.clock.advance(2500);
  check(w.shows("moved", "new"), "the changed part did not update");
  check(w.part("same") === same && w.part("run") === run, "a part whose content is the same was replaced");
  await w.clock.advance(63000);
  check(w.shows("run", "In stage 1m") && w.part("run") === run, "the running time shows " + w.part("run").textContent);
});

test("AC5 a hidden tab fetches no data and updates at once when shown", async () => {
  const w = world({ one: "<p>old</p>" });
  await w.clock.advance(2500);
  w.document.hidden = true;
  fire(w.document, "visibilitychange");
  const asked = w.asked.length;
  w.change({ one: "<p>new</p>" });
  await w.clock.advance(20000);
  check(w.asked.length === asked, "a hidden tab asked " + (w.asked.length - asked) + " times");
  w.document.hidden = false;
  fire(w.document, "visibilitychange");
  await flush();
  check(w.shows("one", "new"), "it did not update as soon as it was shown");
});

test("AC6 an unreachable server is said, the content is kept, and it recovers by itself", async () => {
  const w = world({ one: "<p>old</p>" });
  const said = () => w.document.getElementById("live-lost");
  const clockText = (d) => String(d.getHours()).padStart(2, "0") + ":" + String(d.getMinutes()).padStart(2, "0");
  w.up = false;
  const since = clockText(new w.clock.Date(w.clock.Date.now() + 2000));
  await w.clock.advance(6500);
  check(said() && /not updating since/i.test(said().textContent) && said().textContent.includes(since),
    "the page does not say since when: " + (said() && said().textContent));
  check(w.shows("one", "old"), "the content was dropped");
  w.up = true;
  w.change({ one: "<p>new</p>" });
  await w.clock.advance(10500);
  check(!said() && w.shows("one", "new"), "it did not recover");
  // A server that answers with an error is said like one that does not answer.
  // (The driver's test used 403; a 401 or 403 now means the sign-in is over,
  // and the page clears and reloads to ask again, live.js "refused".)
  w.status = 503;
  await w.clock.advance(2500);
  check(said() && w.shows("one", "new"), "a failing server is not said");
  w.status = 403;
  await w.clock.advance(10500);
  check(w.loads.includes("reload"), "a refusal did not reload the page");
});

test("#1725 a stop request keeps its card until answered and never loses the controls it still needs", async () => {
  const at = (v) => ({ lanes: ˋ<div data-run="a" data-seen="9:qa" data-label="x"><span role="status">${v}</span>ˋ
    + ˋ<button data-stop="graceful">Stop lane</button><button data-stop="now">Stop now</button></div>ˋ });
  const w = world(at("Running"));
  let answer;
  const fetch = (url) => url === "/stop-lane" ? new Promise((yes, no) => { answer = { yes, no }; }) : w.fetch(url);
  Object.assign(w, load(w.html(), { fetch, clock: w.clock }));
  w.window.confirm = () => true;
  const button = (mode) => w.document.querySelector(ˋ[data-stop="${mode}"]ˋ);
  const press = async (mode) => { fire(w.document, "click", button(mode)); await flush(); };
  const is = (text, graceful, now, when) => check(w.document.querySelector('[role="status"]').textContent === text
    && button("graceful").disabled === !graceful && button("now").disabled === !now, when + ": " + w.part("lanes").outerHTML);
  const card = w.part("lanes");
  await press("graceful");
  w.change(at("Running, next stage"));
  await w.clock.advance(4500);
  check(w.part("lanes") === card, "an update replaced the card of a pending request");
  is("Requesting stop…", false, false, "pending");
  answer.yes({ ok: false, status: 503 });
  await flush();
  is("Stop failed", true, true, "refused");
  await w.clock.advance(500);
  is("Running, next stage", true, true, "caught up");
  await press("graceful");
  answer.yes({ ok: true, status: 202 });
  await flush();
  is("Stop requested", false, true, "graceful");
  await press("now");
  answer.no(new TypeError("fetch failed"));
  await flush();
  is("Stop not confirmed — refresh to check", false, true, "no answer");
  await press("now");
  answer.yes({ ok: true, status: 202 });
  await flush();
  is("Stop requested", false, false, "immediate");
});
`

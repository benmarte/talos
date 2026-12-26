"""talos_ui_live.py -- live updating of the served Fleet page and dashboards (#1415).

The served page asks every 2 seconds whether anything changed (`/changed`) and
replaces only the named parts that did, never one the user is using. stamp()
is that answer: it reads local files only and starts no process. LIVE_JS is the
page's script, served as /live.js; the saved map file and the settings pages
do not load it. Stdlib only.
"""

import hashlib
import os

import talos_judge
import talos_mission_control
import talos_ui_answers


def _stat(path):
    try:
        return talos_ui_answers.stat_of(path)
    except OSError as error:
        return type(error).__name__


def _listing(folder):
    try:
        return sorted(os.listdir(folder))
    except OSError:
        return []


def _records(root, events, now):
    """What a checkout's page is drawn from besides its config: the events log,
    the state snapshot, the lanes, the observer results and the scorers. A lane
    or a run also ends with no write, when its process does."""
    state = talos_mission_control.git_state_dir(root)
    if events is None:
        events = talos_mission_control.events_log(state, {})
    snapshot = os.path.join(state, "state.json")
    run = talos_judge.read_snapshot(snapshot).get("run") or {}
    lanes = []
    folder = os.path.join(state, "lanes")
    for name in _listing(folder):
        path = os.path.join(folder, name)
        record = talos_judge.read_json(path, None) if name.endswith(".json") else None
        if isinstance(record, dict):
            written = talos_judge.parse_ts(record.get("ts"))
            lanes.append((name, _stat(path), talos_judge.pid_alive(record.get("pid")),
                          bool(written) and now - written <= talos_judge.RUN_STALE_AFTER))
    observed = [(path, _stat(os.path.join(path, name)), name)
                for path, _, names in sorted(os.walk(os.path.join(state, "observers"))) for name in sorted(names)]
    scorers = os.path.join(root, "scorers")
    return (_stat(events), _stat(snapshot), talos_judge.run_going(run, None, now), lanes, observed,
            [(name, _stat(os.path.join(scorers, name, "scorer.json"))) for name in _listing(scorers)])


def stamp(home, entries, projects, events, scripts, session=()):
    """A value that stays the same while nothing a page is drawn from changes.
    entries: the registry used to select projects (slug, root, env); events:
    {root: events log}; session: what the server itself holds that a page shows."""
    now = talos_mission_control.now_utc()
    # The hour: a stage turns stalled and a day ends with no record written.
    found = [now.strftime("%Y-%m-%d %H"), session, _stat(talos_mission_control.titles_dir()),
             _stat(os.path.join(home, "maps", "index.json"))]
    found += [(name, _stat(os.path.join(home, name))) for name in _listing(home) if name.endswith(".pipeline.json")]
    # Project environments vary only in repo settings. Include the server's
    # shared inputs once, not a copy of every registry root in every project.
    found.append(talos_ui_answers.shared_stamp(os.environ, scripts, entries))
    for slug, root, env in projects:
        if not os.path.isdir(root):
            found.append((slug, None))
            continue
        try:
            found.append((slug, talos_ui_answers.project_stamp(root, env), _records(root, events.get(root), now)))
        except (OSError, ValueError) as error:
            found.append((slug, type(error).__name__))
    return hashlib.sha256(repr(found).encode("utf-8", "replace")).hexdigest()


# What a part is in use for, and how one is swapped, is all here: the pages stay
# rendered in Python. Text reaches the page only as the server rendered it or
# through textContent.
LIVE_JS = r"""
"use strict";
(function () {
  const EVERY = 2000;
  const RETRY = 10000;  // while the server does not answer
  const ALIVE = 60000;  // a hidden tab keeps the server up
  const PARTS = "[data-part],[data-piece]";
  const OPENED = 'details[open],[aria-expanded="true"]';
  const page = location.pathname;
  const all = (root, selector) => Array.from(root.querySelectorAll(selector));
  const withSelf = (el, selector) => (el.matches(selector) ? [el] : []).concat(all(el, selector));
  // A part that holds other parts is updated through them.
  const parts = (root) => new Map(all(root, PARTS).filter((el) => !el.querySelector(PARTS))
    .map((el) => [el.dataset.part || el.dataset.piece, el]));

  // What a part says, without the running times: those count on by themselves.
  function print(el) {
    const copy = el.cloneNode(true);
    for (const time of withSelf(copy, "[data-since]")) time.textContent = "";
    return copy.outerHTML;
  }

  // What the server last said, part by part: taken before any script touches the page.
  const shown = new Map(Array.from(parts(document), ([name, el]) => [name, print(el)]));
  const waiting = new Map();  // name -> [the newest page's element, its print]
  const needs = (root) => all(root, '[data-part="needs"] li[data-issue] .mc-needs-top b').map((b) => b.textContent);
  let heard = new Set(needs(document));
  let stamp = document.body.dataset.stamp;
  let pressed = null, timer, soon, asking = false, lost = null;

  const news = document.createElement("p");  // says a new Needs you row, once
  news.id = "live-news";
  news.className = "mc-sr";
  news.setAttribute("aria-live", "polite");
  document.body.append(news);

  function changed(field) {
    if (field.tagName === "SELECT") {
      const served = Array.from(field.options).findIndex((one) => one.defaultSelected);
      return field.options.length > 0 && field.selectedIndex !== Math.max(served, 0);
    }
    if (field.type === "checkbox" || field.type === "radio") return field.checked !== field.defaultChecked;
    return field.value !== field.defaultValue;
  }

  function selected(el) {
    const selection = window.getSelection();
    if (!selection || selection.isCollapsed) return false;
    for (let i = 0; i < selection.rangeCount; i++) if (selection.getRangeAt(i).intersectsNode(el)) return true;
    return false;
  }

  // What the user is doing comes first.
  function inUse(el) {
    const focus = document.activeElement;
    return (!!focus && focus !== document.body && el.contains(focus))
      || withSelf(el, OPENED).length > 0
      || withSelf(el, "[data-busy]").length > 0
      || (!!pressed && el.contains(pressed))
      || all(el, "input, textarea, select").some(changed)
      || selected(el);
  }

  // The chosen chart (:target) stays chosen only while its element stays in the
  // page, so it and the elements around it are filled anew, not replaced.
  function renew(el, fresh, keep) {
    for (const name of el.getAttributeNames()) if (!fresh.hasAttribute(name)) el.removeAttribute(name);
    for (const name of fresh.getAttributeNames()) el.setAttribute(name, fresh.getAttribute(name));
    const child = Array.from(el.children).find((one) => one.contains(keep));
    const twins = Array.from(fresh.children);
    const twin = child && (child.id ? twins.find((one) => one.id === child.id)
      : twins[Array.from(el.children).indexOf(child)]);
    if (!twin || twin.tagName !== child.tagName) {
      el.replaceChildren(...Array.from(fresh.childNodes));
      return;
    }
    for (const node of Array.from(el.childNodes)) if (node !== child) node.remove();
    const nodes = Array.from(fresh.childNodes);
    const at = nodes.indexOf(twin);
    child.before(...nodes.slice(0, at));
    child.after(...nodes.slice(at + 1));
    renew(child, twin, keep);
  }

  function swap(el, fresh) {
    const x = window.scrollX, y = window.scrollY;
    const scrolled = withSelf(el, "*").map((node, i) => [i, node.scrollLeft, node.scrollTop])
      .filter(([, left, top]) => left || top);
    const chosen = withSelf(el, ":target")[0];
    if (chosen) renew(el, fresh, chosen);
    else el.replaceWith(fresh);
    const nodes = withSelf(chosen ? el : fresh, "*");
    for (const [i, left, top] of scrolled) {
      if (nodes[i]) {
        nodes[i].scrollLeft = left;
        nodes[i].scrollTop = top;
      }
    }
    if (window.scrollX !== x || window.scrollY !== y) window.scrollTo(x, y);
  }

  const two = (n) => String(n).padStart(2, "0");
  const whole = (n) => Math.floor(n);
  // The pages' own ways of writing how long ago, as Python writes them.
  const FORMS = {
    short: (s) => s < 60 ? s + "s" : s < 3600 ? whole(s / 60) + "m" : s < 86400 ? whole(s / 3600) + "h" : whole(s / 86400) + "d",
    long: (s) => s < 60 ? s + "s" : s < 3600 ? whole(s / 60) + "m" : whole(s / 3600) + "h " + two(whole(s % 3600 / 60)) + "m",
    words: (s) => s < 60 ? "<1 min" : s < 3600 ? whole(s / 60) + " min" : whole(s / 3600) + " h " + whole(s % 3600 / 60) + " min",
    ago: (s) => s < 60 ? "just now" : s < 3600 ? whole(s / 60) + " min ago"
      : s < 86400 ? whole(s / 3600) + " h ago" : whole(s / 86400) + " d ago",
  };

  function count() {
    if (lost) return;  // the page keeps what it showed
    const now = Date.now() / 1000;
    for (const time of all(document, "[data-since]")) {
      const text = FORMS[time.dataset.form](Math.max(0, whole(now - time.dataset.since)));
      if (time.textContent !== text && !selected(time)) time.textContent = text;
    }
  }

  function take(next) {
    const rows = needs(next);
    const fresh = rows.filter((one) => !heard.has(one));
    heard = new Set(rows);
    if (fresh.length) news.textContent = "Needs you: " + fresh.join(", ");
    for (const [name, el] of parts(next)) {
      const text = print(el);
      if (shown.get(name) === text) waiting.delete(name);
      else waiting.set(name, [el, text]);
    }
  }

  function settle() {
    const held = parts(document);
    for (const [name, [fresh, text]] of waiting) {
      const el = held.get(name);
      if (!el || inUse(el)) continue;
      swap(el, document.importNode(fresh, true));
      shown.set(name, text);
      waiting.delete(name);
      count();
    }
  }

  function gone() {
    if (lost) return;
    const since = new Date();
    lost = document.createElement("p");
    lost.id = "live-lost";
    lost.className = "live-lost";
    lost.textContent = "Not updating since " + two(since.getHours()) + ":" + two(since.getMinutes())
      + ": the Talos server does not answer. This page keeps what it had and catches up when the server is back.";
    document.body.append(lost);
  }

  function back() {
    if (lost) lost.remove();
    lost = null;
  }

  async function get(url) {
    const answer = await fetch(url, { cache: "no-store", signal: AbortSignal.timeout(60000) });
    if (!answer.ok) throw new Error("status " + answer.status);
    return answer;
  }

  async function tick() {
    clearTimeout(timer);
    if (document.hidden || asking) return;  // a hidden tab fetches no data
    asking = true;
    try {
      const now = (await (await get("/changed?page=" + encodeURIComponent(page))).json()).stamp;
      if (now !== stamp) {
        take(new DOMParser().parseFromString(await (await get(page)).text(), "text/html"));
        stamp = now;
      }
      back();
    } catch (error) {
      gone();
    }
    asking = false;
    settle();
    if (!document.hidden) timer = setTimeout(tick, lost ? RETRY : EVERY);
  }

  // Catch up soon after a part is let go, once the click it may belong to has run.
  function later() {
    clearTimeout(soon);
    soon = setTimeout(settle, 200);
  }

  document.addEventListener("click", async (event) => {
    const button = event.target.closest("button[data-stop]");
    if (!button || button.disabled) return;
    const card = button.closest("[data-run]");
    const mode = button.dataset.stop;
    const question = mode === "now"
      ? "Stop now? Interrupt this stage immediately. Unfinished edits may need recovery."
      : "Stop lane? Finish the current stage and stop before dispatching more work.";
    if (!window.confirm(question + "\n" + card.dataset.label)) return;
    const status = card.querySelector('[role="status"]');
    const live = all(card, "button").filter((item) => !item.disabled);
    for (const item of live) item.disabled = true;
    card.dataset.busy = "1";  // no update replaces the card before its answer shows
    status.textContent = "Requesting stop…";
    let failed = "";
    try {
      const response = await fetch("/stop-lane", {
        method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ id: card.dataset.run, seen: card.dataset.seen, mode }),
        signal: AbortSignal.timeout(10000)
      });
      if (!response.ok) failed = response.status === 409 ? "Stale or finished run"
        : response.status === 403 ? "Stop rejected" : "Stop failed";
    } catch (error) {
      failed = "Stop not confirmed — refresh to check";
    }
    status.textContent = failed || "Stop requested";
    // A failed request gives its controls back; a graceful stop can still be hurried.
    for (const item of live) item.disabled = !failed && (mode === "now" || item.dataset.stop !== "now");
    delete card.dataset.busy;
    later();
  });
  document.addEventListener("pointerdown", (event) => { pressed = event.target; }, true);
  const release = () => { pressed = null; later(); };
  for (const end of ["pointerup", "pointercancel", "dragend", "contextmenu"]) document.addEventListener(end, release, true);
  window.addEventListener("blur", release);
  for (const kind of ["focusout", "toggle", "selectionchange"]) document.addEventListener(kind, later, true);
  document.addEventListener("visibilitychange", () => (document.hidden ? clearTimeout(timer) : tick()));
  setInterval(count, 1000);
  setInterval(() => { if (document.hidden) get("/alive").catch(() => {}); }, ALIVE);
  timer = setTimeout(tick, EVERY);
})();
"""

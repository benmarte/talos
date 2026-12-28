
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

  // A refusal, or being sent elsewhere to sign in, is an answer: whoever this page was made for may not see it
  // any more. Only a server that does not answer leaves the page as it was.
  const session = () => window.talosSession;  // on the pages of somebody who signed in
  const refused = (answer) => answer.type === "opaqueredirect" || answer.status === 401 || answer.status === 403;
  function leave() {
    if (session()) session().leave();
    else {
      document.body.replaceChildren();
      location.reload();
    }
    return new Promise(() => {});
  }

  async function get(url) {
    const answer = await fetch(url, { cache: "no-store", redirect: "manual", signal: AbortSignal.timeout(60000) });
    if (refused(answer)) await leave();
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
        const next = new DOMParser().parseFromString(await (await get(page)).text(), "text/html");
        // The same address can be the public page, or somebody else's.
        if (next.body.dataset.as !== document.body.dataset.as) await leave();
        take(next);
        stamp = now;
      }
      back();
    } catch (error) {
      gone();
    }
    asking = false;
    settle();
    if (!stream && Date.now() - closed > RETRY) listen();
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
    if (!window.confirm(question + "\n" + card.dataset.label)) {
      // Cancel sends nothing and changes nothing; the closed menu would drop the focus, so it goes back to this menu's own summary.
      const summary = button.closest("details")?.querySelector(":scope > summary");
      if (summary && card.contains(summary)) summary.focus();
      return;
    }
    const status = card.querySelector('[role="status"]');
    const live = all(card, "button").filter((item) => !item.disabled);
    for (const item of live) item.disabled = true;
    card.dataset.busy = "1";  // no update replaces the card before its answer shows
    status.textContent = "Requesting stop…";
    let failed = "";
    try {
      const response = await fetch("/stop-lane", {
        method: "POST", headers: { "Content-Type": "application/json", "X-CSRF-Token": document.body.dataset.csrf },
        body: JSON.stringify({ id: card.dataset.run, seen: card.dataset.seen, mode }),
        redirect: "manual", signal: AbortSignal.timeout(10000)
      });
      if (response.type === "opaqueredirect" || response.status === 401) await leave();
      if (response.status === 403) broken();  // no right to stop any more, or no sign-in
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
  // An event is a hint only. The authenticated page remains the sole source
  // of live HTML, including its stale-run guard and in-use component checks.
  let stream, wake, closed = 0, looked = 0;
  // The server ends a stream when the sign-in behind it is over, and also when it stops. Ask once which it was;
  // the browser connects again by itself, or not at all after a refusal.
  function broken() {
    if (lost || Date.now() - looked < EVERY) return;
    looked = Date.now();
    if (session()) session().check();
    tick();
  }
  function listen() {
    const path = document.body.dataset.stream;
    if (!path || !window.EventSource || stream || document.hidden) return;
    stream = new EventSource(path);
    const changed = () => {
      if (!wake) wake = setTimeout(() => { wake = null; tick(); }, 80);
    };
    for (const type of ["fleet", "stage", "reset"]) stream.addEventListener(type, changed);
    stream.addEventListener("error", () => {
      if (stream && stream.readyState === 2) {
        stream = null;
        closed = Date.now();
      }
      broken();
    });
  }
  function pause() {
    clearTimeout(timer);
    if (stream) stream.close();
    stream = null;
  }
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) pause();
    else { listen(); tick(); }
  });
  window.addEventListener("pagehide", pause);
  window.addEventListener("pageshow", listen);
  listen();
  setInterval(count, 1000);
  setInterval(() => { if (document.hidden) get("/alive").catch(() => {}); }, ALIVE);
  timer = setTimeout(tick, EVERY);
})();

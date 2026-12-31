"use strict";
(function () {
  const EVERY = 15000;
  const RETRY = 30000;  // while the server does not answer
  const ALIVE = 60000;  // a hidden tab keeps the server up
  const FILTERS = ["merged", "completed", "blocked", "waiting", "failed", "stopped", "interrupted"];
  const LABELS = { all: "All", merged: "Merged", completed: "Completed", blocked: "Blocked",
    waiting: "Waiting for CI", failed: "Failed", stopped: "Stopped", interrupted: "Interrupted" };
  const OPEN = "talos-history-open";
  const $ = (id) => document.getElementById(id);

  // Everything from the server is put into the page as text, never as markup.
  function make(tag, props, ...inside) {
    const el = document.createElement(tag);
    for (const [name, value] of Object.entries(props || {})) {
      if (value !== undefined && value !== null && value !== false) el.setAttribute(name, value === true ? "" : value);
    }
    el.append(...inside.filter((one) => one !== null && one !== undefined));
    return el;
  }
  function icon(path, size, name) {
    const space = "http://www.w3.org/2000/svg";
    const svg = document.createElementNS(space, "svg");
    for (const [key, value] of Object.entries({ width: size, height: size, viewBox: "0 0 16 16", fill: "none",
      stroke: "currentColor", "stroke-width": "2", "stroke-linecap": "round", "stroke-linejoin": "round", "aria-hidden": "true" })) {
      svg.setAttribute(key, value);
    }
    if (name) svg.setAttribute("class", name);
    const line = document.createElementNS(space, "path");
    line.setAttribute("d", path);
    svg.append(line);
    return svg;
  }
  const TURN = "M6 3l5 5-5 5";
  const MARKS = { yes: "M3 8.5l3.5 3.5L13 4.5", no: "M4 4l8 8M12 4l-8 8", info: "M4 8h8" };

  // An outside link only to a web address, and it tells that site nothing.
  function link(text, address) {
    if (!/^https?:\/\//.test(address || "")) return document.createTextNode(text);
    return make("a", { href: address, target: "_blank", rel: "noopener noreferrer" }, text);
  }

  const clock = (at) => at.toLocaleTimeString([], { hour: "numeric", minute: "2-digit" });
  const sameDay = (a, b) => a.toDateString() === b.toDateString();
  function when(text) {
    const at = new Date(text);
    if (!text || isNaN(at)) return "Unknown";
    const now = new Date();
    const before = new Date(now);
    before.setDate(now.getDate() - 1);
    const day = sameDay(at, now) ? "Today" : sameDay(at, before) ? "Yesterday"
      : at.toLocaleDateString([], { month: "short", day: "numeric", year: at.getFullYear() === now.getFullYear() ? undefined : "numeric" });
    return day + ", " + clock(at);
  }
  function lasted(seconds) {
    if (seconds === null || seconds === undefined) return "Unknown";
    if (seconds < 60) return seconds + " sec";
    const minutes = Math.floor(seconds / 60);
    if (minutes < 60) return minutes + " min";
    return Math.floor(minutes / 60) + " h " + String(minutes % 60).padStart(2, "0") + " min";
  }
  function span(row) {
    if (!row.ended) return "Started " + clock(new Date(row.started)) + ", end unknown";
    const from = new Date(row.started), to = new Date(row.ended);
    return clock(from) + " to " + (sameDay(from, to) ? clock(to) : when(row.ended));
  }

  const params = new URLSearchParams(location.search);
  const state = {
    project: params.get("project") || "", q: (params.get("q") || "").slice(0, 100),
    result: FILTERS.includes(params.get("result")) ? params.get("result") : "",
    page: Math.max(1, parseInt(params.get("page"), 10) || 1), asOf: 0,
  };
  const items = new Map();  // run -> {li, text}
  let open = "", last = null, asked = 0, timer, lost = null, over = false, busy = null;
  try { open = sessionStorage.getItem(OPEN) || ""; } catch (error) { /* storage is off */ }

  class Refused extends Error {}
  async function get(path, query, signal) {
    const text = new URLSearchParams(Object.entries(query).filter(([, value]) => value)).toString();
    const answer = await fetch(path + (text ? "?" + text : ""), { cache: "no-store", signal });
    if (answer.ok) return answer.json();
    if (answer.status === 401) { // to the sign-in, and back here
      if (window.talosSession) window.talosSession.leave();
      else location.reload();
      await new Promise(() => {});
    }
    if (answer.status === 403) throw Object.assign(new Refused("You are signed out. Open the dashboard's own link again to go on."), { over: true });
    let words = "";
    try { words = (await answer.json()).error; } catch (error) { /* not one of ours */ }
    throw new Refused(words || "That cannot be shown.");
  }

  function keep() {
    const query = new URLSearchParams();
    if (state.project) query.set("project", state.project);
    if (state.q) query.set("q", state.q);
    if (state.result) query.set("result", state.result);
    if (state.page > 1) query.set("page", state.page);
    const text = query.toString().replace(/%2F/g, "/");
    history.replaceState(null, "", location.pathname + (text ? "?" + text : ""));
  }
  function remember(run) {
    open = run;
    try { sessionStorage.setItem(OPEN, run); } catch (error) { /* storage is off */ }
  }

  function facts(detail) {
    const list = make("ul", { class: "h-facts" });
    for (const fact of detail.facts) {
      let text = fact.text;
      if (fact.at) {
        const at = new Date(fact.at);
        text += sameDay(at, new Date(detail.started)) ? " at " + clock(at) : ", " + when(fact.at);
      }
      list.append(make("li", { "data-mark": fact.mark }, icon(MARKS[fact.mark] || MARKS.info, 18), make("span", null, text)));
    }
    return make("div", null, make("h3", null, "What the record shows"), list);
  }

  function steps(detail) {
    const box = make("div", null, make("h3", { class: "h-when" }, "Steps", make("span", null, span(detail))));
    if (detail.steps.length) {
      const bar = make("div", { class: "h-bar", "aria-hidden": "true" });
      const list = make("ol", { class: "h-steps" });
      const known = detail.steps.map((step) => step.seconds).filter((n) => n !== null);
      const usual = known.length ? known.reduce((a, b) => a + b, 0) / known.length : 1;
      for (const step of detail.steps) {
        const part = make("i", { "data-tone": step.tone });
        part.style.flexGrow = String(Math.max(1, step.seconds === null ? usual : step.seconds));
        bar.append(part);
        list.append(make("li", { "data-tone": step.tone }, make("span", null, step.name), make("b", null, lasted(step.seconds))));
      }
      box.append(bar, list);
    }
    const notes = [];
    if (detail.more_steps) notes.push("And " + detail.more_steps + " more steps.");
    if (detail.steps_note) notes.push(detail.steps_note);
    if (notes.length) box.append(make("p", { class: "h-small" }, notes.join(" ")));
    return box;
  }

  // Agent activity: one row for every launch of an agent, as the stage events of
  // the run record it. 0 is a figure; a missing one is "Not recorded".
  const NONE = "Not recorded";
  const POOLS = { api: "API credits", plan: "Plan" };
  const PROVIDERS = { anthropic: "Anthropic API", "claude-plan": "Claude plan", "claude-login": "Claude sign-in", gateway: "Gateway", bedrock: "Amazon Bedrock",
    vertex: "Google Vertex AI", foundry: "Microsoft Foundry", openai: "OpenAI", google: "Google", unknown: "Unknown" };
  const ROUTES = { env: "the environment", profile: "a profile", config: "the configuration", default: "no setting (assumed default)" };
  // A provider that no setting chose is the runner's default: shown as assumed, never as confirmed.
  const provider = (x) => shown(x.provider, (PROVIDERS[x.provider] || x.provider) + (x.route_source === "default" && x.provider !== "unknown" ? " (assumed)" : ""));
  // The model the runner's own usage named, when it differs from the configured one.
  const reported = (x) => absent(x.reported_model) ? null
    : x.reported_model + (x.reported_models > 1 ? " (busiest of " + x.reported_models + " models)" : "");
  const ORIGINS = { configured: "configured", reported: "reported by the runner" };
  const absent = (value) => value === null || value === undefined;
  const figure = (n) => (absent(n) ? NONE : n.toLocaleString("en-US"));
  function shown(value, text) {
    return absent(value) ? make("span", { class: "h-none" }, NONE) : text === undefined ? String(value) : text;
  }

  function attemptRow(x, several, relaunched) {
    const step = make("span", { class: "h-a-step" }, x.step + (several && x.issue ? " #" + x.issue : ""),
      x.round ? make("small", null, "Round " + x.round) : null,
      relaunched && x.launch ? make("small", null, "Attempt " + x.launch) : null,
      x.role ? make("small", { class: "h-a-role" }, "Role " + x.role) : null);
    const model = make("span", { class: "h-a-model" }, shown(x.model),
      make("small", null, "Runner ", shown(x.runner)),
      make("small", null, "Provider ", provider(x)),
      reported(x) ? make("small", null, "Reported ", reported(x)) : null);
    const cell = (label, inside, extra) => make("span", { class: "h-a-cell " + (extra || ""), "data-label": label }, inside);
    const summary = make("summary", { class: "h-arow" }, icon(TURN, 14, "h-aturn"),
      cell("Agent", step), cell("Model", model),
      cell("Duration", shown(x.seconds, absent(x.seconds) ? "" : lasted(x.seconds)), "h-a-num"),
      cell("Tokens", shown(x.tokens, figure(x.tokens)), "h-a-num"),
      cell("Result", x.result ? make("span", { class: "h-a-result", "data-tone": x.tone }, x.result) : make("span", { class: "h-none" }, NONE)));
    const facts = [
      ["Input tokens", shown(x.input_tokens, figure(x.input_tokens))],
      ["Output tokens", shown(x.output_tokens, figure(x.output_tokens))],
      ["Cache write tokens", shown(x.cache_write_tokens, figure(x.cache_write_tokens))],
      ["Cache read tokens", shown(x.cache_read_tokens, figure(x.cache_read_tokens))],
      ["Tool calls", shown(x.tool_uses, figure(x.tool_uses))],
      ["Provider", provider(x)],
      ["Route chosen by", shown(x.route_source, ROUTES[x.route_source] || x.route_source)],
      ["Model", shown(x.model, ORIGINS[x.model_source] ? x.model + " (" + ORIGINS[x.model_source] + ")" : undefined)],
      ...(reported(x) ? [["Reported by the runner", reported(x)]] : []),
      ["Role", shown(x.role || null)],
      ["Runner", shown(x.runner)],
      ["Effort", shown(x.effort)],
      ["Billed to", shown(x.pool, POOLS[x.pool] || x.pool)],
      ["Dispatch", x.dispatch ? "#" + x.dispatch + (x.label ? " · " + x.label : "") : shown(null)],
      ["Attempt", shown(x.launch || null)],
    ];
    const list = make("dl", { class: "h-adl" });
    for (const [name, value] of facts) list.append(make("div", null, make("dt", null, name), make("dd", null, value)));
    return make("li", null, make("details", { class: "h-adet" }, summary, list));
  }

  function activity(detail) {
    const a = detail.activity;
    if (!a) return null;
    const box = make("section", { class: "h-act", "aria-label": "Agent activity" }, make("h3", null, "Agent activity"));
    if (!a.attempts.length) {
      box.append(make("p", { class: "h-small" }, "No agent launch is recorded for this run."));
    } else {
      const several = new Set(a.attempts.map((x) => x.issue)).size > 1;
      const perDispatch = new Map();
      for (const x of a.attempts) if (x.dispatch) perDispatch.set(x.dispatch, (perDispatch.get(x.dispatch) || 0) + 1);
      const head = make("div", { class: "h-ahead", "aria-hidden": "true" }, make("span"), make("span", null, "Agent"),
        make("span", null, "Model, runner and provider"), make("span", { class: "h-a-num" }, "Duration"),
        make("span", { class: "h-a-num" }, "Tokens"), make("span", null, "Result"));
      const list = make("ul", { class: "h-alist", "aria-label": "Agent launches" });
      for (const x of a.attempts) list.append(attemptRow(x, several, (perDispatch.get(x.dispatch) || 0) > 1));
      box.append(make("div", { class: "h-abox" }, head, list));
      const t = a.totals;
      if (t) {
        let words;
        if (t.partial) {
          words = "Partial: " + t.recorded + " of " + t.attempts + " attempts recorded tokens. " +
            (absent(t.tokens) ? "No total is available." : "At least " + figure(t.tokens) + " tokens.");
        } else {
          words = "Total: " + figure(t.tokens) + " tokens in " + t.attempts + (t.attempts === 1 ? " attempt." : " attempts.");
        }
        box.append(make("p", { class: "h-atotal", "data-partial": t.partial ? "yes" : "no" }, words));
      }
    }
    const notes = [];
    if (a.more) notes.push("And " + a.more + " more attempts are not shown.");
    if (a.note) notes.push(a.note);
    if (notes.length) box.append(make("p", { class: "h-small" }, notes.join(" ")));
    return box;
  }

  function logBox(run) {
    const hint = make("small", null, "Loads only when you open it");
    const press = make("button", { type: "button", "aria-expanded": "false" }, icon(TURN, 14, "h-turned"), "Log", hint,
      make("small", null, "Plain text, first 16 KB"));
    const box = make("div", { class: "h-log" }, press);
    press.addEventListener("click", async () => {
      if (box.hasAttribute("data-open")) {
        box.removeAttribute("data-open");
        press.setAttribute("aria-expanded", "false");
        hint.hidden = false;
        while (box.children.length > 1) box.lastElementChild.remove();
        return;
      }
      box.setAttribute("data-open", "");
      press.setAttribute("aria-expanded", "true");
      hint.hidden = true;
      const say = make("p", { role: "status" }, "Loading the log…");
      box.append(say);
      try {
        const log = await get("/api/history/log", { run });
        if (!box.contains(say)) return;
        if (log.lines && log.lines.length) say.before(make("pre", { tabindex: "0" }, log.lines.join("\n")));
        if (log.note) say.textContent = log.note;
        else say.remove();
      } catch (error) {
        say.textContent = error instanceof Refused ? error.message : "The log could not be loaded. Close it and open it again.";
      }
    });
    return box;
  }

  async function show(item, run) {
    const body = make("div", { class: "h-body" }, make("p", { class: "h-small", role: "status" }, "Loading details…"));
    item.li.append(body);
    item.body = body;
    try {
      const detail = await get("/api/history/run", { run });
      if (item.body === body) body.replaceChildren(...[facts(detail), steps(detail), activity(detail), logBox(run)].filter(Boolean));
    } catch (error) {
      if (item.body === body) body.firstElementChild.textContent = error instanceof Refused ? error.message : "The details could not be loaded. Close this run and open it again.";
    }
  }
  function shut(item) {
    if (item.body) item.body.remove();
    item.body = null;
  }
  function mark(item, on) {
    item.li.classList.toggle("open", on);
    item.press.setAttribute("aria-expanded", String(on));
  }
  function toggle(run) {
    const was = open;
    if (items.has(was)) {
      mark(items.get(was), false);
      shut(items.get(was));
    }
    remember(was === run ? "" : run);
    if (open && items.has(open)) {
      mark(items.get(open), true);
      show(items.get(open), open);
    }
  }

  function cells(row) {
    const number = row.issue ? "#" + row.issue : "";
    const title = row.title || (row.issue ? "Title not kept" : "Run over the queue");
    const press = make("button", { type: "button", class: "h-more", "aria-expanded": "false",
      "aria-label": "Details of " + [number, title].filter(Boolean).join(" ") }, icon(TURN, 16));
    const cell = (label, inside, extra) => make("div", { class: "h-cell " + (extra || ""), "data-label": label }, inside);
    const none = (text) => make("span", { class: "h-none" }, text);
    const more = row.others ? make("p", null, row.others === 1 ? "And one more issue in this run" : "And " + row.others + " more issues in this run") : null;
    const grid = make("div", { class: "h-row" },
      press,
      make("div", { class: "h-result" }, make("span", { class: "h-tag", "data-result": row.result }, row.label)),
      make("div", { class: "h-issue" },
        make("h2", null, number ? make("span", { class: "h-n" }, link(number, row.url)) : null, row.title ? title : none(title)),
        make("p", null, row.reason), more),
      cell("Project", row.project),
      cell("Pull request", row.pr ? link("#" + row.pr, row.pr_url) : none(row.known ? "None" : "Unknown")),
      cell("Started", make("time", { datetime: row.started }, when(row.started))),
      cell("Duration", row.seconds === null ? none("Unknown") : lasted(row.seconds), "h-time"));
    grid.addEventListener("click", (event) => {
      const selection = window.getSelection();
      if (event.target.closest("a") || (selection && !selection.isCollapsed && !event.target.closest("button"))) return;
      toggle(row.run);
    });
    return [grid, press];
  }

  // Rows that say the same stay the same elements: an open run, its log, the
  // focus and a selection live through a refresh.
  function draw(answer) {
    const list = $("h-rows");
    const wanted = answer.rows.map((row) => {
      const text = JSON.stringify(row) + new Date().toDateString();
      let item = items.get(row.run);
      if (!item) {
        item = { li: make("li", { class: "h-item" }), body: null };
        items.set(row.run, item);
      }
      if (item.text !== text) {
        const focused = item.press && item.press === document.activeElement;
        const [grid, press] = cells(row);
        if (item.grid) item.grid.replaceWith(grid);
        else item.li.prepend(grid);
        Object.assign(item, { grid, press, text });
        if (focused) press.focus();
      }
      return item;
    });
    const nodes = wanted.map((item) => item.li);
    const now = Array.from(list.children);
    if (nodes.length !== now.length || nodes.some((node, i) => node !== now[i])) {
      const focus = document.activeElement;
      for (const node of now) if (!nodes.includes(node)) node.remove();
      nodes.forEach((node, i) => { if (list.children[i] !== node) list.insertBefore(node, list.children[i] || null); });
      if (focus && focus !== document.activeElement && list.contains(focus)) focus.focus();
    }
    const here = new Set(answer.rows.map((row) => row.run));
    for (const run of Array.from(items.keys())) if (!here.has(run)) items.delete(run);
    for (const [run, item] of items) {
      const on = run === open;
      mark(item, on);
      if (on && !item.body) show(item, run);
    }
  }

  function chips(counts) {
    const box = $("h-chips");
    const names = ["all"].concat(FILTERS.filter((name) => counts[name] || name === state.result));
    const text = JSON.stringify([names.map((name) => counts[name]), names, state.result]);
    if (box.dataset.text === text) return;
    const focused = document.activeElement && box.contains(document.activeElement) ? document.activeElement.dataset.name : "";
    box.dataset.text = text;
    box.replaceChildren(...names.map((name) => {
      const value = name === "all" ? "" : name;
      const press = make("button", { type: "button", "data-name": name, "aria-pressed": String(state.result === value) }, LABELS[name] + " " + counts[name]);
      press.addEventListener("click", () => change({ result: value }));
      return press;
    }));
    const again = focused && box.querySelector('[data-name="' + focused + '"]');
    if (again) again.focus();
  }

  function projects(list) {
    const pick = $("h-project");
    const text = JSON.stringify(list);
    if (pick.dataset.text !== text) {
      pick.dataset.text = text;
      pick.replaceChildren(make("option", { value: "" }, "All projects"), ...list.map((one) => make("option", { value: one.slug }, one.slug)));
    }
    pick.value = state.project;
    const one = list.find((each) => each.slug === state.project);
    const dash = $("h-dash");
    dash.hidden = !(one && one.url);
    if (one && one.url) {
      dash.href = one.url;
      dash.textContent = "Open its dashboard";
    }
  }

  function say(words, press) {
    const box = $("h-say");
    if (box.dataset.text === words) return;
    box.dataset.text = words;
    box.replaceChildren(words);
    if (press) {
      const button = make("button", { type: "button", class: "btn" }, press);
      button.addEventListener("click", () => {
        $("h-q").value = "";
        change({ project: "", q: "", result: "" });
      });
      box.append(button);
    }
  }

  function put(answer) {
    last = answer;
    state.page = answer.page;
    state.asOf = answer.as_of;
    keep();
    projects(answer.projects);
    chips(answer.counts);
    draw(answer);
    const filtered = state.project || state.q || state.result;
    if (answer.rows.length) say("");
    else if (filtered) say("No finished run matches these filters.", "Clear filters");
    else say("No run has finished yet. A run appears here when it ends.");
    const from = (answer.page - 1) * answer.size;
    $("h-pages").hidden = answer.total === 0;
    $("h-range").textContent = (from + 1) + " to " + (from + answer.rows.length) + " of " + answer.total;
    $("h-prev").disabled = answer.page <= 1;
    $("h-next").disabled = answer.page >= answer.pages;
    const newer = $("h-newer");
    newer.hidden = !answer.newer;
    newer.firstElementChild.textContent = answer.newer === 1 ? "Show 1 newer run" : "Show " + answer.newer + " newer runs";
    const oldest = $("h-oldest");
    oldest.hidden = !answer.oldest;
    if (answer.oldest) oldest.textContent = "The oldest run on record here started " + new Date(answer.oldest).toLocaleDateString([], { year: "numeric", month: "short", day: "numeric" }) + ".";
    const notes = JSON.stringify(answer.notes || []);
    if ($("h-notes").dataset.text !== notes) {
      $("h-notes").dataset.text = notes;
      $("h-notes").replaceChildren(...(answer.notes || []).map((note) => make("li", null, note)));
    }
  }

  function gone() {
    if (lost) return;
    lost = make("p", { class: "live-lost" }, "Not updating since " + clock(new Date())
      + ": the Talos server does not answer. This page keeps what it had and catches up when the server is back.");
    document.body.append(lost);
  }

  // While a run is open, or on an older page, later runs are only counted, so
  // that nothing moves under the reader.
  async function load(fresh) {
    clearTimeout(timer);
    if (over) return;
    const mine = ++asked;
    if (busy) busy.abort();
    const mover = busy = new AbortController();
    const slow = setTimeout(() => mover.abort(), 40000);
    const hold = !fresh && (state.page > 1 || items.has(open)) ? state.asOf : 0;
    try {
      const answer = await get("/api/history", { project: state.project, q: state.q, result: state.result, page: state.page, as_of: hold }, mover.signal);
      if (mine !== asked) return;
      put(answer);
      if (lost) lost.remove();
      lost = null;
    } catch (error) {
      if (mine !== asked) return;
      if (error instanceof Refused) {
        over = !!error.over;
        if (over || !last || fresh) {
          $("h-rows").replaceChildren();
          items.clear();
          $("h-pages").hidden = true;
          say(error.message, over ? "" : "Clear filters");
        }
      } else {
        gone();
        if (!last) say("The run records could not be loaded. Trying again…");
      }
    } finally {
      clearTimeout(slow);
    }
    if (mine === asked && !over && !document.hidden) timer = setTimeout(load, lost ? RETRY : EVERY);
  }

  function change(next) {
    Object.assign(state, { page: 1 }, next);
    keep();
    load(true);
  }
  function turn(page) {
    state.page = page;
    // The document's own top: the sticky header's height changes as it wraps, so no offset is assumed.
    load(false).then(() => window.scrollTo({ top: 0, left: 0 }));
  }

  let typing;
  $("h-q").value = state.q;
  $("h-q").addEventListener("input", (event) => {
    clearTimeout(typing);
    typing = setTimeout(() => change({ q: event.target.value.trim() }), 250);
  });
  $("h-project").addEventListener("change", (event) => change({ project: event.target.value }));
  $("h-prev").addEventListener("click", () => turn(Math.max(1, state.page - 1)));
  $("h-next").addEventListener("click", () => turn(state.page + 1));
  $("h-newer").firstElementChild.addEventListener("click", () => change({}));
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) clearTimeout(timer);
    else load(false);
  });
  setInterval(() => { if (document.hidden && !over) fetch("/alive", { cache: "no-store" }).catch(() => {}); }, ALIVE);
  load(true);
})();

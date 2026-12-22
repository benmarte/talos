"""talos_settings_js.py -- the settings page's script (#1147), served as /app.js
(the page's Content-Security-Policy allows no inline script).

It holds the one draft of the form and the raw JSON editor (#1150), kept in the
tab's sessionStorage so it follows from page to page, lists it under "Pending
changes", shows the floating save bar while it holds a change (#1239) and POSTs
it to /save. A project page's edit lands where the header's "Saves to" picker
points: the repo file, the user file's projects.<slug> section or the user
file's top level. It opens a Stages cell's editor on a click, and drives the
project picker's search and the fleet view's add, remove and link (#1148), and
fills the add card's folder browser, which lists the dashboard's own
`/folders` answers one directory at a time (#1298).
Config text only ever reaches the page through textContent and field values.
"""

APP_JS = r"""
"use strict";
const files = JSON.parse(document.body.dataset.files);
const gates = document.body.dataset.gates.split(" ");
const own = document.body.dataset.project;
const STORE = "talos-draft";
// id -> {file, path, sha256, project, key, change, before, after}, in order.
const draft = new Map(JSON.parse(sessionStorage.getItem(STORE) || "[]"));
const NAME = /^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$/;
const $ = (selector, root = document) => root.querySelector(selector);
const $$ = (selector, root = document) => Array.from(root.querySelectorAll(selector));
const raw = $("#raw");  // the raw JSON page
const field = (span) => $("input, textarea, select", span);
const peers = (span) => $$(".edit").filter(
  (s) => s.dataset.file === span.dataset.file && s.dataset.path === span.dataset.path);
const old = (span) => "old" in span.dataset ? JSON.parse(span.dataset.old) : undefined;
const shown = (value) => value === undefined ? "(unset)" : JSON.stringify(value);
const entriesOf = (path) => Array.from(draft.values()).filter((entry) => entry.path === path);
const isRaw = (entry) => entry.change.op === "replace";
const meta = (file) => ({
  file, path: files[file].path, sha256: files[file].sha256, project: file === "project" ? own : "" });
// The file the raw JSON page edits; null on a form page or a read-only file.
const editorFile = () => raw && files[raw.dataset.file] ? meta(raw.dataset.file) : null;
// A file's whole draft as typed (or rewritten) text.
const rawEntry = (where, text) => ({
  ...where, key: "(raw JSON)", change: { op: "replace", text }, before: "(file)", after: "(edited)" });
let behind = false;  // the raw editor's text lacks pending changes of its file
let errors = 0;  // of the last check of the draft
let busy = "";  // a save or move owns the draft until the server answers
let asked = 0;
let timer;
let known = new Map();  // path -> {file, path, sha256, project}, as the last check named them

function element(tag, text, kind) {
  const node = document.createElement(tag);
  node.textContent = text;
  if (kind) node.className = kind;
  return node;
}

const keep = () => sessionStorage.setItem(STORE, JSON.stringify(Array.from(draft)));

function drop(path) {
  for (const [id, entry] of draft) if (entry.path === path) draft.delete(id);
}

// The base a save compares stays the one the file's first change was made on.
function put(id, entry) {
  const first = entry && entriesOf(entry.path)[0];
  if (first) entry.sha256 = first.sha256;
  draft.delete(id);
  if (entry) draft.set(id, entry);
}

function record(id, entry) {
  put(id, entry);
  keep();
  recheck();
  render();
}

// A reload may restore typed values: every field starts from what was served.
function reset(input) {
  if (input.tagName === "SELECT") {
    for (const option of input.options) option.selected = option.defaultSelected;
  } else if (input.type === "checkbox") {
    input.checked = input.defaultChecked;
    input.indeterminate = input.parentElement.dataset.type !== "switch" && old(input.parentElement) === undefined;
  } else {
    input.value = input.defaultValue;
  }
}

const state = (input) => input.type === "checkbox" ? String(input.checked) + input.indeterminate : input.value;

function offer(select, name) {
  if (!Array.from(select.options).some((o) => o.value === name)) select.add(new Option(name, name));
}

// Puts a value of the draft into a field; undefined is "not set in this file".
function show(span, value) {
  const input = field(span);
  if (input.type === "checkbox") {
    input.checked = String(value).toLowerCase() === "true";
    input.indeterminate = span.dataset.type !== "switch" && value === undefined;
    return;
  }
  const text = value === undefined ? ""
    : span.dataset.type === "json" ? JSON.stringify(value, null, 1)
    : Array.isArray(value) ? value.join("\n") : String(value);
  if (input.tagName === "SELECT") offer(input, text);
  input.value = text;
}

// What a raw draft's mapping holds at a field's path.
function at(doc, path) {
  if (path === "verify" && doc.verify && !Array.isArray(doc.verify)) path = "verify.commands";
  else if (path === "verify.commands" && Array.isArray(doc.verify)) path = "verify";
  const value = path.split(".").reduce(
    (node, part) => node && typeof node === "object" && Object.hasOwn(node, part) ? node[part] : undefined, doc);
  return value === null ? undefined : value;
}

// The fields of a file with a raw edit start from its text, not from the disk.
function rebase(spans, text) {
  let doc = null;
  try { doc = JSON.parse(text); } catch (error) { /* the check names the line */ }
  for (const span of spans) {
    if (!doc || typeof doc !== "object") {
      for (const node of $$("input, textarea, select, button", span)) node.disabled = true;
      continue;
    }
    const value = at(doc, span.dataset.path);
    if (JSON.stringify(value) === JSON.stringify(old(span))) continue;
    // A literal secret the page masked stays out of its field.
    const literal = typeof value !== "string" || !/^env:[A-Za-z_]\w*$/.test(value);
    if (old(span) === "<masked>" && value !== undefined && literal) continue;
    if (value === undefined) delete span.dataset.old;
    else span.dataset.old = JSON.stringify(value);
    show(span, value);
    span.initial = state(field(span));
    span.classList.add("dirty");
  }
}

// The form's fields as the draft has them.
function restore() {
  for (const file in files) {
    const entries = entriesOf(files[file].path);
    const spans = $$(".edit").filter((s) => s.dataset.file === file);
    const base = entries.find(isRaw);
    if (base) rebase(spans, base.change.text);
    for (const { change } of entries.slice(entries.indexOf(base) + 1)) {
      if (change.op === "set" || change.op === "clear") {
        for (const span of spans.concat(mineOf(file, change.key)).filter(
          (s) => s.dataset.path === change.key || s.mine === change.key)) {
          show(span, change.op === "set" ? change.value : undefined);
          span.classList.add("dirty");
        }
      } else if (change.op === "new_profile" || change.op === "duplicate_profile") {
        const select = $('.edit[data-path="agents.profile"] select');
        if (select) offer(select, change.name);
      }
    }
  }
}

// The value a field holds: null clears; undefined is not a value yet.
function read(span) {
  const input = field(span);
  const kind = span.dataset.type;
  if (kind === "bool") return input.indeterminate ? null : input.checked;
  if (kind === "switch") return input.checked;
  if (input.validity && input.validity.badInput) return undefined;
  const text = input.value;
  if (kind === "int" || kind === "float") return text === "" ? null : Number(text);
  if (kind === "list") {
    const items = text.split("\n").map((line) => line.trim()).filter(Boolean);
    return items.length ? items : null;
  }
  if (kind === "json") {
    if (!text.trim()) return null;
    try { return JSON.parse(text); } catch (error) { return undefined; }
  }
  return text === "" ? null : text;
}

function change(file, key, value, before) {
  const edit = value === null ? { op: "clear", key } : { op: "set", key, value };
  return { ...meta(file), key, change: edit, before: shown(before), after: value === null ? "(removed)" : shown(value) };
}

function edited(span, cleared) {
  const input = field(span);
  const to = target(span);
  if (to.refused) {
    $("#status").textContent = to.refused;
    reset(input);
    return;
  }
  const value = cleared ? null : read(span);
  // On its own file a field is unchanged when it reads as served; elsewhere
  // when the value equals what that target already holds.
  const same = !cleared && (to.own ? state(input) === span.initial
    : JSON.stringify(value) === JSON.stringify(to.old));
  const nothing = value === null && to.old === undefined;
  for (const other of peers(span)) {
    const copy = field(other);
    if (copy !== input) {
      copy.value = input.value;
      if (copy.type === "checkbox") {
        copy.checked = input.checked;
        copy.indeterminate = input.indeterminate;
      }
    }
    other.classList.toggle("invalid", value === undefined);
    other.classList.toggle("dirty", !same && !nothing && value !== undefined);
  }
  const id = files[to.file].path + "\n" + to.path;
  record(id, same || nothing || value === undefined ? null : change(to.file, to.path, value, to.old));
  if (span.dataset.path === "agents.profile") deletable(input.value);
}

// Delete is refused for the active profile: follow the draft's choice.
function deletable(active) {
  for (const button of $$('button[data-op="delete_profile"]')) {
    button.disabled = button.parentElement.dataset.name === active;
  }
}

// The header's "Saves to" picker (#1239): where a project page's edit lands.
// "repo" is the field's own file; "me" the user file's projects.<slug> section
// (#1209), which outranks the repo file and is never committed; "all" the user
// file's top level. All three land in this page's one draft, so they run the
// same checks and the same /save: the picker adds no endpoint.
const held = (text) => text === undefined ? undefined : JSON.parse(text);

function target(span) {
  const picker = $("#saves-to");
  const to = picker && span.dataset.file === "project" ? picker.value : "repo";
  if (to !== "me" && to !== "all") {
    return { own: true, file: span.dataset.file, path: span.dataset.path, old: old(span) };
  }
  // The flow is the project's, committed: the Stages panel says so, and a
  // change to it goes there whichever file the picker names (#1359).
  if ("repo" in span.dataset && /^pipeline\.(stages|stage_when)(\.|$)/.test(span.dataset.path)) {
    return { own: true, file: span.dataset.file, path: span.dataset.path, old: old(span) };
  }
  if ("repo" in span.dataset) {
    return { refused: span.dataset.path + " is read from the repo file only: save it to this project, committed" };
  }
  if (!files.global) return { refused: "the user file cannot be read, so nothing can be saved to it" };
  const path = to === "me" ? picker.dataset.prefix + "." + span.dataset.path : span.dataset.path;
  return { own: false, file: "global", path, old: held(to === "me" ? span.dataset.oldMe : span.dataset.oldAll) };
}

// The project page's fields an entry of the user file's projects.<slug>
// section stands for: a draft made with "me" shows in them after a reload.
function mineOf(file, key) {
  const picker = $("#saves-to");
  const prefix = picker && picker.dataset.prefix ? picker.dataset.prefix + "." : "";
  if (file !== "global" || !prefix || !key.startsWith(prefix)) return [];
  return $$(".edit").filter((s) => s.dataset.file === "project" && prefix + s.dataset.path === key)
    .map((s) => Object.assign(s, { mine: key }));
}

// A move whose value was since cleared in the project only removes the key.
const dropped = (entry) => entry.moved && !entriesOf(entry.moved.path).some(
  (e) => isRaw(e) || (e.change.op === "set" && e.change.key === entry.moved.key));

// A raw edit lists the keys it changes, as the last check of the draft told them.
function pending() {
  const out = [];
  const listed = new Set();
  for (const entry of draft.values()) {
    const base = entriesOf(entry.path).find(isRaw);
    if (!base || !base.diff || !base.diff.length) {
      out.push(dropped(entry) ? { ...entry, after: "(removed)" } : entry);
    } else if (!listed.has(entry.path)) {
      listed.add(entry.path);
      out.push(...base.diff.map((one) => ({ ...one, path: entry.path })));
    }
  }
  return out;
}

// The "Saves to" option an entry lands at, by the picker's own words. The draft
// spans projects, so a key of another one is named by that project.
function savedAs(entry) {
  const picker = $("#saves-to");
  const prefix = picker && picker.dataset.prefix;
  const own = prefix && String(entry.key).startsWith(prefix + ".");
  if (entry.file !== "project" && !own && String(entry.key).startsWith("projects.")) return "me, in another project · ";
  const value = entry.file === "project" ? "repo" : own ? "me" : "all";
  const option = picker && Array.from(picker.options).find((one) => one.value === value);
  return option ? option.textContent + " · " : "";
}

function render() {
  if (!$("#save")) return;  // the Projects page edits no key
  const count = draft.size;
  $("#save").textContent = busy || (errors ? "Save · fix " + errors + " error(s) first" : "Save");
  const live = $("#savebar") && $("#savebar").dataset.live === "true";
  $("#save").disabled = !!busy || live || !count || !!errors || !!$(".invalid");
  $("#discard").disabled = !!busy || (!count && !$(".invalid"));
  const list = $("#show-pending");
  if (list) list.hidden = !count;
  $("#pending").hidden = !count || (!!list && list.getAttribute("aria-expanded") !== "true");
  // The floating save bar: shown while the draft holds a change, naming the
  // files the Save writes.
  const bar = $("#savebar");
  if (bar) bar.hidden = !count && !$(".invalid");
  const line = $("#savebar-text");
  if (line) {
    const targets = Array.from(new Set(Array.from(draft.values(), (entry) => savedAs(entry) + entry.path)));
    line.textContent = count + (count === 1 ? " unsaved change" : " unsaved changes")
      + (targets.length ? " · saving to " + targets.join(", ") : "");
  }
  const gated = (entry) => gates.includes(entry.key) ? 0 : 1;
  const items = pending().sort((a, b) => gated(a) - gated(b)).map((entry) => {
    const item = document.createElement("li");
    if (!gated(entry)) item.append(element("span", "gate", "gate"));
    item.append(element("code", entry.key + ": " + entry.before + " → " + entry.after));
    item.append(element("small", entry.path));
    return item;
  });
  $("#pending ul").replaceChildren(...items);
  syncStageSwitches();
  syncDeck();
}

// Where a profile op writes (#1339): the file "Saves to" names, and the section
// prefix it writes under ("projects.<slug>" for "me, in this project").
function profileTarget() {
  const picker = $("#saves-to");
  if (!picker) return { file: "global", prefix: "" };
  if (picker.value === "me") return { file: "global", prefix: picker.dataset.prefix };
  if (picker.value === "all") return { file: "global", prefix: "" };
  return { file: "project", prefix: "" };
}

function profileOp(button) {
  const op = button.dataset.op;
  if (op === "create_profile") {
    createProfile(button);
    return;
  }
  const holder = button.parentElement;
  const select = $('.edit[data-path="agents.profile"] select');
  const input = $("input", holder);
  if (op === "activate") {
    select.value = holder.dataset.name;
    edited(select.parentElement);
    return;
  }
  const to = profileTarget();
  const lead = to.prefix ? to.prefix + "." : "";
  const entry = { op, name: holder.dataset.name };
  let after = "(deleted)";
  if (op !== "delete_profile") {
    const name = input.value.trim();
    if (!NAME.test(name)) {
      $("#status").textContent = "a profile name is 1-32 of A-Z a-z 0-9 _ -, starting with a letter or digit";
      return;
    }
    entry.name = name;
    after = "(new)";
    if (op === "duplicate_profile") {
      entry.from = holder.dataset.name;
      after = "(copy of " + entry.from + ")";
    }
    if (to.prefix) entry.prefix = to.prefix;
    offer(select, name);
    input.value = "";
  }
  $("#status").textContent = "";
  record(files[to.file].path + "\nprofile " + op + " " + entry.name,
    { ...meta(to.file), key: lead + "agents.profiles." + entry.name, change: entry,
      before: op === "delete_profile" ? "(profile)" : "(unset)", after });
}

// A created profile's card, right away, marked unsaved like any pending edit.
function addProfileCard(name, values) {
  const grid = $(".pcards");
  const fresh = grid && $("[data-new-profile]", grid);
  const card = element("div", "", "pcard pending");
  card.dataset.profile = name;
  const head = element("div", "", "phead");
  head.append(element("h3", name), element("span", "unsaved", "pill soft"));
  card.append(head);
  const list = document.createElement("dl");
  for (const key of Object.keys(values)) list.append(element("dt", key), element("dd", values[key]));
  card.append(list);
  const foot = element("div", "", "pfoot");
  const use = element("button", "Use here", "btn mini");
  use.type = "button";
  use.dataset.chooseProfile = name;
  foot.append(use);
  card.append(foot);
  if (grid && fresh) grid.insertBefore(card, fresh);
  else if (grid) grid.append(card);
}

// The New profile card (#1339): one new_profile op plus one set per field
// filled, all in the draft, so the one /save writes them together.
function createProfile(button) {
  const card = up(button, ".pcard");
  const node = (name) => card ? $('[data-field="' + name + '"]', card) : null;
  const value = (name) => { const field = node(name); return field ? field.value.trim() : ""; };
  const name = value("name");
  if (!NAME.test(name)) {
    $("#status").textContent = "a profile name is 1-32 of A-Z a-z 0-9 _ -, starting with a letter or digit";
    return;
  }
  const to = profileTarget();
  if (!files[to.file]) {
    $("#status").textContent = "that file cannot be read, so nothing can be saved to it";
    return;
  }
  const lead = to.prefix ? to.prefix + "." : "";
  const id = files[to.file].path + "\nprofile new_profile " + name;
  record(id, { ...meta(to.file), key: lead + "agents.profiles." + name,
    change: { op: "new_profile", name, prefix: to.prefix }, before: "(unset)", after: "(new)" });
  const written = {};
  for (const [field, key] of [["runner", "runner"], ["mode", "mode"], ["model", "model"], ["endpoint", "base_url"]]) {
    const text = value(field);
    if (!text) continue;
    written[key] = text;
    record(id + " " + key, change(to.file, lead + "agents.profiles." + name + "." + key, text, undefined));
  }
  const select = $('.edit[data-path="agents.profile"] select');
  if (select) offer(select, name);
  addProfileCard(name, written);
  for (const field of ["name", "runner", "mode", "model", "endpoint"]) {
    const input = node(field);
    if (input) input.value = "";
  }
  $("#status").textContent = "";
}

function addKey(holder) {
  const name = $(".name", holder).value.trim();
  const text = $(".new", holder).value;
  const value = holder.dataset.type === "list"
    ? text.split("\n").map((line) => line.trim()).filter(Boolean) : text;
  if (!name || name.includes(".") || !value.length) {
    $("#status").textContent = "give a name without dots and a value";
    return;
  }
  // A new entry follows "Saves to" like any other edit: the same target(),
  // which refuses a repo-only key (data-repo) for the two user-file targets.
  const probe = { dataset: { file: holder.dataset.file, path: holder.dataset.prefix + name } };
  if ("repo" in holder.dataset) probe.dataset.repo = "";
  const to = target(probe);
  if (to.refused) {
    $("#status").textContent = to.refused;
    return;
  }
  $("#status").textContent = "";
  record(files[to.file].path + "\n" + to.path, change(to.file, to.path, value, to.own ? undefined : to.old));
}

function pickRow(row) {
  const item = document.createElement("li");
  item.dataset.slug = row.slug;
  const name = element("b", row.slug);
  if (row.missing) {
    item.className = "missing";
    item.append(name);
  } else {
    const link = document.createElement("a");
    link.href = row.url;
    link.append(name);
    item.append(link);
  }
  if (row.badge) item.append(" ", element("span", row.badge, "badge"));
  item.append(element("small", row.detail));
  return item;
}

async function search(input) {
  const query = input.value;
  const fleet = input.closest("details.picker").dataset.fleet ? "&fleet=1" : "";
  let listed;
  try {
    listed = await (await fetch("/picker?q=" + encodeURIComponent(query) + fleet)).json();
  } catch (error) {
    $("#pick-title").textContent = "no answer from the settings server";
    return;
  }
  if (input.value !== query) return;  // a later keystroke answers
  $("#pick-title").textContent = listed.title;
  $("#pick-list").replaceChildren(...listed.projects.map(pickRow));
}

// The server's answer to a POST; a failed one carries `errors`.
async function post(path, body) {
  try {
    const response = await fetch(path, {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
    return await response.json();
  } catch (error) {
    return { ok: false, reason: "no answer", errors: [{ message: "no answer from the settings server" }] };
  }
}

const said = (result) => result.errors.map((e) => e.message).join("; ");

// POSTs a change of the fleet view; shows why in `where` when it is refused.
async function send(path, body, where) {
  const result = await post(path, body);
  if (result.ok) return result;
  where.textContent = said(result);
  return null;
}

function projectActions() {
  const input = $("#pick-search");
  input.value = "";
  // Listened for on the document: the fleet page replaces these as it updates (#1415).
  document.addEventListener("input", (event) => { if (event.target.id === "pick-search") search(event.target); });
  if (!$("#add")) return;  // the fleet view `/` is the only page with these controls
  document.addEventListener("submit", async (event) => {
    if (event.target.id !== "add") return;
    event.preventDefault();
    const form = event.target;
    const path = $("input", form).value.trim();
    if (await send("/add", { path }, $(".error", form))) location.assign("/");
  });
  // Browse… (#1298): the dashboard lists its own user's folders, so a checkout
  // is picked rather than typed. The typed path stays exactly as it was.
  let browsePath = "";  // the directory the panel shows, "" while it shows none
  let browseUp = null;  // its parent, while that is still inside home
  async function browseTo(path) {
    let listed;
    try {
      const reply = await fetch("/folders" + (path ? "?path=" + encodeURIComponent(path) : ""));
      listed = await reply.json();
    } catch (error) {
      listed = { ok: false, error: "no answer from the dashboard" };
    }
    if (!listed.ok) {  // stay where we are: a refused path must not empty the panel
      $("#browse-note").textContent = listed.error || "that folder cannot be listed";
      return;
    }
    browsePath = listed.path;
    browseUp = listed.parent;
    $("#browse-note").textContent = "";
    $("#browse-path").textContent = listed.path;
    $("#browse-up").disabled = listed.parent === null;
    $("#folder-list").replaceChildren(...listed.folders.map((one) => {
      const row = element("li", "", "folder");
      row.append(element("code", one.name));
      if (one.git || one.talos) {
        row.append(element("span", [one.git && "git", one.talos && "talos"].filter(Boolean).join(" "), "tags"));
      }
      for (const [label, key] of [["Open", "enter"], ["Add", "add"]]) {
        const button = element("button", label, "btn mini");
        button.type = "button";
        button.dataset[key] = one.path;
        row.append(button);
      }
      return row;
    }));
  }
  document.addEventListener("click", async (event) => {
    const { forget, link, add, enter } = event.target.dataset;
    if (event.target.id === "browse-btn") {
      const listing = $("#browse");
      listing.hidden = !listing.hidden;
      event.target.setAttribute("aria-expanded", String(!listing.hidden));
      // A replaced panel is empty again: list the folder it showed.
      if (!listing.hidden && (!browsePath || !$("#folder-list").children.length)) browseTo(browsePath);
    } else if (event.target.id === "browse-up") {
      if (browseUp) browseTo(browseUp);
    } else if (add !== undefined) {  // a suggestion or a browsed folder, registered as typed paths are
      if (await send("/add", { path: add }, $("#add .error"))) location.assign("/");
    } else if (enter !== undefined) {
      browseTo(enter);
    } else if (forget !== undefined) {
      if (await send("/forget", { slug: forget }, $("#status"))) location.reload();
    } else if (link !== undefined) {
      const slug = $("select", event.target.parentElement).value;
      const result = await send("/link", { slug, file: link }, $("#status"));
      if (result) location.assign(result.url);
    }
  });
}

const asSent = ({ file, path, sha256, changes }) => ({ file, path, sha256, changes });

// The draft as save requests: one per project it touches, the global file's
// changes in each.
function requests(shownFile) {
  const byPath = new Map();
  if (shownFile) byPath.set(shownFile.path, { ...shownFile, changes: [] });
  for (const entry of draft.values()) {
    if (!byPath.has(entry.path)) byPath.set(entry.path, { ...entry, changes: [] });
    const one = byPath.get(entry.path);
    if (!one.changes.length) one.sha256 = entry.sha256;
    one.changes.push(entry.change);
  }
  const all = Array.from(byPath.values());
  const shared = all.filter((f) => f.file === "global");
  const projects = all.filter((f) => f.file === "project");
  const sets = projects.length
    ? projects.map((p) => [p.project, shared.concat(p)])
    : shared.length ? [[own, shared]] : [];
  return sets.map(([project, list]) => ({ ...(project ? { project } : {}), files: list.map(asSent) }));
}

// A raw draft is checked on every page, and the raw page checks what it shows.
function recheck(delay = 400) {
  if (!$("#save")) return;
  asked += 1;  // an answer about an older draft is dropped
  clearTimeout(timer);
  if (!raw && !Array.from(draft.values()).some(isRaw)) {
    errors = 0;
    return;
  }
  timer = setTimeout(check, delay);
}

async function check() {
  const mine = asked;
  const problems = new Map();
  const states = new Map();
  const answers = [];
  for (const body of requests(editorFile())) {
    const result = await post("/json/check", body);
    if (mine !== asked) return;
    if (!result.ok) {
      $("#status").textContent = said(result);
      if (raw) {  // nothing was checked: nothing stays listed as "ok"
        $("#problems").replaceChildren();
        $("#checks").replaceChildren(element("li", "not checked: " + said(result), "warning"));
        release(said(result));
      }
      return;
    }
    answers.push(result);
  }
  known = new Map();
  const rank = ["ok", "not checked", "warning", "failed"];  // the worst of the answers shows
  for (const answer of answers) {
    for (const one of answer.files) {
      known.set(one.path, { file: one.file, path: one.path, sha256: one.sha256,
        project: one.file === "project" ? answer.project : "" });
      const rewritten = fold(one);
      const base = entriesOf(one.path).find(isRaw);
      if (base) base.diff = one.diff;
      follow(one, rewritten);
    }
    for (const one of answer.problems) problems.set([one.path, one.key, one.message].join("\n"), one);
    for (const one of answer.checks) {
      const worst = states.get(one.name);
      if (!worst || rank.indexOf(one.state) > rank.indexOf(worst.state)) states.set(one.name, one);
    }
  }
  keep();
  const list = Array.from(problems.values());
  errors = list.filter((one) => one.severity === "error").length;
  if (raw) {
    $("#problems").replaceChildren(...(list.length ? list.map(problemRow) : [element("li", "None.")]));
    $("#checks").replaceChildren(...Array.from(states.values(),
      (one) => element("li", one.label + ": " + one.state, one.state === "ok" ? "" : one.state)));
  } else {
    report({ errors: list.filter((one) => one.severity === "error"),
      warnings: list.filter((one) => one.severity === "warning") });
  }
  render();
}

// A renamed key has no field to replay it into: once the server has renamed
// it, the file's draft is the text that came back.
function fold(one) {
  const entries = entriesOf(one.path);
  if (one.text === null || !entries.some((e) => e.change.op === "rename")) return false;
  const { file, path, sha256, project } = entries[0];
  drop(path);
  draft.set(path + "\nraw", rawEntry({ file, path, sha256, project }, one.text));
  return true;
}

// The editor shows the draft: take the server's text unless it is being typed.
function follow(one, rewritten) {
  const mine = editorFile();
  if (!mine || one.path !== mine.path) return;
  if (one.text === null) {
    release("the draft of this file cannot be applied");
    return;
  }
  const entries = entriesOf(one.path);
  const last = entries[entries.length - 1];
  const area = $("#raw-text");
  if (rewritten || (last && !isRaw(last))) {
    area.value = one.text;
    numbers();
  }
  behind = false;
  area.readOnly = false;
}

// Holds the editor until the check answers with the text of a changed draft.
function hold(path) {
  const mine = editorFile();
  if (mine && mine.path === path) {
    behind = true;
    $("#raw-text").readOnly = true;
  }
}

// No such text is coming: the editor opens again, and says what typing costs.
function release(why) {
  const area = $("#raw-text");
  if (!editorFile() || !area.readOnly) return;
  area.readOnly = false;
  $("#status").textContent = why + "; the editor does not show this file's pending changes, and typing replaces them";
}

function fix(problem) {
  hold(problem.path);
  record(problem.path + "\nrename " + problem.key,
    { ...known.get(problem.path), key: problem.key, before: problem.key, after: problem.suggestion,
      change: { op: "rename", key: problem.key, to: problem.suggestion } });
}

// Keep navigation and all draft editors (including drag handles and the raw
// editor) inert, without changing which controls are disabled by their own rules.
function draftBusy(message) {
  busy = message;
  for (const region of $$("header.top, main")) region.inert = !!busy;
  render();
}

async function move(key, slug) {
  if (busy) return;
  const sending = Array.from(known.values()).filter(
    (f) => f.file === "global" || f.project === slug).map((f) => f.path);
  for (const entry of draft.values()) {
    if (entry.file === "global" || entry.project === slug) sending.push(entry.path);
  }
  const body = { project: slug, key, files: Array.from(new Set(sending), (path) => {
    const entries = entriesOf(path);
    const where = entries[0] || known.get(path);
    return asSent({ ...where, changes: entries.map((e) => e.change) });
  }) };
  draftBusy("Moving…");
  const result = await post("/json/move", body);
  if (!result.ok) {
    draftBusy("");
    $("#status").textContent = said(result);
    return;
  }
  $("#status").textContent = key + " moved to " + result.project + " in the draft";
  const to = result.files.find((one) => one.file === "project");
  for (const one of result.files) {
    const project = one.file === "project";
    hold(one.path);
    // Under a form edit's id, so a later edit or clear of the field replaces it.
    put(one.path + "\n" + one.added.key, { file: one.file, path: one.path, sha256: one.sha256,
      project: project ? result.project : "", key: one.added.key, change: one.added,
      before: project ? "(unset)" : "(global)",
      after: project ? shown(one.added.value) : "(moved to " + result.project + ")",
      ...(project ? {} : { moved: { path: to.path, key: to.added.key } }) });
  }
  keep();
  recheck(0);
  draftBusy("");
}

function problemRow(one) {
  const item = element("li", (one.line ? "line " + one.line + ": " : "") + one.message,
    one.severity === "error" ? "error" : "warning");
  if (one.path) item.append(element("small", one.severity + " · " + one.path));
  if (one.suggestion && known.has(one.path)) {
    const button = element("button", "Fix it");
    button.type = "button";
    button.addEventListener("click", () => fix(one));
    item.append(button);
  }
  if (one.kind === "repo-only" && one.file === "global" && one.key) {
    const select = document.createElement("select");
    for (const option of $$("#raw-file option[data-project]")) {
      select.add(new Option(option.dataset.project, option.dataset.project));
    }
    const button = element("button", "Move it to a project…");
    button.type = "button";
    button.disabled = !select.options.length;
    button.addEventListener("click", () => move(one.key, select.value));
    item.append(select, button);
  }
  return item;
}

function numbers() {
  const count = $("#raw-text").value.split("\n").length;
  $("#gutter").textContent = Array.from({ length: count }, (_, i) => i + 1).join("\n");
}

// The typed text is the file's whole draft: it folds in the changes before it.
function typed() {
  const mine = editorFile();
  const area = $("#raw-text");
  behind = false;  // the text is the draft now
  const first = entriesOf(mine.path)[0];
  if (first) mine.sha256 = first.sha256;
  drop(mine.path);
  if (area.value !== area.defaultValue) draft.set(mine.path + "\nraw", rawEntry(mine, area.value));
  keep();
  numbers();
  recheck();
  render();
}

// Re-indents valid JSON to 2 spaces, moving only white space: no number or
// string is rewritten.
function indented(text) {
  JSON.parse(text);
  const tokens = text.match(/"(?:[^"\\]|\\.)*"|[{}\[\],:]|[^\s{}\[\],:"]+/g);
  let out = "";
  let depth = 0;
  const line = () => "\n" + "  ".repeat(depth);
  tokens.forEach((token, i) => {
    if (token === "{" || token === "[") {
      depth += 1;
      out += token + (tokens[i + 1] === "}" || tokens[i + 1] === "]" ? "" : line());
    } else if (token === "}" || token === "]") {
      depth -= 1;
      out += (tokens[i - 1] === "{" || tokens[i - 1] === "[" ? "" : line()) + token;
    } else {
      out += token === "," ? token + line() : token === ":" ? ": " : token;
    }
  });
  return out + "\n";
}

function editor() {
  const area = $("#raw-text");
  const mine = editorFile();
  area.value = area.defaultValue;
  if (mine) {
    const entries = entriesOf(mine.path);
    const last = entries[entries.length - 1];
    if (last && isRaw(last)) area.value = last.change.text;
    else if (last) hold(mine.path);
    area.addEventListener("input", typed);
    $("#format").addEventListener("click", () => {
      if (behind) {  // formatting the old text would replace the pending changes
        $("#status").textContent = "not formatted: the editor does not show this file's pending changes";
        return;
      }
      try {
        area.value = indented(area.value);
      } catch (error) {
        $("#status").textContent = "cannot format: not valid JSON";
        return;
      }
      typed();
    });
  }
  area.addEventListener("scroll", () => { $("#gutter").scrollTop = area.scrollTop; });
  $("#raw-file").addEventListener("change", (event) => location.assign(event.target.value));
  numbers();
}

function note(entry, kind) {
  $("#messages").append(element("li", entry.message, kind));
  if (!entry.key) return;
  for (const span of $$(".edit").filter((s) => s.dataset.path === entry.key)) {
    span.after(element("small", entry.message, "note " + kind));
  }
}

// A draft made on an older file is kept: a save of it is refused until Discard.
function stale() {
  for (const file in files) {
    const first = entriesOf(files[file].path)[0];
    if (first && first.sha256 !== files[file].sha256) {
      note({ message: files[file].path + ": changed on disk since this draft was started; "
        + "Discard drops the draft" }, "error");
    }
  }
}

function report(result) {
  $("#messages").replaceChildren();
  for (const previous of $$(".note")) previous.remove();
  for (const entry of result.errors || []) note(entry, "error");
  for (const entry of result.warnings || []) note(entry, "warning");
  stale();
}

const why = (result) => /^(run-|other-file)/.test(result.reason) ? result.errors[0].message
  : result.reason === "changed-on-disk" ? "changed on disk, Discard and redo the change"
  : "not saved: " + result.reason;

// One POST for the whole draft: the server writes all of it or none of it.
async function save() {
  if (busy) return;
  const saves = requests(null);
  draftBusy("Saving…");
  const result = await post("/save", saves.length === 1 ? saves[0] : { saves });
  if (!result.ok) {
    draftBusy("");
    report(result);
    $("#status").textContent = why(result);
    return;
  }
  // No outstanding check may write this draft back during the reload.
  asked += 1;
  clearTimeout(timer);
  draft.clear();
  sessionStorage.removeItem(STORE);
  sessionStorage.setItem("talos-saved", JSON.stringify(result));
  location.reload();
}

function wire(span) {
  const input = field(span);
  reset(input);
  span.initial = state(input);
  input.addEventListener(input.type === "checkbox" || input.tagName === "SELECT" ? "change" : "input",
    () => edited(span));
}

// A Stages cell rests as its value (#1239); a click builds its editor from the
// cell's data: the same edit span, the same draft and the same /save.
function openCell(cell) {
  const open = $(".edit", cell);
  if (open) return open;
  const data = cell.dataset;
  const span = element("span", "", "edit");
  for (const name of ["file", "path", "type", "old", "oldMe", "oldAll", "repo"]) {
    if (name in data) span.dataset[name] = data[name];
  }
  const input = document.createElement("input");
  input.type = data.type === "int" ? "number" : "text";
  if (data.type === "int") input.step = "1";
  input.placeholder = data.hint || "";
  input.setAttribute("aria-label", data.label || data.path);
  const value = held(data.old);
  input.defaultValue = value === undefined || value === null ? "" : String(value);
  const clear = element("button", "×", "clear");
  clear.type = "button";
  clear.title = "remove from this file";
  span.append(input, clear);
  const button = $("button.cellv", cell);
  if (button) button.hidden = true;
  cell.append(span);
  wire(span);
  return span;
}

// The cells a draft entry stands for are opened before the draft is replayed.
const prefixed = () => { const p = $("#saves-to"); return p && p.dataset.prefix ? p.dataset.prefix + "." : "\u0000"; };
for (const cell of $$("td[data-edit]")) {
  const path = cell.dataset.path;
  if (Array.from(draft.values()).some((e) => e.change && (e.change.key === path || e.change.key === prefixed() + path))) {
    openCell(cell);
  }
}
for (const span of $$(".edit")) wire(span);
restore();
if (Array.from(draft.values()).some((e) => e.key === "agents.profile")) {
  const select = $('.edit[data-path="agents.profile"] select');
  if (select) deletable(select.value);
}

// The nearest node from `node` up that matches `selector`.
function up(node, selector) {
  for (; node && node.matches; node = node.parentElement) if (node.matches(selector)) return node;
  return null;
}

// The Mission Control stage switch is the Stages table's switch: it toggles
// that input and the existing draft and /save path does the rest.
function stageInput(button) {
  return $('.edit[data-type="switch"][data-path="roles.' + button.dataset.stageSwitch + '"] input[type="checkbox"]');
}

// aria-pressed follows the input (and so the draft), never a static attribute.
function syncStageSwitches() {
  for (const button of $$("button[data-stage-switch]")) {
    const input = stageInput(button);
    if (!input) {
      button.hidden = true;
      continue;
    }
    button.hidden = false;
    // A switch that cannot write stays focusable: a click says why instead of
    // being a disabled control that does nothing.
    button.setAttribute("aria-disabled", String(!!input.disabled));
    if (input.disabled) button.title = "this stage cannot be changed on this page";
    else button.removeAttribute("title");
    button.setAttribute("aria-pressed", String(input.checked));
    const label = $("span", button);
    if (label) label.textContent = input.checked ? "on" : "off";
  }
}

// ── the deck's own controls (#1359): each drives a field the editors hold, so
// the one draft, its checks and its /save do the rest.
const listField = (path) => $('.edit[data-file="project"][data-path="' + path + '"]')
  || $('.edit[data-path="' + path + '"]');
const listOf = (span) => field(span).value.split(/[\s,]+/).filter(Boolean);
// The events lit when the page was served: the list in effect, whichever file
// sets it. The field below holds only what its own file sets.
const servedEvents = $$("button[data-event]").filter((chip) => chip.getAttribute("aria-pressed") === "true")
  .map((chip) => chip.dataset.event);
// A pending change's key as this page names it, "" for another project's: the
// draft is the tab's, not the page's.
function pageKey(entry) {
  const key = entry.key || "";
  if (files.project && entry.path === files.project.path) return key;
  if (!files.global || entry.path !== files.global.path) return "";
  return key.startsWith(prefixed()) ? key.slice(prefixed().length) : key.startsWith("projects.") ? "" : key;
}
// The newest pending list, else the served one.
function eventsInEffect() {
  const entry = pending().filter((one) => pageKey(one) === "notifications.events").pop();
  if (!entry) return servedEvents;
  try {
    const list = JSON.parse(entry.after);
    return Array.isArray(list) ? list : String(list).split(/[\s,]+/).filter(Boolean);
  } catch (error) {
    return [];  // "(unset)" or "(removed)"
  }
}
const stageRows = () => $$(".mc-stages-table tr[data-stage]");

function writeList(span, items) {
  field(span).value = items.join(span.dataset.type === "list" ? "\n" : ",");
  edited(span);
}

// The deck says what the draft says: a row with a pending change is tinted, the
// rows stand in the drafted order, and an event chip is lit when it is listed.
function syncDeck() {
  const keys = pending().map(pageKey);
  for (const row of stageRows()) {
    const stage = row.dataset.stage;
    row.classList.toggle("changed", keys.some((key) => ["roles." + stage, "pipeline.stage_when." + stage]
      .some((own) => key === own || key.endsWith("." + own)) || key.includes("agents.roles." + stage + ".")));
  }
  const flow = listField("pipeline.stages");
  if (flow && keys.includes("pipeline.stages")) {
    const rows = new Map(stageRows().map((row) => [row.dataset.stage, row]));
    for (const stage of listOf(flow)) {
      const row = rows.get(stage);
      if (row) row.parentElement.append(row);
    }
  }
  const events = listField("notifications.events");
  const lit = eventsInEffect();
  for (const chip of $$("button[data-event]")) {
    chip.disabled = !events;
    if (!events) continue;
    const on = lit.includes(chip.dataset.event);
    chip.classList.toggle("on", on);
    chip.setAttribute("aria-pressed", String(on));
  }
}

function moveStage(stage, before) {
  const span = listField("pipeline.stages");
  if (!span || field(span).disabled) {
    $("#status").textContent = "pipeline.stages cannot be changed on this page";
    return;
  }
  const order = stageRows().map((row) => row.dataset.stage).filter((one) => one !== stage);
  order.splice(before === null ? order.length : order.indexOf(before), 0, stage);
  writeList(span, order);
  const handle = $('button[data-move-stage="' + stage + '"]');
  if (handle) handle.focus();
}

let dragged = "";
const stageTable = $(".mc-stages-table");
if (stageTable) {
  const rowAt = (event) => up(event.target, "tr[data-stage]");
  stageTable.addEventListener("dragstart", (event) => {
    const row = rowAt(event);
    if (!row) return;
    dragged = row.dataset.stage;
    row.classList.add("dragging");
    event.dataTransfer.effectAllowed = "move";
  });
  stageTable.addEventListener("dragover", (event) => { if (dragged) event.preventDefault(); });
  stageTable.addEventListener("dragend", () => {
    for (const row of stageRows()) row.classList.remove("dragging");
    dragged = "";
  });
  stageTable.addEventListener("drop", (event) => {
    const row = rowAt(event);
    event.preventDefault();
    if (row && dragged && row.dataset.stage !== dragged) {
      const box = row.getBoundingClientRect();
      const next = row.nextElementSibling;
      const after = event.clientY > box.top + box.height / 2;
      const before = after ? (next ? next.dataset.stage : null) : row.dataset.stage;
      if (before !== dragged) moveStage(dragged, before);
    }
  });
  stageTable.addEventListener("keydown", (event) => {
    const handle = up(event.target, "button[data-move-stage]");
    if (!handle || (event.key !== "ArrowUp" && event.key !== "ArrowDown")) return;
    event.preventDefault();
    const order = stageRows().map((row) => row.dataset.stage);
    const from = order.indexOf(handle.dataset.moveStage);
    const to = from + (event.key === "ArrowUp" ? -1 : 1);
    if (to < 0 || to >= order.length) return;
    moveStage(handle.dataset.moveStage, event.key === "ArrowUp" ? order[to] : order[to + 1] || null);
  });
}

// A link into a folded editor opens it; the rail marks the part it names.
function followHash() {
  const id = location.hash.slice(1);
  const part = id && document.getElementById(id);
  if (!part) return;
  for (let node = part; node; node = node.parentElement) if (node.tagName === "DETAILS") node.open = true;
  part.scrollIntoView();
  for (const link of $$("nav.side a")) link.setAttribute("aria-current", String(link.getAttribute("href") === "#" + id));
}
if ($(".mc-deck")) {
  window.addEventListener("hashchange", followHash);
  followHash();
}

document.addEventListener("click", (event) => {
  // A control's icon or label is the control.
  const clicked = up(event.target, "button") || event.target;
  const cell = up(clicked, "button.cellv");
  if (cell) {
    const span = openCell(cell.parentElement);
    field(span).focus();
  } else if (clicked.matches(".edit .clear")) {
    const span = clicked.parentElement;
    const before = target(span).old;
    if (before === undefined) {
      show(span, undefined);
    } else if (field(span).type === "checkbox") {
      field(span).indeterminate = true;
    } else {
      field(span).value = "";
    }
    edited(span, before !== undefined);
  } else if (clicked.matches("#show-sources")) {
    const on = clicked.getAttribute("aria-pressed") !== "true";
    clicked.setAttribute("aria-pressed", String(on));
    clicked.textContent = on ? "Hide sources" : "Show sources";
    for (const list of $$("#stages .layers")) list.hidden = !on;
  } else if (clicked.matches("button[data-show-sources]")) {
    const on = clicked.getAttribute("aria-pressed") !== "true";
    clicked.setAttribute("aria-pressed", String(on));
    clicked.textContent = on ? "Hide sources" : "Show sources";
    $(".mc-stages-table").classList.toggle("sources", on);
  } else if (clicked.matches("#show-pending")) {
    clicked.setAttribute("aria-expanded", String(clicked.getAttribute("aria-expanded") !== "true"));
    render();
  } else if (clicked.matches("button[data-event]")) {
    const span = listField("notifications.events");
    const name = clicked.dataset.event;
    const held = eventsInEffect();
    const next = held.includes(name) ? held.filter((one) => one !== name) : held.concat(name);
    writeList(span, next);
    // The file "Saves to" names already says this, so nothing is pending.
    if (eventsInEffect().join() !== next.join()) {
      $("#status").textContent = "not changed: another file sets the list in effect; choose that file in Saves to";
    }
  } else if (clicked.matches("button[data-choose-profile]")) {
    const select = $('.edit[data-path="agents.profile"] select');
    if (!select || select.disabled) {
      $("#status").textContent = "no agents.profile control on this page";
      return;
    }
    offer(select, clicked.dataset.chooseProfile);
    select.value = clicked.dataset.chooseProfile;
    edited(select.parentElement);
    for (const card of $$(".pcard, .mc-profile")) {
      card.classList.toggle("chosen", card.dataset.profile === select.value);
    }
    for (const card of $$(".mc-profile")) {
      const button = $("button[data-choose-profile]", card);
      if (button) button.textContent = card.dataset.profile === select.value ? "\u2713 In use here" : "Use here";
    }
  } else if (clicked.matches("button[data-stage-switch]")) {
    const input = stageInput(clicked);
    if (!input || input.disabled) {
      $("#status").textContent = "the " + clicked.dataset.stageSwitch + " stage cannot be changed on this page";
      return;
    }
    input.checked = !input.checked;
    input.dispatchEvent(new Event("change", { bubbles: true }));
    syncStageSwitches();
  } else if (clicked.matches("button[data-op]")) {
    profileOp(clicked);
  } else if (clicked.matches(".add button")) {
    addKey(clicked.parentElement);
  } else if (clicked.matches("button[data-pick]")) {
    for (const node of $$("[data-target]")) node.hidden = node.dataset.target !== clicked.dataset.pick;
    for (const button of $$("button[data-pick]")) button.classList.toggle("on", button === clicked);
  }
});
if ($("#save")) {
  $("#save").addEventListener("click", save);
  $("#discard").addEventListener("click", () => {
    sessionStorage.removeItem(STORE);
    location.reload();
  });
}
projectActions();
const savesTo = $("#saves-to");
if (savesTo) {
  savesTo.addEventListener("change", () => {
    const to = profileTarget();
    for (const line of $$("[data-to-file]")) line.textContent = files[to.file] ? files[to.file].path : "";
  });
}
if (raw) editor();

// The resolved-values filter hides the rows whose key does not match.
const resolvedFilter = $('input[data-filter="resolved"]');
if (resolvedFilter) resolvedFilter.addEventListener("input", () => {
  const query = resolvedFilter.value.trim().toLowerCase();
  for (const row of $$("#resolved-values tr")) {
    row.hidden = !!query && !(row.dataset.resolvedKey || "").toLowerCase().includes(query);
  }
});

const saved = sessionStorage.getItem("talos-saved");
if (saved) {
  sessionStorage.removeItem("talos-saved");
  const result = JSON.parse(saved);
  report(result);
  $("#status").textContent = "saved: " + result.saved.map((s) => s.file).join(", ");
} else if ($("#save")) {
  stale();
}
recheck(0);
render();
"""

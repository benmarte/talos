"""talos_settings_js.py -- the settings page's script (#1147), served as /app.js
(the page's Content-Security-Policy allows no inline script).

It holds the page's one draft, lists it under "Pending changes" and POSTs it to
/save. It also drives the project picker's search and the Projects page's add,
remove and link (#1148). Config text only ever reaches the page through
textContent.
"""

APP_JS = r"""
"use strict";
const files = JSON.parse(document.body.dataset.files);
const gates = document.body.dataset.gates.split(" ");
const draft = new Map();
const NAME = /^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$/;
const $ = (selector, root = document) => root.querySelector(selector);
const $$ = (selector, root = document) => Array.from(root.querySelectorAll(selector));
const field = (span) => $("input, textarea, select", span);
const peers = (span) => $$(".edit").filter(
  (s) => s.dataset.file === span.dataset.file && s.dataset.path === span.dataset.path);
const old = (span) => "old" in span.dataset ? JSON.parse(span.dataset.old) : undefined;
const shown = (value) => value === undefined ? "(unset)" : JSON.stringify(value);

function element(tag, text, kind) {
  const node = document.createElement(tag);
  node.textContent = text;
  if (kind) node.className = kind;
  return node;
}

// A reload may restore typed values: every field starts from what was served.
function reset(input) {
  if (input.tagName === "SELECT") {
    for (const option of input.options) option.selected = option.defaultSelected;
  } else if (input.type === "checkbox") {
    input.checked = input.defaultChecked;
    input.indeterminate = old(input.parentElement) === undefined;
  } else {
    input.value = input.defaultValue;
  }
}

const state = (input) => input.type === "checkbox" ? String(input.checked) + input.indeterminate : input.value;

// The value a field holds: null clears; undefined is not a value yet.
function read(span) {
  const input = field(span);
  const kind = span.dataset.type;
  if (kind === "bool") return input.indeterminate ? null : input.checked;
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

function record(id, entry) {
  draft.delete(id);
  if (entry) draft.set(id, entry);
  render();
}

function change(file, key, value, before) {
  const edit = value === null ? { op: "clear", key } : { op: "set", key, value };
  return { file, key, change: edit, before: shown(before), after: value === null ? "(removed)" : shown(value) };
}

function edited(span, cleared) {
  const input = field(span);
  const value = cleared ? null : read(span);
  const same = !cleared && state(input) === span.initial;
  const nothing = value === null && old(span) === undefined;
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
  const id = span.dataset.file + "\n" + span.dataset.path;
  record(id, same || nothing || value === undefined
    ? null : change(span.dataset.file, span.dataset.path, value, old(span)));
  if (span.dataset.path === "agents.profile") deletable(input.value);
}

// Delete is refused for the active profile: follow the draft's choice.
function deletable(active) {
  for (const button of $$('button[data-op="delete_profile"]')) {
    button.disabled = button.parentElement.dataset.name === active;
  }
}

function render() {
  if (!$("#save")) return;  // the Projects page edits no key
  const count = draft.size;
  $("#save").textContent = "Save · " + count + (count === 1 ? " change" : " changes");
  $("#save").disabled = !count || !!$(".invalid");
  $("#discard").disabled = !count && !$(".invalid");
  $("#pending").hidden = !count;
  const gated = (entry) => gates.includes(entry.key) ? 0 : 1;
  const items = Array.from(draft.values()).sort((a, b) => gated(a) - gated(b)).map((entry) => {
    const item = document.createElement("li");
    if (!gated(entry)) item.append(element("span", "gate", "gate"));
    item.append(element("code", entry.key + ": " + entry.before + " → " + entry.after));
    item.append(element("small", files[entry.file].path));
    return item;
  });
  $("#pending ul").replaceChildren(...items);
}

function profileOp(button) {
  const op = button.dataset.op;
  const holder = button.parentElement;
  const select = $('.edit[data-path="agents.profile"] select');
  const input = $("input", holder);
  if (op === "activate") {
    select.value = holder.dataset.name;
    edited(select.parentElement);
    return;
  }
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
    if (!Array.from(select.options).some((o) => o.value === name)) select.add(new Option(name, name));
    input.value = "";
  }
  $("#status").textContent = "";
  record("global\nprofile " + op + " " + entry.name,
    { file: "global", key: "agents.profiles." + entry.name, change: entry,
      before: op === "delete_profile" ? "(profile)" : "(unset)", after });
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
  $("#status").textContent = "";
  const key = holder.dataset.prefix + name;
  record(holder.dataset.file + "\n" + key, change(holder.dataset.file, key, value, undefined));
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
  let listed;
  try {
    listed = await (await fetch("/picker?q=" + encodeURIComponent(query))).json();
  } catch (error) {
    $("#pick-title").textContent = "no answer from the settings server";
    return;
  }
  if (input.value !== query) return;  // a later keystroke answers
  $("#pick-title").textContent = listed.title;
  $("#pick-list").replaceChildren(...listed.projects.map(pickRow));
}

// POSTs a change of the Projects page; shows why in `where` when it is refused.
async function send(path, body, where) {
  let result;
  try {
    const response = await fetch(path, {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
    result = await response.json();
  } catch (error) {
    where.textContent = "no answer from the settings server";
    return null;
  }
  if (result.ok) return result;
  where.textContent = result.errors.map((e) => e.message).join("; ");
  return null;
}

function projectActions() {
  const input = $("#pick-search");
  input.value = "";
  input.addEventListener("input", () => search(input));
  const filters = $("#filters");
  if (!filters) return;
  for (const select of $$("select", filters)) select.addEventListener("change", () => filters.submit());
  $("#add").addEventListener("submit", async (event) => {
    event.preventDefault();
    const form = event.target;
    const path = $("input", form).value.trim();
    if (await send("/projects/add", { path }, $(".error", form))) location.assign("/projects");
  });
  document.addEventListener("click", async (event) => {
    const { forget, link } = event.target.dataset;
    if (forget !== undefined) {
      if (await send("/projects/forget", { slug: forget }, $("#status"))) location.reload();
    } else if (link !== undefined) {
      const slug = $("select", event.target.parentElement).value;
      const result = await send("/projects/link", { slug, file: link }, $("#status"));
      if (result) location.assign(result.url);
    }
  });
}

function note(entry, kind) {
  $("#messages").append(element("li", entry.message, kind));
  if (!entry.key) return;
  for (const span of $$(".edit").filter((s) => s.dataset.path === entry.key)) {
    span.after(element("small", entry.message, "note " + kind));
  }
}

function report(result) {
  $("#messages").replaceChildren();
  for (const stale of $$(".note")) stale.remove();
  for (const entry of result.errors || []) note(entry, "error");
  for (const entry of result.warnings || []) note(entry, "warning");
}

async function save() {
  const byFile = new Map();
  for (const entry of draft.values()) {
    if (!byFile.has(entry.file)) byFile.set(entry.file, []);
    byFile.get(entry.file).push(entry.change);
  }
  const body = { files: Array.from(byFile,
    ([file, changes]) => ({ file, path: files[file].path, sha256: files[file].sha256, changes })) };
  if (document.body.dataset.project) body.project = document.body.dataset.project;
  $("#save").disabled = true;
  let result;
  try {
    const response = await fetch("/save", {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
    result = await response.json();
  } catch (error) {
    $("#status").textContent = "not saved: no answer from the settings server";
    render();
    return;
  }
  if (result.ok) {
    sessionStorage.setItem("talos-saved", JSON.stringify(result));
    location.reload();
    return;
  }
  report(result);
  $("#status").textContent = /^(run-|other-file)/.test(result.reason) ? result.errors[0].message
    : result.reason === "changed-on-disk" ? "changed on disk, reload" : "not saved: " + result.reason;
  render();
}

for (const span of $$(".edit")) {
  const input = field(span);
  reset(input);
  span.initial = state(input);
  input.addEventListener(input.type === "checkbox" || input.tagName === "SELECT" ? "change" : "input",
    () => edited(span));
}

document.addEventListener("click", (event) => {
  const target = event.target;
  if (target.matches(".edit .clear")) {
    const span = target.parentElement;
    const input = field(span);
    if (old(span) === undefined) {
      reset(input);
    } else if (input.type === "checkbox") {
      input.indeterminate = true;
    } else {
      input.value = "";
    }
    edited(span, old(span) !== undefined);
  } else if (target.matches("button[data-op]")) {
    profileOp(target);
  } else if (target.matches(".add button")) {
    addKey(target.parentElement);
  } else if (target.matches("button[data-pick]")) {
    for (const node of $$("[data-target]")) node.hidden = node.dataset.target !== target.dataset.pick;
    for (const button of $$("button[data-pick]")) button.classList.toggle("on", button === target);
  } else if (target.matches("a[data-switch]") && draft.size) {
    event.preventDefault();  // a reload would drop the draft: switch the fields only
    for (const node of $$("[data-view]")) node.hidden = node.dataset.view !== target.dataset.switch;
    for (const link of $$("a[data-switch]")) link.classList.toggle("on", link === target);
  }
});
if ($("#save")) {
  $("#save").addEventListener("click", save);
  $("#discard").addEventListener("click", () => location.reload());
}
projectActions();

render();
const saved = sessionStorage.getItem("talos-saved");
if (saved) {
  sessionStorage.removeItem("talos-saved");
  const result = JSON.parse(saved);
  report(result);
  $("#status").textContent = "saved: " + result.saved.map((s) => s.file).join(", ");
}
"""

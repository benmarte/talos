"use strict";
// The page Users & access: accounts, and what everybody may see. Every rule is
// on the server; this only sends what was chosen.
(function () {
  const root = document.getElementById("tx-people");
  if (!root) return;
  const $ = (selector, from = root) => from.querySelector(selector);
  const all = (selector, from = root) => Array.from(from.querySelectorAll(selector));
  const error = $("#tx-problem"), add = $("#tx-add"), made = $("#tx-new-code");
  if (!add) return;

  async function send(path, body) {
    const controls = all("button, select, input").filter((one) => !one.disabled);
    for (const one of controls) one.disabled = true;
    const result = await window.talosAccess.change(path, body);
    for (const one of controls) one.disabled = false;
    error.textContent = result.ok ? "" : result.message;
    if (!result.ok && result.message) error.scrollIntoView({ block: "nearest" });
    return result;
  }

  // The code is after the #: a browser keeps that part to itself, so no server,
  // proxy or referrer has it.
  function link(result) {
    $("[data-name]", made).textContent = result.name;
    $("[data-link]", made).textContent = result.address + "#" + new URLSearchParams({ name: result.name, code: result.code });
    made.hidden = false;
    add.hidden = true;
    made.scrollIntoView({ block: "nearest" });
  }

  const chosen = (form) => ({ all: $('[name="all"]', form).checked, projects: all('[name="project"]:checked', form).map((one) => one.value) });

  function picks(form) {
    const every = $('[name="all"]', form);
    for (const one of all('[name="project"]', form)) one.disabled = every.checked;
  }
  for (const form of all("form")) if ($('[name="all"]', form)) picks(form);

  root.addEventListener("submit", async (event) => {
    event.preventDefault();
    const form = event.target;
    if (form === add) {
      const role = form.elements.role.value;
      const body = { name: form.elements.name.value, email: form.elements.email.value, role };
      const result = await send("/access/user/add", role === "admin" ? body : Object.assign(body, chosen(form)));
      picks(form);
      if (result.ok) { form.reset(); link(result); }
      return;
    }
    let result;
    const { id, slug, level } = form.dataset;
    if (form.dataset.form === "projects") result = await send("/access/user/projects", Object.assign({ id }, chosen(form)));
    else if (form.dataset.form === "email") result = await send("/access/user/email", { id, email: form.elements.email.value });
    else if (form.dataset.form === "name") result = await send("/access/project", { slug, level, label: form.elements.label.value });
    else return;
    if (result.ok) location.reload();
    else if (form.dataset.form === "projects") picks(form);
  });

  root.addEventListener("change", async (event) => {
    const field = event.target;
    if (field.name === "all") { picks(field.form); return; }
    if (field.form === add && field.name === "role") { $("[data-viewer]", add).hidden = field.value === "admin"; return; }
    const { act, id, slug, was, label } = field.dataset;
    let result;
    if (act === "role") {
      const role = field.value;
      if (role === "admin" && !window.confirm("An admin can change every setting and stop work on the machine. Make this person an admin?")) { field.value = was; return; }
      result = await send("/access/user/role", { id, role });
    } else if (act === "public") {
      if (field.checked && !window.confirm("Everybody with the address will see the shared projects without signing in. Turn the public page on?")) { field.checked = false; return; }
      result = await send("/access/public", { on: field.checked });
    } else if (act === "project") {
      const question = field.value === "stages" ? "Everybody will also see how many changes are in progress and how far they are. Share the stages?"
        : field.value === "summary" ? "Everybody will see this project's name, whether it is at work, and its merges. Share it?" : "";
      if (question && !window.confirm(question)) { field.value = was; return; }
      result = await send("/access/project", { slug, level: field.value, label });
    } else return;
    if (result.ok) location.reload();
    else if (field.type === "checkbox") field.checked = !field.checked;
    else field.value = was;
  });

  root.addEventListener("click", async (event) => {
    const button = event.target.closest("button[data-act]");
    if (!button) return;
    const { act, id, name } = button.dataset;
    let result;
    switch (act) {
      case "add":
        add.hidden = !add.hidden;
        button.setAttribute("aria-expanded", String(!add.hidden));
        if (!add.hidden) add.elements.name.focus();
        return;
      case "copy": {
        const text = $("[data-link]", made).textContent;
        try { await navigator.clipboard.writeText(text); button.textContent = "Copied"; } catch (problem) { window.getSelection().selectAllChildren($("[data-link]", made)); }
        return;
      }
      case "remove":
        if (!window.confirm("Delete " + name + "? The account, its passkeys and its sign-ins are gone.")) return;
        result = await send("/access/user/remove", { id });
        break;
      case "disable":
      case "enable":
        result = await send("/access/user/disable", { id, on: act === "disable" });
        break;
      case "signout":
        result = await send("/access/user/signout", { id });
        break;
      case "code":
        if (!window.confirm("Make a new link for " + name + "? Any password, code app and passkeys of this account stop working now.")) return;
        result = await send("/access/user/code", { id });
        if (result.ok) link(result);
        return;
      default:
        return;
    }
    if (result.ok) location.reload();
  });
})();

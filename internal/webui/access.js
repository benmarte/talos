"use strict";
// Sign-in, the one-time code and the own account. Every rule is on the server;
// this only sends what was typed and shows what comes back.
(function () {
  const $ = (selector, root = document) => root.querySelector(selector);
  const all = (selector, root = document) => Array.from(root.querySelectorAll(selector));
  const csrf = document.body.dataset.csrf || "";
  const passkeys = !!(window.PublicKeyCredential && navigator.credentials);

  const encode = (buffer) => btoa(String.fromCharCode(...new Uint8Array(buffer))).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  const decode = (text) => Uint8Array.from(atob(text.replace(/-/g, "+").replace(/_/g, "/")), (c) => c.charCodeAt(0));

  async function ask(path, body) {
    let answer;
    try {
      answer = await fetch(path, { method: "POST", headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf }, body: JSON.stringify(body || {}) });
    } catch (error) {
      return { ok: false, reason: "offline", message: "The dashboard does not answer. Try again in a moment." };
    }
    const data = await answer.json().catch(() => ({}));
    if (answer.ok) return Object.assign({ ok: true }, data);
    const said = data.errors && data.errors[0] && data.errors[0].message;
    let message = said ? said[0].toUpperCase() + said.slice(1) + "." : "That did not work. Reload the page and try again.";
    const wait = Number(answer.headers.get("Retry-After"));
    if (answer.status === 429 && wait) message = "Too many attempts. Try again in " + (wait < 90 ? wait + " seconds." : Math.ceil(wait / 60) + " minutes.");
    return { ok: false, reason: data.reason || "", message };
  }

  // A passkey's signature over a fresh question of the server.
  async function assert() {
    const asked = await ask("/signin/passkey/ask");
    if (!asked.ok) return asked;
    let made;
    try {
      made = await navigator.credentials.get({ publicKey: { challenge: decode(asked.challenge), rpId: asked.rp, userVerification: "required", timeout: 240000 } });
    } catch (error) {
      return { ok: false, reason: "cancelled", message: "No passkey was used." };
    }
    const r = made.response;
    return { ok: true, body: { id: made.id, client: encode(r.clientDataJSON), data: encode(r.authenticatorData), signature: encode(r.signature), user: r.userHandle ? encode(r.userHandle) : "" } };
  }

  // Some changes need the person again, not only a browser that is signed in.
  function confirm() {
    return new Promise((resolve) => {
      const dialog = document.createElement("dialog");
      dialog.className = "tx-dialog";
      dialog.innerHTML = '<form class="tx-card tx-form" method="dialog"><h1>Confirm that it is you</h1>'
        + '<p class="tx-lead">This change needs your password or a passkey again.</p>'
        + '<button type="button" class="btn" data-key hidden>Use a passkey</button>'
        + '<label>Password<input type="password" name="password" autocomplete="current-password"></label>'
        + '<label>Code, if you use an authenticator app<input class="tx-code" name="code" inputmode="numeric" autocomplete="one-time-code"></label>'
        + '<p class="tx-error" role="alert"></p><div class="tx-do"><button type="button" class="btn" data-cancel>Cancel</button><button class="btn primary">Confirm</button></div></form>';
      document.body.append(dialog);
      const form = $("form", dialog), error = $(".tx-error", dialog);
      const end = (yes) => { dialog.close(); dialog.remove(); resolve(yes); };
      const finish = (result) => { if (result.ok) end(true); else error.textContent = result.message; };
      dialog.addEventListener("cancel", (event) => { event.preventDefault(); end(false); });
      $("[data-cancel]", dialog).addEventListener("click", () => end(false));
      const key = $("[data-key]", dialog);
      key.hidden = !passkeys;
      key.addEventListener("click", async () => {
        const made = await assert();
        finish(made.ok ? await ask("/account/confirm/passkey", made.body) : made);
      });
      form.addEventListener("submit", async (event) => {
        event.preventDefault();
        finish(await ask("/account/confirm", { password: form.password.value, code: form.code.value }));
      });
      dialog.showModal();
      form.password.focus();
    });
  }

  async function change(path, body) {
    const first = await ask(path, body);
    if (first.ok || first.reason !== "confirm") return first;
    return await confirm() ? ask(path, body) : { ok: false, reason: "cancelled", message: "" };
  }
  window.talosAccess = { change };

  const show = (el, result) => { if (el) el.textContent = result.ok ? "" : result.message; return result.ok; };
  async function busy(form, work) {
    const buttons = all("button", form).filter((one) => !one.disabled);
    for (const one of buttons) one.disabled = true;
    try { return await work(); } finally { for (const one of buttons) one.disabled = false; }
  }

  function forward() {
    let next = new URLSearchParams(location.search).get("next") || "/";
    try { if (new URL(next, location.origin).origin !== location.origin || !/^\/(?![\/\\])/.test(next)) next = "/"; } catch (error) { next = "/"; }
    location.replace(next);
  }

  const signin = $("#tx-signin");
  if (signin) {
    const error = $(".tx-error", signin), password = $("#tx-password"), code = $("#tx-code"), key = $("#tx-passkey");
    let ticket = "";
    if (passkeys) for (const el of all("[data-passkey]", signin)) el.hidden = false;
    key.addEventListener("click", () => busy(signin, async () => {
      const made = await assert();
      if (show(error, made) && show(error, await ask("/signin/passkey", made.body))) forward();
    }));
    password.addEventListener("submit", (event) => {
      event.preventDefault();
      const body = { name: password.name.value, password: password.password.value };
      busy(signin, async () => {
        const result = await ask("/signin/password", body);
        if (!show(error, result)) { password.password.select(); return; }
        if (!result.ticket) { forward(); return; }
        ticket = result.ticket;
        password.password.value = "";
        for (const el of all("[data-first]", signin)) el.hidden = true;
        code.hidden = false;
        code.code.focus();
      });
    });
    code.addEventListener("submit", (event) => {
      event.preventDefault();
      busy(signin, async () => { if (show(error, await ask("/signin/code", { ticket, code: code.code.value }))) forward(); });
    });
  }

  const enroll = $("#tx-enroll");
  if (enroll) {
    // The part after # stays in the browser: no server or proxy writes it down.
    const given = new URLSearchParams(location.hash.slice(1));
    if (given.get("name")) enroll.name.value = given.get("name");
    if (given.get("code")) enroll.code.value = given.get("code");
    if (location.hash) history.replaceState(null, "", location.pathname);
    enroll.addEventListener("submit", (event) => {
      event.preventDefault();
      const error = $(".tx-error", enroll);
      if (enroll.password.value !== enroll.again.value) { error.textContent = "The two passwords are not the same."; return; }
      busy(enroll, async () => {
        if (show(error, await ask("/signin/enroll", { name: enroll.name.value, code: enroll.code.value, password: enroll.password.value }))) location.replace("/account");
      });
    });
  }

  const account = $("#tx-account");
  if (!account) return;
  const act = (el, path, body) => busy(el, async () => {
    const result = await change(path, body);
    show($(".tx-error", el), result);
    return result;
  });
  const password = $("#tx-new-password");
  password.addEventListener("submit", async (event) => {
    event.preventDefault();
    if (password.password.value !== password.again.value) { $(".tx-error", password).textContent = "The two passwords are not the same."; return; }
    if ((await act(password, "/account/password", { password: password.password.value })).ok) location.reload();
  });
  account.addEventListener("click", async (event) => {
    const button = event.target.closest("button[data-act]");
    if (!button) return;
    const panel = button.closest(".tx-panel");
    switch (button.dataset.act) {
      case "totp-off":
        if (window.confirm("Turn off the code? Your password alone will sign you in.") && (await act(panel, "/account/totp/off")).ok) location.reload();
        break;
      case "signout-others":
        if ((await act(panel, "/account/signout-others")).ok) location.reload();
        break;
      case "passkey-drop":
        if (window.confirm("Remove this passkey?") && (await act(panel, "/account/passkey/drop", { id: button.dataset.id })).ok) location.reload();
        break;
      case "totp-new": {
        const made = await act(panel, "/account/totp/new");
        if (!made.ok) return;
        const form = $("#tx-totp");
        $("[data-secret]", form).textContent = made.secret.replace(/(.{4})/g, "$1 ").trim();
        $("[data-link]", form).href = made.link;
        form.dataset.key = made.secret;
        form.hidden = false;
        button.hidden = true;
        form.code.focus();
        break;
      }
      case "passkey-new": {
        const asked = await act(panel, "/account/passkey/new");
        if (!asked.ok) return;
        const error = $(".tx-error", panel);
        let made;
        try {
          made = await navigator.credentials.create({ publicKey: {
            challenge: decode(asked.challenge), rp: { id: asked.rp, name: "Talos" },
            user: { id: decode(asked.user), name: asked.name, displayName: asked.name },
            pubKeyCredParams: [-7, -8, -257].map((alg) => ({ type: "public-key", alg })),
            excludeCredentials: asked.known.map((id) => ({ type: "public-key", id: decode(id) })),
            authenticatorSelection: { residentKey: "required", requireResidentKey: true, userVerification: "required" }, attestation: "none", timeout: 240000,
          } });
        } catch (problem) {
          error.textContent = problem.name === "InvalidStateError" ? "This device already has a passkey for you." : "No passkey was made.";
          return;
        }
        const name = window.prompt("Name this passkey, for example the device it is on:", "Passkey") || "Passkey";
        if ((await act(panel, "/account/passkey/add", { id: made.id, client: encode(made.response.clientDataJSON), attested: encode(made.response.attestationObject), name })).ok) location.reload();
      }
    }
  });
  const totp = $("#tx-totp");
  if (totp) totp.addEventListener("submit", async (event) => {
    event.preventDefault();
    const result = await act(totp, "/account/totp/on", { secret: totp.dataset.key, code: totp.code.value });
    if (!result.ok) return;
    totp.hidden = true;
    const list = $("#tx-codes ul");
    for (const one of result.codes) { const li = document.createElement("li"); li.textContent = one; list.append(li); }
    $("#tx-codes").hidden = false;
  });
  if (!passkeys) for (const el of all('[data-act="passkey-new"]')) { el.disabled = true; el.title = "This browser has no passkeys"; }
})();

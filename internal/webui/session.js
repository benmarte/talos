"use strict";
// Every page of somebody who signed in has this. The page was made for one sign-in, named by a mark in
// data-as. When the server says that this sign-in is over, or that the browser now has another one, what the
// page shows is taken away at once and the page loads again: it becomes the sign-in, the public page or the
// other person's page. Only a server that gives no answer at all leaves the page as it is.
(function () {
  const mine = document.body.dataset.as;
  if (!mine) return;
  const EVERY = 5000;
  const HIDDEN = 60000;  // a hidden tab asks too, but seldom
  const FRESH = 2000;    // an answer this new is good enough to show the page again
  const root = document.documentElement;
  let said = Date.now(), asking = null, timer, left = false;

  function leave() {
    if (left) return;
    left = true;
    clearTimeout(timer);
    const words = document.createElement("p");
    words.setAttribute("role", "status");
    words.style.padding = "32px";
    words.textContent = "This sign-in is over.";
    document.body.replaceChildren(words);
    document.title = "Talos";
    delete root.dataset.asking;
    location.reload();
  }

  // Refused, or sent elsewhere to sign in: an answer, not an outage.
  const over = (answer) => answer.type === "opaqueredirect" || answer.status === 401 || answer.status === 403;

  async function ask() {
    try {
      const answer = await fetch("/session", { cache: "no-store", redirect: "manual", signal: AbortSignal.timeout(10000) });
      if (over(answer) || answer.ok && (await answer.json()).as !== mine) leave();
      else if (answer.ok) said = Date.now();
    } catch (error) { /* no answer */ }
  }
  const check = () => asking || (asking = left ? Promise.resolve() : ask().finally(() => { asking = null; }));

  function next() {
    clearTimeout(timer);
    if (!left) timer = setTimeout(() => check().then(next), document.hidden ? HIDDEN : EVERY);
  }

  // A tab is covered while nobody looks at it, so that it cannot come back with what a sign-out has closed.
  const cover = () => { root.dataset.asking = "1"; };
  async function show() {
    if (Date.now() - said > FRESH) {
      if (asking) await asking;  // that question may be older than the return
      await check();
    }
    if (!left && !document.hidden) delete root.dataset.asking;
    next();
  }
  document.addEventListener("visibilitychange", () => { if (document.hidden) { cover(); next(); } else show(); });
  window.addEventListener("pagehide", cover);
  window.addEventListener("pageshow", (event) => { if (event.persisted) { said = 0; show(); } });
  window.talosSession = { check, leave, over };
  if (document.hidden) cover();
  next();
})();

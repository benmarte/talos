async ({ page: given, prepare = async () => {} }, options = {}) => {
  // #1725: Stop lane / Stop now on two synthetic lanes of the local Fleet, in a real Chromium.
  //
  // One async function expression, like tests/go_auth_browser.js, for a runner that evaluates it. `options` is the
  // views.json of TestInspectLanesStop (internal/dashboard/lanestop1725_test.go):
  //   local    the one loopback address of the fixture (the only address this opens)
  //   link     the private link that opens the local editor
  //   control  the fixture's folder. The checker creates start-<name> (a new run for that lane; the fixture answers
  //            with started-<name>) and end-<name> (the fixture gives the lane's current run a Stop now and waits for
  //            its driver; it answers with ended-<name>)
  //   issues   {a, b, ci, stale, one, two}: the issue of each synthetic lane; a and b are required, the rest are
  //            optional and their phases are skipped without them. ci waits for CI, stale is ended and reused by its
  //            phase, one and two have the same issue number in two projects
  //   slugs    {one, two}: the repository of those two lanes (acme/one, acme/two); a, b, ci and stale are acme/widget
  //   board    optional: the project board page of acme/widget (the board phase is skipped without it)
  //   shots    an existing private directory for PNG files; without it, no picture is taken
  // Phases, in order: graceful (Stop lane on A), now-a (Stop now on A while that is pending), now-b (Stop now on B),
  // recover (a new run for A), cancel (dismiss both confirms on `two`: no request, no change), same-issue (Stop now on
  // `one` leaves `two` live), repeated (a double click on `two` is one dialog, one request, and survives a reload),
  // ci-wait (Stop lane on the CI-waiting lane ends it promptly), stale (the run ends and a new run takes the lane while
  // the confirm is open: the press is refused with 409 and the new run keeps running).
  // Then two phases that run after those (skipped without their lanes):
  //   keyboard  on the live lane `stale` (else A): with real key presses only (Tab, Shift+Tab, Enter, Space, no click),
  //             reach the Stop menu, open it, reach Stop lane and Stop now, cancel each confirm (no request, focus back on
  //             a Stop control of that card), then Enter on Stop lane sends exactly one request and Space on Stop now one
  //             more. A native confirm() is not a page element: its answer is the page's 'dialog' event, and focus inside
  //             it cannot be read; what is checked is that the key opened it, naming repository, issue, stage and run.
  //   board     needs options.board (the project board page, /maps/acme/widget) and a live A: the board carries the same
  //             Stop controls and the same confirm text as Fleet, Cancel sends nothing, Stop lane sends one request to the
  //             same /stop-lane scoped to the run id, and the board, a reload of it and Fleet all say Stop requested; then
  //             Stop now on the board ends the run and both views drop its live card.
  // Returns {ok, passed, failed, skipped, shots, ran}: plain JSON with no key or link.
  const out = { ok: false, passed: 0, failed: [], skipped: [], shots: [], ran: [] };
  const { local, control, link } = options;
  const A = options.issues && options.issues.a, B = options.issues && options.issues.b;
  if (!/^http:\/\/127\.0\.0\.1:\d+$/.test(local || '') || !String(link).startsWith(local + '/?t=') || !A || !B || !control) {
    throw new Error('that is not the fixture of TestInspectLanesStop');
  }
  const hidden = [/[?&]t=([^&]+)/.exec(link)[1]];
  const clean = (value) => {
    let text = typeof value === 'string' ? value : JSON.stringify(value) ?? String(value);
    for (const one of hidden) text = text.split(one).join('[hidden]');
    return text.replace(/\b[a-f0-9]{32,}\b/g, '[id]').slice(0, 400);
  };
  const expect = (id, ok, detail) => {
    if (ok) out.passed += 1;
    else out.failed.push(clean(detail === undefined ? id : `${id}: ${clean(detail)}`));
    return !!ok;
  };
  const fs = require('fs'), path = require('path');
  const errors = [], asked = [];
  const page = given;
  await prepare(page);
  await page.setViewport({ width: 1440, height: 1000 });
  // What a person answers to the confirm, and what happens while it is open (the stale phase uses that).
  let answer = true, whileAsking = null;
  const posts = [], answers = [];
  page.on('dialog', async (dialog) => {
    asked.push(dialog.message());
    if (whileAsking) { const hook = whileAsking; whileAsking = null; await hook().catch((error) => errors.push(String(error))); }
    await (answer ? dialog.accept() : dialog.dismiss()).catch(() => {});
  });
  page.on('request', (request) => { if (request.method() === 'POST' && /\/stop-lane$/.test(request.url())) posts.push(1); });
  const bodies = [];  // {url, body} of each POST to /stop-lane, to prove what the request is scoped to
  page.on('request', (request) => { if (request.method() === 'POST' && /\/stop-lane$/.test(request.url())) bodies.push({ url: request.url(), body: request.postData() || '' }); });
  page.on('response', (response) => { if (response.request().method() === 'POST' && /\/stop-lane$/.test(response.url())) answers.push(response.status()); });
  page.on('pageerror', (error) => errors.push(String(error)));
  page.on('console', (message) => { if (message.type() === 'error' && !/Failed to load resource/.test(message.text())) errors.push(message.text()); });
  const sleep = (ms) => new Promise((done) => setTimeout(done, ms));
  async function read(look, ...args) {
    for (let tries = 0; ; tries += 1) {
      try { return await page.evaluate(look, ...args); } catch (error) {
        if (tries > 30 || !/context|navigat|detached|Cannot find/i.test(String(error))) throw error;
        await sleep(100);
      }
    }
  }
  async function until(what, look, args = [], wait = 20000) {
    const end = Date.now() + wait;
    for (;;) {
      const found = await read(look, ...args);
      if (found) return found;
      if (Date.now() > end) throw new Error(`waited for ${what}`);
      await sleep(100);
    }
  }
  // The live card of one issue: its run, whether its Stop menu is there and which buttons it holds.
  // `repo` tells apart two projects that have the same issue number: the card label starts "<repo> #<issue>".
  const card = (issue, repo = '') => read((n, r) => {
    const el = [...document.querySelectorAll(`article.mc-lane[data-issue="${n}"][data-run]`)].find((c) => !r || (c.dataset.label || '').startsWith(`${r} #`));
    if (!el) return null;
    const buttons = [...el.querySelectorAll('button[data-stop]')].map((b) => b.dataset.stop + (b.disabled ? ':disabled' : ''));
    const status = el.querySelector('[role="status"]');
    return { run: el.dataset.run, buttons, status: status ? status.textContent.trim() : '', label: el.dataset.label, busy: !!el.dataset.busy, text: el.textContent };
  }, issue, repo);
  const shot = async (name) => {
    if (!options.shots) return;
    const file = `${options.shots}/lanes-stop-${name}.png`;
    await page.screenshot({ path: file, fullPage: true });
    out.shots.push(file);
  };
  // Open the card's Stop menu and press one of its buttons the way a person does.
  async function press(issue, mode, repo = '') {
    await until(`the ${mode} button of #${issue}`, (n, m, r) => [...document.querySelectorAll(`article.mc-lane[data-issue="${n}"][data-run]`)].some((c) => (!r || (c.dataset.label || '').startsWith(`${r} #`)) && !!c.querySelector(`button[data-stop="${m}"]:not(:disabled)`)), [issue, mode, repo]);
    // A person scrolls to the card first: the mouse cannot press what is below the fold.
    const box = await read((n, m, rp) => {
      const el = [...document.querySelectorAll(`article.mc-lane[data-issue="${n}"][data-run]`)].find((c) => !rp || (c.dataset.label || '').startsWith(`${rp} #`));
      const d = el.querySelector('details.mc-stop');
      if (d) d.open = true;
      const button = el.querySelector(`button[data-stop="${m}"]`);
      button.scrollIntoView({ block: 'center', inline: 'center' });
      const r = button.getBoundingClientRect();
      return { x: r.x + r.width / 2, y: r.y + r.height / 2, w: r.width, h: r.height };
    }, issue, mode, repo);
    expect(`the ${mode} button of #${issue} is visible`, box.w > 0 && box.h > 0, box);
    const before = asked.length;
    await page.mouse.click(box.x, box.y);
    const end = Date.now() + 5000;
    while (asked.length === before && Date.now() < end) await sleep(50);
    return asked[before] || '';
  }
  const has = (c, mode) => !!c && c.buttons.some((b) => b === mode);
  // A phase for lanes that this fixture does not have is skipped, and says so.
  const skip = (phase, ...names) => {
    const have = names.every((n) => options.issues[n] && (!['one', 'two'].includes(n) || (options.slugs && options.slugs[n])));
    if (!have) out.skipped.push(phase);
    return !have;
  };
  // Ask the fixture to end ('end') or restart ('start') the run of a named lane; true when it answered.
  const fixture = async (verb, name, wait = 30000) => {
    fs.writeFileSync(path.join(control, `${verb}-${name}`), '');
    const done = path.join(control, `${verb === 'start' ? 'started' : 'ended'}-${name}`);
    const end = Date.now() + wait;
    while (!fs.existsSync(done) && Date.now() < end) await sleep(100);
    const answered = fs.existsSync(done);
    fs.rmSync(done, { force: true });
    return answered;
  };

  // The private link opens the local editor.
  await page.goto(link, { waitUntil: 'load', timeout: 20000 });
  await until('the Fleet with both lanes', (a, b) => !!document.querySelector(`article.mc-lane[data-issue="${a}"][data-run]`) && !!document.querySelector(`article.mc-lane[data-issue="${b}"][data-run]`) && !location.search, [A, B]);
  let a = await card(A), b = await card(B);
  const firstRunA = a && a.run;  // the run that the recover phase must not show again
  expect('A offers Stop lane and Stop now', has(a, 'graceful') && has(a, 'now'), a);
  expect('B offers Stop lane and Stop now', has(b, 'graceful') && has(b, 'now'), b);
  await shot('start');

  // Keyboard helpers: where the focus is now, and Tab from the top of the page until it reaches a card's Stop menu.
  const focused = () => read(() => {
    const e = document.activeElement, c = e && e.closest ? e.closest('article[data-run]') : null, d = e && e.closest ? e.closest('details') : null;
    return { tag: e ? e.tagName : '', stop: (e && e.dataset && e.dataset.stop) || '', run: c ? c.dataset.run : '', open: !!(d && d.open) };
  });
  async function tabToSummary(run) {
    await read(() => { if (document.activeElement && document.activeElement.blur) document.activeElement.blur(); window.scrollTo(0, 0); });
    for (let n = 0; n < 600; n += 1) {
      await page.keyboard.press('Tab');
      const at = await focused();
      if (at.tag === 'SUMMARY' && at.run === run) return n + 1;
    }
    return 0;
  }
  // Press a key on the focused control and wait for the confirm it opens (the dialog handler answers it). The press is
  // not awaited alone: a key that opens a native confirm returns only once that is answered.
  async function keyConfirm(key) {
    const before = asked.length;
    const sent = page.keyboard.press(key).catch((error) => errors.push(String(error)));
    const end = Date.now() + 5000;
    while (asked.length === before && Date.now() < end) await sleep(50);
    await sent;
    return asked[before] || '';
  }
  // Tab to the card's summary, open its menu with `open` (Enter or Space), then Tab to the named button.
  async function keyTo(run, mode, open) {
    const tabs = await tabToSummary(run);
    if (!tabs) return false;
    await page.keyboard.press(open);
    let at = await focused();
    if (!at.open) return false;
    for (let n = 0; n < 3 && at.stop !== mode; n += 1) { await page.keyboard.press('Tab'); at = await focused(); }
    return at.stop === mode && at.run === run;
  }

  const PHASES = {
    graceful: async () => {
      const question = await press(A, 'graceful');
      expect('Stop lane asks, naming repository, issue, stage and run', /Stop lane\?/.test(question) && question.includes(`acme/widget #${A} · Build · run `) && /· run [0-9a-f]{8}$/.test(question), question);
      await until('A to show the request', (n) => { const el = document.querySelector(`article.mc-lane[data-issue="${n}"][data-run]`); return !!el && /Stop requested/i.test(el.textContent) && !el.querySelector('button[data-stop="graceful"]'); }, [A]);
      a = await card(A);
      expect('A still offers Stop now while the graceful stop is pending', has(a, 'now'), a);
      expect('A lists no Stop lane again', !a.buttons.some((x) => x.startsWith('graceful')), a);
      b = await card(B);
      expect('B is untouched', has(b, 'graceful') && has(b, 'now') && !/Stop requested|Stopping/i.test(b.status), b);
      await shot('graceful-pending');
    },
    'now-a': async () => {
      const first = await card(A);
      const question = await press(A, 'now');
      expect('Stop now asks, naming repository and issue', /Stop now\?/.test(question) && question.includes(`acme/widget #${A} · `) && /· run [0-9a-f]{8}$/.test(question), question);
      await until('the live card of A to go away', (n) => !document.querySelector(`article.mc-lane[data-issue="${n}"][data-run]`), [A], 30000);
      b = await card(B);
      expect('B is still live with both buttons', has(b, 'graceful') && has(b, 'now'), b);
      expect('A had a run of its own', first && first.run && (!b || first.run !== b.run));
      const list = await read(async () => (await fetch('/api/runs', { cache: 'no-store' })).json());
      expect('/api/runs no longer lists A', Array.isArray(list) && !list.some((r) => r.id === first.run), list.length);
      await shot('a-stopped');
    },
    'now-b': async () => {
      const question = await press(B, 'now');
      expect('Stop now on B asks', /Stop now\?/.test(question) && question.includes(`acme/widget #${B}`), question);
      await until('the live card of B to go away', (n) => !document.querySelector(`article.mc-lane[data-issue="${n}"][data-run]`), [B], 30000);
      expect('A did not come back', !(await card(A)));
      await shot('b-stopped');
    },
    recover: async () => {
      fs.writeFileSync(path.join(control, 'start-a'), '');
      const end = Date.now() + 30000;
      while (!fs.existsSync(path.join(control, 'started-a')) && Date.now() < end) await sleep(100);
      expect('the fixture registered a new run for A', fs.existsSync(path.join(control, 'started-a')));
      fs.rmSync(path.join(control, 'started-a'), { force: true });
      await until('a live card for A again', (n) => !!document.querySelector(`article.mc-lane[data-issue="${n}"][data-run] button[data-stop="now"]`), [A], 30000);
      a = await card(A);
      expect('the recovered card has Stop lane and Stop now', has(a, 'graceful') && has(a, 'now'), a);
      expect('it is a new run', !!firstRunA && !!a.run && a.run !== firstRunA, a);
      expect('B stays away', !(await card(B)));
      await shot('recovered');
    },
    cancel: async () => {
      if (skip('cancel', 'two')) return;
      const U = options.issues.two, R = options.slugs.two;
      const before = await card(U, R), sent = posts.length;
      expect('there is a live card to cancel on', has(before, 'graceful') && has(before, 'now'), before);
      answer = false;  // the person presses Cancel on each confirm
      try {
        for (const mode of ['graceful', 'now']) {
          const question = await press(U, mode, R);
          expect(`the ${mode} confirm still names the project, issue and run`, /Stop (lane|now)\?/.test(question) && question.includes(`${R} #${U} · `) && /· run [0-9a-f]{8}$/.test(question), question);
        }
        await sleep(1500);  // time enough for a request that should not be sent
      } finally { answer = true; }
      const after = await card(U, R);
      expect('Cancel sent no request', posts.length === sent, posts.length - sent);
      expect('Cancel left the card as it was', !!after && after.run === before.run && has(after, 'graceful') && has(after, 'now') && !after.busy && !/Stop requested|Stopping|Requesting/.test(after.text), after);
      await shot('cancelled');
    },
    'same-issue': async () => {
      if (skip('same-issue', 'one', 'two')) return;
      const U = options.issues.one, R1 = options.slugs.one, R2 = options.slugs.two;
      expect('the two projects use the same issue number', options.issues.one === options.issues.two && R1 !== R2, [options.issues.one, options.issues.two]);
      const one = await card(U, R1), two = await card(U, R2);
      expect('both projects show a live card for that issue, with runs of their own', !!one && !!two && one.run !== two.run, [one, two]);
      if (!one || !two) return;
      const question = await press(U, 'now', R1);
      expect('the confirm names the project that was pressed, not the other', question.includes(`${R1} #${U} · `) && !question.includes(R2), question);
      await until('the live card of the first project to go away', (n, r) => ![...document.querySelectorAll(`article.mc-lane[data-issue="${n}"][data-run]`)].some((c) => (c.dataset.label || '').startsWith(`${r} #`)), [U, R1], 30000);
      const still = await card(U, R2);
      expect('the other project keeps its lane, run and both buttons', !!still && still.run === two.run && has(still, 'graceful') && has(still, 'now') && !/Stop requested|Stopping/.test(still.text), still);
      const list = await read(async () => (await fetch('/api/runs', { cache: 'no-store' })).json());
      expect('/api/runs lists the other project\'s run and not the stopped one', Array.isArray(list) && list.some((r) => r.id === two.run) && !list.some((r) => r.id === one.run), list.length);
      await shot('same-issue');
    },
    repeated: async () => {
      if (skip('repeated', 'two')) return;
      const U = options.issues.two, R = options.slugs.two;
      const sent = posts.length, dialogs = asked.length, answered = answers.length;
      await press(U, 'graceful', R);  // the one real click
      // Clicks that come at once, on the button the page has just disabled or replaced.
      await read((n, r) => {
        const el = [...document.querySelectorAll(`article.mc-lane[data-issue="${n}"][data-run]`)].find((c) => (c.dataset.label || '').startsWith(`${r} #`));
        const b = el && el.querySelector('button[data-stop="graceful"]');
        if (b) { b.click(); b.click(); }
      }, U, R);
      await until('the card to show the request', (n, r) => [...document.querySelectorAll(`article.mc-lane[data-issue="${n}"][data-run]`)].some((c) => (c.dataset.label || '').startsWith(`${r} #`) && /Stop requested/.test(c.textContent)), [U, R], 15000);
      await sleep(1000);
      expect('repeated clicks sent one request', posts.length === sent + 1, posts.length - sent);
      expect('repeated clicks asked once', asked.length === dialogs + 1, asked.length - dialogs);
      expect('the request was accepted', answers[answered] === 202 && answers.length === answered + 1, answers.slice(answered));
      let c = await card(U, R);
      // Until the next live update the page keeps the pressed button, disabled (live.js); the reload below checks it is gone.
      expect('the card says Stop requested once and offers no second Stop lane', !!c && (c.text.match(/Stop requested/g) || []).length === 1 && !c.buttons.includes('graceful'), c);
      expect('Stop now is still there to hurry it', has(c, 'now'), c);
      await page.reload({ waitUntil: 'load', timeout: 20000 });
      await until('the card after a reload', (n, r) => [...document.querySelectorAll(`article.mc-lane[data-issue="${n}"][data-run]`)].some((el) => (el.dataset.label || '').startsWith(`${r} #`)), [U, R], 20000);
      c = await card(U, R);
      expect('a reload keeps the pending request and sends nothing', /Stop requested/.test(c.text) && !c.buttons.some((x) => x.startsWith('graceful')) && posts.length === sent + 1, c);
      await shot('repeated');
    },
    'ci-wait': async () => {
      if (skip('ci-wait', 'ci')) return;
      const C = options.issues.ci;
      const c = await card(C);
      expect('the lane that waits for CI says so and offers both buttons', !!c && /Waiting for CI/.test(c.text) && has(c, 'graceful') && has(c, 'now'), c);
      if (!c) return;
      const started = Date.now(), answered = answers.length;
      const question = await press(C, 'graceful');
      expect('Stop lane on the waiting lane asks, naming repository and issue', /Stop lane\?/.test(question) && question.includes(`acme/widget #${C} · `), question);
      await until('the waiting lane to end', (n) => !document.querySelector(`article.mc-lane[data-issue="${n}"][data-run]`), [C], 15000);
      expect('the wait ended promptly, not when the fixture\'s long wait would', Date.now() - started < 15000, Date.now() - started);
      expect('the request was accepted', answers[answered] === 202, answers.slice(answered));
      const list = await read(async () => (await fetch('/api/runs', { cache: 'no-store' })).json());
      expect('/api/runs no longer lists the waiting run', Array.isArray(list) && !list.some((r) => r.id === c.run), list.length);
      const text = await read(() => document.body.textContent);
      expect('a stop at a wait is not reported as a problem', !/Stop not confirmed|Ended without a result/.test(text));
      expect('the other lanes stay live', !options.issues.two || !!(await card(options.issues.two, options.slugs.two)));
      await shot('ci-stopped');
    },
    stale: async () => {
      if (skip('stale', 'stale')) return;
      const S = options.issues.stale;
      const old = await card(S);
      expect('the lane is live with both buttons', has(old, 'graceful') && has(old, 'now'), old);
      if (!old) return;
      const sent = posts.length, answered = answers.length;
      // While the confirm is open the run ends and a new run takes the lane: what the person presses is a stale card.
      whileAsking = async () => {
        expect('the fixture ended the old run', await fixture('end', 'stale'));
        expect('the fixture started a new run for the lane', await fixture('start', 'stale'));
      };
      const question = await press(S, 'now');
      expect('Stop now asks about the old card', /Stop now\?/.test(question) && question.includes(`acme/widget #${S} · `), question);
      const end = Date.now() + 15000;
      while (answers.length === answered && Date.now() < end) await sleep(100);
      expect('the press on the old run was refused as stale (409)', answers[answered] === 409, answers.slice(answered));
      expect('only that one request was sent', posts.length === sent + 1, posts.length - sent);
      await until('the card of the new run', (n, run) => { const el = document.querySelector(`article.mc-lane[data-issue="${n}"][data-run]`); return !!el && el.dataset.run !== run && !!el.querySelector('button[data-stop="now"]'); }, [S, old.run], 30000);
      const fresh = await card(S);
      expect('the new run has a run of its own, both buttons and no request on it', !!fresh && fresh.run !== old.run && has(fresh, 'graceful') && has(fresh, 'now') && !/Stop requested|Stopping/.test(fresh.text), fresh);
      await sleep(1500);
      const later = await card(S);
      expect('the new run keeps running', !!later && later.run === fresh.run && has(later, 'graceful') && has(later, 'now'), later);
      await shot('stale');
    },
    keyboard: async () => {
      const name = options.issues.stale ? 'stale' : 'a', K = options.issues[name];
      await page.goto(local + '/', { waitUntil: 'load', timeout: 20000 });
      const ready = await until('the lane to be live', (n) => !!document.querySelector(`article.mc-lane[data-issue="${n}"][data-run] button[data-stop="now"]`), [K], 15000).catch(() => false);
      const live = ready ? await card(K) : null;
      if (!has(live, 'graceful') || !has(live, 'now')) { out.skipped.push('keyboard'); return; }
      const run = live.run, sent = posts.length, answered = answers.length;
      const named = (question, kind) => new RegExp(`^Stop ${kind}\\?`).test(question) && question.includes(`acme/widget #${K} · `) && question.endsWith(` · run ${run.slice(0, 8)}`);
      // Reach Stop lane by Tab alone, then Stop now by Tab, and back by Shift+Tab.
      expect('Tab reaches the Stop menu of the card, then Enter opens it', await keyTo(run, 'graceful', 'Enter'), await focused());
      await page.keyboard.press('Tab');
      expect('Tab goes on from Stop lane to Stop now', (await focused()).stop === 'now', await focused());
      await page.keyboard.down('Shift');
      await page.keyboard.press('Tab');
      await page.keyboard.up('Shift');
      expect('Shift+Tab goes back to Stop lane', (await focused()).stop === 'graceful', await focused());
      await shot('keyboard-menu');
      // Enter on Stop lane opens the confirm; Cancel sends nothing and leaves the card as it was.
      answer = false;
      try {
        const q1 = await keyConfirm('Enter');
        expect('Enter on Stop lane opens the confirm, naming repository, issue, stage and run', named(q1, 'lane'), q1);
        await sleep(1000);
        expect('Cancel on Stop lane sent no request', posts.length === sent, posts.length - sent);
        const back = await focused();
        expect('after Cancel the focus is back on a Stop control of that card', back.run === run && (back.tag === 'SUMMARY' || !!back.stop), back);
        // Space on Stop now: the same, with the stronger warning.
        expect('Tab and Space reach Stop now', await keyTo(run, 'now', 'Space'), await focused());
        const q2 = await keyConfirm('Space');
        expect('Space on Stop now opens the confirm, naming repository, issue, stage and run', named(q2, 'now') && /Interrupt this stage/.test(q2), q2);
        await sleep(1000);
        expect('Cancel on Stop now sent no request', posts.length === sent, posts.length - sent);
      } finally { answer = true; }
      const same = await card(K);
      expect('Cancel by keyboard left the card as it was', !!same && same.run === run && has(same, 'graceful') && has(same, 'now') && !/Stop requested|Stopping|Requesting/.test(same.text), same);
      // Enter on Stop lane, accepted: exactly one request.
      expect('Tab and Enter reach Stop lane again', await keyTo(run, 'graceful', 'Enter'), await focused());
      const q3 = await keyConfirm('Enter');
      expect('Enter on Stop lane asks again', named(q3, 'lane'), q3);
      await until('the card to show the request', (n) => { const el = document.querySelector(`article.mc-lane[data-issue="${n}"][data-run]`); return !!el && /Stop requested/.test(el.textContent); }, [K], 15000);
      await sleep(1000);
      expect('Enter on the confirm sent exactly one request, and it was accepted', posts.length === sent + 1 && answers[answered] === 202 && answers.length === answered + 1, [posts.length - sent, answers.slice(answered)]);
      // Space on Stop now, accepted: the second request, and the lane ends.
      expect('Tab and Space reach Stop now with the graceful request pending', await keyTo(run, 'now', 'Space'), await focused());
      const q4 = await keyConfirm('Space');
      expect('Space on Stop now asks', named(q4, 'now'), q4);
      await until('the lane to end', (n) => !document.querySelector(`article.mc-lane[data-issue="${n}"][data-run]`), [K], 30000);
      expect('Space on the confirm sent exactly one more request', posts.length === sent + 2 && answers[answered + 1] === 202, [posts.length - sent, answers.slice(answered)]);
      const list = await read(async () => (await fetch('/api/runs', { cache: 'no-store' })).json());
      expect('/api/runs no longer lists the lane stopped by keyboard', Array.isArray(list) && !list.some((r) => r.id === run), list.length);
      await shot('keyboard-stopped');
    },
    board: async () => {
      const Ba = options.issues.a, board = options.board;
      if (!board || !String(board).startsWith(local + '/')) { out.skipped.push('board'); return; }
      await page.goto(local + '/', { waitUntil: 'load', timeout: 20000 });
      const ready = await until('lane A to be live', (n) => !!document.querySelector(`article.mc-lane[data-issue="${n}"][data-run] button[data-stop="now"]`), [Ba], 15000).catch(() => false);
      const fleet = ready ? await card(Ba) : null;
      if (!has(fleet, 'graceful') || !has(fleet, 'now')) { out.skipped.push('board'); return; }
      const run = fleet.run;
      await page.goto(board, { waitUntil: 'load', timeout: 20000 });
      await until('the card of A on the board', (n) => !!document.querySelector(`article.mc-lane[data-issue="${n}"][data-run]`), [Ba], 20000);
      let on = await card(Ba);
      expect('the board offers Stop lane and Stop now on the same run as Fleet, with the same label', has(on, 'graceful') && has(on, 'now') && on.run === run && on.label === fleet.label, [on, fleet.label]);
      expect('the label names repository, issue, stage and run', new RegExp(`^acme/widget #${Ba} · .+ · run ${run.slice(0, 8)}$`).test(on.label || ''), on.label);
      const sent = posts.length;
      answer = false;
      try {
        const q = await press(Ba, 'graceful');
        expect('the board confirm is Fleet\'s: same question, same label', /^Stop lane\?/.test(q) && q.endsWith('\n' + fleet.label), q);
        await sleep(1000);
      } finally { answer = true; }
      expect('Cancel on the board sent no request', posts.length === sent, posts.length - sent);
      const q = await press(Ba, 'graceful');
      expect('the board asks to Stop lane', /^Stop lane\?/.test(q) && q.endsWith('\n' + fleet.label), q);
      await until('the board to show the request', (n) => { const el = document.querySelector(`article.mc-lane[data-issue="${n}"][data-run]`); return !!el && /Stop requested/.test(el.textContent); }, [Ba], 15000);
      await sleep(1000);
      const mine = bodies.slice(sent);
      let sentBody = {};
      try { sentBody = JSON.parse((mine[0] || {}).body); } catch (error) { sentBody = {}; }
      expect('the board sent one request, to the same /stop-lane as Fleet', posts.length === sent + 1 && mine.length === 1 && mine[0].url === local + '/stop-lane', mine.map((m) => m.url));
      expect('the request is scoped to the run id and carries nothing else of the client\'s', sentBody.id === run && sentBody.mode === 'graceful' && Object.keys(sentBody).sort().join() === 'id,mode,seen', Object.keys(sentBody));
      await page.reload({ waitUntil: 'load', timeout: 20000 });
      await until('the board after a reload', (n) => !!document.querySelector(`article.mc-lane[data-issue="${n}"][data-run]`), [Ba], 20000);
      on = await card(Ba);
      expect('a reload of the board keeps Stop requested and offers no second Stop lane', !!on && /Stop requested/.test(on.text) && !on.buttons.some((x) => x.startsWith('graceful')) && has(on, 'now') && posts.length === sent + 1, on);
      await shot('board-requested');
      await page.goto(local + '/', { waitUntil: 'load', timeout: 20000 });
      await until('Fleet to show the card of A', (n) => !!document.querySelector(`article.mc-lane[data-issue="${n}"][data-run]`), [Ba], 20000);
      const seen = await card(Ba);
      expect('Fleet shows the same state for that run: Stop requested, Stop now still offered', !!seen && seen.run === run && /Stop requested/.test(seen.text) && !seen.buttons.some((x) => x.startsWith('graceful')) && has(seen, 'now'), seen);
      // Stop now from the board ends the run; both views then agree it is gone.
      await page.goto(board, { waitUntil: 'load', timeout: 20000 });
      await until('the board card of A again', (n) => !!document.querySelector(`article.mc-lane[data-issue="${n}"][data-run] button[data-stop="now"]:not(:disabled)`), [Ba], 20000);
      const now = await press(Ba, 'now');
      // The label's stage part now says Stop requested, so it is compared with Fleet's card as it is now.
      expect('the board asks to Stop now with the same label as Fleet now shows', /^Stop now\?/.test(now) && !!seen && now.endsWith('\n' + seen.label) && /Stop requested/.test(seen.label), [now, seen && seen.label]);
      await until('the live card of A to leave the board', (n) => !document.querySelector(`article.mc-lane[data-issue="${n}"][data-run]`), [Ba], 30000);
      await page.goto(local + '/', { waitUntil: 'load', timeout: 20000 });
      await until('Fleet to load', () => !!document.querySelector('article.mc-lane, .mc-main, main'), [], 20000);
      expect('Fleet agrees: no live card for the stopped run', !(await card(Ba)));
      const list = await read(async () => (await fetch('/api/runs', { cache: 'no-store' })).json());
      expect('/api/runs no longer lists the run stopped from the board', Array.isArray(list) && !list.some((r) => r.id === run), list.length);
      await shot('board-stopped');
    },
  };

  for (const name of options.phases || Object.keys(PHASES)) {
    if (!Object.hasOwn(PHASES, name)) { expect(`phase ${name}`, false, `unknown; there are ${Object.keys(PHASES).join(', ')}`); continue; }
    out.ran.push(name);
    try { await PHASES[name](); } catch (error) { expect(`phase ${name}`, false, String(error)); }
  }
  expect('no script error on the page', errors.length === 0, errors.slice(0, 5));
  out.ok = out.failed.length === 0;
  return out;
}

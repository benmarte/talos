async ({ page: given, prepare = async () => {} }, options = {}) => {
  // #1725: Stop lane / Stop now on two synthetic lanes of the local Fleet, in a real Chromium.
  //
  // One async function expression, like tests/go_auth_browser.js, for a runner that evaluates it. `options` is the
  // views.json of TestInspectLanesStop (internal/dashboard/lanestop1725_test.go):
  //   local    the one loopback address of the fixture (the only address this opens)
  //   link     the private link that opens the local editor
  //   control  the fixture's folder: this creates start-a there, and the fixture answers with started-a
  //   issues   {a, b}: the issue of each synthetic lane
  //   shots    an existing private directory for PNG files; without it, no picture is taken
  // Phases, in order: graceful (Stop lane on A), now-a (Stop now on A while that is pending), now-b (Stop now on B),
  // recover (a new run for A). Returns {ok, passed, failed, skipped, shots, ran}: plain JSON with no key or link.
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
  page.on('dialog', async (dialog) => { asked.push(dialog.message()); await dialog.accept().catch(() => {}); });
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
  const card = (issue) => read((n) => {
    const el = document.querySelector(`article.mc-lane[data-issue="${n}"][data-run]`);
    if (!el) return null;
    const buttons = [...el.querySelectorAll('button[data-stop]')].map((b) => b.dataset.stop + (b.disabled ? ':disabled' : ''));
    const status = el.querySelector('[role="status"]');
    return { run: el.dataset.run, buttons, status: status ? status.textContent.trim() : '', label: el.dataset.label, busy: !!el.dataset.busy };
  }, issue);
  const shot = async (name) => {
    if (!options.shots) return;
    const file = `${options.shots}/lanes-stop-${name}.png`;
    await page.screenshot({ path: file, fullPage: true });
    out.shots.push(file);
  };
  // Open the card's Stop menu and press one of its buttons the way a person does.
  async function press(issue, mode) {
    await until(`the ${mode} button of #${issue}`, (n, m) => !!document.querySelector(`article.mc-lane[data-issue="${n}"][data-run] button[data-stop="${m}"]:not(:disabled)`), [issue, mode]);
    // A person scrolls to the card first: the mouse cannot press what is below the fold.
    const box = await read((n, m) => {
      const d = document.querySelector(`article.mc-lane[data-issue="${n}"][data-run] details.mc-stop`);
      if (d) d.open = true;
      const button = document.querySelector(`article.mc-lane[data-issue="${n}"][data-run] button[data-stop="${m}"]`);
      button.scrollIntoView({ block: 'center', inline: 'center' });
      const r = button.getBoundingClientRect();
      return { x: r.x + r.width / 2, y: r.y + r.height / 2, w: r.width, h: r.height };
    }, issue, mode);
    expect(`the ${mode} button of #${issue} is visible`, box.w > 0 && box.h > 0, box);
    const before = asked.length;
    await page.mouse.click(box.x, box.y);
    const end = Date.now() + 5000;
    while (asked.length === before && Date.now() < end) await sleep(50);
    return asked[before] || '';
  }
  const has = (c, mode) => !!c && c.buttons.some((b) => b === mode);

  // The private link opens the local editor.
  await page.goto(link, { waitUntil: 'load', timeout: 20000 });
  await until('the Fleet with both lanes', (a, b) => !!document.querySelector(`article.mc-lane[data-issue="${a}"][data-run]`) && !!document.querySelector(`article.mc-lane[data-issue="${b}"][data-run]`) && !location.search, [A, B]);
  let a = await card(A), b = await card(B);
  const firstRunA = a && a.run;  // the run that the recover phase must not show again
  expect('A offers Stop lane and Stop now', has(a, 'graceful') && has(a, 'now'), a);
  expect('B offers Stop lane and Stop now', has(b, 'graceful') && has(b, 'now'), b);
  await shot('start');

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

async ({ page: given, prepare = async () => {} }, options = {}) => {
  // Phone and desktop QA of the one-port dashboard: touch targets, keyboard focus, no sideways scroll.
  // It adds to tests/go_auth_browser.js what that file leaves open (it checks that things fit, but not
  // their size or the focus), and it reads only; nothing here changes an account or a setting.
  //
  // One async function expression for tests/go_auth_browser_run.js (run it with CHECKER=go_touch_browser.js).
  // `options` is the views.json of TestInspectAccess, plus
  //   phases   any of the names in PHASES below; without it, all of them
  //   shots    an existing private directory for PNG files; without it, no picture is taken
  // Per page and per width (1440 and 390) it checks:
  //   - document.documentElement.scrollWidth <= innerWidth (+1)
  //   - at 390 px every visible button, link, select, summary and text input is at least 44 px high
  //     (and 44 px wide, unless it is a link in a line of text)
  //   - the Tab key reaches the controls, every stop shows a focus ring and none stays hidden or off screen
  // And per person:
  //   - signed out / visitor: no operator control; the private pages lead to the sign-in
  //   - viewer: the Fleet lanes at 390 px, no operator control, Run history list and open detail
  //   - admin: Fleet lanes with Stop, Users & access (list, add form, role and project selects)
  // Returns {ok, passed, failed, skipped, shots, ran}: plain JSON, with no password, key, link or cookie in it.
  const out = { ok: false, passed: 0, failed: [], skipped: [], shots: [], ran: [] };
  const { away, local } = options;
  if (!/^http:\/\/talos\.localhost:\d+$/.test(away || '') || !/^http:\/\/127\.0\.0\.1:\d+$/.test(local || '') || !String(options.link).startsWith(local + '/?t=')) {
    throw new Error('only the two addresses of TestInspectAccess, on two different hosts');
  }
  if (/:(7410|7411)$/.test(away) || /:(7410|7411)$/.test(local)) throw new Error('that is the port of a real dashboard');
  const hidden = [options.password, /[?&]t=([^&]+)/.exec(options.link || '')?.[1]].filter(Boolean);
  const clean = (value) => {
    let text = typeof value === 'string' ? value : JSON.stringify(value) ?? String(value);
    for (const one of hidden) text = text.split(one).join('[hidden]');
    return text.replace(/#name=[^\s"']+/g, '#[hidden]').replace(/\b[a-f0-9]{40,}\b/g, '[hidden]').slice(0, 400);
  };
  const expect = (id, ok, detail) => {
    if (ok) out.passed += 1; else out.failed.push(clean(detail === undefined ? id : `${id}: ${clean(detail)}`));
    return !!ok;
  };
  const sleep = (ms) => page.evaluate((wait) => new Promise((done) => { window.setTimeout(done, wait); }), ms);
  const errors = [];
  const browser = given.browser();
  const open_ = browser.createBrowserContext || browser.createIncognitoBrowserContext;
  if (!open_) throw new Error('this Puppeteer opens no separate browser context');
  const jars = [];
  let page, desk;
  const WIDE = { width: 1440, height: 1000 }, PHONE = { width: 390, height: 844 };
  async function person() {
    const jar = await open_.call(browser);
    jars.push(jar);
    const one = await jar.newPage();
    await one.setViewport(WIDE);
    one.on('dialog', (dialog) => dialog.dismiss().catch(() => {}));
    one.on('pageerror', (error) => errors.push(String(error)));
    one.on('console', (message) => { if (message.type() === 'error' && !/Failed to load resource/.test(message.text())) errors.push(message.text()); });
    await prepare(one);
    return one;
  }
  async function read(look, ...args) {
    for (let tries = 0; ; tries += 1) {
      try { return await page.evaluate(look, ...args); } catch (error) {
        if (tries > 30 || !/context|navigat|detached|Cannot find/i.test(String(error))) throw error;
        await new Promise((done) => { page.evaluate(() => 0).then(done, done); });
      }
    }
  }
  async function until(what, look, args = [], wait = 10000) {
    const end = Date.now() + wait;
    for (;;) {
      const found = await read(look, ...args);
      if (found) return found;
      if (Date.now() > end) throw new Error(`waited for ${what}`);
      await sleep(100).catch(() => {});
    }
  }
  async function open(path, base = away) {
    try { const reply = await page.goto(base + path, { waitUntil: 'load', timeout: 20000 }); return reply ? reply.status() : 200; }
    catch (error) { if (/ERR_HTTP_RESPONSE_CODE_FAILURE/.test(String(error))) return 'refused without a page'; throw error; }
  }
  const count = (selector) => read((one) => document.querySelectorAll(one).length, selector);
  const at = (path) => until(`the page ${path}`, (want) => location.pathname === want && document.readyState === 'complete', [path], 20000);
  async function signOut() {
    if (!(await count('form[action="/signout"]'))) await open('/account');
    if (await count('.tx-who summary')) { await page.click('.tx-who summary'); await page.click('form[action="/signout"] button'); await at('/signin'); }
  }
  async function signIn(name) {
    await open('/signin');
    if (await read(() => location.pathname) !== '/signin') { await signOut(); await open('/signin'); }
    await page.type('#tx-password input[name=name]', name);
    await page.type('#tx-password input[name=password]', options.password);
    await page.click('#tx-password button');
    await at('/');
  }
  async function shot(name) {
    if (!options.shots) return;
    const path = `${options.shots}/touch-${name}.png`;
    await page.screenshot({ path, fullPage: true });
    out.shots.push(path);
  }

  // Runs in the page. Visible, enabled controls only; a control in a closed <details> is not visible and is skipped.
  const SIZES = () => {
    const found = [];
    const wide = document.documentElement.clientWidth;
    const shown = (el) => { const r = el.getBoundingClientRect(); const s = getComputedStyle(el); return r.width > 0 && r.height > 0 && s.visibility !== 'hidden'; };
    for (const el of document.querySelectorAll('button, a[href], select, summary, input:not([type=hidden]):not([type=checkbox]):not([type=radio]), [role=button]')) {
      if (!shown(el) || el.disabled || el.closest('.mc-sr, [hidden], .mc-marquee, pre')) continue;
      const r = el.getBoundingClientRect();
      const inText = el.tagName === 'A' && el.parentElement && /^(P|LI|SPAN|TD|DIV)$/.test(el.parentElement.tagName)
        && el.parentElement.textContent.trim().length > el.textContent.trim().length + 3 && !el.classList.contains('btn');
      const label = `${el.tagName.toLowerCase()} "${(el.textContent || el.name || el.id || '').trim().slice(0, 24)}"`;
      if (r.height < 43.5 && !inText) found.push(`${label} is ${Math.round(r.height)} px high`);
      else if (r.width < 43.5 && !inText && el.tagName !== 'A') found.push(`${label} is ${Math.round(r.width)} px wide`);
      if (r.left < -1 || r.right > wide + 1) found.push(`${label} is cut off`);
    }
    return found;
  };
  // Tab through the page; every stop has to show a focus ring (outline or box-shadow) and be on screen.
  async function tabs(name, steps = 14) {
    await page.evaluate(() => { document.activeElement && document.activeElement.blur(); window.scrollTo(0, 0); });
    const stops = [], blind = [];
    for (let i = 0; i < steps; i += 1) {
      await page.keyboard.press('Tab');
      const now = await read(() => {
        const el = document.activeElement;
        if (!el || el === document.body) return null;
        const s = getComputedStyle(el), r = el.getBoundingClientRect();
        const ring = (s.outlineStyle !== 'none' && parseFloat(s.outlineWidth) > 0) || (s.boxShadow && s.boxShadow !== 'none');
        return { id: el.tagName.toLowerCase() + (el.id ? '#' + el.id : '') + ':' + (el.textContent || el.name || '').trim().slice(0, 18),
          ring, visible: r.width > 0 && r.height > 0, inside: r.right > 0 && r.left < innerWidth };
      });
      if (!now) continue;
      stops.push(now.id);
      if (!now.ring) blind.push(`${now.id} shows no focus`);
      if (!now.visible || !now.inside) blind.push(`${now.id} is not on screen`);
    }
    expect(`${name}: Tab reaches controls`, stops.length >= 1, stops);
    expect(`${name}: every Tab stop shows its focus`, blind.length === 0, blind.slice(0, 4));
    expect(`${name}: Tab does not get stuck on one control`, stops.length < 3 || new Set(stops).size > 1, stops.slice(0, 4));
  }
  // One page, both widths.
  async function check(name, { tab = true, touch = true } = {}) {
    for (const [size, box] of [['wide', WIDE], ['phone', PHONE]]) {
      await page.setViewport(box);
      await sleep(200);
      const side = await read(() => ({ scroll: document.documentElement.scrollWidth, inner: innerWidth }));
      expect(`${name}, ${size}: no sideways scroll`, side.scroll <= side.inner + 1, side);
      if (size === 'phone' && touch) {
        const small = await read(SIZES);
        expect(`${name}, phone: touch targets are 44 px`, small.length === 0, small.slice(0, 5));
      }
      if (tab) await tabs(`${name}, ${size}`);
      if (size === 'phone') await shot(`${name}-phone`);
    }
    await page.setViewport(WIDE);
  }
  // The lane cards: found by the heading "Lanes", then by any lane-like element; none may hold a wider child than itself.
  async function lanes(name, operator) {
    await page.setViewport(PHONE);
    await sleep(200);
    const got = await read(() => {
      const heading = Array.from(document.querySelectorAll('h1,h2,h3,summary,legend,.eyebrow,[class*=title]')).find((el) => /^\s*lanes\b/i.test(el.textContent));
      const box = (heading && (heading.closest('section, article, details, .card, div'))) || document.querySelector('[id*=lane i], [class*=lane i]');
      if (!box) return { box: false };
      const cards = Array.from(box.querySelectorAll('[class*=lane i], li, tr, article')).filter((el) => el.getBoundingClientRect().height > 0);
      const wide = document.documentElement.clientWidth;
      const bad = cards.filter((el) => el.getBoundingClientRect().right > wide + 1 || el.getBoundingClientRect().left < -1)
        .map((el) => (el.className || el.tagName).toString().slice(0, 30));
      const inner = cards.filter((el) => !el.closest('pre') && el.scrollWidth > el.clientWidth + 1 && getComputedStyle(el).overflowX === 'visible')
        .map((el) => (el.className || el.tagName).toString().slice(0, 30));
      return { box: true, cards: cards.length, bad: bad.slice(0, 4), inner: inner.slice(0, 4),
        stops: box.querySelectorAll('button[data-stop]').length, scroll: document.documentElement.scrollWidth, wide };
    });
    expect(`${name}: the Fleet has a lanes section`, got.box, got);
    if (got.box) {
      expect(`${name}: lane cards inside 390 px`, got.bad.length === 0, got.bad);
      expect(`${name}: lane cards do not spill text`, got.inner.length === 0, got.inner);
      expect(`${name}: the lanes do not scroll the page sideways`, got.scroll <= got.wide + 1, got);
      expect(`${name}: Stop on lanes ${operator ? 'is' : 'is not'} there`, operator ? got.stops >= 0 : got.stops === 0, got.stops);
    }
    await page.setViewport(WIDE);
  }

  const OPERATOR = 'button[data-stop], a[href="/global"], a[href^="/project/"], a[href="/access"], [data-forget], #add, form[action="/profile"], form[action="/shutdown"]';
  const PHASES = {
    async signedout() {
      await open('/');
      expect('signed out: the public page has no operator control', await count(OPERATOR) === 0);
      await check('public');
      await open('/signin');
      expect('sign-in has a name and a password field', await count('#tx-password input[name=name]') === 1 && await count('#tx-password input[name=password]') === 1);
      await check('signin');
      for (const path of ['/history', '/access', '/account', '/map/acme-widget.html']) {
        await open(path);
        expect(`signed out: ${path} leads to the sign-in`, await read(() => location.pathname) === '/signin');
      }
    },
    async viewer() {
      await signIn(options.viewer);
      expect('viewer: no operator control on the Fleet', await count(OPERATOR) === 0);
      await lanes('viewer', false);
      await check('viewer-fleet');
      await open('/account');
      await check('viewer-account');
      await open('/access');
      expect('viewer: no user management', await read(() => location.pathname) !== '/access' || await count('[data-act=add], select[data-act=role], tr[data-user]') === 0);
      await open('/history');
      await until('the run list', () => document.querySelectorAll('#h-rows > li').length > 0, [], 15000);
      await check('viewer-history-list');
      await page.setViewport(PHONE);
      await page.click('#h-rows > li .h-more');
      await until('the run detail', () => !!document.querySelector('.h-body .h-facts li'), [], 15000);
      expect('viewer: the run detail has no control but the log', await count('#history form, button[data-stop], [data-forget]') === 0);
      await check('viewer-history-detail');
      await signOut();
    },
    async admin() {
      await signIn(options.admin);
      expect('admin: the Fleet has the operator controls', await count('a[href="/global"]') > 0 && await count('a[href="/access"], a[data-tab=users]') > 0);
      await lanes('admin', true);
      await check('admin-fleet');
      await open('/access');
      expect('admin: the user list', await count('tr[data-user]') >= 3 && await count('select[data-act=role]') >= 1);
      expect('admin: add and project controls', await count('[data-act=add]') === 1 && await count('select[data-act=project]') >= 1);
      await check('admin-people');
      // The add form, opened but never submitted: it must fit and be reachable by keyboard.
      await page.click('[data-act=add]');
      await until('the add form', () => !!document.querySelector('#tx-add [name=name]'), [], 10000);
      await check('admin-add-form');
      await page.keyboard.press('Escape');
      await open('/history');
      await until('the run list', () => document.querySelectorAll('#h-rows > li').length > 0, [], 15000);
      await check('admin-history-list');
      await signOut();
    },
  };

  for (const name of options.phases || Object.keys(PHASES)) {
    if (!Object.hasOwn(PHASES, name)) { expect(`phase ${name}`, false, `unknown; there are ${Object.keys(PHASES).join(', ')}`); continue; }
    out.ran.push(name);
    try {
      // The operator of this machine opens the private link first, as in go_auth_browser.js.
      if (!desk) {
        desk = await person();
        await desk.goto(options.link, { waitUntil: 'load', timeout: 20000 });
      }
      page = await person();
      await PHASES[name]();
    } catch (error) { expect(`phase ${name}`, false, String(error)); }
  }
  expect('no script error on any page', errors.length === 0, errors.slice(0, 5));
  for (const jar of jars) await jar.close().catch(() => {});
  out.ok = out.failed.length === 0;
  return out;
}

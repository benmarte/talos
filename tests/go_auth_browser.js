async ({ page: given, prepare = async () => {} }, options = {}) => {
  // The one-port dashboard in a real Chromium: visitor, viewer, limited viewer, admin, signed out.
  //
  // One async function expression for browser.tab.run(). `page` is a Puppeteer Page; `prepare`, if
  // there is one, is run on every page that this opens. `options` is
  // the views.json of TestInspectAccess (internal/dashboard/oneport_inspect_test.go), plus
  //   phases   any of the names in PHASES below, in that order; without it, all of them
  //   shots    an existing private directory for PNG files; without it, no picture is taken
  // Every change it makes is in the throwaway homes of that test. It goes to the two addresses in
  // `options` and nowhere else. Returns {ok, passed, failed, skipped, shots, ran}: plain JSON, with no
  // password, key, link or cookie in it.
  const out = { ok: false, passed: 0, failed: [], skipped: [], shots: [], ran: [] };
  const { away, local } = options;
  // Cookies belong to a host and not to its port. Two sides on one host would take each other's sign-in
  // away, so they have to differ, and every person here has a cookie jar (a browser context) of their own.
  if (!/^http:\/\/talos\.localhost:\d+$/.test(away || '') || !/^http:\/\/127\.0\.0\.1:\d+$/.test(local || '') || !String(options.link).startsWith(local + '/?t=')) {
    throw new Error('only the two addresses of TestInspectAccess, on two different hosts');
  }
  const hidden = [options.password, /[?&]t=([^&]+)/.exec(options.link || '')?.[1]].filter(Boolean);
  const clean = (value) => {
    let text = typeof value === 'string' ? value : JSON.stringify(value) ?? String(value);
    for (const one of hidden) text = text.split(one).join('[hidden]');
    text = text.replace(/#name=[^\s"']+/g, '#[hidden]').replace(/\b[a-f0-9]{40,}\b/g, '[hidden]').replace(/\b[A-Z2-9]{5}(-[A-Z2-9]{5}){3}\b/g, '[hidden]');
    return text.slice(0, 400);
  };
  const expect = (id, ok, detail) => {
    if (ok) out.passed += 1;
    else out.failed.push(clean(detail === undefined ? id : `${id}: ${clean(detail)}`));
    return !!ok;
  };
  const sleep = (ms) => page.evaluate((wait) => new Promise((done) => { window.setTimeout(done, wait); }), ms);

  const talk = [];  // questions of the page; every one is answered yes
  const errors = [];
  const browser = given.browser();
  const open_ = browser.createBrowserContext || browser.createIncognitoBrowserContext;
  if (!open_) throw new Error('this Puppeteer opens no separate browser context');
  const jars = [];
  let page;  // of the person who is acting now
  async function person() {
    const jar = await open_.call(browser);
    jars.push(jar);
    const one = await jar.newPage();
    await one.setViewport({ width: 1440, height: 1000 });
    listen(one);
    await prepare(one);
    return one;
  }
  // The operator of this machine stays open beside everybody else, from the first to the last phase.
  let desk;
  async function operator() {
    desk = await person();
    await desk.goto(options.link, { waitUntil: 'load', timeout: 20000 });
    const end = Date.now() + 15000;
    while (!(await desk.evaluate(() => !location.search && !!document.querySelector('a[href="/global"]')).catch(() => false))) {
      if (Date.now() > end) throw new Error('the private link did not open the local Fleet');
      await new Promise((done) => { desk.evaluate(() => new Promise((ok) => { window.setTimeout(ok, 100); })).then(done, done); });
    }
  }
  async function stillLocal(after) {
    const got = await desk.evaluate(async () => (await fetch('/global', { redirect: 'manual', cache: 'no-store' })).status).catch(String);
    expect(`the local operator is still let in after ${after}`, got === 200, got);
    const names = async (one, where) => (await one.cookies(where)).map((cookie) => cookie.name).sort().join();
    const here = await names(desk, local), there = await names(desk, away);
    expect(`the operator's jar holds the local cookie alone after ${after}`, here === 'talos_settings' && there === '', [here, there]);
    if (page && page !== desk) {
      const mine = await names(page, local), theirs = await names(page, away);
      expect(`the other jar holds no local cookie after ${after}`, mine === '' && ['', 'talos_session'].includes(theirs), [mine, theirs]);
    }
  }
  function listen(page) {
    page.on('dialog', async (dialog) => { talk.push(dialog.message()); await dialog.accept(dialog.type() === 'prompt' ? 'Test device' : undefined).catch(() => {}); });
    page.on('pageerror', (error) => errors.push(String(error)));
    page.on('console', (message) => { if (message.type() === 'error' && !/Failed to load resource/.test(message.text())) errors.push(message.text()); });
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
    try {
      const reply = await page.goto(base + path, { waitUntil: 'load', timeout: 20000 });
      return reply ? reply.status() : 200;
    } catch (error) {
      if (/ERR_HTTP_RESPONSE_CODE_FAILURE/.test(String(error))) return 'refused without a page';
      throw error;
    }
  }
  const text = () => read(() => document.body.innerText);
  const count = (selector) => read((one) => document.querySelectorAll(one).length, selector);
  const at = (path) => until(`the page ${path}`, (want) => location.pathname === want && document.readyState === 'complete', [path], 20000);
  // Asked by the page itself, with its own cookie: what the server allows, not what the page draws.
  const asks = (list) => read(async (paths) => Promise.all(paths.map(async (path) => {
    const answer = await fetch(path, { redirect: 'manual' });
    return [path, answer.type === 'opaqueredirect' ? 'sent to sign in' : answer.status];
  })), list);

  const WIDE = { width: 1440, height: 1000 }, PHONE = { width: 390, height: 844 };
  async function look(name) {
    for (const [size, box] of [['wide', WIDE], ['phone', PHONE]]) {
      await page.setViewport(box);
      await sleep(150);
      const wrong = await read(() => {
        const wide = document.documentElement.clientWidth, found = [];
        if (document.documentElement.scrollWidth > wide + 1) found.push(`the page is ${document.documentElement.scrollWidth} wide in ${wide}`);
        for (const el of document.querySelectorAll('main button, main a.btn, main summary, main select, main input:not([type=checkbox]), header a, header button, header summary')) {
          const r = el.getBoundingClientRect();
          if (!r.width || !r.height || el.closest('.mc-marquee, .mc-sr, [hidden]')) continue;
          if (r.left < -1 || r.right > wide + 1) found.push(`${el.tagName} "${(el.textContent || el.name || '').trim().slice(0, 30)}" is cut off`);
        }
        return found.slice(0, 5);
      });
      expect(`${name}, ${size}: everything fits`, wrong.length === 0, wrong);
      if (options.shots) {
        const path = `${options.shots}/${name}-${size}.png`;
        await page.screenshot({ path, fullPage: true });
        out.shots.push(path);
      }
    }
    await page.setViewport(WIDE);
  }
  // Every menu of the page, opened one after the other: what it holds has to be on the page too.
  async function menus(name) {
    for (const [size, box] of [['desktop', { width: 1280, height: 900 }], ['phone', PHONE]]) {
      await page.setViewport(box);
      await sleep(150);
      const got = await read(() => {
        const wide = document.documentElement.clientWidth, found = [];
        let seen = 0;
        for (const menu of document.querySelectorAll('header details, main details.mc-menu')) {
          if (!menu.getBoundingClientRect().width || menu.open) continue;
          menu.open = true;
          for (const el of menu.querySelectorAll('a, button, select, input, code')) {
            const r = el.getBoundingClientRect();
            if (!r.width || !r.height) continue;
            seen += 1;
            if (r.left < -1 || r.right > wide + 1) found.push(`${el.tagName} "${(el.textContent || el.name || '').trim().slice(0, 30)}" from ${Math.round(r.left)} to ${Math.round(r.right)} in ${wide}`);
          }
          // A project card's menu opens over its own card, wherever the card sits in the grid.
          const card = menu.closest('article.mc-project'), pop = menu.querySelector('.mc-pop');
          if (card && pop) {
            const c = card.getBoundingClientRect(), p = pop.getBoundingClientRect();
            if (p.left < c.left - 1 || p.right > c.right + 1) found.push(`the menu of ${card.dataset.project} opens from ${Math.round(p.left)} to ${Math.round(p.right)} outside its card (${Math.round(c.left)} to ${Math.round(c.right)})`);
          }
          if (document.documentElement.scrollWidth > wide + 1) found.push(`the page is ${document.documentElement.scrollWidth} wide in ${wide} with a menu open`);
          menu.open = false;
        }
        return { seen, found: found.slice(0, 5) };
      });
      expect(`${name}, ${size}: every opened menu fits`, got.found.length === 0, got.found);
    }
    await page.setViewport(WIDE);
  }
  // The theme switch rides the breakpoint both ways: one control, in a menu on the phone, back in the
  // header on the desktop, and the open menu stays on the screen at 320 and 361 too.
  async function themeRoundTrip(name) {
    for (const [size, box, phone] of [['320', { width: 320, height: 700 }, true], ['361', { width: 361, height: 780 }, true], ['phone', PHONE, true], ['desktop', WIDE, false], ['phone again', PHONE, true], ['desktop again', WIDE, false]]) {
      await page.setViewport(box);
      await sleep(200);
      const got = await read((phone) => {
        const themes = [...document.querySelectorAll('header [data-piece="theme"]')];
        const account = document.querySelector('header .tx-who');
        const own = document.querySelector('header .theme-menu');
        const menu = own || account;
        let rect = null, pop = null;
        if (phone && menu && themes[0]) {
          menu.open = true;  // a closed details renders nothing, so the switch must be measured open
          const r = themes[0].getBoundingClientRect(), p = menu.querySelector('.mc-pop'), b = p ? p.getBoundingClientRect() : null;
          rect = { width: r.width, right: r.right };
          if (b) pop = { width: b.width, left: b.left, right: b.right };
          menu.open = false;
        } else if (themes[0]) {
          const r = themes[0].getBoundingClientRect();
          rect = { width: r.width, right: r.right };
        }
        return {
          n: themes.length,
          inMenu: themes.every((el) => !!el.closest('.mc-pop')),
          inAccount: themes.every((el) => !!account && account.contains(el)),
          ownMenu: !!own,
          rect, pop,
          wide: document.documentElement.clientWidth,
        };
      }, phone);
      const at = `${name}, ${size}`;
      expect(`${at}: the theme switch is one control`, got.n === 1, got);
      if (phone) {
        expect(`${at}: it sits in a menu on the phone`, got.inMenu && (got.inAccount || got.ownMenu), got);
        expect(`${at}: the open menu keeps the switch and itself on the screen`, !!got.rect && got.rect.width > 0 && got.rect.right <= got.wide + 1 && !!got.pop && got.pop.width > 0 && got.pop.left >= -1 && got.pop.right <= got.wide + 1, got);
      } else {
        expect(`${at}: it leaves the menu on the desktop`, !got.inMenu && !got.ownMenu && !!got.rect && got.rect.width > 0 && got.rect.right <= got.wide + 1, got);
      }
    }
    await page.setViewport(WIDE);
  }
  // The phone header as approved: one toolbar row (picker, compact live ratio, settings gear, and the
  // account or the theme menu) with the tabs on a row of their own below it, and nothing past the edge.
  async function headerRows(name) {
    for (const [size, box] of [['320', { width: 320, height: 700 }], ['361', { width: 361, height: 780 }], ['390', { width: 390, height: 844 }]]) {
      await page.setViewport(box);
      await sleep(200);
      const got = await read(() => {
        const rect = (el) => { const r = el.getBoundingClientRect(); return { l: r.left, r: r.right, t: r.top, b: r.bottom, w: r.width, h: r.height }; };
        const one = (q) => document.querySelector(q);
        const pick = (q) => { const el = one(q); return el ? rect(el) : null; };
        const pill = one('header .livepill');
        const gear = one('header .tabs [data-tab=global], header .tabs [data-tab=settings]');
        const tabs = [...document.querySelectorAll('header .tabs .tab')].filter((el) => el !== gear).map(rect).filter((r) => r.w > 0 && r.h > 0);
        const text = pill ? [...pill.querySelectorAll('span')].filter((s) => !s.classList.contains('wide-label') && !s.querySelector('span')).map((s) => s.textContent).join('') : '';
        return { vw: document.documentElement.clientWidth, scroll: document.documentElement.scrollWidth,
          picker: pick('header [data-piece=switcher] > summary'), pill: pill && rect(pill), pillText: text, gear: gear && rect(gear),
          who: pick('header .tx-who > summary') || pick('header .theme-menu > summary'), tabs };
      });
      const at = `${name}, ${size}`;
      const row = [got.picker, got.pill, got.gear, got.who];
      const there = row.every((r) => r && r.w > 0 && r.h > 0) && got.tabs.length > 0;
      expect(`${at}: picker, live ratio, gear, account or theme menu and tabs are all there`, there, got);
      if (!there) continue;
      const bottom = Math.max(...row.map((r) => r.b)), mid = (r) => (r.t + r.b) / 2;
      expect(`${at}: picker, live ratio, gear and account or theme menu share the top row`, row.every((r) => Math.abs(mid(r) - mid(row[0])) <= 6), row);
      expect(`${at}: the live ratio is the compact one`, /^\d+\/\d+$/.test(got.pillText.replace(/\s/g, '')), got.pillText);
      expect(`${at}: the tabs sit below that row`, got.tabs.every((t) => t.t >= bottom - 1), { bottom, tabs: got.tabs });
      expect(`${at}: the gear comes after the picker and the ratio`, got.gear.l >= got.picker.r - 1 && got.gear.l >= got.pill.r - 1, got);
      expect(`${at}: nothing is cut off or wider than the screen`, got.scroll <= got.vw + 1 && [...row, ...got.tabs].every((r) => r.l >= -1 && r.r <= got.vw + 1), got);
    }
    await page.setViewport(WIDE);
  }
  // The settings have tables that scroll inside a box of their own. The page around them does not.
  async function lookAround(name) {
    for (const [size, box] of [['wide', WIDE], ['phone', PHONE]]) {
      await page.setViewport(box);
      await sleep(150);
      const wrong = await read(() => {
        const wide = document.documentElement.clientWidth, found = [];
        if (document.documentElement.scrollWidth > wide + 1) found.push(`the page is ${document.documentElement.scrollWidth} wide in ${wide}`);
        for (const el of document.querySelectorAll('header a, header button, header summary')) {
          const r = el.getBoundingClientRect();
          if (r.width && r.height && (r.left < -1 || r.right > wide + 1)) found.push(`${el.tagName} "${(el.textContent || '').trim().slice(0, 30)}" is cut off`);
        }
        return found.slice(0, 5);
      });
      expect(`${name}, ${size}: the page and its header fit`, wrong.length === 0, wrong);
    }
    await page.setViewport(WIDE);
  }
  async function signOut() {
    if (!(await count('form[action="/signout"]'))) await open('/account');
    if (await count('.tx-who summary')) {
      await page.click('.tx-who summary');
      await page.click('form[action="/signout"] button');
      await at('/signin');
      await stillLocal('a sign-out at the other address');
    }
  }
  async function signIn(name, password = options.password) {
    await open('/signin');
    if (await read(() => location.pathname) !== '/signin') { await signOut(); await open('/signin'); }
    await page.type('#tx-password input[name=name]', name);
    await page.type('#tx-password input[name=password]', password);
    await page.click('#tx-password button');
    await at('/');
    await stillLocal(`the sign-in of ${name} at the other address`);
  }
  const PRIVATE = ['/map/acme-widget.html', '/maps/acme/widget', '/api/maps', '/api/projects', '/api/runs', '/api/session', '/api/events', '/api/fleet', '/account'];
  const ADMIN = ['/global', '/project/acme/widget', '/json', '/access', '/access/preview', '/picker', '/app.js', '/people.js'];
  const NEVER = ['/api/settings/global', '/nothing-here'];
  const controls = 'button[data-stop], a[href="/global"], a[href^="/project/"], a[href="/access"], [data-forget], #add, form[action="/profile"], form[action="/shutdown"]';

  // The signed-out public page as the approved comp draws it, measured in the browser: styles
  // applied, a Sign in at the right of the header, the three tiles in a row and the cards side by
  // side when wide, stacked and inside the screen on a phone, every card's footer inside its card,
  // an idle card with its "no change" block and no arc, and (on this machine only) the operator's
  // hint small and below the sign-in invitation. `empty` is the page with nothing shared.
  async function layout(name, { here = false, empty = false } = {}) {
    for (const [size, box] of [['wide', { width: 1280, height: 900 }], ['phone', { width: 390, height: 844, isMobile: true, hasTouch: true }]]) {
      await page.setViewport(box);
      await sleep(150);
      const got = await read((wide) => {
        const box = (el) => { const r = el.getBoundingClientRect(); return { l: r.left, r: r.right, t: r.top, b: r.bottom, w: r.width, h: r.height }; };
        const vw = document.documentElement.clientWidth, one = (q) => document.querySelector(q), all = (q) => [...document.querySelectorAll(q)];
        const signIn = one('header.top a.btn[href$="/signin"]');
        // Where the words of Sign in sit inside its box: their middle against the box's middle.
        const label = signIn && (() => { const range = document.createRange(); range.selectNodeContents(signIn); const t = range.getBoundingClientRect(), r = signIn.getBoundingClientRect(); return { off: Math.abs((t.top + t.bottom) / 2 - (r.top + r.bottom) / 2), align: getComputedStyle(signIn).alignItems, display: getComputedStyle(signIn).display }; })();
        const h1 = one('.px-main h1');
        const tiles = all('.px-tile').map(box), cards = all('.px-card').map((card) => ({ ...box(card), foot: box(card.querySelector('footer')), state: card.dataset.state,
          rest: !!card.querySelector('.px-rest'), arc: !!card.querySelector('.mc-ringsvg .arc'), ring: !!card.querySelector('.mc-ringsvg') }));
        const ask = one('.px-ask'), hint = one('.px-operator'), none = one('.px-none');
        return { vw, scroll: document.documentElement.scrollWidth, main: one('main.px-main') && getComputedStyle(one('main.px-main')).display,
          h1: h1 && parseFloat(getComputedStyle(h1).fontSize), signIn: signIn && box(signIn), label, tiles, cards,
          tilesGrid: !!one('.px-tiles') && getComputedStyle(one('.px-tiles')).display, ask: ask && box(ask), hint: hint && { ...box(hint), size: parseFloat(getComputedStyle(hint).fontSize) },
          none: none && { ...box(none), border: getComputedStyle(none).borderTopStyle } };
      }, box.width);
      if (options.shots) { const path = `${options.shots}/layout-${name}-${size}.png`; await page.screenshot({ path, fullPage: true }); out.shots.push(path); }
      const at = `${name}, ${size}`, near = (a, b) => Math.abs(a - b) <= 2;
      expect(`${at}: the page's own styles apply`, got.main === 'grid' && got.h1 >= 26, got);
      expect(`${at}: nothing is wider than the screen`, got.scroll <= got.vw + 1, got.scroll);
      expect(`${at}: Sign in sits in the header, at its right and on the screen`, !!got.signIn && got.signIn.r <= got.vw + 1 && got.signIn.l > got.vw / 2 && got.signIn.h >= 32, got.signIn);
      expect(`${at}: the words of Sign in are centred in its box`, !!got.label && got.label.off <= 2 && /flex$/.test(got.label.display) && got.label.align === 'center', got.label);
      if (size === 'wide') await tabs(at);
      expect(`${at}: the account invitation is a framed block`, !!got.ask && got.ask.w > got.vw * 0.8, got.ask);
      if (here) expect(`${at}: the operator's hint is small and below the invitation`, !!got.hint && got.hint.size <= 14 && got.hint.t >= got.ask.b, got.hint);
      else expect(`${at}: no operator's hint away from this machine`, !got.hint);
      if (empty) {
        expect(`${at}: nothing shared is one framed empty block, no tiles or cards`, !!got.none && got.none.border === 'dashed' && got.tiles.length === 0 && got.cards.length === 0 && got.none.w > got.vw * 0.8, got);
        continue;
      }
      expect(`${at}: three tiles on a grid`, got.tilesGrid === 'grid' && got.tiles.length === 3, got.tilesGrid);
      if (size === 'wide') {
        expect(`${at}: the tiles are one row of equal parts`, got.tiles.every((t) => near(t.t, got.tiles[0].t) && near(t.w, got.tiles[0].w)) && got.tiles[0].l < got.tiles[1].l && got.tiles[1].l < got.tiles[2].l, got.tiles);
        expect(`${at}: the two cards are side by side and equally tall`, got.cards.length === 2 && near(got.cards[0].t, got.cards[1].t) && near(got.cards[0].h, got.cards[1].h) && got.cards[0].r < got.cards[1].l, got.cards);
      } else {
        expect(`${at}: tiles and cards are stacked, full width`, [...got.tiles, ...got.cards].every((b, i, list) => b.l >= 0 && b.r <= got.vw + 1 && b.w > got.vw * 0.8 && (i === 0 || b.t >= list[i - 1].b - 1)), [...got.tiles, ...got.cards]);
      }
      expect(`${at}: every footer is inside its card`, got.cards.every((c) => c.foot.t >= c.t && c.foot.b <= c.b + 1), got.cards);
      expect(`${at}: an idle card says nothing is under way, without an arc`, got.cards.some((c) => c.state === 'idle') && got.cards.filter((c) => c.state === 'idle').every((c) => c.rest && c.ring && !c.arc), got.cards);
    }
    await page.setViewport(WIDE);
  }

  // The tabs as the comp draws them: plain words, the current one with a cyan underline and no box.
  async function tabs(at) {
    const got = await read(() => {
      const nav = document.querySelector('header.top .tabs'), on = nav && nav.querySelector('.tab[aria-current=page]');
      if (!on) return null;
      const n = getComputedStyle(nav), c = getComputedStyle(on), line = getComputedStyle(on, '::after');
      return { navBorder: n.borderTopWidth, navBg: n.backgroundColor, bg: c.backgroundColor, shadow: c.boxShadow, line: parseFloat(line.height) || 0, lineBg: line.backgroundColor, lineBottom: line.bottom };
    });
    expect(`${at}: the current tab is underlined, without a box`, !!got && got.navBorder === '0px' && /rgba\(0, 0, 0, 0\)|transparent/.test(got.navBg) && /rgba\(0, 0, 0, 0\)|transparent/.test(got.bg) && got.shadow === 'none' && got.line >= 2 && !/rgba\(0, 0, 0, 0\)/.test(got.lineBg), got);
  }
  // The approved order of the signed-in Fleet, measured on the page: the four figures, the live pipeline,
  // then Lanes beside Needs you, then (admin) the access summaries and Run history, and only then the analytics.
  async function hierarchy(name, admin) {
    await page.setViewport({ width: 1280, height: 900 });
    await sleep(150);
    const got = await read(() => {
      const top = (q) => { const el = document.querySelector(q); return el ? el.getBoundingClientRect().top + scrollY : null; };
      const kpis = [...document.querySelectorAll('.mc-kpis .mc-kpi')].map((k) => k.dataset.kpi);
      const lanes = document.querySelector('[data-part=lanes]'), needs = document.querySelector('[data-part=needs]');
      const people = document.querySelector('[data-part=people-summary]');
      return { kpis, lanes: top('[data-part=lanes]'), needs: top('[data-part=needs]'), finished: top('[data-part=finished]'), people: top('[data-part=people-summary]'),
        seen: top('[data-part=visibility-summary]'), analytics: top('[data-part=analytics]'), pipeline: top('[data-part=pipeline]'),
        kpisEnd: (() => { const el = document.querySelector('.mc-kpis'); return el ? el.getBoundingClientRect().bottom + scrollY : null; })(),
        side: !!lanes && !!needs && needs.getBoundingClientRect().left > lanes.getBoundingClientRect().right - 1,
        peopleText: people ? people.innerText : '', controls: people ? people.querySelectorAll('form, button, select, input').length : 0 };
    });
    expect(`${name}: the four approved figures`, got.kpis.join() === 'live,lanes,merged,tokens', got.kpis);
    expect(`${name}: the live pipeline directly under the figures, before Lanes and Needs you`, got.kpisEnd !== null && got.pipeline !== null && got.lanes !== null && got.needs !== null && got.pipeline >= got.kpisEnd - 1 && got.pipeline < got.lanes && got.pipeline < got.needs, got);
    expect(`${name}: Lanes and Needs you side by side`, got.side, got);
    expect(`${name}: Run history after the lanes, the analytics after Run history`, got.finished !== null && got.analytics !== null && got.finished > got.lanes && got.finished > got.needs && got.analytics > got.finished, got);
    if (admin) expect(`${name}: who has access and what is public, before the runs, read-only and without names`, got.people !== null && got.seen !== null && got.people < got.finished && got.controls === 0 && !got.peopleText.includes(options.viewer) && !got.peopleText.includes(options.admin), got);
    else expect(`${name}: no access summary for a viewer`, got.people === null && got.seen === null, got);
    await tabs(name);
    await page.setViewport(WIDE);
  }

  const PHASES = {
    // Only with TALOS_ACCESS_INSPECT_SHARED=none, which shares nothing: both signed-out pages.
    async empty() {
      if (options.shared !== 'none') { out.skipped.push('empty: the fixture shares projects (TALOS_ACCESS_INSPECT_SHARED=none)'); return; }
      for (const [name, base, here] of [['empty-here', local, true], ['empty-away', away, false]]) {
        expect(`${name}: 200`, await open('/', base) === 200);
        const words = await text();
        expect(`${name}: says nothing is shared and offers Sign in`, /No project is shared yet/.test(words) && /Sign in/.test(words) && !/acme\//.test(words), words);
        await layout(name, { here, empty: true });
      }
    },
    async guidance() {
      expect('the bare local address: 200 public page', await open('/', local) === 200);
      const words = await text();
      expect('the bare local address is the public page and says what to do', /Public status/.test(words) && /talos ui/.test(words), words);
      expect('the bare local address has no private controls', await count(controls) === 0 && await count('form, input, select, textarea, [data-csrf]') === 0);
      await layout('public-here', { here: true });
      expect('a page that is not public: 403', await open('/nothing-here', local) === 403);
      const refused = await text();
      expect('a page that is not public says what to do', /talos ui/.test(refused) && /private link/.test(refused), refused);
      if (options.shots) { const path = `${options.shots}/guidance.png`; await page.screenshot({ path }); out.shots.push(path); }
      page = desk;
      await open('/', local);
      expect('the private link opens the local Fleet and leaves the address', !(await read(() => location.href)).includes('t='));
      expect('the local Fleet leads to Users & access', await count('a[data-tab=users]') === 1);
      expect('the local Fleet has no sign out', await count('form[action="/signout"]') === 0);
      await look('local-fleet');
      await menus('local-fleet');
      await themeRoundTrip('local-fleet');
      await headerRows('local-fleet');
      await open('/global', local);
      expect('the global settings have Users & access', /Who can sign in/.test(await text()));
      await lookAround('local-global');
      for (const [name, path] of [['local-project', '/map/acme-widget.html'], ['local-history', '/history'], ['local-people', '/access']]) {
        await open(path, local);
        await look(name);
        await menus(name);
      }
    },
    async visitor() {
      expect('the public page', await open('/') === 200);
      const words = await text();
      for (const want of ['What we are building now', 'acme/widget', 'acme/docs', 'Shared projects', 'Have an account?', 'Sign in', 'Working', 'Idle']) expect(`public: ${want}`, words.includes(want));
      const html = await read(() => document.documentElement.outerHTML);
      for (const no of [options.marker, 'hidden/', '#19', 'Lanes', 'Stop', 'Tokens', 'Needs you', 'csrf', '/map/', 'data-stream', options.viewer + '@']) expect(`public has no ${no}`, !html.includes(no));
      expect('only the project with stages shows them', await count('.px-track') === 1 && await count('.mc-ringsvg .arc') === 1);
      await look('public');
      await layout('public-away');
      await open('/p/acme/widget');
      await look('public-project');
      await open('/');
      for (const [path, got] of await asks([...PRIVATE, ...ADMIN, ...NEVER])) expect(`a visitor and ${path}`, got === 401, got);
      await open('/map/acme-widget.html');
      expect('a private page leads to the sign-in', await read(() => location.pathname) === '/signin');
      await look('signin');
      await open('/?__cf_access_message=unauthorized');
      expect('the stale mark opens nothing for a visitor', await read(() => location.pathname) === '/signin');
    },
    async wrong() {
      await open('/signin');
      await page.type('#tx-password input[name=name]', options.viewer);
      await page.type('#tx-password input[name=password]', 'not the password at all');
      await page.click('#tx-password button');
      const said = await until('a refusal', () => document.querySelector('#tx-signin .tx-error').textContent);
      expect('a wrong password is refused in words', /did not work/i.test(said) && await read(() => location.pathname) === '/signin', said);
    },
    async viewer() {
      await signIn(options.viewer);
      const words = await text();
      for (const want of ['acme/widget', options.viewer, 'Viewer', 'Lanes', 'with no controls or settings']) expect(`viewer: ${want}`, words.includes(want));
      expect('a viewer sees no control', await count(controls) === 0);
      await look('viewer-fleet');
      await hierarchy('viewer-fleet', false);
      await menus('viewer-fleet');
      for (const [path, got] of await asks(PRIVATE.filter((one) => !/api\/(events|fleet|projects|runs|session)/.test(one)))) expect(`a viewer and ${path}`, got === 200, got);
      for (const [path, got] of await asks([...ADMIN, '/api/projects', '/api/runs', '/api/session'])) expect(`a viewer and ${path}`, got === 403, got);
      for (const [path, got] of await asks(NEVER)) expect(`a viewer and ${path}`, got === 404, got);
      const sent = await read(async () => (await fetch('/stop-lane', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' })).status);
      expect('a viewer cannot send a stop', sent === 403, sent);
      expect('the project page', await open('/map/acme-widget.html') === 200 && await count(controls) === 0);
      const table = await read(() => Array.from(document.querySelectorAll('.mc-below table')).find((one) => one.textContent.includes('merged elsewhere'))?.textContent || '');
      expect('the project page has the table that was too wide for a phone', /customers_without_an_address/.test(table) && /go on after a record/.test(table), table.length);
      await look('viewer-project');
      await menus('viewer-project');
      await open('/account');
      await look('viewer-account');
      await menus('viewer-account');
      await open('/?__cf_access_message=unauthorized');
      expect('signed in, the stale mark leads to the clean Fleet', await read(() => location.pathname + location.search) === '/');
      await signOut();
      await open('/map/acme-widget.html');
      expect('after signing out the page is closed', await read(() => location.pathname) === '/signin');
      await page.goBack({ waitUntil: 'load' }).catch(() => {});
      expect('and the way back shows nothing private', !(await text()).includes('Tokens count finished stages'));
    },
    async limited() {
      await signIn(options.limited);
      const html = await read(() => document.documentElement.outerHTML);
      expect('a limited viewer sees the one project', html.includes('acme/widget') && html.includes('1 project you can see'));
      for (const no of [options.marker, 'hidden/', 'acme/docs']) expect(`limited: no ${no}`, !html.includes(no));
      await look('limited-fleet');
      await open('/map/acme-widget.html');
      await look('limited-project');
      const page2 = await read(() => document.documentElement.outerHTML);
      for (const no of [options.marker, 'hidden/', 'acme/docs']) expect(`limited, project page: no ${no}`, !page2.includes(no));
      for (const [path, got] of await asks(['/maps/acme/docs', '/api/events/acme/docs', '/maps/no/such'])) expect(`limited and ${path}`, got === 404, got);
      await signOut();
    },
    async admin() {
      await signIn(options.admin);
      for (const want of ['a[href="/global"]', 'a[href="/access"]', 'button[data-stop]', '#add']) expect(`admin has ${want}`, await count(want) > 0);
      await look('admin-fleet');
      await hierarchy('admin-fleet', true);
      await menus('admin-fleet');
      await themeRoundTrip('admin-fleet');
      await headerRows('admin-fleet');
      for (const [name, path] of [['admin-project', '/map/acme-widget.html'], ['admin-account', '/account'], ['admin-preview', '/access/preview']]) {
        await open(path);
        await look(name);
        await menus(name);
      }
      for (const [name, path] of [['admin-global', '/global'], ['admin-settings', '/project/acme/widget'], ['admin-json', '/json'], ['admin-agent', '/agent/developer']]) {
        await open(path);
        await lookAround(name);
      }
      expect('Users & access', await open('/access') === 200);
      await look('admin-people');
      await menus('admin-people');
      // Every one of these changes the throwaway home only.
      await page.click('[data-act=add]');
      await page.type('#tx-add [name=name]', 'rosa.diaz');
      await page.click('#tx-add [name=project][value="acme/docs"]');
      await page.click('#tx-add .btn.primary');
      const link = await until('the link', () => { const box = document.querySelector('#tx-new-code'); return box && !box.hidden && box.querySelector('[data-link]').textContent; }, [], 15000);
      hidden.push(link);
      expect('the link keeps its code behind the #', /^http:\/\/talos\.localhost:\d+\/enroll#name=rosa\.diaz&code=/.test(link));
      await open('/access');
      expect('the link is not shown again', !(await read(() => document.documentElement.outerHTML)).includes(link.split('code=')[1]));
      expect('the new person is there', await count('tr[data-user="rosa.diaz"]') === 1);
      const before = await read(() => performance.timeOrigin);
      await page.select('select[data-act=project][data-slug="acme/docs"]', 'private');
      await until('the page to load again', (old) => performance.timeOrigin !== old && document.readyState === 'complete', [before], 15000);
      expect('a project is private again', await read(() => document.querySelector('select[data-act=project][data-slug="acme/docs"]').value) === 'private');
      const own = await read(() => document.querySelector('select[data-act=role]').closest('tbody').querySelector('tr[data-user="ann"] select').dataset.id.length);
      expect('accounts have ids', own === 32);
      await page.select('tr[data-user="ann"] select[data-act=role]', 'viewer');
      const said = await until('the refusal', () => document.querySelector('#tx-problem').textContent, [], 15000);
      expect('the last admin stays', /last admin/i.test(said), said);
      await open('/access/preview');
      expect('the preview is the public page', (await text()).includes('Preview of the public page'));
      // The person who was invited, in a browser of their own while the admin is signed in.
      const admin = page;
      page = await person();
      await page.goto(link, { waitUntil: 'load' });
      expect('the code leaves the address at once', !(await read(() => location.href)).includes('code='));
      await page.type('#tx-enroll [name=password]', 'a phrase for the fixture 9');
      await page.type('#tx-enroll [name=again]', 'a phrase for the fixture 9');
      await page.click('#tx-enroll button');
      await at('/account');
      await open('/');
      const html = await read(() => document.documentElement.outerHTML);
      expect('the new viewer sees their project alone', html.includes('acme/docs') && !html.includes('acme/widget') && !html.includes('hidden/'));
      await signOut();
      await page.goto('about:blank');
      await page.goto(link, { waitUntil: 'load' });
      await page.type('#tx-enroll [name=password]', 'a phrase for the fixture 9');
      await page.type('#tx-enroll [name=again]', 'a phrase for the fixture 9');
      await page.click('#tx-enroll button');
      expect('the link works once', /did not work/i.test(await until('the refusal of the used link', () => document.querySelector('#tx-enroll .tx-error').textContent, [], 15000)));
      page = admin;
      await page.bringToFront();
      expect('the admin is still signed in after somebody else signed in and out', await open('/access') === 200 && await read(() => location.pathname) === '/access');
      expect('and sees the new person', /rosa\.diaz/.test(await text()));
      await signOut();
    },
    async history() {
      const rows = () => until('the finished runs', () => document.querySelectorAll('#h-rows > li').length, [], 15000);
      for (const [name, want] of [[options.admin, 4], [options.viewer, 4], [options.limited, 2]]) {
        page = await person();
        await signIn(name);
        await page.click('a[data-tab=run]');
        await at('/history');
        const got = await rows();
        expect(`${name} sees ${want} finished runs`, got === want, got);
        const html = await read(() => document.documentElement.outerHTML);
        if (want === 2) for (const no of [options.marker, 'hidden/', '4242', 'acme/docs']) expect(`limited, run history: no ${no}`, !html.includes(no));
        expect(`${name}: no control on the run history`, await count('button[data-stop], [data-forget], #history form') === 0);
        await page.click('#h-rows > li .h-more');
        await until('the details', () => !!document.querySelector('.h-body .h-facts li'), [], 15000);
        await page.click('.h-log button');
        const log = await until('the log', () => document.querySelector('.h-log pre')?.textContent, [], 15000);
        expect(`${name} reads the log of the newest run`, log.includes('log of acme/widget'), log);
        if (want === 2) await look('limited-history');
        if (name === options.admin) { await look('admin-history'); await menus('admin-history'); }
        if (name === options.viewer) await look('viewer-history');
        await signOut();
      }
      await open('/history');
      expect('signed out, the run history leads to the sign-in', await read(() => location.pathname) === '/signin');
      for (const [path, got] of await asks(['/history', '/history.js', '/history.css', '/api/history', '/api/history/log?run=' + 'x'.repeat(24)])) expect(`a visitor and ${path}`, got === 401, got);
    },
    async passkey() {
      let cdp;
      try {
        cdp = await (page.createCDPSession ? page.createCDPSession() : page.target().createCDPSession());
        await cdp.send('WebAuthn.enable');
        await cdp.send('WebAuthn.addVirtualAuthenticator', { options: { protocol: 'ctap2', transport: 'internal', hasResidentKey: true, hasUserVerification: true, isUserVerified: true, automaticPresenceSimulation: true } });
      } catch (error) {
        out.skipped.push(clean(`passkey: this browser takes no virtual authenticator (${error})`));
        return;
      }
      await signIn(options.viewer);
      await open('/account');
      const before = await read(() => performance.timeOrigin);
      await page.click('[data-act=passkey-new]');
      await until('the passkey to be saved', (old) => performance.timeOrigin !== old && document.readyState === 'complete', [before], 20000);
      expect('the passkey is on the page', (await text()).includes('Test device'));
      await signOut();
      await open('/signin');
      await page.click('#tx-passkey');
      await at('/');
      await stillLocal('a sign-in with a passkey');
      expect('the passkey signs in', (await text()).includes(options.viewer));
      await signOut();
      await cdp.send('WebAuthn.disable');
    },
    async live() {
      // A page that is open follows, and goes to the sign-in when its sign-in ends.
      await signIn(options.viewer);
      const cookies = await page.cookies(away);
      await sleep(2500);
      expect('an open page stays', await read(() => location.pathname) === '/');
      await page.deleteCookie(...cookies.map(({ name, domain, path }) => ({ name, domain, path })));
      await until('the page to leave when the sign-in is gone', () => !document.body.innerText.includes('with no controls or settings') && document.readyState === 'complete', [], 15000);
      expect('without the cookie the private page is gone', !(await text()).includes('Tokens count finished stages'));
      // The same when somebody ends the sign-in on the server and this browser goes on sending its cookie.
      for (const [path, words] of [['/', 'with no controls or settings'], ['/map/acme-widget.html', 'merged elsewhere'], ['/account', 'Where you are signed in'], ['/history', 'Nothing here changes a run']]) {
        page = await person();
        await signIn(options.viewer);
        await open(path);
        const first = page;
        expect(`${path} is open`, (await text()).includes(words));
        page = await person();
        await signIn(options.viewer);
        await open('/account');
        const before = await read(() => performance.timeOrigin);
        await page.click('[data-act=signout-others]');
        await until('the others to be signed out', (old) => performance.timeOrigin !== old && document.readyState === 'complete', [before], 15000);
        await signOut();
        page = first;
        await page.bringToFront();
        expect(`${path}: the browser still has its cookie`, (await page.cookies(away)).length === 1);
        await until(`${path} to leave when the sign-in is ended elsewhere`, (gone) => !document.body.innerText.includes(gone) && document.readyState === 'complete', [words], 15000);
        await until(`${path} to become another page`, (want) => location.pathname === want && document.readyState === 'complete', [path === '/' ? '/' : '/signin'], 15000);
      }
    },
  };

  for (const name of options.phases || Object.keys(PHASES)) {
    if (!Object.hasOwn(PHASES, name)) { expect(`phase ${name}`, false, `unknown; there are ${Object.keys(PHASES).join(', ')}`); continue; }
    out.ran.push(name);
    try {
      if (!desk) await operator();
      page = await person();  // nobody inherits a cookie from the phase before
      await PHASES[name]();
    } catch (error) { expect(`phase ${name}`, false, String(error)); }
  }
  expect('no script error on any page', errors.length === 0, errors.slice(0, 5));
  if (desk) await stillLocal('everything').catch((error) => expect('the operator at the end', false, String(error)));
  for (const jar of jars) await jar.close().catch(() => {});
  out.ok = out.failed.length === 0;
  return out;
}

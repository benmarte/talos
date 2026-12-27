async ({ page }, options = {}) => {
  // The release (stable) and native UIs in a real Chromium, side by side: layout, then behavior.
  //
  // One async function expression for browser.tab.run(). `page` is a Puppeteer Page. It only uses
  // the page as a person would (goto, wheel, click, keys, select) and reads it with evaluate(). It
  // opens no tab, sets no DOM, storage or scroll position, and goes only to the links in `options`, which are the `bookmarks`
  // file of `go_ui_browser.py serve`, or of `go_ui_parity.py --inspect` (then the read-only sides
  // are reported as skipped). Those links hold tokens: nothing returned here does.
  //
  // options: the bookmarks, plus
  //   phases    any of the names in PHASES below; without it, every phase that needs no fixture step
  //   sides     for 'readonly' and 'live', the sides to do now; without it, all of them
  //   shots     an existing private directory for PNG files; without it, no picture is taken
  //   view      {side, path, width, height, scheme}: leave the page there to be looked at (phase 'view')
  //   tolerance CSS pixels two boxes may differ by (default 2)
  // Returns {ok, passed, failed, review, known, skipped, shots, ran}: plain JSON, short texts.
  const SIDES = ['stable', 'native', 'readonly', 'remote', 'stableRemote'];
  const only = (list) => list.filter((side) => !options.sides || options.sides.includes(side));
  const NEAR = options.tolerance ?? 2;
  const WIDE = { width: 1440, height: 900 }, PHONE = { width: 390, height: 844 };
  const FLEET = '/', MAP = '/map/acme-widget.html', IDLE = '/map/acme-idle.html', GLOBAL = '/global';
  const PROJECT = '/project/acme/widget', AGENT = '/agent/qa?project=acme%2Fwidget';
  const RAW = '/json?project=acme%2Fwidget', RAW_GLOBAL = '/json?file=global';
  const PAGES = { fleet: FLEET, map: MAP, 'map-idle': IDLE, global: GLOBAL, project: PROJECT,
    'project-idle': '/project/acme/idle', agent: AGENT, raw: RAW, 'raw-global': RAW_GLOBAL };
  const DECK = ['ticker', 'hero', 'kpis', 'pipeline', 'lanes', 'needs', 'throughput', 'tokens', 'gates', 'quality'];
  // The fixture's made-up URL passwords. The release's raw editor shows one on each raw page.
  const SECRETS = ['user:secret@', 'user:hidden@', 'private-report-text'];
  const tokens = SIDES.map((name) => /[?&]t=([^&]+)/.exec(options[name] || '')?.[1]).filter(Boolean);

  const out = { ok: false, passed: 0, failed: [], review: [], known: [], skipped: [], shots: [], ran: [] };
  const clean = (value) => {
    let text = typeof value === 'string' ? value : JSON.stringify(value) ?? String(value);
    for (const one of [...tokens, ...SECRETS]) text = text.split(one).join('[hidden]');
    text = text.replace(/([?&]t=)[^\s"'&)]+/g, '$1[hidden]').replace(/\b[a-f0-9]{40,}\b/g, '[hidden]');
    if (options.root) text = text.split(options.root).join('$BOX');
    return text.length > 420 ? text.slice(0, 420) + '…' : text;
  };
  const note = (list, id, detail) => list.push(detail === undefined ? clean(id) : `${clean(id)}: ${clean(detail)}`);
  const expect = (id, ok, detail) => {
    if (ok) out.passed += 1;
    else note(out.failed, id, detail ?? 'not so');
    return !!ok;
  };
  // Lists of names and of sizes in CSS pixels, a size within the tolerance.
  const close = (a, b) => Array.isArray(a) && Array.isArray(b) ? a.length === b.length && a.every((one, i) => close(one, b[i]))
    : typeof a === 'number' && typeof b === 'number' ? Math.abs(a - b) <= NEAR : a === b;
  // The same observation on both sides.
  const same = (id, left, right) => expect(`${id} (stable = native)`, JSON.stringify(left) === JSON.stringify(right),
    `stable ${clean(left)} | native ${clean(right)}`);

  // ── driving the page ──────────────────────────────────────────────────────
  let current = null;
  const origin = (side) => /^http:\/\/[^/]+/.exec(options[side])[0];
  const answers = new Map();  // address -> status, as the browser got it
  const sleep = (ms) => typeof setTimeout === 'function' ? new Promise((done) => setTimeout(done, ms))
    : page.evaluate((wait) => new Promise((done) => { window.setTimeout(done, wait); }), ms);

  // evaluate(), again when the page was just being replaced. No waitForFunction(): it compiles its
  // function in the page, which the pages' own Content-Security-Policy may refuse.
  async function read(look, ...args) {
    for (let tries = 0; ; tries += 1) {
      try {
        return await page.evaluate(look, ...args);
      } catch (error) {
        if (tries > 20 || !/context|navigat|detached|Cannot find/i.test(String(error))) throw error;
        await sleep(100);
      }
    }
  }
  async function until(what, look, args = [], wait = 8000) {
    const end = Date.now() + wait;
    for (;;) {
      const found = await read(look, ...args);
      if (found) return found;
      if (Date.now() > end) throw new Error(`waited for ${what}`);
      await sleep(100);
    }
  }
  // Every local server sets the same cookie on 127.0.0.1, whatever its port: a side is entered
  // through its own link each time.
  async function enter(side) {
    if (current === side) return;
    current = null;
    const reply = await page.goto(options[side], { waitUntil: 'load', timeout: 20000 });
    if (reply && reply.status() !== 200) throw new Error(`the link of ${side} answers ${reply.status()}`);
    if (/[?&]t=/.test(page.url())) throw new Error(`the link of ${side} stays in the address`);
    current = side;
  }
  async function open(side, path) {
    await enter(side);
    const to = origin(side) + path;
    try {
      const reply = await page.goto(to, { waitUntil: 'load', timeout: 20000 });
      return reply ? reply.status() : 200;
    } catch (error) {
      // Chromium shows a page of its own for a refusal without a body, and goto() then fails.
      if (/ERR_HTTP_RESPONSE_CODE_FAILURE/.test(String(error))) return answers.get(to) ?? 'refused';
      throw error;
    }
  }
  const refused = (status) => status === 'refused' || status >= 400;
  const here = () => read(() => location.pathname + location.search);
  const arrive = (path) => until(`the page ${path}`, (want) =>
    location.pathname + location.search === want && document.readyState === 'complete', [path]);
  const born = () => read(() => performance.timeOrigin);
  const reborn = (before) => until('the page to load again', (old) =>
    performance.timeOrigin !== old && document.readyState === 'complete', [before], 15000);

  // Where to press an element, and how to turn the wheel when it is not free there: below or above
  // the window, inside a box that scrolls, or under a bar that stays in place (the header at the top,
  // the save bar at the bottom). It only looks; nothing on the page is touched.
  const aim = (selector) => {
    const el = document.querySelector(selector);
    if (!el) return null;
    const wide = document.documentElement.clientWidth, high = innerHeight;
    const rect = Array.from(el.getClientRects()).find((one) => one.width > 0 && one.height > 0) || el.getBoundingClientRect();
    const middle = [rect.x + rect.width / 2, rect.y + rect.height / 2];
    const over = (x, y) => document.elementFromPoint(x, y);
    const takes = (x, y) => {
      const top = over(x, y), label = top && top.closest('label');
      return !!top && (el.contains(top) || !!label && label.control === el);
    };
    const name = (top) => !top ? 'nothing' : top.tagName.toLowerCase() + (top.id ? '#' + top.id : '')
      + (typeof top.className === 'string' && top.className ? '.' + top.className.trim().split(/\s+/).join('.') : '');
    const inWindow = middle[0] >= 0 && middle[0] < wide && middle[1] >= 0 && middle[1] < high;
    const found = { point: middle, free: takes(...middle), under: inWindow ? name(over(...middle)) : null, at: [rect.x, rect.y], turn: null, beside: null,
      inBar: !!over(...middle)?.closest('#savebar') };
    if (found.free) return found;
    // Another part of it that shows, for when no scrolling helps.
    for (const dy of [0.5, 0.2, 0.8]) for (const dx of [0.2, 0.8, 0.05, 0.95, 0.35, 0.65]) {
      const x = rect.x + rect.width * dx, y = rect.y + rect.height * dy;
      if (!found.beside && x > 0 && x < wide && y > 0 && y < high && takes(x, y)) found.beside = [x, y];
    }
    const scroller = (from, down) => {
      for (let up = from; up && up !== document.body && up !== document.documentElement; up = up.parentElement) {
        const style = getComputedStyle(up);
        if (down ? /auto|scroll/.test(style.overflowY) && up.scrollHeight > up.clientHeight + 1
          : /auto|scroll/.test(style.overflowX) && up.scrollWidth > up.clientWidth + 1) return up;
      }
      return null;
    };
    // The part of the window that no bar covers, in the columns of the element.
    let top = 0, bottom = high, held = false;
    for (let up = el; up; up = up.parentElement) if (getComputedStyle(up).position === 'fixed') held = true;
    for (const one of document.querySelectorAll('body *')) {
      const { position, pointerEvents } = getComputedStyle(one);
      if (position !== 'fixed' && position !== 'sticky' || pointerEvents === 'none' || one.contains(el) || el.contains(one)) continue;
      const box = one.getBoundingClientRect();
      if (!(box.width > 0 && box.height > 0) || box.bottom <= 0 || box.top >= high || box.right <= rect.left || box.left >= rect.right) continue;
      if (position === 'sticky' && box.top > 1) continue;  // not at the edge now
      if (box.top + box.bottom < high) top = Math.max(top, box.bottom);
      else bottom = Math.min(bottom, box.top);
    }
    const goal = top < bottom ? (top + bottom) / 2 : high / 2;
    const inner = scroller(el.parentElement, true), across = scroller(el.parentElement, false);
    const cut = inner && inner.getBoundingClientRect();
    const hidden = !!cut && (middle[1] < cut.top || middle[1] > cut.bottom);
    // The wheel turns what is under the mouse: inside the box, or on a plain place of the page.
    if (hidden) {
      const y = (Math.max(cut.top, top) + Math.min(cut.bottom, bottom)) / 2, x = cut.x + cut.width / 2;
      if (inner.contains(over(x, y))) return Object.assign(found, { turn: { x, y, deltaX: 0, deltaY: middle[1] - y } });
    }
    const plain = (sideways) => {
      const rows = [goal, (goal + top) / 2, (goal + bottom) / 2, top + 4, bottom - 4];
      for (const y of rows) for (const x of [wide - 6, 6, wide / 2, wide / 4, wide * 0.75]) {
        const there = over(x, y);
        if (there && !there.closest('input,select,textarea') && !scroller(there, !sideways)) return [x, y];
      }
      return null;
    };
    if (middle[0] < 0 || middle[0] >= wide || across && (middle[0] < across.getBoundingClientRect().left || middle[0] > across.getBoundingClientRect().right)) {
      const box = across && across.getBoundingClientRect();
      const spot = box ? [box.x + box.width / 2, Math.min(Math.max(middle[1], top + 4), bottom - 4)] : plain(true);
      if (spot) return Object.assign(found, { turn: { x: spot[0], y: spot[1], deltaX: middle[0] - (box ? spot[0] : wide / 2), deltaY: 0 } });
    }
    const spot = held ? null : plain(false), far = (hidden ? (cut.top + cut.bottom) / 2 : middle[1]) - goal;
    if (spot && Math.abs(far) >= 2) found.turn = { x: spot[0], y: spot[1], deltaX: 0, deltaY: far };
    return found;
  };
  // Turns the wheel once, and waits until the page stands still. False when nothing moved.
  async function wheel(selector, { at, turn }) {
    await page.mouse.move(turn.x, turn.y);
    await page.mouse.wheel({ deltaX: turn.deltaX, deltaY: turn.deltaY });
    let last = null;
    for (let i = 0; i < 40; i += 1) {
      await sleep(60);
      const now = (await read(aim, selector))?.at;
      if (i > 2 && JSON.stringify(now) === JSON.stringify(last)) break;
      last = now;
    }
    return !!last && (Math.abs(last[0] - at[0]) > 0.5 || Math.abs(last[1] - at[1]) > 0.5);
  }
  // A press with the mouse, the way a person gets there: the wheel until the element is free, then a
  // click on it. An element that stays covered is a failure of the check that needed it.
  const cleared = new Map();
  async function click(selector) {
    await page.waitForSelector(selector, { visible: true, timeout: 5000 });
    let seen = await read(aim, selector);
    const under = seen?.under, turns = [];
    for (let tries = 0; tries < 8 && seen && !seen.free && seen.turn; tries += 1) {
      turns.push(seen.turn.deltaY);
      const moved = await wheel(selector, seen);
      seen = await read(aim, selector);
      if (!moved) break;
    }
    if (!seen) throw new Error(`${selector} is gone`);
    if (!seen.free && !seen.beside && seen.inBar && await read(() => document.querySelector('#pending')?.hidden === false)) {
      // The open list of pending changes fills the window: a person closes it first.
      note(out.review, `${current} ${await here()} ${selector}`, 'only free once "Pending changes" is closed');
      await click('#show-pending');
      return click(selector);
    }
    if (!seen.free) {
      if (!seen.beside) throw new Error(`${selector} cannot be pressed: ${seen.under ?? 'it is outside the window'}${seen.under ? ' is over it' : ''}, after scrolling too`);
      note(out.review, `${current} ${await here()} ${selector}`, `its middle stays under ${seen.under}; pressed beside that`);
    } else if (under && turns.length) {
      cleared.set(`${selector} under ${under}`, (cleared.get(`${selector} under ${under}`) || 0) + 1);
    }
    await page.mouse.click(...(seen.free ? seen.point : seen.beside));
  }
  const press = async (key, times = 1) => { for (let i = 0; i < times; i += 1) await page.keyboard.press(key); };
  // Replaces a field's text with keys alone, wherever the click put the caret, on any system.
  async function retype(selector, text) {
    await click(selector);
    const length = await read((one) => document.querySelector(one).value.length, selector);
    await press('Backspace', length);
    await press('Delete', length);
    if (text) await page.keyboard.type(text);
  }
  // A click on the page itself: nothing that acts, and no open menu, is under the point.
  async function clickAway() {
    const point = await read(() => {
      for (let y = innerHeight - 12; y > 0; y -= 14) {
        for (let x = innerWidth - 12; x > 0; x -= 40) {
          const el = document.elementFromPoint(x, y);
          if (el && !el.closest('a,button,input,select,textarea,summary,label,details[open],#savebar,tr[draggable]')) return [x, y];
        }
      }
      return null;
    });
    if (!point) throw new Error('no free point on the page');
    await page.mouse.click(point[0], point[1]);
  }
  const isOpen = (selector) => read((one) => !!document.querySelector(one)?.open, selector);
  async function fold(selector, want = true) {
    if (await isOpen(selector) !== want) await click(`${selector} > summary`);
    await until(`${selector} to ${want ? 'open' : 'close'}`, (one, open) => document.querySelector(one).open === open, [selector, want]);
  }
  // The words that show in an element, without the running times: those count on by themselves.
  const textOf = (selector) => read((one) => {
    const el = document.querySelector(one), words = [];
    const walk = el && document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
    while (walk && walk.nextNode()) {
      const parent = walk.currentNode.parentElement;
      if (!parent.closest('style,script,textarea,[data-since]') && (!parent.checkVisibility || parent.checkVisibility())) words.push(walk.currentNode.data);
    }
    return words.join(' ').replace(/\s+/g, ' ').trim();
  }, selector);
  const seen = (selector) => read((one) => {
    const el = document.querySelector(one);
    const box = el && el.getBoundingClientRect();
    return !!el && box.width > 0 && box.height > 0 && (!el.checkVisibility || el.checkVisibility({ checkVisibilityCSS: true }));
  }, selector);
  // What go_ui_parity.py makes equal too: a path in the sandbox, and the spelling of the command.
  const spelling = (text) => text.replace(/bash ~\/\.talos\/scripts\/talos\.sh/g, 'talos').replace(/talos\.sh /g, 'talos ')
    .replace(/pipeline-config\.sh --show/g, 'talos config show').replace(/pipeline-agent\.sh --resolve-roles/g, 'talos agents --resolve-roles');
  const plain = (text) => spelling(String(text)).split(options.root ?? '\u0000').join('$BOX')
    .replace(/\$BOX\/(stable|native|readonly|remote|stableRemote)\b/g, '$BOX');
  async function size(view) {
    await page.setViewport({ ...view, deviceScaleFactor: 1 });
  }
  async function scheme(value) {
    if (page.emulateMediaFeatures) await page.emulateMediaFeatures([{ name: 'prefers-color-scheme', value },
      { name: 'prefers-reduced-motion', value: 'reduce' }]);
  }
  async function shot(name) {
    if (!options.shots || /raw/.test(name)) return;  // the release's raw page shows a password
    // Not the whole length of the open editors: Chromium does not draw a page that tall.
    await page.screenshot({ path: `${options.shots}/${name}.png`, fullPage: !name.startsWith('folds') });
    out.shots.push(name);
  }

  // ── reading the page: each function runs in the page, on its own ──────────
  const measure = () => {
    const shown = (el) => {
      const box = el.getBoundingClientRect();
      return box.width > 0 && box.height > 0 && (!el.checkVisibility || el.checkVisibility({ checkVisibilityCSS: true }));
    };
    const spelled = /bash ~\/\.talos\/scripts\/talos\.sh|talos\.sh |pipeline-config\.sh --show|pipeline-agent\.sh --resolve-roles/;
    const width = document.documentElement.clientWidth;
    const LANDMARK = '[data-part],[data-piece],body > header,main,aside,nav,main > details';
    const times = {}, marks = [], boxes = [];
    for (const el of document.querySelectorAll(LANDMARK)) {
      const base = el.dataset.part || (el.dataset.piece && 'piece ' + el.dataset.piece)
        || el.tagName.toLowerCase() + (el.id ? '#' + el.id : el.classList[0] ? '.' + el.classList[0] : '');
      times[base] = (times[base] || 0) + 1;
      const name = times[base] > 1 ? `${base} (${times[base]})` : base;
      const box = el.getBoundingClientRect(), style = getComputedStyle(el), on = shown(el);
      // display:contents has no box of its own; its text still counts. Words are taken from the
      // innermost landmarks, the ones in closed menus too. A spelling only counts where it shows.
      const copy = [], leaf = !el.querySelector(LANDMARK);
      let command = false;
      const walk = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
      while (walk.nextNode()) {
        const parent = walk.currentNode.parentElement, words = walk.currentNode.data;
        if (leaf && !parent.closest('style,script,textarea,[data-since]')) copy.push(words);
        command ||= spelled.test(words) && shown(parent);
      }
      const text = leaf ? copy.join(' ').replace(/\s+/g, ' ').trim() : null;
      // A landmark with display:contents has no box, so its content is measured instead.
      let inside = null;
      if (style.display === 'contents' && el.childNodes.length) {
        const range = document.createRange();
        range.selectNodeContents(el);
        const all = range.getBoundingClientRect();
        inside = { w: all.width, h: all.height };
      }
      marks.push({ name, on, inside, x: box.x + scrollX, y: box.y + scrollY, w: box.width, h: box.height,
        ink: style.color, paper: style.backgroundColor, font: style.fontSize,
        text, spelled: command });
      if (el.dataset.part && on && el.parentElement.closest('[data-part]') === null) boxes.push([name, box]);
    }
    const clipped = (el) => {
      for (let up = el.parentElement; up && up !== document.body; up = up.parentElement) {
        if (/auto|scroll|hidden|clip/.test(getComputedStyle(up).overflowX)) return true;
      }
      return false;
    };
    const out = [], cut = [];
    for (const el of document.body.querySelectorAll('*')) {
      if (el.closest('svg') && el.tagName !== 'svg' || !shown(el)) continue;
      const box = el.getBoundingClientRect(), style = getComputedStyle(el);
      const name = () => (el.closest('[data-part]')?.dataset.part || 'page') + ' ' + el.tagName.toLowerCase()
        + (el.id ? '#' + el.id : '') + (el.classList[0] ? '.' + el.classList[0] : '');
      if ((box.right + scrollX > width + 1 || box.left + scrollX < -1) && style.position !== 'fixed' && !clipped(el)) out.push(name());
      if (!el.children.length && el.textContent.trim() && el.tagName !== 'TEXTAREA' && el.scrollWidth > el.clientWidth + 1
        && el.clientWidth > 1 && /hidden|clip/.test(style.overflowX)) cut.push(name());
    }
    const laps = [];
    boxes.forEach(([name, a], i) => boxes.slice(i + 1).forEach(([other, b]) => {
      const x = Math.min(a.right, b.right) - Math.max(a.left, b.left), y = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top);
      if (x > 1 && y > 1) laps.push(`${name} / ${other}`);
    }));
    return { title: document.title, width, wide: document.documentElement.scrollWidth, tall: document.documentElement.scrollHeight,
      port: { rows: Array.from(document.querySelectorAll('[data-key="dashboard.port"]'), (row) => row.outerHTML),
        rest: /\b7410\b/.test(Array.from(document.querySelectorAll('[data-key="dashboard.port"]')).reduce((all, row) => all.split(row.outerHTML).join(''), document.documentElement.outerHTML)) },
      marks, out: [...new Set(out)], cut: [...new Set(cut)], laps, styled: getComputedStyle(document.body).fontFamily !== '' && document.styleSheets.length > 0 };
  };

  // Everything on a page that could edit, or that leads to where one edits. A read-only page keeps its
  // theme switch, its links between dashboards, links inside the page and links to the provider.
  const editing = () => {
    const found = [];
    const add = (kind, el) => {
      const box = el.getBoundingClientRect();
      const words = (el.getAttribute('aria-label') || el.textContent || el.getAttribute('placeholder') || '').replace(/\s+/g, ' ').trim().slice(0, 40);
      found.push(`${kind} "${words}"${box.width > 0 && box.height > 0 ? ' shown' : ''}${el.disabled ? ' disabled' : ''}`);
    };
    for (const el of document.querySelectorAll('a[href]')) {
      const to = new URL(el.getAttribute('href'), location.href);
      const inside = to.origin === location.origin;
      const allowed = inside ? to.pathname === '/' || /^\/maps?\//.test(to.pathname) : to.protocol === 'https:';
      if (!allowed || inside && to.hash === '#add') add('link ' + (inside ? to.pathname + to.search + to.hash : to.protocol), el);
    }
    for (const el of document.querySelectorAll('button')) if (!el.closest('[data-piece="theme"]')) add(el.dataset.stop ? 'stop button' : 'button', el);
    for (const el of document.querySelectorAll('input,select,textarea')) if (el.type !== 'search') add(el.tagName.toLowerCase(), el);
    for (const el of document.querySelectorAll('form')) add('form ' + (el.getAttribute('action') || ''), el);
    for (const el of document.querySelectorAll('[contenteditable],[draggable="true"],#savebar,#savebar [data-part]')) add(el.id || 'editable ' + el.tagName.toLowerCase(), el);
    // How to start a run is for the one who runs things here, so a page that only shows leaves it out.
    for (const el of document.querySelectorAll('details')) {
      if (/^Run (the|this project's) queue$/.test(el.querySelector('summary')?.getAttribute('aria-label') || '') || /Runs start in a terminal/.test(el.textContent)
        && !el.querySelector('details')) add('run hint', el.querySelector('summary'));
    }
    if (document.body.dataset.csrf) found.push('a write token on the page');
    return found;
  };
  const kinds = (list) => {
    const counts = {};
    for (const one of list) { const kind = one.replace(/ (shown|disabled)/g, ''); counts[kind] = (counts[kind] || 0) + 1; }
    return Object.entries(counts).map(([kind, n]) => n > 1 ? `${kind} ×${n}` : kind);
  };
  // The same for a whole settings page: numbers, not names.
  const tally = (list) => {
    const counts = {};
    for (const one of list) {
      const kind = one.startsWith('link') ? 'link to settings' : one.replace(/ ".*"/, '').replace(/ shown/, '');
      counts[kind] = (counts[kind] || 0) + 1;
    }
    return Object.entries(counts).map(([kind, n]) => `${n} × ${kind}`).join(', ');
  };
  const bar = () => read(() => {
    const bar = document.querySelector('#savebar'), save = document.querySelector('#save');
    return { shown: !!bar && !bar.hidden, words: document.querySelector('#savebar-text')?.textContent ?? '',
      live: bar?.dataset.live, save: save ? save.textContent : null, off: save ? save.disabled : null,
      drafts: JSON.parse(sessionStorage.getItem('talos-draft') || '[]').length };
  });
  const pending = async () => {
    if (await read(() => document.querySelector('#pending').hidden)) await click('#show-pending');
    return read(() => Array.from(document.querySelectorAll('#pending li'),
      (li) => (li.querySelector('.gate') ? '[gate] ' : '') + li.querySelector('code').textContent));
  };
  // A raw page checks its file by itself: a timer, then POST /json/check, and only the answer fills #problems
  // and #checks and words Save, all in one go. The load event waits for none of that, and the two servers
  // take their own time. So nothing on a raw page is read before this has returned: the browser has the
  // whole answer, it is a 200, and the lists show it. It asks one page about itself, never the other side.
  // The browser's own list of requests starts anew with each page, so no earlier page's answer counts. An
  // answer that is an error, or that does not come, is thrown.
  async function validated(wait = 20000) {
    const end = Date.now() + wait;
    for (;;) {
      const now = await read(() => {
        const words = (list) => Array.from(document.querySelectorAll(`${list} > li`), (li) => li.textContent);
        return { problems: words('#problems'), checks: words('#checks'),
          answers: performance.getEntriesByType('resource').filter((one) => new URL(one.name).pathname === '/json/check' && one.responseEnd > 0)
            .map((one) => one.responseStatus ?? 'no status') };
      });
      const refusal = now.checks.find((one) => one.startsWith('not checked: ')), bad = now.answers.find((one) => one !== 200);
      if (refusal !== undefined || bad !== undefined) {
        throw new Error(`the raw page's own check failed: ${[bad !== undefined && `answer ${bad}`, refusal].filter(Boolean).join(', ')}`);
      }
      if (now.answers.length && now.problems.length && now.checks.length) return;
      if (Date.now() > end) {
        throw new Error(`the raw page's own check did not end in ${wait / 1000} s: ${now.answers.length ? 'answered, but the lists are not filled' : 'no answer'}`);
      }
      await sleep(100);
    }
  }
  async function discard() {
    if (!(await read(() => !!document.querySelector('#discard') && !document.querySelector('#discard').disabled))) return;
    // An answer to the raw editor's check writes the draft back, also while Discard loads the page again.
    if (await read(() => !!document.querySelector('#raw'))) await validated();
    const before = await born();
    await click('#discard');
    await reborn(before);
  }

  // Runs a scenario on stable, then native, and compares what the two returned, name by name.
  async function pair(phase, scenario) {
    const traces = [];
    for (const side of ['stable', 'native']) {
      const trace = {};
      try {
        await enter(side);
        await scenario(side, (id, ok, detail) => expect(`${phase} ${side}: ${id}`, ok, detail),
          (id, value, near = false) => { trace[id] = { value, near }; });
      } catch (error) {
        expect(`${phase} ${side}: finished`, false, `${error && error.message || error} (at ${await here().catch(() => '?')})`);
        current = null;
      }
      traces.push(trace);
    }
    for (const id of new Set(traces.flatMap(Object.keys))) {
      const [left, right] = traces.map((trace) => trace[id]);
      if (!left || !right) expect(`${phase}: ${id}`, false, `seen on ${left ? 'stable' : 'native'} only`);
      else if (left.near) expect(`${phase}: ${id} (stable = native)`, close(left.value, right.value), `stable ${clean(left.value)} | native ${clean(right.value)}`);
      else same(`${phase}: ${id}`, left.value, right.value);
    }
  }

  // ── phases ────────────────────────────────────────────────────────────────
  // The one accepted difference in words, as take_port() in go_ui_parity.py has it: without a port of
  // one's own, native opens on 7410 where v0.29.0 took a free one, so one row of the global form names
  // that number, as the value and as the hint. Both rows are asked for whole, once, on that page
  // alone; the number anywhere else, or any other change to the row, fails.
  const PORT_ROW = (value) => '<tr data-key="dashboard.port"><th><code>dashboard.port</code></th><td>int</td><td><span class="value inherited">'
    + `${value}</span></td><td>default</td><td><span class="edit" data-file="global" data-path="dashboard.port" data-type="int">`
    + `<input type="number" step="1" value="" placeholder="${value}"><button type="button" class="clear" title="remove from this file">`
    + '×</button></span></td></tr>';
  const PORT_WORDS = (value) => ` dashboard.port int ${value} default × `;
  function takePort(id, isGlobal, left, right) {
    const want = (value) => ({ rows: isGlobal ? [PORT_ROW(value)] : [], rest: false });
    const exact = expect(`${id}: dashboard.port, exactly "unset" on stable`, JSON.stringify(left.port) === JSON.stringify(want('unset')), left.port)
      & expect(`${id}: dashboard.port, exactly "7410" on native`, JSON.stringify(right.port) === JSON.stringify(want('7410')), right.port);
    if (!exact || !isGlobal) return;
    const [a, b] = [[left, 'unset'], [right, '7410']].map(([one, value]) => one.marks.filter((mark) => (mark.text || '').includes(PORT_WORDS(value))));
    const once = (marks, value) => marks.length === 1 && marks[0].text.split(PORT_WORDS(value)).length === 2;
    if (expect(`${id}: the words of that row, once on each side`, once(a, 'unset') && once(b, '7410') && a[0].name === b[0].name, [a.length, b.length])) {
      b[0].text = b[0].text.replace(PORT_WORDS('7410'), PORT_WORDS('unset'));
      note(out.known, `${id} ${b[0].name}`, 'dashboard.port says "unset" on stable and "7410" on native (asked for); the rest is compared');
    }
  }

  // The two sides' boxes, colors, visible words and overflow on one page.
  function compareLayout(id, left, right, isGlobal) {
    same(`${id} title`, left.title, right.title);
    takePort(id, isGlobal, left, right);
    const names = [left, right].map((one) => one.marks.map((mark) => mark.name + (mark.on ? '' : ' (not shown)')));
    if (!same(`${id} landmarks, in order`, ...names)) return;
    let moved = false, excused = false;
    const shorter = [];  // landmarks without a box whose content takes less or more height for a spelling
    left.marks.forEach((a, i) => {
      const b = right.marks[i];
      const off = ['x', 'w', 'h'].filter((key) => Math.abs(a[key] - b[key]) > NEAR);
      const words = a.text !== null && plain(a.text) !== plain(b.text);
      const detail = off.map((key) => `${key} ${a[key].toFixed(1)} → ${b[key].toFixed(1)}`).join(', ');
      if (words) {
        const [l, r] = [plain(a.text), plain(b.text)];
        let at = 0;
        while (l[at] === r[at]) at += 1;
        expect(`${id} ${a.name} words (stable = native)`, false, `"${l.slice(Math.max(0, at - 20), at + 60)}" | "${r.slice(Math.max(0, at - 20), at + 60)}"`);
      } else out.passed += 1;
      if (!off.length) out.passed += 1;
      else if (a.spelled && (excused = true)) note(out.review, `${id} ${a.name}`, `${detail}; it holds a command that is spelled "talos …" on native`);
      else expect(`${id} ${a.name} box (stable = native)`, false, detail);
      // Without a box of its own a landmark only shows in what follows it: so its content counts here.
      const grown = a.inside && b.inside ? ['w', 'h'].filter((key) => Math.abs(a.inside[key] - b.inside[key]) > NEAR) : [];
      if (grown.length) {
        const how = grown.map((key) => `${key} ${a.inside[key].toFixed(1)} → ${b.inside[key].toFixed(1)}`).join(', ');
        if (a.spelled) {
          shorter.push([a.name, b.inside.h - a.inside.h]);
          note(out.review, `${id} ${a.name}`, `its content: ${how}; it holds a command that is spelled "talos …" on native`);
        } else expect(`${id} ${a.name} content (stable = native)`, false, how);
      } else out.passed += 1;
      if (!moved && Math.abs(a.y - b.y) > NEAR) {
        moved = true;  // what follows moves with it
        const sum = shorter.reduce((all, [, one]) => all + one, 0);
        // Only the exact height that those contents lost or gained, never "some difference".
        if (shorter.length && Math.abs(b.y - a.y - sum) <= NEAR) {
          note(out.review, `${id} ${a.name}`, `starts at y ${a.y.toFixed(1)} → ${b.y.toFixed(1)}: by the height of ${shorter.map(([name]) => name).join(', ')}, ${sum.toFixed(1)} px`);
        } else if (excused) note(out.review, `${id} ${a.name}`, `starts at y ${a.y.toFixed(1)} → ${b.y.toFixed(1)}; the first that moved`);
        else expect(`${id} ${a.name} place (stable = native)`, false, `y ${a.y.toFixed(1)} → ${b.y.toFixed(1)}; the first that moved`);
      }
      const ink = [a.ink, a.paper, a.font].join(' '), other = [b.ink, b.paper, b.font].join(' ');
      expect(`${id} ${a.name} colors and type size (stable = native)`, ink === other, `${ink} → ${other}`);
    });
    for (const [what, a, b] of [['sticks out of the window', left.out, right.out], ['is cut off', left.cut, right.cut], ['overlap', left.laps, right.laps]]) {
      const added = b.filter((one) => !a.includes(one)), gone = a.filter((one) => !b.includes(one));
      expect(`${id}: nothing more ${what} on native`, !added.length, added.slice(0, 8));
      if (gone.length) note(out.review, `${id}: ${what} on stable only`, gone.slice(0, 8));
      const both = a.filter((one) => b.includes(one));
      if (both.length && what !== 'is cut off') note(out.review, `${id}: ${what} on both sides`, both.slice(0, 8));
    }
    const extra = [left, right].map((one) => one.wide - one.width);
    expect(`${id}: native scrolls sideways no more than stable`, extra[1] <= Math.max(0, extra[0]) + NEAR, `${extra[0]} px | ${extra[1]} px`);
    if (extra[0] > 1 && extra[1] > 1) note(out.review, `${id}: both sides scroll sideways`, `${extra[0]} px | ${extra[1]} px`);
  }
  // The phases that write need the fixture's run to be over.
  async function runsEnded(phase) {
    const ended = [];
    for (const side of ['stable', 'native']) { await open(side, PROJECT); ended.push((await bar()).live === 'false'); }
    if (!same(`${phase}: the run has ended`, ...ended)) return false;
    if (!ended[0]) note(out.skipped, phase, 'a run is going: run the fixture step "end-runs" first');
    return ended[0];
  }
  async function layout(names, view, label) {
    await size(view);
    const taken = { stable: {}, native: {} };
    for (const side of ['stable', 'native']) {
      for (const name of names) {
        const status = await open(side, PAGES[name]);
        if (status === 200 && (name === 'raw' || name === 'raw-global')) {
          const failure = await validated().then(() => null, (error) => `${error && error.message || error}`);
          if (failure !== null) { expect(`${label} ${name} ${side}: checked before it is compared`, false, failure); continue; }
        }
        if (!expect(`${label} ${name} ${side}: opens with its style sheet`, status === 200 && (taken[side][name] = await read(measure)).styled, status)) continue;
        await shot(`${label}-${name}-${side}`);
      }
    }
    for (const name of names) if (taken.stable[name] && taken.native[name]) compareLayout(`${label} ${name}`, taken.stable[name], taken.native[name], name === 'global');
  }

  const PHASES = {
    async desktop() { await layout(Object.keys(PAGES), WIDE, 'desktop'); },
    async phone() { await layout(Object.keys(PAGES), PHONE, 'phone'); await size(WIDE); },

    // The same pages with their folds open: every editor, and the menus one at a time.
    async folds() {
      await pair('folds', async (side, check, keep) => {
        for (const [name, view] of [['wide', WIDE], ['phone', PHONE]]) {
          await size(view);
          for (const path of [GLOBAL, PROJECT]) {
            await open(side, path);
            for (const part of ['#grp-agents-models', '#advanced']) await fold(`details.mc-fold:has(${part})`);
            const got = await read(measure);
            keep(`${name} ${path} folds`, got.marks.filter((one) => /mc-fold/.test(one.name)).map((one) => [one.name, one.w]), true);
            keep(`${name} ${path} sticks out`, got.out);
            keep(`${name} ${path} sideways`, got.wide > got.width + 1);
            await shot(`folds-${name}-${path.slice(1).replace(/\W/g, '-')}-${side}`);
          }
          await open(side, FLEET);
          for (const menu of ['details.picker', '#part-projects details:has(button[data-forget="acme/old"])', '[data-piece="turn-off"] details']) {
            await fold(menu);
            const box = await read((one) => {
              const panel = document.querySelector(one).lastElementChild.getBoundingClientRect();
              return { in: panel.left >= -1 && panel.right <= document.documentElement.clientWidth + 1, w: panel.width, h: panel.height };
            }, menu);
            check(`${name}: ${menu} opens inside the window`, box.in, box);
            keep(`${name} ${menu} size`, [box.w, box.h], true);
            await clickAway();
            await until(`${menu} to close`, (one) => !document.querySelector(one).open, [menu]);
          }
        }
      });
      await size(WIDE);
    },

    async fleet() {
      await size(WIDE);
      await pair('fleet', async (side, check, keep) => {
        await open(side, FLEET);
        const parts = await read(() => Array.from(document.querySelectorAll('[data-part]'), (el) => el.dataset.part));
        check('has every part', [...DECK, 'projects', 'add-project', 'config-files'].every((one) => parts.includes(one)), parts);
        for (const [group, chips] of [['data-range-chip', ['7D', '30D', '14D']], ['data-group-chip', ['profile', 'model', 'stage']]]) {
          for (const chip of chips) {
            await click(`a[${group}="${chip}"]`);
            const now = await read(() => Array.from(document.querySelectorAll('.mc-range,.mc-scores')).filter((el) => el.getBoundingClientRect().height > 0).map((el) => el.id));
            const want = (group === 'data-range-chip' ? 'range-' : 'by-') + chip.toLowerCase();
            check(`${chip} shows its chart`, now.includes(want), now);
            keep(`${chip} charts`, now);
          }
        }
        await click('[data-action="add-project"]');
        check('"Add a project" brings its form into view', await until('the form', () => {
          const box = document.querySelector('#add').getBoundingClientRect();
          return location.hash === '#add' && box.top >= -1 && box.bottom <= innerHeight + 1;
        }));
        // A path that is not a checkout: refused, and nothing is added. The folder button is never
        // pressed: it opens a dialog of the system.
        await retype('#add input[name="path"]', '/nonexistent/visual80');
        await press('Enter');
        keep('refusal of a bad path', plain(await until('a refusal', () => document.querySelector('#add .error').textContent.trim())));
        await retype('#add input[name="path"]', 'visual80');
        await press('Enter');
        await sleep(700);
        keep('refusal of a relative path', await read(() => document.querySelector('#add .error').textContent.trim()));
        check('a refused path leaves the page', await here() === FLEET);

        await open(side, FLEET);
        await fold('details.mc-legacy');
        check('the earlier layout opens', await seen('details.mc-legacy h2'));
        keep('earlier layout', plain(await textOf('details.mc-legacy')).length);
        await fold('details.mc-legacy', false);

        const more = '#part-projects details:has(button[data-forget="acme/old"])';
        await fold(more);
        check('the menu offers to remove the project', await seen(`${more} button[data-forget]`));
        await fold('[data-piece="turn-off"] details');
        check('opening one menu closes the other', !(await isOpen(more)));
        keep('turn off', plain(await textOf('[data-piece="turn-off"] .mc-pop')));
        await click('[data-piece="turn-off"] [data-menu-close]');
        check('Cancel closes it', !(await isOpen('[data-piece="turn-off"] details')));
      });
    },

    async navigation() {
      await size(WIDE);
      await pair('navigation', async (side, check, keep) => {
        const go = async (selector, path) => { await click(selector); await arrive(path); check(`${selector} opens ${path}`, true); };
        await open(side, FLEET);
        await go(`#part-projects a.btn[href="${MAP}"]`, MAP);
        await go('a.tab[data-tab="settings"]', PROJECT);
        await go('nav.side a[data-group="raw"]', RAW);
        await go('header a.btn.mini', PROJECT);
        await go('a.tab[data-tab="dashboard"]', MAP);
        await go('a.brand', FLEET);
        await go('a.tab[data-tab="global"]', GLOBAL);
        await go('nav.side a[data-group="raw"]', RAW_GLOBAL);
        await page.goBack({ waitUntil: 'load' });
        check('Back returns', await here() === GLOBAL);
        await open(side, MAP);
        await fold('details[data-piece="switcher"]');
        await go('details[data-piece="switcher"] a.item[title="acme/idle"]', IDLE);
        keep('switched to', await textOf('h1'));
        for (const path of ['/map/unlisted.html', '/project/acme/missing']) keep(path, await open(side, path));
      });
    },

    async picker() {
      await size(WIDE);
      await pair('picker', async (side, check, keep) => {
        for (const [path, want] of [[FLEET, MAP], [GLOBAL, PROJECT]]) {
          await open(side, path);
          await fold('details.picker');
          keep(`${path} list`, plain(await textOf('.picker .drop')));
          await click('#pick-search');
          await page.keyboard.type('wid');
          const rows = await until('one match', () => {
            const links = Array.from(document.querySelectorAll('#pick-list a'), (a) => a.getAttribute('href'));
            return links.length === 1 && links;
          });
          check(`${path} finds the project`, rows[0] === want, rows);
          keep(`${path} match`, plain(await textOf('#pick-title') + ' | ' + await textOf('#pick-list')));
          await page.keyboard.type('zzz');
          await until('no match', () => !document.querySelector('#pick-list a'));
          keep(`${path} no match`, await textOf('#pick-title'));
          await press('Backspace', 3);
          await until('the match again', () => document.querySelectorAll('#pick-list a').length === 1);
          await press('Tab');
          await press('Tab');
          const at = await read(() => document.activeElement.closest('#pick-list') ? document.activeElement.getAttribute('href') : document.activeElement.textContent);
          keep(`${path} second Tab reaches`, at);
          await clickAway();
          check(`${path} a click elsewhere closes it`, !(await isOpen('details.picker')));
        }
      });
    },

    async map() {
      await size(WIDE);
      await pair('map', async (side, check, keep) => {
        await open(side, MAP);
        const parts = await read(() => Array.from(document.querySelectorAll('[data-part]'), (el) => el.dataset.part));
        check('has every part', [...DECK, 'map-tiles', 'map-next', 'map-needs', 'map-flight', 'map-queue', 'map-merged', 'map-lanes', 'map-activity',
          'map-track', 'map-spend'].every((one) => parts.includes(one)), parts);
        keep('run pill', await textOf('[data-piece="run-pill"]'));
        for (const id of ['needs', 'flight', 'queue']) {
          await click(`a.kpi[href="#${id}"]`);
          check(`the ${id} tile brings its list into view`, await until(id, (one) => {
            const box = document.getElementById(one).getBoundingClientRect();
            return box.top < innerHeight && box.bottom > 0;
          }, [id]));
        }
        await click('a[data-range-chip="7D"]');
        check('7D shows its chart', await seen('#range-7d'));
        check('and the chosen chart only', !(await seen('#range-14d')));
        const earlier = '[data-part="map-activity"] details';
        await fold(earlier);
        keep('earlier activity', await textOf(earlier));
        await fold(earlier, false);
        keep('needs you', await textOf('#needs'));
        keep('queue', await textOf('#queue'));
      });
    },

    async settings() {
      await size(WIDE);
      await pair('settings', async (side, check, keep) => {
        for (const path of [GLOBAL, PROJECT]) {
          await open(side, path);
          for (const group of ['pipeline', 'agents-models', 'limits-spend', 'profiles']) {
            const id = (await read((one) => document.querySelector(`nav.side a[data-group="${one}"]`).getAttribute('href'), group)).slice(1);
            await click(`nav.side a[data-group="${group}"]`);
            await until(`${group} to be marked`, (one) => document.querySelector(`nav.side a[data-group="${one}"]`).getAttribute('aria-current') === 'true', [group]);
            check(`${path} the side menu opens ${group}`, await read((one) => {
              const box = document.getElementById(one).getBoundingClientRect();
              return box.height > 0 && box.top < innerHeight && box.bottom > 0;
            }, id));
          }
          keep(`${path} side menu`, plain(await textOf('nav.side')));
          await click('button[data-show-sources]');
          check(`${path} sources show on the deck`, await read(() => document.querySelector('.mc-stages-table').classList.contains('sources')));
          keep(`${path} deck sources`, plain(await textOf('.mc-stages-table')));
          await click('button[data-show-sources]');
          await fold('details.mc-fold:has(#grp-agents-models)');
          await click('#show-sources');
          keep(`${path} table sources`, plain(await textOf('#stages')));
          await click('#show-sources');
        }
        await click('input[data-filter="resolved"]');
        await page.keyboard.type('run.');
        const rows = await until('the filter', () => {
          const left = Array.from(document.querySelectorAll('#resolved-values tr')).filter((row) => !row.hidden).map((row) => row.dataset.resolvedKey);
          return left.length && left.every((key) => key.includes('run.')) && left;
        });
        keep('filtered values', rows);
        await open(side, AGENT);
        for (const pick of ['global', 'profile:local', 'project']) {
          await click(`button[data-pick="${pick}"]`);
          check(`the agent page shows ${pick}`, await read((one) => Array.from(document.querySelectorAll('[data-target]'))
            .every((el) => el.hidden === (el.dataset.target !== one)), pick));
        }
        keep('agent page', plain(await textOf('main')));
      });
    },

    // Edits that stay in the tab. Nothing here is saved.
    async drafts() {
      await size(WIDE);
      const lanes = '#sec-run .edit[data-path="run.max_lanes"]', auto = '#sec-merge .edit[data-path="merge.auto"]';
      await pair('drafts', async (side, check, keep) => {
        await open(side, GLOBAL);
        await discard();
        check('starts with no draft', !(await bar()).shown);
        await fold('details.mc-fold:has(#advanced)');
        await retype(`${lanes} input`, '2');
        let now = await bar();
        check('a typed value shows the save bar', now.shown && now.drafts === 1 && now.save === 'Save' && !now.off, now);
        keep('one change', plain(now.words));
        await click(`${auto} input`);
        now = await bar();
        check('a second change can be saved too', now.drafts === 2 && !now.off, now);
        const list = await pending();
        check('the gate is listed first', /^\[gate\] merge\.auto/.test(list[0]), list);
        keep('pending changes', list);
        await shot(`drafts-global-${side}`);

        await open(side, FLEET);
        await open(side, GLOBAL);
        check('the draft survives a visit elsewhere', (await bar()).drafts === 2 && await read((one) =>
          document.querySelector(one).value === '2' && document.querySelector(one).parentElement.classList.contains('dirty'), `${lanes} input`));
        await fold('details.mc-fold:has(#advanced)');
        await click(`${lanes} .clear`);
        check('× takes the change back', (await bar()).drafts === 1, await bar());
        await click(`${lanes} input`);
        await page.keyboard.type('-');
        now = await bar();
        check('a value that is no number cannot be saved', now.off && await read((one) => document.querySelector(one).classList.contains('invalid'), lanes), now);
        await press('Backspace');
        check('and can again without it', !(await bar()).off);

        // The New profile card, still a draft.
        await fold('details.mc-fold:has(#grp-agents-models)');
        await retype('#new-profile [data-field="name"]', 'no good');
        await click('#new-profile button[data-op="create_profile"]');
        keep('refusal of a bad profile name', await textOf('#status'));
        await retype('#new-profile [data-field="name"]', 'visual80');
        await page.select('#new-profile [data-field="runner"]', 'claude');
        await retype('#new-profile [data-field="model"]', 'haiku');
        await click('#new-profile button[data-op="create_profile"]');
        check('the new profile shows as unsaved', /unsaved/.test(await textOf('.pcard[data-profile="visual80"]')));
        keep('pending with a profile', await pending());
        await discard();
        now = await bar();
        check('Discard drops everything', !now.shown && now.drafts === 0 && !(await read(() => !!document.querySelector('.pcard[data-profile="visual80"]'))), now);

        // The project's deck. Its run may be going: a draft is allowed, Save is not.
        await open(side, PROJECT);
        await discard();
        const order = () => read(() => Array.from(document.querySelectorAll('.mc-stages-table tr[data-stage]'), (row) => row.dataset.stage));
        const first = await order();
        await page.focus('button[data-move-stage="qa"]');
        await press('ArrowUp');
        const next = await order();
        check('ArrowUp moves a stage up', next.indexOf('qa') === first.indexOf('qa') - 1, [first, next]);
        check('and the handle keeps the focus', await read(() => document.activeElement.dataset.moveStage === 'qa'));
        await press('ArrowDown');
        check('ArrowDown takes the change back', (await bar()).drafts === 0);
        // As the script is written, the rows only follow a pending order, so they may stay as they were.
        const left = await order();
        keep('rows after it', left);
        if (JSON.stringify(left) !== JSON.stringify(first)) note(out.review, `drafts ${side}`, 'the rows keep the moved order when ArrowDown has taken the change back');
        await open(side, PROJECT);
        await page.focus('button[data-move-stage="qa"]');
        await press('ArrowUp');
        await click('button[data-stage-switch="reviewer"]');
        check('a stage switch turns off', await read(() => document.querySelector('button[data-stage-switch="reviewer"]').getAttribute('aria-pressed') === 'false'));
        await click('button[data-event="blocked"]');
        check('an event chip lights', await read(() => document.querySelector('button[data-event="blocked"]').getAttribute('aria-pressed') === 'true'));
        keep('deck changes', await pending());
        await page.select('#saves-to', 'me');
        await fold('details.mc-fold:has(#advanced)');
        await retype(`${lanes}[data-file="project"] input`, '1');
        const mine = await pending();
        check('"Saves to: me" writes under the project in the user file', mine.some((one) => one.startsWith('projects.acme/widget.run.max_lanes')), mine);
        keep('changes for two files', mine);
        keep('their files', plain((await bar()).words));
        await discard();
        check('and all of it can be discarded', (await bar()).drafts === 0);
      });
    },

    async raw() {
      await size(WIDE);
      const box = (secrets) => {
        const area = document.querySelector('#raw-text');
        const shape = (text) => { try { return JSON.stringify(JSON.parse(text)); } catch (error) { return null; } };
        const page = document.documentElement.outerHTML + area.value;
        return { masks: area.value.split('"<masked>"').length - 1, secret: secrets.some((one) => page.includes(one)), readonly: area.readOnly,
          lines: area.value.split('\n').length, gutter: document.querySelector('#gutter').textContent.split('\n').length,
          valid: shape(area.value) !== null, sameData: shape(area.value) === shape(area.defaultValue), changed: area.value !== area.defaultValue,
          indented: /^\{\n {2}"/.test(area.value) };
      };
      const checked = () => until('the check', () => document.querySelectorAll('#checks li').length > 0
        && document.querySelector('#problems li') && { checks: Array.from(document.querySelectorAll('#checks li'), (li) => li.textContent),
          problems: Array.from(document.querySelectorAll('#problems li'), (li) => li.firstChild.textContent) });
      await pair('raw', async (side, check, keep) => {
        for (const [name, path] of [['project', RAW], ['global', RAW_GLOBAL]]) {
          await open(side, path);
          await validated();
          await discard();
          let now = await read(box, SECRETS);
          check(`${name}: the gutter numbers every line`, now.lines === now.gutter && now.lines > 1, now);
          if (side === 'native') check(`${name}: the URL password is masked, once`, now.masks === 1 && !now.secret, { masks: now.masks, secret: now.secret });
          else if (check(`${name}: the release still shows the URL password`, now.secret && now.masks === 0, { masks: now.masks })) {
            note(out.known, `raw ${name}`, 'stable shows the fixture\'s URL password, native a mask (accepted: safer)');
          }
          const problems = () => Array.from(document.querySelectorAll('#problems li'), (li) => li.textContent).join('\n');
          keep(`${name} check`, JSON.parse(plain(JSON.stringify(await checked()))));
          const before = await read(problems);

          // A space at the caret, which a new page puts at the start or the end of the text: valid.
          await page.focus('#raw-text');
          await page.keyboard.type(' ');
          now = await read(box, SECRETS);
          check(`${name}: white space is a change that keeps the data`, now.changed && now.sameData && (await bar()).shown, now);
          await page.keyboard.type('x');
          await until(`${name}: the error`, (old) => Array.from(document.querySelectorAll('#problems li'), (li) => li.textContent).join('\n') !== old, [before]);
          const off = await bar();
          check(`${name}: text that is not JSON cannot be saved`, off.off, off);
          keep(`${name} with an error`, [off.save, plain(await textOf('#problems'))]);
          await click('#format');
          keep(`${name} Format on it`, await textOf('#status'));
          await page.focus('#raw-text');
          await press('Backspace');
          await until(`${name}: the error to go`, (old) => Array.from(document.querySelectorAll('#problems li'), (li) => li.textContent).join('\n') === old, [before]);
          await click('#format');
          now = await read(box, SECRETS);
          check(`${name}: Format indents and keeps the data`, now.valid && now.sameData && now.indented && now.lines === now.gutter, now);
          keep(`${name} formatted lines`, now.lines);
          if (side === 'native') check(`${name}: and the mask`, now.masks === 1 && !now.secret);
          // The same draft from the form page, then back here.
          await click('header a.btn.mini');
          await arrive(name === 'project' ? PROJECT : GLOBAL);
          check(`${name}: the form page holds the draft`, (await bar()).drafts === 1);
          await click('nav.side a[data-group="raw"]');
          await arrive(path);
          check(`${name}: the editor shows it again`, (await read(box, SECRETS)).changed);
          await discard();
          check(`${name}: Discard restores the file's text`, !(await read(box, SECRETS)).changed && (await bar()).drafts === 0);
        }
        const other = await read(() => Array.from(document.querySelectorAll('#raw-file option')).find((one) => one.dataset.project === 'acme/idle').value);
        await page.select('#raw-file', other).catch(() => {});  // the page may be gone before this ends
        await arrive(other);
        check('the file list opens another file', true);
      });
    },

    // While a run is going: no save, no profile switch, and what a stop asks first.
    async guard() {
      await size(WIDE);
      const going = [];
      for (const side of ['stable', 'native']) { await open(side, PROJECT); going.push((await bar()).live === 'true'); }
      if (!same('guard: a run is going', ...going)) return;
      if (!going[0]) return void note(out.skipped, 'guard', 'no run is going in this fixture any more');
      await pair('guard', async (side, check, keep) => {
        await open(side, PROJECT);
        await discard();
        await fold('details.mc-fold:has(#advanced)');
        await retype('#sec-run .edit[data-file="project"][data-path="run.max_lanes"] input', '2');
        const now = await bar();
        check('a change shows but cannot be saved', now.shown && now.drafts === 1 && now.off, now);
        keep('why', await textOf('#savebar-live'));
        await shot(`guard-${side}`);
        await discard();
        for (const path of [PROJECT, MAP]) {
          await open(side, path);
          await fold('details.profile-dd');
          const states = await read(() => Array.from(document.querySelectorAll('button[data-switch-profile]'), (one) => [one.dataset.switchProfile, one.disabled]));
          check(`${path} no profile can be chosen`, states.length > 1 && states.every(([, off]) => off), states);
          keep(`${path} profile menu`, await textOf('details.profile-dd'));
        }
        await open(side, PROJECT);
        check('nor on the deck', await read(() => Array.from(document.querySelectorAll('.mc-profile button[data-choose-profile]')).every((one) => one.disabled)));

        await open(side, FLEET);
        const run = '#part-lanes .mc-run', words = () => textOf(`${run} [role="status"]`);
        if (!(await read((one) => !!document.querySelector(one), run))) return keep('stop buttons', 'none: this fixture has no run record');
        const buttons = () => read((one) => Array.from(document.querySelectorAll(`${one} button[data-stop]`), (el) => el.dataset.stop + (el.disabled ? ' off' : '')), run);
        if (JSON.stringify(await buttons()) !== '["graceful","now"]') return keep('stop buttons', 'already used');
        if (!page.once) return note(out.skipped, `guard ${side} stop buttons`, 'this page object gives no dialogs');
        const answer = async (mode, accept) => {
          let asked = null;
          page.once('dialog', async (dialog) => { 
            asked = [dialog.type(), dialog.message()];
            try {
              await (accept ? dialog.accept() : dialog.dismiss());
            } catch (error) {
              note(out.review, `guard ${side}`, 'the browser tool answered the question itself');
            }
          });
          await click(`${run} button[data-stop="${mode}"]`);
          for (let i = 0; i < 50 && !asked; i += 1) await sleep(100);
          return asked;
        };
        keep('Stop now asks', await answer('now', false));
        await sleep(300);
        check('Cancel sends nothing', await words() === 'Running' && (await buttons()).length === 2, await words());
        // Yes to the gentle one: in this fixture it only leaves a mark next to the synthetic record.
        keep('Stop lane asks', await answer('graceful', true));
        keep('answer', await until('the answer', (one) => {
          const text = document.querySelector(`${one} [role="status"]`)?.textContent;
          return !/^(Running|Requesting stop…)$/.test(text) && text;
        }, [run]));
        await open(side, FLEET);
        check('after it only "Stop now" is left', JSON.stringify(await buttons()) === '["now"]', await buttons());
        keep('state after it', await words());
      });
    },

    async theme() {
      await size(WIDE);
      const look = () => {
        const one = (el) => { const style = el && getComputedStyle(el); return style ? [style.color, style.backgroundColor, style.borderTopColor] : null; };
        return { set: document.documentElement.dataset.theme ?? '', on: document.querySelector('#ui-themes button.on')?.dataset.t ?? null,
          page: one(document.body), panels: Array.from(document.querySelectorAll('[data-part]'), one), brand: one(document.querySelector('.brand')),
          button: one(document.querySelector('.btn')) };
      };
      const colors = (seen) => JSON.stringify([seen.page, seen.panels, seen.brand, seen.button]);
      await pair('theme', async (side, check, keep) => {
        await scheme('light');
        await open(side, FLEET);
        await click('#ui-themes button[data-t=""]');
        const light = await read(look);
        await click('#ui-themes button[data-t="dark"]');
        await sleep(300);  // the switch may fade
        const dark = await read(look);
        check('Dark changes the page', dark.set === 'dark' && dark.on === 'dark' && dark.page[1] !== light.page[1], [light.page, dark.page]);
        keep('light colors', light);
        keep('dark colors', dark);
        await shot(`dark-fleet-${side}`);
        for (const path of [GLOBAL, PROJECT, AGENT]) {
          await open(side, path);
          const there = await read(look);
          check(`${path} stays dark`, there.set === 'dark' && there.page[1] === dark.page[1], there.page);
          keep(`${path} dark colors`, there);
          await shot(`dark-${path.slice(1).replace(/\W/g, '-')}-${side}`);
        }
        await open(side, FLEET);
        check('Dark survives a reload', (await read(look)).set === 'dark');
        await click('#ui-themes button[data-t="light"]');
        await sleep(300);
        check('Light changes it back', (await read(look)).page[1] === light.page[1]);
        await click('#ui-themes button[data-t=""]');
        if (page.emulateMediaFeatures) {
          await scheme('dark');
          await sleep(300);
          check('Auto follows a dark system', colors(await read(look)) === colors(dark));
          await scheme('light');
        }
        await open(side, MAP);
        const day = await read(look);
        await click('#ui-dark');
        await sleep(300);
        const night = await read(look);
        check('the map\'s own Dark changes it', night.page[1] !== day.page[1], [day.page, night.page]);
        keep('map colors', [day, night]);
        await shot(`dark-map-${side}`);
        await click('#ui-auto');
      });
      await scheme('light');
    },

    // From the top of the page, with keys only.
    async keyboard() {
      await size(WIDE);
      const focus = () => {
        const el = document.activeElement, style = getComputedStyle(el);
        return { at: el.tagName.toLowerCase() + ' ' + (el.getAttribute('aria-label') || el.id || el.textContent.replace(/\s+/g, ' ').trim().slice(0, 30)),
          ring: style.outlineStyle !== 'none' && parseFloat(style.outlineWidth) > 0 || style.boxShadow !== 'none',
          seen: el.getBoundingClientRect().height > 0 };
      };
      await pair('keyboard', async (side, check, keep) => {
        for (const path of [FLEET, MAP, GLOBAL]) {
          await open(side, path);
          const stops = [];
          for (let i = 0; i < 16; i += 1) { await press('Tab'); stops.push(await read(focus)); }
          keep(`${path} Tab order`, stops.map((one) => plain(one.at)));
          const blind = stops.filter((one) => !one.ring || !one.seen).map((one) => one.at);
          check(`${path} each stop shows its focus`, !blind.length, blind);
        }
        await open(side, FLEET);
        for (let i = 0; i < 6 && !(await read(() => document.activeElement.matches('details.picker > summary'))); i += 1) await press('Tab');
        await press('Enter');
        check('Enter opens the picker', await isOpen('details.picker'));
        for (let i = 0; i < 4 && !(await read(() => document.activeElement.id === 'pick-search')); i += 1) await press('Tab');
        await page.keyboard.type('idle');
        await until('one match', () => document.querySelectorAll('#pick-list a').length === 1);
        for (let i = 0; i < 4 && !(await read(() => !!document.activeElement.closest('#pick-list'))); i += 1) await press('Tab');
        await press('Enter');
        await arrive(IDLE);
        check('Enter on the match opens it', true);
        await page.focus('details[data-piece="switcher"] > summary');
        await press('Space');
        check('Space opens a menu', await isOpen('details[data-piece="switcher"]'));
        await press('Space');
        check('and closes it', !(await isOpen('details[data-piece="switcher"]')));
      });
    },

    // The two ways to look without editing: `talos ui --edit=false`, and the page beyond the edge.
    async readonly() {
      await size(WIDE);
      const wanted = { [FLEET]: [...DECK, 'projects'], [MAP]: [...DECK, 'map-needs', 'map-lanes'], [IDLE]: DECK };
      const places = () => Array.from(new Set(Array.from(document.querySelectorAll('a[href]'), (el) => new URL(el.getAttribute('href'), location.href))
        .filter((to) => to.origin === location.origin && (to.pathname === '/' || /^\/maps?\//.test(to.pathname))).map((to) => to.pathname))).sort();
      const leads = {};
      if (options.native) {  // the search below must find these where they belong
        const found = [];
        for (const path of [FLEET, MAP]) { await open('native', path); found.push(...await read(editing)); leads[path] = await read(places); }
        await open('native', IDLE);
        leads[IDLE] = await read(places);
        for (const kind of ['link /global', 'link /project/', 'button "Remove', 'form', 'run hint "Run the queue"', 'run hint "Run this project', 'a write token']) {
          expect(`readonly: the search finds "${kind}" on the page that can edit`, found.some((one) => one.startsWith(kind)), kinds(found));
        }
        if (!found.some((one) => one.startsWith('stop button'))) note(out.review, 'readonly', 'no stop button on the page that can edit either, so their absence proves little');
      }
      for (const side of only(['readonly', 'remote'])) {
        if (!options[side]) { note(out.skipped, `readonly ${side}`, 'this fixture has no such page'); continue; }
        try {
          for (const path of [FLEET, MAP, IDLE]) {
            const status = await open(side, path);
            if (!expect(`readonly ${side} ${path}: opens`, status === 200, status)) continue;
            const parts = await read(() => Array.from(document.querySelectorAll('[data-part]')).filter((el) => el.textContent.trim()).map((el) => el.dataset.part));
            expect(`readonly ${side} ${path}: still shows the dashboard`, wanted[path].every((one) => parts.includes(one)), parts);
            const nothing = async (when) => { const found = await read(editing); expect(`readonly ${side} ${path}: nothing to edit with ${when}`, !found.length, kinds(found)); };
            await nothing('at first');
            if (leads[path]) {
              const left = await read(places);
              expect(`readonly ${side} ${path}: leads to every dashboard the editor's page leads to`, leads[path].every((one) => left.includes(one)), [leads[path], left]);
            }
            const before = await born();
            await page.reload({ waitUntil: 'load' });
            await reborn(before);
            await nothing('after a reload');
            await sleep(2600);  // past one poll of live.js
            await nothing('after a poll');
            for (const view of [WIDE, PHONE]) {
              await size(view);
              const got = await read(measure);
              expect(`readonly ${side} ${path} ${view.width} px: nothing sticks out`, got.wide <= got.width + 1 && !got.out.length, [got.wide - got.width, got.out.slice(0, 8)]);
              await shot(`${side}-${view.width}-${path === FLEET ? 'fleet' : path.slice(5, -5)}`);
            }
            await size(WIDE);
          }
          for (const path of [GLOBAL, PROJECT, RAW, RAW_GLOBAL, AGENT]) {
            const status = await open(side, path);
            const found = status === 200 ? await read(editing) : [];
            if (side === 'remote') expect(`readonly remote ${path}: is refused`, refused(status), status);
            else expect(`readonly ${side} ${path}: is refused, or has nothing to edit with`, refused(status) || !found.length, tally(found));
            if (status === 200) expect(`readonly ${side} ${path}: no password`, !(await read((list) => list.some((one) => document.documentElement.outerHTML.includes(one)), SECRETS)));
          }
          // Its own theme switch still works.
          await open(side, FLEET);
          await click('#ui-themes button[data-t="dark"]');
          expect(`readonly ${side}: the theme can be changed`, await read(() => document.documentElement.dataset.theme === 'dark'));
          await click('#ui-themes button[data-t=""]');
        } catch (error) {
          expect(`readonly ${side}: finished`, false, `${error && error.message || error} (at ${await here().catch(() => '?')})`);
          current = null;
        }
      }
      if (options.remote && options.stableRemote && only(['remote']).length) {
        const marks = {};
        for (const side of ['stableRemote', 'remote']) {
          for (const path of [FLEET, MAP]) { await open(side, path); (marks[path] ||= []).push(await read(measure)); }
        }
        for (const [path, [left, right]] of Object.entries(marks)) {
          const [a, b] = [left, right].map((one) => one.marks.map((mark) => mark.name));
          const gone = a.filter((one) => !b.includes(one)), added = b.filter((one) => !a.includes(one));
          const accepted = path === FLEET ? ['piece switcher'] : ['piece profile'];
          expect(`readonly remote ${path}: native adds no landmark`, !added.length, added);
          const known = gone.filter((one) => accepted.includes(one)), rest = gone.filter((one) => !accepted.includes(one));
          if (known.length) note(out.known, `remote ${path}`, `native leaves out ${known.join(', ')} (hardening, listed in go_ui_parity.py)`);
          expect(`readonly remote ${path}: and leaves out no other`, !rest.length, rest);
          const wide = (one) => one.marks.filter((mark) => mark.on && DECK.includes(mark.name)).map((mark) => [mark.name, Math.round(mark.x), Math.round(mark.w)]);
          expect(`readonly remote ${path}: panels keep their columns`, close(wide(left), wide(right)), `${JSON.stringify(wide(left))} | ${JSON.stringify(wide(right))}`);
        }
      }
    },

    // After `step DIR pulse`: a page left open takes a new blocked issue in, without a reload.
    async live() {
      await size(WIDE);
      const newest = () => Math.max(0, ...Array.from(document.querySelectorAll('#part-needs li'), (li) => Number(/#(9\d\d)\b/.exec(li.textContent)?.[1] ?? 0)));
      for (const side of only(['stable', 'native', 'readonly', 'remote'])) {
        if (!options[side]) { note(out.skipped, `live ${side}`, 'this fixture has no such page'); continue; }
        try {
          for (const path of [FLEET, MAP]) {
            const id = `live ${side} ${path}`;
            await open(side, path);
            const start = await born(), first = await read(newest);
            // Hold the header: an open menu with typed text is not taken away by an update.
            const menu = path === FLEET ? 'details.picker' : 'details[data-piece="switcher"]';
            const held = await read((one) => !!document.querySelector(one), menu);
            if (held) await fold(menu);
            const typing = held && path === FLEET;
            if (typing) { await click('#pick-search'); await page.keyboard.type('wid'); }
            const from = Date.now();
            let last;
            try {
              last = await until('a new row (is the fixture step "pulse" on?)', (old) => {
                const now = Math.max(0, ...Array.from(document.querySelectorAll('#part-needs li'), (li) => Number(/#(9\d\d)\b/.exec(li.textContent)?.[1] ?? 0)));
                return now > old && now;
              }, [first], 16000);
            } catch (error) {
              if (!first) { note(out.skipped, id, 'nothing new came: run the fixture step "pulse" first'); continue; }
              throw error;
            }
            expect(`${id}: a new row comes in`, last > first, [first, last]);
            note(out.ran, `${id}: new row after ${((Date.now() - from) / 1000).toFixed(1)} s`);
            expect(`${id}: without a reload`, await born() === start);
            expect(`${id}: a screen reader hears it`, /^Needs you: #9\d\d/.test(await read(() => document.querySelector('#live-news').textContent)));
            if (held) expect(`${id}: the open menu stays open`, await isOpen(menu));
            if (typing) expect(`${id}: and keeps the typed text and the focus`, await read(() => document.activeElement.id === 'pick-search' && document.activeElement.value === 'wid'));
            expect(`${id}: no "not updating" notice`, await read(() => !document.querySelector('#live-lost')));
            // A place further down is kept when parts above it change.
            if (held) await clickAway();
            await press('End');
            await sleep(300);
            const place = await read(() => Math.round(scrollY)), then = await read(newest);
            await until('another row', (old) => {
              const now = Math.max(0, ...Array.from(document.querySelectorAll('#part-needs li'), (li) => Number(/#(9\d\d)\b/.exec(li.textContent)?.[1] ?? 0)));
              return now > old;
            }, [then], 16000);
            const moved = await read(() => [Math.round(scrollY), document.documentElement.scrollHeight - innerHeight]);
            expect(`${id}: the page does not jump`, Math.abs(moved[0] - place) <= 40 || Math.abs(moved[0] - moved[1]) <= 2, [place, ...moved]);
            if (side === 'readonly' || side === 'remote') {
              const found = await read(editing);
              expect(`${id}: nothing to edit with after an update`, !found.length, kinds(found));
            }
          }
        } catch (error) {
          expect(`live ${side}: finished`, false, `${error && error.message || error} (at ${await here().catch(() => '?')})`);
          current = null;
        }
      }
    },

    // After `step DIR end-runs`: the header's profile menu, as a real form that the browser sends and
    // follows. By mouse and by keys, from the dashboard and from the settings, and back again.
    async profile() {
      await size(WIDE);
      if (!await runsEnded('profile')) return;
      const menu = 'details.profile-dd', button = (name) => `button[data-switch-profile="${name}"]`;
      const IDLE_PROJECT = PAGES['project-idle'];
      await pair('profile', async (side, check, keep) => {
        for (const [path, name, keys, lands] of [[MAP, 'claude', false, PROJECT], [PROJECT, 'local', true, PROJECT],
          [IDLE, 'local', true, IDLE_PROJECT], [IDLE_PROJECT, 'claude', false, IDLE_PROJECT]]) {
          const id = `${name} from ${path}`;
          await open(side, path);
          await fold(menu);
          keep(`${id}: the menu`, await textOf(menu));
          const before = await born();
          answers.delete(origin(side) + '/profile');
          if (keys) {
            for (let i = 0; i < 12 && !(await read((one) => document.activeElement.matches(one), button(name))); i += 1) await press('Tab');
            check(`${id}: Tab reaches it`, await read((one) => document.activeElement.matches(one), button(name)));
            await press('Enter');
          } else await click(button(name));
          await reborn(before);
          keep(`${id}: the answer`, answers.get(origin(side) + '/profile'));
          check(`${id}: it is a redirect`, answers.get(origin(side) + '/profile') === 303, answers.get(origin(side) + '/profile'));
          check(`${id}: opens the project's settings`, await here() === lands, await here());
          const chosen = () => textOf(`${menu} > summary`);
          check(`${id}: the header names it`, (await chosen()).includes(name), await chosen());
          keep(`${id}: the header`, await chosen());
          check(`${id}: nothing is left to save`, !(await bar()).shown);
          // It is an ordinary page now: loading it again sends nothing, and Back goes to where one was.
          answers.delete(origin(side) + '/profile');
          const once = await born();
          await page.reload({ waitUntil: 'load' });
          await reborn(once);
          check(`${id}: loading it again sends no form`, !answers.has(origin(side) + '/profile') && (await chosen()).includes(name));
          await page.goBack({ waitUntil: 'load' });
          if (path !== lands) check(`${id}: Back returns`, await here() === path, await here());
          keep(`${id}: Back`, await here());
          await open(side, path);
          check(`${id}: and ${path} names it too`, (await chosen()).includes(name), await chosen());
        }
      });
    },

    // After `step DIR end-runs`: a draft for the user file, and then that file changes on disk under it.
    // The change is real and made in the same tab: the header's profile switch writes the user file.
    async stale() {
      await size(WIDE);
      if (!await runsEnded('stale')) return;
      const lanes = '#sec-run .edit[data-file="project"][data-path="run.max_lanes"]';
      const mine = () => read((one) => document.querySelector(one).dataset.oldMe ?? 'not set', lanes);
      const summary = 'details.profile-dd > summary';
      const switchTo = async (name) => {
        await fold('details.profile-dd');
        const before = await born();
        await click(`button[data-switch-profile="${name}"]`);
        await reborn(before);
      };
      const draftFor = async (value) => {
        await page.select('#saves-to', 'me');
        await fold('details.mc-fold:has(#advanced)');
        await retype(`${lanes} input`, value);
      };
      const save = async () => {
        const before = await born();
        await click('#save');
        await reborn(before);
        return plain(await textOf('#status'));
      };
      await pair('stale', async (side, check, keep) => {
        await open(side, PROJECT);
        await discard();
        const held = (await textOf(summary)).includes('claude') ? 'claude' : 'local', other = held === 'claude' ? 'local' : 'claude';
        keep('before', [held, await mine()]);
        await draftFor('4');
        let now = await bar();
        check('a draft for the user file can be saved', now.shown && now.drafts === 1 && !now.off, now);
        keep('its file', plain(now.words));
        await switchTo(other);
        check('the profile switch went through', (await textOf(summary)).includes(other) && await here() === PROJECT, [await here(), await textOf(summary)]);
        now = await bar();
        check('the draft is still there', now.shown && now.drafts === 1, now);
        const told = plain(await textOf('#messages'));
        check('the page says that the file changed', /changed on disk since this draft was started/.test(told), told);
        keep('what it says', told);
        const loaded = await born();
        answers.delete(origin(side) + '/save');
        await click('#save');
        keep('refusal', plain(await until('the refusal', () => {
          const text = document.querySelector('#status').textContent.trim();
          return document.querySelector('#save').textContent === 'Save' && text;
        })));
        check('a stale write is refused with 409', answers.get(origin(side) + '/save') === 409, answers.get(origin(side) + '/save'));
        check('the page and the draft stay', await born() === loaded && (await bar()).drafts === 1, await bar());
        keep('messages', plain(await textOf('#messages')));
        await shot(`stale-${side}`);
        await discard();
        check('nothing of it was written, and the switch was kept', await mine() === 'not set' && (await textOf(summary)).includes(other) && !(await bar()).shown, await mine());
        // Redone on the file as it is now, it is saved; then all of it is taken back.
        await draftFor('4');
        keep('saved', await save());
        check('redone, it is in the file', await mine() === '4', await mine());
        await page.select('#saves-to', 'me');
        await fold('details.mc-fold:has(#advanced)');
        await click(`${lanes} .clear`);
        keep('taken back', await save());
        check('and out of it again', await mine() === 'not set', await mine());
        await switchTo(held);
        check('the first profile is back', (await textOf(summary)).includes(held));
      });
    },

    // After `step DIR end-runs`: real saves, into the fixture's files, each one taken back.
    async saves() {
      await size(WIDE);
      const lanes = '#sec-run .edit[data-file="project"][data-path="run.max_lanes"] input';
      if (!await runsEnded('saves')) return;
      const save = async () => {
        const before = await born();
        await click('#save');
        await reborn(before);
        return plain(await textOf('#status'));
      };
      await pair('saves', async (side, check, keep) => {
        await open(side, PROJECT);
        await discard();
        for (const value of ['2', '3']) {
          await fold('details.mc-fold:has(#advanced)');
          keep(`"Saves to" before ${value}`, await read(() => document.querySelector('#saves-to').value));
          await page.select('#saves-to', 'repo');
          await retype(lanes, value);
          check(`run.max_lanes ${value} can be saved`, !(await bar()).off, await bar());
          keep(`saved ${value}`, await save());
          check(`and is ${value} in the file`, await read((one) => document.querySelector(one).defaultValue, lanes) === value && !(await bar()).shown);
        }
        for (const name of ['claude', 'local']) {
          await fold('details.profile-dd');
          const before = await born();
          await click(`button[data-switch-profile="${name}"]`);
          await reborn(before);
          check(`the header switches to ${name}`, (await textOf('details.profile-dd > summary')).includes(name), await textOf('details.profile-dd > summary'));
          keep(`page after ${name}`, await here());
        }
        await open(side, RAW_GLOBAL);
        await validated();  // until then Save says "Save" whatever the file holds
        await discard();
        await page.focus('#raw-text');
        await page.keyboard.type(' ');
        await until('the check to pass', () => document.querySelector('#save').textContent === 'Save' && !document.querySelector('#save').disabled);
        keep('raw save', await save());
        const text = await read((list) => ({ masks: document.querySelector('#raw-text').value.split('"<masked>"').length - 1,
          secret: list.some((one) => document.querySelector('#raw-text').value.includes(one)) }), SECRETS);
        check('a raw save keeps the password in the file and out of the page', side === 'native' ? text.masks === 1 && !text.secret : text.secret, text.masks);

        await open(side, GLOBAL);
        await fold('details.mc-fold:has(#grp-agents-models)');
        await retype('#new-profile [data-field="name"]', 'visual80');
        await page.select('#new-profile [data-field="runner"]', 'claude');
        await retype('#new-profile [data-field="model"]', 'haiku');
        await click('#new-profile button[data-op="create_profile"]');
        keep('profile saved', await save());
        const card = '#grp-agents-models .pcard[data-profile="visual80"]';
        check('the new profile is there', await read((one) => !!document.querySelector(one), card));
        await fold('details.mc-fold:has(#grp-agents-models)');
        keep('its card', await textOf(card));
        await click(`${card} button[data-op="delete_profile"]`);
        keep('profile deleted', await save());
        check('and gone again', !(await read((one) => !!document.querySelector(one), card)));

        if (options.root) {
          await open(side, FLEET);
          const more = '#part-projects details:has(button[data-forget="acme/old"])';
          await fold(more);
          const before = await born();
          await click(`${more} button[data-forget]`);
          await reborn(before);
          check('a project leaves the list', !(await read(() => !!document.querySelector('button[data-forget="acme/old"]'))));
          const again = await born();
          await retype('#add input[name="path"]', `${options.root}/${side}/old`);
          await press('Enter');
          await reborn(again);
          check('and comes back by its path', await read(() => !!document.querySelector('button[data-forget="acme/old"]')));
        }
      });
    },

    // The end: it stops the two servers that can write.
    async 'turn-off'() {
      await size(WIDE);
      await pair('turn-off', async (side, check, keep) => {
        await open(side, FLEET);
        await fold('[data-piece="turn-off"] details');
        await click('[data-piece="turn-off"] form button.primary');
        await until('a page after Turn off', () => location.pathname !== '/' && document.readyState === 'complete');
        keep('page', [await here(), answers.get(origin(side) + '/shutdown')]);
        check('the form is accepted', answers.get(origin(side) + '/shutdown') === 200, answers.get(origin(side) + '/shutdown'));
        keep('answer', await until('the answer', () => /turned off/i.test(document.body.innerText) && document.body.innerText.replace(/talos\.sh /g, 'talos ').trim()));
        let gone = false;
        for (let i = 0; i < 20 && !gone; i += 1) {
          await sleep(200);
          gone = await page.goto(origin(side) + '/', { waitUntil: 'load', timeout: 5000 }).then(() => false, () => true);
        }
        current = null;
        check('the server is gone', gone);
      });
    },

    // Nothing is checked: the page stays where a person can look at it.
    async view() {
      const { side = 'native', path = FLEET, width = WIDE.width, height = WIDE.height, scheme: value = 'light' } = options.view || {};
      await size({ width, height });
      await scheme(value);
      expect(`view ${side} ${path}`, await open(side, path) === 200);
    },
  };
  const LATER = ['live', 'profile', 'stale', 'saves', 'turn-off', 'view'];  // each needs a step of the fixture, or an ask

  // ── what the browser itself says, during all of it ────────────────────────
  const heard = [];
  const listeners = {
    request: (request) => {
      const url = request.url();
      if (!/^(data|about|blob|chrome[\w-]*|devtools):/.test(url) && !SIDES.some((side) => options[side] && url.startsWith(origin(side) + '/'))) heard.push(`asked for ${url.split('?')[0]}`);
    },
    response: (response) => answers.set(response.url(), response.status()),
    pageerror: (error) => heard.push(`${current} script error: ${error && error.message || error}`),
    console: (message) => {
      const text = message.text();
      // An answer such as 404 or 409 is checked where it is expected.
      if (/^(error|assert)$/.test(message.type()) && !/^Failed to load resource/.test(text)) heard.push(`${current} console: ${text}`);
    },
  };
  try {
    for (const [name, listener] of Object.entries(listeners)) if (page.on) page.on(name, listener);
    if (!options.stable || !options.native) throw new Error('options need the stable and native links of the bookmarks file');
    if (!SIDES.every((side) => !options[side] || /^http:\/\/127\.0\.0\.1:\d+\/[^?#]*\?t=[a-f0-9]{64}$/.test(options[side]))) throw new Error('a link in options is not one of the fixture\'s');
    const phases = options.phases || Object.keys(PHASES).filter((name) => !LATER.includes(name));
    for (const name of phases) {
      if (!Object.hasOwn(PHASES, name)) { expect(`phase ${name}`, false, `unknown; there are ${Object.keys(PHASES).join(', ')}`); continue; }
      const from = Date.now(), failed = out.failed.length;
      if (name !== 'view') await scheme('light');
      try {
        await PHASES[name]();
      } catch (error) {
        expect(`${name}: finished`, false, `${error && error.message || error} (at ${await here().catch(() => '?')})`);
        current = null;
      }
      out.ran.push(`${name}: ${((Date.now() - from) / 1000).toFixed(1)} s, ${out.failed.length - failed} failed`);
    }
    if (page.on) expect('no script error, policy refusal or outside request', !heard.length, [...new Set(heard)].slice(0, 8));
    else note(out.skipped, 'browser messages', 'this page object has no events');
  } catch (error) {
    expect('started', false, error && error.message || error);
  } finally {
    for (const [name, listener] of Object.entries(listeners)) if (page.off) page.off(name, listener);
  }
  if (cleared.size) note(out.review, `${cleared.size} controls lay under the header or the save bar and were scrolled clear with the wheel`, [...cleared.keys()].slice(0, 8));
  out.ok = !out.failed.length;
  // The last word on what leaves: no token, no fixture password, whatever a message held.
  const text = JSON.stringify(out);
  if ([...tokens, ...SECRETS].some((one) => text.includes(one))) return { ok: false, failed: ['a result held a token or a password, so all of it is withheld'] };
  return out;
}

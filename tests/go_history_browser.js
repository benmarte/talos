async ({ page }, options = {}) => {
  // The Run history page in a real Chromium, on the made-up runs of `go_history_fixture.py serve`.
  //
  // One async function expression, like tests/go_ui_browser.js: `page` is a Puppeteer Page and
  // `options` is the fixture's `bookmarks` file, which holds a token. Nothing returned here does.
  // It opens, clicks, types and reads; it changes nothing on the server.
  //
  // options: the bookmarks, plus
  //   phase  'page' (default): both widths, light and dark, then the filters and the pages
  //          'before': leave the page with its first run open; then create DIR/add
  //          'after': the same page finds the added run by itself, without closing the open one
  //   shots  an existing private directory for PNG files; without it, no picture is taken
  // Returns {ok, passed, failed, shots}: plain JSON, short texts.
  const out = { ok: false, passed: 0, failed: [], shots: [] };
  const origin = /^http:\/\/127\.0\.0\.1:\d+/.exec(options.native)[0];
  const clean = (value) => String(typeof value === 'string' ? value : JSON.stringify(value)).replace(/[?&]t=[^\s"'&)]+/g, '?t=[hidden]')
    .replace(/\b[a-f0-9]{32,}\b/g, '[hidden]').split(options.root || '\u0000').join('$BOX').slice(0, 300);
  const expect = (id, ok, detail) => { if (ok) out.passed += 1; else out.failed.push(id + ': ' + clean(detail ?? 'not so')); };
  const sleep = (ms) => page.evaluate((wait) => new Promise((done) => { window.setTimeout(done, wait); }), ms);

  let sent = [];
  const complaints = [];
  const onRequest = (one) => sent.push([one.method(), one.url()]);
  const here = () => new URL(page.url()).pathname === '/history';  // the other pages have a script of their own
  const onConsole = (one) => { if (one.type() === 'error' && here()) complaints.push(one.text()); };
  const onError = (error) => { if (here()) complaints.push(String(error.message || error)); };
  page.on('request', onRequest);
  page.on('console', onConsole);
  page.on('pageerror', onError);
  const asked = (part) => sent.filter(([, url]) => url.startsWith(origin + part)).length;

  // One look at the page, as text, numbers and names.
  const look = () => page.evaluate(() => {
    const all = (selector, inside = document) => Array.from(inside.querySelectorAll(selector));
    const shown = (el) => { const box = el.getBoundingClientRect(); return box.width > 0 && box.height > 0; };
    const wide = document.documentElement.clientWidth;
    const rows = all('#h-rows > li');
    const text = (el) => (el ? el.textContent : '');
    const small = all('#history button,#history select,#history input').filter(shown)
      .filter((el) => el.getBoundingClientRect().height < 43.5).map((el) => el.id || text(el));
    const out = all('#history *').filter(shown).filter((el) => !el.closest('pre'))
      .filter((el) => { const box = el.getBoundingClientRect(); return box.right > wide + 1 || box.left < -1; }).map((el) => el.className || el.tagName);
    const cut = all('#history h2,#history h3,#history p,#history .h-cell,#history .h-tag,#history li,#history button').filter(shown)
      .filter((el) => el.scrollWidth > el.clientWidth + 1 && el.clientWidth > 0).map((el) => el.className || text(el).slice(0, 40));
    // Neighbours in a row that lie over each other.
    const over = [];
    for (const row of rows) {
      const cells = Array.from(row.firstElementChild.children).filter(shown).map((el) => [el.className, el.getBoundingClientRect()]);
      cells.forEach(([name, a], i) => cells.slice(i + 1).forEach(([other, b]) => {
        if (Math.min(a.right, b.right) - Math.max(a.left, b.left) > 1 && Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 1) over.push(name + ' on ' + other);
      }));
    }
    // Agent activity of the open run: where it sits, its rows as text, and what each row says when opened.
    const box = document.querySelector('#h-rows > li.open .h-act');
    const act = !box ? null : {
      title: text(box.querySelector('h3')),
      aboveLog: !!(box.compareDocumentPosition(document.querySelector('#h-rows > li.open .h-log')) & Node.DOCUMENT_POSITION_FOLLOWING),
      afterSteps: !!(document.querySelector('#h-rows > li.open .h-bar').compareDocumentPosition(box) & Node.DOCUMENT_POSITION_FOLLOWING),
      rows: all('.h-alist > li', box).map((li) => all('.h-a-cell', li).map((el) => el.innerText.replace(/\s+/g, ' ').trim())),
      opened: all('.h-alist > li', box).map((li) => (li.querySelector('details').open ? li.querySelector('dl').innerText.replace(/\s+/g, ' ').trim() : '')),
      total: text(box.querySelector('.h-atotal')),
      scrolls: box.querySelector('.h-abox') ? box.querySelector('.h-abox').scrollWidth - box.querySelector('.h-abox').clientWidth : 0,
      controls: all('button,input,select,textarea,a[href]', box).length,
      summaries: all('summary', box).filter(shown).map((el) => el.getBoundingClientRect().height),
    };
    return {
      act, path: location.pathname, query: location.search, sideways: document.documentElement.scrollWidth - wide,
      numbers: rows.map((row) => text(row.querySelector('.h-n'))), first: rows.length ? text(rows[0].firstElementChild) : '',
      tags: rows.map((row) => text(row.querySelector('.h-tag'))), open: all('#h-rows > li.open').map((row) => text(row.querySelector('.h-n'))),
      body: text(document.querySelector('.h-body')), log: text(document.querySelector('.h-log pre')), range: text(document.getElementById('h-range')),
      say: text(document.getElementById('h-say')), newer: document.getElementById('h-newer') && !document.getElementById('h-newer').hidden ? text(document.getElementById('h-newer')) : '',
      images: all('#history img').length, small, out, cut, over, words: document.body.textContent,
      // The header stays on top: turning a page must not leave the search box under it.
      clear: !document.getElementById('h-q') || document.querySelector('header.top').getBoundingClientRect().bottom <= document.getElementById('h-q').getBoundingClientRect().top + 1,
      tab: all('nav a').filter((el) => (el.getAttribute('href') || '').startsWith('/history')).filter(shown).length,
    };
  });
  const until = async (id, test, ms = 8000) => {
    let now;
    for (let waited = 0; ; waited += 100) {
      try { now = await look(); if (test(now)) { out.passed += 1; return now; } } catch (error) { now = { error: String(error.message || error) }; }
      if (waited >= ms) break;
      await sleep(100).catch(() => {});
    }
    const { words, ...rest } = now;
    expect(id, false, rest.error || { path: rest.path, query: rest.query, rows: (rest.numbers || []).length, open: rest.open, say: rest.say, range: rest.range, clear: rest.clear });
    return now;
  };
  const press = async (selector) => {
    const el = await page.$(selector);
    if (!el) return expect('there is ' + selector, false);
    await el.click();
  };
  const go = (path) => page.goto(origin + path, { waitUntil: 'load' });
  const sizes = { desktop: { width: 1440, height: 900 }, laptop: { width: 1280, height: 800 }, phone: { width: 390, height: 844 } };
  const dress = async (width, scheme) => {
    await page.setViewport({ ...sizes[width], deviceScaleFactor: 1 });
    await page.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: scheme }, { name: 'prefers-reduced-motion', value: 'reduce' }]);
  };
  const shot = async (name) => {
    if (!options.shots) return;
    await page.screenshot({ path: `${options.shots}/${name}.png`, fullPage: true });
    out.shots.push(name);
  };
  const layout = (id, now) => {
    expect(id + ' does not scroll sideways', now.sideways <= 1, now.sideways);
    for (const [what, list] of [['outside the window', now.out], ['cut off', now.cut], ['over each other', now.over], ['lower than 44 px', now.small]]) {
      expect(`${id} has nothing ${what}`, list.length === 0, list.slice(0, 5));
    }
    expect(id + ' shows no private text', !/marker-|run-control|\b[a-f0-9]{32}\b/.test(now.words));
    expect(id + ' keeps a title as text', now.images === 0, now.images);
  };
  const FIRST = '#h-rows > li:first-child .h-more', LOG = '#h-rows > li.open .h-log > button';
  const SUMMARY = (n) => `#h-rows > li.open .h-alist > li:nth-child(${n}) summary`;

  // Agent activity of run #400 (tests/go_history_fixture.py, agents()): seven launches, one retried build whose
  // second launch ran on codex, a recorded 0, a fix round without usage, and 6 of 7 launches with tokens.
  const activity = async (id, now) => {
    // A row is brought to the middle first: the sticky header may cover one near the top.
    const tap = async (selector) => {
      await page.$eval(selector, (el) => el.scrollIntoView({ block: 'center' })).catch(() => {});
      await press(selector);
    };
    const a = now.act;
    expect(`${id} activity: titled`, !!a && a.title === 'Agent activity', a && a.title);
    if (!a) return now;
    expect(`${id} activity: after the steps and above the Log`, a.afterSteps && a.aboveLog, [a.afterSteps, a.aboveLog]);
    expect(`${id} activity: one row per launch, retries and fixes included`,
      JSON.stringify(a.rows.map((cells) => cells[0].replace(/ Role .*$/, ''))) === JSON.stringify(['Plan', 'Build Attempt 1', 'Build Attempt 2', 'QA', 'Fix Round 1', 'QA', 'Review']), a.rows.map((cells) => cells[0]));
    expect(`${id} activity: the role each launch recorded, a fix round and a retry included`,
      JSON.stringify(a.rows.map((cells) => (/ Role (.*)$/.exec(cells[0]) || [])[1])) === JSON.stringify(['planner', 'developer', 'developer', 'qa', 'developer', 'qa', 'reviewer']), a.rows.map((cells) => cells[0]));
    expect(`${id} activity: the model and runner of each launch as recorded`,
      a.rows[1][1].startsWith('claude-sonnet-fixture Runner claude') && a.rows[2][1].startsWith('gpt-fixture Runner codex') && a.rows[4][1].startsWith('Not recorded Runner codex'), a.rows.map((cells) => cells[1]));
    expect(`${id} activity: the provider of each launch, a retry on another runner with its own`,
      JSON.stringify(a.rows.map((cells) => / Provider (.*?)(?: Reported |$)/.exec(cells[1])[1])) === JSON.stringify(['Claude sign-in (assumed)', 'Gateway', 'OpenAI (assumed)',
        'Amazon Bedrock', 'Not recorded', 'Claude plan (assumed)', 'Unknown']), a.rows.map((cells) => cells[1]));
    expect(`${id} activity: the model the runner reported, only where it differs from the configured one`,
      a.rows[1][1].endsWith('Reported claude-haiku-fixture (busiest of 2 models)') && a.rows.filter((cells) => cells[1].includes(' Reported ')).length === 1, a.rows.map((cells) => cells[1]));
    expect(`${id} activity: Not recorded is only for the legacy launch, Unknown is a recorded route`,
      a.rows.filter((cells) => cells[1].endsWith('Provider Not recorded')).length === 1 && a.rows[4][1].endsWith('Provider Not recorded') && a.rows[6][1].endsWith('Provider Unknown'), a.rows.map((cells) => cells[1]));
    expect(`${id} activity: the result of a retried launch and of a decision`,
      a.rows[1][4] === 'Launch failed, retried' && a.rows[3][4] === 'QA found problems' && a.rows[5][4] === 'QA passed', a.rows.map((cells) => cells[4]));
    expect(`${id} activity: a recorded 0 shows 0`, a.rows[3][3] === '0', a.rows[3]);
    expect(`${id} activity: a missing figure shows Not recorded`, a.rows[4][3] === 'Not recorded' && a.rows[1][2] === 'Not recorded', [a.rows[4], a.rows[1]]);
    expect(`${id} activity: the total is marked partial`, a.total === 'Partial: 6 of 7 attempts recorded tokens. At least 5,200 tokens.', a.total);
    expect(`${id} activity: nothing to press but the rows`, a.controls === 0, a.controls);
    expect(`${id} activity: every row is tall enough to press`, a.summaries.length === 7 && a.summaries.every((h) => h >= 43.5), a.summaries);
    expect(`${id} activity: the table keeps to its own box`, a.scrolls <= 1, a.scrolls);
    // Each row opens by pointer and by keyboard to the figures that it recorded.
    await tap(SUMMARY(2));
    await tap(SUMMARY(3));
    await tap(SUMMARY(4));
    now = await until(`${id} activity: rows open`, (one) => one.act && one.act.opened[1] && one.act.opened[2] && one.act.opened[3]);
    const o = now.act.opened;
    for (const want of ['Input tokens 100', 'Output tokens 300', 'Cache write tokens 500', 'Cache read tokens 2,000', 'Tool calls 4', 'Provider Gateway', 'Route chosen by the environment', 'Model claude-sonnet-fixture (configured)', 'Reported by the runner claude-haiku-fixture (busiest of 2 models)', 'Role developer', 'Runner claude', 'Effort high', 'Billed to Plan', 'Attempt 1']) {
      expect(`${id} activity: row 2 shows "${want}"`, o[1].includes(want), o[1]);
    }
    expect(`${id} activity: a label for the dispatch, never its ID`, /Dispatch #2 · [a-f0-9]{8}( |$)/.test(o[1]), o[1]);
    expect(`${id} activity: a recorded 0 in the breakdown`, o[2].includes('Cache read tokens 0') && o[2].includes('Runner codex') && o[2].includes('Tool calls 11'), o[2]);
    expect(`${id} activity: the retry's own provider and where its model name came from`,
      o[2].includes('Provider OpenAI (assumed)') && o[2].includes('Route chosen by no setting (assumed default)') && o[2].includes('Model gpt-fixture (reported by the runner)'), o[2]);
    for (const want of ['Input tokens 0', 'Output tokens Not recorded', 'Cache read tokens Not recorded', 'Tool calls Not recorded', 'Provider Amazon Bedrock', 'Route chosen by a profile', 'Model Not recorded']) {
      expect(`${id} activity: row 4 shows "${want}"`, o[3].includes(want), o[3]);
    }
    await page.focus(SUMMARY(6));
    await page.keyboard.press('Enter');
    now = await until(`${id} activity: Enter opens a row`, (one) => one.act && one.act.opened[5] !== '');
    await page.keyboard.press('Space');
    now = await until(`${id} activity: Space closes it`, (one) => one.act && one.act.opened[5] === '');
    layout(id + ' activity open', now);
    for (const n of [4, 3, 2]) await tap(SUMMARY(n));
    return until(`${id} activity: rows close again`, (one) => one.act && one.act.opened.every((text) => text === ''));
  };

  try {
    const phase = options.phase || 'page';
    if (phase !== 'after') await page.goto(options.native, { waitUntil: 'load' });

    if (phase === 'page') {
      for (const [width, scheme] of [['desktop', 'dark'], ['desktop', 'light'], ['phone', 'dark'], ['phone', 'light']]) {
        const id = `${width} ${scheme}`;
        await dress(width, scheme);
        for (const live of ['/map/acme-widget.html', '/']) {
          sent = [];
          await go(live);
          const now = await until(`${id} ${live} has the Run history tab`, (one) => one.tab === 1);
          expect(`${id} ${live} loads no history by itself`, asked('/api/history') === 0 && asked('/history') === 0, sent.map(([, url]) => url.slice(origin.length)));
          expect(`${id} ${live} does not scroll sideways`, now.sideways <= 1, now.sideways);
        }
        sent = [];
        await press('nav a[href^="/history"]');
        let now = await until(`${id} the tab opens the page with 25 runs`, (one) => one.path === '/history' && one.numbers.length === 25);
        expect(`${id} newest first`, now.numbers[0] === '#400' && now.numbers[24] === '#424', now.numbers);
        expect(`${id} asks for no run and no log`, asked('/api/history/') === 0, sent.length);
        layout(id + ' list', now);
        await shot(`history-${width}-${scheme}-list`);
        await press(FIRST);
        now = await until(`${id} a run opens`, (one) => one.open[0] === '#400' && one.body.includes('What the record shows') && one.body.includes('Review'));
        expect(`${id} the log waits`, asked('/api/history/log') === 0 && !now.log);
        await activity(id, now);
        await press(LOG);
        now = await until(`${id} the log opens`, (one) => one.log.startsWith('Run started, issue #400'));
        expect(`${id} one log was asked for`, asked('/api/history/log') === 1, asked('/api/history/log'));
        layout(id + ' open run', now);
        await shot(`history-${width}-${scheme}-open`);
        await press(FIRST);
        await until(`${id} the run closes`, (one) => one.open.length === 0 && !one.body);
      }

      // The owner's laptop width, 1280, as well as the 1440 above.
      await dress('laptop', 'light');
      await go('/history');
      await until('laptop starts with 25 runs', (one) => one.numbers.length === 25);
      await press(FIRST);
      const laptop = await until('laptop a run opens', (one) => one.open[0] === '#400' && one.body.includes('Agent activity'));
      await activity('laptop 1280', laptop);
      layout('laptop 1280 open run', laptop);
      await shot('history-laptop-light-open');
      await press(FIRST);
      await until('laptop the run closes', (one) => one.open.length === 0 && !one.body);

      for (const width of ['desktop', 'phone']) {
        await dress(width, 'dark');
        await go('/history');
        await until(`${width} starts with 25 runs`, (one) => one.numbers.length === 25);
        await press('#h-next');
        await until(`${width} page 2`, (one) => one.range === '26 to 50 of 64' && one.query === '?page=2' && one.numbers[0] === '#425' && one.clear);
        await press('#h-prev');
        await until(`${width} back to page 1`, (one) => one.numbers[0] === '#400' && one.query === '');
        await press('#h-chips button:nth-of-type(2)');
        await until(`${width} only merged runs`, (one) => one.query === '?result=merged' && one.tags.length === 8 && one.tags.every((tag) => tag === 'Merged'));
        await press('#h-chips button:nth-of-type(1)');
        await until(`${width} all again`, (one) => one.query === '' && one.numbers.length === 25);
        await page.select('#h-project', 'acme/idle');
        await until(`${width} one project`, (one) => one.range === '1 to 16 of 16' && one.query === '?project=acme/idle');
        await page.type('#h-q', 'nothing like this');
        await until(`${width} says that nothing matches`, (one) => one.numbers.length === 0 && one.say.startsWith('No finished run matches these filters.'));
        await press('#h-say button');
        await until(`${width} clears the filters`, (one) => one.query === '' && one.numbers.length === 25);
        await page.type('#h-q', '#408');
        await until(`${width} finds an issue`, (one) => one.numbers.length === 1 && one.numbers[0] === '#408');
        await page.focus(FIRST);
        await page.keyboard.press('Enter');
        await until(`${width} opens by keyboard`, (one) => one.open[0] === '#408' && one.body.includes('What the record shows'));
        await page.reload({ waitUntil: 'load' });
        await until(`${width} a reload keeps the search and the open run`, (one) => one.numbers.length === 1 && one.open[0] === '#408' && one.body.includes('What the record shows'));
        await page.keyboard.press('Tab');
        await page.focus(FIRST);
        await page.keyboard.press('Space');
        await until(`${width} closes by keyboard`, (one) => one.open.length === 0);
      }
    } else if (phase === 'before') {
      await dress('desktop', 'dark');
      await go('/history');
      await until('25 runs', (one) => one.numbers.length === 25);
      await press(FIRST);
      await until('the first run is open', (one) => one.open[0] === '#400' && one.body.includes('What the record shows'));
    } else if (phase === 'after') {
      const now = await until('the page counts the later run by itself', (one) => one.newer === 'Show 1 newer run', 40000);
      expect('nothing moved and the run is still open', now.numbers[0] === '#400' && now.open[0] === '#400' && now.body.includes('What the record shows'), now.numbers.slice(0, 2));
      await press('#h-newer button');
      const next = await until('the later run comes on top when asked for', (one) => one.numbers[0] === '#700' && !one.newer);
      expect('the open run stays open below it', next.open[0] === '#400' && next.numbers[1] === '#400', next.open);
    } else {
      expect('a known phase', false, phase);
    }
    expect('only reading requests', sent.every(([method]) => method === 'GET' || method === 'HEAD'), sent.filter(([method]) => method !== 'GET').length);
    expect('nothing outside this server', sent.every(([, url]) => url.startsWith(origin + '/') || url.startsWith('data:')), sent.length);
    expect('no errors on the history page', complaints.length === 0, complaints.slice(0, 3));
  } catch (error) {
    out.failed.push('stopped: ' + clean(String(error.message || error)));
  } finally {
    for (const [name, one] of [['request', onRequest], ['console', onConsole], ['pageerror', onError]]) if (page.off) page.off(name, one);
  }
  out.ok = out.failed.length === 0;
  return out;
}

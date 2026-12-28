// The script of the Run history page against a small stand-in for the browser's document, with
// made-up answers. It needs Node only and opens nothing: node tests/go_history_page.js
// It shows what the script asks for and what it keeps on a refresh, not how the page looks.
'use strict';
const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

const web = path.join(__dirname, '..', 'internal', 'webui');
const script = fs.readFileSync(path.join(web, 'history.js'), 'utf8');
const markup = fs.readFileSync(path.join(web, 'history.html'), 'utf8');

class Text {
  constructor(data) { this.data = String(data); this.parent = null; }
  get textContent() { return this.data; }
  remove() { if (this.parent) this.parent.nodes.splice(this.parent.nodes.indexOf(this), 1); this.parent = null; }
}
function world(answers, address, storage) {
  const doc = { listeners: {}, hidden: false };
  const asked = [], timers = new Map();
  let ticket = 0;
  class El {
    constructor(tag) { this.tagName = tag.toUpperCase(); this.attrs = {}; this.nodes = []; this.parent = null; this.listeners = {}; this.style = {}; this.value = ''; this.disabled = false; }
    get dataset() {
      const el = this;
      return new Proxy({}, { get: (_, k) => el.attrs['data-' + k], set: (_, k, v) => { el.attrs['data-' + k] = String(v); return true; } });
    }
    get hidden() { return 'hidden' in this.attrs; }
    set hidden(on) { if (on) this.attrs.hidden = ''; else delete this.attrs.hidden; }
    set innerHTML(_) { throw new Error('innerHTML is never written'); }
    set href(v) { this.attrs.href = v; }
    get href() { return this.attrs.href; }
    get children() { return this.nodes.filter((n) => n instanceof El); }
    get firstElementChild() { return this.children[0]; }
    get lastElementChild() { return this.children[this.children.length - 1]; }
    get textContent() { return this.nodes.map((n) => n.textContent).join(''); }
    set textContent(v) { this.replaceChildren(v); }
    setAttribute(k, v) { this.attrs[k] = String(v); }
    getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
    removeAttribute(k) { delete this.attrs[k]; }
    hasAttribute(k) { return k in this.attrs; }
    get classList() {
      const el = this;
      const all = () => (el.attrs.class || '').split(' ').filter(Boolean);
      return { contains: (n) => all().includes(n), toggle: (n, on) => { el.attrs.class = all().filter((x) => x !== n).concat(on ? [n] : []).join(' '); } };
    }
    put(at, nodes) {
      for (const raw of nodes) {
        const n = raw instanceof El || raw instanceof Text ? raw : new Text(raw);
        n.remove();
        n.parent = this;
        this.nodes.splice(at === null ? this.nodes.length : at++, 0, n);
      }
    }
    append(...n) { this.put(null, n); }
    prepend(...n) { this.put(0, n); }
    before(...n) { this.parent.put(this.parent.nodes.indexOf(this), n); }
    insertBefore(n, ref) { n.remove(); this.put(ref ? this.nodes.indexOf(ref) : null, [n]); }
    replaceChildren(...n) { for (const one of this.nodes.slice()) one.remove(); this.append(...n); }
    replaceWith(n) { this.before(n); this.remove(); }
    remove() {
      if (this.parent) {
        if (this.contains(doc.activeElement)) doc.activeElement = doc.body;
        this.parent.nodes.splice(this.parent.nodes.indexOf(this), 1);
      }
      this.parent = null;
    }
    contains(n) { for (; n; n = n.parent) if (n === this) return true; return false; }
    closest(sel) { for (let n = this; n; n = n.parent) if (n.tagName === sel.toUpperCase()) return n; return null; }
    all(test) { return this.children.flatMap((c) => (test(c) ? [c] : []).concat(c.all(test))); }
    querySelector(sel) { const m = /^\[data-name="(.*)"\]$/.exec(sel); return this.all((c) => c.attrs['data-name'] === m[1])[0] || null; }
    addEventListener(k, f) { (this.listeners[k] ||= []).push(f); }
    fire(k) {
      const event = { target: this };
      const done = [];
      for (let n = this; n; n = n.parent) for (const f of n.listeners[k] || []) done.push(f(event));
      return Promise.all(done);
    }
    click() { return this.fire('click'); }
    focus() { doc.activeElement = this; }
    scrollIntoView() {}
  }
  doc.body = new El('body');
  doc.activeElement = doc.body;
  const stack = [doc.body];
  for (const [, close, tag, attrs, words] of markup.matchAll(/<(\/?)([a-z0-9]+)((?:\s+[a-zA-Z-]+(?:="[^"]*")?)*)\s*\/?>|([^<]+)/g)) {
    if (words) { stack[stack.length - 1].append(words); continue; }
    if (close) { stack.pop(); continue; }
    const el = new El(tag);
    for (const [, k, v] of attrs.matchAll(/([a-zA-Z-]+)(?:="([^"]*)")?/g)) el.attrs[k] = v || '';
    stack[stack.length - 1].append(el);
    if (!['input', 'path', 'circle'].includes(tag)) stack.push(el);
  }
  assert.equal(stack.length, 1, 'the page\'s markup is balanced');
  doc.getElementById = (id) => doc.body.all((c) => c.attrs.id === id)[0];
  doc.createElement = (t) => new El(t);
  doc.createElementNS = (_, t) => new El(t);
  doc.createTextNode = (t) => new Text(t);
  doc.addEventListener = (k, f) => { doc.listeners[k] = f; };
  const [pathname, search] = address.split('?');
  const env = { document: doc, location: { pathname, search: search ? '?' + search : '' }, address,
    history: { replaceState: (_a, _b, to) => { env.address = to; } },
    sessionStorage: { getItem: (k) => storage[k] ?? null, setItem: (k, v) => { storage[k] = v; } },
    URLSearchParams, AbortController, Date, JSON, console,
    setTimeout: (f, ms) => { timers.set(++ticket, [f, ms]); return ticket; }, clearTimeout: (n) => timers.delete(n), setInterval: () => 0,
    getSelection: () => null,
    fetch: async (url) => {
      asked.push(url);
      const [status, body] = answers(url);
      if (!status) throw new TypeError('no server');
      return { ok: status === 200, status, json: async () => JSON.parse(JSON.stringify(body)) };
    } };
  env.window = env;
  env.scrollTo = () => {};  // paging returns to the document's top
  vm.runInNewContext(script, env);
  const settle = async () => { for (let i = 0; i < 30; i++) await null; await new Promise((ok) => setImmediate(ok)); };
  const tick = async (ms) => {
    const due = [...timers].filter(([, [, wait]]) => wait === ms);
    assert(due.length > 0, 'a timer of ' + ms);
    for (const [n, [f]] of due) { timers.delete(n); f(); }
    await settle();
  };
  return { doc, env, asked, timers, settle, tick, $: doc.getElementById, rows: () => doc.getElementById('h-rows').children, find: (name) => doc.body.all((c) => c.classList.contains(name)) };
}

const row = (n, more) => ({ run: 'run-' + n, result: 'merged', label: 'Merged', reason: 'Merge of pull request #' + (500 + n) + ' is recorded', issue: n, url: 'https://code.test/i/' + n,
  title: 'Title ' + n, project: 'acme/shop', pr: 500 + n, pr_url: 'https://code.test/p/' + n, known: true, started: '2026-12-26T15:00:00Z', ended: '2026-12-26T15:42:00Z', seconds: 2520, ...more });
const list = (rows, more) => ({ rows, total: rows.length, page: 1, pages: 1, size: 25, as_of: 4, newer: 0, counts: { all: rows.length, merged: rows.length },
  projects: [{ slug: 'acme/shop', url: '/map/acme-shop.html' }], oldest: '2026-11-03T10:00:00Z', ...more });
const detail = { ...row(1), facts: [{ mark: 'yes', text: 'Pull request #501 merged', at: '2026-12-26T15:40:00Z' }],
  steps: [{ name: 'Build', tone: 'done', seconds: 1020 }, { name: 'QA', tone: 'plain', seconds: null }] };

const tests = {
  async 'shows agent activity above the log as text, with a 0 and a missing figure told apart'() {
    const none = { runner: null, model: null, provider: null, effort: null, pool: null, seconds: null, tokens: null, tool_uses: null, input_tokens: null,
      output_tokens: null, cache_write_tokens: null, cache_read_tokens: null };
    const attempt = (more) => ({ step: 'Build', role: 'developer', issue: 7, dispatch: 1, label: 'a1b2c3d4', launch: 0, result: 'QA passed', tone: 'done', ...none, ...more });
    const answer = { ...detail, activity: { attempts: [
      attempt({ launch: 1, tokens: 0, input_tokens: 0, seconds: 0, model: '<img src=x onerror=alert(1)>', runner: 'codex', result: 'Launch failed, retried', tone: 'bad' }),
      attempt({ launch: 2, result: '' })], totals: { tokens: 0, recorded: 1, attempts: 2, partial: true }, note: 'One more thing.' } };
    const w = world((url) => url.startsWith('/api/history/run') ? [200, answer] : [200, list([row(1)])], '/history', {});
    await w.settle();
    await w.find('h-more')[0].click(); await w.settle();
    const box = w.find('h-act')[0];
    const body = w.find('h-body')[0];
    assert(box && body.nodes.indexOf(box) < body.nodes.indexOf(w.find('h-log')[0]), 'above the Log');
    assert.equal(box.all((c) => c.tagName === 'IMG').length, 0, 'text, never markup');
    const [first, second] = box.all((c) => c.tagName === 'LI' && c.parent && c.parent.attrs.class === 'h-alist');
    assert(first.textContent.includes('<img src=x onerror=alert(1)>') && first.textContent.includes('0 sec'));
    assert(!first.all((c) => c.classList.contains('h-a-cell'))[3].textContent.includes('Not recorded'), 'a recorded 0 is a figure');
    assert.equal(first.all((c) => c.classList.contains('h-a-cell'))[3].textContent, '0');
    assert.equal(second.all((c) => c.classList.contains('h-a-cell'))[3].textContent, 'Not recorded');
    assert.equal(second.all((c) => c.classList.contains('h-a-cell'))[4].textContent, 'Not recorded');
    assert(second.all((c) => c.tagName === 'DL')[0].textContent.includes('ProviderNot recorded'));
    assert.equal(w.find('h-atotal')[0].textContent, 'Partial: 1 of 2 attempts recorded tokens. At least 0 tokens.');
    assert.equal(box.all((c) => ['BUTTON', 'INPUT', 'A'].includes(c.tagName)).length, 0, 'read only');
  },
  async 'asks for one page of the list and for nothing of any run'() {
    const w = world(() => [200, list([row(1), row(2, { title: '<img src=x onerror=alert(1)>', pr: undefined, known: false, seconds: null, url: 'javascript:alert(1)' })])], '/history', {});
    await w.settle();
    assert.deepEqual(w.asked, ['/api/history?page=1']);
    assert.equal(w.rows().length, 2);
    const second = w.rows()[1];
    assert(second.textContent.includes('<img src=x onerror=alert(1)>') && second.textContent.includes('Unknown'));
    assert.equal(second.all((c) => c.tagName === 'A' || c.tagName === 'IMG').length, 0);
    assert(w.rows()[0].all((c) => c.tagName === 'A').every((a) => a.attrs.rel === 'noopener noreferrer'));
    assert(w.$('h-range').textContent === '1 to 2 of 2' && w.$('h-next').disabled && w.$('h-prev').disabled);
    assert(w.$('h-oldest').textContent.includes('2026') && w.$('h-say').textContent === '');
  },
  async 'loads details when a run is opened and its log when that is opened'() {
    let rows = [row(1), row(2)];
    const w = world((url) => url.startsWith('/api/history/run') ? [200, detail] : url.startsWith('/api/history/log')
      ? [200, { state: 'cut', note: 'Only the first 16 KB is shown.', lines: ['Run started', '<b>x</b>'] }] : [200, list(rows)], '/history', {});
    await w.settle();
    const press = w.find('h-more')[0];
    await press.click(); await w.settle();
    assert.deepEqual(w.asked.slice(1), ['/api/history/run?run=run-1']);
    assert.equal(press.attrs['aria-expanded'], 'true');
    assert(w.rows()[0].textContent.includes('Pull request #501 merged') && w.rows()[0].textContent.includes('17 min'));
    const logPress = w.find('h-log')[0].firstElementChild;
    await logPress.click(); await w.settle();
    assert.equal(w.asked[2], '/api/history/log?run=run-1');
    assert(w.find('h-log')[0].textContent.includes('<b>x</b>') && w.find('h-log')[0].textContent.includes('Only the first 16 KB'));
    // A refresh: the same elements, the same open log, the focus, and no second request for either.
    press.focus();
    const kept = [w.rows()[0], w.find('h-body')[0], w.find('h-log')[0]];
    rows = [row(1, { reason: 'changed' }), row(2)];
    await w.tick(15000);
    assert.equal(w.asked[3], '/api/history?page=1&as_of=4');
    assert.deepEqual([w.rows()[0] === kept[0], w.find('h-body')[0] === kept[1], w.find('h-log')[0] === kept[2]], [true, true, true]);
    assert(w.rows()[0].textContent.includes('changed') && w.doc.activeElement === w.find('h-more')[0], 'the focus stays on the redrawn row');
    assert.equal(w.asked.length, 4);
    await w.find('h-more')[0].click(); await w.settle();
    assert.equal(w.find('h-body').length, 0);
    await w.tick(15000);
    assert.equal(w.asked[4], '/api/history?page=1', 'nothing is held once the run is closed');
  },
  async 'keeps the filters, the page and the open run over a reload'() {
    const storage = {};
    const serve = (url) => url.startsWith('/api/history/run') ? [200, detail] : [200, list([row(1)], { page: 2, pages: 3, total: 60, newer: 2, counts: { all: 60, merged: 60, blocked: 0 } })];
    let w = world(serve, '/history?project=acme/shop&q=image&result=merged&page=2', storage);
    await w.settle();
    assert.equal(w.asked[0], '/api/history?project=acme%2Fshop&q=image&result=merged&page=2');
    assert.equal(w.env.address, '/history?project=acme/shop&q=image&result=merged&page=2');
    assert(w.$('h-q').value === 'image' && w.$('h-project').value === 'acme/shop' && !w.$('h-dash').hidden);
    assert(!w.$('h-newer').hidden && w.$('h-newer').textContent === 'Show 2 newer runs');
    assert(!w.env.address.includes('run-1'));
    await w.find('h-more')[0].click(); await w.settle();
    assert(!w.env.address.includes('run-1'), 'the address never names a run');
    w = world(serve, w.env.address, storage);
    await w.settle();
    assert.deepEqual(w.asked, ['/api/history?project=acme%2Fshop&q=image&result=merged&page=2', '/api/history/run?run=run-1']);
    await w.$('h-next').click(); await w.settle();
    assert(w.asked[2].includes('page=3') && w.asked[2].includes('as_of=4'));
    const chip = w.doc.body.all((c) => c.attrs['data-name'] === 'all')[0];
    await chip.click(); await w.settle();
    assert.equal(w.asked[3], '/api/history?project=acme%2Fshop&q=image&page=1');
  },
  async 'says so when the server is gone, goes on when it is back, and stops when signed out'() {
    let status = 0;
    const w = world(() => [status, status === 200 ? list([row(1)]) : {}], '/history', {});
    await w.settle();
    assert(w.find('live-lost').length === 1 && w.$('h-say').textContent.includes('could not be loaded'));
    status = 200; await w.tick(30000);
    assert(w.find('live-lost').length === 0 && w.rows().length === 1);
    status = 0; await w.tick(15000);
    assert(w.find('live-lost').length === 1 && w.rows().length === 1, 'the page keeps what it had');
    status = 403; await w.tick(30000);
    assert(w.rows().length === 0 && w.$('h-say').textContent.includes('signed out') && ![...w.timers.values()].some(([, ms]) => ms === 15000 || ms === 30000));
  },
  async 'goes to the sign-in when an account is signed out, and asks no more'() {
    let status = 200;
    const w = world(() => [status, status === 200 ? list([row(1)]) : {}], '/history', {});
    let loads = 0;
    w.env.location.reload = () => { loads += 1; };
    await w.settle();
    status = 401; await w.tick(15000);
    assert.equal(loads, 1);
    assert.equal(w.timers.size, 1, 'only the limit of the last request is left');
    assert.equal(w.find('live-lost').length, 0);
  },
  async 'has words for an empty list, for filters that match nothing and for a project out of reach'() {
    let w = world(() => [200, list([], { oldest: undefined })], '/history', {});
    await w.settle();
    assert(w.$('h-say').textContent.startsWith('No run has finished yet') && w.$('h-pages').hidden);
    w = world(() => [200, list([])], '/history?q=x', {});
    await w.settle();
    assert(w.$('h-say').textContent.includes('No finished run matches') && w.$('h-say').textContent.includes('Clear filters'));
    w = world((url) => url.includes('project') ? [404, { error: 'That run or project is not available.' }] : [200, list([row(1)])], '/history?project=nobody', {});
    await w.settle();
    assert(w.$('h-say').textContent.startsWith('That run or project is not available.'));
    await w.$('h-say').firstElementChild.click(); await w.settle();
    assert(w.rows().length === 1 && w.env.address === '/history');
  },
};

(async () => {
  let failed = 0;
  for (const [name, test] of Object.entries(tests)) {
    try { await test(); console.log('ok   ' + name); } catch (error) { failed++; console.log('FAIL ' + name + '\n' + (error.stack || error)); }
  }
  process.exitCode = failed ? 1 : 0;
})();

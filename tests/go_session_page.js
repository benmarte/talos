// What an open page does when the sign-in behind it ends. The pages' own live.js and session.js, as the
// dashboard serves them, run against a real dashboard with a small stand-in for the browser and a clock that
// the test turns. It needs Node only:
//
//   node tests/go_session_page.js /path/to/views.json
//
// views.json is what TestInspectAccess (internal/dashboard/oneport_inspect_test.go) writes. Everything goes to
// that test's port on 127.0.0.1 and changes its throwaway home alone. It says nothing about how a page looks.
'use strict';
const assert = require('assert');
const fs = require('fs');
const http = require('http');
const vm = require('vm');

const views = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const away = new URL(views.away), local = new URL(views.local);
assert(away.hostname === 'talos.localhost' && local.hostname === '127.0.0.1', 'only the fixture of TestInspectAccess');

class Jar {
  constructor() { this.cookies = {}; }
  // One request, no redirect followed.
  async send(method, path, { base = away, headers = {}, body } = {}) {
    const cookie = Object.entries(this.cookies).map(([k, v]) => k + '=' + v).join('; ');
    const answer = await new Promise((resolve, reject) => {
      const r = http.request({ host: '127.0.0.1', port: base.port, method, path, headers: { Host: base.host, ...(cookie && { Cookie: cookie }), ...headers } }, (res) => {
        const parts = [];
        res.on('data', (one) => parts.push(one)).on('end', () => resolve({ status: res.statusCode, headers: res.headers, text: Buffer.concat(parts).toString() }));
      });
      r.on('error', reject);
      r.end(body);
    });
    for (const one of answer.headers['set-cookie'] || []) {
      const [, name, value] = /^([^=]+)=([^;]*)/.exec(one);
      if (value) this.cookies[name] = value; else delete this.cookies[name];
    }
    return answer;
  }
  async page(path, base) {
    for (let i = 0; i < 5; i += 1) {
      const got = await this.send('GET', path, { base, headers: { Accept: 'text/html' } });
      if (![302, 303].includes(got.status)) return { ...got, path };
      path = got.headers.location;
    }
    throw new Error('too many redirects');
  }
  async post(path, body, csrf) {
    const got = await this.send('POST', path, { headers: { Origin: away.origin, 'Content-Type': 'application/json', ...(csrf && { 'X-CSRF-Token': csrf }) }, body: JSON.stringify(body) });
    assert.strictEqual(got.status, 200, `${path}: ${got.status}`);
  }
  async signIn(name) { await this.post('/signin/password', { name, password: views.password }); return this; }
  async token(path) { return /data-csrf="([0-9a-f]+)"/.exec((await this.page(path)).text)[1]; }
}
const person = (name) => new Jar().signIn(name);

// One tab. `screen()` is what somebody in front of it could read.
class Tab {
  constructor(jar, base = away) { Object.assign(this, { jar, base, now: Date.now(), hidden: false, reloads: 0, asked: [], answers: [], streams: [], busy: 0 }); }
  async open(path) {
    const got = await this.jar.page(path, this.base);
    this.path = got.path.split('?')[0];
    this.html = got.text;
    this.shown = (/<body[^>]*>([^]*)<\/body>/.exec(got.text) || [, got.text])[1];
    this.timers = [];
    this.streams = [];
    const attrs = (/<body([^>]*)>/.exec(got.text) || [, ''])[1];
    this.data = Object.fromEntries([...attrs.matchAll(/ data-([\w-]+)="([^"]*)"/g)].map(([, k, v]) => [k, v]));
    this.root = {};
    const tab = this, heard = { document: {}, window: {} };
    const listen = (where) => (kind, run) => { (heard[where][kind] ||= []).push(run); };
    this.heard = heard;
    const alive = this.live = {};  // timers and answers of an earlier page change nothing
    const document = {
      documentElement: { dataset: this.root },
      body: { dataset: this.data, append: (el) => { tab.shown += el.textContent; el.remove = () => { tab.shown = tab.shown.replace(el.textContent, ''); }; }, replaceChildren: (...els) => { tab.shown = els.map((el) => el.textContent).join(''); } },
      get hidden() { return tab.hidden; },
      createElement: () => ({ setAttribute() {}, style: {}, remove() {}, textContent: '' }),
      querySelectorAll: () => [], addEventListener: listen('document'), activeElement: null, title: '',
    };
    const setTimeout = (run, wait = 0) => { const one = { run, at: this.now + wait }; if (alive === this.live) this.timers.push(one); return one; };
    const clearTimeout = (one) => { this.timers = this.timers.filter((each) => each !== one); };
    const window = {
      document, clearTimeout, setTimeout, setInterval: (run, every) => { const again = () => { run(); setTimeout(again, every); }; setTimeout(again, every); },
      location: { pathname: this.path, reload: () => { this.reloads += 1; this.live = null; this.timers = []; this.next = this.path; } },
      scrollX: 0, scrollY: 0, scrollTo() {}, confirm: () => true, addEventListener: listen('window'),
      fetch: (url, options = {}) => this.fetch(url, options, alive),
      AbortSignal: { timeout: () => null },
      DOMParser: class { parseFromString(text) { const got = (/<body([^>]*)>/.exec(text) || [, ''])[1]; return { body: { dataset: Object.fromEntries([...got.matchAll(/ data-([\w-]+)="([^"]*)"/g)].map(([, k, v]) => [k, v])) }, querySelectorAll: () => [] }; } },
      EventSource: class { constructor(at) { this.at = at; this.readyState = 1; this.heard = {}; tab.streams.push(this); } addEventListener(kind, run) { this.heard[kind] = run; } close() { this.readyState = 2; } },
      Date: class extends Date { static now() { return tab.now; } },
    };
    window.window = window;
    vm.createContext(window);
    for (const [, src] of got.text.matchAll(/<script[^>]* src="(\/(?:live|session)\.js)"/g)) {
      const script = await this.jar.send('GET', src, { base: this.base });
      assert.strictEqual(script.status, 200, src);
      vm.runInContext(script.text, window, { filename: src });
    }
    return this;
  }
  async fetch(url, options, alive) {
    this.asked.push(url);
    this.busy += 1;
    try {
      const made = this.answers.length ? this.answers[0](url, options) : undefined;
      if (made instanceof Error) throw made;
      let got = made || await this.jar.send(options.method || 'GET', url, { base: this.base, headers: options.headers || {}, body: options.body });
      if ([302, 303].includes(got.status)) {
        if (options.redirect === 'manual') return { type: 'opaqueredirect', status: 0, ok: false };
        if (/^https?:/.test(got.headers.location)) throw new TypeError('another site');
        got = await this.jar.page(got.headers.location, this.base);
      }
      if (alive !== this.live) return new Promise(() => {});
      return { type: 'basic', status: got.status, ok: got.status >= 200 && got.status < 300, text: async () => got.text, json: async () => JSON.parse(got.text) };
    } finally { this.busy -= 1; }
  }
  async quiet() {  // every answer is there, and what follows from it
    for (let still = 0; still < 3;) { await new Promise((done) => setImmediate(done)); still = this.busy ? 0 : still + 1; }
    if (this.next) { const path = this.next; this.next = null; await this.open(path); }
  }
  async pass(ms, seen = () => {}) {
    const end = this.now + ms;
    for (;;) {
      await this.quiet();
      seen();
      const due = this.timers.filter((one) => one.at <= end).sort((a, b) => a.at - b.at)[0];
      if (!due) break;
      this.timers = this.timers.filter((one) => one !== due);
      this.now = Math.max(this.now, due.at);
      due.run();
    }
    this.now = end;
    await this.quiet();
  }
  fire(where, kind, event = {}) { for (const run of this.heard[where][kind] || []) run(event); }
  hide(on) { this.hidden = on; this.fire('document', 'visibilitychange'); }
  screen() { return this.root.asking ? '' : this.shown; }
}

const FLEET = 'with no controls or settings', PEOPLE = 'No self sign-up', ACCOUNT = 'Where you are signed in', OUTAGE = 'Not updating since';
const offline = () => new TypeError('Failed to fetch');
const steps = [];
const step = (name, run) => steps.push([name, run]);
const gone = (tab, words, what) => assert(!tab.shown.includes(words), what || 'what was private is still there');

// Everything that ends a sign-in on the server, while the browser goes on sending its cookie.
async function endByOthers(jar) { // as the same person, from another browser
  const other = await person(views.viewer);
  await other.post('/account/signout-others', {}, await other.token('/account'));
  assert(Object.keys(jar.cookies).length === 1, 'the cookie is still sent');
}
async function admin(path, name, body) {
  const jar = await person(views.admin), page = await jar.page('/access');
  const id = new RegExp('data-user="' + name + '"[^]*?data-id="([0-9a-f]{32})"').exec(page.text)[1];
  await jar.post(path, { id, ...body }, /data-csrf="([0-9a-f]+)"/.exec(page.text)[1]);
}

step('the Fleet leaves when the cookie is gone, also while a public page answers at its address', async () => {
  const tab = await new Tab(await person(views.viewer)).open('/');
  assert(tab.screen().includes(FLEET));
  await tab.pass(20000);
  assert(tab.screen().includes(FLEET) && tab.reloads === 0, 'a page of somebody who is signed in stays');
  tab.jar.cookies = {};
  await tab.pass(6000);
  gone(tab, FLEET);
  assert(tab.shown.includes('What we are building now'), 'and becomes the public page');
});
step('the Fleet leaves when the sign-in is ended elsewhere and the cookie is still sent', async () => {
  const tab = await new Tab(await person(views.viewer)).open('/');
  await endByOthers(tab.jar);
  await tab.pass(6000);
  gone(tab, FLEET);
});
for (const [path, words] of [['/map/acme-widget.html', 'mc-below'], ['/account', ACCOUNT], ['/history', 'h-rows']]) {
  step(`${path} leaves for the sign-in when the sign-in is ended elsewhere`, async () => {
    const tab = await new Tab(await person(views.viewer)).open(path);
    assert(tab.shown.includes(words));
    await endByOthers(tab.jar);
    await tab.pass(6000);
    gone(tab, words);
    assert.strictEqual(tab.path, '/signin');
  });
}
step('Users & access leaves when the role is lowered, and nothing of it stays', async () => {
  await admin('/access/user/role', views.limited, { role: 'admin' });
  const tab = await new Tab(await person(views.limited)).open('/access');
  assert(tab.shown.includes(PEOPLE));
  await admin('/access/user/role', views.limited, { role: 'viewer' });
  await tab.pass(6000);
  gone(tab, PEOPLE);
  assert.strictEqual(tab.path, '/signin');
});
step('the pages of a disabled account leave', async () => {
  const tab = await new Tab(await person(views.limited)).open('/');
  await admin('/access/user/disable', views.limited, { on: true });
  await tab.pass(6000);
  gone(tab, FLEET);
  await admin('/access/user/disable', views.limited, { on: false });
});
step('a page becomes that of the person who signed in after it was made', async () => {
  const tab = await new Tab(await person(views.viewer)).open('/');
  await tab.jar.signIn(views.admin);
  await tab.pass(6000);
  gone(tab, FLEET);
  assert(tab.shown.includes('plus Stop, settings, users'), 'the Fleet of the admin');
});
step('a tab that comes back shows nothing before the server has answered', async () => {
  const tab = await new Tab(await person(views.viewer)).open('/account');
  tab.hide(true);
  tab.now += 30000;
  await endByOthers(tab.jar);
  tab.hide(false);
  assert(!tab.screen().includes(ACCOUNT), 'it is back on the screen with the page of the ended sign-in');
  await tab.pass(3000, () => assert(!tab.screen().includes(ACCOUNT)));
  assert.strictEqual(tab.path, '/signin');
  const mine = await new Tab(await person(views.viewer)).open('/account');
  mine.hide(true);
  mine.now += 30000;
  mine.hide(false);
  await mine.quiet();
  assert(mine.screen().includes(ACCOUNT) && mine.reloads === 0, 'somebody who is still signed in has the page back');
});
step('a page out of the browser\'s back and forward store shows nothing before the server has answered', async () => {
  const tab = await new Tab(await person(views.viewer)).open('/account');
  tab.fire('window', 'pagehide', { persisted: true });
  await endByOthers(tab.jar);
  tab.fire('window', 'pageshow', { persisted: true });
  assert(!tab.screen().includes(ACCOUNT));
  await tab.pass(3000, () => assert(!tab.screen().includes(ACCOUNT)));
  assert.strictEqual(tab.path, '/signin');
});
step('a tab that nobody looks at leaves by itself', async () => {
  const tab = await new Tab(await person(views.viewer)).open('/');
  tab.hide(true);
  await endByOthers(tab.jar);
  await tab.pass(61000);
  gone(tab, FLEET);
});
step('the end of the stream asks at once', async () => {
  const tab = await new Tab(await person(views.admin)).open('/');
  assert.strictEqual(tab.streams.length, 1);
  tab.jar.cookies = {};
  tab.now += 2500;
  tab.streams[0].readyState = 0;
  tab.streams[0].heard.error();
  await tab.pass(0);
  gone(tab, 'plus Stop, settings, users');
});
step('a stream that fails again and again causes no storm of questions, and is opened again', async () => {
  const tab = await new Tab(await person(views.admin)).open('/');
  await tab.pass(3000);
  tab.asked = [];
  for (let i = 0; i < 200; i += 1) { tab.streams[0].readyState = 0; tab.streams[0].heard.error(); await tab.pass(50); }
  assert(tab.asked.length <= 20, `${tab.asked.length} questions in 10 s`);
  tab.streams[0].readyState = 2;
  tab.streams[0].heard.error();
  await tab.pass(15000);
  assert.strictEqual(tab.streams.length, 2, 'a stream that was closed for good is opened once more');
  assert.strictEqual(tab.reloads, 0);
});
step('a server that does not answer, or answers with a fault, leaves the page and says so', async () => {
  const tab = await new Tab(await person(views.viewer)).open('/');
  for (const answer of [offline, () => ({ status: 503, headers: {}, text: '' }), () => ({ status: 500, headers: {}, text: '' })]) {
    tab.answers = [answer];
    await tab.pass(30000);
    assert(tab.screen().includes(FLEET) && tab.screen().includes(OUTAGE) && tab.reloads === 0, 'the page keeps what it had');
    tab.hide(true);
    await tab.pass(70000);
    tab.hide(false);
    await tab.pass(1000);
    assert(tab.screen().includes(FLEET) && tab.reloads === 0, 'also after it was hidden');
    tab.answers = [];
    await tab.pass(12000);
    assert(tab.screen().includes(FLEET) && !tab.screen().includes(OUTAGE) && tab.reloads === 0, 'and goes on when the server is back');
  }
});
step('sent to another service to sign in is an end, not an outage', async () => {
  const tab = await new Tab(await person(views.viewer)).open('/');
  tab.answers = [() => ({ status: 302, headers: { location: 'https://sign-in.example.invalid/' }, text: '' })];
  await tab.pass(2500);
  assert.strictEqual(tab.reloads, 1);
});
step('a refusal takes the page away', async () => {
  const tab = await new Tab(await person(views.viewer)).open('/');
  tab.answers = [() => ({ status: 403, headers: {}, text: '' })];
  await tab.pass(2500);
  assert.strictEqual(tab.reloads, 1);
});
step('a stop without a sign-in leaves too', async () => {
  const tab = await new Tab(await person(views.admin)).open('/');
  tab.jar.cookies = {};
  const status = { textContent: '' }, button = { disabled: false, dataset: { stop: 'soon' } };
  const card = { dataset: { run: 'r', seen: 's', label: 'l' }, querySelector: () => status, querySelectorAll: () => [button] };
  button.closest = (what) => what === '[data-run]' ? card : button;
  tab.fire('document', 'click', { target: button });
  await tab.pass(0);
  gone(tab, 'plus Stop, settings, users');
  assert(tab.asked.includes('/stop-lane') && tab.reloads === 1);
});
step('the local page is taken away when its key is not good any more, and stays through an outage', async () => {
  const jar = new Jar();
  await jar.page(views.link.slice(views.local.length), local);
  if (!Object.keys(jar.cookies).length) await jar.send('POST', '/local', { base: local, headers: { Origin: local.origin, 'X-Talos-Token': new URL(views.link).searchParams.get('t') } });
  const tab = await new Tab(jar, local).open('/');
  assert(tab.shown.includes('Users &amp; access'));
  tab.answers = [offline];
  await tab.pass(10000);
  assert(tab.screen().includes(OUTAGE) && tab.reloads === 0);
  tab.answers = [];
  jar.cookies = {};
  await tab.pass(12000);
  gone(tab, 'Users &amp; access');
  assert(tab.reloads === 1 && /talos ui/.test(tab.shown), 'the page that says how to get back in');
});

(async () => {
  let bad = 0;
  for (const [name, run] of steps) {
    try { await run(); console.log('  ok  ' + name); } catch (error) { bad += 1; console.log('FAILED ' + name + ': ' + String(error.message).split('\n')[0].slice(0, 160)); }
  }
  console.log(`${steps.length - bad} of ${steps.length} steps passed`);
  process.exit(bad ? 1 : 0);
})();

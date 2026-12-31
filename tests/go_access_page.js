// The scripts of the sign-in, account and Users & access pages against a real dashboard, with a small
// stand-in for the browser's document. It needs Node only:
//
//   node tests/go_access_page.js /path/to/views.json
//
// views.json is what TestInspectAccess (internal/dashboard/oneport_inspect_test.go) writes. Everything
// goes to that test's port on 127.0.0.1 and changes its throwaway home alone. It shows that what the
// scripts send is what the server takes, a passkey and an authenticator's code included. It says
// nothing about how a page looks. No password, key or link is printed.
'use strict';
const assert = require('assert');
const crypto = require('crypto');
const fs = require('fs');
const http = require('http');
const vm = require('vm');

const views = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const away = new URL(views.away);
assert(/^talos\.localhost$/.test(away.hostname), 'only the fixture of TestInspectAccess');

// ── the document ────────────────────────────────────────────────────────────
const VOID = new Set(['meta', 'link', 'input', 'br', 'hr', 'img', 'path', 'circle', 'line', 'rect']);
const entity = (s) => s.replace(/&#(\d+);/g, (_, n) => String.fromCharCode(n)).replace(/&#x([0-9a-f]+);/gi, (_, n) => String.fromCharCode(parseInt(n, 16)))
  .replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&quot;/g, '"').replace(/&amp;/g, '&');
const camel = (s) => s.replace(/-(\w)/g, (_, c) => c.toUpperCase());
const dash = (s) => s.replace(/[A-Z]/g, (c) => '-' + c.toLowerCase());

class Node {
  constructor(tag, attrs, page) { Object.assign(this, { tag, attrs, page, nodes: [], parent: null, heard: {}, typed: undefined, ticked: undefined }); }
  get tagName() { return this.tag.toUpperCase(); }
  get id() { return this.attrs.id || ''; }
  set className(v) { this.attrs.class = v; }
  get dataset() {
    const at = this.attrs;
    return new Proxy({}, { get: (_, k) => typeof k === 'string' ? at['data-' + dash(k)] : undefined, set: (_, k, v) => { at['data-' + dash(k)] = String(v); return true; } });
  }
  get hidden() { return 'hidden' in this.attrs; }
  set hidden(on) { if (on) this.attrs.hidden = ''; else delete this.attrs.hidden; }
  get disabled() { return 'disabled' in this.attrs; }
  set disabled(on) { if (on) this.attrs.disabled = ''; else delete this.attrs.disabled; }
  get type() { return this.attrs.type || (this.tag === 'button' ? 'submit' : ''); }
  get name() { return this.attrs.name || ''; }
  get href() { return this.attrs.href; }
  set href(v) { this.attrs.href = v; }
  set title(v) { this.attrs.title = v; }
  get children() { return this.nodes.filter((n) => n instanceof Node); }
  *walk() { for (const n of this.children) { yield n; yield* n.walk(); } }
  get textContent() { return this.nodes.map((n) => typeof n === 'string' ? n : n.textContent).join(''); }
  set textContent(v) { this.nodes = [String(v)]; }
  set innerHTML(html) { this.nodes = parse(html, this.page).nodes; for (const n of this.children) n.parent = this; }
  get value() {
    if (this.tag === 'select') return this.typed ?? (this.found('option').find((o) => 'selected' in o.attrs) || this.found('option')[0]).attrs.value;
    return this.typed ?? this.attrs.value ?? '';
  }
  set value(v) { this.typed = String(v); }
  get checked() { return this.ticked ?? 'checked' in this.attrs; }
  set checked(v) { this.ticked = !!v; }
  get form() { return this.closest('form'); }
  get elements() { return new Proxy({}, { get: (_, k) => [...this.walk()].find((n) => n.name === k) }); }
  reset() { for (const n of this.walk()) n.typed = n.ticked = undefined; }
  append(...list) { for (const n of list) { n.parent = this; this.nodes.push(n); } }
  remove() { this.parent.nodes.splice(this.parent.nodes.indexOf(this), 1); this.parent = null; }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  matches(selector) { return selector.split(',').some((one) => fits(this, one.trim())); }
  closest(selector) { for (let n = this; n; n = n.parent) if (n.matches(selector)) return n; return null; }
  found(selector) { return [...this.walk()].filter((n) => n.matches(selector)); }
  querySelectorAll(selector) { return this.found(selector); }
  querySelector(selector) { return this.found(selector)[0] || null; }
  addEventListener(kind, run) { (this.heard[kind] ||= []).push(run); }
  focus() { this.page.focus = this; }
  select() {}
  scrollIntoView() {}
  showModal() { this.open = true; }
  close() { this.open = false; }
}
function fits(el, selector) {
  const parts = selector.match(/(?:\[[^\]]*\]|[^\s[])+/g);
  if (!simple(el, parts.pop())) return false;
  let up = el.parent;
  while (parts.length) {
    while (up && !simple(up, parts[parts.length - 1])) up = up.parent;
    if (!up) return false;
    parts.pop(); up = up.parent;
  }
  return true;
}
function simple(el, one) {
  let rest = one;
  while (rest) {
    let m;
    if ((m = /^\[([\w-]+)(?:="([^"]*)")?\]/.exec(rest))) { if (!(m[1] in el.attrs) || m[2] !== undefined && el.attrs[m[1]] !== m[2]) return false; }
    else if ((m = /^\[([\w-]+)=([\w-]+)\]/.exec(rest))) { if (el.attrs[m[1]] !== m[2]) return false; }
    else if ((m = /^#([\w-]+)/.exec(rest))) { if (el.id !== m[1]) return false; }
    else if ((m = /^\.([\w-]+)/.exec(rest))) { if (!(el.attrs.class || '').split(/\s+/).includes(m[1])) return false; }
    else if ((m = /^:checked/.exec(rest))) { if (!el.checked) return false; }
    else if ((m = /^\w+/.exec(rest))) { if (el.tag !== m[0]) return false; }
    else throw new Error('the stand-in does not know the selector ' + one);
    rest = rest.slice(m[0].length);
  }
  return true;
}
function parse(html, page) {
  const root = new Node('#root', {}, page);
  let at = root;
  const token = /<!--[^]*?-->|<!doctype[^>]*>|<\/(\w+)\s*>|<([\w-]+)((?:\s+[\w:-]+(?:="[^"]*"|='[^']*')?)*)\s*(\/?)>|[^<]+/gi;
  for (const m of html.matchAll(token)) {
    if (m[1]) { let up = at; while (up !== root && up.tag !== m[1].toLowerCase()) up = up.parent; if (up !== root) at = up.parent; continue; }
    if (!m[2]) { if (m[0][0] !== '<') at.nodes.push(entity(m[0])); continue; }
    const attrs = {};
    for (const a of m[3].matchAll(/([\w:-]+)(?:="([^"]*)"|='([^']*)')?/g)) attrs[a[1].toLowerCase()] = entity(a[2] ?? a[3] ?? '');
    const el = new Node(m[2].toLowerCase(), attrs, page);
    el.parent = at; at.nodes.push(el);
    // A browser finds a form's fields under their names on the form itself, over its own properties.
    const form = attrs.name && at.closest('form');
    if (form) Object.defineProperty(form, attrs.name, { value: el, configurable: true });
    if (!m[4] && !VOID.has(el.tag)) at = el;
  }
  return root;
}

// ── the browser ─────────────────────────────────────────────────────────────
const said = [];
class Browser {
  constructor() { this.cookie = ''; this.waiting = 0; this.asked = []; this.answers = []; this.keys = []; }
  send(method, path, body, headers = {}) {
    return new Promise((done, fail) => {
      const r = http.request({ host: '127.0.0.1', port: away.port, method, path, headers: { Host: away.host, Accept: method === 'GET' ? 'text/html' : '*/*', ...(this.cookie && { Cookie: this.cookie }), ...(method === 'POST' && { Origin: away.origin, 'Sec-Fetch-Site': 'same-origin' }), ...headers } }, (res) => {
        let text = '';
        for (const one of res.headers['set-cookie'] || []) { const [pair] = one.split(';'); this.cookie = /Max-Age=0/.test(one) ? '' : pair; }
        res.setEncoding('utf8'); res.on('data', (d) => { text += d; }); res.on('end', () => done({ status: res.statusCode, headers: res.headers, text }));
      });
      r.on('error', fail); r.end(body);
    });
  }
  async open(address) {
    const url = new URL(address, away);
    let answer = await this.send('GET', url.pathname + url.search);
    for (let hops = 0; answer.status === 303 && hops < 5; hops += 1) {
      const to = new URL(answer.headers.location, url); url.pathname = to.pathname; url.search = to.search; url.hash = '';
      answer = await this.send('GET', url.pathname + url.search);
    }
    this.status = answer.status; this.url = url; this.next = null;
    const page = this.doc = parse(answer.text, this);
    const body = page.querySelector('body') || page, me = this;
    const location = { get search() { return url.search; }, get hash() { return url.hash; }, get pathname() { return url.pathname; }, get origin() { return away.origin; }, get href() { return url.href; },
      replace(to) { me.next = to; }, reload() { me.next = url.pathname + url.search; } };
    const window = { confirm: (q) => { me.asked.push(q); return true; }, prompt: (q, was) => { me.asked.push(q); return was; }, PublicKeyCredential: function PublicKeyCredential() {}, getSelection: () => ({ selectAllChildren() {} }) };
    const document = { body, activeElement: null, getElementById: (id) => page.querySelector('#' + id), querySelector: (s) => page.querySelector(s), querySelectorAll: (s) => page.querySelectorAll(s), createElement: (tag) => new Node(tag, {}, me), addEventListener() {} };
    const fetchIt = async (path, init) => {
      this.waiting += 1;
      const got = await this.send(init.method, path, init.body, init.headers).finally(() => { this.waiting -= 1; });
      this.answers.push([path, got.status]);
      return { ok: got.status >= 200 && got.status < 300, status: got.status, headers: { get: (name) => got.headers[name.toLowerCase()] ?? null }, json: async () => JSON.parse(got.text) };
    };
    const world = vm.createContext({ window, document, location, history: { replaceState: (_, __, to) => { const u = new URL(to, away); url.search = u.search; url.hash = u.hash; } }, navigator: { credentials: this.credentials() },
      fetch: fetchIt, URL, URLSearchParams, btoa, atob, Uint8Array, console, setTimeout, clearTimeout });
    Object.assign(window, { window });
    for (const script of page.querySelectorAll('script')) {
      const src = script.attrs.src;
      if (src !== '/access.js' && src !== '/people.js') continue; // the shared ones have tests of their own
      const code = await this.send('GET', src);
      assert.strictEqual(code.status, 200, src);
      vm.runInContext(code.text, world, { filename: src });
      Object.assign(world, { talosAccess: window.talosAccess });
    }
    return this;
  }
  $(selector) { const el = this.doc.querySelector(selector); assert(el, 'no ' + selector + ' on ' + this.url.pathname); return el; }
  shown(selector) { for (let n = this.$(selector); n; n = n.parent) if (n.hidden) return false; return true; }
  async fire(el, kind) {
    const event = { target: el, preventDefault() { this.stopped = true; } }, runs = [];
    for (let n = el; n; n = n.parent) for (const run of n.heard[kind] || []) runs.push(run(event));
    return { event, runs };
  }
  async settle(runs) { // until the page asks nothing more, or leaves
    const end = Date.now() + 20000;
    for (let quiet = 0; quiet < 3; quiet = this.waiting ? 0 : quiet + 1) {
      if (Date.now() > end) throw new Error('the page hangs');
      await new Promise((done) => setTimeout(done, 15));
    }
    await Promise.all(runs);
    if (this.next !== null) await this.open(this.next);
  }
  async click(selector) {
    const el = typeof selector === 'string' ? this.$(selector) : selector;
    assert(!el.disabled, 'a disabled button');
    if (el.type === 'checkbox') { el.checked = !el.checked; return this.settle((await this.fire(el, 'change')).runs); }
    const { runs } = await this.fire(el, 'click');
    if (el.type === 'submit' && el.form) runs.push(...(await this.fire(el.form, 'submit')).runs);
    return this.settle(runs);
  }
  async choose(selector, value) { const el = this.$(selector); el.value = value; return this.settle((await this.fire(el, 'change')).runs); }
  type(selector, text) { const el = this.$(selector); assert(!el.disabled); el.value = text; }
  async signOut() {
    const token = this.$('form[action="/signout"] input').attrs.value;
    const got = await this.send('POST', '/signout', 'csrf_token=' + token, { 'Content-Type': 'application/x-www-form-urlencoded' });
    assert.strictEqual(got.status, 303); assert.strictEqual(this.cookie, '');
  }
  // A device with passkeys: ES256, present and verified, no attestation.
  credentials() {
    const me = this, sha = (d) => crypto.createHash('sha256').update(d).digest(), b64 = (b) => Buffer.from(b).toString('base64url');
    const flagged = (rp, flags, count) => { const c = Buffer.alloc(4); c.writeUInt32BE(count); return Buffer.concat([sha(rp), Buffer.from([flags]), c]); };
    const client = (type, challenge) => Buffer.from(JSON.stringify({ type, challenge: b64(challenge), origin: away.origin, crossOrigin: false }));
    const cose = (key) => { const j = key.export({ format: 'jwk' }); return Buffer.concat([Buffer.from([0xa5, 1, 2, 3, 0x26, 0x20, 1, 0x21, 0x58, 32]), Buffer.from(j.x, 'base64url'), Buffer.from([0x22, 0x58, 32]), Buffer.from(j.y, 'base64url')]); };
    return {
      async create({ publicKey: o }) {
        assert(o.pubKeyCredParams.some((p) => p.alg === -7) && o.authenticatorSelection.userVerification === 'required' && o.rp.id === away.hostname);
        const { privateKey, publicKey } = crypto.generateKeyPairSync('ec', { namedCurve: 'P-256' }), id = crypto.randomBytes(20);
        me.keys.push({ id, privateKey, user: Buffer.from(o.user.id), rp: o.rp.id, count: 0 });
        const data = Buffer.concat([flagged(o.rp.id, 0x45, 0), Buffer.alloc(16), Buffer.from([0, id.length]), id, cose(publicKey)]);
        const length = Buffer.from([0x58, data.length]);
        const object = Buffer.concat([Buffer.from([0xa3, 0x63]), Buffer.from('fmt'), Buffer.from([0x64]), Buffer.from('none'), Buffer.from([0x67]), Buffer.from('attStmt'), Buffer.from([0xa0, 0x68]), Buffer.from('authData'), length, data]);
        return { id: b64(id), response: { clientDataJSON: client('webauthn.create', o.challenge), attestationObject: object } };
      },
      async get({ publicKey: o }) {
        const key = me.keys.find((k) => k.rp === o.rpId);
        if (!key) throw new Error('NotAllowedError');
        const data = flagged(o.rpId, 0x05, 0), json = client('webauthn.get', o.challenge);
        const signature = crypto.sign('sha256', Buffer.concat([data, sha(json)]), key.privateKey);
        return { id: b64(key.id), response: { clientDataJSON: json, authenticatorData: data, signature, userHandle: key.user } };
      },
    };
  }
}

function totp(secret, ahead) {
  const bits = [...secret.replace(/\s/g, '')].map((c) => 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'.indexOf(c).toString(2).padStart(5, '0')).join('');
  const key = Buffer.from(bits.match(/.{8}/g).map((b) => parseInt(b, 2))), step = Buffer.alloc(8);
  step.writeBigUInt64BE(BigInt(Math.floor(Date.now() / 30000) + ahead));
  const mac = crypto.createHmac('sha1', key).update(step).digest(), at = mac[19] & 15;
  return String((mac.readUInt32BE(at) & 0x7fffffff) % 1e6).padStart(6, '0');
}

const steps = [];
const step = (name, run) => steps.push([name, run]);
const b = new Browser();
const PHRASE = 'a phrase for the fixture 9', NEXT = 'another phrase for it 10';
async function signIn(name, password) {
  await b.open('/signin');
  b.type('#tx-password input[name=name]', name); b.type('#tx-password input[name=password]', password);
  await b.click('#tx-password button');
}
let link;

step('a wrong password is refused in words', async () => {
  await signIn(views.viewer, 'not the password at all');
  assert.strictEqual(b.url.pathname, '/signin'); assert(/did not work/i.test(b.$('#tx-signin .tx-error').textContent)); assert.strictEqual(b.cookie, '');
});
step('a private address leads to the sign-in and back', async () => {
  await b.open('/map/acme-widget.html');
  assert.strictEqual(b.url.pathname + b.url.search, '/signin?next=%2Fmap%2Facme-widget.html');
  b.type('#tx-password input[name=name]', views.viewer); b.type('#tx-password input[name=password]', views.password);
  await b.click('#tx-password button');
  assert.strictEqual(b.url.pathname, '/map/acme-widget.html'); assert.strictEqual(b.status, 200);
  await b.signOut();
});
step('a next that leaves the site is ignored', async () => {
  for (const next of ['//evil.example/', 'https://evil.example/', '/\\evil.example', 'javascript:alert(1)']) {
    await b.open('/signin?next=' + encodeURIComponent(next));
    b.type('#tx-password input[name=name]', views.viewer); b.type('#tx-password input[name=password]', views.password);
    await b.click('#tx-password button');
    assert.strictEqual(b.url.host + b.url.pathname, away.host + '/'); await b.signOut();
  }
});
step('an admin invites somebody for one project', async () => {
  await signIn(views.admin, views.password); await b.open('/access');
  assert(!b.shown('#tx-add')); await b.click('button[data-act=add]'); assert(b.shown('#tx-add'));
  b.type('#tx-add input[name=name]', 'rosa.diaz');
  await b.click('#tx-add .btn.primary');
  assert(/at least one project/i.test(b.$('#tx-problem').textContent), 'no projects chosen');
  await b.click('#tx-add input[name=project][value="acme/docs"]');
  await b.click('#tx-add .btn.primary');
  assert(b.shown('#tx-new-code')); link = b.$('#tx-new-code [data-link]').textContent;
  assert(/^http:\/\/talos\.localhost:\d+\/enroll#name=rosa\.diaz&code=[A-Z2-9-]{23}$/.test(link), 'the link');
});
step('projects, role, email and visibility', async () => {
  await b.open('/access');
  await b.click('tr[data-user="lim"] form[data-form=projects] input[value="acme/docs"]');
  await b.click('tr[data-user="lim"] form[data-form=projects] button');
  assert(b.$('tr[data-user="lim"] td[data-head=Projects] summary').textContent.startsWith('2 of '));
  await b.click('tr[data-user="lim"] form[data-form=projects] input[name=all]');
  assert(b.$('tr[data-user="lim"] form[data-form=projects] input[name=project]').disabled);
  await b.click('tr[data-user="lim"] form[data-form=projects] button');
  assert(b.$('tr[data-user="lim"] td[data-head=Projects] summary').textContent.startsWith('All '));
  b.type('tr[data-user="lim"] form[data-form=email] input[name=email]', 'new@example.invalid');
  await b.click('tr[data-user="lim"] form[data-form=email] button');
  assert(b.$('tr[data-user="lim"] th').textContent.includes('new@example.invalid'));
  await b.choose('select[data-act=project][data-slug="acme/docs"]', 'stages');
  assert.strictEqual(b.$('select[data-act=project][data-slug="acme/docs"]').value, 'stages');
  assert(b.asked.some((q) => /share the stages/i.test(q)));
  b.type('form[data-form=name][data-slug="acme/docs"] input[name=label]', 'Acme Docs');
  await b.click('form[data-form=name][data-slug="acme/docs"] button');
  assert.strictEqual(b.$('form[data-form=name][data-slug="acme/docs"] input[name=label]').value, 'Acme Docs');
  assert.strictEqual(b.$('select[data-act=project][data-slug="acme/docs"]').value, 'stages');
  await b.choose('select[data-act=project][data-slug="acme/docs"]', 'private');
  assert.strictEqual(b.$('select[data-act=project][data-slug="acme/docs"]').value, 'private');
});
step('the last admin stays, and the page says so', async () => {
  await b.choose('tr[data-user="ann"] select[data-act=role]', 'viewer');
  assert(/last admin/i.test(b.$('#tx-problem').textContent)); assert.strictEqual(b.$('tr[data-user="ann"] select').value, 'admin');
});
step('disable, enable, delete', async () => {
  await b.click('tr[data-user="lim"] button[data-act=disable]'); assert(b.$('tr[data-user="lim"] th').textContent.includes('Disabled'));
  await b.click('tr[data-user="lim"] button[data-act=enable]'); assert(!b.$('tr[data-user="lim"] th').textContent.includes('Disabled'));
  await b.click('tr[data-user="lim"] button[data-act=remove]'); assert.strictEqual(b.doc.querySelector('tr[data-user="lim"]'), null);
  await b.signOut();
});
step('the link sets a password, once', async () => {
  await b.open(link);
  assert.strictEqual(b.url.hash, '', 'the code stays in the address'); assert.strictEqual(b.$('#tx-enroll input[name=name]').value, 'rosa.diaz');
  b.type('#tx-enroll input[name=password]', PHRASE); b.type('#tx-enroll input[name=again]', 'something else 11');
  await b.click('#tx-enroll button'); assert(/not the same/.test(b.$('#tx-enroll .tx-error').textContent));
  b.type('#tx-enroll input[name=again]', PHRASE); await b.click('#tx-enroll button');
  assert.strictEqual(b.url.pathname, '/account'); await b.open('/');
  const text = b.doc.textContent; assert(text.includes('acme/docs') || text.includes('docs')); assert(!text.includes('acme/widget') && !text.includes('hidden/'));
  await b.signOut(); await b.open(link);
  b.type('#tx-enroll input[name=password]', PHRASE); b.type('#tx-enroll input[name=again]', PHRASE); await b.click('#tx-enroll button');
  assert(/did not work/i.test(b.$('#tx-enroll .tx-error').textContent)); assert.strictEqual(b.cookie, '');
});
step('another password signs the others out', async () => {
  await signIn('rosa.diaz', PHRASE); const old = b.cookie;
  await b.open('/account'); b.type('#tx-new-password input[name=password]', NEXT); b.type('#tx-new-password input[name=again]', NEXT);
  await b.click('#tx-new-password button'); assert.strictEqual(b.url.pathname, '/account'); assert.notStrictEqual(b.cookie, old);
  const now = b.cookie; b.cookie = old; assert.strictEqual((await b.send('GET', '/account')).status, 303); b.cookie = now;
});
step('an authenticator app: set up, sign in with a code, a code works once', async () => {
  await b.click('button[data-act=totp-new]'); assert(b.shown('#tx-totp'));
  const secret = b.$('#tx-totp [data-secret]').textContent; assert(/^otpauth:\/\/totp\//.test(b.$('#tx-totp [data-link]').href));
  b.type('#tx-totp input[name=code]', '000000'); await b.click('#tx-totp button'); assert(!b.shown('#tx-codes'));
  b.type('#tx-totp input[name=code]', totp(secret, -1)); await b.click('#tx-totp button');
  assert(b.shown('#tx-codes')); const codes = b.doc.querySelectorAll('#tx-codes li').map((li) => li.textContent); assert.strictEqual(codes.length, 10);
  await b.signOut(); await signIn('rosa.diaz', NEXT);
  assert(b.shown('#tx-code') && !b.shown('#tx-password')); assert.strictEqual(b.cookie, '');
  b.type('#tx-code input[name=code]', totp(secret, -1)); await b.click('#tx-code button'); assert(/did not work/i.test(b.$('#tx-signin .tx-error').textContent), 'a used code');
  b.type('#tx-code input[name=code]', totp(secret, 0)); await b.click('#tx-code button'); assert.strictEqual(b.url.pathname, '/');
  await b.signOut(); await signIn('rosa.diaz', NEXT);
  b.type('#tx-code input[name=code]', codes[0].toLowerCase()); await b.click('#tx-code button'); assert.strictEqual(b.url.pathname, '/', 'a recovery code');
});
step('a passkey: add it and sign in with it', async () => {
  await b.open('/account'); await b.click('button[data-act=passkey-new]');
  assert(b.$('button[data-act=passkey-drop]'), 'the passkey is listed'); await b.signOut();
  await b.open('/signin'); assert(b.shown('#tx-passkey')); await b.click('#tx-passkey'); assert.strictEqual(b.url.pathname, '/');
  await b.open('/account'); await b.click('button[data-act=passkey-drop]'); assert.strictEqual(b.doc.querySelector('button[data-act=passkey-drop]'), null);
  await b.click('button[data-act=totp-off]'); assert(b.shown('button[data-act=totp-new]')); await b.signOut();
});

(async () => {
  let failed = 0;
  for (const [name, run] of steps) {
    try { await run(); console.log('  ok  ' + name); } catch (error) {
      failed += 1;
      console.log('FAIL  ' + name + ': ' + String(error.message).split('\n')[0].replace(/code=[\w-]+/g, 'code=[hidden]') + '\n      ' + (error.stack || '').split('\n').filter((l) => /go_access_page|\/access\.js|\/people\.js/.test(l)).slice(0, 3).join('\n      '));
      if (b.answers.length) console.log('      last answers: ' + b.answers.slice(-3).map((a) => a.join(' ')).join(', '));
      b.cookie = '';
    }
  }
  console.log(`${steps.length - failed} of ${steps.length} steps passed`);
  process.exit(failed ? 1 : 0);
})();

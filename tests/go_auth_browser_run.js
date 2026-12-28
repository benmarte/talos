// Runs tests/go_auth_browser.js in a Chromium of its own, with an empty profile that is deleted
// afterwards. It installs nothing: it uses the puppeteer-core that is already there.
//
//   CHROME=/path/to/Chromium PUPPETEER=/path/to/node_modules/puppeteer-core \
//     node tests/go_auth_browser_run.js /path/to/views.json [phase ...]
//
// views.json is what TestInspectAccess writes. SHOTS=/existing/private/folder adds pictures of the
// made-up pages. The browser reaches the two addresses of that test and nothing else. The answer is one
// line of JSON without a password, key, link or cookie; the exit status is 0 when everything passed.
'use strict';
const fs = require('fs');
const os = require('os');
const path = require('path');

// CHECKER=go_touch_browser.js picks the other checker of this folder (a plain file name; default go_auth_browser.js).
const checker = process.env.CHECKER || 'go_auth_browser.js';
async function main() {
  if (!/^go_[a-z_]+_browser\.js$/.test(checker)) throw new Error('CHECKER is a file name like go_touch_browser.js');
  const [file, ...phases] = process.argv.slice(2);
  if (!file || !process.env.CHROME || !process.env.PUPPETEER) throw new Error('set CHROME and PUPPETEER, and name views.json');
  const options = JSON.parse(fs.readFileSync(file, 'utf8'));
  const allowed = [options.away, options.local];
  if (!/^http:\/\/talos\.localhost:\d+$/.test(options.away || '') || !/^http:\/\/127\.0\.0\.1:\d+$/.test(options.local || '')) throw new Error('that is not the fixture of TestInspectAccess');
  if (/:(7410|7411)$/.test(allowed.join('\n'))) throw new Error('that is the port of a real dashboard');
  if (phases.length) options.phases = phases;
  if (process.env.SHOTS) options.shots = path.resolve(process.env.SHOTS);
  const check = eval('(' + fs.readFileSync(path.join(__dirname, checker), 'utf8').trim().replace(/;$/, '') + ')');
  const profile = fs.mkdtempSync(path.join(os.tmpdir(), 'talos-access-'));
  const browser = await require(path.resolve(process.env.PUPPETEER)).launch({ executablePath: process.env.CHROME, headless: true, userDataDir: profile,
    args: ['--no-first-run', '--no-default-browser-check', '--disable-background-networking', '--disable-component-update', '--disable-sync', '--disable-extensions',
      '--no-proxy-server', '--host-resolver-rules=MAP talos.localhost 127.0.0.1 , MAP * ~NOTFOUND , EXCLUDE 127.0.0.1'] });
  let out;
  const strays = new Set();
  try {
    const prepare = async (page) => {
      await page.setRequestInterception(true);
      page.on('request', (request) => {
        const to = new URL(request.url());
        if (allowed.includes(to.origin) || ['data:', 'about:', 'blob:'].includes(to.protocol)) return request.continue();
        strays.add(to.protocol + '//' + to.host);
        return request.abort();
      });
    };
    out = await check({ page: await browser.newPage(), prepare }, options);
  } finally {
    await browser.close().catch(() => {});
    fs.rmSync(profile, { recursive: true, force: true });
  }
  if (strays.size) { out.ok = false; out.failed.push('a page asked for another address: ' + [...strays].join(', ')); }
  const text = JSON.stringify(out);
  if (text.includes(options.password) || /[?&]t=|code=[A-Z2-9]{5}-/.test(text)) throw new Error('the answer held a secret and is withheld');
  console.log(text);
  process.exitCode = out.ok ? 0 : 1;
}
main().catch((error) => { console.error('STOP: ' + String(error && error.message || error).replace(/[0-9a-f]{16,}/g, '[hidden]')); process.exitCode = 2; });

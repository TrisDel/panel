/* The site's screenshots (1.199.1): the real shell and module pages in
 * Chromium, with the API answered from data.cjs -- a house with a router, a
 * NAS and apps on one box, on a Saturday afternoon. Needs Playwright with
 * its Chromium (npm install -g playwright; npx playwright install chromium).
 *
 *   node scripts/site-shots/shots.cjs <out dir> <page> <light|dark> <wide|mid|phone>
 *   sh scripts/site-shots/all.sh      every picture on the site, into site/img
 *
 * page: home, network, devices, sort (the new devices block alone),
 * household, nas, apps. */
const { chromium } = (() => {
  try { return require('playwright'); } catch { return require('/usr/local/lib/node_modules_global/playwright'); }
})();
const fs = require('fs');
const path = require('path');
const ROOT = path.resolve(__dirname, '../..');
const data = require('./data.cjs');

(async () => {
  const [,, out, which, scheme, form] = process.argv;
  const browser = await chromium.launch();
  const vp = form === 'phone' ? { width: 390, height: 844 } : form === 'mid' ? { width: 700, height: 900 } : { width: 1280, height: 840 };
  const ctx = await browser.newContext({ viewport: vp, colorScheme: scheme, deviceScaleFactor: 2,
    timezoneId: 'Europe/Amsterdam', locale: 'en-GB' });
  await ctx.addInitScript({ content: 'Date.now = ((n) => () => n + (performance.now()))(' + data.NOW + '); ' +
    'const _D = Date; Date = class extends _D { constructor(...a) { if (!a.length) super(_D.now()); else super(...a); } static now() { return _D.now(); } };' });
  const page = await ctx.newPage();
  const unknown = new Set();
  const errors = [];
  page.on('pageerror', (e) => errors.push(String(e)));
  page.on('console', (m) => { if (m.type() === 'error') errors.push(m.text()); });
  await page.route('http://panel.test/**', async (route) => {
    const url = new URL(route.request().url());
    const p = url.pathname;
    const method = route.request().method();
    const json = (b) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(b) });
    if (p === '/' || p === '/index.html') return route.fulfill({ path: path.join(ROOT, 'web/index.html') });
    if (p.startsWith('/api/') && p !== '/api/events') {
      const got = data.api(p, url, method, which);
      if (got === undefined) { unknown.add(method + ' ' + p); return json({}); }
      if (got && got.__status) return route.fulfill({ status: got.__status, body: '' });
      return json(got);
    }
    if (p === '/api/events') return route.fulfill({ status: 200, contentType: 'text/event-stream', body: data.events(url) });
    const m = p.match(/^\/modules\/([a-z]+)\/(.*)$/);
    if (m) {
      const f = path.join(ROOT, 'modules', m[1] + '-linux', 'ui', m[2]);
      if (fs.existsSync(f)) return route.fulfill({ path: f, contentType: 'text/javascript' });
    }
    const f = path.join(ROOT, 'web', p);
    if (fs.existsSync(f) && fs.statSync(f).isFile()) {
      const type = p.endsWith('.js') || p.endsWith('.mjs') ? 'text/javascript' : p.endsWith('.css') ? 'text/css'
        : p.endsWith('.svg') ? 'image/svg+xml' : p.endsWith('.woff2') ? 'font/woff2' : undefined;
      return route.fulfill({ path: f, contentType: type });
    }
    unknown.add('FILE ' + p);
    return route.fulfill({ status: 404, body: '' });
  });
  await page.goto('http://panel.test/#' + data.hash(which));
  await page.waitForTimeout(2500);
  if (data.after) await data.after(page, which, form);
  await page.waitForTimeout(800);
  const file = path.join(out, which + '-' + form + '-' + scheme + '.png');
  if (which === 'sort') await page.locator('.devsort').screenshot({ path: file });
  else await page.screenshot({ path: file, fullPage: false });
  console.log(file);
  if (unknown.size) console.log('unknown:', [...unknown].join(', '));
  if (errors.length) console.log('errors:', errors.join(' | '));
  await browser.close();
})();

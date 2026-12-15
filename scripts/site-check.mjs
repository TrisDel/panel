#!/usr/bin/env node
/* The manual and the website (1.171.0; decisions 299-302): that they are made
 * from their sources without a fault, and that the panel serves the manual of
 * its own version.
 *
 * - Every page of docs/ and man/ is made, every link between them goes to a
 *   page, and every #anchor to a heading on it.
 * - web/docs is exactly what scripts/site.mjs makes now: a docs/ or man/
 *   change without `node scripts/site.mjs panel` fails here.
 * - Every ? on a page names a topic the manual has, and every topic has a ?.
 * - The site's home page links only to pages and pictures that are there.
 * - Nothing in the manual would be refused by the panel's CSP: no script, no
 *   style attribute, nothing from another host.
 */
import fs from 'node:fs';
import { spawnSync } from 'node:child_process';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { build, manualFiles, version, markdown, mdoc, downloads, downloadPage, downloadManifest, publishedDownloads, changelogEntries, carryForward, legalPage, buildPins, homePage, changelogPage, latestIndex, signIndex } from './site.mjs';
import { make as makeKey, check as checkKey, restore as restoreKey, sync as syncKey, rawPublic, PUB } from './release-key.mjs';
import crypto from 'node:crypto';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const rel = (...p) => path.join(ROOT, ...p);
const problems = [];

// 1. Both builds, without a fault.
for (const mode of ['panel', 'site']) {
  const b = build(mode);
  for (const p of b.problems) problems.push(mode + ': ' + p);
}

// 2. web/docs is what the sources make.
const { files } = manualFiles('panel');
const walk = (d, pre = '') => fs.readdirSync(d, { withFileTypes: true }).flatMap((e) => (e.isDirectory() ? walk(path.join(d, e.name), pre + e.name + '/') : [pre + e.name]));
const shipped = fs.existsSync(rel('web/docs')) ? walk(rel('web/docs')) : [];
/* What is shipped against what is made: missing, different, or made by
 * nothing. help.json carries the version, so a manual of another version
 * is "different" too. */
const stepProblems = (made, have, read) => [
  ...Object.keys(made).filter((f) => !have.includes(f)).map((f) => 'web/docs/' + f + ' is missing: run node scripts/site.mjs panel'),
  ...Object.keys(made).filter((f) => have.includes(f) && read(f) !== made[f]).map((f) => 'web/docs/' + f + ' is not what docs/ and man/ make now: run node scripts/site.mjs panel'),
  ...have.filter((f) => !(f in made)).map((f) => 'web/docs/' + f + ' is made by nothing')];
problems.push(...stepProblems(files, shipped, (f) => fs.readFileSync(rel('web/docs', f), 'utf8')));
{
  const got = stepProblems({ a: '1', b: '2', c: '3' }, ['a', 'b', 'd'], (f) => ({ a: '1', b: 'x' })[f]).join('|');
  if (got !== 'web/docs/c is missing: run node scripts/site.mjs panel|web/docs/b is not what docs/ and man/ make now: run node scripts/site.mjs panel|web/docs/d is made by nothing') {
    problems.push('the in-step rule does not find what is wrong: ' + got);
  }
}
const help = JSON.parse(files['help.json']);

// 3. Every ? names a topic, and every topic has its ?.
const used = new Set();
for (const f of ['web/app.js', 'web/maint.js', 'web/status.js', 'web/speed.js']) {
  const src = fs.readFileSync(rel(f), 'utf8');
  for (const m of src.matchAll(/(?:helpButton|deps\.help)\('([a-z]+)'\)/g)) used.add(m[1]);
}
for (const dir of fs.readdirSync(rel('modules'))) {
  const ui = rel('modules', dir, 'ui');
  if (!fs.existsSync(ui)) continue;
  const id = dir.replace(/-linux$/, ''); // modules/<id>-linux, its manifest etc/module-<id>.json
  if (!fs.existsSync(rel('etc', 'module-' + id + '.json'))) problems.push('modules/' + dir + ': no etc/module-' + id + '.json');
  for (const f of fs.readdirSync(ui)) {
    if (/ctx\.help\(\)/.test(fs.readFileSync(path.join(ui, f), 'utf8'))) used.add(id);
  }
}
const topicProblems = (usedSet, topics) => [
  ...[...usedSet].filter((t) => !topics[t]).map((t) => 'a ? for "' + t + '", which the manual has no page for (help: in a docs/ page\u2019s front matter)'),
  ...Object.keys(topics).filter((t) => !usedSet.has(t)).map((t) => 'the manual\u2019s topic "' + t + '" has no ? on any page')];
problems.push(...topicProblems(used, help.topics));
// And the rule itself, on a ? with no topic and a topic with no ?.
if (topicProblems(new Set(['a', 'b']), { b: {}, c: {} }).join('|') !== 'a ? for "a", which the manual has no page for (help: in a docs/ page\u2019s front matter)|the manual\u2019s topic "c" has no ? on any page') {
  problems.push('the topics\u2019 rule does not find what is wrong: ' + topicProblems(new Set(['a', 'b']), { b: {}, c: {} }).join('|'));
}

// 4. The home page's links and pictures.
const home = fs.readFileSync(rel('site/home.html'), 'utf8');
const pages = new Set(Object.keys(files).filter((f) => f.endsWith('.html')).map((f) => 'docs/' + f));
// The site's own pages the home page links to (1.199.1: Features).
pages.add('features/index.html');
const homeProblems = (html, pageSet, imgs) => [
  ...[...html.matchAll(/(?:href|src|srcset)="([^"#]+)(#[^"]*)?"/g)].map((m) => m[1])
    .filter((u) => !/^https?:/.test(u) && u !== 'download/index.html')
    .flatMap((u) => (u.startsWith('img/')
      ? (imgs.includes(u.slice(4)) ? [] : ['site/home.html: ' + u + ' is not in site/img'])
      : (pageSet.has(u) ? [] : ['site/home.html: a link to ' + u + ', which is no page']))),
  ...imgs.filter((f) => !html.includes('img/' + f)).map((f) => 'site/img/' + f + ' is on no page')];
problems.push(...homeProblems(home, pages, fs.readdirSync(rel('site/img'))));
{
  const got = homeProblems('<a href="docs/a.html#x"></a><a href="docs/z.html"></a><img src="img/p.webp"><img src="img/q.webp"><a href="https://x.example/">',
    new Set(['docs/a.html']), ['p.webp', 'r.webp']).join('|');
  if (got !== 'site/home.html: a link to docs/z.html, which is no page|site/home.html: img/q.webp is not in site/img|site/img/r.webp is on no page') {
    problems.push('the home page\u2019s rule does not find what is wrong: ' + got);
  }
}

// 5. What the panel's CSP refuses.
const cspProblems = (fs_) => Object.entries(fs_).filter(([f]) => f.endsWith('.html')).flatMap(([f, text]) => [
  ...(/<script\b/i.test(text) ? ['web/docs/' + f + ': a script'] : []),
  ...(/\sstyle="/i.test(text) ? ['web/docs/' + f + ': a style attribute'] : []),
  ...[...text.matchAll(/<(?:link|img|script)[^>]+(?:href|src)="(https?:[^"]+)"/g)].map((m) => 'web/docs/' + f + ': loads ' + m[1])]);
problems.push(...cspProblems(files));
// And the rule itself, on a page with each.
const cspWant = 'web/docs/x.html: a script|web/docs/x.html: a style attribute|web/docs/x.html: loads https://cdn.example/f.css';
const cspGot = cspProblems({ 'x.html': '<p style="a"></p><script></script><link rel="stylesheet" href="https://cdn.example/f.css">', 'y.css': '<script>' }).join('|');
if (cspGot !== cspWant) problems.push('the CSP\u2019s rule does not find what is wrong: ' + cspGot);

// 6. The generators refuse what they do not do, rather than guessing.
const refused = (fn) => { try { fn(); return false; } catch { return true; } };
if (refused(() => markdown('---\ntitle: x\n---\nWords.\n', 't', (h) => h)) || !refused(() => { throw new Error('x'); })) problems.push('refused() does not tell a refusal from an answer');
const acceptedOf = (cases) => cases.filter(([fn]) => !refused(fn)).map(([, what]) => 'accepted ' + what);
problems.push(...acceptedOf([
  [() => markdown('---\ntitle: x\n---\n> a quote\n', 't', (h) => h), 'a block quote'],
  [() => markdown('no front matter', 't', (h) => h), 'a page without front matter'],
  [() => mdoc('.Dt X 1\n.Sh NAME\n.Zz what\n', 't', new Set()), 'an unknown mdoc macro'],
  [() => mdoc('.Dt X 1\n.Bl -tag\n.It a\n', 't', new Set()), 'an unclosed list'],
  [() => markdown('---\ntitle: x\n---\n## A\n\n## A\n', 't', (h) => h), 'two headings with one anchor'],
  [() => markdown('---\ntitle: x\n---\n# A\n', 't', (h) => h), 'a # title in the page'],
  [() => markdown('---\ntitle: x\n---\n```\ncode\n', 't', (h) => h), 'a code block not closed'],
  [() => markdown('---\ntitle: x\n---\n| a |\n| b |\n', 't', (h) => h), 'a table without its |---| line'],
  [() => mdoc('.Dt X 1\n.Sh NAME\nwhat \\(zz\n', 't', new Set()), 'an escape it does not know'],
  [() => markdown('---\ntitle: x\n---\n```diagram\ncaption: c\ngrid:\n  a b\na: A\n```\n', 't', (h) => h), 'a diagram with a box on the grid not described'],
  [() => markdown('---\ntitle: x\n---\n```diagram\ncaption: c\ngrid:\n  a\na: A\nb: B\n```\n', 't', (h) => h), 'a diagram with a box described and not on the grid'],
  [() => markdown('---\ntitle: x\n---\n```diagram\ncaption: c\ngrid:\n  a . c\na: A\nc: C\na -> d\n```\n', 't', (h) => h), 'a diagram with a line to no box'],
  [() => markdown('---\ntitle: x\n---\n```diagram\ncaption: c\ngrid:\n  a b c\na: A\nb: B\nc: C\na -> c\n```\n', 't', (h) => h), 'a diagram with a line through a box'],
  [() => markdown('---\ntitle: x\n---\n```diagram\ncaption: c\ngrid:\n  a b\n  c d\na: A\nb: B\nc: C\nd: D\na -> d\n```\n', 't', (h) => h), 'a diagram with a line that cannot bend without running through a box'],
  [() => markdown('---\ntitle: x\n---\n```diagram\ncaption: c\ngrid:\n  a b c\na: A\nb: B\nc: C\ngroup G: a c\n```\n', 't', (h) => h), 'a diagram whose group frames a box not in it'],
  [() => markdown('---\ntitle: x\n---\n```diagram\ncaption: c\ngrid:\n  a\na [big]: A\n```\n', 't', (h) => h), 'a diagram with a kind of box it does not know'],
  [() => markdown('---\ntitle: x\n---\n```diagram\ncaption: c\ngrid:\n  a\na: A\nwhatever this is\n```\n', 't', (h) => h), 'a diagram with a line it does not read'],
  [() => markdown('---\ntitle: x\n---\n```diagram\ngrid:\n  a\na: A\n```\n', 't', (h) => h), 'a diagram without a caption'],
  [() => markdown('---\ntitle: x\n---\n```mermaid\ngraph\n```\n', 't', (h) => h), 'a block of a kind it does not draw'],
]));
// A diagram it takes: an SVG with its words for a screen reader, a line bent once, a group, no style attribute.
{
  const page = markdown('---\ntitle: x\n---\n```diagram\ncaption: Two and a third\ngrid:\n  a   b\n  .   c\na [outside]: The internet\nb [panel]: Router | `nft`\nc: Home\na -> b: in\na --> c\ngroup Here: b c\n```\n', 't', (h) => h).html;
  const want = ['<figure class="diagram">', '<title id="dg1t">Two and a third</title>', '<desc id="dg1d">The internet to Router: in. The internet to Home.</desc>',
    'class="dgbox dgoutside"', 'class="dgbox dgpanel"', 'class="dgsub dgmono"', 'class="dgline dgdash"', 'class="dggroup"', 'Q', '<figcaption>Two and a third</figcaption>'];
  const missing = want.filter((w) => !page.includes(w));
  if (missing.length || / style="/.test(page)) problems.push('a diagram is not drawn as it should be: ' + (missing.join(', ') || 'a style attribute'));
}
// And the rule itself, on one that answers.
if (acceptedOf([[() => 1, 'a sum']]).join() !== 'accepted a sum') problems.push('acceptedOf() does not say what was accepted');

// 6b. A broken manual is refused: a link to no page, an #anchor to no
// heading, a topic on two pages, a section the contents do not have.
{
  const tmpd = fs.mkdtempSync('/tmp/panel-site-docs-');
  const tmpm = fs.mkdtempSync('/tmp/panel-site-man-');
  try {
    const page = (title, extra, body) => '---\ntitle: ' + title + '\nsection: Start\norder: 1\n' + extra + '---\n\n' + body + '\n';
    fs.writeFileSync(path.join(tmpd, 'a.md'), page('A', 'help: x\n', 'See [b](b.md#nowhere), [c](c.md), [b](b.md#there) and [r](reference/m.1.md).\n\n## Here\n\n[back](#here) [up](#gone)'));
    fs.writeFileSync(path.join(tmpd, 'b.md'), page('B', 'help: x\n', '## There\n\nText.'));
    fs.writeFileSync(path.join(tmpd, 'd.md'), page('D', '', 'A [file](notes.txt).').replace('section: Start', 'section: Elsewhere'));
    fs.writeFileSync(path.join(tmpm, 'm.1'), '.Dt M 1\n.Sh NAME\n.Nm m\n.Nd a page\n');
    const b = build('site', { docsDir: tmpd, manDir: tmpm });
    const want = ['a.html: a link to b.html#nowhere, which is no heading there', 'a.html: a link to c.html, which is no page',
      'a.html: a link to a.html#gone, which is no heading there', 'b.html: help "x" is a.html\u2019s already',
      'docs/d.md: no section "Elsewhere"', 'd.html: a link to notes.txt is not to a page of the manual'];
    const got = [...b.problems].sort().join('\n');
    if (got !== [...want].sort().join('\n')) problems.push('a broken manual: wanted\n' + [...want].sort().join('\n') + '\ngot\n' + got);
  } finally {
    fs.rmSync(tmpd, { recursive: true, force: true });
    fs.rmSync(tmpm, { recursive: true, force: true });
  }
}

// 7. Downloads: only this version's files, each with its checksum.
const tmp = fs.mkdtempSync('/tmp/panel-site-check-');
try {
  const v = version();
  fs.writeFileSync(path.join(tmp, 'panel-' + v + '-rpi4-trixie.img.xz'), 'abc');
  fs.writeFileSync(path.join(tmp, 'panel-0.0.1-rpi4-trixie.img.xz'), 'old');
  fs.writeFileSync(path.join(tmp, 'panel-relay-' + v + '.tar.gz'), 'relay');
  fs.writeFileSync(path.join(tmp, 'panel-relay-' + v + '.tar.gz.sha256'), 'f'.repeat(64) + '  panel-relay-' + v + '.tar.gz\n');
  const dl = downloads(tmp, v);
  const names = dl.found.map((d) => d.file).join(',');
  if (names !== 'panel-' + v + '-rpi4-trixie.img.xz,panel-relay-' + v + '.tar.gz') problems.push('downloads found ' + names);
  if (dl.found[0] && dl.found[0].sum !== 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad') problems.push('a checksum made wrong: ' + dl.found[0].sum);
  if (dl.found[1] && dl.found[1].sum !== 'f'.repeat(64)) problems.push('a .sha256 beside the file not used');
  if (dl.missing.length !== 4) problems.push('missing named: ' + dl.missing.join(', '));
  // Linked where they are: next to the page, or at the downloads' own address (an R2 bucket, decision 311).
  const b0 = { ver: v };
  const here = downloadPage(b0, dl);
  const there = downloadPage(b0, dl, 'https://dl.example/panel/');
  if (!here.includes('href="panel-' + v + '-rpi4-trixie.img.xz"') || !here.includes('href="panel-' + v + '-rpi4-trixie.img.xz.sha256"')) problems.push('the files not linked next to the page');
  if (!there.includes('href="https://dl.example/panel/panel-' + v + '-rpi4-trixie.img.xz"') || !there.includes('href="https://dl.example/panel/panel-relay-' + v + '.tar.gz.sha256"')) problems.push('the files not linked at their own address');
  /* The pages alone (PAGES_ONLY, 1.205.4): what is published read back --
   * from files.json, and from a download page of a site from before it --
   * makes the same download page; the changelog stops at that version. */
  const fromList = publishedDownloads(downloadManifest(dl, v, 'https://dl.example/panel/'), true);
  const fromPage = publishedDownloads(there, false);
  for (const [how, got] of [['files.json', fromList], ['the download page', fromPage]]) {
    if (got.ver !== v || got.where !== 'https://dl.example/panel/') problems.push('published, from ' + how + ': ' + got.ver + ' at ' + got.where);
    else if (downloadPage(b0, got.dl, got.where) !== there) problems.push('published, from ' + how + ', makes another download page');
  }
  /* A release without images (1.207.1): the images and relay published
   * before are carried, said as of their own version; the releases never. */
  {
    const old = publishedDownloads(JSON.stringify({ version: '0.9.0', where: 'https://dl.example/panel/', files: [
      { file: 'panel-0.9.0-rpi4-trixie.img.xz', size: 5e8, sum: 'a'.repeat(64) },
      { file: 'panel-0.9.0-linux-amd64.tar.gz', size: 5e7, sum: 'b'.repeat(64) },
      { file: 'panel-relay-0.9.0.tar.gz', size: 9e6, sum: 'c'.repeat(64) }] }), true);
    // This version built the amd64 release only.
    const amd = { what: 'Update, amd64', how: 'The release.', file: 'panel-' + v + '-linux-amd64.tar.gz', size: 5e7, sum: 'd'.repeat(64), ver: v };
    const onlyReleases = { found: [amd], missing: ['Raspberry Pi 4', 'NanoPi R5S', 'Generic x86 PC', 'Update, arm64', 'panel-relay'] };
    const got = carryForward(onlyReleases, old, v);
    const names = got.found.map((d) => d.file).join(',');
    if (!names.includes('panel-0.9.0-rpi4-trixie.img.xz') || !names.includes('panel-relay-0.9.0.tar.gz') || names.includes('panel-0.9.0-linux-amd64')
      || !names.includes('panel-' + v + '-linux-amd64.tar.gz') || !got.missing.includes('NanoPi R5S') || !got.missing.includes('Update, arm64')) problems.push('carried: ' + names + ' missing ' + got.missing);
    const page = downloadPage(b0, got, 'https://dl.example/panel/');
    if (!page.includes('Built as panel 0.9.0; once it runs, it updates itself to ' + v + '.') || page.indexOf('Raspberry Pi 4') > page.indexOf('Update, amd64'))
      problems.push('the carried image on the page: ' + (page.match(/Built as[^<]*/) || ['none'])[0] + ' ' + page.indexOf('Raspberry Pi 4') + '/' + page.indexOf('Update, amd64'));
    const back = publishedDownloads(downloadManifest(got, v, 'https://dl.example/panel/'), true);
    if (back.dl.found.find((d) => d.what === 'Raspberry Pi 4').ver !== '0.9.0') problems.push('carried, read back');
  }
  const log = '# Changelog\n\n## 1.10.0 \u2014 2 December 2026\n\n### Added\n- A thing that is new,\n  over two lines.\n\n### Fixed\n- A `fix`.\n\n## 1.2.1\n\n### Changed\n- c\n\n## 1.2.0\n\n### Removed\n- b\n\n## Earlier versions\n\nIn the archives.\n';
  const all = changelogEntries('', log);
  if (changelogEntries('1.2.1', log).map((e) => e.v).join() !== '1.2.1,1.2.0' || all.length !== 3) problems.push('the changelog not stopped at the version published');
  if (all[0].date !== '2 December 2026' || all[0].sections.map((x) => x.title).join() !== 'Added,Fixed' || all[0].sections[0].items[0] !== 'A thing that is new, over two lines.'
    || all[1].date !== '' || all[2].sections[0].items.join() !== 'b') problems.push('the release notes read: ' + JSON.stringify(all));
} finally {
  fs.rmSync(tmp, { recursive: true, force: true });
}

// 8. The Legal page (1.173.1): what the downloads are built from, read out
// of the scripts that build them; and a way to it from every page of the site.
{
  const v = { ver: version() };
  let legal = '';
  try { legal = legalPage(v); } catch (e) { problems.push('the Legal page is not made: ' + e.message); }
  const pins = buildPins();
  for (const [k, val] of Object.entries(pins)) if (!legal.includes(val)) problems.push('the Legal page does not name ' + k + ' (' + val + ')');
  if (/\{\{/.test(legal)) problems.push('the Legal page has a {{ left in it');
  if (!refused(() => legalPage(v, '<p>{{nope}}</p>', pins))) problems.push('the Legal page takes a {{name}} it does not know');
  const scripts = { 'scripts/r5s-uboot.sh': 'UBOOT_TAG=v1\nTFA_TAG=t\nTFA_COMMIT=c\nRKBIN_COMMIT=r\nDDR_BLOB=b\n', 'scripts/pi-image.sh': 'SUITE=${SUITE:-trixie}\n' };
  if (!refused(() => buildPins((f) => scripts[f]))) problems.push('the pins are read without U-Boot\u2019s commit');
  const got = buildPins((f) => (f === 'scripts/r5s-uboot.sh' ? scripts[f] + 'UBOOT_COMMIT=u\n' : scripts[f]));
  if (JSON.stringify(got) !== JSON.stringify({ debian: '13 (trixie)', uboot_tag: 'v1', uboot_commit: 'u', tfa_tag: 't', tfa_commit: 'c', rkbin_commit: 'r', ddr_blob: 'b' })) {
    problems.push('the pins read wrong: ' + JSON.stringify(got));
  }
  if (!refused(() => buildPins((f) => (f === 'scripts/pi-image.sh' ? 'SUITE=${SUITE:-sid}\n' : scripts[f] + 'UBOOT_COMMIT=u\n')))) problems.push('a Debian with no number is taken');
  // The footer's link, from each kind of page, goes to the page; the
  // panel's own manual has none.
  const site = manualFiles('site').files;
  const legalHref = (html) => (/<footer[^]*?href="([^"]*legal\/index\.html)"/.exec(html) || [])[1];
  for (const [where, html, want] of [['the home page', homePage(v), 'legal/index.html'], ['the changelog', changelogPage(v), '../legal/index.html'],
    ['the download page', downloadPage(v, { found: [], missing: [] }), '../legal/index.html'], ['the Legal page', legal, '../legal/index.html'],
    ['a page of the manual', site['index.html'], '../legal/index.html'], ['a man page', site['reference/panelctl.1.html'], '../../legal/index.html']]) {
    if (legalHref(html) !== want) problems.push(where + ' links Legal as ' + legalHref(html) + ', not ' + want);
  }
  if (Object.values(files).some((t) => /legal\/index\.html/.test(t))) problems.push('the panel\u2019s own manual links a Legal page it does not have');
}

// 9. The site as made: every link between its pages and files goes to one --
// with a contact form (a Turnstile site key, 1.181.0) and without.
for (const key of ['', '0x4AAAAAAA-test"<key>']) {
  const out = fs.mkdtempSync('/tmp/panel-site-made-');
  const none = fs.mkdtempSync('/tmp/panel-site-dist-');
  try {
    const r = spawnSync(process.execPath, [rel('scripts/site.mjs'), 'site', out], { env: { ...process.env, SITE_DIST: none, DOWNLOAD_URL: '', TURNSTILE_SITE_KEY: key }, encoding: 'utf8' });
    if (r.status !== 0) problems.push('the site is not made: ' + r.stderr);
    const made = walk(out);
    const broken = [];
    for (const f of made.filter((x) => x.endsWith('.html'))) {
      const text = fs.readFileSync(path.join(out, f), 'utf8');
      for (const m of text.matchAll(/(?:href|src|srcset)="([^"#]+)(?:#[^"]*)?"/g)) {
        if (/^(https?:|mailto:)/.test(m[1])) continue;
        const to = path.normalize(path.join(path.dirname(f), m[1]));
        if (!made.includes(to) && !made.includes(path.join(to, 'index.html'))) broken.push(f + ' \u2192 ' + m[1]);
      }
    }
    if (!made.includes('legal/index.html')) problems.push('the site is made without its Legal page');
    if (broken.length) problems.push('links in the site to nothing: ' + [...new Set(broken)].slice(0, 8).join(', '));
    // The contact page and its link, only with a key; the key escaped into the page.
    const home = fs.readFileSync(path.join(out, 'index.html'), 'utf8');
    if (key) {
      const page = made.includes('contact/index.html') ? fs.readFileSync(path.join(out, 'contact/index.html'), 'utf8') : '';
      if (!page || !made.includes('contact/contact.js')) problems.push('with a site key, no contact page');
      else {
        if (!page.includes('data-sitekey="0x4AAAAAAA-test&quot;&lt;key&gt;"')) problems.push('the site key is not on the contact page, escaped');
        if (!/<form class="contact" id="form" method="post" action="\/api\/contact">/.test(page)) problems.push('the form does not post to /api/contact');
        if (!page.includes('src="https://challenges.cloudflare.com/turnstile/v0/api.js"')) problems.push('no Turnstile on the contact page');
        if (!/name="email"/.test(page) || /name="email"[^>]*required/.test(page)) problems.push('the email is not asked, or is required');
      }
      if (!/<footer[^]*href="contact\/index\.html">Contact<\/a>/.test(home)) problems.push('with a site key, the footer has no Contact');
    } else {
      if (made.some((f) => f.startsWith('contact/'))) problems.push('a contact page with no site key');
      if (/contact\/index\.html/.test(home)) problems.push('a Contact link with no page');
      if (!/no contact form: TURNSTILE_SITE_KEY is not set/.test(r.stdout)) problems.push('making the site without a key does not say so');
    }
  } finally {
    fs.rmSync(out, { recursive: true, force: true });
    fs.rmSync(none, { recursive: true, force: true });
  }
}

// 10. The list a panel reads each day (1.174.0, decisions 319-322): only
// this version's releases, signed by the key the tree trusts and no other.
{
  const tmpk = fs.mkdtempSync('/tmp/panel-site-key-');
  try {
    const dl = { found: [
      { file: 'panel-1.174.0-linux-amd64.tar.gz', size: 5, sum: 'a'.repeat(64) },
      { file: 'panel-1.174.0-linux-arm64.tar.gz', size: 6, sum: 'b'.repeat(64) },
      { file: 'panel-1.174.0-rpi4-trixie.img.xz', size: 9, sum: 'c'.repeat(64) },
      { file: 'panel-relay-1.174.0.tar.gz', size: 7, sum: 'd'.repeat(64) },
      { file: 'panel-1.173.0-linux-amd64.tar.gz', size: 8, sum: 'e'.repeat(64) }], missing: [] };
    const idx = latestIndex(dl, '1.174.0');
    const want = '{"version":"1.174.0","files":{"amd64":{"file":"panel-1.174.0-linux-amd64.tar.gz","size":5,"sha256":"' + 'a'.repeat(64)
      + '"},"arm64":{"file":"panel-1.174.0-linux-arm64.tar.gz","size":6,"sha256":"' + 'b'.repeat(64) + '"}}}\n';
    if (!idx || idx.toString() !== want) problems.push('latest.json is ' + (idx && idx.toString()));
    if (latestIndex({ found: [dl.found[2], dl.found[3]] }, '1.174.0') !== null) problems.push('a latest.json with no release in it');

    // The key: made once, kept private, its public half written; checked.
    const keyFile = path.join(tmpk, 'k', 'release.pem');
    const pub = path.join(tmpk, 'release.pub');
    fs.writeFileSync(pub, '\n');
    const made = makeKey(keyFile, pub);
    if (fs.readFileSync(pub, 'utf8') !== made + '\n' || (fs.statSync(keyFile).mode & 0o777) !== 0o600) problems.push('the key is not made as it should be');
    if (!refused(() => makeKey(path.join(tmpk, 'other.pem'), pub))) problems.push('a second key is made over the one the tree trusts');
    if (!refused(() => makeKey(keyFile, path.join(tmpk, 'fresh.pub')))) problems.push('a key file is written over');
    if (refused(() => checkKey(keyFile, pub))) problems.push('the key is not the one the tree trusts');
    const other = crypto.generateKeyPairSync('ed25519').privateKey.export({ type: 'pkcs8', format: 'pem' });
    fs.writeFileSync(path.join(tmpk, 'other.pem'), other);
    if (!refused(() => checkKey(path.join(tmpk, 'other.pem'), pub))) problems.push('another key passes as the tree\u2019s');

    // Signed by it, verified by its public half; another key, an empty tree, an RSA key refused.
    const pem = fs.readFileSync(keyFile, 'utf8');
    const sig = signIndex(idx, pem, made);
    const pubKey = crypto.createPublicKey({ key: Buffer.concat([Buffer.from('302a300506032b6570032100', 'hex'), Buffer.from(made, 'base64')]), format: 'der', type: 'spki' });
    if (!sig.endsWith('\n') || !crypto.verify(null, idx, pubKey, Buffer.from(sig.trim(), 'base64'))) problems.push('latest.json.sig does not verify');
    if (rawPublic(pem) !== made) problems.push('the public half is not the key\u2019s');
    const rsa = crypto.generateKeyPairSync('rsa', { modulusLength: 1024 }).privateKey.export({ type: 'pkcs8', format: 'pem' });
    const why = (fn) => { try { fn(); return ''; } catch (e) { return e.message; } };
    for (const [what, fn, says] of [['another key', () => signIndex(idx, other, made), /is not the key/], ['an empty release.pub', () => signIndex(idx, pem, '\n'), /release\.pub is not there/],
      ['an RSA key', () => signIndex(idx, rsa, made), /is not the key/]]) {
      if (!says.test(why(fn))) problems.push('latest.json is signed with ' + what + ': ' + why(fn));
    }
    fs.writeFileSync(path.join(tmpk, 'empty.pub'), '\n');
    if (!/is empty/.test(why(() => checkKey(keyFile, path.join(tmpk, 'empty.pub'))))) problems.push('a key checked against an empty release.pub');
    // Restored: the public half written again from the key, into a tree that lost it; not over another.
    const lost = path.join(tmpk, 'lost.pub');
    const text = (f) => (fs.existsSync(f) ? fs.readFileSync(f, 'utf8') : '');
    if (restoreKey(keyFile, lost) !== made || text(lost) !== made + '\n') problems.push('restore does not write the key\u2019s public half');
    fs.writeFileSync(lost, '');
    if (refused(() => restoreKey(keyFile, lost)) || text(lost) !== made + '\n') problems.push('restore into an empty release.pub refused');
    if (!/holds another key/.test(why(() => restoreKey(path.join(tmpk, 'other.pem'), lost)))) problems.push('restore wrote over another key');
    if (refused(() => restoreKey(keyFile, lost))) problems.push('restore of the same key refused');
    // Before a build (1.174.2): moved from 1.174.0's place; taken from the key when the tree has none.
    const sy = (...a) => { try { return syncKey(...a); } catch (e) { return 'threw: ' + e.message; } };
    const npub = path.join(tmpk, 'n.pub');
    const nold = path.join(tmpk, 'old.pub');
    fs.writeFileSync(nold, made + '\n');
    if (!/moved/.test(sy(path.join(tmpk, 'none.pem'), npub, nold)) || text(npub) !== made + '\n' || fs.existsSync(nold)) problems.push('the key in 1.174.0\u2019s place is not moved');
    fs.rmSync(npub, { force: true });
    fs.writeFileSync(nold, '');
    if (!/from /.test(sy(keyFile, npub, nold)) || text(npub) !== made + '\n' || fs.existsSync(nold)) problems.push('a tree with none does not get it from the key');
    if (sy(path.join(tmpk, 'other.pem'), npub, nold) !== '' || text(npub) !== made + '\n') problems.push('a tree with one is changed');
    fs.rmSync(npub, { force: true });
    if (sy(path.join(tmpk, 'none.pem'), npub, nold) !== '' || fs.existsSync(npub)) problems.push('a public half made from no key');
    if (!/node scripts\/release-key\.mjs sync /.test(fs.readFileSync(rel('scripts/release.sh'), 'utf8'))) problems.push('release.sh does not get the key\u2019s public half before building');
    // Where the tree keeps it: beside a README, in the directory built in.
    if (path.relative(ROOT, PUB) !== 'internal/relsign/keys/release.pub' || !fs.existsSync(rel('internal/relsign/keys/README.md'))) problems.push('release.pub is not in internal/relsign/keys');

    // Made with the downloads: signed, beside them; refused without a key to sign with.
    const dist = path.join(tmpk, 'dist');
    fs.mkdirSync(dist);
    const v = version();
    fs.writeFileSync(path.join(dist, 'panel-' + v + '-linux-amd64.tar.gz'), 'release');
    const out = path.join(tmpk, 'site');
    const run = (env) => spawnSync(process.execPath, [rel('scripts/site.mjs'), 'site', out],
      { env: { ...process.env, SITE_DIST: dist, DOWNLOAD_URL: 'https://dl.example/', RELEASE_PUB: pub, SIGNING_KEY: '', ...env }, encoding: 'utf8' });
    let r = run({});
    if (r.status === 0 || !/SIGNING_KEY is not set/.test(r.stderr)) problems.push('a release published with no key to sign its list: ' + r.status + ' ' + r.stderr.slice(0, 200));
    r = run({ SIGNING_KEY: path.join(tmpk, 'other.pem') });
    if (r.status === 0 || !/not the key/.test(r.stderr)) problems.push('a list signed with another key: ' + r.status);
    r = run({ SIGNING_KEY: keyFile });
    const up = out + '-uploads';
    const list = r.status === 0 && fs.existsSync(path.join(up, 'latest.json')) ? fs.readFileSync(path.join(up, 'latest.json')) : null;
    if (!list || !crypto.verify(null, list, pubKey, Buffer.from(fs.readFileSync(path.join(up, 'latest.json.sig'), 'utf8').trim(), 'base64'))
      || JSON.parse(list).version !== v) {
      problems.push('the site is not made with its list signed: ' + r.status + ' ' + r.stderr.slice(0, 200));
    }
  } finally {
    fs.rmSync(tmpk, { recursive: true, force: true });
  }
}

// 11. The upload: the remote set up or said how; the list after what it names.
{
  const tmpu = fs.mkdtempSync('/tmp/panel-site-upload-');
  try {
    const from = path.join(tmpu, 'up');
    fs.mkdirSync(from);
    for (const f of ['panel-1.174.0-linux-amd64.tar.gz', 'latest.json', 'latest.json.sig']) fs.writeFileSync(path.join(from, f), 'x');
    const bin = path.join(tmpu, 'bin');
    fs.mkdirSync(bin);
    const log = path.join(tmpu, 'log');
    fs.writeFileSync(path.join(bin, 'rclone'), '#!/bin/sh\nif [ "$1" = listremotes ]; then [ -n "$REMOTES" ] && printf "%s\\n" $REMOTES; exit 0; fi\necho "$*" >> ' + log + '\n', { mode: 0o755 });
    const up = (remotes) => spawnSync('sh', [rel('scripts/site-upload.sh')],
      { env: { ...process.env, PATH: bin + ':' + process.env.PATH, SITE_UPLOADS: from, R2_BUCKET: 'b', REMOTES: remotes }, encoding: 'utf8' });
    let r = up('');
    if (r.status === 0 || !/no remote called "r2"[^]*provider = Cloudflare/.test(r.stderr) || fs.existsSync(log)) problems.push('an upload with rclone not set up: ' + r.status + ' ' + r.stderr.slice(0, 120));
    r = up('other: r2:');
    const lines = fs.existsSync(log) ? fs.readFileSync(log, 'utf8').trim().split('\n') : [];
    if (r.status !== 0 || lines.length !== 2 || !/--exclude latest\.json\*/.test(lines[0]) || !/--include latest\.json\.sig --include latest\.json /.test(lines[1])
      || !/Cache-Control: no-cache/.test(lines[1]) || !lines.every((l) => / r2:b$/.test(l))) {
      problems.push('the upload, in order: ' + r.status + ' ' + JSON.stringify(lines) + ' ' + r.stderr.slice(0, 120));
    }
  } finally {
    fs.rmSync(tmpu, { recursive: true, force: true });
  }
}

// 12. make publish: what it needs said; the site, the downloads, then the Worker.
{
  const tmpp = fs.mkdtempSync('/tmp/panel-site-publish-');
  try {
    const bin = path.join(tmpp, 'bin');
    fs.mkdirSync(bin);
    const log = path.join(tmpp, 'log');
    // lsjson (1.209.2): the bucket's files, for what a release without images carries; empty here.
    fs.writeFileSync(path.join(bin, 'rclone'), '#!/bin/sh\n[ "$1" = listremotes ] && { echo r2:; exit 0; }\n[ "$1" = lsjson ] && { echo "[]"; exit 0; }\necho "rclone $1" >> ' + log + '\n', { mode: 0o755 });
    fs.writeFileSync(path.join(bin, 'wrangler'), '#!/bin/sh\necho "wrangler $*" >> ' + log + '\n', { mode: 0o755 });
    const keyFile = path.join(tmpp, 'k.pem');
    const pubFile = path.join(tmpp, 'release.pub');
    fs.writeFileSync(pubFile, '');
    makeKey(keyFile, pubFile);
    const dist = path.join(tmpp, 'dist');
    fs.mkdirSync(dist);
    const out = path.join(tmpp, 'site');
    const pub = (env) => spawnSync('sh', [rel('scripts/publish.sh')], { env: { ...process.env, PATH: bin + ':' + process.env.PATH,
      SITE_DIST: dist, SITE_OUT: out, RELEASE_PUB: pubFile, DOWNLOAD_URL: 'https://dl.example/', R2_BUCKET: 'b', SIGNING_KEY: keyFile, ...env }, encoding: 'utf8' });
    let r = pub({ R2_BUCKET: '', SIGNING_KEY: '' });
    if (r.status !== 2 || !/R2_BUCKET[^]*SIGNING_KEY/.test(r.stderr) || fs.existsSync(log)) problems.push('publish without what it needs: ' + r.status + ' ' + r.stderr);
    // The bucket is pruned last, after the deploy (1.198.2): its listing is the last call.
    const order = () => (fs.existsSync(log) ? fs.readFileSync(log, 'utf8').trim().split('\n') : []);
    r = pub({});
    if (r.status !== 0 || order().join('|') !== 'wrangler deploy --config site/wrangler.toml|rclone lsf' || !fs.existsSync(path.join(out, 'index.html'))) {
      problems.push('publish, the pages alone: ' + r.status + ' ' + order().join('|') + ' ' + r.stderr.slice(0, 200));
    }
    fs.rmSync(log, { force: true });
    fs.writeFileSync(path.join(dist, 'panel-' + version() + '-linux-amd64.tar.gz'), 'release');
    /* A release without images (1.209.2), from what the bucket holds: an
     * empty bucket is a first release -- published, pruned last; a bucket
     * with the images published before carries them on the page and in
     * the keep-list; a bucket that can't be listed, and no SITE_URL, is
     * not published at all -- "make updates" dropped the operator's images. */
    r = pub({});
    if (r.status !== 0 || order().join('|') !== 'rclone copy|rclone copy|wrangler deploy --config site/wrangler.toml|rclone lsf') {
      problems.push('publish without images, an empty bucket: ' + r.status + ' ' + order().join('|') + ' ' + r.stderr.slice(0, 200));
    }
    fs.rmSync(log, { force: true });
    const held = path.join(tmpp, 'held.json');
    fs.writeFileSync(held, JSON.stringify([{ Name: 'panel-0.9.0-rpi4-trixie.img.xz', Size: 5e8 }, { Name: 'panel-0.9.0-rpi4-trixie.img.xz.sha256', Size: 90 },
      { Name: 'panel-relay-0.9.0.tar.gz', Size: 9e6 }, { Name: 'panel-relay-0.9.0.tar.gz.sha256', Size: 90 },
      { Name: 'panel-0.9.0-linux-amd64.tar.gz', Size: 5e7 }, { Name: 'panel-0.9.0-linux-amd64.tar.gz.sha256', Size: 90 }]));
    fs.writeFileSync(path.join(bin, 'rclone'), '#!/bin/sh\n[ "$1" = listremotes ] && { echo r2:; exit 0; }\n'
      + '[ "$1" = lsjson ] && { cat ' + held + '; exit 0; }\n'
      + '[ "$1" = cat ] && { echo "' + 'e'.repeat(64) + '  x"; exit 0; }\n'
      + 'echo "rclone $1" >> ' + log + '\n', { mode: 0o755 });
    r = pub({});
    const offered = fs.existsSync(path.join(out, 'download', 'files.json')) ? fs.readFileSync(path.join(out, 'download', 'files.json'), 'utf8') : '';
    if (r.status !== 0 || !offered.includes('panel-0.9.0-rpi4-trixie.img.xz') || !offered.includes('panel-relay-0.9.0.tar.gz')
      || offered.includes('panel-0.9.0-linux-amd64') || order().pop() !== 'rclone lsf') {
      problems.push('publish without images, the bucket holding them: ' + r.status + ' ' + order().join('|') + ' ' + offered.slice(0, 300) + r.stderr.slice(0, 200));
    }
    fs.rmSync(log, { force: true });
    fs.writeFileSync(path.join(bin, 'rclone'), '#!/bin/sh\n[ "$1" = listremotes ] && { echo r2:; exit 0; }\n[ "$1" = lsjson ] && exit 1\necho "rclone $1" >> ' + log + '\n', { mode: 0o755 });
    r = pub({});
    if (r.status === 0 || order().length || !/not publishing, so nothing is dropped or pruned/.test(r.stderr + r.stdout)) {
      problems.push('publish without images, nothing readable: ' + r.status + ' ' + order().join('|') + ' ' + (r.stderr + r.stdout).slice(-300));
    }
    fs.rmSync(log, { force: true });
    // The site, when the bucket can't be listed (here one that doesn't answer): not published either.
    r = pub({ SITE_URL: 'http://127.0.0.1:9' });
    if (r.status === 0 || order().length) problems.push('publish without images, the site not answering: ' + r.status + ' ' + order().join('|'));
    fs.rmSync(log, { force: true });
    fs.writeFileSync(path.join(bin, 'rclone'), '#!/bin/sh\n[ "$1" = listremotes ] && { echo r2:; exit 0; }\n[ "$1" = lsjson ] && { echo "[]"; exit 0; }\necho "rclone $1" >> ' + log + '\n', { mode: 0o755 });
    // With an empty bucket again: pruned last.
    r = pub({ SITE_URL: 'http://127.0.0.1:9' });
    if (r.status !== 0 || order().join('|') !== 'rclone copy|rclone copy|wrangler deploy --config site/wrangler.toml|rclone lsf') {
      problems.push('publish, in order: ' + r.status + ' ' + order().join('|') + ' ' + r.stderr.slice(0, 200));
    }
    const toml = fs.readFileSync(rel('site/wrangler.toml'), 'utf8');
    if (!/^name = "panel-site"$/m.test(toml) || !/^directory = "\.\.\/dist\/site"$/m.test(toml)) problems.push('site/wrangler.toml does not deploy dist/site as panel-site');
  } finally {
    fs.rmSync(tmpp, { recursive: true, force: true });
  }
}

if (problems.length) {
  for (const p of problems) console.error('  FAIL ' + p);
  process.exit(1);
}
console.log('  ok   site: ' + pages.size + ' pages of the manual, made from docs/ and man/, as web/docs serves them; ' + used.size + ' pages with a ?, each with its topic');

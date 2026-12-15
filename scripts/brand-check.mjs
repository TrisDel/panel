/* The brand, as shipped, is the brand pack (1.105.0; design/brand/).
 *
 * - the logo drawn by web/brand.js is the one in the pack, cut for cut:
 *   copied numbers drift, and a logo slightly off is worse than none;
 * - every file index.html and app.css ask for is there, so a favicon or a
 *   font does not quietly 404 into the SPA's fallback page;
 * - the home-screen icon is the app's (1.135.1), and so are the pack's
 *   icons (1.137.1): its size, gradient, white pill and knob -- not the
 *   dark one they were;
 * - nothing asks for a weight the shipped fonts do not have: a browser
 *   fakes 700 from 600, smeared, without a word.
 */
import { readFileSync, existsSync } from 'node:fs';
import { inflateSync } from 'node:zlib';
import { LOGO } from '../web/brand.js';

const root = new URL('../', import.meta.url);
const read = (p) => readFileSync(new URL(p, root), 'utf8');
let failed = 0;
const check = (name, ok, hint) => {
  console.log((ok ? '  ok   ' : '  FAIL ') + name + (ok || !hint ? '' : `\n         ${hint}`));
  if (!ok) failed++;
};
const attrs = (s) => Object.fromEntries([...s.matchAll(/([\w-]+)="([^"]*)"/g)].map((m) => [m[1], m[2]]));

for (const [cut, file] of [['regular', 'panel-logo.svg'], ['small', 'panel-logo-small.svg']]) {
  const svg = read('design/brand/' + file);
  const want = {
    viewBox: attrs(svg.match(/<svg([^>]*)>/)[1]).viewBox,
    rect: attrs(svg.match(/<rect([^>]*)\/>/)[1]),
    knob: attrs(svg.match(/<circle([^>]*)\/>/)[1]),
    word: attrs(svg.match(/<path([^>]*)\/>/)[1]),
  };
  const got = LOGO[cut];
  const same = got && got.viewBox === want.viewBox
    && ['x', 'y', 'width', 'height', 'rx', 'stroke-width'].every((k) => got.rect[k] === want.rect[k])
    && ['cx', 'cy', 'r'].every((k) => got.knob[k] === want.knob[k])
    && got.word.d === want.word.d && got.word.transform === want.word.transform;
  check(`the ${cut} logo is design/brand/${file}`, same, 'regenerate web/brand.js from the pack');
}

/* A PNG's pixels: 8-bit RGB or RGBA, not interlaced -- what the icons are. */
function png(buf) {
  if (buf.readUInt32BE(12) !== 0x49484452) throw new Error('not a PNG');
  const w = buf.readUInt32BE(16), h = buf.readUInt32BE(20), depth = buf[24], type = buf[25], lace = buf[28];
  const bpp = { 2: 3, 6: 4 }[type];
  if (depth !== 8 || !bpp || lace) throw new Error(`a PNG this check does not read (depth ${depth}, type ${type}, interlace ${lace})`);
  const idat = [];
  for (let o = 8; o < buf.length;) {
    const len = buf.readUInt32BE(o), kind = buf.toString('latin1', o + 4, o + 8);
    if (kind === 'IDAT') idat.push(buf.subarray(o + 8, o + 8 + len));
    o += 12 + len;
  }
  const raw = inflateSync(Buffer.concat(idat)), stride = w * bpp, px = Buffer.alloc(h * stride);
  for (let y = 0; y < h; y++) {
    const f = raw[y * (stride + 1)], line = raw.subarray(y * (stride + 1) + 1, (y + 1) * (stride + 1));
    for (let x = 0; x < stride; x++) {
      const a = x >= bpp ? px[y * stride + x - bpp] : 0, b = y ? px[(y - 1) * stride + x] : 0;
      const c = x >= bpp && y ? px[(y - 1) * stride + x - bpp] : 0;
      const p = a + b - c, pa = Math.abs(p - a), pb = Math.abs(p - b), pc = Math.abs(p - c);
      const pred = [0, a, b, (a + b) >> 1, pa <= pb && pa <= pc ? a : pb <= pc ? b : c][f];
      px[y * stride + x] = (line[x] + pred) & 255;
    }
  }
  return { w, h, at: (x, y) => [...px.subarray(y * stride + x * bpp, y * stride + x * bpp + 3)] };
}
const near = (got, hex, by = 6) => [0, 2, 4].every((i, k) => Math.abs(got[k] - parseInt(hex.slice(i + 1, i + 3), 16)) <= by);
/* The app's icon, wherever it is a picture (1.135.1; the pack's copies
 * since 1.137.1): its size, its gradient top and bottom, white in the
 * middle, the knob, the white pill 70% wide and centred. A pack icon has
 * transparent corners; the middle column is clear of them. */
const looksLikeTheApp = (file, size) => {
  const icon = png(readFileSync(new URL(file, root)));
  check(`${file} is ${size} x ${size}`, icon.w === size && icon.h === size, `it is ${icon.w} x ${icon.h}`);
  const mid = icon.w >> 1;
  check(`${file} is the app's icon: #1E7FE8 at the top, #084FA8 at the bottom, white in the middle`,
    near(icon.at(mid, 1), '#1E7FE8') && near(icon.at(mid, icon.h - 2), '#084FA8') && near(icon.at(mid, icon.h >> 1), '#FFFFFF', 2),
    `top ${icon.at(mid, 1)}, bottom ${icon.at(mid, icon.h - 2)}, middle ${icon.at(mid, icon.h >> 1)}: scale the app's assets/images/icon.png down`);
  let knob = 0;
  const white = [];
  for (let y = 0; y < icon.h; y++) {
    for (let x = 0; x < icon.w; x++) {
      if (near(icon.at(x, y), '#0A5CBA', 3)) knob++;
    }
  }
  for (let x = 0; x < icon.w; x++) if (near(icon.at(x, icon.h >> 1), '#FFFFFF', 30)) white.push(x);
  const pill = white.length ? (white[white.length - 1] - white[0] + 1) / icon.w : 0;
  check(`${file} has its #0A5CBA knob, in a centred white pill 70% wide`, knob > icon.w / 4 && Math.abs(pill - 0.7) < 0.03 &&
    Math.abs(white[0] - (icon.w - 1 - white[white.length - 1])) <= 2, `knob pixels ${knob}, pill ${pill.toFixed(3)} of the width`);
};
looksLikeTheApp('web/brand/apple-touch-icon.png', 180);
looksLikeTheApp('design/brand/apple-touch-icon.png', 180);
looksLikeTheApp('design/brand/icon-192.png', 192);
looksLikeTheApp('design/brand/icon-512.png', 512);
/* Added to a phone's home screen (1.170.0): Android draws the icon from
 * the manifest, and without one made a letter "P" of the title. Its
 * icons are the pack's, any and maskable -- the pill sits inside the
 * maskable safe circle. */
for (const n of [192, 512]) {
  looksLikeTheApp('web/brand/icon-' + n + '.png', n);
  check(`the shipped icon-${n}.png is the pack's`, readFileSync(new URL('web/brand/icon-' + n + '.png', root))
    .equals(readFileSync(new URL('design/brand/icon-' + n + '.png', root))), 'copy design/brand/icon-' + n + '.png to web/brand/');
}
{
  const man = JSON.parse(read('web/manifest.json'));
  const icons = man.icons || [];
  const has = (size, purpose) => icons.some((i) => i.sizes === size + 'x' + size && i.purpose === purpose && i.src === '/brand/icon-' + size + '.png' && i.type === 'image/png');
  check('the manifest gives the app icon, 192 and 512, any and maskable', [192, 512].every((n) => has(n, 'any') && has(n, 'maskable')),
    JSON.stringify(icons));
  for (const i of icons) check(`the manifest's ${i.src} is shipped`, existsSync(new URL('web' + i.src, root)));
  check('the manifest opens the panel on its own, named panel', man.name === 'panel' && man.short_name === 'panel'
    && man.start_url === '/' && man.display === 'standalone', JSON.stringify(man));
  check('index.html names the manifest', /<link rel="manifest" href="\/manifest\.json">/.test(read('web/index.html')));
}
check('the shipped home-screen icon is the pack\'s', readFileSync(new URL('web/brand/apple-touch-icon.png', root))
  .equals(readFileSync(new URL('design/brand/apple-touch-icon.png', root))), 'copy design/brand/apple-touch-icon.png to web/brand/');
/* An iPhone added to its home screen still drew a "P" with the page's
 * link to /brand/apple-touch-icon.png (1.172.1, the operator, by the
 * panel's trusted name). So the icon is in the page itself, as data iOS
 * need not fetch, and at the root, where iOS also looks -- where until
 * then the app's own page answered, not a picture. */
{
  const pack = readFileSync(new URL('design/brand/apple-touch-icon.png', root));
  const m = /<link rel="apple-touch-icon" sizes="180x180" href="data:image\/png;base64,([A-Za-z0-9+/=]+)">/.exec(read('web/index.html'));
  check('index.html carries the home-screen icon itself, the pack\'s', Boolean(m) && Buffer.from(m[1], 'base64').equals(pack),
    'base64 of design/brand/apple-touch-icon.png in a sizes="180x180" link');
  for (const f of ['apple-touch-icon.png', 'apple-touch-icon-precomposed.png']) {
    check('/' + f + ' is the pack\'s icon', existsSync(new URL('web/' + f, root)) && readFileSync(new URL('web/' + f, root)).equals(pack),
      'copy design/brand/apple-touch-icon.png to web/' + f);
  }
}
{
  const svg = read('design/brand/panel-icon.svg');
  check('design/brand/panel-icon.svg is the app\'s icon', ['#1E7FE8', '#084FA8', '#0A5CBA'].every((c) => svg.includes(c)) &&
    !svg.includes('#141a1f'), 'its gradient #1E7FE8 to #084FA8, white pill, #0A5CBA knob');
}

const html = read('web/index.html');
for (const m of html.matchAll(/(?:href|src)="(\/[^"]+)"/g)) {
  check(`index.html's ${m[1]} is shipped`, existsSync(new URL('web' + m[1], root)));
}
const css = read('web/app.css');
const faces = [...css.matchAll(/@font-face\s*\{([^}]*)\}/g)].map((m) => m[1]);
const shipped = new Set();
for (const f of faces) {
  const url = f.match(/url\("(\/[^"]+)"\)/)[1];
  check(`app.css's ${url} is shipped`, existsSync(new URL('web' + url, root)));
  shipped.add(Number(f.match(/font-weight:\s*(\d+)/)[1]));
}
const asked = new Set([...css.matchAll(/font-weight:\s*(\d+)/g)].map((m) => Number(m[1])));
for (const w of asked) {
  check(`font-weight ${w} is a shipped weight`, shipped.has(w), `ship it, or use one of ${[...shipped].join(', ')}`);
}
check('the fonts\' licence is shipped beside them', existsSync(new URL('web/fonts/OFL-IBM-Plex.txt', root)));

if (failed) {
  console.error(`\n${failed} failure(s)`);
  process.exit(1);
}
console.log('\nbrand: the logo, icons and fonts are the pack\'s, and all there');

/* Rendering parts of the page in a real DOM.
 *
 * # WHAT THIS IS, AND WHAT IT IS NOT
 *
 * RECONSTRUCTED AT 1.91.0. The original render-check.mjs was written at
 * 1.86.1 and extended at 1.87.2, in a session whose source tree was never
 * packaged -- see "Done at 1.91.0" in HANDOVER.md. What survived of it,
 * verbatim, is the block below that checks the traffic chart's labels.
 *
 * What did NOT survive is its first job: mounting the dashboard against a
 * /clients response copied off a real appliance, waiting for the polls,
 * and failing if any poll threw -- the check that found `clientJoined`
 * referenced and never defined at 1.86.1, which had left the
 * busiest-devices table empty for three releases while the card looked
 * alive. That payload came off the operator's machine and is gone with
 * the session. Rebuilding it needs a fresh /clients response; until then
 * that fault class is unchecked, and the handover says so.
 *
 * Needs jsdom, which is a dev dependency and not shipped. `make test`
 * reports rather than fails when it is absent.
 */
import { JSDOM } from 'jsdom';

let failed = 0;

const dom = new JSDOM('<!doctype html><html><head></head><body><div id="root"></div><main id="main"></main></body></html>', {
  url: 'https://panel.test/#home', pretendToBeVisual: true,
});
const { window } = dom;
for (const k of ['window', 'document', 'navigator', 'location', 'history',
                 'HTMLElement', 'Node', 'Element', 'Event', 'CustomEvent',
                 'requestAnimationFrame', 'cancelAnimationFrame', 'getComputedStyle',
                 'MutationObserver', 'CSS']) {
  if (window[k] !== undefined && globalThis[k] === undefined) {
    try { globalThis[k] = window[k]; } catch { /* read-only in this node */ }
  }
}
globalThis.matchMedia = window.matchMedia
  || (() => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
/* Nothing here should reach a network. A poll that tries gets an answer
 * that says so, rather than hanging the check. */
globalThis.fetch = async () => ({ ok: false, status: 599, json: async () => ({}), text: async () => '' });
globalThis.EventSource = class { constructor() {} close() {} addEventListener() {} };

const app = await import('../web/app.js');

/* NO TEXT INSIDE A STRETCHED SVG.
 *
 * This replaces a check on the labels' font-family, which was the wrong
 * question for three releases. The font was correct throughout -- the
 * browser's own computed style said so -- and the labels still looked
 * monospace, because the plot is drawn with preserveAspectRatio="none"
 * and stretched to fill the card. On a wide screen that scaled every
 * glyph inside it about 3.3x horizontally and not at all vertically, and
 * a sans face pulled that wide reads as monospace. On a phone the stretch
 * was small and the same labels looked right, which was the clue.
 *
 * So the invariant is geometric, not typographic: text belongs outside
 * any SVG that is allowed to distort. The empty "filling..." state is
 * exempt because it switches the SVG to xMidYMid meet, which does not.
 */
{
  const now = Date.now() / 1000;
  const samples = [];
  for (let i = 120; i >= 0; i--) {
    samples.push({ at: now - i * 0.5, in: 60000, out: 30000 });
  }
  const plot = app.trafficArea(samples, { max: 1e6, windowSec: 60, now, expectedGap: 0.5 });
  const svgs = [...plot.querySelectorAll('svg')];
  const stretched = svgs.filter((svg) => svg.getAttribute('preserveAspectRatio') === 'none');
  /* Counted, and zero is a failure: a chart that stopped drawing an SVG
   * would otherwise pass this by having nothing to inspect. */
  if (!stretched.length) {
    console.error(`  FAIL the chart drew no stretched SVG (found ${svgs.length} svg), so nothing was checked`);
    failed++;
  }
  const inside = stretched.flatMap((svg) => [...svg.querySelectorAll('text')]);
  if (inside.length) {
    console.error(`  FAIL ${inside.length} label(s) are drawn inside a stretched SVG: `
      + inside.map((t) => JSON.stringify(t.textContent)).join(', '));
    failed++;
  } else {
    console.log('  ok   no text is drawn inside an SVG that stretches');
  }
  if (!plot.querySelector('.traffic-lbl')) {
    console.error('  FAIL the chart has no labels at all');
    failed++;
  } else {
    console.log('  ok   the chart labels are HTML over the plot');
  }
}

/* THE TRAFFIC CHART, AS REDESIGNED AT 1.91.13 -- UniFi-style, from the
 * operator's own reference: one plot, both directions stepped, one linear
 * scale, and no breaks in the line for a poll that answered late. */
{
  const now = Date.now() / 1000;
  const series = (spec) => {
    const out = [];
    for (let i = 120; i >= 0; i--) out.push({ at: now - i * 0.5, ...spec(i) });
    return out;
  };
  const lines = (plot) => [...plot.querySelectorAll('path.traffic-line')];
  const ceil = (plot) => (plot.querySelector('.traffic-lbl .ceil') || {}).textContent;
  const check = (ok, name, detail) => {
    if (ok) {
      console.log('  ok   ' + name);
    } else {
      console.error('  FAIL ' + name + (detail ? `\n         ${detail}` : ''));
      failed++;
    }
  };

  // The Pi's case: half-second samples with a few answered seconds late.
  const late = series(() => ({ in: 60000, out: 30000 }))
    .filter((sm, i) => ![30, 31, 32, 33, 34, 35, 70, 71, 72, 73, 74, 75, 76, 77].includes(i));
  let plot = app.trafficArea(late, { windowSec: 60, now, expectedGap: 0.5 });
  check(lines(plot).length === 2,
    'late polls do not break the line (one trace per direction)',
    `drew ${lines(plot).length} line paths`);

  // A real outage -- 40 seconds with nothing -- still shows as a gap.
  const outage = series(() => ({ in: 60000, out: 30000 })).filter((sm, i) => i < 20 || i > 100);
  plot = app.trafficArea(outage, { windowSec: 60, now, expectedGap: 0.5 });
  check(lines(plot).length === 4, 'a 40-second outage is still drawn as a gap',
    `drew ${lines(plot).length} line paths, want 4`);

  // Steps, not curves.
  plot = app.trafficArea(series((i) => ({ in: 1000 * (i % 7), out: 500 * (i % 5) })),
    { windowSec: 60, now, expectedGap: 0.5 });
  const d = lines(plot).map((p) => p.getAttribute('d')).join(' ');
  check(/ H/.test(d) && / V/.test(d) && !/C/.test(d), 'the traces are steps, not smoothed curves',
    d.slice(0, 80));
  check(plot.querySelectorAll('path.traffic-fill.down').length === 1
    && plot.querySelectorAll('path.traffic-fill.up').length === 1,
  'each direction has its own fill');

  // One scale for both: whichever direction is larger sets the ceiling.
  const a = ceil(app.trafficArea(series(() => ({ in: 600000, out: 60000 })), { windowSec: 60, now, expectedGap: 0.5 }));
  const b = ceil(app.trafficArea(series(() => ({ in: 60000, out: 600000 })), { windowSec: 60, now, expectedGap: 0.5 }));
  const c = ceil(app.trafficArea(series(() => ({ in: 60000, out: 60000 })), { windowSec: 60, now, expectedGap: 0.5 }));
  check(a && a === b && a !== c, 'download and upload share one scale, set by the larger',
    `ceilings ${a} / ${b} / ${c}`);
}

/* THE TIME AXIS LINES UP WITH THE PLOT (1.91.14).
 *
 * The operator's screenshots showed "now" four-fifths of the way along
 * while the trace ran to the right edge, and the plot starting left of
 * "60s ago". Two causes: a note sat in the same evenly-spread row as the
 * five marks, and the plot's element had no class, so the padding that
 * was meant to match the axis's never applied. */
{
  const check = (ok, name, detail) => {
    if (ok) {
      console.log('  ok   ' + name);
    } else {
      console.error('  FAIL ' + name + (detail ? `\n         ${detail}` : ''));
      failed++;
    }
  };
  const { axis, setAxis } = app.timeAxis();
  setAxis(['60s ago', '45s', '30s', '15s', 'now']);
  const row = axis.querySelector('.xax-marks');
  check(row && row.children.length === 5
    && [...row.children].every((c) => c.classList.contains('xax-mark')),
  'the axis row holds the five marks and nothing else',
  row ? `children: ${[...row.children].map((c) => c.className).join(', ')}` : 'no .xax-marks');

  const { readFileSync } = await import('node:fs');
  const css = readFileSync(new URL('../web/app.css', import.meta.url), 'utf8');
  // Every rule for the selector, joined: a selector can have several.
  const rule = (sel) => {
    const re = new RegExp(sel.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') + '\\s*\\{([^}]*)\\}', 'g');
    return [...css.matchAll(re)].map((m) => m[1]).join(';');
  };
  check(/left:\s*0/.test(rule('.xax-mark.m0')) && /right:\s*0/.test(rule('.xax-mark.m4'))
    && /left:\s*25%/.test(rule('.xax-mark.m1')) && /left:\s*50%/.test(rule('.xax-mark.m2'))
    && /left:\s*75%/.test(rule('.xax-mark.m3')),
  'the marks sit at 0, 25, 50, 75 and 100%');

  const js = readFileSync(new URL('../web/app.js', import.meta.url), 'utf8');
  const sidePad = (r) => {
    const m = r.match(/padding:\s*\S+\s+(\S+)\s+\S+\s+(\S+);/);
    return m ? m[1] + ' ' + m[2] : '';
  };
  const plotPad = sidePad(rule('.dash-chart .plotbody'));
  const axisPad = sidePad(rule('.dash-chart .xax'));
  check(/class: 'plotbody'/.test(js) && plotPad && plotPad === axisPad,
    'the plot and the axis have the same side padding, so they line up',
    `plot "${plotPad}", axis "${axisPad}"`);
}

/* THE DOTS ON HOME'S TRAFFIC (1.173.0, decision 313).
 *
 * Over the chart a dot on each line where it is at the sample under the
 * pointer, and beside them the time and both figures. Placed over the
 * drawing, which sits inset in the plot, so the browser's boxes are
 * given here: jsdom lays nothing out. */
{
  const check = (ok, name, detail) => {
    if (ok) {
      console.log('  ok   ' + name);
    } else {
      console.error('  FAIL ' + name + (detail ? `\n         ${detail}` : ''));
      failed++;
    }
  };
  const tick = (ms = 20) => new Promise((r) => setTimeout(r, ms));
  const last = Math.floor(Date.now() / 1000);
  const samples = [];
  for (let i = 60; i >= 0; i--) {
    samples.push({ at: last - i * 60, in: i === 45 ? 4e6 : 2e6, out: i === 45 ? 1e6 : 5e5 });
  }
  const saved = globalThis.fetch;
  globalThis.fetch = async (path) => {
    if (!/net-history/.test(String(path))) return saved(path);
    const body = { samples, recent: [] };
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => JSON.stringify(body) };
  };
  try {
    // Still filling, one reading: nothing to put a dot on.
    const filling = app.dashboardChart({});
    document.body.append(filling.node);
    filling.push({ default: 'eth0', choices: ['eth0'], values: { eth0: [5, 5] }, at: last - 1 });
    const fb = filling.node.querySelector('.plotbody');
    fb.getBoundingClientRect = () => ({ left: 0, top: 0, width: 600, height: 88 });
    fb.querySelector('svg').getBoundingClientRect = fb.getBoundingClientRect;
    const thrown = [];
    const onError = (e) => { thrown.push(e.message); e.preventDefault(); };
    window.addEventListener('error', onError);
    const ev = new window.MouseEvent('pointermove', { clientX: 599, clientY: 10 });
    fb.dispatchEvent(ev);
    window.removeEventListener('error', onError);
    check(Boolean(filling.node.querySelector('.tdot')) && filling.node.querySelector('.tdot').hidden && !thrown.length, 'while the chart is filling, no dots, and nothing thrown', filling.node.querySelector('.plotbody').innerHTML.slice(0, 80));
    filling.node.remove();

    const chart = app.dashboardChart({});
    document.body.append(chart.node);
    chart.push({ default: 'eth0', choices: ['eth0'], values: { eth0: [1, 1] }, at: last });
    await tick();
    chart.spans.children[1].click();
    await tick(60);
    const body = chart.node.querySelector('.plotbody');
    const plot = chart.node.querySelector('.tplot');
    const svg = body.querySelector('svg');
    const [down, up] = [...chart.node.querySelectorAll('.tdot')];
    const label = chart.node.querySelector('.tdotlabel');
    check(plot && svg && down && up && label && down.hidden && up.hidden && label.hidden,
      'the dots and their label are there, hidden until the pointer comes');
    svg.getBoundingClientRect = () => ({ left: 100, top: 50, width: 600, height: 88 });
    plot.getBoundingClientRect = () => ({ left: 80, top: 40, width: 640, height: 120 });
    body.getBoundingClientRect = () => ({ left: 80, top: 40, width: 640, height: 98 });
    const move = (type, x, pointerType = 'mouse') => {
      const ev = new window.MouseEvent(type, { clientX: x, clientY: 60 });
      Object.defineProperty(ev, 'pointerType', { value: pointerType });
      body.dispatchEvent(ev);
    };
    // A quarter across the drawing: the sample 45 minutes ago. (A
    // quarter across the padded box around it is a minute later.)
    move('pointermove', 250);
    const px = (n, k) => parseFloat(n.style[k]);
    check(!down.hidden && !up.hidden && !label.hidden, 'the pointer over the chart shows the dots and the label');
    check(Math.abs(px(down, 'left') - 170) < 1 && Math.abs(px(up, 'left') - 170) < 1 && Math.abs(px(label, 'left') - 170) < 1,
      'the dots sit over the sample, inside the drawing\u2019s inset', `${down.style.left} ${up.style.left} ${label.style.left}`);
    // 4e6 is the top of a 4e6 scale (y 12 of 88); 1e6 a quarter up from 86.
    check(Math.abs(px(down, 'top') - 22) < 0.2 && Math.abs(px(up, 'top') - 77.5) < 0.2 && Math.abs(px(label, 'top') - 22) < 0.2,
      'each dot is on its own line, the label at the higher', `${down.style.top} ${up.style.top} ${label.style.top}`);
    // A page zoomed a tenth (a phone, decision 314): the boxes are on the
    // screen, the dots in the page's own pixels.
    Object.defineProperty(plot, 'offsetWidth', { value: 640 / 1.1, configurable: true });
    move('pointermove', 250);
    check(Math.abs(px(down, 'left') - 170 / 1.1) < 1 && Math.abs(px(down, 'top') - 22 / 1.1) < 0.2,
      'zoomed, the dots still land on the sample', `${down.style.left} ${down.style.top}`);
    delete plot.offsetWidth;
    move('pointermove', 250);
    const [when, dv, uv] = [...label.children].map((n) => n.textContent);
    const at = new Date((last - 2700) * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
    check(when === at && /^down 32Mb\/s$/.test(dv) && /^up 8Mb\/s$/.test(uv), 'the label says when, and both figures',
      `${when} (want ${at}) / ${dv} / ${uv}`);
    check(!label.classList.contains('left'), 'left of middle, the label is to the right of the dots');
    move('pointermove', 100 + 0.9 * 600);
    check(label.classList.contains('left'), 'past the middle, the label is to the left of the dots');
    move('pointerleave', 0, 'touch');
    check(!down.hidden, 'a finger lifting keeps the reading it tapped for');
    move('pointerleave', 0);
    check(down.hidden && up.hidden && label.hidden, 'the pointer leaving hides them');
    move('pointerdown', 400, 'touch');
    check(!down.hidden, 'a tap shows them');
    move('pointerleave', 0);

    // Live: the trace moves under a still pointer, and the dots follow.
    chart.spans.children[0].click();
    await tick();
    for (let k = 1; k <= 41; k++) chart.push({ default: 'eth0', choices: ['eth0'], values: { eth0: [1e6, 2.5e5] }, at: last + k });
    const svg2 = () => body.querySelector('svg');
    svg2().getBoundingClientRect = () => ({ left: 100, top: 50, width: 600, height: 88 });
    move('pointermove', 400);
    const secs = (t) => new Date(t * 1000).toLocaleTimeString();
    check(label.children[0].textContent === secs(last + 11) && Math.abs(px(down, 'left') - 320) < 1, 'on the minute, the reading under the pointer',
      `${label.children[0].textContent} (want ${secs(last + 11)})`);
    const lp = body.querySelector('.traffic-plot');
    const [gt, gb] = lp.getAttribute('data-geo').split(' ').map(Number);
    const sc = Number(lp.getAttribute('data-scale'));
    const want = 50 - 40 + (gb - Math.min(1, 1e6 / sc) * (gb - gt)) * 88;
    const wantUp = 50 - 40 + (gb - Math.min(1, 2.5e5 / sc) * (gb - gt)) * 88;
    check(sc !== 4e6 && Math.abs(px(down, 'top') - want) < 0.2 && Math.abs(px(up, 'top') - wantUp) < 0.2, 'the dots on the minute\u2019s own scale',
      `${down.style.top} ${up.style.top} (want ${want.toFixed(1)}px ${wantUp.toFixed(1)}px, scale ${sc})`);
    chart.push({ default: 'eth0', choices: ['eth0'], values: { eth0: [1e6, 2.5e5] }, at: last + 42 });
    svg2().getBoundingClientRect = () => ({ left: 100, top: 50, width: 600, height: 88 });
    await tick();
    check(label.children[0].textContent === secs(last + 12), 'a new reading in, the dots move to what is under the pointer now',
      `${label.children[0].textContent} (want ${secs(last + 12)})`);
    chart.node.remove();

    // Dots always (1.176.0: the old Home's chart, with its cursor and readout, went).
    const plain = app.dashboardChart({});
    check(plain.node.querySelector('.tplot') && plain.node.querySelectorAll('.tdot').length === 2 && !plain.node.querySelector('.traffic-cursor, .chart-now'),
      'every chart has the dots, and no cursor or readout');

    // Home's card: its note says the stretch the chart shows.
    const view = app.chartCardView({ key: 'net/traffic', title: 'Traffic' }, '', async () => {});
    document.body.append(view.node);
    view.update({ chart: { default: 'eth0', choices: ['eth0'], values: { eth0: [1, 1] } }, at: last });
    const note = () => view.node.querySelector('.hntrnums .rt').textContent;
    check(note() === 'eth0 \u00b7 last 60 seconds', 'the card names the port and the minute', note());
    const picks = view.node.querySelectorAll('.spanpick');
    picks[2].click();
    await tick(40);
    check(note() === 'eth0 \u00b7 last day', 'a day chosen, the card says so at once', note());
    picks[3].click();
    await tick(40);
    check(note() === 'eth0 \u00b7 last 30 days', 'and a month', note());
    picks[1].click();
    await tick(40);
    check(note() === 'eth0 \u00b7 last hour', 'and an hour', note());
    // The card's peak is the day's highest: a reading far above anything before, peaked at once.
    view.update({ chart: { default: 'eth0', choices: ['eth0'], values: { eth0: [9e9, 8e9] }, at: last + 43 } });
    const caps = [...view.node.querySelectorAll('.hntrnum .cap')].map((n) => n.textContent);
    check(caps[0] === 'peak 72Gb/s in the last day' && caps[1] === 'peak 64Gb/s in the last day', 'the card\u2019s peaks are the day\u2019s highest, the reading now included', caps.join(' / '));
    view.stop();
    view.node.remove();
  } finally {
    globalThis.fetch = saved;
  }
}

/* THE DAY'S PEAK (1.175.0, decision 328): the real highest reading, never
 * below one that happened; only the first reading after a gap left out. */
{
  const check = (ok, name, detail) => {
    if (ok) console.log('  ok   ' + name);
    else { console.error('  FAIL ' + name + (detail ? `\n         ${detail}` : '')); failed++; }
  };
  const t = 1_800_000_000;
  const rd = (at, v) => ({ at: t + at, in: v, out: v / 10 });
  const day = [rd(0, 5), rd(60, 9), rd(120, 7), rd(121, 300), rd(122, 8)];
  check(app.dayPeak(day, 'in') === 300 && app.dayPeak(day, 'out') === 30, 'the peak is the highest reading, the busiest second too', String(app.dayPeak(day, 'in')));
  // After a gap of more than two minutes: that one reading left out, the next taken.
  const gap = [rd(0, 5), rd(60, 9), rd(60 + app.PEAK_GAP + 1, 9000), rd(60 + app.PEAK_GAP + 2, 11)];
  check(app.dayPeak(gap, 'in') === 11, 'the first reading after a gap is left out', String(app.dayPeak(gap, 'in')));
  const edge = [rd(0, 5), rd(app.PEAK_GAP, 70)];
  check(app.dayPeak(edge, 'in') === 70, 'two minutes apart is not a gap', String(app.dayPeak(edge, 'in')));
  check(app.dayPeak([...gap].reverse(), 'in') === 11, 'read in time order, whatever order they came in');
  check(app.dayPeak([rd(0, 3), { at: t + 1 }, rd(2, 4)], 'in') === 4 && app.dayPeak([], 'in') === 0 && app.dayPeak(null, 'in') === 0,
    'a reading with no figure, and none at all');
  // Never below a reading seen: the 99th percentile was, on a day of one busy minute.
  const busy = Array.from({ length: 200 }, (_, i) => rd(i, i === 199 ? 500 : 10));
  check(app.dayPeak(busy, 'in') === 500, 'one busy reading in two hundred is the peak', String(app.dayPeak(busy, 'in')));
}

/* A PAGE'S TABS ON A PHONE (1.175.0, decision 327): the row's edge fades
 * where there are more tabs past it, and the open tab is brought into
 * view -- jsdom lays nothing out, so the sizes are given. */
{
  const check = (ok, name, detail) => {
    if (ok) console.log('  ok   ' + name);
    else { console.error('  FAIL ' + name + (detail ? `\n         ${detail}` : '')); failed++; }
  };
  const strip = document.createElement('div');
  strip.className = 'ptabs';
  const sizes = (n, o) => { for (const [k, v] of Object.entries(o)) Object.defineProperty(n, k, { value: v, configurable: true, writable: true }); };
  const tabs = ['What\u2019s happening', 'Devices', 'The line', 'Open to the network'].map((t, i) => {
    const b = document.createElement('button');
    b.className = 'ptab';
    b.textContent = t;
    b.setAttribute('aria-selected', 'false');
    sizes(b, { offsetLeft: i * 110, offsetWidth: 100 });
    strip.append(b);
    return b;
  });
  sizes(strip, { offsetLeft: 0, clientWidth: 330, scrollWidth: 430, scrollLeft: 0 });
  app.tabStripEdges(strip);
  check(strip.dataset.more === 'right', 'more tabs to the right: that edge fades', strip.dataset.more);
  strip.scrollLeft = 50;
  app.tabStripEdges(strip);
  check(strip.dataset.more === 'left right', 'part way along: both edges fade', strip.dataset.more);
  strip.scrollLeft = 100;
  app.tabStripEdges(strip);
  check(strip.dataset.more === 'left', 'at the end: only the start fades', strip.dataset.more);
  sizes(strip, { scrollWidth: 330, scrollLeft: 0 });
  app.tabStripEdges(strip);
  check(strip.dataset.more === '', 'all in view: no fade', strip.dataset.more);
  sizes(strip, { scrollWidth: 430, scrollLeft: 0 });

  // The open tab brought into view: opened on the last, then the first.
  const main = document.createElement('main');
  document.body.append(main);
  app.watchTabStrips(main);
  tabs[3].setAttribute('aria-selected', 'true');
  main.append(strip);
  await new Promise((r) => setTimeout(r, 0));
  check(strip.scrollLeft === 100 && strip.dataset.more === 'left', 'a page opened on its last tab shows it', `scrollLeft ${strip.scrollLeft}, ${strip.dataset.more}`);
  tabs[3].setAttribute('aria-selected', 'false');
  tabs[0].setAttribute('aria-selected', 'true');
  await new Promise((r) => setTimeout(r, 0));
  check(strip.scrollLeft === 0 && strip.dataset.more === 'right', 'choosing the first tab brings it back', `scrollLeft ${strip.scrollLeft}, ${strip.dataset.more}`);
  strip.scrollLeft = 60;
  strip.dispatchEvent(new window.Event('scroll'));
  check(strip.dataset.more === 'left right', 'scrolled by hand: the edges follow', strip.dataset.more);
  main.remove();
  // A strip inside what is added, in the frame's own main.
  app.adopt({ user: { username: 'r', id: 1 }, grants: ['**'], csrf: 'x', server: { version: '1.175.0', uptime: 1, dev: false } });
  app.buildFrame();
  const frameMain = document.querySelector('#root .main');
  const page = document.createElement('section');
  const inner = strip.cloneNode(true);
  sizes(inner, { offsetLeft: 0, clientWidth: 330, scrollWidth: 430, scrollLeft: 0 });
  page.append(inner);
  frameMain.append(page);
  await new Promise((r) => setTimeout(r, 0));
  check(inner.dataset.more === 'right', 'a page\u2019s tabs in the frame are watched', String(inner.dataset.more));
  const css = (await import('node:fs')).readFileSync(new URL('../web/app.css', import.meta.url), 'utf8');
  check(['right', 'left', 'left right'].every((m) => new RegExp('\\.ptabs\\[data-more="' + m + '"\\]\\s*\\{[^}]*mask-image').test(css)), 'each edge has its fade in the stylesheet');
}

/* THE OPEN PAGE IN THE PHONE'S MENU (1.174.0, decision 325): its icon on a
 * pill of its colour and its word in it; the other icons not coloured, or
 * nothing tells the open one apart -- which is how it was from 1.172.0. */
{
  const { readFileSync } = await import('node:fs');
  const css = readFileSync(new URL('../web/app.css', import.meta.url), 'utf8');
  const rules = (sel) => [...css.matchAll(new RegExp('(^|\\n)\\s*' + sel.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') + '\\s*\\{([^}]*)\\}', 'g'))].map((m) => m[2]).join(';');
  const on = rules('.tabs .tab.on svg');
  const lbl = rules('.tabs .tab.on .lbl');
  const tabColour = /color:\s*var\(--k/.test(rules('.tabs .tab.on'));
  const allColoured = /\.tabs \.tab\[class\*="k-"\] svg\s*\{[^}]*color/.test(css);
  if (/background:[^;]*var\(--k/.test(on) && /color:\s*inherit/.test(lbl) && tabColour && !allColoured) {
    console.log('  ok   the phone\u2019s menu marks the open page: a pill of its colour, its word in it, the rest grey');
  } else {
    console.error('  FAIL the phone\u2019s menu does not mark the open page: ' + JSON.stringify({ on, lbl, tabColour, allColoured }));
    failed++;
  }
}

console.log(failed ? `\n${failed} failure(s)` : '\nrender: all passed');
process.exit(failed ? 1 : 0);

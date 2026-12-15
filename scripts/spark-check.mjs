// The shell's sparkline (1.124.0): a gap in a series is a break in the
// line, never a zero; a rate is drawn from zero; its kind is its class.
//
// The function is read out of web/app.js and run, with a stand-in for the
// SVG document, as chart-scale-check does -- a test of a transcription is
// a test of the transcription.
import { readFileSync } from 'node:fs';

const src = readFileSync(new URL('../web/app.js', import.meta.url), 'utf8');
const grab = (start, end) => {
  const a = src.indexOf(start);
  const b = src.indexOf(end, a);
  if (a < 0 || b < 0) throw new Error('could not find ' + start);
  return src.slice(a, b);
};
const code = grab('function smoothPath(points)', '/* A sparkline: one series')
  + grab('function sparkline(values,', 'export function trafficArea(');

const node = (tag) => ({
  tag, attrs: {}, kids: [], textContent: '',
  setAttribute(k, v) { this.attrs[k] = String(v); },
  append(...k) { this.kids.push(...k); },
});
const document = { createElementNS: (_ns, tag) => node(tag) };
const sparkline = new Function('document', 'SVG_NS', code + '\nreturn sparkline;')(document, 'svg');

let failed = 0;
const ok = (what, cond, detail) => {
  if (cond) console.log('  ok   ' + what);
  else { console.log('  FAIL ' + what + (detail ? '\n         ' + detail : '')); failed++; }
};
const lines = (svg) => svg.kids.filter((k) => k.attrs.class === 'spark-line');
const ys = (d) => [...d.matchAll(/[ML]([\d.]+),([\d.]+)|C[\d.]+,[\d.]+ [\d.]+,[\d.]+ ([\d.]+),([\d.]+)/g)]
  .map((m) => Number(m[2] !== undefined ? m[2] : m[4]));

{
  const s = sparkline([1, 2, null, 3, 4], { width: 100, height: 34 });
  ok('a gap breaks the line in two', lines(s).length === 2, JSON.stringify(lines(s).map((l) => l.attrs.d)));
  const one = sparkline([1, 2, 3, 4], { width: 100, height: 34 });
  ok('no gap, one line', lines(one).length === 1);
}
{
  const s = sparkline([5, 5, 6, 6], { width: 100, height: 34, zero: true });
  const low = Math.max(...ys(lines(s)[0].attrs.d));
  ok('a rate is drawn from zero: 5 of 6 sits high, not on the floor', low < 10, 'lowest point at y=' + low);
  const t = sparkline([5, 5, 6, 6], { width: 100, height: 34 });
  const low2 = Math.max(...ys(lines(t)[0].attrs.d));
  ok('a count is drawn in its own range: 5 sits on the floor', low2 > 30, 'lowest point at y=' + low2);
}
{
  const s = sparkline([null, null, 1, null], { width: 100, height: 34 });
  ok('fewer than two readings draws nothing', lines(s).length === 0);
  const k = sparkline([1, 2], { kind: 'down', label: 'Download' });
  ok('its kind is its class, its label its title', k.attrs.class === 'spark down' && k.kids[0].textContent === 'Download');
}

console.log();
if (failed) { console.log(failed + ' failure(s)'); process.exit(1); }
console.log('sparkline: gaps are gaps, rates from zero, counts in their range');

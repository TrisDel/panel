/* Every timestamp in trafficBuf is Unix SECONDS.
 *
 * The live poll stores `now / 1000`; the history endpoint sends
 * `cur.At.Unix()`. One unit, stated nowhere, and it has now caused FOUR
 * separate bugs:
 *
 *   1.46.0  the hour filter compared against Date.now() in milliseconds,
 *           so every sample was older than the cutoff and the view was
 *           empty
 *   1.46.0  the seeded ring used Date.parse, so those points sat at a
 *           timestamp trim() then multiplied by a thousand again
 *   1.46.0  the hover readout subtracted a millisecond window from a
 *           seconds timestamp
 *   1.55.1  the span scale divided by 1000, so a 24-hour view spanned 86
 *           seconds and drew every sample in one column -- a flat line,
 *           with a real download spike placed 293750px along a 600px
 *           chart
 *
 * Each was found by a user looking at a chart. This reads the source for
 * the shape of the mistake instead.
 */
import { readFileSync } from 'node:fs';

const src = readFileSync(new URL('../web/app.js', import.meta.url), 'utf8');
let failed = 0;
const check = (what, cond, why) => {
  if (cond) { console.log(`  ok   ${what}`); return; }
  console.error(`  FAIL ${what}`);
  if (why) console.error(`         ${why}`);
  failed++;
};

/* Date.parse into an `at` must be divided, because it returns
 * milliseconds and this buffer is seconds.
 *
 * The 30-day view read `at: Date.parse(b.At)` and put every bucket about
 * 46,000 years in the future, outside the window, drawing nothing --
 * while the rollup had 1675 buckets in it. The check above missed it
 * because that line mentions `at` and has no 1000 in it: the mistake was
 * the ABSENCE of the conversion, not a wrong one.
 */
{
  const bad = [];
  src.split('\n').forEach((line, i) => {
    if (/^\s*(\*|\/\*|\/\/)/.test(line)) return;
    if (!/at:\s*Date\.parse/.test(line)) return;
    if (/\/ 1000/.test(line)) return;
    bad.push(`${i + 1}: ${line.trim()}`);
  });
  check('every Date.parse into a sample timestamp is converted to seconds',
    bad.length === 0, bad.join('\n         '));
}

/* Arithmetic on a `.at` must not convert. Every line that touches `at`
 * and a factor of 1000 is suspect, and the few legitimate ones convert
 * INTO the buffer's unit rather than out of it. */
const allowed = [
  /at: now \/ 1000/,                      // the live poll, storing seconds
  /Date\.parse\(s\.at\) \/ 1000/,         // the seeded ring, converted in
  /const ms = s\.at \* 1000/,             // trim(), comparing to Date.now()
  /Date\.now\(\) - 60 \* 60 \* 1000\) \/ 1000/, // the hour cutoff, converted in
  /const last = Math\.floor\(Date\.now\(\) \/ 1000\)/,  // the span's right edge, in
  /const when = new Date\(best\.at \* 1000\)/,      // the hover's clock, out
];

const lines = src.split('\n');
const suspect = [];
lines.forEach((line, i) => {
  if (/^\s*(\*|\/\*|\/\/)/.test(line)) return;          // comments
  if (!/\bat\b|\btSpan\b|\bsecs\b|\bfirst\b|\blast\b/.test(line)) return;
  if (!/1000/.test(line)) return;
  if (allowed.some((re) => re.test(line))) return;
  /* A division by 1000 INTO a sample timestamp is the correct direction
   * and needs no entry in the list above -- the list is for the few
   * lines that convert the other way on purpose. Written as a rule
   * rather than as four more literals, because every new one would
   * otherwise have to be added by hand and the fifth was mine. */
  if (/at:\s*[^;]*\/ 1000/.test(line)) return;
  suspect.push(`${i + 1}: ${line.trim()}`);
});

check('no unconverted millisecond arithmetic on a sample timestamp',
  suspect.length === 0,
  suspect.join('\n         '));

/* And the span window is a difference of seconds, full stop. */
check('the span window is computed in seconds',
  /const secs = Math\.max\(1, last - first\)/.test(src),
  'dividing by 1000 makes a 24-hour span 86 seconds and draws a flat line');

if (failed) {
  console.error(`\n${failed} chart unit problem(s)`);
  process.exit(1);
}
console.log('chart units: every sample timestamp is treated as seconds');

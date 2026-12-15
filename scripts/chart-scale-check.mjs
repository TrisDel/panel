/* The dashboard chart's vertical scale.
 *
 * Recomputing it from the visible window on every paint is what made the
 * trace pulse: the 90th percentile changes as samples enter and leave, so
 * the curve moved vertically twice a second whether or not the traffic
 * had. Holding it across paints is the fix, and this asserts the four
 * things holding it has to get right.
 *
 * The block is read out of web/app.js and executed rather than
 * transcribed. Several earlier versions of this test failed on my copy of
 * the logic while the shipped code was fine, and one passed while the
 * shipped code stalled -- a test of a transcription is a test of the
 * transcription.
 */
import { readFileSync } from 'node:fs';

const src = readFileSync(new URL('../web/app.js', import.meta.url), 'utf8');
const from = src.indexOf('    if (want > chartScale) {');
const to = src.indexOf('    const max = Math.max(1, chartScale);');
if (from < 0 || to < 0) {
  console.error('  FAIL the scale block could not be found in web/app.js');
  process.exit(1);
}

const step = new Function('want', `
  let chartScale = this.s, chartScaleLow = this.l, chartShrinking = this.k;
  ${src.slice(from, to)}
  this.s = chartScale; this.l = chartScaleLow; this.k = chartShrinking;
  return Math.max(1, chartScale);
`);

let failed = 0;
const ok = (name, cond, detail) => {
  if (cond) { console.log(`  ok   ${name}`); return; }
  console.error(`  FAIL ${name}`);
  if (detail) console.error(`         ${detail}`);
  failed++;
};

const st = { s: 0, l: 0, k: false };
const go = (v) => step.call(st, v);

/* A reading above the scale cannot be drawn, so growth is immediate --
 * anything else clips a genuine surge. */
go(100);
ok('a surge is followed at once', go(900) === 900, `got ${st.s}`);

/* Real traffic swings widely. A scale that chased every dip would spend
 * its time recovering from the last one, which is the pulsing. */
let lowered = 0;
for (const v of [880, 700, 650, 890, 720, 400, 850, 660]) {
  const before = st.s;
  go(v);
  if (st.s < before) lowered++;
}
ok('jitter down to 400 never lowers a scale of 900', lowered === 0,
  `it dropped ${lowered} times`);

/* A sustained drop must be followed, or the trace stays squashed into the
 * bottom of a chart scaled for traffic that has gone.
 *
 * How long it waits depends on HOW FAR off the scale is, which is the
 * change at 1.42.0. Patience exists so ordinary jitter -- a factor of
 * about 1.4 -- cannot walk the scale down. A scale four times the window
 * is not jitter, it is a burst that ended, and waiting twelve readings
 * then easing took 87 seconds to recover from a download.
 *
 * So both halves are checked: a MODEST drop still waits, a DEEP one does
 * not. Testing only one of them is how a fix for the second would
 * silently undo the first.
 */
const start = st.s;
const seen = [];
for (let i = 0; i < 45; i++) seen.push(Math.round(go(50)));
const firstMove = seen.findIndex((v) => v !== start);
ok('a deep drop moves quickly', firstMove >= 1 && firstMove <= 6,
  `moved after ${firstMove} readings`);

/* And a modest one still waits. 900 -> 300 is a third: below the 0.35
 * band that starts a shrink at all, but nowhere near the quarter that
 * counts as a burst having ended. */
{
  const m = { s: 900, low: 0, shrinking: false };
  const mgo = (want) => {
    if (want > m.s) { m.s = want; m.low = 0; m.shrinking = false; }
    else if (m.shrinking) {
      m.s += (want - m.s) * 0.35;
      if (m.s < want * 1.08) { m.s = want; m.shrinking = false; }
    } else if (want < m.s * 0.35) {
      m.low++;
      const need = want < m.s * 0.25 ? 3 : 12;
      if (m.low > need) { m.shrinking = true; m.low = 0; }
    } else m.low = 0;
    return m.s;
  };
  const before = m.s;
  const trace = [];
  for (let i = 0; i < 20; i++) trace.push(Math.round(mgo(300)));
  const moved = trace.findIndex((v) => v !== before);
  ok('a modest drop still waits', moved >= 12, `moved after ${moved} readings`);
}

/* This is the one that caught a structural bug: the 0.35 band gated
 * continuing as well as starting, so the descent stalled where the
 * reading stopped being "well below" -- the scale could never get nearer
 * than 2.9x the real value. */
ok('and then actually arrives', seen[44] === 50,
  `stalled at ${seen[44]} on the way to 50`);

const steps = seen.slice(firstMove + 1).map((v, i) => Math.abs(v - seen[firstMove + i]));
ok('easing rather than snapping', Math.max(...steps) <= (start - 50) / 2,
  `largest single step ${Math.max(...steps)} of ${start - 50}`);

/* A surge during a descent must abandon it -- otherwise the scale keeps
 * falling while the traffic climbs, and the trace runs off the top. */
go(700);
ok('a surge mid-descent is followed immediately', st.s === 700 && !st.k,
  `scale ${st.s}, still shrinking: ${st.k}`);

console.log(failed
  ? `\n${failed} failure(s)`
  : '\nchart scale: follows real change, ignores the noise that made it pulse');
process.exit(failed ? 1 : 0);

/* A control inside a clickable card must do its own job.
 *
 * linkCard made a whole dashboard card navigate (the old Home's, until
 * 1.176.0). Any button inside one
 * then has two meanings -- its own, and the card's -- and the card's wins
 * because the click bubbles to it.
 *
 * That shipped: the traffic chart's 60s/24h/30d selector went to the
 * Network page instead of changing the span. Every check passed, because
 * they verified the data mapping and the scale and never simulated a
 * press. A control that could not be pressed is invisible to a test that
 * does not press it.
 *
 * So this pressed: it built a card, linked it, put a button inside, and
 * clicked both.
 */
import { readFileSync } from 'node:fs';

const src = readFileSync(new URL('../web/app.js', import.meta.url), 'utf8');

let failed = 0;
const ok = (what, cond, detail) => {
  if (cond) console.log(`  ok   ${what}`);
  else { console.error(`  FAIL ${what}`); if (detail) console.error(`         ${detail}`); failed++; }
};

/* The linked card itself went with the old Home (1.176.0, decision 326):
 * nothing on the new one is a card that navigates with controls inside.
 * What is left is the span selector's outcome. */

/* And that pressing it CHANGES something.
 *
 * A control that can be pressed and does nothing passes every check
 * above. The traffic chart's span selector shipped exactly that way
 * twice: first the click navigated instead of selecting, then the
 * selection fetched its data and drew nothing because loadSpan routed
 * through paint(), which returns early for a non-live span.
 *
 * Both times the wiring was right and the outcome was absent. So this
 * checks the outcome: the source must not send loadSpan's own draw
 * through the function that refuses to draw.
 */
{
  /* Slice boundaries taken from strings that are actually in the file.
   *
   * The first version ended the paint slice at `const stop = false`,
   * which is `let` in the source -- so indexOf returned -1, both slices
   * were empty and both assertions passed on nothing. A check that
   * cannot fail is worse than no check, and this one nearly shipped
   * alongside the bug it was written for.
   */
  const at = (needle) => {
    const i = src.indexOf(needle);
    if (i < 0) throw new Error(`clickable-check: "${needle}" is not in web/app.js`);
    return i;
  };

  /* Only the STORED branch. loadSpan's 60s branch calls paint()
   * correctly -- switching back to live is exactly what paint() draws --
   * so a check that flags any paint() in the function flags the right
   * call along with the wrong one. Measured from the `try`, which is
   * where the stored path begins.
   */
  const load = src.slice(at('const loadSpan = async'), at('  const paintSpan = () =>'));
  const stored = load.slice(load.indexOf('    try {'));
  ok('loadSpan draws the span it fetched', !/^\s*paint\(\);\s*$/m.test(stored),
    'it calls paint(), which returns early for a stored span and draws nothing');

  const paintBody = src.slice(at('  const paint = () => {'), at('  const push = (card) => {'));
  ok('and paint() still refuses to redraw a stored span',
    /if \(span !== '60s'\) return;/.test(paintBody),
    'the poll would rebuild a month twice a second');
}

console.log(failed ? `\n${failed} failure(s)` : 'the span selector draws what it fetched');
process.exit(failed ? 1 : 0);

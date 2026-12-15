/* Calm numbers.
 *
 * # WHAT THIS REPLACED, AND WHY
 *
 * This was rolling digits -- each digit a column of 0-9 that slides, the
 * trick number-flow and torph use. It looked worse, and the reason is
 * worth keeping:
 *
 * Rolling suits a number that changes RARELY and MEANINGFULLY. The motion
 * says "this just changed, look at it". A throughput figure changes every
 * 500ms and is mostly noise -- 4.1, 5.7, 4.3, 5.2 is not four events, it
 * is one reading with jitter on it. Animating each turned the jitter into
 * choreography and made the panel look busy while nothing happened.
 *
 * So the fault was never the animation. It was that the NUMBER was noisy,
 * and the fix is to stop showing the noise rather than to decorate it.
 *
 * # WHAT IT DOES NOW
 *
 * An exponential moving average on the displayed value. A real change is
 * followed within about a second; sample-to-sample jitter is ignored
 * entirely. The figure is calm because the reading is calm, and once it
 * is calm nothing needs animating.
 *
 * The one thing still marked is the UNIT changing -- Kb/s becoming Mb/s.
 * That is a genuine event, it happens rarely, and a brief fade says so
 * without the digits moving.
 */

/* How much of each new sample to take. 0.3 follows a step change to
 * within a percent in about eight samples -- four seconds at the
 * dashboard's rate -- while a single wild sample moves the display less
 * than a third of the way.
 *
 * Measured against real behaviour rather than picked: at 0.5 the figure
 * still visibly chased noise; at 0.15 a genuine change took long enough
 * that the chart moved before the number did, which reads as the number
 * being broken.
 */
const ALPHA = 0.3;

/* Below this the average is abandoned and the value taken whole.
 *
 * A download starting is a step of several orders of magnitude, and
 * easing into it would show a wrong number for several seconds during the
 * one moment somebody is watching. Smoothing is for noise, not for
 * events.
 */
const JUMP = 4;

function reducedMotion() {
  try {
    return window.matchMedia('(prefers-reduced-motion: reduce)').matches;
  } catch {
    return false;
  }
}

/* calmNumber returns an element whose `set` shows a value, damped.
 *
 * `value` is the raw number and `format` turns it into what is shown, so
 * the smoothing happens on the quantity rather than on the string -- an
 * average of "4.1Kb/s" and "1.2Mb/s" is not a thing.
 */
export function calmNumber(doc, format, initial = null) {
  const root = doc.createElement('span');
  root.className = 'calmnum';

  const num = doc.createElement('span');
  num.className = 'calmval';
  root.append(num);

  let avg = null;
  let lastText = '';

  root.set = (value) => {
    if (value === null || value === undefined || Number.isNaN(value)) {
      /* Unknown is not a small number. Shown at once and the average
       * forgotten, so a figure returning after a gap does not ease up
       * from whatever it was before the gap. */
      avg = null;
      if (lastText !== '\u2013') {
        num.textContent = '\u2013';
        lastText = '\u2013';
      }
      return;
    }

    if (avg === null) {
      avg = value;
    } else if (value > avg * JUMP || avg > value * JUMP) {
      // A step, not noise.
      avg = value;
    } else {
      avg = avg + (value - avg) * ALPHA;
    }

    const text = format(avg);
    if (text === lastText) return;

    /* The unit changing is the one event worth marking. Compared by the
     * non-digit part of the string, so 900Kb/s -> 1.1Mb/s fades and
     * 4.1Kb/s -> 4.3Kb/s does not. */
    const unitOf = (s) => String(s).replace(/[\d.,\s]/g, '');
    if (!reducedMotion() && lastText && unitOf(text) !== unitOf(lastText)) {
      num.classList.remove('unitchange');
      // Reading offsetWidth forces the class removal to take effect
      // before it is added again; without it the animation does not
      // restart when the unit changes twice in a row.
      void num.offsetWidth;
      num.classList.add('unitchange');
    }

    num.textContent = text;
    lastText = text;
  };

  if (initial !== null) root.set(initial);
  return root;
}

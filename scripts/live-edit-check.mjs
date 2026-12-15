/* A form on a live page must survive the page redrawing under it.
 *
 * The Network page redraws every five seconds. The interface editor was rebuilt
 * inside that redraw, so anything typed into it was destroyed a second or two
 * after it opened -- the same fault ctx.details() exists to prevent, found by a
 * person trying to use it rather than by any check.
 *
 * ui-smoke cannot see this: it calls mount() once and asserts nothing throws.
 * So this reads the source and refuses the shape that causes it.
 *
 * At 0.98.0 the checks that named the OpenBSD pages -- the interface editor,
 * the public address, the firewall's connections search -- went with those
 * pages. What is left are the general forms each of those faults turned out
 * to be an instance of, run against every module page in the tree.
 */
import { existsSync, readFileSync, readdirSync } from 'node:fs';

let failed = 0;
const check = (name, ok, hint) => {
  console.log((ok ? '  ok   ' : '  FAIL ') + name + (ok || !hint ? '' : `\n         ${hint}`));
  if (!ok) failed++;
};

const moduleIds = readdirSync(new URL('../modules/', import.meta.url), { withFileTypes: true })
  .filter((d) => d.isDirectory() && existsSync(new URL(`../modules/${d.name}/ui/index.js`, import.meta.url)))
  .map((d) => d.name);

/* An append into a container that is no longer cleared.
 *
 * Converting a list to ctx.list() means dropping its clear(), and anything
 * else appending into the same container then accumulates: the network page
 * grew a second and third copy of "3 interfaces belonging to the kernel", one
 * per sample. Every check passed while it happened -- the page was wrong and
 * nothing was watching the shape that made it wrong.
 *
 * What is refused is a paint that appends into a container it never clears and
 * never guards. A guard is anything that makes the append happen once:
 * checking parentNode, or contains().
 */
for (const id of moduleIds) {
  const src2 = readFileSync(new URL(`../modules/${id}/ui/index.js`, import.meta.url), 'utf8');
  /* Every function, not a naming convention.
   *
   * A first pass matched /paint\w+/, which does not match "paint" -- the
   * function that actually had this bug. Anchoring a check on the name of the
   * thing I happened to be looking at is how three checks today passed the
   * fault they were written for. */
  for (const m of src2.matchAll(/\n  (?:async )?function (\w+)\([^)]*\) \{([\s\S]{0,6000}?)\n  \}/g)) {
    const [, name, body] = m;
    for (const a of body.matchAll(/(\w+)\.append\(/g)) {
      const box = a[1];
      if (box === 'container' || /^(el|node|row|card|list|out|body|head)$/.test(box)) continue;
      // Locally made in this function? Then it cannot accumulate.
      if (new RegExp(`const ${box}\\s*=`).test(body)) continue;
      const cleared = new RegExp(`clear\\(${box}\\)`).test(body);
      /* Guarded means the append can only happen once. Three shapes do that:
       * asking whether the node is already placed, asking whether the
       * container holds it, or a flag set in the same block that built it.
       * The last is what paintConnections uses and what a first pass at this
       * check reported as a fault in correct code. */
      const guarded = new RegExp(`${box}\\.parentNode|contains\\(${box}\\)|${box}\\.contains\\(`).test(body)
        || /if \(![A-Za-z]\w*(Built|Made|Ready)\)/.test(body)
        // A container handed to ctx.list() is managed by the reconciler: rows
        // are added, updated and removed against what is already there.
        || new RegExp(`ctx\\.list\\(${box}\\b`).test(body);
      check(`${id}: ${name} does not append into ${box} unguarded`,
        cleared || guarded,
        'it is never cleared and the append is not guarded, so it stacks one per sample');
    }
  }
}

/* The general form, rather than one guard per place it has appeared.
 *
 * Three separate faults -- the interface editor rebuilt under somebody typing,
 * the connections search field losing its text, the public address vanishing --
 * were one fault: a paint that runs on a timer destroying and rebuilding
 * everything below it. ctx.list() reuses the element belonging to a row that is
 * still there, which is what makes focus, selection and scroll survive.
 *
 * What is refused here is the shape that caused all three: a function called
 * from a repeating handler that clears a container and appends rows back into
 * it. The specific guards below stay because they name what went wrong where,
 * and a name is worth more than a rule when somebody is reading a failure.
 */
const timerPaints = [];
for (const id of moduleIds) {
  const src = readFileSync(new URL(`../modules/${id}/ui/index.js`, import.meta.url), 'utf8');
  // A list painted from a sample: clear() and a loop appending rows.
  for (const m of src.matchAll(/function (paint\w+)\([^)]*\) \{([\s\S]{0,2500}?)\n  \}/g)) {
    const [, name, body] = m;
    const rebuilds = /clear\(\w+\)/.test(body)
      && /for \(const \w+ of |\.forEach\(/.test(body)
      && /\.append\(/.test(body);
    if (rebuilds && !/ctx\.list\(|list\(/.test(body)) {
      timerPaints.push(`${id}: ${name}`);
    }
  }
}
/* Paints known to rebuild and deliberately left, named rather than silently
 * allowed, so the list has to change on purpose. The three that were here --
 * pf's paintCharts, paintPicker and paintSource -- went with the pf page at
 * 0.98.0. */
const known = new Set([]);
const unexpected = timerPaints.filter((x) => !known.has(x));

check('no new list is cleared and rebuilt row by row',
  unexpected.length === 0,
  unexpected.length
    ? `${unexpected.join(', ')} \u2014 use ctx.list() so a row that is still there keeps its element`
    : '');

// And the ones that are known do not get to grow stale unnoticed.
const stale = [...known].filter((x) => !timerPaints.includes(x));
check('the list of unconverted paints is current',
  stale.length === 0,
  stale.length ? `${stale.join(', ')} no longer rebuilds; take it off the list` : '');

/* No form is reachable from the sample redraw. Any form, on any page.
 *
 * Everything above names the interface editor: editBox, paintEditor, editing.
 * So when a second form was added to the same page -- the tunnel importer --
 * every one of these passed while paint() rebuilt it every five seconds. The
 * select reverted, the pasted configuration went, and a debounce started
 * before the rebuild resolved into a node no longer on the page.
 *
 * That is the third time in this project a check has been anchored on the
 * instance somebody was looking at rather than on the property. The property
 * is: a function called from the timed redraw must not build a field somebody
 * can type into. It does not matter what the form is called.
 */
for (const id of moduleIds) {
  const src3 = readFileSync(new URL(`../modules/${id}/ui/index.js`, import.meta.url), 'utf8');

  /* Every function in the module, by name, with its whole body.
   *
   * Braces are counted rather than matched with a pattern. A lazy [\s\S]*?
   * running to the next "\n  }" stops at the first line that happens to close
   * at that indent, which for a long function is nowhere near its end -- and
   * this check was reading a fraction of paint() and reporting the rest clean.
   * A truncated body is worse than no check: it passes, and the passing is
   * what gets believed.
   */
  const bodies = new Map();
  for (const m of src3.matchAll(/\n  (?:async )?function (\w+)\([^)]*\)\s*\{/g)) {
    let i = m.index + m[0].length - 1, depth = 0, end = i;
    for (; i < src3.length; i++) {
      if (src3[i] === '{') depth++;
      else if (src3[i] === '}') { depth--; if (!depth) { end = i; break; } }
    }
    bodies.set(m[1], src3.slice(m.index + m[0].length, end));
  }
  const paint = bodies.get('paint');
  if (!paint) continue;

  const buildsAField = (body) => /el\('(input|textarea|select)'/.test(body || '');

  /* Handlers are not the redraw.
   *
   * paint() builds the rows, and a row's Configure button calls paintEditor
   * from its onclick. That call is in paint()'s text and does not run when the
   * page redraws -- it runs when somebody presses the button, which is exactly
   * when a form should be built. Counting it would report a fault in the code
   * that is doing this right, which is how a check gets ignored.
   *
   * So handler bodies come out first, with a brace scan rather than a regex:
   * these are nested several deep and a pattern cannot find their ends.
   */
  const withoutHandlers = (body) => {
    let out = '';
    for (let i = 0; i < body.length;) {
      const m = /on\w+:\s*(async\s*)?\(?[\w,\s]*\)?\s*=>\s*/y;
      m.lastIndex = i;
      const at = body.slice(i).search(/on\w+:\s*(async\s*)?\(?[\w,\s]*\)?\s*=>\s*/);
      if (at < 0) { out += body.slice(i); break; }
      const start = i + at;
      out += body.slice(i, start);
      m.lastIndex = start;
      const head = m.exec(body);
      let j = head ? m.lastIndex : start;
      if (body[j] === '{') {
        let depth = 0;
        for (; j < body.length; j++) {
          if (body[j] === '{') depth++;
          else if (body[j] === '}') { depth--; if (!depth) { j++; break; } }
        }
      } else {
        // A single-expression handler: to the end of the line.
        while (j < body.length && body[j] !== '\n') j++;
      }
      i = j;
    }
    return out;
  };

  // What paint() calls, and what those call, to a couple of levels: a form two
  // hops from the redraw is destroyed exactly as surely as one at the top.
  const reached = new Set();
  const walk = (rawBody, depth) => {
    const body = rawBody && withoutHandlers(rawBody);
    if (!body || depth > 3) return;
    for (const c of body.matchAll(/\b(\w+)\(/g)) {
      const name = c[1];
      if (!bodies.has(name) || reached.has(name)) continue;
      reached.add(name);
      walk(bodies.get(name), depth + 1);
    }
  };
  walk(paint, 0);

  check(`${id}: paint() itself builds no field`,
    !buildsAField(withoutHandlers(paint)),
    'the redraw runs every few seconds and would destroy it under whoever is typing');

  for (const name of reached) {
    check(`${id}: ${name} is reachable from paint() and builds no field`,
      !buildsAField(withoutHandlers(bodies.get(name) || '')),
      'build it when it is opened, not on a timer');
  }
}

const shell = readFileSync(new URL('../web/app.js', import.meta.url), 'utf8');
/* This used to require that the shell kept the teardown returned by a
 * module's summary(). The dashboard rebuilt at 0.92.0 does not call
 * summary() at all -- it fetches what it shows directly, because the
 * mockup's cards are not one-per-module and the summary contract could
 * not express them. Every module still exports summary(); nothing calls
 * it. That is recorded in HANDOVER.md as real dead weight to remove
 * deliberately, not silently here.
 *
 * The invariant underneath the old check still matters and still holds:
 * anything the dashboard starts on a timer must be stoppable when the
 * view is left, or it runs behind every other page. So that is what is
 * checked now -- against the mechanism the dashboard actually uses. */
/* Since 1.99.0 Home's cards arrive on an event stream of its own; what
 * else it reads (a version to install, Debian's updates, other panels) it
 * asks for once a minute (1.167.0). What must hold is that leaving the page
 * stops both -- a stream left open keeps the modules being asked for cards
 * nobody sees, and a timer runs behind every other page. Home is
 * homeNowView since the old one went (1.176.0). */
const homeSrc = shell.slice(shell.indexOf('export async function homeNowView('),
  shell.indexOf('/* Verbs are exact and unreadable at a glance.'));
const homeCleanup = (homeSrc.match(/state\.cleanup = \(\) => \{([\s\S]*?)\n  \};/) || [, ''])[1];
check('Home closes its stream when it is left',
  homeSrc.length > 1000 && /es\.close\(\)/.test(homeCleanup),
  'a stream left open keeps the modules asked for cards nobody is looking at');
const homeTimers = [...homeSrc.matchAll(/(\w+) = set(Interval|Timeout)\(/g)];
check('every timer Home starts is stopped when it is left',
  !/[^=]\sset(Interval|Timeout)\(/.test(homeSrc.replace(/\w+ = set(Interval|Timeout)\(/g, ''))
    && homeTimers.every(([, name, kind]) => new RegExp('clear' + kind + '\\(' + name + '\\)').test(homeCleanup)),
  'a timer not stopped outlives the page and asks for nothing anybody sees');

/* firstChild is a text node as often as it is an element.
 *
 * The System page's memory card said "waiting for a sample" for ever: the
 * placeholder is the container's own text, so firstChild was a text node,
 * reading .children on it threw, and the exception killed the sample handler
 * before anything rendered. Nothing reported it -- ui-smoke's fake DOM does not
 * throw where a real one does, so the page was frozen and every check passed.
 *
 * Where an element is wanted, firstElementChild is the one that returns one.
 */
for (const [name, url] of [
  ['web/app.js', new URL('../web/app.js', import.meta.url)],
  ...moduleIds.map((id) => [
    `modules/${id}/ui/index.js`,
    new URL(`../modules/${id}/ui/index.js`, import.meta.url),
  ]),
]) {
  const body = readFileSync(url, 'utf8');
  for (const m of body.matchAll(/(\w+)\.firstChild\.(\w+)/g)) {
    // .firstChild is fine to remove or to test; it is reading an element's own
    // properties off it that assumes it is one.
    const prop = m[2];
    if (prop === 'remove' || prop === 'nodeType' || prop === 'textContent') continue;
    check(`${name}: does not read .${prop} off .firstChild`,
      false,
      `${m[1]}.firstChild may be a text node; use firstElementChild`);
  }
}

console.log(failed
  ? `\nlive edit: ${failed} wrong`
  : '\nlive edit: what the page holds survives the page redrawing under it');
process.exit(failed ? 1 : 0);

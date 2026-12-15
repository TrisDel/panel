/* The card classes the table-scrolling rules name are classes the markup
 * actually sets.
 *
 * `.card .inner:has(> table)` shipped twice against cards that are
 * `.panelcard`. Both releases claimed to fix a layout that never
 * changed, and there is no browser here to have caught it -- I was
 * reading rules and calling it testing.
 *
 * Deliberately NARROW. A first attempt checked every class in the
 * stylesheet and produced a dozen false positives, because the markup
 * builds class names in ways a regex does not see. A check nobody can
 * trust is a check everybody ignores, and this one only has to prevent
 * the mistake that was made.
 */
import { existsSync, readFileSync, readdirSync } from 'node:fs';

const css = readFileSync(new URL('../web/app.css', import.meta.url), 'utf8');
let failed = 0;
const check = (what, cond, why) => {
  if (cond) { console.log(`  ok   ${what}`); return; }
  console.error(`  FAIL ${what}`);
  if (why) console.error(`         ${why}`);
  failed++;
};

/* Which classes wrap a table, read from the markup. */
const wrappers = new Set();
const files = [new URL('../web/app.js', import.meta.url)];
// A module with no page of its own (sys, since 1.176.0) has no ui folder.
for (const dir of readdirSync(new URL('../modules', import.meta.url))) {
  if (!existsSync(new URL(`../modules/${dir}/ui`, import.meta.url))) continue;
  for (const f of readdirSync(new URL(`../modules/${dir}/ui`, import.meta.url))) {
    if (f.endsWith('.js')) files.push(new URL(`../modules/${dir}/ui/${f}`, import.meta.url));
  }
}
for (const url of files) {
  const src = readFileSync(url, 'utf8');
  let i = 0;
  while (true) {
    const j = src.indexOf("el('table'", i);
    if (j < 0) break;
    i = j + 10;
    /* The nearest class named before it: the card body, and then the
     * card. Both have to be styled for the scroll to reach the table. */
    const before = src.slice(Math.max(0, j - 2000), j);
    const classes = [...before.matchAll(/class: '([a-z][a-z ]*)'/g)].map((m) => m[1]);
    for (const c of classes.slice(-6)) for (const one of c.split(' ')) wrappers.add(one);
  }
}

/* Every card class that holds a table must appear in the scrolling
 * rules, or that card's table is clipped and unreachable. */
/* The whole stylesheet, not a window around the first match.
 *
 * The first version sliced 400 characters before the first `:has(>
 * table)` and searched that -- which happened to contain the string it
 * was looking for even when the rule was absent, so the check passed on
 * the exact stylesheet that shipped broken. A check that reads part of
 * the file can pass for a reason that has nothing to do with the file.
 */
const scrollBlock = css;
for (const cardish of ['card', 'panelcard'].filter((c) => wrappers.has(c))) {
  check(`.${cardish} holds a table and is in the scrolling rules`,
    scrollBlock.includes(`.${cardish} .inner:has(> table)`),
    `tables inside .${cardish} are clipped at its edge with no way to scroll`);
}

/* And a card holding a scrollable child must not clip it. */
const panel = css.slice(css.indexOf('\n.panelcard {'), css.indexOf('}', css.indexOf('\n.panelcard {')));
check('.panelcard does not clip its children',
  !/overflow:\s*hidden/.test(panel),
  'overflow: hidden cuts the wide table off instead of letting it scroll');

/* An element selector in the stylesheet must match some markup.
 *
 * `table.rules td.rule` was styled in three places -- the tabular-numerals
 * rule, the desktop wrapping rule, and the whole mobile block added at
 * 1.55.6 to stop rows being six lines tall on a phone. The firewall table
 * is built as `el('table', {})` and its note cell as `class: 'dim'`.
 * NEITHER CLASS EXISTED. Every one of those rules matched nothing, and
 * 1.55.6 shipped a fix, wrote a handover entry explaining the trade it
 * made, and changed the rendering of no pixel at all.
 *
 * Same family as the `.card`/`.panelcard` mistake above and a worse
 * version of it: that one named the wrong class, this one named a class
 * nobody sets. Both passed review because a stylesheet rule reads as true
 * on its own -- there is no browser here, and a selector that matches
 * nothing looks exactly like a selector that works.
 *
 * Deliberately narrow, for the reason in the header: only `tag.class`
 * pairs, where the intent is unambiguous and the markup builds the class
 * as a literal. Bare classes are not checked -- too many are composed at
 * runtime, and a dozen false positives is how a check stops being read.
 */
/* Markup means every way a class reaches an element, not just the `class:`
 * argument to el(). The first run of this check reported `tr.notmine` as
 * dead; it is set by `classList.toggle('notmine', ...)` in net-linux, and a
 * check that cries wolf on working code is one people learn to skip past.
 * Static HTML counts too -- the shell's own chrome is written there. */
const markup = files.map((f) => readFileSync(f, 'utf8')).join('\n')
  + readdirSync(new URL('../web', import.meta.url))
    .filter((f) => f.endsWith('.html'))
    .map((f) => readFileSync(new URL(`../web/${f}`, import.meta.url), 'utf8'))
    .join('\n');
const pairs = new Map();
for (const m of css.matchAll(/\b(table|td|th|tr|tbody|thead)\.([a-z][a-z0-9-]*)/g)) {
  pairs.set(`${m[1]}.${m[2]}`, m[2]);
}
for (const [pair, cls] of pairs) {
  /* The class as the markup would write it: `class: 'x'`, or one word
   * among several in the same string. */
  const re = new RegExp(
    `class:\\s*'[^']*\\b${cls}\\b[^']*'`
    + `|classList\\.(add|toggle|remove|contains)\\('${cls}'`
    + `|class="[^"]*\\b${cls}\\b[^"]*"`);
  check(`${pair} is a class the markup sets`, re.test(markup),
    `nothing renders with class "${cls}", so every rule naming ${pair} `
    + 'is dead and whatever it was meant to fix is still broken');
}

if (failed) {
  console.error(`\n${failed} selector problem(s)`);
  process.exit(1);
}
console.log('selectors: the rules name classes the markup actually sets');

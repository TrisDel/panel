/* A button that starts privileged work has to say it is working.
 *
 * A firewall commit validates and loads a ruleset; a resolver commit restarts
 * unbound and waits to see it answer; an interface commit runs netstart. All of
 * them take seconds. Between the click and the answer the page did nothing at
 * all, which reads as a button that did not take -- and the second click lands
 * on a machine that is already mid-change.
 *
 * ctx.button(label, run, {busy}) is the shell's answer, the same move as
 * ctx.details(). This refuses a module that hand-rolls an async click on a
 * privileged action instead of using it.
 */
import { readFileSync, readdirSync } from 'node:fs';

const dir = new URL('../modules/', import.meta.url);
let failed = 0;
const say = (ok, msg, hint) => {
  console.log((ok ? '  ok   ' : '  FAIL ') + msg + (ok || !hint ? '' : `\n         ${hint}`));
  if (!ok) failed++;
};

// The shell has to offer it before anything can use it.
const shell = readFileSync(new URL('../web/app.js', import.meta.url), 'utf8');
// The definition moved out of moduleCtx so the shell's own pages can use it
// too, so what is asserted is that ctx has it and that one function backs both.
say(/\bbutton: busyButton\b/.test(shell) && /function busyButton\(label, run/.test(shell),
  'the shell offers ctx.button, backed by one shared implementation');
say(/classList\.add\('busy'\)/.test(shell) && /finally/.test(shell),
  'it restores the button even when the work throws',
  'a button stuck busy is worse than the wait it was reporting');

const css = readFileSync(new URL('../web/app.css', import.meta.url), 'utf8');
say(/\.btn\.busy/.test(css), 'the busy state has a style');
say(/prefers-reduced-motion/.test(css), 'the spinner respects reduced motion');

// Privileged verbs are the slow ones. A module posting to one from a
// hand-rolled async click is the shape this refuses.
for (const id of readdirSync(dir, { withFileTypes: true }).filter(d => d.isDirectory()).map(d => d.name)) {
  let src;
  try {
    src = readFileSync(new URL(`${id}/ui/index.js`, dir), 'utf8');
  } catch {
    continue;
  }
  const handRolled = [...src.matchAll(/onclick: async \(\) => \{([\s\S]{0,600}?)\n\s*\},?/g)]
    .filter(m => /\/(commit|confirm|rollback|refresh|install|adopt)\b/.test(m[1]));
  say(handRolled.length === 0,
    `${id}: privileged actions go through ctx.button`,
    handRolled.length ? `${handRolled.length} hand-rolled async click(s) that post to a commit path` : '');
}

console.log(failed ? `\nbusy: ${failed} wrong` : '\nbusy: slow buttons say they are working');
process.exit(failed ? 1 : 0);

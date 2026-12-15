/* Anything that reads state.modules to decide a module is absent must wait
 * for the list first.
 *
 * `state.modules` is empty until /api/modules answers, which is after the
 * first render. Code that reads it before then does not see "no modules" --
 * it sees "not yet", and every one of these call sites reports the first as
 * though it were a fact about the machine.
 *
 * moduleView was fixed for this and carries the reasoning: "'not installed'
 * is a claim that cannot be made from an empty list." combinedView, which is
 * the OTHER way a module's interface reaches the screen, never got the same
 * fix -- so reloading on the DNS & DHCP page said both modules were not
 * installed, while navigating to it said they were. Found on a real machine
 * at 1.56.6.
 *
 * Deliberately narrow: only functions that BOTH read state.modules and emit
 * one of the absence messages. A function that reads the list to count it,
 * or to build a menu, is not making a claim that can be wrong this way.
 */
import { readFileSync } from 'node:fs';

const src = readFileSync(new URL('../web/app.js', import.meta.url), 'utf8');
let failed = 0;
const check = (what, ok, why) => {
  if (ok) { console.log(`  ok   ${what}`); return; }
  console.error(`  FAIL ${what}`);
  if (why) console.error(`         ${why}`);
  failed++;
};

/* Split into functions by their declaration lines. Crude, and enough: the
 * panel writes one `async function name(` per line at the top level. */
const bounds = [];
const re = /^(?:async\s+)?function\s+([A-Za-z0-9_]+)\s*\(/gm;
for (let m; (m = re.exec(src)) !== null;) bounds.push({ name: m[1], at: m.index });
bounds.push({ name: null, at: src.length });

let examined = 0;
for (let i = 0; i < bounds.length - 1; i++) {
  const body = src.slice(bounds[i].at, bounds[i + 1].at);
  const claimsAbsent = /module is not installed|No module named/.test(body);
  const readsList = /state\.modules/.test(body);
  if (!claimsAbsent || !readsList) continue;
  examined++;
  check(`${bounds[i].name} waits for the module list before saying a module is absent`,
    /await\s+modulesReady\(\)/.test(body),
    'on a cold load state.modules is still empty, so this reports "not '
    + 'installed" for a module that is installed and running');
}

/* The check has to have looked at something. A refactor that renames the
 * message, or splits these into arrow functions this regex does not see,
 * would otherwise leave it passing while examining nothing -- which is the
 * failure mode three separate checks in this project have already had. */
check('there were call sites to examine', examined >= 2,
  `found ${examined}; expected at least moduleView and combinedView`);

if (failed) {
  console.error(`\n${failed} problem(s)`);
  process.exit(1);
}
console.log('modules: nothing calls a module absent before the list arrives');

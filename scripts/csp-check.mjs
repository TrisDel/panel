/* Nothing may rely on an inline style attribute.
 *
 * The panel serves "style-src 'self'" with no unsafe-inline, so a style
 * attribute is dropped by the browser without a word to anybody: the markup
 * looks right in the source and does nothing on the page. Every gauge on the
 * front page drew full width whatever its number was, because the width was
 * computed correctly and then discarded.
 *
 * Assigning through element.style is a script writing to the CSSOM, which the
 * same policy allows. So el() routes style there, and this holds it to that --
 * and holds the policy to being the strict one, since relaxing it would hide
 * the problem rather than fix it.
 */
import { existsSync, readFileSync, readdirSync } from 'node:fs';

/* Every module that ships a page, read from the tree rather than listed.
 *
 * This used to name net, pf, sys, unbound and dhcp. Those were the OpenBSD
 * modules, removed at 0.98.0, and a hard-coded list is also how a new module's
 * page would go unchecked. */
const moduleIds = readdirSync(new URL('../modules/', import.meta.url), { withFileTypes: true })
  .filter((d) => d.isDirectory() && existsSync(new URL(`../modules/${d.name}/ui/index.js`, import.meta.url)))
  .map((d) => d.name);


let failed = 0;
const check = (name, ok, hint) => {
  console.log((ok ? '  ok   ' : '  FAIL ') + name + (ok || !hint ? '' : `\n         ${hint}`));
  if (!ok) failed++;
};

const mw = readFileSync(new URL('../internal/httpx/middleware.go', import.meta.url), 'utf8');
check('the policy still forbids inline style', /"style-src 'self'"/.test(mw) && !/unsafe-inline/.test(mw),
  'relaxing the policy would hide this class of bug rather than fix it');

const js = readFileSync(new URL('../web/app.js', import.meta.url), 'utf8');
const elFn = (js.match(/function el\(tag, props[\s\S]*?\n\}/) || [''])[0];
check('el() has a style branch', /k === 'style'/.test(elFn));
check('el() writes style through the CSSOM', /style\.setProperty/.test(elFn),
  'setAttribute("style", ...) produces markup the browser discards');
check('el() does not set style as an attribute',
  !/setAttribute\(k[^)]*\)[\s\S]{0,40}style/.test(elFn) && /k === 'style'/.test(elFn));

// setAttribute('style', ...) anywhere is the same trap outside el().
for (const [file, src] of [
  ['web/app.js', js],
  ...moduleIds.map((id) => [
    `modules/${id}/ui/index.js`,
    readFileSync(new URL(`../modules/${id}/ui/index.js`, import.meta.url), 'utf8'),
  ]),
]) {
  check(`${file} sets no style attribute directly`,
    !/setAttribute\(\s*['"]style['"]/.test(src),
    'the browser will drop it under this policy');
}

console.log(failed ? `\ncsp: ${failed} wrong` : '\ncsp: styles are set where the policy allows');
process.exit(failed ? 1 : 0);

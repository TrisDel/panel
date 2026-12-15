// Every class the stylesheet styles is one the markup can set (1.145.9;
// HANDOVER, open item 10).
//
// Thirty-nine classes in web/app.css were set by nothing -- a topology
// drawing, a "not built yet" card, the rolling numbers, the old rule and
// settings lists -- 132 rules and 30 comments, 420 lines, for pages long
// since rebuilt. selector-check.mjs is deliberately narrow because a first
// attempt at this "produced a dozen false positives, because the markup
// builds class names in ways a regex does not see". So this is generous
// about what counts as set, and strict that something must:
//
// - the class appears as a whole word anywhere in the page code (web/,
//   the modules' ui/) or in Go outside tests (pages the server renders);
// - or it is a prefix the page code builds names from, followed by the
//   rest: 'hhavatar c-' + colour sets c-blue. A one-letter prefix counts
//   only before digits ('wifisignal s' + bars, s1-s4), so "s" + anything
//   cannot hide a dead .settingx.
import { readFileSync, readdirSync, statSync } from 'node:fs';
import { join } from 'node:path';

const root = new URL('..', import.meta.url).pathname;
const css = readFileSync(join(root, 'web/app.css'), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '');
const classes = new Set();
for (const m of css.matchAll(/([^{}]+)\{/g)) {
  if (m[1].trim().startsWith('@')) continue;
  for (const c of m[1].matchAll(/\.([a-zA-Z_][a-zA-Z0-9_-]*)/g)) classes.add(c[1]);
}

const files = (dir, test) => {
  const out = [];
  (function walk(d) {
    for (const n of readdirSync(d)) {
      const p = join(d, n);
      if (statSync(p).isDirectory()) walk(p);
      else if (test(n)) out.push(p);
    }
  })(join(root, dir));
  return out;
};
const page = [...files('web', (n) => /\.(js|html)$/.test(n)), ...files('modules', (n) => /\.(js|html)$/.test(n))]
  .map((p) => readFileSync(p, 'utf8')).join('\n');
const server = [...files('internal', (n) => n.endsWith('.go') && !n.endsWith('_test.go')),
  ...files('cmd', (n) => n.endsWith('.go') && !n.endsWith('_test.go'))].map((p) => readFileSync(p, 'utf8')).join('\n');

const words = new Set((page + '\n' + server).match(/[A-Za-z_][A-Za-z0-9_-]*/g));
const prefixes = new Set();
for (const m of page.matchAll(/['"`]([a-z][a-z0-9_ -]*)['"`]\s*\+/g)) prefixes.add(m[1].split(' ').pop());
for (const m of page.matchAll(/([a-z][a-z0-9_-]*)\$\{/g)) prefixes.add(m[1]);
const built = (c) => [...prefixes].find((p) => p && c.startsWith(p) && c !== p &&
  (p.length >= 2 || /^[0-9]+$/.test(c.slice(p.length))));

const unset = [...classes].filter((c) => !words.has(c) && !built(c)).sort();
let failed = 0;
const say = (ok, what, detail) => {
  console.log((ok ? '  ok   ' : '  FAIL ') + what + (ok || !detail ? '' : ': ' + detail));
  if (!ok) failed++;
};
say(classes.size > 400, `the stylesheet's classes were found (${classes.size})`);
say(!unset.length, 'every class the stylesheet styles is one the markup can set', unset.map((c) => '.' + c).join(' '));
console.log(failed ? `\ncss classes: ${failed} wrong` : '\ncss classes: no rule styles a class nothing sets');
process.exit(failed ? 1 : 0);

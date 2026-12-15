/* Throughput is quoted in bits per second.
 *
 * The counters are bytes, and every figure derived from them was shown that
 * way: "6.9K/s" for what a person and every other tool on the machine calls
 * 55 Mb/s. A line is sold as 100 Mb, an interface negotiates 1000baseT, and
 * ifconfig, systat and every speed test agree. A panel that alone reports an
 * eighth of that is not being precise; it is wrong in a unit nobody asked for.
 *
 * Amounts transferred are a different question and stay in bytes: somebody
 * downloads a 700 MB file at 40 Mb/s and both halves are conventional. So this
 * checks the per-second figures only, and checks that bytes() was left alone.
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

const app = readFileSync(new URL('../web/app.js', import.meta.url), 'utf8');

// The formatter exists and is handed to modules.
check('the shell offers a rate formatter',
  /const rate = \(bytesPerSecond\)/.test(app) && /fmt: \{[^}]*\brate\b/.test(app),
  'modules can only use what ctx.fmt carries');

check('it multiplies bytes into bits',
  /bytesPerSecond \* 8/.test(app),
  'the counters are bytes; the convention is bits');

check('it counts in thousands, not 1024s',
  /Math\.abs\(n\) >= 1000/.test(app.slice(app.indexOf('const rate ='), app.indexOf('const duration ='))),
  'bits per second have always been decimal, which is why a 1 Gb link moves 125 MB/s');

check('bytes() still counts in 1024s',
  /Math\.abs\(n\) >= 1024/.test(app.slice(app.indexOf('const bytes ='), app.indexOf('const rate ='))),
  'a file really is 1024 bytes to the kilobyte; only the rate changed');

/* No module still builds a bandwidth figure out of bytes().
 *
 * Matched on the shape that produced the bug -- a byte figure with a per-second
 * suffix stuck on it -- rather than on the names of the two places it was
 * found, because the next one will be called something else. */
for (const id of moduleIds) {
  const src = readFileSync(new URL(`../modules/${id}/ui/index.js`, import.meta.url), 'utf8');
  const offenders = [...src.matchAll(/fmt\.bytes\([^)]*\)\s*\+\s*'([^']*\/s)/g)].map((m) => m[0]);
  check(`${id}: no bandwidth is shown in bytes per second`,
    offenders.length === 0,
    offenders.join('  |  ') + ' -- use fmt.rate, which carries its own unit');
}

console.log(failed
  ? `\nrate units: ${failed} wrong`
  : '\nrate units: throughput is in bits per second, amounts are in bytes');
process.exit(failed ? 1 : 0);

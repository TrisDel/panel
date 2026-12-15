/* Files copied between modules stay identical.
 *
 * modules/dns-linux/ui/settings.js and modules/dhcp-linux/ui/settings.js
 * are the same editor. Both pages edit one dnsmasq configuration through
 * one set of broker verbs, and the drawer preserves the fields it does not
 * show -- so editing the pool on the DHCP page must not drop the upstream
 * resolvers set on the DNS page, and that only holds while the two copies
 * agree.
 *
 * A copy rather than an import, deliberately. A page importing
 * /modules/dns/ui/settings.js would work -- the asset handler serves any
 * file under a module's ui directory -- but it makes the DHCP page fail
 * when the DNS module is not installed, and modules are meant to stand
 * alone. The cost of that choice is drift, which is what this prevents.
 */
import { readFileSync } from 'node:fs';

const root = new URL('../', import.meta.url);
let failed = 0;

/* Each group is a set of paths that must match byte for byte. */
const groups = [
  ['modules/dns-linux/ui/settings.js', 'modules/dhcp-linux/ui/settings.js'],
];

for (const group of groups) {
  const bodies = group.map((p) => {
    try {
      return readFileSync(new URL(p, root), 'utf8');
    } catch (err) {
      console.error(`  FAIL ${p} cannot be read: ${err.message}`);
      failed++;
      return null;
    }
  });
  if (bodies.some((b) => b === null)) continue;

  const [first, ...rest] = bodies;
  const differs = rest.findIndex((b) => b !== first);
  if (differs >= 0) {
    console.error(`  FAIL ${group[0]} and ${group[differs + 1]} have drifted`);
    console.error('         they are one editor writing one file; copy whichever is right over the other');
    failed++;
  } else {
    console.log(`  ok   ${group.join(' and ')} agree`);
  }
}

console.log(failed
  ? `\n${failed} failure(s)`
  : '\nshared files: copies of one file are still one file');
process.exit(failed ? 1 : 0);

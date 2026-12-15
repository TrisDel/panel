/* The permission matcher exists twice: once in internal/rbac for enforcement,
 * once in web/app.js so the UI can hide controls the server would refuse. They
 * have to agree, or a button appears that always fails. This checks them
 * against the same table used by internal/rbac/rbac_test.go.
 */
import { readFileSync } from 'node:fs';

const src = readFileSync(new URL('../web/app.js', import.meta.url), 'utf8');
const body = src.match(/function matchGrant\(grant, perm\) \{[\s\S]*?\n\}/);
if (!body) { console.error('could not find matchGrant in web/app.js'); process.exit(1); }
const matchGrant = new Function(`${body[0]}; return matchGrant;`)();

const cases = [
  ['**', 'core.user.read', true],
  ['**', 'smtpd.vuser.create', true],
  ['core.**', 'core.user.read', true],
  ['core.**', 'smtpd.vuser.create', false],
  ['core.**', 'core', false],
  ['core.user.read', 'core.user.read', true],
  ['core.user.read', 'core.user.write', false],
  ['core.*.read', 'core.user.read', true],
  ['core.*.read', 'core.user.detail.read', false],
  ['core.*.read', 'core.read', false],
  ['smtpd.vuser.*', 'smtpd.vuser.create', true],
  ['smtpd.vuser.*', 'smtpd.vuser', false],
  ['smtpd.vuser', 'smtpd.vuser.create', false],
  ['', 'core.user.read', false],
  ['core.user.read', '', false],
];

let bad = 0;
for (const [grant, perm, want] of cases) {
  const got = matchGrant(grant, perm);
  if (got !== want) { console.error(`  FAIL matchGrant(${JSON.stringify(grant)}, ${JSON.stringify(perm)}) = ${got}, want ${want}`); bad++; }
}
console.log(bad ? `grant parity: ${bad} mismatch(es)` : `grant parity: ${cases.length} cases agree with internal/rbac`);
process.exit(bad ? 1 : 0);

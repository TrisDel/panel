/* Every subject the confirm band polls can also be answered.
 *
 * The band in web/app.js is driven by PENDING_SUBJECTS. For each id in it
 * the shell polls `/api/m/<id>/pending`, and its two buttons post to
 * `/api/m/<id>/confirm` and `/api/m/<id>/rollback`.
 *
 * Three modules shipped with `/pending` and neither of the others. The
 * failure is worse than it sounds and worse than it looks: the band
 * appears, counts down to a number it can never refresh, and both buttons
 * 404 silently. Meanwhile the commit has happened -- the model is only
 * written on confirm, so the page goes on reporting that nothing is
 * configured while the change is live on the machine.
 *
 * Nobody noticed because the firewall, the one subject that had all three,
 * is also the one that gets exercised. A subject is added to
 * PENDING_SUBJECTS in one file and served in another, and nothing joined
 * the two until this.
 *
 * The reverse -- a module that commits but is not a subject -- is checked
 * too, with one exception. The DHCP module commits to `dns.conf`, because
 * it and the DNS module edit one dnsmasq configuration between them; the
 * `dns` subject is what covers both, and a `dhcp` entry would poll a
 * second band for the same pending change.
 */
import { readFileSync, readdirSync, existsSync } from 'node:fs';

const root = new URL('../', import.meta.url);
let failed = 0;

const app = readFileSync(new URL('web/app.js', root), 'utf8');
const block = app.match(/const PENDING_SUBJECTS = \{([\s\S]*?)\n\};/);
if (!block) {
  console.error('  FAIL PENDING_SUBJECTS could not be found in web/app.js');
  process.exit(1);
}

/* The keys, ignoring comments -- the block is more comment than code and a
 * naive match picks words out of the prose. */
const ids = [...block[1].matchAll(/^\s*([a-z][a-z0-9]*)\s*:/gm)].map((m) => m[1]);
if (!ids.length) {
  console.error('  FAIL no subjects parsed out of PENDING_SUBJECTS');
  process.exit(1);
}

const routes = ['GET /pending', 'POST /confirm', 'POST /rollback'];

for (const id of ids) {
  /* The module directory is not always <id>-linux, but it has been for
   * every one so far; a miss is reported rather than skipped, because a
   * subject whose module cannot be found is exactly the case this exists
   * to catch. */
  const candidates = readdirSync(new URL('cmd/', root))
    .filter((d) => d === `panel-mod-${id}-linux` || d === `panel-mod-${id}`);
  if (!candidates.length) {
    console.error(`  FAIL ${id} is in PENDING_SUBJECTS but has no module in cmd/`);
    failed++;
    continue;
  }
  const path = new URL(`cmd/${candidates[0]}/main.go`, root);
  if (!existsSync(path)) {
    console.error(`  FAIL ${candidates[0]} has no main.go`);
    failed++;
    continue;
  }
  const body = readFileSync(path, 'utf8');
  const missing = routes.filter((r) => !body.includes(`HandleFunc("${r}"`));
  if (missing.length) {
    console.error(`  FAIL ${id} is in PENDING_SUBJECTS but serves no ${missing.join(', ')}`);
    console.error('         the band would appear, freeze, and both buttons would 404');
    failed++;
  } else {
    console.log(`  ok   ${id} answers pending, confirm and rollback`);
  }
}

/* And the reverse: a module that can start a pending change but has no
 * subject would leave somebody with a countdown running and no band
 * anywhere to answer it -- the same fault seen from the other side.
 */
const sharesDNSSubject = new Set(['dhcp']);
for (const dir of readdirSync(new URL('cmd/', root))) {
  const m = dir.match(/^panel-mod-([a-z0-9]+)(?:-linux)?$/);
  if (!m) continue;
  const id = m[1];
  if (ids.includes(id) || sharesDNSSubject.has(id)) continue;
  const path = new URL(`cmd/${dir}/main.go`, root);
  if (!existsSync(path)) continue;
  if (readFileSync(path, 'utf8').includes('.commit"')) {
    console.error(`  FAIL ${id} commits but is not in PENDING_SUBJECTS`);
    console.error('         a change would be pending with no band to confirm it');
    failed++;
  }
}

/* A disabled module is not asked (1.92.6). Its daemon is stopped and the
 * tier answers 409 module_not_enabled, so on the Pi, with the VPN off, the
 * band asked every five seconds and filled the log with 409s for as long
 * as the module stayed off. The poll has to consult the module list. */
const poll = app.match(/async function pollPendingBand\(\) \{([\s\S]*?)\n\}/);
if (!poll || !/moduleOn\(/.test(poll[1])) {
  console.error('  FAIL pollPendingBand asks every subject, including disabled modules');
  console.error('         each disabled one answers 409 on every poll');
  failed++;
} else {
  console.log('  ok   the band does not poll a disabled module');
}

console.log(failed
  ? `\n${failed} failure(s)`
  : '\npending band: every subject it polls can also be answered');
process.exit(failed ? 1 : 0);

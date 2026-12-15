/* The service file starts the panel the way the rest of the tree expects.
 *
 * etc/panel.service starts the master with its configuration and runs the
 * two boot checks. Forgetting one is silent: the panel starts fine and an
 * unconfirmed upgrade or restore is simply never undone, which is a fault
 * that only appears on the day it matters. (Until 1.145.10 this also held
 * Alpine's OpenRC script to the same facts, so the two could not drift.)
 *
 * This checks facts, not wording. A unit file that fails to mention
 * `restore boot-check` is the fault this exists for.
 */
import { readFileSync, existsSync } from 'fs';

const unit = readFileSync(new URL('../etc/panel.service', import.meta.url), 'utf8');
const release = readFileSync(new URL('./release.sh', import.meta.url), 'utf8');

let failed = 0;
const check = (what, ok, why) => {
  if (ok) {
    console.log(`  ok   ${what}`);
  } else {
    console.error(`  FAIL ${what}`);
    if (why) console.error(`         ${why}`);
    failed++;
  }
};

check('it starts the master where the installer puts it',
  unit.includes('/usr/local/sbin/panel-masterd'),
  'it starts something else, so the machine runs different code');

check('it passes the configuration file the installer writes',
  unit.includes('/etc/panel/panel.conf'),
  'a unit reading a different panel.conf is a machine configured twice');

/* The boot checks, which are the whole reason an unconfirmed upgrade or
 * restore is ever undone. 1.72.2 found the restore one missing from the
 * INSTALLED init script for two releases; nothing noticed, because a panel
 * with no boot check starts perfectly. */
for (const verb of ['upgrade boot-check', 'restore boot-check']) {
  check(`it runs \`${verb}\``, unit.includes(verb),
    'without it an unconfirmed change is kept for ever, and the machine ' +
    'looks healthy while it happens');
}

check('the unit does not restart a crash loop for ever',
  /StartLimitBurst\s*=/.test(unit),
  'the thing that undoes a bad upgrade runs at BOOT, so a unit that ' +
  'restarts the panel indefinitely never reaches it');

/* systemd ignores these in [Service] with a warning, so the limit would
 * silently not apply -- exactly the fault above, wearing a correct-looking
 * configuration. systemd-analyze says so; this keeps it said. */
const unitSection = unit.split(/^\[Service\]/m)[0];
check('the restart limits are in [Unit], where systemd reads them',
  /StartLimitIntervalSec\s*=/.test(unitSection) && /StartLimitBurst\s*=/.test(unitSection),
  'systemd ignores StartLimit* in [Service] and only warns');

/* Memory (1.188.0): a soft ceiling, never a hard one. Upgrades run apt in
 * this unit, and a MemoryMax kills a process that crosses it -- apt killed
 * halfway leaves packages half installed. */
check('memory is held back softly (MemoryHigh), never with a hard MemoryMax',
  /^MemoryHigh\s*=/m.test(unit) && !/^Memory(Max|Limit)\s*=/m.test(unit),
  'MemoryMax or MemoryLimit kills; an upgrade killed halfway leaves the machine half upgraded');

check('the release ships it',
  existsSync(new URL('../etc/panel.service', import.meta.url)) &&
  release.includes('cp etc/panel.service "$STAGE/etc/panel.service"'),
  'the installer installs etc/panel.service from the release');

console.log(failed
  ? `\n${failed} failure(s)`
  : '\nservice: the unit starts the panel and runs both boot checks');
process.exit(failed ? 1 : 0);

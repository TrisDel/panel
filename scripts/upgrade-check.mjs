/* The rollback button must not say the opposite of what it does.
 *
 * Rolling back SWAPS: the files on disk become the older version and what
 * was running is saved as the one to come forward to. So between a
 * rollback and the restart that completes it, `previous` equals the
 * running version -- and the button would swap them back, undoing the
 * rollback rather than performing one.
 *
 * Labelled "Roll back to 1.65.1" while running 1.65.1, that reads as a
 * no-op and does the opposite. Seen on a real machine mid-rollback, which
 * is the one state where somebody is most likely to press it by mistake.
 *
 * Checked here because the three fields are easy to reason about wrongly:
 * "previous equals running" looks like an idle state and is in fact the
 * middle of an operation.
 */
import { isUndoingRollback } from '../web/upgrade.js';

let failed = 0;
const check = (what, ok, detail) => {
  if (ok) { console.log(`  ok   ${what}`); return; }
  console.error(`  FAIL ${what}`);
  if (detail) console.error(`         ${detail}`);
  failed++;
};

check('mid-rollback, the button undoes rather than rolls back',
  isUndoingRollback({ version: '1.65.1', installed: '1.65.0', previous: '1.65.1' }));

check('a settled machine offers a real rollback',
  !isUndoingRollback({ version: '1.65.1', installed: '1.65.1', previous: '1.64.1' }));

check('a pending upgrade not yet restarted is not an undo',
  !isUndoingRollback({ version: '1.65.0', installed: '1.66.0', previous: '1.64.1' }),
  'files newer than the process is an upgrade awaiting restart, and the '
  + 'saved copy is older than both');

check('nothing on disk reported means no claim either way',
  !isUndoingRollback({ version: '1.65.1', previous: '1.65.1' }));

check('no state at all does not throw', !isUndoingRollback(null));

check('a machine with nothing saved is not undoing',
  !isUndoingRollback({ version: '1.65.1', installed: '1.65.0' }));

if (failed) {
  console.error(`\n${failed} problem(s)`);
  process.exit(1);
}
console.log('upgrade: the rollback button says what it does');

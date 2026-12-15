/* An open tab must find out when it is running code older than the server.
 *
 * The panel is a page people leave open. Module code is fetched once when the
 * tab starts and lives as long as the tab does; the version badge comes from
 * the server and is current. After an upgrade that pairs the new number with
 * the old code, which does not read as a stale page -- it reads as a feature
 * that half works, and the missing half is whatever the upgrade added. A whole
 * round went into diagnosing one instance of it.
 *
 * Checked here because none of it is reachable from Go and ui-smoke asserts
 * only that mount() runs.
 */
import { readFileSync } from 'node:fs';

let failed = 0;
const check = (name, ok, hint) => {
  console.log((ok ? '  ok   ' : '  FAIL ') + name + (ok || !hint ? '' : `\n         ${hint}`));
  if (!ok) failed++;
};

const app = readFileSync(new URL('../web/app.js', import.meta.url), 'utf8');

check('the version the page loaded with is remembered',
  /let loadedVersion = null;/.test(app),
  'without it there is nothing to compare the server against');

check('it is set once and not overwritten',
  /if \(loadedVersion === null\) loadedVersion = out\.server\.version;/.test(app),
  'updating it on every poll makes the comparison always true and the notice never fire');

check('a difference raises the notice',
  /else if \(out\.server\.version !== loadedVersion\) showUpgradeNotice/.test(app));

check('the notice is not dismissible',
  !/dismiss|Dismiss|Later|Not now/.test(app.slice(app.indexOf('function showUpgradeNotice'), app.indexOf('function showUpgradeNotice') + 900)),
  'dismissing leaves somebody on old code with nothing saying so, which is the state this ends');

check('the page does not reload itself',
  !/(^|[^.\w])location\.reload\(\)\s*;?\s*\n(?![\s\S]{0,40}onclick)/.test(
    app.replace(/onclick: \(\) => location\.reload\(\)/g, 'ONCLICK_RELOAD')),
  'somebody may be mid-ruleset or watching a rollback count down; reloading under them is worse');

check('reloading is offered',
  /onclick: \(\) => location\.reload\(\)/.test(app));

// It has to say both numbers, or "may be out of date" is a shrug.
const body = app.slice(app.indexOf('function showUpgradeNotice'), app.indexOf('function showUpgradeNotice') + 900);
check('it names the version running and the version available',
  /\$\{to\}/.test(body) && /\$\{loadedVersion\}/.test(body),
  'a notice that does not say which is which cannot be acted on or believed');

console.log(failed
  ? `\nupgrade notice: ${failed} wrong`
  : '\nupgrade notice: an open tab is told when it has fallen behind the server');
process.exit(failed ? 1 : 0);

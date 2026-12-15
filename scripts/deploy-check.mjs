/* Everything in the tree is actually shipped.
 *
 * scripts/release.sh builds the Makefile's binaries and copies the pages
 * and manifests in SHARE_ITEMS. Both are hand-written lists, and a module
 * added to the tree without being added to them ships partially or not at
 * all. (The list was the Alpine dev deploy script's until 1.145.10, with a
 * CMDS of its own; both checked here then.)
 *
 * This has happened twice. At 0.93.1 the script shipped three of five
 * binaries, so `rc-service panel start` failed with "panel-masterd does not
 * exist" on a machine that had just deployed successfully. At 1.0.0 the
 * firewall module was added and left out of SHARE_ITEMS, so four deploys
 * shipped its binaries and left the old page: the version badge read 1.0.2
 * while the page behaved like 1.0.0, which is worse than an outright
 * failure because nothing looks wrong.
 *
 * Both were a list that fell out of step with the directory beside it, and
 * neither was caught by anything until somebody noticed a stale page. So
 * the directory is the source of truth here and the lists are checked
 * against it.
 */
import { readFileSync, readdirSync, existsSync } from 'node:fs';

const root = new URL('../', import.meta.url);
const release = readFileSync(new URL('scripts/release.sh', root), 'utf8');
const makefile = readFileSync(new URL('Makefile', root), 'utf8');

let failed = 0;
function check(what, ok, hint) {
  if (ok) {
    console.log(`  ok   ${what}`);
    return;
  }
  console.error(`  FAIL ${what}`);
  if (hint) console.error(`         ${hint}`);
  failed++;
}

/* Every cmd/panel-mod-*-linux is a module daemon, and every one of them has
 * to be built and shipped. cmd/ is the list; the Makefile and the release
 * script are the copies that drift. */
const daemons = readdirSync(new URL('cmd', root))
  .filter((d) => /^panel-mod-.*-linux$/.test(d));

check('there is at least one module daemon', daemons.length > 0);

const modulesLine = (makefile.match(/^MODULES\s*=\s*(.*)$/m) || [, ''])[1];
for (const d of daemons) {
  check(`the Makefile builds ${d}`, modulesLine.includes(d),
    `add it to MODULES, or "make all" produces a panel without it`);
}

/* Every modules/<id>-linux/ui is a page, and needs both its bundle and its
 * manifest in SHARE_ITEMS or the frontend never updates on an upgrade. */
const shareItems = (release.match(/^SHARE_ITEMS="([\s\S]*?)"/m) || [, ''])[1];
const pages = readdirSync(new URL('modules', root))
  .filter((d) => existsSync(new URL(`modules/${d}/ui/index.js`, root)));

check('there is at least one module page', pages.length > 0);

for (const dir of pages) {
  const id = dir.replace(/-linux$/, '');
  check(`the release ships the ${id} page`,
    shareItems.includes(`modules/${dir}/ui:modules/${id}/ui`),
    `add "modules/${dir}/ui:modules/${id}/ui" to SHARE_ITEMS`);
  check(`the release ships the ${id} manifest`,
    shareItems.includes(`etc/module-${id}.json:modules/${id}/module.json`),
    `add "etc/module-${id}.json:modules/${id}/module.json" to SHARE_ITEMS`);
  check(`etc/module-${id}.json exists`,
    existsSync(new URL(`etc/module-${id}.json`, root)),
    `the release cannot ship it`);
}

/* Every manifest ships, page or not (1.96.0). Router is a group with no
 * page of its own, so the loop above never asked about it -- and a
 * machine without its manifest has DNS and DHCP pointing at a group that
 * is not installed, which leaves them out altogether. */
for (const f of readdirSync(new URL('etc', root))) {
  const m = f.match(/^module-(.*)\.json$/);
  if (!m) continue;
  check(`the release ships the ${m[1]} manifest, page or not`,
    shareItems.includes(`etc/${f}:modules/${m[1]}/module.json`),
    `add "etc/${f}:modules/${m[1]}/module.json" to SHARE_ITEMS`);
}

/* A manifest naming a page that is not there is the same fault the other
 * way round: the module loads, the nav entry appears, and the page 404s. */
for (const f of readdirSync(new URL('etc', root))) {
  const m = f.match(/^module-(.*)\.json$/);
  if (!m) continue;
  const id = m[1];
  const manifest = JSON.parse(
    readFileSync(new URL(`etc/${f}`, root), 'utf8'));
  if (!manifest.ui) continue;
  check(`the ${id} manifest's page exists in the tree`,
    existsSync(new URL(`modules/${id}-linux/ui/${manifest.ui}`, root)),
    `it declares "ui": "${manifest.ui}" and nothing provides it`);
}

console.log(failed
  ? `\n${failed} failure(s)`
  : '\nrelease: every module in the tree is built and shipped');
process.exit(failed ? 1 : 0);

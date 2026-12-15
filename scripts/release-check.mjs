/* A release contains everything a working panel needs.
 *
 * This exists because the first one did not. The build read a Makefile
 * variable named CMDS, which does not exist -- BINARIES does -- so awk
 * matched nothing and the four core daemons were never compiled. The
 * result looked complete: six binaries, six modules, every file where the
 * installer put it. It was a panel with no supervisor, no broker and no
 * web tier.
 *
 * Nothing would have caught that. `make check` builds from the Makefile
 * and passes; the release script builds from its own reading of the
 * Makefile and shipped. Two files disagreeing again, and the fix is the
 * same as every other time: read both and compare.
 */
import { readFileSync, existsSync, readdirSync } from 'node:fs';

const root = new URL('../', import.meta.url);
let failed = 0;

const makefile = readFileSync(new URL('Makefile', root), 'utf8');
const varOf = (name) => {
  const m = makefile.match(new RegExp(`^${name}\\s*=\\s*(.*)$`, 'm'));
  return m ? m[1].trim().split(/\s+/).filter(Boolean) : [];
};

const binaries = varOf('BINARIES');
const modules = varOf('MODULES');
if (!binaries.length || !modules.length) {
  console.error('  FAIL BINARIES and MODULES could not be read from the Makefile');
  process.exit(1);
}

/* The release script must read the same names. Checking that it names the
 * right *variables* rather than that it produces the right files, because
 * the files only exist after a build and this has to fail before one. */
const release = readFileSync(new URL('scripts/release.sh', root), 'utf8');
for (const name of ['BINARIES', 'MODULES']) {
  if (!new RegExp(`/\\^${name}/`).test(release)) {
    console.error(`  FAIL scripts/release.sh does not read ${name} from the Makefile`);
    console.error('         a variable that does not match builds nothing, silently');
    failed++;
  }
}

/* Every command the Makefile names has a directory to build from. A
 * typo here is a binary that never exists and an error nobody reads,
 * because the build loop prints each name before compiling it. */
for (const cmd of [...binaries, ...modules]) {
  if (!existsSync(new URL(`cmd/${cmd}`, root))) {
    console.error(`  FAIL ${cmd} is in the Makefile but cmd/${cmd} does not exist`);
    failed++;
  }
}

/* The installer has to place every binary, the share tree, the service
 * script and the rotation rule. Named individually because "it copies a
 * directory" is exactly how the four core daemons went missing without
 * anybody noticing.
 */
const installerPieces = [
  ['the binaries', /bin\/\*/],
  ['the share tree', /share\/\./],
  ['the service file', /systemd\/system\/panel\.service/],
  ['log rotation', /logrotate\.d\/panel/],
  ['the _panel account', /adduser/],
];
for (const [what, pattern] of installerPieces) {
  if (!pattern.test(release)) {
    console.error(`  FAIL the installer does not place ${what}`);
    failed++;
  }
}

/* And it must refuse rather than install half of itself.
 *
 * `install -o _panel` fails outright when the account is missing, and it
 * fails partway: binaries copied, directories half made, no service. A
 * refusal before anything is touched is a far better outcome than an
 * installation somebody has to unpick by hand.
 */
/* Matched as a BLOCK, not by how close two strings happen to be.
 *
 * This was /id _panel[\s\S]{0,400}exit 1/ -- a character-distance window,
 * which failed at 1.74.1 because the comment above the guard grew. The
 * guard was still there and still correct; the check was measuring the
 * wrong thing and would have been "fixed" by shortening a comment.
 *
 * What it should assert is that a failed `id _panel` leads to `exit 1`
 * inside the same `if`, which is what the refusal actually is. */
const refusal = /if ! id _panel[^\n]*\n(?:(?!^fi$)[\s\S])*?\n\texit 1\n/m;
if (!refusal.test(release)) {
  console.error('  FAIL the installer does not stop when the _panel account is missing');
  console.error('         it would fail partway and leave a half-installed tree');
  failed++;
}

/* The release's file list is there to be read: deploy-check.mjs holds it to
 * the modules in the tree. It was read from the Alpine dev deploy script
 * until 1.145.10, and this checked that the reading was there. */
if (!/^SHARE_ITEMS="\n[\s\S]*?\n"$/m.test(release)) {
  console.error('  FAIL scripts/release.sh has no SHARE_ITEMS list');
  console.error('         the pages and manifests are copied from it');
  failed++;
}

if (!failed) {
  console.log(`  ok   ${binaries.length} binaries and ${modules.length} modules, all present`);
  console.log('  ok   the installer places each of them');
}
console.log(failed
  ? `\n${failed} failure(s)`
  : '\nrelease: what is built is what a working panel needs');
process.exit(failed ? 1 : 0);

/* Every daemon applies the sandbox, and applies it in the right place.
 *
 * Two failures this catches, both of which happened while it was being
 * written:
 *
 *   - applySandbox defined and never called. Go says nothing about an
 *     unused function, and the daemon runs perfectly well unsandboxed --
 *     so the only symptom is a security measure that is not there.
 *
 *   - applySandbox called before the listener exists. unveil's discipline
 *     is open-then-restrict; the other way round, the daemon cannot
 *     create its own socket, because the directory was not granted when
 *     the socket did not yet exist. That one at least fails loudly.
 */
import { readFileSync, readdirSync, existsSync } from 'node:fs';

const root = new URL('../', import.meta.url);
let failed = 0;

const daemons = readdirSync(new URL('cmd/', root))
  .filter((d) => d.startsWith('panel-'))
  .filter((d) => existsSync(new URL(`cmd/${d}/main.go`, root)));

for (const d of daemons) {
  const src = readFileSync(new URL(`cmd/${d}/main.go`, root), 'utf8');

  /* panelctl is a command-line tool, not a daemon: it runs, does one
   * thing and exits, with no socket and no long life to protect. */
  if (d === 'panelctl') continue;

  const defines = /func applySandbox\(/.test(src);
  /* Every mention of applySandbox except its own definition.
   *
   * Two earlier versions of this were too clever and both were wrong. One
   * matched only `\n\tapplySandbox(`, missing `if err := applySandbox(...)`
   * -- the form the api and the broker use -- and reported two correctly
   * sandboxed daemons as unsandboxed. The next used `[^c]applySandbox\(`
   * to exclude `func applySandbox(`, which excludes nothing: the
   * character before is a space, not a c.
   *
   * So: find them all, drop the definition, and anything left is a call.
   * Plain enough to be obviously right, which a check has to be.
   */
  const mentions = [...src.matchAll(/applySandbox\(/g)].map((m) => m.index);
  const defAt = src.search(/func applySandbox\(/);
  const callSites = mentions.filter((i) => i !== defAt + 'func '.length);
  const calls = callSites.length > 0;

  /* The broker and the api sandbox themselves inline rather than in a
   * named function -- they build their path lists from configuration and
   * from every verb's Needs, which is more than a helper's worth of
   * work. UnveilBlock is the thing that must be there. */
  /* The master is the exception, and a named one.
   *
   * It forks every other daemon and a child cannot hold a capability its
   * parent dropped, so the master keeps the union of what its children
   * need. It applies no Landlock ruleset: it execs from one directory,
   * opens sockets in another and reads a config from a third, and a
   * ruleset that got any of those wrong would take the whole panel down
   * rather than one page. The children restrict themselves, which is
   * where the knowledge is.
   *
   * So it must still drop capabilities -- that is the part it can do --
   * and this checks for that instead.
   */
  /* The installer is the second named exception (1.104.0; decision 54):
   * it exists to do what a confined process cannot -- run a package's
   * scripts, replace the panel's programs -- so it applies nothing. What
   * it must do instead is say so when it starts, which this checks. */
  if (d === 'panel-installd') {
    if (/sandbox\.UnveilBlock\(\)/.test(src) || !/not confined, by design/.test(src)) {
      console.error(`  FAIL ${d} must not be confined, and must say so when it starts`);
      failed++;
    } else {
      console.log(`  ok   ${d} (not confined, by design, and says so)`);
    }
    continue;
  }

  const blocks = d === 'panel-masterd'
    ? /sandbox\.DropTo\(/.test(src)
    : /sandbox\.UnveilBlock\(\)/.test(src);

  if (!blocks) {
    console.error(`  FAIL ${d} never calls sandbox.UnveilBlock`);
    console.error('         it would run unsandboxed, and nothing else would say so');
    failed++;
    continue;
  }

  if (defines && !calls) {
    console.error(`  FAIL ${d} defines applySandbox and never calls it`);
    console.error('         Go does not warn about an unused function; the daemon just runs unsandboxed');
    failed++;
    continue;
  }

  /* Ordering: the call has to come after the listener is bound. Both
   * appear once in these files, so comparing offsets is enough -- and a
   * daemon that grows a second listener should fail this and be looked
   * at rather than guessed about. */
  if (calls) {
    const atCall = callSites[0];
    const atListen = src.lastIndexOf('ln = got');
    if (atListen > atCall) {
      console.error(`  FAIL ${d} applies the sandbox before its listener exists`);
      console.error('         it cannot then create its own socket');
      failed++;
      continue;
    }
  }

  console.log(`  ok   ${d}`);
}

/* AND ITS MANUAL PAGE SAYS SO (1.174.3). panel-api(8) said "no sandbox is
 * implemented on Linux" for eighty releases after it was: a daemon that
 * confines itself has a page that says Landlock, and none that says it
 * is not confined. */
{
  const { readFileSync: read, existsSync: there } = await import('node:fs');
  for (const name of ['panel-api', 'panel-brokerd', 'panel-relay']) {
    const main = new URL(`../cmd/${name}/main.go`, import.meta.url);
    const page = new URL(`../man/${name}.8`, import.meta.url);
    if (!there(main) || !there(page)) { console.error(`  FAIL ${name}: no main.go or no manual page`); failed++; continue; }
    const confines = /sandbox\.(Confine|ConfineAndReexec|Apply)\b|applySandbox\(/.test(read(main, 'utf8'));
    const said = read(page, 'utf8');
    if (confines && (!/confine[sd]?( itself)? with Landlock/.test(said) || /no sandbox is implemented/.test(said))) {
      console.error(`  FAIL man/${name}.8 does not say it is confined with Landlock`);
      failed++;
    } else {
      console.log(`  ok   man/${name}.8 says how it is confined`);
    }
  }
}

console.log(failed
  ? `\n${failed} failure(s)`
  : '\nsandbox: every daemon restricts itself, after opening what it needs');
process.exit(failed ? 1 : 0);

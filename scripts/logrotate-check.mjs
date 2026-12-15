/* The logrotate config is valid, checked by logrotate.
 *
 * It is a config file the panel ships and nothing else parses, so a
 * mistake in it is invisible until a disk fills -- which is months away
 * and nowhere near the change that caused it.
 *
 * This caught a real one: a C-style comment block. logrotate takes `#`
 * only, and treated the comment as a filename -- "unexpected log
 * filename", and it skipped the dnsmasq rule entirely. A rotation rule
 * that silently does not apply is exactly the failure this file exists to
 * prevent.
 */
import { execFileSync, spawnSync } from 'node:child_process';
import { mkdtempSync, writeFileSync, readFileSync, mkdirSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const root = new URL('../', import.meta.url);
const conf = readFileSync(new URL('etc/panel.logrotate', root), 'utf8');

let logrotate;
try {
  logrotate = execFileSync('sh', ['-c', 'command -v logrotate'], { encoding: 'utf8' }).trim();
} catch {
  /* Skipped rather than passed: a check that quietly succeeds where the
   * tool is absent is a check that reports nothing and looks like a pass.
   */
  console.log('  --   logrotate is not installed; cannot verify the config');
  console.log('\nlogrotate: skipped');
  process.exit(0);
}

const dir = mkdtempSync(join(tmpdir(), 'panel-logrotate-'));
try {
  mkdirSync(join(dir, 'panel'), { recursive: true });
  const panelLog = join(dir, 'panel', 'panel.log');
  const dnsLog = join(dir, 'dnsmasq.log');
  writeFileSync(panelLog, 'line\n');
  writeFileSync(dnsLog, 'line\n');

  // Rewritten to point inside the temp tree; the rules are otherwise the
  // shipped ones.
  const local = conf
    .replace(/\/var\/log\/panel\/panel\.log/g, panelLog)
    .replace(/\/var\/log\/dnsmasq\.log/g, dnsLog);
  const confPath = join(dir, 'panel.conf');
  writeFileSync(confPath, local);

  /* Both streams. logrotate's -d output goes to stderr, which is where
   * the errors are and also where it says which files it considered --
   * reading stdout alone reports that nothing is covered, which is what
   * the first version of this check did. */
  let combined = '';
  try {
    const r = spawnSync(logrotate, ['-d', '-s', join(dir, 'state'), confPath],
      { encoding: 'utf8' });
    combined = (r.stdout || '') + (r.stderr || '');
  } catch (err) {
    console.error('  FAIL logrotate could not be run: ' + err.message);
    process.exit(1);
  }
  if (/error:/i.test(combined)) {
    console.error('  FAIL logrotate refused the config');
    for (const line of combined.split('\n').filter((l) => /error:/i.test(l))) {
      console.error('         ' + line.trim());
    }
    process.exit(1);
  }

  /* panel.log has to be *covered*. A rule logrotate skipped parses fine
   * and rotates nothing, which is the shape of the bug this found. */
  if (!combined.includes(panelLog)) {
    console.error('  FAIL panel.log is not covered by any rule');
    process.exit(1);
  }
  console.log('  ok   panel.log is covered');
  /* And dnsmasq.log is NOT (1.158.0): the broker keeps it to a day and
   * 200 MB (decision 257); logrotate's copies would keep a week of every
   * name the house looked up. */
  if (combined.includes(dnsLog)) {
    console.error('  FAIL dnsmasq.log is rotated by logrotate, which keeps copies past a day');
    process.exit(1);
  }
  console.log('  ok   dnsmasq.log is left to the panel, which keeps a day of it');
  console.log('\nlogrotate: the shipped config is one logrotate accepts');
} finally {
  rmSync(dir, { recursive: true, force: true });
}

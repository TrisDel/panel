/* The version is one number, stated in two places.
 *
 * The Makefile's VERSION is what gets compiled into every binary and shown
 * in the page header; HANDOVER.md's opening line is what a person reads to
 * know which version they are looking at. They have to agree.
 *
 * This exists because they silently did not. Two releases were packaged as
 * 1.2.1 and 1.2.2 by `sed`-ing the Makefile for a pattern that did not
 * match the line in it, so the edits changed nothing and the tree kept
 * reporting 1.2.0 -- while the tarballs, the handover entries and the
 * conversation all called it something else. The only visible sign was the
 * version badge on a deployed machine disagreeing with the tarball it came
 * from, which took a while to trust.
 *
 * A failed `sed` is silent by nature. This turns it into a failed build.
 */
import { existsSync, readFileSync } from 'node:fs';

const root = new URL('../', import.meta.url);
let failed = 0;
function check(what, ok, hint) {
  if (ok) { console.log(`  ok   ${what}`); return; }
  console.error(`  FAIL ${what}`);
  if (hint) console.error(`         ${hint}`);
  failed++;
}

const makefile = readFileSync(new URL('Makefile', root), 'utf8');
/* HANDOVER.md and NOTES.md are the maintainers' own notes and are not
 * published (1.227.1). A public checkout has neither, so their checks are
 * skipped there and say so. */
const own = (name) => existsSync(new URL(name, root)) ? readFileSync(new URL(name, root), 'utf8') : null;
const handover = own('HANDOVER.md');
/* The history moved out of HANDOVER.md into CHANGELOG.md at 1.91.2, when
 * the handover had reached 16,000 lines. The version line and the pick-up
 * heading stay in the handover; the entries are read from the changelog. */
const changelog = readFileSync(new URL('CHANGELOG.md', root), 'utf8');
/* Since 1.222.1 CHANGELOG.md is the public release notes ("## X.Y.Z" or
 * "## X.Y.Z — date") and the reasoning is in NOTES.md ("### Done at X.Y.Z
 * -- title"): both must have the version being shipped. */
const notes = own('NOTES.md');

const mk = (makefile.match(/^VERSION\s*=\s*(\S+)/m) || [])[1];
check('the Makefile states a version', Boolean(mk));

if (handover !== null) {
const hv = (handover.match(/^\*\*Version\s+([0-9][^.]*\.[^.]*\.[^*]*?)\.\*\*/m) || [])[1];
check('HANDOVER.md states a version', Boolean(hv));

check(`they agree (Makefile ${mk}, handover ${hv})`, mk === hv,
  'one of them was edited and the other was not; a failed sed looks exactly like this');
} else console.log('  --   HANDOVER.md is not here; its version was not compared');

/* The newest entry should be the version being shipped. An entry written
 * for a version the tree is not at means either the bump or the entry was
 * forgotten. */
const released = (changelog.match(/^## (\S+)/m) || [])[1];
check(`the newest CHANGELOG.md release is ${mk} (found ${released})`, released === mk,
  'a release heading is "## X.Y.Z" or "## X.Y.Z \u2014 date": either the version was not bumped or the notes name the wrong one');
if (notes !== null) {
const newest = (notes.match(/^### Done at (\S+)/m) || [])[1];
/* The reason it does not match, said rather than left to inference.
 *
 * This failed twice on "### Done at 1.49.1: title" -- a colon where the
 * convention is " -- ", so the captured token was "1.49.1:" and the
 * message read "found 1.49.1:". Both times I read past the colon and
 * rebuilt anyway. A message that says what is wrong beats one that shows
 * it and hopes somebody notices.
 */
check(`the newest NOTES.md entry is for ${mk} (found ${newest})`, newest === mk,
  newest && newest.replace(/[^0-9.]/g, '') === mk
    ? `the heading reads "### Done at ${newest} ..." -- punctuation after `
      + `the number makes it a different version; the convention is `
      + `"### Done at ${mk} -- title"`
    : 'either the version was not bumped or the entry names the wrong one');
} else console.log('  --   NOTES.md is not here; its newest entry was not compared');

/* The pick-up heading, which drifted for eight releases.
 *
 * "## Where to pick up (X)" is the first thing anybody reads, and until
 * 1.10.0 it said 1.2.0 while the Makefile said 1.10.0 -- every release
 * prepended notes without renaming it, so 376 lines of superseded text
 * accumulated above a changelog that already covered all of it. The
 * checks above compared the Makefile to the **Version** line and the
 * newest changelog entry and never looked here, which is exactly why
 * this was the thing that drifted.
 */
if (handover !== null) {
const pickup = (handover.match(/^## Where to pick up \(([^)]+)\)/m) || [])[1];
check(`the pick-up section is headed ${mk} (found ${pickup})`, pickup === mk,
  'it describes the current state, so it carries the current version');
}

console.log(failed ? `\n${failed} failure(s)` : '\nversion: one number, stated consistently');
process.exit(failed ? 1 : 0);

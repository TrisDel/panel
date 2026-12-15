/* No built program in the source tree (1.125.0).
 *
 * `go build ./cmd/x` run by hand at the top of the tree writes ./x, and
 * that is how 1.124.0's source tarball came to carry a 9.8 MB
 * panel-mod-net-linux beside the Makefile -- and 1.125.0's nearly
 * carried panel-brokerd as well. Built programs belong in bin/, which the
 * tarball leaves out; anything else starting with an ELF header is a
 * leftover. Fixtures under testdata/ are allowed. */
import { readdirSync, openSync, readSync, closeSync, statSync } from 'node:fs';
import { join } from 'node:path';

const root = new URL('..', import.meta.url).pathname;
const skip = new Set(['bin', 'node_modules', '.git', 'testdata']);
const found = [];
(function walk(dir) {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    const st = statSync(p, { throwIfNoEntry: false });
    if (!st) continue;
    if (st.isDirectory()) { if (!skip.has(name)) walk(p); continue; }
    if (!st.isFile() || st.size < 4) continue;
    const fd = openSync(p, 'r');
    const b = Buffer.alloc(4);
    readSync(fd, b, 0, 4, 0);
    closeSync(fd);
    if (b[0] === 0x7f && b.toString('latin1', 1, 4) === 'ELF') found.push(p.slice(root.length));
  }
})(root);
if (found.length) {
  console.error(`  FAIL built programs outside bin/, which the tarball would carry: ${found.join(', ')}`);
  process.exit(1);
}
console.log('  ok   no built program outside bin/');

/* Nothing after a return, in any function.
 *
 * The network summary returned its teardown before subscribing to the event
 * stream, so the subscription was never reached: the front page rendered once
 * from /overview, had no second sample to compute a rate from, and showed a
 * dash for traffic forever. The network page was right the whole time, because
 * it subscribes in its own mount().
 *
 * node --check parses and does not care. ui-smoke calls mount() and summary()
 * and asserts nothing throws, which unreachable code does not. It reads as a
 * value that never arrives rather than as an error, which is the hardest kind
 * to see.
 */
import { readFileSync, readdirSync } from 'node:fs';

let failed = 0;
const files = [
  ['web/app.js', new URL('../web/app.js', import.meta.url)],
  ...readdirSync(new URL('../modules/', import.meta.url), { withFileTypes: true })
    .filter((d) => d.isDirectory())
    .map((d) => [`modules/${d.name}/ui/index.js`,
      new URL(`../modules/${d.name}/ui/index.js`, import.meta.url)]),
];

for (const [name, url] of files) {
  let src;
  try {
    src = readFileSync(url, 'utf8');
  } catch {
    continue;
  }
  const lines = src.split('\n');
  for (let i = 0; i < lines.length - 1; i++) {
    const line = lines[i];
    const m = line.match(/^(\s*)return\b/);
    if (!m) continue;
    // A return that ends its block is fine; what is refused is a statement at
    // the same indentation following it.
    const indent = m[1].length;
    for (let j = i + 1; j < lines.length; j++) {
      const next = lines[j];
      if (!next.trim() || next.trim().startsWith('//') || next.trim().startsWith('*') ||
          next.trim().startsWith('/*')) continue;
      const nextIndent = next.length - next.trimStart().length;
      if (nextIndent < indent) break;              // block ended
      if (nextIndent > indent) break;              // still part of the return
      if (/^[})\]]/.test(next.trim())) break;      // closing the block
      console.log(`  FAIL ${name}:${j + 1}: unreachable after the return on line ${i + 1}`);
      console.log(`         ${next.trim().slice(0, 72)}`);
      failed++;
      break;
    }
  }
}

if (!failed) console.log('  ok   no statement sits after a return');
console.log(failed ? `\ndead code: ${failed} unreachable statement(s)` : '\ndead code: everything written is reached');
process.exit(failed ? 1 : 0);

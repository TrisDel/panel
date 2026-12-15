// Every path of the panel's own API a module page names is one the shell
// lets a module call (1.149.0).
//
// Module pages reach the panel's own API through ctx.core, which refuses
// any path not on its allowlist (web/app.js). The Network page's "Internet"
// row in a device's drawer called /api/device-pause from 1.133.0 to
// 1.148.1, was refused every time, and so never showed: the page caught
// the refusal and hid the row, and ui-smoke's stub of ctx.core answered
// where the real one would not. So: each '/api/...' string in a module
// page is tested against the shell's own pattern. A path built from a
// variable is the page's to keep literal.
import { readFileSync, readdirSync } from 'node:fs';
import { join } from 'node:path';

const root = new URL('..', import.meta.url).pathname;
const app = readFileSync(join(root, 'web/app.js'), 'utf8');
const m = app.match(/const allowed = (\/\^\\\/api\\\/.*\$\/);/);
let failed = 0;
const say = (ok, what, detail) => {
  console.log((ok ? '  ok   ' : '  FAIL ') + what + (ok || !detail ? '' : ': ' + detail));
  if (!ok) failed++;
};
say(Boolean(m), "the shell's list of core paths modules may call was found");
if (m) {
  const allowed = new RegExp(m[1].slice(1, -1));
  const seen = new Map();
  for (const mod of readdirSync(join(root, 'modules'))) {
    let files = [];
    try { files = readdirSync(join(root, 'modules', mod, 'ui')).filter((f) => f.endsWith('.js')); } catch { continue; }
    for (const f of files) {
      const src = readFileSync(join(root, 'modules', mod, 'ui', f), 'utf8');
      for (const x of src.matchAll(/['"`](\/api\/[^'"`$]*)['"`]/g)) {
        seen.set(x[1], (seen.get(x[1]) || []).concat(mod + '/' + f));
      }
    }
  }
  say(seen.size > 5, `the module pages' core paths were found (${seen.size})`);
  // A path ending in "/" is a prefix the page adds a name to: tested with one.
  const refused = [...seen.keys()].filter((p) => !allowed.test(p.endsWith('/') ? p + 'x' : p));
  say(!refused.length, 'every core path a module page names is one the shell lets it call',
    refused.map((p) => p + ' (' + seen.get(p).join(', ') + ')').join('; '));
}
console.log(failed ? `\ncore paths: ${failed} wrong` : '\ncore paths: the module pages call only what the shell allows');
process.exit(failed ? 1 : 0);

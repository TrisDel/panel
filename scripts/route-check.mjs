/* Every api() path a module page calls must be a route that module serves. */
import { readFileSync, readdirSync } from 'node:fs';
let bad = 0;
for (const dir of readdirSync(new URL('../modules', import.meta.url))) {
  const mod = dir.replace('-linux', '');
  let go, js;
  try {
    go = readFileSync(new URL(`../cmd/panel-mod-${dir}/main.go`, import.meta.url), 'utf8');
    js = readFileSync(new URL(`../modules/${dir}/ui/index.js`, import.meta.url), 'utf8');
  } catch { continue; }
  const served = new Set();
  for (const m of go.matchAll(/HandleFunc\("(GET|POST|PUT|DELETE) ([^"]+)"/g)) served.add(m[2]);
  for (const m of js.matchAll(/\bapi\('(\/[a-z0-9/_-]*)'/g)) {
    const path = m[1].split('?')[0];
    if (path === '/') continue;
    if (!served.has(path)) {
      console.log(`  FAIL ${mod}: the page calls ${path}, which the module does not serve`);
      bad++;
    }
  }
}
console.log(bad ? `\n${bad} dead route(s)` : 'routes: every path a page calls is one its module serves');
process.exit(bad ? 1 : 0);

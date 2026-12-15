/* The conventions in design/ui-language.md, enforced where a machine can.
 *
 * They all existed already, in the stylesheet and in the modules, and every one
 * has been got wrong at least once by somebody reading the surrounding code and
 * guessing. A convention that lives only in a comment is a convention the next
 * page will not follow.
 *
 * What this cannot check is whether the result looks right. Nothing here can
 * see a page; every layout fault in HANDOVER.md was found by a screenshot.
 */
import { existsSync, readFileSync, readdirSync } from 'node:fs';

/* Every module that ships a page, read from the tree rather than listed.
 *
 * This used to name net, pf, sys, unbound and dhcp. Those were the OpenBSD
 * modules, removed at 0.98.0, and a hard-coded list is also how a new module's
 * page would go unchecked. */
const moduleIds = readdirSync(new URL('../modules/', import.meta.url), { withFileTypes: true })
  .filter((d) => d.isDirectory() && existsSync(new URL(`../modules/${d.name}/ui/index.js`, import.meta.url)))
  .map((d) => d.name);


let failed = 0;
const check = (name, ok, hint) => {
  console.log((ok ? '  ok   ' : '  FAIL ') + name + (ok || !hint ? '' : `\n         ${hint}`));
  if (!ok) failed++;
};

const css = readFileSync(new URL('../web/app.css', import.meta.url), 'utf8');
const modules = moduleIds;
const src = Object.fromEntries(modules.map((id) =>
  [id, readFileSync(new URL(`../modules/${id}/ui/index.js`, import.meta.url), 'utf8')]));

/* Every button class a module asks for has to be one the stylesheet draws.
 *
 * A class the CSS does not define is not a small mistake: the DHCP page's
 * "Change..." was styled as something that did not exist and rendered as bare
 * text beside cards with real buttons, which reads as a caption.
 */
const known = new Set(['btn', 'primary', 'quiet', 'root', 'danger', 'toggle']);
for (const id of modules) {
  for (const m of src[id].matchAll(/class: '((?:btn)[^']*)'/g)) {
    const words = m[1].split(/\s+/).filter(Boolean);
    const bad = words.filter((w) => !known.has(w));
    check(`${id}: ${m[1]} is a button the stylesheet draws`,
      bad.length === 0,
      `unknown: ${bad.join(', ')} -- see design/ui-language.md`);
  }
}

// Red on hover belongs to the class that means destructive, not to every
// secondary control. Hovering "Configure" must not say "this destroys things".
check('quiet does not turn red on hover',
  !/\.btn\.quiet:hover\s*\{[^}]*--danger/.test(css),
  'quiet is Cancel, Configure, Change settings; danger is what cannot be undone');
check('danger does turn red on hover',
  /\.btn\.quiet\.danger:hover\s*\{[^}]*--danger/.test(css));

/* One definition each, or source order decides which wins.
 *
 * Anchored at the start of a line, so a descendant selector like
 * ".row .detail .rows" and a media-query override like "  .rows" are not
 * counted -- both are legitimate and the first version of this check flagged
 * them, which is a check reporting a fault in correct code.
 */
for (const sel of ['\\.btn\\.quiet:hover', '\\.btn\\.quiet\\.danger:hover', '\\.rows']) {
  const n = (css.match(new RegExp('^' + sel + '\\s*\\{', 'gm')) || []).length;
  check(`${sel.replace(/\\\\/g, '')} is defined once at the top level`, n === 1,
    `found ${n}; a second rule for one selector wins on source order`);
}

/* No module invents a colour.
 *
 * Every colour in :root is measured for contrast against the surface it sits
 * on. A hex in a module is a colour nobody measured.
 */
for (const id of modules) {
  const hexes = [...src[id].matchAll(/#[0-9a-fA-F]{3,8}\b/g)]
    .map((m) => m[0])
    .filter((h) => !/^#[0-9a-fA-F]{4}$/.test(h)); // \u escapes are not hexes
  check(`${id}: introduces no colour of its own`, hexes.length === 0,
    `${hexes.join(', ')} -- use a token from :root`);
}

// The document exists and is not a stub: it is the thing that stops the next
// page inferring the conventions from whatever is nearby.
/* Dates on the pages read "30 Sep 2026" (1.117.2, the operator's choice).
 *
 * The browser's own toLocaleDateString wrote 9/30/2026 on an English one, and
 * the web tier wrote "Sep 30 15:04" into a card or two. The shell's
 * fmt.date and fmt.dateTime are the one way now; the CLI, logs and file
 * names keep ISO dates, which are not read on a page. */
const pageSources = [['web/app.js', readFileSync(new URL('../web/app.js', import.meta.url), 'utf8')],
  ['web/upgrade.js', readFileSync(new URL('../web/upgrade.js', import.meta.url), 'utf8')],
  ['web/maint.js', readFileSync(new URL('../web/maint.js', import.meta.url), 'utf8')],
  ['web/status.js', readFileSync(new URL('../web/status.js', import.meta.url), 'utf8')],
  ...Object.entries(src).map(([id, t]) => ['modules/' + id, t])];
for (const [name, text] of pageSources) {
  const bad = text.match(/toLocaleDateString\(|new Date\([^)]*\)\.toLocaleString\(/g) || [];
  // One each: the fallback for a shell from before fmt.date (another panel managing this one).
  const allowed = { 'web/upgrade.js': 1, 'modules/apps-linux': 1, 'modules/nas-linux': 1 }[name] || 0;
  check(`${name}: dates go through fmt.date`, bad.length <= allowed, 'found ' + bad.join(', '));
}
const goPages = ['internal/api', 'internal/store', 'internal/installer'];
for (const dir of goPages) {
  const files = readdirSync(new URL('../' + dir + '/', import.meta.url)).filter((f) => f.endsWith('.go') && !f.endsWith('_test.go'));
  const bad = [];
  for (const f of files) {
    const t = readFileSync(new URL('../' + dir + '/' + f, import.meta.url), 'utf8');
    for (const m of t.match(/Format\("(Jan 2[^"]*|2 January 2006|2006-01-02 15:04)"\)/g) || []) bad.push(f + ': ' + m);
  }
  check(`${dir}: dates a page shows read "2 Jan 2006"`, bad.length === 0, bad.join('; '));
}

/* A commit the broker refuses answers 200 with ok false (commit_verbs.go):
 * every page that commits or applies must read it, or its drawer closes as
 * if the change were made (1.118.0; open list item 5). Each call, in every
 * file of a module's page, checked for an ok === false within its next lines. */
for (const id of modules) {
  const dir = new URL(`../modules/${id}/ui/`, import.meta.url);
  for (const f of readdirSync(dir).filter((x) => x.endsWith('.js'))) {
    const lines = readFileSync(new URL(f, dir), 'utf8').split('\n');
    lines.forEach((line, i) => {
      if (!/api\('\/([a-z]+\/)?(commit|apply)'/.test(line)) return;
      // Up to the next api call, or 40 lines: comments sit between the call and its checks.
      const rest = lines.slice(i + 1, i + 40);
      const next = rest.findIndex((l) => /\bapi\(/.test(l));
      const after = [line, ...(next < 0 ? rest : rest.slice(0, next))].join('\n');
      check(`${id}/${f}:${i + 1}: a refused commit is read`, /\.ok === false/.test(after),
        'a 200 with ok false is taken as done');
    });
    /* And the VPN's split-tunnel Save, whose module answers a broker's
     * refusal as 200 with an error (cmd/panel-mod-vpn-linux, forward). */
    lines.forEach((line, i) => {
      if (!/api\('\/split', \{/.test(line) && !(/api\('\/split',\s*$/.test(line))) return;
      check(`${id}/${f}:${i + 1}: a refused split tunnel is read`, /\.error\)/.test(lines.slice(i, i + 20).join('\n')),
        'a 200 with an error closes the drawer as if saved');
    });
  }
}

const doc = readFileSync(new URL('../design/ui-language.md', import.meta.url), 'utf8');
for (const must of ['btn quiet', 'ctx.setCard', 'ctx.button', 'fmt.rate', '.sectionhead']) {
  check(`the language document covers ${must}`, doc.includes(must));
}

console.log(failed
  ? `\nui language: ${failed} wrong`
  : '\nui language: the conventions are the ones the stylesheet draws');
process.exit(failed ? 1 : 0);

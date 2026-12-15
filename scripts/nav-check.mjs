/* There is always something to navigate with.
 *
 * The rail is the navigation on a desktop and the tab bar is the navigation on
 * a phone, so each has to end exactly where the other begins. Hiding the rail
 * at 680px while the tabs appeared at 560px left a band of widths -- a small
 * laptop window, a tablet held upright -- with neither: the page rendered fine
 * and there was no way to leave it.
 *
 * Nothing else can see this. Every rule is valid, both are correct on their
 * own, and it only shows at a width nobody thinks to try.
 */
import { readFileSync, readdirSync } from 'node:fs';

const css = readFileSync(new URL('../web/app.css', import.meta.url), 'utf8')
  .replace(/\/\*[\s\S]*?\*\//g, '');
const js = readFileSync(new URL('../web/app.js', import.meta.url), 'utf8');

let failed = 0;
const check = (name, ok, hint) => {
  console.log((ok ? '  ok   ' : '  FAIL ') + name + (ok || !hint ? '' : `\n         ${hint}`));
  if (!ok) failed++;
};

// Where each one stops or starts.
/* Scanned by brace depth rather than by regex.
 *
 * A media block can hold another at-rule -- this one holds a
 * prefers-reduced-motion -- and a pattern that assumes one level of nesting
 * silently matches nothing at all, which is how a first version of this check
 * reported that neither rule existed. */
const at = (sel, decl) => {
  const re = new RegExp(decl);
  let i = 0;
  while (i < css.length) {
    const m = /@media\s*\(max-width:\s*(\d+)px\)\s*\{/g;
    m.lastIndex = i;
    const hit = m.exec(css);
    if (!hit) return null;
    const width = Number(hit[1]);
    let depth = 1;
    let j = m.lastIndex;
    const start = j;
    while (j < css.length && depth > 0) {
      if (css[j] === '{') depth++;
      else if (css[j] === '}') depth--;
      j++;
    }
    const block = css.slice(start, j - 1);
    for (const r of block.matchAll(/([^{}@]+)\{([^{}]*)\}/g)) {
      const sels = r[1].split(',').map((x) => x.trim());
      if (sels.includes(sel) && re.test(r[2])) return width;
    }
    i = j;
  }
  return null;
};

const railGone = at('.rail', 'display:\\s*none');
const tabsHere = at('.tabs', 'display:\\s*flex');

check('the rail is hidden somewhere', railGone !== null);
check('the tab bar appears somewhere', tabsHere !== null);
check('they change over at the same width', railGone === tabsHere,
  `the rail goes at ${railGone}px and the tabs arrive at ${tabsHere}px, so between `
  + 'them there is no navigation at all');

// And the bar has to hold what it claims to: the menu's entries (1.154.0;
// the old menu and its TAB_IDS went at 1.176.0, decision 326).
check('the tab bar is built from the menu',
  /function buildMenuTabs\(/.test(js) && /export function menuIds\(/.test(js));

/* A module entry has to name a module that exists.
 *
 * TAB_IDS once reserved 'm/pf' -- OpenBSD's firewall id -- with a comment
 * saying to rename it when the nftables module arrived. The module arrived
 * as 'fw' and the rename did not, so the bar held a slot for a module that
 * could never be installed and drew nothing for the one that was. It failed
 * silently: an entry whose module is absent is simply not drawn.
 *
 * So: every 'm/<id>' the menu can hold must have a modules/<id>-linux
 * directory, and the menu's own entries are read from menuIds. */
const menuIdsSrc = js.slice(js.indexOf('export function menuIds('), js.indexOf('const menu = () =>'));
const tabIds = [...new Set([...menuIdsSrc.matchAll(/'((?:m\/)?[a-z]+)'/g)].map((m) => m[1]))]
  .filter((id) => id.startsWith('m/') || ['home', 'household', 'activity', 'settings'].includes(id));
check('the menu\u2019s entries were read', tabIds.includes('home') && tabIds.includes('settings') && tabIds.some((id) => id.startsWith('m/')),
  'found ' + tabIds.join(', '));
const moduleDirs = readdirSync(new URL('../modules', import.meta.url));

/* Views that mount several modules under one id.
 *
 * `m/sys` is Status, with Containers folded in -- `m/local` was DNS and
 * DHCP on one page until 1.176.0. Resolving such an id to a directory could
 * report a module that does not exist, so its MEMBERS are checked instead,
 * which is the thing that has to be true for the page to draw.
 */
const combined = new Map();
const combinedLabels = new Map();
{
  const block = (js.match(/const COMBINED_VIEWS = \{([\s\S]*?)\n\};/) || [, ''])[1];
  for (const m of block.matchAll(/'(m\/[a-z-]+)':\s*\{[\s\S]*?title:\s*'([^']*)'[\s\S]*?modules:\s*\[([^\]]*)\]/g)) {
    combinedLabels.set(m[1], m[2]);
    combined.set(m[1], m[3].split(',')
      .map((s) => s.trim().replace(/^['"]|['"]$/g, '')).filter(Boolean));
  }
}

for (const id of tabIds) {
  if (!id.startsWith('m/')) continue;

  if (combined.has(id)) {
    const members = combined.get(id);
    check(`the ${id} tab has members`, members.length > 0,
      'a combined view with no modules draws an empty page');
    for (const mod of members) {
      check(`${id} includes ${mod}, which exists`,
        moduleDirs.includes(mod + '-linux'),
        `nothing in modules/ provides "${mod}", so that section would be empty`);
    }
    continue;
  }

  const mod = id.slice(2);
  check(`the ${id} tab names a module that exists`,
    moduleDirs.includes(`${mod}-linux`) || moduleDirs.includes(mod),
    `nothing in modules/ provides "${mod}", so this tab is never drawn`);
}
/* The module list arrives after the first render, so anything built from it
 * before then is short -- the tab bar showed Home and More and nothing between
 * until something else redrew it. Whatever rebuilds one navigation has to
 * rebuild the other. */
const loadFn = js.slice(js.indexOf('async function loadModules'),
  js.indexOf('async function loadModules') + 1200);
check('the tab bar is rebuilt when the module list arrives',
  /buildRail\(\)/.test(loadFn) && /buildTabs\(\)/.test(loadFn),
  'built before the modules load, it holds only the built-in views');

/* What the menu has no entry for is in the Settings list, and a page
 * that fits none of its groups goes last rather than nowhere: a page with
 * no entry and no place in the list cannot be reached at all. */
check('what does not fit is reachable',
  /export function settingsGroups\(/.test(js) && /\.filter\(\(e\) => !top\.includes\(e\.id\)\)/.test(js)
    && /rest\.filter\(\(e\) => !placed\.has\(e\.id\)\)/.test(js),
  'a page with no entry and no place in the Settings list cannot be reached at all');

/* Every card linked from the dashboard goes somewhere that exists.
 *
 * `linkCard(card, view, label)` makes a dashboard card open a page. A
 * view id that is not a real tab produces a card that looks clickable and
 * navigates nowhere -- and `m/sys` is exactly that trap: the sys module
 * declares no ui, so the System card IS its page. I linked it anyway and
 * caught it by reading the note above TAB_IDS, which is not a method.
 */
/* The rule is that the target DRAWS something, not that it is a tab.
 *
 * It checked TAB_IDS, which was the same thing while every module page
 * was a tab. It stopped being the same thing at 1.49.2, when System left
 * the phone's tab bar for the More sheet -- its card still opens a real
 * page, and this reported it as a trap.
 *
 * The original trap was narrower: `m/sys` declared no `ui`, so the link
 * went to a page with nothing on it. Every module declares one now, so
 * what has to be true is that the view exists -- a module with an
 * interface, or a combined view.
 */
const drawable = new Set([
  ...tabIds,
  ...combined.keys(),
  ...moduleDirs
    .filter((d) => d.endsWith('-linux'))
    .filter((d) => {
      try {
        return !!JSON.parse(
          readFileSync(new URL(`../etc/module-${d.replace('-linux', '')}.json`,
            import.meta.url), 'utf8')).ui;
      } catch {
        return false;
      }
    })
    .map((d) => 'm/' + d.replace('-linux', '')),
]);

/* The phone's tab bar has to fit on one line.
 *
 * Five slots across 402px is about 11 characters each. "Local network"
 * wrapped to two lines and made the whole bar look broken; "DNS & DHCP"
 * did the same at ten characters plus a space. Both were reported by a
 * user looking at a screenshot, twice.
 *
 * The labels come from the combined views and the module manifests, so
 * this reads them rather than a list kept beside the check -- a second
 * copy would be a second thing to forget.
 */
{
  const labelOf = (id) => {
    if (id === 'home') return 'Home';
    if (combinedLabels.has(id)) return combinedLabels.get(id);
    const mod = id.replace(/^m\//, '');
    try {
      const man = JSON.parse(readFileSync(
        new URL(`../etc/module-${mod}.json`, import.meta.url), 'utf8'));
      return (man.nav && man.nav.label) || man.name || mod;
    } catch {
      return mod;
    }
  };

  /* Six at most (1.171.0, decision 306): more and each slot is too
   * narrow for any word at all. */
  const max = Number((js.match(/const MENU_MAX = (\d+);/) || [, 0])[1]);
  check('the tab bar holds at most six entries', max > 0 && max <= 6, `MENU_MAX is ${max}`);

  for (const id of tabIds) {
    const label = { home: 'Home', household: 'Household', activity: 'Activity', settings: 'Settings' }[id] || labelOf(id);
    check(`the "${label}" tab label fits one line`, label.length <= 11,
      `${label.length} characters wraps at 402px and makes the bar look broken`);
  }
}

/* Every entry in the rail must resolve to a view.
 *
 * The dispatch falls back to Home for an id it does not know, so a nav
 * entry with no view is not an error -- it is a page that renders Home
 * under the wrong heading. Nothing anywhere says so: the rail draws, the
 * link works, the page appears.
 *
 * Found worth checking when Maintenance was added at 1.65.0 and the
 * dispatch table had to be edited separately from the nav table. Two
 * lists, in two places, that must agree -- which is the shape this tree
 * keeps being caught by.
 *
 * Module pages are excluded: they are prefixed `m/` and dispatched by a
 * different branch entirely.
 */
const app = readFileSync(new URL('../web/app.js', import.meta.url), 'utf8');
const navIds = [...app.matchAll(/\{\s*id:\s*'([a-z0-9-]+)'\s*,\s*label:/g)]
  .map((m) => m[1]);
/* To the end of the table: it is looked up as [viewBase(state.view)]
 * since 1.120.0, and the old end marker, '[state.view] || homeView', found
 * nothing -- so this read to the end of the file, and any "id:" anywhere
 * passed for an entry in the dispatch (found at 1.154.0, by taking
 * settings out of it). */
// From "({ home:" (1.155.0: Home is chosen between the new and the old there).
const dispatchStart = app.indexOf('({ home: ');
const dispatchEnd = app.indexOf('|| homeNowView)(main)', dispatchStart);
const dispatch = app.slice(dispatchStart, dispatchEnd);
check('the dispatch table was found', dispatchStart > 0 && dispatchEnd > 0 && dispatch.length < 2000,
  'the check below would read past it and prove nothing');

if (navIds.length < 4) {
  console.error('  FAIL the nav table could not be read, so this check '
    + `examined ${navIds.length} entries and proves nothing`);
  failed++;
} else {
  for (const id of navIds) {
    if (new RegExp(`\\b${id}\\s*:`).test(dispatch)) {
      console.log(`  ok   ${id} resolves to a view`);
    } else {
      console.error(`  FAIL ${id} is in the rail and not in the dispatch, `
        + 'so opening it renders Home under that heading');
      failed++;
    }
  }
}

/* The menu's sections (1.93.1, design/appliances.md decision 10).
 *
 * A module says which section it belongs in; the shell names and orders
 * the sections and knows nothing about particular modules. So: every
 * installed manifest names a section the shell knows, and nothing in the
 * shell picks a section by module id -- which is what `m.id === 'sys' ?
 * 2 : 1` was, the line this replaced. */
const sections = (app.match(/const SECTIONS = \{([^}]*)\}/) || [, ''])[1];
const known = [...sections.matchAll(/([a-z]+):/g)].map((m) => m[1]);
check('the shell declares its sections', known.length >= 3, `found ${known.join(', ') || 'none'}`);
for (const f of readdirSync(new URL('../etc/', import.meta.url))) {
  if (!/^module-.*\.json$/.test(f)) continue;
  const m = JSON.parse(readFileSync(new URL(`../etc/${f}`, import.meta.url), 'utf8'));
  const sec = m.nav && m.nav.section;
  check(`${m.id} says which section it is in (${sec || 'none'})`, known.includes(sec),
    'add nav.section to its manifest; without one it lands under Network');
}
const code = app.replace(/\/\*[\s\S]*?\*\//g, '').replace(/\/\/.*$/gm, '');
check('no module is placed in a section by its id',
  !/m\.id\s*===\s*'[a-z]+'\s*\?\s*\d/.test(code),
  'the manifest says where a module goes; the shell should not');

/* Logs and Audit are Activity's tabs, and About is the version badge's:
 * none has a menu entry of its own, and an old link to any still works. */
// The menu table itself, not every `{ id:, label: }` in the file -- the
// Activity page's own tab list has that shape too.
const viewsBlock = app.slice(app.indexOf('const VIEWS = ['), app.indexOf('];', app.indexOf('const VIEWS = [')));
const menuIds = [...viewsBlock.matchAll(/\{\s*id:\s*'([a-z0-9-]+)'/g)].map((m) => m[1]);
for (const id of ['logs', 'audit', 'about']) {
  check(`${id} is not a menu entry of its own`, menuIds.length > 3 && !menuIds.includes(id));
  check(`#${id} still opens something`, new RegExp(`\\b${id}\\s*:`).test(dispatch),
    'a bookmark or a link in a log line would land on Home');
}
check('Activity is a menu entry', menuIds.includes('activity'));

/* Every menu entry has an icon (1.93.2). Five fell through to the "more"
 * dots -- DNS & DHCP because its entry is the combined view's id, the
 * rest because nobody drew one -- and the operator's screenshot showed a
 * rail of dots where pictures should be. */
const icons = app.slice(app.indexOf('const TAB_ICONS = {'), app.indexOf('};', app.indexOf('const TAB_ICONS = {')));
const iconIds = new Set([...icons.matchAll(/^\s*'?([a-z/]+)'?:/gm)].map((m) => m[1]));
const combinedIds = [...((app.match(/const COMBINED_VIEWS = \{([\s\S]*?)\n\};/) || [, ''])[1])
  .matchAll(/^\s*'([a-z/]+)':/gm)].map((m) => m[1]);
/* A group (Router, 1.96.0) has no page and so no menu entry -- and the menu
 * must not give it one: the check below that it is skipped is the point. */
const manifests = readdirSync(new URL('../etc/', import.meta.url))
  .filter((f) => /^module-.*\.json$/.test(f))
  .map((f) => JSON.parse(readFileSync(new URL(`../etc/${f}`, import.meta.url), 'utf8')));
const moduleIds = manifests.filter((m) => !m.group).map((m) => 'm/' + m.id);
for (const g of manifests.filter((m) => m.group)) {
  const loop = (app.match(/for \(const m of \(state\.modules \|\| \[\]\)\.filter\(([^\n]*)\)\) \{\n\s*const n = m\.nav/) || [, ''])[1];
  check(`the menu gives the ${g.id} group no entry of its own`, /!x\.group/.test(loop),
    'navEntries must skip groups: they have no page, so an entry would lead nowhere');
}
for (const id of [...menuIds, ...combinedIds, ...moduleIds]) {
  check(`${id} has a menu icon`, iconIds.has(id), 'add it to TAB_ICONS; without one it shows as three dots');
}
check('the version badge opens About', /class: 'ver', href: '#about'/.test(app));

/* The menu (1.154.0, decisions 252-262; 1.167.0, decision 287): Home,
 * an entry for each of what the machine is, Activity, Settings -- at most
 * six, which a phone's tab bar holds -- each a page, each with an icon and
 * a label that fits a phone's tab; and the Settings list keeps whatever
 * fits none of its groups, so a page added later is never left out of the
 * menu altogether. */
const menuFn = app.slice(app.indexOf('export function menuIds'), app.indexOf('\n}\n', app.indexOf('export function menuIds')));
const quoted = (txt) => (txt.match(/'[^']*'/g) || []).map((x) => x.slice(1, -1));
const kindsMenu = quoted((menuFn.match(/const mine = \{([^}]*)\}/) || [, ''])[1]).filter((x) => x.startsWith('m/'));
// Home always; Household first for the household (1.171.0, decision 306).
const firstMenu = quoted((menuFn.match(/const first = household \? (\[[^\]]*\]) : (\[[^\]]*\]);/) || [, '', ''])[2]);
const firstHousehold = quoted((menuFn.match(/const first = household \? (\[[^\]]*\]) :/) || [, ''])[1]);
const lastMenu = quoted((menuFn.match(/return \[\.\.\.first, \.\.\.own, (.*)\];/) || [, ''])[1]);
const fixedMenu = [...firstMenu, ...lastMenu];
const menu = [...fixedMenu, ...kindsMenu];
check('the menu has Home, Activity and Settings always, and an entry for each kind of machine',
  fixedMenu.join(' ') === 'home activity settings' && firstHousehold.join(' ') === 'household home' && kindsMenu.join(' ') === 'm/net m/nas m/apps',
  `found ${fixedMenu.join(', ')}, ${firstHousehold.join(', ')} and ${kindsMenu.join(', ')}`);
// Six at most: the kinds are cut to what is left of six (a phone's tab bar).
const max = Number((app.match(/const MENU_MAX = (\d+);/) || [, '0'])[1]);
check('the menu fits a phone\u2019s tab bar: six at most', max === 6 && /\.slice\(0, max - first\.length - 2\)/.test(menuFn)
  && /max = MENU_MAX\)/.test(menuFn) && fixedMenu.length + kindsMenu.length <= max, `MENU_MAX ${max}`);
/* Five on a phone (1.180.0, decision 351), where the tab bar is: the
 * width the menu asks about is the one app.css swaps the rail for it at. */
const phoneMax = Number((app.match(/const MENU_PHONE = (\d+);/) || [, '0'])[1]);
const phoneAt = (app.match(/export const PHONE_BAR = '\(max-width: (\d+)px\)';/) || [, ''])[1];
check('the phone\u2019s bar holds five', phoneMax === 5 && /onPhone\(\) \? MENU_PHONE : MENU_MAX/.test(app), `MENU_PHONE ${phoneMax}`);
check('the menu asks about the width the tab bar appears at', phoneAt !== '' && Number(phoneAt) === tabsHere,
  `the menu says ${phoneAt}px, the tabs arrive at ${tabsHere}px`);
for (const id of menu) {
  const isModule = id.startsWith('m/');
  check(`the menu's ${id} opens a page`, isModule ? drawable.has(id) : new RegExp(`\\b${id}\\s*:`).test(dispatch));
  check(`the menu's ${id} has an icon`, iconIds.has(id));
}
check('the search has an icon', iconIds.has('find'));
const groupsFn = app.slice(app.indexOf('export function settingsGroups'), app.indexOf('\n}\n', app.indexOf('export function settingsGroups')));
check('the Settings list keeps a page that fits no group',
  /!placed\.has\(e\.id\)/.test(groupsFn),
  'a page in no group would be in neither the menu nor Settings');

console.log(failed ? `\nnav: ${failed} wrong` : '\nnav: there is always a way to leave the page');

process.exit(failed ? 1 : 0);

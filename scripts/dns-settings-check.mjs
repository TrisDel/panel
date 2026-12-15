// The DNS settings drawer's minimum cache lifetime (1.123.0, the
// operator's answer: 60 s, in the DNS settings).
//
// Driven with a small stand-in for the page's ctx, as the drawer is
// opened: what it shows for a model with no minimum, with 0, with 300;
// what Apply hands on for each; that a number out of range is refused in
// the drawer and nothing is applied; that clearing the field puts the
// default back rather than storing an empty value.
import { openSettingsEditor } from '../modules/dns-linux/ui/settings.js';

let failed = 0;
const ok = (m) => console.log('  ok   ' + m);
const fail = (m) => { console.log('  FAIL ' + m); failed++; };

function makeCtx() {
  const el = (tag, attrs, ...kids) => {
    const n = { tag, attrs: attrs || {}, children: [], hidden: false, checked: false,
      value: attrs && attrs.value !== undefined ? attrs.value : '' };
    if (attrs && attrs.text) n.text = attrs.text;
    n.append = (...xs) => { for (const x of xs) if (x) n.children.push(x); return n; };
    n.append(...kids);
    return n;
  };
  const ctx = {
    el,
    clear: (n) => { n.children = []; return n; },
    button: (label, handler) => ({ tag: 'button', label, handler, children: [], append() {} }),
    drawer: { open: (title, fn) => { ctx.body = el('div'); fn(ctx.body); }, close: () => { ctx.closed = true; } },
  };
  return ctx;
}
function walk(n, f) { if (!n) return; f(n); for (const c of n.children || []) walk(c, f); }
function inputOf(body, label) {
  let found = null;
  walk(body, (n) => {
    if (n.attrs && n.attrs.class === 'fwfield' && n.children[0] && n.children[0].text === label) found = n.children[1];
  });
  return found;
}
function buttonOf(body) {
  let b = null;
  walk(body, (n) => { if (n.tag === 'button') b = n; });
  return b;
}

const base = { dhcp_from: '192.168.50.100', dhcp_to: '192.168.50.200', lease_hours: 12, cache_size: 1000 };

async function run(model, typed) {
  const ctx = makeCtx();
  let applied = null;
  openSettingsEditor(ctx, { model, onApply: async (m) => { applied = m; } });
  const input = inputOf(ctx.body, 'Keep answers at least');
  if (!input) return { missing: true };
  const shown = input.value;
  if (typed !== undefined) input.value = typed;
  await buttonOf(ctx.body).handler();
  let problem = '';
  walk(ctx.body, (n) => { if (n.attrs && n.attrs.class === 'err' && !n.hidden) walk(n, (m) => { if (m.text) problem += m.text; }); });
  return { shown, applied, problem };
}

{
  const r = await run({ ...base });
  if (r.missing) fail('the drawer has no "Keep answers at least" field');
  else {
    r.shown === '60' ? ok('a model with no minimum shows 60') : fail('a model with no minimum shows ' + JSON.stringify(r.shown));
    r.applied && r.applied.min_cache_ttl === 60 ? ok('applied unchanged, it is 60')
      : fail('applied unchanged: ' + JSON.stringify(r.applied && r.applied.min_cache_ttl));
  }
}
{
  const r = await run({ ...base, min_cache_ttl: 0 });
  r.shown === '0' ? ok('off shows 0') : fail('off shows ' + JSON.stringify(r.shown));
  r.applied && r.applied.min_cache_ttl === 0 ? ok('off stays off (0, not dropped)') : fail('off became ' + JSON.stringify(r.applied && r.applied.min_cache_ttl));
}
{
  const r = await run({ ...base, min_cache_ttl: 60 }, '300');
  r.applied && r.applied.min_cache_ttl === 300 ? ok('300 typed is 300 applied') : fail('300 typed: ' + JSON.stringify(r.applied));
}
{
  const r = await run({ ...base, min_cache_ttl: 300 }, '');
  r.applied && !('min_cache_ttl' in r.applied) ? ok('cleared: the default again (absent)') : fail('cleared: ' + JSON.stringify(r.applied && r.applied.min_cache_ttl));
}
for (const bad of ['3601', '-1', '1.5', 'soon']) {
  const r = await run({ ...base }, bad);
  !r.applied && /0 to 3600/.test(r.problem) ? ok(JSON.stringify(bad) + ' refused in the drawer, nothing applied')
    : fail(JSON.stringify(bad) + ': applied ' + JSON.stringify(r.applied && r.applied.min_cache_ttl) + ', said ' + JSON.stringify(r.problem));
}

/* Encrypted DNS (1.127.0): not installed, a button that installs it and a
 * switch that cannot be turned on; installed, the switch, and what it is
 * set to is applied. */
{
  const toggleOf = (body) => {
    let row = null;
    walk(body, (n) => { if (n.attrs && n.attrs.class === 'togglerow' && JSON.stringify(n).includes('Encrypted DNS')) row = n; });
    return row && row.children[row.children.length - 1];
  };
  const installOf = (body) => {
    let b = null;
    walk(body, (n) => { if (n.tag === 'button' && n.label === 'Install encrypted DNS') b = n; });
    return b;
  };
  let ctx = makeCtx();
  let installed = 0;
  openSettingsEditor(ctx, { model: { ...base }, onApply: async () => {}, encrypted: { installed: false },
    onInstall: async () => { installed++; } });
  const t = toggleOf(ctx.body);
  const b = installOf(ctx.body);
  t && t.disabled ? ok('not installed: the switch cannot be turned on') : fail('not installed: the switch ' + JSON.stringify(t && t.disabled));
  if (!b) fail('not installed: no way to install it');
  else {
    // The job followed (1.127.1): its step while it runs, then the switch made available.
    const states = [{ installed: false, job: { state: 'running', steps: [{ text: 'Updating the package lists', state: 'done' },
      { text: 'Installing dnscrypt-proxy', state: 'running' }, { text: 'Setting it up', state: 'pending' }] } },
    { installed: true, job: { state: 'done', steps: [] } }];
    let seen = '';
    const c3 = makeCtx();
    openSettingsEditor(c3, { model: { ...base }, onApply: async () => {}, encrypted: { installed: false }, pollMs: 1,
      onInstall: async () => { installed++; },
      status: async () => {
        let line = '';
        walk(c3.body, (n) => { if (n.attrs && n.attrs.role === 'status' && !n.hidden) line = n.textContent || ''; });
        seen += line + '|';
        return states.length > 1 ? states.shift() : states[0];
      } });
    const b3 = installOf(c3.body);
    await b3.handler();
    let shown = '';
    walk(c3.body, (n) => { if (n.attrs && n.attrs.role === 'status' && !n.hidden) shown = n.textContent || ''; });
    installed === 1 ? ok('the button installs it') : fail('the button did not ask');
    !toggleOf(c3.body).disabled && b3.hidden && /Installed/.test(shown)
      ? ok('installed: the switch made available, the button gone, said') : fail('after the job: ' + JSON.stringify({ d: toggleOf(c3.body).disabled, h: b3.hidden, shown }));
    // A failed job is said, and the button comes back.
    const c4 = makeCtx();
    openSettingsEditor(c4, { model: { ...base }, onApply: async () => {}, encrypted: { installed: false }, pollMs: 1,
      onInstall: async () => {}, status: async () => ({ installed: false, job: { state: 'failed', problem: 'E: Unable to locate package dnscrypt-proxy' } }) });
    const b4 = installOf(c4.body);
    await b4.handler();
    let err = '';
    walk(c4.body, (n) => { if (n.attrs && n.attrs.class === 'err' && !n.hidden) err += n.textContent || ''; });
    /Unable to locate package/.test(err) && !b4.hidden ? ok('a failed install is said, and can be tried again') : fail('a failed install: ' + JSON.stringify(err));
    // Refused outright: said.
    const c5 = makeCtx();
    openSettingsEditor(c5, { model: { ...base }, onApply: async () => {}, encrypted: { installed: false },
      onInstall: async () => { throw new Error('the installer is not available'); }, status: async () => ({}) });
    await installOf(c5.body).handler();
    let err5 = '';
    walk(c5.body, (n) => { if (n.attrs && n.attrs.class === 'err' && !n.hidden) err5 += n.textContent || ''; });
    /installer is not available/.test(err5) ? ok('a refusal is said') : fail('a refusal: ' + JSON.stringify(err5));
  }
  ctx = makeCtx();
  let applied = null;
  openSettingsEditor(ctx, { model: { ...base }, onApply: async (m) => { applied = m; }, encrypted: { installed: true } });
  const t2 = toggleOf(ctx.body);
  !t2.disabled && !installOf(ctx.body) ? ok('installed: the switch, and no install button') : fail('installed: ' + JSON.stringify(t2.disabled));
  t2.checked = true;
  await buttonOf(ctx.body).handler();
  applied && applied.encrypted === true ? ok('switched on, applied on') : fail('switched on: ' + JSON.stringify(applied && applied.encrypted));
}

console.log();
if (failed) { console.log(failed + ' failure(s)'); process.exit(1); }
console.log('dns settings: the minimum cache lifetime is shown, kept and checked');

/* The DHCP page (1.159.0; design/appliances.md, decisions
 * 254 and 260-261, the canvas's "DHCP").
 *
 * A sentence -- how many devices have an address, of how many there are,
 * how many always get the same one -- then tabs: Devices, a list that
 * reads as words ("aidenpc -- Robin, Windows PC -- 10.0.5.23 -- always
 * this one"), searchable, with All / Always the same / New today; and
 * Settings, the settings as rows that open the editor. A device opens a
 * drawer that says what is known and can pin it to its address. */

import { openSettingsEditor } from './settings.js';

const REFRESH_MS = 10000;
// How many rows show before "show them".
const FIRST = 25;

/* keepsWords says how long a device keeps its address: "always this one"
 * for one pinned to it; otherwise until when, in the browser's clock. */
export function keepsWords(reserved, ends, now, dateOf, timeOf) {
  if (reserved) return 'always this one';
  const at = Date.parse(ends || '');
  if (!at) return 'as long as it likes';
  const n = now || new Date();
  if (at <= n.getTime()) return 'its time is up';
  const d = new Date(at);
  /* The house's clock when the page hands it (1.207.0): dateOf is then
   * "5 Nov 2026" in it, and timeOf its hour and minute. */
  const hm = timeOf ? timeOf(d) : String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0');
  const sameDay = (a, b) => (timeOf && dateOf ? dateOf(a) === dateOf(b) : a.toDateString() === b.toDateString());
  if (sameDay(d, n)) return 'until ' + hm;
  const tomorrow = new Date(n.getTime() + 86400000);
  if (sameDay(d, tomorrow)) return 'until ' + hm + ' tomorrow';
  return 'until ' + (dateOf ? dateOf(d) : d.toDateString());
}

// ipNum orders addresses as numbers: 10.0.5.9 before 10.0.5.10.
export function ipNum(a) {
  const p = String(a || '').split('.').map(Number);
  return p.length === 4 && p.every((x) => x >= 0 && x <= 255) ? ((p[0] * 256 + p[1]) * 256 + p[2]) * 256 + p[3] : Infinity;
}

/* devicesOf joins the leases, the addresses pinned to a device, and what
 * the panel knows of each (its name here, whose it is, when first seen)
 * into the rows the page shows: one a device, pinned ones not here now
 * too. */
export function devicesOf(over, seen, owners, people, now) {
  const today = (now || new Date()).toDateString();
  const byMac = new Map();
  const nameOf = new Map((people || []).map((p) => [p.id, p.name]));
  const seenOf = new Map((seen || []).map((d) => [String(d.mac).toLowerCase(), d]));
  for (const l of (over && over.leases) || []) {
    if (!l.mac) continue;
    byMac.set(l.mac, { mac: l.mac, address: l.address, hostname: l.hostname || '', ends: l.ends, device: l.device || null, here: true });
  }
  for (const r of (over && over.reservations) || []) {
    const mac = String(r.mac || '').toLowerCase();
    const d = byMac.get(mac) || { mac, address: r.address, hostname: '', here: false, device: null };
    d.reserved = true;
    d.reservedAddress = r.address;
    d.reservedName = r.name || '';
    byMac.set(mac, d);
  }
  const out = [];
  for (const d of byMac.values()) {
    const s = seenOf.get(d.mac);
    d.name = (s && s.name) || d.reservedName || d.hostname || (d.device && d.device.kind) || d.mac;
    const owner = owners ? owners[d.mac] : undefined;
    d.person = owner ? nameOf.get(owner) || '' : '';
    d.kind = (d.device && d.device.kind) || '';
    d.newToday = !!(s && s.first_seen && new Date(s.first_seen).toDateString() === today);
    out.push(d);
  }
  out.sort((a, b) => (Number(b.newToday) - Number(a.newToday)) || (ipNum(a.address) - ipNum(b.address)) || a.mac.localeCompare(b.mac));
  return out;
}

// matches says a device answers what was typed: its name, address, hardware address, whose, what.
export function matches(d, typed) {
  const q = String(typed || '').trim().toLowerCase();
  if (!q) return true;
  return [d.name, d.address, d.mac, d.person, d.kind, d.hostname].some((v) => String(v || '').toLowerCase().includes(q));
}

export function dhcpPage(ctx) {
  const { el, clear, api } = ctx;
  const canWrite = () => !!(ctx.can && ctx.can('dns.conf.write'));

  const line = el('p', { class: 'hnline dhline', text: 'Reading the leases\u2026' });
  const head = el('div', { class: 'hnhead' }, el('h2', { class: 'hntitle', text: 'DHCP' }), ctx.help ? ctx.help() : null, line);
  const problem = el('div', { class: 'err' });
  problem.hidden = true;
  const tabs = [{ id: 'devices', title: 'Devices' }, { id: 'settings', title: 'Settings' }];
  const tabBar = el('div', { class: 'ptabs', role: 'tablist', 'aria-label': 'DHCP' });
  const panels = {};
  for (const t of tabs) panels[t.id] = el('div', { class: 'ptabpanel dnpanel', role: 'tabpanel', 'aria-label': t.title });
  ctx.root.append(el('div', { class: 'hn dnpage' }, head, problem, tabBar, panels.devices, panels.settings));

  // The Devices tab's parts, made once so typing in the search is not lost to a look.
  const search = el('input', { type: 'search', class: 'cnsearch dhsearch', placeholder: 'Search a name, an address or a hardware address',
    'aria-label': 'Search the devices', autocomplete: 'off' });
  const chips = el('div', { class: 'dhchips', role: 'group', 'aria-label': 'Which devices' });
  const list = el('div', { class: 'dhlist' });
  panels.devices.append(el('div', { class: 'cnbar' }, search, chips), list);

  const st = { over: null, seen: [], owners: null, people: [] };
  let filter = 'all';
  let showAll = false;
  let current = 'devices';

  const strong = (txt) => el('span', { class: 'hnstrong', text: txt });
  const w = (txt) => el('span', { text: txt });
  const devices = () => devicesOf(st.over, st.seen, st.owners, st.people);

  /* --- the drawer -------------------------------------------------------- */

  const applyModel = async (next) => {
    const rendered = await api('/render', { method: 'POST', body: next });
    if (!rendered.ok) throw new Error((rendered.problems || ['the configuration wouldn’t render']).join('; '));
    const got = await api('/apply', { method: 'POST', body: { body: rendered.body, model: rendered.model, note: 'edited from the DHCP page' } });
    if (got.error) throw new Error(got.error.message || got.error);
    if (got.ok === false) throw new Error(got.problem || 'the change was refused');
    refresh();
  };

  /* Pinning a device to its address, or letting it go: a change to the
   * settings, so through the same confirm as any other. */
  const pin = async (d, on) => {
    const model = st.over && st.over.model;
    if (!model) throw new Error('the settings aren’t loaded yet');
    const rest = (model.static_leases || []).filter((r) => String(r.mac).toLowerCase() !== d.mac);
    const next = { ...model, static_leases: on ? [...rest, { mac: d.mac, address: d.address, name: d.name !== d.mac ? d.name : '' }] : rest };
    await applyModel(next);
  };

  const openDevice = (d) => ctx.drawer.open(d.name, (body) => {
    const facts = [
      ['Address', d.address + (d.here ? '' : ' (not here now)')],
      ['Keeps it', keepsWords(d.reserved, d.ends, null, ctx.fmt && ctx.fmt.date, ctx.fmt && ctx.fmt.time)],
      ['Hardware address', d.mac + (d.device && d.device.private_mac ? ' \u00b7 a private one, made up for this network' : '')],
      ['What it is', [d.kind, d.device && d.device.maker].filter(Boolean).join(', ') || 'not known'],
      ['Whose', d.person || (st.people.length ? 'nobody\u2019s yet' : 'not said')],
      ['Calls itself', d.hostname || 'nothing'],
    ];
    if (d.newToday) facts.push(['First seen', 'today']);
    const said = el('p', { class: 'dim', role: 'status' });
    body.append(el('dl', { class: 'cnfacts' }, ...facts.flatMap(([k, v]) => [el('dt', { text: k }), el('dd', { text: v })])));
    if (canWrite() && d.address) {
      const words = d.reserved
        ? 'It always gets ' + d.reservedAddress + '. Let it go and it takes whichever address is free when it next asks.'
        : 'Pin it, and it gets ' + d.address + ' every time. That’s worth it for anything you forward a port to, or reach by its address.';
      body.append(el('div', { class: 'cnname' },
        el('span', { class: 'cnnamehead', text: d.reserved ? 'Always this address' : 'Always give it this address?' }),
        el('p', { class: 'dim', text: words }),
        el('div', { class: 'cnnamerow' }, ctx.button(d.reserved ? 'Let it take any address' : 'Always give it ' + d.address, async () => {
          try {
            await pin(d, !d.reserved);
            said.textContent = 'Changed. Confirm it in the band at the top, or panel undoes it in a minute.';
          } catch (err) {
            said.textContent = 'Not changed: ' + String((err && err.message) || err);
          }
        }, { busy: 'Changing\u2026' })),
        said));
    }
  });

  /* --- painting ---------------------------------------------------------- */

  const paintLine = (all) => {
    const o = st.over;
    clear(line);
    if (!o || o.unavailable) {
      line.append(w('The leases can’t be read: ' + ((o && o.unavailable) || 'the DHCP module isn’t answering') + '.'));
      return;
    }
    const here = all.filter((d) => d.here).length;
    const pinned = all.filter((d) => d.reserved).length;
    line.append(w('Giving each device an address when it joins. '), strong(here + (here === 1 ? ' device' : ' devices')),
      w((here === 1 ? ' has' : ' have') + ' one now, of the ' + (o.size || 0) + ' there are.'));
    if (pinned) line.append(w(' ' + pinned + (pinned === 1 ? ' always gets the same one.' : ' always get the same one.')));
    if (o.size && o.in_use * 10 >= o.size * 9) line.append(w(' Nearly all are given out, so new devices might soon not get one.'));
  };

  const chip = (id, label, n) => el('button', { type: 'button', class: 'dhchip' + (filter === id ? ' on' : ''), 'aria-pressed': filter === id ? 'true' : 'false',
    text: label + ' ' + n, onclick: () => { filter = id; showAll = false; paintDevices(); } });

  const row = (d) => el('button', { type: 'button', class: 'dhrow' + (d.newToday ? ' new' : ''), onclick: () => openDevice(d) },
    el('span', { class: 'grow' },
      el('span', { class: 'dhname' }, el('span', { text: d.name }), d.newToday ? el('span', { class: 'dhbadge', text: 'new today' }) : null),
      el('span', { class: 'dhsub', text: [d.person || (st.people.length && !d.person ? 'nobody\u2019s yet' : ''), d.kind].filter(Boolean).join(' \u00b7 ') || d.mac })),
    el('span', { class: 'dhaddr', text: d.address || '' }),
    el('span', { class: 'dhkeeps' + (d.reserved ? ' pinned' : ''), text: d.here || d.reserved ? keepsWords(d.reserved, d.ends, null, ctx.fmt && ctx.fmt.date, ctx.fmt && ctx.fmt.time) + (d.here ? '' : ', not here now') : '' }),
    el('span', { class: 'chev', 'aria-hidden': 'true', text: '\u203a' }));

  const paintDevices = () => {
    const all = devices();
    const pinned = all.filter((d) => d.reserved);
    const fresh = all.filter((d) => d.newToday);
    clear(chips).append(...[chip('all', 'All', all.length), pinned.length ? chip('pinned', 'Always the same', pinned.length) : null,
      fresh.length ? chip('new', 'New today', fresh.length) : null].filter(Boolean));
    if ((filter === 'pinned' && !pinned.length) || (filter === 'new' && !fresh.length)) filter = 'all';
    const pool = filter === 'pinned' ? pinned : filter === 'new' ? fresh : all;
    const shown = pool.filter((d) => matches(d, search.value));
    clear(list);
    if (!shown.length) {
      list.append(el('p', { class: 'hnquiet', text: search.value.trim() ? 'No device matches \u201c' + search.value.trim() + '\u201d.'
        : st.over && st.over.unavailable ? 'The leases can’t be read.' : 'No device has an address from this panel yet.' }));
      return;
    }
    list.append(el('div', { class: 'dhhead', 'aria-hidden': 'true' }, el('span', { class: 'grow', text: 'Device' }), el('span', { class: 'dhaddr', text: 'Address' }),
      el('span', { class: 'dhkeeps', text: 'Keeps it' }), el('span', { class: 'chev' })));
    const first = showAll || search.value.trim() ? shown : shown.slice(0, FIRST);
    list.append(...first.map(row));
    if (first.length < shown.length) {
      list.append(el('p', { class: 'dhmore' }, w((shown.length - first.length) + ' more \u00b7 '),
        el('button', { type: 'button', class: 'dnall', text: 'show them', onclick: () => { showAll = true; paintDevices(); } })));
    }
  };
  search.addEventListener('input', () => paintDevices());

  const editSettings = () => {
    const m = st.over && st.over.model;
    if (!m) return;
    openSettingsEditor(ctx, { model: m, onApply: applyModel });
  };

  const glanceRow = (label, value, open) => el('button', { type: 'button', class: 'slrow dnglance', onclick: open },
    el('span', { class: 'dnglancek', text: label }),
    el('span', { class: 'grow' }, el('span', { class: 'slname', text: value })),
    el('span', { class: 'chev', 'aria-hidden': 'true', text: '\u203a' }));

  const paintSettings = () => {
    const p = panels.settings;
    const o = st.over;
    clear(p);
    if (!o || o.unavailable) {
      p.append(el('p', { class: 'hnquiet', text: (o && o.unavailable) || 'The settings aren’t being reported.' }));
      return;
    }
    const pct = o.size ? Math.round((o.in_use / o.size) * 100) : 0;
    const hours = o.lease_hours || 0;
    const res = o.reservations || [];
    p.append(el('div', { class: 'sllist' },
      glanceRow('Addresses given', o.from ? o.from + ' \u2013 ' + o.to + ' \u00b7 ' + pct + '% in use' : 'none set', editSettings),
      glanceRow('For how long', hours + (hours === 1 ? ' hour' : ' hours') + ', then again', editSettings),
      glanceRow('Way out and names', o.router && o.router === o.dns_server ? 'through this panel, ' + o.router
        : 'way out ' + (o.router || 'not set') + ', names ' + (o.dns_server || 'not set'), editSettings),
      glanceRow('Always the same', res.length ? res.length + (res.length === 1 ? ' device' : ' devices') : 'none', editSettings),
      glanceRow('Given on', o.interface || 'no port set', editSettings)));
  };

  const show = (id) => {
    current = id;
    clear(tabBar);
    for (const t of tabs) {
      tabBar.append(el('button', { type: 'button', role: 'tab', class: 'ptab', 'aria-selected': t.id === id ? 'true' : 'false',
        text: t.title, onclick: () => show(t.id) }));
      panels[t.id].hidden = t.id !== id;
    }
    if (id === 'settings') paintSettings();
  };

  const paint = () => {
    const o = st.over;
    const full = o && o.size && o.in_use * 10 >= o.size * 9;
    if (o && o.unavailable) {
      clear(problem).append(el('span', { text: 'The leases couldn’t be read.' }), el('span', { class: 'hint', text: o.unavailable }));
      problem.hidden = false;
    } else if (full) {
      clear(problem).append(el('span', { text: 'The addresses are nearly all given out.' }),
        el('span', { class: 'hint', text: 'New devices will stop getting one. Widen the range, or shorten how long each device keeps its address.' }));
      problem.hidden = false;
    } else {
      problem.hidden = true;
    }
    paintLine(devices());
    paintDevices();
    if (current === 'settings') paintSettings();
  };

  let stopped = false;
  const refresh = async () => {
    if (stopped) return;
    const get = async (fn) => { try { return await fn(); } catch { return null; } };
    const [over, seen, people] = await Promise.all([get(() => api('/overview')),
      get(() => ctx.core('/api/net-devices')), get(() => ctx.core('/api/people'))]);
    if (stopped) return;
    st.over = over || { unavailable: 'the DHCP module isn’t answering' };
    st.seen = (seen && seen.devices) || [];
    st.people = (people && people.people) || [];
    st.owners = (people && people.owners) || null;
    paint();
  };

  show('devices');
  refresh();
  const timer = setInterval(refresh, REFRESH_MS);
  return () => {
    stopped = true;
    clearInterval(timer);
  };
}

/* The page the shell mounts: this one alone since 1.176.0 (decision 326),
 * the old DNS & DHCP page gone. */
export default function mount(ctx) {
  return dhcpPage(ctx);
}

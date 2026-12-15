/* The Network page's Devices card (1.124.0; design/appliances.md,
 * decisions 141-144 -- the operator's choice of three designs, "A").
 *
 * "Devices on the LAN" and "Connections" as one card: four tiles for the
 * line (download, upload, connections, online), each with its last hour,
 * and one row per device, by name, busiest now first -- what it is using
 * now, its last hour, and its connections. A row opens a drawer with the
 * rest: its addresses, its hardware address, what it probably is, and its
 * hour in full.
 *
 * Fed by /pulse (cmd/panel-mod-net-linux/pulse.go), which the net daemon
 * keeps whether or not anybody is looking -- the graphs are full the
 * moment the page opens -- and by the panel's record of every device it
 * has seen (/api/net-devices), for those that are not online now.
 *
 * Rates are bytes a second from the daemon, shown in bits (fmt.rate);
 * -1 in a series is a reading with nothing in it, drawn as a gap. */

import { priorityBadge, priorityPart } from './shaping.js';
import { nameOf, kindText, nameForm, findDrawer } from './naming.js';
import { sortingPart, placePart } from './sorting.js';

// A series' values as the sparkline takes them: null where there was nothing.
const gaps = (series) => (series || []).map((v) => (typeof v === 'number' && v >= 0 ? v : null));

// The newest reading, or null.
const now = (series) => {
  const s = series || [];
  const v = s.length ? s[s.length - 1] : -1;
  return typeof v === 'number' && v >= 0 ? v : null;
};

/* The highest reading of the hour, and when: the reading's place counted
 * back from `at` (the newest, Unix seconds) by `every`. */
export function peakOf(series, at, every) {
  const s = series || [];
  let best = -1;
  let idx = -1;
  s.forEach((v, i) => { if (typeof v === 'number' && v > best) { best = v; idx = i; } });
  if (idx < 0 || best <= 0) return null;
  return { value: best, at: at - (s.length - 1 - idx) * every };
}

// Bytes moved over the hour: each reading's rate times its interval.
export function movedOf(series, every) {
  let sum = 0;
  let any = false;
  for (const v of series || []) {
    if (typeof v === 'number' && v >= 0) { sum += v * every; any = true; }
  }
  return any ? sum : null;
}

/* Busiest now first: what it is moving now, then its connections, then
 * its name -- so rows that are equally quiet hold still. */
export function busiestFirst(devices) {
  const load = (d) => (now(d.down) || 0) + (now(d.up) || 0);
  const name = (d) => (d.name || d.mac || '').toLowerCase();
  return [...(devices || [])].sort((a, b) =>
    (load(b) - load(a)) || ((b.connections || 0) - (a.connections || 0)) || name(a).localeCompare(name(b)));
}

/* Most data this month first (1.206.0): down and up together, then busiest
 * now. use is /api/device-data's devices, by hardware address. */
export function mostDataFirst(devices, use) {
  const total = (d) => { const u = (use || {})[d.mac]; return u ? (u.down || 0) + (u.up || 0) : 0; };
  const ordered = busiestFirst(devices);
  return ordered.map((d, i) => [d, i]).sort((a, b) => (total(b[0]) - total(a[0])) || (a[1] - b[1])).map(([d]) => d);
}

/* An amount of data as a provider counts it (1.206.0): in thousands, with
 * a space -- "63 GB", "4.2 GB", "820 MB" -- as a bill or a phone's data
 * screen says it, not the page's binary "63G". */
export function dataWords(n) {
  const u = ['B', 'kB', 'MB', 'GB', 'TB'];
  let v = Math.max(0, Number(n) || 0);
  let i = 0;
  while (v >= 1000 && i < u.length - 1) { v /= 1000; i++; }
  return (i === 0 ? Math.round(v) : Number(v.toFixed(v < 10 ? 1 : 0))) + ' ' + u[i];
}

const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
// "Nov", or "Nov 2025" for a month of another year than `thisMonth` (YYYY-MM).
export function monthWords(month, thisMonth) {
  const [y, m] = String(month).split('-').map(Number);
  return MONTHS[(m || 1) - 1] + (thisMonth && Number(String(thisMonth).slice(0, 4)) !== y ? ' ' + y : '');
}

/* deviceMatches says whether a device answers a search (1.199.7): its
 * name (given or its own), its kind and maker, any of its addresses, or
 * its hardware address -- written with colons, dashes or nothing between
 * ("aabbcc", "aa-bb-cc"), any part of it. Every word has to be found. */
export function deviceMatches(d, q, labels) {
  const t = String(q || '').trim().toLowerCase();
  if (!t || !d) return true;
  const mac = String(d.mac || '').toLowerCase();
  const bare = mac.replace(/[^0-9a-f]/g, '');
  const addrs = (d.addresses || []).map((a) => String((a && a.addr) || a || '').toLowerCase());
  if (d.last_addr) addrs.push(String(d.last_addr).toLowerCase());
  const l = (labels || {})[d.mac] || {};
  const dev = d.device || {};
  const words = [l.name, d.name, l.kind, dev.kind, dev.maker].filter(Boolean).join(' ').toLowerCase();
  return t.split(/\s+/).every((w) => {
    if (mac.includes(w) || addrs.some((a) => a.includes(w)) || words.includes(w)) return true;
    // A hardware address typed another way: hex digits only, at least two bytes' worth.
    const hex = w.replace(/[^0-9a-f]/g, '');
    return /^[0-9a-f:-]+$/.test(w) && hex.length >= 4 && bare.includes(hex);
  });
}

/* asleepRow is a known device not online now as a row of the list, when a
 * search finds it: its last address, no figures. */
export function asleepRow(k) {
  return { mac: k.mac, name: k.name || '', addresses: k.last_addr ? [{ addr: k.last_addr }] : [],
    last_addr: k.last_addr || '', last_seen: k.last_seen || '', device: k.device || null, asleep: true };
}

/* Known devices not online: the panel's record of every device it has
 * seen, less those in this reading. Most recently seen first. */
export function asleep(known, online) {
  const here = new Set((online || []).map((d) => d.mac));
  return (known || [])
    .filter((k) => k.mac && !here.has(k.mac))
    .sort((a, b) => String(b.last_seen || '').localeCompare(String(a.last_seen || '')));
}

/* seenWords is when a device away was last seen (1.224.0): "today 14:02",
 * "yesterday 21:40", a weekday within the week, else the date. */
export function seenWords(iso, now = new Date()) {
  const t = new Date(iso);
  if (!iso || isNaN(t)) return '';
  const hm = t.getHours() + ':' + String(t.getMinutes()).padStart(2, '0');
  const day = (d) => new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime();
  const days = Math.round((day(now) - day(t)) / 86400000);
  if (days <= 0) return 'today ' + hm;
  if (days === 1) return 'yesterday ' + hm;
  if (days < 7) return t.toLocaleDateString('en-GB', { weekday: 'long' });
  return t.toLocaleDateString('en-GB', { day: 'numeric', month: 'long', year: t.getFullYear() === now.getFullYear() ? undefined : 'numeric' });
}

// WEEK_DAYS is how far back "Seen this week" goes, as the app's (1.224.0).
export const WEEK_DAYS = 7;

/* seenThisWeek is the devices away that were seen in the last week, most
 * recently seen first (asleep's order). */
export function seenThisWeek(away, now = new Date(), days = WEEK_DAYS) {
  const from = now.getTime() - days * 86400000;
  return (away || []).filter((k) => k.last_seen && new Date(k.last_seen).getTime() >= from);
}

// The fold, remembered in this browser; folded where it can't be.
const FOLD_KEY = 'panel.devices.week';
export function weekOpen() {
  try { return localStorage.getItem(FOLD_KEY) === 'open'; } catch { return false; }
}
function rememberWeek(open) {
  try { localStorage.setItem(FOLD_KEY, open ? 'open' : 'closed'); } catch { /* this browser keeps nothing */ }
}

/* What a device probably is, as the line under its name. Not the maker
 * twice (1.91.9); the hover says where each came from. */
export const deviceLine = (node, d) => {
  const parts = [];
  if (d && d.kind) parts.push(d.kind);
  const makerWord = d && d.maker ? d.maker.split(' ')[0].toLowerCase() : '';
  const named = makerWord && d.kind && d.kind.toLowerCase().includes(makerWord);
  if (d && d.maker && !named) parts.push(d.maker);
  else if (d && d.private_mac) parts.push('private address');
  const text = parts.join(' · ');
  const why = !d ? [] : [
    d.kind ? 'Guessed from ' + d.kind_basis + '.' : '',
    d.maker ? 'Maker from its hardware address.' : '',
    d.private_mac ? 'It uses a random hardware address, which names no maker.' : '',
  ];
  const title = why.filter(Boolean).join(' ');
  if (node.textContent !== text) node.textContent = text;
  if (node.title !== title) node.title = title;
  node.hidden = !text;
};

/* Where a device is on the Wi-Fi (1.196.0, decision 389): the access
 * point, or this panel's own Wi-Fi, the network and its band, and the
 * signal in a word -- the Wi-Fi page's words. null: not on the Wi-Fi the
 * panel knows of (a cable, or an access point it does not look after). */
export function signalWord(dbm) {
  if (typeof dbm !== 'number' || dbm >= 0) return '';
  if (dbm >= -55) return 'strong';
  if (dbm >= -67) return 'good';
  if (dbm >= -75) return 'fair';
  return 'weak';
}

export function viaWords(p) {
  if (!p) return null;
  const where = p.own ? 'this panel\u2019s Wi-Fi' : p.via || 'an access point';
  const net = [p.network ? '\u201c' + p.network + '\u201d' : '', p.band ? p.band + ' GHz' : ''].filter(Boolean).join(' ');
  const sig = signalWord(p.signal_dbm);
  return {
    line: ['on ' + where, net, sig ? sig + ' signal' : ''].filter(Boolean).join(' \u00b7 '),
    weak: sig === 'weak',
    facts: [
      ['Wi-Fi', [where, net].filter(Boolean).join(', ')],
      ...(sig ? [['Signal', sig + ' (' + String(p.signal_dbm).replace('-', '\u2212') + ' dBm)']] : []),
    ],
  };
}

const clock = (unixSec) => new Date(unixSec * 1000)
  .toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });

export function devicesCard(ctx) {
  const { el, clear, fmt } = ctx;
  const setText = (node, s) => { if (node.textContent !== s) node.textContent = s; };
  const rateText = (v) => (v === null ? '–' : v === 0 ? 'idle' : fmt.rate(v));

  /* --- the tiles ---------------------------------------------------------- */
  const tile = (label, cls) => {
    const t = {
      big: el('span', { class: 'devbig ' + (cls || '') }),
      spark: el('div', { class: 'devspark' }),
      foot: el('span', { class: 'devfoot' }),
    };
    t.node = el('div', { class: 'devtile' },
      el('span', { class: 'devlabel', text: label }), t.big, t.spark, t.foot);
    return t;
  };
  const tDown = tile('Download now', 'down');
  const tUp = tile('Upload now', 'up');
  const tConn = tile('Connections');
  const tOn = tile('Online');
  const dots = el('div', { class: 'devdots' });
  tOn.spark.append(dots);

  const note = el('span', { class: 'dim' });
  /* "Find a device…" (1.197.0): which row is which, for who may name them. */
  const mayName = Boolean(ctx.can && ctx.can('core.user.write'));
  const findBtn = mayName ? el('button', { type: 'button', class: 'btn quiet devfind', text: 'Find a device\u2026',
    onclick: () => findDrawer(ctx, { named: (mac, current) => namedPart(mac, current) }) }) : null;
  const rows = el('div', { class: 'devrows' });
  const foot = el('p', { class: 'devhint dim' });
  /* "Seen this week" (1.224.0; the operator: "Sometimes I want to remove
   * or reassign a device that is offline, or just see when was the last
   * time it was online"): the devices away seen in the last 7 days, under
   * those online, folded until opened -- as the app's. */
  let weekIsOpen = weekOpen();
  const weekBtn = el('button', { type: 'button', class: 'devweek', 'aria-expanded': String(weekIsOpen), hidden: true });
  const weekRows = el('div', { class: 'devrows devweekrows', hidden: !weekIsOpen });
  weekBtn.addEventListener('click', () => {
    weekIsOpen = !weekIsOpen;
    rememberWeek(weekIsOpen);
    weekBtn.setAttribute('aria-expanded', String(weekIsOpen));
    if (last) paint(last);
  });
  /* Search (1.199.7): by name, hardware address or IP address, the
   * devices asleep included -- a PC that's off is still found, with the
   * address it last had. */
  const search = el('input', { type: 'search', class: 'cnsearch devsearch', autocomplete: 'off', spellcheck: 'false',
    placeholder: 'Search by name, MAC or IP address', 'aria-label': 'Search the devices' });
  search.addEventListener('input', () => { if (last) paint(last); });
  /* Data use this month (1.206.0): a column, and an order -- busiest now,
   * or most data this month. */
  const order = el('select', { class: 'devorder', 'aria-label': 'Order' },
    el('option', { value: 'now', text: 'Busiest now first' }),
    el('option', { value: 'month', text: 'Most data this month first' }));
  order.addEventListener('change', () => { if (last) paint(last); });
  let monthUse = {};
  const readMonth = () => ctx.core('/api/device-data').then((got) => {
    monthUse = (got && got.devices) || {};
    if (last) paint(last);
  }).catch(() => {});
  const monthText = (mac) => {
    const u = monthUse[mac];
    return u && (u.down || u.up) ? dataWords((u.down || 0) + (u.up || 0)) : '–';
  };
  /* New devices (1.199.0, sorting.js): "needs a look" above the list, for
   * who may sort them; a grey "New" beside the name for everyone who may
   * read them. */
  let places = null;
  const placeRow = (mac) => (places && places.devices ? places.devices.find((x) => x.mac === mac) : null);
  const describe = (mac) => {
    const d = ((last && last.devices) || []).find((x) => x.mac === mac)
      || ((known && known.devices) || []).find((x) => x.mac === mac) || { mac };
    const g = d.device ? [d.device.kind, d.device.maker].filter(Boolean).join(' · ') : '';
    const row = placeRow(mac);
    return { name: nameOf(labels, d) || d.name || (row && row.name) || '', guess: g, kind: (labels[mac] || {}).kind || '' };
  };
  const sort = mayName ? sortingPart(ctx, () => readPlaces()) : null;
  const badgeNew = (r) => {
    const p = placeRow(r.device.mac);
    const state = p ? p.state : 'sorted';
    r.newBadge.hidden = state === 'sorted';
    setText(r.newBadge, state === 'new' ? 'New' : 'Unsorted');
    r.classList.toggle('devgrey', state !== 'sorted');
  };
  const markNew = () => {
    for (const r of rows.children || []) if (r.newBadge && r.device) badgeNew(r);
  };
  const readPlaces = () => ctx.core('/api/device-places').then((got) => {
    places = got && !got.unavailable ? got : null;
    if (sort) sort.paint(places, describe);
    markNew();
  }).catch(() => {});
  const node = el('div', { class: 'panelcard' },
    el('div', { class: 'head' },
      el('span', { text: 'Devices' }), el('span', { class: 'spacer' }), note, findBtn),
    el('div', { class: 'devtiles' }, tDown.node, tUp.node, tConn.node, tOn.node),
    sort ? sort.node : '',
    el('div', { class: 'devsearchbar' }, search, order),
    el('div', { class: 'devcols' },
      el('span', { text: 'Device' }), el('span', { text: 'Now' }),
      el('span', { text: 'Last hour' }), el('span', { class: 'right', text: 'Connections' }), el('span', { class: 'right', text: 'This month' })),
    rows, weekBtn, weekRows, foot);
  rows.append(el('p', { class: 'dim devempty', text: 'Reading the devices…' }));

  /* Which devices are paused (1.136.0, decision 193): an amber "Paused"
   * beside the name in the list, for who may pause. Read with the
   * readings, at most every 15 seconds, and again after the drawer
   * pauses or resumes one. */
  let paused = new Set();
  let pausedAt = 0;
  const markPaused = () => {
    for (const r of rows.children || []) {
      if (r.pauseBadge && r.device) r.pauseBadge.hidden = !paused.has(r.device.mac);
    }
  };
  /* And each device's priority on the line (1.149.0, decision 228): a
   * "High", "Low" or "Boosted" beside its name, read with the pauses. */
  let shaping = null;
  const markPriority = () => {
    for (const r of rows.children || []) {
      if (!r.prioBadge || !r.device) continue;
      const b = priorityBadge(shaping, r.device.mac);
      r.prioBadge.hidden = !b;
      if (b) {
        r.prioBadge.className = b.cls;
        setText(r.prioBadge, b.text);
      }
    }
  };
  const readShaping = () => {
    return ctx.core('/api/shaping').then((st) => {
      shaping = st && st.available !== false ? st : null;
      markPriority();
    }).catch(() => {});
  };
  const readPaused = () => {
    readShaping();
    readMonth();
    readWifi();
    readLabels();
    readPlaces();
    pausedAt = Date.now();
    if (!ctx.can || !ctx.can('core.device.pause')) return Promise.resolve();
    return ctx.core('/api/device-pause').then((st) => {
      paused = new Set(st && st.available ? (st.paused || []).map((x) => x.mac) : []);
      markPaused();
    }).catch(() => {});
  };

  /* Which Wi-Fi each device is on (1.196.0): read with the pauses, at most
   * every 15 seconds; a line under the name, and facts in the drawer. */
  let wifi = {};
  const markWifi = () => {
    for (const r of rows.children || []) {
      if (r.viaLine && r.device) paintVia(r.viaLine, wifi[r.device.mac]);
    }
  };
  const paintVia = (node, p) => {
    const w = viaWords(p);
    node.hidden = !w;
    setText(node, w ? w.line : '');
    node.classList.toggle('amber', Boolean(w && w.weak));
  };
  const readWifi = () => ctx.core('/api/wifi-devices').then((got) => {
    wifi = (got && got.devices) || {};
    markWifi();
  }).catch(() => {});

  /* The names and kinds given (1.197.0): read with the pauses, and again
   * when one is saved; a row says the given name, and the kind given in
   * place of the guess. */
  let labels = {};
  let kinds = [];
  const readLabels = () => ctx.core('/api/device-labels').then((got) => {
    labels = (got && got.labels) || {};
    kinds = (got && got.kinds) || [];
    if (last) paint(last);
  }).catch(() => {});
  const paintKind = (node, d) => {
    const t = kindText(labels, kinds, d);
    if (!t) { deviceLine(node, d.device); return; }
    setText(node, t);
    node.title = 'Given on this panel.';
    node.hidden = false;
  };
  // A device's name and kind, then whose it is: the drawer's top, and what follows a device found.
  const namedPart = (mac, current) => el('div', {},
    nameForm(ctx, mac, current || labels[mac] || {}, kinds, () => readLabels()), belongsTo(mac) || '');

  let known = null;  // the panel's record, when it could be read
  let last = null;   // the last /pulse
  let openMac = '';  // the device whose drawer is open
  let drawerBody = null;

  /* --- a device's drawer -------------------------------------------------- */
  const paintDetail = (body, d, got) => {
    const every = got.every || 10;
    const stat = (label, value, cls) => el('div', { class: 'devstat' },
      el('span', { class: 'devlabel', text: label }),
      el('span', { class: 'devbig ' + (cls || ''), text: value }));
    const movedDown = movedOf(d.down, every);
    const movedUp = movedOf(d.up, every);
    const addrs = (d.addresses || []).map((a) => a.addr);
    const kind = el('span');
    paintKind(kind, d);
    const dev = d.device || {};
    const rows2 = [
      ['Addresses', addrs.length ? el('div', {}, ...addrs.map((a) => el('div', {}, el('code', { text: a })))) : '–'],
      ['Hardware address', el('code', { text: d.mac })],
    ];
    if (dev.kind) rows2.push(['Probably', dev.kind + ', from ' + dev.kind_basis]);
    if (dev.maker) rows2.push(['Maker', dev.maker + ', from its hardware address']);
    else if (dev.private_mac) rows2.push(['Maker', 'not known, it uses a random hardware address']);
    if (d.name) rows2.push(['Its name', d.name + ' (what it calls itself)']);
    const vpn = addrs.map((a) => overVPN[a]).find(Boolean);
    if (vpn) rows2.push(['Goes out over', 'the VPN tunnel ' + vpn]);
    const via = viaWords(wifi[d.mac]);
    if (via) {
      rows2.push(...via.facts);
      if (wifi[d.mac].connected_sec && fmt.duration) rows2.push(['On the Wi-Fi for', fmt.duration(wifi[d.mac].connected_sec)]);
    }
    clear(body).append(
      kind.textContent ? el('p', { class: 'lede', text: kind.textContent }) : '',
      el('div', { class: 'devstats' },
        stat('Download', rateText(now(d.down)), 'down'),
        stat('Upload', rateText(now(d.up)), 'up'),
        stat('Connections', String(d.connections || 0))),
      el('div', { class: 'devlabel', text: 'Download, the last hour' }),
      el('div', { class: 'devspark tall' }, ctx.spark(gaps(d.down), { height: 72, zero: true, kind: 'down', label: 'Download, the last hour' })),
      el('div', { class: 'devlabel', text: 'Upload, the last hour' }),
      el('div', { class: 'devspark tall' }, ctx.spark(gaps(d.up), { height: 72, zero: true, kind: 'up', label: 'Upload, the last hour' })),
      el('p', { class: 'dim', text: movedDown === null
        ? 'Its traffic isn’t being counted.'
        : 'In the hour: ' + fmt.bytes(movedDown) + ' down, ' + fmt.bytes(movedUp || 0) + ' up.' }),
      el('dl', { class: 'devfacts' }, ...rows2.flatMap(([k, v]) => [
        el('dt', { text: k }),
        el('dd', {}, typeof v === 'string' ? el('span', { text: v }) : v)])));
  };

  /* "Belongs to" (1.125.0; decisions 145-151): whose device this is, for
   * the household page's "At home now". At the top of the drawer and
   * built once, so a reading arriving does not reset a choice being made;
   * for whoever may change accounts (core.user.write), as people are kept
   * beside them. A device given to nobody belongs to the house. */
  const belongsTo = (mac) => {
    if (!ctx.can || !ctx.can('core.user.write')) return null;
    const sel = el('select', { class: 'devownersel', 'aria-label': 'Belongs to', disabled: true },
      el('option', { value: '0', text: 'The house' }));
    const said = el('span', { class: 'dim devownersaid', role: 'status' });
    ctx.core('/api/people').then((pp) => {
      const people = (pp && pp.people) || [];
      for (const p of people) sel.append(el('option', { value: String(p.id), text: p.name }));
      sel.value = String(((pp && pp.owners) || {})[mac] || 0);
      sel.disabled = false;
      if (!people.length) setText(said, 'Add the people who live here on the Accounts page.');
    }).catch((e) => setText(said, e.message));
    sel.addEventListener('change', async () => {
      sel.disabled = true;
      try {
        const out = await ctx.core('/api/device-owner', { method: 'POST', body: { mac, person_id: Number(sel.value) } });
        if (!out || !out.ok) throw new Error((out && out.problem) || 'refused');
        setText(said, 'Saved.');
      } catch (e) {
        setText(said, e.message);
      }
      sel.disabled = false;
    });
    return el('div', { class: 'devowner' }, el('label', { class: 'devlabel', text: 'Belongs to' }), sel, said);
  };

  /* "Internet" (1.133.0; decisions 178-181): the device's internet
   * paused -- for half an hour, an hour, until 07:00 or until resumed --
   * or resumed, for whoever may pause any device (administrators). Only
   * on a machine that routes the LAN's devices: elsewhere nothing shows. */
  /* The device's internet (1.133.0; drawn as the panel app draws it at
   * 1.135.3): "Internet", then "On" and Pause…, which asks how long in a
   * sheet; or an amber badge, "Paused until 21:30", and Resume. */
  const pausePart = (mac, name) => {
    if (!ctx.can || !ctx.can('core.device.pause')) return null;
    const box = el('div', { class: 'devpause', hidden: true });
    const paint = (st, said) => {
      clear(box);
      if (!st || !st.available) { box.hidden = true; return; }
      box.hidden = false;
      const p = (st.paused || []).find((x) => x.mac === mac);
      const state = el('div', { class: 'devpausestate' });
      if (p) {
        state.append(el('span', { class: 'pbadge', text: 'Paused ' + pauseUntilWords(p.until) }),
          el('button', { type: 'button', class: 'presume', text: 'Resume',
            onclick: (e) => { e.target.disabled = true; act({ mac, resume: true }); } }));
      } else {
        state.append(el('span', { class: 'pon', text: 'On' }),
          el('button', { type: 'button', class: 'ppauselink', text: 'Pause\u2026',
            onclick: () => ctx.choose({
              title: 'Pause ' + (name || 'this device') + '\u2019s internet?',
              sub: 'It reaches the other devices at home, not the internet.',
              choices: pauseChoices(new Date()).map((c) => ({ label: c.label, run: () => act({ mac, until: c.until }) })),
            }) }));
      }
      box.append(el('div', { class: 'devpauserow' }, el('span', { class: 'devpausename', text: 'Internet' }), state),
        el('p', { class: 'dim devpausenote', text: 'The router drops what it sends to the internet. At home, it can still reach the other devices.' }));
      if (said) box.append(el('p', { class: 'dim devownersaid', role: 'status', text: said }));
    };
    const load = (said) => ctx.core('/api/device-pause').then((st) => paint(st, said)).catch(() => paint(null));
    const act = async (body) => {
      let said = '';
      try {
        const out = await ctx.core('/api/device-pause', { method: 'POST', body });
        if (!out || out.ok === false) said = (out && out.problem) || 'refused';
      } catch (e) {
        said = e.message;
      }
      await load(said);
      await readPaused();
    };
    load('');
    return box;
  };

  /* Never the internet (1.198.1, decision 398): a camera, a plug that
   * should not call home. Off until switched on again, whatever network
   * the device is on; at home it still answers. And for a device on the
   * Isolated network, its exceptions: the home devices it may reach. */
  const offlinePart = (d, name) => {
    if (!ctx.can || !ctx.can('core.device.pause')) return null;
    const mac = d.mac;
    const box = el('div', { class: 'devoffline', hidden: true });
    const mayFw = Boolean(ctx.can('fw.ruleset.write'));
    const v4 = (d.addresses || []).map((a) => a.addr).find((a) => /^\d+\.\d+\.\d+\.\d+$/.test(a || '')) || '';
    const paint = (st, said) => {
      clear(box);
      if (!st || !st.available) { box.hidden = true; return; }
      box.hidden = false;
      const off = (st.offline || []).some((x) => x.mac === mac);
      box.append(el('div', { class: 'devpauserow' }, el('span', { class: 'devpausename', text: 'Never the internet' }),
        el('div', { class: 'devpausestate' },
          el('span', { class: off ? 'pbadge' : 'pon', text: off ? 'No internet' : 'Off' }),
          el('button', { type: 'button', class: 'ppauselink', text: off ? 'Give it back' : 'Take it away\u2026',
            onclick: (e) => {
              if (off) { e.target.disabled = true; act('/api/device-internet', { mac, off: false }); return; }
              ctx.choose({
                title: 'No internet for ' + (name || 'this device') + '?',
                sub: 'Until you turn it back on, nothing it sends reaches the internet. At home, it still works.',
                choices: [{ label: 'Take its internet away', run: () => act('/api/device-internet', { mac, off: true }) }],
              });
            } }))));
      const sub = st.isolated ? st.isolated.split('/')[0].replace(/\.\d+$/, '.') : '';
      if (sub && v4.startsWith(sub)) {
        const mine = (st.allow || []).filter((x) => x.mac === mac);
        const list = el('div', { class: 'devallow' }, el('span', { class: 'devlabel', text: 'May reach at home' }));
        if (!mine.length) list.append(el('p', { class: 'dim', text: 'Nothing: it is on the Isolated network.' }));
        for (const a of mine) {
          list.append(el('div', { class: 'devpauserow', 'data-allow': a.to },
            el('span', { text: (a.name ? a.name + ' · ' : '') + a.to }),
            mayFw ? el('button', { type: 'button', class: 'presume', text: 'Remove',
              onclick: (e) => { e.target.disabled = true; act('/api/networks/allow', { mac, to: a.to, on: false }); } }) : ''));
        }
        if (mayFw) {
          const home = ((last && last.devices) || []).map((x) => ({ x, ip: (x.addresses || []).map((a) => a.addr).find((a) => /^\d+\.\d+\.\d+\.\d+$/.test(a || '') && !a.startsWith(sub)) }))
            .filter((h) => h.ip && !mine.some((a) => a.to === h.ip));
          if (home.length) {
            const sel = el('select', { 'aria-label': 'A home device it may reach' },
              el('option', { value: '', text: 'Let it reach\u2026' }),
              ...home.map((h) => el('option', { value: h.ip, text: (nameOf(labels, h.x) || h.x.mac) + ' · ' + h.ip })));
            sel.addEventListener('change', () => {
              const h = home.find((y) => y.ip === sel.value);
              if (h) return act('/api/networks/allow', { mac, to: h.ip, name: nameOf(labels, h.x) || '', on: true });
              return null;
            });
            list.append(sel, el('p', { class: 'dim', text: 'This works by address. Give that device a fixed address on the DHCP page, so the exception keeps finding it.' }));
          }
        }
        box.append(list);
      }
      if (said) box.append(el('p', { class: 'dim devownersaid', role: 'status', text: said }));
    };
    const load = (said) => ctx.core('/api/device-internet').then((st) => paint(st, said)).catch(() => paint(null));
    const act = async (path, body) => {
      let said = '';
      try {
        const out = await ctx.core(path, { method: 'POST', body });
        if (!out || out.ok === false) said = (out && out.problem) || 'refused';
      } catch (e) {
        said = e.message;
      }
      await load(said);
    };
    load('');
    return box;
  };

  /* Ads and trackers (1.201.0, decision 406): blocked for everybody when
   * the blocklists are on; a device that breaks on them is let through,
   * by its hardware address, whatever address it gets. Shown only where
   * Unbound answers DNS, the only place it can work. */
  const adblockPart = (d, name) => {
    if (!ctx.can || !ctx.can('core.device.pause')) return null;
    const mac = d.mac;
    const box = el('div', { class: 'devadblock', hidden: true });
    const paint = (st, said) => {
      clear(box);
      if (!st || !st.available) { box.hidden = true; return; }
      box.hidden = false;
      const through = (st.exempt || []).some((x) => x.mac === mac);
      box.append(el('div', { class: 'devpauserow' }, el('span', { class: 'devpausename', text: 'Ads and trackers' }),
        el('div', { class: 'devpausestate' },
          el('span', { class: through ? 'pbadge' : 'pon', text: through ? 'Not blocked' : 'Blocked' }),
          el('button', { type: 'button', class: 'ppauselink', text: through ? 'Block them again' : 'Don’t block ads for this device',
            onclick: (e) => {
              e.target.disabled = true;
              act({ mac, through: !through });
            } }))));
      if (through) box.append(el('p', { class: 'dim', text: (name || 'This device') + ' gets every name, even the ones on your blocklists. Everything else still gets them blocked.' }));
      if (said) box.append(el('p', { class: 'dim devownersaid', role: 'status', text: said }));
    };
    const load = (said) => ctx.core('/api/device-adblock').then((st) => paint(st, said)).catch(() => paint(null));
    const act = async (body) => {
      let said = '';
      try {
        const out = await ctx.core('/api/device-adblock', { method: 'POST', body });
        if (!out || out.ok === false) said = (out && out.problem) || 'refused';
      } catch (e) {
        said = e.message;
      }
      await load(said);
    };
    load('');
    return box;
  };

  /* A device's data use (1.206.0): this month, and the last twelve, down
   * and up. Read once when the drawer opens. */
  const dataPart = (mac) => {
    const box = el('div', { class: 'devdata' }, el('span', { class: 'devlabel', text: 'Data use' }),
      el('p', { class: 'dim', text: 'Reading…' }));
    ctx.core('/api/device-data/' + String(mac).toLowerCase()).then((got) => {
      const months = (got && got.months) || [];
      const cur = months[months.length - 1] || { down: 0, up: 0 };
      const max = Math.max(1, ...months.map((m) => (m.down || 0) + (m.up || 0)));
      clear(box).append(el('span', { class: 'devlabel', text: 'Data use' }),
        el('p', { class: 'devdatanow' }, el('strong', { text: dataWords((cur.down || 0) + (cur.up || 0)) }),
          el('span', { class: 'dim', text: ' this month · ↓ ' + dataWords(cur.down || 0) + ' down, ↑ ' + dataWords(cur.up || 0) + ' up' })),
        el('div', { class: 'devmonths', role: 'list', 'aria-label': 'Data use, the last twelve months' },
          ...months.slice().reverse().map((m) => {
            const all = (m.down || 0) + (m.up || 0);
            const words = monthWords(m.month, got.month);
            const dFill = el('span', { class: 'fill down' });
            const uFill = el('span', { class: 'fill up' });
            dFill.style.width = ((m.down || 0) / max * 100).toFixed(1) + '%';
            uFill.style.width = ((m.up || 0) / max * 100).toFixed(1) + '%';
            return el('div', { class: 'devmonth', role: 'listitem', 'aria-label': words + ': ' + (all ? dataWords(all) : 'nothing counted') },
              el('span', { class: 'devmonthname', text: words }),
              el('span', { class: 'devbar devmonthbar' }, dFill, uFill),
              el('span', { class: 'devmonthval', text: all ? dataWords(all) : '–' }));
          })),
        el('p', { class: 'dim devdatanote', text: 'What it sent and got through the router. Copying to another device at home isn’t counted.'
          + (got.counting_since ? ' Counted since ' + dayWords(got.counting_since) + '.' : '') }));
    }).catch((e) => { clear(box).append(el('span', { class: 'devlabel', text: 'Data use' }), el('p', { class: 'dim', text: e.message })); });
    return box;
  };
  const dayWords = (day) => {
    const [y, m, dd] = String(day).split('-').map(Number);
    return dd + ' ' + MONTHS[(m || 1) - 1] + ' ' + y;
  };

  /* Which VPN tunnel each address goes over (1.211.0), read when a drawer
   * opens: a fact in it. Nothing when the VPN is off or can't be read. */
  let overVPN = {};
  const readVPN = () => ctx.core('/api/m/vpn/tunnels').then((got) => {
    const m = {};
    for (const t of (got && got.tunnels) || []) {
      for (const a of t.addresses || []) m[a] = t.label || t.tunnel;
    }
    overVPN = m;
  }).catch(() => { overVPN = {}; });

  /* A device away (1.224.0): when it was last and first seen, where, and
   * its hardware address -- in place of the hour, which it has none of. */
  const awayPart = (d) => {
    const k = (known || []).find((x) => x.mac === d.mac) || d;
    const facts = [['Last seen', seenWords(k.last_seen) || '–'], ['Last address', k.last_addr || '–'],
      ['First seen', seenWords(k.first_seen) || '–'], ['Hardware address', el('code', { text: d.mac })]];
    return el('dl', { class: 'devfacts devaway' }, ...facts.flatMap(([t, v]) => [
      el('dt', { text: t }), el('dd', {}, typeof v === 'string' ? el('span', { text: v }) : v)]));
  };

  /* Forget this device (1.224.0): for one that's gone, for who may give
   * devices to people. Asks first, saying what goes. */
  const forgetPart = (d, name) => {
    if (!mayName) return '';
    const said = el('p', { class: 'dim', role: 'status' });
    const called = name || 'this device';
    const ask = el('div', { class: 'devforgetask', hidden: true },
      el('p', { text: 'Forget ' + called + '? Its name, whose it is, where it belongs, its rules and its reserved address go.' }),
      el('div', { class: 'fwactions' },
        ctx.button('Forget it', async () => {
          setText(said, '');
          const out = await ctx.core('/api/device-forget', { method: 'POST', body: { mac: d.mac } });
          if (!out || out.ok === false || out.error) {
            setText(said, (out && (out.problem || out.error)) || 'It could not be forgotten.');
            return;
          }
          known = (known || []).filter((k) => k.mac !== d.mac);
          ctx.drawer.close();
          readLabels();
          readPlaces();
          if (last) paint(last);
        }, { class: 'danger fill', busy: 'Forgetting…' }),
        el('button', { type: 'button', class: 'btn quiet', text: 'Keep it', onclick: () => { ask.hidden = true; open.hidden = false; } })));
    const open = el('button', { type: 'button', class: 'btn danger', text: 'Forget ' + called + '\u2026',
      onclick: () => { ask.hidden = false; open.hidden = true; } });
    return el('div', { class: 'devforget' },
      el('h4', { class: 'devlabel', text: 'Forget this device' }),
      el('p', { class: 'dim', text: 'For a device that’s gone: sold, broken, or a visitor’s that won’t be back. '
        + 'Its data use stays in the totals. If it ever comes back, it shows up as New.' }),
      open, ask, said);
  };

  const openDevice = (d) => {
    if (d.asleep) {
      openMac = '';
      drawerBody = null;
      ctx.drawer.open(nameOf(labels, d) || d.mac, (body) => {
        body.append(awayPart(d), mayName ? nameForm(ctx, d.mac, labels[d.mac] || {}, kinds, () => readLabels()) : '',
          belongsTo(d.mac) || '', placePart(ctx, d.mac, placeRow(d.mac), () => readPlaces(), !!(places && places.moves)),
          pausePart(d.mac, nameOf(labels, d)), offlinePart(d, nameOf(labels, d)), forgetPart(d, nameOf(labels, d)));
      });
      return;
    }
    openMac = d.mac;
    readVPN().then(() => { if (openMac === d.mac && drawerBody && last) paintDetail(drawerBody, d, last); });
    ctx.drawer.open(nameOf(labels, d) || d.mac, (body) => {
      const live = el('div');
      body.append(mayName ? nameForm(ctx, d.mac, labels[d.mac] || {}, kinds, () => readLabels()) : '',
        belongsTo(d.mac), placePart(ctx, d.mac, placeRow(d.mac), () => readPlaces(), !!(places && places.moves)), pausePart(d.mac, nameOf(labels, d)), offlinePart(d, nameOf(labels, d)), adblockPart(d, nameOf(labels, d)), priorityPart(ctx, d.mac, shaping, readShaping), dataPart(d.mac), live);
      drawerBody = live;
      if (last) paintDetail(live, d, last);
    });
  };

  /* --- painting ------------------------------------------------------------ */
  const paint = (got) => {
    if (!got || got.unavailable) {
      setText(note, (got && got.unavailable) || 'not reporting');
      return;
    }
    last = got;
    const every = got.every || 10;
    const line = got.line || {};
    const byMonth = order.value === 'month';
    const devices = byMonth ? mostDataFirst(got.devices || [], monthUse) : busiestFirst(got.devices || []);

    // Download and upload: now, the hour, and its peak.
    for (const [t, series, kind] of [[tDown, line.down, 'down'], [tUp, line.up, 'up']]) {
      setText(t.big, rateText(now(series)));
      clear(t.spark).append(ctx.spark(gaps(series), { height: 44, zero: true, kind,
        label: (kind === 'down' ? 'Download' : 'Upload') + ' over the last hour' }));
      const pk = peakOf(series, got.at, every);
      setText(t.foot, pk ? 'peak ' + fmt.rate(pk.value) + ' at ' + clock(pk.at)
        : (line.iface ? 'on ' + line.iface : 'no uplink found'));
    }

    // Connections: now, the hour, and the room.
    const c = now(line.connections);
    setText(tConn.big, c === null ? '–' : c.toLocaleString());
    clear(tConn.spark).append(ctx.spark(gaps(line.connections), { height: 44, kind: 'count',
      label: 'Connections over the last hour' }));
    const max = line.connections_max || 0;
    setText(tConn.foot, !max ? ''
      : c === null ? 'room for ' + max.toLocaleString()
        : 'room for ' + max.toLocaleString() + ' · ' + (c / max < 0.01 ? 'under 1%' : fmt.pct(c / max * 100)) + ' used');

    // Online: the devices of this reading, among all the panel has seen.
    const away = known ? asleep(known, devices) : [];
    const total = devices.length + away.length;
    setText(tOn.big, String(devices.length));
    const shown = Math.min(total, 30);
    const want = [];
    for (let i = 0; i < shown; i++) want.push(i < devices.length ? 'on' : 'off');
    if (dots.children.length !== want.length || [...dots.children].some((n, i) => !n.classList.contains(want[i]))) {
      clear(dots).append(...want.map((w) => el('span', { class: 'devdot ' + w })));
    }
    const names = away.slice(0, 3).map((k) => nameOf(labels, k) || k.last_addr || k.mac);
    setText(tOn.foot, !known ? 'online now'
      : !away.length ? 'every device it knows'
        : away.length + ' asleep: ' + names.join(', ') + (away.length > 3 ? ' and ' + (away.length - 3) + ' more' : ''));

    const weekCount = seenThisWeek(away).length;
    setText(note, devices.length + ' online' + (weekCount ? ' · ' + weekCount + ' seen this week' : '')
      + (byMonth ? ' · most data this month first' : ' · busiest now first · the last hour'));

    // The rows: all online, or what a search finds, asleep ones after.
    const q = search.value.trim();
    const listed = q ? devices.filter((d) => deviceMatches(d, q, labels))
      .concat(away.filter((k) => deviceMatches(k, q, labels)).map(asleepRow)) : devices;
    const maxDown = Math.max(1, ...devices.map((d) => now(d.down) || 0));
    const maxUp = Math.max(1, ...devices.map((d) => now(d.up) || 0));
    const maxConn = Math.max(1, ...devices.map((d) => d.connections || 0));
    const make = () => {
          const r = el('button', { type: 'button', class: 'devrow' });
          r.nameSlot = el('strong');
          r.pauseBadge = el('span', { class: 'pbadge devpaused', text: 'Paused', hidden: true });
          r.newBadge = el('span', { class: 'nbadge devnewbadge', text: 'New', hidden: true });
          r.prioBadge = el('span', { class: 'qbadge', hidden: true });
          r.kindLine = el('span', { class: 'devkind' });
          r.viaLine = el('span', { class: 'devkind devvia', hidden: true });
          r.dFill = el('span', { class: 'fill down' });
          r.uFill = el('span', { class: 'fill up' });
          r.dText = el('span', { class: 'devrate down' });
          r.uText = el('span', { class: 'devrate up' });
          r.sparkSlot = el('span', { class: 'devspark' });
          r.cFill = el('span', { class: 'fill count' });
          r.cText = el('span', { class: 'devconn' });
          r.mText = el('span', { class: 'devmonthtotal', 'data-key': 'month' });
          r.append(
            el('span', { class: 'devname' }, el('span', { class: 'devnameline' }, r.nameSlot, r.newBadge, r.pauseBadge, r.prioBadge), r.kindLine, r.viaLine),
            el('span', { class: 'devnow' },
              el('span', { class: 'devbarrow' }, el('span', { class: 'devbar' }, r.dFill), r.dText),
              el('span', { class: 'devbarrow' }, el('span', { class: 'devbar' }, r.uFill), r.uText)),
            r.sparkSlot,
            el('span', { class: 'devconns' }, el('span', { class: 'devbar short' }, r.cFill), r.cText),
            r.mText);
          r.addEventListener('click', () => openDevice(r.device));
          return r;
    };
    const fill = (r, d) => {
          r.device = d;
          r.pauseBadge.hidden = !paused.has(d.mac);
          badgeNew(r);
          const pb = priorityBadge(shaping, d.mac);
          r.prioBadge.hidden = !pb;
          if (pb) {
            r.prioBadge.className = pb.cls;
            setText(r.prioBadge, pb.text);
          }
          const called = nameOf(labels, d);
          setText(r.nameSlot, called || 'unnamed');
          r.nameSlot.classList.toggle('dim', !called);
          r.classList.toggle('devasleep', Boolean(d.asleep));
          if (d.asleep) {
            const when = seenWords(d.last_seen);
            setText(r.kindLine, ['away', when ? 'last seen ' + when : '',
              d.last_addr].filter(Boolean).join(' \u00b7 '));
            r.kindLine.title = '';
            r.kindLine.hidden = false;
          } else {
            paintKind(r.kindLine, d);
          }
          paintVia(r.viaLine, d.asleep ? null : wifi[d.mac]);
          const dn = now(d.down);
          const up = now(d.up);
          r.dFill.style.width = (dn ? Math.max(1, dn / maxDown * 100) : 0).toFixed(1) + '%';
          r.uFill.style.width = (up ? Math.max(1, up / maxUp * 100) : 0).toFixed(1) + '%';
          setText(r.dText, '↓ ' + rateText(dn));
          setText(r.uText, '↑ ' + rateText(up));
          clear(r.sparkSlot).append(ctx.spark(gaps(d.down), { height: 30, zero: true, kind: 'down',
            label: 'Download over the last hour' }));
          r.cFill.style.width = (d.connections ? Math.max(2, d.connections / maxConn * 100) : 0).toFixed(1) + '%';
          setText(r.cText, String(d.connections || 0));
          const mu = monthUse[d.mac];
          setText(r.mText, monthText(d.mac));
          r.mText.title = mu ? '↓ ' + dataWords(mu.down || 0) + ' down, ↑ ' + dataWords(mu.up || 0) + ' up, this month' : '';
          r.setAttribute('aria-label', (called || 'An unnamed device') + ': '
            + rateText(dn) + ' down, ' + rateText(up) + ' up, ' + (d.connections || 0) + ' connections, '
            + (mu ? dataWords((mu.down || 0) + (mu.up || 0)) : 'nothing counted') + ' this month. Opens its details.');
    };
    if (!devices.length && !q) {
      clear(rows).append(el('p', { class: 'dim devempty', text: 'Nothing has answered on a LAN interface yet.' }));
    } else if (!listed.length) {
      clear(rows).append(el('p', { class: 'dim devempty', text: 'No device matches \u201c' + q + '\u201d.' }));
    } else {
      if (rows.firstChild && rows.firstChild.classList && rows.firstChild.classList.contains('devempty')) clear(rows);
      ctx.list(rows, listed, (d) => d.mac, make, fill);
    }
    // Seen this week: not while searching, which finds every device away already.
    const week = q ? [] : seenThisWeek(away).map(asleepRow);
    weekBtn.hidden = !week.length;
    setText(weekBtn, 'Seen this week \u00b7 ' + week.length);
    weekRows.hidden = !week.length || !weekIsOpen;
    ctx.list(weekRows, weekIsOpen ? week : [], (d) => d.mac, make, fill);
    if (q) setText(note, listed.length + (listed.length === 1 ? ' device matches' : ' devices match') + ' \u201c' + q + '\u201d');
    setText(foot, got.accounting === false
      ? 'Traffic per device isn’t being counted on this machine, so only connections are shown for each.'
      : 'Click a device for its addresses, its hardware address and the hour in full.');

    if (Date.now() - pausedAt > 15000) readPaused();

    // An open drawer follows the readings.
    if (openMac && drawerBody && drawerBody.isConnected) {
      const d = devices.find((x) => x.mac === openMac);
      if (d) paintDetail(drawerBody, d, got);
    } else {
      openMac = '';
      drawerBody = null;
    }
  };

  return {
    node,
    paint,
    // The Sharing the line card's reading, so the badges follow it at once.
    setShaping: (st) => { shaping = st && st.available !== false ? st : null; markPriority(); },
    setKnown: (list) => { known = Array.isArray(list) ? list : null; },
  };
}

/* The pauses offered (1.133.0): half an hour, an hour, until the next
 * 07:00 by this browser's clock, until resumed (until ''). */
export function pauseChoices(now) {
  const seven = new Date(now);
  seven.setHours(7, 0, 0, 0);
  if (seven <= now) seven.setDate(seven.getDate() + 1);
  const at = (ms) => new Date(now.getTime() + ms).toISOString().replace(/\.\d{3}Z$/, 'Z');
  return [
    { label: 'For 30 minutes', until: at(30 * 60000) },
    { label: 'For 1 hour', until: at(60 * 60000) },
    { label: 'Until 7:00', until: seven.toISOString().replace(/\.\d{3}Z$/, 'Z') },
    { label: 'Until resumed', until: '' },
  ];
}

// pauseUntilWords: "until 21:30", "until 7:00 tomorrow", "until resumed".
export function pauseUntilWords(until, now = new Date()) {
  if (!until) return 'until resumed';
  const t = new Date(typeof until === 'number' ? until * 1000 : until);
  const hm = t.getHours() + ':' + String(t.getMinutes()).padStart(2, '0');
  const same = t.toDateString() === now.toDateString();
  return 'until ' + hm + (same ? '' : ' tomorrow');
}

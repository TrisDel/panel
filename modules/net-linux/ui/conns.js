/* What is happening: the connections between the house and the internet,
 * by what they are for (1.156.0; design/appliances.md, decisions 252-253
 * and 265-268, mock-ups B and C).
 *
 * Grouped first -- Video, Games, Backups and updates -- each row a device
 * doing one thing ("Living room TV · Watching Netflix · 5.8 Mb/s"), what
 * the panel did not recognise on top, in amber. "Every connection" is the
 * same list a connection a row, searchable. A row opens a drawer saying
 * what the guess rests on, both ends, who owns the far one, how much it
 * carried, and offers to call it something.
 *
 * Everything comes from the core's /api/connections, which joins the net
 * module's connections with the owner list and the names given; this
 * file only groups, searches and draws. */

const POLL_MS = 5000;
const TABLE_MOST = 300;

/* The rows of the grouped view: one per device, group and thing it is
 * doing, with what it adds up to. */
export function groupRows(conns) {
  const byKey = new Map();
  for (const c of conns || []) {
    const doing = c.doing || c.given || 'Not recognised';
    const key = [c.group, c.device || 'self', doing].join('\u0000');
    let r = byKey.get(key);
    if (!r) {
      r = { key, group: c.group, device: c.device || '', deviceName: c.device_name, person: c.person || '',
        doing, known: !!c.known, conns: [], sites: new Set(), down: 0, up: 0, rateDown: 0, rateUp: 0, rated: false };
      byKey.set(key, r);
    }
    r.conns.push(c);
    r.sites.add(c.given || c.name ? (c.name || c.far) : (c.owner || c.far));
    r.down += c.down || 0;
    r.up += c.up || 0;
    if (typeof c.rate_down === 'number') { r.rateDown += c.rate_down; r.rated = true; }
    if (typeof c.rate_up === 'number') { r.rateUp += c.rate_up; r.rated = true; }
  }
  return [...byKey.values()].sort((a, b) => (b.rateDown + b.rateUp) - (a.rateDown + a.rateUp)
    || (b.down + b.up) - (a.down + a.up) || a.deviceName.localeCompare(b.deviceName));
}

/* matches says whether a connection is what was typed: a device, a
 * person, what it is doing, the far end's name, address, owner or port. */
export function matches(c, typed) {
  const t = String(typed || '').trim().toLowerCase();
  if (!t) return true;
  return [c.device_name, c.person, c.device, c.doing, c.service, c.given, c.name, c.far, c.owner,
    String(c.far_port || ''), String(c.local_port || ''), c.proto]
    .some((x) => String(x || '').toLowerCase().includes(t));
}

/* Where a row's things are going, said briefly: "github.com", "github.com
 * and 10 more". */
export function sitesWords(sites) {
  const list = [...sites].filter(Boolean);
  if (!list.length) return '';
  return list.length === 1 ? list[0] : list[0] + ' and ' + (list.length - 1) + ' more';
}

/* The far ends of a row not recognised, each once (1.168.0: two lookups
 * to one resolver read "62.179.104.196 \u00b7 UDP 53, 62.179.104.196 \u00b7
 * UDP 53"): the first two, and how many more. */
export function farWords(conns) {
  const ends = [...new Set((conns || []).map((c) => c.far + (c.far_port ? ' \u00b7 ' + String(c.proto).toUpperCase() + ' ' + c.far_port : '')))];
  return ends.slice(0, 2).join(', ') + (ends.length > 2 ? ' and ' + (ends.length - 2) + ' more' : '');
}

export function connectionsView(ctx) {
  const { el, clear, fmt } = ctx;
  const line = el('p', { class: 'lede cnline', text: 'Reading the connections\u2026' });
  const search = el('input', { type: 'search', class: 'cnsearch', placeholder: 'Search a device, a site, an address',
    'aria-label': 'Search the connections', autocomplete: 'off' });
  const modeBtn = el('button', { type: 'button', class: 'btn quiet cnmode', text: 'Every connection' });
  const groups = el('div', { class: 'cngroups' });
  const table = el('div', { class: 'cntable', hidden: true });
  const note = el('p', { class: 'dim cnnote', hidden: true });
  // The line goes at the top of the page, above its tabs: the page's own sentence.
  const node = el('div', { class: 'cnview' }, el('div', { class: 'cnbar' }, search, modeBtn), groups, table, note);

  let data = null;
  let every = false;
  let timer = null;
  let stopped = false;

  const rate = (n) => (typeof n === 'number' ? fmt.rate(n) : '');
  const nowWords = (down, up, rated) => {
    if (!rated) return '';
    if (down + up < 125) return 'quiet';
    return '\u2193 ' + fmt.rate(down) + (up > down / 4 ? ' \u00b7 \u2191 ' + fmt.rate(up) : '');
  };
  const titleOf = (id) => {
    const g = ((data && data.groups) || []).find((x) => x.id === id);
    return g ? g.title : id;
  };
  const sinceWords = (start) => {
    if (!start) return '';
    const d = new Date(start * 1000);
    const hm = String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0');
    return d.toDateString() === new Date().toDateString() ? hm : fmt.date(d) + ' ' + hm;
  };

  /* --- the drawer ------------------------------------------------------- */

  const openOne = (c) => {
    const to = c.given || c.name || c.far;
    ctx.drawer.open((c.device_name || 'This panel') + ' to ' + to, (body) => {
      const facts = [
        ['From', (c.device_name || 'This panel') + (c.person ? ' (' + c.person + '\u2019s)' : '')
          + (c.device ? ' \u00b7 ' + c.device + (c.local_port ? ':' + c.local_port : '') : '')],
        ['To', (c.name ? c.name + ' \u00b7 ' : '') + c.far + (c.far_port ? ':' + c.far_port : '')],
        ['Belongs to', c.owner ? c.owner + (c.country ? ', ' + ctxCountry(c.country) : '') + (c.asn ? ' (AS ' + c.asn + ')' : '') : 'not known'],
        ['Protocol', String(c.proto || '').toUpperCase()],
        ['Opened', c.dir === 'in' ? 'from outside' : c.dir === 'self' ? 'by this panel'
          : 'by ' + (c.device_name || 'the device') + (c.dir === 'vpn' ? ', over the VPN' : '')],
        ['Open since', c.start ? sinceWords(c.start) : 'not known (opened before the panel counted)'],
        ['Carried', c.counted ? '\u2193 ' + fmt.bytes(c.down) + ' \u00b7 \u2191 ' + fmt.bytes(c.up)
          + (typeof c.rate_down === 'number' ? ' \u00b7 now ' + rate(c.rate_down + (c.rate_up || 0)) : '') : 'not counted'],
        ['Name asked', c.name || 'none \u2014 no device looked this address up'],
      ];
      body.append(...[
        el('p', { class: 'cnkicker' + (c.known && c.group !== 'around' ? '' : ' amber'), text: c.known ? titleOf(c.group) : 'Not recognised' }),
        el('div', { class: 'cnguess' },
          el('strong', { text: c.known ? (c.doing || c.given) : 'Our best guess: ' + (c.service || 'nothing to go on') }),
          el('span', { class: 'dim', text: c.basis || '' }),
          // What it is (1.209.0), where panel knows.
          ...(c.about ? [el('span', { class: 'cnabout', 'data-key': 'about', text: c.about })] : [])),
        el('dl', { class: 'cnfacts' }, ...facts.flatMap(([k, v]) => [el('dt', { text: k }), el('dd', { text: v })])),
        namePart(c),
        blockPart([c])].filter(Boolean));
    });
  };

  /* "Block it for <device>" (1.157.0, decisions 266 and 269-270): that
   * device kept from these far ends -- a name with every address the house
   * is given for it -- until somebody lets it through, here or on the
   * Firewall page. Of the connections given, one device's; for whoever may
   * change the network, on a machine that routes the devices. */
  const blockPart = (conns) => {
    const c0 = conns[0];
    if (!c0 || !c0.mac || !data || !data.can_block || !ctx.can || !ctx.can('net.write')) return null;
    const ends = [];
    for (const c of conns) {
      if (c.mac === c0.mac && !ends.some((e) => e.key === c.key)) ends.push({ key: c.key, addr: c.far, blocked: !!c.blocked });
    }
    const who = c0.device_name || 'this device';
    const part = el('div', { class: 'cnblock' });
    const said = el('p', { class: 'dim', role: 'status' });
    let btn = null;
    const send = async (undo) => {
      if (btn) btn.disabled = true;
      try {
        for (const e of ends) {
          const got = await ctx.core('/api/connections/block', { method: 'POST',
            body: undo ? { mac: c0.mac, key: e.key, undo: true } : { mac: c0.mac, key: e.key, addr: e.addr } });
          if (got && got.ok === false) throw new Error(got.problem || 'refused');
          e.blocked = !undo;
          for (const c of conns) if (c.mac === c0.mac && c.key === e.key) c.blocked = !undo;
        }
        paint();
        said.textContent = undo ? who + ' is let through again.' : 'Blocked. Connections already open stop now.';
        refresh();
      } catch (err) {
        said.textContent = 'Not done: ' + String((err && err.message) || err);
        if (btn) btn.disabled = false;
      }
    };
    const named = ends.some((e) => e.key.startsWith('name:'));
    const paint = () => {
      clear(part);
      const all = ends.every((e) => e.blocked);
      if (all) {
        part.append(
          el('span', { class: 'cnnamehead', text: 'Blocked for ' + who }),
          el('p', { class: 'dim', text: 'Until you let it through. It is listed on the Firewall page too.' }),
          el('div', { class: 'cnnamerow' }, btn = el('button', { type: 'button', class: 'btn', text: 'Let it through', onclick: () => send(true) })),
          said);
        return;
      }
      part.append(
        el('span', { class: 'cnnamehead', text: 'Keep ' + who + ' away from this?' }),
        el('p', { class: 'dim', text: 'Only ' + who + ' is blocked from '
          + (ends.length === 1 ? 'this' : 'these ' + ends.length) + ', until you let it through. '
          + (named ? 'panel blocks a name at every address it points to, so other things on the same servers might stop too. ' : '')
          + 'To pause its whole internet, open the device.' }),
        // What blocking it does (1.209.0), where panel knows.
        ...(c0.block ? [el('p', { class: 'cnblockwhat', 'data-key': 'blockwhat' }, el('strong', { text: 'If you block it: ' }), el('span', { text: c0.block }))] : []),
        el('div', { class: 'cnnamerow' }, btn = el('button', { type: 'button', class: 'btn danger', text: 'Block it for ' + who, onclick: () => send(false) })),
        said);
    };
    paint();
    return part;
  };

  // A country's two letters as a name, where the page knows it.
  const COUNTRIES = { NL: 'the Netherlands', BE: 'Belgium', DE: 'Germany', FR: 'France', GB: 'the United Kingdom',
    IE: 'Ireland', US: 'the United States', SE: 'Sweden', ES: 'Spain', IT: 'Italy', CH: 'Switzerland', JP: 'Japan', CN: 'China', RU: 'Russia' };
  const ctxCountry = (cc) => COUNTRIES[cc] || cc;

  /* "Yes, call it..." (decision 268): a name for the far end, for every
   * device; for whoever may change the network. 1.230.0: for the whole
   * site (ticked unless it was named for one name), and what it is, so it
   * shows in that group: "Playing Rustoria", under Games. */
  const KINDS = [['games', 'A game'], ['video', 'Video'], ['music', 'Music'], ['calls', 'Calls'],
    ['social', 'Social'], ['shopping', 'Banking or shopping'], ['', 'Something else']];
  const namePart = (c) => {
    if (!ctx.can || !ctx.can('net.write')) return null;
    const input = el('input', { type: 'text', class: 'cnnamein', maxlength: '40', value: c.given || '',
      placeholder: c.known ? 'A name of your own' : 'What is it? e.g. Work VPN', 'aria-label': 'Call it' });
    const said = el('p', { class: 'dim', role: 'status' });
    let kind = c.given ? (c.given_kind || '') : (KINDS.some(([k]) => k && k === c.group) ? c.group : '');
    const chips = KINDS.map(([k, label]) => el('button', { type: 'button', class: 'chip' + (k === kind ? ' on' : ''),
      'aria-pressed': String(k === kind), 'data-kind': k, text: label,
      onclick: () => {
        kind = k;
        chips.forEach((b, i) => { const on = KINDS[i][0] === k; b.className = 'chip' + (on ? ' on' : ''); b.setAttribute('aria-pressed', String(on)); });
        explain();
      } }));
    // Only where there is a site with more under it than this one name.
    const wide = !!(c.name && c.site && c.site !== String(c.name).toLowerCase());
    const whole = wide ? el('input', { type: 'checkbox', class: 'cnsitebox', 'aria-label': 'For all of ' + c.site,
      checked: c.given ? String(c.given_key || '').startsWith('site:') : true, onchange: () => explain() }) : null;
    if (whole) whole.checked = c.given ? String(c.given_key || '').startsWith('site:') : true;
    const how = el('p', { class: 'dim' });
    const explain = () => {
      const name = input.value.trim() || 'your name';
      const where = whole && whole.checked ? c.site : (c.name || c.far);
      const doing = kind === 'games' ? 'Playing ' + name : kind === 'video' ? 'Watching ' + name : kind === 'music' ? 'Listening to ' + name : name;
      const group = kind ? titleOf(kind) : (c.known ? titleOf(c.group === 'unknown' ? 'browsing' : c.group) : titleOf('browsing'));
      how.textContent = 'panel remembers the name. On every device, connections to ' + where
        + ' then show as \u201c' + doing + '\u201d, under ' + group + '.';
    };
    input.addEventListener('input', explain);
    const save = async (name) => {
      const body = { key: c.key, name, kind: name ? kind : '', site: !!(whole && whole.checked) };
      if (!name && c.given_key) { body.key = c.given_key; body.site = false; }
      if (name && c.given_key && c.given_key !== c.key) body.was = c.given_key;
      else if (name && c.given_key === c.key && body.site) body.was = c.key;
      try {
        await ctx.core('/api/connections/name', { method: 'POST', body });
        said.textContent = name ? 'Called ' + name + ', for every device.' : 'The name is taken away.';
        refresh();
      } catch (err) {
        said.textContent = 'Not kept: ' + String((err && err.message) || err);
      }
    };
    explain();
    return el('div', { class: 'cnname' },
      el('span', { class: 'cnnamehead', text: c.known && !c.given ? 'Call it something else?' : c.given ? 'Call it something else?' : 'Is this something you know?' }),
      el('span', { class: 'cnnamelabel', text: 'Call it' }), input,
      el('span', { class: 'cnnamelabel', text: 'What is it?' }),
      el('div', { class: 'cnkinds', role: 'group', 'aria-label': 'What is it?' }, ...chips),
      whole ? el('label', { class: 'cnsite' }, whole, el('span', { text: 'For all of ' + c.site + ', not only ' + c.name })) : null,
      el('div', { class: 'cnnamerow' },
        el('button', { type: 'button', class: 'btn', text: c.given ? 'Rename' : 'Yes, call it this',
          onclick: () => { if (input.value.trim()) save(input.value.trim()); } }),
        c.given ? el('button', { type: 'button', class: 'btn quiet', text: 'Take the name away', onclick: () => save('') }) : null),
      how, said);
  };

  const openRow = (r) => {
    if (r.conns.length === 1) { openOne(r.conns[0]); return; }
    ctx.drawer.open(r.deviceName + ' \u00b7 ' + r.doing, (body) => {
      const c0 = r.conns[0];
      body.append(
        el('p', { class: 'cnkicker' + (r.known ? '' : ' amber'), text: titleOf(r.group) }),
        el('div', { class: 'cnguess' }, el('strong', { text: r.doing }), el('span', { class: 'dim', text: c0.basis || '' })),
        el('p', { class: 'dim', text: r.conns.length + ' connections' + (r.rated ? ', ' + nowWords(r.rateDown, r.rateUp, true) + ' now' : '') + '.' }),
        el('div', { class: 'cnlist' }, ...r.conns.map((c) => el('button', { type: 'button', class: 'cnlistrow', onclick: () => openOne(c) },
          el('span', { class: 'grow', text: (c.given || c.name || c.far) + (c.far_port ? ':' + c.far_port : '') }),
          el('span', { class: 'dim', text: nowWords(c.rate_down || 0, c.rate_up || 0, typeof c.rate_down === 'number') || fmt.bytes((c.down || 0) + (c.up || 0)) })))),
        blockPart(r.conns) || '');
    });
  };

  /* --- painting --------------------------------------------------------- */

  const paintGroups = (conns) => {
    const rows = groupRows(conns);
    const order = ((data && data.groups) || []).map((g) => g.id);
    clear(groups);
    if (!rows.length) {
      groups.append(el('p', { class: 'dim cnempty', text: search.value.trim()
        ? 'Nothing here matches \u201c' + search.value.trim() + '\u201d.'
        : 'Nothing in the house is talking to the internet right now.' }));
      return;
    }
    for (const id of order) {
      const mine = rows.filter((r) => r.group === id);
      if (!mine.length) continue;
      const sec = el('section', { class: 'cngroup' + (id === 'unknown' || id === 'around' ? ' amber' : '') },
        el('h3', { class: 'cnhead', text: titleOf(id) }));
      for (const r of mine) {
        sec.append(el('button', { type: 'button', class: 'cnrow' + (r.known ? '' : ' amber'), onclick: () => openRow(r) },
          el('span', { class: 'cnwho', text: r.deviceName + (r.person ? ' \u00b7 ' + r.person : '') }),
          el('span', { class: 'grow' },
            el('span', { class: 'cndoing', text: r.doing }),
            el('span', { class: 'cnsites', text: r.known ? sitesWords(r.sites) : farWords(r.conns) })),
          el('span', { class: 'cnrate', text: nowWords(r.rateDown, r.rateUp, r.rated) || (r.down + r.up ? fmt.bytes(r.down + r.up) : '') })));
      }
      groups.append(sec);
    }
  };

  const paintTable = (conns) => {
    clear(table);
    const head = el('div', { class: 'cntr cnth' }, ...['From', 'To', 'Probably', 'Now', 'Since'].map((h) => el('span', { text: h })));
    table.append(head);
    for (const c of conns.slice(0, TABLE_MOST)) {
      table.append(el('button', { type: 'button', class: 'cntr' + (c.known ? '' : ' amber'), onclick: () => openOne(c) },
        el('span', { class: 'cnfrom', text: c.device_name }),
        el('span', { class: 'cnto', text: (c.given || c.name || c.far) + (c.far_port ? ':' + c.far_port : '') }),
        el('span', { class: 'cnprob', text: c.known ? (c.doing || c.given) : 'Not recognised' }),
        el('span', { class: 'cnnow', text: nowWords(c.rate_down || 0, c.rate_up || 0, typeof c.rate_down === 'number') }),
        el('span', { class: 'cnsince', text: sinceWords(c.start) })));
    }
    if (conns.length > TABLE_MOST) {
      table.append(el('p', { class: 'dim', text: (conns.length - TABLE_MOST) + ' more \u2014 search to narrow them down.' }));
    }
    if (!conns.length) table.append(el('p', { class: 'dim cnempty', text: 'No connection matches.' }));
  };

  const paint = () => {
    if (!data) return;
    if (data.unavailable) {
      line.textContent = 'The connections can’t be read: ' + data.unavailable;
      clear(groups); clear(table);
      return;
    }
    const all = data.connections || [];
    /* The busiest only, past a thousand (1.188.0): then how many devices
     * and how fast are the module's count of every connection, and the
     * line says the list is the busiest. Otherwise counted here, as before. */
    const said = data.all && data.all.total > all.length ? data.all : null;
    const devices = new Set(all.filter((c) => c.device).map((c) => c.device));
    const deviceCount = said ? said.devices : devices.size;
    let down = 0;
    let rated = false;
    if (said) {
      if (typeof said.rate_down === 'number') { down = said.rate_down; rated = true; }
    } else {
      for (const c of all) if (typeof c.rate_down === 'number') { down += c.rate_down; rated = true; }
    }
    const unknown = groupRows(all).filter((r) => !r.known).length;
    line.textContent = (deviceCount ? deviceCount + (deviceCount === 1 ? ' device is' : ' devices are') + ' on the internet now'
      : 'No device is on the internet now') + (rated ? ', \u2193 ' + fmt.rate(down) + ' in all' : '') + '.'
      + (unknown ? ' ' + unknown + (unknown === 1 ? ' thing isn’t' : ' things aren’t') + ' recognised.' : '')
      + (said ? ' The busiest ' + all.length.toLocaleString() + ' of ' + said.total.toLocaleString() + ' connections are listed.' : '');
    const shown = all.filter((c) => matches(c, search.value));
    if (every) paintTable(shown); else paintGroups(shown);
    // What the figures and names are missing, said once.
    const missing = [];
    if (!data.counting) missing.push('the kernel isn’t counting connections\u2019 bytes yet, so there are no amounts');
    if (data.names && data.names !== 'on') missing.push('names can’t be read from DNS answers (' + data.names + ')');
    if (data.owners && data.owners.on && !data.owners.ranges) missing.push('the list of who owns which address hasn’t been fetched yet');
    note.hidden = !missing.length;
    note.textContent = missing.length ? 'Not yet: ' + missing.join('; ') + '.' : '';
  };

  const refresh = async () => {
    if (stopped) return;
    if (typeof document !== 'undefined' && document.hidden) return;
    try {
      data = await ctx.core('/api/connections');
    } catch (err) {
      data = { unavailable: String((err && err.message) || err) };
    }
    paint();
  };

  search.addEventListener('input', paint);
  modeBtn.addEventListener('click', () => {
    every = !every;
    modeBtn.textContent = every ? 'By what it is for' : 'Every connection';
    table.hidden = !every;
    groups.hidden = every;
    paint();
  });

  return {
    node,
    line,
    start() { stopped = false; refresh(); if (!timer) timer = setInterval(refresh, POLL_MS); },
    stop() { stopped = true; if (timer) { clearInterval(timer); timer = null; } },
    refresh,
  };
}

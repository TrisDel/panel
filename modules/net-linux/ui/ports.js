/* The ports (1.213.0): which of the machine's ports make up the home
 * network, which one has the internet, and which aren't used.
 *
 * On "The line": a row each, what kind of port it is, whether a cable is
 * in, and what it does. For who may change the firewall, "Change…" opens
 * a drawer with a choice per port; the change goes through the firewall's
 * window -- the band at the top counts down, and Keep keeps it. Several
 * home ports are joined as one network (a bridge, br-lan): the drawer
 * says so before anyone applies it. */

const ROLE_WORDS = { home: 'Home network', internet: 'Internet', none: 'Not used' };

// portHint is a port's line under its name: its kind, its cable, its speed.
export function portHint(p) {
  if (p.missing) return 'Not plugged in · it joins again when it’s back';
  const kind = p.kind === 'wifi' ? (p.ap ? 'Wi-Fi · the panel’s access point' : 'Wi-Fi') : p.kind === 'usb' ? 'USB network card' : 'Wired';
  const bits = [kind];
  if (p.kind !== 'wifi') {
    bits.push(p.carrier ? 'cable in' + (p.speed ? ', ' + (p.speed >= 1000 ? (p.speed / 1000) + ' Gb/s' : p.speed + ' Mb/s') : '') : 'no cable');
  }
  if (p.addr) bits.push(p.addr);
  return bits.join(' · ');
}

/* changeWords is what a change does, in sentences, for the drawer: the
 * home network's ports, joined or one, and the internet's port. */
export function changeWords(got, choice) {
  const home = (got.ports || []).filter((p) => choice[p.iface] === 'home').map((p) => p.iface);
  const internet = (got.ports || []).find((p) => choice[p.iface] === 'internet');
  const out = [];
  if (!home.length) return { ok: false, lines: ['Choose at least one port for the home network.'] };
  if (!internet) return { ok: false, lines: ['Choose the port with the internet.'] };
  if ((got.ports || []).filter((p) => choice[p.iface] === 'internet').length > 1) {
    return { ok: false, lines: ['Only one port can have the internet.'] };
  }
  const same = (got.ports || []).every((p) => choice[p.iface] === p.role);
  if (same) return { ok: false, lines: ['Nothing has changed yet.'] };
  out.push(home.length > 1
    ? 'The home network will be ' + home.join(' and ') + ', joined as one network (' + (got.bridge || 'br-lan') + '). Devices on any of them get addresses from the panel and see each other.'
    : 'The home network will be ' + home[0] + ' alone.');
  if (internet.iface !== got.wan) out.push('The internet will come in on ' + internet.iface + ' instead of ' + (got.wan || 'the port it uses now') + '. Move the cable from your provider’s box to ' + internet.iface + '.');
  const unused = (got.ports || []).filter((p) => choice[p.iface] === 'none' && p.role !== 'none').map((p) => p.iface);
  if (unused.length) out.push(unused.join(' and ') + ' won’t be used.');
  out.push('The home network drops for a few seconds while the change goes in. Wi-Fi devices join again by themselves and keep their addresses.');
  return { ok: true, lines: out, home, internet: internet.iface };
}

export function portsCard(ctx) {
  const { el, clear } = ctx;
  const may = Boolean(ctx.can && ctx.can('fw.ruleset.write'));
  const note = el('span', { class: 'dim' });
  const body = el('div', { class: 'inner' });
  const node = el('div', { class: 'panelcard nwports' },
    el('div', { class: 'head' }, el('span', { text: 'Ports' }), el('span', { class: 'spacer' }), note), body);
  let got = null;
  let shape = '';

  const open = () => {
    const choice = {};
    for (const p of got.ports || []) choice[p.iface] = p.role;
    ctx.drawer.open('Change the ports', (b) => {
      const said = el('div');
      const summary = el('div', { class: 'ptsummary' });
      const apply = ctx.button('Apply', async () => {
        clear(said);
        const w = changeWords(got, choice);
        if (!w.ok) return;
        const out = await ctx.core('/api/ports', { method: 'POST', body: { home: w.home, internet: w.internet } });
        if (!out || out.ok === false) {
          said.append(el('div', { class: 'err' }, el('span', { text: (out && out.problem) || 'That didn’t work.' })));
          return;
        }
        ctx.drawer.close();
        await refresh();
      }, { class: 'primary', busy: 'Changing the ports…' });
      const paintSummary = () => {
        clear(summary);
        const w = changeWords(got, choice);
        for (const l of w.lines) summary.append(el('p', { class: w.ok ? '' : 'dim', text: l }));
        apply.disabled = !w.ok;
      };
      const rows = (got.ports || []).map((p) => {
        const sel = el('select', { 'aria-label': 'What ' + p.iface + ' does' });
        for (const role of ['home', 'internet', 'none']) {
          const can = role === 'home' ? p.home_ok : role === 'internet' ? p.internet_ok : true;
          const o = el('option', { value: role, text: ROLE_WORDS[role] });
          if (!can && p.role !== role) o.disabled = true;
          sel.append(o);
        }
        sel.value = choice[p.iface];
        sel.onchange = () => {
          /* One port has the internet: choosing it for another moves it,
           * and the one that had it becomes unused, to be chosen again. */
          if (sel.value === 'internet') {
            for (const q of got.ports || []) {
              if (q.iface !== p.iface && choice[q.iface] === 'internet') choice[q.iface] = 'none';
            }
          }
          choice[p.iface] = sel.value;
          for (const [iface, s] of selects) s.value = choice[iface];
          paintSummary();
        };
        const why = [!p.home_ok && p.home_why, !p.internet_ok && p.kind !== 'wifi' && !p.missing && p.internet_why].filter(Boolean);
        return [p.iface, sel, el('div', { class: 'slrow wfstill ptrow', 'data-port': p.iface },
          el('span', { class: 'grow' }, el('span', { class: 'slname', text: p.iface }),
            el('span', { class: 'slhint', text: portHint(p) }),
            ...why.map((t) => el('span', { class: 'slhint', text: t }))),
          sel)];
      });
      const selects = rows.map(([iface, sel]) => [iface, sel]);
      b.append(
        el('p', { class: 'lede', text: 'Choose what each port does. Several home ports become one network, like a switch inside this machine.' }),
        el('div', { class: 'sllist' }, ...rows.map((r) => r[2])),
        summary,
        el('p', { class: 'dim', text: 'This is a firewall change. Keep it in the band at the top, or everything goes back by itself. '
          + 'Change it from a device on the home network: a port you’re connected through can’t be taken away.' }),
        said,
        el('div', { class: 'fwactions' }, apply,
          el('button', { type: 'button', class: 'btn quiet', text: 'Cancel', onclick: () => ctx.drawer.close() })));
      paintSummary();
    });
  };

  const paint = () => {
    const now = JSON.stringify(got);
    if (now === shape) return;
    shape = now;
    clear(body);
    if (!got || (got.unavailable && !(got.ports || []).length)) {
      body.append(el('p', { class: 'dim', text: (got && got.unavailable) || 'Reading the ports…' }));
      note.textContent = '';
      return;
    }
    const ports = got.ports || [];
    const home = ports.filter((p) => p.role === 'home').map((p) => p.iface);
    note.textContent = home.length > 1
      ? 'Home network joined as ' + (got.bridge || 'br-lan') + (got.lan_addr ? ' · ' + got.lan_addr : '')
      : '';
    if (got.unavailable) body.append(el('p', { class: 'dim', text: got.unavailable }));
    const rows = ports.map((p) => el('div', { class: 'slrow wfstill' + (p.role === 'none' ? ' dim' : ''), 'data-port': p.iface },
      el('span', { class: 'grow' }, el('span', { class: 'slname', text: p.iface }), el('span', { class: 'slhint', text: portHint(p) })),
      el('span', { class: 'wfsig', text: ROLE_WORDS[p.role] || p.role })));
    body.append(el('div', { class: 'sllist' }, ...rows));
    if (got.pending) {
      body.append(el('p', { class: 'dim', text: 'A change to the ports is waiting. Keep it in the band at the top.' }));
    } else if (may && !got.unavailable) {
      body.append(el('div', { class: 'fwactions' },
        el('button', { type: 'button', class: 'btn', text: 'Change…', onclick: open })));
    }
  };

  const refresh = async () => {
    try {
      got = await ctx.core('/api/ports');
    } catch (err) {
      got = { unavailable: 'The ports can’t be read: ' + String((err && err.message) || err), ports: [] };
    }
    paint();
  };
  return { node, refresh };
}

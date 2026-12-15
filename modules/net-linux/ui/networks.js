/* The router's networks (1.198.0; design/appliances.md, decisions
 * 393-400): Home, as it was, and beside it Isolated and Guest -- each a
 * tagged network (a VLAN) on the home network's port, for devices that
 * may use the internet and nothing of the home's.
 *
 * On "The line": a row each, what it is and whether it is on; for who may
 * change the firewall, a drawer that switches it, through the firewall's
 * window -- the band at the top counts down, and Keep keeps it. The Wi-Fi
 * names that put devices on them come with the access point's release
 * (decision 400); until then a device on a switch port tagged for one, or
 * set to the tag itself, joins it. */

// netWords is a network's row: what it is now, and what it is for.
export function netWords(n, lan) {
  const what = n.id === 'isolated'
    ? 'The internet, but nothing at home. Your home can reach it, for casting and control'
    : 'The internet only, for visitors';
  if (!n.on) return { title: n.name, state: 'Off', hint: what };
  return {
    title: n.name,
    state: 'On',
    hint: [n.subnet, 'tag ' + n.vlan + (lan ? ' on ' + lan : ''), what].filter(Boolean).join(' · '),
  };
}

export function networksCard(ctx) {
  const { el, clear } = ctx;
  const may = Boolean(ctx.can && ctx.can('fw.ruleset.write'));
  const note = el('span', { class: 'dim' });
  const body = el('div', { class: 'inner' });
  const node = el('div', { class: 'panelcard nwnets' },
    el('div', { class: 'head' }, el('span', { text: 'Networks' }), el('span', { class: 'spacer' }), note), body);
  let got = null;
  let shape = '';

  const open = (n) => {
    const turnOn = !n.on;
    ctx.drawer.open((turnOn ? 'Switch on ' : 'Switch off ') + n.name + '?', (b) => {
      const said = el('div');
      b.append(
        el('p', { class: 'lede', text: turnOn
          ? n.name + ' becomes a network of its own: ' + n.subnet + ', tag ' + n.vlan + ' on ' + (got.lan || 'the home network’s port') + '. '
            + (n.id === 'isolated'
              ? 'Its devices can use the internet, but nothing at home. They can’t see your home devices or look up their names. Your home can reach them, for casting and control.'
              : 'Its devices can use the internet and nothing else. Not your home, and not the Isolated network.')
          : n.name + '’s devices lose their network until they join another.' }),
        el('p', { class: 'dim', text: 'This is a firewall change. Keep it in the band at the top, or it goes back by itself. '
          + 'Devices will join it through its own Wi-Fi name on the access point, which comes in a later release. '
          + 'For now, use a switch port tagged ' + n.vlan + '.' }),
        said,
        el('div', { class: 'fwactions' },
          ctx.button(turnOn ? 'Switch on' : 'Switch off', async () => {
            clear(said);
            const out = await ctx.core('/api/networks', { method: 'POST', body: { id: n.id, on: turnOn } });
            if (!out || out.ok === false) {
              said.append(el('div', { class: 'err' }, el('span', { text: (out && out.problem) || 'That didn’t work.' })));
              return;
            }
            ctx.drawer.close();
            await refresh();
          }, { class: 'primary', busy: turnOn ? 'Switching on…' : 'Switching off…' }),
          el('button', { type: 'button', class: 'btn quiet', text: 'Cancel', onclick: () => ctx.drawer.close() })));
    });
  };

  const paint = () => {
    const now = JSON.stringify(got);
    if (now === shape) return;
    shape = now;
    clear(body);
    if (!got || got.unavailable && !(got.networks || []).length) {
      body.append(el('p', { class: 'dim', text: (got && got.unavailable) || 'Reading the networks…' }));
      return;
    }
    const nets = got.networks || [];
    note.textContent = nets.filter((n) => n.on).length ? nets.filter((n) => n.on).map((n) => n.name).join(' and ') + ' on' : '';
    if (got.unavailable) body.append(el('p', { class: 'dim', text: got.unavailable }));
    const rows = [el('div', { class: 'slrow wfstill', 'data-net': 'home' },
      el('span', { class: 'grow' }, el('span', { class: 'slname', text: 'Home' }),
        el('span', { class: 'slhint', text: [got.lan_addr ? got.lan_addr.replace(/\.\d+$/, '.0') + '/24' : '', got.lan ? 'untagged on ' + got.lan : '',
          'everything the panel looks after'].filter(Boolean).join(' · ') })),
      el('span', { class: 'wfsig', text: 'On' }))];
    for (const n of nets) {
      const w = netWords(n, got.lan);
      const words = el('span', { class: 'grow' }, el('span', { class: 'slname', text: w.title }), el('span', { class: 'slhint', text: w.hint }));
      const state = el('span', { class: 'wfsig', text: w.state });
      rows.push(may && !got.unavailable && !got.pending
        ? el('button', { type: 'button', class: 'slrow', 'data-net': n.id, onclick: () => open(n) }, words, state,
          el('span', { class: 'chev', 'aria-hidden': 'true', text: '›' }))
        : el('div', { class: 'slrow wfstill', 'data-net': n.id }, words, state));
    }
    body.append(el('div', { class: 'sllist' }, ...rows));
    if (got.pending) body.append(el('p', { class: 'dim', text: 'A change to the networks is waiting. Keep it in the band at the top.' }));
  };

  const refresh = async () => {
    try {
      got = await ctx.core('/api/networks');
    } catch (err) {
      got = { unavailable: 'The networks can’t be read: ' + String((err && err.message) || err), networks: [] };
    }
    paint();
  };
  return { node, refresh };
}

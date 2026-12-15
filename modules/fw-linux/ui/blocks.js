
/* A section's heading with its icon in its hue, from the shell (1.172.0,
 * decision 307); a plain one where the shell has none. */
const LOOKS3 = { 'Blocked for one device': ['shield', 'indigo'] };
const head3 = (ctx, title) => {
  const k = LOOKS3[title];
  return k && ctx.title ? ctx.title(title, k[0], k[1]) : ctx.el('h3', { class: 'hnhead3', text: title });
};

/* "Blocked for one device" (1.157.0; design/appliances.md, decisions 266
 * and 269-270): every device kept from a far end from the Network page's
 * connections, with "Let it through". The panel's own list (GET
 * /api/connections/blocks), not this module's: the router drops them
 * ahead of every rule on this page, so they are listed here, at the top,
 * where somebody looking for why something does not get through looks.
 * Hidden when there are none, or for whoever may not see the network.
 *
 * A heading over rows, like the rules under it (1.162.0). The old page's
 * card of the same list (`node`) went with that page at 1.176.0 (decision
 * 326). */

export function blockedCard(ctx, opts = {}) {
  const { el, clear } = ctx;
  const plainList = el('div', { class: 'sllist' });
  const plainSaid = el('p', { class: 'dim fwsaid', role: 'status' });
  const plain = el('section', { class: 'dnsec fwgroup fwblockedrows' },
    el('div', { class: 'fwgrouphead' }, head3(ctx, 'Blocked for one device'),
      el('span', { class: 'dim fwgroupsub', text: 'checked before every rule, until let through' })),
    plainList, plainSaid);
  plain.hidden = true;
  let stopped = false;

  const dateOf = (at) => {
    const d = new Date(at);
    return Number.isNaN(d.getTime()) ? '' : (ctx.fmt && ctx.fmt.date ? ctx.fmt.date(d) : d.toLocaleDateString());
  };
  const canWrite = () => !!(ctx.can && ctx.can('net.write'));

  const letThrough = async (b) => {
    try {
      const got = await ctx.core('/api/connections/block', { method: 'POST', body: { mac: b.mac, key: b.key, undo: true } });
      if (got && got.ok === false) throw new Error(got.problem || 'refused');
      plainSaid.textContent = b.device + ' is let through to ' + (b.given || b.what) + ' again.';
      await refresh();
    } catch (err) {
      plainSaid.textContent = 'Not let through: ' + String((err && err.message) || err);
    }
  };

  const paint = (list) => {
    if (opts.onList) opts.onList(list);
    clear(plainList);
    plain.hidden = !list.length;
    for (const b of list) {
      const named = b.key.startsWith('name:');
      plainList.append(el('div', { class: 'slrow fwrowtext fwblockrow2' },
        el('span', { class: 'grow' },
          el('span', { class: 'slname', text: b.device + (b.person ? ' (' + b.person + '\u2019s)' : '') + ' \u00b7 kept from ' + (b.given || b.what) }),
          el('span', { class: 'slhint', text: [b.given ? b.what : '', named ? b.addrs + (b.addrs === 1 ? ' address' : ' addresses') + ' so far' : '',
            'since ' + dateOf(b.at) + (b.by ? ', by ' + b.by : '')].filter(Boolean).join(' \u00b7 ') })),
        canWrite() ? ctx.button('Let it through', () => letThrough(b), { class: 'quiet' }) : ''));
    }
  };

  const refresh = async () => {
    if (stopped) return;
    try {
      const got = await ctx.core('/api/connections/blocks');
      paint((got && got.blocked) || []);
    } catch {
      // Not allowed to see the network, or the panel not answering: nothing to list.
      plain.hidden = true;
    }
  };

  return { plain, refresh, stop: () => { stopped = true; } };
}

/* The VPN page.
 *
 * One WireGuard tunnel, the devices allowed to use it, and when each was
 * last heard from.
 *
 * # "CONNECTED" IS NOT A THING WIREGUARD KNOWS
 *
 * There is no session and no connection. A peer that has gone away looks
 * exactly like one with nothing to say, because both are silent. The only
 * fact available is when the last handshake was, and the protocol rekeys
 * every two minutes while there is traffic -- so a peer heard from in the
 * last three minutes is certainly there, and one silent for longer may
 * simply be idle.
 *
 * The page says "last seen" rather than "connected" for that reason. The
 * dashboard card says "3 of 4 active" and means the same thing, which is
 * as close to the mockup's wording as the truth allows.
 *
 * # ONE PRIVATE KEY PASSES THROUGH THIS PAGE
 *
 * A new peer's configuration, once, when it is created. It is not stored
 * at either end -- the panel keeps only the public half -- so it cannot be
 * shown again and the page has to say so plainly before somebody closes
 * the drawer.
 */

import { openPeerDrawer, openSetupDrawer, openPeerDetail, openDeleteTunnelDrawer } from './peers.js';
import { openImportDrawer } from './import.js';

/* A section's heading with its icon in its hue, from the shell (1.172.0,
 * decision 307); a plain one where the shell has none. */
const LOOKS3 = { 'Tunnels': ['globe', 'blue'], 'Devices': ['devices', 'teal'], 'The other end': ['globe', 'blue'], 'Over the tunnel': ['swap', 'blue'], 'Settings': ['sliders', 'grey'] };
const head3 = (ctx, title) => {
  const k = LOOKS3[title];
  return k && ctx.title ? ctx.title(title, k[0], k[1]) : ctx.el('h3', { class: 'hnhead3', text: title });
};


const REFRESH_MS = 8000;

/* How recently a handshake counts as active.
 *
 * Three minutes: WireGuard rekeys every two while there is traffic, so
 * this is one rekey plus slack. Shorter and an idle-but-present peer
 * flickers; longer and a peer that has genuinely gone stays green for
 * minutes after it left.
 */
const ACTIVE_MS = 3 * 60 * 1000;

export function ago(ts, now = Date.now()) {
  const at = Date.parse(ts || '');
  if (!at) return 'never';
  const secs = Math.max(0, Math.round((now - at) / 1000));
  if (secs < 90) return 'just now';
  const mins = Math.round(secs / 60);
  if (mins < 90) return mins + ' minutes ago';
  const hours = Math.round(mins / 60);
  if (hours < 36) return hours + ' hours ago';
  return Math.round(hours / 24) + ' days ago';
}

/* The page in the new look (1.164.0; design/appliances.md, decisions 254
 * and 277-278): one page -- a sentence, the devices (or the other end) as
 * rows that open their drawer, "Over the tunnel" as one row, then the
 * settings. A change is kept from the band at the top of every page, not
 * from a card of the page's own. The old page, one press away since
 * decision 260, went at 1.176.0 (decision 326). */

// peersOf joins the model's peers with what the tunnel says of each.
export function peersOf(model, state, now = Date.now()) {
  const live = (state && state.interface && state.interface.peers) || [];
  const byKey = new Map(live.map((p) => [p.public_key, p]));
  return ((model && model.peers) || []).map((p) => {
    const seen = byKey.get(p.public_key) || {};
    const at = Date.parse(seen.last_handshake || '');
    return {
      ...p,
      endpoint: seen.endpoint || '',
      rx: seen.rx_bytes || 0,
      tx: seen.tx_bytes || 0,
      lastSeen: seen.last_handshake || '',
      // A peer never heard from has no time, and NaN is never recent.
      active: (now - at) < ACTIVE_MS,
    };
  });
}

// vpnSentence says how the tunnel is, in words.
export function vpnSentence(got, now = Date.now()) {
  if (!got) return 'Reading the tunnel\u2026';
  if (got.unavailable) return 'The tunnel couldn’t be read.';
  const model = got.model;
  const state = got.state || {};
  if (!model) return state.up ? 'A tunnel is running that this panel didn’t set up.' : 'No tunnel yet.';
  const peers = peersOf(model, state, now);
  if (!state.up) return 'The tunnel is set up but down.';
  if (model.listen_port) {
    const active = peers.filter((p) => p.active).length;
    return 'The tunnel is up. Devices dial in on UDP ' + model.listen_port + '. '
      + (peers.length ? active + ' of ' + peers.length + (peers.length === 1 ? ' device' : ' devices') + ' seen in the last few minutes.' : 'No devices yet.');
  }
  const far = peers[0];
  return 'The tunnel is up, and this machine dials out'
    + (far ? ' to ' + (far.name || far.endpoint || 'the other end') + ', ' + (far.active ? 'seen just now' : 'last seen ' + ago(far.lastSeen, now)) : '') + '.';
}

/* manageWords is where panel can be managed from the far end of a tunnel
 * that dials out (1.228.0): this end's address on it. Answers to a
 * connection that came in over the tunnel go back over it, also while
 * the tunnel carries devices. Not for a tunnel after the first with no
 * device on it: panel doesn't route that one at all. */
export function manageWords(model, state, split, first) {
  if (!model || !state || !state.up || model.listen_port) return '';
  const addr = String((model.addresses || [])[0] || '').split('/')[0];
  if (!addr) return '';
  const sp = split || {};
  const carries = Boolean(sp.enabled && ((sp.addresses || []).length || sp.router));
  if (!first && !carries) return '';
  return addr;
}

// splitWords says what goes over the tunnel, and whether it is a problem.
export function splitWords(split) {
  const sp = split || {};
  if (sp.carries_everything === false) {
    const carries = (sp.tunnelled || []).join(', ');
    return { text: 'This tunnel doesn’t carry general traffic' + (carries ? ', only ' + carries : ''), opens: false, amber: false };
  }
  const list = sp.addresses || [];
  /* Beside other tunnels (1.211.0) "the uplink" is not where every other
   * device goes: some go over those. */
  const several = Object.keys(sp.others || {}).length > 0 || sp.another;
  if (!sp.enabled || (!list.length && !sp.router)) {
    return { text: several ? 'No device goes over this tunnel yet' : 'Every device uses the uplink', opens: true, amber: false };
  }
  const parts = [];
  if (list.length) parts.push(list.length + (list.length === 1 ? ' device' : ' devices'));
  if (sp.router) parts.push('this appliance');
  const broken = list.length > 0 && sp.routing_live === false;
  return {
    text: parts.join(' and ') + (parts.length > 1 || list.length > 1 ? ' go' : ' goes') + ' over '
      + (several ? 'this tunnel' : 'the tunnel, the rest use the uplink'),
    hint: broken ? 'The routing rule isn’t installed, so these still use the uplink. Open this and save again.' : list.join(', '),
    opens: true,
    amber: broken,
  };
}

/* tunnelHint is a tunnel in the list (1.211.0): up or down, and who
 * uses it -- the devices dialing in, or those sent over it. */
export function tunnelHint(t) {
  const n = (k, one, many) => k + ' ' + (k === 1 ? one : many);
  const who = t.dials_in
    ? (t.peers ? n(t.peers, 'device dials in', 'devices dial in') : 'no devices dial in yet')
    : (t.devices ? n(t.devices, 'device goes', 'devices go') + ' over it' : 'no devices over it yet');
  return [t.up ? 'up' : 'down', who, t.router ? 'and this appliance' : ''].filter(Boolean).join(' \u00b7 ');
}

// peerWords is a device on the tunnel as a row.
export function peerWords(p, bytes, now = Date.now()) {
  return {
    title: p.name || 'unnamed device',
    hint: [p.active ? 'active' : p.lastSeen ? 'last seen ' + ago(p.lastSeen, now) : 'not seen yet', p.endpoint ? 'from ' + p.endpoint : '', (p.allowed_ips || []).join(', ')]
      .filter(Boolean).join(' \u00b7 '),
    amount: p.rx + p.tx ? bytes(p.rx + p.tx) : '',
  };
}

export default async function mount(ctx) {
  const { el, clear, api } = ctx;

  const problem = el('div', { class: 'err' });
  problem.hidden = true;

  const fail = (msg, detail) => {
    clear(problem).append(
      el('span', { text: msg }),
      detail ? el('span', { class: 'hint', text: detail }) : null);
    problem.hidden = false;
  };

  let model = null;

  /* Which tunnel the page shows (1.211.0): '' is the first -- devices
   * dialing in, or this machine dialing out, as there always was -- and
   * any other is one dialing out beside it, by its interface. Every call
   * names it; the module and the broker mean the first when none is. */
  let tunnel = '';
  let tunnels = [];
  let tunnelsInfo = {};
  const q = () => (tunnel ? '?tunnel=' + encodeURIComponent(tunnel) : '');
  const withT = (body) => (tunnel ? { ...body, tunnel } : body);
  const labelOf = (iface) => ((tunnels.find((t) => t.tunnel === iface) || {}).label || iface);

  /* Applying any change takes the tunnel down and brings it back.
   *
   * wg-quick has no reload, so every peer drops for a moment. Said here
   * once and passed to the drawers, rather than each of them inventing
   * its own wording for the same fact.
   */
  const applyNote = 'Applying this restarts the tunnel. Every connected '
    + 'device drops for a moment and reconnects by itself.';

  /* Only for a model that came straight from a verb -- today the one
   * vpn.conf.create returns. Since 1.135.2 it has no private key either:
   * the broker holds the key it just made and puts it back in when this
   * model is rendered and committed, by the model's public key.
   *
   * NOT for the model this page displays. That one has been stripped by
   * vpn.conf.model and will not render; sending it here is what broke
   * every peer edit until 1.24.6. Peer changes go through changePeers,
   * which sends the change rather than the model.
   */
  const applyModel = async (next, note) => {
    const rendered = await api('/render', { method: 'POST', body: next });
    if (!rendered.ok) {
      throw new Error((rendered.problems || ['the tunnel wouldn’t render']).join('; '));
    }
    const got = await api('/apply', {
      method: 'POST',
      body: { body: rendered.body, model: rendered.model, note },
    });
    if (got.error) throw new Error(got.error);
    // A refusal answers 200 with ok false (1.118.0: it closed the drawer as if done).
    if (got.ok === false) throw new Error(got.problem || 'the change was refused');
    refresh();
  };

  /* Setting up the first tunnel.
   *
   * The keys are generated by the broker, not here: a private key that has
   * been through a page has been in its memory and in a fetch body. This
   * asks for one and never sees the private half -- the model it gets back
   * has none (1.135.2; it used to carry it), and goes straight back out to
   * be rendered and committed, where the broker puts the key in.
   */
  const setUp = () => {
    openSetupDrawer(ctx, {
      applyNote,
      onCreate: async (dns) => {
        const got = await api('/create', { method: 'POST', body: { dns } });
        if (got.error) throw new Error(got.error);
        await applyModel(got.model, 'created the VPN tunnel');
      },
    });
  };

  /* Importing a configuration somebody else issued.
   *
   * The other half of what a tunnel can be, and until now the page only
   * offered one of them. A provider's file makes this machine dial out:
   * no listen port, one peer that is their server, and no firewall rule
   * needed at all.
   */
  const importConfig = () => {
    openImportDrawer(ctx, {
      applyNote,
      onImport: async (body) => {
        const got = await api('/import', { method: 'POST', body: { body } });
        if (got.error) throw new Error(got.error);
        if (!got.ok) {
          throw new Error((got.problems || ['that isn’t a configuration']).join('; '));
        }
        return got;
      },
      onApply: async (got) => {
        const res = await api('/apply', {
          method: 'POST',
          body: { body: got.body, model: got.model, note: 'imported a VPN tunnel' },
        });
        if (res.error) throw new Error(res.error);
        if (res.ok === false) throw new Error(res.problem || 'the tunnel was refused');
        refresh();
      },
    });
  };

  /* Another tunnel, dialing out beside the first (1.211.0): a provider's
   * file, imported into the next free place, which the broker picks
   * ("new"). Once applied, the page shows it, to choose its devices. */
  const addTunnel = () => {
    openImportDrawer(ctx, {
      applyNote,
      onImport: async (body) => {
        const got = await api('/import', { method: 'POST', body: { body, tunnel: 'new' } });
        if (got.error) throw new Error(got.error);
        if (!got.ok) {
          throw new Error((got.problems || ['that isn’t a configuration']).join('; '));
        }
        return got;
      },
      onApply: async (got) => {
        const res = await api('/apply', {
          method: 'POST',
          body: { body: got.body, model: got.model, note: 'added a VPN tunnel', tunnel: got.tunnel },
        });
        if (res.error) throw new Error(res.error);
        if (res.ok === false) throw new Error(res.problem || 'the tunnel was refused');
        switchTo(got.first ? '' : got.tunnel);
      },
    });
  };

  // A tunnel's name, the panel's alone: nothing restarts for it.
  const renameTunnel = () => {
    const input = el('input', { type: 'text', maxlength: '40', value: labelOf(tunnel || tunnelsInfo.first || ''),
      'aria-label': 'Name' });
    const problemBox = el('div');
    ctx.drawer.open('Name this tunnel', (into) => {
      into.append(
        el('p', { class: 'lede', text: 'What it’s called here, like the provider or the country it comes out in. '
          + 'Only panel uses it.' }),
        el('label', { class: 'setrow' }, el('span', { class: 'setlabel', text: 'Name' }), input),
        problemBox,
        el('div', { class: 'fwactions' }, ctx.button('Save', async () => {
          try {
            const got = await api('/tunnel/name', { method: 'POST', body: withT({ name: input.value }) });
            if (got.error) throw new Error(got.error);
            if (got.ok === false) throw new Error(got.problem || 'that name wasn’t taken');
            ctx.drawer.close();
            settingsShape = '';
            refresh();
          } catch (err) {
            clear(problemBox).append(el('div', { class: 'err' }, el('span', { text: (err && err.message) || String(err) })));
          }
        }, { class: 'root', busy: 'Saving\u2026' })));
    });
  };

  const addPeer = () => {
    if (!model) return;
    openPeerDrawer(ctx, {
      model,
      applyNote,
      /* The endpoint a peer dials. The panel cannot know this -- it is
       * whatever address or name reaches this machine from outside, which
       * depends on the connection, on NAT, and on whether there is a
       * dynamic DNS name. So it is asked for rather than guessed. */
      onCreate: async (fields) => {
        const got = await api('/peers', { method: 'POST', body: fields });
        if (got.error) throw new Error(got.error);
        if (got.ok === false) throw new Error(got.problem || 'the peer couldn’t be created');
        // Add it at this end, then show the configuration for the device.
        await changePeers({ action: 'add', peer: got.peer },
          'added a device to the VPN');
        return { text: got.config, qr: got.config_qr || [] };
      },
    });
  };

  /* Peer changes send what changed, never a whole model.
   *
   * The model this page holds has had its private key stripped -- that is
   * the point of vpn.conf.model -- so rendering it fails with
   * "private_key: is required". Every edit was broken by that until
   * somebody tried to rename a device.
   *
   * The broker applies the change to the model it has, which still has
   * the key, and returns a rendered file to commit.
   */
  /* Up and down.
   *
   * The page said "Down -- configured but not running" and offered
   * nothing. Reporting a fault somebody cannot act on is worse than not
   * reporting it: it tells them something is wrong and that the panel is
   * not where it gets fixed.
   */
  const setTunnel = async (up) => {
    const got = await api('/tunnel/set', { method: 'POST', body: withT({ up }) });
    if (got.error) throw new Error(got.error);
    if (!got.ok) throw new Error(got.problem || 'that didn’t work');
    refresh();
  };

  /* Deleting the whole tunnel -- see openDeleteTunnelDrawer. The broker
   * reports what it removed and anything it could not; the second is an
   * error here, because a tunnel half-deleted is the state this exists to
   * end. */
  const deleteTunnel = () => {
    if (!model) return;
    openDeleteTunnelDrawer(ctx, {
      iface: model.interface || 'wg0',
      serves: Boolean(model.listen_port),
      onDelete: async (confirm) => {
        const got = await api('/tunnel/delete', { method: 'POST', body: withT({ confirm }) });
        if (got.error) throw new Error(got.error);
        if (!got.ok) {
          throw new Error(got.problem
            || (got.problems || ['the tunnel wasn’t fully deleted']).join('; '));
        }
        switchTo(''); // back to the first, or to whichever is left
      },
    });
  };

  const changePeers = async (change, note) => {
    const got = await api('/peers/set', { method: 'POST', body: withT(change) });
    if (got.error) throw new Error(got.error);
    if (!got.ok) {
      throw new Error((got.problems || ['that change was refused']).join('; '));
    }
    const res = await api('/apply', {
      method: 'POST',
      body: withT({ body: got.body, model: got.model, note }),
    });
    if (res.error) throw new Error(res.error);
    if (res.ok === false) throw new Error(res.problem || 'the change was refused');

    /* A commit that is AWAITING CONFIRMATION is not a saved change.
     *
     * The old page had a card of its own saying so, because the band
     * was somewhere else. That page went at 1.176.0 (decision 326); the
     * new look keeps a change from the band at the top of every page,
     * which is where the countdown and its two buttons now live.
     */
    refresh();
  };

  /* Renaming is the panel's own concept: wg-quick has no name field, so
   * this changes the stored model and the rendered comment and nothing
   * WireGuard sees. It still goes through the commit path, because the
   * file is rewritten and the tunnel reloaded either way. */
  /* One call for every field the drawer offers.
   *
   * It was rename-only, so adding keepalive and allowed addresses as
   * separate actions would mean three round trips and three audit
   * entries for one Save -- and a half-applied save with no way to say
   * which half.
   *
   * The note names what changed rather than saying "edited a device",
   * because the audit trail is read by somebody asking what happened to
   * the tunnel.
   */
  const editPeer = (peer, fields) => {
    const changed = [];
    if ((fields.name || '') !== (peer.name || '')) changed.push('name');
    if ((fields.allowed_ips || []).join(',') !== (peer.allowed_ips || []).join(',')) {
      changed.push('allowed addresses');
    }
    if (Number(fields.keepalive || 0) !== Number(peer.keepalive || 0)) {
      changed.push('keepalive');
    }
    return changePeers(
      { action: 'edit', public_key: peer.public_key, ...fields },
      changed.length
        ? 'changed the ' + changed.join(' and ') + ' of a VPN device'
        : 'saved a VPN device with no changes');
  };

  const removePeer = (peer) => changePeers(
    { action: 'remove', public_key: peer.public_key },
    'removed a device from the VPN');

  /* Per-peer transfer rate, from one poll to the next.
   *
   * Keyed on the public key, which is what identifies a peer across
   * polls -- a name can be edited and an endpoint can move.
   */
  /* Which clients go over the tunnel.
   *
   * Sharing masquerades EVERY LAN client out of the tunnel, which is
   * all-or-nothing. This is the other answer: mark the chosen clients'
   * packets and route the mark out wg0, leaving everybody else on the
   * uplink.
   *
   * On the VPN page rather than the Firewall one: it is a question about
   * the tunnel -- who uses it -- and the marking rules are an
   * implementation of that answer, not a firewall policy somebody would
   * go looking for among their rules.
   */
  let splitState = { addresses: [], enabled: false };
  let lastState = null;

  const editSplit = async () => {
    /* A list of devices to tick, not a box to type addresses into.
     *
     * Typing means knowing the address, which means looking it up on
     * another page and copying it -- and getting it wrong silently, since
     * an address that belongs to nothing marks nothing and looks exactly
     * like an address that works.
     *
     * The names come from the panel's own device record, which is what
     * the Clients card shows. A device that has never given a name is
     * listed by address, because that is all anybody knows about it.
     */
    const chosen = new Set(splitState.addresses || []);
    const list = el('div', { class: 'picklist' });
    const boxes = [];

    /* Which other tunnel each device is on (1.211.0): a device goes over
     * one at a time, so ticking it here takes it off that one. */
    const elsewhere = new Map();
    let routerElsewhere = '';
    for (const [iface, o] of Object.entries(splitState.others || {})) {
      for (const a of (o && o.addresses) || []) elsewhere.set(a, labelOf(iface));
      if (o && o.router) routerElsewhere = labelOf(iface);
    }
    const onOther = (addr, sub) => (elsewhere.has(addr) && !chosen.has(addr)
      ? 'goes over ' + elsewhere.get(addr) + ' now; ticking it moves it here' + (sub ? ' \u00b7 ' + sub : '')
      : sub);

    const addRow = (addr, name, sub) => {
      sub = onOther(addr, sub);
      const cb = el('input', { type: 'checkbox' });
      cb.checked = chosen.has(addr);
      cb.value = addr;
      boxes.push(cb);
      list.append(el('label', { class: 'pickrow' }, cb,
        el('span', { class: 'grow' },
          el('span', { class: 'pickname', text: name }),
          el('span', { class: 'picksub', text: sub }))));
    };

    let devices = [];
    try {
      const got = await ctx.core('/api/net-devices');
      devices = (got && got.devices) || [];
    } catch { /* the list is then only what is already chosen */ }

    const seen = new Set();
    for (const d of devices) {
      const addr = d.last_addr || '';
      if (!addr || seen.has(addr)) continue;
      seen.add(addr);
      addRow(addr, d.name || addr, d.name ? addr : (d.mac || ''));
    }
    /* An address already on the list that no device currently answers
     * for: still shown, and still ticked. Dropping it would quietly take
     * a device off the tunnel because it happened to be asleep. */
    for (const addr of chosen) {
      if (seen.has(addr)) continue;
      seen.add(addr);
      addRow(addr, addr, 'not seen recently');
    }
    if (!seen.size) {
      list.append(el('p', { class: 'lede',
        text: 'No devices have been seen on this network yet.' }));
    }

    /* This appliance itself, in the same list and last.
     *
     * A different mechanism underneath -- a client's packets are
     * forwarded and marked in prerouting, and this machine's own packets
     * never go through prerouting at all -- but the same question to
     * somebody reading it: who uses the tunnel. Two separate controls
     * would make it look like two decisions.
     *
     * Last, because it is the one with consequences for the panel
     * itself: its upgrade downloads, its DNS and its reachability check
     * all start going through somebody else's network.
     */
    const routerBox = el('input', { type: 'checkbox' });
    routerBox.checked = Boolean(splitState.router);
    list.append(el('label', { class: 'pickrow' }, routerBox,
      el('span', { class: 'grow' },
        el('span', { class: 'pickname', text: 'This appliance' }),
        el('span', { class: 'picksub',
          text: routerElsewhere && !splitState.router
            ? 'goes over ' + routerElsewhere + ' now; ticking it moves it here'
            : 'its own updates, lookups and checks' }))));

    const problem = el('div');

    ctx.drawer.open('Devices over the tunnel', (into) => {
      into.append(
        el('p', { class: 'lede',
          text: 'The devices you tick reach the internet through the '
            + 'tunnel. Every other device keeps using the uplink.' }),
        list,
        el('p', { class: 'fwhint',
          text: 'panel won’t take your own address. Sending the connection '
            + 'you’re using into the tunnel would cut it off. There’s no '
            + 'rollback here, because nothing else on this form can lock you '
            + 'out.' }),
        problem,
        el('div', { class: 'fwactions' },
          ctx.button('Save', async () => {
            const addresses = boxes.filter((b) => b.checked).map((b) => b.value);
            const router = routerBox.checked;
            try {
              const got = await api('/split', {
                method: 'POST',
                body: withT({
                  addresses, router,
                  enabled: addresses.length > 0 || router,
                }),
              });
              if (got && got.ok === false) {
                throw new Error((got.problems || [got.problem || 'that was refused']).join('; '));
              }
              // A broker's refusal comes as 200 with an error (1.118.0: the drawer closed on it).
              if (got && got.error) throw new Error(got.error);
              ctx.drawer.close();
              refresh();
            } catch (err) {
              clear(problem).append(el('div', { class: 'err' },
                el('span', { text: (err && err.message) || String(err) })));
            }
          }, { class: 'root', busy: 'Saving\u2026' })));
    });
  };

  const refreshSplit = async () => {
    try {
      const got = await api('/split' + q());
      if (got && !got.unavailable) splitState = { ...got, another: Boolean(tunnel && tunnel !== tunnelsInfo.first) };
    } catch { /* the card says what it last knew */ }
    paintSplit();
    /* Whether it carries devices decides the Managing panel row. */
    if (model && lastState) paintSettings(model, lastState);
  };

  const lastPeerBytes = new Map();

  const peerRate = (p) => {
    const total = (p.rx || 0) + (p.tx || 0);
    const now = Date.now();
    const prev = lastPeerBytes.get(p.public_key);
    lastPeerBytes.set(p.public_key, { total, at: now });

    if (!prev) return null;
    const secs = (now - prev.at) / 1000;
    if (secs <= 0) return null;
    const delta = total - prev.total;

    /* Backwards means the tunnel was restarted and the kernel began
     * again. Not a rate, and a negative one would be worse than nothing. */
    if (delta < 0) return null;
    return delta === 0 ? 'idle' : ctx.fmt.rate(delta / secs);
  };

  /* --- the page (1.164.0; decisions 254, 277-278, 326) ------------------- */

  const nLine = el('p', { class: 'hnline vpline', text: vpnSentence(null) });
  const nPeers = el('section', { class: 'dnsec vppeers' });
  const nSplit = el('section', { class: 'dnsec vpsplit' });
  const nSettings = el('section', { class: 'dnsec vpsettings' });
  const nNone = el('section', { class: 'vpnone' });
  const nTunnels = el('section', { class: 'dnsec vptunnels' });
  nTunnels.hidden = true;
  const chev = () => el('span', { class: 'chev', 'aria-hidden': 'true', text: '\u203a' });
  const keyRow = (k, v, extra, hint) => el('div', { class: 'slrow vpstill' },
    el('span', { class: 'dnglancek', text: k }),
    el('span', { class: 'grow' }, el('span', { class: 'slname vpval', text: v }), hint ? el('span', { class: 'slhint', text: hint }) : null), extra || null);

  /* The rows of devices are made once a device and written in place at
   * every look, so the one under the keyboard stays; the list is made
   * again only when the devices themselves change. */
  let peersShape = '';
  const peerRows = new Map();
  const paintPeers = (model, peers) => {
    const serves = Boolean(model.listen_port);
    const shape = JSON.stringify([serves, peers.map((p) => p.public_key)]);
    if (shape !== peersShape) {
      peersShape = shape;
      peerRows.clear();
      clear(nPeers).append(el('div', { class: 'vphead' },
        head3(ctx, serves ? 'Devices' : 'The other end'),
        serves ? ctx.button('Add a device', addPeer, { class: 'quiet' }) : null));
      if (!peers.length) nPeers.append(el('p', { class: 'dim', text: 'No devices yet.' }));
      else {
        nPeers.append(el('div', { class: 'sllist' }, ...peers.map((p) => {
          const name = el('span', { class: 'slname' });
          const hint = el('span', { class: 'slhint' });
          const amount = el('span', { class: 'vpamount' });
          const row = el('button', { type: 'button', class: 'slrow vppeer', 'data-peer': p.public_key },
            el('span', { class: 'grow' }, name, hint), amount, chev());
          peerRows.set(p.public_key, { row, name, hint, amount });
          return row;
        })));
      }
    }
    for (const p of peers) {
      const r = peerRows.get(p.public_key);
      const w = peerWords(p, ctx.fmt.bytes);
      const rate = peerRate(p);
      r.name.textContent = w.title;
      r.hint.textContent = w.hint;
      r.amount.textContent = [w.amount, rate].filter(Boolean).join(' \u00b7 ');
      r.row.onclick = () => openPeerDetail(ctx, { peer: p, applyNote, onEdit: editPeer, onRemove: removePeer });
    }
  };

  const paintSplit = () => {
    const w = splitWords(splitState);
    clear(nSplit).append(head3(ctx, 'Over the tunnel'), el('div', { class: 'sllist' }, w.opens
      ? el('button', { type: 'button', class: 'slrow vpsplitrow', onclick: editSplit },
        el('span', { class: 'grow' }, el('span', { class: 'slname', text: w.text }), w.hint ? el('span', { class: 'slhint' + (w.amber ? ' amber' : ''), text: w.hint }) : null), chev())
      : el('div', { class: 'slrow vpstill' }, el('span', { class: 'grow' }, el('span', { class: 'slname', text: w.text }),
        el('span', { class: 'slhint', text: 'Sending a device over it would take that device off the internet, because the far end has no route for anything else.' })))));
  };

  /* The tunnels, when there is more than one (1.211.0): a row each, the
   * one shown marked; pressing another shows that one. */
  let tunnelsShape = '';
  const paintTunnels = () => {
    const show = tunnels.length > 1 || (tunnels.length === 1 && !tunnels[0].first);
    nTunnels.hidden = !show;
    if (!show) return;
    const cur = tunnel || tunnelsInfo.first;
    const shape = JSON.stringify([cur, tunnels, tunnelsInfo.room]);
    if (shape === tunnelsShape) return;
    tunnelsShape = shape;
    clear(nTunnels).append(el('div', { class: 'vphead' }, head3(ctx, 'Tunnels'),
      tunnelsInfo.room ? ctx.button('Add a tunnel', addTunnel, { class: 'quiet' }) : null),
    el('div', { class: 'sllist' }, ...tunnels.map((t) => el('button', {
      type: 'button',
      class: 'slrow vptunnel' + (t.tunnel === cur ? ' on' : ''),
      ...(t.tunnel === cur ? { 'aria-current': 'true' } : {}),
      onclick: () => switchTo(t.first ? '' : t.tunnel),
    }, el('span', { class: 'grow' }, el('span', { class: 'slname', text: t.label || t.tunnel }),
      el('span', { class: 'slhint', text: tunnelHint(t) })), chev()))));
  };

  let settingsShape = '';
  const paintSettings = (model, state) => {
    const serves = Boolean(model.listen_port);
    const name = labelOf(tunnel || tunnelsInfo.first || '');
    const alone = tunnels.length <= 1;
    const manage = manageWords(model, state, splitState, !tunnel || tunnel === tunnelsInfo.first);
    const shape = JSON.stringify([Boolean(state.up), model.listen_port, model.addresses, model.public_key, tunnel, name, alone, tunnelsInfo.room, manage]);
    if (shape === settingsShape) return;
    settingsShape = shape;
    const toggle = ctx.button(state.up ? 'Take it down' : 'Bring it up', async () => {
      try { await setTunnel(!state.up); } catch (err) {
        fail('The tunnel wouldn’t ' + (state.up ? 'stop' : 'start') + '.', String(err && err.message ? err.message : err));
      }
    }, { class: state.up ? 'quiet' : 'primary', busy: state.up ? 'Stopping\u2026' : 'Starting\u2026' });
    clear(nSettings).append(head3(ctx, 'Settings'), el('div', { class: 'sllist' },
      keyRow('Name', name || model.interface || 'wg0', ctx.button('Rename', renameTunnel, { class: 'quiet' })),
      keyRow('Tunnel', state.up ? 'Up' : 'Down', toggle,
        state.up ? (serves ? 'devices dial in on UDP ' + model.listen_port : 'this machine dials out') : 'set up but not running'),
      keyRow('This machine', (model.addresses || []).join(', ') || 'no address, so nothing can reach this end'),
      keyRow('Its key', model.public_key || '\u2014'),
      keyRow('From outside', serves
        ? 'UDP ' + model.listen_port + ' has to reach this machine. That takes a firewall rule, and usually a forwarded port upstream.'
        : 'Nothing to open. The replies come back on a connection this end opened.'),
      manage ? keyRow('Managing panel', manage, null, 'From the other end of this tunnel, open panel at this address.') : null),
    el('div', { class: 'vpfoot' },
      /* With one tunnel there is no list to add from, so here (1.211.0). */
      alone && tunnelsInfo.room ? ctx.button('Add another tunnel\u2026', addTunnel, { class: 'quiet' }) : null,
      ctx.button('Delete this tunnel\u2026', deleteTunnel, { class: 'danger' })));
  };

  const paintNone = (got) => {
    const state = got.state || {};
    if (state.up) {
      const st = state.interface || {};
      clear(nNone).append(
        el('p', { class: 'dnlede', text: 'Its settings live in a file somewhere rather than in the panel, so nothing here can change it. '
          + 'To manage it here, import its configuration \u2014 that replaces it with one the panel owns.' }),
        el('div', { class: 'sllist' }, keyRow('Its key', st.public_key || '\u2014'), keyRow('Peers', String((st.peers || []).length))),
        el('div', { class: 'vpfoot' }, ctx.button('Import its configuration', importConfig, { class: 'primary' }),
          ctx.button('Set up a new one instead', setUp, { class: 'quiet' })));
      return;
    }
    clear(nNone).append(
      el('p', { class: 'dnlede', text: 'Set one up and a phone or a laptop somewhere else reaches this network as though it were at home '
        + '\u2014 and uses this resolver, so its lookups don’t leak. Import one if a VPN provider or another site gave you a file: '
        + 'then this machine dials out to them.' }),
      el('div', { class: 'vpfoot' }, ctx.button('Set up a tunnel', setUp, { class: 'primary' }),
        ctx.button('Import a configuration', importConfig, { class: 'quiet' })));
  };

  const paint = (got) => {
    nLine.textContent = vpnSentence(got);
    if (got.unavailable) {
      fail('The tunnel couldn’t be read.', got.unavailable);
      nPeers.hidden = nSplit.hidden = nSettings.hidden = nNone.hidden = true;
      return;
    }
    problem.hidden = true;
    model = got.model;
    const state = got.state || {};
    nNone.hidden = Boolean(model);
    nPeers.hidden = nSplit.hidden = nSettings.hidden = !model;
    if (!model) {
      paintNone(got);
      return;
    }
    paintPeers(model, peersOf(model, state));
    lastState = state;
    paintSettings(model, state);
  };

  ctx.root.append(el('div', { class: 'hn vppage' },
    el('div', { class: 'hnhead' }, el('h2', { class: 'hntitle', text: 'VPN' }), ctx.help ? ctx.help() : null, nLine),
    problem, nTunnels, nNone, nPeers, nSplit, nSettings));

  let stopped = false;
  const timers = [];

  /* Show another tunnel (1.211.0): everything painted for the last one
   * is painted again for this one. */
  function switchTo(next) {
    tunnel = next || '';
    peersShape = settingsShape = tunnelsShape = '';
    lastPeerBytes.clear();
    splitState = { addresses: [], enabled: false };
    nLine.textContent = vpnSentence(null);
    refresh();
  }

  const readTunnels = async () => {
    try {
      const ts = await api('/tunnels');
      if (ts && !ts.unavailable && !ts.error) {
        tunnelsInfo = ts;
        tunnels = ts.tunnels || [];
      }
    } catch { /* the list is what it last was */ }
    /* The one shown is gone (deleted elsewhere), or the first isn't set
     * up and another is: show one that is. */
    const was = tunnel;
    if (tunnel && !tunnels.some((t) => t.tunnel === tunnel)) tunnel = '';
    if (!tunnel && tunnels.length && !tunnels.some((t) => t.first)) tunnel = tunnels[0].tunnel;
    if (tunnel !== was) {
      peersShape = settingsShape = tunnelsShape = '';
      splitState = { addresses: [], enabled: false };
    }
    paintTunnels();
  };

  const refresh = async () => {
    if (stopped) return;
    try {
      await readTunnels();
      const got = await api('/overview' + q());
      paint(got);
      /* Not awaited: the tunnel's own state is what the page is for, and
       * a slow split read should not hold it up. */
      refreshSplit();
    } catch (err) {
      /* Reported, never painted.
       *
       * A failed poll must not reach paint(), because paintNone()
       * says "No tunnel yet" -- and a page that cannot
       * read the tunnel does not know whether there is one. On a real
       * machine a dead session left that sentence on screen beside a
       * tunnel that was up and handshaking.
       *
       * The shell signs the page out on a 401 now, so this is for
       * everything else: the module being restarted, the broker away, a
       * request that timed out.
       */
      fail('The VPN couldn’t be read.',
        String(err && err.message ? err.message : err));
    }
  };

  // Started, not awaited: moduleView awaits mount(), so awaiting the first
  // fetch keeps the page's markup off the screen until it lands (0.99.1).
  refresh();
  timers.push(setInterval(refresh, REFRESH_MS));

  return () => {
    stopped = true;
    for (const t of timers) clearInterval(t);
  };
}

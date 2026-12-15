/* The two VPN drawers: setting up a tunnel, and adding a device.
 *
 * # THE PEER DRAWER SHOWS A PRIVATE KEY
 *
 * Once. The panel keeps only the public half, so the configuration it
 * hands over cannot be shown again -- and the drawer has to say that
 * before somebody closes it, not after.
 *
 * This is WireGuard working as designed rather than the panel being
 * unhelpful: an appliance that could show you a peer's key again is an
 * appliance that is storing it, and one that gets stolen would hand over
 * every device on the tunnel.
 */

function field(el, label, control, hint) {
  return el('div', { class: 'fwfield' },
    el('label', { class: 'fwlabel', text: label }),
    control,
    hint ? el('p', { class: 'fwhint', text: hint }) : null);
}

/* openSetupDrawer creates the first tunnel.
 *
 * Almost nothing is asked for: the address range, the port and the keys
 * are all things the panel can choose better than a person can, and asking
 * would be four questions to arrive at the answer it would have picked.
 * The one question is the resolver, because that is a decision about what
 * the tunnel is for.
 */
export function openSetupDrawer(ctx, opts) {
  const { el, clear } = ctx;

  ctx.drawer.open('Set up a tunnel', (body) => {
    const problem = el('div', { class: 'err' });
    problem.hidden = true;

    const useResolver = el('input', { type: 'checkbox', class: 'switch' });
    useResolver.checked = true;

    body.append(problem,
      el('p', { class: 'lede',
        text: 'This machine will listen for devices dialling in, with a tunnel '
          + 'on 10.9.0.0/24, UDP 51820, and a new key. You add devices '
          + 'afterwards, one at a time.' }),
      /* The other shape, named rather than hidden. Somebody who wants to
       * route through a provider is in the wrong drawer, and finding that
       * out after creating a tunnel they then have to delete is a worse
       * way to learn it. */
      el('p', { class: 'fwhint',
        text: 'To send this network\u2019s traffic out through somebody '
          + 'else\u2019s VPN instead, use Import rather than this \u2014 '
          + 'that is a configuration they give you, and it works the other '
          + 'way round.' }),
      el('div', { class: 'togglerow' },
        el('div', { class: 'grow' },
          el('div', { class: 'togglelabel',
            text: 'Send name lookups through this appliance' }),
          el('p', { class: 'dim',
            text: 'Devices on the tunnel use this resolver, so lookups are '
              + 'cached here and don’t leak to whatever network the device '
              + 'happens to be on. Turning it off leaves each device using '
              + 'whatever resolver it already had.' })),
        useResolver),
      el('div', { class: 'fwactions' },
        ctx.button('Create it', async () => {
          try {
            /* The whole body inside the handler, not just the call: an
             * exception outside one leaves the button restored, the
             * drawer open and no message, which is the "nothing happens"
             * failure from 1.3.1. */
            const dns = useResolver.checked ? '10.9.0.1' : '';
            await opts.onCreate(dns);
            ctx.drawer.close();
          } catch (err) {
            clear(problem).append(el('span', {
              text: String(err && err.message ? err.message : err),
            }));
            problem.hidden = false;
          }
        }, { class: 'root', busy: 'Creating\u2026' })),
      /* Said only for a tunnel that listens.
       *
       * A tunnel this machine dials out through needs no firewall rule at
       * all: the replies come back on a connection this end opened, which
       * the stateful rule already accepts. Telling somebody to open a
       * port they do not need is worse than saying nothing -- it is a
       * hole in their firewall justified by the panel.
       */
      el('p', { class: 'fwhint',
        text: 'Devices dial in to this machine, so UDP 51820 has to reach '
          + 'it. That takes a firewall rule and, usually, a forwarded port '
          + 'on whatever is upstream. Both are separate changes, on '
          + 'purpose. You couldn’t trust a page that quietly opened a port while doing '
          + 'something else.' }));
  });
}

/* openPeerDrawer adds one device, then shows its configuration once.
 *
 * Two stages in one drawer rather than two drawers: the second stage is
 * the only chance to copy the key, and a person who has just pressed a
 * button expects the result where they are looking.
 */
export function openPeerDrawer(ctx, opts) {
  const { el, clear } = ctx;
  const { model } = opts;

  /* The next free address in the tunnel range.
   *
   * Worked out rather than asked for: the person adding a phone does not
   * have an opinion about which address it gets, and picking one by hand
   * is how two devices end up with the same one -- a fault WireGuard does
   * not report and which shows up as one device intermittently not
   * working.
   */
  const used = new Set();
  for (const p of model.peers || []) {
    for (const a of p.allowed_ips || []) used.add(a.split('/')[0]);
  }
  const base = (model.addresses && model.addresses[0]) || '10.9.0.1/24';
  const prefix = base.split('/')[0].split('.').slice(0, 3).join('.') + '.';
  let suggested = '';
  for (let i = 2; i < 255; i++) {
    if (!used.has(prefix + i)) { suggested = prefix + i; break; }
  }

  ctx.drawer.open('Add a device', (body) => {
    const problem = el('div', { class: 'err' });
    problem.hidden = true;

    const name = el('input', { type: 'text', placeholder: 'phone' });
    const address = el('input', { type: 'text' });
    address.value = suggested;
    const endpoint = el('input', { type: 'text', placeholder: 'vpn.example.org:51820' });

    const form = el('div', {},
      field(el, 'Name', name, 'What to call it on this page. WireGuard does '
        + 'not use it.'),
      field(el, 'Address on the tunnel', address,
        'The next free one is filled in. Two devices with the same address '
        + 'is a fault WireGuard doesn’t report.'),
      field(el, 'How this device reaches home', endpoint,
        'The address or name that reaches this machine from outside, and '
        + 'the port. The panel can’t work this out \u2014 it depends on '
        + 'your connection and whether you have a name that follows it.'));

    const actions = el('div', { class: 'fwactions' },
      ctx.button('Add it', async () => {
        try {
          if (!address.value.trim()) {
            throw new Error('The device needs an address on the tunnel.');
          }
          if (!endpoint.value.trim()) {
            throw new Error('Without an address to dial, the device can’t '
              + 'reach this machine.');
          }
          const config = await opts.onCreate({
            name: name.value.trim(),
            address: address.value.trim() + '/32',
            endpoint: endpoint.value.trim(),
            dns: model.dns || '',
          });
          showConfig(config);
        } catch (err) {
          clear(problem).append(el('span', {
            text: String(err && err.message ? err.message : err),
          }));
          problem.hidden = false;
        }
      }, { class: 'root', busy: 'Adding\u2026' }));

    body.append(problem, form, actions,
      el('p', { class: 'fwhint', text: opts.applyNote }));

    /* The second stage, replacing the form in place.
     *
     * Not a new drawer: closing one and opening another loses the sense
     * that this is the result of what was just done, and the result is
     * the part that cannot be recovered.
     */
    const showConfig = (made) => {
      /* The text, and from 1.225.0 its QR code: a phone scans it in the
       * WireGuard app (+, Create from QR code); a laptop takes the text. */
      const config = typeof made === 'string' ? made : made.text;
      const rows = (made && made.qr) || [];
      clear(body).append(
        el('div', { class: 'ok-note' },
          el('span', { text: 'The device is added and the tunnel is back up.' })),
        rows.length && ctx.qr ? el('figure', { class: 'wifijoin' }, ctx.qr(rows, 240, 'A QR code with this device\u2019s tunnel'),
          el('figcaption', { class: 'dim', text: 'On a phone: in the WireGuard app, press + and choose Create from QR code.' })) : '',
        el('p', { class: 'lede',
          text: 'On a laptop: copy this into a file ending in .conf, and import it in the WireGuard app. '
            + 'It contains that device\u2019s private key.' }),
        /* Read-only rather than disabled: a disabled textarea cannot be
         * selected, and selecting it is the entire purpose. */
        el('textarea', { rows: '14', readonly: 'readonly', class: 'peerconf' },
          config),
        el('div', { class: 'fwactions' },
          ctx.button('Copy', async () => {
            try {
              await navigator.clipboard.writeText(config);
            } catch {
              /* Clipboard access can be refused, and a copy button that
               * silently does nothing is worse than one that admits it --
               * the text is on screen and can be selected. */
              clear(problem).append(el('span', {
                text: 'The browser wouldn’t let the panel use the '
                  + 'clipboard. Select the text above instead.',
              }));
              problem.hidden = false;
            }
          }, { class: 'root' }),
          ctx.button('Done', () => ctx.drawer.close(), { class: 'quiet' })),
        problem,
        el('p', { class: 'fwhint',
          text: 'You only see this once. panel only keeps the public half '
            + 'of this device\u2019s key, so it can’t show the '
            + 'configuration again. If a device loses it, remove the device '
            + 'and add it back.' }));
    };
  });
}

/* openPeerDetail shows one device, and is where renaming and removing
 * live.
 *
 * There is little to edit. WireGuard identifies a peer by its public key,
 * which cannot change without it being a different peer, and the address
 * it is allowed to use is the one it was issued. What is left is the
 * name -- the panel's own concept, which wg-quick has no field for -- and
 * the decision to remove it.
 *
 * Which is reason enough for a drawer rather than a Remove button in the
 * row: removing a device is not a thing to do with one click from a list,
 * and the drawer is where the consequence can be stated.
 */
export function openPeerDetail(ctx, opts) {
  const { el, clear } = ctx;
  const p = opts.peer;

  ctx.drawer.open(p.name || 'unnamed device', (body) => {
    const problem = el('div', { class: 'err' });
    problem.hidden = true;
    const fail = (msg) => {
      clear(problem).append(el('span', {
        text: String(msg && msg.message ? msg.message : msg),
      }));
      problem.hidden = false;
    };

    const name = el('input', { type: 'text', placeholder: 'phone' });
    name.value = p.name || '';

    /* Shown with their current values, so an empty box is a choice
     * rather than an omission -- which is what lets the save send a
     * keepalive of 0 meaning "none" without guessing. */
    const allowed = el('input', { type: 'text', placeholder: '10.9.0.2/32' });
    allowed.value = (p.allowed_ips || []).join(', ');

    const keepalive = el('input', { type: 'number', min: '0', max: '65535' });
    keepalive.value = String(p.keepalive || 0);

    const row = (label, value) => el('div', { class: 'setrow' },
      el('span', { class: 'setlabel', text: label }),
      el('span', { class: 'setval' }, el('code', { text: value })));

    body.append(problem,
      el('div', { class: 'fwfield' },
        el('label', { class: 'fwlabel', text: 'Name' }),
        name,
        el('p', { class: 'fwhint',
          text: 'What to call it on this page. WireGuard doesn’t use it, '
            + 'so changing it affects nothing but this list.' })),
      /* What this end routes to the peer -- NOT "the address on the
       * tunnel", which is what it said.
       *
       * For a device dialling in they are usually the same thing, a
       * single /32, which is why the wrong label went unnoticed. For this
       * machine dialling OUT to a server they are not: the peer's
       * allowed_ips is the whole network beyond it, 10.0.8.0/24, and the
       * page called that "the address on the tunnel" while this
       * machine's own address -- 10.0.8.3/32 -- appeared nowhere at all.
       */
      row('Routed to this device', (p.allowed_ips || []).join(', ') || '\u2014'),
      row('Last seen', p.active ? 'just now' : (p.lastSeen ? 'not recently' : 'never')),
      row('Heard from', p.endpoint || 'never'),
      row('Transferred', ctx.fmt.bytes((p.rx || 0) + (p.tx || 0))),
      /* The key, shown because it is how somebody matches this entry
       * against the device in front of them -- and it is public, so there
       * is nothing lost by showing it. */
      row('Its public key', p.public_key || '\u2014'),

      /* What this end accepts from the peer, and routes to it.
       *
       * The consequential field on this drawer: narrowing it silently
       * stops traffic that was working, and it is the one somebody needs
       * after adding a device whose subnet has changed. Comma separated
       * because that is what the file uses and what somebody pasting
       * from a config will have.
       */
      el('div', { class: 'field' },
        el('label', { class: 'lbl', text: 'allowed addresses' }),
        allowed,
        el('p', { class: 'fwhint',
          text: 'What this end accepts from the device and routes back to '
            + 'it. Narrowing this stops traffic that was working.' })),

      /* Keepalive, which only matters behind NAT.
       *
       * 0 is a real setting and the default -- send none -- so the field
       * says so rather than leaving somebody to guess whether empty
       * means off or unchanged.
       */
      el('div', { class: 'field' },
        el('label', { class: 'lbl', text: 'keepalive (seconds)' }),
        keepalive,
        el('p', { class: 'fwhint',
          text: '0 sends none, which is right unless the device is behind '
            + 'NAT and needs the mapping held open. 25 is the usual value.' })),

      el('div', { class: 'fwactions' },
        ctx.button('Save changes', async () => {
          try {
            await opts.onEdit(p, {
              name: name.value.trim(),
              allowed_ips: allowed.value.split(',')
                .map((s) => s.trim()).filter(Boolean),
              /* An empty box means zero, not "unchanged": the field is
               * always shown with its current value, so blank is a
               * deliberate choice to send none. */
              keepalive: Number(keepalive.value.trim() || 0),
            });
            ctx.drawer.close();
          } catch (err) {
            fail(err);
          }
        }, { class: 'root', busy: 'Saving\u2026' })),
      el('p', { class: 'fwhint', text: opts.applyNote }),
      el('hr'),
      /* One sentence, under the button rather than above it.
       *
       * Three sentences of prose sat above the Remove button in a drawer
       * that has no other prose, so the warning was the largest thing in
       * the panel and the action it described was the smallest. The
       * second and third sentences explained WHY it cannot be undone,
       * which matters less than THAT it cannot -- somebody deciding
       * whether to press it needs the fact, not the mechanism.
       */
      el('div', { class: 'fwactions' },
        ctx.button('Remove this device', async () => {
          try {
            await opts.onRemove(p);
            ctx.drawer.close();
          } catch (err) {
            fail(err);
          }
        }, { class: 'danger', busy: 'Removing\u2026' })),
      /* The consequence, under the button rather than above it.
       *
       * Three sentences of prose sat above Remove in a drawer with no
       * other prose, so the warning was the largest thing in the panel
       * and the action it described was the smallest. It said THAT it
       * cannot be undone and then twice why -- and somebody deciding
       * whether to press needs the fact, not the mechanism.
       */
      el('p', { class: 'fwhint',
        text: 'This can’t be undone \u2014 the device would need a new '
          + 'configuration to come back.' }));
  });
}

/* Deleting the tunnel (1.91.12).
 *
 * Until now the page could take the tunnel down and remove peers, and
 * nothing more -- so "removing the tunnel" left its file, its stored
 * settings (which put the file back at every start), split tunnelling and
 * anything that started it at boot. The broker's vpn.tunnel.delete undoes
 * all of it; this is the door to it.
 *
 * Typing the tunnel's name arms the button, because the private key goes
 * with it: every device that used the tunnel needs a new configuration if
 * one is set up again. The button is HIDDEN until then rather than
 * disabled, as elsewhere on these pages -- a greyed-out control is still
 * one somebody reads and wonders about.
 */
export function openDeleteTunnelDrawer(ctx, opts) {
  const { el, clear } = ctx;
  const iface = opts.iface;

  ctx.drawer.open('Delete the tunnel', (body) => {
    const problem = el('div', { class: 'err' });
    problem.hidden = true;
    const fail = (msg) => {
      clear(problem).append(el('span', {
        text: String(msg && msg.message ? msg.message : msg),
      }));
      problem.hidden = false;
    };

    const typed = el('input', { type: 'text', placeholder: iface,
      autocomplete: 'off', spellcheck: 'false' });

    const go = ctx.button('Delete the tunnel', async () => {
      try {
        await opts.onDelete(typed.value.trim());
        ctx.drawer.close();
      } catch (err) {
        fail(err);
      }
    }, { class: 'danger', busy: 'Deleting…' });
    go.hidden = true;
    typed.oninput = () => { go.hidden = typed.value.trim() !== iface; };

    body.append(problem,
      el('p', { class: 'lede',
        text: 'This takes the tunnel down and removes it from this machine: '
          + 'its settings and private key, split tunnelling, and anything '
          + 'that starts it at boot.' }),
      el('p', { class: 'fwhint',
        text: opts.serves
          ? 'Every device that used it stops working and would need a new '
            + 'configuration.'
          : 'This machine stops dialling out. To use it again, import the '
            + 'file you were given.' }),
      el('div', { class: 'field' },
        el('label', { class: 'lbl', text: 'type ' + iface + ' to confirm' }),
        typed),
      el('div', { class: 'fwactions' }, go),
      el('p', { class: 'fwhint', text: 'This can’t be undone.' }));
  });
}

/* Editing one interface.
 *
 * # THIS IS THE MOST DANGEROUS DRAWER IN THE PANEL
 *
 * A wrong firewall rule can lock somebody out of the panel. A wrong
 * interface configuration can take the machine off the network entirely --
 * no panel, no ssh, and on an appliance in a cupboard that means a walk
 * and a keyboard.
 *
 * And there is no dry run. nftables has `nft -c -f` and dnsmasq has
 * `--test`; ifupdown has nothing at all, so the only way to find out
 * whether a configuration works is to apply it.
 *
 * Three things stand in place of a check, and the drawer's job is to make
 * the second and third visible:
 *
 *   - the model refuses what it can see is wrong (an address with no
 *     prefix and no netmask, a method it does not write);
 *   - `Evaluate` says whether this would cut off the person asking, and
 *     honestly says "I cannot tell" when the answer depends on a DHCP
 *     lease that has not arrived;
 *   - the rollback timer puts the old file back if nobody confirms.
 *
 * The third is the real protection. The drawer says so rather than
 * implying the change is safe because it was accepted.
 */

function field(el, label, control, hint) {
  return el('div', { class: 'fwfield' },
    el('label', { class: 'fwlabel', text: label }),
    control,
    hint ? el('p', { class: 'fwhint', text: hint }) : null);
}

/* openInterfaceEditor(ctx, opts)
 *
 * opts.iface     the interface as the file has it, or null for one the
 *                kernel has and the file does not
 * opts.name      the interface name
 * opts.onRender  given the edited interface; returns the rendered file and
 *                what it would do to the caller
 * opts.onApply   given the render result; commits it
 */
export function openInterfaceEditor(ctx, opts) {
  const { el, clear } = ctx;
  const cur = opts.iface || {};

  ctx.drawer.open(opts.name, (body) => {
    const problem = el('div', { class: 'err' });
    problem.hidden = true;

    const fail = (msg) => {
      clear(problem).append(el('span', {
        text: String(msg && msg.message ? msg.message : msg),
      }));
      problem.hidden = false;
    };

    /* Method first, because it decides whether the rest of the form means
     * anything. A DHCP interface has no address to set. */
    const method = el('select', {});
    for (const [value, label] of [
      ['dhcp', 'Get an address automatically (DHCP)'],
      ['static', 'Use a fixed address'],
      ['manual', 'Bring it up with no address'],
    ]) {
      const o = el('option', { value, text: label });
      if ((cur.method || 'dhcp') === value) o.setAttribute('selected', 'selected');
      method.append(o);
    }

    const address = el('input', { type: 'text', placeholder: '192.168.50.1/24' });
    address.value = cur.address || '';
    const netmask = el('input', { type: 'text', placeholder: '255.255.255.0' });
    netmask.value = cur.netmask || '';
    const gateway = el('input', { type: 'text', placeholder: '192.168.50.254' });
    gateway.value = cur.gateway || '';
    /* Its DNS servers (1.131.0, decision 176): up to three, written as
     * dns-nameservers. A new fixed address starts with the gateway in
     * it -- at home the router answers DNS -- and follows the gateway as
     * it is typed, until this field is typed in itself. */
    const dns = el('input', { type: 'text', placeholder: '192.168.50.254' });
    dns.value = (cur.dns || []).join(' ');
    let dnsOwn = cur.method === 'static';
    if (!dnsOwn && !dns.value) dns.value = gateway.value;
    gateway.addEventListener('input', () => { if (!dnsOwn) dns.value = gateway.value; });
    dns.addEventListener('input', () => { dnsOwn = true; });

    const auto = el('input', { type: 'checkbox', class: 'switch' });
    auto.checked = cur.auto !== false;

    /* The static fields, hidden when they mean nothing.
     *
     * Shown and hidden rather than disabled: a greyed-out field somebody
     * cannot use is still a field they read and wonder about.
     */
    const staticFields = el('div', {},
      field(el, 'Address', address,
        'With a prefix \u2014 192.168.50.1/24 \u2014 or without one, and fill '
          + 'in the netmask below.'),
      field(el, 'Netmask', netmask,
        'Only needed if the address above has no prefix.'),
      field(el, 'Gateway', gateway,
        'Optional. The address traffic leaves through, for an uplink.'),
      field(el, 'DNS servers', dns,
        'Up to three, separated by spaces \u2014 usually the router. Left empty, '
          + 'this interface gives the machine no DNS servers.'));

    const syncMethod = () => {
      staticFields.hidden = method.value !== 'static';
    };
    method.addEventListener('change', syncMethod);
    syncMethod();

    body.append(problem,
      cur.extra
        ? /* An honest note rather than a hidden surprise. Somebody whose
           * stanza has a pre-up should know the form is not the whole of
           * it -- and that what it does not show, it keeps. */
          el('p', { class: 'lede',
            text: 'This interface has ' + cur.extra
              + (cur.extra === 1 ? ' setting' : ' settings')
              + ' panel doesn’t show. panel leaves them exactly as they are.' })
        : null,
      field(el, 'Addressing', method,
        'How this interface gets its address.'),
      staticFields,
      el('div', { class: 'togglerow' },
        el('div', { class: 'grow' },
          el('div', { class: 'togglelabel', text: 'Bring it up at boot' }),
          el('p', { class: 'dim',
            text: 'Off means the interface is configured but left down '
              + 'until something brings it up.' })),
        auto));

    const actions = el('div', { class: 'fwactions' },
      ctx.button('Check it', async () => {
        try {
          /* The whole body inside the handler. An exception outside one
           * leaves the button restored, the drawer open and no message --
           * the "nothing happens" failure from 1.3.1. */
          const want = {
            name: opts.name,
            auto: auto.checked,
            family: 'inet',
            method: method.value,
            address: method.value === 'static' ? address.value.trim() : '',
            netmask: method.value === 'static' ? netmask.value.trim() : '',
            gateway: method.value === 'static' ? gateway.value.trim() : '',
            dns: method.value === 'static' ? dns.value.split(/[\s,]+/).filter(Boolean) : [],
          };
          const got = await opts.onRender(want);
          if (!got.ok) {
            throw new Error((got.problems || ['that won’t work']).join('; '));
          }
          review(got);
        } catch (err) {
          fail(err);
        }
      }, { class: 'root', busy: 'Checking\u2026' }));

    body.append(actions);

    /* The review stage, replacing the form in place.
     *
     * Not a second drawer: this is the consequence of what was just
     * filled in, and the warning it carries is the only one anybody gets.
     */
    const review = (got) => {
      /* Three states, and they read differently on purpose.
       *
       * "Would cut you off" is a warning with an obvious action. "Cannot
       * tell" is the common case -- a DHCP interface has no address in
       * the file -- and saying so plainly is better than a false
       * reassurance. "Still reachable" is the only one that should feel
       * routine.
       */
      let verdict;
      if (got.strands) {
        verdict = el('div', { class: 'err' },
          el('span', { text: 'This would cut off the connection you are using.' }),
          el('span', { class: 'hint', text: got.why }));
      } else if (!got.certain) {
        verdict = el('div', { class: 'warn' },
          el('span', { text: 'The panel can’t tell whether this will cut you off.' }),
          el('span', { class: 'hint', text: got.why }));
      } else {
        verdict = el('div', { class: 'ok-note' },
          el('span', { text: 'You should still be able to reach the panel.' }),
          el('span', { class: 'hint', text: got.why }));
      }

      clear(body).append(
        problem,
        verdict,
        el('p', { class: 'lede',
          text: 'Applying this brings ' + opts.name + ' down and back up. '
            + 'Other interfaces are left alone \u2014 the uplink keeps '
            + 'working unless this is the uplink.' }),
        /* The file itself, because there is no dry run and this is the
         * only chance to see what will actually be written. */
        el('textarea', { rows: '12', readonly: 'readonly', class: 'peerconf' },
          got.body),
        el('div', { class: 'fwactions' },
          ctx.button('Apply it', async () => {
            try {
              await opts.onApply(got);
              ctx.drawer.close();
            } catch (err) {
              fail(err);
            }
          }, { class: 'root', busy: 'Applying\u2026' }),
          ctx.button('Go back', () => ctx.drawer.close(), { class: 'quiet' })),
        el('p', { class: 'fwhint',
          text: 'You can’t test an interface configuration without '
            + 'applying it, so this one is on trial. Confirm it in the '
            + 'band at the top of the page, or it puts itself back.' }));
    };
  });
}

/* The port forward editor.
 *
 * "Let something on the inside be reachable from outside" -- the thing
 * people actually buy a router to do, and the last authored piece of the
 * firewall mockup.
 *
 * # IT WRITES TWO RULES, NOT ONE
 *
 * A DNAT rule rewrites where a packet is going. It does not decide whether
 * the packet is allowed to continue, and the forward chain's policy is
 * drop -- so a forward on its own rewrites the destination and then
 * discards the packet. nftconf refuses exactly that ("nothing in the
 * forward chain accepts traffic to 10.0.0.14, so this would rewrite the
 * packet and then drop it"), which is the right refusal and a terrible
 * thing to hand somebody who just filled in a form.
 *
 * So this creates the pair: the dnat, and an accept in the forward chain
 * for the traffic it produces. They are made together, deleted together,
 * and the accept is not something anybody has to know about. Anyone who
 * does know will see it among the rules, labelled as belonging to the
 * forward.
 */

const PROTOS = [['tcp', 'tcp'], ['udp', 'udp']];

function field(el, label, control, hint) {
  return el('div', { class: 'fwfield' },
    el('label', { class: 'fwlabel', text: label }),
    control,
    hint ? el('p', { class: 'fwhint', text: hint }) : null);
}

/* The accept rule that makes a forward work.
 *
 * Its id is derived from the forward's, so the pair can be found again
 * without storing a link: deleting forward "fwd_1" deletes "fwd_1_allow".
 * A separate field holding the relationship would be a field that can go
 * stale.
 */
function allowIDFor(forwardID) {
  return forwardID + '_allow';
}

function newForwardID(existing) {
  const taken = new Set((existing || []).map((n) => n.id));
  for (let n = 1; ; n++) {
    const id = 'fwd_' + n;
    if (!taken.has(id)) return id;
  }
}

/* openForwardEditor(ctx, opts)
 *
 * opts.model    the whole ruleset
 * opts.forward  the NAT rule being edited, or null to add one
 * opts.ifaces   what the interface picker offers
 * opts.onApply  given the edited ruleset; renders, checks and commits
 */
export function openForwardEditor(ctx, opts) {
  const { el, clear } = ctx;
  const { model, forward, ifaces, onApply } = opts;
  const adding = !forward;

  ctx.drawer.open(adding ? 'Forward a port' : 'Edit this port forward', (body) => {
    const problem = el('div', { class: 'err' });
    problem.hidden = true;

    /* Arriving on: the uplink by default, because a forward almost always
     * means "from the internet". Offered rather than assumed, since a
     * forward from one internal network to another is a real thing. */
    const wan = (ifaces || []).find((i) => i.role === 'wan');
    const inSel = el('select');
    for (const i of [{ name: '', role: '' }, ...(ifaces || [])]) {
      const text = i.name
        ? (i.role ? i.name + ' (' + i.role + ')' : i.name)
        : 'any interface';
      const o = el('option', { value: i.name, text });
      const current = forward ? forward.in : (wan ? wan.name : '');
      if (i.name === (current || '')) o.selected = true;
      inSel.append(o);
    }

    const protoSel = el('select');
    for (const [v, text] of PROTOS) {
      const o = el('option', { value: v, text });
      if (v === (forward ? forward.proto : 'tcp')) o.selected = true;
      protoSel.append(o);
    }

    const port = el('input', { type: 'text', value: forward ? forward.port : '',
      placeholder: '443' });
    const to = el('input', { type: 'text', value: forward ? forward.to : '',
      placeholder: '10.0.0.14' });
    const toPort = el('input', { type: 'text', value: forward ? forward.to_port : '',
      placeholder: 'the same port' });
    const label = el('input', { type: 'text', value: forward ? forward.label : '',
      placeholder: 'home server' });

    body.append(problem,
      field(el, 'Arriving on', inSel,
        'Which side the connection comes from. The uplink is the usual answer.'),
      field(el, 'Protocol', protoSel),
      field(el, 'Port', port,
        'The port on the outside \u2014 what someone on the internet connects to.'),
      field(el, 'To', to,
        'The machine on the inside that should answer.'),
      field(el, 'On port', toPort,
        'Leave empty to use the same port. Set it when the inside service '
          + 'listens somewhere else.'),
      field(el, 'Note', label, 'What this is for.'));

    const fail = (msg) => {
      clear(problem).append(el('span', { text: msg }));
      problem.hidden = false;
    };

    const apply = async () => {
      try {
        await applyForward();
      } catch (err) {
        console.error('firewall: applying the port forward failed', err);
        fail(String(err && err.message ? err.message : err));
      }
    };

    const applyForward = async () => {
      const id = forward ? forward.id : newForwardID(model && model.nat);
      const edited = {
        id,
        kind: 'forward',
        in: inSel.value,
        proto: protoSel.value,
        port: port.value.trim(),
        to: to.value.trim(),
        to_port: toPort.value.trim(),
        label: label.value.trim(),
      };

      /* Checked here because these are the two mistakes the form can
       * actually produce, and catching them leaves the fields in front of
       * the person. Everything else -- address syntax, port ranges, the
       * forward-chain check -- is the broker's, which validates properly.
       */
      if (!edited.port) {
        fail('Which port should be forwarded?');
        return;
      }
      if (!edited.to) {
        fail('Where should it go? Give the address of the machine inside.');
        return;
      }
      /* Said here as well as refused by the broker, because this is the
       * one mistake that costs somebody their way in -- and the broker's
       * message arrives after they have pressed the button. 443 is the
       * obvious port to forward and the panel's own port; forwarding it
       * redirects the panel itself.
       *
       * The numbers come from the model rather than being hardcoded, so
       * an appliance on a different port gets the right warning. */
      const reserved = [
        [model && model.panel_port, 'the panel'],
        [model && model.ssh_port, 'ssh'],
      ];
      for (const [p, what] of reserved) {
        if (p && edited.proto === 'tcp' && edited.port === String(p)) {
          fail('tcp/' + p + ' is how you reach ' + what + ' on this machine. '
            + 'Forwarding it would redirect ' + what + ' itself and lock you '
            + 'out. Pick another outside port. You can still send it to '
            + 'port ' + p + ' on the inside.');
          return;
        }
      }

      const next = JSON.parse(JSON.stringify(model || { rules: [], nat: [] }));
      next.rules = next.rules || [];
      next.nat = next.nat || [];

      /* The accept that makes it work. See the note at the top of this
       * file: without it nftconf refuses the forward, and rightly -- a
       * dnat with no accept rewrites the packet and drops it. */
      const allow = {
        id: allowIDFor(id),
        action: 'accept',
        chain: 'forward',
        proto: edited.proto,
        to: edited.to,
        port: edited.to_port || edited.port,
        label: (edited.label ? edited.label + ' \u2014 ' : '')
          + 'lets the forwarded traffic through',
      };

      if (adding) {
        next.nat.push(edited);
        next.rules.push(allow);
      } else {
        next.nat = next.nat.map((n) => (n.id === id ? edited : n));
        const at = next.rules.findIndex((r) => r.id === allow.id);
        if (at >= 0) next.rules[at] = allow;
        else next.rules.push(allow);
      }

      await onApply(next);
      ctx.drawer.close();
    };

    const buttons = el('div', { class: 'fwactions' },
      ctx.button('Check and apply', apply, { class: 'root', busy: 'Applying\u2026' }));

    if (!adding) {
      buttons.append(ctx.button('Remove this forward', async () => {
        try {
          const next = JSON.parse(JSON.stringify(model));
          // Both halves, or the accept is left behind as a hole nobody
          // remembers opening.
          next.nat = (next.nat || []).filter((n) => n.id !== forward.id);
          next.rules = (next.rules || []).filter((r) => r.id !== allowIDFor(forward.id));
          await onApply(next);
          ctx.drawer.close();
        } catch (err) {
          console.error('firewall: removing the port forward failed', err);
          fail(String(err && err.message ? err.message : err));
        }
      // `danger`: removing a forward closes a way in that something
      // may be relying on, and it was styled like Cancel.
      }, { class: 'danger', busy: 'Removing\u2026' }));
    }

    body.append(buttons,
      el('p', { class: 'fwhint',
        text: 'This opens a way in from outside. It is applied provisionally '
          + 'like any firewall change \u2014 if it goes wrong, the previous '
          + 'ruleset comes back on its own.' }));
  });
}

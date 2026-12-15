/* The rule editor.
 *
 * A drawer, opened by clicking a rule or the Add a rule button, as the
 * mockup has it. Separate file from the page because the page is a list and
 * this is a form, and the two share nothing but the model.
 *
 * # EVERY SAVE GOES THROUGH COMMIT-CONFIRM
 *
 * There is no "just apply this". A rule change is rendered, checked with
 * `nft -c`, committed with a rollback timer, and undone unless somebody
 * confirms -- and confirming requires the panel still being reachable,
 * which is the whole point. The shell's band carries the countdown on
 * every page.
 *
 * That is why this file has no Save button that writes and returns. It has
 * "Check and apply", and what comes back is a countdown somebody has to
 * answer.
 *
 * # WHY THE FIELDS ARE PICKERS
 *
 * An interface field that takes free text produces rules that match
 * nothing: nftables accepts `iifname "eth7"` on a machine with no eth7,
 * because interfaces come and go, so a typo loads cleanly and silently
 * matches no packet. For an accept rule that is a service that does not
 * work; for a drop rule it is a hole somebody believes is closed. The
 * machine knows its own interfaces, so the field offers them --
 * scripts/field-choices-check.mjs enforces this, and it exists because
 * this exact bug shipped once.
 */

/* The choices a rule's fields can take.
 *
 * Kept here rather than inlined so the two forms (filter rule, NAT rule)
 * cannot drift into offering different vocabularies for the same field.
 */
const ACTIONS = ['accept', 'drop'];
const CHAINS = [
  ['input', 'input \u2014 traffic to this machine'],
  ['forward', 'forward \u2014 traffic passing through'],
  ['output', 'output \u2014 traffic from this machine'],
];
const PROTOS = [
  ['', 'any'],
  ['tcp', 'tcp'],
  ['udp', 'udp'],
  ['icmp', 'icmp'],
  ['icmpv6', 'icmpv6'],
];

/* A field: a label, a control, and a line saying what it means.
 *
 * The hint is not decoration. Every field here can be left empty and
 * empty never means the same thing twice -- an empty port is "any port",
 * an empty interface is "any interface", an empty note is nothing at all.
 * A form where blank means three different things needs to say which.
 */
function field(el, label, control, hint) {
  return el('div', { class: 'fwfield' },
    el('label', { class: 'fwlabel', text: label }),
    control,
    hint ? el('p', { class: 'fwhint', text: hint }) : null);
}

function selectOf(el, options, value) {
  const sel = el('select');
  for (const opt of options) {
    const [v, text] = Array.isArray(opt) ? opt : [opt, opt];
    const o = el('option', { value: v, text });
    if (v === (value || '')) o.selected = true;
    sel.append(o);
  }
  return sel;
}

/* The interface picker, and the reason this module has a form helper at
 * all.
 *
 * Offers what the machine has, with each interface's role beside it --
 * "eth0 (wan)" rather than "eth0", because somebody choosing which side a
 * rule applies to is asking about the uplink and the LAN, not about
 * kernel device names. "any" first because most rules do not care.
 *
 * The last option is free text, reached deliberately: an interface that is
 * down, or one that does not exist yet, is a legitimate thing to write a
 * rule about, and refusing it outright would make the picker a cage. It is
 * an explicit choice rather than the default, so the wrong thing stops
 * being the easy thing.
 */
function interfaceField(el, label, ifaces, value, hint) {
  const known = (ifaces || []).map((i) =>
    [i.name, i.role ? i.name + ' (' + i.role + ')' : i.name]);
  const options = [['', 'any interface'], ...known];

  const isKnown = !value || known.some(([n]) => n === value);
  options.push(['__other', 'something else\u2026']);

  const sel = selectOf(el, options, isKnown ? value : '__other');
  const free = el('input', {
    type: 'text',
    placeholder: 'em0, egress, a group',
    value: isKnown ? '' : value,
  });
  free.hidden = isKnown;

  sel.addEventListener('change', () => {
    free.hidden = sel.value !== '__other';
    if (!free.hidden) free.focus();
  });

  const box = el('div', {}, sel, free);
  box.value = () => (sel.value === '__other' ? free.value.trim() : sel.value);
  return { node: field(el, label, box, hint), value: box.value };
}

function textField(el, label, value, placeholder, hint) {
  const input = el('input', { type: 'text', value: value || '', placeholder: placeholder || '' });
  return { node: field(el, label, input, hint), value: () => input.value.trim() };
}

function selectField(el, label, options, value, hint) {
  const sel = selectOf(el, options, value);
  return { node: field(el, label, sel, hint), value: () => sel.value };
}

/* Rule ids are how a counter is paired with its rule and how the page
 * keys its table, so they have to be stable and they have to be valid
 * nftables identifiers. Generated rather than asked for: nobody opening
 * this drawer wants to invent one, and letting them would be another
 * field to validate.
 */
function newRuleID(existing) {
  const taken = new Set((existing || []).map((r) => r.id));
  for (let n = 1; ; n++) {
    const id = 'rule_' + n;
    if (!taken.has(id)) return id;
  }
}

/* openRuleEditor(ctx, opts)
 *
 * opts.model    the whole ruleset, needed for the id generator and to
 *               rebuild it around the edited rule
 * opts.rule     the rule being edited, or null to add one
 * opts.ifaces   what the interface pickers offer
 * opts.onApply  given the edited ruleset; does the check-and-commit
 */
export function openRuleEditor(ctx, opts) {
  const { el, clear } = ctx;
  const { model, rule, ifaces, onApply } = opts;
  const adding = !rule;

  ctx.drawer.open(adding ? 'Add a rule' : 'Edit this rule', (body) => {
    const problem = el('div', { class: 'err' });
    problem.hidden = true;

    const action = selectField(el, 'Action', ACTIONS, rule ? rule.action : 'accept',
      'accept lets the traffic through. drop throws it away without a reply.');
    const chain = selectField(el, 'Applies to', CHAINS, rule ? rule.chain : 'input');
    const inIf = interfaceField(el, 'Arriving on', ifaces, rule ? rule.in : '',
      'Which side the traffic comes from. Leave as any for a rule about the whole machine.');
    const proto = selectField(el, 'Protocol', PROTOS, rule ? rule.proto : '');
    const from = textField(el, 'From', rule ? rule.from : '',
      '10.0.0.0/24, @panel_blocklist, !10.0.0.0/8',
      'An address or network. A leading ! means "anywhere except". Empty is anywhere.');
    const to = textField(el, 'To', rule ? rule.to : '', 'anywhere',
      'self means this machine\u2019s own addresses. Leave empty for anywhere.');
    const port = textField(el, 'Port', rule ? rule.port : '', 'any port',
      'A number or a range like 8000-8010. Only meaningful with tcp or udp.');
    const label = textField(el, 'Note', rule ? rule.label : '',
      'why this rule exists',
      'For whoever reads these rules in six months, including you.');

    body.append(problem,
      action.node, chain.node, inIf.node, proto.node,
      from.node, to.node, port.node, label.node);

    const fail = (msg) => {
      clear(problem).append(el('span', { text: msg }));
      problem.hidden = false;
    };

    const apply = async () => {
      /* The whole body, not just the calls.
       *
       * Everything from here to onApply used to sit outside any handler:
       * reading the fields, generating an id, copying the model. An
       * exception in any of it produced precisely the worst symptom --
       * the button restored itself (busyButton's finally does that), the
       * drawer stayed open, no banner appeared, and nothing was written.
       * "Nothing happens" is the hardest failure to diagnose and this
       * code was arranged to produce it.
       *
       * Reported here rather than only logged: a person looking at a form
       * that will not save needs to be told, even if what they are told is
       * a message meant for me. */
      try {
        await applyEdits();
      } catch (err) {
        console.error('firewall: applying the rule failed', err);
        fail(String(err && err.message ? err.message : err));
      }
    };

    const applyEdits = async () => {
      const edited = {
        id: rule ? rule.id : newRuleID(model && model.rules),
        action: action.value(),
        chain: chain.value(),
        in: inIf.value(),
        proto: proto.value(),
        from: from.value(),
        to: to.value(),
        port: port.value(),
        label: label.value(),
        // Preserved rather than offered: a rule that was quick, logged or
        // matching established state stays that way through an edit. The
        // form does not show them because the day-zero rules are the only
        // ones that use them and nothing here should invite somebody to
        // turn off connection tracking by accident.
        quick: rule ? rule.quick : false,
        log: rule ? rule.log : false,
        established: rule ? rule.established : false,
      };

      /* Checked here as well as by the broker, for one reason: a port
       * without tcp or udp is the mistake somebody actually makes, and
       * catching it in the drawer means the field is still in front of
       * them. Everything else is left to the broker, which validates
       * properly -- a second copy of those rules here would be a second
       * thing to keep in step. */
      if (edited.port && edited.proto !== 'tcp' && edited.proto !== 'udp') {
        fail('A port needs a protocol. Choose tcp or udp, or clear the port.');
        return;
      }

      const next = JSON.parse(JSON.stringify(model || { rules: [] }));
      next.rules = next.rules || [];
      if (adding) {
        /* Appended, and that matters: nftables takes the first matching
         * rule, so position is meaning. A new rule goes last, where it
         * cannot silently shadow one that was already working. Moving it
         * is a separate thing somebody can want, and doing it by accident
         * on every add would be worse. */
        next.rules.push(edited);
      } else {
        next.rules = next.rules.map((r) => (r.id === edited.id ? edited : r));
      }

      await onApply(next);
      ctx.drawer.close();
    };

    const buttons = el('div', { class: 'fwactions' },
      ctx.button('Check and apply', apply, { class: 'root', busy: 'Applying\u2026' }));

    if (!adding) {
      /* Deleting is here rather than on the table row: a row with a
       * delete on it invites a click from somebody who meant to read it,
       * and this is a firewall. Reaching it takes opening the rule
       * first. */
      buttons.append(ctx.button('Delete this rule', async () => {
        try {
          const next = JSON.parse(JSON.stringify(model));
          next.rules = (next.rules || []).filter((r) => r.id !== rule.id);
          await onApply(next);
          ctx.drawer.close();
        } catch (err) {
          console.error('firewall: removing the rule failed', err);
          fail(String(err && err.message ? err.message : err));
        }
      /* `danger`, not `quiet`.
        *
        * Deleting a firewall rule can take away the port you are
        * connected over -- that is the whole reason the commit window
        * exists -- and it was styled exactly like Cancel. The one
        * irreversible thing on the drawer looked like the one that does
        * nothing.
        */
      }, { class: 'danger', busy: 'Removing\u2026' }));
    }

    body.append(buttons,
      el('p', { class: 'fwhint',
        text: 'Applying starts a countdown. If the change locks you out, the '
          + 'previous ruleset comes back on its own \u2014 so a mistake here '
          + 'costs a minute, not the machine.' }));
  });
}

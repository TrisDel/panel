/* The DHCP and DNS settings editor.
 *
 * A drawer, like the firewall's rule editor, and for the same reason: a
 * form sitting open on a page somebody opened to read statistics is a
 * form that gets changed by accident.
 *
 * # APPLYING THIS RESTARTS DNSMASQ
 *
 * dnsmasq takes SIGHUP, but SIGHUP re-reads /etc/hosts and the lease file
 * and *not* the configuration -- measured on a real daemon, which went on
 * using the old upstream after a reload. So a change here means a restart:
 * the DNS cache is dropped and DHCP stops answering for a moment.
 *
 * That is why every save goes through commit-confirm. A configuration
 * dnsmasq will not start leaves the network with no DHCP at all, and
 * nobody on it can reach the panel to undo the change -- the rollback has
 * to happen by itself.
 */

function field(el, label, control, hint) {
  return el('div', { class: 'fwfield' },
    el('label', { class: 'fwlabel', text: label }),
    control,
    hint ? el('p', { class: 'fwhint', text: hint }) : null);
}

function textField(el, label, value, placeholder, hint) {
  const input = el('input', {
    type: 'text', value: value === undefined || value === null ? '' : String(value),
    placeholder: placeholder || '',
  });
  return { node: field(el, label, input, hint), value: () => input.value.trim() };
}

/* openSettingsEditor(ctx, opts)
 *
 * opts.model    the settings to start from
 * opts.onApply  given the edited model; renders, checks and commits
 */
export function openSettingsEditor(ctx, opts) {
  const { el, clear } = ctx;
  const { model, onApply } = opts;

  ctx.drawer.open('DHCP and DNS settings', (body) => {
    const problem = el('div', { class: 'err' });
    problem.hidden = true;

    const from = textField(el, 'Address pool starts at', model.dhcp_from,
      '192.168.50.100',
      'The first address handed out. Leave room below it for anything with '
        + 'a fixed address.');
    const to = textField(el, 'and ends at', model.dhcp_to, '192.168.50.200');
    const hours = textField(el, 'Lease time', model.lease_hours, '12',
      'Hours. Shorter means addresses come back sooner when devices leave. '
        + 'Longer means fewer renewals.');
    const upstreams = textField(el, 'Upstream resolvers',
      (model.upstreams || []).join(', '), '1.1.1.1, 9.9.9.9',
      'Where this resolver asks when the answer isn’t cached. Leave it empty to '
        + 'use whatever the uplink gave, usually your provider\u2019s.');
    const cache = textField(el, 'Cache size', model.cache_size, '1000',
      'How many answers to keep. Leave it empty for dnsmasq\u2019s own default. '
        + 'The cache is what makes it worth pointing devices here.');
    /* The shortest time an answer is kept (1.123.0, the operator's answer:
     * 60 s, here). Absent in the model means the default; empty here puts
     * it back; 0 is off. */
    const minTTL = textField(el, 'Keep answers at least',
      model.min_cache_ttl === undefined || model.min_cache_ttl === null ? '60' : String(model.min_cache_ttl),
      '60',
      'Seconds, 0 to 3600. Many sites give their answers a lifetime of '
        + 'seconds. Keeping them a bit longer means more answers come from '
        + 'here. But when a site moves, panel notices later. 0 keeps '
        + 'each answer exactly as long as the site says.');

    /* The home's own domain (1.138.0, decision 197): every device gets it
     * as its search domain, so "media" is found as media.home.arpa. Absent
     * in the model means home.arpa; emptied here, none. */
    const domain = textField(el, 'Home domain',
      model.domain === undefined || model.domain === null ? 'home.arpa' : String(model.domain),
      'home.arpa',
      'Every device gets it to search, so a name below also works as just '
        + '\u201cmedia\u201d on laptops and phones. Names under it are '
        + 'never asked outside. home.arpa is the one meant for homes. Leave it empty '
        + 'for none.');

    /* Local names and reservations as one line each, because that is what
     * they are: `name address` and `mac address name`. A repeating
     * sub-form with add and remove buttons is a lot of interface for a
     * list most households have three entries in, and a textarea can be
     * pasted into and edited with the keyboard.
     *
     * Parsed strictly below -- a line that does not make sense is
     * reported rather than dropped, because a silently ignored line is a
     * name somebody thinks they configured.
     */
    const namesText = (model.local_names || [])
      .map((n) => n.name + ' ' + n.address).join('\n');
    const names = el('textarea', { rows: '4', placeholder: 'nas.lan 10.0.0.14' });
    names.value = namesText;

    const resText = (model.static_leases || [])
      .map((l) => [l.mac, l.address, l.name].filter(Boolean).join(' ')).join('\n');
    const reservations = el('textarea', {
      rows: '4', placeholder: 'b8:27:eb:4a:11:02 10.0.0.14 nas',
    });
    reservations.value = resText;

    /* A checkbox, and the safe direction is checked. The firewall also
     * blocks port 53 from the uplink; this is the second of two
     * independent measures, and the hint says so rather than implying
     * this is the only thing standing between the resolver and the
     * internet. */
    const localOnly = el('input', { type: 'checkbox', class: 'switch' });
    localOnly.checked = model.local_only === undefined || model.local_only === null
      ? true : Boolean(model.local_only);

    /* Query logging, off unless somebody asks.
     *
     * The only way to count blocked queries -- dnsmasq puts them in the
     * same bucket as cache hits -- and the cost is real: one to three
     * lines per lookup, and a record of every name every device on the
     * network asked for, sitting in a file.
     *
     * The second half of that is the bigger decision and the hint says so.
     * A counter on a page is not a reason to start keeping a log of what
     * the household reads.
     */
    const logQueries = el('input', { type: 'checkbox', class: 'switch' });
    logQueries.checked = Boolean(model.log_queries);

    /* Encrypted DNS (1.127.0, the operator's answers): upstream lookups over
     * HTTPS to Cloudflare and Quad9, the upstreams above while it does not
     * answer. Switchable once it is installed; until then, a button that
     * installs it (opts.encrypted, opts.onInstall). */
    const enc = opts.encrypted || {};
    const encrypted = el('input', { type: 'checkbox', class: 'switch' });
    encrypted.checked = Boolean(model.encrypted);
    encrypted.disabled = !enc.installed && !model.encrypted;
    /* Unbound (1.201.0) does it over TLS itself; dnscrypt-proxy over HTTPS before it. */
    const byUnbound = enc.by === 'unbound';
    const encNote = el('p', { class: 'dim',
      text: byUnbound
        ? 'Upstream lookups go to Cloudflare and Quad9 over TLS, so your provider '
          + 'can’t lose or read them. If neither answers, the resolver asks the internet’s own servers '
          + 'directly until they’re back, and the DNS page tells you.'
        : 'Upstream lookups go to Cloudflare and Quad9 over HTTPS, so your provider '
          + 'can’t lose or read them. If that doesn’t answer, panel asks the upstream resolvers above '
          + 'instead, and the DNS page tells you.' });
    /* The install, followed here (1.127.1: it said "Starting" and went
     * back to the button, with nothing about the job or why it failed):
     * each step as it runs, the problem if it fails, and the switch made
     * available when it is done. */
    const encJob = el('p', { class: 'dim', role: 'status' });
    encJob.hidden = true;
    const encErr = el('p', { class: 'err' });
    encErr.hidden = true;
    let installBtn = null;
    const jobLine = (j) => {
      const steps = j.steps || [];
      const at = steps.findIndex((st) => st.state === 'running');
      const cur = at >= 0 ? steps[at] : null;
      if (j.state === 'running') {
        return (cur ? cur.text : 'Starting') + '\u2026 (step ' + (at >= 0 ? at + 1 : 1) + ' of ' + (steps.length || 3) + ')';
      }
      return '';
    };
    const follow = async () => {
      for (let i = 0; i < 600; i++) {
        let st = null;
        try { st = opts.status ? await opts.status() : null; } catch { st = null; }
        const j = st && st.job;
        if (st && st.installed && (!j || j.state !== 'running')) {
          encJob.textContent = 'Installed. Switch it on, then check and apply.';
          encJob.hidden = false;
          encrypted.disabled = false;
          if (installBtn) installBtn.hidden = true;
          return;
        }
        if (j && j.state === 'failed') {
          encJob.hidden = true;
          encErr.textContent = 'Encrypted DNS couldn’t be installed: ' + (j.problem || 'the job failed');
          encErr.hidden = false;
          if (installBtn) installBtn.hidden = false;
          return;
        }
        if (j && j.state === 'running') {
          encJob.textContent = jobLine(j);
          encJob.hidden = false;
        }
        await new Promise((r) => setTimeout(r, opts.pollMs || 2000));
      }
    };
    if (!enc.installed && opts.onInstall) {
      installBtn = ctx.button('Install encrypted DNS', async () => {
        encErr.hidden = true;
        try {
          await opts.onInstall();
        } catch (err) {
          encErr.textContent = 'Encrypted DNS couldn’t be installed: ' + String(err && err.message ? err.message : err);
          encErr.hidden = false;
          return;
        }
        installBtn.hidden = true;
        encJob.textContent = 'Starting\u2026';
        encJob.hidden = false;
        await follow();
      }, { busy: 'Starting\u2026' });
      // An install already running when the drawer opens: followed too.
      if (enc.job && enc.job.state === 'running') {
        installBtn.hidden = true;
        follow();
      }
    }
    const encRow = el('div', { class: 'togglerow' },
      el('div', { class: 'grow' },
        el('div', { class: 'togglelabel', text: byUnbound ? 'Encrypted DNS (DNS over TLS)' : 'Encrypted DNS (DNS over HTTPS)' }), encNote,
        installBtn, encJob, encErr),
      encrypted);

    body.append(problem, from.node, to.node, hours.node, upstreams.node, cache.node, minTTL.node, domain.node,
      field(el, 'Names on this network', names,
        'One per line, a name and the address it should answer with. These '
          + 'only work from inside, and are never sent upstream. A one-word '
          + 'name also answers under the home domain.'),
      field(el, 'Reserved addresses', reservations,
        'One per line, a hardware address, the address to always give it, '
          + 'and a name if you like. It’s worth reserving anything you forward a '
          + 'port to.'),
      el('div', { class: 'togglerow' },
        el('div', { class: 'grow' },
          el('div', { class: 'togglelabel', text: 'Refuse queries from the uplink' }),
          el('p', { class: 'dim',
            text: 'Answer only the networks this machine is attached to. The '
              + 'firewall blocks this too. Leaving both on is on purpose.' })),
        localOnly),
      encRow,
      el('div', { class: 'togglerow' },
        el('div', { class: 'grow' },
          el('div', { class: 'togglelabel', text: 'Log every lookup' }),
          el('p', { class: 'dim',
            text: 'Needed to count blocked queries \u2014 dnsmasq doesn’t '
              + 'report them otherwise. It writes a line or three per '
              + 'lookup, so make sure log rotation is installed, and it '
              + 'keeps a record of every name every device asked for.' })),
        logQueries));

    const fail = (msg) => {
      clear(problem).append(el('span', { text: msg }));
      problem.hidden = false;
    };

    const apply = async () => {
      try {
        /* The whole body inside the handler, not just the call.
         *
         * Reading the fields and building the model can throw too, and an
         * exception outside a handler leaves the button restored, the
         * drawer open and no message -- "nothing happens", which is the
         * hardest failure to diagnose. That shipped once in the
         * firewall's editor (1.3.1).
         */
        const next = JSON.parse(JSON.stringify(model));
        next.dhcp_from = from.value();
        next.dhcp_to = to.value();
        next.lease_hours = parseInt(hours.value(), 10) || 0;
        next.cache_size = cache.value() === '' ? 0 : (parseInt(cache.value(), 10) || 0);
        if (minTTL.value().trim() === '') {
          delete next.min_cache_ttl;
        } else {
          const n = Number(minTTL.value().trim());
          if (!Number.isInteger(n) || n < 0 || n > 3600) {
            fail('Keep answers at least: type a number of seconds from 0 to 3600.');
            return;
          }
          next.min_cache_ttl = n;
        }
        next.domain = domain.value().trim();
        next.upstreams = upstreams.value()
          .split(',')
          .map((s) => s.trim())
          .filter(Boolean);
        next.local_only = localOnly.checked;
        next.log_queries = logQueries.checked;
        next.encrypted = encrypted.checked;

        /* Parsed strictly, and a bad line stops the save.
         *
         * The alternative -- skipping what does not parse -- means
         * somebody adds a name, saves, sees no error, and the name does
         * not work. A message naming the line is worth the interruption.
         */
        const parsed = [];
        for (const [i, line] of names.value.split('\n').entries()) {
          const t = line.trim();
          if (!t) continue;
          const parts = t.split(/\s+/);
          if (parts.length !== 2) {
            fail('Line ' + (i + 1) + ' of the names isn’t "name address": ' + t);
            return;
          }
          parsed.push({ name: parts[0], address: parts[1] });
        }
        next.local_names = parsed;

        const leases = [];
        for (const [i, line] of reservations.value.split('\n').entries()) {
          const t = line.trim();
          if (!t) continue;
          const parts = t.split(/\s+/);
          if (parts.length < 2 || parts.length > 3) {
            fail('Line ' + (i + 1) + ' of the reservations isn’t '
              + '"hardware address [name]": ' + t);
            return;
          }
          leases.push({
            mac: parts[0], address: parts[1],
            ...(parts[2] ? { name: parts[2] } : {}),
          });
        }
        next.static_leases = leases;

        /* Checked here as well as by the broker, because this is the
         * mistake somebody actually makes and the field is still in front
         * of them. Everything else -- address syntax, pool ordering,
         * duplicate leases -- is the broker's, which validates properly;
         * a second copy of those rules here would be a second thing to
         * keep in step.
         */
        if (!next.lease_hours) {
          fail('How long should a lease last? Give a number of hours.');
          return;
        }

        await onApply(next);
        ctx.drawer.close();
      } catch (err) {
        console.error('dns: applying the settings failed', err);
        fail(String(err && err.message ? err.message : err));
      }
    };

    body.append(
      el('div', { class: 'fwactions' },
        ctx.button('Check and apply', apply, {
          class: 'root', busy: 'Applying\u2026',
        })),
      el('p', { class: 'fwhint',
        text: 'Applying restarts the resolver. The cache is emptied, and DHCP '
          + 'stops answering for a moment. If the new settings won’t '
          + 'start, panel puts the previous ones back by itself.' }));
  });
}

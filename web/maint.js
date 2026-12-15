/* Maintenance, in the new look (1.160.0; design/appliances.md, decisions
 * 254, 259 and 260, the canvas's "Maintenance" and "Maintenance, one row
 * opened").
 *
 * A sentence saying how things are, then rows that read as words --
 * keeping it up to date, reaching it from outside, backups, the machine --
 * each opening a drawer with what can be done. The drawers hold the cards
 * the old page stacked (the version, Debian, its name, the relay, backup,
 * restore): the same code, so nothing they do is lost. Amber marks only
 * what wants a look. The old page is one press away (decision 260).
 *
 * The shell's parts come in as deps, so the page can be driven by a test. */

import { stagedFrom } from './upgrade.js';

const REFRESH_MS = 15000;

/* untilWords is when something ends: the time today, else the date and time. */
export function untilWords(iso, dateTimeOf, now, timeOf) {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  if (timeOf && dateTimeOf && dateTimeOf(d).split(', ')[0] === dateTimeOf(now || new Date()).split(', ')[0]) {
    // Today in the house's clock (1.207.0): its time alone.
    return timeOf(d);
  }
  if (!timeOf && d.toDateString() === (now || new Date()).toDateString()) {
    return String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0');
  }
  return dateTimeOf ? dateTimeOf(iso) : d.toISOString();
}

// The version, in words: what runs, and what wants doing about it.
export function versionWords(up) {
  if (!up || up.unavailable) return { value: 'Not reporting', hint: (up && up.unavailable) || '', amber: true };
  const keep = up.previous && up.previous !== up.version ? up.previous + ' kept to go back to' : '';
  if (up.pending) {
    return { value: up.pending.version + ' is installed, waiting for you to confirm it', hint: 'it goes back by itself if not confirmed', amber: true };
  }
  if (up.installed && up.installed !== up.version) {
    return { value: up.installed + ' is on disk, restart to run it', hint: 'running ' + up.version, amber: true };
  }
  if (up.staged && up.staged.version) {
    const from = stagedFrom(up) ? ', from ' + stagedFrom(up) : '';
    return { value: up.staged.version + ' is ready to install' + from, hint: 'running ' + up.version, amber: true };
  }
  return { value: up.version || '\u2013', hint: keep, amber: false };
}

// Debian's updates, in words.
export function osWords(os, dateTimeOf) {
  if (!os) return { value: 'Not reporting', hint: '', amber: true };
  const r = os.restart || {};
  const value = os.auto ? 'Installs its updates by itself, at ' + (os.slot || 'night') : 'Updates only when you press Install now';
  let hint = '';
  let amber = false;
  if (r.needed) { hint = 'a restart is needed to finish them'; amber = true; }
  else if (os.running) hint = 'installing now';
  else if (os.last && !os.last.ok) { hint = 'the last run failed: ' + (os.last.problem || 'see the drawer'); amber = true; }
  else if (os.last) {
    const n = (os.last.installed || []).length;
    hint = 'last run ' + (dateTimeOf ? dateTimeOf(os.last.at) : os.last.at) + ': ' + (n ? n + (n === 1 ? ' package' : ' packages') : (os.last.summary || 'nothing to install'));
  }
  return { value, hint, amber };
}

// The panel's name and its certificate, in words.
export function nameWords(c, dateOf) {
  if (!c) return { value: 'Not reporting', hint: '', amber: true };
  if (!c.name) return { value: 'None, you reach it by its address', hint: 'a browser warns about its own certificate', amber: false };
  if (c.working) return { value: c.name, hint: 'a certificate is being asked for', amber: false };
  if (c.problem) return { value: c.name, hint: 'the certificate couldn’t be renewed: ' + c.problem, amber: true };
  return { value: c.name, hint: c.not_after ? 'certificate until ' + (dateOf ? dateOf(c.not_after) : c.not_after) + ', renewed by itself' : 'no certificate yet', amber: !c.not_after };
}

// The relay, in words.
export function relayWords(r) {
  if (!r) return { value: 'Not reporting', hint: '', amber: true };
  if (!r.joined) return { value: 'None', hint: r.name ? 'reached from outside only through your VPN' : 'the panel needs a name first', amber: false };
  if (!r.connected) return { value: 'Not connected to ' + r.relay, hint: r.problem || 'connecting', amber: true };
  const without = r.without_second_factor || [];
  let hint;
  if (r.held) hint = 'from outside is switched off on the relay';
  else if (!r.outside) hint = 'from outside is off, only other panels';
  else if (without.length) hint = 'from outside on; ' + without.join(', ') + (without.length === 1 ? ' has' : ' have') + ' no second factor';
  else hint = 'from outside on, everyone uses a second factor';
  return { value: 'Connected, through ' + r.relay, hint, amber: false };
}

/* nasBackupWords is whether this panel's backups go to a NAS each night
 * (1.184.0, decision 372): to which, the last, and amber when the last
 * did not get there. Null when no NAS is asked. */
export function nasBackupWords(reqs, dateTimeOf) {
  const mine = ((reqs && reqs.out) || []).filter((x) => x.kind === 'backups' && (x.state === 'done' || x.state === 'waiting'));
  if (!mine.length) return null;
  const x = mine.find((y) => y.state === 'done') || mine[0];
  if (x.state === 'waiting') return { value: 'Asked ' + x.peer_name + ' to keep them', hint: 'waiting for an administrator there', amber: false };
  if (x.problem) return { value: 'Every night to ' + x.peer_name, hint: x.problem, amber: true };
  return { value: 'Every night to ' + x.peer_name, hint: x.last_at ? 'the last ' + dateTimeOf(x.last_at) : 'none yet, the first one is tonight', amber: false };
}

/* sentenceOf is the line under the heading: whether it is up to date,
 * whether it can be reached from outside, what is kept out. */
export function sentenceOf(up, os, relay) {
  const parts = [];
  const v = versionWords(up);
  const o = osWords(os);
  if (v.amber && up && !up.unavailable) parts.push(v.value.charAt(0).toUpperCase() + v.value.slice(1) + '.');
  else if (o.amber && os) parts.push(o.hint.charAt(0).toUpperCase() + o.hint.slice(1) + '.');
  else if (up && !up.unavailable && os) parts.push('Everything is up to date.');
  if (relay && relay.joined && relay.connected && relay.outside) parts.push('The panel can be reached from outside, through the relay.');
  else if (relay && relay.joined && !relay.connected) parts.push('The relay isn’t connected.');
  const kept = (relay && relay.blocked) || [];
  if (kept.length) parts.push(kept.length === 1 ? 'The relay is blocking one address.' : 'The relay is blocking ' + kept.length + ' addresses.');
  return parts.join(' ');
}

export function maintPage(main, deps) {
  const { el, clear, api, can } = deps;
  if (!can('panel.admin')) {
    main.append(el('div', { class: 'hn mtpage' }, el('div', { class: 'hnhead' }, el('h2', { class: 'hntitle', text: 'Maintenance' }), deps.help ? deps.help('maint') : null,
      el('p', { class: 'hnline', text: 'Keeping the panel up to date, its backups and the machine are for its administrators.' }))));
    return () => {};
  }
  const line = el('p', { class: 'hnline mtline', text: 'Looking\u2026' });
  const sections = el('div', { class: 'mtsections' });
  main.append(el('div', { class: 'hn mtpage' }, el('div', { class: 'hnhead' }, el('h2', { class: 'hntitle', text: 'Maintenance' }), deps.help ? deps.help('maint') : null, line), sections));

  const st = { up: null, os: null, name: null, relay: null, sys: null, reqs: null };

  /* A row: what, how it is, a line under it; amber when it wants a look.
   * It opens its drawer. */
  const row = (key, label, w, open) => el('button', { type: 'button', class: 'slrow mtrow' + (w.amber ? ' amber' : ''), 'data-key': key, onclick: open },
    el('span', { class: 'dnglancek', text: label }),
    el('span', { class: 'grow' },
      el('span', { class: 'slname' }, w.amber ? el('span', { class: 'hndot', 'aria-hidden': 'true' }) : null, el('span', { text: w.value })),
      w.hint ? el('span', { class: 'slhint', text: w.hint }) : null),
    el('span', { class: 'chev', 'aria-hidden': 'true', text: '\u203a' }));

  /* Each group's heading with its icon in its hue (1.172.0, decision 307). */
  const LOOKS = { 'Keeping it up to date': ['download', 'green'], 'Reaching it from outside': ['globe', 'blue'],
    Backups: ['archive', 'purple'], 'The machine': ['power', 'orange'] };
  const head3 = (title) => (deps.title && LOOKS[title] ? deps.title(title, ...LOOKS[title]) : el('h3', { class: 'hnhead3', text: title }));
  const section = (title, ...rows) => el('section', { class: 'dnsec' }, head3(title),
    el('div', { class: 'sllist' }, ...rows.filter(Boolean)));

  // A drawer holding one of the old page's cards; the page looks again when it is used.
  const cardDrawer = (title, make) => () => deps.openDrawer(title, (into) => {
    const card = make();
    into.append(el('div', { class: 'mtcard' }, card));
  });

  const keptOut = () => deps.openDrawer('Kept out at the relay', (into) => {
    const kept = (st.relay && st.relay.blocked) || [];
    into.append(el('p', { class: 'lede', text: 'Addresses that failed to sign in ten times in an hour from outside. The relay drops them '
      + 'before they reach home, for an hour, then twice as long each time after, up to a day.' }));
    for (const b of kept) {
      const said = el('p', { class: 'dim', role: 'status' });
      into.append(el('div', { class: 'mtkept' },
        el('span', { class: 'grow dnmono', text: b.address }),
        el('span', { class: 'dim', text: 'until ' + untilWords(b.until, deps.dateTimeText, null, deps.timeText) }),
        deps.busyButton('Let it through', async () => {
          try {
            const out = await api('/api/relay/unblock', { method: 'POST', body: { address: b.address } });
            if (out && out.ok === false) throw new Error(out.problem || 'refused');
            deps.closeDrawer();
            refresh();
          } catch (err) { said.textContent = 'Not let through: ' + String((err && err.message) || err); }
        }, { busy: 'Letting through\u2026' })), said);
    }
  });

  /* Restarting, the panel or the machine: the machine asked twice, as
   * the Debian card does, because everything stops. */
  const restartDrawer = () => deps.openDrawer('Restart', (into) => {
    const said = el('p', { class: 'dim', role: 'status' });
    let armed = false;
    const machine = el('button', { type: 'button', class: 'btn danger', text: 'Restart the machine' });
    machine.onclick = async () => {
      if (!armed) {
        armed = true;
        machine.textContent = 'Yes, restart the machine';
        said.textContent = 'Everything on this machine stops for a minute or two. If it’s your router, so does the internet. Press again to restart.';
        return;
      }
      machine.disabled = true;
      try {
        const out = await api('/api/os/restart', { method: 'POST', body: {} });
        if (out && out.ok === false) throw new Error(out.problem || 'the restart couldn’t be started');
        deps.closeDrawer();
        deps.followRestart('the machine');
      } catch (err) {
        said.textContent = String((err && err.message) || err);
        machine.disabled = false;
      }
    };
    into.append(
      el('div', { class: 'mtchoice' },
        el('span', { class: 'cnnamehead', text: 'The panel' }),
        el('p', { class: 'dim', text: 'panel’s pages and parts start again. The network keeps running. Back in a few seconds.' }),
        el('div', {}, deps.busyButton('Restart the panel', async () => {
          try {
            const out = await api('/api/upgrade/restart', { method: 'POST', body: {} });
            if (out && out.ok === false) throw new Error(out.problem || 'the restart couldn’t be started');
            deps.closeDrawer();
            deps.followRestart('the panel');
          } catch (err) { said.textContent = String((err && err.message) || err); }
        }, { busy: 'Restarting\u2026' }))),
      el('div', { class: 'mtchoice' },
        el('span', { class: 'cnnamehead', text: 'The whole machine' }),
        el('p', { class: 'dim', text: 'Everything stops and starts again. Takes a minute or two.' }),
        el('div', {}, machine)),
      said);
  });

  const paint = () => {
    clear(line).append(el('span', { text: sentenceOf(st.up, st.os, st.relay) || 'Looking\u2026' }));
    const kept = (st.relay && st.relay.blocked) || [];
    const up = st.sys && st.sys.host && st.sys.host.uptime_sec;
    const toNAS = nasBackupWords(st.reqs, deps.dateTimeText);
    clear(sections).append(
      section('Keeping it up to date',
        row('panel', 'This panel', versionWords(st.up), cardDrawer('This panel', deps.cards.upgrade)),
        row('debian', 'Debian', osWords(st.os, deps.dateTimeText), cardDrawer('Debian', deps.cards.os))),
      section('Reaching it from outside',
        row('name', 'Its name', nameWords(st.name, deps.dateText), cardDrawer('Its name', deps.cards.name)),
        row('relay', 'Relay', relayWords(st.relay), cardDrawer('Relay', deps.cards.relay)),
        kept.length ? row('kept', 'Kept out', { value: kept.length === 1 ? '1 address, until ' + untilWords(kept[0].until, deps.dateTimeText, null, deps.timeText)
          : kept.length + ' addresses', hint: 'after ten wrong sign-ins from outside', amber: true }, keptOut) : null),
      section('Backups',
        row('backup', 'Take a backup', { value: 'A file with every setting and key, locked with a passphrase you choose' }, cardDrawer('Take a backup', deps.cards.backup)),
        toNAS ? row('nas', 'To a NAS', toNAS, () => { location.hash = '#panels'; }) : null,
        row('restore', 'Restore', { value: 'From a backup file' }, cardDrawer('Restore', deps.cards.restore))),
      section('The machine',
        row('restart', 'Restart', { value: 'The panel, or the whole machine', hint: up ? 'running for ' + deps.duration(up) : '' }, restartDrawer)));
  };

  let stopped = false;
  const refresh = async () => {
    if (stopped) return;
    const get = async (p) => { try { return await api(p); } catch { return null; } };
    const [up, os, name, relay, sys, reqs] = await Promise.all([get('/api/upgrade'), get('/api/os'), get('/api/certificate'), get('/api/relay'),
      get('/api/m/sys/overview'), can('core.fleet.read') ? get('/api/fleet/requests') : null]);
    if (stopped) return;
    Object.assign(st, { up, os, name, relay, sys, reqs });
    paint();
  };
  paint();
  refresh();
  const timer = setInterval(refresh, REFRESH_MS);
  return () => { stopped = true; clearInterval(timer); };
}

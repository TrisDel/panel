
/* A section's heading with its icon in its hue, from the shell (1.172.0,
 * decision 307); a plain one where the shell has none. */
const LOOKS3 = { 'Networks': ['wifi', 'blue'], 'On it now': ['devices', 'teal'] };
const head3 = (ctx, title) => {
  const k = LOOKS3[title];
  return k && ctx.title ? ctx.title(title, k[0], k[1]) : ctx.el('h3', { class: 'hnhead3', text: title });
};

/* The Access points page (1.194.0; design/appliances.md, decisions
 * 384-387): the MikroTik access points the panel looks after.
 *
 * Each one: what it is (its name, model, RouterOS version, address),
 * whether it answers, its Wi-Fi networks -- a row each, which opens a
 * drawer with the name, password, channel and on or off -- and the
 * devices on it with their signal.
 *
 * Adding one asks for its address and admin login once; the panel makes
 * an account of its own there and forgets the admin password. Saving a
 * network drops everyone on it, so it asks first; applied, the band at
 * the top of every page counts three minutes down: join again and press
 * Keep, or it goes back by itself.
 *
 * A new one (1.218.0): a MikroTik reset to CAP mode and plugged into the
 * panel shows up by itself at the top ("A new access point is plugged
 * in"). "Set it up…" asks for the password on its sticker, a name, and
 * whether its Wi-Fi is the same as yours; the panel takes it over, says
 * each step, and keeps its address. "Not now" puts it off until it is
 * unplugged and back. Each network says whether it is really on: a radar
 * check, or waiting for a central controller ("Turn its Wi-Fi on"). */

const REFRESH_MS = 10000;

// signalWords is a device's signal in a word, by its strength in dBm (the Wi-Fi page's).
export function signalWords(dbm) {
  if (dbm >= -55) return 'strong';
  if (dbm >= -67) return 'good';
  if (dbm >= -75) return 'fair';
  return 'weak';
}

const bandWords = (b) => (b ? b + ' GHz' : '');

const count = (n, one, many) => (n === 1 ? '1 ' + one : n + ' ' + many);

// apSentence says what the access points are, in words.
export function apSentence(got) {
  if (!got) return 'Reading the access points…';
  if (got.unavailable) return 'The access points can’t be read.';
  const aps = got.aps || [];
  if (!aps.length) return 'No access points yet.';
  const down = aps.filter((a) => !a.online);
  const devices = aps.reduce((n, a) => n + (a.stations || []).length, 0);
  let s = count(aps.length, 'access point', 'access points') + ', ' + count(devices, 'device', 'devices') + ' on '
    + (aps.length === 1 ? 'it' : 'them') + '.';
  if (down.length === 1) s += ' ' + (down[0].name || down[0].addr) + ' isn’t answering.';
  else if (down.length) s += ' ' + down.length + ' aren’t answering.';
  return s;
}

/* channelWords: "channel 6", "channel 36, the AP's choice", or "off". The
 * channel in use is the AP's to say; what it is set to, the panel's. */
export function channelWords(r) {
  if (r.disabled) return 'off';
  const ch = (mhz) => {
    if (mhz === 2484) return 14;
    if (mhz >= 2412 && mhz <= 2472) return (mhz - 2407) / 5;
    if (mhz >= 5955) return (mhz - 5950) / 5;
    if (mhz >= 5160) return (mhz - 5000) / 5;
    return 0;
  };
  const set = Number(r.frequency) || 0;
  const now = ch(r.in_use_mhz || 0);
  if (r.master) return now ? 'channel ' + now + ', as ' + r.master : 'as ' + r.master;
  if (!set) return now ? 'channel ' + now + ', the AP’s choice' : 'channel chosen by the AP';
  return 'channel ' + (ch(set) || set) + (r.running ? '' : ', not started');
}

/* radioState is whether a network is really on (1.218.0): off; on, with
 * its channel and width; or on and not running, and why -- a radar check
 * (which ends by itself), waiting for a central controller (CAP mode:
 * the panel can turn it on), or the access point's own reason. */
export function radioState(r) {
  if (r.disabled) return { words: 'off', amber: false, waiting: false };
  if (r.running === false) {
    const why = String(r.state || '');
    if (/dfs|availability check|radar/i.test(why)) return { words: 'starting: checking for weather radar, up to 10 minutes', amber: true, waiting: false };
    if (/capsman|controller/i.test(why)) return { words: 'not on: waiting for a central controller', amber: true, waiting: true };
    return { words: 'not on yet' + (why ? ' (' + why + ')' : ''), amber: true, waiting: false };
  }
  const wide = r.width_in_use_mhz && !r.master ? r.width_in_use_mhz + ' MHz wide' : '';
  return { words: [channelWords(r), wide].filter(Boolean).join(', '), amber: false, waiting: false };
}

// widthWords is a width as the drawer offers it: RouterOS's "20/40/80mhz" is "Up to 80 MHz".
export function widthWords(w) {
  if (!w) return 'Chosen by the access point';
  const top = String(w).replace(/mhz$/, '').split('/').pop();
  return (String(w).includes('/') ? 'Up to ' : '') + top + ' MHz';
}

// radioLine is a network's row: its name, and its band, whether it's on, and devices.
export function radioLine(r, stations) {
  const n = (stations || []).filter((s) => s.radio === r.name).length;
  const st = radioState(r);
  return {
    title: r.ssid || r.name,
    hint: [bandWords(r.band), st.words, r.disabled || r.running === false ? '' : count(n, 'device', 'devices'), r.name].filter(Boolean).join(' · '),
    amber: st.amber,
    waiting: st.waiting,
  };
}

/* foundWords is a new MikroTik plugged in, as its notice says it. A reset
 * one calls itself MikroTik; another name is said. */
export function foundWords(f) {
  const named = f.hostname && !/^mikrotik$/i.test(f.hostname) ? 'A MikroTik called “' + f.hostname + '”' : 'A MikroTik';
  return { title: 'A new access point is plugged in', named, line: named + ', waiting to be set up. It has the address ' + f.address + '.' };
}

// offerWords is "the same as your Wi-Fi", naming where it comes from.
export function offerWords(o) {
  if (!o) return '';
  return (o.from === 'panel' ? 'The same as your Wi-Fi: ' : 'The same as ' + o.from + ': ') + o.ssid;
}

/* COMMANDS make a MikroTik out of the box (a router, whose firewall keeps
 * the panel out) a plain access point on this network: its internet port
 * into its bridge, an address from the panel, its own DHCP, firewall and
 * address off. Pasted once into its Terminal (192.168.88.1, on its own
 * Wi-Fi); the operator's wAP ax, 2 December 2026. */
export const COMMANDS = [
  '/interface bridge port add bridge=bridge interface=ether1',
  '/interface list member remove [find interface=ether1]',
  '/ip dhcp-client remove [find]',
  '/ip dhcp-client add interface=bridge',
  '/ip dhcp-server disable [find]',
  '/ip firewall filter disable [find]',
  '/ip firewall nat disable [find]',
  '/ip address remove [find address="192.168.88.1/24"]',
].join('\n');

// stationWords is a device as a row (the Wi-Fi page's, with the network it is on).
const mbitText = (kbit) => {
  const m = (Number(kbit) || 0) / 1000;
  return m >= 10 ? String(Math.round(m)) : String(Math.round(m * 10) / 10);
};

/* linkWords is a device's connection (1.221.0): the band and Wi-Fi
 * generation, the channel and its width, the link rate each way (down is
 * what the device receives), and the width and streams it is connected
 * with, where its rate says them. "5 GHz Wi-Fi 6 · channel 36, 80 MHz ·
 * link 1201 ↓ 1081 ↑ Mbit/s · connected at 80 MHz, 2 streams". */
export function linkWords(st) {
  const band = String(st.mode || '').startsWith('2ghz') ? '2.4 GHz' : String(st.mode || '').startsWith('5ghz') ? '5 GHz'
    : String(st.mode || '').startsWith('6ghz') ? '6 GHz' : '';
  const gen = st.generation ? 'Wi-Fi ' + st.generation : '';
  const ch = st.channel ? 'channel ' + st.channel + (st.channel_width_mhz ? ', ' + st.channel_width_mhz + ' MHz' : '') : '';
  const down = st.down && st.down.kbit ? st.down : null;
  const up = st.up && st.up.kbit ? st.up : null;
  const rate = down || up ? 'link ' + (down ? mbitText(down.kbit) + ' ↓' : '') + (down && up ? ' ' : '') + (up ? mbitText(up.kbit) + ' ↑' : '') + ' Mbit/s' : '';
  const w = down && down.width_mhz ? down : up && up.width_mhz ? up : null;
  const at = w ? 'connected at ' + w.width_mhz + ' MHz, ' + (w.streams === 1 ? '1 stream' : w.streams + ' streams') : '';
  const text = [[band, gen].filter(Boolean).join(' '), ch, rate, at].filter(Boolean).join(' · ');
  // Narrower than its channel: the device, or the room, holds it back.
  return { text, narrower: Boolean(w && st.channel_width_mhz && w.width_mhz < st.channel_width_mhz) };
}

export function stationWords(st, ssid, duration) {
  const known = typeof st.signal_dbm === 'number' && st.signal_dbm < 0;
  const link = linkWords(st);
  return {
    title: st.name || st.mac,
    hint: [st.address, st.name ? st.mac : '', ssid, 'connected ' + duration(st.connected_sec)].filter(Boolean).join(' · '),
    link: link.text,
    narrower: link.narrower,
    signal: known ? signalWords(st.signal_dbm) : 'signal not reported',
    weak: known && signalWords(st.signal_dbm) === 'weak',
  };
}

/* sideOf is the side of the home a device is on (1.223.0): "guest" on
 * Wi-Fi for guests or tagged Guest's VLAN, "things" tagged Isolated's,
 * otherwise "family". */
export function sideOf(st, radios, vlans) {
  const v = vlans || {};
  const r = (radios || []).find((x) => x.name === st.radio);
  if ((r && r.guest) || (st.vlan && st.vlan === v.guest)) return 'guest';
  if (st.vlan && st.vlan === v.isolated) return 'things';
  return 'family';
}

/* wifiSides is the "Your Wi-Fi" card's figures: the family's Wi-Fi name
 * (the first own network an AP gives), and how many devices are on each side. */
export function wifiSides(got) {
  const out = { name: '', family: 0, guest: 0, things: 0 };
  for (const ap of (got && got.aps) || []) {
    const radios = ap.radios || [];
    const own = radios.find((r) => !r.guest && !r.master && r.mode === 'ap' && r.ssid);
    if (!out.name && own) out.name = own.ssid;
    for (const st of ap.stations || []) out[sideOf(st, radios, got.vlans)]++;
  }
  return out;
}

/* newGuestPassword is a password for guests that is easy to read out:
 * three groups of four, without letters that look alike. */
export function newGuestPassword(rand = Math.random) {
  const chars = 'abcdefghjkmnpqrstuvwxyz23456789';
  const group = () => Array.from({ length: 4 }, () => chars[Math.floor(rand() * chars.length)]).join('');
  return [group(), group(), group()].join('-');
}

// guestCheck is what is wrong with a guest network's name and password, '' for nothing.
export function guestCheck(ssid, pass, own) {
  if (!ssid || new TextEncoder().encode(ssid).length > 32) return 'The name is 1 to 32 characters.';
  if (own && ssid === own) return 'Give it another name than your own Wi-Fi.';
  if (!pass || pass.length < 8 || pass.length > 63) return 'The password is 8 to 63 characters.';
  if (!/^[\x20-\x7e]+$/.test(pass)) return 'The password is letters, digits, spaces and punctuation, without accents.';
  return '';
}

export default async function mount(ctx) {
  const { el, clear, api } = ctx;
  const canWrite = ctx.can('ap.write');
  let got = null;
  let timer = null;
  let shape = '';

  const field = (label, input, hint) => el('label', { class: 'setrow wififield' },
    el('span', { class: 'setlabel', text: label }), el('span', { class: 'setval' }, input, hint ? el('span', { class: 'dim wifihint', text: hint }) : null));
  const said = () => el('div', { class: 'apsaid' });
  const sayErr = (box, why) => { clear(box); box.append(el('div', { class: 'err' }, el('span', { text: why || 'That didn’t work.' }))); };
  const refusal = (out) => (out && (out.error || out.ok === false)
    ? (out.error ? (typeof out.error === 'string' ? out.error : out.error.message) : out.problem) || 'That didn’t work.'
    : '');

  /* --- adding one -------------------------------------------------------- */

  // The address and admin login: an AP already set up, or set up again.
  const loginForm = (body, addr) => {
    const a = el('input', { type: 'text', value: addr || '', placeholder: '192.168.1.2', autocomplete: 'off', spellcheck: 'false', 'aria-label': 'Its address' });
    const u = el('input', { type: 'text', value: 'admin', autocomplete: 'off', spellcheck: 'false', 'aria-label': 'Its admin user' });
    const p = el('input', { type: 'password', autocomplete: 'off', 'aria-label': 'Its admin password' });
    const box = said();
    body.append(
      el('p', { class: 'dim', text: 'A MikroTik with RouterOS 7.9 or newer that the panel can reach on this network. The panel uses its admin login once. '
        + 'It makes its own account on the access point, which only this panel can use. It switches on HTTPS there with a certificate '
        + 'it makes, and then forgets the admin password. Give it an address that doesn’t change (a reservation on the DHCP page).' }),
      field('Address', a, 'Its IP address'),
      field('Admin user', u),
      field('Password', p, 'Its admin password. On a new one, it’s on the sticker'),
      box,
      el('div', { class: 'fwactions' },
        ctx.button(addr ? 'Set up again' : 'Add', async () => {
          clear(box);
          const out = await api('/add', { method: 'POST', body: { address: a.value.trim(), user: u.value.trim(), password: p.value } });
          p.value = '';
          const why = refusal(out);
          if (why) { sayErr(box, why); return; }
          clear(body);
          body.append(
            el('p', { text: (out.name || 'The access point') + (out.board ? ', a ' + out.board : '') + ', is '
              + (out.again ? 'set up again' : 'added') + '.' }),
            el('p', { class: 'dim', text: 'Made on it: ' + (out.made || []).join('; ') + '. The panel didn’t keep its admin password.' }),
            el('div', { class: 'fwactions' }, el('button', { type: 'button', class: 'btn', text: 'Done', onclick: () => ctx.drawer.close() })));
          await refresh(true);
        }, { class: 'primary', busy: 'Setting it up…' }),
        el('button', { type: 'button', class: 'btn quiet', text: 'Cancel', onclick: () => ctx.drawer.close() })));
  };

  /* Adding one (1.218.0): reset it to CAP mode and plug it in -- the
   * panel finds it; or, for one not to be wiped, the commands to paste
   * once; or today's address and admin login, folded away. */
  const openAdd = (addr) => {
    if (addr) {
      ctx.drawer.open('Set the access point up again', (body) => loginForm(body, addr));
      return;
    }
    ctx.drawer.open('Add an access point', (body) => {
      const code = el('pre', { class: 'conf apcode', text: COMMANDS });
      const copied = el('span', { class: 'dim', role: 'status' });
      const copy = el('button', { type: 'button', class: 'btn quiet', text: 'Copy', onclick: async () => {
        try { await navigator.clipboard.writeText(COMMANDS); copied.textContent = 'Copied.'; } catch (err) { copied.textContent = 'Select the lines and copy them.'; }
      } });
      const n = (got && got.found ? got.found.length : 0);
      const form = el('div', { class: 'aplogin', hidden: true });
      const more = el('button', { type: 'button', class: 'btn quiet', 'aria-expanded': 'false', text: 'Add one by its address and admin login' });
      more.onclick = () => { form.hidden = !form.hidden; more.setAttribute('aria-expanded', String(!form.hidden)); };
      loginForm(form, '');
      body.append(
        el('h4', { class: 'apstep', text: 'A new MikroTik, or one you may wipe' }),
        el('ol', { class: 'apsteps' },
          el('li', { text: 'Unplug it.' }),
          el('li', { text: 'Hold the small reset button and plug it back in. On a wAP ax the button is under the bottom cover, next to where the power plugs in.' }),
          el('li', { text: 'Keep holding while the light flashes. Let go when it stays on.' }),
          el('li', { text: 'Connect it with a cable to a home port of the panel.' })),
        el('p', { class: 'dim', text: n ? 'Found: ' + (n === 1 ? 'one is plugged in now. Close this and press “Set it up…”.' : n + ' are plugged in now. Close this and press “Set it up…”.')
          : 'Within a minute it shows up on this page with “Set it up…”.' }),
        el('h4', { class: 'apstep', text: 'One you don’t want to wipe' }),
        el('p', { class: 'dim', text: 'Out of the box a MikroTik keeps the panel out. Join its own Wi-Fi, open 192.168.88.1, click Terminal and paste this once. '
          + 'Its own Wi-Fi drops when the last line runs. That’s expected. Then plug it into the panel: it shows up here.' }),
        code,
        el('div', { class: 'apcopy' }, copy, copied),
        el('div', { class: 'apmore' }, more),
        form);
    });
  };

  /* Setting a new one up (1.218.0): the sticker password, its Wi-Fi, its
   * name; then each step, done or not. */
  const openSetup = (f) => {
    const offer = got && got.offer;
    ctx.drawer.open('Set up the new access point', (body) => {
      const pw = el('input', { type: 'password', autocomplete: 'off', 'aria-label': 'The password on its sticker' });
      const show = el('button', { type: 'button', class: 'btn quiet', text: 'Show' });
      show.onclick = () => { pw.type = pw.type === 'password' ? 'text' : 'password'; show.textContent = pw.type === 'password' ? 'Show' : 'Hide'; };
      const same = el('input', { type: 'radio', name: 'apwifi', value: 'same', 'aria-label': offerWords(offer) || 'The same as your Wi-Fi' });
      const own = el('input', { type: 'radio', name: 'apwifi', value: 'own', 'aria-label': 'Its own name and password' });
      const ssid = el('input', { type: 'text', maxlength: '32', autocomplete: 'off', spellcheck: 'false', 'aria-label': 'Its network’s name' });
      const pass = el('input', { type: 'text', minlength: '8', maxlength: '63', autocomplete: 'off', spellcheck: 'false', 'aria-label': 'Its network’s password' });
      const ownBox = el('div', { class: 'inner' }, field('Name', ssid), field('Password', pass, '8 to 63 characters'));
      const pick = () => { ownBox.hidden = !own.checked; };
      if (offer) same.checked = true; else own.checked = true;
      same.addEventListener('change', pick);
      own.addEventListener('change', pick);
      pick();
      const name = el('input', { type: 'text', maxlength: '40', placeholder: 'Living room', autocomplete: 'off', 'aria-label': 'What to call it' });
      const box = said();
      const facts = [
        offer && offer.country ? 'Country: ' + offer.country + ', as your Wi-Fi.' : 'Country: as it is now. Set it on its networks if it isn’t right.',
        'Address: ' + f.address + ', kept for it.',
        '5 GHz: at most 80 MHz wide. You can change it per network.',
      ];
      body.append(
        el('p', { text: foundWords(f).named + ' at ' + f.address + '. The panel takes it over and switches its Wi-Fi on. It takes about a minute.' }),
        field('Sticker password', el('span', { class: 'appass' }, pw, show), 'On the label underneath, next to “Password”. The panel uses it once, then makes its own login and forgets it.'),
        el('fieldset', { class: 'apwifi' },
          el('legend', { text: 'Its Wi-Fi' }),
          offer ? el('label', { class: 'apchoice' }, same, el('span', {}, el('span', { class: 'slname', text: offerWords(offer) }),
            el('span', { class: 'slhint', text: 'The same name and password. Phones and laptops move between them without asking.' }))) : null,
          el('label', { class: 'apchoice' }, own, el('span', {}, el('span', { class: 'slname', text: 'Its own name and password' }),
            el('span', { class: 'slhint', text: offer ? 'For a separate network, such as for guests.' : 'The panel has no Wi-Fi of its own to copy.' }))),
          ownBox),
        field('What to call it', name, 'Where it hangs, so you can tell them apart.'),
        el('div', { class: 'apfactsbox' }, ...facts.map((t) => el('p', { class: 'dim', text: t }))),
        box,
        el('div', { class: 'fwactions' },
          ctx.button('Set it up', async () => {
            clear(box);
            const setup = { name: name.value.trim(), same: !!(offer && same.checked) };
            if (!setup.same) { setup.ssid = ssid.value; setup.passphrase = pass.value; }
            const out = await api('/add', { method: 'POST', body: { address: f.address, user: 'admin', password: pw.value, mac: f.mac, setup } });
            const why = refusal(out);
            if (why) { sayErr(box, why); return; }
            pw.value = '';
            showSteps(out);
            await refresh(true);
          }, { class: 'primary', busy: 'Setting it up… about a minute' }),
          el('button', { type: 'button', class: 'btn quiet', text: 'Cancel', onclick: () => ctx.drawer.close() })));
    });
  };

  // The steps of a set-up, done or not.
  const showSteps = (out) => {
    const steps = out.steps || [];
    const bad = steps.filter((x) => !x.ok);
    ctx.drawer.open(bad.length ? 'Set up, with a problem' : (out.name || 'The access point') + ' is set up', (body) => {
      body.append(
        el('ol', { class: 'apdone' }, ...steps.map((x) => el('li', { class: x.ok ? 'ok' : 'bad' },
          el('span', { class: 'apmark', 'aria-hidden': 'true', text: x.ok ? '✓' : '!' }),
          el('span', {}, el('span', { class: 'slname', text: x.title }), el('span', { class: 'slhint', text: x.ok ? (x.detail || '') : x.problem }))))),
        el('p', { class: 'dim', text: bad.length
          ? 'The rest is done. To try what didn’t work, set it up again from its section below. Nothing done twice breaks.'
          : 'Its Wi-Fi comes on within a minute. A 5 GHz network on a radar channel checks for radar first, for up to 10 minutes.' }),
        el('div', { class: 'fwactions' }, el('button', { type: 'button', class: 'btn', text: 'Done', onclick: () => ctx.drawer.close() })));
    });
  };

  const dismiss = async (f) => {
    const out = await api('/dismiss', { method: 'POST', body: { mac: f.mac } });
    const why = refusal(out);
    if (why) { sayErr(nProblem, why); return; }
    await refresh(true);
  };

  // "Turn its Wi-Fi on": an AP waiting for a central controller.
  const takeover = async (ap, box) => {
    const out = await api('/takeover', { method: 'POST', body: { id: ap.id } });
    const why = refusal(out);
    if (why) { sayErr(box, why); return; }
    await refresh(true);
  };

  const openForget = (ap) => {
    ctx.drawer.open('Forget ' + (ap.name || ap.addr) + '?', (body) => {
      const box = said();
      body.append(
        el('p', { text: 'panel deletes its login for it and stops showing it. The access point carries on as it is.' }),
        el('p', { class: 'dim', text: 'panel’s account on it stays there. If you want that gone too, remove the user “panel” and its group in the access '
          + 'point’s own settings (System › Users).' }),
        box,
        el('div', { class: 'fwactions' },
          ctx.button('Forget', async () => {
            const out = await api('/forget', { method: 'POST', body: { id: ap.id } });
            const why = refusal(out);
            if (why) { sayErr(box, why); return; }
            ctx.drawer.close();
            await refresh(true);
          }, { class: 'danger', busy: 'Forgetting…' }),
          el('button', { type: 'button', class: 'btn quiet', text: 'Cancel', onclick: () => ctx.drawer.close() })));
    });
  };

  /* --- one network ------------------------------------------------------- */

  const openRadio = (ap, r) => {
    const draft = { ssid: r.ssid, passphrase: r.passphrase, channel: Number(r.frequency) || 0, on: !r.disabled, width: r.width || '' };
    let showPass = false;
    ctx.drawer.open(r.ssid || r.name, (body) => {
      const name = el('input', { type: 'text', value: draft.ssid, maxlength: '32', autocomplete: 'off', spellcheck: 'false', 'aria-label': 'The network’s name' });
      name.addEventListener('input', () => { draft.ssid = name.value; });
      const pass = el('input', { type: 'password', value: draft.passphrase, minlength: '8', maxlength: '63', autocomplete: 'new-password', 'aria-label': 'The password' });
      pass.addEventListener('input', () => { draft.passphrase = pass.value; });
      const show = el('button', { type: 'button', class: 'btn quiet', text: 'Show' });
      show.onclick = () => { showPass = !showPass; pass.type = showPass ? 'text' : 'password'; show.textContent = showPass ? 'Hide' : 'Show'; };
      const channel = el('select', { 'aria-label': 'The channel' });
      channel.append(el('option', { value: '0', text: 'Chosen by the access point' }));
      for (const c of ((got.channels || {})[r.band] || [])) {
        channel.append(el('option', { value: String(c.mhz), text: 'Channel ' + c.channel + (c.radar ? ', listens for radar first, up to 10 minutes' : '') }));
      }
      channel.value = String(draft.channel);
      if (channel.value !== String(draft.channel)) {
        channel.append(el('option', { value: String(draft.channel), text: 'As set on the access point (' + draft.channel + ' MHz)' }));
        channel.value = String(draft.channel);
      }
      channel.addEventListener('change', () => { draft.channel = Number(channel.value) || 0; });
      const on = el('input', { type: 'checkbox', 'aria-label': 'On' });
      on.checked = draft.on;
      on.addEventListener('change', () => { draft.on = on.checked; });
      // Width (1.218.0): 2.4 GHz up to 40, 5 GHz up to 160.
      const width = el('select', { 'aria-label': 'The width' });
      width.append(el('option', { value: '', text: widthWords('') }));
      for (const w of (got.widths || [])) {
        if (r.band === '2.4' && /80/.test(w)) continue;
        width.append(el('option', { value: w, text: widthWords(w) }));
      }
      width.value = draft.width;
      if (width.value !== draft.width) {
        width.append(el('option', { value: draft.width, text: 'As set on the access point (' + draft.width + ')' }));
        width.value = draft.width;
      }
      width.addEventListener('change', () => { draft.width = width.value; });
      body.append(
        el('p', { class: 'dim', text: 'Saving drops everyone on this network for a moment. You’re asked first.' + (r.profiled
          ? ' Some of its settings come from a profile on the access point. What you save here only changes this network.' : '') }),
        el('div', { class: 'inner' },
          field('Name', name),
          field('Password', el('span', { class: 'appass' }, pass, show), '8 to 63 characters'),
          r.master ? null : field('Channel', channel, r.band ? bandWords(r.band) + '. The access point’s country decides which channels it can use.' : ''),
          r.master ? null : field('Width', width, 'Wider is faster, narrower is steadier and leaves room for the neighbours. 80 MHz suits most homes.'),
          field('On', on)),
        el('div', { class: 'fwactions' }, ctx.button('Save…', async () => confirmRadio(ap, r, draft), { class: 'primary' })));
    });
  };

  // Before applying: what the network will be, and what happens.
  const confirmRadio = (ap, r, d) => {
    const change = { ap: ap.id, radio: r.id };
    if (d.ssid !== r.ssid) change.ssid = d.ssid;
    if (d.passphrase !== r.passphrase) change.passphrase = d.passphrase;
    if (!r.master && d.channel !== (Number(r.frequency) || 0)) change.channel = d.channel;
    if (!r.master && d.width !== (r.width || '')) change.width = d.width;
    if (d.on === r.disabled) change.on = d.on;
    ctx.drawer.open('Save ' + (r.ssid || r.name) + '?', (body) => {
      const box = said();
      if (Object.keys(change).length === 2) {
        body.append(el('p', { text: 'Nothing is different.' }),
          el('div', { class: 'fwactions' }, el('button', { type: 'button', class: 'btn', text: 'Back', onclick: () => openRadio(ap, r) })));
        return;
      }
      body.append(
        el('p', { text: 'Everyone on “' + (r.ssid || r.name) + '” is dropped for a moment. That includes you, if that’s how you’re connected.' }),
        el('div', { class: 'wificonfirm' },
          el('div', { class: 'setrow' }, el('span', { class: 'setlabel', text: 'Name' }), el('span', { class: 'setval wifiname', text: d.ssid })),
          el('div', { class: 'setrow' }, el('span', { class: 'setlabel', text: 'Password' }), el('span', { class: 'setval wifipass', text: d.passphrase })),
          r.master ? null : el('div', { class: 'setrow' }, el('span', { class: 'setlabel', text: 'Channel' }),
            el('span', { class: 'setval', text: d.channel ? channelWords({ frequency: String(d.channel), running: true }) : 'chosen by the access point' })),
          r.master ? null : el('div', { class: 'setrow' }, el('span', { class: 'setlabel', text: 'Width' }), el('span', { class: 'setval', text: widthWords(d.width) })),
          el('div', { class: 'setrow' }, el('span', { class: 'setlabel', text: 'On' }), el('span', { class: 'setval', text: d.on ? 'yes' : 'no' }))),
        el('p', { class: 'dim', text: 'Then join “' + d.ssid + '” again and press Keep on the band at the top within '
          + Math.round((got.window_seconds || 180) / 60) + ' minutes. If you don’t, the access point goes back to how it was by itself.' }),
        box,
        el('div', { class: 'fwactions' },
          ctx.button('Save', async () => {
            clear(box);
            const out = await api('/apply', { method: 'POST', body: change });
            // Refused: the daemon says it as error; the broker's own shape is ok false with a problem.
            if (out && (out.error || out.ok === false)) { sayErr(box, refusal(out)); return; }
            ctx.drawer.close();
            await refresh(true);
          }, { class: 'primary', busy: 'Saving…' }),
          el('button', { type: 'button', class: 'btn quiet', text: 'Cancel', onclick: () => ctx.drawer.close() })));
    });
  };

  /* --- Wi-Fi for guests (1.223.0) ------------------------------------------ */

  const shareGuest = () => {
    const g = got.guest || {};
    ctx.drawer.open('Wi-Fi for guests', (body) => {
      body.append(
        (got.guest_join || []).length && ctx.qr ? el('figure', { class: 'wifijoin' }, ctx.qr(got.guest_join, 184, 'A QR code that joins ' + g.ssid),
          el('figcaption', { class: 'dim', text: 'Guests point their phone’s camera at it. No typing.' })) : null,
        el('div', { class: 'wifiwords' },
          el('div', { class: 'setrow' }, el('span', { class: 'setlabel', text: 'Name' }), el('span', { class: 'setval wifiname', text: g.ssid })),
          el('div', { class: 'setrow' }, el('span', { class: 'setlabel', text: 'Password' }), el('span', { class: 'setval wifipass', text: g.passphrase }))),
        el('p', { class: 'dim', text: 'Visitors get the internet. They can’t see your computers, phones, cameras or the panel, and they can’t see each other.' }));
    });
  };

  const openGuest = () => {
    const g = got.guest || {};
    const own = wifiSides(got).name;
    const draft = { on: g.on || !g.ssid, ssid: g.ssid || (own ? (own + ' Guest').slice(0, 32) : 'Guest'), passphrase: g.passphrase || newGuestPassword() };
    ctx.drawer.open('Wi-Fi for guests', (body) => {
      const box = said();
      if (!(got.networks || {}).guest) {
        body.append(el('p', { text: 'The router’s Guest network is off. Switch it on first, under Network › The line › Networks. Then come back here.' }));
        return;
      }
      const on = el('input', { type: 'checkbox', 'aria-label': 'Wi-Fi for guests' });
      on.checked = draft.on;
      on.addEventListener('change', () => { draft.on = on.checked; });
      const name = el('input', { type: 'text', value: draft.ssid, maxlength: '32', autocomplete: 'off', spellcheck: 'false', 'aria-label': 'The name' });
      name.addEventListener('input', () => { draft.ssid = name.value; });
      const pass = el('input', { type: 'text', value: draft.passphrase, minlength: '8', maxlength: '63', autocomplete: 'off', spellcheck: 'false', 'aria-label': 'The password' });
      pass.addEventListener('input', () => { draft.passphrase = pass.value; });
      const fresh = el('button', { type: 'button', class: 'btn quiet', text: 'New one' });
      fresh.onclick = () => { draft.passphrase = newGuestPassword(); pass.value = draft.passphrase; };
      body.append(
        el('p', { class: 'dim', text: 'Visitors get the internet. They can’t see your computers, phones, cameras or the panel, and they can’t see each other. '
          + 'It’s on every access point, on 2.4 and 5 GHz.' }),
        el('div', { class: 'inner' },
          field('On', on),
          field('Name', name),
          field('Password', el('span', { class: 'appass' }, pass, fresh), 'At least 8 characters. Different from your own Wi-Fi password.')),
        el('p', { class: 'dim', text: 'Saving restarts the Wi-Fi for a few seconds. Everyone reconnects by themselves. Then press Keep on the band at the top within '
          + Math.round((got.window_seconds || 180) / 60) + ' minutes, or it goes back to how it was.' }),
        box,
        el('div', { class: 'fwactions' },
          ctx.button('Save', async () => {
            clear(box);
            const why = draft.on ? guestCheck(draft.ssid, draft.passphrase, own) : '';
            if (why) { sayErr(box, why); return; }
            const out = await api('/guest', { method: 'POST', body: draft.on ? draft : { on: false } });
            if (out && (out.error || out.ok === false)) { sayErr(box, refusal(out)); return; }
            ctx.drawer.close();
            await refresh(true);
          }, { class: 'primary', busy: 'Saving…' }),
          el('button', { type: 'button', class: 'btn quiet', text: 'Cancel', onclick: () => ctx.drawer.close() })));
    });
  };

  // The "Your Wi-Fi" card: the family's, guests', and things' sides.
  const yourWiFi = () => {
    const n = wifiSides(got);
    const g = got.guest || {};
    const nets = got.networks || {};
    const may = canWrite && got.may_change !== false;
    const devs = (k) => count(n[k], 'device', 'devices');
    const tile = (label, title, ...rest) => el('div', { class: 'apside' },
      el('span', { class: 'apsidelabel', text: label }), el('strong', { class: 'apsidename', text: title }), ...rest.filter(Boolean));
    const guestTile = g.on
      ? tile('For guests', g.ssid, el('span', { class: 'slhint', text: devs('guest') + ' · only the internet' }),
        el('div', { class: 'apsideacts' },
          el('button', { type: 'button', class: 'btn primary', text: 'Share…', onclick: shareGuest }),
          may ? el('button', { type: 'button', class: 'btn', text: 'Change…', onclick: openGuest }) : null))
      : null;
    const things = tile('For things', nets.isolated ? 'Same name as yours' : 'Off',
      el('span', { class: 'slhint', text: nets.isolated ? devs('things') + ' · kept apart from your computers and phones'
        : 'Switch the Isolated network on, under Network › The line, to keep things apart.' }),
      nets.isolated ? el('span', { class: 'slhint', text: 'Sort a device as “A thing” and it moves here by itself.' }) : null);
    const sec = el('section', { class: 'dnsec apwifi' },
      el('div', { class: 'aphead' }, el('h3', { class: 'hnhead3', text: 'Your Wi-Fi' }),
        el('span', { class: 'dim', text: 'on every access point, both bands' })),
      el('div', { class: 'apsides' },
        tile('For the family', n.name || 'Your Wi-Fi', el('span', { class: 'slhint', text: devs('family') + ' · Home' })),
        guestTile, things));
    if (!g.on && may) {
      sec.append(el('div', { class: 'apwait' },
        el('p', { text: 'Wi-Fi for guests is off. Give visitors their own Wi-Fi name: they get the internet, but not your computers, cameras or the panel.' }),
        el('button', { type: 'button', class: 'btn primary', text: 'Turn it on…', onclick: openGuest })));
    }
    return sec;
  };

  /* --- the page ---------------------------------------------------------- */

  const nLine = el('p', { class: 'hnline', text: apSentence(null) });
  const nProblem = el('div', { class: 'wfproblems' });
  const nFound = el('div', { class: 'apfound' });
  const nWiFi = el('div', { class: 'apwifiwrap' });
  const nAPs = el('div', { class: 'aplist' });
  const nAdd = el('div', { class: 'apadd' });

  const apSection = (ap) => {
    const sec = el('section', { class: 'dnsec', 'data-ap': ap.id });
    const facts = [ap.board, ap.version ? 'RouterOS ' + ap.version.split(' ')[0] : '', ap.addr,
      ap.online && ap.uptime_sec ? 'up ' + ctx.fmt.duration(ap.uptime_sec) : ''].filter(Boolean).join(' · ');
    sec.append(el('div', { class: 'aphead' },
      el('h3', { class: 'hnhead3', text: ap.name || ap.addr }),
      el('span', { class: 'pill ' + (ap.online ? 'on' : 'bad'), text: ap.online ? 'Answering' : 'Not answering' })),
    el('p', { class: 'dim apfacts', text: facts }));
    if (ap.problem) sec.append(el('div', { class: 'err' }, el('span', { text: ap.problem })));
    if (ap.online) {
      const stations = ap.stations || [];
      const radios = ap.radios || [];
      sec.append(head3(ctx, 'Networks'));
      if (ap.read_only) {
        sec.append(el('p', { class: 'dim', text: 'It runs RouterOS’s older wireless package. panel shows its networks, but doesn’t change them.' }));
      }
      if (!radios.length) sec.append(el('p', { class: 'dim', text: 'It has no Wi-Fi networks.' }));
      if (canWrite && got.may_change !== false && radios.some((r) => radioLine(r, stations).waiting)) {
        const box = said();
        sec.append(el('div', { class: 'apwait' },
          el('p', { text: 'Its Wi-Fi is waiting for a central controller (it was reset to CAP mode). The panel can switch it on, as it is.' }),
          ctx.button('Turn its Wi-Fi on', async () => takeover(ap, box), { class: 'primary', busy: 'Switching it on…' }), box));
      }
      sec.append(el('div', { class: 'sllist' }, ...radios.map((r) => {
        const w = radioLine(r, stations);
        const may = canWrite && got.may_change !== false && !ap.read_only && r.mode === 'ap' && !r.guest;
        const hint = r.guest ? 'Wi-Fi for guests · ' + w.hint : w.hint;
        const words = el('span', { class: 'grow' }, el('span', { class: 'slname', text: w.title }), el('span', { class: 'slhint' + (w.amber ? ' amber' : ''), text: hint }));
        return may
          ? el('button', { type: 'button', class: 'slrow', 'data-radio': r.id, onclick: () => openRadio(ap, r) }, words,
            el('span', { class: 'chev', 'aria-hidden': 'true', text: '›' }))
          : el('div', { class: 'slrow wfstill', 'data-radio': r.id }, words,
            r.mode === 'ap' ? null : el('span', { class: 'wfsig', text: 'connects to another network' }));
      })));
      sec.append(head3(ctx, 'On it now'));
      if (!stations.length) sec.append(el('p', { class: 'dim', text: 'Nothing is connected.' }));
      else {
        const ssidOf = (name) => (radios.find((r) => r.name === name) || {}).ssid || name;
        sec.append(el('div', { class: 'sllist' }, ...stations.map((s) => {
          const w = stationWords(s, ssidOf(s.radio), ctx.fmt.duration);
          const side = sideOf(s, radios, got.vlans);
          if (side !== 'family') w.hint = (side === 'guest' ? 'Guest' : 'Isolated') + ' · ' + w.hint;
          return el('div', { class: 'slrow wfstill wfdev', 'data-mac': s.mac },
            el('span', { class: 'grow' }, el('span', { class: 'slname', text: w.title }), el('span', { class: 'slhint', text: w.hint }),
              w.link ? el('span', { class: 'slhint aplink' + (w.narrower ? ' amber' : ''), text: w.link }) : null),
            el('span', { class: 'wfsig' + (w.weak ? ' amber' : ''), text: w.signal }));
        })));
      }
    }
    if (canWrite) {
      sec.append(el('div', { class: 'apactions' },
        el('button', { type: 'button', class: 'btn quiet', text: 'Set up again…', onclick: () => openAdd(ap.addr) }),
        el('button', { type: 'button', class: 'btn quiet', text: 'Forget…', onclick: () => openForget(ap) })));
    }
    return sec;
  };

  const paint = () => {
    nLine.textContent = apSentence(got);
    clear(nProblem);
    if (got.unavailable) {
      nProblem.append(el('div', { class: 'err' }, el('span', { text: 'The access points can’t be read: ' + got.unavailable })));
      clear(nWiFi);
      clear(nAPs);
      shape = '';
      return;
    }
    // Drawn again only when something in it changed, so a row under the pointer stays.
    const now = JSON.stringify([got.aps, canWrite, got.guest, got.networks]);
    if (now !== shape) {
      shape = now;
      clear(nWiFi);
      if ((got.aps || []).some((a) => a.online && !a.read_only)) nWiFi.append(yourWiFi());
      clear(nAPs);
      for (const ap of got.aps || []) nAPs.append(apSection(ap));
    }
    clear(nFound);
    if (canWrite && got.may_change !== false) {
      for (const f of got.found || []) {
        const w = foundWords(f);
        nFound.append(el('section', { class: 'apnotice', 'data-mac': f.mac },
          el('h3', { class: 'hnhead3', text: w.title }),
          el('p', { class: 'dim', text: w.line }),
          el('div', { class: 'fwactions' },
            el('button', { type: 'button', class: 'btn primary', text: 'Set it up…', onclick: () => openSetup(f) }),
            ctx.button('Not now', async () => dismiss(f), { class: 'quiet' }))));
      }
    }
    clear(nAdd);
    if (canWrite) {
      nAdd.append(el('div', { class: 'sllist' }, el('button', { type: 'button', class: 'slrow apnew', onclick: () => openAdd('') },
        el('span', { class: 'grow' }, el('span', { class: 'slname', text: 'Add an access point' }),
          el('span', { class: 'slhint', text: 'A MikroTik: reset it and plug it into the panel. It shows up here by itself.' })),
        el('span', { class: 'chev', 'aria-hidden': 'true', text: '›' }))));
    }
  };

  clear(ctx.root);
  ctx.root.append(el('div', { class: 'hn appage' },
    el('div', { class: 'hnhead' }, el('h2', { class: 'hntitle', text: 'Access points' }), ctx.help ? ctx.help() : null, nLine),
    nProblem, nFound, nWiFi, nAPs, nAdd));

  const refresh = async (fresh) => {
    clearTimeout(timer);
    try {
      got = await api('/overview' + (fresh ? '?fresh=1' : ''));
    } catch (err) {
      got = { unavailable: String(err.message || err) };
    }
    paint();
    if (ctx.root.isConnected !== false) timer = setTimeout(() => refresh(false), REFRESH_MS);
  };
  await refresh(false);
  return () => clearTimeout(timer);
}

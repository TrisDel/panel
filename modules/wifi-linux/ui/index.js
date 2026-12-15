
/* A section's heading with its icon in its hue, from the shell (1.172.0,
 * decision 307); a plain one where the shell has none. */
const LOOKS3 = { 'On the Wi-Fi now': ['devices', 'teal'], 'Settings': ['sliders', 'grey'] };
const head3 = (ctx, title) => {
  const k = LOOKS3[title];
  return k && ctx.title ? ctx.title(title, k[0], k[1]) : ctx.el('h3', { class: 'hnhead3', text: title });
};

/* The Wi-Fi page (1.145.0; design/appliances.md, decisions 216-219): this
 * machine's Wi-Fi as an access point.
 *
 * What it is now -- the network's name, its band and channel, whether it
 * is on, the join code a phone's camera reads, the password behind "Show"
 * -- then its settings, for who may change them, and the devices on it
 * with their signal.
 *
 * Saving drops everybody on the Wi-Fi, the person saving too. So it asks
 * first, in a drawer showing the new name and password and their join
 * code; applied, the band at the top of every page counts three minutes
 * down: join again and press Keep, or it goes back by itself. */

const REFRESH_MS = 10000;

/* The countries a Wi-Fi may be set for: ISO 3166-1's codes, named by the
 * browser (Intl.DisplayNames) in the page's language. */
const COUNTRIES = ('AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BV BW '
  + 'BY BZ CA CC CD CF CG CH CI CK CL CM CN CO CR CU CV CW CX CY CZ DE DJ DK DM DO DZ EC EE EG EH ER ES ET FI FJ FK FM FO FR '
  + 'GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GS GT GU GW GY HK HM HN HR HT HU ID IE IL IM IN IO IQ IR IS IT JE JM JO JP KE '
  + 'KG KH KI KM KN KP KR KW KY KZ LA LB LC LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH MK ML MM MN MO MP MQ MR MS MT MU MV '
  + 'MW MX MY MZ NA NC NE NF NG NI NL NO NP NR NU NZ OM PA PE PF PG PH PK PL PM PN PR PS PT PW PY QA RE RO RS RU RW SA SB SC '
  + 'SD SE SG SH SI SJ SK SL SM SN SO SR SS ST SV SX SY SZ TC TD TF TG TH TJ TK TL TM TN TO TR TT TV TW TZ UA UG UM US UY UZ '
  + 'VA VC VE VG VI VN VU WF WS YE YT ZA ZM ZW').split(' ');

/* A browser may say its language as "en-US@posix", which Intl refuses
 * outright; then the names are English rather than the bare codes. */
const regionNames = (() => {
  for (const lang of [typeof navigator !== 'undefined' && navigator.language, 'en']) {
    try { if (lang) return new Intl.DisplayNames([lang], { type: 'region' }); } catch { /* the next */ }
  }
  return null;
})();

export function countryName(code) {
  try { return (regionNames && regionNames.of(code)) || code; } catch { return code; }
}

// guessCountry is the browser's own country, from its language ("nl-NL", "en-US@posix"), or ''.
export function guessCountry(lang) {
  const m = /^[a-z]{2,3}[-_]([a-z]{2})(?![a-z])/i.exec(lang || '');
  return m && COUNTRIES.includes(m[1].toUpperCase()) ? m[1].toUpperCase() : '';
}

// signalWords is a device's signal in a word, by its strength in dBm.
export function signalWords(dbm) {
  if (dbm >= -55) return 'strong';
  if (dbm >= -67) return 'good';
  if (dbm >= -75) return 'fair';
  return 'weak';
}

export const bandWords = (b) => (b === '5' ? '5 GHz' : '2.4 GHz');

/* The page in the new look (1.163.0; design/appliances.md, decisions 254,
 * 260 and 275-276): one page, no tabs -- a sentence, the card to join it,
 * the devices on it, then its settings as rows that open one drawer with
 * every field. The old page went at 1.176.0 (decision 326). */

// wifiSentence says what the Wi-Fi is, in words.
export function wifiSentence(got) {
  if (!got) return 'Reading the Wi-Fi\u2026';
  if (got.unavailable) return 'The Wi-Fi can’t be read.';
  if (!got.iface) return 'This machine has no Wi-Fi.';
  const s = got.settings;
  if (!s) return 'The Wi-Fi isn’t set up yet.';
  if (!got.running) return '\u201c' + s.ssid + '\u201d is off.';
  const n = (got.stations || []).length;
  return '\u201c' + s.ssid + '\u201d is on, ' + bandWords(s.band) + '. '
    + (n === 0 ? 'Nothing is on it.' : n === 1 ? 'One device is on it.' : n + ' devices are on it.');
}

// bandLine: "5 GHz, channel 36", or "5 GHz, channel chosen by the panel".
export const bandLine = (s) => bandWords(s.band) + ', channel ' + (s.channel || 'chosen by the panel');

/* stationWords is a device on the Wi-Fi as a row: its name, what else is
 * known of it, and its signal in a word -- or the speed it is sent at when
 * the radio gives no signal (decision 222), or that it is not reported. */
export function stationWords(st, duration) {
  const known = typeof st.signal_dbm === 'number' && st.signal_dbm < 0;
  const speed = typeof st.tx_mbps === 'number' && st.tx_mbps > 0;
  return {
    title: st.name || st.mac,
    hint: [st.address, st.name ? st.mac : '', 'connected ' + duration(st.connected_sec)].filter(Boolean).join(' \u00b7 '),
    signal: known ? signalWords(st.signal_dbm) : speed ? 'sent at ' + (Math.round(st.tx_mbps * 10) / 10) + ' Mb/s' : 'signal not reported',
    weak: known && signalWords(st.signal_dbm) === 'weak',
  };
}

export default async function mount(ctx) {
  const { el, clear, api } = ctx;
  const canWrite = ctx.can('wifi.write');
  let got = null;
  let draft = null; // the settings being edited; kept across refreshes
  let showPass = false;
  let timer = null;

  const field = (label, input, hint) => el('label', { class: 'setrow wififield' },
    el('span', { class: 'setlabel', text: label }), el('span', { class: 'setval' }, input, hint ? el('span', { class: 'dim wifihint', text: hint }) : null));

  /* The fields, filled from the draft and writing into it: the drawer the
   * settings' rows open. */
  const fields = () => {
    const bands = Object.keys(got.channels || {}).filter((b) => (got.channels[b] || []).length);
    if (!draft) {
      const s = got.settings || {};
      draft = { ssid: s.ssid || '', passphrase: s.passphrase || '', band: s.band || (bands.includes('5') ? '5' : bands[0] || '2.4'),
        channel: s.channel || 0, country: s.country || guessCountry(navigator.language) };
    }
    const name = el('input', { type: 'text', value: draft.ssid, maxlength: '32', autocomplete: 'off', spellcheck: 'false', 'aria-label': 'The network’s name' });
    name.addEventListener('input', () => { draft.ssid = name.value; });
    const pass = el('input', { type: showPass ? 'text' : 'password', value: draft.passphrase, minlength: '8', maxlength: '63', autocomplete: 'new-password', 'aria-label': 'The password' });
    pass.addEventListener('input', () => { draft.passphrase = pass.value; });
    const band = el('select', { 'aria-label': 'The band' });
    for (const b of bands) band.append(el('option', { value: b, text: bandWords(b) + (b === '5' ? ' — faster, shorter reach' : ' — further, slower') }));
    band.value = draft.band;
    const channel = el('select', { 'aria-label': 'The channel' });
    const fillChannels = () => {
      clear(channel);
      channel.append(el('option', { value: '0', text: 'Chosen by the panel' }));
      for (const c of (got.channels || {})[draft.band] || []) channel.append(el('option', { value: String(c), text: 'Channel ' + c }));
      channel.value = String(draft.channel || 0);
      if (channel.value !== String(draft.channel || 0)) { draft.channel = 0; channel.value = '0'; }
    };
    fillChannels();
    band.addEventListener('change', () => { draft.band = band.value; fillChannels(); });
    channel.addEventListener('change', () => { draft.channel = Number(channel.value) || 0; });
    const country = el('select', { 'aria-label': 'The country' });
    country.append(el('option', { value: '', text: 'Choose…' }));
    for (const c of COUNTRIES.map((c) => [c, countryName(c)]).sort((a, b) => a[1].localeCompare(b[1]))) {
      country.append(el('option', { value: c[0], text: c[1] }));
    }
    country.value = draft.country;
    country.addEventListener('change', () => { draft.country = country.value; });
    const inner = el('div', { class: 'inner' },
      field('Name', name),
      field('Password', pass, '8 to 63 characters'),
      bands.length > 1 ? field('Band', band) : null,
      field('Channel', channel),
      field('Country', country, 'It decides which channels the Wi-Fi can use.'));
    const save = ctx.button(got.settings ? 'Save…' : 'Set up…', async () => confirmDrawer(), { class: 'primary' });
    inner.append(el('div', { class: 'fwactions' }, save));
    return inner;
  };

  /* Before applying: what the Wi-Fi will be, and what happens. */
  const confirmDrawer = () => {
    const next = { iface: got.iface, ssid: draft.ssid, passphrase: draft.passphrase, band: draft.band, channel: draft.channel, country: draft.country };
    ctx.drawer.open('Save the Wi-Fi?', (body) => {
      const said = el('div');
      body.append(
        el('p', { text: 'Everyone on the Wi-Fi is dropped for a moment' + (got.lan ? '. That includes you, if that’s how you’re connected' : '') + '.' }),
        el('div', { class: 'wificonfirm' },
          el('div', { class: 'setrow' }, el('span', { class: 'setlabel', text: 'Name' }), el('span', { class: 'setval wifiname', text: next.ssid })),
          el('div', { class: 'setrow' }, el('span', { class: 'setlabel', text: 'Password' }), el('span', { class: 'setval wifipass', text: next.passphrase })),
          el('div', { class: 'setrow' }, el('span', { class: 'setlabel', text: 'Band' }),
            el('span', { class: 'setval', text: bandWords(next.band) + (next.channel ? ', channel ' + next.channel : '') + ' · ' + countryName(next.country) }))),
        el('p', { class: 'dim', text: 'Then join “' + next.ssid + '” with this password and press Keep on the band at the top '
          + 'within ' + Math.round((got.window_seconds || 180) / 60) + ' minutes. If you don’t, the Wi-Fi goes back to how it was by itself. '
          + 'If it doesn’t start, it goes back right away.' }),
        said,
        el('div', { class: 'fwactions' },
          ctx.button('Save', async () => {
            clear(said);
            const out = await api('/apply', { method: 'POST', body: { settings: next } });
            // Refused: the daemon says it as error; the broker's own shape is ok false with a problem.
            if (out && (out.error || out.ok === false)) {
              const why = out.error ? (typeof out.error === 'string' ? out.error : out.error.message) : out.problem;
              said.append(el('div', { class: 'err' }, el('span', { text: why || 'That didn’t work.' })));
              return;
            }
            draft = null;
            ctx.drawer.close();
            await refresh();
          }, { class: 'primary', busy: 'Saving…' }),
          el('button', { type: 'button', class: 'btn quiet', text: 'Cancel', onclick: () => ctx.drawer.close() })));
    });
  };

  /* --- the page (1.163.0; decisions 254, 260, 275-276; alone since 1.176.0, decision 326) */

  const nLine = el('p', { class: 'hnline wfline', text: wifiSentence(null) });
  const nProblem = el('div', { class: 'wfproblems' });
  // The card to join it: made once, written in place, so Show keeps the keyboard.
  const jTitle = el('h3', { class: 'hnhead3 wfjointitle' });
  const jPass = el('span', { class: 'wifipass' });
  const jShow = el('button', { type: 'button', class: 'btn quiet' });
  const jCode = el('div', { class: 'wfjoincode' });
  const jNotes = el('div', { class: 'wfjoinnotes' });
  const jCard = el('section', { class: 'wfjoin' },
    el('div', { class: 'wfjoinwords' }, jTitle,
      el('div', { class: 'wfjoinpass' }, el('span', { class: 'dim', text: 'Password' }), jPass, jShow)),
    jCode);
  const nDevices = el('section', { class: 'dnsec wfdevices' });
  const nSettings = el('section', { class: 'dnsec wfsettings' });
  let codeShown = '';
  let settingsShape = '';

  const paintJoin = () => {
    const s = got.settings;
    jCard.hidden = !s;
    if (!s) return;
    jTitle.textContent = 'Join \u201c' + s.ssid + '\u201d';
    jPass.textContent = showPass ? s.passphrase : '\u2022'.repeat(10);
    jShow.textContent = showPass ? 'Hide' : 'Show';
    const code = JSON.stringify([got.join_code || [], s.ssid]);
    if (code !== codeShown) {
      codeShown = code;
      clear(jCode);
      if (got.join_code && got.join_code.length) {
        jCode.append(el('figure', { class: 'wifijoin' }, ctx.qr(got.join_code, 148, 'A QR code that joins ' + s.ssid),
          el('figcaption', { class: 'dim', text: 'Point a phone\u2019s camera at it to join.' })));
      }
    }
  };
  jShow.onclick = () => { showPass = !showPass; paintJoin(); };

  const paintNotes = () => {
    clear(jNotes);
    if (got.hand_written) {
      jNotes.append(el('p', { class: 'dim wifinote', text: 'There’s a hostapd.conf written by hand. Saving here replaces it. '
        + 'panel keeps the old one with the changes you can undo.' }));
    }
    if (got.iface && !got.lan) {
      jNotes.append(el('p', { class: 'dim wifinote', text: 'Devices on it get addresses and internet once you switch on Router '
        + 'with this Wi-Fi (' + got.iface + ') as its home network, on the Modules page.' }));
    }
  };

  const paintDevices = () => {
    clear(nDevices);
    nDevices.hidden = !got.settings;
    if (nDevices.hidden) return;
    const st = got.stations || [];
    nDevices.append(head3(ctx, 'On the Wi-Fi now'));
    if (!st.length) {
      nDevices.append(el('p', { class: 'dim', text: 'Nothing is connected.' }));
      return;
    }
    nDevices.append(el('div', { class: 'sllist' }, ...st.map((x) => {
      const w = stationWords(x, ctx.fmt.duration);
      return el('div', { class: 'slrow wfstill wfdev', 'data-mac': x.mac },
        el('span', { class: 'grow' }, el('span', { class: 'slname', text: w.title }), el('span', { class: 'slhint', text: w.hint })),
        el('span', { class: 'wfsig' + (w.weak ? ' amber' : ''), text: w.signal }));
    })));
  };

  /* Settings at a glance: rows that open one drawer with every field
   * (decision 276), for who may change them; drawn again only when what
   * they say changed, so a row under the keyboard stays. */
  const paintSettings = () => {
    const s = got.settings;
    const may = canWrite && got.iface && got.ap;
    const rows = s ? [['Name', s.ssid], ['Password', '\u2022'.repeat(10)], ['Band', bandLine(s)], ['Country', countryName(s.country)]] : [];
    const shape = JSON.stringify([rows, !!may, !!got.iface]);
    if (shape === settingsShape) return;
    settingsShape = shape;
    clear(nSettings);
    nSettings.hidden = !got.iface;
    if (nSettings.hidden) return;
    nSettings.append(head3(ctx, 'Settings'));
    if (!s) {
      nSettings.append(may
        ? el('div', { class: 'sllist' }, el('button', { type: 'button', class: 'slrow wfset', onclick: () => openSettings() },
          el('span', { class: 'grow' }, el('span', { class: 'slname', text: 'Set up the Wi-Fi' }), el('span', { class: 'slhint', text: 'A name and a password' })),
          el('span', { class: 'chev', 'aria-hidden': 'true', text: '\u203a' })))
        : el('p', { class: 'dim', text: 'Not set up by the panel yet.' }));
      return;
    }
    nSettings.append(el('div', { class: 'sllist' }, ...rows.map(([k, v]) => (may
      ? el('button', { type: 'button', class: 'slrow wfset', onclick: () => openSettings() },
        el('span', { class: 'dnglancek', text: k }), el('span', { class: 'grow' }, el('span', { class: 'slname', text: v })),
        el('span', { class: 'chev', 'aria-hidden': 'true', text: '\u203a' }))
      : el('div', { class: 'slrow wfstill' },
        el('span', { class: 'dnglancek', text: k }), el('span', { class: 'grow' }, el('span', { class: 'slname', text: v })))))));
  };

  // One drawer, every field; Save asks first.
  const openSettings = () => {
    draft = null;
    ctx.drawer.open(got.settings ? 'The Wi-Fi' : 'Set up the Wi-Fi', (body) => {
      body.append(el('p', { class: 'dim', text: 'Saving drops everyone on the Wi-Fi for a moment. panel asks you first.' }), fields());
    });
  };

  const paint = () => {
    nLine.textContent = wifiSentence(got);
    clear(nProblem);
    if (got.unavailable) {
      nProblem.append(el('div', { class: 'err' }, el('span', { text: 'The Wi-Fi can’t be read: ' + got.unavailable })));
      jCard.hidden = nDevices.hidden = nSettings.hidden = true;
      return;
    }
    for (const p of got.problems || []) nProblem.append(el('div', { class: 'err' }, el('span', { text: p })));
    paintJoin();
    paintNotes();
    paintDevices();
    paintSettings();
  };

  clear(ctx.root);
  ctx.root.append(el('div', { class: 'hn wfpage' },
    el('div', { class: 'hnhead' }, el('h2', { class: 'hntitle', text: 'Wi-Fi' }), ctx.help ? ctx.help() : null, nLine),
    nProblem, jCard, jNotes, nDevices, nSettings));

  const refresh = async () => {
    clearTimeout(timer);
    try {
      got = await api('/overview');
    } catch (err) {
      got = { unavailable: String(err.message || err) };
    }
    paint();
    if (ctx.root.isConnected !== false) timer = setTimeout(refresh, REFRESH_MS);
  };
  await refresh();
  return () => clearTimeout(timer);
}

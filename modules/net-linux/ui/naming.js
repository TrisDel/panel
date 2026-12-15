/* Devices named, and told apart (1.197.0; design/appliances.md, decisions
 * 390-392).
 *
 * A name and a kind somebody gives a device ("Anna's iPhone", a phone)
 * are shown in place of what it calls itself and what the panel guesses.
 * Given in its drawer -- "Name and kind" -- by who may give devices away
 * (core.user.write), as "Belongs to" is.
 *
 * And to find which row is which, "Find a device…" on the card:
 *   - a phone, tablet or computer: a QR code; the phone opens its link,
 *     the panel sees which device came, and asks what to call it;
 *   - a plug, a light, a camera: the panel listens while it is switched
 *     off and on, and shows the devices that asked for an address since. */

// A label's kind's words, from the kinds the panel offers.
export function kindWords(kinds, id) {
  const k = (kinds || []).find((x) => x.id === id);
  return k ? k.words : '';
}

// nameOf is what a device is called: the name given, else what it calls itself.
export function nameOf(labels, d) {
  const l = (labels || {})[d && d.mac];
  return (l && l.name) || (d && d.name) || '';
}

/* kindText is the line under a device's name when it was given a kind:
 * the kind, and the maker beside it -- the guess goes. '' when no kind was
 * given (the panel's guess is drawn as before). */
export function kindText(labels, kinds, d) {
  const l = (labels || {})[d && d.mac];
  const w = l && l.kind ? kindWords(kinds, l.kind) : '';
  if (!w) return '';
  const maker = d && d.device && d.device.maker;
  return maker ? w + ' · ' + maker : w;
}

/* foundWords is a found device in a line: what it is called now, what it
 * calls itself, the guess, the maker, its address. */
export function foundWords(f) {
  const title = f.given || f.name || f.own || f.mac;
  const hint = [f.own && f.own !== title ? 'calls itself ' + f.own : '', f.guess, f.maker, f.addr, f.mac !== title ? f.mac : '']
    .filter(Boolean).join(' · ');
  return { title, hint };
}

/* nameForm is the name and kind of one device, saved at once; onSaved is
 * told so the card and drawer show it. */
export function nameForm(ctx, mac, current, kinds, onSaved) {
  const { el } = ctx;
  const name = el('input', { type: 'text', maxlength: '40', autocomplete: 'off', value: (current && current.name) || '',
    placeholder: 'Anna’s iPhone', 'aria-label': 'Its name' });
  const kind = el('select', { 'aria-label': 'What it is' }, el('option', { value: '', text: 'What it is (panel’s guess)' }),
    ...(kinds || []).map((k) => el('option', { value: k.id, text: k.words })));
  kind.value = (current && current.kind) || '';
  const said = el('span', { class: 'dim devownersaid', role: 'status' });
  const save = el('button', { type: 'button', class: 'btn', text: 'Save' });
  save.addEventListener('click', async () => {
    save.disabled = true;
    try {
      const out = await ctx.core('/api/device-label', { method: 'POST', body: { mac, name: name.value.trim(), kind: kind.value } });
      if (!out || !out.ok) throw new Error((out && out.problem) || 'refused');
      said.textContent = name.value.trim() || kind.value ? 'Saved.' : 'Its own name again.';
      if (onSaved) onSaved();
    } catch (e) {
      said.textContent = e.message;
    }
    save.disabled = false;
  });
  return el('div', { class: 'devowner devnaming' }, el('label', { class: 'devlabel', text: 'Name and kind' }), name, kind, save, said);
}

/* findDrawer is "Find a device…": the two ways, each in the same drawer.
 * named(mac) opens what follows a device found -- its name and kind, whose
 * it is. */
export function findDrawer(ctx, deps) {
  const { el, clear } = ctx;
  ctx.drawer.open('Find a device', (body) => {
    let gen = 0; // a new way chosen stops the last one's asking
    const alive = (g) => g === gen && body.isConnected !== false;
    const wait = (ms) => new Promise((r) => setTimeout(r, ms));
    const box = el('div');
    const choose = () => {
      gen++;
      clear(box).append(
        el('p', { class: 'lede', text: 'Which device is which? panel finds it, and asks you what to call it.' }),
        el('div', { class: 'sllist' },
          el('button', { type: 'button', class: 'slrow devfindhere', onclick: () => here() },
            el('span', { class: 'grow' }, el('span', { class: 'slname', text: 'A phone, tablet or computer' }),
              el('span', { class: 'slhint', text: 'Scan a code with it, or open a link on it' })),
            el('span', { class: 'chev', 'aria-hidden': 'true', text: '›' })),
          el('button', { type: 'button', class: 'slrow devfindlisten', onclick: () => listen() },
            el('span', { class: 'grow' }, el('span', { class: 'slname', text: 'A plug, light, camera or other device without a screen' }),
              el('span', { class: 'slhint', text: 'Switch it off and on while the panel listens' })),
            el('span', { class: 'chev', 'aria-hidden': 'true', text: '›' }))));
    };
    const back = () => el('button', { type: 'button', class: 'btn quiet', text: 'Back', onclick: choose });
    const showFound = (f) => {
      gen++;
      const w = foundWords(f);
      clear(box).append(
        el('p', { class: 'lede', text: 'Found: ' + w.title }),
        el('p', { class: 'dim', text: w.hint }),
        deps.named(f.mac, { name: f.given || '', kind: f.kind || '' }),
        el('div', { class: 'fwactions' }, el('button', { type: 'button', class: 'btn quiet', text: 'Find another', onclick: choose })));
    };

    const here = async () => {
      const g = ++gen;
      clear(box).append(el('p', { class: 'dim', text: 'Making a code…' }));
      let out;
      try {
        out = await ctx.core('/api/device-find', { method: 'POST', body: { kind: 'here', host: (typeof location !== 'undefined' && location.hostname) || '' } });
      } catch (e) { out = { ok: false, problem: e.message }; }
      if (!alive(g)) return;
      if (!out || !out.ok) {
        clear(box).append(el('div', { class: 'err' }, el('span', { text: (out && out.problem) || 'No code could be made.' })), back());
        return;
      }
      const said = el('p', { class: 'dim', role: 'status', text: 'Waiting for the device to open it…' });
      clear(box).append(
        el('p', { class: 'lede', text: 'On the device, join the home Wi-Fi. Then point its camera at the code and open the link.' }),
        out.code && out.code.length && ctx.qr ? el('figure', { class: 'wifijoin' }, ctx.qr(out.code, 180, 'A code that tells the panel which device opens it'),
          el('figcaption', { class: 'dim', text: 'Or type ' + out.url + ' into its browser.' })) : el('p', { class: 'mono', text: out.url }),
        said,
        el('p', { class: 'dim', text: 'The code works once, for ten minutes. The device’s page then says “Found”. Nothing is sent to the device.' }),
        el('div', { class: 'fwactions' }, back()));
      while (alive(g)) {
        await wait(2000);
        if (!alive(g)) return;
        let st;
        try { st = await ctx.core('/api/device-find/' + out.token); } catch { continue; }
        if (!alive(g)) return;
        if (st && st.found) { showFound(st.found); return; }
        if (st && st.gone) { said.textContent = 'The code has run out. Go back and make a new one.'; return; }
        if (st && st.refused) said.textContent = 'Not yet: ' + st.refused + '. Is it on the home Wi-Fi, not mobile data?';
      }
    };

    const listen = async () => {
      const g = ++gen;
      let out;
      try { out = await ctx.core('/api/device-find', { method: 'POST', body: { kind: 'listen' } }); } catch (e) { out = { ok: false, problem: e.message }; }
      if (!alive(g)) return;
      if (!out || !out.ok) {
        clear(box).append(el('div', { class: 'err' }, el('span', { text: (out && out.problem) || 'The panel can’t listen now.' })), back());
        return;
      }
      const said = el('p', { class: 'dim', role: 'status', text: 'Listening… nothing has asked yet.' });
      const list = el('div', { class: 'sllist' });
      clear(box).append(
        el('p', { class: 'lede', text: 'Switch the device off, wait ten seconds, and switch it on again. When it’s back on the network, it asks panel for an address, and shows up here.' }),
        said, list,
        el('p', { class: 'dim', text: 'Only devices that get their address from this panel can be heard: Router on, the device on its network.' }),
        el('div', { class: 'fwactions' }, back()));
      let shown = '';
      while (alive(g)) {
        await wait(3000);
        if (!alive(g)) return;
        let st;
        try { st = await ctx.core('/api/device-find/' + out.token); } catch { continue; }
        if (!alive(g)) return;
        if (st && st.gone) { said.textContent = 'Ten minutes are up. Go back and listen again.'; return; }
        const asked = (st && st.asked) || [];
        if (st && st.problem) said.textContent = st.problem;
        else said.textContent = asked.length ? (asked.length === 1 ? 'One device asked. Is this it?' : asked.length + ' devices asked, newest first. Which is it?')
          : 'Listening… nothing has asked yet.';
        const now = JSON.stringify(asked.map((a) => a.mac));
        if (now === shown) continue;
        shown = now;
        clear(list).append(...asked.map((a) => {
          const w = foundWords(a);
          return el('button', { type: 'button', class: 'slrow', 'data-mac': a.mac, onclick: () => showFound(a) },
            el('span', { class: 'grow' }, el('span', { class: 'slname', text: w.title }), el('span', { class: 'slhint', text: w.hint })),
            el('span', { class: 'chev', 'aria-hidden': 'true', text: '›' }));
        }));
      }
    };

    body.append(box);
    choose();
    return () => { gen++; };
  });
}

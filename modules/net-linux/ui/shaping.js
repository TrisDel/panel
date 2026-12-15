/* Sharing the line fairly (1.149.0; design/appliances.md, decision 228):
 * the Network page's card -- on or off, the line's speeds, measured or
 * typed -- and a device's priority in its drawer: High, Normal or Low,
 * or "Boost for 2 hours". The broker puts it in place (core.shaping.*);
 * this page asks the panel's API (/api/shaping, /api/device-priority). */

// A speed in kbit/s as a person says it: 940 kb/s, 18 Mb/s, 1.2 Gb/s.
export function speedWords(kbit) {
  if (!kbit) return '–';
  if (kbit >= 1000000) return (kbit / 1000000).toFixed(1).replace(/\.0$/, '') + ' Gb/s';
  if (kbit >= 1000) return (kbit >= 10000 ? Math.round(kbit / 1000) : (kbit / 1000).toFixed(1).replace(/\.0$/, '')) + ' Mb/s';
  return kbit + ' kb/s';
}

// "until 21:30" for a boost's end.
const untilWords = (t) => {
  const d = new Date(t);
  return 'until ' + d.getHours() + ':' + String(d.getMinutes()).padStart(2, '0');
};

const LEVELS = [['high', 'High'], ['normal', 'Normal'], ['low', 'Low']];

// The measuring's steps, and what the card says for each (1.200.0: the trial with sharing on).
const STEPS = {
  download: 'Measuring the download',
  upload: 'Measuring the upload',
  'shaped-download': 'Now the download with sharing on',
  'shaped-upload': 'Now the upload with sharing on',
};
const measuringStep = (m) => Boolean(m && STEPS[m.step]);

/* trialWords is what the trial after measuring found, and what it advises
 * (1.200.0): the speeds reached with sharing on, the busiest core, and a
 * sentence. advice: 'fine', 'uploads' or 'off'. */
export function trialWords(st) {
  const t = st && st.trial;
  if (!t) return null;
  const pct = (a, b) => (b ? Math.round(a * 100 / b) : 0);
  const value = speedWords(t.down_kbit) + ' down · ' + speedWords(t.up_kbit) + ' up';
  const cores = 'busiest core ' + t.down_core + '% downloading, ' + t.up_core + '% uploading';
  const down = pct(t.down_kbit, st.shaped_down_kbit);
  let advice = '';
  if (t.advice === 'fine') {
    advice = 'This box keeps up with sharing on.';
  } else if (t.advice === 'uploads') {
    advice = 'This box can’t keep up with sharing downloads. They reached ' + down + '% of the '
      + speedWords(st.shaped_down_kbit) + ' it shares out. Share uploads only, and downloads run at the line’s full speed.';
  } else {
    advice = 'This box can’t keep up with sharing the line, even for uploads. Switch it off.';
  }
  return { value, cores, advice, level: t.advice };
}

/* A device's badge in the list: "High", "Low", "Boosted"; null for Normal. */
export function priorityBadge(st, mac) {
  const d = st && st.devices && st.devices[mac];
  if (!d) return null;
  if (d.until) return { text: 'Boosted', cls: 'qbadge high' };
  if (d.level === 'high') return { text: 'High', cls: 'qbadge high' };
  if (d.level === 'low') return { text: 'Low', cls: 'qbadge low' };
  return null;
}

export function shapingCard(ctx, { onChange } = {}) {
  const { el, clear } = ctx;
  const may = () => Boolean(ctx.can && ctx.can('core.device.priority'));
  const body = el('div', { class: 'inner' });
  const state = el('span', { class: 'dim' });
  const node = el('div', { class: 'panelcard', hidden: true },
    el('div', { class: 'head' }, el('span', { text: 'Sharing the line' }), el('span', { class: 'spacer' }), state),
    body);
  let last = null;
  let watching = false;

  const post = async (path, payload) => {
    const out = await ctx.core(path, { method: 'POST', body: payload || {} });
    if (!out || out.ok === false) throw new Error((out && out.problem) || 'it was refused');
    return out;
  };

  const say = el('p', { class: 'dim', role: 'status' });
  const act = (label, fn, opts) => ctx.button(label, async () => {
    say.textContent = '';
    try {
      await fn();
    } catch (e) {
      say.textContent = e.message;
    }
    await refresh();
  }, opts);

  const openSpeeds = () => ctx.drawer.open('The line’s speeds', (drawer) => {
    const field = (label, kbit) => {
      const input = el('input', { type: 'number', min: '0.1', step: '0.1', inputmode: 'decimal',
        value: kbit ? String(Math.round(kbit / 100) / 10) : '' });
      return { input, node: el('label', { class: 'fwfield' }, el('span', { class: 'fwlabel', text: label }), input,
        el('p', { class: 'fwhint', text: 'Mb/s' })) };
    };
    const down = field('Download', last && last.down_kbit);
    const up = field('Upload', last && last.up_kbit);
    const err = el('p', { class: 'err-text', role: 'status' });
    drawer.append(
      el('p', { class: 'lede', text: 'What your internet connection carries at most. Sharing shapes to '
        + ((last && last.percent) || 90) + '% of it, so the queue forms here, where it can be ordered fairly, '
        + 'and not in your modem.' }),
      down.node, up.node,
      el('div', { class: 'fwactions' }, ctx.button('Save', async () => {
        const d = Math.round(parseFloat(down.input.value) * 1000);
        const u = Math.round(parseFloat(up.input.value) * 1000);
        if (!(d >= 1000) || !(u >= 100)) {
          err.textContent = 'Fill in both, in Mb/s. Download at least 1, upload at least 0.1.';
          return;
        }
        try {
          await post('/api/shaping', { down_kbit: d, up_kbit: u });
          ctx.drawer.close();
          await refresh();
        } catch (e) {
          err.textContent = e.message;
        }
      }, { class: 'root', busy: 'Saving…' })), err);
  });

  /* The line's speeds, which an administrator clicks to type them -- the
   * thing being changed is what is clicked, as everywhere in the panel. */
  const lineRow = (speeds) => {
    const val = el('div', { class: 'sysval', text: speeds });
    const row = el('div', { class: 'sysrow syswide' }, el('div', { class: 'syslabel', text: 'The line' }),
      el('div', { class: 'sysbar' }), val);
    if (may()) {
      row.classList.add('fwrow');
      row.setAttribute('tabindex', '0');
      row.setAttribute('role', 'button');
      row.setAttribute('aria-label', 'The line’s speeds, ' + speeds + '. Type them.');
      row.title = 'Type the line’s speeds';
      val.append(el('span', { class: 'chev', text: ' ›' }));
      row.onclick = openSpeeds;
      row.onkeydown = (e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); openSpeeds(); } };
    }
    return row;
  };

  const paint = (st) => {
    last = st;
    if (!st || st.available === false) {
      node.hidden = true;
      return;
    }
    node.hidden = false;
    const m = st.measure || null;
    const measuring = measuringStep(m);
    state.textContent = st.enabled ? (st.applied ? 'on' : 'on, not in place') : 'off';
    const speeds = st.down_kbit
      ? speedWords(st.down_kbit) + ' down · ' + speedWords(st.up_kbit) + ' up'
        + (st.measured ? ' · measured ' + new Date(st.measured).toLocaleDateString() : ' · typed in')
      : 'not measured yet';
    const rows = [
      el('p', { class: 'lede', text: st.uploads_only
        ? 'Every device has the whole upload while nobody else wants it, and an equal share of it the moment others do. '
          + 'Downloads aren’t shared out: they run at the line’s full speed. A device can be given High or Low priority for its uploads in its details below.'
        : 'Every device has the whole line while nobody else wants it, '
          + 'and an equal share of it the moment others do. A device can be given High or Low priority in its details below.' }),
      lineRow(speeds),
    ];
    if (st.enabled) {
      rows.push(el('div', { class: 'sysrow syswide' }, el('div', { class: 'syslabel', text: 'Shaped to' }), el('div', { class: 'sysbar' }),
        el('div', { class: 'sysval', text: st.uploads_only
          ? speedWords(st.shaped_up_kbit) + ' up · downloads not shaped'
          : speedWords(st.shaped_down_kbit) + ' down · ' + speedWords(st.shaped_up_kbit) + ' up' })));
    }
    /* What the line did with sharing on, at the last measuring, and the
     * advice, with the button that follows it (1.200.0). */
    const tw = trialWords(st);
    if (tw && !measuring) {
      rows.push(el('div', { class: 'sysrow syswide' }, el('div', { class: 'syslabel', text: 'With sharing on' }), el('div', { class: 'sysbar' }),
        el('div', { class: 'sysval', text: tw.value, title: tw.cores })));
      rows.push(el('p', { class: tw.level === 'fine' ? 'dim' : 'fwhint warn-text', text: tw.advice + ' (' + tw.cores + '.)' }));
      if (may() && tw.level === 'uploads' && !(st.enabled && st.uploads_only)) {
        rows.push(el('div', { class: 'fwactions' },
          act('Share uploads only', () => post('/api/shaping', { enabled: true, uploads_only: true }), { class: 'root', busy: 'Switching…' })));
      } else if (may() && tw.level === 'off' && st.enabled) {
        rows.push(el('div', { class: 'fwactions' }, act('Switch off', () => post('/api/shaping', { enabled: false }))));
      }
    }
    const n = Object.keys(st.devices || {}).length;
    if (n) {
      rows.push(el('div', { class: 'sysrow syswide' }, el('div', { class: 'syslabel', text: 'Priorities' }), el('div', { class: 'sysbar' }),
        el('div', { class: 'sysval', text: n + (n === 1 ? ' device has one' : ' devices have one') })));
    }
    if (measuring) {
      rows.push(el('p', { class: 'fwhint', text: STEPS[m.step] + '… About forty seconds in all: the line on its own, '
        + 'then again with sharing on, to see whether this box keeps up.' }));
    } else if (m && m.step === 'failed') {
      rows.push(el('p', { class: 'err-text', text: m.problem }));
    }
    if (st.enabled && !st.applied && !measuring) {
      rows.push(el('p', { class: 'err-text', text: 'It’s on, but not working. The log says why.' }));
    }
    if (may()) {
      rows.push(el('div', { class: 'fwactions' },
        st.enabled
          ? act('Switch off', () => post('/api/shaping', { enabled: false }))
          : act('Switch on', () => post('/api/shaping', { enabled: true }), { class: 'root', busy: 'Switching on…' }),
        st.enabled && st.uploads_only
          ? act('Share downloads too', () => post('/api/shaping', { uploads_only: false }), { busy: 'Switching…' }) : null,
        measuring ? null : act('Measure the line', () => post('/api/shaping/measure', {}), { busy: 'Starting…' })));
      rows.push(el('p', { class: 'dim', text: 'Measuring downloads and uploads for ten seconds each, using '
        + 'Cloudflare’s speed test, and then again with sharing on. On a fast line, that’s about a gigabyte.' }));
    }
    rows.push(say);
    clear(body).append(...rows);
    if (measuring && !watching) watch();
    if (onChange) onChange(st);
  };

  const refresh = async () => {
    try {
      paint(await ctx.core('/api/shaping'));
    } catch {
      paint(null);
    }
  };

  // While measuring, every two seconds until it is done.
  const watch = async () => {
    watching = true;
    for (let i = 0; i < 90 && node.isConnected !== false; i++) {
      await new Promise((r) => setTimeout(r, 2000));
      await refresh();
      const m = last && last.measure;
      if (!measuringStep(m)) break;
    }
    watching = false;
  };

  return { node, refresh, state: () => last };
}

/* A device's priority, in its drawer: High, Normal or Low, and a boost
 * for two hours -- for who may change it. */
export function priorityPart(ctx, mac, shaping, onChange) {
  const { el, clear } = ctx;
  if (!ctx.can || !ctx.can('core.device.priority')) return null;
  const box = el('div', { class: 'devpause', hidden: true });
  const paint = (st, said) => {
    clear(box);
    if (!st || st.available === false) { box.hidden = true; return; }
    box.hidden = false;
    const d = (st.devices || {})[mac] || null;
    const level = d ? d.level : 'normal';
    const sel = el('select', { class: 'qsel', 'aria-label': 'Priority' },
      ...LEVELS.map(([v, t]) => el('option', { value: v, text: t })));
    sel.value = d && d.until ? (d.was || 'normal') : level;
    sel.addEventListener('change', () => set({ mac, level: sel.value }));
    const state = el('div', { class: 'devpausestate' });
    if (d && d.until) {
      state.append(el('span', { class: 'qbadge high', text: 'Boosted ' + untilWords(d.until) }),
        el('button', { type: 'button', class: 'presume', text: 'End boost',
          onclick: (e) => { e.target.disabled = true; set({ mac, level: d.was || 'normal' }); } }));
    } else {
      state.append(sel, el('button', { type: 'button', class: 'ppauselink', text: 'Boost for 2 hours',
        onclick: (e) => { e.target.disabled = true; set({ mac, boost_minutes: 120 }); } }));
    }
    box.append(el('div', { class: 'devpauserow' }, el('span', { class: 'devpausename', text: 'Priority' }), state),
      el('p', { class: 'dim devpausenote', text: st.enabled
        ? (st.uploads_only ? 'For uploads only: downloads aren’t shared out. ' : '')
          + 'High goes first, up to half the line. Low gets what’s left. Normal shares equally.'
        : 'Sharing the line is off on the Network page. A priority only counts once it’s on.' }));
    if (said) box.append(el('p', { class: 'dim devownersaid', role: 'status', text: said }));
  };
  const load = (said) => ctx.core('/api/shaping').then((st) => paint(st, said)).catch(() => paint(null));
  const set = async (body) => {
    let said = '';
    try {
      const out = await ctx.core('/api/device-priority', { method: 'POST', body });
      if (!out || out.ok === false) said = (out && out.problem) || 'refused';
    } catch (e) {
      said = e.message;
    }
    await load(said);
    if (onChange) onChange();
  };
  paint(shaping, '');
  if (!shaping) load('');
  return box;
}

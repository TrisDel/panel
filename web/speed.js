/* Wi-Fi speed (1.220.0): how fast this device reaches the panel, over the
 * Wi-Fi it is on -- never the internet. The operator, 2 December 2026:
 * "can you add a wifi speedtest. So I can do wifi speedtests fromt
 * clients", "I mean from wifi client to panel". Canvas "Panel: Wi-Fi
 * speed test", board 1.
 *
 * Over plain HTTP since 1.222.0, in a small window of its own (testWindow,
 * plainIO): see internal/api/speedtest.go. The browser measures: a response
 * time, then downloads, then uploads, each on four streams at once for a
 * few seconds, every request sized to take under a second; then the
 * result goes to the panel, which keeps it with where this device is. The
 * earlier tests below are every device's for a grown-up, this device's
 * for a child. Its own file, so scripts/ui-smoke.mjs can run its words
 * and its measuring with a pretend clock. */

// mbit is kbit/s as Mbit/s, rounded as people read it: 612, 38, 4.2.
export function mbit(kbit) {
  const m = (Number(kbit) || 0) / 1000;
  if (m >= 100) return String(Math.round(m));
  if (m >= 10) return String(Math.round(m));
  return String(Math.round(m * 10) / 10);
}

/* speedWords is a download speed in words, with what it is good for:
 * Very fast from 200 Mbit/s, Fast from 50, OK for video from 15, Slow
 * below (the operator's "yes" to the plan). */
export function speedWords(kbit) {
  const m = (Number(kbit) || 0) / 1000;
  if (m >= 200) return { word: 'Very fast', line: 'Plenty for several 4K films all at once.', slow: false };
  if (m >= 50) return { word: 'Fast', line: 'Good for 4K films and video calls.', slow: false };
  if (m >= 15) return { word: 'OK for video', line: 'Fine for HD video and calls. Big downloads take a while.', slow: false };
  return { word: 'Slow', line: 'Too slow for smooth video. Move closer to an access point, or test in another room.', slow: true };
}

/* lineWords sets the Wi-Fi's speed beside the internet line's, when the
 * panel knows the line's (its fair sharing measured it). */
export function lineWords(kbit, lineBps) {
  const line = Math.round((Number(lineBps) || 0) / 1e6);
  if (!line) return '';
  const here = (Number(kbit) || 0) / 1000;
  return here >= line
    ? 'Your internet line is ' + line + ' Mbit/s, so here the Wi-Fi isn’t what slows you down.'
    : 'Your internet line is ' + line + ' Mbit/s. Here the Wi-Fi gives you less than that.';
}

// signalWord is a signal in a word (the Access points page's).
export function signalWord(dbm) {
  if (!dbm || dbm >= 0) return '';
  if (dbm >= -55) return 'strong';
  if (dbm >= -67) return 'good';
  if (dbm >= -75) return 'fair';
  return 'weak';
}

const bandText = (b) => (b ? b + ' GHz' : '');

/* placeWords is where a device is: "HomeWiFi 5 GHz on Living room ·
 * signal strong", or that the panel can't see its Wi-Fi. */
export function placeWords(p) {
  if (!p) return '';
  if (!p.on_wifi && !p.via && !p.network) return 'on a cable, or a Wi-Fi the panel doesn’t look after';
  const net = [p.network, bandText(p.band)].filter(Boolean).join(' ');
  const on = p.own ? 'the panel’s own Wi-Fi' : p.via;
  const sig = signalWord(p.signal_dbm);
  return [[net, on ? 'on ' + on : ''].filter(Boolean).join(' '), sig ? 'signal ' + sig : ''].filter(Boolean).join(' · ');
}

// testRow is an earlier test as a row.
export function testRow(t, when) {
  const where = t.via || t.network || t.band
    ? [t.own ? 'the panel’s Wi-Fi' : t.via, bandText(t.band), signalWord(t.signal_dbm)].filter(Boolean).join(' · ')
    : 'a cable, or another Wi-Fi';
  return {
    who: t.device || t.mac,
    where: where + (t.app ? ' · from the app' : ''),
    speed: mbit(t.down_kbit) + ' ↓  ' + mbit(t.up_kbit) + ' ↑ Mbit/s',
    when: when(t.at),
    slow: speedWords(t.down_kbit).slow,
  };
}

/* runPhase moves bytes for some seconds on several streams at once:
 * step(bytes) moves about that many and says how many it moved. Each
 * stream's next request is sized to take about 0.7 s (between 64 KB and
 * max), so a slow device isn't stuck in one long request and a fast one
 * isn't spent asking. kbit/s over the whole time; onRate as it goes. */
export async function runPhase({ seconds, streams, step, now, onRate, max, stopped }) {
  const start = now();
  const end = start + seconds * 1000;
  let total = 0;
  const worker = async () => {
    let size = 256 << 10;
    while (now() < end && !(stopped && stopped())) {
      const t0 = now();
      const got = await step(size);
      const dt = Math.max(1, now() - t0);
      total += got;
      size = Math.max(64 << 10, Math.min(max || (64 << 20), Math.round((got * 700) / dt)));
      if (onRate) onRate(Math.round((total * 8) / Math.max(1, now() - start)));
    }
  };
  await Promise.all(Array.from({ length: streams }, worker));
  return Math.round((total * 8) / Math.max(1, now() - start)); // bytes per ms × 8 = kbit/s
}

// median of the response times, in whole ms.
export function median(xs) {
  const s = [...xs].sort((a, b) => a - b);
  if (!s.length) return 0;
  return Math.round(s.length % 2 ? s[(s.length - 1) / 2] : (s[s.length / 2 - 1] + s[s.length / 2]) / 2);
}

/* speedTest runs the whole test against the panel: io gives get(path),
 * download(bytes) and upload(bytes), now() and stopped(); onPhase says
 * what it is doing. {down_kbit, up_kbit, ping_ms}. */
export async function speedTest(io, { seconds = 6, streams = 4, max, onPhase } = {}) {
  const pings = [];
  for (let i = 0; i < 5 && !io.stopped(); i++) {
    const t0 = io.now();
    await io.ping();
    pings.push(io.now() - t0);
  }
  const say = (phase) => (rate) => onPhase && onPhase(phase, rate);
  say('down')(0);
  const down = await runPhase({ seconds, streams, step: io.download, now: io.now, onRate: say('down'), max, stopped: io.stopped });
  say('up')(0);
  const up = await runPhase({ seconds, streams, step: io.upload, now: io.now, onRate: say('up'), max, stopped: io.stopped });
  return { down_kbit: down, up_kbit: up, ping_ms: median(pings) };
}

/* plainIO moves the bytes over plain HTTP (1.222.0): base is the panel's
 * plain address ("" from the test's own window, which is there already),
 * token the ticket the panel's page gave. No cookie, no session. */
export function plainIO(base, token) {
  let stop = false;
  const noise = new Uint8Array(1 << 20);
  for (let i = 0; i < noise.length; i += 65536) crypto.getRandomValues(noise.subarray(i, i + 65536));
  const body = (n) => {
    if (n <= noise.length) return noise.subarray(0, n);
    const parts = [];
    for (let left = n; left > 0; left -= noise.length) parts.push(noise.subarray(0, Math.min(left, noise.length)));
    return new Blob(parts);
  };
  const t = 't=' + encodeURIComponent(token);
  const ok = (res) => { if (!res.ok) throw new Error(res.status === 403 ? 'the test ran out of time: start it again' : 'the panel said ' + res.status); return res; };
  return {
    now: () => performance.now(),
    stopped: () => stop,
    stop: () => { stop = true; },
    ping: async () => ok(await fetch(base + '/speedtest/ping?' + t, { cache: 'no-store', credentials: 'omit' })),
    download: async (n) => (await ok(await fetch(base + '/speedtest/down?bytes=' + n + '&' + t, { cache: 'no-store', credentials: 'omit' })).arrayBuffer()).byteLength,
    upload: async (n) => {
      ok(await fetch(base + '/speedtest/up?' + t, { method: 'POST', cache: 'no-store', credentials: 'omit',
        headers: { 'Content-Type': 'application/octet-stream' }, body: body(n) }));
      return n;
    },
    info: async () => (await ok(await fetch(base + '/speedtest/info?' + t, { cache: 'no-store', credentials: 'omit' }))).json(),
    result: async (r) => (await fetch(base + '/speedtest/result?' + t, { method: 'POST', cache: 'no-store', credentials: 'omit',
      headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(r) })).json(),
  };
}

/* testWindow is the test's own small window, on plain HTTP (1.222.0;
 * web/speedtest.html): the panel's page opens it with a ticket, since a
 * browser won't fetch plain HTTP from an HTTPS page. It runs the test at
 * once, says the result, keeps it, and closes with Done. */
export async function testWindow(doc, io0) {
  const win = doc.defaultView || globalThis;
  const token = new URLSearchParams((win.location && win.location.search) || '').get('t') || '';
  const mk = (tag, cls, text) => { const n = doc.createElement(tag); if (cls) n.className = cls; if (text !== undefined) n.textContent = text; return n; };
  const root = doc.getElementById('test') || doc.body;
  const where = mk('p', 'where', '');
  const word = mk('p', 'word', 'Getting ready…');
  const num = mk('span', 'num', '…');
  const unit = mk('span', 'unit', 'Mbit/s');
  const big = mk('div', 'big');
  big.append(num, unit);
  const more = mk('p', 'more', '');
  const line = mk('p', 'line', '');
  const again = mk('button', 'btn', 'Test again');
  const done = mk('button', 'btn primary', 'Done');
  const acts = mk('div', 'acts');
  acts.append(again, done);
  root.append(mk('h1', '', 'Wi-Fi speed'), where, word, big, more, line, acts);
  again.hidden = true;
  done.onclick = () => { try { win.close(); } catch { /* not a window it may close */ } line.textContent = 'You can close this window.'; };
  let info = null;
  const run = async () => {
    const io = io0 || plainIO('', token);
    again.hidden = true;
    line.textContent = '';
    more.textContent = '';
    try {
      if (!info) {
        info = await io.info();
        where.textContent = info.here ? [info.here.name, placeWords(info.here)].filter(Boolean).join(' · ') : '';
      }
      const r = await speedTest(io, { max: info.chunk_max, onPhase: (phase, rate) => {
        word.textContent = phase === 'up' ? 'Measuring upload…' : 'Measuring download…';
        num.textContent = rate ? mbit(rate) : '…';
      } });
      const w = speedWords(r.down_kbit);
      word.textContent = w.word;
      word.className = 'word ' + (w.slow ? 'amber' : 'good');
      num.textContent = mbit(r.down_kbit);
      unit.textContent = 'Mbit/s down';
      more.textContent = 'Up ' + mbit(r.up_kbit) + ' Mbit/s · response ' + r.ping_ms + ' ms';
      const kept = await io.result(r);
      line.textContent = [w.line, lineWords(r.down_kbit, info.line_down_bps), kept && kept.ok === false ? kept.problem : 'Kept with your earlier tests.'].filter(Boolean).join(' ');
      return r;
    } catch (err) {
      word.textContent = 'The test stopped';
      word.className = 'word amber';
      line.textContent = String(err.message || err) + '.';
      return null;
    } finally {
      again.hidden = false;
    }
  };
  again.onclick = () => run();
  return run();
}

/* The page: this device's result, the button, the earlier tests. */
export function speedPage(main, deps) {
  const d = deps;
  const { el, clear, api } = d;
  let got = null;
  let last = null;
  let running = null;

  const nWhere = el('p', { class: 'spwhere' });
  const nResult = el('div', { class: 'spresult' });
  const nAct = el('div', { class: 'spact' });
  const nList = el('div', { class: 'splist' });
  const nWhy = el('div', { class: 'spsaid', role: 'status' });

  const drawResult = () => {
    clear(nResult);
    const r = last;
    if (running) {
      if (running.phase === 'window') {
        nResult.append(el('p', { text: 'Testing in its own small window. It runs over plain HTTP: the panel’s encrypted page would slow the test down. Its result shows here when the window closes.' }));
        return;
      }
      nResult.append(
        el('p', { class: 'spword', text: running.phase === 'up' ? 'Measuring upload…' : running.phase === 'down' ? 'Measuring download…' : 'Getting ready…' }),
        el('div', { class: 'spbig' }, el('span', { class: 'spnum', text: running.rate ? mbit(running.rate) : '…' }), el('span', { class: 'spunit', text: 'Mbit/s' })));
      return;
    }
    if (!r) {
      nResult.append(el('p', { class: 'dim', text: got && got.here ? 'Not tested from here yet. It takes about 15 seconds.' : '' }));
      return;
    }
    const w = speedWords(r.down_kbit);
    nResult.append(
      el('p', { class: 'spword' + (w.slow ? ' amber' : ' good'), text: w.word }),
      el('div', { class: 'spbig' }, el('span', { class: 'spnum', text: mbit(r.down_kbit) }), el('span', { class: 'spunit', text: 'Mbit/s down' })),
      el('p', { class: 'dim', text: 'Up ' + mbit(r.up_kbit) + ' Mbit/s · response ' + r.ping_ms + ' ms' }),
      el('p', { text: [w.line, lineWords(r.down_kbit, got && got.line_down_bps)].filter(Boolean).join(' ') }));
  };

  const drawAct = () => {
    clear(nAct);
    if (!got || !got.here) return;
    if (running) {
      nAct.append(el('button', { type: 'button', class: 'btn quiet', text: 'Stop', onclick: () => running && running.io.stop() }));
      return;
    }
    nAct.append(el('button', { type: 'button', class: 'btn primary', text: last ? 'Test again' : 'Test', onclick: () => run() }),
      el('span', { class: 'dim', text: 'Takes about 15 seconds.' }));
  };

  const drawList = () => {
    clear(nList);
    const tests = (got && got.tests) || [];
    nList.append(el('h3', { class: 'hnhead3', text: 'Earlier tests' }),
      el('p', { class: 'dim', text: got && got.sees_all
        ? 'From the web page and the app, every device. Test in each room to find where the Wi-Fi is weak.'
        : 'From this device. Test in each room to find where the Wi-Fi is weak.' }));
    if (!tests.length) { nList.append(el('p', { class: 'dim', text: 'None yet.' })); return; }
    nList.append(el('div', { class: 'sllist' }, ...tests.map((t) => {
      const w = testRow(t, d.dateTimeText || ((x) => String(x)));
      return el('div', { class: 'slrow wfstill' },
        el('span', { class: 'grow' }, el('span', { class: 'slname', text: w.who }), el('span', { class: 'slhint', text: w.where })),
        el('span', { class: 'spspeed' }, el('span', { class: w.slow ? 'amber' : '', text: w.speed }), el('span', { class: 'slhint', text: w.when })));
    })));
  };

  const paint = () => {
    if (!got) return;
    nWhere.textContent = got.here
      ? (got.here.name || 'This device') + ' · ' + placeWords(got.here)
      : 'This device isn’t on the home network, so there’s nothing to test from here.';
    drawResult();
    drawAct();
    drawList();
  };

  const load = async () => {
    try {
      got = await api('/api/speedtest', { here: true });
    } catch (err) {
      got = { here: null, tests: [] };
      clear(nWhy).append(el('div', { class: 'err' }, el('span', { text: 'The speed tests can’t be read: ' + (err.message || err) })));
    }
    paint();
  };

  /* Test: a small window of its own on plain HTTP, with a ticket
   * (1.222.0) -- opened at once, while the press still lets it open, then
   * sent to the test; this page watches for it to close, then reads the
   * result it kept. */
  const run = async () => {
    clear(nWhy);
    const open = d.openWindow || ((u) => window.open(u, 'paneltest', 'popup,width=480,height=620'));
    const win = open('about:blank');
    const started = Date.now();
    let out;
    try {
      out = await api('/api/speedtest/start', { method: 'POST', body: {}, here: true });
    } catch (err) {
      out = { ok: false, problem: String(err.message || err) };
    }
    if (!out || out.ok === false || !out.url) {
      if (win) win.close();
      clear(nWhy).append(el('div', { class: 'err' }, el('span', { text: (out && out.problem) || 'The test couldn’t start.' })));
      return;
    }
    if (!win) {
      clear(nWhy).append(el('div', { class: 'err' }, el('span', { text: 'The browser blocked the test’s window. Allow pop-ups for the panel, or ' }),
        el('a', { href: out.url, target: '_blank', rel: 'noopener', text: 'open the test here' }), el('span', { text: '.' })));
      return;
    }
    win.location.href = out.url;
    running = { io: { stop: () => win.close() }, phase: 'window', rate: 0 };
    drawResult();
    drawAct();
    await new Promise((resolve) => {
      const watch = setInterval(() => { if (win.closed) { clearInterval(watch); resolve(); } }, 1000);
      running.io.stop = () => { clearInterval(watch); try { win.close(); } catch { /* gone */ } resolve(); };
    });
    running = null;
    await load();
    const mine = ((got && got.tests) || []).find((t) => got.here && t.mac === got.here.mac && Date.parse(t.at) >= started - 5000);
    if (mine) last = mine;
    paint();
  };

  clear(main);
  main.append(el('div', { class: 'hn sppage' },
    el('div', { class: 'hnhead' }, el('h2', { class: 'hntitle', text: 'Wi-Fi speed' }), deps.help ? deps.help('speed') : null,
      el('p', { class: 'hnline', text: 'How fast this device reaches the panel, over the Wi-Fi it’s on now. Not the internet: that’s on Home.' })),
    el('section', { class: 'spcard' }, nWhere, nResult, nAct, nWhy),
    nList));
  load();
  return () => { if (running) running.io.stop(); };
}

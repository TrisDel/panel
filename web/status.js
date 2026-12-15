/* Status, in the new look (1.165.0; design/appliances.md, decisions 254,
 * 260 and 280-281).
 *
 * One page in sections: a sentence; what needs a look, when anything does;
 * the storage (a disk gone read-only, or counting errors, said there, as
 * decision 279 asks); memory and the processor; what is using it, the
 * busiest five and the rest in a drawer; every check, as Household and
 * Home's Health drawer have them; the containers, in a drawer; the machine
 * itself. The old page -- the sys module's cards and Containers under them
 * -- is one press away (decision 260).
 *
 * The shell's parts come in as deps, so the page can be driven by a test. */

const REFRESH_MS = 5000;

/* The browser's own time zone, or '' (1.195.0). */
export function browserZone() {
  try { return Intl.DateTimeFormat().resolvedOptions().timeZone || ''; } catch { return ''; }
}

/* The zones to choose from: the browser's list, or none -- then the
 * drawer takes one typed. */
export function zoneChoices() {
  try { return typeof Intl.supportedValuesOf === 'function' ? Intl.supportedValuesOf('timeZone') : []; } catch { return []; }
}

/* zoneWords is the house's clock as the machine row says it (1.195.0,
 * decision 388): its zone and the time there; amber when it is UTC and the
 * browser is not -- a machine nobody set, whose schedules run hours off. */
export function zoneWords(clock, mine) {
  if (!clock || !clock.zone) return null;
  let at = '';
  try {
    at = new Intl.DateTimeFormat('en-GB', { timeZone: clock.zone, hour: '2-digit', minute: '2-digit', hourCycle: 'h23' })
      .format(new Date((clock.now || Date.now() / 1000) * 1000));
  } catch { /* a zone the browser doesn’t know: no time */ }
  if (clock.utc && mine && mine !== 'UTC' && mine !== 'Etc/UTC') {
    return { text: 'UTC — probably never set', amber: true,
      hint: 'Pause schedules and daily internet time run on UTC, not ' + mine + '’s time. Set it here.' };
  }
  return { text: clock.zone, amber: false, hint: [at ? at + ' there now' : '', 'pause schedules and daily internet time run on it'].filter(Boolean).join(' · ') };
}

export const pct = (n) => Math.round(Number(n) || 0) + '%';

// problemsOf is the checks that want a look, the bad before the warnings.
export function problemsOf(checks) {
  const not = (checks || []).filter((c) => !c.ok && c.level);
  return not.filter((c) => c.level === 'bad').concat(not.filter((c) => c.level !== 'bad'));
}

/* statusSentence: what needs a look first; else that all is well, with the
 * figures somebody would ask for -- the heat, memory, the system's disk --
 * and how long it has been up. */
export function statusSentence(sys, checks, duration) {
  const probs = problemsOf(checks);
  if (probs.length) {
    const more = probs.length - 1;
    return probs[0].title + '.' + (more ? ' ' + (more === 1 ? 'One more thing needs' : more + ' more things need') + ' a look.' : '');
  }
  if (!sys) return 'Reading the machine\u2026';
  const figures = [];
  const c = sys.sensors && sys.sensors.celsius;
  if (typeof c === 'number') figures.push(Math.round(c) + ' \u00b0C');
  if (sys.memory && typeof sys.memory.used_pct === 'number') figures.push('memory ' + pct(sys.memory.used_pct) + ' used');
  const root = (sys.disks || []).find((d) => d.mount_point === '/');
  if (root) figures.push('storage ' + pct(root.used_pct) + ' full');
  const up = sys.host && sys.host.uptime_sec;
  return 'Everything is fine' + (figures.length ? ': ' + figures.join(', ') : '') + '.' + (up ? ' Up for ' + duration(up) + '.' : '');
}

/* diskWords is a disk as a row: how full and how much is free, and --
 * amber -- that it has gone read-only or counted errors. */
export function diskWords(d, bytes) {
  const hint = [];
  if (d.read_only) hint.push('read-only, nothing can be saved on it');
  if (d.errors) hint.push(d.errors + (d.errors === 1 ? ' error' : ' errors') + ' counted on it');
  return {
    name: d.mount_point || d.filesystem || 'disk',
    value: pct(d.used_pct) + ' full \u00b7 ' + bytes(d.avail_bytes) + ' free',
    hint: hint.join(' \u00b7 '),
    pct: Number(d.used_pct) || 0,
    amber: Boolean(d.read_only || d.errors) || (Number(d.used_pct) || 0) >= 90,
  };
}

// groupWords is an app or service, by what it uses: "12% \u00b7 610 MB".
export function groupWords(g, bytes) {
  return { name: g.name, value: (Number(g.cpu) || 0).toFixed(1) + '% \u00b7 ' + bytes(g.mem),
    hint: (g.unit ? g.unit + ' \u00b7 ' : '') + g.count + (g.count === 1 ? ' process' : ' processes') };
}

// containersWords: "3 running", "3 running, 1 stopped", "None yet", or that they cannot be read.
export function containersWords(got) {
  if (!got) return { text: 'Reading\u2026', amber: false };
  if (got.unavailable) return { text: 'They can’t be read', amber: true };
  const all = got.containers || [];
  if (!all.length) return { text: 'None yet', amber: false };
  const running = all.filter((c) => c.state === 'running').length;
  const rest = all.length - running;
  return { text: (running ? running + ' running' : 'None running') + (rest ? ', ' + rest + ' stopped' : ''), amber: false };
}

const AREA = { internet: 'The internet', cables: 'The cables', machine: 'The machine' };

export function statusPage(main, deps) {
  const { el, clear, api, can, openDrawer, bytes, duration } = deps;
  let sys = null;
  let checks = null;
  let procs = null;
  let boxes = null;
  // The house's clock (1.195.0); null until read.
  let clock = null;
  // The internet's outages (1.190.0); null: not asked (no net.access) or not answered.
  let outages = null;
  let stopped = false;
  let ticks = 0;

  const chev = () => el('span', { class: 'chev', 'aria-hidden': 'true', text: '\u203a' });
  const meter = (p) => {
    const fill = el('span', { class: 'meterfill' + (p >= 90 ? ' hot' : p >= 75 ? ' warm' : '') });
    fill.style.width = Math.max(0, Math.min(100, p)) + '%';
    return el('span', { class: 'meter stmeter' }, fill);
  };
  const row = (k, v, opts = {}) => el('div', { class: 'slrow ststill' + (opts.amber ? ' amber' : '') },
    el('span', { class: 'dnglancek', text: k }),
    el('span', { class: 'grow' }, el('span', { class: 'slname', text: v }), opts.hint ? el('span', { class: 'slhint', text: opts.hint }) : null),
    typeof opts.pct === 'number' ? meter(opts.pct) : null);
  /* Each section's heading with its icon in its hue (1.172.0, decision 307). */
  const LOOKS = { 'Needs a look': ['alert', 'amber'], Storage: ['data', 'green'], 'Memory and processor': ['chip', 'teal'],
    'What is using it': ['pulse', 'indigo'], 'The checks': ['checks', 'blue'], 'Internet outages': ['updown', 'amber'],
    Containers: ['grid', 'violet'], 'The machine': ['server', 'orange'] };
  const head3 = (title) => (deps.title && LOOKS[title] ? deps.title(title, ...LOOKS[title]) : el('h3', { class: 'hnhead3', text: title }));
  const section = (title, cls) => el('section', { class: 'dnsec ' + cls }, head3(title));

  const line = el('p', { class: 'hnline stline', text: statusSentence(null, null, duration) });
  const problem = el('div', { class: 'stproblem' });
  const looks = section('Needs a look', 'stlooks');
  const storage = section('Storage', 'ststorage');
  const vitals = section('Memory and processor', 'stvitals');
  const using = section('What is using it', 'stusing');
  const usingList = el('div', { class: 'sllist' });
  const showAll = el('button', { type: 'button', class: 'slrow stall', onclick: () => openUsing() },
    el('span', { class: 'grow' }, el('span', { class: 'slname', text: 'Show all' })), chev());
  using.append(usingList);
  const checksSec = section('The checks', 'stchecks');
  const outagesSec = section('Internet outages', 'stoutages');
  const containers = section('Containers', 'stcontainers');
  const contRow = el('button', { type: 'button', class: 'slrow stcont', onclick: () => openContainers() });
  containers.append(el('div', { class: 'sllist' }, contRow));
  const machine = section('The machine', 'stmachine');
  main.append(el('div', { class: 'hn stpage' },
    el('div', { class: 'hnhead' }, el('h2', { class: 'hntitle', text: 'Status' }), deps.help ? deps.help('sys') : null, line),
    problem, looks, storage, vitals, using, checksSec, outagesSec, containers, machine));

  /* --- the sections ------------------------------------------------------ */

  const paintLooks = () => {
    const probs = problemsOf(checks);
    looks.hidden = !probs.length;
    clear(looks).append(head3('Needs a look'), el('div', { class: 'sllist' },
      ...probs.map((c) => el('div', { class: 'slrow ststill stlook' + (c.level === 'bad' ? ' bad' : '') },
        el('span', { class: 'hndot', 'aria-hidden': 'true' }),
        el('span', { class: 'grow' }, el('span', { class: 'slname', text: c.title }), el('span', { class: 'slhint', text: c.sub || c.figure || '' }))))));
  };

  const paintStorage = () => {
    const disks = (sys && sys.disks) || [];
    storage.hidden = !sys;
    clear(storage).append(head3('Storage'), disks.length
      ? el('div', { class: 'sllist' }, ...disks.map((d) => {
        const w = diskWords(d, bytes);
        return row(w.name, w.value, { hint: w.hint, pct: w.pct, amber: w.amber });
      }))
      : el('p', { class: 'dim', text: 'Not reporting.' }));
  };

  const paintVitals = () => {
    vitals.hidden = !sys;
    if (!sys) return;
    const mem = sys.memory || {};
    const swap = sys.swap || {};
    const ncpu = (sys.host && sys.host.ncpu) || 1;
    const load = Array.isArray(sys.load) ? sys.load : [];
    const c = sys.sensors && sys.sensors.celsius;
    const rows = [];
    if (typeof mem.used_pct === 'number') {
      rows.push(row('Memory', pct(mem.used_pct) + ' \u00b7 ' + bytes(mem.used_bytes) + ' of ' + bytes(mem.total_bytes), { pct: mem.used_pct }));
    }
    if (swap.total_bytes) rows.push(row('Swap', pct(swap.used_pct) + ' \u00b7 ' + bytes(swap.used_bytes) + ' of ' + bytes(swap.total_bytes), { pct: Number(swap.used_pct) || 0 }));
    if (load.length) {
      rows.push(row('Processor', 'load ' + load[0].toFixed(2) + ' on ' + ncpu + (ncpu === 1 ? ' core' : ' cores')
        + (typeof c === 'number' ? ' \u00b7 ' + Math.round(c) + ' \u00b0C' : ''),
      { hint: 'over 1, 5 and 15 minutes: ' + load.map((v) => v.toFixed(2)).join(', '), pct: Math.min(100, (load[0] / ncpu) * 100) }));
    }
    clear(vitals).append(head3('Memory and processor'),
      rows.length ? el('div', { class: 'sllist' }, ...rows) : el('p', { class: 'dim', text: 'Not reporting.' }));
  };

  const paintUsing = () => {
    const groups = (procs && procs.groups) || [];
    clear(usingList);
    if (!groups.length) {
      usingList.append(el('div', { class: 'slrow ststill' }, el('span', { class: 'grow' },
        el('span', { class: 'slname dim', text: (procs && procs.unavailable) || (procs ? 'Not reporting.' : 'Reading\u2026') }))));
      return;
    }
    for (const g of groups.slice(0, 5)) {
      const w = groupWords(g, bytes);
      usingList.append(row(w.name, w.value, { hint: w.hint }));
    }
    if (groups.length > 5) usingList.append(showAll);
  };

  const openUsing = () => openDrawer('What is using it', (body) => {
    const groups = (procs && procs.groups) || [];
    body.append(el('p', { class: 'dim', text: 'By app and service, busiest first. Processor is a share of all '
      + ((procs && procs.processors) || 1) + ' cores, and memory is what each one holds. You start and stop them on the Apps and Modules pages.' }),
    el('div', { class: 'sllist' }, ...groups.map((g) => {
      const w = groupWords(g, bytes);
      return el('div', { class: 'slrow ststill stgroup' },
        el('span', { class: 'grow' }, el('span', { class: 'slname', text: w.name + ' \u00b7 ' + w.value }), el('span', { class: 'slhint', text: w.hint }),
          ...(g.procs || []).map((p) => el('span', { class: 'slhint stproc',
            text: p.command + ' \u00b7 pid ' + p.pid + ' \u00b7 ' + p.user + ' \u00b7 ' + (Number(p.cpu) || 0).toFixed(1) + '% \u00b7 ' + bytes(p.mem) }))));
    })));
  });

  const paintChecks = () => {
    const all = checks || [];
    checksSec.hidden = checks === null;
    clear(checksSec).append(head3('The checks'));
    if (!all.length) {
      checksSec.append(el('p', { class: 'dim', text: 'Not checked yet. panel checks every half minute.' }));
      return;
    }
    for (const area of ['internet', 'cables', 'machine']) {
      const mine = all.filter((c) => c.area === area);
      if (!mine.length) continue;
      checksSec.append(el('p', { class: 'starea', text: AREA[area] }), el('div', { class: 'sllist' },
        ...mine.map((c) => row(c.name, c.ok ? (c.figure || 'fine') : c.title + ' \u00b7 ' + c.figure, { amber: !c.ok && Boolean(c.level) }))));
    }
  };

  const paintContainers = () => {
    containers.hidden = !deps.containersOn();
    const w = containersWords(boxes);
    clear(contRow).append(el('span', { class: 'grow' }, el('span', { class: 'slname' + (w.amber ? ' amber' : ''), text: w.text }),
      el('span', { class: 'slhint', text: 'What Apps runs in Podman, and anything else Podman is running' })), chev());
  };

  const openContainers = () => openDrawer('Containers', (body) => {
    const done = deps.mountInto(body, 'containers');
    return () => { Promise.resolve(done).then((stop) => { if (typeof stop === 'function') stop(); }); };
  });

  /* The machine: made again only when what it says changes, so the name
   * row under the keyboard stays. */
  let machineShape = '';
  const paintMachine = () => {
    machine.hidden = !sys;
    if (!sys) return;
    const host = sys.host || {};
    const hw = sys.hardware || {};
    const rows = [
      ['Model', host.model || host.machine || '\u2014'],
      ['System', [host.os, host.release].filter(Boolean).join(' ') || '\u2014'],
    ];
    if (hw.memory) rows.push(['Memory', [bytes(hw.memory.total_bytes), hw.memory.kind].filter(Boolean).join(' \u00b7 ')]);
    for (const d of hw.storage || []) {
      rows.push([d.kind || d.name, [bytes(d.size_bytes), d.model, d.link, d.system ? 'the system is on it' : ''].filter(Boolean).join(' \u00b7 ')]);
    }
    for (const p of hw.ports || []) {
      /* With the speeds it supports and its driver (decision 227), as the
       * sys module's own page said them before it went (1.176.0). */
      rows.push([p.name, [p.kind + (p.bus ? ' (' + p.bus + ')' : ''), p.up ? (p.speed_mbps ? speedWords(p.speed_mbps) + ' now' : 'connected') : 'not connected',
        (p.supported || []).length ? 'supports ' + p.supported.map(speedWords).join(', ') : '', p.driver]
        .filter(Boolean).join(' \u00b7 ')]);
    }
    const may = can('panel.admin');
    const zw = zoneWords(clock, browserZone());
    const shape = JSON.stringify([host.hostname, rows, may, zw && [zw.text, zw.amber]]);
    if (shape === machineShape) return;
    machineShape = shape;
    const name = may
      ? el('button', { type: 'button', class: 'slrow stname', onclick: () => openRename(host.hostname || '') },
        el('span', { class: 'dnglancek', text: 'Name' }), el('span', { class: 'grow' }, el('span', { class: 'slname', text: host.hostname || '\u2014' })), chev())
      : row('Name', host.hostname || '\u2014');
    // The time zone (1.195.0): an administrator's to set, beside the name.
    const zone = zw && may
      ? el('button', { type: 'button', class: 'slrow stzone' + (zw.amber ? ' amber' : ''), onclick: () => openZone() },
        el('span', { class: 'dnglancek', text: 'Time zone' }), el('span', { class: 'grow' }, el('span', { class: 'slname', text: zw.text }),
          el('span', { class: 'slhint', text: zw.hint })), chev())
      : null;
    clear(machine).append(head3('The machine'), el('div', { class: 'sllist' }, name, zone, ...rows.map(([k, v]) => row(k, v))));
  };

  /* The time zone, in a drawer: the browser's list to choose from, the
   * browser's own zone first offered when the machine is in UTC. */
  const openZone = () => openDrawer('The time zone', (body) => {
    const said = el('div', { class: 'err' });
    said.hidden = true;
    const mine = browserZone();
    const now = clock && clock.zone;
    const start = clock && clock.utc && mine ? mine : now || mine;
    const list = zoneChoices();
    let input;
    if (list.length) {
      input = el('select', { 'aria-label': 'The time zone' });
      const all = list.includes(start) ? list : [start, ...list].filter(Boolean);
      if (!all.includes('UTC')) all.push('UTC');
      for (const z of all) input.append(el('option', { value: z, text: z.replace(/_/g, ' ') + (z === mine ? ' (this browser’s)' : '') }));
      input.value = start;
    } else {
      input = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false', value: start || '', 'aria-label': 'The time zone' });
    }
    const go = deps.busyButton('Set and restart the panel', async () => {
      said.hidden = true;
      let got;
      try {
        got = await api('/api/timezone', { method: 'POST', body: { zone: String(input.value || '').trim() } });
      } catch (err) {
        got = { ok: false, problem: String((err && err.message) || err) };
      }
      if (!got || got.ok === false) {
        clear(said).append(el('span', { text: (got && got.problem) || 'It wasn’t set.' }));
        said.hidden = false;
        return;
      }
      clear(body).append(el('p', { class: 'lede', text: 'The machine is in ' + got.zone + ' now. panel restarts to use it. This page comes back by itself in a few seconds.' }));
    }, { class: 'primary', busy: 'Setting…' });
    body.append(el('p', { class: 'lede', text: 'The house’s clock. Pause schedules, daily internet time and every “until 7:00” use it, '
      + 'wherever you are when you set or read them. panel restarts to use it, which takes a few seconds. Routing, the firewall, '
      + 'DNS, DHCP, the VPN and the apps keep running.' }),
    el('label', { class: 'fwfield' }, el('span', { class: 'fwlabel', text: 'Time zone' }), input,
      el('p', { class: 'fwhint', text: now ? 'Now ' + now + '.' : '' })),
    el('div', { class: 'fwactions' }, go), said);
  });

  // The device's name, in a drawer: the same question the old page asks.
  const openRename = (was) => openDrawer('The device\u2019s name', (body) => {
    const said = el('div', { class: 'err' });
    said.hidden = true;
    const input = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false', value: was, 'aria-label': 'The device\u2019s name' });
    const go = deps.busyButton('Rename and restart the panel', async () => {
      said.hidden = true;
      const want = String(input.value || '').trim().toLowerCase();
      let got;
      try {
        got = await api('/api/hostname', { method: 'POST', body: { name: want } });
      } catch (err) {
        got = { ok: false, problem: String((err && err.message) || err) };
      }
      if (!got || got.ok === false) {
        clear(said).append(el('span', { text: (got && got.problem) || 'It wasn’t renamed.' }));
        said.hidden = false;
        return;
      }
      clear(body).append(el('p', { class: 'lede', text: 'Renamed to ' + got.name + '. panel restarts now. This page comes back by itself in a few seconds.' }),
        el('p', { class: 'dim', text: 'If you open panel by its name, it’s https://' + got.name + '.local from now on.' }));
    }, { class: 'primary', busy: 'Renaming\u2026' });
    body.append(el('p', { class: 'lede', text: 'What this device is called on your network. Computers find it as NAME.local, and its shares as \\\\NAME. '
      + 'panel restarts to use it, which takes a few seconds. Routing, the firewall, DNS, DHCP, the VPN and the apps keep running.' }),
    el('label', { class: 'fwfield' }, el('span', { class: 'fwlabel', text: 'Name' }), input,
      el('p', { class: 'fwhint', text: 'Lower-case letters, digits and hyphens, up to 63.' })),
    el('div', { class: 'fwactions' }, go), said);
  });

  const paint = () => {
    line.textContent = statusSentence(sys, checks, duration);
    paintLooks();
    paintStorage();
    paintVitals();
    paintUsing();
    paintChecks();
    paintOutages();
    paintContainers();
    paintMachine();
  };

  /* The internet's outages (1.190.0, decision 378): a minute or more with
   * neither public address answering, the last 30 days, newest first; the
   * one going on in amber; and the file to give the provider. */
  const when = deps.dateTime || ((d) => d.toLocaleString());
  const paintOutages = () => {
    outagesSec.hidden = !outages;
    if (!outages) return;
    const list = outages.outages || [];
    const rows = [];
    if (outages.ongoing) {
      const o = outages.ongoing;
      rows.push(row('Now', 'The internet is down', { amber: true,
        hint: ['since ' + when(new Date(o.start * 1000)), o.length, o.cause].filter(Boolean).join(' \u00b7 ') }));
    }
    for (const o of list) {
      rows.push(row(when(new Date(o.start * 1000)), 'Down for ' + o.length, {
        hint: [o.cause, o.cut ? 'the panel stopped watching before it came back' : ''].filter(Boolean).join(' \u00b7 ') }));
    }
    if (!rows.length) {
      rows.push(row('', 'None in the last ' + (outages.days || 30) + ' days', {
        hint: outages.watching ? 'Checked every 10 seconds. A minute or more down is counted.' : (outages.problem || 'Not being checked yet.') }));
    }
    clear(outagesSec).append(head3('Internet outages'), el('div', { class: 'sllist' }, ...rows));
    if (list.length) {
      outagesSec.append(el('a', { class: 'btn quiet', href: '/api/outages.csv', download: 'internet-outages.csv', text: 'Download for your provider' }));
    }
  };

  const say = (msg) => {
    clear(problem);
    if (msg) problem.append(el('div', { class: 'err' }, el('span', { text: msg })));
  };

  const refresh = async () => {
    if (stopped) return;
    const every = ticks++ % 2 === 0; // the checks and the containers every other look
    const [s, p, c, b, o, z] = await Promise.all([
      api('/api/m/sys/overview').catch((err) => ({ failed: String((err && err.message) || err) })),
      api('/api/m/sys/processes').catch((err) => ({ unavailable: 'The list of processes couldn’t be read: ' + String((err && err.message) || err) })),
      every ? api('/api/checks').catch(() => null) : Promise.resolve(undefined),
      every && deps.containersOn() ? api('/api/m/containers/overview').catch((err) => ({ unavailable: String((err && err.message) || err) })) : Promise.resolve(undefined),
      every && can && can('net.access') ? api('/api/outages').catch(() => null) : Promise.resolve(undefined),
      every && can && can('panel.admin') ? api('/api/timezone').catch(() => null) : Promise.resolve(undefined),
    ]);
    if (stopped) return;
    if (s && s.failed) say('The machine isn’t answering: ' + s.failed);
    else {
      say('');
      sys = s;
    }
    procs = p;
    if (c) checks = c.checks; // asked and answered; a failed asking keeps what was known
    if (b !== undefined) boxes = b;
    if (o !== undefined) outages = o;
    if (z) clock = z;
    paint();
  };

  paint();
  refresh();
  const timer = setInterval(refresh, REFRESH_MS);
  return () => {
    stopped = true;
    clearInterval(timer);
  };
}

function speedWords(mbps) {
  return mbps >= 1000 ? (mbps / 1000) + ' Gb/s' : mbps + ' Mb/s';
}

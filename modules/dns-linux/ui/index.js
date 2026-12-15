/* The DNS page (1.158.0; design/appliances.md, decisions
 * 254-258 and 261, the canvas's "DNS" and "DNS, not noting names").
 *
 * A sentence saying how things are; then tabs -- Today, Blocking, Names
 * here, Settings -- not cards stacked one under another. Today counts from
 * the resolver's log, which the panel keeps to today (internal/dnslog):
 * what was asked, what was blocked and by whom, which devices asked most.
 * When lookups are not logged it says so in one box, with "Log for today
 * only" and "Log from now on", instead of showing empty lists; the box can
 * be closed. */

import { openSettingsEditor } from './settings.js';
import { blocklistCard } from './blocklists.js';

/* A section's heading with its icon in its hue, from the shell (1.172.0,
 * decision 307); a plain one where the shell has none. */
const LOOKS3 = { 'Blocked most today': ['shield', 'indigo'], 'Asking most': ['devices', 'teal'], 'Blocking': ['shield', 'indigo'], 'Settings, at a glance': ['sliders', 'grey'], 'How each server is answering': ['globe', 'blue'] };
const head3 = (ctx, title) => {
  const k = LOOKS3[title];
  return k && ctx.title ? ctx.title(title, k[0], k[1]) : ctx.el('h3', { class: 'hnhead3', text: title });
};


const REFRESH_MS = 10000;
const BOX_KEY = 'panel.dns.logbox';

// The page's own figures, in words and numbers a person reads.
export const num = (n) => Number(n || 0).toLocaleString('en-GB');

/* hm is a time of day, "06:12", in the browser's clock. */
export function hm(unix) {
  const d = new Date(unix * 1000);
  return String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0');
}

/* sinceWords: "since 06:12 this morning", "since 15:40 this afternoon",
 * or a date when it was not today. */
export function sinceWords(unix, now, dateOf) {
  if (!unix) return '';
  const d = new Date(unix * 1000);
  const today = now || new Date();
  if (d.toDateString() !== today.toDateString()) return 'since ' + (dateOf ? dateOf(d) : d.toDateString());
  const h = d.getHours();
  return 'since ' + hm(unix) + (h < 12 ? ' this morning' : h < 18 ? ' this afternoon' : ' this evening');
}

/* answerTime is the upstreams' latency, weighted by what each was sent:
 * how long a name not in memory takes. */
export function answerTime(servers) {
  let sent = 0;
  let total = 0;
  let failed = 0;
  for (const s of servers || []) {
    sent += s.sent || 0;
    total += (s.sent || 0) * (s.latency_ms || 0);
    failed += s.failed || 0;
  }
  return { ms: sent ? Math.round(total / sent) : null, failed, sent };
}

/* onwardsWords says where names not in memory are asked, and how that is
 * going: "Asked onwards encrypted, through Cloudflare and Quad9 -- both
 * answering well." */
export function onwardsWords(enc, model, servers, when) {
  const t = answerTime(servers);
  const failing = (servers || []).filter((s) => s.sent && s.failed && s.failed * 10 > s.sent);
  if (enc && enc.on && enc.using === 'plain') {
    return 'Encrypted DNS hasn’t answered' + (enc.since && when ? ' since ' + when(enc.since) : '')
      + (enc.problem ? ' (' + enc.problem + ')' : '') + ', so names are asked onwards plainly for now.';
  }
  let where;
  if (enc && enc.on) {
    const names = enc.servers || ['Cloudflare', 'Quad9'];
    where = 'Asked onwards encrypted, through ' + names.join(' and ');
  } else if (model && model.upstreams && model.upstreams.length) {
    where = 'Asked onwards through ' + model.upstreams.join(' and ');
  } else {
    where = 'Asked onwards through your provider\u2019s servers';
  }
  if (failing.length) return where + ' \u2014 ' + (failing.length === 1 ? 'one is' : failing.length + ' are') + ' failing.';
  if (!t.sent) return where + '.';
  const two = enc && enc.on ? (enc.servers || ['', '']).length === 2 : (servers || []).length === 2;
  return where + ' \u2014 ' + (two ? 'both' : 'all') + ' answering well.';
}

export function dnsPage(ctx) {
  const { el, clear, api } = ctx;
  const canWrite = () => !!(ctx.can && ctx.can('dns.conf.write'));

  const line = el('p', { class: 'hnline dnline', text: 'Reading the resolver\u2026' });
  const head = el('div', { class: 'hnhead' }, el('h2', { class: 'hntitle', text: 'DNS' }), ctx.help ? ctx.help() : null, line);
  const problem = el('div', { class: 'err' });
  problem.hidden = true;

  const blocklists = blocklistCard(ctx, (path, opts) => ctx.core(path, opts));
  const tabs = [
    { id: 'today', title: 'Today' },
    { id: 'blocking', title: 'Blocking' },
    { id: 'names', title: 'Names here' },
    { id: 'settings', title: 'Settings' },
  ];
  const tabBar = el('div', { class: 'ptabs', role: 'tablist', 'aria-label': 'DNS' });
  const panels = {};
  for (const t of tabs) panels[t.id] = el('div', { class: 'ptabpanel dnpanel', role: 'tabpanel', 'aria-label': t.title });
  let current = 'today';
  /* show opens a tab and paints it: Today is painted at every look, the
   * others when opened and while open. */
  const show = (id) => {
    current = id;
    clear(tabBar);
    for (const t of tabs) {
      tabBar.append(el('button', { type: 'button', role: 'tab', class: 'ptab', 'aria-selected': t.id === id ? 'true' : 'false',
        text: t.title, onclick: () => show(t.id) }));
      panels[t.id].hidden = t.id !== id;
    }
    paintTab(id);
  };
  const root = el('div', { class: 'hn dnpage' }, head, problem, tabBar, ...tabs.map((t) => panels[t.id]));
  ctx.root.append(root);

  // What the page knows, from its last look.
  const st = { overview: null, today: null, settings: null, encrypted: null, lists: null, names: {} };

  /* --- small parts ------------------------------------------------------ */

  const tile = (label, big, unit, cap) => el('div', { class: 'hntile dntile' },
    el('span', { class: 'hnlbl', text: label }),
    el('span', { class: 'hnbig' }, el('span', { class: 'hnnum', text: big }), unit ? el('span', { class: 'hnunit', text: unit }) : null),
    el('span', { class: 'hncap', text: cap || '' }));

  const glanceRow = (label, value, open) => el('button', { type: 'button', class: 'slrow dnglance', onclick: open },
    el('span', { class: 'dnglancek', text: label }),
    el('span', { class: 'grow' }, el('span', { class: 'slname', text: value })),
    el('span', { class: 'chev', 'aria-hidden': 'true', text: '\u203a' }));

  const deviceName = (d) => (d.mac && st.names[d.mac]) || d.name || d.client;

  const blocking = () => {
    const lists = (st.lists && st.lists.lists) || [];
    const on = lists.filter((l) => l.enabled);
    return { lists, on, names: on.reduce((n, l) => n + (l.names || 0), 0) };
  };

  const logging = () => {
    const m = st.settings && st.settings.model;
    if (!m || !m.log_queries) return 'off';
    return m.log_queries_today ? 'today' : 'on';
  };
  const loggingWords = () => ({ off: 'Not logged', today: 'Logged today only, until midnight', on: 'Logged from now on' })[logging()];

  /* --- logging lookups --------------------------------------------------- */

  const setLogging = async (mode) => {
    const got = await api('/querylog', { method: 'POST', body: { mode } });
    if (got && got.error) throw new Error(got.error.message || String(got.error));
    if (got && got.ok === false) throw new Error(got.problem || 'it was refused');
    await refresh();
  };

  const choice = (title, words, mode, primary) => {
    const said = el('span', { class: 'dim', role: 'status' });
    const b = el('button', { type: 'button', class: 'dnchoice' + (primary ? ' primary' : '') },
      el('span', { class: 'dnchoicet', text: title }), el('span', { class: 'dnchoicew', text: words }), said);
    b.onclick = async () => {
      b.disabled = true;
      said.textContent = '';
      try {
        await setLogging(mode);
        if (ctx.drawer && ctx.drawer.close) ctx.drawer.close();
      } catch (err) {
        said.textContent = 'Not switched: ' + String((err && err.message) || err);
      } finally {
        b.disabled = false;
      }
    };
    return b;
  };
  const TODAY_WORDS = 'Switches itself off at midnight. Enough to see what is going on.';
  const ON_WORDS = 'Stays on until you switch it off. Lookups older than a day are deleted.';

  const boxDismissed = () => {
    try { return localStorage.getItem(BOX_KEY) === '1'; } catch { return false; }
  };
  const logBox = () => {
    if (boxDismissed()) return null;
    const box = el('section', { class: 'dnbox' });
    const close = el('button', { type: 'button', class: 'dnclose', 'aria-label': 'Close', text: '\u00d7' });
    close.onclick = () => {
      try { localStorage.setItem(BOX_KEY, '1'); } catch { /* the box goes for now */ }
      box.hidden = true;
    };
    box.append(
      el('div', { class: 'dnboxhead' }, el('h3', { class: 'hnhead3', text: 'Lookups aren’t being logged' }), close),
      el('p', { class: 'dnboxp', text: 'So the panel can\u2019t say how much was blocked, which names were blocked most, '
        + 'or which device asks most. Logging keeps a list of every site each device looks up, on this panel only.' }),
      canWrite()
        ? el('div', { class: 'dnchoices' }, choice('Log for today only', TODAY_WORDS, 'today', true), choice('Log from now on', ON_WORDS, 'on'))
        : el('p', { class: 'dim', text: 'Somebody who may change the DNS settings can switch it on.' }));
    return box;
  };

  const openLogging = () => ctx.drawer.open('Logging lookups', (body) => {
    const mode = logging();
    body.append(
      el('p', { class: 'lede', text: mode === 'off'
        ? 'Lookups aren’t being logged, so this page can’t tell you what was blocked or who asks most.'
        : 'This panel notes every site each device looks up, ' + (mode === 'today' ? 'until midnight.' : 'until you switch it off.')
          + ' It deletes lookups older than a day, and keeps 200 MB at most.' }));
    if (!canWrite()) {
      body.append(el('p', { class: 'dim', text: 'Somebody who may change the DNS settings can change this.' }));
      return;
    }
    const opts = [];
    if (mode !== 'today') opts.push(choice('Log for today only', TODAY_WORDS, 'today', mode === 'off'));
    if (mode !== 'on') opts.push(choice('Log from now on', ON_WORDS, 'on'));
    if (mode !== 'off') opts.push(choice('Stop logging', 'Nothing more is noted. What was noted today goes at midnight.', 'off'));
    body.append(el('div', { class: 'dnchoices' }, ...opts));
  });

  /* --- drawers ----------------------------------------------------------- */

  const openBlocked = (n) => ctx.drawer.open(n.name, (body) => {
    body.append(
      el('p', { class: 'cnkicker', text: 'Blocked today' }),
      el('div', { class: 'cnguess' },
        el('strong', { text: num(n.n) + (n.n === 1 ? ' time' : ' times') }),
        el('span', { class: 'dim', text: 'It’s on one of your blocklists, so panel answers as if the name doesn’t exist. '
          + 'Whatever asked for it gets nothing.' })),
      el('h3', { class: 'hnhead3', text: 'Asked by' }),
      (n.by || []).length
        ? el('div', { class: 'dnlist' }, ...n.by.map((d) => el('div', { class: 'dnrowx' },
          el('span', { class: 'grow', text: deviceName(d) }), el('span', { class: 'dim', text: d.client }), el('span', { class: 'dnn', text: num(d.n) }))))
        : el('p', { class: 'dim', text: 'Not known. panel hasn’t seen a device ask for it.' }));
  });

  const blockedRow = (n) => el('button', { type: 'button', class: 'dnrow', onclick: () => openBlocked(n) },
    el('span', { class: 'dnname', text: n.name }),
    el('span', { class: 'dnwho', text: (n.by && n.by.length) ? (n.by.length > 1 ? 'mostly ' : '') + deviceName(n.by[0]) : '' }),
    el('span', { class: 'dnn', text: num(n.n) }));

  const openAllBlocked = () => ctx.drawer.open('Blocked most today', (body) => {
    const top = (st.today && st.today.top_blocked) || [];
    body.append(el('p', { class: 'dim', text: top.length >= 50 ? 'The fifty names blocked most.' : 'Every name blocked today.' }),
      el('div', { class: 'dnlist' }, ...top.map(blockedRow)));
  });

  const editSettings = () => {
    const s = st.settings;
    if (!s || (!s.model && !s.defaults)) return;
    openSettingsEditor(ctx, {
      model: s.model || s.defaults,
      encrypted: st.encrypted,
      onApply: async (next) => {
        const rendered = await api('/settings/render', { method: 'POST', body: next });
        if (!rendered.ok) throw new Error((rendered.problems || ['the configuration wouldn’t render']).join('; '));
        const got = await api('/settings/apply', { method: 'POST',
          body: { body: rendered.body, model: rendered.model, note: 'edited from the DNS page' } });
        if (got.error) throw new Error(got.error);
        if (got.ok === false) throw new Error(got.problem || 'the change was refused');
        refresh();
      },
      onInstall: async () => {
        const got = await api('/encrypted/install', { method: 'POST', body: {} });
        if (got.error) throw new Error(got.error.message || got.error);
        if (got.ok === false) throw new Error(got.problem || 'it couldn’t be installed');
      },
      status: () => api('/encrypted'),
    });
  };

  /* --- painting ---------------------------------------------------------- */

  const paintLine = () => {
    const o = st.overview;
    const t = st.today;
    if (!o) return;
    if (o.unavailable && !o.queries) {
      line.textContent = 'The resolver isn’t answering: ' + o.unavailable;
      return;
    }
    const m = st.settings && st.settings.model;
    const onwards = onwardsWords(st.encrypted, m, o.servers, ctx.fmt && ctx.fmt.dateTime);
    const b = blocking();
    const strong = (txt) => el('span', { class: 'hnstrong', text: txt });
    // Plain words as spans too, so the line is one kind of thing.
    const w = (txt) => el('span', { text: txt });
    clear(line);
    line.append(w('Turning names into addresses for every device here. '));
    if (logging() !== 'off' && t && !t.unavailable) {
      const when = t.why === 'it reached 200 MB' && t.since ? 'Since ' + hm(t.since) + ' ' : 'Today ';
      line.append(w(when), strong(num(t.questions) + (t.questions === 1 ? ' question' : ' questions')));
      if (b.on.length) line.append(w(', '), strong(num(t.blocked) + ' blocked'), w(' as ads and trackers. '));
      else line.append(w('. '));
    } else {
      line.append(strong(num(o.queries) + (o.queries === 1 ? ' question' : ' questions')),
        w(' answered' + (t && t.resolver_since ? ' ' + sinceWords(t.resolver_since, null, ctx.fmt && ctx.fmt.date) : ' since the resolver started')
        + (b.on.length ? ', with ads and trackers blocked. ' : '. ')));
    }
    line.append(w(onwards));
    /* Unbound could not take over (1.201.0): said, as dnsmasq goes on. */
    if (o.resolver_problem) line.append(el('span', { class: 'amber', text: ' ' + o.resolver_problem + '.' }));
  };

  const paintToday = () => {
    const p = panels.today;
    const o = st.overview || {};
    const t = st.today;
    const time = answerTime(o.servers);
    const rate = o.queries ? Math.round(o.cache_hit_rate || 0) + '%' : '\u2013';
    clear(p);
    const logged = logging() !== 'off' && t && !t.unavailable;
    if (logged) {
      const pct = t.questions ? Math.round((t.blocked / t.questions) * 100) : 0;
      p.append(el('div', { class: 'hntiles dntiles' },
        tile('Answered', num(t.questions), '', (o.queries ? rate + ' from memory, instantly' : '')),
        tile('Blocked', num(t.blocked), '', t.questions ? pct + '% of all questions' : 'nothing asked yet'),
        tile('Answer time', time.ms === null ? '\u2013' : String(time.ms), time.ms === null ? '' : 'ms', 'when not from memory')));
      if (t.why === 'it reached 200 MB' && t.since) {
        p.append(el('p', { class: 'dim dnnote', text: 'Counted since ' + hm(t.since) + ', because the log reached 200 MB, the most it keeps.' }));
      }
      const top = t.top_blocked || [];
      const sec = el('section', { class: 'dnsec' },
        el('div', { class: 'hntodayhead' }, head3(ctx, 'Blocked most today'),
          top.length > 5 ? el('button', { type: 'button', class: 'linkbtn dnall', text: 'All of them', onclick: openAllBlocked }) : null));
      if (top.length) sec.append(el('div', { class: 'dnlist' }, ...top.slice(0, 5).map(blockedRow)));
      else sec.append(el('p', { class: 'hnquiet', text: blocking().on.length ? 'Nothing blocked yet today.' : 'Blocking is off, so nothing is blocked.' }));
      p.append(sec);
      const asking = (t.asking || []).slice(0, 5);
      if (asking.length) {
        const most = asking[0].n || 1;
        p.append(el('section', { class: 'dnsec' }, head3(ctx, 'Asking most'),
          el('div', { class: 'dnlist' }, ...asking.map((d) => el('div', { class: 'dnbarrow' },
            el('span', { class: 'dnbarname', text: deviceName(d) }),
            el('span', { class: 'dnbar', 'aria-hidden': 'true' }, el('span', { class: 'dnbarfill', style: 'width:' + Math.max(2, Math.round((d.n / most) * 100)) + '%' })),
            el('span', { class: 'dnn', text: num(d.n) }))))));
      }
    } else {
      const since = t && t.resolver_since ? sinceWords(t.resolver_since, null, ctx.fmt && ctx.fmt.date) : 'since the resolver started';
      p.append(el('div', { class: 'hntiles dntiles' },
        tile('Answered', num(o.queries), '', since),
        tile('From memory', rate, '', 'answered instantly'),
        tile('Answer time', time.ms === null ? '\u2013' : String(time.ms), time.ms === null ? '' : 'ms',
          'when asked onwards, ' + num(time.failed) + ' failed')));
      const b = blocking();
      p.append(el('section', { class: 'dnsec' }, head3(ctx, 'Blocking'),
        el('div', { class: 'sllist' }, el('button', { type: 'button', class: 'slrow', onclick: () => show('blocking') },
          el('span', { class: 'grow' },
            el('span', { class: 'slname', text: b.on.length ? 'On, for every device' : 'Off' }),
            el('span', { class: 'slhint', text: b.on.length
              ? num(b.names) + ' ad and tracker sites on ' + b.on.length + (b.on.length === 1 ? ' list' : ' lists')
              : b.lists.length ? 'No list is switched on.' : 'No blocklists yet.' })),
          el('span', { class: 'chev', 'aria-hidden': 'true', text: '\u203a' })))));
      const box = logBox();
      if (box) p.append(box);
    }
    p.append(glance());
  };

  /* Settings, at a glance: the setting as it is, which opens it. */
  const glance = () => {
    const m = (st.settings && st.settings.model) || {};
    const b = blocking();
    const names = m.local_names || [];
    return el('section', { class: 'dnsec dnglancesec' }, head3(ctx, 'Settings, at a glance'),
      el('div', { class: 'sllist' },
        glanceRow('Asked onwards', onwardsWords(st.encrypted, m, []).replace(/^Asked onwards /, '').replace(/\.$/, ''), editSettings),
        glanceRow('Blocklists', b.lists.length ? b.on.length + (b.on.length === 1 ? ' list, ' : ' lists, ') + num(b.names) + ' names' : 'none', () => show('blocking')),
        glanceRow('Names here', names.length ? names.length + (names.length === 1 ? ' local name, ' : ' local names, like ') + names[0].name : 'none', () => show('names')),
        glanceRow('Logging lookups', loggingWords(), openLogging)));
  };

  const paintBlocking = () => {
    const p = panels.blocking;
    const b = blocking();
    clear(p).append(
      el('p', { class: 'dnlede', text: b.on.length
        ? 'On, for every device: ' + num(b.names) + ' ad and tracker sites on ' + b.on.length + (b.on.length === 1 ? ' list.' : ' lists.')
          + ' A name on a list is answered as one that doesn’t exist.'
        : 'Off. Switching a list on makes this panel refuse the names on it for every device.' }),
      blocklists.problem, blocklists.card);
  };

  const paintNames = () => {
    const p = panels.names;
    const m = (st.settings && st.settings.model) || {};
    const names = m.local_names || [];
    clear(p).append(el('p', { class: 'dnlede', text: 'Names this panel answers itself, for every device: '
      + (m.domain == null ? 'home.arpa' : (m.domain || 'no')) + ' is the home\u2019s own domain.' }));
    if (!names.length) {
      p.append(el('p', { class: 'hnquiet', text: 'No names of its own yet.' }));
    } else {
      p.append(el('div', { class: 'sllist' }, ...names.map((n) => el('button', { type: 'button', class: 'slrow', onclick: editSettings },
        el('span', { class: 'grow' }, el('span', { class: 'slname dnmono', text: n.name }), el('span', { class: 'slhint', text: n.address })),
        el('span', { class: 'chev', 'aria-hidden': 'true', text: '\u203a' })))));
    }
    if (canWrite()) p.append(el('p', {}, ctx.button('Add or change a name', editSettings, { class: 'quiet' })));
  };

  const paintSettings = () => {
    const p = panels.settings;
    const s = st.settings;
    clear(p);
    if (!s || s.unavailable) {
      p.append(el('p', { class: 'hnquiet', text: (s && s.unavailable) || 'The settings aren’t being reported.' }));
      return;
    }
    if (s.no_lan) {
      p.append(el('p', { class: 'dnlede', text: 'No LAN port is set, so this panel answers no device. Choose it on the Modules page: '
        + 'switch Router off, then on again, and it asks which port faces your network.' }));
      return;
    }
    if (s.pending) {
      p.append(el('p', { class: 'dnlede', text: 'A change is waiting to be confirmed. The band at the top of the page has the countdown and the buttons.' }));
      return;
    }
    const m = s.model || s.defaults || {};
    const enc = st.encrypted;
    const rows = [
      ['Asked onwards', onwardsWords(enc, m, []).replace(/^Asked onwards /, '').replace(/\.$/, ''), editSettings],
      ['Encrypted', enc && enc.on
        ? (enc.by === 'unbound'
          ? 'on, over TLS; if it stops answering, the internet\u2019s own servers are asked'
          : 'on, over HTTPS; if it stops answering, ' + (m.upstreams && m.upstreams.length ? m.upstreams.join(' and ') : 'your provider\u2019s servers') + ' are asked')
        : enc && enc.installed ? 'installed, off' : 'off', editSettings],
      ['Remembered', (m.cache_size ? num(m.cache_size) + ' answers' : 'dnsmasq\u2019s default') + ', each at least '
        + (m.min_cache_ttl === 0 ? 'as long as the site says' : (m.min_cache_ttl == null ? 60 : m.min_cache_ttl) + ' seconds'), editSettings],
      ['Home domain', m.domain == null ? 'home.arpa' : (m.domain || 'none'), editSettings],
      ['From the internet', m.local_only === false ? 'answered' : 'refused \u2014 only devices here are answered', editSettings],
      ['Logging lookups', loggingWords(), openLogging],
    ];
    p.append(el('div', { class: 'sllist' }, ...rows.map(([k, v, open]) => glanceRow(k, v, open))));
    const servers = (st.overview && st.overview.servers) || [];
    if (servers.length) {
      p.append(el('section', { class: 'dnsec' }, head3(ctx, 'How each server is answering'),
        el('div', { class: 'dnlist' }, ...servers.map((sv) => el('div', { class: 'dnrowx' + (sv.failed ? ' amber' : '') },
          el('span', { class: 'grow dnmono', text: String(sv.addr).startsWith('127.0.2.1') ? 'Encrypted (' + ((enc && enc.servers) || ['Cloudflare', 'Quad9']).join(', ') + ')' : sv.addr }),
          el('span', { class: 'dim', text: num(sv.sent) + ' asked \u00b7 ' + num(sv.failed) + ' failed' }),
          el('span', { class: 'dnn', text: (sv.latency_ms || 0) + ' ms' }))))));
    }
    if (ctx.can && ctx.can('dns.access')) {
      p.append(el('p', { class: 'dim dnnote' }, 'Restarting the resolver empties what it remembers and stops DHCP for a moment. ',
        ctx.button('Restart the resolver', async () => {
          const got = await api('/service/restart', { method: 'POST', body: {} });
          if (got.error) throw new Error(got.error.message || got.error);
          refresh();
        }, { class: 'quiet', busy: 'Restarting\u2026' })));
    }
  };

  const paint = () => {
    const o = st.overview;
    if (o && o.unavailable && !o.queries) {
      clear(problem).append(el('span', { text: 'The resolver\u2019s figures couldn’t be read.' }), el('span', { class: 'hint', text: o.unavailable }));
      problem.hidden = false;
    } else {
      problem.hidden = true;
    }
    paintLine();
    paintToday();
    if (current !== 'today') paintTab(current);
  };
  // A tab other than Today, painted when shown and at each look while it is.
  function paintTab(id) {
    if (id === 'blocking') paintBlocking();
    else if (id === 'names') paintNames();
    else if (id === 'settings') paintSettings();
  }

  let stopped = false;
  const refresh = async () => {
    if (stopped) return;
    const get = async (fn) => { try { return await fn(); } catch { return null; } };
    const [overview, today, settings, encrypted, lists, devices] = await Promise.all([
      get(() => api('/overview')), get(() => api('/today')), get(() => api('/settings')), get(() => api('/encrypted')),
      get(() => ctx.core('/api/blocklists')),
      get(() => ctx.core('/api/net-devices'))]);
    if (stopped) return;
    Object.assign(st, { overview: overview || { unavailable: 'The DNS module isn’t answering.' }, today, settings, encrypted, lists });
    st.names = {};
    for (const d of (devices && devices.devices) || []) if (d.mac && d.name) st.names[String(d.mac).toLowerCase()] = d.name;
    blocklists.paint(lists);
    paint();
  };
  blocklists.setRefresh(refresh);

  show('today');
  refresh();
  const timer = setInterval(refresh, REFRESH_MS);
  return () => {
    stopped = true;
    clearInterval(timer);
  };
}

/* The page the shell mounts: this one alone since 1.176.0 (decision 326),
 * the old DNS & DHCP page gone. */
export default function mount(ctx) {
  return dnsPage(ctx);
}

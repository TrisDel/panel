/* The Containers page (1.107.0): what runs in Podman on this machine.
 *
 * The panel's own containers first -- made by one of its modules, which is
 * named beside each -- with start, stop and restart for those who may,
 * done through the container's systemd unit. Anything else in Podman is
 * listed below them, and left alone: somebody started it by hand, and the
 * panel does not know what stopping it would break.
 *
 * Nothing is created here. A container comes with the module that needs
 * it (Apps' Jellyfin and Syncthing, first), which is where its settings live.
 *
 * Rows are kept across refreshes (ctx.list), so a button someone is
 * pressing, or one showing that it is working, is not replaced under them;
 * and no refresh runs while an action is on its way.
 */

/* Every ten seconds. Podman's own service stops after five idle seconds,
 * and asking more often would start it again all the time (review). */
const REFRESH_MS = 10000;

const STATE = {
  running: ['running', 'ok'],
  exited: ['stopped', 'off'],
  stopped: ['stopped', 'off'],
  created: ['not started', 'off'],
  paused: ['paused', 'off'],
  restarting: ['restarting', 'off'],
};

export default async function mount(ctx) {
  const { el, clear, api, fmt } = ctx;

  const problem = el('div', { class: 'err' });
  problem.hidden = true;
  const said = el('div');
  const oursList = el('div', { class: 'inner' });
  const oursEmpty = el('div', { class: 'inner' }, el('p', { class: 'dim',
    text: 'None yet. An app installed from the Self-hosted page, such as Jellyfin, puts its container here.' }));
  const version = el('span', { class: 'dim' });
  const oursCard = el('div', { class: 'panelcard' },
    el('div', { class: 'head' }, el('span', { text: "The panel's" }), el('span', { class: 'spacer' }), version),
    oursList, oursEmpty);
  const theirsList = el('div', { class: 'inner' });
  const theirsCard = el('div', { class: 'panelcard' },
    el('div', { class: 'head' },
      el('span', { text: 'Started some other way' }),
      el('span', { class: 'spacer' }),
      el('span', { class: 'dim', text: 'listed, left alone' })),
    theirsList);
  const statsNote = el('p', { class: 'dim' });
  /* A section of the Status page since 1.112.0 (decision 80): an h3,
   * and the lede as a line under it. */
  const head = ctx.embedded
    ? [el('h3', { class: 'modhead', text: 'Containers' }),
      el('p', { class: 'dim', text: 'What Apps runs in Podman, and anything else Podman is running.' })]
    : [el('h2', { text: 'Containers' }),
      el('p', { class: 'lede',
        text: 'Applications the panel runs in Podman, and anything else Podman is running.' })];
  ctx.root.append(...head, problem, said, oursCard, theirsCard, statsNote);

  const fail = (msg, detail) => {
    clear(problem).append(...[
      el('span', { text: msg }),
      detail ? el('span', { class: 'hint', text: detail }) : null,
    ].filter(Boolean));
    problem.hidden = false;
  };

  let busy = 0;
  let canManage = false;
  let refresh = async () => {};

  const act = (c, action, label, working) => {
    const b = ctx.button(label, async () => {
      busy++;
      clear(said);
      try {
        const got = await api('/action', { method: 'POST', body: { name: c.name, action } });
        if (!got || got.ok !== true) {
          said.append(el('div', { class: 'err' },
            el('span', { text: c.name + ': ' + ((got && got.problem) || 'that didn’t work') })));
        }
      } catch (err) {
        said.append(el('div', { class: 'err' },
          el('span', { text: c.name + ': ' + String(err && err.message ? err.message : err) })));
      } finally {
        busy--;
      }
      /* Asked of systemd, which answers at once and does it after: look
       * again shortly, and again at the usual pace. */
      setTimeout(() => refresh(), 1500);
    }, { class: 'quiet', busy: working });
    b.setAttribute('aria-label', label + ' ' + c.name);
    return b;
  };

  const since = (iso) => {
    const t = Date.parse(iso || '');
    if (!t) return '';
    return fmt.duration(Math.max(0, Math.round((Date.now() - t) / 1000)));
  };

  // A port bound to one address says which: 127.0.0.1 is not the network.
  const ports = (c) => (c.ports || [])
    .filter((p) => p.host_port)
    .map((p) => (p.host_ip && p.host_ip !== '0.0.0.0' ? p.host_ip + ':' : '') + p.host_port
      + (p.protocol && p.protocol !== 'tcp' ? '/' + p.protocol : ''))
    .join(', ');

  const moduleNames = () => Object.fromEntries((ctx.modules ? ctx.modules() : []).map((m) => [m.id, m.name]));

  /* A row's shell, built once; update() fills it through the parts kept
   * here, not by walking the row (whose shape is the stylesheet's). */
  const parts = new WeakMap();
  const render = () => {
    const p = {
      name: el('div', { class: 'name' }),
      owner: el('div', { class: 'dim' }),
      tag: el('span', { class: 'tag' }),
      use: el('span', { class: 'use' }),
      acts: el('div', { class: 'acts' }),
    };
    const row = el('div', { class: 'ctrow' },
      el('div', { class: 'who' }, p.name, p.owner), p.tag, p.use, p.acts);
    parts.set(row, p);
    return row;
  };

  const update = (row, c) => {
    const { name, owner, tag, use, acts } = parts.get(row);
    name.textContent = c.name;
    owner.textContent = (c.module ? 'for ' + (moduleNames()[c.module] || c.module) + '  ·  ' : '')
      + (c.image || '');
    const [word, kind] = STATE[c.state] || [c.state || 'unknown', 'off'];
    tag.textContent = word;
    tag.className = 'tag ' + kind;
    const figures = [];
    if (c.state === 'running' && c.started) figures.push('up ' + since(c.started));
    if (c.state === 'running' && c.mem_bytes) figures.push(fmt.bytes(c.mem_bytes) + ' memory');
    if (ports(c)) figures.push('port ' + ports(c));
    use.textContent = figures.join('  ·  ');
    /* The buttons only when what they offer changes: a button being
     * pressed, or showing that it is working, stays the same element. */
    const offer = canManage && c.module
      ? (c.state === 'running' ? 'running' : c.state === 'paused' ? '' : 'stopped')
      : '';
    if (acts.dataset.offer !== offer) {
      acts.dataset.offer = offer;
      clear(acts);
      if (offer === 'running') {
        acts.append(act(c, 'restart', 'Restart', 'Restarting…'), act(c, 'stop', 'Stop', 'Stopping…'));
      } else if (offer === 'stopped') {
        acts.append(act(c, 'start', 'Start', 'Starting…'));
      }
    }
    acts.hidden = !acts.firstChild;
  };

  const paint = (got) => {
    if (got.unavailable) {
      fail('The containers can’t be read.', got.unavailable);
      return;
    }
    problem.hidden = true;
    canManage = Boolean(got.can_manage);
    version.textContent = got.podman ? 'Podman ' + got.podman : '';
    const all = got.containers || [];
    const ours = all.filter((c) => c.module);
    const theirs = all.filter((c) => !c.module);
    ctx.list(oursList, ours, (c) => c.id, render, update);
    ctx.list(theirsList, theirs, (c) => c.id, render, update);
    oursList.hidden = !ours.length;
    oursEmpty.hidden = ours.length > 0;
    theirsCard.hidden = !theirs.length;
    statsNote.textContent = got.stats_unavailable
      ? 'What each uses couldn’t be read: ' + got.stats_unavailable : '';
    statsNote.hidden = !got.stats_unavailable;
  };

  let stopped = false;
  refresh = async () => {
    if (stopped || busy) return;
    try {
      paint(await api('/overview'));
    } catch (err) {
      fail('The containers can’t be read.', String(err && err.message ? err.message : err));
    }
  };
  theirsCard.hidden = true;
  statsNote.hidden = true;
  refresh();
  const timer = setInterval(refresh, REFRESH_MS);
  return () => {
    stopped = true;
    clearInterval(timer);
  };
}

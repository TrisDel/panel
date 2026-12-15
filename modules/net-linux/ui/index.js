/* The Network page.
 *
 * Read-only, deliberately and for now. The OpenBSD module's page
 * (modules/net/ui/index.js, 1,630 lines, removed at 0.98.0 and still in the
 * 0.97.1 tarball) was mostly editing machinery --
 * hostname.if commits with a confirm/rollback timer, WireGuard tunnel
 * creation, connection sharing -- built against ten endpoints. The Linux
 * daemon serves four, all GETs. Porting the editor would have meant writing
 * the write path first: generating interface configuration, applying it,
 * and the rollback timer that keeps a wrong answer from taking the machine
 * off the network. That is real work and it is the thing most able to
 * strand somebody, so it is its own job rather than a side effect of
 * wanting a page in the nav.
 *
 * So this shows what the machine actually is, and says plainly that it
 * cannot yet change it. A page that renders honestly and does nothing is
 * better than one with buttons that 404.
 *
 * Everything here is fed by:
 *   /overview  -- interfaces and the role inference over them
 *   /pulse     -- the devices on the LAN and the last hour (devices.js)
 */

/* Two cadences, because the two tables answer differently-paced questions.
 *
 * Devices come and go and their counters move, so that table is worth
 * re-reading often. Interfaces, their roles and their addresses are stable
 * for hours at a time -- re-reading them at the same rate is five times the
 * work for the same answer.
 *
 * The cost is not the HTTP request, it is what the daemon does to serve it:
 * /clients runs `ip neigh show`, `ip addr show` for the role inference, and
 * `nft list counters`. Three process spawns. At one second with a tab left
 * open all day that is a quarter of a million spawns on a machine whose
 * actual job is forwarding packets.
 *
 * So: clients often enough to feel live, interfaces rarely enough not to
 * waste the machine. Together this is less total work than the single
 * five-second poll it replaces, and the half anybody watches is three
 * times quicker. */
import { openInterfaceEditor } from './interfaces.js';
import { devicesCard } from './devices.js';
import { shapingCard } from './shaping.js';
import { connectionsView } from './conns.js';
import { networksCard } from './networks.js';
import { portsCard } from './ports.js';

/* The Devices card reads /pulse, which the daemon answers from memory
 * (1.124.0): every five seconds costs nothing, and its readings come every
 * ten. The panel's record of devices seen changes slowly. */
const PULSE_MS = 5000;
const KNOWN_MS = 60000;
const INTERFACES_MS = 20000;

/* An interface's role, as a tag class and a word.
 *
 * The role comes from the daemon's own inference (internal/linuxnetinfo's
 * Infer), not from a guess here about interface names -- so a page and the
 * API can never disagree about what something is. `why` is carried
 * alongside and shown as a title, because "unused" is a claim somebody may
 * reasonably want the reasoning for.
 */
function roleTag(el, fact) {
  const role = (fact && fact.role) || 'unknown';
  const cls = {
    wan: 'ok',
    lan: 'ok',
    tunnel: 'said',
    unused: 'off',
    internal: 'off',
  }[role] || 'guess';
  const tag = el('span', { class: 'tag ' + cls, text: role });
  if (fact && fact.why) tag.title = fact.why;
  return tag;
}

/* Whether the link is up, in the words the kernel uses.
 *
 * operstate is Linux's own answer and is carried through rather than
 * flattened to a boolean: "UP", "DOWN" and "UNKNOWN" are three different
 * things, and UNKNOWN -- which is what loopback and most virtual
 * interfaces report for ever -- is not a fault. Calling it "down" on the
 * page would send somebody to check a cable that does not exist.
 */
function linkTag(el, iface) {
  const st = iface.operstate || '';
  if (st === 'UP') return el('span', { class: 'tag ok', text: 'up' });
  if (st === 'UNKNOWN') {
    /* A virtual interface reports UNKNOWN for ever, and that is not a
     * degraded state -- it is the only state it has. A WireGuard tunnel
     * carrying traffic showed "no carrier state" in a grey tag beside
     * two interfaces marked "up", which reads as a fault on the one thing
     * that had just been set up.
     *
     * `kind` is how the kernel says an interface is virtual, and it is
     * already on screen under the name. Where it is set, UNKNOWN plus an
     * address means working, and the label should say so.
     *
     * Without a kind, UNKNOWN on something that looks physical is still
     * worth reporting as unusual rather than claiming a carrier the
     * kernel has not confirmed.
     */
    if (iface.kind) {
      const t = el('span', { class: 'tag ok', text: 'up' });
      t.title = 'A ' + iface.kind + ' interface has no carrier to report. '
        + 'Carrying traffic is what "up" means for one.';
      return t;
    }
    const t = el('span', { class: 'tag off', text: 'no carrier state' });
    t.title = 'This interface doesn’t report one. Not necessarily a fault.';
    return t;
  }
  if (st === 'DOWN') {
    // Administratively down and unplugged are different, and flags say
    // which: an interface can be UP in flags with no carrier.
    const up = (iface.flags || []).includes('UP');
    const t = el('span', { class: 'tag off', text: up ? 'no carrier' : 'down' });
    t.title = up
      ? 'Enabled, but nothing is connected.'
      : 'Not brought up.';
    return t;
  }
  return el('span', { class: 'tag guess', text: st.toLowerCase() || 'unknown' });
}

export default async function mount(ctx) {
  const { el, clear, api, fmt } = ctx;

  /* Always in the tree, empty until there is something to say. Inserting
   * and removing a node instead would make the error's position depend on
   * when it happened, and needs DOM methods the module stub does not
   * provide -- caught by ui-smoke, which runs every bundle rather than
   * reading it. */
  const problem = el('div', { class: 'err' });
  problem.hidden = true;

  /* Both tables start with a row saying they are loading.
   *
   * The page used to render its headings and two empty tables and then sit
   * there until the first fetch returned -- which is fast on the module's
   * own socket but goes through the api's proxy, and on a fresh page load
   * competes with the bundle itself being fetched and parsed. The result
   * read as a page that had finished loading and found nothing, which is
   * the wrong thing for it to say while it is still asking.
   *
   * A row rather than a spinner: it occupies the space the answer will,
   * so the table does not jump when the data arrives. */
  const loadingRow = (cols, what) =>
    el('tr', { class: 'loading-row' },
      el('td', { colspan: String(cols), class: 'dim', text: 'Reading ' + what + '\u2026' }));

  const ifaceBody = el('tbody');
  const ifaceCard = el('div', { class: 'panelcard' },
    el('div', { class: 'head' },
      el('span', { text: 'Interfaces' }),
      el('span', { class: 'spacer' }),
      el('span', { class: 'dim ifcount' })),
    el('div', { class: 'inner' },
      el('table', {},
        el('thead', {}, el('tr', {},
          el('th', { text: 'Interface' }),
          el('th', { text: 'Role' }),
          el('th', { text: 'Link' }),
          el('th', { text: 'Addresses' }),
          el('th', { class: 'right', text: 'In' }),
          el('th', { class: 'right', text: 'Out' }))),
        ifaceBody)));
  ifaceBody.append(loadingRow(6, 'the interfaces'));

  /* Devices and their connections, one card (1.124.0; devices.js): on a
   * router. A machine with no LAN of its own keeps the Connections card
   * below, which counts the network it is on by address. */
  const devCard = devicesCard(ctx);

  /* Connections, and which devices hold most of them (1.93.1). Moved here
   * from the Firewall page: every device has a Network page, and not
   * every device will have a Firewall page (design/appliances.md,
   * decision 9). Busiest hosts is what conntrack can answer honestly: it
   * knows which address opened each tracked connection. */
  const connCount = el('span', { class: 'dim' });
  const hostBody = el('tbody');
  // "the LAN" on a router; "the network" on a device on someone else's (1.120.1).
  const hostHead = el('th', { text: 'Busiest on the LAN' });
  const connCard = el('div', { class: 'panelcard' },
    el('div', { class: 'head' },
      el('span', { text: 'Connections' }),
      el('span', { class: 'spacer' }),
      connCount),
    el('div', { class: 'inner' },
      el('table', {},
        el('thead', {}, el('tr', {},
          hostHead,
          el('th', { class: 'right', text: 'Connections' }))),
        hostBody)));
  hostBody.append(loadingRow(2, 'the connection table'));

  /* Sharing, as its own section -- the mockup's "Sharing" block.
   *
   * Here rather than on the Firewall page because this is the page about
   * which interface faces which way, which is the question sharing
   * answers. The rule itself belongs to the firewall and is written
   * through its verbs (fw.sharing.*, which name this module in AlsoFor);
   * one ruleset keeps one owner, and this page asks rather than writes
   * directly.
   */
  /* Open to the network (1.95.0; design/appliances.md, decisions 9 and
   * 11): what this machine accepts, read from the firewall's rules in
   * force, one row per side on a router. Read-only; the Firewall page is
   * where it changes. */
  const openBody = el('tbody');
  const openCard = el('div', { class: 'panelcard' },
    el('div', { class: 'head' }, el('span', { text: 'Open to the network' })),
    el('div', { class: 'inner' }, el('table', {}, openBody)));
  openBody.append(loadingRow(2, 'the firewall\u2019s rules'));

  const sharingBody = el('div', { class: 'inner' });
  const sharingCard = el('div', { class: 'panelcard' },
    el('div', { class: 'head' }, el('span', { text: 'Sharing' })),
    sharingBody);

  /* No footnote here.
   *
   * It used to say "click an interface to change how it gets its address"
   * and then two sentences about rollback. The first labelled something
   * the hover already shows; the rest warned about a consequence that had
   * not happened, and the drawer says the same thing at the moment it
   * matters -- which is where it is read.
   *
   * The rule this settles, for the other pages too: a line on a page
   * should explain something ON THE SCREEN. Something that might happen
   * later belongs where it is about to.
   */

  /* The Connections card waits for the answer to "is this a router"
   * (paintSharing): on one, the Devices card says it all. */
  connCard.hidden = true;
  /* Sharing the line fairly (1.149.0, decision 228; shaping.js): under
   * the devices, whose priorities it is about; only on a router. */
  const shapeCard = shapingCard(ctx, { onChange: (st) => devCard.setShaping(st) });
  /* The page in tabs (1.156.0; decisions 252-262): what is happening --
   * the connections, by what they are for (conns.js) -- then the
   * devices, the line, and what is open to the network: the cards that
   * were stacked one under another. The old page, stacked, went at
   * 1.176.0 (decision 326). */
  const cv = connectionsView(ctx);
  // The networks besides Home (1.198.0, decisions 393-400).
  const netsCard = networksCard(ctx);
  // Which ports do what (1.213.0): the home network's, the internet's.
  const portCard = portsCard(ctx);
  const tabs = [
    { id: 'now', title: 'What\u2019s happening', nodes: [cv.node] },
    { id: 'devices', title: 'Devices', nodes: [devCard.node, shapeCard.node, connCard] },
    { id: 'line', title: 'The line', nodes: [portCard.node, ifaceCard, netsCard.node, sharingCard] },
    { id: 'open', title: 'Open to the network', nodes: [openCard] },
  ];
  const tabBar = el('div', { class: 'ptabs', role: 'tablist', 'aria-label': 'Network' });
  const panels = tabs.map((t) => el('div', { class: 'ptabpanel', role: 'tabpanel', 'aria-label': t.title }));
  const head = el('div', { class: 'hnhead nwhead' }, el('h2', { text: 'Network' }), ctx.help ? ctx.help() : null, cv.line);
  let current = 'now';
  const layout = () => {
    clear(ctx.root);
    clear(tabBar);
    tabs.forEach((t, i) => {
      tabBar.append(el('button', { type: 'button', role: 'tab', class: 'ptab', 'aria-selected': t.id === current ? 'true' : 'false',
        text: t.title, onclick: () => { current = t.id; layout(); } }));
      clear(panels[i]).append(...t.nodes);
      panels[i].hidden = t.id !== current;
    });
    if (current === 'now') cv.start(); else cv.stop();
    ctx.root.append(head, problem, tabBar, ...panels);
  };
  layout();
  shapeCard.refresh();

  /* --- interfaces -------------------------------------------------------- */

  const paintInterfaces = (interfaces, facts) => {
    const factOf = new Map((facts || []).map((f) => [f.interface, f]));

    /* Kernel-own interfaces are not shown. lo, and whatever bookkeeping
     * devices the kernel has invented, are not things anybody administers
     * -- there is nothing to decide about them and nothing this page could
     * ever offer to change. An earlier version sorted them to the bottom
     * on the theory that hiding them would prompt "where did lo go"; on a
     * real machine it just added a row of noise under the four that
     * matter. The daemon's own role inference decides what counts as
     * internal, so the page and the API cannot disagree about it. */
    const shown = (interfaces || []).filter(
      (i) => (factOf.get(i.name) || {}).role !== 'internal');

    const rank = (i) => {
      const r = (factOf.get(i.name) || {}).role;
      if (r === 'wan') return 0;
      if (r === 'lan') return 1;
      if (r === 'tunnel') return 2;
      return 3;
    };
    const sorted = shown.sort((a, b) => {
      const d = rank(a) - rank(b);
      return d !== 0 ? d : a.name.localeCompare(b.name);
    });

    ifaceCard.querySelector('.ifcount').textContent =
      sorted.length + (sorted.length === 1 ? ' interface' : ' interfaces');

    /* Keyed on the interface name so a row keeps its element across a
     * sample: without it, every five seconds this list is destroyed and
     * rebuilt under whoever is reading it, taking any text selection with
     * it. */
    ctx.list(ifaceBody, sorted, (i) => i.name,
      /* Clickable rows, like the firewall's, rather than an Edit button
       * per line. A button is a second thing to aim at in a row that is
       * already the target -- and the firewall established this pattern,
       * so a second one would mean two ways of saying "this opens".
       *
       * tabindex and role=button because a row that only responds to a
       * mouse is a row somebody navigating by keyboard cannot reach.
       */
      () => el('tr', { class: 'fwrow', tabindex: '0', role: 'button' }),
      (tr, i) => {
        const f = factOf.get(i.name);
        const addrs = (i.addresses || []).map((a) => a.addr + '/' + a.prefix);
        clear(tr).append(
          el('td', {},
            el('strong', { text: i.name }),
            i.vlan_id ? el('span', { class: 'dim', text: ' vlan ' + i.vlan_id }) : null,
            i.kind ? el('div', { class: 'dim', text: i.kind }) : null,
            // A port of the home network's bridge (1.213.1): its address is the bridge's.
            f && f.bridge ? el('div', { class: 'dim', text: 'port of ' + f.bridge }) : null),
          el('td', {}, roleTag(el, f)),
          el('td', {}, linkTag(el, i)),
          el('td', {},
            addrs.length
              ? el('div', {}, ...addrs.map((a) => el('div', { text: a })))
              : el('span', { class: 'dim', text: '\u2013' })),
          /* The total since boot, and the rate since the last poll.
           *
           * The kernel offers a cumulative counter per interface and
           * nothing else. On a machine up for days that number grows by
           * kilobytes against a total of gigabytes, so at a twenty-second
           * refresh it is indistinguishable from frozen -- which is what
           * it looked like, and the reason this was asked about.
           *
           * The rate is not invented: it is the difference between two
           * real samples over the real time between them. The first poll
           * has nothing to compare against and shows only the total,
           * which is honest rather than a zero.
           */
          el('td', { class: 'right' },
            el('div', { text: fmt.bytes(i.bytes_in) }),
            rateOf(i.name, 'in', i.bytes_in)),
          el('td', { class: 'right' },
            el('div', { text: fmt.bytes(i.bytes_out) }),
            rateOf(i.name, 'out', i.bytes_out)));

        /* Handlers set on every repaint rather than once.
         *
         * ctx.list reuses row elements across polls, so a handler bound
         * at creation would close over the interface that was in that
         * position the first time -- and the rows are sorted, so one
         * appearing or going away shuffles them. Binding here costs a
         * property assignment every few seconds and cannot go stale.
         */
        /* A tunnel is not this page's to edit.
         *
         * wg0 appears here because it is an interface and this page
         * lists interfaces -- and clicking it opened the addressing
         * editor, which would write an /etc/network/interfaces stanza
         * for something wg-quick brings up from its own configuration.
         * Two owners for one interface, and the panel offering to be the
         * second.
         *
         * `kind` comes from `ip -d`, which reports info_kind
         * "wireguard". The panel has known this all along and was not
         * looking.
         */
        const owned = i.kind === 'wireguard';
        tr.classList.toggle('notmine', owned);
        tr.title = owned
          ? 'This tunnel is configured on the VPN page'
          : 'Change ' + i.name;
        tr.onclick = owned
          ? () => { location.hash = '#m/vpn'; }
          : () => editInterface(i.name);
        tr.onkeydown = (e) => {
          /* Enter and space, which is what a button does. Space is
           * prevented because it scrolls the page otherwise, and a row
           * that jumps away while being activated is a row somebody
           * activates by accident. */
          if (e.key === 'Enter' || e.key === ' ') {
            e.preventDefault();
            /* The same target as the click. Two handlers with two
             * destinations is a row that does different things to a
             * mouse and a keyboard. */
            tr.onclick();
          }
        };
      });
  };

  /* Editing one interface.
   *
   * Opened by clicking its row. What the page shows is the kernel's view
   * -- which interfaces exist and what they are carrying -- and what the
   * drawer edits is the file's, so the stanza is fetched when the drawer
   * opens rather than held alongside the row: the two can legitimately
   * disagree, and an interface with no stanza is exactly the spare port
   * somebody is about to configure.
   */
  let configured = [];

  const editInterface = async (name) => {
    try {
      const got = await api('/interfaces');
      if (got.unavailable) throw new Error(got.unavailable);
      configured = got.interfaces || [];
      const iface = configured.find((i) => i.name === name) || null;

      openInterfaceEditor(ctx, {
        name,
        iface,
        onRender: (want) => api('/interfaces/render', { method: 'POST', body: want }),
        onApply: async (rendered) => {
          const res = await api('/interfaces/apply', {
            method: 'POST',
            body: {
              body: rendered.body,
              iface: rendered.iface,
              /* What the broker renders the file from (1.92.1); the
               * body is only compared against it. */
              interface: rendered.interface,
              note: 'changed ' + name,
            },
          });
          if (res.error) throw new Error(res.error);
          if (res.ok === false) throw new Error(res.problem || 'the change was refused');
          refresh();
        },
      });
    } catch (err) {
      fail('That interface couldn’t be read.',
        String(err && err.message ? err.message : err));
    }
  };

  /* --- clients ----------------------------------------------------------- */

  /* What the panel can tell about a device (1.91.8, internal/devid): a
   * guess at what it is and who made it, under its name. The hover says
   * what the guess came from, because it is a guess -- a device can claim
   * anything about itself. */
  /* --- sharing -----------------------------------------------------------
   *
   * A toggle, and turning it off asks first.
   *
   * A plain button was wrong here and the user said so: one click is far
   * too cheap for a change that takes the whole network off the internet.
   * Turning sharing *on* applies straight away -- restoring the normal
   * behaviour of a router needs no ceremony -- and turning it off asks,
   * naming what will happen rather than saying "are you sure".
   *
   * Every change still goes through commit-confirm underneath, so even a
   * confirmed mistake undoes itself. The confirmation is not the safety
   * net; it is there so that nobody trips the safety net by accident.
   */
  const paintSharing = (got) => {
    /* Not a router (1.96.0; design/appliances.md, decisions 2 and 13):
     * no sharing to offer and no LAN of its own, so both sections go. */
    const notRouter = !!got && got.router === false;
    sharingCard.hidden = notRouter;
    devCard.node.hidden = notRouter;
    connCard.hidden = !notRouter;
    if (notRouter) return;
    if (!got || got.unavailable) {
      clear(sharingBody).append(el('p', { class: 'lede',
        text: (got && got.unavailable) || 'Not reporting.' }));
      return;
    }

    const on = Boolean(got.sharing);

    /* The kernel's own switch, which the ruleset does not imply.
     *
     * nftables NAT rewrites packets the kernel has already decided to
     * forward. With net.ipv4.ip_forward = 0 every rule loads, this card
     * said sharing was on, and nothing routed -- which is exactly what a
     * real machine was doing. The panel sets it now, but the two can
     * still drift: an upgrade that drops a sysctl file, somebody setting
     * it by hand, a machine converted before this existed.
     *
     * `forwarding` is absent when it could not be read, and "unknown" is
     * not a warning.
     */
    const stalled = on && got.forwarding === false;

    const sub = stalled
      ? 'The rules are loaded but the kernel isn’t forwarding, so nothing '
        + 'behind this appliance can reach the internet. Turn sharing off '
        + 'and on again to set it.'
      : on
        ? (got.uplink
            ? 'Private addresses go out as ' + got.uplink + '\u2019s address '
              + '(NAT). Turning this off cuts the whole network off from the '
              + 'internet.'
            : 'Sharing is on (NAT), but nothing holds the default route, so '
              + 'there’s no uplink to share.')
        : 'NAT is off, so the network behind this appliance can’t reach the '
          + 'internet. Only this machine can.';

    clear(sharingBody).append(
      el('div', { class: 'togglerow' },
        el('div', { class: 'grow' },
          /* "Share the uplink" is what the setting does; "NAT" is what it
           * is called. The plain phrase leads because most people reading
           * this page are not looking for an acronym, and the term is in
           * the line below so somebody who is looking for it finds it --
           * rather than scanning for "NAT", not seeing it, and concluding
           * the panel cannot do it. */
          el('div', { class: 'togglelabel', text: 'Share the uplink' }),
          el('p', { class: 'dim', text: sub })),
        toggle(on)));
  };

  /* The control itself. A checkbox rather than a button, because the state
   * is what matters and a button only says what would happen next. Styled
   * as a switch in app.css; it is a real input so it is reachable by
   * keyboard and announced as a checkbox. */
  const toggle = (on) => {
    const input = el('input', { type: 'checkbox', class: 'switch' });
    input.checked = on;
    input.addEventListener('change', async () => {
      const wanted = input.checked;
      // Put back at once. The state shown must be the state the machine
      // is in, and it is not in the new one until the commit lands.
      input.checked = on;

      if (!wanted && !(await confirmStopSharing())) return;
      await setSharing(wanted);
    });
    return input;
  };

  /* Asked in the drawer rather than with confirm(), which the shell's CSP
   * and every style rule here would rather avoid -- and which gives no
   * room to say what actually happens. */
  const confirmStopSharing = () => new Promise((resolve) => {
    let answered = false;
    ctx.drawer.open('Stop sharing the uplink (NAT)?', (body) => {
      body.append(
        el('p', { class: 'lede',
          text: 'Every device on the network behind this appliance will lose '
            + 'its connection to the internet. They keep their addresses and '
            + 'can still reach each other, and this machine stays reachable.' }),
        el('p', { class: 'dim',
          text: 'You can turn it back on here at any time.' }),
        el('div', { class: 'fwactions' },
          ctx.button('Stop sharing', () => {
            answered = true;
            ctx.drawer.close();
            resolve(true);
          }, { class: 'root' }),
          ctx.button('Leave it on', () => {
            ctx.drawer.close();
          }, { class: 'quiet' })));

      // Closing the drawer any other way -- the X, the scrim, Escape --
      // is an answer too, and the answer is no.
      return () => { if (!answered) resolve(false); };
    });
  });

  const setSharing = async (next) => {
    try {
      /* One call, applied directly -- no rollback timer.
       *
       * This used to render, check and commit through the firewall's
       * commit path, so turning NAT off started a countdown somebody had
       * to answer. Wrong: commit-confirm is for changes whose failure
       * takes away your means of undoing them, and this one leaves the
       * panel exactly as reachable as it was. The confirmation before
       * turning it off is the right amount of ceremony for something you
       * can put straight back.
       */
      const got = await api('/sharing', { method: 'POST', body: { sharing: next } });
      if (got.error) throw new Error(got.error);
      if (got.ok === false) {
        throw new Error((got.problems || ['the change couldn’t be applied']).join('; '));
      }
      refreshSharing();
    } catch (err) {
      console.error('net: changing connection sharing failed', err);
      fail('Sharing couldn’t be changed.',
        String(err && err.message ? err.message : err));
    }
  };

  const refreshSharing = async () => {
    if (stopped) return;
    try {
      paintSharing(await api('/sharing'));
    } catch (err) {
      paintSharing({ unavailable: String(err && err.message ? err.message : err) });
    }
  };

  /* --- open to the network ---------------------------------------------- */

  const SIDE = { lan: 'The LAN', uplink: 'The internet', tunnel: 'The VPN', every: 'Every interface' };
  const openText = (items) => (items && items.length
    ? items.map((it) => it.name + (it.ports ? ' ' + it.ports : '')
      + (it.from ? ' (only from ' + it.from + ')' : '')).join(', ')
    : 'nothing');
  const paintOpen = (got) => {
    clear(openBody);
    if (!got || got.unavailable || !Array.isArray(got.sides)) {
      openBody.append(el('tr', {}, el('td', { colspan: '2', class: 'dim',
        text: (got && got.unavailable) || 'The firewall\u2019s rules couldn’t be read.' })));
      return;
    }
    for (const side of got.sides) {
      const who = SIDE[side.role] || side.iface || 'Other';
      openBody.append(el('tr', { class: 'openside' },
        el('td', {}, el('span', { text: who }), side.iface && side.role !== 'other'
          ? el('span', { class: 'dim', text: ' (' + side.iface + ')' }) : null),
        el('td', { text: openText(side.items) })));
    }
  };
  const refreshOpen = async () => {
    if (stopped) return;
    try {
      paintOpen(await api('/open'));
    } catch (err) {
      paintOpen({ unavailable: String(err && err.message ? err.message : err) });
    }
  };

  /* --- connections ------------------------------------------------------ */

  const paintConnections = (conn, got) => {
    /* Numbers or nothing: an answer without them says "not reporting"
     * rather than throwing and stopping the rest of the page. */
    const ok = conn && !conn.unavailable
      && typeof conn.count === 'number' && typeof conn.max === 'number';
    connCount.textContent = ok
      // toLocaleString for the thousands separator.
      ? conn.count.toLocaleString() + ' of ' + conn.max.toLocaleString()
      : ((conn && conn.unavailable) || 'not reporting');
    const hosts = (got && got.hosts) || [];
    const where = got && got.scope === 'network' ? 'the network' : 'the LAN';
    hostHead.textContent = 'Busiest on ' + where;
    if (!hosts.length) {
      clear(hostBody).append(
        el('tr', {}, el('td', { colspan: '2', class: 'dim',
          text: (got && got.unavailable)
            || 'Nothing on ' + where + ' has an open connection right now. Connections '
               + 'this machine makes itself aren’t counted here.' })));
      return;
    }
    ctx.list(hostBody, hosts, (h) => h.addr,
      () => el('tr'),
      (tr, h) => {
        clear(tr).append(
          el('td', {}, el('code', { text: h.addr })),
          el('td', { class: 'right', text: String(h.connections) }));
      });
  };

  /* Its own cadence: the host breakdown reads the whole conntrack table,
   * linear in the number of connections and tens of thousands on a busy
   * router, so it goes every fifteen seconds rather than with the clients. */
  const refreshConnections = async () => {
    if (stopped) return;
    let conn = null;
    let hosts = null;
    try {
      conn = await api('/connections');
    } catch (err) {
      conn = { unavailable: String(err && err.message ? err.message : err) };
    }
    try {
      hosts = await api('/connections/hosts');
    } catch {
      hosts = null;
    }
    paintConnections(conn, hosts);
  };

  /* --- polling ----------------------------------------------------------- */

  let stopped = false;
  const timers = [];

  /* One place for "the module is not answering", so two pollers failing at
   * once do not fight over the banner. */
  const fail = (msg, detail) => {
    clear(problem).append(
      el('span', { text: msg }),
      el('span', { class: 'hint', text: detail }));
    problem.hidden = false;
  };

  const refreshInterfaces = async () => {
    if (stopped) return;
    try {
      const ov = await api('/overview');
      if (ov.unavailable) {
        fail('The network couldn’t be read.', ov.unavailable);
      } else {
        problem.hidden = true;
        paintInterfaces(ov.interfaces, ov.facts);
      }
    } catch (err) {
      fail('The network module isn’t answering.',
        String(err && err.message ? err.message : err));
    }
  };

  const refreshPulse = async () => {
    if (stopped) return;
    try {
      devCard.paint(await api('/pulse'));
    } catch {
      /* Quiet: the interface poll above reports the module being away, and
       * two banners for one outage is one too many. */
    }
  };

  /* The panel's record of every device it has seen (/api/net-devices),
   * for the ones not online now. Not there (an older panel, no right to
   * it): the card says only who is online. */
  const refreshKnown = async () => {
    if (stopped) return;
    try {
      const got = await ctx.core('/api/net-devices');
      devCard.setKnown(got && got.devices);
    } catch {
      devCard.setKnown(null);
    }
  };

  /* Started, not awaited.
   *
   * moduleView awaits mount() before it does anything else, so awaiting the
   * first fetch here means the page's own markup -- headings, cards, the
   * loading rows written specifically to say "asking" -- does not reach the
   * screen until the fetch has already returned. The loading rows could
   * never be seen: by the time the browser had them, they were about to be
   * replaced.
   *
   * The tables are already in the document by this point, so returning
   * immediately paints them, and the fetches fill them in when they land. */
  /* The previous counter reading per interface, for a rate.
   *
   * Keyed by name and direction, with the time it was taken -- the
   * interval is nominally INTERFACES_MS but a slow fetch or a backgrounded
   * tab makes the real gap longer, and dividing by the nominal one would
   * overstate the rate exactly when the machine was busiest.
   */
  const lastCounter = new Map();

  const rateOf = (name, dir, total) => {
    const key = name + ':' + dir;
    const now = Date.now();
    const prev = lastCounter.get(key);
    lastCounter.set(key, { total, at: now });

    if (!prev || typeof total !== 'number') return null;
    const secs = (now - prev.at) / 1000;
    if (secs <= 0) return null;
    const delta = total - prev.total;
    /* A counter that went backwards means the interface was brought down
     * and up, so the kernel started again. Not a rate, and showing a
     * negative one would be worse than showing nothing. */
    if (delta < 0) return null;
    if (delta === 0) return el('div', { class: 'dim', text: 'idle' });
    return el('div', { class: 'dim', text: fmt.rate(delta / secs) });
  };

  const poll = (fn, ms) => {
    fn();
    timers.push(setInterval(fn, ms));
  };
  poll(refreshInterfaces, INTERFACES_MS);
  // Sharing changes only when somebody changes it, so it rides the slow
  // cadence rather than the client one.
  poll(refreshSharing, INTERFACES_MS);
  // The rules change only when somebody commits a change: the slow cadence.
  poll(refreshOpen, INTERFACES_MS);
  poll(netsCard.refresh, INTERFACES_MS);
  poll(portCard.refresh, INTERFACES_MS);
  poll(refreshKnown, KNOWN_MS);
  poll(refreshPulse, PULSE_MS);
  poll(refreshConnections, 15000);

  // Returned to the shell, which calls it when the page is left. Without
  // it this keeps polling behind every other view for the life of the tab.
  return () => {
    stopped = true;
    for (const t of timers) clearInterval(t);
    if (cv) cv.stop();
  };
}

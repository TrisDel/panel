/* Load every module bundle and run it against a stub page.
 *
 * node --check only parses. A const used above its declaration, a helper that
 * fell out of scope, a name that does not exist -- all parse cleanly and throw
 * the moment a browser runs them. Three of those have reached a real screen
 * now, so this exercises the code instead of reading it.
 *
 * The stub is deliberately thin. It is not a browser, and it is not trying to
 * be: it exists so that mount() and summary() actually execute.
 */
import { readdir } from 'node:fs/promises';
import { existsSync } from 'node:fs';

function makeNode(tag) {
  const node = {
    tagName: tag,
    children: [],
    style: { setProperty() {} },
    /* On className (1.120.0): a class added by script -- the row an
     * Activity line opened marked -- is there to be seen. It was four
     * no-ops, so nothing set this way could be checked. */
    classList: {
      list: () => String(node.className || '').split(/\s+/).filter(Boolean),
      add(...cs) { const l = this.list(); for (const c of cs) if (!l.includes(c)) l.push(c); node.className = l.join(' '); },
      remove(...cs) { node.className = this.list().filter((c) => !cs.includes(c)).join(' '); },
      toggle(c, on) {
        const want = on === undefined ? !this.contains(c) : Boolean(on);
        if (want) this.add(c); else this.remove(c);
        return want;
      },
      contains(c) { return this.list().includes(c); },
    },
    dataset: {},
    hidden: false,
    textContent: '',
    /* attrs, and a select whose value reflects its options.
     *
     * The stub used to carry a plain `value: ''`, so a <select> built with
     * el('option', { value, selected }) reported an empty value however it
     * was populated. That made a whole class of bug invisible here: the
     * port-forward form defaults to the uplink and tcp, and a stub run
     * showed both as empty -- indistinguishable from the form genuinely
     * failing to read its own defaults.
     *
     * setAttribute is what el() uses for a plain prop, and it is what the
     * browser reads for select.value, so recording it is enough to make
     * the two agree. */
    attrs: {},
    // `hidden` reflects, as the DOM's does (1.120.0: el()'s `hidden: true` was no hidden at all here).
    setAttribute(k, v) { this.attrs[k] = String(v); if (k === 'hidden') this.hidden = true; },
    removeAttribute(k) { delete this.attrs[k]; if (k === 'hidden') this.hidden = false; },
    getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; },
    get value() {
      if (this.tagName !== 'select') return this._value || this.attrs.value || '';
      // Options in an optgroup are the select's too (1.194.1).
      const options = this.children.flatMap((c) => (c.tagName === 'optgroup' ? c.children : [c]));
      const chosen = options.find((c) => c.selected || 'selected' in (c.attrs || {}));
      const first = options[0];
      const pick = chosen || first;
      return pick ? (pick.attrs.value !== undefined ? pick.attrs.value : '') : '';
    },
    /* And setting a select's value chooses the option, as a browser does:
     * the traffic card's picker is set that way (1.99.0). */
    set value(v) {
      this._value = String(v);
      /* The option chosen, whatever the markup said at first: a browser's
       * selectedness follows the value set, where this stub's getter also
       * reads the selected attribute -- which kept a select set to static
       * reading dhcp (1.130.0). */
      if (this.tagName === 'select') {
        for (const c of this.children.flatMap((o) => (o.tagName === 'optgroup' ? o.children : [o]))) {
          c.selected = c.attrs.value === String(v);
          if (c.selected) c.attrs.selected = 'selected'; else delete c.attrs.selected;
        }
      }
    },
    get firstChild() { return this.children[0] || null; },
    get firstElementChild() { return this.children[0] || null; },
    get childElementCount() { return this.children.length; },
    /* Recorded, not discarded.
     *
     * A handler that throws only when pressed is invisible to a test that
     * builds a view and never presses anything -- which is how a missing
     * `clientFails` (1.36.2) and a missing `wanIface` (1.44.3) both
     * shipped. The stub keeps them so the press below can happen.
     */
    _on: {},
    addEventListener(type, fn) {
      (this._on[type] = this._on[type] || []).push(fn);
    },
    removeEventListener() {},
    /* clear() empties a node with firstChild/removeChild, which the
     * module contexts never use because they get ctx.clear. */
    get firstChild() { return this.children[0] || null; },
    get firstElementChild() { return this.children[0] || null; },
    removeChild(k) { this.children = this.children.filter((c) => c !== k); return k; },
    /* As the DOM does it: this node or one inside it (1.145.0: the Wi-Fi
     * page leaves its form alone while something in it has the focus). */
    contains(other) {
      if (!other) return false;
      if (other === this) return true;
      return this.children.some((c) => c && typeof c.contains === 'function' && c.contains(other));
    },
    /* As the DOM does it: moved if it is already here, placed before ref,
     * or at the end for null. keyedList (ctx.list) orders its rows with
     * it; without it no keyed list was ever drawn with rows here (1.108.0). */
    insertBefore(node, ref) {
      this.children = this.children.filter((c) => c !== node);
      const at = ref ? this.children.indexOf(ref) : -1;
      if (at < 0) this.children.push(node);
      else this.children.splice(at, 0, node);
      return node;
    },
    /* The DOM's own append stringifies null, so `cond ? el(...) : null` handed
     * straight to it puts the word "null" on the page. el() filters; append
     * does not. Refusing it here turns that into a test failure instead of
     * something somebody notices in a screenshot. */
    append(...kids) {
      for (const k of kids) {
        if (k === null || k === undefined) {
          throw new Error('appended ' + k + ' -- the DOM renders that as text; '
            + 'filter the list or build it with el()');
        }
        if (k !== false) this.children.push(k);
      }
    },
    prepend(...kids) { for (const k of kids) if (k) this.children.unshift(k); },
    remove() {},
    /* A programmatic click, which several drawers do to a hidden file
     * input so a styled button can open the picker. A no-op rather than a
     * dispatch: in a browser this opens a file dialog, which has no
     * meaning here, and dispatching would re-enter the handler that just
     * called it. Absent, it made every such control look like a fault the
     * moment the drawer walk started reaching them. */
    click() {},
    /* A real lookup, for the same reason querySelectorAll below does one.
     *
     * This returned null unconditionally, and the firewall page does
     * `card.querySelector('.rulecount').textContent = ...` -- so every
     * mount threw a TypeError, the page caught it and drew its "not
     * answering" banner, and ui-smoke recorded the mount as fine. The
     * page could not render a single row here and nobody knew, which is
     * how a `const` used before its declaration reached a real machine
     * at 1.56.3.
     *
     * Tag, .class and tag.class -- the forms the panel actually uses. A
     * selector this cannot parse throws rather than returning null: an
     * empty answer to a question it did not understand is the exact
     * failure being fixed, and null here is indistinguishable from
     * "genuinely not present".
     */
    querySelector(sel) {
      /* A descendant selector, one step at a time: the traffic chart's
       * redraw asks for `.traffic-lbl .ceil` (reached here from 1.99.0,
       * when a card update first redrew a chart already on screen). */
      const parts = String(sel).trim().split(/\s+/);
      if (parts.length > 1) {
        for (const a of this.querySelectorAll(parts[0])) {
          const f = a.querySelector(parts.slice(1).join(' '));
          if (f) return f;
        }
        return null;
      }
      const m = /^([a-z]*)(?:\.([a-zA-Z][\w-]*))?$/.exec(sel);
      if (!m || (!m[1] && !m[2])) {
        throw new Error('the ui-smoke stub doesn’t understand the selector '
          + sel + ' -- teach it or change the markup');
      }
      const [, tag, cls] = m;
      let found = null;
      (function walk(n) {
        for (const c of n.children || []) {
          if (found || !c) continue;
          const classes = String((c.attrs && c.attrs.class) || c.className || '')
            .split(/\s+/);
          if ((!tag || c.tagName === tag) && (!cls || classes.includes(cls))) {
            found = c;
            return;
          }
          walk(c);
        }
      })(this);
      return found;
    },
    /* A real walk, not an empty list.
     *
     * This returned [] unconditionally, which meant any code branching on
     * what it found took the same branch here for ever -- the dashboard
     * chart's redraw-in-place path was invisible to this check, and a
     * check that cannot reach a branch cannot fail on it.
     *
     * Tag names only, which is all the panel asks it for. A selector this
     * does not understand returns nothing, and that is a wrong answer
     * rather than an empty one -- so it says so instead of pretending.
     */
    querySelectorAll(sel) {
      /* Tag, .class and tag.class -- the same forms querySelector above
       * understands. It was tag-only, which meant a check wanting "every
       * element with this class" had no way to ask. */
      const m = /^([a-z]*)(?:\.([a-zA-Z][\w-]*))?$/.exec(sel);
      if (!m || (!m[1] && !m[2])) {
        throw new Error('the ui-smoke stub doesn’t understand the selector '
          + sel + ' -- teach it or change the markup');
      }
      const wantTag = m[1];
      const wantCls = m[2];
      /* `tagName`, not `tag`. The stub has never had a `tag` property --
       * makeNode sets `tagName` -- so this comparison was `undefined ===
       * 'tr'` for every node and the walk returned an empty list every
       * time. The comment above describes the fix that was intended; the
       * code shipped comparing a property that does not exist, so the
       * branch it was written to reach stayed unreachable anyway.
       *
       * Found at 1.56.4 by dumping the tree and seeing every tag print as
       * `undefined`. Nothing had asserted the walk finds anything, which
       * is the same "a check that inspects nothing still passes" shape as
       * route-check skipping its own inputs. */
      const out = [];
      (function walk(n) {
        for (const c of n.children || []) {
          if (!c) continue;
          const classes = String((c.attrs && c.attrs.class) || '').split(/\s+/);
          if ((!wantTag || c.tagName === wantTag)
            && (!wantCls || classes.includes(wantCls))) out.push(c);
          walk(c);
        }
      })(this);
      return out;
    },
    scrollTo() {},
    focus() {},
  };
  return node;
}

globalThis.document = {
  createElement: makeNode,
  /* el() wraps a non-Node child in a text node, which the module path
   * never reaches because modules pass elements -- homeView passes
   * strings. */
  createTextNode: (t) => Object.assign(makeNode('#text'), { textContent: String(t) }),
  createElementNS: (_ns, tag) => makeNode(tag),
  /* A lookup returns a node, memoised per selector.
   *
   * It used to return null, on the reasoning that nothing is in a
   * document here and callers guard on it. Most do; openDrawer does not
   * -- it looks up `.drawer-body`, which the shell creates once at
   * startup, and this stub never runs that. So pressing anything that
   * opens a drawer died on the stub rather than on the code.
   *
   * Memoised because drawer state depends on the same lookup returning
   * the same element twice: open, then close, then open again.
   */
  _found: new Map(),
  getElementById(id) {
    if (!this._found.has('#' + id)) this._found.set('#' + id, makeNode('div'));
    return this._found.get('#' + id);
  },
  querySelector(sel) {
    if (!this._found.has(sel)) this._found.set(sel, makeNode('div'));
    return this._found.get(sel);
  },
  querySelectorAll: () => [],
  body: makeNode('body'),
  /* buildFrame binds Escape on the document itself. Without this the
   * frame check below fails on the stub rather than on the code. */
  addEventListener() {},
};
/* Enough window for app.js to import.
 *
 * It listens for hashchange and for the page becoming visible. The stub
 * had only scrollTo and a location, which was enough for modules -- they
 * are handed a context and touch no globals -- and not for the shell.
 * Recording the handlers rather than dropping them, so a later check can
 * fire one if it wants to.
 */
/* el() checks `kid instanceof Node` before appending, so the stub needs a
 * Node for that test to be answerable at all. Anything the stub builds is
 * one; nothing else reaches it. */
/* Node, with an instanceof that recognises the stub's own nodes.
 *
 * el() checks `kid instanceof Node` and wraps anything that fails in a
 * text node. A plain `class Node {}` fails for every object this file
 * builds, so the whole dashboard was appended as five pieces of text --
 * which is why the tree was seven nodes and there was nothing to press.
 *
 * Symbol.hasInstance rather than making makeNode extend a class: the
 * stub's nodes are object literals on purpose, and this is the one place
 * that needs to know.
 */
globalThis.Node = class Node {
  static [Symbol.hasInstance](x) {
    return !!x && typeof x === 'object' && 'tagName' in x;
  }
};

/* A fetch that answers.
 *
 * Without one the views build a skeleton and stop: every card waits on a
 * request that never settles, so the tree is seven nodes and there is
 * nothing to press. The first version of the press check reported "0
 * controls" and would have passed whatever was broken.
 *
 * It answers {} to everything. That is not a fixture of realistic data
 * and is not trying to be -- the question here is whether a handler
 * throws when pressed, and a handler that only works on populated data
 * is a handler with a bug of its own.
 */
/* Empty lists for every collection the pages iterate.
 *
 * `{}` was not enough: a view that does `for (const u of users)` throws
 * on undefined, and hardening the app against a response shape the API
 * never sends would be defending against the stub rather than against
 * reality.
 *
 * So the stub answers the shape the endpoints actually use -- named
 * collections, empty -- which exercises every "nothing here yet" path at
 * the same time.
 */
/* One item in every collection, not none.
 *
 * Empty lists exercised every "nothing here yet" path and no row
 * builders at all -- so `meta is not defined` in the accounts row
 * shipped, because no account was ever built to define it. A list page
 * with no rows tests the half of the page that has no rows in it.
 *
 * The items are the minimum each builder reads. Realism is not the
 * point: the question is whether building a row throws, and a row built
 * from sparse data is a row that has to cope with sparse data.
 */
const ONE = JSON.stringify({
  /* TWO accounts, and the second is not the signed-in one.
   *
   * There was one, with `id: 1` -- the same id adopt() gives the stub's
   * signed-in user. So `mine` was true for the only account in the list and
   * the `if (!mine)` branch never built: Disable and Delete had never been
   * constructed under test, let alone pressed. Delete shipped throwing a
   * ReferenceError on a name removed at 1.46.0, and this is the branch that
   * would have shown it.
   */
  users: [
    { id: 1, username: 'smoke', roles: ['admin'] },
    { id: 2, username: 'someone-else', display_name: 'Someone Else', roles: ['admin'] },
  ],
  accounts: [{ id: 1, username: 'smoke' }],
  roles: [{ name: 'admin', description: 'everything' }],
  modules: [], channels: [],
  clients: [{ mac: 'aa:bb:cc:dd:ee:ff', addresses: [] }],
  devices: [{ mac: 'aa:bb:cc:dd:ee:ff' }],
  interfaces: [{ name: 'eth0', addresses: [] }],
  peers: [{ public_key: 'AAAA', allowed_ips: [] }],
  rules: [{ id: 'r1', action: 'accept', chain: 'input' }],
  forwards: [{ id: 'f1', proto: 'tcp', port: 22 }],
  leases: [{ mac: 'aa:bb:cc:dd:ee:ff', address: '10.0.0.2' }],
  reservations: [{ mac: 'aa:bb:cc:dd:ee:ff', address: '10.0.0.3' }],
  blocklists: [{ id: 'b1', url: 'https://example.invalid/list' }],
  samples: [], recent: [], buckets: [],
  entries: [{ id: 1, ts: '2026-01-01T00:00:00Z', action: 'test' }],
  events: [],
  /* Nested under `model` as well as at the top level.
   *
   * The firewall page reads `got.model.rules`, and this stub carried
   * `rules` at the top level only -- so `model` was undefined, paintRules
   * took its "no model" early return, and NOT ONE TABLE ROW was ever
   * built. Every per-row path on that page was unexercised while
   * ui-smoke reported the page mounting cleanly.
   *
   * It cost a release: 1.56.3 shipped a `const` used one line above its
   * declaration, inside the row loop. `node --check` passes it (the
   * syntax is fine), `make check` passed it, and the page threw
   * "can't access lexical declaration 'at' before initialization" on
   * first paint. A mount that renders nothing is not a test of anything.
   *
   * Two rules of DIFFERENT chains, because the reorder logic is about
   * position within a chain and a single-chain fixture cannot tell a
   * correct implementation from one that ignores chains.
   */
  model: {
    rules: [
      { id: 'r1', action: 'accept', chain: 'input', proto: 'tcp', port: '443' },
      { id: 'r2', action: 'accept', chain: 'forward', in: 'eth1' },
      { id: 'r3', action: 'drop', chain: 'input', from: '10.0.0.0/8' },
    ],
    forwards: [{ id: 'f1', proto: 'tcp', port: 22, to: '10.0.0.2' }],
    nat: [], sets: [],
  },
  hits: { r1: 5, r2: 0, r3: 12 },
});

const EMPTY = ONE;

/* Modules whose main page is a table fed from the stub above. Listed rather
 * than detected, because "this page should have rows" is a fact about the
 * page and a regex over the markup would guess at it. */
const ROWED = new Map([
  /* The exact count, not merely "some".
   *
   * The firewall table is grouped by chain, one section per chain, and the
   * way that goes wrong is a chain being dropped rather than the table
   * being empty -- which a "greater than zero" assertion cannot see. The
   * stub's three rules span two chains on purpose, so a grouping that
   * loses one comes back as two.
   */
  ['fw-linux', () => reply().model.rules.length],
]);

globalThis.fetch = async () => ({
  ok: true,
  status: 200,
  headers: { get: () => 'application/json' },
  json: async () => JSON.parse(EMPTY),
  text: async () => EMPTY,
});

/* confirm() answers yes.
 *
 * Without it a guarded handler throws "confirm is not defined" on the stub
 * rather than on the code, and -- worse -- everything the guard protects
 * goes unpressed. Delete is behind one.
 */
globalThis.confirm = () => true;

globalThis.window = {
  scrollTo() {},
  location: { hash: '', pathname: '/', search: '' },
  listeners: {},
  addEventListener(ev, fn) { this.listeners[ev] = fn; },
  removeEventListener(ev) { delete this.listeners[ev]; },
  matchMedia: () => ({ matches: false, addEventListener() {}, addListener() {} }),
  requestAnimationFrame: (fn) => { fn(0); return 0; },
  cancelAnimationFrame() {},
};
globalThis.location = globalThis.window.location;

const el = (tag, attrs, ...kids) => {
  const n = makeNode(tag);
  if (attrs && attrs.text !== undefined) n.textContent = String(attrs.text);
  /* Attributes are KEPT, not dropped.
   *
   * This copied `text` and discarded everything else, so no node built
   * here ever carried a class -- which made `querySelector('.rulecount')`
   * unanswerable and every branch on a class name dead. A stub that
   * throws away the thing the markup is addressed by cannot exercise the
   * markup.
   */
  if (attrs) {
    for (const [k, v] of Object.entries(attrs)) {
      if (k === 'text' || v === undefined || v === null) continue;
      // A handler is kept where a test can press it (1.135.3), not as an attribute.
      if (typeof v === 'function') { if (k === 'onclick') n.onclick = v; continue; }
      n.attrs[k] = String(v);
      if (k === 'value') n.value = String(v); // an input's value, as a browser has it (1.138.0)
      if (k === 'class') n.className = String(v);
      if (k === 'hidden') n.hidden = Boolean(v);
    }
  }
  for (const k of kids.flat()) if (k) n.children.push(k);
  return n;
};
const clear = (n) => { n.children = []; return n; };

/* Answers every request with a shape wide enough that the code walks its whole
 * happy path: absent fields are what a stub would hand back anyway, and the
 * modules are supposed to survive those. */
let managedMode = false;
/* Whether the summary under test drew a card. Reset per module; asserted after
 * its entry points have run. */
let cardDrawn = false;

/* Shaped like the Linux daemons' answers since 0.98.0. The stub used to be the
 * union of every OpenBSD module's -- pf rules and models, unbound's reach,
 * ifconfig-style interfaces -- and those modules are gone; a stub describing
 * machines nothing talks to any more would exercise paths nothing takes. */
const reply = () => ({
  host: { hostname: 'stub', os: 'Debian GNU/Linux', release: '13', machine: 'x86_64', ncpu: 1, uptime_sec: 3600 },
  disks: [{ mount_point: '/', total_bytes: 1e9, used_pct: 40 }],
  swap: { total_bytes: 0, used_bytes: 0 },
  unavailable: null,
  pending: null,
  managed: managedMode,
  interfaces: [
    { name: 'eth0', operstate: 'UP', mtu: 1500, mac: '52:54:00:00:00:01',
      addresses: [{ family: 'inet', addr: '192.168.10.243', prefix: 24 }],
      bytes_in: 1000, bytes_out: 2000 },
    { name: 'eth1', operstate: 'DOWN', mtu: 1500, addresses: [] },
    { name: 'lo', operstate: 'UNKNOWN', mtu: 65536,
      addresses: [{ family: 'inet', addr: '127.0.0.1', prefix: 8 }] },
  ],
  facts: [
    { interface: 'eth0', role: 'wan', why: 'carries the default route', network: '192.168.10.0/24' },
    { interface: 'eth1', role: 'unused', why: 'no carrier' },
    { interface: 'lo', role: 'internal', why: 'loopback' },
  ],
  clients: [
    { mac: '52:54:00:00:00:10', interface: 'eth1', name: 'client-a',
      addresses: [{ family: 'inet', addr: '192.168.50.10' }], bytes_in: 10, bytes_out: 20 },
    { mac: '52:54:00:00:00:11', interface: 'eth1',
      addresses: [{ family: 'inet', addr: '192.168.50.11' }] },
  ],
  devices: [],
  /* A firewall model, because the page reads `got.model.rules` and this
   * stub had no `model` at all -- so paintRules took its "no model" early
   * return on every run and NOT ONE ROW was ever built. The mount was
   * reported as fine because mount() genuinely did not throw; it just drew
   * a table head and stopped.
   *
   * That is how 1.56.3 shipped a `const` used a line above its
   * declaration, inside the row loop. `node --check` sees valid syntax,
   * this saw a clean mount, and the page threw on first paint.
   *
   * Three rules across TWO chains. A single-chain fixture cannot tell a
   * reorder implementation that respects chains from one that ignores
   * them, which is the whole substance of that code.
   */
  model: {
    rules: [
      { id: 'r1', action: 'accept', chain: 'input', proto: 'tcp', port: '443',
        label: 'the panel itself' },
      { id: 'r2', action: 'accept', chain: 'forward', in: 'eth1', label: '' },
      { id: 'r3', action: 'drop', chain: 'input', from: '10.0.0.0/8',
        label: 'a rule somebody wrote' },
    ],
    forwards: [{ id: 'f1', proto: 'tcp', port: '22', to: '10.0.0.2',
      iface: 'eth0', label: 'ssh in' }],
    forward_policy: 'drop',
  },
  hits: { r1: 5, r2: 0, r3: 12 },
  /* Enough of a live read that checkLoaded finds a loaded table rather
   * than declaring the firewall absent and painting a fault banner over
   * everything below it. */
  live: { nftables: [{ table: { name: 'filter', family: 'inet' } }, { rule: {} }] },
  managed_table: 'filter',
});

/* A clock stopped at one moment (1.170.0): the household, DNS and DHCP
 * tests were written on 9 October and said "until 23:00" and "since 06:12
 * this morning" of that day, so on the 10th, or before seven in the
 * morning, they failed though nothing had changed. Stopped at noon of the
 * 9th they mean what they say on any day. */
const RealDate = Date;
const freezeClock = (at) => {
  const fixed = at.getTime();
  globalThis.Date = class extends RealDate {
    constructor(...a) { if (a.length) super(...a); else super(fixed); }
    static now() { return fixed; }
  };
  return () => { globalThis.Date = RealDate; };
};

/* A section's heading as the shell draws it (1.172.0): its words, its hue
 * as a class; headsOf reads them back, "Shares:pink", for a page's test. */
const headsOf = (root) => {
  const all = (n) => [n, ...((n && n.children) || []).flatMap(all)];
  return all(root).filter((n) => /\bkhead\b/.test(String(n.className || (n.attrs && n.attrs.class) || '')))
    .map((n) => n.children.map((c) => c.textContent).join('') + ':' + (/\bk-([a-z]+)/.exec(String(n.className || n.attrs.class)) || [])[1]).join(' | ');
};
/* Every way to an old page still drawn (1.176.0, decision 326: the old
 * pages and the old menu went): a link to a #.../old route or #m/local, or
 * a "Show the old page" button. Empty when there is none, as there should be. */
const oldWays = (root) => {
  const all = (n) => [n, ...((n && n.children) || []).flatMap(all)];
  return all(root).filter((n) => n && ((n.tagName === 'a' && /(\/old|#m\/local)$/.test(String((n.attrs && n.attrs.href) || '')))
    || (n.tagName === 'button' && /^Show the old page$/.test(n.textContent || ''))))
    .map((n) => n.tagName + ' ' + ((n.attrs && n.attrs.href) || n.textContent));
};
const ctx = (root) => ({
  root,
  el,
  clear,
  title: (text, icon, hue) => el('h3', { class: 'hnhead3 khead k-' + hue }, el('span', { text })),
  can: () => true,
  api: async () => reply(),
  on: () => () => {},
  fmt: {
    duration: (n) => String(n) + 's',
    bytes: (n) => String(n) + 'B',
    pct: (n) => String(n) + '%',
    rate: (n) => String(n * 8) + 'b/s',
    // The shell's own (1.127.0: the DNS page says since when encrypted DNS fell back).
    date: (t) => String(t),
    dateTime: (t) => String(t),
  },
  /* The shell's sparkline, the core endpoints a page may call, and the
   * drawer (1.124.0: the Network page's Devices card uses all three). */
  spark: (values, opts) => { const n = makeNode('svg'); n.values = values; n.opts = opts; return n; },
  core: async () => ({}),
  drawer: { open: (title, fill) => { const b = makeNode('div'); b.title = title; fill(b); }, close: () => {} },
  prefs: { load: async () => null, save: async () => {}, clear: async () => {} },

  /* What Home offers a summary. Present here so the card contract is exercised
   * rather than only the page contract -- the two entry points take different
   * shapes of context and only one of them was ever run. */
  setCard: () => { cardDrawn = true; },
  /* The keyed list helper. Present here for the same reason as details and
   * button: a module using what the shell offers must not fail for want of a
   * stand-in. This one really reconciles, so a module that mis-keys its rows
   * fails here rather than on the page. */
  list: (container, items, keyOf, render, update) => {
    const seen = new Map();
    for (const node of Array.from(container.children || [])) {
      if (node.dataset && node.dataset.key != null) seen.set(node.dataset.key, node);
      else container.removeChild(node); // as keyedList: not the list's, left from an older paint
    }
    /* Rows whose item went are removed, as keyedList removes them (1.199.7:
     * a search narrowing the Devices card found the stub kept them). */
    const keep = new Set(items.map((it) => String(keyOf(it))));
    for (const [k, node] of seen) if (!keep.has(k)) { container.removeChild(node); seen.delete(k); }
    for (const item of items) {
      const key = String(keyOf(item));
      if (seen.has(key)) {
        if (update) update(seen.get(key), item);
      } else {
        const node = render(item);
        node.dataset = node.dataset || {};
        node.dataset.key = key;
        /* A new node is updated too, because the real keyedList does.
         *
         * render() builds the shell and update() fills it in. This stub
         * called render() alone for a new key, so on the only paint a
         * ui-smoke run ever makes, EVERY row stayed an empty element and
         * not one line of cell-building code ran. Every module using
         * ctx.list was affected, not just the firewall.
         *
         * The real implementation carries a comment about fixing exactly
         * this -- rows blank until the next poll, which is what "the page
         * takes five seconds" turned out to be. The stub was never given
         * the same fix, so the check went on agreeing with a version of
         * keyedList that stopped existing. A stub that has drifted from
         * the thing it stands in for tests the stub. */
        if (update) update(node, item);
        container.append(node);
      }
    }
    return container;
  },
  details: (key, label, body) => {
    const n = makeNode('details');
    n.append(makeNode('summary'), body);
    return n;
  },
  /* The busy-button primitive. Present here for the same reason as details:
   * a module that uses what the shell offers must not fail for want of a
   * stand-in, and a module that hand-rolls it should be the thing that shows
   * up as different. */
  button: (label, run, opts = {}) => {
    const n = makeNode('button');
    n.textContent = label;
    n.onclick = run;
    n.className = 'btn ' + (opts.class || '');
    return n;
  },
  /* The sections' look (1.116.0): an icon, a tile of it, a hue's class. */
  icon: () => makeNode('svg'),
  tile: () => makeNode('span'),
  hue: (sec) => 'h-' + sec,
  // A QR code (1.145.0): what it was drawn from, to be looked at.
  qr: (rows, px, label) => { const n = makeNode('svg'); n.rows = rows; n.label = label; n.className = 'qrcode'; return n; },
  identity: () => {},
  vitals: () => {},
  feature: () => makeNode('div'),
  wide: () => makeNode('div'),
  modules: () => [],
});

let failed = 0;

/* The shared formatters, checked here because every module uses them and a
 * wrong one shows up as a wall of digits rather than as a crash. */
{
  const src = await import('node:fs').then((fs) => fs.readFileSync('web/app.js', 'utf8'));
  const body = src.slice(src.indexOf('const bytes ='), src.indexOf('};', src.indexOf('const bytes =')) + 2);
  const bytes = new Function(body + ' return bytes;')();
  const cases = [
    [0, '0B'], [119.12350597609563, '119B'], [995.0887797506612, '995B'],
    [4500, '4.4K'], [1048576, '1M'], [3776611, '3.6M'],
  ];
  for (const [input, want] of cases) {
    const got = bytes(input);
    if (got !== want) {
      console.error(`  FAIL bytes(${input}) = ${got}, want ${want}`);
      failed++;
    }
  }
  if (!failed) console.log('  ok   byte formatting rounds at every scale');
}

/* The modules with a page of their own: sys has none since 1.176.0 (its
 * Status page is the shell's, web/status.js). */
const dirs = (await readdir('modules', { withFileTypes: true }))
  .filter((d) => d.isDirectory() && existsSync(`modules/${d.name}/ui/index.js`)).map((d) => d.name);

for (const id of dirs) {
  const path = `../modules/${id}/ui/index.js`;
  let bundle;
  try {
    bundle = await import(path);
  } catch (err) {
    console.error(`  FAIL ${id}: bundle wouldn’t load: ${err.message}`);
    failed++;
    continue;
  }

  /* A module with no default export has no page at all.
   *
   * This loop used to skip whatever was missing, so a module exporting a named
   * mount instead of a default one passed every check here and then told the
   * person "the module bundle does not export a mount function" when they
   * opened it. The absence of a line in this output is not something anybody
   * reads; the absence has to be an error. summary was already checked this
   * way below -- default was not, and that asymmetry was the whole bug.
   */
  if (typeof bundle.default !== 'function') {
    console.error(`  FAIL ${id}: no default export, so the shell can’t mount it`);
    failed++;
  }

  cardDrawn = false;

  for (const entry of ['default', 'summary']) {
    const fn = bundle[entry];
    if (typeof fn !== 'function') continue;
    // Once for a machine the panel has not adopted, once for one it has: the
    // two render entirely different halves of the module.
    for (const managed of [false, true]) {
      managedMode = managed;
      const what = `${id}.${entry === 'default' ? 'mount' : entry}` +
        (entry === 'default' ? (managed ? ' (managed)' : ' (unmanaged)') : '');
      if (entry === 'summary' && managed) continue;
      try {
        const root = makeNode('div');
        await fn(ctx(root));
        console.log(`  ok   ${what} runs`);

        /* AND ITS FIRST PAINT DID NOT HIT THE NULL GUARD (1.91.15).
         *
         * mount() starts its first refresh without awaiting it, and every
         * page wraps its paint in try/catch and shows the error as a
         * banner. So when the append guard above threw -- which it did,
         * on the VPN page, on every run -- the throw was caught by the page
         * and nothing here ever saw it. The operator saw the result
         * instead: the word "null" above the tunnel, on a phone.
         *
         * Drained, then the page's own text is searched for the guard's
         * message or a bare null/undefined. */
        for (let i = 0; i < 5; i++) {
          await new Promise((r) => setTimeout(r, 0));
        }
        const hits = [];
        (function walk(n) {
          const t = typeof n.textContent === 'string' ? n.textContent : '';
          if (/appended null/.test(t) || /^(null|undefined)$/.test(t.trim())) {
            if (!(n.children || []).length) hits.push(t.trim());
          }
          for (const c of n.children || []) walk(c);
        })(root);
        if (hits.length) {
          console.error(`  FAIL ${what}: its first paint appended null -- `
            + `the page would show the word "null": ${hits[0]}`);
          failed++;
        }
        /* A mount that runs is not a mount that rendered.
         *
         * Pages catch their own errors and turn them into a banner, so a
         * throw inside a row loop leaves mount() returning perfectly
         * happily with an apology on screen. That is exactly what
         * happened at 1.56.3: a `const` used one line above its
         * declaration inside the rules loop, `node --check` content, this
         * check content, and the firewall page showing "the firewall
         * module is not answering" on a real machine.
         *
         * The stub feeds three rules to every page that reads a model, so
         * a page listing them must produce SOME rows. Zero rows means
         * either the page bailed early or it threw and swallowed it --
         * both are failures and neither is visible from the outside.
         *
         * Only asserted for modules whose stub data has rows to draw, and
         * only for the mount entry: summary() draws a card, not a table.
         */
        if (entry === 'default' && managed && ROWED.has(id)) {
          const wantRows = ROWED.get(id)();
          /* mount() fires its first refresh WITHOUT awaiting it -- the
           * page is meant to appear and then fill in -- so the rows do
           * not exist yet when mount returns. Drained here rather than
           * by making mount await, which would change the real
           * behaviour to suit the test. setTimeout(0) clears the
           * microtask queue the stubbed fetch resolves on; a bare
           * Promise.resolve() does not go far enough, since refresh
           * awaits several times in sequence. */
          for (let i = 0; i < 5; i++) {
            await new Promise((r) => setTimeout(r, 0));
          }
          /* KEYED rows only -- the ones ctx.list built from data.
           *
           * Counting every <tr> counts the header rows too, and those are
           * static markup that exists whether or not a single item was
           * rendered. The first version of this assertion did exactly
           * that, passed on the TDZ bug it was written for, and would
           * have shipped as a check confirming the header renders.
           *
           * ctx.list stamps dataset.key on each item it creates, so this
           * counts what the data produced and nothing else. */
          /* Or, on a page in the new look (the Firewall's, 1.162.0), the
           * rows of words it drew from the data, by the id each carries. */
          const all = [];
          (function walkAll(n) { all.push(n); for (const c of n.children || []) walkAll(c); })(root);
          const rows = root.querySelectorAll('tr')
            .filter((n) => n.dataset && n.dataset.key != null)
            .concat(all.filter((n) => n.attrs && n.attrs['data-id'] != null && /\bfwrule\b/.test(String(n.attrs.class || ''))));
          if (rows.length !== wantRows) {
            console.error(`  FAIL ${what}: built ${rows.length} rows from a `
              + `model with ${wantRows} rules. Zero means the page bailed `
              + 'out or threw inside the row loop and caught its own error; '
              + 'fewer than expected means rules are being drawn nowhere -- '
              + 'a chain section dropped, most likely');
            failed++;
          } else {
            console.log(`  ok   ${what} built ${rows.length} rows from data`);
          }
        }
      } catch (err) {
        console.error(`  FAIL ${what}: ${err.message}`);
        failed++;
      }
    }
  }

  /* A summary that never draws a card leaves a grey rectangle on Home.
   *
   * Running summary() and asserting nothing about it is what let one ship: it
   * returned an object describing a card, which is not the contract -- the
   * contract is ctx.setCard -- and returning it to nobody looks exactly like
   * success.
   *
   * Asserted here, immediately after this module's entry points have run. The
   * first attempt put it in a later loop over the same directories, where
   * cardDrawn had already been reset and no longer had anything to do with the
   * module being named -- so it reported nothing, for either answer. A check
   * placed where its evidence has expired is worse than no check.
   */
  if (typeof bundle.summary === 'function' && !cardDrawn) {
    console.error(`  FAIL ${id}: summary() drew no card, so Home shows an empty box`);
    failed++;
  }
}

/* A <details> built by hand inside a function that a live sample calls again is
 * recreated shut, so it closes itself under the reader a few seconds after they
 * opened it. ctx.details remembers the state; building one directly does not.
 *
 * Only flagged where the element is created inside a repainting function, which
 * is approximated by "the module subscribes to events at all". */
{
  const fs = await import('node:fs');
  for (const id of dirs) {
    const path = `modules/${id}/ui/index.js`;
    const text = fs.readFileSync(path, 'utf8');
    if (!text.includes('on(')) continue;
    const lines = text.split('\n');
    for (let i = 0; i < lines.length; i++) {
      if (!/el\('details'/.test(lines[i])) continue;
      console.error(`  FAIL ${path}:${i + 1} builds a <details> directly; `
        + 'use ctx.details(key, label, body) so it survives a repaint');
      failed++;
    }
  }
}

/* summary() used to be required of every module: the old Home page was
 * built from one card per module, so a bundle without one was silently
 * missing from it. The dashboard rebuilt at 0.92.0 fetches what it shows
 * directly -- its cards are not one-per-module and the summary contract
 * could not express them -- so nothing calls summary() any more. The
 * OpenBSD modules that still exported one were removed at 0.98.0.
 *
 * Requiring it here would now mean requiring dead code, so what is checked
 * instead is the thing that is still true and still matters: a bundle has
 * to export a mount, or the page is a blank rectangle. */
/* Every other .js in a module's ui directory, imported.
 *
 * index.js is mounted above, which exercises everything at module scope --
 * but a file it imports and only calls later (the firewall's editor.js,
 * whose body runs when the drawer opens) has never been executed by the
 * time mount returns. A typo in one of its helpers would ship. Importing
 * is not running it, but it does catch a syntax or import error, which is
 * the failure this cannot otherwise see.
 */
for (const id of dirs) {
  const uiDir = `modules/${id}/ui`;
  let files = [];
  try {
    files = (await readdir(uiDir)).filter((f) => f.endsWith('.js') && f !== 'index.js');
  } catch {
    continue;
  }
  for (const f of files) {
    try {
      await import(`../${uiDir}/${f}`);
      console.log(`  ok   ${id}/${f} imports`);
    } catch (err) {
      console.error(`  FAIL ${id}/${f} doesn’t import: ${err.message}`);
      failed++;
    }
  }
}

for (const id of dirs) {
  const bundle = await import(`../modules/${id}/ui/index.js`).catch(() => null);
  if (!bundle) continue;
  if (typeof bundle.default !== 'function') {
    console.error(`  FAIL ${id}: no default export, so the shell has nothing to mount`);
    failed++;
  }
}

/* web/app.js's own views, which nothing ran until now.
 *
 * The modules above are imported and mounted; app.js is not a module and
 * its views are reached only by clicking. So a view using a name that
 * does not exist passed every check and threw in the browser -- and
 * because each view appends its heading before building its cards, the
 * symptom is a page with a title and nothing else.
 *
 * That shipped at 1.28.0: the upgrade card was handed `button` and `fmt`,
 * which are the names a *module* sees. In app.js they are `busyButton`
 * and an object built inline. About came up empty -- not just the new
 * card, but the four that had been there for months.
 *
 * # WHAT THIS CATCHES, AND WHAT IT DOES NOT
 *
 * It catches anything that throws while app.js is being imported: a bad
 * import path, a syntax error, a top-level reference to something that
 * does not exist.
 *
 * It does **not** catch the 1.28.0 bug. A name used inside a view is only
 * evaluated when that view runs, and views run when somebody navigates to
 * them -- which needs a signed-in shell, not an import. Verified by
 * reintroducing the fault and watching this pass.
 *
 * Catching that would mean exporting the views so they can be called with
 * a stub container. Worth doing and not done here; recorded in HANDOVER
 * rather than left as a comment claiming more than the check delivers.
 *
 * An earlier attempt read the identifiers each view uses and asked
 * whether the file defined them. It reported two imaginary problems out
 * of six, because a regex is not a scope analyser -- the same lesson as
 * the class-check earlier in this tree.
 */
/* Every module mounted again, with everything failing.
 *
 * The stub above answers every request with a healthy machine, so only
 * the happy path ever ran -- and the failure branches are exactly where
 * the null-appends live, because they are the ones written last and
 * looked at least.
 *
 * Two shipped on one day: the DNS page and the System page both appended
 * an optional element that was null, and `element.append(null)` renders
 * the word "null" on the page. A user read
 *
 *   The machine's figures could not be read.null
 *
 * The append guard in this stub catches that -- it just never reached
 * the code. So: mount each module a second time against a stub that
 * fails, and let the same guard do its job.
 */
const failing = {
  get: async () => { throw new Error('stub failure'); },
};
for (const id of dirs) {
  const bundle = await import(`../modules/${id}/ui/index.js`).catch(() => null);
  if (!bundle || typeof bundle.default !== 'function') continue;
  const root = el('div', {});
  try {
    const stop = await bundle.default({
      ...ctx(root),
      /* Both shapes a module can meet: a request that throws, and one
       * that answers with `unavailable`. A page has to survive each. */
      api: async (path) => {
        if (String(path).includes('overview') || String(path).includes('state')) {
          return { unavailable: { collector: 'stub says no' } };
        }
        throw new Error('stub failure');
      },
    });
    if (typeof stop === 'function') stop();

    /* And nothing rendered the word "null".
     *
     * The append guard above throws on `append(null)` -- but a module
     * wraps its own paint in try/catch, so the throw is caught by the
     * module and it retries with a valid detail. The guard never gets
     * out. That is how two of these shipped on one day and a user read:
     *
     *   The machine's figures could not be read.null
     *
     * So the symptom is checked rather than the cause: after mounting
     * against a stub that fails, no text on the page may be the literal
     * word null or undefined.
     */
    const seen = [];
    (function walk(n) {
      if (typeof n.textContent === 'string' && /^(null|undefined)$/.test(n.textContent.trim())) {
        seen.push(n.textContent.trim());
      }
      for (const c of n.children || []) walk(c);
    })(root);
    if (seen.length) {
      console.error(`  FAIL ${id} renders the word "${seen[0]}" when its module is down`);
      failed++;
    } else {
      console.log(`  ok   ${id} survives everything failing`);
    }
  } catch (err) {
    console.error(`  FAIL ${id} breaks when its module is down: ${err.message}`);
    failed++;
  }
}

/* SHARING THE LINE (1.149.0, decision 228): the Network page's card says
 * what it is and offers what an administrator may do; a device's drawer
 * has its priority and a boost, which ask the panel; the list badges. */
try {
  const sh = await import('../modules/net-linux/ui/shaping.js');
  const asked = [];
  let st = { available: true, enabled: false, applied: false, down_kbit: 104000, up_kbit: 21500,
    shaped_down_kbit: 93600, shaped_up_kbit: 19350, percent: 90, devices: { 'aa:aa:aa:aa:aa:01': { level: 'high' } } };
  const c = { ...ctx(el('div', {})), can: () => true,
    core: async (path, opts) => {
      asked.push(path + ' ' + JSON.stringify((opts && opts.body) || null));
      return path === '/api/shaping' && !(opts && opts.method === 'POST') ? st : { ok: true };
    } };
  const card = sh.shapingCard(c);
  await card.refresh();
  const all = (n) => { const out = []; (function w(x) { if (!x) return; out.push(x); for (const k of x.children || []) w(k); })(n); return out; };
  const textOf = (n) => all(n).map((x) => x.textContent || '').join(' ');
  const on = all(card.node).find((n) => n.textContent === 'Switch on');
  const want = [
    [!card.node.hidden, 'the card shows on a router'],
    [textOf(card.node).includes('104 Mb/s down'), 'it says the line\'s speeds'],
    [Boolean(on), 'it offers to switch on'],
    [sh.speedWords(1500) === '1.5 Mb/s' && sh.speedWords(940) === '940 kb/s' && sh.speedWords(1200000) === '1.2 Gb/s', 'speeds read as a person says them'],
  ];
  if (on) {
    await on.onclick();
    want.push([asked.some((a) => a === '/api/shaping {"enabled":true}'), 'switching on asks the panel']);
  }
  /* 1.200.0: the trial after measuring -- the R5S's 200 Mb/s down with
   * sharing on advises uploads only, with the button; uploads only says
   * downloads aren't shaped and offers them back; 750 is fine. */
  st = { ...st, enabled: true, applied: true, down_kbit: 909000, up_kbit: 47000, shaped_down_kbit: 818100, shaped_up_kbit: 42300,
    trial: { down_kbit: 200000, up_kbit: 42000, down_core: 100, up_core: 12, advice: 'uploads' } };
  await card.refresh();
  let t = textOf(card.node);
  const upOnly = all(card.node).find((n) => n.textContent === 'Share uploads only');
  want.push([/With sharing on/.test(t) && /200 Mb\/s down · 42 Mb\/s up/.test(t) && /They reached 24% of the 818 Mb\/s it shares out/.test(t)
    && /busiest core 100% downloading, 12% uploading/.test(t), 'the trial and its advice are said: ' + t.slice(0, 600)]);
  if (upOnly) {
    asked.length = 0;
    await upOnly.onclick();
    want.push([asked.some((a) => a === '/api/shaping {"enabled":true,"uploads_only":true}'), 'uploads only asks the panel']);
  } else want.push([false, 'uploads only is offered']);
  st = { ...st, uploads_only: true };
  await card.refresh();
  t = textOf(card.node);
  want.push([/42 Mb\/s up · downloads not shaped/.test(t) && /Downloads aren’t shared out/.test(t)
    && all(card.node).some((n) => n.textContent === 'Share downloads too') && !all(card.node).some((n) => n.textContent === 'Share uploads only'),
  'uploads only is said, and downloads offered back']);
  const tw = sh.trialWords({ shaped_down_kbit: 818100, trial: { down_kbit: 750000, up_kbit: 42000, down_core: 96, up_core: 10, advice: 'fine' } });
  want.push([tw && tw.advice === 'This box keeps up with sharing on.' && sh.trialWords({}) === null, 'a box that keeps up says so']);
  st = { ...st, uploads_only: false, trial: undefined, measure: { step: 'shaped-download' } };
  await card.refresh();
  want.push([/Now the download with sharing on/.test(textOf(card.node)), 'the trial\'s step is said while it runs']);
  st = { ...st, measure: undefined };
  st = { ...st, available: false };
  await card.refresh();
  want.push([card.node.hidden, 'the card hides where nothing is routed']);
  const b = sh.priorityBadge({ devices: { x: { level: 'high', until: '2026-10-08T22:00:00Z' }, y: { level: 'low' } } }, 'x');
  want.push([b && b.text === 'Boosted' && sh.priorityBadge({ devices: { y: { level: 'low' } } }, 'y').text === 'Low'
    && sh.priorityBadge({ devices: {} }, 'z') === null, 'the list badges Boosted, High and Low']);
  const part = sh.priorityPart(c, 'aa:aa:aa:aa:aa:02', { available: true, enabled: true, devices: {} }, null);
  const boost = all(part).find((n) => n.textContent === 'Boost for 2 hours');
  if (boost) await boost.onclick({ target: boost });
  want.push([asked.some((a) => a === '/api/device-priority {"mac":"aa:aa:aa:aa:aa:02","boost_minutes":120}'), 'a boost asks the panel for two hours']);
  const bad = want.filter(([ok]) => !ok).map(([, what]) => what);
  if (bad.length) {
    console.error(`  FAIL sharing the line: not ${bad.join('; not ')}`);
    failed++;
  } else {
    console.log('  ok   sharing the line: its card, a device\'s priority and boost, and the badges');
  }
} catch (err) {
  console.error(`  FAIL sharing the line couldn’t be drawn: ${err.message}`);
  failed++;
}

try {
  /* app.js runs a lot at import: it reads the hash, starts a poll, and
   * draws. The stub above answers what it asks for; what matters here is
   * that importing it does not throw. */
  globalThis.location = { hash: '#about', pathname: '/', search: '' };
  await import('../web/app.js');
  console.log('  ok   web/app.js imports and its top level runs');
} catch (err) {
  console.error(`  FAIL web/app.js doesn’t import: ${err.message}`);
  console.error('         every page would be blank');
  failed++;
}

/* And the home view, RUN rather than imported.
 *
 * The views are the one part of app.js nothing ever executes: modules
 * are mounted above, and a view runs only when somebody navigates to it.
 * So a name used inside one throws in the browser and passes every
 * check. It has happened twice:
 *
 *   1.28.1  the upgrade card was handed `button` and `fmt`, which are
 *           the names a MODULE sees -- About came up empty
 *   1.36.2  an edit dropped `let clientFails`, so every poll threw a
 *           ReferenceError and the Clients card stayed blank
 *
 * Both were found by a user looking at a screenshot. `node --check`
 * parses without running; an undeclared name is a runtime fault.
 *
 * Home (homeView then; homeNowView since the old Home went at 1.176.0)
 * starts its polls immediately -- `every()` calls fn() before
 * setting the interval -- so this exercises every poll body's first
 * pass, which is where those references live.
 *
 * # WHAT IT STILL MISSES
 *
 * Branches gated on a permission. The stub has no grants, so
 * `can('panel.admin')` is false and the upgrade card -- which is where
 * the 1.28.1 bug lived -- is never built. Verified by reintroducing that
 * fault and watching this pass.
 *
 * Closing that means giving the stub a signed-in user with grants, which
 * is a bigger piece of scaffolding than it is worth today. Recorded
 * rather than claimed: this catches a name used in a view that always
 * runs, which is the common case and both of the shapes that have
 * actually shipped would have been caught if they had been in one.
 */
try {
  const app = await import('../web/app.js');
  /* Every view, not just the home one.
   *
   * The 1.28.1 bug was in aboutView and would have walked past a check
   * that only ran homeView -- which is what the first version of this
   * did. A gap half closed is the shape that lets the same fault back
   * in somewhere adjacent.
   */
  /* Signed in, with everything granted.
   *
   * Without this `can()` is false for every permission and each view
   * builds only its ungated half -- which is how a bare `null` in the
   * upgrade card reached a user three times while this check passed.
   * The stub's append throws on null, so reaching the branch is the
   * whole fight.
   */
  if (typeof app.adopt === 'function') {
    app.adopt({
      user: { username: 'smoke', id: 1 },
      grants: ['**'],
      csrf: 'stub',
      server: { version: 'test', uptime: 1, dev: false },
    });
  }

  /* THE FRAME, which wraps every one of the views below and which
   * nothing ran until 1.71.1.
   *
   * `buildFrame` hands its children to `root.append(...)` -- the DOM's
   * own append, not el() -- and one of them is `tapeView()`, which
   * returns null on any machine that is not in dev mode. The DOM
   * stringifies a non-Node argument, so every real appliance drew the
   * word "null" at the bottom of every page. A user found it in a
   * screenshot, which is the third time a bare null has reached one.
   *
   * The stub's append guard was written for exactly this and could not
   * fire, because buildFrame was not exported and so was never called.
   * The guard was fine; nothing reached it. Note `dev: false` in the
   * adopt() above -- the frame is built here the way an appliance builds
   * it, not the way a development box does.
   */
  if (typeof app.buildFrame !== 'function') {
    console.error('  FAIL web/app.js doesn’t export buildFrame, so nothing runs the frame');
    failed++;
  } else {
    try {
      app.buildFrame();
      console.log('  ok   the frame builds with no tape, as an appliance builds it');
    } catch (err) {
      console.error(`  FAIL buildFrame throws: ${err.message}`);
      failed++;
    }
  }

  /* maintView included. It was exported and left out of this list, so the
   * backup and restore cards -- the whole of 1.61.0 to 1.71.0 -- were
   * never run by anything. */
  const views = ['homeNowView', 'aboutView', 'accountsView', 'logsView', 'auditView', 'maintNowView', 'statusNowView',
    'modulesView', 'activityView', 'recentView', 'householdView'];
  const missing = views.filter((v) => typeof app[v] !== 'function');
  if (missing.length) {
    console.error(`  FAIL web/app.js doesn’t export ${missing.join(', ')}, so nothing runs them`);
    failed++;
  } else {
    for (const v of views) {
      const main = el('div', {});
      try {
        app[v](main);
      } catch (err) {
        console.error(`  FAIL ${v} throws: ${err.message}`);
        failed++;
      }
    }
    /* The polls are async and fire their first request immediately; a
     * tick lets a rejected promise surface as an unhandled rejection,
     * which this turns into a failure. */
    let boom = null;
    const onReject = (e) => { boom = e.reason || e; };
    process.on('unhandledRejection', onReject);
    await new Promise((r) => setTimeout(r, 50));
    process.off('unhandledRejection', onReject);
    if (boom && /isn’t defined|isn’t a function/.test(String(boom))) {
      console.error(`  FAIL a view throws when its polls run: ${boom}`);
      failed++;
    } else {
      console.log(`  ok   ${views.length} views build and their polls start`);

    /* Press everything.
     *
     * Three times now a control has shipped that could be pressed and
     * threw, or did nothing, because every check verified the data behind
     * it and none simulated a press. This walks each view's tree and
     * fires every click handler it finds.
     *
     * It cannot tell whether the RIGHT thing happened -- that needs a
     * real DOM and a server. It can tell that pressing did not throw,
     * which is the failure all three had in common.
     */
    let pressed = 0;
    let threw = null;

    /* Unhandled rejections count too.
     *
     * A handler that calls an async function WITHOUT awaiting it -- which
     * is the ordinary shape for "start this and return" -- throws into
     * nothing my try/catch can see. That is exactly how the span
     * selector's missing `wanIface` escaped this check on its first
     * version: setSpan() calls loadSpan() and returns immediately.
     */
    const onPressReject = (e) => {
      const err = String((e && e.reason) || e);
      if (/isn’t defined|isn’t a function/.test(err)) threw = err;
    };
    process.on('unhandledRejection', onPressReject);
    const press = (node) => {
      if (!node || threw) return;
      const fns = [];
      if (typeof node.onclick === 'function') fns.push(node.onclick);
      for (const fn of (node._on && node._on.click) || []) fns.push(fn);
      for (const fn of fns) {
        pressed++;
        try {
          /* Handlers are usually async, so a rejection escapes this
           * try/catch entirely and kills the process. Caught on the
           * promise as well as around the call. */
          const r = fn({ target: node, preventDefault() {}, stopPropagation() {} });
          if (r && typeof r.catch === 'function') {
            r.catch((err) => {
              if (/isn’t defined|isn’t a function/.test(String(err))) {
                threw = `${err}`;
              }
            });
          }
        } catch (err) {
          if (/isn’t defined|isn’t a function/.test(String(err))) {
            threw = `${err}`;
            return;
          }
          /* Anything else is a handler doing its job against a stub with
           * no server -- a rejected fetch, a missing element. Not what
           * this is looking for. */
        }
      }
      for (const kid of node.children || []) press(kid);
    };

    /* Awaited, because the views are async and build their tree after
     * their first fetch settles. The first version pressed immediately
     * and found nothing -- a check that reported "0 controls press
     * without throwing" and would have passed whatever was wrong. */
    for (const v of views) {
      const main = el('div', {});
      try {
        await app[v](main);
      } catch { /* the build itself is covered above */ }
      await new Promise((r) => setTimeout(r, 30));
      press(main);

      /* AND THE DRAWER, which is where half the controls in this panel
       * live.
       *
       * Every list here opens a drawer when a row is clicked, and the
       * editor inside it is not part of the view's own tree -- it is
       * filled into `.drawer-body`, which the shell creates once. So
       * pressing `main` reached rows and never reached what a row opens.
       *
       * The accounts drawer's Delete shipped throwing a ReferenceError on
       * `editing`, a name removed at 1.46.0: the confirmation appeared and
       * no request was sent. This check pressed 16 controls and passed,
       * because that button had never been built under test, and once it
       * was, it still sat somewhere nothing walked.
       *
       * Twice, because pressing a row opens the drawer and pressing what
       * is in the drawer can open another.
       */
      for (let i = 0; i < 2; i++) {
        await new Promise((r) => setTimeout(r, 20));
        press(document.querySelector('.drawer-body'));
      }
    }

    /* A tick for the rejections to surface before judging. */
    await new Promise((r) => setTimeout(r, 40));
    process.off('unhandledRejection', onPressReject);

    /* A view that renders its own error is still a broken view.
     *
     * accountsView does `refresh().catch(err => show(err.message))`,
     * which is right for a person -- and means a ReferenceError inside
     * the row builder becomes text on the page instead of an unhandled
     * rejection. "meta is not defined" shipped because every check was
     * watching for a throw that had already been caught.
     *
     * So the rendered text is read for the shapes only a programming
     * mistake produces. A real failure says "the module is not
     * answering"; nothing says "is not defined" on purpose.
     */
    const textOf = (n) => {
      let s = typeof n.textContent === 'string' ? n.textContent : '';
      for (const k of n.children || []) s += ' ' + textOf(k);
      return s;
    };
    for (const v of views) {
      const main = el('div', {});
      try {
        await app[v](main);
      } catch { /* covered above */ }
      await new Promise((r) => setTimeout(r, 30));
      const shown = textOf(main);
      const bad = /(\b\w+ isn’t defined|isn’t a function|undefined isn’t|\bNaN\b)/.exec(shown);
      if (bad) {
        console.error(`  FAIL ${v} renders a programming error: ${bad[0]}`);
        failed++;
        break;
      }
    }

    if (threw) {
      console.error(`  FAIL a control throws when pressed: ${threw}`);
      failed++;
    } else if (pressed > 0) {
      console.log(`  ok   ${pressed} controls press without throwing`);
    } else {
      /* Nothing to press, and that is reported rather than passed.
       *
       * The views build a skeleton and wait on data; against this stub
       * their cards never populate, so there are no controls in the tree.
       * A stubbed `fetch` was not enough -- api() does more than call it.
       *
       * This line exists so the check cannot quietly report success on an
       * empty tree, which is what it did when it was written. Making it
       * real needs the api layer stubbed, which is the next piece of
       * scaffolding and is not pretended to be here.
       */
      console.log('  --   no controls reached; presses aren’t being tested');
    }
    }
  }
} catch (err) {
  console.error(`  FAIL a view throws: ${err.message}`);
  failed++;
}

/* THE RESTORE CARD DRIVEN TO ITS LAST STEP.
 *
 * Every press check above builds a card and presses what is there. The
 * controls that matter most here are not there: "Restart now", "Keep it"
 * and "Undo it now" exist only inside the success branch of the apply
 * handler, three presses deep -- choose a file, Look inside, Restore this
 * backup -- so nothing had ever built them, let alone pressed them.
 *
 * `Restart now` called `restartAndWait()`, which is declared inside
 * `upgradeCard` and is not in `restoreCard`'s scope. Pressing it threw a
 * ReferenceError into an async handler, so the panel-api log showed no
 * request at all and the page did nothing. A user pressed it on a real
 * machine after a real restore and reported exactly that.
 *
 * The same shape as 1.28.1, 1.36.2 and 1.44.3: a name used inside a
 * handler, correct on the page it was copied from, undeclared where it
 * landed. `node --check` parses without running; only a press finds it.
 *
 * So this walks the card the way somebody does, with fetch answering the
 * way the appliance answers, and presses everything that appears at each
 * step.
 */
try {
  const up = await import('../web/upgrade.js');
  const root = el('div', {});
  const savedFetch = globalThis.fetch;
  /* Every request the card makes, recorded.
   *
   * "Restart now" shipped sending NOTHING: the card read `opts.api`, which
   * `maintView` does not pass, and the swallow-everything catch meant the
   * press was silent. Pressing without throwing was not enough to catch
   * that -- nothing threw. The property that matters is that a request
   * LEAVES, so it is the property asserted. */
  const asked = [];
  globalThis.fetch = async (path, init) => ({
    ok: true,
    status: 200,
    headers: { get: () => 'application/json' },
    json: async () => ({
      ok: true, from: 'a machine', panel: 'test',
      taken_at: '2026-09-17T10:00:00Z',
      differences: [], wrote: ['panel.conf', 'firewall model'],
    }),
    text: async () => '{}',
    _recorded: asked.push(String(path) + ' ' + ((init && init.method) || 'GET')),
  });

  /* restoreCard RETURNS its card rather than appending to a container, so
   * the tree to walk is the return value, not `root`. */
  let card = null;
  const nodes = () => {
    const out = [];
    (function walk(n) { if (!n) return; out.push(n); for (const c of n.children || []) walk(c); })(card);
    return out;
  };
  const labelled = (text) => nodes().find((n) => n.textContent === text) || null;

  let threw = null;
  const onReject = (e) => {
    const err = String((e && e.reason) || e);
    if (/isn’t defined|isn’t a function/.test(err)) threw = err;
  };
  process.on('unhandledRejection', onReject);

  /* Choose a file, look inside, restore -- the three presses that reach the
   * state the controls below live in. */
  const driveToFinished = async () => {
    /* EXACTLY the options `maintView` passes -- `{ csrf }` and nothing
     * else. The first version of this check added `api: async () => ({})`,
     * which the real caller does not, so it tested an arrangement that
     * exists nowhere and passed on a button that was dead on the machine. A
     * stub that is more generous than the caller proves nothing. */
    card = up.restoreCard(ctx(root), { csrf: () => 'stub' });
    const picker = nodes().find((n) => n.tagName === 'input' && n.attrs.type === 'file');
    if (!picker) throw new Error('the restore card has no file input');
    picker.files = [{ arrayBuffer: async () => new Uint8Array([1, 2, 3]) }];
    for (const fn of (picker._on && picker._on.change) || []) await fn();

    const pass = nodes().find((n) => n.tagName === 'input' && n.attrs.type === 'password');
    if (!pass) throw new Error('the restore card has no passphrase input');
    pass._value = 'abcd';

    const look = labelled('Look inside');
    if (!look) throw new Error('the restore card has no "Look inside" control');
    await look.onclick();

    const apply = labelled('Restore this backup');
    if (!apply) throw new Error('the preview didn’t offer "Restore this backup"');
    await apply.onclick();
  };

  try {
    await driveToFinished();

    /* The three that had never been built by anything. */
    const after = ['Restart now', 'Keep it', 'Undo it now'];
    const missing = after.filter((t) => !labelled(t));
    if (missing.length) {
      console.error(`  FAIL a finished restore offers no ${missing.join(', ')}`);
      failed++;
    } else {
      /* Each from a FRESH finished restore. Pressing them in sequence
       * against one card tested only the first: keeping or undoing ends
       * that state, so the next control is legitimately gone and the
       * check reported it as broken. */
      const broken = [];
      /* What each control has to ask the panel for. A control that presses
       * without throwing and sends nothing is the fault that shipped. */
      const sends = {
        'Restart now': '/api/upgrade/restart',
        'Keep it': '/api/backup/restore/confirm',
        'Undo it now': '/api/backup/restore/undo',
      };
      for (const t of after) {
        await driveToFinished();
        threw = null;
        asked.length = 0;
        try {
          await labelled(t).onclick();
        } catch (err) {
          threw = err.message;
        }
        await new Promise((r) => setTimeout(r, 20));
        if (threw) {
          broken.push(`${t} (${threw})`);
          continue;
        }
        if (!asked.some((a) => a.startsWith(sends[t]))) {
          broken.push(`${t} (pressed and sent nothing; expected ${sends[t]})`);
        }
      }
      if (broken.length) {
        console.error(`  FAIL ${broken.length} control(s) on a finished restore throw: ${broken.join('; ')}`);
        console.error('         each was pressed and sent nothing; the page does nothing');
        failed++;
      } else {
        console.log(`  ok   the restore card reaches its last step and all ${after.length} controls press`);
      }
    }
  } finally {
    process.off('unhandledRejection', onReject);
    globalThis.fetch = savedFetch;
  }
} catch (err) {
  console.error(`  FAIL the restore card can’t be driven to its last step: ${err.message}`);
  failed++;
}

/* A RESTORE ALREADY WAITING, found when the page is opened (1.146.0).
 *
 * The waiting step lived only in the page that applied the restore: a
 * reload showed the plain form with nothing to keep. Now the card asks
 * the panel and shows the waiting step -- Keep and Undo, no Restart after
 * one has happened -- with the modules the restore switches and any that
 * would not switch (decision 225). */
try {
  const up = await import('../web/upgrade.js');
  const savedFetch = globalThis.fetch;
  const state = {
    pending: { from: 'old-router', boots: 1, wrote: ['panel.conf', 'which modules are on'] },
    modules: { state: 'applied', on: ['NAS', 'Router'], off: ['VPN'], problems: { 'Wi-Fi': 'not switched: there is no radio' } },
  };
  globalThis.fetch = async () => ({ ok: true, status: 200, headers: { get: () => 'application/json' },
    json: async () => state, text: async () => '{}' });
  try {
    const card = up.restoreCard(ctx(el('div', {})), { csrf: () => 'stub' });
    card.isConnected = true;
    await new Promise((r) => setTimeout(r, 20));
    const all = [];
    (function walk(n) { if (!n) return; all.push(n); for (const c of n.children || []) walk(c); })(card);
    const text = all.map((n) => n.textContent || '').join('\n');
    const has = (t) => all.some((n) => n.textContent === t);
    const want = [
      [has('Keep it') && has('Undo it now'), 'offers Keep and Undo'],
      [!has('Restart now'), 'offers no restart once one has happened'],
      [text.includes('A restore from old-router is running and waiting to be kept.'), 'says whose restore waits'],
      [text.includes('Modules switched as the backup has them — on: NAS, Router; off: VPN.'), 'says which modules were switched'],
      [has('Wi-Fi') && has('not switched: there is no radio'), 'says which wouldn’t switch, and why'],
    ];
    const bad = want.filter(([ok]) => !ok).map(([, what]) => what);
    if (bad.length) {
      console.error(`  FAIL a waiting restore found on opening the page: not ${bad.join('; not ')}`);
      failed++;
    } else {
      console.log('  ok   a restore found waiting shows Keep, Undo and the modules it switched');
    }
  } finally {
    globalThis.fetch = savedFetch;
  }
} catch (err) {
  console.error(`  FAIL the restore card with a restore waiting: ${err.message}`);
  failed++;
}

/* THE ERROR BODY, read the two ways the panel writes it.
 *
 * The core writes `{error: {code, message}}`; a module proxying a broker
 * failure writes `{error: "..."}`. Three separate call sites read this
 * shape, and two of them read `j.error` straight into `new Error()` --
 * which stringifies the object, so a failed restore showed
 *
 *   [object Object]
 *
 * in red where the reason belonged. On the one page where the reason is
 * the whole point: the panel knew exactly what was wrong and said nothing.
 * Found in a screenshot, like the last three.
 *
 * There is one reader now. This asserts it handles both shapes and never
 * produces the stringified object, so a fourth call site cannot quietly
 * get it wrong again.
 */
try {
  const up = await import('../web/upgrade.js');
  if (typeof up.errorText !== 'function') {
    console.error('  FAIL web/upgrade.js doesn’t export errorText');
    failed++;
  } else {
    const cases = [
      ['the core shape', { error: { code: 'restore', message: 'already waiting' } }, 'already waiting'],
      ['a proxied broker string', { error: 'the tunnel is down' }, 'the tunnel is down'],
      ['a detail field', { detail: 'no space left' }, 'no space left'],
      ['an empty body', {}, 'fallback'],
      ['no body at all', null, 'fallback'],
    ];
    const bad = [];
    for (const [what, body, want] of cases) {
      const got = up.errorText(body, 'fallback');
      if (got !== want) bad.push(`${what}: expected ${JSON.stringify(want)}, got ${JSON.stringify(got)}`);
      if (String(got).includes('[object')) bad.push(`${what}: stringified the object`);
    }
    if (bad.length) {
      console.error(`  FAIL errorText mishandles ${bad.length} case(s): ${bad.join('; ')}`);
      failed++;
    } else {
      console.log(`  ok   errorText reads all ${cases.length} error-body shapes without stringifying one`);
    }
  }
} catch (err) {
  console.error(`  FAIL errorText can’t be checked: ${err.message}`);
  failed++;
}

/* The Version card's three states, which differ only in which pair of
 * version strings match.
 *
 * `previous`, `installed` and `version` can agree or disagree in ways that
 * mean quite different things, and two of the combinations have each shipped
 * a button whose label described no operation:
 *
 *   previous === version    mid-rollback; "Roll back to X" while running X
 *                           would UNDO the rollback (fixed at 1.65.1)
 *   previous === installed  after an undone upgrade; "Roll back to X" with
 *                           X already on disk is not an operation at all
 *                           (fixed at 1.72.8, found on a real machine)
 *
 * Asserted as a table because reasoning about which pair matches is exactly
 * what went wrong both times.
 */
try {
  const up = await import('../web/upgrade.js');
  const missing = ['isUndoingRollback', 'rollbackWouldDoNothing']
    .filter((f) => typeof up[f] !== 'function');
  if (missing.length) {
    console.error(`  FAIL web/upgrade.js doesn’t export ${missing.join(', ')}`);
    failed++;
  } else {
    const cases = [
      // [what, state, undoing, pointless]
      ['an ordinary upgrade, all three agree',
        { version: '2.0', installed: '2.0', previous: '1.9' }, false, false],
      ['mid-rollback: previous is the running version',
        { version: '2.0', installed: '1.9', previous: '2.0' }, true, false],
      ['an undone upgrade: previous is what is on disk',
        { version: '1.72.6', installed: '1.72.5', previous: '1.72.5' }, false, true],
      ['nothing saved at all',
        { version: '2.0', installed: '2.0' }, false, false],
      ['no state', null, false, false],
    ];
    const bad = [];
    for (const [what, st, wantUndo, wantPointless] of cases) {
      const gotUndo = up.isUndoingRollback(st);
      const gotPointless = up.rollbackWouldDoNothing(st);
      if (gotUndo !== wantUndo) {
        bad.push(`${what}: isUndoingRollback ${gotUndo}, want ${wantUndo}`);
      }
      if (gotPointless !== wantPointless) {
        bad.push(`${what}: rollbackWouldDoNothing ${gotPointless}, want ${wantPointless}`);
      }
      /* The two must never both be true: they would label the same row two
       * different ways, and whichever the card checked first would win by
       * accident rather than by decision. */
      if (gotUndo && gotPointless) {
        bad.push(`${what}: both are true, so the row's label is decided by check order`);
      }
    }
    if (bad.length) {
      console.error(`  FAIL the version states are misread in ${bad.length} case(s): ${bad.join('; ')}`);
      failed++;
    } else {
      console.log(`  ok   all ${cases.length} version states are told apart`);
    }
  }
} catch (err) {
  console.error(`  FAIL the version states can’t be checked: ${err.message}`);
  failed++;
}

/* AN INSTALL THE PAGE LOST SIGHT OF (1.109.1).
 *
 * On the Pi the call for an install gave up before the install finished,
 * the card went on offering "Install", and the second press said "there
 * is no staged release to install". After a failed install the card reads
 * the state again: the error is said, over what is true now. */
try {
  const up = await import('../web/upgrade.js');
  let installed = false;
  const staged = { version: '1.109.1', files: [], plan: { changed: ['panelctl'] } };
  const api = async (path, opts) => {
    if (String(path) === '/api/upgrade/apply') {
      installed = true;
      throw new Error('the broker didn’t answer core.upgrade.apply within 30s; it may still be doing it');
    }
    return installed
      ? { version: '1.109.0', installed: '1.109.1', previous: '1.109.0', pending: { version: '1.109.1', from: '1.109.0' } }
      : { version: '1.109.0', installed: '1.109.0', staged };
  };
  const c = ctx(el('div', {}));
  c.button = (label, run) => { const n = el('button', {}); n.textContent = label; n.onclick = run; return n; };
  const card = up.upgradeCard(c, { api, upload: async () => ({}) });
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const k of n.children || []) w(k); })(root);
    return out;
  };
  await new Promise((r) => setTimeout(r, 20));
  const install = walk(card).find((n) => n.tagName === 'button' && n.textContent === 'Install 1.109.1');
  if (!install) throw new Error('no Install button');
  await install.onclick();
  const text = walk(card).map((n) => n.textContent).join(' | ');
  const problems = [];
  if (walk(card).some((n) => n.tagName === 'button' && n.textContent === 'Install 1.109.1')) problems.push('Install is still offered');
  if (!/didn’t answer core.upgrade.apply/.test(text)) problems.push('the error isn’t said');
  if (problems.length) {
    console.error(`  FAIL an install the page lost sight of: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   after a failed install the upgrade card reads the state again');
  }
} catch (err) {
  console.error(`  FAIL an install the page lost sight of can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* ONE UPDATE FOR EVERY PANEL (1.120.0, the operator's answer): a release
 * another panel passed on is said as from it; one not fetched -- turned
 * down here, or failed -- offers to be got, and says why; Home says one is
 * ready, or why it could not be had, and nothing for one turned down. */
try {
  const up = await import('../web/upgrade.js');
  const app = await import('../web/app.js');
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const k of n.children || []) w(k); })(root);
    return out;
  };
  const texts = (n) => walk(n).map((k) => k.textContent || '').join(' | ');
  const problems = [];
  const asked = [];
  let answer = {};
  const api = async (path, opts) => {
    if (opts && opts.method === 'POST') { asked.push(path + ' ' + JSON.stringify(opts.body)); return { ok: true, version: '1.120.0' }; }
    return answer;
  };
  const c = ctx(el('div', {}));
  c.button = (label, run) => { const n = el('button', {}); n.textContent = label; n.onclick = run; return n; };
  const staged = { version: '1.120.0', files: 3, plan: { changed: ['bin/panel-api'] } };
  answer = { version: '1.119.1', installed: '1.119.1', staged, panels: { staged_from: 'raspberrypi' } };
  let card = up.upgradeCard(c, { api, upload: async () => ({}) });
  await new Promise((r) => setTimeout(r, 20));
  if (!/Version 1\.120\.0 is ready to install, from raspberrypi, which runs it\./.test(texts(card))) problems.push('staged from a panel: ' + texts(card));
  if (!walk(card).some((n) => n.tagName === 'button' && n.textContent === 'Install 1.120.0')) problems.push('no Install');

  const offer = { version: '1.120.0', from: 'raspberrypi', fingerprint: 'ab'.repeat(32), declined: true, problem: '' };
  answer = { version: '1.119.1', installed: '1.119.1', panels: { offer } };
  card = up.upgradeCard(c, { api, upload: async () => ({}) });
  await new Promise((r) => setTimeout(r, 20));
  if (!/You cleared it here, so panel won’t fetch it by itself/.test(texts(card))) problems.push('turned down: ' + texts(card));
  const get = walk(card).find((n) => n.tagName === 'button' && n.textContent === 'Get 1.120.0 from raspberrypi');
  if (!get) problems.push('no way to get it');
  else {
    await get.onclick();
    if (!asked.includes('/api/upgrade/from-panel {"fingerprint":"' + offer.fingerprint + '"}')) problems.push('getting it: ' + asked.join('; '));
  }
  if (!walk(card).some((n) => n.tagName === 'button' && n.textContent === 'Upload a release instead')) problems.push('no upload beside it');
  answer = { version: '1.119.1', installed: '1.119.1', panels: { offer: { ...offer, declined: false, problem: 'it didn’t answer' } } };
  card = up.upgradeCard(c, { api, upload: async () => ({}) });
  await new Promise((r) => setTimeout(r, 20));
  if (!/It couldn’t be fetched: it didn’t answer\./.test(texts(card))) problems.push('failed: ' + texts(card));

  // Home's look (1.176.0: what the old Home's line said, in its list).
  const look = (got) => app.homeLooks([], new Map(), got, null).find((x) => x.key === 'upgrade');
  let l = look({ version: '1.119.1', staged, panels: { staged_from: 'raspberrypi' } });
  if (!l || l.text !== 'Version 1.120.0 is ready to install' || l.where !== 'from raspberrypi' || l.href !== '#maint') problems.push('Home, staged: ' + JSON.stringify(l));
  l = look({ version: '1.119.1', panels: { offer: { ...offer, declined: false, problem: 'it didn’t answer' } } });
  if (!l || l.text !== 'Version 1.120.0 couldn’t be fetched' || l.where !== 'it didn’t answer') problems.push('Home, failed: ' + JSON.stringify(l));
  if (look({ version: '1.119.1', panels: { offer } })) problems.push('Home nags about a version turned down');
  if (look({ version: '1.120.0', pending: { version: '1.120.0' }, staged, panels: { staged_from: 'raspberrypi' } })) problems.push('Home offers while an update waits to be kept');
  if (look({ version: '1.119.1', staged })) problems.push('Home speaks of an upload of the person\u2019s own');
  if (problems.length) {
    console.error(`  FAIL one update for every panel: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   a release another panel passed on is said as from it, got when asked, and on Home');
  }
} catch (err) {
  console.error(`  FAIL one update for every panel can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* NEW VERSIONS FROM THE DOWNLOAD SITE (1.174.0; decisions 319-322): one
 * fetched from it is said as from it, here, on Maintenance and on Home;
 * the drawer has the daily look's switch, when it last looked and what it
 * found, and Check now; without an address or a key, it says so. */
try {
  const up = await import('../web/upgrade.js');
  const app = await import('../web/app.js');
  const maint = await import('../web/maint.js');
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const k of n.children || []) w(k); })(root);
    return out;
  };
  const texts = (n) => walk(n).map((k) => k.textContent || '').join(' | ');
  const problems = [];
  const asked = [];
  let answer = {};
  let checkAnswer = { ok: true, latest: '1.174.0', up_to_date: true };
  let reads = 0;
  const api = async (path, opts) => {
    if (!opts || opts.method !== 'POST') reads++;
    if (opts && opts.method === 'POST') {
      asked.push(path + ' ' + JSON.stringify(opts.body));
      return path === '/api/upgrade/check' ? checkAnswer : { ok: true };
    }
    return answer;
  };
  const c = ctx(el('div', {}));
  c.button = (label, run) => { const n = el('button', {}); n.textContent = label; n.onclick = run; return n; };
  c.fmt = { ...(c.fmt || {}), dateTime: (x) => 'on ' + x };
  const tick = () => new Promise((r) => setTimeout(r, 20));
  const staged = { version: '1.174.0', files: 3, plan: { changed: ['bin/panel-api'] } };
  const site = { on: true, address: true, checked_at: '2026-10-10T09:00:00Z', latest: '1.174.0', staged: true };
  answer = { version: '1.173.1', installed: '1.173.1', staged, site, panels: { staged_from: '' } };
  let card = up.upgradeCard(c, { api, upload: async () => ({}) });
  await tick();
  if (!/Version 1\.174\.0 is ready to install, from the download site\. Its signature was checked\./.test(texts(card))) problems.push('staged from the site: ' + texts(card));
  if (!walk(card).some((n) => n.tagName === 'button' && n.textContent === 'Install 1.174.0')) problems.push('no Install');
  if (!/Last looked \| on 2026-10-10T09:00:00Z: the newest is 1\.174\.0/.test(texts(card))) problems.push('when it looked: ' + texts(card));
  if (!/Looks for a new version on the download site/.test(texts(card))) problems.push('the switch, on: ' + texts(card));

  // The switch: off is asked for, and the card read again.
  const box = walk(card).find((n) => n.tagName === 'input');
  if (!box || box.checked !== true) problems.push('the switch isn’t on');
  else {
    box.checked = false;
    const before = reads;
    await box.onchange();
    await tick();
    if (!asked.includes('/api/upgrade/site {"on":false}')) problems.push('turning it off: ' + asked.join('; '));
    if (reads !== before + 1) problems.push('the card isn’t read again after the switch');
  }
  // Off, and nothing found yet.
  answer = { version: '1.173.1', installed: '1.173.1', site: { on: false, address: true } };
  card = up.upgradeCard(c, { api, upload: async () => ({}) });
  await tick();
  if (!/Off. panel only checks the download site when you press Check now/.test(texts(card)) || !/Last looked \| Not yet/.test(texts(card))) problems.push('off: ' + texts(card));
  if (walk(card).find((n) => n.tagName === 'input').checked !== false) problems.push('the switch is on while off');
  const check = walk(card).find((n) => n.tagName === 'button' && n.textContent === 'Check now');
  if (!check) problems.push('no Check now');
  else {
    await check.onclick();
    await tick();
    if (!asked.includes('/api/upgrade/check {}') || !/This is the newest version\./.test(texts(card))) problems.push('Check now, up to date: ' + texts(card));
    // Said once: the card read again for another reason does not say it again.
    await walk(card).find((n) => n.tagName === 'input').onchange();
    await tick();
    if (/This is the newest version/.test(texts(card))) problems.push('"the newest" said again on the next reading');
    checkAnswer = { ok: false, problem: 'the download site didn’t answer' };
    await walk(card).find((n) => n.tagName === 'button' && n.textContent === 'Check now').onclick();
    await tick();
    if (!/the download site didn’t answer/.test(texts(card)) || /This is the newest version/.test(texts(card))) problems.push('Check now, failing: ' + texts(card));
  }
  // A problem the last time it looked is said as one.
  answer = { version: '1.173.1', installed: '1.173.1', site: { on: true, address: true, checked_at: 'x', problem: 'its signature isn’t panel’s' } };
  card = up.upgradeCard(c, { api, upload: async () => ({}) });
  await tick();
  const last = walk(card).find((n) => /\bsetval\b/.test(String(n.className || (n.attrs && n.attrs.class) || '')) && /signature/.test(n.textContent || ''));
  if (!last || !/\bbad\b/.test(String(last.className || (last.attrs && last.attrs.class)))) problems.push('a problem not said as one: ' + texts(card));
  // No address, or no key: said, with no switch.
  answer = { version: '1.173.1', installed: '1.173.1', site: { on: true, address: true, unavailable: 'this build of panel carries no signing key, so it fetches nothing by itself' } };
  card = up.upgradeCard(c, { api, upload: async () => ({}) });
  await tick();
  if (!/Not looked for: this build of panel carries no signing key/.test(texts(card)) || walk(card).some((n) => n.tagName === 'input') || /Check now/.test(texts(card))) {
    problems.push('no key: ' + texts(card));
  }
  // From a panel, still said as from it.
  answer = { version: '1.173.1', installed: '1.173.1', staged, site: { on: true, address: true }, panels: { staged_from: 'raspberrypi' } };
  card = up.upgradeCard(c, { api, upload: async () => ({}) });
  await tick();
  if (!/from raspberrypi, which runs it\./.test(texts(card)) || /download site\./.test(texts(card).split('Each day')[0])) problems.push('from a panel: ' + texts(card));

  // Home, Maintenance, and what wants a look.
  if (app.homeLooks([], new Map(), { version: '1.173.1', staged, site: { ...site, staged: false }, panels: {} }, null).some((x) => x.key === 'upgrade')) {
    problems.push('Home speaks of an upload of the person\u2019s own');
  }
  const looks = app.homeLooks([], new Map(), { version: '1.173.1', staged, site, panels: {} }, null);
  if (!looks.some((x) => x.key === 'upgrade' && x.text === 'Version 1.174.0 is ready to install' && x.where === 'from the download site')) problems.push('worth a look: ' + JSON.stringify(looks));
  if (maint.versionWords({ version: '1.173.1', staged, site }).value !== '1.174.0 is ready to install, from the download site') {
    problems.push('Maintenance: ' + maint.versionWords({ version: '1.173.1', staged, site }).value);
  }
  if (up.stagedFrom({ staged, site: { staged: true }, panels: { staged_from: 'pi' } }) !== 'the download site' || up.stagedFrom({ staged, panels: { staged_from: 'pi' } }) !== 'pi'
    || up.stagedFrom({ site: { staged: true } }) !== '' || up.stagedFrom({ staged }) !== '' || up.stagedFrom(null) !== '') problems.push('stagedFrom');
  if (problems.length) {
    console.error(`  FAIL new versions from the download site: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   a version from the download site is said as from it; the daily look’s switch, when it looked, and Check now');
  }
} catch (err) {
  console.error(`  FAIL new versions from the download site can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* A FIXED ADDRESS'S DNS SERVERS (1.131.0, decision 176): the Network
 * page's interface editor has the field with the static ones; a new fixed
 * address starts with the gateway in it and follows the gateway until the
 * field is typed in; what is sent is a list; a DHCP interface sends none. */
try {
  const { openInterfaceEditor } = await import('../modules/net-linux/ui/interfaces.js');
  const walkI = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const problems = [];
  const open = async (iface) => {
    let drawn = null;
    const sent = [];
    const c = ctx(makeNode('div'));
    // As the shell's drawer does: a conditional child that is null is dropped (app.js openDrawer).
    c.drawer = { open: (title, fill) => {
      drawn = makeNode('div');
      const native = drawn.append.bind(drawn);
      drawn.append = (...kids) => native(...kids.filter(Boolean));
      fill(drawn);
    }, close: () => {} };
    openInterfaceEditor(c, { name: 'eth0', iface,
      onRender: async (want) => { sent.push(want); return { ok: false, problems: ['stop here'] }; }, onApply: async () => ({}) });
    const inputs = walkI(drawn).filter((n) => n.tagName === 'input' && (n.attrs || {}).type === 'text');
    const select = walkI(drawn).find((n) => n.tagName === 'select');
    const check = walkI(drawn).find((n) => n.tagName === 'button' && n.textContent === 'Check it');
    const fire = (n, type) => { for (const fn of (n._on && n._on[type]) || []) fn({}); };
    return { drawn, sent, inputs, select, check, fire };
  };
  // A DHCP interface made fixed: the DNS follows the gateway.
  let f = await open({ name: 'eth0', method: 'dhcp', auto: true, extra: 0 });
  const [address, , gateway, dns] = f.inputs;
  if (!dns) throw new Error('no DNS servers field (' + f.inputs.length + ' text fields)');
  if (!walkI(f.drawn).some((n) => n.textContent === 'DNS servers')) problems.push('the field isn’t labelled DNS servers');
  f.select.value = 'static';
  f.fire(f.select, "change");
  address.value = '192.168.1.5/24';
  gateway.value = '192.168.1.1';
  f.fire(gateway, 'input');
  if (dns.value !== '192.168.1.1') problems.push('the DNS didn’t follow the gateway: ' + dns.value);
  dns.value = '192.168.1.1, 9.9.9.9';
  f.fire(dns, 'input');
  gateway.value = '192.168.1.254';
  f.fire(gateway, 'input');
  if (dns.value !== '192.168.1.1, 9.9.9.9') problems.push('typed-in DNS servers were overwritten by the gateway');
  await f.check.onclick();
  if (!f.sent.length || JSON.stringify(f.sent[0].dns) !== '["192.168.1.1","9.9.9.9"]') problems.push('sent: ' + JSON.stringify(f.sent));
  // A fixed address that has its own: shown, and the gateway does not move them.
  f = await open({ name: 'eth0', method: 'static', address: '192.168.1.5/24', gateway: '192.168.1.1', dns: ['1.1.1.1'], auto: true, extra: 0 });
  if (f.inputs[3].value !== '1.1.1.1') problems.push('its own DNS not shown: ' + f.inputs[3].value);
  f.inputs[2].value = '192.168.1.254';
  f.fire(f.inputs[2], 'input');
  if (f.inputs[3].value !== '1.1.1.1') problems.push('an existing fixed address\u2019s DNS followed the gateway');
  // DHCP sends none, whatever the hidden field holds.
  f = await open({ name: 'eth0', method: 'dhcp', auto: true, extra: 0 });
  f.inputs[3].value = '1.1.1.1';
  await f.check.onclick();
  if (!f.sent.length || f.sent[0].dns.length !== 0) problems.push('DHCP sent DNS servers: ' + JSON.stringify(f.sent));
  if (problems.length) {
    console.error(`  FAIL a fixed address's DNS servers: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   a fixed address has DNS servers: the gateway at first, its own once typed, sent as a list');
  }
} catch (err) {
  console.error(`  FAIL a fixed address's DNS servers can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* DEBIAN'S UPDATES (1.129.0; decisions 167 and 168): the Maintenance
 * card's switch says when and turns it off; a run's packages are said; a
 * restart needed is a button that asks first and sends only on the second
 * press; Install now asks for it; Home says a restart is needed, or that a
 * run failed, and nothing when all is well. */
try {
  const app = await import('../web/app.js');
  const tick = () => new Promise((r) => setTimeout(r, 20));
  const walkT = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const textOf = (n) => walkT(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).join(' ');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({});
    for (const fn of (b._on && b._on.click) || []) await fn({});
  };
  const problems = [];
  let state = { auto: true, slot: '03:17', next: '2026-10-05T03:17:00Z',
    restart: { needed: true, kernel: '6.12.57+deb13-amd64', running: '6.12.48+deb13-amd64', programs: ['sshd'] },
    last: { at: '2026-10-04T03:17:00Z', by: 'the nightly updates', ok: true, summary: '2 updates installed; a restart is needed',
      installed: [{ name: 'libc6' }, { name: 'openssh-server' }] } };
  const asked = [];
  const api = async (path, opts = {}) => {
    asked.push((opts.method || 'GET') + ' ' + path + (opts.body ? ' ' + JSON.stringify(opts.body) : ''));
    if (path === '/api/os/settings') { state = { ...state, auto: opts.body.auto, next: opts.body.auto ? state.next : undefined }; return state; }
    if (path === '/api/os/restart') return { ok: true, in_seconds: 5 };
    if (path === '/api/os/install') return { ok: true };
    return state;
  };
  const card = app.osUpdatesCard({ api });
  await card.ready;
  await tick();
  const t = textOf(card);
  if (!/at 03:17/.test(t)) problems.push('no slot: ' + t);
  if (!/libc6, openssh-server/.test(t)) problems.push('the packages aren’t said: ' + t);
  if (!/a new kernel \(6\.12\.57\+deb13-amd64, running 6\.12\.48\+deb13-amd64\); sshd is still running an old copy/.test(t)) problems.push('why a restart: ' + t);
  const btn = (re) => walkT(card).find((n) => n.tagName === 'button' && re.test(n.textContent || ''));
  const restart = btn(/^Restart the machine$/);
  if (!restart) problems.push('no restart button');
  else {
    await press(restart);
    await tick();
    if (asked.some((a) => a.startsWith('POST /api/os/restart'))) problems.push('restarted on the first press');
    const yes = btn(/^Yes, restart now$/);
    if (!yes) problems.push('the first press didn’t ask: ' + textOf(card));
    else {
      await press(yes);
      await tick();
      if (!asked.some((a) => a.startsWith('POST /api/os/restart'))) problems.push('the second press sent nothing');
      // Followed in the band on every page (1.142.0), not "reload in a minute or two".
      const rb = document.querySelector('.restart-band');
      if (!rb || rb.hidden || !/Restarting the machine/.test(textOf(rb)) || /Reload this page/.test(textOf(card))) problems.push('not followed: ' + (rb && textOf(rb)) + ' / ' + textOf(card));
      app.stopFollowingRestart();
      if (!rb || !rb.hidden) problems.push('the band stayed after following stopped');
    }
  }
  const box = walkT(card).find((n) => n.tagName === 'input' && (n.attrs || {}).type === 'checkbox')
    || walkT(card).find((n) => n.tagName === 'input');
  if (!box || !box.checked) problems.push('the switch isn’t on');
  else {
    box.checked = false;
    await box.onchange();
    await tick();
    if (!asked.includes('POST /api/os/settings {"auto":false}')) problems.push('switching off sent ' + asked.join('; '));
    if (!/Off: Debian.s updates only install when you press Install now/.test(textOf(card))) problems.push('off not said: ' + textOf(card));
  }
  const now = btn(/^Install now$/);
  if (!now) problems.push('no Install now');
  else {
    await press(now);
    await tick();
    if (!asked.some((a) => a.startsWith('POST /api/os/install'))) problems.push('Install now sent nothing');
  }
  // Home's look (1.176.0: what the old Home's line said, in its list).
  const osLook = (got) => app.homeLooks([], new Map(), null, got).find((x) => x.key === 'os');
  let ol = osLook(state);
  if (!ol || ol.text !== 'Debian\u2019s updates need a restart to finish' || ol.href !== '#maint') problems.push('Home, restart: ' + JSON.stringify(ol));
  ol = osLook({ auto: true, restart: { needed: false }, last: { ok: false, problem: 'Debian\u2019s lists couldn’t be read' } });
  if (!ol || ol.text !== 'Debian\u2019s updates couldn’t be installed' || ol.where !== 'Debian\u2019s lists couldn’t be read') problems.push('Home, failed: ' + JSON.stringify(ol));
  if (osLook({ auto: true, restart: { needed: false }, last: { ok: true } })) problems.push('Home speaks when all is well');
  if (problems.length) {
    console.error(`  FAIL Debian's updates: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   Debian\u2019s updates: the switch, the packages, a restart asked twice, Install now, and Home');
  }
} catch (err) {
  console.error(`  FAIL Debian's updates can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* THE PANEL'S NAME (1.150.0, decisions 232 and 236): none, then the name
 * row opens the drawer that sets it; the token goes once and is never
 * shown; the certificate's end, a failure's words, Renew, and Remove asked
 * twice. */
try {
  const app = await import('../web/app.js');
  const tick = () => new Promise((r) => setTimeout(r, 20));
  const walkT = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const textOf = (n) => walkT(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).join(' ');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({ target: b });
    for (const fn of (b._on && b._on.click) || []) await fn({ target: b });
  };
  const problems = [];
  let st = { name: '', has_token: false, working: false };
  const asked = [];
  const api = async (path, opts = {}) => {
    asked.push((opts.method || 'GET') + ' ' + path + (opts.body ? ' ' + JSON.stringify(opts.body) : ''));
    if (path === '/api/certificate' && opts.method === 'POST') {
      if (!opts.body.token && !st.has_token) return { ok: false, problem: 'Cloudflare’s API token is needed' };
      st = { name: opts.body.name, email: opts.body.email, has_token: true, working: false, not_after: '2027-01-06T10:00:00Z' };
      return { ok: true };
    }
    if (path === '/api/certificate/renew') return { ok: true };
    if (path === '/api/certificate/remove') { st = { name: '', has_token: false, working: false }; return { ok: true }; }
    return st;
  };
  const card = app.certNameCard({ api });
  await card.ready;
  await tick();
  if (!/Name None: you reach panel by its address/.test(textOf(card))) problems.push('no name: ' + textOf(card));
  const nameRow = walkT(card).find((n) => (n.attrs || {}).role === 'button');
  if (!nameRow) problems.push('the name row can’t be clicked');
  else {
    await press(nameRow);
    await tick();
    const d = document.querySelector('.drawer-body');
    const inputs = walkT(d).filter((n) => n.tagName === 'input');
    const tokenBox = inputs.find((n) => (n.attrs || {}).type === 'password');
    if (inputs.length !== 3 || !tokenBox) problems.push('the drawer asks for ' + inputs.length + ' things');
    else {
      inputs[0].value = 'home.example.com';
      inputs[1].value = 'robin@example.com';
      tokenBox.value = 'tok-secret';
      const save = walkT(d).find((n) => n.tagName === 'button' && /^Name it$/.test(n.textContent || ''));
      if (!save) problems.push('no Name it: ' + textOf(d));
      else {
        await press(save);
        await tick();
        if (!asked.includes('POST /api/certificate {"name":"home.example.com","email":"robin@example.com","token":"tok-secret"}')) problems.push('saving sent ' + asked.join('; '));
      }
    }
  }
  let t = textOf(card);
  if (!/home\.example\.com/.test(t) || !/Let.s Encrypt.s, until/.test(t) || /tok-secret/.test(t)) problems.push('named: ' + t);
  // Opened again: the token is not filled in, only said to be kept.
  await press(nameRow && walkT(card).find((n) => (n.attrs || {}).role === 'button'));
  await tick();
  let d = document.querySelector('.drawer-body');
  const again = walkT(d).find((n) => n.tagName === 'input' && (n.attrs || {}).type === 'password');
  if (!again || again.value || !/kept/.test((again.attrs || {}).placeholder || '')) problems.push('the kept token: ' + JSON.stringify(again && again.attrs));
  const renew = walkT(card).find((n) => n.tagName === 'button' && /^Renew now$/.test(n.textContent || ''));
  if (!renew) problems.push('no Renew now');
  else { await press(renew); await tick(); if (!asked.some((a) => a.startsWith('POST /api/certificate/renew'))) problems.push('Renew sent nothing'); }
  st = { ...st, problem: 'the challenge failed: no TXT record found' };
  await card.ready; card.ready = null;
  const re = app.certNameCard({ api });
  await re.ready; await tick();
  if (!/The last try failed: the challenge failed/.test(textOf(re))) problems.push('a failure: ' + textOf(re));
  st = { ...st, problem: undefined, working: true };
  const busy = app.certNameCard({ api });
  await busy.ready; await tick();
  if (!/Being asked for/.test(textOf(busy)) || walkT(busy).some((n) => n.tagName === 'button' && /Renew/.test(n.textContent || ''))) problems.push('while asking: ' + textOf(busy));
  st = { ...st, working: false };
  d = document.querySelector('.drawer-body');
  const rm = walkT(d).find((n) => n.tagName === 'button' && /^Remove the name$/.test(n.textContent || ''));
  if (!rm) problems.push('no Remove: ' + textOf(d));
  else {
    await press(rm);
    if (asked.some((a) => a.startsWith('POST /api/certificate/remove'))) problems.push('removed on the first press');
    await press(rm);
    await tick();
    if (!asked.some((a) => a.startsWith('POST /api/certificate/remove'))) problems.push('the second press sent nothing');
  }
  if (problems.length) {
    console.error(`  FAIL the panel's name: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the panel’s name: set from its row, the token never shown, the certificate, a failure, Renew, Remove asked twice');
  }
} catch (err) {
  console.error(`  FAIL the panel's name can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* THE RELAY (1.151.0, decisions 238-243): none, its row opens the drawer
 * that joins with a code; joined, connected, From outside switched on and
 * said; a refusal said and the switch back off; Leave asked twice. */
try {
  const app = await import('../web/app.js');
  const tick = () => new Promise((r) => setTimeout(r, 20));
  const walkT = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const textOf = (n) => walkT(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).join(' ');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({ target: b });
    for (const fn of (b._on && b._on.click) || []) await fn({ target: b });
  };
  const problems = [];
  let st = { joined: false, name: 'home.example.com', key: '3F9A-12C0-77DE-B412' };
  let refuse = false;
  const asked = [];
  const api = async (path, opts = {}) => {
    asked.push((opts.method || 'GET') + ' ' + path + (opts.body ? ' ' + JSON.stringify(opts.body) : ''));
    if (path === '/api/relay/join') {
      st = { ...st, joined: true, relay: 'relay.example.com', joined_at: '2026-10-08T10:00:00Z', connected: true,
        since: '2026-10-08T10:00:05Z', outside: false };
      return st;
    }
    if (path === '/api/relay/outside') {
      if (refuse) throw new Error('the name couldn’t be pointed at the relay: Cloudflare: refused');
      st = { ...st, outside: opts.body.on };
      return st;
    }
    if (path === '/api/relay/leave') { st = { joined: false, name: st.name, key: st.key }; return st; }
    if (path === '/api/relay/unblock') { st = { ...st, blocked: [] }; return st; }
    return st;
  };
  const card = app.relayCard({ api });
  await card.ready;
  await tick();
  if (!/Relay None\. Join one with the code that panel-relay code prints/.test(textOf(card))) problems.push('none: ' + textOf(card));
  const row = () => walkT(card).find((n) => (n.attrs || {}).role === 'button');
  await press(row());
  await tick();
  let d = document.querySelector('.drawer-body');
  const input = walkT(d).find((n) => n.tagName === 'input');
  const join = walkT(d).find((n) => n.tagName === 'button' && /^Join$/.test(n.textContent || ''));
  if (!input || !join) problems.push('the join drawer: ' + textOf(d));
  else {
    input.value = ' relay.example.com/K7QM-2XWD-9FPA-ZT3R ';
    await press(join);
    await tick();
    if (!asked.includes('POST /api/relay/join {"code":"relay.example.com/K7QM-2XWD-9FPA-ZT3R"}')) problems.push('joining sent ' + asked.join('; '));
  }
  let t = textOf(card);
  if (!/Relay relay\.example\.com/.test(t) || !/Connected since/.test(t) || !/Off: from outside, you can only reach panel through your VPN/.test(t)) problems.push('joined: ' + t);
  if (/second factor/.test(t)) problems.push('a second factor said with nobody without one: ' + t);
  st = { ...st, without_second_factor: ['watcher', 'anna'] };
  const named = app.relayCard({ api });
  await named.ready; await tick();
  if (!/From outside, you need a second factor to sign in\. watcher, anna have none, so they can sign in only at home or through your VPN\./.test(textOf(named))) problems.push('who has none: ' + textOf(named));
  st = { ...st, without_second_factor: ['watcher'] };
  const one = app.relayCard({ api });
  await one.ready; await tick();
  if (!/watcher has none, so it can sign in only at home/.test(textOf(one))) problems.push('one has none: ' + textOf(one));
  st = { ...st, without_second_factor: [] };
  // Blocked at the relay (1.153.0): said, and let through from its drawer.
  st = { ...st, blocked: [{ address: '203.0.113.9', until: '2026-10-08T15:42:00Z' }, { address: '198.51.100.4', until: '2026-10-08T16:00:00Z' }] };
  const blockedCard = app.relayCard({ api });
  await blockedCard.ready; await tick();
  if (!/Blocked 203\.0\.113\.9 until .* and 1 more/.test(textOf(blockedCard))) problems.push('blocked: ' + textOf(blockedCard));
  const brow = walkT(blockedCard).find((n) => (n.attrs || {}).title === 'Blocked at the relay');
  if (!brow) problems.push('the blocked row can’t be clicked');
  else {
    await press(brow);
    await tick();
    const bd = document.querySelector('.drawer-body');
    const through = walkT(bd).find((n) => n.tagName === 'button' && /^Let it through$/.test(n.textContent || ''));
    if (!through || !/198\.51\.100\.4/.test(textOf(bd))) problems.push('the blocked drawer: ' + textOf(bd));
    else {
      await press(through);
      await tick();
      if (!asked.some((a) => a.startsWith('POST /api/relay/unblock') && a.includes('203.0.113.9'))) problems.push('letting through sent ' + asked.join('; '));
      if (/Blocked/.test(textOf(blockedCard))) problems.push('still blocked after: ' + textOf(blockedCard));
    }
  }
  st = { ...st, blocked: [] };
  const box = () => walkT(card).find((n) => n.tagName === 'input');
  let b = box();
  if (!b || b.checked || b.disabled) problems.push('the switch: ' + JSON.stringify(b && { c: b.checked, d: b.disabled }));
  else {
    b.checked = true;
    await b.onchange();
    await tick();
    if (!asked.includes('POST /api/relay/outside {"on":true}')) problems.push('switching on sent ' + asked.join('; '));
    if (!/On: https:\/\/home\.example\.com works from anywhere/.test(textOf(card)) || !box().checked) problems.push('on: ' + textOf(card));
    // Off, then on again refused: said, and the switch back off.
    b = box();
    b.checked = false;
    await b.onchange();
    await tick();
    refuse = true;
    b = box();
    b.checked = true;
    await b.onchange();
    await tick();
    if (!/Cloudflare: refused/.test(textOf(card)) || box().checked) problems.push('refused: ' + textOf(card));
  }
  // Held on the relay (1.166.0): off, said whose doing, and not to be switched on here.
  st = { ...st, outside: true, held: 'From outside is switched off for this panel on the relay' };
  const held = app.relayCard({ api });
  await held.ready; await tick();
  const hb = walkT(held).find((n) => n.tagName === 'input');
  if (!/Off: whoever runs the relay switched it off there\. Ask them to allow it again/.test(textOf(held)) || /On: https/.test(textOf(held))
    || !hb || hb.checked || !hb.disabled) problems.push('held: ' + textOf(held) + ' ' + JSON.stringify(hb && { c: hb.checked, d: hb.disabled }));
  st = { ...st, outside: false, held: undefined };
  // Not connected: why, and the switch cannot be pressed.
  st = { ...st, connected: false, problem: 'dial tcp: connection refused' };
  const down = app.relayCard({ api });
  await down.ready; await tick();
  const db = walkT(down).find((n) => n.tagName === 'input');
  if (!/Not connected: dial tcp: connection refused/.test(textOf(down)) || !db || !db.disabled) problems.push('down: ' + textOf(down));
  st = { ...st, connected: true, problem: undefined };
  await press(row());
  await tick();
  d = document.querySelector('.drawer-body');
  const leave = walkT(d).find((n) => n.tagName === 'button' && /^Leave the relay$/.test(n.textContent || ''));
  if (!leave) problems.push('no Leave: ' + textOf(d));
  else {
    await press(leave);
    if (asked.some((a) => a.startsWith('POST /api/relay/leave'))) problems.push('left on the first press');
    await press(leave);
    await tick();
    if (!asked.some((a) => a.startsWith('POST /api/relay/leave'))) problems.push('the second press sent nothing');
    if (!/Relay None/.test(textOf(card))) problems.push('after leaving: ' + textOf(card));
  }
  // Paired through the relay: said so, and its host is its name.
  if (app.peerWhere('relay:office.example.com') !== 'through the relay' || app.peerHost('relay:office.example.com') !== 'office.example.com'
    || app.peerHost('[fd00::1]:443') !== 'fd00::1' || app.peerHost('10.0.5.2:443') !== '10.0.5.2') problems.push('where a panel is');
  if (problems.length) {
    console.error(`  FAIL the relay: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the relay: joined from its row, From outside on and off, a refusal said, held on the relay said, not connected said, Leave asked twice');
  }
} catch (err) {
  console.error(`  FAIL the relay can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* SEEN THROUGH ANOTHER PANEL (1.177.0; decisions 334-336): their own
 * section, through whom and how far, seeing only -- no revoking, no
 * accounts -- and "Pair directly" for one on this network, sending the
 * address it was found at. */
{
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  const asked = [];
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    asked.push(method + ' ' + path + ' ' + ((init && init.body) || ''));
    let body = {};
    if (String(path) === '/api/fleet') {
      body = { self: { name: 'home', fingerprint: 'aaaa', short: 'AAAA', version: '1.177.0' },
        paired: [{ fingerprint: 'bbbb', short: 'BBBB', name: 'router', address: '10.0.0.1:443', version: '1.177.0', online: true, share: 'see' }],
        seen: [{ fingerprint: 'cccc', short: 'CCCC', name: 'nas', via: 'router', hops: 2, version: '1.177.0', online: true, share: 'see',
          modules: [{ id: 'nas', name: 'NAS' }], status: { level: 'good', title: 'Everything is working' }, pair_address: '10.0.0.5:443' },
        { fingerprint: 'dddd', short: 'DDDD', name: 'cabin', via: 'router', hops: 3, share: 'see' }],
        found: [], code: null };
    }
    if (String(path) === '/api/fleet/pair') body = { ok: true, name: 'nas' };
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  const tick = (ms = 30) => new Promise((r) => setTimeout(r, ms));
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const texts = (n) => walk(n).map((k) => k.textContent).join(' | ');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({});
    for (const fn of (b._on && b._on.click) || []) await fn({});
  };
  const problems = [];
  try {
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    const main = el('div', {});
    await app.panelsView(main);
    await tick();
    const t = texts(main);
    if (!/Seen through another panel/.test(t)) problems.push('no section: ' + t);
    if (!/nas[^]*Everything is working[^]*version 1\.177\.0 · NAS[^]*Through router · key CCCC · answering now/.test(t)) problems.push('the nas: ' + t);
    if (!/cabin[^]*Through router, 3 panels away · key DDDD · not heard from yet/.test(t)) problems.push('the cabin: ' + t);
    const labels = walk(main).filter((n) => n.tagName === 'button').map((n) => (n.attrs || {})['aria-label'] || n.textContent);
    if (labels.some((l) => /Revoke the pairing with (nas|cabin)|Share accounts with (nas|cabin)/.test(l))) problems.push('more than seeing offered: ' + labels);
    if (labels.includes('Pair with cabin directly')) problems.push('a direct pairing offered with nowhere to reach it');
    const pair = walk(main).find((n) => n.tagName === 'button' && (n.attrs || {})['aria-label'] === 'Pair with nas directly');
    if (!pair) problems.push('no Pair directly: ' + labels);
    else {
      await press(pair);
      await tick();
      const input = walk(main).find((n) => n.tagName === 'input');
      const go = walk(main).find((n) => n.tagName === 'button' && n.textContent === 'Pair');
      if (!input || !go) problems.push('no code to type');
      else {
        input.value = 'K7QM-2XWD-9F';
        await press(go);
        await tick();
        if (!asked.some((a) => a.startsWith('POST /api/fleet/pair') && a.includes('"address":"10.0.0.5:443"') && a.includes('"fingerprint":"cccc"'))) {
          problems.push('pairing sent ' + asked.join('; '));
        }
      }
    }
  } catch (err) {
    problems.push(err.stack || err.message);
  } finally {
    try { window.listeners.hashchange(); } catch { /* cleanup ran */ }
    globalThis.fetch = savedFetch;
  }
  if (problems.length) {
    console.error(`  FAIL panels seen through another: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   panels seen through another: their section, through whom and how far, seeing only, and paired directly when on the network');
  }
}

/* THE PANELS PAGE, THROUGH THE RELAY (1.151.0): a panel paired through
 * the relay, and one found there, each said to be through the relay
 * rather than by a made-up address; pairing with the one found sends its
 * relay address and key. */
{
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  const asked = [];
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    asked.push(method + ' ' + path + ' ' + ((init && init.body) || ''));
    let body = {};
    if (String(path) === '/api/fleet') {
      body = { self: { name: 'home', fingerprint: 'aaaa', short: 'AAAA', version: '1.151.0' },
        paired: [{ fingerprint: 'bbbb', short: 'BBBB', name: 'office', address: 'relay:office.example.com', version: '1.151.0', online: true, share: 'see' }],
        found: [{ fingerprint: 'cccc', short: 'CCCC', name: 'shop.example.com', address: 'relay:shop.example.com', online: true, interface: 'the relay' }],
        code: null };
    }
    if (String(path) === '/api/fleet/pair') body = { ok: true, name: 'shop' };
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  const tick = (ms = 30) => new Promise((r) => setTimeout(r, ms));
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const texts = (n) => walk(n).map((k) => k.textContent).join(' | ');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({});
    for (const fn of (b._on && b._on.click) || []) await fn({});
  };
  const problems = [];
  try {
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    const main = el('div', {});
    await app.panelsView(main);
    await tick();
    const t = texts(main);
    if (!/office[^]*through the relay · version 1\.151\.0/.test(t)) problems.push('the paired one: ' + t);
    if (!/shop\.example\.com[^]*through the relay/.test(t) || /relay:shop/.test(t) || /on the relay/.test(t)) problems.push('the found one: ' + t);
    const pair = walk(main).find((n) => n.tagName === 'button' && (n.attrs || {})['aria-label'] === 'Pair with shop.example.com');
    if (!pair) problems.push('no Pair for the one found');
    else {
      await press(pair);
      await tick();
      const input = walk(main).find((n) => n.tagName === 'input');
      const go = walk(main).find((n) => n.tagName === 'button' && n.textContent === 'Pair');
      if (!input || !go) problems.push('no code to type');
      else {
        input.value = 'K7QM-2XWD-9F';
        await press(go);
        await tick();
        if (!asked.some((a) => a.startsWith('POST /api/fleet/pair') && a.includes('"address":"relay:shop.example.com"') && a.includes('"fingerprint":"cccc"'))) {
          problems.push('pairing sent ' + asked.join('; '));
        }
      }
    }
  } catch (err) {
    problems.push(err.stack || err.message);
  } finally {
    try { window.listeners.hashchange(); } catch { /* cleanup ran */ }
    globalThis.fetch = savedFetch;
  }
  if (problems.length) {
    console.error(`  FAIL the Panels page through the relay: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the Panels page through the relay: paired and found said as through the relay, and paired by its relay address');
  }
}

/* A SECOND FACTOR (1.152.0, decisions 245-247): your own set up -- the
 * key as a QR code and in fours, kept when the code comes back -- and
 * removed with a code; somebody else's said, and removed by an
 * administrator asked twice; never offered to one who may not. */
{
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  const asked = [];
  let confirmOK = false;
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    asked.push(method + ' ' + path + ' ' + ((init && init.body) || ''));
    let body = { ok: true }, status = 200;
    if (String(path) === '/api/session/totp') body = { key: 'ABCD EFGH IJKL MNOP QRST UVWX YZ23 4567', uri: 'otpauth://totp/x', qr: ['1110111', '1010101', '1110111'] };
    if (String(path) === '/api/session/totp/confirm' && !confirmOK) { status = 400; body = { error: { code: 'totp_invalid', message: 'That code isn’t right.' } }; }
    const text = JSON.stringify(body);
    return { ok: status < 400, status, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  const tick = (ms = 20) => new Promise((r) => setTimeout(r, ms));
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const textOf = (n) => walk(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).join(' ');
  const btn = (root, re) => walk(root).find((n) => n.tagName === 'button' && re.test(n.textContent || ''));
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({ target: b });
    for (const fn of (b._on && b._on.click) || []) await fn({ target: b });
  };
  const problems = [];
  try {
    app.adopt({ user: { username: 'robin', id: 1, totp_enabled: false }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    let now = null;
    const mine = app.secondFactorSection({ id: 1, username: 'robin', totp_enabled: false }, { mine: true, changed: (v) => { now = v; } });
    if (!/None\. At home, you sign in with just your password/.test(textOf(mine))) problems.push('mine, none: ' + textOf(mine));
    await press(btn(mine, /^Set up a second factor$/));
    await tick();
    if (!walk(mine).some((n) => n.tagName === 'svg') || !/ABCD EFGH IJKL MNOP/.test(textOf(mine))) problems.push('the key not shown: ' + textOf(mine));
    let code = walk(mine).find((n) => n.tagName === 'input');
    code.value = '000000';
    await press(btn(mine, /^Confirm$/));
    await tick();
    if (!/That code isn’t right/.test(textOf(mine)) || now !== null) problems.push('a wrong code: ' + textOf(mine));
    confirmOK = true;
    code.value = ' 123-456 ';
    await press(btn(mine, /^Confirm$/));
    await tick();
    if (!asked.some((a) => a.startsWith('POST /api/session/totp/confirm') && a.includes('"code":"123456"')) || now !== true) problems.push('confirming sent ' + asked.join('; '));
    if (!/On\. When you sign in, panel asks for a code/.test(textOf(mine))) problems.push('mine, on: ' + textOf(mine));
    code = walk(mine).find((n) => n.tagName === 'input');
    code.value = '654321';
    await press(btn(mine, /^Remove it$/));
    await tick();
    if (!asked.some((a) => a.startsWith('POST /api/session/totp/remove') && a.includes('"code":"654321"')) || now !== false) problems.push('removing mine sent ' + asked.join('; '));
    // Somebody else's, as an administrator: asked twice.
    const theirs = app.secondFactorSection({ id: 5, username: 'anna', totp_enabled: true }, { mayRemove: true });
    if (!/On\. Only they can set it up or remove it/.test(textOf(theirs))) problems.push('theirs: ' + textOf(theirs));
    const rm = btn(theirs, /^Remove their second factor$/);
    asked.length = 0;
    await press(rm);
    if (asked.length) problems.push('removed on the first press');
    await press(rm);
    await tick();
    if (!asked.some((a) => a.startsWith('POST /api/users/5/totp/remove'))) problems.push('the second press sent ' + asked.join('; '));
    if (btn(app.secondFactorSection({ id: 5, username: 'anna', totp_enabled: true }, {}), /Remove/)) problems.push('offered to one who may not');
    if (!/None\. They set one up themselves/.test(textOf(app.secondFactorSection({ id: 6, username: 'sam' }, { mayRemove: true })))) problems.push('theirs, none');
    // Your account, from the top.
    app.yourAccountDrawer();
    await tick();
    if (document.querySelector('.drawer-title').textContent !== 'Your account' || !/@robin/.test(textOf(document.querySelector('.drawer-body')))) {
      problems.push('your account: ' + textOf(document.querySelector('.drawer-body')));
    }
  } catch (err) {
    problems.push(err.stack || err.message);
  } finally {
    globalThis.fetch = savedFetch;
  }
  if (problems.length) {
    console.error(`  FAIL a second factor: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   a second factor: yours set up from a QR code and confirmed, removed with a code; theirs removed by an administrator, asked twice');
  }
}

/* SIGNING IN (1.152.1): a 401 is the sign-in's answer, not a session gone
 * -- the code field appears when one is wanted and the code is sent; a
 * wrong password is said; and a session refused from outside for want of
 * a second factor says why on the form it goes back to. */
{
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  const asked = [];
  let answers = [];
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    asked.push(method + ' ' + path + ' ' + ((init && init.body) || ''));
    const [status, body] = answers.shift() || [200, {}];
    const text = JSON.stringify(body);
    return { ok: status < 400, status, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  const tick = (ms = 20) => new Promise((r) => setTimeout(r, ms));
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const textOf = (n) => walk(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).join(' ');
  const problems = [];
  try {
    const view = app.signInView();
    const inputs = walk(view).filter((n) => n.tagName === 'input');
    const [user, pass, code] = inputs;
    for (const i of inputs) { i.select = i.select || (() => {}); i.focus = i.focus || (() => {}); }
    const form = walk(view).find((n) => n.tagName === 'form');
    const submit = async () => {
      for (const fn of (form._on && form._on.submit) || []) await fn({ preventDefault() {} });
      await tick();
    };
    const totpField = code && walk(view).find((n) => (n.children || []).includes(code));
    if (!totpField || !totpField.hidden) problems.push('the code field shown before it is wanted');
    if (!walk(view).find((n) => n.tagName === 'button' && n.textContent === 'Use a different account').hidden) problems.push('the way back shown on the first step');
    user.value = 'robin';
    pass.value = 'wrong';
    answers = [[401, { error: { code: 'bad_credentials', message: 'That username and password don’t match.' } }]];
    await submit();
    if (!/That username and password don’t match/.test(textOf(view))) problems.push('a wrong password not said: ' + textOf(view));
    pass.value = 'right one';
    answers = [[401, { error: { code: 'totp_required', message: 'Enter the code from your authenticator.' } }]];
    await submit();
    const userField = walk(view).find((n) => (n.children || []).includes(user));
    // The next step, alone and calm (1.152.2): not in the error box, not under the fields already accepted.
    if (totpField.hidden || !/Enter the 6-digit code from your authenticator for robin\./.test(textOf(view))) problems.push('the code not asked: ' + textOf(view));
    if (walk(view).some((n) => /\berr\b/.test(n.className || ''))) problems.push('the step said as an error: ' + textOf(view));
    if (!userField.hidden) problems.push('the account still shown on the second step');
    // Pasted as an authenticator copies it (1.153.1): the digits are sent.
    code.value = ' 123 456 ';
    answers = [[401, { error: { code: 'totp_invalid', message: 'That code isn’t right.' } }]];
    await submit();
    if (!asked.some((a) => a.includes('"totp":"123456"'))) problems.push('the code not sent: ' + asked.join('; '));
    if (totpField.hidden) problems.push('the code field went away after a wrong code');
    if (!/That code isn’t right/.test(textOf(view))) problems.push('a wrong code not said: ' + textOf(view));
    const back = walk(view).find((n) => n.tagName === 'button' && n.textContent === 'Use a different account');
    if (!back || back.hidden) problems.push('no way back to the first step');
    else {
      await (back._on && back._on.click ? back._on.click[0]({}) : back.onclick({}));
      if (userField.hidden || !totpField.hidden || pass.value || !back.hidden) problems.push('not back at the first step');
    }
    // The shell, signed in, has the band asking, listening and, with a change to keep, counting down.
    app.paintPendingBand([{ id: 'vpn', token: 't', remaining_sec: 60, summary: 'a change' }]);
    if (app.bandPolling() !== 'asking listening counting') problems.push('the band before signing out: ' + app.bandPolling());
    // From outside, a session without a second factor: why, on the form.
    answers = [[401, { error: { code: 'second_factor_needed', message: 'From outside, signing in needs a second factor.' } }]];
    try { await app.api('/api/relay'); } catch { /* signed out */ }
    await tick();
    const root = document.getElementById('root');
    if (!/From outside, signing in needs a second factor/.test(textOf(root))) problems.push('not said why: ' + textOf(root));
    /* Signed out while a page polls (1.168.0): another 401 from it keeps
     * the form, and what is being typed into it, as it is; and the page
     * it left is stopped. */
    const form1 = root.children[0];
    if (app.bandPolling()) problems.push('the band still asking after signing out');
    const typing = walk(form1).find((n) => n.tagName === 'input');
    typing.value = 'trist';
    answers = [[401, {}]];
    try { await app.api('/api/m/vpn/overview'); } catch { /* still signed out */ }
    await tick();
    const kept = walk(root).find((n) => n.tagName === 'input');
    if (root.children[0] !== form1 || kept !== typing || kept.value !== 'trist') problems.push('the form drawn again over what was typed');
    if (!/From outside, signing in needs a second factor/.test(textOf(root))) problems.push('its message lost when drawn again');
    answers = [[401, { error: { code: 'second_factor_needed', message: 'Still needs a second factor.' } }]];
    try { await app.api('/api/relay'); } catch { /* still signed out */ }
    await tick();
    if (root.children[0] !== form1 || !/Still needs a second factor\./.test(textOf(root)) || typing.value !== 'trist') problems.push('a new message not said on the form: ' + textOf(root));
    // A page that was showing (Home, here) is stopped: its listener taken away.
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    let vis = null;
    const addWas = document.addEventListener, removeWas = document.removeEventListener;
    document.addEventListener = (ev, fn) => { if (ev === 'visibilitychange') vis = fn; };
    document.removeEventListener = (ev) => { if (ev === 'visibilitychange') vis = null; };
    try {
      answers = [];
      await app.homeNowView(el('div', {}));
      if (!vis) problems.push('Home didn’t listen, so its stopping can’t be seen');
      answers = [[401, {}]];
      try { await app.api('/api/home'); } catch { /* signed out */ }
      if (vis) problems.push('the page left running after signing out');
    } finally {
      document.addEventListener = addWas;
      document.removeEventListener = removeWas;
    }
    // Signed out from a page again: the form is drawn anew, not the old one kept over the page.
    clear(root).append(el('div', {}));
    answers = [[401, {}]];
    try { await app.api('/api/home'); } catch { /* signed out */ }
    if (root.children[0] === form1 || !walk(root).some((n) => n.tagName === 'form')) problems.push('no form after a page was drawn');
  } catch (err) {
    problems.push(err.stack || err.message);
  } finally {
    globalThis.fetch = savedFetch;
    // Signed in again, as the tests after this one expect.
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
  }
  if (problems.length) {
    console.error(`  FAIL signing in: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   signing in: a wrong password said, the code asked and sent, why when refused from outside, and the form kept while a page polls');
  }
}

/* THE UPGRADE BAND (1.109.3): not while a release installs, nor before
 * the panel runs it -- only once the new version is what runs; and its
 * countdown stays m:ss as it ticks. */
{
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  let upgrade = null;
  globalThis.fetch = async () => ({ ok: true, status: 200, headers: { get: () => 'application/json' },
    json: async () => upgrade, text: async () => JSON.stringify(upgrade) });
  const problems = [];
  try {
    const later = new Date(Date.now() + 600000).toISOString();
    upgrade = { version: '1.109.1', pending: { version: '1.109.2', from: '1.109.1' } };
    if (await app.pendingRelease()) problems.push('shown while the release installs');
    upgrade = { version: '1.109.2', pending: { version: '1.109.2', from: '1.109.1', deadline: later } };
    const got = await app.pendingRelease();
    if (!got || got.remaining_sec < 590) problems.push('not shown once it runs: ' + JSON.stringify(got));
    upgrade = { version: '1.109.2', pending: { version: '1.109.2', confirmed: true } };
    if (await app.pendingRelease()) problems.push('shown once kept');
    if (app.bandClock(584) !== '9:44' || app.bandClock(42) !== '42') problems.push('the clock reads ' + app.bandClock(584));
  } catch (err) {
    problems.push(err.message);
  } finally {
    globalThis.fetch = savedFetch;
  }
  if (problems.length) {
    console.error(`  FAIL the upgrade band: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the upgrade band waits until the new version runs');
  }
}

/* THE MODULES PAGE, driven (1.92.0).
 *
 * Opened against a list with one base module and the VPN, the way the
 * appliance answers: the base module offers nothing to press, the VPN
 * offers Disable, Disable asks before it acts and says what it will do,
 * and confirming SENDS the request -- the property asserted, because a
 * control that presses without throwing and sends nothing is the fault
 * that shipped on the restore card. Then the menu: a disabled module has
 * no entry in the rail.
 */
try {
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  let vpnOn = true;
  const list = () => ({ modules: [
    { id: 'fw', name: 'Firewall', summary: 'rules', base: true, enabled: true,
      available: true, why: 'base', nav: { order: 30 } },
    { id: 'vpn', name: 'VPN', summary: 'a tunnel', enabled: vpnOn, available: vpnOn,
      why: vpnOn ? 'default' : 'chosen', packages: ['wireguard-tools'],
      provides: [{ name: 'WireGuard', proto: 'udp', port: '51820' }],
      effect: 'The tunnel is up and 1 device is using it.', nav: { order: 60 } },
  ] });
  const asked = [];
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    asked.push(method + ' ' + path + ' ' + ((init && init.body) || ''));
    let body = {};
    if (String(path) === '/api/modules') body = list();
    if (String(path) === '/api/modules/vpn' && method === 'POST') {
      vpnOn = JSON.parse(init.body).enabled;
      body = { ok: true, enabled: vpnOn, changed: true };
    }
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' },
      json: async () => body, text: async () => text };
  };
  const tick = () => new Promise((r) => setTimeout(r, 30));
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  /* A module's row opens its drawer, whose body stands for the row (1.176.0:
   * the old page's rows, with their buttons on the page, went). */
  const rowOf = (root, name) => {
    const r = walk(root).find((n) => /\bmorow\b/.test(cls(n)) && walk(n).some((k) => /\bslname\b/.test(cls(k)) && k.textContent === name));
    if (!r) return undefined;
    if (typeof r.onclick === 'function') r.onclick({});
    for (const fn of (r._on && r._on.click) || []) fn({});
    return document.querySelector('.drawer-body');
  };
  const buttonsIn = (n) => walk(n).filter((k) => k.tagName === 'button');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({});
    for (const fn of (b._on && b._on.click) || []) await fn({});
  };

  try {
    const main = el('div', {});
    app.modulesView(main);
    await tick();

    const problems = [];
    const fw = rowOf(main, 'Firewall');
    // Read before VPN's opens: one drawer, which then holds VPN.
    const fwButtons = fw ? buttonsIn(fw).map((b) => b.textContent) : [];
    let vpn = rowOf(main, 'VPN');
    if (!fw || !vpn) throw new Error('the page drew no row for ' + (!fw ? 'Firewall' : 'VPN'));
    if (fwButtons.length) problems.push('the base module offers a button: ' + fwButtons.join());
    const disable = buttonsIn(vpn).find((b) => b.textContent === 'Disable');
    if (!disable) throw new Error('the VPN row offers no Disable');

    asked.length = 0;
    await press(disable);
    await tick();
    if (asked.some((a) => a.startsWith('POST'))) problems.push('Disable acted without asking');
    vpn = rowOf(main, 'VPN');
    if (!walk(vpn).some((k) => k.textContent === 'The tunnel is up and 1 device is using it.')) {
      problems.push('the confirmation doesn’t say what disabling will do');
    }
    const confirm = buttonsIn(vpn).find((b) => b.textContent === 'Disable VPN');
    if (!confirm) throw new Error('Disable asked nothing: there is no "Disable VPN" to confirm with');
    await press(confirm);
    await tick();
    if (!asked.some((a) => a.startsWith('POST /api/modules/vpn') && /"enabled":false/.test(a))) {
      problems.push('confirming sent no request to disable the VPN (sent: ' + asked.join('; ') + ')');
    }
    vpn = rowOf(main, 'VPN');
    if (!vpn || !buttonsIn(vpn).some((b) => b.textContent === 'Enable')) {
      problems.push('after disabling, the VPN row doesn’t offer Enable');
    }
    /* An outline, not the page's filled blue (1.117.0): most rows on a
     * base device are off, and each shouted. */
    const enable = vpn && buttonsIn(vpn).find((b) => b.textContent === 'Enable');
    if (enable && /\broot\b|\bprimary\b/.test(String(enable.className || (enable.attrs && enable.attrs.class) || ''))) {
      problems.push('Enable is drawn filled: ' + (enable.className || enable.attrs.class));
    }

    /* The menu (1.154.0): the four in the rail, and the rest in Settings,
     * built from the new list -- without the disabled VPN. */
    const rail = document.querySelector('.rail');
    const railHrefs = walk(rail).map((n) => n.attrs && n.attrs.href).filter(Boolean);
    if (railHrefs.some((h) => !['#home', '#m/net', '#activity', '#settings'].includes(h))) {
      problems.push('the rail holds more than the four: ' + railHrefs.join(' '));
    }
    const settings = el('div', {});
    await app.settingsView(settings);
    const hrefs = walk(settings).map((n) => n.attrs && n.attrs.href).filter(Boolean);
    if (!hrefs.includes('#m/fw')) {
      problems.push('Settings wasn’t built from the list at all, so nothing was checked');
    } else if (hrefs.includes('#m/vpn')) {
      problems.push('Settings still offers the disabled VPN');
    }

    if (problems.length) {
      console.error(`  FAIL the Modules page: ${problems.join('; ')}`);
      failed++;
    } else {
      console.log('  ok   the Modules page asks, sends the disable, and the menu drops the VPN');
    }
  } finally {
    globalThis.fetch = savedFetch;
  }
} catch (err) {
  console.error(`  FAIL the Modules page can’t be driven: ${err.message}`);
  failed++;
}

/* INSTALLING AND REMOVING A MODULE, driven (1.94.0).
 *
 * A module whose package is missing offers Install rather than Enable;
 * pressing it sends the install and shows the job's steps; a failure shows
 * what failed and a Retry; and Remove sends nothing until the module's name
 * is typed. fetch answers as the server does.
 */
try {
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  let missing = true;
  let job = null;
  const steps = (states) => ['Checking what is needed', 'Finishing anything left half-installed',
    'Updating the package lists', 'Installing wireguard-tools', 'Enabling VPN']
    .map((text, i) => ({ text, state: states[i] }));
  const list = () => ({ modules: [
    { id: 'vpn', name: 'VPN', summary: 'a tunnel', enabled: !missing, available: !missing,
      why: 'chosen', packages: ['wireguard-tools'], missing: missing ? ['wireguard-tools'] : [],
      download_size: 91234, nav: { order: 60 } },
  ] });
  const asked = [];
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    asked.push(method + ' ' + path + ' ' + ((init && init.body) || ''));
    let body = {};
    if (String(path) === '/api/modules') body = list();
    if (String(path) === '/api/modules/job') body = { job };
    if (String(path) === '/api/modules/vpn/install') {
      job = { id: '1', module: 'vpn', name: 'VPN', action: 'install', source: 'internet', state: 'running',
        steps: steps(['done', 'done', 'running', 'pending', 'pending']) };
      body = { ok: true, job };
    }
    if (String(path) === '/api/modules/vpn/remove') body = { ok: true };
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' },
      json: async () => body, text: async () => text };
  };
  const tick = () => new Promise((r) => setTimeout(r, 30));
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  // VPN's drawer stands for its row (1.176.0: the old page's rows went).
  const vpnRow = (root) => {
    const r = walk(root).find((n) => /\bmorow\b/.test(cls(n)) && walk(n).some((k) => /\bslname\b/.test(cls(k)) && k.textContent === 'VPN'));
    if (!r) return undefined;
    if (typeof r.onclick === 'function') r.onclick({});
    for (const fn of (r._on && r._on.click) || []) fn({});
    return document.querySelector('.drawer-body');
  };
  const buttons = (n) => walk(n).filter((k) => k.tagName === 'button');
  const texts = (n) => walk(n).map((k) => k.textContent).join(' | ');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({});
    for (const fn of (b._on && b._on.click) || []) await fn({});
  };
  const problems = [];
  try {
    const main = el('div', {});
    app.modulesView(main);
    await tick();
    let row = vpnRow(main);
    if (!row) throw new Error('no VPN row');
    if (buttons(row).some((b) => b.textContent === 'Enable')) problems.push('a module without its package offers Enable');
    const inst = buttons(row).find((b) => b.textContent === 'Install and enable');
    if (!inst) throw new Error('no Install and enable');
    if (!buttons(row).some((b) => /bundle file/.test(b.textContent))) problems.push('no way to install from a bundle');
    if (!/About 89\.1 KB|About 91/.test(texts(row)) && !/About .* to download/.test(texts(row))) {
      problems.push('the download size isn’t said');
    }
    await press(inst);
    await tick();
    if (!asked.some((a) => a.startsWith('POST /api/modules/vpn/install') && /"source":"internet"/.test(a))) {
      problems.push('Install sent no install request');
    }
    row = vpnRow(main);
    if (!/Updating the package lists/.test(texts(row))) problems.push('the running job\'s steps aren’t shown');
    if (buttons(row).some((b) => b.textContent === 'Install and enable')) problems.push('Install is offered while installing');

    job = { ...job, state: 'failed', problem: 'the package lists couldn’t be updated: no route',
      steps: steps(['done', 'done', 'failed', 'pending', 'pending']) };
    await app.modulesView && null;
    // The page polls every second; drive one poll by reloading the view.
    // Leave the page, as following a link does, so its poll stops.
    try { window.listeners.hashchange(); } catch { /* the shell's render; cleanup ran first */ }
    await tick();
    const main2 = el('div', {});
    app.modulesView(main2);
    await tick();
    await tick();
    row = vpnRow(main2);
    if (!/couldn’t be updated/.test(texts(row))) problems.push('a failed job doesn’t say what failed');
    if (!buttons(row).some((b) => b.textContent === 'Retry')) problems.push('a failed install offers no Retry');

    // A failed bundle install offers choosing the bundle again, once (1.94.2).
    job = { ...job, source: 'bundle' };
    try { window.listeners.hashchange(); } catch { /* cleanup ran first */ }
    await tick();
    const mainB = el('div', {});
    app.modulesView(mainB);
    await tick();
    await tick();
    row = vpnRow(mainB);
    const bundleButtons = buttons(row).filter((b) => /bundle/.test(b.textContent));
    if (bundleButtons.length !== 1 || !/again/.test(bundleButtons[0].textContent)) {
      problems.push('a failed bundle install offers ' + bundleButtons.map((b) => b.textContent).join(' and '));
    }
    job = { ...job, source: 'internet' };

    // Installed now: Remove asks for the name first.
    missing = false;
    job = null;
    // Leave the page, as following a link does, so its poll stops.
    try { window.listeners.hashchange(); } catch { /* the shell's render; cleanup ran first */ }
    await tick();
    const main3 = el('div', {});
    app.modulesView(main3);
    await tick();
    row = vpnRow(main3);
    const rem = buttons(row).find((b) => b.textContent === 'Remove\u2026');
    if (!rem) throw new Error('an installed module offers no Remove');
    // Beside Enable and Disable, not in a footer of its own (1.117.0), in the drawer's actions.
    const side = walk(row).find((n) => /\bcardacts\b/.test(String(n.className || (n.attrs && n.attrs.class) || '')));
    if (!side || !walk(side).includes(rem)) problems.push('Remove\u2026 isn’t beside the module\u2019s other buttons');
    await press(rem);
    await tick();
    row = vpnRow(main3);
    const go = buttons(row).find((b) => b.textContent === 'Remove VPN');
    const typed = walk(row).find((k) => k.tagName === 'input' && (k.attrs.type === 'text'));
    if (!go || !typed) throw new Error('Remove shows no confirmation');
    if (!go.disabled) problems.push('Remove can be pressed before the name is typed');
    typed.value = 'vpn';
    if (typeof typed.oninput === 'function') typed.oninput({});
    if (go.disabled) problems.push('typing the name doesn’t allow Remove');
    asked.length = 0;
    await press(go);
    await tick();
    if (!asked.some((a) => a.startsWith('POST /api/modules/vpn/remove') && /"confirm":"vpn"/.test(a) && /"purge":false/.test(a))) {
      problems.push('Remove didn’t send the typed name, settings kept (' + asked.join('; ') + ')');
    }
    // Leave the page, as following a link does, so its poll stops.
    try { window.listeners.hashchange(); } catch { /* the shell's render; cleanup ran first */ }
    await tick();
  } catch (err) {
    problems.push(err.message);
  } finally {
    globalThis.fetch = savedFetch;
  }
  if (problems.length) {
    console.error(`  FAIL installing and removing a module: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   a missing module offers Install, shows its steps, offers Retry, and Remove asks for the name');
  }
} catch (err) {
  console.error(`  FAIL the install flow can’t be driven: ${err.message}`);
  failed++;
}

/* THE JOB POLL, driven (review, 1.94.0).
 *
 * While a job runs the page asks for it every second. An answer that has
 * not changed must not rebuild the page -- it took the cursor out of the
 * Remove box once a second -- and an answer arriving after the page was
 * left must not start the poll again behind it.
 */
try {
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  const job = { id: '1', module: 'vpn', name: 'VPN', action: 'install', source: 'internet', state: 'running',
    steps: [{ text: 'Installing wireguard-tools', state: 'running' }] };
  const list = { modules: [{ id: 'vpn', name: 'VPN', summary: 'a tunnel', enabled: false, available: false,
    why: 'chosen', packages: ['wireguard-tools'], missing: ['wireguard-tools'], nav: { order: 60 } }] };
  let jobAsks = 0;
  let hold = null; // a pending answer for the job, when the test wants one
  globalThis.fetch = async (path) => {
    let body = {};
    if (String(path) === '/api/modules') body = list;
    if (String(path) === '/api/modules/job') {
      jobAsks++;
      if (hold) await hold.promise;
      body = { job };
    }
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' },
      json: async () => body, text: async () => text };
  };
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const firstRow = (main) => {
    const walk = (n, out) => { out.push(n); for (const c of n.children || []) walk(c, out); return out; };
    return walk(main, []).find((n) => /\brow\b/.test(String(n.className || (n.attrs && n.attrs.class) || '')));
  };
  const problems = [];
  try {
    // An unchanged job does not rebuild the page.
    const main = el('div', {});
    app.modulesView(main);
    await sleep(50);
    const before = firstRow(main);
    const asked = jobAsks;
    await sleep(1150);
    if (jobAsks === asked) problems.push('the running job wasn’t polled');
    if (firstRow(main) !== before) problems.push('an unchanged job rebuilt the page');

    // Leaving the page stops the poll, even with an answer on its way.
    let release;
    hold = { promise: new Promise((r) => { release = r; }) };
    const main2 = el('div', {});
    // Leave the first page (its own cleanup), then open and leave another.
    try { window.listeners.hashchange(); } catch { /* the shell's render; cleanup ran first */ }
    // Whatever page that rendered finishes setting itself up first.
    await sleep(100);
    app.modulesView(main2);
    await sleep(20);
    try { window.listeners.hashchange(); } catch { /* as above */ }
    hold = null;
    release();
    await sleep(50);
    const after = jobAsks;
    await sleep(1150);
    if (jobAsks !== after) problems.push('the job was still polled after the page was left (' + (jobAsks - after) + ')');
  } catch (err) {
    problems.push(err.message);
  } finally {
    globalThis.fetch = savedFetch;
  }
  if (problems.length) {
    console.error(`  FAIL the job poll: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the job poll repaints only on a change, and stops when the page is left');
  }
} catch (err) {
  console.error(`  FAIL the job poll can’t be driven: ${err.message}`);
  failed++;
}

/* OPEN TO THE NETWORK, driven (1.95.0).
 *
 * The Network page shows what the firewall accepts, one row per side on a
 * router, "nothing" for a side with nothing open, and says so when the
 * rules cannot be read rather than showing an empty table.
 */
try {
  const bundle = await import('../modules/net-linux/ui/index.js');
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const rowsOf = (root) => walk(root)
    .filter((n) => String(n.className || (n.attrs && n.attrs.class) || '') === 'openside')
    .map((n) => walk(n).filter((k) => k.tagName === 'td').map((td) => walk(td).map((x) => x.textContent || '').join('')).join(' | '));
  const mountWith = async (open) => {
    const root = el('div', {});
    const c = ctx(root);
    c.api = async (path) => (String(path) === '/open' ? open : reply());
    const stop = await bundle.default(c);
    await new Promise((r) => setTimeout(r, 30));
    if (typeof stop === 'function') stop();
    return root;
  };
  const problems = [];
  const router = await mountWith({ router: true, sides: [
    { iface: 'eth1', role: 'lan', items: [{ name: 'panel', ports: '443, 80' }, { name: 'SSH', ports: '22' },
      { name: 'DNS', ports: '53' }, { name: 'ping' }] },
    { iface: 'eth0', role: 'uplink', items: [] },
    { iface: 'eth0', role: 'uplink', items: [{ name: 'panel', ports: '443', from: '203.0.113.7' }] },
  ] });
  const got = rowsOf(router);
  const want = [
    'The LAN (eth1) | panel 443, 80, SSH 22, DNS 53, ping',
    'The internet (eth0) | nothing',
    'The internet (eth0) | panel 443 (only from 203.0.113.7)',
  ];
  if (got.join('\n') !== want.join('\n')) problems.push('router rows: ' + JSON.stringify(got));
  const plain = rowsOf(await mountWith({ router: false, sides: [
    { role: 'every', items: [{ name: 'panel', ports: '443, 80' }, { name: 'SSH', ports: '22' }] }] }));
  if (plain.join('\n') !== 'Every interface | panel 443, 80, SSH 22') problems.push('plain rows: ' + JSON.stringify(plain));
  const broken = await mountWith({ unavailable: 'the stored ruleset couldn’t be read' });
  if (!walk(broken).some((n) => n.textContent === 'the stored ruleset couldn’t be read')) {
    problems.push('an unreadable ruleset isn’t said');
  }
  if (problems.length) {
    console.error(`  FAIL open to the network: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the Network page says what is open, side by side, and when it can’t tell');
  }
} catch (err) {
  console.error(`  FAIL open to the network can’t be driven: ${err.message}`);
  failed++;
}

/* THE BUSIEST, SAID FOR WHERE THEY ARE (1.120.1): "on the LAN" on a router,
 * "on the network" on a device with no LAN of its own. */
try {
  const bundle = await import('../modules/net-linux/ui/index.js');
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const headOf = async (hosts) => {
    const root = el('div', {});
    const c = ctx(root);
    c.api = async (path) => (String(path) === '/connections/hosts' ? hosts : String(path) === '/connections' ? { count: 3, max: 10 } : reply());
    const stop = await bundle.default(c);
    await new Promise((r) => setTimeout(r, 30));
    if (typeof stop === 'function') stop();
    return walk(root).filter((n) => n.tagName === 'th' && /^Busiest/.test(n.textContent || '')).map((n) => n.textContent).join(',');
  };
  const problems = [];
  const a = await headOf({ hosts: [{ addr: '192.168.10.19', connections: 5 }], scope: 'network' });
  const b = await headOf({ hosts: [{ addr: '192.168.50.7', connections: 5 }], scope: 'lan' });
  if (a !== 'Busiest on the network') problems.push('no LAN: ' + a);
  if (b !== 'Busiest on the LAN') problems.push('a router: ' + b);
  if (problems.length) {
    console.error(`  FAIL the busiest devices' heading: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the busiest devices say whether they are the LAN or the network the device is on');
  }
} catch (err) {
  console.error(`  FAIL the busiest devices can’t be driven: ${err.message}`);
  failed++;
}

/* THE DEVICES CARD (1.124.0, the operator's design A): the line's tiles,
 * one row per device busiest first by name, a gap never a number, the
 * asleep from the panel's record, and a row opening its drawer. */
try {
  const bundle = await import('../modules/net-linux/ui/index.js');
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const texts = (n) => walk(n).map((x) => x.textContent || '').join(' | ');
  const pulse = {
    every: 10, at: 1800000000, scope: 'lan', accounting: true,
    line: { iface: 'wan0', down: [-1, 1000, 4000, 2000], up: [-1, 100, 50, 25], connections: [-1, 200, 230, 238], connections_max: 65536 },
    devices: [
      { mac: 'aa:aa:aa:aa:aa:01', name: 'printer', addresses: [{ addr: '192.168.50.9' }], down: [-1, 0, 0, 0], up: [-1, 0, 0, 0], connections: 1 },
      { mac: 'aa:aa:aa:aa:aa:02', name: 'appletv', device: { kind: 'Apple TV', kind_basis: 'how it asks for an address', maker: 'Apple, Inc.' },
        addresses: [{ addr: '192.168.50.23' }, { addr: 'fd00::23' }], down: [-1, 500, 900, 1500], up: [-1, 10, 20, 30], connections: 41 },
      { mac: 'aa:aa:aa:aa:aa:03', addresses: [{ addr: '192.168.50.40' }], down: [-1, 20, -1], up: [-1, 2, -1], connections: 3 },
    ],
  };
  const known = { devices: [
    { mac: 'aa:aa:aa:aa:aa:02', name: 'appletv', last_seen: '2026-10-04T10:00:00Z' },
    { mac: 'aa:aa:aa:aa:aa:09', name: 'thermostat', last_seen: '2026-10-04T08:00:00Z' },
    { mac: 'aa:aa:aa:aa:aa:08', last_addr: '192.168.50.77', last_seen: '2026-10-04T09:00:00Z' },
  ] };
  const mountWith = async (got, sharing) => {
    const root = el('div', {});
    const c = ctx(root);
    let opened = null;
    c.api = async (path) => (String(path) === '/pulse' ? got : String(path) === '/sharing' ? sharing : reply());
    c.core = async (path) => (path === '/api/net-devices' ? known : {});
    c.drawer = { open: (title, fill) => { const b = makeNode('div'); opened = { title, body: b }; fill(b); }, close: () => {} };
    const stop = await bundle.default(c);
    await new Promise((r) => setTimeout(r, 30));
    if (typeof stop === 'function') stop();
    return { root, opened: () => opened };
  };
  const problems = [];
  const { root, opened } = await mountWith(pulse, { router: true, sharing: true });
  const card = walk(root).find((n) => cls(n) === 'panelcard' && walk(n).some((k) => k.tagName === 'span' && k.textContent === 'Devices'));
  if (!card || card.hidden) problems.push('no Devices card on a router');
  const rows = card ? walk(card).filter((n) => cls(n) === 'devrow') : [];
  const names = rows.map((r) => walk(r).find((k) => k.tagName === 'strong').textContent);
  if (names.join(',') !== 'appletv,unnamed,printer') problems.push('rows, busiest first: ' + names.join(','));
  const all = card ? texts(card) : '';
  if (/NaN|undefined|-1b/.test(all)) problems.push('a gap or a missing value shown as a number: ' + all.slice(0, 300));
  if (!/\u2193 12000b\/s/.test(all)) problems.push('appletv now: 1500 bytes a second is 12000 bits');
  if (!/\u2193 \u2013/.test(all)) problems.push('a device whose newest reading is a gap isn’t a dash');
  if (!/16000b\/s/.test(all)) problems.push('the line now (2000 B/s) isn’t on the download tile');
  if (!/peak 32000b\/s at /.test(all)) problems.push('the download peak isn’t said');
  if (!/238/.test(all) || !/room for 65,536 \u00b7 under 1% used/.test(all)) problems.push('connections: ' + all.slice(0, 400));
  if (!/2 asleep: thermostat, 192\.168\.50\.77|2 asleep: 192\.168\.50\.77, thermostat/.test(all)) problems.push('asleep devices not named: ' + all.slice(0, 600));
  if (!/Apple TV \u00b7 Apple, Inc\./.test(all)) problems.push('what a device is, under its name');
  const dots = card ? walk(card).filter((n) => /\bdevdot\b/.test(cls(n))) : [];
  if (dots.length !== 5 || dots.filter((d) => /\bon\b/.test(cls(d))).length !== 3) problems.push('dots: ' + dots.map(cls).join(','));
  const sparks = card ? walk(card).filter((n) => n.tagName === 'svg' && n.values) : [];
  if (!sparks.length || sparks.some((s) => s.values.some((v) => v === -1))) problems.push('a sparkline was given -1 rather than a gap');
  // Press the first row: its drawer, with its addresses and hardware address.
  for (const fn of (rows[0] && rows[0]._on.click) || []) fn({});
  const d = opened();
  if (!d || d.title !== 'appletv') problems.push('the row doesn’t open its drawer');
  else {
    const t = texts(d.body);
    if (!/aa:aa:aa:aa:aa:02/.test(t) || !/192\.168\.50\.23/.test(t) || !/fd00::23/.test(t)) problems.push('the drawer lacks addresses: ' + t.slice(0, 300));
    if (!/In the hour: 29000B down/.test(t)) problems.push('the hour moved (500+900+1500 times 10 s): ' + t.slice(0, 400));
  }
  // Not counted: said, and rows still have their connections.
  // Belongs to (1.125.0): whose device, from the people, sent when changed; only for core.user.write.
  for (const writer of [true, false]) {
    const root = el('div', {});
    const c = ctx(root);
    let drawer = null;
    const sent = [];
    c.can = (perm) => writer || perm !== 'core.user.write';
    c.api = async (path) => (String(path) === '/pulse' ? pulse : String(path) === '/sharing' ? { router: true, sharing: true } : reply());
    c.core = async (path, opts) => {
      if (opts && opts.method === 'POST') { sent.push(path + ' ' + JSON.stringify(opts.body)); return { ok: true }; }
      if (path === '/api/people') return { people: [{ id: 1, name: 'Anna' }, { id: 2, name: 'Robin' }], owners: { 'aa:aa:aa:aa:aa:02': 2 } };
      return path === '/api/net-devices' ? known : {};
    };
    c.drawer = { open: (title, fill) => { drawer = makeNode('div'); drawer.append = function (...k) { for (const x of k) if (x) this.children.push(x); }; fill(drawer); }, close: () => {} };
    let asked = null;
    c.choose = (q) => { asked = q; };
    const stop = await bundle.default(c);
    await new Promise((r) => setTimeout(r, 30));
    const row = walk(root).find((n) => cls(n) === 'devrow');
    for (const fn of (row && row._on.click) || []) fn({});
    await new Promise((r) => setTimeout(r, 20));
    const sel = drawer && walk(drawer).find((n) => n.tagName === 'select' && n.attrs && n.attrs['aria-label'] === 'Belongs to');
    if (!writer) {
      if (sel) problems.push('Belongs to offered to an account that may not change people');
    } else if (!sel) {
      problems.push('no Belongs to in the drawer');
    } else {
      if (sel.value !== '2' || sel.children.map((o) => o.textContent).join(',') !== 'The house,Anna,Robin') {
        problems.push('Belongs to: ' + sel.value + ' of ' + sel.children.map((o) => o.textContent).join(','));
      }
      sel.value = '0';
      for (const fn of sel._on.change || []) await fn({});
      if (sent[0] !== '/api/device-owner {"mac":"aa:aa:aa:aa:aa:02","person_id":0}') problems.push('given back to the house: ' + sent.join('; '));
    }
    if (typeof stop === 'function') stop();
  }
  /* Internet (1.133.0, decisions 178-181): paused from the drawer for one
   * of four lengths, said, resumed; only for core.device.pause, and only
   * where the machine routes the house's devices. */
  for (const [pauser, available] of [[true, true], [false, true], [true, false]]) {
    const root = el('div', {});
    const c = ctx(root);
    let drawer = null;
    const sent = [];
    let pst = { available, paused: [] };
    c.can = (perm) => pauser || perm !== 'core.device.pause';
    c.api = async (path) => (String(path) === '/pulse' ? pulse : String(path) === '/sharing' ? { router: true, sharing: true } : reply());
    c.core = async (path, opts) => {
      if (path === '/api/device-pause' && opts && opts.method === 'POST') {
        sent.push(JSON.stringify(opts.body));
        pst = opts.body.resume ? { available, paused: [] }
          : { available, paused: [{ mac: opts.body.mac, until: opts.body.until || undefined, by: 'smoke' }] };
        return { ok: true };
      }
      if (path === '/api/device-pause') return pst;
      if (path === '/api/people') return { people: [], owners: {} };
      return path === '/api/net-devices' ? known : {};
    };
    c.drawer = { open: (title, fill) => { drawer = makeNode('div'); drawer.append = function (...k) { for (const x of k) if (x) this.children.push(x); }; fill(drawer); }, close: () => {} };
    let asked = null;
    c.choose = (q) => { asked = q; };
    const stop = await bundle.default(c);
    await new Promise((r) => setTimeout(r, 30));
    const row = walk(root).find((n) => cls(n) === 'devrow');
    for (const fn of (row && row._on.click) || []) fn({});
    await new Promise((r) => setTimeout(r, 20));
    const part = drawer && walk(drawer).find((n) => /\bdevpause\b/.test(cls(n)));
    const shown = part && !part.hidden && /Internet/.test(texts(part));
    const btn = (re) => part && walk(part).find((n) => n.tagName === 'button' && re.test(n.textContent || ''));
    if (!pauser || !available) {
      if (shown) problems.push('Internet offered ' + (!pauser ? 'to an account that may not pause' : 'where nothing is routed'));
    } else if (!shown) {
      problems.push('no Internet in the drawer');
    } else {
      /* 1.135.3: "On" and Pause…, which asks in a sheet, as the app does. */
      if (!/Internet[ |]*On \| Pause\u2026/.test(texts(part))) problems.push('the Internet row: ' + texts(part));
      if (btn(/^For 1 hour$/)) problems.push('the lengths shown before Pause\u2026: ' + texts(part));
      const fire = async (b) => {
        if (b && typeof b.onclick === 'function') await b.onclick({ target: b });
        for (const fn of (b && b._on && b._on.click) || []) await fn({ target: b });
      };
      await fire(btn(/^Pause\u2026$/));
      const labels = asked ? asked.choices.map((x) => x.label).join(',') : '';
      if (labels !== 'For 30 minutes,For 1 hour,Until 7:00,Until resumed' || !/^Pause appletv\u2019s internet\?$/.test(asked.title)) {
        problems.push('the sheet: ' + (asked ? asked.title + ' ' + labels : 'none'));
      }
      await asked.choices[1].run();
      await new Promise((r) => setTimeout(r, 20));
      const sentAt = sent[0] ? JSON.parse(sent[0]) : {};
      const mins = sentAt.until ? (Date.parse(sentAt.until) - Date.now()) / 60000 : 0;
      if (sentAt.mac !== 'aa:aa:aa:aa:aa:02' || mins < 58 || mins > 61) problems.push('an hour sent as ' + sent.join('; '));
      // 1.136.0: the list says so too, beside the name.
      const listed = walk(root).filter((n) => /\bdevpaused\b/.test(cls(n)) && !n.hidden);
      if (listed.length !== 1 || listed[0].textContent !== 'Paused') problems.push('paused in the list: ' + listed.length);
      const badge = walk(part).find((n) => /\bpbadge\b/.test(cls(n)));
      if (!badge || !/^Paused until \d{1,2}:\d\d/.test(badge.textContent) || !btn(/^Resume$/)) problems.push('paused not said: ' + texts(part));
      await fire(btn(/^Resume$/));
      await new Promise((r) => setTimeout(r, 20));
      if (sent[1] !== '{"mac":"aa:aa:aa:aa:aa:02","resume":true}') problems.push('resume sent ' + sent.join('; '));
      if (!btn(/^Pause\u2026$/)) problems.push('not on again after Resume: ' + texts(part));
      if (walk(root).some((n) => /\bdevpaused\b/.test(cls(n)) && !n.hidden)) problems.push('still Paused in the list after Resume');
    }
    if (typeof stop === 'function') stop();
  }
  /* 1.198.1: never the internet, from the drawer, after a sheet; and for a
   * device on the Isolated network, the home devices it may reach. */
  for (const [pauser, fw] of [[true, true], [true, false], [false, false]]) {
    const root = el('div', {});
    const c = ctx(root);
    let drawer = null;
    const sent = [];
    let st = { available: true, isolated: '192.168.15.0/24', offline: [], allow: [] };
    const iso = JSON.parse(JSON.stringify(pulse));
    iso.devices[1].addresses = [{ addr: '192.168.15.23' }];
    c.can = (perm) => (perm === 'core.device.pause' ? pauser : perm === 'fw.ruleset.write' ? fw : true);
    c.api = async (path) => (String(path) === '/pulse' ? iso : String(path) === '/sharing' ? { router: true, sharing: true } : reply());
    c.core = async (path, opts) => {
      if (opts && opts.method === 'POST') {
        sent.push(path + ' ' + JSON.stringify(opts.body));
        const b = opts.body;
        if (path === '/api/device-internet') st = { ...st, offline: b.off ? [{ mac: b.mac }] : [] };
        if (path === '/api/networks/allow') st = { ...st, allow: b.on ? [{ mac: b.mac, to: b.to, name: b.name }] : [] };
        return { ok: true };
      }
      if (path === '/api/device-internet') return st;
      if (path === '/api/people') return { people: [], owners: {} };
      return path === '/api/net-devices' ? known : {};
    };
    c.drawer = { open: (title, fill) => { drawer = makeNode('div'); drawer.append = function (...k) { for (const x of k) if (x) this.children.push(x); }; fill(drawer); }, close: () => {} };
    let asked = null;
    c.choose = (q) => { asked = q; };
    const stop = await bundle.default(c);
    await new Promise((r) => setTimeout(r, 30));
    const row = walk(root).find((n) => cls(n) === 'devrow' && /appletv/.test(texts(n)));
    for (const fn of (row && row._on.click) || []) fn({});
    await new Promise((r) => setTimeout(r, 20));
    const part = () => drawer && walk(drawer).find((n) => /\bdevoffline\b/.test(cls(n)));
    const fire = async (b) => {
      if (b && typeof b.onclick === 'function') await b.onclick({ target: b });
      for (const fn of (b && b._on && b._on.click) || []) await fn({ target: b });
    };
    const btn = (re) => part() && walk(part()).find((n) => n.tagName === 'button' && re.test(n.textContent || ''));
    if (!pauser) {
      if (part()) problems.push('never the internet offered to an account that may not pause');
      if (typeof stop === 'function') stop();
      continue;
    }
    if (!part() || part().hidden || !/Never the internet/.test(texts(part()))) { problems.push('no Never the internet in the drawer'); continue; }
    await fire(btn(/^Take it away/));
    if (!asked || !/^No internet for appletv\?$/.test(asked.title)) problems.push('the no-internet sheet: ' + (asked && asked.title));
    await asked.choices[0].run();
    await new Promise((r) => setTimeout(r, 20));
    if (sent[0] !== '/api/device-internet {"mac":"aa:aa:aa:aa:aa:02","off":true}') problems.push('no internet sent as ' + sent.join('; '));
    if (!/No internet/.test(texts(part())) || !btn(/^Give it back$/)) problems.push('no internet not said: ' + texts(part()));
    const sel = walk(part()).find((n) => n.tagName === 'select');
    if (!/May reach at home \| Nothing/.test(texts(part()))) problems.push('the exceptions: ' + texts(part()));
    if (!fw) {
      if (sel) problems.push('an exception offered to an account that may not change the firewall');
    } else if (!sel || !sel.children.some((o) => o.value === '192.168.50.9') || sel.children.some((o) => o.value === '192.168.15.23')) {
      problems.push('the home devices offered: ' + (sel ? sel.children.map((o) => o.value).join(',') : 'none'));
    } else {
      sel.value = '192.168.50.9';
      for (const fn of sel._on.change || []) await fn({});
      await new Promise((r) => setTimeout(r, 20));
      if (sent[1] !== '/api/networks/allow {"mac":"aa:aa:aa:aa:aa:02","to":"192.168.50.9","name":"printer","on":true}') problems.push('the exception sent as ' + sent.join('; '));
      if (!/printer · 192\.168\.50\.9/.test(texts(part()))) problems.push('the exception not listed: ' + texts(part()));
      await fire(btn(/^Remove$/));
      await new Promise((r) => setTimeout(r, 20));
      if (sent[2] !== '/api/networks/allow {"mac":"aa:aa:aa:aa:aa:02","to":"192.168.50.9","on":false}') problems.push('the exception removed as ' + sent.join('; '));
    }
    if (typeof stop === 'function') stop();
  }
  /* 1.201.0: ads and trackers let through for one device, from the
   * drawer; hidden where Unbound doesn't answer DNS, and from who may not
   * pause. */
  for (const [pauser, available] of [[true, true], [true, false], [false, true]]) {
    const root = el('div', {});
    const c = ctx(root);
    let drawer = null;
    const sent = [];
    let st = available ? { available: true, exempt: [] } : { available: false, why: 'no Unbound' };
    c.can = (perm) => (perm === 'core.device.pause' ? pauser : true);
    c.api = async (path) => (String(path) === '/pulse' ? pulse : String(path) === '/sharing' ? { router: true, sharing: true } : reply());
    c.core = async (path, opts) => {
      if (opts && opts.method === 'POST') {
        sent.push(path + ' ' + JSON.stringify(opts.body));
        if (path === '/api/device-adblock') st = { ...st, exempt: opts.body.through ? [{ mac: opts.body.mac, by: 'admin' }] : [] };
        return { ok: true };
      }
      if (path === '/api/device-adblock') return st;
      if (path === '/api/people') return { people: [], owners: {} };
      return path === '/api/net-devices' ? known : {};
    };
    c.drawer = { open: (title, fill) => { drawer = makeNode('div'); drawer.append = function (...k) { for (const x of k) if (x) this.children.push(x); }; fill(drawer); }, close: () => {} };
    const stop = await bundle.default(c);
    await new Promise((r) => setTimeout(r, 30));
    const row = walk(root).find((n) => cls(n) === 'devrow' && /appletv/.test(texts(n)));
    for (const fn of (row && row._on.click) || []) fn({});
    await new Promise((r) => setTimeout(r, 20));
    const part = () => drawer && walk(drawer).find((n) => /\bdevadblock\b/.test(cls(n)));
    const btn = (re) => part() && walk(part()).find((n) => n.tagName === 'button' && re.test(n.textContent || ''));
    const fire = async (b) => {
      if (b && typeof b.onclick === 'function') await b.onclick({ target: b });
      for (const fn of (b && b._on && b._on.click) || []) await fn({ target: b });
      await new Promise((r) => setTimeout(r, 20));
    };
    if (!pauser) {
      if (part()) problems.push('ads let through offered to an account that may not pause');
    } else if (!available) {
      if (part() && !part().hidden) problems.push('ads let through offered without Unbound: ' + texts(part()));
    } else if (!part() || part().hidden || !/Ads and trackers[ |]*Blocked/.test(texts(part()))) {
      problems.push('no Ads and trackers in the drawer: ' + (part() ? texts(part()) : 'none'));
    } else {
      await fire(btn(/^Don’t block ads for this device$/));
      if (sent[0] !== '/api/device-adblock {"mac":"aa:aa:aa:aa:aa:02","through":true}') problems.push('let through sent as ' + sent.join('; '));
      if (!/Not blocked/.test(texts(part())) || !btn(/^Block them again$/)) problems.push('let through not said: ' + texts(part()));
      await fire(btn(/^Block them again$/));
      if (sent[1] !== '/api/device-adblock {"mac":"aa:aa:aa:aa:aa:02","through":false}') problems.push('blocked again sent as ' + sent.join('; '));
      if (!/Ads and trackers[ |]*Blocked/.test(texts(part()))) problems.push('blocked again not said: ' + texts(part()));
    }
    if (typeof stop === 'function') stop();
  }
  /* 1.199.0: new devices -- "New" beside the name; above the list, for
   * who may sort them, each with a place suggested from its guess, and
   * one button that sorts them all, grouped by place. */
  {
    const { suggestPlace } = await import('../modules/net-linux/ui/sorting.js');
    for (const [k, g, want] of [['', 'Apple TV · Apple, Inc.', 'isolated'], ['', 'iPhone or iPad · Apple', 'home'], ['phone', 'Smart plug', 'home'],
      ['', '', ''], ['plug', '', 'isolated'], ['', 'Android phone or tablet · Samsung', 'home']]) {
      if (suggestPlace(k, g) !== want) problems.push('suggested for ' + k + '/' + g + ': ' + suggestPlace(k, g));
    }
    // Moved by the access points, or kept for later (1.223.0).
    const { movesWords, savedWords } = await import('../modules/net-linux/ui/sorting.js');
    if (!/access points move it/.test(movesWords(true)) || !/once panel looks after/.test(movesWords(false))) problems.push('moves words: ' + movesWords(true));
    if (!/Moved\./.test(savedWords('isolated', true)) || savedWords('isolated', false) !== 'Saved.' || savedWords('blocked', true) !== 'Saved.') {
      problems.push('saved words: ' + savedWords('isolated', true));
    }
  }
  for (const writer of [true, false]) {
    const root = el('div', {});
    const c = ctx(root);
    const sent = [];
    let places = { devices: [
      { mac: 'aa:aa:aa:aa:aa:01', state: 'sorted', place: 'home' },
      { mac: 'aa:aa:aa:aa:aa:02', state: 'new', last_addr: '192.168.50.23' },
      { mac: 'aa:aa:aa:aa:aa:03', state: 'new' },
      { mac: 'aa:aa:aa:aa:aa:09', state: 'unsorted' },
    ] };
    c.can = (perm) => writer || perm !== 'core.user.write';
    c.api = async (path) => (String(path) === '/pulse' ? pulse : String(path) === '/sharing' ? { router: true, sharing: true } : reply());
    c.core = async (path, opts) => {
      if (opts && opts.method === 'POST') {
        sent.push(path + ' ' + JSON.stringify(opts.body));
        if (path === '/api/device-place') places = { devices: places.devices.map((d) => (opts.body.macs.includes(d.mac) ? { ...d, state: 'sorted', place: opts.body.place } : d)) };
        return { ok: true };
      }
      if (path === '/api/device-places') return places;
      if (path === '/api/people') return { people: [], owners: {} };
      return path === '/api/net-devices' ? known : {};
    };
    const stop = await bundle.default(c);
    await new Promise((r) => setTimeout(r, 40));
    const badges = walk(root).filter((n) => /\bdevnewbadge\b/.test(cls(n)) && !n.hidden).map((n) => n.textContent);
    if (badges.join(',') !== 'New,New') problems.push('New in the list: ' + badges.join(','));
    const block = walk(root).find((n) => /\bdevsort\b/.test(cls(n)));
    if (!writer) {
      if (block && !block.hidden) problems.push('sorting offered to an account that may not');
      if (typeof stop === 'function') stop();
      continue;
    }
    if (!block || block.hidden || !/2 new devices — need a look/.test(texts(block)) || !/1 unsorted/.test(texts(block))) {
      problems.push('the sorting block: ' + (block ? texts(block) : 'none'));
      continue;
    }
    const sels = walk(block).filter((n) => n.tagName === 'select');
    if (sels.map((x) => x.value).join(',') !== 'isolated,') problems.push('suggested: ' + sels.map((x) => x.value).join(','));
    sels[1].value = 'blocked';
    for (const fn of sels[1]._on.change || []) await fn({});
    const go = walk(block).find((n) => n.tagName === 'button' && /^Sort these 2$/.test(n.textContent || ''));
    if (!go) { problems.push('no Sort these 2: ' + texts(block)); continue; }
    if (typeof go.onclick === 'function') await go.onclick({ target: go });
    for (const fn of (go._on && go._on.click) || []) await fn({ target: go });
    await new Promise((r) => setTimeout(r, 30));
    if (sent.join('; ') !== '/api/device-place {"macs":["aa:aa:aa:aa:aa:02"],"place":"isolated"}; /api/device-place {"macs":["aa:aa:aa:aa:aa:03"],"place":"blocked"}') {
      problems.push('sorted as ' + sent.join('; '));
    }
    const after = walk(root).find((n) => /\bdevsort\b/.test(cls(n)));
    if (!after || after.hidden || !/Unsorted devices/.test(texts(after))) problems.push('after sorting: ' + (after ? texts(after) : 'none'));
    if (walk(root).some((n) => /\bdevnewbadge\b/.test(cls(n)) && !n.hidden)) problems.push('still New in the list after sorting');
    if (typeof stop === 'function') stop();
  }
  /* 1.136.0: a device paused stays marked when the next reading paints
   * the list again, not only when the pauses are read. */
  {
    const { devicesCard } = await import('../modules/net-linux/ui/devices.js');
    const c2 = ctx(el('div', {}));
    c2.can = () => true;
    c2.core = async (path) => (path === '/api/device-pause' ? { available: true, paused: [{ mac: 'aa:aa:aa:aa:aa:02' }] } : {});
    const card = devicesCard(c2);
    card.paint(pulse);
    await new Promise((r) => setTimeout(r, 20));
    card.paint(pulse);
    const shownPaused = walk(card.node).filter((n) => /\bdevpaused\b/.test(cls(n)) && !n.hidden).length;
    if (shownPaused !== 1) problems.push('paused in the list after the next reading: ' + shownPaused);
  }
  /* 1.196.0: which Wi-Fi each device is on -- the access point, the
   * network and the signal under its name, amber when weak; nothing for
   * one on a cable; the facts in its drawer. */
  {
    const dv = await import('../modules/net-linux/ui/devices.js');
    const w1 = dv.viaWords({ via: 'Hallway', network: 'Home-5', band: '5', signal_dbm: -58, connected_sec: 60 });
    if (!w1 || w1.line !== 'on Hallway \u00b7 \u201cHome-5\u201d 5 GHz \u00b7 good signal' || w1.weak) problems.push('via: ' + JSON.stringify(w1));
    const w2 = dv.viaWords({ own: true, network: 'Attic', band: '2.4', signal_dbm: -80 });
    if (!w2 || w2.line !== 'on this panel\u2019s Wi-Fi \u00b7 \u201cAttic\u201d 2.4 GHz \u00b7 weak signal' || !w2.weak) problems.push('own: ' + JSON.stringify(w2));
    if (dv.viaWords(null) !== null || dv.viaWords({ via: 'X' }).line !== 'on X') problems.push('none or bare');
    if (JSON.stringify(w1.facts) !== JSON.stringify([['Wi-Fi', 'Hallway, \u201cHome-5\u201d 5 GHz'], ['Signal', 'good (\u221258 dBm)']])) problems.push('facts: ' + JSON.stringify(w1.facts));
    const c3 = ctx(el('div', {}));
    c3.can = () => true;
    const first = pulse.devices[0].mac;
    c3.core = async (path) => (path === '/api/wifi-devices' ? { devices: { [first]: { via: 'Hallway', network: 'Home', band: '2.4', signal_dbm: -80 } } } : {});
    const card = dv.devicesCard(c3);
    card.paint(pulse);
    await new Promise((r) => setTimeout(r, 20));
    card.paint(pulse);
    const vias = walk(card.node).filter((n) => /\bdevvia\b/.test(cls(n)) && !n.hidden);
    if (vias.length !== 1 || !/on Hallway/.test(vias[0].textContent) || !/\bamber\b/.test(cls(vias[0]))) {
      problems.push('the Wi-Fi line in the list: ' + vias.map((n) => n.textContent + ' ' + cls(n)).join('; '));
    }
  }
  /* 1.206.0: data use this month -- a column in each row, the list in
   * order of it when asked, and a device's twelve months in its drawer. */
  {
    const dv = await import('../modules/net-linux/ui/devices.js');
    const [a, b] = [pulse.devices[0].mac, pulse.devices[1].mac];
    const use = { [b]: { down: 5e9, up: 1e8 }, [a]: { down: 1e6, up: 0 } };
    if (dv.mostDataFirst(pulse.devices, use)[0].mac !== b) problems.push('most data first: ' + dv.mostDataFirst(pulse.devices, use).map((d) => d.mac).join(','));
    if (dv.dataWords(63.4e9) !== '63 GB' || dv.dataWords(4.21e9) !== '4.2 GB' || dv.dataWords(999) !== '999 B') problems.push('data words');
    if (dv.monthWords('2025-12', '2026-11') !== 'Dec 2025' || dv.monthWords('2026-03', '2026-11') !== 'Mar') problems.push('month words');
    const c7 = ctx(el('div', {}));
    c7.can = () => true;
    // Oldest first, this month last, as the panel answers.
    const months = Array.from({ length: 12 }, (_, i) => ({ month: i === 0 ? '2025-12' : '2026-' + String(i).padStart(2, '0'), down: i === 11 ? 4e9 : 0, up: i === 11 ? 1e9 : 0 }));
    c7.core = async (path) => (path === '/api/device-data' ? { month: '2026-11', devices: use }
      : path === '/api/device-data/' + b ? { month: '2026-11', counting_since: '2026-11-02', months } : {});
    const card = dv.devicesCard(c7);
    card.paint(pulse);
    await new Promise((r) => setTimeout(r, 20));
    card.paint(pulse);
    const totals = walk(card.node).filter((n) => n.attrs && n.attrs['data-key'] === 'month').map((n) => n.textContent);
    if (!totals.includes('5.1 GB') || !totals.includes('1 MB') || !totals.includes('–')) problems.push('the month column: ' + totals.join(', '));
    const order = walk(card.node).find((n) => /\bdevorder\b/.test(cls(n)));
    order.value = 'month';
    for (const fn of (order._on && order._on.change) || []) fn({});
    const first = walk(card.node).find((n) => n.tagName === 'button' && /\bdevrow\b/.test(cls(n)));
    if (!first || first.device.mac !== b) problems.push('ordered by the month: ' + (first && first.device.mac));
    let opened = null;
    c7.drawer = { open: (title, fill) => { opened = el('div', {}); fill(opened); } };
    for (const fn of (first._on && first._on.click) || []) fn({});
    await new Promise((r) => setTimeout(r, 20));
    const words = opened ? walk(opened).map((n) => (n.children && n.children.length ? '' : n.textContent || '')).filter(Boolean).join('|') : '';
    if (!/5 GB\| this month · ↓ 4 GB down, ↑ 1 GB up/.test(words) || !/Nov\|5 GB/.test(words) || !/Dec 2025\|–/.test(words) || !/Counted since 2 Nov 2026/.test(words)) problems.push('the drawer: ' + words);
  }
  /* 1.199.7: searching the devices -- by name, MAC any way it is written,
   * or IP address; one asleep found too, with the address it last had. */
  {
    const dv = await import('../modules/net-linux/ui/devices.js');
    const tv = pulse.devices[1];
    const labels = { 'aa:aa:aa:aa:aa:03': { name: 'Office PC' } };
    for (const [q, want] of [['apple', true], ['appletv', true], ['APPLE TV', true], ['192.168.50.23', true], ['50.2', true], ['fd00', true],
      ['aa:aa:aa:aa:aa:02', true], ['aa-aa-aa-aa-aa-02', true], ['aaaaaaaaaa02', true], ['aa02', true], ['printer', false], ['192.168.50.9', false], ['', true]]) {
      if (dv.deviceMatches(tv, q, labels) !== want) problems.push('matches ' + JSON.stringify(q) + ': ' + !want);
    }
    if (!dv.deviceMatches(pulse.devices[2], 'office pc', labels) || !dv.deviceMatches(dv.asleepRow(known.devices[2]), '50.77', {})) problems.push('a given name, a last address');
    const c6 = ctx(el('div', {}));
    c6.can = () => false;
    c6.core = async (path) => (path === '/api/device-labels' ? { labels, kinds: [] } : {});
    const card = dv.devicesCard(c6);
    card.setKnown(known.devices);
    card.paint(pulse);
    await new Promise((r) => setTimeout(r, 20));
    const box = walk(card.node).find((n) => n.tagName === 'input' && n.attrs['aria-label'] === 'Search the devices');
    const shownRows = () => walk(card.node).filter((n) => /\bdevrow\b/.test(cls(n)));
    if (!box || box.attrs.placeholder !== 'Search by name, MAC or IP address') problems.push('no search box');
    else {
      box.value = 'office'; card.paint(pulse);
      let r = shownRows();
      if (r.length !== 1 || !/Office PC/.test(texts(r[0]))) problems.push('by name: ' + r.map(texts).join(' / '));
      box.value = '50.77'; card.paint(pulse);
      r = shownRows();
      if (r.length !== 1 || !/\bdevasleep\b/.test(cls(r[0])) || !/away · last seen .* · 192\.168\.50\.77/.test(texts(r[0]))) problems.push('asleep: ' + r.map((n) => texts(n) + ' ' + cls(n)).join(' / '));
      box.value = 'nothing-like-it'; card.paint(pulse);
      if (shownRows().length || !/No device matches “nothing-like-it”/.test(texts(card.node))) problems.push('nothing found isn’t said');
      box.value = ''; card.paint(pulse);
      if (shownRows().length !== 3) problems.push('cleared: ' + shownRows().length);
    }
  }
  /* 1.224.0: "Seen this week" -- the devices away in the last 7 days,
   * folded until opened and remembered; a device away opens with when it
   * was seen, and is forgotten after asking. */
  {
    const dv = await import('../modules/net-linux/ui/devices.js');
    const NOW = new Date(2026, 11, 2, 18, 0);
    for (const [at, want] of [[new Date(2026, 11, 2, 14, 2), 'today 14:02'], [new Date(2026, 11, 1, 21, 40), 'yesterday 21:40'],
      [new Date(2026, 10, 28, 9, 0), 'Saturday'], [new Date(2026, 2, 14, 9, 0), '14 March'], [new Date(2025, 2, 14, 9, 0), '14 March 2025']]) {
      if (dv.seenWords(at.toISOString(), NOW) !== want) problems.push('seen ' + want + ': ' + dv.seenWords(at.toISOString(), NOW));
    }
    if (dv.seenWords('', NOW) !== '') problems.push('seen never');
    const ago = (days) => new Date(Date.now() - days * 86400000).toISOString();
    const week = dv.seenThisWeek([{ mac: 'a', last_seen: ago(1) }, { mac: 'b', last_seen: ago(6.9) }, { mac: 'c', last_seen: ago(8) }, { mac: 'd' }]);
    if (week.map((k) => k.mac).join() !== 'a,b') problems.push('this week: ' + week.map((k) => k.mac).join());

    const kept = new Map();
    globalThis.localStorage = { getItem: (k) => (kept.has(k) ? kept.get(k) : null), setItem: (k, v) => kept.set(k, String(v)) };
    const away = [
      { mac: 'aa:aa:aa:aa:aa:11', last_seen: ago(1), first_seen: '2026-03-14T10:00:00Z', last_addr: '192.168.50.53' },
      { mac: 'aa:aa:aa:aa:aa:12', last_seen: ago(3), last_addr: '192.168.50.41' },
      { mac: 'aa:aa:aa:aa:aa:13', last_seen: ago(30), last_addr: '192.168.50.60' },
    ];
    const labels = { 'aa:aa:aa:aa:aa:11': { name: 'PlayStation' } };
    const posted = [];
    let drawer = null;
    let forgetSays = { ok: true, forgotten: true };
    const c7 = ctx(el('div', {}));
    c7.can = () => true;
    c7.drawer = { open: (title, build) => { drawer = { title, body: el('div', {}) }; build(drawer.body); }, close: () => { drawer = null; } };
    c7.core = async (path, opts) => {
      if (opts && opts.method === 'POST') { posted.push(path + ' ' + JSON.stringify(opts.body)); return path === '/api/device-forget' ? forgetSays : { ok: true }; }
      return path === '/api/device-labels' ? { labels, kinds: [] } : {};
    };
    c7.button = (label, fn, o) => { const b = el('button', { type: 'button', class: 'btn ' + ((o && o.class) || ''), text: label }); b.addEventListener('click', () => fn()); return b; };
    const card = dv.devicesCard(c7);
    card.setKnown([...known.devices, ...away]);
    card.paint(pulse);
    await new Promise((r) => setTimeout(r, 20));
    const weekBtn = walk(card.node).find((n) => /\bdevweek\b/.test(cls(n)) && n.tagName === 'button');
    const weekRows = () => walk(walk(card.node).find((n) => /\bdevweekrows\b/.test(cls(n)))).filter((n) => /\bdevrow\b/.test(cls(n)));
    if (!weekBtn || weekBtn.hidden || weekBtn.textContent !== 'Seen this week · 2' || weekBtn.attrs['aria-expanded'] !== 'false' || weekRows().length) {
      problems.push('the fold, folded: ' + (weekBtn && weekBtn.textContent) + ' ' + weekRows().length);
    }
    if (!/3 online · 2 seen this week · busiest now first/.test(texts(card.node))) problems.push('the line on top: ' + texts(card.node).slice(0, 200));
    for (const fn of (weekBtn._on && weekBtn._on.click) || []) fn({});
    await new Promise((r) => setTimeout(r, 10));
    const wr = weekRows();
    if (wr.length !== 2 || !/PlayStation/.test(texts(wr[0])) || !/away · last seen yesterday .* · 192\.168\.50\.53/.test(texts(wr[0])) || kept.get('panel.devices.week') !== 'open') {
      problems.push('the fold, open: ' + wr.map(texts).join(' / ') + ' ' + kept.get('panel.devices.week'));
    }
    // Remembered: a new card opens it again.
    const again = dv.devicesCard(c7);
    again.setKnown(away);
    again.paint(pulse);
    if (walk(again.node).filter((n) => /\bdevweekrows\b/.test(cls(n)) && !n.hidden).length !== 1) problems.push('the fold not remembered');
    // A device away: its drawer, and forgetting it after asking.
    for (const fn of (wr[0]._on && wr[0]._on.click) || []) fn({});
    await new Promise((r) => setTimeout(r, 10));
    const dt = drawer ? texts(drawer.body) : '';
    if (!drawer || drawer.title !== 'PlayStation' || !/Last seen[ |]*yesterday/.test(dt) || !/First seen[ |]*14 March/.test(dt) || !/192\.168\.50\.53/.test(dt) || /Download, the last hour/.test(dt)) {
      problems.push('a device away, its drawer: ' + dt.slice(0, 400));
    }
    const btnIn = (re) => walk(drawer.body).find((n) => n.tagName === 'button' && re.test(n.textContent || ''));
    const press = async (b) => { for (const fn of (b && b._on && b._on.click) || []) await fn({}); await new Promise((r) => setTimeout(r, 10)); };
    await press(btnIn(/^Forget PlayStation…$/));
    if (posted.some((p) => p.startsWith('/api/device-forget'))) problems.push('forgotten without asking');
    forgetSays = { ok: false, problem: 'Its reserved address could not be freed: a DHCP or DNS change is waiting to be confirmed' };
    await press(btnIn(/^Forget it$/));
    if (!drawer || !/reserved address could not be freed/.test(texts(drawer.body))) problems.push('a refusal not said');
    forgetSays = { ok: true, forgotten: true };
    await press(btnIn(/^Forget it$/));
    if (drawer || posted.filter((p) => p === '/api/device-forget {"mac":"aa:aa:aa:aa:aa:11"}').length !== 2) problems.push('forgetting: ' + posted.join('; '));
    if (weekBtn.textContent !== 'Seen this week · 1' || weekRows().length !== 1) problems.push('still listed: ' + weekBtn.textContent);
    // Searching finds every device away, older than a week too; the fold steps aside.
    const box = walk(card.node).find((n) => n.tagName === 'input' && n.attrs['aria-label'] === 'Search the devices');
    box.value = '50.60'; card.paint(pulse);
    if (!weekBtn.hidden || !walk(card.node).some((n) => /\bdevrow\b/.test(cls(n)) && /192\.168\.50\.60/.test(texts(n)))) problems.push('a search, older than a week');
    delete globalThis.localStorage;
  }
  /* 1.197.0: a device's name and kind as given -- the row says them, its
   * drawer saves them -- and "Find a device…": a phone found by its code,
   * a plug by listening; nothing to find or name for who may not. */
  {
    const nm = await import('../modules/net-linux/ui/naming.js');
    const kinds = [{ id: 'phone', words: 'Phone' }, { id: 'plug', words: 'Smart plug' }];
    const labels = { m1: { name: 'Anna\u2019s iPhone', kind: 'phone' }, m2: { kind: 'plug' } };
    if (nm.nameOf(labels, { mac: 'm1', name: 'iPhone' }) !== 'Anna\u2019s iPhone' || nm.nameOf(labels, { mac: 'm3', name: 'iPhone' }) !== 'iPhone') problems.push('nameOf');
    if (nm.kindText(labels, kinds, { mac: 'm2', device: { maker: 'Espressif Inc.' } }) !== 'Smart plug \u00b7 Espressif Inc.' || nm.kindText(labels, kinds, { mac: 'm3' }) !== '') problems.push('kindText');
    const fw = nm.foundWords({ mac: 'aa:01', own: 'ESP_3A2B1C', guess: '', maker: 'Espressif', addr: '192.168.1.57' });
    if (fw.title !== 'ESP_3A2B1C' || fw.hint !== 'Espressif \u00b7 192.168.1.57 \u00b7 aa:01') problems.push('foundWords: ' + JSON.stringify(fw));

    const dv = await import('../modules/net-linux/ui/devices.js');
    const first = pulse.devices[0];
    const posted = [];
    let finds = 0;
    let drawer = null;
    const c4 = ctx(el('div', {}));
    c4.can = () => true;
    c4.drawer = { open: (title, build) => { drawer = { title, body: el('div', {}) }; build(drawer.body); }, close: () => { drawer = null; } };
    c4.core = async (path, opts) => {
      if (opts && opts.method === 'POST') {
        posted.push(path + ' ' + JSON.stringify(opts.body));
        if (path === '/api/device-find') return opts.body.kind === 'here'
          ? { ok: true, token: 'abc123', url: 'http://panel/here/abc123', code: ['101', '010', '101'] } : { ok: true, token: 'def456' };
        return { ok: true };
      }
      if (path === '/api/device-labels') return { labels: { [first.mac]: { name: 'Hallway plug', kind: 'plug' } }, kinds };
      if (path === '/api/device-find/abc123') return ++finds < 2 ? { ok: true, found: null } : { ok: true, found: { mac: 'aa:bb:cc:00:00:22', own: 'iPhone', addr: '192.168.1.35' } };
      if (path === '/api/device-find/def456') return { ok: true, asked: [{ mac: 'aa:bb:cc:00:00:57', own: 'ESP_3A2B1C', maker: 'Espressif', addr: '192.168.1.57' }] };
      if (path === '/api/people') return { people: [] };
      return {};
    };
    const realTimeout = globalThis.setTimeout;
    globalThis.setTimeout = (fn, ms, ...rest) => (ms === 2000 || ms === 3000 ? realTimeout(fn, 1, ...rest) : realTimeout(fn, ms, ...rest));
    try {
      const card = dv.devicesCard(c4);
      card.paint(pulse);
      await new Promise((r) => realTimeout(r, 20));
      if (!/Hallway plug/.test(texts(card.node)) || !/Smart plug/.test(texts(card.node))) problems.push('the given name in the list: ' + texts(card.node).slice(0, 200));
      // Its drawer: the name and kind, saved.
      const row = walk(card.node).find((n) => n.tagName === 'button' && n.device && n.device.mac === first.mac);
      for (const fn of (row._on && row._on.click) || []) await fn({});
      if (!drawer || drawer.title !== 'Hallway plug') problems.push('the drawer: ' + (drawer && drawer.title));
      const nameIn = walk(drawer.body).find((n) => n.tagName === 'input' && n.attrs && n.attrs['aria-label'] === 'Its name');
      if (!nameIn || nameIn.value !== 'Hallway plug') problems.push('the name field: ' + (nameIn && nameIn.value));
      else {
        nameIn.value = 'Kitchen plug';
        const save = walk(drawer.body).find((n) => n.tagName === 'button' && n.textContent === 'Save');
        for (const fn of (save._on && save._on.click) || []) await fn({});
        if (posted[0] !== '/api/device-label {"mac":"' + first.mac + '","name":"Kitchen plug","kind":"plug"}') problems.push('saved: ' + posted.join('; '));
      }
      // Find a device: a phone, by its code.
      posted.length = 0;
      const find = walk(card.node).find((n) => n.tagName === 'button' && /Find a device/.test(n.textContent || ''));
      if (!find) problems.push('no Find a device');
      else {
        await find.onclick({});
        const phoneRow = walk(drawer.body).find((n) => n.tagName === 'button' && /\bdevfindhere\b/.test(cls(n)));
        phoneRow.onclick({}); // asks until the device is found
        for (let i = 0; i < 50 && !/here\/abc123/.test(texts(drawer.body)); i++) await new Promise((r) => realTimeout(r, 2));
        if (!walk(drawer.body).some((n) => /\bqrcode\b/.test(cls(n))) || !/http:\/\/panel\/here\/abc123/.test(texts(drawer.body))) problems.push('the code: ' + texts(drawer.body));
        for (let i = 0; i < 50 && !/Found: aa:bb:cc:00:00:22|Found: iPhone/.test(texts(drawer.body)); i++) await new Promise((r) => realTimeout(r, 5));
        if (!/Found: iPhone/.test(texts(drawer.body)) || !walk(drawer.body).some((n) => n.attrs && n.attrs['aria-label'] === 'Its name')) problems.push('found: ' + texts(drawer.body));
        // And a plug, by listening.
        const again = walk(drawer.body).find((n) => n.tagName === 'button' && n.textContent === 'Find another');
        await again.onclick({});
        // Not awaited: it listens until a device is chosen.
        walk(drawer.body).find((n) => n.tagName === 'button' && /\bdevfindlisten\b/.test(cls(n))).onclick({});
        for (let i = 0; i < 50 && !/ESP_3A2B1C/.test(texts(drawer.body)); i++) await new Promise((r) => realTimeout(r, 5));
        const pick = walk(drawer.body).find((n) => n.tagName === 'button' && n.attrs && n.attrs['data-mac'] === 'aa:bb:cc:00:00:57');
        if (!pick || !/One device asked/.test(texts(drawer.body))) problems.push('listened: ' + texts(drawer.body));
        else {
          await pick.onclick({});
          if (!/Found: ESP_3A2B1C/.test(texts(drawer.body))) problems.push('chosen: ' + texts(drawer.body));
        }
        if (posted.join('; ') !== '/api/device-find {"kind":"here","host":""}; /api/device-find {"kind":"listen"}') problems.push('asked: ' + posted.join('; '));
        drawer = null;
      }
      // Who may not name devices: no Find, no form.
      const c5 = ctx(el('div', {}));
      c5.can = (p) => p !== 'core.user.write';
      c5.core = async () => ({});
      const card5 = dv.devicesCard(c5);
      card5.paint(pulse);
      if (walk(card5.node).some((n) => n.tagName === 'button' && /Find a device/.test(n.textContent || ''))) problems.push('Find for who may not name');
    } finally {
      globalThis.setTimeout = realTimeout;
    }
  }
  const off = await mountWith({ ...pulse, accounting: false }, { router: true, sharing: true });
  if (!/isn’t being counted/.test(texts(off.root))) problems.push('no accounting isn’t said');
  if (problems.length) {
    console.error(`  FAIL the Devices card: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the Devices card: tiles for the line, devices by name busiest first, gaps as gaps, the asleep named, a row opens its drawer');
  }
} catch (err) {
  console.error(`  FAIL the Devices card can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* Every module with a page has its own icon in the menu and on its cards
 * (1.145.0): Wi-Fi had none in the menu and drew the More sheet's three
 * dots, read as "more" rather than as Wi-Fi. */
{
  const fs = await import('node:fs');
  const src = fs.readFileSync('web/app.js', 'utf8');
  const keysOf = (name) => {
    const at = src.indexOf('const ' + name + ' = {');
    const body = src.slice(at, src.indexOf('\n};', at));
    return new Set([...body.matchAll(/^\s+'?([\w/]+)'?:\s*'M/gm)].map((m) => m[1]));
  };
  const tabs = keysOf('TAB_ICONS');
  const cards = keysOf('MODULE_ICONS');
  const missing = [];
  for (const f of fs.readdirSync('etc').filter((n) => /^module-.*\.json$/.test(n))) {
    const m = JSON.parse(fs.readFileSync('etc/' + f, 'utf8'));
    if (!m.nav || !m.ui) continue;
    if (!tabs.has('m/' + m.id)) missing.push(m.id + ' in the menu');
    if (!cards.has(m.id)) missing.push(m.id + ' on its cards');
  }
  if (!tabs.size || !cards.size || missing.length) {
    console.error(`  FAIL modules without an icon: ${missing.join(', ') || 'the icon lists not found'}`);
    failed++;
  } else {
    console.log('  ok   every module with a page has its icon in the menu and on its cards');
  }
}

/* THE WI-FI PAGE (1.145.0; decisions 216-219): what the Wi-Fi is now --
 * its name, the password behind Show, the band, the join code -- the
 * settings filled from it, a band changing the channels offered, Save
 * asking first in a drawer that shows the new name and password and the
 * three minutes, the change sent as the daemon takes it, a refusal said
 * in the drawer; the form left alone while it has the focus; the devices
 * with their signal; and no form for who may only look. */
try {
  const wifiUI = await import('../modules/wifi-linux/ui/index.js');
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const shown = (root) => {
    const out = [];
    (function w(n) { if (!n || n.hidden) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const texts = (n) => shown(n).map((k) => k.textContent || '').filter(Boolean).join(' | ');
  const press = async (b) => {
    // Nothing to press is a problem said, not a crash.
    if (!b) { problems.push('nothing to press'); return; }
    if (typeof b.onclick === 'function') await b.onclick({ target: b });
    for (const fn of (b._on && b._on.click) || []) await fn({ target: b });
  };
  const fire = (n, type) => { for (const fn of (n._on && n._on[type]) || []) fn({ target: n }); };
  const button = (root, re) => shown(root).find((n) => n.tagName === 'button' && re.test(n.textContent || ''));
  const card = (root, c) => walk(root).find((n) => new RegExp('\\b' + c + '\\b').test(cls(n)));
  const labelled = (root, l) => walk(root).find((n) => n.attrs && n.attrs['aria-label'] === l);
  const problems = [];
  const overview = (extra) => Object.assign({ iface: 'wlan0', radio: true, ap: true,
    channels: { '2.4': [1, 6, 11], '5': [36, 40, 44, 48] },
    settings: { iface: 'wlan0', ssid: 'Home', passphrase: 'correct horse', band: '5', channel: 0, country: 'NL' },
    hand_written: false, running: true, lan: true, problems: [],
    stations: [{ mac: 'aa:bb:cc:dd:ee:01', signal_dbm: -50, connected_sec: 60, name: 'iphone', address: '192.168.50.20' },
      { mac: 'aa:bb:cc:dd:ee:02', signal_dbm: -80, connected_sec: 5 },
      // A radio that does not say (1.145.3: the Pi 4's read "strong (0 dBm)").
      { mac: 'aa:bb:cc:dd:ee:03', connected_sec: 1514, tx_mbps: 86.6, rx_mbps: 86.6 },
      // And 0 dBm, as a panel before 1.145.3 sends it.
      { mac: 'aa:bb:cc:dd:ee:04', signal_dbm: 0, connected_sec: 2 }],
    join_code: ['101', '010', '101'], window_seconds: 180 }, extra);
  const mountWith = async (ov, { canWrite = true, answer } = {}) => {
    const root = el('div', {});
    const c = ctx(root);
    const posted = [];
    let got = ov;
    c.can = (p) => (p === 'wifi.write' ? canWrite : true);
    c.api = async (path, opts) => {
      if (String(path) === '/overview') return got;
      posted.push(path + ' ' + JSON.stringify((opts && opts.body) || {}));
      return answer ? answer() : { ok: true, pending: { subject: 'wifi' } };
    };
    let drawer = null;
    c.drawer = { open: (title, build) => { drawer = { title, body: el('div', {}) }; build(drawer.body); }, close: () => { drawer = null; } };
    // The page's ten-second refresh, caught to be run by hand.
    let again = null;
    const realTimeout = globalThis.setTimeout;
    globalThis.setTimeout = (fn, ms, ...rest) => (ms === 10000 ? ((again = fn), 0) : realTimeout(fn, ms, ...rest));
    let stop;
    try { stop = await wifiUI.default(c); } finally { globalThis.setTimeout = realTimeout; }
    return { root, stop, posted, drawer: () => drawer, refresh: async (next) => { if (next) got = next; const r = again; await r(); }, setGot: (g) => { got = g; } };
  };

  let pg;
  let t;
  /* THE NEW LOOK (1.163.0; decisions 275-276): one page -- the sentence,
   * the card to join it, the devices, the settings as rows that open one
   * drawer with every field; Save asking first as before. */
  const dur = (n) => n + 's';
  // A row is a button by what it holds; nothing found is a problem said, not a crash.
  const rowButton = (root, re) => shown(root).find((n) => n.tagName === 'button' && re.test(texts(n)));
  const pressed = async (b, what) => { if (!b) { problems.push('nothing to press: ' + what); return; } await press(b); };
  for (const [got, want] of [
    [wifiUI.wifiSentence(null), 'Reading the Wi-Fi\u2026'],
    [wifiUI.wifiSentence({ unavailable: 'x', iface: 'wlan0' }), 'The Wi-Fi can’t be read.'],
    [wifiUI.wifiSentence({ iface: '' }), 'This machine has no Wi-Fi.'],
    [wifiUI.wifiSentence({ iface: 'wlan0', settings: null }), 'The Wi-Fi isn’t set up yet.'],
    [wifiUI.wifiSentence({ iface: 'wlan0', settings: { ssid: 'Home', band: '5' }, running: false, stations: [{}] }), '\u201cHome\u201d is off.'],
    [wifiUI.wifiSentence({ iface: 'wlan0', settings: { ssid: 'Home', band: '5' }, running: true }), '\u201cHome\u201d is on, 5 GHz. Nothing is on it.'],
    [wifiUI.wifiSentence({ iface: 'wlan0', settings: { ssid: 'Home', band: '2.4' }, running: true, stations: [{}] }), '\u201cHome\u201d is on, 2.4 GHz. One device is on it.'],
    [wifiUI.wifiSentence({ iface: 'wlan0', settings: { ssid: 'Home', band: '5' }, running: true, stations: [{}, {}, {}] }), '\u201cHome\u201d is on, 5 GHz. 3 devices are on it.'],
    [wifiUI.bandLine({ band: '5', channel: 36 }), '5 GHz, channel 36'],
    [wifiUI.bandLine({ band: '2.4', channel: 0 }), '2.4 GHz, channel chosen by the panel'],
  ]) if (got !== want) problems.push('words: ' + got);
  const sw = (x) => { const w = wifiUI.stationWords(x, dur); return [w.title, w.hint, w.signal, w.weak ? 'weak!' : ''].join('/'); };
  for (const [got, want] of [
    [sw({ mac: 'm1', name: 'iphone', address: '10.0.0.2', signal_dbm: -50, connected_sec: 60 }), 'iphone/10.0.0.2 \u00b7 m1 \u00b7 connected 60s/strong/'],
    [sw({ mac: 'm2', signal_dbm: -80, connected_sec: 5 }), 'm2/connected 5s/weak/weak!'],
    [sw({ mac: 'm3', tx_mbps: 86.64, connected_sec: 1 }), 'm3/connected 1s/sent at 86.6 Mb/s/'],
    [sw({ mac: 'm4', signal_dbm: 0, tx_mbps: 0, connected_sec: 2 }), 'm4/connected 2s/signal not reported/'],
  ]) if (got !== want) problems.push('a device: ' + got);

  pg = await mountWith(overview());
  const nline = () => texts(walk(pg.root).find((n) => /\bwfline\b/.test(cls(n))));
  if (nline() !== '\u201cHome\u201d is on, 5 GHz. 4 devices are on it.') problems.push('the line: ' + nline());
  if (headsOf(pg.root) !== 'On the Wi-Fi now:teal | Settings:grey') problems.push('the headings: ' + headsOf(pg.root));
  let join = card(pg.root, 'wfjoin');
  t = texts(join);
  if (t !== 'Join \u201cHome\u201d | Password | \u2022\u2022\u2022\u2022\u2022\u2022\u2022\u2022\u2022\u2022 | Show | Point a phone\u2019s camera at it to join.') problems.push('join: ' + t);
  const svg0 = walk(join).find((n) => n.tagName === 'svg');
  if (!svg0 || svg0.rows.join() !== '101,010,101' || svg0.label !== 'A QR code that joins Home') problems.push('the join code');
  const show = button(join, /^Show$/);
  await press(show);
  if (!/correct horse \| Hide/.test(texts(join)) || button(join, /^Hide$/) !== show) problems.push('Show: ' + texts(join));
  await press(show);
  if (/correct horse/.test(texts(join))) problems.push('Hide');
  t = texts(card(pg.root, 'wfdevices'));
  if (t !== 'On the Wi-Fi now | iphone | 192.168.50.20 \u00b7 aa:bb:cc:dd:ee:01 \u00b7 connected 60s | strong | aa:bb:cc:dd:ee:02 | connected 5s | weak'
    + ' | aa:bb:cc:dd:ee:03 | connected 1514s | sent at 86.6 Mb/s | aa:bb:cc:dd:ee:04 | connected 2s | signal not reported') problems.push('devices: ' + t);
  if (!walk(card(pg.root, 'wfdevices')).some((n) => /\bwfsig amber\b/.test(cls(n)) && n.textContent === 'weak')
    || walk(card(pg.root, 'wfdevices')).filter((n) => /\bamber\b/.test(cls(n))).length !== 1) problems.push('the weak one, amber');
  t = texts(card(pg.root, 'wfsettings'));
  if (t !== 'Settings | Name | Home | \u203a | Password | \u2022\u2022\u2022\u2022\u2022\u2022\u2022\u2022\u2022\u2022 | \u203a | Band | 5 GHz, channel chosen by the panel | \u203a | Country | Netherlands | \u203a') problems.push('settings: ' + t);
  // A refresh keeps what is under the keyboard: Show, the rows, the code.
  const row0 = rowButton(card(pg.root, 'wfsettings'), /Name/);
  if (!row0) problems.push('no Name row');
  await pg.refresh();
  if (button(card(pg.root, 'wfjoin'), /^Show$/) !== show || rowButton(card(pg.root, 'wfsettings'), /Name/) !== row0
    || walk(card(pg.root, 'wfjoin')).find((n) => n.tagName === 'svg') !== svg0) problems.push('a refresh drew it all again');
  // ...and draws what changed: the name alone (the code's label), the code alone, no code.
  await pg.refresh(overview({ settings: { iface: 'wlan0', ssid: 'Loft', passphrase: 'correct horse', band: '5', channel: 0, country: 'NL' } }));
  if ((walk(card(pg.root, 'wfjoin')).find((n) => n.tagName === 'svg') || {}).label !== 'A QR code that joins Loft') problems.push('the code not named again');
  await pg.refresh(overview({ join_code: ['000', '000', '000'] }));
  if ((walk(card(pg.root, 'wfjoin')).find((n) => n.tagName === 'svg') || { rows: [] }).rows.join() !== '000,000,000') problems.push('the code not drawn again');
  await pg.refresh(overview({ join_code: [] }));
  if (walk(card(pg.root, 'wfjoin')).some((n) => n.tagName === 'svg')) problems.push('a code with nothing in it');
  await pg.refresh(overview({ settings: { iface: 'wlan0', ssid: 'Attic', passphrase: 'correct horse', band: '5', channel: 40, country: 'NL' }, join_code: ['111', '000', '111'] }));
  if (!/Name \| Attic/.test(texts(card(pg.root, 'wfsettings'))) || !/5 GHz, channel 40/.test(texts(card(pg.root, 'wfsettings')))
    || !/Join \u201cAttic\u201d/.test(texts(card(pg.root, 'wfjoin'))) || walk(card(pg.root, 'wfjoin')).find((n) => n.tagName === 'svg').rows.join() !== '111,000,111'
    || nline() !== '\u201cAttic\u201d is on, 5 GHz. 4 devices are on it.') problems.push('changed: ' + texts(pg.root));
  await pg.refresh(overview());
  // A row opens one drawer with every field; Save asks first, then sends.
  await pressed(rowButton(card(pg.root, 'wfsettings'), /Band/), 'Band');
  let nd = pg.drawer();
  if (!nd || nd.title !== 'The Wi-Fi' || labelled(nd.body, 'The network\u2019s name').value !== 'Home' || labelled(nd.body, 'The band').value !== '5'
    || !/Saving drops everyone on the Wi-Fi for a moment\. panel asks you first\./.test(texts(nd.body))) problems.push('the drawer: ' + (nd && texts(nd.body)));
  else {
    const nm = labelled(nd.body, 'The network\u2019s name');
    nm.value = 'Attic';
    fire(nm, 'input');
    await pressed(button(nd.body, /^Save\u2026$/), 'nd.body, /^Save\u2026$/');
    nd = pg.drawer();
    if (!nd || nd.title !== 'Save the Wi-Fi?' || !/Name \| Attic/.test(texts(nd.body))) problems.push('asked first: ' + (nd && texts(nd.body)));
    else {
      await pressed(button(nd.body, /^Save$/), 'nd.body, /^Save$/');
      if (pg.posted[0] !== '/apply {"settings":{"iface":"wlan0","ssid":"Attic","passphrase":"correct horse","band":"5","channel":0,"country":"NL"}}' || pg.drawer()) problems.push('saved: ' + pg.posted.join('; '));
    }
  }
  // A refresh that finds the radio no longer able to be an access point: rows that open nothing.
  await pg.refresh(overview({ ap: false }));
  if (walk(card(pg.root, 'wfsettings')).some((n) => n.tagName === 'button')) problems.push('rows still open after the radio changed');
  await pg.refresh(overview());
  // Opened again: from what is there, not a draft left by closing it.
  await pressed(rowButton(card(pg.root, 'wfsettings'), /Name/), 'Name');
  const junk = labelled(pg.drawer().body, 'The network\u2019s name');
  junk.value = 'Junk';
  fire(junk, 'input');
  await pressed(rowButton(card(pg.root, 'wfsettings'), /Name/), 'Name');
  if (labelled(pg.drawer().body, 'The network\u2019s name').value !== 'Home') problems.push('the drawer from an old draft');
  if (button(pg.root, /old page/)) problems.push('a way to the old page, which went at 1.176.0');
  pg.stop();

  /* The fields, as the old page's form had them (1.145.0; in the drawer
   * since 1.163.0): the band changes the channels, a channel the new band
   * lacks goes back to the panel's choice; Save asks first, with the three
   * minutes; then sends. */
  pg = await mountWith(overview());
  await pressed(rowButton(card(pg.root, 'wfsettings'), /Band/), 'Band');
  {
    const body = pg.drawer().body;
    const name = labelled(body, 'The network\u2019s name');
    const band = labelled(body, 'The band');
    const chan = labelled(body, 'The channel');
    if (!name || !band || !chan || chan.value !== '0' || labelled(body, 'The country').value !== 'NL') problems.push('the fields: ' + texts(body));
    else {
      const chans = () => chan.children.map((o) => o.attrs.value).join(' ');
      if (chans() !== '0 36 40 44 48') problems.push('5 GHz channels: ' + chans());
      chan.value = '40';
      fire(chan, 'change');
      band.value = '2.4';
      fire(band, 'change');
      if (chans() !== '0 1 6 11' || chan.value !== '0') problems.push('2.4 GHz channels: ' + chans() + ', chosen ' + chan.value);
      band.value = '5';
      fire(band, 'change');
      if (chan.value !== '0') problems.push('channel 40 came back with 5 GHz: ' + chan.value);
      band.value = '2.4';
      fire(band, 'change');
      chan.value = '11';
      fire(chan, 'change');
      await pressed(button(body, /^Save\u2026$/), 'the fields\u2019 Save\u2026');
      const d = pg.drawer();
      const dt = d ? texts(d.body) : '';
      if (!d || d.title !== 'Save the Wi-Fi?' || !/Password \| correct horse/.test(dt) || !/2\.4 GHz, channel 11/.test(dt)
        || !/within 3 minutes/.test(dt) || !/That includes you/.test(dt)) problems.push('asked: ' + dt);
      if (pg.posted.length) problems.push('sent before Save: ' + pg.posted.join());
      if (d) await pressed(button(d.body, /^Save$/), 'Save');
      if (pg.posted[0] !== '/apply {"settings":{"iface":"wlan0","ssid":"Home","passphrase":"correct horse","band":"2.4","channel":11,"country":"NL"}}') problems.push('sent: ' + pg.posted.join('; '));
    }
  }
  pg.stop();
  // Refused: said in the drawer, which stays.
  for (const [answer, said] of [[() => ({ error: 'The password is 8 to 63 characters.' }), /The password is 8 to 63 characters\./],
    [() => ({ ok: false, problem: 'A change to the Wi-Fi is waiting to be kept.' }), /A change to the Wi-Fi is waiting to be kept\./]]) {
    pg = await mountWith(overview(), { answer });
    await pressed(rowButton(card(pg.root, 'wfsettings'), /Name/), 'Name');
    await pressed(button(pg.drawer().body, /^Save\u2026$/), 'Save\u2026');
    await pressed(button(pg.drawer().body, /^Save$/), 'Save');
    if (!pg.drawer() || !said.test(texts(pg.drawer().body))) problems.push('a refusal not said: ' + (pg.drawer() && texts(pg.drawer().body)));
    pg.stop();
  }
  /* The country first offered is the browser's own -- "en-US@posix" too,
   * which a headless browser says and Intl refuses (1.145.0). */
  for (const [lang, want] of [['nl-NL', 'NL'], ['en-US@posix', 'US'], ['de_DE.UTF-8', 'DE'], ['en', ''], ['zz-QQ', ''], [undefined, '']]) {
    if (wifiUI.guessCountry(lang) !== want) problems.push('the country from ' + lang + ': ' + wifiUI.guessCountry(lang));
  }
  if (wifiUI.countryName('NL') !== 'Netherlands') problems.push('NL named ' + wifiUI.countryName('NL'));

  // Not set up, hand-written, not the LAN, off; its problems.
  pg = await mountWith(overview({ settings: null, hand_written: true, lan: false, running: false, stations: [], join_code: null, problems: ['hostapd wouldn’t start'] }));
  t = texts(pg.root);
  if (nline() !== 'The Wi-Fi isn’t set up yet.' || !/hostapd wouldn’t start/.test(t) || !/There’s a hostapd\.conf written by hand/.test(t)
    || !/once you switch on Router with this Wi-Fi \(wlan0\)/.test(t) || !card(pg.root, 'wfjoin').hidden || !card(pg.root, 'wfdevices').hidden) problems.push('not set up: ' + t);
  if (texts(card(pg.root, 'wfsettings')) !== 'Settings | Set up the Wi-Fi | A name and a password | \u203a') problems.push('set up row: ' + texts(card(pg.root, 'wfsettings')));
  await pg.refresh();
  if (walk(pg.root).filter((n) => /\bwifinote\b/.test(cls(n))).length !== 2) problems.push('the notes, again on a refresh');
  await pg.refresh(overview({ settings: null, hand_written: false, lan: true, running: false, stations: [], join_code: null }));
  if (walk(pg.root).some((n) => /\bwifinote\b/.test(cls(n)))) problems.push('notes with nothing to say');
  await pressed(rowButton(card(pg.root, 'wfsettings'), /Set up the Wi-Fi/), 'Set up');
  if (!pg.drawer() || pg.drawer().title !== 'Set up the Wi-Fi' || labelled(pg.drawer().body, 'The network\u2019s name').value !== '') problems.push('set up drawer');
  pg.stop();
  pg = await mountWith(overview({ settings: null, stations: [] }), { canWrite: false });
  if (texts(card(pg.root, 'wfsettings')) !== 'Settings | Not set up by the panel yet.') problems.push('not set up, may only look: ' + texts(card(pg.root, 'wfsettings')));
  await pg.refresh(overview({ iface: '', radio: false, settings: null, channels: {}, stations: [] }));
  if (!card(pg.root, 'wfsettings').hidden) problems.push('settings for a radio gone');
  pg.stop();
  // Who may only look: rows, not buttons. Nothing on it.
  pg = await mountWith(overview({ running: false, stations: [] }), { canWrite: false });
  if (texts(card(pg.root, 'wfdevices')) !== 'On the Wi-Fi now | Nothing is connected.') problems.push('nothing on it: ' + texts(card(pg.root, 'wfdevices')));
  if (walk(card(pg.root, 'wfsettings')).some((n) => n.tagName === 'button') || !/Name \| Home/.test(texts(card(pg.root, 'wfsettings')))) problems.push('may only look: ' + texts(card(pg.root, 'wfsettings')));
  if (nline() !== '\u201cHome\u201d is off.') problems.push('off: ' + nline());
  pg.stop();
  // A radio that is not an access point: rows, not buttons.
  pg = await mountWith(overview({ ap: false }));
  if (walk(card(pg.root, 'wfsettings')).some((n) => n.tagName === 'button')) problems.push('a drawer offered for a radio that can’t be one');
  pg.stop();
  // No radio; the broker not answering.
  pg = await mountWith(overview({ iface: '', radio: false, settings: null, channels: {}, stations: [] }));
  if (nline() !== 'This machine has no Wi-Fi.' || !card(pg.root, 'wfsettings').hidden) problems.push('no radio: ' + texts(pg.root));
  pg.stop();
  pg = await mountWith({ unavailable: 'no broker connection' });
  if (nline() !== 'The Wi-Fi can’t be read.' || !/The Wi-Fi can’t be read: no broker connection/.test(texts(pg.root))
    || !card(pg.root, 'wfjoin').hidden || !card(pg.root, 'wfsettings').hidden) problems.push('unavailable: ' + texts(pg.root));
  pg.stop();

  if (problems.length) {
    console.error(`  FAIL the Wi-Fi page: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the Wi-Fi page: now with its join code, the form from it, Save asking first, the change sent, the devices; and in the new look');
  }
} catch (err) {
  console.error(`  FAIL the Wi-Fi page can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* THE ACCESS POINTS PAGE (1.194.0; decisions 384-387): a section per
 * MikroTik AP -- what it is, whether it answers, its networks as rows,
 * the devices on it; a network's drawer, Save asking first with the three
 * minutes, only what changed sent, a refusal said in the drawer; adding
 * one, its admin password cleared from the field; a row only to look at
 * for who may only look, and for an AP on the old package. */
try {
  const apUI = await import('../modules/ap-linux/ui/index.js');
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const shown = (root) => {
    const out = [];
    (function w(n) { if (!n || n.hidden) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const texts = (n) => shown(n).map((k) => k.textContent || '').filter(Boolean).join(' | ');
  const press = async (b) => {
    if (!b) { problems.push('nothing to press'); return; }
    if (typeof b.onclick === 'function') await b.onclick({ target: b });
    for (const fn of (b._on && b._on.click) || []) await fn({ target: b });
  };
  const fire = (n, type) => { for (const fn of (n._on && n._on[type]) || []) fn({ target: n }); };
  const button = (root, re) => shown(root).find((n) => n.tagName === 'button' && re.test(n.textContent || ''));
  const rowButton = (root, re) => shown(root).find((n) => n.tagName === 'button' && re.test(texts(n)));
  const labelled = (root, l) => walk(root).find((n) => n.attrs && n.attrs['aria-label'] === l);
  const problems = [];
  const dur = (n) => n + 's';
  const channels = { '2.4': [{ mhz: 2412, channel: 1 }, { mhz: 2437, channel: 6 }], '5': [{ mhz: 5180, channel: 36 }, { mhz: 5260, channel: 52, radar: true }] };
  const hallway = (extra) => Object.assign({ id: 'a1b2c3', addr: '192.168.1.2', name: 'Hallway', board: 'cAP ax', version: '7.16.2 (stable)',
    uptime_sec: 3600, online: true, package: 'wifi',
    radios: [{ id: '*1', name: 'wifi1', ssid: 'Home', passphrase: 'correct horse', band: '2.4', frequency: '', in_use_mhz: 2437, running: true, mode: 'ap' },
      { id: '*2', name: 'wifi2', ssid: 'Home-5', passphrase: 'profile pass', band: '5', frequency: '5180', in_use_mhz: 5180, running: true, mode: 'ap', profiled: true }],
    stations: [{ mac: 'aa:bb:cc:00:00:01', radio: 'wifi1', signal_dbm: -50, connected_sec: 60, name: 'iphone', address: '192.168.1.20',
      mode: '2ghz-ax', generation: '6', channel: 6, channel_width_mhz: 20, down: { kbit: 286800, width_mhz: 20, streams: 2 }, up: { kbit: 143400 } },
      { mac: 'aa:bb:cc:00:00:02', radio: 'wifi2', signal_dbm: -80, connected_sec: 5 }] }, extra);
  const overview = (aps) => ({ aps, pending: null, channels, window_seconds: 180, may_change: true });
  const mountWith = async (ov, { canWrite = true, answer } = {}) => {
    const root = el('div', {});
    const c = ctx(root);
    const posted = [];
    let got = ov;
    c.can = (p) => (p === 'ap.write' ? canWrite : true);
    c.button = (label, fn, opts) => { const b = el('button', { type: 'button', class: 'btn ' + ((opts && opts.class) || ''), text: label }); b.onclick = fn; return b; };
    c.api = async (path, opts) => {
      if (String(path).startsWith('/overview')) return got;
      posted.push(path + ' ' + JSON.stringify((opts && opts.body) || {}));
      return answer ? answer(path) : { ok: true };
    };
    let drawer = null;
    c.drawer = { open: (title, build) => { drawer = { title, body: el('div', {}) }; build(drawer.body); }, close: () => { drawer = null; } };
    let again = null;
    const realTimeout = globalThis.setTimeout;
    globalThis.setTimeout = (fn, ms, ...rest) => (ms === 10000 ? ((again = fn), 0) : realTimeout(fn, ms, ...rest));
    let stop;
    try { stop = await apUI.default(c); } finally { globalThis.setTimeout = realTimeout; }
    return { root, stop, posted, drawer: () => drawer, refresh: async (next) => { if (next) got = next; const r = again; if (r) await r(); } };
  };

  for (const [got, want] of [
    [apUI.apSentence(null), 'Reading the access points…'],
    [apUI.apSentence({ unavailable: 'x' }), 'The access points can’t be read.'],
    [apUI.apSentence({ aps: [] }), 'No access points yet.'],
    [apUI.apSentence({ aps: [hallway()] }), '1 access point, 2 devices on it.'],
    [apUI.apSentence({ aps: [hallway(), hallway({ name: 'Attic', online: false, stations: [] })] }), '2 access points, 2 devices on them. Attic isn’t answering.'],
    [apUI.channelWords({ frequency: '', in_use_mhz: 2437, running: true }), 'channel 6, the AP’s choice'],
    [apUI.channelWords({ frequency: '5180', in_use_mhz: 5180, running: true }), 'channel 36'],
    [apUI.channelWords({ frequency: '5260', running: false }), 'channel 52, not started'],
    [apUI.channelWords({ disabled: true }), 'off'],
    [apUI.channelWords({ master: 'wifi1', in_use_mhz: 2437 }), 'channel 6, as wifi1'],
    [apUI.radioLine(hallway().radios[0], hallway().stations).hint, '2.4 GHz · channel 6, the AP’s choice · 1 device · wifi1'],
  ]) if (got !== want) problems.push('words: ' + got);
  // A device's connection (1.221.0): band, generation, channel, link each way, what it connected at; amber when narrower.
  const lk = apUI.linkWords({ mode: '5ghz-ax', generation: '6', channel: 36, channel_width_mhz: 80,
    down: { kbit: 516200, width_mhz: 40, streams: 2 }, up: { kbit: 455800 } });
  if (lk.text !== '5 GHz Wi-Fi 6 · channel 36, 80 MHz · link 516 ↓ 456 ↑ Mbit/s · connected at 40 MHz, 2 streams' || !lk.narrower) problems.push('a link: ' + JSON.stringify(lk));
  const lk2 = apUI.linkWords({ mode: '2ghz-n', generation: '4', channel: 6, channel_width_mhz: 20, down: { kbit: 1000 }, up: { kbit: 2000 } });
  if (lk2.text !== '2.4 GHz Wi-Fi 4 · channel 6, 20 MHz · link 1 ↓ 2 ↑ Mbit/s' || lk2.narrower) problems.push('an idle link: ' + JSON.stringify(lk2));
  if (apUI.linkWords({ mac: 'x' }).text !== '') problems.push('no link said: ' + apUI.linkWords({}).text);
  const sw = apUI.stationWords({ mac: 'm2', signal_dbm: -80, connected_sec: 5 }, 'Home-5', dur);
  if ([sw.title, sw.hint, sw.signal, sw.weak].join('/') !== 'm2/Home-5 · connected 5s/weak/true') problems.push('a device: ' + JSON.stringify(sw));

  // The page: its sentence, the AP, its networks, its devices.
  let pg = await mountWith(overview([hallway()]));
  if (!/1 access point, 2 devices on it\./.test(texts(pg.root)) || !/Hallway/.test(texts(pg.root)) || !/cAP ax · RouterOS 7\.16\.2 · 192\.168\.1\.2/.test(texts(pg.root))
    || !/Answering/.test(texts(pg.root)) || !/iphone/.test(texts(pg.root)) || !/weak/.test(texts(pg.root))
    || !/2\.4 GHz Wi-Fi 6 · channel 6, 20 MHz · link 287 ↓ 143 ↑ Mbit\/s · connected at 20 MHz, 2 streams/.test(texts(pg.root))) problems.push('the page: ' + texts(pg.root));
  // A network: its drawer, filled; Save asks first; only what changed is sent.
  await press(rowButton(pg.root, /Home-5/));
  let d = pg.drawer();
  if (!d || d.title !== 'Home-5' || labelled(d.body, 'The network’s name').value !== 'Home-5' || !/from a profile/.test(texts(d.body))) problems.push('the drawer: ' + (d && texts(d.body)));
  const name = labelled(d.body, 'The network’s name');
  name.value = 'Upstairs';
  fire(name, 'input');
  const ch = labelled(d.body, 'The channel');
  if (!walk(ch).some((n) => /listens for radar first/.test(n.textContent || ''))) problems.push('the radar channels aren’t said');
  await press(button(d.body, /^Save/));
  d = pg.drawer();
  if (!d || !/Save Home-5\?/.test(d.title) || !/Upstairs/.test(texts(d.body)) || !/within 3 minutes/.test(texts(d.body))) problems.push('asked first: ' + (d && texts(d.body)));
  await press(button(d.body, /^Save$/));
  if (pg.posted.join() !== '/apply {"ap":"a1b2c3","radio":"*2","ssid":"Upstairs"}') problems.push('sent: ' + pg.posted.join());
  if (pg.drawer()) problems.push('the drawer stayed open after a change made');
  pg.stop();

  // Refused: said in the drawer, which stays.
  pg = await mountWith(overview([hallway()]), { answer: () => ({ ok: false, problem: 'The access point refused it: frequency not allowed' }) });
  await press(rowButton(pg.root, /Home\b(?!-)/));
  const pass = labelled(pg.drawer().body, 'The password');
  pass.value = 'a new password';
  fire(pass, 'input');
  await press(button(pg.drawer().body, /^Save/));
  await press(button(pg.drawer().body, /^Save$/));
  if (!pg.drawer() || !/frequency not allowed/.test(texts(pg.drawer().body))) problems.push('a refusal: ' + (pg.drawer() && texts(pg.drawer().body)));
  pg.stop();

  // Adding one: the admin password cleared from its field once sent.
  pg = await mountWith(overview([]), { answer: () => ({ ok: true, id: 'x', name: 'Attic', board: 'hAP ax2', made: ['a user (panel)'] }) });
  if (!/No access points yet\./.test(texts(pg.root))) problems.push('none: ' + texts(pg.root));
  await press(rowButton(pg.root, /Add an access point/));
  d = pg.drawer();
  // The reset steps and the commands first (1.218.0); the address and login folded away.
  if (!/Hold the small reset button/.test(texts(d.body)) || !/\/ip firewall filter disable/.test(texts(d.body)) || button(d.body, /^Add$/)) problems.push('the Add drawer: ' + texts(d.body));
  await press(button(d.body, /by its address and admin login/));
  labelled(d.body, 'Its address').value = '192.168.1.3';
  const ap = labelled(d.body, 'Its admin password');
  ap.value = 'sticker';
  await press(button(d.body, /^Add$/));
  if (pg.posted.join() !== '/add {"address":"192.168.1.3","user":"admin","password":"sticker"}') problems.push('add sent: ' + pg.posted.join());
  if (ap.value !== '' || !/Attic, a hAP ax2, is added\./.test(texts(pg.drawer().body)) || !/didn’t keep its admin password/.test(texts(pg.drawer().body))) problems.push('added: ' + texts(pg.drawer().body));
  pg.stop();

  /* A new one (1.218.0): whether each network is really on; the notice
   * for one plugged in; set up with the sticker password and the same
   * Wi-Fi, each step said; Not now; an AP waiting for a controller; a
   * network's width. */
  for (const [got, want] of [
    [apUI.radioState({ running: false, state: 'DFS channel availability check (10 min)' }).words, 'starting: checking for weather radar, up to 10 minutes'],
    [apUI.radioState({ running: false, state: 'no connection to CAPsMAN' }).words, 'not on: waiting for a central controller'],
    [apUI.radioState({ running: false }).words, 'not on yet'],
    [apUI.radioState({ running: true, in_use_mhz: 5640, frequency: '', width_in_use_mhz: 160 }).words, 'channel 128, the AP’s choice, 160 MHz wide'],
    [apUI.radioLine({ name: 'wifi2', ssid: 'HomeWiFi', band: '', running: false, state: 'no connection to CAPsMAN' }, []).hint, 'not on: waiting for a central controller · wifi2'],
    [apUI.widthWords('20/40/80mhz'), 'Up to 80 MHz'],
    [apUI.widthWords('20mhz'), '20 MHz'],
    [apUI.widthWords(''), 'Chosen by the access point'],
    [apUI.foundWords({ address: '192.168.10.102', hostname: 'MikroTik' }).line, 'A MikroTik, waiting to be set up. It has the address 192.168.10.102.'],
    [apUI.offerWords({ ssid: 'HomeWiFi', from: 'panel' }), 'The same as your Wi-Fi: HomeWiFi'],
    [apUI.offerWords({ ssid: 'Home', from: 'Hallway' }), 'The same as Hallway: Home'],
  ]) if (got !== want) problems.push('new words: ' + got);
  const found = { mac: '38:32:7a:00:cf:41', address: '192.168.10.102', hostname: 'MikroTik' };
  const steps = [{ title: 'Logged in with the sticker password', ok: true }, { title: 'Wi-Fi name and password', ok: true, detail: 'HomeWiFi · 2.4 GHz and 5 GHz' },
    { title: 'Kept its address', ok: false, problem: 'Not kept: a DHCP or DNS change is waiting to be confirmed.' }];
  pg = await mountWith({ ...overview([]), found: [found], offer: { ssid: 'HomeWiFi', from: 'panel', country: 'Netherlands' }, widths: ['20mhz', '20/40mhz', '20/40/80mhz', '20/40/80/160mhz'] },
    { answer: (path) => (path === '/add' ? { ok: true, name: 'Living room', steps } : { ok: true }) });
  if (!/A new access point is plugged in/.test(texts(pg.root)) || !/192\.168\.10\.102/.test(texts(pg.root))) problems.push('the notice: ' + texts(pg.root));
  await press(button(pg.root, /^Set it up…$/));
  d = pg.drawer();
  if (!d || d.title !== 'Set up the new access point' || !/The same as your Wi-Fi: HomeWiFi/.test(texts(d.body)) || !/Country: Netherlands/.test(texts(d.body))
    || labelled(d.body, 'Its network’s name') && shown(d.body).includes(labelled(d.body, 'Its network’s name'))) problems.push('the set-up drawer: ' + (d && texts(d.body)));
  const sticker = labelled(d.body, 'The password on its sticker');
  sticker.value = 'STICKER123';
  labelled(d.body, 'What to call it').value = 'Living room';
  await press(button(d.body, /^Set it up$/));
  if (pg.posted.join() !== '/add {"address":"192.168.10.102","user":"admin","password":"STICKER123","mac":"38:32:7a:00:cf:41","setup":{"name":"Living room","same":true}}') problems.push('set up sent: ' + pg.posted.join());
  d = pg.drawer();
  if (!d || d.title !== 'Set up, with a problem' || !/Wi-Fi name and password/.test(texts(d.body)) || !/a DHCP or DNS change is waiting/.test(texts(d.body)) || sticker.value !== '') problems.push('the steps: ' + (d && d.title + ' ' + texts(d.body)));
  pg.posted.length = 0;
  await press(button(pg.root, /^Not now$/));
  if (pg.posted.join() !== '/dismiss {"mac":"38:32:7a:00:cf:41"}') problems.push('not now: ' + pg.posted.join());
  pg.stop();
  // Its own Wi-Fi when there is nothing to copy.
  pg = await mountWith({ ...overview([]), found: [found] }, { answer: () => ({ ok: true, steps: [] }) });
  await press(button(pg.root, /^Set it up…$/));
  d = pg.drawer();
  if (/The same as/.test(texts(d.body)) || !/no Wi-Fi of its own to copy/.test(texts(d.body))) problems.push('nothing to copy: ' + texts(d.body));
  labelled(d.body, 'Its network’s name').value = 'Guests';
  labelled(d.body, 'Its network’s password').value = 'welcome guests';
  await press(button(d.body, /^Set it up$/));
  if (!/"setup":\{"name":"","same":false,"ssid":"Guests","passphrase":"welcome guests"\}/.test(pg.posted.join())) problems.push('its own: ' + pg.posted.join());
  pg.stop();
  // Waiting for a controller: said, and switched on.
  const capped = hallway({ radios: [{ id: '*1', name: 'wifi1', ssid: '', band: '2.4', running: false, state: 'no connection to CAPsMAN', mode: 'ap' }], stations: [] });
  pg = await mountWith(overview([capped]));
  if (!/waiting for a central controller/.test(texts(pg.root))) problems.push('waiting: ' + texts(pg.root));
  await press(button(pg.root, /^Turn its Wi-Fi on$/));
  if (pg.posted.join() !== '/takeover {"id":"a1b2c3"}') problems.push('turned on: ' + pg.posted.join());
  pg.stop();
  // A network's width: offered by band, sent, and the Show button one word.
  pg = await mountWith({ ...overview([hallway()]), widths: ['20mhz', '20/40mhz', '20/40/80mhz', '20/40/80/160mhz'] });
  await press(rowButton(pg.root, /Home-5/));
  d = pg.drawer();
  if (/asks you first/.test(texts(d.body)) || !/You’re asked first\./.test(texts(d.body))) problems.push('the wording: ' + texts(d.body));
  const wd = labelled(d.body, 'The width');
  if (!wd || !walk(wd).some((n) => n.textContent === 'Up to 160 MHz')) problems.push('widths for 5 GHz');
  wd.value = '20/40/80mhz';
  fire(wd, 'change');
  await press(button(d.body, /^Save/));
  if (!/Up to 80 MHz/.test(texts(pg.drawer().body))) problems.push('width asked: ' + texts(pg.drawer().body));
  await press(button(pg.drawer().body, /^Save$/));
  if (pg.posted.join() !== '/apply {"ap":"a1b2c3","radio":"*2","width":"20/40/80mhz"}') problems.push('width sent: ' + pg.posted.join());
  pg.stop();
  pg = await mountWith({ ...overview([hallway()]), widths: ['20mhz', '20/40mhz', '20/40/80mhz', '20/40/80/160mhz'] });
  await press(rowButton(pg.root, /Home\b(?!-)/));
  if (walk(labelled(pg.drawer().body, 'The width')).some((n) => /80/.test(n.textContent || ''))) problems.push('80 MHz offered on 2.4 GHz');
  pg.stop();

  // Your Wi-Fi (1.223.0): the sides counted, guests turned on with a password made up, its own name refused, then shared.
  if (apUI.sideOf({ radio: 'wifi1-guest' }, [{ name: 'wifi1-guest', guest: true }], {}) !== 'guest'
    || apUI.sideOf({ radio: 'wifi1', vlan: 15 }, [], { isolated: 15, guest: 80 }) !== 'things'
    || apUI.sideOf({ radio: 'wifi1', vlan: 80 }, [], { isolated: 15, guest: 80 }) !== 'guest'
    || apUI.sideOf({ radio: 'wifi1' }, [], { isolated: 15 }) !== 'family') problems.push('sides');
  const pw = apUI.newGuestPassword(() => 0.5);
  if (!/^[a-z2-9]{4}-[a-z2-9]{4}-[a-z2-9]{4}$/.test(pw) || /[ilo01]/.test(pw)) problems.push('a guest password: ' + pw);
  for (const [args, want] of [[['Home', 'welkom-bij-ons', 'Home'], /another name/], [['G', 'short', ''], /8 to 63/], [['', 'welkom-bij-ons', ''], /1 to 32/],
    [['G', 'wélkom-bij-ons', ''], /without accents/], [['Home Guest', 'welkom-bij-ons', 'Home'], /^$/]]) {
    if (!want.test(apUI.guestCheck(...args))) problems.push('guest check ' + args.join('/') + ': ' + apUI.guestCheck(...args));
  }
  const sided = hallway({ stations: [...hallway().stations, { mac: 'aa:bb:cc:00:00:03', radio: 'wifi1', vlan: 15, connected_sec: 9 }] });
  pg = await mountWith({ ...overview([sided]), networks: { isolated: true, guest: true }, vlans: { isolated: 15, guest: 80 }, guest: { on: false } });
  if (!/Your Wi-Fi/.test(texts(pg.root)) || !/2 devices · Home/.test(texts(pg.root)) || !/1 device · kept apart/.test(texts(pg.root))
    || !/Wi-Fi for guests is off/.test(texts(pg.root))) problems.push('your Wi-Fi: ' + texts(pg.root));
  if (!/Isolated · /.test(texts(pg.root))) problems.push('a moved device not said: ' + texts(pg.root));
  await press(button(pg.root, /^Turn it on…$/));
  d = pg.drawer();
  const gname = labelled(d.body, 'The name');
  if (!d || d.title !== 'Wi-Fi for guests' || gname.value !== 'Home Guest' || labelled(d.body, 'The password').value.length !== 14) problems.push('the guest drawer: ' + (d && texts(d.body)));
  gname.value = 'Home';
  fire(gname, 'input');
  await press(button(d.body, /^Save$/));
  if (pg.posted.length || !/another name/.test(texts(pg.drawer().body))) problems.push('its own name sent: ' + pg.posted.join());
  gname.value = 'Gasten';
  fire(gname, 'input');
  await press(button(pg.drawer().body, /^Save$/));
  if (!/^\/guest \{"on":true,"ssid":"Gasten","passphrase":"[a-z2-9-]{14}"\}$/.test(pg.posted.join()) || pg.drawer()) problems.push('guests sent: ' + pg.posted.join());
  pg.stop();
  pg = await mountWith({ ...overview([hallway()]), networks: { isolated: false, guest: true }, guest: { on: true, ssid: 'Gasten', passphrase: 'abcd-efgh-jkmn' },
    guest_join: ['111', '101', '111'] });
  if (/Wi-Fi for guests is off/.test(texts(pg.root)) || !/Gasten/.test(texts(pg.root)) || !/Switch the Isolated network on/.test(texts(pg.root))) problems.push('guests on: ' + texts(pg.root));
  await press(button(pg.root, /^Share…$/));
  if (!/abcd-efgh-jkmn/.test(texts(pg.drawer().body))) problems.push('shared: ' + texts(pg.drawer().body));
  await press(button(pg.root, /^Change…$/));
  labelled(pg.drawer().body, 'Wi-Fi for guests').checked = false;
  fire(labelled(pg.drawer().body, 'Wi-Fi for guests'), 'change');
  pg.posted.length = 0;
  await press(button(pg.drawer().body, /^Save$/));
  if (pg.posted.join() !== '/guest {"on":false}') problems.push('guests off: ' + pg.posted.join());
  pg.stop();
  // The router's Guest network off: said, nothing to save.
  pg = await mountWith({ ...overview([hallway()]), networks: { isolated: false, guest: false }, guest: { on: false } });
  await press(button(pg.root, /^Turn it on…$/));
  if (!/Guest network is off/.test(texts(pg.drawer().body)) || button(pg.drawer().body, /^Save$/)) problems.push('guest network off: ' + texts(pg.drawer().body));
  pg.stop();

  // Only to look at: no rows to press, no adding, no forgetting; nor on the old package; and one not answering.
  pg = await mountWith(overview([hallway()]), { canWrite: false });
  if (rowButton(pg.root, /Home-5/) || button(pg.root, /Forget/) || rowButton(pg.root, /Add an access point/)) problems.push('controls for who may only look');
  pg.stop();
  pg = await mountWith(overview([hallway({ package: 'wireless', read_only: true })]));
  if (rowButton(pg.root, /Home-5/) || !/older wireless package/.test(texts(pg.root))) problems.push('the old package: ' + texts(pg.root));
  pg.stop();
  pg = await mountWith(overview([hallway({ online: false, problem: 'It isn’t answering.', radios: [], stations: [] })]));
  if (!/Not answering/.test(texts(pg.root)) || !/It isn’t answering\./.test(texts(pg.root)) || /Networks/.test(texts(pg.root))) problems.push('down: ' + texts(pg.root));
  pg.stop();

  if (problems.length) {
    console.error(`  FAIL the Access points page: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the Access points page: each AP, its networks and devices, a change asked first and sent as made, adding one, a new one found and set up, its width, and nothing to press for who may only look');
  }
} catch (err) {
  console.error(`  FAIL the Access points page can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* WI-FI SPEED (1.220.0): its words, its measuring with a pretend clock,
 * and the page: where this device is, a test run and its result sent,
 * the earlier tests, and nothing to press away from home. */
try {
  const sp = await import('../web/speed.js');
  const problems = [];
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const texts = (n) => walk(n).map((k) => k.textContent || '').filter(Boolean).join(' | ');
  for (const [got, want] of [
    [sp.mbit(612345), '612'], [sp.mbit(38400), '38'], [sp.mbit(4210), '4.2'],
    [sp.speedWords(612000).word, 'Very fast'], [sp.speedWords(60000).word, 'Fast'], [sp.speedWords(20000).word, 'OK for video'], [sp.speedWords(8000).word, 'Slow'],
    [sp.lineWords(612000, 500e6), 'Your internet line is 500 Mbit/s, so here the Wi-Fi isn’t what slows you down.'],
    [sp.lineWords(100000, 500e6), 'Your internet line is 500 Mbit/s. Here the Wi-Fi gives you less than that.'],
    [sp.lineWords(100000, 0), ''],
    [sp.placeWords({ on_wifi: true, via: 'Living room', network: 'HomeWiFi', band: '5', signal_dbm: -50 }), 'HomeWiFi 5 GHz on Living room · signal strong'],
    [sp.placeWords({ on_wifi: false }), 'on a cable, or a Wi-Fi the panel doesn’t look after'],
    [sp.testRow({ device: 'Robin’s iPhone', via: 'Living room', band: '2.4', signal_dbm: -80, down_kbit: 18000, up_kbit: 9000, at: 'x', app: true }, () => 'today').where,
      'Living room · 2.4 GHz · weak · from the app'],
    [String(sp.median([9, 3, 5, 4, 30])), '5'],
  ]) if (got !== want) problems.push('words: ' + got);
  // Measuring: a pretend link of 100 Mbit/s = 12,500 bytes per ms, on a pretend clock.
  let clock = 0;
  const link = (n) => { clock += n / 12500; return Promise.resolve(n); };
  const rates = [];
  const kbit = await sp.runPhase({ seconds: 2, streams: 1, step: link, now: () => clock, onRate: (r) => rates.push(r) });
  if (Math.abs(kbit - 100000) > 1000 || !rates.length) problems.push('measured ' + kbit + ' kbit/s on a 100 Mbit/s link');
  clock = 0;
  const all = await sp.speedTest({ now: () => clock, stopped: () => false, ping: () => { clock += 4; return Promise.resolve(); }, download: link, upload: (n) => { clock += n / 6250; return Promise.resolve(n); } },
    { seconds: 1, streams: 2 });
  if (all.ping_ms !== 4 || Math.abs(all.down_kbit - 100000) > 3000 || Math.abs(all.up_kbit - 50000) > 2000) problems.push('the whole test: ' + JSON.stringify(all));

  // The page: away, nothing to press; at home, Test opens the test's window with a ticket, and reads the result once it closes.
  const mk = async (answer, start) => {
    const posted = [];
    const main = el('div', {});
    const opened = [];
    const win = { closed: false, location: { href: '' }, close() { this.closed = true; } };
    let current = answer;
    const stop = sp.speedPage(main, { el, clear, csrf: () => 't', dateTimeText: () => 'today 08:12',
      openWindow: (u) => { opened.push(u); return win; },
      api: async (path, opts) => { if (opts && opts.method === 'POST') { posted.push(path + ' ' + JSON.stringify(opts.body)); return start || { ok: true }; } return current; } });
    await new Promise((r) => setTimeout(r, 0));
    return { main, posted, stop, opened, win, set: (a) => { current = a; } };
  };
  const away = await mk({ here: null, tests: [], sees_all: false });
  if (!/isn’t on the home network/.test(texts(away.main)) || walk(away.main).some((n) => n.tagName === 'button' && /^Test/.test(n.textContent || ''))) problems.push('away: ' + texts(away.main));
  const tests = [{ device: 'MacBookPro', via: 'Living room', band: '5', signal_dbm: -50, down_kbit: 612000, up_kbit: 438000, at: 1 },
    { device: 'Robin’s iPhone', via: 'Living room', band: '2.4', signal_dbm: -80, down_kbit: 18000, up_kbit: 9000, at: 2, app: true }];
  const hereMac = { mac: 'aa', name: 'MacBookPro', on_wifi: true, via: 'Living room', network: 'HomeWiFi', band: '5', signal_dbm: -50 };
  const home = await mk({ here: hereMac, tests, sees_all: true, line_down_bps: 500e6, chunk_max: 64 << 20 },
    { ok: true, token: 'tok', url: 'http://192.168.10.1/speedtest/?t=tok' });
  if (!/MacBookPro · HomeWiFi 5 GHz on Living room · signal strong/.test(texts(home.main)) || !/Earlier tests/.test(texts(home.main))
    || !/612 ↓  438 ↑ Mbit\/s/.test(texts(home.main)) || !/every device/.test(texts(home.main))) problems.push('at home: ' + texts(home.main));
  const test = walk(home.main).find((n) => n.tagName === 'button' && n.textContent === 'Test');
  if (!test) problems.push('no Test button');
  else {
    const realSI = globalThis.setInterval;
    let tick = null;
    globalThis.setInterval = (fn) => { tick = fn; return 1; };
    const pressed = test.onclick({});
    await new Promise((r) => setTimeout(r, 0));
    if (home.opened.join() !== 'about:blank' || home.win.location.href !== 'http://192.168.10.1/speedtest/?t=tok' || home.posted.join() !== '/api/speedtest/start {}') problems.push('started: ' + home.opened + ' ' + home.win.location.href + ' ' + home.posted);
    if (!/its own small window/.test(texts(home.main))) problems.push('while the window is open: ' + texts(home.main));
    home.set({ here: hereMac, tests: [{ ...tests[0], down_kbit: 640000, up_kbit: 620000, ping_ms: 3, mac: 'aa', at: new Date().toISOString() }, ...tests], sees_all: true, line_down_bps: 500e6 });
    home.win.closed = true;
    if (tick) tick();
    await pressed;
    globalThis.setInterval = realSI;
    if (!/640/.test(texts(home.main)) || !/Mbit\/s down/.test(texts(home.main)) || !/Test again/.test(texts(home.main))) problems.push('after: ' + texts(home.main));
  }

  // The window itself: it runs at once with the ticket, says the result, keeps it.
  {
    let clock = 0;
    const kept = [];
    const io = { now: () => clock, stopped: () => false, ping: () => ((clock += 3), Promise.resolve()),
      download: (n) => ((clock += n / 80000), Promise.resolve(n)), upload: (n) => ((clock += n / 78000), Promise.resolve(n)),
      info: async () => ({ here: hereMac, line_down_bps: 950e6, chunk_max: 64 << 20 }), result: async (r) => (kept.push(r), { ok: true }) };
    const body = el('div', {});
    const doc = { createElement: (t) => el(t, {}), getElementById: () => body, body, defaultView: { location: { search: '?t=tok' }, close() {} } };
    const r = await sp.testWindow(doc, io);
    if (!r || Math.abs(r.down_kbit - 640000) > 15000 || kept.length !== 1 || !/Very fast/.test(texts(body)) || !/Mbit\/s down/.test(texts(body))
      || !/950 Mbit\/s/.test(texts(body)) || !/Kept with your earlier tests/.test(texts(body))) problems.push('the window: ' + JSON.stringify(r) + ' ' + texts(body));
  }
  if (problems.length) {
    console.error(`  FAIL Wi-Fi speed: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   Wi-Fi speed: its words, measured on a pretend link, where this device is, the test’s window opened with a ticket and its result read back, the window itself, the earlier tests, nothing to press away');
  }
} catch (err) {
  console.error(`  FAIL Wi-Fi speed can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* THE NETWORKS (1.198.0; decisions 393-400): Home, Isolated and Guest on
 * The line; a network switched on in a drawer that says what it does,
 * sent as the broker takes it; a refusal said; nothing to press for who
 * may not change the firewall, or while a change waits. */
try {
  const nw = await import('../modules/net-linux/ui/networks.js');
  const problems = [];
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const texts = (n) => walk(n).map((k) => k.textContent || '').filter(Boolean).join(' | ');
  const w1 = nw.netWords({ id: 'isolated', name: 'Isolated', on: true, subnet: '192.168.15.0/24', vlan: 15 }, 'eth1');
  if (w1.state !== 'On' || !/^192\.168\.15\.0\/24 · tag 15 on eth1 · The internet, but nothing at home/.test(w1.hint)) problems.push('words: ' + JSON.stringify(w1));
  if (nw.netWords({ id: 'guest', name: 'Guest', on: false }, 'eth1').state !== 'Off') problems.push('off');
  const state = { networks: [{ id: 'isolated', name: 'Isolated', on: false, vlan: 15, subnet: '192.168.15.0/24' },
    { id: 'guest', name: 'Guest', on: false, vlan: 80, subnet: '192.168.80.0/24' }], lan: 'eth1', lan_addr: '192.168.1.1', unavailable: '' };
  const mk = async (canWrite, answer, st = state) => {
    const c = ctx(el('div', {}));
    const posted = [];
    let drawer = null;
    c.can = (p) => (p === 'fw.ruleset.write' ? canWrite : true);
    c.button = (label, fn) => { const b = el('button', { type: 'button', class: 'btn', text: label }); b.onclick = fn; return b; };
    c.drawer = { open: (title, build) => { drawer = { title, body: el('div', {}) }; build(drawer.body); }, close: () => { drawer = null; } };
    c.core = async (path, opts) => {
      if (opts && opts.method === 'POST') { posted.push(path + ' ' + JSON.stringify(opts.body)); return answer ? answer() : { ok: true }; }
      return st;
    };
    const card = nw.networksCard(c);
    await card.refresh();
    return { card, posted, drawer: () => drawer };
  };
  let m = await mk(true);
  if (!/Home \| 192\.168\.1\.0\/24 · untagged on eth1/.test(texts(m.card.node)) || !/Isolated/.test(texts(m.card.node))) problems.push('the card: ' + texts(m.card.node));
  const row = walk(m.card.node).find((n) => n.tagName === 'button' && n.attrs && n.attrs['data-net'] === 'isolated');
  if (!row) problems.push('no row to press');
  else {
    await row.onclick({});
    if (!m.drawer() || m.drawer().title !== 'Switch on Isolated?' || !/192\.168\.15\.0\/24, tag 15 on eth1/.test(texts(m.drawer().body))) problems.push('the drawer: ' + (m.drawer() && texts(m.drawer().body)));
    await walk(m.drawer().body).find((n) => n.tagName === 'button' && n.textContent === 'Switch on').onclick({});
    if (m.posted.join() !== '/api/networks {"id":"isolated","on":true}' || m.drawer()) problems.push('sent: ' + m.posted.join());
  }
  m = await mk(true, () => ({ ok: false, problem: 'a firewall change is waiting' }));
  await walk(m.card.node).find((n) => n.tagName === 'button' && n.attrs && n.attrs['data-net'] === 'guest').onclick({});
  await walk(m.drawer().body).find((n) => n.tagName === 'button' && n.textContent === 'Switch on').onclick({});
  if (!m.drawer() || !/a firewall change is waiting/.test(texts(m.drawer().body))) problems.push('refusal');
  m = await mk(false);
  if (walk(m.card.node).some((n) => n.tagName === 'button' && n.attrs && n.attrs['data-net'])) problems.push('rows to press for who may not');
  m = await mk(true, null, { ...state, unavailable: 'Router is off: the networks run only while this machine is the router.' });
  if (!/Router is off/.test(texts(m.card.node)) || walk(m.card.node).some((n) => n.tagName === 'button' && n.attrs && n.attrs['data-net'])) problems.push('Router off: ' + texts(m.card.node));
  if (problems.length) {
    console.error(`  FAIL the networks card: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the networks card: Home, Isolated and Guest; switched in a drawer that says what it does; refusals said; nothing to press for who may not');
  }
} catch (err) {
  console.error(`  FAIL the networks card can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* THE PORTS (1.213.0): each port on The line with its kind, cable and
 * role; "Change…" gives a choice per port, says what the change does --
 * several home ports joined as one network, the internet moved -- and
 * sends it as the broker takes it; one port has the internet; nothing to
 * press for who may not change the firewall, or while a change waits. */
try {
  const pt = await import('../modules/net-linux/ui/ports.js');
  const problems = [];
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const texts = (n) => walk(n).map((k) => k.textContent || '').filter(Boolean).join(' | ');
  if (pt.portHint({ kind: 'usb', carrier: true, speed: 1000 }) !== 'USB network card · cable in, 1 Gb/s') problems.push('hint: ' + pt.portHint({ kind: 'usb', carrier: true, speed: 1000 }));
  if (pt.portHint({ missing: true }) !== 'Not plugged in · it joins again when it’s back') problems.push('missing');
  if (pt.portHint({ kind: 'wifi', ap: true }) !== 'Wi-Fi · the panel’s access point' || pt.portHint({ kind: 'wifi' }) !== 'Wi-Fi') problems.push('wifi: ' + pt.portHint({ kind: 'wifi', ap: true }));
  const state = { wan: 'eth0', lan: 'eth1', bridge: 'br-lan', ports: [
    { iface: 'eth0', kind: 'wired', role: 'internet', carrier: true, speed: 1000, home_ok: true, internet_ok: true },
    { iface: 'eth1', kind: 'wired', role: 'home', carrier: true, speed: 100, home_ok: true, internet_ok: true },
    { iface: 'eth2', kind: 'usb', role: 'none', carrier: true, speed: 1000, home_ok: true, internet_ok: true },
    { iface: 'wlan0', kind: 'wifi', role: 'none', home_ok: false, home_why: 'Wi-Fi joins the home network as the panel’s own access point. Set it up on the Wi-Fi page first.', internet_ok: false, internet_why: 'Use a cable.' }] };
  const mk = async (canWrite, answer, st = state) => {
    const c = ctx(el('div', {}));
    const posted = [];
    let drawer = null;
    c.can = (p) => (p === 'fw.ruleset.write' ? canWrite : true);
    c.button = (label, fn) => { const b = el('button', { type: 'button', class: 'btn', text: label }); b.onclick = fn; return b; };
    c.drawer = { open: (title, build) => { drawer = { title, body: el('div', {}) }; build(drawer.body); }, close: () => { drawer = null; } };
    c.core = async (path, opts) => {
      if (opts && opts.method === 'POST') { posted.push(path + ' ' + JSON.stringify(opts.body)); return answer ? answer() : { ok: true }; }
      return st;
    };
    const card = pt.portsCard(c);
    await card.refresh();
    return { card, posted, drawer: () => drawer };
  };
  const press = (root, text) => walk(root).find((n) => n.tagName === 'button' && n.textContent === text);
  const choose = (root, iface, role) => { const sel = walk(root).find((n) => n.tagName === 'select' && n.attrs && n.attrs['aria-label'] === 'What ' + iface + ' does'); sel.value = role; sel.onchange({}); return sel; };
  let m = await mk(true);
  const t0 = texts(m.card.node);
  if (!/eth2 \| USB network card · cable in, 1 Gb\/s \| Not used/.test(t0) || !/eth0 \| Wired · cable in, 1 Gb\/s \| Internet/.test(t0) || !/eth1 \| Wired · cable in, 100 Mb\/s \| Home network/.test(t0)) problems.push('the card: ' + t0);
  await press(m.card.node, 'Change…').onclick({});
  if (!m.drawer() || m.drawer().title !== 'Change the ports' || !/Nothing has changed yet/.test(texts(m.drawer().body))) problems.push('the drawer: ' + (m.drawer() && texts(m.drawer().body)));
  const wifiHome = walk(m.drawer().body).find((n) => n.tagName === 'option' && n.attrs && n.attrs.value === 'home' && walk(m.drawer().body).some((s) => s.tagName === 'select' && s.attrs['aria-label'] === 'What wlan0 does' && s.children.includes(n)));
  if (!wifiHome || !wifiHome.disabled) problems.push('Wi-Fi offered for the home network though it can’t be');
  choose(m.drawer().body, 'eth2', 'home');
  if (!/The home network will be eth1 and eth2, joined as one network \(br-lan\)/.test(texts(m.drawer().body))) problems.push('what it does: ' + texts(m.drawer().body));
  await press(m.drawer().body, 'Apply').onclick({});
  if (m.posted.join() !== '/api/ports {"home":["eth1","eth2"],"internet":"eth0"}' || m.drawer()) problems.push('sent: ' + m.posted.join());
  // The internet moved: the old port is let go, to be chosen again.
  m = await mk(true);
  await press(m.card.node, 'Change…').onclick({});
  const s0 = choose(m.drawer().body, 'eth2', 'internet') && walk(m.drawer().body).find((n) => n.tagName === 'select' && n.attrs['aria-label'] === 'What eth0 does');
  if (s0.value !== 'none' || !/The internet will come in on eth2 instead of eth0/.test(texts(m.drawer().body))) problems.push('the internet moved: ' + s0.value + ' ' + texts(m.drawer().body));
  // A refusal is said in the drawer.
  m = await mk(true, () => ({ ok: false, problem: 'you are connected through eth1, and it would no longer be used' }));
  await press(m.card.node, 'Change…').onclick({});
  choose(m.drawer().body, 'eth1', 'none');
  choose(m.drawer().body, 'eth2', 'home');
  await press(m.drawer().body, 'Apply').onclick({});
  if (!m.drawer() || !/no longer be used/.test(texts(m.drawer().body))) problems.push('refusal: ' + (m.drawer() && texts(m.drawer().body)));
  m = await mk(false);
  if (press(m.card.node, 'Change…')) problems.push('Change… for who may not');
  m = await mk(true, null, { ...state, pending: true });
  if (press(m.card.node, 'Change…') || !/waiting\. Keep it in the band/.test(texts(m.card.node))) problems.push('while waiting: ' + texts(m.card.node));
  if (problems.length) {
    console.error(`  FAIL the ports card: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the ports card: each port’s kind, cable and role; a choice per port that says what it does; several home ports joined; one internet port; refusals said; nothing to press for who may not, or while a change waits');
  }
} catch (err) {
  console.error(`  FAIL the ports card can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* THE HOUSE'S CLOCK (1.195.0; decision 388): every "until" in the
 * machine's time zone; the machine row and the schedule's drawer saying
 * it, amber where the machine is in UTC and the browser is not. */
try {
  const app = await import('../web/app.js');
  const sp = await import('../web/status.js');
  const problems = [];
  // 05:00 UTC on 22 October: 7:00 in Amsterdam, 1:00 in New York.
  const at = new Date(Date.UTC(2026, 9, 22, 5, 0));
  const now = new Date(Date.UTC(2026, 9, 21, 20, 0)); // 22:00 in Amsterdam, 16:00 in New York
  app.setHouseZone('Europe/Amsterdam');
  if (app.hhUntilWords(at, now) !== 'until 7:00 tomorrow') problems.push('Amsterdam: ' + app.hhUntilWords(at, now));
  app.setHouseZone('America/New_York');
  if (app.hhUntilWords(at, now) !== 'until 1:00 tomorrow') problems.push('New York: ' + app.hhUntilWords(at, now));
  // Midnight in the house's clock.
  app.setHouseZone('Europe/Amsterdam');
  if (app.hhUntilWords(new Date(Date.UTC(2026, 9, 21, 22, 0)), now) !== 'until midnight') problems.push('midnight: ' + app.hhUntilWords(new Date(Date.UTC(2026, 9, 21, 22, 0)), now));
  app.setHouseZone('');
  const p = app.houseParts(at, 'Europe/Amsterdam');
  if (p.h !== 7 || p.m !== 0 || p.day !== '2026-10-22') problems.push('parts: ' + JSON.stringify(p));
  const n1 = app.clockNote({ zone: 'UTC', utc: true }, 'Europe/Amsterdam');
  if (!n1 || !n1.warn || !/clock is in UTC, not Europe\/Amsterdam’s time: 21:00 here is 21:00 UTC, (22|23):00 where you are/.test(n1.text)) problems.push('a UTC machine: ' + (n1 && n1.text));
  const n2 = app.clockNote({ zone: 'Europe/Amsterdam', utc: false }, 'America/New_York');
  if (!n2 || n2.warn || n2.text !== 'The times are the house’s, Europe/Amsterdam — not this browser’s (America/New_York).') problems.push('abroad: ' + (n2 && n2.text));
  const n3 = app.clockNote({ zone: 'Europe/Amsterdam', utc: false }, 'Europe/Amsterdam');
  if (!n3 || n3.text !== 'The times are the house’s: Europe/Amsterdam.') problems.push('at home: ' + (n3 && n3.text));
  if (app.clockNote({ zone: 'UTC', utc: true }, 'UTC').warn) problems.push('UTC both');
  const z1 = sp.zoneWords({ zone: 'UTC', utc: true, now: at / 1000 }, 'Europe/Amsterdam');
  if (!z1.amber || z1.text !== 'UTC — probably never set') problems.push('row, UTC: ' + JSON.stringify(z1));
  const z2 = sp.zoneWords({ zone: 'Europe/Amsterdam', utc: false, now: at / 1000 }, 'America/New_York');
  if (z2.amber || z2.text !== 'Europe/Amsterdam' || !/^07:00 there now/.test(z2.hint)) problems.push('row: ' + JSON.stringify(z2));
  if (sp.zoneWords(null, 'x') !== null) problems.push('row with nothing read');
  if (problems.length) {
    console.error(`  FAIL the house's clock: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the house\u2019s clock: every until in it, its row on Status, the schedule saying it, a UTC machine amber');
  }
} catch (err) {
  console.error(`  FAIL the house's clock can’t be checked: ${err.stack || err.message}`);
  failed++;
}

/* A new VPN device's configuration as a QR code (1.225.0): the phone
 * scans it, a laptop takes the text; the page says which is which. */
try {
  const pr = await import('../modules/vpn-linux/ui/peers.js');
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const problems = [];
  let drawer = null;
  const c = ctx(el('div', {}));
  c.drawer = { open: (title, build) => { drawer = { title, body: el('div', {}) }; build(drawer.body); }, close: () => { drawer = null; } };
  c.button = (label, fn) => { const b = el('button', { type: 'button', text: label }); b.addEventListener('click', () => fn()); return b; };
  pr.openPeerDrawer(c, { model: { addresses: ['10.9.0.1/24'], peers: [] }, applyNote: '',
    onCreate: async () => ({ text: '[Interface]\nPrivateKey = K\n', qr: ['101', '010', '101'] }) });
  const inputs = walk(drawer.body).filter((n) => n.tagName === 'input');
  inputs[2].value = 'home.example.org:51820';
  const add = walk(drawer.body).find((n) => n.tagName === 'button' && n.textContent === 'Add it');
  for (const fn of (add._on && add._on.click) || []) await fn({});
  await new Promise((r) => setTimeout(r, 10));
  const code = walk(drawer.body).find((n) => n.className === 'qrcode');
  const words = walk(drawer.body).map((n) => n.textContent || '').join(' | ');
  if (!code || code.rows.length !== 3 || !/Create from QR code/.test(words) || !/ending in \.conf/.test(words)) {
    problems.push('the new device: ' + words.slice(0, 300));
  }
  if (problems.length) {
    console.log('  FAIL a new VPN device: ' + problems.join('; '));
    process.exitCode = 1;
  } else {
    console.log('  ok   a new VPN device: its QR code for a phone, its text for a laptop');
  }
} catch (err) {
  console.log('  FAIL a new VPN device: ' + (err && err.stack || err));
  process.exitCode = 1;
}

/* THE VPN PAGE, NEW LOOK (1.164.0; decisions 254, 260, 277-278): one page
 * -- the sentence, the devices (or the other end) as rows that open their
 * drawer, "Over the tunnel" as one row, the settings; no card of its own
 * for keeping a change (the band keeps it). The old page went at 1.176.0. */
try {
  const vp = await import('../modules/vpn-linux/ui/index.js');
  const problems = [];
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const shown = (root) => {
    const out = [];
    (function w(n) { if (!n || n.hidden) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const text = (n) => shown(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join('|');
  const press = async (n, what) => {
    if (!n) { problems.push('nothing to press: ' + what); return; }
    if (typeof n.onclick === 'function') await n.onclick({ target: n });
    for (const f of (n._on && n._on.click) || []) await f({ target: n });
  };
  const tick = () => new Promise((r) => setTimeout(r, 15));
  const button = (root, label) => shown(root).find((n) => n.tagName === 'button' && n.textContent === label);
  const part = (root, c) => walk(root).find((n) => new RegExp('\\b' + c + '\\b').test(cls(n)));

  // The words.
  const NOW = Date.now();
  const at = (secs) => new Date(NOW - secs * 1000).toISOString();
  if (vp.ago('', NOW) !== 'never' || vp.ago(at(30), NOW) !== 'just now' || vp.ago(at(600), NOW) !== '10 minutes ago'
    || vp.ago(at(3 * 3600), NOW) !== '3 hours ago' || vp.ago(at(3 * 86400), NOW) !== '3 days ago'
    || vp.ago('1970-01-01T00:00:10Z', 30000) !== 'just now') problems.push('ago');
  const serve = { listen_port: 51820, addresses: ['10.9.0.1/24'], public_key: 'PUB', peers: [{ name: 'phone', public_key: 'P1', allowed_ips: ['10.9.0.2/32'] },
    { name: 'laptop', public_key: 'P2', allowed_ips: ['10.9.0.3/32'] }] };
  const live = (p1, p2) => ({ up: true, interface: { peers: [{ public_key: 'P1', endpoint: '85.1.2.3:4', last_handshake: at(p1), rx_bytes: 50, tx_bytes: 10 },
    { public_key: 'P2', last_handshake: at(p2), rx_bytes: 1, tx_bytes: 1 }] } });
  const out = { addresses: ['10.64.1.7/32'], public_key: 'OUT', peers: [{ name: 'Mullvad', public_key: 'S1', allowed_ips: ['0.0.0.0/0'] }] };
  for (const [got, want] of [
    [vp.vpnSentence(null, NOW), 'Reading the tunnel\u2026'],
    [vp.vpnSentence({ unavailable: 'x' }, NOW), 'The tunnel couldn’t be read.'],
    [vp.vpnSentence({ model: null, state: { up: true } }, NOW), 'A tunnel is running that this panel didn’t set up.'],
    [vp.vpnSentence({ model: null }, NOW), 'No tunnel yet.'],
    [vp.vpnSentence({ model: serve, state: { up: false } }, NOW), 'The tunnel is set up but down.'],
    [vp.vpnSentence({ model: serve, state: live(30, 4000) }, NOW), 'The tunnel is up. Devices dial in on UDP 51820. 1 of 2 devices seen in the last few minutes.'],
    [vp.vpnSentence({ model: { ...serve, peers: [serve.peers[0]] }, state: live(30, 0) }, NOW), 'The tunnel is up. Devices dial in on UDP 51820. 1 of 1 device seen in the last few minutes.'],
    [vp.vpnSentence({ model: { ...serve, peers: [] }, state: { up: true } }, NOW), 'The tunnel is up. Devices dial in on UDP 51820. No devices yet.'],
    [vp.vpnSentence({ model: out, state: { up: true, interface: { peers: [{ public_key: 'S1', last_handshake: at(20) }] } } }, NOW), 'The tunnel is up, and this machine dials out to Mullvad, seen just now.'],
    [vp.vpnSentence({ model: out, state: { up: true, interface: { peers: [{ public_key: 'S1', last_handshake: at(7200) }] } } }, NOW), 'The tunnel is up, and this machine dials out to Mullvad, last seen 2 hours ago.'],
    [vp.vpnSentence({ model: { ...out, peers: [{ public_key: 'S1' }] }, state: { up: true, interface: { peers: [{ public_key: 'S1', endpoint: '1.2.3.4:5' }] } } }, NOW), 'The tunnel is up, and this machine dials out to 1.2.3.4:5, last seen never.'],
    [vp.vpnSentence({ model: { ...out, peers: [{ public_key: 'S1' }] }, state: { up: true } }, NOW), 'The tunnel is up, and this machine dials out to the other end, last seen never.'],
    [vp.vpnSentence({ model: { ...out, peers: [] }, state: { up: true } }, NOW), 'The tunnel is up, and this machine dials out.'],
  ]) if (got !== want) problems.push('sentence: ' + got);
  const sw = (x) => { const w = vp.splitWords(x); return [w.text, w.hint || '', w.opens ? 'opens' : '', w.amber ? 'amber' : ''].join('/'); };
  for (const [got, want] of [
    [sw(null), 'Every device uses the uplink//opens/'],
    [sw({ enabled: true, addresses: [] }), 'Every device uses the uplink//opens/'],
    [sw({ enabled: false, addresses: ['a'] }), 'Every device uses the uplink//opens/'],
    [sw({ enabled: true, addresses: ['a'] }), '1 device goes over the tunnel, the rest use the uplink/a/opens/'],
    [sw({ enabled: true, addresses: ['a', 'b'] }), '2 devices go over the tunnel, the rest use the uplink/a, b/opens/'],
    [sw({ enabled: true, addresses: ['a'], router: true }), '1 device and this appliance go over the tunnel, the rest use the uplink/a/opens/'],
    [sw({ enabled: true, addresses: ['a', 'b'], router: true }), '2 devices and this appliance go over the tunnel, the rest use the uplink/a, b/opens/'],
    [sw({ enabled: true, addresses: [], router: true }), 'this appliance goes over the tunnel, the rest use the uplink//opens/'],
    [sw({ enabled: true, addresses: ['a'], routing_live: false }), '1 device goes over the tunnel, the rest use the uplink/The routing rule isn’t installed, so these still use the uplink. Open this and save again./opens/amber'],
    [sw({ enabled: true, addresses: [], router: true, routing_live: false }), 'this appliance goes over the tunnel, the rest use the uplink///'.replace('///', '//opens/')],
    [sw({ carries_everything: false, tunnelled: ['10.0.0.0/8'] }), 'This tunnel doesn’t carry general traffic, only 10.0.0.0/8///'],
    [sw({ carries_everything: false }), 'This tunnel doesn’t carry general traffic///'],
  ]) if (got !== want) problems.push('split: ' + got);
  const pw = (p) => { const w = vp.peerWords(p, (n) => n + 'B', NOW); return [w.title, w.hint, w.amount].join('/'); };
  for (const [got, want] of [
    [pw({ name: 'phone', active: true, endpoint: '1.2.3.4:5', allowed_ips: ['10.9.0.2/32'], rx: 5, tx: 5 }), 'phone/active \u00b7 from 1.2.3.4:5 \u00b7 10.9.0.2/32/10B'],
    [pw({ lastSeen: at(600), allowed_ips: ['a', 'b'], rx: 0, tx: 0 }), 'unnamed device/last seen 10 minutes ago \u00b7 a, b/'],
    [pw({ name: 'x', rx: 0, tx: 0 }), 'x/not seen yet/'],
  ]) if (got !== want) problems.push('peer: ' + got);
  const ps = vp.peersOf(serve, live(30, 4000), NOW);
  const never = vp.peersOf({ peers: [{ public_key: 'Z' }] }, { interface: { peers: [{ public_key: 'Z' }] } }, NOW)[0];
  if (never.active || never.lastSeen !== '') problems.push('a peer never heard from, active');
  if (ps.length !== 2 || !ps[0].active || ps[1].active || ps[0].endpoint !== '85.1.2.3:4' || ps[0].rx !== 50 || ps[1].tx !== 1 || vp.peersOf(null, null).length !== 0) problems.push('peersOf');

  // Driven.
  let got = { model: serve, state: live(30, 4000) };
  let split = { enabled: false, addresses: [] };
  // The tunnels (1.211.0): none listed, room for more, until a test says.
  let tunnelsGot = { tunnels: [], first: 'wg0', room: true };
  let netDevices = [];
  const asked = [];
  let lastDrawer = null;
  const posted = [];
  const drawers = [];
  const mount = async () => {
    const c = ctx(el('div', {}));
    c.core = async (path) => (path === '/api/net-devices' ? { devices: netDevices } : {});
    c.api = async (path, opts) => {
      if (path === '/tunnels') return JSON.parse(JSON.stringify(tunnelsGot));
      if (path.startsWith('/overview')) { asked.push(path); return JSON.parse(JSON.stringify(got)); }
      if (path.startsWith('/split') && !(opts && opts.method === 'POST')) { asked.push(path); return JSON.parse(JSON.stringify(split)); }
      posted.push(path + ' ' + JSON.stringify((opts && opts.body) || {}));
      return { ok: true };
    };
    c.drawer = { open: (title, fill) => { const b = makeNode('div'); b.title = title; fill(b); drawers.push(title); lastDrawer = b; }, close: () => {} };
    const looks = [];
    const realInterval = globalThis.setInterval;
    globalThis.setInterval = (fn) => { looks.push(fn); return 0; };
    let stop;
    try { stop = await vp.default(c); } finally { globalThis.setInterval = realInterval; }
    await tick(); await tick();
    return { root: c.root, stop, look: async () => { await looks[0](); await tick(); } };
  };
  let pg = await mount();
  const line = (r) => text(part(r, 'vpline'));
  if (line(pg.root) !== 'The tunnel is up. Devices dial in on UDP 51820. 1 of 2 devices seen in the last few minutes.') problems.push('the line: ' + line(pg.root));
  if (headsOf(pg.root) !== 'Devices:teal | Over the tunnel:blue | Settings:grey') problems.push('the headings: ' + headsOf(pg.root));
  let t = text(part(pg.root, 'vppeers'));
  if (!/^Devices\|Add a device\|phone\|active \u00b7 from 85\.1\.2\.3:4 \u00b7 10\.9\.0\.2\/32\|60B\|\u203a\|laptop\|last seen /.test(t) || !/10\.9\.0\.3\/32\|2B\|\u203a$/.test(t)) problems.push('devices: ' + t);
  t = text(part(pg.root, 'vpsplit'));
  if (t !== 'Over the tunnel|Every device uses the uplink|\u203a') problems.push('split: ' + t);
  t = text(part(pg.root, 'vpsettings'));
  if (t !== 'Settings|Name|wg0|Rename|Tunnel|Up|devices dial in on UDP 51820|Take it down|This machine|10.9.0.1/24|Its key|PUB|From outside|UDP 51820 has to reach this machine. That takes a firewall rule, and usually a forwarded port upstream.|Add another tunnel\u2026|Delete this tunnel\u2026')
    problems.push('settings: ' + t);
  if (/Keep this change/.test(text(pg.root)) || part(pg.root, 'statstrip')) problems.push('the old page\u2019s cards on the new one');
  // Each opens its drawer.
  const rowOf = (key) => walk(pg.root).find((n) => n.attrs && n.attrs['data-peer'] === key);
  await press(rowOf('P2'), 'laptop');
  await press(button(pg.root, 'Add a device'), 'Add a device');
  await press(part(pg.root, 'vpsplitrow'), 'Over the tunnel');
  await tick();
  await press(button(pg.root, 'Delete this tunnel\u2026'), 'Delete');
  if (drawers.join(',') !== 'laptop,Add a device,Devices over the tunnel,Delete the tunnel') problems.push('drawers: ' + drawers.join(','));
  await press(button(pg.root, 'Take it down'), 'Take it down');
  if (posted[0] !== '/tunnel/set {"up":false}') problems.push('taken down: ' + posted.join('; '));
  await tick(); await tick();
  // A look keeps the rows and writes into them; new devices make them again.
  const row1 = rowOf('P1');
  const set1 = button(pg.root, 'Take it down');
  got.state.interface.peers[0].rx_bytes = 150;
  await tick();
  await pg.look();
  if (rowOf('P1') !== row1 || button(pg.root, 'Take it down') !== set1) problems.push('a look made the rows again');
  if (!/160B \u00b7 /.test(text(row1))) problems.push('the amount not written: ' + text(row1));
  got.model.peers.push({ name: 'tablet', public_key: 'P3', allowed_ips: ['10.9.0.4/32'] });
  await pg.look();
  if (!/tablet\|not seen yet \u00b7 10\.9\.0\.4\/32/.test(text(part(pg.root, 'vppeers')))) problems.push('a device added: ' + text(part(pg.root, 'vppeers')));
  got.model.peers.pop();
  // Down: said, and Bring it up.
  got.state.up = false;
  await pg.look();
  if (line(pg.root) !== 'The tunnel is set up but down.' || !/Tunnel\|Down\|set up but not running\|Bring it up/.test(text(part(pg.root, 'vpsettings')))) problems.push('down: ' + text(pg.root));
  got.state.up = true;
  if (button(pg.root, 'Show the old page')) problems.push('a way to the old page, which went at 1.176.0');

  // Dialling in becomes dialling out, the devices the same: the heading and Add go.
  got.model.listen_port = 0;
  await pg.look();
  if (!/^The other end\|phone/.test(text(part(pg.root, 'vppeers'))) || button(pg.root, 'Add a device')) problems.push('dialling out now: ' + text(part(pg.root, 'vppeers')));
  got.model.listen_port = 51820;
  // No devices yet.
  const keep = got.model.peers;
  got.model.peers = [];
  await pg.look();
  if (text(part(pg.root, 'vppeers')) !== 'Devices|Add a device|No devices yet.') problems.push('no devices: ' + text(part(pg.root, 'vppeers')));
  got.model.peers = keep;
  pg.stop && pg.stop();

  // Dialling out: the other end, what goes over it.
  got = { model: out, state: { up: true, interface: { peers: [{ public_key: 'S1', endpoint: '185.65.134.2:51820', last_handshake: new Date().toISOString(), rx_bytes: 9, tx_bytes: 1 }] } } };
  split = { enabled: true, addresses: ['192.168.50.23'], routing_live: false };
  pg = await mount();
  t = text(pg.root);
  if (!t.includes('The other end|Mullvad|active \u00b7 from 185.65.134.2:51820 \u00b7 0.0.0.0/0|10B') || button(pg.root, 'Add a device')
    || !t.includes('Over the tunnel|1 device goes over the tunnel, the rest use the uplink|The routing rule isn’t installed, so these still use the uplink. Open this and save again.')
    || !t.includes('Tunnel|Up|this machine dials out|Take it down') || !t.includes('From outside|Nothing to open. The replies come back on a connection this end opened.')
    || !t.includes('Managing panel|10.64.1.7|From the other end of this tunnel, open panel at this address.')) problems.push('dialling out: ' + t);
  /* Where panel is managed from over a tunnel that dials out (1.228.0):
   * the first tunnel always, another only while it carries devices,
   * never a tunnel devices dial in to, nor one that's down. */
  for (const [args, want] of [
    [[out, { up: true }, {}, true], '10.64.1.7'],
    [[out, { up: true }, { enabled: true, addresses: ['192.168.50.23'] }, false], '10.64.1.7'],
    [[out, { up: true }, { enabled: true, addresses: [], router: true }, false], '10.64.1.7'],
    [[out, { up: true }, { enabled: false, addresses: ['192.168.50.23'] }, false], ''],
    [[out, { up: true }, {}, false], ''],
    [[out, { up: false }, {}, true], ''],
    [[serve, { up: true }, {}, true], ''],
    [[{ ...out, addresses: [] }, { up: true }, {}, true], ''],
  ]) {
    const got = vp.manageWords(...args);
    if (got !== want) problems.push('manageWords ' + JSON.stringify(args.slice(1)) + ': ' + JSON.stringify(got));
  }
  if (!walk(part(pg.root, 'vpsplit')).some((n) => /\bslhint amber\b/.test(cls(n)))) problems.push('a routing rule missing, not amber');
  split = { carries_everything: false, tunnelled: ['10.0.0.0/8'] };
  await pg.look();
  if (walk(part(pg.root, 'vpsplit')).some((n) => n.tagName === 'button') || !/only 10\.0\.0\.0\/8\|Sending a device over it/.test(text(part(pg.root, 'vpsplit')))) problems.push('carries only some: ' + text(part(pg.root, 'vpsplit')));
  pg.stop && pg.stop();

  /* Two tunnels (1.211.0): the list, one shown at a time, every call
   * naming it, and a device on the other said to be moved. */
  tunnelsGot = { first: 'wg0', room: true, tunnels: [
    { tunnel: 'wg0', first: true, label: 'Home', up: true, dials_in: true, peers: 2 },
    { tunnel: 'wg1', label: 'Proton US', up: false, devices: 1, router: true, addresses: ['192.168.50.31'] }] };
  got = { model: serve, state: live(30, 4000) };
  split = { enabled: false, addresses: [] };
  asked.length = 0; posted.length = 0; drawers.length = 0;
  pg = await mount();
  t = text(part(pg.root, 'vptunnels'));
  if (t !== 'Tunnels|Add a tunnel|Home|up \u00b7 2 devices dial in|\u203a|Proton US|down \u00b7 1 device goes over it \u00b7 and this appliance|\u203a') problems.push('the tunnels: ' + t);
  if (!walk(part(pg.root, 'vptunnels')).some((n) => /\bon\b/.test(cls(n)) && /Home/.test(text(n)))) problems.push('the one shown is not marked');
  if (!/^Settings\|Name\|Home\|Rename/.test(text(part(pg.root, 'vpsettings'))) || button(pg.root, 'Add another tunnel\u2026')) problems.push('the first, with others: ' + text(part(pg.root, 'vpsettings')));
  // Showing the other: what is read and posted names it.
  got = { model: out, state: { up: false } };
  split = { enabled: true, addresses: ['192.168.50.31'], router: true, others: { wg0: { addresses: ['192.168.50.30'] } } };
  netDevices = [{ last_addr: '192.168.50.30', name: 'TV' }, { last_addr: '192.168.50.31', name: 'Laptop' }];
  const other = walk(part(pg.root, 'vptunnels')).find((n) => n.tagName === 'button' && /Proton US/.test(text(n)));
  await press(other, 'Proton US');
  await tick(); await tick(); await tick();
  if (!asked.includes('/overview?tunnel=wg1') || !asked.includes('/split?tunnel=wg1')) problems.push('reading the other: ' + asked.join(', '));
  if (!/^Settings\|Name\|Proton US\|Rename/.test(text(part(pg.root, 'vpsettings')))) problems.push('the other\u2019s settings: ' + text(part(pg.root, 'vpsettings')));
  if (!text(part(pg.root, 'vpsplit')).includes('1 device and this appliance go over this tunnel')) problems.push('the other\u2019s devices: ' + text(part(pg.root, 'vpsplit')));
  await press(part(pg.root, 'vpsplitrow'), 'Over the tunnel');
  await tick(); await tick();
  t = text(lastDrawer);
  if (!t.includes('TV|goes over Home now; ticking it moves it here \u00b7 192.168.50.30') || !t.includes('Laptop|192.168.50.31')) problems.push('the picker: ' + t);
  await press(button(lastDrawer, 'Save'), 'Save');
  if (!posted.some((x) => x.startsWith('/split {"addresses":["192.168.50.31"],"router":true,"enabled":true,"tunnel":"wg1"}'))) problems.push('saving names the tunnel: ' + posted.join('; '));
  await press(button(pg.root, 'Take it down') || button(pg.root, 'Bring it up'), 'up or down');
  if (!posted.some((x) => x === '/tunnel/set {"up":true,"tunnel":"wg1"}')) problems.push('up names the tunnel: ' + posted.join('; '));
  await press(button(pg.root, 'Rename'), 'Rename');
  await press(button(pg.root, 'Add a tunnel'), 'Add a tunnel');
  if (drawers.join(',') !== 'Devices over the tunnel,Name this tunnel,Add a tunnel from elsewhere') problems.push('the other\u2019s drawers: ' + drawers.join(','));
  pg.stop && pg.stop();
  tunnelsGot = { tunnels: [], first: 'wg0', room: true };
  netDevices = [];
  split = { enabled: false, addresses: [] };

  // No tunnel: set one up, or import one; one running that is not the panel's.
  got = { model: null, state: { up: false } };
  drawers.length = 0;
  pg = await mount();
  t = text(pg.root);
  if (line(pg.root) !== 'No tunnel yet.' || !/Set one up and a phone/.test(t) || part(pg.root, 'vppeers').hidden !== true || part(pg.root, 'vpsettings').hidden !== true) problems.push('no tunnel: ' + t);
  await press(button(pg.root, 'Set up a tunnel'), 'set up');
  await press(button(pg.root, 'Import a configuration'), 'import');
  if (drawers.join(',') !== 'Set up a tunnel,Add a tunnel from elsewhere') problems.push('no tunnel, drawers: ' + drawers.join(','));
  got = { model: null, state: { up: true, interface: { public_key: 'THEIRS', peers: [{}, {}] } } };
  await pg.look();
  t = text(pg.root);
  if (line(pg.root) !== 'A tunnel is running that this panel didn’t set up.' || !t.includes('Its key|THEIRS|Peers|2|Import its configuration|Set up a new one instead')) problems.push('not the panel\u2019s: ' + t);
  // From a tunnel back to none: what was drawn goes.
  got = { model: serve, state: live(30, 30) };
  await pg.look();
  got = { model: null, state: { up: false } };
  await pg.look();
  got = { model: serve, state: live(30, 30) };
  await pg.look();
  if (!/^Devices\|Add a device\|phone/.test(text(part(pg.root, 'vppeers'))) || !/^Settings\|Name\|wg0\|Rename\|Tunnel/.test(text(part(pg.root, 'vpsettings')))
    || /Set one up/.test(text(pg.root))) problems.push('a tunnel again: ' + text(pg.root));
  // Not readable.
  got = { unavailable: 'the broker is away' };
  await pg.look();
  if (line(pg.root) !== 'The tunnel couldn’t be read.' || !/The tunnel couldn’t be read\.\|the broker is away/.test(text(pg.root)) || !part(pg.root, 'vppeers').hidden) problems.push('unavailable: ' + text(pg.root));
  got = { model: serve, state: live(30, 30) };
  await pg.look();
  if (/the broker is away/.test(text(pg.root))) problems.push('the problem stays after it is read again');
  pg.stop && pg.stop();

  if (problems.length) {
    console.error('  FAIL the VPN page, new look: ' + problems.join('; '));
    failed++;
  } else {
    console.log('  ok   the VPN page, new look: the sentence, the devices or the other end, over the tunnel, the settings, no card to keep');
  }
} catch (err) {
  console.error(`  FAIL the VPN page, new look, can’t be driven: ${err.stack || err.message}`);
  failed++;
}


/* THE HOUSEHOLD PAGE (1.125.0, the operator's mix of A and B): the big
 * answer, who is at home by person, the restarts asking first and the
 * router offered only when the page says so, ads let through and blocked
 * again, the note sent once; and the role seeing this page alone.
 * Driven on the page as it is since 1.176.0 (the old page went): the
 * cards open the same pause drawers, the checks and the Wi-Fi are rows
 * that open drawers. */
try {
  const app = await import('../web/app.js');
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const k of n.children || []) w(k); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const texts = (n) => walk(n).map((k) => k.textContent || '').join(' | ');
  const button = (root, re) => walk(root).find((n) => n.tagName === 'button' && re.test(n.textContent || ''));
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({ target: b, currentTarget: b });
    for (const fn of (b._on && b._on.click) || []) await fn({ target: b, currentTarget: b });
  };
  const tick = () => new Promise((r) => setTimeout(r, 30));
  const problems = [];
  const saved = globalThis.fetch;
  const posted = [];
  // A row's words, its leaves joined (1.204.0: a row a person, by its data-key).
  const keyed = (root, key) => walk(root).find((n) => n.attrs && n.attrs['data-key'] === key);
  const rowText = (root, key) => walk(keyed(root, key)).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join('|');
  const people = [{ id: 1, name: 'Anna', colour: 'blue', you: true, devices: [{ mac: 'a1', label: 'iPhone' }, { mac: 'a2', label: 'a device' }] },
    { id: 2, name: 'Robin', colour: 'violet', devices: [{ mac: 't1', label: 'MacBook' }] }];
  const house = ['Apple TV', 'printer', 'Sonos', 'thermostat', 'TV', 'washer'].map((l, i) => ({ mac: 'h' + i, label: l }));
  let page = { you: 'Anna', tell: 'Robin', status: { state: 'well', title: 'Everything at home is working', sub: 'Checked a moment ago' },
    people, house, ads: { available: true }, checked: 1 };
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    let body = {};
    if (method === 'POST') { posted.push(path + ' ' + ((init && init.body) || '')); body = { ok: true, back_in_seconds: 120 }; }
    else if (String(path) === '/api/household') body = page;
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  try {
    app.adopt({ user: { username: 'anna', id: 7 }, grants: ['core.household.read', 'core.household.act', 'core.event.subscribe'],
      csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    if (!app.householdOnly()) problems.push('the household role isn’t given its one page');
    let main = el('div', {});
    await app.householdView(main);
    await tick();
    let t = texts(main);
    if (!/Everything at home is working/.test(t) || !/Household/.test(t)) problems.push('the answer: ' + t.slice(0, 200));
    if (oldWays(main).length) problems.push('a way to the old page: ' + oldWays(main));
    if (!/^A\|Anna\| \(you\)\|Home \u00b7 your iPhone, a device\|Internet on$/.test(rowText(main, 'person-1')) || !/MacBook/.test(rowText(main, 'person-2'))) problems.push('people at home: ' + rowText(main, 'person-1'));
    if (!walk(main).some((n) => /\bhhavatar\b/.test(cls(n)) && /\bc-blue\b/.test(cls(n)) && walk(n).some((k) => k.textContent === 'A'))) problems.push('Anna’s initial in her colour');
    if (button(main, /^Restart the router/)) problems.push('the router offered while all is well');
    const restart = keyed(main, 'restart');
    if (!restart) problems.push('no quiet restart while all is well');
    else {
      await press(restart);
      await tick();
      if (posted.length) problems.push('a restart without asking: ' + posted.join('; '));
      if (!/about 20 seconds/.test(texts(main))) problems.push('the first tap doesn’t say what happens');
      const yes = keyed(main, 'restart');
      if (yes && !/^Yes, restart the internet connection\|Tap again to restart$/.test(rowText(main, 'restart'))) problems.push('the second tap: ' + rowText(main, 'restart'));
      if (!yes) problems.push('no second tap');
      else { await press(yes); await tick(); }
      if (posted[0] !== '/api/household/connection {}') problems.push('restart sent: ' + posted.join('; '));
    }
    posted.length = 0;
    await press(keyed(main, 'ads'));
    if (posted[0] !== '/api/household/ads {"pause":true}') problems.push('ads: ' + posted.join('; '));
    posted.length = 0;
    const tell = /Tell Robin$/.test(rowText(main, 'tell')) ? keyed(main, 'tell') : null;
    if (!tell) problems.push('no "Tell Robin": ' + texts(main));
    else {
      await press(tell);
      await tick();
      if (posted[0] !== '/api/household/tell {}') problems.push('tell: ' + posted.join('; '));
      if (rowText(main, 'tell') !== 'Sent to Robin') problems.push('the note isn’t said sent: ' + rowText(main, 'tell'));
    }

    /* Pausing the internet (1.136.0, decisions 189-192): At home now marks
     * who is paused -- an amber ring and line, the whole person or which
     * device -- lists a paused person not home, and opens a drawer per
     * person and for the house, its rows "On" and Pause… (a sheet of
     * lengths) or the badge and Resume where she may lift it. */
    const hour = Math.floor(Date.now() / 1000) + 3600;
    page = { ...page, pause: { available: true,
      people: [{ id: 1, name: 'Anna', you: true, paused: null, devices: [{ mac: 'a1', label: 'iPhone', paused: { until: hour, by: 'Robin', may_resume: false } },
        { mac: 'a2', label: 'a device', paused: null }] },
      { id: 2, name: 'Robin', paused: { by: 'Anna', may_resume: true }, devices: [{ mac: 't1', label: 'MacBook', paused: { by: 'Anna', may_resume: true }, with_person: true }] },
      { id: 3, name: 'Sam', colour: 'teal', paused: { until: hour, by: 'Robin', may_resume: false }, devices: [] }],
      house: [{ mac: 'h4', label: 'TV', paused: { by: 'Anna', may_resume: true } }, { mac: 'h1', label: 'printer', paused: null }] } };
    main = el('div', {});
    await app.householdView(main);
    await tick();
    t = texts(main);
    /* Home and away (1.204.0): where each is, then what their internet
     * does, each a line; Sam away, not "Not home" under "At home now". */
    if (!/^A\|Anna\| \(you\)\|Home \u00b7 your iPhone, a device\|iPhone paused until \d{1,2}:\d\d\|Pause$/.test(rowText(main, 'person-1'))
      || rowText(main, 'person-2') !== 'R|Robin|Home \u00b7 MacBook|Paused \u00b7 until resumed|Unpause'
      || !/^S\|Sam\|Away\|Paused \u00b7 until \d{1,2}:\d\d, by Robin$/.test(rowText(main, 'person-3'))
      || rowText(main, 'house') !== 'Shared devices|Apple TV, printer, Sonos, thermostat and 2 more|TV paused until resumed') {
      problems.push('who is paused, home and away: ' + ['person-1', 'person-2', 'person-3', 'house'].map((k) => rowText(main, k)).join(' || '));
    }
    const groups = walk(main).filter((n) => /\bhhgroup\b/.test(cls(n))).map((n) => n.textContent).join(', ');
    if (groups !== 'Home \u00b7 2, Away \u00b7 1') problems.push('the groups: ' + groups);
    const rings = walk(main).filter((n) => /\bhhavatar\b/.test(cls(n)) && /\bpaused\b/.test(cls(n))).length;
    if (rings !== 4) problems.push('amber rings: ' + rings);
    const taps = walk(main).filter((n) => n.tagName === 'button' && /\bhhrowtop\b/.test(cls(n)));
    if (taps.length !== 4) problems.push('people to open: ' + taps.length);
    if (walk(main).some((n) => /\bhhyours\b/.test(cls(n)))) problems.push('the separate pause card is still there');
    const drawerText = () => texts(document.querySelector('.drawer-body'));
    if (taps.length === 4) {
      // Robin, paused by her: Resume; his MacBook "Paused with Robin".
      await press(taps[1]);
      await tick();
      let d = drawerText();
      if (document.querySelector('.drawer-title').textContent !== 'Robin' || !/All of Robin’s devices[ |]*Paused until resumed \| Unpause/.test(d) ||
        !/MacBook[ |]*Paused with Robin/.test(d)) problems.push('Robin’s drawer: ' + d);
      posted.length = 0;
      await press(button(document.querySelector('.drawer-body'), /^Unpause$/));
      if (posted[0] !== '/api/household/pause {"person":2,"resume":true}') problems.push('Robin resumed as ' + posted.join('; '));
      // Herself: all her devices on; her iPhone paused by Robin, not hers to lift.
      await press(taps[0]);
      await tick();
      d = drawerText();
      if (!/All your devices[ |]*On \| Pause…/.test(d) || !/iPhone \| Paused by Robin[ |]*Paused until \d{1,2}:\d\d/.test(d) ||
        /Unpause/.test(d) || !/a device[ |]*On \| Pause…/.test(d)) problems.push('her drawer: ' + d);
      if (button(document.querySelector('.drawer-body'), /^Until resumed$/)) problems.push('the lengths shown before Pause…: ' + d);
      await press(button(document.querySelector('.drawer-body'), /^Pause…$/));
      await tick();
      const sheets = walk(document.body).filter((n) => /\bchoose-scrim\b/.test(cls(n)));
      const sheet = sheets[sheets.length - 1];
      const st = sheet ? texts(sheet) : '';
      if (!/Pause your internet\?/.test(st) || !/All your devices, and any given to you while it lasts/.test(st) ||
        !/For 30 minutes \| For 1 hour \| Until 7:00 \| Until resumed[ |]*Cancel/.test(st)) {
        problems.push('the sheet: ' + st);
      }
      posted.length = 0;
      await press(button(sheet || main, /^Until resumed$/));
      if (posted[0] !== '/api/household/pause {"person":1,"until":""}') problems.push('until resumed sent: ' + posted.join('; '));
      // The house: each of its devices.
      await press(taps[3]);
      await tick();
      d = drawerText();
      if (document.querySelector('.drawer-title').textContent !== 'The house' || !/TV[ |]*Paused until resumed \| Unpause/.test(d) ||
        !/printer[ |]*On \| Pause…/.test(d)) problems.push('the house’s drawer: ' + d);
      posted.length = 0;
      await press(button(document.querySelector('.drawer-body'), /^Unpause$/));
      if (posted[0] !== '/api/household/pause {"mac":"h4","resume":true}') problems.push('the TV resumed as ' + posted.join('; '));
    }

    /* Pause schedules (1.140.0, decisions 201-204): paused by schedule is
     * said so at home now; the drawer offers Allow… (30 minutes, 1 hour,
     * until it ends, no schedule today) instead of Resume; the card says the
     * times, and the editor sends them; a device's schedule opens from its
     * row; an exception in force offers following the schedule again; and
     * one who may not change it is shown it without the buttons. */
    {
      const morning = Math.floor(Date.now() / 1000) + 5 * 3600;
      const sched = (o) => ({ school: [{ from: '21:00', to: '07:00' }], weekend: [{ from: '22:30', to: '09:00' }], by: 'Anna', paused: false, may_edit: true, ...o });
      const none = { school: [], weekend: [], paused: false, may_edit: true };
      page = { ...page, pause: { available: true,
        people: [{ id: 1, name: 'Anna', you: true, paused: null, schedule: none, devices: [{ mac: 'a1', label: 'iPhone', paused: null, schedule: none }] },
          { id: 2, name: 'Robin', paused: null, schedule: none, devices: [{ mac: 't1', label: 'MacBook', paused: null, schedule: none }] },
          { id: 3, name: 'Sam', paused: { until: morning, by: 'the schedule', schedule: true, may_resume: true },
            schedule: sched({ paused: true, until: morning }), devices: [
              { mac: 's1', label: 'iPad', paused: { until: morning, by: 'the schedule', schedule: true }, with_person: true, schedule: none },
              { mac: 's2', label: 'Switch', paused: null, schedule: sched({ school: [{ from: '19:00', to: '20:00' }], weekend: [], allowed_until: morning }) }] }],
        house: [{ mac: 'h1', label: 'printer', paused: null, schedule: sched({ may_edit: false, next: morning }) }] } };
      main = el('div', {});
      await app.householdView(main);
      await tick();
      t = texts(main);
      if (!/^S\|Sam\|Away\|Paused by the schedule, until \d{1,2}:\d\d/.test(rowText(main, 'person-3'))) problems.push('paused by schedule: ' + rowText(main, 'person-3'));
      const opens = walk(main).filter((n) => n.tagName === 'button' && /\bhhrowtop\b/.test(cls(n)));
      await press(opens[2]);
      await tick();
      let body = document.querySelector('.drawer-body');
      let d = texts(body);
      if (!/All of Sam’s devices \| By the schedule[ |]*Paused until \d{1,2}:\d\d[ |a-z]*\| Allow more time…/.test(d) || /Unpause/.test(d)) problems.push('Sam’s drawer: ' + d);
      if (!/School days \| 21:00–07:00[ |]*Weekend \| 22:30–09:00[ |]*Set by you[ |]*Change the schedule/.test(d)) problems.push('Sam’s schedule card: ' + d);
      if (walk(body).filter((n) => n.tagName === 'button' && /^Allow more time…$/.test(n.textContent || '')).length !== 1) problems.push('Allow… said twice: ' + d);
      if (!/Switch \| Schedule: school days 19:00–20:00/.test(d) || !/iPad \| Add a schedule/.test(d)) problems.push('devices’ schedules under them: ' + d);
      for (const [label, sent] of [['For 15 minutes', '{"person":3,"kind":"allow","minutes":15}'], ['For 30 minutes', '{"person":3,"kind":"allow","minutes":30}'], ['For 1 hour', '{"person":3,"kind":"allow","minutes":60}'],
        [/^Until \d{1,2}:\d\d/, '{"person":3,"kind":"allow","minutes":0}'], ['No schedule today', '{"person":3,"kind":"dayoff"}']]) {
        await press(button(document.querySelector('.drawer-body'), /^Allow more time…$/));
        await tick();
        const sheets = walk(document.body).filter((n) => /\bchoose-scrim\b/.test(cls(n)));
        const sheet = sheets[sheets.length - 1];
        const st = sheet ? texts(sheet) : '';
        if (!/Allow Sam online\?/.test(st) || !/The schedule pauses it until \d{1,2}:\d\d/.test(st)) problems.push('the Allow sheet: ' + st);
        posted.length = 0;
        const choice = button(sheet || main, label instanceof RegExp ? label : new RegExp('^' + label + '$'));
        if (!choice) { problems.push('no "' + label + '" in ' + st); continue; }
        await press(choice);
        if (posted[0] !== '/api/household/schedule-except ' + sent) problems.push(label + ' sent: ' + posted.join('; '));
      }
      // The editor: the times as they are, one added, one changed, saved.
      await press(button(document.querySelector('.drawer-body'), /^Change the schedule$/));
      await tick();
      body = document.querySelector('.drawer-body');
      d = texts(body);
      if (!/Schedule for Sam/.test(d) || !/School days/.test(d) || !/Weekend/.test(d)) problems.push('the editor: ' + d);
      const times = () => walk(document.querySelector('.drawer-body')).filter((n) => n.tagName === 'input');
      if (times().map((n) => n.value).join(',') !== '21:00,07:00,22:30,09:00') problems.push('the editor’s times: ' + times().map((n) => n.value));
      await press(button(body, /^\+ Add a time$/));
      await tick();
      const ins = times();
      if (ins.length !== 6) problems.push('a time added: ' + ins.length);
      else {
        ins[3].value = '15:30';
        for (const fn of ins[3]._on.input || []) fn();
        // The page reading again (after ads let through) leaves the editor alone: the same inputs, as typed.
        const adsBtn = keyed(main, 'ads');
        if (adsBtn) { await press(adsBtn); await tick(); }
        if (!adsBtn || times()[3] !== ins[3] || ins[3].value !== '15:30' || !/Schedule for Sam/.test(texts(document.querySelector('.drawer-body')))) {
          problems.push('the editor not kept while the page reads again: ' + texts(document.querySelector('.drawer-body')));
        }
      }
      posted.length = 0;
      await press(button(document.querySelector('.drawer-body'), /^Save$/));
      await tick();
      if (posted[0] !== '/api/household/schedule {"person":3,"school":[{"from":"21:00","to":"07:00"},{"from":"08:30","to":"15:30"}],"weekend":[{"from":"22:30","to":"09:00"}]}') {
        problems.push('the schedule saved as ' + posted.join('; '));
      }
      // Removing every time sends none: the schedule taken away.
      await press(button(document.querySelector('.drawer-body'), /^Change the schedule$/));
      await tick();
      for (let i = 0; i < 4; i++) {
        const x = walk(document.querySelector('.drawer-body')).find((n) => n.tagName === 'button' && /\bhhschedx\b/.test(cls(n)));
        if (x) { await press(x); await tick(); }
      }
      posted.length = 0;
      await press(button(document.querySelector('.drawer-body'), /^Save$/));
      await tick();
      if (posted[0] !== '/api/household/schedule {"person":3,"school":[],"weekend":[]}') problems.push('the schedule taken away as ' + posted.join('; '));
      // The Switch's own schedule: allowed over it, followed again; Back.
      const link = walk(document.querySelector('.drawer-body')).find((n) => n.tagName === 'button' && /^Schedule: school days 19:00/.test(n.textContent || ''));
      if (!link) problems.push('no link to the Switch’s schedule');
      else {
        await press(link);
        await tick();
        d = texts(document.querySelector('.drawer-body'));
        if (!/‹ Back \| Switch/.test(d) || !/Allowed until \d{1,2}:\d\d[ a-z]*, over the schedule \| Follow the schedule/.test(d) || !/Weekend \| No times/.test(d)) {
          problems.push('the Switch’s schedule: ' + d);
        }
        posted.length = 0;
        await press(button(document.querySelector('.drawer-body'), /^Follow the schedule$/));
        if (posted[0] !== '/api/household/schedule-except {"mac":"s2","kind":"clear"}') problems.push('followed again as ' + posted.join('; '));
        await press(button(document.querySelector('.drawer-body'), /^‹ Back$/));
        await tick();
        if (!/All of Sam’s devices/.test(texts(document.querySelector('.drawer-body')))) problems.push('Back didn’t go back');
      }
      // The house's printer: its schedule shown, not hers to change.
      await press(opens[3]);
      await tick();
      const plink = walk(document.querySelector('.drawer-body')).find((n) => n.tagName === 'button' && /^Schedule: /.test(n.textContent || ''));
      if (!plink) problems.push('the printer’s schedule not said: ' + texts(document.querySelector('.drawer-body')));
      else {
        await press(plink);
        await tick();
        const pb = document.querySelector('.drawer-body');
        d = texts(pb);
        if (!/Next pause at \d{1,2}:\d\d/.test(d) || button(pb, /schedule$/i) || button(pb, /^Allow/)) problems.push('the printer’s schedule, only to look at: ' + d);
      }
    }

    /* The daily internet time (1.141.0, decisions 205-208): used up is said
     * at home now ("until midnight"), time left under a person; More time…
     * in place of Resume (30 minutes, 1 hour, no limit today); the card's
     * amounts and today; the editor's two amounts sent; none taken away;
     * a device's own beside its schedule; no limit today taken back; and
     * one who may not change it shown it without the buttons. */
    {
      if (app.hhMinutes(45) !== '45 min' || app.hhMinutes(120) !== '2 h' || app.hhMinutes(90) !== '1 h 30 min' || app.hhMinutes(-3) !== '0 min') {
        problems.push('minutes said: ' + [45, 120, 90, -3].map(app.hhMinutes));
      }
      const today = new Date(2026, 9, 7, 18, 0);
      if (app.hhUntilWords(new Date(2026, 9, 8, 0, 0), today) !== 'until midnight' || app.hhUntilWords(new Date(2026, 9, 8, 7, 0), today) !== 'until 7:00 tomorrow'
        || app.hhUntilWords(new Date(2026, 9, 7, 0, 0), today) !== 'until 0:00') {
        problems.push('midnight said: ' + app.hhUntilWords(new Date(2026, 9, 8, 0, 0), today));
      }
      const midnight = (() => { const x = new Date(); x.setDate(x.getDate() + 1); x.setHours(0, 0, 0, 0); return Math.floor(x / 1000); })();
      const noSched = { school: [], weekend: [], paused: false, may_edit: true };
      const none = { school: 0, weekend: 0, limit: 0, used: 0, left: 0, out: false, may_edit: true };
      const out = { school: 120, weekend: 240, by: 'Anna', limit: 120, used: 121, left: 0, out: true, until: midnight, may_edit: true };
      page = { ...page, pause: { available: true,
        people: [{ id: 1, name: 'Anna', you: true, paused: null, schedule: noSched, allowance: none, devices: [{ mac: 'a1', label: 'iPhone', paused: null, schedule: noSched, allowance: none }] },
          { id: 2, name: 'Robin', paused: null, schedule: noSched, allowance: { school: 60, weekend: 60, by: 'Robin', limit: 90, used: 10, left: 80, extra: 30, out: false, may_edit: false },
            devices: [{ mac: 't1', label: 'MacBook', paused: null, schedule: noSched, allowance: none }] },
          { id: 3, name: 'Sam', paused: { until: midnight, by: 'the daily internet time', allowance: true }, schedule: noSched, allowance: out, devices: [
            { mac: 's1', label: 'iPad', paused: { until: midnight, by: 'the daily internet time', allowance: true }, with_person: true, schedule: noSched, allowance: none },
            { mac: 's2', label: 'Switch', paused: null, schedule: { ...noSched, school: [{ from: '19:00', to: '20:00' }] },
              allowance: { school: 45, weekend: 90, by: 'Anna', limit: 0, used: 50, left: 0, no_limit: true, out: false, may_edit: true } }] }],
        house: [] } };
      main = el('div', {});
      await app.householdView(main);
      await tick();
      t = texts(main);
      if (rowText(main, 'person-3') !== 'S|Sam|Away|Time used up, until midnight|More time' || /\b0 min left today/.test(t)) problems.push('used up: ' + rowText(main, 'person-3'));
      // Time left: said, and drawn as the day's bar (1.204.0).
      if (rowText(main, 'person-2') !== 'R|Robin|Home \u00b7 MacBook|Internet on \u00b7 1 h 20 min left today|Pause|10 min of 1 h 30 min used today'
        || !/^A\|Anna\| \(you\)\|Home \u00b7 your iPhone, a device\|Internet on\|Pause$/.test(rowText(main, 'person-1'))) {
        problems.push('left today: ' + rowText(main, 'person-2') + ' || ' + rowText(main, 'person-1'));
      }
      const opens = walk(main).filter((n) => n.tagName === 'button' && /\bhhrowtop\b/.test(cls(n)));
      await press(opens[2]);
      await tick();
      let body = document.querySelector('.drawer-body');
      let d = texts(body);
      if (!/All of Sam’s devices \| Daily internet time used up[ |]*Paused until midnight \| More time…/.test(d) || /Unpause/.test(d)) problems.push('Sam’s drawer, used up: ' + d);
      if (!/Daily internet time[ |]*School days \| 2 h[ |]*Weekend \| 4 h[ |]*Used today \| 2 h 1 min/.test(d) || !/Change the daily time/.test(d)) problems.push('Sam’s daily time card: ' + d);
      if (walk(body).filter((n) => n.tagName === 'button' && /^More time…$/.test(n.textContent || '')).length !== 1) problems.push('More time… said twice: ' + d);
      if (!/Switch \| Schedule: school days 19:00–20:00 · Daily: 45 min \/ 1 h 30 min/.test(d)) problems.push('the Switch’s rules under it: ' + d);
      for (const [label, sent] of [['15 more minutes', '{"person":3,"kind":"add","minutes":15}'], ['30 more minutes', '{"person":3,"kind":"add","minutes":30}'], ['1 more hour', '{"person":3,"kind":"add","minutes":60}'],
        ['No limit today', '{"person":3,"kind":"nolimit"}']]) {
        await press(button(document.querySelector('.drawer-body'), /^More time…$/));
        await tick();
        const sheets = walk(document.body).filter((n) => /\bchoose-scrim\b/.test(cls(n)));
        const sheet = sheets[sheets.length - 1];
        const st = sheet ? texts(sheet) : '';
        if (!/More internet time for Sam\?/.test(st) || !/Today’s time is used up\./.test(st)) problems.push('the More time sheet: ' + st);
        posted.length = 0;
        const choice = button(sheet || main, new RegExp('^' + label + '$'));
        if (!choice) { problems.push('no "' + label + '" in ' + st); continue; }
        await press(choice);
        if (posted[0] !== '/api/household/allowance-extra ' + sent) problems.push(label + ' sent: ' + posted.join('; '));
      }
      // The editor: the amounts as they are, one changed, saved; then none.
      await press(button(document.querySelector('.drawer-body'), /^Change the daily time$/));
      await tick();
      body = document.querySelector('.drawer-body');
      if (!/Daily internet time for Sam/.test(texts(body)) || !/All their devices share it/.test(texts(body))) problems.push('the daily time editor: ' + texts(body));
      const sels = () => walk(document.querySelector('.drawer-body')).filter((n) => n.tagName === 'select');
      if (sels().map((n) => n.value).join(',') !== '120,240') problems.push('the editor’s amounts: ' + sels().map((n) => n.value));
      if (sels().length === 2) {
        sels()[0].value = '90';
        for (const fn of sels()[0]._on.change || []) fn();
      }
      posted.length = 0;
      await press(button(document.querySelector('.drawer-body'), /^Save$/));
      await tick();
      if (posted[0] !== '/api/household/allowance {"person":3,"school":90,"weekend":240}') problems.push('the daily time saved as ' + posted.join('; '));
      await press(button(document.querySelector('.drawer-body'), /^Change the daily time$/));
      await tick();
      for (const s of sels()) { s.value = '0'; for (const fn of s._on.change || []) fn(); }
      posted.length = 0;
      await press(button(document.querySelector('.drawer-body'), /^Save$/));
      await tick();
      if (posted[0] !== '/api/household/allowance {"person":3,"school":0,"weekend":0}') problems.push('the daily time taken away as ' + posted.join('; '));
      // The Switch: no limit today, taken back.
      const link = walk(document.querySelector('.drawer-body')).find((n) => n.tagName === 'button' && /^Schedule: school days 19:00/.test(n.textContent || ''));
      if (!link) problems.push('no link to the Switch’s rules');
      else {
        await press(link);
        await tick();
        d = texts(document.querySelector('.drawer-body'));
        if (!/Schedule[ |]*School days \| 19:00–20:00/.test(d) || !/Daily internet time[ |]*No limit today \| Back to the set time/.test(d) || !/Used today \| 50 min/.test(d)) {
          problems.push('the Switch’s rules: ' + d);
        }
        posted.length = 0;
        await press(button(document.querySelector('.drawer-body'), /^Back to the set time$/));
        if (posted[0] !== '/api/household/allowance-extra {"mac":"s2","kind":"clear"}') problems.push('back to the set time as ' + posted.join('; '));
      }
      // Robin's: shown, not hers to change.
      await press(opens[1]);
      await tick();
      body = document.querySelector('.drawer-body');
      d = texts(body);
      if (!/1 h 20 min left today, 30 min given/.test(d) || button(body, /^(Set a|Change the) daily time$/) || button(body, /^More time/)) problems.push('Robin’s daily time, only to look at: ' + d);
    }
    /* The closer look (1.144.0, decisions 211-215): the answer in plain
     * words; for who is sent the checks, a row that says how many are
     * problems and opens them by area, each with its figures, in a drawer. */
    {
      const saved = page;
      page = { ...page, status: { state: 'warn', title: 'The internet is unstable', sub: 'Some of what is sent is lost (7%). One more thing needs a look.' },
        checks: [{ id: 'loss', area: 'internet', name: 'Packet loss', ok: false, level: 'warn', figure: '1.1.1.1 7% lost', title: 'The internet is unstable' },
          { id: 'dns', area: 'internet', name: 'DNS', ok: true, figure: 'answered in 4 ms' },
          { id: 'link:eth0', area: 'cables', name: 'Uplink cable (eth0)', ok: true, figure: 'connected at 1 Gb/s' },
          { id: 'disk:/', area: 'machine', name: 'Storage /', ok: false, level: 'bad', figure: '93% full', title: 'The router\u2019s storage is almost full' },
          { id: 'memory', area: 'machine', name: 'Memory', ok: true, figure: '' }] };
      main = el('div', {});
      await app.householdView(main);
      await tick();
      t = texts(main);
      if (!/The internet is unstable \| Some of what is sent is lost \(7%\)\. One more thing needs a look\./.test(t)) problems.push('the closer look\u2019s answer: ' + t.slice(0, 300));
      if (/Packet loss/.test(t)) problems.push('the checks shown before they are asked for');
      const checksRow = () => walk(main).find((n) => n.tagName === 'button' && n.attrs && n.attrs['data-key'] === 'checks');
      const link = checksRow();
      if (!link || !/See the checks \u00b7 2 problems/.test(texts(link))) problems.push('no way to the checks: ' + t.slice(0, 300));
      else {
        await press(link);
        await tick();
        const body = document.querySelector('.drawer-body');
        t = texts(body);
        const flat = t.split('|').map((x) => x.trim()).filter(Boolean).join(' | ');
        if (document.querySelector('.drawer-title').textContent !== 'The checks'
          || !/The internet \| ! \| Packet loss \| The internet is unstable \u00b7 1\.1\.1\.1 7% lost \| \u2713 \| DNS \| answered in 4 ms \| Cables \| \u2713 \| Uplink cable \(eth0\) \| connected at 1 Gb\/s \| This machine \| ! \| Storage \/ \| The router\u2019s storage is almost full \u00b7 93% full \| \u2713 \| Memory \| not measured yet/.test(flat)) {
          problems.push('the checks: ' + t);
        }
        const marks = walk(body).filter((n) => /\bhhcheck\b/.test(cls(n))).map((n) => cls(n).replace('hhcheck', '').trim() || 'ok');
        if (marks.join(',') !== 'warn,ok,ok,bad,ok') problems.push('the checks\u2019 marks: ' + marks);
        if (/Packet loss/.test(texts(main))) problems.push('the checks drawn on the page as well as in the drawer');
      }
      page = { ...saved, checks: [] };
      main = el('div', {});
      await app.householdView(main);
      await tick();
      const none = checksRow();
      if (!none || !/not checked yet/i.test(texts(none))) problems.push('no checks yet, the row: ' + (none && texts(none)));
      await press(none || { _on: {} });
      await tick();
      if (!/Not checked yet/.test(texts(document.querySelector('.drawer-body')))) problems.push('no checks yet: ' + texts(document.querySelector('.drawer-body')).slice(0, 300));
      page = saved;
      main = el('div', {});
      await app.householdView(main);
      await tick();
      if (checksRow() || button(main, /checks/)) problems.push('the checks offered to who isn’t sent them');
    }
    page = { ...page, pause: { available: false, people: [] } };
    main = el('div', {});
    await app.householdView(main);
    await tick();
    if (walk(main).some((n) => n.tagName === 'button' && /\bhhrowtop\b/.test(cls(n)))) problems.push('a pause offered where nothing is routed');
    // The house is still said (1.176.0: as the old page said it).
    if (rowText(main, 'house') !== 'Shared devices|Apple TV, printer, Sonos, thermostat and 2 more|Internet on') problems.push('the house, where nothing is routed: ' + rowText(main, 'house'));
    page = { ...page, pause: undefined };

    // Ads let through: said, and blocked again.
    page = { ...page, ads: { available: true, until: 99, minutes_left: 12 } };
    main = el('div', {});
    await app.householdView(main);
    await tick();
    t = texts(main);
    if (rowText(main, 'ads') !== 'Ads let through|12 min left \u00b7 Block again' || !/Ads are let through for 12 more minutes\./.test(t)) problems.push('the ads tile: ' + rowText(main, 'ads'));
    if (/^Let ads through/.test(rowText(main, 'ads'))) problems.push('let through offered while they are');
    posted.length = 0;
    await press(keyed(main, 'ads'));
    if (posted[0] !== '/api/household/ads {"pause":false}') problems.push('block again: ' + posted.join('; '));

    // Down, after a connection restart: the router, asked first.
    page = { ...page, ads: { available: false }, status: { state: 'retry', title: 'The internet is still away',
      sub: 'Restarting the connection didn’t help.', offer: 'router' } };
    main = el('div', {});
    await app.householdView(main);
    await tick();
    if (keyed(main, 'ads')) problems.push('ads offered with nothing blocked');
    if (keyed(main, 'restart')) problems.push('the connection offered beside the router');
    posted.length = 0;
    const router = button(main, /^Restart the router$/);
    if (!router) problems.push('no router restart when the page offers it: ' + texts(main));
    else {
      await press(router);
      await tick();
      if (posted.length || !/about 2 minutes/.test(texts(main))) problems.push('the router: not asked first');
      await press(button(main, /^Yes, restart the router$/));
      await tick();
      if (posted[0] !== '/api/household/router {}') problems.push('router sent: ' + posted.join('; '));
      if (!/The router is restarting/.test(texts(main)) || !/Back in about 2 minutes/.test(texts(main))) problems.push('restarting not said: ' + texts(main));
      // And followed in the band (1.142.0).
      const rb = document.querySelector('.restart-band');
      if (!rb || rb.hidden || !/Restarting the router/.test(texts(rb))) problems.push('the router restart not followed: ' + (rb && texts(rb)));
      app.stopFollowingRestart();
    }

    /* The Wi-Fi to join (1.145.0, decision 219): its name, the password
     * behind Show, and the join code drawn; said off when it is; and no
     * row at all without one. A row that opens its drawer since 1.176.0. */
    const wifiRow = () => walk(main).find((n) => n.tagName === 'button' && n.attrs && n.attrs['data-key'] === 'wifi');
    if (wifiRow()) problems.push('a Wi-Fi row with no Wi-Fi');
    page = { ...page, wifi: { name: 'Home', password: 'correct horse', on: true, join_code: ['1010', '0101', '1010', '0101'] } };
    main = el('div', {});
    await app.householdView(main);
    await tick();
    if (!wifiRow() || rowText(main, 'wifi') !== 'Wi-Fi password|Home \u00b7 QR code') problems.push('the Wi-Fi tile: ' + (wifiRow() && rowText(main, 'wifi')));
    else {
      await press(wifiRow());
      await tick();
      const card = document.querySelector('.drawer-body');
      if (document.querySelector('.drawer-title').textContent !== 'Wi-Fi' || !/Name \| Home/.test(texts(card))) problems.push('the Wi-Fi drawer: ' + texts(card));
      if (/correct horse/.test(texts(card))) problems.push('the password shown before Show');
      const code = walk(card).find((n) => /\bqrcode\b/.test(String((n.attrs && n.attrs.class) || '')));
      const dark = code && walk(code).find((n) => n.tagName === 'path');
      if (!dark || !/^M4 4h1v1h-1z/.test((dark.attrs && dark.attrs.d) || '') || (dark.attrs.d.match(/M/g) || []).length !== 8) {
        problems.push('the join code not drawn from its rows: ' + (dark && dark.attrs && dark.attrs.d));
      }
      if (/off just now/.test(texts(card))) problems.push('said off while on');
      await press(button(card, /^Show password$/));
      if (!/correct horse/.test(texts(card)) || !button(card, /^Hide$/)) problems.push('Show password: ' + texts(card));
    }
    page = { ...page, wifi: { name: 'Home', password: 'correct horse', on: false, join_code: [] } };
    main = el('div', {});
    await app.householdView(main);
    await tick();
    if (wifiRow()) { await press(wifiRow()); await tick(); }
    const off = document.querySelector('.drawer-body');
    if (!wifiRow() || !/off just now/.test(texts(off)) || walk(off).some((n) => n.tagName === 'figure')) problems.push('the Wi-Fi off: ' + texts(off));
    page = { ...page, wifi: null };

    // The role's frame: wherever it is sent, this page, and no menu.
    globalThis.location.hash = '#m/net';
    try { window.listeners.hashchange(); } catch { /* the shell's render */ }
    await tick();
    const shown = document.querySelector('.main');
    if (!document.body.classList.contains('household-only') || !/Everything at home|still away/.test(texts(shown))) {
      problems.push('the household role sent to #m/net: ' + texts(shown).slice(0, 200));
    }
    // Without core.household.act: no buttons -- her devices' pause neither.
    page = { ...page, pause: { available: true, people: [{ id: 1, name: 'Anna', paused: null, devices: [{ mac: 'a1', label: 'iPhone', paused: null }] }], house: [] } };
    app.adopt({ user: { username: 'look', id: 8 }, grants: ['core.household.read'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    main = el('div', {});
    await app.householdView(main);
    await tick();
    // Nothing on the page acts; a person's drawer opens to look, and offers no pause (1.176.0).
    const acts = /^(Pause|Unpause|Resume|More time|Allow more time\u2026|Tell |Restart|Yes, |Let ads through|Block again)/;
    if (walk(main).some((n) => n.tagName === 'button' && acts.test(n.textContent || ''))) problems.push('buttons for an account that may only look: ' + texts(main));
    const anna = walk(main).find((n) => n.tagName === 'button' && /\bhhrowtop\b/.test(cls(n)));
    if (!anna) problems.push('a person\u2019s card doesn’t open to look');
    else {
      await press(anna);
      const lookBody = document.querySelector('.drawer-body');
      if (walk(lookBody).some((n) => n.tagName === 'button' && acts.test(n.textContent || ''))) problems.push('the drawer offers to act to an account that may only look: ' + texts(lookBody));
      await press(document.querySelector('.drawer-close'));
    }
  } finally {
    globalThis.fetch = saved;
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
  }
  if (app.householdOnly()) problems.push('an administrator is shut in the household page');
  globalThis.location.hash = '#about';
  try { window.listeners.hashchange(); } catch { /* the shell's render */ }
  await new Promise((r) => setTimeout(r, 30));
  if (document.body.classList.contains('household-only')) problems.push('an administrator\u2019s menu stays hidden');
  if (problems.length) {
    console.error(`  FAIL the household page: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the household page: the answer, who is at home, pause drawers, schedules, daily time, the checks and the Wi-Fi in drawers, restarts that ask first, ads, the note, the role on it alone, no old page');
  }
} catch (err) {
  console.error(`  FAIL the household page can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* THE HOUSEHOLD PAGE, NEW LOOK (1.161.0; decisions 254, 260, 271-272):
 * the sentence -- how the internet is, who is paused or has time left --
 * a card for each person with one button (Pause, Unpause, Allow more time…, More time),
 * Everyone, The house, the quiet rows; the status's offer under the
 * sentence when not well; no way to an old page (it went at 1.176.0). */
const restoreClockHousehold = freezeClock(new RealDate(2026, 9, 9, 12, 0));
try {
  const app = await import('../web/app.js');
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const k of n.children || []) w(k); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const texts = (n) => walk(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join('|');
  const button = (root, re) => walk(root).find((n) => n.tagName === 'button' && re.test(n.textContent || ''));
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({ target: b });
    for (const fn of (b._on && b._on.click) || []) await fn({ target: b });
  };
  const tick = () => new Promise((r) => setTimeout(r, 30));
  const problems = [];
  // The words.
  const now = new Date(2026, 9, 9, 18, 0);
  const at = (h, m, d = 9) => Math.floor(new Date(2026, 9, d, h, m) / 1000);
  for (const [got, want] of [
    [app.hhState({ paused: { until: at(21, 30), by: 'Anna', may_resume: true } }, now), 'Paused \u00b7 until 21:30/amber'],
    [app.hhState({ paused: { until: at(21, 30), by: 'Robin', may_resume: false } }, now), 'Paused \u00b7 until 21:30, by Robin/amber'],
    [app.hhState({ paused: { until: at(7, 0, 10), schedule: true } }, now), 'Paused by the schedule, until 7:00 tomorrow/amber'],
    [app.hhState({ paused: { until: at(0, 0, 10), allowance: true } }, now), 'Time used up, until midnight/amber'],
    [app.hhState({ devices: [{ label: 'iPad', paused: { until: at(20, 0) } }, { label: 'Switch' }] }, now), 'iPad paused until 20:00/amber'],
    [app.hhState({ devices: [{ label: 'iPad', paused: {} }, { label: 'Switch', paused: {} }] }, now), '2 devices paused/amber'],
    [app.hhState({ allowance: { limit: 90, left: 40 } }, now), 'On \u00b7 40 min left today/'],
    [app.hhState({ allowance: { limit: 90, left: 40, no_limit: true } }, now), 'On/'],
    [app.hhState({}, now), 'On/'],
  ].map(([w, x]) => [w.text + '/' + (w.amber ? 'amber' : ''), x])) if (got !== want) problems.push(`state: ${got}, not ${want}`);
  const data = { status: { state: 'well', title: 'Everything at home is working' }, ads: { until: 1, minutes_left: 12 },
    pause: { available: true, everyone: { until: at(21, 0) }, people: [
      { id: 1, name: 'Anna', you: true, allowance: { limit: 60, left: 15 } },
      { id: 2, name: 'Mila', paused: { until: at(7, 0, 10), schedule: true } },
      { id: 3, name: 'Daan', allowance: { limit: 120, left: 40 } },
      { id: 4, name: 'Sam', paused: { allowance: true, until: at(0, 0, 10) } },
      { id: 5, name: 'Robin' },
      { id: 6, name: 'Me', you: true, paused: { until: at(19, 0) } }] } };
  const sentence = app.hhSentence(data, now);
  if (sentence !== 'Everything at home is working. Everyone is paused until 21:00. You have 15 min left today. Mila is paused until 7:00 tomorrow. Daan has 40 min left today. '
    + 'Sam\u2019s internet time is used up today. You are paused until 19:00. Ads are let through for 12 more minutes.') problems.push('sentence: ' + sentence);
  if (app.hhSentence(null) !== '' || app.hhSentence({ status: { title: 'X' }, pause: { available: false, people: [{ name: 'Y', paused: {} }] } }) !== 'X.'
    || app.hhSentence({ ads: { until: 1, minutes_left: 1 } }) !== 'Ads are let through for 1 more minute.'
    || app.hhSentence({ pause: { available: true, people: [{ name: 'Y', allowance: { limit: 60, left: 5, no_limit: true } }] } }) !== '') problems.push('sentence, edges');

  // Driven.
  const saved = globalThis.fetch;
  const posted = [];
  const noSched = { school: [], weekend: [], paused: false, may_edit: true };
  const none = { school: 0, weekend: 0, limit: 0, may_edit: true };
  const page = { you: 'Anna', tell: 'Robin', status: { state: 'well', title: 'Everything at home is working' }, ads: { available: true },
    checks: [{ area: 'internet', name: 'Line', ok: true, figure: '2 ms' }, { area: 'internet', name: 'DNS', ok: true }, { area: 'machine', name: 'Disk', ok: false, title: 'Nearly full', figure: '95%' }],
    wifi: { name: 'Thuis', password: 'secret1234', on: true, join_code: [] },
    people: [{ id: 1, name: 'Anna', colour: 'blue', you: true, devices: [{ mac: 'a1', label: 'iPhone' }] }, { id: 2, name: 'Mila', colour: 'green', devices: [{ mac: 'm1', label: 'iPad' }, { mac: 'm2', label: 'Switch' }] }],
    house: [{ mac: 'h1', label: 'TV' }],
    pause: { available: true, people: [
      { id: 1, name: 'Anna', colour: 'blue', you: true, paused: null, schedule: noSched, allowance: none, devices: [{ mac: 'a1', label: 'iPhone', schedule: noSched, allowance: none }] },
      { id: 2, name: 'Mila', colour: 'green', paused: { until: at(7, 0, 10), by: 'the schedule', schedule: true }, schedule: { ...noSched, paused: true, school: [{ from: '21:00', to: '07:00' }] }, allowance: none,
        devices: [{ mac: 'm1', label: 'iPad' }, { mac: 'm2', label: 'Switch' }] },
      { id: 3, name: 'Daan', colour: 'teal', paused: { until: at(23, 0), by: 'Robin', may_resume: false }, schedule: noSched, allowance: none, devices: [] },
      { id: 4, name: 'Sam', colour: 'pink', paused: null, schedule: noSched, allowance: { ...none, limit: 120, left: 40, school: 120, weekend: 120 }, devices: [] },
      { id: 5, name: 'Noor', colour: 'violet', paused: { until: at(0, 0, 10), allowance: true }, schedule: noSched, allowance: { ...none, limit: 60, left: 0, school: 60, weekend: 60 }, devices: [] },
      { id: 6, name: 'Kim', colour: 'amber', paused: { until: at(0, 0, 10), allowance: true }, schedule: noSched, allowance: { ...none, limit: 60, left: 0, school: 60, weekend: 60, may_edit: false }, devices: [] },
      { id: 7, name: 'Lex', colour: 'grey', paused: { until: at(7, 0, 10), schedule: true }, schedule: { ...noSched, paused: true, may_edit: false, school: [{ from: '21:00', to: '07:00' }] }, allowance: none, devices: [] }],
      house: [{ mac: 'h1', label: 'TV', schedule: noSched, allowance: none }] } };
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    let body = {};
    if (method === 'POST') { posted.push(path + ' ' + ((init && init.body) || '')); body = { ok: true }; }
    else if (String(path) === '/api/household') body = JSON.parse(JSON.stringify(page));
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  try {
    app.adopt({ user: { username: 'anna', id: 7 }, grants: ['core.household.read', 'core.household.act', 'core.event.subscribe'],
      csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    const main = el('div', {});
    await app.householdView(main);
    await tick();
    const line = texts(walk(main).find((n) => /\bhhline\b/.test(cls(n))));
    const keyed = (root, key) => walk(root).find((n) => n.attrs && n.attrs['data-key'] === key);
    const rowText = (root, key) => texts(keyed(root, key));
    /* Home and away (1.204.0, decision 416): People, the status a line,
     * the sentence who is home first, a row a person in Home or Away with
     * where and the internet on lines of their own, Pause everyone in the
     * heading's row, the shared devices, the tools as tiles. */
    const card1 = texts(walk(main).find((n) => /\bhhstatus\b/.test(cls(n))));
    if (headsOf(main) !== 'People:teal | Around the house:grey') problems.push('the household\u2019s headings: ' + headsOf(main));
    const icons = walk(main).filter((n) => /\bslicon\b/.test(cls(n))).map((n) => (/\bk-([a-z]+)/.exec(cls(n)) || [])[1]).join(' ');
    if (icons !== 'blue teal indigo orange pink') problems.push('the household\u2019s tile icons: ' + icons);
    if (card1 !== '\u2713|Everything at home is working' || !walk(main).some((n) => /\bhhstatus well quiet\b/.test(cls(n)))) problems.push('the status line: ' + card1);
    if (!/^You and Mila are home\. Mila is paused until 7:00 tomorrow\. Daan is paused until 23:00\. Sam has 40 min left today\. Noor\u2019s internet time is used up today\. Kim\u2019s internet time is used up today\. Lex is paused until 7:00 tomorrow\.$/.test(line)) problems.push('the line: ' + line);
    const groups = walk(main).filter((n) => /\bhhgroup\b/.test(cls(n))).map((n) => n.textContent).join(', ');
    if (groups !== 'Home \u00b7 2, Away \u00b7 5') problems.push('the groups: ' + groups);
    for (const [key, w] of [['person-1', 'A|Anna| (you)|Home \u00b7 your iPhone|Internet on|Pause'],
      ['person-2', 'M|Mila|Home \u00b7 iPad, Switch|Paused by the schedule, until 7:00 tomorrow|Allow more time…'],
      ['person-3', 'D|Daan|Away|Paused \u00b7 until 23:00, by Robin'],
      ['person-4', 'S|Sam|Away|Internet on \u00b7 40 min left today|Pause|1 h 20 min of 2 h used today'],
      ['person-5', 'N|Noor|Away|Time used up, until midnight|More time'], ['person-6', 'K|Kim|Away|Time used up, until midnight'],
      ['person-7', 'L|Lex|Away|Paused by the schedule, until 7:00 tomorrow'], ['house', 'Shared devices|TV|Internet on'], ['everyone', 'Pause everyone']]) {
      if (rowText(main, key) !== w) problems.push(key + ': ' + rowText(main, key) + ', not ' + w);
    }
    const home = walk(main).find((n) => /\bhhpeople\b/.test(cls(n)));
    const order = walk(home).filter((n) => n.attrs && /^person-/.test(n.attrs['data-key'] || '')).map((n) => n.attrs['data-key']).join(',');
    if (order !== 'person-1,person-2,person-3,person-4,person-5,person-6,person-7') problems.push('the order, home then away: ' + order);
    const dots = walk(home).filter((n) => /\bhhdot\b/.test(cls(n))).map((n) => (/\b(home|away)\b/.exec(cls(n)) || [])[1]).join(',');
    if (dots !== 'home,home,away,away,away,away,away') problems.push('the dots: ' + dots);
    const cardOf = (key) => keyed(main, key);
    if (button(cardOf('person-3'), /Unpause|Allow more time|Pause/)) problems.push('a button for a pause somebody else made');
    // Pause Anna: the sheet, then sent.
    await press(button(cardOf('person-1'), /^Pause$/));
    let sheets = walk(document.body).filter((n) => /\bchoose-scrim\b/.test(cls(n)));
    let sheet = sheets[sheets.length - 1];
    if (!sheet || !/Pause your internet\?/.test(texts(sheet)) || !/All your devices, and any given to you/.test(texts(sheet))) problems.push('the sheet for Anna: ' + (sheet && texts(sheet)));
    posted.length = 0;
    await press(button(sheet, /^For 1 hour$/));
    if (!/^\/api\/household\/pause \{"person":1,"until":"\d{4}-\d\d-\d\dT/.test(posted[0] || '')) problems.push('Anna paused as ' + posted.join('; '));
    // Everyone: the heading's button; the sheet says so; sent as everyone.
    await press(cardOf('everyone'));
    sheets = walk(document.body).filter((n) => /\bchoose-scrim\b/.test(cls(n)));
    sheet = sheets[sheets.length - 1];
    if (!/Pause everyone\u2019s internet\?/.test(texts(sheet)) || !/Every device at home, yours too/.test(texts(sheet))) problems.push('the sheet for everyone: ' + texts(sheet));
    posted.length = 0;
    await press(button(sheet, /^Until resumed$/));
    if (posted[0] !== '/api/household/pause {"everyone":true,"until":""}') problems.push('everyone paused as ' + posted.join('; '));
    // Mila: Allow more time… is the schedule's allowance sheet.
    await press(button(cardOf('person-2'), /^Allow more time…$/));
    sheets = walk(document.body).filter((n) => /\bchoose-scrim\b/.test(cls(n)));
    sheet = sheets[sheets.length - 1];
    if (!/Allow Mila online\?/.test(texts(sheet))) problems.push('Mila let back on: ' + texts(sheet));
    // A row opens the drawer.
    await press(walk(cardOf('person-2')).find((n) => /\bhhrowtop\b/.test(cls(n))));
    await tick();
    if (!/All of Mila\u2019s devices/.test(texts(document.querySelector('.drawer-body')))) problems.push('Mila\u2019s drawer');
    // The tiles, and Tell set apart.
    for (const [key, w] of [['wifi', 'Wi-Fi password|Thuis \u00b7 QR code'], ['schedules', 'Bedtimes and daily time|Mila, Sam, Noor, Kim, Lex'],
      ['ads', 'Let ads through|For 15 minutes, if a website won\u2019t open'], ['restart', 'Restart the internet|If it\u2019s slow or odd'],
      ['tell', 'Something isn\u2019t working? |Tell Robin']]) {
      if (rowText(main, key) !== w) problems.push(key + ' tile: ' + rowText(main, key) + ', not ' + w);
    }
    await press(keyed(main, 'schedules'));
    await tick();
    let db = texts(document.querySelector('.drawer-body'));
    if (!/Mila\|Schedule: school days 21:00\u201307:00/.test(db) || !/Sam\|Daily: 2 h/.test(db) || !/Anna \(you\)\|None, only paused when someone pauses them/.test(db)) problems.push('schedules: ' + db);
    await press(keyed(main, 'wifi'));
    await tick();
    db = texts(document.querySelector('.drawer-body'));
    if (!/Name\|Thuis/.test(db) || /secret1234/.test(db)) problems.push('Wi-Fi: ' + db);
    await press(button(document.querySelector('.drawer-body'), /^Show password$/));
    if (!/secret1234/.test(texts(document.querySelector('.drawer-body')))) problems.push('the password not shown');
    // The status line opens the checks.
    await press(keyed(main, 'checks'));
    await tick();
    db = texts(document.querySelector('.drawer-body'));
    if (!/Disk\|Nearly full \u00b7 95%/.test(db)) problems.push('checks: ' + db);
    if (oldWays(main).length) problems.push('a way to the old page, which went at 1.176.0: ' + oldWays(main));
    // Not well: said under the sentence, with its offer.
    page.status = { state: 'down', title: 'The internet isn\u2019t working', sub: 'The line answers nothing.', offer: 'connection' };
    page.pause.everyone = { until: at(21, 0), by: 'Anna', may_resume: true };
    const main2 = el('div', {});
    await app.householdView(main2);
    await tick();
    const t2 = texts(main2);
    if (!/^You and Mila are home\. Everyone is paused until 21:00\./.test(texts(walk(main2).find((n) => /\bhhline\b/.test(cls(n)))))) problems.push('not well, the line: ' + t2.slice(0, 200));
    const card2 = walk(main2).find((n) => /\bhhstatus\b/.test(cls(n)));
    if (!/The internet isn\u2019t working/.test(texts(card2)) || /\bwell\b/.test(cls(card2))) problems.push('not well, the card: ' + cls(card2) + ' ' + texts(card2));
    if (!/The line answers nothing\./.test(t2) || !walk(main2).some((n) => /\bhhoffer\b/.test(cls(n)) && /Restart the internet connection/.test(texts(n)))) problems.push('not well, the offer: ' + t2.slice(0, 400));
    if (walk(main2).some((n) => n.attrs && n.attrs['data-key'] === 'restart')) problems.push('slow or odd while down');
    if (!/See the checks \u00b7 1 problem$/.test(texts(walk(main2).find((n) => n.attrs && n.attrs['data-key'] === 'checks')))) problems.push('not well, the checks not one tap away');
    // Everyone paused: a row of its own that says so, the heading's button gone.
    const ev = walk(main2).find((n) => /\bhhrow\b/.test(cls(n)) && n.attrs['data-key'] === 'everyone');
    if (!ev || texts(ev) !== 'Everyone is paused|until 21:00|Unpause') problems.push('everyone paused: ' + (ev && texts(ev)));
    posted.length = 0;
    await press(button(ev, /^Unpause$/));
    if (posted[0] !== '/api/household/pause {"everyone":true,"resume":true}') problems.push('everyone let back on as ' + posted.join('; '));
    // Without the right to act: no buttons, no restart, no tell; how each is, still said.
    page.pause.everyone = { until: at(21, 0), by: 'Anna', may_resume: false };
    app.adopt({ user: { username: 'guest', id: 8 }, grants: ['core.household.read', 'core.event.subscribe'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    const main3 = el('div', {});
    await app.householdView(main3);
    await tick();
    if (walk(main3).some((n) => n.tagName === 'button' && /^(Pause|Unpause|Allow more time|More time|Tell |Restart)/.test(n.textContent || ''))) problems.push('buttons without the right to act');
    const said3 = walk(main3).filter((n) => /\bhhrow\b/.test(cls(n))).map((c) => texts(c)).join(' || ');
    if (!said3.includes('M|Mila|Home \u00b7 iPad, Switch|Paused by the schedule, until 7:00 tomorrow') || !said3.includes('Everyone is paused|until 21:00, by Anna'))
      problems.push('without the right to act, the cards: ' + said3);
    /* A schedule on a device only (1.204.1, the operator: times "only for
     * their PCs, not their phones", and the tile said "None set"): Anna's
     * iPhone has times, Anna has none. */
    page.pause.people[0].devices[0].schedule = { ...noSched, school: [{ from: '21:00', to: '07:00' }] };
    const main5 = el('div', {});
    await app.householdView(main5);
    await tick();
    const tile5 = texts(walk(main5).find((n) => n.attrs && n.attrs['data-key'] === 'schedules'));
    if (tile5 !== 'Bedtimes and daily time|you, Mila, Sam, Noor, Kim, Lex') problems.push('a device\u2019s schedule, on the tile: ' + tile5);
    await press(walk(main5).find((n) => n.attrs && n.attrs['data-key'] === 'schedules'));
    await tick();
    const db5 = texts(document.querySelector('.drawer-body'));
    if (!/Anna \(you\)\|iPhone: Schedule: school days 21:00\u201307:00/.test(db5) || /Anna \(you\)\|None/.test(db5)) problems.push('a device\u2019s schedule, in the drawer: ' + db5);
    page.pause.people[0].devices[0].schedule = noSched;
    // The router restarted from the offer: said under the sentence while it is away.
    app.adopt({ user: { username: 'anna', id: 7 }, grants: ['core.household.read', 'core.household.act', 'core.event.subscribe'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    page.status = { state: 'retry', title: 'The internet is still away', sub: 'Restarting the connection didn’t help.', offer: 'router' };
    const main4 = el('div', {});
    await app.householdView(main4);
    await tick();
    await press(button(main4, /^Restart the router$/));
    await tick();
    await press(button(main4, /^Yes, restart the router$/));
    await tick();
    const st4 = texts(walk(main4).find((n) => /\bhhstatus\b/.test(cls(n))));
    if (!/^\u21bb\|The router is restarting\|Back in about 2 minutes$/.test(st4)) problems.push('the router restarting: ' + st4);
    app.stopFollowingRestart();
  } finally {
    globalThis.fetch = saved;
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
  }
  if (problems.length) {
    console.error('  FAIL the household page, new look: ' + problems.join('; '));
    failed++;
  } else {
    console.log('  ok   the household page, home and away: the sentence, a row a person in Home or Away, Pause everyone, shared devices, tiles, no old page');
  }
} catch (err) {
  console.error(`  FAIL the household page, new look, can’t be driven: ${err.stack || err.message}`);
  failed++;
}
restoreClockHousehold();

/* PEOPLE (1.125.0), on the Accounts page: who lives here, their account
 * and how many devices are theirs; added and changed in the drawer.
 * Since 1.176.0 only the new look: "People at home", rows .slrow. */
try {
  const app = await import('../web/app.js');
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const k of n.children || []) w(k); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const texts = (n) => walk(n).map((k) => k.textContent || '').join(' | ');
  const tick = () => new Promise((r) => setTimeout(r, 30));
  const problems = [];
  const saved = globalThis.fetch;
  const posted = [];
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    let body = {};
    if (method === 'POST') { posted.push(path + ' ' + ((init && init.body) || '')); body = { ok: true }; }
    else if (String(path) === '/api/people') {
      body = { people: [{ id: 1, name: 'Anna', colour: 'green', username: 'anna' }, { id: 2, name: 'Sam', colour: 'amber', username: '' }],
        colours: ['blue', 'violet', 'green', 'amber', 'teal', 'grey'], owners: { m1: 1, m2: 1, m4: 2 },
        devices: [{ mac: 'm1', name: 'annas-phone', kind: 'iPhone', addr: '10.0.0.5', last_seen: 1, owner: 1 }, { mac: 'm2', kind: 'iPad', last_seen: 1, owner: 1 },
          { mac: 'm3', name: 'tv', addr: '10.0.0.9', last_seen: 1 }, { mac: 'm4', name: 'sams-laptop', last_seen: 1, owner: 2 }] };
    } else if (String(path) === '/api/users') body = { users: [{ username: 'anna', display_name: 'Anna' }, { username: 'robin' }] };
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  try {
    const main = el('div', {});
    await app.peopleSection(main);
    await tick();
    const t = texts(main);
    if (!/Anna \| signs in as anna · 2 devices/.test(t) || !/Sam \| no account · 1 device/.test(t)) problems.push('the list: ' + t);
    const add = walk(main).find((n) => n.tagName === 'button' && n.textContent === 'Add a person');
    if (!add) problems.push('no Add a person');
    else {
      add.onclick ? add.onclick({}) : add._on.click[0]({});
      const body = document.querySelector('.drawer-body');
      const name = walk(body).find((n) => n.tagName === 'input');
      const chips = walk(body).filter((n) => /\bcolourchip\b/.test(cls(n)));
      if (chips.length !== 6) problems.push('colours: ' + chips.length);
      name.value = 'Noor';
      for (const fn of chips[4]._on.click || []) fn({});
      const acc = walk(document.querySelector('.drawer-body')).find((n) => n.tagName === 'select');
      acc.value = 'robin';
      const go = walk(document.querySelector('.drawer-body')).find((n) => n.tagName === 'button' && n.textContent === 'Add');
      for (const fn of go._on.click || []) await fn({});
      if (posted[0] !== '/api/people {"name":"Noor","colour":"teal","username":"robin","role":""}') problems.push('added: ' + posted.join('; '));
    }
    posted.length = 0;
    if (!/People at home/.test(t)) problems.push('not headed People at home: ' + t);
    if (oldWays(main).length) problems.push('a way to the old page: ' + oldWays(main));
    /* A person's devices in their drawer (1.194.1): theirs with Remove,
     * the rest to give -- the house's, and others' with whose they are. */
    const tapIt = async (b) => {
      if (typeof b.onclick === 'function') await b.onclick({ target: b });
      for (const fn of (b._on && b._on.click) || []) await fn({ target: b });
    };
    const annaRow = walk(main).find((n) => /\bslrow\b/.test(cls(n)) && /Anna/.test(texts(n)));
    await tapIt(annaRow);
    let db = document.querySelector('.drawer-body');
    const dt = texts(db);
    if (!/annas-phone \| iPhone · 10\.0\.0\.5 · seen .* · m1/.test(dt) || !/iPad/.test(dt)) problems.push('her devices: ' + dt);
    const give = walk(db).find((n) => n.tagName === 'select' && n.attrs && n.attrs['aria-label'] === 'Give a device'
      || n.tagName === 'select' && n.getAttribute && n.getAttribute('aria-label') === 'Give a device');
    if (!give || !/tv \(10\.0\.0\.9\)/.test(texts(give)) || !/sams-laptop — Sam’s/.test(texts(give)) || /annas-phone/.test(texts(give))) problems.push('to give: ' + (give && texts(give)));
    const rm = walk(db).find((n) => n.tagName === 'button' && n.textContent === 'Remove' && /\bbtn quiet\b/.test(cls(n)));
    if (!rm) problems.push('no Remove for a device');
    else {
      await tapIt(rm);
      await tick();
      if (posted[0] !== '/api/device-owner {"mac":"m1","person_id":0}') problems.push('taken back: ' + posted.join('; '));
      db = document.querySelector('.drawer-body');
      if (!/annas-phone belongs to the house again\./.test(texts(db))) problems.push('said: ' + texts(db));
    }
    posted.length = 0;
    const give2 = walk(document.querySelector('.drawer-body')).find((n) => n.tagName === 'select' && (n.attrs ? n.attrs['aria-label'] : n.getAttribute('aria-label')) === 'Give a device');
    if (give2) {
      give2.value = 'm3';
      for (const fn of (give2._on && give2._on.change) || []) await fn({ target: give2 });
      await tick();
      if (posted[0] !== '/api/device-owner {"mac":"m3","person_id":1}') problems.push('given: ' + posted.join('; '));
    } else problems.push('no choice after a change');
    posted.length = 0;
    const row = walk(main).find((n) => /\bslrow\b/.test(cls(n)) && /Sam/.test(texts(n)));
    if (!row) throw new Error('no row for Sam: ' + t);
    const tap = async (b, e) => {
      if (typeof b.onclick === 'function') await b.onclick(e || { target: b });
      for (const fn of (b._on && b._on.click) || []) await fn(e || { target: b });
    };
    await tap(row);
    if (document.querySelector('.drawer-title').textContent !== 'Sam') problems.push('Sam\u2019s drawer: ' + document.querySelector('.drawer-title').textContent);
    const del = walk(document.querySelector('.drawer-body')).find((n) => n.tagName === 'button' && n.textContent === 'Remove' && /\bdanger\b/.test(cls(n)));
    await tap(del, { target: del });
    if (posted.length) problems.push('removed without asking');
    if (!/^Remove Sam\? Their devices go back to the house/.test(del.textContent)) problems.push('the first press doesn’t ask: ' + del.textContent);
    await tap(del, { target: del });
    if (posted[0] !== '/api/people/2 {"action":"remove"}') problems.push('remove: ' + posted.join('; '));
  } finally {
    globalThis.fetch = saved;
  }
  if (problems.length) {
    console.error(`  FAIL people: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   people: listed with their account and devices, added with a colour and an account, their devices taken back and given in their drawer, removed when asked twice');
  }
} catch (err) {
  console.error(`  FAIL people can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* ENCRYPTED DNS ON THE DNS PAGE (1.127.0): the forwarder named among
 * the servers in Settings, and the fallback said, with since when and why
 * (1.176.0: on the page as it is; the old one went). */
try {
  const bundle = await import('../modules/dns-linux/ui/index.js');
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const texts = (n) => walk(n).map((x) => x.textContent || '').join(' | ');
  const root = el('div', {});
  const c = ctx(root);
  const model = { interface: 'lan0', dhcp_from: '192.168.10.100', dhcp_to: '192.168.10.200', lease_hours: 12,
    upstreams: ['1.1.1.1', '9.9.9.9'], encrypted: true };
  let enc = { on: true, installed: true, using: 'plain', since: '2026-10-04T12:00:00Z', problem: 'no answer in 3 seconds' };
  c.api = async (path) => {
    if (String(path) === '/overview') {
      return { running: true, queries: 10, cache_size: 1000, servers: [
        { addr: '127.0.2.1#53', sent: 8, retried: 0, failed: 0, nxdomain: 0, latency_ms: 21 },
        { addr: '1.1.1.1#53', sent: 2, retried: 1, failed: 0, nxdomain: 0, latency_ms: 15 }] };
    }
    if (String(path) === '/encrypted') return enc;
    if (String(path) === '/settings') return { model };
    return reply();
  };
  c.core = async () => ({ lists: [] });
  const settingsTab = async (r) => {
    const b = walk(r).find((n) => n.tagName === 'button' && n.attrs && n.attrs.role === 'tab' && n.textContent === 'Settings');
    if (b && typeof b.onclick === 'function') b.onclick({});
    for (const fn of (b && b._on && b._on.click) || []) fn({});
    await new Promise((res) => setTimeout(res, 20));
  };
  const stop = await bundle.default(c);
  await new Promise((r) => setTimeout(r, 40));
  await settingsTab(root);
  const t = texts(root);
  const problems = [];
  if (!/Encrypted \(Cloudflare, Quad9\)/.test(t)) problems.push('the forwarder isn’t named among the servers');
  if (!/Encrypted DNS hasn’t answered since .*\(no answer in 3 seconds\), so names are asked onwards plainly for now\./.test(t)) problems.push('the fallback isn’t said: ' + t.slice(0, 600));
  if (typeof stop === 'function') stop();
  enc = { on: true, installed: true, using: 'encrypted' };
  const root2 = el('div', {});
  const c2 = ctx(root2);
  c2.api = c.api;
  c2.core = c.core;
  const stop2 = await bundle.default(c2);
  await new Promise((r) => setTimeout(r, 40));
  await settingsTab(root2);
  if (!/encrypted, through Cloudflare and Quad9/.test(texts(root2)) || /hasn’t answered/.test(texts(root2))) problems.push('answering isn’t said: ' + texts(root2).slice(0, 400));
  if (typeof stop2 === 'function') stop2();
  if (problems.length) {
    console.error(`  FAIL encrypted DNS on the DNS page: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   encrypted DNS on the DNS page: the forwarder named, the fallback said with since when and why');
  }
} catch (err) {
  console.error(`  FAIL encrypted DNS on the DNS page can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* THE DNS PAGE, IN THE NEW LOOK (1.158.0; decisions 254-258, 261): the
 * sentence; Today's tiles, what was blocked most and by whom, who asks
 * most; when lookups are not logged, one box with "Log for today only"
 * and "Log from now on", which can be closed; Names here; Settings with
 * the servers and "Logging lookups". */
const restoreClockDNS = freezeClock(new RealDate(2026, 9, 9, 12, 0));
try {
  const pg = await import('../modules/dns-linux/ui/index.js');
  const problems = [];
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const text = (n) => walk(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join('|');
  const press = async (n) => {
    if (typeof n.onclick === 'function') await n.onclick({});
    for (const f of (n._on && n._on.click) || []) await f({});
  };
  const tick = () => new Promise((r) => setTimeout(r, 15));
  // The pure parts.
  const noon = new Date(2026, 9, 9, 12, 0, 0);
  const at = (h, m) => Math.floor(new Date(2026, 9, 9, h, m).getTime() / 1000);
  if (pg.sinceWords(at(6, 12), noon) !== 'since 06:12 this morning' || pg.sinceWords(at(15, 40), noon) !== 'since 15:40 this afternoon'
    || pg.sinceWords(at(19, 5), noon) !== 'since 19:05 this evening' || pg.sinceWords(at(17, 30), noon) !== 'since 17:30 this afternoon' || pg.sinceWords(at(6, 12) - 86400, noon, () => '8 Oct 2026') !== 'since 8 Oct 2026'
    || pg.sinceWords(0, noon) !== '') {
    problems.push('since: ' + pg.sinceWords(at(6, 12), noon));
  }
  const t = pg.answerTime([{ sent: 30, latency_ms: 10, failed: 1 }, { sent: 10, latency_ms: 30, failed: 2 }, {}]);
  if (t.ms !== 15 || t.failed !== 3 || t.sent !== 40 || pg.answerTime([]).ms !== null) problems.push('answer time: ' + JSON.stringify(t));
  const two = [{ addr: '127.0.2.1#53', sent: 9, failed: 0 }, { addr: '1.1.1.1#53', sent: 1, failed: 0 }];
  const words = [
    [pg.onwardsWords({ on: true, using: 'encrypted' }, {}, two), 'Asked onwards encrypted, through Cloudflare and Quad9 \u2014 both answering well.'],
    [pg.onwardsWords(null, { upstreams: ['1.1.1.1', '9.9.9.9'] }, two), 'Asked onwards through 1.1.1.1 and 9.9.9.9 \u2014 both answering well.'],
    [pg.onwardsWords(null, {}, []), 'Asked onwards through your provider\u2019s servers.'],
    [pg.onwardsWords(null, {}, [{ sent: 10, failed: 2, addr: 'a' }, { sent: 10, failed: 1, addr: 'b' }, { sent: 9, failed: 0 }]), 'Asked onwards through your provider\u2019s servers \u2014 one is failing.'],
    [pg.onwardsWords(null, {}, [{ sent: 1, failed: 0 }, { sent: 1, failed: 0 }, { sent: 1, failed: 0 }]), 'Asked onwards through your provider\u2019s servers \u2014 all answering well.'],
    [pg.onwardsWords({ on: true, using: 'plain', since: 'S', problem: 'no answer in 3 seconds' }, {}, two, (x) => 'when ' + x),
      'Encrypted DNS hasn’t answered since when S (no answer in 3 seconds), so names are asked onwards plainly for now.'],
  ];
  words.push([pg.onwardsWords({ on: false, installed: true, using: 'plain' }, {}, []), 'Asked onwards through your provider\u2019s servers.']);
  for (const [got, want] of words) if (got !== want) problems.push('onwards: ' + got);
  if (pg.num(12400) !== '12,400' || pg.num() !== '0') problems.push('num');

  // Driven.
  const posted = [];
  const drawers = [];
  let refuseLog = '';
  let model = { interface: 'lan0', local_only: false, upstreams: [], local_names: [{ name: 'panel.home.arpa', address: '192.168.50.1' }, { name: 'nas.home.arpa', address: '192.168.50.9' }] };
  let today = { questions: 0, blocked: 0, top_blocked: [], asking: [], first: '06:00', resolver_since: at(6, 12) };
  const overview = { queries: 12400, cache_hit_rate: 61.2, servers: [
    { addr: '127.0.2.1#53', sent: 900, failed: 0, latency_ms: 11 }, { addr: '1.1.1.1#53', sent: 100, failed: 0, latency_ms: 11 }] };
  const kept = new Map();
  globalThis.localStorage = { getItem: (k) => (kept.has(k) ? kept.get(k) : null), setItem: (k, v) => kept.set(k, String(v)) };
  const c = ctx(el('div', {}));
  c.api = async (path, opts) => {
    if (path === '/overview') return JSON.parse(JSON.stringify(overview));
    if (path === '/today') return JSON.parse(JSON.stringify(today));
    if (path === '/settings') return { model: JSON.parse(JSON.stringify(model)) };
    if (path === '/encrypted') return { on: true, installed: true, using: 'encrypted' };
    if (path === '/querylog') {
      if (refuseLog) return { ok: false, problem: refuseLog };
      posted.push(opts.body.mode);
      model = { ...model, log_queries: opts.body.mode !== 'off', log_queries_today: opts.body.mode === 'today' };
      return { ok: true };
    }
    return {};
  };
  c.core = async (path) => {
    if (path === '/api/blocklists') return { lists: [{ id: 'a', name: 'A', enabled: true, names: 150000 }, { id: 'b', name: 'B', enabled: true, names: 34000 }] };
    if (path === '/api/net-devices') return { devices: [{ mac: 'AA:BB:CC:00:00:01', name: 'Living room TV' }] };
    return {};
  };
  let canWrite = true;
  c.can = (p) => p !== 'dns.conf.write' || canWrite;
  c.drawer = { open: (title, fill) => { const b = makeNode('div'); b.title = title; fill(b); drawers.push(b); }, close: () => {} };
  c.fmt.date = () => '8 Oct 2026';
  const stop = pg.dnsPage(c);
  await tick();
  const root = c.root;
  const line = () => text(walk(root).find((n) => /\bdnline\b/.test(cls(n))));
  const panel = (label) => walk(root).find((n) => /\bptabpanel\b/.test(cls(n)) && n.attrs['aria-label'] === label);
  const tab = (label) => walk(root).find((n) => /\bptab\b/.test(cls(n)) && n.textContent === label);
  const button = (n, label) => walk(n).find((x) => x.tagName === 'button' && (x.textContent === label || text(x).startsWith(label)));
  // Not logged.
  if (headsOf(root) !== 'Blocking:indigo | Settings, at a glance:grey') problems.push('the DNS page\u2019s headings: ' + headsOf(root));
  if (!/^Turning names into addresses for every device here\. \|12,400 questions\| answered since 06:12 this morning, with ads and trackers blocked\. \|Asked onwards encrypted, through Cloudflare and Quad9 \u2014 both answering well\.$/.test(line())) {
    problems.push('the line, not logged: ' + line());
  }
  const todayText = text(panel('Today'));
  for (const w of ['Answered|12,400|since 06:12 this morning', 'From memory|61%|answered instantly', 'Answer time|11|ms|when asked onwards, 0 failed',
    'On, for every device|184,000 ad and tracker sites on 2 lists', 'Lookups aren’t being logged', 'Log for today only|Switches itself off at midnight',
    'Log from now on|Stays on until you switch it off. Lookups older than a day are deleted.',
    'Asked onwards|encrypted, through Cloudflare and Quad9', 'Blocklists|2 lists, 184,000 names', 'Names here|2 local names, like panel.home.arpa', 'Logging lookups|Not logged']) {
    if (!todayText.includes(w)) problems.push('not logged, missing: ' + w);
  }
  if (/Blocked most/.test(todayText)) problems.push('empty lists shown when not logged');
  if (walk(root).some((n) => n.tagName === 'a' && n.attrs.href === '#m/local')) problems.push('a way to the old page, which went at 1.176.0');
  // Switched on for today.
  await press(button(panel('Today'), 'Log for today only'));
  await tick();
  if (posted.join() !== 'today') problems.push('posted: ' + posted.join());
  today = { questions: 12400, blocked: 2310, first: '00:00', since: at(0, 0), why: 'at midnight', resolver_since: at(6, 12),
    top_blocked: ['doubleclick.net', 'app-measurement.com', 'samsungads.com', 'telemetry.microsoft.com', 'a.example', 'b.example'].map((name, i) => ({
      name, n: 640 - i * 50, by: i === 0 ? [{ client: '192.168.50.72', mac: 'aa:bb:cc:00:00:01', name: 'tv', n: 600 }, { client: '192.168.50.20', name: 'iPad', n: 40 }]
        : i === 1 ? [{ client: '192.168.50.20', name: 'iPad', n: 410 }] : [] })),
    asking: [{ client: '192.168.50.72', mac: 'aa:bb:cc:00:00:01', n: 4180 }, { client: '192.168.50.20', name: 'iPad', n: 2090 }, { client: '192.168.50.30', n: 10 }] };
  if (typeof stop === 'function') stop();
  // A page drawn while logging today.
  const c3 = ctx(el('div', {}));
  Object.assign(c3, { api: c.api, core: c.core, can: c.can, drawer: c.drawer, fmt: c.fmt });
  const stop3 = pg.dnsPage(c3);
  await tick();
  const r3 = c3.root;
  const line3 = text(walk(r3).find((n) => /\bdnline\b/.test(cls(n))));
  if (!/^Turning names into addresses for every device here\. \|Today \|12,400 questions\|, \|2,310 blocked\| as ads and trackers\. \|Asked onwards/.test(line3)) problems.push('the line, logged: ' + line3);
  const p3 = walk(r3).find((n) => /\bptabpanel\b/.test(cls(n)) && n.attrs['aria-label'] === 'Today');
  const t3 = text(p3);
  for (const w of ['Answered|12,400|61% from memory, instantly', 'Blocked|2,310|19% of all questions', 'Answer time|11|ms|when not from memory',
    'Blocked most today', 'doubleclick.net|mostly Living room TV|640', 'app-measurement.com|iPad|590', 'Asking most', 'Living room TV|4,180', 'iPad|2,090', '192.168.50.30|10',
    'Logging lookups|Logged today only, until midnight']) {
    if (!t3.includes(w)) problems.push('logged, missing: ' + w);
  }
  if (/Lookups aren’t being logged/.test(t3)) problems.push('the box while logging');
  const rows = walk(p3).filter((n) => /\bdnrow\b/.test(cls(n)));
  if (rows.length !== 5) problems.push('rows: ' + rows.length);
  const bars = walk(p3).filter((n) => /\bdnbarfill\b/.test(cls(n))).map((n) => n.attrs.style);
  if (bars.join() !== 'width:100%,width:50%,width:2%') problems.push('bars: ' + bars.join());
  await press(rows[0]);
  const d0 = drawers[drawers.length - 1];
  if (d0.title !== 'doubleclick.net' || !/640 times/.test(text(d0)) || !/Living room TV\|192\.168\.50\.72\|600/.test(text(d0)) || !/iPad\|192\.168\.50\.20\|40/.test(text(d0))) {
    problems.push('the drawer: ' + d0.title + ' ' + text(d0));
  }
  await press(rows[2]);
  if (!/panel hasn’t seen a device ask for it/.test(text(drawers[drawers.length - 1]))) problems.push('nobody asked: ' + text(drawers[drawers.length - 1]));
  await press(walk(p3).find((n) => /\bdnall\b/.test(cls(n))));
  if (drawers[drawers.length - 1].title !== 'Blocked most today' || walk(drawers[drawers.length - 1]).filter((n) => /\bdnrow\b/.test(cls(n))).length !== 6) problems.push('all of them');
  // Settings: the rows, the servers, and logging switched.
  const sTab = walk(r3).find((n) => /\bptab\b/.test(cls(n)) && n.textContent === 'Settings');
  await press(sTab);
  const ps = walk(r3).find((n) => /\bptabpanel\b/.test(cls(n)) && n.attrs['aria-label'] === 'Settings');
  if (ps.hidden || p3.hidden === false) problems.push('the Settings tab isn’t the one shown');
  const ts = text(ps);
  for (const w of ['Asked onwards|encrypted, through Cloudflare and Quad9', 'Encrypted|on, over HTTPS; if it stops answering, your provider\u2019s servers are asked', 'Home domain|home.arpa',
    'From the internet|answered', 'Logging lookups|Logged today only, until midnight',
    'How each server is answering', 'Encrypted (Cloudflare, Quad9)|900 asked \u00b7 0 failed|11 ms', '1.1.1.1#53|100 asked']) {
    if (!ts.includes(w)) problems.push('settings, missing: ' + w);
  }
  await press(walk(ps).find((n) => /\bslrow\b/.test(cls(n)) && /Logging lookups/.test(text(n))));
  const dl = drawers[drawers.length - 1];
  if (dl.title !== 'Logging lookups' || button(dl, 'Log for today only') || !button(dl, 'Log from now on') || !button(dl, 'Stop logging')
    || !/until midnight\. It deletes lookups older than a day, and keeps 200 MB at most\./.test(text(dl))) {
    problems.push('the logging drawer: ' + text(dl));
  }
  posted.length = 0;
  await press(button(dl, 'Stop logging'));
  if (posted.join() !== 'off') problems.push('stopped: ' + posted.join());
  await tick();
  // The tab showing is painted again with what changed.
  if (!/Logging lookups\|Not logged/.test(text(ps))) problems.push('the Settings tab after stopping: ' + text(ps).slice(0, 400));
  if (!/From the internet\|answered/.test(text(ps))) problems.push('answered from the internet: ' + text(ps).slice(0, 400));
  // Refused: said in the drawer.
  await press(walk(ps).find((n) => /\bslrow\b/.test(cls(n)) && /Logging lookups/.test(text(n))));
  const dr = drawers[drawers.length - 1];
  refuseLog = 'a DHCP or DNS change is waiting to be confirmed';
  await press(button(dr, 'Log for today only'));
  if (!/Not switched: a DHCP or DNS change is waiting to be confirmed/.test(text(dr))) problems.push('refused: ' + text(dr));
  refuseLog = '';
  // Names here.
  await press(walk(r3).find((n) => /\bptab\b/.test(cls(n)) && n.textContent === 'Names here'));
  const pn = walk(r3).find((n) => /\bptabpanel\b/.test(cls(n)) && n.attrs['aria-label'] === 'Names here');
  if (!/panel\.home\.arpa\|192\.168\.50\.1/.test(text(pn)) || !/nas\.home\.arpa\|192\.168\.50\.9/.test(text(pn))) problems.push('names here: ' + text(pn));
  if (typeof stop3 === 'function') stop3();
  // Too big: since then. Refused: said. Without the right to change it: no choices; the box closed stays closed.
  model = { ...model, log_queries: true, log_queries_today: false, local_only: undefined };
  today = { ...today, why: 'it reached 200 MB', since: at(14, 3) };
  const c4 = ctx(el('div', {}));
  Object.assign(c4, { api: c.api, core: c.core, can: c.can, drawer: c.drawer, fmt: c.fmt });
  const stop4 = pg.dnsPage(c4);
  await tick();
  const l4 = text(walk(c4.root).find((n) => /\bdnline\b/.test(cls(n))));
  if (!/\|Since 14:03 \|12,400 questions/.test(l4) || !/Counted since 14:03, because the log reached 200 MB/.test(text(c4.root))) problems.push('too big: ' + l4);
  if (!/Logging lookups\|Logged from now on/.test(text(c4.root))) problems.push('from now on');
  await press(walk(c4.root).find((n) => /\bptab\b/.test(cls(n)) && n.textContent === 'Settings'));
  if (!/From the internet\|refused \u2014 only devices here are answered/.test(text(c4.root))) problems.push('refused from the internet');
  if (typeof stop4 === 'function') stop4();
  model = { ...model, log_queries: false };
  canWrite = false;
  const c5 = ctx(el('div', {}));
  Object.assign(c5, { api: c.api, core: c.core, can: c.can, drawer: c.drawer, fmt: c.fmt });
  const stop5 = pg.dnsPage(c5);
  await tick();
  const t5 = text(c5.root);
  if (!/Somebody who may change the DNS settings can switch it on\./.test(t5) || /Log for today only/.test(t5)) problems.push('without the right: ' + t5.slice(0, 300));
  const closeB = walk(c5.root).find((n) => /\bdnclose\b/.test(cls(n)));
  await press(closeB);
  const box = walk(c5.root).find((n) => /\bdnbox\b/.test(cls(n)));
  if (!box.hidden || kept.get('panel.dns.logbox') !== '1') problems.push('the box not closed');
  if (typeof stop5 === 'function') stop5();
  const c6 = ctx(el('div', {}));
  Object.assign(c6, { api: c.api, core: c.core, can: c.can, drawer: c.drawer, fmt: c.fmt });
  const stop6 = pg.dnsPage(c6);
  await tick();
  if (walk(c6.root).some((n) => /\bdnbox\b/.test(cls(n)))) problems.push('the box back after it was closed');
  if (typeof stop6 === 'function') stop6();
  // Logged, blocking off: nothing said blocked.
  const c8 = ctx(el('div', {}));
  Object.assign(c8, { api: c.api, can: c.can, drawer: c.drawer, fmt: c.fmt });
  c8.core = async (path) => (path === '/api/blocklists' ? { lists: [{ id: 'a', name: 'A', enabled: false, names: 1 }] } : {});
  model = { ...model, log_queries: true };
  const stop8 = pg.dnsPage(c8);
  await tick();
  const l8 = text(walk(c8.root).find((n) => /\bdnline\b/.test(cls(n))));
  if (/blocked/.test(l8) || !/12,400 questions\|\. \|Asked/.test(l8)) problems.push('blocking off, logged: ' + l8);
  if (typeof stop8 === 'function') stop8();
  // The module's page: this one.
  const idx = await import('../modules/dns-linux/ui/index.js');
  const c9 = ctx(el('div', {}));
  Object.assign(c9, { api: c.api, core: c.core, can: c.can, drawer: c.drawer, fmt: c.fmt });
  const stop9 = await idx.default(c9);
  await tick();
  if (!walk(c9.root).some((n) => /\bdnline\b/.test(cls(n)))) problems.push('DNS on its own isn’t the new page');
  if (typeof stop9 === 'function') stop9();
  // The resolver not answering: said.
  const c7 = ctx(el('div', {}));
  Object.assign(c7, { core: c.core, can: c.can, drawer: c.drawer, fmt: c.fmt });
  c7.api = async (path) => (path === '/overview' ? { unavailable: 'dnsmasq isn’t running', queries: 0, servers: [] } : {});
  const stop7 = pg.dnsPage(c7);
  await tick();
  const err7 = walk(c7.root).find((n) => /\berr\b/.test(cls(n)));
  if (!/The resolver isn’t answering: dnsmasq isn’t running/.test(text(c7.root)) || !err7 || err7.hidden) problems.push('not answering: ' + text(c7.root).slice(0, 200));
  if (typeof stop7 === 'function') stop7();
  delete globalThis.localStorage;
  if (problems.length) {
    console.error('  FAIL the DNS page: ' + problems.join('; '));
    failed++;
  } else {
    console.log('  ok   the DNS page: the sentence, today, blocked most and who asks most, the box when lookups aren’t logged, logging switched, names and settings');
  }
} catch (err) {
  console.error(`  FAIL the DNS page can’t be driven: ${err.stack || err.message}`);
  failed++;
}
restoreClockDNS();

/* THE DHCP PAGE, IN THE NEW LOOK (1.159.0; decisions 254, 260-261): the
 * sentence; Devices as words -- new today first and washed, then by
 * address -- searched and narrowed with the chips; pinned ones not here
 * now listed too; a device's drawer, pinning it and letting it go through
 * the settings; Settings as rows. */
const restoreClockDHCP = freezeClock(new RealDate(2026, 9, 9, 12, 0));
try {
  const pg = await import('../modules/dhcp-linux/ui/index.js');
  const problems = [];
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const text = (n) => walk(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join('|');
  const press = async (n) => {
    if (typeof n.onclick === 'function') await n.onclick({});
    for (const f of (n._on && n._on.click) || []) await f({});
  };
  const tick = () => new Promise((r) => setTimeout(r, 15));
  // The pure parts.
  const now = new Date(2026, 9, 9, 12, 0, 0);
  const at = (d, h, m) => new Date(2026, 9, d, h, m).toISOString();
  for (const [got, want] of [
    [pg.keepsWords(true, at(9, 13, 0), now), 'always this one'],
    [pg.keepsWords(false, at(9, 18, 5), now), 'until 18:05'],
    [pg.keepsWords(false, at(10, 5, 42), now), 'until 05:42 tomorrow'],
    [pg.keepsWords(false, at(12, 5, 42), now, () => '12 Oct 2026'), 'until 12 Oct 2026'],
    [pg.keepsWords(false, at(9, 11, 0), now), 'its time is up'],
    [pg.keepsWords(false, '', now), 'as long as it likes'],
    [pg.keepsWords(false, new Date(now.getTime() - 30000).toISOString(), now), 'its time is up'],
  ]) if (got !== want) problems.push(`keeps: ${got}, not ${want}`);
  if (!(pg.ipNum('10.0.5.9') < pg.ipNum('10.0.5.10')) || pg.ipNum('x') !== Infinity || pg.ipNum('10.0.5.256') !== Infinity || pg.ipNum('1.2.3') !== Infinity) problems.push('ipNum');
  const over = { size: 201, in_use: 3, from: '10.0.5.20', to: '10.0.5.220', lease_hours: 12, router: '10.0.5.1', dns_server: '10.0.5.1', interface: 'eth1',
    model: { interface: 'eth1', dhcp_from: '10.0.5.20', dhcp_to: '10.0.5.220', lease_hours: 12, static_leases: [{ mac: 'aa:00:00:00:00:01', address: '10.0.5.23', name: 'aidenpc' }, { mac: 'aa:00:00:00:00:07', address: '10.0.5.50', name: 'printer' }] },
    reservations: [{ mac: 'AA:00:00:00:00:01', address: '10.0.5.23', name: 'aidenpc' }, { mac: 'aa:00:00:00:00:07', address: '10.0.5.50', name: 'printer' }],
    leases: [
      { mac: 'aa:00:00:00:00:02', address: '10.0.5.61', hostname: 'iPhone', ends: at(10, 7, 15), device: { kind: 'iPhone' } },
      { mac: 'aa:00:00:00:00:01', address: '10.0.5.23', hostname: 'aidenpc', ends: at(9, 22, 0), device: { kind: 'Windows PC' } },
      { mac: 'aa:00:00:00:00:11', address: '10.0.5.118', hostname: 'Galaxy-S21', ends: at(10, 5, 42), device: { kind: 'Samsung phone', private_mac: true } },
      { address: 'fd00::5', hostname: 'v6only' },
      { mac: 'aa:00:00:00:00:09', address: '10.0.5.9', ends: at(10, 1, 0) }] };
  const seen = [{ mac: 'AA:00:00:00:00:11', first_seen: new Date().toISOString() }, { mac: 'aa:00:00:00:00:09', name: 'Living room TV', first_seen: '2026-01-01T00:00:00Z' }];
  const people = [{ id: 1, name: 'Robin' }];
  const owners = { 'aa:00:00:00:00:01': 1, 'aa:00:00:00:00:02': 1, 'aa:00:00:00:00:09': 5 };
  const ds = pg.devicesOf(over, seen, owners, people);
  const said = ds.map((d) => [d.name, d.address, d.person, d.kind, d.reserved ? 'pinned' : '', d.here ? 'here' : 'away', d.newToday ? 'new' : ''].join('/')).join(' | ');
  if (said !== 'Galaxy-S21/10.0.5.118//Samsung phone//here/new | Living room TV/10.0.5.9///' + '/here/ | aidenpc/10.0.5.23/Robin/Windows PC/pinned/here/ | printer/10.0.5.50///pinned/away/ | iPhone/10.0.5.61/Robin/iPhone//here/') {
    problems.push('devices: ' + said);
  }
  if (pg.devicesOf(null, null, null, null).length !== 0) problems.push('nothing');
  const g = ds[0];
  for (const [typed, want] of [['', true], ['galaxy', true], ['118', true], ['AA:00:00:00:00:11', true], ['samsung', true], ['robin', false]]) {
    if (pg.matches(g, typed) !== want) problems.push(`"${typed}" matches ${!want}`);
  }
  if (!pg.matches(ds[2], 'robin')) problems.push('by person');

  // Driven.
  const applied = [];
  const drawers = [];
  let canWrite = true;
  const c = ctx(el('div', {}));
  c.api = async (path, opts) => {
    if (path === '/overview') return JSON.parse(JSON.stringify(over));
    if (path === '/render') return { ok: true, body: 'conf', model: opts.body };
    if (path === '/apply') { applied.push(opts.body.model.static_leases.map((r) => r.mac + '=' + r.address).join(',')); return { ok: true }; }
    return {};
  };
  c.core = async (path) => (path === '/api/net-devices' ? { devices: seen } : path === '/api/people' ? { people, owners } : {});
  c.can = (p) => p !== 'dns.conf.write' || canWrite;
  c.drawer = { open: (title, fill) => { const b = makeNode('div'); b.title = title; fill(b); drawers.push(b); }, close: () => {} };
  const stop = pg.dhcpPage(c);
  await tick();
  const root = c.root;
  const line = text(walk(root).find((n) => /\bdhline\b/.test(cls(n))));
  if (line !== 'Giving each device an address when it joins. |4 devices| have one now, of the 201 there are.| 2 always get the same one.') problems.push('the line: ' + line);
  const rows = () => walk(root).filter((n) => /\bdhrow\b/.test(cls(n)));
  const r0 = rows();
  if (r0.length !== 5 || !/\bnew\b/.test(cls(r0[0])) || !/Galaxy-S21\|new today\|nobody\u2019s yet \u00b7 Samsung phone\|10\.0\.5\.118\|until 05:42/.test(text(r0[0]))) problems.push('the first row: ' + (r0[0] && text(r0[0])));
  if (!/aidenpc\|Robin \u00b7 Windows PC\|10\.0\.5\.23\|always this one/.test(text(r0[2]))) problems.push('a pinned row: ' + text(r0[2]));
  if (!/printer\|nobody\u2019s yet\|10\.0\.5\.50\|always this one, not here now/.test(text(r0[3]))) problems.push('pinned, away: ' + text(r0[3]));
  const chipTexts = walk(root).filter((n) => /\bdhchip\b/.test(cls(n))).map((n) => n.textContent);
  if (chipTexts.join(',') !== 'All 5,Always the same 2,New today 1') problems.push('chips: ' + chipTexts.join(','));
  await press(walk(root).find((n) => /\bdhchip\b/.test(cls(n)) && n.textContent === 'Always the same 2'));
  if (rows().map((n) => text(n).split('|')[0]).join(',') !== 'aidenpc,printer') problems.push('always the same: ' + rows().map((n) => text(n).split('|')[0]).join(','));
  await press(walk(root).find((n) => /\bdhchip\b/.test(cls(n)) && n.textContent === 'New today 1'));
  if (rows().length !== 1) problems.push('new today: ' + rows().length);
  await press(walk(root).find((n) => /\bdhchip\b/.test(cls(n)) && n.textContent === 'All 5'));
  const search = walk(root).find((n) => /\bdhsearch\b/.test(cls(n)));
  search.value = 'robin';
  search._on.input.forEach((f) => f({}));
  if (rows().length !== 2) problems.push('searched: ' + rows().length);
  search.value = 'nothing-like-it';
  search._on.input.forEach((f) => f({}));
  if (rows().length || !/No device matches \u201cnothing-like-it\u201d/.test(text(root))) problems.push('nothing found');
  search.value = '';
  search._on.input.forEach((f) => f({}));
  // A device's drawer: the facts, pinned, let go.
  await press(rows()[0]);
  let d = drawers[drawers.length - 1];
  if (d.title !== 'Galaxy-S21' || !/Hardware address\|aa:00:00:00:00:11 \u00b7 a private one/.test(text(d)) || !/Whose\|nobody\u2019s yet/.test(text(d))
    || !/First seen\|today/.test(text(d)) || !/What it is\|Samsung phone/.test(text(d))) problems.push('the drawer: ' + text(d));
  const pinB = walk(d).find((n) => n.tagName === 'button' && n.textContent === 'Always give it 10.0.5.118');
  await press(pinB);
  await tick();
  if (applied[0] !== 'aa:00:00:00:00:01=10.0.5.23,aa:00:00:00:00:07=10.0.5.50,aa:00:00:00:00:11=10.0.5.118') problems.push('pinned: ' + applied.join(' / '));
  if (!/Confirm it in the band at the top/.test(text(d))) problems.push('not told to confirm: ' + text(d));
  await press(rows()[2]);
  d = drawers[drawers.length - 1];
  await press(walk(d).find((n) => n.tagName === 'button' && n.textContent === 'Let it take any address'));
  await tick();
  if (applied[1] !== 'aa:00:00:00:00:07=10.0.5.50') problems.push('let go: ' + applied.join(' / '));
  // New today chosen, then none new: back to All at the next look (a change refreshes it).
  await press(walk(root).find((n) => /\bdhchip\b/.test(cls(n)) && n.textContent === 'New today 1'));
  const savedSeen = seen[0].first_seen;
  seen[0].first_seen = '2026-01-01T00:00:00Z';
  await press(rows()[0]);
  await press(walk(drawers[drawers.length - 1]).find((n) => n.tagName === 'button' && /^Always give it/.test(n.textContent)));
  await tick();
  if (rows().length !== 5 || walk(root).some((n) => /\bdhchip\b/.test(cls(n)) && /^New today/.test(n.textContent))) problems.push('the chip gone, not back to All: ' + rows().length);
  seen[0].first_seen = savedSeen;
  // Settings.
  await press(walk(root).find((n) => /\bptab\b/.test(cls(n)) && n.textContent === 'Settings'));
  const ps = walk(root).find((n) => /\bptabpanel\b/.test(cls(n)) && n.attrs['aria-label'] === 'Settings');
  const ts = text(ps);
  for (const w of ['Addresses given|10.0.5.20 \u2013 10.0.5.220 \u00b7 1% in use', 'For how long|12 hours, then again', 'Way out and names|through this panel, 10.0.5.1',
    'Always the same|2 devices', 'Given on|eth1']) if (!ts.includes(w)) problems.push('settings, missing: ' + w);
  if (walk(root).some((n) => n.tagName === 'a' && n.attrs.href === '#m/local')) problems.push('a way to the old page, which went at 1.176.0');
  // A change from Settings: the tab painted again with what changed; another way out said apart.
  over.reservations = [];
  over.router = '10.0.5.254';
  await press(walk(ps).find((n) => /\bslrow\b/.test(cls(n)) && /Always the same/.test(text(n))));
  const ed = drawers[drawers.length - 1];
  const go = walk(ed).find((n) => n.tagName === 'button' && n.textContent === 'Check and apply');
  if (!go) problems.push('no editor');
  else await press(go);
  await tick();
  if (!/Always the same\|none/.test(text(ps)) || !/Way out and names\|way out 10\.0\.5\.254, names 10\.0\.5\.1/.test(text(ps))) problems.push('settings after a change: ' + text(ps));
  over.router = '10.0.5.1';
  if (typeof stop === 'function') stop();
  // Many: twenty-five, then the rest when asked.
  const many = { ...over, reservations: [], leases: Array.from({ length: 30 }, (_, i) => ({ mac: 'bb:00:00:00:00:' + String(i).padStart(2, '0'), address: '10.0.6.' + (i + 1), hostname: 'dev' + i, ends: at(10, 5, 0) })) };
  const c5 = ctx(el('div', {}));
  Object.assign(c5, { core: c.core, can: c.can, drawer: c.drawer });
  c5.api = async (path) => (path === '/overview' ? JSON.parse(JSON.stringify(many)) : {});
  const stop5 = pg.dhcpPage(c5);
  await tick();
  const rows5 = () => walk(c5.root).filter((n) => /\bdhrow\b/.test(cls(n)));
  if (rows5().length !== 25 || !/5 more \u00b7 \|show them/.test(text(c5.root))) problems.push('many: ' + rows5().length);
  const s5 = walk(c5.root).find((n) => /\bdhsearch\b/.test(cls(n)));
  s5.value = 'dev';
  s5._on.input.forEach((f) => f({}));
  if (rows5().length !== 30) problems.push('many, searched: ' + rows5().length);
  s5.value = '';
  s5._on.input.forEach((f) => f({}));
  await press(walk(c5.root).find((n) => n.tagName === 'button' && n.textContent === 'show them'));
  if (rows5().length !== 30) problems.push('many, shown: ' + rows5().length);
  if (typeof stop5 === 'function') stop5();
  // Without the right to change it: no pinning. Nearly full: said.
  canWrite = false;
  over.in_use = 190;
  const c2 = ctx(el('div', {}));
  Object.assign(c2, { api: c.api, core: c.core, can: c.can, drawer: c.drawer });
  const stop2 = pg.dhcpPage(c2);
  await tick();
  if (!/Nearly all are given out/.test(text(c2.root)) || walk(c2.root).find((n) => /\berr\b/.test(cls(n))).hidden) problems.push('nearly full not said');
  await press(walk(c2.root).filter((n) => /\bdhrow\b/.test(cls(n)))[0]);
  if (/Always give it/.test(text(drawers[drawers.length - 1]))) problems.push('pinning without the right');
  if (typeof stop2 === 'function') stop2();
  // The leases unreadable: said.
  const c3 = ctx(el('div', {}));
  Object.assign(c3, { core: c.core, can: c.can, drawer: c.drawer });
  c3.api = async () => ({ unavailable: 'no broker connection' });
  const stop3 = pg.dhcpPage(c3);
  await tick();
  if (!/The leases can’t be read: no broker connection\./.test(text(c3.root))) problems.push('unreadable: ' + text(c3.root).slice(0, 200));
  if (typeof stop3 === 'function') stop3();
  // The module's page on its own is this one.
  const idx = await import('../modules/dhcp-linux/ui/index.js');
  const c4 = ctx(el('div', {}));
  Object.assign(c4, { api: c.api, core: c.core, can: c.can, drawer: c.drawer });
  const stop4 = await idx.default(c4);
  await tick();
  if (!walk(c4.root).some((n) => /\bdhline\b/.test(cls(n)))) problems.push('DHCP on its own isn’t the new page');
  if (typeof stop4 === 'function') stop4();
  if (problems.length) {
    console.error('  FAIL the DHCP page: ' + problems.join('; '));
    failed++;
  } else {
    console.log('  ok   the DHCP page: the sentence, devices as words, searched and chosen by chips, a drawer that pins and lets go, settings as rows');
  }
} catch (err) {
  console.error(`  FAIL the DHCP page can’t be driven: ${err.stack || err.message}`);
  failed++;
}
restoreClockDHCP();

/* MAINTENANCE, IN THE NEW LOOK (1.160.0; decisions 254, 259-260): the
 * sentence; rows in four groups that say how each thing is, amber where
 * it wants a look; each opening a drawer with the old page's card; kept
 * out at the relay and let through; restarting the panel, and the machine
 * asked twice; not for who is not an administrator. */
try {
  const mt = await import('../web/maint.js');
  const problems = [];
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const text = (n) => walk(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join('|');
  const press = async (n) => {
    if (typeof n.onclick === 'function') await n.onclick({});
    for (const f of (n._on && n._on.click) || []) await f({});
  };
  const tick = () => new Promise((r) => setTimeout(r, 15));
  const W = (w) => [w.value, w.hint, w.amber ? 'amber' : ''].join('/');
  // The words.
  for (const [got, want] of [
    [W(mt.versionWords({ version: '1.160.0', installed: '1.160.0', previous: '1.159.0' })), '1.160.0/1.159.0 kept to go back to/'],
    [W(mt.versionWords({ version: '1.160.0', installed: '1.160.0', previous: '1.160.0' })), '1.160.0//'],
    [W(mt.versionWords({ version: '1.160.0', installed: '1.160.0', staged: { version: '1.161.0' }, panels: { staged_from: 'office' } })), '1.161.0 is ready to install, from office/running 1.160.0/amber'],
    [W(mt.versionWords({ version: '1.160.0', installed: '1.160.0', staged: { version: '1.161.0' } })), '1.161.0 is ready to install/running 1.160.0/amber'],
    [W(mt.versionWords({ version: '1.160.0', installed: '1.161.0' })), '1.161.0 is on disk, restart to run it/running 1.160.0/amber'],
    [W(mt.versionWords({ version: '1.161.0', installed: '1.161.0', pending: { version: '1.161.0' } })), '1.161.0 is installed, waiting for you to confirm it/it goes back by itself if not confirmed/amber'],
    [W(mt.versionWords({ unavailable: 'no broker' })), 'Not reporting/no broker/amber'],
    [W(mt.versionWords(null)), 'Not reporting//amber'],
    [W(mt.osWords({ auto: true, slot: '03:00', last: { at: 'T', ok: true, installed: ['a', 'b'] } }, (x) => 'at ' + x)), 'Installs its updates by itself, at 03:00/last run at T: 2 packages/'],
    [W(mt.osWords({ auto: true, last: { at: 'T', ok: true, installed: ['a'] } }, (x) => x)), 'Installs its updates by itself, at night/last run T: 1 package/'],
    [W(mt.osWords({ auto: false, last: { at: 'T', ok: true, installed: [], summary: 'nothing new' } })), 'Updates only when you press Install now/last run T: nothing new/'],
    [W(mt.osWords({ auto: true, slot: '03:00', restart: { needed: true } })), 'Installs its updates by itself, at 03:00/a restart is needed to finish them/amber'],
    [W(mt.osWords({ auto: true, slot: '03:00', running: true })), 'Installs its updates by itself, at 03:00/installing now/'],
    [W(mt.osWords({ auto: true, slot: '03:00', last: { ok: false, problem: 'dpkg locked' } })), 'Installs its updates by itself, at 03:00/the last run failed: dpkg locked/amber'],
    [W(mt.osWords(null)), 'Not reporting//amber'],
    [W(mt.nameWords({ name: 'panel.example.org', not_after: 'N' }, (x) => 'on ' + x)), 'panel.example.org/certificate until on N, renewed by itself/'],
    [W(mt.nameWords({ name: 'p.example', problem: 'rate limited' })), 'p.example/the certificate couldn’t be renewed: rate limited/amber'],
    [W(mt.nameWords({ name: 'p.example', working: true })), 'p.example/a certificate is being asked for/'],
    [W(mt.nameWords({ name: 'p.example' })), 'p.example/no certificate yet/amber'],
    [W(mt.nameWords({})), 'None, you reach it by its address/a browser warns about its own certificate/'],
    [W(mt.nameWords(null)), 'Not reporting//amber'],
    [W(mt.relayWords({ joined: true, relay: 'r.example', connected: true, outside: true })), 'Connected, through r.example/from outside on, everyone uses a second factor/'],
    [W(mt.relayWords({ joined: true, relay: 'r.example', connected: true, outside: true, without_second_factor: ['anna'] })), 'Connected, through r.example/from outside on; anna has no second factor/'],
    [W(mt.relayWords({ joined: true, relay: 'r.example', connected: true, outside: true, without_second_factor: ['anna', 'sam'] })), 'Connected, through r.example/from outside on; anna, sam have no second factor/'],
    [W(mt.relayWords({ joined: true, relay: 'r.example', connected: true })), 'Connected, through r.example/from outside is off, only other panels/'],
    [W(mt.relayWords({ joined: true, relay: 'r.example', connected: true, held: 'x', without_second_factor: ['anna'] })), 'Connected, through r.example/from outside is switched off on the relay/'],
    [W(mt.relayWords({ joined: true, relay: 'r.example', problem: 'refused' })), 'Not connected to r.example/refused/amber'],
    [W(mt.relayWords({ joined: true, relay: 'r.example' })), 'Not connected to r.example/connecting/amber'],
    [W(mt.relayWords({ name: 'p' })), 'None/reached from outside only through your VPN/'],
    [W(mt.relayWords({})), 'None/the panel needs a name first/'],
    [W(mt.relayWords(null)), 'Not reporting//amber'],
  ]) if (got !== want) problems.push(`words: ${got}, not ${want}`);
  const up = { version: '1.160.0', installed: '1.160.0' };
  const os = { auto: true, slot: '03:00' };
  const relay = { joined: true, relay: 'r', connected: true, outside: true, blocked: [{ address: '203.0.113.7', until: 'U' }] };
  for (const [got, want] of [
    [mt.sentenceOf(up, os, relay), 'Everything is up to date. The panel can be reached from outside, through the relay. The relay is blocking one address.'],
    [mt.sentenceOf({ ...up, staged: { version: '1.161.0' } }, os, null), '1.161.0 is ready to install.'],
    [mt.sentenceOf(up, { ...os, restart: { needed: true } }, { joined: true }), 'A restart is needed to finish them. The relay isn’t connected.'],
    [mt.sentenceOf(up, os, { ...relay, blocked: [{}, {}] }), 'Everything is up to date. The panel can be reached from outside, through the relay. The relay is blocking 2 addresses.'],
    [mt.sentenceOf(null, null, null), ''],
    [mt.sentenceOf(up, os, { joined: true, connected: true, outside: false }), 'Everything is up to date.'],
    [mt.sentenceOf(up, os, { joined: false, connected: false }), 'Everything is up to date.'],
    [mt.sentenceOf({ unavailable: 'x' }, os, null), ''],
  ]) if (got !== want) problems.push(`sentence: ${got}, not ${want}`);
  const noon = new Date(2026, 9, 9, 12, 0);
  if (mt.untilWords(new Date(2026, 9, 9, 12, 40).toISOString(), () => 'D', noon) !== '12:40' || mt.untilWords(new Date(2026, 9, 10, 1, 0).toISOString(), () => 'D', noon) !== 'D'
    || mt.untilWords('nonsense', () => 'D', noon) !== '') problems.push('until');

  // Driven.
  const posted = [];
  const drawers = [];
  let closed = 0;
  const followed = [];
  let st = { up: { ...up, previous: '1.159.0' }, os: { ...os, last: { at: 'T', ok: true, installed: ['a', 'b'] } }, name: { name: 'p.example', not_after: 'N' },
    relay: { ...relay, blocked: [{ address: '203.0.113.7', until: new Date(Date.now() + 3600e3).toISOString() }] }, sys: { host: { uptime_sec: 3600 } } };
  const apiF = async (path, opts) => {
    if (opts && opts.method === 'POST') { posted.push(path + ' ' + JSON.stringify(opts.body)); return { ok: true }; }
    return JSON.parse(JSON.stringify({ '/api/upgrade': st.up, '/api/os': st.os, '/api/certificate': st.name, '/api/relay': st.relay, '/api/m/sys/overview': st.sys }[path] || null));
  };
  const made = [];
  const card = (k) => () => { made.push(k); const n = makeNode('div'); n.className = 'fakecard'; n.textContent = 'card ' + k; return n; };
  const deps = { el, clear, api: apiF, can: (p) => p === 'panel.admin', title: (text, icon, hue) => el('h3', { class: 'hnhead3 khead k-' + hue }, el('span', { text })), 
    openDrawer: (title, fill) => { const b = makeNode('div'); b.title = title; fill(b); drawers.push(b); }, closeDrawer: () => { closed++; },
    busyButton: (label, run, opts) => { const b = el('button', { type: 'button', class: 'btn ' + ((opts && opts.class) || ''), text: label }); b.onclick = () => run(); return b; },
    dateText: (x) => 'date ' + x, dateTimeText: (x) => 'dt ' + x, duration: (n) => n + 's', followRestart: (w) => followed.push(w),
    cards: { upgrade: card('upgrade'), os: card('os'), name: card('name'), relay: card('relay'), backup: card('backup'), restore: card('restore') } };
  const main = el('div', {});
  const stop = mt.maintPage(main, deps);
  await tick();
  const line = text(walk(main).find((n) => /\bmtline\b/.test(cls(n))));
  if (headsOf(main) !== 'Keeping it up to date:green | Reaching it from outside:blue | Backups:purple | The machine:orange') problems.push('the headings: ' + headsOf(main));
  if (line !== 'Everything is up to date. The panel can be reached from outside, through the relay. The relay is blocking one address.') problems.push('the line: ' + line);
  const rows = () => walk(main).filter((n) => /\bmtrow\b/.test(cls(n)));
  const byKey = (k) => rows().find((n) => n.attrs['data-key'] === k);
  const heads = walk(main).filter((n) => /\bhnhead3\b/.test(cls(n))).map((n) => walk(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).join(''));
  if (heads.join(',') !== 'Keeping it up to date,Reaching it from outside,Backups,The machine') problems.push('groups: ' + heads.join(','));
  if (rows().map((n) => n.attrs['data-key']).join(',') !== 'panel,debian,name,relay,kept,backup,restore,restart') problems.push('rows: ' + rows().map((n) => n.attrs['data-key']).join(','));
  const want = {
    panel: 'This panel|1.160.0|1.159.0 kept to go back to', debian: 'Debian|Installs its updates by itself, at 03:00|last run dt T: 2 packages',
    name: 'Its name|p.example|certificate until date N, renewed by itself', relay: 'Relay|Connected, through r|from outside on, everyone uses a second factor',
    kept: 'Kept out|1 address, until ', restart: 'Restart|The panel, or the whole machine|running for 3600s',
  };
  for (const [k, w] of Object.entries(want)) if (!text(byKey(k)).startsWith(w)) problems.push(k + ': ' + text(byKey(k)));
  if (/\bamber\b/.test(cls(byKey('panel'))) || !/\bamber\b/.test(cls(byKey('kept'))) || !walk(byKey('kept')).some((n) => /\bhndot\b/.test(cls(n)))) problems.push('amber where it wants a look only');
  // Each row's drawer holds its card.
  for (const [k, title] of [['panel', 'This panel'], ['debian', 'Debian'], ['name', 'Its name'], ['relay', 'Relay'], ['backup', 'Take a backup'], ['restore', 'Restore']]) {
    await press(byKey(k));
    const d = drawers[drawers.length - 1];
    if (d.title !== title || !walk(d).some((n) => n.className === 'fakecard')) problems.push('the drawer of ' + k + ': ' + d.title);
  }
  if (made.join(',') !== 'upgrade,os,name,relay,backup,restore') problems.push('cards made: ' + made.join(','));
  // Kept out: let through.
  await press(byKey('kept'));
  const dk = drawers[drawers.length - 1];
  if (dk.title !== 'Kept out at the relay' || !/203\.0\.113\.7/.test(text(dk))) problems.push('kept out: ' + text(dk));
  await press(walk(dk).find((n) => n.tagName === 'button' && n.textContent === 'Let it through'));
  await tick();
  if (posted.join() !== '/api/relay/unblock {"address":"203.0.113.7"}' || closed !== 1) problems.push('let through: ' + posted.join());
  // Refused: said.
  const refusing = { ...deps, api: async (p, o) => (o && o.method === 'POST' ? { ok: false, problem: 'the relay isn’t answering' } : apiF(p, o)) };
  const main2 = el('div', {});
  const stop2 = mt.maintPage(main2, refusing);
  await tick();
  await press(walk(main2).find((n) => n.attrs && n.attrs['data-key'] === 'kept'));
  const dk2 = drawers[drawers.length - 1];
  await press(walk(dk2).find((n) => n.tagName === 'button' && n.textContent === 'Let it through'));
  if (!/Not let through: the relay isn’t answering/.test(text(dk2))) problems.push('refused: ' + text(dk2));
  stop2();
  // Restart: the panel at once; the machine asked twice.
  posted.length = 0;
  await press(byKey('restart'));
  const dr = drawers[drawers.length - 1];
  await press(walk(dr).find((n) => n.tagName === 'button' && n.textContent === 'Restart the panel'));
  if (posted.join() !== '/api/upgrade/restart {}' || followed.join() !== 'the panel') problems.push('the panel: ' + posted.join() + ' ' + followed.join());
  posted.length = 0;
  await press(byKey('restart'));
  const dm = drawers[drawers.length - 1];
  const mb = walk(dm).find((n) => n.tagName === 'button' && n.textContent === 'Restart the machine');
  if (!/\bdanger\b/.test(cls(mb))) problems.push('the machine isn’t a danger button');
  await press(mb);
  if (posted.length || mb.textContent !== 'Yes, restart the machine' || !/Press again to restart/.test(text(dm))) problems.push('the machine at once: ' + posted.join());
  await press(mb);
  if (posted.join() !== '/api/os/restart {}' || followed.join() !== 'the panel,the machine') problems.push('the machine: ' + posted.join());
  // Wanting a look: amber rows, no kept-out row without any.
  st = { ...st, up: { version: '1.160.0', installed: '1.160.0', staged: { version: '1.161.0' } }, relay: { ...st.relay, blocked: [] } };
  const main3 = el('div', {});
  const stop3 = mt.maintPage(main3, deps);
  await tick();
  const r3 = walk(main3).filter((n) => /\bmtrow\b/.test(cls(n)));
  if (r3.some((n) => n.attrs['data-key'] === 'kept') || !/\bamber\b/.test(cls(r3[0])) || !/1\.161\.0 is ready to install/.test(text(main3))) problems.push('wanting a look: ' + text(main3).slice(0, 300));
  stop3();
  // Not an administrator.
  const main4 = el('div', {});
  mt.maintPage(main4, { ...deps, can: () => false });
  if (walk(main4).some((n) => /\bmtrow\b/.test(cls(n))) || !/for its administrators/.test(text(main4))) problems.push('not an administrator');
  stop();
  if (problems.length) {
    console.error('  FAIL Maintenance: ' + problems.join('; '));
    failed++;
  } else {
    console.log('  ok   Maintenance: the sentence, rows that say how each thing is, drawers with the cards, kept out let through, restarts');
  }
} catch (err) {
  console.error(`  FAIL Maintenance can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* STATUS, NEW LOOK (1.165.0; decisions 279-281): the sentence; what needs a
 * look; the storage with a disk gone read-only or counting errors; memory
 * and the processor; the busiest five and the rest in a drawer; every
 * check; the containers in a drawer; the machine, its name in a drawer. */
try {
  const sp = await import('../web/status.js');
  const problems = [];
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const shown = (root) => {
    const out = [];
    (function w(n) { if (!n || n.hidden) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const text = (n) => shown(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join('|');
  const press = async (n, what) => {
    if (!n) { problems.push('nothing to press: ' + what); return; }
    if (typeof n.onclick === 'function') await n.onclick({ target: n });
    for (const f of (n._on && n._on.click) || []) await f({ target: n });
  };
  const tick = () => new Promise((r) => setTimeout(r, 15));
  const part = (root, c) => walk(root).find((n) => new RegExp('\\b' + c + '\\b').test(cls(n)));
  const bytes = (n) => n + 'B';
  const dur = (n) => n + 's';

  // The words.
  const bad = { id: 'disk:/', ok: false, level: 'bad', title: 'The router\u2019s storage has gone read-only', sub: 'S', figure: 'F' };
  const warn = { id: 'heat', ok: false, level: 'warn', title: 'The router is running hot', figure: '80 \u00b0C' };
  const fine = { id: 'dns', ok: true, figure: '4 ms' };
  if (sp.problemsOf([warn, fine, bad, { ok: false }]).map((c) => c.id).join() !== 'disk:/,heat' || sp.problemsOf(null).length) problems.push('problems');
  const sys = { host: { uptime_sec: 99, ncpu: 4 }, memory: { used_pct: 23.4 }, sensors: { celsius: 41.6 }, disks: [{ mount_point: '/srv', used_pct: 70 }, { mount_point: '/', used_pct: 51.2 }] };
  for (const [got, want] of [
    [sp.statusSentence(null, null, dur), 'Reading the machine\u2026'],
    [sp.statusSentence(sys, [fine], dur), 'Everything is fine: 42 \u00b0C, memory 23% used, storage 51% full. Up for 99s.'],
    [sp.statusSentence({ host: {} }, [], dur), 'Everything is fine.'],
    [sp.statusSentence({ host: {}, disks: [{ mount_point: '/srv', used_pct: 1 }] }, [], dur), 'Everything is fine.'],
    [sp.statusSentence(sys, [warn], dur), 'The router is running hot.'],
    [sp.statusSentence(sys, [warn, bad], dur), 'The router\u2019s storage has gone read-only. One more thing needs a look.'],
    [sp.statusSentence(null, [warn, bad, { ...warn }], dur), 'The router\u2019s storage has gone read-only. 2 more things need a look.'],
  ]) if (got !== want) problems.push('sentence: ' + got);
  const dw = (d) => { const w = sp.diskWords(d, bytes); return [w.name, w.value, w.hint, w.pct, w.amber ? 'amber' : ''].join('/'); };
  for (const [got, want] of [
    [dw({ mount_point: '/', used_pct: 51.4, avail_bytes: 9 }), '//51% full \u00b7 9B free//51.4/'],
    [dw({ filesystem: '/dev/x', used_pct: 90, avail_bytes: 1, read_only: true, errors: 7 }), '/dev/x/90% full \u00b7 1B free/read-only, nothing can be saved on it \u00b7 7 errors counted on it/90/amber'],
    [dw({ used_pct: 89, avail_bytes: 1, errors: 1 }), 'disk/89% full \u00b7 1B free/1 error counted on it/89/amber'],
    [dw({ mount_point: '/m', used_pct: 89.9, avail_bytes: 2 }), '/m/90% full \u00b7 2B free//89.9/'],
    [dw({ mount_point: '/f', used_pct: 90, avail_bytes: 2 }), '/f/90% full \u00b7 2B free//90/amber'],
    [dw({ mount_point: '/m', avail_bytes: 2 }), '/m/0% full \u00b7 2B free//0/'],
  ]) if (got !== want) problems.push('disk: ' + got);
  const gw = (g) => { const w = sp.groupWords(g, bytes); return [w.name, w.value, w.hint].join('/'); };
  if (gw({ name: 'Jellyfin', cpu: 12.34, mem: 5, unit: 'jf.service', count: 14 }) !== 'Jellyfin/12.3% \u00b7 5B/jf.service \u00b7 14 processes'
    || gw({ name: 'x', mem: 1, count: 1 }) !== 'x/0.0% \u00b7 1B/1 process') problems.push('group: ' + gw({ name: 'x', mem: 1, count: 1 }));
  const cw = (g) => { const w = sp.containersWords(g); return w.text + (w.amber ? '/amber' : ''); };
  for (const [got, want] of [
    [cw(null), 'Reading\u2026'], [cw({ unavailable: 'x' }), 'They can’t be read/amber'], [cw({ containers: [] }), 'None yet'], [cw({}), 'None yet'],
    [cw({ containers: [{ state: 'running' }, { state: 'running' }, { state: 'exited' }] }), '2 running, 1 stopped'],
    [cw({ containers: [{ state: 'running' }] }), '1 running'], [cw({ containers: [{ state: 'exited' }] }), 'None running, 1 stopped'],
  ]) if (got !== want) problems.push('containers: ' + got);
  if (sp.pct(51.5) !== '52%' || sp.pct(undefined) !== '0%') problems.push('pct');

  // Driven.
  const groups = Array.from({ length: 7 }, (_, i) => ({ name: 'app' + i, cpu: 7 - i, mem: 100 * (7 - i), unit: 'a' + i + '.service', count: 1,
    procs: [{ command: '/bin/app' + i, pid: 100 + i, user: 'root', cpu: 7 - i, mem: 100 * (7 - i) }] }));
  let over = { host: { hostname: 'panel', os: 'Debian', release: '12', machine: 'aarch64', model: 'Pi 4', ncpu: 4, uptime_sec: 99 },
    memory: { used_pct: 23, used_bytes: 9, total_bytes: 40 }, swap: { total_bytes: 0 }, load: [0.31, 0.2, 0.1], sensors: { celsius: 41 },
    disks: [{ mount_point: '/', used_pct: 51, avail_bytes: 13, read_only: true, errors: 7 }, { mount_point: '/srv', used_pct: 80, avail_bytes: 80 }],
    hardware: { memory: { total_bytes: 40, kind: 'LPDDR4' }, storage: [{ name: 'mmcblk0', kind: 'SD card', size_bytes: 32, model: 'SC32G', system: true }],
      ports: [{ name: 'eth0', kind: 'Ethernet', bus: 'built in', up: true, speed_mbps: 1000, supported: [10, 100, 1000], driver: 'bcmgenet' }, { name: 'eth1', kind: 'Ethernet', up: false }] } };
  let checks = { checks: [bad, { ...fine, area: 'internet', name: 'DNS' }, { id: 'heat', area: 'machine', name: 'Temperature', ok: true, figure: '41 \u00b0C' },
    { ...bad, area: 'machine', name: 'Storage /' }] };
  let boxes = { containers: [{ state: 'running' }, { state: 'exited' }] };
  let down = false;
  let checksFail = false;
  let refuseRename = false;
  const asked = [];
  const posted = [];
  const drawers = [];
  let mounted = 0;
  let unmounted = 0;
  let admin = true;
  let containersOn = true;
  const deps = { title: (text, icon, hue) => el('h3', { class: 'hnhead3 khead k-' + hue }, el('span', { text })),
    el, clear, can: (p) => p === 'panel.admin' && admin, bytes, duration: dur,
    api: async (path, opts) => {
      if (opts && opts.method === 'POST' && refuseRename) return { ok: false, problem: 'That name is taken.' };
      if (opts && opts.method === 'POST') { posted.push(path + ' ' + JSON.stringify(opts.body)); return { ok: true, name: opts.body.name, zone: opts.body.zone }; }
      asked.push(path);
      if (path === '/api/m/sys/overview') { if (down) throw new Error('no answer'); return JSON.parse(JSON.stringify(over)); }
      if (path === '/api/m/sys/processes') return { groups, processors: 4 };
      if (path === '/api/checks') { if (checksFail) throw new Error('no'); return JSON.parse(JSON.stringify(checks)); }
      if (path === '/api/m/containers/overview') return JSON.parse(JSON.stringify(boxes));
      if (path === '/api/timezone') return { zone: 'Europe/Amsterdam', utc: false, offset_sec: 7200, now: 1792641600 };
      return null;
    },
    openDrawer: (title, fill) => { const b = makeNode('div'); b.title = title; const t = fill(b); drawers.push({ title, body: b, teardown: t }); },
    busyButton: (label, run, opts) => { const b = el('button', { type: 'button', class: 'btn ' + ((opts && opts.class) || ''), text: label }); b.onclick = () => run(); return b; },
    containersOn: () => containersOn,
    mountInto: async (body) => { mounted++; body.append(el('p', { text: 'the containers page' })); return () => { unmounted++; }; },
  };
  const looks = [];
  const realInterval = globalThis.setInterval;
  globalThis.setInterval = (fn) => { looks.push(fn); return 0; };
  const main = el('div', {});
  let stop;
  try { stop = sp.statusPage(main, deps); } finally { globalThis.setInterval = realInterval; }
  await tick(); await tick();
  const look = async () => { await looks[0](); await tick(); };
  const sec = (c) => text(part(main, c));
  if (sec('stline') !== 'The router\u2019s storage has gone read-only. One more thing needs a look.') problems.push('the line: ' + sec('stline'));
  if (headsOf(main) !== 'Needs a look:amber | Storage:green | Memory and processor:teal | What is using it:indigo | The checks:blue | Internet outages:amber | Containers:violet | The machine:orange') problems.push('the headings: ' + headsOf(main));
  if (!part(main, 'stoutages').hidden) problems.push('the outages shown without net.access');
  if (sec('stlooks') !== 'Needs a look|The router\u2019s storage has gone read-only|S|The router\u2019s storage has gone read-only|S'
    || !/\bbad\b/.test(cls(walk(part(main, 'stlooks')).find((n) => /\bstlook\b/.test(cls(n)))))) problems.push('needs a look: ' + sec('stlooks'));
  if (sec('ststorage') !== 'Storage|/|51% full \u00b7 13B free|read-only, nothing can be saved on it \u00b7 7 errors counted on it|/srv|80% full \u00b7 80B free'
    || !/\bamber\b/.test(cls(walk(part(main, 'ststorage')).filter((n) => /\bslrow\b/.test(cls(n)))[0]))
    || /\bamber\b/.test(cls(walk(part(main, 'ststorage')).filter((n) => /\bslrow\b/.test(cls(n)))[1]))) problems.push('storage: ' + sec('ststorage'));
  const meters = walk(part(main, 'ststorage')).filter((n) => /\bmeterfill\b/.test(cls(n)));
  if (meters.length !== 2 || meters[0].style.width !== '51%' || /warm|hot/.test(cls(meters[0])) || !/\bwarm\b/.test(cls(meters[1]))) problems.push('the bars: ' + meters.map((m) => m.style.width + cls(m)));
  if (sec('stvitals') !== 'Memory and processor|Memory|23% \u00b7 9B of 40B|Processor|load 0.31 on 4 cores \u00b7 41 \u00b0C|over 1, 5 and 15 minutes: 0.31, 0.20, 0.10') problems.push('vitals: ' + sec('stvitals'));
  if (sec('stusing') !== 'What is using it|app0|7.0% \u00b7 700B|a0.service \u00b7 1 process|app1|6.0% \u00b7 600B|a1.service \u00b7 1 process|app2|5.0% \u00b7 500B|a2.service \u00b7 1 process'
    + '|app3|4.0% \u00b7 400B|a3.service \u00b7 1 process|app4|3.0% \u00b7 300B|a4.service \u00b7 1 process|Show all|\u203a') problems.push('using: ' + sec('stusing'));
  if (sec('stchecks') !== 'The checks|The internet|DNS|4 ms|The machine|Temperature|41 \u00b0C|Storage /|The router\u2019s storage has gone read-only \u00b7 F') problems.push('checks: ' + sec('stchecks'));
  const checkRows = walk(part(main, 'stchecks')).filter((n) => /\bslrow\b/.test(cls(n)));
  if (checkRows.map((n) => (/\bamber\b/.test(cls(n)) ? 'a' : '-')).join('') !== '--a') problems.push('the checks, amber: ' + checkRows.map(cls));
  if (sec('stcontainers') !== 'Containers|1 running, 1 stopped|What Apps runs in Podman, and anything else Podman is running|\u203a') problems.push('containers: ' + sec('stcontainers'));
  if (sec('stmachine') !== 'The machine|Name|panel|\u203a|Time zone|Europe/Amsterdam|06:00 there now \u00b7 pause schedules and daily internet time run on it|\u203a|Model|Pi 4|System|Debian 12|Memory|40B \u00b7 LPDDR4|SD card|32B \u00b7 SC32G \u00b7 the system is on it|eth0|Ethernet (built in) \u00b7 1 Gb/s now \u00b7 supports 10 Mb/s, 100 Mb/s, 1 Gb/s \u00b7 bcmgenet|eth1|Ethernet \u00b7 not connected')
    problems.push('machine: ' + sec('stmachine'));
  if (walk(main).some((n) => n.tagName === 'a' && /\/old$/.test(n.attrs.href || ''))) problems.push('an old page offered');
  // The drawers.
  await press(part(main, 'stall'), 'Show all');
  let d = drawers[drawers.length - 1];
  if (!d || d.title !== 'What is using it' || !/share of all 4 cores/.test(text(d.body)) || !text(d.body).includes('app6 \u00b7 1.0% \u00b7 100B|a6.service \u00b7 1 process|/bin/app6 \u00b7 pid 106 \u00b7 root \u00b7 1.0% \u00b7 100B'))
    problems.push('all: ' + (d && text(d.body)));
  await press(part(main, 'stcont'), 'containers');
  await tick();
  d = drawers[drawers.length - 1];
  if (!d || d.title !== 'Containers' || mounted !== 1 || !/the containers page/.test(text(d.body))) problems.push('the containers drawer');
  else {
    d.teardown();
    await tick();
    if (unmounted !== 1) problems.push('the containers page left mounted');
  }
  // A rename refused: said in the drawer.
  refuseRename = true;
  await press(part(main, 'stname'), 'name');
  d = drawers[drawers.length - 1];
  await press(walk(d.body).find((n) => n.tagName === 'button' && n.textContent === 'Rename and restart the panel'), 'rename');
  if (!/That name is taken\./.test(text(d.body)) || /Renamed/.test(text(d.body))) problems.push('a refused rename: ' + text(d.body));
  refuseRename = false;
  await press(part(main, 'stname'), 'name');
  d = drawers[drawers.length - 1];
  if (!d || d.title !== 'The device\u2019s name') problems.push('the name drawer');
  else {
    const input = walk(d.body).find((n) => n.tagName === 'input');
    input.value = ' Attic ';
    await press(walk(d.body).find((n) => n.tagName === 'button' && n.textContent === 'Rename and restart the panel'), 'rename');
    if (posted[0] !== '/api/hostname {"name":"attic"}' || !/Renamed to attic\./.test(text(d.body))) problems.push('renamed: ' + posted.join() + ' ' + text(d.body));
  }
  // A look keeps the machine's rows, and draws what changed elsewhere.
  const name0 = part(main, 'stname');
  over.disks[0] = { mount_point: '/', used_pct: 52, avail_bytes: 12 };
  checks = { checks: [{ ...fine, area: 'internet', name: 'DNS' }] };
  await look();
  await look();
  if (part(main, 'stname') !== name0) problems.push('a look made the machine again');
  if (!part(main, 'stlooks').hidden || sec('stline') !== 'Everything is fine: 41 \u00b0C, memory 23% used, storage 52% full. Up for 99s.') problems.push('all well again: ' + sec('stline'));
  // Containers and the checks are asked every other look.
  const n0 = asked.filter((p) => p === '/api/checks').length;
  const contNow = [];
  await look();
  const n1 = asked.filter((p) => p === '/api/checks').length;
  contNow.push(sec('stcontainers'));
  await look();
  const n2 = asked.filter((p) => p === '/api/checks').length;
  contNow.push(sec('stcontainers'));
  if (contNow.some((t) => !t.includes('1 running, 1 stopped'))) problems.push('containers between askings: ' + contNow.join(' / '));
  if (n1 - n0 + (n2 - n1) !== 1) problems.push('the checks asked ' + [n0, n1, n2]);
  if (sec('stcontainers') !== 'Containers|1 running, 1 stopped|What Apps runs in Podman, and anything else Podman is running|\u203a') problems.push('containers, a look later: ' + sec('stcontainers'));
  // The checks failing to be asked: what was known stays. The containers not readable: amber.
  checksFail = true;
  boxes = { unavailable: 'podman isn’t answering' };
  await look();
  await look();
  checksFail = false;
  if (!sec('stchecks').includes('DNS|4 ms')) problems.push('the checks lost on a failed asking: ' + sec('stchecks'));
  if (!walk(part(main, 'stcontainers')).some((n) => /\bslname amber\b/.test(cls(n)) && n.textContent === 'They can’t be read')) problems.push('containers unreadable: ' + sec('stcontainers'));
  // The machine not answering: said; what was read stays.
  down = true;
  await look();
  if (!/The machine isn’t answering: no answer/.test(text(main)) || !/storage 52% full/.test(sec('stline'))) problems.push('down: ' + text(main).slice(0, 200));
  down = false;
  await look();
  if (/not answering/.test(text(main))) problems.push('the problem stays');
  // Fewer than six: no Show all. Swap. No checks yet. A machine renamed draws its row again.
  groups.length = 3;
  over.swap = { total_bytes: 50, used_bytes: 5, used_pct: 10 };
  over.host.hostname = 'attic';
  checks = { checks: [] };
  await look();
  await look();
  if (part(main, 'stall') && !part(main, 'stall').hidden && sec('stusing').includes('Show all')) problems.push('Show all with three');
  if (!sec('stvitals').includes('Swap|10% \u00b7 5B of 50B')) problems.push('swap: ' + sec('stvitals'));
  if (sec('stchecks') !== 'The checks|Not checked yet. panel checks every half minute.') problems.push('no checks: ' + sec('stchecks'));
  if (!sec('stmachine').includes('Name|attic')) problems.push('renamed, not drawn: ' + sec('stmachine'));
  // The time zone (1.195.0): a row beside the name, its drawer setting it.
  if (!/Time zone\|Europe\/Amsterdam\|\d\d:\d\d there now/.test(sec('stmachine'))) problems.push('the time zone row: ' + sec('stmachine'));
  posted.length = 0;
  await press(part(main, 'stzone'), 'the time zone row');
  {
    const d = drawers[drawers.length - 1];
    if (!d || d.title !== 'The time zone') problems.push('the time zone drawer: ' + (d && d.title));
    else {
      await press(walk(d.body).find((n) => n.tagName === 'button' && /Set and restart/.test(n.textContent || '')), 'set');
      if (posted[0] !== '/api/timezone {"zone":"Europe/Amsterdam"}') problems.push('set: ' + posted.join('; '));
      if (!/in Europe\/Amsterdam now/.test(text(d.body))) problems.push('said: ' + text(d.body));
    }
  }
  // Without Containers; not an administrator.
  containersOn = false;
  admin = false;
  await look();
  await look();
  if (!part(main, 'stcontainers').hidden) problems.push('containers without the module');
  asked.length = 0;
  await look();
  await look();
  if (asked.includes('/api/m/containers/overview')) problems.push('containers asked without the module');
  // One core; no disks.
  over.host.ncpu = 1;
  over.disks = [];
  await look();
  if (!sec('stvitals').includes('load 0.31 on 1 core \u00b7')) problems.push('one core: ' + sec('stvitals'));
  if (sec('ststorage') !== 'Storage|Not reporting.') problems.push('no disks: ' + sec('ststorage'));
  if (part(main, 'stname') || !sec('stmachine').includes('Name|attic')) problems.push('the name for who may not change it');
  stop();
  // Nothing read yet: no sections that would say nothing.
  const main2 = el('div', {});
  globalThis.setInterval = () => 0;
  let stop2;
  try { stop2 = sp.statusPage(main2, { ...deps, api: () => new Promise(() => {}) }); } finally { globalThis.setInterval = realInterval; }
  if (text(part(main2, 'stline')) !== 'Reading the machine\u2026' || !part(main2, 'ststorage').hidden || !part(main2, 'stvitals').hidden || !part(main2, 'stmachine').hidden
    || !part(main2, 'stchecks').hidden || !part(main2, 'stlooks').hidden) problems.push('nothing read: ' + text(main2));
  stop2();
  /* The internet's outages (1.190.0): asked only by who may see the network; the one going on
   * in amber, each listed with its length and side, and the file for the provider. */
  if (!part(main2, 'stoutages').hidden) problems.push('outages shown to who may not see the network');
  const outAsked = [];
  const outDeps = { ...deps, can: (p) => p === 'net.access', dateTime: (d) => 'T' + d.getTime() / 1000,
    api: async (path) => {
      outAsked.push(path);
      if (path === '/api/outages') {
        return { days: 30, watching: true, ongoing: { start: 300, length: '2 minutes', cause: 'your modem didn’t answer either' },
          outages: [{ start: 100, end: 220, length: '2 minutes', cause: 'your modem answered; the line beyond it didn’t', cut: false }] };
      }
      return deps.api(path);
    } };
  const main3 = el('div', {});
  let stop3;
  globalThis.setInterval = () => 0;
  try { stop3 = sp.statusPage(main3, outDeps); } finally { globalThis.setInterval = realInterval; }
  await tick(); await tick();
  const outSec = part(main3, 'stoutages');
  const outText = text(outSec);
  const link = walk(outSec).find((n) => n.tagName === 'a');
  if (!outAsked.includes('/api/outages') || outSec.hidden || !/Now\|The internet is down\|since T300 \u00b7 2 minutes \u00b7 your modem didn’t answer either/.test(outText)
    || !/T100\|Down for 2 minutes\|your modem answered; the line beyond it didn’t/.test(outText)
    || !link || link.attrs.href !== '/api/outages.csv' || !/\bamber\b/.test(cls(walk(outSec).find((n) => /\bslrow\b/.test(cls(n)))))) {
    problems.push('the outages: ' + outText + ' ' + JSON.stringify(link && link.attrs));
  }
  stop3();

  if (problems.length) {
    console.error('  FAIL Status, new look: ' + problems.join('; '));
    failed++;
  } else {
    console.log('  ok   Status, new look: the sentence, what needs a look, a disk read-only or with errors, the busiest, the checks, containers, the machine');
  }
} catch (err) {
  console.error(`  FAIL Status, new look, can’t be driven: ${err.stack || err.message}`);
  failed++;
}


/* PLEX ON THE APPS PAGE (1.128.0): not yet linked, its row says so and
 * its drawer says its ports stay shut and offers the link; the link's
 * drawer refuses what is not a claim code without asking, and sends one
 * that is; linked, it answers at its web page under /web, and the link is
 * not offered. On the page as it is (1.176.0: the old one went). */
try {
  const bundle = await import('../modules/apps-linux/ui/index.js');
  const shown = (root) => {
    const out = [];
    (function w(n) { if (!n || n.hidden) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const texts = (n) => shown(n).map((k) => k.textContent).join(' | ');
  const buttons = (n) => shown(n).filter((k) => k.tagName === 'button');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({});
    for (const fn of (b._on && b._on.click) || []) await fn({});
  };
  const plex = (setUp) => ({ id: 'plex', name: 'Plex', version: '1.43.4', category: 'media', summary: 'Films for Plex apps',
    about: 'About Plex', user: 'panel-plex', web_port: 32400, web_path: '/web', first_run: true, addon: 'plex',
    ports: [{ name: 'web', proto: 'tcp', port: 32400, scope: 'local', web: true }],
    folders: [{ id: 'media', label: 'Your films', default: '/srv/media', at: '/media' }],
    defaults: { media: '/srv/media' }, offered: true, installed: true, installed_version: '1.43.4', update: false,
    folders_now: { media: '/srv/media' }, on: true, unit: 'active', answering: true, set_up: setUp,
    addon_state: { set_up: setUp, answering: true } });
  let drawer = null;
  const asked = [];
  const mountWith = async (app) => {
    const root = el('div', {});
    const c = ctx(root);
    c.api = async (path, opts) => {
      asked.push(((opts && opts.method) || 'GET') + ' ' + path + ' ' + JSON.stringify((opts && opts.body) || ''));
      if (String(path) === '/catalogue') return { arch: 'amd64', can_manage: true, can_control: true, apps: [app], disks: [] };
      if (String(path) === '/sessions') return { connected: false, sessions: [] };
      return { ok: true };
    };
    c.drawer = { open: (title, build) => { drawer = { title, body: el('div', {}) }; build(drawer.body); }, close: () => { drawer = null; } };
    const stop = await bundle.default(c);
    await new Promise((r) => setTimeout(r, 30));
    // Plex's row opens its drawer, where what is said about it is.
    const row = shown(root).find((n) => /\baprow\b/.test(String(n.attrs.class || '')) && /(^| )Plex \| /.test(texts(n)));
    if (!row) throw new Error('no row for Plex: ' + texts(root));
    await press(row);
    if (!drawer || drawer.title !== 'Plex') throw new Error('Plex\u2019s row opens ' + (drawer && drawer.title));
    return { root, row, stop, body: drawer.body };
  };
  const problems = [];
  let pg = await mountWith(plex(false));
  if (!/Plex \| Running, not linked to a Plex account yet/.test(texts(pg.row))) problems.push('unlinked not said on its row: ' + texts(pg.row));
  if (!/Not linked to a Plex account yet\. Until it is, its ports stay shut\./.test(texts(pg.body))) problems.push('unlinked not said: ' + texts(pg.body).slice(0, 300));
  const link = buttons(pg.body).find((b) => b.textContent === 'Link to your Plex account');
  if (!link) problems.push('no link offered');
  else {
    await press(link);
    if (!drawer || drawer.title !== 'Link Plex to your Plex account') problems.push('the drawer: ' + (drawer && drawer.title));
    const input = shown(drawer.body).find((n) => n.tagName === 'input');
    const go = buttons(drawer.body).find((b) => b.textContent === 'Link it');
    input.value = 'hello';
    asked.length = 0;
    await press(go);
    if (asked.some((a) => a.startsWith('POST /plex/claim'))) problems.push('a code that isn’t one was sent');
    if (!/starts with "claim-"/.test(texts(drawer.body))) problems.push('a wrong code not said');
    input.value = ' claim-AbCdEf123456 ';
    await press(go);
    if (!asked.includes('POST /plex/claim {"code":"claim-AbCdEf123456"}')) problems.push('sent: ' + asked.join('; '));
  }
  if (typeof pg.stop === 'function') pg.stop();
  pg = await mountWith(plex(true));
  if (!/Answering at http:\/\/[^ ]*:32400\/web on your local networks/.test(texts(pg.body))) problems.push('its web page: ' + texts(pg.body).slice(0, 300));
  if (buttons(pg.body).some((b) => b.textContent === 'Link to your Plex account')) problems.push('the link offered once linked');
  if (typeof pg.stop === 'function') pg.stop();
  // Linked once, and Plex says it is not any more (1.137.0): said, and the link offered again.
  const again = plex(true);
  again.addon_state = { ...again.addon_state, unclaimed: true };
  pg = await mountWith(again);
  if (!/Plex \| Running, not linked to a Plex account any more/.test(texts(pg.row))) problems.push('no longer linked not said on its row: ' + texts(pg.row));
  if (!/Plex says it isn’t linked to a Plex account any more/.test(texts(pg.body))) problems.push('no longer linked not said: ' + texts(pg.body).slice(0, 300));
  if (!buttons(pg.body).some((b) => b.textContent === 'Link to your Plex account')) problems.push('the link not offered again');
  if (typeof pg.stop === 'function') pg.stop();
  if (problems.length) {
    console.error(`  FAIL Plex on the Apps page: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   Plex on the Apps page: its row and drawer say it isn’t linked, a claim code checked before it is sent, then answering under /web');
  }
} catch (err) {
  console.error(`  FAIL Plex on the Apps page can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* The home's domain in the DHCP and DNS settings (1.138.0, decision 197):
 * home.arpa where the model has none, what it has otherwise, and what is
 * typed -- empty for none -- sent; on both pages' copies of the editor. */
for (const mod of ['dns-linux', 'dhcp-linux']) {
  try {
    const { openSettingsEditor } = await import(`../modules/${mod}/ui/settings.js`);
    const problems = [];
    const walkAll = (n) => [n, ...((n && n.children) || []).flatMap(walkAll)];
    const run = async (model, typed) => {
      const c = ctx(el('div', {}));
      let body = null;
      let sent = null;
      c.drawer = { open: (title, build) => { body = el('div', {}); body.append = function (...k) { for (const x of k) if (x) this.children.push(x); }; build(body); }, close: () => {} };
      openSettingsEditor(c, { model, onApply: async (next) => { sent = next; } });
      const fieldNode = walkAll(body).find((n) => /\bfwfield\b/.test(String(n.className || '')) &&
        (n.children || []).some((k) => k.textContent === 'Home domain'));
      const input = fieldNode && fieldNode.children.find((k) => k.tagName === 'input');
      const shown = input ? input.value : undefined;
      if (input && typed !== undefined) input.value = typed;
      const go = walkAll(body).find((n) => n.tagName === 'button' && n.textContent === 'Check and apply');
      if (go) await go.onclick();
      return { shown, sent };
    };
    const base = { interface: 'eth1', dhcp_from: '192.168.50.100', dhcp_to: '192.168.50.200', lease_hours: 12 };
    let r = await run(base);
    if (r.shown !== 'home.arpa' || !r.sent || r.sent.domain !== 'home.arpa') problems.push('none in the model: shown ' + r.shown + ', sent ' + (r.sent && r.sent.domain));
    r = await run({ ...base, domain: 'lan' });
    if (r.shown !== 'lan') problems.push('lan shown as ' + r.shown);
    r = await run({ ...base, domain: 'lan' }, '  ');
    if (!r.sent || r.sent.domain !== '') problems.push('emptied sent as ' + (r.sent && JSON.stringify(r.sent.domain)));
    r = await run(base, 'thuis.lan');
    if (!r.sent || r.sent.domain !== 'thuis.lan') problems.push('typed sent as ' + (r.sent && r.sent.domain));
    if (problems.length) {
      console.error(`  FAIL the home domain in ${mod}'s settings: ${problems.join('; ')}`);
      failed++;
    } else {
      console.log(`  ok   the home domain in ${mod}'s settings: home.arpa unless set, what is typed sent, empty for none`);
    }
  } catch (err) {
    console.error(`  FAIL the home domain in ${mod}'s settings can’t be driven: ${err.stack || err.message}`);
    failed++;
  }
}

/* INSTALLING FROM THE BROWSER (1.139.0, decisions 198-200): the band
 * while live, none otherwise; the disks, the one it runs from not offered;
 * Erase only once the model is typed (any case or spacing); what is sent;
 * the job's line while it runs; once done, the stick out and Restart. */
{
  const app = await import('../web/app.js');
  const problems = [];
  const walkAll = (n) => [n, ...((n && n.children) || []).flatMap(walkAll)];
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const texts = (n) => walkAll(n).map((k) => k.textContent || '').join(' | ');
  const press = async (b) => {
    if (!b) return;
    if (typeof b.onclick === 'function') await b.onclick({ target: b });
    for (const fn of (b._on && b._on.click) || []) await fn({ target: b });
  };
  const tick = () => new Promise((r) => setTimeout(r, 30));
  const saved = globalThis.fetch;
  const posted = [];
  const disks = [
    { name: 'nvme0n1', path: '/dev/nvme0n1', model: 'Samsung SSD 980', size: '466GB', partitions: 3, confirm: 'Samsung SSD 980', refused: '' },
    { name: 'sdb', path: '/dev/sdb', model: 'SanDisk Cruzer', size: '29GB', removable: true, partitions: 2, confirm: 'SanDisk Cruzer',
      refused: 'This machine is running from it.', running_from: true }];
  let machine = { live: true, marked: true, disks };
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    let body = {};
    if (method === 'POST') {
      posted.push(path + ' ' + ((init && init.body) || ''));
      body = String(path) === '/api/machine/install' ? { ok: true } : { ok: true, in_seconds: 5 };
    } else if (String(path) === '/api/machine') body = machine;
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  try {
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    // The band.
    let band = el('div', {});
    app.paintLiveBand(band, machine);
    if (band.hidden || !/running from the USB stick\. Nothing you change here is saved/.test(texts(band)) ||
      !walkAll(band).some((n) => n.tagName === 'a' && n.attrs && n.attrs.href === '#install')) problems.push('the band while live: ' + texts(band));
    app.paintLiveBand(band, { live: false });
    if (!band.hidden) problems.push('a band on an installed machine');
    app.paintLiveBand(band, { live: true, job: { state: 'done' } });
    if (!/Take the USB stick out, then restart/.test(texts(band))) problems.push('the band once installed: ' + texts(band));

    // The page: the disks.
    let main = el('div', {});
    app.installView(main);
    await tick();
    let t = texts(main);
    if (!/Samsung SSD 980 \| 466GB · \/dev\/nvme0n1 · 3 partitions/.test(t) || !/SanDisk Cruzer[^|]*\|[^|]*\| This machine is running from it\./.test(t)) {
      problems.push('the disks: ' + t);
    }
    const rows = walkAll(main).filter((n) => /\binstalldisk\b/.test(cls(n)));
    if (rows.length !== 2 || rows[1].attrs.disabled === undefined || rows[0].attrs.disabled !== undefined) problems.push('the stick offered');
    if (walkAll(main).some((n) => n.tagName === 'button' && /Erase/.test(n.textContent || ''))) problems.push('Erase before a disk is chosen');
    await press(rows[0]);
    await tick();
    t = texts(main);
    if (!/Installing onto Samsung SSD 980 \(\/dev\/nvme0n1, 466GB\)/.test(t) || !/erases everything on it, its 3 partitions too/.test(t) ||
      !/Type Samsung SSD 980 to confirm/.test(t)) problems.push('what installing does: ' + t);
    const input = walkAll(main).find((n) => /\binstalltype\b/.test(cls(n)));
    const go = walkAll(main).find((n) => n.tagName === 'button' && n.textContent === 'Erase it and install');
    if (!input || !go) problems.push('no field or no Erase');
    else {
      const type = (v) => { input.value = v; for (const fn of (input._on && input._on.input) || []) fn({}); };
      if (!go.disabled) problems.push('Erase before anything is typed');
      type('Samsung');
      if (!go.disabled) problems.push('Erase on a part of the model');
      type('  samsung   ssd 980 ');
      if (go.disabled) problems.push('Erase not offered on the model typed');
      machine = { ...machine, job: { module: 'machine', state: 'running',
        steps: [{ text: 'Installing onto Samsung SSD 980 (/dev/nvme0n1, 466GB)', state: 'running', detail: 'copying the system -- several minutes' }] } };
      await press(go);
      await tick();
      if (posted[0] !== '/api/machine/install {"disk":"nvme0n1","confirm":"  samsung   ssd 980 "}') problems.push('sent: ' + posted.join('; '));
      t = texts(main);
      if (!/copying the system -- several minutes/.test(t) || !/Don’t switch the machine off or take the USB stick out/.test(t)) {
        problems.push('the job while it runs: ' + t);
      }
    }
    // Done: the stick out, then Restart.
    machine = { ...machine, job: { ...machine.job, state: 'done', steps: [{ text: 'Installing onto Samsung SSD 980', state: 'done' }] } };
    main = el('div', {});
    app.installView(main);
    await tick();
    t = texts(main);
    if (!/Take the USB stick out, then restart/.test(t)) problems.push('once installed: ' + t);
    posted.length = 0;
    await press(walkAll(main).find((n) => n.tagName === 'button' && n.textContent === 'Restart'));
    await tick();
    if (posted[0] !== '/api/machine/restart {}' || !/Restarting\. In a minute or two it starts from the disk/.test(texts(main))) {
      problems.push('the restart: ' + posted.join('; ') + ' ' + texts(main));
    }
    // The stick not found among the disks: nothing offered.
    machine = { live: true, marked: false, disks };
    main = el('div', {});
    app.installView(main);
    await tick();
    if (walkAll(main).some((n) => /\binstalldisk\b/.test(cls(n))) || !/panelctl install/.test(texts(main))) problems.push('the stick not found: ' + texts(main));
  } catch (err) {
    problems.push(err.stack || err.message);
  } finally {
    app.stopFollowingRestart(); // the restart pressed above: not followed into later tests
    globalThis.fetch = saved;
  }
  if (problems.length) {
    console.error(`  FAIL installing from the browser: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   installing from the browser: the band while live, the stick not offered, Erase on the model typed, the job, then Restart');
  }
}

/* THE NAS PAGE'S SHARES, driven (1.116.0; decisions 100-106).
 *
 * A share says who may change it and who may read it; on exFAT, everyone
 * only reads. An account named on a share without a share password yet is
 * said. The drawer lists every account; what is sent is the disk's folder,
 * and only the accounts given access. Nothing can be shared with no disk.
 * On the page as it is (1.176.0: the old one went): a share is a row,
 * its drawer opened from it.
 */
try {
  const bundle = await import('../modules/nas-linux/ui/index.js');
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const shown = (root) => {
    const out = [];
    (function w(n) { if (!n || n.hidden) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const texts = (n) => shown(n).map((k) => k.textContent).join(' | ');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({});
    for (const fn of (b._on && b._on.click) || []) await fn({});
  };
  const state = (extra) => Object.assign({ can_manage: true, disks: [],
    mounts: [{ name: 'disk1', at: '/srv/disk1', fstype: 'btrfs', writable: true, mounted: true, apps: [], bytes: 100, free: 50 },
      { name: 'stick', at: '/srv/stick', fstype: 'exfat', writable: false, mounted: true, apps: [], bytes: 100, free: 50 }],
    shares: [{ name: 'Films', path: '/srv/disk1/media', access: { anna: 'write', ben: 'read' }, disk: 'disk1', mounted: true, writable: true },
      { name: 'Holiday', path: '/srv/stick/Holiday', access: { anna: 'write' }, disk: 'stick', mounted: true, writable: false }],
    accounts: [{ name: 'anna', share_password: true }, { name: 'ben', share_password: false }, { name: 'cleo', share_password: true }] }, extra);
  let drawer = null;
  const asked = [];
  const mountWith = async (payload) => {
    const root = el('div', {});
    const c = ctx(root);
    c.api = async (path, opts) => {
      asked.push(((opts && opts.method) || 'GET') + ' ' + path + ' ' + JSON.stringify((opts && opts.body) || ''));
      if (String(path) === '/state') return payload;
      return { ok: true };
    };
    c.drawer = {
      open: (title, build) => { drawer = { title, body: el('div', {}) }; build(drawer.body); },
      close: () => { drawer = null; },
    };
    const stop = await bundle.default(c);
    await new Promise((r) => setTimeout(r, 30));
    return { root, stop };
  };
  const problems = [];
  const { root, stop } = await mountWith(state({}));
  const t = texts(root);
  if (!/anna may change it; ben may read it/.test(t)) problems.push('who may do what isn’t said: ' + t);
  if (!/Holiday \| anna may read it/.test(t)) problems.push('an exFAT share reads as writable: ' + t);
  if (oldWays(root).length) problems.push('a way to the old page: ' + oldWays(root));
  if (!/ben has no share password yet/.test(t)) problems.push('an account without a share password isn’t said');
  const row = shown(root).find((n) => n.tagName === 'button' && /\bslrow\b/.test(String(n.className || (n.attrs && n.attrs.class) || ''))
    && walk(n).some((k) => k.textContent === 'Films'));
  if (!row) throw new Error('no row for Films');
  await press(row);
  if (!drawer || drawer.title !== 'Share Films') throw new Error('the share drawer didn’t open: ' + (drawer && drawer.title));
  const selects = walk(drawer.body).filter((n) => n.tagName === 'select');
  // One per account: anna, ben, cleo (the disk is chosen in the folder box since 1.215.0).
  if (selects.length !== 3) problems.push('the drawer lists ' + selects.length + ' accounts, not 3');
  else {
    selects[2].value = 'read';
    selects[1].value = ''; // ben: no access any more
    const save = walk(drawer.body).find((n) => n.tagName === 'button' && n.textContent === 'Save');
    await press(save);
    const sent = asked.find((a) => a.startsWith('POST /share '));
    if (!sent || !sent.includes('"path":"/srv/disk1/media"') || !sent.includes('"was":"Films"')
      || !sent.includes('"cleo":"read"') || !sent.includes('"anna":"write"') || sent.includes('"ben"')) {
      problems.push('what was sent: ' + sent);
    }
  }
  stop && stop();
  const none = await mountWith(state({ shares: [], mounts: [] }));
  const add = shown(none.root).find((n) => n.tagName === 'button' && n.textContent === 'Share a folder');
  if (!add || !add.disabled) problems.push('a folder can be shared with no disk mounted');
  if (!/You share a folder from a disk, so use one below first/.test(texts(none.root))) problems.push('with no disk, it doesn’t say to use one');
  none.stop && none.stop();
  // Samba missing on a panel upgraded with NAS on (1.116.1): said, and nothing shared.
  const nosamba = await mountWith(state({ missing: ['samba', 'wsdd2'] }));
  if (!/Shares need samba and wsdd2, which aren’t installed/.test(texts(nosamba.root))) problems.push('missing Samba isn’t said');
  const add2 = shown(nosamba.root).find((n) => n.tagName === 'button' && n.textContent === 'Share a folder');
  if (!add2 || !add2.disabled) problems.push('a folder can be shared without Samba');
  nosamba.stop && nosamba.stop();
  if (problems.length) {
    console.error(`  FAIL the NAS page's shares: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   a share says who may change and who may read it, and the drawer sends the folder and the accounts');
  }
} catch (err) {
  console.error(`  FAIL the NAS page's shares can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* CHOOSING A FOLDER TO SHARE, 1.215.0 (the "Panel: Share a folder" canvas).
 *
 * The share drawer lists the disks, then a disk's folders: a row chooses
 * one and fills in the name, its arrow opens it; a folder shared already
 * says so and is not chosen; the files are greyed behind a line; a new
 * folder is chosen by its name; the whole disk is chosen with a warning,
 * everyone reading it; a folder inside a share says who reaches it.
 */
try {
  const nasUI = await import('../modules/nas-linux/ui/index.js');
  const problems = [];
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const shown = (root) => { const out = []; (function w(n) { if (!n || n.hidden) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const texts = (n) => shown(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join(' | ');
  const press = async (b) => { if (b && typeof b.onclick === 'function') await b.onclick({ stopPropagation() {} }); };
  const tick = () => new Promise((r) => setTimeout(r, 10));

  // The words, without a page.
  for (const [d, want] of [[{ folders: 2, files: 1 }, '2 folders, 1 file'], [{}, 'Empty'], [{ folders: 1 }, '1 folder'],
    [{ folders: 600, files: 400 }, '1000+ things'], [{ unread: true }, 'couldn’t be looked into']]) {
    if (nasUI.folderCountWords(d) !== want) problems.push('counted: ' + nasUI.folderCountWords(d) + ', not ' + want);
  }
  const SH = [{ name: 'Media', path: '/srv/disk1/Media', access: { robin: 'write', partner: 'read' } },
    { name: 'Films', path: '/srv/disk1/Media/Films', access: { kids: 'read' } }];
  const NW = (p, m, was) => nasUI.choiceNotes(p, m, SH, was).map((n) => (n.amber ? '! ' : '') + n.text).join(' / ');
  const disk1 = { name: 'disk1', at: '/srv/disk1' };
  if (NW('/srv/disk1/Media/Series', disk1) !== 'Inside Media, which is shared. partner and robin can already open this folder through Media.') problems.push('inside: ' + NW('/srv/disk1/Media/Series', disk1));
  if (NW('/srv/disk1/Other', disk1) !== '') problems.push('a folder alone: ' + NW('/srv/disk1/Other', disk1));
  if (!/^! This shares the whole of disk1/.test(NW('/srv/disk1', disk1)) || /shared on their own, are/.test(NW('/srv/disk1', disk1))) problems.push('the whole disk: ' + NW('/srv/disk1', disk1));
  if (NW('/srv/disk1/Media', disk1, 'Media') !== 'Films, shared on its own, is inside it: whoever opens this share sees it too.') problems.push('holding one: ' + NW('/srv/disk1/Media', disk1, 'Media'));
  if (nasUI.sharedAs('/srv/disk1/Media', SH, '')?.name !== 'Media' || nasUI.sharedAs('/srv/disk1/Media', SH, 'Media') !== null) problems.push('sharedAs');
  for (const [typed, want] of [['  Kids ', 'Kids'], ['a/b', 'One folder'], ['.x', 'hidden'], ['', 'Type'], ['50%', 'can’t have']]) {
    const n = nasUI.newFolderName(typed);
    if ((n.name || n.problem || '').indexOf(want) < 0) problems.push('a new folder ' + JSON.stringify(typed) + ': ' + JSON.stringify(n));
  }

  // The drawer.
  const posted = [];
  const listing = {
    '': { ok: true, dirs: [{ name: 'Media', folders: 3, files: 1 }], files: [] },
    Media: { ok: true, dirs: [{ name: 'Films', folders: 214, files: 0 }, { name: 'Series', folders: 38, files: 0 }, { name: 'Downloads' }],
      files: [{ name: 'README.txt', bytes: 5 }, { name: 'out', link: true }], more_files: 3 },
    'Media/Series': { ok: true, dirs: [], files: [] },
  };
  const root = el('div', {});
  const c = ctx(root);
  c.api = async (path, opts) => {
    if (String(path) === '/state') {
      return { can_manage: true, disks: [], accounts: [{ name: 'robin', share_password: true }, { name: 'partner', share_password: true }],
        shares: [{ name: 'Films', path: '/srv/disk1/Media/Films', access: { robin: 'write' }, disk: 'disk1', mounted: true, writable: true }],
        mounts: [{ name: 'disk1', at: '/srv/disk1', fstype: 'btrfs', mounted: true, writable: true, bytes: 100, free: 60, apps: [], devices: [], targets: [] },
          { name: 'stick', at: '/srv/stick', fstype: 'exfat', mounted: true, writable: false, bytes: 10, free: 5, apps: [], devices: [], targets: [] }] };
    }
    if (String(path) === '/sessions') return { sessions: [] };
    posted.push(path + ' ' + JSON.stringify((opts && opts.body) || {}));
    if (String(path) === '/folders/browse') return listing[opts.body.path] || { ok: false, problem: 'no such folder' };
    return { ok: true };
  };
  let drawer = null;
  c.drawer = { open: (title, build) => { drawer = { title, body: el('div', {}) }; build(drawer.body); }, close: () => { drawer = null; } };
  const stop = await nasUI.default(c);
  await new Promise((r) => setTimeout(r, 30));
  const addBtn = walk(root).find((n) => n.tagName === 'button' && n.textContent === 'Share a folder');
  await press(addBtn);
  await tick();
  if (!drawer || drawer.title !== 'Share a folder') throw new Error('no drawer: ' + (drawer && drawer.title));
  const B = () => drawer.body;
  const pickOf = (title) => walk(B()).find((n) => /\bnsfpick\b/.test(cls(n)) && walk(n).some((k) => /\bslname\b/.test(cls(k)) && k.textContent === title));
  const openOf = (title) => walk(B()).find((n) => n.attrs && n.attrs['aria-label'] === 'Open ' + title);
  const trail = () => walk(B()).filter((n) => /\bnscrumb\b/.test(cls(n))).map((n) => n.textContent + (n.attrs['aria-current'] ? '*' : '')).join('/');
  // Two disks: the disks first, nothing asked yet.
  if (trail() !== 'Disks*') problems.push('the top: ' + trail());
  if (posted.some((p) => p.startsWith('/folders/browse'))) problems.push('asked before a disk was opened');
  if (!/stick \| exFAT \(Windows\)?|stick \| exFAT: read only over a share/.test(texts(B()))) problems.push('the exFAT disk: ' + texts(B()));
  await press(openOf('disk1'));
  await tick();
  if (!posted.includes('/folders/browse {"name":"disk1","path":""}') || trail() !== 'Disks/disk1*') problems.push('into disk1: ' + trail() + ' ' + posted.join('; '));
  await press(openOf('Media'));
  await tick();
  const t = texts(B());
  if (!t.includes('Films | 214 folders | shared as Films') || !t.includes('Series | 38 folders') || !t.includes('Downloads | Empty')) problems.push('Media: ' + t);
  if (!pickOf('Films') || !pickOf('Films').disabled) problems.push('Films, shared already, can be chosen');
  if (!t.includes('5 files here')) problems.push('the files’ line: ' + t);
  if (t.includes('README.txt')) problems.push('the files shown before asked for');
  await press(walk(B()).find((n) => /\bnsftoggle\b/.test(cls(n))));
  if (!texts(B()).includes('README.txt | 5') || !texts(B()).includes('out | link') || !texts(B()).includes('And 3 more')) problems.push('the files: ' + texts(B()));
  // Series chosen: marked, the name filled in, the path said; nothing about other shares.
  await press(pickOf('Series'));
  const nameIn = walk(B()).find((n) => n.tagName === 'input');
  if (nameIn.value !== 'Series') problems.push('the name: ' + nameIn.value);
  if (!walk(B()).some((n) => /\bnsfrow\b/.test(cls(n)) && /\bon\b/.test(cls(n)) && texts(n).includes('Series'))) problems.push('Series not marked');
  if (!texts(B()).includes('/srv/disk1/Media/Series')) problems.push('the path: ' + texts(B()));
  // A new folder: chosen by its name, made when shared.
  await press(walk(B()).find((n) => /\bnsfnew\b/.test(cls(n))));
  const newIn = walk(B()).find((n) => n.tagName === 'input' && n.attrs && n.attrs['aria-label'] === 'New folder in Media');
  newIn.value = 'Series';
  await press(walk(B()).find((n) => n.tagName === 'button' && n.textContent === 'Choose it'));
  if (!texts(B()).includes('Series is there already.')) problems.push('a name there already: ' + texts(B()));
  newIn.value = 'Kids films';
  await press(walk(B()).find((n) => n.tagName === 'button' && n.textContent === 'Choose it'));
  if (nameIn.value !== 'Kids films' || !texts(B()).includes('Kids films | made when you share it | new') || !texts(B()).includes(', a new folder')) problems.push('the new folder: ' + texts(B()));
  // Typed over, the name stays as typed.
  nameIn.value = 'Kids';
  for (const fn of (nameIn._on && nameIn._on.input) || []) fn({});
  nameIn.dataset.typed = '1';
  const sels = walk(B()).filter((n) => n.tagName === 'select');
  sels[0].value = 'write';
  await press(walk(B()).find((n) => n.tagName === 'button' && n.textContent === 'Share it'));
  const sent = posted.find((p) => p.startsWith('/share '));
  if (!sent || !sent.includes('"name":"Kids"') || !sent.includes('"path":"/srv/disk1/Media/Kids films"') || !sent.includes('"robin":"write"')) problems.push('sent: ' + sent);

  // The whole disk: warned, everyone reading.
  await press(addBtn);
  await tick();
  const sels2 = walk(B()).filter((n) => n.tagName === 'select');
  sels2[0].value = 'write';
  await press(pickOf('disk1'));
  if (sels2[0].value !== 'read') problems.push('the whole disk, to write from the start');
  if (!walk(B()).some((n) => /\bnswarn\b/.test(cls(n)) && /whole of disk1/.test(n.textContent))) problems.push('no warning for the whole disk: ' + texts(B()));
  if (walk(B()).find((n) => n.tagName === 'input').value !== 'disk1') problems.push('the whole disk’s name');

  // A share changed: its folder said, the box behind Change….
  c.drawer.close();
  const films = walk(root).find((n) => n.tagName === 'button' && /Films/.test(texts(n)) && /\bslrow\b/.test(cls(n)));
  await press(films);
  await tick();
  if (!drawer || drawer.title !== 'Share Films') problems.push('the share’s drawer: ' + (drawer && drawer.title));
  else {
    const box = walk(B()).find((n) => /\bnsfolders\b/.test(cls(n)));
    if (!box || !box.hidden || !texts(B()).includes('disk1 / Media / Films')) problems.push('the share’s folder: ' + texts(B()));
    await press(walk(B()).find((n) => n.tagName === 'button' && n.textContent === 'Change…'));
    await tick();
    if (box.hidden || !texts(B()).includes('Films | 214 folders')) problems.push('Change… opens the box at its folder: ' + texts(B()));
    if (pickOf('Films') && pickOf('Films').disabled) problems.push('its own folder taken');
  }
  stop && stop();
  if (problems.length) {
    console.error(`  FAIL choosing a folder to share: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   a folder to share is chosen in a box: disks, folders, files greyed, a new one, the whole disk warned, who reaches it already');
  }
} catch (err) {
  console.error(`  FAIL choosing a folder to share can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* ERRORS THAT VANISHED FROM DRAWERS (1.118.0; open list item 5).
 *
 * The SSH keys' Save, refused with something other than a 200, said nothing:
 * busyButton has no catch. Now said under the keys. And a commit the broker
 * refuses with 200 and ok false keeps the drawer open with the reason (the
 * firewall's, standing for dhcp, dns, net and vpn, which ui-language-check
 * covers by source).
 */
try {
  const app = await import('../web/app.js');
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const texts = (n) => walk(n).map((k) => k.textContent).join(' | ');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({});
    for (const fn of (b._on && b._on.click) || []) await fn({});
  };
  const problems = [];
  app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
  const savedFetch = globalThis.fetch;
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    if (String(path) === '/api/users/1/ssh' && method === 'GET') {
      const body = { available: true, account: { linux: true, managed: true, keys: [] }, machine: { sshd: true, sudo: true } };
      return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => JSON.stringify(body) };
    }
    const body = { error: { code: 'broker', message: 'the broker didn’t answer' } };
    return { ok: false, status: 502, headers: { get: () => 'application/json' }, json: async () => body, text: async () => JSON.stringify(body) };
  };
  try {
    const box = el('div', {});
    await app.sshSection({ id: 1, username: 'smoke' }, box);
    const save = walk(box).find((n) => n.tagName === 'button' && n.textContent === 'Save keys');
    if (!save) throw new Error('no Save keys');
    await press(save);
    await new Promise((r) => setTimeout(r, 20));
    if (!/The keys were not saved: .*broker didn’t answer/.test(texts(box))) problems.push('a refused Save keys says nothing: ' + texts(box));
  } finally {
    globalThis.fetch = savedFetch;
  }
  // Take over, refused with a 409 the same way.
  const savedConfirm = globalThis.confirm;
  globalThis.confirm = () => true;
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    if (method === 'GET') {
      const body = { available: true, account: { linux: true, managed: false }, machine: { sshd: true, sudo: true } };
      return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => JSON.stringify(body) };
    }
    const body = { error: { code: 'not_admin', message: 'only an administrator can have SSH access' } };
    return { ok: false, status: 409, headers: { get: () => 'application/json' }, json: async () => body, text: async () => JSON.stringify(body) };
  };
  try {
    const box = el('div', {});
    await app.sshSection({ id: 1, username: 'smoke' }, box);
    const take = walk(box).find((n) => n.tagName === 'button' && n.textContent === 'Take over smoke');
    if (!take) throw new Error('no Take over');
    await press(take);
    await new Promise((r) => setTimeout(r, 20));
    if (!/It wasn’t taken over: .*only an administrator/.test(texts(box))) problems.push('a refused Take over says nothing: ' + texts(box));
  } finally {
    globalThis.fetch = savedFetch;
    globalThis.confirm = savedConfirm;
  }

  const fwui = await import('../modules/fw-linux/ui/index.js');
  const root = el('div', {});
  const c = ctx(root);
  c.api = async (path) => {
    if (String(path) === '/overview') return { model: { table_name: 'filter', rules: [] }, hits: {}, managed_table: 'filter',
      live: { nftables: [{ table: { name: 'filter', family: 'inet' } }, { rule: {} }] } };
    if (String(path) === '/default') return { model: { table_name: 'filter', rules: [{ id: 'r1', action: 'accept', chain: 'input', port: '443' }] } };
    if (String(path) === '/render') return { ok: true, body: 'x' };
    if (String(path) === '/check') return { ok: true };
    if (String(path) === '/commit') return { ok: false, problem: 'the body doesn’t match the model' };
    return {};
  };
  let drawer = null;
  c.drawer = { open: (title, build) => { drawer = { title, body: el('div', {}) }; build(drawer.body); }, close: () => { drawer = null; } };
  const stop = await fwui.default(c);
  await new Promise((r) => setTimeout(r, 30));
  // Settings, then its row (1.176.0: the old page's red button went with it).
  await press(walk(root).find((n) => n.tagName === 'button' && n.attrs.role === 'tab' && n.textContent === 'Settings'));
  await press(walk(root).find((n) => n.tagName === 'button' && /\bfwreset\b/.test(String(n.className))));
  await new Promise((r) => setTimeout(r, 20));
  const d = drawer;
  const input = walk(d.body).find((n) => n.tagName === 'input');
  input.value = 'reset';
  for (const fn of (input._on && input._on.input) || []) fn({});
  await press(walk(d.body).find((n) => n.tagName === 'button' && n.textContent === 'Put back the defaults'));
  if (!drawer) problems.push('a refused commit closed the drawer as if done');
  else if (!/the body doesn’t match the model/.test(texts(drawer.body))) problems.push('a refused commit isn’t said: ' + texts(drawer.body));
  stop && stop();
  if (problems.length) {
    console.error(`  FAIL errors in drawers: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   a refused Save keys and a refused commit are said where they were pressed');
  }
} catch (err) {
  console.error(`  FAIL errors in drawers can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* THE FIREWALL'S RESET (1.118.0, the operator's decision: everything).
 *
 * The drawer says what goes -- the rules and the port forwards -- and lists
 * what it becomes; nothing can be pressed until "reset" is typed; and then
 * the default model goes through render, check and commit like any change,
 * so the rollback timer guards it. Reached from the Settings tab's row
 * (1.176.0: the old page and its red button went); the defaults' button red.
 */
try {
  const fwui = await import('../modules/fw-linux/ui/index.js');
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const texts = (n) => walk(n).map((k) => k.textContent).join(' | ');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({});
    for (const fn of (b._on && b._on.click) || []) await fn({});
  };
  const typeInto = (input, v) => {
    input.value = v;
    for (const fn of (input._on && input._on.input) || []) fn({});
    if (input.listeners && input.listeners.input) input.listeners.input({});
  };
  const dayZero = { table_name: 'filter', rules: [
    { id: 'r1', action: 'accept', chain: 'input', proto: 'tcp', port: '443', in: 'eth1', label: 'the panel, from the LAN' }] };
  const asked = [];
  const root = el('div', {});
  const c = ctx(root);
  c.api = async (path, opts) => {
    asked.push(((opts && opts.method) || 'GET') + ' ' + path + ' ' + JSON.stringify((opts && opts.body) || ''));
    if (String(path) === '/overview') {
      return { model: { table_name: 'filter', rules: [{ id: 'a', action: 'accept', chain: 'input', port: '443' },
        { id: 'b', action: 'accept', chain: 'input', port: '22' }], forwards: [{ id: 'f1', proto: 'tcp', port: '80', to: '10.0.0.2' }] },
      hits: {}, managed_table: 'filter', live: { nftables: [{ table: { name: 'filter', family: 'inet' } }, { rule: {} }] } };
    }
    if (String(path) === '/default') return { model: dayZero };
    if (String(path) === '/render') return { ok: true, body: 'table inet filter {}' };
    if (String(path) === '/check') return { ok: true };
    if (String(path) === '/commit') return { ok: true };
    return {};
  };
  let drawer = null;
  c.drawer = { open: (title, build) => { drawer = { title, body: el('div', {}) }; build(drawer.body); },
    close: () => { drawer = null; } };
  const stop = await fwui.default(c);
  await new Promise((r) => setTimeout(r, 30));
  const problems = [];
  await press(walk(root).find((n) => n.tagName === 'button' && n.attrs.role === 'tab' && n.textContent === 'Settings'));
  const open = walk(root).find((n) => n.tagName === 'button' && /\bfwreset\b/.test(String(n.className)));
  if (!open || !/Put back the default rules \| Your own rules and port forwards go\. The rules of a fresh install come back\./.test(texts(open))) {
    throw new Error('no row "Put back the default rules" in Settings: ' + (open ? texts(open) : texts(root).slice(0, 400)));
  }
  await press(open);
  await new Promise((r) => setTimeout(r, 20));
  if (!drawer) throw new Error('the reset asks nothing');
  const d = drawer;
  const t = texts(d.body);
  if (!/Your 2 rules and 1 port forward are replaced/.test(t)) problems.push('what goes isn’t said: ' + t);
  if (!/the panel, from the LAN/.test(t)) problems.push('what it becomes isn’t listed: ' + t);
  const go = walk(d.body).find((n) => n.tagName === 'button' && n.textContent === 'Put back the defaults');
  const input = walk(d.body).find((n) => n.tagName === 'input');
  if (!go || !go.disabled) problems.push('the defaults can be put back without typing');
  if (go && !/\bdanger\b/.test(String(go.className))) problems.push('Put back the defaults isn’t red');
  typeInto(input, 'reset');
  if (go && go.disabled) problems.push('typing reset doesn’t allow it');
  if (go) await press(go);
  const commit = asked.find((a) => a.startsWith('POST /commit'));
  if (!commit || !commit.includes('the panel, from the LAN') || !/put back the default rules/.test(commit)
    || !asked.some((a) => a.startsWith('POST /check'))) {
    problems.push('what was sent: ' + asked.filter((a) => a.startsWith('POST')).join('; '));
  }
  if (drawer) problems.push('the drawer stayed open');
  stop && stop();
  if (problems.length) {
    console.error(`  FAIL the firewall's reset: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   putting back the default rules says what goes, waits for "reset", and commits on the timer');
  }
} catch (err) {
  console.error(`  FAIL the firewall's reset can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* THE PHONE'S TAB BAR ON A DEVICE WITHOUT FIREWALL OR VPN (1.117.1).
 *
 * Four tabs fit. The NAS showed Home, Network and More: the two slots kept
 * for Firewall and VPN stayed empty. The menu since 1.167.0 gives NAS and
 * Self-hosted tabs of their own, Network and Status in Settings; the old
 * menu, whose empty slots this was first about, went at 1.176.0.
 */
try {
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
  const mods = { modules: [
    { id: 'net', name: 'Network', base: true, enabled: true, available: true, ui: 'index.js', nav: { section: 'network', order: 20 } },
    { id: 'sys', name: 'System', base: true, enabled: true, available: true, ui: 'index.js', nav: { section: 'device', label: 'Status', order: 10 } },
    { id: 'apps', name: 'Self-hosted', enabled: true, available: true, ui: 'index.js', nav: { section: 'apps', order: 80 } },
    { id: 'nas', name: 'NAS', enabled: true, available: true, ui: 'index.js', nav: { section: 'storage', order: 10 } },
  ] };
  globalThis.fetch = async (path) => {
    const body = String(path) === '/api/modules' ? mods : {};
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  app.refreshModules();
  await new Promise((r) => setTimeout(r, 60));
  globalThis.fetch = savedFetch;
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const hrefs = (n) => walk(n).map((k) => k.attrs && k.attrs.href).filter(Boolean);
  const problems = [];
  /* The menu (1.154.0; 1.167.0, decision 287): on a NAS running apps and
   * no router, NAS and Self-hosted have tabs of their own; Network and
   * Status are in Settings, and NAS and Self-hosted are not. */
  const tabsNow = hrefs(document.querySelector('.tabs'));
  if (tabsNow.join(' ') !== '#home #m/nas #m/apps #activity #settings') problems.push('the tabs are ' + tabsNow.join(' '));
  const settings = el('div', {});
  await app.settingsView(settings);
  for (const h of ['#m/net', '#m/sys']) if (!hrefs(settings).includes(h)) problems.push(h + ' isn’t in Settings');
  for (const h of ['#m/nas', '#m/apps']) if (hrefs(settings).includes(h)) problems.push(h + ' is in Settings as well as the menu');
  // Apps is called Self-hosted (1.143.0, decision 210), on its tab now.
  const tabWords = walk(document.querySelector('.tabs')).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean);
  if (!tabWords.includes('Self-hosted') || tabWords.includes('Apps')) problems.push('the tab is called ' + tabWords.join(' | '));
  // The old menu went at 1.176.0 (decision 326): the rail is the four.
  const rail = hrefs(document.querySelector('.rail'));
  if (rail.includes('#m/nas') && rail.includes('#m/net')) problems.push('the old menu is drawn: ' + rail.join(' '));
  if (problems.length) {
    console.error(`  FAIL the phone's tab bar without Firewall or VPN: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   a NAS gets tabs for NAS and Self-hosted, Settings holds Network and Status, and no old menu');
  }
} catch (err) {
  console.error(`  FAIL the phone's tab bar can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* THE NAS PAGE, NEW LOOK (1.168.0; decisions 289-291): one page -- the
 * sentence; Shares, who is using them now and how to open them; a disk a
 * row, the rest in its drawer, which follows it; what is plugged in and
 * not used -- the rows written in place; the only page since 1.176.0 (the
 * old one went), embedded too. */
try {
  const nasUI = await import('../modules/nas-linux/ui/index.js');
  const B = (n) => String(n) + 'B';
  const D = () => '4 Oct';
  const problems = [];
  const W = (w) => w.title + ' | ' + w.hint + (w.amber ? ' !' : '') + (w.act !== undefined ? ' | ' + w.act : '') + (w.note ? ' | ' + w.note : '');
  const M = (x) => Object.assign({ name: 'films', fstype: 'btrfs', mounted: true, bytes: 100, free: 60, mirror: true, missing: 0, errors: 0,
    scrub: { at: 'x', state: 'finished', uncorrectable: 0 } }, x);
  for (const [m, want] of [
    [M(), 'films | Mirrored \u00b7 60B free of 100B \u00b7 checked 4 Oct'],
    [M({ mirror: false, fstype: 'exfat', scrub: null }), 'films | exFAT \u00b7 60B free of 100B'],
    [M({ fstype: 'ext4', mirror: false, scrub: { at: 'x' } }), 'films | ext4 (Linux) \u00b7 60B free of 100B'],
    [M({ scrub: { at: 'x', state: 'running' } }), 'films | Mirrored \u00b7 60B free of 100B'],
    [M({ scrub: null }), 'films | Mirrored \u00b7 60B free of 100B'],
    [M({ missing: 1 }), 'films | one of its two disks is missing \u00b7 Mirrored \u00b7 60B free of 100B \u00b7 checked 4 Oct !'],
    [M({ mounted: false, mirror: false, fstype: 'exfat' }), 'films | not plugged in \u00b7 exFAT !'],
    [M({ mounted: false, held: 'the other disk was used alone' }), 'films | not mounted: the other disk was used alone \u00b7 Mirrored \u00b7 checked 4 Oct !'],
    [M({ errors: 1 }), 'films | 1 read or write error \u00b7 Mirrored \u00b7 60B free of 100B \u00b7 checked 4 Oct !'],
    [M({ errors: 3, free: 9 }), 'films | 3 read or write errors \u00b7 nearly full \u00b7 Mirrored \u00b7 9B free of 100B \u00b7 checked 4 Oct !'],
    [M({ free: 10 }), 'films | Mirrored \u00b7 10B free of 100B \u00b7 checked 4 Oct'],
    [M({ scrub: { at: 'x', uncorrectable: 1 } }), 'films | 1 damaged copy found \u00b7 Mirrored \u00b7 60B free of 100B \u00b7 checked 4 Oct !'],
    [M({ scrub: { at: 'x', uncorrectable: 2 } }), 'films | 2 damaged copies found \u00b7 Mirrored \u00b7 60B free of 100B \u00b7 checked 4 Oct !'],
    [M({ stopped: 'Copying didn’t finish' }), 'films | Copying didn’t finish \u00b7 Mirrored \u00b7 60B free of 100B \u00b7 checked 4 Oct !'],
    [M({ op: 'balance', copied: 34 }), 'films | copying onto both disks, 34% \u00b7 Mirrored \u00b7 60B free of 100B \u00b7 checked 4 Oct'],
    [M({ op: 'add', copied: undefined }), 'films | copying onto the new disk \u00b7 Mirrored \u00b7 60B free of 100B \u00b7 checked 4 Oct'],
    [M({ op: 'balance', copied: undefined }), 'films | copying onto both disks, 0% \u00b7 Mirrored \u00b7 60B free of 100B \u00b7 checked 4 Oct'],
    [M({ mounted: false, missing: 1, mirror: false, fstype: 'ext4', scrub: null }), 'films | not plugged in \u00b7 ext4 (Linux) !'],
    [M({ bytes: 0, free: 0, scrub: null }), 'films | Mirrored'],
  ]) {
    const got = W(nasUI.mountWords(m, B, D));
    if (got !== want) problems.push('a disk\u2019s row: ' + got);
  }
  const P = (x) => Object.assign({ name: 'sdc', bytes: 9, parts: [] }, x);
  for (const [d, want] of [
    [P({ system: true, name: 'mmcblk0' }), 'SD card, 9B | /dev/mmcblk0 \u00b7 this device runs from it | '],
    [P({ name: 'nvme0n1' }), 'NVMe disk, 9B | /dev/nvme0n1 \u00b7 nothing on it yet | Format'],
    [P({ parts: [{ name: 'sdc1', fstype: '' }] }), 'Disk, 9B | /dev/sdc \u00b7 nothing on it yet | Format'],
    [P({ usb: true, model: 'Seagate', parts: [{ fstype: 'ntfs', label: 'Backup', can_mount: true }, { fstype: 'swap' }] }), 'Seagate, 9B | /dev/sdc \u00b7 Backup, NTFS (Windows); swap | Use or format'],
    [P({ usb: true, parts: [{ fstype: 'zfs' }] }), 'USB disk, 9B | /dev/sdc \u00b7 zfs | Format'],
    [P({ read_only: true }), 'Disk, 9B | /dev/sdc \u00b7 read-only | '],
    [P({ holders: ['dm-0'] }), 'Disk, 9B | /dev/sdc \u00b7 in use by dm-0 | '],
    [P({ parts: [{ fstype: 'ext4', holders: ['md0'] }] }), 'Disk, 9B | /dev/sdc \u00b7 in use by another volume | '],
  ]) {
    const got = W(nasUI.pluggedWords(d, B));
    if (got !== want) problems.push('a disk plugged in: ' + got);
  }
  for (const [sh, want] of [
    [{ name: 'Films', comment: 'Films and series', writable: true, mounted: true, access: { anna: 'write', tv: 'read', ben: 'read', cleo: 'write' } },
      'Films | Films and series \u00b7 anna and cleo may change it; ben and tv may read it'],
    [{ name: 'Old', writable: false, mounted: false, disk: 'stick', access: { anna: 'write', ben: 'read' } }, 'Old | anna and ben may read it ! | stick isn’t here'],
    [{ name: 'Empty', writable: true, mounted: true }, 'Empty | nobody may open it yet'],
  ]) {
    const got = W(nasUI.shareWords(sh));
    if (got !== want) problems.push('a share: ' + got);
  }
  const C = () => '09:12';
  for (const [x, want] of [
    [{ user: 'anna', machine: '192.168.1.5', shares: ['Films', 'Photos'], since: '2026-10-09T07:12:00Z' }, 'anna | on 192.168.1.5 \u00b7 Films, Photos \u00b7 since 09:12'],
    [{ user: 'ben', machine: '192.168.1.6', shares: [], since: '0001-01-01T00:00:00Z' }, 'ben | on 192.168.1.6 \u00b7 nothing open'],
    [{ user: 'ben', machine: '192.168.1.6', shares: [], since: '2026-10-09T07:12:00Z' }, 'ben | on 192.168.1.6 \u00b7 nothing open'],
    [{ user: 'ben', machine: '192.168.1.6', shares: ['Music'], since: '0001-01-01T00:00:00Z' }, 'ben | on 192.168.1.6 \u00b7 Music'],
  ]) {
    const got = W(nasUI.sessionWords(x, C));
    if (got !== want) problems.push('somebody on the shares: ' + got);
  }
  const S = (got, who) => nasUI.nasSentence(got, who, B);
  const two = [M({ name: 'films', free: 60 }), M({ name: 'stick', free: 5, bytes: 10, mirror: false })];
  const anna = [{ user: 'anna' }, { user: 'anna' }];
  for (const [got, who, want] of [
    [null, [], 'Reading the disks\u2026'],
    [{ unavailable: 'x' }, [], 'The disks couldn’t be read.'],
    [{ mounts: [], disks: [{ system: true }] }, [], 'No disk is in use yet. Plug one in to start.'],
    [{ mounts: [], disks: [{ system: true }, {}] }, [], 'No disk is in use yet. One is plugged in. You can use it as it is, or format it.'],
    [{ mounts: [], disks: [{}, {}] }, [], 'No disk is in use yet. 2 are plugged in. You can use it as it is, or format it.'],
    [{ mounts: [M()], shares: [] }, [], 'The disk is well, 60B free. Nothing is shared yet.'],
    [{ mounts: [M(), M({ name: 'b', free: 17 })], shares: [{}] }, anna, 'Both disks are well, 77B free. anna is using the shares.'],
    [{ mounts: [M(), M({ free: 17 }), M({ free: 1, bytes: 1 })], shares: [{}, {}] }, [], 'All 3 disks are well, 78B free. 2 shares, nobody using them now.'],
    [{ mounts: [M(), M({ mounted: false, free: 99 })], shares: [{}] }, [{ user: 'ben' }, ...anna], 'The disk films isn’t plugged in. ben and anna are using the shares.'],
    [{ mounts: [M({ errors: 2 }), M({ name: 'b', missing: 1 })], shares: [{}] }, [], 'One of the two disks of b is missing. One share, nobody using them now.'],
    [{ mounts: [M({ name: 'a', missing: 1 }), M({ name: 'b', mounted: false })] }, [], 'The disk b isn’t plugged in. Nothing is shared yet.'],
    [{ mounts: [M({ free: 1, name: 'full' }), M({ name: 'e', errors: 1 })] }, [], 'The disk e has had 1 read or write error. Nothing is shared yet.'],
    [{ mounts: [M({ name: 'e', errors: 2 })] }, [], 'The disk e has had 2 read or write errors. Nothing is shared yet.'],
    [{ mounts: [M({ free: 9, name: 'full' })] }, [], 'The disk full is nearly full. Nothing is shared yet.'],
    [{ mounts: [M({ free: 10 })] }, [], 'The disk is well, 10B free. Nothing is shared yet.'],
    [{ mounts: two, shares: [] }, [], 'Both disks are well, 65B free. Nothing is shared yet.'],
  ]) {
    if (S(got, who) !== want) problems.push('the sentence: ' + S(got, who));
  }

  // Driven.
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const shown = (root) => { const out = []; (function w(n) { if (!n || n.hidden) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const texts = (n) => shown(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join(' | ');
  const press = async (b) => { if (typeof b.onclick === 'function') await b.onclick({}); for (const fn of (b._on && b._on.click) || []) await fn({}); };
  const part = (root, c) => walk(root).find((n) => cls(n).split(' ').includes(c));
  let state = { can_manage: true, accounts: [{ name: 'anna', share_password: true }, { name: 'ben' }],
    shares: [{ name: 'Films', path: '/srv/films/Films', access: { anna: 'write', ben: 'read' }, disk: 'films', mounted: true, writable: true }],
    mounts: [M({ at: '/srv/films', writable: true, apps: [], devices: [], targets: [] })],
    disks: [{ name: 'mmcblk0', bytes: 32, system: true, parts: [{ name: 'mmcblk0p1', fstype: 'vfat', bytes: 5, mounted: '/boot/firmware' }, { name: 'mmcblk0p2', fstype: 'ext4', bytes: 27, mounted: '/' }] }, { name: 'sdc', bytes: 9, usb: true, model: 'Seagate', parts: [{ name: 'sdc1', fstype: 'ntfs', can_mount: true }] }] };
  let who = [{ user: 'anna', machine: '192.168.1.5', shares: ['Films'], since: '2026-10-09T07:12:00Z' }];
  const asked = [];
  let tick = null;
  const savedTimeout = globalThis.setTimeout;
  globalThis.setTimeout = (fn, ms) => { if (ms === 10000 || ms === 2000) { tick = fn; return 0; } return savedTimeout(fn, ms); };
  try {
    const root = el('div', {});
    const c = ctx(root);
    c.fmt = Object.assign({}, c.fmt, { date: () => '4 Oct' });
    c.host = () => 'nas.local';
    // Where it is at home (1.175.0, decision 331): its own name and addresses, not the name the page was opened by.
    c.core = async (path) => (String(path) === '/api/hostname' ? { name: 'panel-pi', addresses: ['192.168.1.5', '192.168.50.1'] } : {});
    c.copy = async () => true;
    c.api = async (path, opts) => {
      asked.push(String(path));
      if (String(path) === '/state') return JSON.parse(JSON.stringify(state));
      if (String(path) === '/sessions') return { sessions: who };
      return { ok: true };
    };
    let drawer = null;
    c.drawer = { open: (title, build) => { drawer = { title, body: el('div', {}) }; drawer.teardown = build(drawer.body); },
      close: () => { if (drawer && drawer.teardown) drawer.teardown(); drawer = null; } };
    const stop = await nasUI.default(c);
    const again = async () => { const t = tick; tick = null; if (t) await t(); };
    let t = texts(root);
    if (!/^NAS \| The disk is well, 60B free\. anna is using the shares\./.test(t)) problems.push('the top: ' + t.slice(0, 120));
    // Each heading in its hue (1.172.0, decision 307).
    if (headsOf(root) !== 'Shares:pink | Disks:purple | Earlier versions:teal | Plugged in, not used:grey') problems.push('the headings: ' + headsOf(root));
    for (const want of ['Shares | Share a folder | Films | anna may change it; ben may read it | \u203a | How to open them | from Windows, a Mac or Linux | \u203a',
      'In use now | anna | on 192.168.1.5 \u00b7 Films \u00b7 since', 'Disks | films | Mirrored \u00b7 60B free of 100B \u00b7 checked 4 Oct',
      'Plugged in, not used | Seagate, 9B | /dev/sdc \u00b7 NTFS (Windows) | Use or format | \u203a | SD card, 32B | /dev/mmcblk0 \u00b7 this device runs from it | \u203a']) {
      if (!t.includes(want)) problems.push('missing "' + want + '" in: ' + t);
    }
    if (shown(root).some((n) => /\bpanelcard\b/.test(cls(n)))) problems.push('cards on the page (the old page went at 1.176.0)');
    if (oldWays(root).length) problems.push('a way to the old page: ' + oldWays(root));
    /* The system disk's row opens to look (1.178.0, decision 343): its
     * parts and where they are mounted, not offered, nothing to press. */
    const sysRow = walk(part(root, 'nsplugged')).find((n) => /\bslrow\b/.test(cls(n)) && /mmcblk0/.test(texts(n)));
    if (!sysRow || sysRow.tagName !== 'button') problems.push('the system disk\u2019s row doesn’t open');
    if (sysRow) {
      await press(sysRow);
      const dt = drawer ? shown(drawer.body).map((n) => (n.children && n.children.length ? '' : n.textContent || '')).filter(Boolean).join(' | ') : '';
      if (!drawer || !/Not offered for anything here\./.test(dt) || !/in use at  \| \/boot\/firmware/.test(dt) || !/mmcblk0p2/.test(dt)) {
        problems.push('the system disk\u2019s drawer: ' + dt);
      }
      if (drawer && shown(drawer.body).some((n) => n.tagName === 'button')) problems.push('something to press on the system disk: ' + dt);
      c.drawer.close();
      const side = walk(sysRow).find((n) => /\bnsside\b/.test(cls(n)));
      if (!side || !side.hidden) problems.push('an empty side shown on the system disk\u2019s row');
    }
    const shareRowsBefore = walk(part(root, 'nsshares')).filter((n) => /\bslrow\b/.test(cls(n)));
    const plugRowsBefore = walk(part(root, 'nsplugged')).filter((n) => /\bslrow\b/.test(cls(n)));
    await again();
    const shareRowsAfter = walk(part(root, 'nsshares')).filter((n) => /\bslrow\b/.test(cls(n)));
    const plugRowsAfter = walk(part(root, 'nsplugged')).filter((n) => /\bslrow\b/.test(cls(n)));
    if (shareRowsAfter.length !== shareRowsBefore.length || shareRowsAfter.some((n, i) => n !== shareRowsBefore[i])) problems.push('the shares\u2019 rows made again at a look');
    if (plugRowsAfter.length !== plugRowsBefore.length || plugRowsAfter.some((n, i) => n !== plugRowsBefore[i])) problems.push('the plugged-in rows made again at a look');
    // A share's row opens its drawer.
    const shareRow = walk(part(root, 'nsshares')).find((n) => n.tagName === 'button' && /Films/.test(texts(n)));
    await press(shareRow);
    if (!drawer || drawer.title !== 'Share Films') problems.push('the share\u2019s drawer: ' + (drawer && drawer.title));
    c.drawer.close();
    const how = walk(part(root, 'nsshares')).find((n) => n.tagName === 'button' && /How to open them/.test(texts(n)));
    await press(how);
    const hb = drawer ? texts(drawer.body) : '';
    if (!drawer || drawer.title !== 'Opening the shares' || !/\\\\panel-pi \| or \\\\192\.168\.1\.5 or \\\\192\.168\.50\.1/.test(hb)
      || !/smb:\/\/panel-pi \| or smb:\/\/192\.168\.1\.5 or smb:\/\/192\.168\.50\.1/.test(hb) || /nas\.local/.test(hb)) problems.push('how to open them: ' + (drawer ? hb : 'no drawer'));
    if (drawer && !/On Linux, in Files: Other Locations, Connect to Server \(or Dolphin\u2019s address bar\) \| smb:\/\/panel-pi/.test(hb)) problems.push('Linux not said: ' + hb);
    if (drawer && !/These work at home\. From anywhere else, connect with the VPN first\./.test(hb)) problems.push('where they work not said: ' + hb);
    // Asked of a machine that cannot say: the name the page was opened by.
    const safe = async (f) => { try { return await nasUI.hereOf(f); } catch { return 'threw'; } };
    if (await safe(async () => { throw new Error('not found'); }) !== null || await safe(undefined) !== null
      || await nasUI.hereOf(async () => ({})) !== null || JSON.stringify(await nasUI.hereOf(async () => ({ name: 'p' }))) !== '{"name":"p","addresses":[]}') {
      problems.push('hereOf');
    }
    c.drawer.close();
    // A disk's drawer, following it.
    const diskRow = walk(part(root, 'nsdisks')).find((n) => n.tagName === 'button');
    const nameNode = walk(diskRow).find((n) => /\bslname\b/.test(cls(n)));
    await press(diskRow);
    if (!drawer || drawer.title !== 'films' || !/60B free/.test(texts(drawer.body)) || !shown(drawer.body).some((n) => n.tagName === 'button' && n.textContent === 'Eject')) {
      problems.push('the disk\u2019s drawer: ' + (drawer ? drawer.title + ' ' + texts(drawer.body) : 'none'));
    }
    const dBody = drawer && drawer.body;
    state.mounts[0].free = 40;
    state.mounts[0].missing = 1;
    await again();
    if (!drawer || drawer.body !== dBody || !/40B free/.test(texts(drawer.body)) || !/One of its two disks is missing/.test(texts(drawer.body))) problems.push('the drawer didn’t follow the disk: ' + (drawer ? texts(drawer.body) : 'closed'));
    const diskRow2 = walk(part(root, 'nsdisks')).find((n) => n.tagName === 'button');
    if (diskRow2 !== diskRow || walk(diskRow2).find((n) => /\bslname\b/.test(cls(n))) !== nameNode) problems.push('the disk\u2019s row made again rather than written');
    if (!/one of its two disks is missing/.test(texts(diskRow2)) || !walk(diskRow2).some((n) => /\bamber\b/.test(cls(n)))) problems.push('the row not amber: ' + texts(diskRow2));
    if (!/One of the two disks of films is missing\./.test(texts(root))) problems.push('the sentence not following: ' + texts(root).slice(0, 120));
    // Another disk in its place, as many as before: its own row.
    state.mounts = [M({ name: 'stick', fstype: 'exfat', mirror: false, scrub: null, at: '/srv/stick', apps: [], devices: [], targets: [] })];
    await again();
    if (drawer) problems.push('the drawer of a disk gone stayed open');
    if (!/stick \| exFAT/.test(texts(part(root, 'nsdisks')))) problems.push('another disk in its place: ' + texts(part(root, 'nsdisks')));
    // A drawer closed is forgotten: a disk going later closes nothing else.
    await press(walk(part(root, 'nsdisks')).find((n) => n.tagName === 'button'));
    c.drawer.close();
    await press(walk(part(root, 'nsshares')).find((n) => n.tagName === 'button' && /Films/.test(texts(n))));
    // Ejected: gone.
    state.mounts = [];
    await again();
    if (!drawer || drawer.title !== 'Share Films') problems.push('a drawer closed before still followed its disk');
    c.drawer.close();
    if (!/Disks \| None yet\./.test(texts(root))) problems.push('no disks: ' + texts(root));
    const addBtn = walk(part(root, 'nsshares')).find((n) => n.tagName === 'button' && n.textContent === 'Share a folder');
    if (!addBtn || !(addBtn.disabled === true || (addBtn.attrs && addBtn.attrs.disabled === 'true'))) problems.push('Share a folder with no disk to share from');
    // Samba missing: nothing can be shared, with a disk or not.
    const isOff = (b) => b && (b.disabled === true || (b.attrs && b.attrs.disabled === 'true'));
    state.mounts = [M({ at: '/srv/films', writable: true, apps: [], devices: [], targets: [] })];
    await again();
    const addOn = walk(part(root, 'nsshares')).find((n) => n.tagName === 'button' && n.textContent === 'Share a folder');
    if (isOff(addOn)) problems.push('Share a folder off with a disk to share from');
    state.missing = ['samba'];
    await again();
    if (!isOff(walk(part(root, 'nsshares')).find((n) => n.tagName === 'button' && n.textContent === 'Share a folder'))) problems.push('Share a folder with Samba missing');
    if (!/Shares need samba/.test(texts(root))) problems.push('Samba missing not said');
    state.missing = [];
    state.mounts = [];
    await again();
    // A disk plugged in: its drawer, with what may be done.
    const plugRow = walk(part(root, 'nsplugged')).find((n) => n.tagName === 'button');
    await press(plugRow);
    if (!drawer || drawer.title !== 'Seagate, 9B' || !shown(drawer.body).some((n) => n.tagName === 'button' && /^Use as it is/.test(n.textContent))
      || !shown(drawer.body).some((n) => n.tagName === 'button' && /^Format/.test(n.textContent))) problems.push('the plugged-in drawer: ' + (drawer ? drawer.title + ' ' + texts(drawer.body) : 'none'));
    // Another disk in its place: its own row, and the drawer of the one gone closed.
    state.disks[1] = { name: 'sde', bytes: 7, parts: [] };
    await again();
    if (drawer) problems.push('the drawer of a disk unplugged stayed open');
    if (!/sde/.test(texts(part(root, 'nsplugged')))) problems.push('another disk plugged in its place: ' + texts(part(root, 'nsplugged')));
    // Taken whole (used as it is): not offered any more, its drawer closed.
    await press(walk(part(root, 'nsplugged')).find((n) => n.tagName === 'button'));
    state.disks[1].parts = [{ name: 'sde1', fstype: 'ntfs', panel: 'backup' }];
    await again();
    if (drawer) problems.push('the drawer of a disk taken whole stayed open');
    state.disks = state.disks.slice(0, 1);
    await again();
    if (!part(root, 'nsplugged').hidden) problems.push('only the system disk, and the section still shown');
    // Nobody on the shares: no "In use now"; one who may only read: no buttons.
    who = [];
    state.can_manage = false;
    state.disks.push({ name: 'sdd', bytes: 5, parts: [] });
    await again();
    t = texts(root);
    if (/In use now/.test(t) || /Share a folder/.test(t) || /Use or format|Format/.test(texts(part(root, 'nsplugged')))) problems.push('read only: ' + t);
    if (walk(part(root, 'nsshares')).some((n) => n.tagName === 'button' && /Films/.test(texts(n)))) problems.push('a share opens for an account that may not change it');
    const readerRow = walk(part(root, 'nsshares')).find((n) => /\bslrow\b/.test(cls(n)) && /Films/.test(texts(n)));
    if (readerRow) { await press(readerRow); if (drawer) problems.push('a reader opened ' + drawer.title); c.drawer.close(); }
    if (!/Films \| anna may change it/.test(t)) problems.push('the share for a reader: ' + t);
    // Embedded in another page: the same page (1.176.0: ctx.embedded no longer draws the old one), no switch.
    stop && stop();
    const root2 = el('div', {});
    const c2 = Object.assign(ctx(root2), { api: c.api, core: c.core, embedded: true });
    const stop2 = await nasUI.default(c2);
    if (!part(root2, 'nspage') || part(root2, 'grouphead') || oldWays(root2).length) problems.push('embedded, not the page as it is, or a switch: ' + texts(root2).slice(0, 200));
    stop2 && stop2();
    if (asked.filter((x) => x === '/sessions').length < 3) problems.push('who is on not asked: ' + asked.join(' '));
  } finally {
    globalThis.setTimeout = savedTimeout;
  }
  if (problems.length) {
    console.error(`  FAIL the NAS page, new look: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the NAS page, new look: the sentence, shares and who is on them, a disk a row with its drawer following it, what is plugged in, no old page');
  }
} catch (err) {
  console.error(`  FAIL the NAS page, new look, can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* THE SELF-HOSTED PAGE, NEW LOOK (1.169.0; decisions 292-295): one page --
 * the sentence; the apps as rows with Open, the rest in the app's drawer,
 * which follows it; Now playing while something plays; old copies; the
 * catalogue as rows, searched, a drawer each with Install; the only page
 * since 1.176.0 (the old one went), embedded too. */
try {
  const apUI = await import('../modules/apps-linux/ui/index.js');
  const problems = [];
  const B = (n) => String(n) + 'B';
  const A = (x) => Object.assign({ id: 'jellyfin', name: 'Jellyfin', version: '10.11', installed: true, offered: true, on: true,
    unit: 'active', answering: true, set_up: true, web_port: 8096, addon: 'jellyfin', update: false }, x);
  const W = (w) => w.title + ' | ' + w.hint + (w.amber ? ' !' : '') + (w.open ? ' | open' : '') + (w.act !== undefined ? ' | ' + w.act : '');
  for (const [a, want] of [
    [A(), 'Jellyfin | Running | open'],
    [A({ update: true }), 'Jellyfin | Running \u00b7 update to 10.11 | open'],
    [A({ on: false, answering: false, unit: 'inactive' }), 'Jellyfin | Stopped'],
    [A({ unit: 'failed', answering: false }), 'Jellyfin | Stopped with an error !'],
    [A({ unit: 'activating', answering: false }), 'Jellyfin | Starting'],
    [A({ unit: 'active', answering: false }), 'Jellyfin | Starting'],
    [A({ unit: 'inactive', answering: false }), 'Jellyfin | Not running !'],
    [A({ set_up: false }), 'Jellyfin | Running, waiting for its administrator !'],
    [A({ set_up: false, addon: 'syncthing', name: 'Syncthing' }), 'Syncthing | Running, its web page has no password yet !'],
    [A({ set_up: false, addon: 'plex', name: 'Plex' }), 'Plex | Running, not linked to a Plex account yet !'],
    [A({ set_up: false, addon: 'trek', name: 'TREK' }), 'TREK | Running, its first administrator isn’t made yet !'],
    [A({ set_up: false, addon: '', name: 'X' }), 'X | Running, waiting to be set up !'],
    [A({ addon: 'plex', name: 'Plex', addon_state: { unclaimed: true } }), 'Plex | Running, not linked to a Plex account any more ! | open'],
    [A({ addon: 'jellyfin', addon_state: { unclaimed: true } }), 'Jellyfin | Running | open'],
    [A({ offered: false }), 'Jellyfin | Running \u00b7 not checked on this kind of device | open'],
    [A({ web_port: 0 }), 'Jellyfin | Running'],
    // Newer than panel carries, and an update to undo (1.212.0).
    [A({ newer: { version: '10.11.1' } }), 'Jellyfin | Running \u00b7 10.11.1 is out | open'],
    [A({ update: true, newer: { version: '10.11.1' } }), 'Jellyfin | Running \u00b7 update to 10.11 | open'],
    [A({ undo: { from: '10.11', to: '10.11.1', until: '2026-12-05T10:00:00Z' } }), 'Jellyfin | Running \u00b7 update can still be undone | open'],
  ]) {
    if (W(apUI.appWords(a)) !== want) problems.push('an app\u2019s row: ' + W(apUI.appWords(a)));
  }
  const CAT = { media: 'Media', files: 'Files' };
  for (const [a, want] of [
    [{ name: 'Immich', category: 'media', summary: 'Photos', size: 12, offered: true }, 'Immich | Media \u00b7 Photos \u00b7 12B | Install'],
    [{ name: 'X', category: 'odd', summary: '', offered: false }, 'X | odd | Not offered here yet'],
    [{ name: 'Y', category: 'files', summary: 'Sync', size: 0, offered: true }, 'Y | Files \u00b7 Sync | Install'],
  ]) {
    if (W(apUI.entryWords(a, B, CAT)) !== want) problems.push('a catalogue row: ' + W(apUI.entryWords(a, B, CAT)));
  }
  const S = (apps) => apUI.appsSentence({ apps });
  for (const [got, want] of [
    [null, 'Reading the apps\u2026'],
    [{ unavailable: 'x' }, 'The apps couldn’t be read.'],
    [{ apps: [A({ installed: false })] }, 'No app is installed yet. Choose one from the catalogue below.'],
    [{ apps: [A()] }, '1 of 1 app running.'],
    [{ apps: [A(), A({ name: 'P', on: false, answering: false }), A({ name: 'Q', update: true }), A({ name: 'R', update: true })] }, '3 of 4 apps running. Q and R have updates.'],
    [{ apps: [A({ update: true }), A({ name: 'S', unit: 'failed', answering: false })] }, 'S has stopped with an error. 1 of 2 apps running. Jellyfin has an update.'],
    [{ apps: [A({ name: 'S', unit: 'inactive', answering: false }), A({ name: 'T', unit: 'deactivating', answering: false })] }, 'S and T have stopped with an error. 0 of 2 apps running.'],
    [{ apps: [A({ unit: 'activating', answering: false }), A({ name: 'U', set_up: false })] }, 'U is waiting to be set up. 1 of 2 apps running.'],
    [{ apps: [A({ name: 'U', set_up: false }), A({ name: 'V', set_up: false }), A({ name: 'W', set_up: false, on: false, answering: false })] }, 'U and V are waiting to be set up. 2 of 3 apps running.'],
    [{ apps: [A({ name: 'S', unit: 'failed', answering: false }), A({ name: 'U', set_up: false })] }, 'S has stopped with an error. 1 of 2 apps running.'],
    [{ apps: [A({ unit: 'activating', answering: false, set_up: false })] }, '0 of 1 app running.'],
    [{ apps: [A({ newer: { version: '10.11.1' } }), A({ name: 'Q', update: true })] }, '2 of 2 apps running. Jellyfin and Q have updates.'],
  ]) {
    if (apUI.appsSentence(got) !== want) problems.push('the sentence: ' + apUI.appsSentence(got));
  }

  // Driven.
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const shown = (root) => { const out = []; (function w(n) { if (!n || n.hidden) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const texts = (n) => shown(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join(' | ');
  const press = async (b) => { if (typeof b.onclick === 'function') await b.onclick({}); for (const fn of (b._on && b._on.click) || []) await fn({}); };
  const part = (root, c) => walk(root).find((n) => cls(n).split(' ').includes(c));
  const rowsOf = (root) => walk(root).filter((n) => /\bslrow\b/.test(cls(n)));
  const entry = (x) => Object.assign({ id: 'trek', name: 'TREK', version: '2.3', category: 'tools', summary: 'Plan trips', size: 5, installed: false, offered: true, folders: [], user: 'trek' }, x);
  let cat = { arch: 'arm64', can_manage: true, can_control: true, disks: [], nas_disks: [],
    apps: [A({ folders: [], folders_now: {}, data_now: '/var/lib/panel-apps/jellyfin', addon_state: { connected: true } }),
      A({ id: 'plex', name: 'Plex', addon: 'plex', on: false, answering: false, unit: 'inactive', folders: [], folders_now: {}, data_now: '/x' }),
      entry(), entry({ id: 'immich', name: 'Immich', category: 'media', summary: 'Photos', offered: false })],
    old_copies: [{ app: 'gone', path: '/srv/x/gone-data', bytes: 7, moved_to: '/srv/x' }] };
  let playing = { sessions: [{ id: 's1', title: 'The Wire', playing: true, position: 10, length: 100, control: true }] };
  const asked = [];
  let tick = null;
  const savedTimeout = globalThis.setTimeout;
  const savedInterval = globalThis.setInterval;
  globalThis.setTimeout = (fn, ms) => { if (ms === 10000 || ms === 2000) { tick = fn; return 0; } return savedTimeout(fn, ms); };
  let play = null;
  globalThis.setInterval = (fn, ms) => (ms === 5000 ? ((play = fn), 0) : savedInterval(fn, ms));
  try {
    const root = el('div', {});
    const c = ctx(root);
    c.host = () => 'panel.local';
    c.api = async (path, opts) => {
      asked.push(String(path));
      if (String(path) === '/catalogue') return JSON.parse(JSON.stringify(cat));
      if (String(path) === '/sessions') return JSON.parse(JSON.stringify(playing));
      if (String(path) === '/datasize') return { ok: true, bytes: 3000, free: 9000, room: true };
      return { ok: true };
    };
    let drawer = null;
    c.drawer = { open: (title, build) => { if (drawer && drawer.teardown) drawer.teardown(); drawer = { title, body: el('div', {}) }; drawer.teardown = build(drawer.body); },
      close: () => { if (drawer && drawer.teardown) drawer.teardown(); drawer = null; } };
    const stop = await apUI.default(c);
    const again = async () => { const t = tick; tick = null; if (t) await t(); };
    let t = texts(root);
    for (const want of ['Self-hosted | 1 of 2 apps running.', 'Installed | Jellyfin | Running | Open | \u203a | Plex | Stopped | \u203a',
      'Now playing | The Wire', 'Kept from removed apps | /srv/x/gone-data | gone \u00b7 7B, left behind when it moved to /srv/x | Remove',
      'Catalogue', 'TREK | Tools \u00b7 Plan trips \u00b7 5B | Install | \u203a | Immich | Media \u00b7 Photos \u00b7 5B | Not offered here yet']) {
      if (!t.includes(want)) problems.push('missing "' + want + '" in: ' + t);
    }
    if (shown(root).some((n) => /\bpanelcard\b/.test(cls(n)))) problems.push('cards on the page (the old page went at 1.176.0)');
    if (oldWays(root).length) problems.push('a way to the old page: ' + oldWays(root));
    if (/No app is installed yet/.test(t)) problems.push('"No app is installed yet" beside the apps');
    if (headsOf(root) !== 'Installed:violet | Now playing:pink | Kept from removed apps:grey | Catalogue:violet') problems.push('the headings: ' + headsOf(root));
    const sideOf = (row) => walk(row).find((n) => /\bnsside\b/.test(cls(n)));
    if (!sideOf(rowsOf(part(root, 'apinstalled'))[0]).hidden) problems.push('an empty side shown on an app\u2019s row');
    const open = walk(part(root, 'apinstalled')).find((n) => n.tagName === 'a' && n.textContent === 'Open' && !n.hidden);
    if (!open || (open.href || (open.attrs && open.attrs.href)) !== 'http://panel.local:8096') problems.push('Open: ' + (open && (open.href || open.attrs.href)));
    // Open goes to the app, not the drawer.
    if (open) { await press(open); if (drawer) problems.push('Open opened the drawer'); }
    // The app's drawer, following it; Remove last.
    const jfRow = rowsOf(part(root, 'apinstalled'))[0];
    await press(jfRow);
    const dShown = () => shown(drawer.body);
    if (!drawer || drawer.title !== 'Jellyfin' || !/Where it keeps things/.test(texts(drawer.body))) problems.push('the app\u2019s drawer: ' + (drawer ? texts(drawer.body) : 'none'));
    const btns = drawer ? dShown().filter((n) => n.tagName === 'button').map((n) => n.textContent) : [];
    if (btns[btns.length - 1] !== 'Remove Jellyfin\u2026' || !btns.includes('Stop') || btns.includes('Remove')) problems.push('the drawer\u2019s buttons: ' + btns.join(', '));
    if (drawer && !/The Wire/.test(texts(drawer.body))) problems.push('what plays not in Jellyfin\u2019s drawer: ' + texts(drawer.body));
    const dBody = drawer && drawer.body;
    cat.apps[0].update = true;
    await again();
    if (!drawer || drawer.body !== dBody || !dShown().some((n) => n.tagName === 'button' && n.textContent === 'Update to 10.11')) problems.push('the drawer didn’t follow the app');
    if (!/Running \u00b7 update to 10\.11/.test(texts(jfRow)) || rowsOf(part(root, 'apinstalled'))[0] !== jfRow) problems.push('the row not written in place: ' + texts(jfRow));
    /* A newer version than panel carries (1.212.0): said in the drawer,
     * Update asks what a copy of its data takes, then moves to it. */
    cat.apps[0].update = false;
    cat.apps[0].newer = { version: '10.11.1' };
    await again();
    if (!/Jellyfin 10\.11\.1 is out\. panel hasn’t tested it yet/.test(texts(drawer.body))) problems.push('a newer version in the drawer: ' + texts(drawer.body));
    await press(dShown().find((n) => n.tagName === 'button' && n.textContent === 'Update to 10.11.1\u2026'));
    await new Promise((r) => savedTimeout(r, 0));
    if (!drawer || drawer.title !== 'Update Jellyfin to 10.11.1?' || !/The copy of its data takes 3000B, and there is 9000B free beside it\./.test(texts(drawer.body))) problems.push('the update drawer: ' + (drawer ? drawer.title + ' ' + texts(drawer.body) : 'none'));
    const go = dShown().find((n) => n.tagName === 'button' && n.textContent === 'Update');
    if (!go || go.disabled) problems.push('Update not ready with room');
    else { await press(go); if (!asked.includes('/selfupdate')) problems.push('Update didn\u2019t ask: ' + asked.join(', ')); }
    // Updated: Keep and Undo, with the day it goes.
    delete cat.apps[0].newer;
    cat.apps[0].undo = { from: '10.11', to: '10.11.1', at: '2026-11-21T10:00:00Z', until: '2026-12-05T10:00:00Z', bytes: 3000 };
    await press(jfRow);
    await again();
    const kept = texts(drawer.body);
    if (!/Updated from 10\.11 to 10\.11\.1 on 2026-11-21T10:00:00Z\. panel keeps 10\.11 and a copy of Jellyfin’s data from before \(3000B\) until 2026-12-05T10:00:00Z/.test(kept)
      || !dShown().some((n) => n.tagName === 'button' && n.textContent === 'Keep 10.11.1')) problems.push('the update to undo: ' + kept);
    await press(dShown().find((n) => n.tagName === 'button' && n.textContent === 'Undo\u2026'));
    if (!drawer || drawer.title !== 'Undo the update of Jellyfin?') problems.push('the undo drawer: ' + (drawer && drawer.title));
    delete cat.apps[0].undo;
    await press(jfRow);
    playing = { sessions: [] };
    await play();
    if (!part(root, 'applaying').hidden) problems.push('Now playing shown with nothing playing');
    playing = { sessions: [{ id: 's2', title: 'Heat', playing: true, position: 1, length: 9 }] };
    await play();
    if (part(root, 'applaying').hidden || !/Heat/.test(texts(part(root, 'applaying')))) problems.push('Now playing not back: ' + texts(part(root, 'applaying')));
    // Plex stopped with an error: its row amber.
    Object.assign(cat.apps[1], { on: true, unit: 'failed' });
    await again();
    const plexRow = rowsOf(part(root, 'apinstalled'))[1];
    if (!walk(plexRow).some((n) => /\bslhint amber\b/.test(cls(n)))) problems.push('a failed app not amber: ' + texts(plexRow));
    Object.assign(cat.apps[1], { on: false, unit: 'inactive' });
    // A catalogue drawer follows its entry too.
    await press(rowsOf(part(root, 'apcatalogue')).find((n) => /TREK/.test(texts(n))));
    cat.apps[2].summary = 'Plan trips together, now';
    await again();
    if (!drawer || !/Plan trips together, now/.test(texts(drawer.body))) problems.push('the catalogue drawer didn’t follow: ' + (drawer ? texts(drawer.body) : 'closed'));
    c.drawer.close();
    // No old copies: no section.
    cat.old_copies = [];
    await again();
    if (!part(root, 'apstray').hidden) problems.push('old copies shown with none');
    cat.old_copies = [{ app: 'gone', path: '/srv/x/gone-data', bytes: 7, moved_to: '/srv/x' }];
    await again();
    await press(jfRow);
    if (!drawer || drawer.title !== 'Jellyfin') problems.push('Jellyfin\u2019s drawer not open again');
    // Removed: gone, its drawer with it, and back in the catalogue.
    cat.apps[0] = Object.assign(entry({ id: 'jellyfin', name: 'Jellyfin', version: '10.11' }));
    await again();
    if (drawer) problems.push('the drawer of an app removed stayed open');
    if (!/Jellyfin/.test(texts(part(root, 'apcatalogue')))) problems.push('a removed app not back in the catalogue');
    // A catalogue row's drawer, with Install; installed from it, its drawer goes.
    const trekRow = rowsOf(part(root, 'apcatalogue')).find((n) => /TREK/.test(texts(n)));
    await press(trekRow);
    if (!drawer || drawer.title !== 'TREK 2.3' || !dShown().some((n) => n.tagName === 'button' && n.textContent === 'Install')) problems.push('the catalogue\u2019s drawer: ' + (drawer ? drawer.title + ' ' + texts(drawer.body) : 'none'));
    cat.apps[2].installed = true;
    Object.assign(cat.apps[2], { on: true, unit: 'active', answering: true, set_up: true, folders_now: {}, data_now: '/y' });
    await again();
    if (drawer) problems.push('the drawer of an app installed stayed open');
    // Nothing playing: no Now playing.
    // Jellyfin gone: nothing asked, nothing shown.
    const before = asked.filter((x) => x === '/sessions').length;
    await play();
    if (asked.filter((x) => x === '/sessions').length !== before || !part(root, 'applaying').hidden) problems.push('asked what plays with no Jellyfin');
    // The search, on the new page.
    const search = walk(part(root, 'apcatalogue')).find((n) => n.tagName === 'input');
    search.value = 'zzz';
    for (const fn of (search._on && search._on.input) || []) fn({});
    if (!/Nothing in the catalogue matches\./.test(texts(part(root, 'apcatalogue')))) problems.push('a search finding nothing: ' + texts(part(root, 'apcatalogue')));
    search.value = '';
    for (const fn of (search._on && search._on.input) || []) fn({});
    // The old copy: a reader cannot remove it, nor open what installs.
    cat.can_manage = false;
    await again();
    t = texts(root);
    // (The test's ctx.list keeps rows gone: the one to look at is Jellyfin's, back in the catalogue.)
    const jfEntry = rowsOf(part(root, 'apcatalogue')).find((n) => /Jellyfin/.test(texts(n)));
    if (/\| Remove/.test(texts(part(root, 'apstray'))) || !jfEntry || /Install/.test(texts(jfEntry))) problems.push('a reader is offered Remove or Install: ' + t);
    await press(rowsOf(part(root, 'apstray'))[0]);
    if (drawer) problems.push('a reader opened ' + drawer.title);
    stop && stop();
    // Embedded: the same page (1.176.0: ctx.embedded no longer draws the old one), no switch.
    const root2 = el('div', {});
    const stop2 = await apUI.default(Object.assign(ctx(root2), { api: c.api, embedded: true }));
    if (!part(root2, 'appage') || part(root2, 'grouphead') || oldWays(root2).length) problems.push('embedded, not the page as it is, or a switch: ' + texts(root2).slice(0, 200));
    stop2 && stop2();
  } finally {
    globalThis.setTimeout = savedTimeout;
    globalThis.setInterval = savedInterval;
  }
  if (problems.length) {
    console.error(`  FAIL the Self-hosted page, new look: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the Self-hosted page, new look: the sentence, the apps with Open and their drawer following them, Now playing, old copies, the catalogue, no old page');
  }
} catch (err) {
  console.error(`  FAIL the Self-hosted page, new look, can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* THE NAS PAGE'S MIRRORS AND ACCOUNTS FOR SHARES ONLY (1.119.0; decisions 111-116).
 *
 * A btrfs disk on its own offers to be mirrored; the drawer lists the disks
 * that could be its second, one too small not to be chosen, says what the
 * mirror holds, wants the disk's name typed, and sends it. A mirror missing a
 * disk says so in red and offers a replacement or going on with one; a whole
 * one offers to stop, sending the disk chosen. The monthly check says what it
 * found. Accounts for shares only are listed, added through ctx.core with the
 * password typed twice, and say which shares they open. All of it in the
 * disk's drawer, opened from its row (1.176.0: the old page went).
 */
try {
  const nasUI = await import('../modules/nas-linux/ui/index.js');
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const shown = (root) => {
    const out = [];
    (function w(n) { if (!n || n.hidden) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const texts = (n) => shown(n).map((k) => k.textContent).join(' | ').replace(/ \| /g, '');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({});
    for (const fn of (b._on && b._on.click) || []) await fn({});
  };
  const button = (root, t) => shown(root).find((n) => n.tagName === 'button' && n.textContent === t);
  const problems = [];
  const posted = [];
  let accounts = [{ name: 'tv', note: 'Living-room TV', created: '2026-10-01T00:00:00Z' }];
  const disk1 = (extra) => Object.assign({ name: 'disk1', at: '/srv/disk1', fstype: 'btrfs', writable: true, mounted: true,
    apps: [], bytes: 200, free: 150, mirror: false, missing: 0, op: '', copied: 100, errors: 0,
    devices: [{ part: 'sda1', disk: 'sda', usb: true, bytes: 234 }],
    targets: [{ disk: 'sdb', usb: true, bytes: 64, fits: true }, { disk: 'sdc', model: 'Tiny', bytes: 10, fits: false }] }, extra);
  const mountWith = async (m) => {
    const root = el('div', {});
    const c = ctx(root);
    c.fmt = Object.assign({}, c.fmt, { date: () => '4 Oct 2026' });
    c.api = async (path, opts) => {
      if (String(path) === '/state') {
        return { can_manage: true, disks: [], mounts: [m], accounts: [{ name: 'anna', share_password: true },
          { name: 'tv', share_password: true, share_only: true }],
        shares: [{ name: 'Films', path: '/srv/disk1/Films', access: { tv: 'read' }, disk: 'disk1', mounted: true, writable: true }] };
      }
      posted.push(path + ' ' + JSON.stringify((opts && opts.body) || {}));
      return { ok: true };
    };
    let drawer = null;
    c.drawer = { open: (title, build) => { drawer = { title, body: el('div', {}) }; build(drawer.body); }, close: () => { drawer = null; } };
    const stop = await nasUI.default(c);
    await new Promise((r) => setTimeout(r, 30));
    // The disk's row opens its drawer, where its mirror is (1.176.0: the old page's card went).
    const row = shown(root).find((n) => n.tagName === 'button' && /\bslrow\b/.test(cls(n)) && walk(n).some((k) => k.textContent === 'disk1'));
    if (!row) throw new Error('no row for disk1: ' + texts(root));
    await press(row);
    if (!drawer || drawer.title !== 'disk1') throw new Error('disk1\u2019s row opens ' + (drawer && drawer.title));
    return { root, card: drawer.body, stop, drawer: () => drawer };
  };

  // On its own: offered to be mirrored.
  let pg = await mountWith(disk1({ scrub: { at: '2026-10-04T03:00:00Z', state: 'finished', errors: 0, corrected: 0, uncorrectable: 0 } }));
  if (!/Checked 4 Oct 2026\. Every file is as it was written\./.test(texts(pg.card))) problems.push('the check isn’t said: ' + texts(pg.card));
  if (button(pg.card, 'Stop mirroring…') || button(pg.card, 'Replace the missing disk…')) problems.push('a disk on its own offers mirror repairs');
  const mirrorBtn = button(pg.card, 'Mirror it onto a second disk…');
  if (!mirrorBtn) throw new Error('no "Mirror it onto a second disk…"');
  await press(mirrorBtn);
  let d = pg.drawer();
  const opts = walk(d.body).filter((n) => n.tagName === 'option');
  if (opts.length !== 2 || !opts.find((o) => o.attrs.value === 'sdc').attrs.disabled || opts.find((o) => o.attrs.value === 'sdb').attrs.disabled) {
    problems.push('the disks offered: ' + opts.map((o) => o.textContent + (o.attrs.disabled ? ' (off)' : '')).join('; '));
  }
  let t = texts(d.body);
  if (!/The mirror then holds about 64B, the size of the smaller disk\./.test(t) || !/Type sdb to erase it/.test(t)) problems.push('the mirror drawer says: ' + t);
  walk(d.body).find((n) => n.tagName === 'input').value = 'sdb';
  await press(button(d.body, 'Erase it and mirror'));
  if (!posted.some((x) => x === '/mirror {"name":"disk1","target":"sdb","typed":"sdb"}')) problems.push('sent: ' + posted.join('; '));
  pg.stop && pg.stop();

  // A disk missing: said in red; replaced, or gone on without.
  pg = await mountWith(disk1({ mirror: true, missing: 1 }));
  t = texts(pg.card);
  if (!/a disk is missing/.test(t) || !/One of its two disks is missing/.test(t) || !/Mirrored, the disk left is the USB disk, 234B \(\/dev\/sda1\)\./.test(t)) {
    problems.push('a disk missing: ' + t);
  }
  if (!button(pg.card, 'Replace the missing disk…') || !button(pg.card, 'Go on with one disk…') || button(pg.card, 'Mirror it onto a second disk…')) {
    problems.push('a disk missing offers the wrong buttons');
  }
  await press(button(pg.card, 'Go on with one disk…'));
  d = pg.drawer();
  walk(d.body).find((n) => n.tagName === 'input').value = 'disk1';
  await press(button(d.body, 'Go on with one disk'));
  if (!posted.some((x) => x === '/unmirror {"name":"disk1","which":"missing","typed":"disk1"}')) problems.push('going on with one: ' + posted.join('; '));
  pg.stop && pg.stop();

  // Whole: both disks named; stopping sends the disk chosen. Copying: its pill.
  pg = await mountWith(disk1({ mirror: true, devices: [{ part: 'sda1', disk: 'sda', usb: true, bytes: 234 },
    { part: 'sdb1', disk: 'sdb', model: 'SanDisk', bytes: 64 }],
  scrub: { at: '2026-10-04T03:00:00Z', state: 'finished', errors: 2, corrected: 2, uncorrectable: 0 } }));
  t = texts(pg.card);
  if (!/Mirrored on the USB disk, 234B \(\/dev\/sda1\) and SanDisk, 64B \(\/dev\/sdb1\)\./.test(t)) problems.push('both disks: ' + t);
  if (!/2 damaged copies were repaired from the other disk/.test(t)) problems.push('a repair isn’t said: ' + t);
  await press(button(pg.card, 'Stop mirroring…'));
  d = pg.drawer();
  const sel = walk(d.body).find((n) => n.tagName === 'select');
  sel.value = 'sdb1';
  walk(d.body).find((n) => n.tagName === 'input').value = 'disk1';
  await press(button(d.body, 'Take it out'));
  if (!posted.some((x) => x === '/unmirror {"name":"disk1","which":"sdb1","typed":"disk1"}')) problems.push('stopping: ' + posted.join('; '));
  pg.stop && pg.stop();
  pg = await mountWith(disk1({ mirror: true, op: 'balance', copied: 34 }));
  const pill = shown(pg.card).find((n) => /\bpill\b/.test(cls(n)) && /copying/.test(n.textContent));
  if (!pill || pill.textContent !== 'copying, 34%' || !/\bbusy\b/.test(cls(pill))) problems.push('copying: ' + (pill && pill.textContent));
  if (button(pg.card, 'Stop mirroring…')) problems.push('stopping is offered while it copies');

  pg.stop && pg.stop();
  // The note (review, 1.119.0): a disk being taken out; work given up on; held from the other disk.
  pg = await mountWith(disk1({ mirror: true, op: 'balance', copied: 60, unmirror: 'sdb1',
    devices: [{ part: 'sda1', disk: 'sda', bytes: 234 }, { part: 'sdb1', disk: 'sdb', bytes: 64 }] }));
  if (!/Taking \/dev\/sdb1 out of the mirror\. Don’t unplug either disk until this is done/.test(texts(pg.card))) {
    problems.push('taking a disk out isn’t said: ' + texts(pg.card));
  }
  pg.stop && pg.stop();
  pg = await mountWith(disk1({ mirror: true, stopped: 'Copying onto both disks didn’t finish after 3 tries', recheck: true,
    devices: [{ part: 'sda1', disk: 'sda', bytes: 234 }, { part: 'sdb1', disk: 'sdb', bytes: 64 }] }));
  t = texts(pg.card);
  if (!/didn’t finish after 3 tries\./.test(t) || !/Every file is checked shortly/.test(t)) problems.push('given up, and the check to come: ' + t);
  // Second review: what was given up on is tried again when asked.
  if (!button(pg.card, 'Try again')) problems.push('work given up on offers no "Try again"');
  else {
    await press(button(pg.card, 'Try again'));
    if (!posted.some((x) => x === '/tryagain {"name":"disk1"}')) problems.push('trying again: ' + posted.join('; '));
  }
  pg.stop && pg.stop();
  // Plugged in again while in use: restart to take it back.
  pg = await mountWith(disk1({ mirror: true, missing: 1, back: 'sdb1' }));
  if (!/The missing disk is plugged in again \(\/dev\/sdb1\)\. Restart this device to take it back/.test(texts(pg.card))) {
    problems.push('a disk back isn’t said: ' + texts(pg.card));
  }
  if (button(pg.card, 'Try again') || button(pg.card, 'Use this disk anyway…')) problems.push('a disk back offers Try again or Use anyway');
  pg.stop && pg.stop();
  // Held because udev could not tell the disks apart: nothing to choose.
  pg = await mountWith(disk1({ mounted: false, mirror: true, held: 'the disk here couldn’t be told apart from the other' }));
  if (button(pg.card, 'Use this disk anyway…')) problems.push('"Use this disk anyway" where it wouldn’t help');
  pg.stop && pg.stop();
  pg = await mountWith(disk1({ mounted: false, mirror: true, held: 'it was last used from its other disk alone', held_other: true }));
  if (!/disk1 isn’t mounted: it was last used from its other disk alone\./.test(texts(pg.card))) problems.push('held: ' + texts(pg.card));
  if (!button(pg.card, 'Use this disk anyway…')) problems.push('held from the other disk offers no "Use this disk anyway…"');
  else {
    await press(button(pg.card, 'Use this disk anyway…'));
    d = pg.drawer();
    if (!/Anything written to the other disk since then is lost/.test(texts(d.body))) problems.push('the drawer says: ' + texts(d.body));
    walk(d.body).find((n) => n.tagName === 'input').value = 'disk1';
    await press(button(d.body, 'Use this disk'));
    if (!posted.some((x) => x === '/unhold {"name":"disk1","typed":"disk1"}')) problems.push('using it anyway: ' + posted.join('; '));
  }

  // Accounts for shares only are on the Accounts page now (1.120.0): not here, and said where -- in how to open the shares.
  t = texts(pg.root);
  if (/Accounts for shares only/.test(t) || button(pg.root, 'Add one')) problems.push('the NAS page still keeps accounts for shares only');
  const how = shown(pg.root).find((n) => n.tagName === 'button' && /How to open them/.test(texts(n)));
  if (how) await press(how);
  if (!how || !/made on the Accounts page/.test(texts(pg.drawer().body))) problems.push('the NAS page doesn’t say where accounts for shares only are made');
  pg.stop && pg.stop();

  if (problems.length) {
    console.error(`  FAIL the NAS page's mirrors: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   a disk is mirrored, a missing one replaced or let go, a mirror stopped, held and tried again; accounts for shares only are on the Accounts page');
  }
} catch (err) {
  console.error(`  FAIL the NAS page's mirrors can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* THE NAS AND APPS PAGES' LOOK, 1.117.0 (the operator's review of 1.116.3).
 *
 * A disk mounted whole is on its own row, with the hardware it is on in its
 * drawer, and not again under Plugged in. How full is a bar. Eject is beside
 * its state, and what comes before it is said as the steps that do it.
 * Format... is red. The shares' addresses each have a Copy. Paths are mono
 * and words are not. No drawer ends in a ruled footer. An app's ports share
 * one "open to your local networks only". Since 1.176.0 (the old page and
 * its cards went) all of it in the drawers the rows open.
 */
try {
  const nasUI = await import('../modules/nas-linux/ui/index.js');
  const appsUI = await import('../modules/apps-linux/ui/index.js');
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const shown = (root) => {
    const out = [];
    (function w(n) { if (!n || n.hidden) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const texts = (n) => shown(n).map((k) => k.textContent).join(' | ');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({});
    for (const fn of (b._on && b._on.click) || []) await fn({});
  };
  const problems = [];
  const copied = [];
  let drawer = null;
  const mountPage = async (bundle, payload) => {
    const root = el('div', {});
    const c = ctx(root);
    c.host = () => 'nas.local';
    c.core = async () => ({});
    c.copy = async (t) => { copied.push(t); return true; };
    c.api = async (path) => (String(path) === '/state' || String(path) === '/catalogue' ? payload : {});
    c.drawer = { open: (title, build) => { drawer = { title, body: el('div', {}) }; build(drawer.body); }, close: () => { drawer = null; } };
    const stop = await bundle.default(c);
    await new Promise((r) => setTimeout(r, 30));
    return { root, stop };
  };
  // A row by its name, pressed: the drawer it opens.
  const openRow = async (root, name) => {
    const row = shown(root).find((n) => /\bslrow\b/.test(cls(n)) && walk(n).some((k) => /\bslname\b/.test(cls(k)) && k.textContent === name));
    if (!row) throw new Error('no row for ' + name + ': ' + texts(root));
    drawer = null;
    await press(row);
    if (!drawer) throw new Error('the row for ' + name + ' opens nothing');
    return drawer.body;
  };
  const nas = await mountPage(nasUI, { can_manage: true, accounts: [],
    mounts: [{ name: 'disk1', at: '/srv/disk1', fstype: 'btrfs', writable: true, mounted: true,
      apps: ['Jellyfin'], bytes: 100, free: 20 }],
    shares: [{ name: 'Films', path: '/srv/disk1/Films', access: {}, disk: 'disk1', mounted: true, writable: true }],
    disks: [
      { name: 'sda', usb: true, bytes: 234, serial: 'S1', parts: [{ name: 'sda1', fstype: 'btrfs', bytes: 234, panel: 'disk1' }] },
      { name: 'sdb', usb: true, bytes: 64, parts: [{ name: 'sdb1', fstype: 'exfat', bytes: 64, can_mount: true }] },
      { name: 'mmcblk1', system: true, bytes: 119, parts: [{ name: 'mmcblk1p1', fstype: 'vfat', bytes: 5, mounted: '/boot/firmware' }] },
    ] });
  const titles = shown(nas.root).filter((n) => /\bslname\b/.test(cls(n))).map((n) => n.textContent);
  if (titles.includes('USB disk, 234B')) problems.push('a disk mounted whole is listed again under Plugged in: ' + titles.join(', '));
  if (!titles.includes('USB disk, 64B') || !titles.includes('SD card, 119B')) problems.push('disks aren’t named in words: ' + titles.join(', '));
  // The disk's drawer: its words as read, the spans of one sentence run together.
  const md = await openRow(nas.root, 'disk1');
  const all = shown(md);
  const t = texts(md);
  const tr = t.replace(/ \| /g, '');
  if (!/On the USB disk, 234B: \/dev\/sda, serial S1/.test(tr)) problems.push('the disk’s drawer doesn’t say the hardware it is on: ' + t);
  const fill = all.find((n) => /\bmeterfill\b/.test(cls(n)));
  if (!fill || fill.style.width !== '80%' || !/\bwarm\b/.test(cls(fill))) problems.push('how full isn’t a bar: ' + (fill && fill.style.width));
  if (!/Before it can be ejected:/.test(t) || !/move Jellyfin’s folders and data off it/.test(t)
    || !/stop sharing Films\. Open it and choose Stop sharing\./.test(tr)) {
    problems.push('the steps before Eject aren’t said: ' + t);
  }
  const eject = all.find((n) => n.tagName === 'button' && n.textContent === 'Eject');
  const head = all.find((n) => /\bnsstate\b/.test(cls(n)) && walk(n).includes(eject));
  if (!eject || !eject.disabled || !head) problems.push('Eject isn’t beside the disk’s state, held while something is on it');
  if (all.some((n) => /\bfwactions\b/.test(cls(n)))) problems.push('the disk’s drawer ends in a ruled footer');
  const mono = all.filter((n) => /\binpath\b/.test(cls(n))).map((n) => n.textContent);
  const dd = await openRow(nas.root, 'USB disk, 64B');
  const fmtBtn = shown(dd).find((n) => n.tagName === 'button' && n.textContent === 'Format…');
  const fhead = shown(dd).find((n) => /\bnsstate\b/.test(cls(n)) && walk(n).includes(fmtBtn));
  if (!fmtBtn || !/\bdanger\b/.test(cls(fmtBtn)) || !fhead) problems.push('Format… isn’t red, beside the disk’s state: ' + (fmtBtn && cls(fmtBtn)));
  mono.push(...shown(dd).filter((n) => /\binpath\b/.test(cls(n))).map((n) => n.textContent));
  if (!mono.includes('/srv/disk1') || !mono.includes('/dev/sdb') || !mono.includes('/dev/sdb1')) {
    problems.push('the paths aren’t mono: ' + mono.join(', '));
  }
  if ([...all, ...shown(dd)].some((n) => /\binpath\b/.test(cls(n)) && /btrfs|in use|serial/.test(n.textContent))) problems.push('words are drawn mono');
  const hd = await openRow(nas.root, 'How to open them');
  const copy = shown(hd).filter((n) => n.tagName === 'button' && n.textContent === 'Copy');
  // Windows, a Mac, and Linux (1.169.0).
  if (copy.length !== 3) problems.push(copy.length + ' Copy buttons for the shares’ addresses, not 3');
  if (!shown(hd).some((n) => /These work at home\. From anywhere else, connect with the VPN first\./.test(n.textContent || ''))) problems.push('how to open them doesn’t say the shares are reached at home');
  else if (copy.length) {
    await press(copy[0]);
    if (copied[0] !== '\\\\nas.local') problems.push('Copy copied ' + copied[0]);
  }
  nas.stop && nas.stop();

  const apps = await mountPage(appsUI, { can_manage: true, can_control: true, arch: 'arm64', apps: [
    { id: 'syncthing', name: 'Syncthing', installed: false, offered: true, version: '2.1.5', category: 'files',
      summary: 'Keeps a folder in step.', about: 'About it.', user: 'panel-syncthing', addon: 'syncthing', first_run: true,
      ports: [{ name: 'web', web: true, proto: 'tcp', port: 8384 }, { name: 'syncing', proto: 'tcp', port: 22000 },
        { name: 'syncing (QUIC)', proto: 'udp', port: 22000 }],
      folders: [{ id: 'f', label: 'The folder it keeps in step', write: true }] }] });
  const ed = await openRow(apps.root, 'Syncthing');
  const at = texts(ed);
  const said = (at.match(/open to your local networks only/g) || []).length;
  if (said !== 1) problems.push('an app’s ports say "open to your local networks only" ' + said + ' times: ' + at);
  if (!/3 ports, open to your local networks only, once its password is set:/.test(at) || !/TCP 8384/.test(at)) {
    problems.push('the ports aren’t listed under what they share: ' + at);
  }
  // Install at the drawer's foot, with its actions (1.169.0's drawer; the old card had it in its head).
  const inst = shown(ed).find((n) => n.tagName === 'button' && n.textContent === 'Install');
  const afoot = shown(ed).find((n) => /\bcardacts\b/.test(cls(n)) && walk(n).includes(inst));
  if (!inst || !afoot) problems.push('Install isn’t in the catalogue drawer’s actions');
  if (shown(ed).some((n) => /\bfwactions\b/.test(cls(n)))) problems.push('a drawer on the Apps page ends in a ruled footer');
  apps.stop && apps.stop();

  if (problems.length) {
    console.error(`  FAIL the NAS and Apps pages' look: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   a disk is shown once, its drawer: how full is a bar, Eject says its steps; Format is red, addresses copy, ports said once');
  }
} catch (err) {
  console.error(`  FAIL the NAS and Apps pages' look can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* THE APPS PAGE, driven (1.109.0; design/appliances.md, decisions 72-75).
 *
 * An installed app's card says it is answering and offers Stop, not Start;
 * the catalogue offers Install for an app certified here and says why for
 * one that is not; Install opens the drawer, refuses two passwords that
 * differ without asking the broker, and sends the folders and the account;
 * a running job's steps are shown. Each app is a row that opens its drawer,
 * where its card is (1.176.0: the old page and its cards went).
 */
try {
  const bundle = await import('../modules/apps-linux/ui/index.js');
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const shown = (root) => {
    const out = [];
    (function w(n) { if (!n || n.hidden) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const texts = (n) => shown(n).map((k) => k.textContent).join(' | ');
  const buttons = (n) => shown(n).filter((k) => k.tagName === 'button');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({});
    for (const fn of (b._on && b._on.click) || []) await fn({});
  };
  const jellyfin = { id: 'jellyfin', name: 'Jellyfin', version: '12.1', category: 'media', summary: 'Films',
    about: 'About Jellyfin', user: 'panel-jellyfin', web_port: 8096, first_run: true, addon: 'jellyfin',
    ports: [{ name: 'web', proto: 'tcp', port: 8096, scope: 'local', web: true }],
    folders: [{ id: 'media', label: 'Your films', default: '/srv/media', at: '/media' }],
    defaults: { media: '/srv/media' }, offered: true, installed: true, installed_version: '12.1', update: false,
    folders_now: { media: '/srv/films' }, on: true, unit: 'active', answering: true, set_up: true,
    addon_state: { connected: true, connected_as: 'admin', answering: true, set_up: true } };
  const syncthing = { id: 'syncthing', name: 'Syncthing', version: '2.1.5', category: 'files', summary: 'Sync',
    about: 'About Syncthing', user: 'panel-syncthing', web_port: 8384, first_run: true, addon: 'syncthing', size: 18651865,
    ports: [{ name: 'web', proto: 'tcp', port: 8384, scope: 'local', web: true },
      { name: 'sync', proto: 'tcp', port: 22000, scope: 'local' }],
    folders: [{ id: 'sync', label: 'The folder it keeps in step', default: '/srv/sync', at: '/var/syncthing/Sync', write: true }],
    defaults: { sync: '/srv/sync' }, offered: true, installed: false };
  const catalogue = (extra) => Object.assign({ arch: 'arm64', can_manage: true, can_control: true,
    apps: [jellyfin, syncthing], disks: [{ mount: '/', device: '/dev/sda1', total: 100, avail: 50 }] }, extra);
  let drawer = null;
  const asked = [];
  const mountWith = async (payload, host) => {
    const root = el('div', {});
    const c = ctx(root);
    if (host) c.host = () => host;
    c.api = async (path, opts) => {
      asked.push(((opts && opts.method) || 'GET') + ' ' + path + ' ' + JSON.stringify((opts && opts.body) || ''));
      if (String(path) === '/catalogue') return payload;
      if (String(path) === '/sessions') return { connected: true, sessions: [] };
      return { ok: true };
    };
    c.drawer = {
      open: (title, build) => { drawer = { title, body: el('div', {}) }; build(drawer.body); },
      close: () => { drawer = null; },
    };
    const stop = await bundle.default(c);
    await new Promise((r) => setTimeout(r, 30));
    return { root, stop };
  };
  // An app's row, pressed: the drawer it opens (its card), or null when there is no row.
  const openRow = async (root, name) => {
    const row = shown(root).find((n) => /\baprow\b/.test(String((n.attrs && n.attrs.class) || ''))
      && walk(n).some((k) => /\bslname\b/.test(String((k.attrs && k.attrs.class) || '')) && k.textContent === name));
    if (!row) return null;
    drawer = null;
    await press(row);
    return drawer && drawer.body;
  };
  const problems = [];
  const { root, stop } = await mountWith(catalogue({}));
  const card = await openRow(root, 'Jellyfin');
  if (!card || drawer.title !== 'Jellyfin') throw new Error('Jellyfin\u2019s row opens ' + (drawer && drawer.title) + ': ' + texts(root));
  const t = texts(card);
  if (oldWays(root).length) problems.push('a way to the old page: ' + oldWays(root));
  if (!/Answering at http:\/\/[^ ]*:8096/.test(t)) problems.push('the installed app doesn’t say where it answers');
  // Managing another panel: the app answers at that panel's address (1.114.0).
  {
    const other = await mountWith(catalogue({}), '192.168.1.105');
    const oc = (await openRow(other.root, 'Jellyfin')) || other.root;
    if (!/Answering at http:\/\/192\.168\.1\.105:8096/.test(texts(oc))) {
      problems.push('an app on a managed panel is said to answer at this one: ' + texts(oc).match(/Answering at \S+/));
    }
    if (typeof other.stop === 'function') other.stop();
  }
  if (!/\/srv\/films/.test(t)) problems.push('its folder isn’t shown');
  const names = buttons(card).map((b) => b.textContent);
  if (!names.includes('Stop') || names.includes('Start')) problems.push('buttons of a running app: ' + names.join(','));
  const remove = buttons(card).find((b) => b.textContent === 'Remove Jellyfin\u2026');
  if (!remove || !/danger/.test(remove.className)) problems.push('Remove doesn’t look destructive');
  const entryCard = await openRow(root, 'Syncthing');
  const install = entryCard && buttons(entryCard).find((b) => b.attrs['aria-label'] === 'Install Syncthing');
  if (!install) throw new Error('Syncthing isn’t offered: ' + names.join(',') + ' / ' + texts(entryCard || root).slice(0, 600));
  await press(install);
  if (!drawer || drawer.title !== 'Install Syncthing 2.1.5') throw new Error('Install opened ' + (drawer && drawer.title));
  const inputs = walk(drawer.body).filter((n) => n.tagName === 'input');
  const [folder, user, pass, again] = inputs;
  if (inputs.length !== 4 || folder.value !== '/srv/sync') problems.push('the install form: ' + inputs.map((i) => i.value).join(','));
  user.value = 'anna';
  pass.value = 'correct horse battery';
  again.value = 'correct horse batterx';
  const go = buttons(drawer.body).find((b) => b.textContent === 'Install');
  asked.length = 0;
  await press(go);
  if (asked.some((a) => a.startsWith('POST /install'))) problems.push('two different passwords were sent');
  if (!/don’t match|not the same/.test(texts(drawer.body))) problems.push('two different passwords were not said');
  again.value = 'correct horse battery';
  await press(go);
  const sent = asked.find((a) => a.startsWith('POST /install'));
  if (!sent || !/"folders":\{"sync":"\/srv\/sync"\}/.test(sent) || !/"account":\{"user":"anna","password":"correct horse battery"\}/.test(sent)) {
    problems.push('install sent ' + sent);
  }
  if (drawer) problems.push('the drawer stayed open after the install started');
  if (typeof stop === 'function') stop();

  // Not certified here: shown, not offered. A job running: its steps shown.
  const running = { id: '9', app: 'syncthing', name: 'Syncthing', action: 'install', state: 'running',
    steps: [{ text: 'Downloading and setting up Syncthing 2.1.5', state: 'running', detail: 'Copying blob' },
      { text: 'Starting Syncthing', state: 'pending' }] };
  const second = await mountWith(catalogue({ apps: [jellyfin, Object.assign({}, syncthing, { offered: false })], job: running }));
  const t2 = texts(second.root);
  const unc = (await openRow(second.root, 'Syncthing')) || el('div', {});
  if (buttons(unc).some((b) => b.attrs['aria-label'] === 'Install Syncthing')) problems.push('an uncertified app is offered');
  if (!/Not offered here yet, because it hasn’t been tested on this kind of device \(arm64\)/.test(texts(unc))) problems.push('an uncertified app doesn’t say why: ' + texts(unc));
  if (!/Installing Syncthing/.test(t2) || !/Copying blob/.test(t2) || !/Starting Syncthing/.test(t2)) problems.push('the job isn’t shown: ' + t2);
  if (typeof second.stop === 'function') second.stop();
  // A failed install put right since -- its password set from its card -- is not news.
  const failedJob = Object.assign({}, running, { state: 'failed', problem: 'Syncthing isn’t answering',
    finished: new Date().toISOString() });
  const mended = await mountWith(catalogue({ job: failedJob, apps: [jellyfin, Object.assign({}, syncthing,
    { installed: true, set_up: true, on: true, unit: 'active', answering: true, installed_version: '2.1.5', folders_now: { sync: '/srv/sync' } })] }));
  if (/isn’t answering/.test(texts(mended.root))) problems.push('a failure put right since is still shown');
  if (!/^ ?\|? ?Self-hosted\b/.test(texts(mended.root).replace(/^[ |]+/, '')) && !/\| Self-hosted \|/.test(texts(mended.root))) problems.push('the page isn’t called Self-hosted: ' + texts(mended.root).slice(0, 120));
  if (typeof mended.stop === 'function') mended.stop();
  const unmended = await mountWith(catalogue({ job: failedJob }));
  if (!/isn’t answering/.test(texts(unmended.root))) problems.push('a failed install isn’t shown');
  if (typeof unmended.stop === 'function') unmended.stop();
  // TREK (1.121.0): its first administrator, an email and a password to TREK's rules, sent with the install.
  const trek = { id: 'trek', name: 'TREK', version: '4.1.1', category: 'tools', summary: 'Trips', about: 'About TREK',
    user: 'panel-trek', web_port: 3000, first_run: true, addon: 'trek', size: 1,
    ports: [{ name: 'web', proto: 'tcp', port: 3000, scope: 'local', web: true }], folders: [], defaults: {},
    offered: true, installed: false };
  const tp = await mountWith(catalogue({ apps: [jellyfin, trek] }));
  const tcard = await openRow(tp.root, 'TREK');
  const ti = tcard && buttons(tcard).find((b) => b.attrs['aria-label'] === 'Install TREK');
  if (!ti) problems.push('TREK isn’t offered');
  else {
    await press(ti);
    const tt = texts(drawer.body);
    if (!/Email of its first administrator/.test(tt) || !/with upper and lower case letters, a digit and a sign/.test(tt)
      || !/panel only keeps the email/.test(tt)) problems.push('TREK\'s drawer says: ' + tt);
    const [u, p1, p2] = walk(drawer.body).filter((n) => n.tagName === 'input');
    u.value = 'anna@example.org';
    p1.value = 'Correct-Horse-1';
    p2.value = 'Correct-Horse-1';
    asked.length = 0;
    await press(buttons(drawer.body).find((b) => b.textContent === 'Install'));
    if (!asked.some((x) => x.startsWith('POST /install') && x.includes('"account":{"user":"anna@example.org","password":"Correct-Horse-1"}'))) {
      problems.push('TREK\'s install sent ' + asked.join('; '));
    }
  }
  if (typeof tp.stop === 'function') tp.stop();
  const tdone = await mountWith(catalogue({ apps: [Object.assign({}, trek, { installed: true, on: true, unit: 'active',
    answering: true, set_up: true, installed_version: '4.1.1', folders_now: {}, addon_state: { set_up: true, user: 'anna@example.org' } })] }));
  const tdc = (await openRow(tdone.root, 'TREK')) || tdone.root;
  if (!/Answering at http:\/\/[^ ]*:3000 on your local networks\. Its first administrator is anna@example\.org\./.test(texts(tdc))) {
    problems.push('TREK installed says: ' + texts(tdc).slice(0, 400));
  }
  if (typeof tdone.stop === 'function') tdone.stop();
  /* Yuvomi (1.231.0): a name and a password for its first administrator,
   * under Household, sent with the install. */
  const yuvomi = { id: 'yuvomi', name: 'Yuvomi', version: '2.101.1', category: 'household', summary: 'The family planner', about: 'About Yuvomi',
    user: 'panel-yuvomi', web_port: 3010, first_run: true, addon: 'yuvomi', size: 1,
    ports: [{ name: 'web', proto: 'tcp', port: 3010, scope: 'local', web: true }], folders: [], defaults: {},
    offered: true, installed: false };
  const yp = await mountWith(catalogue({ apps: [trek, yuvomi] }));
  if (!/Yuvomi \| Household/.test(texts(yp.root))) problems.push('Yuvomi isn’t under Household: ' + texts(yp.root).slice(0, 300));
  const ycard = await openRow(yp.root, 'Yuvomi');
  const yi = ycard && buttons(ycard).find((b) => b.attrs['aria-label'] === 'Install Yuvomi');
  if (!yi) problems.push('Yuvomi isn’t offered');
  else {
    await press(yi);
    const yt = texts(drawer.body);
    if (!/Name of its first administrator/.test(yt) || !/only keeps the name/.test(yt) || !/adds the rest of the family/.test(yt)) {
      problems.push('Yuvomi\'s drawer says: ' + yt);
    }
    const [u, p1, p2] = walk(drawer.body).filter((n) => n.tagName === 'input');
    u.value = 'robin';
    p1.value = 'Correct horse 1';
    p2.value = 'Correct horse 1';
    asked.length = 0;
    await press(buttons(drawer.body).find((b) => b.textContent === 'Install'));
    if (!asked.some((x) => x.startsWith('POST /install') && x.includes('"account":{"user":"robin","password":"Correct horse 1"}'))) {
      problems.push('Yuvomi\'s install sent ' + asked.join('; '));
    }
  }
  if (typeof yp.stop === 'function') yp.stop();
  const ydone = await mountWith(catalogue({ apps: [Object.assign({}, yuvomi, { installed: true, on: true, unit: 'active',
    answering: true, set_up: true, installed_version: '2.101.1', folders_now: {}, addon_state: { set_up: true, user: 'robin' } })] }));
  const ydc = (await openRow(ydone.root, 'Yuvomi')) || ydone.root;
  if (!/Answering at http:\/\/[^ ]*:3010 on your local networks\. Its first administrator is robin\./.test(texts(ydc))) {
    problems.push('Yuvomi installed says: ' + texts(ydc).slice(0, 400));
  }
  if (typeof ydone.stop === 'function') ydone.stop();
  if (problems.length) {
    console.error(`  FAIL the Apps page: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the Apps page shows its apps in their drawers, offers only what is certified, and installs through the drawer');
  }
} catch (err) {
  console.error(`  FAIL the Apps page can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* CONTAINERS, FOLDED INTO APPS (1.112.0; design/appliances.md, decision 80).
 *
 * Containers is hidden: no row on the Modules page and no menu entry.
 * Apps' row carries Podman -- missing, and installed with it -- without
 * naming Containers, and offers no bundle (it has no packages of its
 * own). Status is one page with System's figures and, while Containers
 * is on, a section for it; the menu's Status stays in Device.
 */
try {
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  let containersOn = true;
  const list = () => ({ modules: [
    { id: 'sys', name: 'System', base: true, enabled: true, available: true, why: 'base',
      ui: 'index.js', nav: { section: 'device', label: 'Status', order: 10 } },
    { id: 'containers', name: 'Containers', hidden: true, enabled: containersOn, available: containersOn,
      why: 'chosen', ui: 'index.js', packages: ['podman'], missing: ['podman'], nav: { section: 'apps', order: 90 } },
    { id: 'apps', name: 'Self-hosted', requires: ['containers'], enabled: false, available: false, why: 'default',
      missing: ['podman'], download_size: 30000000, ui: 'index.js', nav: { section: 'apps', order: 80 } },
    // On, and missing what an update added to it (1.116.1).
    { id: 'nas', name: 'NAS', enabled: true, available: true, why: 'chosen', packages: ['gdisk', 'samba'],
      missing: ['samba'], ui: 'index.js', nav: { section: 'storage', order: 10 } },
  ] });
  globalThis.fetch = async (path) => {
    let body = {};
    if (String(path) === '/api/modules') body = list();
    if (String(path) === '/api/modules/job') body = { job: null };
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' },
      json: async () => body, text: async () => text };
  };
  const tick = () => new Promise((r) => setTimeout(r, 30));
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  /* A module's row opens its drawer, whose body stands for the row (1.176.0:
   * the old page's rows, with their buttons on the page, went). */
  const rowOf = (root, name) => {
    const r = walk(root).find((n) => /\bmorow\b/.test(cls(n)) && walk(n).some((k) => /\bslname\b/.test(cls(k)) && k.textContent === name));
    if (!r) return undefined;
    if (typeof r.onclick === 'function') r.onclick({});
    for (const fn of (r._on && r._on.click) || []) fn({});
    return document.querySelector('.drawer-body');
  };
  const texts = (n) => walk(n).map((k) => k.textContent).join(' | ');
  const buttons = (n) => walk(n).filter((k) => k.tagName === 'button');
  const problems = [];
  try {
    const main = el('div', {});
    app.modulesView(main);
    await tick();
    if (rowOf(main, 'Containers')) problems.push('Containers has a row of its own');
    const apps = rowOf(main, 'Self-hosted');
    if (!apps) throw new Error('no Self-hosted row');
    if (!/Needs podman, which isn’t installed yet/.test(texts(apps))) problems.push('the Apps row doesn’t say Podman is missing: ' + texts(apps));
    if (/Needs the Containers/.test(texts(apps))) problems.push('the Apps row names the hidden Containers');
    if (!buttons(apps).some((b) => b.textContent === 'Install and enable')) problems.push('the Apps row offers no install');
    if (buttons(apps).some((b) => /bundle/.test(b.textContent))) problems.push('the Apps row offers a bundle, which would carry no Podman');
    const nasRow = rowOf(main, 'NAS');
    if (!nasRow || !buttons(nasRow).some((b) => b.textContent === 'Install what it needs')
      || !/Needs gdisk and samba\. samba isn’t installed yet/.test(texts(nasRow))) {
      problems.push('a module that is on doesn’t offer what it lacks: ' + (nasRow && texts(nasRow)));
    }

    // In Settings (1.154.0), once, under This machine -- not where Containers' manifest would put it.
    const rail = el('div', {});
    await app.settingsView(rail);
    const hrefs = walk(rail).map((n) => n.attrs && n.attrs.href).filter(Boolean);
    if (hrefs.includes('#m/containers')) problems.push('the menu has Containers');
    if (hrefs.filter((h) => h === '#m/sys').length !== 1) problems.push('the menu has Status ' + hrefs.filter((h) => h === '#m/sys').length + ' times');
    const seq = walk(rail).map((n) => (cls(n) === 'slhead' ? 'H:' + n.textContent : n.attrs && n.attrs.href))
      .filter(Boolean);
    const at = seq.indexOf('#m/sys');
    const headBefore = seq.slice(0, at).reverse().find((x) => String(x).startsWith('H:'));
    if (headBefore !== 'H:This machine') problems.push('Status is under ' + headBefore);

    // Status, with a section for Containers while it is on (1.165.0; the old page went at 1.176.0).
    const statusOf = async (hash = '#m/sys') => {
      globalThis.location.hash = hash;
      try { window.listeners.hashchange(); } catch { /* the shell's render */ }
      await tick(); await tick();
      return document.querySelector('.main');
    };
    let page = await statusOf();
    const contSec = () => walk(page).find((n) => /\bstcontainers\b/.test(cls(n)));
    if (!contSec() || contSec().hidden) problems.push('Status has no Containers while it is on');
    containersOn = false;
    app.refreshModules();
    await tick();
    page = await statusOf();
    if (!contSec() || !contSec().hidden) problems.push('Status has Containers while it is off');
    if (/switched off|disabled/i.test(texts(page))) problems.push('Status says Containers is off: ' + texts(page));
    // Containers, in its drawer on Status, heads itself as a section: an h3.
    for (const [name, want] of [['containers-linux', 'h3:Containers']]) {
      const ui = await import('../modules/' + name + '/ui/index.js');
      const root = el('div', {});
      const c = ctx(root);
      c.embedded = true;
      const stop = await ui.default(c);
      await tick();
      if (typeof stop === 'function') stop();
      const heads = walk(root).filter((n) => /^h[1-3]$/.test(n.tagName)).map((n) => n.tagName + ':' + n.textContent).join();
      if (heads !== want) problems.push(name + ' as a section heads itself ' + JSON.stringify(heads));
    }
    globalThis.location.hash = '#about';
    try { window.listeners.hashchange(); } catch { /* cleanup */ }
    await tick();
  } catch (err) {
    problems.push(err.stack);
  } finally {
    globalThis.fetch = savedFetch;
  }
  if (problems.length) {
    console.error(`  FAIL Containers folded into Apps: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   Containers has no row or menu entry; Apps carries Podman; Status holds its section while it is on');
  }
} catch (err) {
  console.error(`  FAIL Containers folded into Apps can’t be driven: ${err.message}`);
  failed++;
}

/* ROUTER AS ONE MODULE, driven (1.96.0; design/appliances.md, decisions
 * 4, 13, 14).
 *
 * The Modules page has one Router row (DNS and DHCP are part of it); the
 * Firewall has no Disable while Router needs it; switching Router off asks
 * what the LAN port becomes and sends the answer. With Router off, Home
 * loses its router cards, the Network page its LAN devices and sharing,
 * and the Firewall page shows its automatic rules and no port forwards.
 */
try {
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  let routerOn = true;
  const list = () => ({ modules: [
    { id: 'fw', name: 'Firewall', enabled: true, available: true, why: 'chosen', nav: { order: 10 } },
    { id: 'router', name: 'Router', group: true, requires: ['fw'], packages: ['dnsmasq'], missing: [],
      enabled: routerOn, available: true, why: 'chosen', nav: { order: 30 },
      effect: 'Devices on the LAN (eth1) stop getting addresses.' },
    { id: 'dns', name: 'DNS', part_of: 'router', enabled: routerOn, available: routerOn, why: 'chosen', nav: { order: 40 } },
    { id: 'dhcp', name: 'DHCP', part_of: 'router', enabled: routerOn, available: routerOn, why: 'chosen', nav: { order: 50 } },
    { id: 'net', name: 'Network', base: true, enabled: true, available: true, why: 'base', nav: { order: 20 } },
  ] });
  const asked = [];
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    asked.push(method + ' ' + path + ' ' + ((init && init.body) || ''));
    let body = {};
    if (String(path) === '/api/modules') body = list();
    if (String(path) === '/api/modules/job') body = { job: null };
    if (String(path) === '/api/modules/router' && method === 'POST') { routerOn = false; body = { ok: true, changed: true }; }
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' },
      json: async () => body, text: async () => text };
  };
  const tick = () => new Promise((r) => setTimeout(r, 30));
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  /* A module's row opens its drawer, whose body stands for the row (1.176.0:
   * the old page's rows, with their buttons on the page, went). */
  const rowOf = (root, name) => {
    const r = walk(root).find((n) => /\bmorow\b/.test(cls(n)) && walk(n).some((k) => /\bslname\b/.test(cls(k)) && k.textContent === name));
    if (!r) return undefined;
    if (typeof r.onclick === 'function') r.onclick({});
    for (const fn of (r._on && r._on.click) || []) fn({});
    return document.querySelector('.drawer-body');
  };
  const buttons = (n) => walk(n).filter((k) => k.tagName === 'button');
  const texts = (n) => walk(n).map((k) => k.textContent).join(' | ');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({});
    for (const fn of (b._on && b._on.click) || []) await fn({});
  };
  const leave = async () => { try { window.listeners.hashchange(); } catch { /* cleanup ran */ } await tick(); };
  const problems = [];
  try {
    const main = el('div', {});
    app.modulesView(main);
    await tick();
    if (rowOf(main, 'DNS') || rowOf(main, 'DHCP')) problems.push('DNS or DHCP has a row of its own');
    let router = rowOf(main, 'Router');
    if (!router) throw new Error('no Router row');
    if (!/Includes DNS and DHCP/.test(texts(router))) problems.push('the Router row doesn’t say what it includes');
    if (!/Needs the Firewall/.test(texts(router))) problems.push('the Router row doesn’t say it needs the Firewall');
    // One drawer: the Firewall's opened over Router's, then Router's again.
    const fw = rowOf(main, 'Firewall');
    if (!/Router needs it/.test(texts(fw))) problems.push('the Firewall row doesn’t say Router needs it');
    if (buttons(fw).some((b) => b.textContent === 'Disable')) problems.push('the Firewall can be disabled under Router');
    router = rowOf(main, 'Router');

    await press(buttons(router).find((b) => b.textContent === 'Disable'));
    await tick();
    let r = rowOf(main, 'Router');
    if (!/What should the LAN port become/.test(texts(r))) throw new Error('switching Router off doesn’t ask about the LAN port');
    const go = buttons(r).find((b) => b.textContent === 'Disable Router');
    if (!go || !go.disabled) problems.push('Router can be switched off before the LAN port question is answered');
    const dhcp = walk(r).find((k) => k.tagName === 'input' && k.attrs.type === 'radio' && k.attrs.value === 'dhcp');
    dhcp.checked = true;
    dhcp.onchange({});
    await tick();
    r = rowOf(main, 'Router');
    const go2 = buttons(r).find((b) => b.textContent === 'Disable Router');
    if (!go2 || go2.disabled) throw new Error('answering the question doesn’t allow switching Router off');
    asked.length = 0;
    await press(go2);
    await tick();
    if (!asked.some((a) => a.startsWith('POST /api/modules/router') && /"enabled":false/.test(a) && /"lan":"dhcp"/.test(a))) {
      problems.push('switching Router off didn’t send the LAN choice (' + asked.join('; ') + ')');
    }
    await leave();

    /* Router off: Home without its router cards is the web tier's now
     * (1.99.0): /api/home offers no card whose `when` module is off --
     * internal/api/home_test.go, TestTheRoutersCardsGoWithRouter. */
  } catch (err) {
    problems.push(err.message);
  } finally {
    globalThis.fetch = savedFetch;
  }

  // The Network page: sharing says "not a router", and the LAN sections go.
  try {
    const net = await import('../modules/net-linux/ui/index.js');
    const root = el('div', {});
    const c = ctx(root);
    c.api = async (path) => (String(path) === '/sharing' ? { router: false, sharing: false } : reply());
    const stop = await net.default(c);
    await new Promise((r) => setTimeout(r, 30));
    if (typeof stop === 'function') stop();
    const head = (t) => walk(root).find((n) => cls(n) === 'panelcard'
      && walk(n).some((k) => k.tagName === 'span' && k.textContent === t));
    if (!head('Sharing') || !head('Sharing').hidden) problems.push('the Network page shows Sharing on a device that isn’t a router');
    if (!head('Devices') || !head('Devices').hidden) problems.push('the Network page shows LAN devices on a device that isn’t a router');
    // By its heading: the Devices card has a column and a tile called Connections too.
    const titled = (t) => walk(root).find((n) => cls(n) === 'panelcard' && n.children[0]
      && walk(n.children[0]).some((k) => k.tagName === 'span' && k.textContent === t));
    if (!titled('Connections') || titled('Connections').hidden) problems.push('the Network page hides Connections on a device that isn’t a router');
    if (!head('Open to the network') || head('Open to the network').hidden) problems.push('the Network page lost Open to the network');
  } catch (err) {
    problems.push('network page: ' + err.message);
  }

  // The Firewall page on a device that is not a router.
  try {
    const fwui = await import('../modules/fw-linux/ui/index.js');
    const root = el('div', {});
    const c = ctx(root);
    c.api = async (path) => (String(path) === '/overview'
      ? { model: { rules: [] }, mode: 'host', hits: {}, managed_table: 'filter',
        live: { nftables: [{ table: { name: 'filter', family: 'inet' } }, { rule: {} }] },
        automatic: [{ id: 'auto_panel', action: 'accept', chain: 'input', proto: 'tcp', port: '443',
          label: 'the panel itself, on every interface' }] }
      : reply());
    const stop = await fwui.default(c);
    await new Promise((r) => setTimeout(r, 30));
    if (typeof stop === 'function') stop();
    // Its groups, by their heading (1.176.0: the old page's cards went).
    const groupNamed = (t) => walk(root).find((n) => /\bfwgroup\b/.test(cls(n)) && walk(n).some((k) => k.textContent === t));
    const auto = groupNamed('Automatic, from what is switched on');
    if (!auto || auto.hidden || !/the panel itself/.test(texts(auto))) problems.push('the automatic rules aren’t shown');
    if (auto && !/coming in/.test(texts(auto))) problems.push('the automatic rules don’t say which way');
    if (!/No rules of your own/.test(texts(root))) problems.push('the empty rules list speaks of chain policies on a device that isn’t a router');
    const fwdTab = walk(root).find((n) => n.tagName === 'button' && n.attrs && n.attrs.role === 'tab' && n.textContent === 'Port forwards');
    if (!fwdTab || !fwdTab.hidden) problems.push('port forwards are offered on a device that isn’t a router');
  } catch (err) {
    problems.push('firewall page: ' + err.message);
  }

  if (problems.length) {
    console.error(`  FAIL router as one module: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   Router is one row that asks about its LAN port, and the pages follow it');
  }
} catch (err) {
  console.error(`  FAIL router as one module can’t be driven: ${err.message}`);
  failed++;
}

/* AN APP'S JOB ON THE MODULES PAGE (1.109.0; review): it is the Apps
 * page's. The Apps row neither shows its failure nor offers a Retry that
 * would reinstall the module, and a removed app is not "Apps was removed". */
{
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  let job = { id: '9', module: 'apps', app: 'syncthing', name: 'Syncthing', action: 'install', state: 'failed',
    problem: 'Syncthing isn’t answering', steps: [{ text: 'Starting Syncthing', state: 'failed' }] };
  globalThis.fetch = async (path) => {
    let body = {};
    if (String(path) === '/api/modules') {
      body = { modules: [
        { id: 'apps', name: 'Self-hosted', requires: [], packages: [], missing: [], enabled: true, available: true,
          why: 'chosen', nav: { order: 80 } },
        { id: 'net', name: 'Network', base: true, enabled: true, available: true, why: 'base', nav: { order: 20 } },
        { id: 'nas', name: 'NAS', requires: [], packages: [], missing: [], enabled: true, available: true,
          why: 'chosen', nav: { order: 85 } },
      ] };
    }
    if (String(path) === '/api/modules/job') body = { job };
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' },
      json: async () => body, text: async () => text };
  };
  const tick = () => new Promise((r) => setTimeout(r, 30));
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  /* A module's row opens its drawer, whose body stands for the row (1.176.0:
   * the old page's rows, with their buttons on the page, went). */
  const rowOf = (root, name) => {
    const r = walk(root).find((n) => /\bmorow\b/.test(cls(n)) && walk(n).some((k) => /\bslname\b/.test(cls(k)) && k.textContent === name));
    if (!r) return undefined;
    if (typeof r.onclick === 'function') r.onclick({});
    for (const fn of (r._on && r._on.click) || []) fn({});
    return document.querySelector('.drawer-body');
  };
  const texts = (n) => walk(n).map((k) => k.textContent).join(' | ');
  const problems = [];
  try {
    const main = el('div', {});
    app.modulesView(main);
    await tick();
    const row = rowOf(main, 'Self-hosted');
    if (!row) throw new Error('no Apps row');
    /* By the menu's sections (1.116.0): these name none, so all three
     * are Network's. */
    const heads = walk(main).filter((n) => /\bmosec\b/.test(cls(n))).map((n) => texts(n));
    if (heads.length !== 1 || !/^Network\b/.test(texts(walk(main).find((n) => /\bmosec\b/.test(cls(n))).children[0]).replace(/^[ |]+/, ''))) problems.push('the sections: ' + JSON.stringify(heads));
    if (/not answering|Retry/.test(texts(row))) problems.push('an app’s failed job shows on the Apps row: ' + texts(row));
    job = Object.assign({}, job, { id: '10', action: 'remove', state: 'done', finished: new Date().toISOString() });
    main.children = [];
    app.modulesView(main);
    await tick();
    if (/Self-hosted was removed/.test(texts(rowOf(main, 'Self-hosted')))) problems.push('a removed app reads as Apps removed');
    job = Object.assign({}, job, { id: '11', action: 'install', state: 'running' });
    main.children = [];
    app.modulesView(main);
    await tick();
    if (!/Syncthing is being installed on the Self-hosted page/.test(texts(rowOf(main, 'Self-hosted')))) problems.push('a running app job isn’t said');
    /* A disk's job (1.115.0) is the NAS page's, as an app's is the Apps
     * page's: no Retry on the NAS row, and not "NAS was installed". */
    job = { id: '12', module: 'nas', disk: 'films', name: 'the disk films', action: 'format', state: 'failed',
      problem: 'formatting /dev/sdb1: busy', steps: [{ text: 'Erasing /dev/sdb', state: 'failed' }] };
    main.children = [];
    app.modulesView(main);
    await tick();
    if (/busy|Retry/.test(texts(rowOf(main, 'NAS')))) problems.push('a disk’s failed job shows on the NAS row: ' + texts(rowOf(main, 'NAS')));
    job = Object.assign({}, job, { id: '13', action: 'mount', state: 'done', finished: new Date().toISOString() });
    main.children = [];
    app.modulesView(main);
    await tick();
    if (/NAS was/.test(texts(rowOf(main, 'NAS')))) problems.push('a mounted disk reads as NAS installed or removed');
    job = Object.assign({}, job, { id: '14', action: 'format', state: 'running' });
    main.children = [];
    app.modulesView(main);
    await tick();
    if (!/the disk films is being formatted on the NAS page/.test(texts(rowOf(main, 'NAS')))) problems.push('a running disk job isn’t said');
  } catch (err) {
    problems.push(err.message);
  } finally {
    globalThis.fetch = savedFetch;
    try { window.listeners.hashchange(); } catch { /* cleanup ran */ }
  }
  if (problems.length) {
    console.error(`  FAIL an app's job on the Modules page: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   an app’s job is the Apps page’s, a disk’s the NAS page’s: the Modules page offers no Retry for them');
  }
}

/* SWITCHING ROUTER ON FOR A DEVICE THAT IS NOT A ROUTER, driven (1.97.0;
 * design/appliances.md, decisions 16-18).
 *
 * Enable on a Router that has no LAN asks which port becomes the LAN (and,
 * for a wired one, its address, 192.168.50.1 offered), cannot be pressed
 * before one is chosen, and sends the choice. Kept, the row asks whether
 * the panel stays reachable from the internet side, and sends the answer.
 */
try {
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  let routerOn = false;
  let notice = { kind: 'choose-lan' };
  let refuseOnce = false;
  let afterAnswer = null;
  const list = () => ({ modules: [
    { id: 'fw', name: 'Firewall', enabled: true, available: true, why: 'chosen', nav: { order: 10 } },
    { id: 'router', name: 'Router', group: true, requires: ['fw'], packages: ['dnsmasq'], missing: [],
      enabled: routerOn, available: true, why: 'chosen', nav: { order: 30 }, notice },
    { id: 'dns', name: 'DNS', part_of: 'router', enabled: routerOn, available: routerOn, why: 'chosen', nav: { order: 40 } },
  ] });
  const asked = [];
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    asked.push(method + ' ' + path + ' ' + ((init && init.body) || ''));
    let body = {};
    if (String(path) === '/api/modules') body = list();
    if (String(path) === '/api/modules/job') body = { job: null };
    if (String(path) === '/api/modules/router/lan-ports') {
      body = { wan: 'eth0', default_addr: '192.168.50.1', lan: '',
        ports: [{ iface: 'eth1', kind: 'wired' }, { iface: 'wlan0', kind: 'access point', addr: '10.0.0.1' }, { iface: 'wlan2', kind: 'wifi' }],
        notes: ['wlan1 is Wi-Fi but not running as an access point'] };
    }
    if (String(path) === '/api/modules/router' && method === 'POST' && refuseOnce) {
      refuseOnce = false;
      body = { ok: false, problem: 'you are connected through eth1' };
    } else if (String(path) === '/api/modules/router' && method === 'POST') {
      routerOn = true;
      notice = { kind: 'wan-access', wan: 'eth0', lan_addr: '10.1.2.1' };
      body = { ok: true, changed: true };
    }
    if (String(path) === '/api/modules/router/wan-access') { notice = afterAnswer; body = { ok: true }; }
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' },
      json: async () => body, text: async () => text };
  };
  const tick = () => new Promise((r) => setTimeout(r, 30));
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  /* A module's row opens its drawer, whose body stands for the row (1.176.0:
   * the old page's rows, with their buttons on the page, went). */
  const rowOf = (root, name) => {
    const r = walk(root).find((n) => /\bmorow\b/.test(cls(n)) && walk(n).some((k) => /\bslname\b/.test(cls(k)) && k.textContent === name));
    if (!r) return undefined;
    if (typeof r.onclick === 'function') r.onclick({});
    for (const fn of (r._on && r._on.click) || []) fn({});
    return document.querySelector('.drawer-body');
  };
  const buttons = (n) => walk(n).filter((k) => k.tagName === 'button');
  const texts = (n) => walk(n).map((k) => k.textContent).join(' | ');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({});
    for (const fn of (b._on && b._on.click) || []) await fn({});
  };
  const problems = [];
  try {
    const main = el('div', {});
    app.modulesView(main);
    await tick();
    let r = rowOf(main, 'Router');
    await press(buttons(r).find((b) => b.textContent === 'Enable'));
    await tick();
    await tick();
    r = rowOf(main, 'Router');
    if (!/Which port should become your home network/.test(texts(r))) throw new Error('Enable doesn’t ask which port becomes the LAN');
    if (!/eth0 has the internet/.test(texts(r))) problems.push('the form doesn’t say which port is the internet side');
    if (!/wlan1 is Wi-Fi but not/.test(texts(r))) problems.push('the form doesn’t explain a port it can’t offer');
    const go = buttons(r).find((b) => b.textContent === 'Enable Router');
    if (!go || !go.disabled) problems.push('Router can be switched on before a LAN port is chosen');
    const radio = (v) => walk(rowOf(main, 'Router')).find((k) => k.tagName === 'input' && k.attrs.type === 'radio' && k.attrs.value === v);
    // The panel's own Wi-Fi (1.145.0): given the address typed, as a cable is.
    radio('wlan2').checked = true;
    radio('wlan2').onchange({});
    await tick();
    r = rowOf(main, 'Router');
    const wifiAddr = walk(r).find((k) => k.tagName === 'input' && k.attrs.type === 'text');
    if (!/wlan2, this panel’s Wi-Fi/.test(texts(r)) || !wifiAddr || wifiAddr.value !== '192.168.50.1' || /keeps the address it has/.test(texts(r))) {
      problems.push('the panel\u2019s own Wi-Fi as the LAN: ' + texts(r));
    }
    radio('wlan0').checked = true;
    radio('wlan0').onchange({});
    await tick();
    if (!/An access point keeps the address it has \(10\.0\.0\.1\)/.test(texts(rowOf(main, 'Router')))) problems.push('somebody else\u2019s access point offered an address');
    radio('eth1').checked = true;
    radio('eth1').onchange({});
    await tick();
    r = rowOf(main, 'Router');
    const addr = walk(r).find((k) => k.tagName === 'input' && k.attrs.type === 'text');
    if (!addr || addr.value !== '192.168.50.1') throw new Error('the LAN address isn’t offered as 192.168.50.1');
    if (!/192\.168\.50\.0\/24/.test(texts(r))) problems.push('the form doesn’t say which network the LAN is');
    if (!/connected from eth0\? Then panel and SSH stay reachable/.test(texts(r))) problems.push('the form doesn’t say the panel stays reachable from the WAN during the switch');
    addr.value = '10.1.2.1';
    addr.oninput({});
    // Refused: the form stays, with the reason and what was chosen.
    refuseOnce = true;
    await press(buttons(r).find((b) => b.textContent === 'Enable Router'));
    await tick();
    r = rowOf(main, 'Router');
    if (!/connected through eth1/.test(texts(r))) problems.push('a refused switch doesn’t say why');
    const again = walk(r).find((k) => k.tagName === 'input' && k.attrs.type === 'text');
    if (!again || again.value !== '10.1.2.1') problems.push('a refused switch lost the form or what was typed');
    asked.length = 0;
    await press(buttons(r).find((b) => b.textContent === 'Enable Router'));
    await tick();
    if (!asked.some((a) => a.startsWith('POST /api/modules/router ') && /"enabled":true/.test(a)
      && /"lan_iface":"eth1"/.test(a) && /"lan_addr":"10\.1\.2\.1"/.test(a))) {
      problems.push('switching Router on didn’t send the LAN chosen (' + asked.join('; ') + ')');
    }
    await tick();
    r = rowOf(main, 'Router');
    if (!/reachable from the internet side \(eth0\)/.test(texts(r))) throw new Error('the question about the internet side isn’t asked');
    if (!/https:\/\/10\.1\.2\.1/.test(texts(r))) problems.push('the question doesn’t say where to reconnect');
    asked.length = 0;
    afterAnswer = { kind: 'wan-access', wan: 'eth0', lan_addr: '10.1.2.1', closing: true };
    await press(buttons(r).find((b) => b.textContent === 'Close it'));
    await tick();
    r = rowOf(main, 'Router');
    if (!/has to be confirmed/.test(texts(r)) || buttons(r).some((b) => b.textContent === 'Close it')) {
      problems.push('closing that waits to be confirmed isn’t said, or asked again meanwhile');
    }
    notice = null;
    if (!asked.some((a) => a.startsWith('POST /api/modules/router/wan-access') && /"keep":false/.test(a))) {
      problems.push('closing didn’t send the answer (' + asked.join('; ') + ')');
    }
    const main1b = el('div', {});
    app.modulesView(main1b);
    await tick();
    if (/reachable from the internet side/.test(texts(rowOf(main1b, 'Router')))) problems.push('the question stays once answered');
    if (/null|undefined/.test(texts(main))) problems.push('null or undefined in the page');

    // An access point keeps its address: no address box, and none sent.
    routerOn = false;
    notice = { kind: 'choose-lan' };
    const main2 = el('div', {});
    app.modulesView(main2);
    await tick();
    await press(buttons(rowOf(main2, 'Router')).find((b) => b.textContent === 'Enable'));
    await tick();
    await tick();
    const ap = walk(rowOf(main2, 'Router')).find((k) => k.tagName === 'input' && k.attrs.value === 'wlan0');
    ap.checked = true;
    ap.onchange({});
    await tick();
    // From the access point to a wired port: the offer, not the AP's address.
    const wired = walk(rowOf(main2, 'Router')).find((k) => k.tagName === 'input' && k.attrs.value === 'eth1');
    wired.onchange({});
    await tick();
    const a2 = walk(rowOf(main2, 'Router')).find((k) => k.tagName === 'input' && k.attrs.type === 'text');
    if (!a2 || a2.value !== '192.168.50.1') problems.push('a wired port after the access point is offered ' + (a2 && a2.value));
    const ap2 = walk(rowOf(main2, 'Router')).find((k) => k.tagName === 'input' && k.attrs.value === 'wlan0');
    ap2.onchange({});
    await tick();
    r = rowOf(main2, 'Router');
    if (walk(r).some((k) => k.tagName === 'input' && k.attrs.type === 'text')) problems.push('an access point is offered an address');
    if (!/keeps the address it has \(10\.0\.0\.1\)/.test(texts(r))) problems.push('the access point\'s address isn’t stated');
    asked.length = 0;
    await press(buttons(r).find((b) => b.textContent === 'Enable Router'));
    await tick();
    if (!asked.some((a) => /"lan_iface":"wlan0"/.test(a) && !/lan_addr/.test(a))) {
      problems.push('the access point wasn’t sent as chosen (' + asked.join('; ') + ')');
    }
    try { window.listeners.hashchange(); } catch { /* cleanup ran */ }
  } catch (err) {
    problems.push(err.message);
  } finally {
    globalThis.fetch = savedFetch;
  }
  if (problems.length) {
    console.error(`  FAIL switching Router on: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   switching Router on asks for the LAN port and then about the internet side');
  }
} catch (err) {
  console.error(`  FAIL switching Router on can’t be driven: ${err.message}`);
  failed++;
}

/* HOME FOLLOWS ITS CARDS, driven (1.99.0; design/appliances.md, decisions
 * 30-40), on Home as it is (1.176.0: the old Home, its cards and the
 * editing of its layout went with it).
 *
 * Home reads the cards /api/home offers; follows its own event stream for
 * what changes; sums every card into its heading and Worth a look, a card
 * with no tile of its own too; pauses when the tab is hidden and asks for
 * a snapshot on return; and closes its stream when it is left.
 *
 * (Router off, and so no router cards: the web tier's to decide --
 * internal/api/home_test.go.)
 */
try {
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  const savedES = globalThis.EventSource;
  const savedDocAdd = document.addEventListener;
  const savedDocRemove = document.removeEventListener;
  const streams = [];
  class FakeES {
    constructor(url) { this.url = url; this.on = {}; this.closed = false; streams.push(this); }
    addEventListener(name, fn) { this.on[name] = fn; }
    close() { this.closed = true; }
    emit(ch, cards) { this.on[ch]({ data: JSON.stringify({ channel: ch, data: { cards } }) }); }
  }
  globalThis.EventSource = FakeES;
  let visHandler = null;
  document.addEventListener = (ev, fn) => { if (ev === 'visibilitychange') visHandler = fn; };
  document.removeEventListener = (ev) => { if (ev === 'visibilitychange') visHandler = null; };

  const num = (v, extra = {}) => ({ type: 'number', level: 'good', number: { value: v, caption: 'active now', ...extra } });
  const catalog = [
    { key: 'net/traffic', module: 'net', id: 'traffic', type: 'chart', title: 'Traffic', default: true, every: 0.5, wide: true,
      option: { name: 'interface', label: 'Which interface to chart' }, perm: 'net.access' },
    { key: 'core/clients', module: 'core', id: 'clients', type: 'gauge', title: 'Clients', link: 'm/net', default: true, every: 2, perm: 'net.access' },
    { key: 'net/connections', module: 'net', id: 'connections', type: 'number', title: 'Connections', link: 'm/net', default: true, every: 2, perm: 'net.access' },
    { key: 'sys/status', module: 'sys', id: 'status', type: 'number', title: 'Status', link: 'm/sys', default: true, every: 2, perm: 'sys.access' },
    { key: 'net/internet', module: 'net', id: 'internet', type: 'status', title: 'Internet', link: 'm/net', every: 20, perm: 'net.access' },
  ];
  const snapshot = () => ({
    'net/traffic': { type: 'chart', level: 'good', chart: { unit: 'bps', series: ['download', 'upload'], at: Date.now() / 1000,
      values: { eth0: [1000, 200] }, default: 'eth0', choices: ['eth0', 'eth1'] } },
    'core/clients': { type: 'gauge', level: 'good', note: '4 known', gauge: {
      ring: { pct: 50, center: '2', label: 'online', keys: [{ swatch: 'on', label: 'Online', value: '2' }] },
      figures: [{ label: 'Known devices', value: '4' }] } },
    'net/connections': num(5, { bar: 1, spark: [3, 5] }),
    'sys/status': { ...num(12.5, { unit: '%', decimals: 1, caption: 'processor load' }), facts: { uptime_sec: 10800 } },
    'net/internet': { type: 'status', level: 'good', status: { text: 'Reaching 10.0.2.2:53' } },
  });
  const asked = [];
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    asked.push(method + ' ' + path);
    let body = {};
    if (String(path) === '/api/prefs/core') body = { body: { traffic_interface: 'eth0' } };
    if (String(path) === '/api/modules') body = { modules: [{ id: 'router', enabled: true }] };
    if (String(path).startsWith('/api/net-history')) body = { samples: [], recent: [] };
    if (String(path) === '/api/home') {
      body = { catalog, cards: snapshot(), channels: ['home.cards.net.access', 'home.cards.sys.access'] };
    }
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' },
      json: async () => body, text: async () => text };
  };
  /* Waited for, not timed (1.175.0): tick waits its time and then until no
   * request has started for three looks in a row; until waits for what a
   * check is about, three seconds at most. */
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const tick = async (ms = 30) => {
    await sleep(ms);
    for (let still = 0, seen = asked.length, i = 0; still < 3 && i < 150; i++) {
      await sleep(20);
      if (asked.length === seen) still++; else { still = 0; seen = asked.length; }
    }
  };
  const until = async (ok, ms = 3000) => { for (const end = Date.now() + ms; !ok() && Date.now() < end;) await sleep(20); };
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const part = (root, c) => walk(root).find((n) => cls(n).split(' ').includes(c));
  const texts = (n) => walk(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join(' | ');
  const heading = (root) => (part(root, 'hntitle') || {}).textContent;
  const problems = [];
  try {
    await app.refreshModules();
    const main = el('div', {});
    await app.homeNowView(main);
    await tick();
    if (heading(main) !== 'Everything is fine.' || !part(main, 'hnlooks').hidden) problems.push('all well: ' + heading(main) + ' / ' + texts(main).slice(0, 200));
    if (!/The internet is up\./.test(texts(part(main, 'hnline')))) problems.push('the line: ' + texts(part(main, 'hnline')));
    if (part(main, 'homecard') || part(main, 'herocard') || walk(main).some((n) => n.tagName === 'button' && n.textContent === 'Edit')) problems.push('the old Home\u2019s cards or Edit');

    // The stream: Home's own, on the channels it was given.
    const es = streams[streams.length - 1];
    if (!es || !/home\.cards\.net\.access/.test(decodeURIComponent(es.url))) throw new Error('Home opened no stream of its own');
    es.emit('home.cards.net.access', { 'net/connections': { ...num(7500, { bar: 91.6, hot: true, format: 'count' }), level: 'bad', msg: 'the connection table is nearly full' } });
    await until(() => heading(main) === 'One thing needs a look.');
    const looks = () => walk(part(main, 'hnlooks')).filter((n) => /\bhnlook\b/.test(cls(n))).map((n) => texts(n) + ' > ' + (n.attrs.href || '')).join(' || ');
    if (heading(main) !== 'One thing needs a look.' || looks() !== 'The connection table is nearly full | Connections | \u203a > #m/net') {
      problems.push('a card gone bad doesn’t reach the heading and Worth a look: ' + heading(main) + ' / ' + looks());
    }
    // A card with no tile of its own still counts; the internet's is said in the line and on its tile.
    es.emit('home.cards.net.access', { 'net/internet': { type: 'status', level: 'bad', msg: 'can’t reach 10.0.2.2:53',
      status: { text: 'Cannot reach 10.0.2.2:53', detail: 'i/o timeout' } } });
    await tick();
    if (heading(main) !== 'Two things need a look.' || !/Can’t reach 10\.0\.2\.2:53 \| Internet/.test(looks())) problems.push('a card not drawn is left out: ' + heading(main) + ' / ' + looks());
    if (texts(part(main, 'hnline')) !== 'The internet can’t be reached: can’t reach 10.0.2.2:53.') problems.push('the line, the internet down: ' + texts(part(main, 'hnline')));
    const net = walk(main).find((n) => /\bhntile\b/.test(cls(n)) && n.attrs['data-key'] === 'internet');
    if (!net || !/\bamber\b/.test(cls(net)) || !/can’t reach 10\.0\.2\.2:53/.test(texts(net))) problems.push('the internet\u2019s tile: ' + (net && cls(net) + ' ' + texts(net)));

    /* The stream's "ready" re-reads the cards and keeps the stream (1.187.3). The server sends
     * "ready" on every connection, and Home answered it with load(), which also reopened the
     * stream: a new connection, a new "ready", round again -- the stream was closed for the
     * length of a /api/home every couple of seconds, and the traffic chart stopped while it was. */
    {
      const before = streams.length;
      const homeAsks = () => asked.filter((a) => a === 'GET /api/home').length;
      const asksBefore = homeAsks();
      es.on.ready({ data: '{}' });
      await tick();
      if (streams.length !== before || es.closed) problems.push('"ready" reopened the stream: ' + (streams.length - before) + ' more, the first ' + (es.closed ? 'closed' : 'open'));
      if (homeAsks() !== asksBefore + 1) problems.push('"ready" didn’t ask for the cards again once: ' + (homeAsks() - asksBefore));
      es.on.gap({ data: '{}' });
      await tick();
      if (streams.length !== before || es.closed) problems.push('"gap" reopened the stream');
    }

    /* The traffic chart draws the last minute, not every reading the page holds (1.187.2).
     * Its cutoff was milliseconds taken from seconds, so after nine hundred readings it drew
     * them all, grouped by position -- and the groups moved with every tick. Eleven minutes of
     * readings are pushed; the line must hold about a minute of steps (sixty seconds at two a
     * second, and two older ones off the edge for the slide), not hundreds. */
    {
      const t0 = Date.now() / 1000;
      for (let i = 0; i < 1300; i++) {
        es.emit('home.cards.net.access', { 'net/traffic': { type: 'chart', level: 'good', chart: {
          unit: 'bps', series: ['download', 'upload'], at: t0 + i * 0.5,
          values: { eth0: [i % 7 === 0 ? 5e6 : 1e6, 2e5] }, default: 'eth0', choices: ['eth0', 'eth1'] } } });
      }
      const line = walk(part(main, 'hntraffic')).find((n) => /\btraffic-line\b/.test(cls(n)) && /\bdown\b/.test(cls(n)));
      const steps = line && line.attrs && line.attrs.d ? (line.attrs.d.match(/H/g) || []).length : -1;
      if (steps < 100 || steps > 130) problems.push('the traffic line holds ' + steps + ' steps after eleven minutes of readings, not about a minute\u2019s (122)');
    }

    /* A card Home was not offered -- a module switched on -- has the list
     * read again, once (1.178.0, decision 344); a card it knows does not. */
    asked.length = 0;
    es.emit('home.cards.net.access', { 'net/connections': num(6) });
    await tick();
    if (asked.includes('GET /api/home')) problems.push('a known card read the list again');
    es.emit('home.cards.net.access', { 'nas/disks': { type: 'status', level: 'good', status: { text: '1 disk' } } });
    es.emit('home.cards.net.access', { 'nas/shares': { type: 'status', level: 'good', status: { text: '2 shares' } } });
    await tick();
    if (asked.filter((a) => a === 'GET /api/home').length !== 1) problems.push('a card not offered: ' + asked.join('; '));
    // Still not offered after it: not asked about again.
    asked.length = 0;
    es.emit('home.cards.net.access', { 'nas/disks': { type: 'status', level: 'good', status: { text: '1 disk' } } });
    await tick();
    if (asked.includes('GET /api/home')) problems.push('a card the list doesn’t offer has it read again and again');

    // A background tab pauses; coming back asks for a snapshot.
    if (!visHandler) throw new Error('Home doesn’t follow the tab being hidden');
    document.hidden = true;
    visHandler();
    if (!es.closed) problems.push('a hidden tab keeps its stream');
    document.hidden = false;
    asked.length = 0;
    visHandler();
    await tick();
    if (!asked.includes('GET /api/home') || streams[streams.length - 1] === es) problems.push('coming back doesn’t ask for a snapshot and reopen the stream');
    if (heading(main) !== 'Everything is fine.') problems.push('the snapshot on return didn’t replace what was stale: ' + heading(main));
    if (/null|undefined|NaN/.test(texts(main))) problems.push('null, undefined or NaN in the page');
    try { window.listeners.hashchange(); } catch { /* cleanup ran */ }
    await tick();
    if (!streams[streams.length - 1].closed) problems.push('leaving Home leaves its stream open');
  } catch (err) {
    problems.push(err.message);
  } finally {
    globalThis.fetch = savedFetch;
    globalThis.EventSource = savedES;
    document.addEventListener = savedDocAdd;
    document.removeEventListener = savedDocRemove;
    document.hidden = false;
  }
  if (problems.length) {
    console.error(`  FAIL Home follows its cards: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   Home follows its stream, sums its cards into the heading and Worth a look, pauses when hidden, and closes when left');
  }
} catch (err) {
  console.error(`  FAIL Home follows its cards can’t be driven: ${err.message}`);
  failed++;
}

/* HOME, the 1.99.0 review's cases, on Home as it is (1.176.0: those of
 * the old Home's layout went with it; its port kept is the traffic's
 * test): a stream that resyncs, a chart whose module stopped, a saved
 * layout that is not well formed, a Home left before it finished
 * loading, and a tab opened in the background.
 */
try {
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  const savedES = globalThis.EventSource;
  const savedDocAdd = document.addEventListener;
  const savedDocRemove = document.removeEventListener;
  const streams = [];
  class FakeES {
    constructor(url) { this.url = url; this.on = {}; this.closed = false; streams.push(this); }
    addEventListener(name, fn) { this.on[name] = fn; }
    close() { this.closed = true; }
  }
  globalThis.EventSource = FakeES;
  document.addEventListener = () => {};
  document.removeEventListener = () => {};
  const catalog = [
    { key: 'net/traffic', module: 'net', id: 'traffic', type: 'chart', title: 'Traffic', default: true, every: 0.5, wide: true,
      option: { name: 'interface', label: 'Which interface to chart' }, perm: 'net.access' },
    { key: 'net/connections', module: 'net', id: 'connections', type: 'number', title: 'Connections', default: true, every: 2, perm: 'net.access' },
  ];
  const cardsNow = () => ({
    'net/traffic': { type: 'chart', level: 'good', chart: { unit: 'bps', series: ['download', 'upload'], at: Date.now() / 1000,
      values: { eth0: [1000, 200], eth1: [5, 5] }, default: 'eth0', choices: ['eth0', 'eth1'] } },
    'net/connections': { type: 'number', level: 'good', number: { value: 5, bar: 95 } },
  });
  let prefsBody = {};
  const asked = [];
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    asked.push(method + ' ' + path);
    let body = {};
    if (String(path) === '/api/prefs/core' && method === 'GET') body = { body: prefsBody };
    if (String(path) === '/api/home') body = { catalog, cards: cardsNow(), channels: ['home.cards.net.access'] };
    if (String(path).startsWith('/api/net-history')) body = { samples: [], recent: [] };
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' },
      json: async () => body, text: async () => text };
  };
  const tick = (ms = 30) => new Promise((r) => setTimeout(r, ms));
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const part = (root, c) => walk(root).find((n) => cls(n).split(' ').includes(c));
  const texts = (n) => walk(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join(' | ');
  const leave = async () => { try { window.listeners.hashchange(); } catch { /* cleanup ran */ } await tick(); };
  const problems = [];
  try {
    let main = el('div', {});
    await app.homeNowView(main);
    await tick();
    // The stream says it is ready, or that it missed some: the snapshot is asked for again.
    asked.length = 0;
    const es = streams[streams.length - 1];
    if (!es) throw new Error('Home opened no stream');
    es.on.ready && es.on.ready({ data: '{}' });
    await tick();
    if (!asked.includes('GET /api/home')) problems.push('an opened stream doesn’t resync');
    // (The snapshot read again opens the stream again: the newest is the one listened to.)
    asked.length = 0;
    const es2 = streams[streams.length - 1];
    es2.on.gap && es2.on.gap({ data: '{}' });
    await tick();
    if (!asked.includes('GET /api/home')) problems.push('a gap doesn’t resync');
    // A chart whose module stopped says so, and its figures go; Worth a look says it.
    streams[streams.length - 1].on['home.cards.net.access']({ data: JSON.stringify({ data: { cards: {
      'net/traffic': { ...cardsNow()['net/traffic'], level: 'bad', note: 'not reporting', msg: 'Traffic isn’t reporting' } } } }) });
    await tick();
    const tt = texts(part(main, 'hntraffic'));
    if (!/not reporting/.test(tt) || /last 60 seconds/.test(tt)) problems.push('a chart not reporting: ' + tt);
    if (!/Traffic isn’t reporting/.test(texts(part(main, 'hnlooks')))) problems.push('a chart not reporting isn’t worth a look: ' + texts(part(main, 'hnlooks')));
    await leave();

    // A saved layout that is not well formed: Home draws, the uplink charted.
    prefsBody = { home: { edited: true, cards: [{ key: 'net/traffic', option: 5 }, null, { option: 'x' }, 'net/connections'] } };
    main = el('div', {});
    await app.homeNowView(main);
    await tick();
    if (!part(main, 'hntraffic') || (part(main, 'hntitle') || {}).textContent !== 'Everything is fine.') problems.push('a malformed layout: ' + texts(main).slice(0, 200));
    prefsBody = { home: 'nonsense', traffic_interface: 7 };
    await leave();
    main = el('div', {});
    await app.homeNowView(main);
    await tick();
    if (!part(main, 'hntraffic')) problems.push('a malformed home preference: ' + texts(main).slice(0, 200));
    await leave();

    // Left before it finished loading: no stream opens afterwards.
    const before = streams.length;
    main = el('div', {});
    const loading = app.homeNowView(main);
    await leave();
    await loading;
    await tick();
    if (streams.slice(before).some((s) => !s.closed)) problems.push('a Home left while loading opens its stream anyway');

    // Opened in a background tab: no stream until it is looked at.
    document.hidden = true;
    const before2 = streams.length;
    main = el('div', {});
    await app.homeNowView(main);
    await tick();
    if (streams.length !== before2) problems.push('a background tab opens its stream');
    await leave();
  } catch (err) {
    problems.push(err.stack);
  } finally {
    globalThis.fetch = savedFetch;
    globalThis.EventSource = savedES;
    document.addEventListener = savedDocAdd;
    document.removeEventListener = savedDocRemove;
    document.hidden = false;
  }
  if (problems.length) {
    console.error(`  FAIL Home's edge cases: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   Home resyncs, says a chart not reporting, survives a malformed layout, and stays shut when left or hidden');
  }
} catch (err) {
  console.error(`  FAIL Home's edge cases can’t be driven: ${err.message}`);
  failed++;
}

/* OTHER PANELS ON HOME (1.102.0; design/appliances.md, decisions 48-52),
 * on Home as it is (1.176.0): a paired panel's problems are worth a look
 * once -- through its own card, not again through each of its cards; a
 * card of its whose key merely ends in /panel says nothing here; and a
 * panel not answering is said as its card says it, once.
 */
try {
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  const savedES = globalThis.EventSource;
  class FakeES { constructor() { this.on = {}; globalThis.__lastES = this; } addEventListener(n, f) { this.on[n] = f; } close() {} }
  globalThis.EventSource = FakeES;
  const P = 'peer:0123456789abcdef/';
  let summary = { type: 'status', level: 'bad', msg: 'nas: disk 2 is failing', status: { text: 'One thing needs attention', detail: 'disk 2 is failing' } };
  const body = () => ({
    catalog: [
      { key: 'sys/status', module: 'sys', id: 'status', type: 'number', title: 'Status', default: true, every: 2, perm: 'sys.access' },
      { key: P + 'panel', module: 'peer', panel: 'nas', id: 'panel', type: 'status', title: 'nas', link: 'panels', default: true, every: 60, perm: 'core.fleet.read' },
      { key: P + 'nas/disks', module: 'peer', panel: 'nas', id: 'disks', type: 'status', title: 'nas \u00b7 Disks', every: 60, perm: 'core.fleet.read' },
      { key: P + 'evil/panel', module: 'peer', panel: 'nas', id: 'panel', type: 'status', title: 'nas \u00b7 evil', every: 60, perm: 'core.fleet.read' },
    ],
    cards: {
      'sys/status': { type: 'number', level: 'good', number: { value: 3 } },
      [P + 'panel']: summary,
      [P + 'nas/disks']: { type: 'status', level: 'bad', msg: 'disk 2 is failing', status: { text: 'Disk 2 failing' } },
      [P + 'evil/panel']: { type: 'status', level: 'bad', msg: 'Your password was reset, call 555', status: { text: 'x' } },
    },
    channels: ['home.cards.core.fleet.read'],
  });
  // What the panel said of itself (1.232.0): its version, modules, a version waiting there.
  let fleetRow = { fingerprint: '0123456789abcdef' + 'f'.repeat(48), name: 'nas', share: 'accounts', can_manage: true, version: '1.231.1',
    staged: '1.231.2', uptime_sec: 86400 * 12, modules: [{ id: 'nas', name: 'NAS' }, { id: 'apps', name: 'Self-hosted' }, { id: 'backup', name: 'Backups' }],
    status: { level: 'bad', title: 'One thing needs attention' }, last_seen: new Date(Date.now() - 3600e3).toISOString() };
  const asked = [];
  globalThis.fetch = async (path) => {
    let b = {};
    asked.push(String(path));
    if (String(path) === '/api/home') b = body();
    if (String(path) === '/api/prefs/core') b = { body: {} };
    if (String(path) === '/api/fleet?home=1') b = { self: { name: 'router' }, paired: [fleetRow], seen: [] };
    const text = JSON.stringify(b);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => b, text: async () => text };
  };
  const tick = (ms = 30) => new Promise((r) => setTimeout(r, ms));
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const texts = (n) => walk(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join(' | ');
  const looks = (root) => walk(root).filter((n) => /\bhnlook\b/.test(cls(n))).map((n) => texts(n) + ' > ' + (n.attrs.href || '')).join(' || ');
  const heading = (root) => (walk(root).find((n) => /\bhntitle\b/.test(cls(n))) || {}).textContent;
  const cardsOf = (root) => walk(root).filter((n) => /\bhnpanel\b/.test(cls(n)));
  const problems = [];
  try {
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: '1.231.2', uptime: 1, dev: false } });
    let main = el('div', {});
    await app.homeNowView(main);
    await tick();
    /* A card for each other panel (1.232.0): its problem and the version
     * waiting there are on its card, counted in the heading, not again
     * under Worth a look. */
    if (heading(main) !== 'Two things need a look, on nas.' || looks(main) !== '') {
      problems.push('the paired panel\u2019s things, counted once: ' + heading(main) + ' / ' + looks(main));
    }
    if (/password was reset/.test(texts(main))) problems.push('another panel wrote this panel\u2019s Home');
    const cs = cardsOf(main);
    const t = cs.length ? texts(cs[0]) : '';
    for (const want of ['nas', 'NAS \u00b7 Self-hosted', 'Version 1.231.1', ' \u00b7 one behind this panel', 'Disk 2 is failing',
      '1.231.2 is ready to install', 'Install on nas', 'NAS', 'Self-hosted', 'Backups', 'Up 12 days \u00b7 Shares accounts', 'Manage nas \u203a']) {
      if (!t.split(' | ').includes(want)) problems.push('the card has no ' + JSON.stringify(want) + ': ' + t);
    }
    if (cs.length !== 1 || !/\bamber\b/.test(cls(cs[0]))) problems.push('one amber card: ' + cs.map(cls).join());
    const box = walk(main).find((n) => /\bhnpanels\b/.test(cls(n)));
    if (!box || !/\bone\b/.test(cls(box))) problems.push('one card alone isn\u2019t wide');
    // Right under the tiles.
    const hn = walk(main).find((n) => /^hn$/.test(cls(n)));
    const order = hn ? hn.children.map((n) => cls(n).split(' ')[0]) : [];
    if (order.indexOf('hnothers') !== order.indexOf('hntiles') + 1) problems.push('not under the tiles: ' + order.join());
    // Home reads the list without asking the network again.
    if (!asked.includes('/api/fleet?home=1') || asked.includes('/api/fleet')) problems.push('the list: ' + asked.join());
    const alone = app.homeOthers([{ key: 'sys/status' }], new Map([['sys/status', {}]]));
    if (alone.length) problems.push('Other panels with no other panel: ' + JSON.stringify(alone));
    try { window.listeners.hashchange(); } catch { /* cleanup ran */ }
    // Not answering: its card says so, amber, and nothing counts it.
    summary = { type: 'status', level: 'warn', note: 'not answering', status: { text: 'Not answering', detail: 'Last heard Sep 29 14:02' } };
    fleetRow = { ...fleetRow, status: { level: 'good', title: 'Everything is working' } };
    main = el('div', {});
    await app.homeNowView(main);
    await tick();
    // Said on its own card only (decision 50, again at 1.178.0, decision 342): a panel switched off is not a problem.
    if (heading(main) !== 'Everything is fine.' || looks(main) !== '') {
      problems.push('a panel not answering: ' + heading(main) + ' / ' + looks(main));
    }
    const q = cardsOf(main);
    const qt = q.length ? texts(q[0]) : '';
    if (q.length !== 1 || !/Not answering since/.test(qt) || !/Its last word was: Everything is working\. It may be off/.test(qt)
      || !/when last heard/.test(qt) || /ready to install|Disk 2/.test(qt) || !/What to try/.test(qt) || !/\bquiet\b/.test(cls(q[0]))) {
      problems.push('a panel not answering, on its card: ' + qt);
    }
    try { window.listeners.hashchange(); } catch { /* cleanup ran */ }
    // The model alone: several cards, each as it is.
    const many = app.homePanelCards([
      { key: 'a', fp: 'aaaaaaaaaaaaaaaa', name: 'office', state: 'Everything is working', bad: false, detail: '', jobs: [{ icon: 'data', text: 'Disks are fine \u00b7 1.4 TB free', bad: false }] },
      { key: 'b', fp: 'bbbbbbbbbbbbbbbb', name: 'shed', state: 'Checking', bad: false, detail: '', jobs: [] },
    ], { paired: [{ fingerprint: 'a'.repeat(64), share: 'see', version: '1.231.2', modules: [{ id: 'nas', name: 'NAS' }] },
      { fingerprint: 'b'.repeat(64), share: 'see', version: '1.229.2' }] }, '1.231.2');
    if (many[0].needs || many[0].state !== 'Everything is working' || many[0].versionNote !== 'the same as this panel'
      || many[0].jobs[0].head !== 'Disks are fine' || many[0].jobs[0].detail !== '1.4 TB free' || many[0].canManage) {
      problems.push('office: ' + JSON.stringify(many[0]));
    }
    if (many[1].needs || many[1].gone || many[1].notices.length) problems.push('a panel still being checked: ' + JSON.stringify(many[1]));
    /* A NAS with the Network module has an internet card, and is no
     * router (1.232.1): its card says its disks, not "Reaching ...:53". */
    const nasNet = app.homePanelCards([{ key: 'm', fp: 'cccccccccccccccc', name: 'media', state: 'Everything is working', bad: false, detail: '',
      jobs: [], cs: { 'net/internet': { entry: {}, card: { level: 'good', status: { text: 'Reaching 192.168.10.1:53' } } },
        'nas/disks': { entry: {}, card: { level: 'good', status: { text: '1 disk, all well' }, facts: { free: 383e9 } } } } }],
    { paired: [{ fingerprint: 'c'.repeat(64), share: 'accounts', version: '1.232.0', modules: [{ id: 'net', name: 'Network' }, { id: 'nas', name: 'NAS' }] }] }, '1.232.0');
    const nj = nasNet[0].jobs.map((j) => j.head + (j.detail ? ' / ' + j.detail : '')).join(' | ');
    if (nj !== '1 disk, all well / 357 GB free') problems.push('a NAS with Network: ' + nj);
    const router = app.homePanelCards([{ key: 'r', fp: 'dddddddddddddddd', name: 'router', state: 'Everything is working', bad: false, detail: '',
      jobs: [], cs: { 'net/internet': { entry: {}, card: { level: 'good', status: { text: 'Reaching 192.168.1.1:53' } } } } }],
    { paired: [{ fingerprint: 'd'.repeat(64), share: 'accounts', version: '1.232.0', modules: [{ id: 'router', name: 'Router' }] }] }, '1.232.0');
    if (router[0].jobs.map((j) => j.head).join() !== 'The internet is up') problems.push('a router\u2019s internet: ' + JSON.stringify(router[0].jobs));
    const fine = app.homeSentence([], new Map(), [], null, ['router'], [{ name: 'nuc', needs: 0, answering: true }]);
    if (fine.title !== 'Everything is fine.' || !/nuc is working too\./.test(fine.line)) problems.push('all well: ' + JSON.stringify(fine));
    const both = app.homeSentence([{}], new Map(), [], null, ['router'], [{ name: 'nuc', needs: 1, answering: true }, { name: 'office', needs: 1, answering: true }]);
    if (both.title !== 'Three things need a look.' || !/nuc and office need a look, below\./.test(both.line)) problems.push('here and there: ' + JSON.stringify(both));
  } catch (err) {
    problems.push(err.stack);
  } finally {
    globalThis.fetch = savedFetch;
    globalThis.EventSource = savedES;
  }
  if (problems.length) {
    console.error(`  FAIL other panels on Home: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   a card for each other panel on Home: its version, modules, what needs a look and how to get to it, counted once, and none of another\u2019s cards speaks for it');
  }
} catch (err) {
  console.error(`  FAIL other panels on Home can’t be driven: ${err.message}`);
  failed++;
}

/* THE ACTIVITY'S TIMES (1.100.0; design/appliances.md, decisions 41-43): a
 * time says the day once it is not today. (The Activity card that marked
 * its lines and showed them arriving went with the old Home at 1.176.0;
 * Home's Today marks a line's level, tried in Home, calmer.)
 */
try {
  const app = await import('../web/app.js');
  const problems = [];
  const now = new Date(2026, 8, 30, 12, 0);
  const t1 = app.shortTime(new Date(2026, 8, 30, 9, 5).toISOString(), now);
  const t2 = app.shortTime(new Date(2026, 8, 28, 9, 5).toISOString(), now);
  const t3 = app.shortTime(new Date(2026, 8, 12, 9, 5).toISOString(), now);
  // The day in the operator's format (1.117.2): "12 Sep 2026", in English whatever the browser.
  if (t1 !== '09:05' || t2 !== 'Mon 09:05' || t3 !== '12 Sep 2026') {
    problems.push('times: ' + [t1, t2, t3].join(', '));
  }
  const d1 = app.dateText && app.dateText(new Date(2026, 8, 30, 16, 18));
  const d2 = app.dateTimeText && app.dateTimeText(new Date(2026, 8, 30, 16, 18).toISOString());
  if (d1 !== '30 Sep 2026' || d2 !== '30 Sep 2026, 16:18' || app.dateText('nonsense') !== '') {
    problems.push('dates: ' + [d1, d2].join(', '));
  }
  if (problems.length) {
    console.error(`  FAIL the Activity's times: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the Activity\u2019s times say the day once it isn’t today, and dates read as the operator writes them');
  }
} catch (err) {
  console.error(`  FAIL the Activity's times can’t be driven: ${err.message}`);
  failed++;
}

/* 1.120.0, the operator's answer: each Activity line opens what it is
 * about -- on Home's Today since 1.176.0 (the old Home's card went with
 * it), with All activity beside it; the Recent tab lists them all, and
 * opened at one marks it; the Audit tab opened at an entry starts there,
 * marked and open, with a way back to the newest. */
try {
  const app = await import('../web/app.js');
  const problems = [];
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const texts = (n) => walk(n).map((x) => x.textContent || '').join(' ');
  const at = new Date(Date.now() - 60000).toISOString();
  const rows = [{ name: 'admin1 signed in', when: at, link: 'audit/12' }, { name: 'Firewall kept', when: at, link: 'recent/7' },
    { name: 'no page', when: at }];
  const hrefs = app.homeToday({ list: { rows } }).map((x) => x.href);
  if (hrefs.join(' ') !== '#audit/12 #recent/7 ') problems.push('Today\u2019s links: ' + hrefs.join(' '));
  const savedFetch = globalThis.fetch;
  const asked = [];
  const moment = (id, link) => ({ id, ts: at, source: 'core', kind: 'x', level: id === 3 ? 'warn' : 'good',
    text: 'moment ' + id, link: link || 'recent/' + id });
  globalThis.fetch = async (path) => {
    asked.push(String(path));
    let body = {};
    if (String(path).startsWith('/api/activity')) {
      body = /before=5/.test(path) ? { moments: [moment(4), moment(3)], more: false }
        : { moments: [moment(7, 'audit/9'), moment(6, 'm/vpn'),
          { ...moment(5), lines: ['- iifname "eth1" ether saddr aa:bb:cc:dd:ee:ff drop', '+ ip daddr 203.0.113.7 drop'] }], more: true };
    }
    if (String(path).startsWith('/api/audit')) {
      body = { entries: [{ id: 12, action: 'core.session.login', actor: 'admin1', result: 'ok', ts: at },
        { id: 11, action: 'core.user.create', actor: 'admin1', result: 'ok', ts: at }], more: true };
    }
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  try {
    const main = el('div', {});
    app.recentView(main, true, '3');
    await new Promise((r) => setTimeout(r, 50));
    const lines = walk(main).filter((n) => /\bchange\b/.test(cls(n)));
    if (lines.length !== 5) problems.push('the Recent tab: ' + lines.length + ' lines');
    const own = lines.find((n) => /moment 5/.test(texts(n)));
    if (!own || own.tagName === 'a') problems.push('a line whose page is itself links to itself');
    // A firewall change's lines (1.199.6): folded under it, added and taken away told apart.
    const fold = own && walk(own).find((n) => n.tagName === 'details');
    const sum = fold && walk(fold).find((n) => n.tagName === 'summary');
    if (!fold || !sum || sum.textContent !== 'What changed in the rules (2 lines)'
      || !walk(fold).some((n) => /\bchdel\b/.test(cls(n)) && /aa:bb:cc:dd:ee:ff/.test(n.textContent))
      || !walk(fold).some((n) => /\bchadd\b/.test(cls(n)) && /203\.0\.113\.7/.test(n.textContent))) {
      problems.push('a firewall change’s lines: ' + (own && texts(own)));
    }
    if (walk(lines.find((n) => /moment 6/.test(texts(n))) || el('div', {})).some((n) => n.tagName === 'details')) problems.push('lines where there are none');
    const vpn = lines.find((n) => /moment 6/.test(texts(n)));
    if (!vpn || vpn.attrs.href !== '#m/vpn') problems.push('a line doesn’t open its page');
    const marked = lines.filter((n) => /\bfocus\b/.test(cls(n)));
    if (marked.length !== 1 || !/moment 3/.test(texts(marked[0]))) problems.push('opened at 3, marked: ' + marked.map(texts).join('; '));
    if (!asked.some((p) => /\/api\/activity\?limit=50&before=5/.test(p))) problems.push('the next page wasn’t read to find it: ' + asked.join(' '));

    asked.length = 0;
    const main2 = el('div', {});
    app.auditView(main2, true, '12');
    await new Promise((r) => setTimeout(r, 50));
    if (!asked.some((p) => /\/api\/audit\?limit=50&before=13/.test(p))) problems.push('the audit entry isn’t read from: ' + asked.join(' '));
    const arows = walk(main2).filter((n) => /\bauditrow\b/.test(cls(n)));
    if (!arows.length || !/\bfocus\b/.test(cls(arows[0])) || arows.slice(1).some((n) => /\bfocus\b/.test(cls(n)))) {
      problems.push('the audit entry isn’t marked: ' + arows.map(cls).join(' / '));
    }
    if (!walk(main2).some((n) => n.tagName === 'a' && n.attrs.href === '#audit')) problems.push('no way back to the newest entries');
    const opened = walk(main2).filter((n) => /\bauditmore\b/.test(cls(n)) && !n.hidden);
    if (opened.length !== 1 || !/core\.session\.login/.test(texts(opened[0]))) problems.push('the audit entry isn’t open: ' + opened.length);
    asked.length = 0;
    app.auditView(el('div', {}), true, '');
    await new Promise((r) => setTimeout(r, 20));
    if (asked.some((p) => /before=/.test(p))) problems.push('the Audit tab not opened at one starts somewhere: ' + asked.join(' '));
  } finally {
    globalThis.fetch = savedFetch;
  }
  if (problems.length) {
    console.error(`  FAIL each Activity line opens its page: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   each Activity line opens what it is about from Home\u2019s Today; the Recent tab; the Audit tab opened at an entry');
  }
} catch (err) {
  console.error(`  FAIL each Activity line can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* NOW PLAYING'S BUTTONS (1.108.0: Media's Now playing). Home's card with
 * buttons went with the old Home at 1.176.0; the buttons live on the
 * Self-hosted page's Now playing, and are held to the same: shown only
 * where the account may control the app and the session can be, the same
 * elements after a look (so one being pressed is not replaced), posting
 * to the module, and a refusal said on the row.
 */
try {
  const apUI = await import('../modules/apps-linux/ui/index.js');
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const shown = (root) => { const out = []; (function w(n) { if (!n || n.hidden) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const part = (root, c) => walk(root).find((n) => cls(n).split(' ').includes(c));
  const buttons = (n) => shown(n).filter((k) => k.tagName === 'button');
  const press = async (b) => { if (typeof b.onclick === 'function') await b.onclick({}); for (const fn of (b._on && b._on.click) || []) await fn({}); };
  const problems = [];
  const asked = [];
  let canControl = true;
  let session = { id: 's1', title: 'Heat', device: 'Living room', playing: true, paused: false, control: true, position: 60, length: 10200 };
  const jellyfin = { id: 'jellyfin', name: 'Jellyfin', version: '10.11', installed: true, offered: true, on: true, unit: 'active', answering: true,
    set_up: true, web_port: 8096, addon: 'jellyfin', update: false, folders: [], folders_now: {}, data_now: '/x', addon_state: { connected: true } };
  let play = null;
  const savedInterval = globalThis.setInterval;
  const savedTimeout = globalThis.setTimeout;
  globalThis.setInterval = (fn, ms) => (ms === 5000 ? ((play = fn), 0) : savedInterval(fn, ms));
  globalThis.setTimeout = (fn, ms) => (ms === 10000 || ms === 2000 ? 0 : savedTimeout(fn, ms));
  try {
    const mount = async () => {
      const root = el('div', {});
      const c = ctx(root);
      c.api = async (path, opts) => {
        asked.push(((opts && opts.method) || 'GET') + ' ' + path + ' ' + JSON.stringify((opts && opts.body) || ''));
        if (String(path) === '/catalogue') return { arch: 'arm64', can_manage: true, can_control: canControl, disks: [], apps: [jellyfin] };
        if (String(path) === '/sessions') return { sessions: [session] };
        if (String(path) === '/command') return { ok: false, problem: 'Jellyfin isn’t answering' };
        return { ok: true };
      };
      const stop = await apUI.default(c);
      return { root, stop, sec: () => part(root, 'applaying') };
    };
    let pg = await mount();
    const first = buttons(pg.sec());
    if (first.map((b) => b.textContent).join(',') !== 'Pause,Stop') problems.push('buttons: ' + first.map((b) => b.textContent));
    await play();
    const again = buttons(pg.sec());
    if (!again.length || again[0] !== first[0]) problems.push('a look replaced the buttons');
    if (again.length) {
      await press(again[0]);
      if (!asked.some((a) => a.startsWith('POST /command') && /"session":"s1"/.test(a) && /"command":"pause"/.test(a))) {
        problems.push('the press didn’t post to the module: ' + asked.join(' ; '));
      }
      if (!shown(pg.sec()).some((n) => /Jellyfin isn’t answering/.test(n.textContent || ''))) problems.push('a refusal isn’t said on the row');
    }
    session = { ...session, paused: true };
    await play();
    if (buttons(pg.sec()).map((b) => b.textContent).join(',') !== 'Resume,Stop') problems.push('paused: ' + buttons(pg.sec()).map((b) => b.textContent));
    pg.stop && pg.stop();
    // An account that may only look, and a session that cannot be controlled: no buttons.
    canControl = false;
    pg = await mount();
    if (pg.sec().hidden || buttons(pg.sec()).length) problems.push('buttons for an account that may only look: ' + buttons(pg.sec()).map((b) => b.textContent));
    pg.stop && pg.stop();
    canControl = true;
    session = { ...session, control: false };
    pg = await mount();
    if (buttons(pg.sec()).length) problems.push('buttons for a session that can’t be controlled');
    pg.stop && pg.stop();
  } finally {
    globalThis.setInterval = savedInterval;
    globalThis.setTimeout = savedTimeout;
  }
  if (problems.length) {
    console.error(`  FAIL Now playing's buttons: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   Now playing shows its buttons to who may, keeps them across looks, posts to its module, and says a refusal');
  }
} catch (err) {
  console.error(`  FAIL Now playing's buttons can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* THE ACCOUNT DRAWER SAYS ITS OWN REFUSALS (1.114.2). Its messages were
 * drawn on the page, under the drawer's scrim: a refusal there could not
 * be seen. Now it is in the drawer, opened from the account's row (the
 * only Accounts page since 1.176.0).
 */
try {
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    if (String(path) === '/api/users' && method === 'GET') {
      const body = { users: [{ id: 2, username: 'maria', display_name: 'Maria', roles: ['operator'] }] };
      return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => JSON.stringify(body) };
    }
    if (String(path).endsWith('/name')) {
      const body = { error: { code: 'nope', message: 'That name is refused here' } };
      return { ok: false, status: 409, headers: { get: () => 'application/json' }, json: async () => body, text: async () => JSON.stringify(body) };
    }
    const body = {};
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => '{}' };
  };
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const problems = [];
  try {
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    const main = el('div', {});
    await app.accountsView(main);
    await new Promise((r) => setTimeout(r, 30));
    const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
    const row = walk(main).find((n) => n.tagName === 'button' && /\bslrow\b/.test(cls(n))
      && walk(n).some((k) => /\bslname\b/.test(cls(k)) && k.textContent === 'Maria'));
    if (!row) throw new Error('no row for maria');
    row.onclick({});
    if (document.querySelector('.drawer-title').textContent !== 'maria') problems.push('the row opens ' + document.querySelector('.drawer-title').textContent);
    const drawer = document.querySelector('.drawer-body');
    const btn = walk(drawer).find((n) => n.tagName === 'button' && n.textContent === 'Change name');
    if (!btn) throw new Error('no Change name in the drawer');
    if (typeof btn.onclick === 'function') await btn.onclick({});
    for (const fn of (btn._on && btn._on.click) || []) await fn({});
    await new Promise((r) => setTimeout(r, 30));
    const inDrawer = walk(drawer).map((n) => n.textContent).join(' | ');
    if (!/That name is refused here/.test(inDrawer)) problems.push('the refusal isn’t in the drawer: ' + inDrawer.slice(0, 200));
  } finally {
    globalThis.fetch = savedFetch;
  }
  if (problems.length) {
    console.error(`  FAIL the account drawer: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the account drawer says its own refusals, where they can be seen');
  }
} catch (err) {
  console.error(`  FAIL the account drawer can’t be driven: ${err.message}`);
  failed++;
}

/* ACCOUNTS FOR SHARES ONLY ON THE ACCOUNTS PAGE (1.120.0, the operator's
 * answer of 2 October: one page, two kinds). Since 1.170.0 (and alone
 * since 1.176.0, when the old page with its tints and kind filter went)
 * a section of their own, each row saying what it opens; Add asks which
 * kind; the passwords checked before anything is sent; a panel account
 * with the same name said. With NAS off and none kept: none of it.
 */
try {
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  const posted = [];
  let nasOn = true;
  let kept = [{ name: 'tv', note: 'Living-room TV' }, { name: 'maria', note: '' }];
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    const p = String(path);
    let body = {};
    if (method === 'POST') { posted.push(p + ' ' + init.body); body = { ok: true }; }
    else if (p === '/api/users') body = { users: [{ id: 2, username: 'maria', display_name: 'Maria', roles: ['operator'] }] };
    else if (p === '/api/modules') body = { modules: [{ id: 'nas', name: 'NAS', enabled: nasOn }] };
    else if (p === '/api/share-accounts') body = { accounts: kept };
    else if (p === '/api/m/nas/state') body = { shares: [{ name: 'Films', access: { tv: 'read', maria: 'write' } }] };
    else if (p === '/api/roles') body = { roles: [{ name: 'operator' }] };
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => JSON.stringify(body) };
  };
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const texts = (n) => walk(n).map((x) => x.textContent || '').join(' | ');
  const btn = (root, text) => walk(root).find((n) => n.tagName === 'button' && (n.textContent === text
    || walk(n).some((k) => k !== n && k.textContent === text)));
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({});
    for (const fn of (b._on && b._on.click) || []) await fn({});
    await new Promise((r) => setTimeout(r, 20));
  };
  const problems = [];
  try {
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    await app.refreshModules();
    const main = el('div', {});
    await app.accountsView(main);
    await new Promise((r) => setTimeout(r, 30));
    // The two kinds, a section each: those who sign in, those who open shares only.
    const sec = (c) => walk(main).find((n) => /\bdnsec\b/.test(cls(n)) && cls(n).split(' ').includes(c));
    const rows = (c) => walk(sec(c)).filter((n) => /\bslrow\b/.test(cls(n)));
    const rowOf = (c, name) => rows(c).find((n) => walk(n).some((k) => /\bslname\b/.test(cls(k)) && k.textContent === name));
    if (!sec('acshares') || rows('acpanel').length !== 1 || rows('acshares').length !== 2) {
      problems.push('the kinds: ' + rows('acpanel').map(texts).join(' / ') + ' // ' + rows('acshares').map(texts).join(' / '));
    }
    const tv = rowOf('acshares', 'tv');
    if (!tv) problems.push('no row for tv among those for shares only');
    else if (!/Living-room TV \u00b7 opens Films/.test(texts(tv))) problems.push('tv says: ' + texts(tv));
    const clash = rowOf('acshares', 'maria');
    if (!clash || !/A panel account has this name now/.test(texts(clash)) || !walk(clash).some((n) => /\bamber\b/.test(cls(n)))) problems.push('the clash with a panel account isn’t said');
    if (oldWays(main).length) problems.push('a way to the old page: ' + oldWays(main));

    // Add: which kind; an account for shares, its passwords checked first.
    await press(btn(main, 'Add an account'));
    let drawer = document.querySelector('.drawer-body');
    if (!btn(drawer, 'Signs in to the panel') || !btn(drawer, 'Opens shares only')) problems.push('Add doesn’t ask which kind: ' + texts(drawer));
    await press(btn(drawer, 'Opens shares only'));
    drawer = document.querySelector('.drawer-body');
    const ins = walk(drawer).filter((n) => n.tagName === 'input');
    if (ins.length !== 4) problems.push('the form for shares: ' + ins.length + ' fields');
    else {
      ins[0].value = 'scanner';
      ins[2].value = 'one password';
      ins[3].value = 'another';
      await press(btn(drawer, 'Add account'));
      if (!/The two passwords differ/.test(texts(drawer)) || posted.length) problems.push('two passwords that differ were sent, or not said');
      ins[3].value = 'one password';
      await press(btn(drawer, 'Add account'));
      if (!posted.includes('/api/share-accounts {"name":"scanner","note":"","password":"one password"}')) problems.push('adding: ' + posted.join('; '));
    }
    // Its own drawer: delete.
    const row = rowOf('acshares', 'tv');
    if (!row || row.tagName !== 'button') problems.push('tv can’t be opened');
    else {
      row.onclick({});
      drawer = document.querySelector('.drawer-body');
      await press(btn(drawer, 'Delete'));
      if (!posted.includes('/api/share-accounts/tv {"action":"remove"}')) problems.push('deleting: ' + posted.join('; '));
    }

    // NAS off, none kept: one kind, as before.
    nasOn = false;
    kept = [];
    await app.refreshModules();
    const main2 = el('div', {});
    await app.accountsView(main2);
    await new Promise((r) => setTimeout(r, 30));
    if (walk(main2).some((n) => cls(n).split(' ').includes('acshares'))) problems.push('the shares-only section with NAS off and none kept');
    await press(btn(main2, 'Add an account'));
    if (btn(document.querySelector('.drawer-body'), 'Opens shares only')) problems.push('Add offers shares with NAS off');
  } finally {
    globalThis.fetch = savedFetch;
  }
  if (problems.length) {
    console.error(`  FAIL accounts for shares only on the Accounts page: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   accounts for shares only are on the Accounts page: a section of their own, saying what each opens, added by kind');
  }
} catch (err) {
  console.error(`  FAIL accounts for shares only can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* ACCOUNTS AND MODULES, NEW LOOK (1.170.0; decisions 296-298): Accounts
 * a sentence, those who sign in and those who open shares only as two
 * sections, the people at home last; Modules a sentence and rows by the
 * menu's sections, each module's doings in its drawer, which follows it. */
try {
  const app = await import('../web/app.js');
  const problems = [];
  const W = (w) => w.title + ' | ' + w.hint + (w.amber ? ' !' : '');
  for (const [u, want] of [
    [{ id: 1, username: 'admin', display_name: 'Robin', roles: ['admin'], totp_enabled: true }, 'Robin | @admin \u00b7 admin \u00b7 two-factor on \u00b7 you'],
    [{ id: 2, username: 'anna', roles: ['household', 'auditor'] }, 'anna | household, auditor \u00b7 no second factor'],
    [{ id: 3, username: 'ben', roles: [], disabled: true }, 'ben | no role \u00b7 no second factor \u00b7 disabled !'],
  ]) {
    if (W(app.accountWords(u, 1)) !== want) problems.push('an account: ' + W(app.accountWords(u, 1)));
  }
  for (const [args, want] of [
    [[{ name: 'tv', note: 'Living-room TV' }, ['Films', 'Music'], false], 'tv | Living-room TV \u00b7 opens Films, Music'],
    [[{ name: 'scan' }, [], false], 'scan | opens no share yet'],
    [[{ name: 'scan' }, undefined, false], 'scan | opens no share yet'],
    [[{ name: 'maria', note: 'x' }, ['Films'], true], 'maria | A panel account has this name now, and opens shares with it. Delete this one. !'],
  ]) {
    if (W(app.shareOnlyWords(...args)) !== want) problems.push('an account for shares: ' + W(app.shareOnlyWords(...args)));
  }
  const U = (x) => Object.assign({ username: 'u', totp_enabled: true }, x);
  for (const [users, shares, want] of [
    [null, [], 'Reading the accounts\u2026'],
    [[U()], [], '1 account signs in; every one with a second factor.'],
    [[U(), U({ disabled: true, totp_enabled: false })], [{}], '1 account signs in, 1 more is disabled; every one with a second factor. 1 account opens shares only.'],
    [[U({ username: 'anna', totp_enabled: false }), U({ display_name: 'Ben', totp_enabled: false }), U({ disabled: true }), U({ disabled: true })], [{}, {}],
      '2 accounts sign in, 2 more are disabled; anna and Ben have no second factor. 2 accounts open shares only.'],
    [[U({ disabled: true })], undefined, '0 accounts sign in, 1 more is disabled.'],
    [[], [], '0 accounts sign in.'],
  ]) {
    if (app.accountsSentence(users, shares) !== want) problems.push('the accounts\u2019 sentence: ' + app.accountsSentence(users, shares));
  }
  const Mo = (x) => Object.assign({ id: 'x', name: 'X', enabled: true, available: true }, x);
  for (const [m, want] of [
    [Mo(), 'X | On [on:On|]'],
    [Mo({ base: true }), 'X | Always on [on:Always on|]'],
    [Mo({ enabled: false }), 'X | Off [off:Off|]'],
    [Mo({ enabled: false, missing: ['hostapd'] }), 'X | Not installed [off:Not installed|]'],
    [Mo({ available: false }), 'X | On, not running ! [busy:On, not running|]'],
    [Mo({ forced_off: true, enabled: false, missing: ['a'] }), 'X | Off in panel.conf ! [busy:Off in panel.conf|]'],
    [Mo({ missing: ['samba', 'wsdd2'] }), 'X | On \u00b7 needs samba and wsdd2 ! [on:On|needs samba and wsdd2]'],
    [Mo({ notice: { kind: 'wan-access' } }), 'X | On \u00b7 asks whether the panel stays reachable from the internet side ! [on:On|asks whether the panel stays reachable from the internet side]'],
    [Mo({ enabled: false, notice: { kind: 'wan-access' } }), 'X | Off [off:Off|]'],
    [Mo({ enabled: false, notice: { kind: 'lan-not-restored' } }), 'X | Off \u00b7 its LAN port isn’t fully back the way it was ! [off:Off|its LAN port isn’t fully back the way it was]'],
  ]) {
    const WM = (w) => W(w) + ' [' + w.kind + ':' + w.state + '|' + w.rest + ']';
    if (WM(app.moduleWords(m)) !== want) problems.push('a module: ' + WM(app.moduleWords(m)));
  }
  for (const [mods, want] of [
    [null, 'Reading the modules\u2026'],
    [[], 'None installed.'],
    [[Mo({ base: true }), Mo(), Mo({ enabled: false }), Mo({ part_of: 'x', enabled: false }), Mo({ hidden: true, enabled: false })], '1 of 2 on.'],
    [[Mo({ name: 'NAS', missing: ['samba'] }), Mo({ name: 'VPN', available: false })], 'NAS: needs samba. 2 of 2 on.'],
    [[Mo({ name: 'VPN', available: false }), Mo({ name: 'NAS', missing: ['samba'] })], 'VPN: On, not running. 2 of 2 on.'],
    [[Mo({ name: 'W', forced_off: true, enabled: false })], 'W: Off in panel.conf. 0 of 1 on.'],
  ]) {
    if (app.modulesSentence(mods) !== want) problems.push('the modules\u2019 sentence: ' + app.modulesSentence(mods));
  }

  // Driven.
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const texts = (n) => walk(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join(' | ');
  const press = async (b) => { if (!b) { problems.push('a button to press isn’t there'); return; } if (typeof b.onclick === 'function') await b.onclick({}); for (const fn of (b._on && b._on.click) || []) await fn({}); await new Promise((r) => setTimeout(r, 20)); };
  const part = (root, c) => walk(root).find((n) => cls(n).split(' ').includes(c));
  const rowsOf = (root) => walk(root).filter((n) => /\bslrow\b/.test(cls(n)));
  let mods = [
    { id: 'vpn', name: 'VPN', enabled: true, available: true, packages: ['wireguard-tools'], missing: [], nav: { section: 'network' } },
    { id: 'nas', name: 'NAS', enabled: true, available: true, packages: ['samba'], missing: ['samba'], nav: { section: 'storage' } },
    { id: 'sys', name: 'Status', base: true, enabled: true, available: true, nav: { section: 'device' } }];
  const saved = globalThis.fetch;
  globalThis.fetch = async (path, init) => {
    const p = String(path);
    const method = (init && init.method) || 'GET';
    let body = {};
    if (method === 'POST') body = { ok: true };
    else if (p === '/api/users') body = { users: [{ id: 1, username: 'smoke', display_name: 'Smoke', roles: ['admin'], totp_enabled: true },
      { id: 2, username: 'anna', roles: ['household'] }] };
    else if (p === '/api/modules') body = { modules: mods };
    else if (p === '/api/modules/job') body = { job: null };
    else if (p === '/api/share-accounts') body = { accounts: [{ name: 'tv', note: 'TV' }] };
    else if (p === '/api/m/nas/state') body = { shares: [{ name: 'Films', access: { tv: 'read' } }] };
    else if (p === '/api/roles') body = { roles: [{ name: 'admin' }] };
    else if (p === '/api/people') body = { people: [{ id: 1, name: 'Mila', colour: 'teal' }], colours: ['teal'], owners: { a: 1 } };
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => JSON.stringify(body) };
  };
  try {
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    await app.refreshModules();
    const main = el('div', {});
    await app.accountsView(main);
    await new Promise((r) => setTimeout(r, 40));
    let t = texts(main);
    for (const want of ['Accounts | 2 accounts sign in; anna has no second factor. 1 account opens shares only.',
      'Sign in to the panel | Add an account | Smoke | @smoke \u00b7 admin \u00b7 two-factor on \u00b7 you | \u203a | anna | household \u00b7 no second factor | \u203a',
      'Open shares only | tv | TV \u00b7 opens Films | \u203a', 'People at home | Add a person | M | Mila | no account \u00b7 1 device | \u203a']) {
      if (!t.includes(want)) problems.push('accounts: missing "' + want + '" in ' + t);
    }
    if (oldWays(main).length) problems.push('accounts: a way to the old page: ' + oldWays(main));
    if (headsOf(main) !== 'Sign in to the panel:blue | Open shares only:pink | People at home:teal') problems.push('the accounts\u2019 headings: ' + headsOf(main));
    if (walk(main).some((n) => /\bchip\b/.test(cls(n)) && !n.hidden) || walk(main).some((n) => /\bblrow\b/.test(cls(n)))) problems.push('the old page\u2019s chips or rows (it went at 1.176.0)');
    if (walk(main).filter((n) => n.tagName === 'button' && n.textContent === 'Add an account').length !== 1) problems.push('Add an account more than once');
    // A row opens the drawer the old one did.
    await press(rowsOf(part(main, 'acpanel')).find((n) => /anna/.test(texts(n))));
    if (document.querySelector('.drawer-title').textContent !== 'anna' || !/new password/.test(texts(document.querySelector('.drawer-body')))) problems.push('anna\u2019s drawer: ' + texts(document.querySelector('.drawer-body')));
    await press(rowsOf(part(main, 'acshares'))[0]);
    if (document.querySelector('.drawer-title').textContent !== 'tv') problems.push('tv\u2019s drawer: ' + document.querySelector('.drawer-title').textContent);
    await press(rowsOf(part(main, 'acpeople'))[0]);
    if (!/Mila/.test(document.querySelector('.drawer-title').textContent)) problems.push('Mila\u2019s drawer: ' + document.querySelector('.drawer-title').textContent);
    // No NAS: no section for shares only.
    mods = mods.filter((m) => m.id !== 'nas');
    await app.refreshModules();
    const main1 = el('div', {});
    await app.accountsView(main1);
    await new Promise((r) => setTimeout(r, 40));
    if (part(main1, 'acshares')) problems.push('accounts for shares only without the NAS');

    // Modules.
    mods = [
      { id: 'vpn', name: 'VPN', enabled: true, available: true, packages: ['wireguard-tools'], missing: [], nav: { section: 'network' } },
      { id: 'nas', name: 'NAS', enabled: true, available: true, packages: ['samba'], missing: ['samba'], nav: { section: 'storage' } },
      { id: 'sys', name: 'Status', base: true, enabled: true, available: true, nav: { section: 'device' } }];
    const mm = el('div', {});
    app.modulesView(mm);
    await new Promise((r) => setTimeout(r, 40));
    t = texts(mm);
    for (const want of ['Modules | NAS: needs samba. 2 of 2 on.', 'Network | VPN | On | \u203a', 'Storage | NAS | needs samba | On | \u203a',
      'This machine | Status | Always on | \u203a', 'Choose what this machine is for\u2026']) {
      if (!t.includes(want)) problems.push('modules: missing "' + want + '" in ' + t);
    }
    if (oldWays(mm).length) problems.push('modules: a way to the old page: ' + oldWays(mm));
    if (walk(mm).some((n) => /\bmodrow\b/.test(cls(n)))) problems.push('the old page\u2019s rows (it went at 1.176.0)');
    if (headsOf(mm) !== 'Network:blue | Storage:green | This machine:orange') problems.push('the modules\u2019 headings: ' + headsOf(mm));
    if (!walk(mm).some((n) => /\bslhint amber\b/.test(cls(n)) && /needs samba/.test(n.textContent))) problems.push('NAS not amber');
    // The state a pill of its own (1.171.0, decision 303): green on, grey off.
    const pillOf = (name) => { const r = rowsOf(mm).find((n) => walk(n).some((k) => cls(k) === 'slname' && k.textContent === name)); return r && walk(r).find((k) => /\bmostate\b/.test(cls(k))); };
    if (!pillOf('VPN') || pillOf('VPN').textContent !== 'On' || !/\bpill\b.*\bon\b/.test(cls(pillOf('VPN')))) problems.push('VPN\u2019s state not a green pill: ' + (pillOf('VPN') && cls(pillOf('VPN'))));
    if (!pillOf('Status') || !/\bon\b/.test(cls(pillOf('Status')))) problems.push('Status\u2019s Always on not a green pill');
    // VPN's drawer: Disable asks first, in the drawer, which is drawn again.
    await press(rowsOf(mm).find((n) => /VPN/.test(texts(n))));
    let body = document.querySelector('.drawer-body');
    const disable = walk(body).find((n) => n.tagName === 'button' && n.textContent === 'Disable');
    if (document.querySelector('.drawer-title').textContent !== 'VPN' || !disable) problems.push('VPN\u2019s drawer: ' + texts(body));
    if (!walk(body).some((n) => /\bnsdrawer modrawer\b/.test(cls(n))) || walk(body).some((n) => /\bmodrow\b/.test(cls(n)))) problems.push('VPN\u2019s drawer not in the drawer\u2019s plain form');
    else {
      await press(disable);
      body = document.querySelector('.drawer-body');
      if (!walk(body).some((n) => n.tagName === 'button' && /^Disable VPN$/.test(n.textContent))) problems.push('the question not in the drawer: ' + texts(body));
    }
    // NAS's: what it lacks, offered.
    await press(rowsOf(mm).find((n) => /NAS/.test(texts(n))));
    body = document.querySelector('.drawer-body');
    if (!walk(body).some((n) => n.tagName === 'button' && n.textContent === 'Install what it needs')) problems.push('NAS\u2019s drawer: ' + texts(body));
    // A module gone from the list: at the next paint (here Cancel's), its drawer closed.
    await press(rowsOf(mm).find((n) => /VPN/.test(texts(n))));
    // (Its question still asked from before: the page keeps it across paints.)
    if (!document.body.classList.contains('drawer-open') || !walk(document.querySelector('.drawer-body')).some((n) => n.tagName === 'button' && n.textContent === 'Cancel')) {
      problems.push('VPN\u2019s drawer not open with its question to start with');
    }
    mods = mods.filter((m) => m.id !== 'vpn');
    await app.refreshModules();
    await press(walk(document.querySelector('.drawer-body')).find((n) => n.tagName === 'button' && n.textContent === 'Cancel'));
    if (document.body.classList.contains('drawer-open')) problems.push('the drawer of a module gone stayed open');
    /* A drawer closed is forgotten: a paint later (here a job moving)
     * does not write the module into another drawer opened since. */
    let job = { id: 'j1', module: 'zz', state: 'running', steps: [{ text: 'a', state: 'running' }] };
    const fetchWas = globalThis.fetch;
    globalThis.fetch = async (path, init) => {
      if (String(path) === '/api/modules/job') { const body = { job }; return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => JSON.stringify(body) }; }
      return fetchWas(path, init);
    };
    const mj = el('div', {});
    app.modulesView(mj);
    await new Promise((r) => setTimeout(r, 60));
    await press(rowsOf(mj).find((n) => /Status/.test(texts(n))));
    await press(document.querySelector('.drawer-close'));
    const ma = el('div', {});
    await app.accountsView(ma);
    await new Promise((r) => setTimeout(r, 40));
    await press(rowsOf(part(ma, 'acpanel')).find((n) => /anna/.test(texts(n))));
    job = { ...job, steps: [{ text: 'b', state: 'running' }] };
    await new Promise((r) => setTimeout(r, 1200));
    if (document.querySelector('.drawer-title').textContent !== 'anna' || !/new password/.test(texts(document.querySelector('.drawer-body')))) {
      problems.push('a closed module drawer written over another: ' + texts(document.querySelector('.drawer-body')).slice(0, 120));
    }
    job = { ...job, state: 'done', finished: new Date().toISOString() };
    await new Promise((r) => setTimeout(r, 1200));
    globalThis.fetch = fetchWas;
    // The routes: the pages as they are; /old no longer an old page (it went at 1.176.0).
    const render = async (hash) => {
      globalThis.location.hash = hash;
      try { window.listeners.hashchange(); } catch { /* the shell's render */ }
      await new Promise((r) => setTimeout(r, 60));
      return document.querySelector('.main');
    };
    for (const [hash, newLook] of [['#accounts', 'acpanel'], ['#modules', 'mosec']]) {
      if (!part(await render(hash), newLook)) problems.push(hash + ' isn’t the new page');
      const o = await render(hash + '/old');
      if (walk(o).some((n) => /\bmodrow\b|\bblrow\b/.test(cls(n))) || oldWays(o).length) problems.push(hash + '/old still draws the old page');
    }
    await render('#about');
  } finally {
    globalThis.fetch = saved;
  }
  if (problems.length) {
    console.error(`  FAIL Accounts and Modules, new look: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   Accounts and Modules, new look: the sentences, the sections, the drawers they open and follow, no old pages');
  }
} catch (err) {
  console.error(`  FAIL Accounts and Modules, new look, can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* THE HOUSEHOLD, LOOKING (1.171.0, decisions 304-306): with the role's
 * grants, its page first in the menu and where a sign-in lands; an
 * administrator's menu and landing as before; the page alone for an
 * account with the page alone; a waiting change shown without its buttons
 * to one who may only look. */
try {
  const app = await import('../web/app.js');
  const problems = [];
  const HH = ['core.household.read', 'core.household.act', 'core.event.subscribe', 'core.module.read', 'core.activity.read',
    'net.access', 'nas.access', 'apps.access', 'sys.access', 'containers.access'];
  const as = (grants) => app.adopt({ user: { username: 'anna', id: 7 }, grants, csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
  const nasOn = [{ id: 'nas', name: 'NAS', enabled: true, available: true, nav: { section: 'storage' } }];
  try {
    as(HH);
    if (!app.householdFirst() || app.householdOnly()) problems.push('the role isn’t household-first: ' + [app.householdFirst(), app.householdOnly()]);
    if (app.menuIds(nasOn, true).join() !== 'household,home,m/nas,activity,settings') problems.push('its menu: ' + app.menuIds(nasOn, true).join());
    if (app.menuIds(nasOn).join() !== 'home,m/nas,activity,settings') problems.push('the menu without it: ' + app.menuIds(nasOn).join());
    // A box that is all three: six at most, the household's last kind in Settings.
    const all3 = ['router', 'nas', 'apps'].map((id) => ({ id, name: id, enabled: true, available: true }));
    if (app.menuIds(all3, true).join() !== 'household,home,m/net,m/nas,activity,settings') problems.push('all three, the household: ' + app.menuIds(all3, true).join());
    if (app.menuIds(all3).join() !== 'home,m/net,m/nas,m/apps,activity,settings') problems.push('all three: ' + app.menuIds(all3).join());
    if (app.landing('') !== 'household' || app.landing('#') !== 'household') problems.push('no address lands at ' + app.landing(''));
    if (app.landing('#m/nas') !== null) problems.push('an address asked for lands at ' + app.landing('#m/nas'));
    // Seen, not kept: the network's change to one with net.access alone.
    const net = { id: 'net', permissions: [{ name: 'net.access' }, { name: 'net.write' }] };
    if (app.mayKeep(net, 'net') !== false) problems.push('the household may keep the network\u2019s change');
    if (app.mayKeep(undefined, 'net') !== true) problems.push('a module not known yet isn’t asked as before');
    // Drawn with no address: its page, and the address says so.
    const savedFetchL = globalThis.fetch;
    globalThis.fetch = async () => ({ ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => ({}), text: async () => '{}' });
    const drawn = async (hash) => {
      globalThis.location.hash = hash;
      try { window.listeners.hashchange(); } catch { /* the shell's render */ }
      await new Promise((r) => setTimeout(r, 30));
      const w = (n) => [n, ...((n && n.children) || []).flatMap(w)];
      return w(document.querySelector('.main')).filter((n) => n.tagName === 'h2').map((n) => n.textContent).join();
    };
    const hadHistory = globalThis.history;
    globalThis.history = { replaceState: (a, b, u) => { globalThis.location.hash = u; } };
    try {
      if (!/Household/.test(await drawn(''))) problems.push('a sign-in with no address drew ' + await drawn(''));
      if (globalThis.location.hash !== '#household') problems.push('the address after landing: ' + globalThis.location.hash);
      // Its menu: Household first, Activity (its Recent) there.
      const wr = (n) => [n, ...((n && n.children) || []).flatMap(wr)];
      const rail = wr(document.querySelector('.rail')).filter((n) => n.tagName === 'a').map((a) => a.getAttribute('href'));
      if (rail[0] !== '#household' || rail[1] !== '#home' || !rail.includes('#activity')) problems.push('its rail: ' + rail.join(' '));
      const hues = wr(document.querySelector('.rail')).filter((n) => n.tagName === 'a').map((a) => (/\bk-([a-z]+)/.exec(String(a.className || '')) || [])[1]).join(' ');
      if (hues !== 'teal blue indigo grey') problems.push('its rail\u2019s hues: ' + hues);
      const tabHues = wr(document.querySelector('.tabs')).filter((n) => n.tagName === 'a').map((a) => (/\bk-([a-z]+)/.exec(String(a.className || '')) || [])[1]).join(' ');
      if (tabHues !== 'teal blue indigo grey') problems.push('its tab bar\u2019s hues: ' + tabHues);
      const act = await drawn('#activity');
      if (/Household/.test(act)) problems.push('an address asked for drew the household page');
      if (!/Activity/.test(act)) problems.push('Activity\u2019s Recent not open to it: ' + act);
      as(['**']);
      if (/Household/.test(await drawn(''))) problems.push('an administrator with no address drew the household page');
      await drawn('#about');
    } finally {
      globalThis.fetch = savedFetchL;
      globalThis.history = hadHistory;
    }
    // The band's own ask: the network's change, which the household may not keep, said without buttons.
    as(HH);
    const savedFetchP = globalThis.fetch;
    globalThis.fetch = async (path) => {
      const p = String(path);
      const ok = (body) => ({ ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => JSON.stringify(body) });
      if (p === '/api/modules') return ok({ modules: [{ id: 'net', name: 'Network', enabled: true, available: true, base: true, nav: { section: 'network' }, permissions: [{ name: 'net.access' }, { name: 'net.write' }] }] });
      if (p === '/api/m/net/pending') return ok({ pending: { token: 't', remaining_sec: 30 } });
      return { ok: false, status: 404, headers: { get: () => 'application/json' }, json: async () => ({ error: { code: 'no', message: 'no' } }), text: async () => '{}' };
    };
    const band2 = el('div', { class: 'pending-band' });
    const got2 = document.querySelector;
    document.querySelector = (q) => (q === '.pending-band' ? band2 : got2(q));
    try {
      await app.refreshModules();
      await app.pollPendingBand();
      const w2 = (n) => [n, ...((n && n.children) || []).flatMap(w2)];
      if (!w2(band2).some((n) => /\bpending-band-item\b/.test(String(n.className || '')))) problems.push('the network\u2019s change not on the band');
      if (w2(band2).some((n) => n.tagName === 'button')) problems.push('the band\u2019s own ask offered the household buttons');
      app.paintPendingBand([]);
    } finally {
      document.querySelector = got2;
      globalThis.fetch = savedFetchP;
    }
    // An administrator: as before.
    as(['**']);
    if (app.householdFirst() || app.landing('') !== null) problems.push('an administrator lands on the household page');
    if (app.mayKeep(net, 'net') !== true) problems.push('an administrator may not keep it');
    // The page alone, for a role made that way: only it.
    as(['core.household.read', 'core.household.act']);
    if (!app.householdOnly() || app.householdFirst()) problems.push('the page alone isn’t the page alone');
    // The band, to the household: words, no buttons.
    as(HH);
    const band = el('div', { class: 'pending-band' });
    const got = document.querySelector;
    document.querySelector = (q) => (q === '.pending-band' ? band : got(q));
    try {
      app.paintPendingBand([{ id: 'net', token: 't', remaining_sec: 40, may_keep: false }]);
      const walk = (n) => [n, ...((n && n.children) || []).flatMap(walk)];
      const words = walk(band).map((n) => (n.children && n.children.length ? '' : n.textContent || '')).filter(Boolean).join(' | ');
      if (walk(band).some((n) => n.tagName === 'button')) problems.push('buttons in the band for one who may only look');
      if (!/A change to the network interfaces waits to be kept \| Someone who may change it has to keep it or roll it back/.test(words)) problems.push('the band\u2019s words: ' + words);
      app.paintPendingBand([{ id: 'net', token: 't', remaining_sec: 40, may_keep: true }]);
      if (!walk(band).some((n) => n.tagName === 'button')) problems.push('no buttons for one who may keep it');
      app.paintPendingBand([]);
    } finally {
      document.querySelector = got;
    }
  } finally {
    as(['**']);
  }
  if (problems.length) {
    console.error(`  FAIL the household, looking: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the household, looking: its page first and where it lands, the main pages to see, a waiting change said without buttons');
  }
} catch (err) {
  console.error(`  FAIL the household, looking, can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* COLOUR (1.172.0, decisions 307 and 310): a section's heading and a
 * Home tile carry their icon and their words in their hue, the menu's
 * entries their section's; a module's headings come from the shell. */
try {
  const app = await import('../web/app.js');
  const problems = [];
  const walk = (n) => [n, ...((n && n.children) || []).flatMap(walk)];
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const h = app.headTitle('Shares', 'share', 'pink');
  if (h.tagName !== 'h3' || !/\bhnhead3\b/.test(cls(h)) || !/\bk-pink\b/.test(cls(h)) || h.children[0].tagName !== 'svg' || h.children[1].textContent !== 'Shares') {
    problems.push('a heading: ' + cls(h) + ' ' + h.children.map((c) => c.tagName + ':' + c.textContent).join(','));
  }
  if (!/\bkhead\b/.test(cls(app.headTitle('X', 'list', 'grey', 'more')))) problems.push('a heading without its khead');
  if (!/\bmore\b/.test(cls(app.headTitle('X', 'list', 'grey', 'more')))) problems.push('a heading\u2019s own class dropped');
  // The tiles: each its hue and icon, as the app has them.
  const latest = new Map([['nas/disks', { level: 'good', facts: { free: 1e12, bytes: 2e12, disks: 2, mirrors: 2 } }],
    ['nas/shares', { facts: { shares: 2, people: 1 } }]]);
  const tiles = app.homeTiles(latest, null, '1.172.0', null, ['nas']);
  const hues = tiles.map((t) => t.key + ':' + t.icon + ':' + t.hue).join(' ');
  if (hues !== 'storage:data:green disks:disk:purple shares:share:pink panel:server:orange') problems.push('the NAS\u2019s tiles: ' + hues);
  const rt = app.homeTiles(new Map([['net/internet', { level: 'good' }], ['core/clients', { gauge: { ring: { center: '4', keys: [] } } }]]), [{ enabled: true, names: 10 }], null, null, ['router']);
  if (rt.map((t) => t.key + ':' + t.icon + ':' + t.hue).join(' ') !== 'internet:globe:blue devices:devices:teal blocking:shield:indigo') problems.push('the router\u2019s tiles: ' + rt.map((t) => t.key + ':' + t.hue).join(' '));
  const at = app.homeTiles(new Map([['apps/apps', { facts: { installed: 2, running: 2 } }], ['sys/status', { facts: { mem_pct: 30, root_free: 1e9, root_bytes: 2e9 } }]]), null, null, null, ['apps']);
  if (at.map((t) => t.key + ':' + t.hue).join(' ') !== 'apps:violet storage:green memory:teal') problems.push('the apps\u2019 tiles: ' + at.map((t) => t.key + ':' + t.hue).join(' '));
  // A module's page, Maintenance and Status get the shell's heading.
  const mt = app.moduleCtx('nas', el('div', {}), []).title('Shares', 'share', 'pink');
  if (!mt || !/\bk-pink\b/.test(cls(mt))) problems.push('a module\u2019s heading from the shell: ' + (mt && cls(mt)));
  const savedC = globalThis.fetch;
  globalThis.fetch = async () => ({ ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => ({}), text: async () => '{}' });
  try {
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    const m1 = el('div', {});
    app.maintNowView(m1);
    await new Promise((r) => setTimeout(r, 40));
    if (!/^Keeping it up to date:green/.test(headsOf(m1))) problems.push('Maintenance\u2019s headings from the shell: ' + headsOf(m1));
    const m2 = el('div', {});
    await app.statusNowView(m2);
    await new Promise((r) => setTimeout(r, 40));
    if (!/Storage:green/.test(headsOf(m2))) problems.push('Status\u2019s headings from the shell: ' + headsOf(m2));
  } finally {
    globalThis.fetch = savedC;
  }
  // The menu: each entry its section's hue.
  const mh = ['household', 'home', 'm/net', 'm/nas', 'm/apps', 'activity', 'settings', 'm/other'].map((id) => app.menuHue(id).trim()).join(' ');
  if (mh !== 'k-teal k-blue k-blue k-green k-violet k-indigo k-grey k-grey') problems.push('the menu\u2019s hues: ' + mh);
  if (problems.length) {
    console.error(`  FAIL colour: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   colour: headings and tiles with their icon and words in their hue');
  }
} catch (err) {
  console.error(`  FAIL colour, can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* HELP (1.171.0, decision 302): the ? beside a page's heading opens its
 * part of the manual in the drawer, from /docs/help.json, drawn as words;
 * the heading keeps its own words; a topic the manual lacks says so. */
try {
  const fs = await import('node:fs');
  const app = await import('../web/app.js');
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const texts = (n) => walk(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join(' | ');
  const problems = [];
  const helpFile = fs.readFileSync('web/docs/help.json', 'utf8');
  const saved = globalThis.fetch;
  const asked = [];
  globalThis.fetch = async (path) => {
    asked.push(String(path));
    // The first ask fails (a 404 with a body, as a proxy might send): not kept, asked again.
    if (String(path) === '/docs/help.json' && asked.filter((x) => x === '/docs/help.json').length === 1) return { ok: false, status: 404, json: async () => JSON.parse(helpFile) };
    if (String(path) === '/docs/help.json') return { ok: true, status: 200, json: async () => JSON.parse(helpFile) };
    return saved(path);
  };
  try {
    // Not there: said, and asked again at the next ?.
    await app.openHelp('nas');
    if (!/no manual page for this yet/.test(texts(document.querySelector('.drawer-body')))) problems.push('a failed ask drawn as: ' + texts(document.querySelector('.drawer-body')).slice(0, 80));
    // The button: an icon and a label, no words of its own in the heading.
    const b = app.helpButton('nas');
    const h2 = el('h2', { class: 'hntitle', text: 'NAS' });
    h2.append(b);
    if (texts(b) !== '' || b.getAttribute('aria-label') !== 'Help with this page' || b.getAttribute('data-topic') !== 'nas' || !/\bhelpq\b/.test(cls(b))) problems.push('the ? itself: ' + JSON.stringify([texts(b), b.attrs]));
    // Pressed: the NAS page's lead, its sections as links, the whole page.
    if (typeof b.onclick === 'function') await b.onclick({}); for (const fn of (b._on && b._on.click) || []) await fn({});
    await new Promise((r) => setTimeout(r, 20));
    const title = document.querySelector('.drawer-title').textContent;
    const body = document.querySelector('.drawer-body');
    const t = texts(body);
    if (title !== 'Help: NAS') problems.push('the drawer\u2019s title: ' + title);
    if (!/^The NAS module shows the disks plugged into the machine/.test(t)) problems.push('the lead: ' + t.slice(0, 120));
    if (!/On this page \| Share folders with the family \| Shares \| Accounts for shares only \| The disks \| Mirrors \| The monthly check \| Earlier versions \| Backups of other panels \| Open the full manual \u203a$/.test(t)) problems.push('the sections: ' + t.slice(-200));
    const links = walk(body).filter((n) => n.tagName === 'a').map((n) => n.attrs.href);
    if (links[0] !== '/docs/nas.html#share-folders-with-the-family' || links[links.length - 1] !== '/docs/nas.html') problems.push('the links: ' + links.join(', '));
    if (walk(body).some((n) => n.tagName === 'a' && n.attrs.target !== '_blank')) problems.push('a link that leaves the panel\u2019s page');
    // A list in the lead stays a list.
    const box = app.helpBody({ title: 'T', page: 'docs/t.html', lead: [{ text: 'a' }, { item: 'b' }, { item: 'c' }, { text: 'd' }], sections: [] });
    const shape = walk(box).filter((n) => n.tagName === 'p' || n.tagName === 'li' || n.tagName === 'ul').map((n) => n.tagName + ':' + (n.tagName === 'ul' ? '' : n.textContent)).join(',');
    if (shape !== 'p:a,ul:,li:b,li:c,p:d,p:') problems.push('a lead with a list: ' + shape);
    if (walk(box).some((n) => n.textContent === 'On this page')) problems.push('"On this page" with no sections');
    // A list, then words, then a list: two lists.
    const two = app.helpBody({ title: 'T', page: 'docs/t.html', lead: [{ item: 'a' }, { text: 'b' }, { item: 'c' }], sections: [] });
    if (walk(two).filter((n) => n.tagName === 'ul').length !== 2) problems.push('a list after words joined the list before them');
    // A module's page gets the shell's ?, for its own topic.
    const mq = app.moduleCtx('nas', el('div', {}), []).help();
    if (!mq || mq.getAttribute('data-topic') !== 'nas' || !/\bhelpq\b/.test(cls(mq))) problems.push('a module\u2019s ? from the shell: ' + (mq && JSON.stringify(mq.attrs)));
    // A topic the manual lacks.
    await app.openHelp('nothing');
    if (!/no manual page for this yet/.test(texts(document.querySelector('.drawer-body')))) problems.push('a missing topic: ' + texts(document.querySelector('.drawer-body')));
    // Asked once, however many times it is opened.
    await app.openHelp('home');
    if (asked.filter((x) => x === '/docs/help.json').length !== 2) problems.push('help.json asked ' + asked.filter((x) => x === '/docs/help.json').length + ' times, not once after the failed ask');
    if (document.querySelector('.drawer-title').textContent !== 'Help: Home') problems.push('home\u2019s title: ' + document.querySelector('.drawer-title').textContent);
    document.querySelector('.drawer-close') && (() => { const c = document.querySelector('.drawer-close'); if (typeof c.onclick === 'function') c.onclick(); for (const fn of (c._on && c._on.click) || []) fn(); })();
  } finally {
    globalThis.fetch = saved;
  }
  if (problems.length) {
    console.error(`  FAIL help: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   help: the ? opens the page\u2019s part of the manual, its sections and the whole page, asked once; the heading keeps its words');
  }
} catch (err) {
  console.error(`  FAIL help, can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* MANAGING ANOTHER PANEL (1.114.0; decisions 89-92): while another panel
 * is chosen, every request the page makes for an API or a module's page
 * goes to /peer/<fp>/, except signing in and out, which are this panel's;
 * and nothing does when none is chosen.
 */
try {
  const { peer, at } = await import('../web/peer.js');
  const app = await import('../web/app.js');
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const problems = [];
  const fp = 'b'.repeat(64);
  for (const [path, method, want] of [
    ['/api/users', 'GET', '/peer/' + fp + '/api/users'],
    ['/api/m/net/overview', 'POST', '/peer/' + fp + '/api/m/net/overview'],
    ['/modules/net/index.js', undefined, '/peer/' + fp + '/modules/net/index.js'],
    ['/api/events?ch=core.fleet', undefined, '/peer/' + fp + '/api/events?ch=core.fleet'],
    ['/api/session', 'GET', '/peer/' + fp + '/api/session'],
    ['/api/session', 'DELETE', '/api/session'],
    ['/api/session', 'POST', '/api/session'],
    ['/index.html', 'GET', '/index.html'],
  ]) {
    peer.fp = fp;
    if (at(path, method) !== want) problems.push(`${method || 'GET'} ${path} went to ${at(path, method)}, not ${want}`);
    peer.fp = '';
    if (at(path, method) !== path) problems.push(`${path} with no panel chosen went to ${at(path, method)}`);
  }
  // And the page's own requests go that way: the Accounts page, managing B.
  const savedFetch = globalThis.fetch;
  const asked = [];
  globalThis.fetch = async (path) => {
    asked.push(String(path));
    const body = String(path).endsWith('/api/users') ? { users: [] } : {};
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body,
      text: async () => JSON.stringify(body) };
  };
  try {
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    peer.fp = fp;
    await app.accountsView(el('div', {}));
    await new Promise((r) => setTimeout(r, 30));
    const astray = asked.filter((p) => p.startsWith('/api/') && !p.startsWith('/api/session'));
    if (!asked.some((p) => p === '/peer/' + fp + '/api/users')) problems.push('the Accounts page didn’t ask the managed panel: ' + asked.join(', '));
    if (astray.length) problems.push('requests went to this panel while managing another: ' + astray.join(', '));
  } finally {
    peer.fp = '';
    globalThis.fetch = savedFetch;
  }
  // A reply that is not JSON is said as it came, not as a parse error (1.114.1).
  globalThis.fetch = async () => ({ ok: false, status: 404, headers: { get: () => 'text/plain' },
    json: async () => { throw new Error('no'); }, text: async () => '404 page not found\n' });
  try {
    const main = el('div', {});
    await app.panelsView(main);
    await new Promise((r) => setTimeout(r, 30));
    const t = walk(main).map((k) => k.textContent).join(' | ');
    if (/JSON/.test(t) || !/404 page not found/.test(t)) problems.push('a reply that isn’t JSON reads: ' + t);
    try { window.listeners.hashchange(); } catch { /* cleanup */ }
  } finally {
    globalThis.fetch = savedFetch;
  }
  if (problems.length) {
    console.error(`  FAIL managing another panel: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   managing another panel: every request goes to it, signing in and out stay here');
  }
} catch (err) {
  console.error(`  FAIL managing another panel can’t be driven: ${err.message}`);
  failed++;
}

/* SHARING ACCOUNTS, driven (1.113.0; design/appliances.md, decisions 81-88).
 *
 * A paired panel that can share offers "Share accounts...": the code is
 * typed into shape, Next shows what is copied each way and each clash,
 * Share accounts waits until every clash is answered and sends the
 * choices with the code. A panel sharing says so, says a problem, and
 * stops in two presses; one too old to share says what it needs. An
 * account that may only read has nothing to press; the Accounts page
 * says which panels share its accounts.
 */
try {
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  const savedES = globalThis.EventSource;
  const shareStreams = [];
  class FakeES {
    constructor(url) { this.url = url; this.on = {}; this.closed = false; shareStreams.push(this); }
    addEventListener(name, fn) { this.on[name] = fn; }
    close() { this.closed = true; }
  }
  globalThis.EventSource = FakeES;
  const asked = [];
  let share = 'see';
  const paired = () => [
    { fingerprint: 'bbbb', short: 'BBBB', name: 'pi', address: '192.168.1.105:443', version: '1.113.0', online: true,
      can_share: true, share, accounts: share === 'accounts' ? { problem: 'pi couldn’t be reached to share accounts: timeout' } : undefined },
    { fingerprint: 'dddd', short: 'DDDD', name: 'old', address: '192.168.1.9:443', version: '1.112.0', online: true, share: 'see' },
  ];
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    asked.push(method + ' ' + path + ' ' + ((init && init.body) || ''));
    let body = {};
    if (String(path) === '/api/fleet' || String(path) === '/api/fleet?facts=1') {
      body = { self: { name: 'router', fingerprint: 'aaaa', short: 'AAAA', version: '1.113.0' }, paired: paired(), found: [], code: null };
    }
    if (String(path) === '/api/fleet/code' && method === 'POST') {
      body = { code: 'Q7QM-2XWD-9F', expires: new Date(Date.now() + 600000).toISOString(), name: 'router', short: 'AAAA',
        for: JSON.parse(init.body || '{}').share_with === 'bbbb' ? 'pi' : '' };
    }
    if (String(path) === '/api/fleet/peers/bbbb/share/preview') {
      body = { clashes: [{ kind: 'account', name: 'admin', here: { display_name: 'Router admin', roles: ['admin'] },
        there: { display_name: 'Pi admin', roles: ['admin'], two_factor: true } }], to_there: ['maria'], to_here: ['joe'] };
    }
    if (String(path) === '/api/fleet/peers/bbbb/share' && method === 'POST') { share = 'accounts'; body = { ok: true }; }
    if (String(path) === '/api/fleet/peers/bbbb/share' && method === 'DELETE') { share = 'see'; body = { ok: true, told: true }; }
    if (String(path) === '/api/users') body = { users: [] };
    if (String(path) === '/api/roles') body = { roles: [] };
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  const tick = (ms = 30) => new Promise((r) => setTimeout(r, ms));
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const texts = (n) => walk(n).map((k) => k.textContent).join(' | ');
  const buttons = (n) => walk(n).filter((k) => k.tagName === 'button');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({});
    for (const fn of (b._on && b._on.click) || []) await fn({});
  };
  const leave = async () => { try { window.listeners.hashchange(); } catch { /* cleanup ran */ } await tick(); };
  const problems = [];
  try {
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    let main = el('div', {});
    await app.panelsView(main);
    await tick();
    // Fleet's cards, at the top of Other panels (1.202.0, decision 412).
    const fleetTop = walk(main).find((n) => /\bpanelsfleet\b/.test(String((n.attrs && n.attrs.class) || n.className || '')));
    const cardsThere = fleetTop ? walk(fleetTop).filter((n) => /\bfleetcard\b/.test(String((n.attrs && n.attrs.class) || n.className || ''))) : [];
    if (!fleetTop || fleetTop.hidden || cardsThere.length !== 3 || main.children.indexOf(fleetTop) !== 1 || !/Other panels/.test(texts(main.children[0]))) {
      problems.push('the cards on Other panels: ' + (fleetTop ? cardsThere.length + ' cards, hidden ' + fleetTop.hidden : 'none'));
    }
    if (!/To share accounts, old needs version 1\.113 or later/.test(texts(main))) problems.push('a panel too old to share doesn’t say what it needs');
    // This side can show the code instead: for pi alone, and said so.
    asked.length = 0;
    await press(buttons(main).find((b) => b.textContent === 'Show a code to share accounts'));
    await tick();
    if (!asked.some((a) => a.startsWith('POST /api/fleet/code') && /"share_with":"bbbb"/.test(a))) {
      problems.push('the code to share wasn’t asked for pi: ' + asked.join('; '));
    }
    if (!/It only shares accounts with pi/.test(texts(main)) || !/Q7QM-2XWD-9F/.test(texts(main))) {
      problems.push('the code shown doesn’t say it is to share accounts with pi');
    }
    const start = buttons(main).find((b) => b.attrs['aria-label'] === 'Share accounts with pi');
    if (!start) throw new Error('no Share accounts for a panel that can');
    await press(start);
    const box = walk(main).find((n) => n.tagName === 'input' && n.attrs['aria-label'] === 'The code pi shows');
    if (!box) throw new Error('no place to type the code');
    box.value = 'k7qm2xwd9f';
    box.selectionStart = 10;
    for (const fn of box._on.input || []) await fn({ inputType: 'insertFromPaste' });
    if (box.value !== 'K7QM-2XWD-9F') problems.push('the code isn’t typed into shape: ' + box.value);
    // A refresh while typing leaves the box alone.
    shareStreams[shareStreams.length - 1].on['core.fleet']({ data: '{}' });
    await tick();
    if (!walk(main).includes(box)) problems.push('the code box is made again while it is typed in');
    await press(buttons(main).find((b) => b.textContent === 'Next'));
    await tick();
    const t = texts(main);
    if (!/Copied to pi: maria/.test(t) || !/Copied here: joe/.test(t)) problems.push('what is copied each way isn’t said: ' + t);
    if (!/Router admin/.test(t) || !/Pi admin · admin · two-factor on/.test(t)) problems.push('the clash isn’t shown with both versions');
    if (!asked.some((a) => a.startsWith('POST /api/fleet/peers/bbbb/share/preview') && /"code":"K7QM-2XWD-9F"/.test(a))) {
      problems.push('Next didn’t ask with the code: ' + asked.join('; '));
    }
    let go = buttons(main).find((b) => b.textContent === 'Share accounts');
    if (!go || !go.disabled) problems.push('Share accounts can be pressed before the clash is answered');
    const theirs = walk(main).find((n) => n.tagName === 'input' && n.attrs.type === 'radio' && n.attrs.value === 'there');
    theirs.checked = true;
    theirs.onchange({});
    await tick();
    go = buttons(main).find((b) => b.textContent === 'Share accounts');
    if (!go || go.disabled) throw new Error('answering the clash doesn’t allow sharing');
    asked.length = 0;
    await press(go);
    await tick();
    if (!asked.some((a) => a.startsWith('POST /api/fleet/peers/bbbb/share ') && /"keep":\{"account\/admin":"there"\}/.test(a)
      && /"code":"K7QM-2XWD-9F"/.test(a))) {
      problems.push('Share accounts didn’t send the code and the choice: ' + asked.join('; '));
    }
    if (!/shares accounts/.test(texts(main))) problems.push('a panel sharing accounts doesn’t say so');
    if (!/couldn’t be reached to share accounts/.test(texts(main))) problems.push('a sharing problem isn’t said');
    // Stopping: two presses.
    asked.length = 0;
    await press(buttons(main).find((b) => b.attrs['aria-label'] === 'Stop sharing accounts with pi'));
    if (asked.some((a) => a.startsWith('DELETE'))) problems.push('stopped on the first press');
    if (!/The accounts stay on both panels/.test(texts(main))) problems.push('stopping doesn’t say the accounts stay');
    await press(buttons(main).find((b) => b.textContent === 'Stop sharing'));
    await tick();
    if (!asked.some((a) => a.startsWith('DELETE /api/fleet/peers/bbbb/share'))) problems.push('Stop sharing sent nothing');
    await leave();

    // An account that may only read: nothing to press.
    app.adopt({ user: { username: 'op', id: 2 }, grants: ['core.fleet.read', 'core.event.subscribe'], csrf: 'stub',
      server: { version: 'test', uptime: 1, dev: false } });
    main = el('div', {});
    await app.panelsView(main);
    await tick();
    if (buttons(main).some((b) => /[Ss]har/.test(b.textContent))) problems.push('an account that may only read may share');
    await leave();

    // The Accounts page names the panels its accounts are shared with.
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    share = 'accounts';
    main = el('div', {});
    await app.accountsView(main);
    await tick();
    if (!/Shared with pi\. Change an account here and it changes there too/.test(texts(main))) {
      problems.push('the Accounts page doesn’t say its accounts are shared');
    }
    await leave();
  } catch (err) {
    problems.push(err.stack);
  } finally {
    globalThis.fetch = savedFetch;
    globalThis.EventSource = savedES;
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
  }
  if (problems.length) {
    console.error(`  FAIL sharing accounts: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   sharing accounts: the code, what is copied, each clash chosen, the problem said, stopped in two presses');
  }
} catch (err) {
  console.error(`  FAIL sharing accounts can’t be driven: ${err.message}`);
  failed++;
}

/* THE FLEET PAGE (1.179.0; design/appliances.md, decisions 347-349): in
 * the menu once there is another panel and where there is room; a card
 * each, this panel first, amber when one wants a look or is not
 * answering; a card opens to the rest; Manage for a panel managed from
 * here; its own stream; the menu following the pairings. */
try {
  const app = await import('../web/app.js');
  const problems = [];
  const savedFetch = globalThis.fetch;
  const savedES = globalThis.EventSource;
  const streams = [];
  class FakeES {
    constructor(url) { this.url = url; this.on = {}; this.closed = false; streams.push(this); }
    addEventListener(name, fn) { this.on[name] = fn; }
    close() { this.closed = true; }
  }
  const now = new Date();
  const ago = new Date(now.getTime() - 3 * 3600 * 1000).toISOString();
  let paired = [
    { fingerprint: 'bbbb', short: 'BBBB-0000', name: 'nas', address: '192.168.50.7:443', version: '1.179.0', online: true,
      modules: [{ id: 'nas', name: 'NAS' }, { id: 'sys', name: 'Status' }], uptime_sec: 90000, share: 'accounts', can_manage: true,
      paired_at: '2026-09-30T10:00:00Z', last_seen: now.toISOString(),
      status: { level: 'bad', title: 'One thing needs attention', problems: ['disk 2 is failing'] } },
    { fingerprint: 'dddd', short: 'DDDD-0000', name: 'garage', address: 'relay:garage.example.com', version: '1.178.0', online: false,
      modules: [{ id: 'apps', name: 'Self-hosted' }], share: 'accounts', can_manage: false, last_seen: ago,
      status: { level: 'good', title: 'Everything is working' } }];
  let seen = [{ fingerprint: 'eeee', short: 'EEEE-0000', name: 'attic', via: 'nas', hops: 3, online: true, version: '1.177.0',
    modules: [], status: { level: 'good', title: 'Everything is working' } }];
  const asked = [];
  globalThis.EventSource = FakeES;
  globalThis.fetch = async (path, init) => {
    asked.push(((init && init.method) || 'GET') + ' ' + path);
    let body = {};
    if (String(path).startsWith('/api/fleet')) {
      body = { self: { name: 'router', fingerprint: 'aaaa', short: 'AAAA-0000', version: '1.179.0',
        modules: [{ id: 'router', name: 'Router' }, { id: 'net', name: 'Network' }], uptime_sec: 3600,
        status: { level: 'good', title: 'Everything is working' } }, paired, seen, found: [] };
    }
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  const tick = (ms = 30) => new Promise((r) => setTimeout(r, ms));
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const texts = (n) => walk(n).map((k) => k.textContent).join(' | ');
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({});
    for (const fn of (b._on && b._on.click) || []) await fn({});
  };
  const leave = async () => { try { window.listeners.hashchange(); } catch { /* cleanup ran */ } await tick(); };
  try {
    // The menu (1.202.0, decision 411): Household after the machine's own, on a router, where there is room; Fleet never.
    const nasOn = [{ id: 'nas', name: 'NAS', enabled: true, available: true }];
    const all3 = ['router', 'nas', 'apps'].map((id) => ({ id, name: id, enabled: true, available: true }));
    const routerOn = [{ id: 'router', name: 'Router', enabled: true, available: true }];
    for (const [got, want] of [[app.menuIds(routerOn, false, true), 'home,m/net,household,activity,settings'],
      [app.menuIds(routerOn, false, false), 'home,m/net,activity,settings'],
      [app.menuIds(routerOn, true, true), 'household,home,m/net,activity,settings'],
      [app.menuIds(routerOn, false, true, 5), 'home,m/net,household,activity,settings'],
      [app.menuIds(nasOn, false, true), 'home,m/nas,activity,settings'],
      [app.menuIds(all3.slice(0, 2), false, true), 'home,m/net,m/nas,household,activity,settings'],
      [app.menuIds(all3, false, true), 'home,m/net,m/nas,m/apps,activity,settings'],
      // Five on a phone (1.180.0, decision 351): Household first, then the last kind.
      [app.menuIds(all3.slice(0, 2), false, true, 5), 'home,m/net,m/nas,activity,settings'],
      [app.menuIds(all3, false, true, 5), 'home,m/net,m/nas,activity,settings']]) {
      if (got.join() !== want) problems.push('the menu ' + got.join() + ', not ' + want);
    }
    // Household in Settings, with the people, when the menu has no room; Fleet is no entry.
    const people = app.settingsGroups([{ id: 'panels', label: 'Panels', group: 0, order: 2 }, { id: 'household', label: 'Household', group: 0, order: 2 },
      { id: 'accounts', label: 'Accounts', group: 4, order: 32 }], ['home', 'activity', 'settings']).find((g) => g.name === 'People');
    if (!people || people.items.map((i) => i.id + ':' + i.label).join() !== 'household:Household,accounts:Accounts,panels:Other panels') problems.push('in Settings: ' + JSON.stringify(people));

    // The words.
    const f = { self: { name: 'r', fingerprint: 'a', status: { level: 'good', title: 'Fine' } }, paired: [{ name: 'p', share: 'see', online: true }],
      seen: [{ name: 's', via: 'p', online: true }] };
    if (app.fleetCount(f) !== 2 || app.fleetCount(null) !== 0 || app.fleetCount({ paired: [{}] }) !== 1) problems.push('fleetCount');
    const ps = app.fleetPanels(f);
    if (ps.map((p) => p.name + ':' + (p.me ? 'me' : p.how)).join() !== 'r:me,p:paired,s:through') problems.push('the list: ' + JSON.stringify(ps));
    if (app.fleetPanels({ self: f.self, paired: [{ name: 'x', share: 'accounts' }] })[1].how !== 'accounts') problems.push('sharing isn’t said');
    if (app.fleetPanels(null).length || app.fleetPanels({}).length) problems.push('no list from nothing');
    const w = (p) => app.fleetWords(p);
    if (w({ me: true }).state !== 'Checking' || w({ me: true }).amber) problems.push('this panel before its line');
    if (w({ online: false }).state !== 'Not heard from yet' || !w({ online: false }).amber) problems.push('never heard from');
    if (!/^Not answering since /.test(w({ online: false, last_seen: ago }).state)) problems.push('not answering: ' + w({ online: false, last_seen: ago }).state);
    if (w({ online: true }).state !== 'Answering' || w({ online: true }).amber) problems.push('answering with no line');
    if (!w({ online: true, status: { level: 'bad', title: 'X' } }).amber || !w({ me: true, status: { level: 'bad', title: 'X' } }).amber) problems.push('bad isn’t amber');
    if (w({ online: true, status: { level: 'unknown', title: 'Not reporting' } }).amber) problems.push('unknown is amber');
    const nasW = w({ online: true, version: '1.2', uptime_sec: 7200, modules: [{ id: 'nas' }, { id: 'apps' }], how: 'accounts' });
    if (nasW.line !== 'NAS, Self-hosted \u00b7 version 1.2 \u00b7 up 2h 0m' || nasW.icon !== 'data' || nasW.hue !== 'green' || nasW.tag !== 'Shares accounts') {
      problems.push('a NAS: ' + JSON.stringify(nasW));
    }
    const bare = w({ online: true, how: 'paired' });
    if (bare.line !== '' || bare.icon !== 'server' || bare.hue !== 'orange' || bare.tag !== 'Paired') problems.push('a bare one: ' + JSON.stringify(bare));
    if (w({ how: 'through', via: 'nas' }).tag !== 'Through nas' || w({ me: true }).tag !== 'This panel') problems.push('the tags');
    if (w({ modules: [{ id: 'router' }] }).icon !== 'globe') problems.push('a router');
    const S = app.fleetSentence;
    const me = { me: true, name: 'r' };
    if (S([]) !== '' || S([me]) !== 'Just this panel.' || S([me, { name: 'a', online: true }]) !== '2 panels, all working.') problems.push('the line: ' + S([me, { name: 'a', online: true }]));
    const line = S([{ ...me, status: { level: 'bad' } }, { name: 'a', online: true, status: { level: 'bad' } }, { name: 'b', online: false },
      { name: 'c', online: false, status: { level: 'bad' } }, { name: 'd', online: false }]);
    if (line !== '5 panels. r and a need a look. b, c and d aren’t answering.') problems.push('the line: ' + line);
    if (S([me, { name: 'a', online: true, status: { level: 'bad' } }]) !== '2 panels. a needs a look.') problems.push('one bad: ' + S([me, { name: 'a', online: true, status: { level: 'bad' } }]));
    if (S([me, { name: 'b', online: false }]) !== '2 panels. b isn’t answering.') problems.push('one quiet');
    const facts = (p) => Object.fromEntries(app.fleetFacts(p));
    let fx = facts({ how: 'through', via: 'nas', hops: 3, online: true, short: 'K', modules: [{ id: 'nas', name: 'NAS' }, { id: 'sys', name: 'Status' }] });
    if (fx.Reached !== 'Through nas, 3 panels away' || fx.Accounts !== 'Its own' || fx['Last answered'] !== 'Now' || fx.Does !== 'Status' || fx.Key !== 'K') {
      problems.push('through: ' + JSON.stringify(fx));
    }
    if (facts({ how: 'through', via: 'nas', hops: 2 }).Reached !== 'Through nas') problems.push('two away');
    fx = facts({ how: 'paired', address: 'relay:g.example.com', online: false, paired_at: '2026-09-30T10:00:00Z', uptime_sec: 60 });
    if (fx.Reached !== 'Paired, through the relay' || fx['Last answered'] !== 'Not yet' || fx['Paired on'] !== '30 Sep 2026' || fx['Up for'] !== '1m 0s') {
      problems.push('paired: ' + JSON.stringify(fx));
    }
    if (facts({ how: 'paired' }).Reached !== 'Paired, at an address not known yet') problems.push('no address');
    if (facts({ how: 'accounts' }).Accounts !== 'Shared with this panel') problems.push('shared');
    fx = facts({ me: true, version: '1' });
    if ('Accounts' in fx || 'Last answered' in fx || fx.Reached !== 'This is the panel you are on' || fx.Version !== '1') problems.push('this one: ' + JSON.stringify(fx));
    if (!/^Not answering since /.test(facts({ online: false, last_seen: ago }).Status)) problems.push('the status in the drawer');
    if (!facts({ online: false, last_seen: ago })['Last answered']) problems.push('when it last answered');

    // Driven.
    app.adopt({ user: { username: 'op', id: 2 }, grants: ['core.fleet.read', 'core.event.subscribe', 'core.module.read'], csrf: 'stub',
      server: { version: 'test', uptime: 1, dev: false } });
    await app.loadHomePanels();
    if (!app.fleetHere()) problems.push('three other panels and no Fleet');
    // #fleet, an old link, is under Settings, as Other panels (1.202.0).
    if (app.menuOf('fleet', [{ id: 'panels', label: 'Panels', group: 0, order: 1 }]) !== 'settings') problems.push('#fleet is under ' + app.menuOf('fleet', [{ id: 'panels', label: 'Panels', group: 0, order: 1 }]));
    let main = el('div', {});
    const savedSI = globalThis.setInterval;
    const every = [];
    globalThis.setInterval = (fn, ms) => { every.push([fn, ms]); return savedSI(() => {}, 3600000); };
    try { await app.fleetView(main); } finally { globalThis.setInterval = savedSI; }
    await tick();
    // This panel's own line, asked again each minute: core.fleet does not carry it.
    const minute = every.find(([, ms]) => ms === 60000);
    if (!minute) problems.push('this panel\u2019s line isn’t asked again: ' + every.map(([, ms]) => ms));
    else {
      const before = asked.length;
      minute[0]();
      await tick();
      if (!asked.slice(before).includes('GET /api/fleet?facts=1')) problems.push('the minute asked nothing');
    }
    if (!asked.includes('GET /api/fleet?facts=1')) problems.push('this panel\u2019s own line not asked for: ' + asked.join('; '));
    const t = texts(main);
    if (!/4 panels\. nas needs a look\. garage isn’t answering\./.test(t)) problems.push('the line: ' + t);
    const cards = walk(main).filter((n) => /\bfleetcard\b/.test(cls(n)));
    if (cards.map((c) => c.attrs['data-fp']).join() !== 'aaaa,bbbb,dddd,eeee') problems.push('the cards: ' + cards.map((c) => c.attrs['data-fp']));
    const amber = cards.map((c) => /\bamber\b/.test(cls(c)));
    if (amber.join() !== 'false,true,true,false') problems.push('amber: ' + amber);
    if (!/\bk-blue\b/.test(cls(cards[0])) || !/\bk-green\b/.test(cls(cards[1]))) problems.push('the hues: ' + cards.map(cls));
    if (!/This panel/.test(texts(cards[0])) || !/Everything is working/.test(texts(cards[0])) || !/Router \u00b7 version 1\.179\.0 \u00b7 up 1h 0m/.test(texts(cards[0]))) problems.push('this panel\u2019s card: ' + texts(cards[0]));
    if (!/Through nas/.test(texts(cards[3]))) problems.push('seen through');
    if (/No other panel yet/.test(t)) problems.push('says alone with others');
    // A card opens.
    await press(cards[1]);
    await tick();
    let d = document.querySelector('.drawer-body');
    let dt = texts(d);
    if (!/disk 2 is failing/.test(dt) || !/Shared with this panel/.test(dt) || !/Paired, 192\.168\.50\.7:443/.test(dt) || !/1d 1h/.test(dt)) problems.push('the drawer: ' + dt);
    if (!walk(d).some((n) => n.tagName === 'button' && n.textContent === 'Manage nas')) problems.push('no Manage for one managed from here');
    if (!walk(d).some((n) => n.tagName === 'a' && n.attrs.href === '#panels')) problems.push('no way to Other panels');
    // Words, in the page's letters, not the figures' monospace.
    if (!walk(d).some((n) => n.tagName === 'dl' && cls(n) === 'kv words')) problems.push('the drawer\u2019s facts aren’t words');
    // Managing another panel already: no Manage from its pages.
    {
      const { peer } = await import('../web/peer.js');
      peer.fp = 'dddd';
      await press(cards[1]);
      await tick();
      peer.fp = '';
      if (walk(document.querySelector('.drawer-body')).some((n) => n.tagName === 'button' && /^Manage/.test(n.textContent))) {
        problems.push('Manage while managing another panel');
      }
      await press(cards[1]);
      await tick();
    }
    // Followed: what it says changes, the drawer with it.
    const es = streams[streams.length - 1];
    if (!es || !/ch=core\.fleet$/.test(decodeURIComponent(es.url))) throw new Error('the page opened no stream of its own');
    paired = [{ ...paired[0], status: { level: 'good', title: 'Everything is working' } }, paired[1]];
    es.on['core.fleet']({ data: '{}' });
    await tick();
    dt = texts(document.querySelector('.drawer-body'));
    if (/disk 2 is failing/.test(dt)) problems.push('the drawer kept what is gone: ' + dt);
    // One not managed from here: no Manage.
    await press(walk(main).filter((n) => /\bfleetcard\b/.test(cls(n)))[2]);
    await tick();
    d = document.querySelector('.drawer-body');
    if (walk(d).some((n) => n.tagName === 'button' && /^Manage/.test(n.textContent))) problems.push('Manage for one not managed from here');
    // This one's: no way to Other panels, nothing to manage.
    await press(walk(main).filter((n) => /\bfleetcard\b/.test(cls(n)))[0]);
    await tick();
    d = document.querySelector('.drawer-body');
    if (walk(d).some((n) => n.tagName === 'a' || n.tagName === 'button')) problems.push('this panel\u2019s drawer has something to press');
    // Managing another panel, its list is not this one's: the menu stays.
    const { peer } = await import('../web/peer.js');
    const had = { paired, seen };
    paired = [];
    seen = [];
    peer.fp = 'bbbb';
    es.on['core.fleet']({ data: '{}' });
    await tick();
    peer.fp = '';
    if (!app.fleetHere()) problems.push('another panel\u2019s list took Fleet out of this one\u2019s menu');
    // The menu never has Fleet (1.202.0); alone, the page says so.
    const railHas = () => walk(document.querySelector('.rail')).some((n) => n.attrs && n.attrs.href === '#fleet');
    es.on['core.fleet']({ data: '{}' });
    await tick();
    if (app.fleetHere() || railHas()) problems.push('Fleet in the menu with no other panel');
    if (!/No other panel yet/.test(texts(main)) || !/Just this panel\./.test(texts(main))) problems.push('alone: ' + texts(main));
    const settings = el('div', {});
    await app.settingsView(settings);
    if (walk(settings).some((n) => n.attrs && n.attrs.href === '#fleet')) problems.push('Fleet in Settings');
    ({ paired, seen } = had);
    es.on['core.fleet']({ data: '{}' });
    await tick();
    if (!app.fleetHere() || railHas()) problems.push('a pairing brings Fleet into the menu, or no fleet here');
    await leave();
    if (!es.closed) problems.push('its stream stays open after it is left');
    // Other panels follows the pairings too.
    paired = [];
    seen = [];
    main = el('div', {});
    await app.panelsView(main);
    await tick();
    if (app.fleetHere()) problems.push('Other panels, read with none, left Fleet in the menu');
    await leave();
  } catch (err) {
    problems.push(err.stack);
  } finally {
    globalThis.fetch = savedFetch;
    globalThis.EventSource = savedES;
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
  }
  if (problems.length) {
    console.error(`  FAIL the Fleet page: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the Fleet page: in the menu where there is room, a card each, amber, opened, followed, Manage, alone');
  }
} catch (err) {
  console.error(`  FAIL the Fleet page can’t be driven: ${err.message}`);
  failed++;
}

/* REQUESTS BETWEEN PANELS (1.180.0; design/appliances.md, decisions
 * 352-358): the words; on the Fleet page, answered and put away, with the
 * way back to them said; asked from a router's drawer, not one through the
 * relay; on Other panels, all of them, and asked from a router's row. */
try {
  const app = await import('../web/app.js');
  const problems = [];
  const savedFetch = globalThis.fetch;
  const savedES = globalThis.EventSource;
  class FakeES {
    constructor(url) { this.url = url; this.on = {}; }
    addEventListener(name, fn) { this.on[name] = fn; }
    close() {}
  }
  const now = new Date().toISOString();
  const W = app.requestWords;
  // The words.
  const base = { peer_name: 'gw', name: 'media', address: '10.0.1.7', made_at: now, decided_at: now };
  const words = (o) => W({ ...base, ...o });
  if (words({ direction: 'in', state: 'waiting', made_by: 'robin' }).text !== 'gw asks for a fixed address and the name media'
    || !words({ direction: 'in', state: 'waiting' }).amber || !words({ direction: 'in', state: 'waiting', made_by: 'robin' }).detail.includes('asked by robin')) {
    problems.push('in, waiting: ' + JSON.stringify(words({ direction: 'in', state: 'waiting' })));
  }
  if (!/Keep it in the band/.test(words({ direction: 'in', state: 'applying' }).text) || !words({ direction: 'in', state: 'applying' }).amber) problems.push('in, applying');
  if (words({ direction: 'in', state: 'done', decided_by: 'ann' }).text !== 'gw keeps 10.0.1.7, named media'
    || !words({ direction: 'in', state: 'done', decided_by: 'ann' }).detail.includes('approved by ann') || words({ direction: 'in', state: 'done' }).amber) problems.push('in, done');
  if (!/^Refused: gw asked for/.test(words({ direction: 'in', state: 'refused' }).text)) problems.push('in, refused');
  if (words({ direction: 'out', state: 'waiting' }).text !== 'Asked gw for a fixed address and the name media' || words({ direction: 'out', state: 'waiting' }).amber) problems.push('out, waiting');
  if (words({ direction: 'out', state: 'applying' }).text !== 'gw approved a fixed address and the name media') problems.push('out, applying');
  if (words({ direction: 'out', state: 'done' }).text !== 'gw keeps 10.0.1.7 for this panel, named media') problems.push('out, done');
  if (words({ direction: 'out', state: 'refused' }).text !== 'gw refused a fixed address and the name media' || !words({ direction: 'out', state: 'refused' }).amber) problems.push('out, refused');
  if (W({ direction: 'out', state: 'waiting', peer_name: 'gw' }).text !== 'Asked gw for a fixed address') problems.push('no name');
  for (const [n, want] of [['Media Box', 'media-box'], ['--x--', 'x'], ['a'.repeat(70), 'a'.repeat(63)], ['caf\u00e9 1', 'caf-1'], ['', '']]) {
    if (app.slugName(n) !== want) problems.push('slugName(' + n + ') = ' + app.slugName(n));
  }
  if (app.slugName('a'.repeat(62) + '-b') !== 'a'.repeat(62)) problems.push('a cut name ends in a dash: ' + app.slugName('a'.repeat(62) + '-b'));
  if (!app.isRouter({ modules: [{ id: 'router' }] }) || !app.isRouter({ modules: [{ id: 'dhcp' }] }) || app.isRouter({ modules: [{ id: 'nas' }] }) || app.isRouter({})) problems.push('isRouter');
  if (!app.askable({ modules: [{ id: 'router' }], address: '10.0.1.1:443' }) || app.askable({ modules: [{ id: 'router' }], address: 'relay:gw.example.com' })) problems.push('askable');

  // Driven.
  const asked = [];
  let reqs;
  const fresh = () => {
    reqs = { in: [{ id: 'r1', direction: 'in', peer: 'nnnn', peer_name: 'nas', kind: 'address', name: 'nas', address: '10.0.1.5', state: 'waiting', made_at: now },
      { id: 'r3', direction: 'in', peer: 'oooo', peer_name: 'old', kind: 'address', name: 'old', address: '10.0.1.9', state: 'done', closed: true, made_at: now }],
    out: [{ id: 'r2', direction: 'out', peer: 'gggg', peer_name: 'gw', kind: 'address', name: 'media', address: '10.0.1.7', state: 'done', made_at: now }] };
  };
  fresh();
  let refuseAsk = '';
  // This panel a router too: it is not asked of itself.
  const fleetBody = () => ({ self: { name: 'Media Box', fingerprint: 'aaaa', short: 'A', version: '1', status: { level: 'good', title: 'Fine' }, modules: [{ id: 'router', name: 'Router' }] },
    paired: [{ fingerprint: 'gggg', short: 'G', name: 'gw', address: '10.0.1.1:443', online: true, modules: [{ id: 'router', name: 'Router' }], share: 'see', status: { level: 'good', title: 'Fine' } },
      { fingerprint: 'ffff', short: 'F', name: 'far', address: 'relay:far.example.com', online: true, modules: [{ id: 'router', name: 'Router' }], share: 'see', status: { level: 'good', title: 'Fine' } }],
    seen: [], found: [] });
  globalThis.EventSource = FakeES;
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    asked.push(method + ' ' + path + ' ' + ((init && init.body) || ''));
    let body = {};
    let status = 200;
    const p = String(path);
    if (p === '/api/fleet/requests' && method === 'GET') body = reqs;
    else if (p === '/api/fleet/requests' && method === 'POST') {
      if (refuseAsk) { status = 502; body = { error: { code: 'not_asked', message: refuseAsk } }; } else {
        const b = JSON.parse(init.body);
        reqs.out.unshift({ id: 'r9', direction: 'out', peer: b.to, peer_name: 'gw', kind: 'address', name: b.name, address: '10.0.1.7', state: 'waiting', made_at: now });
        body = reqs.out[0];
      }
    } else if (/\/approve$/.test(p)) { reqs.in[0] = { ...reqs.in[0], state: 'applying' }; }
    else if (/\/close$/.test(p)) { reqs.out[0] = { ...reqs.out[0], closed: true }; }
    else if (p.startsWith('/api/fleet')) body = fleetBody();
    const text = JSON.stringify(body);
    return { ok: status === 200, status, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  const tick = (ms = 30) => new Promise((r) => setTimeout(r, ms));
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const texts = (n) => walk(n).map((k) => k.textContent).join(' | ');
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const buttons = (n) => walk(n).filter((k) => k.tagName === 'button');
  const press = async (b) => { if (typeof b.onclick === 'function') await b.onclick({}); for (const fn of (b._on && b._on.click) || []) await fn({}); };
  const leave = async () => { try { window.listeners.hashchange(); } catch { /* cleanup ran */ } await tick(); };
  const rowsOf = (main) => walk(main).filter((n) => /\bfleetreq\b/.test(cls(n)));
  const reqSection = (main) => walk(main).find((n) => /\bfleetreqs\b/.test(cls(n)));
  try {
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    let main = el('div', {});
    await app.fleetView(main);
    await tick();
    // On Fleet: the two not put away, asked of this panel first; the one put away not.
    let rows = rowsOf(main);
    if (rows.map((r) => r.attrs['data-id']).join() !== 'in/r1,out/r2' || reqSection(main).hidden) problems.push('the requests on Fleet: ' + rows.map((r) => r.attrs['data-id']));
    if (!/\bamber\b/.test(cls(rows[0])) || /\bamber\b/.test(cls(rows[1]))) problems.push('amber: ' + rows.map(cls));
    if (buttons(rows[0]).map((b) => b.textContent).join() !== 'Approve,Refuse') problems.push('a waiting one\u2019s buttons: ' + buttons(rows[0]).map((b) => b.textContent));
    if (buttons(rows[1]).map((b) => b.textContent).join() !== 'Close') problems.push('an answered one\u2019s: ' + buttons(rows[1]).map((b) => b.textContent));
    // Approve.
    asked.length = 0;
    await press(buttons(rows[0])[0]);
    await tick();
    if (!asked.some((a) => a.startsWith('POST /api/fleet/requests/in/r1/approve'))) problems.push('Approve sent ' + asked.join('; '));
    if (!/Keep it in the band/.test(texts(main))) problems.push('approved, not said: ' + texts(main));
    // Put away: gone here, and where it stays is said.
    const putAway = walk(main).find((n) => n.tagName === 'p' && /Put away here/.test(texts(n)));
    if (!putAway || !putAway.hidden) problems.push('the way back is said before anything is put away');
    await press(buttons(rowsOf(main)[1]).find((b) => b.textContent === 'Close'));
    await tick();
    if (!asked.some((a) => a.startsWith('POST /api/fleet/requests/out/r2/close'))) problems.push('Close sent ' + asked.join('; '));
    if (rowsOf(main).length !== 1 || putAway.hidden || !walk(putAway).some((n) => n.tagName === 'a' && n.attrs.href === '#panels')) problems.push('put away: ' + texts(main));
    // A refusal from the server is said on its row.
    const savedF2 = globalThis.fetch;
    globalThis.fetch = async (path, init) => (/\/refuse$/.test(String(path))
      ? { ok: false, status: 409, headers: { get: () => 'application/json' }, json: async () => ({ error: { code: 'answered', message: 'That request has been answered.' } }), text: async () => '{"error":{"code":"answered","message":"That request has been answered."}}' }
      : savedF2(path, init));
    reqs.in[0] = { ...reqs.in[0], state: 'waiting' };
    await leave();
    main = el('div', {});
    await app.fleetView(main);
    await tick();
    await press(buttons(rowsOf(main)[0]).find((b) => b.textContent === 'Refuse'));
    await tick();
    globalThis.fetch = savedF2;
    if (!/That request has been answered\./.test(texts(rowsOf(main)[0]))) problems.push('a refusal not said: ' + texts(rowsOf(main)[0]));
    // Asked from a router's drawer: the name filled in from this panel's.
    await press(walk(main).find((n) => /\bfleetcard\b/.test(cls(n)) && n.attrs['data-fp'] === 'gggg'));
    await tick();
    let d = document.querySelector('.drawer-body');
    let input = walk(d).find((n) => n.tagName === 'input' && n.attrs['aria-label'] === 'The name to ask for');
    if (!input || input.value !== 'media-box') problems.push('the name to ask for: ' + (input && input.value));
    else {
      input.value = 'mediabox';
      refuseAsk = 'gw wasn’t asked: This router doesn’t see Media Box on its network.';
      asked.length = 0;
      await press(buttons(d).find((b) => b.textContent === 'Ask'));
      await tick();
      if (!/doesn’t see Media Box/.test(texts(document.querySelector('.drawer-body')))) problems.push('a refused ask not said');
      refuseAsk = '';
      await press(buttons(document.querySelector('.drawer-body')).find((b) => b.textContent === 'Ask'));
      await tick();
      if (!asked.some((a) => a.startsWith('POST /api/fleet/requests ') && /"to":"gggg"/.test(a) && /"kind":"address"/.test(a) && /"name":"mediabox"/.test(a))) problems.push('Ask sent ' + asked.join('; '));
      d = document.querySelector('.drawer-body');
      if (walk(d).some((n) => n.tagName === 'input') || !/Asked gw for a fixed address and the name mediabox/.test(texts(d))) problems.push('asked, the drawer: ' + texts(d));
    }
    // Not of one through the relay.
    await press(walk(main).find((n) => /\bfleetcard\b/.test(cls(n)) && n.attrs['data-fp'] === 'ffff'));
    await tick();
    if (walk(document.querySelector('.drawer-body')).some((n) => n.tagName === 'input')) problems.push('a router through the relay can be asked');
    // Nor of this one.
    await press(walk(main).find((n) => /\bfleetcard\b/.test(cls(n)) && n.attrs['data-fp'] === 'aaaa'));
    await tick();
    if (walk(document.querySelector('.drawer-body')).some((n) => n.tagName === 'input')) problems.push('this panel can be asked');
    await leave();

    // Nothing asked: no Requests on Fleet. The last put away: the way back to it stays said.
    reqs = { in: [], out: [] };
    main = el('div', {});
    await app.fleetView(main);
    await tick();
    if (!reqSection(main).hidden) problems.push('Requests with none');
    await leave();
    reqs = { in: [], out: [{ id: 'r2', direction: 'out', peer: 'gggg', peer_name: 'gw', kind: 'address', name: 'media', address: '10.0.1.7', state: 'done', made_at: now }] };
    main = el('div', {});
    await app.fleetView(main);
    await tick();
    await press(buttons(rowsOf(main)[0]).find((b) => b.textContent === 'Close'));
    await tick();
    if (rowsOf(main).length || reqSection(main).hidden) problems.push('the last put away took the way back with it');
    await leave();

    // Somebody who may only look: nothing to press, nothing to ask.
    app.adopt({ user: { username: 'op', id: 2 }, grants: ['core.fleet.read', 'core.event.subscribe'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    fresh();
    main = el('div', {});
    await app.fleetView(main);
    await tick();
    if (rowsOf(main).some((r) => buttons(r).length)) problems.push('an operator can answer');
    await press(walk(main).find((n) => /\bfleetcard\b/.test(cls(n)) && n.attrs['data-fp'] === 'gggg'));
    await tick();
    if (walk(document.querySelector('.drawer-body')).some((n) => n.tagName === 'input')) problems.push('an operator can ask');
    await leave();

    // Other panels: every one, the one put away too, and asked from the router's row.
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    fresh();
    main = el('div', {});
    await app.panelsView(main);
    await tick();
    rows = rowsOf(main);
    if (rows.map((r) => r.attrs['data-id']).join() !== 'in/r1,in/r3,out/r2') problems.push('on Other panels: ' + rows.map((r) => r.attrs['data-id']));
    if (rows.some((r) => buttons(r).some((b) => b.textContent === 'Close'))) problems.push('Close on Other panels');
    const askB = buttons(main).find((b) => b.attrs['aria-label'] === 'Ask gw for a fixed address');
    if (!askB || buttons(main).some((b) => b.attrs['aria-label'] === 'Ask far for a fixed address')) problems.push('the ask on the routers\u2019 rows');
    else {
      await press(askB);
      input = walk(main).find((n) => n.tagName === 'input' && n.attrs['aria-label'] === 'The name to ask for');
      if (!input || input.value !== 'media-box') problems.push('the row\u2019s name: ' + (input && input.value));
      await press(buttons(main).find((b) => b.textContent === 'Cancel'));
      if (walk(main).some((n) => n.tagName === 'input' && n.attrs['aria-label'] === 'The name to ask for')) problems.push('Cancel left the form');
      await press(buttons(main).find((b) => b.attrs['aria-label'] === 'Ask gw for a fixed address'));
      asked.length = 0;
      await press(buttons(main).find((b) => b.textContent === 'Ask'));
      await tick();
      if (!asked.some((a) => a.startsWith('POST /api/fleet/requests ') && /"name":"media-box"/.test(a))) problems.push('the row asked ' + asked.join('; '));
      if (walk(main).some((n) => n.tagName === 'input' && n.attrs['aria-label'] === 'The name to ask for')) problems.push('asked, the form stays');
    }
    await leave();
  } catch (err) {
    problems.push(err.stack);
  } finally {
    globalThis.fetch = savedFetch;
    globalThis.EventSource = savedES;
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
  }
  if (problems.length) {
    console.error(`  FAIL requests between panels: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   requests between panels: the words, answered, put away and where they stay, asked from a router, not through the relay');
  }
} catch (err) {
  console.error(`  FAIL requests between panels can’t be driven: ${err.message}`);
  failed++;
}

/* A SHARE FROM THE NAS (1.182.0; design/appliances.md, decisions 362-365):
 * the words; asked from a NAS's drawer on Fleet and its row under Other
 * panels -- a share chosen, to read or write too, not write where it
 * cannot be; not offered with Self-hosted off nor through the relay; Stop
 * using asked twice; and the Apps page offering the share beside the
 * disks, as itself. */
try {
  const app = await import('../web/app.js');
  const problems = [];
  const savedFetch = globalThis.fetch;
  const savedES = globalThis.EventSource;
  const streams = [];
  class FakeES { constructor(url) { this.url = url; this.on = {}; streams.push(this); } addEventListener(n, fn) { this.on[n] = fn; } close() {} }
  const now = new Date().toISOString();
  const W = (o) => app.requestWords({ kind: 'share', peer_name: 'nas', name: 'Films', account: 'panel-media', made_at: now, decided_at: now, ...o });
  // The words.
  for (const [o, text, amber, detail] of [
    [{ direction: 'in', state: 'waiting', made_by: 'robin' }, 'nas asks for the share Films', true, 'to read'],
    [{ direction: 'in', state: 'waiting', write: true }, 'nas asks for the share Films', true, 'to read and write'],
    [{ direction: 'in', state: 'applying' }, 'Approved for nas: the share Films is being given', true, 'to read'],
    [{ direction: 'in', state: 'done', decided_by: 'ann' }, 'nas may read Films', false, 'as panel-media'],
    [{ direction: 'in', state: 'done', write: true }, 'nas may read and write Films', false, 'as panel-media'],
    [{ direction: 'in', state: 'ended' }, 'nas doesn’t use Films any more', false, ''],
    [{ direction: 'in', state: 'refused' }, 'Refused: nas asked for the share Films', false, 'to read'],
    [{ direction: 'out', state: 'waiting' }, 'Asked nas for the share Films', false, 'to read'],
    [{ direction: 'out', state: 'applying' }, 'nas approved the share Films', false, 'it is being given there'],
    [{ direction: 'out', state: 'done', mount: '/srv/nasfilms' }, 'Films from nas, at /srv/nasfilms, for the apps', false, 'to read'],
    [{ direction: 'out', state: 'done' }, 'nas gave Films; not mounted here yet', true, 'to read'],
    [{ direction: 'out', state: 'ended' }, 'Films from nas, not used here any more', false, ''],
    [{ direction: 'out', state: 'refused', write: true }, 'nas refused the share Films', true, 'to read and write'],
  ]) {
    const w = W(o);
    if (w.text !== text || Boolean(w.amber) !== amber || (detail && w.detail[0] !== detail)) problems.push(JSON.stringify(o) + ': ' + JSON.stringify(w));
  }
  if (!W({ direction: 'in', state: 'waiting', made_by: 'robin' }).detail.includes('asked by robin')) problems.push('who asked');
  if (!W({ direction: 'out', state: 'done', mount: '/x' }).stop || !W({ direction: 'out', state: 'done' }).stop || W({ direction: 'in', state: 'done' }).stop || W({ direction: 'out', state: 'ended' }).stop) problems.push('Stop using offered wrongly');
  if (!app.isNAS({ modules: [{ id: 'nas' }] }) || app.isNAS({ modules: [{ id: 'apps' }] })) problems.push('isNAS');

  // Driven.
  const asked = [];
  let reqs = { in: [], out: [{ id: 's1', direction: 'out', kind: 'share', peer: 'nnnn', peer_name: 'nas', name: 'Films', account: 'panel-media', state: 'done', mount: '/srv/nasfilms', made_at: now }] };
  let mods = [{ id: 'apps', name: 'Self-hosted', enabled: true, available: true }];
  const fleetBody = () => ({ self: { name: 'media', fingerprint: 'aaaa', short: 'A', version: '1', status: { level: 'good', title: 'Fine' }, modules: [{ id: 'apps' }] },
    paired: [{ fingerprint: 'nnnn', short: 'N', name: 'nas', address: '10.0.1.5:443', online: true, modules: [{ id: 'nas', name: 'NAS' }], share: 'see', status: { level: 'good', title: 'Fine' } },
      { fingerprint: 'ffff', short: 'F', name: 'far', address: 'relay:far.example.com', online: true, modules: [{ id: 'nas', name: 'NAS' }], share: 'see', status: { level: 'good', title: 'Fine' } }],
    seen: [], found: [] });
  globalThis.EventSource = FakeES;
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    asked.push(method + ' ' + path + ' ' + ((init && init.body) || ''));
    const p = String(path);
    let body = {};
    if (p.startsWith('/api/modules')) body = { modules: mods };
    else if (p === '/api/fleet/peers/nnnn/shares') body = { shares: [{ name: 'Films', comment: 'the films', writable: true }, { name: 'Music', writable: false }] };
    else if (p === '/api/fleet/requests' && method === 'GET') body = reqs;
    else if (p === '/api/fleet/requests' && method === 'POST') {
      const b = JSON.parse(init.body);
      reqs.out.unshift({ id: 's9', direction: 'out', kind: 'share', peer: b.to, peer_name: 'nas', name: b.name, write: b.write, state: 'waiting', made_at: now });
      body = reqs.out[0];
    } else if (/\/stop$/.test(p)) { reqs.out = reqs.out.map((x) => (x.id === 's1' ? { ...x, state: 'ended', mount: '' } : x)); }
    else if (p.startsWith('/api/fleet')) body = fleetBody();
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  const tick = (ms = 30) => new Promise((r) => setTimeout(r, ms));
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const texts = (n) => walk(n).map((k) => k.textContent).join(' | ');
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const buttons = (n) => walk(n).filter((k) => k.tagName === 'button');
  const press = async (b) => { if (typeof b.onclick === 'function') await b.onclick({}); for (const fn of (b._on && b._on.click) || []) await fn({}); };
  const leave = async () => { try { window.listeners.hashchange(); } catch { /* cleanup ran */ } await tick(); };
  const card = (main, fp) => walk(main).find((n) => /\bfleetcard\b/.test(cls(n)) && n.attrs['data-fp'] === fp);
  try {
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    await app.refreshModules();
    let main = el('div', {});
    await app.fleetView(main);
    await tick();
    // Stop using: asked twice.
    const row = walk(main).find((n) => n.attrs && n.attrs['data-id'] === 'out/s1');
    if (!/Films from nas, at \/srv\/nasfilms, for the apps/.test(texts(row))) problems.push('the share given: ' + texts(row));
    const stopB = buttons(row).find((b) => b.attrs['aria-label'] === 'Stop using Films');
    if (!stopB) problems.push('no Stop using');
    else {
      asked.length = 0;
      await press(stopB);
      if (asked.some((a) => /\/stop/.test(a))) problems.push('stopped on the first press');
      if (!stopB.hidden) problems.push('Stop using stays beside its question');
      const confirm = walk(row).find((n) => /\bfleetreqconfirm\b/.test(cls(n)));
      if (!confirm || confirm.hidden || !/panel unmounts it here/.test(texts(confirm))) problems.push('the question: ' + (confirm && texts(confirm)));
      const keep = buttons(confirm).find((b) => b.textContent === 'Keep it');
      await press(keep);
      if (!confirm.hidden || stopB.hidden) problems.push('Keep it didn’t put it back');
      await press(stopB);
      const go = buttons(confirm).find((b) => b.textContent === 'Stop using');
      if (!/\bdanger\b/.test(cls(go))) problems.push('Stop using isn’t a danger button');
      await press(go);
      await tick();
      if (!asked.some((a) => a.startsWith('POST /api/fleet/requests/out/s1/stop'))) problems.push('Stop sent ' + asked.join('; '));
      if (!/not used here any more/.test(texts(main))) problems.push('stopped, not said');
    }
    // A NAS's drawer: its shares, the first chosen; write not offered where it cannot.
    await press(card(main, 'nnnn'));
    await tick();
    let d = document.querySelector('.drawer-body');
    const radios = walk(d).filter((n) => n.tagName === 'input' && n.attrs.type === 'radio');
    const write = walk(d).find((n) => n.tagName === 'input' && n.attrs['aria-label'] === 'Write too');
    if (radios.map((r) => r.attrs.value).join() !== 'Films,Music' || !radios[0].checked || !write || write.disabled) problems.push('the shares: ' + texts(d));
    if (!/the films/.test(texts(d)) || !/read only/.test(texts(d))) problems.push('what is said of them: ' + texts(d));
    radios[1].checked = true;
    radios[1].onchange({});
    if (!write.disabled) problems.push('write offered on a read-only share');
    // The page reading again, nothing changed: the choice stays.
    streams[streams.length - 1].on['core.fleet']({ data: '{}' });
    await tick();
    if (!walk(document.querySelector('.drawer-body')).includes(radios[1]) || !radios[1].checked) problems.push('the choice was taken away by a reading');
    radios[0].checked = true;
    radios[0].onchange({});
    write.checked = true;
    asked.length = 0;
    await press(buttons(d).find((b) => b.textContent === 'Ask'));
    await tick();
    if (!asked.some((a) => a.startsWith('POST /api/fleet/requests ') && /"to":"nnnn"/.test(a) && /"kind":"share"/.test(a) && /"name":"Films"/.test(a) && /"write":true/.test(a))) problems.push('Ask sent ' + asked.join('; '));
    d = document.querySelector('.drawer-body');
    if (!/Asked nas for the share Films/.test(texts(d))) problems.push('asked, the drawer: ' + texts(d));
    // Not of a NAS through the relay.
    await press(card(main, 'ffff'));
    await tick();
    if (walk(document.querySelector('.drawer-body')).some((n) => n.tagName === 'input' && n.attrs.type === 'radio')) problems.push('a NAS through the relay can be asked');
    await leave();
    // Self-hosted off here: nothing to ask it for.
    mods = [];
    await app.refreshModules();
    main = el('div', {});
    await app.fleetView(main);
    await tick();
    await press(card(main, 'nnnn'));
    await tick();
    if (walk(document.querySelector('.drawer-body')).some((n) => n.tagName === 'input' && n.attrs.type === 'radio')) problems.push('a share asked with Self-hosted off');
    await leave();
    mods = [{ id: 'apps', name: 'Self-hosted', enabled: true, available: true }];
    await app.refreshModules();
    // Somebody who may only look: nothing to ask.
    app.adopt({ user: { username: 'op', id: 2 }, grants: ['core.fleet.read', 'core.event.subscribe', 'core.module.read'], csrf: 'stub',
      server: { version: 'test', uptime: 1, dev: false } });
    main = el('div', {});
    await app.fleetView(main);
    await tick();
    await press(card(main, 'nnnn'));
    await tick();
    if (walk(document.querySelector('.drawer-body')).some((n) => n.tagName === 'input' && n.attrs.type === 'radio')) problems.push('an operator can ask for a share');
    await leave();
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    // Other panels: the NAS's row.
    main = el('div', {});
    await app.panelsView(main);
    await tick();
    const askB = buttons(main).find((b) => b.attrs['aria-label'] === 'Ask nas for a share');
    if (!askB || buttons(main).some((b) => b.attrs['aria-label'] === 'Ask far for a share')) problems.push('the ask on the NAS rows');
    else {
      await press(askB);
      await tick();
      if (!walk(main).some((n) => n.tagName === 'input' && n.attrs.type === 'radio' && n.attrs.value === 'Films')) problems.push('the row lists no shares');
      await press(buttons(main).find((b) => b.textContent === 'Cancel'));
      if (walk(main).some((n) => n.tagName === 'input' && n.attrs.type === 'radio')) problems.push('Cancel left the shares');
      await press(buttons(main).find((b) => b.attrs['aria-label'] === 'Ask nas for a share'));
      await tick();
      // The page reading again while a share is chosen: the choice stays.
      const music = walk(main).find((n) => n.tagName === 'input' && n.attrs.type === 'radio' && n.attrs.value === 'Music');
      music.checked = true;
      music.onchange({});
      streams[streams.length - 1].on['core.fleet']({ data: '{}' });
      await tick();
      if (!walk(main).includes(music) || !music.checked) problems.push('the row\u2019s choice was taken away by a reading');
      const films = walk(main).find((n) => n.tagName === 'input' && n.attrs.type === 'radio' && n.attrs.value === 'Films');
      films.checked = true;
      films.onchange({});
      asked.length = 0;
      await press(buttons(main).find((b) => b.textContent === 'Ask'));
      await tick();
      if (!asked.some((a) => a.startsWith('POST /api/fleet/requests ') && /"write":false/.test(a))) problems.push('the row asked ' + asked.join('; '));
      if (walk(main).some((n) => n.tagName === 'input' && n.attrs.type === 'radio')) problems.push('asked, the shares stay');
    }
    await leave();
  } catch (err) {
    problems.push(err.stack);
  } finally {
    globalThis.fetch = savedFetch;
    globalThis.EventSource = savedES;
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
  }

  // The Apps page: the share offered beside the disks, as itself.
  try {
    const bundle = await import('../modules/apps-linux/ui/index.js');
    const root = el('div', {});
    const c = ctx(root);
    const jf = { id: 'jellyfin', name: 'Jellyfin', version: '10.10', category: 'media', summary: 'Films', about: 'About',
      user: 'panel-jellyfin', web_port: 8096, ports: [], offered: true, installed: false,
      folders: [{ id: 'media', label: 'Your films', default: '/srv/media', at: '/media' }, { id: 'out', label: 'Its recordings', default: '/srv/rec', at: '/rec', write: true }],
      defaults: { media: '/srv/media', out: '/srv/rec' } };
    c.api = async (path) => (String(path) === '/catalogue'
      ? { arch: 'amd64', can_manage: true, can_control: true, apps: [jf],
        disks: [{ mount: '/srv/disk1', device: '/dev/sda1', total: 2e12, avail: 1e12 },
          { mount: '/srv/nasfilms', device: '//10.0.1.5/Films', share: 'Films', server: '10.0.1.5', total: 4e12, avail: 3e12 }] }
      : { ok: true });
    let drawer = null;
    // As the shell's drawer does: what is not there is left out (openDrawer).
    c.drawer = { open: (title, build) => {
      const body = el('div', {});
      const nat = body.append.bind(body);
      body.append = (...k) => nat(...k.filter(Boolean));
      drawer = { title, body };
      build(body);
    }, close: () => { drawer = null; } };
    const stop = await bundle.default(c);
    await tick();
    const all = (n) => walk(n);
    const rowJ = all(root).find((n) => /\baprow\b/.test(String(n.attrs.class || '')) && /Jellyfin/.test(texts(n)));
    await press(rowJ);
    const inst = buttons(drawer.body).find((b) => b.textContent === 'Install');
    await press(inst);
    const useShare = buttons(drawer.body).filter((b) => b.textContent === 'Use this share');
    const useDisk = buttons(drawer.body).filter((b) => b.textContent === 'Use this disk');
    if (useShare.length !== 2 || useDisk.length !== 2) problems.push('the choices: ' + useShare.length + ' shares, ' + useDisk.length + ' disks');
    else {
      if (useShare[0].attrs['aria-label'] !== 'Use Films from 10.0.1.5 for Your films') problems.push('its label: ' + useShare[0].attrs['aria-label']);
      await press(useShare[0]);
      const input = all(drawer.body).find((n) => n.tagName === 'input');
      if (input.value !== '/srv/nasfilms') problems.push('the share as the folder: ' + input.value);
      await press(useDisk[0]);
      if (input.value !== '/srv/disk1/media') problems.push('a disk still gives a folder on it: ' + input.value);
      const t = texts(drawer.body);
      if (!/Films, shared by 10\.0\.1\.5 {2}\u00b7 {2}read only/.test(t)) problems.push('the share said: ' + t.slice(0, 400));
      if (!/Its recordings needs to write, but this share is read-only/.test(t) || /Your films needs to write/.test(t)) problems.push('a folder that writes, on a read-only share: ' + t.slice(0, 600));
    }
    if (typeof stop === 'function') stop();
  } catch (err) {
    problems.push('the Apps page: ' + err.stack);
  }
  if (problems.length) {
    console.error(`  FAIL a share from the NAS: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   a share from the NAS: the words, asked from a NAS, not through the relay nor with Self-hosted off, Stop using asked twice, offered to the apps');
  }
} catch (err) {
  console.error(`  FAIL a share from the NAS can’t be driven: ${err.message}`);
  failed++;
}

/* BACKUPS TO THE NAS (1.183.0; design/appliances.md, decisions 366-370):
 * the words; approved onto a disk chosen, not without one; Back up now;
 * Stop asked twice; asked from a NAS's drawer with a passphrase given
 * twice; the NAS's own admin listing and downloading what it keeps; and
 * Restore bringing one back from the NAS as it reads a chosen file. */
try {
  const app = await import('../web/app.js');
  const up = await import('../web/upgrade.js');
  const problems = [];
  const savedFetch = globalThis.fetch;
  const savedES = globalThis.EventSource;
  class FakeES { constructor(url) { this.url = url; this.on = {}; } addEventListener(n, fn) { this.on[n] = fn; } close() {} }
  const now = new Date().toISOString();
  const W = (o) => app.requestWords({ kind: 'backups', peer_name: 'nas', made_at: now, decided_at: now, ...o });
  // The words.
  for (const [o, text, amber, detail] of [
    [{ direction: 'in', state: 'waiting', made_by: 'robin' }, 'nas asks to keep its backups here', true, 'every night, on a disk you choose'],
    [{ direction: 'in', state: 'done', mount: '/srv/disk1/panel-backups/abc' }, 'nas.s backups are kept here', false, 'in /srv/disk1/panel-backups/abc'],
    [{ direction: 'in', state: 'done', mount: '/m', last_at: now }, 'nas.s backups are kept here', false, 'in /m'],
    [{ direction: 'in', state: 'ended', mount: '/m' }, 'nas doesn’t send its backups here any more', false, 'the ones already here stay, in /m'],
    [{ direction: 'in', state: 'refused', decided_by: 'ann' }, 'Refused: nas asked to keep its backups here', false, 'by ann'],
    [{ direction: 'out', state: 'waiting' }, 'Asked nas to keep this panel.s backups', false, 'waiting for an administrator there'],
    [{ direction: 'out', state: 'done' }, 'Backed up to nas every night', false, 'none yet, the first one is tonight'],
    [{ direction: 'out', state: 'done', problem: 'nas didn’t answer' }, 'Backed up to nas every night', true, 'none yet, the first one is tonight'],
    [{ direction: 'out', state: 'ended' }, 'Not backed up to nas any more', false, 'the backups already there stay, for Restore'],
    [{ direction: 'out', state: 'refused' }, 'nas refused to keep this panel.s backups', true, ''],
  ]) {
    const w = W(o);
    if (!new RegExp('^' + text + '$').test(w.text) || Boolean(w.amber) !== amber || (detail && w.detail[0] !== detail)) problems.push(JSON.stringify(o) + ': ' + JSON.stringify(w));
  }
  if (!W({ direction: 'in', state: 'waiting', made_by: 'robin' }).detail.includes('asked by robin')) problems.push('who asked');
  if (!/^the last /.test(W({ direction: 'in', state: 'done', mount: '/m', last_at: now }).detail[1])) problems.push('when the last came');
  if (!/^the last /.test(W({ direction: 'out', state: 'done', last_at: now }).detail[0])) problems.push('when the last was sent');
  const flags = (o) => { const w = W(o); return [w.disk, w.now, w.stop].map(Boolean).join(); };
  if (flags({ direction: 'in', state: 'waiting' }) !== 'true,false,false' || flags({ direction: 'out', state: 'done' }) !== 'false,true,true'
    || flags({ direction: 'in', state: 'done' }) !== 'false,false,false' || flags({ direction: 'out', state: 'ended' }) !== 'false,false,false') problems.push('what is offered');

  // Driven.
  const asked = [];
  let disks = [{ name: 'disk1', at: '/srv/disk1', free: 1e12 }, { name: 'disk2', at: '/srv/disk2', free: 2e12 }];
  let reqs;
  const fresh = () => {
    reqs = { in: [{ id: 'b0', direction: 'in', kind: 'backups', peer: 'rrrr', peer_name: 'router', state: 'waiting', made_at: now },
      { id: 'b2', direction: 'in', kind: 'backups', peer: 'oooo', peer_name: 'old router', state: 'ended', mount: '/srv/disk1/panel-backups/0123', made_at: now }],
    out: [{ id: 'b1', direction: 'out', kind: 'backups', peer: 'nnnn', peer_name: 'nas', state: 'done', last_at: now, made_at: now }] };
  };
  fresh();
  const fleetBody = () => ({ self: { name: 'media', fingerprint: 'aaaa', short: 'A', version: '1', status: { level: 'good', title: 'Fine' }, modules: [{ id: 'nas' }] },
    paired: [{ fingerprint: 'nnnn', short: 'N', name: 'nas', address: '10.0.1.5:443', online: true, modules: [{ id: 'nas', name: 'NAS' }], share: 'see', status: { level: 'good', title: 'Fine' } },
      { fingerprint: 'mmmm', short: 'M', name: 'nas two', address: '10.0.1.6:443', online: true, modules: [{ id: 'nas', name: 'NAS' }], share: 'see', status: { level: 'good', title: 'Fine' } }],
    seen: [], found: [] });
  globalThis.EventSource = FakeES;
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    asked.push(method + ' ' + path + ' ' + ((init && init.body) || ''));
    const p = String(path);
    let body = {};
    if (p.startsWith('/api/modules')) body = { modules: [] };
    else if (p === '/api/fleet/requests' && method === 'GET') body = { ...reqs, disks };
    else if (p === '/api/fleet/requests' && method === 'POST') {
      const b = JSON.parse(init.body);
      reqs.out.unshift({ id: 'b9', direction: 'out', kind: 'backups', peer: b.to, peer_name: 'nas two', state: 'waiting', made_at: now });
      body = reqs.out[0];
    } else if (p === '/api/fleet/requests/in/b2/backups') body = { backups: [{ name: 'old-2026-10-10-0300.panelbackup', size: 2048, at: '2026-10-10T03:00:00Z' }] };
    else if (/\/stop$/.test(p)) { reqs.out = reqs.out.map((x) => (x.id === 'b1' ? { ...x, state: 'ended' } : x)); }
    else if (p.startsWith('/api/fleet')) body = fleetBody();
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  const tick = (ms = 30) => new Promise((r) => setTimeout(r, ms));
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const texts = (n) => walk(n).map((k) => k.textContent).join(' | ');
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const buttons = (n) => walk(n).filter((k) => k.tagName === 'button');
  const press = async (b) => { if (typeof b.onclick === 'function') await b.onclick({}); for (const fn of (b._on && b._on.click) || []) await fn({}); };
  const leave = async () => { try { window.listeners.hashchange(); } catch { /* cleanup ran */ } await tick(); };
  const card = (main, fp) => walk(main).find((n) => /\bfleetcard\b/.test(cls(n)) && n.attrs['data-fp'] === fp);
  const rowOf = (main, id) => walk(main).find((n) => n.attrs && n.attrs['data-id'] === id);
  try {
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    await app.refreshModules();
    let main = el('div', {});
    await app.fleetView(main);
    await tick();
    // Asked of this NAS: approved onto the disk chosen.
    let row = rowOf(main, 'in/b0');
    const pick = walk(row).find((n) => n.tagName === 'select' && n.attrs['aria-label'] === 'The disk to keep them on');
    if (!pick || walk(pick).filter((n) => n.tagName === 'option').map((o) => o.attrs.value).join() !== 'disk1,disk2') problems.push('the disks offered: ' + texts(row));
    else {
      pick.value = 'disk2';
      asked.length = 0;
      await press(buttons(row).find((b) => b.textContent === 'Approve'));
      await tick();
      if (!asked.some((a) => a.startsWith('POST /api/fleet/requests/in/b0/approve') && /"disk":"disk2"/.test(a))) problems.push('approved with ' + asked.join('; '));
    }
    // Back up now, from this panel's own.
    row = rowOf(main, 'out/b1');
    asked.length = 0;
    const nowB = buttons(row).find((b) => b.textContent === 'Back up now');
    if (!nowB) problems.push('no Back up now: ' + texts(row));
    else {
      await press(nowB);
      await tick();
      if (!asked.some((a) => a.startsWith('POST /api/fleet/requests/out/b1/backup'))) problems.push('Back up now sent ' + asked.join('; '));
    }
    // Stop: asked twice, a danger button the second time.
    row = rowOf(main, 'out/b1');
    const stopB = buttons(row).find((b) => b.attrs['aria-label'] === 'Stop sending backups to nas');
    if (!stopB || stopB.textContent !== 'Stop\u2026') problems.push('no Stop: ' + (stopB && stopB.textContent));
    else {
      asked.length = 0;
      await press(stopB);
      if (asked.some((a) => /\/stop/.test(a))) problems.push('stopped on the first press');
      const confirm = walk(row).find((n) => /\bfleetreqconfirm\b/.test(cls(n)));
      if (!confirm || confirm.hidden || !/The backups already there stay, and Restore still lists them/.test(texts(confirm))) problems.push('the question: ' + (confirm && texts(confirm)));
      const go = buttons(confirm).find((b) => b.textContent === 'Stop sending them');
      if (!go || !/\bdanger\b/.test(cls(go))) problems.push('Stop sending them isn’t a danger button');
      else {
        await press(go);
        await tick();
        if (!asked.some((a) => a.startsWith('POST /api/fleet/requests/out/b1/stop'))) problems.push('Stop sent ' + asked.join('; '));
        if (!/Not backed up to nas any more/.test(texts(main))) problems.push('stopped, not said');
      }
    }
    // Kept here for a panel unpaired since: listed, each one downloadable.
    row = rowOf(main, 'in/b2');
    const keptB = buttons(row).find((b) => b.attrs['aria-label'] === 'The backups kept here for old router');
    if (!keptB) problems.push('no Kept backups: ' + texts(row));
    else {
      await press(keptB);
      await tick();
      row = rowOf(main, 'in/b2');
      const kept = walk(row).find((n) => /\bfleetkept\b/.test(cls(n)));
      if (!kept || kept.hidden || !keptB.hidden) problems.push('the list not shown in place of its button');
      const a = walk(row).find((n) => n.tagName === 'a' && n.textContent === 'Download');
      if (!a || a.attrs.href !== '/api/fleet/requests/in/b2/backups/old-2026-10-10-0300.panelbackup' || a.attrs.download !== 'old-2026-10-10-0300.panelbackup') problems.push('the download: ' + (a && JSON.stringify(a.attrs)));
      if (!/the passphrase old router was given/.test(texts(row))) problems.push('how to restore it, not said: ' + texts(row));
    }
    // No disk to keep them on: not approved, and said why.
    fresh();
    disks = [];
    await leave();
    main = el('div', {});
    await app.fleetView(main);
    await tick();
    row = rowOf(main, 'in/b0');
    const approve = buttons(row).find((b) => b.textContent === 'Approve');
    const why = walk(row).find((n) => /There’s no disk to keep them on/.test(n.textContent || '') && /\bwarn\b/.test(cls(n)));
    if (!approve || !approve.disabled || !why || why.hidden) problems.push('no disk: ' + texts(row));
    if (walk(row).some((n) => n.tagName === 'select')) problems.push('an empty disk choice shown');
    // A NAS's drawer: the passphrase, 8 at least, the same twice.
    await press(card(main, 'mmmm'));
    await tick();
    const d = document.querySelector('.drawer-body');
    const pw = walk(d).filter((n) => n.tagName === 'input' && n.attrs.type === 'password');
    const bAsk = buttons(d).find((b) => b.textContent === 'Ask');
    if (pw.length !== 2 || !bAsk) problems.push('the passphrase asked: ' + texts(d).slice(0, 300));
    else {
      asked.length = 0;
      pw[0].value = 'sevench';
      pw[1].value = 'sevench';
      await press(bAsk);
      if (!/at least 8 characters/.test(texts(d)) || asked.some((a) => a.startsWith('POST'))) problems.push('a short passphrase');
      pw[0].value = 'a long passphrase';
      pw[1].value = 'a long passphrasf';
      await press(bAsk);
      if (!/The two passphrases don’t match/.test(texts(d)) || asked.some((a) => a.startsWith('POST'))) problems.push('two passphrases');
      pw[1].value = 'a long passphrase';
      await press(bAsk);
      await tick();
      if (!asked.some((a) => a.startsWith('POST /api/fleet/requests ') && /"to":"mmmm"/.test(a) && /"kind":"backups"/.test(a) && /"passphrase":"a long passphrase"/.test(a))) problems.push('Ask sent ' + asked.join('; '));
    }
    await leave();
    // Somebody who may answer requests but is no admin: not asked, not kept nor downloaded.
    app.adopt({ user: { username: 'op', id: 2 }, grants: ['core.fleet.read', 'core.fleet.pair', 'core.event.subscribe', 'core.module.read'], csrf: 'stub',
      server: { version: 'test', uptime: 1, dev: false } });
    fresh();
    main = el('div', {});
    await app.fleetView(main);
    await tick();
    if (buttons(main).some((b) => b.textContent === 'Back up now' || /^The backups kept here/.test(b.attrs['aria-label'] || ''))) problems.push('a non-admin backs up or downloads');
    await press(card(main, 'mmmm'));
    await tick();
    if (walk(document.querySelector('.drawer-body')).some((n) => n.tagName === 'input' && n.attrs.type === 'password')) problems.push('a non-admin asks to keep backups');
    await leave();
    main = el('div', {});
    await app.panelsView(main);
    await tick();
    if (buttons(main).some((b) => /to keep this panel/.test(b.attrs['aria-label'] || ''))) problems.push('a non-admin asks from the row');
    await leave();
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    // Other panels: each NAS's row asks.
    main = el('div', {});
    await app.panelsView(main);
    await tick();
    const rowAsk = buttons(main).find((b) => b.attrs['aria-label'] === 'Ask nas two to keep this panel\u2019s backups');
    if (!rowAsk) problems.push('the ask on the NAS rows');
    else {
      await press(rowAsk);
      await tick();
      if (walk(main).filter((n) => n.tagName === 'input' && n.attrs.type === 'password').length !== 2) problems.push('the row asks no passphrase');
      await press(buttons(main).find((b) => b.textContent === 'Cancel'));
      if (walk(main).some((n) => n.tagName === 'input' && n.attrs.type === 'password')) problems.push('Cancel left the passphrase');
    }
    await leave();
  } catch (err) {
    problems.push(err.stack);
  } finally {
    globalThis.fetch = savedFetch;
    globalThis.EventSource = savedES;
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
  }

  // Restore: from a NAS, read as a chosen file is.
  try {
    const sent = [];
    globalThis.fetch = async (path, init) => {
      const p = String(path);
      sent.push(((init && init.method) || 'GET') + ' ' + p + ' ' + ((init && init.body) || ''));
      let body = {};
      if (p === '/api/backup/nas') {
        body = { backups: [{ request: 'b1', nas: 'nas', name: 'router-2026-10-10-0300.panelbackup', size: 4096, at: '2026-10-10T03:00:00Z' }],
          problems: ['nas two didn’t say: timeout'] };
      } else if (p === '/api/backup/nas/fetch') body = { archive: 'QUJD', name: 'router-2026-10-10-0300.panelbackup', nas: 'nas' };
      else if (p === '/api/backup/preview') body = { ok: true, from: 'router', panel: '1.183.0', taken_at: '2026-10-10T03:00:00Z', differences: [] };
      return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => JSON.stringify(body) };
    };
    const c = up.restoreCard(ctx(el('div', {})), { csrf: () => 'stub' });
    await tick();
    const t = texts(c);
    if (!/From a NAS/.test(t) || !/2026-10-10T03:00:00Z/.test(t) || !/nas, 4096B/.test(t) || !/nas two didn’t say: timeout/.test(t)) problems.push('Restore lists: ' + t.slice(0, 400));
    const use = buttons(c).find((b) => b.attrs['aria-label'] === 'Use the backup of 2026-10-10T03:00:00Z kept on nas');
    if (!use) problems.push('nothing to use');
    else {
      sent.length = 0;
      await press(use);
      await tick();
      if (!sent.some((a) => a.startsWith('POST /api/backup/nas/fetch') && /"request":"b1"/.test(a) && /"name":"router-2026-10-10-0300.panelbackup"/.test(a))) problems.push('fetched with ' + sent.join('; '));
      if (!sent.some((a) => a.startsWith('POST /api/backup/preview') && /"archive":"QUJD"/.test(a) && !/passphrase/.test(a))) problems.push('read without the passphrase: ' + sent.join('; '));
      if (!/From nas\. A backup of router, panel 1\.183\.0/.test(texts(c))) problems.push('what it is, not said: ' + texts(c).slice(0, 400));
      const pass = walk(c).find((n) => n.tagName === 'input' && n.attrs.type === 'password');
      pass._value = 'a long passphrase';
      sent.length = 0;
      await press(buttons(c).find((b) => b.textContent === 'Look inside'));
      await tick();
      if (!sent.some((a) => a.startsWith('POST /api/backup/preview') && /"archive":"QUJD"/.test(a) && /"passphrase":"a long passphrase"/.test(a))) problems.push('looked inside with ' + sent.join('; '));
      if (!buttons(c).some((b) => b.textContent === 'Restore this backup')) problems.push('not offered to restore');
    }
    /* Onto new hardware (1.203.0): both ports asked, each answered before
     * it restores, not the same port twice, and both sent. */
    {
      const diffs = [{ kind: 'interface', what: 'the LAN interface in the backup does not exist here', detail: 'lan1', needs_choice: true, options: ['enp1s0', 'enp2s0'] },
        { kind: 'wan', what: 'the internet port in the backup does not exist here', detail: 'wan0', needs_choice: true, options: ['auto', 'enp1s0', 'enp2s0'] },
        { kind: 'household', what: 'the household and its devices come with it', detail: 'these replace this machine’s own: device names' }];
      const sentR = [];
      globalThis.fetch = async (path, init) => {
        const p = String(path);
        sentR.push(((init && init.method) || 'GET') + ' ' + p + ' ' + ((init && init.body) || ''));
        let body = {};
        if (p === '/api/backup/nas') body = { backups: [{ request: 'b1', nas: 'nas', name: 'r.panelbackup', size: 1, at: '2026-10-10T03:00:00Z' }], problems: [] };
        else if (p === '/api/backup/nas/fetch') body = { archive: 'QUJD', name: 'r.panelbackup', nas: 'nas' };
        else if (p === '/api/backup/preview') body = { ok: true, from: 'router', panel: '1.203.0', taken_at: '2026-10-10T03:00:00Z', differences: diffs };
        else if (p === '/api/backup/restore') body = { ok: true, wrote: ['panel.conf'] };
        return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => JSON.stringify(body) };
      };
      const c3 = up.restoreCard(ctx(el('div', {})), { csrf: () => 'stub' });
      await tick();
      await press(buttons(c3).find((b) => /^Use the backup/.test(b.attrs['aria-label'] || '')));
      await tick();
      walk(c3).find((n) => n.tagName === 'input' && n.attrs.type === 'password')._value = 'pw';
      await press(buttons(c3).find((b) => b.textContent === 'Look inside'));
      await tick();
      const sels = walk(c3).filter((n) => n.tagName === 'select');
      const lanSel = sels.find((n) => n.attrs['data-kind'] === 'interface');
      const wanSel = sels.find((n) => n.attrs['data-kind'] === 'wan');
      if (!lanSel || !wanSel || !/Whichever one has the internet/.test(texts(wanSel)) || !/the internet port on this machine/.test(texts(c3))) {
        problems.push('the two port questions: ' + sels.map((n) => texts(n)).join(' / '));
      } else {
        const restore = () => press(buttons(c3).find((b) => b.textContent === 'Restore this backup'));
        const pick = async (sel, v) => { sel.value = v; for (const fn of (sel._on && sel._on.change) || []) await fn({}); };
        sentR.length = 0;
        await pick(lanSel, 'enp2s0');
        await restore();
        await tick();
        if (sentR.some((a) => a.startsWith('POST /api/backup/restore')) || !/internet\u2019s on this machine first|internet’s on this machine first/.test(texts(c3))) problems.push('restored with the internet port unanswered: ' + texts(c3).slice(-200));
        await pick(wanSel, 'enp2s0');
        await restore();
        await tick();
        if (sentR.some((a) => a.startsWith('POST /api/backup/restore')) || !/a port each/.test(texts(c3))) problems.push('restored with one port for both');
        await pick(wanSel, 'auto');
        await restore();
        await tick();
        const r = sentR.find((a) => a.startsWith('POST /api/backup/restore'));
        if (!r || !/"lan_iface":"enp2s0"/.test(r) || !/"wan_iface":"auto"/.test(r)) problems.push('the answers sent as ' + r);
      }
    }
    // No NAS keeps any: the section is not there.
    globalThis.fetch = async () => ({ ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => ({ backups: [], problems: [] }), text: async () => '{}' });
    const c2 = up.restoreCard(ctx(el('div', {})), { csrf: () => 'stub' });
    await tick();
    if (/From a NAS/.test(texts(c2))) problems.push('From a NAS shown with nothing in it');
  } catch (err) {
    problems.push('Restore: ' + err.stack);
  } finally {
    globalThis.fetch = savedFetch;
  }
  if (problems.length) {
    console.error(`  FAIL backups to the NAS: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   backups to the NAS: the words, approved onto a disk, Back up now, Stop asked twice, the passphrase twice, downloaded on the NAS, restored from it');
  }
} catch (err) {
  console.error(`  FAIL backups to the NAS can’t be driven: ${err.message}`);
  failed++;
}

/* WHERE THE BACKUPS SHOW (1.184.0; design/appliances.md, decisions 371-372):
 * a time not come yet is not a date; the NAS page's "Backups of other
 * panels", a row each and a drawer with the files to download; the sending
 * panel's Maintenance saying where they go; and the files reached through
 * the panel managing the NAS. */
try {
  const app = await import('../web/app.js');
  const nasUI = await import('../modules/nas-linux/ui/index.js');
  const mt = await import('../web/maint.js');
  const { peer } = await import('../web/peer.js');
  const problems = [];
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const shown = (root) => { const out = []; (function w(n) { if (!n || n.hidden) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const texts = (n) => shown(n).map((k) => k.textContent).join(' | ');
  const tick = (ms = 30) => new Promise((r) => setTimeout(r, ms));
  const press = async (b) => { if (typeof b.onclick === 'function') await b.onclick({}); for (const fn of (b._on && b._on.click) || []) await fn({}); };
  const B = (n) => n + 'B';
  const DT = (t) => 'dt ' + t;

  // The NAS page's words.
  const K = (o) => nasUI.keptWords({ panel: 'router', state: 'done', disk: '/srv/disk1', bytes: 300, backups: [{}, {}, {}], ...o }, B, DT);
  for (const [o, hint, amber] of [
    [{ last_at: 'L' }, 'every night \u00b7 the last dt L \u00b7 3 kept, 300B \u00b7 on disk1', false],
    [{}, 'every night \u00b7 none yet, the first one comes tonight \u00b7 3 kept, 300B \u00b7 on disk1', false],
    [{ backups: [], bytes: 0 }, 'every night \u00b7 none yet, the first one comes tonight \u00b7 none kept \u00b7 on disk1', false],
    [{ backups: [{}], bytes: 9 }, 'every night \u00b7 none yet, the first one comes tonight \u00b7 1 kept, 9B \u00b7 on disk1', false],
    [{ state: 'ended', last_at: 'L' }, 'not sent here any more \u00b7 3 kept, 300B \u00b7 on disk1', false],
    [{ problem: 'unreadable', last_at: 'L' }, 'every night \u00b7 the last dt L \u00b7 3 kept, 300B \u00b7 on disk1', true],
  ]) {
    const w = K(o);
    if (w.title !== 'router' || w.hint !== hint || Boolean(w.amber) !== amber) problems.push('kept words ' + JSON.stringify(o) + ': ' + JSON.stringify(w));
  }

  // Maintenance's words, on the panel that sends them.
  const N = (out) => JSON.stringify(mt.nasBackupWords({ out }, DT));
  const R = (o) => ({ kind: 'backups', peer_name: 'media', state: 'done', ...o });
  for (const [got, want] of [
    [N([]), 'null'],
    [JSON.stringify(mt.nasBackupWords(null, DT)), 'null'],
    [N([R({ state: 'ended' }), { kind: 'share', state: 'done' }]), 'null'],
    [N([R({ state: 'refused' })]), 'null'],
    [N([R({ last_at: 'L' })]), '{"value":"Every night to media","hint":"the last dt L","amber":false}'],
    [N([R({})]), '{"value":"Every night to media","hint":"none yet, the first one is tonight","amber":false}'],
    [N([R({ problem: 'The last backup wasn’t kept on media: x' })]), '{"value":"Every night to media","hint":"The last backup wasn’t kept on media: x","amber":true}'],
    [N([R({ state: 'waiting' })]), '{"value":"Asked media to keep them","hint":"waiting for an administrator there","amber":false}'],
    [N([R({ state: 'waiting', peer_name: 'old' }), R({ last_at: 'L' })]), '{"value":"Every night to media","hint":"the last dt L","amber":false}'],
  ]) if (got !== want) problems.push('maint words: ' + got + ', not ' + want);

  // The NAS page: the section, its row, its drawer.
  const kept = { kept: [{ id: 'k1', panel: 'router', state: 'done', disk: '/srv/disk1', last_at: 'L', bytes: 300,
    backups: [{ name: 'router-2.panelbackup', size: 200, at: 'A2' }, { name: 'router-1.panelbackup', size: 100, at: 'A1' }] }] };
  const payload = { can_manage: true, accounts: [], shares: [], disks: [],
    mounts: [{ name: 'disk1', at: '/srv/disk1', fstype: 'btrfs', writable: true, mounted: true, bytes: 100, free: 50 }] };
  let drawer = null;
  const nasPage = async (opts) => {
    const root = el('div', {});
    const c = ctx(root);
    const asked = [];
    c.host = () => 'nas.local';
    c.can = opts.can || (() => true);
    c.core = async (path) => { asked.push(path); if (opts.core) return opts.core(path); return path === '/api/backups-kept' ? JSON.parse(JSON.stringify(kept)) : {}; };
    c.backupHref = (id, name) => 'HREF ' + id + ' ' + name;
    c.api = async (path) => (String(path) === '/state' ? payload : {});
    c.drawer = { open: (title, build) => { drawer = { title, body: el('div', {}) }; build(drawer.body); }, close: () => { drawer = null; } };
    const stop = await nasUI.default(c);
    await tick();
    return { root, stop, asked };
  };
  let p = await nasPage({});
  const sec = walk(p.root).find((n) => /\bnskept\b/.test(cls(n)));
  if (!sec || sec.hidden || !/Backups of other panels/.test(texts(sec))) problems.push('the section: ' + (sec && texts(sec)));
  const order = walk(p.root).filter((n) => /\bdnsec\b/.test(cls(n))).map((n) => cls(n).replace('dnsec ', ''));
  if (order.join() !== 'nsshares,nsdisks,nssnaps,nskept,nsplugged') problems.push('where it is: ' + order.join());
  const row = sec && walk(sec).find((n) => n.attrs && n.attrs['aria-label'] === 'router\u2019s backups');
  if (!row || !/every night \u00b7 the last/.test(texts(row))) problems.push('its row: ' + (row && texts(row)));
  else {
    drawer = null;
    await press(row);
    const t = drawer ? texts(drawer.body) : '';
    const links = drawer ? walk(drawer.body).filter((n) => n.tagName === 'a') : [];
    if (!drawer || drawer.title !== 'router\u2019s backups' || links.length !== 2 || links[0].attrs.href !== 'HREF k1 router-2.panelbackup'
      || links[0].attrs.download !== 'router-2.panelbackup' || !/the passphrase router was given/.test(t) || !/200B/.test(t)) problems.push('its drawer: ' + t + ' ' + JSON.stringify(links.map((l) => l.attrs)));
  }
  if (typeof p.stop === 'function') p.stop();
  // Managing the NAS without being an administrator: listed, nothing to download.
  p = await nasPage({ can: (x) => x === 'nas.manage' });
  const row2 = walk(p.root).find((n) => n.attrs && n.attrs['aria-label'] === 'router\u2019s backups');
  if (!row2) problems.push('listed for nas.manage');
  else {
    await press(row2);
    if (walk(drawer.body).some((n) => n.tagName === 'a')) problems.push('a download for somebody not an administrator');
  }
  if (typeof p.stop === 'function') p.stop();
  // Neither: not asked. Nothing kept, or not answered: no section.
  p = await nasPage({ can: () => false });
  if (p.asked.includes('/api/backups-kept') || !walk(p.root).find((n) => /\bnskept\b/.test(cls(n))).hidden) problems.push('asked without managing the NAS');
  if (typeof p.stop === 'function') p.stop();
  for (const core of [async () => ({ kept: [] }), async () => { throw new Error('not a NAS'); }]) {
    p = await nasPage({ core });
    if (!walk(p.root).find((n) => /\bnskept\b/.test(cls(n))).hidden) problems.push('a section with nothing in it');
    if (typeof p.stop === 'function') p.stop();
  }

  // Maintenance: the row, and where it goes.
  const reqs = { out: [{ id: 'b1', direction: 'out', kind: 'backups', peer_name: 'media', state: 'done', last_at: 'L' }] };
  const mdeps = (can) => ({ el, clear, can, api: async (path) => (path === '/api/fleet/requests' ? reqs : null),
    title: (text) => el('h3', { class: 'hnhead3', text }), openDrawer: () => {}, closeDrawer: () => {},
    busyButton: (label) => el('button', { text: label }), dateText: (x) => x, dateTimeText: DT, duration: (n) => n + 's',
    followRestart: () => {}, cards: {} });
  let main = el('div', {});
  let stopM = mt.maintPage(main, mdeps(() => true));
  await tick();
  const nasRow = walk(main).find((n) => n.attrs && n.attrs['data-key'] === 'nas');
  const keys = walk(main).filter((n) => /\bmtrow\b/.test(cls(n))).map((n) => n.attrs['data-key']);
  if (!nasRow || !/Every night to media/.test(texts(nasRow)) || !/the last dt L/.test(texts(nasRow)) || keys.indexOf('nas') !== keys.indexOf('backup') + 1) problems.push('the row on Maintenance: ' + keys.join());
  else {
    const was = globalThis.location.hash;
    await press(nasRow);
    if (globalThis.location.hash !== '#panels' /* Other panels since 1.202.0 */) problems.push('the row goes to ' + globalThis.location.hash);
    globalThis.location.hash = was;
  }
  stopM();
  // Without reading the fleet: not asked.
  const askedM = [];
  main = el('div', {});
  stopM = mt.maintPage(main, { ...mdeps((x) => x === 'panel.admin'), api: async (path) => { askedM.push(path); return null; } });
  await tick();
  if (askedM.includes('/api/fleet/requests')) problems.push('the requests asked without core.fleet.read');
  stopM();

  // Through the panel managing the NAS: the files too.
  peer.fp = 'pppp';
  try {
    if (app.keptHref('k 1', 'a.panelbackup') !== '/peer/pppp/api/fleet/requests/in/k%201/backups/a.panelbackup') problems.push('through: ' + app.keptHref('k 1', 'a.panelbackup'));
  } finally {
    peer.fp = '';
  }
  if (app.keptHref('k1', 'a.panelbackup') !== '/api/fleet/requests/in/k1/backups/a.panelbackup') problems.push('here: ' + app.keptHref('k1', 'a.panelbackup'));
  // And the list of them, on the requests, while managing the NAS through another panel.
  {
    const savedFetch = globalThis.fetch;
    const savedES = globalThis.EventSource;
    globalThis.EventSource = class { constructor() { this.on = {}; } addEventListener() {} close() {} };
    const seen = [];
    globalThis.fetch = async (path) => {
      const q = String(path);
      seen.push(q);
      const p2 = q.replace(/^\/peer\/pppp/, '');
      let body = {};
      if (p2 === '/api/fleet/requests') body = { in: [{ id: 'k1', direction: 'in', kind: 'backups', peer_name: 'router', state: 'done', mount: '/srv/disk1/panel-backups/0a', made_at: new Date().toISOString() }], out: [], disks: [] };
      else if (p2 === '/api/fleet/requests/in/k1/backups') body = { backups: [{ name: 'r.panelbackup', size: 5, at: 'A' }] };
      else if (p2.startsWith('/api/fleet')) body = { self: { name: 'media', fingerprint: 'pppp', short: 'P', modules: [{ id: 'nas' }], status: { level: 'good', title: 'Fine' } }, paired: [], seen: [], found: [] };
      else if (p2.startsWith('/api/modules')) body = { modules: [] };
      return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => JSON.stringify(body) };
    };
    peer.fp = 'pppp';
    try {
      app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
      const mainP = el('div', {});
      await app.panelsView(mainP);
      await tick();
      const kb = walk(mainP).find((n) => n.tagName === 'button' && n.attrs['aria-label'] === 'The backups kept here for router');
      if (!kb) problems.push('no Kept backups while managing the NAS through another panel: ' + texts(mainP).slice(0, 300));
      else {
        await press(kb);
        await tick();
        const a = walk(mainP).find((n) => n.tagName === 'a' && n.textContent === 'Download');
        if (!seen.includes('/peer/pppp/api/fleet/requests/in/k1/backups') || !a || a.attrs.href !== '/peer/pppp/api/fleet/requests/in/k1/backups/r.panelbackup') problems.push('through: ' + (a && a.attrs.href) + ' ' + seen.join(' '));
      }
      try { window.listeners.hashchange(); } catch { /* cleanup ran */ }
      await tick();
    } finally {
      peer.fp = '';
      globalThis.fetch = savedFetch;
      globalThis.EventSource = savedES;
    }
  }

  if (problems.length) {
    console.error(`  FAIL where the backups show: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   where the backups show: no year 1, the NAS page\u2019s section and drawer, Maintenance\u2019s row, downloads through the managing panel');
  }
} catch (err) {
  console.error(`  FAIL where the backups show can’t be driven: ${err.stack}`);
  failed++;
}

/* WHAT EACH PANEL DOES, ON FLEET (1.185.0; design/appliances.md, decisions
 * 373-374): a card's lines from its panel's Home cards, one a job, the
 * wrong one amber; its drawer a look at each card as rows; both kept up
 * to date from Home's stream, without taking away what is typed below. */
try {
  const app = await import('../web/app.js');
  const problems = [];
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const shown = (root) => { const out = []; (function w(n) { if (!n || n.hidden) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const texts = (n) => shown(n).map((k) => k.textContent).filter(Boolean).join(' | ');
  const tick = (ms = 30) => new Promise((r) => setTimeout(r, ms));
  const press = async (b) => { if (typeof b.onclick === 'function') await b.onclick({}); for (const fn of (b._on && b._on.click) || []) await fn({}); };
  const TB = 1024 ** 4;
  const ring = (n) => ({ type: 'gauge', level: 'good', gauge: { ring: { pct: 80, center: String(n), label: 'online', keys: [{ label: 'Online', value: String(n) }, { label: 'Offline', value: '2' }] } } });
  const mkHome = () => ({
    catalog: [{ key: 'net/internet', title: 'Internet' }, { key: 'core/clients', title: 'Clients' }, { key: 'net/traffic', title: 'Traffic' },
      { key: 'core/activity', title: 'Activity' }, { key: 'dns/dns', title: 'DNS' },
      { key: 'peer:bbbbbbbbbbbbbbbb/panel', title: 'media' }, { key: 'peer:bbbbbbbbbbbbbbbb/nas/disks', title: 'media \u00b7 Disks' },
      { key: 'peer:bbbbbbbbbbbbbbbb/nas/shares', title: 'media \u00b7 Shares in use' }, { key: 'peer:bbbbbbbbbbbbbbbb/apps/apps', title: 'media \u00b7 Apps' },
      { key: 'peer:bbbbbbbbbbbbbbbb/core/kept', title: 'media \u00b7 Backups of other panels' }, { key: 'peer:bbbbbbbbbbbbbbbb/apps/nowplaying', title: 'media \u00b7 Now playing' },
      { key: 'peer:bbbbbbbbbbbbbbbb/sys/status', title: 'media \u00b7 Status' }, { key: 'peer:bbbbbbbbbbbbbbbb/core/health', title: 'media \u00b7 Health' },
      { key: 'peer:bbbbbbbbbbbbbbbb/dns/dns', title: 'media \u00b7 DNS' }, { key: 'peer:eeeeeeeeeeeeeeee/nas/disks', title: 'old-pi \u00b7 Disks' }],
    cards: {
      'net/internet': { type: 'status', level: 'good', status: { text: 'Reaching 1.1.1.1' } },
      'core/clients': ring(23),
      'net/traffic': { type: 'chart', level: 'good', chart: {} },
      'core/activity': { type: 'list', level: 'good', list: { rows: [{ name: 'anna signed in' }] } },
      'dns/dns': { type: 'number', level: 'good', number: { value: 18.44, decimals: 1, unit: '%', caption: 'blocked', figures: [{ label: 'queries', value: '41' }] } },
      'peer:bbbbbbbbbbbbbbbb/panel': { type: 'status', level: 'good', status: { text: 'Everything is working' } },
      'peer:bbbbbbbbbbbbbbbb/nas/disks': { type: 'status', level: 'good', facts: { free: 1.2 * TB }, status: { text: '1 disk, all well', rows: [{ name: 'disk1', detail: 'Mirrored \u00b7 1.2 TB free of 2T' }, { name: 'stick', detail: 'nearly full', level: 'warn' }] } },
      'peer:bbbbbbbbbbbbbbbb/nas/shares': { type: 'list', level: 'good', list: { rows: [1, 2, 3, 4, 5, 6].map((i) => (i === 5 ? { name: 'p5', hint: 'on 5' } : { name: 'p' + i, detail: 'on ' + i })) } },
      'peer:eeeeeeeeeeeeeeee/nas/disks': { type: 'status', level: 'good', status: { text: '2 disks, all well' } },
      'peer:bbbbbbbbbbbbbbbb/apps/apps': { type: 'status', level: 'good', status: { text: '1 of 1 apps running', detail: '1 with an update' } },
      'peer:bbbbbbbbbbbbbbbb/core/kept': { type: 'status', level: 'off', status: { text: 'None kept' } },
      'peer:bbbbbbbbbbbbbbbb/apps/nowplaying': { type: 'list', level: 'good', list: { rows: [], empty: 'Nothing is playing' } },
      'peer:bbbbbbbbbbbbbbbb/sys/status': { type: 'number', level: 'good', number: { value: null } },
      'peer:bbbbbbbbbbbbbbbb/core/health': { type: 'list', level: 'good', list: { rows: [{ name: 'fine' }] } },
    },
    channels: ['home.cards.net.access', 'home.cards.core.fleet.read'],
  });
  const router = { me: true, name: 'router', fingerprint: 'aaaaaaaaaaaaaaaa00', modules: [{ id: 'router' }], status: { level: 'good', title: 'Everything is working' } };
  const media = { name: 'media', fingerprint: 'bbbbbbbbbbbbbbbb00', online: true, modules: [{ id: 'nas' }, { id: 'apps' }], status: { level: 'good', title: 'Everything is working' } };
  let home = mkHome();
  // Whose cards are whose.
  const mine = app.fleetCardsOf(home, router);
  const theirs = app.fleetCardsOf(home, media);
  if (Object.keys(mine).join() !== 'net/internet,core/clients,net/traffic,core/activity,dns/dns') problems.push('this panel\u2019s: ' + Object.keys(mine).join());
  if (Object.keys(theirs).join() !== 'panel,nas/disks,nas/shares,apps/apps,core/kept,apps/nowplaying,sys/status,core/health') problems.push('media\u2019s: ' + Object.keys(theirs).join());
  if (Object.keys(app.fleetCardsOf(null, media)).length || Object.keys(app.fleetCardsOf(home, { ...media, fingerprint: 'cccccccccccccccc00' })).length) problems.push('another\u2019s, or none');
  // The lines.
  const J = (p, h) => app.fleetJobs(p, app.fleetCardsOf(h || home, p)).map((j) => j.icon + ':' + j.text + (j.bad ? ':bad' : '')).join(' / ');
  for (const [got, want] of [
    [J(router), 'globe:The internet is up / devices:23 devices online'],
    [J(media), 'data:1 disk, all well \u00b7 1.2 TB free / grid:1 of 1 apps running'],
    [J({ ...media, modules: [{ id: 'nas' }] }), 'data:1 disk, all well \u00b7 1.2 TB free'],
    [J({ ...media, modules: [] }), ''],
    [J({ ...media, modules: [], status: { level: 'bad', problems: ['Memory is nearly full'] } }), ''],
    [J({ ...media, status: { level: 'bad', problems: ['Memory is nearly full', 'x'] } }), 'data:1 disk, all well \u00b7 1.2 TB free / grid:1 of 1 apps running / alert:Memory is nearly full:bad'],
  ]) if (got !== want) problems.push('lines: ' + got + ', not ' + want);
  const h2 = mkHome();
  h2.cards['net/internet'] = { type: 'status', level: 'bad', status: { text: 'Cannot reach 1.1.1.1' } };
  h2.cards['core/clients'] = ring(1);
  h2.cards['peer:bbbbbbbbbbbbbbbb/nas/disks'] = { type: 'status', level: 'warn', facts: { free: 5 }, status: { text: 'Stick is nearly full' } };
  h2.cards['peer:bbbbbbbbbbbbbbbb/apps/apps'] = { type: 'status', level: 'off', status: { text: 'x' } };
  const h3 = mkHome();
  h3.cards['peer:bbbbbbbbbbbbbbbb/nas/disks'] = { type: 'status', level: 'good', facts: { disks: 0 }, status: { text: 'No disk is in use yet' } };
  if (J({ ...media, modules: [{ id: 'nas' }] }, h3) !== 'data:No disk is in use yet') problems.push('no free: ' + J({ ...media, modules: [{ id: 'nas' }] }, h3));
  for (const [got, want] of [
    [J({ ...router, status: { level: 'bad', problems: ['Cannot reach 1.1.1.1'] } }, h2), 'globe:Cannot reach 1.1.1.1:bad / devices:1 device online'],
    [J(media, h2), 'data:Stick is nearly full:bad'],
  ]) if (got !== want) problems.push('lines, wrong: ' + got + ', not ' + want);
  // The look.
  const G = (p, h) => app.fleetGlance(p, app.fleetCardsOf(h || home, p)).map((g) => g.head + '[' + g.rows.map((r) => r.name + (r.hint ? '=' + r.hint : '') + (r.bad ? '!' : '')).join(';') + ']').join(' ');
  for (const [got, want] of [
    [G(router), 'Internet[Reaching 1.1.1.1] Clients[23 online=Online 23 \u00b7 Offline 2] DNS[18.4% blocked=queries 41]'],
    [G(media), 'Disks[disk1=Mirrored \u00b7 1.2 TB free of 2T;stick=nearly full!] Shares in use[p1=on 1;p2=on 2;p3=on 3;p4=on 4;p5=on 5] Apps[1 of 1 apps running=1 with an update]'],
    [G(media, h2), 'Disks[Stick is nearly full!] Shares in use[p1=on 1;p2=on 2;p3=on 3;p4=on 4;p5=on 5]'],
  ]) if (got !== want) problems.push('look: ' + got + ', not ' + want);

  // Driven.
  const savedFetch = globalThis.fetch;
  const savedES = globalThis.EventSource;
  const streams = [];
  class FakeES { constructor(url) { this.url = url; this.on = {}; this.closed = false; streams.push(this); } addEventListener(n, fn) { this.on[n] = fn; } close() { this.closed = true; } }
  const asked = [];
  home = mkHome();
  globalThis.EventSource = FakeES;
  globalThis.fetch = async (path) => {
    const p = String(path);
    asked.push(p);
    let body = {};
    if (p === '/api/home') body = JSON.parse(JSON.stringify(home));
    else if (p === '/api/fleet/requests') body = { in: [], out: [], disks: [] };
    else if (p.startsWith('/api/fleet')) body = { self: { ...router, short: 'A', version: '1' }, paired: [{ ...media, share: 'accounts', short: 'B', version: '1' },
      { name: 'old-pi', fingerprint: 'eeeeeeeeeeeeeeee00', online: false, modules: [{ id: 'nas' }], status: { level: 'good', title: 'x' }, share: 'see', short: 'E' }], seen: [], found: [] };
    else if (p.startsWith('/api/modules')) body = { modules: [] };
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => JSON.stringify(body) };
  };
  let visFleet = null;
  const addWas = document.addEventListener, removeWas = document.removeEventListener;
  document.addEventListener = (ev, fn) => { if (ev === 'visibilitychange') visFleet = fn; };
  document.removeEventListener = () => {};
  try {
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    const main = el('div', {});
    await app.fleetView(main);
    await tick();
    const card = (fp) => walk(main).find((n) => /\bfleetcard\b/.test(cls(n)) && n.attrs['data-fp'] === fp);
    const lines = (fp) => walk(card(fp)).filter((n) => /\bfleetstate\b/.test(cls(n))).map((n) => walk(n).map((k) => k.textContent || '').join('') + (/\bbad\b/.test(cls(n)) ? '!' : '')).join(' / ');
    if (lines('bbbbbbbbbbbbbbbb00') !== '1 disk, all well \u00b7 1.2 TB free / 1 of 1 apps running') problems.push('media\u2019s card: ' + lines('bbbbbbbbbbbbbbbb00'));
    if (lines('aaaaaaaaaaaaaaaa00') !== 'The internet is up / 23 devices online') problems.push('this panel\u2019s card: ' + lines('aaaaaaaaaaaaaaaa00'));
    if (!/^Not heard from yet$|^Not answering/.test(lines('eeeeeeeeeeeeeeee00'))) problems.push('one not answering: ' + lines('eeeeeeeeeeeeeeee00'));
    await press(card('eeeeeeeeeeeeeeee00'));
    await tick();
    if (/Disks|About old-pi/.test(texts(document.querySelector('.drawer-body')))) problems.push('a look at one not answering: ' + texts(document.querySelector('.drawer-body')).slice(0, 200));
    const hs = streams.find((s) => /home\.cards/.test(s.url));
    if (!hs || !hs.url.includes(encodeURIComponent('home.cards.net.access,home.cards.core.fleet.read'))) problems.push('Home\u2019s stream: ' + streams.map((s) => s.url).join(' '));
    // The drawer: the look, then about it; a form below it stays as typed while the cards change.
    await press(card('bbbbbbbbbbbbbbbb00'));
    await tick();
    let d = document.querySelector('.drawer-body');
    const t = texts(d);
    if (!/Disks \| disk1 \| Mirrored/.test(t) || !/Shares in use/.test(t) || !/About media/.test(t) || /Health|Now playing|Backups of other panels/.test(t)) problems.push('the drawer: ' + t.slice(0, 500));
    if (t.indexOf('About media') > t.indexOf('Status | Everything')) problems.push('the look after the facts');
    const pw = walk(d).find((n) => n.tagName === 'input' && n.attrs.type === 'password');
    if (pw) pw.value = 'typed';
    hs.on['home.cards.core.fleet.read']({ data: JSON.stringify({ data: { cards: { 'peer:bbbbbbbbbbbbbbbb/apps/apps': { type: 'status', level: 'warn', status: { text: 'Not answering: Jellyfin', rows: [{ name: 'Jellyfin', detail: 'not answering', level: 'warn' }] } } } } }) });
    await tick(300);
    if (lines('bbbbbbbbbbbbbbbb00') !== '1 disk, all well \u00b7 1.2 TB free / Not answering: Jellyfin!') problems.push('the card, changed: ' + lines('bbbbbbbbbbbbbbbb00'));
    d = document.querySelector('.drawer-body');
    if (!/Jellyfin \| not answering/.test(texts(d))) problems.push('the drawer, changed: ' + texts(d).slice(0, 400));
    if (pw && (!walk(d).includes(pw) || pw.value !== 'typed')) problems.push('what was typed was taken away');
    // A card the list does not have: the list read again.
    asked.length = 0;
    home.catalog.push({ key: 'peer:bbbbbbbbbbbbbbbb/vpn/vpn', title: 'media \u00b7 VPN' });
    home.cards['peer:bbbbbbbbbbbbbbbb/vpn/vpn'] = { type: 'number', level: 'good', number: { value: 2, caption: 'connected' } };
    hs.on['home.cards.core.fleet.read']({ data: JSON.stringify({ data: { cards: { 'peer:bbbbbbbbbbbbbbbb/vpn/vpn': home.cards['peer:bbbbbbbbbbbbbbbb/vpn/vpn'] } } }) });
    await tick(300);
    if (!asked.includes('/api/home')) problems.push('the list not read again: ' + asked.join(' '));
    if (!/VPN \| 2 connected/.test(texts(document.querySelector('.drawer-body')))) problems.push('the new card not in the drawer');
    // Again: not read again for it.
    asked.length = 0;
    hs.on['home.cards.core.fleet.read']({ data: JSON.stringify({ data: { cards: { 'peer:bbbbbbbbbbbbbbbb/zz/zz': {} } } }) });
    hs.on['home.cards.core.fleet.read']({ data: JSON.stringify({ data: { cards: { 'peer:bbbbbbbbbbbbbbbb/zz/zz': {} } } }) });
    await tick(300);
    if (asked.filter((a) => a === '/api/home').length !== 1) problems.push('read again for one card ' + asked.filter((a) => a === '/api/home').length + ' times');
    // A channel more (a panel paired since): the stream opened again with it.
    home.channels = ['home.cards.net.access', 'home.cards.core.fleet.read', 'home.cards.nas.access'];
    const fleetEs = streams.find((s) => /ch=core\.fleet$/.test(s.url));
    fleetEs.on['core.fleet']({ data: '{}' });
    await tick(100);
    const hs2 = streams.filter((s) => /home\.cards/.test(s.url)).pop();
    if (hs2 === hs || !hs.closed || !hs2.url.includes('home.cards.nas.access')) problems.push('not opened again with the new channel');
    // Hidden: closed; shown again: opened.
    if (visFleet) {
      document.hidden = true;
      visFleet();
      await tick();
      if (!hs2.closed) problems.push('Home\u2019s stream left open while hidden');
      document.hidden = false;
    }
    // Left: both streams closed.
    try { window.listeners.hashchange(); } catch { /* cleanup ran */ }
    await tick();
    if (!streams.filter((s) => /home\.cards/.test(s.url)).every((s) => s.closed)) problems.push('Home\u2019s stream left open');
  } catch (err) {
    problems.push(err.stack);
  } finally {
    globalThis.fetch = savedFetch;
    globalThis.EventSource = savedES;
    document.addEventListener = addWas;
    document.removeEventListener = removeWas;
    delete document.hidden;
  }
  if (problems.length) {
    console.error(`  FAIL what each panel does, on Fleet: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   what each panel does, on Fleet: a line a job, the wrong one amber, a look in the drawer, kept up to date without taking away what is typed');
  }
} catch (err) {
  console.error(`  FAIL what each panel does, on Fleet, can’t be driven: ${err.stack}`);
  failed++;
}

/* THE PANELS PAGE, driven (1.101.0; design/appliances.md, decisions 32-35,
 * 44-47): the paired panels with their status lines, the ones found on the
 * network, showing a code, pairing with the code typed, revoking in two
 * presses, nothing to press for an account that may only read, and its own
 * stream -- opened while it shows, closed when it is left, and not the
 * shell's.
 */
try {
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  const savedES = globalThis.EventSource;
  const streams = [];
  class FakeES {
    constructor(url) { this.url = url; this.on = {}; this.closed = false; streams.push(this); }
    addEventListener(name, fn) { this.on[name] = fn; }
    close() { this.closed = true; }
  }
  globalThis.EventSource = FakeES;
  const asked = [];
  let paired = [{ fingerprint: 'bbbb', short: 'BBBB-0000-0000-0000', name: 'nas', address: '192.168.50.7:443',
    version: '1.101.0', modules: [{ id: 'nas', name: 'NAS' }], online: true, last_seen: new Date().toISOString(),
    status: { level: 'bad', title: 'One thing needs attention', problems: ['disk 2 is failing'] } }];
  const fleetBody = () => ({
    self: { name: 'router', fingerprint: 'aaaa', short: 'AAAA-0000-0000-0000', version: '1.101.0',
      certificate: { sha256: '3F:9A:12:C0:77:DE:B4:12:00', short: '3F9A-12C0-77DE-B412' } },
    paired,
    found: [{ fingerprint: 'cccc', short: 'CCCC-0000-0000-0000', name: 'media', address: '192.168.50.9:443',
      version: '1.101.0', interface: 'eth1', online: true }],
    code: waiting,
  });
  let waiting = null;
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    asked.push(method + ' ' + path + ' ' + ((init && init.body) || ''));
    let body = {};
    if (String(path) === '/api/fleet') body = fleetBody();
    if (String(path) === '/api/fleet/code' && method === 'POST') {
      /* Said to the millisecond when made, read back to the second -- as
       * 1.110.0's panel did, which put the code away at the next read. */
      const exp = new Date(Math.floor(Date.now() / 1000) * 1000 + 600487);
      body = { code: 'K7QM-2XWD-9F', expires: exp.toISOString(), name: 'router', short: 'AAAA' };
      waiting = { waiting: true, expires: new Date(Math.floor(exp.getTime() / 1000) * 1000).toISOString() };
    }
    if (String(path).startsWith('/api/fleet/peers/') && method === 'DELETE') { paired = []; body = { ok: true, told: true }; }
    if (String(path) === '/api/fleet/pair' && /WRONG/.test((init && init.body) || '')) {
      body = { error: { code: 'refused', message: 'media refused the code: it isn’t the one it shows' } };
      const text = JSON.stringify(body);
      return { ok: false, status: 403, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
    }
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  const tick = (ms = 30) => new Promise((r) => setTimeout(r, ms));
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const texts = (n) => walk(n).map((k) => k.textContent).join(' | ');
  const buttons = (n) => walk(n).filter((k) => k.tagName === 'button');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({});
    for (const fn of (b._on && b._on.click) || []) await fn({});
  };
  const leave = async () => { try { window.listeners.hashchange(); } catch { /* cleanup ran */ } await tick(); };
  const problems = [];
  try {
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    let main = el('div', {});
    await app.panelsView(main);
    await tick();
    const t = texts(main);
    if (!/This panel: router/.test(t) || !/nas/.test(t) || !/One thing needs attention/.test(t) || !/disk 2 is failing/.test(t)) {
      problems.push('the paired panel and its status line: ' + t);
    }
    if (!/media/.test(t) || !/on eth1/.test(t)) problems.push('the panel found on the network');
    // The web certificate, to compare with the app (1.130.1).
    const cert = walk(main).find((n) => /^Certificate 3F9A-12C0-77DE-B412/.test(n.textContent || '') && n.attrs && n.attrs.title);
    if (!cert || cert.attrs.title !== 'SHA-256 3F:9A:12:C0:77:DE:B4:12:00') problems.push('the certificate\u2019s fingerprint isn’t shown');
    const es = streams[streams.length - 1];
    if (!es || !/ch=core\.fleet$/.test(decodeURIComponent(es.url))) throw new Error('the page opened no stream of its own');

    // A code.
    await press(buttons(main).find((b) => b.textContent === 'Show a pairing code'));
    await tick();
    if (!/K7QM-2XWD-9F/.test(texts(main)) || !/next to router \(AAAA-0000-0000-0000\)/.test(texts(main))) {
      problems.push('the code isn’t shown with this panel’s name: ' + texts(main));
    }
    // The page reads the panels again (the code's own change says so): the code stays.
    es.on['core.fleet']({ data: '{}' });
    await tick();
    if (!/K7QM-2XWD-9F/.test(texts(main))) problems.push('the code went at the next read of the panels');
    // A click copies it, as shown (1.111.0), and says so.
    const copied = [];
    const savedNav = Object.getOwnPropertyDescriptor(globalThis, 'navigator');
    Object.defineProperty(globalThis, 'navigator', { configurable: true,
      value: { clipboard: { writeText: async (x) => { copied.push(x); } } } });
    const shown = walk(main).find((n) => n.attrs && n.attrs.title === 'Click to copy');
    if (!shown || shown.textContent !== 'K7QM-2XWD-9F') {
      problems.push('the code can’t be clicked to copy');
    } else {
      await press(shown);
      await tick();
      if (copied.join() !== 'K7QM-2XWD-9F') problems.push('a click on the code copied ' + JSON.stringify(copied));
      if (!/Copied/.test(texts(main))) problems.push('a copied code doesn’t say so');
      // The countdown ticks without making the code again: a selection of it stays.
      await tick(1100);
      if (!walk(main).includes(shown)) problems.push('the code is drawn again every second, taking a selection with it');
    }
    if (savedNav) Object.defineProperty(globalThis, 'navigator', savedNav); else delete globalThis.navigator;
    // Pairing with the code typed.
    await press(buttons(main).find((b) => b.attrs['aria-label'] === 'Pair with media'));
    const input = walk(main).find((n) => n.tagName === 'input' && n.attrs['aria-label'] === 'The code media shows');
    if (!input) throw new Error('no place to type the code');
    // Typed: capitals, and the dashes put in (1.111.0).
    const typeIn = async (v, inputType = 'insertText') => {
      input.value = v;
      input.selectionStart = v.length;
      for (const fn of input._on.input || []) await fn({ inputType });
      return input.value;
    };
    for (const [v, want, how] of [['k', 'K'], ['k7qm', 'K7QM-'], ['K7QM-2', 'K7QM-2'], ['k7qm2xwd', 'K7QM-2XWD-'],
      ['K7QM-2XWD-9f', 'K7QM-2XWD-9F'], ['K7QM', 'K7QM', 'deleteContentBackward'],
      [' k7qm 2xwd 9f ', 'K7QM-2XWD-9F', 'insertFromPaste'], ['k7qm2xwd9fzz', 'K7QM-2XWD-9F']]) {
      const got = await typeIn(v, how);
      if (got !== want) problems.push(`typing ${JSON.stringify(v)} gave ${JSON.stringify(got)}, not ${JSON.stringify(want)}`);
    }
    // The caret stays after the same letter, a dash put in or not.
    for (const [raw, at, ins, want] of [['K7QZM-2XWD', 4, true, 5], ['K7QM', 4, true, 5], ['K7QM2', 5, true, 6],
      ['K7Q-2XWD', 3, false, 3], ['K7QMX-2XWD-9F', 5, true, 6]]) {
      const got = app.codeAsTyped(raw, at, ins).caret;
      if (got !== want) problems.push(`the caret after ${JSON.stringify(raw)}@${at} went to ${got}, not ${want}`);
    }
    // A refused code is said, where it was typed (1.110.1: it was not).
    input.value = 'WRONG-CODE-1';
    await press(buttons(main).find((b) => b.textContent === 'Pair'));
    await tick();
    if (!/media refused the code/.test(texts(main))) problems.push('a refused pairing says nothing');
    const again = walk(main).find((n) => n.tagName === 'input' && n.attrs['aria-label'] === 'The code media shows');
    if (!again) throw new Error('the code box went after a refusal');
    again.value = 'k7qm-2xwd-9f';
    asked.length = 0;
    await press(buttons(main).find((b) => b.textContent === 'Pair'));
    await tick();
    if (!asked.some((a) => a.startsWith('POST /api/fleet/pair') && /"address":"192\.168\.50\.9:443"/.test(a)
      && /"fingerprint":"cccc"/.test(a) && /"code":"k7qm-2xwd-9f"/.test(a))) {
      problems.push('pairing wasn’t asked for with the code typed: ' + asked.join('; '));
    }
    // Revoking: two presses.
    asked.length = 0;
    await press(buttons(main).find((b) => b.attrs['aria-label'] === 'Revoke the pairing with nas'));
    if (asked.some((a) => a.startsWith('DELETE'))) problems.push('revoked on the first press');
    await press(buttons(main).find((b) => b.textContent === 'Revoke'));
    await tick();
    if (!asked.some((a) => a.startsWith('DELETE /api/fleet/peers/bbbb'))) problems.push('not revoked: ' + asked.join('; '));
    if (!/None yet/.test(texts(main))) problems.push('the revoked panel is still listed');
    // Something changed: the page asks again.
    asked.length = 0;
    es.on['core.fleet']({ data: '{}' });
    await tick();
    if (!asked.some((a) => a.startsWith('GET /api/fleet'))) problems.push('a change doesn’t refresh the page');
    await leave();
    if (!es.closed) problems.push('leaving Panels leaves its stream open');

    // An account that may only read: nothing to press.
    app.adopt({ user: { username: 'op', id: 2 }, grants: ['core.fleet.read', 'core.event.subscribe'], csrf: 'stub',
      server: { version: 'test', uptime: 1, dev: false } });
    paired = fleetBody().paired.length ? paired : [{ fingerprint: 'bbbb', short: 'B', name: 'nas', address: 'x:443', online: false }];
    main = el('div', {});
    await app.panelsView(main);
    await tick();
    const labels = buttons(main).map((b) => b.textContent).filter((x) => /Pair|Revoke|code/.test(x));
    if (labels.length) problems.push('buttons for an account that may only read: ' + labels.join(', '));
    if (!/not heard from yet|not answering/.test(texts(main))) problems.push('a panel not answering isn’t said so');
    await leave();

    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    // A code used (or ended elsewhere) leaves the page.
    main = el('div', {});
    await app.panelsView(main);
    await tick();
    await press(buttons(main).find((b) => b.textContent === 'Show a pairing code'));
    await tick();
    if (!/K7QM-2XWD-9F/.test(texts(main))) problems.push('no code shown');
    let es2 = streams[streams.length - 1];
    waiting = null;
    es2.on['core.fleet']({ data: '{}' }); // the code was used: /api/fleet says none waits
    await tick();
    if (/K7QM-2XWD-9F/.test(texts(main))) problems.push('a used code stays on the page');
    // Typing a code: a change elsewhere does not take the box away.
    await press(buttons(main).find((b) => b.attrs['aria-label'] === 'Pair with media'));
    const box = walk(main).find((n) => n.tagName === 'input' && n.attrs['aria-label'] === 'The code media shows');
    es2.on['core.fleet']({ data: '{}' });
    await tick();
    const box2 = walk(main).find((n) => n.tagName === 'input' && n.attrs['aria-label'] === 'The code media shows');
    if (!box || box !== box2) problems.push('the code box is made again while it is typed in');
    await leave();
    // The list cannot be read: said, not "none".
    const okFetch = globalThis.fetch;
    globalThis.fetch = async (path, init) => {
      if (String(path) === '/api/fleet') {
        const body = { error: { code: 'no_fleet', message: 'This panel has no fleet identity.' } };
        return { ok: false, status: 503, headers: { get: () => 'application/json' }, json: async () => body, text: async () => JSON.stringify(body) };
      }
      return okFetch(path, init);
    };
    main = el('div', {});
    await app.panelsView(main);
    await tick();
    if (!/couldn’t read/.test(texts(main)) || /None yet|No other panel/.test(texts(main))) {
      problems.push('a page that couldn’t be read: ' + texts(main));
    }
    globalThis.fetch = okFetch;
    await leave();
  } catch (err) {
    problems.push(err.stack);
  } finally {
    globalThis.fetch = savedFetch;
    globalThis.EventSource = savedES;
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
  }
  if (problems.length) {
    console.error(`  FAIL the Panels page: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   Panels lists, shows a code, pairs with the code typed, revokes in two presses, and follows its own stream');
  }
} catch (err) {
  console.error(`  FAIL the Panels page can’t be driven: ${err.message}`);
  failed++;
}

/* THE PANELS PAGE'S PHONES, driven (1.130.0; design/appliances.md,
 * decisions 169-174): every account's phone listed with whose it is and
 * when it was last seen; an administrator revokes any in two presses; an
 * account that may only read the page revokes its own and no other; a
 * list that cannot be read is said, not shown as none.
 */
try {
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  const savedES = globalThis.EventSource;
  globalThis.EventSource = class { constructor() { this.on = {}; } addEventListener(n, f) { this.on[n] = f; } close() {} };
  const asked = [];
  const ago = new Date(Date.now() - 3600e3).toISOString();
  let phones = [
    { id: 4, name: 'Anna\u2019s iPhone', username: 'anna', created_at: ago, last_seen: ago, last_addr: '10.0.1.7', this: false },
    { id: 5, name: 'Op\u2019s iPhone', username: 'op', created_at: ago, last_seen: ago, last_addr: '', this: false },
  ];
  let phonesFail = false;
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    asked.push(method + ' ' + path);
    let body = {};
    let status = 200;
    if (String(path) === '/api/fleet') {
      body = { self: { name: 'router', fingerprint: 'aaaa', short: 'AAAA', version: 'test' }, paired: [], found: [], code: null };
    }
    if (String(path) === '/api/phones') {
      if (phonesFail) { status = 500; body = { error: { code: 'phones_failed', message: 'The phones couldn’t be read.' } }; }
      else body = { phones };
    }
    const m = String(path).match(/^\/api\/phones\/(\d+)$/);
    if (m && method === 'DELETE') { phones = phones.filter((p) => p.id !== Number(m[1])); body = { ok: true }; }
    const text = JSON.stringify(body);
    return { ok: status === 200, status, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  const tick = (ms = 30) => new Promise((r) => setTimeout(r, ms));
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const texts = (n) => walk(n).map((k) => k.textContent).join(' | ');
  const buttons = (n) => walk(n).filter((k) => k.tagName === 'button');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({});
    for (const fn of (b._on && b._on.click) || []) await fn({});
  };
  const leave = async () => { try { window.listeners.hashchange(); } catch { /* cleanup ran */ } await tick(); };
  const problems = [];
  try {
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    let main = el('div', {});
    await app.panelsView(main);
    await tick();
    const t = texts(main);
    if (!/Phones/.test(t) || !/Anna\u2019s iPhone/.test(t) || !/anna \u00b7 paired/.test(t) || !/from 10\.0\.1\.7/.test(t)) {
      problems.push('the phones, with whose and where last seen: ' + t);
    }
    asked.length = 0;
    await press(buttons(main).find((b) => b.attrs['aria-label'] === 'Revoke Anna\u2019s iPhone'));
    if (asked.some((a) => a.startsWith('DELETE'))) problems.push('a phone revoked on the first press');
    if (!/It’s signed out right away/.test(texts(main))) problems.push('the second press doesn’t say what it does');
    await press(buttons(main).find((b) => b.textContent === 'Revoke'));
    await tick();
    if (!asked.includes('DELETE /api/phones/4')) problems.push('not revoked: ' + asked.join('; '));
    if (/Anna\u2019s iPhone/.test(texts(main))) problems.push('the revoked phone is still listed');
    await leave();

    // One that may only read the page: its own phone, and no other.
    phones.push({ id: 6, name: 'Bram\u2019s phone', username: 'bram', created_at: ago, last_seen: ago, last_addr: '' });
    app.adopt({ user: { username: 'op', id: 2 }, grants: ['core.fleet.read', 'core.event.subscribe'], csrf: 'stub',
      server: { version: 'test', uptime: 1, dev: false } });
    main = el('div', {});
    await app.panelsView(main);
    await tick();
    const labels = buttons(main).map((b) => b.attrs['aria-label'] || b.textContent).filter((x) => /Revoke/.test(x));
    if (labels.join() !== 'Revoke Op\u2019s iPhone') problems.push('what an account that may only read can revoke: ' + labels.join(', '));
    await leave();

    // None, and none readable: two different things.
    phones = [];
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    main = el('div', {});
    await app.panelsView(main);
    await tick();
    if (!/No phone is paired/.test(texts(main))) problems.push('no phones isn’t said: ' + texts(main));
    await leave();
    phonesFail = true;
    main = el('div', {});
    await app.panelsView(main);
    await tick();
    if (!/The phones couldn’t be read/.test(texts(main)) || /No phone is paired/.test(texts(main))) {
      problems.push('a list that couldn’t be read: ' + texts(main));
    }
    await leave();
  } catch (err) {
    problems.push(err.stack);
  } finally {
    globalThis.fetch = savedFetch;
    globalThis.EventSource = savedES;
    app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
  }
  if (problems.length) {
    console.error(`  FAIL the Panels page's phones: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   Panels lists the phones, revokes one in two presses, and lets a reader revoke only its own');
  }
} catch (err) {
  console.error(`  FAIL the Panels page's phones can’t be driven: ${err.message}`);
  failed++;
}

/* THE PROFILES PAGE, driven (1.98.0; design/appliances.md, decisions 6, 7
 * and 19). Home sends an administrator there while the question is
 * unanswered; "Make this a router" opens the LAN form with the suggested
 * port chosen and sends it; "Decide later" answers and goes Home.
 */
try {
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  const asked = [];
  let pending = true;
  let routerOn = false;
  let nasOn = false;
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    asked.push(method + ' ' + path + ' ' + ((init && init.body) || ''));
    let body = {};
    if (String(path) === '/api/profiles' && method === 'GET') body = { pending };
    if (String(path) === '/api/profiles' && method === 'POST') { pending = false; body = { ok: true }; }
    if (String(path) === '/api/modules') {
      body = { modules: [{ id: 'router', name: 'Router', group: true, enabled: routerOn, available: true,
        why: 'chosen', notice: { kind: 'choose-lan' } },
      { id: 'nas', name: 'NAS', enabled: nasOn, available: true, packages: ['samba'], missing: [] },
      { id: 'apps', name: 'Self-hosted', enabled: false, available: true, packages: ['podman'], missing: ['podman'] }] };
    }
    if (String(path) === '/api/modules/nas' && method === 'POST') { nasOn = true; body = { ok: true, changed: true }; }
    if (String(path) === '/api/modules/apps/install' && method === 'POST') body = { ok: true };
    if (String(path) === '/api/modules/router/lan-ports') {
      body = { wan: 'eth0', default_addr: '192.168.50.1', suggested: 'eth2',
        ports: [{ iface: 'eth1', kind: 'wired', addr: '10.3.3.3' }, { iface: 'eth2', kind: 'wired', addr: '169.254.4.4' }],
        notes: [] };
    }
    if (String(path) === '/api/modules/router' && method === 'POST') { routerOn = true; body = { ok: true, changed: true }; }
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' },
      json: async () => body, text: async () => text };
  };
  const tick = () => new Promise((r) => setTimeout(r, 30));
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const buttons = (n) => walk(n).filter((k) => k.tagName === 'button');
  const texts = (n) => walk(n).map((k) => k.textContent).join(' | ');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({});
    for (const fn of (b._on && b._on.click) || []) await fn({});
  };
  const problems = [];
  try {
    // Home sends an administrator to the page while it is unanswered...
    location.hash = '';
    window.location.hash = '';
    await app.offerProfiles(true);
    if (location.hash !== '#profiles') problems.push('Home doesn’t send a fresh install to the profiles page (' + location.hash + ')');
    // Once per load of the panel: coming back to Home does not send them again.
    location.hash = '';
    await app.offerProfiles();
    if (location.hash === '#profiles') problems.push('Home sends them to the profiles page a second time');
    // ...and not once it is answered.
    pending = false;
    location.hash = '';
    await app.offerProfiles(true);
    if (location.hash === '#profiles') problems.push('an answered machine is sent to the profiles page');
    pending = true;

    app.refreshModules();
    const main = el('div', {});
    await app.profilesView(main);
    await tick();
    if (!/What is this machine for/.test(texts(main))) throw new Error('the page has no question');
    await press(buttons(main).find((b) => b.textContent === 'Make this a router'));
    await tick();
    await tick();
    const radio = walk(main).find((k) => k.tagName === 'input' && k.attrs.value === 'eth2');
    if (!radio || !radio.checked) problems.push('the suggested LAN port isn’t chosen to begin with');
    if (!/eth2, wired \(now 169\.254\.4\.4\) \u2014 suggested/.test(texts(main))) problems.push('the suggestion isn’t said');
    const addr = walk(main).find((k) => k.tagName === 'input' && k.attrs.type === 'text');
    if (!addr || addr.value !== '192.168.50.1') problems.push('the LAN address isn’t offered');
    const go = buttons(main).find((b) => b.textContent === 'Enable Router');
    if (!go || go.disabled) throw new Error('Enable Router can’t be pressed with the suggestion chosen');
    asked.length = 0;
    await press(go);
    await tick();
    if (!asked.some((a) => a.startsWith('POST /api/modules/router ') && /"lan_iface":"eth2"/.test(a)
      && /"lan_addr":"192\.168\.50\.1"/.test(a))) {
      problems.push('Router wasn’t switched on with the chosen port (' + asked.join('; ') + ')');
    }
    if (!/waiting for you to confirm it/.test(texts(main))) problems.push('the page doesn’t say the switch waits to be confirmed');

    // Decide later answers the question and goes Home.
    routerOn = false;
    const main2 = el('div', {});
    await app.profilesView(main2);
    await tick();
    asked.length = 0;
    location.hash = '#profiles';
    await press(buttons(main2).find((b) => b.textContent === 'Decide later'));
    await tick();
    if (!asked.some((a) => a.startsWith('POST /api/profiles') && /"choice":"later"/.test(a))) {
      problems.push('decide later wasn’t sent (' + asked.join('; ') + ')');
    }
    if (location.hash !== '#home') problems.push('decide later doesn’t go Home');
    // Refused: said under its row, and the page stays.
    const savedFetch2 = globalThis.fetch;
    globalThis.fetch = async (path, init) => {
      if (String(path) === '/api/profiles' && init && init.method === 'POST') {
        const body = { ok: false, problem: 'couldn’t record the answer' };
        return { ok: true, status: 200, headers: { get: () => 'application/json' },
          json: async () => body, text: async () => JSON.stringify(body) };
      }
      return savedFetch2(path, init);
    };
    const main3 = el('div', {});
    await app.profilesView(main3);
    await tick();
    location.hash = '#profiles';
    await press(buttons(main3).find((b) => b.textContent === 'Decide later'));
    await tick();
    if (!/couldn’t record the answer/.test(texts(main3))) problems.push('a refused decide later says nothing');
    if (location.hash !== '#profiles') problems.push('a refused decide later left the page');
    globalThis.fetch = savedFetch2;
    // NAS and Apps (1.121.0): switched on here; one needing packages installs them on the Modules page.
    const main4 = el('div', {});
    app.refreshModules();
    await app.profilesView(main4);
    await tick();
    const t4 = texts(main4);
    if (!/NAS/.test(t4) || !/Keep files on disks plugged in here/.test(t4) || !/Self-hosted/.test(t4) || /\bApps\b/.test(t4) || !/Jellyfin for your films/.test(t4)) {
      problems.push('NAS and Apps aren’t offered: ' + t4);
    }
    if (!/It needs podman, downloaded from the internet/.test(t4)) problems.push('Apps doesn’t say what it needs');
    const sw = buttons(main4).filter((b) => b.textContent === 'Switch on');
    const inst = buttons(main4).find((b) => b.textContent === 'Install and switch on');
    if (sw.length !== 1 || !inst) problems.push('the buttons: ' + buttons(main4).map((b) => b.textContent).join(','));
    else {
      asked.length = 0;
      await press(sw[0]);
      await tick();
      if (!asked.some((a) => a.startsWith('POST /api/modules/nas ') && /"enabled":true/.test(a))) problems.push('NAS wasn’t switched on: ' + asked.join('; '));
      if (!/NAS is on: its page is in the menu/.test(texts(main4))) problems.push('NAS on isn’t said: ' + texts(main4));
      location.hash = '#profiles';
      asked.length = 0;
      await press(inst);
      await tick();
      if (!asked.some((a) => a.startsWith('POST /api/modules/apps/install'))) problems.push('Apps wasn’t installed: ' + asked.join('; '));
      if (location.hash !== '#modules') problems.push('the install\u2019s page didn’t open: ' + location.hash);
    }
    if (/null|undefined/.test(texts(main) + texts(main2) + texts(main4))) problems.push('null or undefined in the page');
  } catch (err) {
    problems.push(err.message);
  } finally {
    globalThis.fetch = savedFetch;
    location.hash = '';
  }
  if (problems.length) {
    console.error(`  FAIL the profiles page: ${problems.join('; ')}`);
    failed++;
  } else {
    console.log('  ok   the profiles page is offered once, suggests the LAN port, offers NAS and Apps, and answers');
  }
} catch (err) {
  console.error(`  FAIL the profiles page can’t be driven: ${err.message}`);
  failed++;
}

/* THE NEW-PASSWORD SCREEN, driven (1.92.2).
 *
 * What an account still using the published password sees instead of the
 * panel. Filled in and submitted the way a person does, with fetch
 * answering as the server does: it must send the current password and the
 * new one, refuse a mismatched pair without sending anything, and build no
 * `null` into the page on the way.
 */
try {
  const app = await import('../web/app.js');
  const savedFetch = globalThis.fetch;
  const asked = [];
  globalThis.fetch = async (path, init) => {
    asked.push(((init && init.method) || 'GET') + ' ' + path + ' ' + ((init && init.body) || ''));
    const body = String(path) === '/api/session'
      ? { user: { username: 'admin', id: 7, must_change_password: false }, grants: [], csrf: 'c' }
      : { ok: true };
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' },
      json: async () => body, text: async () => text };
  };
  try {
    if (typeof app.newPasswordView !== 'function') throw new Error('newPasswordView isn’t exported');
    const walk = (root) => {
      const out = [];
      (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
      return out;
    };
    const view = app.newPasswordView();
    const nodes = walk(view);
    const form = nodes.find((n) => n.tagName === 'form');
    const pw = nodes.filter((n) => n.tagName === 'input' && n.attrs.type === 'password');
    if (!form || pw.length !== 3) throw new Error(`expected a form with three password fields, found ${pw.length}`);
    const submit = async () => {
      for (const fn of (form._on && form._on.submit) || []) await fn({ preventDefault() {} });
    };
    const problems = [];
    [pw[0]._value, pw[1]._value, pw[2]._value] = ['panel', 'first choice', 'second choice'];
    await submit();
    if (asked.some((a) => a.startsWith('POST /api/session/password'))) {
      problems.push('two different new passwords were sent');
    }
    pw[2]._value = 'first choice';
    await submit();
    const sent = asked.find((a) => a.startsWith('POST /api/session/password'));
    if (!sent) problems.push('submitting sent nothing');
    else if (!/"current":"panel"/.test(sent) || !/"new":"first choice"/.test(sent)) {
      problems.push('sent the wrong thing: ' + sent);
    }
    if (problems.length) {
      console.error(`  FAIL the new-password screen: ${problems.join('; ')}`);
      failed++;
    } else {
      console.log('  ok   the new-password screen refuses a mismatch and sends the change');
    }
  } finally {
    globalThis.fetch = savedFetch;
  }
} catch (err) {
  console.error(`  FAIL the new-password screen can’t be driven: ${err.message}`);
  failed++;
}

/* A restart followed (1.142.0, decision 209): where it is, from
 * /api/health's answers -- the old panel-api still answering, none, the new
 * one starting, ready -- said in the band on every page, the page loaded
 * again once it is back; five minutes on, late, and still asking. */
try {
  const app = await import('../web/app.js');
  const problems = [];
  for (const [h, el, want] of [[null, 10, 'away'], [{ status: 'ok', uptime: 5000 }, 10, 'stopping'], [{ status: 'ok', uptime: 11 }, 10, 'stopping'],
    [{ status: 'degraded', uptime: 3 }, 40, 'starting'], [{ status: 'ok', uptime: 4 }, 40, 'back'], [{ status: 'ok' }, 40, 'away']]) {
    if (app.restartPhase(h, el) !== want) problems.push(JSON.stringify(h) + ' at ' + el + 's: ' + app.restartPhase(h, el) + ', not ' + want);
  }
  const texts = [
    [app.restartBandText('the router', 'away', 72000), 'The router is restarting. This page waits, and reloads when it’s back (1:12).'],
    [app.restartBandText('the machine', 'stopping', 1000), 'Restarting the machine… it stops answering in a moment.'],
    [app.restartBandText('the machine', 'starting', 95000), 'The machine is starting up… (1:35)'],
    [app.restartBandText('the machine', 'back', 95000), 'The machine is back. Loading the page again…'],
    [app.restartBandText('the machine', 'away', 6 * 60000 + 5000), 'The machine isn’t back after 6 minutes (6:05). It may still be starting. If it doesn’t come back, check that it has power and its network cable is plugged in.'],
  ];
  for (const [got, want] of texts) if (got !== want) problems.push('said "' + got + '", not "' + want + '"');

  // Followed through, with answers in turn and a clock that moves ten seconds an ask.
  let clock = 1_000_000;
  const answers = [{ status: 'ok', uptime: 9000 }, null, null, { status: 'degraded', uptime: 3 }, { status: 'ok', uptime: 5 }];
  const seen = [];
  let reloaded = 0;
  const band = () => document.querySelector('.restart-band');
  const walkT = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const textOf = (n) => walkT(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join(' ');
  if (!band()) problems.push('no restart band on the page');
  await new Promise((resolve) => {
    app.followRestart('the machine', {
      every: 1, now: () => clock, reload: () => { reloaded++; resolve(); },
      fetch: async () => {
        seen.push(band() ? textOf(band()) : '');
        clock += 10000;
        const a = answers.shift();
        if (a === null) throw new Error('no answer');
        return { json: async () => a };
      },
    });
    setTimeout(resolve, 2000);
  });
  const want = ['Restarting the machine… it stops answering in a moment.', 'Restarting the machine… it stops answering in a moment.',
    'The machine is restarting. This page waits, and reloads when it’s back (0:20).',
    'The machine is restarting. This page waits, and reloads when it’s back (0:30).', 'The machine is starting up… (0:40)'];
  if (JSON.stringify(seen) !== JSON.stringify(want)) problems.push('the band in turn: ' + JSON.stringify(seen));
  if (reloaded !== 1) problems.push('loaded again ' + reloaded + ' times');
  if (!band() || band().hidden || !/is back/.test(textOf(band())) || !/\bback\b/.test(band().className)) problems.push('back, not said: ' + (band() && textOf(band())));
  // Late: still asking, said so.
  clock = 5_000_000;
  let asks = 0;
  const f = app.followRestart('the router', { every: 1, now: () => clock, since: clock - 6 * 60000, fetch: async () => { asks++; throw new Error('away'); } });
  await new Promise((r) => setTimeout(r, 30));
  if (!/isn’t back after 6 minutes/.test(textOf(band())) || !/\blate\b/.test(band().className) || asks < 1) {
    problems.push('late: ' + textOf(band()) + ' after ' + asks + ' asks');
  }
  await new Promise((r) => setTimeout(r, 30));
  if (asks < 2) problems.push('late, and no longer asking: ' + asks);
  app.stopFollowingRestart();
  // The page loaded again by hand while following: followed on; one from long ago, not.
  const kept = new Map();
  globalThis.sessionStorage = { getItem: (k) => (kept.has(k) ? kept.get(k) : null), setItem: (k, v) => kept.set(k, String(v)), removeItem: (k) => kept.delete(k) };
  try {
    kept.set('panel.restart', JSON.stringify({ what: 'the router', since: Date.now() - 20000 }));
    app.buildFrame();
    if (!band() || band().hidden || !/router/.test(textOf(band()))) problems.push('not followed on after loading again: ' + (band() && textOf(band())));
    app.stopFollowingRestart();
    if (kept.has('panel.restart')) problems.push('kept after following stopped');
    kept.set('panel.restart', JSON.stringify({ what: 'the router', since: Date.now() - 20 * 60000 }));
    app.buildFrame();
    if (!band() || !band().hidden || kept.has('panel.restart')) problems.push('a restart from twenty minutes ago followed');
  } finally {
    delete globalThis.sessionStorage;
    app.stopFollowingRestart();
  }
  if (problems.length) {
    console.error('  FAIL a restart followed: ' + problems.join('; '));
    failed++;
  } else {
    console.log('  ok   a restart is followed in a band until the machine is back, then the page loads again');
  }
} catch (err) {
  console.error(`  FAIL a restart followed can’t be driven: ${err.message}`);
  failed++;
}


/* THE MENU OF FOUR (1.154.0; decisions 252-262): Home, Network, Activity
 * and Settings in the rail; everything else in Settings' list, grouped,
 * none lost; the search finding pages, the things on them and people.
 * The only menu since 1.176.0: the old one went (decision 326). */
try {
  const app = await import('../web/app.js');
  app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
  const problems = [];
  const walkNodes = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const walkText = (n) => walkNodes(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).join('');
  const E = (id, label, group, order, extra) => ({ id, label, group, order, hint: label + ' hint', find: [], ...(extra || {}) });
  const entries = [
    E('home', 'Home', 0, 0), E('panels', 'Panels', 0, 1, { find: ['Pair a panel'] }), E('household', 'Household', 0, 2, { find: ['Pause', 'Pause schedules'] }),
    E('activity', 'Activity', 4, 20), E('accounts', 'Accounts', 4, 32), E('modules', 'Modules', 4, 34),
    E('maint', 'Maintenance', 4, 36, { find: ['Relay', 'Debian\u2019s updates'] }),
    E('m/net', 'Network', 1, 20), E('m/fw', 'Firewall', 1, 30, { find: ['Port forwards', 'Rules'] }),
    E('m/local', 'DNS & DHCP', 1, 40), E('m/wifi', 'Wi-Fi', 1, 45), E('m/vpn', 'VPN', 1, 60),
    E('m/nas', 'NAS', 2, 10, { find: ['Stand-by'] }), E('m/apps', 'Self-hosted', 3, 80), E('m/sys', 'Status', 4, 10),
    E('m/new', 'Something new', 1, 99), E('later', 'A core page added later', 4, 50),
  ];
  /* The page's own modules: a router (the menu's functions are given
   * another machine's below, and must not fall back on these). */
  {
    const was = globalThis.fetch;
    globalThis.fetch = async () => { const body = { modules: [{ id: 'router', enabled: true }] }; return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => JSON.stringify(body) }; };
    await app.refreshModules();
    globalThis.fetch = was;
  }
  const routerTop = app.menuIds([{ id: 'router', enabled: true }, { id: 'nas', enabled: false }]);
  const groups = app.settingsGroups(entries, routerTop);
  const shape = groups.map((g) => (g.name || '-') + ':' + g.items.map((i) => i.label).join(','));
  const want = [
    '-:Maintenance',
    'Network:Firewall,DNS & DHCP,Wi-Fi,VPN,Something new',
    'This machine:Status,NAS,Self-hosted',
    'People:Household,Accounts,Other panels',
    '-:Modules',
    '-:A core page added later',
  ];
  if (shape.join(' | ') !== want.join(' | ')) problems.push('the Settings list: ' + shape.join(' | '));
  const listed = groups.flatMap((g) => g.items.map((i) => i.id));
  for (const e of entries) {
    const inMenu = ['home', 'm/net', 'activity'].includes(e.id);
    const n = listed.filter((x) => x === e.id).length;
    if (inMenu ? n !== 0 : n !== 1) problems.push(`${e.id} is in Settings ${n} times`);
  }
  for (const [view, under] of [['m/fw', 'settings'], ['maint', 'settings'], ['logs', 'activity'], ['audit/12', 'activity'],
    ['m/net', 'm/net'], ['home', 'home'], ['settings', 'settings'], ['about', '']]) {
    const got = app.menuOf(view, entries, routerTop);
    if (got !== under) problems.push(`${view} is under "${got}", not "${under}"`);
  }
  /* What the machine is decides the menu (1.167.0, decision 287): a NAS's
   * own entry, Self-hosted's, Network in Settings where it is no router. */
  const M = (...on) => ['router', 'nas', 'apps'].map((id) => ({ id, enabled: on.includes(id) }));
  for (const [mods, want] of [[M('router'), 'home m/net activity settings'], [M('nas'), 'home m/nas activity settings'],
    [M('nas', 'apps'), 'home m/nas m/apps activity settings'], [M('router', 'nas', 'apps'), 'home m/net m/nas m/apps activity settings'],
    [M(), 'home activity settings'], [[{ id: 'nas' }], 'home m/nas activity settings'], [undefined, 'home activity settings']]) {
    if (app.menuIds(mods).join(' ') !== want) problems.push('the menu of ' + JSON.stringify(mods) + ': ' + app.menuIds(mods).join(' '));
  }
  const nasTop = app.menuIds(M('nas'));
  const nasShape = app.settingsGroups(entries, nasTop).map((g) => (g.name || '-') + ':' + g.items.map((i) => i.label).join(',')).join(' | ');
  if (nasShape !== '-:Maintenance | Network:Network,Firewall,DNS & DHCP,Wi-Fi,VPN,Something new | This machine:Status,Self-hosted | People:Household,Accounts,Other panels | -:Modules | -:A core page added later') {
    problems.push('the Settings list on a NAS: ' + nasShape);
  }
  for (const [view, under] of [['m/nas', 'm/nas'], ['m/net', 'settings'], ['m/apps', 'settings']]) {
    if (app.menuOf(view, entries, nasTop) !== under) problems.push(`on a NAS, ${view} is under "${app.menuOf(view, entries, nasTop)}"`);
  }

  const top = [entries[0], entries[7], entries[3], { id: 'settings', label: 'Settings', hint: '', find: [] }];
  const items = app.findIndex(top, groups, [{ name: 'Mila', href: '#household', where: 'Household' }]);
  for (const [typed, label, href] of [['port', 'Port forwards', '#m/fw'], ['PAUSE', 'Pause', '#household'],
    ['relay', 'Relay', '#maint'], ['debian\'s', 'Debian\u2019s updates', '#maint'], ['fire', 'Firewall', '#m/fw'],
    ['mila', 'Mila', '#household'], ['dhcp', 'DNS & DHCP', '#m/local'], ['other', 'Other panels', '#panels'],
    // The start of a name before a word inside one; a page before what is on one, as close.
    ['pa', 'Pair a panel', '#panels'], ['sta', 'Status', '#m/sys']]) {
    const first = app.findMatches(items, typed)[0];
    if (!first || first.label !== label || first.href !== href) {
      problems.push(`"${typed}" finds ${first ? first.label + ' ' + first.href : 'nothing'}, not ${label}`);
    }
  }
  if (app.findMatches(items, '   ').length) problems.push('nothing typed finds something');
  if (app.findMatches(items, 'zzzz').length) problems.push('"zzzz" finds something');
  if (app.findMatches(items, 'a').length > 8) problems.push('more than eight shown');

  // Driven: typed, chosen with the keyboard, opened.
  const saved = globalThis.fetch;
  globalThis.fetch = async (path) => {
    const body = String(path) === '/api/people' ? { people: [{ id: 1, name: 'Daan' }] }
      : String(path) === '/api/modules' ? { modules: [{ id: 'fw', name: 'Firewall', summary: 'rules', enabled: true, available: true, ui: 'index.js', nav: { section: 'network', order: 30, find: ['Port forwards'] } },
        // DNS and DHCP: two pages (1.158.0; the old menu's one went at 1.176.0).
        { id: 'dns', name: 'DNS', summary: 'names', enabled: true, available: true, ui: 'index.js', nav: { section: 'network', order: 40 } },
        { id: 'dhcp', name: 'DHCP', summary: 'addresses', enabled: true, available: true, ui: 'index.js', nav: { section: 'network', order: 50 } }] }
        : {};
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  try {
    await app.refreshModules();
    let went = null;
    const f = app.openFind({ go: (v) => { went = v; } });
    await new Promise((r) => setTimeout(r, 20));
    f.input.value = 'daan';
    f.paint();
    const rows = (f.list.children || []).map((n) => walkText(n));
    if (!rows.length || !/^Daan/.test(rows[0])) problems.push('a person isn’t found: ' + rows.join(' / '));
    f.input.value = 'port';
    f.paint();
    for (const fn of (f.input._on.keydown || [])) fn({ key: 'Enter', preventDefault() {} });
    if (went !== 'm/fw') problems.push('Enter on "port" opened ' + went);
  } catch (err) {
    problems.push(err.stack);
  }

  // The rail: the search first, then the four.
  const rail = document.querySelector('.rail');
  const railHrefs = () => walkNodes(rail).map((n) => n.attrs && n.attrs.href).filter(Boolean);
  if (railHrefs().join(' ') !== '#home #activity #settings') problems.push('the new rail: ' + railHrefs().join(' '));
  const firstInRail = (rail.children || [])[0];
  if (!firstInRail || firstInRail.tagName !== 'button' || !/Search/.test(walkText(firstInRail))) problems.push('the rail doesn’t lead with the search');

  // A page under Settings leads with the way back to it; Home does not.
  const render = async (hash) => {
    globalThis.location.hash = hash;
    try { window.listeners.hashchange(); } catch { /* the shell's render */ }
    await new Promise((r) => setTimeout(r, 30));
    return document.querySelector('.main');
  };
  const leads = (main) => { const f = (main.children || [])[0]; return !!f && /\bbackto\b/.test(String(f.className || '')); };
  if (!leads(await render('#m/fw'))) problems.push('the Firewall doesn’t lead with the way back to Settings');
  // Beside it on a wide screen, the Settings list, the page marked; not beside Settings itself.
  const sub = document.querySelector('.subrail');
  if (sub.hidden || !walkNodes(sub).some((n) => n.attrs && n.attrs.href === '#m/fw' && /\bon\b/.test(String(n.className || '')))) {
    problems.push('the Firewall has no Settings list beside it, marked');
  }
  const subHrefs = () => walkNodes(sub).map((n) => n.attrs && n.attrs.href).filter(Boolean);
  if (!subHrefs().includes('#m/dns') || !subHrefs().includes('#m/dhcp') || subHrefs().includes('#m/local')) problems.push('DNS and DHCP in the new Settings list: ' + subHrefs().join(' '));
  if (!leads(await render('#m/dns'))) problems.push('the DNS page doesn’t lead with the way back to Settings');
  // Maintenance: the page as it is (1.160.0), and no way to the old one (it went at 1.176.0).
  const isNew = (main) => walkNodes(main).some((n) => /\bmtpage\b/.test(String(n.className || '')));
  const mt = await render('#maint');
  if (!isNew(mt)) problems.push('Maintenance isn’t the page as it is');
  if (oldWays(mt).length) problems.push('Maintenance offers the old page: ' + oldWays(mt));
  const mtOld = await render('#maint/old');
  if (oldWays(mtOld).length || walkNodes(mtOld).some((n) => /Show the new page/.test(n.textContent || ''))) problems.push('#maint/old still draws the old page');
  if (leads(await render('#home'))) problems.push('Home leads with a way back to Settings');
  if (leads(await render('#settings'))) problems.push('Settings leads with a way back to itself');
  if (!sub.hidden) problems.push('Settings has its own list beside it');

  // The old menu went at 1.176.0 (decision 326): nothing offers it, and one kept for this browser is not brought back.
  const kept = new Map([['panel.look.menu', 'old']]);
  globalThis.localStorage = { getItem: (k) => (kept.has(k) ? kept.get(k) : null), setItem: (k, v) => kept.set(k, String(v)), removeItem: (k) => kept.delete(k) };
  try {
    if (typeof app.useOldMenu !== 'undefined' || typeof app.oldMenu !== 'undefined') problems.push('the old menu can still be switched to');
    await render('#home');
    if (railHrefs().join(' ') !== '#home #activity #settings' || railHrefs().includes('#maint')) problems.push('the rail with an old menu kept: ' + railHrefs().join(' '));
    if (document.querySelector('.top .findtop').hidden) problems.push('the phone\u2019s search hidden');
    if (oldWays(document.body).length) problems.push('a way to an old page: ' + oldWays(document.body));
  } finally {
    delete globalThis.localStorage;
    await render('#about');
    globalThis.fetch = saved;
  }

  if (problems.length) {
    console.error('  FAIL the menu of four: ' + problems.join('; '));
    failed++;
  } else {
    console.log('  ok   the menu of four: Settings holds the rest, grouped, none lost; search finds pages, settings and people; no old menu');
  }
} catch (err) {
  console.error(`  FAIL the menu of four can’t be driven: ${err.stack || err.message}`);
  failed++;
}


/* HOME, CALMER (1.155.0; decisions 252-262): the sentence, four tiles,
 * what is worth a look and today -- from the cards Home had, which are
 * gone from it; the old Home went at 1.176.0, and no way to it is left. */
try {
  const app = await import('../web/app.js');
  app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: '1.155.0', uptime: 1, dev: false } });
  const problems = [];
  const walkNodes = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const textOf = (n) => walkNodes(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).join(' ');
  const clsOf = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const now = new Date();
  const at = (h, m) => { const d = new Date(now); d.setHours(h, m, 0, 0); return d.toISOString(); };
  const catalog = [
    { key: 'net/internet', title: 'Internet', link: 'm/net' }, { key: 'net/traffic', title: 'Traffic', link: 'm/net' },
    { key: 'core/clients', title: 'Clients', link: 'm/net' }, { key: 'core/activity', title: 'Activity', link: 'recent' },
    { key: 'nas/disks', title: 'Disks', link: 'm/nas' }, { key: 'dns/dns', title: 'DNS', link: 'm/dns' },
    { key: 'peer:0123456789abcdef/disks', title: 'Disks', panel: 'office', link: 'panels' },
    { key: 'peer:0123456789abcdef/panel', title: 'office', panel: 'office', link: 'panels' },
  ];
  const cardsOk = {
    'net/internet': { type: 'status', level: 'good', status: { text: 'Reaching 1.1.1.1' } },
    'net/traffic': { type: 'chart', level: 'good', chart: { unit: 'bps', default: 'eth0', values: { eth0: [2250000, 140000] } } },
    'core/clients': { type: 'gauge', level: 'good', gauge: { ring: { pct: 40, center: '5', label: 'online' }, figures: [{ label: 'Known devices', value: '23' }] } },
    'nas/disks': { type: 'status', level: 'good', status: { text: 'ok' } },
    'dns/dns': { type: 'number', level: 'good', number: { figures: [{ label: 'Queries', value: '12,400' }] } },
    'peer:0123456789abcdef/disks': { type: 'status', level: 'bad', msg: 'its disk is full' },
    'peer:0123456789abcdef/panel': { type: 'status', level: 'good' },
    'core/activity': { type: 'list', level: 'good', list: { rows: [
      { name: 'Anna came home', detail: 'her iPhone joined', when: at(17, 42), link: 'household' },
      { name: 'Cable out on eth1', when: at(0, 5), level: 'warn' },
      { name: 'Long ago', when: new Date(now - 3 * 86400000).toISOString() }] } },
  };
  const latest = new Map(Object.entries(cardsOk));

  /* Worth a look: a problem card, none of another panel's (its card on
   * Home says them, 1.232.0); a version ready; Debian's restart. */
  let looks = app.homeLooks(catalog, latest, null, null);
  if (looks.length) problems.push('worth a look while all is well: ' + JSON.stringify(looks));
  latest.set('nas/disks', { type: 'status', level: 'bad', msg: 'a disk is nearly full' });
  latest.set('peer:0123456789abcdef/panel', { type: 'status', level: 'bad', msg: 'office has a problem' });
  looks = app.homeLooks(catalog, latest, { staged: { version: '1.156.0' }, panels: { staged_from: 'office' } }, { restart: { needed: true } });
  const said = looks.map((x) => x.text + ' > ' + x.href).join(' | ');
  if (said !== 'A disk is nearly full > #m/nas | Version 1.156.0 is ready to install > #maint | Debian\u2019s updates need a restart to finish > #maint') {
    problems.push('worth a look: ' + said);
  }
  if (app.homeLooks(catalog, latest, { staged: { version: '1.156.0' }, pending: true, panels: { staged_from: 'office' } }, null).some((x) => x.key === 'upgrade')) {
    problems.push('a version is offered while another waits to be kept');
  }

  // The sentence: counted, the internet, who is home with you first; Checking before anything is known.
  let st = app.homeSentence(looks, latest, catalog, [{ name: 'Anna' }, { name: 'Robin', you: true }]);
  if (st.title !== 'Three things need a look.' || st.line !== 'The internet is up. You and Anna are home.') problems.push('the sentence: ' + st.title + ' / ' + st.line);
  st = app.homeSentence([], new Map(Object.entries(cardsOk)), catalog, []);
  if (st.title !== 'Everything is fine.' || st.line !== 'The internet is up. Nobody is home.') problems.push('the calm sentence: ' + st.title + ' / ' + st.line);
  st = app.homeSentence([], new Map([['net/internet', { level: 'bad', msg: 'can’t reach 1.1.1.1' }]]), catalog, null);
  if (st.line !== 'The internet can’t be reached: can’t reach 1.1.1.1.') problems.push('the internet down: ' + st.line);
  if (app.homeSentence([], new Map(), catalog, null).title !== 'Checking\u2026') problems.push('nothing known isn’t "Checking"');
  if (app.homeSentence([{ text: 'x' }], new Map(), catalog, null).title !== 'One thing needs a look.') problems.push('one thing isn’t "One thing"');

  // The tiles.
  const lists = [{ enabled: true, names: 132000 }, { enabled: true, names: 52000 }, { enabled: false, names: 9000 }];
  let tiles = app.homeTiles(new Map(Object.entries(cardsOk)), lists, '1.155.0', { version: '1.155.0' });
  const tl = tiles.map((t) => [t.label, t.big, t.unit, t.cap, t.href].join('/')).join(' | ');
  if (tl !== 'Internet/18/Mb/s/down now \u00b7 1.1Mb/s up/#m/net | Devices/5/online/23 known/#m/net | Blocking/On//184,000 ad and tracker sites/#m/dns | This panel/1.155//up to date/#maint') {
    problems.push('the tiles: ' + tl);
  }
  tiles = app.homeTiles(new Map(Object.entries(cardsOk)), [{ enabled: false, names: 9 }], '1.155.0', { staged: { version: '1.156.0' } });
  const ans = tiles.find((t) => t.key === 'blocking');
  if (!ans || ans.label !== 'Answered' || ans.big !== '12,400') problems.push('blocking off isn’t Answered: ' + JSON.stringify(ans));
  const pan = tiles.find((t) => t.key === 'panel');
  if (!pan || !pan.amber || pan.cap !== '1.156.0 is ready') problems.push('a version ready isn’t on the tile: ' + JSON.stringify(pan));
  if (app.homeTiles(new Map(), null, '', null).length) problems.push('tiles with nothing to say');
  const down = app.homeTiles(new Map([['net/internet', { level: 'bad', msg: 'can’t reach 1.1.1.1' }]]), null, '', null)[0];
  if (!down || !down.amber || down.cap !== 'can’t reach 1.1.1.1') problems.push('the internet down on its tile: ' + JSON.stringify(down));

  /* What the machine is decides the tiles and the line (1.167.0,
   * decisions 285, 286, 288). */
  const TB = 1024 ** 4;
  const machine = new Map(Object.entries({
    ...cardsOk,
    'nas/disks': { type: 'status', level: 'good', facts: { free: 1.2 * TB, bytes: 2 * TB, disks: 1, mirrors: 1 } },
    'nas/shares': { type: 'list', level: 'good', facts: { shares: 4, people: 2 },
      list: { rows: [{ name: 'anna', detail: 'on 192.168.1.5' }, { name: 'anna', detail: 'on 192.168.1.9' }, { name: 'ben', detail: 'x' }] } },
    'apps/apps': { type: 'status', level: 'good', facts: { installed: 3, running: 2, stopped: 1, updates: 1 } },
    'sys/status': { type: 'number', level: 'good', facts: { cpu_pct: 12.4, mem_pct: 41.6, root_free: 20 * 1024 ** 3, root_bytes: 30 * 1024 ** 3 } },
  }));
  const shown = (kinds, m = machine) => app.homeTiles(m, lists, '1.167.0', { version: '1.167.0' }, kinds)
    .map((x) => [x.label, x.big, x.unit, x.cap, x.href].join('/') + (x.amber ? '!' : '')).join(' | ');
  const P = 'This panel/1.167//up to date/#maint';
  for (const [kinds, want] of [
    [['nas'], 'Storage/1.2/TB free/of 2 TB/#m/nas | Disks/Mirrored//all well/#m/nas | Shares/4/shares/2 people using them now/#m/nas | ' + P],
    [['router', 'nas'], 'Internet/18/Mb/s/down now \u00b7 1.1Mb/s up/#m/net | Devices/5/online/23 known/#m/net | Storage/1.2/TB free/of 2 TB/#m/nas | ' + P],
    [['nas', 'apps'], 'Storage/1.2/TB free/of 2 TB/#m/nas | Disks/Mirrored//all well/#m/nas | Apps/2/running/1 stopped \u00b7 1 with an update/#m/apps | ' + P],
    [['apps'], 'Apps/2/running/1 stopped \u00b7 1 with an update/#m/apps | Storage/1.2/TB free/of 2 TB/#m/nas | Memory/42/% used/processor 12% busy/#m/sys | ' + P],
    [['router', 'nas', 'apps'], 'Internet/18/Mb/s/down now \u00b7 1.1Mb/s up/#m/net | Storage/1.2/TB free/of 2 TB/#m/nas | Apps/2/running/1 stopped \u00b7 1 with an update/#m/apps | ' + P],
  ]) {
    if (shown(kinds) !== want) problems.push(kinds.join('+') + ' tiles: ' + shown(kinds));
  }
  // No NAS: the system disk; just a machine: memory and storage.
  const bare = new Map([...machine].filter(([k]) => !k.startsWith('nas/')));
  if (shown(['apps'], bare) !== 'Apps/2/running/1 stopped \u00b7 1 with an update/#m/apps | Storage/20/GB free/of 30 GB \u00b7 the system disk/#m/sys | Memory/42/% used/processor 12% busy/#m/sys | ' + P) {
    problems.push('apps without a NAS: ' + shown(['apps'], bare));
  }
  if (shown(['machine'], bare) !== 'Memory/42/% used/processor 12% busy/#m/sys | Storage/20/GB free/of 30 GB \u00b7 the system disk/#m/sys | ' + P) {
    problems.push('just a machine: ' + shown(['machine'], bare));
  }
  // What wants a look, amber; nothing yet, said so.
  const worse = new Map([...machine,
    ['nas/disks', { type: 'status', level: 'bad', msg: 'a disk of the mirror films is missing', facts: { free: 0.05 * TB, bytes: 2 * TB, disks: 2, mirrors: 1 } }],
    ['nas/shares', { type: 'list', level: 'good', facts: { shares: 1, people: 1 }, list: { rows: [{ name: 'anna' }] } }],
    ['apps/apps', { type: 'status', level: 'warn', msg: 'Jellyfin isn’t answering', facts: { installed: 2, running: 1, failing: 1, updates: 2 } }],
    ['sys/status', { type: 'number', level: 'good', facts: { mem_pct: 93, root_free: 1, root_bytes: 30 } }]]);
  if (shown(['nas']) === shown(['nas'], worse) || shown(['nas'], worse) !== 'Storage/51/GB free/of 2 TB/#m/nas! | Disks/2/disks/a disk of the mirror films is missing/#m/nas! | Shares/1/share/1 person using them now/#m/nas | ' + P) {
    problems.push('a NAS with problems: ' + shown(['nas'], worse));
  }
  if (shown(['apps'], new Map([...worse].filter(([k]) => !k.startsWith('nas/')))) !== 'Apps/1/running/Jellyfin isn’t answering/#m/apps! | Storage/1/B free/of 30 B \u00b7 the system disk/#m/sys! | Memory/93/% used//#m/sys! | ' + P) {
    problems.push('apps with problems: ' + shown(['apps'], new Map([...worse].filter(([k]) => !k.startsWith('nas/')))));
  }
  const fresh = new Map([['nas/disks', { level: 'good', facts: { disks: 0 } }], ['nas/shares', { facts: { shares: 0, people: 0 } }],
    ['apps/apps', { level: 'good', facts: { installed: 0 } }]]);
  if (shown(['nas', 'apps'], fresh) !== 'Storage/\u2013//no disk in use yet/#m/nas | Shares/0/shares/none yet/#m/nas | Apps/0/running/none installed yet/#m/apps | ' + P) {
    problems.push('nothing set up yet: ' + shown(['nas', 'apps'], fresh));
  }
  // Figures missing: a NAS not reporting, a system with no root disk or memory said.
  const odd = new Map([['nas/disks', { level: 'warn', msg: 'the disks aren’t reporting' }],
    ['apps/apps', { level: 'good', facts: { installed: 2, running: 2, updates: 2 } }],
    ['sys/status', { level: 'good', facts: { cpu_pct: 3, mem_pct: 20 } }]]);
  if (shown(['nas', 'apps'], odd) !== 'Storage/\u2013//the disks aren’t reporting/#m/nas! | Apps/2/running/2 with updates/#m/apps | Memory/20/% used/processor 3% busy/#m/sys | ' + P) {
    problems.push('figures missing: ' + shown(['nas', 'apps'], odd));
  }
  if (shown(['machine'], new Map([['sys/status', { facts: { root_free: 5, root_bytes: 10 } }]])) !== 'Storage/5/B free/of 10 B \u00b7 the system disk/#m/sys | ' + P
    || shown(['machine'], new Map([['sys/status', { facts: { mem_pct: 5 } }]])) !== 'Memory/5/% used//#m/sys | ' + P) {
    problems.push('a machine half reporting');
  }
  const warned = new Map([...machine, ['nas/disks', { level: 'warn', msg: 'films is nearly full', facts: { free: TB, bytes: 2 * TB, disks: 1, mirrors: 0 } }]]);
  if (!/Disks\/1\/disk\/films is nearly full\/#m\/nas!/.test(shown(['nas'], warned))) problems.push('a warning on the disks: ' + shown(['nas'], warned));
  if (app.machineKinds([{ id: 'router', enabled: false }, { id: 'nas', enabled: true }, { id: 'apps' }]).join() !== 'nas,apps'
    || app.machineKinds([]).join() !== 'machine' || app.machineKinds(null).join() !== 'machine') problems.push('machineKinds');
  if (app.sizeParts(512).join(' ') !== '512 B' || app.sizeParts(1536).join(' ') !== '1.5 KB' || app.sizeParts(15 * 1024 ** 3).join(' ') !== '15 GB'
    || app.sizeParts(undefined).join(' ') !== '0 B') problems.push('sizeParts');
  const said2 = (kinds, m = machine) => app.homeSentence([], m, catalog, null, kinds).line;
  if (said2(['nas']) !== 'The disks are well, 1.2 TB free. anna and ben are using the shares.') problems.push('a NAS says: ' + said2(['nas']));
  const one = new Map([...machine, ['nas/disks', { level: 'good', facts: { free: TB, bytes: 2 * TB, disks: 1, mirrors: 0 } }],
    ['nas/shares', { list: { rows: [{ name: 'anna' }] } }]]);
  if (said2(['nas'], one) !== 'The disk is well, 1 TB free. anna is using the shares.') problems.push('one disk says: ' + said2(['nas'], one));
  if (said2(['nas'], worse) !== 'anna is using the shares.') problems.push('a NAS with a problem says: ' + said2(['nas'], worse));
  if (said2(['apps', 'nas']) !== 'Two apps are running.' || said2(['apps'], worse) !== '') problems.push('apps say: ' + said2(['apps']) + ' / ' + said2(['apps'], worse));
  if (said2(['router', 'nas']) !== 'The internet is up.' || said2(['machine']) !== '') problems.push('a router with a NAS says: ' + said2(['router', 'nas']));

  // Today: today's only, with its time and page.
  const t = app.homeToday(cardsOk['core/activity'], now);
  if (t.map((x) => x.at + ' ' + x.text + ' ' + x.href + ' ' + x.level).join(' | ') !== '17:42 Anna came home #household  | 00:05 Cable out on eth1  warn') {
    problems.push('today: ' + JSON.stringify(t));
  }
  for (const [h, w] of [[3, 'night'], [5, 'night'], [6, 'morning'], [11, 'morning'], [12, 'afternoon'], [17, 'afternoon'], [18, 'evening'], [23, 'evening']]) {
    const d = new Date(2026, 9, 8, h);
    if (app.partOfDay(d) !== 'Thursday ' + w) problems.push(h + 'h is ' + app.partOfDay(d));
  }

  // Driven: the page, from the snapshot.
  const saved = globalThis.fetch;
  globalThis.fetch = async (path) => {
    const p = String(path);
    const body = p === '/api/home' ? { catalog, cards: cardsOk, channels: [] }
      : p === '/api/blocklists' ? { lists }
        : p === '/api/people' ? { people: [{ id: 1, name: 'Anna' }] }
          : p === '/api/household' ? { people: [{ id: 1, name: 'Anna', devices: [{}] }] }
            : p === '/api/upgrade' ? { version: '1.155.0' } : p === '/api/os' ? { restart: { needed: false } }
              : p === '/api/modules' ? { modules: [{ id: 'router', enabled: true }, { id: 'nas', enabled: true }] } : {};
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  try {
    await app.refreshModules();
    const main = el('div', {});
    await app.homeNowView(main);
    const txt = textOf(main);
    if (!/Everything is fine\./.test(txt) || !/The internet is up\. Anna is home\./.test(txt)) problems.push('the page says: ' + txt.slice(0, 200));
    const tilesNode = walkNodes(main).find((n) => clsOf(n) === 'hntiles');
    if (!tilesNode || tilesNode.children.length !== 4) problems.push('the page has ' + (tilesNode ? tilesNode.children.length : 0) + ' tiles');
    const looksNode = walkNodes(main).find((n) => clsOf(n) === 'hnlooks');
    if (!looksNode || !looksNode.hidden) problems.push('Worth a look is shown with nothing in it');
    if (walkNodes(main).some((n) => /\bcard\b/.test(clsOf(n)) || n.textContent === 'Edit')) problems.push('the cards or Edit are still on Home');
    // Today: each moment opens what it is about, All activity beside it (1.120.0's Show all).
    const moments = walkNodes(main).filter((n) => /\bhnmoment\b/.test(clsOf(n)));
    if (moments.map((n) => n.tagName + (n.attrs.href ? ' ' + n.attrs.href : '')).join(', ') !== 'a #household, div'
      || !walkNodes(main).some((n) => n.tagName === 'a' && n.attrs.href === '#recent' && n.textContent === 'All activity')) {
      problems.push('Today\u2019s lines: ' + moments.map((n) => n.tagName + ' ' + clsOf(n) + ' ' + (n.attrs.href || '')).join(', '));
    }
    if (oldWays(main).length) problems.push('a way to the old Home, which went at 1.176.0: ' + oldWays(main));
  } finally {
    globalThis.fetch = saved;
  }

  // A house with no people set up is not "Nobody is home".
  globalThis.fetch = async (path) => {
    const p = String(path);
    const body = p === '/api/home' ? { catalog, cards: cardsOk, channels: [] } : p === '/api/people' ? { people: [] }
      : p === '/api/household' ? { people: [] } : {};
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  try {
    const main = el('div', {});
    await app.homeNowView(main);
    if (/home\./.test(textOf(main))) problems.push('a house with nobody set up says who is home: ' + textOf(main).slice(0, 120));
  } finally {
    globalThis.fetch = saved;
  }

  /* A NAS, driven: its modules read before the first paint, so its own
   * tiles and line from the start (1.167.0). */
  globalThis.fetch = async (path) => {
    const p = String(path);
    const body = p === '/api/home' ? { catalog: [{ key: 'nas/disks' }, { key: 'nas/shares' }], cards: Object.fromEntries([...machine].filter(([k]) => k.startsWith('nas/'))), channels: [] }
      : p === '/api/modules' ? { modules: [{ id: 'router', enabled: false }, { id: 'nas', enabled: true }] } : {};
    if (p === '/api/modules') await new Promise((r) => setTimeout(r, 30));
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  try {
    // The list asked for and not yet come: Home waits for it before its first paint.
    app.refreshModules();
    const main = el('div', {});
    await app.homeNowView(main);
    const txt = textOf(main);
    const tilesNode = walkNodes(main).find((n) => clsOf(n) === 'hntiles');
    // The label is an icon and its words (1.172.0): the words.
    const labels = tilesNode ? tilesNode.children.map((n) => n.children[0].children.map((c) => c.textContent).join('')).join(' ') : '';
    // Each tile in its hue (1.172.0, decision 307).
    const tileHues = tilesNode ? tilesNode.children.map((n) => (/\bk-([a-z]+)/.exec(clsOf(n)) || [])[1]).join(' ') : '';
    if (tileHues !== 'green purple pink orange') problems.push('the tiles\u2019 hues: ' + tileHues);
    if (!/The disks are well, 1\.2 TB free\. anna and ben are using the shares\./.test(txt) || labels !== 'Storage Disks Shares This panel') {
      problems.push('a NAS\u2019s Home: ' + labels + ' / ' + txt.slice(0, 160));
    }
  } finally {
    globalThis.fetch = saved;
  }

  // #home is Home; #home/old no longer draws the old one (it went at 1.176.0).
  const render = async (hash) => {
    globalThis.location.hash = hash;
    try { window.listeners.hashchange(); } catch { /* the shell's render */ }
    await new Promise((r) => setTimeout(r, 40));
    return document.querySelector('.main');
  };
  let m = await render('#home');
  if (!walkNodes(m).some((n) => clsOf(n) === 'hn')) problems.push('#home isn’t the new Home');
  m = await render('#home/old');
  if (walkNodes(m).some((n) => /\bdash2\b|\bhomecard\b|\bherocard\b/.test(clsOf(n))) || walkNodes(m).some((n) => /Show the new Home/.test(n.textContent || ''))) {
    problems.push('#home/old still draws the old Home');
  }
  await render('#about');

  if (problems.length) {
    console.error('  FAIL Home, calmer: ' + problems.join('; '));
    failed++;
  } else {
    console.log('  ok   Home, calmer: the sentence, four tiles, worth a look only when there is something, today; no old Home');
  }
} catch (err) {
  console.error(`  FAIL Home, calmer can’t be driven: ${err.stack || err.message}`);
  failed++;
}


/* HOME'S SHAPE BEFORE ITS FIGURES (1.175.0, the operator's ask): while
 * the cards are asked for, the sentence, four tiles, the traffic and today
 * as skeletons, and nothing said yet; then each replaced, or an honest
 * "could not be read". */
try {
  const app = await import('../web/app.js');
  app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: '1.175.0', uptime: 1, dev: false } });
  const problems = [];
  const walkNodes = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const clsOf = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const textOf = (n) => walkNodes(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).join(' ');
  const count = (root, c) => walkNodes(root).filter((n) => new RegExp('\\b' + c + '\\b').test(clsOf(n))).length;
  const tick = (ms = 30) => new Promise((r) => setTimeout(r, ms));
  let release = null;
  let failHome = false;
  const TB = 1024 ** 4;
  const saved = globalThis.fetch;
  globalThis.fetch = async (path) => {
    const p = String(path);
    let body = {};
    if (p === '/api/home') {
      await new Promise((r) => { release = r; });
      if (failHome) throw new Error('the machine didn’t answer');
      body = { catalog: [{ key: 'nas/disks' }], cards: { 'nas/disks': { type: 'status', level: 'good', facts: { free: TB, bytes: 2 * TB, disks: 1, mirrors: 0 } } }, channels: [] };
    }
    if (p === '/api/modules') body = { modules: [{ id: 'nas', enabled: true }] };
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  try {
    await app.refreshModules();
    for (const fails of [false, true]) {
      failHome = fails;
      const main = el('div', {});
      const done = app.homeNowView(main);
      await tick();
      const title = walkNodes(main).find((n) => /\bhntitle\b/.test(clsOf(n)));
      if (count(main, 'hnskel') !== 5 || count(main, 'skeleton') < 7 || !title || title.attrs['aria-busy'] !== 'true') {
        problems.push('no skeleton while the cards are asked for: ' + count(main, 'hnskel') + ' ' + count(main, 'skeleton'));
      }
      if (/fine|need/.test(textOf(main))) problems.push('a sentence before the cards came: ' + textOf(main).slice(0, 80));
      release();
      await done;
      await tick();
      if (count(main, 'hnskel') || count(main, 'skeleton') || (title.attrs && title.attrs['aria-busy'])) problems.push((fails ? 'failed: ' : '') + 'the skeleton stays: ' + count(main, 'skeleton'));
      if (!fails && !/The disk is well/.test(textOf(main))) problems.push('after the cards came: ' + textOf(main).slice(0, 120));
      if (fails && (!/Home couldn’t be read\./.test(textOf(main)) || !/the machine didn’t answer/.test(textOf(main)))) problems.push('a Home not read: ' + textOf(main).slice(0, 120));
      try { window.listeners.hashchange(); } catch { /* cleanup ran */ }
      await tick();
    }
  } finally {
    globalThis.fetch = saved;
  }
  if (problems.length) {
    console.error('  FAIL Home before its figures: ' + problems.join('; '));
    failed++;
  } else {
    console.log('  ok   Home before its figures: its shape as skeletons, nothing said; then the figures, or why there are none');
  }
} catch (err) {
  console.error(`  FAIL Home before its figures can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* THE TRAFFIC ON HOME (1.173.0; decisions 312-313): on every machine's
 * Home, after what is worth a look and before today, the figures and the
 * chart with its hover's dots; its port kept as the old Home's card kept it. */
try {
  const app = await import('../web/app.js');
  app.adopt({ user: { username: 'smoke', id: 1 }, grants: ['**'], csrf: 'stub', server: { version: '1.173.0', uptime: 1, dev: false } });
  const problems = [];
  const walkNodes = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const textOf = (n) => walkNodes(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).join(' ');
  const clsOf = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const find = (root, c) => walkNodes(root).find((n) => new RegExp('\\b' + c + '\\b').test(clsOf(n)));
  const tick = (ms = 30) => new Promise((r) => setTimeout(r, ms));
  const TB = 1024 ** 4;
  const traffic = { key: 'net/traffic', type: 'chart', title: 'Traffic', link: 'm/net' };
  const cards = {
    'nas/disks': { type: 'status', level: 'good', facts: { free: TB, bytes: 2 * TB, disks: 1, mirrors: 0 } },
    'apps/apps': { type: 'status', level: 'good', facts: { installed: 1, running: 1 } },
    'net/internet': { type: 'status', level: 'good' },
    'net/traffic': { type: 'chart', level: 'good', at: Math.floor(Date.now() / 1000),
      chart: { unit: 'bps', default: 'eth0', choices: ['eth0', 'eth1'], values: { eth0: [1000, 200], eth1: [5, 5] } } },
  };
  let mods = [];
  let catalog = [];
  let prefsBody = {};
  const put = [];
  const saved = globalThis.fetch;
  globalThis.fetch = async (path, init) => {
    const p = String(path);
    const method = (init && init.method) || 'GET';
    let body = {};
    if (p === '/api/home') body = { catalog, cards, channels: [] };
    if (p === '/api/modules') body = { modules: mods };
    if (p === '/api/prefs/core' && method === 'GET') body = { body: prefsBody };
    if (p === '/api/prefs/core' && method === 'PUT') { put.push(JSON.parse(init.body)); body = { ok: true }; }
    if (p.startsWith('/api/net-history')) body = { samples: [], recent: [] };
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  const leave = async () => { try { window.listeners.hashchange(); } catch { /* cleanup ran */ } await tick(); };
  try {
    for (const [kind, on] of [['a NAS', ['nas']], ['a box of apps', ['apps']], ['a router', ['router']], ['all three', ['router', 'nas', 'apps']]]) {
      mods = ['router', 'nas', 'apps'].map((id) => ({ id, enabled: on.includes(id) }));
      catalog = [{ key: 'nas/disks' }, { key: 'apps/apps' }, { key: 'net/internet' }, traffic];
      await app.refreshModules();
      const main = el('div', {});
      await app.homeNowView(main);
      await tick();
      const box = find(main, 'hntrafficbox');
      const sec = box && find(box, 'hntraffic');
      const page = find(main, 'hn');
      const order = page ? page.children.map((n) => clsOf(n).split(' ')[0]) : [];
      if (!box || box.hidden || !sec) { problems.push(kind + ' has no traffic on Home'); await leave(); continue; }
      // Other panels right under the tiles (1.232.0; after Today from 1.202.0).
      if (order.join(' ') !== 'hnhead hntiles hnothers hnlooks hntrafficbox hntoday') {
        problems.push(kind + ': the traffic isn’t between worth a look and today: ' + order.join(' '));
      }
      const head = find(sec, 'hnhead3');
      if (!head || textOf(head).trim() !== 'Traffic' || !/\bk-blue\b/.test(clsOf(head))) problems.push(kind + ': the heading: ' + (head && textOf(head)));
      const t = textOf(sec);
      if (!/Download/.test(t) || !/Upload/.test(t) || !/eth0 \u00b7 last 60 seconds/.test(t)) problems.push(kind + ': the card says ' + t);
      // The hover's dots, always (1.176.0: dashboardChart's dots option went with the old Home's chart), and no second readout.
      const plot = find(sec, 'tplot');
      const dots = plot ? plot.children.filter((n) => /\btdot\b/.test(clsOf(n))).map((n) => clsOf(n)).join(',') : '';
      if (dots !== 'tdot down,tdot up' || !find(plot, 'tdotlabel')) problems.push(kind + ': the chart has no dots: ' + dots);
      if (walkNodes(sec).some((n) => n.textContent === 'WAN throughput')) problems.push(kind + ': the old chart\u2019s readout on Home');
      if (walkNodes(sec).some((n) => /\bhomecard\b/.test(clsOf(n)))) problems.push(kind + ': the old card on the new Home');
      await leave();
    }

    // No chart among the cards (no Network module): nothing in its place.
    catalog = [{ key: 'nas/disks' }];
    mods = [{ id: 'nas', enabled: true }];
    await app.refreshModules();
    let main = el('div', {});
    await app.homeNowView(main);
    await tick();
    const box = find(main, 'hntrafficbox');
    if (!box || !box.hidden || find(main, 'hntraffic')) problems.push('the traffic is shown with no chart to show');
    await leave();

    // The port: the old Home's kept choice for its card wins; Keep writes both.
    catalog = [{ key: 'nas/disks' }, traffic];
    prefsBody = { traffic_interface: 'eth0', home: { edited: true, cards: [{ key: 'net/traffic', option: 'eth1' }, { key: 'nas/disks' }] } };
    main = el('div', {});
    await app.homeNowView(main);
    await tick();
    const pick = walkNodes(main).find((n) => n.tagName === 'select' && /ifacepick/.test(clsOf(n)));
    const keep = walkNodes(main).find((n) => n.tagName === 'button' && /ifacekeep/.test(clsOf(n)));
    if (!pick || pick.value !== 'eth1') problems.push('the kept port isn’t used: ' + (pick && pick.value));
    if (!keep || !keep.hidden) problems.push('Keep is offered for the kept port');
    pick.value = '';
    for (const fn of (pick._on && pick._on.change) || []) await fn({});
    if (keep.hidden) problems.push('Keep isn’t offered for a new pick');
    for (const fn of (keep._on && keep._on.click) || []) await fn({});
    await tick();
    const w = put[put.length - 1];
    if (!w || w.traffic_interface !== '' || !w.home || !w.home.edited || JSON.stringify(w.home.cards) !== JSON.stringify([{ key: 'net/traffic', option: '' }, { key: 'nas/disks' }])) {
      problems.push('Keep wrote ' + JSON.stringify(w));
    }
    if (!keep.hidden) problems.push('Keep stays after keeping');
    await leave();
    // The uplink kept for the card ('') beats the setting from before cards.
    prefsBody = { traffic_interface: 'eth1', home: { cards: [{ key: 'net/traffic', option: '' }] } };
    main = el('div', {});
    await app.homeNowView(main);
    await tick();
    const pick0 = walkNodes(main).find((n) => n.tagName === 'select' && /ifacepick/.test(clsOf(n)));
    if (pick0.value !== '') problems.push('a kept uplink is overridden by the old setting: ' + pick0.value);
    // The Network module switched off: the chart goes from Home with it.
    const seen = {};
    const add = document.addEventListener;
    document.addEventListener = (name, fn) => { seen[name] = fn; };
    main = el('div', {});
    await app.homeNowView(main);
    await tick();
    document.addEventListener = add;
    catalog = [{ key: 'nas/disks' }];
    seen.visibilitychange();
    await tick();
    if (!find(main, 'hntrafficbox').hidden || find(main, 'hntraffic')) problems.push('the chart stays after its module went');
    catalog = [{ key: 'nas/disks' }, traffic];
    seen.visibilitychange();
    await tick();
    if (find(main, 'hntrafficbox').hidden || !find(main, 'hntraffic')) problems.push('the chart doesn’t come back with its module');
    await leave();
    // Nothing kept before: the setting from before cards; Keep adds no cards.
    prefsBody = { traffic_interface: 'eth1' };
    put.length = 0;
    main = el('div', {});
    await app.homeNowView(main);
    await tick();
    const pick2 = walkNodes(main).find((n) => n.tagName === 'select' && /ifacepick/.test(clsOf(n)));
    if (pick2.value !== 'eth1') problems.push('the setting from before cards isn’t used: ' + pick2.value);
    pick2.value = 'eth0';
    for (const fn of (pick2._on && pick2._on.change) || []) await fn({});
    const keep2 = walkNodes(main).find((n) => n.tagName === 'button' && /ifacekeep/.test(clsOf(n)));
    for (const fn of (keep2._on && keep2._on.click) || []) await fn({});
    await tick();
    if (JSON.stringify(put) !== JSON.stringify([{ traffic_interface: 'eth0' }])) problems.push('Keep with nothing kept wrote ' + JSON.stringify(put));
    await leave();
  } finally {
    globalThis.fetch = saved;
    prefsBody = {};
  }
  if (problems.length) {
    console.error('  FAIL the traffic on Home: ' + problems.join('; '));
    failed++;
  } else {
    console.log('  ok   the traffic on Home: on a NAS, apps, a router and all three, between worth a look and today, its port kept');
  }
} catch (err) {
  console.error(`  FAIL the traffic on Home can’t be driven: ${err.stack || err.message}`);
  failed++;
}


/* WHAT IS HAPPENING (1.156.0; decisions 252-253, 265-268): the Network
 * page's connections, grouped by what they are for, what is not
 * recognised first; every connection, searchable; a drawer that says what
 * the guess rests on and names the far end for every device. */
try {
  const conns = await import('../modules/net-linux/ui/conns.js');
  const problems = [];
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const press = (n, ev = {}) => {
    if (typeof n.onclick === 'function') n.onclick(ev);
    for (const f of (n._on && n._on.click) || []) f(ev);
  };
  const text = (n) => walk(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join('|');
  const C = (o) => Object.assign({ dir: 'out', proto: 'tcp', counted: true, known: true, key: 'addr:' + o.far, basis: 'b' }, o);
  const data = { counting: true, starts: true, names: 'on', owners: { on: true, ranges: 10 },
    groups: [{ id: 'unknown', title: 'Not recognised' }, { id: 'video', title: 'Video' }, { id: 'browsing', title: 'Browsing and apps' }],
    connections: [
      C({ device: '10.0.0.72', device_name: 'TV', group: 'video', doing: 'Watching Netflix', name: 'a.nflxvideo.net', far: '45.57.1.1', far_port: 443, down: 1000, up: 10, rate_down: 700000, rate_up: 100 }),
      C({ device: '10.0.0.23', device_name: 'aidenpc', person: 'Robin', group: 'browsing', doing: 'Browsing github.com', name: 'api.github.com', far: '140.82.121.6', far_port: 443, down: 50, up: 5 }),
      C({ device: '10.0.0.23', device_name: 'aidenpc', person: 'Robin', group: 'browsing', doing: 'Browsing github.com', name: 'github.com', far: '140.82.121.4', far_port: 443, down: 60, up: 5 }),
      C({ device: '10.0.0.23', device_name: 'aidenpc', person: 'Robin', group: 'unknown', known: false, doing: 'Not recognised', service: 'a VPN', proto: 'udp', far: '185.199.108.10', far_port: 51820, owner: 'Datacamp', down: 9, up: 9, rate_down: 1000, rate_up: 10 }),
      C({ device: '10.0.0.9', device_name: 'laptop', group: 'browsing', doing: 'Browsing github.com', name: 'github.com', far: '140.82.121.4', far_port: 443, down: 1, up: 1 }),
    ] };

  // The rows: one per device and thing; busiest first; the far ends said briefly.
  const rows = conns.groupRows(data.connections);
  const said = rows.map((r) => r.deviceName + ':' + r.doing + ':' + r.conns.length + ':' + conns.sitesWords(r.sites)).join(' | ');
  if (said !== 'TV:Watching Netflix:1:a.nflxvideo.net | aidenpc:Not recognised:1:Datacamp | aidenpc:Browsing github.com:2:api.github.com and 1 more | laptop:Browsing github.com:1:github.com') {
    problems.push('the rows: ' + said);
  }
  // Far ends not recognised, each once (1.168.0): two lookups to one resolver are one.
  const R = (far, port, proto) => ({ far, far_port: port, proto });
  for (const [list, want] of [
    [[R('62.179.104.196', 53, 'udp'), R('62.179.104.196', 53, 'udp')], '62.179.104.196 \u00b7 UDP 53'],
    [[R('1.1.1.1', 53, 'udp'), R('1.1.1.1', 53, 'tcp'), R('1.1.1.1', 53, 'udp')], '1.1.1.1 \u00b7 UDP 53, 1.1.1.1 \u00b7 TCP 53'],
    [[R('a', 1, 'udp'), R('b', 1, 'udp'), R('c', 1, 'udp'), R('d', 1, 'udp'), R('a', 1, 'udp')], 'a \u00b7 UDP 1, b \u00b7 UDP 1 and 2 more'],
    [[R('a', 0, 'udp'), R('b', 0, 'udp'), R('c', 0, 'udp')], 'a, b and 1 more'],
    [[], ''],
  ]) {
    if (conns.farWords(list) !== want) problems.push('far ends: ' + conns.farWords(list));
  }
  for (const [typed, n] of [['aiden', 3], ['robin', 3], ['51820', 1], ['netflix', 1], ['datacamp', 1], ['', 5], ['nothing-like-it', 0]]) {
    const got = data.connections.filter((c) => conns.matches(c, typed)).length;
    if (got !== n) problems.push(`"${typed}" matches ${got}, not ${n}`);
  }

  // Driven.
  const posted = [];
  const drawers = [];
  const c = ctx(el('div', {}));
  c.core = async (path, opts) => {
    if (path === '/api/connections/name') { posted.push(opts.body); return { ok: true }; }
    return JSON.parse(JSON.stringify(data));
  };
  c.can = (p) => p === 'net.write';
  c.drawer = { open: (title, fill) => { const b = makeNode('div'); b.title = title; fill(b); drawers.push(b); }, close: () => {} };
  c.fmt.date = () => '8 Oct 2026';
  const v = conns.connectionsView(c);
  await v.refresh();
  const groups = walk(v.node).filter((n) => /\bcngroup\b/.test(cls(n)));
  const heads = groups.map((g) => text(g).split('|')[0]);
  if (heads.join(',') !== 'Not recognised,Video,Browsing and apps') problems.push('the groups: ' + heads.join(','));
  if (!/\bamber\b/.test(cls(groups[0] || {}))) problems.push('what isn’t recognised isn’t amber');
  // A row says how fast it is going now (the stub's rate is bits, as n * 8).
  const tvRow = walk(v.node).find((n) => /\bcnrow\b/.test(cls(n)) && /Watching Netflix/.test(text(n)));
  if (!tvRow || !/\u2193 5600000b\/s/.test(text(tvRow))) problems.push('the TV\u2019s rate: ' + (tvRow && text(tvRow)));
  if (!/^3 devices|^2 devices/.test(v.line.textContent) || !/1 thing isn’t recognised/.test(v.line.textContent)) problems.push('the line: ' + v.line.textContent);
  // The amber row's drawer: the guess, the facts, and naming it.
  const amberRow = walk(v.node).find((n) => /\bcnrow\b/.test(cls(n)) && /\bamber\b/.test(cls(n)));
  if (!amberRow) throw new Error('no amber row');
  // Not recognised, it says its far end and port, not its owner.
  if (!/185\.199\.108\.10 \u00b7 UDP 51820/.test(text(amberRow))) problems.push('the amber row\u2019s far end: ' + text(amberRow));
  press(amberRow);
  const d = drawers[drawers.length - 1];
  if (!d || d.title !== 'aidenpc to 185.199.108.10' || !/Our best guess: a VPN/.test(text(d)) || !/Datacamp/.test(text(d))) {
    problems.push('the drawer: ' + (d && d.title) + ' ' + (d && text(d)));
  }
  const input = walk(d).find((n) => n.tagName === 'input');
  const callIt = walk(d).find((n) => n.tagName === 'button' && n.textContent === 'Yes, call it this');
  input.value = 'Work VPN';
  press(callIt);
  await new Promise((r) => setTimeout(r, 10));
  if (JSON.stringify(posted) !== JSON.stringify([{ key: 'addr:185.199.108.10', name: 'Work VPN', kind: '', site: false }])) problems.push('named: ' + JSON.stringify(posted));
  // An address has no site to cover.
  if (walk(d).some((n) => /\bcnsitebox\b/.test(cls(n)))) problems.push('a whole site offered for an address');
  /* A name under a site (1.230.0): for the whole site, ticked; what it is,
   * a choice; the words say how it will show. */
  const one = C({ device: '10.0.0.23', device_name: 'aidenpc', group: 'browsing', doing: 'Browsing rustoria.uk', name: 'eu1.rustoria.uk', site: 'rustoria.uk',
    key: 'name:eu1.rustoria.uk', far: '51.89.1.1', far_port: 28015, proto: 'udp' });
  data.connections.push(one);
  data.groups.push({ id: 'games', title: 'Games' });
  await v.refresh();
  press(walk(v.node).find((n) => /\bcnrow\b/.test(cls(n)) && /Browsing rustoria\.uk/.test(text(n))));
  const sd = drawers[drawers.length - 1];
  const box = walk(sd).find((n) => /\bcnsitebox\b/.test(cls(n)));
  const game = walk(sd).find((n) => n.tagName === 'button' && n.textContent === 'A game');
  const sin = walk(sd).find((n) => n.tagName === 'input' && /\bcnnamein\b/.test(cls(n)));
  if (!box || !box.checked || !game) problems.push('the whole site and what it is: ' + text(sd));
  else {
    sin.value = 'Rustoria';
    (sin._on.input || []).forEach((f) => f({}));
    press(game);
    if (!/connections to rustoria\.uk then show as \u201cPlaying Rustoria\u201d, under Games\./.test(text(sd))) problems.push('the words: ' + text(sd));
    if (!/\bon\b/.test(cls(game))) problems.push('the game chip isn\u2019t on');
    press(walk(sd).find((n) => n.tagName === 'button' && n.textContent === 'Yes, call it this'));
    await new Promise((r) => setTimeout(r, 10));
    const last = JSON.stringify(posted[posted.length - 1]);
    if (last !== JSON.stringify({ key: 'name:eu1.rustoria.uk', name: 'Rustoria', kind: 'games', site: true })) problems.push('named for the site: ' + last);
  }
  // Named for the site already: renamed, it stays the site's; taken away, the site's goes.
  Object.assign(one, { given: 'Rustoria', given_key: 'site:rustoria.uk', given_kind: 'games', group: 'games', doing: 'Playing Rustoria' });
  await v.refresh();
  press(walk(v.node).find((n) => /\bcnrow\b/.test(cls(n)) && /Playing Rustoria/.test(text(n))));
  const nd = drawers[drawers.length - 1];
  press(walk(nd).find((n) => n.tagName === 'button' && n.textContent === 'Take the name away'));
  await new Promise((r) => setTimeout(r, 10));
  if (JSON.stringify(posted[posted.length - 1]) !== JSON.stringify({ key: 'site:rustoria.uk', name: '', kind: '', site: false })) problems.push('taken away: ' + JSON.stringify(posted[posted.length - 1]));
  data.connections.pop();
  data.groups.pop();
  await v.refresh();
  // A row of two opens the two.
  const two = walk(v.node).find((n) => /\bcnrow\b/.test(cls(n)) && /Browsing github\.com/.test(text(n)));
  press(two);
  if (walk(drawers[drawers.length - 1]).filter((n) => /\bcnlistrow\b/.test(cls(n))).length !== 2) problems.push('a row of two doesn’t list them');
  // Every connection, searched.
  const mode = walk(v.node).find((n) => /\bcnmode\b/.test(cls(n)));
  press(mode);
  const search = walk(v.node).find((n) => /\bcnsearch\b/.test(cls(n)));
  search.value = 'aiden';
  search._on.input.forEach((f) => f({}));
  const trs = walk(v.node).filter((n) => /\bcntr\b/.test(cls(n)) && !/\bcnth\b/.test(cls(n)));
  if (trs.length !== 3) problems.push('every connection, searched: ' + trs.length + ' rows');
  // Without the right to change the network: no naming.
  c.can = () => false;
  press(amberRow);
  if (walk(drawers[drawers.length - 1]).some((n) => n.tagName === 'input')) problems.push('naming offered without net.write');
  // What is missing is said.
  data.counting = false;
  data.names = 'packet socket: operation not permitted';
  await v.refresh();
  const note = walk(v.node).find((n) => /\bcnnote\b/.test(cls(n)));
  if (!note || note.hidden || !/isn’t counting/.test(note.textContent) || !/operation not permitted/.test(note.textContent)) problems.push('the note: ' + (note && note.textContent));
  v.stop();
  // A device on the VPN (1.186.0): opened by it, over the VPN.
  data.connections = [C({ dir: 'vpn', device: '10.0.1.12', device_name: 'Robin\u2019s phone', group: 'vpn', doing: 'Using the panel, over the VPN', far: '10.0.1.1', far_port: 443 })];
  data.groups.push({ id: 'vpn', title: 'VPN' });
  const v2 = conns.connectionsView(c);
  await v2.refresh();
  const vrow = walk(v2.node).find((n) => /\bcnrow\b/.test(cls(n)));
  press(vrow);
  if (!/Opened\|by Robin\u2019s phone, over the VPN/.test(text(drawers[drawers.length - 1]))) problems.push('the VPN\u2019s drawer: ' + text(drawers[drawers.length - 1]));
  v2.stop();
  /* The busiest only (1.188.0): when the module listed fewer than it counted, the line
   * says the devices and the speed of all of them, and that the list is the busiest. */
  data.all = { total: 23456, devices: 41, rate_down: 1000000 };
  const v3 = conns.connectionsView(c);
  await v3.refresh();
  if (!/^41 devices are on the internet now, \u2193 /.test(v3.line.textContent) || !/The busiest 1 of 23,456 connections are listed\./.test(v3.line.textContent)) {
    problems.push('the line, the busiest only: ' + v3.line.textContent);
  }
  v3.stop();
  if (problems.length) {
    console.error('  FAIL what is happening: ' + problems.join('; '));
    failed++;
  } else {
    console.log('  ok   what is happening: grouped, the unrecognised first in amber, every connection searchable, a drawer that names it');
  }
} catch (err) {
  console.error(`  FAIL what is happening can’t be driven: ${err.stack || err.message}`);
  failed++;
}


/* BLOCK IT FOR A DEVICE (1.157.0; decisions 266, 269-270): in a
 * connection's drawer, for whoever may change the network, on a router;
 * a danger button that blocks that device from that far end, then "Let it
 * through"; a row of several blocks each of its far ends; not for this
 * panel's own connections. And the Firewall page's rows listing them. */
try {
  const conns = await import('../modules/net-linux/ui/conns.js');
  const fwb = await import('../modules/fw-linux/ui/blocks.js');
  const problems = [];
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const press = (n, ev = {}) => {
    if (typeof n.onclick === 'function') n.onclick(ev);
    for (const f of (n._on && n._on.click) || []) f(ev);
  };
  const text = (n) => walk(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join('|');
  const tick = () => new Promise((r) => setTimeout(r, 10));
  const C = (o) => Object.assign({ dir: 'out', proto: 'tcp', counted: true, known: true, basis: 'b', group: 'video' }, o);
  const data = { counting: true, starts: true, names: 'on', can_block: true, groups: [{ id: 'video', title: 'Video' }],
    connections: [
      C({ device: '10.0.0.72', mac: 'aa:aa:aa:aa:aa:01', device_name: 'TV', doing: 'Watching YouTube', name: 'www.youtube.com', key: 'name:www.youtube.com', far: '142.250.74.110', far_port: 443 }),
      C({ device: '10.0.0.72', mac: 'aa:aa:aa:aa:aa:01', device_name: 'TV', doing: 'Watching YouTube', name: 'i.ytimg.com', key: 'name:i.ytimg.com', far: '142.250.74.120', far_port: 443 }),
      C({ device: '10.0.0.72', mac: 'aa:aa:aa:aa:aa:01', device_name: 'TV', doing: 'Watching YouTube', name: 'www.youtube.com', key: 'name:www.youtube.com', far: '142.250.74.111', far_port: 443 }),
      C({ device: '10.0.0.23', mac: 'aa:aa:aa:aa:aa:02', device_name: 'aidenpc', doing: 'Something', far: '9.9.9.9', key: 'addr:9.9.9.9', far_port: 443,
        about: 'A public DNS service.', block: 'Most devices fall back to panel.' }),
      C({ device: '', device_name: 'This panel', doing: 'Panel', far: '1.1.1.1', key: 'addr:1.1.1.1', far_port: 443 }),
    ] };
  const posted = [];
  const drawers = [];
  const c = ctx(el('div', {}));
  let refuse = '';
  c.core = async (path, opts) => {
    if (path === '/api/connections/block') {
      posted.push(opts.body);
      return refuse ? { ok: false, problem: refuse } : { ok: true };
    }
    return JSON.parse(JSON.stringify(data));
  };
  c.can = (p) => p === 'net.write';
  c.drawer = { open: (title, fill) => { const b = makeNode('div'); b.title = title; fill(b); drawers.push(b); }, close: () => {} };
  c.fmt.date = () => '9 Oct 2026';
  const v = conns.connectionsView(c);
  await v.refresh();
  const rowOf = (re) => walk(v.node).find((n) => /\bcnrow\b/.test(cls(n)) && re.test(text(n)));
  const last = () => drawers[drawers.length - 1];
  const button = (d, label) => walk(d).find((n) => n.tagName === 'button' && n.textContent === label);
  // One connection: the drawer offers it, a danger button.
  press(rowOf(/Something/));
  let d = last();
  let b = button(d, 'Block it for aidenpc');
  if (!b || !/\bdanger\b/.test(cls(b))) problems.push('one: no danger button: ' + text(d));
  if (!/Only aidenpc is blocked from this, until you let it through/.test(text(d))) problems.push('one: the words: ' + text(d));
  if (/same servers/.test(text(d))) problems.push('an address is warned about as a name');
  // What it is, and what blocking does (1.209.0).
  if (!/A public DNS service\./.test(text(d)) || !/If you block it: \|Most devices fall back to panel\./.test(text(d))) problems.push('one: what it is, what blocking does: ' + text(d));
  press(b);
  await tick();
  if (JSON.stringify(posted) !== JSON.stringify([{ mac: 'aa:aa:aa:aa:aa:02', key: 'addr:9.9.9.9', addr: '9.9.9.9' }])) problems.push('one: posted ' + JSON.stringify(posted));
  const back = button(d, 'Let it through');
  if (!back || /\bdanger\b/.test(cls(back)) || !/Blocked for aidenpc/.test(text(d))) problems.push('one: not "Let it through": ' + text(d));
  posted.length = 0;
  press(back);
  await tick();
  if (JSON.stringify(posted) !== JSON.stringify([{ mac: 'aa:aa:aa:aa:aa:02', key: 'addr:9.9.9.9', undo: true }])) problems.push('one: let through ' + JSON.stringify(posted));
  if (!button(d, 'Block it for aidenpc') || !/aidenpc is let through again/.test(text(d))) problems.push('one: after letting through: ' + text(d));
  // A row of two: both far ends, and the warning for a name.
  posted.length = 0;
  press(rowOf(/Watching YouTube/));
  d = last();
  if (!/Only TV is blocked from these 2/.test(text(d)) || !/same servers/.test(text(d))) problems.push('two: the words: ' + text(d));
  press(button(d, 'Block it for TV'));
  await tick();
  if (posted.map((p) => p.key).join(',') !== 'name:www.youtube.com,name:i.ytimg.com') problems.push('two: posted ' + JSON.stringify(posted));
  // Refused: said, the button back.
  refuse = 'only a router can block';
  posted.length = 0;
  press(rowOf(/Something/));
  d = last();
  press(button(d, 'Block it for aidenpc'));
  await tick();
  if (!/Not done: only a router can block/.test(text(d)) || button(d, 'Block it for aidenpc').disabled) problems.push('refused: ' + text(d));
  refuse = '';
  // An already blocked connection opens on "Let it through".
  data.connections[3].blocked = true;
  await v.refresh();
  press(rowOf(/Something/));
  if (!button(last(), 'Let it through')) problems.push('blocked: not said: ' + text(last()));
  // A row of which only some are blocked offers to block the rest, not to let through.
  data.connections[1].blocked = true;
  await v.refresh();
  press(rowOf(/Watching YouTube/));
  if (!button(last(), 'Block it for TV') || button(last(), 'Let it through')) problems.push('partly blocked: ' + text(last()));
  // Not for this panel; not without net.write; not where nothing is routed.
  press(rowOf(/Panel/));
  if (/Block it/.test(text(last()))) problems.push('offered for this panel');
  c.can = () => false;
  press(rowOf(/Something/));
  if (button(last(), 'Let it through') || /Block it/.test(text(last()))) problems.push('offered without net.write');
  c.can = (p) => p === 'net.write';
  data.can_block = false;
  await v.refresh();
  press(rowOf(/Something/));
  if (button(last(), 'Let it through') || /Block it/.test(text(last()))) problems.push('offered off a router');
  v.stop();

  // The Firewall page's rows of them (1.162.0; the old page's card of the same list went at 1.176.0).
  const f = ctx(el('div', {}));
  let list = [];
  const fposted = [];
  let fail = false;
  f.core = async (path, opts) => {
    if (fail) throw new Error('403');
    if (path === '/api/connections/block') { fposted.push(opts.body); list = []; return { ok: true }; }
    if (path === '/api/connections/blocks') return { available: true, blocked: JSON.parse(JSON.stringify(list)) };
    throw new Error('unexpected ' + path);
  };
  f.can = (p) => p === 'net.write';
  f.fmt.date = () => '9 Oct 2026';
  const card = fwb.blockedCard(f);
  if ('node' in card) problems.push('the old page\u2019s card is still made');
  await card.refresh();
  if (!card.plain.hidden) problems.push('the rows show with none');
  list = [{ mac: 'aa:aa:aa:aa:aa:01', device: 'TV', person: 'Sam', key: 'name:www.youtube.com', what: 'www.youtube.com', given: 'YouTube', addrs: 3, at: '2026-10-09T20:00:00Z', by: 'admin1' },
    { mac: 'aa:aa:aa:aa:aa:02', device: 'aidenpc', key: 'addr:9.9.9.9', what: '9.9.9.9', addrs: 1, at: '2026-10-09T20:00:00Z', by: 'admin1' }];
  await card.refresh();
  // A heading over rows; looked at twice, drawn once.
  await card.refresh();
  const rows = walk(card.plain).filter((n) => /\bfwblockrow2\b/.test(cls(n)));
  if (card.plain.hidden || rows.length !== 2 || text(rows[1]) !== 'aidenpc \u00b7 kept from 9.9.9.9|since 9 Oct 2026, by admin1|Let it through') problems.push('the rows: ' + rows.map(text).join(' || '));
  const r0 = rows[0] ? text(rows[0]) : '';
  if (r0 !== 'TV (Sam\u2019s) \u00b7 kept from YouTube|www.youtube.com \u00b7 3 addresses so far \u00b7 since 9 Oct 2026, by admin1|Let it through') problems.push('the row: ' + r0);
  if (rows[1] && /so far/.test(text(rows[1]))) problems.push('an address said as a name: ' + text(rows[1]));
  const let0 = rows[0] && walk(rows[0]).find((n) => n.tagName === 'button' && n.textContent === 'Let it through');
  if (!let0) problems.push('no "Let it through"');
  else {
    press(let0);
    await tick(); await tick();
    if (JSON.stringify(fposted) !== JSON.stringify([{ mac: 'aa:aa:aa:aa:aa:01', key: 'name:www.youtube.com', undo: true }])) problems.push('let through: ' + JSON.stringify(fposted));
    if (!card.plain.hidden) problems.push('the rows stay with none left');
    if (!/TV is let through to YouTube again\./.test(text(card.plain))) problems.push('let through, not said on the rows');
  }
  f.can = () => false;
  list = [{ mac: 'aa:aa:aa:aa:aa:02', device: 'aidenpc', key: 'addr:9.9.9.9', what: '9.9.9.9', addrs: 1, at: '2026-10-09T20:00:00Z', by: 'admin1' }];
  await card.refresh();
  if (walk(card.plain).some((n) => n.tagName === 'button')) problems.push('"Let it through" without net.write');
  fail = true;
  await card.refresh();
  if (!card.plain.hidden) problems.push('the rows show when they may not be read');
  card.stop();
  if (problems.length) {
    console.error('  FAIL block it for a device: ' + problems.join('; '));
    failed++;
  } else {
    console.log('  ok   block it for a device: a danger button in the drawer, each far end of a row, let through again; listed on the Firewall page');
  }
} catch (err) {
  console.error(`  FAIL block it for a device can’t be driven: ${err.stack || err.message}`);
  failed++;
}


/* THE FIREWALL PAGE, NEW LOOK (1.162.0; decisions 254, 260, 273-274): the
 * sentence; tabs Rules, Port forwards, Settings; a rule as words that opens
 * its editor; "Put in order" with arrows, the moves sent once with Apply;
 * blocked devices as rows; the only page since 1.176.0 (the old one went). */
try {
  const fwui = await import('../modules/fw-linux/ui/index.js');
  const fw = await import('../modules/fw-linux/ui/words.js');
  const problems = [];
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const text = (n) => walk(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join('|');
  const press = async (n) => {
    // Something missing to press is a problem said, not a crash.
    if (!n) { problems.push('nothing to press'); return; }
    if (typeof n.onclick === 'function') await n.onclick({ target: n });
    for (const f of (n._on && n._on.click) || []) await f({ target: n });
  };
  const tick = () => new Promise((r) => setTimeout(r, 15));
  const button = (root, label) => walk(root).find((n) => n.tagName === 'button' && n.textContent === label);
  const byId = (root, id) => walk(root).find((n) => n.attrs && n.attrs['data-id'] === id);

  // The words.
  const fwdModel = (n) => ({ forward_policy: 'drop', nat: Array.from({ length: n }, (_, i) => ({ id: 'f' + i, kind: 'forward' })).concat([{ id: 'm', kind: 'masquerade' }]) });
  for (const [got, want] of [
    [fw.fwSentence(null), 'Reading the firewall\u2026'],
    [fw.fwSentence({ unavailable: 'x', loaded: true }), 'The firewall couldn’t be read.'],
    [fw.fwSentence({ loaded: false, model: fwdModel(0) }), 'No firewall is loaded, so every packet gets through.'],
    [fw.fwSentence({ model: fwdModel(0) }), 'On. Nothing from the internet comes in unless the house asked for it.'],
    [fw.fwSentence({ mode: 'host', loaded: true, model: fwdModel(2) }), 'On. This machine isn’t a router, so it only protects itself. It drops anything coming in, unless a rule lets it in.'],
    [fw.fwSentence({ mode: 'router', loaded: true, model: fwdModel(0) }), 'On. Nothing from the internet comes in unless the house asked for it.'],
    [fw.fwSentence({ mode: 'router', loaded: true, model: fwdModel(1) }), 'On. From the internet only one forwarded port comes in.'],
    [fw.fwSentence({ mode: 'router', loaded: true, model: fwdModel(2) }), 'On. From the internet only 2 forwarded ports come in.'],
    [fw.fwSentence({ mode: 'router', loaded: true, model: { ...fwdModel(2), forward_policy: 'accept' } }), 'On. Passing through is let through unless a rule blocks it.'],
    [fw.fwSentence({ loaded: true, model: fwdModel(0), blocked: [{ mac: 'a' }, { mac: 'a' }] }), 'On. Nothing from the internet comes in unless the house asked for it. One device is kept away from something.'],
    [fw.fwSentence({ loaded: true, model: fwdModel(0), blocked: [{ mac: 'a' }, { mac: 'b' }] }), 'On. Nothing from the internet comes in unless the house asked for it. 2 devices are kept away from something.'],
  ]) if (got !== want) problems.push('sentence: ' + got);
  const rw = (r) => { const w = fw.ruleWords(r); return w.title + '/' + w.facts; };
  for (const [got, want] of [
    [rw({ action: 'accept', in: 'eth1', proto: 'tcp', port: '443', label: ' the panel ' }), 'Allow \u00b7 the panel/on eth1 \u00b7 TCP 443'],
    [rw({ action: 'drop', out: 'eth0', from: '10.0.0.0/8', to: '1.1.1.1' }), 'Block \u00b7 out on eth0 \u00b7 from 10.0.0.0/8 \u00b7 to 1.1.1.1/'],
    [rw({ action: 'accept', established: true, proto: 'tcp', label: 'replies' }), 'Allow \u00b7 replies/replies to connections already open'],
    [rw({ action: 'accept', port: '22' }), 'Allow \u00b7 port 22/'],
    [rw({ action: 'accept', proto: 'icmp' }), 'Allow \u00b7 ICMP/'],
    [rw({ action: 'drop' }), 'Block \u00b7 everything/'],
    [rw({ action: 'accept', in: 'eth1', out: 'eth0' }), 'Allow \u00b7 on eth1/'],
  ]) if (got !== want) problems.push('rule: ' + got);
  if (fw.hitWords({ a: 1204 }, 'a') !== '1,204 hits' || fw.hitWords({ a: 1 }, 'a') !== '1 hit' || fw.hitWords({ a: 0 }, 'a') !== 'no hits yet'
    || fw.hitWords({}, 'a') !== '' || fw.hitWords(null, 'a') !== '') problems.push('hits');
  const fwd = (n) => { const w = fw.forwardWords(n); return w.title + '/' + w.facts; };
  if (fwd({ in: 'eth0', proto: 'tcp', port: '443', to: '10.0.0.14', to_port: '8443', label: 'the NAS' }) !== 'TCP 443 \u2192 10.0.0.14:8443/arriving on eth0 \u00b7 the NAS'
    || fwd({ proto: 'udp', port: '27015', to: '10.0.0.3', to_port: '27015' }) !== 'UDP 27015 \u2192 10.0.0.3/arriving on any connection'
    || fwd({ port: '80' }) !== 'port 80 \u2192 ?/arriving on any connection') problems.push('forward: ' + fwd({ port: '80' }));
  if (fw.chainWords('input') !== 'Reaching this machine' || fw.chainWords('forward') !== 'Passing through' || fw.chainWords('output') !== 'Leaving this machine' || fw.chainWords('x') !== 'x'
    || fw.policyWords('forward', { forward_policy: 'accept' }) !== 'anything no rule matches is let through' || fw.policyWords('forward', {}) !== 'anything no rule matches is dropped'
    || fw.policyWords('output') !== 'anything no rule matches is let out' || fw.policyWords('input') !== 'anything no rule matches is dropped') problems.push('chains');

  // Driven.
  const rules = [
    { id: 'lan_in', action: 'accept', chain: 'input', in: 'eth1', label: 'the home network' },
    { id: 'wg_in', action: 'accept', chain: 'input', in: 'eth0', proto: 'udp', port: '51820', label: 'WireGuard' },
    { id: 'ssh', action: 'drop', chain: 'input', in: 'eth0', proto: 'tcp', port: '22' },
    { id: 'est', action: 'accept', chain: 'forward', established: true, label: 'replies' },
    { id: 'out', action: 'accept', chain: 'forward', in: 'eth1', label: 'the house out' }];
  let mode = 'router';
  let lanHits = 1204;
  let policy = 'drop';
  let pending = true;
  let liveRules = 6;
  let extraForward = false;
  let oddHits = 0;
  let commitRefused = '';
  let down = false;
  const commits = [];
  const model = () => ({ table_name: 'panel', forward_policy: policy, rules: JSON.parse(JSON.stringify(rules)),
    nat: [{ id: 'f1', kind: 'forward', in: 'eth0', proto: 'tcp', port: '443', to: '10.0.0.14', label: 'the NAS' }, { id: 'm1', kind: 'masquerade', out: 'eth0' }]
      .concat(extraForward ? [{ id: 'f2', kind: 'forward', proto: 'udp', port: '27015', to: '10.0.0.31' }] : []) });
  let blocks = [{ mac: 'aa:01', device: 'TV', person: 'Sam', key: 'name:www.youtube.com', what: 'www.youtube.com', given: 'YouTube', addrs: 3, at: '2026-10-09T20:00:00Z', by: 'admin1' }];
  const corePosted = [];
  const drawers = [];
  const c = ctx(el('div', {}));
  // The arrow under the keyboard, as a browser has it.
  let focused = null;
  c.el = (...a) => { const n = el(...a); n.focus = () => { focused = n; }; return n; };
  c.api = async (path, opts) => {
    if (down) throw new Error('not answering');
    if (path === '/overview') {
      return { model: mode === 'host' ? { ...model(), nat: [], rules: model().rules.concat([{ id: 'odd', action: 'accept', chain: 'prerouting', label: 'an odd one' }]) } : model(),
        mode, hits: { lan_in: lanHits, wg_in: 1, est: 0, ...(oddHits ? { odd: oddHits } : {}) }, managed_table: 'panel',
        automatic: mode === 'host' ? [{ action: 'accept', chain: 'input', proto: 'tcp', port: '443', label: 'the panel' },
          { action: 'drop', chain: 'output', proto: 'udp', port: '53', label: 'plain DNS out' }]
          : [{ action: 'accept', chain: 'input', in: 'eth1', proto: 'tcp', port: '8096', label: 'Media' }],
        live: { nftables: [{ table: { name: 'panel', family: 'inet' } }].concat(Array.from({ length: liveRules }, () => ({ rule: {} }))) } };
    }
    if (path === '/render') return { ok: true, body: 'x' };
    if (path === '/check') return { ok: true };
    if (path === '/commit') { commits.push(opts.body); return commitRefused ? { ok: false, problem: commitRefused } : { ok: true }; }
    if (path === '/pending') return { pending };
    if (path === '/interfaces') return { interfaces: [] };
    return {};
  };
  c.core = async (path, opts) => {
    if (path === '/api/connections/blocks') return { available: true, blocked: JSON.parse(JSON.stringify(blocks)) };
    if (path === '/api/connections/block') { corePosted.push(opts.body); blocks = []; return { ok: true }; }
    return {};
  };
  let writes = true;
  c.can = (p) => p !== 'fw.ruleset.write' || writes;
  c.fmt.date = () => '9 Oct 2026';
  c.drawer = { open: (title, fill) => { const b = makeNode('div'); b.title = title; fill(b); drawers.push(title); }, close: () => {} };
  const root = c.root;
  // The page's own five-second look, pressed here rather than waited for.
  const looks = [];
  const realInterval = globalThis.setInterval;
  globalThis.setInterval = (fn) => { looks.push(fn); return 0; };
  const stop = await fwui.default(c);
  globalThis.setInterval = realInterval;
  const look = async () => { await looks[0](); await tick(); };
  await tick(); await tick();
  const line = () => text(walk(root).find((n) => /\bfwline\b/.test(cls(n))));
  if (line() !== 'On. From the internet only one forwarded port comes in. One device is kept away from something.') problems.push('the line: ' + line());
  if (headsOf(root) !== 'Blocked for one device:indigo | Reaching this machine:teal | Passing through:blue | Opened by modules:violet') problems.push('the headings: ' + headsOf(root));
  const tabs = () => walk(root).filter((n) => /\bptab\b/.test(cls(n)) && !n.hidden).map((n) => n.textContent + (n.attrs['aria-selected'] === 'true' ? '*' : '')).join(',');
  if (tabs() !== 'Rules*,Port forwards,Settings') problems.push('tabs: ' + tabs());
  const panel = (label) => walk(root).find((n) => /\bptabpanel\b/.test(cls(n)) && n.attrs['aria-label'] === label);
  let t = text(panel('Rules'));
  for (const w of ['Blocked for one device|checked before every rule, until let through|TV (Sam\u2019s) \u00b7 kept from YouTube|www.youtube.com \u00b7 3 addresses so far \u00b7 since 9 Oct 2026, by admin1|Let it through',
    'Reaching this machine|anything no rule matches is dropped|Allow \u00b7 the home network|on eth1 \u00b7 1,204 hits|\u203a|Allow \u00b7 WireGuard|on eth0 \u00b7 UDP 51820 \u00b7 1 hit|\u203a|Block \u00b7 on eth0 \u00b7 TCP 22|\u203a',
    'Passing through|anything no rule matches is dropped|Allow \u00b7 replies|replies to connections already open \u00b7 no hits yet|\u203a|Allow \u00b7 the house out|on eth1|\u203a',
    'Opened by modules|after your rules, so a rule of yours still wins|Allow \u00b7 Media|coming in on eth1 \u00b7 TCP 8096', 'Put in order|Add a rule']) {
    if (!t.includes(w)) problems.push('rules, missing: ' + w + ' in ' + t);
  }
  if (walk(panel('Rules')).some((n) => /\bpanelcard\b/.test(cls(n)))) problems.push('a card on the page (the old page went at 1.176.0)');
  // The next look keeps every element -- a row or a tab under the keyboard stays -- and writes the hits in place.
  const row0 = byId(root, 'lan_in');
  const tab0 = walk(root).find((n) => /\bptab\b/.test(cls(n)) && n.textContent === 'Rules');
  lanHits = 1300;
  await look();
  liveRules = 7;
  await look();
  liveRules = 6;
  if (byId(root, 'lan_in') !== row0 || walk(root).find((n) => /\bptab\b/.test(cls(n)) && n.textContent === 'Rules') !== tab0) problems.push('a look rebuilt the rows');
  if (!text(row0).includes('on eth1 \u00b7 1,300 hits')) problems.push('the hits not written: ' + text(row0));
  lanHits = 1204;
  await look();
  // ...and draws again what changed: what passing through does, a rule somebody added.
  policy = 'accept';
  rules.push({ id: 'late', action: 'drop', chain: 'output', proto: 'udp', port: '53' });
  await look();
  t = text(panel('Rules'));
  if (!t.includes('Passing through|anything no rule matches is let through') || !t.includes('Leaving this machine|anything no rule matches is let out|Block \u00b7 UDP 53')) problems.push('a look with changes: ' + t);
  policy = 'drop';
  rules.pop();
  await look();
  // A rule opens its editor; Add a rule, an empty one.
  await press(byId(root, 'wg_in'));
  await press(button(root, 'Add a rule'));
  if (drawers.join(',') !== 'Edit this rule,Add a rule') problems.push('drawers: ' + drawers.join(','));
  // Let it through.
  await press(button(panel('Rules'), 'Let it through'));
  await tick();
  if (JSON.stringify(corePosted) !== JSON.stringify([{ mac: 'aa:01', key: 'name:www.youtube.com', undo: true }])) problems.push('let through: ' + JSON.stringify(corePosted));
  if (line() !== 'On. From the internet only one forwarded port comes in.') problems.push('the line, none blocked: ' + line());
  // Put in order: arrows, moves staged, Cancel puts it back.
  await press(button(root, 'Put in order'));
  t = text(panel('Rules'));
  if (!t.includes('on eth1 \u00b7 1,204 hits')) problems.push('putting in order, the hits gone: ' + t);
  if (!/Move a rule with its arrows\. Nothing is sent until Apply\.\|Cancel/.test(t) || button(root, 'Add a rule') || button(root, 'Put in order')) problems.push('order mode: ' + t);
  const arrow = (id, dir) => walk(byId(root, id)).find((n) => n.tagName === 'button' && (n.attrs['aria-label'] || '').startsWith(dir));
  const off = (b) => !b || b.attrs.disabled === 'true';
  if (!off(arrow('lan_in', 'Move up')) || off(arrow('lan_in', 'Move down')) || off(arrow('wg_in', 'Move down')) || !off(arrow('ssh', 'Move down')) || !off(arrow('est', 'Move up')) || off(arrow('out', 'Move up')))
    problems.push('arrows at the ends');
  if ((byId(root, 'lan_in') || {}).onclick) problems.push('a row opens its editor while ordering');
  await press(button(root, 'Cancel'));
  if (!button(root, 'Put in order') || arrow('lan_in', 'Move down')) problems.push('cancelled with no move: ' + text(panel('Rules')));
  await press(button(root, 'Put in order'));
  await press(arrow('ssh', 'Move up'));
  if (!focused || focused.attrs['aria-label'] !== 'Move up \u2014 ssh') problems.push('the arrow under the keyboard: ' + (focused && focused.attrs['aria-label']));
  focused = null;
  await press(walk(root).find((n) => /\bptab\b/.test(cls(n)) && n.textContent === 'Rules'));
  if (focused) problems.push('the keyboard taken again by a later paint');
  policy = 'accept';
  await look();
  policy = 'drop';
  await look();
  if (focused) problems.push('the keyboard taken again by a later look');
  await press(arrow('ssh', 'Move down'));
  if (!text(panel('Rules')).includes('The order has changed.|Cancel|Apply')) problems.push('moved and back: ' + text(panel('Rules')));
  await press(arrow('wg_in', 'Move up'));
  if (!focused || focused.attrs['aria-label'] !== 'Move down \u2014 \u201cWireGuard\u201d') problems.push('the arrow at an end: ' + (focused && focused.attrs['aria-label']));
  t = text(panel('Rules'));
  if (t.indexOf('moved \u201cWireGuard\u201d') > t.indexOf('Reaching this machine')) problems.push('the bar under the rules');
  if (!t.includes('moved \u201cWireGuard\u201d from position 2 to 1 in the input chain|Cancel|Apply') || t.indexOf('Allow \u00b7 WireGuard') > t.indexOf('Allow \u00b7 the home network')) problems.push('moved: ' + t);
  await press(button(root, 'Cancel'));
  t = text(panel('Rules'));
  if (commits.length || t.indexOf('Allow \u00b7 WireGuard') < t.indexOf('Allow \u00b7 the home network') || !button(root, 'Put in order')) problems.push('cancelled: ' + t);
  // Refused: said in the bar, still staged.
  await press(button(root, 'Put in order'));
  await press(arrow('out', 'Move up'));
  commitRefused = 'nft said no';
  await press(button(root, 'Apply'));
  t = text(panel('Rules'));
  if (!t.includes('The new order couldn’t be applied: nft said no|Cancel|Apply') || !arrow('lan_in', 'Move down')) problems.push('refused: ' + t);
  // Another move: what moved, not the refusal; then back as it was refused.
  await press(arrow('wg_in', 'Move down'));
  if (/couldn’t be applied/.test(text(panel('Rules'))) || !/moved ssh from position 3 to 2 in the input chain/.test(text(panel('Rules')))) problems.push('after a refusal, a move: ' + text(panel('Rules')));
  await press(arrow('wg_in', 'Move up'));
  // Applied: one commit, then waiting to be confirmed.
  commitRefused = '';
  commits.length = 0;
  await press(button(root, 'Apply'));
  await tick();
  if (commits.length !== 1 || commits[0].model.rules.map((r) => r.id).join(',') !== 'lan_in,wg_in,ssh,out,est' || !/moved \u201cthe house out\u201d from position 2 to 1 in the forward chain/.test(commits[0].note))
    problems.push('applied: ' + JSON.stringify(commits.map((x) => [x.note, x.model.rules.map((r) => r.id)])));
  t = text(panel('Rules'));
  if (!/The new order is loaded and waiting to be confirmed/.test(t) || button(root, 'Put in order') || !button(root, 'Add a rule') || t.indexOf('Allow \u00b7 the house out') > t.indexOf('Allow \u00b7 replies'))
    problems.push('waiting: ' + t);
  // Confirmed: the stored order is the new one, and the page stops waiting.
  pending = false;
  if (commits[0]) rules.splice(0, rules.length, ...commits[0].model.rules);
  await look();
  if (/waiting to be confirmed/.test(text(panel('Rules'))) || !button(root, 'Put in order')) problems.push('confirmed: ' + text(panel('Rules')));
  // Port forwards.
  await press(walk(root).find((n) => /\bptab\b/.test(cls(n)) && n.textContent === 'Port forwards'));
  if (tabs() !== 'Rules,Port forwards*,Settings' || !panel('Rules').hidden || panel('Port forwards').hidden) problems.push('the forwards tab: ' + tabs());
  t = text(panel('Port forwards'));
  if (t !== 'TCP 443 \u2192 10.0.0.14|arriving on eth0 \u00b7 the NAS|\u203a|Forward a port') problems.push('forwards: ' + t);
  const f0 = byId(root, 'f1');
  await look();
  if (byId(root, 'f1') !== f0) problems.push('a look rebuilt the forwards');
  extraForward = true;
  await look();
  if (!byId(root, 'f2')) problems.push('a forward added, not drawn');
  extraForward = false;
  await look();
  drawers.length = 0;
  await press(byId(root, 'f1'));
  await press(button(root, 'Forward a port'));
  if (drawers.join(',') !== 'Edit this port forward,Forward a port') problems.push('forward drawers: ' + drawers.join(','));
  // Settings.
  await press(walk(root).find((n) => /\bptab\b/.test(cls(n)) && n.textContent === 'Settings'));
  t = text(panel('Settings'));
  if (t !== 'What no rule matches|Coming in to this machine|Dropped, unless a rule lets it in|Passing through|Dropped, unless a rule lets it through|Going out from this machine|Let out|Rules|5 of yours, and 1 more loaded in other tables'
    + '|Starting again|Put back the default rules|Your own rules and port forwards go. The rules of a fresh install come back.|\u203a') problems.push('settings: ' + t);
  const reset0 = walk(root).find((n) => /\bfwreset\b/.test(cls(n)));
  await look();
  if (walk(root).find((n) => /\bfwreset\b/.test(cls(n))) !== reset0) problems.push('a look rebuilt the settings');
  policy = 'accept';
  await look();
  if (!text(panel('Settings')).includes('Passing through|Let through, unless a rule blocks it')) problems.push('settings, a look with the policy changed: ' + text(panel('Settings')));
  policy = 'drop';
  liveRules = 9;
  await look();
  if (!text(panel('Settings')).includes('5 of yours, and 4 more loaded')) problems.push('settings, a look with more loaded: ' + text(panel('Settings')));
  liveRules = 6;
  await look();
  drawers.length = 0;
  await press(walk(root).find((n) => /\bfwreset\b/.test(cls(n))));
  if (drawers.join() !== 'Put back the default rules?') problems.push('the reset: ' + drawers.join());
  // Without fw.ruleset.write: nothing to press but the rules' editors.
  writes = false;
  await press(walk(root).find((n) => /\bptab\b/.test(cls(n)) && n.textContent === 'Settings'));
  if (/Starting again/.test(text(panel('Settings')))) problems.push('the reset without the right');
  await press(walk(root).find((n) => /\bptab\b/.test(cls(n)) && n.textContent === 'Port forwards'));
  await press(walk(root).find((n) => /\bptab\b/.test(cls(n)) && n.textContent === 'Rules'));
  if (button(root, 'Forward a port') || button(root, 'Add a rule') || button(root, 'Put in order')) problems.push('buttons without the right');
  writes = true;
  if (/Automatic, from what is switched on/.test(text(panel('Rules')))) problems.push('a router\u2019s module rules said as automatic');
  // Not a router: no forwards, the automatic rules first. On the forwards tab when it goes: back to Rules.
  await press(walk(root).find((n) => /\bptab\b/.test(cls(n)) && n.textContent === 'Port forwards'));
  mode = 'host';
  await look();
  if (tabs() !== 'Rules*,Settings' || panel('Rules').hidden || !panel('Port forwards').hidden) problems.push('the forwards tab gone: ' + tabs());
  stop && stop();
  const c2 = Object.assign(ctx(el('div', {})), { api: c.api, core: c.core, can: c.can, drawer: c.drawer, fmt: c.fmt });
  const looks2 = [];
  globalThis.setInterval = (fn) => { looks2.push(fn); return 0; };
  const stop2 = await fwui.default(c2);
  globalThis.setInterval = realInterval;
  await tick(); await tick();
  const tabs2 = walk(c2.root).filter((n) => /\bptab\b/.test(cls(n)) && !n.hidden).map((n) => n.textContent).join(',');
  const t2 = text(c2.root);
  if (tabs2 !== 'Rules,Settings') problems.push('host tabs: ' + tabs2);
  // A rule with nothing under it gets its first hits: the line shows.
  const oddHint = walk(byId(c2.root, 'odd')).find((n) => /\bslhint\b/.test(cls(n))) || makeNode('span');
  const hiddenBefore = oddHint.hidden;
  oddHits = 5;
  await looks2[0](); await tick();
  if (!hiddenBefore || oddHint.hidden || oddHint.textContent !== '5 hits') problems.push('first hits: ' + oddHint.textContent + ' hidden ' + oddHint.hidden);
  oddHits = 0;
  await looks2[0](); await tick();
  if (!t2.includes('On. This machine isn’t a router') || !t2.includes('Automatic, from what is switched on|first, so your rules can’t close the panel or SSH|Allow \u00b7 the panel|coming in \u00b7 TCP 443|Block \u00b7 plain DNS out|going out \u00b7 UDP 53|Reaching this machine')
    || !t2.includes('prerouting|anything no rule matches is dropped|Allow \u00b7 an odd one')
    || !(walk(byId(c2.root, 'odd')).find((n) => /\bslhint\b/.test(cls(n))) || {}).hidden
    || /Opened by modules/.test(t2)) problems.push('host: ' + t2);
  await press(walk(c2.root).find((n) => /\bptab\b/.test(cls(n)) && n.textContent === 'Settings'));
  const set2 = text(walk(c2.root).find((n) => /\bptabpanel\b/.test(cls(n)) && n.attrs['aria-label'] === 'Settings'));
  if (/Passing through/.test(set2) || !/Your own rules go\. The automatic ones stay\./.test(set2)) problems.push('host settings: ' + set2);
  // No way to the old page (it went at 1.176.0), in order mode or out of it.
  await press(walk(c2.root).find((n) => /\bptab\b/.test(cls(n)) && n.textContent === 'Rules'));
  if (oldWays(c2.root).length) problems.push('a way to the old page: ' + oldWays(c2.root));
  await press(button(c2.root, 'Put in order'));
  if (oldWays(c2.root).length || walk(c2.root).some((n) => /\bpanelcard\b/.test(cls(n))) || !walk(c2.root).some((n) => /\bptab\b/.test(cls(n)))) {
    problems.push('putting in order: ' + oldWays(c2.root) + ' ' + text(c2.root).slice(0, 200));
  }
  stop2 && stop2();
  // Not answering; nothing loaded.
  mode = 'router';
  down = true;
  const c3 = Object.assign(ctx(el('div', {})), { api: c.api, core: c.core, can: c.can, drawer: c.drawer, fmt: c.fmt });
  const stop3 = await fwui.default(c3);
  await tick();
  if (text(walk(c3.root).find((n) => /\bfwline\b/.test(cls(n)))) !== 'The firewall couldn’t be read.') problems.push('down: ' + text(c3.root).slice(0, 200));
  stop3 && stop3();
  down = false;
  const c4 = Object.assign(ctx(el('div', {})), { core: c.core, can: c.can, drawer: c.drawer, fmt: c.fmt,
    api: async (path, o) => (path === '/overview' ? { ...(await c.api(path, o)), live: { nftables: [{ table: { name: 'other', family: 'inet' } }] } } : c.api(path, o)) });
  const stop4 = await fwui.default(c4);
  await tick();
  if (text(walk(c4.root).find((n) => /\bfwline\b/.test(cls(n)))) !== 'No firewall is loaded, so every packet gets through.') problems.push('not loaded: ' + text(c4.root).slice(0, 200));
  stop4 && stop4();
  // Other rulesets: one rule a part (nothing to order), passing through open, no forwards; none; no model; not readable.
  const other = async (over) => {
    const cx = Object.assign(ctx(el('div', {})), { core: c.core, can: c.can, drawer: c.drawer, fmt: c.fmt,
      api: async (path, o) => (path === '/overview' ? { ...(await c.api(path, o)), ...over } : c.api(path, o)) });
    const st = await fwui.default(cx);
    await tick(); await tick();
    st && st();
    return cx.root;
  };
  let r5 = await other({ model: { forward_policy: 'accept', nat: [], rules: [rules[0], rules[3]] }, automatic: [],
    live: { nftables: [{ table: { name: 'panel', family: 'inet' } }, { rule: {} }] } });
  let t5 = text(r5);
  if (!t5.includes('Passing through|anything no rule matches is let through') || button(r5, 'Put in order') || !button(r5, 'Add a rule')
    || !t5.includes('On. Passing through is let through unless a rule blocks it.')) problems.push('one a part: ' + t5);
  await press(walk(r5).find((n) => /\bptab\b/.test(cls(n)) && n.textContent === 'Port forwards'));
  if (!text(r5).includes('Nothing is reachable from outside.|Forward a port')) problems.push('no forwards: ' + text(r5));
  await press(walk(r5).find((n) => /\bptab\b/.test(cls(n)) && n.textContent === 'Settings'));
  if (!text(r5).includes('Passing through|Let through, unless a rule blocks it|Going out from this machine|Let out|Rules|2 of yours, all of them loaded')) problems.push('settings, open: ' + text(r5));
  t5 = text(await other({ model: { forward_policy: 'drop', nat: [], rules: [] }, automatic: [] }));
  if (!t5.includes('No rules. What no rule matches is dropped.')) problems.push('no rules: ' + t5);
  t5 = text(await other({ mode: 'host', model: { rules: [] } }));
  if (!t5.includes('No rules of your own. The automatic rules decide what comes in.')) problems.push('no rules, not a router: ' + t5);
  t5 = text(await other({ model: null }));
  if (!t5.includes('The panel has no rules stored for this machine.')) problems.push('no model: ' + t5);
  t5 = text(await other({ unavailable: 'nft not found' }));
  if (!t5.includes('Firewall|The firewall couldn’t be read.')) problems.push('not readable: ' + t5);
  if (problems.length) {
    console.error('  FAIL the firewall page, new look: ' + problems.join('; '));
    failed++;
  } else {
    console.log('  ok   the firewall page, new look: the sentence, tabs, rules as words, put in order and applied once, forwards, settings, no old page');
  }
} catch (err) {
  console.error(`  FAIL the firewall page, new look, can’t be driven: ${err.stack || err.message}`);
  failed++;
}


/* THE NETWORK PAGE IN TABS (1.156.0): What's happening, Devices, The
 * line, Open to the network; the only page since 1.176.0 (the old one,
 * stacked, went), with no switch to it. */
try {
  const net = await import('../modules/net-linux/ui/index.js');
  const problems = [];
  const walk = (root) => {
    const out = [];
    (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root);
    return out;
  };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const root = el('div', {});
  const c = ctx(root);
  c.core = async () => ({ connections: [], groups: [] });
  const stop = await net.default(c);
  const tabs = () => walk(root).filter((n) => /\bptab\b/.test(cls(n)));
  const names = tabs().map((t) => t.textContent).join(',');
  if (names !== 'What\u2019s happening,Devices,The line,Open to the network') problems.push('the tabs: ' + names);
  const shown = () => walk(root).filter((n) => /\bptabpanel\b/.test(cls(n)) && !n.hidden);
  if (shown().length !== 1 || !walk(shown()[0]).some((n) => /\bcnview\b/.test(cls(n)))) problems.push('What\u2019s happening isn’t what shows first');
  const devTab = tabs()[1];
  devTab.onclick({});
  if (!walk(shown()[0] || {}).some((n) => /\bpanelcard\b/.test(cls(n)) && walk(n).some((k) => k.textContent === 'Devices'))) problems.push('the Devices tab doesn’t show the devices');
  if (walk(root).some((n) => /\bnetswitch\b/.test(cls(n))) || oldWays(root).length) problems.push('a way to the old page: ' + oldWays(root));
  if (typeof stop === 'function') stop();
  if (problems.length) {
    console.error('  FAIL the Network page in tabs: ' + problems.join('; '));
    failed++;
  } else {
    console.log('  ok   the Network page in tabs, What\u2019s happening first; no old page');
  }
} catch (err) {
  console.error(`  FAIL the Network page in tabs can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* EARLIER VERSIONS, 1.191.0 (decisions 379-380).
 *
 * The NAS page lists each disk's snapshots under Earlier versions: how many,
 * the newest, how far back -- none on a disk that is not btrfs, and why. A
 * disk's row opens its snapshots: a time chosen, folders opened, a file or
 * a folder restored, Restore on a folder's row restoring it and not opening
 * it. The words are tried without a page too.
 */
try {
  const nasUI = await import('../modules/nas-linux/ui/index.js');
  const problems = [];
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const shown = (root) => { const out = []; (function w(n) { if (!n || n.hidden) return; out.push(n); for (const c of n.children || []) w(c); })(root); return out; };
  const cls = (n) => String(n.className || (n.attrs && n.attrs.class) || '');
  const texts = (n) => shown(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join(' | ');
  const press = async (b) => { if (typeof b.onclick === 'function') await b.onclick({ stopPropagation() {} }); };
  const DT = (t) => 'DT ' + t;
  const D = (t) => 'D ' + t;
  if (nasUI.snapDate('@GMT-2026.10.17-12.00.00') !== '2026-10-17T12:00:00.000Z' || nasUI.snapDate('latest') !== '') problems.push('snapDate');
  const SW = (m) => { const w = nasUI.snapWords(Object.assign({ name: 'disk1', fstype: 'btrfs', mounted: true }, m), DT, D); return w.hint + (w.amber ? ' (amber)' : '') + (w.still ? ' (still)' : ''); };
  for (const [m, want] of [
    [{ fstype: 'ext4' }, 'none, only a btrfs disk keeps earlier versions (still)'],
    [{ mounted: false }, 'not plugged in (still)'],
    [{ snapshots: { snaps: [], asked: false } }, 'every hour, looking… (still)'],
    [{ snapshots: { snaps: [], asked: true } }, 'every hour, the first one within the hour (still)'],
    [{ snapshots: { snaps: [], asked: true, paused: 'the disk is nearly full' } }, 'none taken now: the disk is nearly full (amber) (still)'],
    [{ snapshots: { snaps: ['@GMT-2026.10.17-12.00.00'], asked: true } }, 'one kept · the newest DT 2026-10-17T12:00:00.000Z'],
    [{ snapshots: { snaps: ['@GMT-2026.10.17-12.00.00', '@GMT-2026.09.18-00.00.00'], asked: true, paused: 'the disk is nearly full' } },
      'none taken now: the disk is nearly full · 2 kept · the newest DT 2026-10-17T12:00:00.000Z · back to D 2026-09-18T00:00:00.000Z (amber)'],
  ]) {
    if (SW(m) !== want) problems.push('a disk’s row: ' + SW(m) + ', not ' + want);
  }
  const EW = (e) => nasUI.entryWords(e, (n) => n + 'B', DT).hint;
  if (EW({ name: 'a', bytes: 5, mtime: 'T', now: 'gone' }) !== '5B, saved DT T · not there now') problems.push('a file: ' + EW({ name: 'a', bytes: 5, mtime: 'T', now: 'gone' }));
  if (EW({ name: 'F', dir: true, now: 'same' }) !== 'folder · as it is now') problems.push('a folder: ' + EW({ name: 'F', dir: true, now: 'same' }));

  const posted = [];
  const root = el('div', {});
  const c = ctx(root);
  c.fmt = Object.assign({}, c.fmt, { date: (t) => 'D ' + t, dateTime: (t) => 'DT ' + t });
  const snaps = ['@GMT-2026.10.17-12.00.00', '@GMT-2026.10.16-00.00.00'];
  c.api = async (path, opts) => {
    if (String(path) === '/state') {
      return { can_manage: true, disks: [], shares: [], mounts: [
        { name: 'disk1', at: '/srv/disk1', fstype: 'btrfs', mounted: true, writable: true, bytes: 100, free: 60, apps: [], devices: [], targets: [],
          snapshots: { snaps, asked: true } },
        { name: 'stick', at: '/srv/stick', fstype: 'ext4', mounted: true, writable: true, bytes: 10, free: 5, apps: [], devices: [], targets: [] }] };
    }
    if (String(path) === '/sessions') return { sessions: [] };
    posted.push(path + ' ' + JSON.stringify((opts && opts.body) || {}));
    if (String(path) === '/snapshots/browse') {
      const at = opts.body.path;
      return at === '' ? { ok: true, entries: [{ name: 'Films', dir: true, now: 'same', mtime: 'T' }, { name: 'notes.txt', bytes: 5, mtime: 'T', now: 'gone' }] }
        : { ok: true, entries: [], more: 0 };
    }
    return { ok: true };
  };
  let drawer = null;
  c.drawer = { open: (title, build) => { drawer = { title, body: el('div', {}) }; build(drawer.body); }, close: () => { drawer = null; } };
  const stop = await nasUI.default(c);
  await new Promise((r) => setTimeout(r, 30));
  const sec = walk(root).find((n) => /\bnssnaps\b/.test(cls(n)));
  const t = sec ? texts(sec) : '';
  if (!sec || sec.hidden || !t.includes('Earlier versions | disk1 | 2 kept · the newest DT 2026-10-17T12:00:00.000Z · back to D 2026-10-16T00:00:00.000Z')
    || !t.includes('stick | none, only a btrfs disk keeps earlier versions')) problems.push('the section: ' + t);
  const row = sec && walk(sec).find((n) => n.attrs && n.attrs['aria-label'] === 'Earlier versions on disk1');
  if (sec && walk(sec).some((n) => n.attrs && n.attrs['aria-label'] === 'Earlier versions on stick')) problems.push('the ext4 disk opens');
  if (!row) problems.push('disk1’s row doesn’t open');
  else {
    await press(row);
    await new Promise((r) => setTimeout(r, 10));
    if (!drawer || drawer.title !== 'Earlier versions on disk1') problems.push('the drawer: ' + (drawer && drawer.title));
    if (!posted.includes('/snapshots/browse {"name":"disk1","snap":"@GMT-2026.10.17-12.00.00","path":""}')) problems.push('browsed: ' + posted.join('; '));
    const opts = walk(drawer.body).filter((n) => n.tagName === 'option').map((n) => n.textContent);
    if (opts.join() !== 'DT 2026-10-17T12:00:00.000Z,DT 2026-10-16T00:00:00.000Z') problems.push('the times: ' + opts.join());
    const dt = texts(drawer.body);
    if (!dt.includes('notes.txt | 5B, saved DT T · not there now') || !dt.includes('Films | folder · as it is now')) problems.push('the list: ' + dt);
    // Restore on the folder's row restores it, and does not open it.
    const films = walk(drawer.body).find((n) => n.attrs && n.attrs['aria-label'] === 'Open Films');
    const restoreFilms = walk(drawer.body).find((n) => n.tagName === 'button' && n.attrs && n.attrs['aria-label'] === 'Restore Films');
    const box = films && walk(films).find((n) => /\bnsact\b/.test(cls(n)));
    if (!films || !restoreFilms || !box || typeof box.onclick !== 'function') problems.push('the folder’s row: no Restore in its own box');
    // Into a folder: asked for it, and the trail says where.
    await press(films);
    await new Promise((r) => setTimeout(r, 10));
    if (!posted.includes('/snapshots/browse {"name":"disk1","snap":"@GMT-2026.10.17-12.00.00","path":"Films"}')) problems.push('into Films: ' + posted.join('; '));
    const trail = walk(drawer.body).filter((n) => /\bnscrumb\b/.test(cls(n))).map((n) => n.textContent + (n.attrs['aria-current'] ? '*' : ''));
    if (trail.join('/') !== 'disk1/Films*') problems.push('the trail: ' + trail.join('/'));
    if (!texts(drawer.body).includes('Empty then.')) problems.push('an empty folder: ' + texts(drawer.body));
    // Another time: the same folder, asked of it.
    const sel = walk(drawer.body).find((n) => n.tagName === 'select');
    sel.value = snaps[1];
    await sel.onchange();
    if (!posted.includes('/snapshots/browse {"name":"disk1","snap":"@GMT-2026.10.16-00.00.00","path":"Films"}')) problems.push('another time: ' + posted.join('; '));
    // Back to the top, and a file restored.
    await press(walk(drawer.body).find((n) => /\bnscrumb\b/.test(cls(n)) && n.textContent === 'disk1'));
    await new Promise((r) => setTimeout(r, 10));
    const restore = walk(drawer.body).find((n) => n.tagName === 'button' && n.attrs && n.attrs['aria-label'] === 'Restore notes.txt');
    if (!restore) problems.push('no Restore for notes.txt: ' + texts(drawer.body));
    else {
      await press(restore);
      if (!posted.includes('/snapshots/restore {"name":"disk1","snap":"@GMT-2026.10.16-00.00.00","path":"notes.txt"}')) problems.push('restored: ' + posted.join('; '));
      if (drawer) problems.push('the drawer stays open once the job is started');
    }
  }
  if (typeof stop === 'function') stop();
  if (problems.length) {
    console.error('  FAIL earlier versions: ' + problems.join('; '));
    failed++;
  } else {
    console.log('  ok   earlier versions: each disk’s snapshots said, browsed by time and folder, a file or folder restored');
  }
} catch (err) {
  console.error(`  FAIL earlier versions can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* NOTIFICATIONS (1.205.0, decisions 417-420): the account's section -- the
 * ntfy topic with its code, the email, what to send of what it may have,
 * a test, the mail server for an administrator -- and on the household
 * page, Ask for 30 min on your own row when paused, and Give and No on
 * another's ask for who answers. */
try {
  const app = await import('../web/app.js');
  const walk = (root) => { const out = []; (function w(n) { if (!n) return; out.push(n); for (const k of n.children || []) w(k); })(root); return out; };
  const keyed = (root, key) => walk(root).find((n) => n.attrs && n.attrs['data-key'] === key);
  const leaves = (n) => walk(n).map((k) => (k.children && k.children.length ? '' : k.textContent || '')).filter(Boolean).join('|');
  const press = async (b) => {
    if (typeof b.onclick === 'function') await b.onclick({ target: b, currentTarget: b });
    for (const fn of (b._on && b._on.click) || []) await fn({ target: b, currentTarget: b });
  };
  const tick = () => new Promise((r) => setTimeout(r, 30));
  const problems = [];
  const saved = globalThis.fetch;
  const posted = [];
  let notifyBody = { available: [{ id: 'problems', label: 'Problems at home', hint: 'The internet down.' }, { id: 'requests', label: 'Asks for more time', hint: 'Answer from it.' }],
    ntfy: 'panel-abcdefghijklmnopqrstuvwxyz', ntfy_url: 'https://ntfy.sh/panel-abcdefghijklmnopqrstuvwxyz', ntfy_qr: ['101', '010', '101'],
    email: '', email_ready: false, events: ['problems'], links: true, smtp: { host: '', port: 0, security: '', from: '' } };
  let page = {};
  globalThis.fetch = async (path, init) => {
    const method = (init && init.method) || 'GET';
    let body = {};
    if (method === 'POST') { posted.push(path + ' ' + ((init && init.body) || '')); body = { ok: true, told: 2 }; }
    else if (String(path) === '/api/notify') body = notifyBody;
    else if (String(path) === '/api/household') body = page;
    const text = JSON.stringify(body);
    return { ok: true, status: 200, headers: { get: () => 'application/json' }, json: async () => body, text: async () => text };
  };
  try {
    const box = app.notificationsSection();
    await tick();
    const ntfy = leaves(keyed(box, 'ntfy'));
    if (!/panel-abcdefghijklmnopqrstuvwxyz/.test(ntfy) || !/Open on this phone/.test(ntfy) || !walk(box).some((n) => n.tagName === 'svg')) problems.push('the topic: ' + ntfy);
    if (!/Set up the mail server below first/.test(leaves(keyed(box, 'email')))) problems.push('no mail server said: ' + leaves(keyed(box, 'email')));
    const boxes = walk(keyed(box, 'events')).filter((n) => n.tagName === 'input');
    if (boxes.length !== 2 || !boxes[0].checked || boxes[1].checked) problems.push('what to send: ' + leaves(keyed(box, 'events')));
    else {
      boxes[1].checked = true;
      for (const fn of (boxes[1]._on && boxes[1]._on.change) || []) await fn({});
      if (posted[0] !== '/api/notify {"events":["problems","requests"]}') problems.push('chosen as ' + posted.join('; '));
    }
    posted.length = 0;
    const test = walk(box).find((n) => n.tagName === 'button' && n.textContent === 'Send a test');
    await press(test); await tick();
    if (posted[0] !== '/api/notify/test {}') problems.push('the test: ' + posted.join('; '));
    if (!keyed(box, 'smtp')) problems.push('no mail server for the administrator');

    // The household page: Anna paused by her daily time asks; Sam's ask, answered by her.
    page = { you: 'Anna', status: { state: 'well', title: 'Everything at home is working' }, people: [], house: [], checked: 1, may_answer: true,
      asks: [{ id: 'k1', person: 3, name: 'Sam', state: 'open' }],
      pause: { available: true, people: [
        { id: 1, name: 'Anna', you: true, paused: { by: 'the daily internet time', allowance: true, may_resume: false }, allowance: { limit: 60, left: 0 }, devices: [] },
        { id: 3, name: 'Sam', paused: null, devices: [] }], house: [] } };
    app.adopt({ user: { username: 'anna', id: 7 }, grants: ['core.household.read', 'core.household.act'], csrf: 'stub', server: { version: 'test', uptime: 1, dev: false } });
    const main = el('div', {});
    await app.householdView(main);
    await tick();
    const anna = keyed(keyed(main, 'person-1'), 'askbtn');
    if (!anna) problems.push('no ask on her row: ' + leaves(keyed(main, 'person-1')));
    else {
      posted.length = 0;
      await press(anna); await tick();
      if (posted[0] !== '/api/household/ask {}') problems.push('asked as ' + posted.join('; '));
    }
    /* Where to ask without signing in (1.229.0): on her own row while she
     * has a daily time and isn't out of it; not on Sam's, who has none. */
    const page2 = page;
    page = JSON.parse(JSON.stringify(page2));
    page.asks = [];
    page.pause.people[0].paused = null;
    page.pause.people[0].allowance = { limit: 60, left: 50, school: 60, weekend: 60 };
    const main2 = el('div', {});
    await app.householdView(main2);
    await tick();
    if (!/Out of time on a device\? Open panel\.home\.arpa\/more on it to ask\./.test(leaves(keyed(main2, 'person-1')))) problems.push('no address on her row: ' + leaves(keyed(main2, 'person-1')));
    if (/\/more/.test(leaves(keyed(main2, 'person-3')))) problems.push('the address on Sam’s row: ' + leaves(keyed(main2, 'person-3')));
    page = page2;
    const sam = keyed(main, 'person-3');
    if (!/Sam asks for more time\|15 min\|30 min\|1 hour\|No/.test(leaves(sam))) problems.push('Sam’s ask: ' + leaves(sam));
    else {
      posted.length = 0;
      await press(keyed(sam, 'give15')); await tick();
      if (posted[0] !== '/api/household/answer {"id":"k1","answer":"give","minutes":15}') problems.push('given as ' + posted.join('; '));
    }
  } finally {
    globalThis.fetch = saved;
  }
  if (problems.length) {
    console.error('  FAIL notifications: ' + problems.join('; '));
    failed++;
  } else {
    console.log('  ok   notifications: the topic with its code, what to send chosen, a test; asking for more time, and giving 15, 30 or 60 minutes on the household page; where to ask without signing in');
  }
} catch (err) {
  console.error(`  FAIL notifications can’t be driven: ${err.stack || err.message}`);
  failed++;
}

/* The house's clock (1.207.0): a date and time said in the panel's own
 * zone, whatever the browser's -- from abroad, Activity said 15:18 beside
 * an outage "17:16 to 17:18". */
try {
  const app = await import('../web/app.js');
  const problems = [];
  app.setHouseZone('Europe/Istanbul');
  const t = Date.UTC(2026, 10, 5, 14, 18);
  if (app.dateTimeText(new Date(t)) !== '5 Nov 2026, 17:18') problems.push('date and time: ' + app.dateTimeText(new Date(t)));
  if (app.timeText(new Date(t)) !== '17:18') problems.push('time: ' + app.timeText(new Date(t)));
  // 22:30 UTC is already the next day at home.
  if (app.dateText(new Date(Date.UTC(2026, 10, 5, 22, 30))) !== '6 Nov 2026') problems.push('the day at home: ' + app.dateText(new Date(Date.UTC(2026, 10, 5, 22, 30))));
  const eve = Date.UTC(2026, 10, 5, 15, 30); // 18:30 at home
  if (app.partOfDay(new Date(eve)) !== 'Thursday evening') problems.push('part of day: ' + app.partOfDay(new Date(eve)));
  if (app.hhSeenWords(t / 1000, new Date(t + 3600e3)) !== '17:18') problems.push('seen: ' + app.hhSeenWords(t / 1000, new Date(t + 3600e3)));
  app.setHouseZone('');
  if (problems.length) {
    console.error('  FAIL the house’s clock: ' + problems.join('; '));
    failed++;
  } else {
    console.log('  ok   the house’s clock: dates and times in the panel’s zone, not the browser’s');
  }
} catch (err) {
  console.error(`  FAIL the house's clock can't be driven: ${err.stack || err.message}`);
  failed++;
}

console.log(failed ? `${failed} failure(s)` : 'module bundles: every entry point runs');
process.exit(failed ? 1 : 0);

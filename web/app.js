import { calmNumber } from './rolling.js';
import { upgradeCard, backupCard, restoreCard, errorText, stagedFrom } from './upgrade.js';
import { maintPage } from './maint.js';
import { statusPage } from './status.js';
import { brandLogo } from './brand.js';
import { peer, at } from './peer.js';
import { speedPage } from './speed.js';

/* panel -- core shell
 *
 * No framework yet, and no build step. Modules will ship their own ES modules
 * that this file imports on demand; adding Lit before there is a module to
 * render would be a dependency bought on speculation.
 *
 * Nothing here uses innerHTML. Every value that reaches the DOM is set with
 * textContent, so a hostname or an audit detail cannot become markup.
 */

const state = {
  user: null,
  grants: [],
  csrf: null,
  server: null,
  view: 'home',
  stream: null,
  modules: [],
  cleanup: null,   // teardown for the view currently mounted
};

/* --- dom ---------------------------------------------------------------- */

function el(tag, props, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (k === 'class') n.className = v;
    else if (k === 'text') n.textContent = v;
    else if (k.startsWith('on')) n.addEventListener(k.slice(2), v);
    /* style goes through the CSSOM, never onto the element as an attribute.
     *
     * The panel's Content-Security-Policy is "style-src 'self'" with no
     * unsafe-inline, so a style attribute is dropped by the browser without a
     * word to anybody: setting one produces markup that looks right in the
     * source and does nothing on the page. That is how every gauge on the
     * front page drew full width whatever its number was -- the width was
     * computed correctly and then discarded.
     *
     * Assigning through element.style is a script writing to the CSSOM, which
     * the same policy allows, so this is the form that works. */
    else if (k === 'style') {
      if (typeof v === 'string') {
        for (const decl of v.split(';')) {
          const i = decl.indexOf(':');
          if (i > 0) n.style.setProperty(decl.slice(0, i).trim(), decl.slice(i + 1).trim());
        }
      } else if (v) {
        for (const [prop, val] of Object.entries(v)) n.style.setProperty(prop, val);
      }
    }
    else if (v !== null && v !== undefined && v !== false) n.setAttribute(k, v === true ? '' : v);
  }
  for (const kid of kids.flat()) {
    if (kid === null || kid === undefined || kid === false) continue;
    n.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
  }
  return n;
}

const clear = (n) => { while (n.firstChild) n.removeChild(n.firstChild); return n; };

/* Updating a list in place instead of rebuilding it.
 *
 * Every paint in this panel was clear() followed by append(), running on a
 * five-second sample. That is one strategy -- throw it away and build it again
 * -- and it is the cause of a family of faults that have been fixed one at a
 * time: text typed into a search box disappearing, an editor destroyed under
 * somebody using it, rows flickering, the scroll position jumping while
 * somebody reaches for a button. Each was patched where it appeared. This is
 * the thing they all share.
 *
 * `keyOf` names a row: the address for a connection, the id for a rule. A row
 * whose key is still present keeps its element, so the browser keeps its focus,
 * its selection and its place on the page. `render` is called for a new row;
 * `update` is called for one that already exists, and is where a changing
 * figure is written. Order is applied last, and only where it differs.
 *
 * Not a framework. Around fifty lines and no build step, which is what this
 * panel's front end is and should stay.
 */
function keyedList(container, items, keyOf, render, update) {
  const existing = new Map();
  for (const node of Array.from(container.children)) {
    const k = node.dataset ? node.dataset.key : null;
    if (k === null || k === undefined) {
      // Something not managed by this list, left over from an older paint.
      container.removeChild(node);
    } else {
      existing.set(k, node);
    }
  }

  const wanted = [];
  for (const item of items) {
    const key = String(keyOf(item));
    let node = existing.get(key);
    if (node) {
      existing.delete(key);
      if (update) update(node, item);
    } else {
      node = render(item);
      node.dataset.key = key;
      /* A new node is updated too.
       *
       * render() builds the shell and update() fills it in, which is the
       * split that lets a row keep its element across a sample. But a row
       * that has just been created has never been filled, so calling only
       * render() left every row on the first paint empty -- and correct on
       * the second, five seconds later. That is exactly what "the page
       * takes five seconds" turned out to be: not a slow request, a row
       * that was not drawn until the poll came round again.
       *
       * Callers that build a complete node in render() are unaffected:
       * update() sets the same values a second time. */
      if (update) update(node, item);
    }
    wanted.push(node);
  }

  // Whatever is left had its row removed from the data.
  for (const node of existing.values()) container.removeChild(node);

  /* Placed only where the order actually differs.
   *
   * Re-appending every node in turn would work and would also move every
   * element on every sample, which is the rebuild this exists to avoid: moving
   * a node blurs an input inside it. */
  let i = 0;
  for (const node of wanted) {
    const at = container.children[i];
    if (at !== node) container.insertBefore(node, at || null);
    i++;
  }
  return container;
}

/* Whether a payload is worth repainting for at all.
 *
 * Most samples change two numbers and nothing else. Comparing what arrived
 * with what was drawn costs one JSON round trip and skips the whole paint when
 * they match, which is the common case on an idle machine.
 */
function changedFrom(previous, next) {
  const a = JSON.stringify(next);
  return a === previous ? null : a;
}
const can = (perm) => state.grants.some((g) => matchGrant(g, perm));

/* Mirrors internal/rbac: '*' covers one segment, trailing '**' covers the rest. */
function matchGrant(grant, perm) {
  const g = grant.split('.'), p = perm.split('.');
  for (let i = 0; i < g.length; i++) {
    if (g[i] === '**') return i === g.length - 1 && p.length > i;
    if (i >= p.length) return false;
    if (g[i] !== '*' && g[i] !== p[i]) return false;
  }
  return g.length === p.length;
}

/* --- api ---------------------------------------------------------------- */

/* A button that says it is working.
 *
 * Defined here rather than inside moduleCtx because the shell's own pages need
 * it too -- the pending band's Keep and Roll back, and changing a display
 * name. A second copy for the shell would be a second place for the busy state
 * to be got wrong.
 */
function busyButton(label, run, opts = {}) {
  const b = el('button', { class: 'btn ' + (opts.class || ''), text: label });
  b.addEventListener('click', async () => {
    if (b.disabled) return;
    const was = b.textContent;
    b.disabled = true;
    b.classList.add('busy');
    b.textContent = opts.busy || was;
    try {
      await run();
    } finally {
      // Restored even when it threw: a button stuck in its busy state is worse
      // than the wait it was reporting.
      b.classList.remove('busy');
      b.textContent = was;
      b.disabled = false;
    }
  });
  return b;
}

export async function api(path, opts = {}) {
  const headers = { Accept: 'application/json', ...(opts.headers || {}) };
  if (opts.body !== undefined) headers['Content-Type'] = 'application/json';
  if (state.csrf && opts.method && opts.method !== 'GET') headers['X-CSRF-Token'] = state.csrf;

  /* To the panel being managed, unless it is this panel's own business
   * (opts.here): peer.js (1.114.0). */
  const { here, signIn, ...rest } = opts;
  const res = await fetch(here ? path : at(path, opts.method), {
    ...rest,
    headers,
    credentials: 'same-origin',
    body: opts.body === undefined ? undefined : JSON.stringify(opts.body),
  });

  /* A 401 means the session is gone, whatever the shell currently thinks.
   *
   * This was guarded by `state.user`, so it only fired while the page
   * still believed somebody was signed in. Once that was cleared -- or if
   * the session died before a user had been recorded -- every poll 401'd
   * in a loop for ever with nothing on screen saying so, and each page
   * showed its own empty state instead.
   *
   * On a real machine that read as a VPN tunnel that had vanished: the
   * page polling every eight seconds, getting 401, catching it as an
   * ordinary failure, and reporting "No tunnel yet" beside a tunnel that
   * was up and carrying traffic. An hour went into the tunnel before
   * anybody looked at the status code.
   *
   * signedOut() clears state and shows the sign-in view; calling it twice
   * costs a redraw and nothing else, which is a far better failure than
   * an invisible loop.
   */
  /* Except signing in itself (1.152.1): there a 401 is the answer -- a
   * code wanted, a wrong password -- not a session gone. Taken as one, the
   * form was drawn again, empty, and its code field never appeared: the
   * operator, the first to set up a second factor from the page, could
   * not sign in, and a wrong password was never said to be wrong. */
  if (res.status === 401 && !signIn) {
    let gone = {};
    try { gone = JSON.parse(await res.text()); } catch { /* said as expired */ }
    const code = gone.error && gone.error.code;
    // From outside without a second factor (1.151.1): why, not just the form again.
    signedOut(code === 'second_factor_needed' ? errorText(gone, '') : undefined);
    throw new Error('session expired');
  }
  const text = await res.text();
  /* Not JSON -- a plain "404 page not found" from something in between, or
   * another panel too old to know the request (1.114.1): said as it came,
   * not as a JSON.parse error nobody can act on. */
  let data;
  try {
    data = text ? JSON.parse(text) : {};
  } catch {
    const e = new Error(`the panel answered ${res.status}: ${text.trim().split('\n')[0].slice(0, 200)}`);
    e.code = 'not_json';
    throw e;
  }
  if (!res.ok) {
    /* Both shapes, read by errorText in upgrade.js -- see the comment there.
     *
     * It used to be read here and nowhere else, which is how the two fetch
     * calls in upgrade.js each got it wrong independently and put
     * [object Object] on the page. One reader now. */
    const e = new Error(errorText(data, `request failed (${res.status})`));
    e.hint = data.error && data.error.hint;
    e.code = data.error && data.error.code;
    throw e;
  }
  return data;
}

/* --- sign in ------------------------------------------------------------ */

// codeDigits is an authenticator code as typed or pasted: its digits alone ("123 456" is 123456).
export function codeDigits(v) {
  return String(v || '').replace(/\D/g, '');
}

export function signInView(message) {
  /* Two steps (1.152.2): the account and its password, then -- for an
   * account with a second factor -- the code alone. The code was asked
   * for in the error box, in red, under the two fields already accepted
   * (the operator: "It works, but doesn't look really good"): the next
   * step said as a failure. */
  let needsTOTP = false;
  const errBox = el('div');
  const user = el('input', { type: 'text', name: 'username', autocomplete: 'username', autofocus: true });
  const pass = el('input', { type: 'password', name: 'password', autocomplete: 'current-password' });
  /* No length limit (1.153.1): an authenticator copies "123 456", and a
   * field of six characters kept "123 45" of it -- so the code could not
   * be pasted. The digits are taken from whatever comes. */
  const totp = el('input', { type: 'text', name: 'totp', autocomplete: 'one-time-code', inputmode: 'numeric',
    class: 'signin-code', 'aria-label': 'authenticator code' });
  const userField = el('div', { class: 'field' }, el('label', { class: 'lbl', text: 'username' }), user);
  const passField = el('div', { class: 'field' }, el('label', { class: 'lbl', text: 'password' }), pass);
  const stepNote = el('p', { class: 'signin-step' });
  const back = el('button', { type: 'button', class: 'btn quiet signin-back', text: 'Use a different account',
    onclick: () => step(false) });
  const totpField = el('div', { class: 'field' }, stepNote, totp);
  const submit = el('button', { class: 'btn primary', type: 'submit', text: 'Sign in' });

  function step(code) {
    needsTOTP = code;
    totpField.hidden = back.hidden = !code;
    userField.hidden = passField.hidden = code;
    clear(errBox);
    if (code) {
      stepNote.textContent = 'Enter the 6-digit code from your authenticator for ' + user.value.trim() + '.';
      totp.value = '';
      submit.textContent = 'Verify';
      totp.focus && totp.focus();
    } else {
      pass.value = '';
      submit.textContent = 'Sign in';
      user.focus && user.focus();
    }
  }
  step(false);

  function showError(err) {
    clear(errBox).append(el('div', { class: 'err' },
      el('span', { text: err.message }),
      err.hint ? el('span', { class: 'hint', text: err.hint }) : null));
  }

  const form = el('form', {
    onsubmit: async (ev) => {
      ev.preventDefault();
      submit.disabled = true;
      clear(errBox);
      try {
        const body = { username: user.value.trim(), password: pass.value };
        if (needsTOTP) body.totp = codeDigits(totp.value);
        const out = await api('/api/session', { method: 'POST', body, signIn: true });
        adopt(out);
        /* Kept for the next screen only, when this account has to choose
         * a new password: asking for the one just typed again would be a
         * form that exists to annoy (1.92.2). */
        justSignedInWith = out.user && out.user.must_change_password ? pass.value : '';
        await loadHomePanels(); // the switcher's panels (1.114.0)
        if (location.hash === '#account') state.view = viewFromHash(); // an email's link, signed in on the way
        render();
        if (!(out.user && out.user.must_change_password)) openWantedAccount();
      } catch (err) {
        submit.disabled = false;
        if (err.code === 'totp_required') {
          // The next step, not a failure: said as a step.
          step(true);
          return;
        }
        if (err.code === 'totp_invalid' || err.code === 'totp_used') {
          showError(err);
          totp.value = '';
          totp.focus && totp.focus();
          return;
        }
        // Anything else -- a wrong password, a lock -- belongs to the first step.
        if (needsTOTP) step(false);
        showError(err);
        pass.select && pass.select();
      }
    },
  },
    el('div', { class: 'signin-brand' }, el('h1', {}, brandLogo())),
    errBox,
    userField,
    passField,
    totpField,
    submit,
    back);

  const say = (m) => { if (m) clear(errBox).append(el('div', { class: 'err' }, el('span', { text: m }))); };
  say(message);
  const node = el('div', { class: 'signin' }, form);
  node.say = say;
  return node;
}

/* --- a new password, before anything else ------------------------------
 *
 * An account still using the password the panel ships with -- the live
 * image's `admin` / `panel`, carried onto a disk by an install -- may sign
 * in and do nothing else until it has chosen another (1.92.2). The server
 * refuses every other request with password_change_required; this is the
 * screen that says so and offers the one thing that is allowed.
 *
 * Shown instead of the frame, from render(), so a reload lands here too.
 */
let justSignedInWith = '';

export function newPasswordView() {
  const errBox = el('div');
  const current = el('input', { type: 'password', autocomplete: 'current-password' });
  const next = el('input', { type: 'password', autocomplete: 'new-password', autofocus: true });
  const again = el('input', { type: 'password', autocomplete: 'new-password' });
  const known = justSignedInWith;
  const currentField = el('div', { class: 'field' },
    el('label', { class: 'lbl', text: 'current password' }), current);
  currentField.hidden = !!known;
  const submit = el('button', { class: 'btn primary', type: 'submit', text: 'Set password' });

  const form = el('form', {
    onsubmit: async (ev) => {
      ev.preventDefault();
      clear(errBox);
      if (next.value !== again.value) {
        errBox.append(el('div', { class: 'err', text: 'The two new passwords don’t match.' }));
        return;
      }
      submit.disabled = true;
      try {
        await api('/api/session/password', { method: 'POST',
          body: { current: known || current.value, new: next.value } });
        justSignedInWith = '';
        adopt(await api('/api/session'));
        render();
      } catch (err) {
        errBox.append(el('div', { class: 'err' },
          el('span', { text: err.message }),
          err.hint ? el('span', { class: 'hint', text: err.hint }) : null));
        submit.disabled = false;
        /* A wrong current password is the likely failure after a reload;
         * show the field rather than keep failing without it. */
        if (err.code === 'bad_credentials') currentField.hidden = false;
      }
    },
  },
    el('div', { class: 'signin-brand' }, el('h1', {}, brandLogo())),
    el('p', { class: 'lede', text: 'This account still uses the password panel comes with, '
      + 'which anyone can look up. Choose a new one to carry on.' }),
    errBox,
    currentField,
    el('div', { class: 'field' }, el('label', { class: 'lbl', text: 'new password' }), next),
    el('div', { class: 'field' }, el('label', { class: 'lbl', text: 'new password again' }), again),
    submit,
    el('button', { class: 'btn quiet', type: 'button', text: 'Sign out',
      onclick: async () => {
        try { await api('/api/session', { method: 'DELETE' }); } finally { signedOut(); }
      } }));
  return el('div', { class: 'signin' }, form);
}

/* The version this page loaded with, kept from the first answer the server
 * gave and never updated afterwards.
 *
 * The panel is a page people leave open. Module code is fetched once when the
 * tab starts and lives as long as the tab does; the version badge is fetched
 * from the server and is current. So after an upgrade an open tab shows the
 * new number beside the old code, which does not look like a stale page -- it
 * looks like a feature that half works, and the half that is missing is
 * whatever the upgrade added. A whole round went into diagnosing one instance
 * of that.
 *
 * The page cannot reload itself: somebody may be halfway through typing a
 * ruleset or watching a rollback count down, and throwing that away to pick up
 * a cosmetic change would be worse than the staleness. So it says so, and they
 * choose when.
 */
let loadedVersion = null;

/* Exported so a test can sign a user in.
 *
 * Branches gated on a permission were the one thing the view-running
 * check at 1.36.3 could not reach: the stub has no grants, so
 * `can('panel.admin')` is false and the upgrade card is never built --
 * which is exactly where a bare `null` shipped to a user for the third
 * time at 1.37.3.
 *
 * `adopt` is what the sign-in path already calls with the server's
 * answer. Handing it a synthetic one is the same door, not a new one.
 */
export function adopt(out) {
  state.user = out.user;
  state.grants = out.grants || [];
  state.csrf = out.csrf;
  if (out.server) state.server = out.server;
  // The house's clock (1.207.0): every date and time is said in it.
  if (out.server && out.server.zone && !peer.fp) setHouseZone(out.server.zone);
  /* Another panel's version is not this page's to compare (1.114.0). */
  if (out.server && out.server.version && !peer.fp) {
    if (loadedVersion === null) loadedVersion = out.server.version;
    else if (out.server.version !== loadedVersion) showUpgradeNotice(out.server.version);
  }
}

/* Said once, and not dismissible.
 *
 * Dismissing it would leave somebody running old code with nothing on screen
 * saying so, which is the state this exists to end. It goes away when the page
 * is reloaded, because that is when it stops being true.
 */
function showUpgradeNotice(to) {
  if (document.getElementById('upgraded')) return;
  const bar = el('div', { class: 'upgraded', id: 'upgraded' },
    el('span', { text: `panel was updated to ${to} while this page was open. `
      + `This page still runs ${loadedVersion}, so parts of it may be out of date.` }),
    el('button', { class: 'btn quiet', text: 'Reload', onclick: () => location.reload() }));
  document.body.append(bar);
}

/* The overview card reads state.server, which the heartbeat keeps current. */

/* Signed out -- by the button, or a session gone (1.168.0). The page's
 * own timers and the band's poll stop with it: left running, each of
 * their requests came back 401 and drew the form again, so what somebody
 * was typing vanished every few seconds until the page was reloaded. And
 * a form already showing is kept as it is, its message said in it. */
let signInNode = null;
export function signedOut(message) {
  state.user = null; state.grants = []; state.csrf = null;
  peer.fp = ''; peer.name = ''; peer.host = '';
  homePanels = null;
  if (state.stream) { state.stream.stop(); state.stream = null; }
  if (state.cleanup) { try { state.cleanup(); } catch { /* the page going away */ } state.cleanup = null; }
  stopPendingBand();
  closeDrawer();
  const root = document.getElementById('root');
  if (signInNode && root.children[0] === signInNode) {
    signInNode.say(message);
    return;
  }
  signInNode = signInView(message);
  clear(root).append(signInNode);
}

/* --- managing another panel (1.114.0; decisions 89-92) ------------------ */

/* This panel's name and the panels sharing accounts with it: the ones the
 * switcher offers. Asked of this panel, whichever is being managed; null
 * for an account that may not read Panels, or before it has answered. */
let homePanels = null;

/* A paired panel's host, for what is opened on it or said about it: a
 * panel reached through the relay (1.151.0) by its name. */
export function peerHost(address) {
  const a = String(address || '');
  if (a.startsWith('relay:')) return a.slice(6);
  return a.replace(/:\d+$/, '').replace(/^\[|\]$/g, '');
}

// Where a panel is, as a person reads it: an address, or through the relay.
export function peerWhere(address) {
  return String(address || '').startsWith('relay:') ? 'through the relay' : (address || '');
}

export async function loadHomePanels() {
  try {
    const f = await api('/api/fleet', { here: true });
    homePanels = { self: f.self.name, others: fleetCount(f), peers: (f.paired || []).filter((p) => p.share === 'accounts')
      .map((p) => ({ fp: p.fingerprint, name: p.name, manage: Boolean(p.can_manage), version: p.version || '',
        host: peerHost(p.address) })) };
  } catch {
    homePanels = null;
  }
}

const PEER_KEY = 'panel.managing';
function rememberPeer() {
  try {
    if (peer.fp) sessionStorage.setItem(PEER_KEY, peer.fp);
    else sessionStorage.removeItem(PEER_KEY);
  } catch { /* a tab that can’t remember starts at this panel */ }
}

/* switchPanel makes the page another panel's, or this one's again (fp
 * empty): its session there (the same account, with that panel's
 * permissions), its menu and its pages. This panel's CSRF token stays:
 * it is this panel that checks it. */
async function switchPanel(fp, view) {
  const target = fp && homePanels ? homePanels.peers.find((p) => p.fp === fp) : null;
  /* Asked before anything changes (review, 1.114.0): until it answers the
   * page is still the old panel's, and its polls and buttons must go on
   * going there, not to the panel being switched to. */
  let who;
  try {
    who = await api(target ? '/peer/' + target.fp + '/api/session' : '/api/session', { here: true });
  } catch (err) {
    alertBar((target ? target.name : 'This panel') + ' couldn’t be opened: ' + (err.message || err));
    return;
  }
  const csrf = state.csrf;
  if (state.cleanup) { try { state.cleanup(); } catch { /* the page going away */ } state.cleanup = null; }
  if (state.stream) { state.stream.stop(); state.stream = null; }
  peer.fp = target ? target.fp : '';
  peer.name = target ? target.name : '';
  peer.host = target ? target.host : '';
  adopt({ ...who, csrf });
  state.modules = [];
  refreshModules();
  rememberPeer();
  buildFrame();
  state.view = view || 'home';
  if (location.hash !== '#' + state.view) location.hash = '#' + state.view;
  render();
}

// A line at the top saying something went wrong switching.
function alertBar(text) {
  const bar = el('div', { class: 'upgraded peer-alert' }, el('span', { text }),
    el('button', { class: 'btn quiet', text: 'Close', onclick: () => bar.remove() }));
  document.body.append(bar);
}

/* The switcher beside the logo: this panel, and those sharing accounts
 * with it. Nothing for an account that has none to choose from. */
function panelSwitcher() {
  if (!homePanels || !homePanels.peers.length) return null;
  const pick = el('select', { class: 'switcher', 'aria-label': 'The panel to manage' },
    el('option', { value: '', text: homePanels.self + ' (this panel)' }),
    /* One too old to be managed is listed, and says why it cannot be
     * chosen (1.114.1). */
    ...homePanels.peers.map((p) => el('option', { value: p.fp, disabled: !p.manage && p.fp !== peer.fp,
      text: p.manage ? p.name : p.name + ' (needs 1.114.1' + (p.version ? ', has ' + p.version : '') + ')' })));
  pick.value = peer.fp;
  pick.onchange = () => switchPanel(pick.value);
  return pick;
}

/* Said plainly while another panel is managed: where a change lands. */
function peerBand() {
  if (!peer.fp) return null;
  const home = homePanels ? homePanels.self : 'this panel';
  return el('div', { class: 'peer-band', role: 'status' },
    el('span', { text: 'You’re managing ' + peer.name + ', through ' + home + '. Anything you change here changes on '
      + peer.name + '.' }),
    el('button', { class: 'btn quiet', type: 'button', text: 'Back to ' + home,
      onclick: () => switchPanel('') }));
}

/* --- frame -------------------------------------------------------------- */

/* Navigation is grouped by what a thing manages, not by how the panel is put
 * together. "Modules" was a heading describing our own architecture: whether
 * the firewall page is served by a separate daemon under its own account is
 * true, load-bearing, and none of the reader's business while they are looking
 * for the firewall.
 *
 * A section comes from the manifest, so installing a module places it without
 * the shell knowing anything about it. */
const VIEWS = [
  { id: 'home',     label: 'Home',     perm: null,               group: 0, order: 0,
    hint: 'How things are, in a sentence.' },
  /* Panels (1.101.0; design/appliances.md, decision 45): the other panels
   * on this network, and pairing with them. At the top, after Home: it is
   * about the whole set of devices, not this one. */
  /* Fleet (1.179.0; decisions 347-349): how every panel is, once there
   * is another; Panels, below, is pairing with them. */
  /* Fleet left the menu at 1.202.0 (decision 412): its cards are at the
   * top of Other panels, and a line each on Home; #fleet opens Other panels. */
  { id: 'panels',   label: 'Panels',   perm: 'core.fleet.read',  group: 0, order: 1,
    hint: 'The other panels: how each is, and pairing with them.', find: ['Pair a panel', 'Paired panels', 'Other panels\u2019 status', 'Fleet'] },
  /* Household (1.125.0; decisions 145-151): the simple page for the people
   * who live here. The household role sees it alone, with no menu
   * (householdOnly); an administrator finds it here, to see what they see. */
  { id: 'household', label: 'Household', perm: 'core.household.read', group: 0, order: 2,
    hint: 'Pausing, schedules and internet time, for the people at home.',
    find: ['Pause', 'Pause schedules', 'Daily internet time', 'Restart the internet connection'] },
  /* Reading before administering.
   *
   * Accounts was first in this group because it was written first. Logs
   * and Audit are what somebody opens when something is wrong, which is
   * most of the reason to come here at all; Accounts is set up once and
   * then left. The user put Logs above Accounts and was right.
   *
   * System stays first: it is at order 10 from its manifest, and "how is
   * the machine" precedes anything else in this group.
   */
  /* Wi-Fi speed (1.220.0): how fast this device reaches the panel, under
   * Network beside the Access points (46). For whoever may see the
   * household, as the app's button is. */
  { id: 'speed', label: 'Wi-Fi speed', perm: 'core.household.read', group: 1, order: 47,
    hint: 'How fast this device reaches the panel, over its Wi-Fi.', find: ['Speed test', 'Test the Wi-Fi', 'Wi-Fi speed'] },
  { id: 'accounts', label: 'Accounts', perm: 'core.user.read',   group: 4, order: 32,
    hint: 'Who can sign in, and what each may do.', find: ['Add an account', 'Second factor', 'Password'] },
  /* Maintenance came back at 1.65.0, as the note left here in 0.98.0 said
   * it would: it was removed because everything on it was OpenBSD and
   * backup was never built, and it returns now that upgrade, rollback and
   * backup all exist.
   *
   * It exists because About had become the page where operations went for
   * want of anywhere better -- device facts, the version, the upgrade
   * machinery and a backup form on one page, which is three subjects and
   * an identity card. About answers "what is this"; Maintenance answers
   * "what can I do to it". Restore and factory reset land here too.
   *
   * After Accounts and before About: things done to the machine, then the
   * machine's own description last. */
  { id: 'maint',    label: 'Maintenance', perm: 'panel.admin',   group: 4, order: 36,
    hint: 'Updates, reaching it from outside, and backups.',
    find: ['Install a version', 'Go back to the previous version', "Debian's updates", 'Its name',
      'Certificate', 'Relay', 'Blocked addresses', 'Backup', 'Restore'] },
  /* Modules (1.92.0): what this device does, and switching it. After
   * Maintenance, which it resembles -- things done to the machine -- and
   * before About. Readable by anyone who can see the module list; the
   * buttons are for panel.admin. */
  { id: 'modules',  label: 'Modules',  perm: 'core.module.read', group: 4, order: 34,
    hint: 'What this machine does, switched on and off.', find: ['Switch a module on or off', 'Install a module'] },
  /* Logs and Audit are one page since 1.93.1, Activity, with a tab each:
   * what the machine said, and who changed what. Shown to anyone who may
   * read either; each tab only to those who may read it. */
  { id: 'activity', label: 'Activity', perm: null, anyPerm: ['core.log.read', 'core.audit.read', 'core.activity.read'],
    group: 4, order: 20, hint: 'What happened, and who changed what.', find: ['Logs', 'Audit', 'Recent'] },
  /* About left the menu at 1.93.1: the version badge in the header opens
   * it, which is where people look for what version this is. */
];

/* The menu's sections (1.93.1), named by what somebody does there rather
 * than by how the panel is built. A module says which it belongs in, in
 * its manifest's nav.section; the shell knows the order and the names.
 * A section with no module on draws nothing. A section
 * nobody knows goes under Network, which is where every module went
 * before sections existed. See design/appliances.md, decision 10. */
const SECTIONS = { network: 1, storage: 2, apps: 3, device: 4 };
const sectionOf = (nav) => SECTIONS[(nav && nav.section) || ''] || SECTIONS.network;

/* Pages that live inside another's menu entry: its tabs. The entry they
 * belong to is the one lit in the menu while they show. */
/* m/local (1.158.0): the old DNS & DHCP page, under Settings with the
 * new menu, where DNS and DHCP are. */
const VIEW_PARENT = { logs: 'activity', audit: 'activity', recent: 'activity', fleet: 'panels' };

/* A page with what it should open at (1.120.0): "audit/123" is the Audit
 * tab at entry 123, "recent/45" the Recent tab at moment 45. A module's
 * page keeps its whole name ("m/net"). */
export function viewBase(view) {
  const v = String(view || '');
  return v.startsWith('m/') ? v : v.split('/')[0];
}
const viewArg = (view) => {
  const v = String(view || '');
  return v.startsWith('m/') || !v.includes('/') ? '' : v.slice(v.indexOf('/') + 1);
};

/* The frame is built once. Navigating replaces the contents of main and
 * nothing else: rebuilding it would discard the tape's scrollback and reset
 * its status text, with no reconnection to put either back. */
/* A page's tabs on a phone (1.175.0, decision 327): the row runs off the
 * side, so it says so -- its edge fades where there are more -- and the
 * open tab is brought into view, wherever the page opened. */
export function tabStripEdges(strip) {
  const more = [];
  if (strip.scrollLeft > 1) more.push('left');
  if (strip.scrollLeft + strip.clientWidth < strip.scrollWidth - 1) more.push('right');
  strip.dataset.more = more.join(' ');
}

export function showOpenTab(strip) {
  const tab = strip.querySelector('[aria-selected="true"]');
  if (!tab) return;
  const left = tab.offsetLeft - strip.offsetLeft;
  if (left < strip.scrollLeft) strip.scrollLeft = left;
  else if (left + tab.offsetWidth > strip.scrollLeft + strip.clientWidth) strip.scrollLeft = left + tab.offsetWidth - strip.clientWidth;
  tabStripEdges(strip);
}

const watchedStrips = new WeakSet();
export function watchTabStrips(main) {
  if (!main || typeof MutationObserver === 'undefined') return;
  const take = (strip) => {
    if (!watchedStrips.has(strip)) {
      watchedStrips.add(strip);
      strip.addEventListener('scroll', () => tabStripEdges(strip), { passive: true });
    }
    showOpenTab(strip);
  };
  window.addEventListener('resize', () => main.querySelectorAll('.ptabs').forEach((s) => tabStripEdges(s)));
  new MutationObserver((changes) => {
    for (const c of changes) {
      if (c.type === 'attributes') {
        const strip = c.target.closest && c.target.closest('.ptabs');
        if (strip) take(strip);
        continue;
      }
      for (const n of c.addedNodes) {
        if (n.nodeType !== 1) continue;
        if (n.matches('.ptabs')) take(n);
        n.querySelectorAll('.ptabs').forEach(take);
      }
    }
  }).observe(main, { childList: true, subtree: true, attributes: true, attributeFilter: ['aria-selected'] });
}

export function buildFrame() {
  const root = clear(document.getElementById('root'));

  const rail = el('nav', { class: 'rail' });
  buildRail(rail);

  /* FILTERED, because this is the DOM's append and not el().
   *
   * el() drops a null child; `ParentNode.append` stringifies one, so a
   * null anywhere in this list becomes the text "null" on the page.
   * `tapeView()` returns null on every machine that is not in dev mode
   * -- which is every appliance -- and that is precisely what shipped:
   * the word "null" at the foot of every page, found by a user in a
   * screenshot. The third time a bare null has reached somebody that way.
   *
   * Filtering the whole list rather than that one entry, so anything
   * optional added here later is covered without somebody remembering.
   */
  root.append(...[
    el('header', { class: 'top' },
      /* The logo, small cut, at 22px (1.105.0; design/brand). */
      brandLogo({ small: true }),
      panelSwitcher(),
      /* The version, and the way to About since it left the menu (1.93.1):
       * the badge is where people look to see what they are running. */
      state.server ? el('a', { class: 'ver', href: '#about',
        title: 'About this panel', 'aria-label': 'About this panel, version ' + state.server.version,
        text: state.server.version }) : null,
      el('span', { class: 'spacer' }),
      /* The search, on a phone, where the rail and its search are not (1.154.0). */
      el('button', { type: 'button', class: 'findtop', 'aria-label': 'Search', title: 'Search',
        hidden: householdOnly(), onclick: () => openFind() }, tabIcon('find')),
      /* Your account: the name; on a phone, where there is no room for it,
       * the initial in a circle (1.205.1: the operator's "how do I click on
       * the user logged in name in the top as it is not there?"). */
      el('button', { type: 'button', class: 'who', title: 'Your account',
        'aria-label': 'Your account, ' + (state.user.display_name || state.user.username), onclick: yourAccountDrawer },
        el('span', { class: 'whoname', text: state.user.display_name || state.user.username }),
        el('span', { class: 'whoinit', 'aria-hidden': 'true', text: (state.user.display_name || state.user.username || '?').charAt(0).toUpperCase() })),
      el('button', {
        class: 'btn quiet signout', text: 'Sign out',
        onclick: async () => { try { await api('/api/session', { method: 'DELETE' }); } finally { signedOut(); } },
      })),
    peerBand(),
    el('div', { class: 'live-band', hidden: true }),
    el('div', { class: 'restart-band', hidden: true, role: 'status' }),
    el('div', { class: 'pending-band' }),
    /* The Settings list beside a page that is in it (1.154.0). */
    el('div', { class: 'body' }, rail, el('nav', { class: 'subrail', 'aria-label': 'Settings', hidden: true }),
      el('main', { class: 'main' })),
    /* A tab bar on a phone, where the hamburger was: the four entries,
     * one tap each; Settings holds the rest. */
    el('nav', { class: 'tabs' }),
    el('div', { class: 'drawer-scrim', onclick: closeDrawer }),
    el('div', { class: 'drawer-panel' },
      el('div', { class: 'drawer-head' },
        el('h3', { class: 'drawer-title' }),
        el('button', { class: 'drawer-close', text: '\u2715', 'aria-label': 'Close',
          onclick: closeDrawer })),
      el('div', { class: 'drawer-body' })),
    tapeView(),
  ].filter((n) => n !== null && n !== undefined && n !== false));
  watchTabStrips(root.querySelector('.main'));
  /* Turned from a phone to wide or back: the menu has five or six. */
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    const mq = window.matchMedia(PHONE_BAR);
    if (mq.addEventListener) mq.addEventListener('change', () => { buildRail(); buildTabs(); markMenu(); });
  }

  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') closeDrawer();
  });

  bindFindKey();
  startPendingBand();
  startLiveBand();
  resumeRestart();
  followModules();
}

/* A module enabled or disabled anywhere -- another tab, another person --
 * rebuilds this page's menu (1.92.0). loadModules redraws the rail and the
 * tabs only when the list actually changed. Once per page load: the frame is
 * rebuilt on every sign-in and the listener must not be added each time. */
let followingModules = false;
function followModules() {
  if (followingModules) return;
  followingModules = true;
  onEvent('core.modules', () => { loadModules(); });
}

/* --- drawer -----------------------------------------------------------
 *
 * The one place editing happens now, at every width: a module hands this a
 * title and a function to build the body, rather than growing its own card
 * inline or writing its own overlay. build(body) may return a cleanup
 * function -- a listener it registered, a timer it started -- run when the
 * drawer closes by any route: the X, the scrim, Escape, or another drawer
 * opening on top of it. Only one is ever open; opening a second closes the
 * first rather than stacking.
 */
let drawerCleanup = null;

function openDrawer(title, build) {
  closeDrawer();
  const titleEl = document.querySelector('.drawer-title');
  const body = clear(document.querySelector('.drawer-body'));

  /* Conditional children are dropped, not stringified.
   *
   * el() filters falsy children, so `cond ? el(...) : null` is the
   * ordinary way to write an optional element everywhere else in the
   * panel. The drawer body is a raw DOM node, whose native append turns
   * null into the *text* "null" -- which is exactly what appeared at the
   * top of the interface editor.
   *
   * Patched here rather than at each call site: the next person to write
   * a conditional child in a drawer will write it the way the rest of the
   * panel works, and should be right.
   */
  const nativeAppend = body.append.bind(body);
  body.append = (...kids) => nativeAppend(...kids.filter(Boolean));
  if (titleEl) titleEl.textContent = title;
  document.body.classList.add('drawer-open');
  const teardown = build(body);
  drawerCleanup = typeof teardown === 'function' ? teardown : null;
}

function closeDrawer() {
  if (!document.body.classList.contains('drawer-open')) return;
  document.body.classList.remove('drawer-open');
  if (drawerCleanup) {
    try {
      drawerCleanup();
    } catch {
      /* a teardown that throws must not stop the drawer from closing */
    }
    drawerCleanup = null;
  }
}

/* --- help ---------------------------------------------------------------
 *
 * The ? beside a page's heading (1.171.0; design/appliances.md, decision
 * 302): that page's part of the manual, in the drawer, with a link to the
 * whole page. The manual is this panel's own, at /docs (scripts/site.mjs
 * makes it from docs/ and man/), and help.json is each page's lead and
 * sections as plain words -- drawn here with el(), so nothing from the
 * manual is put into the page as markup. Asked once a page load; a panel
 * managed through this one gets this panel's manual.
 */
let helpTopics = null;
export function helpTopicsFetch() {
  if (!helpTopics) {
    // Kept only when it came: a failed ask is asked again at the next ?.
    helpTopics = fetch('/docs/help.json', { cache: 'no-cache' })
      .then((r) => { if (!r || !r.ok) throw new Error('no manual'); return r.json(); })
      .then((j) => { if (!j || !j.topics) throw new Error('not the manual\u2019s help'); return j.topics; })
      .catch(() => { helpTopics = null; return {}; });
  }
  return helpTopics;
}

// helpBody draws one topic: its lead, its sections as links, the whole page.
export function helpBody(t) {
  const box = el('div', { class: 'helpbody' });
  let list = null;
  for (const b of t.lead || []) {
    if (b.item !== undefined) {
      if (!list) { list = el('ul', { class: 'helplist' }); box.append(list); }
      list.append(el('li', { text: b.item }));
    } else {
      list = null;
      box.append(el('p', { class: 'helptext', text: b.text }));
    }
  }
  if ((t.sections || []).length) {
    box.append(el('p', { class: 'helphead', text: 'On this page' }),
      el('ul', { class: 'helplinks' }, t.sections.map((x) => el('li', {},
        el('a', { href: '/' + t.page + '#' + x.anchor, target: '_blank', rel: 'noopener', text: x.title })))));
  }
  box.append(el('p', { class: 'helpall' }, el('a', { href: '/' + t.page, target: '_blank', rel: 'noopener', text: 'Open the full manual \u203a' })));
  return box;
}

export async function openHelp(topic) {
  const topics = await helpTopicsFetch();
  const t = topics[topic];
  if (!t) {
    openDrawer('Help', (into) => { into.append(el('p', { class: 'helptext', text: 'This panel has no manual page for this yet.' }),
      el('p', { class: 'helpall' }, el('a', { href: '/docs/', target: '_blank', rel: 'noopener', text: 'Open the manual \u203a' }))); });
    return;
  }
  openDrawer('Help: ' + t.title, (into) => { into.append(helpBody(t)); });
}

// helpButton is the ? itself, for a page's h2: an icon, so the heading's words stay its own.
export function helpButton(topic) {
  const icon = tabIcon('help');
  icon.setAttribute('width', '20');
  icon.setAttribute('height', '20');
  return el('button', { type: 'button', class: 'helpq', title: 'Help', 'aria-label': 'Help with this page', 'data-topic': topic,
    onclick: () => openHelp(topic) }, icon);
}

/* --- pending band ---------------------------------------------------------
 *
 * One persistent view of every commit awaiting confirmation, wherever it was
 * started. Before this, the countdown, Keep and Roll back only existed on the
 * page that opened the change: navigate to another module mid-window and
 * there was nothing on screen anywhere else to say a rollback was coming or
 * to act on it -- which mattered most exactly when it was least available, if
 * the change in progress was the one that had cut off the page you would need
 * to go back to.
 *
 * Each module exposes the same commit-confirm shape -- registerCommitVerbs
 * in the broker gives every subject an identical {token, remaining_sec,
 * actor, removing} -- so this polls them generically rather than each page
 * doing its own thing.
 *
 * Empty at 0.98.0. pf and dhcp were OpenBSD modules and were removed with
 * that platform; asking for them polled two endpoints that did not exist,
 * every five seconds, for ever. A module that commits
 * through the broker's CommitManager adds its id here and the band works for
 * it unchanged.
 *
 * The IDs listed are tried unconditionally rather than gated on state.modules
 * being loaded first: an uninstalled or not-yet-loaded module just fails the
 * request, which the catch below already reads as "nothing to show here", so
 * there is no start-up race to get right.
 */
const PENDING_SUBJECTS = {
  /* The firewall, and the reason this mechanism exists at all: commit a
   * rule that drops the port you are connected on and there is no second
   * request to undo it with. The band is on every page on purpose -- a
   * countdown you can only see by staying on the firewall page is a
   * countdown you will miss. */
  fw: 'the firewall ruleset',
  /* Applying one restarts dnsmasq, which stops DHCP and DNS for a moment
   * -- and a configuration that will not start stops them for good until
   * something puts the old one back. Exactly what the timer is for. */
  dns: 'the DHCP and DNS configuration',
  // Applying one restarts the tunnel and drops every connected device.
  vpn: 'the VPN tunnel',
  /* Interfaces, and the subject with the least to check and the most to
   * lose: ifupdown has no dry run at all, so the timer is the protection
   * rather than a second line of defence. */
  net: 'the network interfaces',
  /* The Wi-Fi (1.145.0): applying a change drops everybody on it, the
   * person saving it too, who joins again and keeps it -- in three
   * minutes, or it goes back. */
  wifi: 'the Wi-Fi',
  /* A MikroTik access point's (1.194.0): the same, on the AP -- its
   * network's name, password or channel, made there and put back there. */
  ap: 'an access point’s Wi-Fi',
};

let pendingBandTimer = null;
let pendingBandTicker = null;

let pendingBandOff = null;

function startPendingBand() {
  if (pendingBandTimer) return;
  // Nothing to poll is nothing to start: no timer, no listener, no requests.
  if (!Object.keys(PENDING_SUBJECTS).length) return;
  pollPendingBand();
  pendingBandTimer = setInterval(pollPendingBand, 5000);
  /* A commit anywhere is worth a re-check sooner than the next tick, and the
   * shell already carries every audit entry over this channel, so riding it
   * costs nothing new. An account that cannot read the audit trail still gets
   * the plain 5-second poll. */
  pendingBandOff = onEvent('core.audit', (e) => {
    const action = (e && e.data && e.data.action) || '';
    if (/\.(commit|confirm|rollback)$/.test(action)) pollPendingBand();
  });
}

// What the band is doing, in words, for the tests (1.168.0): "" when nothing.
export function bandPolling() {
  return [pendingBandTimer && 'asking', pendingBandOff && 'listening', pendingBandTicker && 'counting'].filter(Boolean).join(' ');
}

/* Signed out: nothing to poll or hear until somebody signs in again, when
 * the shell starts the band anew (1.168.0). */
function stopPendingBand() {
  if (pendingBandTimer) { clearInterval(pendingBandTimer); pendingBandTimer = null; }
  if (pendingBandTicker) { clearInterval(pendingBandTicker); pendingBandTicker = null; }
  if (pendingBandOff) { pendingBandOff(); pendingBandOff = null; }
}

/* An unconfirmed release belongs in this band too.
 *
 * It rolls back on the next boot unless somebody keeps it -- which is the
 * design working -- but the only sign of that was on the About page. So
 * an upgrade could be installed, tested for an hour, and lost to a power
 * cut by somebody who never knew it was at risk. A countdown you can only
 * see by visiting one page is a countdown you will miss, which is the
 * exact reason this band exists for the firewall.
 *
 * Same bar, same two buttons, on every page.
 */
export async function pendingRelease() {
  try {
    const got = await api('/api/upgrade');
    const st = got && got.pending;
    if (!st || st.confirmed) return null;
    /* Only once the new version is what runs (1.109.3). While it is being
     * installed, and until the panel restarts into it, there is nothing to
     * keep yet: the band said "keep it or it rolls back" over a page still
     * saying "Installing\u2026". The Version card says what is owed then. */
    if (got.version !== st.version) return null;

    /* Seconds left before the deadline, for the same countdown the module
     * items show. The deadline is when a running-but-unconfirmed release
     * reverts on its own; a missing one means boot-count rollback is the
     * only thing holding it, and that has no clock to show. */
    let remaining = 0;
    if (st.deadline) {
      remaining = Math.max(0, Math.round((Date.parse(st.deadline) - Date.now()) / 1000));
    }
    return {
      id: 'upgrade',
      subject: 'version ' + (st.version || '') + ', not yet kept',
      remaining_sec: remaining,
      token: '',
      release: true,
    };
  } catch {
    // No permission to see upgrades, or nothing is pending.
    return null;
  }
}

/* Whether this account may keep or undo a module's change (1.171.0): it
 * holds one of the module's permissions beyond seeing it. The household
 * role sees the Network page and so its change, and may not touch it
 * (decision 304). A module the list does not know yet: as before. */
export function mayKeep(m, id) {
  if (!m) return true;
  return (m.permissions || []).some((p) => p && p.name !== id + '.access' && can(p.name));
}

export async function pollPendingBand() {
  const release = await pendingRelease();
  /* Not a disabled module (1.92.6): its daemon is stopped, and the tier
   * answered 409 on every poll for as long as it stayed off -- a column of
   * them in the Pi's log with the VPN disabled. A disabled module cannot
   * have a change pending: disabling is refused while one is. A module
   * the list does not know about is still asked, so on a cold load --
   * the list still empty -- every subject is asked, as before; nothing
   * here claims a module is absent, so it need not wait for the list. */
  const known = new Map((state.modules || []).map((m) => [m.id, m]));
  const ids = Object.keys(PENDING_SUBJECTS)
    .filter((id) => !known.has(id) || moduleOn(known.get(id)));
  const results = await Promise.all(ids.map(async (id) => {
    try {
      const { pending } = await api('/api/m/' + id + '/pending');
      return pending ? { id, ...pending, may_keep: mayKeep(known.get(id), id) } : null;
    } catch {
      // No permission, no such module on this machine, the broker is
      // unreachable, or nothing is pending -- any of the four means this
      // module has nothing to show right now.
      return null;
    }
  }));
  paintPendingBand([release, ...results].filter(Boolean));
}

/* The band's countdown: seconds under a minute, m:ss above (see below). */
export function bandClock(sec) {
  const secs = Math.max(0, sec);
  return secs < 60 ? String(secs) : Math.floor(secs / 60) + ':' + String(secs % 60).padStart(2, '0');
}

export function paintPendingBand(items) {
  const band = document.querySelector('.pending-band');
  if (!band) return;
  clear(band);
  if (pendingBandTicker) { clearInterval(pendingBandTicker); pendingBandTicker = null; }
  if (!items.length) return;

  for (const it of items) {
    /* No countdown for a release with no deadline: what undoes it is a
     * restart, not a clock, and a number ticking towards zero would
     * promise something that does not happen. */
    /* Minutes and seconds once there is more than a minute of it.
     *
     * The band was built for a commit-confirm window of sixty seconds,
     * where a bare number is a readable countdown. A release gets ten
     * minutes, so the same code drew
     *
     *     587   Keep version 1.72.6 or it rolls back
     *
     * -- a figure with no unit that reads as an error code or a build
     * number rather than as time running out. Seen in a screenshot.
     *
     * m:ss rather than duration()'s "9m 47s": this is a countdown in a
     * narrow slot already set in tabular figures, and the colon form is
     * one character wider than what was there rather than four. Under a
     * minute the plain number stays, because that is what it is and what
     * the band was designed around. */
    const clock = bandClock(it.remaining_sec);
    const count = it.release && !it.remaining_sec
      ? el('span', { class: 'count none', text: '\u2014' })
      : el('span', { class: 'count', text: clock });
    /* A release confirms and reverts through its own endpoints, not a
     * module's -- same two words on the button, different door behind
     * them. */
    const keep = busyButton('Keep', async () => {
      try {
        if (it.release) {
          await api('/api/upgrade/confirm', { method: 'POST' });
        } else {
          await api('/api/m/' + it.id + '/confirm', { method: 'POST', body: { token: it.token } });
        }
      } catch { /* the window may already have closed; the next poll settles it */ }
      pollPendingBand();
    }, { class: 'keep', busy: 'Keeping\u2026' });
    /* More time, for somebody still checking.
     *
     * The window is a guess at how long verifying takes, and what is worth
     * verifying differs by subject: "did the panel come back" is seconds,
     * "are leases still going out and did the peers reconnect" is minutes.
     * Rather than raise the default for everybody -- which leaves a bad
     * change live longer on every commit -- the person doing the checking
     * asks for more.
     *
     * Not offered for a release: an upgrade reverts on the next BOOT
     * rather than on a timer, so there is no deadline to push out and a
     * button here would promise something that does not exist.
     *
     * The ceiling is enforced in the broker and anchored to the commit, so
     * pressing this repeatedly cannot hold a bad change indefinitely. When
     * it will not go further the broker says so and the poll below puts
     * the real deadline back on screen.
     */
    const extend = it.release ? null : busyButton('More time', async () => {
      try {
        await api('/api/m/' + it.id + '/extend',
          { method: 'POST', body: { token: it.token } });
      } catch { /* as below: the next poll settles what actually happened */ }
      pollPendingBand();
    }, { busy: 'Extending\u2026' });

    const rollback = busyButton('Roll back now', async () => {
      try {
        if (it.release) {
          await api('/api/upgrade/revert', { method: 'POST' });
        } else {
          await api('/api/m/' + it.id + '/rollback', { method: 'POST', body: { reason: 'undone from the panel' } });
        }
      } catch { /* as above */ }
      pollPendingBand();
    }, { busy: 'Rolling back\u2026' });

    // Said, not offered, to one who may only look (1.171.0).
    if (it.may_keep === false) {
      band.append(el('div', { class: 'pending-band-item' },
        count,
        el('div', { class: 'what' },
          el('div', { class: 'headline', text: 'A change to ' + (PENDING_SUBJECTS[it.id] || it.id) + ' waits to be kept' }),
          el('div', { class: 'sub', text: 'Someone who may change it has to keep it or roll it back. If nobody does, it rolls back by itself.' }))));
      continue;
    }
    band.append(el('div', { class: 'pending-band-item' },
      count,
      el('div', { class: 'what' },
        el('div', { class: 'headline',
          text: it.release
            ? 'Keep ' + it.subject.replace(', not yet kept', '') + ' or it rolls back'
            : 'Confirm ' + (PENDING_SUBJECTS[it.id] || it.id) + ' or it rolls back' }),
        el('div', { class: 'sub',
          text: it.release
            /* Named for what actually undoes it. A release reverts on the
             * next BOOT, not on a timer somebody is watching -- so
             * "before the deadline" would be wrong and "if you lose
             * access" would be wrong too. What loses it is a restart. */
            ? 'If you don’t keep it, panel goes back to the previous version at the next restart.'
            : it.removing
              ? 'This removed it. If it comes back by itself, nobody confirmed in time.'
              : 'If you lose access before you confirm, the old settings come back by themselves.' })),
      el('div', { class: 'actions' },
        ...[keep, extend, rollback].filter(Boolean))));
  }

  /* One shared ticker for however many items are showing, rather than one
   * per item: they all count down against the same wall clock, and a timer
   * per row is a timer per row to leak if a row is removed uncleanly. */
  pendingBandTicker = setInterval(() => {
    let any = false;
    const nodes = band.querySelectorAll('.count');
    items.forEach((it, i) => {
      const left = Math.max(0, (it.remaining_sec -= 1));
      // m:ss here too (1.109.3): the tick wrote a bare 584 over the first paint's 9:44.
      if (nodes[i] && nodes[i].textContent !== '\u2014') nodes[i].textContent = bandClock(left);
      if (left > 0) any = true;
    });
    if (!any) { clearInterval(pendingBandTicker); pendingBandTicker = null; pollPendingBand(); }
  }, 1000);
}

function render() {
  // Nothing else until a published password is replaced; see newPasswordView.
  if (state.user && state.user.must_change_password) {
    clear(document.getElementById('root')).append(newPasswordView());
    return;
  }
  /* The household role (1.125.0): its one page, and no menu to go
   * elsewhere -- every other page would only say it may not. */
  // Signed in with no address asked for: the household's own page (decision 306).
  landHere();
  const only = householdOnly();
  document.body.classList.toggle('household-only', only);
  if (only && viewBase(state.view) !== 'household') {
    state.view = 'household';
    try { history.replaceState(null, '', '#household'); } catch { /* the address stays */ }
  }
  if (!document.querySelector('.tape')) buildFrame();

  // Rebuilt rather than marked: which entry is behind "More" depends on the
  // view, and the bar has to say where you are even when the page showing is
  // one of the ones inside the sheet.
  buildTabs();
  const main = clear(document.querySelector('.main'));
  // After the page is emptied: it may lead with the way back to Settings.
  markMenu();

  /* Started before the view, so a view that waits for the list joins this
   * fetch rather than beginning a second one. Refetched on every navigation
   * because availability changes: a module whose daemon has stopped should go
   * dim without a reload. */
  refreshModules();

  if (state.view.startsWith('m/')) {
    /* Status in the new look (1.165.0, decision 280): the sys module
     * and Containers on one page. The old pages went at 1.176.0
     * (decision 326). */
    if (state.view === 'm/sys') {
      statusNowView(main);
    } else {
      moduleView(main, state.view.slice(2));
    }
  } else {
    const arg = viewArg(state.view);
    ({ home: homeNowView, accounts: accountsView,
      activity: (m) => activityView(m, null),
      logs: (m) => activityView(m, 'logs'), audit: (m) => activityView(m, 'audit', arg),
      recent: (m) => activityView(m, 'recent', arg),
      about: aboutView,
      maint: maintNowView, modules: modulesView, profiles: profilesView, install: installView,
      panels: panelsView, fleet: panelsView, household: householdView, settings: settingsView,
      speed: speedView }[viewBase(state.view)] || homeNowView)(main);
  }
  if (!state.stream) state.stream = openStream();
}



function navEntries() {
  const entries = VIEWS
    .filter((v) => (!v.perm || can(v.perm)) && (!v.anyPerm || v.anyPerm.some(can)) && (!v.when || v.when()))
    .map((v) => ({ id: v.id, label: v.label, group: v.group, order: v.order, hint: v.hint || '', find: v.find || [] }));

  /* Modules that share a page contribute one entry between them.
   *
   * The nav is built from the installed modules, so DNS and DHCP each
   * produced their own item -- which is how the panel came to show one
   * daemon as two pages. A combined view replaces its members with a
   * single entry, ordered where the first of them would have gone so the
   * rail does not reshuffle.
   *
   * Its availability is the OR of theirs: the page is worth opening if
   * either half can be shown, and the half that cannot says so in its own
   * section.
   */
  const combinedOf = new Map();
  for (const [view, spec] of Object.entries(COMBINED_VIEWS)) {
    for (const id of spec.modules) combinedOf.set(id, view);
  }
  const combinedSeen = new Map();

  /* A disabled module has no entry (1.92.0). Its page is not served
   * either, so an entry would lead nowhere. `!== false` rather than a
   * truthy test: a list from an older panel has no field at all, and
   * every module on it was running. */
  /* A group (Router, 1.96.0) has no page of its own: its parts' pages are
   * its entries, so it has none. */
  /* Nor does a hidden one (Containers, 1.112.0): it has no page of its
   * own, only a section on another. */
  for (const m of (state.modules || []).filter((x) => moduleOn(x) && !x.group && !x.hidden)) {
    const n = m.nav || {};
    const view = combinedOf.get(m.id);
    if (view) {
      const spec = COMBINED_VIEWS[view];
      const prev = combinedSeen.get(view);
      combinedSeen.set(view, {
        id: view,
        label: spec.title,
        group: sectionOf(n),
        order: Math.min(
          prev ? prev.order : Infinity,
          typeof n.order === 'number' ? n.order : 100),
        extra: (prev && !prev.extra) || m.available ? '' : 'dim',
        title: spec.title,
        // For the Settings list and the search (1.154.0).
        hint: spec.lede,
        find: [...((prev && prev.find) || []), ...(n.find || [])],
      });
      continue;
    }
    entries.push({
      id: 'm/' + m.id,
      label: n.label || m.name,
      /* From the manifest (1.93.1). It was `m.id === 'sys' ? 2 : 1` --
       * the System page is about the machine, not the network, and was
       * special-cased out of the Network group. Every module says where it
       * belongs now, and the next one needs no line here. */
      group: sectionOf(n),
      order: typeof n.order === 'number' ? n.order : 100,
      extra: m.available ? '' : 'dim',
      title: m.available ? (m.summary || m.name) : m.problem,
      hint: m.summary || '',
      find: n.find || [],
    });
  }
  for (const e of combinedSeen.values()) entries.push(e);
  return entries;
}

function buildRail(rail) {
  const nav = rail || document.querySelector('.rail');
  if (!nav) return;
  clear(nav);
  // The four entries (1.154.0); the old menu went at 1.176.0 (decision 326).
  buildMenuRail(nav);
}

// The phone's bar: the four (1.154.0); Settings holds the rest.
function buildTabs() {
  const bar = document.querySelector('.tabs');
  if (!bar) return;
  clear(bar);
  buildMenuTabs(bar);
}

/* --- the menu: four entries (1.154.0; decisions 252-262) ---------------
 *
 * Home, Network, Activity and Settings, and nothing else in the menu: what
 * is looked at often has an entry, and what is set up once and then left
 * -- the Wi-Fi, the firewall, DNS, DHCP, the accounts -- is under Settings,
 * which has a list of its own beside the page (the subrail) on a wide
 * screen, and is a page of rows on a narrow one. A search finds any page,
 * and the things on them. The way UniFi keeps looking apart from setting
 * up, with AWS's search; "that mix is good".
 *
 * The old menu went at 1.176.0 (decision 326).
 */
/* The menu (decisions 262, 287): Home; then an entry for each of what the
 * machine is -- Network on a router, NAS, Self-hosted -- then Activity and
 * Settings. On a machine that is not a router, Network is in Settings. */
/* For the household (1.171.0, decision 306), Household first, above Home.
 * Six at most, which a phone's tab bar holds: on a box that is all three
 * kinds, the household's last kind is in Settings. */
const MENU_MAX = 6;
/* Household after them, on a router, for who may open it (1.202.0,
 * decision 411): Fleet's place since 1.179.0, given to what is done from
 * a phone every day -- a pause, a schedule, half an hour more -- as the
 * operator asked: "Lets use household for now. See how that goes". Fleet
 * is a look when something is wrong, which Home says; its cards are on
 * Home, under Other panels, and in Settings, under Other panels.
 *
 * Five at most on a phone (1.180.0, decision 351): six labels on a bar a
 * phone wide were crowded. Household goes first, then the last of the
 * machine's own; the rail keeps six. */
const MENU_PHONE = 5;
export function menuIds(modules, household = false, householdTab = false, max = MENU_MAX) {
  const kinds = machineKinds(modules);
  const mine = { router: 'm/net', nas: 'm/nas', apps: 'm/apps' };
  const first = household ? ['household', 'home'] : ['home'];
  const own = kinds.map((k) => mine[k]).filter(Boolean).slice(0, max - first.length - 2);
  const also = householdTab && !household && kinds.includes('router') && first.length + own.length + 3 <= max ? ['household'] : [];
  return [...first, ...own, ...also, 'activity', 'settings'];
}
// Where the tab bar is rather than the rail: app.css's 560px.
export const PHONE_BAR = '(max-width: 560px)';
const onPhone = () => typeof window !== 'undefined' && typeof window.matchMedia === 'function'
  && window.matchMedia(PHONE_BAR).matches;
const menu = () => menuIds(state.modules, householdFirst(), can('core.household.read'), onPhone() ? MENU_PHONE : MENU_MAX);

/* What a name is called in the Settings list, where it differs. */
const SETTINGS_LABELS = { panels: 'Other panels' };
const SETTINGS_PEOPLE = ['household', 'accounts', 'panels'];
const machineRank = (e) => (e.group === SECTIONS.device ? 0 : e.group);

/* settingsGroups is everything the menu does not have an entry for, in
 * the groups the Settings list shows: Maintenance first; the network's
 * parts; this machine's; the people; Modules. A module lands by the
 * section its manifest names, so a new one needs no line here. A page
 * that fits none of them goes last rather than nowhere. */
export function settingsGroups(entries, top = menu()) {
  const byOrder = (a, b) => (a.group - b.group) || (a.order - b.order);
  const rest = (entries || []).filter((e) => !top.includes(e.id))
    .map((e) => (SETTINGS_LABELS[e.id] ? { ...e, label: SETTINGS_LABELS[e.id] } : e));
  const isModule = (e) => String(e.id).startsWith('m/');
  const groups = [
    { name: '', items: rest.filter((e) => e.id === 'maint') },
    { name: 'Network', items: rest.filter((e) => isModule(e) && e.group === SECTIONS.network).sort(byOrder) },
    // How it is first, then what it keeps and runs: Status, then storage, then apps.
    { name: 'This machine', items: rest.filter((e) => isModule(e) && e.group !== SECTIONS.network)
      .sort((a, b) => (machineRank(a) - machineRank(b)) || byOrder(a, b)) },
    { name: 'People', items: SETTINGS_PEOPLE.map((id) => rest.find((e) => e.id === id)).filter(Boolean) },
    { name: '', items: rest.filter((e) => e.id === 'modules') },
  ];
  const placed = new Set(groups.flatMap((g) => g.items.map((i) => i.id)));
  groups.push({ name: '', items: rest.filter((e) => !placed.has(e.id)).sort(byOrder) });
  return groups.filter((g) => g.items.length);
}

/* The menu, as this account may see it: a module's entry only while the
 * module is on and the account may open its page, Activity only for who
 * may read it, Settings while it holds anything. */
function menuEntries() {
  const entries = navEntries();
  const groups = settingsGroups(entries);
  const top = [];
  for (const id of menu()) {
    if (id === 'settings') {
      if (groups.length) top.push({ id, label: 'Settings', hint: 'Everything set up once and then left.', find: [] });
      continue;
    }
    const e = entries.find((x) => x.id === id);
    if (e) top.push(e);
  }
  return { entries, groups, top };
}

/* menuOf is which of the four a page is under: its own entry, Activity
 * for Activity's tabs, Settings for everything in its list. About, which
 * the version opens, is under none. */
export function menuOf(view, entries, top = menu()) {
  const base = viewBase(view);
  const id = VIEW_PARENT[base] || base;
  if (top.includes(id)) return id;
  return settingsGroups(entries, top).some((g) => g.items.some((i) => i.id === id)) ? 'settings' : '';
}

/* The rail, the tab bar and the Settings list, marked for the page
 * showing; and the phone's search button, there with the new menu only. */
function markMenu() {
  const entries = navEntries();
  const on = menuOf(state.view, entries);
  for (const a of document.querySelectorAll('.rail a')) {
    a.classList.toggle('on', a.getAttribute('href') === '#' + on);
  }
  const find = document.querySelector('.top .findtop');
  if (find) find.hidden = householdOnly();
  buildSubrail(entries);
  /* Back to the Settings list, at the top of a page in it, where the list
   * is not beside it (CSS shows it below 900px). Placed here rather than
   * when the page is drawn: until the module list arrives a module's page
   * is under nothing, and this runs again when it does. Never taken away:
   * every page is drawn into an emptied main. */
  const main = document.querySelector('.main');
  if (!main) return;
  const want = viewBase(state.view) !== 'settings' && on === 'settings';
  const have = Array.from(main.children).some((n) => n.classList && n.classList.contains('backto'));
  if (want && !have) main.prepend(el('a', { class: 'backto', href: '#settings', text: '\u2039 Settings' }));
}

/* Each menu entry's hue (1.172.0, decision 307): its section's. */
const MENU_HUES = { household: 'teal', home: 'blue', fleet: 'orange', 'm/net': 'blue', 'm/nas': 'green', 'm/apps': 'violet', activity: 'indigo', settings: 'grey' };
export const menuHue = (id) => ' k-' + (MENU_HUES[id] || 'grey');

function buildMenuRail(nav) {
  const { entries, top } = menuEntries();
  const on = menuOf(state.view, entries);
  nav.append(el('button', { type: 'button', class: 'findbtn', onclick: () => openFind() },
    tabIcon('find'), el('span', { class: 'navlabel', text: 'Search' }), el('kbd', { text: '/' })));
  for (const it of top) {
    const a = el('a', { href: '#' + it.id, class: (it.id === on ? 'on ' : '') + (it.extra || '') + menuHue(it.id) },
      tabIcon(it.id), el('span', { class: 'navlabel', text: it.label }));
    if (it.title) a.title = it.title;
    nav.append(a);
  }
}

function buildMenuTabs(bar) {
  const { entries, top } = menuEntries();
  const on = menuOf(state.view, entries);
  for (const it of top) {
    const a = el('a', { class: 'tab' + (it.id === on ? ' on' : '') + (it.extra ? ' ' + it.extra : '') + menuHue(it.id), href: '#' + it.id },
      tabIcon(it.id), el('span', { class: 'lbl', text: it.label }));
    if (it.title) a.title = it.title;
    bar.append(a);
  }
}

/* The Settings list beside a page that is in it, on a wide screen. Not
 * beside Settings itself, which is that list. */
function buildSubrail(entries) {
  const nav = document.querySelector('.subrail');
  if (!nav) return;
  clear(nav);
  const all = entries || navEntries();
  const base = viewBase(state.view);
  const show = base !== 'settings' && menuOf(state.view, all) === 'settings';
  nav.hidden = !show;
  if (!show) return;
  nav.append(el('a', { class: 'subhead', href: '#settings', text: 'Settings' }));
  for (const g of settingsGroups(all)) {
    if (g.name) nav.append(el('div', { class: 'group', text: g.name }));
    for (const it of g.items) {
      const a = el('a', { href: '#' + it.id,
        class: 'item' + ((it.id === base || VIEW_PARENT[base] === it.id) ? ' on' : '') + (it.extra ? ' ' + it.extra : ''), text: it.label });
      if (it.title) a.title = it.title;
      nav.append(a);
    }
  }
}

/* Settings: the list, as a page. What the rail's Settings and the
 * phone's Settings tab open; on a phone, the way to every page the tab
 * bar has no room for, and to Your account. */
export async function settingsView(main) {
  const view = state.view;
  main.append(el('div', { class: 'hnhead oldhead' }, el('h2', { text: 'Settings' }), helpButton('settings'),
    el('p', { class: 'lede', text: 'Things you set up once and then leave alone: parts of your network, this machine, and who can use it.' })));
  const body = el('div', { class: 'slgroups' });
  main.append(body);
  await modulesReady().catch(() => {});
  if (state.view !== view) return;
  const row = (props, label, hint) => el(props.href ? 'a' : 'button', { ...props, class: 'slrow ' + (props.class || '') },
    el('span', { class: 'grow' }, el('span', { class: 'slname', text: label }),
      hint ? el('span', { class: 'slhint', text: hint }) : null),
    el('span', { class: 'chev', 'aria-hidden': 'true', text: '\u203a' }));
  for (const g of settingsGroups(navEntries())) {
    body.append(el('section', { class: 'slgroup' },
      g.name ? el('h3', { class: 'slhead', text: g.name }) : null,
      el('div', { class: 'sllist' }, ...g.items.map((it) => row({ href: '#' + it.id, class: it.extra || '' }, it.label, it.hint)))));
  }
  body.append(el('section', { class: 'slgroup' },
    el('h3', { class: 'slhead', text: 'You' }),
    el('div', { class: 'sllist' },
      row({ type: 'button', onclick: yourAccountDrawer }, 'Your account', 'Your name and your second factor.'))));
}

/* --- search (1.154.0, decision 262) -----------------------------------
 *
 * Every page this account may open, the things on them (a module's
 * manifest names its own, nav.find), and the people: "pause" finds
 * Household, "port" the Firewall, "relay" Maintenance. Opened from the
 * rail, the phone's top bar, or "/" anywhere that is not a field.
 */
const foldText = (x) => String(x || '').toLowerCase()
  .replace(/[\u2018\u2019]/g, '\'').normalize('NFD').replace(/[\u0300-\u036f]/g, '');

/* findIndex is what the search looks through: the pages (where: the
 * menu they are under), the things on them (where: their page), and the
 * people (where: the page they open). */
export function findIndex(top, groups, people) {
  const items = [];
  const pages = [...(top || []).map((p) => [p, '']), ...(groups || []).flatMap((g) => g.items.map((p) => [p, 'Settings']))];
  for (const [p, where] of pages) {
    items.push({ kind: 'page', label: p.label, href: '#' + p.id, where, hint: p.hint || '' });
  }
  for (const [p] of pages) {
    for (const f of p.find || []) items.push({ kind: 'inside', label: f, href: '#' + p.id, where: p.label, hint: '' });
  }
  for (const who of people || []) {
    if (who && who.name) items.push({ kind: 'person', label: who.name, href: who.href, where: who.where, hint: '' });
  }
  return items;
}

/* findMatches is the best few for what was typed: the whole name, then
 * its start, then a word's start, then anywhere in it; a page's own
 * description last, and only for four letters or more. Pages before the
 * things on them, at the same closeness. */
export function findMatches(items, typed, most = 8) {
  const t = foldText(typed).trim();
  if (!t) return [];
  const scored = [];
  for (const it of items || []) {
    const l = foldText(it.label);
    let s = -1;
    if (l === t) s = 0;
    else if (l.startsWith(t)) s = 1;
    else if (l.split(/[\s\-&]+/).some((w) => w.startsWith(t))) s = 2;
    else if (l.includes(t)) s = 3;
    else if (it.kind === 'page' && t.length >= 4 && foldText(it.hint).includes(t)) s = 5;
    if (s >= 0) scored.push({ it, s: s * 2 + (it.kind === 'page' ? 0 : 1) });
  }
  scored.sort((a, b) => (a.s - b.s) || a.it.label.localeCompare(b.it.label));
  const seen = new Set();
  const out = [];
  for (const { it } of scored) {
    const k = it.label + '\u0000' + it.href;
    if (seen.has(k)) continue;
    seen.add(k);
    out.push(it);
    if (out.length >= most) break;
  }
  return out;
}

let findClose = null;

export function openFind(opts = {}) {
  if (findClose) findClose();
  const { top, groups } = menuEntries();
  let items = findIndex(top, groups, []);
  /* The people, from Accounts' list, for who may read it: a name opens
   * Household where it can, Accounts otherwise. */
  if (can('core.user.read')) {
    api('/api/people').then((got) => {
      const where = can('core.household.read') ? ['#household', 'Household'] : ['#accounts', 'Accounts'];
      items = findIndex(top, groups, ((got && got.people) || [])
        .map((p) => ({ name: p.name, href: where[0], where: where[1] })));
      paint();
    }).catch(() => { /* the pages are still found */ });
  }

  let active = 0;
  let shown = [];
  const input = el('input', { type: 'search', class: 'findinput', autocomplete: 'off', spellcheck: 'false',
    'aria-label': 'Search the panel', placeholder: 'Search pages, settings and people',
    'aria-controls': 'findlist', 'aria-activedescendant': '' });
  const list = el('div', { class: 'findlist', id: 'findlist', role: 'listbox', 'aria-label': 'Found' });
  const foot = el('p', { class: 'findfoot', text: 'A page, a setting on one, or a person.' });
  const panel = el('div', { class: 'findpanel', role: 'dialog', 'aria-modal': 'true', 'aria-label': 'Search' },
    el('div', { class: 'findhead' }, tabIcon('find'), input,
      el('button', { type: 'button', class: 'findesc', text: 'esc', 'aria-label': 'Close the search', onclick: () => close() })),
    list, foot);
  const scrim = el('div', { class: 'findscrim', onclick: (e) => { if (e.target === scrim) close(); } }, panel);

  const goTo = (it) => {
    close();
    if (!it) return;
    const view = it.href.replace(/^#/, '');
    (opts.go || go)(view);
  };
  function paint() {
    shown = findMatches(items, input.value);
    if (active >= shown.length) active = Math.max(0, shown.length - 1);
    clear(list);
    shown.forEach((it, i) => {
      const id = 'found' + i;
      list.append(el('a', { id, href: it.href, role: 'option', 'aria-selected': i === active ? 'true' : 'false',
        class: 'findrow' + (i === active ? ' on' : ''),
        onclick: (e) => { if (e && e.preventDefault) e.preventDefault(); goTo(it); } },
      el('span', { class: 'grow' }, el('span', { class: 'findname', text: it.label }),
        it.hint && it.kind === 'page' ? el('span', { class: 'findhint', text: it.hint }) : null),
      it.where ? el('span', { class: 'findwhere', text: it.where }) : null));
    });
    input.setAttribute('aria-activedescendant', shown.length ? 'found' + active : '');
    foot.textContent = !input.value.trim() ? 'A page, a setting on one, or a person.'
      : shown.length ? '\u2191 \u2193 to choose, Enter to open' : 'Nothing here is called that.';
  }
  input.addEventListener('input', () => { active = 0; paint(); });
  input.addEventListener('keydown', (e) => {
    if (e.key === 'ArrowDown') { e.preventDefault(); active = Math.min(shown.length - 1, active + 1); paint(); }
    else if (e.key === 'ArrowUp') { e.preventDefault(); active = Math.max(0, active - 1); paint(); }
    else if (e.key === 'Enter') { e.preventDefault(); goTo(shown[active]); }
    else if (e.key === 'Escape') { e.preventDefault(); close(); }
  });

  const back = document.activeElement;
  function close() {
    scrim.remove();
    findClose = null;
    if (back && typeof back.focus === 'function') { try { back.focus(); } catch { /* gone */ } }
  }
  findClose = close;
  document.body.append(scrim);
  if (opts.typed) input.value = opts.typed;
  paint();
  try { input.focus(); } catch { /* a stub */ }
  return { input, list, close, paint, items: () => items };
}

/* "/" opens the search from anywhere but a field, as on most sites that
 * have one. Once per page load. */
let findKeyBound = false;
function bindFindKey() {
  if (findKeyBound) return;
  findKeyBound = true;
  document.addEventListener('keydown', (e) => {
    if (e.key !== '/' || e.ctrlKey || e.metaKey || e.altKey || findClose) return;
    if (!state.user || householdOnly()) return;
    const t = e.target;
    const tag = t && t.tagName ? String(t.tagName).toLowerCase() : '';
    if (tag === 'input' || tag === 'textarea' || tag === 'select' || (t && t.isContentEditable)) return;
    e.preventDefault();
    openFind();
  });
}

/* One stroke icon per tab. A label alone at this size reads as a list of
 * words; the icon is what makes a bar of them scannable. */
const TAB_ICONS = {
  home: 'M3 10.5L12 3l9 7.5M5.5 9.5V20h13V9.5',
  'm/net': 'M3.75 3.75h6v6h-6zM14.25 14.25h6v6h-6zM6.75 9.75v4a3 3 0 003 3h4.5',
  'm/fw': 'M12 3l7 3v6c0 4.4-3 8.2-7 9-4-.8-7-4.6-7-9V6l7-3z',
  'm/dns': 'M2 12h20M12 2a15 15 0 010 20M12 2a15 15 0 000 20M12 2v20',
  // A download arrow: DHCP hands something out.
  'm/dhcp': 'M12 3v12M7 11l5 5 5-5M4 20h16',
  // A padlock: the tunnel is the encrypted way in.
  'm/vpn': 'M6 11V8a6 6 0 1112 0v3M5 11h14v10H5z',
  // A shipping container: an application packed in one (1.107.0).
  'm/containers': 'M3 6.5h18v11H3zM7.5 9v6M12 9v6M16.5 9v6',
  // Four tiles: the apps, a catalogue of them (1.109.0).
  'm/apps': 'M4 4h7v7H4zM13 4h7v7h-7zM4 13h7v7H4zM13 13h7v7h-7z',
  // A drive, for the NAS (1.115.0).
  'm/nas': 'M3 13h18v6H3zM5 13l2.5-8h9l2.5 8M7 16h.01M11 16h.01',
  // Waves of a signal, for the Wi-Fi (1.145.0).
  'm/wifi': 'M2 8.5a15 15 0 0120 0M5 12a10 10 0 0114 0M8.5 15.5a5 5 0 017 0M12 19h.01',
  // An access point on its mount, its waves above it (1.194.0).
  'm/ap': 'M4 17h16v3H4zM8.5 13.5a5 5 0 017 0M5.5 10.5a9.5 9.5 0 0113 0',
  'm/sys': 'M3 6a2 2 0 012-2h14a2 2 0 012 2v3a2 2 0 01-2 2H5a2 2 0 01-2-2zM3 15a2 2 0 012-2h14a2 2 0 012 2v3a2 2 0 01-2 2H5a2 2 0 01-2-2zM7 7.5h.01M7 16.5h.01',
  /* DNS & DHCP, the page the two share (1.93.2). It had no icon: the
   * menu entry is the combined view's id, not either module's, and fell
   * through to the "more" dots. A globe, like DNS's own. */
  // A pulse: what has been happening.
  activity: 'M3 12h4l3-7 4 14 3-7h4',
  // Three panels and what joins them: the fleet (1.179.0).
  fleet: 'M12 7.5a2.5 2.5 0 100-5 2.5 2.5 0 000 5zM5 21.5a2.5 2.5 0 100-5 2.5 2.5 0 000 5zM19 21.5a2.5 2.5 0 100-5 2.5 2.5 0 000 5zM10.8 7.2l-4.6 9.6M13.2 7.2l4.6 9.6M7.5 19h9',
  // Three boxes, joined: panels paired with each other.
  panels: 'M3 4h7v6H3zM14 4h7v6h-7zM8.5 14h7v6h-7zM6.5 10v2h11v-2M12 12v2',
  // Wi-Fi with a speed needle (1.220.0): Wi-Fi speed.
  speed: 'M5 12.5a10 10 0 0114 0M8.5 15.5a5 5 0 017 0M12 19l3-6',
  // Two people (1.125.0): the household page.
  household: 'M9 11a3.5 3.5 0 100-7 3.5 3.5 0 000 7zM2.5 20c.6-3.6 3.2-6 6.5-6s5.9 2.4 6.5 6M16 4.3a3.5 3.5 0 010 6.4M18 14.3c2 .9 3.2 2.9 3.5 5.7',
  // A person.
  accounts: 'M12 12a4 4 0 100-8 4 4 0 000 8zM4.5 20.5a7.5 7.5 0 0115 0',
  // A package: modules are what gets installed and switched on.
  modules: 'M12 3l8 4.5v9L12 21l-8-4.5v-9zM4 7.5l8 4.5 8-4.5M12 12v9',
  // A wrench.
  maint: 'M14.7 6.3a4 4 0 00-5.4 5.4L3.5 17.5a1.4 1.4 0 002 2l5.8-5.8a4 4 0 005.4-5.4l-2.5 2.5-2-.5-.5-2z',
  more: 'M5 12h.01M12 12h.01M19 12h.01',
  help: 'M12 21a9 9 0 100-18 9 9 0 000 18zM9.6 9.4a2.5 2.5 0 114.3 1.8c-.8.7-1.9 1.2-1.9 2.6M12 16.8v.2',
  // A gear: Settings, where everything set up once is (1.154.0).
  settings: 'M12 15a3 3 0 100-6 3 3 0 000 6zM19.4 13.5l1.6 1.2-2 3.4-1.9-.7a7 7 0 01-2 1.2l-.3 2h-4l-.3-2a7 7 0 01-2-1.2l-1.9.7-2-3.4 1.6-1.2a7 7 0 010-3L3 9.3l2-3.4 1.9.7a7 7 0 012-1.2l.3-2h4l.3 2a7 7 0 012 1.2l1.9-.7 2 3.4-1.6 1.2a7 7 0 010 3z',
  // A magnifying glass: the search.
  find: 'M11 18a7 7 0 100-14 7 7 0 000 14zM20 20l-4-4',
};

function tabIcon(id) {
  const NS = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(NS, 'svg');
  svg.setAttribute('viewBox', '0 0 24 24');
  svg.setAttribute('width', '22');
  svg.setAttribute('height', '22');
  svg.setAttribute('fill', 'none');
  svg.setAttribute('stroke', 'currentColor');
  svg.setAttribute('stroke-width', '1.8');
  svg.setAttribute('stroke-linecap', 'round');
  svg.setAttribute('stroke-linejoin', 'round');
  svg.setAttribute('aria-hidden', 'true');
  const path = document.createElementNS(NS, 'path');
  path.setAttribute('d', TAB_ICONS[id] || TAB_ICONS.more);
  svg.append(path);
  return svg;
}

// Programmatic navigation. Setting the hash raises hashchange, which renders.
function go(view) {
  if (viewFromHash() === view) {
    show(view);
    return;
  }
  location.hash = '#' + view;
}

/* #account (1.210.0) is no page: it's the link at the foot of panel's
 * emails, "Which messages you get: your account, Notifications". It opens
 * the front page with Your account over it. */
let wantAccount = false;

function viewFromHash() {
  const v = decodeURIComponent(String(location.hash || '').replace(/^#/, '')) || 'home';
  if (v !== 'account') return v;
  wantAccount = true;
  history.replaceState(null, '', '#home');
  return 'home';
}

function openWantedAccount() {
  if (!wantAccount || !state.user) return;
  wantAccount = false;
  yourAccountDrawer();
}

function show(view) {
  openDisclosures.clear();
  if (state.cleanup) { try { state.cleanup(); } catch { /* a module's teardown must not trap us on its page */ } }
  state.cleanup = null;
  state.view = view;
  render();
  openWantedAccount();
}

window.addEventListener('hashchange', () => {
  // Following a link closes the drawer: leaving it open over the page somebody
  // just asked for is the commonest way this pattern goes wrong.
  document.body.classList.remove('drawer');
  const b = document.querySelector('.top .menu');
  if (b) b.setAttribute('aria-expanded', 'false');
  show(viewFromHash());
});

/* Kept so a view can wait for it. Home is built from what the modules report,
 * and rendering before the list has arrived showed an empty page that never
 * refilled. */
let modulesLoaded = null;

/* Whether a module is switched on, from the list (1.92.0). */
function moduleOn(m) {
  return !!m && m.enabled !== false;
}

function modulesReady() {
  if (!modulesLoaded) modulesLoaded = loadModules();
  return modulesLoaded;
}

/* A fresh list, which modulesReady() then waits for: every navigation
 * starts one. */
export function refreshModules() {
  modulesLoaded = loadModules();
  return modulesLoaded;
}

async function loadModules() {
  if (!can('core.module.read')) return;
  try {
    const { modules } = await api('/api/modules');
    const changed = JSON.stringify(modules) !== JSON.stringify(state.modules);
    state.modules = modules || [];
    /* Both navigations, not just the rail.
     *
     * The module list arrives after the first render, so a navigation built
     * before it has only the built-in views in it: the tab bar showed Home and
     * More and nothing between them until something else happened to redraw
     * it. The rail was rebuilt here and the tabs were not, which is what
     * happens when a second thing is added beside a first. */
    if (changed) {
      buildRail();
      buildTabs();
    }
    markMenu();
  } catch { /* the navigation is decoration; a failure here must not blank the page */ }
}

/* --- modules ------------------------------------------------------------ */

/* A module ships an ES module that default-exports a mount function. The core
 * imports it on demand and hands it a small surface: a DOM helper, a fetch
 * wrapper already scoped to the module's own API namespace, event
 * subscription, a permission check and some formatters. Nothing else is
 * exposed, so a module cannot reach the session token or another module's
 * endpoints from the browser any more than it can from the server. */
/* Pages that hold more than one module.
 *
 * dnsmasq serves DNS and DHCP. It is one daemon, one configuration file
 * and one restart -- and the panel showed it as two pages because it is
 * built as two modules. That is the panel exposing its own process
 * boundary as though it were a distinction somebody using it should care
 * about.
 *
 * The modules stay separate: they are separate uids with separate
 * permissions and separate sockets, which is a security boundary and has
 * nothing to do with navigation. Only the page is joined.
 *
 * Keyed by the view id, so `m/local` mounts both.
 */
const COMBINED_VIEWS = {
  /* Status, with what runs in Podman under the machine's own figures
   * (1.112.0, decision 80). Containers has no page or menu entry of its
   * own any more: it is switched with Apps, and is shown here only while
   * it is on -- a machine without Apps has no section saying so. */
  'm/sys': {
    title: 'Status',
    lede: 'What this machine is doing with itself.',
    modules: ['sys', 'containers'],
    optional: ['containers'],
  },
};

/* mountModuleInto mounts one module's interface into a container.
 *
 * Lifted out of moduleView so a combined page can call it more than
 * once. Returns the teardown, because a page with two modules on it has
 * two to run and the caller is the only thing that knows about both.
 */
async function mountModuleInto(root, id, unsubs) {
  /* Wait for the list before deciding a module is absent.
   *
   * `state.modules` is empty until /api/modules answers, which is after
   * the first render. Reading it before then does not show "no modules",
   * it shows "not yet" -- and the line below reports that as a fact about
   * the machine.
   *
   * Reported from a real appliance: reloading on the DNS & DHCP page said
   * "The dhcp module is not installed. The dns module is not installed.",
   * and navigating away and back showed the page working. Both modules
   * were installed and running throughout. The list had simply not
   * arrived yet on a cold load, and had on a warm one.
   *
   * moduleView has had this since the same bug was fixed there, with the
   * same reasoning: "not installed" is a claim that cannot be made from an
   * empty list. The fix was applied to the caller and not to the function
   * that makes the CLAIM, so the second route to the screen kept the bug.
   * It belongs here, where every caller gets it -- the third time in three
   * releases that a fix landed at one call site out of several.
   *
   * modulesReady() returns the in-flight promise when there is one, so
   * this costs nothing on the warm path.
   */
  await modulesReady();

  const mod = (state.modules || []).find((m) => m.id === id);
  if (!mod) {
    root.append(el('div', { class: 'dim',
      text: 'The ' + id + ' module isn’t installed.' }));
    return null;
  }
  if (!moduleOn(mod)) {
    root.append(disabledNotice(mod));
    return null;
  }
  if (!mod.available) {
    root.append(el('div', { class: 'err' },
      el('span', { text: mod.name + ' isn’t answering.' }),
      el('span', { class: 'hint',
        text: 'panel-masterd starts it; /var/log/panel/panel.log says why it isn’t running' })));
    return null;
  }
  if (!mod.ui) {
    root.append(el('div', { class: 'dim', text: 'This module has no browser interface.' }));
    return null;
  }

  const ctx = moduleCtx(id, root, unsubs, { embedded: true });
  try {
    const bundle = await import(at('/modules/' + id + '/' + mod.ui));
    if (typeof bundle.default !== 'function') {
      throw new Error('the module bundle doesn’t export a mount function');
    }
    return await bundle.default(ctx);
  } catch (err) {
    root.append(el('div', { class: 'err' },
      el('span', { text: 'The interface for ' + mod.name + ' couldn’t be loaded.' }),
      el('span', { class: 'hint', text: String(err && err.message ? err.message : err) })));
    return null;
  }
}

async function moduleView(main, id) {
  /* Wait for the list before deciding a module does not exist. Reloading on a
   * module's own address arrives here before the list has been fetched, and
   * "not installed" is a claim that cannot be made from an empty list. */
  await modulesReady();

  const mod = (state.modules || []).find((m) => m.id === id);
  if (!mod) {
    main.append(el('h2', { text: 'Not found' }),
      el('p', { class: 'lede', text: 'No module named ' + id + ' is installed.' }));
    return;
  }

  if (!moduleOn(mod)) {
    main.append(el('h2', { text: mod.name }), disabledNotice(mod));
    return;
  }

  /* No heading from the shell: every page writes its own, with the state it is
   * in. Two headings is what happens when both do. */
  if (!mod.available) {
    main.append(el('h2', { text: mod.name }));
    main.append(el('div', { class: 'err' },
      el('span', { text: mod.name + ' is installed but its daemon isn’t running.' }),
      el('span', { class: 'hint', text: 'panel-masterd starts it; /var/log/panel/panel.log says why it isn’t running' })));
    return;
  }
  if (!mod.ui) {
    main.append(el('div', { class: 'dim', text: 'This module has no browser interface.' }));
    return;
  }

  const root = el('div');
  main.append(root);

  const unsubs = [];
  const ctx = moduleCtx(id, root, unsubs);

  try {
    const bundle = await import(at('/modules/' + id + '/' + mod.ui));
    if (typeof bundle.default !== 'function') {
      throw new Error('the module bundle doesn’t export a mount function');
    }
    const teardown = await bundle.default(ctx);
    state.cleanup = () => {
      for (const off of unsubs) off();
      if (typeof teardown === 'function') teardown();
    };
  } catch (err) {
    for (const off of unsubs) off();
    root.append(el('div', { class: 'err' },
      el('span', { text: 'The interface for ' + mod.name + ' couldn’t be loaded.' }),
      el('span', { class: 'hint', text: String(err && err.message ? err.message : err) })));
  }
}

/* --- overview ----------------------------------------------------------- */

function kv(pairs, extra = '') {
  const dl = el('dl', { class: 'kv' + (extra ? ' ' + extra : '') });
  for (const [k, v] of pairs) { dl.append(el('dt', { text: k }), el('dd', { text: String(v) })); }
  return dl;
}

const pct = (n) => (n === null || n === undefined ? '-' : n.toFixed(1) + '%');

const bytes = (n) => {
  if (n === null || n === undefined) return '-';
  const u = ['B', 'K', 'M', 'G', 'T'];
  let i = 0;
  while (Math.abs(n) >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  /* Rounded at every scale. Leaving the smallest one alone was fine while
   * these were whole counters and produced 119.12350597609563B the moment one
   * was a rate. */
  const shown = i === 0 ? Math.round(n) : Number(n.toFixed(Math.abs(n) < 10 ? 1 : 0));
  return shown + u[i];
};

/* Throughput, in bits per second.
 *
 * The counters are bytes, and every figure derived from them was shown that
 * way -- "6.9K/s" for what a person and every other tool on the machine would
 * call 55 Mb/s. Network speed is quoted in bits: a line is sold as 100 Mb, an
 * interface negotiates 1000baseT, ifconfig and systat and every speed test
 * agree. A panel that alone reports eighths of that is not being precise, it is
 * being wrong in a unit nobody asked for.
 *
 * Decimal multiples, not binary: bits per second have always been counted in
 * thousands, which is why a 1 Gb link moves 125 MB/s and not 128. bytes()
 * keeps its 1024s, because a file really is 1024 bytes to the kilobyte.
 *
 * Amounts transferred stay in bytes and stay with bytes(). Somebody downloads
 * a 700 MB file at 40 Mb/s, and both halves of that sentence are conventional.
 */
const rate = (bytesPerSecond) => {
  if (bytesPerSecond === null || bytesPerSecond === undefined) return '-';
  let n = bytesPerSecond * 8;
  const u = ['b', 'Kb', 'Mb', 'Gb', 'Tb'];
  let i = 0;
  while (Math.abs(n) >= 1000 && i < u.length - 1) { n /= 1000; i++; }
  const shown = i === 0 ? Math.round(n) : Number(n.toFixed(Math.abs(n) < 10 ? 1 : 0));
  return shown + u[i] + '/s';
};

const duration = (s) => {
  s = Math.max(0, Math.floor(s));
  const d = Math.floor(s / 86400), h = Math.floor(s % 86400 / 3600), m = Math.floor(s % 3600 / 60);
  /* Two units reads as precision, and under a minute there is no second unit
   * worth having: a handshake 51 seconds old said "0m 51s ago", which is a
   * stopwatch rather than an answer. Uptimes pass straight through, since a
   * machine that has been up under a minute is better described in seconds
   * too. */
  if (s < 60) return `${s}s`;
  return d ? `${d}d ${h}h` : h ? `${h}h ${m}m` : `${m}m ${s % 60}s`;
};

/* Dates as the operator asked for them (1.117.2): "30 Sep 2026", whatever
 * language the browser is set to -- it wrote 9/30/2026 on an English one.
 * Times beside them are 24-hour, as the Activity card's always were. */
const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
const WEEKDAYS = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];
const asDate = (at) => {
  const d = at instanceof Date ? at : new Date(at);
  return Number.isNaN(d.getTime()) ? null : d;
};
/* In the house's clock (1.207.0), as the outages, schedules and the
 * machine's own logs are: from abroad, Activity said 15:18 -- the
 * browser's time -- beside "17:16 to 17:18", the house's. */
const hhmm = (d) => {
  const p = houseParts(d);
  return String(p.h).padStart(2, '0') + ':' + String(p.m).padStart(2, '0');
};
export const dateText = (at) => {
  const d = asDate(at);
  if (!d) return '';
  const [y, m, day] = houseParts(d).day.split('-').map(Number);
  return day + ' ' + MONTHS[m - 1] + ' ' + y;
};
// timeText is a moment's hour and minute in the house's clock.
export const timeText = (at) => {
  const d = asDate(at);
  return d ? hhmm(d) : '';
};
export const dateTimeText = (at) => {
  const d = asDate(at);
  return d ? dateText(d) + ', ' + hhmm(d) : '';
};

/* Home is the machine, not the panel.
 *
 * The core knows nothing about what belongs here. Each module may export a
 * summary() beside its mount(), and this page renders whichever ones do, in
 * the order they appear in the rail. That way installing a module puts it on
 * the front page without the shell being taught what a firewall is -- the same
 * bargain as the rest of the module contract. */
/* Home is the machine.
 *
 * The core still knows nothing about what belongs here, but the contract is
 * narrower than it was: a module hands back a card's worth of facts rather than
 * arbitrary markup. That is what lets the cards be uniform -- a module cannot
 * make its card taller than its neighbours, which is how the old page sprawled.
 *
 * A module may also fill a wide panel below the grid, which is how the firewall
 * puts the traffic map here without the shell knowing what a firewall is. */
/* A titled group: a small grey label, then one card holding whatever it is
 * about. The label sits outside the card so the card itself stays quiet, which
 * is what lets several of them stack without the page turning into boxes. */
function group(title, body) {
  return el('div', { class: 'sect' },
    title ? el('div', { class: 'sectlabel', text: title }) : null,
    el('div', { class: 'card' }, body));
}

/* Stroke icons for the service cards, keyed by module id.
 *
 * Kept here rather than in each module because a module ships a UI bundle, not
 * artwork, and a mixed set of drawing styles is what makes a page of icons look
 * assembled rather than designed. A module with no icon gets the generic one,
 * so a new module is never blocked on somebody drawing for it. */
const MODULE_ICONS = {
  net: 'M3.75 3.75h6v6h-6zM14.25 14.25h6v6h-6zM6.75 9.75v4a3 3 0 003 3h4.5',
  fw: 'M12 3l7 3v6c0 4.4-3 8.2-7 9-4-.8-7-4.6-7-9V6l7-3z', // the firewall, keyed to match TAB_IDS
  dns: 'M2 12h20M12 2a15 15 0 010 20M12 2a15 15 0 000 20M12 2v20',
  dhcp: 'M12 3v12M7 11l5 5 5-5M4 20h16',
  vpn: 'M6 11V8a6 6 0 1112 0v3M5 11h14v10H5z',
  wifi: 'M2 8.5a15 15 0 0120 0M5 12a10 10 0 0114 0M8.5 15.5a5 5 0 017 0M12 19h.01', // 1.145.0
  ap: 'M4 17h16v3H4zM8.5 13.5a5 5 0 017 0M5.5 10.5a9.5 9.5 0 0113 0', // 1.194.0
  containers: 'M3 6.5h18v11H3zM7.5 9v6M12 9v6M16.5 9v6',
  apps: 'M4 4h7v7H4zM13 4h7v7h-7zM4 13h7v7H4zM13 13h7v7h-7z',
  nas: 'M3 13h18v6H3zM5 13l2.5-8h9l2.5 8M7 16h.01M11 16h.01',
  router: 'M4 14h16v6H4zM8 17h.01M12 17h.01M8 14l-2-6M16 14l2-6M9 6a4 4 0 016 0M7 3.5a7 7 0 0110 0',
  sys: 'M3 6a2 2 0 012-2h14a2 2 0 012 2v3a2 2 0 01-2 2H5a2 2 0 01-2-2zM3 15a2 2 0 012-2h14a2 2 0 012 2v3a2 2 0 01-2 2H5a2 2 0 01-2-2zM7 7.5h.01M7 16.5h.01',
  _default: 'M4 5.5h16M4 12h16M4 18.5h16',
};

/* What else a page draws beside a name (1.116.0, decision 107): the apps,
 * and the things they and the disks hold. Drawn the same way, so they sit
 * with the modules' own. */
const GLYPHS = {
  jellyfin: 'M4 5h16v12H4zM9 21h6M12 17v4M10 8.5v5l4.5-2.5z',
  // Plex (1.128.0): a plain screen and a stack of films -- not Plex's own mark.
  plex: 'M3 6h18v11H3zM8 21h8M12 17v4M7 9.5h10M7 12.5h10',
  syncthing: 'M20 12a8 8 0 01-14.3 4.9M4 12a8 8 0 0114.3-4.9M18.5 3v4h-4M5.5 21v-4h4',
  // TREK (1.121.0): a folded map.
  trek: 'M9 4L3 6v14l6-2 6 2 6-2V4l-6 2-6-2zM9 4v14M15 6v14',
  // Yuvomi (1.231.0): a house with a heart.
  yuvomi: 'M3 11l9-7 9 7v9a1 1 0 01-1 1H4a1 1 0 01-1-1zM12 17.5l-2.6-2.5a1.7 1.7 0 012.6-2.2 1.7 1.7 0 012.6 2.2z',
  folder: 'M3 7a2 2 0 012-2h4l2 2h8a2 2 0 012 2v8a2 2 0 01-2 2H5a2 2 0 01-2-2z',
  data: 'M12 3c4.4 0 8 1.3 8 3s-3.6 3-8 3-8-1.3-8-3 3.6-3 8-3zM4 6v12c0 1.7 3.6 3 8 3s8-1.3 8-3V6M4 12c0 1.7 3.6 3 8 3s8-1.3 8-3',
  copy: 'M8 8h11v12H8zM5 16V4h11',
  disk: 'M3 13h18v6H3zM5 13l2.5-8h9l2.5 8M7 16h.01M11 16h.01',
  usb: 'M9 3h6v5H9zM7 8h10v9a3 3 0 01-3 3h-4a3 3 0 01-3-3zM11 5h.01M13 5h.01',
  share: 'M3 7a2 2 0 012-2h4l2 2h8a2 2 0 012 2v8a2 2 0 01-2 2H5a2 2 0 01-2-2zM9 14a3 3 0 016 0M12 11.5h.01',
  play: 'M8 5v14l11-7z',
  person: 'M12 12a4 4 0 100-8 4 4 0 000 8zM4 20c.8-3.5 4-5.5 8-5.5s7.2 2 8 5.5',
  /* For the tiles and the sections' headings (1.172.0, decision 307). */
  globe: 'M12 21a9 9 0 100-18 9 9 0 000 18zM3 12h18M12 3a14 14 0 010 18M12 3a14 14 0 000 18',
  devices: 'M3 5h13v9H3zM1.5 18h16M19 8h3.5v11H19z',
  shield: 'M12 3l7 3v6c0 4.4-3 8.2-7 9-4-.8-7-4.6-7-9V6z',
  server: 'M4 4h16v6H4zM4 14h16v6H4zM8 7h.01M8 17h.01',
  grid: 'M4 4h6v6H4zM14 4h6v6h-6zM4 14h6v6H4zM14 14h6v6h-6z',
  chip: 'M7 7h10v10H7zM10 3v4M14 3v4M10 17v4M14 17v4M3 10h4M3 14h4M17 10h4M17 14h4',
  clock: 'M12 21a9 9 0 100-18 9 9 0 000 18zM12 7v5l3 2',
  alert: 'M12 3.5l9.5 16.5h-19zM12 10v4M12 17h.01',
  pulse: 'M3 12h4l2-6 4 12 2-6h6',
  people: 'M9 11a3.5 3.5 0 100-7 3.5 3.5 0 000 7zM2.5 20c.6-3.6 3.2-6 6.5-6s5.9 2.4 6.5 6M16 4.3a3.5 3.5 0 010 6.4M18 14.3c2 .9 3.2 2.9 3.5 5.7',
  key: 'M14.5 13a4.5 4.5 0 10-4.3-3.2L3 17v3h3v-2h2v-2h2l1.2-1.2A4.5 4.5 0 0014.5 13zM16 7.5h.01',
  checks: 'M10 6h10M10 12h10M10 18h10M4 6l1 1 2-2M4 12l1 1 2-2M4 18l1 1 2-2',
  download: 'M12 4v11M7 10l5 5 5-5M4 20h16',
  archive: 'M3 5h18v4H3zM5 9v10h14V9M10 13h4',
  power: 'M12 3v8M6.3 7.5a8 8 0 1011.4 0',
  search: 'M11 18a7 7 0 100-14 7 7 0 000 14zM20 20l-4-4',
  sliders: 'M4 6h9M17 6h3M4 12h3M11 12h9M4 18h11M19 18h1M15 4v4M9 10v4M17 16v4',
  swap: 'M4 8h15l-3-3M20 16H5l3 3',
  inward: 'M3 12h12M11 8l4 4-4 4M20 4v16',
  outward: 'M21 12H9M13 8l-4 4 4 4M4 4v16',
  list: 'M8 6h12M8 12h12M8 18h12M4 6h.01M4 12h.01M4 18h.01',
  updown: 'M7 4v16M3 8l4-4 4 4M17 20V4M13 16l4 4 4-4',
  wifi: 'M2 9a14.5 14.5 0 0120 0M5 12.5a10 10 0 0114 0M8.5 16a5 5 0 017 0M12 19.5h.01',
};

/* headTitle is a section's heading with its icon, both in the section's
 * hue (1.172.0, decision 307: like the app). The words stay the heading's
 * own: the icon has none. A hue is a k- class: blue, green, teal, violet,
 * purple, pink, orange, indigo, grey -- and amber, for what wants a look. */
export function headTitle(text, icon, hue, extra) {
  return el('h3', { class: 'hnhead3 khead k-' + hue + (extra ? ' ' + extra : '') }, glyphSVG(icon, 18), el('span', { text }));
}

/* qrSVG draws a QR code from its rows ('1' dark), with its quiet zone,
 * black on white in either theme -- a camera wants the contrast (1.145.0:
 * the Wi-Fi's join code, made by the server's internal/qr). */
export function qrSVG(rows, px = 184, label = 'A QR code') {
  const ns = 'http://www.w3.org/2000/svg';
  const n = (rows || []).length + 8;
  const svg = document.createElementNS(ns, 'svg');
  svg.setAttribute('viewBox', '0 0 ' + n + ' ' + n);
  svg.setAttribute('width', String(px));
  svg.setAttribute('height', String(px));
  svg.setAttribute('shape-rendering', 'crispEdges');
  svg.setAttribute('role', 'img');
  svg.setAttribute('aria-label', label);
  svg.setAttribute('class', 'qrcode');
  const bg = document.createElementNS(ns, 'rect');
  bg.setAttribute('width', String(n));
  bg.setAttribute('height', String(n));
  bg.setAttribute('fill', '#fff');
  let d = '';
  (rows || []).forEach((row, y) => {
    for (let x = 0; x < row.length; x++) if (row[x] === '1') d += 'M' + (x + 4) + ' ' + (y + 4) + 'h1v1h-1z';
  });
  const path = document.createElementNS(ns, 'path');
  path.setAttribute('fill', '#000');
  path.setAttribute('d', d);
  svg.append(bg, path);
  return svg;
}

function glyphSVG(name, size = 22) {
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('viewBox', '0 0 24 24');
  svg.setAttribute('width', String(size));
  svg.setAttribute('height', String(size));
  svg.setAttribute('fill', 'none');
  svg.setAttribute('stroke', 'currentColor');
  svg.setAttribute('stroke-width', '1.8');
  svg.setAttribute('stroke-linecap', 'round');
  svg.setAttribute('stroke-linejoin', 'round');
  svg.setAttribute('aria-hidden', 'true');
  const path = document.createElementNS('http://www.w3.org/2000/svg', 'path');
  path.setAttribute('d', GLYPHS[name] || MODULE_ICONS[name] || MODULE_ICONS._default);
  svg.append(path);
  return svg;
}

/* The menu section a hue belongs to: network, storage, apps, device. */
function hueOf(section) {
  return 'h-' + (Object.prototype.hasOwnProperty.call(SECTIONS, section) ? section : 'network');
}

/* --- traffic chart -------------------------------------------------------
 *
 * The one piece of the mockup's situation board with no data behind it yet:
 * every range button in the mockup (1h/24h/7d/30d) implies history stored
 * somewhere, and nothing in this panel stores one -- net's own front-page
 * card computes a rate from two consecutive samples and keeps neither. Rather
 * than build a chart that offers ranges it cannot honour, this buffers a
 * short live window itself, client-side, and says exactly how much of one it
 * has. A real multi-range history is backend work, not a frontend illusion
 * of one.
 *
 * Drawn as two overlapping stepped areas on one linear scale since 1.91.13
 * -- see trafficArea() below, which records the four designs before it.
 */
const SVG_NS = 'http://www.w3.org/2000/svg';

/* A smoothed line through points, for the sparklines. (The traffic chart
 * no longer uses it: it draws steps -- see trafficArea.)
 *
 * Smoothed with a simple midpoint cubic Bezier between consecutive points
 * (the control points sit at the horizontal midpoint of each segment,
 * carrying the previous and next point's height) rather than left as
 * straight joined segments -- the same effect a charting library's own
 * "curve tension" setting produces, without pulling one in for a handful of
 * lines of path math.
 */
function smoothPath(points) {
  if (!points.length) return '';
  let d = `M${points[0][0].toFixed(1)},${points[0][1].toFixed(1)}`;
  for (let i = 0; i < points.length - 1; i++) {
    const [x0, y0] = points[i];
    const [x1, y1] = points[i + 1];
    const mx = ((x0 + x1) / 2).toFixed(1);
    d += ` C${mx},${y0.toFixed(1)} ${mx},${y1.toFixed(1)} ${x1.toFixed(1)},${y1.toFixed(1)}`;
  }
  return d;
}


/* A sparkline: one series, no axes, no labels.
 *
 * Separate from trafficArea rather than a mode of it. That function
 * handles two series, gap splitting, gradient fills and a supplied
 * maximum, because a chart somebody reads values off needs all of it.
 * This is a shape inside a card, read only for its direction -- and a
 * single function trying to be both would carry options that mean nothing
 * in one of the two uses.
 */
function sparkline(values, { width = 300, height = 34, zero = false, kind = '', label = 'Recent trend' } = {}) {
  const node = (tag, attrs) => {
    const n = document.createElementNS(SVG_NS, tag);
    for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, v);
    return n;
  };
  const root = node('svg', {
    viewBox: `0 0 ${width} ${height}`, width: '100%', height,
    preserveAspectRatio: 'none', class: kind ? 'spark ' + kind : 'spark', role: 'img',
  });
  const title = node('title', {});
  title.textContent = label;
  root.append(title);
  /* A value that is not a number is a gap (1.124.0: the Devices card's
   * hour has readings with nothing in them -- a counter that went back, a
   * device not yet seen). Drawn as a break in the line, never as a zero. */
  const known = values.filter((v) => typeof v === 'number' && Number.isFinite(v));
  if (known.length < 2) return root;

  /* Scaled between the series' own low and high, not from zero.
   *
   * A connection count that sits between 2,000 and 2,100 all day is a
   * flat line at the top of a zero-based chart, which says nothing. The
   * question this answers is "is it rising", so the range that matters is
   * the range it moves in. A rate is the other question -- how much --
   * and is drawn from zero (`zero`), or an idle device's flutter would
   * fill the box.
   */
  const lo = zero ? 0 : Math.min(...known);
  const hi = Math.max(...known);
  // A flat series has no range to scale into; draw it down the middle
  // rather than dividing by zero.
  const span = hi - lo || 1;
  const x = (i) => (i / (values.length - 1)) * width;
  const y = (v) => height - 2 - ((v - lo) / span) * (height - 4);

  const runs = [];
  let run = [];
  values.forEach((v, i) => {
    if (typeof v === 'number' && Number.isFinite(v)) run.push([x(i), y(v)]);
    else if (run.length) { runs.push(run); run = []; }
  });
  if (run.length) runs.push(run);
  for (const pts of runs) {
    if (pts.length < 2) continue;
    const line = smoothPath(pts);
    const x0 = pts[0][0].toFixed(1);
    const x1 = pts[pts.length - 1][0].toFixed(1);
    root.append(node('path', {
      d: `${line} L${x1},${height} L${x0},${height} Z`,
      class: 'spark-fill', stroke: 'none',
    }));
    root.append(node('path', { d: line, class: 'spark-line', fill: 'none' }));
  }
  return root;
}

export function trafficArea(samples, {
  /* 600x110, down from 200 in two steps.
   *
   * The trace was taller than it needed to be: a throughput chart is read
   * for its shape over time, and extra height adds no resolution anybody
   * uses while pushing the clients and connections cards below the fold
   * on a laptop.
   *
   * Everything here scales from `height` -- the y mapping, the fill, the
   * baseline -- so this is the only number that changes. The width stays
   * at 600 because the SVG is drawn at 100% and preserveAspectRatio is
   * none, so width is a coordinate space rather than a size.
   */
  /* 110 was one plot's worth of height carrying two.
   *
   * With a mirror the box had to be tall enough for a trace in each
   * direction from a midline. Two plots stacked from their own floors
   * need less: at 88 each band is 32 units, which is enough shape to read
   * and stops the card being mostly empty -- which is what it looked like
   * on a real dashboard, a thin squiggle in a large white box.
   */
  width = 600, height = 88, max = 1, expectedGap = 0,
  /* The window the x axis spans, and the instant its right edge is. Passed
   * in rather than derived from the samples -- see the note below on why
   * deriving them made the chart breathe. */
  windowSec = 60, now = undefined,
} = {}) {
  const node = (tag, attrs) => {
    const n = document.createElementNS(SVG_NS, tag);
    for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, v);
    return n;
  };
  const root = node('svg', {
    viewBox: `0 0 ${width} ${height}`, width: '100%', height,
    preserveAspectRatio: 'none', role: 'img',
  });
  const title = node('title', {});
  title.textContent = 'Recent WAN throughput, down and up';
  root.append(title);

  if (samples.length < 2) {
    root.setAttribute('preserveAspectRatio', 'xMidYMid meet');
    const t = node('text', { x: width / 2, y: height / 2 + 4, 'text-anchor': 'middle', class: 'spark-empty' });
    t.textContent = 'filling\u2026';
    root.append(t);
    return root;
  }

  /* No gradients any more (1.91.13). Both directions are flat, translucent
   * fills under their own line, as UniFi draws them -- the operator's
   * reference -- and two gradients overlapping would muddy each other where
   * a flat wash stays readable through the other one. */

  /* `max` is the caller's scale hint and is deliberately not used here.
   *
   * It is the largest value the caller has seen, smoothed -- which is
   * exactly the figure that lets one burst flatten a minute of traffic.
   * The ceiling is worked out below from what is actually on screen.
   */
  /* Positioned by real elapsed time, not array index. History arrives at a
   * coarser resolution (one point per 60s, from the server's own ticker)
   * than the live tail this buffer appends every 5s; spacing every point
   * equally regardless of how far apart in time they actually are would
   * compress an hour of history into the same width as a minute of live
   * samples and draw the join between them as a lie about pacing. */
  /* A fixed window, anchored to now -- not to the samples.
   *
   * This used to span samples[0] to samples[last], so *both ends moved on
   * every paint*. The newest sample was always pinned to the right edge
   * and the oldest to the left, which meant the whole trace rescaled
   * horizontally twice a second: a moment ten seconds old sat at a
   * different x depending on what else happened to be in the buffer.
   *
   * With a transition on top, that reads as the curve breathing in and
   * out rather than scrolling. Worse while the window fills, because the
   * span grows every tick; worse again once it is full, because the
   * amount each point drifts depends on the exact spacing of whatever is
   * in the buffer, so the drift is uneven. That is the jerkiness.
   *
   * Anchored to a wall-clock window instead, so a moment maps to one
   * place for as long as it is on screen and every point travels left at
   * the same rate. Which is what a scrolling chart is.
   */
  const tEnd = now === undefined ? samples[samples.length - 1].at : now;
  const tSpan = Math.max(1, windowSec);
  const t0 = tEnd - tSpan;
  const x = (at) => (at - t0) / tSpan * width;

  /* The scale is worked out HERE, after t0 and tEnd exist.
   *
   * It was written above them, where the old fixed scale had been. The
   * window bounds are `const`, so reading them earlier is a temporal dead
   * zone: every paint threw "Cannot access 't0' before initialization"
   * and the chart simply stopped drawing.
   *
   * `make check` passed. The module-import check loads the file, which is
   * enough to catch a duplicate declaration and not enough to catch a
   * reference that only runs when something is drawn -- so this shipped
   * and the operator found a chart that had stopped working entirely.
   */
  /* ONE PLOT, BOTH DIRECTIONS, ONE LINEAR SCALE (1.91.13).
   *
   * The fifth design, and the first taken from a picture of what the
   * operator wanted rather than reasoned towards: UniFi's throughput card.
   * The four before it are recorded here because each failed differently:
   *
   *   mirror          the midline had all the weight and down-is-up is a
   *                   convention the reader has to hold
   *   two bands       shared scale, so upload went blank
   *   a scale each    one burst still flattened download
   *   p95 + clipping  on bursty traffic the 95th percentile sits in the
   *                   idle gaps, so everything was clipped
   *   two lanes, a    (1.9x) each lane scaled to its own peak; the operator
   *   scale each      was still not happy with it -- two thin lines with
   *                   gaps, in a mostly empty box
   *
   * Now: download and upload overlaid on one plot, each a stepped line over
   * a flat translucent fill of its own colour, against ONE linear scale
   * that is the larger of their peaks, rounded up. Linear was the
   * operator's choice over a square-root scale, knowing that one burst
   * flattens the rest -- it is what UniFi does and what people read
   * correctly without being told.
   *
   * STEPS, not curves: a rate is measured over an interval and holds for
   * it. A smoothed curve draws values between samples that were never
   * measured and rounds off the edges of a burst. A step says exactly
   * "this much, for this long".
   */
  const top = 12;
  const base = height - 2;
  const plotH = base - top;

  const visible = samples.filter((sm) => sm.at >= t0 && sm.at <= tEnd);
  const peakOf = (pick) => visible.reduce((m, sm) => Math.max(m, pick(sm) || 0), 0);

  /* Rounded up to 1/1.5/2/3/4/5/6/8 times a power of ten.
   *
   * Not the raw peak: that changes on every tick and a chart whose axis
   * moves continuously is one where the shape means nothing from one
   * second to the next. Snapping gives stickiness with no hysteresis to
   * tune.
   *
   * A 10Kb/s floor so an idle line stays flat near zero rather than
   * scaling to its own jitter and drawing a mountain range out of
   * nothing.
   */
  const niceScale = (v) => {
    if (!(v > 0)) return 1;
    const mag = 10 ** Math.floor(Math.log10(v));
    for (const step of [1, 1.5, 2, 3, 4, 5, 6, 8, 10]) {
      if (v <= step * mag) return step * mag;
    }
    return 10 * mag;
  };
  const span = niceScale(Math.max(peakOf((sm) => sm.in), peakOf((sm) => sm.out), 10000));
  const y = (v) => base - Math.max(0, Math.min(v, span)) / span * plotH;

  /* Split into runs only at a REAL gap: 30 seconds, or four sampling
   * intervals if those are longer.
   *
   * A counter reset -- every restart of the net module causes one -- makes
   * the server drop that sample, and drawn as one line the trace shot
   * across the hole. So holes split the line. But the threshold was four
   * intervals and nothing else, which for the live chart's half-second
   * poll is two seconds: on the operator's Raspberry Pi a poll answered a
   * little late was enough, and the trace came out in pieces (1.91.12's
   * screenshot, and "please no more broken lines"). A step holds its value
   * across a late sample anyway, which is what a rate does; only a stretch
   * with nothing to hold for half a minute is shown as nothing.
   *
   * The caller's expected spacing, not the median of what is here: the
   * series mixes resolutions (60-second history, half-second live tail)
   * and a number derived from it describes whichever is more numerous. */
  const maxGap = Math.max(expectedGap > 0 ? expectedGap * 4 : 0, 30);

  const runs = [[samples[0]]];
  for (let i = 1; i < samples.length; i++) {
    if (samples[i].at - samples[i - 1].at > maxGap) runs.push([]);
    runs[runs.length - 1].push(samples[i]);
  }

  /* A stepped path: each sample's rate held until the next one arrives.
   * Step-before -- the rate a sample reports was measured over the interval
   * that ENDS at it, so the level is drawn from the previous sample to
   * this one. */
  const stepPath = (run, pick) => {
    let d = `M${x(run[0].at).toFixed(1)},${y(pick(run[0])).toFixed(1)}`;
    for (let i = 1; i < run.length; i++) {
      const xi = x(run[i].at).toFixed(1);
      d += ` H${xi} V${y(pick(run[i])).toFixed(1)}`;
    }
    return d;
  };

  /* Fills first, then lines, so neither line is ever under the other
   * direction's wash. Download before upload in each layer. */
  const fills = [];
  const lines = [];
  for (const run of runs) {
    if (run.length < 2) continue;
    const x0 = x(run[0].at).toFixed(1);
    const x1 = x(run[run.length - 1].at).toFixed(1);
    for (const [dir, pick] of [['down', (sm) => sm.in], ['up', (sm) => sm.out]]) {
      const d = stepPath(run, pick);
      /* The fill closes under its own run rather than the whole chart
       * width, or a run would shade the gap beside it. */
      fills.push(node('path', {
        d: `${d} V${base} H${x0} Z`, class: 'traffic-fill ' + dir, stroke: 'none',
      }));
      lines.push(node('path', { d, class: 'traffic-line ' + dir, fill: 'none' }));
    }
  }
  root.append(...fills, ...lines);

  /* The floor and the ceiling. Faint -- references, not a grid. The
   * ceiling is dashed and named at the right (the label is HTML, below),
   * so the one number needed to read the height is on the chart. */
  root.append(
    node('line', { class: 'traffic-mid', x1: 0, x2: width, y1: base, y2: base }),
    node('line', { class: 'traffic-ceil', x1: 0, x2: width, y1: top, y2: top }));

  /* THE LABELS ARE HTML, laid over the plot -- not SVG text inside it.
   *
   * The plot is drawn 600 units wide and stretched to fill the card with
   * preserveAspectRatio="none", at a fixed height. That is right for the
   * traces and wrong for text: on a wide card every glyph is stretched
   * about 3.3x horizontally, which reads as a wide monospace face. Three
   * releases went on that as a font problem before it was seen to be
   * geometry; render-check.mjs now refuses text inside a stretched SVG.
   *
   * One label now, the ceiling -- the legend above names the colours. */
  const labels = el('div', { class: 'traffic-labels' },
    el('div', { class: 'traffic-lbl' },
      el('span', { class: 'ceil', text: rate(span) })));

  /* The plot and its labels together, so callers still get one node. */
  /* Its scale, for a reading laid over it (1.173.0, the hover's dots). */
  return el('div', {
    class: 'traffic-plot', 'data-scale': String(span), 'data-geo': [top / height, base / height].join(' '),
  }, root, labels);
}

/* Kept for the whole session, not per view: leaving the dashboard and coming
 * back should not empty the window that was already filling, the way
 * navigating away from the firewall page does not forget its own charts.
 *
 * Seeded from real, persisted history on first mount (see
 * internal/api/traffic_history.go) rather than starting empty and filling
 * live over several minutes -- that gap, and the fact that nothing behind it
 * survived a closed tab, was the whole reason that storage exists. Trimmed
 * to TrafficRetention as time passes, matching what the server itself keeps,
 * rather than a fixed point count: a point count could not tell 24 hours of
 * coarse history from five minutes of dense live samples, and the server's
 * own retention is the one true answer to "how much of this is worth
 * keeping". */
const TRAFFIC_RETENTION_MS = 24 * 60 * 60 * 1000;

/* What the chart draws, which is not what the buffer keeps.
 *
 * The buffer holds 24 hours because the peak figures need it and because
 * the server keeps that much. The chart drew all of it, which at a
 * five-second tail is some 17,000 points squeezed into a few hundred
 * pixels -- every pixel holding dozens of samples, so the line became a
 * solid band of noise rather than a curve. The mockup draws sixty seconds
 * and looks like a chart.
 *
 * Fifteen minutes rather than the mockup's sixty seconds: at a
 * five-second poll, a minute is twelve points, and a chart that holds
 * twelve points redraws its whole shape every tick. Fifteen minutes is
 * ~180 points -- dense enough to read as a curve, short enough that one
 * busy moment is visible rather than averaged away.
 */
/* Sixty seconds, as the mockup has it, with a labelled axis to say so.
 *
 * It was fifteen minutes, chosen at 1.8.1 on the reasoning that a minute
 * at 500ms is only 120 points and redraws its whole shape every tick.
 * That reasoning was wrong about what the chart is for: it is a live
 * trace, and a shape that changes as traffic changes is the point. What
 * fifteen minutes actually produced was a line that scrolled endlessly
 * with no indication of how much time it covered -- the user's "just
 * keeps going forever and piling up".
 *
 * 120 points across ~600px is also two pixels per point, which needs no
 * reduction at all and draws as a curve rather than a band.
 */
const CHART_WINDOW_MS = 60 * 1000;

/* How often the chart samples, and why it is not the old five seconds.
 *
 * The mockup says "updating every half second", and that is what makes its
 * chart look alive rather than like a bar graph redrawing. It was not
 * possible against /api/m/net/overview, which shells out to ip(8) and runs
 * the role inference over every interface -- fine for a page about the
 * network, absurd 120 times a minute for two numbers.
 *
 * /counters reads two files out of sysfs and nothing else, so the cost is
 * now proportionate. 500ms with a 15-minute window is 1,800 points, which
 * is dense enough to look continuous and few enough to draw.
 */
const CHART_TICK_MS = 500;

/* The plot's coordinate width: trafficArea's own default, passed to it
 * rather than assumed, because the slide below is measured in it. */
const TRAFFIC_VIEW_WIDTH = 600;

/* How long live samples are kept, which is not the retention window.
 *
 * TRAFFIC_RETENTION_MS is 24 hours because the peak figures want a day and
 * the server keeps that much. Applying it to live samples at 500ms means
 * 172,800 objects in a tab left open overnight -- about 8MB, grown all
 * day, filtered twice a second by paint(). The peaks do not need
 * half-second resolution to find a day's maximum; the server's own
 * 60-second history already covers that, and it is what the peaks read.
 *
 * So live samples are kept a little longer than the chart draws -- enough
 * that the window is always full, not enough to accumulate. Anything older
 * is the coarse history's job.
 */
const LIVE_RETENTION_MS = 20 * 60 * 1000;
let trafficBuf = [];
let trafficSeeded = false;
/* The WAN the chart is following, recorded by its poll so the card above
 * it can name the same interface without fetching again. Module-scoped
 * beside the buffer it belongs with. */
let trafficWAN = '';

/* The interface the chart is drawing, when somebody has chosen one.
 *
 * Empty means "whichever holds the default route", which is the right
 * default and the only one that keeps working when an uplink changes
 * name. A chosen name overrides it -- including one that has since gone
 * away, which the card says rather than silently falling back: a chart
 * quietly showing a different interface than the one named is worse than
 * one that says the chosen interface is missing.
 */
let trafficPick = '';

/* Every interface worth offering, from the last overview. */
let trafficIfaces = [];
/* The chart's vertical scale, held across paints.
 *
 * Module-scoped beside the buffer because it is state about the drawing
 * rather than about the data, and it has to survive a redraw -- a scale
 * recomputed from scratch every tick is what made the curve pulse.
 */
let chartScale = 0;
let chartScaleLow = 0;
/* Whether the scale is currently easing downwards. Separate from the
 * counter because starting a shrink and continuing one are different
 * questions -- conflating them stalled the descent partway. */
let chartShrinking = false;
function trafficIface() { return trafficPick || trafficWAN; }

/* The time axis under the traffic chart: five marks at 0, 25, 50, 75 and
 * 100% of the plot's width, and a note on a line of its own.
 *
 * The note used to be a sixth child of the same `justify-content:
 * space-between` row as the marks, so six items were spread evenly and
 * "now" sat four-fifths of the way along while the trace ran to the right
 * edge -- in both themes in the operator's 1.91.13 screenshots, and ever
 * since the note was added. Positioned rather than spread now, so each
 * mark is where its time is whatever the labels' widths.
 *
 * Exported so render-check can hold it to that. */
export function timeAxis() {
  const marks = [0, 1, 2, 3, 4].map((i) => el('span', { class: 'xax-mark m' + i }));
  const axisNote = el('span', { class: 'axnote' });
  const axis = el('div', { class: 'xax' },
    el('div', { class: 'xax-marks' }, ...marks), axisNote);
  const setAxis = (labels) => {
    labels.forEach((t, i) => {
      if (marks[i] && marks[i].textContent !== t) marks[i].textContent = t;
    });
  };
  return { axis, axisNote, setAxis };
}

/* The hover (1.173.0, decision 313) is a dot on each line and a small
 * label of the time and both figures beside them. */
export function dashboardChart(opts = {}) {
  const wrap = el('div', { class: 'card chart dash-chart' });
  // The dots and their label, laid over the plot; the scale they are read against.
  const dotDown = el('span', { class: 'tdot down', hidden: true });
  const dotUp = el('span', { class: 'tdot up', hidden: true });
  const dotLabel = el('span', { class: 'tdotlabel', hidden: true },
    el('span', { class: 'tdotwhen' }), el('span', { class: 'tdotv down' }), el('span', { class: 'tdotv up' }));
  let geo = null;
  /* Where the drawing's top and floor are, as fractions of its height,
   * and the figure at the top; none while it is still filling. */
  const geoOf = (plot) => {
    const g = plot.getAttribute('data-geo');
    const [top, base] = g ? g.split(' ').map(Number) : [];
    geo = g ? { top, base, scale: Number(plot.getAttribute('data-scale')) } : null;
  };

  /* A legend, not a second readout.
   *
   * It used to repeat the live figures -- "4.2Kb/s down · 7Kb/s up" --
   * directly beneath the same two numbers in 40px type. The same fact
   * twice on one card, the second time too small to read from across a
   * room and too close to be a separate thought.
   *
   * What the chart actually needs saying is which colour is which, since
   * two traces overlap and neither is labelled. So: the words, with their
   * colour, and no numbers.
   */
  /* The hover readout.
   *
   * A trace shows shape; somebody who spots a peak wants the number at
   * it, and the alternative is reading it off a y axis this chart does
   * not draw. The legend doubles as the readout -- the words become
   * figures under the pointer and go back to words when it leaves, so
   * nothing moves and no tooltip covers the trace it is describing.
   */
  let hoverShown = [];
  let hoverEnd = 0;

  /* The window the pointer is reading across.
   *
   * The hover used CHART_WINDOW_MS -- the sixty-second live window --
   * whatever was on screen. On a 24-hour view it searched a
   * sixty-second slice of a span 1440 times wider, so every position
   * but the far right found nothing within its threshold and the
   * readout never appeared. Which is exactly what the user saw: the
   * pointer worked on 60s and on nothing else.
   *
   * Set beside hoverShown and hoverEnd by whichever paint drew last,
   * because only that paint knows what it drew.
   */
  let hoverWindowSecs = CHART_WINDOW_MS / 1000;

  /* The window selector.
   *
   * Three spans backed by three different things, which is why the
   * labels say durations rather than resolutions -- nobody picking a
   * range cares which table answers it:
   *
   *   60s   the live buffer, half-second samples, polled
   *   24h   net_traffic, one-minute readings, cumulative counters
   *   30d   net_traffic_5m, five-minute buckets, already rates
   *
   * Radio buttons rather than a dropdown: three options that are
   * compared against each other, where a dropdown hides two of them
   * behind a click and makes the current one look like a setting rather
   * than a view.
   */
  let span = '60s';
  const spanButtons = new Map();
  const setSpan = (next) => {
    if (span === next) return;
    span = next;
    for (const [k, b] of spanButtons) {
      b.className = 'spanpick' + (k === next ? ' on' : '');
      b.setAttribute('aria-pressed', k === next ? 'true' : 'false');
    }
    loadSpan();
    if (opts.onSpan) opts.onSpan(next);
  };
  const spans = el('div', { class: 'spanpicks', role: 'group' });
  /* Four steps, not three.
   *
   * 60s -> 24h -> 30d was two jumps of a thousandfold each, so there was
   * no way to look at "this morning". An hour comes from the same
   * one-minute readings as the day -- it is the same request, sliced --
   * which is why it costs nothing to offer.
   */
  for (const [key, label] of [['60s', '60s'], ['1h', '1h'], ['24h', '24h'], ['30d', '30d']]) {
    const b = el('button', {
      class: 'spanpick' + (key === '60s' ? ' on' : ''),
      type: 'button', text: label,
      'aria-pressed': key === '60s' ? 'true' : 'false',
    });
    if (b.addEventListener) b.addEventListener('click', () => setSpan(key));
    spanButtons.set(key, b);
    spans.append(b);
  }

  /* `plotbody`, not `body`: the stylesheet's `.dash-chart .body` rules --
   * the padding that lines the plot up with the time axis under it, and
   * the crosshair -- never applied, because this element had no class at
   * all, and `.body` itself is the app shell's full-height layout class
   * (found at 1.91.14, from the operator's screenshot: the plot ran edge to
   * edge while the axis was inset). */
  const body = el('div', { class: 'plotbody' });

  /* One hit area, not a target per point: at 120 samples across 600
   * units a per-point target is five units wide and impossible to hit on
   * purpose. The nearest sample to the pointer's x is the honest answer
   * to "what was happening there".
   */
  let pointer = null;
  const readOut = (ev) => {
    pointer = ev;
    if (!hoverShown.length || !body.getBoundingClientRect) return;
    /* Across the drawing itself rather than the padded box around it,
     * so a dot lands on the sample under the pointer. */
    const drawn = body.querySelector && body.querySelector('svg');
    const box = (drawn || body).getBoundingClientRect();
    if (!box.width) return;
    const frac = Math.max(0, Math.min(1, (ev.clientX - box.left) / box.width));
    /* Seconds, to match the buffer. hoverEnd is a sample's own `at`,
     * which is Unix seconds; subtracting a millisecond window from it put
     * the pointer's position weeks in the past and the nearest-sample
     * search never found anything within its threshold. */
    const windowSecs = hoverWindowSecs;
    const at = (hoverEnd - windowSecs) + frac * windowSecs;

    let best = null;
    let bestGap = Infinity;
    for (const s of hoverShown) {
      const gap = Math.abs(s.at - at);
      if (gap < bestGap) { bestGap = gap; best = s; }
    }
    /* Nothing over a stretch with no samples: a gap in the data is not a
     * reading of zero, which is the same reason the chart draws those
     * stretches empty. */
    if (!best || bestGap > windowSecs / 20) {
      dotsOff();
      /* Back to whatever the span was saying. */
      axisNote.textContent = spanNote;
      return;
    }
    dotsAt(best);
  };

  /* The dots: where each line is at that sample, and beside them when it
   * was and both figures; on the left of the dots past the middle. */
  const whenWords = (best) => {
    // The house's clock (1.207.0), as the rest of the page says times.
    const when = new Date(best.at * 1000);
    const secs = ':' + String(when.getUTCSeconds()).padStart(2, '0');
    return hoverWindowSecs <= 60 ? hhmm(when) + secs
      : hoverWindowSecs <= 86400 ? hhmm(when) : dateTimeText(when);
  };
  const dotsAt = (s) => {
    if (!geo) return;
    const fx = Math.max(0, Math.min(1, (s.at - (hoverEnd - hoverWindowSecs)) / hoverWindowSecs));
    const fy = (v) => geo.base - Math.max(0, Math.min(v, geo.scale)) / geo.scale * (geo.base - geo.top);
    /* In pixels over the drawing, which sits inset in the plot. */
    const svg = body.querySelector && body.querySelector('svg');
    if (!svg) return;
    const r = svg.getBoundingClientRect();
    const t = plot.getBoundingClientRect();
    /* The boxes are on the screen and the dots' places in the page's own
     * pixels; on a phone the page is zoomed (decision 314), so the two
     * differ by that much. */
    const z = plot.offsetWidth ? t.width / plot.offsetWidth : 1;
    const px = (f) => ((r.left - t.left + f * r.width) / z).toFixed(1) + 'px';
    const py = (f) => ((r.top - t.top + f * r.height) / z).toFixed(1) + 'px';
    dotDown.style.setProperty('left', px(fx));
    dotDown.style.setProperty('top', py(fy(s.in)));
    dotUp.style.setProperty('left', px(fx));
    dotUp.style.setProperty('top', py(fy(s.out)));
    const [w, d, u] = dotLabel.children;
    w.textContent = whenWords(s);
    d.textContent = 'down ' + rate(s.in);
    u.textContent = 'up ' + rate(s.out);
    dotLabel.classList.toggle('left', fx > 0.6);
    dotLabel.style.setProperty('left', px(fx));
    dotLabel.style.setProperty('top', py(Math.min(fy(s.in), fy(s.out))));
    dotDown.hidden = dotUp.hidden = dotLabel.hidden = false;
  };
  const dotsOff = () => { dotDown.hidden = dotUp.hidden = dotLabel.hidden = true; };

  const readOff = (ev) => {
    /* A finger lifting leaves the plot too; the reading it tapped for
     * stays until another tap. */
    if (ev && ev.pointerType === 'touch') return;
    pointer = null;
    dotsOff();
  };

  if (body.addEventListener) {
    body.addEventListener('pointermove', readOut);
    body.addEventListener('pointerdown', readOut);
    body.addEventListener('pointerleave', readOff);
  }

  /* The time axis, from the mockup. Fixed labels rather than computed
   * ones: the window is a constant, so the ticks are always the same five
   * marks and recomputing them on every paint would be work for an
   * unchanging answer. */
  /* The ticks follow the span.
   *
   * They were five fixed marks, which was right while the window was a
   * constant. A month view labelled "45s" would be a chart lying about
   * its own axis -- the most confident kind of wrong a graph can be.
   */
  const { axis, axisNote, setAxis } = timeAxis();
  setAxis(['60s ago', '45s', '30s', '15s', 'now']);
  /* The plot and what is laid over it, in one box the dots are placed in. */
  const plot = el('div', { class: 'tplot' }, body, dotDown, dotUp, dotLabel);
  wrap.append(plot, axis);

  /* Two retentions, because the buffer holds two kinds of sample.
   *
   * Coarse server history keeps the full day, for the peaks. Live samples
   * are dropped after LIVE_RETENTION_MS -- at 500ms a day of them is
   * 172,800 objects and growing, and nothing reads them beyond the
   * fifteen-minute window the chart draws.
   *
   * Rebuilt rather than shifted from the front: the two kinds are
   * interleaved by timestamp, so the oldest element is not necessarily
   * the next one to drop.
   */
  const trim = () => {
    /* By the machine's clock, not this browser's: the samples carry the
     * machine's times, and a laptop five minutes out would trim five
     * minutes too many or too few. The newest sample is the machine's
     * "now". */
    let newest = 0;
    for (const s of trafficBuf) if (s.at > newest) newest = s.at;
    const now = newest ? newest * 1000 : Date.now();
    const histCutoff = now - TRAFFIC_RETENTION_MS;
    const liveCutoff = now - LIVE_RETENTION_MS;
    trafficBuf = trafficBuf.filter((s) => {
      const ms = s.at * 1000;
      return s.live ? ms >= liveCutoff : ms >= histCutoff;
    });
  };

  /* What a non-live span is showing, fetched once per selection.
   *
   * Held apart from trafficBuf, which the poll keeps appending to. A
   * chart showing a month must not be nudged by a sample arriving every
   * half second -- and the live poll keeps running because the 60s view
   * has to be current the moment somebody switches back to it.
   */
  let spanSamples = null;
  let spanNote = '';

  /* The WAN's name, remembered at module scope.
   *
   * `ifaceName` was a PARAMETER of seed(), so loadSpan referenced a name
   * that does not exist in its scope and threw a ReferenceError on every
   * click. The chart froze -- paint() had already begun returning early
   * for a stored span -- and the axis never changed, which is exactly
   * what the user saw twice.
   *
   * The same shape as the missing `clientFails` at 1.36.2, and ui-smoke
   * missed it for the same reason both times: the throw happens when
   * somebody presses the control, and building the view does not press
   * anything.
   */
  let wanIface = '';

  const loadSpan = async () => {
    if (span === '60s') {
      spanSamples = null;
      spanNote = '';
      paint();
      return;
    }
    if (!wanIface) return;
    try {
      /* 1h and 24h are the same request: the fine tier holds 48 hours and
       * an hour is a slice of it. Asking the server for a shorter range
       * would be a second endpoint for arithmetic the client can do. */
      const q = '/api/net-history?interface=' + encodeURIComponent(wanIface)
        + (span === '30d' ? '&span=month' : '');
      const got = await api(q);

      if (span === '30d') {
        /* Already rates, and the caller must not difference them again --
         * differencing an average is meaningless. The peak is carried
         * alongside so the chart can show what the average hides. */
        spanSamples = (got.buckets || []).map((b) => ({
          /* SECONDS. Date.parse gives milliseconds, and every other
           * timestamp in this buffer is seconds -- so every 30-day point
           * landed about 46,000 years in the future, outside the window,
           * and the chart drew nothing. The rollup was working and had
           * 1675 buckets in it the whole time.
           *
           * The sixth instance of this unit, and the first the check did
           * not catch: it reads lines that mention `at` AND a factor of
           * 1000, and this one has no 1000 in it at all. */
          at: Date.parse(b.At || b.at) / 1000,
          in: b.InAvg !== undefined ? b.InAvg : b.in_avg,
          out: b.OutAvg !== undefined ? b.OutAvg : b.out_avg,
          inPeak: b.InPeak !== undefined ? b.InPeak : b.in_peak,
          outPeak: b.OutPeak !== undefined ? b.OutPeak : b.out_peak,
        }));
        spanNote = 'five-minute averages';
      } else {
        const all = (got.samples || []).map((s) => ({ at: s.at, in: s.in, out: s.out }));
        if (span === '1h') {
          /* SECONDS, because that is what this buffer is in throughout:
           * the live poll stores `now / 1000` and the history endpoint
           * sends Unix seconds. Comparing against Date.now() in
           * milliseconds put the cutoff forty-six years in the future, so
           * every sample was filtered out and the hour view came up
           * empty -- with the axis unchanged, because paintSpan returns
           * early on an empty list. */
          const from = (Date.now() - 60 * 60 * 1000) / 1000;
          spanSamples = all.filter((s) => s.at >= from);
        } else {
          spanSamples = all;
        }
        spanNote = 'one-minute readings';
      }
      /* paintSpan, not paint.
       *
       * paint() returns immediately for a non-live span -- that is what
       * stops the poll redrawing a month twice a second -- so routing
       * this through it meant the data was fetched and then nothing was
       * drawn. Clicking 24h or 30d did nothing at all, which is how it
       * shipped and how the user found it.
       *
       * The two callers want different things and now say so: the poll
       * asks paint() to draw the live view, and loadSpan asks paintSpan()
       * to draw what it just fetched.
       */
      paintSpan();
    } catch {
      spanSamples = [];
      spanNote = 'not available';
      paintSpan();
    }
  };

  /* Drawing a stored span.
   *
   * Simpler than the live path because there is no scale hysteresis and
   * no gap detection to tune: the data is not arriving, so nothing
   * pulses and the window is exactly what was fetched. The scale is the
   * window's own, computed once.
   */
  const paintSpan = () => {
    if (!spanSamples || !spanSamples.length) {
      hoverShown = [];
      clear(body).append(trafficArea([], {}));
      /* Which span is empty, and why it might be.
       *
       * "nothing stored yet" on a 30-day view is true and useless: the
       * question somebody has is whether the panel is broken or whether
       * it simply has not been running that long. The five-minute rollup
       * began at 1.43.0, so on most machines it is the second -- and a
       * chart that says so is a chart nobody needs to investigate.
       */
      axisNote.textContent = span === '30d'
        ? 'nothing rolled up yet \u2014 the 30-day history fills five minutes at a time'
        : 'nothing stored for the last ' + (span === '1h' ? 'hour' : 'day');
      return;
    }
    /* The window is the SPAN ASKED FOR, not the extent of the data.
     *
     * It was first-sample to last-sample, so whatever existed was
     * stretched across the full width: three hours of readings drawn
     * edge to edge under an axis reading "24h ago". The chart said the
     * traffic went back a day when the panel had been running since
     * lunchtime -- which is not a rendering quirk, it is the chart
     * asserting something untrue about when things happened.
     *
     * Now the axis and the data agree: three hours of readings occupy
     * the right-hand eighth of a 24-hour view and the rest is empty,
     * which is what "no data that far back" looks like.
     */
    const spanSeconds = { '1h': 3600, '24h': 86400, '30d': 30 * 86400 }[span] || 3600;
    const last = Math.floor(Date.now() / 1000);
    const first = last - spanSeconds;
    /* SECONDS already. `at` is Unix seconds throughout this buffer -- the
     * live poll stores `now / 1000` and the history endpoint sends
     * cur.At.Unix() -- so dividing by a thousand made a 24-hour span
     * read as 86 seconds.
     *
     * Every sample then landed in the same pixel or beyond the right
     * edge, which draws as a flat line: the data was correct in the
     * database and correct in the reply, and the chart put it all in one
     * place. The third bug from this one unstated unit, after the hour
     * filter and the hover readout at 1.46.0.
     */
    const secs = Math.max(1, last - first);

    /* The PEAK sets the scale on a month view, not the average.
     *
     * A five-minute average of a quiet month is a flat line near zero
     * with one busy afternoon in it, and scaling to the averages would
     * put that afternoon off the top. The peaks are stored precisely so
     * this can be honest about them.
     */
    const vals = spanSamples
      .flatMap((s) => [s.inPeak ?? s.in, s.outPeak ?? s.out])
      .filter((v) => typeof v === 'number')
      .sort((a, b) => a - b);
    const max = Math.max(1, (vals[vals.length - 1] || 1) * 1.05);

    setAxis(
      span === '30d' ? ['30 days ago', '22d', '15d', '7d', 'now']
        : span === '1h' ? ['60m ago', '45m', '30m', '15m', 'now']
          : ['24h ago', '18h', '12h', '6h', 'now']);

    hoverShown = spanSamples;
    hoverEnd = last;
    hoverWindowSecs = spanSeconds;
    const drawnSpan = trafficArea(spanSamples, {
      max, windowSec: secs, now: last,
      /* Points are five minutes apart on a month and one minute on a
       * day; the gap threshold has to follow, or every ordinary interval
       * reads as a hole and the trace comes apart. */
      /* SECONDS, like every other timestamp here. This was in
       * milliseconds, so the gap threshold was a thousand times too
       * large and the line was drawn straight across a real outage
       * instead of breaking. The fifth instance of this unit. */
      expectedGap: span === '30d' ? 5 * 60 : 60,
    });
    geoOf(drawnSpan);
    clear(body).append(drawnSpan);
    axisNote.textContent = spanNote;
  };

  /* Slid, not stepped (1.187.2).
   *
   * Every reading moves the whole trace left by one tick: about five units
   * of six hundred, a few pixels, twice a second. Drawn as it arrives that
   * is a step, and a step twice a second reads as jerky. The shapes are NOT
   * morphed between -- that was tried and removed (see `.dash-chart path`
   * in app.css: it moved each point toward where its neighbour had been,
   * and drew peaks the data never had). The new drawing is moved by the
   * one amount it differs from the last by, so it starts exactly where the
   * old one was, and slides back to nought over the time between the two
   * readings. A rigid slide changes no value, only when it is drawn.
   *
   * From wherever the last slide had got to, not from nought: a reading a
   * little late finds the line still moving, and starting it again from
   * its resting place would jump it back. Not for a first draw, or after a
   * pause of more than two seconds, where there is nothing to bridge; and
   * not for somebody who asked for less movement. */
  let drawnAt = 0;
  const slide = (paths, dtSec) => {
    if (!paths.length || !(dtSec > 0) || dtSec > 2) return;
    try {
      if (window.matchMedia('(prefers-reduced-motion: reduce)').matches) return;
    } catch { /* no way to ask: it is moved */ }
    if (typeof getComputedStyle !== 'function') return;
    const shift = dtSec / (CHART_WINDOW_MS / 1000) * TRAFFIC_VIEW_WIDTH;
    for (const p of paths) {
      if (!p.style) continue;
      let at = 0;
      try {
        const m = /matrix\(([^)]+)\)/.exec(getComputedStyle(p).transform || '');
        if (m) at = parseFloat(m[1].split(',')[4]) || 0;
      } catch { /* not yet moved */ }
      p.style.transition = 'none';
      p.style.transform = 'translateX(' + Math.min(at + shift, shift * 3).toFixed(2) + 'px)';
    }
    // Read once, so the start is settled before the end is set.
    if (paths[0].getBoundingClientRect) paths[0].getBoundingClientRect();
    for (const p of paths) {
      if (!p.style) continue;
      p.style.transition = 'transform ' + dtSec.toFixed(3) + 's linear';
      p.style.transform = 'translateX(0px)';
    }
  };

  const paint = () => {
    /* A span other than the live one draws what was fetched, and nothing
     * the poll has appended since. */
    /* A stored span is drawn by loadSpan and by nothing else.
     *
     * The live poll keeps running -- the 60s view has to be current the
     * moment somebody switches back -- and it calls paint() twice a
     * second. Redrawing a month here would rebuild the SVG at that rate
     * to show data that cannot have changed, which is the fault the
     * dashboard spent 1.36.0 removing.
     */
    if (span !== '60s') return;

    setAxis(['60s ago', '45s', '30s', '15s', 'now']);
    axisNote.textContent = '';
    /* The newest *live* sample, not the newest in the buffer.
     *
     * The buffer also holds server-side history, and on a freshly opened
     * page that history is all there is -- so reading the last element
     * would put a 60-second average from some minutes ago in the legend
     * and call it "now". */
    const live = trafficBuf.filter((s) => s.live);
    const last = live.length ? live[live.length - 1] : null;
    if (!last) {
      // The legend is fixed text; nothing to clear.
      clear(body).append(trafficArea([], {}));
      return;
    }


    /* The window the chart draws, cut from the buffer the peaks use.
     * See CHART_WINDOW_MS: 24 hours of samples in a few hundred pixels is
     * a band of noise, not a line.
     *
     * Live samples only. The buffer also holds server-side history at
     * 60-second spacing, which is what makes the 24h peaks possible and is
     * useless here: fifteen minutes of it is fifteen points beside 1,800
     * live ones, and mixing the two resolutions in one series is what
     * broke the gap detection. The live tail covers the whole window
     * within a quarter of an hour of the page opening; until then the
     * chart is simply shorter, which is honest and was the behaviour
     * before history was seeded into it at all.
     *
     * History is still fetched and still in the buffer -- the peak
     * figures need it. It is just not drawn. */
    /* Milliseconds, both sides.
     *
     * This was `last.at - CHART_WINDOW_MS / 1000`, which subtracts SIXTY
     * MILLISECONDS from a millisecond timestamp -- so `shown` held the
     * entire live buffer, fifteen minutes of it, and only the last sixty
     * seconds were ever drawn.
     *
     * Harmless-looking, and it had two visible effects. The scale is
     * computed from `shown`, so a burst stayed in the calculation for a
     * quarter of an hour after it left the picture: a release upload
     * flattened the trace against the midline and it never recovered.
     * And the downsampling ran over 1,800 points to draw 120.
     *
     * The `/1000` belongs on the windowSec argument below, which wants
     * seconds. It was copied onto the line that wants milliseconds.
     */
    /* SECONDS (1.187.2). `at` is Unix seconds on a live sample -- the card's
     * own time -- so the window is CHART_WINDOW_MS / 1000. It was the
     * milliseconds subtracted from seconds: a cutoff sixty thousand seconds
     * back, so `shown` was every live sample the page held, up to twenty
     * minutes of them. Past nine hundred (about seven and a half minutes
     * open) the reduction below grouped them by position, and the groups
     * moved by one with every tick: the trace shimmered and jerked, and the
     * scale was worked out from twenty minutes rather than the minute on
     * screen, so a burst stayed in it long after it had left. */
    const windowSec = CHART_WINDOW_MS / 1000;
    const tickSec = CHART_TICK_MS / 1000;
    const cutoff = last.at - windowSec;
    let shown = live.filter((s) => s.at >= cutoff);
    let bucketed = false;

    /* Reduced to roughly one point per pixel.
     *
     * Fifteen minutes at 500ms is 1,800 samples drawn across about 600
     * pixels -- three per pixel, so two thirds of the work produces
     * detail finer than the display can resolve, and the smoothing runs
     * over control points closer together than the curve it draws. The
     * result reads as noise rather than as more information, which is
     * what "the chart goes weird after a while" looks like once the
     * window has filled.
     *
     * Reduced by taking the *maximum* of each bucket rather than the
     * first or an average: a chart of a network connection is read for
     * "how hard was it working", and averaging hides exactly the brief
     * bursts somebody is looking for. Dropping samples would hide them
     * too, at random.
     */
    const TARGET_POINTS = 600;
    let drawnGap = CHART_TICK_MS / 1000;
    if (shown.length > TARGET_POINTS * 1.5) {
      const bucket = Math.ceil(shown.length / TARGET_POINTS);
      const reduced = [];
      for (let i = 0; i < shown.length; i += bucket) {
        let pick = shown[i];
        for (let j = i + 1; j < i + bucket && j < shown.length; j++) {
          // Whichever direction is larger decides, so a burst in either
          // survives the reduction.
          if (Math.max(shown[j].in, shown[j].out) > Math.max(pick.in, pick.out)) {
            pick = shown[j];
          }
        }
        reduced.push(pick);
      }
      shown = reduced;
      bucketed = true;
      /* The reduction widens the spacing, so the gap threshold has to
       * follow it. Left at the raw tick, a bucket of three would put real
       * points 1.5s apart against a 2s threshold -- close enough that
       * ordinary jitter would start splitting the line into fragments,
       * which is the 1.8.0 bug again by a different route. */
      drawnGap = (CHART_TICK_MS / 1000) * bucket;
    }

    /* Scaled to the window on screen, not the whole buffer: a busy hour
     * this morning should not flatten the last quarter of an hour.
     *
     * The 90th percentile of every individual in and out reading, not
     * their sum per sample -- the two are drawn as independent
     * overlapping curves sharing one axis, so the scale has to cover
     * whichever reaches higher rather than their total. A percentile
     * rather than the maximum because one spike, often the dashboard's
     * own assets loading as the page opened, would otherwise set the
     * scale and flatten every ordinary reading into a barely visible
     * line. */
    const values = shown.flatMap((s) => [s.in, s.out]).sort((a, b) => a - b);
    const idx = Math.min(values.length - 1, Math.floor(values.length * 0.9));

    /* The 90th percentile, with headroom -- not the 90th percentile flat.
     *
     * Taken flat it is a ceiling that a tenth of the readings are above,
     * and anything above the ceiling is clamped. During a sustained
     * download that is not one clipped spike, it is the whole plateau:
     * the trace draws a flat line across the top for as long as the
     * transfer lasts, which is exactly when somebody is looking at it.
     * Seen at 200Mb/s -- flat-topped blocks where the shape should be.
     *
     * The percentile is still the right basis, and for the reason below:
     * the maximum lets one spike flatten every ordinary reading. What was
     * missing is room above it. A fifth more leaves the ordinary case
     * looking the same and stops the common heavy case from clipping.
     *
     * The true maximum is NOT used as a floor, though I tried it: taking
     * `max(p90 * 1.2, peak)` guarantees nothing clips and thereby
     * reinstates the exact fault the percentile exists to prevent -- one
     * spike among a minute of idle traffic sets the ceiling and flattens
     * everything else into a line at the bottom. Measured: a single
     * 200Mb/s sample took the scale from 0 to 200Mb/s.
     *
     * So a lone spike still clips, deliberately. It is one sample wide
     * and its height is not the story; the shape of the other fifty-nine
     * is. A sustained transfer is a different thing -- most of the window
     * is above the old ceiling, and a fifth of headroom covers it.
     */
    /* p99 as a floor, because p90 * 1.2 is not enough for a window that
     * is mostly burst.
     *
     * With half the window idle and half transferring, p90 sits inside
     * the burst and a fifth of headroom covers it. With most of the
     * window transferring at varying heights, p90 sits well below the
     * top and the trace clips flat across it -- which is what a release
     * upload looked like once the ring started seeding the minute before
     * the page opened.
     *
     * p99 of a sixty-second window is the second-highest sample, so a
     * LONE spike is still above it and still clips. That is the whole
     * point of not using the maximum: one sample wide, and its height is
     * not the story.
     */
    const p99 = values[Math.min(values.length - 1, Math.floor(values.length * 0.99))] || 1;
    const want = Math.max(Math.max(1, values[idx] || 1) * 1.2, p99);

    /* The scale is held, not recomputed freely.
     *
     * The 90th percentile of the visible window changes every tick as
     * samples enter and leave, so the whole curve moved vertically twice a
     * second whether or not the traffic had changed -- and with a
     * transition on top, that is the chart pulsing. The horizontal
     * rescaling was the other half of the same fault.
     *
     * It has to follow real changes, or a genuine surge would run off the
     * top. So: grow at once, because a reading above the scale cannot be
     * drawn and waiting would clip it; shrink only when the window has
     * been well below for a while, and then gradually.
     *
     * The asymmetry is the point. Traffic is spiky, and a scale that
     * chased every dip would spend its time recovering from the last one.
     */
    if (want > chartScale) {
      // A reading above the scale cannot be drawn, so this is immediate.
      chartScale = want;
      chartScaleLow = 0;
      chartShrinking = false;
    } else if (chartShrinking) {
      /* Already on the way down: keep going until it arrives.
       *
       * Separated from the decision to *start*, which is the bug this
       * replaces. The 0.35 band was gating both, so as the scale fell the
       * reading stopped being "well below" it -- at want=50 the descent
       * stalled dead at 143, because below that 50 is no longer under a
       * third of the scale. The scale could never get closer than 2.9x
       * the real value, and the chart sat permanently over-scaled with
       * the trace squashed into the bottom third.
       */
      chartScale += (want - chartScale) * 0.35;
      // Multiplying a remaining distance approaches and never arrives, so
      // the last stretch is taken in one step; 8% is under a pixel here.
      if (chartScale < want * 1.08) {
        chartScale = want;
        chartShrinking = false;
      }
    } else if (want < chartScale * 0.35) {
      /* Well below, for several ticks running.
       *
       * A third, not a half. Real traffic swings widely -- a window whose
       * busiest reading is 900Kb/s will show 650 a moment later without
       * anything having changed -- and at 0.55 that ordinary jitter
       * tripped the counter and walked the scale downwards.
       *
       * Counted rather than timed because it is the number of *readings*
       * that makes it a trend rather than one quiet moment.
       */
      chartScaleLow++;
      /* Less patience the further off the scale is.
       *
       * Twelve readings exist so ordinary jitter cannot walk the scale
       * down -- a window whose busiest reading is 900Kb/s shows 650 a
       * moment later with nothing having changed. That is a factor of
       * about 1.4.
       *
       * A scale four times the window is not jitter, it is a burst that
       * has ended, and waiting twelve readings then easing down took
       * eighty-seven seconds to recover from a download -- during which
       * every ordinary reading sat flat against the midline. Measured,
       * after the user photographed exactly that.
       *
       * Sixty of those seconds are the burst still being IN the window,
       * where the chart is right to be scaled for it. This is the tail
       * after it leaves.
       */
      const need = want < chartScale * 0.25 ? 3 : 12;
      if (chartScaleLow > need) {
        chartShrinking = true;
        chartScaleLow = 0;
      }
    } else {
      chartScaleLow = 0;
    }
    const max = Math.max(1, chartScale);

    /* Redraw in place where possible, so the trace can move rather than
     * jump.
     *
     * The chart used to be cleared and rebuilt on every tick, which at
     * 500ms is a new set of elements twice a second -- and a brand new
     * path cannot transition from anything, so the line stepped. Keeping
     * the same <path> nodes and only changing their `d` lets CSS animate
     * between the two shapes.
     *
     * Only when the shape of the drawing is unchanged: the same number of
     * runs with the same number of paths. A gap appearing or the window
     * filling changes what elements exist, and morphing between two
     * different sets of paths would draw a shape that was never real.
     * Then it falls back to a rebuild, which steps once and carries on
     * smoothly.
     */
    /* The window is a constant and "now" is the newest sample's own time,
     * not Date.now(): the trace should end where the data ends, or a
     * pause in sampling would show as the line pulling away from the
     * right edge while nothing had actually changed. */
    /* Two readings older than the window are drawn as well, off the left
     * edge where the plot clips them (1.187.2): the line is slid across
     * between readings, and without them the strip it slides out of would
     * be empty for a moment. The scale and the hover read `shown` only. */
    const drawn = bucketed ? shown : live.filter((s) => s.at >= cutoff - 2 * tickSec);
    const next = trafficArea(drawn, {
      max, expectedGap: drawnGap, width: TRAFFIC_VIEW_WIDTH,
      windowSec,
      now: last.at,
    });
    /* What the chart is currently showing, for the hover readout.
     *
     * Held here rather than on the SVG because paint() rewrites the
     * paths of the EXISTING element when the shape allows -- so the
     * newest chart object is often thrown away and the one on the page
     * is the old one. A handler bound to the container and reading this
     * cannot go stale. */
    hoverShown = shown;
    hoverEnd = last.at;
    geoOf(next);
    /* Back to the live window, or switching from 30d to 60s would leave
     * the pointer reading across a month of a one-minute chart. */
    hoverWindowSecs = CHART_WINDOW_MS / 1000;
    /* The live trace moves under a still pointer: the dots follow the
     * reading now under it, not the one that has slid away. */
    if (pointer) readOut(pointer);

    const oldPaths = body.querySelectorAll ? body.querySelectorAll('path') : [];
    const newPaths = next.querySelectorAll ? next.querySelectorAll('path') : [];
    if (oldPaths.length && oldPaths.length === newPaths.length) {
      for (let i = 0; i < oldPaths.length; i++) {
        oldPaths[i].setAttribute('d', newPaths[i].getAttribute('d'));
      }
      slide(oldPaths, last.at - drawnAt);
      drawnAt = last.at;
      /* And the ceiling's label, which is HTML beside the SVG and was
       * never copied: the paths rescaled while the number stayed at
       * whatever the first draw said (found at 1.91.13). */
      const oldCeil = body.querySelector('.traffic-lbl .ceil');
      const newCeil = next.querySelector('.traffic-lbl .ceil');
      if (oldCeil && newCeil && oldCeil.textContent !== newCeil.textContent) {
        oldCeil.textContent = newCeil.textContent;
      }
      // And its scale, which the dots are placed by (1.173.0).
      for (const k of ['data-scale', 'data-geo']) body.firstElementChild.setAttribute(k, next.getAttribute(k));
      return;
    }
    clear(body).append(next);
    drawnAt = last.at;
  };

  /* Real, persisted history, fetched once per session rather than on every
   * poll -- what happened an hour ago does not change, so there is nothing
   * to keep re-asking for. Only runs the first time any dashboard in this
   * session mounts; a second visit reuses what is already in trafficBuf. */
  const seed = async (ifaceName) => {
    // Remembered for loadSpan, which needs it long after this has run.
    if (ifaceName) wanIface = ifaceName;
    if (trafficSeeded || !ifaceName) return;
    trafficSeeded = true;
    try {
      const got = await api('/api/net-history?interface=' + encodeURIComponent(ifaceName));
      /* Another interface was picked while this was on its way: its
       * history is not this chart's any more. */
      if (ifaceName !== trafficIface()) return;

      /* Two resolutions, kept apart.
       *
       * `samples` is the persisted history at one point a minute, which
       * is right for the 24-hour peaks and gives the chart's 60-second
       * window exactly one point -- so the chart used to open empty and
       * fill in from the right over the following minute.
       *
       * `recent` is the server's in-memory ring at one point a second,
       * covering the last two minutes. It is what makes the chart open
       * already drawn.
       *
       * Marked live, because that is what the window renders and what
       * the gap detection measures: mixing a 60-second spacing into the
       * live series is what broke that once before.
       */
      const history = (got.samples || []).map((s) => ({ at: s.at, in: s.in, out: s.out }));
      const recent = (got.recent || []).map((s) => ({
        /* Seconds, like everything else in this buffer. Date.parse gives
         * milliseconds, which trim() then multiplied by a thousand again
         * -- so seeded points were never trimmed and sat at a timestamp
         * the chart could not place. */
        at: Date.parse(s.at) / 1000, in: s.in, out: s.out, live: true,
      }));
      // The live poll below may already have appended a point or two while
      // this was in flight; history goes first, chronologically, rather
      // than replacing whatever arrived first.
      trafficBuf = history.concat(recent, trafficBuf).sort((a, b) => a.at - b.at);
      trim();
      paint();
    } catch {
      // No history yet (a fresh install), or the request failed -- the live
      // poll fills the chart from here either way, just without the
      // instant-load history normally gives it.
    }
  };

  /* FED, since 1.99.0, rather than asking.
   *
   * The chart asked /counters twice a second on its own timer, and read
   * the uplink from /overview every thirty seconds. Home's cards carry
   * both now: the net module's traffic card is the newest rates of every
   * interface, the uplink and the choices, pushed at the chart's pace --
   * so the arithmetic that turns counters into a rate happens once, on
   * the machine, and another device's Home can draw the same chart. */
  let lastAt = 0;
  const push = (card) => {
    trafficWAN = card.default || '';
    trafficIfaces = card.choices || [];
    const name = trafficIface();
    if (name) seed(name);
    const v = name && card.values ? card.values[name] : null;
    /* Not the reading last drawn: the same card comes again when Home is
     * repainted, or marked not reporting when the module stops. By its
     * time exactly, not "anything newer is already here": a machine whose
     * clock is stepped back would otherwise draw nothing until it caught
     * up -- its live samples from the "future" are dropped instead. */
    if (v && typeof card.at === 'number' && card.at !== lastAt) {
      if (card.at < lastAt) trafficBuf = trafficBuf.filter((s) => !s.live || s.at < card.at);
      lastAt = card.at;
      trafficBuf.push({ live: true, at: card.at, in: v[0], out: v[1] });
      trim();
    }
    paint();
  };
  // Another interface chosen: its own history, from the start.
  const reseed = () => {
    trafficSeeded = false;
    lastAt = 0;
    const name = trafficIface();
    if (name) seed(name);
    paint();
  };

  return { node: wrap, push, reseed, stop: () => {}, spans, spanNow: () => span };
}

/* The dashboard, rebuilt at 0.92.0 from a design mockup the user supplied.
 *
 * Three cards, not seven. The mockup had cards for firewall connections,
 * DNS cache hit rate and WireGuard peer counts as well; those have no
 * backend -- pf and unbound were OpenBSD modules, removed at 0.98.0, and
 * nothing lists wg peers yet -- so they are not here. Asked directly, the user chose omitting them over showing them in
 * a "not built yet" state. That is the better call and this file should
 * not drift back: a card that cannot be filled is worse than a page with
 * three honest cards, and 0.75.0 through 0.81.1 are the record of what
 * placeholder cards actually look like on a real screen.
 *
 * Everything below is fed by something real:
 *   health hero  -- derived from the three below it, nothing of its own
 *   traffic      -- /api/net-history (24h, persisted) + net /overview
 *   clients      -- net /clients (present now) + /api/net-devices (ever seen)
 *   system       -- sys /overview
 */
/* Exported so a test can run it.
 *
 * This is the note from 1.28.1 finally acted on. The views are the one
 * part of app.js nothing ever executes: modules are imported and mounted
 * by ui-smoke, and a view runs only when somebody navigates to it. So a
 * name used inside one -- `button` instead of `busyButton` at 1.28.1, a
 * counter whose declaration an edit dropped at 1.36.2 -- throws in the
 * browser and passes every check.
 *
 * Exporting costs nothing: the file is a module, nothing else imports it,
 * and an export is not a global.
 */
/* --- Home, from cards (1.99.0; design/appliances.md, decisions 30-40) ----
 *
 * Home draws what the modules offer as cards, in the five shapes package
 * cards defines, with no drawing code of any module's: the same cards,
 * from 4c on, arrive from other devices, and the mobile app draws them too.
 *
 * What stays fixed is the status line at the top, which sums every card --
 * including those not on this account's Home: removing the DNS card must
 * not hide a resolver that has stopped.
 *
 * LIVE, NOT POLLED (decision 40). The snapshot comes from /api/home; after
 * that, cards arrive on their own event stream, at the pace each one
 * declares, only when they changed. The stream is Home's own, opened here
 * and closed when Home is left or its tab goes to the background -- and a
 * tab coming back asks for a fresh snapshot, so nothing on it is stale.
 */

/* The chart type: two series against time, with its option (which
 * interface) and its ranges. It is the traffic chart that Home has always
 * had -- its scale, its hover, its spans -- fed by the stream instead of
 * asking twice a second itself. */
/* Home's form of it (1.173.0, decisions 312-313): its heading with the
 * port and the spans beside it, the two figures with their peaks, the
 * chart with dots on hover. */
/* "peak N in the last day": the real highest reading (1.175.0, decision
 * 328), not the 99th percentile it was -- which could be lower than the
 * figure beside it, a peak below what was happening now. What the
 * percentile was there for is left out instead: the first reading after a
 * gap (the module restarting, the panel off), which can be enormous and
 * means nothing. A gap is two readings more than two minutes apart; the
 * history's are one a minute and the live ones a second or two. */
export const PEAK_GAP = 120;
export function dayPeak(samples, key) {
  const byTime = (samples || []).filter((s) => typeof s[key] === 'number').sort((a, b) => a.at - b.at);
  let top = 0;
  for (let i = 0; i < byTime.length; i++) {
    if (i > 0 && byTime[i].at - byTime[i - 1].at > PEAK_GAP) continue;
    top = Math.max(top, byTime[i][key]);
  }
  return top;
}

const SPAN_WORDS = { '60s': 'last 60 seconds', '1h': 'last hour', '24h': 'last day', '30d': 'last 30 days' };

export function chartCardView(entry, option, onKeep) {
  const dRoll = calmNumber(document, rate);
  const uRoll = calmNumber(document, rate);
  const dPeak = el('div', { class: 'cap' });
  const uPeak = el('div', { class: 'cap' });
  const ifacePick = el('select', { class: 'ifacepick', 'aria-label': (entry.option && entry.option.label) || 'Which interface' });
  const ifaceKeep = el('button', { class: 'btn quiet ifacekeep', type: 'button',
    title: 'Show this interface by default', text: 'Keep' });
  let saved = option || '';
  trafficPick = saved;
  ifaceKeep.hidden = trafficPick === saved;
  const note = el('span', { class: 'rt' });
  /* The note under the figures says which stretch the chart shows. */
  const chart = dashboardChart({ onSpan: () => { if (lastCard) update(lastCard); } });
  const root = el('section', { class: 'dnsec hntraffic' },
    el('div', { class: 'hntrhead' }, headTitle(entry.title || 'Traffic', 'updown', 'blue'), ifacePick, ifaceKeep, chart.spans),
    el('div', { class: 'hntrcard' },
      el('div', { class: 'hntrnums' },
        el('div', { class: 'hntrnum' },
          el('div', { class: 'l' }, el('i', { class: 'dot down' }), el('span', { text: 'Download' })),
          el('div', { class: 'v' }, dRoll), dPeak),
        el('div', { class: 'hntrnum' },
          el('div', { class: 'l' }, el('i', { class: 'dot up' }), el('span', { text: 'Upload' })),
          el('div', { class: 'v' }, uRoll), uPeak),
        note),
      chart.node));
  root.dataset.key = entry.key;

  const paintPicker = () => {
    const names = trafficIfaces.slice();
    const current = trafficIface();
    if (current && !names.includes(current)) names.push(current);
    const wanted = trafficPick || '';
    if (!(ifacePick.options && ifacePick.options.length === names.length + 1 && ifacePick.value === wanted)) {
      clear(ifacePick);
      ifacePick.append(el('option', { value: '', text: 'Uplink' }));
      for (const n of names) {
        ifacePick.append(el('option', { value: n, text: n + (n === trafficWAN ? ' (uplink)' : '') }));
      }
      ifacePick.value = wanted;
    }
    ifaceKeep.hidden = wanted === saved;
  };
  if (ifacePick.addEventListener) {
    ifacePick.addEventListener('change', () => {
      trafficPick = ifacePick.value;
      /* The buffer holds the OTHER interface's samples: kept, the chart
       * would draw one interface's history under another's name. */
      trafficBuf = [];
      trafficSeeded = false;
      chartScale = 0;
      paintPicker();
      chart.reseed();
      // The newest card has the new interface's figure: drawn now, not in half a second.
      if (lastCard) update(lastCard);
    });
  }
  if (ifaceKeep.addEventListener) {
    ifaceKeep.addEventListener('click', async () => {
      try {
        await onKeep(trafficPick);
        saved = trafficPick;
        ifaceKeep.hidden = true;
      } catch { /* the choice still applies to this visit */ }
    });
  }

  let lastCard = null;
  const update = (c) => {
    lastCard = c;
    chart.push(c.chart || {});
    const name = trafficIface();
    /* Which is missing: a chosen interface that has gone, or no uplink at
     * all -- "no WAN interface" while somebody looks at a chart they asked
     * for on wg0 would answer a question they did not ask. And a module
     * that has stopped answering says so, rather than its last figures
     * standing there as if they were now. */
    note.textContent = c.note ? c.note
      : !name ? (trafficPick ? trafficPick + ' isn’t there' : 'no WAN interface')
        : name + ' \u00b7 ' + SPAN_WORDS[chart.spanNow()];
    paintPicker();
    const last = !c.note && trafficBuf.length ? trafficBuf[trafficBuf.length - 1] : null;
    dRoll.set(last ? last.in : null);
    uRoll.set(last ? last.out : null);
    const pi = dayPeak(trafficBuf, 'in');
    const po = dayPeak(trafficBuf, 'out');
    dPeak.textContent = pi > 0 ? 'peak ' + rate(pi) + ' in the last day' : '';
    uPeak.textContent = po > 0 ? 'peak ' + rate(po) + ' in the last day' : '';
  };
  return { node: root, update, stop: chart.stop };
}

/* osRestartWords says why a restart is needed, from what was found. */
export function osRestartWords(r) {
  const why = [];
  if (r.kernel) why.push('a new kernel (' + r.kernel + ', running ' + (r.running || 'an older one') + ')');
  const p = r.programs || [];
  if (p.length) {
    const names = p.length > 4 ? p.slice(0, 4).join(', ') + ' and ' + (p.length - 4) + ' more' : p.join(', ');
    why.push(names + (p.length === 1 ? ' is' : ' are') + ' still running an old copy of an updated library');
  }
  return why.join('; ');
}

/* osPackagesWords: up to six names, and how many more. */
function osPackagesWords(pkgs) {
  const names = (pkgs || []).map((p) => p.name);
  return names.length > 6 ? names.slice(0, 6).join(', ') + ' and ' + (names.length - 6) + ' more' : names.join(', ');
}

/* The Maintenance page's card for Debian's updates (1.129.0): the switch
 * (on unless switched off: decision 167), this machine's slot, the last
 * run and what it installed, Install now, and -- when one is needed -- the
 * restart, pressed twice (decision 168: never by itself). */
export function osUpdatesCard(opts = {}) {
  const get = opts.api || api;
  const body = el('div', { class: 'inner' });
  const card = el('div', { class: 'panelcard osupdates' },
    el('div', { class: 'head' }, el('span', { text: 'Debian' }), el('span', { class: 'spacer' })), body);
  const msg = el('div', { class: 'osmsg' });
  let armed = false, armTimer = null, timer = null;
  const say = (text, bad) => { clear(msg); if (text) msg.append(el('p', { class: bad ? 'err' : 'fwhint', text })); };

  const paint = (got) => {
    clear(body);
    const r = got.restart || {};
    if (r.needed) {
      const restart = el('button', { type: 'button', class: 'btn ' + (armed ? 'danger armed' : 'root'),
        text: armed ? 'Yes, restart now' : 'Restart the machine' });
      restart.onclick = async () => {
        if (!armed) {
          armed = true;
          clearTimeout(armTimer);
          armTimer = setTimeout(() => { armed = false; paint(got); }, 8000);
          say('Everything this machine does stops for a minute or two.'
            + ' If it’s your router, so does the internet. Press again to restart.');
          paint(got);
          return;
        }
        clearTimeout(armTimer);
        armed = false;
        restart.disabled = true;
        try {
          const out = await get('/api/os/restart', { method: 'POST', body: {} });
          if (out.ok === false) { say(out.problem || 'The restart couldn’t be started.', true); restart.disabled = false; return; }
          say('');
          followRestart('the machine');
        } catch (err) {
          say(String(err.message || err), true);
          restart.disabled = false;
        }
      };
      body.append(el('div', { class: 'callout oscall' },
        el('span', { text: 'A restart is needed to finish the updates: ' + osRestartWords(r) + '.' }), restart));
    }
    const auto = el('input', { type: 'checkbox', 'aria-label': 'Install Debian\u2019s updates each night' });
    auto.checked = !!got.auto;
    auto.onchange = async () => {
      auto.disabled = true;
      try {
        paint(await get('/api/os/settings', { method: 'POST', body: { auto: auto.checked } }));
        say('');
      } catch (err) {
        auto.checked = !auto.checked;
        auto.disabled = false;
        say(String(err.message || err), true);
      }
    };
    body.append(el('div', { class: 'setrow' },
      el('span', { class: 'setlabel', text: 'Each night' }),
      el('label', { class: 'setval check' }, auto,
        el('span', { text: got.auto
          ? 'Installs Debian\u2019s updates by itself, at ' + (got.slot || 'night') + (got.next ? ' (next: ' + dateTimeText(got.next) + ')' : '')
          : 'Off: Debian\u2019s updates only install when you press Install now' }))));
    const last = got.last;
    let lastText = 'Not yet';
    if (last) {
      const when = dateTimeText(last.at) + (last.by && last.by !== 'the nightly updates' ? ', by ' + last.by : '');
      lastText = last.ok
        ? when + ': ' + (last.summary || 'done') + ((last.installed || []).length ? ' \u2014 ' + osPackagesWords(last.installed) : '')
        : when + ': couldn’t be installed. ' + (last.problem || '');
    }
    body.append(el('div', { class: 'setrow' },
      el('span', { class: 'setlabel', text: 'Last run' }),
      el('span', { class: 'setval' + (last && !last.ok ? ' bad' : ''), text: lastText })));
    if (got.running) {
      const step = got.job && got.job.steps && got.job.steps[0];
      body.append(el('div', { class: 'setrow' },
        el('span', { class: 'setlabel', text: 'Now' }),
        el('span', { class: 'setval', text: 'Installing\u2026 ' + ((step && step.detail) || '') })));
    } else {
      body.append(el('div', { class: 'setrow' }, el('span', { class: 'setlabel' }),
        el('span', { class: 'setval' }, busyButton('Install now', async () => {
          try {
            const out = await get('/api/os/install', { method: 'POST', body: {} });
            if (out.ok === false) say(out.problem, true); else say('');
          } catch (err) {
            say(String(err.message || err), true);
          }
          await refresh();
        }, { class: 'quiet', busy: 'Starting\u2026' }))));
    }
    body.append(msg, el('p', { class: 'fwhint', text: 'These are Debian\u2019s own fixes for what’s installed: security updates and'
      + ' small updates, never a new major version of anything. When an update fixes a service, that service restarts.'
      + ' The machine itself never restarts without you.' }));
    clearTimeout(timer);
    // While it installs, until the card has left the page.
    if (got.running && card.isConnected !== false) timer = setTimeout(refresh, 2000);
  };

  const refresh = async () => {
    try {
      paint(await get('/api/os'));
    } catch (err) {
      clear(body).append(el('p', { class: 'lede', text: 'Debian\u2019s updates couldn’t be read: ' + String(err.message || err) }));
    }
  };
  body.append(el('p', { class: 'lede', text: 'Reading\u2026' }));
  card.ready = refresh();
  return card;
}

/* The panel's own name (1.150.0, decisions 232 and 236): a name in the
 * owner's domain at Cloudflare, with Let's Encrypt's certificate, so a
 * browser trusts the panel without the warning its own certificate gets.
 * The name row is what is clicked to set it; the token is never shown
 * again once kept, only that one is. */
export function certNameCard(opts = {}) {
  const get = opts.api || api;
  const body = el('div', { class: 'inner' });
  const card = el('div', { class: 'panelcard certname' },
    el('div', { class: 'head' }, el('span', { text: 'Its name' }), el('span', { class: 'spacer' })), body);
  const msg = el('div', { class: 'osmsg' });
  let timer = null, got = {};
  const say = (text, bad) => { clear(msg); if (text) msg.append(el('p', { class: bad ? 'err' : 'fwhint', text })); };
  const send = async (path, payload) => {
    const out = await get(path, { method: 'POST', body: payload });
    if (out && out.ok === false) throw new Error(out.problem || 'refused');
    return out;
  };

  const drawer = () => {
    const name = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false', placeholder: 'panel.example.com' });
    name.value = got.name || '';
    const email = el('input', { type: 'text', inputmode: 'email', autocomplete: 'email', spellcheck: 'false', placeholder: 'optional' });
    email.value = got.email || '';
    const token = el('input', { type: 'password', autocomplete: 'off',
      placeholder: got.has_token ? 'kept — leave empty to use it' : 'Cloudflare API token' });
    const errBox = el('div');
    const fail = (m) => clear(errBox).append(el('div', { class: 'err' }, el('span', { text: m })));
    openDrawer(got.name ? got.name : 'Give the panel a name', (into) => into.append(el('div', { class: 'form-col' },
      errBox,
      el('div', { class: 'field' }, el('label', { class: 'lbl', text: 'name' }), name,
        el('span', { class: 'hint dim', text: 'A name in your domain at Cloudflare. On this network, the router points it to this machine. Anywhere else, you decide where it points.' })),
      el('div', { class: 'field' }, el('label', { class: 'lbl', text: 'email, for Let’s Encrypt' }), email,
        el('span', { class: 'hint dim', text: 'Let’s Encrypt writes to this address if your certificate needs attention.' })),
      el('div', { class: 'field' }, el('label', { class: 'lbl', text: 'Cloudflare API token' }), token,
        el('span', { class: 'hint dim', text: 'A token that can edit this domain’s DNS (Zone → DNS → Edit), for this domain only. panel tries it before saving it, and saves it where only root can read it.' })),
      el('div', { class: 'fwactions' },
        busyButton(got.name ? 'Save' : 'Name it', async () => {
          try {
            await send('/api/certificate', { name: name.value.trim(), email: email.value.trim(), token: token.value.trim() });
            closeDrawer();
            say('');
            await refresh();
          } catch (err) { fail(String(err.message || err)); }
        }, { class: 'primary', busy: 'Trying the token…' }),
        got.name ? el('button', { type: 'button', class: 'btn danger', text: 'Remove the name', onclick: async (e) => {
          if (!e.target.dataset.armed) {
            e.target.dataset.armed = '1';
            e.target.textContent = 'Remove it? You’ll reach panel by its address again';
            return;
          }
          try { await send('/api/certificate/remove', {}); closeDrawer(); await refresh(); } catch (err) { fail(String(err.message || err)); }
        } }) : null))));
  };

  const paint = (st) => {
    got = st || {};
    clear(body);
    const nameRow = el('div', { class: 'setrow', role: 'button', tabindex: '0', title: 'The panel\u2019s name' },
      el('span', { class: 'setlabel', text: 'Name' }),
      el('span', { class: 'setval', text: got.name
        ? got.name
        : 'None: you reach panel by its address, and your browser warns about its certificate' }));
    nameRow.onclick = drawer;
    nameRow.onkeydown = (e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); drawer(); } };
    body.append(nameRow);
    if (got.name) {
      let text, bad = false;
      if (got.working) text = 'Being asked for…';
      else if (got.problem) {
        bad = true;
        text = (got.not_after ? 'Until ' + dateText(got.not_after) + '. ' : 'None yet. ')
          + 'The last try failed: ' + got.problem;
      } else if (got.not_after) text = 'Let’s Encrypt’s, until ' + dateText(got.not_after) + '; renewed by itself a month before';
      else text = 'None yet';
      body.append(el('div', { class: 'setrow' },
        el('span', { class: 'setlabel', text: 'Certificate' }),
        el('span', { class: 'setval' + (bad ? ' bad' : ''), text })));
      if (!got.working) {
        body.append(el('div', { class: 'setrow' }, el('span', { class: 'setlabel' }),
          el('span', { class: 'setval' }, busyButton('Renew now', async () => {
            try { await send('/api/certificate/renew', {}); say(''); } catch (err) { say(String(err.message || err), true); }
            await refresh();
          }, { class: 'quiet', busy: 'Asking…' }))));
      }
    }
    body.append(msg, el('p', { class: 'fwhint', text: got.name
      ? 'Go to https://' + got.name + ' and your browser trusts it. panel still answers on its address too, with its own certificate.'
      : 'Give panel a name of your own, and it gets a certificate from Let’s Encrypt. Then your browser trusts it without a warning.' }));
    clearTimeout(timer);
    if (got.working && card.isConnected !== false) timer = setTimeout(refresh, 2000);
  };

  const refresh = async () => {
    try {
      paint(await get('/api/certificate'));
    } catch (err) {
      clear(body).append(el('p', { class: 'lede', text: 'The panel’s name couldn’t be read: ' + String(err.message || err) }));
    }
  };
  body.append(el('p', { class: 'lede', text: 'Reading…' }));
  card.ready = refresh();
  return card;
}

/* The relay (1.151.0, decisions 238-243): the one this panel joined --
 * its row opens the drawer that joins one with a code, or leaves -- whether
 * it is connected, and From outside, which lets a browser anywhere reach
 * the panel by its name through the relay. */
export function relayCard(opts = {}) {
  const get = opts.api || api;
  const body = el('div', { class: 'inner' });
  const card = el('div', { class: 'panelcard relaycard' },
    el('div', { class: 'head' }, el('span', { text: 'Relay' }), el('span', { class: 'spacer' })), body);
  const msg = el('div', { class: 'osmsg' });
  let timer = null, got = {}, switching = false;
  const say = (text, bad) => { clear(msg); if (text) msg.append(el('p', { class: bad ? 'err' : 'fwhint', text })); };
  const send = async (path, payload) => {
    const out = await get(path, { method: 'POST', body: payload });
    if (out && out.ok === false) throw new Error(out.problem || 'refused');
    return out;
  };

  const drawer = () => {
    const errBox = el('div');
    const fail = (m) => clear(errBox).append(el('div', { class: 'err' }, el('span', { text: m })));
    if (!got.joined) {
      const code = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false',
        placeholder: 'relay.example.com/K7QM-2XWD-9FPA-ZT3R' });
      openDrawer('Join a relay', (into) => into.append(el('div', { class: 'form-col' },
        errBox,
        got.name ? null : el('p', { class: 'hint', text: 'Give panel a name first, under Its name. The relay knows panel by that name.' }),
        el('div', { class: 'field' }, el('label', { class: 'lbl', text: 'join code' }), code,
          el('span', { class: 'hint dim', text: 'Run panel-relay code on the relay, and paste what it prints: its name, a slash, and the code. Each code works once, for a day.' })),
        el('div', { class: 'fwactions' },
          busyButton('Join', async () => {
            try {
              paint(await send('/api/relay/join', { code: code.value.trim() }));
              closeDrawer();
              say('');
            } catch (err) { fail(String(err.message || err)); }
          }, { class: 'primary', busy: 'Joining…' })))));
      return;
    }
    openDrawer(got.relay, (into) => into.append(el('div', { class: 'form-col' },
      errBox,
      el('p', { class: 'hint', text: 'Joined ' + dateText(got.joined_at) + ' as ' + (got.name || 'this panel')
        + '. The relay recognises this panel by its key, ' + (got.key || '') + '.' }),
      el('div', { class: 'fwactions' },
        el('button', { type: 'button', class: 'btn danger', text: 'Leave the relay', onclick: async (e) => {
          if (!e.target.dataset.armed) {
            e.target.dataset.armed = '1';
            e.target.textContent = 'Leave it? Panels at other places, and From outside, can’t reach this panel any more';
            return;
          }
          try {
            const out = await send('/api/relay/leave', {});
            closeDrawer();
            paint(out);
            say(out.note || '', Boolean(out.note));
          } catch (err) { fail(String(err.message || err)); }
        } })))));
  };

  const paint = (st) => {
    got = st || {};
    clear(body);
    const relayRow = el('div', { class: 'setrow', role: 'button', tabindex: '0', title: 'The relay' },
      el('span', { class: 'setlabel', text: 'Relay' }),
      el('span', { class: 'setval', text: got.joined ? got.relay
        : (got.name ? 'None. Join one with the code that panel-relay code prints' : 'None. Give panel a name first (Its name)') }));
    relayRow.onclick = drawer;
    relayRow.onkeydown = (e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); drawer(); } };
    body.append(relayRow);
    if (got.joined) {
      const bad = !got.connected;
      body.append(el('div', { class: 'setrow' },
        el('span', { class: 'setlabel', text: 'Connection' }),
        el('span', { class: 'setval' + (bad ? ' bad' : ''), text: got.connected
          ? 'Connected since ' + dateTimeText(got.since)
          : (got.problem ? 'Not connected: ' + got.problem : 'Connecting…') })));
      /* Addresses dropped at the relay after repeated failed sign-ins
       * (1.153.0, decision 250): the row opens them, to let one through. */
      const blocked = got.blocked || [];
      if (blocked.length) {
        const first = blocked[0];
        const more = blocked.length > 1 ? ' and ' + (blocked.length - 1) + ' more' : '';
        const blockedRow = el('div', { class: 'setrow', role: 'button', tabindex: '0', title: 'Blocked at the relay' },
          el('span', { class: 'setlabel', text: 'Blocked' }),
          el('span', { class: 'setval bad', text: first.address + ' until ' + dateTimeText(first.until) + more }));
        const openBlocked = () => openDrawer('Blocked at the relay', (into) => {
          const list = el('div', { class: 'form-col' },
            el('p', { class: 'hint', text: 'These addresses tried to sign in from outside and failed ten times in an hour, or kept asking for pages panel doesn’t have. The relay blocks them before they reach home. The first block lasts an hour, and each next one twice as long, up to a day.' }));
          for (const b of blocked) {
            const msg = el('div');
            list.append(el('div', { class: 'form-row' },
              el('span', { class: 'grow mono', text: b.address + ' \u00b7 until ' + dateTimeText(b.until) }),
              busyButton('Let it through', async () => {
                try {
                  paint(await send('/api/relay/unblock', { address: b.address }));
                  closeDrawer();
                } catch (err) { clear(msg).append(el('p', { class: 'err', text: String(err.message || err) })); }
              }, { busy: 'Letting through\u2026' })), msg);
          }
          into.append(list);
        });
        blockedRow.onclick = openBlocked;
        blockedRow.onkeydown = (e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); openBlocked(); } };
        body.append(blockedRow);
      }
      const box = el('input', { type: 'checkbox', 'aria-label': 'Reach this panel from outside, through the relay' });
      // Held by the relay's keeper (1.166.0): off, and not this page's to switch on.
      box.checked = Boolean(got.outside) && !got.held;
      box.disabled = switching || !got.connected || Boolean(got.held);
      box.onchange = async () => {
        switching = true;
        box.disabled = true;
        say(box.checked ? 'Pointing ' + got.name + ' at the relay…' : 'Switching off…');
        try {
          paint(await send('/api/relay/outside', { on: box.checked }));
          say('');
        } catch (err) {
          say(String(err.message || err), true);
          await refresh();
        } finally {
          switching = false;
          if (got.joined) paint(got);
        }
      };
      body.append(el('div', { class: 'setrow' },
        el('span', { class: 'setlabel', text: 'From outside' }),
        el('label', { class: 'setval check' }, box,
          el('span', { text: got.held
            ? 'Off: whoever runs the relay switched it off there. Ask them to allow it again'
            : got.outside
              ? 'On: https://' + got.name + ' works from anywhere, through the relay. Your password and second factor protect it'
              : 'Off: from outside, you can only reach panel through your VPN' }))));
      /* From outside, only with a second factor (1.151.1, decision 244):
       * the accounts that have none, named, before they find out there. */
      const without = got.without_second_factor || [];
      if (without.length) {
        body.append(el('p', { class: 'fwhint' + (got.outside ? ' warn' : ''), text: 'From outside, you need a second factor to sign in. '
          + (without.length === 1 ? without[0] + ' has none, so it' : without.join(', ') + ' have none, so they')
          + ' can sign in only at home or through your VPN.' }));
      }
    }
    body.append(msg, el('p', { class: 'fwhint', text: got.joined
      ? 'Panels that joined the same relay find each other on the Panels page. They pair just like on one network.'
      : 'A relay on a small server you rent lets your panels in different places reach each other. You can also reach a panel from anywhere, without opening a port at home. See panel-relay(8).' }));
    clearTimeout(timer);
    if (got.joined && !got.connected && card.isConnected !== false) timer = setTimeout(refresh, 3000);
  };

  const refresh = async () => {
    try {
      paint(await get('/api/relay'));
    } catch (err) {
      clear(body).append(el('p', { class: 'lede', text: 'The relay couldn’t be read: ' + String(err.message || err) }));
    }
  };
  body.append(el('p', { class: 'lede', text: 'Reading…' }));
  card.ready = refresh();
  return card;
}

/* --- Home, calmer (1.155.0; decisions 252-262) -------------------------
 *
 * A sentence first, saying how things are; four tiles, each opening its
 * page; what is worth a look, in amber, only while there is something;
 * and today's moments. Built from the same snapshot and stream the old
 * Home drew its cards from (/api/home), which stays one press away until
 * the operator says this one is fine (decision 260). The cards were
 * dropped, by the operator's choice: charts and lists are on their pages.
 */
const NUMBER_WORDS = ['No', 'One', 'Two', 'Three', 'Four', 'Five', 'Six', 'Seven', 'Eight', 'Nine'];

// When it is, as the line above the sentence says it: "Thursday evening".
export function partOfDay(d = new Date()) {
  // The house's day and hour (1.207.0): "Thursday evening" at home.
  const p = houseParts(d);
  const [y, m, dd] = p.day.split('-').map(Number);
  const day = ['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday'][new Date(Date.UTC(y, m - 1, dd)).getUTCDay()];
  const h = p.h;
  return day + ' ' + (h < 6 ? 'night' : h < 12 ? 'morning' : h < 18 ? 'afternoon' : 'evening');
}

/* Names joined as a sentence says them: "Anna", "Anna and Robin",
 * "Anna, Mila and Robin". */
const andList = (names) => (names.length < 2 ? names.join('')
  : names.slice(0, -1).join(', ') + ' and ' + names[names.length - 1]);

/* homeLooks is what is worth a look: every card with a problem (not
 * another panel's card by card -- its own card sums it), a version ready
 * to install, Debian's updates wanting a restart or failing. Each says
 * what, where it is, and the page it opens. */
export function homeLooks(catalog, latest, upgrade, os) {
  const out = [];
  for (const e of catalog || []) {
    /* Another panel's things are on its card on Home (1.232.0, the
     * operator's answer of 25 December), not here as well; the heading
     * counts them. Not answering is not one (decision 50, again at
     * 1.178.0, decision 342): the card says it, nothing counts it. */
    if (e.panel) continue;
    const c = latest.get(e.key);
    if (!c || (c.level !== 'bad' && c.level !== 'warn')) continue;
    const said = c.msg ? c.msg.charAt(0).toUpperCase() + c.msg.slice(1) : e.title + ' needs a look';
    // A card with no page of its own is said, and opens nothing (1.176.0: it opened the old Home).
    out.push({ key: e.key, text: said, where: e.title, href: e.link ? '#' + e.link : null });
  }
  const p = (upgrade && upgrade.panels) || {};
  if (upgrade && !upgrade.pending && upgrade.staged && stagedFrom(upgrade)) {
    out.push({ key: 'upgrade', text: 'Version ' + upgrade.staged.version + ' is ready to install', where: 'from ' + stagedFrom(upgrade), href: '#maint' });
  } else if (upgrade && !upgrade.pending && p.offer && !p.offer.declined && p.offer.problem) {
    out.push({ key: 'upgrade', text: 'Version ' + p.offer.version + ' couldn’t be fetched', where: p.offer.problem, href: '#maint' });
  }
  const r = (os && os.restart) || {};
  if (r.needed) out.push({ key: 'os', text: 'Debian\u2019s updates need a restart to finish', where: 'Maintenance', href: '#maint' });
  else if (os && os.last && !os.last.ok) out.push({ key: 'os', text: 'Debian\u2019s updates couldn’t be installed', where: os.last.problem || 'Maintenance', href: '#maint' });
  return out;
}

/* homeSentence is the heading and the line under it. Nothing reporting
 * yet is "Checking"; a problem is counted in the heading; the line says
 * the internet, then who is home (when the panel knows its people). */
export function homeSentence(looks, latest, catalog, people, kinds, panels) {
  const known = (catalog || []).filter((e) => !e.panel && latest.has(e.key));
  /* panels (1.232.0): Home's cards of the other panels, whose own things
   * are counted here too -- "on nuc" when they are all another's. */
  const ps = panels || [];
  const theirs = ps.reduce((n, p) => n + p.needs, 0);
  const n = looks.length + theirs;
  const needing = ps.filter((p) => p.needs).map((p) => p.name);
  const where = !looks.length && theirs ? (needing.length === 1 ? ', on ' + needing[0] : ', on other panels') : '';
  const title = n ? (NUMBER_WORDS[n] || String(n)) + (n === 1 ? ' thing needs' : ' things need') + ' a look' + where + '.'
    : catalog && catalog.length && !known.length ? 'Checking\u2026' : 'Everything is fine.';
  const parts = [];
  /* The line is about what the machine is first (1.167.0, decision 286):
   * a router's internet; a NAS's disks and who is using the shares; the
   * apps running. A problem is the heading's and Worth a look's to say. */
  const first = (kinds && kinds[0]) || 'router';
  const net = latest.get('net/internet');
  if (first !== 'router') {
    const disks = latest.get('nas/disks');
    const shares = latest.get('nas/shares');
    const apps = latest.get('apps/apps');
    if (first === 'nas' && disks && disks.level === 'good' && disks.facts && disks.facts.bytes) {
      parts.push((disks.facts.disks === 1 && !disks.facts.mirrors ? 'The disk is' : 'The disks are') + ' well, '
        + sizeParts(disks.facts.free).join(' ') + ' free.');
    }
    if (first === 'nas' && shares && shares.list && shares.list.rows && shares.list.rows.length) {
      const who = [...new Set(shares.list.rows.map((r) => r.name))];
      parts.push(andList(who) + (who.length === 1 ? ' is' : ' are') + ' using the shares.');
    }
    if (first === 'apps' && apps && apps.level === 'good' && apps.facts && apps.facts.installed) {
      const n = apps.facts.running || 0;
      parts.push((NUMBER_WORDS[n] || String(n)) + (n === 1 ? ' app is' : ' apps are') + ' running.');
    }
  } else if (net && net.level === 'bad') parts.push('The internet can’t be reached' + (net.msg ? ': ' + net.msg : '') + '.');
  else if (net && net.level === 'good') parts.push('The internet is up.');
  if (Array.isArray(people)) {
    const names = people.map((p) => (p.you ? 'You' : p.name)).filter(Boolean);
    const you = names.indexOf('You');
    if (you > 0) names.unshift(names.splice(you, 1)[0]);
    if (!names.length) parts.push('Nobody is home.');
    else if (names.length === 1 && names[0] === 'You') parts.push('You are home.');
    else parts.push(andList(names) + (names.length === 1 ? ' is home.' : ' are home.'));
  }
  // The other panels, last: well, or which need a look (their cards say what).
  if (ps.length && needing.length) parts.push(andList(needing) + (needing.length === 1 ? ' needs' : ' need') + ' a look, below.');
  else if (ps.length && ps.every((p) => p.answering)) parts.push(ps.length === 1 ? ps[0].name + ' is working too.' : 'The other panels are working too.');
  return { title, line: parts.join(' ') };
}

/* --- a card for each other panel on Home (1.232.0, the operator's ask of
 * 25 December: "a card for each other synced panel ... Important is the
 * version its running and what modules its running. And other important
 * notifications can show up in the card as well") ---------------------
 *
 * homePanelCards joins what Home is given of each panel (homeOthers: its
 * summary card, live, and a line a job from its own cards) to what it
 * last said of itself (GET /api/fleet: its version, modules, how long it
 * has been up, a version waiting there). Each card says what it is, its
 * version against this one's, what needs a look on it (counted in the
 * heading: its problems, a version ready), what it does, its modules,
 * and how to get to it. Not answering is said, in amber, and not counted. */
export function versionCompare(a, b) {
  const pa = String(a || '').split('.').map((x) => parseInt(x, 10) || 0);
  const pb = String(b || '').split('.').map((x) => parseInt(x, 10) || 0);
  for (let i = 0; i < 3; i++) if ((pa[i] || 0) !== (pb[i] || 0)) return (pa[i] || 0) < (pb[i] || 0) ? -1 : 1;
  return 0;
}

// upWords is how long a panel has been up, as the card says it: "12 days".
export function upWords(sec) {
  const d = Math.floor(sec / 86400);
  const h = Math.floor(sec / 3600);
  const m = Math.max(1, Math.floor(sec / 60));
  return d >= 1 ? d + (d === 1 ? ' day' : ' days') : h >= 1 ? h + (h === 1 ? ' hour' : ' hours') : m + (m === 1 ? ' minute' : ' minutes');
}

export function homePanelCards(others, fleet, mine, now = new Date()) {
  const rows = fleet ? [...(fleet.paired || []).map((r) => ({ ...r, how: r.share === 'accounts' ? 'accounts' : 'paired' })),
    ...(fleet.seen || []).map((r) => ({ ...r, how: 'through' }))] : [];
  return (others || []).map((o) => {
    const r = rows.find((x) => String(x.fingerprint || '').startsWith(o.fp)) || null;
    const answering = o.state !== 'Not answering' && o.state !== 'Checking';
    const kinds = machineKinds((r && r.modules) || [])
      .filter((k) => FLEET_KINDS[k]);
    const look = FLEET_KINDS[kinds[0]] || ['', 'server', 'orange'];
    const v = (r && r.version) || '';
    let versionNote = '';
    if (!answering) versionNote = 'when last heard';
    else if (v && mine) {
      const cmp = versionCompare(v, mine);
      const [a, b] = [v, mine].map((x) => String(x).split('.').map(Number));
      versionNote = cmp === 0 ? 'the same as this panel'
        : cmp < 0 ? (a[0] === b[0] && a[1] === b[1] && b[2] - a[2] === 1 ? 'one behind this panel' : 'older than this panel')
          : 'newer than this panel';
    }
    const notices = [];
    if (o.state === 'Not answering') {
      const last = r && r.status && r.status.title;
      notices.push({ text: 'Not answering' + (r && r.last_seen ? ' since ' + shortTime(r.last_seen, now) : ''),
        detail: (last ? 'Its last word was: ' + last + '. ' : '') + 'It may be off, or off the network.' });
    }
    const problems = o.bad && answering && o.detail ? o.detail.split(' \u00b7 ').filter(Boolean) : [];
    for (const p of problems) notices.push({ text: p.charAt(0).toUpperCase() + p.slice(1), counts: true });
    const staged = r && r.staged && answering && (!v || versionCompare(r.staged, v) > 0) ? r.staged : '';
    const canManage = Boolean(r && r.how === 'accounts' && r.can_manage);
    if (staged) {
      notices.push({ text: staged + ' is ready to install', counts: true,
        detail: canManage ? '' : 'Install it on ' + o.name + ' itself.', install: canManage });
    }
    /* By what it runs, as it said (1.232.1): a NAS with the Network module
     * has an internet card too, and is no router. */
    const said = r && r.modules && r.modules.length && o.cs && Object.keys(o.cs).length ? fleetJobs({ name: o.name, modules: r.modules, status: { problems: [] } }, o.cs || {}) : o.jobs;
    const jobs = answering ? said.filter((j) => j.icon !== 'alert').map((j) => {
      const at = j.text.indexOf(' \u00b7 ');
      return at > 0 ? { head: j.text.slice(0, at), detail: j.text.slice(at + 3), bad: j.bad } : { head: j.text, detail: '', bad: j.bad };
    }) : [];
    const foot = [r && r.uptime_sec && answering ? 'Up ' + upWords(r.uptime_sec) : '',
      r ? (r.how === 'accounts' ? 'Shares accounts' : r.how === 'through' ? 'Through ' + (r.via || 'another panel') : 'Paired') : '']
      .filter(Boolean).join(' \u00b7 ');
    return {
      key: o.key, fp: r ? r.fingerprint : o.fp, name: o.name,
      what: kinds.map((k) => FLEET_KINDS[k][0]).join(' \u00b7 '),
      icon: look[1], hue: answering ? look[2] : 'grey',
      state: answering && !notices.length ? o.state : '',
      version: v, versionNote, notices, jobs,
      modules: ((r && r.modules) || []).map((m) => m.name || m.id),
      foot, canManage: canManage && answering, answering, gone: o.state === 'Not answering',
      needs: notices.filter((x) => x.counts).length,
    };
  });
}

/* machineKinds is what this machine is, from its modules (1.167.0,
 * decision 285): a router, a NAS, a machine running apps -- any of them
 * at once -- or, with none of those on, just a machine. */
export function machineKinds(modules) {
  const on = (id) => moduleOn((modules || []).find((m) => m.id === id));
  const kinds = ['router', 'nas', 'apps'].filter(on);
  return kinds.length ? kinds : ['machine'];
}

/* A size as a figure and its unit, for a tile: 1.2 and TB. */
export function sizeParts(n) {
  const u = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
  let i = 0;
  n = Number(n) || 0;
  while (Math.abs(n) >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return [String(Number(n.toFixed(Math.abs(n) < 10 ? 1 : 0))), u[i]];
}

/* Each kind's tiles, best first (decision 286). A tile there is nothing
 * to say for is left out rather than drawn empty. */
function routerTiles(latest, lists) {
  const tiles = [];
  const traffic = latest.get('net/traffic');
  const internet = latest.get('net/internet');
  if (traffic || internet) {
    const ch = (traffic && traffic.chart) || {};
    const now = (ch.values && ch.values[ch.default || '']) || null;
    const split = (txt) => { const m = /^([\d.]+)(.*)$/.exec(txt); return m ? [m[1], m[2].replace(/\/s$/, '/s')] : [txt, '']; };
    const [big, unit] = now ? split(rate(now[0])) : ['\u2013', ''];
    tiles.push({ key: 'internet', label: 'Internet', icon: 'globe', hue: 'blue', big, unit: now ? unit : '',
      cap: internet && internet.level === 'bad' ? (internet.msg || 'not reached')
        : now ? 'down now \u00b7 ' + rate(now[1]) + ' up' : 'up', amber: !!(internet && internet.level === 'bad'), href: '#m/net' });
  }
  const clients = latest.get('core/clients');
  const ring = clients && clients.gauge && clients.gauge.ring;
  if (ring) {
    const known = (ring.keys || []).find((k) => /^Known/.test(k.label)) || (clients.gauge.figures || []).find((f) => /^Known/.test(f.label));
    tiles.push({ key: 'devices', label: 'Devices', icon: 'devices', hue: 'teal', big: ring.center, unit: 'online',
      cap: known ? known.value + ' known' : '', href: '#m/net' });
  }
  if (Array.isArray(lists)) {
    const on = lists.filter((l) => l.enabled);
    if (on.length) {
      const names = on.reduce((n, l) => n + (l.names || 0), 0);
      tiles.push({ key: 'blocking', label: 'Blocking', icon: 'shield', hue: 'indigo', big: 'On', unit: '',
        cap: names ? names.toLocaleString('en-GB') + ' ad and tracker sites' : 'the lists are being fetched', href: '#m/dns' });
    } else {
      const dns = latest.get('dns/dns');
      const q = dns && dns.number && (dns.number.figures || []).find((f) => f.label === 'Queries');
      tiles.push({ key: 'blocking', label: 'Answered', icon: 'search', hue: 'indigo', big: q && q.value !== '-' ? q.value : '\u2013', unit: '',
        cap: 'names, since DNS started \u00b7 blocking is off', href: '#m/dns' });
    }
  }
  return tiles;
}

/* Storage: the NAS's disks added up; on a machine with none, the disk the
 * system is on. */
function storageTile(latest) {
  const nas = latest.get('nas/disks');
  // The NAS's card without its figures is one not reporting.
  if (nas && !nas.facts) return { key: 'storage', label: 'Storage', icon: 'data', hue: 'green', big: '\u2013', unit: '', cap: nas.msg || 'not reporting', amber: true, href: '#m/nas' };
  if (nas) {
    const f = nas.facts;
    if (!f.bytes) return { key: 'storage', label: 'Storage', icon: 'data', hue: 'green', big: '\u2013', unit: '', cap: 'no disk in use yet', href: '#m/nas' };
    const [big, unit] = sizeParts(f.free);
    return { key: 'storage', label: 'Storage', icon: 'data', hue: 'green', big, unit: unit + ' free', cap: 'of ' + sizeParts(f.bytes).join(' '),
      amber: f.free * 10 < f.bytes, href: '#m/nas' };
  }
  const sys = latest.get('sys/status');
  const f = sys && sys.facts;
  if (!f || !f.root_bytes) return null;
  const [big, unit] = sizeParts(f.root_free);
  return { key: 'storage', label: 'Storage', icon: 'data', hue: 'green', big, unit: unit + ' free', cap: 'of ' + sizeParts(f.root_bytes).join(' ') + ' \u00b7 the system disk',
    amber: f.root_free * 10 < f.root_bytes, href: '#m/sys' };
}

function nasTiles(latest) {
  const tiles = [storageTile(latest)];
  const disks = latest.get('nas/disks');
  if (disks && disks.facts && disks.facts.disks) {
    const f = disks.facts;
    const mirrored = f.mirrors === f.disks;
    const well = disks.level === 'good';
    tiles.push({ key: 'disks', label: 'Disks', icon: 'disk', hue: 'purple', big: mirrored ? 'Mirrored' : String(f.disks), unit: mirrored ? '' : (f.disks === 1 ? 'disk' : 'disks'),
      cap: well ? 'all well' : disks.msg || 'not reporting', amber: !well, href: '#m/nas' });
  }
  const shares = latest.get('nas/shares');
  if (shares && shares.facts) {
    const f = shares.facts;
    tiles.push({ key: 'shares', label: 'Shares', icon: 'share', hue: 'pink', big: String(f.shares || 0), unit: f.shares === 1 ? 'share' : 'shares',
      cap: !f.shares ? 'none yet' : f.people ? (f.people === 1 ? '1 person' : f.people + ' people') + ' using them now' : 'nobody using them now',
      href: '#m/nas' });
  }
  return tiles.filter(Boolean);
}

function memoryTile(latest) {
  const sys = latest.get('sys/status');
  const f = sys && sys.facts;
  if (!f || f.mem_pct === undefined) return null;
  return { key: 'memory', label: 'Memory', icon: 'chip', hue: 'teal', big: String(Math.round(f.mem_pct)), unit: '% used',
    cap: f.cpu_pct === undefined ? '' : 'processor ' + Math.round(f.cpu_pct) + '% busy', amber: f.mem_pct >= 90, href: '#m/sys' };
}

function appsTiles(latest) {
  const tiles = [];
  const apps = latest.get('apps/apps');
  if (apps && apps.facts) {
    const f = apps.facts;
    const extra = [];
    if (f.stopped) extra.push(f.stopped + ' stopped');
    if (f.updates) extra.push(f.updates + (f.updates === 1 ? ' with an update' : ' with updates'));
    tiles.push({ key: 'apps', label: 'Apps', icon: 'grid', hue: 'violet', big: String(f.running || 0), unit: 'running',
      cap: !f.installed ? 'none installed yet' : f.failing ? apps.msg : extra.join(' \u00b7 ') || 'all of them',
      amber: !!f.failing, href: '#m/apps' });
  }
  tiles.push(storageTile(latest), memoryTile(latest));
  return tiles.filter(Boolean);
}

/* homeTiles is the four figures (decisions 263, 286): three from what the
 * machine is, and this panel. One kind has its own three; several have
 * each kind's first, then the next ones in turn, router first -- so a
 * router with a NAS shows Internet, Devices, Storage. A tile two kinds
 * share (Storage) is shown once. Without kinds, a router's. */
export function homeTiles(latest, lists, version, upgrade, kinds) {
  const order = kinds || ['router'];
  const per = order.map((k) => (k === 'router' ? routerTiles(latest, lists)
    : k === 'nas' ? nasTiles(latest) : k === 'apps' ? appsTiles(latest)
      : [memoryTile(latest), storageTile(latest)].filter(Boolean)));
  const chosen = [];
  const keys = new Set();
  const take = (k, i) => {
    const t = per[k][i];
    if (!t || keys.has(t.key) || chosen.length >= 3) return;
    keys.add(t.key);
    chosen.push({ k, i, t });
  };
  per.forEach((_, k) => take(k, 0));
  for (let i = 1; i < 3 && chosen.length < 3; i++) per.forEach((_, k) => take(k, i));
  chosen.sort((a, b) => (a.k - b.k) || (a.i - b.i));
  const tiles = chosen.map((c) => c.t);
  if (version) {
    const ready = upgrade && upgrade.staged && !upgrade.pending;
    tiles.push({ key: 'panel', label: 'This panel', icon: 'server', hue: 'orange', big: String(version).split('.').slice(0, 2).join('.'), unit: '',
      cap: ready ? upgrade.staged.version + ' is ready' : upgrade ? 'up to date' : 'version ' + version,
      amber: !!ready, href: can('panel.admin') ? '#maint' : '#about' });
  }
  return tiles;
}

/* homeToday is today's moments from the Activity card, newest first:
 * the time, what happened, and the page it is about. */
export function homeToday(card, now = new Date()) {
  const rows = (card && card.list && card.list.rows) || [];
  return rows.filter((r) => r.when && new Date(r.when).toDateString() === now.toDateString())
    .map((r) => ({ at: hhmm(new Date(r.when)), text: r.name, detail: r.detail || '', href: r.link ? '#' + r.link : '',
      level: r.level || '' }));
}

/* homeOthers is Home's Other panels (1.202.0, decision 412): a line a
 * paired panel, from the cards Home is already given of it -- its summary
 * card, and a line a job it does where its own cards say (fleetJobs, as
 * Fleet's cards did). Amber where its summary is. In the catalog's order. */
export function homeOthers(catalog, latest) {
  const out = [];
  for (const e of catalog || []) {
    const m = /^peer:([0-9a-f]{16})\/panel$/.exec(String(e.key || ''));
    if (!m) continue;
    const c = latest.get(e.key);
    const prefix = 'peer:' + m[1] + '/';
    const cs = {};
    for (const x of catalog) {
      const k = String(x.key || '');
      if (k.startsWith(prefix) && k !== e.key && latest.has(k)) cs[k.slice(prefix.length)] = { entry: x, card: latest.get(k) };
    }
    const name = e.panel || e.title || m[1];
    const modules = [['net/internet', 'router'], ['nas/disks', 'nas'], ['apps/apps', 'apps']].filter(([k]) => cs[k]).map(([, id]) => ({ id }));
    const answering = c && c.level !== 'warn';
    const jobs = answering && modules.length ? fleetJobs({ name, modules, status: { problems: [] } }, cs) : [];
    const state = (c && c.status && c.status.text) || 'Checking';
    const bad = Boolean(c && (c.level === 'bad' || c.level === 'warn')) || jobs.some((j) => j.bad);
    out.push({ key: e.key, fp: m[1], name, state, detail: (c && c.status && c.status.detail) || '', bad, jobs, cs });
  }
  return out;
}

/* panelCard is one other panel's card on Home (1.232.0): what it is and
 * how; its version; what needs a look, in amber, with Install where this
 * panel can take you to it; a line a job; its modules; how it is
 * reached, and Manage. One alone is drawn wide (.one). */
function panelCard(p) {
  const go = (view) => () => switchPanel(p.fp, view);
  return el('article', { class: 'hnpanel' + (p.notices.length ? ' amber' : '') + (p.answering ? '' : ' quiet'), 'data-key': p.key },
    el('div', { class: 'hnpwho' },
      el('div', { class: 'hnphead' },
        el('span', { class: 'hnpicon k-' + p.hue, 'aria-hidden': 'true' }, glyphSVG(p.icon, 20)),
        el('span', { class: 'hnpname' }, el('strong', { text: p.name }), p.what ? el('span', { class: 'hnpwhat', text: p.what }) : null)),
      p.state ? el('span', { class: 'hnpstate', text: p.state }) : null,
      p.version ? el('span', { class: 'hnpver' }, el('span', { text: 'Version ' + p.version }),
        p.versionNote ? el('span', { class: 'dim', text: ' \u00b7 ' + p.versionNote }) : null) : null,
      ...p.notices.map((n) => el('div', { class: 'hnpnote' }, el('span', { class: 'hnpnotetext', text: n.text }),
        n.detail ? el('span', { class: 'hnpnotedetail', text: n.detail }) : null,
        n.install ? el('button', { type: 'button', class: 'btn primary', text: 'Install on ' + p.name, onclick: go('maint') }) : null))),
    p.jobs.length ? el('div', { class: 'hnpjobs' }, el('span', { class: 'hnpsub', text: 'What it does' }),
      ...p.jobs.map((j) => el('div', { class: 'hnpjob' + (j.bad ? ' amber' : '') }, el('span', { class: 'hnpjobhead', text: j.head }),
        j.detail ? el('span', { class: 'hnpjobdetail', text: j.detail }) : null))) : null,
    el('div', { class: 'hnpmods' },
      p.modules.length ? el('span', { class: 'hnpsub', text: 'Modules' }) : null,
      p.modules.length ? el('div', { class: 'hnpchips' }, ...p.modules.map((m) => el('span', { class: 'hnpchip', text: m }))) : null,
      el('div', { class: 'hnpfoot' }, el('span', { class: 'dim', text: p.foot }),
        p.canManage ? el('button', { type: 'button', class: 'hnplink', text: 'Manage ' + p.name + ' \u203a', onclick: go('home') })
          : el('a', { class: 'hnplink', href: '#panels', text: p.gone ? 'What to try \u203a' : 'Open in Other panels \u203a' }))));
}

export async function homeNowView(main) {
  offerProfiles();
  /* Its shape before its figures (1.175.0, the operator's ask): the
   * sentence, four tiles, the traffic and today drawn as skeletons while
   * the machine is asked, so the page does not arrive empty and then jump.
   * The first paint replaces each part, whatever it finds. */
  const sk = (...kinds) => el('span', { class: 'skeleton', 'aria-hidden': 'true' }, ...kinds.map((k) => el('span', { class: 'sk ' + k })));
  const when = el('span', { class: 'hnwhen', text: partOfDay() });
  const title = el('h2', { class: 'hntitle', 'aria-busy': 'true', 'aria-label': 'Checking' }, sk('headline hnskt'));
  const line = el('p', { class: 'hnline' }, sk('line'));
  const tiles = el('div', { class: 'hntiles' },
    ...[0, 1, 2, 3].map(() => el('div', { class: 'hntile hnskel', 'aria-hidden': 'true' }, sk('name', 'headline', 'short'))));
  const looks = el('section', { class: 'hnlooks', hidden: true });
  const today = el('section', { class: 'hntoday' }, sk('name', 'line', 'line'));
  /* Other panels: a card each (1.232.0), right under the tiles. Under
   * Today, a line each, from 1.202.0 (decision 412) until then. */
  const othersBox = el('section', { class: 'hnothers', hidden: true, 'aria-label': 'Other panels' });
  /* The traffic, on every Home (1.173.0, decisions 312-313): the old
   * Home's chart in the new form, under what wants a look. */
  const trafficBox = el('div', { class: 'hntrafficbox' },
    el('div', { class: 'hntrcard hnskel', 'aria-hidden': 'true' }, sk('name', 'headline', 'short'), el('div', { class: 'hnskchart' })));
  let skeleton = true;
  let ready = false;
  let unread = '';
  const sayUnread = () => {
    clear(title).textContent = 'Home couldn’t be read.';
    clear(line).textContent = unread;
  };
  main.append(el('div', { class: 'hn' },
    el('header', { class: 'hnhead' }, when, title, helpButton('home'), line), tiles, othersBox, looks, trafficBox, today));

  let catalog = [];
  const latest = new Map();
  let lists = null;
  let people = null;
  let upgrade = null;
  let os = null;
  let fleetNow = null; // GET /api/fleet?home=1 (1.232.0)
  let es = null;
  let disposed = false;
  let offModules = () => {};
  let onVisible = null;
  let timer = null;
  const drawn = { tiles: null, looks: '', today: null, others: '' }; // null: the skeleton is there
  let traffic = null;     // { key, view }
  let prefsCore = null;
  state.cleanup = () => {
    disposed = true;
    if (traffic && traffic.view.stop) { try { traffic.view.stop(); } catch { /* going away */ } }
    if (es) { es.close(); es = null; }
    if (timer) clearInterval(timer);
    offModules();
    if (onVisible && typeof document !== 'undefined' && document.removeEventListener) document.removeEventListener('visibilitychange', onVisible);
  };

  const paint = () => {
    // Not before the cards and the modules are in: the skeleton says "not yet", a half-read Home would say "fine".
    if (!ready) return;
    const l = homeLooks(catalog, latest, upgrade, os);
    const kinds = machineKinds(state.modules);
    const pcards = homePanelCards(homeOthers(catalog, latest), fleetNow, state.server && state.server.version);
    const s = homeSentence(l, latest, catalog, people, kinds, pcards);
    if (skeleton) {
      // The first paint: every skeleton goes, whether or not there is anything in its place.
      skeleton = false;
      title.removeAttribute('aria-busy');
      title.removeAttribute('aria-label');
      clear(title);
      clear(line);
      if (!traffic) { clear(trafficBox); trafficBox.hidden = true; }
    }
    if (title.textContent !== s.title) title.textContent = s.title;
    if (line.textContent !== s.line) line.textContent = s.line;
    title.classList.toggle('look', l.length > 0);

    const t = homeTiles(latest, lists, state.server && state.server.version, upgrade, kinds);
    const tKey = t.map((x) => x.key).join();
    if (tKey !== drawn.tiles) {
      drawn.tiles = tKey;
      clear(tiles);
      for (const x of t) {
        // Its icon and label in its hue, the figure in ink (1.172.0, decision 307).
        tiles.append(el('a', { class: 'hntile k-' + (x.hue || 'grey'), href: x.href, 'data-key': x.key },
          el('span', { class: 'hnlbl' }, glyphSVG(x.icon || 'list', 18), el('span', { text: x.label })),
          el('span', { class: 'hnbig' }, el('span', { class: 'hnnum' }), el('span', { class: 'hnunit' })),
          el('span', { class: 'hncap' })));
      }
    }
    t.forEach((x, i) => {
      const n = tiles.children[i];
      if (!n) return;
      const [, bigBox, cap] = n.children;
      const [num, unit] = bigBox.children;
      if (num.textContent !== x.big) num.textContent = x.big;
      if (unit.textContent !== (x.unit || '')) unit.textContent = x.unit || '';
      if (cap.textContent !== x.cap) cap.textContent = x.cap;
      n.classList.toggle('amber', !!x.amber);
    });

    const lKey = JSON.stringify(l);
    if (lKey !== drawn.looks) {
      drawn.looks = lKey;
      clear(looks);
      looks.hidden = !l.length;
      if (l.length) {
        looks.append(headTitle('Worth a look', 'alert', 'amber'),
          ...l.map((x) => el(x.href ? 'a' : 'div', { class: 'hnlook', href: x.href },
            el('span', { class: 'hndot', 'aria-hidden': 'true' }),
            el('span', { class: 'grow' }, el('span', { class: 'hnlooktext', text: x.text }),
              x.where ? el('span', { class: 'hnwhere', text: x.where }) : null),
            x.href ? el('span', { class: 'chev', 'aria-hidden': 'true', text: '\u203a' }) : null)));
      }
    }

    const hasActivity = catalog.some((e) => e.key === 'core/activity');
    const d = homeToday(latest.get('core/activity'));
    const dKey = JSON.stringify(d) + hasActivity;
    if (dKey !== drawn.today) {
      drawn.today = dKey;
      clear(today);
      today.hidden = !hasActivity;
      if (hasActivity) {
        today.append(el('div', { class: 'hntodayhead' }, headTitle('Today', 'clock', 'blue'),
          el('a', { href: '#recent', text: 'All activity' })));
        if (!d.length) today.append(el('p', { class: 'hnquiet', text: 'Nothing has happened yet today.' }));
        for (const x of d.slice(0, 6)) {
          today.append(el(x.href ? 'a' : 'div', { class: 'hnmoment' + (x.level ? ' lvl' + x.level : ''), href: x.href || null },
            el('span', { class: 'hntime', text: x.at }),
            el('span', { class: 'grow' }, x.text, x.detail ? el('span', { class: 'hnwhere', text: ' \u00b7 ' + x.detail }) : null)));
        }
      }
    }

    const oKey = JSON.stringify(pcards);
    if (oKey !== drawn.others) {
      drawn.others = oKey;
      clear(othersBox);
      othersBox.hidden = !pcards.length;
      if (pcards.length) {
        othersBox.append(el('div', { class: 'hntodayhead' }, headTitle('Other panels', 'server', 'orange'),
          el('a', { href: '#panels', text: 'All of them' })),
        el('div', { class: 'hnpanels' + (pcards.length === 1 ? ' one' : '') }, ...pcards.map(panelCard)));
      }
    }
  };

  /* The port kept for it: the old Home's choice for its card, or the
   * setting from before cards; Keep writes both, so the two agree. */
  const keptPort = (key) => {
    const cards = (prefsCore && prefsCore.home && prefsCore.home.cards) || [];
    const c = Array.isArray(cards) ? cards.find((x) => x && x.key === key) : null;
    return c && c.option !== undefined ? String(c.option) : String((prefsCore && prefsCore.traffic_interface) || '');
  };
  const keepPort = async (key, opt) => {
    const base = prefsCore || {};
    const home = base.home && Array.isArray(base.home.cards)
      ? { ...base.home, cards: base.home.cards.map((x) => (x && x.key === key ? { ...x, option: opt } : x)) } : base.home;
    await api('/api/prefs/core', { method: 'PUT', body: { ...base, traffic_interface: opt, home } });
  };
  const paintTraffic = () => {
    const entry = catalog.find((e) => e.type === 'chart');
    if (!entry) {
      if (traffic && traffic.view.stop) traffic.view.stop();
      traffic = null;
      clear(trafficBox);
      trafficBox.hidden = true;
      return;
    }
    if (!traffic || traffic.key !== entry.key) {
      if (traffic && traffic.view.stop) traffic.view.stop();
      traffic = { key: entry.key, view: chartCardView(entry, keptPort(entry.key), (opt) => keepPort(entry.key, opt)) };
      clear(trafficBox).append(traffic.view.node);
      trafficBox.hidden = false;
    }
    const c = latest.get(entry.key);
    if (c) traffic.view.update(c);
  };

  const apply = (cardsByKey) => {
    for (const [key, c] of Object.entries(cardsByKey || {})) latest.set(key, c);
    paint();
    paintTraffic();
  };

  // What is not on the cards: the lists, the people, the versions. Again each minute.
  const others = async () => {
    const ask = (path) => api(path).catch(() => null);
    const [bl, hh, up, osNow, fl] = await Promise.all([
      can('dns.access') ? ask('/api/blocklists') : null,
      can('core.household.read') ? ask('/api/household') : null,
      can('panel.admin') ? ask('/api/upgrade') : null,
      can('panel.admin') ? ask('/api/os') : null,
      // The other panels' versions and modules, for their cards (1.232.0).
      can('core.fleet.read') && !peer.fp ? ask('/api/fleet?home=1') : null,
    ]);
    if (disposed) return;
    fleetNow = fl;
    lists = bl && Array.isArray(bl.lists) ? bl.lists : null;
    // People only where the panel has some: a house with nobody set up is not "Nobody is home".
    people = hh && Array.isArray(hh.people) && hasPeople ? hh.people : null;
    upgrade = up;
    os = osNow;
    when.textContent = partOfDay();
    paint();
  };
  let hasPeople = false;
  if (can('core.user.read')) {
    try { const p = await api('/api/people'); hasPeople = !!(p && p.people && p.people.length); } catch { /* without the names */ }
  }

  let rereading = false;
  const rereadFor = new Set();
  /* The channels the open stream is on, so load() can tell whether it needs
   * a new one (1.187.3, below). */
  let streamOn = '';
  const openStream = (channels) => {
    if (es) { es.close(); es = null; }
    streamOn = '';
    if (disposed || !channels || !channels.length || typeof EventSource === 'undefined') return;
    const mine = new EventSource(at('/api/events?ch=' + encodeURIComponent(channels.join(','))));
    es = mine;
    streamOn = channels.join(',');
    for (const ch of channels) {
      mine.addEventListener(ch, (ev) => {
        let cs;
        try { cs = (JSON.parse(ev.data).data || {}).cards; } catch { return; /* one bad event */ }
        apply(cs);
        /* A card Home was not offered -- a module switched on, here or on
         * a panel it sees -- and the list is read again, so it is drawn
         * now rather than at the next reload (1.178.0, decision 344). */
        const unknown = Object.keys(cs || {}).filter((k) => !catalog.some((e) => e.key === k) && !rereadFor.has(k));
        if (!rereading && unknown.length) {
          // Once for each: a card the list still does not offer is not asked about again and again.
          for (const k of unknown) rereadFor.add(k);
          rereading = true;
          load().finally(() => { rereading = false; });
        }
      });
    }
    const resync = () => { if (es === mine && !disposed) load(); };
    mine.addEventListener('ready', resync);
    mine.addEventListener('gap', resync);
  };
  const load = async () => {
    let home;
    try { home = await api('/api/home'); } catch (err) {
      unread = String(err.message || err);
      sayUnread();
      return;
    }
    if (disposed) return;
    catalog = home.catalog || [];
    apply(home.cards);
    /* A stream only where there is none, or it is on other channels
     * (1.187.3). The server says "ready" on every connection, and "ready"
     * comes here to read the cards again -- which is right: a card slower
     * than the snapshot's second arrives that way. But this reopened the
     * stream every time, so the new stream's "ready" came here again:
     * round and round, the stream closed for the length of a /api/home each
     * time, every couple of seconds. The traffic chart stopped while it
     * was -- the stutter the operator saw once it was otherwise smooth --
     * and the machine was asked for every card that often. */
    const want = (home.channels || []).join(',');
    if (!(typeof document !== 'undefined' && document.hidden) && (!es || want !== streamOn)) openStream(home.channels);
  };

  try { const got = await api('/api/prefs/core'); prefsCore = (got && got.body) || null; } catch { /* the uplink, then */ }
  // What the machine is decides the tiles: the modules first (1.167.0).
  await Promise.all([load(), others(), modulesReady().catch(() => {})]);
  if (disposed) return;
  ready = true;
  paint();
  // The first paint said what it could; that Home was not read is the news.
  if (unread) sayUnread();
  timer = setInterval(() => { if (!disposed) others(); }, 60000);
  onVisible = () => {
    if (disposed || typeof document === 'undefined') return;
    if (document.hidden) { if (es) { es.close(); es = null; } } else load();
  };
  if (typeof document !== 'undefined' && document.addEventListener) document.addEventListener('visibilitychange', onVisible);
  offModules = onEvent('core.modules', () => { if (!disposed) load(); });
}

/* Verbs are exact and unreadable at a glance. The trail keeps the verb; this
 * is the version for someone passing by. Anything unrecognised falls back to
 * the verb itself rather than being guessed at. */
const READABLE = {
  'core.session.login': 'Signed in',
  'core.session.logout': 'Signed out',
  'core.session.expired': 'Session expired',
  'core.user.create': 'Account created',
  'core.user.update': 'Account changed',
  'core.user.delete': 'Account removed',
  'core.user.password': 'Password changed',
  'core.role.grant': 'Permission granted',
  'core.role.revoke': 'Permission revoked',
  'core.broker.ping': 'Broker reached',
  'core.timezone.set': 'Time zone set',

};

/* The trail keeps the verb, which is exact. This is the version for someone
 * passing the front page. A verb with no entry here shows as itself rather
 * than being guessed at: a wrong plain-English label is worse than a precise
 * obscure one. */
function readable(e) {
  const known = READABLE[e.action];
  const detail = e.target && e.target !== e.action ? ' · ' + e.target : '';
  return (known || e.action) + detail;
}

/* The time of something that happened: 14:02 today, "Mon 14:02" this
 * week, "12 Sep" before that (1.100.0: the Activity card keeps a week). */
export function shortTime(at, now = new Date()) {
  if (!at) return '';
  const d = new Date(at);
  if (Number.isNaN(d.getTime())) return '';
  const hm = hhmm(d);
  if (d.toDateString() === now.toDateString()) return hm;
  if (now - d < 6 * 24 * 3600 * 1000 && now >= d) {
    return WEEKDAYS[d.getDay()] + ' ' + hm;
  }
  // "12 Sep 2026" before that (1.117.2: the operator's format, with the year).
  return dateText(d);
}

/* The panel's own workings. Genuinely useful when something is wrong, and the
 * wrong thing to meet first, which is why it is no longer the front page. */
/* About: what this machine is, and whether it can be newer.
 *
 * It used to be four cards of the panel's own plumbing -- a verb-table
 * ping button, the event stream's transport, each daemon's socket. That
 * is what somebody building the panel wants and not what somebody who
 * owns the appliance wants, and this is the page they land on to answer
 * "what is this and is it up to date".
 *
 * So: the device, the version and the update. The plumbing that was
 * genuinely useful for diagnosis -- whether each module is answering --
 * stays, because a module that is down explains every empty page at
 * once. The rest went; Logs and Audit are where diagnosis lives.
 */

/* Maintenance: what can be done to this appliance.
 *
 * Upgrade, rollback and backup today; restore and factory reset when they
 * exist. It came back at 1.65.0 as the note in the nav table said it
 * would -- removed at 0.98.0 because everything on it was OpenBSD and
 * backup was never built, restored now that those exist.
 *
 * The reason it is a page and not more cards on About: About had become
 * an identity card with an upgrade machine and a backup form stapled to
 * it, which is three subjects wearing one heading. About answers "what is
 * this". This answers "what can I do to it".
 */
/* A pairing code as it is typed (1.111.0): capitals, and the dashes where
 * the code has them -- K7QM-2XWD-9F. Only letters and digits are kept;
 * anything else typed (a dash, a space) is dropped and the dashes put back
 * where they go. A look-alike (0 for Q) is kept as typed, not guessed at:
 * the other panel says it is not the code. A dash follows a full group
 * only while typing forward, so backspace can take it away. The caret
 * stays after the same letter it was after. */
export function codeAsTyped(raw, caret, inserting) {
  const keep = (x) => String(x).toUpperCase().replace(/[^A-Z0-9]/g, '');
  const chars = keep(raw).slice(0, 10);
  const before = Math.min(keep(String(raw).slice(0, caret)).length, chars.length);
  const place = (n) => n + (n > 8 ? 2 : n > 4 ? 1 : 0);
  let value = chars.slice(0, 4);
  if (chars.length > 4) value += '-' + chars.slice(4, 8);
  if (chars.length > 8) value += '-' + chars.slice(8);
  let at = place(before);
  if (inserting && before === chars.length && (chars.length === 4 || chars.length === 8)) {
    value += '-';
    at += 1;
  } else if (inserting && (before === 4 || before === 8) && before < chars.length) {
    at += 1; // after the dash, not before it
  }
  return { value, caret: at };
}

/* Some text onto the clipboard: true if it got there. The clipboard API
 * where the browser allows it (a secure page); the old copy command
 * otherwise. Either can be refused, and then the caller says so. */
async function copyText(text) {
  try {
    if (typeof navigator !== 'undefined' && navigator.clipboard && navigator.clipboard.writeText) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch { /* the old way, below */ }
  try {
    const box = el('textarea', { class: 'visually-hidden', readonly: 'readonly', 'aria-hidden': 'true' });
    box.value = text;
    document.body.append(box);
    box.select();
    const ok = document.execCommand('copy');
    box.remove();
    return !!ok;
  } catch {
    return false;
  }
}

/* Two times the same to the second (1.110.1): the panel keeps a pairing
 * code's expiry in whole seconds, and an older one said it to the
 * nanosecond when the code was made. */
function sameSecond(a, b) {
  const x = Date.parse(a), y = Date.parse(b);
  return !Number.isNaN(x) && Math.floor(x / 1000) === Math.floor(y / 1000);
}

/* --- running from the USB stick (1.139.0; decisions 198-200) -----------
 *
 * While this machine runs the live image, every page says so -- nothing
 * done here is kept after a restart until it is installed -- and offers
 * the install: the page lists the disks, the one it runs from marked and
 * never offered; the disk chosen is confirmed by typing its model; the
 * installer runs `panelctl install`; and the restart is the person's,
 * once the stick is out. For who may install (core.machine.install). */
let liveBandAsked = false;
/* Following a restart (1.142.0, decision 209): a band on every page from
 * the moment a restart is asked for until the machine answers again, then
 * the page loads again by itself. It asks /api/health -- no sign-in
 * needed -- every two seconds: no answer is away; an answer from a
 * panel-api older than the restart is the machine not yet stopped; a
 * newer one that is not ready yet (503: the broker not up) is starting;
 * ready is back. Kept in sessionStorage, so a page loaded again by hand
 * goes on following; after five minutes it says the machine is late, and
 * goes on asking. */
const RESTART_KEY = 'panel.restart';
const RESTART_LATE_MS = 5 * 60 * 1000;
let restartFollow = null;

// restartPhase is where a restart is, from /api/health's answer (null: none) and the seconds since it was asked for.
export function restartPhase(health, elapsedS) {
  if (!health || typeof health.uptime !== 'number') return 'away';
  if (health.uptime > elapsedS) return 'stopping'; // started before it was asked for: the old one
  return health.status === 'ok' ? 'back' : 'starting';
}

const clockText = (ms) => { const s = Math.max(0, Math.floor(ms / 1000)); return Math.floor(s / 60) + ':' + String(s % 60).padStart(2, '0'); };

export function restartBandText(what, phase, elapsedMs) {
  const What = what.charAt(0).toUpperCase() + what.slice(1);
  const t = ' (' + clockText(elapsedMs) + ')';
  if (phase === 'back') return What + ' is back. Loading the page again\u2026';
  if (elapsedMs >= RESTART_LATE_MS) return What + ' isn’t back after ' + Math.floor(elapsedMs / 60000) + ' minutes' + t
    + '. It may still be starting. If it doesn’t come back, check that it has power and its network cable is plugged in.';
  if (phase === 'stopping') return 'Restarting ' + what + '\u2026 it stops answering in a moment.';
  if (phase === 'starting') return What + ' is starting up\u2026' + t;
  return What + ' is restarting. This page waits, and reloads when it’s back' + t + '.';
}

/* followRestart starts following; opts (for the smoke test) give fetch,
 * reload, the clock and the wait between asks. */
export function followRestart(what, opts = {}) {
  if (restartFollow && restartFollow.timer) clearTimeout(restartFollow.timer);
  const now = opts.now || Date.now;
  restartFollow = { what, since: opts.since || now(), phase: 'stopping', opts };
  try { sessionStorage.setItem(RESTART_KEY, JSON.stringify({ what, since: restartFollow.since })); } catch { /* followed on this page only */ }
  paintRestartBand();
  restartFollow.timer = setTimeout(askRestart, opts.every || 2000);
  return restartFollow;
}

async function askRestart() {
  const f = restartFollow;
  if (!f) return;
  const o = f.opts;
  const now = o.now || Date.now;
  let health = null;
  try {
    const ctl = typeof AbortController === 'function' ? new AbortController() : null;
    const stop = ctl ? setTimeout(() => ctl.abort(), 4000) : null;
    const res = await (o.fetch || fetch)('/api/health', { cache: 'no-store', signal: ctl ? ctl.signal : undefined });
    if (stop) clearTimeout(stop);
    health = await res.json();
  } catch { health = null; }
  if (f !== restartFollow) return;
  f.phase = restartPhase(health, (now() - f.since) / 1000);
  paintRestartBand();
  if (f.phase === 'back') {
    try { sessionStorage.removeItem(RESTART_KEY); } catch { /* nothing kept */ }
    restartFollow = null;
    setTimeout(() => (o.reload || (() => location.reload()))(), o.every ? 0 : 1200);
    return;
  }
  f.timer = setTimeout(askRestart, o.every || (now() - f.since >= RESTART_LATE_MS ? 5000 : 2000));
}

// stopFollowingRestart stops following: the band goes.
export function stopFollowingRestart() {
  if (restartFollow && restartFollow.timer) clearTimeout(restartFollow.timer);
  restartFollow = null;
  try { sessionStorage.removeItem(RESTART_KEY); } catch { /* nothing kept */ }
  paintRestartBand();
}

function paintRestartBand() {
  const band = document.querySelector('.restart-band');
  if (!band) return;
  clear(band);
  const f = restartFollow;
  band.hidden = !f;
  if (!f) return;
  const now = (f.opts.now || Date.now)();
  const late = now - f.since >= RESTART_LATE_MS && f.phase !== 'back';
  band.className = 'restart-band' + (late ? ' late' : '') + (f.phase === 'back' ? ' back' : '');
  band.append(f.phase === 'back' || late ? el('span', { class: 'rbicon', 'aria-hidden': 'true', text: f.phase === 'back' ? '\u2713' : '!' })
    : el('span', { class: 'spin', 'aria-hidden': 'true' }),
  el('span', { text: restartBandText(f.what, f.phase, now - f.since) }));
}

// A restart being followed when the page was loaded again, for a quarter of an hour.
function resumeRestart() {
  if (restartFollow) { paintRestartBand(); return; }
  let kept = null;
  try { kept = JSON.parse(sessionStorage.getItem(RESTART_KEY) || 'null'); } catch { kept = null; }
  if (!kept || !kept.since || Date.now() - kept.since > 15 * 60 * 1000) {
    try { sessionStorage.removeItem(RESTART_KEY); } catch { /* nothing kept */ }
    return;
  }
  followRestart(kept.what || 'the machine', { since: kept.since });
}

async function startLiveBand() {
  const band = document.querySelector('.live-band');
  if (!band || liveBandAsked || !can('core.machine.install')) return;
  liveBandAsked = true;
  let st = null;
  try { st = await api('/api/machine'); } catch { st = null; }
  liveBandAsked = false;
  paintLiveBand(band, st);
}

export function paintLiveBand(band, st) {
  clear(band);
  band.hidden = !(st && st.live);
  if (band.hidden) return;
  const j = st.job;
  const text = j && j.state === 'running' ? 'Installing onto a disk now. Leave the USB stick in until it’s finished.'
    : j && j.state === 'done' ? 'Installed. Take the USB stick out, then restart to start from the disk.'
      : 'This machine is running from the USB stick. Nothing you change here is saved after a restart.';
  band.append(el('span', { text }),
    el('a', { class: 'btn', href: '#install', text: j && (j.state === 'running' || j.state === 'done') ? 'Open' : 'Install onto this machine' }));
}

const sameWords = (a, b) => String(a || '').trim().split(/\s+/).join(' ').toLowerCase()
  === String(b || '').trim().split(/\s+/).join(' ').toLowerCase();

export function installView(main) {
  const box = el('div', { class: 'installpage' });
  main.append(el('div', { class: 'hnhead oldhead' }, el('h2', { text: 'Install onto this machine' }), helpButton('install')), box);
  let chosen = '';
  let st = null;
  let timer = null;
  let said = '';
  let restarting = false;
  const load = async () => {
    try { st = await api('/api/machine'); } catch (err) { st = { problem: err.message }; }
    paint();
    const band = document.querySelector('.live-band');
    if (band) paintLiveBand(band, st);
    clearTimeout(timer);
    if (st && st.job && st.job.state === 'running' && box.isConnected !== false) timer = setTimeout(load, 2000);
  };
  const paint = () => {
    clear(box);
    if (!st) return;
    if (st.problem && !st.disks) {
      box.append(el('div', { class: 'err' }, el('span', { text: st.problem })));
      return;
    }
    const j = st.job;
    if (restarting) {
      box.append(el('div', { class: 'panelcard installcard' },
        el('p', { class: 'lede', text: 'Restarting. In a minute or two it starts from the disk. Open this page again then.' })));
      return;
    }
    if (j && (j.state === 'running' || j.state === 'done' || j.state === 'failed')) {
      const step = (j.steps && j.steps[0]) || {};
      const card = el('div', { class: 'panelcard installcard' }, el('h3', { class: 'hhcardtitle', text: step.text || 'Installing' }));
      if (j.state === 'running') {
        card.append(el('p', { class: 'installnow' }, el('span', { class: 'spin', 'aria-hidden': 'true' }),
          el('span', { text: step.detail || 'Starting…' })),
          el('p', { class: 'dim', text: 'This takes several minutes. Don’t switch the machine off or take the USB stick out.' }));
      } else if (j.state === 'done') {
        card.append(el('p', { class: 'lede', text: 'Installed. Take the USB stick out, then restart. The machine then starts from the disk, '
          + 'with the accounts and settings you have here.' }),
        busyButton('Restart', async () => {
          const out = await api('/api/machine/restart', { method: 'POST', body: {} });
          if (out && out.ok) { restarting = true; paint(); followRestart('the machine'); } else { said = (out && out.problem) || 'The restart couldn’t be started.'; paint(); }
        }, { class: 'primary', busy: 'Restarting…' }));
      } else {
        card.append(el('div', { class: 'err' }, el('span', { text: 'The install didn’t finish: ' + (j.problem || 'see the log') + '. '
          + 'The disk is only partly written and won’t start. Choose a disk and install again.' })));
      }
      box.append(card);
      if (said) box.append(el('div', { class: 'err' }, el('span', { text: said })));
      if (j.state !== 'failed') return;
    }
    if (!st.live) {
      box.append(el('p', { class: 'lede', text: 'This machine is already installed. It isn’t running from a USB stick.' }));
      return;
    }
    box.append(el('p', { class: 'lede', text: 'This machine is running from the USB stick. Installing copies it onto a disk inside the machine, '
      + 'with its accounts and settings. After that, the machine starts from that disk.' }));
    if (!st.marked) {
      box.append(el('div', { class: 'err' }, el('span', { text: 'panel can’t tell the USB stick apart from the other disks, so it can’t install from here. '
        + 'Use `panelctl install` on the machine’s own screen instead. It shows you the disks.' })));
      return;
    }
    const list = el('div', { class: 'panelcard installdisks', role: 'radiogroup', 'aria-label': 'The disks' });
    for (const d of st.disks || []) {
      const off = Boolean(d.refused);
      const row = el('button', { type: 'button', class: 'installdisk' + (chosen === d.name ? ' on' : '') + (off ? ' off' : ''),
        role: 'radio', 'aria-checked': chosen === d.name ? 'true' : 'false', disabled: off,
        onclick: () => { chosen = d.name; said = ''; paint(); } },
      el('span', { class: 'installdiskname', text: d.model || d.name }),
      el('span', { class: 'installdisksub', text: [d.size, d.path, d.removable ? 'removable' : '',
        d.partitions ? d.partitions + (d.partitions === 1 ? ' partition' : ' partitions') : 'empty'].filter(Boolean).join(' · ') }),
      off ? el('span', { class: 'installdiskwhy', text: d.refused }) : null);
      list.append(row);
    }
    box.append(el('h3', { class: 'hhcardtitle', text: 'Which disk?' }), list);
    const d = (st.disks || []).find((x) => x.name === chosen && !x.refused);
    if (!d) return;
    const typed = el('input', { type: 'text', class: 'installtype', autocomplete: 'off', spellcheck: 'false',
      'aria-label': 'Type ' + d.confirm + ' to confirm' });
    const go = busyButton('Erase it and install', async () => {
      said = '';
      const out = await api('/api/machine/install', { method: 'POST', body: { disk: d.name, confirm: typed.value } });
      if (!out || !out.ok) { said = (out && out.problem) || 'The install couldn’t be started.'; paint(); return; }
      await load();
    }, { class: 'root', busy: 'Starting…' });
    go.disabled = true;
    const follow = () => { go.disabled = !sameWords(typed.value, d.confirm); };
    typed.addEventListener('input', follow);
    box.append(el('div', { class: 'panelcard installcard' },
      el('h3', { class: 'hhcardtitle', text: 'Installing onto ' + (d.model || d.name) + ' (' + d.path + ', ' + d.size + ')' }),
      el('ul', { class: 'installwill' },
        el('li', { text: 'erases everything on it' + (d.partitions ? ', its ' + d.partitions + (d.partitions === 1 ? ' partition' : ' partitions')
          + ' too. Nothing on it can be recovered' : '') }),
        el('li', { text: 'copies this running machine onto it, with its accounts and settings' }),
        el('li', { text: 'makes it start from the disk' }),
        el('li', { text: 'locks root’s password, so logging in as root over SSH needs a key' })),
      el('label', { class: 'fwlabel', text: 'Type ' + d.confirm + ' to confirm' }), typed,
      el('div', { class: 'cardacts' }, go)));
    if (said) box.append(el('div', { class: 'err' }, el('span', { text: said })));
  };
  load();
  return () => clearTimeout(timer);
}

/* Maintenance in the new look (1.160.0; web/maint.js, decision 259): rows
 * that open drawers, each drawer one of the cards below. The old page is
 * #maint/old while the new one is new (decision 260). */
export function maintNowView(main) {
  const stop = maintPage(main, {
    el, clear, api, can, openDrawer, closeDrawer, busyButton, dateText, dateTimeText, timeText, duration, followRestart, help: helpButton, title: headTitle,
    cards: {
      upgrade: makeUpgradeCard,
      os: () => osUpdatesCard(),
      name: () => certNameCard(),
      relay: () => relayCard(),
      backup: () => backupCard({ el, clear, button: busyButton, choose: chooseSheet }, { csrf: () => state.csrf || '' }),
      restore: () => restoreCard({ el, clear, button: busyButton, choose: chooseSheet,
        fmt: { bytes, date: dateText, dateTime: dateTimeText, time: timeText } }, { csrf: () => state.csrf || '' }),
    },
  });
  state.cleanup = stop;
}

// Wi-Fi speed (1.220.0; speed.js).
function speedView(main) {
  state.cleanup = speedPage(main, { el, clear, api, csrf: () => state.csrf, help: helpButton, dateTimeText });
}

export async function statusNowView(main) {
  // The module list first: whether Containers is here decides a section.
  await modulesReady();
  const stop = statusPage(main, {
    el, clear, api, can, openDrawer, busyButton, bytes, duration, help: helpButton, title: headTitle, dateTime: dateTimeText,
    containersOn: () => {
      const m = (state.modules || []).find((x) => x.id === 'containers');
      return Boolean(m && moduleOn(m) && m.available);
    },
    // A module's page in a drawer: what to call when the drawer closes, once it is mounted.
    mountInto: async (body, id) => {
      const unsubs = [];
      const stop = await mountModuleInto(body, id, unsubs);
      return () => {
        if (typeof stop === 'function') stop();
        for (const u of unsubs) u();
      };
    },
  });
  state.cleanup = stop;
}

function makeUpgradeCard() {
  /* Upgrading, for an admin.
   *
   * Only for somebody who could actually do it -- offering a button that
   * returns 403 is worse than not offering one. The whole page is behind
   * the same permission, so this is belt and braces; kept because the
   * card is imported and could be placed somewhere less guarded.
   */
  return upgradeCard({
        /* The same shape a module gets, built from what app.js actually
         * calls these.
         *
         * The first version passed `button` and `fmt`, which are the
         * names a *module* sees -- in app.js they are `busyButton` and an
         * object built inline at the module context. Neither existed
         * here, so aboutView threw before appending anything and the
         * whole page came up empty, not just this card.
         *
         * ui-smoke did not catch it: it runs module entry points, and
         * app.js's own views are not modules. */
        el, clear,
        button: busyButton,
        choose: chooseSheet,
        fmt: { duration, bytes, pct, rate, date: dateText, dateTime: dateTimeText, time: timeText },
    /* A sparkline (1.124.0, the Network page's Devices card): the shell's
     * own, so every small graph on every page looks alike. values: a
     * series, null for a gap; zero: scaled from 0 (a rate); kind: 'down',
     * 'up' or 'count' for its colour; label: what it is, for a reader. */
    spark: (values, opts) => sparkline(values, opts),
        drawer: { open: openDrawer, close: closeDrawer },
      }, {
        api,
        /* The upload is a raw body rather than JSON: 47MB base64'd would
         * be a third larger again, and the endpoint reads the body
         * straight to a file. */
        /* XMLHttpRequest, not fetch, and that is the whole point.
         *
         * `fetch` cannot report upload progress -- there is no hook for
         * bytes sent, only for bytes received. A 47MB release over wifi
         * takes long enough that a page showing nothing is a page that
         * looks broken, and somebody reloads it half way through.
         *
         * XHR's upload.onprogress is the one thing it still does better,
         * so this is a real reason to use it rather than nostalgia.
         *
         * `onProgress` is optional so a caller that does not care -- or a
         * test -- need not supply one.
         */
        upload: (file, onProgress) => uploadFile('/api/upgrade/upload', file, onProgress),
      });
}

export function aboutView(main) {
  main.append(el('div', { class: 'hnhead oldhead' },
    el('h2', { text: 'About' }), helpButton('about'),
    el('p', { class: 'lede', text: 'What this machine is, and whether it is up to date.' })));

  /* The device, from the sys module.
   *
   * Filled in when the fetch lands rather than being absent until then:
   * a card that appears late moves everything under it, and this is the
   * first thing on the page.
   */
  const deviceRows = el('div');
  const device = el('div', { class: 'card' }, el('h3', { text: 'device' }), deviceRows);

  const paintDevice = (got) => {
    const h = (got && got.host) || {};
    const rows = [
      ['name', h.hostname || '-'],
      ['model', h.model || h.machine || '-'],
      ['system', [h.os, h.release].filter(Boolean).join(' ') || '-'],
      ['processors', h.ncpu ? String(h.ncpu) : '-'],
      ['running for', h.uptime_sec ? duration(h.uptime_sec) : '-'],
    ];
    clear(deviceRows).append(kv(rows));
  };
  paintDevice(null);
  api('/api/m/sys/overview').then(paintDevice).catch(() => {});

  /* The event stream card and the broker's ping button are gone.
   *
   * Both were built for somebody developing the panel: one showed the
   * SSE transport and channel count, the other called a verb to prove
   * the socket worked. Neither answers a question the owner of an
   * appliance has, and this is the page they land on.
   *
   * They were useful and are not lost: the audit log records every verb
   * call, and the live event stream indicator in the footer says whether
   * it is connected.
   */
  /* Which parts are answering.
   *
   * The one piece of the old plumbing worth keeping. A module that is
   * down explains every empty page at once, and there is nowhere else
   * that says so -- the pages themselves just report nothing, which is
   * the fault this whole session kept finding.
   *
   * The sentence about module_dir and uids went: it describes how the
   * panel is built, which is a thing for the README.
   */
  const modules = el('div', { class: 'card' }, el('h3', { text: 'components' }),
    el('div', { id: 'overview-modules' }));

  /* The upgrade and backup cards have MOVED to Maintenance.
   *
   * They were here because there was nowhere else, and About became an
   * identity card with an upgrade machine and a backup form stapled to
   * it. About answers "what is this"; what can be done to it is its own
   * page now. The version a reader wants from About is below, as a fact
   * rather than as a control.
   */
  main.append(el('div', { class: 'cards' }, device, modules));
  refreshModuleCard();
}

/* The context a module gets, whether it is drawing a whole page or a summary
 * on the front one. Identical either way: a module should not have to know
 * which it is doing. */
/* Which disclosures a person has opened, by key. Cleared when the view changes,
 * because an open panel on one page says nothing about another. */
const openDisclosures = new Set();

export function moduleCtx(id, root, unsubs, opts = {}) {
  const subs = unsubs || [];
  return {
    root,

    /* True when this module is one section of a page that holds several.
     *
     * A module renders its own <h2> and lede, which is right when it owns
     * the page. On the combined Local network page that would be three
     * h2s under each other -- wrong for a screen reader, not just untidy
     * -- and three ledes saying overlapping things.
     *
     * The module decides what to do with it. The shell cannot: only the
     * module knows which of its headings is the page title and which are
     * its own sections.
     */
    embedded: Boolean(opts.embedded),
    /* The machine the page is about, by address: another panel's while it
     * is managed (1.114.0) -- for a link to something it serves itself,
     * such as an app's own page. */
    host: () => (peer.fp && peer.host ? peer.host : location.hostname),
    el,
    clear,
    can,
    api: (path, opts) => api('/api/m/' + id + path, opts),
    /* A named list of core endpoints a module page may call.
     *
     * ctx.api scopes a page to /api/m/<id>/, which is what keeps modules
     * from reaching into each other and into the panel's own routes.
     * Blocklists broke that assumption honestly: they live in the
     * database, which only panel-api can touch, and the page that shows
     * them belongs to the DNS module. The module daemon cannot forward
     * them either -- it has no session and the api speaks TLS with a
     * cookie.
     *
     * So this is an allowlist rather than an escape hatch: a fixed set of
     * paths, named here where the exception is visible, and anything not
     * in it is refused. Adding to it is a decision somebody makes on
     * purpose, which is the property the scoping was protecting.
     */
    core: (path, opts) => {
      /* net-devices joins the list, for the same honest reason
       * blocklists did.
       *
       * It is the PANEL's record of devices it has seen -- in the
       * database, which only panel-api can touch -- not another module's
       * data, so allowing it does not let modules reach into each other.
       *
       * The VPN page needs it because choosing which devices go over the
       * tunnel means naming devices, and a list of bare addresses is a
       * list nobody can choose from. Read-only, and it carries nothing
       * the person cannot already see on the Clients card.
       */
      /* share-accounts left at 1.120.0: the accounts for shares only are
       * on the Accounts page, which is the shell's own. */
      /* hostname (1.121.0): the device's name, changed from the Status
       * page -- the panel's own route (it restarts the panel), for
       * panel.admin alone. */
      /* people and device-owner (1.125.0): the Network page's "Belongs to",
       * which the household page's "At home now" reads -- the panel's
       * own record, for core.user.write. */
      /* device-pause (1.149.0): the Network page's "Internet" in a device's
       * drawer has called it since 1.133.0 and was refused here every
       * time, so the drawer never showed it -- found while adding the
       * line's sharing beside it; scripts/core-paths-check.mjs now holds
       * the module pages to this list. shaping, shaping/measure and
       * device-priority (1.149.0, decision 228): the Network page's
       * "Sharing the line" and a device's priority. */
      /* networks (1.198.0): the Isolated and Guest networks, on the
       * Network page; switched through the firewall's window. */
      /* wifi-devices (1.196.0): which Wi-Fi each device on the Network
       * page is on -- an access point's or this panel's own. */
      /* device-labels, device-label and device-find (1.197.0): a device's
       * name and kind as given, and "Find a device…". */
      /* connections and connections/name (1.156.0): the Network page's
       * What's happening, and "Yes, call it...". connections/block and
       * connections/blocks (1.157.0): "Block it for <device>", and the
       * Firewall page's list of them. */
      const allowed = /^\/api\/(blocklists(\/[A-Za-z0-9_-]+|\/refresh)?|net-devices|networks(\/allow)?|ports|device-internet|device-adblock|wifi-devices|device-labels|device-label|device-places|device-place|device-forget|device-find(\/[0-9a-z]{1,64})?|hostname|people|device-owner|device-pause|shaping(\/measure)?|device-priority|connections(\/name|\/block|\/blocks)?|backups-kept|device-data(\/[0-9a-z:]{1,17})?|m\/vpn\/tunnels)$/;
      /* device-data (1.206.0): data use this month, and a device's twelve months. */
      /* m/vpn/tunnels (1.211.0): which VPN tunnel a device goes out over, in its drawer; read-only. */
      /* backups-kept (1.184.0, decision 371): the NAS page's "Backups of
       * other panels" -- the panel's own record of what it keeps. */
      if (!allowed.test(path)) {
        return Promise.reject(new Error(path + ' isn’t a core endpoint modules may call'));
      }
      return api(path, opts);
    },
    /* The link that downloads one of those (1.184.0): through the panel
     * managing this one when it is, as every request is. */
    backupHref: (id, name) => keptHref(id, name),
    on: (channel, fn) => { const off = onEvent(channel, fn); subs.push(off); return off; },
    fmt: { duration, bytes, pct, rate, date: dateText, dateTime: dateTimeText, time: timeText },
    /* A sparkline (1.124.0, the Network page's Devices card): the shell's
     * own, so every small graph on every page looks alike. values: a
     * series, null for a gap; zero: scaled from 0 (a rate); kind: 'down',
     * 'up' or 'count' for its colour; label: what it is, for a reader. */
    spark: (values, opts) => sparkline(values, opts),
    /* What else is installed, so a module can notice something another one
     * declared. Read-only, and only what the person can already see: no module
     * reaches into another, and the firewall never learns what a resolver is.
     * It sees a declared port with no rule, and offers to say so. */
    /* Only enabled ones (1.92.0): a disabled module's declared ports are
     * not something the firewall should offer to open. */
    modules: () => (state.modules || []).filter(moduleOn).map((m) => ({
      id: m.id, name: m.name, available: m.available, provides: m.provides || [],
    })),
    /* A disclosure whose open state survives a repaint.
     *
     * Live pages redraw on every sample, which destroys the element and builds
     * a new one shut -- so anything a person opened closed itself a few seconds
     * later. The state belongs to the page rather than to the element, and this
     * is where it lives so that every module gets it right rather than each
     * discovering the problem separately. */
    /* A list that survives being redrawn. See keyedList above: a row whose key
     * is still there keeps its element, so focus, selection and scroll survive
     * a sample arriving. */
    list: keyedList,
    details: (key, label, body) => {
      const box = el('details', { class: 'advanced' });
      if (openDisclosures.has(key)) box.setAttribute('open', '');
      box.append(el('summary', { text: label }), el('div', { class: 'advanced-body' }, body));
      box.addEventListener('toggle', () => {
        if (box.open) openDisclosures.add(key);
        else openDisclosures.delete(key);
      });
      return box;
    },
    /* A button that says it is working.
     *
     * Every privileged action here is slow enough to notice: a commit
     * validates, loads, and waits to see the daemon still answering. Between the
     * click and the answer the page did nothing at all, which reads as a
     * button that did not take -- and the second click is on a machine that is
     * already mid-change.
     *
     * So the click is the shell's business rather than each module's: disable,
     * show it working, run, restore. It also swallows nothing -- a failure
     * puts the label back so the button can be pressed again.
     */
    button: busyButton,
    /* An icon drawn as the shell draws its own (1.116.0, decision 107). */
    icon: glyphSVG,
    /* Text onto the clipboard, true if it got there (1.117.0: the NAS
     * page's addresses). The panel is often plain http, where the
     * clipboard API is not offered; copyText falls back. */
    copy: copyText,
    qr: qrSVG,
    // A question with its choices, as the app asks it (1.135.3).
    choose: chooseSheet,
    /* The one editing surface, at every width. See the drawer section above
     * for the contract: build(body) populates the drawer and may return a
     * cleanup function. */
    drawer: { open: openDrawer, close: closeDrawer },
    /* The ? for the page's heading, opening its part of the manual (1.171.0, decision 302). */
    help: () => helpButton(id),
    // A section's heading with its icon in its hue (1.172.0, decision 307).
    title: headTitle,
    prefs: {
      load: async () => {
        try {
          const { body } = await api('/api/prefs/' + id);
          return body || null;
        } catch {
          return null;
        }
      },
      save: (settings) => api('/api/prefs/' + id, { method: 'PUT', body: settings }),
      clear: () => api('/api/prefs/' + id, { method: 'DELETE' }),
    },
  };
}

/* refreshChannels is gone with the card it filled.
 *
 * It fetched /api/channels to show a count and the transport. With the
 * event stream card removed there was nowhere to put the answer, and a
 * function that fetches and then finds no element to write to is a
 * request made for nothing on every visit to this page.
 */
async function refreshModuleCard() {
  const box = document.getElementById('overview-modules');
  if (!box || !can('core.module.read')) return;
  try {
    const { modules } = await api('/api/modules');
    clear(box);
    if (!modules || !modules.length) { box.append(el('div', { class: 'dim', text: 'None installed.' })); return; }
    // Held rather than reached for: t.firstChild is the tbody today because it
    // was just built, and stops being so the moment anything is added above it.
    const body = el('tbody');
    const t = el('table', {}, body);
    for (const m of modules) {
      body.append(el('tr', {},
        el('td', { text: m.id }),
        el('td', { class: 'dim', text: m.version || '' }),
        el('td', { class: 'right' },
          /* A disabled module is off on purpose, not down (1.92.0). */
          moduleOn(m)
            ? el('span', { class: 'tag ' + (m.available ? 'ok' : 'bad'), text: m.available ? 'up' : 'down' })
            : el('span', { class: 'tag off', text: 'off' }))));
    }
    box.append(t);
  } catch { /* ignore */ }
}

/* --- modules ------------------------------------------------------------ */

/* Enabling and disabling what this device does (1.92.0).
 *
 * design/appliances.md, step 1: the module machinery, with the VPN as the
 * first module that can be switched off. The five that make this a router
 * are part of the base until step 3 turns them into a Router module, and
 * say so rather than offering a button that would be refused.
 *
 * The broker decides and says why when it will not: a base module, a
 * package that is not installed, a session that would be cut off by the
 * change it is asking for. This page shows that sentence where the button
 * was pressed -- never behind a drawer (HANDOVER's open list: drawer
 * actions report errors behind the drawer).
 */

/* setModule asks for a module to be enabled or disabled, then brings the
 * menu up to date. Returns the broker's answer; throws on a refusal, with
 * the broker's own sentence. */
/* A file sent as the raw body of a POST, with progress (1.94.0: shared by
 * the release upload and the module bundle upload). XMLHttpRequest rather
 * than fetch, because fetch cannot report upload progress. */
function uploadFile(url, file, onProgress) {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    xhr.open('POST', at(url, 'POST'));
    xhr.setRequestHeader('X-CSRF-Token', state.csrf || '');
    xhr.withCredentials = true;

    if (xhr.upload && onProgress) {
      xhr.upload.onprogress = (e) => {
        /* lengthComputable is false when the browser cannot know
         * the total -- a stream rather than a File. Reporting a
         * percentage of an unknown total would be inventing one. */
        onProgress(e.loaded, e.lengthComputable ? e.total : 0);
      };
      /* The bytes are gone and the broker is now unpacking and
       * checking 44 checksums, which has no progress to report.
       * Saying so beats a bar that sits at 100% looking stuck. */
      xhr.upload.onload = () => onProgress(file.size, file.size, true);
    }

    xhr.onload = () => {
      let data = {};
      try {
        data = xhr.responseText ? JSON.parse(xhr.responseText) : {};
      } catch {
        reject(new Error('the panel answered with something unreadable'));
        return;
      }
      if (xhr.status < 200 || xhr.status >= 300) {
        reject(new Error((data.error && data.error.message)
          || 'the upload failed'));
        return;
      }
      resolve(data);
    };
    xhr.onerror = () => reject(new Error(
      'the connection dropped before the upload finished'));
    xhr.onabort = () => reject(new Error('the upload was stopped'));
    xhr.send(file);
  });
}

async function setModule(id, enabled, extra = {}) {
  const got = await api('/api/modules/' + encodeURIComponent(id),
    { method: 'POST', body: { enabled, ...extra } });
  if (got && got.ok === false) throw new Error(got.problem || 'refused');
  await loadModules();
  return got || {};
}

/* What a disabled module's own address shows, with the control rather
 * than a sentence sending somebody to find it. */
function disabledNotice(mod) {
  const msg = el('div');
  const admin = can('panel.admin') && !mod.forced_off;
  const enable = admin ? busyButton('Enable ' + mod.name, async () => {
    clear(msg);
    try {
      await setModule(mod.id, true);
      go(state.view);
    } catch (err) {
      msg.append(el('div', { class: 'err', text: String(err.message || err) }));
    }
  }, { class: 'root', busy: 'Enabling…' }) : null;
  return el('div', {},
    el('div', { class: 'rows' },
      el('div', { class: 'row' },
        el('div', { class: 'grow' },
          el('div', { class: 'label', text: mod.name + ' is disabled on this device.' }),
          el('div', { class: 'value', text: mod.forced_off
            ? 'It’s switched off by modules_disabled in panel.conf.'
            : 'Its settings are saved. Enable it, and it starts again the way it was.' })),
        enable,
        el('span', { class: 'state idle', text: 'disabled' }))),
    msg);
}

function moduleFacts(m, all = []) {
  /* Nothing for being base: the section heading and the "always on"
   * pill already say it, and a third sentence on every row buried the one
   * row with something to say (the operator's screenshot, 1.92.1). */
  const facts = [];
  /* Router is one row (1.96.0, decision 13): what it includes, what it
   * needs, and -- on the Firewall's row -- who needs it. */
  const nameOf = (id) => ((all.find((x) => x.id === id) || {}).name || id);
  const parts = all.filter((x) => x.part_of === m.id).map((x) => x.name);
  if (parts.length) facts.push(['value', 'Includes ' + parts.join(' and ') + '.']);
  /* A hidden requirement is not named (1.112.0): it has no row to look
   * for. Its packages are this module's, below. */
  const hiddenOf = (id) => Boolean((all.find((x) => x.id === id) || {}).hidden);
  const shownReqs = (m.requires || []).filter((id) => !hiddenOf(id));
  if (shownReqs.length) {
    const names = shownReqs.map(nameOf).join(' and ');
    facts.push(['value', 'Needs the ' + names + '; switching it on switches that on too.']);
  }
  const neededBy = all.filter((x) => (x.requires || []).includes(m.id) && moduleOn(x));
  if (neededBy.length) {
    facts.push(['value', neededBy.map((x) => x.name).join(' and ')
      + ' needs it, so it stays on while ' + (neededBy.length === 1 ? 'that’s' : 'they’re') + ' on.']);
  }
  if (m.forced_off) {
    facts.push(['value warn', 'Switched off by modules_disabled in panel.conf. That setting wins over this page.']);
  }
  const pkgs = [...(m.packages || [])];
  for (const id of (m.requires || []).filter(hiddenOf)) {
    for (const p of (all.find((x) => x.id === id) || {}).packages || []) if (!pkgs.includes(p)) pkgs.push(p);
  }
  /* One line for them all (1.116.0): NAS has five, and a line each was
   * most of its row. */
  if (pkgs.length) {
    const missing = pkgs.filter((p) => (m.missing || []).includes(p));
    const list = (xs) => (xs.length > 1 ? xs.slice(0, -1).join(', ') + ' and ' + xs[xs.length - 1] : xs[0]);
    facts.push(['value', !missing.length ? 'Uses ' + list(pkgs) + ', installed.'
      : missing.length === pkgs.length ? 'Needs ' + list(pkgs) + (pkgs.length === 1 ? ', which isn’t' : ', which aren’t')
        + ' installed yet.'
        : 'Needs ' + list(pkgs) + '. ' + list(missing) + (missing.length === 1 ? ' isn’t' : ' aren’t') + ' installed yet.']);
  }
  /* What installing would download, from this machine's package lists:
   * the module's own packages, not what they depend on (1.94.0). */
  if ((m.missing || []).length && m.download_size) {
    facts.push(['value dim', 'About ' + bytes(m.download_size)
      + ' to download, plus anything it depends on that this machine lacks.']);
  }
  for (const p of m.provides || []) {
    facts.push(['value', 'Answers on ' + p.port + '/' + p.proto
      + (p.name ? ' (' + p.name + ')' : '') + '.']);
  }
  if (m.changed && m.by) {
    const ago = Math.max(0, Math.round((Date.now() - Date.parse(m.changed)) / 1000));
    facts.push(['value dim', (m.enabled === false ? 'Disabled' : 'Enabled')
      + ' by ' + m.by + ', ' + duration(ago) + ' ago.']);
  }
  return facts;
}

/* A module's state as a pill (1.116.0): green on, grey off, amber held
 * off by panel.conf, red on and not running. */
function modulePill(m) {
  if (m.forced_off) return el('span', { class: 'pill busy', text: 'off in panel.conf' });
  if (!moduleOn(m)) return el('span', { class: 'pill off', text: 'disabled' });
  if (!m.available) return el('span', { class: 'pill bad', text: 'not running' });
  return el('span', { class: 'pill on', text: m.base ? 'always on' : 'enabled' });
}

/* The form that switches Router on for a device that is not a router yet
 * (1.97.0, decisions 16-18): which port becomes the LAN, and, for a wired
 * one, its address. One implementation for the Modules page and the
 * profiles page (1.98.0), holding its own state; repaint() redraws
 * whatever it is in, and nodes() is what to draw.
 *
 * The port the broker suggests -- a cable in, nothing answering DHCP on it
 * -- is chosen to begin with (1.98.0, the operator's choice), and can be
 * changed. */
function routerLanForm({ name = 'Router', repaint, gone = () => false, onEnabled, onCancel }) {
  let got = null;
  let pick = null;
  let problem = '';
  const load = async () => {
    got = null;
    problem = '';
    let answer;
    try {
      answer = await api('/api/modules/router/lan-ports');
    } catch (err) {
      answer = { unavailable: String(err.message || err) };
    }
    if (gone()) return;
    got = answer || {};
    if (!pick) {
      const s = (got.ports || []).find((p) => p.iface === got.suggested);
      pick = s ? { iface: s.iface, kind: s.kind, addr: got.default_addr || '' }
        : { iface: '', addr: got.default_addr || '' };
    }
    repaint();
  };
  const nodes = () => {
    const out = [];
    const cancel = el('button', { class: 'btn quiet', text: 'Cancel', onclick: () => onCancel() });
    if (!got) {
      out.push(el('div', { class: 'value dim', text: 'Reading this machine\u2019s ports\u2026' }));
      out.push(el('div', { class: 'fwactions' }, cancel));
      return out;
    }
    if (got.unavailable) {
      out.push(el('div', { class: 'err', text: got.unavailable }));
      out.push(el('div', { class: 'fwactions' }, cancel));
      return out;
    }
    const ports = got.ports || [];
    out.push(el('div', { class: 'value', text: 'This machine isn’t a router yet. Which port should become your home network (the LAN), '
      + 'where the router hands out addresses?'
      + (got.wan ? ' ' + got.wan + ' has the internet, and stays on the internet side.' : '') }));
    if (!ports.length) {
      out.push(el('div', { class: 'value warn', text: 'This machine has no port that can be your home network.' }));
    }
    const radios = el('div', { class: 'fwactions' });
    /* A cable, or the panel's own Wi-Fi (1.145.0), is given the address
     * typed here; an access point somebody else set up keeps its own. */
    const addressed = (kind) => kind === 'wired' || kind === 'wifi';
    for (const p of ports) {
      const r = el('input', { type: 'radio', name: 'lanport', value: p.iface });
      r.checked = pick.iface === p.iface;
      r.onchange = () => {
        /* A wired port keeps what was typed for another wired port; coming
         * from an access point it starts from the offer again, not from
         * the access point's own address (review, 1.97.0). */
        const typed = addressed(pick.kind) && pick.addr ? pick.addr : got.default_addr;
        pick = { iface: p.iface, kind: p.kind, addr: addressed(p.kind) ? typed : p.addr };
        repaint();
      };
      const text = p.iface + (p.kind === 'wired' ? ', wired' : p.kind === 'wifi' ? ', this panel\u2019s Wi-Fi' : ', Wi-Fi access point')
        + (p.addr ? ' (now ' + p.addr + ')' : '')
        + (p.iface === got.suggested ? ' \u2014 suggested: a cable is plugged in, and nothing hands out addresses there yet' : '');
      radios.append(el('label', { class: 'check' }, r, el('span', { text })));
    }
    if (ports.length) out.push(radios);
    for (const n of got.notes || []) out.push(el('div', { class: 'value dim', text: n }));

    const chosen = ports.find((p) => p.iface === pick.iface);
    if (chosen && addressed(chosen.kind)) {
      const addr = el('input', { type: 'text', value: pick.addr, autocomplete: 'off', spellcheck: 'false',
        inputmode: 'decimal', 'aria-label': 'the LAN address', 'data-focus': 'lanaddr' });
      const net = el('span', { class: 'value dim', text: '/24 \u2014 the LAN is ' + lanNet(pick.addr) });
      addr.oninput = () => {
        pick.addr = addr.value.trim();
        net.textContent = '/24 \u2014 the LAN is ' + lanNet(pick.addr);
      };
      out.push(el('div', { class: 'fwactions' },
        el('span', { class: 'value', text: 'Its address:' }), addr, net));
    } else if (chosen) {
      out.push(el('div', { class: 'value', text: 'An access point keeps the address it has ('
        + chosen.addr + '). Whatever set it up stays in charge of it.' }));
    }
    if (chosen) {
      out.push(el('div', { class: 'value warn', text: 'Are you connected from '
        + (got.wan || 'the internet side') + '? Then panel and SSH stay reachable from there until '
        + 'you confirm, so you don’t get cut off. Afterwards, the Router row on the '
        + 'Modules page asks whether you want to keep it that way.' }));
    }
    if (problem) out.push(el('div', { class: 'value warn', text: problem }));
    /* Refused -- the port this session comes through, say -- the form
     * stays open with the reason under it, as chosen. */
    const enable = async () => {
      problem = '';
      try {
        await setModule('router', true, chosen && addressed(chosen.kind)
          ? { lan_iface: chosen.iface, lan_addr: pick.addr || '' }
          : { lan_iface: pick.iface });
        pick = null;
        onEnabled();
      } catch (err) {
        problem = String(err.message || err);
      }
      repaint();
    };
    const go = busyButton('Enable ' + name, enable, { class: 'root', busy: 'Enabling\u2026' });
    go.disabled = !chosen;
    out.push(el('div', { class: 'fwactions' }, go, cancel));
    return out;
  };
  return { load, nodes };
}

function lanNet(a) {
  const p = String(a || '').split('.');
  return p.length === 4 ? p.slice(0, 3).join('.') + '.0/24' : 'a /24';
}

/* THE PROFILES PAGE (1.98.0; design/appliances.md, decisions 6, 7 and 19):
 * what this machine is for. Shown once after the first sign-in of a fresh
 * install, to an administrator, until Router or "decide later" is chosen;
 * the Modules page links to it. Only what exists is offered: Router, and
 * deciding later. */
let profileOffered = false;

/* offerProfiles sends an administrator to the page once per load of the
 * panel while the question is unanswered (Home calls it). */
export async function offerProfiles(again = false) {
  if ((profileOffered && !again) || !can('panel.admin')) return;
  profileOffered = true;
  const from = state.view;
  let got;
  try {
    got = await api('/api/profiles');
  } catch {
    return;
  }
  // Not if somebody has gone elsewhere meanwhile.
  if (got && got.pending && state.view === from) location.hash = '#profiles';
}

export async function profilesView(main) {
  profileOffered = true;
  main.append(el('div', { class: 'hnhead oldhead' },
    el('h2', { text: 'What is this machine for?' }), helpButton('profiles'),
    el('p', { class: 'lede', text: 'Choose what it does. You can change all of this later on the '
      + 'Modules page, one module at a time.' })));
  const body = el('div', { class: 'rows' });
  main.append(body);
  let disposed = false;
  state.cleanup = () => { disposed = true; };
  await modulesReady();
  if (disposed) return;
  const router = (state.modules || []).find((m) => m.id === 'router');
  let form = null;
  let msg = null;
  let laterProblem = '';
  const choiceProblem = new Map();
  const paint = () => {
    clear(body);
    if (router) {
      const detail = el('div', { class: 'detail' });
      let control = null;
      if (moduleOn((state.modules || []).find((m) => m.id === 'router'))) {
        detail.append(el('div', { class: 'value', text: msg || 'Router is on.' }));
      } else if (form) {
        detail.append(...form.nodes());
      } else if (can('panel.admin')) {
        control = el('button', { class: 'btn root', text: 'Make this a router', onclick: () => {
          form = routerLanForm({
            repaint: paint,
            gone: () => disposed,
            onEnabled: () => {
              form = null;
              msg = 'Router is on, and waiting for you to confirm it. The band at the top of the page counts down. '
                + 'Once you keep it, Home shows the network behind this machine.';
            },
            onCancel: () => { form = null; paint(); },
          });
          form.load();
          paint();
        } });
      }
      body.append(el('div', { class: 'row wrapped' },
        el('div', { class: 'grow' },
          el('div', { class: 'label', text: 'Router' }),
          el('div', { class: 'value', text: 'Share this machine\u2019s internet with a network on another port. '
            + 'It hands out addresses and names there (DHCP and DNS), with '
            + 'a firewall in between.' })),
        control, detail));
    }
    /* NAS and Apps (1.121.0): a machine for files and films is chosen here
     * too -- either on answers the page, as Router does. One that needs
     * packages installs them in the Modules page's job, and the page that
     * shows it opens. */
    for (const [id, label, what] of [
      ['nas', 'NAS', 'Keep files on disks plugged in here, and share them with your computers and phones. '
        + 'Use two disks as a mirror if you like.'],
      ['apps', 'Self-hosted', 'Run apps from panel\u2019s catalogue here. Jellyfin for your films, series and music, '
        + 'Syncthing to keep folders in sync, and more.']]) {
      const m = (state.modules || []).find((x) => x.id === id);
      if (!m) continue;
      const detail = el('div', { class: 'detail' });
      let control = null;
      if (moduleOn(m)) {
        detail.append(el('div', { class: 'value', text: label + ' is on: its page is in the menu.' }));
      } else if (can('panel.admin') && !m.forced_off) {
        const missing = m.missing || [];
        control = busyButton(missing.length ? 'Install and switch on' : 'Switch on', async () => {
          choiceProblem.delete(id);
          try {
            if (missing.length) {
              const got = await api('/api/modules/' + encodeURIComponent(id) + '/install',
                { method: 'POST', body: { source: 'internet' } });
              if (got && got.ok === false) throw new Error(got.problem || 'refused');
              location.hash = '#modules';
              return;
            }
            await setModule(id, true);
          } catch (err) {
            choiceProblem.set(id, String(err.message || err));
          }
          paint();
        }, { class: missing.length ? 'root' : '', busy: missing.length ? 'Starting\u2026' : 'Switching on\u2026' });
        if (missing.length) {
          detail.append(el('div', { class: 'value dim', text: 'It needs ' + missing.join(', ')
            + ', downloaded from the internet. You can follow the install on the Modules page.' }));
        }
      }
      if (choiceProblem.has(id)) detail.append(el('div', { class: 'value warn', text: choiceProblem.get(id) }));
      body.append(el('div', { class: 'row wrapped' },
        el('div', { class: 'grow' }, el('div', { class: 'label', text: label }), el('div', { class: 'value', text: what })),
        control, detail));
    }
    const later = can('panel.admin') ? busyButton('Decide later', async () => {
      try {
        const got = await api('/api/profiles', { method: 'POST', body: { choice: 'later' } });
        if (got && got.ok === false) throw new Error(got.problem || 'refused');
        location.hash = '#home';
      } catch (err) {
        // Said under this row (review, 1.98.0): it was lost in Router's.
        laterProblem = String(err.message || err);
        paint();
      }
    }, { busy: 'Saving\u2026' }) : null;
    body.append(el('div', { class: 'row wrapped' },
      el('div', { class: 'grow' },
        el('div', { class: 'label', text: 'Decide later' }),
        el('div', { class: 'value', text: 'Nothing more for now. It stays a device on your network, with the '
          + 'automatic firewall. You’ll find all of this on the Modules page too.' })),
      later,
      laterProblem ? el('div', { class: 'detail' }, el('div', { class: 'value warn', text: laterProblem })) : null));
  };
  paint();
}

/* --- Panels (1.101.0; design/appliances.md, decisions 32-35, 44-47) -----
 *
 * The other panels: those paired with this one, with their status lines,
 * and those heard on the network and not paired. Pairing is a code shown on
 * one panel and typed on the other; it is both ways, and either side can
 * revoke it.
 *
 * Live, as Home is: the page opens its own stream (core.fleet) and asks for
 * the list again when something on it changes -- a panel heard, paired,
 * revoked, or answering with new facts. The paired panels are asked for
 * their facts only while the page is open, and what they last said is kept
 * and dated.
 */
export async function panelsView(main) {
  const may = can('core.fleet.pair');
  main.append(el('div', { class: 'hnhead oldhead' },
    el('h2', { text: 'Other panels' }), helpButton('panels'),
    el('p', { class: 'lede', text: 'The other panels on this network. Once you pair a panel with this one, '
      + 'they can see each other’s status, version and modules. So can the panels paired with '
      + 'them. To pair, show a code on one panel and type it on the other.' })));
  /* How each is, as cards (1.202.0, decision 412): Fleet's page, at the
   * top here once there is another panel. */
  const fleetBox = el('section', { class: 'panelsfleet', hidden: true });
  main.append(fleetBox);
  const selfBox = el('div', { class: 'rows' });
  const pairedHead = el('h3', { class: 'section', text: 'Paired' });
  const pairedBox = el('div', { class: 'rows' });
  /* Seen through another (1.177.0; decisions 334-336): a panel paired with
   * one paired here, and so on down the chain. */
  const seenHead = el('h3', { class: 'section', text: 'Seen through another panel' });
  const seenBox = el('div', { class: 'rows' });
  const foundHead = el('h3', { class: 'section', text: 'On this network, not paired' });
  const foundBox = el('div', { class: 'rows' });
  /* Requests (1.180.0; decisions 352-358): every one, asked of this panel
   * or by it -- those put away on the Fleet page too. */
  const reqHead = el('h3', { class: 'section', text: 'Requests', hidden: true });
  const reqBox = el('div', { class: 'fleetreqlist' });
  /* Phones (1.130.0; design/appliances.md, decisions 169-174): paired by
   * signing in with the app, each with a token of its own. */
  const phonesHead = el('h3', { class: 'section', text: 'Phones' });
  const phonesBox = el('div', { class: 'rows' });
  main.append(selfBox, pairedHead, pairedBox, reqHead, reqBox, seenHead, seenBox, foundHead, foundBox, phonesHead, phonesBox);

  let data = null;
  let problem = '';
  let readProblem = ''; // /api/fleet could not be read
  let shownCode = null; // { code, expires } as made here
  let countdown = null; // the code's time left, ticked on its own
  let copyNote = '';    // "Copied", for a moment after a click
  let pairing = null;   // the found panel being paired: { fingerprint, code, error }
  let confirming = '';  // the paired panel whose revoke waits for a second press
  /* Sharing accounts with a paired panel (1.113.0, decisions 81-82):
   * { fingerprint, step: 'code'|'choose'|'stop', code, plan, keep, error }. */
  let sharing = null;
  let phones = null;          // GET /api/phones, or null before it answers
  let reqs = null;            // GET /api/fleet/requests (1.180.0)
  let askingOf = '';          // the router whose row asks for a fixed address
  let askingShareOf = '';     // the NAS whose row asks for a share (1.182.0)
  let askingBackupsOf = '';   // the NAS whose row asks to keep the backups (1.183.0)
  let phoneProblem = '';      // the list could not be read, or a revoke failed
  let revokingPhone = 0;      // the phone whose revoke waits for a second press
  let es = null;
  let disposed = false;
  let timer = null;

  const closeStream = () => { if (es) { es.close(); es = null; } };
  state.cleanup = () => {
    disposed = true;
    closeStream();
    if (timer) clearInterval(timer);
    if (onVisible && typeof document !== 'undefined' && document.removeEventListener) {
      document.removeEventListener('visibilitychange', onVisible);
    }
  };

  const codeLeft = () => {
    const left = Math.max(0, Math.round((new Date(shownCode.expires) - new Date()) / 1000));
    return Math.floor(left / 60) + ':' + String(left % 60).padStart(2, '0');
  };

  const when = (at) => {
    if (!at) return 'never';
    return shortTime(at);
  };

  const paintSelf = () => {
    clear(selfBox);
    // Nothing read: what went wrong, rather than an empty page that
    // reads as "no panels".
    if (!data) {
      if (readProblem) selfBox.append(el('div', { class: 'row' }, el('div', { class: 'grow' },
        el('div', { class: 'value warn', text: readProblem }))));
      return;
    }
    const me = data.self;
    let control = null;
    const detail = el('div', { class: 'detail' });
    countdown = null;
    if (shownCode && new Date(shownCode.expires) > new Date()) {
      /* Click to copy (1.111.0). The code is read on one panel and typed
       * on the other, often in two tabs of one browser: a click puts it on
       * the clipboard, as shown, dashes and all -- the other side takes it
       * with or without them. user-select: all makes a click select the
       * whole code too, for a browser that refuses the clipboard. */
      const code = shownCode.code;
      const said = el('span', { class: 'copied', 'aria-live': 'polite', text: copyNote });
      const copy = async () => {
        const ok = await copyText(code);
        copyNote = ok ? 'Copied' : 'Your browser wouldn’t copy it. Select it and copy it yourself';
        said.textContent = copyNote;
        const note = copyNote;
        setTimeout(() => { if (copyNote === note) { copyNote = ''; said.textContent = ''; } }, 2500);
      };
      const shown = el('div', { class: 'paircode copyable', role: 'button', tabindex: '0',
        title: 'Click to copy', 'aria-label': 'The pairing code ' + code + '; press to copy it',
        text: code, onclick: copy });
      shown.addEventListener('keydown', (e) => {
        if (e.key === 'Enter' || e.key === ' ') { e.preventDefault && e.preventDefault(); copy(); }
      });
      countdown = el('span', { text: codeLeft() });
      detail.append(
        el('div', { class: 'paircodeline' }, shown, said),
        el('div', { class: 'value' },
          el('span', { text: shownCode.for
            /* A code to share accounts with one panel (1.113.0). */
            ? 'Type it on ' + shownCode.for + '\u2019s Panels page, under Share accounts next to '
              + me.name + '. It only shares accounts with ' + shownCode.for + '. It works for '
            : 'Type it on the other panel\u2019s Panels page, next to '
              + me.name + ' (' + me.short + '). It works for ' }),
          countdown, el('span', { text: ' more, and only once.' })));
      control = busyButton('Close the code', async () => {
        try { await api('/api/fleet/code', { method: 'DELETE' }); } catch { /* it runs out anyway */ }
        shownCode = null;
        paintSelf();
      }, { class: 'quiet' });
    } else if (may) {
      control = busyButton('Show a pairing code', async () => {
        try {
          shownCode = await api('/api/fleet/code', { method: 'POST' });
          problem = '';
        } catch (err) {
          problem = 'No code: ' + (err.message || err);
        }
        paintSelf();
      });
      if (data.code && data.code.waiting) {
        detail.append(el('div', { class: 'value dim', text: 'A code made somewhere else is still valid until '
          + shortTime(data.code.expires) + '. Showing a new one cancels it.' }));
      }
    }
    if (problem) detail.append(el('div', { class: 'value warn', text: problem }));
    selfBox.append(el('div', { class: 'row wrapped' },
      el('div', { class: 'grow' },
        el('div', { class: 'label', text: 'This panel: ' + me.name }),
        el('div', { class: 'value', text: 'Key ' + me.short + ' \u00b7 version ' + me.version }),
        /* The web certificate (1.130.1; decision 173): what the app shows
         * the first time it meets this panel, to be compared by eye. The
         * whole fingerprint is the title, and what the app shows under
         * More. */
        me.certificate ? el('div', { class: 'value dim', title: 'SHA-256 ' + me.certificate.sha256,
          text: 'Certificate ' + me.certificate.short + ' \u00b7 a phone shows the same when it first '
            + 'connects' }) : null),
      control, detail.childElementCount ? detail : null));
  };

  /* The box a code is typed into: capitals and dashes as it is typed or
   * pasted (1.111.0). For pairing, and for sharing accounts (1.113.0). */
  const codeBox = (label, value, onValue) => {
    const input = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false',
      autocapitalize: 'characters', placeholder: 'K7QM-2XWD-9F', 'aria-label': label, value: value || '' });
    input.addEventListener && input.addEventListener('input', (e) => {
      const at = typeof input.selectionStart === 'number' ? input.selectionStart : input.value.length;
      const inserting = !e || !e.inputType || e.inputType.startsWith('insert');
      const typed = codeAsTyped(input.value, at, inserting);
      if (typed.value !== input.value) {
        input.value = typed.value;
        if (input.setSelectionRange) input.setSelectionRange(typed.caret, typed.caret);
      }
      onValue(input.value);
    });
    return input;
  };

  /* What the page shows of an account to choose by (never a secret). */
  const accountLine = (x) => {
    if (!x) return '';
    // Deleted on one panel and there on the other (review, 1.113.0).
    if (x.deleted) return 'deleted' + (x.updated ? ' ' + shortTime(x.updated) : '');
    const bits = [x.display_name || 'no display name', (x.roles || []).join(', ') || 'no roles'];
    if (x.two_factor) bits.push('two-factor on');
    if (x.disabled) bits.push('disabled');
    if (typeof x.ssh_keys === 'number') bits.push(x.ssh_keys + ' SSH key' + (x.ssh_keys === 1 ? '' : 's'));
    if (x.updated) bits.push('changed ' + shortTime(x.updated));
    if (x.grants) return (x.description ? x.description + ' · ' : '') + x.grants.join(', ');
    return bits.join(' · ');
  };

  /* Sharing accounts with p, as far as it has got (decisions 81-82). */
  const shareFlow = (p, detail) => {
    const s = sharing;
    if (s.step === 'stop') {
      detail.append(el('div', { class: 'value', text: 'Stop sharing accounts with ' + p.name + '? The accounts '
          + 'stay on both panels, but they stop following each other\u2019s changes.' }),
        el('div', { class: 'homeeditrow' },
          busyButton('Stop sharing', async () => {
            try {
              await api('/api/fleet/peers/' + encodeURIComponent(p.fingerprint) + '/share', { method: 'DELETE' });
              sharing = null;
            } catch (err) {
              s.error = String(err.message || err);
            }
            await load();
            if (!disposed) paintPaired();
          }, { class: 'danger', busy: 'Stopping\u2026' }),
          el('button', { class: 'btn quiet', type: 'button', text: 'Keep sharing',
            onclick: () => { sharing = null; paintPaired(); } })));
    } else if (s.step === 'code') {
      const input = codeBox('The code ' + p.name + ' shows', s.code, (v) => { s.code = v; });
      detail.append(el('div', { class: 'value', text: 'On ' + p.name + '\u2019s Panels page, choose Show a code '
          + 'to share accounts next to ' + (data && data.self ? data.self.name : 'this panel') + ', and type it here. '
          + 'The two panels then have one list of accounts. Change an account on either one, and it changes on both. '
          + 'Any panel that shares accounts with either of them gets the same list too.' }),
        el('div', { class: 'homeeditrow' }, input,
          busyButton('Next', async () => {
            s.code = input.value;
            s.error = '';
            try {
              s.plan = await api('/api/fleet/peers/' + encodeURIComponent(p.fingerprint) + '/share/preview',
                { method: 'POST', body: { code: s.code } });
              s.step = 'choose';
              s.keep = {};
            } catch (err) {
              s.error = String(err.message || err);
            }
            if (!disposed) paintPaired();
          }, { busy: 'Asking\u2026' }),
          el('button', { class: 'btn quiet', type: 'button', text: 'Cancel',
            onclick: () => { sharing = null; paintPaired(); } })));
    } else if (s.step === 'choose') {
      const plan = s.plan || {};
      const clashes = plan.clashes || [];
      const names = (v) => (v || []).join(', ');
      if ((plan.to_there || []).length) {
        detail.append(el('div', { class: 'value', text: 'Copied to ' + p.name + ': ' + names(plan.to_there) }));
      }
      if ((plan.to_here || []).length) {
        detail.append(el('div', { class: 'value', text: 'Copied here: ' + names(plan.to_here) }));
      }
      if (!clashes.length) {
        detail.append(el('div', { class: 'value dim', text: 'Both panels have the same accounts. Nothing to choose.' }));
      } else {
        detail.append(el('div', { class: 'value', text: clashes.length === 1
          ? 'One account is on both panels, but different. Which version should both keep?'
          : clashes.length + ' accounts are on both panels, but different. For each one, which version should both keep?' }));
      }
      for (const c of clashes) {
        const key = c.kind + '/' + c.name;
        const choice = (which, label, x) => {
          const r = el('input', { type: 'radio', name: 'keep-' + key, value: which,
            'aria-label': label + ' ' + c.name });
          r.checked = s.keep[key] === which;
          r.onchange = () => { s.keep[key] = which; paintPaired(); };
          return el('label', { class: 'check' }, r,
            el('span', { text: label + ': ' + accountLine(x) }));
        };
        detail.append(el('div', { class: 'shareclash' },
          el('div', { class: 'label', text: (c.kind === 'role' ? 'The role ' : '') + c.name }),
          choice('here', 'This panel\u2019s', c.here),
          choice('there', p.name + '\u2019s', c.there)));
      }
      const all = clashes.every((c) => s.keep[c.kind + '/' + c.name]);
      const go = busyButton('Share accounts', async () => {
        s.error = '';
        try {
          const got = await api('/api/fleet/peers/' + encodeURIComponent(p.fingerprint) + '/share',
            { method: 'POST', body: { code: s.code, keep: s.keep } });
          if (got && got.ok === false) {
            s.error = got.problem || 'Not shared.';
            if (got.plan) s.plan = got.plan;
          } else {
            sharing = null;
            // Shared, with a choice that could not be made here: said.
            if (got && (got.problems || []).length) problem = 'Accounts are shared, but: ' + got.problems.join('; ');
          }
        } catch (err) {
          s.error = String(err.message || err);
        }
        await load();
        if (!disposed) paintPaired();
      }, { class: 'root', busy: 'Sharing\u2026' });
      go.disabled = !all;
      detail.append(el('div', { class: 'homeeditrow' }, go,
        el('button', { class: 'btn quiet', type: 'button', text: 'Cancel',
          onclick: () => { sharing = null; paintPaired(); } })));
    }
    if (s.error) detail.append(el('div', { class: 'value warn', text: s.error }));
  };

  const statusTag = (p) => {
    if (!p.online) return el('span', { class: 'tag', text: p.last_seen ? 'not answering' : 'not heard from yet' });
    if (!p.status) return null;
    if (p.status.level === 'bad') return el('span', { class: 'tag bad', text: p.status.title });
    if (p.status.level === 'good') return el('span', { class: 'tag ok', text: p.status.title });
    return el('span', { class: 'tag', text: p.status.title });
  };

  const paintPaired = () => {
    clear(pairedBox);
    pairedHead.hidden = !data;
    if (!data) return;
    const rows = data.paired || [];
    if (!rows.length) {
      pairedBox.append(el('div', { class: 'row' }, el('div', { class: 'grow' },
        el('div', { class: 'value', text: 'None yet. Pair with a panel listed below, or show a code here '
          + 'and type it on the other one.' }))));
      return;
    }
    for (const p of rows) {
      const bits = [peerWhere(p.address), p.version ? 'version ' + p.version : '',
        (p.modules || []).map((m) => m.name || m.id).join(', ')].filter(Boolean);
      const seen = p.online ? 'answering now' : 'last answered ' + when(p.last_seen);
      const detail = el('div', { class: 'detail' });
      if (p.status && p.status.problems && p.status.problems.length) {
        detail.append(el('div', { class: 'value warn', text: p.status.problems.join(' \u00b7 ') }));
      }
      /* Accounts (1.113.0): shared or not, and how the last exchange went. */
      const acc = p.accounts || {};
      if (p.share === 'accounts') {
        if (acc.problem) detail.append(el('div', { class: 'value warn', text: acc.problem }));
        else if (acc.last_ok) detail.append(el('div', { class: 'value dim', text: 'Accounts in sync, last checked '
          + shortTime(acc.last_ok) }));
        for (const r of acc.refused || []) {
          detail.append(el('div', { class: 'value warn', text: 'A change to ' + r.name + ' from ' + p.name
            + ' wasn’t applied here: ' + r.what + '.' }));
        }
      }
      let control = null;
      if (may && sharing && sharing.fingerprint === p.fingerprint) {
        shareFlow(p, detail);
      } else if (may && confirming === p.fingerprint) {
        detail.append(el('div', { class: 'value', text: 'Revoke the pairing with ' + p.name + '? The two panels '
          + 'won’t see each other any more. If ' + p.name + ' can be reached, panel tells it.' }),
        el('div', { class: 'homeeditrow' },
          busyButton('Revoke', async () => {
            try {
              await api('/api/fleet/peers/' + encodeURIComponent(p.fingerprint), { method: 'DELETE' });
              confirming = '';
              problem = '';
            } catch (err) {
              problem = 'Not revoked: ' + (err.message || err);
            }
            await load();
          }, { class: 'danger' }),
          el('button', { class: 'btn quiet', type: 'button', text: 'Keep it',
            onclick: () => { confirming = ''; paintPaired(); } })));
      } else if (may) {
        control = el('button', { class: 'btn quiet', type: 'button', text: 'Revoke\u2026',
          'aria-label': 'Revoke the pairing with ' + p.name,
          onclick: () => { confirming = p.fingerprint; paintPaired(); } });
        if (p.share === 'accounts') {
          detail.append(el('div', { class: 'fwactions' }, el('button', { class: 'btn quiet', type: 'button',
            text: 'Stop sharing accounts\u2026', 'aria-label': 'Stop sharing accounts with ' + p.name,
            onclick: () => { sharing = { fingerprint: p.fingerprint, step: 'stop' }; paintPaired(); } })));
        } else if (p.can_share) {
          /* Either side can begin: type the code the other shows, or show
           * one for it to type (1.113.0). */
          detail.append(el('div', { class: 'fwactions' }, el('button', { class: 'btn', type: 'button',
            text: 'Share accounts\u2026', 'aria-label': 'Share accounts with ' + p.name,
            onclick: () => { sharing = { fingerprint: p.fingerprint, step: 'code', keep: {} }; paintPaired(); } }),
          busyButton('Show a code to share accounts', async () => {
            try {
              shownCode = await api('/api/fleet/code', { method: 'POST', body: { share_with: p.fingerprint } });
              problem = '';
            } catch (err) {
              problem = 'No code: ' + (err.message || err);
            }
            paintSelf();
          }, { class: 'quiet' })));
        } else if (p.version) {
          detail.append(el('div', { class: 'value dim', text: 'To share accounts, ' + p.name + ' needs version 1.113 or later.' }));
        }
        /* A router: a fixed address and a name can be asked of it
         * (1.180.0, decision 352). */
        // A NAS: to keep this panel's backups (1.183.0, decision 366).
        if (isNAS(p) && reqs && !peer.fp && can('core.fleet.pair') && can('panel.admin')) {
          if (askingBackupsOf === p.fingerprint) {
            askBackups(detail, p, reqs.out, async () => { askingBackupsOf = ''; await load(); },
              () => { askingBackupsOf = ''; paintPaired(); });
          } else {
            detail.append(el('div', { class: 'fwactions' }, el('button', { class: 'btn quiet', type: 'button',
              text: 'Ask to keep backups\u2026', 'aria-label': 'Ask ' + p.name + ' to keep this panel\u2019s backups',
              onclick: () => { askingBackupsOf = p.fingerprint; paintPaired(); } })));
          }
        }
        // A NAS: a share can be asked of it (1.182.0, decision 362).
        if (sharesAskable(p) && reqs && !peer.fp) {
          if (askingShareOf === p.fingerprint) {
            askShare(detail, p, reqs.out, async () => { askingShareOf = ''; await load(); },
              () => { askingShareOf = ''; paintPaired(); });
          } else {
            detail.append(el('div', { class: 'fwactions' }, el('button', { class: 'btn quiet', type: 'button',
              text: 'Ask for a share\u2026', 'aria-label': 'Ask ' + p.name + ' for a share',
              onclick: () => { askingShareOf = p.fingerprint; paintPaired(); } })));
          }
        }
        if (askable(p) && reqs && !peer.fp) {
          if (askingOf === p.fingerprint) {
            askAddress(detail, p, data.self.name, reqs.out, async () => { askingOf = ''; await load(); },
              () => { askingOf = ''; paintPaired(); });
          } else {
            detail.append(el('div', { class: 'fwactions' }, el('button', { class: 'btn quiet', type: 'button',
              text: 'Ask for a fixed address\u2026', 'aria-label': 'Ask ' + p.name + ' for a fixed address',
              onclick: () => { askingOf = p.fingerprint; paintPaired(); } })));
          }
        }
      }
      pairedBox.append(el('div', { class: 'row wrapped' },
        el('div', { class: 'grow' },
          el('div', { class: 'label' }, el('span', { text: p.name + ' ' }), statusTag(p),
            p.share === 'accounts' ? el('span', { class: 'tag', text: 'shares accounts' }) : null),
          el('div', { class: 'value', text: bits.join(' \u00b7 ') }),
          el('div', { class: 'value dim', text: 'Key ' + p.short + ' \u00b7 ' + seen })),
        control, detail.childElementCount ? detail : null));
    }
  };

  /* The code typed to pair with f at address, into detail; repaint is the
   * list it is in. */
  const pairForm = (f, address, detail, repaint) => {
    const input = codeBox('The code ' + f.name + ' shows', pairing.code, (v) => { pairing.code = v; });
    detail.append(
      el('div', { class: 'value', text: 'On ' + f.name + '\u2019s Panels page, choose Show a pairing '
        + 'code (or run panelctl pair code on it), and type the code here.' }),
      el('div', { class: 'homeeditrow' }, input,
        busyButton('Pair', async () => {
          pairing.code = input.value;
          try {
            await api('/api/fleet/pair', { method: 'POST',
              body: { address, fingerprint: f.fingerprint, code: input.value } });
            pairing = null;
          } catch (err) {
            pairing.error = String(err.message || err);
          }
          await load();
          /* A refusal said, where it was typed (1.110.1). paint() leaves
           * this list alone while a code is being typed -- so the error
           * was set and never drawn, and a failed Pair did "nothing". */
          if (pairing && !disposed) repaint();
        }, { busy: 'Pairing\u2026' }),
        el('button', { class: 'btn quiet', type: 'button', text: 'Cancel',
          onclick: () => { pairing = null; repaint(); } })));
    if (pairing.error) detail.append(el('div', { class: 'value warn', text: pairing.error }));
  };

  /* Seen through another (decisions 334-336): seeing, and nothing more --
   * no revoking (it ends with the chain), no accounts. One on this network
   * or the relay can be paired with directly, to share accounts with it. */
  const paintSeen = () => {
    clear(seenBox);
    const rows = (data && data.seen) || [];
    seenHead.hidden = !rows.length;
    for (const p of rows) {
      const bits = [p.version ? 'version ' + p.version : '', (p.modules || []).map((m) => m.name || m.id).join(', ')].filter(Boolean);
      const through = 'Through ' + p.via + (p.hops > 2 ? ', ' + p.hops + ' panels away' : '');
      const seen = p.online ? 'answering now' : p.last_seen ? 'last answered ' + when(p.last_seen) : 'not heard from yet';
      const detail = el('div', { class: 'detail' });
      if (p.status && p.status.problems && p.status.problems.length) {
        detail.append(el('div', { class: 'value warn', text: p.status.problems.join(' \u00b7 ') }));
      }
      let control = null;
      if (may && p.pair_address && pairing && pairing.fingerprint === p.fingerprint) {
        pairForm(p, p.pair_address, detail, paintSeen);
      } else if (may && p.pair_address) {
        control = el('button', { class: 'btn quiet', type: 'button', text: 'Pair directly\u2026',
          'aria-label': 'Pair with ' + p.name + ' directly', onclick: () => { pairing = { fingerprint: p.fingerprint }; paintSeen(); } });
      }
      seenBox.append(el('div', { class: 'row wrapped' },
        el('div', { class: 'grow' },
          el('div', { class: 'label' }, el('span', { text: p.name + ' ' }), statusTag(p)),
          bits.length ? el('div', { class: 'value', text: bits.join(' \u00b7 ') }) : null,
          el('div', { class: 'value dim', text: through + ' \u00b7 key ' + p.short + ' \u00b7 ' + seen })),
        control, detail.childElementCount ? detail : null));
    }
  };

  const paintFound = () => {
    clear(foundBox);
    foundHead.hidden = !data;
    if (!data) return;
    const rows = data.found || [];
    if (!rows.length) {
      foundBox.append(el('div', { class: 'row' },
        el('div', { class: 'grow' }, el('div', { class: 'value', text: 'No other panel has answered '
          + 'on this network yet. A panel that’s switched on and on the same network answers within a few '
          + 'seconds.' })),
        busyButton('Ask again', async () => {
          try { await api('/api/fleet/look', { method: 'POST' }); } catch { /* said by the list */ }
        }, { class: 'quiet' })));
      return;
    }
    for (const f of rows) {
      const relayed = String(f.address || '').startsWith('relay:');
      const bits = [peerWhere(f.address), f.version ? 'version ' + f.version : '', f.interface && !relayed ? 'on ' + f.interface : '']
        .filter(Boolean);
      const detail = el('div', { class: 'detail' });
      let control = null;
      if (may && pairing && pairing.fingerprint === f.fingerprint) {
        pairForm(f, f.address, detail, paintFound);
      } else if (may) {
        control = el('button', { class: 'btn', type: 'button', text: 'Pair\u2026',
          'aria-label': 'Pair with ' + f.name, onclick: () => { pairing = { fingerprint: f.fingerprint }; paintFound(); } });
      }
      foundBox.append(el('div', { class: 'row wrapped' },
        el('div', { class: 'grow' },
          el('div', { class: 'label', text: f.name }),
          el('div', { class: 'value', text: bits.join(' \u00b7 ') }),
          el('div', { class: 'value dim', text: 'Key ' + f.short + ' \u00b7 as it announces itself; '
            + 'pairing proves it' })),
        control, detail.childElementCount ? detail : null));
    }
  };

  /* Phones: every account's, as the Panels page is somebody's who may
   * see the fleet. Revoked by an administrator, or by the account whose
   * phone it is -- with a second press, as a paired panel is. */
  const paintPhones = () => {
    clear(phonesBox);
    phonesHead.hidden = !phones && !phoneProblem;
    if (phoneProblem) phonesBox.append(el('div', { class: 'row' }, el('div', { class: 'grow' },
      el('div', { class: 'value warn', text: phoneProblem }))));
    if (!phones) return;
    if (!phones.length) {
      phonesBox.append(el('div', { class: 'row' }, el('div', { class: 'grow' },
        el('div', { class: 'value', text: 'No phone is paired. Sign in with the panel app on a phone '
          + 'to pair it, and it shows up here.' }))));
      return;
    }
    const me = state.user ? state.user.username : '';
    for (const ph of phones) {
      const detail = el('div', { class: 'detail' });
      let control = null;
      const mayRevoke = may || ph.username === me;
      if (mayRevoke && revokingPhone === ph.id) {
        detail.append(el('div', { class: 'value', text: 'Revoke ' + ph.name + '? It’s signed out right away. '
          + 'Signing in with the app again pairs it again.' }),
        el('div', { class: 'homeeditrow' },
          busyButton('Revoke', async () => {
            try {
              await api('/api/phones/' + ph.id, { method: 'DELETE' });
              revokingPhone = 0;
              phoneProblem = '';
            } catch (err) {
              phoneProblem = 'Not revoked: ' + (err.message || err);
            }
            await load();
          }, { class: 'danger' }),
          el('button', { class: 'btn quiet', type: 'button', text: 'Keep it',
            onclick: () => { revokingPhone = 0; phoneProblem = ''; paintPhones(); } })));
      } else if (mayRevoke) {
        control = el('button', { class: 'btn quiet', type: 'button', text: 'Revoke\u2026',
          'aria-label': 'Revoke ' + ph.name, onclick: () => { revokingPhone = ph.id; paintPhones(); } });
      }
      const seen = 'last seen ' + shortTime(ph.last_seen) + (ph.last_addr ? ' from ' + ph.last_addr : '');
      phonesBox.append(el('div', { class: 'row wrapped' },
        el('div', { class: 'grow' },
          el('div', { class: 'label', text: ph.name }),
          el('div', { class: 'value', text: ph.username + ' \u00b7 paired ' + shortTime(ph.created_at) }),
          el('div', { class: 'value dim', text: seen })),
        control, detail.childElementCount ? detail : null));
    }
  };

  /* The found list is left as it is while a code is being typed into it:
   * redrawn, the box would lose the cursor every time a panel answers. */
  /* Likewise the paired list while accounts are being shared: a code
   * being typed, or choices being made (1.113.0). */
  const paintRequests = () => {
    reqHead.hidden = !requestRows(reqBox, reqs, { reload: load });
  };
  const paint = () => { paintSelf(); if (!sharing && !askingOf && !askingShareOf && !askingBackupsOf) paintPaired(); paintRequests(); if (!pairing) { paintSeen(); paintFound(); } paintPhones(); };

  let loading = false;
  let again = false;
  const load = async () => {
    if (loading) { again = true; return; }
    loading = true;
    do {
      again = false;
      try {
        const got = await api('/api/fleet');
        if (disposed) return;
        data = got;
        noteFleet(got); // the menu's Fleet, as the pairings change
        readProblem = '';
        /* The code shown here is gone once it is used, or ended by a new
         * one made elsewhere: not left on the page counting down. */
        if (shownCode && !(data.code && data.code.waiting && sameSecond(data.code.expires, shownCode.expires))) {
          shownCode = null;
        }
      } catch (err) {
        if (disposed) return;
        readProblem = 'panel couldn’t read the panels: ' + (err.message || err);
      }
      // The requests (1.180.0): the page works without them.
      try { reqs = await api('/api/fleet/requests'); } catch { reqs = null; }
      if (disposed) return;
      /* The phones, beside (1.130.0): their own request, so a panel with
       * no fleet identity still lists them. A change to them is said on
       * core.fleet, which this page follows. */
      try {
        const got = await api('/api/phones');
        if (disposed) return;
        phones = got.phones || [];
        if (!phoneProblem.startsWith('Not revoked')) phoneProblem = '';
      } catch (err) {
        if (disposed) return;
        phoneProblem = 'The phones couldn’t be read: ' + (err.message || err);
      }
      paint();
    } while (again && !disposed);
    loading = false;
  };

  const hidden = () => typeof document !== 'undefined' && !!document.hidden;
  const openStream = () => {
    closeStream();
    if (disposed || hidden() || typeof EventSource === 'undefined') return;
    const mine = new EventSource(at('/api/events?ch=core.fleet'));
    es = mine;
    const soon = () => { if (es === mine && !disposed) load(); };
    mine.addEventListener('core.fleet', soon);
    mine.addEventListener('ready', soon);
    mine.addEventListener('gap', soon);
  };
  const onVisible = () => {
    if (disposed) return;
    if (hidden()) closeStream(); else { load(); openStream(); }
  };
  if (typeof document !== 'undefined' && document.addEventListener) {
    document.addEventListener('visibilitychange', onVisible);
  }
  /* The code's countdown, a second at a time, only while a code shows --
   * the time alone (1.111.0). Redrawing the whole row every second took a
   * selection of the code away within a second of making it. */
  timer = setInterval(() => {
    if (!shownCode || disposed) return;
    if (countdown && new Date(shownCode.expires) > new Date()) countdown.textContent = codeLeft();
    else paintSelf();
  }, 1000);

  /* The cards (1.202.0), beside the page's own reading: hidden until
   * there is another panel, and gone with the page. */
  if (!peer.fp) {
    fleetView(fleetBox, { embedded: true, onCleanup: (c) => {
      const mine = state.cleanup;
      state.cleanup = () => { c(); if (mine) mine(); };
    } }).catch(() => {});
  }
  await load();
  if (disposed) return;
  openStream();
}

/* --- requests between panels (1.180.0; decisions 352-358) ---------------
 *
 * What one panel asks of another: a fixed address and a name, of the
 * router, first. Asked from a button; answered by an administrator on the
 * panel asked, on its Fleet page or under Other panels. The Fleet page
 * can put one away once answered; Other panels keeps them all. */

// requestWords is a request, in words: what it is, and how it stands.
export function requestWords(x) {
  if (x.kind === 'share') return shareWords(x);
  if (x.kind === 'backups') return backupsWords(x);
  const what = 'a fixed address' + (x.name ? ' and the name ' + x.name : '');
  const when = (at) => (at ? shortTime(at) : '');
  if (x.direction === 'in') {
    if (x.state === 'waiting') {
      return { text: x.peer_name + ' asks for ' + what, amber: true, open: true,
        detail: [x.address, x.made_by ? 'asked by ' + x.made_by : '', when(x.made_at)] };
    }
    if (x.state === 'applying') {
      return { text: 'Approved for ' + x.peer_name + '. Keep it in the band at the top, or it rolls back', amber: true,
        detail: [x.address + ', named ' + x.name, x.decided_by ? 'by ' + x.decided_by : ''] };
    }
    if (x.state === 'done') {
      return { text: x.peer_name + ' keeps ' + x.address + ', named ' + x.name,
        detail: [x.decided_by ? 'approved by ' + x.decided_by : '', when(x.decided_at)] };
    }
    return { text: 'Refused: ' + x.peer_name + ' asked for ' + what, detail: [x.decided_by ? 'by ' + x.decided_by : '', when(x.decided_at)] };
  }
  if (x.state === 'waiting') {
    return { text: 'Asked ' + x.peer_name + ' for ' + what, amber: false,
      detail: ['waiting for an administrator there', when(x.made_at)] };
  }
  if (x.state === 'applying') return { text: x.peer_name + ' approved ' + what, detail: ['someone there has to keep it'] };
  if (x.state === 'done') {
    return { text: x.peer_name + ' keeps ' + x.address + ' for this panel, named ' + x.name, detail: [when(x.decided_at)] };
  }
  return { text: x.peer_name + ' refused ' + what, amber: true, detail: [when(x.decided_at)] };
}

/* shareWords is a share asked of the NAS, in words (1.182.0; decisions
 * 362-365): to read, or to read and write. */
function shareWords(x) {
  const when = (at) => (at ? shortTime(at) : '');
  const how = x.write ? 'to read and write' : 'to read';
  const by = x.decided_by ? 'by ' + x.decided_by : '';
  if (x.direction === 'in') {
    if (x.state === 'waiting') {
      return { text: x.peer_name + ' asks for the share ' + x.name, amber: true, open: true,
        detail: [how, x.made_by ? 'asked by ' + x.made_by : '', when(x.made_at)] };
    }
    if (x.state === 'applying') return { text: 'Approved for ' + x.peer_name + ': the share ' + x.name + ' is being given', amber: true, detail: [how, by] };
    if (x.state === 'done') {
      return { text: x.peer_name + ' may ' + (x.write ? 'read and write' : 'read') + ' ' + x.name,
        detail: ['as ' + x.account, x.decided_by ? 'approved by ' + x.decided_by : '', when(x.decided_at)] };
    }
    if (x.state === 'ended') return { text: x.peer_name + ' doesn’t use ' + x.name + ' any more', detail: [when(x.decided_at)] };
    return { text: 'Refused: ' + x.peer_name + ' asked for the share ' + x.name, detail: [how, by, when(x.decided_at)] };
  }
  if (x.state === 'waiting') {
    return { text: 'Asked ' + x.peer_name + ' for the share ' + x.name, detail: [how, 'waiting for an administrator there', when(x.made_at)] };
  }
  if (x.state === 'applying') return { text: x.peer_name + ' approved the share ' + x.name, detail: ['it is being given there'] };
  if (x.state === 'done') {
    return x.mount
      ? { text: x.name + ' from ' + x.peer_name + ', at ' + x.mount + ', for the apps', detail: [how, when(x.decided_at)], stop: true }
      : { text: x.peer_name + ' gave ' + x.name + '; not mounted here yet', amber: true, detail: [how], stop: true };
  }
  if (x.state === 'ended') return { text: x.name + ' from ' + x.peer_name + ', not used here any more', detail: [when(x.decided_at)] };
  return { text: x.peer_name + ' refused the share ' + x.name, amber: true, detail: [how, when(x.decided_at)] };
}

/* backupsWords is a NAS asked to keep a panel's backups, in words
 * (1.183.0; decisions 366-369). */
function backupsWords(x) {
  const when = (at) => (at ? shortTime(at) : '');
  if (x.direction === 'in') {
    if (x.state === 'waiting') {
      return { text: x.peer_name + ' asks to keep its backups here', amber: true, open: true, disk: true,
        detail: ['every night, on a disk you choose', x.made_by ? 'asked by ' + x.made_by : '', when(x.made_at)] };
    }
    if (x.state === 'done') return { text: x.peer_name + '\u2019s backups are kept here', detail: ['in ' + x.mount, x.last_at ? 'the last ' + when(x.last_at) : 'none yet'] };
    if (x.state === 'ended') return { text: x.peer_name + ' doesn’t send its backups here any more', detail: ['the ones already here stay, in ' + x.mount] };
    return { text: 'Refused: ' + x.peer_name + ' asked to keep its backups here', detail: [x.decided_by ? 'by ' + x.decided_by : '', when(x.decided_at)] };
  }
  if (x.state === 'waiting') return { text: 'Asked ' + x.peer_name + ' to keep this panel\u2019s backups', detail: ['waiting for an administrator there', when(x.made_at)] };
  if (x.state === 'done') {
    return { text: 'Backed up to ' + x.peer_name + ' every night', amber: Boolean(x.problem), now: true, stop: true,
      detail: [x.last_at ? 'the last ' + when(x.last_at) : 'none yet, the first one is tonight', 'kept a month back'] };
  }
  if (x.state === 'ended') return { text: 'Not backed up to ' + x.peer_name + ' any more', detail: ['the backups already there stay, for Restore'] };
  return { text: x.peer_name + ' refused to keep this panel\u2019s backups', amber: true, detail: [when(x.decided_at)] };
}

/* keptHref is the link that downloads a backup a NAS keeps for another
 * panel (1.183.0): through the panel managing this one, when it is. */
export const keptHref = (id, name) => at('/api/fleet/requests/in/' + encodeURIComponent(id) + '/backups/' + encodeURIComponent(name));

/* requestRows draws the requests into box: those asked of this panel
 * first. With close, an answered one can be put away (the Fleet page);
 * reload is called after anything pressed. */
function requestRows(box, data, { close = false, reload, closed = null }) {
  clear(box);
  const may = can('core.fleet.pair');
  const all = [...((data && data.in) || []), ...((data && data.out) || [])].filter((x) => !close || !x.closed);
  for (const x of all) {
    const w = requestWords(x);
    const acts = [];
    const said = el('div', { class: 'value warn', hidden: !x.problem, text: x.problem || '' });
    const act = (path, label, cls, busy, body = null) => busyButton(label, async () => {
      try {
        await api('/api/fleet/requests/' + x.direction + '/' + encodeURIComponent(x.id) + '/' + path,
          body ? { method: 'POST', body: body() } : { method: 'POST' });
      } catch (err) {
        said.textContent = String(err.message || err);
        said.hidden = false;
        return;
      }
      if (path === 'close' && closed) closed();
      await reload();
    }, { class: cls, busy });
    /* Backups (1.183.0): approved onto a disk of this NAS's, chosen where
     * there are several. */
    let diskPick = null;
    if (may && w.disk) {
      const disks = (data && data.disks) || [];
      diskPick = el('select', { 'aria-label': 'The disk to keep them on' },
        ...disks.map((d) => el('option', { value: d.name, text: d.name + ' (' + d.at + ')' })));
      if (!disks.length) said.textContent = 'There’s no disk to keep them on. None of the disks here can be written to.';
      said.hidden = Boolean(disks.length) && !x.problem;
    }
    if (may && x.direction === 'in' && x.state === 'waiting') {
      const approve = act('approve', 'Approve', 'primary', 'Approving\u2026', diskPick ? () => ({ disk: diskPick.value }) : null);
      if (diskPick && !((data && data.disks) || []).length) approve.disabled = true;
      acts.push(...(diskPick && ((data && data.disks) || []).length ? [diskPick] : []), approve, act('refuse', 'Refuse', 'quiet', 'Refusing\u2026'));
    }
    // Backups: one now, changed or not (1.183.0).
    if (x.direction === 'out' && w.now && can('panel.admin') && !peer.fp) acts.push(act('backup', 'Back up now', 'quiet', 'Backing up\u2026'));
    /* Backups this NAS keeps, downloaded here (1.183.0, decision 370): a
     * panel reinstalled is a new panel to this NAS, so its old backups are
     * reached from this side. Sealed with that panel's passphrase. */
    const keptBox = el('div', { class: 'fleetkept', hidden: true });
    /* Managing the NAS through another panel too (1.184.0): the list and
     * the files come through it. */
    if (x.direction === 'in' && x.kind === 'backups' && x.mount && (x.state === 'done' || x.state === 'ended')
      && can('panel.admin')) {
      const base = '/api/fleet/requests/in/' + encodeURIComponent(x.id) + '/backups';
      const show = busyButton('Kept backups\u2026', async () => {
        let got = null;
        try { got = await api(base); } catch (err) {
          said.textContent = String(err.message || err);
          said.hidden = false;
          return;
        }
        const list = (got && got.backups) || [];
        clear(keptBox).append(...(list.length ? list.map((b) => el('div', { class: 'fleetkeptrow' },
          el('span', { class: 'fleetline grow', text: dateTimeText(b.at) + ' \u00b7 ' + bytes(b.size) }),
          el('a', { class: 'btn quiet', href: keptHref(x.id, b.name), download: b.name, text: 'Download',
            'aria-label': 'Download the backup of ' + dateTimeText(b.at) })))
          : [el('div', { class: 'fleetline', text: 'None kept yet.' })]),
        el('div', { class: 'fleetline', text: 'To restore one, go to Maintenance \u2192 Restore on a panel, and use the passphrase '
          + x.peer_name + ' was given.' }));
        keptBox.hidden = false;
        show.hidden = true;
      }, { class: 'quiet', busy: 'Reading\u2026' });
      show.setAttribute('aria-label', 'The backups kept here for ' + x.peer_name);
      acts.push(show);
    }
    /* A share given, used no longer (1.182.0): unmounted here, and the
     * NAS takes the access away -- asked twice. */
    const confirmBox = el('div', { class: 'fleetreqconfirm', hidden: true });
    if (may && w.stop && !peer.fp) {
      const stopB = el('button', { class: 'btn quiet', type: 'button', text: x.kind === 'backups' ? 'Stop\u2026' : 'Stop using\u2026',
        'aria-label': x.kind === 'backups' ? 'Stop sending backups to ' + x.peer_name : 'Stop using ' + x.name,
        onclick: () => {
          stopB.hidden = true;
          confirmBox.hidden = false;
        } });
      confirmBox.append(el('div', { class: 'value', text: x.kind === 'backups'
        ? 'Stop sending backups to ' + x.peer_name + '? The backups already there stay, and Restore still lists them.'
        : 'Stop using ' + x.name + '? panel unmounts it here, but not while an app keeps '
          + 'a folder on it. Then ' + x.peer_name + ' takes the access away.' }),
      el('div', { class: 'homeeditrow' }, act('stop', x.kind === 'backups' ? 'Stop sending them' : 'Stop using', 'danger', 'Stopping\u2026'),
        el('button', { class: 'btn quiet', type: 'button', text: 'Keep it', onclick: () => { confirmBox.hidden = true; stopB.hidden = false; } })));
      acts.push(stopB);
    }
    if (may && close && !(x.direction === 'in' && x.state === 'waiting')) {
      const b = act('close', 'Close', 'quiet', 'Closing\u2026');
      b.setAttribute('aria-label', 'Put away: ' + w.text);
      acts.push(b);
    }
    box.append(el('div', { class: 'fleetreq' + (w.amber ? ' amber' : ''), 'data-id': x.direction + '/' + x.id },
      el('div', { class: 'grow' }, el('div', { class: 'fleetreqtext', text: w.text }),
        el('div', { class: 'fleetline', text: w.detail.filter(Boolean).join(' \u00b7 ') }), said, confirmBox, keptBox),
      acts.length ? el('div', { class: 'fleetreqacts' }, ...acts) : null));
  }
  return all.length;
}

// slugName is a panel's name as a name the router can give: "Media box" is "media-box".
export function slugName(n) {
  return String(n || '').toLowerCase().replace(/[^a-z0-9-]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 63).replace(/-+$/, '');
}

// isRouter is whether a panel, by what it said, hands out addresses.
export const isRouter = (p) => (p.modules || []).some((m) => m.id === 'router' || m.id === 'dhcp');
/* askable is whether a fixed address can be asked of p: a router reached on
 * this network. Through the relay, it does not see this panel's address. */
export const askable = (p) => isRouter(p) && !String(p.address || '').startsWith('relay:');
/* sharesAskable is whether a share can be asked of p (1.182.0): a NAS
 * reached on this network, by a panel whose apps would use it. */
export const isNAS = (p) => (p.modules || []).some((m) => m.id === 'nas');
export const sharesAskable = (p) => isNAS(p) && !String(p.address || '').startsWith('relay:')
  && moduleOn((state.modules || []).find((m) => m.id === 'apps'));

/* askBackups is the way to ask nas to keep this panel's backups (1.183.0):
 * what is asked of it already, or a passphrase, chosen once, twice. */
function askBackups(into, nas, out, done, cancel = null) {
  const mine = (out || []).find((x) => x.peer === nas.fingerprint && x.kind === 'backups'
    && (x.state === 'waiting' || x.state === 'applying' || x.state === 'done'));
  if (mine) {
    into.append(el('p', { class: 'dim', text: requestWords(mine).text + ' \u2014 ' + requestWords(mine).detail[0] + '.' }));
    return;
  }
  const pass = el('input', { type: 'password', autocomplete: 'new-password', 'aria-label': 'A passphrase for the backups' });
  const again = el('input', { type: 'password', autocomplete: 'new-password', 'aria-label': 'The passphrase again' });
  const said = el('div', { class: 'value warn', hidden: true });
  const tell = (t) => { said.textContent = t; said.hidden = false; };
  into.append(el('div', { class: 'fleetask' },
    el('div', { class: 'value', text: 'Ask ' + nas.name + ' to keep this panel\u2019s backups. panel sends one each night if anything changed, '
      + 'and the NAS keeps a month of them. They’re locked with a passphrase you choose now. This panel keeps it, to lock each backup. '
      + 'You’ll need it to restore one, so write it down.' }),
    pass, again,
    el('div', { class: 'homeeditrow' },
      busyButton('Ask', async () => {
        if (pass.value.length < 8) { tell('A passphrase needs at least 8 characters.'); return; }
        if (pass.value !== again.value) { tell('The two passphrases don’t match.'); return; }
        try {
          await api('/api/fleet/requests', { method: 'POST', body: { to: nas.fingerprint, kind: 'backups', passphrase: pass.value } });
        } catch (err) {
          tell(String(err.message || err));
          return;
        }
        await done();
      }, { class: 'primary', busy: 'Asking\u2026' }),
      cancel ? el('button', { class: 'btn quiet', type: 'button', text: 'Cancel', onclick: cancel }) : null),
    said));
}

/* askShare is the way to ask nas for one of its shares: what is asked of
 * it already, then its shares to choose from, to read or to write too.
 * into is drawn into; done after asking. */
function askShare(into, nas, out, done, cancel = null) {
  const mine = (out || []).filter((x) => x.peer === nas.fingerprint && x.kind === 'share'
    && (x.state === 'waiting' || x.state === 'applying'));
  for (const x of mine) into.append(el('p', { class: 'dim', text: requestWords(x).text + ' \u2014 ' + requestWords(x).detail.slice(0, 2).join(', ') + '.' }));
  const box = el('div', { class: 'fleetask' }, el('div', { class: 'value', text: 'Ask ' + nas.name + ' for one of its shares, for the apps here:' }));
  const list = el('div', { class: 'fleetshares' }, el('p', { class: 'dim', text: 'Asking ' + nas.name + ' which it has\u2026' }));
  const said = el('div', { class: 'value warn', hidden: true });
  box.append(list, said);
  into.append(box);
  api('/api/fleet/peers/' + encodeURIComponent(nas.fingerprint) + '/shares').then((got) => {
    clear(list);
    const shares = (got && got.shares) || [];
    if (!shares.length) { list.append(el('p', { class: 'dim', text: nas.name + ' has no shares yet.' })); return; }
    let chosen = shares[0];
    const write = el('input', { type: 'checkbox', 'aria-label': 'Write too' });
    const writeLine = el('label', { class: 'fleetwrite' }, write,
      el('span', { text: ' Write too \u2014 the apps can change and delete files there' }));
    const pick = (sh) => {
      chosen = sh;
      write.disabled = !sh.writable;
      if (!sh.writable) write.checked = false;
      writeLine.title = sh.writable ? '' : sh.name + ' is on a disk that can’t be written to';
    };
    shares.forEach((sh, i) => {
      const r = el('input', { type: 'radio', name: 'share-' + nas.fingerprint, value: sh.name, 'aria-label': sh.name });
      if (i === 0) r.checked = true;
      r.onchange = () => pick(sh);
      list.append(el('label', { class: 'fleetshare' }, r, el('span', { class: 'grow' }, el('span', { text: ' ' + sh.name }),
        sh.comment ? el('span', { class: 'dim', text: ' \u00b7 ' + sh.comment }) : null,
        sh.writable ? null : el('span', { class: 'dim', text: ' \u00b7 read only' }))));
    });
    pick(shares[0]);
    list.append(writeLine, el('div', { class: 'homeeditrow' },
      busyButton('Ask', async () => {
        try {
          await api('/api/fleet/requests', { method: 'POST', body: { to: nas.fingerprint, kind: 'share', name: chosen.name, write: Boolean(write.checked) } });
        } catch (err) {
          said.textContent = String(err.message || err);
          said.hidden = false;
          return;
        }
        await done();
      }, { class: 'primary', busy: 'Asking\u2026' }),
      cancel ? el('button', { class: 'btn quiet', type: 'button', text: 'Cancel', onclick: cancel }) : null));
  }).catch((err) => {
    clear(list);
    said.textContent = String(err.message || err);
    said.hidden = false;
  });
}

/* askAddress is the way to ask router for a fixed address and a name: what
 * is asked already, or a name to send. into is redrawn; done after asking. */
function askAddress(into, router, selfName, out, done, cancel = null) {
  const asked = (out || []).find((x) => x.peer === router.fingerprint && x.kind === 'address'
    && (x.state === 'waiting' || x.state === 'applying'));
  if (asked) {
    into.append(el('p', { class: 'dim', text: requestWords(asked).text + ' \u2014 ' + requestWords(asked).detail[0] + '.' }));
    return;
  }
  const name = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false', value: slugName(selfName),
    'aria-label': 'The name to ask for' });
  const said = el('div', { class: 'value warn', hidden: true });
  into.append(el('div', { class: 'fleetask' },
    el('div', { class: 'value', text: 'Ask ' + router.name + ' to always give this panel the same address, and to answer for it by this name:' }),
    el('div', { class: 'homeeditrow' }, name,
      busyButton('Ask', async () => {
        try {
          await api('/api/fleet/requests', { method: 'POST', body: { to: router.fingerprint, kind: 'address', name: name.value } });
        } catch (err) {
          said.textContent = String(err.message || err);
          said.hidden = false;
          return;
        }
        await done();
      }, { class: 'primary', busy: 'Asking\u2026' }),
      cancel ? el('button', { class: 'btn quiet', type: 'button', text: 'Cancel', onclick: cancel }) : null),
    said));
}

/* --- Fleet (1.179.0; design/appliances.md, decisions 347-349) -----------
 *
 * Every panel as it last said it was: this one, those paired with it, and
 * those seen through them (decisions 334-336). A card each, which opens to
 * the rest. Looking only: pairing and sharing stay in Settings, under
 * Other panels. In the menu once there is another panel, for whoever may
 * see the other panels' cards on Home. */

// fleetCount is how many other panels a GET /api/fleet tells of.
export const fleetCount = (f) => ((f && f.paired) || []).length + ((f && f.seen) || []).length;
// Whether this panel has another: the menu's Fleet entry.
export const fleetHere = () => Boolean(homePanels && homePanels.others > 0);

/* noteFleet keeps the menu's Fleet entry in step with a list just read:
 * the first pairing brings it, the last unpairing takes it away. Not
 * while managing another panel, whose list is not this one's. */
function noteFleet(f) {
  if (!homePanels || peer.fp || !f) return;
  const n = fleetCount(f);
  if (homePanels.others === n) return;
  homePanels.others = n;
  buildRail();
  buildTabs();
  markMenu();
}

// fleetPanels is the page's list: this panel first, then as told.
export function fleetPanels(f) {
  if (!f || !f.self) return [];
  return [{ ...f.self, me: true },
    ...(f.paired || []).map((p) => ({ ...p, how: p.share === 'accounts' ? 'accounts' : 'paired' })),
    ...(f.seen || []).map((p) => ({ ...p, how: 'through' }))];
}

const FLEET_KINDS = { router: ['Router', 'globe', 'blue'], nas: ['NAS', 'data', 'green'], apps: ['Self-hosted', 'grid', 'violet'] };

// fleetWords is a panel's card, in words: what it is, how it is, how it is reached.
export function fleetWords(p) {
  const kinds = machineKinds(p.modules || []).filter((k) => FLEET_KINDS[k]);
  const look = FLEET_KINDS[kinds[0]] || ['', 'server', 'orange'];
  let state;
  if (p.me) state = p.status ? p.status.title : 'Checking';
  else if (!p.online) state = p.last_seen ? 'Not answering since ' + shortTime(p.last_seen) : 'Not heard from yet';
  else state = p.status ? p.status.title : 'Answering';
  const amber = (!p.me && !p.online) || Boolean(p.status && p.status.level === 'bad');
  const line = [kinds.map((k) => FLEET_KINDS[k][0]).join(', '), p.version ? 'version ' + p.version : '',
    p.uptime_sec ? 'up ' + duration(p.uptime_sec) : ''].filter(Boolean).join(' \u00b7 ');
  const tag = p.me ? 'This panel' : p.how === 'accounts' ? 'Shares accounts'
    : p.how === 'through' ? 'Through ' + p.via : 'Paired';
  return { state, amber, line, tag, icon: look[1], hue: look[2] };
}

const andNames = (xs) => (xs.length < 2 ? xs.join('') : xs.slice(0, -1).join(', ') + ' and ' + xs[xs.length - 1]);

/* --- what each panel does, from its Home cards (1.185.0; decisions 373-374)
 *
 * The page reads Home's own cards -- this panel's, and those it is shown of
 * each paired panel (peerhome.go) -- and says, on each panel's card, one
 * line a job: the disks, the apps, the internet and the devices; in its
 * drawer, a look at each card as rows. */

// fleetCardsOf is a panel's Home cards, by their own key ("nas/disks"), with their entries.
export function fleetCardsOf(home, p) {
  const out = {};
  if (!home) return out;
  const prefix = p.me ? '' : 'peer:' + String(p.fingerprint || '').slice(0, 16) + '/';
  for (const e of home.catalog || []) {
    const k = String(e.key || '');
    if (p.me ? k.startsWith('peer:') : !k.startsWith(prefix)) continue;
    const own = k.slice(prefix.length);
    const c = (home.cards || {})[k];
    if (c) out[own] = { entry: e, card: c };
  }
  return out;
}

const cardBad = (c) => c.level === 'bad' || c.level === 'warn';

/* fleetJobs is a panel's card, a line a job it does: what its cards say,
 * the first of them that is wrong in amber. None, when it has no such card
 * to read: the card says its status as before. */
export function fleetJobs(p, cs) {
  const kinds = machineKinds(p.modules || []);
  const out = [];
  const status = (key, icon, more) => {
    const x = cs[key];
    if (!x || !x.card.status || x.card.level === 'off') return;
    out.push({ icon, text: x.card.status.text + (more && !cardBad(x.card) ? more(x.card) : ''), bad: cardBad(x.card) });
  };
  if (kinds.includes('router')) {
    /* Well, in words (1.232.1): the card's own text is the check it made,
     * "Reaching 192.168.1.1:53", which says nothing to a person. */
    const net = cs['net/internet'];
    if (net && net.card.level === 'good') out.push({ icon: 'globe', text: 'The internet is up', bad: false });
    else status('net/internet', 'globe');
    const cl = cs['core/clients'];
    const ring = cl && cl.card.gauge && cl.card.gauge.ring;
    // The ring is of those online (homecards.Clients).
    if (ring) out.push({ icon: 'devices', text: ring.center + (ring.center === '1' ? ' device online' : ' devices online'), bad: false });
  }
  // "1.4 TB free", in words as Home's tiles say it (1.232.0; "1.4T free" before).
  if (kinds.includes('nas')) status('nas/disks', 'data', (c) => (c.facts && c.facts.free ? ' \u00b7 ' + sizeParts(c.facts.free).join(' ') + ' free' : ''));
  if (kinds.includes('apps')) status('apps/apps', 'grid');
  // Something wrong that no job's line says: said too.
  const probs = (p.status && p.status.problems) || [];
  if (out.length && !out.some((j) => j.bad) && probs.length) out.push({ icon: 'alert', text: probs[0], bad: true });
  return out;
}

// What the drawer leaves out: the traffic chart, what happened, what is asked, the closer look.
const GLANCE_SKIP = new Set(['core/activity', 'core/changes', 'core/busiest', 'core/requests', 'core/health', 'panel']);

/* fleetGlance is a panel's drawer, a section a card, in Home's order: a
 * status card's rows (a disk, an app) or its line; a list's rows; a
 * number; a ring. A card that is off or has nothing to say is left out. */
export function fleetGlance(p, cs) {
  const out = [];
  for (const [key, { entry, card }] of Object.entries(cs)) {
    // A chart has no rows to show, and is left out by having none.
    if (GLANCE_SKIP.has(key) || card.level === 'off') continue;
    const head = String(entry.title || key).replace(p.name + ' \u00b7 ', '');
    let rows = [];
    if (card.status) {
      rows = (card.status.rows || []).length ? card.status.rows.map((r) => ({ name: r.name, hint: r.detail || '', bad: r.level === 'bad' || r.level === 'warn' }))
        : [{ name: card.status.text, hint: card.status.detail || '', bad: cardBad(card) }];
    } else if (card.list) {
      rows = (card.list.rows || []).slice(0, 5).map((r) => ({ name: r.name, hint: r.detail || r.hint || '', bad: r.level === 'bad' || r.level === 'warn' }));
    } else if (card.number && card.number.value !== null && card.number.value !== undefined) {
      const n = card.number;
      rows = [{ name: Number(n.value).toFixed(n.decimals || 0) + (n.unit || '') + (n.caption ? ' ' + n.caption : ''),
        hint: (n.figures || []).map((f) => f.label + ' ' + f.value).join(' \u00b7 '), bad: cardBad(card) }];
    } else if (card.gauge && card.gauge.ring) {
      const g = card.gauge.ring;
      rows = [{ name: g.center + ' ' + (g.label || ''), hint: (g.keys || []).map((k) => k.label + ' ' + k.value).join(' \u00b7 '), bad: cardBad(card) }];
    }
    if (rows.length) out.push({ head, rows });
  }
  return out;
}

// fleetSentence is the page's line under its heading.
export function fleetSentence(list) {
  if (!list.length) return '';
  const quiet = list.filter((p) => !p.me && !p.online).map((p) => p.name);
  const bad = list.filter((p) => (p.me || p.online) && p.status && p.status.level === 'bad').map((p) => p.name);
  const n = list.length + ' panel' + (list.length === 1 ? '' : 's');
  if (!quiet.length && !bad.length) return list.length === 1 ? 'Just this panel.' : n + ', all working.';
  return n + '. ' + [bad.length ? andNames(bad) + (bad.length === 1 ? ' needs' : ' need') + ' a look' : '',
    quiet.length ? andNames(quiet) + (quiet.length === 1 ? ' isn’t' : ' aren’t') + ' answering' : '']
    .filter(Boolean).join('. ') + '.';
}

// fleetFacts is a panel's drawer, as pairs: the rest of what it said.
export function fleetFacts(p) {
  const w = fleetWords(p);
  const reached = p.me ? 'This is the panel you are on'
    : p.how === 'through' ? 'Through ' + p.via + (p.hops > 2 ? ', ' + p.hops + ' panels away' : '')
      : 'Paired, ' + (peerWhere(p.address) || 'at an address not known yet');
  return [
    ['Status', w.state],
    ['Reached', reached],
    ['Accounts', p.me ? '' : p.how === 'accounts' ? 'Shared with this panel' : 'Its own'],
    ['Version', p.version || ''],
    ['Up for', p.uptime_sec ? duration(p.uptime_sec) : ''],
    ['Last answered', p.me ? '' : p.online ? 'Now' : p.last_seen ? shortTime(p.last_seen) : 'Not yet'],
    ['Paired on', p.paired_at ? dateText(p.paired_at) : ''],
    ['Does', (p.modules || []).filter((m) => !FLEET_KINDS[m.id]).map((m) => m.name || m.id).join(', ')],
    ['Key', p.short || ''],
  ].filter(([, v]) => v);
}

/* fleetView is how each panel is, as cards. Its own page until 1.202.0;
 * now the top of Other panels (embedded: no heading of its own, the
 * requests left to Other panels' own list, nothing drawn while there is
 * no other panel, and its cleanup handed back rather than the page's). */
export async function fleetView(main, opts = {}) {
  const embedded = Boolean(opts.embedded);
  const line = el('p', { class: embedded ? 'lede' : 'hnline', text: 'Asking the panels\u2026' });
  const cardsBox = el('div', { class: 'fleetcards' });
  const below = el('div');
  /* Requests (1.180.0, decisions 352-358): asked of this panel, or by it.
   * One answered can be put away here; Other panels keeps them all. */
  const reqList = el('div', { class: 'fleetreqlist' });
  const putAway = el('p', { class: 'dim', hidden: true },
    el('span', { text: 'Put away here. Every request stays in Settings, under ' }),
    el('a', { href: '#panels', text: 'Other panels' }), el('span', { text: '.' }));
  const reqBox = el('section', { class: 'fleetreqs', hidden: true }, headTitle('Requests', 'swap', 'orange'), reqList, putAway);
  if (embedded) main.append(line, cardsBox);
  else {
    main.append(el('div', { class: 'hnhead' }, el('h2', { class: 'hntitle', text: 'Fleet' }), helpButton('fleet'), line),
      reqBox, cardsBox, below);
  }

  let list = [];
  let reqs = null; // GET /api/fleet/requests
  let home = null; // GET /api/home: every panel's cards (1.185.0)
  let homeEs = null;
  let shown = null; // { fp, into }: the drawer open
  let disposed = false;
  let es = null;
  const closeStream = () => { if (es) { es.close(); es = null; } };

  /* The look at a panel (1.185.0): drawn into its own box, again when its
   * cards change, so nothing typed below it is taken away. */
  const glanceInto = (p, box) => {
    const secs = p.me || p.online ? fleetGlance(p, fleetCardsOf(home, p)) : [];
    clear(box);
    for (const g of secs) {
      box.append(el('h4', { class: 'nssub', text: g.head }), el('div', { class: 'sllist' }, ...g.rows.map((r) =>
        el('div', { class: 'slrow nsstill' + (r.bad ? ' amber' : '') }, el('span', { class: 'grow' }, el('span', { class: 'slname', text: r.name }),
          r.hint ? el('span', { class: 'slhint' + (r.bad ? ' amber' : ''), text: r.hint }) : null)))));
    }
    if (secs.length) box.append(el('h4', { class: 'nssub', text: 'About ' + p.name }));
    return JSON.stringify(secs);
  };
  const drawer = (p, into) => {
    clear(into);
    const probs = (p.status && p.status.problems) || [];
    for (const x of probs) into.append(el('p', { class: 'value warn', text: x }));
    const glance = el('div', { class: 'fleetglance' });
    if (shown) { shown.glance = glance; shown.seen = glanceInto(p, glance); }
    into.append(glance, kv(fleetFacts(p), 'words'));
    const mine = !peer.fp && homePanels && homePanels.peers.find((x) => x.fp === p.fingerprint && x.manage);
    if (mine) {
      into.append(el('div', { class: 'cardacts' }, el('button', { class: 'btn quiet', type: 'button',
        text: 'Manage ' + p.name, onclick: () => { closeDrawer(); switchPanel(p.fingerprint); } })));
    }
    // A router paired with this one can be asked for a fixed address (1.180.0).
    if (!p.me && p.how !== 'through' && askable(p) && can('core.fleet.pair') && !peer.fp && reqs) {
      askAddress(into, p, list.length ? list[0].name : '', reqs.out, load);
    }
    // A NAS paired with this one can be asked for a share (1.182.0).
    if (!p.me && p.how !== 'through' && sharesAskable(p) && can('core.fleet.pair') && !peer.fp && reqs) {
      askShare(into, p, reqs.out, load);
    }
    // And to keep this panel's backups (1.183.0).
    if (!p.me && p.how !== 'through' && isNAS(p) && can('core.fleet.pair') && can('panel.admin') && !peer.fp && reqs) {
      askBackups(into, p, reqs.out, load);
    }
    if (!p.me && !embedded) {
      into.append(el('p', { class: 'dim' }, el('span', { text: 'Pairing and sharing accounts are in Settings, under ' }),
        el('a', { href: '#panels', onclick: () => closeDrawer(), text: 'Other panels' }), el('span', { text: '.' })));
    }
  };
  /* What a drawer was drawn from: drawn again only when it changes, so a
   * name being typed or a share chosen is not taken away by the minute's
   * reading (1.182.0). */
  const drawnFrom = (p) => JSON.stringify([p, ((reqs && reqs.out) || []).filter((x) => x.peer === p.fingerprint)]);
  const open = (p) => openDrawer(p.name, (into) => {
    shown = { fp: p.fingerprint, into, from: drawnFrom(p) };
    drawer(p, into);
    return () => { shown = null; };
  });

  const paint = () => {
    line.textContent = fleetSentence(list);
    if (embedded) main.hidden = list.length < 2;
    const n = requestRows(reqList, reqs, { close: true, reload: load, closed: () => { putAway.hidden = false; } });
    reqBox.hidden = !n && putAway.hidden;
    clear(cardsBox);
    for (const p of list) {
      const w = fleetWords(p);
      // A line a job, once it answers (1.185.0); not answering, or nothing to read, its status.
      const jobs = p.me || p.online ? fleetJobs(p, fleetCardsOf(home, p)) : [];
      cardsBox.append(el('button', { type: 'button', class: 'fleetcard k-' + w.hue + (w.amber ? ' amber' : ''),
        'data-fp': p.fingerprint, onclick: () => open(p) },
      el('span', { class: 'fleettop' }, glyphSVG(w.icon, 20), el('span', { class: 'fleetname', text: p.name }),
        el('span', { class: 'pill plain', text: w.tag })),
      ...(jobs.length ? jobs.map((j) => el('span', { class: 'fleetstate fleetjob' + (j.bad ? ' bad' : '') },
        glyphSVG(j.icon, 14), el('span', { text: j.text })))
        : [el('span', { class: 'fleetstate', text: w.state })]),
      w.line ? el('span', { class: 'fleetline', text: w.line }) : null));
    }
    clear(below);
    if (list.length === 1) {
      below.append(el('p', { class: 'dim' }, el('span', { text: 'No other panel yet. Pairing is in Settings, under ' }),
        el('a', { href: '#panels', text: 'Other panels' }), el('span', { text: '.' })));
    }
    if (!shown) return;
    const p = list.find((x) => x.fingerprint === shown.fp);
    if (!p) closeDrawer();
    else if (drawnFrom(p) !== shown.from) {
      shown.from = drawnFrom(p);
      drawer(p, shown.into);
    } else if (shown.glance && JSON.stringify(p.me || p.online ? fleetGlance(p, fleetCardsOf(home, p)) : []) !== shown.seen) {
      shown.seen = glanceInto(p, shown.glance);
    }
  };

  let loading = false;
  let again = false;
  const load = async () => {
    if (loading) { again = true; return; }
    loading = true;
    do {
      again = false;
      try {
        const f = await api('/api/fleet?facts=1');
        if (disposed) break;
        try { reqs = await api('/api/fleet/requests'); } catch { reqs = null; }
        if (disposed) break;
        try { home = await api('/api/home'); } catch { /* the lines say the status, as before */ }
        if (disposed) break;
        // Opened, or again when the channels changed (a panel paired since).
        if (home && JSON.stringify(home.channels || []) !== homeChans) openHomeStream();
        list = fleetPanels(f);
        noteFleet(f);
        paint();
      } catch (err) {
        if (disposed) break;
        line.textContent = 'The panels couldn’t be read: ' + (err.message || err);
      }
    } while (again && !disposed);
    loading = false;
  };

  /* The cards as they change: Home's own channels, which also keep the
   * paired panels' cards coming while the page shows (peerhome.go). */
  const closeHomeStream = () => { if (homeEs) { homeEs.close(); homeEs = null; } homeChans = ''; };
  let painting = null;
  const rereadFor = new Set();
  let homeChans = '';
  function openHomeStream() {
    closeHomeStream();
    const chans = (home && home.channels) || [];
    homeChans = JSON.stringify(chans);
    if (disposed || hidden() || !chans.length || typeof EventSource === 'undefined') return;
    const mine = new EventSource(at('/api/events?ch=' + encodeURIComponent(chans.join(','))));
    homeEs = mine;
    for (const ch of chans) {
      mine.addEventListener(ch, (ev) => {
        let cs;
        try { cs = (JSON.parse(ev.data).data || {}).cards; } catch { return; }
        if (!cs || !home || homeEs !== mine) return;
        for (const [k, c] of Object.entries(cs)) home.cards[k] = typeof c === 'string' ? JSON.parse(c) : c;
        /* A card the list does not have yet -- a paired panel's, its stream
         * just opened -- and the list is read again, once for each. */
        const unknown = Object.keys(cs).filter((k) => !(home.catalog || []).some((e) => e.key === k) && !rereadFor.has(k));
        if (unknown.length) {
          for (const k of unknown) rereadFor.add(k);
          load();
          return;
        }
        // Many arrive together: drawn once for them.
        if (!painting) painting = setTimeout(() => { painting = null; if (!disposed) paint(); }, 200);
      });
    }
  }
  const hidden = () => typeof document !== 'undefined' && !!document.hidden;
  const openStream = () => {
    closeStream();
    if (disposed || hidden() || typeof EventSource === 'undefined') return;
    const mine = new EventSource(at('/api/events?ch=core.fleet'));
    es = mine;
    const soon = () => { if (es === mine && !disposed) load(); };
    mine.addEventListener('core.fleet', soon);
    mine.addEventListener('gap', soon);
  };
  const onVisible = () => {
    if (disposed) return;
    if (hidden()) { closeStream(); closeHomeStream(); } else { load(); openStream(); openHomeStream(); }
  };
  if (typeof document !== 'undefined' && document.addEventListener) document.addEventListener('visibilitychange', onVisible);
  // This panel's own line is not on core.fleet: asked again each minute.
  const timer = setInterval(() => { if (!hidden()) load(); }, 60000);
  const cleanup = () => {
    disposed = true;
    closeStream();
    closeHomeStream();
    clearTimeout(painting);
    clearInterval(timer);
    if (typeof document !== 'undefined' && document.removeEventListener) document.removeEventListener('visibilitychange', onVisible);
  };
  if (opts.onCleanup) opts.onCleanup(cleanup);
  else state.cleanup = cleanup;

  await load();
  if (disposed) return;
  openStream();
}

/* --- the Modules page's words (1.170.0; decision 298) ------------------- */

/* A module as a row: on, off, not installed or always on; and what wants
 * a look, amber: off in panel.conf, on and not running, missing what it
 * needs, a question waiting. */
export function moduleWords(m) {
  const parts = [];
  let amber = false;
  const bad = (t) => { parts.push(t); amber = true; };
  const missing = m.missing || [];
  if (m.forced_off) bad('Off in panel.conf');
  else if (!moduleOn(m)) parts.push(missing.length ? 'Not installed' : 'Off');
  else if (!m.available) bad('On, not running');
  else parts.push(m.base ? 'Always on' : 'On');
  if (moduleOn(m) && !m.forced_off && missing.length) bad('needs ' + andList(missing));
  if (m.notice && m.notice.kind === 'wan-access' && moduleOn(m)) bad('asks whether the panel stays reachable from the internet side');
  if (m.notice && m.notice.kind === 'lan-not-restored') bad('its LAN port isn’t fully back the way it was');
  /* The state on its own, for the row's pill (1.171.0, decision 303: no
   * toggles, the state easier to see): green on, grey off, amber when it
   * is not as it says. The rest stays the row's line. */
  const word = parts[0];
  const kind = word === 'On' || word === 'Always on' ? 'on' : word === 'Off' || word === 'Not installed' ? 'off' : 'busy';
  return { title: m.name, hint: parts.join(' \u00b7 '), amber, state: word, kind, rest: parts.slice(1).join(' \u00b7 ') };
}

/* The sentence at the top: the first module wanting a look, then how many
 * of those that can be switched are on. */
export function modulesSentence(mods) {
  if (!mods) return 'Reading the modules\u2026';
  const shown = mods.filter((m) => !m.part_of && !m.hidden);
  if (!shown.length) return 'None installed.';
  const parts = [];
  const look = shown.find((m) => moduleWords(m).amber);
  if (look) {
    const w = moduleWords(look);
    parts.push(look.name + ': ' + w.hint.split(' \u00b7 ').filter((x) => !/^(On|Off|Always on)$/.test(x)).join(', ') + '.');
  }
  const switched = shown.filter((m) => !m.base);
  parts.push(switched.filter(moduleOn).length + ' of ' + switched.length + ' on.');
  return parts.join(' ');
}

export function modulesView(main) {
  /* The new look (1.170.0, decision 298): a heading and a sentence, the
   * modules as rows by the menu's sections, and what each does and asks in
   * its drawer, which follows it; the profiles at the foot. */
  const nLine = el('p', { class: 'hnline moline', text: modulesSentence(null) });
  main.append(el('div', { class: 'hnhead' }, el('h2', { class: 'hntitle', text: 'Modules' }), helpButton('modules'), nLine));

  const admin = can('panel.admin');
  /* By the menu's sections (1.116.0, decision 107), each in its hue:
   * what a module is for is where it is in the menu. A module that is
   * always part of the device says so in its pill. */
  const groups = el('div', { class: 'mogroups' });
  const failed = el('div');
  main.append(failed, groups);
  /* The profiles page stays reachable from here (1.98.0, decision 19). */
  if (can('panel.admin')) main.append(el('p', { class: 'hnold' }, el('a', { href: '#profiles', text: 'Choose what this machine is for\u2026' })));
  // The drawer open on a module: drawn again, from the module as it is now, at every paint.
  let shownMod = null;

  /* Per module, what the page is in the middle of: a disable waiting to
   * be confirmed, and the last thing the broker said. Kept across a
   * repaint so a list arriving does not close the question under the
   * person answering it. */
  const confirming = new Set();
  const notes = new Map();
  /* Removal being asked for (1.94.0): typed name and the settings box,
   * kept across repaints like the disable confirmation. */
  const removing = new Map();
  /* The install or removal running now, or the last one (1.94.0). Polled
   * every second while one runs; the page is repainted as its steps move. */
  let job = null;
  let jobTimer = null;
  let upload = null; // { id, pct, line } while a bundle is being sent
  /* Review, 1.94.0: a poll answered after the page was left started a
   * timer nobody would stop; and every poll repainted the page, taking the
   * cursor out of the Remove box once a second. So: nothing after the page
   * is gone, and a repaint only when the job has changed. */
  let disposed = false;
  let jobSeen = '';
  const pollJob = async (force = false) => {
    let got;
    try {
      got = (await api('/api/modules/job')).job;
    } catch {
      return;
    }
    if (disposed) return;
    job = got;
    const running = job && job.state === 'running';
    if (running && !jobTimer) jobTimer = setInterval(() => pollJob(), 1000);
    if (!running && jobTimer) {
      clearInterval(jobTimer);
      jobTimer = null;
      await loadModules();
      if (disposed) return;
      jobSeen = '';
    }
    const now = JSON.stringify(job);
    if (now === jobSeen && !force) return;
    jobSeen = now;
    paint();
  };
  const busyElsewhere = () => (job && job.state === 'running') || upload;

  const STEP_MARK = { done: '\u2713', running: '\u2026', failed: '\u2717', skipped: '\u2013', pending: '\u00b7' };
  const jobView = (j) => {
    const list = el('ol', { class: 'jobsteps' });
    for (const st of j.steps || []) {
      list.append(el('li', { class: 'jobstep ' + st.state },
        el('span', { class: 'mark', 'aria-hidden': 'true', text: STEP_MARK[st.state] || '' }),
        el('span', { class: 'text', text: st.text }),
        st.detail ? el('span', { class: 'jobdetail', text: st.detail }) : null));
    }
    return list;
  };

  const install = async (m) => {
    notes.delete(m.id);
    try {
      const got = await api('/api/modules/' + encodeURIComponent(m.id) + '/install',
        { method: 'POST', body: { source: 'internet' } });
      if (got.ok === false) notes.set(m.id, { text: got.problem });
    } catch (err) {
      notes.set(m.id, { bad: true, text: String(err.message || err) });
    }
    await pollJob(true);
  };
  const installFile = async (m, file) => {
    notes.delete(m.id);
    upload = { id: m.id, pct: 0 };
    paint();
    try {
      /* The percentage changes in place: a repaint per progress event
       * would rebuild the page under whoever is using it. */
      const got = await uploadFile('/api/modules/' + encodeURIComponent(m.id) + '/bundle', file,
        (sent, total) => {
          upload.pct = total ? Math.round((100 * sent) / total) : 0;
          if (upload.line) upload.line.textContent = uploadText(upload.pct);
        });
      if (got.ok === false) notes.set(m.id, { text: got.problem });
    } catch (err) {
      notes.set(m.id, { bad: true, text: String(err.message || err) });
    }
    upload = null;
    await pollJob(true);
  };
  const uploadText = (pct) => 'Uploading the bundle, ' + pct + '%\u2026';
  const fileButton = (m, label) => {
    const input = el('input', { type: 'file', accept: '.tar.gz,.tgz,application/gzip', class: 'hiddenfile' });
    input.onchange = () => { if (input.files && input.files[0]) installFile(m, input.files[0]); };
    const b = el('button', { class: 'btn quiet', text: label, onclick: () => input.click() });
    if (busyElsewhere()) b.disabled = true;
    return el('span', {}, b, input);
  };

  /* What Router's LAN port becomes when it is switched off (1.96.0,
   * decision 14): asked, not assumed. Kept across repaints. */
  const lanChoice = new Map();

  /* Switching Router on for a device that is not a router (1.97.0): the
   * form, one per row while it is open (routerLanForm; the profiles page
   * uses the same one). Kept across repaints. */
  const lanForms = new Map();
  const openLanForm = (m) => {
    const f = routerLanForm({
      name: m.name,
      repaint: () => paint(),
      gone: () => disposed,
      onEnabled: () => { confirming.delete(m.id); lanForms.delete(m.id); },
      onCancel: () => { confirming.delete(m.id); lanForms.delete(m.id); paint(); },
    });
    lanForms.set(m.id, f);
    confirming.add(m.id);
    notes.delete(m.id);
    f.load();
  };
  const wanQuestion = (m) => {
    const n = m.notice;
    const lanURL = n.lan_addr ? 'https://' + n.lan_addr : 'the LAN address';
    const answer = async (keep) => {
      notes.delete(m.id);
      try {
        const got = await api('/api/modules/router/wan-access', { method: 'POST', body: { keep } });
        if (got.ok === false) notes.set(m.id, { text: got.problem });
        await loadModules();
      } catch (err) {
        notes.set(m.id, { bad: true, text: String(err.message || err) });
      }
      paint();
    };
    const out = [el('div', { class: 'value warn', text: 'The panel and SSH are reachable from the internet side ('
      + (n.wan || 'the WAN') + '), as they were while Router was being switched on.'
      + (n.closing ? '' : ' Should that stay?') })];
    if (n.closing) {
      out.push(el('div', { class: 'value', text: 'Closing it has to be confirmed. The band at the top '
        + 'of the page has the countdown. If nobody confirms it, it stays open and panel asks again.' }));
      return out;
    }
    if (!can('panel.admin')) return out;
    out.push(
      el('div', { class: 'value', text: 'If you close it from the internet side, it closes right away and '
        + 'your connection drops. Reconnect from the LAN, at ' + lanURL + '. From the LAN, you have to '
        + 'confirm it, like any firewall change.' }),
      el('div', { class: 'fwactions' },
        busyButton('Close it', () => answer(false), { class: 'root', busy: 'Closing\u2026' }),
        busyButton('Keep it open', () => answer(true), { busy: 'Saving\u2026' })));
    return out;
  };
  const row = (m) => {
    const detail = el('div', { class: 'detail' });
    for (const [cls, text] of moduleFacts(m, state.modules || [])) detail.append(el('div', { class: cls, text }));

    const note = notes.get(m.id);
    if (note) detail.append(el('div', { class: note.bad ? 'err' : 'value warn', text: note.text }));

    /* This module's job: its steps while it runs, what failed and a way
     * to try again when it failed, a line when it just finished. */
    const mine = job && job.module === m.id && !job.app && !job.disk ? job : null;
    /* An app's job (1.109.0) is the Apps page's, a disk's (1.115.0) the
     * NAS page's: its steps, failure and retry are there. Here only a line
     * while it runs, since it holds up every other install. */
    if (job && (job.app || job.disk) && job.module === m.id && job.state === 'running') {
      detail.append(el('div', { class: 'value', text: job.name + ' is being '
        + ({ install: 'installed', remove: 'removed', update: 'updated', folders: 'moved', move: 'moved',
          format: 'formatted', mount: 'mounted', eject: 'ejected', encrypted: 'set up for encrypted DNS' }[job.action] || 'changed')
        + (job.disk ? ' on the NAS page.' : ' on the Self-hosted page.') }));
    }
    if (upload && upload.id === m.id) {
      upload.line = el('div', { class: 'value', text: uploadText(upload.pct) });
      detail.append(upload.line);
    }
    if (mine && (mine.state === 'running' || mine.state === 'failed')) {
      detail.append(jobView(mine));
      if (mine.state === 'failed') {
        detail.append(el('div', { class: 'err', text: mine.problem || 'It didn’t finish.' }));
        if (admin && mine.action === 'install') {
          detail.append(el('div', { class: 'fwactions' }, mine.source === 'bundle'
            ? fileButton(m, 'Choose the bundle again\u2026')
            : busyButton('Retry', () => install(m), { class: 'root', busy: 'Starting\u2026' })));
        }
      }
    } else if (mine && mine.state === 'done' && Date.now() - Date.parse(mine.finished) < 60000) {
      detail.append(el('div', { class: 'value', text: mine.action === 'install'
        ? m.name + ' was installed and enabled.' : m.name + ' was removed.' }));
    }

    /* The question after Router was switched on from the internet side
     * (1.97.0, decision 17): does the panel stay reachable from there? */
    if (m.notice && m.notice.kind === 'wan-access' && moduleOn(m)) detail.append(...wanQuestion(m));
    /* The LAN set up by a switch on that was undone, not all put back
     * (review, 1.97.0): said, and tried again by switching Router on. */
    if (m.notice && m.notice.kind === 'lan-not-restored') {
      detail.append(el('div', { class: 'value warn', text: 'Switching Router on was undone, but panel couldn’t yet put back '
        + 'everything it changed on the LAN port. The panel log says why. panel tries again when it '
        + 'restarts, or when you switch Router on.' }));
    }

    let control = null;
    // Remove..., beside Enable and Disable rather than in a footer (1.117.0).
    let removeAt = null;
    const missing = (m.missing || []).length > 0;
    if (admin && !m.base && !m.forced_off && missing && !(mine && mine.state === 'running')) {
      /* Not installed: install, from the internet or from a bundle
       * uploaded here (design/appliances.md, decided at 1.93.2). */
      /* On already, and missing what an update added to it (1.116.1:
       * NAS's Samba): installed, and left on. */
      /* Filled only to put right a module that is on and broken; offering
       * one that is off is not the page's main thing (1.117.0: on a base
       * device most rows are off, and every one shouted). */
      const b = busyButton(moduleOn(m) ? 'Install what it needs' : 'Install and enable', () => install(m),
        { class: moduleOn(m) ? 'root' : '', busy: 'Starting\u2026' });
      if (busyElsewhere()) {
        b.disabled = true;
        b.title = 'Another install or removal is running.';
      }
      control = b;
      /* Not beside a failed bundle's "Choose the bundle again...", which
       * does the same thing (seen on the Pi, 1.94.1). */
      /* And only for a module with packages of its own (1.112.0): a
       * bundle is one module's, and Apps' Podman is Containers'. Its apps
       * come from the internet anyway. */
      if (!(mine && mine.state === 'failed' && mine.source === 'bundle') && (m.packages || []).length) {
        detail.append(el('div', { class: 'fwactions' }, fileButton(m, 'Install from a bundle file\u2026'),
          el('span', { class: 'value dim', text: 'for a device without internet' })));
      }
    } else if (admin && !m.base && !m.forced_off && !(mine && mine.state === 'running')) {
      const act = async (enabled, extra = {}) => {
        notes.delete(m.id);
        confirming.delete(m.id);
        try {
          const got = await setModule(m.id, enabled, extra);
          if (got.problem) notes.set(m.id, { text: got.problem });
        } catch (err) {
          notes.set(m.id, { bad: true, text: String(err.message || err) });
        }
        paint();
      };
      const needed = (state.modules || []).some((x) => (x.requires || []).includes(m.id) && moduleOn(x));
      /* Not all put back from last time: Enable asks for the LAN too, and
       * the broker tries putting the old one back first. */
      const notice = m.notice && m.notice.kind === 'lan-not-restored' ? { kind: 'choose-lan' } : (m.notice || null);
      if (!moduleOn(m) && notice && notice.kind === 'choose-lan' && lanForms.has(m.id)) {
        /* Router on a device that is not a router yet (1.97.0, decisions
         * 16-18): which port becomes the LAN, and its address. */
        detail.append(...lanForms.get(m.id).nodes());
      } else if (!moduleOn(m) && notice && notice.kind === 'choose-lan') {
        control = el('button', { class: 'btn', text: 'Enable',
          onclick: () => { openLanForm(m); paint(); } });
      } else if (!moduleOn(m)) {
        // An outline, like Disable (1.117.0): the pill says it is off.
        control = busyButton('Enable', () => act(true), { busy: 'Enabling…' });
      } else if (needed) {
        /* Nothing to press: a module another one needs stays on while that
         * one is (decision 4), and the fact above says which. */
        control = null;
      } else if (confirming.has(m.id) && m.group) {
        /* Router: the consequence, and the question about the LAN port. */
        const chosen = lanChoice.get(m.id) || '';
        const radio = (value, text) => {
          const r = el('input', { type: 'radio', name: 'lan-' + m.id, value });
          r.checked = chosen === value;
          r.onchange = () => { lanChoice.set(m.id, value); paint(); };
          return el('label', { class: 'check' }, r, el('span', { text }));
        };
        const go = busyButton('Disable ' + m.name, () => act(false, { lan: lanChoice.get(m.id) }),
          { class: 'root', busy: 'Disabling…' });
        go.disabled = !chosen;
        detail.append(
          el('div', { class: 'value warn', text: m.effect
            || 'Its page goes away until you enable it again.' }),
          el('div', { class: 'value', text: 'What should the LAN port become?' }),
          el('div', { class: 'fwactions' },
            radio('keep', 'Keep its fixed address, so you can still reach the panel on it'),
            radio('dhcp', 'Get an address by DHCP, like the port of any device that isn’t a router')),
          el('div', { class: 'fwactions' }, go,
            el('button', { class: 'btn quiet', text: 'Cancel',
              onclick: () => { confirming.delete(m.id); lanChoice.delete(m.id); paint(); } })));
      } else if (confirming.has(m.id)) {
        /* The consequence, said before it happens: the broker knows
         * whether the tunnel is up and who is using it. */
        detail.append(
          el('div', { class: 'value warn', text: m.effect
            || 'Its page goes away until you enable it again.' }),
          el('div', { class: 'fwactions' },
            busyButton('Disable ' + m.name, () => act(false),
              { class: 'root', busy: 'Disabling…' }),
            el('button', { class: 'btn quiet', text: 'Cancel',
              onclick: () => { confirming.delete(m.id); paint(); } })));
      } else {
        control = el('button', { class: 'btn', text: 'Disable',
          onclick: () => { confirming.add(m.id); notes.delete(m.id); paint(); } });
      }

      /* Removal, asked for by typing the module's name (1.94.0). It
       * uninstalls only what the panel installed, and keeps the settings
       * unless the box is ticked. */
      /* Router is removed only once it is off (review M4, 1.96.0): its
       * dnsmasq must not go while switching it off could be undone. */
      if (m.packages && m.packages.length && !(m.group && moduleOn(m))) {
        const r = removing.get(m.id);
        if (!r) {
          const b = el('button', { class: 'btn quiet', text: 'Remove\u2026',
            onclick: () => { removing.set(m.id, { typed: '', purge: false }); paint(); } });
          if (busyElsewhere()) b.disabled = true;
          removeAt = b;
        } else {
          const typed = el('input', { type: 'text', value: r.typed, autocomplete: 'off',
            spellcheck: 'false', 'aria-label': 'type ' + m.id + ' to confirm',
            'data-focus': 'remove-' + m.id });
          const purge = el('input', { type: 'checkbox' });
          purge.checked = r.purge;
          const removeBtn = busyButton('Remove ' + m.name, async () => {
            try {
              const got = await api('/api/modules/' + encodeURIComponent(m.id) + '/remove',
                { method: 'POST', body: { confirm: typed.value.trim(), purge: purge.checked } });
              if (got.ok === false) notes.set(m.id, { text: got.problem });
              else removing.delete(m.id);
            } catch (err) {
              notes.set(m.id, { bad: true, text: String(err.message || err) });
            }
            await pollJob(true);
          }, { class: 'danger', busy: 'Starting\u2026' });
          removeBtn.disabled = typed.value.trim() !== m.id;
          typed.oninput = () => { r.typed = typed.value; removeBtn.disabled = typed.value.trim() !== m.id; };
          purge.onchange = () => { r.purge = purge.checked; };
          detail.append(
            el('div', { class: 'value warn', text: 'Removing ' + m.name + ' disables it and uninstalls '
              + 'the packages the panel installed for it (' + m.packages.join(', ')
              + ' and what came with them), unless something else needs them. '
              + 'Type ' + m.id + ' to confirm.' }),
            el('div', { class: 'fwactions' }, typed,
              el('label', { class: 'check' }, purge, el('span', { text: 'Also delete its settings' }))),
            el('div', { class: 'fwactions' }, removeBtn,
              el('button', { class: 'btn quiet', text: 'Cancel',
                onclick: () => { removing.delete(m.id); paint(); } })));
        }
      }
    }

    // In its drawer (1.170.0): what it is, its state, what may be done, and the rest below.
    return el('div', { class: 'nsdrawer modrawer' },
      el('div', { class: 'nsstate' }, el('span', { class: 'value', text: m.summary || '' }), el('span', { class: 'spacer' }), modulePill(m)),
      control || removeAt ? el('div', { class: 'cardacts' }, control, removeAt) : null,
      detail);
  };

  const paint = () => {
    const mods = state.modules || [];
    clear(groups);
    // A part of a group has no row of its own (1.96.0): Router's is theirs.
    /* Nor has a hidden module (1.112.0, decision 80): it is switched,
     * and its packages installed, with the module that needs it. */
    paintNow(mods, mods.filter((x) => !x.part_of && !x.hidden));
  };

  /* The new look's rows: by the menu's sections, the Settings list's
   * names; a row a module, opening its drawer. */
  const openMod = (m) => openDrawer(m.name, (into) => {
    shownMod = { id: m.id, into };
    into.append(row(m));
    return () => { shownMod = null; };
  });
  const paintNow = (mods, shown) => {
    nLine.textContent = modulesSentence(mods);
    const names = { network: 'Network', storage: 'Storage', apps: 'Self-hosted', device: 'This machine' };
    const looksOf = { network: ['globe', 'blue'], storage: ['data', 'green'], apps: ['grid', 'violet'], device: ['server', 'orange'] };
    for (const sec of Object.keys(SECTIONS)) {
      const here = shown.filter((m) => hueOf((m.nav || {}).section) === hueOf(sec))
        .sort((a, b) => Number(Boolean(a.base)) - Number(Boolean(b.base)) || a.name.localeCompare(b.name));
      if (!here.length) continue;
      groups.append(el('section', { class: 'dnsec mosec' }, headTitle(names[sec], looksOf[sec][0], looksOf[sec][1]),
        el('div', { class: 'sllist' }, ...here.map((m) => {
          const w = moduleWords(m);
          return el('button', { type: 'button', class: 'slrow morow', onclick: () => openMod(m) },
            el('span', { class: 'grow' }, el('span', { class: 'slname', text: w.title }),
              w.rest ? el('span', { class: 'slhint amber', text: w.rest }) : null),
            el('span', { class: 'pill mostate ' + w.kind, text: w.state }),
            el('span', { class: 'chev', 'aria-hidden': 'true', text: '\u203a' }));
        }))));
    }
    if (!shown.length) groups.append(el('p', { class: 'dim', text: 'None installed.' }));
    if (!shownMod) return;
    const m = shown.find((x) => x.id === shownMod.id);
    if (!m) { closeDrawer(); return; }
    // Where the cursor was, back again: typing a module's name to remove it.
    const had = typeof document !== 'undefined' && document.activeElement;
    const focusKey = had && had.getAttribute && had.getAttribute('data-focus');
    const caret = focusKey ? had.selectionStart : null;
    clear(shownMod.into).append(row(m));
    if (focusKey && shownMod.into.querySelector) {
      const again = shownMod.into.querySelector('[data-focus="' + focusKey + '"]');
      if (again) {
        again.focus();
        if (caret !== null && again.setSelectionRange) again.setSelectionRange(caret, caret);
      }
    }
  };

  /* A fresh list, not the one the frame fetched: states change under a
   * page, and this is the page about them. */
  loadModules().then(() => {
    clear(failed);
    if (!(state.modules || []).length) {
      failed.append(el('div', { class: 'err', text: 'panel couldn’t read the list of modules.' }));
    }
    paint();
    pollJob();
  });

  /* Another page, or another person, changed one: the list is read again
   * and this page follows it. */
  const off = onEvent('core.modules', () => { loadModules().then(paint); });
  state.cleanup = () => {
    disposed = true;
    off();
    if (jobTimer) clearInterval(jobTimer);
  };
}

/* --- accounts ----------------------------------------------------------- */

/* A second factor (1.152.0, decisions 245-247): set up by each person for
 * their own -- a key shown once, as a QR code and in fours, kept when a
 * code from it comes back -- removed by its owner with a code, or by an
 * administrator for a lost phone. u: the account; opts.mine: it is the
 * one signed in; opts.mayRemove: an administrator may remove it;
 * opts.changed(on): told when it changed. */
export function secondFactorSection(u, opts = {}) {
  const box = el('div', { class: 'tfabox' });
  let on = Boolean(u.totp_enabled);
  const say = (into, text, bad) => into.append(el('p', { class: bad ? 'err' : 'fwhint', text }));
  const post = async (path, body) => {
    const out = await api(path, { method: 'POST', body: body || {} });
    if (out && out.ok === false) throw new Error(out.problem || 'refused');
    return out;
  };
  const changed = (v) => { on = v; if (opts.changed) opts.changed(v); paint(); };
  const codeInput = () => el('input', { type: 'text', inputmode: 'numeric', autocomplete: 'one-time-code',
    placeholder: '123456', 'aria-label': 'Code from the authenticator' });

  const paint = () => {
    clear(box);
    box.append(el('h4', { class: 'tfahead', text: 'Second factor' }));
    if (opts.mine && !on) {
      box.append(el('p', { class: 'value', text: 'None. At home, you sign in with just your password. From outside, through the relay, you need a second factor.' }));
      const msg = el('div');
      box.append(el('div', { class: 'form-row' }, busyButton('Set up a second factor', async () => {
        clear(msg);
        try {
          const got = await post('/api/session/totp');
          const code = codeInput();
          const done = el('div');
          clear(box).append(el('h4', { class: 'tfahead', text: 'Second factor' }),
            el('p', { class: 'value', text: 'Scan this with an authenticator app (on your phone), then type the code it shows.' }),
            el('div', { class: 'tfaqr' }, qrSVG(got.qr, 184, 'QR code for your authenticator')),
            el('p', { class: 'value dim', text: 'Or type the key: ' }, el('span', { class: 'mono tfakey', text: got.key })),
            el('div', { class: 'form-row' },
              el('span', { class: 'field' }, el('label', { class: 'lbl', text: 'code' }), code),
              busyButton('Confirm', async () => {
                clear(done);
                try {
                  await post('/api/session/totp/confirm', { code: codeDigits(code.value) });
                  changed(true);
                  say(box, 'On. Signing in now asks for a code from your authenticator.');
                } catch (err) { say(done, String(err.message || err), true); }
              }, { class: 'primary', busy: 'Checking\u2026' })),
            done,
            el('p', { class: 'value dim', text: 'Nothing is saved until the code is right. If you lose the phone, an administrator can remove it.' }));
        } catch (err) { say(msg, String(err.message || err), true); }
      }, { class: 'primary', busy: 'Making a key\u2026' })), msg);
      return;
    }
    if (opts.mine && on) {
      box.append(el('p', { class: 'value', text: 'On. When you sign in, panel asks for a code from your authenticator app.' }));
      const code = codeInput();
      const msg = el('div');
      box.append(el('div', { class: 'form-row' },
        el('span', { class: 'field' }, el('label', { class: 'lbl', text: 'code, to remove it' }), code),
        busyButton('Remove it', async () => {
          clear(msg);
          try {
            await post('/api/session/totp/remove', { code: codeDigits(code.value) });
            changed(false);
          } catch (err) { say(msg, String(err.message || err), true); }
        }, { class: 'danger', busy: 'Removing\u2026' })), msg);
      return;
    }
    // Somebody else's: said, and an administrator may remove it.
    box.append(el('p', { class: 'value', text: on
      ? 'On. Only they can set it up or remove it. If they lose their phone, you can remove it here.'
      : 'None. They set one up themselves, from their name at the top of the page.' }));
    if (on && opts.mayRemove) {
      const msg = el('div');
      box.append(el('div', { class: 'form-row' }, el('button', { type: 'button', class: 'btn danger',
        text: 'Remove their second factor', onclick: async (e) => {
          if (!e.target.dataset.armed) {
            e.target.dataset.armed = '1';
            e.target.textContent = 'Remove it? They sign in with the password alone until they set up another';
            return;
          }
          try {
            await post('/api/users/' + u.id + '/totp/remove');
            changed(false);
          } catch (err) { say(msg, String(err.message || err), true); }
        } })), msg);
    }
  };
  paint();
  return box;
}

/* Your account (1.152.0): from your name at the top, or Settings on a phone --
 * for every account, which the Accounts page is not. */
export function yourAccountDrawer() {
  const u = state.user || {};
  openDrawer('Your account', (into) => into.append(el('div', { class: 'form-col' },
    el('p', { class: 'value', text: (u.display_name ? u.display_name + ' \u00b7 ' : '') + '@' + u.username }),
    secondFactorSection(u, { mine: true, changed: (v) => { state.user.totp_enabled = v; } }),
    notificationsSection(),
    /* Sign out here too (1.209.0): on a phone the top bar has no room for
     * it beside the initial, and wrapped it onto a line of its own. */
    el('div', { class: 'form-row' }, el('button', { type: 'button', class: 'btn', 'data-key': 'signout', text: 'Sign out',
      onclick: async () => { try { await api('/api/session', { method: 'DELETE' }); } finally { signedOut(); } } })))));
}

/* Notifications (1.205.0, decisions 417-420): where -- the ntfy app on a
 * phone, by a topic panel makes; the panel app (1.214.0); an email address -- and what, of what this
 * account may have; a test; how the last one went. An administrator also
 * sets the mail server. */
export function notificationsSection() {
  const box = el('div', { class: 'tfabox ntfbox' });
  const post = async (path, body) => {
    const out = await api(path, { method: 'POST', body: body || {} });
    if (out && out.ok === false) throw new Error(out.problem || 'refused');
    return out;
  };
  const say = (into, text, bad) => { clear(into); into.append(el('p', { class: bad ? 'err' : 'fwhint', text })); };
  const paint = async () => {
    let n;
    try { n = await api('/api/notify'); } catch (err) {
      clear(box).append(el('h4', { class: 'tfahead', text: 'Notifications' }), el('p', { class: 'err', text: String(err.message || err) }));
      return;
    }
    clear(box).append(el('h4', { class: 'tfahead', text: 'Notifications' }));
    const avail = n.available || [];
    if (!avail.length) {
      box.append(el('p', { class: 'value dim', text: 'Nothing to send you yet: messages are about problems, new devices, asks for more time, and your own bedtime and daily time.' }));
      return;
    }
    // The phone.
    const phone = el('div', { class: 'ntfpart', 'data-key': 'ntfy' });
    phone.append(el('h5', { class: 'ntfsub', text: 'On your phone' }));
    const pmsg = el('div');
    if (!n.ntfy) {
      phone.append(el('p', { class: 'value', text: 'With the free ntfy app (Android and iPhone). Panel makes a private topic for you to subscribe to.' }),
        el('div', { class: 'form-row' }, busyButton('Set up ntfy', async () => {
          try { await post('/api/notify', { ntfy: 'new' }); await paint(); } catch (err) { say(pmsg, String(err.message || err), true); }
        }, { class: 'primary', busy: 'Making a topic\u2026' })), pmsg);
    } else {
      phone.append(el('p', { class: 'value', text: 'In the ntfy app, tap + and subscribe to this topic, or scan the code with the phone\u2019s camera. Keep it to yourself: whoever knows it reads it.' }),
        n.ntfy_qr ? el('div', { class: 'tfaqr' }, qrSVG(n.ntfy_qr, 160, 'QR code for your ntfy topic')) : null,
        el('p', { class: 'value' }, el('span', { class: 'mono tfakey', text: n.ntfy })),
        el('div', { class: 'form-row' },
          el('a', { class: 'btn', href: n.ntfy_url, target: '_blank', rel: 'noopener', text: 'Open on this phone' }),
          busyButton('Stop', async () => {
            try { await post('/api/notify', { ntfy: '' }); await paint(); } catch (err) { say(pmsg, String(err.message || err), true); }
          }, { busy: 'Stopping\u2026' })), pmsg);
    }
    box.append(phone);
    /* The panel app (1.214.0): its phones with notifications on, said by
     * name; on or off for them all. Set up from the app itself. */
    const app = el('div', { class: 'ntfpart', 'data-key': 'app' });
    const amsg = el('div');
    const phones = n.app_phones || [];
    app.append(el('h5', { class: 'ntfsub', text: 'In the panel app' }));
    if (!phones.length) {
      app.append(el('p', { class: 'value dim', text: 'In the panel app on your iPhone, allow notifications when it asks, and they come there too, with buttons to answer.' }));
    } else {
      const c = el('input', { type: 'checkbox', 'aria-label': 'Send to the panel app' });
      c.checked = Boolean(n.app);
      c.addEventListener('change', async () => {
        try { await post('/api/notify', { app: c.checked }); clear(amsg); } catch (err) { say(amsg, String(err.message || err), true); }
      });
      app.append(el('label', { class: 'check ntfevent' }, c,
        el('span', {}, el('span', { class: 'ntflabel', text: 'Send to the panel app' }),
          el('span', { class: 'ntfhint', text: 'On ' + phones.join(', ') + '. Through Expo\u2019s push service and Apple\u2019s.' }))), amsg);
    }
    box.append(app);
    // Email.
    const mail = el('div', { class: 'ntfpart', 'data-key': 'email' });
    const addr = el('input', { type: 'email', value: n.email || '', placeholder: 'you@example.com', 'aria-label': 'Your email address', autocomplete: 'email' });
    const mmsg = el('div');
    mail.append(el('h5', { class: 'ntfsub', text: 'By email' }),
      el('div', { class: 'form-row' }, el('span', { class: 'field' }, el('label', { class: 'lbl', text: 'address' }), addr),
        busyButton('Save', async () => {
          try { await post('/api/notify', { email: addr.value.trim() }); say(mmsg, addr.value.trim() ? 'Saved.' : 'No email.'); } catch (err) { say(mmsg, String(err.message || err), true); }
        }, { busy: 'Saving\u2026' })), mmsg);
    if (!n.email_ready) mail.append(el('p', { class: 'value dim', text: n.smtp ? 'Set up the mail server below first.' : 'An administrator sets up the mail server first.' }));
    box.append(mail);
    // What.
    const what = el('div', { class: 'ntfpart', 'data-key': 'events' });
    const chosen = new Set(n.events || []);
    const wmsg = el('div');
    what.append(el('h5', { class: 'ntfsub', text: 'What to send' }));
    for (const e of avail) {
      const c = el('input', { type: 'checkbox', 'aria-label': e.label });
      c.checked = chosen.has(e.id);
      c.addEventListener('change', async () => {
        if (c.checked) chosen.add(e.id); else chosen.delete(e.id);
        try { await post('/api/notify', { events: [...chosen] }); clear(wmsg); } catch (err) { say(wmsg, String(err.message || err), true); }
      });
      what.append(el('label', { class: 'check ntfevent', 'data-key': e.id }, c,
        el('span', {}, el('span', { class: 'ntflabel', text: e.label }), el('span', { class: 'ntfhint', text: e.hint }))));
    }
    what.append(wmsg);
    if (!n.links) what.append(el('p', { class: 'value dim', text: 'Panel has no name of its own yet (Maintenance, Its name), so messages come without buttons or links.' }));
    box.append(what);
    // A test, and the last.
    const tmsg = el('div');
    if (n.last) {
      const at = hhSeenWords(n.last.at);
      if (n.last.problem) say(tmsg, 'The last one, at ' + at + ', didn\u2019t arrive: ' + n.last.problem, true);
      else say(tmsg, 'The last one went out at ' + at + ': ' + n.last.title);
    }
    box.append(el('div', { class: 'form-row' }, busyButton('Send a test', async () => {
      try { await post('/api/notify/test'); say(tmsg, 'Sent. It should be there within a minute.'); } catch (err) { say(tmsg, String(err.message || err), true); }
    }, { busy: 'Sending\u2026' })), tmsg);
    if (n.smtp) box.append(mailServerPart(n.smtp, post, say, paint));
  };
  paint();
  return box;
}

// The mail server, for an administrator: the household's own provider, by SMTP.
function mailServerPart(m, post, say, paint) {
  const part = el('div', { class: 'ntfpart', 'data-key': 'smtp' });
  const input = (lbl, value, extra = {}) => {
    const i = el('input', Object.assign({ type: 'text', value: value || '', 'aria-label': lbl }, extra));
    return [i, el('span', { class: 'field' }, el('label', { class: 'lbl', text: lbl }), i)];
  };
  const [host, hostF] = input('server', m.host, { placeholder: 'smtp.example.com' });
  const [port, portF] = input('port', m.port ? String(m.port) : '587', { inputmode: 'numeric' });
  const sec = el('select', { 'aria-label': 'how to connect' },
    ...[['starttls', 'STARTTLS (587)'], ['tls', 'TLS (465)'], ['none', 'none']].map(([v, t]) => el('option', { value: v, text: t })));
  sec.value = m.security || 'starttls';
  const [user, userF] = input('username', m.username, { autocomplete: 'off' });
  const [pass, passF] = input('password', '', { type: 'password', autocomplete: 'new-password', placeholder: m.password === 'kept' ? 'kept; type to change' : '' });
  const [from, fromF] = input('from', m.from, { placeholder: 'panel@example.com' });
  const msg = el('div');
  part.append(el('h5', { class: 'ntfsub', text: 'Mail server' }),
    el('p', { class: 'value dim', text: 'Your mail provider\u2019s SMTP settings; for everybody\u2019s email. Gmail and Outlook want an app password.' }),
    el('div', { class: 'form-row' }, hostF, portF, el('span', { class: 'field' }, el('label', { class: 'lbl', text: 'how to connect' }), sec)),
    el('div', { class: 'form-row' }, userF, passF, fromF),
    el('div', { class: 'form-row' }, busyButton('Save the mail server', async () => {
      try {
        await post('/api/notify/smtp', { host: host.value.trim(), port: Number(port.value) || 0, security: sec.value,
          username: user.value.trim(), password: pass.value, from: from.value.trim() });
        await paint();
      } catch (err) { say(msg, String(err.message || err), true); }
    }, { busy: 'Saving\u2026' })), msg);
  return part;
}

/* --- the Accounts page's words (1.170.0; decisions 296-298) -------------- */

/* An account as a row: what they are called, then the name they sign in
 * with, their role, a second factor, disabled (amber), and you. */
export function accountWords(u, myId) {
  const parts = [];
  if (u.display_name) parts.push('@' + u.username);
  parts.push((u.roles || []).join(', ') || 'no role');
  parts.push(u.totp_enabled ? 'two-factor on' : 'no second factor');
  if (u.disabled) parts.push('disabled');
  if (u.id === myId) parts.push('you');
  return { title: u.display_name || u.username, hint: parts.join(' \u00b7 '), amber: Boolean(u.disabled) };
}

/* An account for shares only, as a row: what it is for and what it opens;
 * amber when a panel account has its name. */
export function shareOnlyWords(a, opens, clash) {
  if (clash) return { title: a.name, hint: 'A panel account has this name now, and opens shares with it. Delete this one.', amber: true };
  return { title: a.name, hint: [a.note || null, (opens || []).length ? 'opens ' + opens.join(', ') : 'opens no share yet']
    .filter(Boolean).join(' \u00b7 '), amber: false };
}

/* The sentence at the top: how many sign in (and how many more are
 * disabled), who of them has no second factor, how many open shares only. */
export function accountsSentence(users, shareOnly) {
  if (!users) return 'Reading the accounts\u2026';
  const on = users.filter((u) => !u.disabled);
  const off = users.length - on.length;
  let line = (on.length === 1 ? '1 account signs in' : on.length + ' accounts sign in') + (off ? ', ' + off + ' more ' + (off === 1 ? 'is' : 'are') + ' disabled' : '');
  const without = on.filter((u) => !u.totp_enabled).map((u) => u.display_name || u.username);
  line += without.length ? '; ' + andList(without) + (without.length === 1 ? ' has' : ' have') + ' no second factor.'
    : on.length ? '; every one with a second factor.' : '.';
  const n = (shareOnly || []).length;
  if (n) line += ' ' + (n === 1 ? '1 account opens' : n + ' accounts open') + ' shares only.';
  return line;
}

export async function accountsView(main) {
  /* Declared before the block that fills it: the add action is built
   * only when the account may create one. */
  let addAction = null;
  /* The new look (1.170.0, decisions 296-298): a heading and a sentence,
   * the panel's accounts and those for shares only as two sections, the
   * people at home last; every drawer as before. */
  const nLine = el('p', { class: 'hnline acline', text: accountsSentence(null) });
  const titleGrow = el('div', { class: 'grow' }, el('h2', { class: 'hntitle', text: 'Accounts' }), nLine);
  const titleRow = el('div', { class: 'hnhead' }, titleGrow, helpButton('accounts'));

  /* Shared with other panels (1.113.0, decision 86): said, since a change
   * here is made there too. */
  if (can('core.fleet.read')) {
    api('/api/fleet').then((f) => {
      const with_ = ((f && f.paired) || []).filter((p) => p.share === 'accounts').map((p) => p.name);
      if (!with_.length) return;
      const names = with_.length === 1 ? with_[0] : with_.slice(0, -1).join(', ') + ' and ' + with_[with_.length - 1];
      titleGrow.append(el('p', { class: 'value dim sharednote',
        text: 'Shared with ' + names + '. Change an account here and it changes there too, and the other way round.' }));
    }).catch(() => { /* the page works without it */ });
  }

  const writable = can('core.user.write');
  const table = el('div');
  const msg = el('div');
  /* The add drawer's own message area. See the note where it is used. */
  const addMsg = el('div');
  main.append(msg);

  if (writable) {
    const name = el('input', { type: 'text', autocomplete: 'off' });
    const display = el('input', { type: 'text', autocomplete: 'off' });
    const pw = el('input', { type: 'password', autocomplete: 'new-password' });
    const role = el('select');
    /* The same drawer the rows open, rather than a form above the list.
     *
     * A page that edits in one place and creates in another is two
     * interfaces for one subject. Every other list in the panel adds
     * through the drawer it edits in, and this one had four fields and a
     * button sitting permanently above the accounts they would join.
     */
    const addForm = el('div', { class: 'form-col' },
      addMsg,
      el('div', { class: 'field' }, el('label', { class: 'lbl', text: 'username' }), name),
      el('div', { class: 'field' }, el('label', { class: 'lbl', text: 'display name' }), display),
      el('div', { class: 'field' }, el('label', { class: 'lbl', text: 'password' }), pw),
      el('div', { class: 'field' }, el('label', { class: 'lbl', text: 'role' }), role),
      el('button', {
        class: 'btn primary', text: 'Add account',
        onclick: async () => {
          clear(msg);
          try {
            await api('/api/users', { method: 'POST', body: {
              username: name.value.trim(), display_name: display.value.trim(),
              password: pw.value, roles: [role.value] } });
            name.value = display.value = pw.value = '';
            closeDrawer();
            refresh();
          } catch (err) {
            /* Reported INSIDE the drawer, where the form is. The page's
             * own message strip is behind the scrim, so an error shown
             * there would be invisible to somebody looking at the form
             * that produced it. */
            clear(addMsg).append(el('div', { class: 'err' },
              el('span', { text: err.message }),
              err.hint ? el('span', { class: 'hint', text: err.hint }) : null));
          }
        },
      }));

    /* One button on the page, which opens the same drawer a row does. */
    /* Beside the list's heading, quiet, not a primary fill floating over
     * an empty page.
     *
     * `root` is the colour for the one action a page is FOR. On a page
     * whose job is showing who can sign in, adding is an occasional
     * errand -- and a blue slab above a single row was the loudest thing
     * on the screen by a wide margin.
     */
    /* On the page's own title row. "Operators" under "Accounts" was two
     * headings for one list, and the second pushed the action onto a line
     * of its own where it read as a stray link. */
    addAction = busyButton('Add an account', () => {
      clear(addMsg);
      openDrawer('Add an account', (into) => {
        /* Which kind (1.120.0), when this account may add both: one that
         * signs in to the panel, or one that only opens the NAS's shares. */
        if (!shares.on || !can('nas.manage')) { into.append(addForm); return; }
        const box = el('div');
        const kinds = el('div', { class: 'kindpick', role: 'radiogroup', 'aria-label': 'Which kind of account' });
        const pick = (kind) => {
          for (const b of kinds.children) {
            const on = b.getAttribute('data-kind') === kind;
            b.classList.toggle('on', on);
            b.setAttribute('aria-checked', on ? 'true' : 'false');
          }
          clear(box).append(kind === 'panel' ? addForm : shareOnlyForm(null));
        };
        for (const [kind, label, what] of [['panel', 'Signs in to the panel', 'With a role, which says what it can see and change.'],
          ['share', 'Opens shares only', 'For a TV, a scanner or a guest: the NAS\u2019s shares, nothing else.']]) {
          kinds.append(el('button', { type: 'button', class: 'kind', role: 'radio', 'data-kind': kind,
            onclick: () => pick(kind) }, el('span', { class: 'kindname', text: label }), el('span', { class: 'kindwhat', text: what })));
        }
        into.append(kinds, box);
        pick('panel');
      });
    }, { class: 'quiet' });
    try {
      const { roles } = await api('/api/roles');
      for (const r of roles) role.append(el('option', { value: r.name, text: r.name, title: r.description }));
    } catch { /* leave the select empty; the server will reject an empty role */ }
  }

  /* Accounts for shares only (1.120.0; the operator's answer of 2 October:
   * on this page, one list with two kinds). Kept by this device alone
   * (decision 116), in panel-api's own table; offered while NAS is on, or
   * while there are any. */
  const shares = { on: false, list: [], opens: {} };
  await modulesReady().catch(() => {});
  const nasMod = (state.modules || []).find((m) => m.id === 'nas');
  // Without the module list (no core.module.read), NAS's own permission says it.
  shares.on = can('nas.access') && ((state.modules || []).length ? moduleOn(nasMod) : true);
  if (!addAction && shares.on && can('nas.manage')) {
    addAction = busyButton('Add an account for shares', () => {
      openDrawer('Add an account for shares', (into) => into.append(shareOnlyForm(null)));
    }, { class: 'quiet' });
  }

  /* An account for shares only, added or changed: its own drawer, with
   * the problems said in it. */
  function shareOnlyForm(acct) {
    const said = el('div', { class: 'drawermsg', 'aria-live': 'polite' });
    const fieldOf = (label, input, hint) => el('div', { class: 'field' }, el('label', { class: 'lbl', text: label }), input,
      hint ? el('p', { class: 'hint', text: hint }) : null);
    const note = el('input', { type: 'text', autocomplete: 'off', value: acct ? acct.note || '' : '' });
    const pwA = el('input', { type: 'password', autocomplete: 'new-password' });
    const pwB = el('input', { type: 'password', autocomplete: 'new-password' });
    const pwBad = () => (!pwA.value ? 'Type a password.' : pwA.value !== pwB.value ? 'The two passwords differ.' : '');
    const run = (label, working, fn, cls) => busyButton(label, async () => {
      clear(said);
      try {
        const got = await fn();
        if (got && got.ok === false) {
          said.append(el('div', { class: 'err' }, el('span', { text: got.problem || 'That didn’t work.' })));
          return;
        }
        closeDrawer();
        refresh();
      } catch (err) {
        said.append(el('div', { class: 'err' }, el('span', { text: err.message })));
      }
    }, { busy: working, class: cls });
    const path = '/api/share-accounts';
    if (!acct) {
      const name = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false' });
      return el('div', { class: 'form-col' }, said,
        el('p', { class: 'value dim', text: 'It opens the shares you give it, with this name and password. It can’t '
          + 'sign in to panel. It belongs to this device. You choose the shares on the NAS page, in each share.' }),
        fieldOf('name', name, 'Lower-case letters, digits, - and _, starting with a letter.'),
        fieldOf('what it is for', note, 'Optional: \u201cLiving-room TV\u201d.'),
        fieldOf('password', pwA), fieldOf('password again', pwB),
        run('Add account', 'Adding\u2026', () => (pwBad() ? { ok: false, problem: pwBad() }
          : api(path, { method: 'POST', body: { name: name.value.trim(), note: note.value.trim(), password: pwA.value } })),
        'primary'));
    }
    const one = path + '/' + encodeURIComponent(acct.name);
    return el('div', { class: 'editor' }, said,
      el('p', { class: 'value dim', text: 'Opens the shares you give it, and can’t sign in to panel. '
        + 'You choose the shares on the NAS page, in each share.' }),
      el('div', { class: 'form-row' }, el('span', { class: 'field' }, el('label', { class: 'lbl', text: 'what it is for' }), note),
        run('Save', 'Saving\u2026', () => api(one, { method: 'POST', body: { action: 'note', note: note.value.trim() } }))),
      el('div', { class: 'form-row' }, el('span', { class: 'field' }, el('label', { class: 'lbl', text: 'new password' }), pwA),
        el('span', { class: 'field' }, el('label', { class: 'lbl', text: 'again' }), pwB),
        run('Set password', 'Setting\u2026', () => (pwBad() ? { ok: false, problem: pwBad() }
          : api(one, { method: 'POST', body: { action: 'password', password: pwA.value } })))),
      el('div', { class: 'form-row' }, el('span', { class: 'spacer' }),
        run('Delete', 'Deleting\u2026', () => api(one, { method: 'POST', body: { action: 'remove' } }), 'quiet danger')),
      el('p', { class: 'value dim', text: 'Deleting it ends what it has open, and takes it out of every share.' }));
  }

  // Its drawer, where the reader may change it; null where not.
  const shareOnlyOpener = (a) => (can('nas.manage') ? () => openDrawer(a.name, (into) => into.append(shareOnlyForm(a))) : null);

  main.append(titleRow, table);

  /* An account's drawer (accountOpener): each field applied on its own. */
  function accountOpener(u, refresh) {
    if (!writable) return null;
    const mine = u.id === state.user.id;

    /* The editor.
     *
     * Each field is applied on its own rather than through one Save: they are
     * separate operations on the server with separate permissions and separate
     * audit entries, and pretending otherwise would mean a half-applied Save
     * with no way to say which half. */
    const nameIn = el('input', { type: 'text', value: u.display_name || '', autocomplete: 'off' });
    const pwIn = el('input', { type: 'password', autocomplete: 'new-password' });
    /* The drawer's own messages (1.114.2): the page's were drawn under the
     * drawer's scrim, so "You cannot delete the account you are signed in
     * with" and every other refusal here could not be seen. */
    const dmsg = el('div', { class: 'drawermsg', 'aria-live': 'polite' });

    const body = el('div', { class: 'editor' }, dmsg,
      el('div', { class: 'form-row' },
        el('span', { class: 'field' },
          el('label', { class: 'lbl', text: 'display name' }), nameIn),
        busyButton('Change name', async () => {
          await act(dmsg, refresh, `/api/users/${u.id}/name`,
            { display_name: nameIn.value.trim() }, 'POST', 'Name changed.');
        }, { busy: 'Saving\u2026' })),

      el('div', { class: 'form-row' },
        el('span', { class: 'field' },
          el('label', { class: 'lbl', text: 'new password' }), pwIn),
        busyButton('Set password', async () => {
          if (!pwIn.value) {
            clear(dmsg).append(el('div', { class: 'err' }, el('span', { text: 'Type the new password first.' })));
            return;
          }
          await act(dmsg, refresh, `/api/users/${u.id}/password`, { password: pwIn.value }, 'POST', 'Password set.');
        }, { busy: 'Setting\u2026' })),

      el('p', { class: 'value dim',
        text: mine
          ? 'Changing your own password doesn’t sign you out here.'
          : 'Setting a password here doesn’t sign them out. Disabling the '
            + 'account does.' }));

    /* Disabling and deleting are somebody else's account, never your own: a
     * panel whose last administrator has locked themselves out is one that
     * needs a console. */
    if (!mine) {
      body.append(el('div', { class: 'form-row' },
        el('button', {
          class: 'btn quiet', text: u.disabled ? 'Enable account' : 'Disable account',
          onclick: () => act(dmsg, refresh, `/api/users/${u.id}/disabled`,
            { disabled: !u.disabled }, 'POST', u.disabled ? 'Account enabled.' : 'Account disabled.'),
        }),
        el('span', { class: 'spacer' }),
        el('button', {
          class: 'btn quiet danger', text: 'Delete',
          onclick: () => {
            if (!confirm(`Delete ${u.username}? Their sessions end immediately.`)) return;
            /* `editing.id = null` used to be here, and `editing` has not
             * existed since 1.46.0 -- it was the inline editor's state, and
             * lifting the editor into the drawer removed the object and left
             * this one reference behind.
             *
             * So every Delete threw a ReferenceError on that line and never
             * reached the line below it. The confirmation appeared, the
             * account stayed, and NO REQUEST WAS SENT -- the panel-api log
             * for a press showed nothing at all. Fourth name in this tree
             * left behind by a refactor inside a click handler, after
             * `button`/`fmt` (1.28.1), `clientFails` (1.36.2) and
             * `restartAndWait`/`refresh` (1.71.2, 1.72.4).
             *
             * Closing the drawer is what that line was reaching for: the
             * account it describes is about to stop existing, so leaving its
             * editor open over the list would be describing nothing. */
            closeDrawer();
            act(msg, refresh, `/api/users/${u.id}`, null, 'DELETE');
          },
        })));
    }

    /* SSH access, for an administrator (1.93.0). Loaded when the drawer
     * opens: it asks the broker, and a list of ten accounts should not
     * ask ten times to draw rows. */
    // The second factor (1.152.0): theirs to set up; an administrator may remove it.
    body.append(secondFactorSection(u, { mine, mayRemove: writable, changed: (v) => {
      if (mine) state.user.totp_enabled = v;
      refresh();
    } }));
    /* Asked at home too (1.187.0, decision 376). Off by default: a second
     * factor is needed from outside only (decision 247). */
    if (u.totp_enabled) {
      const homeBox = el('input', { type: 'checkbox' });
      homeBox.checked = Boolean(u.totp_home_ask);
      homeBox.onchange = () => act(dmsg, refresh, `/api/users/${u.id}/totp-home`,
        { ask: homeBox.checked }, 'POST', homeBox.checked
          ? 'Signing in from the home network asks the code too.'
          : 'Signing in from the home network needs the password only.');
      body.append(el('div', { class: 'form-col' },
        el('label', { class: 'setval check' }, homeBox,
          el('span', { text: 'Ask for the code at home too' })),
        el('p', { class: 'fwhint', text: 'Off: at home, the password is enough. From outside, panel always asks for the code.' })));
    }
    const isAdminAcct = (u.roles || []).includes('admin');
    const sshBox = isAdminAcct ? el('div', { class: 'sshbox' }) : null;
    if (sshBox) body.append(sshBox);

    const open = () => {
      openDrawer(u.username, (into) => into.append(body));
      if (sshBox) sshSection(u, sshBox).catch((e) =>
        clear(sshBox).append(el('div', { class: 'err' }, el('span', { text: e.message }))));
    };
    return open;
  }

  async function refresh() {
    const { users } = await api('/api/users');
    if (shares.on) {
      try {
        shares.list = ((await api('/api/share-accounts')) || {}).accounts || [];
      } catch { shares.list = []; }
      // What each opens, from the NAS's own account of its shares; the list works without it.
      try {
        const st = await api('/api/m/nas/state');
        shares.opens = {};
        for (const sh of (st && st.shares) || []) {
          for (const who of Object.keys(sh.access || {})) (shares.opens[who] = shares.opens[who] || []).push(sh.name);
        }
      } catch { /* not said: the rows say "opens no share yet" only when it is known */ }
    }
    const kinds = shares.on || shares.list.length > 0;
    // (Without the NAS and none kept, the list is empty: nothing to count.)
    nLine.textContent = accountsSentence(users, shares.list);
    paintNow(users, kinds);
  }
  /* The sections: a row each, opening its drawer. Drawn again after
   * every change: nothing here is on a timer. */
  function paintNow(users, kinds) {
    const panelNames = new Set(users.map((u) => u.username));
    const nRow = (w, open) => {
      const row = el(open ? 'button' : 'div', { type: open ? 'button' : null, class: 'slrow' + (open ? '' : ' nsstill') },
        el('span', { class: 'grow' }, el('span', { class: 'slname', text: w.title }),
          el('span', { class: 'slhint' + (w.amber ? ' amber' : ''), text: w.hint })),
        open ? el('span', { class: 'chev', 'aria-hidden': 'true', text: '\u203a' }) : null);
      if (open) row.onclick = open;
      return row;
    };
    const signIn = el('section', { class: 'dnsec acpanel' },
      el('div', { class: 'vphead' }, headTitle('Sign in to the panel', 'key', 'blue'), addAction),
      el('div', { class: 'sllist' }, ...users.map((u) => nRow(accountWords(u, state.user.id), accountOpener(u, refresh)))));
    const parts = [signIn];
    if (kinds) {
      parts.push(el('section', { class: 'dnsec acshares' }, headTitle('Open shares only', 'share', 'pink'),
        shares.list.length
          ? el('div', { class: 'sllist' }, ...shares.list.map((a) => nRow(shareOnlyWords(a, shares.opens[a.name], panelNames.has(a.name)),
            shareOnlyOpener(a))))
          : el('p', { class: 'dim', text: 'None yet. A share account opens the NAS\u2019s shares with its own name and password. '
            + 'It can’t sign in to panel.' })));
    }
    clear(table).append(...parts);
    table.className = 'acnow';
  }

  refresh().catch((e) => msg.append(el('div', { class: 'err' }, el('span', { text: e.message }))));
  // Who lives here (1.125.0), below the accounts: some of them sign in, some never do.
  if (can('core.user.read')) await peopleSection(main);
}

/* --- the household page (1.125.0) ----------------------------------------
 *
 * One page for somebody who lives here and does not run the panel
 * (design/appliances.md, decisions 145-151): is everything working, who
 * is at home, and four safe buttons. The household role lands here with
 * no menu; an administrator finds it under Home.
 *
 * The restarts take two taps -- the first says what will happen -- since
 * both take the internet away for a while for everybody at home. The
 * router is offered only once restarting the connection did not help:
 * the server decides which (status.offer), the page draws it. */

const HH_POLL_MS = 15000;
const HH_RESTARTING_POLL_MS = 5000;
const HH_ARM_MS = 8000;
const HH_HOUSE_SHOWN = 4;

// The household role's view of the panel: this page and nothing else.
export function householdOnly() {
  return can('core.household.read') && !can('core.module.read');
}

/* The household role since 1.171.0 (decisions 304-306): its page first and
 * opened at sign-in, the main pages to look at -- whoever has the
 * household page and does not run the panel. An account with the page
 * alone (a role made that way) still has only it (householdOnly). */
export function householdFirst() {
  return can('core.household.read') && can('core.module.read') && !can('panel.admin');
}

// landHere puts a page drawn with no address -- a sign-in, a first load -- where landing says.
function landHere() {
  const to = landing(location.hash);
  if (!to) return;
  state.view = to;
  try { history.replaceState(null, '', '#' + to); } catch { /* the address stays */ }
}

/* Where a sign-in lands: the address asked for, or for the household its page. */
export function landing(hash) {
  const asked = String(hash || '').replace(/^#/, '');
  return !asked && householdFirst() ? 'household' : null;
}

/* A device as one of its own people reads it: "your iPhone". */
export function hhLabels(devices, you) {
  // "your iPhone", but not "your Robin’s laptop": a name already somebody's is said as it is (1.204.0).
  return (devices || []).map((d) => (you && d.label !== 'a device' && !/[\u2019']s\b/.test(d.label) ? 'your ' + d.label : d.label));
}

/* The house's devices, the first few by name and the rest counted. */
export function hhHouseLine(devices) {
  const labels = (devices || []).map((d) => d.label);
  if (labels.length <= HH_HOUSE_SHOWN) return labels.join(', ');
  return labels.slice(0, HH_HOUSE_SHOWN).join(', ') + ' and ' + (labels.length - HH_HOUSE_SHOWN) + ' more';
}

const HH_OFFERS = {
  connection: { label: 'Restart the internet connection', busy: 'Restarting the connection…',
    warn: 'The internet goes away for about 20 seconds while the connection is made again. Tap again to restart it.',
    done: 'The connection was restarted.' },
  router: { label: 'Restart the router', busy: 'Restarting the router…',
    warn: 'Everything at home loses the network for about 2 minutes, wifi too. Tap again to restart the router.',
    done: '' },
};

/* A choice sheet (1.135.3): a question, its choices one under another,
 * and Cancel apart -- the panel app's action sheet, at the bottom of a
 * narrow screen and in the middle of a wide one. Esc and the scrim are
 * Cancel. choices: [{label, run}]; run is called after the sheet closes.
 * Returns the sheet, for a test to press. */
export function chooseSheet({ title, sub, choices, extra }) {
  const prev = document.querySelector && document.querySelector('.choose-scrim');
  if (prev && prev.remove) prev.remove();
  let scrim = null;
  const close = () => {
    if (scrim && scrim.remove) scrim.remove();
    if (typeof document.removeEventListener === 'function') document.removeEventListener('keydown', onKey);
  };
  const onKey = (e) => { if (e.key === 'Escape') close(); };
  const group = el('div', { class: 'choose-group' },
    el('div', { class: 'choose-head' },
      el('div', { class: 'choose-title', text: title }),
      sub ? el('div', { class: 'choose-sub', text: sub }) : null));
  // A choice to make with any of them (1.216.0: "Also pause the iPhone").
  if (extra) group.append(extra);
  for (const c of choices) {
    group.append(el('button', { type: 'button', class: 'choose-item', text: c.label,
      onclick: () => { close(); c.run(); } }));
  }
  const panel = el('div', { class: 'choose', role: 'dialog', 'aria-modal': 'true', 'aria-label': title },
    group, el('button', { type: 'button', class: 'choose-item choose-cancel', text: 'Cancel', onclick: close }));
  scrim = el('div', { class: 'choose-scrim', onclick: (e) => { if (e.target === scrim) close(); } }, panel);
  document.body.append(scrim);
  if (typeof document.addEventListener === 'function') document.addEventListener('keydown', onKey);
  const first = group.querySelector && group.querySelector('.choose-item');
  if (first && first.focus) first.focus();
  return scrim;
}

/* The pauses offered (1.133.0), as the Network page's device drawer
 * offers them: half an hour, an hour, until the next 07:00 by this
 * browser's clock, until resumed (until ''). */
export function hhPauseChoices(now) {
  const seven = new Date(now);
  seven.setHours(7, 0, 0, 0);
  if (seven <= now) seven.setDate(seven.getDate() + 1);
  const iso = (d) => d.toISOString().replace(/\.\d{3}Z$/, 'Z');
  return [
    { label: 'For 30 minutes', until: iso(new Date(now.getTime() + 30 * 60000)) },
    { label: 'For 1 hour', until: iso(new Date(now.getTime() + 60 * 60000)) },
    { label: 'Until 7:00', until: iso(seven) },
    { label: 'Until resumed', until: '' },
  ];
}

// hhMinutes: "45 min", "2 h", "1 h 30 min" (1.141.0).
export function hhMinutes(m) {
  m = Math.max(0, Math.round(m || 0));
  const h = Math.floor(m / 60), r = m % 60;
  if (!h) return r + ' min';
  return r ? h + ' h ' + r + ' min' : h + ' h';
}

/* The house's clock (1.195.0; decision 388): the machine's time zone, which
 * the pause schedules and daily internet time run on. Every "until 7:00"
 * is said in it, so a schedule of 21:00-07:00 reads "until 7:00" from
 * abroad too. '' (not known yet): the browser's own. */
let houseZone = '';
export function setHouseZone(z) { houseZone = z || ''; }

// houseParts is a moment's hour, minute and day in the house's clock (or zone).
export function houseParts(d, zone = houseZone) {
  if (zone) {
    try {
      const f = new Intl.DateTimeFormat('en-GB', { timeZone: zone, year: 'numeric', month: '2-digit', day: '2-digit',
        hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });
      const p = {};
      for (const x of f.formatToParts(d)) p[x.type] = x.value;
      return { h: Number(p.hour) % 24, m: Number(p.minute), day: p.year + '-' + p.month + '-' + p.day };
    } catch { /* a zone the browser doesn’t know: its own */ }
  }
  return { h: d.getHours(), m: d.getMinutes(), day: d.getFullYear() + '-' + String(d.getMonth() + 1).padStart(2, '0') + '-' + String(d.getDate()).padStart(2, '0') };
}

// hhUntilWords: "until 21:30", "until 7:00 tomorrow", "until resumed"; a time in seconds or ISO, in the house's clock.
export function hhUntilWords(until, now = new Date()) {
  if (!until) return 'until resumed';
  const t = new Date(typeof until === 'number' ? until * 1000 : until);
  const tp = houseParts(t);
  const today = houseParts(now).day;
  const tomorrow = houseParts(new Date(now.getTime() + 24 * 3600 * 1000)).day;
  // Midnight is the end of today (1.141.0: a daily allowance used up), not "0:00 tomorrow".
  if (tp.h === 0 && tp.m === 0 && tp.day === tomorrow) return 'until midnight';
  const hm = tp.h + ':' + String(tp.m).padStart(2, '0');
  return 'until ' + hm + (tp.day === today ? '' : ' tomorrow');
}

/* clockNote is what the schedule's drawer says of the clock its times are
 * in (1.195.0): the house's zone, said when it is not the browser's; and a
 * warning when the machine is in UTC and the browser is not -- a machine
 * nobody set, whose 21:00 is not the house's. */
export function clockNote(clock, mine) {
  if (!clock || !clock.zone) return null;
  if (clock.utc && mine && mine !== 'UTC' && mine !== 'Etc/UTC') {
    let there = '';
    try {
      const d = new Date();
      d.setUTCHours(21, 0, 0, 0);
      there = new Intl.DateTimeFormat('en-GB', { timeZone: mine, hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }).format(d);
    } catch { /* none */ }
    return { warn: true, text: 'The panel\u2019s clock is in UTC, not ' + mine + '\u2019s time: 21:00 here is 21:00 UTC'
      + (there ? ', ' + there + ' where you are' : '') + '. An administrator sets the time zone on the Status page, under The machine.' };
  }
  if (mine && mine !== clock.zone) return { warn: false, text: 'The times are the house\u2019s, ' + clock.zone + ' \u2014 not this browser\u2019s (' + mine + ').' };
  return { warn: false, text: 'The times are the house\u2019s: ' + clock.zone + '.' };
}


/* The household page in the new look (1.161.0; decisions 254, 260, 271
 * and 272): the sentence -- how the internet is, then who is paused or has
 * time left -- people as cards with one button each, Everyone, The house,
 * then quiet rows. */

/* hhState is a person's line under their name, and whether it is amber:
 * "Paused \u00b7 until 7:00", "Paused by the schedule, until 7:00", "Time used
 * up, until midnight", "aidenpc paused until 7:00", "On \u00b7 40 min left
 * today", "On". */
export function hhState(who, now = new Date()) {
  const p = who && who.paused;
  if (p && p.allowance) return { text: 'Time used up, ' + hhUntilWords(p.until, now), amber: true };
  if (p && p.schedule) return { text: 'Paused by the schedule, ' + hhUntilWords(p.until, now), amber: true };
  if (p) return { text: 'Paused \u00b7 ' + hhUntilWords(p.until, now) + (p.may_resume ? '' : ', by ' + p.by), amber: true };
  const off = ((who && who.devices) || []).filter((d) => d.paused);
  if (off.length === 1) return { text: off[0].label + ' paused ' + hhUntilWords(off[0].paused.until, now), amber: true };
  if (off.length) return { text: off.length + ' devices paused', amber: true };
  const a = who && who.allowance;
  if (a && a.limit > 0 && !a.no_limit) return { text: 'On \u00b7 ' + hhMinutes(a.left) + ' left today', amber: false };
  return { text: 'On', amber: false };
}

/* hhSentence is the line under the heading: how the internet is, then
 * everyone paused, who is paused, who has time left, ads let through. */
/* withStatus false: without how things are, which the page's card says
 * (1.172.0, decision 309) -- the people's part alone. */
export function hhSentence(data, now = new Date(), withStatus = true) {
  if (!data) return '';
  const out = [];
  const st = data.status;
  if (withStatus && st && st.title) out.push(st.title + '.');
  const pause = (data.pause && data.pause.available) ? data.pause : null;
  if (pause && pause.everyone) out.push('Everyone is paused ' + hhUntilWords(pause.everyone.until, now) + '.');
  for (const x of (pause && pause.people) || []) {
    const name = x.you ? 'You' : x.name;
    const p = x.paused;
    if (p && p.allowance) out.push((x.you ? 'Your' : x.name + '\u2019s') + ' internet time is used up today.');
    else if (p) out.push(name + (x.you ? ' are' : ' is') + ' paused ' + hhUntilWords(p.until, now) + '.');
    else if (x.allowance && x.allowance.limit > 0 && !x.allowance.no_limit) out.push(name + (x.you ? ' have ' : ' has ') + hhMinutes(x.allowance.left) + ' left today.');
  }
  if (data.ads && data.ads.until) out.push('Ads are let through for ' + (data.ads.minutes_left || 1) + ' more minute' + ((data.ads.minutes_left || 1) === 1 ? '' : 's') + '.');
  return out.join(' ');
}

/* hhSeenWords is when someone was last seen (1.204.0): the time today,
 * "yesterday 18:20", else the day and month. */
export function hhSeenWords(unix, now = new Date()) {
  // In the house's clock (1.207.0).
  const t = new Date(unix * 1000);
  const tp = houseParts(t);
  const hm = String(tp.h).padStart(2, '0') + ':' + String(tp.m).padStart(2, '0');
  const day = (p) => Date.UTC(...p.day.split('-').map((x, i) => Number(x) - (i === 1 ? 1 : 0)));
  const days = Math.round((day(houseParts(now)) - day(tp)) / 86400000);
  if (days <= 0) return hm;
  if (days === 1) return 'yesterday ' + hm;
  const [, m, d] = tp.day.split('-').map(Number);
  return d + ' ' + ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'][m - 1];
}

/* hhPageSentence is the line under the heading (1.204.0): who is home,
 * then what is paused or running out -- or that everyone's internet is on. */
export function hhPageSentence(data, now = new Date()) {
  if (!data) return '';
  const names = (data.people || []).map((x) => (x.you ? 'You' : x.name));
  const you = (data.people || []).some((x) => x.you);
  let who = '';
  if (names.length === 1) who = names[0] + (you ? '\u2019re home.' : ' is home.');
  else if (names.length > 1) who = names.slice(0, -1).join(', ') + ' and ' + names[names.length - 1] + ' are home.';
  else if ((data.pause && data.pause.people || []).length) who = 'Nobody is home.';
  const rest = hhSentence(data, now, false);
  const on = data.pause && data.pause.available ? 'Everyone\u2019s internet is on.' : '';
  return [who, rest || on].filter(Boolean).join(' ');
}

export async function householdView(main) {
  const canAct = can('core.household.act');
  let data = null;
  let gone = false;
  let timer = null;
  let armed = '';          // the offer waiting for its second tap
  let armTimer = null;
  let busy = '';           // the action under way
  let backAt = 0;          // when the router should be back, after a restart
  let told = false;

  const head = el('div', { class: 'hhhead hnhead' }); // the heading row, the ? at its end
  const status = el('section', { class: 'hhstatus', 'aria-live': 'polite' });
  const msg = el('div', { class: 'hhmsg', role: 'status' });
  /* People, home and away (1.204.0, decision 416; the operator's
   * "title at home now, but then Aiden it states not home"): every person,
   * in Home and Away, each with where they are and what their internet
   * does on two lines; Pause everyone in the heading's row; the shared
   * devices; then the house's tools as tiles. */
  const home = el('div', { class: 'hhpeople' });
  const everyoneSlot = el('div', { class: 'hheveryone' });
  const actions = el('div', { class: 'hhquiet' });
  main.append(el('div', { class: 'hn hhnew' }, head, status, msg,
    el('section', { class: 'dnsec hhsec' }, el('div', { class: 'hhsechead' }, headTitle('People', 'people', 'teal'), everyoneSlot), home),
    el('section', { class: 'dnsec hhsec' }, headTitle('Around the house', 'sliders', 'grey'), actions)));

  const say = (text, bad) => {
    clear(msg);
    if (text) msg.append(el('div', { class: bad ? 'err' : 'ok-note' }, el('span', { text })));
  };

  async function act(action, body) {
    const out = await api('/api/household/' + action, { method: 'POST', body: body || {} });
    if (!out || !out.ok) throw new Error((out && out.problem) || 'That didn’t work.');
    return out;
  }

  // A restart: the first tap arms it and says what happens, the second does it.
  function restartButton(offer, cls) {
    const o = HH_OFFERS[offer];
    const isArmed = armed === offer;
    const b = el('button', { type: 'button', class: 'btn hhbtn ' + (cls || '') + (isArmed ? ' armed' : ''),
      text: busy === offer ? o.busy : isArmed ? 'Yes, ' + o.label.charAt(0).toLowerCase() + o.label.slice(1) : o.label,
      disabled: !!busy });
    b.onclick = async () => {
      if (armed !== offer) {
        armed = offer;
        clearTimeout(armTimer);
        armTimer = setTimeout(() => { armed = ''; paint(); }, HH_ARM_MS);
        say(o.warn);
        paint();
        return;
      }
      clearTimeout(armTimer);
      armed = '';
      busy = offer;
      say('');
      paint();
      try {
        const out = await act(offer);
        if (offer === 'router') {
          backAt = Date.now() + 1000 * (out.back_in_seconds || 120);
          followRestart('the router');
        } else {
          say(o.done);
        }
      } catch (err) {
        say(err.message, true);
      } finally {
        busy = '';
        await load();
      }
    };
    return b;
  }

  function paintStatus() {
    clear(status);
    const well = !!(data && data.status && data.status.state === 'well');
    const restarting = backAt && Date.now() < backAt + 5 * 60 * 1000 && !well;
    let st = (data && data.status) || { state: 'unknown', title: 'Looking…', sub: '' };
    if (restarting) {
      const left = Math.max(0, Math.round((backAt - Date.now()) / 1000));
      st = { state: 'restarting', title: 'The router is restarting',
        sub: left > 0 ? 'Back in about ' + (left > 60 ? Math.ceil(left / 60) + ' minutes' : left + ' seconds')
          : 'Nearly back. This page carries on when it is.' };
    } else if (backAt && well) {
      backAt = 0;
    }
    /* One line when all is well (1.204.0): what was a hero card is the
     * page's least news. It opens the checks, where they are sent. */
    const quiet = st.state === 'well' && !restarting;
    const checks = data && Array.isArray(data.checks) ? data.checks : null;
    const bad = checks ? checks.filter((c) => !c.ok).length : 0;
    status.className = 'hhstatus ' + st.state + (quiet ? ' quiet' : '');
    const mark = st.state === 'well' ? '✓' : st.state === 'restarting' ? '↻' : '!';
    const sub = quiet && checks && !checks.length ? 'Not checked yet' : st.sub;
    const inner = [el('div', { class: 'hhmark', 'aria-hidden': 'true', text: mark }),
      el('div', { class: 'hhwords' },
        el('h3', { class: 'hhtitle', text: st.title }),
        sub ? el('p', { class: 'hhsub', text: sub }) : null)];
    // Quiet, it is a button to the checks for who is sent them.
    if (quiet && checks) status.append(el('button', { type: 'button', class: 'hhstatusbtn', 'data-key': 'checks', onclick: openChecks }, ...inner));
    else status.append(...inner);
    if (canAct && !restarting && st.offer && HH_OFFERS[st.offer]) {
      status.append(el('div', { class: 'hhoffer' }, restartButton(st.offer, 'primary')));
    }
    // Something wrong: the checks one tap away, as the quiet line is.
    if (!quiet && !restarting && checks) {
      status.append(el('div', { class: 'hhoffer' }, el('button', { type: 'button', class: 'btn quiet', 'data-key': 'checks',
        text: 'See the checks' + (bad ? ' \u00b7 ' + bad + (bad === 1 ? ' problem' : ' problems') : ''), onclick: openChecks })));
    }
  }

  const HH_AREAS = [['internet', 'The internet'], ['cables', 'Cables'], ['machine', 'This machine']];
  /* Every check with its figures (1.144.0, decision 212), for who may
   * read the machine's state -- the page says so only when it sends them. */
  function checksCard(checks) {
    const card = el('section', { class: 'panelcard hhchecks' });
    if (!checks.length) card.append(el('p', { class: 'dim', text: 'Not checked yet. The first check is within half a minute.' }));
    for (const [area, title] of HH_AREAS) {
      const here = checks.filter((c) => c.area === area);
      if (!here.length) continue;
      card.append(el('h3', { class: 'hhcardtitle', text: title }));
      for (const c of here) {
        card.append(el('div', { class: 'hhcheck' + (c.ok ? '' : ' ' + (c.level || 'warn')) },
          el('span', { class: 'hhcheckmark', 'aria-hidden': 'true', text: c.ok ? '✓' : '!' }),
          el('div', { class: 'hhcheckwords' },
            el('span', { class: 'hhcheckname', text: c.name }),
            el('span', { class: 'hhcheckfig', text: c.ok ? (c.figure || 'not measured yet') : c.title + ' · ' + c.figure }))));
      }
    }
    return card;
  }

  /* At home now, with each person's pause (1.136.0; decisions 189-192):
   * a person paused, or one of their devices, has an amber ring on their
   * initial and an amber line under their name -- "Internet paused until
   * 21:30", "aidenpc paused until 7:00", "2 devices paused". A paused
   * person who is not home is listed too, "Not home", so the pause can be
   * lifted. Where this panel can pause and the reader may act, a person
   * -- and The house -- opens a drawer to pause or resume them, or one of
   * their devices (pauseDrawer). */
  const pausing = () => canAct && data && data.pause && data.pause.available;
  const pausedLine = (who, devices) => {
    // By a schedule (1.140.0), or the daily internet time used up (1.141.0): said so.
    const how = (p) => (p && p.schedule ? ' by schedule ' : ' ');
    if (who && who.paused && who.paused.allowance) return 'Internet time used up, paused ' + hhUntilWords(who.paused.until);
    if (who && who.paused) return 'Internet paused' + how(who.paused) + hhUntilWords(who.paused.until);
    const off = (devices || []).filter((d) => d.paused);
    if (off.length === 1 && off[0].paused.allowance) return off[0].label + '’s time used up, paused ' + hhUntilWords(off[0].paused.until);
    if (off.length === 1) return off[0].label + ' paused' + how(off[0].paused) + hhUntilWords(off[0].paused.until);
    return off.length ? off.length + ' devices paused' : '';
  };
  /* The pause drawer (1.136.0, decision 190): a person -- all their
   * devices at once, then each device -- or the house's devices. A row
   * is "On" and Pause…, which asks how long in a sheet; or the amber badge
   * and Resume where the reader may lift it (who paused, or an
   * administrator); "Paused with Aiden" for a device paused with its
   * person. Painted again from each reading while it is open. */
  let drawerFor = null;   // {person: id} or {house: true}, while its drawer is open
  let drawerBody = null;
  const press = async (body, done) => {
    try { await act('pause', body); say(done); } catch (err) { say(err.message, true); }
    await load();
  };
  /* Pausing, how long (a sheet): for a person, their devices but those
   * left out of their rules (1.216.0), each offered as an extra --
   * "Also pause the iPhone", unticked. */
  const personPauseSheet = (body, whose, person) => {
    const who = person && body.person ? ((data.pause && data.pause.people) || []).find((x) => x.id === body.person) : null;
    const free = who ? (who.devices || []).filter((d) => d.free) : [];
    const ticks = free.map((d) => {
      const box = el('input', { type: 'checkbox', value: d.mac });
      return { d, box, row: el('label', { class: 'choose-extra' }, box,
        el('span', {}, el('span', { text: 'Also pause the ' + d.label }),
          el('span', { class: 'choose-sub', text: d.phone ? 'It may just switch to mobile data.' : 'It isn’t limited with ' + (whose === 'you' ? 'you' : whose) + '.' }))) };
    });
    const mine = who ? (who.devices || []).filter((d) => !d.free).map((d) => d.label) : [];
    chooseSheet({
      title: 'Pause ' + (whose === 'you' ? 'your' : whose === 'everyone' ? 'everyone\u2019s' : whose + '\u2019s') + ' internet?',
      sub: whose === 'everyone' ? 'Every device at home, yours too. They still reach each other and this panel.'
        : person ? (free.length && mine.length ? 'The ' + andList(mine) : (whose === 'you' ? 'All your devices' : 'All ' + whose + '\u2019s devices'))
          + ', and any given to ' + (whose === 'you' ? 'you' : 'them') + ' while it lasts. They still reach home.'
          : 'It reaches the other devices at home, not the internet.',
      extra: ticks.length ? el('div', { class: 'choose-extras' }, ...ticks.map((t) => t.row)) : null,
      choices: hhPauseChoices(new Date()).map((c) => ({ label: c.label,
        run: () => {
          const also = ticks.filter((t) => t.box.checked).map((t) => t.d.mac);
          press(Object.assign({}, body, { until: c.until }, also.length ? { also } : {}), 'The internet is paused for ' + whose + ' ' + hhUntilWords(c.until) + '.');
        } })),
    });
  };
  const pauseRow = ({ name, sub, paused, withWho, body, whose, person, schedule, scheduleOf, allowance }) => {
    const label = el('div', { class: 'hhprow-name' }, el('span', { class: 'hhprow-label', text: name }));
    const by = paused && paused.allowance ? 'Daily internet time used up'
      : paused && paused.schedule ? 'By the schedule'
      : paused && paused.by && paused.by !== data.you ? 'Paused by ' + paused.by : '';
    const note = withWho ? '' : by || sub || '';
    if (note) label.append(el('span', { class: 'hhprow-sub', text: note }));
    /* A device's own schedule (1.140.0) and daily internet time (1.141.0):
     * said under it, and opened from there. */
    const rules = [hasTimes(schedule) ? 'Schedule: ' + scheduleSummary(schedule) : '', hasAllowance(allowance) ? allowanceSummary(allowance) : ''].filter(Boolean);
    if (scheduleOf && (rules.length || (schedule && schedule.may_edit))) {
      label.append(el('button', { type: 'button', class: 'hhschedlink',
        text: rules.length ? rules.join(' · ') : 'Add a schedule or daily time',
        onclick: () => { drawerFor = Object.assign({}, drawerFor, { device: scheduleOf }); paintDrawer(); } }));
    }
    const r = el('div', { class: 'hhprow' + (person ? ' person' : '') }, label);
    const state = el('div', { class: 'hhprow-state' });
    if (withWho) {
      state.append(el('span', { class: 'pbadge', text: 'Paused with ' + withWho }));
    } else if (paused) {
      state.append(el('span', { class: 'pbadge', text: 'Paused ' + hhUntilWords(paused.until) }));
      if (paused.allowance && allowance && allowance.may_edit) {
        state.append(el('button', { type: 'button', class: 'presume', text: 'More time\u2026',
          onclick: () => moreSheet(body, allowance, whose) }));
      } else if (paused.schedule && schedule && schedule.may_edit) {
        state.append(el('button', { type: 'button', class: 'presume', text: 'Allow more time\u2026',
          onclick: () => allowSheet(body, schedule, whose) }));
      } else if (paused.may_resume) {
        state.append(el('button', { type: 'button', class: 'presume', text: 'Unpause',
          onclick: (e) => { if (e && e.target) e.target.disabled = true; press(Object.assign({}, body, { resume: true }), 'The internet is back on for ' + whose + '.'); } }));
      }
    } else {
      // Pause… only for who may act (1.176.0: the drawer opens to look, too).
      state.append(el('span', { class: 'pon', text: 'On' }));
      if (pausing()) state.append(el('button', { type: 'button', class: 'ppauselink', text: 'Pause…',
          onclick: () => personPauseSheet(body, whose, person) }));
    }
    r.append(state);
    return r;
  };
  /* Pause schedules (1.140.0; decisions 201-204): the times a person's or
   * a device's internet is paused each week, school days' and the
   * weekend's, with the exceptions -- allowed for a while, no schedule
   * today. Shown and edited in the drawer. */
  const hasTimes = (v) => Boolean(v && ((v.school || []).length || (v.weekend || []).length));
  const timesText = (ws) => (ws || []).map((w) => w.from + '\u2013' + w.to).join(', ');
  /* The same times twice said once (1.216.0, as the app since 0.17.1):
   * "21:30–09:00 every day", else each named. */
  const scheduleSummary = (v) => {
    const a = timesText(v.school);
    const b = timesText(v.weekend);
    if (a && a === b) return a + ' every day';
    return [a ? 'school days ' + a : '', b ? 'weekends ' + b : ''].filter(Boolean).join('; ');
  };
  const hhWhen = (unix) => {
    // In the house's clock (1.207.0), as the schedules are.
    const t = new Date(unix * 1000);
    const now = new Date();
    const tp = houseParts(t);
    const hm = tp.h + ':' + String(tp.m).padStart(2, '0');
    if (tp.day === houseParts(now).day) return hm;
    if (tp.day === houseParts(new Date(now.getTime() + 86400000)).day) return hm + ' tomorrow';
    const [y, m, d] = tp.day.split('-').map(Number);
    return ['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday'][new Date(Date.UTC(y, m - 1, d)).getUTCDay()] + ' ' + hm;
  };
  const except = async (target, body, done) => {
    try { await act('schedule-except', Object.assign({}, target, body)); say(done); } catch (err) { say(err.message, true); }
    await load();
  };
  function allowSheet(target, v, whose) {
    const end = v.until ? hhWhen(v.until) : '';
    chooseSheet({
      title: 'Allow ' + (whose === 'you' ? 'yourself' : whose) + ' online?',
      sub: 'The schedule pauses ' + (whose === 'you' ? 'you' : 'it') + (end ? ' until ' + end : '') + '. After this, it does again.',
      choices: [
        // 15 minutes first, as the app's since 0.18.2 (1.225.2; the operator: "Why doesn't the web have the option of 15 minutes").
        { label: 'For 15 minutes', run: () => except(target, { kind: 'allow', minutes: 15 }, 'Allowed for 15 minutes.') },
        { label: 'For 30 minutes', run: () => except(target, { kind: 'allow', minutes: 30 }, 'Allowed for 30 minutes.') },
        { label: 'For 1 hour', run: () => except(target, { kind: 'allow', minutes: 60 }, 'Allowed for 1 hour.') },
        { label: end ? 'Until ' + end : 'Until it ends', run: () => except(target, { kind: 'allow', minutes: 0 }, 'Allowed until the schedule\u2019s time ends.') },
        { label: 'No schedule today', run: () => except(target, { kind: 'dayoff' }, 'No schedule today.') },
      ],
    });
  }
  function scheduleCard(v, target, label, rowShows) {
    const card = el('div', { class: 'hhsched' }, el('div', { class: 'hhschedhead', text: 'Schedule' }));
    if (!v) return card;
    const line = el('div', { class: 'hhschedstate' });
    if (v.paused && rowShows) {
      // Said, with Allow…, on the row above.
    } else if (v.paused) {
      line.append(el('span', { class: 'pbadge', text: 'Paused by schedule ' + (v.until ? 'until ' + hhWhen(v.until) : '') }));
      if (v.may_edit) line.append(el('button', { type: 'button', class: 'presume', text: 'Allow more time\u2026', onclick: () => allowSheet(target, v, label) }));
    } else if (v.allowed_until) {
      line.append(el('span', { class: 'hhschednote', text: 'Allowed until ' + hhWhen(v.allowed_until) + ', over the schedule' }));
      if (v.may_edit) line.append(el('button', { type: 'button', class: 'ppauselink', text: 'Follow the schedule',
        onclick: () => except(target, { kind: 'clear' }, 'The schedule is followed again.') }));
    } else if (v.day_off) {
      line.append(el('span', { class: 'hhschednote', text: 'No schedule today' }));
      if (v.may_edit) line.append(el('button', { type: 'button', class: 'ppauselink', text: 'Follow the schedule',
        onclick: () => except(target, { kind: 'clear' }, 'The schedule is followed again.') }));
    } else if (v.next) {
      line.append(el('span', { class: 'hhschednote', text: 'Next pause at ' + hhWhen(v.next) }));
    }
    if (line.children.length) card.append(line);
    if (hasTimes(v)) {
      card.append(el('div', { class: 'hhschedrow' }, el('span', { class: 'hhschedset', text: 'School days' }),
        el('span', { text: timesText(v.school) || 'No times' })),
      el('div', { class: 'hhschedrow' }, el('span', { class: 'hhschedset', text: 'Weekend' }),
        el('span', { text: timesText(v.weekend) || 'No times' })));
      if (v.by) card.append(el('p', { class: 'dim hhschedby', text: 'Set by ' + (v.by === data.you ? 'you' : v.by) }));
    } else {
      card.append(el('p', { class: 'dim hhschedby', text: 'No schedule. It’s only paused when someone pauses it.' }));
    }
    if (v.may_edit) {
      card.append(el('div', { class: 'cardacts' }, el('button', { type: 'button', class: 'btn quiet hhbtn',
        text: hasTimes(v) ? 'Change the schedule' : 'Set a schedule',
        onclick: () => {
          drawerFor = Object.assign({}, drawerFor, { edit: { target, label,
            school: (v.school || []).map((w) => ({ ...w })), weekend: (v.weekend || []).map((w) => ({ ...w })) } });
          paintDrawer();
        } })));
    }
    return card;
  }
  /* The daily internet time (1.141.0; decisions 205-208): minutes a
   * day, school days' and the weekend's, for a person or a device; how
   * much is left today; more time, or no limit today. */
  const hasAllowance = (v) => Boolean(v && (v.school > 0 || v.weekend > 0));
  const amountWords = (m) => (m > 0 ? hhMinutes(m) : 'No limit');
  const allowanceSummary = (v) => 'Daily: ' + (v.school === v.weekend ? hhMinutes(v.school) : amountWords(v.school) + ' / ' + amountWords(v.weekend));
  /* hhRules are a person's schedules and daily time, said (1.204.1): their
   * own, then each of their devices' -- "PC: Schedule: 21:00–07:00". A
   * person can have times on their PC only, not their phone, and the page
   * said "None set": it read the person's own alone. */
  const hhRules = (x) => {
    const said = (v, a) => [hasTimes(v) ? 'Schedule: ' + scheduleSummary(v) : '', hasAllowance(a) ? allowanceSummary(a) : ''].filter(Boolean).join(' \u00b7 ');
    const out = [];
    const own = said(x && x.schedule, x && x.allowance);
    if (own) out.push(own);
    for (const d of (x && x.devices) || []) {
      const r = said(d.schedule, d.allowance);
      if (r) out.push((d.label || 'a device') + ': ' + r);
    }
    return out;
  };

  const extra = async (target, body, done) => {
    try { await act('allowance-extra', Object.assign({}, target, body)); say(done); } catch (err) { say(err.message, true); }
    await load();
  };
  function moreSheet(target, v, whose) {
    chooseSheet({
      title: 'More internet time for ' + (whose === 'you' ? 'yourself' : whose) + '?',
      sub: v.out ? 'Today\u2019s time is used up.' : hhMinutes(v.left) + ' left today.',
      choices: [
        { label: '15 more minutes', run: () => extra(target, { kind: 'add', minutes: 15 }, '15 more minutes today.') },
        { label: '30 more minutes', run: () => extra(target, { kind: 'add', minutes: 30 }, '30 more minutes today.') },
        { label: '1 more hour', run: () => extra(target, { kind: 'add', minutes: 60 }, '1 more hour today.') },
        { label: 'No limit today', run: () => extra(target, { kind: 'nolimit' }, 'No limit today.') },
      ],
    });
  }
  function allowanceCard(v, target, label, rowShows) {
    const card = el('div', { class: 'hhsched' }, el('div', { class: 'hhschedhead', text: 'Daily internet time' }));
    if (!v) return card;
    const set = hasAllowance(v);
    const line = el('div', { class: 'hhschedstate' });
    const more = () => el('button', { type: 'button', class: 'ppauselink', text: 'More time\u2026', onclick: () => moreSheet(target, v, label) });
    if (v.out && rowShows) {
      // Said, with More time…, on the row above.
    } else if (v.out) {
      line.append(el('span', { class: 'pbadge', text: 'Used up, paused ' + hhUntilWords(v.until) }));
      if (v.may_edit) line.append(el('button', { type: 'button', class: 'presume', text: 'More time\u2026', onclick: () => moreSheet(target, v, label) }));
    } else if (v.no_limit) {
      line.append(el('span', { class: 'hhschednote', text: 'No limit today' }));
      if (v.may_edit) line.append(el('button', { type: 'button', class: 'ppauselink', text: 'Back to the set time',
        onclick: () => extra(target, { kind: 'clear' }, 'Today\u2019s time is as set again.') }));
    } else if (v.limit > 0) {
      line.append(el('span', { class: 'hhschednote', text: hhMinutes(v.left) + ' left today' + (v.extra ? ', ' + hhMinutes(v.extra) + ' given' : '') }));
      if (v.may_edit) line.append(more());
    }
    if (line.children.length) card.append(line);
    if (set) {
      card.append(el('div', { class: 'hhschedrow' }, el('span', { class: 'hhschedset', text: 'School days' }), el('span', { text: amountWords(v.school) })),
        el('div', { class: 'hhschedrow' }, el('span', { class: 'hhschedset', text: 'Weekend' }), el('span', { text: amountWords(v.weekend) })),
        el('div', { class: 'hhschedrow' }, el('span', { class: 'hhschedset', text: 'Used today' }), el('span', { text: v.used > 0 ? hhMinutes(v.used) : 'None yet' })));
      if (v.by) card.append(el('p', { class: 'dim hhschedby', text: 'Set by ' + (v.by === data.you ? 'you' : v.by) + '. A minute counts when a device is in use, not idling.' }));
    } else {
      card.append(el('p', { class: 'dim hhschedby', text: 'No limit, as much as the schedule allows.' }));
    }
    if (v.may_edit) {
      card.append(el('div', { class: 'cardacts' }, el('button', { type: 'button', class: 'btn quiet hhbtn',
        text: set ? 'Change the daily time' : 'Set a daily time',
        onclick: () => {
          drawerFor = Object.assign({}, drawerFor, { edit: { kind: 'allowance', target, label, school: v.school || 0, weekend: v.weekend || 0 } });
          paintDrawer();
        } })));
    }
    return card;
  }
  const HH_AMOUNTS = [0, 30, 45, 60, 90, 120, 150, 180, 240, 300, 360, 480];
  function allowanceEditor(ed) {
    const box = el('div', { class: 'hhschededit' });
    box.append(el('p', { class: 'dim', text: 'How long a day ' + (ed.label === 'you' ? 'you are' : ed.label + ' is') + ' online. '
      + 'A minute counts when a device sends something to the internet, not when it’s idle. '
      + (ed.target.person ? 'All ' + (ed.label === 'you' ? 'your' : 'their') + ' devices share it. A minute on two devices at the same time counts once. ' : '')
      + 'When it’s used up, the internet is paused until midnight.' }));
    const pick = (key, title) => {
      const sel = el('select', { class: 'hhamount', 'aria-label': title });
      const amounts = HH_AMOUNTS.includes(ed[key]) ? HH_AMOUNTS : [...HH_AMOUNTS, ed[key]].sort((a, b) => a - b);
      for (const m of amounts) sel.append(el('option', { value: String(m), text: amountWords(m) }));
      sel.value = String(ed[key]);
      sel.addEventListener('change', () => { ed[key] = Number(sel.value) || 0; });
      return el('div', { class: 'hhschedgroup' }, el('div', { class: 'hhschedhead', text: title }), sel);
    };
    box.append(pick('school', 'School days'), pick('weekend', 'Weekend'));
    const save = busyButton('Save', async () => {
      try {
        await act('allowance', Object.assign({}, ed.target, { school: ed.school, weekend: ed.weekend }));
        say(ed.school || ed.weekend ? 'The daily time for ' + ed.label + ' is saved.' : 'The daily time for ' + ed.label + ' is taken away.');
        drawerFor = Object.assign({}, drawerFor, { edit: null });
        await load();
      } catch (err) { say(err.message, true); }
    }, { class: 'primary', busy: 'Saving\u2026' });
    box.append(el('div', { class: 'cardacts' }, save,
      el('button', { type: 'button', class: 'btn quiet', text: 'Cancel', onclick: () => { drawerFor = Object.assign({}, drawerFor, { edit: null }); paintDrawer(); } })));
    return box;
  }
  function scheduleEditor(ed) {
    const box = el('div', { class: 'hhschededit' });
    // Its own changes paint it again; the page reading again does not.
    const repaint = () => { drawerFor.editing = null; paintDrawer(); };
    box.append(el('p', { class: 'dim', text: 'School days are Monday to Friday, and the nights before them, Sunday to Thursday. '
      + 'The weekend is Saturday and Sunday, and Friday and Saturday nights. A time past midnight, like 21:00\u201307:00, '
      + 'goes with the morning it ends on.' }));
    // The clock the times are in (1.195.0).
    const cn = clockNote(data && data.clock, (() => { try { return Intl.DateTimeFormat().resolvedOptions().timeZone || ''; } catch { return ''; } })());
    if (cn) box.append(cn.warn ? el('div', { class: 'err' }, el('span', { text: cn.text })) : el('p', { class: 'dim', text: cn.text }));
    const group = (key, title, fresh) => {
      const g = el('div', { class: 'hhschedgroup' }, el('div', { class: 'hhschedhead', text: title }));
      ed[key].forEach((w, i) => {
        const from = el('input', { type: 'time', value: w.from, 'aria-label': title + ', from' });
        const to = el('input', { type: 'time', value: w.to, 'aria-label': title + ', to' });
        from.addEventListener('input', () => { w.from = from.value; });
        to.addEventListener('input', () => { w.to = to.value; });
        g.append(el('div', { class: 'hhschedtime' }, from, el('span', { text: '\u2013' }), to,
          el('button', { type: 'button', class: 'hhschedx', text: '\u2715', 'aria-label': 'Remove this time',
            onclick: () => { ed[key].splice(i, 1); repaint(); } })));
      });
      if (!ed[key].length) g.append(el('p', { class: 'dim', text: 'No times.' }));
      if (ed[key].length < 8) {
        g.append(el('button', { type: 'button', class: 'ppauselink', text: '+ Add a time',
          onclick: () => { ed[key].push({ ...fresh(ed[key].length) }); repaint(); } }));
      }
      return g;
    };
    box.append(group('school', 'School days', (n) => (n ? { from: '08:30', to: '15:00' } : { from: '21:00', to: '07:00' })),
      group('weekend', 'Weekend', () => ({ from: '22:30', to: '09:00' })));
    const save = busyButton('Save', async () => {
      try {
        await act('schedule', Object.assign({}, ed.target, { school: ed.school, weekend: ed.weekend }));
        say(hasTimes(ed) ? 'The schedule for ' + ed.label + ' is saved.' : 'The schedule for ' + ed.label + ' is taken away.');
        drawerFor = Object.assign({}, drawerFor, { edit: null });
        await load();
      } catch (err) { say(err.message, true); }
    }, { class: 'primary', busy: 'Saving\u2026' });
    box.append(el('div', { class: 'cardacts' }, save,
      el('button', { type: 'button', class: 'btn quiet', text: 'Cancel', onclick: () => { drawerFor = Object.assign({}, drawerFor, { edit: null }); paintDrawer(); } })));
    return box;
  }
  function paintDrawer() {
    if (!drawerFor || !drawerBody) return;
    /* Editing: kept as it is while the page reads again, or what is being
     * typed would go. */
    if (drawerFor.edit && drawerFor.editing === drawerFor.edit) return;
    clear(drawerBody);
    if (drawerFor.edit) {
      drawerFor.editing = drawerFor.edit;
      const ed = drawerFor.edit;
      drawerBody.append(ed.kind === 'allowance'
        ? el('div', { class: 'hhschedhead big', text: 'Daily internet time for ' + ed.label })
        : el('div', { class: 'hhschedhead big', text: 'Schedule for ' + ed.label }),
      ed.kind === 'allowance' ? allowanceEditor(ed) : scheduleEditor(ed));
      return;
    }
    drawerFor.editing = null;
    const pp = (data && data.pause && data.pause.available) ? data.pause : null;
    // A device's own schedule, opened from its row.
    if (pp && drawerFor.device) {
      const all = [...(pp.house || []), ...(pp.people || []).flatMap((x) => x.devices || [])];
      const d = all.find((x) => x.mac === drawerFor.device);
      drawerBody.append(el('button', { type: 'button', class: 'ppauselink hhback', text: '\u2039 Back',
        onclick: () => { drawerFor = Object.assign({}, drawerFor, { device: null }); paintDrawer(); } }));
      if (d) {
        drawerBody.append(el('div', { class: 'hhschedhead big', text: d.label }),
          scheduleCard(d.schedule, { mac: d.mac }, 'the ' + d.label),
          allowanceCard(d.allowance, { mac: d.mac }, 'the ' + d.label, false));
      }
      return;
    }
    const list = el('div', { class: 'hhpdrawer' });
    if (!pp) {
      list.append(el('p', { class: 'dim', text: 'This panel can’t pause the internet right now.' }));
    } else if (drawerFor.house) {
      for (const d of pp.house || []) {
        list.append(pauseRow({ name: d.label, paused: d.paused, body: { mac: d.mac }, whose: 'the ' + d.label,
          schedule: d.schedule, scheduleOf: d.mac, allowance: d.allowance }));
      }
      if (!(pp.house || []).length) list.append(el('p', { class: 'dim', text: 'None of the house’s devices is here now.' }));
    } else {
      const who = (pp.people || []).find((x) => x.id === drawerFor.person);
      if (!who) {
        list.append(el('p', { class: 'dim', text: 'That person isn’t on this panel any more.' }));
      } else {
        const whose = who.you ? 'you' : who.name;
        list.append(pauseRow({ name: who.you ? 'All your devices' : 'All of ' + who.name + '’s devices', paused: who.paused,
          body: { person: who.id }, whose, person: true, sub: (who.devices || []).length ? '' : 'No devices yet', schedule: who.schedule,
          allowance: who.allowance }));
        for (const d of who.devices || []) {
          list.append(pauseRow({ name: d.label, paused: d.paused, withWho: d.with_person && who.paused ? (who.you ? 'you' : who.name) : '',
            body: { mac: d.mac }, whose: (who.you ? 'your ' : who.name + '’s ') + d.label, schedule: d.schedule, scheduleOf: d.mac,
            allowance: d.allowance }));
        }
        list.append(scheduleCard(who.schedule, { person: who.id }, whose, Boolean(who.paused && who.paused.schedule)),
          allowanceCard(who.allowance, { person: who.id }, whose, Boolean(who.paused && who.paused.allowance)),
          rulesPart(who, whose));
      }
    }
    drawerBody.append(list, el('p', { class: 'dim hhpnote', text: 'A paused device reaches the other devices at home, not the internet. A pause is lifted by who made it, or ' + (data.tell || 'the administrator') + '.' }));
  }
  /* Which of a person's devices follow their rules (1.216.0): a switch
   * each; a phone nobody has answered for, asked whether it has mobile
   * data; their bedtime offered for the left-out ones tonight; and, where
   * their devices each had the same schedule, one bedtime instead. */
  function rulesPart(who, whose) {
    const box = el('div', { class: 'hhrules' });
    const devices = who.devices || [];
    if (!devices.length) return box;
    const mayEdit = Boolean(who.schedule && who.schedule.may_edit);
    const setFree = async (d, free, done) => {
      try { await act('device-rules', { mac: d.mac, free }); say(done); } catch (err) { say(err.message, true); }
      await load();
    };
    const theirs = who.you ? 'your' : who.name + '\u2019s';
    box.append(el('div', { class: 'hhschedhead', text: 'Follows ' + theirs + ' bedtime and daily time' }));
    for (const d of devices) {
      if (d.ask_mobile && mayEdit) {
        box.append(el('div', { class: 'hhaskmobile' },
          el('p', { text: 'Does ' + (who.you ? 'your ' : who.name + '\u2019s ') + d.label + ' have mobile data? If it does, pausing it at home only moves it onto 4G or 5G.' }),
          el('div', { class: 'hhbtns' },
            el('button', { type: 'button', class: 'btn', text: 'Yes, leave it alone', onclick: () => setFree(d, true, 'The ' + d.label + ' isn\u2019t limited.') }),
            el('button', { type: 'button', class: 'btn', text: 'No, limit it', onclick: () => setFree(d, false, 'The ' + d.label + ' follows ' + theirs + ' rules.') }))));
        continue;
      }
      const sw = el('input', { type: 'checkbox', role: 'switch', 'aria-label': d.label + ' follows ' + theirs + ' rules' });
      sw.checked = !d.free;
      sw.disabled = !mayEdit;
      sw.addEventListener('change', () => setFree(d, !sw.checked, sw.checked ? 'The ' + d.label + ' follows ' + theirs + ' rules.' : 'The ' + d.label + ' isn\u2019t limited any more.'));
      box.append(el('label', { class: 'hhrulerow' }, el('span', { class: 'grow' }, el('span', { text: d.label }),
        el('span', { class: 'hhprow-sub', text: d.free ? 'Not limited' + (d.phone ? ' \u00b7 it has mobile data' : '') : 'Limited with ' + (who.you ? 'you' : who.name) })), sw));
    }
    // The left-out ones, tonight.
    const free = devices.filter((d) => d.free);
    const sc = who.schedule;
    if (free.length && hasTimes(sc) && mayEdit) {
      const names = andList(free.map((d) => d.label));
      if (sc.also_until) {
        box.append(el('p', { class: 'dim', text: 'Tonight the ' + names + (free.length > 1 ? ' are' : ' is') + ' paused too, until ' + hhWhen(sc.also_until) + '.' }));
      } else if (sc.paused || (sc.next && sc.next * 1000 - Date.now() < 12 * 3600 * 1000)) {
        box.append(el('div', { class: 'hhqrow' }, el('span', { class: 'grow dim', text: 'Bedtime leaves out the ' + names + '.' }),
          el('button', { type: 'button', class: 'btn quiet', text: 'The ' + names + ' too, tonight', onclick: async (e) => {
            e.currentTarget.disabled = true;
            try { await act('schedule-except', { person: who.id, kind: 'also' }); say('Tonight\u2019s bedtime takes the ' + names + ' too.'); } catch (err) { say(err.message, true); }
            await load();
          } })));
      }
    }
    if (who.one_bedtime && mayEdit) {
      box.append(el('div', { class: 'hhaskmobile' },
        el('p', { text: 'Each of ' + theirs + ' devices has its own schedule. Make it one bedtime for ' + (who.you ? 'you' : who.name) + '? Devices without a schedule now are left out of it.' }),
        el('button', { type: 'button', class: 'btn', text: 'Make it one bedtime', onclick: async (e) => {
          e.currentTarget.disabled = true;
          try { await act('schedule-merge', { person: who.id }); say('One bedtime for ' + (who.you ? 'you' : who.name) + '.'); } catch (err) { say(err.message, true); }
          await load();
        } })));
    }
    return box;
  }
  function pauseDrawer(target) {
    const who = target.person ? ((data.pause.people || []).find((x) => x.id === target.person) || {}).name : 'The house';
    openDrawer(who || 'Pause', (body) => {
      drawerFor = target;
      drawerBody = body;
      paintDrawer();
      return () => { drawerFor = null; drawerBody = null; };
    });
  }

  /* The one button a card has: Pause (how long, in a sheet), or -- where
   * the reader may -- Allow more time… over a schedule, More time over a
   * used-up day, or Unpause to lift the pause. Until 1.225.1 both of the
   * last were "Let back on" (the operator: "I don't like that wording").
   */
  const cardButton = (paused, body, whose, schedule, allowance, person) => {
    if (!pausing()) return null;
    const b = (text, run, cls) => el('button', { type: 'button', class: 'btn hhbig ' + (cls || ''), text, onclick: run });
    if (paused && paused.allowance) {
      return allowance && allowance.may_edit ? b('More time', () => moreSheet(body, allowance, whose), 'primary') : null;
    }
    if (paused && paused.schedule) {
      return schedule && schedule.may_edit ? b('Allow more time\u2026', () => allowSheet(body, schedule, whose), 'primary') : null;
    }
    if (paused) {
      return paused.may_resume ? b('Unpause', (e) => { if (e && e.target) e.target.disabled = true;
        press(Object.assign({}, body, { resume: true }), 'The internet is back on for ' + whose + '.'); }, 'primary') : null;
    }
    return b('Pause', () => personPauseSheet(body, whose, person));
  };

  /* A person's row (1.204.0): the initial with a dot -- green at home, a
   * ring away -- and an amber ring when paused; their name, where they
   * are, and what their internet does, each a line of its own; the one
   * button at the end. Opens the person's drawer where it can. */
  const personRow = ({ key, name, you, colour, state, where, open, button, here, used, house, extra }) => {
    const avatar = el('span', { class: 'hhavatar c-' + (house ? 'house' : colour || 'grey') + (state.amber ? ' paused' : ''), 'aria-hidden': 'true' },
      house ? glyphSVG('devices', 22) : el('span', { text: (name || '?').charAt(0).toUpperCase() }));
    if (!house) avatar.append(el('span', { class: 'hhdot ' + (here ? 'home' : 'away') }));
    const who = el('span', { class: 'hhrowwho' },
      el('span', { class: 'hhrowname' }, el('span', { text: name }), you ? el('span', { class: 'hhyou', text: ' (you)' }) : null),
      el('span', { class: 'hhrowwhere', text: where }),
      el('span', { class: 'hhrowstate' + (state.amber ? ' amber' : state.low ? ' low' : ''), text: state.text }));
    const top = el(open ? 'button' : 'div', { class: 'hhrowtop' + (open ? ' tap' : ''), type: open ? 'button' : null, onclick: open || null,
      'aria-label': open ? name + ', ' + where + ', ' + state.text : null }, avatar, who);
    const row = el('div', { class: 'hhrow' + (state.amber ? ' amber' : ''), 'data-key': key }, el('div', { class: 'hhrowline' }, top, button || null));
    // The day's internet time, as a bar, where there is a limit and it isn't used up.
    if (used) {
      row.append(el('div', { class: 'hhused' },
        el('div', { class: 'hhusedbar', role: 'img', 'aria-label': used.words }, el('span', { style: 'width:' + used.pct + '%', class: used.low ? 'low' : '' })),
        el('span', { class: 'hhusedwords', text: used.words })));
    }
    if (extra) row.append(extra);
    return row;
  };
  /* The page that asks without signing in, at the name this page was
   * opened by when it's a home one; else the home's usual name. */
  const moreAddress = () => {
    const h = (typeof location !== 'undefined' && location.hostname) || '';
    const home = h && (/^[\d.]+$/.test(h) || !h.includes('.') || /\.(arpa|lan|home|local|internal)$/.test(h));
    return (home ? h : 'panel.home.arpa') + '/more';
  };
  /* Asking for more time (1.205.0): on your own row when you are paused or
   * nearly out; an ask on its person's row, Give and No for who answers;
   * the answer, for the hour after. */
  const askLine = (x, st, low) => {
    const ask = (data.asks || []).find((a) => a.person === x.id);
    const line = (text, ...after) => el('div', { class: 'hhask', 'data-key': 'ask' }, glyphSVG('clock', 16),
      el('span', { class: 'grow', text }), ...after);
    const answer = (id, ans, minutes) => async (e) => {
      e.currentTarget.disabled = true;
      try { await act('answer', minutes ? { id, answer: ans, minutes } : { id, answer: ans }); } catch (err) { say(err.message, true); }
      await load();
    };
    /* The ask names no amount; who answers picks 15, 30 or 60 (1.205.2:
     * "when it arrives for me I should be able to select 15min, 30min or
     * 60min"). */
    if (ask && ask.state === 'open') {
      if (x.you) return line('You asked for more time. Waiting for an answer.');
      if (!data.may_answer) return line(x.name + ' asked for more time.');
      return line(x.name + ' asks for more time',
        ...[15, 30, 60].map((m) => el('button', { type: 'button', class: 'btn primary', 'data-key': 'give' + m,
          text: m === 60 ? '1 hour' : m + ' min', onclick: answer(ask.id, 'give', m) })),
        el('button', { type: 'button', class: 'btn', 'data-key': 'refuse', text: 'No', onclick: answer(ask.id, 'refuse') }));
    }
    if (ask && x.you && (ask.state === 'given' || ask.state === 'refused')) {
      return line(ask.state === 'given' ? ask.answered + ' gave you ' + hhMinutes(ask.minutes) + ' more.' : ask.answered + ' said no this time.');
    }
    if (x.you && (st.amber || low) && (x.schedule || x.allowance)) {
      return line(st.amber ? 'Need more time?' : 'Nearly out of time?',
        el('button', { type: 'button', class: 'btn', 'data-key': 'askbtn', text: 'Ask for more time', onclick: async (e) => {
          e.currentTarget.disabled = true;
          try {
            const got = await act('ask', {});
            say(got && got.told ? 'Asked. The answer shows here.' : 'Asked. Nobody gets messages yet, so they\u2019ll see it on this page.');
          } catch (err) { say(err.message, true); }
          await load();
        } }));
    }
    /* Where to ask without signing in (1.229.0; internal/api/more.go),
     * on their own row while they have times: learnt before it's
     * needed, on the device that is out of time. */
    if (x.you && hhRules(x).length) return line('Out of time on a device? Open ' + moreAddress() + ' on it to ask.');
    return null;
  };
  const group = (label, rows) => (rows.length
    ? [el('h3', { class: 'hhgroup', text: label + ' \u00b7 ' + rows.length }), el('div', { class: 'hhlist' }, ...rows)] : []);
  // What a person's internet does, as their row's third line.
  const internetWords = (st) => (st.amber ? st.text : 'Internet on' + st.text.replace(/^On/, ''));
  const usedOf = (a) => {
    if (!a || !(a.limit > 0) || a.no_limit) return null;
    const used = Math.max(0, a.limit - (a.left || 0));
    return { pct: Math.min(100, Math.round(100 * used / a.limit)), low: (a.left || 0) <= 15,
      words: hhMinutes(used) + ' of ' + hhMinutes(a.limit) + ' used today' };
  };

  // An icon in its hue for a row (1.172.0, decision 307).
  const iconOf = (name, hue) => el('span', { class: 'slicon k-' + hue, 'aria-hidden': 'true' }, glyphSVG(name, 20));
  const quietRow = (label, icon, ...after) => el('div', { class: 'hhqrow' }, icon, el('span', { class: 'grow', text: label }), ...after.filter(Boolean));

  // The family's Wi-Fi, or Wi-Fi for guests from the access points (1.223.0).
  const openWiFi = (guest) => openDrawer(guest ? 'Wi-Fi for guests' : 'Wi-Fi', (body) => {
    const w = data && data.wifi && (guest ? data.wifi.guest : data.wifi);
    if (!w) return;
    let shown = false;
    const pass = el('span', { class: 'wifipass', text: '\u2022'.repeat(10) });
    const toggle = el('button', { type: 'button', class: 'btn quiet', text: 'Show password' });
    toggle.onclick = () => { shown = !shown; pass.textContent = shown ? w.password : '\u2022'.repeat(10); toggle.textContent = shown ? 'Hide' : 'Show password'; };
    body.append(el('div', { class: 'wifiwords' },
      el('div', { class: 'setrow' }, el('span', { class: 'setlabel', text: 'Name' }), el('span', { class: 'setval wifiname', text: w.name })),
      el('div', { class: 'setrow' }, el('span', { class: 'setlabel', text: 'Password' }), el('span', { class: 'setval' }, pass, toggle))),
    w.on || guest ? null : el('p', { class: 'dim', text: 'The Wi-Fi is off just now.' }),
    guest ? el('p', { class: 'dim', text: 'Visitors get the internet. They can’t see your computers, phones or cameras.' }) : null,
    (w.join_code || []).length ? el('figure', { class: 'wifijoin' }, qrSVG(w.join_code, 168, 'A QR code that joins ' + w.name),
      el('figcaption', { class: 'dim', text: 'Point a phone\u2019s camera at it to join.' })) : null);
  });

  const openChecks = () => openDrawer('The checks', (body) => {
    if (data && Array.isArray(data.checks)) body.append(checksCard(data.checks));
  });

  const openSchedules = () => openDrawer('Schedules and daily time', (body) => {
    const pp = (data && data.pause && data.pause.people) || [];
    // A person's own and their devices' (1.204.1); the shared devices' too, where they have any.
    const row = (name, rules, open) => el('button', { type: 'button', class: 'slrow', onclick: open },
      el('span', { class: 'grow' }, el('span', { class: 'slname', text: name }),
        el('span', { class: 'slhint', text: rules.join('; ') || 'None, only paused when someone pauses them' })),
      el('span', { class: 'chev', 'aria-hidden': 'true', text: '\u203a' }));
    const shared = hhRules({ devices: (data && data.pause && data.pause.house) || [] });
    body.append(el('p', { class: 'dim', text: 'The times each person\u2019s internet, or one of their devices\u2019, is paused each week, and how long a day they are online.' }),
      el('div', { class: 'sllist' }, ...pp.map((x) => row(x.you ? x.name + ' (you)' : x.name, hhRules(x), () => pauseDrawer({ person: x.id }))),
        shared.length ? row('Shared devices', shared, () => pauseDrawer({ house: true })) : null));
  });

  function paint() {
    if (gone) return;
    clear(head).append(el('span', { class: 'hnwhen', text: partOfDay() }), el('h2', { class: 'hntitle', text: 'Household' }), helpButton('household'),
      el('p', { class: 'hnline hhline', text: data ? hhPageSentence(data, new Date()) : '' }));
    /* How things are, as the old page's card says it (1.172.0, decision
     * 309: the operator kept the new page and the old card): a green
     * check when all is well, amber or red when not, the restart offered
     * in it; the line under the heading is the people's part. */
    const st = data && data.status;
    paintStatus();
    clear(home);
    clear(everyoneSlot);
    if (!data) return;
    const pp = data.pause && data.pause.available ? data.pause : null;
    const homeNow = new Map((data.people || []).map((x) => [x.id, x]));
    const seenAt = data.last_seen || {};
    const away = (x) => (seenAt[x.id] ? 'Away \u00b7 last seen ' + hhSeenWords(seenAt[x.id], new Date()) : 'Away');
    if (pp) {
      const here = [], gone = [];
      for (const x of pp.people || []) {
        const at = homeNow.get(x.id);
        const whose = x.you ? 'you' : x.name;
        const st = hhState(x);
        const low = !st.amber && x.allowance && x.allowance.limit > 0 && !x.allowance.no_limit && (x.allowance.left || 0) <= 15;
        const row = personRow({ key: 'person-' + x.id, name: x.name, you: x.you, colour: x.colour, here: !!at,
          state: { text: internetWords(st), amber: st.amber, low },
          extra: askLine(x, st, low),
          where: at ? 'Home \u00b7 ' + (hhLabels(at.devices, x.you).join(', ') || 'a device') : away(x),
          used: st.amber ? null : usedOf(x.allowance),
          open: () => pauseDrawer({ person: x.id }),
          button: cardButton(x.paused, { person: x.id }, whose, x.schedule, x.allowance, true) });
        (at ? here : gone).push(row);
      }
      home.append(...group('Home', here), ...group('Away', gone));
      if (!here.length && !gone.length) home.append(el('p', { class: 'dim hhnone', text: 'Nobody has been added yet. Add the people who live here in Settings, under Household.' }));
      /* Everyone: the heading's button, or when paused, a row of its own
       * that says so, with Unpause where the reader may (until 1.225.1, Let back on). */
      const ev = pp.everyone;
      if (ev) {
        home.prepend(el('div', { class: 'hhrow amber hhevpaused', 'data-key': 'everyone' },
          el('div', { class: 'hhrowline' },
            el('span', { class: 'hhrowwho' }, el('span', { class: 'hhrowname', text: 'Everyone is paused' }),
              el('span', { class: 'hhrowstate amber', text: hhUntilWords(ev.until) + (ev.may_resume ? '' : ', by ' + ev.by) })),
            cardButton(ev, { everyone: true }, 'everyone', null, null, false))));
      } else {
        const b = cardButton(null, { everyone: true }, 'everyone', null, null, false);
        if (b) {
          b.textContent = 'Pause everyone';
          b.className = 'btn hhevbtn';
          b.setAttribute('data-key', 'everyone');
          everyoneSlot.append(b);
        }
      }
      // The shared devices: the house's, nobody's own.
      const hp = pp.house || [];
      const houseAmber = pausedLine(null, hp);
      if ((data.house || []).length || houseAmber) {
        home.append(el('div', { class: 'hhlist hhshared' }, personRow({ key: 'house', name: 'Shared devices', house: true,
          state: { text: houseAmber || 'Internet on', amber: !!houseAmber },
          where: (data.house || []).length ? hhHouseLine(data.house) : 'None at home now',
          open: hp.length ? () => pauseDrawer({ house: true }) : null })));
      }
    } else {
      // Where nothing can be paused: who is home, and the shared devices.
      const here = (data.people || []).map((x) => personRow({ key: 'person-' + x.id, name: x.name, you: x.you, colour: x.colour, here: true,
        state: { text: 'Internet on', amber: false }, where: 'Home \u00b7 ' + hhLabels(x.devices, x.you).join(', ') }));
      home.append(...group('Home', here));
      if ((data.house || []).length) {
        home.append(el('div', { class: 'hhlist hhshared' }, personRow({ key: 'house', name: 'Shared devices', house: true,
          state: { text: 'Internet on', amber: false }, where: hhHouseLine(data.house) })));
      }
      if (!(data.people || []).length && !(data.house || []).length) home.append(el('p', { class: 'dim hhnone', text: 'Nothing has been on the network in the last 10 minutes.' }));
    }
    /* The house's tools, as tiles (1.204.0): what is reached for, two a
     * row; then Tell, set apart. The checks are opened from the status. */
    clear(actions);
    const tile = (key, icon, title, sub, run, cls) => el(run ? 'button' : 'div', { type: run ? 'button' : null, class: 'hhtile' + (cls ? ' ' + cls : ''),
      'data-key': key, onclick: run || null }, icon, el('span', { class: 'hhtiletitle', text: title }), sub ? el('span', { class: 'hhtilesub', text: sub }) : null);
    const tiles = [];
    if (data.wifi && data.wifi.name) tiles.push(tile('wifi', iconOf('wifi', 'blue'), 'Wi-Fi password', data.wifi.name + ' \u00b7 QR code', () => openWiFi(false)));
    if (data.wifi && data.wifi.guest) tiles.push(tile('guestwifi', iconOf('wifi', 'teal'), 'Wi-Fi for guests', data.wifi.guest.name + ' \u00b7 QR code', () => openWiFi(true)));
    if (pp) {
      // Who has any: their own, or on one of their devices (1.204.1); the shared devices too.
      const bed = (pp.people || []).filter((x) => hhRules(x).length).map((x) => x.you ? 'you' : x.name);
      if (hhRules({ devices: pp.house || [] }).length) bed.push('shared devices');
      tiles.push(tile('schedules', iconOf('clock', 'teal'), 'Bedtimes and daily time', bed.length ? bed.join(', ') : 'None set', openSchedules));
    }
    if (canAct) {
      const a = data.ads;
      if (a && a.until) {
        const left = a.minutes_left || 1;
        tiles.push(tile('ads', iconOf('shield', 'indigo'), 'Ads let through', left + ' min left \u00b7 Block again', async (e) => {
          e.currentTarget.disabled = true;
          try { await act('ads', { pause: false }); say('Ads are blocked again.'); } catch (err) { say(err.message, true); }
          await load();
        }, 'on'));
      } else if (a && a.available) {
        tiles.push(tile('ads', iconOf('shield', 'indigo'), 'Let ads through', 'For 15 minutes, if a website won\u2019t open', async (e) => {
          e.currentTarget.disabled = true;
          try { await act('ads', { pause: true }); say('Ads are let through for 15 minutes. They are blocked again by themselves.'); }
          catch (err) { say(err.message, true); }
          await load();
        }));
      }
      if (st && st.state === 'well' && !busy) {
        // The restart's own two taps (restartButton), drawn as a tile.
        const b = restartButton('connection', 'hhtile');
        const words = b.textContent;
        b.textContent = '';
        b.className = 'hhtile' + (armed === 'connection' ? ' armed' : '');
        b.setAttribute('data-key', 'restart');
        b.append(iconOf('power', 'orange'), el('span', { class: 'hhtiletitle', text: armed === 'connection' ? words : 'Restart the internet' }),
          el('span', { class: 'hhtilesub', text: armed === 'connection' ? 'Tap again to restart' : 'If it\u2019s slow or odd' }));
        tiles.push(b);
      }
    }
    if (tiles.length) actions.append(el('div', { class: 'hhtiles' }, ...tiles));
    if (canAct) {
      const who = data.tell || 'the administrator';
      actions.append(el('button', { type: 'button', class: 'hhtell', 'data-key': 'tell', disabled: told,
        onclick: async (e) => {
          e.currentTarget.disabled = true;
          try { await act('tell'); told = true; say(who + ' can see what this page shows now, and that you asked.'); }
          catch (err) { e.currentTarget.disabled = false; say(err.message, true); }
          paint();
        } }, iconOf('alert', 'pink'),
        told ? el('span', { class: 'grow', text: 'Sent to ' + who })
          : el('span', { class: 'grow' }, el('span', { text: 'Something isn\u2019t working? ' }), el('strong', { text: 'Tell ' + who }))));
    }
    paintDrawer();
  }

  async function load() {
    try {
      data = await api('/api/household');
      if (data && data.clock) setHouseZone(data.clock.zone);
    } catch (err) {
      // While the router restarts there is nothing to ask: the restart is said instead.
      if (!backAt) say('The panel isn’t answering: ' + err.message, true);
    }
    paint();
  }

  function schedule() {
    if (gone) return;
    timer = setTimeout(async () => { await load(); schedule(); }, backAt ? HH_RESTARTING_POLL_MS : HH_POLL_MS);
  }

  state.cleanup = () => { gone = true; clearTimeout(timer); clearTimeout(armTimer); };
  paint();
  await load();
  schedule();
}

/* People (1.125.0; decisions 145-151): who lives here, for the household
 * page's "At home now". A person is not an account: the children have
 * devices and no sign-in. One may be linked to the account that is them,
 * so their page says "you". Devices are given to a person on the Network
 * page, in a device's drawer ("Belongs to"), and -- since 1.194.1, the
 * operator's ask -- in the person's own drawer here: theirs, each to take
 * back, and the others to give. */
export async function peopleSection(main) {
  const writable = can('core.user.write');
  const box = el('section', { class: 'dnsec acpeople' });
  main.append(box);

  /* "People at home" (1.170.0, decision 297): a row a person, opening
   * the editor. */
  async function refresh() {
    const [pp, uu] = await Promise.all([api('/api/people'), api('/api/users').catch(() => ({ users: [] }))]);
    const people = pp.people || [];
    const colours = pp.colours || [];
    const users = uu.users || [];
    const counts = {};
    for (const id of Object.values(pp.owners || {})) counts[id] = (counts[id] || 0) + 1;
    const rows = people.map((p) => {
      const n = counts[p.id] || 0;
      const row = el(writable ? 'button' : 'div', { type: writable ? 'button' : null, class: 'slrow' + (writable ? '' : ' nsstill') },
        el('span', { class: 'hhavatar small c-' + (p.colour || 'grey'), 'aria-hidden': 'true', text: p.name.charAt(0).toUpperCase() }),
        el('span', { class: 'grow' }, el('span', { class: 'slname', text: p.name }),
          el('span', { class: 'slhint', text: [p.username ? 'signs in as ' + p.username : 'no account',
            n ? n + ' device' + (n === 1 ? '' : 's') : 'no devices yet'].join(' · ') })),
        writable ? el('span', { class: 'chev', 'aria-hidden': 'true', text: '›' }) : null);
      if (writable) row.onclick = () => editor(p, colours, users, pp);
      return row;
    });
    clear(box).append(el('div', { class: 'vphead' }, headTitle('People at home', 'people', 'teal'),
      writable ? el('button', { type: 'button', class: 'btn quiet', text: 'Add a person', onclick: () => editor(null, colours, users) }) : null),
    people.length ? el('div', { class: 'sllist' }, ...rows)
      : el('p', { class: 'dim', text: 'Nobody yet. Add someone, then give them their devices here or on the Network page. The household page then shows who’s home.' }));
  }

  /* A person's devices (1.194.1): theirs, each with Remove (back to the
   * house), and a choice of the rest to give -- nobody's first, then
   * others' with whose they are, as giving one moves it. Each change is
   * made at once, as on the Network page; its pause follows the device. */
  function devicesPart(p, pp) {
    const devices = pp.devices || [];
    const people = {};
    for (const x of pp.people || []) people[x.id] = x.name;
    const box = el('div', { class: 'field' });
    const said = el('span', { class: 'hint dim', role: 'status' });
    const label = (d) => d.name || d.kind || d.mac;
    const hint = (d) => [d.name && d.kind ? d.kind : '', d.addr || '', d.last_seen ? 'seen ' + shortTime(d.last_seen * 1000) : 'not seen yet',
      label(d) !== d.mac ? d.mac : ''].filter(Boolean).join(' · ');
    const give = async (d, to) => {
      try {
        const out = await api('/api/device-owner', { method: 'POST', body: { mac: d.mac, person_id: to } });
        if (!out || !out.ok) throw new Error((out && out.problem) || 'refused');
        d.owner = to || undefined;
        paint();
        said.textContent = to ? label(d) + ' is ' + p.name + '’s now.' : label(d) + ' belongs to the house again.';
        // A phone given for the first time (1.216.0): does it have mobile data?
        if (out.ask_mobile) {
          const answer = (free) => async () => {
            try {
              const got = await api('/api/household/device-rules', { method: 'POST', body: { mac: d.mac, free } });
              if (!got || got.ok === false) throw new Error((got && got.problem) || 'refused');
              said.textContent = free ? label(d) + ' isn’t limited with ' + p.name + '.' : label(d) + ' follows ' + p.name + '’s rules.';
            } catch (err) { said.textContent = err.message; }
          };
          clear(said).append(el('span', { text: 'Does ' + label(d) + ' have mobile data? If it does, pausing it at home only moves it onto 4G or 5G. ' }),
            el('button', { type: 'button', class: 'btn quiet', text: 'Yes, leave it alone', onclick: answer(true) }),
            el('button', { type: 'button', class: 'btn quiet', text: 'No, limit it', onclick: answer(false) }));
        }
        refresh().catch(() => {});
      } catch (err) { said.textContent = err.message; }
    };
    function paint() {
      const mine = devices.filter((d) => d.owner === p.id);
      const rest = devices.filter((d) => d.owner !== p.id);
      const pick = el('select', { 'aria-label': 'Give a device' }, el('option', { value: '', text: 'Give a device…' }));
      const nobodys = rest.filter((d) => !d.owner);
      const others = rest.filter((d) => d.owner);
      if (nobodys.length) pick.append(el('optgroup', { label: 'The house’s' }, ...nobodys.map((d) => el('option', { value: d.mac, text: label(d) + (d.addr ? ' (' + d.addr + ')' : '') }))));
      if (others.length) pick.append(el('optgroup', { label: 'Someone else’s' }, ...others.map((d) => el('option', { value: d.mac,
        text: label(d) + ' — ' + (people[d.owner] || 'someone') + '’s' }))));
      pick.disabled = !rest.length;
      pick.addEventListener('change', () => { const d = rest.find((x) => x.mac === pick.value); if (d) give(d, p.id); });
      clear(box).append(el('span', { class: 'lbl', text: 'devices' }),
        mine.length ? el('div', { class: 'sllist' }, ...mine.map((d) => el('div', { class: 'slrow nsstill', 'data-mac': d.mac },
          el('span', { class: 'grow' }, el('span', { class: 'slname', text: label(d) }), el('span', { class: 'slhint', text: hint(d) })),
          el('button', { type: 'button', class: 'btn quiet', text: 'Remove', title: 'Back to the house', onclick: () => give(d, 0) }))))
          : el('p', { class: 'dim', text: 'No devices yet.' }),
        pick, said);
    }
    paint();
    return box;
  }

  function editor(p, colours, users, pp = {}) {
    const name = el('input', { type: 'text', autocomplete: 'off', maxlength: '40', value: p ? p.name : '' });
    let colour = (p && p.colour) || colours[0] || '';
    const chips = el('div', { class: 'colourchips', role: 'radiogroup', 'aria-label': 'colour' });
    const paintChips = () => {
      clear(chips);
      for (const c of colours) {
        chips.append(el('button', { type: 'button', class: 'colourchip c-' + c + (c === colour ? ' on' : ''),
          role: 'radio', 'aria-checked': c === colour ? 'true' : 'false', 'aria-label': c, title: c,
          onclick: () => { colour = c; paintChips(); } }));
      }
    };
    paintChips();
    const account = el('select', {},
      el('option', { value: '', text: 'No account' }),
      ...users.map((u) => el('option', { value: u.username, text: u.display_name ? u.display_name + ' (' + u.username + ')' : u.username })));
    account.value = p ? p.username || '' : '';
    /* A grown-up or a child (1.217.0): children get the household page's
     * cards and buttons, grown-ups answer their asks. Not said: a bedtime
     * or a daily time makes a child. */
    const role = el('select', { 'aria-label': 'grown-up or child' },
      el('option', { value: '', text: 'Not said: a child once they have a bedtime or daily time' }),
      el('option', { value: 'grown-up', text: 'A grown-up' }),
      el('option', { value: 'child', text: 'A child' }));
    role.value = p ? p.role || '' : '';
    const errBox = el('div');
    const fail = (m) => clear(errBox).append(el('div', { class: 'err' }, el('span', { text: m })));
    const send = async (path, body) => {
      const out = await api(path, { method: 'POST', body });
      if (!out || !out.ok) throw new Error((out && out.problem) || 'refused');
    };
    openDrawer(p ? p.name : 'Add a person', (into) => into.append(el('div', { class: 'form-col' },
      errBox,
      el('div', { class: 'field' }, el('label', { class: 'lbl', text: 'name' }), name),
      el('div', { class: 'field' }, el('span', { class: 'lbl', text: 'colour' }), chips),
      el('div', { class: 'field' }, el('label', { class: 'lbl', text: 'their account, if they sign in' }), account,
        el('span', { class: 'hint dim', text: 'Their household page then says “you” beside their devices.' })),
      el('div', { class: 'field' }, el('label', { class: 'lbl', text: 'a grown-up or a child' }), role,
        el('span', { class: 'hint dim', text: 'Children get the cards and buttons in the app and on the household page. Grown-ups answer their asks for more time.' })),
      p ? devicesPart(p, pp) : el('p', { class: 'hint dim', text: 'Add them first. Then you can give them their devices here.' }),
      el('div', { class: 'fwactions' },
        el('button', { type: 'button', class: 'btn primary', text: p ? 'Save' : 'Add', onclick: async () => {
          try {
            const body = { name: name.value.trim(), colour, username: account.value, role: role.value };
            if (p) await send('/api/people/' + p.id, { action: 'update', ...body });
            else await send('/api/people', body);
            closeDrawer();
            await refresh();
          } catch (err) { fail(err.message); }
        } }),
        p ? el('button', { type: 'button', class: 'btn danger', text: 'Remove', onclick: async (e) => {
          if (!e.target.dataset.armed) {
            e.target.dataset.armed = '1';
            e.target.textContent = 'Remove ' + p.name + '? Their devices go back to the house';
            return;
          }
          try { await send('/api/people/' + p.id, { action: 'remove' }); closeDrawer(); await refresh(); } catch (err) { fail(err.message); }
        } }) : null))));
  }

  await refresh().catch((e) => clear(box).append(el('div', { class: 'err' }, el('span', { text: 'People: ' + e.message }))));
}

/* SSH access for one administrator (1.93.0).
 *
 * What the drawer can honestly say depends on the machine: a Linux account
 * the panel made, one somebody made by hand that it may take over, a system
 * account it never touches, or SSH accounts turned off. Each gets its own
 * sentence rather than a generic status, because what to do next differs.
 *
 * Keys are the whole of logging in -- password login is off for these
 * accounts -- so the box is the main control, and the connect command sits
 * next to it: the reason somebody is on this page is usually to get in. */
export async function sshSection(u, box) {
  clear(box).append(el('div', { class: 'sectlabel', text: 'SSH access' }),
    el('p', { class: 'value dim', text: 'Checking\u2026' }));
  const got = await api(`/api/users/${u.id}/ssh`);
  const out = el('div');
  const note = (text, cls = 'value dim') => out.append(el('p', { class: cls, text }));
  clear(box).append(el('div', { class: 'sectlabel', text: 'SSH access' }), out);

  if (!got.available) { note(got.why || 'SSH accounts aren’t available here.'); return; }
  const a = got.account || {};
  const m = got.machine || {};
  const outcome = got.outcome || {};
  if (!m.sshd) note('openssh-server isn’t installed on this machine, so nobody can log in over SSH.', 'value warn');

  if (a.linux && a.system) {
    note(`${u.username} is a system account on this machine, so panel doesn’t use it for SSH. `
      + 'An administrator with a different username can have SSH access.');
    return;
  }
  if (a.linux && !a.managed) {
    note(`A Linux account named ${u.username} already exists on this machine, made outside the panel. `
      + 'If you take it over, it follows this panel account. It logs in with a key only, and sudo asks '
      + 'for the panel password. It’s locked if this account is disabled, demoted or deleted. '
      + 'panel doesn’t touch its home folder or files.');
    out.append(el('div', { class: 'form-row' }, busyButton(`Take over ${u.username}`, async () => {
      if (!confirm(`Take over the existing Linux account ${u.username}? Password login over SSH `
        + 'stops for it. It logs in with the keys you add here.')) return;
      /* A refusal that is not a 200 -- 409, a broker that did not answer --
       * is said here too (1.118.0: it vanished, as busyButton shows nothing). */
      try {
        const res = await api(`/api/users/${u.id}/ssh/adopt`, { method: 'POST', body: {} });
        if (res.ok === false) { note(res.problem || 'It wasn’t taken over.', 'err'); return; }
        await sshSection(u, box);
      } catch (err) {
        note('It wasn’t taken over: ' + String(err && err.message ? err.message : err), 'err');
      }
    }, { busy: 'Taking over\u2026' })));
    return;
  }
  if (!a.linux) {
    note(outcome.problem || got.problem
      || 'No Linux account yet. panel makes it when you save this administrator. Open this again in a moment.',
      outcome.problem || got.problem ? 'value warn' : 'value dim');
    return;
  }

  if (a.expired) {
    note('Locked. This account is disabled, so it can’t log in over SSH.', 'value warn');
  } else {
    note(`Logs in as ${u.username} with a key only \u2014 password login over SSH is off for panel accounts.`);
  }
  if (!m.sudo) note('sudo isn’t installed on this machine. The account can log in, but can’t act as root.');
  else if (!a.password_synced) note(`sudo will ask for the panel password once ${u.username} next signs in to the panel `
    + 'or sets a password. Until then, sudo can’t be used.');
  else note('sudo asks for the panel password.');
  if (got.problem) note(got.problem, 'value warn');

  const keys = a.keys || [];
  /* Keys are set by the account itself, never by another administrator:
   * one who could would get a shell as this person, past their two-factor
   * (1.93.0). Everyone else sees which keys there are, not an editor. */
  if (u.id !== state.user.id) {
    for (const k of keys) {
      out.append(el('p', { class: 'value dim mono',
        text: `${k.type} ${k.fingerprint}${k.comment ? ' \u00b7 ' + k.comment : ''}` }));
    }
    if (!keys.length) note('No keys yet, so it can’t log in.');
    note(`Only ${u.username} can set their keys, from their own account's page.`);
    return;
  }
  if (a.own_keys) note(`${u.username} also has keys of its own in ~/.ssh/authorized_keys, which keep working `
    + 'alongside these. panel doesn’t change them.');
  const area = el('textarea', { class: 'editor', rows: '4', spellcheck: 'false',
    placeholder: 'ssh-ed25519 AAAAC3Nza\u2026 you@laptop',
    'aria-label': 'public keys, one per line' });
  area.value = keys.map((k) => k.line).join('\n');
  const list = el('div');
  const drawKeys = (ks) => {
    clear(list);
    for (const k of ks) {
      list.append(el('p', { class: 'value dim mono',
        text: `${k.type} ${k.fingerprint}${k.comment ? ' \u00b7 ' + k.comment : ''}` }));
    }
    if (!ks.length) list.append(el('p', { class: 'value dim', text: 'No keys yet, so it can’t log in.' }));
  };
  drawKeys(keys);
  const msgBox = el('div');
  out.append(
    el('label', { class: 'lbl', text: 'public keys, one per line (the contents of ~/.ssh/id_ed25519.pub)' }),
    area,
    el('div', { class: 'form-row' }, busyButton('Save keys', async () => {
      clear(msgBox);
      const lines = area.value.split('\n').map((l) => l.trim()).filter(Boolean);
      let res;
      try {
        res = await api(`/api/users/${u.id}/ssh/keys`, { method: 'POST', body: { keys: lines } });
      } catch (err) {
        // Not a 200 (1.118.0): said here rather than lost.
        msgBox.append(el('div', { class: 'err' }, el('span', { text: 'The keys were not saved: '
          + String(err && err.message ? err.message : err) })));
        return;
      }
      if (res.ok === false) {
        for (const p of res.problems || [res.problem]) msgBox.append(el('div', { class: 'err' }, el('span', { text: p })));
        return;
      }
      area.value = (res.keys || []).map((k) => k.line).join('\n');
      drawKeys(res.keys || []);
      msgBox.append(el('p', { class: 'value dim', text: 'Saved.' }));
    }, { busy: 'Saving\u2026' })),
    msgBox, list,
    el('p', { class: 'value dim mono', text: `ssh ${u.username}@${peer.fp && peer.host ? peer.host : location.hostname}` }));
}

async function act(msg, done, path, body, method = 'POST', said = '') {
  clear(msg);
  try {
    await api(path, { method, body: body === null ? undefined : body });
    done();
    if (said) msg.append(el('div', { class: 'ok', text: said }));
  } catch (err) {
    msg.append(el('div', { class: 'err' }, el('span', { text: err.message }),
      err.hint ? el('span', { class: 'hint', text: err.hint }) : null));
  }
}

/* --- logs ---------------------------------------------------------------- */

/* The machine's logs.
 *
 * A viewer, not a search engine: the end of one log at a time, filtered if you
 * ask. What it is for is the moment something is wrong and the question is what
 * the machine said about it.
 *
 * The panel's own lines are held to saying what happened and never what it was
 * -- scripts/log-discipline-check.py enforces that -- because this page changes
 * who can read them. Before it, a careless line needed a root shell; after it,
 * a permission.
 */
/* Activity (1.93.1): Logs and Audit, one page with a tab each -- what the
 * machine said, and who changed what. They were two menu entries in a
 * section of seven. Each tab is its own address (#logs, #audit), so a
 * link or a bookmark to either still lands on it, and Activity is lit in
 * the menu for both. A tab somebody may not read is not drawn. */
export function activityView(main, tab, arg) {
  /* Recent first (1.120.0): what Home's Activity card shows five of, and
   * what each of its lines opens when it has no page of its own. */
  const tabs = [
    { id: 'recent', label: 'Recent', perm: 'core.activity.read', view: recentView },
    { id: 'logs', label: 'Logs', perm: 'core.log.read', view: logsView },
    { id: 'audit', label: 'Audit', perm: 'core.audit.read', view: auditView },
  ].filter((t) => can(t.perm));
  if (!tabs.length) return homeNowView(main);
  const current = tabs.find((t) => t.id === tab) || tabs[0];
  // Filtered: DOM append turns a null into the text "null" (see the frame).
  main.append(...[
    el('div', { class: 'page-head' },
      el('div', { class: 'line' }, el('h2', { text: 'Activity' }), helpButton('activity'))),
    tabs.length > 1
      ? el('nav', { class: 'pagetabs', 'aria-label': 'Activity' },
        ...tabs.map((t) => el('a', {
          class: 'chip' + (t === current ? ' on' : ''),
          href: '#' + t.id,
          'aria-current': t === current ? 'page' : null,
          text: t.label,
        })))
      : null,
  ].filter(Boolean));
  current.view(main, true, current.id === tab ? arg : '');
}

/* The Recent tab (1.120.0): every moment of the last seven days, newest
 * first, a page at a time; each opens what it is about, as on Home. Opened
 * at one ("recent/45"), that one is marked and in view. */
export function recentView(main, embedded = false, focus = '') {
  main.append(el('div', { class: 'page-head' },
    el('p', { class: 'lede', text: 'What happened on this device over the last seven days, newest first. '
      + 'For example new devices, cables, sign-ins, and changes kept or rolled back. Click one to open what it’s about.' })));
  const rows = el('div', { class: 'card recentlist' });
  const moreWrap = el('div', { class: 'fwactions' });
  main.append(rows, moreWrap);
  let cursor = 0;
  const want = /^[0-9]+$/.test(focus || '') ? Number(focus) : 0;
  const row = (m) => {
    const cls = 'change' + (m.level === 'bad' ? ' lvlbad' : m.level === 'warn' ? ' lvlwarn' : '');
    const parts = [
      el('span', { class: 'when', text: dateTimeText(m.ts), title: dateTimeText(m.ts) }),
      el('div', { class: 'what' }, el('div', { text: m.text }), m.detail ? el('div', { class: 'dim', text: m.detail }) : null)];
    // A line whose page is this one is not a link to itself.
    const self = m.link === 'recent/' + m.id;
    /* What a firewall change added and took away (1.199.6), folded under
     * its line: the rules themselves, a device's name beside its address. */
    if (m.lines && m.lines.length) {
      parts[1].append(el('details', { class: 'chlines' },
        el('summary', { text: 'What changed in the rules (' + m.lines.length + (m.lines.length === 1 ? ' line)' : ' lines)') }),
        el('div', { class: 'chlinelist' }, ...m.lines.map((l) => el('div', {
          class: 'mono chline' + (l.startsWith('+ ') ? ' chadd' : l.startsWith('- ') ? ' chdel' : ''), text: l })))));
    }
    const node = self || (m.lines && m.lines.length) ? el('div', { class: cls }, ...parts) : el('a', { class: cls + ' rowlink', href: '#' + m.link }, ...parts);
    if (m.id === want) node.classList.add('focus');
    return node;
  };
  const load = async () => {
    try {
      const got = await api('/api/activity?limit=50' + (cursor ? '&before=' + cursor : ''));
      const ms = got.moments || [];
      if (!ms.length && !cursor) rows.append(el('div', { class: 'inner dim', text: 'Nothing has happened yet.' }));
      for (const m of ms) rows.append(row(m));
      if (ms.length) cursor = ms[ms.length - 1].id;
      clear(moreWrap);
      if (got.more) moreWrap.append(busyButton('Show more', load, { class: 'quiet', busy: 'Loading\u2026' }));
      const f = rows.querySelector('.focus');
      if (f && f.scrollIntoView) f.scrollIntoView({ block: 'center' });
      // Further back than the first page: the next, until it is found or there is no more.
      if (want && !f && got.more && ms.length) return load();
    } catch (err) {
      rows.append(el('div', { class: 'err' }, el('span', { text: err.message })));
    }
    return null;
  };
  load();
}

export function logsView(main, embedded = false) {
  main.append(
    el('div', { class: 'page-head' },
      embedded ? null : el('div', { class: 'line' }, el('h2', { text: 'Logs' })),
      el('p', { class: 'lede',
        text: 'The end of each log, newest last. panel doesn’t record each time you read one, '
          + 'because that would drown out everything else.' })));

  const picker = el('div', { class: 'filters' });
  const search = el('input', { type: 'text', placeholder: 'only lines containing\u2026' });
  const out = el('pre', { class: 'conf logbody' });
  /* Its own class (1.93.2): the card has no padding of its own (the log
   * runs edge to edge), so a bare `.value` sat against the card's left
   * edge -- seen in the operator's screenshot. */
  const note = el('div', { class: 'value dim lognote' });
  main.append(el('div', { class: 'card', style: 'padding:0' },
    picker, note, out));

  let current = null;
  let timer = null;

  // Built once: rebuilding it under somebody typing is the fault this panel
  // has fixed four times.
  search.oninput = () => { load(); };

  const draw = (res) => {
    if (!res || res.present === false) {
      out.textContent = '';
      note.textContent = 'This machine has no ' + (current || 'log') + '.';
      return;
    }
    const lines = res.lines || [];
    out.textContent = lines.join('\n');
    note.textContent = lines.length
      ? (res.truncated ? 'The end of the log. Earlier lines aren’t shown.' : '')
      : 'Nothing matches.';
    // Newest last, so the interesting end is the one in view.
    out.scrollTop = out.scrollHeight;
  };

  async function load() {
    if (!current) return;
    const q = search.value.trim();
    try {
      const res = await api('/api/logs/' + encodeURIComponent(current)
        + '?lines=300' + (q ? '&match=' + encodeURIComponent(q) : ''));
      draw(res);
    } catch (err) {
      out.textContent = '';
      note.textContent = err.message;
    }
  }

  api('/api/logs').then(({ logs }) => {
    clear(picker);
    for (const l of logs || []) {
      const chip = el('button', {
        class: 'chip' + (l.readable ? '' : ' dim'),
        text: l.id,
        title: l.readable ? l.about : l.about + ' \u2014 needs core.log.sensitive',
        onclick: () => {
          if (!l.readable) return;
          current = l.id;
          for (const c of picker.querySelectorAll('.chip')) c.classList.toggle('on', c === chip);
          load();
        },
      });
      if (!l.present) chip.classList.add('dim');
      picker.append(chip);
    }
    picker.append(el('span', { class: 'spacer' }), search);

    // The daemons first, which is where the panel itself writes.
    const first = (logs || []).find((l) => l.id === 'daemon' && l.readable && l.present)
      || (logs || []).find((l) => l.readable && l.present);
    if (first) {
      current = first.id;
      for (const c of picker.querySelectorAll('.chip')) {
        c.classList.toggle('on', c.textContent === first.id);
      }
      load();
    } else {
      note.textContent = 'No log on this machine can be read with your permissions.';
    }

    /* Followed while the page is open.
     *
     * Five seconds, which is slow enough not to be a poll worth worrying about
     * and fast enough that a log being written looks live. */
    timer = setInterval(load, 5000);
  }).catch((err) => { note.textContent = err.message; });

  state.cleanup = () => { if (timer) clearInterval(timer); };
}

/* --- audit -------------------------------------------------------------- */

export function auditView(main, embedded = false, focus = '') {
  main.append(
    el('div', { class: 'page-head' },
      embedded ? null : el('div', { class: 'line' }, el('h2', { text: 'Audit' })),
      el('p', { class: 'lede',
        text: 'Append-only. The database refuses updates and deletes, and the broker keeps a separate trail of the privileged verbs it ran.' })));

  /* Search and a cursor, because the trail only grows.
   *
   * It fetched 200 rows and drew them. That is fine for a week and
   * useless for a year: the thing somebody wants is one entry they half
   * remember, and scrolling 200 rows to not find it is the page failing
   * quietly.
   *
   * Server-side, both of them. The table outgrows the browser long
   * before it outgrows SQLite, so filtering here would mean fetching
   * everything in order to hide most of it.
   */
  const search = el('input', {
    type: 'search', class: 'auditsearch',
    placeholder: 'Search the trail',
    'aria-label': 'Search the audit trail',
  });
  const count = el('span', { class: 'auditcount' });
  main.append(el('div', { class: 'auditbar' }, search, count));

  const rows = el('div', { class: 'rows' });
  const moreWrap = el('div', { class: 'fwactions' });
  main.append(rows, moreWrap);

  const PAGE = 50;
  let cursor = 0;
  let shown = 0;
  /* Opened at one entry (1.120.0, "audit/123": an Activity line): the
   * trail from that one back, it open and marked, and a way to the newest. */
  let at = /^[0-9]+$/.test(focus || '') ? Number(focus) : 0;

  const load = async (append) => {
    if (!append) {
      clear(rows);
      clear(moreWrap);
      cursor = 0;
      shown = 0;
    }
    const q = search.value.trim();
    if (q) at = 0;
    const from = cursor || (at ? at + 1 : 0);
    const url = '/api/audit?limit=' + PAGE
      + (q ? '&q=' + encodeURIComponent(q) : '')
      + (from ? '&before=' + from : '');
    try {
      const got = await api(url);
      const entries = got.entries || [];
      if (!entries.length && !shown) {
        rows.append(el('div', { class: 'row' },
          el('span', { class: 'value',
            text: q ? 'Nothing matches that.' : 'Nothing recorded yet.' })));
      }
      if (at && !append) {
        rows.append(el('div', { class: 'row' }, el('a', { href: '#audit', text: 'Show the newest entries' })));
      }
      for (const e of entries) {
        const focus = Boolean(at && e.id === at && !append);
        const r = auditRow(e, focus);
        if (focus && r.scrollIntoView) setTimeout(() => r.scrollIntoView({ block: 'center' }), 0);
        rows.append(r);
      }
      shown += entries.length;
      cursor = entries.length ? entries[entries.length - 1].id : cursor;

      /* Counted as "so far", not as a total: a total would need a second
       * query over the whole table on every keystroke, to answer a
       * question nobody asked. */
      count.textContent = shown
        ? shown + (got.more ? ' shown' : shown === 1 ? ' entry' : ' entries')
        : '';

      clear(moreWrap);
      if (got.more) {
        moreWrap.append(busyButton('Show more', () => load(true),
          { class: 'quiet', busy: 'Loading\u2026' }));
      }
    } catch (err) {
      main.append(el('div', { class: 'err' }, el('span', { text: err.message })));
    }
  };

  /* Debounced, because a search box that fires per keystroke sends a
   * query for every prefix of what somebody is typing -- and the answer
   * to "k" is never wanted. */
  let typing = null;
  if (search.addEventListener) {
    search.addEventListener('input', () => {
      clearTimeout(typing);
      typing = setTimeout(() => load(false), 220);
    });
  }

  load(false);

  /* New records arrive on core.audit and are prepended live. */
  onEvent('core.audit', (e) => {
    if (state.view !== 'audit') return; // not while opened at an older one
    rows.prepend(auditRow(e.data));
  });
}

const RESULT_TAG = { ok: 'ok', denied: 'bad', error: 'bad' };

/* One record, with everything about it a click away.
 *
 * The columns carried what fitted and dropped the rest, so the address a change
 * came from and the request that ties it to the broker's own trail were recorded
 * and then never shown. */
function auditRow(e, focus = false) {
  const open = el('div', { class: 'auditmore', hidden: true });
  let built = false;

  const toggle = () => {
    if (!built) {
      built = true;
      const pairs = [
        ['action', e.action],
        ['detail', e.detail],
        ['target', e.target],
        ['actor', e.actor],
        ['from', e.remote_addr],
        ['request', e.request_id],
        ['recorded', e.ts ? new Date(e.ts).toISOString() : null],
      ].filter(([, v]) => v);
      for (const [k, v] of pairs) {
        open.append(el('div', { class: 'pair' },
          el('span', { class: 'k', text: k }),
          el('span', { class: 'v', text: String(v) })));
      }
    }
    open.hidden = !open.hidden;
  };
  // The entry an Activity line opened (1.120.0): marked, and open.
  const row = el('div', { class: 'row auditrow' + (focus ? ' focus' : ''), onclick: toggle },
    el('span', { class: 'when', text: shortTime(e.ts) }),
    el('div', { class: 'grow' },
      el('div', { class: 'label', text: readable(e) }),
      el('div', { class: 'value', text: [e.actor, e.detail].filter(Boolean).join(' \u00b7 ') })),
    el('span', { class: 'tag ' + (RESULT_TAG[e.result] || 'off'), text: e.result }));

  if (focus) toggle();
  return el('div', {}, row, open);
}

/* --- the tape ----------------------------------------------------------- */

const listeners = new Map();
function onEvent(channel, fn) {
  if (!listeners.has(channel)) listeners.set(channel, new Set());
  listeners.get(channel).add(fn);
  return () => listeners.get(channel).delete(fn);
}

let tapeLines, tapePip, tapeStatus;

/* The tape earned its place while nothing else on screen moved: it was the
 * proof that subscription, permission checks, fan-out and flushing all worked.
 * Now that they do, a fifth of the window is too much rent for it, so it sits
 * shut by default and opens on a click. */
function tapeView() {
  tapePip = el('span', { class: 'pip' });
  tapeStatus = el('span', { text: 'connecting' });
  /* 'tapelines', not 'lines': the Logs page uses '.lines' for its own
   * log viewer, and the two have different padding. They never nest, so
   * nothing was broken -- but two unrelated components sharing a class
   * name is an override waiting to happen, and specificity-check found
   * it. */
  tapeLines = el('div', { class: 'tapelines' });

  const caret = el('span', { text: tapeShut() ? '\u25B4' : '\u25BE' });
  const head = el('div', {
    class: 'head',
    title: 'Show or hide the event stream',
    onclick: () => {
      const shut = !tapeShut();
      document.body.classList.toggle('tape-shut', shut);
      caret.textContent = shut ? '\u25B4' : '\u25BE';
      try { localStorage.setItem('panel.tape', shut ? 'shut' : 'open'); } catch { /* not essential */ }
      if (!shut) tapeLines.scrollTop = tapeLines.scrollHeight;
    },
  }, tapePip, tapeStatus, el('span', { class: 'spacer' }),
     el('span', { text: 'live event stream' }), caret);

  document.body.classList.toggle('tape-shut', tapeShut());

  /* Only where somebody is working on the panel.
   *
   * A live event stream along the bottom of every page is a development
   * tool: it shows the SSE channels delivering, which is how the stream
   * was built and debugged. It is not something the owner of a router
   * wants permanently docked to their screen, and it was the last piece
   * of the panel's own plumbing still on display after the About page
   * was cleared out.
   *
   * The stream itself is untouched -- it is what makes every page live.
   * This is only its visible log.
   */
  if (!(state.server && state.server.dev)) {
    /* The stylesheet reserves --tape-h for the tape whether or not one
     * exists; removing the element does not tell it anything. Without
     * this every page carried a strip of nothing at the bottom, and on a
     * phone the tab bar floated above a gap. */
    document.body.classList.add('no-tape');
    return null;
  }
  document.body.classList.remove('no-tape');

  return el('section', { class: 'tape' }, head, tapeLines);
}

function tapeShut() {
  try {
    return localStorage.getItem('panel.tape') !== 'open';
  } catch {
    return true;
  }
}

function tapePush(channel, text, cls) {
  if (!tapeLines) return;
  const stick = tapeLines.scrollTop + tapeLines.clientHeight >= tapeLines.scrollHeight - 24;
  tapeLines.append(el('div', { class: 'line ' + (cls || '') },
    el('span', { class: 't', text: new Date().toTimeString().slice(0, 8) }),
    el('span', { class: 'c', text: channel }),
    el('span', { class: 'd', text: text })));
  while (tapeLines.childElementCount > 300) tapeLines.removeChild(tapeLines.firstChild);
  if (stick) tapeLines.scrollTop = tapeLines.scrollHeight;
}

/* One connection carries every channel. Browsers cap concurrent HTTP/1.1
 * connections per origin at around six and relayd offers no HTTP/2, so a
 * stream per module would exhaust that budget after a handful of modules. */
function openStream() {
  let es = null, stopped = false, wanted = [];

  async function connect() {
    if (stopped) return;
    if (!wanted.length) {
      /* Ask the server which channels exist and which this account may read,
       * rather than hardcoding a list the core would have to edit every time
       * a module is installed. */
      try {
        const { channels } = await api('/api/channels');
        /* Not Home's cards (1.99.0): Home opens those itself, only while
         * it is showing, so the cards are fetched only while somebody
         * looks at them. */
        wanted = channels.filter((c) => c.permitted && !c.name.startsWith('home.cards.')
          /* Nor the Panels page's (1.101.0): the paired panels are asked
           * for their facts only while that page is showing. */
          && c.name !== 'core.fleet').map((c) => c.name);
      } catch {
        wanted = [];
      }
      if (!wanted.length) {
        tapeStatus.textContent = 'no readable channels';
        return;
      }
    }
    es = new EventSource(at('/api/events?ch=' + encodeURIComponent(wanted.join(','))));

    es.addEventListener('ready', (ev) => {
      const d = JSON.parse(ev.data);
      tapePip.className = 'pip live';
      tapeStatus.textContent = `watching ${d.subscribed.length} channel${d.subscribed.length === 1 ? '' : 's'}`;
      tapePush('core', 'stream open: ' + d.subscribed.join(' '), '');
      for (const r of d.refused || []) tapePush('core', 'refused ' + r, 'gap');
    });

    /* A gap means the server dropped sampled events rather than stall. Charts
     * should draw a discontinuity here, not interpolate across it. */
    es.addEventListener('gap', (ev) => {
      const d = JSON.parse(ev.data);
      for (const [ch, n] of Object.entries(d)) tapePush(ch, `gap: ${n} event(s) dropped`, 'gap');
    });

    es.addEventListener('closed', (ev) => {
      tapePush('core', 'stream closed: ' + (JSON.parse(ev.data).reason || 'server'), 'gap');
    });

    for (const ch of wanted) {
      es.addEventListener(ch, (ev) => {
        const e = JSON.parse(ev.data);
        dispatch(ch, e);
        tapePush(ch, summarise(ch, e));
      });
    }

    es.onerror = () => {
      /* EventSource reconnects on its own and replays via Last-Event-ID; this
       * only reflects that in the UI. */
      tapePip.className = 'pip retry';
      tapeStatus.textContent = 'reconnecting';
    };
  }

  function dispatch(ch, e) {
    for (const fn of listeners.get(ch) || []) {
      try {
        fn(e);
      } catch (err) {
        /* One bad listener must not break the stream for the others, but a
         * swallowed exception here looks exactly like "the data never
         * arrived", which is a miserable thing to debug. */
        console.error('listener for ' + ch + ' threw:', err);
        tapePush(ch, 'listener error: ' + (err && err.message ? err.message : err), 'gap');
      }
    }
    if (ch === 'core.heartbeat' && state.server) state.server.uptime = e.data.uptime;
  }

  connect();
  return { stop() { stopped = true; if (es) es.close(); } };
}

function summarise(ch, e) {
  const d = e.data || {};
  if (ch === 'core.heartbeat') return `up ${duration(d.uptime)}  subs ${d.subscribers}  heap ${d.heap_kb}k  modules ${d.modules}`;
  if (ch === 'core.audit') return `${d.actor || '-'}  ${d.action}  ${d.result}${d.target ? '  ' + d.target : ''}`;
  return JSON.stringify(d);
}

/* --- boot --------------------------------------------------------------- */

(async function boot() {
  try {
    adopt(await api('/api/session'));
    await loadHomePanels();
    // Honour the address that was actually asked for, so a link to a module
    // opens that module rather than the front page.
    state.view = viewFromHash();
    /* Reloaded while managing another panel: still that panel, if it
     * still shares accounts with this one. */
    let again = '';
    try { again = sessionStorage.getItem(PEER_KEY) || ''; } catch { /* none */ }
    if (again && homePanels && homePanels.peers.some((p) => p.fp === again)) {
      await switchPanel(again, state.view);
      return;
    }
    render();
    openWantedAccount();
  } catch {
    signedOut();
  }
})();

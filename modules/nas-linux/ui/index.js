
/* A section's heading with its icon in its hue, from the shell (1.172.0,
 * decision 307); a plain one where the shell has none. */
const LOOKS3 = { 'Shares': ['share', 'pink'], 'Disks': ['disk', 'purple'], 'Backups of other panels': ['archive', 'purple'],
  'Earlier versions': ['clock', 'teal'],
  'Plugged in, not used': ['usb', 'grey'] };
const head3 = (ctx, title) => {
  const k = LOOKS3[title];
  return k && ctx.title ? ctx.title(title, k[0], k[1]) : ctx.el('h3', { class: 'hnhead3', text: title });
};

/* The NAS page (1.115.0; design/appliances.md, "NAS, first part",
 * decisions 93-99; shares at 1.116.0, decisions 100-106): the disks
 * plugged into this machine, and the folders on them shared over SMB.
 *
 * A disk with files on it is used as it is -- mounted at /srv/<name> with
 * its files -- or formatted with btrfs after its name is typed (decisions
 * 93, 94). The disk the machine runs from is shown and never offered.
 * Mounted disks are ejected here before they are unplugged; not while an
 * app keeps anything on one. The apps' folders and data move onto a disk
 * from the Apps page (decisions 95, 97).
 *
 * Formatting, mounting and ejecting are jobs, run by the installer one at
 * a time with the apps' and modules' jobs, and the page shows their steps.
 * Every form is in the drawer, built when it opens; the page redraws on a
 * timer and holds nothing anybody types into.
 */

const IDLE_MS = 10000;
const JOB_MS = 2000;

const STEP = { pending: 'waiting', running: 'running', done: 'done', skipped: 'skipped', failed: 'failed' };
const STEP_KIND = { pending: 'off', running: 'off', done: 'ok', skipped: 'off', failed: 'bad' };
const ACTION = { format: 'Formatting', mount: 'Mounting', eject: 'Ejecting', share: 'Sharing', restore: 'Restoring' };
const ACTION_DONE = { format: 'formatted and mounted', mount: 'mounted', eject: 'ejected', share: 'shared', restore: 'restored' };
const ACCESS = { '': 'No access', read: 'Read', write: 'Read and write' };

// What a filesystem is, in a word somebody knows.
const FS = { btrfs: 'btrfs', ext4: 'ext4 (Linux)', exfat: 'exFAT', ntfs: 'NTFS (Windows)', vfat: 'FAT',
  swap: 'swap', '': 'nothing the panel knows' };

/* --- the new look's words (1.168.0; decisions 289-291) ------------------
 *
 * Plain functions of what the module says, so they are tried without a
 * page: the sentence, a disk's row, one plugged in, a share's, a person's. */

const andNames = (xs) => (xs.length > 1 ? xs.slice(0, -1).join(', ') + ' and ' + xs[xs.length - 1] : xs[0] || '');

/* A disk the panel uses, as a row: its name; what it is, how full, when it
 * was checked; amber with what is wrong first. */
export function mountWords(m, bytes, dateOf) {
  const parts = [];
  let amber = false;
  const bad = (t) => { parts.unshift(t); amber = true; };
  if (m.mirror) parts.push('Mirrored');
  else parts.push(FS[m.fstype] || m.fstype || 'a disk');
  if (m.mounted && m.bytes > 0) parts.push(bytes(m.free) + ' free of ' + bytes(m.bytes));
  const sc = m.scrub;
  if (m.fstype === 'btrfs' && sc && sc.at && sc.state !== 'running') parts.push('checked ' + dateOf(sc.at));
  if (m.op) parts.unshift(m.op === 'balance' ? 'copying onto both disks, ' + (m.copied || 0) + '%' : 'copying onto the new disk');
  if (m.mounted && m.bytes > 0 && m.free * 10 < m.bytes) bad('nearly full');
  if (sc && sc.uncorrectable > 0) bad(sc.uncorrectable + ' damaged ' + (sc.uncorrectable === 1 ? 'copy' : 'copies') + ' found');
  if (m.errors > 0) bad(m.errors + ' read or write ' + (m.errors === 1 ? 'error' : 'errors'));
  if (m.stopped) bad(String(m.stopped));
  if (m.mounted && m.missing) bad('one of its two disks is missing');
  if (!m.mounted) bad(m.held ? 'not mounted: ' + m.held : 'not plugged in');
  return { title: m.name, hint: parts.join(' \u00b7 '), amber };
}

// What a disk is: its model, or the kind of thing it is.
const kindWord = (d) => (String(d.name).startsWith('mmcblk') ? 'SD card'
  : String(d.name).startsWith('nvme') ? 'NVMe disk' : d.usb ? 'USB disk' : 'Disk');

/* A disk plugged in and not used: what it is, what is on it, and what may
 * be done -- nothing for the one the machine runs from. */
export function pluggedWords(d, bytes) {
  const on = (d.parts || []).filter((x) => x.fstype).map((x) => (x.label ? x.label + ', ' : '') + (FS[x.fstype] || x.fstype));
  const held = (d.holders || []).length || (d.parts || []).some((x) => (x.holders || []).length);
  const what = d.system ? 'this device runs from it'
    : d.read_only ? 'read-only'
      : held ? 'in use by ' + ((d.holders || []).join(', ') || 'another volume')
        : on.length ? on.join('; ') : 'nothing on it yet';
  const mountable = (d.parts || []).some((x) => x.can_mount);
  const act = d.system || d.read_only || held ? '' : mountable ? 'Use or format' : 'Format';
  return { title: (d.model || kindWord(d)) + ', ' + bytes(d.bytes), hint: '/dev/' + d.name + ' \u00b7 ' + what, act };
}

/* A share: who may change it and who may read it -- on a disk that cannot
 * be written over a share, everyone reads -- and where it is. */
export function shareWords(sh) {
  const by = (v) => Object.keys(sh.access || {}).filter((u) => sh.access[u] === v).sort();
  const w = sh.writable ? by('write') : [];
  const r = sh.writable ? by('read') : [...by('read'), ...by('write')].sort();
  const who = [w.length ? andNames(w) + ' may change it' : '', r.length ? andNames(r) + ' may read it' : '']
    .filter(Boolean).join('; ') || 'nobody may open it yet';
  return { title: sh.name, hint: (sh.comment ? sh.comment + ' \u00b7 ' : '') + who,
    note: sh.mounted ? '' : sh.disk + ' isn’t here', amber: !sh.mounted };
}

// Somebody using the shares: where from, what they have open, since when.
export function sessionWords(s, clock) {
  const open = (s.shares || []).length ? (s.shares || []).join(', ') : 'nothing open';
  const since = s.since && !/^0001-/.test(s.since) && (s.shares || []).length ? ' \u00b7 since ' + clock(s.since) : '';
  return { title: s.user, hint: 'on ' + s.machine + ' \u00b7 ' + open + since };
}

/* keptWords is one panel whose backups this NAS keeps (1.184.0, decision
 * 371): whether they still come, the last, how many and how much, where. */
export function keptWords(k, bytes, dateTimeOf) {
  const list = k.backups || [];
  const n = list.length;
  const how = k.state === 'done' ? 'every night' : 'not sent here any more';
  const lastOne = k.state === 'done' ? (k.last_at ? 'the last ' + dateTimeOf(k.last_at) : 'none yet, the first one comes tonight') : '';
  const held = n ? (n === 1 ? '1 kept' : n + ' kept') + ', ' + bytes(k.bytes || 0) : 'none kept';
  const disk = k.disk ? 'on ' + k.disk.split('/').pop() : '';
  return { title: k.panel, hint: [how, lastOne, held, disk].filter(Boolean).join(' \u00b7 '), amber: Boolean(k.problem) };
}

/* Earlier versions (1.191.0; decisions 379-380): every btrfs disk is
 * snapshotted each hour, kept hourly for a day and daily for a month. A
 * snapshot's name is its time in UTC, as Samba reads it. */
export function snapDate(name) {
  const m = /^@GMT-(\d{4})\.(\d{2})\.(\d{2})-(\d{2})\.(\d{2})\.(\d{2})$/.exec(String(name));
  return m ? new Date(Date.UTC(+m[1], +m[2] - 1, +m[3], +m[4], +m[5], +m[6])).toISOString() : '';
}

/* A disk's row under Earlier versions: how many, the newest, how far back;
 * why there are none. still: nothing to open. */
export function snapWords(m, dateTimeOf, dateOf) {
  const title = m.name;
  if (m.fstype !== 'btrfs') return { title, hint: 'none, only a btrfs disk keeps earlier versions', still: true };
  if (!m.mounted) return { title, hint: 'not plugged in', still: true };
  const s = m.snapshots || {};
  const list = s.snaps || [];
  const wrong = s.problem ? String(s.problem) : s.paused ? 'none taken now: ' + s.paused : '';
  if (!list.length) {
    return { title, hint: wrong || (s.asked ? 'every hour, the first one within the hour' : 'every hour, looking\u2026'),
      amber: Boolean(wrong), still: true };
  }
  const parts = [list.length === 1 ? 'one kept' : list.length + ' kept', 'the newest ' + dateTimeOf(snapDate(list[0]))];
  if (list.length > 1) parts.push('back to ' + dateOf(snapDate(list[list.length - 1])));
  if (wrong) parts.unshift(wrong);
  return { title, hint: parts.join(' \u00b7 '), amber: Boolean(wrong) };
}

// A file or folder in a snapshot: what it is, when it was saved, and whether it is there now.
export function entryWords(e, bytes, dateTimeOf) {
  const now = e.now === 'gone' ? 'not there now' : e.now === 'changed' ? 'changed since' : 'as it is now';
  const what = e.dir ? 'folder' : e.link ? 'link' : bytes(e.bytes || 0) + ', saved ' + dateTimeOf(e.mtime);
  return { title: e.name, hint: what + ' \u00b7 ' + now, amber: e.now === 'gone' };
}

/* --- choosing a folder to share (1.215.0; the "Panel: Share a folder"
 * canvas, the operator's "OK sounds allgood" of 29 November 2026) -------
 *
 * The share drawer's folder box: the disks, then a disk's folders -- a
 * row chooses one, its arrow opens it -- and the files there greyed, to
 * see what is in it. A folder already shared says so and is not chosen
 * twice. The whole disk may be shared, with a warning, everyone reading
 * it until somebody is given more; a folder inside a share, or holding
 * one, says who reaches it already. */

const plural = (n, one, many) => n + ' ' + (n === 1 ? one : many);
const MAX_COUNT = 1000; // nas.MaxCount
const under = (p, at) => p === at || p.startsWith(at + '/');

/* What a folder holds, as its row's hint: "2 folders, 1 file", "Empty",
 * "1000+ things"; "couldn't be looked into". */
export function folderCountWords(d) {
  if (d.unread) return 'couldn\u2019t be looked into';
  const f = d.folders || 0;
  const n = d.files || 0;
  if (f + n >= MAX_COUNT) return MAX_COUNT + '+ things';
  if (!f && !n) return 'Empty';
  return [f ? plural(f, 'folder', 'folders') : '', n ? plural(n, 'file', 'files') : ''].filter(Boolean).join(', ');
}

// The share already of a folder, other than the one being changed.
export function sharedAs(path, shares, was) {
  return (shares || []).find((s) => s.path === path && s.name !== was) || null;
}

const whoOf = (s) => andNames(Object.keys(s.access || {}).sort());

/* What is said under the box of the folder chosen: the whole disk's
 * warning (amber), the shares it is inside of -- who reaches it already
 * -- and those inside it. Nothing for a folder alone. */
export function choiceNotes(path, mount, shares, was) {
  const others = (shares || []).filter((s) => s.name !== was && s.path !== path);
  const out = [];
  if (mount && path === mount.at) {
    out.push({ amber: true, text: 'This shares the whole of ' + mount.name + ': every folder on it, the ones shared on their own too. '
      + 'Its earlier versions and the apps\u2019 own data stay hidden. Folders an app or Syncthing made keep their owners, so they stay read-only here. '
      + 'Everyone reads it, until you give somebody Read and write below.' });
  }
  const outer = others.filter((s) => path !== s.path && under(path, s.path));
  for (const s of outer) {
    const who = whoOf(s);
    out.push({ amber: false, text: 'Inside ' + s.name + ', which is shared.' + (who ? ' ' + who + ' can already open this folder through ' + s.name + '.' : '') });
  }
  const inner = others.filter((s) => under(s.path, path) && s.path !== path).map((s) => s.name).sort();
  if (inner.length && !(mount && path === mount.at)) {
    out.push({ amber: false, text: andNames(inner) + (inner.length === 1 ? ', shared on its own, is' : ', shared on their own, are')
      + ' inside it: whoever opens this share sees ' + (inner.length === 1 ? 'it' : 'them') + ' too.' });
  }
  return out;
}

/* A new folder's name as typed, or why it can't be one: one name, not
 * hidden, none of what Samba can't take. */
export function newFolderName(typed) {
  const n = String(typed || '').trim();
  if (!n) return { problem: 'Type the new folder\u2019s name.' };
  if (n.includes('/')) return { problem: 'One folder at a time: no / in its name.' };
  if (n.startsWith('.')) return { problem: 'A name starting with a dot would be hidden.' };
  if (/["\\%\n\r\t]/.test(n)) return { problem: 'A folder\u2019s name can\u2019t have " \\ or % in it.' };
  if (n === 'panel-apps') return { problem: 'That name is the apps\u2019 own.' };
  return { name: n };
}

/* The sentence at the top: what is wrong with a disk first; then how the
 * disks are and how much is free; then who is using the shares. */
export function nasSentence(got, sessions, bytes) {
  if (!got) return 'Reading the disks\u2026';
  if (got.unavailable) return 'The disks couldn’t be read.';
  const mounts = got.mounts || [];
  if (!mounts.length) {
    const plugged = (got.disks || []).filter((d) => !d.system).length;
    return plugged ? 'No disk is in use yet. ' + (plugged === 1 ? 'One is' : plugged + ' are') + ' plugged in. You can use it as it is, or format it.'
      : 'No disk is in use yet. Plug one in to start.';
  }
  const worst = mounts.find((m) => !m.mounted) || mounts.find((m) => m.missing) || mounts.find((m) => m.errors > 0)
    || mounts.find((m) => m.free * 10 < m.bytes);
  const parts = [];
  if (worst) {
    // Started with words, not the name: a disk's name is lower case, and stays as it is.
    parts.push(!worst.mounted ? 'The disk ' + worst.name + ' isn’t plugged in.'
      : worst.missing ? 'One of the two disks of ' + worst.name + ' is missing.'
        : worst.errors > 0 ? 'The disk ' + worst.name + ' has had ' + worst.errors + ' read or write ' + (worst.errors === 1 ? 'error' : 'errors') + '.'
          : 'The disk ' + worst.name + ' is nearly full.');
  } else {
    // Every disk is mounted here: one that is not is the worst, above.
    const free = mounts.reduce((n, m) => n + (m.free || 0), 0);
    const n = mounts.length;
    parts.push((n === 1 ? 'The disk is' : n === 2 ? 'Both disks are' : 'All ' + n + ' disks are') + ' well, ' + bytes(free) + ' free.');
  }
  const people = [...new Set((sessions || []).map((s) => s.user))];
  const shares = (got.shares || []).length;
  if (people.length) parts.push(andNames(people) + (people.length === 1 ? ' is' : ' are') + ' using the shares.');
  else if (shares) parts.push((shares === 1 ? 'One share' : shares + ' shares') + ', nobody using them now.');
  else parts.push('Nothing is shared yet.');
  return parts.join(' ');
}

/* The shares are reached at home (1.175.0, decision 331): not through the
 * relay, which carries the panel's pages and nothing else. */
const AWAY = 'These work at home. From anywhere else, connect with the VPN first.';

/* hereOf asks the machine where it is at home: its name and addresses, or
 * null when it cannot say (an older panel, an error). */
export async function hereOf(core) {
  try {
    const got = await core('/api/hostname');
    return got && got.name ? { name: String(got.name), addresses: (got.addresses || []).map(String) } : null;
  } catch {
    return null;
  }
}

export default async function mount(ctx) {
  const { el, clear, api, fmt } = ctx;
  /* The icons of the rows (1.116.0). A shell from before them has none:
   * the page is drawn plainer, not broken. */
  const icon = ctx.icon || (() => el('span'));

  const field = (label, control, hint) => el('label', { class: 'fwfield' },
    el('span', { class: 'fwlabel', text: label }), control,
    hint ? el('span', { class: 'fwhint', text: hint }) : null);
  const say = (box, text, kind) => {
    clear(box);
    if (text) box.append(el('div', { class: kind || 'err' }, el('span', { text })));
    box.hidden = !text;
  };
  const why = (err) => String(err && err.message ? err.message : err);
  // "30 Sep 2026" (1.117.2); a shell from before it writes the browser's own.
  const dateOf = (at) => (fmt.date ? fmt.date(at) : new Date(at).toLocaleDateString());
  /* Words with paths among them (1.117.0): the paths in mono, the words in
   * the page's face. A part is a string, or { path }. */
  const words = (box, ...partsOf) => {
    clear(box);
    for (const x of partsOf.flat(Infinity)) {
      if (x === null || x === undefined || x === '') continue;
      if (typeof x !== 'object') box.append(el('span', { text: String(x) }));
      else if (x.tagName || x.nodeType) box.append(x); // a node already made
      else box.append(el('span', { class: 'inpath', text: x.path }));
    }
    return box;
  };
  const sep = (xs) => xs.filter((x) => x !== null && x !== undefined && x !== '')
    .flatMap((x, i) => (i ? [', ', x] : [x]));

  let busy = 0;
  let last = null;
  let refresh = async () => {};
  const canManage = () => Boolean(last && last.can_manage);
  const running = () => Boolean(last && last.job && last.job.state === 'running');

  // One press: counted, so no refresh lands mid-way; said where it happened.
  const act = (label, working, fn, box, opts) => ctx.button(label, async () => {
    busy++;
    say(box, '');
    let got;
    try {
      got = await fn();
      if (got && got.ok === false) say(box, got.problem || 'That didn’t work.');
    } catch (err) {
      say(box, why(err));
    } finally {
      busy--;
    }
    await refresh();
    return got;
  }, Object.assign({ busy: working }, opts || {}));

  const nameHint = 'Lower-case letters and digits, starting with a letter. It is mounted at /srv/<name>.';

  /* --- the drawers ------------------------------------------------------- */

  const openFormat = (d) => ctx.drawer.open('Format ' + (d.model || d.name) + '?', (body) => {
    const said = el('div');
    said.hidden = true;
    const name = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false', value: d.suggest || '' });
    const typed = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false' });
    const go = act('Erase and format', 'Starting\u2026', async () => {
      const got = await api('/format', { method: 'POST',
        body: { disk: d.name, name: name.value.trim(), typed: typed.value.trim() } });
      if (got && got.ok !== false) ctx.drawer.close();
      return got;
    }, said, { class: 'danger' });
    const what = (d.parts || []).filter((p) => p.fstype).map((p) => FS[p.fstype] || p.fstype);
    body.append(
      el('p', { class: 'lede', text: 'Everything on ' + describe(d) + ' is erased'
        + (what.length ? ', including what is on it now (' + what.join(', ') + ')' : '') + '. It gets one '
        + 'btrfs filesystem, which checks every file against silent damage, and is mounted at /srv/<name>.' }),
      field('Its name', name, nameHint),
      field('Type ' + d.name + ' to erase it', typed),
      el('div', { class: 'fwactions' }, go), said);
  });

  const openMount = (d, p) => ctx.drawer.open('Use ' + (p.label || p.name) + ' as it is', (body) => {
    const said = el('div');
    said.hidden = true;
    const name = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false', value: p.suggest || '' });
    const go = act('Mount it', 'Starting\u2026', async () => {
      const got = await api('/mount', { method: 'POST', body: { part: p.name, name: name.value.trim() } });
      if (got && got.ok !== false) ctx.drawer.close();
      return got;
    }, said, { class: 'root' });
    const linuxPerms = p.fstype === 'btrfs' || p.fstype === 'ext4';
    body.append(
      el('p', { class: 'lede', text: 'Its files stay as they are. panel mounts it at /srv/<name> every time it '
        + 'starts, and whenever the disk is plugged in.' }),
      linuxPerms ? null : el('p', { class: 'dim', text: FS[p.fstype] + ' doesn’t keep Linux owners or permissions. '
        + 'So apps can read from it (for example a film library for Jellyfin), but can’t write to it. An app\u2019s own data '
        + 'and Syncthing\u2019s folders need a btrfs or ext4 disk.' }),
      field('Its name', name, nameHint),
      el('div', { class: 'fwactions' }, go), said);
  });


  /* A share: its name, its folder -- chosen in the folder box (1.215.0):
   * a disk, then folders, opened and chosen; files greyed -- and who may
   * read and who may write (decisions 102, 103). Every account is listed;
   * one that cannot sign in to shares yet says why. */
  const openShare = (sh) => ctx.drawer.open(sh ? 'Share ' + sh.name : 'Share a folder', (body) => {
    const said = el('div');
    said.hidden = true;
    const disks = ((last && last.mounts) || []).filter((m) => m.mounted);
    const shares = (last && last.shares) || [];
    const was = sh ? sh.name : '';
    const mountOf = (p) => disks.find((m) => p === m.at || p.startsWith(m.at + '/')) || null;
    const relOf = (m, p) => (p === m.at ? '' : p.slice(m.at.length + 1));

    // What is chosen: a disk and a path on it ('' the whole disk), or nothing yet.
    let chosen = null;
    if (sh) {
      const m = mountOf(sh.path);
      if (m) chosen = { m, rel: relOf(m, sh.path), made: false };
    }
    // Where the box is: a disk and a folder on it, or the disks (m null).
    let view = { m: disks.length === 1 ? disks[0] : null, rel: '' };
    if (chosen && chosen.rel) view = { m: chosen.m, rel: chosen.rel.split('/').slice(0, -1).join('/') };
    else if (chosen && disks.length > 1) view = { m: null, rel: '' };
    let seq = 0;
    let filesOpen = false;
    let making = false;
    let got = null; // the folder listed

    const name = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false', value: sh ? sh.name : '' });
    name.addEventListener('input', () => { name.dataset.typed = '1'; });
    const pathOf = (c) => (c.rel ? c.m.at + '/' + c.rel : c.m.at);
    const lastName = (c) => (c.rel ? c.rel.split('/').pop() : c.m.name);

    const box = el('div', { class: 'sllist nsfolders' });
    const crumbs = el('div', { class: 'nscrumbs nsfcrumbs' });
    const rows = el('div', {});
    const chosenLine = el('div', { class: 'fwhint nschosen' });
    const notes = el('div', { class: 'nsnotes' });
    box.append(crumbs, rows);
    const summary = el('div', { class: 'slrow nsstill nsfsummary' });

    const pick = {};
    const choose = (c) => {
      chosen = c;
      if (!sh && !name.dataset.typed) name.value = lastName(c);
      // The whole disk: everyone reads it, until somebody is given more on purpose.
      if (!c.rel) for (const s of Object.values(pick)) if (s.value === 'write') s.value = 'read';
      paint();
    };

    const radio = (on) => el('span', { class: 'nsradio' + (on ? ' on' : ''), 'aria-hidden': 'true' });
    const rowOf = (opts) => {
      const r = el('div', { class: 'nsfrow' + (opts.on ? ' on' : '') + (opts.taken ? ' taken' : '') });
      const b = el('button', { type: 'button', class: 'nsfpick', 'aria-pressed': opts.on ? 'true' : 'false' },
        radio(opts.on), el('span', { class: 'ic' }, icon(opts.icon, 18)),
        el('span', { class: 'grow' }, el('span', { class: 'slname', text: opts.title }),
          el('span', { class: 'slhint' + (opts.amber ? ' amber' : ''), text: opts.hint })),
        opts.tag ? el('span', { class: 'tag ok', text: opts.tag }) : null);
      if (opts.taken) b.disabled = true;
      else b.onclick = opts.choose;
      r.append(b);
      if (opts.open) {
        const o = el('button', { type: 'button', class: 'nsfopen', 'aria-label': 'Open ' + opts.title, text: '›' });
        o.onclick = opts.open;
        r.append(o);
      }
      return r;
    };
    const still = (text) => el('div', { class: 'slrow nsstill' }, el('span', { class: 'slhint', text }));

    const paintCrumbs = () => {
      clear(crumbs);
      const trail = [];
      if (disks.length > 1) trail.push({ label: 'Disks', to: { m: null, rel: '' } });
      if (view.m) {
        trail.push({ label: view.m.name, to: { m: view.m, rel: '' } });
        const segs = view.rel ? view.rel.split('/') : [];
        segs.forEach((x, i) => trail.push({ label: x, to: { m: view.m, rel: segs.slice(0, i + 1).join('/') } }));
      }
      trail.forEach((c, i) => {
        if (i) crumbs.append(el('span', { 'aria-hidden': 'true', text: '/' }));
        const b = el('button', { type: 'button', class: 'nscrumb', text: c.label });
        if (i === trail.length - 1) b.setAttribute('aria-current', 'location');
        else b.onclick = () => go(c.to);
        crumbs.append(b);
      });
    };

    const paintRows = () => {
      clear(rows);
      if (!view.m) {
        // The disks: each chosen whole, or opened.
        for (const m of disks) {
          rows.append(rowOf({ icon: 'disk', title: m.name, on: chosen && chosen.m === m && !chosen.rel,
            hint: m.writable ? mountWords(m, fmt.bytes, dateOf).hint : (FS[m.fstype] || m.fstype) + ': read only over a share',
            amber: !m.writable, tag: sharedAs(m.at, shares, was) ? 'shared as ' + sharedAs(m.at, shares, was).name : '',
            taken: Boolean(sharedAs(m.at, shares, was)), choose: () => choose({ m, rel: '', made: false }), open: () => go({ m, rel: '' }) }));
        }
        if (!disks.length) rows.append(still('No disk is mounted to share a folder on.'));
        return;
      }
      if (!got) { rows.append(still('Reading…')); return; }
      if (got.ok === false) { rows.append(still('Nothing to show.')); return; }
      const m = view.m;
      const dirs = got.dirs || [];
      for (const d of dirs) {
        const rel = view.rel ? view.rel + '/' + d.name : d.name;
        const other = sharedAs(m.at + '/' + rel, shares, was);
        rows.append(rowOf({ icon: 'folder', title: d.name, hint: folderCountWords(d), tag: other ? 'shared as ' + other.name : '',
          taken: Boolean(other), on: chosen && chosen.m === m && chosen.rel === rel,
          choose: () => choose({ m, rel, made: false }), open: d.unread ? null : () => go({ m, rel }) }));
      }
      // A new folder chosen here, not made yet: a row of its own.
      if (chosen && chosen.made && chosen.m === m && chosen.rel.split('/').slice(0, -1).join('/') === view.rel) {
        rows.append(rowOf({ icon: 'folder', title: lastName(chosen), hint: 'made when you share it', tag: 'new', on: true, choose: () => {} }));
      }
      if (got.more_dirs) rows.append(still('And ' + plural(got.more_dirs, 'more folder', 'more folders') + ', not listed.'));
      if (!dirs.length && !(got.files || []).length) rows.append(still('Empty.'));
      const files = got.files || [];
      const nFiles = files.length + (got.more_files || 0);
      if (nFiles) {
        const t = el('button', { type: 'button', class: 'nsftoggle', 'aria-expanded': filesOpen ? 'true' : 'false' },
          el('span', { class: 'nsfarrow', 'aria-hidden': 'true', text: filesOpen ? '▾' : '▸' }),
          el('span', { class: 'ic' }, icon('copy', 18)),
          el('span', { class: 'grow', text: plural(nFiles, 'file', 'files') + ' here' }),
          el('span', { class: 'slhint', text: filesOpen ? 'Hide' : 'Show' }));
        t.onclick = () => { filesOpen = !filesOpen; paint(); };
        rows.append(t);
        if (filesOpen) {
          for (const f of files) {
            rows.append(el('div', { class: 'nsffile' }, el('span', { class: 'grow', text: f.name }),
              el('span', { text: f.link ? 'link' : fmt.bytes(f.bytes || 0) })));
          }
          if (got.more_files) rows.append(el('div', { class: 'nsffile' }, el('span', { class: 'grow', text: 'And ' + got.more_files + ' more' })));
        }
      }
      // A new folder, here.
      const here = view.rel ? view.rel.split('/').pop() : m.name;
      if (!m.writable) return; // made on another computer
      if (!making) {
        const add = el('button', { type: 'button', class: 'nsfnew' }, el('span', { 'aria-hidden': 'true', text: '+' }),
          el('span', { text: 'New folder in ' + here }));
        add.onclick = () => { making = true; paint(); };
        rows.append(add);
        return;
      }
      const input = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false', 'aria-label': 'New folder in ' + here });
      const why2 = el('div', { class: 'fwhint' });
      const ok = el('button', { type: 'button', class: 'btn root', text: 'Choose it' });
      const no = el('button', { type: 'button', class: 'btn', text: 'Cancel' });
      ok.onclick = () => {
        const n = newFolderName(input.value);
        if (n.problem) { why2.textContent = n.problem; return; }
        const rel = view.rel ? view.rel + '/' + n.name : n.name;
        if (dirs.some((d) => d.name === n.name) || files.some((f) => f.name === n.name)) { why2.textContent = n.name + ' is there already.'; return; }
        making = false;
        choose({ m, rel, made: true });
      };
      no.onclick = () => { making = false; paint(); };
      rows.append(el('div', { class: 'nsfmake' }, field('New folder in ' + here, input), el('div', { class: 'fwactions' }, ok, no), why2));
    };

    const paintChosen = () => {
      clear(notes);
      if (!chosen) {
        words(chosenLine, 'Choose a folder: tap it to choose it, its arrow to look inside.');
        return;
      }
      const p = pathOf(chosen);
      words(chosenLine, 'Shares ', { path: p }, chosen.made ? ', a new folder' : '', '.');
      for (const n of choiceNotes(p, chosen.m, shares, was)) {
        notes.append(el('p', { class: n.amber ? 'nswarn' : 'dim', text: n.text }));
      }
      if (sh) {
        clear(summary).append(el('span', { class: 'ic' }, icon(chosen.rel ? 'folder' : 'disk', 18)),
          el('span', { class: 'grow' }, el('span', { class: 'slname', text: [chosen.m.name, ...(chosen.rel ? chosen.rel.split('/') : [])].join(' / ') }),
            el('span', { class: 'slhint inpath', text: p })));
        const change = el('button', { type: 'button', class: 'btn', text: box.hidden ? 'Change…' : 'Keep it' });
        change.onclick = () => { box.hidden = !box.hidden; paint(); };
        summary.append(change);
      }
    };

    function paint() {
      paintCrumbs();
      paintRows();
      paintChosen();
    }

    async function go(to) {
      view = to;
      making = false;
      filesOpen = false;
      got = null;
      say(said, '');
      paint();
      if (!view.m) return;
      const mine = ++seq;
      let res;
      try {
        res = await api('/folders/browse', { method: 'POST', body: { name: view.m.name, path: view.rel } });
      } catch (err) {
        res = { ok: false, problem: why(err) };
      }
      if (mine !== seq) return; // another folder asked for since
      got = res || { ok: false };
      if (got.ok === false) say(said, got.problem || 'The folder couldn’t be read.');
      paint();
    }

    const comment = el('input', { type: 'text', autocomplete: 'off', value: sh ? sh.comment || '' : '' });
    const accountRows = ((last && last.accounts) || []).map((a) => {
      const sel = el('select', { 'aria-label': 'Access for ' + a.name },
        ...Object.entries(ACCESS).map(([v, t]) => el('option', { value: v, text: t })));
      sel.value = (sh && sh.access && sh.access[a.name]) || '';
      sel.disabled = a.too_long;
      pick[a.name] = sel;
      const note = a.too_long ? 'Its name is too long for shares.'
        : a.share_only ? 'An account for shares only.'
        : a.disabled ? 'The account is disabled, so it can’t open shares.'
          : a.share_password ? '' : 'Can’t open shares yet. panel sets its share password the next time ' + a.name
            + ' signs in to panel, or changes their password. A locked account, or one that has to '
            + 'choose a new password first, waits until then too.';
      return el('div', { class: 'frow' },
        el('span', { class: 'ic' }, icon('person', 18)),
        el('div', { class: 'what' }, el('div', { class: 'name', text: a.name }),
          note ? el('div', { class: 'who', text: note }) : null),
        sel);
    });
    const save = act(sh ? 'Save' : 'Share it', 'Starting…', async () => {
      const access = {};
      for (const [u, sel] of Object.entries(pick)) if (sel.value) access[u] = sel.value;
      if (!disks.length) return { ok: false, problem: 'No disk is mounted to share a folder on.' };
      if (!chosen) return { ok: false, problem: 'Choose the folder to share.' };
      const res = await api('/share', { method: 'POST', body: { name: name.value.trim(), was,
        path: pathOf(chosen), comment: comment.value.trim(), access } });
      if (res && res.ok !== false) ctx.drawer.close();
      return res;
    }, said, { class: 'root' });
    const actions = el('div', { class: 'fwactions' }, save);
    if (sh) {
      actions.append(act('Stop sharing', 'Stopping…', async () => {
        const res = await api('/share/remove', { method: 'POST', body: { name: sh.name } });
        if (res && res.ok !== false) ctx.drawer.close();
        return res;
      }, said, { class: 'danger' }));
    }
    // Changing a share: its folder said, the box behind Change….
    if (sh && chosen) box.hidden = true;
    body.append(...[
      el('p', { class: 'lede', text: 'Choose a folder on one of your disks. Computers and phones on your network open it with the name and password of '
        + 'an account you give access here. That’s a panel account, or a share-only account you make on the Accounts page. '
        + 'Nobody else can open it, and there’s no guest access.' }),
      el('div', { class: 'fwfield' }, ...[el('span', { class: 'fwlabel', text: 'Folder' }), sh && chosen ? summary : null, box, chosenLine, notes].filter(Boolean)),
      field('Its name on the network', name, 'Filled in from the folder. Letters, digits, spaces, dots and dashes, up to 32.'),
      field('Description', comment, 'Optional. Some computers show it next to the name.'),
      el('div', { class: 'box' }, el('div', { class: 'boxhead' }, el('span', { text: 'Who may open it' })), ...accountRows),
      sh ? el('p', { class: 'dim', text: 'If you stop sharing, the folder and its files stay as they are.' }) : null,
      actions, said].filter(Boolean));
    go(view);
  });

  /* --- mirrors (1.119.0; decisions 111-115) ------------------------------ */

  // A disk of a mirror, in words: "the USB disk, 234G (/dev/sda1)".
  const devWords = (x) => {
    const what = x.model ? x.model : 'the ' + (String(x.disk || '').startsWith('mmcblk') ? 'SD card'
      : String(x.disk || '').startsWith('nvme') ? 'NVMe disk' : x.usb ? 'USB disk' : 'disk');
    return [what + (x.bytes ? ', ' + fmt.bytes(x.bytes) : '') + ' (', { path: '/dev/' + x.part }, ')'];
  };
  const targetText = (t) => (t.model || (t.usb ? 'USB disk' : 'Disk')) + ', ' + fmt.bytes(t.bytes) + ' (/dev/' + t.disk + ')'
    + (t.fits ? '' : ', too small for what’s on it');

  /* Making a mirror, or putting a disk in place of a missing one: the disk
   * chosen is erased, so its name is typed, as formatting asks. */
  const openMirror = (m, replace) => ctx.drawer.open(replace ? 'Replace the missing disk of ' + m.name
    : 'Mirror ' + m.name + ' onto a second disk', (body) => {
    const said = el('div');
    said.hidden = true;
    const targets = m.targets || [];
    const fit = targets.filter((t) => t.fits);
    body.append(el('p', { class: 'lede', text: replace
      ? 'Everything on ' + m.name + ' has one copy now, on the disk that’s left. panel erases the disk you choose here, and '
        + 'puts the other copy on it. Until that’s done, you can still use the files on the disk that’s left.'
      : 'Everything on ' + m.name + ' is copied onto the second disk. From then on, every file is on both disks, '
        + 'so either disk can fail without losing anything. ' + m.name + ' stays where it is, and you can use its files '
        + 'while panel makes the copy. On a big disk that takes a few hours.' }));
    if (!fit.length) {
      body.append(el('p', { class: 'err', text: targets.length
        ? 'No disk plugged in can hold what is on ' + m.name + ' (' + fmt.bytes(Math.max(0, (m.bytes || 0) - (m.free || 0)))
          + '). Plug in a bigger one.'
        : 'No other disk is plugged in. Plug one in and it shows up here. panel erases it when you choose it.' }));
      return;
    }
    // One too small is listed, and cannot be chosen: it says why.
    const pick = el('select', {}, ...targets.map((t) => el('option', { value: t.disk, text: targetText(t),
      disabled: t.fits ? undefined : 'disabled' })));
    pick.value = fit[0].disk;
    const holds = el('p', { class: 'dim' });
    const typedLabel = el('span', { class: 'fwlabel' });
    const typed = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false' });
    const sayHolds = () => {
      const t = targets.find((x) => x.disk === pick.value) || fit[0];
      typedLabel.textContent = 'Type ' + t.disk + ' to erase it';
      holds.textContent = replace ? '' : t.bytes < (m.bytes || 0)
        ? 'The mirror then holds about ' + fmt.bytes(t.bytes) + ', the size of the smaller disk.'
        : 'The mirror holds what ' + m.name + ' holds now, about ' + fmt.bytes(m.bytes || 0) + '.';
      holds.hidden = !holds.textContent;
    };
    pick.addEventListener('change', sayHolds);
    sayHolds();
    const go = act(replace ? 'Erase it and use it' : 'Erase it and mirror', 'Starting\u2026', async () => {
      const got = await api(replace ? '/replace' : '/mirror', { method: 'POST',
        body: { name: m.name, target: pick.value, typed: typed.value.trim() } });
      if (got && got.ok !== false) ctx.drawer.close();
      return got;
    }, said, { class: 'danger fill' });
    body.append(field('The disk', pick, 'Everything on it now is erased.'), holds,
      el('label', { class: 'fwfield' }, typedLabel, typed),
      el('div', { class: 'fwactions' }, go), said);
  });

  /* Taking a disk out of a mirror, or going on without the missing one:
   * nothing is erased that is still in use, so the mirror's name is typed. */
  const openUnmirror = (m, missing) => ctx.drawer.open(missing ? 'Go on with one disk?' : 'Stop mirroring ' + m.name + '?', (body) => {
    const said = el('div');
    said.hidden = true;
    const devs = m.devices || [];
    const pick = el('select', {}, ...devs.map((x) => el('option', { value: x.part,
      text: (x.model || (x.usb ? 'USB disk' : 'Disk')) + ', ' + fmt.bytes(x.bytes || 0) + ' (/dev/' + x.part + ')' })));
    const typed = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false' });
    const go = act(missing ? 'Go on with one disk' : 'Take it out', 'Starting\u2026', async () => {
      const got = await api('/unmirror', { method: 'POST',
        body: { name: m.name, which: missing ? 'missing' : pick.value, typed: typed.value.trim() } });
      if (got && got.ok !== false) ctx.drawer.close();
      return got;
    }, said, { class: 'danger fill' });
    body.append(...[el('p', { class: 'lede', text: missing
      ? 'The missing disk is forgotten, and ' + m.name + ' carries on as a disk of its own. panel doesn’t touch its files, '
        + 'but from then on they have one copy. To keep two, put another disk in its place instead.'
      : 'Everything goes onto one disk, and panel takes the other out of ' + m.name + '. That disk is then empty. You can '
        + 'unplug it or use it for something else. The files stay where they are, with one copy from then on.' }),
    missing ? null : field('The disk taken out', pick),
    field('Type ' + m.name + ' to confirm', typed),
    el('div', { class: 'fwactions' }, go), said].filter(Boolean));
  });

  /* Mounting a mirror from the disk here although the other was used alone
   * last (that one is dead, say): what was written there meanwhile is lost,
   * so the mirror's name is typed (second review, 1.119.0). */
  const openUnhold = (m) => ctx.drawer.open('Use the disk here for ' + m.name + '?', (body) => {
    const said = el('div');
    said.hidden = true;
    const typed = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false' });
    const go = act('Use this disk', 'Noting it\u2026', async () => {
      const got = await api('/unhold', { method: 'POST', body: { name: m.name, typed: typed.value.trim() } });
      if (got && got.ok !== false) ctx.drawer.close();
      return got;
    }, said, { class: 'danger fill' });
    body.append(el('p', { class: 'lede', text: m.name + ' was last used from its other disk only. If that disk is lost '
      + 'for good, panel can mount ' + m.name + ' from the disk here instead, as it was before. Anything written to the '
      + 'other disk since then is lost. If you can still plug the other disk in, do that instead.' }),
    field('Type ' + m.name + ' to confirm', typed),
    el('div', { class: 'fwactions' }, go), said);
  });

  /* Earlier versions of a disk (1.191.0, decision 380): a time chosen,
   * then folders opened, and a file or a folder restored -- where it was,
   * or beside what is there now; nothing is written over. */
  const dateTimeOf = (at) => (fmt.dateTime ? fmt.dateTime(at) : dateOf(at));
  const openSnaps = (name) => {
    const m = ((last && last.mounts) || []).find((x) => x.name === name);
    const snaps = (m && m.snapshots && m.snapshots.snaps) || [];
    if (!snaps.length) return;
    ctx.drawer.open('Earlier versions on ' + name, (body) => {
      let snap = snaps[0];
      let at = '';
      let seq = 0;
      const said = el('div');
      said.hidden = true;
      const pick = el('select', {}, ...snaps.map((x) => el('option', { value: x, text: dateTimeOf(snapDate(x)) })));
      const crumbs = el('div', { class: 'nscrumbs' });
      const list = el('div', { class: 'sllist' });
      const more = el('p', { class: 'dim' });
      more.hidden = true;
      const restoreBtn = (rel, what) => {
        const b = act('Restore', 'Restoring…', async () => {
          const got = await api('/snapshots/restore', { method: 'POST', body: { name, snap, path: rel } });
          if (got && got.ok !== false) ctx.drawer.close();
          return got;
        }, said, { class: 'quiet' });
        b.setAttribute('aria-label', 'Restore ' + what);
        b.disabled = running();
        if (b.disabled) b.title = 'Not while another job runs.';
        // In a row that opens a folder: pressed, it does not open it too.
        const box = el('span', { class: 'nsact' }, b);
        box.onclick = (e) => { if (e && e.stopPropagation) e.stopPropagation(); };
        return box;
      };
      const paintCrumbs = () => {
        const segs = at ? at.split('/') : [];
        const trail = [{ label: name, rel: '' }, ...segs.map((x, i) => ({ label: x, rel: segs.slice(0, i + 1).join('/') }))];
        clear(crumbs);
        trail.forEach((c, i) => {
          if (i) crumbs.append(el('span', { 'aria-hidden': 'true', text: '/' }));
          const b = el('button', { type: 'button', class: 'nscrumb', text: c.label });
          if (i === trail.length - 1) b.setAttribute('aria-current', 'location');
          else b.onclick = () => go(c.rel);
          crumbs.append(b);
        });
      };
      const go = async (rel) => {
        at = rel;
        const mine = ++seq;
        paintCrumbs();
        say(said, '');
        clear(list).append(el('div', { class: 'slrow nsstill' }, el('span', { class: 'slhint', text: 'Reading…' })));
        more.hidden = true;
        let got;
        try {
          got = await api('/snapshots/browse', { method: 'POST', body: { name, snap, path: rel } });
        } catch (err) {
          got = { ok: false, problem: why(err) };
        }
        if (mine !== seq) return; // another folder or time asked for since
        if (!got || got.ok === false) {
          clear(list).append(el('div', { class: 'slrow nsstill' }, el('span', { class: 'slhint', text: 'Nothing to show.' })));
          say(said, (got && got.problem) || 'The snapshot couldn’t be read.');
          return;
        }
        const rows = (got.entries || []).map((e) => {
          const rel2 = rel ? rel + '/' + e.name : e.name;
          const w = entryWords(e, fmt.bytes, dateTimeOf);
          const text = el('span', { class: 'grow' }, el('span', { class: 'slname', text: w.title }),
            el('span', { class: 'slhint' + (w.amber ? ' amber' : ''), text: w.hint }));
          const may = canManage() ? restoreBtn(rel2, w.title) : null;
          if (!e.dir) return el('div', { class: 'slrow nsstill' }, el('span', { class: 'ic' }, icon('copy', 18)), text, may);
          const row = el('div', { class: 'slrow aprow', tabindex: '0', role: 'button', 'aria-label': 'Open ' + w.title },
            el('span', { class: 'ic' }, icon('folder', 18)), text, may, chev());
          row.onclick = () => go(rel2);
          row.onkeydown = (ev) => { if (ev.key === 'Enter' || ev.key === ' ') { ev.preventDefault(); go(rel2); } };
          return row;
        });
        clear(list).append(...(rows.length ? rows
          : [el('div', { class: 'slrow nsstill' }, el('span', { class: 'slhint', text: 'Empty then.' }))]));
        more.textContent = got.more ? 'And ' + got.more + ' more, not listed.' : '';
        more.hidden = !got.more;
      };
      pick.onchange = () => { snap = pick.value; go(at); };
      body.append(el('p', { class: 'lede', text: 'panel takes one every hour. It keeps one per hour for a day, and one per day for a month. '
        + 'Choose when, then a file or a folder. panel puts it back where it was. If something is there now, panel puts it '
        + 'next to it with the time in its name. Nothing gets overwritten.' }),
      field('When', pick), crumbs, list, more, said,
      el('p', { class: 'dim', text: 'On Windows, a shared file or folder has them too. Right-click it, then Properties, Previous Versions.' }));
      go('');
    });
  };

  /* --- the page ---------------------------------------------------------- */

  const problem = el('div');
  problem.hidden = true;

  const jobTitle = el('span');
  const jobTag = el('span', { class: 'pill' });
  const jobSteps = el('div', { class: 'rows' });
  const jobSaid = el('div');
  jobSaid.hidden = true;
  const jobCard = el('div', { class: 'panelcard' },
    el('div', { class: 'head' }, jobTitle, el('span', { class: 'spacer' }), jobTag),
    el('div', { class: 'inner' }, jobSteps, jobSaid));
  jobCard.hidden = true;

  const copyRow = (where, addr, or) => {
    const q = { addr: el('div', { class: 'addr', text: addr }) };
    const row = el('div', { class: 'frow' }, el('span', { class: 'ic' }, icon('share', 18)),
      el('div', { class: 'what' }, el('div', { class: 'who', text: where }), q.addr,
        or ? el('div', { class: 'who', text: 'or ' + or }) : null));
    if (ctx.copy) {
      const b = ctx.button('Copy', async () => {
        const ok = await ctx.copy(addr);
        b.textContent = ok ? 'Copied' : 'Select it to copy';
        setTimeout(() => { b.textContent = 'Copy'; }, 2000);
      }, { class: 'quiet' });
      b.setAttribute('aria-label', 'Copy ' + addr);
      row.append(b);
    }
    return row;
  };
  /* The addresses to open the shares at, by the computer: Windows's own
   * form, and smb:// for a Mac and for Linux (1.169.0: Linux was left
   * out). On Linux, GNOME's Files has it under Other Locations, Connect to
   * Server; KDE's Dolphin takes it in its address bar. */
  /* By this machine's own name, and its address at home beside it
   * (1.175.0, decision 331): never by the name the page was opened by,
   * which through the relay is the relay's, and the relay carries the
   * panel's pages, not the shares. */
  const howRowsFor = (here) => {
    const alt = (fmtd) => (here.addresses || []).map(fmtd).join(' or ');
    return [copyRow('On Windows, in the Explorer\u2019s address bar', '\\\\' + here.name, alt((a) => '\\\\' + a)),
      copyRow('On a Mac, in Finder: Go, Connect to Server', 'smb://' + here.name, alt((a) => 'smb://' + a)),
      copyRow('On Linux, in Files: Other Locations, Connect to Server (or Dolphin\u2019s address bar)', 'smb://' + here.name, alt((a) => 'smb://' + a))];
  };
  /* Where this machine is: asked of it, once; until it answers (or if it
   * cannot), the name the page was opened by, as before. */
  let here = null;
  const hereNow = () => here || { name: String((ctx.host ? ctx.host() : location.hostname) || 'this-device'), addresses: [] };
  const askHere = async () => { here = await hereOf(ctx.core); };
  // Samba not installed on a panel upgraded with NAS on (1.116.1).
  const missing = el('div');
  missing.hidden = true;
  const waiting = el('div');
  waiting.hidden = true;

  const parts = new WeakMap();

  const describe = (d) => [d.model || 'a disk', fmt.bytes(d.bytes), d.usb ? 'USB' : '', '/dev/' + d.name]
    .filter(Boolean).join(', ');
  /* What a disk is, in words (1.117.0): its model when it says one, or
   * the kind of thing it is, and its size; /dev/sda goes under it. */
  const kindOf = kindWord;
  // A disk the panel has mounted and nothing more on it to offer: shown with its mount, not twice.
  const taken = (d) => !d.system && (d.parts || []).some((x) => x.panel) && !(d.parts || []).some((x) => x.can_mount);
  const diskOf = (name) => ((last && last.disks) || []).find((d) => (d.parts || []).some((x) => x.panel === name));
  const names = (xs) => (xs.length > 1 ? xs.slice(0, -1).join(', ') + ' and ' + xs[xs.length - 1] : xs[0] || '');

  const paintJob = (j) => {
    const recent = j && (j.state === 'running'
      || (j.finished && Date.now() - new Date(j.finished).getTime() < 10 * 60 * 1000));
    jobCard.hidden = !recent;
    if (!recent) return;
    jobTitle.textContent = j.state === 'running' ? (ACTION[j.action] || j.action) + ' ' + j.name
      : j.action === 'restore' ? (j.state === 'done' ? 'Restored ' + j.name : 'Restoring ' + j.name + ' failed')
      : j.name.charAt(0).toUpperCase() + j.name.slice(1) + (j.state === 'done' ? ' ' + (ACTION_DONE[j.action] || 'done')
        : ': ' + (ACTION[j.action] || j.action).toLowerCase() + ' failed');
    jobTag.textContent = j.state === 'running' ? 'working' : j.state;
    jobTag.className = 'pill ' + (j.state === 'done' ? 'on' : j.state === 'failed' ? 'bad' : 'busy');
    ctx.list(jobSteps, (j.steps || []).map((s, i) => Object.assign({ i }, s)), (s) => j.id + '/' + s.i, () => {
      const p = { name: el('div', { class: 'name' }), sub: el('div', { class: 'dim' }), tag: el('span', { class: 'tag' }) };
      const row = el('div', { class: 'row wrapped' }, el('div', { class: 'grow' }, p.name, p.sub), p.tag);
      parts.set(row, p);
      return row;
    }, (row, s) => {
      const p = parts.get(row);
      p.name.textContent = s.text;
      p.sub.textContent = s.detail || '';
      p.sub.hidden = !s.detail;
      p.tag.textContent = STEP[s.state] || s.state;
      p.tag.className = 'tag ' + (STEP_KIND[s.state] || 'off');
    });
    say(jobSaid, j.state === 'failed' ? j.problem : '');
  };

  // A disk the panel mounts: how full, what is on it of the apps' and the shares', eject.
  /* Since 1.117.0: how full as a bar, the hardware it is on, and Eject
   * beside its state -- with, when something is on it, the steps that come
   * first, each one somebody can take. In its drawer (1.168.0, decision
   * 290), whose title is its name; the card it had on the old page went
   * with that page at 1.176.0 (decision 326). */
  const renderMount = (m) => {
    const p = { tag: el('span', { class: 'pill' }), at: el('span', { class: 'sub' }), use: el('div', { class: 'diskuse' }),
      fill: el('div', { class: 'meterfill' }), used: el('span', { class: 'used' }), free: el('span', { class: 'free' }),
      plain: el('p'), hw: el('p', { class: 'dim' }), ro: el('p', { class: 'dim' }),
      apps: el('p', { class: 'dim' }), before: el('div', { class: 'before' }), steps: el('ul'), said: el('div'),
      // The mirror (1.119.0): what it is on, what is wrong, what to do; and the monthly check.
      alarm: el('div', { class: 'alarm' }), errs: el('p', { class: 'warn-text' }), check: el('p', { class: 'dim' }), mirrorActs: el('div', { class: 'cardacts' }) };
    p.use.append(el('div', { class: 'meter', role: 'presentation' }, p.fill), p.used, p.free);
    p.said.hidden = true;
    p.mirrorBtn = ctx.button('Mirror it onto a second disk\u2026', () => openMirror(p.m, false));
    p.replaceBtn = ctx.button('Replace the missing disk\u2026', () => openMirror(p.m, true), { class: 'root' });
    p.oneBtn = ctx.button('Go on with one disk\u2026', () => openUnmirror(p.m, true), { class: 'quiet' });
    p.unmirrorBtn = ctx.button('Stop mirroring\u2026', () => openUnmirror(p.m, false), { class: 'quiet' });
    p.unholdBtn = ctx.button('Use this disk anyway\u2026', () => openUnhold(p.m), { class: 'quiet' });
    p.tryBtn = act('Try again', 'Asking\u2026', () => api('/tryagain', { method: 'POST', body: { name: p.m.name } }),
      p.said, { class: 'quiet' });
    p.mirrorActs.append(p.replaceBtn, p.oneBtn, p.mirrorBtn, p.unmirrorBtn, p.unholdBtn, p.tryBtn);
    p.eject = act('Eject', 'Ejecting\u2026', () => api('/eject', { method: 'POST', body: { name: m.name } }), p.said, { class: 'quiet' });
    p.eject.setAttribute('aria-label', 'Eject ' + m.name);
    const card = el('div', { class: 'nsdrawer' },
      el('div', { class: 'nsstate' }, p.at, el('span', { class: 'spacer' }), p.tag, p.eject),
      p.alarm, p.use, p.plain, p.hw, p.errs, p.check, p.ro, p.apps, p.before, p.mirrorActs, p.said);
    parts.set(card, p);
    return card;
  };
  const updateMount = (card, m) => {
    const p = parts.get(card);
    p.m = m;
    const devs = m.devices || [];
    const missing = m.missing || 0;
    const busy = Boolean(m.op);
    // Its state, worst first (decision 113).
    const [tag, kind] = !m.mounted ? ['not plugged in', 'off']
      : missing ? ['a disk is missing', 'bad']
        : busy ? [m.op === 'balance' ? 'copying, ' + m.copied + '%' : 'busy', 'busy']
          : m.mirror ? ['mirrored', 'on'] : ['mounted', 'on'];
    p.tag.textContent = tag;
    p.tag.className = 'pill ' + kind;
    words(p.at, { path: m.at }, ', ' + (FS[m.fstype] || m.fstype));
    const sized = m.mounted && m.bytes > 0;
    p.use.hidden = !sized;
    if (sized) {
      const used = Math.max(0, m.bytes - m.free);
      const pct = Math.min(100, Math.round((used / m.bytes) * 100));
      p.fill.style.width = pct + '%';
      p.fill.className = 'meterfill' + (pct > 90 ? ' hot' : pct > 75 ? ' warm' : '');
      p.used.textContent = fmt.bytes(used) + ' used of ' + fmt.bytes(m.bytes) + ' (' + pct + '%)';
      p.free.textContent = fmt.bytes(m.free) + ' free';
    }
    p.plain.textContent = !m.mounted ? 'panel mounts it again when you plug it in. Or eject it here to forget it.'
      : sized ? '' : 'Mounted.';
    p.plain.hidden = !p.plain.textContent;
    const d = diskOf(m.name);
    p.hw.hidden = !d && !devs.length;
    if (m.mirror && devs.length) {
      // Both disks, or the one left.
      const one = devs.map(devWords);
      words(p.hw, devs.length > 1 ? 'Mirrored on ' : 'Mirrored, the disk left is ', one[0],
        devs.length > 1 ? [' and ', one[1]] : '', '.');
    } else if (d) {
      words(p.hw, 'On ' + (d.model ? '' : 'the ') + (d.model || kindOf(d).replace(/^Disk$/, 'disk')) + ', ' + fmt.bytes(d.bytes) + ': ',
        sep([{ path: '/dev/' + d.name }, d.serial ? 'serial ' + d.serial : '']));
    }
    clear(p.alarm);
    if (m.held) {
      // Not mounted from the disk here: the other was used alone last (review, 1.119.0).
      p.alarm.append(el('div', { class: 'callout bad' }, el('span', { text: m.name + ' isn’t mounted: ' + m.held + '.' })));
    } else if (m.mounted && m.unmirror && (busy || m.mirror)) {
      p.alarm.append(el('div', { class: 'callout' }, el('span', { text: 'Taking '
        + (m.unmirror === 'missing' ? 'the missing disk' : '/dev/' + m.unmirror) + ' out of the mirror. Don’t unplug either '
        + 'disk until this is done. You can still use its files meanwhile.' })));
    } else if (m.mounted && missing && m.back) {
      // Plugged in again while in use: the kernel takes it back at the next start (second review).
      p.alarm.append(el('div', { class: 'callout bad' }, el('span', { text: 'The missing disk is plugged in again (/dev/'
        + m.back + '). Restart this device to take it back into the mirror. Until then, its files have one copy.' })));
    } else if (m.mounted && missing) {
      p.alarm.append(el('div', { class: 'callout bad' }, el('span', { text: 'One of its two disks is missing. You can still use its files '
        + 'from the other one, but they only have one copy until a second disk is back. Plug it in again, or put another '
        + 'in its place.' })));
    } else if (m.mounted && busy) {
      p.alarm.append(el('div', { class: 'callout' }, el('span', { text: m.op === 'balance'
        ? 'Copying everything onto both disks: ' + m.copied + '% done. You can still use its files meanwhile.'
        : 'Copying onto the new disk (' + m.op + '). You can still use its files meanwhile.' })));
    }
    p.alarm.hidden = !p.alarm.children.length;
    p.errs.textContent = [m.errors > 0 ? (m.mirror ? 'Its disks have' : 'Its disk has') + ' had ' + m.errors
      + ' read or write errors. A disk with errors might be failing.' : '',
    m.stopped ? m.stopped + '.' : ''].filter(Boolean).join(' ');
    p.errs.hidden = !p.errs.textContent;
    // The monthly check (decision 114).
    const sc = m.scrub;
    p.check.textContent = m.fstype !== 'btrfs' ? ''
      : !sc ? 'panel checks every file on the first Sunday of each month, at night. The first check hasn’t run yet.'
        : sc.state === 'running' ? 'Checking every file now (it started ' + dateOf(sc.at) + ').'
          : sc.state === 'interrupted' ? 'The check of ' + dateOf(sc.at) + ' didn’t finish. It runs again next month.'
            : sc.state === 'unreadable' ? 'Checked ' + dateOf(sc.at) + ', but panel couldn’t read what it found.'
              : sc.uncorrectable > 0 ? 'Checked ' + dateOf(sc.at) + ': ' + sc.uncorrectable + ' damaged '
                + (sc.uncorrectable === 1 ? 'copy' : 'copies') + ' couldn’t be repaired'
                + (m.mirror ? ', on both disks.' : '. A mirror would have repaired them from the other disk.')
                : sc.corrected > 0 ? 'Checked ' + dateOf(sc.at) + ': ' + sc.corrected + ' damaged '
                  + (sc.corrected === 1 ? 'copy was' : 'copies were') + ' repaired from the other disk.'
                  : 'Checked ' + dateOf(sc.at) + '. Every file is as it was written.';
    if (m.mounted && m.mirror && !missing && m.recheck) {
      p.check.textContent = 'Every file is checked shortly, to put on both disks what was written while one was missing. '
        + p.check.textContent;
    }
    p.check.className = sc && sc.uncorrectable > 0 ? 'warn-text' : 'dim';
    p.check.hidden = !p.check.textContent;
    p.ro.textContent = m.writable ? '' : 'Apps can read from it but not write to it. Shares on it are read-only.';
    p.ro.hidden = m.writable;
    const apps = m.apps || [];
    const shared = ((last && last.shares) || []).filter((sh) => sh.disk === m.name);
    const on = [...apps, ...shared.map((sh) => 'the share ' + sh.name)];
    p.apps.textContent = on.length ? 'On it: ' + names(on) + '.' : 'No app keeps anything here, and nothing on it is shared.';
    /* What comes before Eject, in the words of the buttons that do it. */
    clear(p.before);
    clear(p.steps);
    if (on.length && canManage()) {
      p.before.append(el('p', { text: 'Before it can be ejected:' }), p.steps);
      if (apps.length) {
        p.steps.append(el('li', {}, el('span', { text: 'move ' + names(apps) + '\u2019s folders and data off it, on the ' }),
          el('a', { href: '#m/apps', text: 'Self-hosted page' }), el('span', { text: ';' })));
      }
      for (const sh of shared) {
        const a = el('a', { href: '#m/nas', text: sh.name });
        a.onclick = (e) => { if (e && e.preventDefault) e.preventDefault(); openShare(sh); };
        p.steps.append(el('li', {}, el('span', { text: 'stop sharing ' }), a,
          el('span', { text: '. Open it and choose Stop sharing.' })));
      }
    }
    p.before.hidden = !p.before.children.length;
    // The mirror's own buttons: each where it applies.
    const may = canManage() && m.mounted && m.fstype === 'btrfs' && !busy;
    p.mirrorBtn.hidden = !may || m.mirror;
    p.replaceBtn.hidden = !may || !missing;
    p.oneBtn.hidden = !may || !missing;
    p.unmirrorBtn.hidden = !may || !m.mirror || missing > 0 || devs.length < 2;
    p.unholdBtn.hidden = !canManage() || m.mounted || !m.held_other;
    p.tryBtn.hidden = !canManage() || !m.stopped;
    const btns = [p.mirrorBtn, p.replaceBtn, p.oneBtn, p.unmirrorBtn, p.unholdBtn, p.tryBtn];
    for (const b of btns) b.disabled = running();
    p.mirrorActs.hidden = btns.every((b) => b.hidden);
    p.eject.hidden = !canManage();
    p.eject.disabled = on.length > 0 || running() || busy;
    p.eject.title = on.length ? 'Not while something is on it. The steps are below.' : '';
  };

  /* A disk plugged in: what is on it, and what may be done with it. In its
   * drawer (1.168.0), whose title says what it is. */
  const renderDisk = () => {
    const p = { what: el('span', { class: 'sub' }), tag: el('span', { class: 'pill plain' }),
      note: el('p', { class: 'dim' }), parts: el('div') };
    p.partsBox = el('div', { class: 'box' }, p.parts);
    // Beside its state, and red: it erases the disk (1.117.0).
    p.format = ctx.button('Format\u2026', () => openFormat(p.disk), { class: 'danger' });
    const card = el('div', { class: 'nsdrawer' },
      el('div', { class: 'nsstate' }, p.what, el('span', { class: 'spacer' }), p.tag, p.format), p.note, p.partsBox);
    parts.set(card, p);
    return card;
  };
  const updateDisk = (card, d) => {
    const p = parts.get(card);
    p.disk = d;
    p.tag.textContent = d.system ? 'this device runs from it' : d.usb ? 'USB' : 'disk';
    words(p.what, sep([{ path: '/dev/' + d.name }, d.serial ? 'serial ' + d.serial : '']));
    p.note.textContent = d.system ? 'Not offered for anything here.'
      : d.read_only ? 'It is read-only.'
        : (d.holders || []).length ? 'In use by ' + d.holders.join(', ') + ' (an encrypted, LVM or RAID volume).'
        : (d.parts || []).length ? '' : 'Nothing on it yet. Format it to use it.';
    p.note.hidden = !p.note.textContent;
    p.partsBox.hidden = !(d.parts || []).length;
    ctx.list(p.parts, d.parts || [], (x) => x.name, () => {
      const q = { name: el('div', { class: 'name' }), sub: el('div', { class: 'where' }), chip: el('span', { class: 'chip' }) };
      q.use = ctx.button('Use as it is\u2026', () => openMount(p.disk, q.part), { class: 'quiet' });
      const row = el('div', { class: 'frow' }, el('span', { class: 'ic' }, icon('folder', 18)),
        el('div', { class: 'what' }, q.name, q.sub), q.chip, q.use);
      parts.set(row, q);
      return row;
    }, (row, x) => {
      const q = parts.get(row);
      q.part = x;
      q.name.textContent = (x.label || x.name) + ', ' + (FS[x.fstype] || x.fstype || 'nothing the panel knows');
      words(q.sub, sep([fmt.bytes(x.bytes), { path: '/dev/' + x.name },
        x.mounted && !x.panel ? [el('span', { text: 'in use at ' }), el('span', { class: 'inpath', text: x.mounted })] : '',
        (x.holders || []).length ? 'in use by ' + x.holders.join(', ') : '']));
      q.chip.textContent = x.panel ? 'mounted as ' + x.panel : '';
      q.chip.className = 'chip' + (x.panel ? ' disk' : '');
      q.chip.hidden = !x.panel;
      q.use.hidden = !x.can_mount || !canManage();
      q.use.disabled = running();
      q.use.setAttribute('aria-label', 'Use ' + (x.label || x.name) + ' as it is');
    });
    const held = (d.holders || []).length || (d.parts || []).some((x) => (x.holders || []).length);
    p.format.hidden = d.system || d.read_only || Boolean(held) || !canManage();
    p.format.disabled = running();
    p.format.setAttribute('aria-label', 'Format ' + (d.model || d.name));
  };

  /* --- the new look (1.168.0; decisions 260, 289-291) -------------------
   *
   * One page: the sentence; Shares, with who is using them now and how to
   * open them; Disks, a row each, the rest in its drawer; what is plugged
   * in and not used. The rows are made again only when what they are of
   * changes, and written in place at every look; a drawer open on a disk
   * follows it. The old page went at 1.176.0 (decision 326): this is the
   * only one. */
  let sessions = [];
  const clock = (at) => { const d = new Date(at); return String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0'); };
  const nLine = el('p', { class: 'hnline nsline', text: nasSentence(null) });
  const nShares = el('section', { class: 'dnsec nsshares' });
  const nDisks = el('section', { class: 'dnsec nsdisks' });
  const nPlugged = el('section', { class: 'dnsec nsplugged' });
  const nKept = el('section', { class: 'dnsec nskept', hidden: true });
  const nSnaps = el('section', { class: 'dnsec nssnaps', hidden: true });
  let kept = null;
  const chev = () => el('span', { class: 'chev', 'aria-hidden': 'true', text: '\u203a' });
  /* A row: a button when it opens something, still when it does not. */
  const nRow = (opens) => {
    const q = { name: el('span', { class: 'slname' }), hint: el('span', { class: 'slhint' }), side: el('span', { class: 'nsside' }) };
    q.row = opens
      ? el('button', { type: 'button', class: 'slrow' }, el('span', { class: 'grow' }, q.name, q.hint), q.side, chev())
      : el('div', { class: 'slrow nsstill' }, el('span', { class: 'grow' }, q.name, q.hint), q.side);
    return q;
  };
  const write = (q, w, side) => {
    if (q.name.textContent !== w.title) q.name.textContent = w.title;
    if (q.hint.textContent !== w.hint) q.hint.textContent = w.hint;
    q.hint.className = 'slhint' + (w.amber ? ' amber' : '');
    if (q.side.textContent !== (side || '')) q.side.textContent = side || '';
    q.side.hidden = !side;
  };

  /* A drawer open on a disk: its parts, kept up to date at every look, and
   * closed when the disk is gone (ejected, or taken whole). */
  let shownIn = null;
  const openMountDrawer = (name) => {
    const m = ((last && last.mounts) || []).find((x) => x.name === name);
    if (!m) return;
    ctx.drawer.open(name, (body) => {
      const card = renderMount(m);
      updateMount(card, m);
      body.append(card);
      shownIn = { kind: 'mount', name, card };
      return () => { shownIn = null; };
    });
  };
  const openDiskDrawer = (name) => {
    const d = ((last && last.disks) || []).find((x) => x.name === name);
    if (!d) return;
    ctx.drawer.open(pluggedWords(d, fmt.bytes).title, (body) => {
      const card = renderDisk();
      updateDisk(card, d);
      body.append(card);
      shownIn = { kind: 'disk', name, card };
      return () => { shownIn = null; };
    });
  };
  const followDrawer = (got) => {
    if (!shownIn) return;
    if (shownIn.kind === 'mount') {
      const m = (got.mounts || []).find((x) => x.name === shownIn.name);
      if (m) updateMount(shownIn.card, m); else ctx.drawer.close();
    } else {
      const d = (got.disks || []).find((x) => x.name === shownIn.name && !taken(x));
      if (d) updateDisk(shownIn.card, d); else ctx.drawer.close();
    }
  };
  const openHow = () => ctx.drawer.open('Opening the shares', (body) => {
    body.append(el('p', { class: 'lede', text: 'Sign in with your panel name and password, or an account for shares only '
      + '(made on the Accounts page). Computers on the network also list this device under Network.' }),
    el('div', { class: 'box' }, ...howRowsFor(hereNow())),
    el('p', { class: 'dim', text: AWAY }));
  });

  const nShareRows = new Map();
  const nWhoRows = new Map();
  let sharesShape = '';
  let nAdd = null;
  const paintShares = (got) => {
    const shares = got.shares || [];
    const may = canManage();
    const mounted = (got.mounts || []).filter((m) => m.mounted);
    const shape = JSON.stringify([may, shares.map((sh) => sh.name), sessions.map((x) => x.user + '@' + x.machine), (got.missing || []).length]);
    if (shape !== sharesShape) {
      sharesShape = shape;
      nShareRows.clear();
      nWhoRows.clear();
      nAdd = may ? ctx.button('Share a folder', () => openShare(null), { class: 'quiet' }) : null;
      clear(nShares).append(el('div', { class: 'vphead' }, head3(ctx, 'Shares'), nAdd));
      if (!shares.length) {
        nShares.append(el('p', { class: 'dim', text: mounted.length ? 'Nothing is shared yet.'
          : 'Nothing is shared yet. You share a folder from a disk, so use one below first.' }));
      } else {
        nShares.append(el('div', { class: 'sllist' }, ...shares.map((sh) => {
          const q = nRow(may);
          if (may) q.row.onclick = () => openShare(q.sh);
          nShareRows.set(sh.name, q);
          return q.row;
        }), (() => {
          const q = nRow(true);
          q.row.onclick = openHow;
          write(q, { title: 'How to open them', hint: 'from Windows, a Mac or Linux' });
          return q.row;
        })()));
      }
      if (sessions.length) {
        nShares.append(el('h4', { class: 'nssub', text: 'In use now' }), el('div', { class: 'sllist' }, ...sessions.map((x) => {
          const q = nRow(false);
          nWhoRows.set(x.user + '@' + x.machine, q);
          return q.row;
        })));
      }
    }
    // At every look: a disk mounted or ejected does not change the rows.
    if (nAdd) {
      nAdd.disabled = !mounted.length || (got.missing || []).length > 0;
      nAdd.title = mounted.length ? '' : 'You share a folder from a disk. Mount one first.';
    }
    for (const sh of shares) {
      const q = nShareRows.get(sh.name);
      if (!q) continue;
      q.sh = sh;
      const w = shareWords(sh);
      write(q, w, w.note);
    }
    for (const x of sessions) {
      const q = nWhoRows.get(x.user + '@' + x.machine);
      if (q) write(q, sessionWords(x, clock));
    }
  };

  const nMountRows = new Map();
  let mountsShape = '';
  const paintDisks = (got) => {
    const mounts = got.mounts || [];
    const shape = JSON.stringify(mounts.map((m) => m.name));
    if (shape !== mountsShape) {
      mountsShape = shape;
      nMountRows.clear();
      clear(nDisks).append(head3(ctx, 'Disks'));
      if (!mounts.length) nDisks.append(el('p', { class: 'dim', text: 'None yet. A disk you plug in shows up below. You can use it as it is, or format it.' }));
      else {
        nDisks.append(el('div', { class: 'sllist' }, ...mounts.map((m) => {
          const q = nRow(true);
          q.row.onclick = () => openMountDrawer(m.name);
          nMountRows.set(m.name, q);
          return q.row;
        })));
      }
    }
    for (const m of mounts) {
      const q = nMountRows.get(m.name);
      if (q) write(q, mountWords(m, fmt.bytes, dateOf));
    }
  };

  /* Earlier versions (1.191.0): a row a disk, opening its snapshots for
   * someone who may restore. */
  const nSnapRows = new Map();
  let snapsShape = '';
  const paintSnaps = (got) => {
    const mounts = got.mounts || [];
    const ws = mounts.map((m) => snapWords(m, dateTimeOf, dateOf));
    const opens = ws.map((w) => !w.still && canManage());
    const shape = JSON.stringify([mounts.map((m) => m.name), opens]);
    if (shape !== snapsShape) {
      snapsShape = shape;
      nSnapRows.clear();
      clear(nSnaps).append(head3(ctx, 'Earlier versions'), el('div', { class: 'sllist' }, ...mounts.map((m, i) => {
        const q = nRow(opens[i]);
        if (opens[i]) {
          q.row.onclick = () => openSnaps(m.name);
          q.row.setAttribute('aria-label', 'Earlier versions on ' + m.name);
        }
        nSnapRows.set(m.name, q);
        return q.row;
      })));
    }
    mounts.forEach((m, i) => {
      const q = nSnapRows.get(m.name);
      if (q) write(q, ws[i]);
    });
    nSnaps.hidden = !mounts.length;
  };

  /* Backups of other panels (1.184.0, decision 371): a row each, its
   * drawer listing them, each to download for an administrator. */
  const nKeptRows = new Map();
  let keptShape = '';
  let keptShown = null;
  const keptDrawer = (id) => {
    const k = (kept || []).find((x) => x.id === id);
    if (!k) return;
    ctx.drawer.open(k.panel + '\u2019s backups', (body) => {
      const list = el('div', { class: 'sllist' });
      const fill = (x) => {
        const rows = (x.backups || []).map((b) => el('div', { class: 'slrow nsstill' },
          el('span', { class: 'grow' }, el('span', { class: 'slname', text: fmt.dateTime(b.at) }), el('span', { class: 'slhint', text: fmt.bytes(b.size) })),
          ctx.can('panel.admin') && ctx.backupHref ? el('a', { class: 'btn quiet', href: ctx.backupHref(x.id, b.name), download: b.name, text: 'Download',
            'aria-label': 'Download the backup of ' + fmt.dateTime(b.at) }) : null));
        clear(list).append(...(rows.length ? rows : [el('p', { class: 'dim', text: 'None kept yet.' })]));
      };
      fill(k);
      body.append(el('p', { class: 'lede', text: keptWords(k, fmt.bytes, fmt.dateTime).hint + '.' }),
        el('p', { class: 'err-text', text: k.problem || '', hidden: !k.problem }), list,
        el('p', { class: 'dim', text: 'Each is locked with the passphrase ' + k.panel + ' was given. This NAS can’t open them. '
          + 'To restore one, go to Maintenance \u2192 Restore on ' + k.panel + '. Or download it, to restore on a panel you installed again.' }));
      keptShown = { id, fill };
      return () => { keptShown = null; };
    });
  };
  const paintKept = () => {
    const list = kept || [];
    const shape = JSON.stringify(list.map((k) => k.id));
    if (shape !== keptShape) {
      keptShape = shape;
      nKeptRows.clear();
      clear(nKept);
      if (list.length) nKept.append(head3(ctx, 'Backups of other panels'), el('div', { class: 'sllist' }, ...list.map((k) => {
        const q = nRow(true);
        q.row.onclick = () => keptDrawer(k.id);
        q.row.setAttribute('aria-label', k.panel + '\u2019s backups');
        nKeptRows.set(k.id, q);
        return q.row;
      })));
    }
    for (const k of list) {
      const q = nKeptRows.get(k.id);
      if (q) write(q, keptWords(k, fmt.bytes, fmt.dateTime));
    }
    nKept.hidden = !list.length;
    if (keptShown) {
      const k = list.find((x) => x.id === keptShown.id);
      if (k) keptShown.fill(k);
    }
  };

  const nDiskRows = new Map();
  let pluggedShape = '';
  const paintPlugged = (got) => {
    // The machine's own disk last: it is there to say it is not offered.
    const disks = (got.disks || []).filter((d) => !taken(d)).sort((a, b) => Number(Boolean(a.system)) - Number(Boolean(b.system)));
    const may = canManage();
    const shape = JSON.stringify([may, disks.map((d) => d.name)]);
    if (shape !== pluggedShape) {
      pluggedShape = shape;
      nDiskRows.clear();
      clear(nPlugged).append(head3(ctx, 'Plugged in, not used'));
      nPlugged.append(el('div', { class: 'sllist' }, ...disks.map((d) => {
        /* The machine's own disk opens too (1.178.0, decision 343): to
         * look -- its parts and where they are mounted -- with nothing to
         * press; the drawer says it is not offered. */
        const q = nRow(true);
        q.row.onclick = () => openDiskDrawer(d.name);
        nDiskRows.set(d.name, q);
        return q.row;
      })));
    }
    for (const d of disks) {
      const q = nDiskRows.get(d.name);
      if (!q) continue;
      const w = pluggedWords(d, fmt.bytes);
      write(q, w, may ? w.act : '');
    }
    nPlugged.hidden = !disks.some((d) => !d.system);
  };

  const paint = (got) => {
    nLine.textContent = nasSentence(got, sessions, fmt.bytes);
    if (got.unavailable || got.problem) {
      say(problem, got.unavailable ? 'The NAS module isn’t answering: ' + got.unavailable : got.problem);
      if (got.unavailable) return;
    } else {
      say(problem, '');
    }
    last = got;
    paintJob(got.job);
    const miss = got.missing || [];
    clear(missing);
    if (miss.length) {
      missing.append(el('div', { class: 'callout' },
        el('span', { text: 'Shares need ' + names(miss) + ', which ' + (miss.length === 1 ? 'isn’t' : 'aren’t')
          + ' installed on this device. Install ' + (miss.length === 1 ? 'it' : 'them') + ' on the Modules page, on NAS\u2019s row. ' }),
        el('a', { href: '#modules', text: 'Open the Modules page' })));
    }
    missing.hidden = !miss.length;
    const named = new Set((got.shares || []).flatMap((sh) => Object.keys(sh.access || {})));
    const nopw = (got.accounts || []).filter((a) => named.has(a.name) && !a.share_password && !a.disabled).map((a) => a.name);
    say(waiting, nopw.length ? names(nopw) + (nopw.length === 1 ? ' has' : ' have') + ' no share password yet. '
      + 'panel sets it the next time they sign in to panel, or change their password.' : '', 'callout');
    paintShares(got);
    paintDisks(got);
    paintSnaps(got);
    paintKept();
    paintPlugged(got);
    followDrawer(got);
  };

  clear(ctx.root);
  ctx.root.append(el('div', { class: 'hn nspage' },
    el('div', { class: 'hnhead' }, el('h2', { class: 'hntitle', text: 'NAS' }), ctx.help ? ctx.help() : null, nLine),
    problem, missing, waiting, jobCard, nShares, nDisks, nSnaps, nKept, nPlugged));

  let stopped = false;
  let timer = null;
  refresh = async () => {
    if (stopped || busy) return;
    try {
      const mayKept = ctx.can && (ctx.can('nas.manage') || ctx.can('panel.admin'));
      const [got, who, keptGot] = await Promise.all([api('/state'), api('/sessions').catch(() => null),
        mayKept && ctx.core ? ctx.core('/api/backups-kept').catch(() => null) : null]);
      if (who && Array.isArray(who.sessions)) sessions = who.sessions;
      kept = keptGot && Array.isArray(keptGot.kept) ? keptGot.kept : null;
      paint(got);
    } catch (err) {
      say(problem, 'The NAS module isn’t answering: ' + why(err));
    }
  };
  const tick = async () => {
    await refresh();
    if (stopped) return;
    timer = setTimeout(tick, running() ? JOB_MS : IDLE_MS);
  };
  // Where this machine is, before the first drawing: its shares' addresses use it.
  await askHere();
  await tick();
  return () => {
    stopped = true;
    clearTimeout(timer);
  };
}

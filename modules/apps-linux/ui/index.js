
/* A section's heading with its icon in its hue, from the shell (1.172.0,
 * decision 307); a plain one where the shell has none. */
const LOOKS3 = { 'Installed': ['grid', 'violet'], 'Now playing': ['play', 'pink'], 'Kept from removed apps': ['copy', 'grey'], 'Catalogue': ['list', 'violet'] };
const head3 = (ctx, title) => {
  const k = LOOKS3[title];
  return k && ctx.title ? ctx.title(title, k[0], k[1]) : ctx.el('h3', { class: 'hnhead3', text: title });
};

/* The Apps page (1.109.0; design/appliances.md, "Apps, from a catalogue"):
 * the apps the panel can run in containers of their own, and the ones it
 * runs. It was the Media page, for Jellyfin alone, at 1.108.0.
 *
 * The catalogue offers an app only where its exact image was certified on
 * this kind of machine (decision 73); the others are shown, and say why
 * they are not offered yet. Installing, updating, changing a folder and
 * removing run as jobs, one at a time, and the page shows the job's steps.
 * Every form is in the drawer, built when it opens: the page itself
 * redraws on a timer and holds nothing anybody types into.
 *
 * What the panel does with an app is small on purpose (decision 62): its
 * own settings are made in its own web page. The add-ons are the
 * exceptions -- Jellyfin's first administrator and the panel's key for it,
 * with what it is playing; Syncthing's password (decision 74).
 *
 * Rows are kept across refreshes (ctx.list), and no refresh runs while an
 * action is on its way, so a button being pressed is not replaced.
 */

const IDLE_MS = 10000;
const JOB_MS = 2000;
const PLAYING_MS = 5000;

// A unit's state, as its pill says it (1.116.0: green on, amber busy, red wrong).
const UNIT = {
  active: ['running', 'on'],
  activating: ['starting', 'busy'],
  reloading: ['restarting', 'busy'],
  deactivating: ['stopping', 'busy'],
  inactive: ['stopped', 'off'],
  failed: ['failed', 'bad'],
};

const STEP = { pending: 'waiting', running: 'running', done: 'done', skipped: 'skipped', failed: 'failed' };
const STEP_KIND = { pending: 'off', running: 'off', done: 'ok', skipped: 'off', failed: 'bad' };

const CATEGORY = { media: 'Media', files: 'Files', household: 'Household', tools: 'Tools' };

const ACTION = { install: 'Installing', remove: 'Removing', update: 'Updating', folders: 'Moving', move: 'Moving',
  drop: 'Removing an old copy of', gpu: 'Giving the graphics chip to',
  selfupdate: 'Updating', undo: 'Undoing the update of', keep: 'Keeping the update of' };
const ACTION_DONE = { install: 'installed', remove: 'removed', update: 'updated', folders: 'moved', move: 'moved',
  drop: 'old copy removed', gpu: 'given the graphics chip',
  selfupdate: 'updated', undo: 'put back as it was', keep: 'update kept' };


/* --- the new look's words (1.169.0; decisions 292-295) ------------------
 *
 * Plain functions of what the module says, tried without a page: an
 * installed app's row, a catalogue entry's, and the sentence. */

const andNames = (xs) => (xs.length > 1 ? xs.slice(0, -1).join(', ') + ' and ' + xs[xs.length - 1] : xs[0] || '');

// What still has to happen before an app is used, in a few words.
const SETUP = { jellyfin: 'waiting for its administrator', syncthing: 'its web page has no password yet',
  plex: 'not linked to a Plex account yet', trek: 'its first administrator isn’t made yet',
  yuvomi: 'its first administrator isn’t made yet' };

/* An installed app as a row: how it is first, amber when it is wrong or
 * waits for somebody; an update; and whether it may be opened. */
export function appWords(a) {
  const st = a.addon_state || {};
  const parts = [];
  let amber = false;
  if (!a.on) parts.push('Stopped');
  else if (a.unit === 'failed') { parts.push('Stopped with an error'); amber = true; }
  else if (!a.answering) {
    if (a.unit === 'active' || a.unit === 'activating') parts.push('Starting');
    else { parts.push('Not running'); amber = true; }
  } else if (!a.set_up) { parts.push('Running, ' + (SETUP[a.addon] || 'waiting to be set up')); amber = true; }
  else if (a.addon === 'plex' && st.unclaimed) { parts.push('Running, not linked to a Plex account any more'); amber = true; }
  else parts.push('Running');
  if (a.update) parts.push('update to ' + a.version);
  /* A newer version out, and an update that can be undone (1.212.0). */
  else if (a.newer) parts.push(a.newer.version + ' is out');
  if (a.undo) parts.push('update can still be undone');
  if (!a.offered) parts.push('not checked on this kind of device');
  const open = Boolean(a.web_port && a.on && a.answering && a.set_up);
  return { title: a.name, hint: parts.join(' · '), amber, open };
}

/* A catalogue entry as a row: what kind of app, what it is, its size; and
 * whether it can be installed here. */
export function entryWords(a, bytes, categories) {
  const parts = [(categories || {})[a.category] || a.category, a.summary].filter(Boolean);
  if (a.size) parts.push(bytes(a.size));
  return { title: a.name, hint: parts.join(' · '), act: a.offered ? 'Install' : 'Not offered here yet' };
}

/* The sentence at the top: what is wrong first -- an app stopped with an
 * error, one waiting for somebody -- then how many run, then updates. */
export function appsSentence(got) {
  if (!got) return 'Reading the apps…';
  if (got.unavailable) return 'The apps couldn’t be read.';
  const installed = (got.apps || []).filter((a) => a.installed);
  if (!installed.length) return 'No app is installed yet. Choose one from the catalogue below.';
  const parts = [];
  const failed = installed.filter((a) => a.on && (a.unit === 'failed' || (!a.answering && a.unit !== 'active' && a.unit !== 'activating')));
  const waiting = installed.filter((a) => a.on && a.answering && !a.set_up);
  if (failed.length) parts.push(andNames(failed.map((a) => a.name)) + (failed.length === 1 ? ' has' : ' have') + ' stopped with an error.');
  else if (waiting.length) parts.push(andNames(waiting.map((a) => a.name)) + (waiting.length === 1 ? ' is' : ' are') + ' waiting to be set up.');
  // Answering is running: a stopped app does not answer.
  const running = installed.filter((a) => a.answering).length;
  parts.push(running + ' of ' + installed.length + (installed.length === 1 ? ' app' : ' apps') + ' running.');
  const updates = installed.filter((a) => a.update || a.newer).map((a) => a.name);
  if (updates.length) parts.push(andNames(updates) + (updates.length === 1 ? ' has an update.' : ' have updates.'));
  return parts.join(' ');
}

export default async function mount(ctx) {
  const { el, clear, api, fmt } = ctx;
  /* The shell's icons (1.116.0). A shell from before them -- another
   * panel managing this one -- has none: the rows are drawn plainer, not
   * broken. */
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
  // Words with paths among them, the paths in mono (1.117.0).
  const words = (box, ...xs) => {
    clear(box);
    for (const x of xs) {
      if (x === null || x === undefined || x === '') continue;
      box.append(typeof x === 'object' ? el('span', { class: 'inpath', text: x.path }) : el('span', { text: String(x) }));
    }
    return box;
  };

  let busy = 0;
  let last = null;
  let refresh = async () => {};
  let refreshPlaying = async () => {};

  // One press: counted, so no refresh lands mid-way; said where it happened.
  const act = (label, working, run, box, opts) => ctx.button(label, async () => {
    busy++;
    say(box, '');
    let got;
    try {
      got = await run();
      if (got && got.ok === false) say(box, got.problem || 'That didn’t work.');
    } catch (err) {
      say(box, why(err));
    } finally {
      busy--;
    }
    await refresh();
    await refreshPlaying();
    return got;
  }, Object.assign({ busy: working }, opts || {}));

  // What act does, for a button made with its own options.
  const run = async (fn, box) => {
    busy++;
    say(box, '');
    try {
      const got = await fn();
      if (got && got.ok === false) say(box, got.problem || 'That didn’t work.');
    } catch (err) {
      say(box, why(err));
    } finally {
      busy--;
    }
    await refresh();
  };

  const canManage = () => Boolean(last && last.can_manage);
  const canControl = () => Boolean(last && last.can_control);
  // Its own web page, plain HTTP on its own port: the apps do not have the panel's certificate.
  /* On the machine the app runs on: another panel's, while it is managed
   * through this one (ctx.host, 1.114.0). */
  const host = () => String((ctx.host ? ctx.host() : location.hostname) || '');
  // Under its web path where it has one (1.128.0: Plex's /web).
  const webURL = (a) => 'http://' + (host().includes(':') ? '[' + host() + ']' : host()) + ':' + a.web_port + (a.web_path || '');
  const firstAccount = (a) => (a.addon === 'plex' ? 'it is linked to your Plex account'
    : a.addon === 'syncthing' ? 'its password is set'
    : a.addon === 'jellyfin' || a.addon === 'trek' || a.addon === 'yuvomi' ? 'it has its administrator' : 'it is set up');

  /* --- the drawers --------------------------------------------------------
   *
   * Built when opened, never by a paint. Each does its one thing and closes
   * when it has; a problem stays in the drawer with what was typed. */

  // Disks to choose a folder on: "use this disk" fills the field.
  const diskChoices = (input, folder) => {
    const rows = el('div', { class: 'rows' });
    for (const d of (last && last.disks) || []) {
      const base = folder.default.split('/').filter(Boolean).pop() || folder.id;
      /* A share another panel's NAS gave this one (1.182.0): the share is
       * the folder, as it is. */
      const suggest = d.share ? d.mount : d.mount === '/' ? folder.default : d.mount.replace(/\/$/, '') + '/' + base;
      const use = ctx.button(d.share ? 'Use this share' : 'Use this disk', () => { input.value = suggest; input.focus(); }, { class: 'quiet' });
      use.setAttribute('aria-label', 'Use ' + (d.share ? d.share + ' from ' + d.server : d.mount) + ' for ' + folder.label);
      const facts = d.share
        ? [d.share + ', shared by ' + d.server, d.write ? 'read and write' : 'read only', fmt.bytes(d.avail) + ' free']
        : [d.device, fmt.bytes(d.avail) + ' free of ' + fmt.bytes(d.total), 'would use ' + suggest];
      if (d.share && folder.write && !d.write) facts.push(folder.label + ' needs to write, but this share is read-only');
      rows.append(el('div', { class: 'ctrow' },
        el('div', { class: 'who' }, el('div', { class: 'name', text: d.mount }),
          el('div', { class: 'dim', text: facts.join('  \u00b7  ') })),
        el('div', { class: 'acts' }, use)));
    }
    return rows;
  };

  const folderHint = (f) => (f.write
    ? 'It can change and delete files there. panel makes the folder if it isn’t there.'
    : 'Read-only. It can’t change or delete anything there. panel makes the folder if it isn’t there.')
    + (f.hint ? ' ' + f.hint : '');

  // A name and a password, typed twice: Syncthing's web page, Jellyfin's administrator.
  const accountFields = (nameLabel, passHint) => {
    const user = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false' });
    const pass = el('input', { type: 'password', autocomplete: 'new-password' });
    const again = el('input', { type: 'password', autocomplete: 'new-password' });
    return {
      user, pass, again,
      nodes: [field(nameLabel, user), field('Password', pass, passHint || 'At least 10 characters.'),
        field('The same password again', again)],
      value: () => {
        if (pass.value !== again.value) return { problem: 'The two passwords don’t match.' };
        return { user: user.value.trim(), password: pass.value };
      },
    };
  };

  const openInstall = (a) => ctx.drawer.open('Install ' + a.name + ' ' + a.version, (body) => {
    const said = el('div');
    said.hidden = true;
    const inputs = {};
    const folderFields = (a.folders || []).map((f) => {
      const input = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false',
        value: (a.defaults && a.defaults[f.id]) || f.default });
      inputs[f.id] = input;
      return el('div', {}, field(f.label, input, folderHint(f)), diskChoices(input, f));
    });
    /* TREK's first administrator (1.121.0): an email, and a password to
     * TREK's own rules; TREK asks for a new one at the first sign-in. */
    const acct = a.addon === 'syncthing' ? accountFields('Name for its web page')
      : a.addon === 'trek' ? accountFields('Email of its first administrator',
        'At least 10 characters, with upper and lower case letters, a digit and a sign such as ! or #. '
        + 'TREK asks for a new one at the first sign-in.')
      /* Yuvomi's (1.231.0): a name, by its own rules, and a password. */
      : a.addon === 'yuvomi' ? accountFields('Name of its first administrator',
        'At least 10 characters. You sign in to Yuvomi with this name and password.')
        : null;
    const install = act('Install', 'Starting…', async () => {
      const folders = {};
      for (const [id, input] of Object.entries(inputs)) folders[id] = input.value.trim();
      const args = { id: a.id, folders };
      if (acct) {
        const v = acct.value();
        if (v.problem) return { ok: false, problem: v.problem };
        args.account = v;
      }
      const got = await api('/install', { method: 'POST', body: args });
      if (got && got.ok !== false) ctx.drawer.close();
      return got;
    }, said, { class: 'root' });
    body.append(
      el('p', { class: 'lede', text: a.about }),
      whatItGets(a),
      ...folderFields,
      acct && a.addon === 'trek' ? el('p', { class: 'dim', text: 'TREK makes its first administrator with this '
        + 'email and password when it first starts. panel only keeps the email. Until TREK has them, its '
        + 'port stays shut, so nobody else on the network can get to it first.' })
        : acct && a.addon === 'yuvomi' ? el('p', { class: 'dim', text: 'panel makes Yuvomi’s first administrator '
        + 'with this name and password once it has started, and only keeps the name. The name is 3 to 64 letters, '
        + 'digits, dots, hyphens or underscores. That administrator adds the rest of the family in Yuvomi. Until '
        + 'then its port stays shut, so nobody else on the network can get to it first.' })
        : acct ? el('p', { class: 'dim', text: 'Its web page asks for this name and password. panel sets them '
        + 'once ' + a.name + ' has started, and doesn’t keep either. Until then its ports stay shut, so nobody '
        + 'else on the network can get to it first.' }) : null,
      ...(acct ? acct.nodes : []),
      el('p', { class: 'dim', text: 'Downloads ' + (a.size ? fmt.bytes(a.size) : 'its image') + '.' }),
      el('div', { class: 'fwactions' }, install), said);
  });

  const openRemove = (a) => ctx.drawer.open('Remove ' + a.name + '?', (body) => {
    const said = el('div');
    said.hidden = true;
    const purge = el('input', { type: 'checkbox' });
    const confirmInput = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false' });
    const remove = ctx.button('Remove', () => run(async () => {
      const got = await api('/remove', { method: 'POST',
        body: { id: a.id, purge: purge.checked, confirm: confirmInput.value.trim() } });
      if (got && got.ok !== false) ctx.drawer.close();
      return got;
    }, said), { class: 'danger', busy: 'Removing…' });
    const folders = Object.values(a.folders_now || {});
    body.append(
      el('p', { class: 'lede', text: a.name + ' stops, and its container and image are removed. '
        + (folders.length ? 'Your folders (' + folders.join(', ') + ') stay, whatever you choose here.' : '') }),
      el('label', { class: 'check' }, purge,
        el('span', { text: ' Also delete its own settings and data, its account, and what the panel keeps of it' })),
      field('Type ' + a.id + ' to remove it', confirmInput),
      el('div', { class: 'fwactions' }, remove), said);
  });

  const openUpdate = (a) => ctx.drawer.open('Update ' + a.name + ' to ' + a.version + '?', (body) => {
    const said = el('div');
    said.hidden = true;
    const update = act('Update', 'Starting…', async () => {
      const got = await api('/update', { method: 'POST', body: { id: a.id } });
      if (got && got.ok !== false) ctx.drawer.close();
      return got;
    }, said, { class: 'root' });
    body.append(
      el('p', { class: 'lede', text: a.name + ' ' + a.version + ' comes with this version of panel. This '
        + 'device runs ' + (a.installed_version || 'an older one') + '. Updating downloads it and restarts '
        + a.name + '. It might then upgrade its own data, and that can’t be undone.' }),
      el('p', { class: 'dim', text: 'Downloads ' + (a.size ? fmt.bytes(a.size) : 'its image') + '.' }),
      el('div', { class: 'fwactions' }, update), said);
  });

  /* A newer version than panel carries (1.212.0): what happens, what a
   * copy of the data needs and whether there is room, then Update. */
  const openSelfUpdate = (a) => ctx.drawer.open('Update ' + a.name + ' to ' + a.newer.version + '?', (body) => {
    const said = el('div');
    said.hidden = true;
    const room = el('p', { class: 'dim', text: 'Measuring ' + a.name + '’s data…' });
    const update = act('Update', 'Starting…', async () => {
      const got = await api('/selfupdate', { method: 'POST', body: { id: a.id, version: a.newer.version } });
      if (got && got.ok !== false) ctx.drawer.close();
      return got;
    }, said, { class: 'root' });
    update.disabled = true;
    body.append(
      el('p', { class: 'lede', text: a.name + ' ' + a.newer.version + ' is out. This device runs '
        + (a.installed_version || 'an older one') + '. panel hasn’t tested ' + a.newer.version + ' yet, so it does this:' }),
      el('ol', { class: 'apsteps' },
        el('li', { text: 'Downloads it, while ' + a.name + ' keeps running.' }),
        el('li', { text: 'Stops ' + a.name + ' and checks the new version on this device: nothing runs as root, it only '
          + 'listens where it should, and it starts again after a stop. If it fails, nothing changes.' }),
        el('li', { text: 'Copies ' + a.name + '’s own data, then starts ' + a.newer.version + '. If it doesn’t answer within '
          + 'five minutes, panel puts ' + (a.installed_version || 'the old version') + ' back by itself.' })),
      el('p', { text: 'For 14 days you can undo it: panel keeps ' + (a.installed_version || 'the old version')
        + ' and the copy of its data. Keep it sooner to free the space. Your own folders aren’t touched.' }),
      room, el('div', { class: 'fwactions' }, update), said);
    api('/datasize', { method: 'POST', body: { id: a.id } }).then((got) => {
      if (!got || got.ok === false) {
        room.textContent = 'Its data couldn’t be measured: ' + ((got && got.problem) || 'no answer') + '.';
        return;
      }
      room.textContent = 'The copy of its data takes ' + fmt.bytes(got.bytes) + ', and there is '
        + fmt.bytes(got.free) + ' free beside it.' + (got.room ? '' : ' That isn’t enough room, so it can’t be updated this way.');
      update.disabled = !got.room;
    }).catch((err) => { room.textContent = 'Its data couldn’t be measured: ' + why(err) + '.'; });
  });

  // Undo an update (1.212.0): what goes back, and what is lost.
  const openUndo = (a) => ctx.drawer.open('Undo the update of ' + a.name + '?', (body) => {
    const said = el('div');
    said.hidden = true;
    const undo = act('Undo', 'Starting…', async () => {
      const got = await api('/undo', { method: 'POST', body: { id: a.id } });
      if (got && got.ok !== false) ctx.drawer.close();
      return got;
    }, said, { class: 'danger' });
    body.append(
      el('p', { class: 'lede', text: a.name + ' goes back to ' + a.undo.from + ', with its own data as it was on '
        + dateOf(a.undo.at) + '. Whatever changed in ' + a.name + ' since then, like what was watched or new settings, '
        + 'is lost. Your own folders aren’t touched.' }),
      el('div', { class: 'fwactions' }, undo), said);
  });

  /* Moving to a disk the NAS module mounts (1.115.0, decisions 95-99):
   * what is there is copied, checked and switched to, the app stopped
   * meanwhile; the old copy stays until it is removed. f is the folder, or
   * null for the app's own data. */
  const under = (path, at) => path === at || String(path).startsWith(at + '/');
  const moveChoices = (a, f, said) => {
    const now = f ? (a.folders_now || {})[f.id] : a.data_now;
    const writes = !f || f.write;
    const rows = el('div', { class: 'rows' });
    const move = (disk, label) => act(label, 'Starting…', async () => {
      const got = await api('/move', { method: 'POST', body: { id: a.id, folder: f ? f.id : '', disk } });
      if (got && got.ok !== false) ctx.drawer.close();
      return got;
    }, said, { class: 'quiet' });
    for (const d of (last && last.nas_disks) || []) {
      if (under(now, d.at)) continue;
      const why = !d.mounted ? 'not mounted'
        : writes && !d.writable ? d.fstype + ': apps only read from it' : '';
      const b = move(d.name, 'Move to ' + d.name);
      // One job at a time: the installer would refuse it (review, 1.115.0).
      b.disabled = Boolean(why) || Boolean(last && last.job && last.job.state === 'running');
      b.setAttribute('aria-label', 'Move ' + (f ? f.label : 'its own data') + ' to ' + d.name);
      rows.append(el('div', { class: 'ctrow' },
        el('div', { class: 'who' }, el('div', { class: 'name', text: d.name }),
          el('div', { class: 'dim', text: [d.at, d.fstype, d.mounted ? fmt.bytes(d.free) + ' free' : '', why]
            .filter(Boolean).join('  ·  ') })),
        el('div', { class: 'acts' }, b)));
    }
    const onDisk = ((last && last.nas_disks) || []).some((d) => under(now, d.at));
    if (onDisk) {
      const home = f ? (a.defaults || {})[f.id] || f.default : a.data_home;
      rows.append(el('div', { class: 'ctrow' },
        el('div', { class: 'who' }, el('div', { class: 'name', text: 'This device' }),
          el('div', { class: 'dim', text: home })),
        el('div', { class: 'acts' }, Object.assign(move('', 'Move back'),
          { disabled: Boolean(last && last.job && last.job.state === 'running') }))));
    }
    if (!rows.children.length) return null;
    return el('div', {},
      el('h3', { text: f ? 'Or move what is in it to a disk' : 'Move it to a disk' }),
      el('p', { class: 'dim', text: a.name + ' is stopped while panel copies it. It starts again once panel has checked the copy and '
        + 'switched to it. The old copy stays where it was until you remove it.'
        + (f && !f.write ? ' A disk without Linux permissions (exFAT, NTFS) is fine for this, because it’s only read.' : '') }),
      rows);
  };

  const openData = (a) => ctx.drawer.open(a.name + ': its own data', (body) => {
    const said = el('div');
    said.hidden = true;
    const choices = moveChoices(a, null, said);
    body.append(
      el('p', { class: 'lede', text: 'Its settings, database and caches. They’re at ' + a.data_now + '.' }),
      choices || el('p', { class: 'dim', text: 'No disk to move it to. You mount disks on the NAS page. '
        + 'Its data needs a disk formatted with btrfs or ext4.' }),
      said);
  });

  const openDrop = (a, c) => ctx.drawer.open('Remove the old copy?', (body) => {
    const said = el('div');
    said.hidden = true;
    const drop = ctx.button('Remove it', () => run(async () => {
      const got = await api('/drop', { method: 'POST', body: { id: c.app, path: c.path } });
      if (got && got.ok !== false) ctx.drawer.close();
      return got;
    }, said), { class: 'danger', busy: 'Removing…' });
    body.append(
      el('p', { class: 'lede', text: c.path + ' is what ' + (a ? a.name : c.app) + ' had before it moved to '
        + c.moved_to + ' on ' + dateOf(c.at) + ': ' + c.files + ' files, '
        + fmt.bytes(c.bytes) + '. Removing it deletes them. panel doesn’t touch what’s at ' + c.moved_to + '.' }),
      el('div', { class: 'fwactions' }, drop), said);
  });

  const openFolder = (a, f) => ctx.drawer.open(a.name + ': ' + f.label, (body) => {
    const said = el('div');
    said.hidden = true;
    const input = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false',
      value: (a.folders_now && a.folders_now[f.id]) || f.default });
    const save = act('Use this folder', 'Starting…', async () => {
      const got = await api('/folders', { method: 'POST',
        body: { id: a.id, folders: { [f.id]: input.value.trim() } } });
      if (got && got.ok !== false) ctx.drawer.close();
      return got;
    }, said, { class: 'root' });
    body.append(
      el('p', { class: 'lede', text: a.name + ' sees this folder as ' + f.at + '. Changing it restarts '
        + a.name + '; what is in the old folder stays there.' }),
      field('Folder', input, folderHint(f)), diskChoices(input, f),
      el('div', { class: 'fwactions' }, save), moveChoices(a, f, said), said);
  });

  /* Jellyfin: one form, two jobs. Not set up yet, the name and password
   * become its first administrator -- made from here, while its port is
   * shut, so nobody on the network can claim it first -- and then the key.
   * Set up: an administrator's, for the key. */
  const openConnect = (a, fresh) => ctx.drawer.open(fresh ? 'Make Jellyfin’s administrator' : 'Connect to Jellyfin', (body) => {
    const said = el('div');
    said.hidden = true;
    const acct = accountFields(fresh ? 'Administrator’s name' : 'Jellyfin administrator');
    if (!fresh) acct.nodes[2].hidden = true;
    const connect = act(fresh ? 'Make the administrator and connect' : 'Connect', 'Connecting…', async () => {
      if (fresh) {
        const v = acct.value();
        if (v.problem) return { ok: false, problem: v.problem };
      }
      const got = await api('/jellyfin/connect', { method: 'POST',
        body: { username: acct.user.value.trim(), password: acct.pass.value } });
      if (got && got.ok !== false) ctx.drawer.close();
      return got;
    }, said, { class: 'root' });
    body.append(
      el('p', { class: 'lede', text: fresh
        ? 'Jellyfin has no administrator yet. Choose its name and password here. panel makes the '
          + 'account, finishes Jellyfin’s setup and makes itself a key named “Panel”. Until '
          + 'then Jellyfin’s port stays shut, so nobody else on the network can set it up first. panel '
          + 'doesn’t keep the password. You use it to sign in to Jellyfin.'
        : 'To show what’s playing, and to pause and stop it, panel needs a key for Jellyfin. Type '
          + 'a Jellyfin administrator’s name and password. panel signs in once, makes a key named '
          + '“Panel”, and signs out. It doesn’t keep the password.' }),
      ...acct.nodes, el('div', { class: 'fwactions' }, connect), said);
  });

  /* Plex (1.128.0): linked to a Plex account with a code from
   * plex.tv/claim, which lasts four minutes -- so asked for here, when it
   * is about to be used, not at install, which can take longer. */
  const openPlexClaim = () => ctx.drawer.open('Link Plex to your Plex account', (body) => {
    const said = el('div');
    said.hidden = true;
    const code = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false', placeholder: 'claim-…' });
    const claim = act('Link it', 'Linking…', async () => {
      const v = code.value.trim();
      if (!/^claim-[A-Za-z0-9_-]{8,64}$/.test(v)) {
        return { ok: false, problem: 'That isn’t a claim code. A claim code starts with "claim-". Copy it from plex.tv/claim.' };
      }
      const got = await api('/plex/claim', { method: 'POST', body: { code: v } });
      if (got && got.ok !== false) ctx.drawer.close();
      return got;
    }, said, { class: 'root' });
    body.append(
      el('p', { class: 'lede', text: 'A Plex server belongs to a Plex account. Sign in at plex.tv/claim on any '
        + 'device, copy the code it shows (it lasts four minutes), and paste it here. panel gives it to '
        + 'Plex on this machine, and only then opens its ports. panel doesn’t keep the code.' }),
      el('p', {}, el('a', { href: 'https://plex.tv/claim', target: '_blank', rel: 'noopener', text: 'Open plex.tv/claim' })),
      el('div', { class: 'fwfield' }, el('label', { class: 'fwlabel', text: 'Claim code' }), code),
      el('div', { class: 'fwactions' }, claim), said);
  });

  const openSyncthing = (a, first) => ctx.drawer.open(first ? 'Set Syncthing’s password' : 'A new password for Syncthing', (body) => {
    const said = el('div');
    said.hidden = true;
    const acct = accountFields('Name for its web page');
    const st = a.addon_state || {};
    if (st.user) acct.user.value = st.user;
    const set = act('Set the password', 'Setting…', async () => {
      const v = acct.value();
      if (v.problem) return { ok: false, problem: v.problem };
      const got = await api('/syncthing/account', { method: 'POST', body: v });
      if (got && got.ok !== false) ctx.drawer.close();
      return got;
    }, said, { class: 'root' });
    body.append(
      el('p', { class: 'lede', text: 'Syncthing’s web page asks for this name and password. panel sets '
        + 'them with Syncthing’s own key, and doesn’t keep either.'
        + (first ? ' Until they’re set, its ports stay shut.' : '') }),
      ...acct.nodes, el('div', { class: 'fwactions' }, set), said);
  });

  /* --- what an app gets ----------------------------------------------------- */

  function whatItGets(a) {
    const items = [];
    items.push('Runs as its own account, ' + a.user + ', with no privileges, in a container of its own.');
    /* Its ports, under what they all share, said once (1.117.0: four lines
     * of "open to your local networks only, once its password is set"). */
    const ports = (a.ports || []).map((p) => el('li', {},
      el('span', { text: (p.web ? 'Its web page' : p.name.charAt(0).toUpperCase() + p.name.slice(1)) + ': ' }),
      el('span', { class: 'port', text: p.proto.toUpperCase() + ' ' + p.port })));
    const list = el('ul', { class: 'appgets' }, ...items.map((t) => el('li', { text: t })));
    if (ports.length) {
      list.append(el('li', {}, el('span', { text: (ports.length === 1 ? 'One port' : ports.length + ' ports')
        + ', open to your local networks only' + (a.first_run ? ', once ' + firstAccount(a) : '') + ':' }),
      el('ul', { class: 'sub' }, ...ports)));
    }
    for (const f of a.folders || []) {
      list.append(el('li', { text: f.label + ': a folder you choose, ' + (f.write ? 'which it may change.' : 'read-only.') }));
    }
    return list;
  }

  /* --- the page ------------------------------------------------------------- */

  const problem = el('div');
  problem.hidden = true;

  // The job running, or the last one while it is news.
  const jobTitle = el('span');
  const jobTag = el('span', { class: 'tag' });
  const jobSteps = el('div', { class: 'rows' });
  const jobSaid = el('div');
  jobSaid.hidden = true;
  const jobCard = el('div', { class: 'panelcard' },
    el('div', { class: 'head' }, jobTitle, jobTag),
    el('div', { class: 'inner' }, jobSteps, jobSaid));
  jobCard.hidden = true;

  const search = el('input', { type: 'search', placeholder: 'Search the catalogue', autocomplete: 'off',
    'aria-label': 'Search the catalogue' });
  const category = el('select', { 'aria-label': 'Category' },
    el('option', { value: '', text: 'Every kind' }),
    ...Object.entries(CATEGORY).map(([v, t]) => el('option', { value: v, text: t })));

  /* --- painting ------------------------------------------------------------- */

  // A row's parts, kept here rather than found by walking the row.
  const parts = new WeakMap();

  /* The job running, or the last one for ten minutes after -- a failure
   * too, unless what failed has been put right since: Syncthing's password
   * set from its card after the install could not (review, 1.109.0). */
  const paintJob = (j) => {
    const target = j && ((last && last.apps) || []).find((a) => a.id === j.app);
    const mended = j && j.state === 'failed' && j.action === 'install' && target && target.installed && target.set_up;
    const recent = j && !mended && (j.state === 'running'
      || (j.finished && Date.now() - new Date(j.finished).getTime() < 10 * 60 * 1000));
    jobCard.hidden = !recent;
    if (!recent) return;
    jobTitle.textContent = j.state === 'running' ? (ACTION[j.action] || j.action) + ' ' + j.name
      : j.name + (j.state === 'done' ? ' ' + (ACTION_DONE[j.action] || 'done') : ': ' + (ACTION[j.action] || j.action).toLowerCase() + ' failed');
    jobTag.textContent = j.state === 'running' ? 'working' : j.state;
    jobTag.className = 'tag ' + (j.state === 'done' ? 'ok' : j.state === 'failed' ? 'bad' : 'off');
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

  const statusOf = (a) => {
    const st = a.addon_state || {};
    if (!a.on) return 'Stopped. It stays stopped, even when the device restarts, until you start it here.';
    if (a.unit === 'failed') return 'It stopped with an error. "journalctl -u panel-' + a.id + '" says why.';
    if (!a.answering) {
      return a.unit === 'active' || a.unit === 'activating'
        ? 'Starting. The first start, and one after an update, can take a minute or two.'
        : 'Not running (' + (a.unit || 'unknown') + ').';
    }
    if (!a.set_up) {
      if (a.addon === 'jellyfin') return 'Waiting for its administrator. Until it has one only this device can reach it.';
      if (a.addon === 'syncthing') return 'Its web page has no password yet. Until it has, its ports stay shut.';
      if (a.addon === 'plex') return 'Not linked to a Plex account yet. Until it is, its ports stay shut.';
      if (a.addon === 'trek') return 'Its first administrator isn’t made yet. Until it is, its port stays shut. '
        + 'If the install said TREK didn’t take the email and password, remove it with its data and install it again.';
      if (a.addon === 'yuvomi') return 'Its first administrator isn’t made yet. Until it is, its port stays shut. '
        + 'Remove it with its data and install it again to make one.';
      return 'Waiting to be set up.';
    }
    // Plex says it is not linked, though it was (1.137.0, decision 195).
    if (a.addon === 'plex' && st.unclaimed) {
      return 'Plex says it isn’t linked to a Plex account any more, so its apps can’t find it. Link it again below.';
    }
    const extra = a.addon === 'syncthing' && st.user ? ' Its web page asks for the name ' + st.user + '.'
      : (a.addon === 'trek' || a.addon === 'yuvomi') && st.user ? ' Its first administrator is ' + st.user + '.' : '';
    return (a.web_port ? 'Answering at ' + webURL(a) + ' on your local networks.' : 'Running.') + extra;
  };

  // Where a path is: on one of the NAS module's disks, by its name, or on this device.
  const placeOf = (path) => {
    const d = ((last && last.nas_disks) || []).find((x) => path === x.at || String(path).startsWith(x.at + '/'));
    return d ? d.name : '';
  };

  /* An installed app in its drawer (1.169.0, decision 293): the drawer's
   * title is its name. Remove goes last, after the app's own setup
   * (paintAddon). */
  const renderInstalled = (a) => {
    const p = {
      unitTag: el('span', { class: 'pill' }), version: el('span', { class: 'dim' }),
      status: el('p'), open: el('a', { class: 'btn root', target: '_blank', rel: 'noopener', text: 'Open ' + a.name }),
      acts: el('div', { class: 'cardacts' }), folders: el('div'), copies: el('div'),
      copiesBox: null, copiesSum: el('span', { class: 'dim' }),
      addon: [], playing: el('div', { class: 'rows' }), playingNote: el('p', { class: 'dim' }),
      said: el('div'), callout: el('div'), newer: el('div'), newerShape: '',
    };
    p.said.hidden = true;
    p.start = act('Start', 'Starting…', () => api('/start', { method: 'POST', body: { id: a.id } }), p.said);
    p.stop = act('Stop', 'Stopping…', () => api('/stop', { method: 'POST', body: { id: a.id } }), p.said, { class: 'quiet' });
    p.update = ctx.button('Update to ' + a.version, () => openUpdate(p.app));
    p.remove = ctx.button('Remove', () => openRemove(p.app), { class: 'danger' });
    for (const [b, what] of [[p.start, 'Start'], [p.stop, 'Stop'], [p.remove, 'Remove']]) b.setAttribute('aria-label', what + ' ' + a.name);
    p.acts.append(p.open, p.start, p.stop, p.update);
    p.remove.textContent = 'Remove ' + a.name + '\u2026';
    p.removeRow = el('div', { class: 'cardacts apremove' }, p.remove);
    /* What it keeps where, and the old copies a move left: a box each,
     * so the two are not one list (1.116.0). */
    p.copiesBox = el('div', { class: 'box' },
      el('div', { class: 'boxhead' }, el('span', { text: 'Old copies' }), el('span', { class: 'spacer' }), p.copiesSum),
      p.copies);
    const card = el('div', { class: 'nsdrawer apdrawer' },
      el('div', { class: 'nsstate' }, p.version, el('span', { class: 'spacer' }), p.unitTag),
      p.status, p.callout, p.newer, p.acts, p.said,
      el('div', { class: 'box' }, el('div', { class: 'boxhead' }, el('span', { text: 'Where it keeps things' })), p.folders),
      p.copiesBox);
    p.card = card;
    p.shape = null;
    parts.set(card, p);
    return card;
  };

  // One thing in a box: its picture, its name in words, where it is, on which disk.
  const fileRow = (open) => {
    const q = { ic: el('span', { class: 'ic' }), name: el('div', { class: 'name' }), path: el('div', { class: 'where' }),
      bad: el('div'), chip: el('span', { class: 'chip' }), chev: el('span', { class: 'chev', text: '\u203a' }) };
    q.bad.hidden = true;
    const row = el('div', { class: 'frow' }, q.ic, el('div', { class: 'what' }, q.name, q.path, q.bad), q.chip, q.chev);
    row.onclick = () => { if (canManage()) open(); };
    row.onkeydown = (e) => {
      if ((e.key === 'Enter' || e.key === ' ') && canManage()) {
        e.preventDefault();
        open();
      }
    };
    parts.set(row, q);
    return row;
  };
  const clickable = (row, q, title) => {
    const may = canManage();
    row.classList.toggle('fwrow', may);
    if (may) {
      row.setAttribute('tabindex', '0');
      row.setAttribute('role', 'button');
      row.title = title;
    } else {
      row.removeAttribute('tabindex');
      row.removeAttribute('role');
      row.title = '';
    }
    q.chev.hidden = !may;
  };
  const glyph = (q, name) => {
    if (q.ic.dataset.g !== name) {
      q.ic.dataset.g = name;
      clear(q.ic).append(icon(name, 18));
    }
  };

  const paintFolders = (p, a) => {
    /* A folder is changed by clicking it, for an account that may: the
     * row is the thing being edited (drawer-check). */
    const rows = [...(a.folders || []), { id: '_data', data: true, label: 'Its own data' }];
    ctx.list(p.folders, rows, (f) => f.id, (f) => fileRow(() => (f.data ? openData(p.app) : openFolder(p.app, f))), (row, f) => {
      const q = parts.get(row);
      const path = f.data ? (a.data_now || '') : ((a.folders_now || {})[f.id] || '');
      glyph(q, f.data ? 'data' : 'folder');
      q.name.textContent = f.data ? 'Its own data: settings, database, caches'
        : f.label + (f.write ? '' : ' (read-only)');
      words(q.path, { path }, f.data ? '' : ' as ', f.data ? '' : { path: f.at });
      const disk = placeOf(path);
      q.chip.textContent = disk || 'this device';
      q.chip.className = 'chip' + (disk ? ' disk' : '');
      say(q.bad, (a.folder_problems || {})[f.id] || '');
      clickable(row, q, f.data ? 'Move ' + a.name + '’s own data' : 'Choose another folder for ' + f.label);
    });
    const copies = ((last && last.old_copies) || []).filter((c) => c.app === a.id);
    p.copiesBox.hidden = !copies.length;
    p.copiesSum.textContent = copies.length ? fmt.bytes(copies.reduce((n, c) => n + (c.bytes || 0), 0))
      + ' in ' + copies.length + (copies.length === 1 ? ' copy' : ' copies') : '';
    ctx.list(p.copies, copies, (c) => c.path, (c) => fileRow(() => openDrop(p.app, c)), (row, c) => {
      const q = parts.get(row);
      glyph(q, 'copy');
      q.name.textContent = (c.folder ? 'Its folder' : 'Its own data') + ', from before it moved to ' + (placeOf(c.moved_to) || 'this device');
      words(q.path, { path: c.path });
      q.chip.textContent = fmt.bytes(c.bytes);
      q.chip.className = 'chip';
      clickable(row, q, 'Remove the old copy at ' + c.path);
    });
  };

  /* The add-on's part of the card: its own heads and sections, straight in
   * the card so they are drawn as the card's; rebuilt only when what it
   * offers changes. */
  const paintAddon = (p, a) => {
    const st = a.addon_state || {};
    let shape = '';
    if (a.addon === 'jellyfin') shape = 'jf/' + Boolean(st.connected) + '/' + (st.set_up === false) + '/' + canManage();
    if (a.addon === 'syncthing') shape = 'st/' + Boolean(a.set_up) + '/' + canManage();
    if (a.addon === 'plex') shape = 'px/' + Boolean(a.set_up) + '/' + Boolean((a.addon_state || {}).unclaimed) + '/' + canManage();
    if (p.shape !== shape) {
      p.shape = shape;
      for (const n of p.addon) p.card.removeChild(n);
      p.addon = [];
      if (a.addon === 'jellyfin') {
        /* The sentence and its one button on one line (1.117.0). */
        p.connLine = el('p', { class: 'text' });
        const line = el('div', { class: 'lineact' }, p.connLine);
        const box = el('div', { class: 'inner' }, line);
        const said = el('div');
        said.hidden = true;
        if (st.connected && canManage()) {
          line.append(act('Disconnect', 'Disconnecting…', () => api('/jellyfin/disconnect', { method: 'POST', body: {} }), said, { class: 'quiet' }));
        } else if (canManage()) {
          line.append(ctx.button(st.set_up === false ? 'Make its administrator' : 'Connect', () => openConnect(p.app, st.set_up === false)));
        }
        box.append(said);
        // What is playing, a box of its own like the folders (1.116.0).
        p.playHead = el('div', { class: 'boxhead' }, el('span', { text: 'Now playing' }));
        p.playBox = el('div', { class: 'box' }, p.playHead, p.playing, p.playingNote);
        box.prepend(p.playBox);
        p.addon.push(box);
      }
      if (a.addon === 'plex' && (!a.set_up || (a.addon_state || {}).unclaimed) && canManage()) {
        p.addon.push(el('div', { class: 'inner' }, el('div', { class: 'cardacts' },
          ctx.button('Link to your Plex account', () => openPlexClaim()))));
      }
      if (a.addon === 'syncthing' && canManage()) {
        p.addon.push(el('div', { class: 'inner' }, el('div', { class: 'cardacts' },
          ctx.button(a.set_up ? 'New password' : 'Set its password', () => openSyncthing(p.app, !a.set_up),
            { class: a.set_up ? 'quiet' : '' }))));
      }
      if (p.removeRow) p.addon.push(p.removeRow);
      p.card.append(...p.addon);
    }
    if (a.addon === 'jellyfin' && p.playHead) {
      // What is playing only once there is a key to ask with.
      p.playHead.hidden = !st.connected;
      p.playBox.hidden = !st.connected || (p.playing.hidden && p.playingNote.hidden);
    }
    if (a.addon === 'jellyfin' && p.connLine) {
      p.connLine.textContent = st.connected
        ? 'The panel is connected, with a key made as ' + (st.connected_as || 'an administrator')
          + (st.connected_at ? ' on ' + dateOf(st.connected_at) : '') + '.'
        : (st.set_up === false ? 'Jellyfin has no administrator yet. panel makes it for you, here.'
          : 'Connect the panel to Jellyfin to see what is playing here and on Home.');
    }
  };

  const updateInstalled = (card, a) => {
    const p = parts.get(card);
    p.app = a;
    const [word, kind] = a.on ? (UNIT[a.unit] || [a.unit || 'unknown', 'off']) : ['stopped', 'off'];
    p.unitTag.textContent = word;
    p.unitTag.className = 'pill ' + kind;
    p.version.textContent = a.name + ' ' + (a.installed_version || '');
    p.status.textContent = statusOf(a);
    const open = a.web_port && a.on && a.answering && a.set_up;
    p.open.hidden = !open;
    if (open) p.open.href = webURL(a);
    p.start.hidden = a.on || !canControl();
    p.stop.hidden = !a.on || !canControl();
    p.update.hidden = !a.update || !canManage();
    p.remove.hidden = !canManage();
    clear(p.callout);
    if (!a.offered) {
      p.callout.append(el('div', { class: 'callout' }, el('span', { text: a.name + ' ' + a.version
        + ' hasn’t been checked on this kind of device (' + last.arch + ') yet, so you can’t install it '
        + 'again or update it here. It keeps running as it is.' })));
    } else if (!a.set_up && a.answering && !canManage()) {
      p.callout.append(el('div', { class: 'callout' }, el('span', { text: a.name + ' is waiting until '
        + firstAccount(a) + ', which an account that may manage apps does here.' })));
    }
    paintNewer(p, a);
    paintFolders(p, a);
    paintAddon(p, a);
  };

  /* A newer version out, or an update that can be undone (1.212.0):
   * painted again only when that changes, so a button pressed keeps its
   * "Starting…". */
  const paintNewer = (p, a) => {
    const shape = JSON.stringify([a.newer, a.undo, a.update, canManage()]);
    if (shape === p.newerShape) return;
    p.newerShape = shape;
    clear(p.newer);
    if (a.undo) {
      const said = el('div');
      said.hidden = true;
      const keep = act('Keep ' + a.undo.to, 'Keeping…', () => api('/keep', { method: 'POST', body: { id: a.id } }), said, { class: 'quiet' });
      p.newer.append(el('div', { class: 'box apnewer' },
        el('p', { text: 'Updated from ' + a.undo.from + ' to ' + a.undo.to + ' on ' + dateOf(a.undo.at) + '. panel keeps '
          + a.undo.from + ' and a copy of ' + a.name + '’s data from before (' + fmt.bytes(a.undo.bytes) + ') until '
          + dateOf(a.undo.until) + ', then removes them.' }),
        canManage() ? el('div', { class: 'cardacts' }, keep, ctx.button('Undo\u2026', () => openUndo(p.app), { class: 'quiet' })) : null,
        said));
    } else if (a.newer && !a.update) {
      p.newer.append(el('div', { class: 'box apnewer' },
        el('p', { text: a.name + ' ' + a.newer.version + ' is out. panel hasn’t tested it yet: updating checks it on this '
          + 'device first and keeps a copy of ' + a.name + '’s data, so you can undo it for 14 days.' }),
        canManage() ? el('div', { class: 'cardacts' }, ctx.button('Update to ' + a.newer.version + '\u2026',
          () => openSelfUpdate(p.app))) : null));
    }
  };

  // A catalogue entry in its drawer, with Install (1.169.0, decision 293).
  const renderEntry = (a) => {
    const p = {
      tag: el('span', { class: 'tag off' }), summary: el('p'), gets: el('div'), size: el('span', { class: 'dim' }),
      cert: el('p', { class: 'dim' }), about: el('p'), home: el('a', { target: '_blank', rel: 'noopener' }),
    };
    p.install = ctx.button('Install', () => openInstall(p.app));
    p.install.setAttribute('aria-label', 'Install ' + a.name);
    const card = el('div', { class: 'nsdrawer apdrawer' },
      el('div', { class: 'nsstate' }, p.tag, el('span', { class: 'spacer' }), p.size),
      p.summary, p.gets, p.about, p.home, p.cert, el('div', { class: 'cardacts' }, p.install));
    parts.set(card, p);
    return card;
  };

  const updateEntry = (card, a) => {
    const p = parts.get(card);
    const changed = !p.app || p.app.version !== a.version;
    p.app = a;
    p.tag.textContent = CATEGORY[a.category] || a.category;
    p.summary.textContent = a.summary;
    p.about.textContent = a.about;
    p.home.textContent = a.homepage || '';
    p.home.href = a.homepage || '#';
    p.home.hidden = !a.homepage;
    p.size.textContent = a.version + (a.size ? '  ·  ' + fmt.bytes(a.size) : '');
    if (changed) {
      clear(p.gets);
      p.gets.append(whatItGets(a));
    }
    p.cert.textContent = a.offered
      ? 'Checked on this kind of device (' + last.arch + ')'
        + (a.certified && a.certified.os ? ', ' + a.certified.os : '') + '.'
      : 'Not offered here yet, because it hasn’t been tested on this kind of device (' + last.arch + ').';
    p.install.hidden = !a.offered || !canManage();
    p.install.disabled = Boolean(last.job && last.job.state === 'running');
  };

  const matches = (a) => {
    const q = search.value.trim().toLowerCase();
    if (category.value && a.category !== category.value) return false;
    return !q || [a.name, a.summary, a.about, CATEGORY[a.category] || ''].some((t) => (t || '').toLowerCase().includes(q));
  };

  const clock = (s) => {
    s = Math.max(0, Math.floor(s || 0));
    const h = Math.floor(s / 3600), m = Math.floor(s / 60) % 60, sec = s % 60;
    const two = (n) => String(n).padStart(2, '0');
    return h ? h + ':' + two(m) + ':' + two(sec) : m + ':' + two(sec);
  };

  const command = (s, cmd) => api('/command', { method: 'POST', body: { session: s.id, command: cmd } });

  const paintPlaying = (p, got) => {
    const all = got.sessions || [];
    const playing = all.filter((s) => s.playing);
    ctx.list(p.playing, playing, (s) => s.id, () => {
      const q = {
        name: el('div', { class: 'name' }), sub: el('div', { class: 'dim' }),
        use: el('span', { class: 'use' }), acts: el('div', { class: 'acts' }), said: el('div'),
      };
      q.said.hidden = true;
      const row = el('div', { class: 'ctrow' }, el('div', { class: 'who' }, q.name, q.sub, q.said), q.use, q.acts);
      parts.set(row, q);
      return row;
    }, (row, s) => {
      const q = parts.get(row);
      q.name.textContent = s.title || 'Something';
      q.sub.textContent = [s.subtitle, 'on ' + (s.device || s.client || 'a client') + (s.user ? ' (' + s.user + ')' : '')]
        .filter(Boolean).join('  ·  ');
      q.use.textContent = (s.length ? clock(s.position) + ' / ' + clock(s.length) : '') + (s.paused ? '  ·  paused' : '');
      // Rebuilt only when what they offer changes (see the file's head).
      const offer = canControl() && s.control ? (s.paused ? 'paused' : 'playing') : '';
      if (q.acts.dataset.offer !== offer) {
        q.acts.dataset.offer = offer;
        clear(q.acts);
        if (offer) {
          const first = offer === 'paused'
            ? act('Resume', 'Resuming…', () => command(s, 'resume'), q.said, { class: 'quiet' })
            : act('Pause', 'Pausing…', () => command(s, 'pause'), q.said, { class: 'quiet' });
          const stop = act('Stop', 'Stopping…', () => command(s, 'stop'), q.said, { class: 'quiet' });
          first.dataset.label = first.textContent;
          stop.dataset.label = 'Stop';
          q.acts.append(first, stop);
        }
      }
      // Named for what plays now: the next episode keeps the buttons (review).
      for (const b of q.acts.children) b.setAttribute('aria-label', b.dataset.label + ' ' + (s.title || ''));
      q.acts.hidden = !offer;
    });
    const idle = all.length - playing.length;
    p.playingNote.textContent = got.problem || ((playing.length ? '' : 'Nothing is playing. ')
      + (idle ? idle + ' other app' + (idle === 1 ? ' is' : 's are') + ' open.' : ''));
    p.playingNote.hidden = !p.playingNote.textContent;
    p.playing.hidden = !playing.length;
    if (p.playBox) p.playBox.hidden = p.playing.hidden && p.playingNote.hidden;
  };

  /* --- the new look (1.169.0; decisions 260, 292-295) -------------------
   *
   * One page: the sentence; the installed apps as rows, Open on those that
   * answer, the rest in the app's drawer, which follows it; Now playing
   * while something plays; old copies of apps removed since; the
   * catalogue as rows, searched, each opening a drawer with Install. The
   * old page, with a card for each app, went at 1.176.0 (decision 326). */
  const nLine = el('p', { class: 'hnline apline', text: appsSentence(null) });
  const nInstalled = el('div', { class: 'sllist' });
  const nNone = el('p', { class: 'dim', text: 'No app is installed yet. Choose one from the catalogue below.' });
  const nInstalledSec = el('section', { class: 'dnsec apinstalled' }, head3(ctx, 'Installed'), nNone, nInstalled);
  // What is playing: the page's own, as the card's parts (paintPlaying).
  const nPlay = { playing: el('div', { class: 'rows' }), playingNote: el('p', { class: 'dim' }) };
  const nPlaySec = el('section', { class: 'dnsec applaying', hidden: true }, head3(ctx, 'Now playing'), nPlay.playing, nPlay.playingNote);
  const nStray = el('div', { class: 'sllist' });
  const nStraySec = el('section', { class: 'dnsec apstray', hidden: true },
    head3(ctx, 'Kept from removed apps'), nStray);
  const nCatalogue = el('div', { class: 'sllist' });
  const nNoMatch = el('p', { class: 'dim', text: 'Nothing in the catalogue matches.' });
  const nCatalogueSec = el('section', { class: 'dnsec apcatalogue' },
    el('div', { class: 'vphead' }, head3(ctx, 'Catalogue')),
    el('div', { class: 'appfilter' }, search, category), nNoMatch, nCatalogue);
  const chev = () => el('span', { class: 'chev', 'aria-hidden': 'true', text: '›' });

  /* A row that opens a drawer, with room on its right for a link (Open)
   * or a word (Install): a button inside a button is not allowed, so the
   * row is a div that acts as one. */
  const nRow = (open) => {
    const q = { name: el('span', { class: 'slname' }), hint: el('span', { class: 'slhint' }), side: el('span', { class: 'nsside' }),
      link: el('a', { class: 'btn quiet', target: '_blank', rel: 'noopener', text: 'Open' }) };
    q.link.onclick = (e) => { if (e && e.stopPropagation) e.stopPropagation(); };
    q.row = el('div', { class: 'slrow aprow', tabindex: '0', role: 'button' },
      el('span', { class: 'grow' }, q.name, q.hint), q.side, q.link, chev());
    q.row.onclick = () => open(q.item);
    q.row.onkeydown = (e) => {
      if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); open(q.item); }
    };
    return q;
  };
  const rowParts = new WeakMap();
  const write = (row, w, side, href) => {
    const q = rowParts.get(row);
    if (q.name.textContent !== w.title) q.name.textContent = w.title;
    if (q.hint.textContent !== w.hint) q.hint.textContent = w.hint;
    q.hint.className = 'slhint' + (w.amber ? ' amber' : '');
    q.side.textContent = side || '';
    q.side.hidden = !side;
    q.link.hidden = !href;
    if (href) {
      q.link.href = href;
      q.link.setAttribute('aria-label', 'Open ' + w.title);
    }
  };

  /* A drawer open on an app: its parts, kept up to date at every look, and
   * closed when it is gone (removed, or installed from the catalogue). */
  let shownIn = null;
  const openAppDrawer = (a) => ctx.drawer.open(a.name, (body) => {
    const card = renderInstalled(a);
    updateInstalled(card, a);
    body.append(card);
    shownIn = { kind: 'app', id: a.id, card };
    refreshPlaying();
    return () => { shownIn = null; };
  });
  const openEntryDrawer = (a) => ctx.drawer.open(a.name + ' ' + a.version, (body) => {
    const card = renderEntry(a);
    updateEntry(card, a);
    body.append(card);
    shownIn = { kind: 'entry', id: a.id, card };
    return () => { shownIn = null; };
  });
  const followDrawer = (got) => {
    if (!shownIn) return;
    const a = (got.apps || []).find((x) => x.id === shownIn.id && Boolean(x.installed) === (shownIn.kind === 'app'));
    if (!a) { ctx.drawer.close(); return; }
    if (shownIn.kind === 'app') updateInstalled(shownIn.card, a); else updateEntry(shownIn.card, a);
  };

  const paintInstalled = (installed) => {
    ctx.list(nInstalled, installed, (a) => a.id, () => {
      const q = nRow(openAppDrawer);
      rowParts.set(q.row, q);
      return q.row;
    }, (row, a) => {
      rowParts.get(row).item = a;
      const w = appWords(a);
      write(row, w, '', w.open ? webURL(a) : '');
    });
    nNone.hidden = installed.length > 0;
  };
  const paintCatalogue = () => {
    if (!last || !last.apps) return;
    const shown = last.apps.filter((a) => !a.installed && matches(a));
    ctx.list(nCatalogue, shown, (a) => a.id, () => {
      const q = nRow(openEntryDrawer);
      rowParts.set(q.row, q);
      return q.row;
    }, (row, a) => {
      rowParts.get(row).item = a;
      const w = entryWords(a, fmt.bytes, CATEGORY);
      write(row, w, a.offered ? (canManage() ? w.act : '') : w.act, '');
    });
    const left = last.apps.filter((a) => !a.installed);
    nNoMatch.textContent = left.length ? 'Nothing in the catalogue matches.' : 'Every app in the catalogue is installed.';
    nNoMatch.hidden = shown.length > 0;
  };
  const paintStray = (got, installed) => {
    const stray = (got.old_copies || []).filter((c) => !installed.some((a) => a.id === c.app));
    nStraySec.hidden = !stray.length;
    ctx.list(nStray, stray, (c) => c.app + ':' + c.path, () => {
      const q = nRow((c) => { if (canManage()) openDrop((got.apps || []).find((x) => x.id === c.app), c); });
      rowParts.set(q.row, q);
      return q.row;
    }, (row, c) => {
      rowParts.get(row).item = c;
      const a = ((last && last.apps) || []).find((x) => x.id === c.app);
      write(row, { title: c.path, hint: (a ? a.name : c.app) + ' · ' + fmt.bytes(c.bytes) + ', left behind when it moved to ' + c.moved_to },
        canManage() ? 'Remove' : '', '');
    });
  };

  const paint = (got) => {
    nLine.textContent = appsSentence(got);
    if (got.unavailable) {
      say(problem, 'The Apps module isn’t answering: ' + got.unavailable);
      return;
    }
    say(problem, '');
    last = got;
    paintJob(got.job);
    const installed = (got.apps || []).filter((a) => a.installed);
    paintInstalled(installed);
    paintStray(got, installed);
    paintCatalogue();
    followDrawer(got);
  };

  // The search and the kind narrow the catalogue's rows.
  search.addEventListener('input', paintCatalogue);
  category.addEventListener('change', paintCatalogue);

  clear(ctx.root);
  ctx.root.append(el('div', { class: 'hn appage' },
    el('div', { class: 'hnhead' }, el('h2', { class: 'hntitle', text: 'Self-hosted' }), ctx.help ? ctx.help() : null, nLine),
    problem, jobCard, nInstalledSec, nPlaySec, nStraySec, nCatalogueSec));

  /* --- refreshing ----------------------------------------------------------- */

  let stopped = false;
  let timer = null;
  refresh = async () => {
    if (stopped || busy) return;
    try {
      const got = await api('/catalogue');
      paint(got);
    } catch (err) {
      say(problem, 'The Apps module isn’t answering: ' + why(err));
    }
  };
  // What is playing goes where it is shown: the page's section and the open drawer.
  const playTargets = () => {
    const drawn = shownIn && shownIn.kind === 'app' && shownIn.id === 'jellyfin' ? [parts.get(shownIn.card)] : [];
    return [nPlay, ...drawn];
  };
  refreshPlaying = async () => {
    if (stopped || busy || !last) return;
    const jf = (last.apps || []).find((a) => a.id === 'jellyfin' && a.installed);
    const targets = playTargets();
    if (!jf || !(jf.addon_state || {}).connected) {
      for (const p of targets) {
        p.playing.hidden = true;
        p.playingNote.textContent = '';
        p.playingNote.hidden = true;
        if (p.playBox) p.playBox.hidden = true;
      }
      nPlaySec.hidden = true;
      return;
    }
    try {
      const got = await api('/sessions');
      for (const p of targets) paintPlaying(p, got);
    } catch (err) {
      for (const p of targets) {
        p.playingNote.textContent = why(err);
        p.playingNote.hidden = false;
      }
    }
    // On the page while something plays (decision 294).
    nPlaySec.hidden = nPlay.playing.hidden;
  };
  // Quicker while a job runs, so its steps are seen as they go.
  const tick = async () => {
    await refresh();
    if (stopped) return;
    timer = setTimeout(tick, last && last.job && last.job.state === 'running' ? JOB_MS : IDLE_MS);
  };
  await tick();
  await refreshPlaying();
  const t2 = setInterval(refreshPlaying, PLAYING_MS);
  return () => {
    stopped = true;
    clearTimeout(timer);
    clearInterval(t2);
  };
}

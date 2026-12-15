/* Blocklists, on the DNS page.
 *
 * Its own file because the DNS page was already two cards and a settings
 * drawer, and this is a list with four actions on it.
 *
 * # THE STATE THAT MATTERS IS "FAILED BUT STILL BLOCKING"
 *
 * A list whose fetch failed keeps the names from its last good fetch --
 * they are on disk and dnsmasq is still using them. So a row has to be
 * able to say two things at once: how many names it is blocking, and that
 * the last attempt did not work. The mockup shows exactly this, and it is
 * why the row carries both a name count and an error line rather than one
 * status.
 *
 * Showing only the error would say the blocking had stopped. Showing only
 * the count would hide that the list is going stale.
 */

/* renderList builds one row.
 *
 * Separate from the loop so the states are visible together: never
 * fetched, fetched and working, fetched and now failing, and off. Each
 * reads differently and the differences are the point.
 */
function renderList(ctx, b, actions) {
  const { el } = ctx;
  const row = el('div', { class: 'blrow' });

  const enable = el('input', { type: 'checkbox', class: 'switch' });
  enable.checked = Boolean(b.enabled);
  enable.addEventListener('change', () => {
    const wanted = enable.checked;
    // Put it back at once: the state shown must be the machine's, not the
    // one somebody asked for, until the change lands.
    enable.checked = Boolean(b.enabled);
    actions.setEnabled(b.id, wanted);
  });

  /* What this list is doing, in one line under its name.
   *
   * The order is deliberate: a failure is said first because it is the
   * thing somebody needs to act on, and the count follows because it is
   * the reassurance that the failure has not cost anything yet.
   */
  let detail;
  if (!b.enabled) {
    detail = el('span', { class: 'dim', text: 'Off' });
  } else if (b.last_error) {
    detail = el('span', {},
      el('span', { class: 'bad', text: 'Could not fetch \u00b7 ' + b.last_error }),
      b.names
        ? el('span', { class: 'dim',
            text: ' \u00b7 still blocking ' + b.names.toLocaleString()
              + ' names from ' + ago(b.last_ok) })
        : el('span', { class: 'dim', text: ' \u00b7 nothing is loaded from this list' }));
  } else if (b.last_ok) {
    detail = el('span', { class: 'dim', text: 'Fetched ' + ago(b.last_ok) });
  } else {
    detail = el('span', { class: 'dim', text: 'Not fetched yet' });
  }

  row.append(
    el('div', { class: 'grow' },
      el('div', { class: 'bltitle', text: b.name }),
      el('p', { class: 'bldetail' }, detail),
      el('p', { class: 'blurl' }, el('code', { text: b.url }))),
    el('div', { class: 'blcount' },
      el('div', { class: 'n', text: b.names ? b.names.toLocaleString() : '\u2013' }),
      el('div', { class: 'l', text: 'names' })),
    enable,
    /* `danger`: the list and everything it was blocking go, and the
     * panel does not keep a copy to put back. */
    ctx.button('Remove', () => actions.remove(b.id, b.name), { class: 'danger' }));
  return row;
}

/* ago turns a timestamp into "6 hours ago".
 *
 * Relative, because "when did this last work" is a question about how
 * stale the list is, and a wall-clock time makes somebody do the
 * subtraction. An absent timestamp reads as "never" rather than 1970.
 */
function ago(ts) {
  const at = Date.parse(ts || '');
  if (!at) return 'never';
  const secs = Math.max(0, Math.round((Date.now() - at) / 1000));
  if (secs < 90) return 'just now';
  const mins = Math.round(secs / 60);
  if (mins < 90) return mins + ' minutes ago';
  const hours = Math.round(mins / 60);
  if (hours < 36) return hours + ' hours ago';
  return Math.round(hours / 24) + ' days ago';
}

export function blocklistCard(ctx, api) {
  const { el, clear } = ctx;

  const body = el('div', { class: 'inner' });
  const count = el('span', { class: 'dim blsummary' });
  const card = el('div', { class: 'panelcard' },
    el('div', { class: 'head' },
      el('span', { text: 'Blocklists' }),
      el('span', { class: 'spacer' }),
      count,
      ctx.button('Refresh all', () => refreshAll(), { class: 'quiet', busy: 'Fetching\u2026' }),
      ctx.button('Add a list', () => addList(), { class: 'quiet' })),
    body);

  const problem = el('div', { class: 'err' });
  problem.hidden = true;

  const fail = (msg, detail) => {
    clear(problem).append(
      el('span', { text: msg }),
      detail ? el('span', { class: 'hint', text: detail }) : null);
    problem.hidden = false;
  };

  let refresh = async () => {};

  const actions = {
    setEnabled: async (id, on) => {
      try {
        /* Turning a list on fetches it, which takes as long as a download
         * -- so the row is left saying what it said until the answer
         * arrives rather than flickering to a state that may not happen.
         */
        const got = await api('/api/blocklists/' + encodeURIComponent(id),
          { method: 'POST', body: { action: 'enable', enabled: on } });
        if (got.error) throw new Error(got.error.message || String(got.error));
        problem.hidden = true;
        refresh();
      } catch (err) {
        fail('That list couldn’t be changed.',
          String(err && err.message ? err.message : err));
      }
    },
    remove: async (id, name) => {
      /* Asked about, because a removed list takes its names with it and
       * the URL is gone from the panel -- somebody would have to find it
       * again. Not a rollback timer: this is reversible by pasting the
       * URL back, so a confirmation is the right weight. */
      if (!(await confirmRemove(ctx, name))) return;
      try {
        const got = await api('/api/blocklists/' + encodeURIComponent(id),
          { method: 'POST', body: { action: 'remove' } });
        if (got.error) throw new Error(got.error.message || String(got.error));
        problem.hidden = true;
        refresh();
      } catch (err) {
        fail('That list couldn’t be removed.',
          String(err && err.message ? err.message : err));
      }
    },
  };

  const refreshAll = async () => {
    try {
      const got = await api('/api/blocklists/refresh', { method: 'POST', body: {} });
      if (got.error) throw new Error(got.error.message || String(got.error));
      problem.hidden = true;
      refresh();
    } catch (err) {
      fail('The lists couldn’t be fetched.',
        String(err && err.message ? err.message : err));
    }
  };

  const addList = () => {
    ctx.drawer.open('Add a blocklist', (drawer) => {
      const dp = el('div', { class: 'err' });
      dp.hidden = true;
      const name = el('input', { type: 'text', placeholder: 'Ads and tracking' });
      const url = el('input', { type: 'text', placeholder: 'https://example.org/hosts' });

      drawer.append(dp,
        el('div', { class: 'fwfield' },
          el('label', { class: 'fwlabel', text: 'Name' }), name,
          el('p', { class: 'fwhint', text: 'What to call it on this page.' })),
        el('div', { class: 'fwfield' },
          el('label', { class: 'fwlabel', text: 'Address' }), url,
          el('p', { class: 'fwhint',
            text: 'A hosts file, or a list with one domain per line. panel '
              + 'fetches it now, and then once a day.' })),
        el('div', { class: 'fwactions' },
          ctx.button('Add and fetch', async () => {
            try {
              const got = await api('/api/blocklists', {
                method: 'POST',
                body: { name: name.value.trim(), url: url.value.trim() },
              });
              if (got.error) throw new Error(got.error.message || String(got.error));
              ctx.drawer.close();
              refresh();
            } catch (err) {
              clear(dp).append(el('span', {
                text: String(err && err.message ? err.message : err),
              }));
              dp.hidden = false;
            }
          }, { class: 'root', busy: 'Fetching\u2026' })),
        el('p', { class: 'fwhint',
          text: 'A new list is fetched straight away, so a bad address is '
            + 'reported here rather than discovered tomorrow.' }));
    });
  };

  const paint = (got) => {
    const lists = (got && got.lists) || [];
    const on = lists.filter((b) => b.enabled);
    const blocking = on.reduce((n, b) => n + (b.names || 0), 0);

    /* The summary counts names actually loaded, not names across every
     * configured list: a list that is off is contributing nothing, and
     * saying otherwise would overstate what the resolver is doing. */
    count.textContent = lists.length
      ? blocking.toLocaleString() + ' names from ' + on.length
        + (on.length === 1 ? ' list' : ' lists')
      : '';

    if (!lists.length) {
      clear(body).append(el('p', { class: 'lede',
        text: 'No blocklists. Adding one makes this resolver refuse the '
          + 'names on it for every device on the network.' }));
      return;
    }

    clear(body);
    for (const b of lists) body.append(renderList(ctx, b, actions));
  };

  return {
    card,
    problem,
    paint,
    setRefresh: (fn) => { refresh = fn; },
  };
}

/* confirmRemove asks in the drawer rather than with confirm().
 *
 * Dismissing it any other way -- the X, the scrim, Escape -- answers no,
 * because a dialog whose dismissal does nothing is one that eventually
 * gets dismissed into the destructive branch.
 */
function confirmRemove(ctx, name) {
  const { el } = ctx;
  return new Promise((resolve) => {
    let answered = false;
    ctx.drawer.open('Remove ' + name + '?', (body) => {
      body.append(
        el('p', { class: 'lede',
          text: 'The names on this list stop being blocked, and the panel '
            + 'forgets where it came from \u2014 you would need the address '
            + 'again to put it back.' }),
        el('div', { class: 'fwactions' },
          ctx.button('Remove it', () => {
            answered = true;
            ctx.drawer.close();
            resolve(true);
            /* Filled and red: this drawer exists only to ask, so the
             * destructive action IS the primary one -- and `root` would
             * make the button that destroys something look like the
             * button that saves one. */
          }, { class: 'danger fill' }),
          ctx.button('Keep it', () => ctx.drawer.close(), { class: 'quiet' })));
      return () => { if (!answered) resolve(false); };
    });
  });
}

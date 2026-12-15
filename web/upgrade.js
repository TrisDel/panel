import { at } from './peer.js';
/* Upgrading the panel from inside it.
 *
 * Lives on About because that is where "what version is this" already
 * is, and an upgrade is the answer to "and can it be a newer one".
 *
 * # THIS IS THE ONE CHANGE THAT CAN LEAVE NOTHING RUNNING
 *
 * Every other commit-confirm in this panel leaves it alive while the
 * change is provisional -- that is what makes a countdown work. An
 * upgrade replaces the panel, so if the new version does not start there
 * is nothing to notice and nothing to put the old one back.
 *
 * Which is why this drawer says what it says. The rollback is real, but
 * it is performed by the init script on the next boot, not by a timer
 * somebody can watch. Telling somebody "it will roll back" without saying
 * *when* would set them up to wait at a page that is never coming back.
 *
 * # THE PLAN IS THE INTERESTING PART
 *
 * Most releases change only the served files, and panel-api reads those
 * from disk per request -- so most upgrades interrupt nothing at all.
 * Saying so is worth more than a progress bar: somebody deciding whether
 * to upgrade now or tonight needs to know whether it costs anything.
 */

function field(el, label, control, hint) {
  return el('div', { class: 'fwfield' },
    el('label', { class: 'fwlabel', text: label }),
    control,
    hint ? el('p', { class: 'fwhint', text: hint }) : null);
}

/* What a plan costs, in words rather than a list of daemons.
 *
 * "panel-mod-dns-linux restarts" means nothing to somebody who has not
 * read the source. "The DNS module restarts briefly" does.
 */
/* What actually changes, said before what it costs.
 *
 * `Plan.Changed` names every file that differs, and its own comment in
 * internal/upgrade says it is there "for a person who wants to know rather
 * than be told". The page only ever asked whether that list was EMPTY and
 * then printed a paragraph about impact -- most of which is a list of
 * things that are NOT affected.
 *
 * And every real release lands in the `full` branch, because the version
 * string is linked into all ten binaries, so that paragraph was the whole
 * answer to "what would change" every single time. The drawer promises the
 * panel "tells you what would change"; this is the sentence that has to
 * keep the promise.
 */
function changedSummary(changed) {
  const bins = changed.filter((f) => f.startsWith('bin/'));
  const web = changed.some((f) => f === 'share/');
  const parts = [];
  if (bins.length) {
    parts.push(bins.length === 1
      ? '1 program'
      : bins.length + ' programs');
  }
  if (web) parts.push('the interface');
  if (!parts.length) return '';
  /* "1 program change" and "2 programs changes" both read as typos.
   * Singular only when there is ONE subject and that subject is itself
   * singular: one program, or the interface on its own. */
  const singular = parts.length === 1
    && (bins.length === 1 || (bins.length === 0 && web));
  return parts.join(' and ') + (singular ? ' changes. ' : ' change. ');
}

function describePlan(plan) {
  if (!plan) return 'The panel couldn’t work out what would change.';
  if (!plan.changed || !plan.changed.length) {
    return 'Nothing would change \u2014 this is the version already installed.';
  }
  const what = changedSummary(plan.changed);
  if (plan.full) {
    /* "Everything is briefly unavailable" was alarming and wrong.
     *
     * The master supervises the panel's own daemons and nothing else.
     * The firewall rules are in the kernel, dnsmasq is a separate
     * service, the tunnel is an interface -- none of them stops. What
     * stops is this page, for a second or two.
     *
     * Saying it accurately matters because every version bump lands
     * here: the version is linked into all ten binaries, so any release
     * with a new number changes all of them.
     */
    return what + 'The whole panel restarts. This page goes away for '
      + 'a second and comes back by itself. Routing, the firewall, DNS, '
      + 'DHCP and the tunnel aren’t affected, because they don’t run inside '
      + 'the panel.';
  }
  if (plan.web_only) {
    return 'Only the interface changed. Nothing restarts \u2014 reload the '
      + 'page afterwards and you have the new one.';
  }
  const names = (plan.restart || []).map((b) => b
    .replace(/^panel-mod-/, '')
    .replace(/-linux$/, '')
    .replace(/^panel-api$/, 'the web interface')
    .replace(/^panel-brokerd$/, 'the privileged helper')
    .replace(/^panel-installd$/, 'the installer'));
  if (!names.length) {
    return what + 'Nothing needs restarting.';
  }
  return what + 'These restart briefly: ' + names.join(', ')
    + '. Everything else keeps running.';
}

/* The message out of an error body, in the one place that knows the shapes.
 *
 * The core writes `{error: {code, message}}`; a module proxying a broker
 * failure writes `{error: "..."}` because that is what err.Error() gives it.
 * Both arrive here.
 *
 * Reading `j.error` alone and handing it to `new Error()` stringifies the
 * object, so the page showed **[object Object]** in red where the reason
 * belonged -- a panel that knew exactly what went wrong and said nothing.
 * Found in a screenshot on a real restore. `api()` in app.js had this right
 * and had a comment explaining it; the two `fetch` calls in this file were
 * written separately and got it wrong the same way twice.
 *
 * Exported and used by app.js's api() as well, so there is ONE reader of
 * this shape. app.js imports this file, so the dependency already runs this
 * way round.
 */
export function errorText(body, fallback) {
  const e = body && body.error;
  const detail = (body && body.detail)
    || (e && (typeof e === 'string' ? e : e.message));
  return detail || fallback;
}

/* Ask for a restart, then wait for the panel to answer again.
 *
 * The request that asks is served by the code about to be replaced, so it
 * answers before the restart happens -- the broker detaches the command and
 * returns. What follows is polling until something responds, which is the
 * only honest way to know it came back.
 *
 * AT MODULE SCOPE because two cards need it. It was a local of
 * `upgradeCard`, and the restore card called it by name from its own scope
 * -- a ReferenceError on press, so "Restart now" after a restore sent no
 * request and the page did nothing. Same for `refresh`, which the restore
 * card's "Keep it" and "Undo it now" also borrowed. All three were dead.
 *
 * The callbacks are the difference between the two callers: the upgrade
 * card repaints itself from the state it gets back, the restore card has
 * only a line of text to write. Passing them in is what lets one
 * implementation serve both rather than the polling being written twice.
 */
async function requestRestart({ restart, poll }, { onBack, onGiveUp }) {
  /* CHECKED BEFORE THE TRY, because the try cannot tell the two apart.
   *
   * The catch below exists for a dropped connection, which is the EXPECTED
   * outcome here -- the panel may restart before its answer gets out. A
   * bare catch swallows a programming error identically: calling a
   * transport that is not a function throws a TypeError, gets caught as
   * "expected", and the poll then throws the same way every two seconds
   * for ninety seconds. No request, no message, a button that does
   * nothing.
   *
   * That shipped. `maintView` built the restore card with `{ csrf }` and
   * no `api`, so `opts.api` was undefined and every press was silent. The
   * panel-api log for a press showed nothing at all.
   *
   * So the card now passes its OWN transport rather than a key from opts
   * that a caller has to remember -- and this refuses to start when handed
   * something it cannot call, instead of failing quietly ninety seconds
   * later.
   */
  if (typeof restart !== 'function' || typeof poll !== 'function') {
    onGiveUp('panel couldn’t ask for the restart, because this card has no way '
      + 'to reach the panel. Restart it from the console.');
    return;
  }
  try {
    await restart();
  } catch {
    /* A dropped connection here is expected rather than a failure: the
     * restart may have happened before the answer got out. */
  }
  const deadline = Date.now() + 90000;
  const tick = async () => {
    if (Date.now() > deadline) {
      onGiveUp();
      return;
    }
    try {
      const got = await poll();
      onBack(got);
      return;
    } catch {
      setTimeout(tick, 2000);
    }
  };
  setTimeout(tick, 3000);
}

/* Where the release waiting to be installed came from (1.174.0): the
 * download site, a panel this one shares accounts with, or nowhere said
 * (somebody's own upload). */
export function stagedFrom(up) {
  if (!up || !up.staged) return '';
  if (up.site && up.site.staged) return 'the download site';
  return (up.panels && up.panels.staged_from) || '';
}

export function upgradeCard(ctx, opts) {
  const { el, clear } = ctx;

  const body = el('div', { class: 'inner' });

  /* body.append filters, because the DOM's own does not.
   *
   * `element.append(null)` renders the word "null" on the page. This card
   * appends conditional children in six places -- `cond ? el(...) : null`
   * -- and has shipped that text to a user three times: 1.23.x in
   * openDrawer, 1.31.x on the System page, and again here, where removing
   * an ssh instruction at 1.30.1 left a bare `null,` behind as a
   * placeholder.
   *
   * el() filters and a raw element does not, which is a difference
   * nobody remembers at the call site. Fixing it once at the container
   * is worth more than remembering six times.
   */
  const nativeAppend = body.append.bind(body);
  body.append = (...kids) => nativeAppend(...kids.filter(Boolean));
  const card = el('div', { class: 'panelcard' },
    el('div', { class: 'head' },
      el('span', { text: 'Version' }),
      el('span', { class: 'spacer' })),
    body);

  /* VISIBLY WAITING, rather than visibly empty.
   *
   * `body` was built empty and filled by the first `refresh()`. Reading
   * /api/upgrade goes through the broker to the upgrade directory and takes
   * 420-580ms on a real machine, measured from its own log -- so the
   * Maintenance page opened with a card that was a titled empty box for
   * half a second and gave no sign it was doing anything. Reported as
   * "loads the version card slow and nothing showing its busy loading",
   * and the slowness is not the part worth fixing.
   *
   * `.skeleton` already existed in the stylesheet, with an animation and
   * four size variants, and NOTHING IN THE TREE USED IT -- sixteen lines of
   * CSS for exactly this problem, never wired to anything. The shapes here
   * are `name`, `headline` and `line` because that is what the card becomes:
   * a label, a version, and a sentence.
   *
   * paint() and the error path both clear(body) first, so this needs no
   * removing -- whichever answer arrives replaces it.
   */
  const skeleton = () => el('div', { class: 'skeleton' },
    el('div', { class: 'sk name' }),
    el('div', { class: 'sk headline' }),
    el('div', { class: 'sk line' }));
  body.append(skeleton());

  const fail = (msg) => {
    const p = el('div', { class: 'err' }, el('span', { text: String(msg) }));
    body.prepend ? body.prepend(p) : body.append(p);
  };

  const refresh = async () => {
    let got;
    try {
      got = await opts.api('/api/upgrade');
    } catch (err) {
      clear(body).append(el('p', { class: 'lede',
        text: 'The upgrade status couldn’t be read.' }));
      return;
    }
    paint(got);
  };

  const paint = (got) => {
    clear(body);

    if (got.unavailable) {
      body.append(el('p', { class: 'lede', text: got.unavailable }));
      return;
    }

    body.append(el('div', { class: 'setrow' },
      el('span', { class: 'setlabel', text: 'Running' }),
      el('span', { class: 'setval' }, el('code', { text: got.version || '\u2014' }))));

    /* Going back, at any time -- not only while a confirmation counts
     * down.
     *
     * Apply saves what it replaces and nothing ever removes it, so the
     * machine has been able to roll back all along and had no way to say
     * so. The page only offered it inside the window, which is the one
     * period when somebody is already watching; a version that has been
     * running for a week is when the question actually comes up.
     *
     * Drawn as a row rather than a card, and only when the pending block
     * below is not showing -- inside the window that block offers its own
     * "go back", and two different ways to go back on one page with
     * different meanings is worse than one.
     */
    /* The files on disk are not the version running, and no upgrade is
     * pending to explain it.
     *
     * This is the state a rollback leaves: binaries replaced, process
     * still the old one until it restarts. The `stale` handling below says
     * exactly this -- but only inside the pending block, so after a
     * rollback nothing said it at all. 1.60.0 told somebody to "restart the
     * panel afterwards" and gave them nothing to restart with, which is the
     * same fault as a message naming a cause and not an observation: the
     * page knew precisely what was needed and made the reader go and find
     * it.
     *
     * Drawn for any mismatch, not only after a rollback. A version
     * installed some other way -- by hand, by a package -- leaves the same
     * state and deserves the same button.
     */
    if (got.installed && got.installed !== got.version && !got.pending) {
      body.append(el('div', { class: 'setrow' },
        el('span', { class: 'setlabel', text: 'On disk' }),
        el('span', { class: 'setval' },
          el('code', { text: got.installed }),
          ctx.button('Restart to run ' + got.installed, async () => {
            clear(body).append(el('p', { class: 'lede',
              text: 'Restarting \u2014 this page comes back on its own.' }));
            await restartAndWait();
          }, { class: 'root', busy: 'Restarting\u2026' }))),
        el('p', { class: 'fwhint',
          text: 'The files on disk are version ' + got.installed
            + ', and the panel is still running ' + (got.version || 'another version')
            + '. Restarting runs what is on disk.' }));
    }

    if (got.previous && !got.pending) {
      /* After a rollback, the saved copy IS the version still running.
       *
       * Rolling back swaps: the files on disk become the old version and
       * what was running is saved as the one to come forward to. So
       * between a rollback and the restart that completes it, `previous`
       * equals the running version -- and the button would swap them back,
       * which UNDOES the rollback rather than performing one.
       *
       * Labelling that "Roll back to 1.65.1" while running 1.65.1 is wrong
       * in exactly the state where somebody is most likely to press it by
       * mistake: it reads as a no-op and does the opposite of what it
       * says. Seen on a real machine mid-rollback.
       */
      const undoing = isUndoingRollback(got);
      const pointless = rollbackWouldDoNothing(got);
      body.append(el('div', { class: 'setrow' },
        el('span', { class: 'setlabel',
          text: undoing ? 'Come forward to' : 'Previous' }),
        el('span', { class: 'setval' },
          el('code', { text: got.previous }),
          /* NO BUTTON when it would replace the files on disk with the
           * same version. The row still says what is saved, because that
           * is a fact worth reading; what it stops doing is offering an
           * operation that is not one. */
          pointless ? null : ctx.button(undoing
            ? 'Undo the rollback'
            : 'Roll back to ' + got.previous, async () => {
            try {
              const r = await opts.api('/api/upgrade/rollback',
                { method: 'POST', body: {} });
              if (!r.ok) throw new Error(r.problem || 'that couldn’t be done');
              refresh();
            } catch (err) {
              fail(String(err && err.message ? err.message : err));
            }
            /* A bordered button, not `quiet`.
             *
             * Quiet renders as bare text, and beside a <code> version
             * number it read as more text on the same line rather than as
             * something to press. Not `root` either: the primary action on
             * this card is updating, and two primary buttons on one card
             * is two things claiming to be the obvious one. */
          }, { busy: 'Rolling back\u2026' }))),
        /* Said plainly because it is the surprising half: the files change
         * immediately and the running process does not. The pending block
         * says the same thing for its own case. */
        /* No longer says "restart the panel afterwards" and leaves it
         * there: the row above appears the moment a rollback lands, with
         * the button on it. This says what the operation does, not what
         * the reader must go and do. */
        el('p', { class: 'fwhint',
          text: pointless
            ? 'This is the same version as the files on disk, so there’s '
              + 'nothing to roll back to. panel keeps it because it’s the only '
              + 'copy of those binaries.'
            : undoing
            ? 'A rollback is waiting for a restart. If you undo it, panel puts '
              + (got.version || 'this version') + ' back on disk, which '
              + 'leaves the machine where it started.'
            : 'Rolling back replaces the files on disk. panel keeps '
              + 'running this version until it restarts. Once the files have changed, a Restart '
              + 'button appears here. The version running now is then the one you can '
              + 'go forward to again.' }));
    }

    /* Whether the installed files are the ones running is said inside the
     * pending block below, not separately.
     *
     * Two boxes -- "not restarted yet" and "the next restart puts the old
     * one back" -- were each true and together read as a trap: restart to
     * run it, and restarting undoes it. It is not a trap; the first boot
     * after an upgrade is the expected one and does not revert. But
     * nothing said so, and two statements a reader has to reconcile is a
     * worse answer than one that tells them what to do.
     */
    const stale = got.installed && got.installed !== got.version;

    /* An upgrade waiting to be confirmed is the most important thing this
     * card can say, so it comes first and looks like a warning. Until it
     * is confirmed, the next boot undoes it. */
    if (got.pending) {
      /* The order matters and the card now states it.
       *
       * Confirming before restarting keeps a version nobody has run,
       * which is the opposite of what the confirmation is for -- and it
       * was the primary button. Restart first, look at it, then keep it.
       */
      body.append(
        el('div', { class: 'warn' },
          el('span', { text: stale
            ? 'Version ' + got.pending.version + ' is installed, '
              + got.version + ' is still running, and nothing is confirmed yet.'
            : 'Version ' + got.pending.version + ' is running but not confirmed.' }),
          el('span', { class: 'hint', text: stale
            ? 'Restart the panel to run it. That’s safe, because the first '
              + 'restart after an upgrade never undoes anything. Then come '
              + 'back and keep it. If you don’t, the restart after that '
              + 'puts ' + got.pending.from + ' back by itself.'
            : 'Keep it, or the next restart puts ' + got.pending.from
              + ' back. That’s on purpose. It’s how a version that doesn’t '
              + 'work undoes itself.' })),
        el('div', { class: 'fwactions' },
          /* Restarting is the primary action while the installed version
           * is not the running one -- there is nothing useful to decide
           * until it has actually run. */
          stale
            ? ctx.button('Restart to run ' + got.pending.version, async () => {
                clear(body).append(el('p', { class: 'lede',
                  text: 'Restarting \u2014 this page comes back on its own.' }));
                await restartAndWait();
              }, { class: 'root', busy: 'Restarting\u2026' })
            : null,
          ctx.button(stale ? 'Keep it anyway' : 'Keep this version', async () => {
            try {
              const r = await opts.api('/api/upgrade/confirm', { method: 'POST', body: {} });
              if (!r.ok) throw new Error(r.problem || 'that couldn’t be confirmed');
              refresh();
            } catch (err) {
              fail(String(err && err.message ? err.message : err));
            }
          }, { class: stale ? 'quiet' : 'root', busy: 'Keeping\u2026' }),
          ctx.button('Go back to ' + got.pending.from, async () => {
            try {
              const r = await opts.api('/api/upgrade/revert', { method: 'POST', body: {} });
              if (!r.ok) throw new Error(r.problem || 'that couldn’t be undone');
              refresh();
            } catch (err) {
              fail(String(err && err.message ? err.message : err));
            }
          }, { class: 'danger', busy: 'Going back\u2026' })),
        el('p', { class: 'fwhint',
          text: 'Going back replaces the files. Restart the panel afterwards '
            + 'to run the older version.' }));
      return;
    }

    /* A release uploaded and checked but not installed. Kept across a
     * reload so somebody who wandered off finds their work. */
    if (got.staged) {
      const plan = got.staged.plan || {};
      const nothingToDo = !plan.changed || !plan.changed.length;

      /* A release that changes nothing is not offered for installation.
       *
       * Installing it would write the same bytes, start a rollback timer
       * and ask somebody to confirm a change that did not happen -- which
       * is what it did, and the confirmation then returned the page to
       * offering the same release again.
       */
      // Passed on by a panel this one shares accounts with (1.120.0), or from the download site (1.174.0).
      const from = stagedFrom(got);
      const site = got.site && got.site.staged;
      body.append(
        el('div', { class: nothingToDo ? 'panelcard' : 'ok-note' },
          el('span', { text: nothingToDo
            ? 'Version ' + got.staged.version + ' is what is already installed.'
            : 'Version ' + got.staged.version + ' is ready to install'
              + (site ? ', from the download site. Its signature was checked.' : from ? ', from ' + from + ', which runs it.' : '.') }),
          el('span', { class: 'hint', text: describePlan(got.staged.plan) })),
        el('div', { class: 'fwactions' },
          nothingToDo ? null
            : ctx.button('Install ' + got.staged.version, () => apply(got.staged),
                { class: 'root', busy: 'Installing\u2026' }),
          ctx.button(nothingToDo ? 'Clear it' : 'Choose another file', async () => {
            try {
              await opts.api('/api/upgrade/discard', { method: 'POST', body: {} });
            } catch {
              /* Not worth stopping for: the next upload replaces it
               * anyway, and a failure to tidy up is not a failure to
               * upgrade. */
            }
            if (nothingToDo) refresh();
            else openUpload();
          }, { class: 'quiet' })));
      siteRows(got);
      return;
    }

    /* A button, not a paragraph.
     *
     * This said "Upgrading replaces the panel's own files. The settings,
     * the accounts and everything the panel configured are left alone."
     * and then offered "Upload a release" -- an explanation of a thing
     * before saying what the thing is, and a verb nobody came here for.
     * Somebody on this page wants to know whether there is a newer
     * version; "Upload a release" is the mechanism, not the intent.
     *
     * So: "Update" as the action, and the reassurance moved to where it
     * is needed -- inside the drawer, beside the file, at the moment
     * somebody is about to do it.
     */
    /* A newer version on a panel this one shares accounts with, not
     * fetched (1.120.0): turned down here, not reached, or about to be. */
    const offer = got.panels && got.panels.offer;
    if (offer) {
      const fetchIt = ctx.button('Get ' + offer.version + ' from ' + offer.from, async () => {
        try {
          const r = await opts.api('/api/upgrade/from-panel', { method: 'POST', body: { fingerprint: offer.fingerprint } });
          if (!r || r.ok === false) throw new Error((r && r.problem) || 'it couldn’t be fetched');
          refresh();
        } catch (err) {
          await refresh();
          fail(String(err && err.message ? err.message : err));
        }
      }, { class: 'root', busy: 'Fetching\u2026' });
      body.append(el('div', { class: offer.problem ? 'warn' : 'ok-note' },
        el('span', { text: 'Version ' + offer.version + ' runs on ' + offer.from + '.' }),
        el('span', { class: 'hint', text: offer.problem
          ? 'It couldn’t be fetched: ' + offer.problem + '.'
          : offer.declined
            ? 'You cleared it here, so panel won’t fetch it by itself. You can still fetch it.'
            : 'This panel fetches it in a minute or two, and tells you here when it’s ready to install.' })),
      el('div', { class: 'fwactions' }, fetchIt));
    }
    body.append(
      el('div', { class: 'fwactions' },
        ctx.button(offer ? 'Upload a release instead' : 'Update the panel', () => openUpload(),
          { class: offer ? 'quiet' : 'root' })),
      el('p', { class: 'fwhint',
        text: 'Your settings, accounts and everything the panel has '
          + 'configured are left alone.' }));
    siteRows(got);
  };

  /* The download site (1.174.0, decisions 319-322): looking once a day,
   * a switch for it, when it last looked and what it found, and Check now.
   * A version found is fetched and offered above; installing stays yours. */
  const siteRows = (got) => {
    const site = got.site;
    if (!site) return;
    if (site.unavailable) {
      body.append(el('div', { class: 'setrow' },
        el('span', { class: 'setlabel', text: 'New versions' }),
        el('span', { class: 'setval dim', text: 'Not looked for: ' + site.unavailable + '.' })));
      return;
    }
    const daily = el('input', { type: 'checkbox', 'aria-label': 'Look for new versions each day' });
    daily.checked = !!site.on;
    daily.onchange = async () => {
      daily.disabled = true;
      try {
        const r = await opts.api('/api/upgrade/site', { method: 'POST', body: { on: daily.checked } });
        if (!r || r.ok === false) throw new Error((r && r.problem) || 'that couldn’t be changed');
        refresh();
      } catch (err) {
        daily.checked = !daily.checked;
        daily.disabled = false;
        fail(String(err && err.message ? err.message : err));
      }
    };
    body.append(el('div', { class: 'setrow' },
      el('span', { class: 'setlabel', text: 'Each day' }),
      el('label', { class: 'setval check' }, daily,
        el('span', { text: site.on
          ? 'Looks for a new version on the download site, and fetches it to offer here'
          : 'Off. panel only checks the download site when you press Check now' }))));
    const when = site.checked_at ? ctx.fmt.dateTime(site.checked_at) : '';
    const said = !when ? 'Not yet'
      : site.problem ? when + ': ' + site.problem
        : when + ': ' + (site.latest ? 'the newest is ' + site.latest : 'looked');
    body.append(el('div', { class: 'setrow' },
      el('span', { class: 'setlabel', text: 'Last looked' }),
      el('span', { class: 'setval' + (site.problem ? ' bad' : ''), text: said })),
    el('div', { class: 'fwactions' },
      ctx.button('Check now', async () => {
        try {
          const r = await opts.api('/api/upgrade/check', { method: 'POST', body: {} });
          // What was found, said once beside the button; a problem as one.
          checked = r && r.up_to_date ? 'This is the newest version.' : '';
          await refresh();
          if (!r || r.ok === false) fail((r && r.problem) || 'the download site couldn’t be looked at');
        } catch (err) {
          await refresh();
          fail(String(err && err.message ? err.message : err));
        }
      }, { class: 'quiet', busy: 'Looking\u2026' }),
      checked ? el('span', { class: 'dim', text: checked }) : null));
    checked = '';
  };
  let checked = '';

  /* Installing restarts the panel, because installing without restarting
   * leaves a machine running one version and serving another -- and the
   * only way out of that was a terminal.
   *
   * Every other change in this panel takes effect when applied and then
   * asks to be kept. This is the same shape at last: install, it comes
   * back running the new version, keep it or it undoes itself.
   */
  const apply = async (staged) => {
    try {
      const r = await opts.api('/api/upgrade/apply', {
        method: 'POST',
        // The version is sent so the broker can refuse if something else
        // was staged in the meantime -- two people upgrading at once, or
        // a page left open across a second upload.
        body: { version: staged.version },
      });
      if (!r.ok) throw new Error(r.problem || 'that couldn’t be installed');

      clear(body).append(
        el('p', { class: 'lede',
          text: 'Version ' + staged.version + ' is installed. Restarting the '
            + 'panel now. This page goes away for a few seconds and '
            + 'comes back by itself.' }),
        el('p', { class: 'dim',
          text: 'Routing, the firewall, DNS, DHCP and the tunnel keep '
            + 'running. They aren’t part of the panel.' }));

      await restartAndWait();
    } catch (err) {
      /* Read again before saying so (1.109.1): an install the page lost
       * sight of may have gone through, and the card still offering
       * "Install" for a release no longer staged had the second press
       * answer "there is no staged release to install". */
      await refresh();
      fail(String(err && err.message ? err.message : err));
    }
  };

  /* See requestRestart above; this card reports through fail() and paint(). */
  const restartAndWait = () => requestRestart({
    restart: () => opts.api('/api/upgrade/restart', { method: 'POST', body: {} }),
    poll: () => opts.api('/api/upgrade'),
  }, {
    onBack: (got) => paint(got),
    onGiveUp: (why) => fail(why || 'The panel hasn’t come back. It might need a '
      + 'restart on the machine, or the new version might not start. If so, the next '
      + 'restart puts the old version back by itself.'),
  });

  /* The upload drawer.
   *
   * A file picker and a drop zone, the same shape the VPN import uses --
   * a release arrives as a file, and asking somebody to paste 47MB would
   * be absurd.
   */
  const openUpload = () => {
    ctx.drawer.open('Upload a release', (drawer) => {
      const problem = el('div', { class: 'err' });
      problem.hidden = true;
      const say = (msg) => {
        clear(problem).append(el('span', { text: String(msg) }));
        problem.hidden = false;
      };

      const picker = el('input', { type: 'file', accept: '.gz,.tgz,application/gzip' });
      picker.className = 'visually-hidden';
      const chosen = el('span', { class: 'dim', text: 'No file chosen' });

      /* The bar, and the numbers beside it.
       *
       * A 47MB release over wifi takes long enough that a page showing
       * nothing looks broken -- and somebody reloads it half way, which
       * is the failure this is really preventing.
       *
       * The rate is measured over the whole upload rather than between
       * the last two events: progress fires many times a second, and a
       * rate computed from two adjacent ones swings wildly enough to be
       * unreadable. An average that settles is more use than an
       * instantaneous figure that flickers.
       */
      const bar = el('div', { class: 'upfill' });
      const track = el('div', { class: 'uptrack' }, bar);
      const sent = el('span', { class: 'upsent' });
      const speed = el('span', { class: 'upspeed' });
      const meter = el('div', { class: 'upmeter' },
        track,
        el('div', { class: 'uprow' }, sent, el('span', { class: 'spacer' }), speed));
      meter.hidden = true;

      const send = async (file) => {
        if (!file) return;
        chosen.textContent = file.name;
        meter.hidden = false;
        problem.hidden = true;
        const started = Date.now();

        const onProgress = (loaded, total, done) => {
          if (done) {
            /* The bytes are gone; the broker is unpacking and checking
             * 44 checksums now. That has no progress to report, so the
             * bar goes indeterminate rather than sitting at 100% looking
             * stuck. */
            bar.style.setProperty('width', '100%');
            track.classList.add('checking');
            sent.textContent = 'Checking the release\u2026';
            speed.textContent = '';
            return;
          }
          const pct = total ? Math.min(100, (loaded / total) * 100) : 0;
          bar.style.setProperty('width', pct + '%');
          sent.textContent = total
            ? ctx.fmt.bytes(loaded) + ' of ' + ctx.fmt.bytes(total)
            : ctx.fmt.bytes(loaded) + ' sent';
          const secs = (Date.now() - started) / 1000;
          speed.textContent = secs > 0.5 ? ctx.fmt.rate(loaded / secs) : '';
        };

        try {
          const got = await opts.upload(file, onProgress);
          if (!got.ok) {
            throw new Error(got.problem || 'that release was refused');
          }
          ctx.drawer.close();
          refresh();
        } catch (err) {
          meter.hidden = true;
          track.classList.remove('checking');
          bar.style.setProperty('width', '0%');
          say(err && err.message ? err.message : err);
        }
      };

      picker.addEventListener('change', () => send(picker.files && picker.files[0]));

      const drop = el('div', { class: 'dropzone' },
        el('div', { class: 'droptitle', text: 'Drop a release here' }),
        el('div', { class: 'fwactions' },
          ctx.button('Choose a file', () => picker.click(), { class: 'quiet' }),
          chosen),
        picker);
      /* Both, or the drop never fires and the browser navigates away to
       * display the file -- which loses the page. */
      drop.addEventListener('dragover', (e) => {
        e.preventDefault();
        drop.classList.add('over');
      });
      drop.addEventListener('dragleave', () => drop.classList.remove('over'));
      drop.addEventListener('drop', (e) => {
        e.preventDefault();
        drop.classList.remove('over');
        send(e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files[0]);
      });

      drawer.append(problem,
        /* What this drawer does, rather than what the feature does.
         *
         * It said the panel "tells you what would change, and waits for
         * you" -- and then closed the moment the upload succeeded. The
         * answer appears in the Version card behind it, which is true and
         * is not what the sentence describes. Reported as the text being
         * incorrect, and it was: the thing making the promise vanished
         * before the promise was kept. */
        el('p', { class: 'lede',
          text: 'Drop the release tarball here. The panel checks it against '
            + 'the checksums it carries. When it has, this closes and the '
            + 'Version card says what installing it would change.' }),
        drop,
        meter,
        el('p', { class: 'fwhint',
          text: 'Nothing is installed by uploading. Nothing happens until '
            + 'you press Install.' }));
    });
  };

  refresh();
  return card;
}

/* backupCard -- download an encrypted copy of this appliance's settings.
 *
 * Its own card rather than a row on the Version one: a backup is not a
 * version, and the only thing they share is the page.
 *
 * The download is a POST with a passphrase in the body, so it cannot be a
 * plain link. Fetched, turned into a blob and handed to a temporary anchor
 * -- which is the only way a browser saves the result of a POST.
 */
/* isUndoingRollback -- would the rollback button undo one rather than do one?
 *
 * True between a rollback and the restart that completes it: the files on
 * disk are the older version, the process is still the newer one, and the
 * saved copy is that newer one. Pressing the button swaps them back.
 *
 * Exported and pure so it can be asserted. The three fields are easy to
 * reason about wrongly -- "previous equals running" looks like a no-op
 * state rather than the middle of an operation -- and the label it decides
 * is the difference between a button that says what it does and one that
 * says the opposite.
 */
/* Whether a rollback would land on the version already on disk.
 *
 * `Revert` restores the saved copy over the live binaries and removes the
 * marker -- and deliberately LEAVES the saved copy, because it is still the
 * only copy of those binaries. So after undoing an unconfirmed upgrade,
 * `previous` and `installed` are the same version, and the card went on
 * offering "Roll back to 1.72.5" with 1.72.5 already on disk.
 *
 * Seen on a real machine: an upgrade to 1.72.6 was undone from the pending
 * band (`POST /api/upgrade/revert 200`), which left running 1.72.6, on disk
 * 1.72.5 and previous 1.72.5. `isUndoingRollback` did not catch it because
 * that compares `previous` to the RUNNING version, and this is a different
 * state with the same symptom -- a button whose label describes no
 * operation.
 */
export function rollbackWouldDoNothing(state) {
  if (!state || !state.previous || !state.installed) return false;
  return state.previous === state.installed;
}

export function isUndoingRollback(state) {
  if (!state) return false;
  return Boolean(state.installed)
    && state.installed !== state.version
    && state.previous === state.version;
}

export function backupCard(ctx, opts) {
  const { el, clear } = ctx;
  const body = el('div', { class: 'inner' });
  const card = el('div', { class: 'panelcard' },
    el('div', { class: 'head' },
      el('span', { text: 'Backup' }),
      el('span', { class: 'spacer' })),
    body);

  const note = el('p', { class: 'fwhint' });
  /* A form, built with the form idiom.
   *
   * The first version put the input and the button inside a `setrow` --
   * which is the LABEL-AND-VALUE display idiom used for "Running 1.64.0",
   * not a form. A text field crammed into a `setval` beside a primary
   * button looked exactly like what it was: a control wedged into a
   * layout meant for reading. `.form-col`/`.field` is what the rest of
   * this panel uses and it already knows how to stack a label over an
   * input and give it the full width.
   */
  const pass = el('input', { type: 'password',
    autocomplete: 'new-password', placeholder: 'A passphrase you won’t lose' });

  const say = (text, bad) => {
    note.textContent = text;
    note.className = bad ? 'fwhint err-text' : 'fwhint';
  };

  /* The weakness is SHOWN, not refused.
   *
   * The floor is four characters, lowered from twelve at the operator's
   * request. The arithmetic behind twelve has not changed -- four
   * characters is a few million combinations, and 600,000 PBKDF2 rounds
   * makes each guess expensive rather than impossible, so a file in
   * somebody else's hands falls in hours to days.
   *
   * But that only matters if the file leaves a trusted place, and the
   * panel does not know whether it will. The person downloading it does.
   * So this says what is at stake, as they type, and gets out of the way:
   * a refusal teaches people to pick the shortest thing that passes, and
   * a warning they can act on is worth more than a rule they resent.
   */
  const weak = el('p', { class: 'fwhint' });
  weak.hidden = true;
  pass.addEventListener('input', () => {
    const n = pass.value.length;
    if (n === 0 || n >= 12) {
      weak.hidden = true;
      return;
    }
    weak.textContent = 'That’s short enough to guess if the file ever ends up '
      + 'somewhere it shouldn’t. It’s fine if the backup stays on this '
      + 'machine or your own. Choose a longer one if it goes to cloud storage, '
      + 'email, or a drive that could get lost.';
    weak.className = 'fwhint warn-text';
    weak.hidden = false;
  });

  const download = ctx.button('Download a backup', async () => {
    if (!pass.value || pass.value.length < 4) {
      say('The passphrase must be at least 4 characters. There is no way '
        + 'to open the backup without it.', true);
      return;
    }
    say('');
    try {
      const res = await fetch(at('/api/backup', 'POST'), {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          'X-CSRF-Token': opts.csrf ? opts.csrf() : '',
        },
        body: JSON.stringify({ passphrase: pass.value }),
      });
      if (!res.ok) {
        let problem = 'the backup couldn’t be made';
        try {
          const j = await res.json();
          problem = errorText(j, problem);
        } catch { /* not JSON; the generic message stands */ }
        say(problem, true);
        return;
      }
      /* What could not be read travels in a header, because the body is
       * the archive and must be exactly the archive. Shown, because a
       * backup missing the VPN configuration looks identical to a backup
       * of a machine that has none. */
      const missing = res.headers.get('X-Panel-Backup-Missing');
      const name = (res.headers.get('Content-Disposition') || '')
        .replace(/.*filename="?([^"]+)"?.*/, '$1') || 'panel.panelbackup';

      const blob = await res.blob();
      const url = URL.createObjectURL(blob);
      const a = el('a', { href: url, download: name });
      document.body.appendChild(a);
      a.click();
      a.remove();
      /* Released rather than left to the garbage collector: the blob is
       * the appliance's secrets, and holding it in the tab for the rest
       * of the session is a copy nobody asked for. */
      URL.revokeObjectURL(url);

      say(missing
        ? 'Saved as ' + name + '. Some parts couldn’t be read: ' + missing
        : 'Saved as ' + name + '. Keep it somewhere safe, with the '
          + 'passphrase — the backup can’t be opened without it.',
        Boolean(missing));
      pass.value = '';
    } catch (err) {
      say(String(err && err.message ? err.message : err), true);
    }
  }, { class: 'root', busy: 'Making the backup\u2026' });

  clear(body).append(
    el('p', { class: 'lede',
      text: 'An encrypted copy of this appliance\u2019s settings: the '
        + 'firewall rules, the DHCP and DNS configuration, the VPN, and '
        + 'the accounts.' }),
    /* Said before the field, not after the download. What is in the file
     * is the argument for choosing a real passphrase, and an argument
     * made afterwards is a warning nobody acts on. */
    el('p', { class: 'fwhint',
      text: 'It contains this appliance\u2019s VPN private key and the '
        + 'second-factor seeds of every account, so it is always '
        + 'encrypted. If you lose the passphrase the backup is gone — '
        + 'there is no way in without it.' }),
    el('div', { class: 'form-col' },
      el('div', { class: 'field' },
        el('label', { class: 'lbl', text: 'passphrase' }),
        pass),
      weak,
      note),
    /* The action on its own line under the field, not beside it. A
     * primary button sharing a row with the input it acts on makes the
     * row read as one control and the button as part of the field. */
    el('div', { class: 'fwactions' }, download));

  return card;
}

/* restoreCard -- put a backup back onto this appliance.
 *
 * Three steps, and the order is the point: choose a file and be told what
 * it is, give the passphrase and be told what would change, then decide.
 * Nothing moves until the last one.
 *
 * The header is read WITHOUT the passphrase, so somebody can see they have
 * the right file before going to find the passphrase for it -- and somebody
 * who mistyped can see the file is still the one they meant.
 */
export function restoreCard(ctx, opts) {
  const { el, clear } = ctx;
  const body = el('div', { class: 'inner' });
  const card = el('div', { class: 'panelcard' },
    el('div', { class: 'head' },
      el('span', { text: 'Restore' }),
      el('span', { class: 'spacer' })),
    body);

  let archive = null;      // base64 of the chosen file
  let preview = null;      // what the last preview said
  let chosenIface = '';
  let chosenWan = ''; // the internet's port, when the backup's isn't here (1.203.0)

  const post = async (path, payload) => {
    const res = await fetch(at(path, 'POST'), {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        'X-CSRF-Token': opts.csrf ? opts.csrf() : '',
      },
      body: JSON.stringify(payload),
    });
    const j = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(errorText(j, 'that couldn’t be done'));
    return j;
  };

  const file = el('input', { type: 'file', accept: '.panelbackup' });
  const pass = el('input', { type: 'password', autocomplete: 'off',
    placeholder: 'The passphrase this backup was made with' });
  const note = el('p', { class: 'fwhint' });
  const report = el('div');

  const say = (text, kind) => {
    note.textContent = text || '';
    note.className = kind ? 'fwhint ' + kind : 'fwhint';
  };

  /* WHICH FILE THIS IS, in one sentence, derived rather than written twice.
   *
   * Said when the file is chosen, said again when the passphrase is wrong,
   * and -- as of 1.71.1 -- said again once the preview succeeds. It used to
   * be cleared at that point by `say('')`, which blanked the one statement
   * of where the archive came from at the exact moment it matters most: the
   * Restore button appears directly under the differences, so somebody
   * decided whether to apply a backup with nothing on screen naming the
   * machine it was taken from.
   *
   * That is the reason 1.68.0 reports the header before asking for a
   * passphrase at all -- somebody needs to know they have the RIGHT FILE --
   * and clearing it at the decision undid exactly that.
   */
  const headerLine = (got) => 'A backup of ' + (got.from || 'an unknown machine')
    + ', panel ' + (got.panel || 'unknown')
    + (got.taken_at ? ', taken ' + (ctx.fmt && ctx.fmt.dateTime ? ctx.fmt.dateTime(got.taken_at)
      : new Date(got.taken_at).toLocaleString()) : '')
    + '.';

  /* FROM A NAS (1.183.0, decision 369): the backups a paired NAS keeps for
   * this panel, each one a button that brings it back and reads it exactly
   * as a chosen file is read. The passphrase is still asked for: it is the
   * one chosen when the NAS was asked, and nothing restores without it. */
  const fromNAS = el('div', { class: 'nasbackups' });
  // The shell's own formats (maintNowView passes them, as of 1.183.0).
  const nasDate = (t) => ctx.fmt.dateTime(t);
  const nasSize = (n) => ctx.fmt.bytes(n);
  const loadNAS = async () => {
    let got = null;
    try {
      const r = await fetch(at('/api/backup/nas'));
      got = r.ok ? await r.json() : null;
    } catch { got = null; }
    clear(fromNAS);
    if (!got) return;
    const list = got.backups || [];
    const problems = got.problems || [];
    if (!list.length && !problems.length) return;
    fromNAS.append(el('h3', { class: 'section', text: 'From a NAS' }));
    for (const b of list) {
      const pick = ctx.button('Use this one', async () => {
        archive = null;
        preview = null;
        clear(report);
        file.value = '';
        try {
          const got2 = await post('/api/backup/nas/fetch', { request: b.request, name: b.name });
          archive = got2.archive;
          const head = await post('/api/backup/preview', { archive });
          say('From ' + b.nas + '. ' + headerLine(head));
        } catch (err) {
          archive = null;
          say(String(err && err.message ? err.message : err), 'err-text');
        }
      }, { busy: 'Fetching\u2026' });
      pick.setAttribute('aria-label', 'Use the backup of ' + nasDate(b.at) + ' kept on ' + b.nas);
      fromNAS.append(el('div', { class: 'setrow' },
        el('span', { class: 'setlabel', text: nasDate(b.at) }),
        el('span', { class: 'setval', text: b.nas + ', ' + nasSize(b.size) }),
        pick));
    }
    for (const p of problems) fromNAS.append(el('p', { class: 'fwhint err-text', text: p }));
  };

  file.addEventListener('change', async () => {
    archive = null;
    preview = null;
    clear(report);
    const f = file.files && file.files[0];
    if (!f) return;
    try {
      const buf = new Uint8Array(await f.arrayBuffer());
      let s = '';
      for (let i = 0; i < buf.length; i++) s += String.fromCharCode(buf[i]);
      archive = btoa(s);
      /* Asked without the passphrase on purpose: this call exists to say
       * what the file IS, so the answer arrives before anybody is asked
       * for anything. */
      const got = await post('/api/backup/preview', { archive });
      say(headerLine(got));
    } catch (err) {
      archive = null;
      say(String(err && err.message ? err.message : err), 'err-text');
    }
  });

  /* The differences, drawn as a list rather than a paragraph.
   *
   * Every one of these is something somebody has to read and decide about
   * -- accounts that would be replaced, accounts that would stop existing,
   * an interface that is not here. Running them together as prose is how a
   * warning becomes wallpaper. */
  const drawReport = () => {
    clear(report);
    if (!preview) return;
    const diffs = preview.differences || [];
    if (!diffs.length) {
      report.append(el('p', { class: 'fwhint',
        text: 'Nothing about this machine would change except the settings '
          + 'themselves.' }));
    }
    for (const d of diffs) {
      report.append(el('div', { class: 'setrow' },
        el('span', { class: 'setlabel', text: d.what }),
        el('span', { class: 'setval', text: d.detail })));
      if (!d.needs_choice || !(d.options || []).length) continue;
      /* Two questions since 1.203.0: the LAN, and the internet's port.
       * "auto" is the internet's: whichever port has the internet. */
      const wan = d.kind === 'wan';
      const sel = el('select', { 'data-kind': d.kind });
      sel.append(el('option', { value: '', text: wan ? 'Choose the internet port\u2026' : 'Choose an interface\u2026' }));
      for (const o of d.options) sel.append(el('option', { value: o, text: o === 'auto' ? 'Whichever one has the internet' : o }));
      sel.addEventListener('change', () => { if (wan) chosenWan = sel.value; else chosenIface = sel.value; });
      report.append(el('div', { class: 'form-col' },
        el('div', { class: 'field' },
          el('label', { class: 'lbl', text: wan ? 'the internet port on this machine' : 'the LAN interface on this machine' }),
          sel)));
    }
    report.append(el('div', { class: 'fwactions' }, apply));
  };

  const look = ctx.button('Look inside', async () => {
    if (!archive) { say('Choose a backup file first.', 'err-text'); return; }
    if (!pass.value) { say('The passphrase is needed to read it.', 'err-text'); return; }
    try {
      const got = await post('/api/backup/preview',
        { archive, passphrase: pass.value });
      if (!got.ok) {
        say(got.problem || 'that backup couldn’t be opened', 'err-text');
        preview = null;
        clear(report);
        return;
      }
      preview = got;
      chosenIface = '';
      chosenWan = '';
      /* Not say('') -- see headerLine above. Restating it also clears the
       * err-text class from whatever failed before this attempt. */
      say(headerLine(got));
      drawReport();
    } catch (err) {
      say(String(err && err.message ? err.message : err), 'err-text');
    }
  }, { busy: 'Reading\u2026' });

  const apply = ctx.button('Restore this backup', async () => {
    if (!preview) return;
    /* An unanswered question stops it here rather than at the broker. The
     * broker would accept it and leave the LAN interface as the backup's,
     * which is the 1.55.9 gap arriving deliberately. */
    const asks = (kind) => (preview.differences || []).some((d) => d.needs_choice && (d.kind === 'wan') === (kind === 'wan'));
    if (asks('lan') && !chosenIface) {
      say('Choose which interface is the LAN on this machine first.', 'err-text');
      return;
    }
    if (asks('wan') && !chosenWan) {
      say('Choose which port is the internet\u2019s on this machine first.', 'err-text');
      return;
    }
    if (chosenWan && chosenWan === chosenIface) {
      say('The LAN and the internet need a port each.', 'err-text');
      return;
    }
    try {
      const got = await post('/api/backup/restore',
        { archive, passphrase: pass.value, lan_iface: chosenIface, wan_iface: chosenWan });
      clear(report);
      drawWaiting({ wrote: got.wrote, restarted: false, modules: null });
    } catch (err) {
      say(String(err && err.message ? err.message : err), 'err-text');
    }
  }, { class: 'root', busy: 'Restoring\u2026' });

  /* A restore waiting to be kept: right after it is applied, and on any
   * later visit (1.146.0). Until then the waiting step existed only in the
   * page that applied it -- a reload, or another browser, showed the plain
   * form with nothing to keep, and only `panelctl restore status` knew.
   * The operator's rule (decision 224): an unconfirmed restore waits for
   * somebody to keep it. */
  function drawWaiting(info) {
    const mods = el('div');
    say('');
    clear(body).append(
      el('p', { class: 'lede', text: info.restarted
        ? 'A restore' + (info.from ? ' from ' + info.from : '') + ' is running and waiting to be kept.'
        : 'The settings have been restored and are on disk.' }),
      /* The two things that are true and surprising, said together:
       * nothing is running from them yet, and doing nothing undoes it.
       * Either one alone reads as reassurance. */
      /* "it goes back by itself" was not true. Nothing reads the
       * deadline; the only thing that undoes an unconfirmed restore is
       * the panel starting a SECOND time after it. A restore left alone
       * stays applied, and a machine was found an hour past its deadline
       * with the restore still pending. The promise is now the one the
       * software keeps. */
      el('p', { class: 'fwhint',
        text: info.restarted
          ? 'Check that leases are still going out, the VPN peers are back and '
            + 'the modules work, then keep it — if you don’t, the next restart '
            + 'puts it back.'
          : 'The panel is still running the old settings until it '
            + 'restarts. Restart, check that leases are still going out and '
            + 'the VPN peers are back, then keep it — if you don’t, the '
            + 'next restart after that one puts it back.' }),
      el('p', { class: 'fwhint',
        text: 'Replaced: ' + ((info.wrote || []).join(', ') || 'nothing') }),
      mods,
      /* What the restart said lands here: `say` writes to the note, which
       * was left in the form this step replaced, so "the panel restarted"
       * was written to nothing on the page. */
      note,
      el('div', { class: 'fwactions' },
        /* These three borrowed `restartAndWait` and `refresh` from
         * `upgradeCard`'s scope, where they are declared and where this
         * block was written. Out here every press was a ReferenceError
         * into an async handler: no request, no message, nothing. The
         * card at its most consequential moment had three dead buttons.
         * See the ui-smoke check that drives this card to this step. */
        info.restarted ? null : ctx.button('Restart now', async () => {
          /* Its OWN transport, not `opts.api`. The card already has
           * `post`, which every other request on it uses and which needs
           * nothing from the caller but the CSRF token it is already
           * given. Reaching for a key the caller had to remember to pass
           * is what made this button silent. */
          await requestRestart({
            restart: () => post('/api/upgrade/restart', {}),
            poll: () => fetch(at('/api/upgrade')).then((r) => {
              if (!r.ok) throw new Error('not back yet');
              return r.json();
            }),
          }, {
            onBack: () => {
              done('The panel restarted and is running the '
                + 'restored settings. Check that leases are still going out '
                + 'and the VPN peers are back, then keep it.');
              watchModules(mods);
            },
            onGiveUp: (why) => done(why || 'The panel hasn’t come back. It '
              + 'may need a restart on the machine — the restore is still '
              + 'waiting, and `panelctl restore status` will say so.',
            'err-text'),
          });
        }, { class: 'root', busy: 'Restarting\u2026' }),
        ctx.button('Keep it', async () => {
          await post('/api/backup/restore/confirm', {});
          drawForm('The restore has been kept. These are the settings this '
            + 'appliance runs now.');
          showModules(report, lastModules);
        }, { busy: 'Keeping\u2026' }),
        ctx.button('Undo it now', async () => {
          await post('/api/backup/restore/undo', {});
          drawForm('The restore was undone. The settings that were here '
            + 'before it are back.');
          watchModules(report);
        }, { busy: 'Undoing\u2026' })));
    if (info.modules) {
      showModules(mods, info.modules);
      watchModules(mods);
    }
  }

  /* Which modules the restore switches, and where that is (1.146.0,
   * decision 225). The panel switches them after the restart -- installing
   * what one lacks, which takes minutes -- and back after an undo. */
  let lastModules = null;
  function showModules(into, m) {
    lastModules = m;
    clear(into);
    if (!m || !m.state) return;
    const list = (xs) => (xs || []).join(', ');
    const on = list(m.on);
    const off = list(m.off);
    if (!on && !off && !Object.keys(m.problems || {}).length) return;
    const what = [on && 'on: ' + on, off && 'off: ' + off].filter(Boolean).join('; ');
    const line = {
      apply: 'panel switches the modules after the restart: ' + what + '.',
      applying: 'Switching modules: ' + what + '. panel is installing the packages a module needs. '
        + 'The Modules page shows the steps.',
      applied: 'Modules switched as the backup has them — ' + what + '.',
      undo: 'Switching the modules back as they were — ' + what + '.',
      undone: 'The modules are back as they were — ' + what + '.',
    }[m.state];
    if (line && what) into.append(el('p', { class: 'fwhint', text: line }));
    for (const [name, why] of Object.entries(m.problems || {})) {
      into.append(el('div', { class: 'setrow' },
        el('span', { class: 'setlabel', text: name }),
        el('span', { class: 'setval', text: why })));
    }
  }

  /* Asks again while the switching goes on, and stops when it is done or
   * the card has gone from the page. */
  async function watchModules(into) {
    for (let i = 0; i < 360; i++) {
      let got = null;
      try { got = await (await fetch(at('/api/backup/restore'))).json(); } catch { got = null; }
      if (!card.isConnected) return;
      if (got) showModules(into, got.modules || null);
      const st = got && got.modules && got.modules.state;
      if (st !== 'apply' && st !== 'applying' && st !== 'undo') return;
      await new Promise((r) => setTimeout(r, 5000));
    }
  }

  /* The card's resting state, as a function rather than written once.
   *
   * Keeping or undoing a restore has to put the card BACK -- that is what
   * `refresh()` was reaching for, except `refresh()` repaints the upgrade
   * card and lives in its scope. Building the form here means the two
   * paths that end a restore can return to it, with a line saying which
   * of them happened. */
  function drawForm(outcome, kind) {
    archive = null;
    preview = null;
    chosenIface = '';
    chosenWan = '';
    clear(report);
    say(outcome || '', kind);
    clear(body).append(
      el('p', { class: 'lede',
        text: 'Put a backup back onto this appliance. Nothing changes until '
          + 'you have seen what it would do.' }),
      el('div', { class: 'form-col' },
        el('div', { class: 'field' },
          el('label', { class: 'lbl', text: 'backup file' }),
          file)),
      /* Beside the file, as the other place a backup comes from; the
       * passphrase after both, as either needs it. */
      fromNAS,
      el('div', { class: 'form-col' },
        el('div', { class: 'field' },
          el('label', { class: 'lbl', text: 'passphrase' }),
          pass)),
      el('div', { class: 'fwactions' }, look),
      note,
      report);
  }

  /* After a restart the restore is still unconfirmed, so the card says what
   * happened and leaves the reader where the remaining choice is. */
  function done(text, kind) {
    say(text, kind);
  }

  drawForm();
  loadNAS();
  /* A restore already waiting -- applied from another page, or before the
   * restart -- is what the card shows instead of the form. */
  fetch(at('/api/backup/restore')).then((r) => (r.ok ? r.json() : null)).then((got) => {
    if (!got || !card.isConnected) return;
    if (got.pending) {
      drawWaiting({ wrote: got.pending.wrote, from: got.pending.from,
        restarted: (got.pending.boots || 0) > 0, modules: got.modules || null });
    } else if (got.modules) {
      showModules(report, got.modules);
      const st = got.modules.state;
      if (st === 'apply' || st === 'applying' || st === 'undo') watchModules(report);
    }
  }).catch(() => {});

  return card;
}

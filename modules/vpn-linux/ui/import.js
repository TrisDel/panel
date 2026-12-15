/* Getting a tunnel into the panel, three ways.
 *
 * A configuration arrives in one of three states and the drawer has to
 * handle all of them, because which one somebody is in is not their
 * choice:
 *
 *   - **A file.** What a provider sends, and what the WireGuard apps
 *     export. Choosing it should be choosing it, not opening it in a text
 *     editor and copying the contents.
 *   - **Pasted text.** What is in a support email, a password manager, or
 *     a chat message. Nothing to choose, so there must be somewhere to
 *     put it.
 *   - **Neither.** Somebody read the values off a web page, or was given
 *     them one at a time. Without a form they cannot proceed at all --
 *     they would have to compose a wg-quick file by hand first, which is
 *     asking them to do the panel's job.
 *
 * The first two end up as text and go through the same parser. The third
 * builds a model directly and never produces a file, which is why it is a
 * separate path rather than a form that writes an INI and re-reads it.
 */

function field(el, label, control, hint) {
  return el('div', { class: 'fwfield' },
    el('label', { class: 'fwlabel', text: label }),
    control,
    hint ? el('p', { class: 'fwhint', text: hint }) : null);
}

/* A file has to be read in the page -- there is nowhere else for it to
 * happen -- but it goes straight to the broker and is not kept.
 *
 * Size-capped before reading rather than after: a configuration is a few
 * hundred bytes, and reading a gigabyte into a browser tab to discover it
 * is not one is a way to make the tab stop responding.
 */
const MAX_FILE_BYTES = 256 * 1024;

function readFile(file) {
  return new Promise((resolve, reject) => {
    if (file.size > MAX_FILE_BYTES) {
      reject(new Error('That file is far larger than a WireGuard '
        + 'configuration. Is it the right one?'));
      return;
    }
    const r = new FileReader();
    r.onload = () => resolve(String(r.result || ''));
    /* A read can fail -- a file that has been moved since it was chosen, a
     * permission the browser declines. Saying so beats a drawer that does
     * nothing. */
    r.onerror = () => reject(new Error('That file couldn’t be read.'));
    r.readAsText(file);
  });
}

export function openImportDrawer(ctx, opts) {
  const { el, clear } = ctx;

  ctx.drawer.open('Add a tunnel from elsewhere', (body) => {
    const problem = el('div', { class: 'err' });
    problem.hidden = true;

    const fail = (msg) => {
      clear(problem).append(el('span', {
        text: String(msg && msg.message ? msg.message : msg),
      }));
      problem.hidden = false;
    };

    /* --- the file, first, because it is the commonest ------------------ */

    /* A real <input type=file>, hidden behind a button.
     *
     * The unstyled control says "No file chosen" in the browser's own
     * typeface and cannot be restyled; a button that opens it looks like
     * the rest of the panel. The input is still in the DOM and still what
     * does the work -- this is not a fake file picker.
     */
    const picker = el('input', { type: 'file', accept: '.conf,.txt,text/plain' });
    picker.className = 'visually-hidden';
    const chosen = el('span', { class: 'dim', text: 'No file chosen' });

    const useFile = async (file) => {
      if (!file) return;
      chosen.textContent = file.name;
      try {
        const text = await readFile(file);
        const got = await opts.onImport(text);
        review(got);
      } catch (err) {
        fail(err);
      }
    };

    picker.addEventListener('change', () => useFile(picker.files && picker.files[0]));

    /* Drag and drop, because a file manager is where the file already is.
     *
     * Both dragover and drop need their default prevented: without the
     * first the drop never fires, and without the second the browser
     * navigates away from the panel to display the file -- which loses
     * the page and is a confusing way to find out it did not work.
     */
    const drop = el('div', { class: 'dropzone' },
      el('div', { class: 'droptitle', text: 'Drop a .conf file here' }),
      el('div', { class: 'fwactions' },
        ctx.button('Choose a file', () => picker.click(), { class: 'quiet' }),
        chosen),
      picker);

    drop.addEventListener('dragover', (e) => {
      e.preventDefault();
      drop.classList.add('over');
    });
    drop.addEventListener('dragleave', () => drop.classList.remove('over'));
    drop.addEventListener('drop', (e) => {
      e.preventDefault();
      drop.classList.remove('over');
      const dt = e.dataTransfer;
      useFile(dt && dt.files && dt.files[0]);
    });

    /* --- or paste it -------------------------------------------------- */

    const text = el('textarea', {
      rows: '10', class: 'peerconf',
      placeholder: '[Interface]\nPrivateKey = \u2026\nAddress = \u2026\n\n[Peer]\nPublicKey = \u2026',
    });

    /* --- or fill it in ------------------------------------------------ */

    const fPriv = el('input', { type: 'password' });
    const fAddr = el('input', { type: 'text', placeholder: '10.66.4.19/32' });
    const fDNS = el('input', { type: 'text', placeholder: '10.66.0.1' });
    const fPub = el('input', { type: 'text' });
    const fEnd = el('input', { type: 'text', placeholder: 'de-fra.example.net:51820' });
    const fAllowed = el('input', { type: 'text' });
    fAllowed.value = '0.0.0.0/0';

    const form = el('div', {},
      el('p', { class: 'lede',
        text: 'If you got the values instead of a file, they go '
          + 'here. Whoever runs the other end gives you everything on '
          + 'this form.' }),
      /* type=password on a private key. Not because it is a password --
       * it is not, and the browser offering to save it is a nuisance --
       * but because somebody pasting one at a desk should not have it in
       * plain sight, and this is the only field on the form that is a
       * secret. */
      field(el, 'Your private key', fPriv,
        'From the [Interface] section of what you were given. It’s hidden while '
          + 'you type it. panel stores it and never shows it again.'),
      field(el, 'Your address on the tunnel', fAddr,
        'With the prefix, as it was given \u2014 usually a /32.'),
      field(el, 'Resolver to use', fDNS,
        'Optional. Leave empty to keep using this network\u2019s own.'),
      field(el, 'Their public key', fPub,
        'From the [Peer] section.'),
      field(el, 'Their address and port', fEnd,
        'What this machine dials to reach them.'),
      field(el, 'Routed through them', fAllowed,
        '0.0.0.0/0 sends everything through the tunnel. A narrower range '
          + 'sends only that.'));

    /* Three ways in, as three labelled sections rather than tabs.
     *
     * Tabs would hide two thirds of the answer behind a guess about which
     * one somebody wants, and the drawer is not short of room. The order
     * is commonest first.
     */
    body.append(problem,
      el('p', { class: 'lede',
        text: 'A configuration from a VPN provider or another site makes '
          + 'this machine dial out to them. Nothing listens, so no '
          + 'firewall rule is needed.' }),
      el('h3', { class: 'fwlabel', text: 'From a file' }),
      drop,
      el('h3', { class: 'fwlabel', text: 'Or paste it' }),
      text,
      el('div', { class: 'fwactions' },
        ctx.button('Read what I pasted', async () => {
          try {
            if (!text.value.trim()) {
              throw new Error('There is nothing pasted to read.');
            }
            review(await opts.onImport(text.value));
          } catch (err) {
            fail(err);
          }
        }, { class: 'quiet', busy: 'Reading\u2026' })),
      el('h3', { class: 'fwlabel', text: 'Or fill in the details' }),
      form,
      el('div', { class: 'fwactions' },
        ctx.button('Use these details', async () => {
          try {
            /* Built as a wg-quick file and put through the same parser,
             * rather than assembled into a model directly.
             *
             * One path to a tunnel instead of two: everything the parser
             * checks -- key shapes, address prefixes, a peer that is
             * really this machine -- then applies to a filled-in form as
             * well, and there is no second set of rules to drift.
             */
            const lines = ['[Interface]'];
            if (fPriv.value.trim()) lines.push('PrivateKey = ' + fPriv.value.trim());
            if (fAddr.value.trim()) lines.push('Address = ' + fAddr.value.trim());
            if (fDNS.value.trim()) lines.push('DNS = ' + fDNS.value.trim());
            lines.push('', '[Peer]');
            if (fPub.value.trim()) lines.push('PublicKey = ' + fPub.value.trim());
            if (fAllowed.value.trim()) lines.push('AllowedIPs = ' + fAllowed.value.trim());
            if (fEnd.value.trim()) lines.push('Endpoint = ' + fEnd.value.trim());
            review(await opts.onImport(lines.join('\n') + '\n'));
          } catch (err) {
            fail(err);
          }
        }, { class: 'quiet', busy: 'Checking\u2026' })));

    /* The review stage, replacing everything above in place.
     *
     * Shows what the panel understood rather than the file again: somebody
     * checking an import wants to know whether what will run matches what
     * they were handed, and the file they already have.
     */
    const review = (got) => {
      const m = got.model || {};
      const row = (label, value) => el('div', { class: 'setrow' },
        el('span', { class: 'setlabel', text: label }),
        el('span', { class: 'setval' }, el('code', { text: value })));

      const notes = [].concat(got.notes || [],
        (got.unread || []).map((u) => 'not understood: ' + u));

      /* A tunnel beside another (1.211.0) dials out and carries only the
       * devices chosen for it: nothing moves when it is added. */
      const another = got.first === false;
      clear(body).append(
        problem,
        el('p', { class: 'lede',
          text: another
            ? 'This will be another tunnel, beside the one you have. It dials out, and only the devices you choose for it '
              + 'go through it. Adding it moves nothing yet.'
            : got.serves
            ? 'This configuration listens. Devices would dial in to this '
              + 'machine, so it needs a firewall rule.'
            : 'This machine will dial out. Nothing listens, so no firewall '
              + 'rule is needed.' }),
        row('Address on the tunnel', (m.addresses || []).join(', ') || '\u2014'),
        row('Resolver', m.dns || 'unchanged'),
        row('The other end', (m.peers || [])
          .map((p) => p.endpoint || 'no endpoint').join(', ') || '\u2014'),
        /* Its own row because it is the one worth looking at twice:
         * 0.0.0.0/0 means every packet this machine sends goes through
         * somebody else's server, which is either exactly the point or a
         * considerable surprise. */
        row(another ? 'It can carry' : 'Routed through it', (m.peers || [])
          .flatMap((p) => p.allowed_ips || []).join(', ') || '\u2014'),
        notes.length
          ? el('div', { class: 'err' },
              el('span', { text: 'Some of it wasn’t carried over:' }),
              el('span', { class: 'hint', text: notes.join(' \u00b7 ') }))
          : null,
        el('div', { class: 'fwactions' },
          ctx.button('Apply it', async () => {
            try {
              await opts.onApply(got);
              ctx.drawer.close();
            } catch (err) {
              fail(err);
            }
          }, { class: 'root', busy: 'Applying\u2026' }),
          ctx.button('Start again', () => ctx.drawer.close(), { class: 'quiet' })),
        el('p', { class: 'fwhint', text: another
          ? 'Applying it brings it up. Then choose the devices that go over it.' : opts.applyNote }));
    };
  });
}

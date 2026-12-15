/* The Firewall page.
 *
 * A sentence saying how the firewall is; then tabs -- Rules, Port forwards,
 * Settings. A rule is a line of words that opens its editor; "Put in order"
 * shows arrows on the rows, the moves staged here and sent once with Apply.
 *
 * This is the new look of 1.162.0 (decisions 254, 260, 273-274), and since
 * 1.176.0 (decision 326) the only one: the old page -- a heading, a stats
 * strip and cards stacked one under another, with the rules in a table --
 * was one press away until then, and went with the other old pages. The
 * shell always provides ctx.core now, and the firewall is never one section
 * of a combined page.
 *
 * # THERE IS NO UNMANAGED STATE
 *
 * An earlier version of this page offered to "install the default
 * ruleset", shown when the panel's table was not loaded. That was left
 * over from a product this one is not: the OpenBSD panel could be
 * installed onto a machine somebody was already administering by hand, so
 * "does the panel manage this yet" was a real question with two answers.
 *
 * This is an appliance. It boots with a firewall the way it boots with a
 * database and a certificate -- the image puts one there, and first boot is
 * where that belongs, not a button somebody has to find. An appliance whose
 * ruleset is missing is broken, not unconfigured, and the page should say
 * that rather than offering to fix it by hand.
 *
 * # THE CONFIRM WINDOW
 *
 * Every install goes through commit-confirm: the ruleset is loaded, a timer
 * starts, and unless somebody confirms it the previous one comes back. The
 * countdown is drawn by the shell's own band (PENDING_SUBJECTS in
 * web/app.js), not here, because a countdown you can only see by staying on
 * this page is a countdown you will miss -- and the moment after committing
 * a firewall rule is exactly when you might be clicking elsewhere to check
 * whether anything still works.
 */

import { openRuleEditor } from './editor.js';
import { openForwardEditor } from './forwards.js';
import { blockedCard } from './blocks.js';
import { fwSentence, ruleWords, hitWords, chainWords, policyWords, forwardWords, forwardsOf } from './words.js';
import { moveRule, describeReorder, ruleName, chainPositions }
  from './reorder.js';

/* A section's heading with its icon in its hue, from the shell (1.172.0,
 * decision 307); a plain one where the shell has none. */
const LOOKS3 = { 'Reaching this machine': ['inward', 'teal'], 'Passing through': ['swap', 'blue'], 'Leaving this machine': ['outward', 'violet'], 'Automatic, from what is switched on': ['server', 'orange'], 'Opened by modules': ['grid', 'violet'], 'What no rule matches': ['shield', 'indigo'], 'Starting again': ['power', 'grey'] };
const head3 = (ctx, title) => {
  const k = LOOKS3[title];
  return k && ctx.title ? ctx.title(title, k[0], k[1]) : ctx.el('h3', { class: 'hnhead3', text: title });
};

const REFRESH_MS = 5000;

export default async function mount(ctx) {
  const { el, clear, api } = ctx;

  const problem = el('div', { class: 'err' });
  problem.hidden = true;

  /* What the last look brought, for the sentence and the tabs: the whole
   * /overview answer, why the firewall could not be read, whether the
   * panel's table is loaded, and the devices blocked from the Network
   * page. */
  const seen = { got: null, unavailable: '', loaded: null, blocked: [] };

  /* Devices kept from a far end, from the Network page (1.157.0): at the
   * top of the Rules tab, the operator's choice -- they are checked before
   * everything below. */
  const blocked = blockedCard(ctx, { onList: (list) => { seen.blocked = list; paint(); } });

  /* --- is anything actually loaded? --------------------------------------
   *
   * The rules come from the stored model, which is what the panel intends
   * to enforce. That is the right source for a list, and it cannot tell you
   * the kernel is empty -- a machine whose ruleset was flushed by hand would
   * show a full list and filter nothing.
   *
   * So the live read is still made, and two things are asked of it: is the
   * panel's table there, and how many rules are loaded in all. Nothing else
   * about it is shown.
   */
  let loadedRules = null;

  const checkLoaded = (live, unavailable, managed) => {
    seen.unavailable = unavailable ? String(unavailable) : '';
    if (unavailable) {
      fail('The firewall couldn’t be read.', unavailable);
      return;
    }

    const all = (live && live.nftables) || [];
    const loaded = all.some((o) => o.table
      && (!managed || o.table.name === managed));

    /* The panel's own rules out of everything loaded, which Settings says
     * ("7 of yours, and 4 more loaded in other tables"), and a genuinely
     * useful distinction on a machine where another table exists: the net
     * module's accounting table is real, loaded, and none of the firewall's
     * business. Counted from the live read that is already being made
     * rather than a second request. */
    loadedRules = all.filter((o) => o.rule).length;
    seen.loaded = loaded;

    if (!loaded) {
      /* An appliance boots with a firewall, so this is a fault rather than
       * a state waiting to be configured. Said in the error banner because
       * that is what it is -- every packet is passing. */
      fail('No firewall is loaded on this machine.',
        'Every packet is being accepted. The rules below are what the panel '
        + 'intends to enforce, not what is in force.');
      return;
    }

    problem.hidden = true;
  };

  const fail = (msg, detail) => {
    clear(problem).append(
      el('span', { text: msg }),
      detail ? el('span', { class: 'hint', text: detail }) : null);
    problem.hidden = false;
  };

  /* --- the rules ---------------------------------------------------------
   *
   * From the stored model rather than from nft's output. The live ruleset
   * is accurate about the kernel and shaped for a firewall: a rule in it
   * is match expressions and a verdict, with the note somebody wrote
   * reduced to a comment. The model is what they actually wrote. A list
   * built from the live output would be reconstructing intent from the
   * thing it compiled to.
   */
  let current = null;

  /* Reordering is STAGED, not committed one press at a time.
   *
   * The first version committed on every press, which was wrong in three
   * ways at once and all three were reported together.
   *
   * It did not appear to work. The stored model is written only when a
   * commit is CONFIRMED -- rightly, since a model describing something
   * that got rolled back would be a lie on disk -- and this page reads
   * the stored model. So a press committed the reordered ruleset into the
   * kernel and the page went on drawing the last confirmed order. The row
   * did not move.
   *
   * It then undid itself. Nothing confirmed, so sixty seconds later the
   * rollback timer put the old ruleset back. Two `fw.rollback` records
   * reading "not confirmed within the window" on the reporter's machine.
   *
   * And moving a rule four places would have meant four commits and four
   * confirmations, each with its own countdown, with the second press
   * refused outright because the first was still pending.
   *
   * So: the arrows move the rule HERE, in the page, and repaint at once.
   * Nothing is sent until Apply, which commits the whole new order as one
   * change with one confirmation.
   *
   *   staged      the order being built locally; nothing is committed
   *   stagedBase  the stored order it started from, to notice the ruleset
   *               changing underneath and to describe the net move
   *   applied     an order committed and awaiting confirmation, kept so
   *               the page can keep showing it during the countdown
   *               rather than snapping back to the confirmed order
   */
  let staged = null;
  let stagedBase = null;
  let orderProblem = ''; // why the last Apply was refused, for the bar above the rules
  let applied = null;
  // Held so a local repaint after a move can redraw the hits with the
  // figures from the last poll rather than blanking them.
  let lastHits = null;

  /* The rules as they are right now: staged first, then an order awaiting
   * confirmation, then the stored model. The page shows what the person
   * last did, not what the disk last recorded -- those differ for the
   * whole of a confirmation window, and a list that snaps back to the old
   * order the moment Apply is pressed is the bug this replaced.
   *
   * Read through a function rather than closed over, so a move is decided
   * against the order the person is actually looking at -- which, while
   * staging, is not the one on disk.
   */
  const rulesNow = () => staged || applied
    || (current && current.rules) || [];

  const idsOf = (rules) => (rules || []).map((r) => r.id).join(',');

  /* What a look brought about the rules, held for the painters, the
   * editors and the moves. Drew the old page's table too until 1.176.0. */
  const holdRules = (model, hits) => {
    // Held for the editor, which builds its next ruleset from whatever is
    // current rather than from whatever it was when the page loaded.
    current = model;
    if (hits) lastHits = hits;

    /* The ruleset changing underneath somebody who is reordering it.
     *
     * Staging holds a copy of the rules, and a poll five seconds later may
     * carry a ruleset with a rule added, removed or edited by somebody
     * else -- or by this same person in another tab. Applying the staged
     * order then would write back an array built from rules that no longer
     * describe the ruleset, quietly undoing their change.
     *
     * Compared on the set of ids rather than on content: an edit to a
     * rule's port does not invalidate an order, and discarding somebody's
     * reordering because a label changed would be its own annoyance. What
     * matters is whether the rules being ordered are still the rules there
     * are.
     */
    if (staged && model && idsOf(model.rules) !== idsOf(stagedBase)) {
      staged = null;
      stagedBase = null;
      fail('The ruleset changed while you were reordering it, so the '
        + 'moves were discarded.',
        'Nothing was committed. The rules below are the ones on the '
        + 'appliance now.');
    }
  };

  /* --- a device that is not a router -------------------------------------- */

  let hostMode = false;

  const describeAuto = (r) => r.label || ((r.proto || 'any') + (r.port ? ' ' + r.port : ''));

  /* --- port forwards ------------------------------------------------------
   *
   * On their own tab, not rows among the rules, even though they are rules
   * underneath: a forward has different questions (which port outside,
   * which machine inside, which port there) and reads as one thing a
   * person set up. The accept rule each one needs does appear among the
   * rules, labelled as belonging to the forward -- visible to anybody
   * looking, not something they have to manage.
   */
  const editForward = (n) => {
    openForwardEditor(ctx, { model: current, forward: n, ifaces, onApply: applyModel });
  };

  /* --- editing ------------------------------------------------------------
   *
   * The drawer builds a new ruleset; this renders it, checks it, and
   * commits it. Three broker calls rather than one, and each exists:
   *
   *   render  turns the model into nftables text, on the broker, so
   *           nftconf's validation is what decides -- not the browser
   *   check   `nft -c` on the candidate, which catches what the model
   *           cannot know (a set that does not exist, a port range the
   *           kernel rejects) before anything is loaded
   *   commit  installs it with the rollback timer running
   *
   * Failing at render or check has changed nothing, so it is reported as
   * "this would not work" rather than as a rollback somebody has to
   * watch. Only commit starts a countdown.
   */
  let ifaces = [];

  const applyModel = async (next, note) => {
    const rendered = await api('/render', { method: 'POST', body: next });
    if (!rendered.ok) {
      throw new Error((rendered.problems || ['the ruleset wouldn’t render']).join('; '));
    }
    /* The model goes with it: the broker checks and installs what the
     * model renders to, never text (1.92.1). */
    const checked = await api('/check', { method: 'POST', body: { body: rendered.body, model: next } });
    if (!checked.ok) {
      throw new Error(checked.output || 'nft rejected the ruleset');
    }
    const got = await api('/commit', {
      method: 'POST',
      body: {
        body: rendered.body,
        model: next,
        /* The audit note. A move supplies its own, because "edited from
         * the firewall page" is a true sentence that tells a future
         * reader nothing -- and a reorder is exactly the change somebody
         * will be trying to reconstruct after it locked them out. */
        note: note || 'edited from the firewall page',
      },
    });
    if (got.error) throw new Error(got.error);
    // A refusal answers 200 with ok false (1.118.0: it closed the drawer as if done).
    if (got.ok === false) throw new Error(got.problem || 'the ruleset was refused');

    /* EVERY change gets the overlay, not just a reorder.
     *
     * The stored model is written only when a commit is confirmed, and
     * this page draws the stored model -- so between committing and
     * confirming, the page shows the ruleset as it was. 1.56.1 fixed
     * that for reordering by holding the applied order here, and fixed
     * it ONLY for reordering, because reordering was what had been
     * reported. Deleting a rule, adding one and editing one in the
     * drawer all go through this function and all had the same fault:
     * the deleted rule stayed on screen, so the delete looked like it
     * had not worked.
     *
     * Setting it here rather than in each caller is the point. A fix
     * applied at one call site of four is how the first one got missed.
     */
    applied = next.rules || [];
    staged = null;
    stagedBase = null;

    // Repaint immediately rather than waiting up to five seconds: the
    // person has just changed something and wants to see it.
    refresh();
  };

  const edit = (rule) => {
    openRuleEditor(ctx, { model: current, rule, ifaces, onApply: applyModel });
  };

  /* The reset, in a drawer: what goes, what it becomes, the name typed,
   * and then the same render, check and commit as any change -- so it is
   * loaded with the rollback timer, and goes back by itself unless Keep is
   * pressed. Narrowing management is the change most able to cut off the
   * session making it. */
  const openReset = () => ctx.drawer.open('Put back the default rules?', (body) => {
    const said = el('div', { class: 'err' });
    said.hidden = true;
    const rulesNowN = ((current && current.rules) || []).length;
    const fwdN = ((current && current.forwards) || []).length;
    const typed = el('input', { type: 'text', autocomplete: 'off', spellcheck: 'false' });
    const becomes = el('div', { class: 'box' }, el('div', { class: 'boxhead' }, el('span', { text: 'What it becomes' })));
    let model = null;
    const go = ctx.button('Put back the defaults', async () => {
      said.hidden = true;
      if (!model) return;
      try {
        await applyModel(model, 'put back the default rules from the firewall page');
        ctx.drawer.close();
      } catch (err) {
        said.textContent = String(err && err.message ? err.message : err);
        said.hidden = false;
      }
    }, { class: 'danger fill', busy: 'Loading\u2026' });
    go.disabled = true;
    typed.addEventListener('input', () => { go.disabled = !model || typed.value.trim() !== 'reset'; });
    body.append(
      el('p', { class: 'lede', text: hostMode
        ? 'Your ' + rulesNowN + (rulesNowN === 1 ? ' rule is' : ' rules are') + ' removed. The automatic rules '
          + 'stay. They come from what’s switched on, and keep panel and SSH open.'
        : 'Your ' + rulesNowN + (rulesNowN === 1 ? ' rule' : ' rules') + ' and ' + fwdN
          + (fwdN === 1 ? ' port forward are' : ' port forwards are') + ' replaced by the rules a fresh install '
          + 'starts with. panel and SSH stay open, but only from your local network.' }),
      becomes,
      el('p', { class: 'dim', text: 'Like every change here, it runs on a timer. Once you know you can still reach panel, press Keep at the top of '
        + 'the page. If you don’t, it goes back by itself.' }),
      el('label', { class: 'fwfield' }, el('span', { class: 'fwlabel', text: 'Type reset to put them back' }), typed),
      el('div', { class: 'fwactions' }, go), said);
    api('/default').then((got) => {
      model = got && got.model;
      const rules = (model && model.rules) || [];
      if (!model) {
        becomes.append(el('p', { class: 'err', text: 'The default rules couldn’t be read.' }));
        return;
      }
      if (!rules.length) {
        becomes.append(el('p', { class: 'dim', text: 'No rules of your own, and no port forwards.' }));
      }
      for (const r of rules) {
        becomes.append(el('div', { class: 'frow' }, el('div', { class: 'what' },
          el('div', { class: 'name', text: ruleName(r) }),
          el('div', { class: 'who', text: [r.action, r.chain, r.in ? 'on ' + r.in : '', r.proto, r.port ? 'port ' + r.port : '']
            .filter(Boolean).join(' \u00b7 ') }))));
      }
      go.disabled = typed.value.trim() !== 'reset';
    }).catch((err) => {
      becomes.append(el('p', { class: 'err', text: 'The default rules couldn’t be read: ' + (err && err.message ? err.message : err) }));
    });
  });

  /* --- reordering --------------------------------------------------------
   *
   * Three pieces: the arrows stage a move, the bar applies or discards the
   * staged order, and the page keeps drawing that order while the commit
   * waits to be confirmed. See the note on `staged` above for why this is
   * not one commit per press.
   */

  /* Moving a rule, locally.
   *
   * Nothing is sent. The arrow rearranges the staged copy and the list
   * redraws from it immediately, so a move is visible in the press rather
   * than in a round trip -- and four moves are four presses rather than
   * four commits, four countdowns and three refusals.
   */
  const move = (id, dir) => {
    if (!current) return;
    /* Staging starts from whatever is being shown. Starting from the
     * stored model instead would throw away an order already applied and
     * awaiting confirmation, which is a real state somebody can move
     * again from. */
    if (!staged) {
      stagedBase = (current.rules || []).slice();
      staged = rulesNow().slice();
    }
    const moved = moveRule(staged, id, dir);
    if (!moved) return;
    orderProblem = '';
    staged = moved.rules;
    paint();
  };

  const discardOrder = () => {
    staged = null;
    stagedBase = null;
    problem.hidden = true;
    paint();
  };

  /* Applying the staged order: one commit, one confirmation.
   *
   * `applied` is set BEFORE the repaint so the list keeps the new order
   * through the confirmation window. The stored model still holds the old
   * one -- it is written only on confirm -- so without this the rows would
   * snap back the instant Apply succeeded, which is exactly how the
   * per-press version looked like it had done nothing.
   */
  const applyOrder = async () => {
    if (!staged || !current) return;
    const next = { ...current, rules: staged };
    const note = describeReorder(stagedBase, staged);
    try {
      await applyModel(next, note);
    } catch (e) {
      /* Said in the bar above the rules, next to the arrows that caused
       * it (orderLine). The first version wrote this into the banner at
       * the top of the page, where somebody scrolled down to the rules
       * does not see it -- so a refused move looked identical to one that
       * did not register, and the answer was to press it again. */
      orderProblem = e.message;
      return;
    }
    // applyModel has already set `applied` and cleared the staging, for
    // every caller rather than only this one.
    paint();
  };

  /* --- the page ------------------------------------------------------------ */

  const mayWrite = () => (ctx.can ? ctx.can('fw.ruleset.write') : true);
  let ordering = false;
  /* The arrow just pressed, kept under the keyboard when its row moves. */
  let focusAfter = null;
  const arrows = new Map();
  let tabNow = 'rules';

  const sentence = el('p', { class: 'hnline fwline', text: fwSentence(null) });
  const head = el('div', { class: 'hnhead' }, el('h2', { class: 'hntitle', text: 'Firewall' }), ctx.help ? ctx.help() : null, sentence);
  const tabs = el('div', { class: 'ptabs', role: 'tablist', 'aria-label': 'Firewall' });
  const panels = {
    rules: el('div', { class: 'ptabpanel fwpanel', role: 'tabpanel', 'aria-label': 'Rules' }),
    forwards: el('div', { class: 'ptabpanel fwpanel', role: 'tabpanel', 'aria-label': 'Port forwards' }),
    settings: el('div', { class: 'ptabpanel fwpanel', role: 'tabpanel', 'aria-label': 'Settings' }),
  };
  const rulesList = el('div', { class: 'fwgroups' });
  const forwardsList = el('div', { class: 'fwgroups' });
  const settingsList = el('div', { class: 'fwgroups' });

  const chev = () => el('span', { class: 'chev', 'aria-hidden': 'true', text: '\u203a' });
  const group = (title, sub, ...rows) => el('section', { class: 'dnsec fwgroup' },
    el('div', { class: 'fwgrouphead' }, head3(ctx, title), sub ? el('span', { class: 'dim fwgroupsub', text: sub }) : null),
    el('div', { class: 'sllist' }, ...rows));
  const textRow = (title, hint, cls) => el('div', { class: 'slrow fwrowtext ' + (cls || '') },
    el('span', { class: 'grow' }, el('span', { class: 'slname', text: title }), hint ? el('span', { class: 'slhint', text: hint }) : null));

  // The tabs, made once; Port forwards is hidden on a machine that is not a router.
  const tabButtons = {};
  for (const [id, title] of [['rules', 'Rules'], ['forwards', 'Port forwards'], ['settings', 'Settings']]) {
    tabButtons[id] = el('button', { type: 'button', role: 'tab', class: 'ptab', text: title });
    tabButtons[id].onclick = () => { tabNow = id; paint(); };
    tabs.append(tabButtons[id]);
  }

  /* One rule: a row that opens its editor; in order mode, arrows.
   *
   * A clickable row rather than an edit button per row: a row-wide target
   * is both easier to hit and less likely to be pressed by somebody who
   * meant to read. The destructive action lives inside the drawer, not
   * here. */
  /* A rule's second line: its facts and its hits, the one part a look
   * five seconds later changes -- so it is written in place (hintOf).
   * Nothing is said of hits when counters are not readable: absent and
   * zero are different, and hitWords says "no hits yet" only for a real
   * zero. */
  const hintText = (r, hits) => [ruleWords(r).facts, hitWords(hits, r.id)].filter(Boolean).join(' \u00b7 ');
  const hintOf = new Map();
  const hintSpan = (r, hits) => {
    const h = el('span', { class: 'slhint', text: hintText(r, hits) });
    h.hidden = !h.textContent;
    hintOf.set(r.id, { h, r });
    return h;
  };
  /* Move up / move down.
   *
   * Two buttons, and drag-and-drop was BUILT AND REMOVED rather than never
   * tried: 1.58.0 added a grip with pointer events, 1.58.1 gave it the lift
   * and the slide and the hysteresis it was missing, and 1.58.2 confined it
   * to touch. It was then dropped at 1.59.0 because the arrows had become
   * quick enough that it earned nothing -- staging moves locally at 1.56.1
   * is what did that, by taking the round trip out of every press.
   *
   * Worth knowing before adding it again. The reasons it was hard are in
   * the 1.58.x entries; the reason it went is that the cheaper control
   * turned out to be sufficient.
   *
   * An arrow can move a rule only WITHIN ITS CHAIN (moveRule), so one with
   * nowhere to go there is drawn disabled -- the first input rule has no
   * way up even when forward rules sit above it on the page -- rather than
   * as a live control that does nothing, on a page about ordering.
   */
  const ruleRow = (r, at, hits) => {
    const w = ruleWords(r);
    if (!ordering) {
      return el('button', { type: 'button', class: 'slrow fwrule', 'data-id': r.id, onclick: () => edit(r) },
        el('span', { class: 'grow' }, el('span', { class: 'slname', text: w.title }), hintSpan(r, hits)),
        chev());
    }
    const arrow = (dir, glyph, title, can) => {
      const b = el('button', { type: 'button', class: 'btn quiet', text: glyph, 'aria-label': title + ' \u2014 ' + ruleName(r),
        title, disabled: !can, onclick: () => { focusAfter = { id: r.id, dir }; move(r.id, dir); } });
      if (can) arrows.set(r.id + '/' + dir, b);
      return b;
    };
    return el('div', { class: 'slrow fwrule fwordering', 'data-id': r.id },
      el('span', { class: 'fwarrows' }, arrow(-1, '\u2191', 'Move up', at.index > 0), arrow(1, '\u2193', 'Move down', at.index < at.size - 1)),
      el('span', { class: 'grow' }, el('span', { class: 'slname', text: w.title }), hintSpan(r, hits)));
  };

  /* The bar above the rules: what is staged, and what to do about it.
   * Rebuilt with the list rather than mutated -- it has only a few states,
   * and a bar that is rebuilt cannot be left showing a count from two moves
   * ago. */
  const orderLine = () => {
    if (staged) {
      return el('div', { class: 'fworderbar' },
        el('span', { class: 'grow' + (orderProblem ? ' err' : ''), text: orderProblem ? 'The new order couldn’t be applied: ' + orderProblem
          : describeReorder(stagedBase, staged) || 'The order has changed.' }),
        el('button', { type: 'button', class: 'btn quiet', text: 'Cancel', onclick: () => { ordering = false; discardOrder(); } }),
        /* `root` rather than quiet: applying is the action somebody came
         * here to take, and it is the one that needs confirming
         * afterwards. */
        ctx.button('Apply', async () => { await applyOrder(); if (!staged) ordering = false; paint(); }, { class: 'root', busy: 'Applying\u2026' }));
    }
    if (applied) {
      return el('div', { class: 'fworderbar' }, el('span', { class: 'grow',
        text: 'The new order is loaded and waiting to be confirmed. Use Keep at the top of the page, or it goes back by itself.' }));
    }
    if (ordering) {
      return el('div', { class: 'fworderbar' },
        el('span', { class: 'grow', text: 'Move a rule with its arrows. Nothing is sent until Apply.' }),
        el('button', { type: 'button', class: 'btn quiet', text: 'Cancel', onclick: () => { ordering = false; paint(); } }));
    }
    return null;
  };

  /* Each part is drawn again only when what it shows changed, not at every
   * look: a row rebuilt under somebody takes the keyboard from them (a
   * rule, an arrow while putting in order). The hits are written in place. */
  let rulesShape = '';
  let forwardsShape = '';
  let settingsShape = '';
  const paintRules = () => {
    const got = seen.got;
    const model = got && got.model;
    // All a look brought but the hits (written in place) and the kernel's own read.
    const shape = JSON.stringify([got && { ...got, hits: null, live: null }, rulesNow(), ordering, orderProblem, mayWrite()]);
    if (shape === rulesShape) {
      for (const { h, r } of hintOf.values()) {
        const t = hintText(r, lastHits);
        if (h.textContent !== t) { h.textContent = t; h.hidden = !t; }
      }
      return;
    }
    rulesShape = shape;
    clear(rulesList);
    arrows.clear();
    if (!model) {
      /* With ensureRuleset establishing the model independently of the conf
       * file, no model should not occur on a running appliance at all, so
       * it says what it means rather than where to look. */
      rulesList.append(el('p', { class: 'dim', text: got ? 'The panel has no rules stored for this machine.' : 'Reading the rules\u2026' }));
      return;
    }
    const rules = rulesNow();
    /* Where each rule sits WITHIN ITS CHAIN, computed once for the list
     * rather than by asking moveRule twice per row -- an O(n^2) scan on
     * every poll for an answer that is one pass. */
    const positions = chainPositions(rules);
    const host = got.mode === 'host';
    const automatic = got.automatic || [];
    /* Which way (1.96.1): the replies rule is there once each way, and
     * without it the two rows read as the same rule twice. */
    const autoRow = (r) => textRow((r.action === 'drop' ? 'Block' : 'Allow') + ' \u00b7 ' + describeAuto(r),
      [r.chain === 'output' ? 'going out' : 'coming in' + (r.in ? ' on ' + r.in : ''), r.proto ? r.proto.toUpperCase() + (r.port ? ' ' + r.port : '') : ''].filter(Boolean).join(' \u00b7 '), 'dim');
    /* The automatic rules of a device that is not a router (1.96.0; design/
     * appliances.md, decisions 3 and 5): made from what is switched on,
     * shown, not edited. The person's own rules come after them, so none
     * of them can close the panel or SSH. */
    if (host && automatic.length) {
      rulesList.append(group('Automatic, from what is switched on', 'first, so your rules can’t close the panel or SSH', ...automatic.map(autoRow)));
    }
    /* Grouped by chain, one section each, in a FIXED order.
     *
     * The model is ONE FLAT ARRAY holding every chain, and renderChain
     * evaluates each chain separately -- so the position of an input rule
     * relative to a forward rule is not a fact about the firewall, and
     * drawing them interleaved showed an ordering that was half real and
     * half noise. Grouping DISCARDS NO INFORMATION: within each section the
     * model order is kept exactly and nothing is sorted, because that order
     * is the order nftables evaluates.
     *
     * Fixed rather than first-appearance order, which would flip the
     * sections around when somebody reordered a rule. Chains outside the
     * list are appended in the order found rather than dropped: silently
     * not drawing a rule would be far worse than drawing it last.
     */
    const chains = ['input', 'forward', 'output'];
    for (const r of rules) if (!chains.includes(r.chain)) chains.push(r.chain);
    let canOrder = false;
    for (const c of chains) {
      const mine = rules.filter((r) => r.chain === c);
      if (!mine.length) continue;
      if (mine.length > 1) canOrder = true;
      rulesList.append(group(chainWords(c), policyWords(c, model),
        ...mine.map((r) => ruleRow(r, positions.get(r.id), lastHits))));
    }
    if (!rules.length) {
      rulesList.append(el('p', { class: 'dim', text: host ? 'No rules of your own. The automatic rules decide what comes in.'
        : 'No rules. What no rule matches is dropped.' }));
    }
    /* A router has them too since 1.108.0: a module's ports for the LAN
     * and the VPN (Media's 8096), after your own rules. */
    if (!host && automatic.length) {
      rulesList.append(group('Opened by modules', 'after your rules, so a rule of yours still wins', ...automatic.map(autoRow)));
    }
    const bar = orderLine();
    if (bar) rulesList.prepend(bar);
    /* The arrow pressed, or the other one when the rule reached an end. */
    const keep = focusAfter && (arrows.get(focusAfter.id + '/' + focusAfter.dir) || arrows.get(focusAfter.id + '/' + -focusAfter.dir));
    focusAfter = null;
    if (keep) keep.focus();
    if (mayWrite()) {
      rulesList.append(el('div', { class: 'fwnewactions' },
        canOrder && !ordering && !applied ? el('button', { type: 'button', class: 'btn quiet', text: 'Put in order', onclick: () => { ordering = true; paint(); } }) : null,
        ordering ? null : ctx.button('Add a rule', () => edit(null), { class: 'quiet' })));
    }
  };

  const paintForwards = () => {
    const fw = forwardsOf(seen.got && seen.got.model);
    const shape = JSON.stringify([fw, mayWrite()]);
    if (shape === forwardsShape) return;
    forwardsShape = shape;
    clear(forwardsList);
    if (!fw.length) forwardsList.append(el('p', { class: 'dim', text: 'Nothing is reachable from outside.' }));
    else {
      forwardsList.append(el('div', { class: 'sllist' }, ...fw.map((n) => {
        const w = forwardWords(n);
        return el('button', { type: 'button', class: 'slrow fwfwd', 'data-id': n.id, onclick: () => editForward(n) },
          el('span', { class: 'grow' }, el('span', { class: 'slname', text: w.title }), el('span', { class: 'slhint', text: w.facts })), chev());
      })));
    }
    if (mayWrite()) forwardsList.append(el('div', { class: 'fwnewactions' }, ctx.button('Forward a port', () => editForward(null), { class: 'quiet' })));
  };

  /* What no rule matches, per part of the firewall -- a single "Default
   * policy" is true of what comes in and says nothing about what passes
   * through, which carries its own -- the rule count, and starting again
   * from the default rules (1.118.0). */
  const paintSettings = () => {
    const got = seen.got;
    const model = got && got.model;
    const host = !!got && got.mode === 'host';
    const n = rulesNow().length;
    const others = loadedRules !== null && loadedRules > n ? loadedRules - n : 0;
    // What the tab says, first; drawn again only when that changed.
    const rows = [
      ['Coming in to this machine', 'Dropped, unless a rule lets it in'],
      host ? null : ['Passing through', model && model.forward_policy === 'accept' ? 'Let through, unless a rule blocks it' : 'Dropped, unless a rule lets it through'],
      ['Going out from this machine', 'Let out'],
      ['Rules', n + ' of yours' + (others ? ', and ' + others + ' more loaded in other tables' : ', all of them loaded')],
    ].filter(Boolean);
    const reset = mayWrite() ? (host ? 'Your own rules go. The automatic ones stay.' : 'Your own rules and port forwards go. The rules of a fresh install come back.') : '';
    const shape = JSON.stringify([rows, reset]);
    if (shape === settingsShape) return;
    settingsShape = shape;
    clear(settingsList);
    settingsList.append(group('What no rule matches', '', ...rows.map(([title, hint]) => textRow(title, hint))));
    if (reset) {
      settingsList.append(group('Starting again', '',
        el('button', { type: 'button', class: 'slrow fwreset', onclick: () => openReset() },
          el('span', { class: 'grow' }, el('span', { class: 'slname', text: 'Put back the default rules' }), el('span', { class: 'slhint', text: reset })),
          chev())));
    }
  };

  function paint() {
    sentence.textContent = fwSentence(seen.got || seen.unavailable ? { mode: seen.got && seen.got.mode, model: seen.got && seen.got.model,
      unavailable: seen.unavailable, loaded: seen.loaded, blocked: seen.blocked } : null);
    const host = !!seen.got && seen.got.mode === 'host';
    if (host && tabNow === 'forwards') tabNow = 'rules';
    tabButtons.forwards.hidden = host;
    for (const id of Object.keys(panels)) {
      tabButtons[id].setAttribute('aria-selected', id === tabNow ? 'true' : 'false');
      panels[id].hidden = id !== tabNow;
    }
    if (tabNow === 'rules') paintRules();
    else if (tabNow === 'forwards') paintForwards();
    else paintSettings();
  }

  panels.rules.append(blocked.plain, rulesList);
  panels.forwards.append(forwardsList);
  panels.settings.append(settingsList);
  clear(ctx.root).append(el('div', { class: 'hn dnpage fwpage' }, head, problem, tabs, panels.rules, panels.forwards, panels.settings));
  paint();

  /* The interface list, fetched once.
   *
   * Interfaces change rarely and the pickers only need them when the
   * drawer opens, so re-reading them every five seconds alongside the
   * rules would be work nobody asked for. Failing leaves the pickers
   * offering "any" and free text, which is worse but still usable.
   */
  api('/interfaces')
    .then((got) => { if (!got.unavailable) ifaces = got.interfaces || []; })
    .catch(() => { /* the pickers fall back to free text */ });

  /* --- polling ----------------------------------------------------------- */

  let stopped = false;
  const timers = [];

  const refresh = async () => {
    if (stopped) return;
    try {
      const got = await api('/overview');
      /* checkLoaded first: it counts the rules actually loaded, which
       * Settings shows alongside the panel's own count. It also owns the
       * error banner, so nothing after it may clear the banner. */
      checkLoaded(got.live, got.unavailable, got.managed_table);
      /* Whether the order this page applied is still waiting.
       *
       * Only while `applied` is set, which is the whole of a sixty-second
       * window and nothing else. /overview deliberately stopped carrying
       * the pending commit because the shell's band polls it on every page
       * and nothing here read it -- that reasoning still holds for the
       * steady state, and this is not the steady state.
       *
       * Once it resolves, the overlay goes and the list falls back to the
       * stored model: the new order if it was confirmed, the old one if it
       * was rolled back. Either way the disk is now the truth and the page
       * should stop overriding it.
       */
      if (applied) {
        try {
          const p = await api('/pending');
          if (!p || !p.pending) applied = null;
        } catch {
          /* A pending read that fails is not evidence either way, so the
           * overlay stays until one succeeds. The alternative -- clearing
           * it on an error -- would make the rows jump back on a single
           * dropped request. */
        }
      }
      // The reset drawer's words depend on it.
      hostMode = !!got && got.mode === 'host';
      holdRules(got.model, got.hits);
      seen.got = got;
      paint();
    } catch (err) {
      fail('The firewall module isn’t answering.',
        String(err && err.message ? err.message : err));
      seen.unavailable = String(err && err.message ? err.message : err);
      paint();
    }
  };

  /* Started, not awaited: moduleView awaits mount(), so awaiting the first
   * fetch here keeps the page's own markup off the screen until it lands
   * (0.99.1). */
  refresh();
  timers.push(setInterval(refresh, REFRESH_MS));
  blocked.refresh();
  timers.push(setInterval(blocked.refresh, REFRESH_MS));

  return () => {
    stopped = true;
    blocked.stop();
    for (const t of timers) clearInterval(t);
  };
}

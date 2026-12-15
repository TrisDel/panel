/* Moving a rule up or down the ruleset.
 *
 * The page's subtitle is "Read top to bottom -- the first rule that matches
 * wins", so order is the whole meaning of a ruleset, and until now there was
 * no way to set it: rules could be appended, edited in place or deleted, and
 * nothing else. The only workaround was deleting rules and adding them back,
 * which on a firewall means dropping rules and rebuilding them live.
 *
 * # WHY THIS IS NOT A ONE-LINE ARRAY SWAP
 *
 * The rules table shows every chain interleaved, in model-array order, and
 * the renderer evaluates each chain separately (renderChain filters by
 * chain). So two rules adjacent in the table are frequently NOT adjacent in
 * the firewall: an input rule sitting directly above a forward rule is not
 * "before" it in any sense the kernel cares about.
 *
 * A naive move-one-index-up would therefore let somebody press the button,
 * watch the table change, and get a ruleset that behaves identically -- on
 * the one page whose entire premise is that position is meaning. That is a
 * worse failure than no reorder at all, because it looks like it worked.
 *
 * So a move swaps with the nearest rule IN THE SAME CHAIN, however far down
 * the table that is, and there is no move at all at the ends of the chain.
 *
 * # WHY SWAP RATHER THAN SPLICE
 *
 * Exchanging two positions leaves every other rule at exactly the index it
 * had, so no other chain's relative order can change -- which is the
 * property that has to hold and is trivial to see this way. Splicing the
 * rule out and reinserting it preserves that too, but only by an argument
 * about how the intervening indices shift, and this is a firewall.
 *
 * # MOVES ARE NOT APPLIED HERE
 *
 * This returns a new array and a description. The caller sends it through
 * the ordinary render -> check -> commit path with its rollback timer,
 * because a reorder can lock somebody out as easily as a delete can: a drop
 * moved above the rule admitting the panel ends the session that moved it.
 * nftconf.Validate refuses the blanket version of exactly that, and the
 * rollback window covers the rest.
 */

/* moveRule(rules, id, dir)
 *
 * dir is -1 to move earlier (up the table) or +1 to move later.
 *
 * Returns null when there is nothing to do -- the rule is unknown, or it is
 * already first or last within its own chain. Callers use null to decide
 * whether the control is offered at all, so "no move" must be a value rather
 * than a thrown error or a silently unchanged array.
 *
 * On success: { rules, moved, over, chain, dir } where `rules` is a new
 * array, `moved` is the rule that moved and `over` the rule it exchanged
 * places with. Both are returned because the audit note names them, and
 * "reordered the ruleset" tells a future reader nothing about what changed.
 */
export function moveRule(rules, id, dir) {
  if (!Array.isArray(rules) || (dir !== -1 && dir !== 1)) return null;
  const from = rules.findIndex((r) => r && r.id === id);
  if (from < 0) return null;

  const chain = rules[from].chain;
  let to = -1;
  for (let i = from + dir; i >= 0 && i < rules.length; i += dir) {
    if (rules[i] && rules[i].chain === chain) {
      to = i;
      break;
    }
  }
  // Already at the edge of its own chain. Rules of other chains above or
  // below it are not something this rule can move past, because it was
  // never evaluated against them.
  if (to < 0) return null;

  const next = rules.slice();
  next[from] = rules[to];
  next[to] = rules[from];
  return {
    rules: next,
    moved: rules[from],
    over: rules[to],
    chain,
    dir,
  };
}

/* What to call a rule in a sentence.
 *
 * The label is what somebody wrote and the id is what the panel generated,
 * so the label is the better name when there is one -- but ids like
 * `fwd_lan_out` are meaningful too, and a rule with neither still has to be
 * nameable. Truncated because a label may be up to 120 characters (labelRE)
 * and an audit line that long is one nobody reads.
 */
export function ruleName(r) {
  if (!r) return 'a rule';
  const label = (r.label || '').trim();
  if (label) {
    return label.length > 48 ? '\u201c' + label.slice(0, 47) + '\u2026\u201d'
      : '\u201c' + label + '\u201d';
  }
  return r.id || 'a rule';
}

/* describeReorder(base, next) -- the audit note for a whole reordering.
 *
 * `moveNote` described one swap, which was the right note while every
 * press was its own commit. Staging means one commit carries however many
 * presses somebody made, and "moved X above Y" would describe only the
 * last of them -- a note that is accurate about one step and wrong about
 * the change it is attached to.
 *
 * So this compares the two orders and reports the net effect, per chain,
 * in positions: "moved X from position 7 to 3 in the input chain".
 * Positions rather than neighbours because a rule that travelled four
 * places has four neighbours it is now above, and naming one of them
 * describes the move no better than a number does.
 *
 * # WHY THE FURTHEST-MOVED RULE IS THE ONE REPORTED
 *
 * Moves are swaps, so moving one rule up three places also shifts three
 * others down one each: four rules changed position and only one of them
 * was moved by a person. The one with the largest displacement is that
 * one -- the others moved exactly one place each, to make room.
 *
 * A single swap is the tie: both rules moved one place. The one that
 * moved UP is reported, because that is the one somebody pressed an arrow
 * on; the other was displaced by it.
 *
 * Chains are described separately and joined, since a position means
 * nothing without the chain it is a position in.
 */
export function describeReorder(base, next) {
  const byChain = (rules) => {
    const m = new Map();
    for (const r of rules || []) {
      if (!m.has(r.chain)) m.set(r.chain, []);
      m.get(r.chain).push(r);
    }
    return m;
  };
  const before = byChain(base);
  const after = byChain(next);

  const parts = [];
  for (const [chain, rows] of after) {
    const was = new Map((before.get(chain) || []).map((r, i) => [r.id, i]));
    let top = null;
    for (let i = 0; i < rows.length; i++) {
      const from = was.get(rows[i].id);
      if (from === undefined || from === i) continue;
      const delta = Math.abs(from - i);
      const up = i < from;
      if (!top || delta > top.delta || (delta === top.delta && up && !top.up)) {
        top = { rule: rows[i], from, to: i, delta, up };
      }
    }
    if (top) {
      parts.push('moved ' + ruleName(top.rule) + ' from position '
        + (top.from + 1) + ' to ' + (top.to + 1) + ' in the ' + chain + ' chain');
    }
  }
  if (!parts.length) return '';

  /* Bounded to the broker's own limit (MaxNoteLen, 200) rather than left
   * to be refused there. A note that is one character too long would fail
   * the commit with a message about note length, on a ruleset change that
   * is otherwise perfectly good -- the reorder is the point and the
   * sentence describing it is not worth losing it over. */
  const note = parts.join('; ');
  return note.length > 200 ? note.slice(0, 197) + '\u2026' : note;
}

/* chainPositions(rules) -- where each rule sits within its own chain.
 *
 * Returns { index, size } keyed by rule id: `index` is the rule's place
 * among its chain-mates and `size` how many of them there are. A rule can
 * move up when index > 0 and down when index < size - 1, which is the same
 * question moveRule answers by scanning.
 *
 * It exists because the table asked moveRule twice per row to decide
 * whether to draw each arrow, which is a scan of the array per row per
 * direction -- O(n^2) on every poll, for an answer that is one pass.
 *
 * Kept HERE, beside moveRule, rather than inlined in the table: two places
 * computing "can this rule move" from different code is exactly the shape
 * that put the firewall repair out of step with DayZero for twenty
 * versions. reorder-check asserts the two agree for every rule in both
 * directions.
 */
export function chainPositions(rules) {
  const out = new Map();
  const counts = new Map();
  for (const r of rules || []) {
    const n = counts.get(r.chain) || 0;
    out.set(r.id, { index: n });
    counts.set(r.chain, n + 1);
  }
  for (const [id, v] of out) {
    const r = (rules || []).find((x) => x.id === id);
    v.size = counts.get(r.chain);
  }
  return out;
}

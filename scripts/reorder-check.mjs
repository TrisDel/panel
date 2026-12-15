/* Moving a rule changes the ruleset, and changes nothing else.
 *
 * The rules table interleaves chains -- it renders model order, and the
 * model is one flat array holding input, forward and output rules mixed
 * together. The renderer evaluates each chain on its own. So the rule
 * directly above another in the TABLE is often not before it in the
 * FIREWALL, and a move that shifts one array index would sometimes change
 * the picture and nothing else.
 *
 * That failure is silent and looks like success, which is the kind this
 * project keeps being caught by. Hence a check rather than a comment
 * saying "remember chains are interleaved".
 *
 * Exercised directly rather than through the page: ui-smoke can press a
 * button, but asserting the ORDER that came out of it means reaching into
 * a stub DOM for the row sequence, and the thing worth testing is the
 * function, not the table it feeds.
 */
import { moveRule, describeReorder, ruleName, chainPositions } from
  '../modules/fw-linux/ui/reorder.js';

let failed = 0;
function check(what, ok, detail) {
  if (ok) { console.log(`  ok   ${what}`); return; }
  console.error(`  FAIL ${what}`);
  if (detail) console.error(`         ${detail}`);
  failed++;
}

const ids = (rs) => rs.map((r) => r.id).join(',');
const inChain = (rs, c) => rs.filter((r) => r.chain === c).map((r) => r.id).join(',');

/* The shape that matters: two chains interleaved, so a same-chain
 * neighbour is two rows away in the table. A model where the chains
 * happened to be contiguous would pass with a plain index swap and prove
 * nothing. */
const model = () => [
  { id: 'i1', chain: 'input', action: 'accept', label: 'established' },
  { id: 'f1', chain: 'forward', action: 'accept', label: '' },
  { id: 'i2', chain: 'input', action: 'drop', label: 'block the lab' },
  { id: 'f2', chain: 'forward', action: 'accept', label: '' },
  { id: 'i3', chain: 'input', action: 'accept', label: '' },
];

// --- moving past a rule of another chain ---------------------------------

{
  const m = moveRule(model(), 'i2', -1);
  check('a rule moves past the rule of another chain between them',
    m && ids(m.rules) === 'i2,f1,i1,f2,i3',
    m ? `got ${ids(m.rules)}` : 'no move was offered');
  check('and the chain it is in now evaluates it first',
    m && inChain(m.rules, 'input') === 'i2,i1,i3',
    m ? `input chain: ${inChain(m.rules, 'input')}` : '');
  check('while the other chain is left exactly as it was',
    m && inChain(m.rules, 'forward') === 'f1,f2',
    m ? `forward chain: ${inChain(m.rules, 'forward')}` : '');
}

{
  const m = moveRule(model(), 'i1', 1);
  check('moving down finds the same-chain neighbour too',
    m && inChain(m.rules, 'input') === 'i2,i1,i3',
    m ? `input chain: ${inChain(m.rules, 'input')}` : 'no move was offered');
}

// --- the ends of a chain, not the ends of the table ----------------------

{
  // i1 is the first input rule but the first row overall too; f1 is the
  // first forward rule with an input rule above it in the table. The
  // second is the case a table-index implementation gets wrong.
  check('the first rule of a chain cannot move up',
    moveRule(model(), 'i1', -1) === null);
  check('nor can the first rule of a chain with other rows above it',
    moveRule(model(), 'f1', -1) === null,
    'f1 has i1 above it in the table and nothing above it in its chain');
  check('the last rule of a chain cannot move down',
    moveRule(model(), 'i3', 1) === null);
  check('nor can the last rule of a chain with other rows below it',
    moveRule(model(), 'f2', 1) === null,
    'f2 has i3 below it in the table and nothing below it in its chain');
}

// --- nothing is lost -----------------------------------------------------

{
  const before = model();
  const m = moveRule(before, 'i3', -1);
  check('every rule survives a move',
    m && m.rules.length === before.length
      && before.every((r) => m.rules.some((n) => n.id === r.id)),
    m ? `${before.length} in, ${m.rules.length} out` : 'no move');
  check('and the array handed in is not modified',
    ids(before) === 'i1,f1,i2,f2,i3',
    `the caller's array became ${ids(before)}`);
}

{
  const m = moveRule(model(), 'nosuchrule', -1);
  check('an unknown id is no move rather than a crash', m === null);
  const d = moveRule(model(), 'i2', 0);
  check('a direction that is neither up nor down is refused', d === null);
}

// --- the note describes the whole reordering ------------------------------
//
// Not one swap. Moves are staged and committed together, so the note has to
// describe the net change: a note accurate about the last press and wrong
// about the change it is attached to is worse than no note, because it
// reads as a record.

{
  // Three presses on one rule, which is the case the per-swap note got
  // wrong -- it would have described only the third.
  let rs = model();
  for (let i = 0; i < 2; i++) rs = moveRule(rs, 'i3', -1).rules;
  const note = describeReorder(model(), rs);
  check('the note names the rule a person actually moved',
    note.includes('i3'), note);
  check('and reports where it started and ended in its chain',
    note.includes('position 3') && note.includes('to 1'), note);
  check('and says which chain the positions are in',
    note.includes('input chain'), note);
  check('and does not name the rules it merely displaced',
    !note.includes('i1') && !note.includes('i2'), note);
}

{
  // A single swap: both rules moved one place, so displacement cannot
  // break the tie. The one that moved UP is the one somebody pressed.
  const rs = moveRule(model(), 'i2', -1).rules;
  const note = describeReorder(model(), rs);
  check('a single swap reports the rule that moved up',
    note.includes('block the lab'), note);
}

{
  check('an unchanged order produces no note',
    describeReorder(model(), model()) === '');
}

{
  // Two chains reordered in one commit. A position means nothing without
  // the chain it is in, so both have to be named.
  let rs = moveRule(model(), 'i3', -1).rules;
  rs = moveRule(rs, 'f2', -1).rules;
  const note = describeReorder(model(), rs);
  check('both chains appear when both were reordered',
    note.includes('input chain') && note.includes('forward chain'), note);
}

{
  /* The broker refuses a note over 200 characters (MaxNoteLen). A note
   * built from user-written labels can reach that, and losing a perfectly
   * good ruleset change to a message about note length would be absurd --
   * the reorder is the point, the sentence is not. */
  const long = [
    { id: 'a', chain: 'input', label: 'x'.repeat(120) },
    { id: 'b', chain: 'input', label: 'y'.repeat(120) },
    { id: 'c', chain: 'forward', label: 'z'.repeat(120) },
    { id: 'd', chain: 'forward', label: 'w'.repeat(120) },
  ];
  const moved = [long[1], long[0], long[3], long[2]];
  const note = describeReorder(long, moved);
  check('a note built from long labels stays inside the broker limit',
    note.length <= 200, `${note.length} characters`);
}

{
  check('a rule with no label is named by its id',
    ruleName({ id: 'rule_7', label: '' }) === 'rule_7');
  check('a very long label is truncated rather than filling the log',
    ruleName({ id: 'rule_7', label: 'x'.repeat(200) }).length < 60);
}

// --- the table's shortcut agrees with the real thing -----------------------
//
// The table draws an arrow when chainPositions says there is room, and the
// arrow does its work through moveRule. Two pieces of code answering "can
// this rule move" is the shape that left the firewall repair out of step
// with DayZero for twenty versions, so the two are asserted to agree rather
// than assumed to.

{
  const rs = model();
  const pos = chainPositions(rs);
  let agree = true;
  const detail = [];
  for (const r of rs) {
    const at = pos.get(r.id);
    const canUp = at.index > 0;
    const canDown = at.index < at.size - 1;
    if (canUp !== Boolean(moveRule(rs, r.id, -1))) {
      agree = false; detail.push(`${r.id} up: shortcut ${canUp}`);
    }
    if (canDown !== Boolean(moveRule(rs, r.id, 1))) {
      agree = false; detail.push(`${r.id} down: shortcut ${canDown}`);
    }
  }
  check('the arrow the table draws matches the move it would make',
    agree, detail.join('; '));
}

{
  // A chain with exactly one rule: neither arrow. The table would draw
  // both if size were read as a count of all rules rather than of the
  // chain's.
  const one = [
    { id: 'i1', chain: 'input' },
    { id: 'f1', chain: 'forward' },
  ];
  const pos = chainPositions(one);
  check('a rule alone in its chain can move neither way',
    pos.get('f1').index === 0 && pos.get('f1').size === 1
      && moveRule(one, 'f1', -1) === null && moveRule(one, 'f1', 1) === null);
}

console.log(failed
  ? `\n${failed} failure(s)`
  : '\nreorder: a move changes the chain it is in and nothing else');
process.exit(failed ? 1 : 0);

/* The reconciler, exercised directly.
 *
 * Every paint in this panel was clear() then append(), running on a five-second
 * sample -- one strategy, throw it away and build it again. That is the cause
 * of a family of faults each fixed separately: text typed into a search box
 * disappearing, an editor destroyed under somebody using it, rows flickering,
 * the page jumping while somebody reaches for a button.
 *
 * ctx.list() is the answer, and its whole value is the first assertion here: a
 * row still present keeps its element. If that stops being true the helper is
 * an expensive rebuild and every one of those faults comes back, quietly.
 */
function makeNode(tag) {
  const n = {
    tagName: tag, children: [], dataset: {}, textContent: '',
    className: '', classList: { toggle() {}, add() {}, contains: () => false },
    append(...k) { for (const c of k) if (c) this.children.push(c); },
    removeChild(c) { this.children = this.children.filter((x) => x !== c); },
    insertBefore(node, before) {
      this.children = this.children.filter((x) => x !== node);
      const i = before ? this.children.indexOf(before) : this.children.length;
      this.children.splice(i < 0 ? this.children.length : i, 0, node);
    },
    querySelector: () => null,
  };
  return n;
}

const src = (await import('node:fs')).readFileSync(
  new URL('../web/app.js', import.meta.url), 'utf8');
const body = src.slice(src.indexOf('function keyedList('), src.indexOf('function changedFrom('));
const keyedList = new Function('return ' + body.trim())();

let failed = 0;
const check = (name, ok, hint) => {
  console.log((ok ? '  ok   ' : '  FAIL ') + name + (ok || !hint ? '' : `\n         ${hint}`));
  if (!ok) failed++;
};

const key = (x) => x.id;
const render = (x) => { const n = makeNode('div'); n.textContent = x.v; return n; };
const update = (n, x) => { n.textContent = x.v; };

// A row still present keeps its element -- the whole point.
const box = makeNode('div');
keyedList(box, [{ id: 'a', v: 1 }, { id: 'b', v: 2 }], key, render, update);
const firstA = box.children[0];
keyedList(box, [{ id: 'a', v: 9 }, { id: 'b', v: 2 }], key, render, update);
check('a row that is still there keeps its element', box.children[0] === firstA,
  'replacing it is the rebuild this exists to avoid');
check('and its changing text is updated', box.children[0].textContent === 9);

// Gone means gone.
keyedList(box, [{ id: 'b', v: 2 }], key, render, update);
check('a row that left is removed', box.children.length === 1 && box.children[0].dataset.key === 'b');

// New rows appear.
keyedList(box, [{ id: 'b', v: 2 }, { id: 'c', v: 3 }], key, render, update);
check('a new row is created', box.children.length === 2);

// Reordering moves nodes rather than rebuilding them.
const b = box.children[0], c = box.children[1];
keyedList(box, [{ id: 'c', v: 3 }, { id: 'b', v: 2 }], key, render, update);
check('reordering keeps both elements', box.children[0] === c && box.children[1] === b);

// An empty list empties the container.
keyedList(box, [], key, render, update);
check('an empty list removes everything', box.children.length === 0);

console.log(failed ? `\nkeyed list: ${failed} wrong` : '\nkeyed list: rows survive a redraw');
process.exit(failed ? 1 : 0);

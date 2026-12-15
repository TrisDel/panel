/* Diagrams in the manual (1.192.0): a fenced ```diagram block, drawn here as
 * an SVG in the page -- no script, nothing fetched, so it is the same on
 * the website and in a panel's /docs with no internet, and follows the
 * page's light or dark theme through site.css's colours.
 *
 * The boxes are put on a grid the page writes, not laid out by a guess:
 * a diagram comes out as it was drawn, or this refuses it by name. A line
 * that would run through a box, a name not on the grid, a box not
 * described -- each is an error, so a page cannot ship a picture that
 * reads wrong.
 *
 *   ```diagram
 *   caption: Restoring a file from an earlier version
 *   grid:
 *     you     panel     disk
 *     .       windows   .
 *   you: You | on the NAS page
 *   panel [panel]: panel | the NAS page and the installer
 *   disk: `/srv/disk1` | its .snapshots
 *   windows [outside]: Windows | Previous Versions
 *   you -> panel: Restore
 *   panel <-> disk: copied back
 *   windows --> disk: over the share
 *   group This machine: panel disk
 *   ```
 *
 * A box is `id [kind]: title | the line under it`; kind is panel (the
 * accent: what panel itself runs), outside (dashed: the internet, a
 * service elsewhere) or none. A title in backticks is set in mono. A line
 * is `a -> b`, `a <-> b` (both ways) or `a --> b` (dashed: now and then,
 * or over the internet), with words after a colon. A group frames boxes
 * with a name: what is on one machine, at home, away. */

const esc = (s) => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');

// Widths as IBM Plex Sans and Mono set them, near enough to size a box by.
const SANS = { narrow: 'fijlrtI.,:;\'|!()[] ', wide: 'mwMW@%' };
function textWidth(s, size, mono) {
  if (mono) return s.length * size * 0.6;
  let w = 0;
  for (const ch of s) {
    w += SANS.narrow.includes(ch) ? 0.3 : SANS.wide.includes(ch) ? 0.85 : /[A-Z0-9]/.test(ch) ? 0.64 : 0.54;
  }
  return w * size;
}

const KINDS = new Set(['', 'panel', 'outside']);
const TITLE = 14;
const SUB = 12;
const LABEL = 12;
const PADX = 14;
const MINW = 104;
const MARGIN = 6;
const GROUP_PAD = 12;
const GROUP_HEAD = 22;

function parse(src, where) {
  const lines = src.split('\n');
  const d = { caption: '', grid: [], boxes: new Map(), edges: [], groups: [] };
  let i = 0;
  const fail = (msg) => { throw new Error(where + ': diagram: ' + msg); };
  while (i < lines.length) {
    const line = lines[i].replace(/\s+$/, '');
    i++;
    if (!line.trim() || line.trim().startsWith('#')) continue;
    let m;
    if ((m = /^caption:\s*(.+)$/.exec(line))) { d.caption = m[1]; continue; }
    if (/^grid:\s*$/.test(line)) {
      while (i < lines.length && /^\s+\S/.test(lines[i])) d.grid.push(lines[i++].trim().split(/\s+/));
      continue;
    }
    if ((m = /^group ([^:]+):\s*(.+)$/.exec(line))) { d.groups.push({ name: m[1].trim(), ids: m[2].trim().split(/\s+/) }); continue; }
    if ((m = /^([a-z][a-z0-9-]*)\s*(<->|-->|->)\s*([a-z][a-z0-9-]*)\s*(?::\s*(.+))?$/.exec(line))) {
      d.edges.push({ from: m[1], to: m[3], both: m[2] === '<->', dashed: m[2] === '-->', label: m[4] || '' });
      continue;
    }
    if ((m = /^([a-z][a-z0-9-]*)(?:\s*\[([a-z]*)\])?:\s*([^|]+?)\s*(?:\|\s*(.+))?$/.exec(line))) {
      if (d.boxes.has(m[1])) fail('the box "' + m[1] + '" is described twice');
      if (!KINDS.has(m[2] || '')) fail('"' + m[2] + '" is not a kind of box (panel, outside)');
      d.boxes.set(m[1], { id: m[1], kind: m[2] || '', title: m[3], sub: m[4] || '' });
      continue;
    }
    fail('"' + line.trim() + '" is not a line of a diagram');
  }
  if (!d.grid.length) fail('no grid:');
  const cols = Math.max(...d.grid.map((r) => r.length));
  const seen = new Set();
  d.grid.forEach((row, r) => row.forEach((id, c) => {
    if (id === '.') return;
    if (!d.boxes.has(id)) fail('"' + id + '" is on the grid and not described');
    if (seen.has(id)) fail('"' + id + '" is on the grid twice');
    seen.add(id);
    Object.assign(d.boxes.get(id), { r, c });
  }));
  for (const id of d.boxes.keys()) if (!seen.has(id)) fail('"' + id + '" is described and not on the grid');
  for (const e of d.edges) for (const id of [e.from, e.to]) if (!d.boxes.has(id)) fail('a line to "' + id + '", which is no box');
  for (const g of d.groups) for (const id of g.ids) if (!d.boxes.has(id)) fail('the group ' + g.name + ' names "' + id + '", which is no box');
  if (!d.caption) fail('no caption: (it is what a screen reader says, and what the figure is called)');
  d.cols = cols;
  d.rows = d.grid.length;
  return d;
}

const mono = (s) => /^`[^`]+`$/.test(s);
const bare = (s) => (mono(s) ? s.slice(1, -1) : s);

/* Each box's size, each column's and row's, and where everything goes. */
function layout(d, fail) {
  const colW = Array(d.cols).fill(MINW);
  const rowH = Array(d.rows).fill(36);
  for (const b of d.boxes.values()) {
    b.w = Math.ceil(Math.max(textWidth(bare(b.title), TITLE, mono(b.title)) * 1.04, textWidth(bare(b.sub), SUB, mono(b.sub))) + 2 * PADX);
    b.h = b.sub ? 54 : 36;
    colW[b.c] = Math.max(colW[b.c], b.w);
    rowH[b.r] = Math.max(rowH[b.r], b.h);
  }
  // Room between columns and rows for the words on a line, and for a group's frame and name.
  const colGap = Array(Math.max(0, d.cols - 1)).fill(56);
  const rowGap = Array(Math.max(0, d.rows - 1)).fill(52);
  const at = (id) => d.boxes.get(id);
  for (const e of d.edges) {
    const a = at(e.from), b = at(e.to);
    if (!e.label) continue;
    const lw = textWidth(e.label, LABEL) + 30;
    if (a.r === b.r && Math.abs(a.c - b.c) === 1) {
      // A group's frame between the two takes its padding out of the room for the words.
      const c = Math.min(a.c, b.c);
      const framed = d.groups.some((g) => g.ids.includes(a.id) !== g.ids.includes(b.id));
      colGap[c] = Math.max(colGap[c], lw + (framed ? GROUP_PAD : 0));
    }
  }
  const inGroup = (g, id) => g.ids.includes(id);
  for (const g of d.groups) {
    // A frame's edge between two columns or rows needs its padding on one side and air on the other.
    for (let c = 0; c < d.cols - 1; c++) {
      const left = [...d.boxes.values()].some((x) => x.c === c && inGroup(g, x.id));
      const right = [...d.boxes.values()].some((x) => x.c === c + 1 && inGroup(g, x.id));
      if (left !== right) colGap[c] = Math.max(colGap[c], GROUP_PAD + 40);
    }
    for (let r = 0; r < d.rows - 1; r++) {
      const above = [...d.boxes.values()].some((x) => x.r === r && inGroup(g, x.id));
      const below = [...d.boxes.values()].some((x) => x.r === r + 1 && inGroup(g, x.id));
      if (above !== below) rowGap[r] = Math.max(rowGap[r], GROUP_HEAD + GROUP_PAD + 22);
    }
  }
  const top = MARGIN + (d.groups.length ? GROUP_HEAD + GROUP_PAD : 0);
  const left = MARGIN + (d.groups.length ? GROUP_PAD : 0);
  const colX = [];
  let x = left;
  for (let c = 0; c < d.cols; c++) { colX.push(x); x += colW[c] + (colGap[c] || 0); }
  const rowY = [];
  let y = top;
  for (let r = 0; r < d.rows; r++) { rowY.push(y); y += rowH[r] + (rowGap[r] || 0); }
  for (const b of d.boxes.values()) {
    // Centred in its cell, every box of a row as tall as the row.
    b.h = rowH[b.r];
    b.x = colX[b.c] + (colW[b.c] - b.w) / 2;
    b.y = rowY[b.r];
    b.cx = b.x + b.w / 2;
    b.cy = b.y + b.h / 2;
  }
  return { width: x - (colGap[d.cols - 1] || 0) + MARGIN + (d.groups.length ? GROUP_PAD : 0), height: y + MARGIN + (d.groups.length ? GROUP_PAD : 0), colX, colW, rowY, rowH };
}

/* The lines: straight along a row or a column, or one bend. Never through
 * a box: a line that would be is refused, and the grid is to be drawn
 * again. Where several lines meet one side of a box they are spread along
 * it, ordered by where their other ends are, so they do not cross there. */
function route(d, fail) {
  const boxes = [...d.boxes.values()];
  const occupied = (c, r, not) => boxes.some((b) => b.c === c && b.r === r && !not.includes(b.id));
  const clear = (a, b, along) => {
    if (along === 'row') {
      for (let c = Math.min(a.c, b.c) + 1; c < Math.max(a.c, b.c); c++) if (occupied(c, a.r, [])) return false;
    } else {
      for (let r = Math.min(a.r, b.r) + 1; r < Math.max(a.r, b.r); r++) if (occupied(a.c, r, [])) return false;
    }
    return true;
  };
  const ports = new Map(); // "id:side" -> [{ edge, end, key }]
  /* Where a line's end sits along a side: by the column (or row) of its
   * other end, and among those, the one that bends later nearer the
   * corner it bends towards -- so two lines leaving one side never cross. */
  const keyOf = (self, other, side) => {
    if (side === 't' || side === 'b') {
      const dist = Math.abs(other.r - self.r);
      return other.c * 100 + (other.c > self.c ? -dist : other.c < self.c ? dist : 0);
    }
    const dist = Math.abs(other.c - self.c);
    return other.r * 100 + (other.r > self.r ? -dist : other.r < self.r ? dist : 0);
  };
  const port = (id, side, edge, end, _) => {
    const self = d.boxes.get(id);
    const other = d.boxes.get(end === 'p1' ? edge.to : edge.from);
    const key = keyOf(self, other, side);
    const k = id + ':' + side;
    if (!ports.has(k)) ports.set(k, []);
    ports.get(k).push({ edge, end, key });
  };
  for (const e of d.edges) {
    const a = d.boxes.get(e.from), b = d.boxes.get(e.to);
    const name = e.from + ' ' + (e.both ? '<->' : e.dashed ? '-->' : '->') + ' ' + e.to;
    if (a === b) fail('the line ' + name + ' goes nowhere');
    if (a.r === b.r) {
      if (!clear(a, b, 'row')) fail('the line ' + name + ' would run through a box: draw the grid again');
      const right = b.c > a.c;
      e.shape = 'h';
      port(a.id, right ? 'r' : 'l', e, 'p1', b.cy);
      port(b.id, right ? 'l' : 'r', e, 'p2', a.cy);
    } else if (a.c === b.c) {
      if (!clear(a, b, 'col')) fail('the line ' + name + ' would run through a box: draw the grid again');
      const down = b.r > a.r;
      e.shape = 'v';
      port(a.id, down ? 'b' : 't', e, 'p1', b.cx);
      port(b.id, down ? 't' : 'b', e, 'p2', a.cx);
    } else {
      // Along a's row to b's column, then to b; or along a's column first.
      const corner1 = { c: b.c, r: a.r }, corner2 = { c: a.c, r: b.r };
      const ok1 = !occupied(corner1.c, corner1.r, []) && clear(a, corner1, 'row') && clear(corner1, b, 'col');
      const ok2 = !occupied(corner2.c, corner2.r, []) && clear(a, corner2, 'col') && clear(corner2, b, 'row');
      if (ok1) {
        e.shape = 'hv';
        port(a.id, b.c > a.c ? 'r' : 'l', e, 'p1', b.cy);
        port(b.id, b.r > a.r ? 't' : 'b', e, 'p2', a.cx);
      } else if (ok2) {
        e.shape = 'vh';
        port(a.id, b.r > a.r ? 'b' : 't', e, 'p1', b.cx);
        port(b.id, b.c > a.c ? 'l' : 'r', e, 'p2', a.cy);
      } else {
        fail('the line ' + name + ' cannot bend once without running through a box: draw the grid again');
      }
    }
  }
  for (const [k, list] of ports) {
    const [id, side] = k.split(':');
    const b = d.boxes.get(id);
    list.sort((p, q) => p.key - q.key);
    const along = side === 'l' || side === 'r' ? b.h : b.w;
    const span = Math.min(along - 16, (list.length - 1) * 14);
    list.forEach((p, i) => {
      const off = list.length === 1 ? 0 : -span / 2 + (span * i) / (list.length - 1);
      const pt = side === 'l' ? [b.x, b.cy + off] : side === 'r' ? [b.x + b.w, b.cy + off]
        : side === 't' ? [b.cx + off, b.y] : [b.cx + off, b.y + b.h];
      p.edge[p.end] = pt;
    });
  }
  for (const e of d.edges) {
    const [x1, y1] = e.p1, [x2, y2] = e.p2;
    if (e.shape === 'h') { e.pts = [[x1, y1], [x2, y1]]; if (Math.abs(y1 - y2) > 0.5) e.pts = [[x1, (y1 + y2) / 2], [x2, (y1 + y2) / 2]]; }
    else if (e.shape === 'v') { e.pts = [[x1, y1], [x1, y2]]; if (Math.abs(x1 - x2) > 0.5) e.pts = [[(x1 + x2) / 2, y1], [(x1 + x2) / 2, y2]]; }
    else if (e.shape === 'hv') e.pts = [[x1, y1], [x2, y1], [x2, y2]];
    else e.pts = [[x1, y1], [x1, y2], [x2, y2]];
  }
}

const r1 = (n) => Math.round(n * 10) / 10;

function pathOf(pts) {
  if (pts.length === 2) return 'M' + r1(pts[0][0]) + ' ' + r1(pts[0][1]) + 'L' + r1(pts[1][0]) + ' ' + r1(pts[1][1]);
  // One bend, rounded.
  const [a, m, b] = pts;
  const rad = Math.min(10, Math.abs(m[0] - a[0] || m[1] - a[1]) / 2, Math.abs(b[0] - m[0] || b[1] - m[1]) / 2);
  const toward = (p, q, dist) => {
    const len = Math.hypot(q[0] - p[0], q[1] - p[1]) || 1;
    return [p[0] + ((q[0] - p[0]) / len) * dist, p[1] + ((q[1] - p[1]) / len) * dist];
  };
  const s = toward(m, a, rad), t = toward(m, b, rad);
  return 'M' + r1(a[0]) + ' ' + r1(a[1]) + 'L' + r1(s[0]) + ' ' + r1(s[1]) + 'Q' + r1(m[0]) + ' ' + r1(m[1]) + ' ' + r1(t[0]) + ' ' + r1(t[1])
    + 'L' + r1(b[0]) + ' ' + r1(b[1]);
}

/* Where a line's words go: above a level stretch long enough to hold them,
 * else beside a standing one; at its middle, or a little either side of it
 * where the middle would sit on a box, a group's frame or its name, or
 * other words. */
const overlaps = (a, b) => a.x < b.x + b.w && a.x + a.w > b.x && a.y < b.y + b.h && a.y + a.h > b.y;
function labelAt(e, w, obstacles) {
  const segs = [];
  for (let i = 0; i < e.pts.length - 1; i++) {
    const [p, q] = [e.pts[i], e.pts[i + 1]];
    const len = Math.hypot(q[0] - p[0], q[1] - p[1]);
    const level = Math.abs(q[1] - p[1]) < 0.5;
    segs.push({ p, q, len, level, fits: level ? len >= w + 16 : len >= 34 });
  }
  segs.sort((a, b) => (b.fits - a.fits) || (b.level - a.level) || (b.len - a.len));
  const tries = [];
  for (const sg of segs) {
    for (const t of [0.5, 0.38, 0.62, 0.28, 0.72]) {
      const x = sg.p[0] + (sg.q[0] - sg.p[0]) * t, y = sg.p[1] + (sg.q[1] - sg.p[1]) * t;
      if (sg.level) tries.push({ x, y: y - 6, anchor: 'middle', box: { x: x - w / 2, y: y - 18, w, h: 16 } });
      else {
        tries.push({ x: x + 7, y: y + 4, anchor: 'start', box: { x: x + 3, y: y - 8, w, h: 16 } });
        tries.push({ x: x - 7, y: y + 4, anchor: 'end', box: { x: x - 3 - w, y: y - 8, w, h: 16 } });
      }
    }
  }
  return tries.find((c) => !obstacles.some((o) => overlaps(c.box, o))) || tries[0];
}

function textEl(x, y, s, cls, anchor = 'middle') {
  return '<text x="' + r1(x) + '" y="' + r1(y) + '" class="' + cls + (mono(s) ? ' dgmono' : '') + '" text-anchor="' + anchor + '">' + esc(bare(s)) + '</text>';
}

/* A diagram's SVG, in a figure with its caption; n makes its ids unique on the page. */
export function diagram(src, where, n) {
  const fail = (msg) => { throw new Error(where + ': diagram: ' + msg); };
  const d = parse(src, where);
  const L = layout(d, fail);
  route(d, fail);
  const id = 'dg' + n;
  const out = [];
  const frames = [];
  const obstacles = [...d.boxes.values()].map((b) => ({ x: b.x, y: b.y, w: b.w, h: b.h }));
  // Groups first, under everything.
  for (const g of d.groups) {
    const bs = g.ids.map((x) => d.boxes.get(x));
    const x0 = Math.min(...bs.map((b) => L.colX[b.c])) - GROUP_PAD;
    const x1 = Math.max(...bs.map((b) => L.colX[b.c] + L.colW[b.c])) + GROUP_PAD;
    const y0 = Math.min(...bs.map((b) => b.y)) - GROUP_PAD - GROUP_HEAD;
    const y1 = Math.max(...bs.map((b) => b.y + b.h)) + GROUP_PAD;
    for (const other of d.boxes.values()) {
      if (g.ids.includes(other.id)) continue;
      if (other.x < x1 && other.x + other.w > x0 && other.y < y1 && other.y + other.h > y0) {
        fail('the group ' + g.name + ' would frame "' + other.id + '" too: put its boxes together on the grid');
      }
    }
    frames.push({ x: x0, y: y0, w: x1 - x0, h: y1 - y0 });
    // Its edges and its name are in the way of words; its inside is not.
    obstacles.push({ x: x0, y: y0 - 1, w: x1 - x0, h: 2 }, { x: x0, y: y1 - 1, w: x1 - x0, h: 2 },
      { x: x0 - 1, y: y0, w: 2, h: y1 - y0 }, { x: x1 - 1, y: y0, w: 2, h: y1 - y0 },
      { x: x0 + 8, y: y0 + 4, w: textWidth(g.name.toUpperCase(), 11) * 1.15 + 8, h: 16 });
    out.push('<rect class="dggroup" x="' + r1(x0) + '" y="' + r1(y0) + '" width="' + r1(x1 - x0) + '" height="' + r1(y1 - y0) + '" rx="12"/>');
    out.push(textEl(x0 + 12, y0 + 16, g.name, 'dggrouptext', 'start'));
  }
  for (const e of d.edges) {
    out.push('<path class="dgline' + (e.dashed ? ' dgdash' : '') + '" d="' + pathOf(e.pts) + '"'
      + ' marker-end="url(#' + id + 'a)"' + (e.both ? ' marker-start="url(#' + id + 'a)"' : '') + '/>');
  }
  for (const b of d.boxes.values()) {
    out.push('<rect class="dgbox' + (b.kind ? ' dg' + b.kind : '') + '" x="' + r1(b.x) + '" y="' + r1(b.y) + '" width="' + r1(b.w) + '" height="' + r1(b.h) + '" rx="8"/>');
    if (b.sub) {
      out.push(textEl(b.cx, b.cy - 3, b.title, 'dgtitle'));
      out.push(textEl(b.cx, b.cy + 14, b.sub, 'dgsub'));
    } else {
      out.push(textEl(b.cx, b.cy + 5, b.title, 'dgtitle'));
    }
  }
  // The words on lines last, each on a patch of the page's colour so a line does not run through them.
  for (const e of d.edges) {
    if (!e.label) continue;
    const w = textWidth(e.label, LABEL) + 8;
    const at = labelAt(e, w, obstacles);
    obstacles.push(at.box);
    // On a group's ground, the patch under the words is the group's colour.
    const cx = at.box.x + at.box.w / 2, cy = at.box.y + at.box.h / 2;
    const inside = frames.some((f) => cx > f.x && cx < f.x + f.w && cy > f.y && cy < f.y + f.h);
    out.push('<rect class="dglabelbg' + (inside ? ' dgingroup' : '') + '" x="' + r1(at.box.x) + '" y="' + r1(at.box.y) + '" width="' + r1(w) + '" height="16" rx="3"/>');
    out.push(textEl(at.x, at.y, e.label, 'dglabel', at.anchor));
  }
  // In words, for a screen reader: each line, from one box to the other.
  const name = (x) => bare(d.boxes.get(x).title);
  const said = d.edges.map((e) => name(e.from) + (e.both ? ' and ' : ' to ') + name(e.to) + (e.label ? ': ' + e.label : '')).join('. ');
  const W = Math.ceil(L.width), H = Math.ceil(L.height);
  return '<figure class="diagram"><div class="dgscroll"><svg viewBox="0 0 ' + W + ' ' + H + '" width="' + W + '" height="' + H + '"'
    + ' role="img" aria-labelledby="' + id + 't ' + id + 'd" class="dg' + (W > 470 ? ' dgwide' : '') + '">'
    + '<title id="' + id + 't">' + esc(d.caption) + '</title><desc id="' + id + 'd">' + esc(said ? said + '.' : '') + '</desc>'
    + '<defs><marker id="' + id + 'a" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse">'
    + '<path class="dgarrow" d="M0 1L9 5L0 9z"/></marker></defs>'
    + out.join('') + '</svg></div><figcaption>' + esc(d.caption) + '</figcaption></figure>';
}

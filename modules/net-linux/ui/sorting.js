/* New devices, sorted (1.199.0; design/appliances.md, decisions 401-405):
 * nothing new is trusted until somebody says. On the Devices card, above
 * the list, "New -- needs a look": each device found and not yet sorted,
 * with what the panel guesses it is and a place suggested from that --
 * home's, a thing (Isolated), a visitor's (Guest), or blocked -- and one
 * button that sorts them all, as the first look after setup needs. Those
 * left a week go to "Unsorted", quieter, behind a link. */

// PLACES are the places, in the order offered, with their words.
export const PLACES = [
  { id: 'home', words: 'Ours: trusted, at home' },
  { id: 'isolated', words: 'A thing: Isolated' },
  { id: 'guest', words: 'A visitor’s: Guest' },
  { id: 'blocked', words: 'Blocked' },
];

export const placeWords = (id) => (PLACES.find((p) => p.id === id) || { words: '' }).words;

const PERSONAL = /\b(phone|iphone|ipad|android|tablet|laptop|computer|macbook|mac|windows|pc|chromebook|watch)\b/i;
const THINGS = /\b(tv|chromecast|roku|fire ?tv|apple ?tv|shield|sonos|echo|alexa|nest|speaker|camera|doorbell|printer|plug|bulb|light|hue|thermostat|sensor|hub|vacuum|roomba|playstation|ps[345]|xbox|nintendo|console|tesla|charger|appliance|washer|fridge|oven|car)\b/i;
const PERSONAL_KINDS = new Set(['phone', 'tablet', 'laptop', 'computer', 'watch']);
const THING_KINDS = new Set(['tv', 'speaker', 'console', 'camera', 'doorbell', 'printer', 'plug', 'light', 'thermostat',
  'sensor', 'hub', 'appliance', 'car']);

/* suggestPlace is the place to offer first, from the kind given or what
 * the panel guesses: a phone or a laptop is a person's, a TV or a plug a
 * thing; "" when it cannot tell -- chosen, not guessed. */
export function suggestPlace(kindGiven, guess) {
  if (PERSONAL_KINDS.has(kindGiven)) return 'home';
  if (THING_KINDS.has(kindGiven)) return 'isolated';
  const g = String(guess || '');
  if (THINGS.test(g)) return 'isolated';
  if (PERSONAL.test(g)) return 'home';
  return '';
}

/* sortingPart is the block: { node, paint(places, describe) }. describe(mac)
 * is { name, guess, kind } for a device. after() is called once sorted. */
export function sortingPart(ctx, after) {
  const { el, clear } = ctx;
  const node = el('div', { class: 'devsort', hidden: true });
  let showQuiet = false;
  const chosen = new Map(); // what was chosen, kept across repaints until sorted
  let shape = '';
  let said = '';

  const paint = (got, describe) => {
    const all = (got && got.devices) || [];
    const fresh = all.filter((d) => d.state === 'new');
    const quiet = all.filter((d) => d.state === 'unsorted');
    const now = JSON.stringify([fresh.map((d) => d.mac), quiet.map((d) => d.mac), showQuiet, said,
      fresh.concat(quiet).map((d) => JSON.stringify(describe(d.mac)))]);
    if (now === shape) return;
    shape = now;
    clear(node);
    node.hidden = !fresh.length && !quiet.length;
    if (node.hidden) return;
    const listed = fresh.concat(showQuiet ? quiet : []);
    const picks = new Map();
    const rowOf = (d) => {
      const who = describe(d.mac);
      const pick = chosen.has(d.mac) ? chosen.get(d.mac) : suggestPlace(who.kind, who.guess);
      picks.set(d.mac, pick);
      const sel = el('select', { 'aria-label': 'Where ' + (who.name || d.mac) + ' belongs' },
        el('option', { value: '', text: 'Choose…' }),
        ...PLACES.map((p) => el('option', { value: p.id, text: p.words })));
      sel.value = pick;
      sel.addEventListener('change', () => { picks.set(d.mac, sel.value); chosen.set(d.mac, sel.value); });
      return el('div', { class: 'devsortrow', 'data-mac': d.mac },
        el('span', { class: 'grow' },
          el('span', { class: 'devsortname' }, el('span', { class: 'nbadge', text: d.state === 'new' ? 'New' : 'Unsorted' }),
            el('strong', { text: who.name || 'unnamed' })),
          el('span', { class: 'devkind', text: [who.guess, d.last_addr, d.mac].filter(Boolean).join(' · ') })),
        sel);
    };
    const save = async () => {
      const by = {};
      for (const [mac, place] of picks) if (place) (by[place] = by[place] || []).push(mac);
      const problems = [];
      let n = 0;
      for (const [place, macs] of Object.entries(by)) {
        try {
          const out = await ctx.core('/api/device-place', { method: 'POST', body: { macs, place } });
          if (!out || out.ok === false) problems.push((out && out.problem) || 'refused');
          else {
            n += macs.length;
            for (const m of macs) chosen.delete(m);
            if (out.problem) problems.push(out.problem);
          }
        } catch (e) {
          problems.push(e.message);
        }
      }
      said = problems.length ? problems.join('; ') : (n ? '' : 'Choose where each belongs first.');
      shape = '';
      await after();
    };
    const head = fresh.length
      ? (fresh.length === 1 ? 'A new device — needs a look' : fresh.length + ' new devices — need a look')
      : 'Unsorted devices';
    node.append(
      el('div', { class: 'devsorthead' }, el('span', { text: head }), el('span', { class: 'spacer' }),
        quiet.length && fresh.length ? el('button', { type: 'button', class: 'btn quiet', text: showQuiet ? 'Hide the unsorted' : quiet.length + ' unsorted',
          onclick: () => { showQuiet = !showQuiet; shape = ''; paint(got, describe); } }) : ''),
      el('p', { class: 'dim', text: 'Nothing is trusted until you sort it, so say whose each one is. ' + movesWords(got && got.moves) }),
      el('div', { class: 'devsortrows' }, ...listed.map(rowOf)),
      el('div', { class: 'fwactions' },
        ctx.button(listed.length === 1 ? 'Sort it' : 'Sort these ' + listed.length, save, { class: 'primary', busy: 'Sorting…' })),
      said ? el('p', { class: 'dim', role: 'status', text: said }) : '');
  };
  return { node, paint };
}

/* movesWords says where a thing and a visitor's device go: on their
 * network by the access points (1.223.0), or, with none, kept for later. */
export function movesWords(moves) {
  return moves
    ? 'A thing goes on the Isolated network, and a visitor’s on Guest. Your access points move it there under the same Wi-Fi name. Blocked takes away its internet right away.'
    : 'A thing goes on the Isolated network, and a visitor’s on Guest, once panel looks after your access point. Blocked takes away its internet right away.';
}

/* savedWords is what the drawer says once a device is sorted (1.223.0). */
export function savedWords(place, moves) {
  if (moves && (place === 'isolated' || place === 'guest')) return 'Moved. It drops off the Wi-Fi for a few seconds and comes back on its own side.';
  if (moves && place === 'home') return 'Saved. If it was on another side, it drops off the Wi-Fi for a few seconds and comes back home.';
  return 'Saved.';
}

/* placePart is the drawer's "Where it belongs": the place, or New. */
export function placePart(ctx, mac, row, after, moves) {
  const { el } = ctx;
  if (!ctx.can || !ctx.can('core.user.write')) return null;
  const sel = el('select', { class: 'devownersel', 'aria-label': 'Where it belongs' },
    el('option', { value: '', text: row && row.state !== 'sorted' ? 'New: not sorted' : 'Not sorted' }),
    ...PLACES.map((p) => el('option', { value: p.id, text: p.words })));
  sel.value = (row && row.place) || '';
  const said = el('span', { class: 'dim devownersaid', role: 'status' });
  sel.addEventListener('change', async () => {
    sel.disabled = true;
    try {
      const out = await ctx.core('/api/device-place', { method: 'POST', body: { macs: [mac], place: sel.value } });
      if (!out || out.ok === false) throw new Error((out && out.problem) || 'refused');
      said.textContent = out.problem || savedWords(sel.value, moves);
      await after();
    } catch (e) {
      said.textContent = e.message;
    }
    sel.disabled = false;
  });
  const why = row && row.why && row.why !== 'given' ? el('span', { class: 'dim devownersaid', text: row.why === 'on Guest' ? 'It joined Guest.' : 'It belongs to a person.' }) : '';
  return el('div', { class: 'devowner' }, el('label', { class: 'devlabel', text: 'Where it belongs' }), sel, why, said);
}

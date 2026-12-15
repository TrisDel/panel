/* panel -- how a device on the LAN is labelled, the rule the Network and DHCP
 * pages copy. (Home's Busiest devices card is built on the machine since
 * 1.99.0, by internal/homecards, which is held to the same cases.)
 *
 * Its own file, like rolling.js, so scripts/devices-check.mjs can import and
 * RUN it. It lived in app.js with a comment saying it had been exported so it
 * could be tested -- and app.js touches `window` as it loads, so node cannot
 * import it, and nothing ever did test it. Moved at 1.91.10.
 */

/* deviceLabel is the line the panel shows for what a device probably is
 * (internal/devid): "Linux machine · Raspberry Pi Trading".
 *
 * The Network and DHCP pages carry their own copy, as `deviceLine`, because a
 * module's page is loaded from its own directory. devices-check.mjs runs all
 * three over the same cases, so they cannot drift apart unnoticed.
 */
export function deviceLabel(d) {
  const parts = [];
  if (d && d.kind) parts.push(d.kind);
  // Not the maker twice (1.91.9): "Raspberry Pi · Raspberry Pi Trading".
  const makerWord = d && d.maker ? d.maker.split(' ')[0].toLowerCase() : '';
  const named = makerWord && d.kind && d.kind.toLowerCase().includes(makerWord);
  if (d && d.maker && !named) parts.push(d.maker);
  else if (d && d.private_mac) parts.push('private address');
  const why = !d ? [] : [
    d.kind ? 'Guessed from ' + d.kind_basis + '.' : '',
    d.maker ? 'Maker from its hardware address.' : '',
    d.private_mac ? 'It uses a random hardware address, which names no maker.' : '',
  ];
  return { text: parts.join(' · '), why: why.filter(Boolean).join(' ') };
}

/* pickAddress is the one address a row shows.
 *
 * IPv4 first, and a REAL one: not 169.254/16. A device that once gave
 * itself a link-local address keeps it beside its lease, and the Home page
 * showed the operator's test device as 169.254.12.107 rather than
 * 192.168.50.165 because that one happened to come first (1.91.10). A
 * link-local address is still shown when it is all there is.
 */
export function pickAddress(addresses) {
  const addrs = Array.isArray(addresses) ? addresses : [];
  const v4 = addrs.filter((a) => a.family === 'inet');
  const real = v4.find((a) => !String(a.addr || '').startsWith('169.254.'));
  const pick = real || v4[0] || addrs[0];
  return (pick && pick.addr) || '';
}

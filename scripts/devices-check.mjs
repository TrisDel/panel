/* How a device is labelled, run on real payloads (1.91.10). The Busiest
 * devices card is built on the machine since 1.99.0 (internal/homecards,
 * clients_test.go holds it to these cases); what is left here is the rule
 * the Network and DHCP pages copy, and that the copies agree.
 *
 * busiestRows had been exported from app.js "so it can be tested" and was
 * never tested: app.js cannot be imported outside a browser. It now lives in
 * web/devices.js, and this runs it.
 *
 * The first payload is the operator's, from the 1.91.9 screenshot: a test
 * device holding its lease AND the 169.254 address dhcpcd gave itself on a
 * first attempt, listed first -- which the card showed instead of the lease.
 */
import { readFileSync } from 'node:fs';
import { deviceLabel, pickAddress } from '../web/devices.js';

let failed = 0;
const check = (name, ok, got) => {
  console.log((ok ? '  ok   ' : '  FAIL ') + name + (ok ? '' : `\n         got: ${JSON.stringify(got)}`));
  if (!ok) failed++;
};

const pi = {
  mac: 'dc:a6:32:12:34:56',
  addresses: [
    { addr: '169.254.12.107', family: 'inet', interface: 'enp2s0', state: 'STALE' },
    { addr: '192.168.50.165', family: 'inet', interface: 'enp2s0', state: 'REACHABLE' },
  ],
  bytes_in: 0, bytes_out: 0,
  device: { maker: 'Raspberry Pi Trading', kind: 'Linux machine', kind_basis: 'how it asks for an address' },
};
const label = deviceLabel(pi.device);
check('an unnamed device carries what it probably is',
  label.text === 'Linux machine · Raspberry Pi Trading' && /Guessed from/.test(label.why), label);
check('the lease is shown, not the self-assigned address', pickAddress(pi.addresses) === '192.168.50.165',
  pickAddress(pi.addresses));

check('a link-local address is shown when it is all there is',
  pickAddress([{ addr: '169.254.1.2', family: 'inet' }]) === '169.254.1.2');
check('an IPv6-only device shows its IPv6 address',
  pickAddress([{ addr: 'fe80::1', family: 'inet6' }]) === 'fe80::1');
check('no addresses is empty, not a crash', pickAddress(undefined) === '');

/* THE COPIES AGREE. The Network page carries the label rule as
 * `deviceLine(node, d)`, because a module's page loads from its own
 * directory (the old DHCP page's copy went with it at 1.176.0). It is
 * lifted out of its file and run on the same cases as deviceLabel; any
 * difference is a page saying something the others do not. */
const cases = [
  { kind: 'Raspberry Pi', kind_basis: 'x', maker: 'Raspberry Pi Trading' },
  { kind: 'Linux machine', kind_basis: 'y', maker: 'Raspberry Pi Trading' },
  { kind: 'QEMU/KVM virtual interface', kind_basis: 'z', private_mac: true },
  { private_mac: true },
  { maker: 'Samsung' },
  undefined,
];
/* The Network page's is in devices.js since 1.124.0 (its Devices card). */
for (const [id, file] of [['net-linux', 'devices.js']]) {
  const src = readFileSync(new URL(`../modules/${id}/ui/${file}`, import.meta.url), 'utf8');
  const m = src.match(/const deviceLine = (\(node, d\) => \{[\s\S]*?\n\s*\});/);
  if (!m) {
    check(`${id}: has a deviceLine to compare`, false, 'not found');
    continue;
  }
  const deviceLine = (0, eval)(`(${m[1]})`);
  const bad = cases.filter((d) => {
    const node = { textContent: '', title: '', hidden: false };
    deviceLine(node, d);
    const want = deviceLabel(d);
    return node.textContent !== want.text || node.title !== want.why || node.hidden !== !want.text;
  });
  check(`${id}: its device line says what the Home page says`, bad.length === 0, bad);
}

console.log(failed ? `\ndevices: ${failed} wrong` : '\ndevices: the Clients card shows the right address and what each device is');
process.exit(failed ? 1 : 0);

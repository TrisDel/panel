// Every panel.conf key the daemons read is in panel.conf(5), and every key
// panel.conf(5) names is read (1.145.8; HANDOVER, open item 11).
//
// At 1.91.2, fifteen keys were read and documented nowhere; by 1.145.7 it
// was thirty-nine, and panel.conf(5) described `master_pledge`, which
// nothing read. Keys are read as c.Str("key", ...) and its kin on the
// *conf.Conf every daemon calls c; two places pass a key through a variable
// -- the broker's table of state directories, and dnsmasqSwitch(c, "key")
// -- and are read here too. A read with a key this cannot see (c.Str(k...))
// anywhere else fails, so a key cannot be added out of its sight.
import { readFileSync, readdirSync, statSync } from 'node:fs';
import { join } from 'node:path';

const root = new URL('..', import.meta.url).pathname;
const goFiles = [];
(function walk(dir) {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) {
      if (name !== 'node_modules' && name !== 'bin' && !name.startsWith('.')) walk(p);
    } else if (name.endsWith('.go') && !name.endsWith('_test.go')) goFiles.push(p);
  }
})(join(root, 'cmd'));
(function walk(dir) {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) walk(p);
    else if (name.endsWith('.go') && !name.endsWith('_test.go')) goFiles.push(p);
  }
})(join(root, 'internal'));

const read = new Map(); // key -> first file:line
// panel-relay's own keys (1.151.0), in its own file and panel-relay(8).
const relayRead = new Map();
const hidden = [];
// The two places a key goes through a variable, by file and the text that says so.
const indirect = [
  { file: 'cmd/panel-brokerd/main.go', text: 'c.Str(k.key, k.def)' },
  { file: 'cmd/panel-brokerd/main.go', text: 'c.List(key)' },
  { file: 'internal/conf/conf.go', text: 'c.Str(key, "")' },
];
for (const f of goFiles) {
  const rel = f.slice(root.length);
  const lines = readFileSync(f, 'utf8').split('\n');
  lines.forEach((line, i) => {
    for (const m of line.matchAll(/\bc\.(Str|MustStr|Bool|Int|Dur|List)\("([a-z0-9_]+)"/g)) {
      const into = rel.startsWith('cmd/panel-relay/') ? relayRead : read;
      if (!into.has(m[2])) into.set(m[2], rel + ':' + (i + 1));
    }
    for (const m of line.matchAll(/\bc\.(Str|MustStr|Bool|Int|Dur|List)\(([^")][^,)]*)/g)) {
      if (!indirect.some((x) => x.file === rel && line.includes(x.text))) hidden.push(rel + ':' + (i + 1) + ': ' + m[0]);
    }
    if (rel === 'cmd/panel-brokerd/main.go') {
      for (const m of line.matchAll(/\{"([a-z0-9_]+)", "\//g)) if (!read.has(m[1])) read.set(m[1], rel + ':' + (i + 1));
      for (const m of line.matchAll(/dnsmasqSwitch\(c, "([a-z0-9_]+)"/g)) if (!read.has(m[1])) read.set(m[1], rel + ':' + (i + 1));
    }
  });
}

const keysOf = (file) => {
  const out = new Set();
  for (const line of readFileSync(join(root, file), 'utf8').split('\n')) {
    if (!line.startsWith('.It Ic ')) continue;
    for (const m of line.matchAll(/\bIc ([a-z0-9_]+)/g)) out.add(m[1]);
  }
  return out;
};
const documented = keysOf('man/panel.conf.5');
const relayDocumented = keysOf('man/panel-relay.8');

let failed = 0;
const say = (ok, what, detail) => {
  console.log((ok ? '  ok   ' : '  FAIL ') + what + (ok || !detail ? '' : ': ' + detail));
  if (!ok) failed++;
};
const undocumented = [...read.keys()].filter((k) => !documented.has(k)).sort();
const unread = [...documented].filter((k) => !read.has(k)).sort();
say(read.size > 80, `the keys the daemons read were found (${read.size})`);
say(!undocumented.length, 'every key read is in panel.conf(5)', undocumented.map((k) => k + ' (' + read.get(k) + ')').join(', '));
say(!unread.length, 'every key panel.conf(5) names is read', unread.join(', '));
say(relayRead.size >= 8, `panel-relay's keys were found (${relayRead.size})`);
say(![...relayRead.keys()].some((k) => !relayDocumented.has(k)), 'every key panel-relay reads is in panel-relay(8)',
  [...relayRead.keys()].filter((k) => !relayDocumented.has(k)).join(', '));
say(![...relayDocumented].some((k) => !relayRead.has(k)), 'every key panel-relay(8) names is read',
  [...relayDocumented].filter((k) => !relayRead.has(k)).join(', '));
say(!hidden.length, 'no key is read through a variable this cannot see', hidden.join('; '));
console.log(failed ? `\nconf keys: ${failed} wrong` : '\nconf keys: panel.conf(5) and the code agree');
process.exit(failed ? 1 : 0);

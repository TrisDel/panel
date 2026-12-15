/* The Firewall page's words (1.162.0; design/appliances.md, decisions 254,
 * 260 and 273-274): the sentence at the top, a rule as a line a person
 * reads, a port forward the same. Pure, so ui-smoke can say each one. */

const num = (n) => Number(n || 0).toLocaleString('en-GB');

/* What each part of the firewall is called on the new page. */
export function chainWords(c) {
  return { input: 'Reaching this machine', forward: 'Passing through', output: 'Leaving this machine' }[c] || c;
}

/* And what happens to what no rule matches there. */
export function policyWords(c, model) {
  if (c === 'forward') {
    return (model && model.forward_policy) === 'accept' ? 'anything no rule matches is let through' : 'anything no rule matches is dropped';
  }
  if (c === 'output') return 'anything no rule matches is let out';
  return 'anything no rule matches is dropped';
}

const portWords = (proto, port) => {
  const p = (proto || '').toUpperCase();
  if (port) return (p || 'port') + ' ' + port;
  return p;
};

/* ruleWords is a rule as two lines: what it does ("Allow \u00b7 the panel,
 * from the LAN"), and the facts ("on eth1 \u00b7 TCP 443 \u00b7 from
 * 10.0.0.0/8"). A rule without a note is named by its facts, and the second
 * line then says only what the first did not. */
export function ruleWords(r) {
  const verb = r.action === 'drop' ? 'Block' : 'Allow';
  const where = r.in ? 'on ' + r.in : r.out ? 'out on ' + r.out : '';
  const what = r.established ? 'replies to connections already open' : portWords(r.proto, r.port);
  const facts = [where, what, r.from ? 'from ' + r.from : '', r.to ? 'to ' + r.to : ''].filter(Boolean);
  const label = (r.label || '').trim();
  if (label) return { title: verb + ' \u00b7 ' + label, facts: facts.join(' \u00b7 ') };
  if (!facts.length) return { title: verb + ' \u00b7 everything', facts: '' };
  return { title: verb + ' \u00b7 ' + facts.join(' \u00b7 '), facts: '' };
}

/* hitWords: "1,204 hits", "1 hit", "no hits yet"; '' when not counted. */
export function hitWords(hits, id) {
  if (!hits || hits[id] === undefined) return '';
  const n = Number(hits[id]);
  return n === 0 ? 'no hits yet' : num(n) + (n === 1 ? ' hit' : ' hits');
}

/* forwardWords: "TCP 443 \u2192 10.0.0.14:8443", and "arriving on eth0 \u00b7
 * the NAS". */
export function forwardWords(n) {
  const dest = n.to_port && n.to_port !== n.port ? n.to + ':' + n.to_port : n.to;
  return {
    title: portWords(n.proto, n.port) + ' \u2192 ' + (dest || '?'),
    facts: [n.in ? 'arriving on ' + n.in : 'arriving on any connection', (n.label || '').trim()].filter(Boolean).join(' \u00b7 '),
  };
}

export const forwardsOf = (model) => ((model && model.nat) || []).filter((n) => n.kind === 'forward');

/* fwSentence says how the firewall is, in words: whether it is on, what
 * comes in from outside, and how many devices are kept from something. */
export function fwSentence(s) {
  if (!s) return 'Reading the firewall\u2026';
  if (s.unavailable) return 'The firewall couldn’t be read.';
  if (s.loaded === false) return 'No firewall is loaded, so every packet gets through.';
  const out = [];
  if (s.mode === 'host') {
    out.push('On. This machine isn’t a router, so it only protects itself. It drops anything coming in, unless a rule lets it in.');
  } else {
    const fwd = forwardsOf(s.model).length;
    if (s.model && s.model.forward_policy === 'accept') out.push('On. Passing through is let through unless a rule blocks it.');
    else if (fwd) out.push('On. From the internet only ' + (fwd === 1 ? 'one forwarded port comes' : fwd + ' forwarded ports come') + ' in.');
    else out.push('On. Nothing from the internet comes in unless the house asked for it.');
  }
  const devices = new Set((s.blocked || []).map((b) => b.mac)).size;
  if (devices) out.push((devices === 1 ? 'One device is' : devices + ' devices are') + ' kept away from something.');
  return out.join(' ');
}

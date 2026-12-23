#!/usr/bin/env node
/* domains.mjs: panel's copy of the open domain list (1.230.0).
 *
 *   node scripts/domains.mjs ~/src/domain-list-community
 *
 * Reads a checkout of v2fly/domain-list-community (MIT) and writes
 * internal/purpose/domains.txt, which panel carries in its binary: the
 * list goes out with each release, signed with it. Run it before a
 * release, from a fresh pull.
 *
 * What it keeps: each service's own list ("huawei", "openai"), with the
 * group it falls in by the list's categories ("category-games" makes a
 * game). Not kept: whole top-level domains, country catch-alls
 * (geolocation-*, tld-*, "cn"), registry lists, keyword and regexp
 * rules -- a name has to be a name. The categories' own direct names
 * (appsflyersdk.com in category-ads) are kept without a service name.
 *
 * domains.txt: a header of # lines, then one line per service and group,
 *   group <TAB> name <TAB> names
 * names separated by spaces, "=" before a name that counts only exactly.
 */
import fs from 'node:fs';
import path from 'node:path';
import { execFileSync } from 'node:child_process';

const src = process.argv[2];
if (!src || !fs.existsSync(path.join(src, 'data'))) {
  console.error('usage: node scripts/domains.mjs <domain-list-community checkout>');
  process.exit(2);
}
const out = process.argv[3] || new URL('../internal/purpose/domains.txt', import.meta.url).pathname;
const dataDir = path.join(src, 'data');
const lists = new Map(); // name -> [{kind, value, attrs}]
for (const f of fs.readdirSync(dataDir)) {
  const rules = [];
  for (let line of fs.readFileSync(path.join(dataDir, f), 'utf8').split('\n')) {
    line = line.replace(/#.*/, '').trim();
    if (!line) continue;
    const words = line.split(/\s+/);
    const attrs = words.slice(1).filter((w) => w.startsWith('@')).map((w) => w.slice(1));
    let [kind, ...rest] = words[0].split(':');
    let value = rest.join(':');
    if (!value) { value = kind; kind = 'domain'; }
    rules.push({ kind, value: value.toLowerCase().replace(/\.$/, ''), attrs });
  }
  lists.set(f, rules);
}

// Not services: whole countries, top-level domains, registries.
const skip = (n) => /^(tld-|geolocation-)/.test(n) || /registry|-tld|^cn$|^private$|^gfw$|^greatfire$/.test(n);

/* Categories to groups, the first that fits. A rule marked @ads is an ad
 * or tracker, @telemetry a report to the maker, whatever its list. */
const categoryGroups = [
  [/^category-ads/, 'ads'],
  [/^category-telemetry$/, 'reports'],
  [/^category-vpnservices$/, 'vpn'],
  [/^category-(games|game-platforms-download|enhance-gaming|flight-simulator)/, 'games'],
  [/^category-(communication|voip)$/, 'calls'],
  [/^category-(social-media|forums)/, 'social'],
  [/^category-(finance|bank|ecommerce|payment|shopping|retail|securities|bourse|insurance)/, 'shopping'],
  [/^category-ntp/, 'system'],
  [/^category-(cdn|antivirus|ip-geo-detect|speedtest)/, 'background'],
  [/^category-(media|news|tech-media)/, 'reading'],
];
const groupOf = (cat) => (categoryGroups.find(([re]) => re.test(cat)) || [])[1];
const rank = ['ads', 'reports', 'vpn', 'games', 'calls', 'social', 'shopping', 'system', 'background', 'reading'];

/* membership: list -> {group: attr or ''} from each category, through
 * categories including categories. A partial include (include:x @ads)
 * makes only x's rules with that mark the category's. */
const member = new Map();
function walk(cat, group, seen, onlyAttr) {
  if (seen.has(cat)) return;
  seen.add(cat);
  for (const r of lists.get(cat) || []) {
    if (r.kind !== 'include') continue;
    const attr = r.attrs[0] || onlyAttr || '';
    if (r.value.startsWith('category-')) { walk(r.value, groupOf(r.value) || group, seen, attr); continue; }
    if (!member.has(r.value)) member.set(r.value, []);
    member.get(r.value).push({ group, attr });
    // A service including another (huawei: huawei-dev) brings it along.
    walk(r.value, group, seen, attr);
  }
}
for (const cat of [...lists.keys()].filter((n) => n.startsWith('category-')).sort()) {
  const g = groupOf(cat);
  if (g) walk(cat, g, new Set(), '');
}

/* By hand, where the categories don't say: phone and computer makers
 * whose phones and computers call home, and the certificate makers every
 * device asks. Not every company: GitHub or Google is somebody browsing. */
const byHand = {
  apple: 'background', microsoft: 'background', samsung: 'background', googlefcm: 'background',
  amazon: 'browsing', aws: 'background', azure: 'background',
  huawei: 'background', 'huawei-dev': 'background', huaweicloud: 'background', xiaomi: 'background',
  oppo: 'background', vivo: 'background', oneplus: 'background', honor: 'background', realme: 'background',
  meizu: 'background', lenovo: 'background', letsencrypt: 'background', digicert: 'background',
  sectigo: 'background', globalsign: 'background', mozilla: 'background', sentry: 'reports',
};

function groupFor(list, attrs) {
  if (attrs.includes('ads')) return 'ads';
  if (attrs.includes('telemetry')) return 'reports';
  if (byHand[list]) return byHand[list];
  const ms = (member.get(list) || []).filter((m) => !m.attr || attrs.includes(m.attr));
  ms.sort((a, b) => rank.indexOf(a.group) - rank.indexOf(b.group));
  return ms.length ? ms[0].group : 'browsing';
}

// The names people know these by, where the list's own name won't do.
const names = {
  'apple': 'Apple', 'aws': 'Amazon Web Services', 'openai': 'OpenAI', 'googlefcm': 'Google push messages',
  'bytedance': 'ByteDance', 'tiktok': 'TikTok', 'paypal': 'PayPal', 'github': 'GitHub', 'gitlab': 'GitLab',
  'letsencrypt': "Let's Encrypt", 'icloud': 'iCloud', 'linkedin': 'LinkedIn', 'youtube': 'YouTube',
  'whatsapp': 'WhatsApp', 'mullvad': 'Mullvad', 'nordvpn': 'NordVPN', 'expressvpn': 'ExpressVPN',
  'protonvpn': 'Proton VPN', 'duckduckgo': 'DuckDuckGo', 'ebay': 'eBay', 'hsbc': 'HSBC', 'ibkr': 'Interactive Brokers',
  'xiaomi': 'Xiaomi', 'huawei': 'Huawei', 'huaweicloud': 'Huawei Cloud', 'huawei-dev': 'Huawei',
  'microsoft': 'Microsoft', 'samsung': 'Samsung', 'onedrive': 'OneDrive', 'playstation': 'PlayStation',
  'ea': 'EA', 'bbc': 'BBC', 'nytimes': 'The New York Times', 'cnn': 'CNN', 'ap': 'AP', 'afp': 'AFP',
  'deepl': 'DeepL', 'anthropic': 'Anthropic', 'mozilla': 'Mozilla', 'brave': 'Brave', 'jsdelivr': 'jsDelivr',
  'cdn77': 'CDN77', 'vk': 'VK', 'qq': 'QQ', 'imdb': 'IMDb', 'ikea': 'IKEA', 'bmw': 'BMW', 'hp': 'HP', 'lg': 'LG',
  'tp-link': 'TP-Link', 'amd': 'AMD', 'nvidia': 'NVIDIA', 'ibm': 'IBM', 'asus': 'ASUS', 'msi': 'MSI',
};
function nice(list) {
  if (names[list]) return names[list];
  return list.replace(/-!?cn$/, '').split('-').map((w) => w.length <= 2 ? w.toUpperCase() : w[0].toUpperCase() + w.slice(1)).join(' ');
}

const out_ = new Map(); // "group\tname" -> Set
const where = new Map(); // a name -> the list that says it, the most specific
for (const [list, rules] of lists) {
  if (skip(list)) continue;
  const isCat = list.startsWith('category-');
  const own = rules.filter((r) => r.kind === 'domain' || r.kind === 'full');
  for (const r of own) {
    if (!r.value.includes('.') || /[^a-z0-9.\-]/.test(r.value)) continue; // a whole TLD, or not a name
    const key = (r.kind === 'full' ? '=' : '') + r.value;
    const group = isCat ? (r.attrs.includes('ads') ? 'ads' : groupOf(list) || null) : groupFor(list, r.attrs);
    if (!group) continue;
    const name = isCat ? '' : nice(list);
    const prev = where.get(key);
    // A service's own list beats a category; a smaller list beats a bigger one.
    const size = isCat ? 1e9 : own.length;
    if (prev && prev.size <= size) continue;
    where.set(key, { size, line: group + '\t' + name });
  }
}
for (const [key, { line }] of where) {
  if (!out_.has(line)) out_.set(line, []);
  out_.get(line).push(key);
}
let rev = 'unknown', date = '';
try {
  rev = execFileSync('git', ['-C', src, 'log', '-1', '--format=%h'], { encoding: 'utf8' }).trim();
  date = execFileSync('git', ['-C', src, 'log', '-1', '--format=%cs'], { encoding: 'utf8' }).trim();
} catch { /* not a git checkout */ }
const lines = [...out_].sort(([a], [b]) => a.localeCompare(b)).map(([l, ks]) => l + '\t' + ks.sort().join(' '));
const head = [
  '# panel\'s copy of the open domain list: v2fly/domain-list-community ' + rev + ' ' + date,
  '# https://github.com/v2fly/domain-list-community, MIT License, Copyright (c) 2018-2019 V2Ray.',
  '# Made by scripts/domains.mjs: group, service, names ("=" counts only exactly). Do not edit by hand.',
];
fs.writeFileSync(out, head.concat(lines).join('\n') + '\n');
console.log(`${out}: ${where.size} names, ${lines.length} services, from ${rev}`);

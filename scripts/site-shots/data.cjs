/* What the faked API answers, for the site's screenshots (shots.cjs). The
 * shapes are the API's own; a page that changes what it reads needs this
 * changed with it, or its picture shows it empty. */
const fs = require('fs');
const path = require('path');
const ROOT = path.resolve(__dirname, '../..');
const NOW = Date.parse('2026-10-24T14:25:00+02:00');
const VERSION = fs.readFileSync(ROOT + '/Makefile', 'utf8').match(/^VERSION = (.*)$/m)[1];

const man = (id) => JSON.parse(fs.readFileSync(ROOT + '/etc/module-' + id + '.json', 'utf8'));
const on = ['net', 'sys', 'router', 'fw', 'dhcp', 'dns', 'vpn', 'nas', 'apps', 'containers', 'wifi', 'ap'];
const modules = on.map((id) => Object.assign(man(id), { available: true, enabled: true, why: 'chosen' }));

const iso = (ms) => new Date(ms).toISOString();

const decl = (key, d) => ({ key, module: key.split('/')[0], ...d });
const GARAGE_FP = '7c41e09ab25d3f68' + '0d9e2b17c6a4f835e1b0d27a9c64f3e8b5a0172d9ce34b6f';
const GARAGE = 'peer:' + GARAGE_FP.slice(0, 16) + '/';
const catalog = [
  decl('net/traffic', { id: 'traffic', type: 'chart', title: 'Traffic', default: true, every: 0.5, wide: true, perm: 'net.access',
    ranges: ['1h', '24h', '30d'], history: '/api/net-history', option: { name: 'interface', label: 'Which interface to chart' } }),
  decl('net/internet', { id: 'internet', type: 'status', title: 'Internet', every: 20, perm: 'net.access' }),
  decl('core/clients', { id: 'clients', type: 'gauge', title: 'Clients', default: true, every: 2, perm: 'net.access' }),
  decl('nas/disks', { id: 'disks', type: 'status', title: 'Disks', default: true, every: 60, perm: 'nas.access' }),
  decl('nas/shares', { id: 'shares', type: 'list', title: 'Shares', every: 30, perm: 'nas.access' }),
  decl('apps/apps', { id: 'apps', type: 'status', title: 'Apps', every: 30, perm: 'apps.access' }),
  decl('core/activity', { id: 'activity', type: 'list', title: 'Activity', default: true, every: 60, wide: true, perm: 'core.activity.read' }),
  /* Another panel (1.232.0): garage, a NAS that keeps the backups, sharing
   * accounts with this one -- its card on Home, under the tiles. */
  { key: GARAGE + 'panel', module: 'peer', panel: 'garage', id: 'panel', type: 'status', title: 'garage', link: 'panels', default: true, every: 60, perm: 'core.fleet.read' },
  { key: GARAGE + 'nas/disks', module: 'peer', panel: 'garage', id: 'disks', type: 'status', title: 'garage \u00b7 Disks', every: 60, perm: 'core.fleet.read' },
];
const ago = (min) => iso(NOW - min * 60e3);
const homeCards = {
  'net/internet': { type: 'status', level: 'good', status: { text: 'Up' } },
  'core/clients': { type: 'gauge', level: 'good', gauge: { ring: { pct: 82, center: '23', label: 'online', keys: [{ swatch: 'a', label: 'Known', value: '21' }] } } },
  'nas/disks': { type: 'status', level: 'good', status: { text: 'Both disks are well' }, facts: { disks: 2, mirrors: 2, free: 1.32e12, bytes: 1.96e12 } },
  'nas/shares': { type: 'list', level: 'good', facts: { shares: 4, people: 2 }, list: { rows: [{ name: 'Anna', detail: 'Photos' }, { name: 'Ben', detail: 'Films' }] } },
  'apps/apps': { type: 'status', level: 'good', status: { text: '3 running' }, facts: { installed: 3, running: 3 } },
  [GARAGE + 'panel']: { type: 'status', level: 'good', status: { text: 'Everything is working' } },
  [GARAGE + 'nas/disks']: { type: 'status', level: 'good', status: { text: 'The disk is well' }, facts: { disks: 1, free: 2.31e12, bytes: 3.6e12 } },
  'core/activity': { type: 'list', level: 'good', list: { rows: [
    { name: 'Anna’s iPhone came home', when: ago(12), link: 'm/net' },
    { name: 'Mila paused by the schedule until 7:00', when: ago(48), link: 'household' },
    { name: 'A new device joined: Samsung TV', when: ago(95), link: 'm/net' },
    { name: 'The monthly check of Films found nothing wrong', when: ago(310), link: 'm/nas' },
    { name: 'Jellyfin updated to 10.11.2 and kept', when: ago(420), link: 'm/apps' },
  ] } },
};
// A minute of traffic, a reading a second, as the stream brings them.
function trafficAt(i) {
  const t = i / 60;
  const down = 21e6 + 9e6 * Math.sin(t * 7.1) + 6e6 * Math.sin(t * 23.3 + 1) + (i > 38 && i < 47 ? 14e6 : 0);
  const up = 1.6e6 + 0.7e6 * Math.sin(t * 11 + 2);
  return { type: 'chart', level: 'good', chart: { unit: 'bps', series: ['download', 'upload'], at: (NOW - (60 - i) * 1000) / 1000 + 2.5,
    values: { eth0: [Math.max(1e6, down), up] }, default: 'eth0', choices: ['eth0', 'eth1'] } };
}
const people = [
  { id: 1, name: 'Robin', you: true, home: true }, { id: 2, name: 'Anna', home: true }, { id: 3, name: 'Mila', home: true }, { id: 4, name: 'Daan', home: false },
];
function events() {
  let body = 'retry: 600000\n\n';
  for (let i = 0; i <= 60; i++) body += 'event: home.cards\ndata: ' + JSON.stringify({ data: { cards: { 'net/traffic': trafficAt(i) } } }) + '\n\n';
  return body;
}

// The Network page: what each device is doing, by what it is for.
const groups = [['unknown', 'Not recognised'], ['around', 'Around panel\'s DNS'], ['outside', 'From outside'],
  ['reports', 'Reporting to the maker'], ['ads', 'Ads and tracking'], ['video', 'Video'], ['music', 'Music'], ['games', 'Games'],
  ['calls', 'Messages and calls'], ['mail', 'E-mail'], ['social', 'Social'], ['home', 'Smart home'], ['backup', 'Backups and updates'], ['vpn', 'VPN'],
  ['browsing', 'Browsing and apps'], ['system', 'The house\'s own workings']].map(([id, title]) => ({ id, title }));
let cid = 0;
const conn = (dev, ip, person, group, doing, name, down, up) => ({ id: ++cid, key: 'k' + cid, dir: 'out', proto: 'tcp', device: ip, mac: 'aa:00:00:00:00:' + String(10 + cid).padStart(2, '0'),
  device_name: dev, person, far: '151.101.' + cid + '.10', far_port: 443, name, group, doing, known: true, counted: true,
  down: down * 600, up: up * 600, rate_down: down, rate_up: up, start: Math.floor(NOW / 1000) - 600 * cid });
const connections = [
  // 1.209.0: what phones home, in its own group.
  conn('Living room TV', '192.168.15.21', '', 'reports', 'Telling Samsung what’s on the TV (ACR)', 'log-ingestion-eu.samsungacr.com', 900, 2.4e3),
  conn('Living room TV', '192.168.15.21', '', 'video', 'Watching Netflix', 'nflxvideo.net', 2.1e6, 4e4),
  conn('Living room TV', '192.168.15.21', '', 'video', 'Watching Netflix', 'nflxso.net', 3.1e5, 1e4),
  conn('Anna’s iPad', '192.168.1.34', 'Anna', 'video', 'Watching YouTube', 'googlevideo.com', 6.2e5, 1.5e4),
  conn('Mila’s phone', '192.168.1.41', 'Mila', 'music', 'Listening to Spotify', 'spotify.com', 4.0e4, 2e3),
  conn('Robin’s laptop', '192.168.1.20', 'Robin', 'calls', 'In a Teams call', 'teams.microsoft.com', 1.9e5, 1.7e5),
  conn('Robin’s laptop', '192.168.1.20', 'Robin', 'mail', 'Reading e-mail (Gmail)', 'gmail.com', 3e3, 1e3),
  conn('PlayStation 5', '192.168.1.52', 'Daan', 'games', 'Playing Fortnite', 'epicgames.dev', 9e4, 3e4),
  conn('NAS', '192.168.1.5', '', 'backup', 'Backing up to the cloud', 'backblazeb2.com', 2e4, 1.1e6),
];
// Devices: the readings, the record, the names and the sorting.
const dev = (mac, name, addr, kind, maker, down, up, conns) => ({ mac, name, addresses: [{ addr }], device: { kind, maker, kind_basis: 'how it asks for an address' },
  down: Array.from({ length: 360 }, (_, i) => Math.max(0, down * (0.6 + 0.4 * Math.sin(i / 9 + mac.length)))), up: Array.from({ length: 360 }, (_, i) => Math.max(0, up * (0.6 + 0.4 * Math.cos(i / 7)))), connections: conns });
const devices = [
  dev('aa:00:00:00:00:21', 'Living-Room-TV', '192.168.15.21', 'Samsung TV', 'Samsung', 2.4e6, 5e4, 14),
  dev('aa:00:00:00:00:20', 'robin-laptop', '192.168.1.20', 'Laptop', 'Apple', 2.1e5, 1.8e5, 38),
  dev('aa:00:00:00:00:34', 'Annas-iPad', '192.168.1.34', 'iPhone or iPad', 'Apple', 6.3e5, 1.6e4, 22),
  dev('aa:00:00:00:00:52', 'PS5', '192.168.1.52', 'PlayStation', 'Sony', 1.2e5, 3e4, 9),
  dev('aa:00:00:00:00:41', 'Galaxy-S24', '192.168.1.41', 'Android phone or tablet', 'Samsung', 4e4, 2e3, 11),
  dev('aa:00:00:00:00:77', 'ESP_3A2F10', '192.168.1.77', 'Espressif device', 'Espressif', 300, 120, 1),
  dev('aa:00:00:00:00:78', 'Roborock-S8', '192.168.1.78', 'Robot vacuum', 'Roborock', 900, 400, 2),
];
const labels = { 'aa:00:00:00:00:21': { name: 'Living room TV', kind: 'tv' }, 'aa:00:00:00:00:20': { name: 'Robin’s laptop', kind: 'laptop' },
  'aa:00:00:00:00:34': { name: 'Anna’s iPad', kind: 'tablet' }, 'aa:00:00:00:00:52': { name: 'PlayStation 5', kind: 'console' },
  'aa:00:00:00:00:41': { name: 'Mila’s phone', kind: 'phone' } };
const places = { devices: [
  { mac: 'aa:00:00:00:00:77', state: 'new', last_addr: '192.168.1.77', first_seen: ago(40) },
  { mac: 'aa:00:00:00:00:78', state: 'new', last_addr: '192.168.1.78', first_seen: ago(95) },
  ...devices.slice(0, 5).map((d) => ({ mac: d.mac, state: 'sorted', place: d.mac.endsWith('21') ? 'isolated' : 'home' })),
] };
const pulse = { every: 10, at: NOW / 1000, scope: 'lan', accounting: true,
  line: { iface: 'eth0', down: Array.from({ length: 360 }, (_, i) => 2e7 + 8e6 * Math.sin(i / 20)), up: Array.from({ length: 360 }, () => 1.5e6),
    connections: Array.from({ length: 360 }, (_, i) => Math.round(240 + 30 * Math.sin(i / 30))), connections_max: 65536 },
  devices };

// The household page: who is home, and their internet.
const sched = (extra) => ({ school: [{ from: '21:00', to: '07:00' }], weekend: [{ from: '22:30', to: '08:00' }], paused: false, may_edit: true, ...extra });
const nosched = { school: [], weekend: [], paused: false, may_edit: true };
const allow = (extra) => ({ school: 120, weekend: 180, limit: 120, used: 80, left: 40, out: false, may_edit: true, ...extra });
const noallow = { school: 0, weekend: 0, limit: 0, used: 0, left: 0, no_limit: true, out: false, may_edit: true };
const tomorrow7 = Math.floor(Date.parse('2026-10-25T07:00:00+01:00') / 1000);
const hhPeople = [
  { id: 1, name: 'Robin', colour: 'blue', you: true, devices: [{ mac: 'aa:00:00:00:00:20', label: 'Robin’s laptop' }] },
  { id: 3, name: 'Mila', colour: 'amber', devices: [{ mac: 'aa:00:00:00:00:41', label: 'Mila’s phone' }] },
  { id: 4, name: 'Daan', colour: 'teal', devices: [{ mac: 'aa:00:00:00:00:52', label: 'PlayStation 5' }] },
];
const pdev = (mac, label) => ({ mac, label, paused: null, schedule: nosched, allowance: noallow });
const household = {
  you: 'Robin', tell: 'Robin', status: { state: 'well', title: 'Everything at home is working', sub: 'Checked a moment ago' },
  people: hhPeople, house: [{ mac: 'aa:00:00:00:00:21', label: 'Living room TV' }], ads: { available: true }, checked: NOW / 1000,
  // Anna is out (1.204.0): away, last seen at lunchtime.
  last_seen: { 2: Math.floor(NOW / 1000) - 3 * 3600 },
  checks: [], wifi: null, clock: { zone: 'Europe/Amsterdam', now: NOW / 1000 },
  pause: { available: true, house: [pdev('aa:00:00:00:00:21', 'Living room TV')], people: [
    { id: 1, name: 'Robin', colour: 'blue', you: true, paused: null, devices: [pdev('aa:00:00:00:00:20', 'Robin’s laptop')], schedule: nosched, allowance: noallow },
    { id: 3, name: 'Mila', colour: 'amber', you: false, paused: { until: tomorrow7, by: 'the schedule', schedule: true, may_resume: true },
      devices: [pdev('aa:00:00:00:00:41', 'Mila’s phone')], schedule: sched({ paused: true, until: tomorrow7 }), allowance: noallow },
    { id: 4, name: 'Daan', colour: 'teal', you: false, paused: null, devices: [pdev('aa:00:00:00:00:52', 'PlayStation 5')], schedule: sched({ next: Math.floor(Date.parse('2026-10-24T22:30:00+02:00') / 1000) }), allowance: allow() },
    { id: 2, name: 'Anna', colour: 'violet', you: false, paused: null, devices: [pdev('aa:00:00:00:00:34', 'Anna’s iPad')], schedule: nosched, allowance: noallow },
  ] },
};

// The NAS: two disks, four shares, two people using them.
const nas = { can_manage: true, accounts: [{ name: 'anna', share_password: true }, { name: 'ben', share_password: true }, { name: 'tv', share_password: true, share_only: true }],
  mounts: [
    { name: 'disk1', at: '/srv/disk1', fstype: 'btrfs', writable: true, mounted: true, mirror: true, missing: 0, errors: 0, bytes: 1.96e12, free: 1.1e12, apps: ['Jellyfin'],
      devices: [{ part: 'sda1', disk: 'sda', bytes: 2e12, model: 'WD Red Plus' }, { part: 'sdb1', disk: 'sdb', bytes: 2e12, model: 'WD Red Plus' }] },
    { name: 'stick', at: '/srv/stick', fstype: 'exfat', writable: true, mounted: true, bytes: 256e9, free: 210e9 },
  ],
  shares: [
    { name: 'Films', path: '/srv/disk1/Films', access: { anna: 'write', ben: 'read', tv: 'read' }, disk: 'disk1', mounted: true, writable: true },
    { name: 'Photos', path: '/srv/disk1/Photos', access: { anna: 'write', ben: 'write' }, disk: 'disk1', mounted: true, writable: true },
    { name: 'Documents', path: '/srv/disk1/Documents', access: { anna: 'write' }, disk: 'disk1', mounted: true, writable: true },
    { name: 'Old stick', path: '/srv/stick', access: { ben: 'read' }, disk: 'stick', mounted: true, writable: true },
  ],
  disks: [] };
const nasSessions = { sessions: [
  { user: 'anna', machine: '192.168.1.34', shares: ['Photos'], since: ago(25) },
  { user: 'ben', machine: '192.168.1.36', shares: ['Films'], since: ago(70) },
] };
// The apps: three installed, one playing.
const appsCat = { can_manage: true, can_control: true, arch: 'arm64', nas_disks: [{ name: 'disk1', at: '/srv/disk1' }], old_copies: [],
  apps: [
    { id: 'jellyfin', name: 'Jellyfin', installed: true, installed_version: '10.11.2', version: '10.11.2', on: true, unit: 'active', answering: true, set_up: true, offered: true,
      web_port: 8096, addon: 'jellyfin', summary: 'Your films, series and music, for the TVs, phones and browsers at home.', category: 'media',
      addon_state: { connected: true, connected_as: 'robin', connected_at: ago(9000) } },
    { id: 'syncthing', name: 'Syncthing', installed: true, installed_version: '2.1.5', version: '2.1.5', on: true, unit: 'active', answering: true, set_up: true, offered: true,
      web_port: 8384, addon: 'syncthing', summary: 'Keeps a folder in step with your other devices.', category: 'files' },
    { id: 'trek', name: 'TREK', installed: true, installed_version: '2.4.0', version: '2.4.0', on: true, unit: 'active', answering: true, set_up: true, offered: true,
      web_port: 3000, summary: 'Plans trips.', category: 'other' },
    { id: 'plex', name: 'Plex', installed: false, offered: true, version: '1.42.2', size: 310e6, category: 'media', summary: 'Your films and music, with Plex’s apps.' },
  ] };
const appSessions = { sessions: [
  { app: 'jellyfin', id: 's1', playing: true, user: 'ben', device: 'Living room TV', client: 'Jellyfin for Android TV', title: 'The Wire', subtitle: 'S1E3, The Buys',
    position: 1504, length: 3480, paused: false, control: true },
] };

function api(p, url, method, which) {
  if (p === '/api/session' && which === 'household') return { user: { id: 1, username: 'robin', display_name: 'Robin', roles: ['household'] },
    grants: ['core.household.read', 'core.household.act', 'core.event.subscribe', 'core.module.read', 'core.activity.read', 'net.access', 'nas.access', 'apps.access', 'sys.access', 'containers.access'],
    csrf: 'c', expires_at: iso(NOW + 3600e3), server: { version: VERSION, uptime: 86400 * 3, dev: false } };
  if (p === '/api/session') return { user: { id: 1, username: 'robin', display_name: 'Robin', roles: ['admin'] }, grants: ['**'], csrf: 'c',
    expires_at: iso(NOW + 3600e3), server: { version: VERSION, uptime: 86400 * 3, dev: false } };
  if (p === '/api/modules') return { modules: which === 'nas' || which === 'apps' ? modules.filter((m) => ['net', 'sys', 'nas', 'apps', 'containers'].includes(m.id)) : modules, api_version: 1 };
  if (p === '/api/home') return { catalog, cards: { ...homeCards, 'net/traffic': trafficAt(0) }, channels: ['home.cards'] };
  if (p === '/api/people') return { people: people.map((x) => ({ id: x.id, name: x.name })) };
  if (p === '/api/household') return household;
  if (p === '/api/blocklists') return { lists: [{ id: 'ads', name: 'Ads and trackers', enabled: true, names: 184213 }] };
  if (p === '/api/upgrade') return { version: VERSION, latest: VERSION, state: 'idle' };
  if (p === '/api/os') return { last: { ok: true } };
  if (p === '/api/fleet') {
    return { self: { name: 'panel', version: VERSION }, seen: [], found: [], paired: [{ fingerprint: GARAGE_FP, short: GARAGE_FP.slice(0, 16), name: 'garage',
      address: '192.168.1.20:8443', version: VERSION, share: 'accounts', can_share: true, can_manage: true, online: true, last_seen: iso(NOW),
      uptime_sec: 86400 * 23, status: { level: 'good', title: 'Everything is working' },
      modules: [{ id: 'nas', name: 'NAS' }, { id: 'backup', name: 'Backups' }, { id: 'vpn', name: 'VPN' }] }] };
  }
  if (p === '/api/machine') return {};
  if (p === '/api/prefs/core') return { body: null };
  if (/\/pending$/.test(p)) return { pending: false };
  if (p === '/api/connections') return { connections, groups, counting: true, names: 'on', owners: { on: true, ranges: 1 }, can_block: true };
  if (p === '/api/m/net/pulse') return pulse;
  if (p === '/api/net-devices') return { devices: devices.map((d) => ({ mac: d.mac, name: d.name, first_seen: ago(9000), last_seen: iso(NOW) })) };
  if (p === '/api/device-labels') return { labels, kinds: [{ id: 'tv', words: 'TV or streamer' }, { id: 'laptop', words: 'Laptop' }, { id: 'tablet', words: 'Tablet' },
    { id: 'console', words: 'Game console' }, { id: 'phone', words: 'Phone' }, { id: 'plug', words: 'Smart plug' }, { id: 'appliance', words: 'Appliance' }] };
  if (p === '/api/device-places') return places;
  // Data use this month (1.206.0), and a device's twelve months.
  if (p === '/api/device-data') return { month: '2026-10', counting_since: '2025-11-01',
    devices: Object.fromEntries(devices.map((d, i) => [d.mac, { down: Math.round(9e10 / (i + 1.4)), up: Math.round(4e9 / (i + 1.2)) }])) };
  if (p.startsWith('/api/device-data/')) return { month: '2026-10', counting_since: '2025-11-01',
    months: Array.from({ length: 12 }, (_, i) => ({ month: (i < 2 ? '2025-' + (11 + i) : '2026-' + String(i - 1).padStart(2, '0')), down: Math.round(4e10 + 2e10 * Math.sin(i)), up: Math.round(2e9 + 1e9 * Math.cos(i)) })) };
  if (p === '/api/device-pause') return { available: true, paused: [] };
  if (p === '/api/shaping') return { available: true, enabled: true, devices: {} };
  if (p === '/api/wifi-devices') return { devices: {} };
  if (p === '/api/networks') return { networks: [], lan: 'eth1' };
  if (p === '/api/m/nas/state') return nas;
  if (p === '/api/m/nas/sessions') return nasSessions;
  if (p === '/api/hostname') return { name: 'panel', addresses: ['192.168.1.1'] };
  if (p === '/api/backups-kept') return { kept: [] };
  if (p === '/api/m/apps/catalogue') return appsCat;
  if (p === '/api/m/apps/sessions') return appSessions;
  if (p === '/api/channels') return { channels: [] };
  if (p === '/api/profiles') return { profiles: [] };
  return undefined;
}

async function after(page, which) {
  if (which === 'devices' || which === 'sort') { await page.getByRole('tab', { name: 'Devices' }).click(); await page.waitForTimeout(1500); }
}
module.exports = { after, NOW, api, events, hash: (w) => ({ home: 'home', network: 'm/net', devices: 'm/net', sort: 'm/net', household: 'household', nas: 'm/nas', apps: 'm/apps' }[w] || w) };

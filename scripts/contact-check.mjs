#!/usr/bin/env node
/* The website's contact form, its Worker side (1.181.0; design/
 * appliances.md, decisions 359-361; site/worker/contact.js): what it
 * refuses and says, that Turnstile is asked with the secret, and the mail
 * it sends -- to the secret's address, the visitor's as Reply-To only when
 * given and sound, nothing that could start a header of its own.
 * Outside a Worker: the EmailMessage, the send and Turnstile are fakes. */
import { handle, mail, SAID, KINDS } from '../site/worker/contact.js';

const problems = [];
class EmailMessage { constructor(from, to, raw) { Object.assign(this, { from, to, raw }); } }
const env = (o = {}) => {
  const sent = [];
  return { sent, CONTACT_TO: 'me@example.net', CONTACT_FROM: 'contact@panel.example', TURNSTILE_SECRET: 'sek',
    MAIL: { send: async (m) => { if (o.fail) throw new Error('no'); sent.push(m); } }, ...o.env };
};
const turnstile = (ok) => {
  const asked = [];
  const f = async (url, init) => { asked.push({ url, body: String(init.body) }); return { json: async () => ({ success: ok }) }; };
  f.asked = asked;
  return f;
};
const req = (fields, { json = true, method = 'POST', headers = {} } = {}) => new Request('https://panel.example/api/contact', {
  method, body: method === 'POST' ? new URLSearchParams(fields).toString() : undefined,
  headers: { 'content-type': 'application/x-www-form-urlencoded', ...(json ? { accept: 'application/json' } : {}), ...headers } });
const good = { kind: 'request', message: 'Could the NAS do X?\nThanks.', email: 'anna@example.org', 'cf-turnstile-response': 'tok' };
const said = async (r) => (await r.json()).said;
const unb64 = (s) => new TextDecoder().decode(Uint8Array.from(atob(s.replace(/\s+/g, '')), (c) => c.charCodeAt(0)));
const bodyOf = (raw) => unb64(raw.split('\r\n\r\n')[1]);

// Sent: to the secret's address, Reply-To the visitor, the subject encoded.
{
  const e = env();
  const ts = turnstile(true);
  const r = await handle(req(good, { headers: { 'cf-connecting-ip': '203.0.113.9' } }), e, EmailMessage, ts);
  if (r.status !== 200 || (await said(r)) !== 'sent' || e.sent.length !== 1) problems.push('a good message is not sent: ' + r.status);
  else {
    const m = e.sent[0];
    const head = m.raw.split('\r\n\r\n')[0];
    if (m.from !== 'contact@panel.example' || m.to !== 'me@example.net') problems.push('the envelope: ' + m.from + ' -> ' + m.to);
    if (!/^To: <me@example\.net>$/m.test(head) || !/^Reply-To: <anna@example\.org>$/m.test(head) || !/^From: "panel website" <contact@panel\.example>$/m.test(head)) problems.push('the headers: ' + head);
    const subj = /^Subject: =\?UTF-8\?B\?([^?]+)\?=$/m.exec(head);
    if (!subj || unb64(subj[1]) !== 'panel: A request — Could the NAS do X?') problems.push('the subject: ' + (subj && unb64(subj[1])));
    const body = bodyOf(m.raw);
    if (!body.includes('Could the NAS do X?\nThanks.') || !body.includes('Answer to: anna@example.org') || !body.startsWith('A request, from the website.')) problems.push('the body: ' + body);
    if (!/^Message-ID: <[0-9a-f-]{36}@panel\.example>$/m.test(head) || !/^Date: /m.test(head)) problems.push('no Message-ID or Date: ' + head);
  }
  const asked = ts.asked[0] && new URLSearchParams(ts.asked[0].body);
  if (!asked || ts.asked[0].url !== 'https://challenges.cloudflare.com/turnstile/v0/siteverify' || asked.get('secret') !== 'sek'
    || asked.get('response') !== 'tok' || asked.get('remoteip') !== '203.0.113.9') problems.push('Turnstile asked: ' + JSON.stringify(ts.asked));
}
// No address: no Reply-To, and the body says so; the country, when Cloudflare gives it.
{
  const e = env();
  const r0 = req({ ...good, email: '' });
  Object.defineProperty(r0, 'cf', { value: { country: 'NL' } });
  await handle(r0, e, EmailMessage, turnstile(true));
  const m = e.sent[0];
  if (!m || /Reply-To/.test(m.raw) || !bodyOf(m.raw).includes('No address given') || !bodyOf(m.raw).startsWith('A request, from the website (NL).')) problems.push('with no address: ' + (m && bodyOf(m.raw)));
}
// A long first line is cut in the subject.
{
  const raw = mail({ from: 'a@b.example', to: 'c@d.example', kind: 'feedback', message: 'x'.repeat(80), email: '', country: '', id: 'i', date: new Date(0) });
  const subj = unb64(/^Subject: =\?UTF-8\?B\?([^?]+)\?=$/m.exec(raw)[1]);
  if (subj !== 'panel: Feedback — ' + 'x'.repeat(59) + '…') problems.push('a long subject: ' + subj);
  const short = unb64(/^Subject: =\?UTF-8\?B\?([^?]+)\?=$/m.exec(mail({ from: 'a@b.example', to: 'c@d.example', kind: 'problem', message: 'y'.repeat(60), email: '', country: '', id: 'i', date: new Date(0) }))[1]);
  if (short !== 'panel: A problem — ' + 'y'.repeat(60)) problems.push('a subject of 60: ' + short);
  if (!/(^|\r\n)[A-Za-z0-9+/=]{76}\r\n/.test(raw.split('\r\n\r\n')[1])) problems.push('the body is not in lines of 76');
}
// What the Worker logs when the mail is not sent: why, never what was written.
const logged = [];
const savedError = console.error;
console.error = (...a) => logged.push(a.join(' '));
// Refused, each with its word, nothing sent.
for (const [what, fields, code, status, o] of [
  ['no secrets', good, 'not_set_up', 503, { env: { CONTACT_TO: '' } }],
  ['no sender', good, 'not_set_up', 503, { env: { CONTACT_FROM: '' } }],
  ['no Turnstile secret', good, 'not_set_up', 503, { env: { TURNSTILE_SECRET: '' } }],
  ['no mail binding', good, 'not_set_up', 503, { env: { MAIL: undefined } }],
  ['a kind not known', { ...good, kind: 'spam' }, 'kind', 400],
  ['a kind from the prototype', { ...good, kind: 'toString' }, 'kind', 400],
  ['no message', { ...good, message: '   ' }, 'message', 400],
  ['a message too long', { ...good, message: 'x'.repeat(5001) }, 'message', 400],
  ['an address with a header after it', { ...good, email: 'a@b.example\r\nBcc: x@y.example' }, 'email', 400],
  ['an address with a space', { ...good, email: 'a b@c.example' }, 'email', 400],
  ['an address with no domain', { ...good, email: 'a@' }, 'email', 400],
  ['an address with a dotless domain', { ...good, email: 'a@localhost' }, 'email', 400],
  ['an address too long', { ...good, email: 'a'.repeat(64) + '@' + 'b'.repeat(60) + '.' + 'c'.repeat(60) + '.' + 'd'.repeat(60) + '.' + 'e'.repeat(10) + '.example' }, 'email', 400],
  ['Turnstile says no', good, 'check', 403, { ts: false }],
  ['the mail not sent', good, 'failed', 502, { fail: true }],
]) {
  const e = env(o || {});
  const r = await handle(req(fields), e, EmailMessage, turnstile(!(o && o.ts === false)));
  const c = await said(r);
  if (r.status !== status || c !== code || (code !== 'failed' && e.sent.length)) problems.push(what + ': ' + r.status + ' ' + c + ', sent ' + e.sent.length);
}
console.error = savedError;
if (logged.length !== 1 || logged[0] !== 'contact: the mail was not sent: no' || /NAS|anna/.test(logged.join())) problems.push('logged: ' + JSON.stringify(logged));
// A message of exactly the most is taken; a body too big is refused before it is read.
{
  const e = env();
  const r = await handle(req({ ...good, message: 'x'.repeat(5000) }), e, EmailMessage, turnstile(true));
  if ((await said(r)) !== 'sent') problems.push('5,000 characters refused');
  const big = await handle(req(good, { headers: { 'content-length': String(17 * 1024) } }), env(), EmailMessage, turnstile(true));
  if (big.status !== 413 || (await said(big)) !== 'too_big') problems.push('a body declared too big: ' + big.status);
  const big2 = await handle(req({ ...good, message: 'x'.repeat(17 * 1024) }), env(), EmailMessage, turnstile(true));
  if (big2.status !== 413) problems.push('a body too big: ' + big2.status);
}
// Turnstile not reachable: refused as not passed.
{
  const e = env();
  const r = await handle(req(good), e, EmailMessage, async () => { throw new Error('down'); });
  if ((await said(r)) !== 'check' || e.sent.length) problems.push('Turnstile down was taken as passed');
}
// A form posted without the page's script: sent back to the page with how it went.
{
  const r = await handle(req(good, { json: false }), env(), EmailMessage, turnstile(true));
  if (r.status !== 303 || r.headers.get('location') !== '/contact/index.html?said=sent') problems.push('a plain post, sent: ' + r.status + ' ' + r.headers.get('location'));
  const r2 = await handle(req({ ...good, kind: 'x' }, { json: false }), env(), EmailMessage, turnstile(true));
  if (r2.headers.get('location') !== '/contact/index.html?said=kind#form') problems.push('a plain post, refused: ' + r2.headers.get('location'));
}
// GET: no.
{
  const r = await handle(req({}, { method: 'GET' }), env(), EmailMessage, turnstile(true));
  if (r.status !== 405 || r.headers.get('allow') !== 'POST') problems.push('a GET: ' + r.status);
}
// Each word the Worker can say, the page says too, the same.
{
  const fs = await import('node:fs');
  const page = fs.readFileSync(new URL('../site/contact-page.js', import.meta.url), 'utf8');
  for (const [k, v] of Object.entries(SAID)) {
    if (!page.includes(k + ": '" + v.replace(/…/g, '\\u2026') + "'")) problems.push('the page does not say ' + k + ' as the Worker does');
  }
  const html = fs.readFileSync(new URL('../site/contact.html', import.meta.url), 'utf8');
  for (const k of Object.keys(KINDS)) if (!html.includes('value="' + k + '"')) problems.push('the page offers no ' + k);
}

if (problems.length) {
  for (const p of problems) console.error('  FAIL ' + p);
  process.exit(1);
}
console.log('  ok   the contact form: sent with the visitor as Reply-To, refused with its word, Turnstile asked, no header slipped in');

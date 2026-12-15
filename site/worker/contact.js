/* The website's contact form (1.181.0; design/appliances.md, decisions
 * 359-361): POST /api/contact, on the site's own Worker.
 *
 * A message is checked by Cloudflare Turnstile and sent, by Cloudflare's
 * Email Routing, to the address the operator verified there. That address
 * is a Worker secret (CONTACT_TO), never on a page or in this tree; the
 * visitor's own address, if given, is the mail's Reply-To. Nothing is
 * kept here.
 *
 * Worker secrets: CONTACT_TO (where it goes, verified in Email Routing),
 * CONTACT_FROM (an address on the site's domain, Email Routing on), and
 * TURNSTILE_SECRET. A page asking for JSON is answered in JSON; a plain
 * form post (no script) is sent back to the page, with how it went. */

export const KINDS = { feedback: 'Feedback', request: 'A request', problem: 'A problem' };
export const MAX_MESSAGE = 5000;
const MAX_BODY = 16 * 1024;
// An address, and nothing that could start another header.
const EMAIL = /^[^\s@<>()",;:\\[\]]{1,64}@[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)+$/;

export const SAID = {
  sent: 'Sent. Thank you.',
  not_set_up: 'The form is not set up yet. Try again later.',
  check: 'The check that you are not a robot did not pass. Try again.',
  kind: 'Choose what it is: feedback, a request, or a problem.',
  message: 'Write a message (up to 5,000 characters).',
  email: 'That email address does not look right. Leave it empty if you do not want an answer.',
  too_big: 'That is too long to send.',
  failed: 'It could not be sent just now. Try again later.',
};

const b64 = (s) => {
  const bytes = new TextEncoder().encode(s);
  let bin = '';
  for (const b of bytes) bin += String.fromCharCode(b);
  return btoa(bin);
};
const lines76 = (s) => s.replace(/.{1,76}/g, '$&\r\n');

// mail is the message as the operator receives it: plain text, UTF-8.
export function mail({ from, to, kind, message, email, country, id, date }) {
  const first = message.split('\n')[0].trim();
  const subject = 'panel: ' + KINDS[kind] + ' \u2014 ' + (first.length > 60 ? first.slice(0, 59) + '\u2026' : first);
  const body = KINDS[kind] + ', from the website' + (country ? ' (' + country + ')' : '') + '.\n'
    + (email ? 'Answer to: ' + email + ' (Reply goes there).\n' : 'No address given: no answer is wanted.\n')
    + '\n' + message + '\n';
  const domain = from.split('@')[1];
  return [
    'From: "panel website" <' + from + '>',
    'To: <' + to + '>',
    ...(email ? ['Reply-To: <' + email + '>'] : []),
    'Subject: =?UTF-8?B?' + b64(subject) + '?=',
    'Message-ID: <' + id + '@' + domain + '>',
    'Date: ' + date.toUTCString(),
    'MIME-Version: 1.0',
    'Content-Type: text/plain; charset=utf-8',
    'Content-Transfer-Encoding: base64',
    '',
    lines76(b64(body)),
  ].join('\r\n');
}

/* handle answers a request to /api/contact. EmailMessage is
 * cloudflare:email's, passed in so this can be tried outside a Worker. */
export async function handle(request, env, EmailMessage, fetchFn = fetch) {
  const wantsJSON = (request.headers.get('accept') || '').includes('application/json');
  const answer = (code, status) => {
    if (wantsJSON) return Response.json({ ok: code === 'sent', said: code, text: SAID[code] }, { status });
    return new Response(null, { status: 303, headers: { Location: '/contact/index.html?said=' + code + (code === 'sent' ? '' : '#form') } });
  };
  if (request.method !== 'POST') return new Response('POST only', { status: 405, headers: { Allow: 'POST' } });
  if (!env.CONTACT_TO || !env.CONTACT_FROM || !env.TURNSTILE_SECRET || !env.MAIL) return answer('not_set_up', 503);
  if (Number(request.headers.get('content-length') || 0) > MAX_BODY) return answer('too_big', 413);
  let form;
  try {
    const raw = await request.text();
    if (raw.length > MAX_BODY) return answer('too_big', 413);
    form = new URLSearchParams(raw);
  } catch {
    return answer('message', 400);
  }
  const kind = String(form.get('kind') || '');
  const message = String(form.get('message') || '').replace(/\r\n?/g, '\n').trim();
  const email = String(form.get('email') || '').trim();
  if (!Object.hasOwn(KINDS, kind)) return answer('kind', 400);
  if (!message || message.length > MAX_MESSAGE) return answer('message', 400);
  if (email && (email.length > 254 || !EMAIL.test(email))) return answer('email', 400);
  // Turnstile's word, asked of Cloudflare with the secret.
  const check = new URLSearchParams({ secret: env.TURNSTILE_SECRET, response: String(form.get('cf-turnstile-response') || '') });
  const ip = request.headers.get('cf-connecting-ip');
  if (ip) check.set('remoteip', ip);
  let passed = false;
  try {
    const r = await fetchFn('https://challenges.cloudflare.com/turnstile/v0/siteverify', { method: 'POST', body: check });
    passed = Boolean((await r.json()).success);
  } catch {
    passed = false;
  }
  if (!passed) return answer('check', 403);
  const raw = mail({ from: env.CONTACT_FROM, to: env.CONTACT_TO, kind, message, email,
    country: (request.cf && request.cf.country) || '', id: crypto.randomUUID(), date: new Date() });
  try {
    await env.MAIL.send(new EmailMessage(env.CONTACT_FROM, env.CONTACT_TO, raw));
  } catch (err) {
    /* Why, for `wrangler tail` (1.182.0): Cloudflare's own words -- an
     * address not verified in Email Routing, a sender not on a domain with
     * Email Routing on. Never the message or the visitor's address. */
    console.error('contact: the mail was not sent: ' + String((err && err.message) || err));
    return answer('failed', 502);
  }
  return answer('sent', 200);
}

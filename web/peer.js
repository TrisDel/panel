/* Which panel the page is managing (1.114.0; design/appliances.md,
 * decisions 89-92).
 *
 * Empty: this one, the panel the browser is signed in to. Set: another
 * panel sharing accounts with it, whose pages this one carries -- every
 * request the page makes for its API and its modules' pages goes to
 * /peer/<fingerprint>/..., and this panel passes it on over the paired
 * link. One place, so no request of the page can go to the wrong panel by
 * being built somewhere that forgot.
 */
export const peer = { fp: '', name: '', host: '' };

/* at is where a request for path goes. Signing in and out stay this
 * panel's: its session is the session. */
export function at(path, method) {
  const p = String(path);
  if (!peer.fp) return p;
  if (p === '/api/session' && method && method.toUpperCase() !== 'GET') return p;
  if (p.startsWith('/api/') || p.startsWith('/modules/')) return '/peer/' + peer.fp + p;
  return p;
}

/* The website's Worker (1.181.0): its files, and the contact form
 * (contact.js). Deployed by `make publish`; see site/wrangler.toml. */
import { EmailMessage } from 'cloudflare:email';
import { handle } from './contact.js';

export default {
  async fetch(request, env) {
    if (new URL(request.url).pathname === '/api/contact') return handle(request, env, EmailMessage);
    return env.ASSETS.fetch(request);
  },
};

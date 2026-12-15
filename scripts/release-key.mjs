#!/usr/bin/env node
/* The key panel's releases are signed with (1.174.0; design/appliances.md,
 * decision 321).
 *
 * A panel fetches new versions from the download site by itself, and
 * believes the list of them (latest.json) only when it is signed by this
 * key. Its private half stays on the build machine; its public half is
 * internal/relsign/keys/release.pub, built into every program.
 *
 *   node scripts/release-key.mjs new [file]      make the key, once
 *   node scripts/release-key.mjs restore [file]  write its public half again
 *                                                (a fresh tree, or one unpacked)
 *   node scripts/release-key.mjs check [file]    is this the key the tree trusts?
 *   node scripts/release-key.mjs sync [file]     what make release runs: the
 *                                                public half from the key when
 *                                                the tree has none (1.174.2)
 *
 * [file] is where the private key is kept: ~/.config/panel/release-signing.pem
 * unless said. `make site` signs with it when SIGNING_KEY names that file.
 *
 * Keep a copy of it somewhere safe. Lost, the panels already out there
 * cannot be told a new version is genuine: they would each need one
 * uploaded by hand, built with a new key.
 */
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import crypto from 'node:crypto';
import { fileURLToPath } from 'node:url';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
export const PUB = path.join(ROOT, 'internal/relsign/keys/release.pub');
const DEFAULT = path.join(os.homedir(), '.config/panel/release-signing.pem');

// rawPublic is a key's public half as release.pub holds it: 32 bytes, base64.
export function rawPublic(key) {
  return crypto.createPublicKey(key).export({ type: 'spki', format: 'der' }).subarray(-32).toString('base64');
}

/* make writes a new key to file and its public half to pub; neither is
 * written over (the file is made only if it is not there), since a new
 * key orphans every panel built with the old. */
export function make(file, pub = PUB) {
  if (fs.existsSync(pub) && fs.readFileSync(pub, 'utf8').trim()) {
    throw new Error(path.relative(ROOT, pub) + ' holds a key already: every panel built with it trusts only it. Remove it by hand to start again.');
  }
  const { privateKey } = crypto.generateKeyPairSync('ed25519');
  fs.mkdirSync(path.dirname(file), { recursive: true, mode: 0o700 });
  fs.writeFileSync(file, privateKey.export({ type: 'pkcs8', format: 'pem' }), { mode: 0o600, flag: 'wx' });
  fs.writeFileSync(pub, rawPublic(privateKey) + '\n');
  return rawPublic(privateKey);
}

/* restore writes the public half of the key in file to pub: a tree that
 * lost it, or a new one. Not over another key's. */
export function restore(file, pub = PUB) {
  const raw = rawPublic(fs.readFileSync(file, 'utf8'));
  const was = fs.existsSync(pub) ? fs.readFileSync(pub, 'utf8').trim() : '';
  if (was && was !== raw) throw new Error(path.relative(ROOT, pub) + ' holds another key; every panel built with it trusts only that one');
  fs.writeFileSync(pub, raw + '\n');
  return raw;
}

export const OLD = path.join(ROOT, 'internal/relsign/release.pub');

/* sync gets the tree its public half before a release is built: moved
 * from where 1.174.0 kept it, or taken from the key on this machine when
 * the tree has none -- a tree unpacked afresh has none. What it did, in
 * words; nothing when there was nothing to do. */
export function sync(file, pub = PUB, old = OLD) {
  const text = (f) => (fs.existsSync(f) ? fs.readFileSync(f, 'utf8').trim() : '');
  if (fs.existsSync(old)) {
    if (text(old) && !text(pub)) fs.writeFileSync(pub, text(old) + '\n');
    fs.rmSync(old);
    if (text(pub)) return 'the signing key\u2019s public half moved to ' + path.relative(ROOT, pub);
  }
  if (text(pub) || !fs.existsSync(file)) return '';
  restore(file, pub);
  return 'the signing key\u2019s public half, from ' + file;
}

// check says whether file holds the key pub names.
export function check(file, pub = PUB) {
  const text = fs.existsSync(pub) ? fs.readFileSync(pub, 'utf8').trim() : '';
  if (!text) throw new Error(path.relative(ROOT, pub) + ' is empty: make the key first');
  if (rawPublic(fs.readFileSync(file, 'utf8')) !== text) throw new Error(file + ' is not the key in ' + path.relative(ROOT, pub));
  return text;
}

function main() {
  const [cmd, file = DEFAULT] = process.argv.slice(2);
  try {
    if (cmd === 'new') {
      const pub = make(file);
      console.log('the key: ' + file + ' (keep a copy somewhere safe)');
      console.log('its public half, built into every panel from now: internal/relsign/keys/release.pub = ' + pub);
      console.log('then: make release, and SIGNING_KEY=' + file + ' DOWNLOAD_URL=... make site');
    } else if (cmd === 'restore') {
      console.log('internal/relsign/keys/release.pub = ' + restore(file) + ', from ' + file);
    } else if (cmd === 'sync') {
      const said = sync(file);
      if (said) console.log(said);
    } else if (cmd === 'check') {
      console.log(file + ' is the key the tree trusts: ' + check(file));
    } else {
      console.error('usage: release-key.mjs new|restore|check|sync [file]');
      process.exit(2);
    }
  } catch (e) {
    console.error(e.message);
    process.exit(1);
  }
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) main();

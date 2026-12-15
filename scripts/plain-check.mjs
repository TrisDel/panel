#!/usr/bin/env node
/* Plain language (1.199.4; design/writing.md): the manual and the website
 * written so they read once. Fails on what can be measured -- a sentence
 * over 35 words, a semicolon in running text, a few phrases of the old
 * dense style -- and lists the sentences of 26 to 35 words, without
 * failing, so we can see where the text is getting heavy.
 *
 *   node scripts/plain-check.mjs          the check
 *   node scripts/plain-check.mjs -v       and every heavy sentence
 *
 * Code, tables, diagrams, headings and HTML tags are skipped. */
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const MOST = 35;
const HEAVY = 26;
const verbose = process.argv.includes('-v');

// The phrases of the old style, each with what to say instead.
const PHRASES = [
  [/(?<!\ball )\bat once\b/i, 'say "right away" (or "all at once")'],
  [/\bmay be let\b/i, 'say "you can let"'],
  [/\bwhat it rests on\b/i, 'say "why it thinks so"'],
];

/* paragraphsOfMarkdown is the running text of a manual page: front matter,
 * fenced blocks, tables and headings left out; a list item is a paragraph
 * of its own. */
export function paragraphsOfMarkdown(md) {
  const lines = md.replace(/^---\n[\s\S]*?\n---\n/, '').split('\n');
  const out = [];
  let cur = [];
  let fence = false;
  const flush = () => { if (cur.length) out.push(cur.join(' ')); cur = []; };
  for (const raw of lines) {
    const line = raw.trimEnd();
    if (/^\s*```/.test(line)) { fence = !fence; flush(); continue; }
    if (fence) continue;
    if (!line.trim() || /^\s*\|/.test(line) || /^#/.test(line)) { flush(); continue; }
    if (/^\s*([-*]|\d+\.)\s+/.test(line)) { flush(); cur.push(line.replace(/^\s*([-*]|\d+\.)\s+/, '')); continue; }
    if (/^\s{4}\S/.test(line) && !cur.length) continue; // an indented code line
    cur.push(line.trim());
  }
  flush();
  return out;
}

/* paragraphsOfHTML is the running text of a page of the site: each p, li,
 * dd, dt, figcaption and h1-h3 a paragraph; svg, script and style left out. */
export function paragraphsOfHTML(html) {
  const body = html.replace(/<(svg|script|style)[\s\S]*?<\/\1>/gi, ' ');
  const out = [];
  for (const m of body.matchAll(/<(p|li|dd|figcaption)\b[^>]*>([\s\S]*?)<\/\1>/gi)) {
    out.push(m[2].replace(/<[^>]+>/g, ' ').replace(/&[a-z]+;|&#\d+;/g, ' '));
  }
  return out;
}

// plain turns a paragraph's markdown into the words a reader reads.
function plain(text) {
  return text
    .replace(/\[([^\]]*)\]\([^)]*\)/g, '$1') // links
    .replace(/`[^`]*`/g, 'X') // code: one word
    .replace(/[*_]{1,2}([^*_]+)[*_]{1,2}/g, '$1')
    .replace(/\s+/g, ' ').trim();
}

/* sentences splits a paragraph: after . ! ? (or a closing quote after
 * one), before a capital, a quote or a digit -- not after "e.g." or in
 * "1.2" or "7.9". */
export function sentences(paragraph) {
  const t = plain(paragraph).replace(/\b(e\.g|i\.e|etc|vs)\./gi, (m) => m.replace(/\./g, '․'));
  // "panel" starts a sentence in lower case: it is the name.
  return t.split(/(?<=[.!?]["”’)]?)\s+(?=["“‘(]?(?:[A-Z0-9]|panel\b))/).map((s) => s.trim()).filter(Boolean);
}

export const words = (s) => s.split(/\s+/).filter((w) => /[A-Za-z0-9]/.test(w)).length;

/* problemsIn is a text's problems, and its heavy sentences. */
export function problemsIn(where, paragraphs) {
  const problems = [];
  const heavy = [];
  for (const p of paragraphs) {
    const text = plain(p);
    if (/;/.test(text.replace(/&[a-z]+;|&#\d+;/g, ''))) problems.push(where + ': a semicolon: "' + text.slice(0, 110) + '…"');
    for (const [re, instead] of PHRASES) {
      if (re.test(text)) problems.push(where + ': "' + text.match(re)[0] + '": ' + instead + ': "' + text.slice(0, 90) + '…"');
    }
    for (const s of sentences(p)) {
      const n = words(s);
      if (n > MOST) problems.push(where + ': ' + n + ' words: "' + s.slice(0, 120) + '…"');
      else if (n >= HEAVY) heavy.push(where + ': ' + n + ' words: "' + s.slice(0, 100) + '…"');
    }
  }
  return { problems, heavy };
}

function main() {
  const problems = [];
  const heavy = [];
  const add = (r) => { problems.push(...r.problems); heavy.push(...r.heavy); };
  for (const f of fs.readdirSync(path.join(ROOT, 'docs')).filter((f) => f.endsWith('.md')).sort()) {
    add(problemsIn('docs/' + f, paragraphsOfMarkdown(fs.readFileSync(path.join(ROOT, 'docs', f), 'utf8'))));
  }
  for (const f of ['home.html', 'features.html', 'legal.html', 'contact.html']) {
    const p = path.join(ROOT, 'site', f);
    if (fs.existsSync(p)) add(problemsIn('site/' + f, paragraphsOfHTML(fs.readFileSync(p, 'utf8'))));
  }

  // The rules find what they are for (a check that cannot fail checks nothing).
  const self = problemsIn('self', [
    'This one is fine.',
    'One; two.',
    'Blocked holds at once.',
    'Sort them all at once.',
    Array.from({ length: 36 }, () => 'word').join(' ') + '.',
    'Version 7.9 is needed, e.g. on a router. It works.',
  ]);
  const want = ['self: a semicolon', 'self: "at once"', 'self: 36 words'];
  for (const w of want) if (!self.problems.some((p) => p.startsWith(w))) problems.push('the check does not find ' + w.slice(6));
  if (self.problems.length !== want.length) problems.push('the check finds too much: ' + self.problems.join(' | '));
  if (sentences('Version 7.9 is needed, e.g. on a router. It works. panel too.').length !== 3) problems.push('the check splits sentences wrongly');

  if (verbose) for (const h of heavy) console.log('  heavy ' + h);
  for (const p of problems) console.log('  FAIL ' + p);
  if (problems.length) {
    console.log(problems.length + ' problem(s); design/writing.md says how text is written');
    process.exit(1);
  }
  console.log('  ok   plain language: ' + heavy.length + ' long sentence(s) of ' + HEAVY + '-' + MOST + ' words (-v lists them), none longer, no semicolons');
}

main();

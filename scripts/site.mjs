#!/usr/bin/env node
/* The website, and the manual the panel serves (1.171.0; design/appliances.md,
 * decisions 299-302).
 *
 *   node scripts/site.mjs site [out]    the whole site: home, download, docs,
 *                                       changelog (default dist/site)
 *   node scripts/site.mjs panel [out]   the manual alone, as the panel serves it
 *                                       at /docs (default web/docs)
 *
 * The manual is written in docs/*.md; the reference is made from man/*. The
 * site's own pages and look are in site/. Nothing is fetched and nothing is
 * imported: a small Markdown and a small mdoc, for exactly what those files
 * use, so a page that uses something else fails here rather than coming out
 * wrong.
 *
 * web/docs is checked in, and scripts/site-check.mjs fails the build when it
 * is not what this makes from the sources -- so the manual a panel serves is
 * the one in its release.
 */
import fs from 'node:fs';
import path from 'node:path';
import crypto from 'node:crypto';
import { fileURLToPath } from 'node:url';
import { diagram } from './diagram.mjs';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const rel = (...p) => path.join(ROOT, ...p);

export const version = () => /^VERSION = (\S+)$/m.exec(fs.readFileSync(rel('Makefile'), 'utf8'))[1];

const esc = (s) => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');

/* An anchor from a heading's words: "Debian's updates" is #debians-updates. */
export const slug = (s) => String(s).toLowerCase().replace(/<[^>]*>/g, '').replace(/&[a-z]+;/g, '')
  .replace(/['\u2019]/g, '').replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '');

/* ---------------------------------------------------------------- Markdown */

function inline(text, link) {
  const held = [];
  const hold = (html) => { held.push(html); return '\u0000' + (held.length - 1) + '\u0000'; };
  let s = text.replace(/`([^`]+)`/g, (_, c) => hold('<code>' + esc(c) + '</code>'));
  s = esc(s);
  s = s.replace(/\[([^\]]+)\]\(([^)\s]+)\)/g, (_, t, href) => {
    const to = link(href.replace(/&amp;/g, '&'));
    return hold(to === null ? t : '<a href="' + esc(to) + '">' + t + '</a>');
  });
  s = s.replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>');
  s = s.replace(/(^|[\s(])\*([^*\s][^*]*)\*/g, '$1<em>$2</em>');
  return s.replace(/\u0000(\d+)\u0000/g, (_, i) => held[Number(i)]).replace(/\u0000(\d+)\u0000/g, (_, i) => held[Number(i)]);
}

/* A diagram drawn in more than one place -- the manual and the site's home
 * page -- is kept once, in docs/diagrams/<name>.diagram, and named with
 * `use: <name>` as the whole of the block. */
export function sharedDiagram(src, file) {
  const m = /^\s*use:\s*([a-z0-9-]+)\s*$/.exec(src);
  if (!m) return src;
  const f = rel('docs', 'diagrams', m[1] + '.diagram');
  if (!fs.existsSync(f)) throw new Error(file + ': no diagram docs/diagrams/' + m[1] + '.diagram');
  return fs.readFileSync(f, 'utf8');
}

/* front matter, then the blocks this manual uses: headings to ###, paragraphs,
 * lists (a level), tables, fenced code, and diagrams (```diagram). Anything else is refused by name. */
export function markdown(src, file, link) {
  const m = /^---\n([\s\S]*?)\n---\n/.exec(src);
  if (!m) throw new Error(file + ': no front matter');
  const meta = {};
  for (const line of m[1].split('\n')) {
    const kv = /^([a-z]+):\s*(.*)$/.exec(line);
    if (!kv) throw new Error(file + ': front matter line "' + line + '"');
    meta[kv[1]] = kv[2];
  }
  const lines = src.slice(m[0].length).split('\n');
  const out = [];
  const heads = [];
  let i = 0;
  const para = [];
  const flush = () => { if (para.length) { out.push('<p>' + inline(para.join(' '), link) + '</p>'); para.length = 0; } };
  let figures = 0;
  while (i < lines.length) {
    const line = lines[i];
    if (/^```/.test(line)) {
      flush();
      const kind = line.slice(3).trim();
      if (kind && kind !== 'diagram' && kind !== 'sh') throw new Error(file + ': a "' + kind + '" block is not one this generator does (a diagram, sh, or plain code)');
      const body = [];
      i++;
      while (i < lines.length && !/^```/.test(lines[i])) body.push(lines[i++]);
      if (i >= lines.length) throw new Error(file + ': a code block is not closed');
      i++;
      // A diagram (1.192.0; scripts/diagram.mjs), drawn here as an SVG.
      out.push(kind === 'diagram' ? diagram(sharedDiagram(body.join('\n'), file), file, ++figures) : '<pre><code>' + esc(body.join('\n')) + '</code></pre>');
      continue;
    }
    const h = /^(#{1,3}) (.+)$/.exec(line);
    if (h) {
      flush();
      const level = h[1].length + 1; // # is the page's own title; the file's ## is an h2
      if (h[1].length === 1) throw new Error(file + ': the title is in the front matter, not a # heading');
      const id = slug(h[2]);
      if (heads.some((x) => x.id === id)) throw new Error(file + ': two headings make #' + id);
      heads.push({ level: h[1].length, id, text: h[2] });
      out.push('<h' + (level - 1) + ' id="' + id + '">' + inline(h[2], link) + '</h' + (level - 1) + '>');
      i++;
      continue;
    }
    if (/^\|/.test(line)) {
      flush();
      const rows = [];
      while (i < lines.length && /^\|/.test(lines[i])) rows.push(lines[i++]);
      if (rows.length < 2 || !/^\|[-| :]+\|$/.test(rows[1])) throw new Error(file + ': a table with no |---| line');
      const cells = (r) => r.replace(/^\||\|$/g, '').split('|').map((c) => c.trim());
      out.push('<div class="tablewrap"><table><thead><tr>' + cells(rows[0]).map((c) => '<th>' + inline(c, link) + '</th>').join('')
        + '</tr></thead><tbody>' + rows.slice(2).map((r) => '<tr>' + cells(r).map((c) => '<td>' + inline(c, link) + '</td>').join('') + '</tr>').join('')
        + '</tbody></table></div>');
      continue;
    }
    const li = /^(- |\d+\. )(.*)$/.exec(line);
    if (li) {
      flush();
      const ordered = li[1] !== '- ';
      const items = [];
      while (i < lines.length) {
        const it = /^(- |\d+\. )(.*)$/.exec(lines[i]);
        if (it && (it[1] !== '- ') === ordered) { items.push([it[2]]); i++; continue; }
        if (/^ {2,}\S/.test(lines[i]) && items.length) { items[items.length - 1].push(lines[i].trim()); i++; continue; }
        break;
      }
      const tag = ordered ? 'ol' : 'ul';
      out.push('<' + tag + '>' + items.map((x) => '<li>' + inline(x.join(' '), link) + '</li>').join('') + '</' + tag + '>');
      continue;
    }
    if (/^\s*$/.test(line)) { flush(); i++; continue; }
    if (/^(>|\s{4}|\* |\+ |<)/.test(line)) throw new Error(file + ': "' + line.slice(0, 40) + '" is Markdown this generator does not do');
    para.push(line.trim());
    i++;
  }
  flush();
  return { meta, html: out.join('\n'), heads };
}

/* ---------------------------------------------------------------- mdoc */

const ESCAPES = { '\\(em': '\u2014', '\\(en': '\u2013', '\\(lq': '\u201c', '\\(rq': '\u201d', '\\(aq': "'", '\\(mu': '\u00d7',
  '\\(ti': '~', '\\(ha': '^', '\\(bu': '\u2022', '\\(>=': '\u2265', '\\(<=': '\u2264', '\\(->': '\u2192', '\\(co': '\u00a9' };
const unescape = (s) => s.replace(/\\\(\S\S/g, (e) => { if (!(e in ESCAPES)) throw new Error('mdoc: escape ' + e); return ESCAPES[e]; })
  .replace(/\\&/g, '').replace(/\\e/g, '\\').replace(/\\-/g, '-').replace(/\\ /g, '\u00a0').replace(/\\\|/g, '');

const CALLABLE = new Set(['Ar', 'Cm', 'Ic', 'Fl', 'Pa', 'Xr', 'Ns', 'Op', 'Oo', 'Oc', 'Em', 'Sy', 'Ql', 'Li', 'Dq', 'Sq', 'Pq', 'Dv', 'Ev', 'Er', 'Va', 'Nm', 'No', 'Pf', 'Lk', 'Ms', 'Sx', 'Aq', 'Brq', 'Bq']);
const OPEN = new Set(['(', '[']);
const CLOSE = new Set([')', ']', ',', '.', ';', ':', '?', '!', '|']);

function tokens(s) {
  const out = [];
  const re = /"((?:[^"]|"")*)"|(\S+)/g;
  let m;
  while ((m = re.exec(s))) out.push(m[1] !== undefined ? m[1].replace(/""/g, '"') : m[2]);
  return out;
}

/* One macro line's words to HTML. Words join with a space, unless Ns, or the
 * word is closing punctuation, or the last was opening punctuation. */
function macroLine(toks, ctx) {
  const parts = [];
  let nospace = false;
  const push = (html, kind) => {
    if (parts.length && !nospace && kind !== 'close' && !(parts[parts.length - 1].kind === 'open')) parts.push({ html: ' ' });
    parts.push({ html, kind });
    nospace = false;
  };
  let i = 0;
  // Each macro takes the words up to the next callable macro or punctuation.
  const takeArgs = () => {
    const a = [];
    while (i < toks.length && !CALLABLE.has(toks[i]) && !CLOSE.has(toks[i]) && !OPEN.has(toks[i])) a.push(toks[i++]);
    return a;
  };
  const wrapRest = (open, close) => {
    // The rest of the line, inside open...close (Op, Dq, Sq, Pq, Aq, Brq, Bq).
    const restToks = [];
    let trail = [];
    let j = toks.length;
    while (j > i && CLOSE.has(toks[j - 1])) j--;
    for (let k = i; k < j; k++) restToks.push(toks[k]);
    trail = toks.slice(j);
    i = toks.length;
    push(open + macroLine(restToks, ctx) + close);
    for (const t of trail) push(esc(t), 'close');
  };
  while (i < toks.length) {
    const t = toks[i++];
    if (CLOSE.has(t)) { push(esc(t), 'close'); continue; }
    if (OPEN.has(t)) { push(esc(t), 'open'); continue; }
    if (!CALLABLE.has(t)) { push(esc(unescape(t))); continue; }
    switch (t) {
      case 'Ns': nospace = true; break;
      case 'No': { const a = takeArgs(); push(esc(unescape(a.join(' ')))); break; }
      case 'Ar': { const a = takeArgs(); (a.length ? a : ['file ...']).forEach((w, k) => { if (k) nospace = false; push('<var>' + esc(unescape(w)) + '</var>'); }); break; }
      case 'Fl': { const a = takeArgs(); push('<code>-' + esc(unescape(a.join(' '))) + '</code>'); break; }
      case 'Cm': case 'Ic': case 'Dv': case 'Ev': case 'Er': case 'Va': case 'Ms': {
        const a = takeArgs(); a.forEach((w) => push('<code>' + esc(unescape(w)) + '</code>')); break;
      }
      case 'Pa': { const a = takeArgs(); a.forEach((w) => push('<code class="path">' + esc(unescape(w)) + '</code>')); break; }
      case 'Li': case 'Ql': { const a = takeArgs(); push('<code>' + esc(unescape(a.join(' '))) + '</code>'); break; }
      case 'Em': { const a = takeArgs(); push('<em>' + esc(unescape(a.join(' '))) + '</em>'); break; }
      case 'Sy': { const a = takeArgs(); push('<strong>' + esc(unescape(a.join(' '))) + '</strong>'); break; }
      case 'Sx': { const a = takeArgs(); const w = unescape(a.join(' ')); push('<a href="#' + slug(w) + '">' + esc(w) + '</a>'); break; }
      case 'Nm': { const a = takeArgs(); push('<strong>' + esc(a.length ? unescape(a.join(' ')) : ctx.name) + '</strong>'); break; }
      case 'Xr': {
        const [n, sec] = takeArgs();
        const page = n + '.' + sec;
        const label = esc(n) + '(' + esc(sec) + ')';
        push(ctx.pages.has(page) ? '<a href="' + page + '.html">' + label + '</a>' : label);
        break;
      }
      case 'Lk': { const [u, ...rest] = takeArgs(); push('<a href="' + esc(u) + '">' + esc(rest.length ? rest.join(' ') : u) + '</a>'); break; }
      case 'Pf': { const p = toks[i++]; push(esc(p), OPEN.has(p) ? 'open' : undefined); nospace = true; break; }
      case 'Op': wrapRest('[', ']'); break;
      case 'Dq': wrapRest('\u201c', '\u201d'); break;
      case 'Sq': wrapRest('\u2018', '\u2019'); break;
      case 'Pq': wrapRest('(', ')'); break;
      case 'Aq': wrapRest('\u27e8', '\u27e9'); break;
      case 'Brq': wrapRest('{', '}'); break;
      case 'Bq': wrapRest('[', ']'); break;
      case 'Oo': push('[', 'open'); break;
      case 'Oc': push(']', 'close'); break;
      default: throw new Error('mdoc: ' + t);
    }
  }
  return parts.map((p) => p.html).join('');
}

const sentenceCase = (s) => s.charAt(0) + s.slice(1).toLowerCase();

export function mdoc(src, file, pages) {
  const lines = src.split('\n');
  const ctx = { name: '', pages };
  let title = '';
  let section = '';
  let desc = '';
  const out = [];
  const heads = [];
  let para = [];
  const lists = []; // { type: 'ul'|'dl'|'ol', open: bool }
  let inSyn = false;
  const flush = () => {
    if (!para.length) return;
    const html = para.join(' ');
    out.push(inSyn ? '<p class="syn">' + html + '</p>' : (lists.length ? html : '<p>' + html + '</p>'));
    para = [];
  };
  for (let n = 0; n < lines.length; n++) {
    const line = lines[n];
    if (line.startsWith('.\\"') || line === '.') continue;
    if (!line.startsWith('.')) { if (line.trim() === '') { flush(); continue; } para.push(esc(unescape(line))); continue; }
    const [mac, ...rest] = tokens(line.slice(1));
    switch (mac) {
      case 'Dd': case 'Os': break;
      case 'Dt': title = rest[0].toLowerCase(); section = rest[1]; break;
      case 'Sh': {
        flush();
        const t = sentenceCase(rest.join(' '));
        inSyn = rest.join(' ') === 'SYNOPSIS';
        const id = slug(t);
        heads.push({ level: 2, id, text: t });
        out.push('<h2 id="' + id + '">' + esc(t) + '</h2>');
        break;
      }
      case 'Ss': { flush(); const t = rest.join(' '); const id = slug(t); heads.push({ level: 3, id, text: t }); out.push('<h3 id="' + id + '">' + esc(t) + '</h3>'); break; }
      case 'Nm':
        if (!ctx.name) ctx.name = rest[0];
        if (inSyn) { flush(); para.push(macroLine(['Nm', ...rest.slice(rest[0] === ctx.name ? 1 : 0)], ctx)); }
        else para.push(macroLine(['Nm', ...rest], ctx));
        break;
      case 'Nd': desc = unescape(rest.join(' ')); para.push('\u2014 ' + esc(desc)); break;
      case 'Pp': flush(); break;
      case 'Bd': flush(); {
        const body = [];
        while (++n < lines.length && !lines[n].startsWith('.Ed')) body.push(unescape(lines[n]));
        out.push('<pre><code>' + esc(body.join('\n')) + '</code></pre>');
      } break;
      case 'Dl': flush(); out.push('<pre><code>' + macroLine(rest, ctx).replace(/<[^>]+>/g, '') + '</code></pre>'); break;
      case 'Bl': {
        flush();
        const type = rest.includes('-tag') ? 'dl' : rest.includes('-enum') ? 'ol' : rest.some((r) => r === '-bullet' || r === '-dash') ? 'ul' : null;
        if (!type) throw new Error(file + ': .Bl ' + rest.join(' '));
        lists.push({ type, open: false });
        out.push('<' + type + '>');
        break;
      }
      case 'It': {
        flush();
        const l = lists[lists.length - 1];
        if (!l) throw new Error(file + ': .It outside a list');
        if (l.type === 'dl') {
          if (l.open) out.push('</dd>');
          out.push('<dt>' + macroLine(rest, ctx) + '</dt><dd>');
        } else {
          if (l.open) out.push('</li>');
          out.push('<li>');
          if (rest.length) para.push(macroLine(rest, ctx));
        }
        l.open = true;
        break;
      }
      case 'El': {
        flush();
        const l = lists.pop();
        if (l.open) out.push(l.type === 'dl' ? '</dd>' : '</li>');
        out.push('</' + l.type + '>');
        break;
      }
      case 'Ex': para.push('The program exits 0 on success, and more than 0 if an error occurs.'); break;
      default:
        if (!CALLABLE.has(mac)) throw new Error(file + ':' + (n + 1) + ': .' + mac + ' is mdoc this generator does not do');
        para.push(macroLine([mac, ...rest], ctx));
    }
  }
  flush();
  if (lists.length) throw new Error(file + ': a .Bl is not closed');
  return { name: ctx.name || title, section, desc, html: out.join('\n'), heads };
}

/* ---------------------------------------------------------------- the pages */

const LOGO = () => fs.readFileSync(rel('design/brand/panel-logo-small.svg'), 'utf8').trim()
  .replace('<svg ', '<svg class="logo" aria-hidden="true" ').replace(/ role="img" aria-label="panel"/, '').replace(/<title>[^<]*<\/title>/, '');

const SECTIONS = ['Start', 'Using panel', 'The network', 'Storage and apps', 'This machine'];

// The sources: docs/ and man/, or others given (scripts/site-check.mjs tries broken ones).
function readDocs(dir = rel('docs')) {
  const files = fs.readdirSync(dir).filter((f) => f.endsWith('.md')).sort();
  return files.map((f) => ({ file: f, src: fs.readFileSync(path.join(dir, f), 'utf8') }));
}

function readMan(dir = rel('man')) {
  const files = fs.readdirSync(dir).filter((f) => /\.\d$/.test(f)).sort();
  return files.map((f) => ({ file: f, src: fs.readFileSync(path.join(dir, f), 'utf8') }));
}

/* Build every page's content once: the docs, the reference, and the links
 * between them, every one checked. mode: 'site' or 'panel'. */
export function build(mode, opts = {}) {
  // opts.ver: the version published, for a site of the pages alone (PAGES_ONLY).
  const ver = opts.ver || version();
  const docs = readDocs(opts.docsDir);
  const man = readMan(opts.manDir);
  const manNames = new Set(man.map((m) => m.file));
  const pages = new Map(); // out path (under docs/) -> { title, html, heads, ... }
  const problems = [];
  const links = []; // [from, to]
  const siteURL = opts.siteURL || '';

  const linker = (fromDir, from) => (href) => {
    if (/^https?:\/\//.test(href)) return href;
    if (href.startsWith('#')) { links.push([from, from + href]); return href; }
    const [p, hash] = href.split('#');
    if (p === '../download/index.md') {
      if (mode === 'site') return '../download/index.html' + (hash ? '#' + hash : '');
      return siteURL ? siteURL.replace(/\/$/, '') + '/download/' : null;
    }
    if (!p.endsWith('.md')) { problems.push(from + ': a link to ' + href + ' is not to a page of the manual'); return href; }
    const target = path.posix.normalize(path.posix.join(fromDir, p.replace(/\.md$/, '.html')));
    links.push([from, target + (hash ? '#' + hash : '')]);
    return path.posix.relative(fromDir || '.', target) + (hash ? '#' + hash : '');
  };

  for (const d of docs) {
    const out = d.file.replace(/\.md$/, '.html');
    const md = markdown(d.src, 'docs/' + d.file, linker('', out));
    if (!md.meta.title || !md.meta.section || md.meta.order === undefined) problems.push('docs/' + d.file + ': title, section and order are needed');
    if (!SECTIONS.includes(md.meta.section)) problems.push('docs/' + d.file + ': no section "' + md.meta.section + '"');
    pages.set(out, { kind: 'doc', title: md.meta.title, section: md.meta.section, order: Number(md.meta.order),
      description: md.meta.description || '', help: (md.meta.help || '').split(',').map((s) => s.trim()).filter(Boolean),
      html: md.html, heads: md.heads, lead: md.html.split(/<h2 /)[0] });
  }
  for (const m of man) {
    const out = 'reference/' + m.file + '.html';
    const page = mdoc(m.src, 'man/' + m.file, manNames);
    pages.set(out, { kind: 'man', title: page.name + '(' + page.section + ')', section: 'Reference', order: 0,
      description: page.desc, help: [], html: page.html, heads: page.heads });
  }
  // The reference's own index.
  const refRows = man.map((m) => {
    const p = pages.get('reference/' + m.file + '.html');
    return '<tr><td><a href="' + m.file + '.html">' + esc(p.title) + '</a></td><td>' + esc(p.description) + '</td></tr>';
  }).join('');
  pages.set('reference/index.html', { kind: 'ref', title: 'Reference', section: 'Reference', order: -1,
    description: 'The manual pages for the programs and for panel.conf.', help: [],
    html: '<p>The manual pages for panel\u2019s programs and its configuration file, as installed with it: <code>man panel.conf</code> on the machine shows the same.</p>'
      + '<div class="tablewrap"><table><thead><tr><th>Page</th><th>What it is</th></tr></thead><tbody>' + refRows + '</tbody></table></div>', heads: [] });

  // Every link goes somewhere, and every anchor is a heading there.
  for (const [from, to] of links) {
    const [p, hash] = to.split('#');
    const page = pages.get(p);
    if (!page) { problems.push(from + ': a link to ' + to + ', which is no page'); continue; }
    if (hash && !page.heads.some((h) => h.id === hash)) problems.push(from + ': a link to ' + to + ', which is no heading there');
  }
  // Each help topic once.
  const help = {};
  for (const [out, p] of pages) {
    for (const h of p.help) {
      if (help[h]) problems.push(out + ': help "' + h + '" is ' + help[h].page + '\u2019s already');
      help[h] = { page: out, title: p.title };
    }
  }
  return { ver, pages, problems, help };
}

/* A page's lead, as words for the panel's help drawer: paragraphs and list
 * items as plain text, no markup -- the drawer draws them with el(). */
function plainBlocks(html) {
  const blocks = [];
  const re = /<(p|li)>([\s\S]*?)<\/\1>/g;
  let m;
  while ((m = re.exec(html))) {
    const text = m[2].replace(/<[^>]+>/g, '').replace(/&quot;/g, '"').replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&amp;/g, '&');
    blocks.push(m[1] === 'li' ? { item: text } : { text });
  }
  return blocks;
}

export function helpJSON(built) {
  const out = {};
  for (const [topic, { page }] of Object.entries(built.help).sort()) {
    const p = built.pages.get(page);
    out[topic] = { title: p.title, page: 'docs/' + page, lead: plainBlocks(p.lead),
      sections: p.heads.filter((h) => h.level === 2).map((h) => ({ title: h.text.replace(/`/g, ''), anchor: h.id })) };
  }
  return JSON.stringify({ version: built.ver, topics: out }, null, 1) + '\n';
}

function navHTML(built, current, prefix) {
  const groups = [];
  for (const s of SECTIONS) {
    const items = [...built.pages].filter(([, p]) => p.section === s).sort((a, b) => a[1].order - b[1].order);
    groups.push('<p class="navhead">' + esc(s) + '</p><ul>' + items.map(([out, p]) =>
      '<li><a href="' + prefix + out + '"' + (out === current ? ' aria-current="page"' : '') + '>' + esc(p.title) + '</a></li>').join('') + '</ul>');
  }
  const refs = [...built.pages].filter(([, p]) => p.section === 'Reference').sort((a, b) => a[1].order - b[1].order || a[0].localeCompare(b[0]));
  groups.push('<p class="navhead">Reference</p><ul>' + refs.map(([out, p]) =>
    '<li><a href="' + prefix + out + '"' + (out === current ? ' aria-current="page"' : '') + '>' + esc(p.title) + '</a></li>').join('') + '</ul>');
  return groups.join('');
}

function head(title, description, up, extra = '') {
  return '<!doctype html>\n<html lang="en">\n<head>\n<meta charset="utf-8">\n'
    + '<meta name="viewport" content="width=device-width, initial-scale=1">\n'
    + '<title>' + esc(title) + '</title>\n'
    + (description ? '<meta name="description" content="' + esc(description) + '">\n' : '')
    + '<meta name="color-scheme" content="light dark">\n'
    + '<link rel="icon" href="' + up + 'brand/favicon.svg" type="image/svg+xml">\n'
    + '<link rel="icon" href="' + up + 'brand/favicon-32.png" sizes="32x32">\n'
    + '<link rel="apple-touch-icon" href="' + up + 'brand/apple-touch-icon.png">\n'
    + '<link rel="stylesheet" href="' + up + 'docs/site.css">\n' + extra + '</head>\n';
}

function topBar(mode, up, here) {
  const a = (href, label, key) => '<a href="' + href + '"' + (here === key ? ' aria-current="page"' : '') + '>' + label + '</a>';
  const links = mode === 'site'
    // index.html named, not a folder: the files open as they are too, from a disk or any host.
    ? a(up + 'features/index.html', 'Features', 'features') + a(up + 'docs/index.html', 'Manual', 'docs') + a(up + 'download/index.html', 'Download', 'download') + a(up + 'changelog/index.html', 'Changelog', 'changelog').replace('<a ', '<a class="cl" ')
    : a(up + 'docs/index.html', 'Manual', 'docs') + '<a href="' + up + '" class="back">Back to the panel</a>';
  return '<header class="top"><a class="brand" href="' + (mode === 'site' ? up + 'index.html' : up + 'docs/index.html') + '" aria-label="panel">' + LOGO() + '</a>'
    + '<nav class="toplinks" aria-label="Site">' + links + '</nav></header>\n';
}

/* The contact form (1.181.0, decisions 359-361): on the site when it has
 * a Turnstile site key (TURNSTILE_SITE_KEY) -- without one there is no
 * page and no link to it, rather than a form that cannot send. */
let contactKey = '';
export function setContactKey(key) { contactKey = String(key || ''); }

/* `up` is the way to the site's root from the page: the site's footer
 * links Legal (1.173.1), and Contact (1.181.0); the panel's own manual
 * has neither. Both link the source code (1.227.2). */
export const SOURCE = 'https://github.com/TrisDel/panel';
function foot(ver, mode, up = '') {
  return '<footer class="foot"><p>panel ' + esc(ver) + (mode === 'site'
    ? ' \u00b7 the manual is also on every panel, at <code>/docs</code> \u00b7 <a href="' + up + 'changelog/index.html">Changelog</a> \u00b7 <a href="' + up + 'legal/index.html">Legal</a>'
      + (contactKey ? ' \u00b7 <a href="' + up + 'contact/index.html">Contact</a>' : '')
    : ' \u00b7 the manual for this version') + ' \u00b7 <a href="' + SOURCE + '">Source code</a></p></footer>\n';
}

export function docPage(built, mode, out) {
  const p = built.pages.get(out);
  const depth = out.split('/').length - 1;
  const up = '../'.repeat(depth + 1); // from docs/<out> to the root
  const prefix = '../'.repeat(depth); // from docs/<out> to docs/
  const ordered = [...built.pages].filter(([, x]) => x.kind === 'doc')
    .sort((a, b) => SECTIONS.indexOf(a[1].section) - SECTIONS.indexOf(b[1].section) || a[1].order - b[1].order);
  const at = ordered.findIndex(([o]) => o === out);
  const prev = at > 0 ? ordered[at - 1] : null;
  const next = at >= 0 && at < ordered.length - 1 ? ordered[at + 1] : null;
  const toc = p.heads.filter((h) => h.level === 2); // the page's sections: ## in the manual, .Sh in a man page
  return head(p.title + ' \u2014 panel manual', p.description, up)
    + '<body class="docs">\n' + topBar(mode, up, 'docs')
    + '<div class="docgrid">\n<nav class="sidenav" id="contents" aria-label="Manual">' + navHTML(built, out, prefix) + '</nav>\n'
    + '<main class="doc"><article>\n<p class="crumb"><span>' + esc(p.section) + '</span><a class="jump" href="#contents">Every page</a></p>\n<h1>' + esc(p.title) + '</h1>\n'
    + (p.kind === 'man' ? '<p class="lede">' + esc(p.description) + '</p>\n' : '')
    + p.html + '\n</article>\n'
    + ((prev || next) ? '<nav class="pager" aria-label="Next and previous">'
      + (prev ? '<a class="prev" href="' + prefix + prev[0] + '"><span>Previous</span>' + esc(prev[1].title) + '</a>' : '<span></span>')
      + (next ? '<a class="next" href="' + prefix + next[0] + '"><span>Next</span>' + esc(next[1].title) + '</a>' : '') + '</nav>\n' : '')
    + '</main>\n'
    + (toc.length > 1 ? '<aside class="toc" aria-label="On this page"><p class="navhead">On this page</p><ul>'
      + toc.map((h) => '<li><a href="#' + h.id + '">' + esc(h.text.replace(/`/g, '')) + '</a></li>').join('') + '</ul></aside>\n' : '')
    + '</div>\n' + foot(built.ver, mode, up) + '</body>\n</html>\n';
}

/* ---------------------------------------------------------------- the site's own pages */

const DOWNLOADS = [
  { re: (v) => new RegExp('^panel-' + v.replace(/\./g, '\\.') + '-rpi4-trixie\\.img\\.xz$'), what: 'Raspberry Pi 4', how: 'An SD card image.', doc: 'install-raspberry-pi.html' },
  { re: (v) => new RegExp('^panel-' + v.replace(/\./g, '\\.') + '-nanopi-r5s-trixie\\.img\\.xz$'), what: 'NanoPi R5S', how: 'An SD card image. From there, panel installs itself onto the board.', doc: 'install-nanopi-r5s.html' },
  { re: (v) => new RegExp('^panel-' + v.replace(/\./g, '\\.') + '-trixie-amd64-live\\.iso$'), what: 'Generic x86 PC', how: 'A USB stick image for any 64-bit PC, or a virtual machine. Try it first, then install it from your browser.', doc: 'install-pc.html' },
  { re: (v) => new RegExp('^panel-' + v.replace(/\./g, '\\.') + '-linux-amd64\\.tar\\.gz$'), what: 'Update, amd64', how: 'The release for an x86 PC. Your panel finds it by itself, or you can upload it on Maintenance. It also installs on Debian 12 or 13.', doc: 'install-debian.html' },
  { re: (v) => new RegExp('^panel-' + v.replace(/\./g, '\\.') + '-linux-arm64\\.tar\\.gz$'), what: 'Update, arm64', how: 'The release for a Raspberry Pi or a NanoPi. Your panel finds it by itself, or you can upload it on Maintenance.', doc: 'maintenance.html#updates' },
  { re: (v) => new RegExp('^panel-relay-' + v.replace(/\./g, '\\.') + '\\.tar\\.gz$'), what: 'panel-relay', how: 'For a small rented server, so you can reach your panels from anywhere.', doc: 'relay.html' },
];

/* A kind of download whatever its version, the version caught (1.207.1):
 * an image built for an earlier release goes on being offered while a
 * newer release has none of its own. */
export function anyVersion(d) {
  return new RegExp(d.re('VERSION').source.replace('VERSION', '(\\d+\\.\\d+\\.\\d+)'));
}

/* The images and panel-relay this version didn't build, carried from what
 * is published (1.207.1): each the newest of its kind there, said as of
 * its own version. The releases themselves are never carried -- a panel
 * updating must find this version's. */
export const CARRIED = new Set(['Raspberry Pi 4', 'NanoPi R5S', 'Generic x86 PC', 'panel-relay']);
export function carryForward(dl, published, ver) {
  if (!published) return dl;
  const found = dl.found.slice();
  const missing = [];
  for (const what of dl.missing) {
    const was = published.dl.found.find((d) => d.what === what);
    if (!CARRIED.has(what) || !was) { missing.push(what); continue; }
    found.push({ ...was, carried: true });
  }
  found.sort((a, b) => DOWNLOADS.findIndex((d) => d.what === a.what) - DOWNLOADS.findIndex((d) => d.what === b.what));
  return { found, missing, ver };
}

const human = (n) => (n >= 1e9 ? (n / 1e9).toFixed(1) + ' GB' : n >= 1e6 ? Math.round(n / 1e6) + ' MB' : Math.round(n / 1e3) + ' kB');

/* The files of this version in dist/, each with its .sha256 (made when it is
 * missing), and the ones missing named. */
export function downloads(dist, ver) {
  const have = fs.existsSync(dist) ? fs.readdirSync(dist) : [];
  const found = [];
  const missing = [];
  for (const d of DOWNLOADS) {
    const f = have.find((x) => d.re(ver).test(x));
    if (!f) { missing.push(d.what); continue; }
    const full = path.join(dist, f);
    const sumFile = full + '.sha256';
    let sum;
    if (fs.existsSync(sumFile)) sum = fs.readFileSync(sumFile, 'utf8').trim().split(/\s+/)[0];
    else {
      const h = crypto.createHash('sha256');
      const fd = fs.openSync(full, 'r');
      const buf = Buffer.alloc(1 << 20);
      let n;
      while ((n = fs.readSync(fd, buf, 0, buf.length, null)) > 0) h.update(buf.subarray(0, n));
      fs.closeSync(fd);
      sum = h.digest('hex');
    }
    found.push({ ...d, file: f, full, size: fs.statSync(full).size, sum, ver });
  }
  return { found, missing };
}

/* latest.json (1.174.0, decisions 319-322): the version, and each
 * architecture's release with its size and SHA-256 -- what a panel reads
 * each day to find a new version. Only the releases, not the images. */
export function latestIndex(dl, ver) {
  const files = {};
  for (const d of dl.found) {
    const m = /-linux-([a-z0-9]+)\.tar\.gz$/.exec(d.file);
    if (m && d.file.startsWith('panel-' + ver + '-')) files[m[1]] = { file: d.file, size: d.size, sha256: d.sum };
  }
  return Object.keys(files).length ? Buffer.from(JSON.stringify({ version: ver, files }) + '\n') : null;
}

/* The signature of those exact bytes, latest.json.sig: Ed25519, by the key
 * on the build machine (SIGNING_KEY, its file), refused unless it is the
 * one whose public half this tree builds into every panel
 * (internal/relsign/keys/release.pub) -- a list signed by another would be
 * refused by every panel, which is worse than no list. */
// pubOf is a release.pub's text: none when it is not there.
const pubOf = (f) => (fs.existsSync(f) ? fs.readFileSync(f, 'utf8') : '');

export function signIndex(bytes, keyPem, pubText) {
  const priv = crypto.createPrivateKey(keyPem);
  const raw = crypto.createPublicKey(priv).export({ type: 'spki', format: 'der' }).subarray(-32).toString('base64');
  if (!pubText.trim()) throw new Error('internal/relsign/keys/release.pub is not there: node scripts/release-key.mjs new (or restore), then build the releases again');
  if (raw !== pubText.trim()) throw new Error('SIGNING_KEY is not the key in internal/relsign/keys/release.pub, so no panel would believe what it signs');
  return crypto.sign(null, bytes, priv).toString('base64') + '\n';
}

/* download/files.json (1.205.4): what the download page lists, published
 * with the site, so a site of the pages alone (PAGES_ONLY) can list the same
 * files again without having them. */
export function downloadManifest(dl, ver, where = '') {
  return JSON.stringify({ version: ver, where, files: dl.found.map((d) => ({ file: d.file, size: d.size, sum: d.sum })) }, null, 1) + '\n';
}

/* The published downloads, as downloads() gives them, from that list; or,
 * where a site from before it has none, from its download page itself. */
export function publishedDownloads(text, isJSON) {
  let man;
  if (isJSON) man = JSON.parse(text);
  else {
    const ver = (/<h1>Download panel (\d+\.\d+\.\d+)<\/h1>/.exec(text) || [])[1];
    if (!ver) throw new Error('the published download page names no version');
    const files = [];
    let where = '';
    const row = /<a class="btn primary" href="([^"]*)" download>[\s\S]*?<code>([^<]+)<\/code> \u00b7 ([\d.]+) (GB|MB|kB)[\s\S]*?<span>SHA-256<\/span> <code>([0-9a-f]{64})<\/code>/g;
    let m;
    while ((m = row.exec(text))) {
      const href = m[1].replace(/&amp;/g, '&');
      if (href.endsWith(m[2])) where = href.slice(0, -m[2].length);
      files.push({ file: m[2], size: Number(m[3]) * { GB: 1e9, MB: 1e6, kB: 1e3 }[m[4]], sum: m[5] });
    }
    man = { version: ver, where, files };
  }
  if (!/^\d+\.\d+\.\d+$/.test(man.version || '')) throw new Error('the published downloads name no version');
  const found = [];
  const missing = [];
  // The newest of each kind (1.209.2): a bucket holds several versions.
  const verOf = (f) => (/(\d+\.\d+\.\d+)/.exec(f) || [, '0.0.0'])[1];
  const files = (man.files || []).slice().sort((a, b) => versionCmp(verOf(b.file), verOf(a.file)));
  for (const d of DOWNLOADS) {
    const f = files.find((x) => anyVersion(d).test(x.file));
    if (f) found.push({ ...d, file: f.file, size: f.size, sum: f.sum, ver: anyVersion(d).exec(f.file)[1] });
    else missing.push(d.what);
  }
  return { ver: man.version, where: man.where || '', dl: { found, missing } };
}

/* where: the files' address -- next to the page (''), or elsewhere (the
 * downloads' own address, an R2 bucket's: decision 311), the files too big
 * for where the site is. */
export function downloadPage(built, dl, where = '') {
  const at = (f) => (where ? where.replace(/\/+$/, '') + '/' : '') + f;
  const howOf = (d) => d.how + (d.ver && d.ver !== built.ver
    ? ' Built as panel ' + d.ver + (d.what === 'panel-relay' ? '.' : '; once it runs, it updates itself to ' + built.ver + '.') : '');
  const rows = dl.found.map((d) => '<div class="dlrow"><div class="dlwhat"><p class="dlname">' + esc(d.what) + '</p><p class="dlhow">' + esc(howOf(d))
    + ' <a href="../docs/' + d.doc + '">How to install</a></p></div>'
    + '<div class="dlfile"><a class="btn primary" href="' + esc(at(d.file)) + '" download>Download</a><p class="dlmeta"><code>' + esc(d.file) + '</code> \u00b7 ' + human(d.size)
    + '</p><p class="dlsum"><span>SHA-256</span> <code>' + d.sum + '</code> \u00b7 <a href="' + esc(at(d.file)) + '.sha256">.sha256</a></p></div></div>').join('\n');
  return head('Download \u2014 panel', 'Images and releases of panel ' + built.ver + '.', '../')
    + '<body class="site">\n' + topBar('site', '../', 'download')
    + '<main class="wide"><h1>Download panel ' + esc(built.ver) + '</h1>\n'
    + '<p class="lede">Before you write it to a card or stick, check what you downloaded against its SHA-256: <code>sha256sum -c &lt;file&gt;.sha256</code>. Each download has a page in the manual on how to install it.</p>\n'
    + (rows ? '<div class="dllist">' + rows + '</div>' : '<p class="dlnone">The images for this version aren’t published yet.</p>')
    + '\n</main>\n' + foot(built.ver, 'site', '../') + '</body>\n</html>\n';
}

/* The release notes (CHANGELOG.md, since 1.222.1): "## X.Y.Z" or
 * "## X.Y.Z — date", then "### Added" and the like, each a list. upto: the
 * newest version to list -- the one published, for a site of the pages
 * alone, so the changelog names nothing that can't be downloaded. Each
 * entry: its version, its date ("" when none), its sections. */
export function changelogEntries(upto = '', src = fs.readFileSync(rel('CHANGELOG.md'), 'utf8')) {
  const out = [];
  let cur = null;
  let sec = null;
  for (const line of src.split('\n')) {
    const h = /^## (\d+\.\d+\.\d+)(?: \u2014 (.+))?\s*$/.exec(line);
    if (h) {
      cur = { v: h[1], date: h[2] || '', sections: [] };
      sec = null;
      if (!upto || versionCmp(cur.v, upto) <= 0) out.push(cur);
      continue;
    }
    if (/^## /.test(line)) { cur = null; sec = null; continue; }
    if (!cur) continue;
    const s = /^### (.+)$/.exec(line);
    if (s) { sec = { title: s[1].trim(), items: [] }; cur.sections.push(sec); continue; }
    if (!sec) continue;
    if (/^- /.test(line)) sec.items.push(line.slice(2).trim());
    else if (/^\s+\S/.test(line) && sec.items.length) sec.items[sec.items.length - 1] += ' ' + line.trim();
  }
  return out;
}

export const versionCmp = (a, b) => {
  const x = a.split('.').map(Number), y = b.split('.').map(Number);
  for (let i = 0; i < 3; i++) if ((x[i] || 0) !== (y[i] || 0)) return (x[i] || 0) - (y[i] || 0);
  return 0;
};

export function changelogPage(built) {
  const entries = changelogEntries(built.upto || '');
  const blocks = entries.map((e) => '<section class="clentry"><h2 id="v' + e.v.replace(/\./g, '-') + '">' + esc(e.v)
    + (e.date ? ' <span class="cldate">' + esc(e.date) + '</span>' : '') + '</h2>'
    + e.sections.map((s) => '<h3>' + esc(s.title) + '</h3><ul>' + s.items.map((i) => '<li>' + inline(i, (x) => x) + '</li>').join('') + '</ul>').join('')
    + '</section>').join('\n');
  return head('Changelog \u2014 panel', 'What changed in each version of panel, newest first.', '../')
    + '<body class="site">\n' + topBar('site', '../', 'changelog')
    + '<main class="wide"><h1>Changelog</h1>\n<p class="lede">What changed in each version, newest first.</p>\n'
    + blocks + '\n<p class="clolder">Versions before 1.200.0 are in the release archives.</p>\n</main>\n' + foot(built.ver, 'site', '../') + '</body>\n</html>\n';
}

/* What the downloads are built from, read out of the scripts that build
 * them, so the Legal page names what is actually in them. */
const DEBIAN = { bookworm: '12 (bookworm)', trixie: '13 (trixie)', forky: '14 (forky)' };
export function buildPins(read = (f) => fs.readFileSync(rel(f), 'utf8')) {
  const pick = (text, name, file) => {
    const m = new RegExp('^' + name + '=(?:\\$\\{' + name + ':-)?([^}\\s]+)\\}?$', 'm').exec(text);
    if (!m) throw new Error(file + ' has no ' + name);
    return m[1];
  };
  const uboot = read('scripts/r5s-uboot.sh');
  const suite = pick(read('scripts/pi-image.sh'), 'SUITE', 'scripts/pi-image.sh');
  if (!DEBIAN[suite]) throw new Error('scripts/pi-image.sh builds ' + suite + ', which the Legal page has no number for');
  return {
    debian: DEBIAN[suite],
    uboot_tag: pick(uboot, 'UBOOT_TAG', 'scripts/r5s-uboot.sh'),
    uboot_commit: pick(uboot, 'UBOOT_COMMIT', 'scripts/r5s-uboot.sh'),
    tfa_tag: pick(uboot, 'TFA_TAG', 'scripts/r5s-uboot.sh'),
    tfa_commit: pick(uboot, 'TFA_COMMIT', 'scripts/r5s-uboot.sh'),
    rkbin_commit: pick(uboot, 'RKBIN_COMMIT', 'scripts/r5s-uboot.sh'),
    ddr_blob: pick(uboot, 'DDR_BLOB', 'scripts/r5s-uboot.sh'),
  };
}

export function legalPage(built, body = fs.readFileSync(rel('site/legal.html'), 'utf8'), pins = buildPins()) {
  const filled = body.replace(/\{\{(\w+)\}\}/g, (all, k) => {
    const val = pins[k];
    if (val === undefined) throw new Error('site/legal.html: {{' + k + '}} is not known');
    return esc(val);
  });
  return head('Legal \u2014 panel', 'The terms panel is given under, and the software inside it.', '../')
    + '<body class="site">\n' + topBar('site', '../', 'legal') + filled + foot(built.ver, 'site', '../') + '</body>\n</html>\n';
}

export function contactPage(built, body = fs.readFileSync(rel('site/contact.html'), 'utf8')) {
  if (!contactKey) throw new Error('the contact page needs a Turnstile site key (TURNSTILE_SITE_KEY)');
  return head('Contact \u2014 panel', 'Write to the person who makes panel: feedback, a request, or a problem.', '../')
    + '<body class="site">\n' + topBar('site', '../', 'contact') + body.replace(/\{\{sitekey\}\}/g, esc(contactKey))
    + foot(built.ver, 'site', '../') + '</body>\n</html>\n';
}

export function homePage(built) {
  let n = 0;
  const body = fs.readFileSync(rel('site/home.html'), 'utf8').replace(/\{\{version\}\}/g, esc(built.ver))
    .replace(/\{\{diagram ([a-z0-9-]+)\}\}/g, (_, name) => diagram(sharedDiagram('use: ' + name, 'site/home.html'), 'site/home.html', ++n));
  return head('panel \u2014 your home network, in plain words', 'panel turns a small computer into your router, your NAS and the home of your own apps, and tells you what is going on in plain words.', '')
    + '<body class="site home">\n' + topBar('site', '', 'home') + body + foot(built.ver, 'site') + '</body>\n</html>\n';
}

/* The features (1.199.1): everything panel does, grouped by what it is for,
 * a line each and the manual linked. site/features.html, as the home page
 * is site/home.html. */
export function featuresPage(built) {
  const body = fs.readFileSync(rel('site/features.html'), 'utf8').replace(/\{\{version\}\}/g, esc(built.ver));
  return head('Features \u2014 panel', 'Everything panel does for your home network: devices, networks that cannot see each other, the family, files, apps, several panels, and changes that cannot lock you out.', '../')
    + '<body class="site features">\n' + topBar('site', '../', 'features') + body + foot(built.ver, 'site', '../') + '</body>\n</html>\n';
}

/* ---------------------------------------------------------------- writing */

function write(file, text) {
  fs.mkdirSync(path.dirname(file), { recursive: true });
  fs.writeFileSync(file, text);
}

function copy(from, to) {
  fs.mkdirSync(path.dirname(to), { recursive: true });
  fs.copyFileSync(from, to);
}

/* The manual's files, as { 'relative/path': contents }, for the panel or the site. */
export function manualFiles(mode, opts = {}) {
  const built = build(mode, opts);
  if (built.problems.length) throw new Error(built.problems.join('\n'));
  const files = {};
  for (const out of built.pages.keys()) files[out] = docPage(built, mode, out);
  files['site.css'] = fs.readFileSync(rel('site/site.css'), 'utf8');
  if (mode === 'panel') files['help.json'] = helpJSON(built);
  return { built, files };
}

/* What the site at siteURL offers now: its download/files.json, or its
 * download page on a site from before 1.205.4. */
async function readPublished(siteURL) {
  const base = siteURL.replace(/\/+$/, '');
  let res = await fetch(base + '/download/files.json');
  if (res.ok) return publishedDownloads(await res.text(), true);
  res = await fetch(base + '/download/');
  if (!res.ok) throw new Error(base + '/download/ answered ' + res.status + ': nothing to say what is published');
  return publishedDownloads(await res.text(), false);
}

async function main() {
  const [mode = 'site', outArg] = process.argv.slice(2);
  if (mode !== 'site' && mode !== 'panel') { console.error('usage: site.mjs site|panel [out]'); process.exit(2); }
  const siteURL = process.env.SITE_URL || '';
  if (mode === 'site') setContactKey(process.env.TURNSTILE_SITE_KEY || '');
  /* PAGES_ONLY=1 (1.205.4): the pages again -- home, manual, changelog --
   * with the downloads already published, read from the site at SITE_URL:
   * no release built, nothing uploaded, latest.json left as it is. The
   * version shown, and the changelog's newest, are the published one. */
  let published = null;
  if (mode === 'site' && process.env.PAGES_ONLY === '1') {
    if (!siteURL) throw new Error('PAGES_ONLY needs SITE_URL: the published site, to read its downloads from');
    published = await readPublished(siteURL);
    if (!published.dl.found.length) throw new Error(base + '/download/ lists no files: build and publish a release instead');
    console.log('the pages alone, beside ' + published.ver + ' as published: ' + published.dl.found.map((d) => d.file).join(', '));
  }
  const { built, files } = manualFiles(mode, { siteURL, ver: published ? published.ver : '' });
  if (published) built.upto = published.ver;
  if (mode === 'panel') {
    const out = path.resolve(outArg || rel('web/docs'));
    fs.rmSync(out, { recursive: true, force: true });
    for (const [f, text] of Object.entries(files)) write(path.join(out, f), text);
    console.log('the manual: ' + Object.keys(files).length + ' files in ' + path.relative(ROOT, out));
    return;
  }
  const out = path.resolve(outArg || rel('dist/site'));
  fs.rmSync(out, { recursive: true, force: true });
  for (const [f, text] of Object.entries(files)) write(path.join(out, 'docs', f), text);
  write(path.join(out, 'index.html'), homePage(built));
  write(path.join(out, 'features', 'index.html'), featuresPage(built));
  write(path.join(out, 'changelog', 'index.html'), changelogPage(built));
  write(path.join(out, 'legal', 'index.html'), legalPage(built));
  if (contactKey) {
    write(path.join(out, 'contact', 'index.html'), contactPage(built));
    copy(rel('site/contact-page.js'), path.join(out, 'contact', 'contact.js'));
  } else {
    console.log('no contact form: TURNSTILE_SITE_KEY is not set (README, "The website\u2019s contact form")');
  }
  if (published) {
    write(path.join(out, 'download', 'index.html'), downloadPage(built, published.dl, published.where));
    write(path.join(out, 'download', 'files.json'), downloadManifest(published.dl, published.ver, published.where));
    for (const f of fs.readdirSync(rel('web/brand'))) copy(rel('web/brand', f), path.join(out, 'brand', f));
    for (const f of fs.readdirSync(rel('web/fonts'))) copy(rel('web/fonts', f), path.join(out, 'fonts', f));
    for (const f of fs.readdirSync(rel('site/img'))) copy(rel('site/img', f), path.join(out, 'img', f));
    console.log('the site: ' + path.relative(ROOT, out) + ' -- the pages, with ' + published.ver + '\u2019s downloads as published');
    return;
  }
  let dl = downloads(path.resolve(process.env.SITE_DIST || rel('dist')), built.ver);
  /* A release without images (1.207.1): the images and panel-relay last
   * published go on being offered, as of their own version, and are kept
   * in the bucket (scripts/site-prune.sh reads files.json). Read from the
   * site at SITE_URL; without it, or when it can't be read, only what was
   * built here is offered. */
  /* Read from the bucket's own list when publish.sh gives one
   * (PUBLISHED_LIST, 1.209.2): the files are there, whatever the live
   * site says or lets a script read. Then the site at SITE_URL. Neither
   * readable, a release missing its images is not published at all: the
   * operator's "make updates" dropped them from the page, and pruning then
   * deleted them from the bucket. ALLOW_DROPPING=1 publishes anyway. */
  const builtRelease = dl.found.some((d) => !CARRIED.has(d.what));
  if (builtRelease && dl.missing.some((w) => CARRIED.has(w))) {
    try {
      let was = null;
      if (!process.env.PUBLISHED_LIST && !siteURL) {
        // Built here, not published (no publish.sh): nothing to drop.
        if (process.env.PUBLISHING !== '1') throw Object.assign(new Error('not publishing'), { empty: true });
        throw new Error('neither the bucket could be listed nor SITE_URL is set');
      }
      if (process.env.PUBLISHED_LIST) {
        const list = JSON.parse(fs.readFileSync(process.env.PUBLISHED_LIST, 'utf8'));
        // An empty bucket has nothing to carry: a first release.
        if ((list.files || []).length) was = publishedDownloads(JSON.stringify(list), true);
      } else {
        was = await readPublished(siteURL);
      }
      if (!was) throw Object.assign(new Error('nothing published yet'), { empty: true });
      const before = dl.found.length;
      dl = carryForward(dl, was, built.ver);
      const carried = dl.found.filter((d) => d.carried);
      if (carried.length) console.log('carried, as published (' + was.ver + '): ' + carried.map((d) => d.file).join(', '));
      else if (dl.found.length === before) console.log('nothing to carry from the published site');
    } catch (err) {
      if (err.empty) {
        console.log('nothing published yet: only what was built here is offered');
      } else if (process.env.ALLOW_DROPPING !== '1') {
        throw new Error('the published downloads could not be read (' + (err.message || err) + '), and this release has no '
          + dl.missing.filter((w) => CARRIED.has(w)).join(', ') + ' of its own: not publishing, so nothing is dropped or pruned. '
          + 'ALLOW_DROPPING=1 publishes only what was built.');
      } else {
        console.log('WARNING: the published downloads could not be read (' + (err.message || err) + '): only what was built here is offered (ALLOW_DROPPING=1)');
      }
    }
  }
  /* DOWNLOAD_URL: the files are put somewhere of their own (an R2 bucket,
   * decision 311), and the page links there; they are gathered, each with
   * its .sha256, in <out>-uploads for scripts/site-upload.sh. Without it,
   * next to the page. */
  const where = process.env.DOWNLOAD_URL || '';
  const dlDir = where ? out + '-uploads' : path.join(out, 'download');
  if (where) fs.rmSync(dlDir, { recursive: true, force: true });
  write(path.join(out, 'download', 'index.html'), downloadPage(built, dl, where));
  write(path.join(out, 'download', 'files.json'), downloadManifest(dl, built.ver, where));
  for (const d of dl.found) {
    if (d.carried) continue; // already in the bucket
    const to = path.join(dlDir, d.file);
    fs.mkdirSync(dlDir, { recursive: true });
    try { fs.linkSync(d.full, to); } catch { copy(d.full, to); }
    write(to + '.sha256', d.sum + '  ' + d.file + '\n');
  }
  /* The list a panel looks at each day, signed; with the downloads, in
   * their bucket. A release to publish and no key to sign its list is
   * refused: the panels would not see it. */
  const latest = where ? latestIndex(dl, built.ver) : null;
  if (latest) {
    const keyFile = process.env.SIGNING_KEY || '';
    if (!keyFile) throw new Error('SIGNING_KEY is not set: the file of the key that signs latest.json (node scripts/release-key.mjs new made it)');
    const sig = signIndex(latest, fs.readFileSync(keyFile, 'utf8'), pubOf(process.env.RELEASE_PUB || rel('internal/relsign/keys/release.pub')));
    write(path.join(dlDir, 'latest.json'), latest);
    write(path.join(dlDir, 'latest.json.sig'), sig);
    console.log('latest.json: ' + built.ver + ' for ' + Object.keys(JSON.parse(latest).files).join(', ') + ', signed');
  }
  if (where && dl.found.length) console.log('the downloads, for ' + where + ': ' + path.relative(ROOT, dlDir) + ' (sh scripts/site-upload.sh puts them there)');
  for (const f of fs.readdirSync(rel('web/brand'))) copy(rel('web/brand', f), path.join(out, 'brand', f));
  for (const f of fs.readdirSync(rel('web/fonts'))) copy(rel('web/fonts', f), path.join(out, 'fonts', f));
  for (const f of fs.readdirSync(rel('site/img'))) copy(rel('site/img', f), path.join(out, 'img', f));
  console.log('the site: ' + path.relative(ROOT, out) + ' -- ' + dl.found.length + ' download' + (dl.found.length === 1 ? '' : 's')
    + (dl.missing.length ? '; not in dist/ for ' + built.ver + ': ' + dl.missing.join(', ') : ''));
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main().catch((err) => { console.error(err.message || err); process.exit(1); });
}

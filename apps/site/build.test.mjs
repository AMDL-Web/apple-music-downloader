import assert from 'node:assert/strict';
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { after, before, describe, test } from 'node:test';
import { fileURLToPath } from 'node:url';

import { LANGS, PRIVATE_ADDRESS, build, loadContent } from './build.mjs';
import { MCP_TOOLS } from './mocks.mjs';
import { OG_SIZE, findChrome, pngSize, renderOg } from './og.mjs';

const here = path.dirname(fileURLToPath(import.meta.url));
const repo = (...p) => fs.readFileSync(path.join(here, '..', '..', ...p), 'utf8');

describe('content', () => {
  // Both languages render from one template, so they need the same shape.
  const shape = (value, at) => {
    if (Array.isArray(value)) return value.map((v, i) => shape(v, `${at}[${i}]`));
    if (value && typeof value === 'object') return Object.fromEntries(Object.entries(value).map(([k, v]) => [k, shape(v, `${at}.${k}`)]));
    assert.equal(typeof value, 'string', `${at} is not a string`);
    assert.notEqual(value.trim(), '', `${at} is empty`);
    return typeof value;
  };

  test('every language has the same keys and list lengths, and no empty strings', () => {
    const [first, ...rest] = LANGS.map((l) => shape(loadContent(l.code), l.code));
    for (const other of rest) assert.deepEqual(other, first);
  });

  // The page lists the MCP server's tools; capability.go is where they are
  // declared, so a tool added or renamed there shows up here.
  test('the page lists exactly the MCP tools capability.go declares', () => {
    const src = repo('internal', 'capability', 'capability.go');
    const declared = [...new Set([...src.matchAll(/Tool: "([a-z_]+)"/g)].map((m) => m[1]))].sort();
    assert.deepEqual(Object.values(MCP_TOOLS).flat().sort(), declared);
    for (const lang of LANGS) {
      const { caption, tools } = loadContent(lang.code).apps.agents;
      for (const text of [caption, tools]) {
        assert.ok(text.match(/\d+/g)?.includes(String(declared.length)), `${lang.code} has an outdated capability count`);
      }
    }
  });
});

describe('Open Graph card', () => {
  test('pngSize reads a PNG header and rejects other files', () => {
    const head = Buffer.alloc(24);
    head.write('\x89PNG\r\n\x1a\n', 0, 'latin1');
    head.write('IHDR', 12, 'ascii');
    head.writeUInt32BE(1200, 16);
    head.writeUInt32BE(630, 20);
    assert.deepEqual(pngSize(head), { width: 1200, height: 630 });
    assert.throws(() => pngSize(Buffer.from('not an image at all, honestly')), /not a PNG/);
  });

  let chrome = '';
  try {
    chrome = findChrome();
  } catch {}
  test('Chrome draws it at its size', { skip: !chrome && 'no Chrome here' }, () => {
    const out = fs.mkdtempSync(path.join(os.tmpdir(), 'amdl-og-'));
    try {
      assert.deepEqual(pngSize(fs.readFileSync(renderOg(out, { chrome }))), OG_SIZE);
    } finally {
      fs.rmSync(out, { recursive: true, force: true });
    }
  });
});

describe('built site', () => {
  let out;
  let pages;
  before(() => {
    out = fs.mkdtempSync(path.join(os.tmpdir(), 'amdl-site-'));
    build({ out, base: 'https://example.org/amdl/' });
    pages = Object.fromEntries([...LANGS.map((l) => `${l.code}/index.html`), 'index.html'].map((p) => [p, fs.readFileSync(path.join(out, p), 'utf8')]));
  });
  after(() => fs.rmSync(out, { recursive: true, force: true }));

  test('the site is its pages and the favicon, with no app inside', () => {
    assert.deepEqual(fs.readdirSync(out).sort(), ['en', 'favicon.svg', 'index.html', 'zh-CN']);
    for (const lang of LANGS) {
      assert.doesNotMatch(pages[`${lang.code}/index.html`], /<iframe|<img |srcset=|demo\//);
    }
  });

  test('each language page declares its language and links the other', () => {
    for (const lang of LANGS) {
      const html = pages[`${lang.code}/index.html`];
      assert.match(html, new RegExp(`<html lang="${lang.code}">`));
      assert.match(html, new RegExp(`<link rel="canonical" href="https://example.org/amdl/${lang.code}/">`));
      assert.match(html, /<link rel="alternate" hreflang="x-default" href="https:\/\/example.org\/amdl\/">/);
      for (const other of LANGS) {
        assert.match(html, new RegExp(`<link rel="alternate" hreflang="${other.code}" href="https://example.org/amdl/${other.code}/">`));
      }
    }
  });

  test('the root page offers every language and carries Open Graph & Twitter card metadata', () => {
    const root = pages['index.html'];
    for (const lang of LANGS) assert.match(root, new RegExp(`href="${lang.code}/"`));
    assert.match(root, /<meta property="og:title" content="AMDL — Self-hosted Apple Music downloader">/);
    assert.match(root, /<meta property="og:description" content="[^"]+">/);
    assert.match(root, /<meta property="og:url" content="https:\/\/example\.org\/amdl\/">/);
    assert.match(root, /<meta property="og:image" content="https:\/\/example\.org\/amdl\/og\.png">/);
    assert.match(root, /<meta property="og:image:width" content="1200">/);
    assert.match(root, /<meta property="og:image:height" content="630">/);
    assert.match(root, /<meta name="twitter:card" content="summary_large_image">/);
    assert.match(root, /<meta name="twitter:image" content="https:\/\/example\.org\/amdl\/og\.png">/);
  });

  test('every local link and anchor resolves', () => {
    for (const [page, html] of Object.entries(pages)) {
      const ids = new Set([...html.matchAll(/\sid="([^"]+)"/g)].map((m) => m[1]));
      for (const [, ref] of html.matchAll(/\s(?:href|src)="([^"]+)"/g)) {
        if (/^https?:/.test(ref)) continue;
        if (ref.startsWith('#')) {
          assert.ok(ids.has(ref.slice(1)), `${page}: no element with id ${ref}`);
          continue;
        }
        const target = path.join(out, path.dirname(page), ref);
        const file = ref.endsWith('/') ? path.join(target, 'index.html') : target;
        assert.ok(fs.existsSync(file), `${page}: ${ref} does not exist`);
      }
      for (const [, id] of html.matchAll(/url\(#([^)]+)\)/g)) assert.ok(ids.has(id), `${page}: no element with id ${id}`);
      for (const [, id] of html.matchAll(/aria-(?:controls|labelledby)="([^"]+)"/g)) assert.ok(ids.has(id), `${page}: no element with id ${id}`);
    }
  });

  test('pages load nothing from another host', () => {
    for (const [page, html] of Object.entries(pages)) {
      assert.doesNotMatch(html, /<script[^>]+src=/, `${page} loads a script`);
      assert.doesNotMatch(html, /<link[^>]+rel="(?:stylesheet|preload|preconnect|dns-prefetch)"/, `${page} links a resource`);
      assert.doesNotMatch(html, /@import|url\((?!#)/, `${page} pulls in CSS or images`);
    }
  });

  // The policy allows the page's own inline scripts and styles by hash plus
  // Cloudflare Web Analytics (RUM), and nothing else: no unsafe-*, no wildcards.
  test('the Content-Security-Policy covers exactly the inline scripts, styles, and Cloudflare RUM', () => {
    const hash = (t) => `'sha256-${crypto.createHash('sha256').update(t, 'utf8').digest('base64')}'`;
    for (const [page, html] of Object.entries(pages)) {
      const policy = /<meta http-equiv="Content-Security-Policy" content="([^"]+)">/.exec(html)?.[1];
      assert.ok(policy, `${page} has no policy`);
      const rules = Object.fromEntries(policy.split('; ').map((r) => [r.split(' ')[0], r.split(' ').slice(1)]));
      assert.deepEqual(rules['default-src'], ["'none'"]);
      assert.doesNotMatch(policy, /unsafe-|\*/);
      const scripts = [...html.matchAll(/<script>([\s\S]*?)<\/script>/g)].map((m) => hash(m[1]));
      const styles = [...html.matchAll(/<style>([\s\S]*?)<\/style>/g)].map((m) => hash(m[1]));
      assert.ok(scripts.length && styles.length);
      assert.deepEqual(rules['script-src'].sort(), [...scripts, 'https://static.cloudflareinsights.com'].sort(), `${page}: script hashes + RUM`);
      assert.deepEqual(rules['style-src'].sort(), [...new Set(styles)].sort(), `${page}: style hashes`);
      assert.deepEqual(rules['connect-src'], ["'self'", 'https://cloudflareinsights.com'], `${page}: connect-src`);
      assert.doesNotMatch(html, /\sstyle="/, `${page} has a style attribute`);
      assert.doesNotMatch(html, /\son[a-z]+="/, `${page} has an inline handler`);
      assert.doesNotMatch(html, /javascript:/, `${page} has a javascript: URL`);
    }
  });

  test('no private addresses leak into the pages', () => {
    for (const [page, html] of Object.entries(pages)) {
      assert.doesNotMatch(html, PRIVATE_ADDRESS, page);
    }
  });
});

#!/usr/bin/env node
// Draw the sharing card with the same album artwork and typography as the site.
import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

import { headline, record } from './build.mjs';

const here = path.dirname(fileURLToPath(import.meta.url));
export const OG_SIZE = { width: 1200, height: 630 };

export function ogHtml(c) {
  const files = path.join(here, 'static');
  const fill = {
    title: headline(c.hero.title),
    art: record(pathToFileURL(path.join(files, 'art')).href),
    styles: fs.readFileSync(path.join(files, 'record.css'), 'utf8'),
    mark: fs.readFileSync(path.join(files, 'favicon.svg'), 'utf8'),
  };
  return fs.readFileSync(path.join(here, 'static', 'og.html'), 'utf8').replace(/\{\{(\w+)\}\}/g, (_, k) => {
    if (!(k in fill)) throw new Error(`static/og.html has an unknown field {{${k}}}`);
    return fill[k];
  });
}

function envValue(env, key) {
  if (env[key]) return env[key];
  const lower = key.toLowerCase();
  for (const [k, v] of Object.entries(env)) {
    if (k.toLowerCase() === lower && v) return v;
  }
  return '';
}

export function findChrome(env = process.env, { platform = process.platform, existsSync = fs.existsSync } = {}) {
  if (env.CHROME) return env.CHROME;
  const isWin = platform === 'win32';
  const pathMod = isWin ? path.win32 : path.posix;
  const names = isWin
    ? ['chrome.exe', 'chromium.exe', 'msedge.exe']
    : ['google-chrome', 'google-chrome-stable', 'chromium', 'chromium-browser'];
  const rawPath = isWin ? envValue(env, 'PATH') : env.PATH || '';
  for (const entry of rawPath.split(pathMod.delimiter)) {
    const dir = isWin ? entry.replace(/^"(.*)"$/, '$1') : entry;
    for (const name of names) {
      if (dir && existsSync(pathMod.join(dir, name))) return pathMod.join(dir, name);
    }
  }
  if (isWin) {
    const roots = [
      ...new Set(
        [envValue(env, 'PROGRAMFILES'), envValue(env, 'PROGRAMFILES(X86)'), envValue(env, 'LOCALAPPDATA')].filter(Boolean),
      ),
    ];
    const rels = [
      ['Google', 'Chrome', 'Application', 'chrome.exe'],
      ['Chromium', 'Application', 'chrome.exe'],
      ['Microsoft', 'Edge', 'Application', 'msedge.exe'],
    ];
    for (const rel of rels) {
      for (const root of roots) {
        const candidate = pathMod.join(root, ...rel);
        if (existsSync(candidate)) return candidate;
      }
    }
  } else {
    const mac = '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome';
    if (existsSync(mac)) return mac;
  }
  throw new Error('no Chrome found for the Open Graph card: set CHROME to its binary');
}

/** Width and height from a PNG's IHDR chunk. */
export function pngSize(buf) {
  if (buf.toString('ascii', 1, 4) !== 'PNG' || buf.toString('ascii', 12, 16) !== 'IHDR') throw new Error('not a PNG file');
  return { width: buf.readUInt32BE(16), height: buf.readUInt32BE(20) };
}

/**
 * Environment for headless Chromium invocations.
 * Isolates XDG_CONFIG_HOME so Linux Chromium launchers (e.g. Arch's
 * chromium-launcher reading ~/.config/chromium-flags.conf) do not inject
 * interactive flags like --remote-debugging-port that prevent headless
 * --screenshot / --dump-dom runs from exiting.
 */
export function headlessChromeEnv(configDir, baseEnv = process.env) {
  return { ...baseEnv, XDG_CONFIG_HOME: configDir };
}

export function renderOg(out, { chrome = findChrome() } = {}) {
  const content = JSON.parse(fs.readFileSync(path.join(here, 'content', 'en.json'), 'utf8'));
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'amdl-og-'));
  try {
    const page = path.join(tmp, 'og.html');
    fs.writeFileSync(page, ogHtml(content));
    const png = path.join(out, 'og.png');
    // The page is ours and local, so Chrome's sandbox adds nothing; CI
    // runners refuse it.
    const run = spawnSync(
      chrome,
      [
        '--headless',
        '--no-sandbox',
        '--disable-gpu',
        '--hide-scrollbars',
        '--force-device-scale-factor=1',
        `--window-size=${OG_SIZE.width},${OG_SIZE.height}`,
        `--user-data-dir=${path.join(tmp, 'profile')}`,
        `--screenshot=${png}`,
        pathToFileURL(page).href,
      ],
      { encoding: 'utf8', timeout: 60_000, env: headlessChromeEnv(path.join(tmp, 'xdg-config')) },
    );
    if (run.error) throw run.error;
    if (run.status !== 0 || !fs.existsSync(png)) throw new Error(`Chrome did not draw the card (exit ${run.status}):\n${run.stderr}`);
    const size = pngSize(fs.readFileSync(png));
    if (size.width !== OG_SIZE.width || size.height !== OG_SIZE.height) throw new Error(`og.png is ${size.width}x${size.height}`);
    return png;
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
}

if (import.meta.url === pathToFileURL(process.argv[1] ?? '').href) {
  const [flag, out] = process.argv.slice(2);
  if (flag !== '--out' || !out) {
    console.error('usage: node apps/site/og.mjs --out <dir>');
    process.exit(2);
  }
  console.log(`wrote ${renderOg(path.resolve(out))}`);
}

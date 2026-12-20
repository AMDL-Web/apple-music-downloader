#!/usr/bin/env node
// Deterministic local RTX/WebGL2 performance matrix runner for AMDL WASM Console.
// NOT wired into CI; requires a running isolated `amdl serve --wasm-dir ...`
// instance and local Chromium + Playwright.
//
// Usage:
//   node scripts/perf-matrix.mjs \
//     --remote http://127.0.0.1:18499 \
//     --allow-destructive \
//     --themes solid-dark,wallpaper-dark,solid-light \
//     --out /tmp/perf-matrix.json
//
// Safety: refuses non-loopback remotes and requires --allow-destructive before
// deleting test album records or cancelling/starting stress downloads.
//
// Matrix dimensions:
//   - Themes:  solid-dark (default + dark), wallpaper-dark (album-glass + dark),
//              solid-light (default + light)
//   - States:  idle, playing (live Dolby Atmos), downloading (concurrent multi-album SSE)
//   - Routes:  Home/Search (+ subtabs + Album/Artist flight),
//              Queue (+ subtabs + Queue<->Detail 3x flight + micro-scroll),
//              Library (+ subtabs + scroll),
//              Settings (+ nav jumps + full wheel scroll),
//              Player (+ expand/collapse + Lyrics/Queue/Spatial 3D + orbit/popover)
//
// Metrics captured per cell:
//   frames, first3Max, last3Max, p95, p100, over16 (>16.67ms),
//   gaps (>22ms rAF interval), maxGap, loaf, maxLoaf, maxPres, maxGen (general FBO batches), maxBatches.

import fs from "node:fs";
import path from "node:path";
import { createRequire } from "node:module";

const require = createRequire(import.meta.url);

function loadPlaywright() {
  const candidates = [
    process.env.PLAYWRIGHT_PATH,
    "playwright",
    "/home/lyjw/.local/share/mise/installs/playwright/latest/node_modules/playwright",
  ].filter(Boolean);
  for (const c of candidates) {
    try { return require(c); } catch {}
  }
  throw new Error("playwright not found; install playwright or set PLAYWRIGHT_PATH");
}

function parseArgs(argv) {
  const opts = {
    remote: process.env.AMDL_BENCH_REMOTE || "http://127.0.0.1:18499",
    url: process.env.AMDL_BENCH_URL || "",
    coords: process.env.AMDL_BENCH_COORDS || "/home/lyjw/.cache/amdl-perf-bench/coords.json",
    themes: ["solid-dark", "wallpaper-dark", "solid-light"],
    out: "",
    chromium: process.env.CHROMIUM_PATH || "/usr/bin/chromium",
    allowDestructive: false,
  };
  for (let i = 2; i < argv.length; i++) {
    const a = argv[i];
    if (a === "--remote" && argv[i + 1] !== undefined) opts.remote = argv[++i];
    else if (a === "--url" && argv[i + 1] !== undefined) opts.url = argv[++i];
    else if (a === "--coords" && argv[i + 1] !== undefined) opts.coords = argv[++i];
    else if (a === "--themes" && argv[i + 1] !== undefined) opts.themes = argv[++i].split(",").map((s) => s.trim()).filter(Boolean);
    else if (a === "--out" && argv[i + 1] !== undefined) opts.out = argv[++i];
    else if (a === "--chromium" && argv[i + 1] !== undefined) opts.chromium = argv[++i];
    else if (a === "--allow-destructive") opts.allowDestructive = true;
  }
  if (!opts.url) opts.url = `${opts.remote.replace(/\/$/, "")}/wasm/`;
  if (opts.themes.length === 0) {
    throw new Error("--themes must specify at least one theme slice (solid-dark, wallpaper-dark, solid-light)");
  }
  for (const t of opts.themes) {
    if (!Object.prototype.hasOwnProperty.call(THEME_SPECS, t)) {
      throw new Error(`unknown --themes entry "${t}"; valid values: ${Object.keys(THEME_SPECS).join(", ")}`);
    }
  }
  const u = new URL(opts.remote);
  const host = u.hostname.replace(/^\[|\]$/g, "");
  if (host !== "127.0.0.1" && host !== "localhost" && host !== "::1") {
    throw new Error(`refusing non-loopback remote ${opts.remote}; perf-matrix must target an isolated local server`);
  }
  if (!opts.allowDestructive) {
    throw new Error("pass --allow-destructive to confirm this remote is an isolated benchmark instance (script mutates active theme and stress downloads)");
  }
  return opts;
}

const FRAME_RE =
  /mygo: frame (\d+) took ([0-9.]+) ms: animation ([0-9.]+), layout ([0-9.]+) \((.+?)\), paint ([0-9.]+) \((.+?)\), present ([0-9.]+) \((.+?)\), other ([0-9.]+); (\d+) bindings ran[^;]*; meanwhile the process made (\d+) allocations, ([0-9.]+) KB, (\d+) text layouts; (.+)$/;

function parsePresentMeta(presDesc) {
  const batches = /(\d+) batches/.exec(presDesc);
  const general = /general (\d+)/.exec(presDesc);
  const instances = /(\d+) instances/.exec(presDesc);
  return {
    batches: batches ? +batches[1] : 0,
    general: general ? +general[1] : 0,
    instances: instances ? +instances[1] : 0,
  };
}

function pct(sorted, p) {
  if (!sorted.length) return 0;
  return sorted[Math.min(sorted.length - 1, Math.max(0, Math.ceil(p * sorted.length) - 1))];
}

function centerOf(coords, key, fb) {
  const r = coords[key];
  return r && r.W > 0 && r.H > 0 ? { x: r.X + r.W / 2, y: r.Y + r.H / 2 } : fb;
}

const THEME_SPECS = {
  "solid-dark": { themeId: "default", colorScheme: "dark", label: "默认纯色暗态" },
  "wallpaper-dark": { themeId: "album-glass", colorScheme: "dark", label: "壁纸模糊暗态" },
  "solid-light": { themeId: "default", colorScheme: "light", label: "无壁纸浅色" },
};

const STRESS_URLS = [
  "https://music.apple.com/jp/album/the-tortured-poets-department-the-anthology/1742057774",
  "https://music.apple.com/jp/album/1989-taylors-version-deluxe/1713845538",
  "https://music.apple.com/jp/album/stray-sheep/1538265733",
];

async function getActiveTheme(remote) {
  const r = await fetch(`${remote}/api/v1/themes`);
  if (!r.ok) throw new Error(`getActiveTheme failed: HTTP ${r.status}`);
  const j = await r.json();
  const id = j?.active?.theme_id;
  if (!id) throw new Error("getActiveTheme: missing active.theme_id in response");
  return id;
}

async function setActiveTheme(remote, themeId) {
  const r = await fetch(`${remote}/api/v1/themes/active`, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ theme_id: themeId }),
  });
  if (!r.ok) throw new Error(`setActiveTheme(${themeId}) failed: HTTP ${r.status}`);
}

async function countActiveDownloads(remote) {
  const r = await fetch(`${remote}/api/v1/downloads`);
  if (!r.ok) throw new Error(`GET /api/v1/downloads failed: HTTP ${r.status}`);
  const j = await r.json();
  const list = j.downloads || j.jobs || [];
  return list.filter((job) => job.status === "running" || job.status === "queued").length;
}

async function triggerStressDownloads(remote) {
  for (const u of STRESS_URLS) {
    const m = u.match(/\/album\/(?:[^/]+\/)?(\d+)/);
    if (m) {
      try { await fetch(`${remote}/api/v1/library/albums/${m[1]}`, { method: "DELETE" }); } catch {}
    }
  }
  const r = await fetch(`${remote}/api/v1/downloads`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ urls: STRESS_URLS }),
  });
  if (!r.ok) {
    const txt = await r.text().catch(() => "");
    throw new Error(`POST /api/v1/downloads failed: HTTP ${r.status} ${txt.slice(0, 160)}`);
  }
  const j = await r.json().catch(() => ({}));
  return Number(j.accepted || 0);
}

async function waitForJobsSettledOrCancel(remote) {
  try {
    const r = await fetch(`${remote}/api/v1/downloads`);
    if (!r.ok) return;
    const j = await r.json();
    const list = j.downloads || j.jobs || [];
    for (const job of list) {
      if (job.status === "running" || job.status === "queued") {
        try { await fetch(`${remote}/api/v1/downloads/${job.id}/cancel`, { method: "POST" }); } catch {}
      }
    }
  } catch {}
}

async function runThemeSlice(pw, opts, coords, themeName) {
  const spec = THEME_SPECS[themeName];
  if (!spec) throw new Error(`unknown theme slice: ${themeName}`);

  await waitForJobsSettledOrCancel(opts.remote);
  await setActiveTheme(opts.remote, spec.themeId);

  const browser = await pw.chromium.launch({
    executablePath: fs.existsSync(opts.chromium) ? opts.chromium : undefined,
    headless: true,
    args: [
      "--use-gl=angle", "--use-angle=vulkan", "--enable-features=Vulkan",
      "--ignore-gpu-blocklist", "--no-sandbox",
      "--autoplay-policy=no-user-gesture-required", "--mute-audio",
    ],
  });

  let loafs = [];
  let gaps = [];
  let concurrentVerified = false;
  const frames = [];
  const errors = [];
  const cellsOrder = [];
  const cellMeta = {};

  try {
    const context = await browser.newContext({
      viewport: { width: 1280, height: 800 },
      deviceScaleFactor: 2,
      locale: "zh-CN",
      colorScheme: spec.colorScheme,
    });
    const page = await context.newPage();

  await page.addInitScript(() => {
    try { localStorage.setItem("amdl:wasm:welcomeSeenVersion", "dev-bench"); } catch {}
    window.__cell = "__boot__";
    window.__loaf = [];
    window.__gaps = [];
    let _Go;
    Object.defineProperty(window, "Go", {
      configurable: true,
      get() { return _Go; },
      set(v) {
        _Go = v;
        if (v && v.prototype && v.prototype.run && !v.prototype.__matrixWrapped) {
          const origRun = v.prototype.run;
          v.prototype.run = function (inst) {
            this.env = Object.assign({ MYGO_FRAME_STATS: "all", MYGO_LOCALE: "zh-Hans" }, this.env || {});
            return origRun.call(this, inst);
          };
          v.prototype.__matrixWrapped = true;
        }
      },
    });
    try {
      new PerformanceObserver((list) => {
        for (const e of list.getEntries()) {
          window.__loaf.push({
            cell: window.__cell,
            dur: e.duration,
            blocking: e.blockingDuration,
            scripts: (e.scripts || []).map((s) => `${s.invoker}:${s.duration.toFixed(1)}ms`),
          });
        }
      }).observe({ type: "long-animation-frame", buffered: true });
    } catch {}
    let lastRaf = 0;
    function tick(t) {
      if (lastRaf > 0 && t - lastRaf > 22) {
        window.__gaps.push({ cell: window.__cell, dt: t - lastRaf });
      }
      lastRaf = t;
      requestAnimationFrame(tick);
    }
    requestAnimationFrame(tick);
  });

  let curCell = "__boot__";
  page.on("console", (msg) => {
    const txt = msg.text();
    const m = txt.match(FRAME_RE);
    if (m) {
      const pm = parsePresentMeta(m[9]);
      frames.push({
        cell: curCell,
        frame: +m[1],
        total: +m[2],
        anim: +m[3],
        layout: +m[4],
        paint: +m[6],
        present: +m[8],
        other: +m[10],
        bindings: +m[11],
        allocs: +m[12],
        kb: +m[13],
        tlay: +m[14],
        gc: m[15],
        batches: pm.batches,
        general: pm.general,
        instances: pm.instances,
      });
    } else if (msg.type() === "error") {
      errors.push({ cell: curCell, msg: txt });
    }
  });
  page.on("pageerror", (err) => errors.push({ cell: curCell, msg: String(err) }));

  async function enter(id, state, route, desc, minFrames = 1) {
    curCell = id;
    if (!cellMeta[id]) {
      cellsOrder.push(id);
      cellMeta[id] = { theme: themeName, state, route, desc, minFrames };
    }
    await page.evaluate((c) => { window.__cell = c; }, id);
  }

  const navHome = centerOf(coords, "nav_home", { x: 115, y: 75 });
  const navQueue = centerOf(coords, "nav_queue", { x: 115, y: 107 });
  const navLib = centerOf(coords, "nav_library", { x: 115, y: 139 });
  const navSet = centerOf(coords, "nav_settings", { x: 115, y: 171 });
  const qDetails = centerOf(coords, "queue_details", { x: 1220, y: 251 });
  const pExp = centerOf(coords, "player_expand", { x: 102, y: 655 });
  const pLyrics = centerOf(coords, "player_lyrics", { x: 1207, y: 770 });
  const pQueue = centerOf(coords, "player_queue", { x: 1241, y: 770 });
  const pSpatial = centerOf(coords, "player_spatial", { x: 1173, y: 770 });
  const pTuning = centerOf(coords, "spatial_tuning", { x: 675, y: 770 });

  // Cold boot settle (excluded from interactive pass/fail, still logged!)
  await page.goto(opts.url, { waitUntil: "domcontentloaded" });
  await page.waitForSelector("canvas", { timeout: 30000 });
  await page.waitForTimeout(3500);

  // ==================== STATE 1: IDLE ====================
  // 1a. Home / Search + subtabs + Album flight
  await enter("idle/home-search", "idle", "Home/Search", "搜索+子标签切换+滚轮");
  await page.mouse.click(navHome.x, navHome.y);
  await page.waitForTimeout(200);
  await page.keyboard.press("Control+l");
  await page.waitForTimeout(100);
  await page.keyboard.press("Control+a");
  await page.keyboard.type("YOASOBI", { delay: 20 });
  await page.waitForTimeout(1800);
  // Subtab switches: 概览 -> 专辑 -> 歌曲 -> 艺人 -> 概览
  for (const x of [365, 420, 528, 305]) {
    await page.mouse.click(x, 173);
    await page.waitForTimeout(280);
  }
  await page.mouse.move(700, 440);
  for (let s = 0; s < 10; s++) { await page.mouse.wheel(0, 120); await page.waitForTimeout(28); }
  for (let s = 0; s < 10; s++) { await page.mouse.wheel(0, -120); await page.waitForTimeout(28); }

  await enter("idle/home-album-flight", "idle", "Home→Album", "搜索进专辑飞行+返回");
  await page.mouse.click(350, 320);
  await page.waitForTimeout(750);
  await page.mouse.move(700, 520);
  for (let s = 0; s < 8; s++) { await page.mouse.wheel(0, 15); await page.waitForTimeout(25); }
  await page.keyboard.press("Escape");
  await page.waitForTimeout(750);

  // 1b. Queue + subtabs + 3x Queue <-> Detail flight
  await enter("idle/queue-subtabs", "idle", "Queue", "队列子标签+滚轮");
  await page.mouse.click(navQueue.x, navQueue.y);
  await page.waitForTimeout(500);
  // Queue subtabs: 进行中 -> 已完成 -> 全部
  for (const x of [415, 505, 335]) {
    await page.mouse.click(x, 397);
    await page.waitForTimeout(260);
  }
  await page.mouse.move(700, 560);
  for (let s = 0; s < 10; s++) { await page.mouse.wheel(0, 60); await page.waitForTimeout(28); }
  for (let s = 0; s < 10; s++) { await page.mouse.wheel(0, -60); await page.waitForTimeout(28); }

  await enter("idle/queue-detail-flight-3x", "idle", "Queue↔Detail", "3x Hero↔详情飞行+微滚");
  for (let i = 0; i < 3; i++) {
    await page.mouse.move(310, 175, { steps: 5 });
    await page.waitForTimeout(80);
    await page.mouse.click(qDetails.x, qDetails.y);
    await page.waitForTimeout(700);
    await page.mouse.move(700, 520);
    for (let s = 0; s < 8; s++) { await page.mouse.wheel(0, 14); await page.waitForTimeout(24); }
    for (let s = 0; s < 8; s++) { await page.mouse.wheel(0, -14); await page.waitForTimeout(24); }
    await page.keyboard.press("Escape");
    await page.waitForTimeout(700);
  }

  // 1c. Library scroll
  await enter("idle/library", "idle", "Library", "资料库滚动+筛选");
  await page.mouse.click(navLib.x, navLib.y);
  await page.waitForTimeout(500);
  await page.mouse.move(680, 480);
  for (let s = 0; s < 12; s++) { await page.mouse.wheel(0, 110); await page.waitForTimeout(28); }
  for (let s = 0; s < 12; s++) { await page.mouse.wheel(0, -110); await page.waitForTimeout(28); }

  // 1d. Settings nav jumps + full wheel scroll
  await enter("idle/settings", "idle", "Settings", "设置分区跳转+全段滚轮");
  await page.mouse.click(navSet.x, navSet.y);
  await page.waitForTimeout(500);
  for (const k of ["settings_nav-quality", "settings_nav-files", "settings_nav-appearance", "settings_nav-status"]) {
    const pt = centerOf(coords, k, null);
    if (pt) {
      await page.mouse.click(pt.x, pt.y);
      await page.waitForTimeout(240);
    }
  }
  await page.mouse.move(760, 460);
  for (let s = 0; s < 20; s++) { await page.mouse.wheel(0, 140); await page.waitForTimeout(26); }
  for (let s = 0; s < 20; s++) { await page.mouse.wheel(0, -140); await page.waitForTimeout(26); }

  // ==================== START LIVE AUDIO PLAYBACK (Atmos) ====================
  await enter("__setup_play__", "setup", "Setup", "启动实时 Atmos 播放");
  await page.mouse.click(navHome.x, navHome.y);
  await page.waitForTimeout(250);
  await page.keyboard.press("Control+l");
  await page.waitForTimeout(120);
  await page.keyboard.press("Control+a");
  await page.keyboard.type("After Hours", { delay: 20 });
  await page.waitForTimeout(2000);
  await page.mouse.click(350, 310); // open After Hours album
  await page.waitForTimeout(1400);
  // Click "▶ 播放全部" button in album detail title bar (dead-center at x=1145, y=32).
  await page.mouse.click(1145, 32);
  await page.waitForTimeout(3200);
  await page.keyboard.press("Escape");
  await page.waitForTimeout(600);

  // ==================== STATE 2: PLAYING ====================
  await enter("playing/player-panes-spatial", "playing", "Player+3D", "展开+歌词/队列/3D空间+拖拽+调音", 80);
  await page.mouse.click(pExp.x, pExp.y);
  await page.waitForTimeout(900);
  await page.mouse.click(pQueue.x, pQueue.y);
  await page.waitForTimeout(600);
  await page.mouse.click(pLyrics.x, pLyrics.y);
  await page.waitForTimeout(600);
  await page.mouse.click(pSpatial.x, pSpatial.y);
  await page.waitForTimeout(1100);
  // Orbit drag on 3D dome
  await page.mouse.move(640, 380);
  await page.mouse.down();
  for (let dx = 1; dx <= 10; dx++) {
    await page.mouse.move(640 + dx * 18, 380 - dx * 5);
    await page.waitForTimeout(25);
  }
  await page.mouse.up();
  await page.waitForTimeout(350);
  // Open & close Spatial Tuning popover
  await page.mouse.click(pTuning.x, pTuning.y);
  await page.waitForTimeout(380);
  await page.mouse.click(pTuning.x, pTuning.y);
  await page.waitForTimeout(320);
  // Exit Spatial -> Lyrics -> Collapse Player
  await page.mouse.click(pLyrics.x, pLyrics.y);
  await page.waitForTimeout(600);
  await page.keyboard.press("Escape");
  await page.waitForTimeout(700);

  // ==================== STATE 3: CONCURRENT DOWNLOAD + PLAYBACK ====================
  await enter("__setup_dl__", "setup", "Setup", "触发 3 专辑并发下载");
  const accepted = await triggerStressDownloads(opts.remote);
  await page.waitForTimeout(600);
  const activeDls = await countActiveDownloads(opts.remote);
  concurrentVerified = accepted > 0 && activeDls > 0;
  if (!concurrentVerified) {
    errors.push({ cell: "concurrent/queue-detail", msg: `stress downloads did not start (accepted=${accepted}, active=${activeDls})` });
  }

  await enter("concurrent/queue-detail", "dl+play", "Queue↔Detail", "并发下载+播放 队列滚动+进出详情");
  await page.mouse.click(navQueue.x, navQueue.y);
  await page.waitForTimeout(500);
  await page.mouse.move(700, 560);
  for (let s = 0; s < 10; s++) { await page.mouse.wheel(0, 70); await page.waitForTimeout(28); }
  for (let s = 0; s < 10; s++) { await page.mouse.wheel(0, -70); await page.waitForTimeout(28); }
  await page.mouse.click(qDetails.x, qDetails.y);
  await page.waitForTimeout(650);
  await page.keyboard.press("Escape");
  await page.waitForTimeout(650);

  await enter("concurrent/settings", "dl+play", "Settings", "并发下载+播放 设置滚轮");
  await page.mouse.click(navSet.x, navSet.y);
  await page.waitForTimeout(450);
  await page.mouse.move(760, 460);
  for (let s = 0; s < 18; s++) { await page.mouse.wheel(0, 140); await page.waitForTimeout(26); }
  for (let s = 0; s < 18; s++) { await page.mouse.wheel(0, -140); await page.waitForTimeout(26); }

  await enter("concurrent/library", "dl+play", "Library", "并发下载+播放 资料库滚动");
  await page.mouse.click(navLib.x, navLib.y);
  await page.waitForTimeout(450);
  await page.mouse.move(680, 480);
  for (let s = 0; s < 10; s++) { await page.mouse.wheel(0, 110); await page.waitForTimeout(28); }
  for (let s = 0; s < 10; s++) { await page.mouse.wheel(0, -110); await page.waitForTimeout(28); }

  await enter("concurrent/rapid-bounce", "dl+play", "All Routes", "并发下载+播放 高频路由来回切");
  for (const pt of [navHome, navQueue, navLib, navSet, navQueue, navHome]) {
    await page.mouse.click(pt.x, pt.y);
    await page.waitForTimeout(220);
  }

  loafs = await page.evaluate(() => window.__loaf || []);
  gaps = await page.evaluate(() => window.__gaps || []);
  } finally {
    await browser.close().catch(() => {});
    await waitForJobsSettledOrCancel(opts.remote).catch(() => {});
  }

  const results = [];
  for (const id of cellsOrder) {
    if (id.startsWith("__")) continue;
    const sf = frames.filter((f) => f.cell === id);
    const sl = loafs.filter((l) => l.cell === id);
    const sg = gaps.filter((g) => g.cell === id);
    const se = errors.filter((e) => e.cell === id);
    const tots = sf.map((f) => f.total).sort((a, b) => a - b);
    const first3 = sf.slice(0, 3);
    const last3 = sf.slice(-3);
    const first3Max = first3.reduce((m, f) => Math.max(m, f.total), 0);
    const last3Max = last3.reduce((m, f) => Math.max(m, f.total), 0);
    const over16 = sf.filter((f) => f.total > 16.67).length;
    const over8 = sf.filter((f) => f.total > 8.33).length;
    const maxPres = sf.reduce((m, f) => Math.max(m, f.present), 0);
    const maxGen = sf.reduce((m, f) => Math.max(m, f.general), 0);
    const maxBatches = sf.reduce((m, f) => Math.max(m, f.batches), 0);
    const maxGap = sg.reduce((m, g) => Math.max(m, g.dt), 0);
    const maxLoaf = sl.reduce((m, l) => Math.max(m, l.dur), 0);
    let status = "PASS";
    if (sf.length < (cellMeta[id].minFrames || 1) || (id.startsWith("concurrent/") && !concurrentVerified)) status = "UNCOVERED";
    else if (over16 > 0 || sl.length > 0 || se.length > 0) status = "FAIL";
    const worst = [...sf].sort((a, b) => b.total - a.total).slice(0, 2);
    results.push({
      id,
      ...cellMeta[id],
      status,
      frames: sf.length,
      over8,
      over16,
      first3Max: +first3Max.toFixed(1),
      last3Max: +last3Max.toFixed(1),
      p95: +pct(tots, 0.95).toFixed(1),
      p100: +pct(tots, 1).toFixed(1),
      maxPres: +maxPres.toFixed(1),
      maxGen,
      maxBatches,
      gaps: sg.length,
      maxGap: +maxGap.toFixed(1),
      loaf: sl.length,
      maxLoaf: +maxLoaf.toFixed(1),
      errors: se.length,
      worst,
      loafs: sl.slice(0, 3),
    });
  }
  return results;
}

async function main() {
  const opts = parseArgs(process.argv);
  const pw = loadPlaywright();
  let coords = {};
  if (fs.existsSync(opts.coords)) {
    try { coords = JSON.parse(fs.readFileSync(opts.coords, "utf8")); } catch {}
  }

  const origTheme = await getActiveTheme(opts.remote);
  const all = [];
  try {
    for (const theme of opts.themes) {
      console.error(`[perf-matrix] running theme slice: ${theme} ...`);
      const rows = await runThemeSlice(pw, opts, coords, theme);
      all.push(...rows);
    }
  } finally {
    if (origTheme) {
      try { await setActiveTheme(opts.remote, origTheme); } catch {}
    }
  }

  console.log("\n=================================== PERF COVERAGE MATRIX ===================================");
  console.log(
    "THEME          CELL                          STATUS  FRM >16  F3   L3   P95  P100 PRES GEN BAT  GAP/MAX  LoAF"
  );
  let passN = 0, failN = 0, uncovN = 0;
  for (const r of all) {
    if (r.status === "PASS") passN++;
    else if (r.status === "FAIL") failN++;
    else uncovN++;
    console.log(
      `${r.theme.padEnd(14)} ${r.id.padEnd(29)} ${r.status.padEnd(6)} ` +
      `${String(r.frames).padStart(4)} ${String(r.over16).padStart(3)} ` +
      `${r.first3Max.toFixed(1).padStart(4)} ${r.last3Max.toFixed(1).padStart(4)} ` +
      `${r.p95.toFixed(1).padStart(4)} ${r.p100.toFixed(1).padStart(5)} ` +
      `${r.maxPres.toFixed(1).padStart(4)} ${String(r.maxGen).padStart(3)} ${String(r.maxBatches).padStart(3)} ` +
      `${String(r.gaps).padStart(3)}/${r.maxGap.toFixed(0).padStart(3)}m ` +
      `${r.loaf > 0 ? `${r.loaf}/${r.maxLoaf.toFixed(0)}m` : "0"}`
    );
    if (r.status === "FAIL") {
      for (const w of r.worst) {
        console.log(`   FAIL-FRAME f#${w.frame} tot=${w.total}ms (anim=${w.anim} lay=${w.layout} paint=${w.paint} pres=${w.present} gen=${w.general} bat=${w.batches} tlay=${w.tlay} gc=${w.gc})`);
      }
      for (const l of r.loafs) {
        console.log(`   FAIL-LoAF  dur=${l.dur.toFixed(1)}ms blk=${l.blocking.toFixed(1)}ms scripts=${JSON.stringify(l.scripts)}`);
      }
    }
  }
  console.log(`\nSUMMARY: total=${all.length} PASS=${passN} FAIL=${failN} UNCOVERED=${uncovN}`);
  if (opts.out) {
    fs.mkdirSync(path.dirname(opts.out), { recursive: true });
    fs.writeFileSync(opts.out, JSON.stringify({ generatedAt: new Date().toISOString(), rows: all }, null, 2));
    console.log(`Wrote JSON report: ${opts.out}`);
  }
  if (all.length === 0 || failN > 0 || uncovN > 0) process.exitCode = 1;
}

main().catch((e) => {
  console.error(e);
  process.exit(1);
});

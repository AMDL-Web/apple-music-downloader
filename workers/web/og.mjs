#!/usr/bin/env node
// Draws the 1200x630 Open Graph card for demo.amdl.dev / AMDL Web into
// public/og.png using headless Chrome/Chromium so one-click Cloudflare deploys
// serve a crisp social preview without needing a browser during deploy.
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
export const OG_SIZE = { width: 1200, height: 630 };

export function demoOgHtml() {
  return `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<style>
* { box-sizing: border-box; }
body {
  position: relative;
  overflow: hidden;
  width: 1200px;
  height: 630px;
  margin: 0;
  background:
    radial-gradient(640px 420px at 8% 12%, rgba(251, 113, 133, 0.13), transparent 70%),
    radial-gradient(680px 460px at 88% 18%, rgba(129, 140, 248, 0.16), transparent 70%),
    radial-gradient(560px 380px at 78% 88%, rgba(52, 211, 153, 0.11), transparent 70%),
    radial-gradient(480px 360px at 26% 92%, rgba(251, 191, 36, 0.10), transparent 70%),
    #f6f7fa;
  color: #161822;
  font-family: "Inter", "Geist", ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "Helvetica Neue", Arial, sans-serif;
  -webkit-font-smoothing: antialiased;
}
.brand {
  position: absolute;
  left: 72px;
  top: 54px;
  display: flex;
  align-items: center;
  gap: 14px;
}
.brand svg { width: 42px; height: 42px; flex-shrink: 0; }
.brand-name {
  font-size: 30px;
  font-weight: 700;
  letter-spacing: -0.025em;
  color: #161822;
}
.brand-pill {
  font-size: 14px;
  font-weight: 600;
  color: #3d58e0;
  background: rgba(61, 88, 224, 0.11);
  padding: 5px 12px;
  border-radius: 999px;
  letter-spacing: 0.01em;
}
.left {
  position: absolute;
  left: 72px;
  top: 128px;
  bottom: 92px;
  width: 560px;
  display: flex;
  flex-direction: column;
  justify-content: center;
}
.kicker {
  align-self: flex-start;
  padding: 7px 14px;
  border-radius: 999px;
  background: rgba(61, 88, 224, 0.10);
  color: #2f46bd;
  font-size: 16px;
  font-weight: 600;
}
h1 {
  margin: 24px 0 0;
  font-size: 62px;
  font-weight: 700;
  line-height: 1.08;
  letter-spacing: -0.04em;
}
h1 span {
  display: block;
  color: #3d58e0;
}
.sub {
  margin: 22px 0 0;
  font-size: 20px;
  line-height: 1.48;
  color: #555b6e;
  max-width: 520px;
}

/* Two standalone, un-nested flow cards on the right */
.diagrams {
  position: absolute;
  right: 72px;
  top: 128px;
  bottom: 92px;
  width: 476px;
  display: flex;
  flex-direction: column;
  justify-content: center;
  gap: 22px;
}
.panel {
  border: 1px solid rgba(20, 22, 34, 0.09);
  border-radius: 16px;
  padding: 22px 24px 24px;
  background: rgba(255, 255, 255, 0.92);
  box-shadow:
    0 2px 6px rgba(20, 22, 34, 0.04),
    0 16px 32px rgba(20, 22, 34, 0.07);
}
.panel-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 16px;
}
.panel-title {
  font-size: 15px;
  font-weight: 700;
  letter-spacing: -0.01em;
  color: #161822;
}
.tag {
  font-size: 12px;
  font-weight: 600;
  padding: 4px 11px;
  border-radius: 999px;
}
.tag-ok { background: rgba(23, 131, 75, 0.12); color: #17834b; }
.tag-accent { background: rgba(61, 88, 224, 0.12); color: #3d58e0; }
.flow {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}
.node {
  flex: 1;
  text-align: center;
  padding: 12px 10px;
  border-radius: 11px;
  font-size: 13.5px;
  font-weight: 600;
  background: #f6f7fa;
  color: #161822;
  white-space: nowrap;
}
.node-accent {
  color: #2f46bd;
  background: rgba(61, 88, 224, 0.09);
}
.node-ok {
  color: #17834b;
  background: rgba(23, 131, 75, 0.10);
}
.node-warn {
  color: #8f5600;
  background: rgba(154, 92, 0, 0.10);
}
.arrow {
  width: 16px;
  height: 16px;
  color: #8b92a6;
  flex-shrink: 0;
}

.rule {
  position: absolute;
  left: 72px;
  right: 72px;
  top: 542px;
  height: 1px;
  background: rgba(20, 22, 34, 0.11);
}
.foot {
  position: absolute;
  left: 72px;
  right: 72px;
  top: 560px;
  display: flex;
  justify-content: space-between;
  align-items: center;
  font-size: 16px;
  color: #555b6e;
}
.foot-host {
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  font-weight: 600;
  color: #161822;
}
</style>
</head>
<body>
  <div class="brand">
    <svg viewBox="0 0 256 256" aria-hidden="true"><defs><clipPath id="sq"><path d="M128 0 L176 0 C214 0 229.5 3.8 240.8 15.2 C252.2 26.5 256 42 256 80 L256 176 C256 214 252.2 229.5 240.8 240.8 C229.5 252.2 214 256 176 256 L80 256 C42 256 26.5 252.2 15.2 240.8 C3.8 229.5 0 214 0 176 L0 80 C0 42 3.8 26.5 15.2 15.2 C26.5 3.8 42 0 80 0 Z"/></clipPath><linearGradient id="bg" x1="0" y1="0" x2="0" y2="1"><stop offset="0%" stop-color="#fff"/><stop offset="100%" stop-color="#f2f3f7"/></linearGradient></defs><g clip-path="url(#sq)"><rect width="256" height="256" fill="url(#bg)"/><g transform="translate(-2 0)"><g transform="rotate(6 48 205)" fill="#ff3b6b"><path d="M36.85 128.63A11.20 11.20 0 1 1 59.15 128.63L54.77 176.22A6.80 6.80 0 0 1 41.23 176.22Z"/><circle cx="48" cy="205" r="9.6"/></g><g transform="rotate(10 85 191)" fill="#ffb000"><path d="M73.42 86.51A11.60 11.60 0 1 1 96.58 86.51L91.99 161.63A7.00 7.00 0 0 1 78.01 161.63Z"/><circle cx="85" cy="191" r="9.8"/></g><g transform="rotate(7 124 183)" fill="#00a6ff"><path d="M112.02 66.66A12.00 12.00 0 1 1 135.98 66.66L131.19 153.20A7.20 7.20 0 0 1 116.81 153.20Z"/><circle cx="124" cy="183" r="10"/></g><g transform="rotate(12 162 197)" fill="#12c964"><path d="M151.02 102.20A11.00 11.00 0 1 1 172.98 102.20L168.79 168.13A6.80 6.80 0 0 1 155.21 168.13Z"/><circle cx="162" cy="197" r="9.5"/></g><g transform="rotate(9 197 181)" fill="#7a6bff"><path d="M185.63 94.57A11.40 11.40 0 1 1 208.37 94.57L203.98 151.83A7.00 7.00 0 0 1 190.02 151.83Z"/><circle cx="197" cy="181" r="9.7"/></g></g></g><path d="M128 2 L176 2 C213 2 228.3 5.7 239.3 16.7 C250.3 27.7 254 43 254 80 L254 176 C254 213 250.3 228.3 239.3 239.3 C228.3 250.3 213 254 176 254 L80 254 C43 254 27.7 250.3 16.7 239.3 C5.7 228.3 2 213 2 176 L2 80 C2 43 5.7 27.7 16.7 16.7 C27.7 5.7 43 2 80 2 Z" fill="none" stroke="#0f172a" stroke-opacity=".12" stroke-width="4"/></svg>
    <span class="brand-name">AMDL</span>
    <span class="brand-pill">Live Demo</span>
  </div>

  <div class="left">
    <div class="kicker">WebAssembly · Zero install · Local-only</div>
    <h1>Try AMDL<span>in your browser</span></h1>
    <p class="sub">Full desktop UI and pure-Go backend running locally in a browser sandbox with end-to-end TLS.</p>
  </div>

  <div class="diagrams">
    <div class="panel">
      <div class="panel-head">
        <span class="panel-title">Browser · Local sandbox</span>
        <span class="tag tag-ok">Stays on device</span>
      </div>
      <div class="flow">
        <div class="node node-accent">Desktop UI</div>
        <svg class="arrow" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 8h10M9.5 4.5 13 8l-3.5 3.5"/></svg>
        <div class="node node-accent">Go Worker</div>
        <svg class="arrow" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 8h10M9.5 4.5 13 8l-3.5 3.5"/></svg>
        <div class="node node-ok">IndexedDB</div>
      </div>
    </div>

    <div class="panel">
      <div class="panel-head">
        <span class="panel-title">Control plane · E2E TLS</span>
        <span class="tag tag-accent">Blind forward</span>
      </div>
      <div class="flow">
        <div class="node node-accent">WASM TLS</div>
        <svg class="arrow" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 8h10M9.5 4.5 13 8l-3.5 3.5"/></svg>
        <div class="node node-warn">/wisp/</div>
        <svg class="arrow" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 8h10M9.5 4.5 13 8l-3.5 3.5"/></svg>
        <div class="node">Apple API</div>
      </div>
    </div>
  </div>

  <div class="rule"></div>
  <div class="foot">
    <span class="foot-host">demo.amdl.dev</span>
    <span>Dual-WASM · End-to-end TLS · Open source</span>
  </div>
</body>
</html>
`;
}

export function findChrome(env = process.env) {
  if (env.CHROME) return env.CHROME;
  const names = ["google-chrome", "google-chrome-stable", "chromium", "chromium-browser"];
  for (const dir of (env.PATH || "").split(path.delimiter)) {
    for (const name of names) {
      if (dir && fs.existsSync(path.join(dir, name))) return path.join(dir, name);
    }
  }
  const mac = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome";
  if (fs.existsSync(mac)) return mac;
  throw new Error("no Chrome/Chromium found for generating og.png: set CHROME to its binary");
}

export function pngSize(buf) {
  if (buf.toString("ascii", 1, 4) !== "PNG" || buf.toString("ascii", 12, 16) !== "IHDR") {
    throw new Error("not a PNG file");
  }
  return { width: buf.readUInt32BE(16), height: buf.readUInt32BE(20) };
}

export function renderDemoOg(outFile = path.join(here, "public", "og.png"), { chrome = findChrome() } = {}) {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "amdl-demo-og-"));
  try {
    const page = path.join(tmp, "og.html");
    fs.writeFileSync(page, demoOgHtml(), "utf8");
    const run = spawnSync(
      chrome,
      [
        "--headless",
        "--no-sandbox",
        "--disable-gpu",
        "--hide-scrollbars",
        "--force-device-scale-factor=1",
        `--window-size=${OG_SIZE.width},${OG_SIZE.height}`,
        `--user-data-dir=${path.join(tmp, "profile")}`,
        `--screenshot=${outFile}`,
        pathToFileURL(page).href,
      ],
      { encoding: "utf8", timeout: 60_000 },
    );
    if (run.error) throw run.error;
    if (run.status !== 0 || !fs.existsSync(outFile)) {
      throw new Error(`Chrome did not draw demo og.png (exit ${run.status}):\n${run.stderr}`);
    }
    const size = pngSize(fs.readFileSync(outFile));
    if (size.width !== OG_SIZE.width || size.height !== OG_SIZE.height) {
      throw new Error(`demo og.png is ${size.width}x${size.height}, expected ${OG_SIZE.width}x${OG_SIZE.height}`);
    }
    return outFile;
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
}

if (import.meta.url === pathToFileURL(process.argv[1] ?? "").href) {
  const outIdx = process.argv.indexOf("--out");
  const out = outIdx !== -1 && process.argv[outIdx + 1]
    ? path.resolve(process.argv[outIdx + 1])
    : path.join(here, "public", "og.png");
  console.log(`wrote ${renderDemoOg(out)}`);
}

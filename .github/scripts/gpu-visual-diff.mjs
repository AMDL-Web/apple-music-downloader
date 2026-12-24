#!/usr/bin/env node
// Hardware-GPU Base-vs-Head Visual, Layout, Accessibility & Coverage Diff Gate for AMDL.
//
// Compiles Base and Head test binaries IN PARALLEL, renders the exhaustive
// auto-discovering desktop + interactive-action + responsive-roundtrip matrix
// sequentially on the local hardware GPU (zero GPU contention), and checks:
//   1. Exact GPU pixels (with 3-up Base | Head | Diff PNG generation)
//   2. Every visible control's DIP bounds & key text boxes (0.5 DIP precision)
//   3. Full accessibility tree & rendered text list + separated state-only counts
//   4. Same-revision roundtrip & modal/scroll-return self-parity + geometry invariants
//   5. Real Go compiler statement coverage (-coverprofile) + changed-line coverage
//      audit (proving which touched UI lines actually executed on the GPU!)
//
// Zero checked-in golden PNGs. Zero external npm dependencies.
import { execFileSync, spawn } from 'node:child_process';
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { deflateSync, inflateSync } from 'node:zlib';

const PROBE_REL_PATHS = [
  'apps/desktop/internal/ui/gpu_visual_diff_test.go',
  'apps/desktop/internal/ui/gpu_visual_diff_suites_test.go',
];
const MV_PROBE_REL_PATH = 'apps/desktop/internal/ui/gpu_visual_diff_mv_test.go';
const MV_FEATURE_MARKER = 'apps/desktop/internal/ui/video_detail.go';
const PROBE_TEST_REGEX = '^TestGPUVisualDiffProbe$';
const GO_BIN = process.env.GO || 'go';
const GO_BUILD_FLAGS = (process.env.GO_BUILD_FLAGS ?? '-trimpath').trim().split(/\s+/).filter(Boolean);

// ---------------------------------------------------------------------------
// Zero-dependency 8-bit PNG decoder & encoder (supports RGB & RGBA, all filters)
// ---------------------------------------------------------------------------
const PNG_SIG = Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]);

const CRC_TABLE = (() => {
  const table = new Uint32Array(256);
  for (let n = 0; n < 256; n++) {
    let c = n;
    for (let k = 0; k < 8; k++) {
      c = (c & 1) ? (0xedb88320 ^ (c >>> 1)) : (c >>> 1);
    }
    table[n] = c >>> 0;
  }
  return table;
})();

function crc32(buf) {
  let c = 0xffffffff;
  for (let i = 0; i < buf.length; i++) {
    c = CRC_TABLE[(c ^ buf[i]) & 0xff] ^ (c >>> 8);
  }
  return (c ^ 0xffffffff) >>> 0;
}

function paethPredictor(a, b, c) {
  const p = a + b - c;
  const pa = Math.abs(p - a);
  const pb = Math.abs(p - b);
  const pc = Math.abs(p - c);
  if (pa <= pb && pa <= pc) return a;
  if (pb <= pc) return b;
  return c;
}

export function decodePNG(buf) {
  if (buf.length < 8 || !buf.subarray(0, 8).equals(PNG_SIG)) {
    throw new Error('Not a valid PNG buffer');
  }
  let offset = 8;
  let width = 0;
  let height = 0;
  let bitDepth = 0;
  let colorType = 0;
  const idatChunks = [];

  while (offset + 8 <= buf.length) {
    const len = buf.readUInt32BE(offset);
    const type = buf.subarray(offset + 4, offset + 8).toString('ascii');
    const dataStart = offset + 8;
    const dataEnd = dataStart + len;
    if (dataEnd + 4 > buf.length) break;
    if (type === 'IHDR') {
      width = buf.readUInt32BE(dataStart);
      height = buf.readUInt32BE(dataStart + 4);
      bitDepth = buf[dataStart + 8];
      colorType = buf[dataStart + 9];
    } else if (type === 'IDAT') {
      idatChunks.push(buf.subarray(dataStart, dataEnd));
    } else if (type === 'IEND') {
      break;
    }
    offset = dataEnd + 4;
  }
  if (!width || !height || bitDepth !== 8 || (colorType !== 6 && colorType !== 2)) {
    throw new Error(`Unsupported PNG format: ${width}x${height} depth=${bitDepth} colorType=${colorType}`);
  }
  const bpp = colorType === 6 ? 4 : 3;
  const stride = width * bpp;
  const raw = inflateSync(Buffer.concat(idatChunks));
  const recon = Buffer.alloc(height * stride);

  let inPos = 0;
  for (let y = 0; y < height; y++) {
    const filter = raw[inPos++];
    const rowStart = y * stride;
    const prevStart = (y - 1) * stride;
    for (let x = 0; x < stride; x++) {
      const byte = raw[inPos++];
      const a = x >= bpp ? recon[rowStart + x - bpp] : 0;
      const b = y > 0 ? recon[prevStart + x] : 0;
      const c = (x >= bpp && y > 0) ? recon[prevStart + x - bpp] : 0;
      let val = byte;
      if (filter === 1) val = (byte + a) & 0xff;
      else if (filter === 2) val = (byte + b) & 0xff;
      else if (filter === 3) val = (byte + ((a + b) >>> 1)) & 0xff;
      else if (filter === 4) val = (byte + paethPredictor(a, b, c)) & 0xff;
      else if (filter !== 0) throw new Error(`Unsupported PNG filter ${filter}`);
      recon[rowStart + x] = val;
    }
  }

  if (bpp === 4) {
    return { width, height, data: recon };
  }
  const rgba = Buffer.alloc(width * height * 4);
  for (let i = 0, j = 0; i < recon.length; i += 3, j += 4) {
    rgba[j] = recon[i];
    rgba[j + 1] = recon[i + 1];
    rgba[j + 2] = recon[i + 2];
    rgba[j + 3] = 255;
  }
  return { width, height, data: rgba };
}

function pngChunk(type, payload) {
  const head = Buffer.alloc(8);
  head.writeUInt32BE(payload.length, 0);
  head.write(type, 4, 4, 'ascii');
  const crcBuf = Buffer.alloc(4);
  crcBuf.writeUInt32BE(crc32(Buffer.concat([head.subarray(4), payload])), 0);
  return Buffer.concat([head, payload, crcBuf]);
}

export function encodePNG(width, height, rgba) {
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(width, 0);
  ihdr.writeUInt32BE(height, 4);
  ihdr[8] = 8;
  ihdr[9] = 6;
  ihdr[10] = 0;
  ihdr[11] = 0;
  ihdr[12] = 0;

  const stride = width * 4;
  const raw = Buffer.alloc(height * (stride + 1));
  for (let y = 0; y < height; y++) {
    raw[y * (stride + 1)] = 0;
    rgba.copy(raw, y * (stride + 1) + 1, y * stride, (y + 1) * stride);
  }
  const idat = deflateSync(raw, { level: 6 });
  return Buffer.concat([
    PNG_SIG,
    pngChunk('IHDR', ihdr),
    pngChunk('IDAT', idat),
    pngChunk('IEND', Buffer.alloc(0)),
  ]);
}

export function compareRGBAImages(baseImg, headImg, { channelSlack = 8, pixelSlack = 0.0005, renderDiff = true } = {}) {
  const sameDims = baseImg.width === headImg.width && baseImg.height === headImg.height;
  // Fast path: identical raw RGBA buffers skip per-pixel loop completely!
  if (sameDims && baseImg.data.equals(headImg.data)) {
    return {
      sameDims: true,
      width: baseImg.width,
      height: baseImg.height,
      totalPixels: baseImg.width * baseImg.height,
      diffPixels: 0,
      diffRatio: 0,
      maxChannelDelta: 0,
      diffBBox: null,
      changed: false,
      triptychPNG: null,
    };
  }

  const w = Math.max(baseImg.width, headImg.width);
  const h = Math.max(baseImg.height, headImg.height);
  const total = w * h;
  let diffPixels = 0;
  let maxChannelDelta = 0;
  let minX = w, minY = h, maxX = -1, maxY = -1;
  const diffOverlay = renderDiff ? Buffer.alloc(w * h * 4) : null;

  for (let y = 0; y < h; y++) {
    for (let x = 0; x < w; x++) {
      const inB = x < baseImg.width && y < baseImg.height;
      const inH = x < headImg.width && y < headImg.height;
      const bi = inB ? (y * baseImg.width + x) * 4 : -1;
      const hi = inH ? (y * headImg.width + x) * 4 : -1;
      const br = inB ? baseImg.data[bi] : 0;
      const bg = inB ? baseImg.data[bi + 1] : 0;
      const bb = inB ? baseImg.data[bi + 2] : 0;
      const ba = inB ? baseImg.data[bi + 3] : 0;
      const hr = inH ? headImg.data[hi] : 0;
      const hg = inH ? headImg.data[hi + 1] : 0;
      const hb = inH ? headImg.data[hi + 2] : 0;
      const ha = inH ? headImg.data[hi + 3] : 0;

      const delta = !inB || !inH
        ? 255
        : Math.max(Math.abs(br - hr), Math.abs(bg - hg), Math.abs(bb - hb), Math.abs(ba - ha));
      if (delta > maxChannelDelta) maxChannelDelta = delta;

      const outIdx = (y * w + x) * 4;
      if (delta > channelSlack) {
        diffPixels++;
        if (x < minX) minX = x;
        if (y < minY) minY = y;
        if (x > maxX) maxX = x;
        if (y > maxY) maxY = y;
        if (diffOverlay) {
          diffOverlay[outIdx] = 255;
          diffOverlay[outIdx + 1] = 42;
          diffOverlay[outIdx + 2] = 112;
          diffOverlay[outIdx + 3] = 255;
        }
      } else if (diffOverlay) {
        diffOverlay[outIdx] = (hr * 0.32) | 0;
        diffOverlay[outIdx + 1] = (hg * 0.32) | 0;
        diffOverlay[outIdx + 2] = (hb * 0.32) | 0;
        diffOverlay[outIdx + 3] = 255;
      }
    }
  }

  const ratio = total > 0 ? diffPixels / total : 0;
  const changed = !sameDims || ratio > pixelSlack;
  const diffBBox = maxX >= minX ? { x: minX, y: minY, w: maxX - minX + 1, h: maxY - minY + 1 } : null;

  let triptychPNG = null;
  if (renderDiff && changed && diffOverlay) {
    if (diffBBox) {
      const bx0 = Math.max(0, diffBBox.x - 2);
      const by0 = Math.max(0, diffBBox.y - 2);
      const bx1 = Math.min(w - 1, diffBBox.x + diffBBox.w + 1);
      const by1 = Math.min(h - 1, diffBBox.y + diffBBox.h + 1);
      const paintYellow = (px, py) => {
        const i = (py * w + px) * 4;
        diffOverlay[i] = 250;
        diffOverlay[i + 1] = 204;
        diffOverlay[i + 2] = 21;
        diffOverlay[i + 3] = 255;
      };
      for (let x = bx0; x <= bx1; x++) {
        paintYellow(x, by0);
        paintYellow(x, by1);
      }
      for (let y = by0; y <= by1; y++) {
        paintYellow(bx0, y);
        paintYellow(bx1, y);
      }
    }

    const gap = 8;
    const outW = w * 3 + gap * 2;
    const outH = h;
    const out = Buffer.alloc(outW * outH * 4);
    for (let i = 0; i < out.length; i += 4) {
      out[i] = 24;
      out[i + 1] = 24;
      out[i + 2] = 28;
      out[i + 3] = 255;
    }
    const blit = (src, srcW, srcH, dx) => {
      for (let y = 0; y < srcH; y++) {
        const srcRow = y * srcW * 4;
        const dstRow = (y * outW + dx) * 4;
        src.copy(out, dstRow, srcRow, srcRow + srcW * 4);
      }
    };
    blit(baseImg.data, baseImg.width, baseImg.height, 0);
    blit(headImg.data, headImg.width, headImg.height, w + gap);
    blit(diffOverlay, w, h, (w + gap) * 2);
    triptychPNG = encodePNG(outW, outH, out);
  }

  return {
    sameDims,
    width: w,
    height: h,
    totalPixels: total,
    diffPixels,
    diffRatio: ratio,
    maxChannelDelta,
    diffBBox,
    changed,
    triptychPNG,
  };
}

// ---------------------------------------------------------------------------
// Layout & Accessibility Diff Engine
// ---------------------------------------------------------------------------
function accessKey(n) {
  return `${n.role}|${n.name}`;
}

export function diffSceneMetadata(baseRec, headRec, { rectTol = 0.5 } = {}) {
  const baseByKey = new Map();
  for (const n of baseRec.access || []) {
    const k = accessKey(n);
    if (!baseByKey.has(k)) baseByKey.set(k, []);
    baseByKey.get(k).push(n);
  }
  const headByKey = new Map();
  for (const n of headRec.access || []) {
    const k = accessKey(n);
    if (!headByKey.has(k)) headByKey.set(k, []);
    headByKey.get(k).push(n);
  }

  const allKeys = new Set([...baseByKey.keys(), ...headByKey.keys()]);
  const addedNodes = [];
  const removedNodes = [];
  const movedNodes = [];
  const stateChanges = [];
  let maxRectDelta = 0;

  for (const k of allKeys) {
    const bl = baseByKey.get(k) || [];
    const hl = headByKey.get(k) || [];
    const common = Math.min(bl.length, hl.length);
    for (let i = 0; i < common; i++) {
      const b = bl[i];
      const h = hl[i];
      const dx = Number((h.bounds.x - b.bounds.x).toFixed(1));
      const dy = Number((h.bounds.y - b.bounds.y).toFixed(1));
      const dw = Number((h.bounds.w - b.bounds.w).toFixed(1));
      const dh = Number((h.bounds.h - b.bounds.h).toFixed(1));
      const maxD = Math.max(Math.abs(dx), Math.abs(dy), Math.abs(dw), Math.abs(dh));
      if (maxD > maxRectDelta) maxRectDelta = maxD;
      if (maxD > rectTol) {
        movedNodes.push({
          role: h.role,
          name: h.name,
          base: b.bounds,
          head: h.bounds,
          dx, dy, dw, dh,
          maxDelta: Number(maxD.toFixed(1)),
        });
      }
      for (const field of ['checked', 'expanded', 'selected', 'disabled', 'focused', 'value', 'description']) {
        if ((b[field] ?? false) !== (h[field] ?? false)) {
          stateChanges.push({
            role: h.role,
            name: h.name,
            field,
            base: b[field] ?? false,
            head: h[field] ?? false,
          });
        }
      }
    }
    for (let i = common; i < hl.length; i++) {
      addedNodes.push({ role: hl[i].role, name: hl[i].name, bounds: hl[i].bounds });
    }
    for (let i = common; i < bl.length; i++) {
      removedNodes.push({ role: bl[i].role, name: bl[i].name, bounds: bl[i].bounds });
    }
  }

  const textBoxDiffs = [];
  const baseTB = new Map((baseRec.keyTextBoxes || []).map((t) => [t.text, t.bounds]));
  for (const ht of headRec.keyTextBoxes || []) {
    const bt = baseTB.get(ht.text);
    if (!bt) continue;
    const dx = Number((ht.bounds.x - bt.x).toFixed(1));
    const dy = Number((ht.bounds.y - bt.y).toFixed(1));
    const dw = Number((ht.bounds.w - bt.w).toFixed(1));
    const dh = Number((ht.bounds.h - bt.h).toFixed(1));
    const maxD = Math.max(Math.abs(dx), Math.abs(dy), Math.abs(dw), Math.abs(dh));
    if (maxD > maxRectDelta) maxRectDelta = maxD;
    if (maxD > rectTol) {
      textBoxDiffs.push({ text: ht.text, base: bt, head: ht.bounds, dx, dy, dw, dh, maxDelta: Number(maxD.toFixed(1)) });
    }
  }

  const countTexts = (arr) => {
    const m = new Map();
    for (const s of arr || []) m.set(s, (m.get(s) || 0) + 1);
    return m;
  };
  const bTexts = countTexts(baseRec.texts);
  const hTexts = countTexts(headRec.texts);
  const addedTexts = [];
  const removedTexts = [];
  for (const [s, c] of hTexts) {
    const d = c - (bTexts.get(s) || 0);
    if (d > 0) addedTexts.push(d > 1 ? `${s} (×${d})` : s);
  }
  for (const [s, c] of bTexts) {
    const d = c - (hTexts.get(s) || 0);
    if (d > 0) removedTexts.push(d > 1 ? `${s} (×${d})` : s);
  }

  movedNodes.sort((a, b) => b.maxDelta - a.maxDelta);
  const changed =
    movedNodes.length > 0 ||
    textBoxDiffs.length > 0 ||
    addedNodes.length > 0 ||
    removedNodes.length > 0 ||
    stateChanges.length > 0 ||
    addedTexts.length > 0 ||
    removedTexts.length > 0;

  return {
    changed,
    maxRectDelta: Number(maxRectDelta.toFixed(1)),
    movedNodes,
    textBoxDiffs,
    addedNodes,
    removedNodes,
    stateChanges,
    addedTexts,
    removedTexts,
  };
}

// ---------------------------------------------------------------------------
// Go Coverprofile Parser & Changed-Line Coverage Auditor
// ---------------------------------------------------------------------------
export function parseCoverProfile(text) {
  const blocks = [];
  const byFile = new Map();
  let totalStmts = 0;
  let coveredStmts = 0;
  for (const rawLine of String(text || '').split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line || line.startsWith('mode:')) continue;
    const m = /^(.+?):(\d+)\.\d+,(\d+)\.\d+\s+(\d+)\s+(\d+)$/.exec(line);
    if (!m) continue;
    const file = m[1].replace(/^amdl\//, '');
    const startLine = Number(m[2]);
    const endLine = Number(m[3]);
    const stmts = Number(m[4]);
    const count = Number(m[5]);
    blocks.push({ file, startLine, endLine, stmts, count });
    totalStmts += stmts;
    if (count > 0) coveredStmts += stmts;
    if (!byFile.has(file)) byFile.set(file, { file, covered: 0, total: 0 });
    const entry = byFile.get(file);
    entry.total += stmts;
    if (count > 0) entry.covered += stmts;
  }
  const files = [...byFile.values()]
    .map((f) => ({ ...f, uncovered: f.total - f.covered, pct: f.total ? Number(((f.covered / f.total) * 100).toFixed(1)) : 100 }))
    .sort((a, b) => b.uncovered - a.uncovered);
  return {
    totalStmts,
    coveredStmts,
    pct: totalStmts ? Number(((coveredStmts / totalStmts) * 100).toFixed(1)) : 0,
    blocks,
    files,
  };
}

function collectChangedUiLines(repoDir, baseRef, headRef) {
  try {
    const args = headRef
      ? ['diff', '-U0', `${baseRef}...${headRef}`, '--', 'apps/desktop/internal/ui']
      : ['diff', '-U0', baseRef, '--', 'apps/desktop/internal/ui'];
    const raw = execFileSync('git', args, {
      cwd: repoDir,
      encoding: 'utf8',
      maxBuffer: 32 * 1024 * 1024,
      stdio: ['ignore', 'pipe', 'ignore'],
    });
    const touched = new Map(); // file -> Set<line>
    let curFile = null;
    for (const line of raw.split(/\r?\n/)) {
      if (line.startsWith('+++ b/')) {
        const f = line.slice(6).trim();
        curFile = f.endsWith('_test.go') || !f.endsWith('.go') ? null : f;
        continue;
      }
      if (!curFile) continue;
      const hm = /^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@/.exec(line);
      if (hm) {
        const start = Number(hm[1]);
        const count = hm[2] === undefined ? 1 : Number(hm[2]);
        if (count > 0) {
          if (!touched.has(curFile)) touched.set(curFile, new Set());
          const set = touched.get(curFile);
          for (let ln = start; ln < start + count; ln++) set.add(ln);
        }
      }
    }
    return touched;
  } catch {
    return new Map();
  }
}

function auditInteractiveHandlers(repoDir, cov) {
  const uiDir = path.join(repoDir, 'apps/desktop/internal/ui');
  if (!existsSync(uiDir)) return null;
  let files = [];
  try {
    files = execFileSync('git', ['ls-files', 'apps/desktop/internal/ui/*.go'], {
      cwd: repoDir,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
    }).split('\n').map((s) => s.trim()).filter((f) => f && !f.endsWith('_test.go'));
  } catch {
    return null;
  }
  const byFileBlocks = new Map();
  for (const blk of cov.blocks) {
    if (!byFileBlocks.has(blk.file)) byFileBlocks.set(blk.file, []);
    byFileBlocks.get(blk.file).push(blk);
  }
  const handlerRe = /\.(?:OnClick|OnChange|OnSubmit|OnKey|OnPointer|OnDrag|OnHover|OnDoubleClick)\s*\(/;
  let total = 0;
  let covered = 0;
  const uncovered = [];
  for (const rel of files) {
    const abs = path.join(repoDir, rel);
    if (!existsSync(abs)) continue;
    const lines = readFileSync(abs, 'utf8').split(/\r?\n/);
    const blocks = byFileBlocks.get(rel) || [];
    for (let i = 0; i < lines.length; i++) {
      if (!handlerRe.test(lines[i])) continue;
      const ln = i + 1;
      // Find the cover block covering the callback body (same line or up to 3 lines below).
      let hit = false;
      let matchedAny = false;
      for (const blk of blocks) {
        if (blk.startLine >= ln && blk.startLine <= ln + 3) {
          matchedAny = true;
          if (blk.count > 0) {
            hit = true;
            break;
          }
        }
      }
      if (!matchedAny) {
        // Fallback: enclosing block containing line ln.
        for (const blk of blocks) {
          if (blk.startLine <= ln && blk.endLine >= ln) {
            matchedAny = true;
            if (blk.count > 0) {
              hit = true;
              break;
            }
          }
        }
      }
      if (!matchedAny) continue;
      total++;
      if (hit) covered++;
      else uncovered.push(`${rel}:${ln}`);
    }
  }
  return {
    total,
    covered,
    pct: total ? Number(((covered / total) * 100).toFixed(1)) : 100,
    uncovered: uncovered.slice(0, 25),
  };
}

function auditChangedLineCoverage(cov, touchedByFile) {
  let executableTouched = 0;
  let coveredTouched = 0;
  const uncoveredBlocks = [];
  for (const blk of cov.blocks) {
    const set = touchedByFile.get(blk.file);
    if (!set) continue;
    let overlaps = false;
    for (let ln = blk.startLine; ln <= blk.endLine; ln++) {
      if (set.has(ln)) {
        overlaps = true;
        break;
      }
    }
    if (!overlaps) continue;
    executableTouched += blk.stmts;
    if (blk.count > 0) {
      coveredTouched += blk.stmts;
    } else {
      uncoveredBlocks.push(`${blk.file}:${blk.startLine}-${blk.endLine} (${blk.stmts} stmts)`);
    }
  }
  return {
    executableTouched,
    coveredTouched,
    pct: executableTouched ? Number(((coveredTouched / executableTouched) * 100).toFixed(1)) : 100,
    uncoveredBlocks,
  };
}

// ---------------------------------------------------------------------------
// Font pinning, parallel compilation & GPU runner
// ---------------------------------------------------------------------------
function createPinnedFontconfig(repoDir, tmpRoot) {
  const fontsDir = path.resolve(repoDir, 'apps/desktop/internal/ui/fonts');
  if (!existsSync(fontsDir)) return null;
  const fcDir = path.join(tmpRoot, 'fontconfig');
  mkdirSync(fcDir, { recursive: true });
  const confPath = path.join(fcDir, 'fonts.conf');
  const xml = `<?xml version="1.0"?>
<!DOCTYPE fontconfig SYSTEM "fonts.dtd">
<fontconfig>
  <dir>${fontsDir}</dir>
  <cachedir>${fcDir}</cachedir>
  <alias binding="strong"><family>sans-serif</family><prefer><family>JetBrains Mono</family></prefer></alias>
  <alias binding="strong"><family>system-ui</family><prefer><family>JetBrains Mono</family></prefer></alias>
  <alias binding="strong"><family>monospace</family><prefer><family>JetBrains Mono</family></prefer></alias>
</fontconfig>
`;
  writeFileSync(confPath, xml, 'utf8');
  return confPath;
}

function runCommandAsync(cmd, args, { cwd, env } = {}) {
  return new Promise((resolve) => {
    const start = performance.now();
    const child = spawn(cmd, args, {
      cwd,
      env: { ...process.env, ...env },
      stdio: ['ignore', 'pipe', 'pipe'],
    });
    let output = '';
    child.stdout.on('data', (chunk) => { output += chunk.toString(); });
    child.stderr.on('data', (chunk) => { output += chunk.toString(); });
    child.on('close', (code) => {
      resolve({ code: code ?? 1, ms: performance.now() - start, output });
    });
    child.on('error', (err) => {
      resolve({ code: 1, ms: performance.now() - start, output: err.message });
    });
  });
}

async function compileProbeBinary(dir, binPath, { probeSourceRoot, withCover = false }) {
  const relsToEnsure = [...PROBE_REL_PATHS];
  if (existsSync(path.join(dir, MV_FEATURE_MARKER)) && existsSync(path.join(probeSourceRoot, MV_PROBE_REL_PATH))) {
    relsToEnsure.push(MV_PROBE_REL_PATH);
  }
  const injectedPaths = [];
  for (const rel of relsToEnsure) {
    const target = path.join(dir, rel);
    if (!existsSync(target)) {
      const src = path.join(probeSourceRoot, rel);
      if (!existsSync(src)) {
        throw new Error(`Probe file ${rel} missing in ${dir} and ${probeSourceRoot}`);
      }
      copyFileSync(src, target);
      injectedPaths.push(target);
    }
  }

  try {
    const args = ['test', ...GO_BUILD_FLAGS, '-c', '-o', binPath];
    if (withCover) args.push('-cover');
    args.push('./apps/desktop/internal/ui');
    const res = await runCommandAsync(GO_BIN, args, { cwd: dir });
    if (res.code !== 0) {
      throw new Error(`Compile GPU probe failed in ${dir} (${(res.ms / 1000).toFixed(2)}s):\n${res.output.trim()}`);
    }
    return { compileMs: res.ms, injected: injectedPaths.length > 0 };
  } finally {
    for (const p of injectedPaths) {
      rmSync(p, { force: true });
    }
  }
}

async function executeProbeBinary(binPath, cwd, outDir, { scenes, theme, scale, locale, fontconfig, coverProfilePath }) {
  const env = {
    AMDL_GPU_DIFF_OUT: outDir,
    AMDL_GPU_DIFF_SCALE: String(scale),
    AMDL_GPU_DIFF_LOCALE: String(locale || 'en'),
    AMDL_GPU_DIFF_THEME: String(theme || 'dark'),
    TZ: 'UTC',
  };
  if (scenes && scenes !== 'all') env.AMDL_GPU_DIFF_SCENES = scenes;
  if (fontconfig) env.FONTCONFIG_FILE = fontconfig;
  delete env.AMDL_SKIP_GPU_TESTS;

  const args = ['-test.count=1', `-test.run=${PROBE_TEST_REGEX}`];
  if (coverProfilePath) args.push(`-test.coverprofile=${coverProfilePath}`);

  const uiPkgDir = path.join(cwd, 'apps/desktop/internal/ui');
  const res = await runCommandAsync(binPath, args, { cwd: uiPkgDir, env });
  if (res.code !== 0) {
    throw new Error(`GPU probe execution failed in ${cwd} (${(res.ms / 1000).toFixed(2)}s):\n${res.output.trim()}`);
  }
  const manifestPath = path.join(outDir, 'manifest.json');
  if (!existsSync(manifestPath)) {
    throw new Error(`GPU probe exited 0 in ${cwd} but did not write manifest.json:\n${res.output.trim()}`);
  }
  const manifest = JSON.parse(readFileSync(manifestPath, 'utf8'));
  return { manifest, wallMs: res.ms };
}

function resolveGitRef(repoDir, ref) {
  return execFileSync('git', ['rev-parse', '--verify', `${ref}^{commit}`], {
    cwd: repoDir,
    encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'pipe'],
  }).trim();
}

function addDetachedWorktree(repoDir, worktreeDir, sha) {
  execFileSync('git', ['worktree', 'add', '--detach', '--quiet', worktreeDir, sha], {
    cwd: repoDir,
    stdio: ['ignore', 'pipe', 'pipe'],
  });
}

function removeWorktreeSafe(repoDir, worktreeDir) {
  if (!worktreeDir || !existsSync(worktreeDir)) return;
  try {
    execFileSync('git', ['worktree', 'remove', '--force', worktreeDir], {
      cwd: repoDir,
      stdio: ['ignore', 'ignore', 'ignore'],
    });
  } catch {
    rmSync(worktreeDir, { recursive: true, force: true });
  }
}

// ---------------------------------------------------------------------------
// HTML visual report generator
// ---------------------------------------------------------------------------
function escapeHTML(s) {
  return String(s ?? '')
    .replaceAll('&', '&amp;')
    .replaceAll('<', '&lt;')
    .replaceAll('>', '&gt;')
    .replaceAll('"', '&quot;');
}

function buildHTMLReport(summary) {
  const fallbackBanner = summary.baseFallback
    ? `<div class="cov-box" style="border-color:#f59e0b;color:#fde68a;">
        <div><b>Base compile fallback (Head-only invariants &amp; self-parity ran):</b> Base <code>${escapeHTML(summary.baseLabel)}</code> could not compile the current GPU probe (likely an API or signature refactor between Base and Head): <code>${escapeHTML(summary.baseFallback.summary)}</code></div>
      </div>`
    : '';
  const covBanner = summary.coverage
    ? `<div class="cov-box">
        <div><b>UI Coverage (Go compiler instrumentation):</b> <code>${summary.coverage.pct}%</code> (${summary.coverage.coveredStmts}/${summary.coverage.totalStmts} statements in <code>apps/desktop/internal/ui</code>)
        ${summary.coverage.changedLines ? ` · <b>Changed UI lines executed on GPU:</b> <code>${summary.coverage.changedLines.pct}%</code> (${summary.coverage.changedLines.coveredTouched}/${summary.coverage.changedLines.executableTouched} touched stmts)` : ''}</div>
      </div>`
    : '';

  const rows = summary.scenes.map((sc) => {
    const statusClass =
      sc.status === 'PASS' ? 'pass' :
      sc.status === 'NEW' ? 'new' :
      sc.status === 'IGNORED' ? 'ignored' :
      sc.status === 'CHANGED' ? 'changed' : 'fail';
    const pxInfo = sc.pixel
      ? `${(sc.pixel.diffRatio * 100).toFixed(3)}% (${sc.pixel.diffPixels} px)`
      : '—';
    const layoutInfo = sc.layout
      ? `max ${sc.layout.maxRectDelta} DIP · moved=${sc.layout.movedNodes.length} state=${sc.layout.stateChanges.length} +${sc.layout.addedNodes.length}/-${sc.layout.removedNodes.length}`
      : '—';
    const details = [];
    for (const iss of sc.issues || []) {
      details.push(`<div class="detail-item fail-txt">[${escapeHTML(iss.kind)}] ${escapeHTML(iss.message)}</div>`);
    }
    if (sc.selfParity && sc.selfParity.failed) {
      details.push(`<div class="detail-item fail-txt">[self-parity vs ${escapeHTML(sc.selfParity.peer)}] px=${(sc.selfParity.pixel.diffRatio * 100).toFixed(3)}% (${sc.selfParity.pixel.diffPixels}px), maxRect=${sc.selfParity.layout.maxRectDelta} DIP, moved=${sc.selfParity.layout.movedNodes.length}, state=${sc.selfParity.layout.stateChanges.length}</div>`);
    }
    for (const m of (sc.layout?.movedNodes || []).slice(0, 6)) {
      details.push(`<div class="detail-item mono">moved ${escapeHTML(m.role)} "${escapeHTML(m.name)}": dx=${m.dx}, dy=${m.dy}, dw=${m.dw}, dh=${m.dh} DIP</div>`);
    }
    for (const tb of (sc.layout?.textBoxDiffs || []).slice(0, 6)) {
      details.push(`<div class="detail-item mono">text "${escapeHTML(tb.text)}": dx=${tb.dx}, dy=${tb.dy}, dw=${tb.dw}, dh=${tb.dh} DIP</div>`);
    }
    for (const s of (sc.layout?.stateChanges || []).slice(0, 5)) {
      details.push(`<div class="detail-item mono">state ${escapeHTML(s.role)} "${escapeHTML(s.name)}" .${escapeHTML(s.field)}: ${escapeHTML(s.base)} → ${escapeHTML(s.head)}</div>`);
    }
    for (const n of (sc.layout?.removedNodes || []).slice(0, 5)) {
      details.push(`<div class="detail-item mono">-a11y ${escapeHTML(n.role)} "${escapeHTML(n.name)}"</div>`);
    }
    for (const n of (sc.layout?.addedNodes || []).slice(0, 5)) {
      details.push(`<div class="detail-item mono">+a11y ${escapeHTML(n.role)} "${escapeHTML(n.name)}"</div>`);
    }

    const diffImgBlock = sc.diffImage
      ? `<div class="diff-img-wrap"><div class="img-cap">Base (left) · Head (middle) · Diff highlight (right)</div><img src="${escapeHTML(sc.diffImage)}" alt="${escapeHTML(sc.id)} diff"/></div>`
      : '';
    const selfImgBlock = sc.selfParity?.diffImage
      ? `<div class="diff-img-wrap"><div class="img-cap">Self-Parity: Fresh Reference (left) · Roundtrip/Return (middle) · Diff (right)</div><img src="${escapeHTML(sc.selfParity.diffImage)}" alt="${escapeHTML(sc.id)} self-parity diff"/></div>`
      : '';

    return `<section class="scene ${statusClass}">
      <div class="scene-head">
        <span class="badge ${statusClass}">${escapeHTML(sc.status)}</span>
        <span class="scene-id">${escapeHTML(sc.id)}</span>
        <span class="group">${escapeHTML(sc.group)}</span>
        ${sc.kind ? `<span class="group">${escapeHTML(sc.kind)}</span>` : ''}
        <span class="metrics">px: ${pxInfo} · layout: ${layoutInfo}</span>
      </div>
      <div class="desc">${escapeHTML(sc.description)}</div>
      ${details.length ? `<div class="details">${details.join('')}</div>` : ''}
      ${diffImgBlock}
      ${selfImgBlock}
    </section>`;
  }).join('\n');

  return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8"/>
<title>AMDL GPU Visual Diff Report</title>
<style>
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; background: #0f1115; color: #e6e8ec; margin: 0; padding: 24px; line-height: 1.5; }
  h1 { font-size: 20px; margin: 0 0 6px; }
  .meta { color: #9aa3b2; font-size: 13px; margin-bottom: 12px; }
  .cov-box { background: #171a21; border: 1px solid #2b3242; border-radius: 8px; padding: 10px 14px; font-size: 12.5px; margin-bottom: 18px; }
  .scene { background: #171a21; border: 1px solid #262b36; border-radius: 10px; padding: 14px 16px; margin-bottom: 14px; }
  .scene.fail { border-color: #ef4444; }
  .scene.changed { border-color: #f59e0b; }
  .scene.new { border-color: #38bdf8; }
  .scene.ignored { opacity: 0.7; }
  .scene-head { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin-bottom: 4px; }
  .badge { font-size: 11px; font-weight: 700; padding: 2px 8px; border-radius: 999px; }
  .badge.pass { background: rgba(34,197,94,0.16); color: #4ade80; }
  .badge.new { background: rgba(56,189,248,0.16); color: #38bdf8; }
  .badge.ignored { background: rgba(148,163,184,0.18); color: #94a3b8; }
  .badge.changed { background: rgba(245,158,11,0.18); color: #fbbf24; }
  .badge.fail { background: rgba(239,68,68,0.18); color: #f87171; }
  .scene-id { font-family: ui-monospace, monospace; font-weight: 600; font-size: 14px; }
  .group { font-size: 11px; color: #9aa3b2; background: #232834; padding: 1px 6px; border-radius: 4px; }
  .metrics { margin-left: auto; font-size: 12px; color: #9aa3b2; font-family: ui-monospace, monospace; }
  .desc { font-size: 12.5px; color: #9aa3b2; margin-bottom: 8px; }
  .details { background: #111319; border-radius: 6px; padding: 8px 10px; margin-top: 6px; font-size: 12px; }
  .detail-item { margin: 2px 0; }
  .fail-txt { color: #f87171; }
  .mono { font-family: ui-monospace, monospace; color: #cbd5e1; }
  .diff-img-wrap { margin-top: 10px; }
  .img-cap { font-size: 11.5px; color: #9aa3b2; margin-bottom: 4px; }
  img { max-width: 100%; height: auto; border-radius: 6px; border: 1px solid #2a303d; display: block; }
</style>
</head>
<body>
  <h1>AMDL Hardware GPU Visual, Layout &amp; Coverage Diff Report</h1>
  <div class="meta">
    Mode: <b>${escapeHTML(summary.mode)}</b> · Base: <code>${escapeHTML(summary.baseLabel)}</code> · Head: <code>${escapeHTML(summary.headLabel)}</code> · Theme: ${escapeHTML(summary.theme)} · Scale: ${summary.scale}x ·
    Total: ${summary.counts.total} (PASS: ${summary.counts.pass}, NEW: ${summary.counts.new}, IGNORED: ${summary.counts.ignored}, CHANGED: ${summary.counts.changed}, FAIL: ${summary.counts.fail}) ·
    Compile: ${(summary.timings.compileMs / 1000).toFixed(2)}s · GPU: ${(summary.timings.gpuHeadMs / 1000).toFixed(2)}s+${(summary.timings.gpuBaseMs / 1000).toFixed(2)}s · Diff: ${(summary.timings.diffMs / 1000).toFixed(2)}s · Wall: ${(summary.elapsedMs / 1000).toFixed(2)}s
  </div>
  ${fallbackBanner}
  ${covBanner}
  ${rows}
</body>
</html>
`;
}

// ---------------------------------------------------------------------------
// CLI argument parser & main driver
// ---------------------------------------------------------------------------
function printHelp() {
  console.log(`AMDL Hardware-GPU Visual, Layout, Accessibility & Coverage Diff Gate
Automatically discovers all Settings sections and interactive controls (tabs,
segments, switches, modals, hover, scroll, drags, focus, roundtrips), compiles
Base & Head in parallel, renders on the local hardware GPU, and measures real
Go compiler UI statement & changed-line coverage.

Usage:
  make gpu-diff [BASE=origin/main] [SCENES=all] [THEME=dark] [SCALE=1] [LOCALE=en]
  node .github/scripts/gpu-visual-diff.mjs [options]

Common workflows:
  make gpu-diff                                    # Full auto-discovered matrix vs origin/main
  STRICT_DESKTOP=1 make gpu-diff                   # Fail on ANY desktop visual/layout/a11y diff
  THEME=both make gpu-diff                         # Exhaustive Dark + Light dual-theme sweep
  SELF_ONLY=1 make gpu-diff                        # Single-branch invariants + roundtrips (~2s)
  SCENES=player THEME=both SCALE=2 make gpu-diff   # Deep @2x dual-theme player audit
  node .github/scripts/gpu-visual-diff.mjs --list-scenes

Options:
  --base <ref>          Git ref to compare against (default: origin/main)
  --head <ref>          Compare a git ref instead of the current working tree
  --head-dir <path>     Run against another AMDL checkout/worktree directory (read-only)
  --self-only           Run single-revision invariants + roundtrip self-parity only
  --scenes <csv>        Scene IDs, groups (desktop, mobile, all), or tags (core, player, settings, settings-auto, modals, actions, tabs, scroll, drag, hover, roundtrip, spatial)
  --ignore <csv>        Comma-separated scene IDs or tags with intentional changes (downgraded to IGNORED)
  --theme <mode>        Theme to render: dark, light, or both (default: dark)
  --scale <num>         Render scale factor, e.g. 1 or 2 (default: 1)
  --locale <lang>       Locale: en, zh-Hans, zh-Hant, ja (default: en)
  --no-coverage         Disable Go compiler -coverprofile measurement on Head
  --min-diff-coverage <p> Fail if changed UI executable lines covered on GPU < p% (0..100)
  --min-diff-stmts <n>  Minimum touched UI statements before --min-diff-coverage enforces (default: 0)
  --list-scenes         List all registered suites & auto-discovered settings sections
  --out <dir>           Directory to keep PNGs, 3-up diffs, summary.json, and report.html
  --strict              Exit 1 if any non-ignored scene differs or fails an invariant
  --strict-desktop      Exit 1 if any non-ignored desktop scene differs or fails an invariant
  --channel-slack <n>   Per-channel RGBA slack 0..255 (default: 8)
  --pixel-slack <f>     Max allowed differing pixel ratio (default: 0.0005)
  --rect-tol <dip>      Max allowed DIP rect delta (default: 0.5)
  --json                Emit machine-readable JSON summary
  --help                Print this help`);
}

export function parseArgs(argv) {
  const opts = {
    base: 'origin/main',
    head: null,
    headDir: null,
    selfOnly: false,
    scenes: 'all',
    ignore: [],
    theme: 'dark',
    scale: 1,
    locale: 'en',
    coverage: true,
    minDiffCoverage: null,
    minDiffStmts: 0,
    listScenes: false,
    out: null,
    strict: false,
    strictDesktop: false,
    channelSlack: 8,
    pixelSlack: 0.0005,
    rectTol: 0.5,
    json: false,
    help: false,
  };
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    if (a === '--base') opts.base = argv[++i];
    else if (a === '--head') opts.head = argv[++i];
    else if (a === '--head-dir') opts.headDir = path.resolve(argv[++i]);
    else if (a === '--self-only') opts.selfOnly = true;
    else if (a === '--scenes') opts.scenes = argv[++i];
    else if (a === '--ignore') opts.ignore = String(argv[++i] || '').split(',').map((s) => s.trim()).filter(Boolean);
    else if (a === '--theme') opts.theme = argv[++i];
    else if (a === '--scale') opts.scale = Number(argv[++i]);
    else if (a === '--locale') opts.locale = argv[++i];
    else if (a === '--no-coverage') opts.coverage = false;
    else if (a === '--min-diff-coverage') opts.minDiffCoverage = Number(argv[++i]);
    else if (a === '--min-diff-stmts') opts.minDiffStmts = Number(argv[++i]);
    else if (a === '--list-scenes') opts.listScenes = true;
    else if (a === '--out') opts.out = path.resolve(argv[++i]);
    else if (a === '--strict') opts.strict = true;
    else if (a === '--strict-desktop') opts.strictDesktop = true;
    else if (a === '--channel-slack') opts.channelSlack = Number(argv[++i]);
    else if (a === '--pixel-slack') opts.pixelSlack = Number(argv[++i]);
    else if (a === '--rect-tol') opts.rectTol = Number(argv[++i]);
    else if (a === '--json') opts.json = true;
    else if (a === '--help' || a === '-h') opts.help = true;
    else throw new Error(`Unknown option: ${a} (run with --help for usage)`);
  }
  return opts;
}

export function evaluateDiffCoverageGate(changedLines, { minDiffCoverage = null, minDiffStmts = 0 } = {}) {
  if (minDiffCoverage == null || !Number.isFinite(minDiffCoverage) || minDiffCoverage <= 0) {
    return { failed: false, reason: null };
  }
  if (!changedLines || changedLines.executableTouched <= 0) {
    return { failed: false, reason: null };
  }
  const minStmts = Number.isFinite(minDiffStmts) && minDiffStmts > 0 ? minDiffStmts : 0;
  if (changedLines.executableTouched < minStmts) {
    return { failed: false, reason: null };
  }
  if (changedLines.pct >= minDiffCoverage) {
    return { failed: false, reason: null };
  }
  const thresholdNote = minStmts > 0 ? ` (min ${minDiffCoverage}% when >= ${minStmts} touched stmts)` : ` (min ${minDiffCoverage}%)`;
  return {
    failed: true,
    reason: `changed UI lines covered on GPU = ${changedLines.pct}% (${changedLines.coveredTouched}/${changedLines.executableTouched} stmts)${thresholdNote} — add or extend scenes in apps/desktop/internal/ui/gpu_visual_diff_suites_test.go so new/changed desktop UI executes on the hardware GPU.`,
  };
}

export function matchSceneIgnore(rec, ignoreSet, matchedIgnores, { strictDesktop = false } = {}) {
  if (ignoreSet.size === 0) return false;
  const keys = strictDesktop
    ? [rec.id, rec.baseId, ...(rec.tags || [])].filter(Boolean)
    : [rec.id, rec.baseId, rec.group, rec.kind, ...(rec.tags || [])].filter(Boolean);
  // Also allow canonical ID stripped of -dark / -light suffix for older manifests.
  const stripped = rec.id.replace(/-(?:dark|light)$/, '');
  if (stripped !== rec.id) keys.push(stripped);
  let hit = false;
  for (const k of keys) {
    if (ignoreSet.has(k)) {
      matchedIgnores.add(k);
      hit = true;
    }
  }
  return hit;
}

export function evaluateStrictDesktopIgnoreBypass(scenes, ignoreSet, { strictDesktop = false } = {}) {
  if (!strictDesktop || !ignoreSet || ignoreSet.size === 0) return null;
  const desktopScenes = (scenes || []).filter((s) => s.group === 'desktop');
  if (desktopScenes.length <= 1) return null;
  if (!desktopScenes.every((s) => matchSceneIgnore(s, ignoreSet, new Set(), { strictDesktop: true }))) {
    return null;
  }
  return `strict-desktop --ignore pattern(s) (${[...ignoreSet].join(', ')}) match all ${desktopScenes.length} desktop scenes; list only the specific scenes or feature tags intentionally changed`;
}

// resolveCompilePair decides whether a parallel Head+Base compile can proceed.
// A Head compile error is always fatal; if Head succeeds while an older Base
// fails to compile with the injected probe (e.g. after a UI API/type refactor),
// gracefully degrade to Head-only invariants & self-parity instead of blocking
// commits or CI.
export function resolveCompilePair(headOutcome, baseOutcome) {
  if (!headOutcome || headOutcome.status === 'rejected') {
    const err = headOutcome?.reason;
    throw err instanceof Error ? err : new Error(String(err || 'Head GPU probe compile failed'));
  }
  if (baseOutcome && baseOutcome.status === 'rejected') {
    const raw = baseOutcome.reason instanceof Error
      ? baseOutcome.reason.message
      : String(baseOutcome.reason || 'Base GPU probe compile failed');
    const lines = raw.split('\n').map((l) => l.trim()).filter(Boolean);
    const diag = lines.find((l) => /\.go:\d+/.test(l) || /undefined:|cannot use|too many|not enough|has no field/.test(l))
      || lines[1]
      || lines[0]
      || 'Base compile error';
    return {
      hasBase: false,
      baseFallback: {
        summary: diag,
        reason: raw,
      },
    };
  }
  return {
    hasBase: Boolean(baseOutcome && baseOutcome.status === 'fulfilled'),
    baseFallback: null,
  };
}

export async function runGpuVisualDiff(opts) {
  const started = performance.now();
  const scriptDir = path.dirname(fileURLToPath(import.meta.url));
  const scriptRepoRoot = path.resolve(scriptDir, '../..');
  const headRepoDir = opts.headDir || process.cwd();
  const probeSourceRoot = existsSync(path.join(headRepoDir, PROBE_REL_PATHS[0]))
    ? headRepoDir
    : scriptRepoRoot;

  const keepOut = Boolean(opts.out);
  const outRoot = opts.out || mkdtempSync(path.join(os.tmpdir(), 'amdl-gpu-diff-'));
  mkdirSync(outRoot, { recursive: true });
  const tmpWork = mkdtempSync(path.join(os.tmpdir(), 'amdl-gpu-diff-work-'));

  let baseWorktree = null;
  let headWorktree = null;

  try {
    const fontconfig = createPinnedFontconfig(headRepoDir, tmpWork) || createPinnedFontconfig(scriptRepoRoot, tmpWork);

    let headDir = headRepoDir;
    let headLabel = opts.headDir ? `worktree:${path.basename(opts.headDir)}` : 'working-tree';
    if (opts.head) {
      const headSha = resolveGitRef(headRepoDir, opts.head);
      headLabel = `${opts.head} (${headSha.slice(0, 8)})`;
      headWorktree = path.join(tmpWork, 'wt-head');
      addDetachedWorktree(headRepoDir, headWorktree, headSha);
      headDir = headWorktree;
    }

    let baseDir = null;
    let baseLabel = 'none (self-only)';
    if (!opts.selfOnly) {
      const baseSha = resolveGitRef(headRepoDir, opts.base);
      baseLabel = `${opts.base} (${baseSha.slice(0, 8)})`;
      baseWorktree = path.join(tmpWork, 'wt-base');
      addDetachedWorktree(headRepoDir, baseWorktree, baseSha);
      baseDir = baseWorktree;
    }

    const headOut = path.join(outRoot, 'head');
    const baseOut = path.join(outRoot, 'base');
    const diffOut = path.join(outRoot, 'diffs');
    mkdirSync(headOut, { recursive: true });
    if (baseDir) mkdirSync(baseOut, { recursive: true });
    mkdirSync(diffOut, { recursive: true });

    // 1. PARALLEL compile of Head (+ optional Base) test binaries!
    // If Head compiles cleanly but an older Base cannot compile the injected
    // probe (e.g. after a UI API refactor), automatically degrade to Head-only
    // invariants & self-parity rather than deadlocking commits/CI.
    const compileStart = performance.now();
    const headBin = path.join(tmpWork, 'ui-head.test');
    const baseBin = path.join(tmpWork, 'ui-base.test');
    const compileJobs = [
      compileProbeBinary(headDir, headBin, { probeSourceRoot, withCover: opts.coverage }),
    ];
    if (baseDir) {
      compileJobs.push(compileProbeBinary(baseDir, baseBin, { probeSourceRoot, withCover: false }));
    }
    const [headCompileOutcome, baseCompileOutcome = null] = await Promise.allSettled(compileJobs);
    const { hasBase, baseFallback } = resolveCompilePair(headCompileOutcome, baseCompileOutcome);
    const compileMs = performance.now() - compileStart;

    // 2. SEQUENTIAL hardware GPU execution (zero Vulkan GPU contention!)
    const coverProfilePath = opts.coverage ? path.join(tmpWork, 'head-ui.cov') : null;
    const headRun = await executeProbeBinary(headBin, headDir, headOut, {
      scenes: opts.scenes,
      theme: opts.theme,
      scale: opts.scale,
      locale: opts.locale,
      fontconfig,
      coverProfilePath,
    });
    const baseRun = hasBase
      ? await executeProbeBinary(baseBin, baseDir, baseOut, {
          scenes: opts.scenes,
          theme: opts.theme,
          scale: opts.scale,
          locale: opts.locale,
          fontconfig,
          coverProfilePath: null,
        })
      : null;

    // 3. Diff phase (fast-path raw buffer identity + pixel/layout/a11y/self-parity)
    const diffStart = performance.now();
    const ignoreSet = new Set(opts.ignore || []);
    const matchedIgnores = new Set();
    const headById = new Map(headRun.manifest.scenes.map((s) => [s.id, s]));
    const baseById = new Map((baseRun?.manifest.scenes || []).map((s) => [s.id, s]));
    const decodedHead = new Map();
    const getHeadImg = (id) => {
      if (!decodedHead.has(id)) {
        decodedHead.set(id, decodePNG(readFileSync(path.join(headOut, `${id}.png`))));
      }
      return decodedHead.get(id);
    };

    const sceneResults = [];
    let anyFail = false;
    let anyChanged = false;
    let anyDesktopChanged = false;

    for (const hRec of headRun.manifest.scenes) {
      const issues = [...(hRec.issues || [])];
      const ignored = matchSceneIgnore(hRec, ignoreSet, matchedIgnores, { strictDesktop: opts.strictDesktop });

      let selfParity = null;
      if (hRec.parityPeer && headById.has(hRec.parityPeer)) {
        const peerRec = headById.get(hRec.parityPeer);
        const pxCmp = compareRGBAImages(getHeadImg(peerRec.id), getHeadImg(hRec.id), {
          channelSlack: opts.channelSlack,
          pixelSlack: opts.pixelSlack,
          renderDiff: true,
        });
        const metaCmp = diffSceneMetadata(peerRec, hRec, { rectTol: opts.rectTol });
        const failed = pxCmp.changed || metaCmp.changed;
        let diffImage = null;
        if (failed && pxCmp.triptychPNG) {
          const fname = `${hRec.id}.self-parity.diff.png`;
          writeFileSync(path.join(diffOut, fname), pxCmp.triptychPNG);
          diffImage = `diffs/${fname}`;
        }
        selfParity = {
          peer: peerRec.id,
          failed,
          diffImage,
          pixel: {
            diffPixels: pxCmp.diffPixels,
            diffRatio: pxCmp.diffRatio,
            maxChannelDelta: pxCmp.maxChannelDelta,
            diffBBox: pxCmp.diffBBox,
          },
          layout: metaCmp,
        };
      }

      let pixelCmp = null;
      let layoutCmp = null;
      let diffImage = null;
      const bRec = baseById.get(hRec.id);
      const isNewScene = Boolean(baseRun && !bRec);
      if (bRec) {
        const bImg = decodePNG(readFileSync(path.join(baseOut, `${bRec.id}.png`)));
        const hImg = getHeadImg(hRec.id);
        const px = compareRGBAImages(bImg, hImg, {
          channelSlack: opts.channelSlack,
          pixelSlack: opts.pixelSlack,
          renderDiff: true,
        });
        const meta = diffSceneMetadata(bRec, hRec, { rectTol: opts.rectTol });
        if (px.changed && px.triptychPNG) {
          const fname = `${hRec.id}.diff.png`;
          writeFileSync(path.join(diffOut, fname), px.triptychPNG);
          diffImage = `diffs/${fname}`;
        }
        pixelCmp = {
          sameDims: px.sameDims,
          diffPixels: px.diffPixels,
          diffRatio: px.diffRatio,
          maxChannelDelta: px.maxChannelDelta,
          diffBBox: px.diffBBox,
          changed: px.changed,
        };
        layoutCmp = meta;
      }

      const hasInvariantFail = issues.length > 0 || Boolean(selfParity?.failed);
      const hasBaseDiff = Boolean(pixelCmp?.changed || layoutCmp?.changed);
      let status = 'PASS';
      if (hasInvariantFail) status = 'FAIL';
      else if (isNewScene) status = 'NEW';
      else if (hasBaseDiff && ignored) status = 'IGNORED';
      else if (hasBaseDiff) status = 'CHANGED';

      if (status === 'FAIL') anyFail = true;
      if (status === 'CHANGED') {
        anyChanged = true;
        if (hRec.group === 'desktop') anyDesktopChanged = true;
      }

      sceneResults.push({
        id: hRec.id,
        group: hRec.group,
        kind: hRec.kind || 'screen',
        tags: hRec.tags || [],
        description: hRec.description,
        status,
        renderMs: hRec.renderMs,
        untracked: hRec.untracked,
        issues,
        selfParity,
        pixel: pixelCmp,
        layout: layoutCmp,
        diffImage,
      });
    }
    const diffMs = performance.now() - diffStart;

    // 4. Parse real Go compiler coverage + changed-line coverage audit
    let coverage = null;
    if (coverProfilePath && existsSync(coverProfilePath)) {
      const parsed = parseCoverProfile(readFileSync(coverProfilePath, 'utf8'));
      let changedLines = null;
      if (!opts.selfOnly) {
        const touched = collectChangedUiLines(headRepoDir, opts.base, opts.head);
        if (touched.size > 0) {
          changedLines = auditChangedLineCoverage(parsed, touched);
        }
      }
      const handlers = auditInteractiveHandlers(headDir, parsed);
      coverage = {
        totalStmts: parsed.totalStmts,
        coveredStmts: parsed.coveredStmts,
        pct: parsed.pct,
        handlers,
        topUncoveredFiles: parsed.files.slice(0, 10),
        changedLines,
      };
    }

    const diffCovGate = evaluateDiffCoverageGate(coverage?.changedLines, {
      minDiffCoverage: opts.minDiffCoverage,
      minDiffStmts: opts.minDiffStmts,
    });
    const diffCovFailed = diffCovGate.failed;

    const counts = {
      total: sceneResults.length,
      pass: sceneResults.filter((s) => s.status === 'PASS').length,
      new: sceneResults.filter((s) => s.status === 'NEW').length,
      ignored: sceneResults.filter((s) => s.status === 'IGNORED').length,
      changed: sceneResults.filter((s) => s.status === 'CHANGED').length,
      fail: sceneResults.filter((s) => s.status === 'FAIL').length,
    };
    const unusedIgnores = [...ignoreSet].filter((k) => !matchedIgnores.has(k));
    const ignoreBypassError = evaluateStrictDesktopIgnoreBypass(headRun.manifest.scenes, ignoreSet, {
      strictDesktop: opts.strictDesktop,
    });
    const summary = {
      mode: baseFallback ? 'self-only-fallback' : (opts.selfOnly ? 'self-only' : 'base-vs-head'),
      baseLabel,
      headLabel,
      baseFallback,
      strictMode: Boolean(opts.strict || opts.strictDesktop),
      scenesFilter: opts.scenes,
      theme: opts.theme,
      scale: opts.scale,
      locale: opts.locale,
      unusedIgnores,
      elapsedMs: Math.round(performance.now() - started),
      timings: {
        compileMs: Math.round(compileMs),
        gpuHeadMs: Math.round(headRun.manifest.totalMs),
        gpuBaseMs: baseRun ? Math.round(baseRun.manifest.totalMs) : 0,
        diffMs: Math.round(diffMs),
      },
      probeMs: {
        head: Math.round(headRun.manifest.totalMs),
        base: baseRun ? Math.round(baseRun.manifest.totalMs) : 0,
      },
      coverage,
      diffCovGate,
      ignoreBypassError,
      outDir: outRoot,
      counts,
      scenes: sceneResults,
    };

    const shouldFail = anyFail || diffCovFailed || Boolean(ignoreBypassError) || (opts.strict && anyChanged) || (opts.strictDesktop && anyDesktopChanged);
    const keepArtifacts = keepOut || anyFail || diffCovFailed || Boolean(ignoreBypassError) || anyChanged || counts.new > 0;
    if (keepArtifacts) {
      writeFileSync(path.join(outRoot, 'summary.json'), JSON.stringify(summary, null, 2) + '\n', 'utf8');
      writeFileSync(path.join(outRoot, 'report.html'), buildHTMLReport(summary), 'utf8');
    } else {
      rmSync(outRoot, { recursive: true, force: true });
      summary.outDir = null;
    }

    return { summary, exitCode: shouldFail ? 1 : 0 };
  } finally {
    removeWorktreeSafe(headRepoDir, baseWorktree);
    removeWorktreeSafe(headRepoDir, headWorktree);
    rmSync(tmpWork, { recursive: true, force: true });
  }
}

function printHumanSummary(summary) {
  console.log(`\ngpu-visual-diff (${summary.mode}) · Base: ${summary.baseLabel} · Head: ${summary.headLabel} · theme=${summary.theme} scale=${summary.scale}x locale=${summary.locale}`);
  const t = summary.timings;
  console.log(`  Timings: compile(parallel)=${(t.compileMs / 1000).toFixed(2)}s · GPU head=${t.gpuHeadMs}ms${t.gpuBaseMs ? ` base=${t.gpuBaseMs}ms` : ''} · diff=${t.diffMs}ms · total=${(summary.elapsedMs / 1000).toFixed(2)}s`);
  console.log(`  Scenes:  total=${summary.counts.total} (PASS=${summary.counts.pass}, NEW=${summary.counts.new}, IGNORED=${summary.counts.ignored}, CHANGED=${summary.counts.changed}, FAIL=${summary.counts.fail})`);
  if (summary.baseFallback) {
    console.log(`  warn: base ${summary.baseLabel} failed to compile with current GPU probe (likely an API/signature refactor between Base and Head); degraded to Head-only invariants + self-parity.`);
    console.log(`        cause: ${summary.baseFallback.summary}`);
    if (summary.strictMode) {
      console.log(`        note: Base-vs-Head pixel diff was skipped under strict mode due to base compile incompatibility; Head invariants and self-parity are still strictly enforced.`);
    }
  }
  if (summary.unusedIgnores && summary.unusedIgnores.length > 0) {
    console.log(`  warn: unused --ignore pattern(s) matched 0 scenes: ${summary.unusedIgnores.join(', ')}`);
  }
  if (summary.coverage) {
    const cl = summary.coverage.changedLines;
    const hd = summary.coverage.handlers;
    const scopeTxt = summary.scenesFilter && summary.scenesFilter !== 'all' ? ` [scope: --scenes=${summary.scenesFilter}]` : '';
    const hdTxt = hd ? ` · interactive handlers: ${hd.pct}% (${hd.covered}/${hd.total})` : '';
    const clTxt = cl ? ` · changed UI lines on GPU: ${cl.pct}% (${cl.coveredTouched}/${cl.executableTouched} stmts)` : '';
    console.log(`  Coverage (Go compiler${scopeTxt}): ${summary.coverage.pct}% (${summary.coverage.coveredStmts}/${summary.coverage.totalStmts} stmts)${hdTxt}${clTxt}`);
    if (cl && cl.uncoveredBlocks.length > 0) {
      console.log(`  Uncovered changed UI blocks (${cl.uncoveredBlocks.length}, showing up to 8):`);
      for (const blk of cl.uncoveredBlocks.slice(0, 8)) {
        console.log(`    - ${blk}`);
      }
    }
  }
  if (summary.diffCovGate?.failed) {
    console.log(`  FAIL [diff-coverage] ${summary.diffCovGate.reason}`);
  }
  if (summary.ignoreBypassError) {
    console.log(`  FAIL [strict-desktop] ${summary.ignoreBypassError}`);
  }
  console.log('');
  for (const sc of summary.scenes) {
    if (sc.status === 'PASS' && summary.counts.total > 35) continue; // Keep terminal focused when running exhaustive 90+ matrix; full list in summary.json & report.html
    const tag = sc.status.padEnd(7);
    const px = sc.pixel ? `px=${(sc.pixel.diffRatio * 100).toFixed(3)}% (${sc.pixel.diffPixels})` : 'px=—';
    const lay = sc.layout
      ? `rectMax=${sc.layout.maxRectDelta}DIP moved=${sc.layout.movedNodes.length} state=${sc.layout.stateChanges.length} +${sc.layout.addedNodes.length}/-${sc.layout.removedNodes.length}`
      : 'layout=—';
    console.log(`  [${tag}] ${sc.id.padEnd(42)} (${sc.group.padEnd(7)}) ${px.padEnd(22)} ${lay}`);
    for (const iss of sc.issues || []) {
      console.log(`            ! [${iss.kind}] ${iss.message}`);
    }
    if (sc.selfParity?.failed) {
      const sp = sc.selfParity;
      console.log(`            ! [self-parity vs ${sp.peer}] px=${(sp.pixel.diffRatio * 100).toFixed(3)}% (${sp.pixel.diffPixels}px), rectMax=${sp.layout.maxRectDelta}DIP, moved=${sp.layout.movedNodes.length}, state=${sp.layout.stateChanges.length}, +${sp.layout.addedNodes.length}/-${sp.layout.removedNodes.length}`);
      for (const st of sp.layout.stateChanges.slice(0, 3)) {
        console.log(`              ~ state ${st.role} "${st.name}" .${st.field}: ${st.base} -> ${st.head}`);
      }
    }
    if (sc.layout?.changed && sc.status !== 'IGNORED') {
      for (const m of sc.layout.movedNodes.slice(0, 4)) {
        console.log(`            ~ moved ${m.role} "${m.name}": dx=${m.dx}, dy=${m.dy}, dw=${m.dw}, dh=${m.dh} DIP`);
      }
      for (const tb of sc.layout.textBoxDiffs.slice(0, 4)) {
        console.log(`            ~ text "${tb.text}": dx=${tb.dx}, dy=${tb.dy}, dw=${tb.dw}, dh=${tb.dh} DIP`);
      }
      for (const st of sc.layout.stateChanges.slice(0, 4)) {
        console.log(`            ~ state ${st.role} "${st.name}" .${st.field}: ${st.base} -> ${st.head}`);
      }
      for (const r of sc.layout.removedNodes.slice(0, 3)) {
        console.log(`            - a11y ${r.role} "${r.name}"`);
      }
      for (const a of sc.layout.addedNodes.slice(0, 3)) {
        console.log(`            + a11y ${a.role} "${a.name}"`);
      }
    }
  }
  if (summary.counts.pass > 0 && summary.counts.total > 35) {
    console.log(`  (${summary.counts.pass} PASS scenes omitted from terminal output; full matrix in summary.json & report.html)`);
  }
  if (summary.outDir) {
    console.log(`\nArtifacts kept at: ${summary.outDir}`);
    console.log(`  HTML report:  ${path.join(summary.outDir, 'report.html')}`);
    console.log(`  JSON summary: ${path.join(summary.outDir, 'summary.json')}`);
    const firstIssue = summary.scenes.find((s) => s.status === 'FAIL' || s.status === 'CHANGED');
    if (firstIssue) {
      console.log(`  Next: inspect report.html, or zoom in at @2x with:`);
      console.log(`    SCENES=${firstIssue.id} SCALE=2 THEME=both make gpu-diff`);
    }
  }
}

async function listRegisteredScenes(repoDir) {
  const res = await runCommandAsync(
    GO_BIN,
    ['test', ...GO_BUILD_FLAGS, '-count=1', '-v', '-run', PROBE_TEST_REGEX, './apps/desktop/internal/ui'],
    { cwd: repoDir, env: { AMDL_GPU_DIFF_LIST: '1' } },
  );
  if (res.code !== 0) {
    throw new Error(`Failed to list GPU diff scenes:\n${res.output.trim()}`);
  }
  const line = res.output.split('\n').find((l) => l.includes('GPU_DIFF_SCENES_JSON:'));
  if (!line) throw new Error('GPU probe did not emit scene list JSON');
  return JSON.parse(line.slice(line.indexOf('GPU_DIFF_SCENES_JSON:') + 'GPU_DIFF_SCENES_JSON:'.length));
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    const opts = parseArgs(process.argv.slice(2));
    if (opts.help) {
      printHelp();
      process.exit(0);
    }
    if (opts.listScenes) {
      const repoDir = opts.headDir || path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
      const scenes = await listRegisteredScenes(repoDir);
      if (opts.json) {
        console.log(JSON.stringify(scenes, null, 2));
      } else {
        console.log(`Registered GPU visual diff suites & auto-discovered settings (${scenes.length}):\n`);
        for (const sc of scenes) {
          const tags = (sc.tags || []).join(',');
          const peer = sc.parityPeer ? ` [peer=${sc.parityPeer}]` : '';
          console.log(`  ${sc.id.padEnd(36)} ${sc.group.padEnd(8)} ${(sc.kind || '').padEnd(14)} ${`${sc.width}x${sc.height}`.padEnd(10)} [${tags}]${peer}`);
          console.log(`    ${sc.description}`);
        }
      }
      process.exit(0);
    }
    const { summary, exitCode } = await runGpuVisualDiff(opts);
    if (opts.json) {
      console.log(JSON.stringify(summary, null, 2));
    } else {
      printHumanSummary(summary);
    }
    process.exit(exitCode);
  } catch (err) {
    console.error(`gpu-visual-diff error: ${err.message}`);
    process.exit(1);
  }
}

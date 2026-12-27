// Zero-dependency SVG badge renderer matching Shields.io's flat badge layout
// 1:1 (Verdana 11px anafanafo metrics, rx=3, 5px horizontal padding, subtle
// gradient and text shadow, Simple Icons GitHub / GitHub Actions marks).
// Static badges (UI, License) are committed under docs/assets/; dynamic badges
// (Release, Downloads, Go, CI) are rendered in CI and uploaded to R2 for the
// official amdl-demo Worker to serve at https://amdl.dev/badge/<name>.svg.
import { writeFileSync } from "node:fs";
import { join } from "node:path";

export const DYNAMIC_BADGE_NAMES = Object.freeze(["release", "downloads", "go", "ci"]);

export const STATIC_BADGE_SPECS = Object.freeze({
  "ui-mygo": {
    file: "docs/assets/badge-ui-mygo.svg",
    label: "UI",
    value: "MyGo",
    color: "#007f89",
    ariaLabel: "UI: MyGo",
  },
  license: {
    file: "docs/assets/badge-license.svg",
    label: "License",
    value: "AGPL-3.0",
    color: "#7460d8",
    ariaLabel: "License: AGPL-3.0",
  },
});

const FONT_FAMILY = "Verdana,Geneva,DejaVu Sans,sans-serif";
const LABEL_BG = "#24292f";
const HEIGHT = 20;
const HORIZ_PADDING = 5;
const LOGO_WIDTH = 14;
const LOGO_PADDING = 3;
const TOTAL_LOGO_WIDTH = LOGO_WIDTH + LOGO_PADDING;

// Exact printable ASCII advance widths from anafanafo's verdana-11px-normal table.
const VERDANA_11PX_WIDTHS = Object.freeze({
  " ": 3.87, "!": 4.33, '"': 5.05, "#": 9, "$": 6.99, "%": 11.84, "&": 7.99, "'": 2.95,
  "(": 5, ")": 5, "*": 6.99, "+": 9, ",": 4, "-": 5, ".": 4, "/": 5,
  "0": 6.99, "1": 6.99, "2": 6.99, "3": 6.99, "4": 6.99, "5": 6.99, "6": 6.99, "7": 6.99,
  "8": 6.99, "9": 6.99, ":": 5, ";": 5, "<": 9, "=": 9, ">": 9, "?": 6, "@": 11,
  A: 7.52, B: 7.54, C: 7.68, D: 8.48, E: 6.96, F: 6.32, G: 8.53, H: 8.27, I: 4.63, J: 5,
  K: 7.62, L: 6.12, M: 9.27, N: 8.23, O: 8.66, P: 6.63, Q: 8.66, R: 7.65, S: 7.52, T: 6.78,
  U: 8.05, V: 7.52, W: 10.88, X: 7.54, Y: 6.77, Z: 7.54, "[": 5, "\\": 5, "]": 5, "^": 9,
  _: 6.99, "`": 6.99,
  a: 6.61, b: 6.85, c: 5.73, d: 6.85, e: 6.55, f: 3.87, g: 6.85, h: 6.96, i: 3.02, j: 3.79,
  k: 6.51, l: 3.02, m: 10.7, n: 6.96, o: 6.68, p: 6.85, q: 6.85, r: 4.69, s: 5.73, t: 4.33,
  u: 6.96, v: 6.51, w: 9, x: 6.51, y: 6.51, z: 5.78, "{": 6.98, "|": 5, "}": 6.98, "~": 9,
});

// Simple Icons 24x24 paths scaled to 14x14 at (5, 3), matching Shields.io logos.
const LOGO_PATHS = Object.freeze({
  github:
    "M12 .297c-6.63 0-12 5.373-12 12 0 5.303 3.438 9.8 8.205 11.385.6.113.82-.258.82-.577 0-.285-.01-1.04-.015-2.04-3.338.724-4.042-1.61-4.042-1.61C4.422 18.07 3.633 17.7 3.633 17.7c-1.087-.744.084-.729.084-.729 1.205.084 1.838 1.236 1.838 1.236 1.07 1.835 2.809 1.305 3.495.998.108-.776.417-1.305.76-1.605-2.665-.3-5.466-1.332-5.466-5.93 0-1.31.465-2.38 1.235-3.22-.135-.303-.54-1.523.105-3.176 0 0 1.005-.322 3.3 1.23.96-.267 1.98-.399 3-.405 1.02.006 2.04.138 3 .405 2.28-1.552 3.285-1.23 3.285-1.23.645 1.653.24 2.873.12 3.176.765.84 1.23 1.91 1.23 3.22 0 4.61-2.805 5.625-5.475 5.92.42.36.81 1.096.81 2.22 0 1.606-.015 2.896-.015 3.286 0 .315.21.69.825.57C20.565 22.092 24 17.592 24 12.297c0-6.627-5.373-12-12-12",
  githubactions:
    "M10.984 13.836a.5.5 0 0 1-.353-.146l-.745-.743a.5.5 0 1 1 .706-.708l.392.391 1.181-1.18a.5.5 0 0 1 .708.707l-1.535 1.533a.504.504 0 0 1-.354.146zm9.353-.147l1.534-1.532a.5.5 0 0 0-.707-.707l-1.181 1.18-.392-.391a.5.5 0 1 0-.706.708l.746.743a.497.497 0 0 0 .706-.001zM4.527 7.452l2.557-1.585A1 1 0 0 0 7.09 4.17L4.533 2.56A1 1 0 0 0 3 3.406v3.196a1.001 1.001 0 0 0 1.527.85zm2.03-2.436L4 6.602V3.406l2.557 1.61zM24 12.5c0 1.93-1.57 3.5-3.5 3.5a3.503 3.503 0 0 1-3.46-3h-2.08a3.503 3.503 0 0 1-3.46 3 3.502 3.502 0 0 1-3.46-3h-.558c-.972 0-1.85-.399-2.482-1.042V17c0 1.654 1.346 3 3 3h.04c.244-1.693 1.7-3 3.46-3 1.93 0 3.5 1.57 3.5 3.5S13.43 24 11.5 24a3.502 3.502 0 0 1-3.46-3H8c-2.206 0-4-1.794-4-4V9.899A5.008 5.008 0 0 1 0 5c0-2.757 2.243-5 5-5s5 2.243 5 5a5.005 5.005 0 0 1-4.952 4.998A2.482 2.482 0 0 0 7.482 12h.558c.244-1.693 1.7-3 3.46-3a3.502 3.502 0 0 1 3.46 3h2.08a3.503 3.503 0 0 1 3.46-3c1.93 0 3.5 1.57 3.5 3.5zm-15 8c0 1.378 1.122 2.5 2.5 2.5s2.5-1.122 2.5-2.5-1.122-2.5-2.5-2.5S9 19.122 9 20.5zM5 9c2.206 0 4-1.794 4-4S7.206 1 5 1 1 2.794 1 5s1.794 4 4 4zm9 3.5c0-1.378-1.122-2.5-2.5-2.5S9 11.122 9 12.5s1.122 2.5 2.5 2.5 2.5-1.122 2.5-2.5zm9 0c0-1.378-1.122-2.5-2.5-2.5S18 11.122 18 12.5s1.122 2.5 2.5 2.5 2.5-1.122 2.5-2.5zm-13 8a.5.5 0 1 0 1 0 .5.5 0 0 0-1 0zm2 0a.5.5 0 1 0 1 0 .5.5 0 0 0-1 0zm12 0c0 1.93-1.57 3.5-3.5 3.5a3.503 3.503 0 0 1-3.46-3.002c-.007.001-.013.005-.021.005l-.506.017h-.017a.5.5 0 0 1-.016-.999l.506-.017c.018-.002.035.006.052.007A3.503 3.503 0 0 1 20.5 17c1.93 0 3.5 1.57 3.5 3.5zm-1 0c0-1.378-1.122-2.5-2.5-2.5S18 19.122 18 20.5s1.122 2.5 2.5 2.5 2.5-1.122 2.5-2.5z",
});

const METRIC_PREFIX = ["k", "M", "G", "T", "P", "E", "Z", "Y"];
const METRIC_POWER = METRIC_PREFIX.map((_, i) => 1000 ** (i + 1));

export function escapeXml(text) {
  return String(text)
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#39;");
}

function roundUpToOdd(val) {
  return val % 2 === 0 ? val + 1 : val;
}

export function measureTextWidth(text) {
  let width = 0;
  for (const ch of String(text)) {
    width += VERDANA_11PX_WIDTHS[ch] ?? 7;
  }
  return roundUpToOdd(width | 0);
}

// Matches Shields.io services/text-formatters.js#metric.
export function formatDownloads(total) {
  if (!Number.isFinite(total) || total < 0) {
    throw new Error(`Invalid download count: ${total}`);
  }
  const n = Math.floor(total);
  for (let i = METRIC_PREFIX.length - 1; i >= 0; i--) {
    const limit = METRIC_POWER[i];
    if (n >= limit) {
      const scaled = n / limit;
      if (scaled < 10) {
        const oneDecimal = scaled.toFixed(1);
        if (!oneDecimal.endsWith("0")) return `${oneDecimal}${METRIC_PREFIX[i]}`;
      }
      const rounded = Math.round(scaled);
      if (rounded < 1000) return `${rounded}${METRIC_PREFIX[i]}`;
      return `1${METRIC_PREFIX[i + 1]}`;
    }
  }
  return String(n);
}

export function parseGoVersion(goModText) {
  const match = /^go\s+(\d+\.\d+(?:\.\d+)?)\s*$/m.exec(String(goModText || ""));
  if (!match) throw new Error("Could not find go version directive in go.mod");
  return match[1];
}

export function normalizeCiStatus(raw) {
  const value = String(raw || "").trim().toLowerCase();
  if (value === "passing" || value === "success") return "passing";
  if (value === "failing" || value === "failure" || value === "timed_out" || value === "action_required") {
    return "failing";
  }
  if (value === "unknown" || value === "cancelled" || value === "skipped" || value === "neutral" || value === "") {
    return "unknown";
  }
  throw new Error(`Unsupported CI status: ${raw}`);
}

function renderLogo(logo) {
  const path = LOGO_PATHS[logo];
  if (!path) return "";
  return `<g transform="translate(${HORIZ_PADDING},3) scale(0.583333)" fill="#fff"><path d="${path}"/></g>`;
}

function renderTextSegment(text, x, textLength) {
  const escaped = escapeXml(text);
  return (
    `<g transform="scale(.1)">` +
    `<g aria-hidden="true" fill="#010101">` +
    `<text x="${x}" y="150" fill-opacity=".8" filter="url(#blur)" textLength="${textLength}">${escaped}</text>` +
    `<text x="${x}" y="150" fill-opacity=".3" textLength="${textLength}">${escaped}</text>` +
    `</g>` +
    `<text x="${x}" y="140" textLength="${textLength}">${escaped}</text>` +
    `</g>`
  );
}

export function renderBadge({ label, value, color, logo = "", ariaLabel = "" }) {
  if (typeof label !== "string" || !label.trim()) throw new Error("Badge label is required");
  if (typeof value !== "string" || !value.trim()) throw new Error("Badge value is required");
  if (typeof color !== "string" || !/^#(?:[0-9A-Fa-f]{3}|[0-9A-Fa-f]{6})$/.test(color)) {
    throw new Error(`Invalid badge color: ${color}`);
  }
  const hasLogo = Object.hasOwn(LOGO_PATHS, logo);
  const totalLogoWidth = hasLogo ? TOTAL_LOGO_WIDTH : 0;
  const labelTextWidth = measureTextWidth(label);
  const valueTextWidth = measureTextWidth(value);
  const leftWidth = labelTextWidth + 2 * HORIZ_PADDING + totalLogoWidth;
  const rightWidth = valueTextWidth + 2 * HORIZ_PADDING;
  const width = leftWidth + rightWidth;

  // Exact Shields.io badge-renderers.js coordinates in scale(.1) space.
  const labelMargin = totalLogoWidth + 1;
  const messageMargin = leftWidth - 1;
  const labelX = 10 * (labelMargin + 0.5 * labelTextWidth + HORIZ_PADDING);
  const valueX = 10 * (messageMargin + 0.5 * valueTextWidth + HORIZ_PADDING);
  const labelTextLength = 10 * labelTextWidth;
  const valueTextLength = 10 * valueTextWidth;
  const titleText = ariaLabel || `${label}: ${value}`;

  return [
    `<svg xmlns="http://www.w3.org/2000/svg" width="${width}" height="${HEIGHT}" role="img" aria-label="${escapeXml(titleText)}">`,
    `<title>${escapeXml(titleText)}</title>`,
    `<filter id="blur"><feGaussianBlur stdDeviation="16"/></filter>`,
    `<linearGradient id="s" x2="0" y2="100%"><stop offset="0" stop-color="#bbb" stop-opacity=".1"/><stop offset="1" stop-opacity=".1"/></linearGradient>`,
    `<clipPath id="r"><rect width="${width}" height="${HEIGHT}" rx="3"/></clipPath>`,
    `<g clip-path="url(#r)"><rect width="${leftWidth}" height="${HEIGHT}" fill="${LABEL_BG}"/><rect x="${leftWidth}" width="${rightWidth}" height="${HEIGHT}" fill="${color.toLowerCase()}"/><rect width="${width}" height="${HEIGHT}" fill="url(#s)"/></g>`,
    hasLogo ? renderLogo(logo) : "",
    `<g fill="#fff" text-anchor="middle" font-family="${FONT_FAMILY}" text-rendering="geometricPrecision" font-size="110">`,
    renderTextSegment(label, labelX, labelTextLength),
    renderTextSegment(value, valueX, valueTextLength),
    `</g></svg>\n`,
  ].join("");
}

export function renderDynamicBadge(name, rawValue) {
  switch (name) {
    case "release": {
      const value = String(rawValue || "").trim();
      if (!/^v\d+\.\d+\.\d+$/.test(value)) throw new Error(`Invalid stable release tag: ${rawValue}`);
      return renderBadge({
        label: "Release",
        value,
        color: "#d63863",
        logo: "github",
        ariaLabel: `Release: ${value}`,
      });
    }
    case "downloads": {
      const value = typeof rawValue === "number" ? formatDownloads(rawValue) : String(rawValue || "").trim();
      if (!value) throw new Error("Downloads value is required");
      return renderBadge({
        label: "Downloads",
        value,
        color: "#b46a05",
        ariaLabel: `Downloads: ${value}`,
      });
    }
    case "go": {
      const value = String(rawValue || "").trim();
      if (!/^\d+\.\d+(?:\.\d+)?$/.test(value)) throw new Error(`Invalid Go version: ${rawValue}`);
      return renderBadge({
        label: "Go",
        value,
        color: "#087cb8",
        ariaLabel: `Go: ${value}`,
      });
    }
    case "ci": {
      const status = normalizeCiStatus(rawValue);
      const color = status === "passing" ? "#4b0" : status === "failing" ? "#dd4343" : "#939393";
      return renderBadge({
        label: "CI",
        value: status,
        color,
        logo: "githubactions",
        ariaLabel: `CI: ${status}`,
      });
    }
    default:
      throw new Error(`Unknown dynamic badge: ${name}`);
  }
}

export function renderStaticBadges() {
  const rendered = new Map();
  for (const [name, spec] of Object.entries(STATIC_BADGE_SPECS)) {
    rendered.set(name, {
      file: spec.file,
      svg: renderBadge(spec),
    });
  }
  return rendered;
}

export function writeStaticBadges(repoRoot) {
  const written = [];
  for (const { file, svg } of renderStaticBadges().values()) {
    const outPath = join(repoRoot, file);
    writeFileSync(outPath, svg, "utf8");
    written.push(file);
  }
  return written;
}

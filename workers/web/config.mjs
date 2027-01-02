import { readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { validTurnstileSiteKey } from "./runtime-config.mjs";
import {
  DEFAULT_ALLOWED_HOSTS,
  DEFAULT_ALLOWED_ORIGINS,
  parseHostRule,
  validateAllowedHostsList,
} from "./wisp.mjs";

const here = dirname(fileURLToPath(import.meta.url));
export { DEFAULT_ALLOWED_HOSTS, DEFAULT_ALLOWED_ORIGINS };
export const ALL_CHANNELS = Object.freeze(["stable", "rc", "main"]);
export const BUILTIN_THEMES = Object.freeze(["default", "apple-music", "album-glass", "oled", "warm-vinyl"]);
export const ATMOS_MODES = Object.freeze(["ec3", "headphones", "speakers"]);
export const DEFAULT_UPDATE_CHECK_INTERVALS = Object.freeze({ stable: 7200, rc: 1800, main: 900 });

// Keys that are host-bound, secret, or process-local and must never enter
// public static seedConfig payloads served to browsers.
const BLOCKED_SEED_SECTIONS = new Set(["server", "database", "wrapper", "simulate", "logging", "tools"]);
const BLOCKED_SEED_KEYS = new Set([
  "catalog.proxy",
  "download.downloads_dir",
  "download.temp_dir",
  "download.media_cdn_ip",
  "download.artist_separator",
]);
const ALLOWED_SEED_SECTIONS = new Set(["catalog", "download", "library_sync", "apple_library"]);

function fail(message) {
  throw new Error(message);
}

export function validateHostRule(raw) {
  if (typeof raw !== "string") fail(`Invalid Wisp host rule: ${String(raw)}`);
  const trimmed = raw.trim().toLowerCase();
  if (trimmed === "*" || trimmed === "*.") {
    fail(`Wildcard Wisp host rule must specify a parent domain: ${raw}`);
  }
  const rule = parseHostRule(raw);
  if (!rule) {
    if (trimmed.startsWith("*.")) {
      fail(`Invalid Wisp wildcard host rule: ${raw}`);
    }
    fail(`Invalid Wisp host rule: ${raw}`);
  }
  return rule;
}

export function validateOriginRule(raw) {
  if (typeof raw !== "string") fail(`Invalid Wisp origin rule: ${String(raw)}`);
  const rule = raw.trim();
  if (!rule) fail("Empty Wisp origin rule");
  if (rule === "same-origin" || rule === "*") return rule;
  let parsed;
  try {
    parsed = new URL(rule);
  } catch {
    fail(`Invalid Wisp origin URL: ${raw}`);
  }
  if ((parsed.protocol !== "https:" && parsed.protocol !== "http:") || parsed.pathname !== "/" || parsed.search || parsed.hash) {
    fail(`Wisp origin must be scheme://host[:port]: ${raw}`);
  }
  return parsed.origin;
}

export function validateSeedConfig(seed) {
  if (seed === null || seed === undefined) return null;
  if (typeof seed !== "object" || Array.isArray(seed)) {
    fail("seedConfig must be an object or null");
  }
  if (seed.schema !== 1 || !seed.config || typeof seed.config !== "object" || Array.isArray(seed.config)) {
    fail('seedConfig must follow portable export envelope: { "schema": 1, "config": { ... } }');
  }
  const rejected = [];
  const cleaned = {};
  for (const [section, body] of Object.entries(seed.config)) {
    if (BLOCKED_SEED_SECTIONS.has(section) || !ALLOWED_SEED_SECTIONS.has(section)) {
      rejected.push(section);
      continue;
    }
    if (!body || typeof body !== "object" || Array.isArray(body)) {
      fail(`seedConfig.config.${section} must be an object`);
    }
    const sectionOut = {};
    for (const [leaf, val] of Object.entries(body)) {
      const dotted = `${section}.${leaf}`;
      if (BLOCKED_SEED_KEYS.has(dotted)) {
        rejected.push(dotted);
        continue;
      }
      sectionOut[leaf] = val;
    }
    if (Object.keys(sectionOut).length > 0) {
      cleaned[section] = sectionOut;
    }
  }
  if (rejected.length > 0) {
    fail(`seedConfig contains disallowed non-portable or secret keys: ${rejected.join(", ")}`);
  }
  return { schema: 1, config: cleaned };
}

export function validateInstanceConfig(raw) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
    fail("Instance config must be a JSON object");
  }
  if (raw.schema !== 1) fail(`Unsupported instance config schema: ${raw.schema}`);
  const mode = raw.mode === "demo" ? "demo" : (raw.mode === "self-hosted" ? "self-hosted" : fail(`Invalid mode: ${raw.mode}`));
  const title = typeof raw.title === "string" && raw.title.trim() ? raw.title.trim() : (mode === "demo" ? "AMDL Demo" : "AMDL");
  const onboarding = raw.onboarding === "privacy" ? "privacy" : (raw.onboarding === "none" ? "none" : fail(`Invalid onboarding mode: ${raw.onboarding}`));
  const bucket = typeof raw.bucket === "string" ? raw.bucket.trim() : "";
  let upstreamOrigin = typeof raw.upstreamOrigin === "string" ? raw.upstreamOrigin.trim().replace(/\/+$/, "") : "";
  if (upstreamOrigin) {
    let parsed;
    try {
      parsed = new URL(upstreamOrigin);
    } catch {
      fail(`Invalid upstreamOrigin URL: ${upstreamOrigin}`);
    }
    if ((parsed.protocol !== "https:" && parsed.protocol !== "http:") || parsed.pathname !== "/" || parsed.search || parsed.hash || parsed.username || parsed.password) {
      fail(`upstreamOrigin must be an http(s) origin without path, query, hash, or credentials: ${upstreamOrigin}`);
    }
    upstreamOrigin = parsed.origin;
  }
  if (!bucket && !upstreamOrigin) {
    fail("Instance config requires bucket or upstreamOrigin");
  }
  const zone = typeof raw.zone === "string" ? raw.zone.trim() : "";
  let origin = typeof raw.origin === "string" ? raw.origin.trim().replace(/\/+$/, "") : "";
  if (origin) {
    let parsed;
    try {
      parsed = new URL(origin);
    } catch {
      fail(`Invalid origin URL: ${origin}`);
    }
    if (parsed.protocol !== "https:" && parsed.protocol !== "http:") {
      fail(`Origin must use http or https: ${origin}`);
    }
    origin = parsed.origin;
  }
  if (Boolean(origin) !== Boolean(zone)) {
    fail("Instance config must set both origin and zone together for edge cache purge");
  }
  let repoUrl = typeof raw.repoUrl === "string" ? raw.repoUrl.trim() : "";
  if (repoUrl) {
    let parsed;
    try {
      parsed = new URL(repoUrl);
    } catch {
      fail(`Invalid repoUrl: ${repoUrl}`);
    }
    if (parsed.protocol !== "https:" && parsed.protocol !== "http:") {
      fail(`repoUrl must use http or https: ${repoUrl}`);
    }
  }
  const rawChannels = Array.isArray(raw.channels) && raw.channels.length ? raw.channels : ["stable"];
  const channels = [];
  for (const ch of rawChannels) {
    if (!ALL_CHANNELS.includes(ch)) fail(`Unknown channel: ${ch}`);
    if (!channels.includes(ch)) channels.push(ch);
  }

  const wispRaw = raw.wisp && typeof raw.wisp === "object" ? raw.wisp : {};
  const wispEnabled = wispRaw.enabled !== false;
  const wispUrlRaw = typeof wispRaw.url === "string" ? wispRaw.url.trim() : (wispEnabled ? "same-origin" : "disabled");
  let wispUrl = wispUrlRaw || (wispEnabled ? "same-origin" : "disabled");
  if (!wispEnabled && wispUrl === "same-origin") {
    fail('wisp.url cannot be "same-origin" when wisp.enabled is false');
  }
  if (wispUrl !== "same-origin" && wispUrl !== "disabled") {
    let parsed;
    try {
      parsed = new URL(wispUrl);
    } catch {
      fail(`Invalid wisp.url: ${wispUrl}`);
    }
    if (parsed.protocol !== "wss:" && parsed.protocol !== "ws:") {
      fail(`wisp.url must use wss://, ws://, "same-origin", or "disabled": ${wispUrl}`);
    }
    wispUrl = parsed.href;
  }
  const allowedHosts = Array.isArray(wispRaw.allowedHosts)
    ? validateAllowedHostsList(wispRaw.allowedHosts)
    : [...DEFAULT_ALLOWED_HOSTS];
  const allowedOrigins = (Array.isArray(wispRaw.allowedOrigins) ? wispRaw.allowedOrigins : DEFAULT_ALLOWED_ORIGINS).map(validateOriginRule);
  let wrapperRateLimit = null;
  if (raw.wrapperRateLimit !== undefined && raw.wrapperRateLimit !== null) {
    if (!Number.isInteger(raw.wrapperRateLimit) || raw.wrapperRateLimit < 0 || raw.wrapperRateLimit > 1000) {
      fail(`wrapperRateLimit must be an integer between 0 and 1000: ${raw.wrapperRateLimit}`);
    }
    wrapperRateLimit = raw.wrapperRateLimit;
  }
  let wrapperUrl = typeof raw.wrapperUrl === "string" ? raw.wrapperUrl.trim().replace(/\/+$/, "") : "";
  if (wrapperUrl) {
    let parsed;
    try {
      parsed = new URL(wrapperUrl);
    } catch {
      fail(`Invalid wrapperUrl: ${wrapperUrl}`);
    }
    if ((parsed.protocol !== "https:" && parsed.protocol !== "http:") || parsed.username || parsed.password || parsed.search || parsed.hash) {
      fail(`wrapperUrl must be a credential-free http(s) URL without query or hash: ${wrapperUrl}`);
    }
    wrapperUrl = parsed.href.replace(/\/+$/, "");
  }
  const { turnstileSiteKey = "" } = raw;
  if (!validTurnstileSiteKey(turnstileSiteKey)) {
    fail("turnstileSiteKey must be empty or contain 8–128 letters, digits, underscores or hyphens");
  }
  const defaultTheme = typeof raw.defaultTheme === "string" ? raw.defaultTheme.trim() : "";
  if (defaultTheme && !BUILTIN_THEMES.includes(defaultTheme)) {
    fail(`Unknown defaultTheme: ${defaultTheme}`);
  }
  const defaultAtmos = typeof raw.defaultAtmos === "string" ? raw.defaultAtmos.trim().toLowerCase() : "";
  if (defaultAtmos && !ATMOS_MODES.includes(defaultAtmos)) {
    fail(`Unknown defaultAtmos: ${defaultAtmos}`);
  }
  const updateCheckIntervals = { ...DEFAULT_UPDATE_CHECK_INTERVALS };
  if (raw.updateCheckIntervals !== undefined && raw.updateCheckIntervals !== null) {
    if (typeof raw.updateCheckIntervals !== "object" || Array.isArray(raw.updateCheckIntervals)) {
      fail("updateCheckIntervals must be an object mapping channel to seconds");
    }
    for (const [ch, sec] of Object.entries(raw.updateCheckIntervals)) {
      if (!ALL_CHANNELS.includes(ch)) fail(`Unknown updateCheckIntervals channel: ${ch}`);
      if (!Number.isInteger(sec) || sec < 60) {
        fail(`updateCheckIntervals.${ch} must be an integer >= 60 seconds: ${sec}`);
      }
      updateCheckIntervals[ch] = sec;
    }
  }
  const seedConfig = validateSeedConfig(raw.seedConfig ?? null);

  return {
    schema: 1,
    mode,
    title,
    origin,
    zone,
    bucket,
    upstreamOrigin,
    repoUrl,
    onboarding,
    channels,
    wrapperUrl,
    turnstileSiteKey,
    wrapperRateLimit,
    defaultTheme,
    defaultAtmos,
    updateCheckIntervals,
    wisp: {
      enabled: wispEnabled,
      url: wispUrl,
      allowedHosts,
      allowedOrigins,
    },
    seedConfig,
  };
}

export function loadInstanceConfig({ profile = "", configPath = "" } = {}) {
  const chosenPath = configPath || process.env.AMDL_WEB_CONFIG || "";
  let file;
  if (chosenPath) {
    file = resolve(chosenPath);
  } else {
    const name = profile || process.env.AMDL_WEB_PROFILE || "self-hosted";
    if (!/^[a-z0-9-]+$/.test(name)) fail(`Invalid profile name: ${name}`);
    file = join(here, "profiles", `${name}.json`);
  }
  const parsed = JSON.parse(readFileSync(file, "utf8"));
  if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
    // Allow environment overrides for CI/maintenance without mutating profile JSON.
    if (process.env.AMDL_WEB_BUCKET !== undefined) parsed.bucket = process.env.AMDL_WEB_BUCKET.trim();
    if (process.env.AMDL_WEB_UPSTREAM_ORIGIN !== undefined) parsed.upstreamOrigin = process.env.AMDL_WEB_UPSTREAM_ORIGIN.trim();
    if (process.env.AMDL_WEB_ZONE !== undefined) parsed.zone = process.env.AMDL_WEB_ZONE.trim();
    if (process.env.AMDL_WEB_ORIGIN !== undefined) parsed.origin = process.env.AMDL_WEB_ORIGIN.trim();
    if (process.env.AMDL_TURNSTILE_SITE_KEY !== undefined) parsed.turnstileSiteKey = process.env.AMDL_TURNSTILE_SITE_KEY;
  }
  return validateInstanceConfig(parsed);
}

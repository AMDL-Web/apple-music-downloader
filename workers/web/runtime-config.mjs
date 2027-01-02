// Pure Web-API runtime override helper for Cloudflare Workers (no Node built-ins).
// Lets one-click self-hosters adjust channels, branding, theme, upstream mirror,
// remote wrapper URL, or Wisp settings directly via Cloudflare Dashboard Variables
// without editing files or running CLI commands.

import selfHostedProfile from "./profiles/self-hosted.json" with { type: "json" };
import { DEFAULT_ALLOWED_HOSTS, validateAllowedHostsList } from "./wisp.mjs";

const VALID_CHANNELS = new Set(["stable", "rc", "main"]);
const VALID_THEMES = new Set(["default", "apple-music", "album-glass", "oled", "warm-vinyl"]);
const VALID_ATMOS = new Set(["", "ec3", "headphones", "speakers"]);

export function validTurnstileSiteKey(key) {
  return typeof key === "string" && (key === "" || /^[0-9A-Za-z_-]{8,128}$/.test(key));
}

function parseOrigin(raw) {
  const value = String(raw || "").trim().replace(/\/+$/, "");
  if (!value) return "";
  try {
    const parsed = new URL(value);
    if ((parsed.protocol !== "https:" && parsed.protocol !== "http:") || parsed.pathname !== "/" || parsed.search || parsed.hash || parsed.username || parsed.password) {
      return null;
    }
    return parsed.origin;
  } catch {
    return null;
  }
}

function parseCredentialFreeHTTPURL(raw) {
  const value = String(raw || "").trim().replace(/\/+$/, "");
  if (!value) return "";
  try {
    const parsed = new URL(value);
    if ((parsed.protocol !== "https:" && parsed.protocol !== "http:") || parsed.username || parsed.password || parsed.search || parsed.hash) {
      return null;
    }
    return parsed.href.replace(/\/+$/, "");
  } catch {
    return null;
  }
}

function parseWispURL(raw) {
  const value = String(raw || "").trim();
  if (!value || value === "same-origin" || value === "disabled") return value;
  try {
    const parsed = new URL(value);
    if (parsed.protocol !== "wss:" && parsed.protocol !== "ws:") return null;
    return parsed.href;
  } catch {
    return null;
  }
}

function parseHostList(raw) {
  return validateAllowedHostsList(raw);
}

function fnv1aHex(text) {
  let h = 0x811c9dc5;
  for (let i = 0; i < text.length; i++) {
    h ^= text.charCodeAt(i);
    h = Math.imul(h, 0x01000193) >>> 0;
  }
  return h.toString(16).padStart(8, "0");
}

export function applyRuntimeEnvOverrides(baseInstance, env = {}) {
  const base = baseInstance && typeof baseInstance === "object" ? baseInstance : selfHostedProfile;
  const baseAllowedHosts = Array.isArray(base.wisp?.allowedHosts)
    ? validateAllowedHostsList(base.wisp.allowedHosts)
    : [...DEFAULT_ALLOWED_HOSTS];
  const wisp = {
    enabled: base.wisp?.enabled !== false,
    url: base.wisp?.url || (base.wisp?.enabled === false ? "disabled" : "same-origin"),
    allowedHosts: baseAllowedHosts,
    allowedOrigins: Array.isArray(base.wisp?.allowedOrigins) ? [...base.wisp.allowedOrigins] : ["same-origin"],
  };
  const next = { ...base, wisp, turnstileSiteKey: validTurnstileSiteKey(base.turnstileSiteKey) ? base.turnstileSiteKey : "" };
  const changed = [];

  if (typeof env.AMDL_TITLE === "string" && env.AMDL_TITLE.trim()) {
    next.title = env.AMDL_TITLE.trim();
    changed.push(["title", next.title]);
  }
  if (typeof env.AMDL_CHANNELS === "string" && env.AMDL_CHANNELS.trim()) {
    const parsed = [];
    for (const part of env.AMDL_CHANNELS.split(",")) {
      const ch = part.trim().toLowerCase();
      if (VALID_CHANNELS.has(ch) && !parsed.includes(ch)) parsed.push(ch);
    }
    if (parsed.length) {
      next.channels = parsed;
      changed.push(["channels", parsed.join(",")]);
    }
  }
  if (typeof env.AMDL_DEFAULT_THEME === "string" && env.AMDL_DEFAULT_THEME.trim()) {
    const theme = env.AMDL_DEFAULT_THEME.trim();
    if (VALID_THEMES.has(theme)) {
      next.defaultTheme = theme;
      changed.push(["theme", theme]);
    }
  }
  if (typeof env.AMDL_DEFAULT_ATMOS === "string") {
    let atmos = env.AMDL_DEFAULT_ATMOS.trim().toLowerCase();
    if (atmos === "off") atmos = "";
    if (VALID_ATMOS.has(atmos)) {
      next.defaultAtmos = atmos;
      changed.push(["atmos", atmos]);
    }
  }
  if (typeof env.AMDL_ONBOARDING === "string" && env.AMDL_ONBOARDING.trim()) {
    const ob = env.AMDL_ONBOARDING.trim();
    if (ob === "none" || ob === "privacy") {
      next.onboarding = ob;
      changed.push(["onboarding", ob]);
    }
  }
  if (typeof env.AMDL_REPO_URL === "string") {
    const raw = env.AMDL_REPO_URL.trim();
    if (raw === "") {
      next.repoUrl = "";
      changed.push(["repoUrl", ""]);
    } else {
      const parsed = parseCredentialFreeHTTPURL(raw);
      if (parsed !== null) {
        next.repoUrl = parsed;
        changed.push(["repoUrl", parsed]);
      }
    }
  }
  if (typeof env.AMDL_WRAPPER_URL === "string") {
    const parsed = parseCredentialFreeHTTPURL(env.AMDL_WRAPPER_URL);
    if (parsed !== null) {
      next.wrapperUrl = parsed;
      changed.push(["wrapperUrl", parsed]);
    }
  }
  const siteKey = env.AMDL_TURNSTILE_SITE_KEY;
  if (validTurnstileSiteKey(siteKey) && siteKey !== next.turnstileSiteKey) {
    next.turnstileSiteKey = siteKey;
    changed.push(["turnstileSiteKey", siteKey]);
  }
  if (typeof env.AMDL_WRAPPER_RATE_LIMIT === "string") {
    const raw = env.AMDL_WRAPPER_RATE_LIMIT.trim();
    if (raw === "") {
      next.wrapperRateLimit = null;
      changed.push(["wrapperRateLimit", ""]);
    } else if (/^\d+$/.test(raw)) {
      const n = Number(raw);
      if (Number.isInteger(n) && n >= 0 && n <= 1000) {
        next.wrapperRateLimit = n;
        changed.push(["wrapperRateLimit", String(n)]);
      }
    }
  }
  if (typeof env.AMDL_UPSTREAM_ORIGIN === "string") {
    const parsed = parseOrigin(env.AMDL_UPSTREAM_ORIGIN);
    if (parsed !== null) {
      next.upstreamOrigin = parsed;
      changed.push(["upstreamOrigin", parsed]);
    }
  }
  if (typeof env.WISP_ENABLED === "string" && env.WISP_ENABLED.trim()) {
    const enabled = env.WISP_ENABLED.trim().toLowerCase() !== "false";
    if (enabled !== next.wisp.enabled) {
      next.wisp.enabled = enabled;
      if (!enabled && next.wisp.url === "same-origin") {
        next.wisp.url = "disabled";
      } else if (enabled && next.wisp.url === "disabled") {
        next.wisp.url = "same-origin";
      }
      changed.push(["wispEnabled", String(enabled)]);
    }
  }
  if (typeof env.WISP_URL === "string" && env.WISP_URL.trim()) {
    const parsed = parseWispURL(env.WISP_URL);
    if (parsed && !(parsed === "same-origin" && !next.wisp.enabled)) {
      next.wisp.url = parsed;
      changed.push(["wispUrl", parsed]);
    }
  }
  if (
    env.WISP_ALLOWED_HOSTS !== undefined &&
    env.WISP_ALLOWED_HOSTS !== null &&
    !(typeof env.WISP_ALLOWED_HOSTS === "string" && !env.WISP_ALLOWED_HOSTS.trim())
  ) {
    const hosts = parseHostList(env.WISP_ALLOWED_HOSTS);
    next.wisp.allowedHosts = hosts;
    changed.push(["wispHosts", hosts.join(",")]);
  }

  return {
    instance: next,
    overrideRev: changed.length ? fnv1aHex(JSON.stringify(changed)) : "",
  };
}

import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { bindings, defineConfig, triggers } from "cf/config";
import { loadInstanceConfig } from "./config.mjs";
import * as entrypoint from "./worker.mjs" with { type: "cf-worker" };

const here = dirname(fileURLToPath(import.meta.url));

// Load the same instance profile/config used by publish.mjs so Worker bindings
// (R2 bucket, custom domain, Wisp enabled/allowlists, SSR template config, and
// page edge cache TTL) stay in lockstep.
const cfg = loadInstanceConfig();
const name = process.env.AMDL_WEB_WORKER || (cfg.mode === "demo" ? "amdl-demo" : "amdl-web");
const domain = process.env.AMDL_WEB_DOMAIN || (cfg.origin ? new URL(cfg.origin).host : "");
// Only the official deployment owns a path on the main website.
const official = cfg.mode === "demo" && name === "amdl-demo" && domain === "demo.amdl.dev" && cfg.zone === "amdl.dev";
const wispEnabled = process.env.WISP_ENABLED ?? String(cfg.wisp.enabled);
const wispAllowedHosts = process.env.WISP_ALLOWED_HOSTS ?? cfg.wisp.allowedHosts.join(",");
const wispAllowedOrigins = process.env.WISP_ALLOWED_ORIGINS ?? cfg.wisp.allowedOrigins.join(",");
// Use 1-year edge caching for Worker-rendered pages only when active Cloudflare
// Cache Purge is configured (both origin and zone set); otherwise bound to 60s
// so subsequent WASM publishes propagate cleanly without manual purge.
const pageCacheTTL = process.env.PAGE_CACHE_TTL ?? (cfg.origin && cfg.zone ? "31536000" : "60");
const analyticsDataset =
  process.env.AMDL_WEB_ANALYTICS_DATASET !== undefined
    ? process.env.AMDL_WEB_ANALYTICS_DATASET.trim()
    : cfg.mode === "demo"
      ? "amdl_demo_telemetry"
      : "";

const runtimeConfig = {
  schema: cfg.schema,
  mode: cfg.mode,
  title: cfg.title,
  origin: cfg.origin,
  upstreamOrigin: cfg.upstreamOrigin,
  repoUrl: cfg.repoUrl,
  onboarding: cfg.onboarding,
  channels: cfg.channels,
  wrapperUrl: cfg.wrapperUrl,
  turnstileSiteKey: cfg.turnstileSiteKey,
  wrapperRateLimit: cfg.wrapperRateLimit,
  defaultTheme: cfg.defaultTheme,
  defaultAtmos: cfg.defaultAtmos,
  updateCheckIntervals: cfg.updateCheckIntervals,
  wisp: cfg.wisp,
  seedConfig: cfg.seedConfig,
};
const instanceConfigJSON = JSON.stringify(runtimeConfig);

// Deterministic template + config revision so Workers Builds redeploys
// immediately invalidate cached edge HTML without needing a separate purge API call.
const templateRev = createHash("sha256")
  .update(readFileSync(join(here, "page.mjs")))
  .update(readFileSync(join(here, "public", "strings.js")))
  .update(readFileSync(join(here, "public", "versions.js")))
  .update(instanceConfigJSON)
  .digest("hex")
  .slice(0, 12);

export default defineConfig({
  worker: {
    name,
    entrypoint,
    compatibilityDate: "2026-11-04",
    ...(domain ? { domains: [domain], workersDev: false, previewUrls: false } : {}),
    ...(official
      ? {
          triggers: [
            triggers.fetch({ pattern: "amdl.dev/dl/*", zone: cfg.zone }),
            triggers.fetch({ pattern: "amdl.dev/updates/desktop/*", zone: cfg.zone }),
            triggers.fetch({ pattern: "amdl.dev/badge/*", zone: cfg.zone }),
          ],
        }
      : {}),
    observability: {
      enabled: true,
      headSamplingRate: 1,
      logs: {
        enabled: true,
        headSamplingRate: 1,
        invocationLogs: true,
        persist: true,
      },
    },
    env: {
      ...(cfg.bucket ? { BUILDS: bindings.r2({ name: cfg.bucket }) } : {}),
      ...(analyticsDataset ? { DEMO_AE: bindings.analyticsEngineDataset({ name: analyticsDataset }) } : {}),
      WISP_ENABLED: bindings.text(wispEnabled),
      WISP_ALLOWED_HOSTS: bindings.text(wispAllowedHosts),
      WISP_ALLOWED_ORIGINS: bindings.text(wispAllowedOrigins),
      PAGE_CACHE_TTL: bindings.text(pageCacheTTL),
      INSTANCE_CONFIG: bindings.text(instanceConfigJSON),
      TEMPLATE_REV: bindings.text(templateRev),
    },
  },
});

import { bindings, defineConfig } from "cf/config";
import { loadInstanceConfig } from "./config.mjs";
import * as entrypoint from "./worker.mjs" with { type: "cf-worker" };

// Load the same instance profile/config used by publish.mjs so Worker bindings
// (R2 bucket, custom domain, Wisp enabled/allowlists, and page edge cache TTL)
// never drift from published static pages.
const cfg = loadInstanceConfig();
const name = process.env.AMDL_WEB_WORKER || (cfg.mode === "demo" ? "amdl-demo" : "amdl-web");
const domain = process.env.AMDL_WEB_DOMAIN || (cfg.origin ? new URL(cfg.origin).host : "");
const wispEnabled = process.env.WISP_ENABLED ?? String(cfg.wisp.enabled);
const wispAllowedHosts = process.env.WISP_ALLOWED_HOSTS ?? cfg.wisp.allowedHosts.join(",");
const wispAllowedOrigins = process.env.WISP_ALLOWED_ORIGINS ?? cfg.wisp.allowedOrigins.join(",");
// Use 1-year edge caching for pre-generated pages only when active Cloudflare
// Cache Purge is configured (both origin and zone set); otherwise bound to 60s
// so subsequent publishes propagate cleanly without manual purge.
const pageCacheTTL = process.env.PAGE_CACHE_TTL ?? (cfg.origin && cfg.zone ? "31536000" : "60");

export default defineConfig({
  worker: {
    name,
    entrypoint,
    compatibilityDate: "2026-11-04",
    ...(domain ? { domains: [domain], workersDev: false, previewUrls: false } : {}),
    env: {
      BUILDS: bindings.r2({ name: cfg.bucket }),
      WISP_ENABLED: bindings.text(wispEnabled),
      WISP_ALLOWED_HOSTS: bindings.text(wispAllowedHosts),
      WISP_ALLOWED_ORIGINS: bindings.text(wispAllowedOrigins),
      PAGE_CACHE_TTL: bindings.text(pageCacheTTL),
    },
  },
});

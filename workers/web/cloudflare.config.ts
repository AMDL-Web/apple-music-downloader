import { bindings, defineConfig } from "cf/config";
import * as entrypoint from "./worker.mjs" with { type: "cf-worker" };

// Default Cloudflare Worker config for AMDL Web self-hosting (1 Worker + 1 R2 bucket,
// zero Durable Objects). Override via environment variables or edit directly for your
// own domain, R2 bucket name, and Wisp destination allowlist.
const name = process.env.AMDL_WEB_WORKER || "amdl-web";
const bucket = process.env.AMDL_WEB_BUCKET || "amdl-web-builds";
const domain = process.env.AMDL_WEB_DOMAIN || "";

export default defineConfig({
  worker: {
    name,
    entrypoint,
    compatibilityDate: "2026-11-04",
    ...(domain ? { domains: [domain], workersDev: false, previewUrls: false } : {}),
    env: {
      BUILDS: bindings.r2({ name: bucket }),
      WISP_ENABLED: process.env.WISP_ENABLED || "true",
      WISP_ALLOWED_HOSTS: process.env.WISP_ALLOWED_HOSTS || "*.apple.com,s.mzstatic.com",
      WISP_ALLOWED_ORIGINS: process.env.WISP_ALLOWED_ORIGINS || "same-origin",
    },
  },
});

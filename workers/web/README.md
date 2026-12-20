# AMDL Web — Cloudflare Edge Self-Hosting Template

Deploy the full standalone AMDL browser client on Cloudflare Workers + R2 (**1 Worker + 1 private R2 bucket**, zero Durable Objects, zero server-side Apple API proxy).

Built-in profiles:
- **`profiles/self-hosted.json`** (default): concise single-step launch, tracks `stable` releases, built-in same-origin `/wisp/` relay.
- **`profiles/demo.json`**: official `demo.amdl.dev` configuration with 4-step non-skippable privacy & relay walkthrough and `stable` / `rc` / `main` channels, also using built-in same-origin `/wisp/`.

## Architecture

- **Worker-side SSR + R2 WASM archive**: The Worker renders the 4-locale landing pages directly from `v1/index.json` in R2 using its deployed instance config, and caches rendered HTML at Cloudflare edge (`caches.default`) alongside immutable WASM bundles (`v1/<id>/*`).
  - **Worker redeploys (Workers Builds)** automatically invalidate edge-cached homepage HTML via an injected `TEMPLATE_REV` digest header — zero extra purge API calls required.
  - **WASM publishes (`publish.mjs`)** write only `v1/<id>/*` and `v1/index.json` to R2. When both `origin` and `zone` are configured, homepage HTML caches for 1 year (`PAGE_CACHE_TTL=31536000`) and `publish.mjs` actively purges edge cache on publish, revoke, or restore; otherwise (e.g. `workers.dev` without zone purge) pages default to a 60-second edge TTL (`PAGE_CACHE_TTL=60`).
- **Built-in `/wisp/` relay**: Zero-knowledge stateless TCP-over-WebSocket relay running in the same Worker, enforcing configurable destination host allowlist (TCP 443 only; default `*.apple.com,s.mzstatic.com`) and `Origin` allowlist (default `same-origin`). Setting `wisp.enabled: false` disables the Worker endpoint and passes `"disabled"` to the browser runtime without falling back to any public relay.
- **Single shared instance configuration**: Both Worker deployment (`cloudflare.config.ts`) and publishing (`publish.mjs`) load the exact same profile or JSON file (`AMDL_WEB_PROFILE` / `AMDL_WEB_CONFIG`), split into two layers:
  1. **Shell / deployment config**: site title, onboarding mode (`none` | `privacy`), update channels (`stable`, `rc`, `main`), per-channel background update check intervals (`updateCheckIntervals`, seconds; defaults `stable: 7200`, `rc: 1800`, `main: 900`), `repoUrl`, R2 bucket, optional custom `origin` + `zone` pair, optional `lowPressure` mode (disables next-track audio/lyrics prefetch and caps download lookahead / remote wrapper concurrency to 1 for shared rate-limited relays), optional credential-free `wrapperUrl` (seeded once on fresh browser DB init), optional `defaultTheme` preset (defaults to `album-glass` in built-in profiles, applied only before the user picks a theme), and Wisp settings (`enabled`, `url`, `allowedHosts`, `allowedOrigins`).
  2. **App seed config** (`seedConfig`): optional AMDL portable config export (`{ "schema": 1, "config": { ... } }`) injected into the shell and applied once on fresh browser DB initialization. Secrets and machine-local keys (`server.*`, `database.*`, `wrapper.*`, `catalog.proxy`, `download.downloads_dir`, `download.temp_dir`, `download.media_cdn_ip`, `logging.*`, `simulate.*`) are rejected at validation time.

## Quickstart (Self-Hosting)

1. Create a private R2 bucket (keep public `r2.dev` access disabled):
   ```bash
   cf r2 buckets create amdl-web-builds
   ```
2. Copy `profiles/self-hosted.json` to `my-instance.json` and customize as needed (set both `origin` and `zone` together for custom-domain active cache purge; append custom remote wrapper hostnames to `wisp.allowedHosts` to route them through the same-origin relay).
3. Deploy the Worker using that instance config (or built-in `AMDL_WEB_PROFILE=self-hosted`):
   ```bash
   cd workers/web
   AMDL_WEB_CONFIG=./my-instance.json npm run deploy
   ```
4. Publish a pre-built dual-WASM bundle from GitHub Releases (no local Go toolchain required):
   ```bash
   node workers/web/publish.mjs --config workers/web/my-instance.json publish-release latest
   ```
   Or publish a locally compiled `-mode app -brotli` bundle:
   ```bash
   node workers/web/publish.mjs --config workers/web/my-instance.json publish stable ./dist-app
   ```

## Maintenance Commands

```bash
# Verify a local bundle offline
node workers/web/publish.mjs check main ./dist-app

# Purge edge-cached landing pages manually (when origin + zone are configured)
node workers/web/publish.mjs --profile demo purge

# Revoke a build (deletes R2 objects, updates v1/index.json, purges edge cache)
node workers/web/publish.mjs --profile demo revoke <build-id>

# Dry-run or apply 7-day grace cleanup of retired main builds
node workers/web/publish.mjs --profile demo cleanup [--apply]
```

## Tests

```bash
npm --prefix workers/web test
```

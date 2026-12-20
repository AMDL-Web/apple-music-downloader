# AMDL Web — Cloudflare Edge Self-Hosting Template

Deploy the full standalone AMDL browser client on Cloudflare Workers + R2 (**1 Worker + 1 private R2 bucket**, zero Durable Objects, zero server-side Apple API proxy).

Built-in profiles:
- **`profiles/self-hosted.json`** (default): concise single-step launch, tracks `stable` releases, built-in same-origin `/wisp/` relay.
- **`profiles/demo.json`**: official `demo.amdl.dev` configuration with 4-step non-skippable privacy & relay walkthrough and `stable` / `rc` / `main` channels, also using built-in same-origin `/wisp/`.

## Architecture

- **Static edge assets + R2**: Pre-generated locale HTML pages (`v1/pages/<lang>.html`) and immutable WASM bundles (`v1/<id>/*`) are cached long-term on Cloudflare edge and actively purged on publish, revoke, restore, or re-render.
- **Built-in `/wisp/` relay**: Zero-knowledge stateless TCP-over-WebSocket relay running in the same Worker, enforcing configurable destination host allowlist (TCP 443 only; default `*.apple.com,s.mzstatic.com`) and `Origin` allowlist (default `same-origin`).
- **Two-layer instance configuration**:
  1. **Shell / deployment config** (`profiles/*.json` or custom `--config <file>`): site title, onboarding mode (`none` | `privacy`), channels, `repoUrl`, R2 bucket, optional custom domain/zone purge, and Wisp allowlists.
  2. **App seed config** (`seedConfig`): optional AMDL portable config export (`{ "schema": 1, "config": { ... } }`) injected into the shell and applied once on fresh browser DB initialization. Secrets and machine-local keys (`server.*`, `database.*`, `wrapper.*`, `catalog.proxy`, `download.downloads_dir`, `download.temp_dir`, `download.media_cdn_ip`, `logging.*`, `simulate.*`) are rejected at validation time.

## Quickstart (Self-Hosting)

1. Create a private R2 bucket (keep public `r2.dev` access disabled):
   ```bash
   cf r2 buckets create amdl-web-builds
   ```
2. Deploy the Worker (customize via environment variables or edit `cloudflare.config.ts`):
   ```bash
   cd workers/web
   AMDL_WEB_WORKER=my-amdl \
   AMDL_WEB_BUCKET=amdl-web-builds \
   AMDL_WEB_DOMAIN=amdl.example.com \
   WISP_ALLOWED_HOSTS="*.apple.com,s.mzstatic.com" \
   WISP_ALLOWED_ORIGINS="same-origin" \
   npm run deploy
   ```
   To route a custom remote wrapper through the same-origin relay (bypassing browser CORS), append its hostname to `WISP_ALLOWED_HOSTS` (e.g. `"*.apple.com,s.mzstatic.com,wm.example.com"`).
3. Publish a pre-built dual-WASM bundle from GitHub Releases (no local Go toolchain required):
   ```bash
   node workers/web/publish.mjs --profile self-hosted publish-release latest
   ```
   Or publish a locally compiled `-mode app -brotli` bundle:
   ```bash
   node workers/web/publish.mjs --config my-instance.json publish stable ./dist-app
   ```

## Maintenance Commands

```bash
# Verify a local bundle offline
node workers/web/publish.mjs check main ./dist-app

# Re-render all 4 static locale HTML pages and purge edge cache
node workers/web/publish.mjs --profile demo render

# Revoke a build (deletes R2 objects, refreshes static pages, purges edge cache)
node workers/web/publish.mjs --profile demo revoke <build-id>

# Dry-run or apply 7-day grace cleanup of retired main builds
node workers/web/publish.mjs --profile demo cleanup [--apply]
```

## Tests

```bash
npm --prefix workers/web test
```

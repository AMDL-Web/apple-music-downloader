# AMDL Web — Personal Cloudflare Self-Hosting Guide

Deploy your own standalone AMDL browser app on your personal Cloudflare account using **1 Worker + 1 private R2 bucket** — zero VPS, zero NAS, zero Durable Objects, zero KV, and zero server-side Apple API proxy.

This template is designed primarily for **personal self-hosting** (using `profiles/self-hosted.json` by default) and also powers the official `demo.amdl.dev` showcase (`profiles/demo.json`).

## How it works (privacy & architecture)

- **Browser-local UI & Go backend:** Both the AMDL desktop UI and pure-Go backend run inside your browser as WebAssembly (`amdl-app.*.wasm` + dedicated `amdl-backend.*.wasm` Web Worker).
- **Local-only data & direct downloads:** Apple ID sessions, FairPlay keys, preferences, and download history stay in browser IndexedDB (never sent to Cloudflare). Finished audio files write straight to a local folder you authorize (Chromium File System Access API) or download as per-job ZIP archives.
- **Worker SSR + private R2 archive:** The Worker renders 4-locale landing pages (`en`, `zh-Hans`, `zh-Hant`, `ja`) directly from `v1/index.json` in your private R2 bucket and caches HTML plus immutable Brotli-compressed WASM bundles (`v1/<id>/*`) at Cloudflare edge (`caches.default`).
  - Redeploying the Worker automatically busts edge-cached HTML via an injected `TEMPLATE_REV` digest header.
  - Publishing a new WASM build (`publish.mjs`) writes only `v1/<id>/*` and `v1/index.json` to R2. When both `origin` and `zone` are configured, homepage HTML caches for 1 year (`PAGE_CACHE_TTL=31536000`) and `publish.mjs` actively purges edge cache on publish, revoke, or restore; otherwise (such as `*.workers.dev` without zone purge) HTML defaults to a 60-second edge TTL (`PAGE_CACHE_TTL=60`).
- **Built-in zero-knowledge `/wisp/` relay:** A stateless Wisp v1 TCP-over-WebSocket relay runs inside the same Worker (in-memory only; 24 concurrent streams per WebSocket, 30-burst / 5/s connect rate limit, 120 s idle timeout). The browser terminates TLS 1.2/1.3 end-to-end inside WebAssembly against Apple Root CAs, so the Worker only forwards encrypted TCP bytes on port 443 (`*.apple.com` and `s.mzstatic.com` by default) and cannot read Apple IDs, passwords, 2FA codes, cookies, tokens, or FairPlay keys. Audio CDN segments and artwork fetch directly from the browser via HTTPS `fetch()`, bypassing the relay.

## Prerequisites

- **Node.js 26** (or any Node.js version with native `fetch` and `node:zlib` Brotli support; no local Go toolchain is needed unless compiling WASM from source).
- **A Cloudflare account** with **R2** enabled (Workers + R2 free tiers are sufficient for personal use; Cloudflare requires a payment method on file to activate R2).

## Quickstart (personal self-hosting)

Run the following steps from `workers/web`:

1. **Install dependencies and log in to Cloudflare:**

   ```bash
   cd workers/web
   npm ci
   npx cf auth login
   ```

   For headless/CI usage, skip `npx cf auth login` and export `CLOUDFLARE_API_TOKEN` and `CLOUDFLARE_ACCOUNT_ID` instead (minimum token scopes: **Workers Scripts: Edit**, **Workers R2 Storage: Edit**, and **Zone › Cache Purge: Purge** if you configure a custom `origin` + `zone`).

2. **Create a private R2 bucket** (keep public `r2.dev` access disabled):

   ```bash
   npx cf r2 buckets create --name amdl-web-builds
   ```

3. **Create your personal instance config** from [`profiles/self-hosted.json`](profiles/self-hosted.json):

   ```bash
   cp profiles/self-hosted.json my-instance.json
   ```

   Edit `my-instance.json` to set a custom domain, bucket name, update channels, default theme, Wisp allowlist, or first-boot preferences (see [Configuration reference](#configuration-reference) below). Keep `my-instance.json` untracked if you maintain a public fork.

4. **Deploy the Worker:**

   ```bash
   AMDL_WEB_CONFIG=./my-instance.json npm run deploy
   ```

   (To deploy the unmodified `self-hosted` defaults onto `*.workers.dev`, you can omit step 3 and run `AMDL_WEB_PROFILE=self-hosted npm run deploy`.)

5. **Publish the latest pre-built WASM bundle from GitHub Releases** (no local Go build needed):

   ```bash
   PATH="$PWD/node_modules/.bin:$PATH" node publish.mjs --config ./my-instance.json publish-release latest
   ```

   `publish-release` downloads `amdl-web_<version>.tar.gz` and `SHA256SUMS` from GitHub Releases, verifies SHA-256 and WebAssembly/Brotli integrity, uploads immutable assets to R2, and purges edge cache when `origin` + `zone` are set. You can also publish a specific release tag (e.g. `v2.6.5` or `v2.6.5-rc.1`) or pass `--repo <owner/repo>` for a fork.

Open your deployed URL (`https://<worker>.<subdomain>.workers.dev` or your custom `origin`), click **Download & start**, and sign in to your Apple Music account inside the app.

## Configuration reference

Both Worker deployment (`workers/web/cloudflare.config.ts`) and build publishing (`workers/web/publish.mjs`) read the **same** JSON config file (`AMDL_WEB_CONFIG` / `--config`, or built-in `AMDL_WEB_PROFILE` / `--profile`), keeping Worker bindings, R2 bucket, custom domain, Wisp rules, and cache TTL in lockstep.

### Complete personal example (`my-instance.json`)

```json
{
  "schema": 1,
  "mode": "self-hosted",
  "title": "My AMDL",
  "origin": "https://amdl.example.com",
  "zone": "example.com",
  "bucket": "amdl-web-builds",
  "repoUrl": "",
  "onboarding": "none",
  "channels": ["stable"],
  "updateCheckIntervals": {
    "stable": 7200
  },
  "lowPressure": false,
  "wrapperUrl": "",
  "defaultTheme": "album-glass",
  "wisp": {
    "enabled": true,
    "url": "same-origin",
    "allowedHosts": ["*.apple.com", "s.mzstatic.com"],
    "allowedOrigins": ["same-origin"]
  },
  "seedConfig": {
    "schema": 1,
    "config": {
      "catalog": {
        "default_storefront": "us",
        "motion_artwork_enabled": true
      },
      "download": {
        "quality_priority": ["alac", "aac"],
        "cover_format": "jpg"
      }
    }
  }
}
```

### Instance fields

| Field | Type | Default (`self-hosted`) | Description |
| --- | --- | --- | --- |
| `schema` | number | `1` | Required schema version (must be `1`). |
| `mode` | `"self-hosted"` \| `"demo"` | `"self-hosted"` | Deployment mode. Sets the default Worker name (`amdl-web` vs `amdl-demo`) and fallback title. |
| `title` | string | `"AMDL Web"` | Browser tab `<title>` and single-step launcher heading. |
| `bucket` | string | `"amdl-web-builds"` | Required private R2 bucket name bound as `BUILDS`. |
| `origin` | string | `""` | Custom HTTPS origin (e.g. `https://amdl.example.com`). **Must be paired with `zone`**, or leave both `""` to deploy on `*.workers.dev`. When set, disables `workers.dev` and preview URLs and enables 1-year edge HTML caching. |
| `zone` | string | `""` | Cloudflare zone name or ID for active cache purge (e.g. `example.com`). Must be paired with `origin`. |
| `repoUrl` | string | GitHub repo URL | Optional repository link shown on the launcher; set `""` to hide it on a private personal deployment. |
| `onboarding` | `"none"` \| `"privacy"` | `"none"` | `"none"` shows the concise single-step launcher (recommended for personal use); `"privacy"` shows the 4-step walkthrough used on `demo.amdl.dev`. |
| `channels` | array | `["stable"]` | Channels shown in the launcher and **Settings › Update channel** (any subset of `"stable"`, `"rc"`, `"main"`). `"rc"` automatically resolves to the higher of `stable` and `rc` so newer stable releases supersede older RCs. |
| `updateCheckIntervals` | object | `{ stable: 7200, rc: 1800, main: 900 }` | Optional background update check intervals in seconds (integer `>= 60` per channel) powering the sidebar update prompt. |
| `defaultTheme` | string | `"album-glass"` | Initial built-in theme preset applied only before the user chooses a theme (`"default"`, `"apple-music"`, `"album-glass"`, `"oled"`, `"warm-vinyl"`). |
| `lowPressure` | boolean | `false` | When `true`, disables next-track audio/lyrics prefetch and caps download lookahead and remote wrapper concurrency to `1`. Keep `false` for personal use; useful only on heavily shared or rate-limited relays/wrappers. |
| `wrapperUrl` | string | `""` | Optional credential-free `http(s)://` URL (no userinfo, query, or hash) of a remote decryption wrapper seeded once on fresh browser DB init. Leave `""` for normal in-browser decryption (or configure a wrapper URL + token directly in app Settings). |
| `wisp.enabled` | boolean | `true` | Enables the Worker's `/wisp/` WebSocket endpoint. Setting `false` returns `404` on `/wisp/` and passes `"disabled"` to the browser unless an external `wisp.url` is set (never falls back to any public relay). |
| `wisp.url` | string | `"same-origin"` | Default relay passed to the browser: `"same-origin"`, `"disabled"`, or an explicit `wss://` / `ws://` URL. Cannot be `"same-origin"` when `wisp.enabled` is `false`. |
| `wisp.allowedHosts` | string[] | `["*.apple.com", "s.mzstatic.com"]` | Outbound TCP port-443 destination allowlist for the built-in `/wisp/` relay. Supports exact hostnames (`wrapper.example.com`) and parent-domain wildcards (`*.apple.com`); bare `*` and TLD wildcards (`*.com`) are rejected. Add your remote wrapper hostname here if routing it through the same-origin relay. |
| `wisp.allowedOrigins` | string[] | `["same-origin"]` | Allowed `Origin` headers for `/wisp/` WebSocket upgrades (`"same-origin"`, exact `https://host[:port]`, or `"*"`). Keep `["same-origin"]` for personal instances. |
| `seedConfig` | object \| `null` | `null` | Optional AMDL portable config export (`{ "schema": 1, "config": { ... } }`) applied **once** on fresh browser DB initialization (never overwrites existing user settings). |

### `seedConfig` rules

`seedConfig` uses the same portable export format as AMDL's config export API and is strictly validated at deploy time (`workers/web/config.mjs`):

- **Allowed sections:** `catalog`, `download`, `library_sync`, `apple_library`.
- **Rejected (fail validation):** `server`, `database`, `wrapper`, `simulate`, `logging`, `tools`, plus `catalog.proxy`, `download.downloads_dir`, `download.temp_dir`, `download.media_cdn_ip`, and `download.artist_separator`.

### Environment variable overrides

Overrides let you adjust bindings in CI or scripts without editing the JSON profile:

| Variable | Effect |
| --- | --- |
| `AMDL_WEB_CONFIG` | Path to an instance JSON file (takes precedence over `AMDL_WEB_PROFILE`). |
| `AMDL_WEB_PROFILE` | Built-in profile name (`self-hosted` or `demo`). |
| `AMDL_WEB_WORKER` | Override the Cloudflare Worker script name (default `amdl-web` for `self-hosted`). |
| `AMDL_WEB_DOMAIN` | Override the custom domain bound to the Worker. |
| `AMDL_WEB_BUCKET`, `AMDL_WEB_ORIGIN`, `AMDL_WEB_ZONE` | Override R2 bucket, origin, or zone on top of the loaded JSON config. |
| `WISP_ENABLED`, `WISP_ALLOWED_HOSTS`, `WISP_ALLOWED_ORIGINS`, `PAGE_CACHE_TTL` | Override Worker runtime bindings at deploy time. |
| `GITHUB_TOKEN` | Optional GitHub token used by `publish-release` to avoid API rate limits or access private forks. |
| `CLOUDFLARE_API_TOKEN`, `CLOUDFLARE_ACCOUNT_ID` | Non-interactive Cloudflare credentials (alternative to `cf auth login`). |

## Keeping a personal instance private

Even on a public URL, your Worker stores zero user data and restricts `/wisp/` to `same-origin` and `*.apple.com` / `s.mzstatic.com`. To prevent anyone else from loading your site or consuming your Worker quota:

1. Bind a custom domain via `origin` + `zone` (which automatically disables `workers.dev` and preview URLs).
2. Protect that hostname with **Cloudflare Access** (Zero Trust → Access → Applications → Self-hosted) using an email OTP or IdP policy for your own account.
3. Keep `wisp.allowedOrigins` set to `["same-origin"]` and set `repoUrl` to `""` if you want a minimal launcher.

## Upgrading & publishing builds

### Upgrade from GitHub Releases (recommended)

Whenever a new AMDL release is published, upload the new bundle to R2 — no Worker redeploy is needed unless files in `workers/web` changed:

```bash
cd workers/web
PATH="$PWD/node_modules/.bin:$PATH" node publish.mjs --config ./my-instance.json publish-release latest
```

Your browser checks `/versions.json` according to `updateCheckIntervals` and shows a sidebar update prompt; switching preserves all accounts, settings, and history in IndexedDB.

### Build and publish locally from source

If you modify Go code and want to publish your own WASM bundle (requires Go and the `brotli` CLI):

```bash
go run ./apps/desktop/web/build \
  -mode app \
  -brotli \
  -out ./dist-app \
  -version main \
  -commit "$(git rev-parse HEAD)" \
  -build-date "$(git show -s --format=%cI HEAD)"

PATH="$PWD/workers/web/node_modules/.bin:$PATH" \
  node workers/web/publish.mjs --config workers/web/my-instance.json publish main ./dist-app
```

### Optional: Cloudflare Workers Builds

If you fork the repository and want automatic Worker redeploys on push, configure Cloudflare Workers Builds with:

- **Root directory:** `workers/web`
- **Build command:** `npm run build`
- **Deploy command:** `npm run deploy`
- **Environment variables:** `AMDL_WEB_PROFILE=self-hosted` (or `AMDL_WEB_CONFIG=...` plus any `AMDL_WEB_*` overrides)

## Maintenance commands

Run from `workers/web` with `PATH="$PWD/node_modules/.bin:$PATH"` (pass `--config ./my-instance.json` or `--profile self-hosted` so commands target your bucket rather than the `demo` profile):

```bash
# Verify a local bundle offline before uploading
node publish.mjs --config ./my-instance.json check main ../../dist-app

# Purge edge-cached landing pages manually (requires origin + zone)
node publish.mjs --config ./my-instance.json purge

# Revoke a build (deletes R2 objects, updates v1/index.json, purges edge cache)
node publish.mjs --config ./my-instance.json revoke <build-id>

# Restore a recently retired build within the 7-day grace window
node publish.mjs --config ./my-instance.json restore <build-id>

# Dry-run or apply 7-day grace cleanup of retired main builds
node publish.mjs --config ./my-instance.json cleanup [--apply]
```

## Built-in profiles

- **`profiles/self-hosted.json`** (default): concise single-step launch, tracks `stable` releases, `album-glass` default theme, built-in same-origin `/wisp/` relay.
- **`profiles/demo.json`**: official `demo.amdl.dev` configuration with 4-step non-skippable privacy & relay walkthrough, `stable` / `rc` / `main` channels, pre-filled demo wrapper URL, and `seedConfig`.

## Tests

```bash
npm --prefix workers/web test
```

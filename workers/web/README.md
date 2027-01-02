# AMDL Web — Personal Cloudflare Self-Hosting Guide

[![Deploy to Cloudflare](https://deploy.workers.cloudflare.com/button)](https://deploy.workers.cloudflare.com/?url=https://github.com/AMDL-Web/apple-music-downloader/tree/main/workers/web)

Deploy your own standalone AMDL browser app on your personal Cloudflare account in **one click** — zero VPS, zero NAS, zero R2 bucket required, zero Durable Objects, zero KV, and zero server-side Apple API proxy.

This template defaults to **`profiles/self-hosted.json`** (personal production web app with zero demo branding, first-run Apple ID + downloads folder setup, and automatic `stable` release tracking) and also powers the official `demo.amdl.dev` showcase (`profiles/demo.json`).

## How it works (privacy & architecture)

- **Browser-local UI & Go backend:** Both the AMDL desktop UI and pure-Go backend run inside your browser as WebAssembly (`amdl-app.*.wasm` + dedicated `amdl-backend.*.wasm` Web Worker).
- **Local-only data & direct downloads:** Apple ID sessions, FairPlay keys, settings, and download history stay strictly in browser IndexedDB (never sent to Cloudflare). On first launch, the setup screen walks you through signing in with your Apple ID and selecting a local downloads folder (Chromium File System Access API; other browsers automatically download per-job ZIP archives).
- **Automatic release tracking (zero R2 needed):** In the default one-click mode (`upstreamOrigin: "https://demo.amdl.dev"`, `bucket: ""`), your Worker fetches the live release index (`/versions.json`, cached 60 s at Cloudflare edge) and immutable pre-compressed `.wasm.br` bundles (cached 1 year at Cloudflare edge via `caches.default`). Whenever AMDL ships a new release on your selected channel(s), your browser prompts you in the sidebar to update with one click while keeping all IndexedDB data intact.
- **Built-in zero-knowledge `/wisp/` relay:** A stateless Wisp v1 TCP-over-WebSocket relay runs inside your own Worker (in-memory only; 24 concurrent streams per WebSocket, 30-burst / 5/s connect rate limit, 120 s idle timeout). The browser terminates TLS 1.2/1.3 end-to-end inside WebAssembly against Apple Root CAs, so the Worker only forwards encrypted TCP bytes on port 443 (`*.apple.com`, `s.mzstatic.com`, and `amp.shazam.com` by default) and cannot read Apple IDs, passwords, 2FA codes, cookies, tokens, or FairPlay keys. Audio CDN segments and artwork fetch directly from the browser via HTTPS `fetch()`, bypassing the relay.

## One-click deployment (recommended)

1. Click the **Deploy to Cloudflare** button above.
2. Sign in to Cloudflare and authorize cloning `workers/web` into your GitHub/GitLab account.
3. Optionally adjust the Worker name or setup variables (`AMDL_TITLE`, `AMDL_CHANNELS`, `AMDL_DEFAULT_THEME`, `WISP_*`, etc.) parsed from `wrangler.jsonc`, then click **Deploy**.
4. Wait ~30 seconds for Workers Builds to finish `npm run deploy` (`wrangler deploy`), then open your `https://<your-worker>.<subdomain>.workers.dev` URL, click **Download & start**, and complete the first-run Apple ID and downloads folder setup.

No R2 activation, credit card, local Go toolchain, or CLI is required.

## Customizing in Cloudflare Dashboard (runtime variables)

Your one-click deployment starts with clean `stable`-channel defaults from `wrangler.jsonc` (`AMDL`, `album-glass` theme, built-in same-origin `/wisp/`). You can customize variables during initial setup or anytime afterward under **Cloudflare Dashboard → Settings → Variables and Secrets** (changing any variable automatically invalidates edge-cached homepage HTML):

| Variable | Default (`self-hosted`) | Description |
| --- | --- | --- |
| `AMDL_CHANNELS` | `stable` | Comma-separated update channels to follow (`stable`, `rc`, `main` — e.g. `stable,rc` or `stable,rc,main`). `rc` automatically resolves to the higher of `stable` and `rc`. |
| `AMDL_TITLE` | `AMDL` | Browser tab `<title>` and launcher heading. |
| `AMDL_DEFAULT_THEME` | `album-glass` | Initial built-in theme preset before the user picks one (`default`, `apple-music`, `album-glass`, `oled`, `warm-vinyl`). |
| `AMDL_DEFAULT_ATMOS` | `""` | Initial Dolby Atmos playback mode before the user saves playback preferences (`""`/`off`, `ec3`, `headphones`, `speakers`). |
| `AMDL_UPSTREAM_ORIGIN` | `https://demo.amdl.dev` | Upstream AMDL build origin (`http(s)://host`, no path). Set to `""` only when using your own bound `BUILDS` R2 bucket. |
| `AMDL_WRAPPER_URL` | `""` | Optional credential-free `http(s)://` URL of a remote decryption wrapper seeded once on fresh browser DB init. |
| `AMDL_TURNSTILE_SITE_KEY` | `""` | Optional public Turnstile sitekey for a same-origin wrapper with demo session support. Leave empty to disable. |
| `AMDL_REPO_URL` | `""` | Optional repository URL to display a GitHub link button on the launcher. |
| `AMDL_ONBOARDING` | `none` | `"none"` (concise single-step launcher) or `"privacy"` (4-step walkthrough). |
| `AMDL_WRAPPER_RATE_LIMIT` | `""` | Optional total requests/second limit (`0`–`1000`, `0` = unlimited) for the remote decryption backend, seeded once on fresh browser DB init (AMDL defaults to `5`). |
| `WISP_ENABLED` | `true` | Set `false` to disable `/wisp/` (returns `404` and passes `"disabled"` to the browser unless `WISP_URL` is set). |
| `WISP_URL` | `same-origin` | Override relay URL passed to the browser (`same-origin`, `disabled`, or `wss://...`). |
| `WISP_ALLOWED_HOSTS` | `*.apple.com,s.mzstatic.com,amp.shazam.com` | Outbound TCP port-443 destination allowlist for `/wisp/`. Append your remote wrapper hostname here if routing it through the same-origin relay. |
| `WISP_ALLOWED_ORIGINS` | `same-origin` | Allowed `Origin` headers for `/wisp/` WebSocket upgrades (`same-origin`, exact `https://host[:port]`, or `*`). Keep `same-origin` for personal use. |
| `PAGE_CACHE_TTL` | `60` | Edge HTML cache TTL in seconds (`31536000` when using a custom domain with active zone cache purge). |

You can also customize by editing `profiles/self-hosted.json` directly in your cloned GitHub repository — Cloudflare Workers Builds will redeploy automatically on push.

## Keeping a personal instance private

Even on a public URL, your Worker stores zero user data and restricts `/wisp/` to `same-origin` and `*.apple.com` / `s.mzstatic.com`. To prevent anyone else from loading your site or consuming your Worker quota:

1. Attach a **Custom Domain** under **Worker → Settings → Domains & Routes** (and disable `workers.dev` / Preview URLs).
2. Protect that hostname with **Cloudflare Access** (Zero Trust → Access → Applications → Self-hosted) using an email OTP or IdP policy for your own account.
3. Keep `WISP_ALLOWED_ORIGINS` set to `same-origin`.

## Advanced: Self-managed private R2 archive (100% independent of `demo.amdl.dev`)

If you prefer to store and verify every WASM bundle in your own private R2 bucket (no upstream fetches to `demo.amdl.dev`) or want to pre-seed portable app preferences via `seedConfig`, deploy with a local instance config JSON file:

### 1. Install dependencies, authenticate, and create a private R2 bucket

```bash
cd workers/web
npm ci
npx cf auth login                                   # or export CLOUDFLARE_API_TOKEN & CLOUDFLARE_ACCOUNT_ID
npx cf r2 buckets create --name amdl-web-builds     # keep public r2.dev access disabled
```

(When using a scoped `CLOUDFLARE_API_TOKEN`, grant **Workers Scripts: Edit**, **Workers R2 Storage: Edit**, and **Zone › Cache Purge: Purge** if configuring `origin` + `zone`.)

### 2. Create `my-instance.json`

Copy `profiles/self-hosted.json` to `my-instance.json`, set `bucket` to your R2 bucket name, and set `upstreamOrigin` to `""`:

```json
{
  "schema": 1,
  "mode": "self-hosted",
  "title": "AMDL",
  "origin": "https://amdl.example.com",
  "zone": "example.com",
  "bucket": "amdl-web-builds",
  "upstreamOrigin": "",
  "repoUrl": "",
  "onboarding": "none",
  "channels": ["stable"],
  "updateCheckIntervals": {
    "stable": 7200
  },
  "wrapperUrl": "",
  "turnstileSiteKey": "",
  "wrapperRateLimit": null,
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

### 3. Deploy the Worker and publish a GitHub Release bundle

```bash
AMDL_WEB_CONFIG=./my-instance.json npm run deploy
PATH="$PWD/node_modules/.bin:$PATH" node publish.mjs --config ./my-instance.json publish-release latest
```

`publish-release` downloads `amdl-web_<version>.tar.gz` and `SHA256SUMS` from GitHub Releases (no local Go toolchain required), verifies SHA-256 and Brotli/WebAssembly integrity, uploads immutable assets to R2, and purges edge cache when both `origin` and `zone` are configured. You can also pass a specific tag (e.g. `v2.6.5` or `v2.6.5-rc.1`) or `--repo <owner/repo>`.

### Instance config fields & `seedConfig` rules

Both `workers/web/cloudflare.config.ts` and `workers/web/publish.mjs` validate the same JSON schema (`workers/web/config.mjs`):

- **`bucket` / `upstreamOrigin`:** At least one must be set. When `bucket` is empty, `cloudflare.config.ts` omits the R2 binding entirely.
- **`origin` & `zone`:** Must be set together (enables custom domain binding, disables `workers.dev`, sets `PAGE_CACHE_TTL=31536000`, and enables active edge cache purge) or both left `""` (`PAGE_CACHE_TTL=60`).
- **`updateCheckIntervals`:** Optional per-channel background check intervals in seconds (integer `>= 60`; defaults `{ stable: 7200, rc: 1800, main: 900 }`).
- **`turnstileSiteKey`** enables Turnstile for a same-origin `wrapperUrl` such as `https://amdl.example.com/wrapper`. The wrapper must serve `POST /wrapper/_session`, verify the `demo-wrapper` action and issue the anti-abuse session cookie. Keep the secret key on that service. The browser shares only the public signing key and keeps the private key in memory. Deploy a compatible app build before setting the public sitekey in the profile or via `AMDL_TURNSTILE_SITE_KEY`.
- **`seedConfig`:** Optional portable export (`{ "schema": 1, "config": { ... } }`) applied once on fresh browser DB init (never overwrites saved user settings). Allowed sections: `catalog`, `download`, `library_sync`, `apple_library`. Blocked keys/sections (`server`, `database`, `wrapper`, `simulate`, `logging`, `tools`, `catalog.proxy`, `download.downloads_dir`, `download.temp_dir`, `download.media_cdn_ip`, `download.artist_separator`) fail validation.
- **Deploy-time env overrides:** `AMDL_WEB_CONFIG`, `AMDL_WEB_PROFILE`, `AMDL_WEB_WORKER`, `AMDL_WEB_DOMAIN`, `AMDL_WEB_BUCKET`, `AMDL_WEB_UPSTREAM_ORIGIN`, `AMDL_WEB_ORIGIN`, `AMDL_WEB_ZONE`, plus `GITHUB_TOKEN` for `publish-release`.

### Build and publish locally from source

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

### Maintenance commands (R2 mode)

Run from `workers/web` with `PATH="$PWD/node_modules/.bin:$PATH"`:

```bash
# Verify a local bundle offline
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

- **`profiles/self-hosted.json`** (default): personal production web app (`AMDL`, zero demo branding), single-step launch, tracks `stable` releases via `upstreamOrigin`, zero R2 required, `album-glass` default theme, built-in same-origin `/wisp/` relay.
- **`profiles/demo.json`**: official `demo.amdl.dev` configuration backed by `amdl-demo-builds` R2 bucket with 4-step privacy & relay walkthrough, `main` (default) / `stable` / `rc` channels, pre-filled demo wrapper URL, and `seedConfig`.

### Desktop download links and README badges on amdl.dev

The official `amdl-demo` deployment also handles `amdl.dev/dl/*` for the
[desktop download table](../../README.md#quick-start) and `amdl.dev/badge/*`
for the dynamic README status badges (`release.svg`, `downloads.svg`, `go.svg`,
and `ci.svg`). The rest of the site stays on GitHub Pages. Personal deployments
do not register these routes.

The Worker uses a HEAD request to read GitHub's latest stable tag, then
redirects to the versioned release asset. GitHub serves the file. If the
lookup fails or returns an unexpected tag, the browser opens the latest
release page. Unknown package names return 404.

Dynamic README badges are rendered in GitHub Actions via
`node workers/web/publish.mjs --profile demo publish-badges` and stored in R2
under `v1/badges/<name>.svg`. The Worker serves them from edge cache and R2
(`Cache-Control: public, max-age=300, s-maxage=300`) without calling the GitHub
API at request time, while `publish-badges` purges the Cloudflare edge cache
immediately after uploading. Static badges (`UI` and `License`) live directly
in `docs/assets/`.

When changing the package names or adding shortcuts, update both READMEs
and the router together. Check the route with
`AMDL_WEB_PROFILE=demo npm run dry-run` from this directory. After deploying
the Worker, verify that `curl -fsSIL https://amdl.dev/dl/win-x64` ends at the
expected GitHub attachment before publishing the new links.

### Desktop `main` update channel on amdl.dev

The official `amdl-demo` deployment also owns `amdl.dev/updates/desktop/*` to
serve the desktop `main` update feed from the shared `amdl-demo-builds` R2
bucket under an isolated `desktop/` prefix (separate from Web Demo's `v1/`
objects and never registered on self-hosted instances):

- **Manifests (`GET`/`HEAD`):** `https://amdl.dev/updates/desktop/main/update-<target>.json`
  for `darwin-arm64` and `linux-amd64`, rendered from `desktop/main/index.json`
  with 60 s edge caching (`caches.default`), active Zone Purge on publish, and
  `Cache-Control: public, max-age=0, must-revalidate` to clients.
- **Archives (`GET`/`HEAD`):** `https://amdl.dev/updates/desktop/builds/<full-sha>/amdl-desktop-<version>-<target>.tar.gz`
  served directly from R2 with `Cache-Control: public, max-age=31536000, immutable, no-transform`.

Publish from the repository root using `cf` credentials already in the
environment (`CLOUDFLARE_API_TOKEN`, `CLOUDFLARE_ACCOUNT_ID`, `GH_TOKEN`):

```bash
# Normal main build (reads staged/main-desktop-macOS-arm64 and staged/main-desktop-Linux-amd64)
VERSION="v2.8.2-main.763.g4da745a4" \
GITHUB_SHA="<40-char-sha>" \
GITHUB_REPOSITORY="AMDL-Web/apple-music-downloader" \
  node workers/web/publish-desktop.mjs

# Promote a published GitHub Release (vX.Y.Z or vX.Y.Z-rc.N) without uploading archives
RELEASE=true \
VERSION="v2.8.2-rc.1" \
GITHUB_SHA="<40-char-sha>" \
GITHUB_REPOSITORY="AMDL-Web/apple-music-downloader" \
  node workers/web/publish-desktop.mjs

# Preview expired archives. Only the serialized publisher performs cleanup.
node workers/web/publish-desktop.mjs cleanup
```

`publish-desktop.mjs` validates both archives and MyGo signature fields before
uploading, adds concise git commit notes since the previous `main` build,
uploads archives before atomically switching `desktop/main/index.json` in a
single R2 PUT, rejects stale out-of-order rollbacks, stays idempotent on
retries, and retains superseded `main` archives for 7 days without ever
deleting the currently active build. Only run writes inside the
`amdl-desktop-main-r2` concurrency group. Retrying an already published build
repeats cache invalidation and expiry cleanup without rewriting its packages.
If a release overtakes an in-flight descendant, Main rebuilds that commit once
with a fresh version and signatures. A second collision fails visibly.
Snapshots include the same bounded release history as RCs so upgrades across
breaking releases require manual confirmation.

## Tests

```bash
npm --prefix workers/web test
```

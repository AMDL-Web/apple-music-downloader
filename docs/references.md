# References

> Type: reference

Outside practices that shaped how this repository is worked on: what was taken,
where it landed, and what was declined with the reason, so a declined idea is not
proposed again without something new. Add a row in the same commit that adopts
or rejects a practice.

Status: **adopted** (taken as is), **adapted** (taken with changes for this repo),
**not adopting** (declined; the reason says what would change that).

## Agent workflow (from lyjwpage)

The maintainer's site repository lyjwpage runs a layered agent setup: a short
always-loaded AGENTS.md, path-scoped rules, skills for procedures, and hooks and
checks for anything that must always happen. This repository took the parts that
fit a Go open-source backend with English docs.

### Instruction files and docs

| Practice | Landed in | Status | Note |
| --- | --- | --- | --- |
| Glossary with one line and a source pointer per term | [GLOSSARY.md](../GLOSSARY.md) | adopted | |
| Doc types with an enforced index | [docs/README.md](README.md), `tools/repocheck` | adopted | English `> Type:` markers. |
| Machine-checked links, anchors, backticked paths and `path#Symbol` pointers | `tools/repocheck` | adapted | A Go test instead of a TypeScript script; also accepts `package-dir#Symbol`, which survives file splits. |
| Reading map from question to entry symbol | [architecture.md](architecture.md#reading-map) | adopted | Moved from root README into architecture.md in v2.2. |
| No timelines in current-state docs | none | not adopting | Existing pages keep their upgrade notes; revisit with a docs check if dates start to rot. |
| Out-of-repo facts with verification stamps | none | not adopting | Few such facts today; candidate when branch protection or app settings need recording. |
| Comment-only proof tool | none | not adopting | No comment sweeps planned; a `go/printer` comparison is the path if one is. |
| Memory mirror of the project memory | none | not adopting | Tied to Claude Projects; settled decisions belong in decision docs. |
| Rule-drift check before merge | none | not adopting | Few long-lived parallel branches. |

### Automation

| Practice | Landed in | Status | Note |
| --- | --- | --- | --- |
| CI runs on the branch agents land work on | `.github/workflows/ci.yml` | adopted | Push to `main`, per-SHA groups on pushes, cancel-in-progress on PRs. |
| Single-main trunk workflow with gated feature-branch PRs | [CONTRIBUTING.md](../CONTRIBUTING.md#branches), [AGENTS.md](../AGENTS.md) | adopted | Retired the legacy `dev` branch; releases are cut explicitly via `workflow_dispatch`. |
| Automated PR review rules | [REVIEW.md](../REVIEW.md) | adopted | Defines contract red lines, CI-covered exclusions, and incremental re-review rules for Devin Review and other bots. |
| `do-not-merge` label guard workflow | `.github/workflows/do-not-merge.yml` | adopted | Keeps temporary or experimental PRs targeting `main` from accidental merges. |
| One named gate shared by CI and local runs | `Makefile` | adapted | `make check` instead of a shell runner; CI calls each target as its own step. |
| Docker build before a release can tag | `.github/workflows/ci.yml` | adopted | Single-arch build without push. |
| Contract drift test derived from the real router | internal/api route/OpenAPI parity test | adopted | Lands separately in internal/api. |
| Verify Action with receipts, verifier and judge models | none | not adopting | Heavy for a Go repo whose CI already runs path-scoped unit, race, E2E, guest boot, upgrade, and light checks on every PR. |
| Merge-message generator and merge-method hook | none | not adopting | The release flow and DCO already define merges. |
| Path-based PR tiers and labels | none | not adopting | Same reason. |
| Shrink-only baselines | none | not adopting | No legacy violations to freeze; `golangci-lint --new-from-rev` if needed. |
| Scheduled routines (skill mining, daily review, update digests) | none | not adopting | No routine to govern yet; the disabled weekly snapshot workflow was removed. |
| Delegation, external-worker and cross-model review skills | none | not adopting | Covered by the maintainer's personal skills. |
| Cloudflare deploy guards, identity-signing enforcement, owner-specific conventions | none | not adopting | Site-specific; this repo ships a Docker image and requires DCO sign-off instead. |

## Wrapper and decryption stack

Upstream projects the backend depends on at run time or ported code from, with their
licenses. The backend talks to a wrapper over HTTP and decrypts in-process;
[Architecture](architecture.md#21-the-wrapper-and-decryption) has the boundary.

| Practice | Landed in | Status | Note |
| --- | --- | --- | --- |
| [wrapper-lite](https://github.com/WorldObservationLog/wrapper/tree/lite) (MIT), the HTTP service that holds the Apple Music session: `/m3u8`, `/key`, `/lyrics`, `/webplayback`, `/license`, `/status` | `internal/wrapper`, `internal/wrapperhost#GuestRepo` | adapted | Used as [AMDL-Web's fork](https://github.com/AMDL-Web/wrapper/tree/amdl), which adds `GET /token` and the account's Apple ID in `/status` ([The wrapper](deployment.md#the-wrapper)); its fix that frees each decrypt context after `/key` is upstream now. Replaces the gRPC wrapper-manager fork of 1.x. Its `/key` template is what the backend decrypts with; `/lyrics`, `/webplayback` and `/license` serve a backend that has no media-user-token of its own to send those requests to Apple. It logs in only on its own command line. |
| [wrapper-manager v2](https://github.com/WorldObservationLog/wrapper-manager/tree/v2) (AGPL-3.0), which runs one wrapper-lite per account behind one port and adds `POST /login` and `POST /logout` | `internal/wrapper#Client`, `deploy/docker-compose.yml` | adopted | Optional and recommended: the console logs in through it. Used as [AMDL-Web's MIT re-implementation](https://github.com/AMDL-Web/wrapper/tree/amdl/manager), written from its behavior without its code, which installs the forked wrapper-lite ([The wrapper](deployment.md#the-wrapper)). Run as a separate service or in the local managed guest; its source is not embedded in this repository. |
| [Temari](https://github.com/SyngUp/Temari) v0.5.1 (MIT), the FairPlay decryption library that consumes legacy wrapper-lite `/key` templates | `internal/fairplay`, `tools/temaridiff` | adapted | Pure-Go translation moved to [amcore-go](https://github.com/AMDL-Web/amcore-go) (`fairplay/`); runtime sample decryption uses standard hardware AES-128-CBC (either directly via `native-lite`'s `/key?format=aes128cbc` or extracted once from legacy templates at parse time, failing closed without runtime white-box execution). `tools/temaridiff` verifies legacy-template parity against upstream Temari; the MIT notice lives in `amcore-go/fairplay/doc.go` and `internal/fairplay/testdata/README.md`. |
| Delegate decryption to the wrapper over gRPC, as 1.x did | none | not adopting | Upstream wrapper-manager v2 no longer speaks gRPC or decrypts. With a template the backend sends the wrapper one `/key` request per key instead of every sample. |
| Sign a developer token with an Apple `.p8` key for the Catalog API | none | not adopting | Removed in 2.0: the scraped web-player token on amp-api serves every catalog read the backend makes, with no key to hold. |

## Console design references

Sources behind the embedded console in `apps/console`; skin implementation lives in
`apps/console/static/css/skins/music.css` and its invariants are checked in
`tools/repocheck/console_test.go`.

### Visual system

| Practice | Landed in | Status | Note |
| --- | --- | --- | --- |
| A skin over one structural base: a token set plus a few scoped rules, the theme a separate axis | `apps/console/static/css/skins`, `tools/repocheck/console_test.go` | adapted | Two skins shipped side by side for a while; the console now keeps only `music`, since a tool each install runs for one person has no use for a style switch. A Go test keeps the skin's token set complete. |
| Apple Music's own look: artwork colors on album pages, large titles, inset grouped lists, the red accent | `apps/console/static/css/skins/music.css` | adapted | Apple's per-album palette arrives as `--art-bg` and `--art-t1..3`, contrast-checked before use. |
| Swiss editorial typography: 12-column grid, heavy grotesk, numbered sections, rules instead of boxes | none | not adopting | Shipped once as a second skin, `editorial`, and removed so the console has one look to maintain. |
| Radix Colors 12-step scale and Geist color roles | none | not adopting | The single neutral palette was replaced by the skin's palette; the role names (canvas, surface, raised, hover, selected) stay as token names. |
| Geist typography: 14/20 label default, tabular figures for numbers | `apps/console/static/css/tokens.css` | adapted | The type scale is skin-neutral; display roles are skin tokens. System fonts only, so the console works offline and renders CJK titles. |
| Geist materials radius tiers; elevation only on floating layers | none | not adopting | Radii and shadows are skin tokens; the 4/6/12 px scale was the retired default look. |
| Nested radii from a post on interface finish: inner radius = outer radius − the inset between them, one radius per level on the 4 px grid, and superellipse corners (`corner-shape`) as a progressive enhancement | `apps/console/static/css/skins/music.css` | adapted | The 4 px grid covers radii and the insets between nested shapes, not the 2 and 6 px gaps between inline items; the segmented control became a pill so its thumb nests without a new inset; data marks keep a 2 px radius. |
| Linear's redesign: inverted-L chrome | `apps/console/static/css/shell.css` | adapted | The sidebar plus top bar frame is the base; the skin may restyle it. |
| Monochrome ink accent instead of the amdl-web brand orange | none | not adopting | The skin picks its own accent; the danger role still never looks like a healthy accent. |
| Carbon status indicator pattern: two of color, shape and symbol; purple for outliers | `apps/console/static/js/lib/status.js` | adopted | "Already on disk" uses the purple skipped role; red/green fail under deuteranopia, so labels are mandatory. |
| Geist Status Dot: only in-progress states animate, no separate spinner | `apps/console/static/css/controls.css` | adopted | The running pulse is the only loop. |
| Stripe badge discipline: a small semantic set, badges are read-only | `apps/console/static/js/ui/components.js` | adopted | |
| lyjwpage DESIGN.md guard against off-scale values | `tools/repocheck/console_test.go` | adapted | Structure only; the look is not borrowed. The guard is a Go test instead of a pnpm script. |

### Patterns

| Practice | Landed in | Status | Note |
| --- | --- | --- | --- |
| shadcn dashboard order (KPI cards, chart, table) and a sidebar that collapses to icons | `apps/console/static/js/app.js` | adapted | 232 px sidebar, 56 px rail at 640-1023 px, bottom tab bar below. |
| Grafana stat panel: one metric per tile, color only where it means something | `apps/console/static/js/views/overview.js` | adopted | |
| Sonarr `getQueueStatus`: one pure function from state to icon, kind and title | `apps/console/static/js/lib/status.js` | adopted | Unit-tested in `apps/console/jstest/status.test.mjs`. |
| Primer segmented ProgressBar with a visible value and `aria-valuetext` | `apps/console/static/js/ui/components.js` | adopted | `Job.progress` as a percentage while a job runs, counts once it ended. |
| Tremor Tracker: one block per period | job drawer track strip | adapted | One block per track, colored by item status. |
| VueTorrent: mobile card per item, keyboard-first queue | `apps/console/static/js/app.js` | adapted | Two-line queue cards under 640 px; `j`/`k` and `/` shortcuts. |
| Grafana logs panel and Supabase Logs Explorer: level colors, expandable JSON details, live toggle, filters in the URL | `apps/console/static/js/views/logs.js` | adopted | |
| Railway log attribute filters | `apps/console/static/js/views/logs.js` | adapted | `job_id` and `request_id` chips that apply the filter. |
| Tailscale filter chips and query-string state | `apps/console/static/js/lib/route.js` | adapted | Filters live in the hash query. |
| MDN ARIA `log` role for the log viewer | `apps/console/static/js/views/logs.js` | adopted | `aria-live="off"` while streaming; milestones go to one polite status region. |
| cmdk command menu | `apps/console/static/js/views/palette.js` | adapted | cmdk is React-only; a small Preact combobox reproduces groups, empty and loading rows. |
| Vercel dashboard: status in the tab, every view usable on mobile | `apps/console/static/js/app.js` | adapted | The tab title shows the running count. |
| Dataviz basics: one axis per chart, small multiples for two measures, thin bars, a table view | `apps/console/static/js/views/throughput.js` | adopted | Tracks and bytes per day are two charts sharing the date axis. |

### Stack

| Practice | Landed in | Status | Note |
| --- | --- | --- | --- |
| Preact no-build workflow with htm instead of JSX | `apps/console/static/vendor/` | adapted | The htm 3.1.1 standalone bundle is vendored and checksum-pinned instead of loaded from a CDN. |
| Go `embed` with `all:` and a content-hash ETag (embedded files have no ModTime) | `apps/console/console.go` | adopted | |
| Server-Sent Events read with `fetch` instead of `EventSource` | `apps/console/static/js/lib/stream.js` | adopted | The client must tell 204 (finished) from 404 and 5xx, and own its backoff and hidden-tab pause. |
| Alpine.js, petite-vue, htmx with Go templates, plain DOM | none | not adopting | Larger or less testable; htmx would add a second rendering path that bypasses the public API. |
| A bundler (Vite) and a committed `dist/` | none | not adopting | The image has no Node stage, and the console stays plain ES modules. |
| hls.js for motion covers outside Safari | none | not adopting | The console plays the single MP4 behind Apple's HLS (`apps/console/static/js/lib/motion.js`), which every browser plays; Safari falls back to the HLS itself. |
| Sparklines in KPI tiles | none | not adopting | Throughput history has its own chart from `/stats`; tiles stay single numbers. |
| Favicon status dot | none | not adopting | It would need color literals outside the token file; the tab title carries the running count. |

## Third-party API integration feedback

Lessons from external headless consumers of `/api/v1/`.

| Practice | Landed in | Status | Note |
| --- | --- | --- | --- |
| Expose catalog `album_id` on song search hits and song lookups (from [octo-fiesta-AMDL](https://github.com/ajglas/octo-fiesta-AMDL/tree/feat/apple-music-provider)) | `internal/api/search.go`, `internal/api/lookup.go`, `internal/api/openapi.yaml` | adopted | `Song.AlbumID` was already fetched via `include[songs]=albums` / `include=albums`; exposing it removes title/artist guesswork for album-mode clients. |
| Forward upstream Apple `429` + `Retry-After` as `429 upstream_rate_limited` instead of flattening to `502` | `internal/applemusic/transport.go`, `internal/api/lookup.go`, `internal/api/errors.go` | adopted | Lets clients back off cleanly on throttling without guessing from generic 502s. |
| Short TTL cache (60s) + singleflight coalescing on `CatalogClient.Search` | `internal/applemusic/catalog_search.go`, `internal/applemusic/cache.go` | adapted | Reuses the existing byte-bounded `catalogCache` (errors are not cached); dynamic local `resource` marks are still attached after cache hit. |
| iTunes Search/Lookup fallback when `amp-api` fails | none | not adopting | Violates native Apple Music API alignment; iTunes lacks playlists, audio traits and digital master flags and enforces stricter rate limits. |
| Global serial gate (`1` concurrent catalog request) on the server | none | not adopting | `internal/limits` already coordinates rate limiting and 429 cooldowns; serializing all catalog reads hurts console browsing. |
| Return 2xx for `duplicate_active` on `POST /api/v1/downloads` | none | not adopting | The batch contract already surfaces `existing_job_id` in `error.details.results` when zero URLs are accepted; keeping 422 preserves clear semantics. |

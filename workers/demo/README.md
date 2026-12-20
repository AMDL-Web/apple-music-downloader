# AMDL browser demo

`demo.amdl.dev` serves pre-generated static welcome pages (`v1/pages/<lang>.html`
cached at the edge, zero cookies, zero per-request SSR), `/versions.json`, and
immutable split browser app bundles (UI WASM + Dedicated Worker backend WASM).
It has no Apple API, login or media proxy. The standalone app uses its normal
networking stack, including the public [Wisp relay](../wisp/README.md) unless
the visitor explicitly sets a custom `wss://` endpoint in Settings.
The old `CatalogBudget` export preserves an existing Cloudflare namespace;
the Worker has no binding to it and never calls it.

## Saving downloads

Without a writable folder, each completed job automatically downloads as a
separate ZIP. If the browser blocks multiple downloads, retry from the job
before leaving the page. In **Settings → Storage & files**, compatible browsers
can grant a folder instead. **Unselect** forgets the saved directory handle and
returns to automatic ZIP delivery without deleting files or changing browser
site permissions. Scratch files and `.part` files stay in the tab.

The launcher adopts the last build's IndexedDB in place. A Web Lock excludes
concurrent writers. All current builds use SQLite user_version 15 and the same
account storage format. Do not publish an incompatible build into this shared
profile without adding an upgrade/rollback policy for both formats. Clearing
shared data affects every build using that profile, not unrelated old profiles.

## Manual deployment

Run from the repository root with the Cloudflare CLI authenticated. The only
data binding is the private `amdl-demo-builds` R2 bucket.

```sh
npm ci --prefix workers/demo
npm test --prefix workers/demo
npm run build --prefix workers/demo  # dry run
export PATH="$PWD/workers/demo/node_modules/.bin:$PATH"
```

Build from the desired revision with the Demo host integration present.
For a tag, use `stable` or `rc` and the exact `vX.Y.Z` or `vX.Y.Z-rc.N`
instead of `main`. Check the source commit and local changes before uploading.

```sh
out=$(mktemp -d)
go run ./apps/desktop/web/build -mode app -out "$out" -brotli \
  -version main -commit "$(git rev-parse HEAD)" -build-date "$(git log -1 --format=%cI)"
node workers/demo/publish.mjs check main "$out"    # offline
node workers/demo/publish.mjs publish main "$out"  # writes R2
npm run deploy --prefix workers/demo               # deploy launcher / Worker changes
```

Serialize all bucket writers. A publish uploads the files first, then replaces
`v1/index.json` and the four pre-generated static pages (`v1/pages/<lang>.html`),
and actively purges Cloudflare edge cache (`cf cache purge -z amdl.dev`). Both
static pages and `/build/<id>/*` assets are stored in `caches.default` with a
1-year edge TTL and no `Vary` header so exact-URL Zone Cache Purge evicts them
globally; browser responses for `/` send `Cache-Control: public, max-age=0,
must-revalidate` with `Vary: Accept-Language`.

Keep all published tags and the two newest main commits. Rebuilding the same tag
or commit supersedes the old bundle, which is hidden for seven days before it
becomes eligible for deletion. `cleanup` previews eligible IDs; `cleanup --apply`
deletes expired R2 objects and purges their cache keys. `revoke <id>` immediately
deletes all R2 objects for that build, removes it from `v1/index.json`,
regenerates the static pages, and purges both the build assets and the homepage
from Cloudflare edge cache (it cannot erase a copy already stored in a visitor's
browser Cache Storage). `render` regenerates and purges the four static pages
from the current `v1/index.json`. Any missing purge permission or API error fails
the command loudly.

Use `/?welcome` to revisit the picker, `/?channel=rc` to select a channel or
`/?version=v2.6.4` to select a published tag. Only the module cache is keyed by
build. The initial visit does not fetch Wasm until the visitor starts a build.

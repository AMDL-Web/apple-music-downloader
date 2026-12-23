# apps/site

The AMDL website: one static page in English and one in Simplified Chinese, each at its
own path (`en/`, `zh-CN/`), plus a root page that sends a visitor to the language they
picked last or, failing that, the one their browser prefers.

It is plain HTML, CSS and inline SVG built by one zero-dependency Node script,
`build.mjs`: a template, two content files and a handful of static assets are all it
takes, so a static site generator would add more than it saves. Fonts are the system's,
and the pages load nothing from another host.

## Page structure

- `build.mjs` renders the two locales, download links, setup commands, and
  benchmark graphs. The [live demo](https://demo.amdl.dev/) opens on its own
  origin. Its WebAssembly bundle is not fetched by the site.
- `blocks.mjs` holds shared markup, keyboard-accessible tab groups, icons, and
  copy controls. `capabilities.mjs` lists the MCP capabilities and a sample client
  configuration.
- `static/record.css` draws the disc and sleeve layout shared by the site and
  the Open Graph card. `static/site.css` and `static/site.js` handle the page
  layout, theme, scrolling, and interactions.
- `features.mjs` and `static/features.css` build the seven feature chapters.
  Each uses the shared tab component, so clicking a chapter and scrolling
  to it select the same panel.
- `static/art/` holds the four covers and the search screen captures. The rest
  of the tour uses the desktop WebPs in [docs/assets](../../docs/assets).
- `og.mjs` and `static/og.html` render the 1200 × 630 social preview.
- `serve.mjs` serves the built files on the loopback interface for local testing.

## Build and preview

Node.js 26 (the version the rest of the repository uses):

```bash
node apps/site/build.mjs --serve 8080
```

builds into `apps/site/dist/` and serves it on `http://127.0.0.1:8080/`. Without
`--serve` it only builds. `--out <dir>` writes elsewhere, and `--base <url>` sets the
absolute address the site will be served from, which adds the canonical, `hreflang` and
Open Graph URLs:

```bash
node apps/site/build.mjs --base https://amdl.example.org/
```

Every link inside the site is relative, so the output works at a domain's root or under
a subpath such as a GitHub Pages project site. Links into the repository point at the
branch in `build.mjs#REF`.

```bash
node --test apps/site/
```

runs the tests; `make node-test` includes them.

`make site` builds the page as published: the same build with `--base
https://amdl.dev/`, then `og.mjs`, which draws `og.png` into the built site with
headless Chrome. `CHROME` names the browser binary when it is not in the usual places.
It writes `apps/site/dist/` (`SITE_OUT` elsewhere).

## Updating the tour

Capture search on an isolated backend with the Japan storefront. Search for
**Tycho** at 1152 × 720 DIP and 2× scale. Capture English and Simplified Chinese
in both themes. Check the results and sidebar for private details, then export
each at 1920 × 1200 as `static/art/search-<language>-<theme>.webp`.

The four sleeves follow the order in the captured row. They show *Dive (Deluxe
Version)*, *Awake (Deluxe Version)*, *Simulcast*, and *Weather* (Apple Music
album IDs 1490459058, 1063455370, 1494184995, and 1462715186). If the row
changes, update the WebPs, `record()`, and the landing geometry in
`static/site.js` together. The page measures the search picture after layout
and maps the native screen coordinates to the rendered width. Visitors can
drag the sleeves or scroll back up to reverse the movement. Reduced motion
shows the fully assembled search screen immediately.

## Updating feature chapters

The stage uses CSS sticky positioning and native page scroll. All panels
share one grid cell so the longest translation sets the height. The script
reserves one scroll interval per chapter. Only the artwork and progress
indicator follow the scroll position. Each chapter switches as a whole,
with a small margin at the boundary to absorb trackpad bounce. Keep the
copy, filenames and command output readable throughout the interval.
Short viewports and reduced motion keep
manual tabs without the extra scroll distance. Without scripts, all chapters
appear in reading order.

The four album counts come from the Tycho search above. The folder, library
sync diagram and terminal use the same album. To check the track order, run
`amdl albums get 1494184995 --storefront jp` against a configured backend.
The terminal shows the result filtered to `artist_name,title,track_count`.
Both magnifiers use the original desktop screenshots. If either screenshot
changes, check that the lenses still follow the spatial mix and the active lyric.

The build tests check the locale structure, landing coordinates, control spacing,
stage position and readability across chapter boundaries, download links against both
READMEs, the demo origin, MCP capabilities,
local assets, anchors, metadata and exact CSP hashes. Tests that render in
Chrome skip automatically when Chrome is unavailable.

## Publishing

GitHub Pages serves the site, built by `.github/workflows/main.yml`. A push to the
branch in `build.mjs#REF` that touches the site, shared desktop WebPs, the Makefile or the workflow runs `make site` (see [Build and preview](#build-and-preview))
after CI passes and deploys the result; `gh workflow run main.yml --ref <branch> -f action=deploy-pages` runs it by hand. The
workflow refuses a branch other than the one `REF` names, so the page's install commands
and repository links point at the branch it was built from. The `github-pages`
environment lets `main` deploy:

```bash
gh api repos/AMDL-Web/apple-music-downloader/environments/github-pages/deployment-branch-policies \
  --jq '.branch_policies[].name'
```

The domain is the maintainer's Cloudflare zone `amdl.dev`: the apex is a CNAME to
`amdl-web.github.io` with the proxy on (Cloudflare flattens it), and the repository's
Pages settings name `amdl.dev` as the custom domain. `www.amdl.dev` and the old
address `amdl.lyjw.me` answer with a `301` to the same path on `amdl.dev` (redirect
rules in their zones). Cloudflare holds the certificate, redirects `http`
to `https` (the zone's Always Use HTTPS) and sends the files Brotli-compressed: GitHub Pages answers with
gzip, which Cloudflare would pass through, so a compression rule on `amdl.dev`
(Brotli first, then Auto) has it re-encode them. It reaches
GitHub over HTTPS without checking GitHub's certificate (the zone's SSL mode Full):
GitHub cannot issue a certificate for a proxied name, so Pages' own certificate and its
Enforce HTTPS setting stay off.

## Verifying a deploy

The site always follows `main` (`build.mjs#REF = 'main'`). After a PR that touches
`apps/site/**` merges to `main`:

1. **Watch the Main workflow.**
   `gh run list --workflow main.yml --branch main --limit 1`, then
   `timeout 900 gh run watch <run-id> --exit-status`; afterwards
   `curl -sI https://amdl.dev/en/` answers `200`.
2. **Check the page's links.** Every link into the repository on the live page (the docs,
   the install scripts, the Compose file) answers `200` and points at `main`, and the
   install script finds the release:

   ```bash
   curl -s https://amdl.dev/en/ \
     | grep -oE 'https://(raw\.githubusercontent\.com|github\.com)/AMDL-Web/[^"<# ]*' | sort -u \
     | xargs -n1 curl -so /dev/null -w '%{http_code} %{url_effective}\n'
   curl -fsSL https://raw.githubusercontent.com/AMDL-Web/apple-music-downloader/main/deploy/install/install.sh | sh -s -- --dry-run
   ```

## Changing the content

Update `content/en.json` and `content/zh-CN.json` together. Check claims against
the root README, implementation, and measured results in
[benchmarks](../../docs/benchmarks.md) and [Hiro benchmarks](../../docs/hiro-benchmarks.md).
The content renderer supports inline code, strong text and links with
`{repo}` or `{blob}` prefixes. The generated pages pin the inlined stylesheet
and scripts by hash and use only local image files.

## Theme and language

The page follows `prefers-color-scheme` until the visitor picks Light or Dark in the
three-way switch (in the header above 860px, in the navigation menu below), which sets
`data-theme` on `<html>` and keeps the choice in `localStorage` (`amdl-site-theme`);
System goes back to following the browser. Each language page records itself as the
visitor's language (`amdl-site-lang`) for the root page to use next time.

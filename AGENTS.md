# amdl

Downloads music from Apple Music: resolve a link, then download, decrypt, remux and
tag each track. Code map: the [README reading map](README.md#reading-map);
vocabulary: `GLOSSARY.md`; docs index: `docs/README.md`.

## Layout

- `apps/amdl`: the one binary. `amdl serve` is the backend (`internal/server#Run`,
  REST and SSE under `/api/v1`, SQLite); the other commands are the CLI client.
- `apps/console`: the web console, embedded into the server.
- `apps/desktop`: the desktop app; it embeds the server in standalone mode.
- `apps/site`: the static website.
- `internal/`: the shared Go core. It never imports a product.

## No auth, on purpose

Every endpoint is unauthenticated; access control belongs to the deployment layer
in front of it. Each install serves one user. Don't add auth or multi-user features,
and don't report missing auth in a review.

## Work and commits

- Work lands on `main` through a pull request from a feature branch or worktree based
  on `origin/main`; never push to `main` directly or bypass branch protection.
- Commits follow Conventional Commits and require a DCO sign-off (`git commit -s`).
  Keep the maintainer's git identity and signing enabled.
- Merge PRs only after `DCO`, `Build and test`, and automated review threads are
  resolved, passing `--match-head-commit` to avoid racing a new push. Mark temporary
  or experimental PRs with the `do-not-merge` label.
- Everything in the repository is English (code, comments, docs, commit messages),
  except `README.zh-CN.md`, `apps/site/content/zh-CN.json` and release notes.
- A DB schema change is a new migration that keeps every existing row. Before
  applying one to a real database, cutting a release, or deleting remote resources,
  describe its impact and get the maintainer's confirmation.
- Follow `.github/pull_request_template.md` for every PR description: lead with a
  concise Before -> After summary of behavior changes, summarize touched files in
  the `Key Changes` table, list only genuinely affected contract/risk items (no
  empty checkbox lists), state verified/unverified checks and 1–3 review focus
  points, and attach rendered screenshots (in the PR body or a PR comment) whenever
  a change touches user-visible UI (`apps/console`, `apps/desktop`, `apps/site`).

## Verification

Run what the change touches; the test layers and golden files are in
[CONTRIBUTING.md](CONTRIBUTING.md#tests).

| Change | Run |
| --- | --- |
| Any Go code | the package's tests, then `make verify` |
| Concurrency (jobs, media pools, events, SSE) | `make race` |
| Desktop UI (`apps/desktop`) | `go run ./apps/desktop -headless -size <WxH> -scale <S> -data <tmp> -wrapper <addr> -theme dark\|light -shots <dir> [-submit <url>]` (or `-demo` if no wrapper is reachable) |
| Web console | `make console-e2e` |
| Docs | `go test ./tools/repocheck/` |
| Scripts, hooks, release tooling | `make node-test` |
| Decryption, wrapper guest, upgrades | `make temaridiff`, `make guestboot`, `make upgradecheck` |
| Dockerfile, dependencies | `make docker`, `make vuln` |

### UI reproduction & Before/After comparison

- Whenever reproducing or fixing a user-visible UI bug in `apps/desktop`, `apps/console`, or `apps/site`, capture **real Before screenshots on unmodified `origin/main`** first and **real After screenshots on your branch** — never substitute synthetic/fake placeholder artwork when reproducing real cover-art, contrast, or layout bugs if a live wrapper or real asset is available. For navigation, modal, or transition changes, capture the full round-trip (entry + common exit paths such as back button and `Escape`) and compare the returned state against the initial state for stray focus rings, scroll drift, or visual artifacts.
- For `apps/desktop` (native MyGO UI; rendering is cross-platform consistent aside from macOS sidebar vibrancy):
  - **Default to headless offscreen rendering** (`-headless -size <WxH> -scale <S> -shots <dir>`) with an isolated `-data` directory (plus `-wrapper <addr> -submit "<apple-music-url>"` when a wrapper is available). Headless mode drives the real backend and real artwork without opening a window, avoiding tiling window managers distorting aspect ratios or stealing focus.
  - **Match the reported bug image's aspect ratio and zoom**: pick `-size <WxH>` (and `-scale`, e.g., `1` or `2`) to match the bug screenshot's proportions/framing as closely as possible (default `1280x800` when no bug screenshot was provided), and keep Before/After shots at identical dimensions and zoom.
  - Use headed mode (omit `-headless`) only when investigating OS window-manager, native titlebar/traffic-lights, tray flyout, vibrancy, or compositor-specific bugs.
  - Clean up temporary `-data` and screenshot directories after uploading/inspecting.
- Present a side-by-side **Before | After** image comparison table in the PR's `## UI / Visual Evidence` section (or PR comment).
- When modifying desktop loading transitions, fades, or `c.Key(...)` on a transitioning container, in addition to settled Before/After screenshots, add a unit test with `PageMotion = true` sampling pixels mid-transition (~`60ms`) across both "placeholder -> ready" and "existing local data -> async enrichment" paths.

Say what you could not verify and why.

## Code review

Automated PR review rules live in [REVIEW.md](REVIEW.md).

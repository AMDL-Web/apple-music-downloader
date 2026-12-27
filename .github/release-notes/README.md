# Release Notes Guide

Curated release notes live in `.github/release-notes/<version>.md` (for example `v2.6.6.md`).
When that file is non-empty, `.github/scripts/render-release-notes.mjs` publishes it as the GitHub Release body, injects separate English (**Packages & Install**) and Simplified Chinese (**安装包与说明**) sections automatically (placed inside `## English` / `## 简体中文` when both headings exist, or appended cleanly separated at the bottom otherwise), and appends the full RC-style auto-generated commit changelog inside a collapsed `<details>` block at the bottom when `--base <prev>` is provided (marked with `<!-- amdl-auto-changelog -->`, truncated cleanly if needed to stay under GitHub's body limit). `inject-manifest-notes.mjs` and AMDL Desktop strip both the downloads tables and the auto-generated changelog block from `update-*.json` manifests so in-app update dialogs stay concise.

## Triggering a release

Choose the trigger path based on whether the release itself carries a real commit on `main`:

- **With real changes (e.g. curated stable release notes PR or a real fix/doc commit)**: land a maintainer commit on `main` whose first line matches `release: vX.Y.Z` (or `release: vX.Y.Z-rc.N`), or merge a PR with that exact title (both Squash and Merge commits are supported) to trigger `.github/workflows/main.yml` automatically.
- **No-change release / RC cut (default for RCs)**: **never push a `--allow-empty` commit to `main`** just to trigger a release. Dispatch `release.yml` directly on the target `main` commit instead:
  `gh workflow run release.yml --ref main -f version=vX.Y.Z-rc.N -f base_tag=vPrev`
- **Prep vs release**: keep prep-only commits/PRs prefixed with `docs(release): ...` so they never trigger a release early.
- **Notes policy guard**: stable auto-releases **require** a non-empty `.github/release-notes/<version>.md`; RC auto-releases **forbid** one (so the generated changelog is never accidentally replaced).
- **Optional trailers** (commit body or PR description when using `main.yml` auto-release; commit body overrides PR description):
  - `Release-Draft: true|false`
  - `Release-Base: vX.Y.Z`
  - `Release-Docker: auto|true|false`
  - `Release-Full-Matrix: auto|true|false`
  - `Release-Gates: auto|true|false`
- **Manual dispatch**: `gh workflow run release.yml --ref main ...` is the standard path for no-change RCs, explicitly curated RCs, one-off `notes` overrides, or re-runs.

## Continuous desktop updates

`main.yml` handles both push and manual release builds. `release.yml` keeps
the existing dispatch command. A normal push never creates a tag or GitHub
Release. When desktop code, embedded files or packaging inputs change, the
Linux runners build a signed Linux x86-64 archive and a signed, notarized
and stapled Apple Silicon app archive. Main skips installers and deltas.
Both packages and full CI on the same SHA must succeed before publication.

The version follows the latest published stable or RC ancestor. For example,
`v2.8.1` leads to `v2.8.2-main.763.g4da745a4`, while `v2.8.2-rc.1` leads to
`v2.8.2-rc.1.main.766.g560fe9bf`. The build number is the first-parent
commit count. Public releases advance Main using their existing signed
GitHub downloads. Draft assets and expedited RCs stay out of the desktop
Main feed. Only stable releases and numbered RCs can advance the Web and
desktop channels. If a new release overtakes an in-flight Main build, the
same commit is rebuilt and signed once against that release.

Deploy the official demo Worker with its `amdl.dev/updates/desktop/*` route
before enabling the feed. It uses the demo R2 bucket and existing Cloudflare
credentials. Set the repository variable `DESKTOP_MAIN_PUBLISH=false` to
pause new builds and promotions while retaining the last published update.
After rollout, check `https://amdl.dev/updates/desktop/main/update-darwin-arm64.json`
and `https://amdl.dev/updates/desktop/main/update-linux-amd64.json` for the
same version, then verify both signed downloads. The Web Demo and desktop
publishers have separate queues. Self-hosted Web Workers do not serve desktop
updates.

## Release candidates

Use the generated changelog by default. Both a non-empty version file and
the workflow's `notes` input **replace** it. A request to publish an RC is
not a request to write a summary. Use manual `workflow_dispatch` only when
the maintainer explicitly opts into curated RC notes. For a summary **plus**
a changelog, include the generated entries in the curated body.

From the exact source checkout with tags fetched, set `version` and `base`
to the intended RC and previous release tag. For the default RC matrix and
Docker settings, run this Bash preflight from the repository root.

```bash
set -euo pipefail
: "${version:?set the RC tag}" "${base:?set the previous tag}"
if [[ -s ".github/release-notes/$version.md" || -n "${notes:-}" ]]; then
  echo "A notes override would replace the generated RC changelog." >&2
  exit 1
fi
expected=$(node .github/scripts/render-release-notes.mjs --version "$version" \
  --base "$base" --prerelease true --docker true --full-desktop-matrix false)
printf '%s\n' "$expected"
```

Check the categories and entries. Only when authorized to release, dispatch `release.yml` directly on `main` (never push an empty commit just to cut an RC):

```bash
test "$(git rev-parse HEAD)" = "$(git ls-remote origin refs/heads/main | cut -f1)"
gh workflow run release.yml --ref main -f "version=$version" -f "base_tag=$base"
```

(Only when landing a real change alongside an RC—never `--allow-empty`—use a `release: $version` commit/PR on `main` with optional `Release-*` trailers.)

After publication, compare the public body, not just the artifacts, from the
same shell and checkout:

```bash
actual=$(gh release view "$version" --json body --jq .body)
diff -u <(printf '%s\n' "$expected") <(printf '%s\n' "$actual")
```

Investigate any difference before reporting success. For an explicitly
curated release compare against the rendered curated text instead.

## Pre-release and post-publish checks

CI already enforces build, cross-OS/WASM `vet`, `staticcheck`, `govulncheck`,
tests + `-race`, Console Playwright E2E, Windows OS tests, `make dist-check`,
and `make upgradecheck` (previous stable + latest RC server/embedded/hooks
migration). Manual release preparation focuses only on what CI cannot verify:

### Before dispatch

- **Dependencies & breaking notes**: confirm `go.mod` points to published
  `amcore-hiro-go` and `mygo` versions with no local overrides. When HTTP/RPC
  routes, config keys, defaults, or compatibility boundaries change, add a top
  **Before you upgrade / 升级前请注意** section to curated stable notes.
- **Change-scoped live smoke** (skip on pure UI/docs/packaging RCs):
  - *Download / media / SDK*: download 1 Hi-Res ALAC track and 1 Dolby Atmos
    track with an isolated real account and verify full `ffmpeg` decode; also
    run `AMDL_MEDIA_SAMPLES=<dir> make media-interop` when container layout,
    tagging, or lyrics changed.
  - *Built-in player / audio engine*: start one live online track and switch
    stream quality (including Dolby Atmos probing) without stalls or deadlocks.
  - *Standalone Web / WASM / Worker / Wisp*: boot the built `amdl-web` bundle
    locally to confirm dual-WASM worker startup and Wisp connectivity.
  - *Native codecs, renderer backend, or packaging*:
    cut an RC first and smoke-test the packaged artifacts on Windows and Linux
    before publishing stable.
- **Doc/site version examples**: only sync static docs or `apps/site` version
  references on minor releases (`v2.x.0`) or when features change; keep generic
  placeholders (`v2.x.y`) in static examples rather than churning patch numbers.

### After publishing a stable release

Verify all five external delivery channels before closing the release:

1. **GitHub Release**: public (`Latest`), body matches rendered notes, and all
   expected CLI/WASM/Web archives, 6-platform desktop installers, and signed
   `update-*.json` manifests are present.
2. **GHCR Docker images**: versioned and `latest` multi-arch tags published.
3. **Package managers**: `AMDL-Web/homebrew-tap` and `AMDL-Web/scoop-bucket`
   updated to the new version.
4. **Web Demo**: `https://demo.amdl.dev/?version=<version>` serves the new
   build cleanly.
5. **Issue callbacks**: `publish-release.yml`'s `issue_release_callback` job succeeded.

## Structured Format & Impact Levels

Every new curated stable release note (`.github/release-notes/<version>.md`) starts with YAML frontmatter declaring the release's impact level and optional bilingual one-line summary. `render-release-notes.mjs` strips the raw YAML block from the GitHub Release body, emits a machine-readable `<!-- amdl-release: {...} -->` header comment, and `inject-manifest-notes.mjs` embeds the structured notes (plus recent release history) into each signed `update-*.json` manifest so AMDL Desktop renders release notes in-app and enforces update policies.

### Impact levels (`level`)

| Level | Meaning | Desktop Updater Behavior |
| --- | --- | --- |
| `standard` | Routine features, improvements, and bug fixes without breaking changes. | Respects the user's **Download updates automatically** setting. |
| `important` | Major releases with automatic DB/config migrations or notable default changes worth reading. | Highlights upgrade notes in-app; still respects **Download updates automatically**. |
| `breaking` | Highest severity: breaking API/config/CLI/storage changes or incompatible upgrades. | **Overrides and disables automatic installation** (`auto_install: false`), surfaces a prominent breaking-update warning, and requires reviewing the release notes in-app before manually installing. |

Validation rules enforced by `make lint-release-notes` (PR CI `ci.yml`, `make verify-changed`, `tools/repocheck`, `render-release-notes.mjs`, and `auto-release.mjs` for every file newer than `v2.7.0`):

- YAML frontmatter is required with `level: standard | important | breaking` and concise bilingual `summary.en` (<= 240 chars, ideally <= 180 chars plain prose — rendered as the top social-preview lead on GitHub Releases) + `summary.zh-Hans` (<= 120 chars).
- Both `## English` and `## 简体中文` sections are required (in that order). Omit `# vX.Y.Z` at the top because GitHub Release title already displays `AMDL vX.Y.Z` (if present, `# vX.Y.Z` must match the filename version and is stripped automatically during rendering).
- **Strict canonical section whitelist**: every `###` subsection must be one of the 6 canonical headings below, in severity order, without duplicates, and aligned across EN and ZH (free-form thematic `###` headings are rejected so desktop classification stays deterministic).
- `level: breaking` forbids `auto_install: true` and requires non-empty `### Breaking Changes` + `### 破坏性改动`; any release note with a breaking section must declare `level: breaking`.
- `level: important` requires `### Upgrade & Migration` / `### 升级与迁移`, `### Security` / `### 安全更新`, or `auto_install: false`.
- No empty sections, hand-written `Packages & Install` tables, or leftover draft HTML comments / `TODO` / `TBD` / `FIXME` / `vX.Y.Z` placeholders.

### Authoring workflow (3 steps)

1. **Generate a commit-backed skeleton** instead of writing from scratch:
   ```bash
   make release-notes-draft VERSION=v2.8.0        # optional: BASE=v2.7.0
   ```
2. **Edit `.github/release-notes/v2.8.0.md`**: set accurate `level` and bilingual `summary`, group all user-facing changes strictly under the 6 canonical EN/ZH headings, and delete the draft checklist comment and empty sections.
3. **Validate locally before committing** (also gated automatically in PR CI and `tools/repocheck`):
   ```bash
   make lint-release-notes
   ```

### Canonical section hierarchy

Organize changes under these exact severity/change tiers (omit empty tiers); arbitrary thematic headings are disallowed for releases newer than `v2.7.0`:

- **English (`## English`)**: `### Breaking Changes` → `### Upgrade & Migration` → `### Security` → `### New Features` → `### Improvements` → `### Fixes`
- **Simplified Chinese (`## 简体中文`)**: `### 破坏性改动` → `### 升级与迁移` → `### 安全更新` → `### 新功能` → `### 优化与改进` → `### 问题修复`

```markdown
---
level: breaking # standard | important | breaking
summary:
  en: Concise plain-English release summary (ideally <= 180 chars for clean social preview cards).
  zh-Hans: 一句话概括本版本的核心变化。
---
[English](#english) · [简体中文](#简体中文) · [Full Changelog](https://github.com/AMDL-Web/apple-music-downloader/compare/v2.7.0...v2.8.0)

## English

### Breaking Changes

- **Change title:** What broke and what action users must take.

### Upgrade & Migration

- **SQLite / config migration:** Backup and rollback steps.

### New Features

- ...

### Improvements

- ...

### Fixes

- ...

---

## 简体中文

### 破坏性改动

- **改动标题：** 受影响行为以及用户需要采取的操作。

### 升级与迁移

- **数据库 / 配置迁移：** 自动备份与回退方式。

### 新功能

- ...

### 优化与改进

- ...

### 问题修复

- ...
```

## Writing Style

- **Clean social preview cards (OpenGraph)**: GitHub Releases are titled `AMDL vX.Y.Z` (so `<title>` / `og:title` renders as `Release AMDL vX.Y.Z`). `render-release-notes.mjs` strips any leading `# vX.Y.Z`, places `summary.en` as the very first paragraph above the quick-jump bar (so OpenGraph cards and chat previews show real release highlights instead of repeated titles or headings), and mirrors `summary.zh-Hans` under `## 简体中文` when no separate Chinese intro paragraph is written.
- **Bilingual by default**: write both **English** (`## English`) and **Simplified Chinese** (`## 简体中文`), separated by `---`, with a quick-jump & compare bar:
  `[English](#english) · [简体中文](#简体中文) · [Full Changelog](https://github.com/AMDL-Web/apple-music-downloader/compare/<prev>...<version>)`
- **User-first, tiered by impact**: lead with 1–2 plain sentences explaining what actually changes for someone using AMDL, then place every item in its proper tier (`Breaking Changes`, `Upgrade & Migration`, `Security`, `New Features`, `Improvements`, `Fixes`) instead of dumping commits or burying breaking changes inside prose.
- **Idiomatically written in both languages**: convey the same facts and upgrade notes in natural English and natural Chinese rather than literal word-for-word translation.
- **No boilerplate footer duplication**: omit the Packages & Install / Docker footer and raw commit dumps unless a release needs custom wording—`render-release-notes.mjs` injects the download tables and appends the collapsed auto-generated commit changelog automatically (and `inject-manifest-notes.mjs` strips both from desktop in-app manifests).
- **Optional drafting skeleton**: run `node .github/scripts/generate-changelog.js --tag vX.Y.Z --base vPrev --skeleton` to seed a new file with YAML frontmatter, tiered headings, grouped commits, and contributors.

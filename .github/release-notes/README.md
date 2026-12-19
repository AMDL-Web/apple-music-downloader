# Release Notes Guide

RCs (`vX.Y.Z-rc.N`) always generate a changelog from the commit range. Leave the workflow's `notes` field blank and skip the versioned Markdown file: neither overrides an RC changelog.

Curated stable release notes live in `.github/release-notes/<version>.md` (for example `v2.6.3.md`).
When that file is non-empty, `.github/scripts/render-release-notes.mjs` publishes it as the GitHub Release body and injects separate English (**Packages & Install**) and Simplified Chinese (**安装包与说明**) sections automatically (placed inside `## English` / `## 简体中文` when both headings exist, or appended cleanly separated at the bottom otherwise).

## Writing Style

- **Bilingual by default**: write both **English** (`## English`) and **Simplified Chinese** (`## 简体中文`), separated by `---`, with a top quick-jump & compare bar:
  `[English](#english) · [简体中文](#简体中文) · [Full Changelog](https://github.com/AMDL-Web/apple-music-downloader/compare/<prev>...<version>)`
- **User-first, not commit-dump**: lead with 1–2 plain sentences explaining what actually changes for someone using AMDL. Group related PRs into a coherent theme instead of reciting every commit or internal CI tweak.
- **Idiomatically written in both languages**: convey the same facts and upgrade notes in natural English and natural Chinese rather than literal word-for-word translation.
- **No boilerplate footer duplication**: omit the Packages & Install / Docker footer unless a release needs custom wording—`render-release-notes.mjs` injects it automatically.
- **Optional drafting skeleton**: run `node .github/scripts/generate-changelog.js --tag vX.Y.Z --base vPrev --skeleton` to seed a new file with grouped commits and contributors.

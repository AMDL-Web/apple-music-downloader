# Release Notes Guide

Curated release notes live in `.github/release-notes/<version>.md` (for example `v2.2.0-rc.1.md`).
When that file is non-empty, `.github/scripts/render-release-notes.mjs` publishes it as the GitHub Release body and injects separate English (**Packages & Install**) and Simplified Chinese (**安装包与说明**) sections automatically (placed inside `## English` / `## 简体中文` when both headings exist, or appended cleanly separated at the bottom otherwise).

## Release candidates

Use the generated changelog by default. Both a non-empty version file and
the workflow's `notes` input **replace** it. A request to publish an RC is
not a request to write a summary. Use either override only when the maintainer
opts into curated notes. For a summary **plus** a changelog, include the
generated entries in the curated body.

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
dispatch=(workflow run release.yml --ref main -f "version=$version" -f "base_tag=$base")
expected=$(node .github/scripts/render-release-notes.mjs --version "$version" \
  --base "$base" --prerelease true --docker true --full-desktop-matrix false)
printf '%s\n' "$expected"
```

Check the categories and entries. Only when authorized to release, dispatch
the prepared arguments without adding a `notes` input:

```bash
test "$(git rev-parse HEAD)" = "$(git ls-remote origin refs/heads/main | cut -f1)"
gh "${dispatch[@]}"
```

After publication, compare the public body, not just the artifacts, from the
same shell and checkout:

```bash
actual=$(gh release view "$version" --json body --jq .body)
diff -u <(printf '%s\n' "$expected") <(printf '%s\n' "$actual")
```

Investigate any difference before reporting success. For an explicitly
curated release compare against the rendered curated text instead.

## Writing Style

- **Bilingual by default**: write both **English** (`## English`) and **Simplified Chinese** (`## 简体中文`), separated by `---`, with a top quick-jump & compare bar:
  `[English](#english) · [简体中文](#简体中文) · [Full Changelog](https://github.com/AMDL-Web/apple-music-downloader/compare/<prev>...<version>)`
- **User-first, not commit-dump**: lead with 1–2 plain sentences explaining what actually changes for someone using AMDL. Group related PRs into a coherent theme instead of reciting every commit or internal CI tweak.
- **Idiomatically written in both languages**: convey the same facts and upgrade notes in natural English and natural Chinese rather than literal word-for-word translation.
- **No boilerplate footer duplication**: omit the Packages & Install / Docker footer unless a release needs custom wording—`render-release-notes.mjs` injects it automatically.
- **Optional drafting skeleton**: run `node .github/scripts/generate-changelog.js --tag vX.Y.Z --base vPrev --skeleton` to seed a new file with grouped commits and contributors.

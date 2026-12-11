# Packaging

Package-manager definitions for the `amdl` binary that every GitHub release
attaches (`make dist`):

- `amdl.rb.tmpl`: the Homebrew formula, for macOS and Linux.
- `amdl.json.tmpl`: the Scoop manifest, for Windows.

Both install the standalone pure-Go binary with no external media tool
dependencies. For each release the `binaries` job in `.github/workflows/release.yml`
renders them with `render.mjs` from the release's `SHA256SUMS` and attaches
`amdl.rb` and `amdl.json` to the release next to the archives.

## The tap and the bucket

Users install from two public repositories under `AMDL-Web`:

| Repository | Holds | Users run |
| --- | --- | --- |
| [`AMDL-Web/homebrew-tap`](https://github.com/AMDL-Web/homebrew-tap) | `Formula/amdl.rb` | `brew install amdl-web/tap/amdl` |
| [`AMDL-Web/scoop-bucket`](https://github.com/AMDL-Web/scoop-bucket) | `bucket/amdl.json` | `scoop bucket add amdl https://github.com/AMDL-Web/scoop-bucket` then `scoop install amdl/amdl` |

`homebrew-tap/README.md` and `scoop-bucket/README.md` here are their READMEs.

The `packaging` job in `.github/workflows/release.yml` copies the rendered files
into both repositories on every stable (non-draft, non-prerelease) release when
the repository variable `PACKAGING_PUBLISH` is set to `true`:

1. Both public repositories exist under `AMDL-Web`, initialized with the READMEs
   from this directory.
2. The workflow mints a short-lived `lyjw131[bot]` GitHub App installation token
   (`secrets.BOT_PRIVATE_KEY`) scoped strictly to `contents: write` on
   `AMDL-Web/homebrew-tap` and `AMDL-Web/scoop-bucket` — no long-lived PAT is
   required.
3. The repository variable `PACKAGING_PUBLISH` is set to `true` (removing it or
   setting another value pauses automatic pushes while releases still attach
   `amdl.rb` and `amdl.json`).

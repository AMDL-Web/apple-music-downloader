# amdl

- Single-user, intentionally unauthenticated HTTP/SSE backend (`internal/api/doc.go`); do not add auth or report missing auth.
- Land changes via DCO-signed PRs (`git commit -s`) from `origin/main` following `.github/pull_request_template.md`; run `make verify-changed` locally, and use `<!-- no-visual-change: <reason> -->` for non-visual edits in UI paths.
- Confirm with the maintainer before migrating a real DB, cutting an `amdl` release, or deleting remote resources.
- **Authoritative Apple metadata only** (`internal/applemusic/doc.go`): never infer release types or persisted audio tags from title suffixes, track counts, or fabricated defaults (e.g. `Album`); verify official Apple Music field definitions (`isSingle` means a single-track album, not a release type) and omit or escalate when unavailable.
- **No third-party metadata in core**: keep external lookups (e.g. MusicBrainz, Discogs) and custom tagging rules out of core, even as opt-in fallbacks; direct users to `exec` hooks in [`configs/hooks.example.yaml`](configs/hooks.example.yaml) and extend the generic hook payload if needed.
- **`github.com/SyngUp/amcore-hiro-go` (and its `player` submodule)** is the single source of truth for Apple Music protocol, DRM, HLS, lyrics, AMP API, `amsdk`, MP4/fMP4 repair, playback/probing, audio engine/queue, activity reporting, and wrapper state machines:
  - Keep `amdl` strictly to host bridging, typed RPC glue, UI, and thin adapter tests—never duplicate, fork, or unilaterally retire those state machines or their tests here. Inspect `amcore-hiro-go/AGENTS.md` and land/retire cohesive APIs upstream directly, tag a semver release, and bump `go.mod` (pausing only for uncoordinated downstream breaks); use an untracked `GOWORK` file for simultaneous local edits.
- **`mygo` fork**: `github.com/egoist/mygo` is replaced by `LYJW131/mygo` (`feat/scene-snapshot`); sync/rebase and push the fork before bumping `require` and `replace` in `go.mod`.
- **Releases**: follow [`.github/release-notes/README.md`](.github/release-notes/README.md) (default auto-release via `release: vX.Y.Z[-rc.N]` on `main`, generated RC changelogs, change-scoped live smoke/post-publish checks; author stable notes `> v2.7.0` via `make release-notes-draft VERSION=vX.Y.Z` → fill YAML frontmatter `level: standard | important | breaking` and strictly the 6 canonical EN/ZH headings → `make lint-release-notes`).

## Testing & UI Craft

- Start new tests from the [closest working example](CONTRIBUTING.md#test-examples); every `fix:` PR needs a minimal failing-before-fix regression test, and new Go tests default to `t.Parallel()` with low-cap saturation bounds and `-race` coverage on shared pools/goroutines.
- **No low-signal boilerplate tests**: skip pure UI-copy assertions, constant/struct-literal mirrors, mock-echo plumbing, and brittle `AllocsPerRun` checks.
- **Desktop-only visual evidence by default**: phone layouts in `apps/desktop` are minimum-compatibility only; present desktop screenshots only for visual sign-off and PRs unless the change is phone-unique.
- **UI copy & geometry stability**: keep explanatory copy in `apps/desktop` and `apps/console` concise, non-redundant, and single-line at `1280` DIP across all 4 locales; keep state transitions zero-jitter (`buttonRooms` / `Button room={...}`, `a.revealMotion()`) and nested capsules concentric.
- **Media container/tag/lyrics changes**: verify against primary specs or upstream taggers (ISO 14496-12, QuickTime, RFC 9639, TagLib, Mutagen, FFmpeg) and run `make media-interop` for bidirectional third-party roundtrips (see [`docs/media-compatibility.md`](docs/media-compatibility.md)).

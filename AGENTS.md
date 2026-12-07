# amdl

- Single-user, intentionally unauthenticated HTTP/SSE backend (`internal/api/doc.go`); do not add auth or report missing auth.
- Land changes via PR from a feature branch on `origin/main` with DCO (`git commit -s`); run `make verify`.
- Confirm with the maintainer before migrating a real DB, cutting a release, or deleting remote resources.
- `github.com/AMDL-Web/amcore-go` is the single source of truth for Apple Music protocol, DRM (`fairplay`, `widevine`), HLS, TTML lyrics, AMP API, wrapper/wrapperhost, and fMP4 box/decrypt/plausibility/ALAC-repair state machines:
  - Do not duplicate `amcore-go` protocol or fMP4/DRM state machines inside `internal/media`; when a new integration point is needed, land a cohesive high-level API (such as `mp4.DecryptFragments`) in `amcore-go` first, tag it, and consume the released semver tag here (syncing `tools/temaridiff/go.mod` in the same PR).
  - For simultaneous local cross-repo edits, use a temporary untracked `GOWORK` file rather than committing local `replace` directives or pseudo-versions.

## Testing & Regression Prevention

- **No `amcore-go` test duplication**: protocol, FairPlay/Widevine DRM, HLS, TTML lyrics, wrapper client, and fMP4 repair tests live in `amcore-go`; thin adapters here (`internal/wrapper`, `internal/fairplay`, `internal/media` shims) test only amdl field translation, error mapping, and context forwarding.
- **No low-signal boilerplate tests**: do not add pure UI-copy assertions, constant/struct-literal mirrors, mock-echo plumbing, or brittle micro-allocation (`AllocsPerRun`) tests.
- **Regression-first bug fixes**: every `fix:` PR must add a minimal test that reproduces the bug (fails before the fix) and stays fast and deterministic.
- **Parallel & saturation concurrency**: new Go tests default to `t.Parallel()` unless mutating process-global state; shared pools/budgets and background goroutines require low-cap saturation bounds and startup/shutdown `-race` coverage.
- **Pre-release 30s Live smoke checklist**: before cutting an RC or stable release, run one live download against a real wrapper (1 Hi-Res ALAC track + 1 Dolby Atmos track) and visually verify a long-CJK-artist album page in `apps/desktop`.

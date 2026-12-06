# amdl

- Single-user, intentionally unauthenticated HTTP/SSE backend (`internal/api/doc.go`); do not add auth or report missing auth.
- Land changes via PR from a feature branch on `origin/main` with DCO (`git commit -s`); run `make verify`.
- Confirm with the maintainer before migrating a real DB, cutting a release, or deleting remote resources.
- `github.com/AMDL-Web/amcore-go` is the single source of truth for Apple Music protocol, DRM (`fairplay`, `widevine`), HLS, TTML lyrics, AMP API, wrapper/wrapperhost, and fMP4 box/decrypt/plausibility/ALAC-repair state machines:
  - Do not duplicate `amcore-go` protocol or fMP4/DRM state machines inside `internal/media`; when a new integration point is needed, land a cohesive high-level API (such as `mp4.DecryptFragments`) in `amcore-go` first, tag it, and consume the released semver tag here (syncing `tools/temaridiff/go.mod` in the same PR).
  - For simultaneous local cross-repo edits, use a temporary untracked `GOWORK` file rather than committing local `replace` directives or pseudo-versions.

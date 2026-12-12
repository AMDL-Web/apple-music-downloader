# amdl

- Single-user, intentionally unauthenticated HTTP/SSE backend (`internal/api/doc.go`); do not add auth or report missing auth.
- Land changes via PR from a feature branch on `origin/main` with DCO (`git commit -s`); run `make verify`.
- Confirm with the maintainer before migrating a real DB, cutting a release, or deleting remote resources.
- `github.com/SyngUp/amcore-hiro-go` is the single source of truth for Apple Music protocol, DRM (`fairplay`, `widevine`), HLS, TTML lyrics, AMP API, wrapper/wrapperhost, and fMP4 box/decrypt/plausibility/ALAC-repair state machines:
  - Do not duplicate `amcore-hiro-go` protocol or fMP4/DRM state machines inside `internal/media`; when a new integration point is needed, land a cohesive high-level API (such as `mp4.DecryptFragments`) in `amcore-hiro-go` first, tag it, and consume the released semver tag here.
  - For simultaneous local cross-repo edits, use a temporary untracked `GOWORK` file rather than committing local `replace` directives or pseudo-versions.
- `github.com/egoist/mygo` is currently consumed via a `replace` directive pointing at our fork `github.com/LYJW131/mygo` (`feat/scene-snapshot`, carrying `ui.Context.Snapshot` / `SnapshotNext` / `OverlayUnrecorded` for native vector motion replay):
  - When upgrading `mygo` in `amdl`, first sync/rebase `LYJW131/mygo` onto the target upstream `egoist/mygo` release (preserving or dropping any fork patches once upstreamed), push the updated fork branch, and then bump both the `require` version and the `replace` revision in `go.mod`.

## Testing & Regression Prevention

- **No `amcore-hiro-go` test duplication**: protocol, FairPlay/Widevine DRM, HLS, TTML lyrics, account/store provisioning, and fMP4 repair tests live in `amcore-hiro-go`; thin adapters here (`internal/wrapper`, `internal/media` shims) test only amdl field translation, error mapping, and context forwarding.
- **No low-signal boilerplate tests**: do not add pure UI-copy assertions, constant/struct-literal mirrors, mock-echo plumbing, or brittle micro-allocation (`AllocsPerRun`) tests.
- **Single-line, non-redundant explanatory UI copy**: every explanatory text in `apps/desktop` and `apps/console` (subtitles, diagram captions, impact/fact bodies, setting help lines, inline warnings, dialog explanations) must stay concise, avoid repeating its own title or adjacent steps/controls, and fit on **one line** at standard desktop width (`1280` DIP) across all 4 locales (`en`, `zh-Hans`, `zh-Hant`, `ja`), enforced by `TestExplanatoryTextSingleLine` in `apps/desktop/internal/ui/explanatory_single_line_test.go`.
- **Zero-jitter state transitions**: avoid vertical or horizontal micro-jitter when interactive controls or status slots switch states (e.g., scanning/ready/busy/notice/button-to-pill). Lock slot heights or reserve placeholder tracks, pass all state labels to `buttonRooms` (Desktop) or `Button room={...}` (Console) so widths stay symmetric across locales, and wrap conditional in-flow notices/errors in `a.revealMotion()`, enforced by `apps/desktop/internal/ui/geometry_stability_test.go`.
- **Regression-first bug fixes**: every `fix:` PR must add a minimal test that reproduces the bug (fails before the fix) and stays fast and deterministic.
- **Parallel & saturation concurrency**: new Go tests default to `t.Parallel()` unless mutating process-global state; shared pools/budgets and background goroutines require low-cap saturation bounds and startup/shutdown `-race` coverage.
- **Pre-release 30s Live smoke checklist**: before cutting an RC or stable release, run one live download against a real wrapper (1 Hi-Res ALAC track + 1 Dolby Atmos track) and visually verify a long-CJK-artist album page in `apps/desktop`.

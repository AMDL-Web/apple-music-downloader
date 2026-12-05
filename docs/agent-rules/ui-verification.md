# UI Reproduction and Visual Evidence

Rules for reproducing and verifying user-visible UI changes in `apps/desktop`,
`apps/console`, `apps/site`, and backend catalogs rendered dynamically by them.

## Backend-driven UI surfaces & dynamic grids

- Treat changes to backend data sources rendered dynamically by UI surfaces —
  such as hook presets (`internal/hookpreset`), settings options/schemas, status
  domains, or filter tabs — as **user-visible UI changes**, even when no file
  under `apps/desktop/` or `apps/console/` is edited.
- Never skip visual verification on the assumption that "the frontend renders it
  dynamically". Render and inspect **every consuming surface** (both
  `apps/desktop` and `apps/console`, including empty states and add/edit
  dialogs) with Before/After screenshots.
- For multi-column button or card grids fed by dynamic lists, verify row balance
  against the live item count across full-page and constrained modal/compact
  widths: avoid leaving a lone trailing item when a balanced column count fits
  (e.g., `2+2` instead of `3+1` for 4 items, full width for 1 item), keep
  `apps/desktop` and `apps/console` layout behavior aligned, and cover the grid
  layout with unit tests.

## Before / After screenshots

- Capture **real Before screenshots on unmodified `origin/main`** first and
  **real After screenshots on your branch** — never substitute synthetic/fake
  placeholder artwork when reproducing real cover-art, contrast, or layout bugs
  if a live wrapper or real asset is available.
- For navigation, modal, or transition changes, capture the full round-trip
  (entry + common exit paths such as back button and `Escape`) and compare the
  returned state against the initial state for stray focus rings, scroll drift,
  or visual artifacts.
- Present a side-by-side **Before | After** image comparison table in the PR's
  `## UI / Visual Evidence` section (or PR comment).

## Desktop (`apps/desktop`) headless capture

`apps/desktop` uses native MyGO UI; rendering is cross-platform consistent aside
from macOS sidebar vibrancy.

- **Default to headless offscreen rendering** (`-headless -size <WxH> -scale <S> -shots <dir>`)
  with an isolated `-data` directory (plus `-wrapper <addr> -submit "<apple-music-url>"`
  when a wrapper is available). Headless mode drives the real backend and real
  artwork without opening a window, avoiding tiling window managers distorting
  aspect ratios or stealing focus.
- **Match the reported bug image's aspect ratio and zoom**: pick `-size <WxH>`
  (and `-scale`, e.g., `1` or `2`) to match the bug screenshot's
  proportions/framing as closely as possible (default `1280x800` when no bug
  screenshot was provided), and keep Before/After shots at identical dimensions
  and zoom.
- Use headed mode (omit `-headless`) only when investigating OS window-manager,
  native titlebar/traffic-lights, tray flyout, vibrancy, or compositor-specific
  bugs.
- Clean up temporary `-data` and screenshot directories after
  uploading/inspecting.

## Transition & flicker regression tests

- When modifying desktop loading transitions, fades, backdrops, or `c.Key(...)`
  on a transitioning container, in addition to settled Before/After screenshots,
  add pixel-sampling tests with `PageMotion = true` covering:
  - **Real flight entry points** (using `openingFrom(...)` / real tile clicks,
    not bypassing `growSurface` or morph flights) and **mid-flight async
    arrivals** (~`220–240ms`, while `f.moving` is still true), not only settled
    `Advance(800ms)` arrivals;
  - Both "placeholder -> ready" and "existing local data -> async enrichment"
    paths (`~60–96ms` mid-transition sampling), plus round-trip Back;
  - **Backdrop pixel checks** with `FlatBackdrop = false` on sampled frames so
    late-arriving palettes cannot snap on frame 1 or jump across the
    flight-to-rest boundary.
- Mechanical CI gates enforced by `make verify`:
  - `apps/desktop/internal/ui/transition_gate_test.go`
    (`TestTransitionGateAlbumOpenMidFlightMatrix`) tests every production
    flight-source prefix mid-flight;
  - `tools/repocheck/desktop_test.go` AST-checks that every `openingFrom` /
    `flySource` prefix is covered in `transitionGateCoveredPrefixes`, that
    `widgets.Backdrop.Show` keeps a single stable `"backdrop"` host key with
    unconditional `AnimateColor`, and that album swap fades gate via
    `pageCanSwapFade()` instead of raw `fly.moving`;
  - `make vet` runs `go tool mygo vet ./apps/desktop`.

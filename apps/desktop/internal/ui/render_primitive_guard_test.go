package ui

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestRenderPrimitiveAllowlist audits every high-cost rendering primitive in
// apps/desktop/internal/ui and apps/desktop/internal/widgets that can trigger
// offscreen FBOs, multi-pass blurs, backdrop captures, or CPU clip masks:
//
//   - Element.Blur / style.Blur (Gaussian blur offscreen FBO + effectState)
//   - Element.Mask (CPU raster.ClipMask on scroll containers -> 0 allowed!)
//   - Element.Material (Liquid Glass backdrop capture + 2-pass blur)
//   - Element.Effect (non-nil offscreen ColorEffect / shader layer)
//   - Element.Cache (retained offscreen bitmap FBO)
//   - fadeEdges (non-solid scroll edgeFade offscreen FBO)
//   - MustCompileBackdrop (backdrop-sampling fragment shader)
//
// Any new site must be explicitly audited for solid vs wallpaper branches and
// js/wasm degradation before updating the allowlist below. Pure AST scan (<10ms).
func TestRenderPrimitiveAllowlist(t *testing.T) {
	t.Parallel()

	type siteKey struct {
		file string
		kind string
	}

	// Exhaustive allowlist of audited high-cost primitive call sites.
	// Solid/wallpaper and js/wasm policies are documented per entry.
	allowed := map[siteKey]int{
		// --- Element.Mask (NEVER use on ScrollView: causes 6-23MB CPU clipTexture!) ---
		{"ui/player_quality.go", "Element.Mask"}: 1, // tiny gold Hi-Res/Atmos badge text leaf shimmer (single clip -> GPU linear clip, not ScrollView)

		// --- Element.Blur (100% of all 23 sites guarded by runtime.GOOS != "js") ---
		{"ui/artist_flight.go", "Element.Blur"}:  2, // guarded runtime.GOOS != "js"
		{"ui/flight.go", "Element.Blur"}:         2, // guarded runtime.GOOS != "js"
		{"ui/flight_grow.go", "Element.Blur"}:    1, // guarded runtime.GOOS != "js"
		{"ui/flight_parts.go", "Element.Blur"}:   4, // guarded runtime.GOOS != "js"
		{"ui/flight_text.go", "Element.Blur"}:    3, // guarded runtime.GOOS != "js"
		{"ui/hero.go", "Element.Blur"}:           1, // guarded runtime.GOOS != "js"
		{"ui/player.go", "Element.Blur"}:         1, // guarded runtime.GOOS != "js" (cover play icon shadow)
		{"ui/player_deck.go", "Element.Blur"}:    1, // guarded runtime.GOOS != "js"
		{"ui/player_lyrics.go", "Element.Blur"}:  3, // all 3 guarded runtime.GOOS != "js" (skeleton, inactive line, halo)
		{"ui/player_motion.go", "Element.Blur"}:  2, // both guarded runtime.GOOS != "js" (pane switch, deckPartBlur)
		{"ui/player_spatial.go", "Element.Blur"}: 2, // both guarded runtime.GOOS != "js" (canvas, promptOverlay)
		{"ui/screens.go", "Element.Blur"}:        1, // guarded runtime.GOOS != "js" (underScreen flight blur)

		// --- style.Blur (all guarded by searchSwitchBlur==0 or runtime.GOOS != "js") ---
		{"ui/queue.go", "style.Blur"}:         2, // queue-depart ghost: Blur(0) enter + departBlur (0 on js / wallpaper)
		{"ui/queueorder.go", "style.Blur"}:    1, // guarded runtime.GOOS != "js"
		{"ui/switch_motion.go", "style.Blur"}: 4, // uses searchSwitchBlur (0 on js); stageBlurOutMotion short-circuits on js

		// --- Element.Material (Liquid Glass backdrop capture + blur) ---
		{"ui/home_links.go", "Element.Material"}:     1, // floating omnibox download dock (1 instance when links queued)
		{"ui/home_tiles.go", "Element.Material"}:     2, // compact tile qualityHint pill & corner glass markLook
		{"ui/layout_mode.go", "Element.Material"}:    1, // floating phone Liquid Glass bottom tab capsule (LayoutPhone only, 1 compact 60 DIP bar)
		{"ui/player_bar.go", "Element.Material"}:     1, // floating phone Liquid Glass mini player capsule (LayoutPhone active playback only, 1 compact 56 DIP pill)
		{"ui/player_quality.go", "Element.Material"}: 1, // deckPopoverSurface: guarded runtime.GOOS != "js" (frosted surface on js)
		{"ui/settings.go", "Element.Material"}:       1, // floating pending-restart bar (rare, 1 instance)

		// --- Element.Effect (non-nil offscreen ColorEffect / shader layer) ---
		{"ui/flight_clip.go", "Element.Effect"}:   1, // coverClip shader during active cover flight only
		{"ui/player_lyrics.go", "Element.Effect"}: 1, // lyrics edgeFade over animated albumLight backdrop (not solid ground)
		{"ui/scroll.go", "Element.Effect"}:        3, // glassSurface (wallpaper only), wallpaperScrimSurface (wallpaper only), scrollEffect (wallpaperGlass or non-solid edgeFade; skipped on js flights)
		{"widgets/cover.go", "Element.Effect"}:    1, // host-supplied coverClip pass-through

		// --- Element.Cache (retained GPU offscreen bitmap) ---
		{"ui/player_motion.go", "Element.Cache"}: 1, // queuePane ClearType consistency at rest
		{"ui/wallpaper.go", "Element.Cache"}:     2, // settled blurred wallpaper only (fades draw direct float32 shader)
		{"widgets/backdrop.go", "Element.Cache"}: 2, // static opaque radial glow layer (invalidated only on palette change)

		// --- fadeEdges / scrollArea / scrollPane (non-solid scroll FBO audit) ---
		{"ui/player_queue.go", "fadeEdges"}: 1, // miniQueue over translucent sidebar card (tiny 180px height)
		{"ui/home.go", "scrollArea"}:        2, // home-body links/too-long (edgeFade skipped on js flights)
		{"ui/home_search.go", "scrollArea"}: 2, // home-body search & home-artist (edgeFade skipped on js flights)
		{"ui/settings.go", "scrollArea"}:    2, // phone Settings index & drill-down detail scroll views (LayoutPhone only; desktop keeps scrollPane)
		{"ui/settings.go", "scrollPane"}:    1, // settings uses solidScrollEdgeFade on solid themes, wallpaperGlass on wallpaper themes

		// --- MustCompileBackdrop (backdrop-sampling fragment shaders) ---
		{"ui/player_backdrop.go", "MustCompileBackdrop"}: 1, // albumLight (30fps capped on GPU/Wasm, static in Spatial)
		{"ui/scroll.go", "MustCompileBackdrop"}:          1, // wallpaperGlass (float32 dithered composite on wallpaper themes only)
		{"ui/wallpaper.go", "MustCompileBackdrop"}:       1, // wallpaperDim (sharp wallpaper veil on wallpaper themes only)
		{"widgets/glow.go", "MustCompileBackdrop"}:       2, // glowOverBackdrop & feather (wallpaper ambient glow)
		{"widgets/prism_glow.go", "MustCompileBackdrop"}: 1, // setup wizard prism backdrop (one-time onboarding)
		{"widgets/shadow.go", "MustCompileBackdrop"}:     1, // softShadowBackdrop (wallpaper/radial-glow only; solid themes use 0-FBO softShadowSolid)
	}

	dirs := []struct {
		prefix string
		path   string
	}{
		{"ui", "."},
		{"widgets", filepath.Join("..", "widgets")},
	}

	found := map[siteKey]int{}
	fset := token.NewFileSet()

	for _, d := range dirs {
		entries, err := os.ReadDir(d.path)
		if err != nil {
			t.Fatalf("read %s: %v", d.path, err)
		}
		for _, ent := range entries {
			name := ent.Name()
			if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			full := filepath.Join(d.path, name)
			file, err := parser.ParseFile(fset, full, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", full, err)
			}
			rel := d.prefix + "/" + name
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					if ident, ok := call.Fun.(*ast.Ident); ok && ident.Name == "MustCompileBackdrop" {
						found[siteKey{rel, "MustCompileBackdrop"}]++
					}
					return true
				}
				recvName := ""
				if id, ok := sel.X.(*ast.Ident); ok {
					recvName = id.Name
				}
				switch sel.Sel.Name {
				case "Blur":
					if recvName == "style" || recvName == "s" || recvName == "mygostyle" {
						found[siteKey{rel, "style.Blur"}]++
					} else {
						found[siteKey{rel, "Element.Blur"}]++
					}
				case "Mask":
					found[siteKey{rel, "Element.Mask"}]++
				case "Material":
					found[siteKey{rel, "Element.Material"}]++
				case "Cache":
					if len(call.Args) == 0 {
						found[siteKey{rel, "Element.Cache"}]++
					}
				case "Effect":
					if recvName == "ui" {
						return true // reactive ui.Effect(fn), not a render layer
					}
					// Ignore el.Effect(nil) teardown calls.
					if len(call.Args) == 1 {
						if id, ok := call.Args[0].(*ast.Ident); ok && id.Name == "nil" {
							return true
						}
					}
					// Only count Element.Effect(...) (not shader.Effect(opts) builders inside Element.Effect).
					if len(call.Args) == 1 {
						if inner, ok := call.Args[0].(*ast.CallExpr); ok {
							if isel, ok := inner.Fun.(*ast.SelectorExpr); ok && isel.Sel.Name == "Effect" {
								found[siteKey{rel, "Element.Effect"}]++
								return false // don't double-count the inner shader.Effect(...)
							}
						}
						found[siteKey{rel, "Element.Effect"}]++
					}
				case "fadeEdges":
					found[siteKey{rel, "fadeEdges"}]++
				case "scrollArea":
					found[siteKey{rel, "scrollArea"}]++
				case "scrollPane":
					if rel != "ui/scroll.go" {
						found[siteKey{rel, "scrollPane"}]++
					}
				case "MustCompileBackdrop":
					found[siteKey{rel, "MustCompileBackdrop"}]++
				}
				return true
			})
		}
	}

	var diffs []string
	seen := map[siteKey]bool{}
	for k, got := range found {
		seen[k] = true
		want := allowed[k]
		if got != want {
			diffs = append(diffs, fmt.Sprintf("  %s [%s]: found %d, allowlist %d", k.file, k.kind, got, want))
		}
	}
	for k, want := range allowed {
		if !seen[k] && want > 0 {
			diffs = append(diffs, fmt.Sprintf("  %s [%s]: found 0, allowlist %d (stale entry)", k.file, k.kind, want))
		}
	}
	if len(diffs) > 0 {
		sort.Strings(diffs)
		t.Fatalf("render primitive allowlist drift detected (audit solid/wallpaper & js/wasm impact before updating render_primitive_guard_test.go):\n%s", strings.Join(diffs, "\n"))
	}
}

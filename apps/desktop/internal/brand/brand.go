// Package brand holds AMDL's official five-mark icon assets (light Apple
// Ceramic and dark Anodized Matte) and five-color MyGO!!!!! spectrum palette,
// used across runtime Dock/taskbar icon switching, in-app hero marks, tray
// icons, and the ambient prism backdrop.
package brand

import (
	_ "embed"
	"sync"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

//go:embed assets/dock-light.png
var dockLightPNG []byte

//go:embed assets/dock-dark.png
var dockDarkPNG []byte

//go:embed assets/mark-light.png
var markLightPNG []byte

//go:embed assets/mark-dark.png
var markDarkPNG []byte

// Five vivid MyGO!!!!! member colors in Tomori-centered order:
// Anon (rose) · Soyo (amber) · Tomori (sky blue, center) · Rana (emerald) · Taki (violet).
var (
	// Dark-surface vivid spectrum (used in ambient prism glow and dark-ground UI).
	IconRose   = s.Hex("#ff4d79")
	IconAmber  = s.Hex("#ffc71a")
	IconSky    = s.Hex("#26c2ff")
	IconMint   = s.Hex("#2ae37b")
	IconIndigo = s.Hex("#8d80ff")

	// Light-surface vivid spectrum (calibrated for crisp contrast on white ceramic).
	LightRose   = s.Hex("#ff3b6b")
	LightAmber  = s.Hex("#ffb000")
	LightSky    = s.Hex("#00a6ff")
	LightMint   = s.Hex("#12c964")
	LightIndigo = s.Hex("#7a6bff")
)

// DockIcon returns the runtime application icon PNG for goos in light or dark
// mode. macOS uses the Apple HIG padded 512×512 canvas matching the static
// .icns proportions; Windows and Linux use the full-bleed 256×256 tile.
func DockIcon(goos string, dark bool) []byte {
	if goos == "darwin" {
		if dark {
			return dockDarkPNG
		}
		return dockLightPNG
	}
	return MarkPNG(dark)
}

// MarkPNG returns the full-bleed 256×256 squircle PNG for light or dark mode.
func MarkPNG(dark bool) []byte {
	if dark {
		return markDarkPNG
	}
	return markLightPNG
}

var (
	markLightOnce sync.Once
	markLightSrc  ui.ImageSource
	markDarkOnce  sync.Once
	markDarkSrc   ui.ImageSource
)

// MarkImage returns the lazily decoded ui.ImageSource for AMDL's full-bleed
// light or dark app mark, ready for crisp HiDPI rendering in MyGo views.
func MarkImage(dark bool) ui.ImageSource {
	if dark {
		markDarkOnce.Do(func() {
			markDarkSrc, _ = ui.DecodeImage(markDarkPNG)
		})
		return markDarkSrc
	}
	markLightOnce.Do(func() {
		markLightSrc, _ = ui.DecodeImage(markLightPNG)
	})
	return markLightSrc
}

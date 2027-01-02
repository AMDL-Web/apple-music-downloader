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

//go:embed assets/wordmark-1-light.png
var wordmark1LightPNG []byte

//go:embed assets/wordmark-1-dark.png
var wordmark1DarkPNG []byte

//go:embed assets/wordmark-2-light.png
var wordmark2LightPNG []byte

//go:embed assets/wordmark-2-dark.png
var wordmark2DarkPNG []byte

//go:embed assets/wordmark-3-light.png
var wordmark3LightPNG []byte

//go:embed assets/wordmark-3-dark.png
var wordmark3DarkPNG []byte

//go:embed assets/wordmark-4-light.png
var wordmark4LightPNG []byte

//go:embed assets/wordmark-4-dark.png
var wordmark4DarkPNG []byte

//go:embed assets/wordmark-5-light.png
var wordmark5LightPNG []byte

//go:embed assets/wordmark-5-dark.png
var wordmark5DarkPNG []byte

//go:embed assets/wordmark-6-light.png
var wordmark6LightPNG []byte

//go:embed assets/wordmark-6-dark.png
var wordmark6DarkPNG []byte

// Homepage AMDL!!!!! wordmark catalog constants.
const (
	// WordmarkCount is the number of selectable AMDL!!!!! wordmark styles.
	WordmarkCount = 6
	// DefaultWordmark is style 6 (Kinetic Pop), shown by default on Home.
	DefaultWordmark = 6
	// WordmarkWidth and WordmarkHeight are the shared canvas dimensions of
	// every embedded wordmark PNG so switching styles causes zero layout shift.
	WordmarkWidth  = 894
	WordmarkHeight = 270
)

var wordmarkPNGs = [WordmarkCount][2][]byte{
	{wordmark1LightPNG, wordmark1DarkPNG},
	{wordmark2LightPNG, wordmark2DarkPNG},
	{wordmark3LightPNG, wordmark3DarkPNG},
	{wordmark4LightPNG, wordmark4DarkPNG},
	{wordmark5LightPNG, wordmark5DarkPNG},
	{wordmark6LightPNG, wordmark6DarkPNG},
}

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

// NormalizeWordmarkStyle maps 0 or out-of-range style numbers to DefaultWordmark.
func NormalizeWordmarkStyle(n int) int {
	if n < 1 || n > WordmarkCount {
		return DefaultWordmark
	}
	return n
}

// NextWordmarkStyle returns the next style in 1..WordmarkCount, wrapping around.
func NextWordmarkStyle(cur int) int {
	return (NormalizeWordmarkStyle(cur) % WordmarkCount) + 1
}

// WordmarkPNG returns the embedded transparent PNG bytes for style (1..6) in
// light or dark mode.
func WordmarkPNG(style int, dark bool) []byte {
	idx := NormalizeWordmarkStyle(style) - 1
	side := 0
	if dark {
		side = 1
	}
	return wordmarkPNGs[idx][side]
}

var (
	wordmarkOnce [WordmarkCount][2]sync.Once
	wordmarkSrc  [WordmarkCount][2]ui.ImageSource
)

// WordmarkImage returns the lazily decoded ui.ImageSource for AMDL's homepage
// wordmark variant (1..6) in light or dark appearance.
func WordmarkImage(style int, dark bool) ui.ImageSource {
	idx := NormalizeWordmarkStyle(style) - 1
	side := 0
	if dark {
		side = 1
	}
	wordmarkOnce[idx][side].Do(func() {
		wordmarkSrc[idx][side], _ = ui.DecodeImage(wordmarkPNGs[idx][side])
	})
	return wordmarkSrc[idx][side]
}

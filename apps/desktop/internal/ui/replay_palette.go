package ui

import (
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"

	"amdl/apps/desktop/internal/widgets"
)

// Apple Replay deterministic 10-year palette table (QX[(year-2015)%10]) and
// All-Time palette (ZX()), matching Apple Music Replay's dark and light
// 3-stop color schemes.
var (
	replayDarkSchemes = [10][3]string{
		{"#26ddb2", "#feb903", "#ff9b24"}, // 0: 2015, 2025
		{"#feb903", "#ff9b24", "#ff3b3b"}, // 1: 2016, 2026
		{"#ff9b24", "#ff3b3b", "#ff486c"}, // 2: 2017, 2027
		{"#ff3b3b", "#ff486c", "#ff87b1"}, // 3: 2018
		{"#ff486c", "#ff87b1", "#bf94f9"}, // 4: 2019
		{"#ff87b1", "#bf94f9", "#8f64f9"}, // 5: 2020
		{"#bf94f9", "#8f64f9", "#5360ea"}, // 6: 2021
		{"#8f64f9", "#5360ea", "#30afef"}, // 7: 2022
		{"#5360ea", "#30afef", "#26ddb2"}, // 8: 2023
		{"#30afef", "#26ddb2", "#feb903"}, // 9: 2024
	}
	replayLightSchemes = [10][3]string{
		{"#00e8ab", "#ffb400", "#ff8500"}, // 0: 2015, 2025
		{"#ffb000", "#ff8500", "#ff002b"}, // 1: 2016, 2026
		{"#ff8500", "#ff002b", "#ff0055"}, // 2: 2017, 2027
		{"#ff002b", "#ff0055", "#ff3691"}, // 3: 2018
		{"#ff0055", "#ff3691", "#8f48ff"}, // 4: 2019
		{"#ff3691", "#8f48ff", "#6736ff"}, // 5: 2020
		{"#8f48ff", "#6736ff", "#2443fc"}, // 6: 2021
		{"#6736ff", "#2443fc", "#00c3ff"}, // 7: 2022
		{"#2443fc", "#00c3ff", "#00e8ab"}, // 8: 2023
		{"#00c3ff", "#00e8ab", "#ffb400"}, // 9: 2024
	}
	replayAllTimeDark  = [3]string{"#ff486c", "#8f64f9", "#26ddb2"}
	replayAllTimeLight = [3]string{"#ff0055", "#6736ff", "#00e8ab"}
)

// replayPaletteScheme returns Apple's deterministic palette index: -1 for
// All-Time (ZX), or ((year - 2015) % 10) in [0, 9] for yearly/monthly periods.
func replayPaletteScheme(periodID string, year int) int {
	id := strings.ToLower(strings.TrimSpace(periodID))
	if id == "all-time" {
		return -1
	}
	if year <= 0 && id != "" {
		year = parseReplayPeriodYear(id)
	}
	if year <= 0 {
		return -1
	}
	return ((year-2015)%10 + 10) % 10
}

func parseReplayPeriodYear(id string) int {
	trimmed := strings.TrimPrefix(id, "year-")
	if trimmed != id {
		if y, err := strconv.Atoi(trimmed); err == nil && y > 0 {
			return y
		}
	}
	if rest, ok := strings.CutPrefix(id, "month-"); ok {
		yPart, _, _ := strings.Cut(rest, "-")
		if y, err := strconv.Atoi(yPart); err == nil && y > 0 {
			return y
		}
	}
	if len(id) == 4 {
		if y, err := strconv.Atoi(id); err == nil && y > 0 {
			return y
		}
	}
	return 0
}

// replayPaletteStops returns the three deterministic Apple Replay color stops
// for the given period and appearance.
func replayPaletteStops(periodID string, year int, dark bool) [3]style.Color {
	scheme := replayPaletteScheme(periodID, year)
	var hexes [3]string
	switch {
	case scheme < 0 && dark:
		hexes = replayAllTimeDark
	case scheme < 0:
		hexes = replayAllTimeLight
	case dark:
		hexes = replayDarkSchemes[scheme]
	default:
		hexes = replayLightSchemes[scheme]
	}
	return [3]style.Color{
		style.Hex(hexes[0]),
		style.Hex(hexes[1]),
		style.Hex(hexes[2]),
	}
}

// Build the bounded set of light/dark pairs once. MyGo resolves these
// at paint time, including when an already mounted dashboard changes theme.
type replayShelfInk struct {
	accent style.Color
	stops  [3]style.Color
}

var replayShelfInks = func() [len(replayDarkSchemes) + 1]replayShelfInk {
	var inks [len(replayDarkSchemes) + 1]replayShelfInk
	for i := range inks {
		year := 0 // All-time occupies slot zero.
		if i > 0 {
			year = 2015 + i - 1
		}
		inks[i].accent = style.LightDark(replayAccentColor("", year, false), replayAccentColor("", year, true))
		light, dark := replayPaletteStops("", year, false), replayPaletteStops("", year, true)
		for j := range light {
			inks[i].stops[j] = style.LightDark(light[j], dark[j])
		}
	}
	return inks
}()

func replayInk(periodID string, year int) replayShelfInk {
	return replayShelfInks[replayPaletteScheme(periodID, year)+1]
}

// replayBackdropPalette returns a theme.Palette derived from Apple Replay's
// deterministic period colors so Replay Dashboard plugs directly into
// paletteBackdrop and widgets.ShowBackdrop with zero custom shader code.
func replayBackdropPalette(periodID string, year int, dark bool) Palette {
	stops := replayPaletteStops(periodID, year, dark)
	primaryText := LightTokens.Fg
	if dark {
		primaryText = DarkTokens.Fg
	}
	return Palette{
		Bg:    stops[0],
		Text1: primaryText,
		Text2: stops[1],
		Text3: stops[2],
		Text4: stops[0],
		OK:    true,
	}
}

// replayBackdrop builds a widgets.Backdrop tinted by two stops of the period's
// deterministic Replay palette while respecting theme luminance caps,
// backdrop mode, and wallpaper translucency.
func replayBackdrop(k *Tokens, periodID string, year int) widgets.Backdrop {
	stops := replayPaletteStops(periodID, year, k.Dark)
	b := paletteBackdrop(k, replayBackdropPalette(periodID, year, k.Dark), false)
	if k.BackdropMode == "off" {
		return b
	}
	if k.Dark {
		deepBase := style.Hex("#05081f")
		if k.NonDefaultCanvas {
			deepBase = k.Ink
		}
		light, _ := backdropColors(k.Ground, stops[0], b.Strength, deepBase, 0.65, min(b.Strength*1.45, 1), true, true)
		_, deep := backdropColors(k.Ground, stops[2], b.Strength, deepBase, 0.45, min(b.Strength*1.45, 1), true, true)
		b.Light, b.Deep = light, deep
	} else {
		lightBase := k.Ground.Mix(k.Ink, 0.20)
		light, _ := backdropColors(k.Ground, stops[0], b.Strength, lightBase, 0.72, min(b.Strength*0.85, 0.35), false, true)
		_, deep := backdropColors(k.Ground, stops[2], b.Strength, lightBase, 0.55, min(b.Strength*0.85, 0.35), false, true)
		b.Light, b.Deep = light, deep
	}
	return b
}

// replayAccentColor picks the period's signature vibrant accent color with at
// least 3:1 contrast against the active theme ground.
func replayAccentColor(periodID string, year int, dark bool) style.Color {
	stops := replayPaletteStops(periodID, year, dark)
	ground := LightTokens.Ground
	order := [3]style.Color{stops[2], stops[1], stops[0]}
	if dark {
		ground = DarkTokens.Ground
		order = [3]style.Color{stops[1], stops[0], stops[2]}
	}
	for _, c := range order {
		if Contrast(c, ground) >= 3.0 {
			return c
		}
	}
	// If all three light-mode stops are bright pastels (e.g. scheme 0), mix
	// gently toward ink until UI contrast reaches 3:1.
	base := order[0]
	target := LightTokens.Fg
	if dark {
		target = DarkTokens.Fg
	}
	lo, hi := float32(0), float32(1)
	for range 12 {
		mid := (lo + hi) / 2
		if Contrast(base.Mix(target, mid), ground) >= 3.0 {
			hi = mid
		} else {
			lo = mid
		}
	}
	return base.Mix(target, hi)
}

// replayHeroColors builds a Highlight Reel slide Palette from an edge-sampled
// and WCAG-clamped RGB surface color (artwork.ExtractReplayColor).
func replayHeroColors(r, g, b uint8) Palette {
	bg := style.RGB(r, g, b)
	white := style.Hex("#ffffff")
	black := style.Hex("#000000")
	return Palette{
		Bg:    bg,
		Text1: white,
		Text2: bg.Mix(white, 0.85),
		Text3: bg.Mix(white, 0.72),
		Text4: bg.Mix(black, 0.35),
		OK:    true,
	}
}

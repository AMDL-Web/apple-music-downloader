package ui

import (
	"math"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Tokens are the design's colors ("liner notes in the dark": a near-black
// ground lit by each album's palette, one periwinkle accent, status colors
// only for status). Light mode is designed separately, not inverted.
type Tokens struct {
	Dark bool
	// Ink is behind everything; Ground the content area; Raise and Raise2
	// cards and fields above it.
	Ink, Ground, Raise, Raise2 style.Color
	// Line and Line2 are hairlines, the second stronger.
	Line, Line2                   style.Color
	Fg, Muted, Faint              style.Color
	Accent, AccentInk, AccentSoft style.Color
	OK, Warn, Bad                 style.Color
	OKSoft, WarnSoft, BadSoft     style.Color
	// Skip is a track that was already on disk, as the web console's
	// --skipped.
	Skip style.Color
	// Wash is a faint neutral fill (a card or a row under the pointer)
	// that reads over the window's material as over a solid ground;
	// Track an empty bar, and the stronger fill of a selected row.
	Wash, Track style.Color
	// Pill is the selected segment and the big action button: white on
	// dark, ink on light.
	Pill, PillInk style.Color
	// Tile colors are the sidebar's icon squares.
	TileHome, TileQueue, TileLibrary, TileSystem, TileSettings, TileDisk style.Color
}

func rgba(hex string, a float32) style.Color { return style.Hex(hex).Alpha(a) }

// DarkTokens are the dark theme, the one the app is designed in first.
var DarkTokens = Tokens{
	Dark: true,
	Ink:  style.Hex("#0c0d12"), Ground: style.Hex("#111219"), Raise: style.Hex("#181a23"), Raise2: style.Hex("#1f2230"),
	Line: rgba("#eceef8", .09), Line2: rgba("#eceef8", .16),
	Fg: style.Hex("#eef0f7"), Muted: style.Hex("#a3a8bb"), Faint: style.Hex("#878ca1"),
	Accent: style.Hex("#93a8ff"), AccentInk: style.Hex("#0c1030"), AccentSoft: rgba("#93a8ff", .16),
	OK: style.Hex("#62d69a"), Warn: style.Hex("#f3b75e"), Bad: style.Hex("#ff8a7c"),
	OKSoft: rgba("#62d69a", .14), WarnSoft: rgba("#f3b75e", .14), BadSoft: rgba("#ff8a7c", .14),
	Skip: style.Hex("#bf5af2"),
	Wash: rgba("#eceef8", .06), Track: rgba("#eceef8", .10),
	Pill: style.Hex("#f4f5fa"), PillInk: style.Hex("#12131a"),
	TileHome: style.Hex("#f2445e"), TileQueue: style.Hex("#4f7cff"), TileLibrary: style.Hex("#e0507a"), TileSystem: style.Hex("#2fb36f"),
	TileSettings: style.Hex("#8a8f9e"), TileDisk: style.Hex("#c08a3e"),
}

// LightTokens are the light theme.
var LightTokens = Tokens{
	Ink: style.Hex("#eef0f5"), Ground: style.Hex("#f6f7fa"), Raise: style.Hex("#ffffff"), Raise2: style.Hex("#f0f2f7"),
	Line: rgba("#141622", .09), Line2: rgba("#141622", .16),
	Fg: style.Hex("#161822"), Muted: style.Hex("#555b6e"), Faint: style.Hex("#5f6476"),
	Accent: style.Hex("#3d58e0"), AccentInk: style.Hex("#ffffff"), AccentSoft: rgba("#3d58e0", .12),
	OK: style.Hex("#17834b"), Warn: style.Hex("#9a5c00"), Bad: style.Hex("#c23a2c"),
	OKSoft: rgba("#17834b", .10), WarnSoft: rgba("#9a5c00", .10), BadSoft: rgba("#c23a2c", .10),
	Skip: style.Hex("#8944ab"),
	Wash: rgba("#141622", .05), Track: rgba("#141622", .10),
	Pill: style.Hex("#161822"), PillInk: style.Hex("#ffffff"),
	TileHome: style.Hex("#f2445e"), TileQueue: style.Hex("#4f7cff"), TileLibrary: style.Hex("#e0507a"), TileSystem: style.Hex("#2fb36f"),
	TileSettings: style.Hex("#8a8f9e"), TileDisk: style.Hex("#c08a3e"),
}

// Ink holds the paint-time adaptive color tokens used by retained views.
// Every field resolves light vs. dark at paint time via style.LightDark (never
// style.Palette, so inactive-window dimming never greys out AMDL's accent UI
// when the tray panel opens, and static .Mix calls never mix as black).
//
// Deliberately omits Dark bool: raw RGB / WCAG / shader / per-frame mix
// consumers must accept concrete *Tokens via a.rawTokens(c), letting the Go
// compiler catch any accidental themed-token RGB read.
type Ink struct {
	Ink, Ground, Raise, Raise2                                           style.Color
	Line, Line2                                                          style.Color
	Fg, Muted, Faint                                                     style.Color
	Accent, AccentInk, AccentSoft                                        style.Color
	OK, Warn, Bad                                                        style.Color
	OKSoft, WarnSoft, BadSoft                                            style.Color
	Skip                                                                 style.Color
	Wash, Track                                                          style.Color
	Pill, PillInk                                                        style.Color
	TileHome, TileQueue, TileLibrary, TileSystem, TileSettings, TileDisk style.Color

	// Derived paint-time adaptive mixes precomputed once as LightDark pairs so
	// view code never allocates LightDark slots on render or animation frames.
	TrackPressed    style.Color
	SidebarBg       style.Color
	DetailGround    style.Color
	ToastOK         style.Color
	ToastBad        style.Color
	ToastAccent     style.Color
	CoverBorder     style.Color
	SetupIconRim    style.Color
	HomeShadowRest  style.Color
	HomeShadowLift  style.Color
	PlanetAccentMid style.Color
	PlanetWarnMid   style.Color
	PlanetBadMid    style.Color
}

var (
	// adaptiveInk is the single package-level adaptive color table (~35
	// deduplicated style.LightDark pairs out of MyGo's 224-pair cap).
	adaptiveInk = makeAdaptiveInk()

	lightThemeRef = themeFromTokens(&LightTokens, 0)
	darkThemeRef  = themeFromTokens(&DarkTokens, 0)
)

func makeAdaptiveInk() Ink {
	l, d := &LightTokens, &DarkTokens
	ld := style.LightDark
	planetDeep := style.Hex("#05104b")
	return Ink{
		Ink: ld(l.Ink, d.Ink), Ground: ld(l.Ground, d.Ground), Raise: ld(l.Raise, d.Raise), Raise2: ld(l.Raise2, d.Raise2),
		Line: ld(l.Line, d.Line), Line2: ld(l.Line2, d.Line2),
		Fg: ld(l.Fg, d.Fg), Muted: ld(l.Muted, d.Muted), Faint: ld(l.Faint, d.Faint),
		Accent: ld(l.Accent, d.Accent), AccentInk: ld(l.AccentInk, d.AccentInk), AccentSoft: ld(l.AccentSoft, d.AccentSoft),
		OK: ld(l.OK, d.OK), Warn: ld(l.Warn, d.Warn), Bad: ld(l.Bad, d.Bad),
		OKSoft: ld(l.OKSoft, d.OKSoft), WarnSoft: ld(l.WarnSoft, d.WarnSoft), BadSoft: ld(l.BadSoft, d.BadSoft),
		Skip: ld(l.Skip, d.Skip),
		Wash: ld(l.Wash, d.Wash), Track: ld(l.Track, d.Track),
		Pill: ld(l.Pill, d.Pill), PillInk: ld(l.PillInk, d.PillInk),
		TileHome: l.TileHome, TileQueue: l.TileQueue, TileLibrary: l.TileLibrary,
		TileSystem: l.TileSystem, TileSettings: l.TileSettings, TileDisk: l.TileDisk,

		TrackPressed:    ld(l.Track.Mix(l.Fg, 0.08), d.Track.Mix(d.Fg, 0.08)),
		SidebarBg:       ld(l.Ground.Mix(l.Raise, 0.55), d.Ground.Mix(d.Raise, 0.55)),
		DetailGround:    ld(l.Ground.Mix(l.Ink, detailInk), d.Ground.Mix(d.Ink, detailInk)),
		ToastOK:         ld(l.OK.Mix(l.PillInk, 0.2), d.OK.Mix(d.PillInk, 0.2)),
		ToastBad:        ld(l.Bad.Mix(l.PillInk, 0.2), d.Bad.Mix(d.PillInk, 0.2)),
		ToastAccent:     ld(l.Accent.Mix(l.PillInk, 0.2), d.Accent.Mix(d.PillInk, 0.2)),
		CoverBorder:     ld(l.Line, style.Transparent),
		SetupIconRim:    ld(style.RGB(0, 0, 0).Alpha(0.10), style.RGB(255, 255, 255).Alpha(0.14)),
		HomeShadowRest:  ld(style.RGBA(20, 22, 34, 0.12), style.RGBA(0, 0, 0, 0.32)),
		HomeShadowLift:  ld(style.RGBA(20, 22, 34, 0.18), style.RGBA(0, 0, 0, 0.45)),
		PlanetAccentMid: ld(l.Accent.Mix(planetDeep, 0.7), d.Accent.Mix(planetDeep, 0.7)),
		PlanetWarnMid:   ld(l.Warn.Mix(planetDeep, 0.7), d.Warn.Mix(planetDeep, 0.7)),
		PlanetBadMid:    ld(l.Bad.Mix(planetDeep, 0.7), d.Bad.Mix(planetDeep, 0.7)),
	}
}

// resolveColor turns a themed color (LightDark/Palette) into concrete sRGB for
// dark mode so per-frame .Mix interpolation never allocates LightDark slots.
func resolveColor(c style.Color, dark bool) style.Color {
	if !c.Themed() {
		return c
	}
	if dark {
		return darkThemeRef.Resolve(c)
	}
	return lightThemeRef.Resolve(c)
}

// mixResolved interpolates a -> b at t in concrete sRGB without allocating
// LightDark pairs or mixing Palette tokens as black.
func mixResolved(a, b style.Color, t float32, dark bool) style.Color {
	return resolveColor(a, dark).Mix(resolveColor(b, dark), t)
}

// Fonts. The interface and the big titles use the system font; only audio
// facts (codec, resolution, counts) are set in the monospace face the app
// embeds.
const (
	MonoFont = "JetBrains Mono"
)

// Corner radii, from the outside in. A box inside another takes the outer
// radius less the room between them (r = R − p), so both arcs share a
// center; the elements of a level share its radius, and none goes under
// radiusInner. Pills and circles stay fully round.
const (
	// radiusCard rounds the window's own boxes: cards, dialogs, bars, the
	// tray panel.
	radiusCard = 24
	// padCard is the room inside a card around what sits in its corners.
	padCard = 16
	// radiusControl rounds what sits in a card or on a screen: buttons,
	// fields, list rows, small panels, the wall's covers.
	radiusControl = radiusCard - padCard
	// padControl is the room inside a control around a box in it.
	padControl = 4
	// radiusInner rounds what sits in a control: segments, chips, tags,
	// thumbnails.
	radiusInner = radiusControl - padControl
	// radiusMenu rounds a menu's panel, whose rows are controls.
	radiusMenu = radiusControl + padControl
	// padField is the room inside home's field, rounded as a card, around
	// its icon well and its clear button.
	padField = 8
	// radiusWell rounds the field's icon well.
	radiusWell = radiusCard - padField
	// padTile is the room inside the card of a song or a link around its
	// cover, which is rounded as a control.
	padTile = 8
	// radiusTile rounds those cards.
	radiusTile = radiusControl + padTile
	// radiusCover rounds a hero's cover and a result's tile: a picture, not
	// a box.
	radiusCover = 16
	radiusFull  = 999
)

// themeFromTokens builds a MyGo Theme carrying k's palette, scrollbar styling,
// and typography defaults.
func themeFromTokens(k *Tokens, scrollbarAlpha float32) *ui.Theme {
	base := ui.LightTheme()
	if k.Dark {
		base = ui.DarkTheme()
	}
	t := *base
	t.Dark = k.Dark
	t.Background, t.Surface = k.Ground, k.Raise
	t.SurfaceHover, t.SurfacePressed = k.Raise2, k.Raise2.Mix(k.Fg, 0.06)
	t.Border = k.Line2
	t.Text, t.TextMuted = k.Fg, k.Muted
	t.Accent, t.AccentText = k.Accent, k.AccentInk
	t.AccentHover, t.AccentPressed = k.Accent.Mix(k.Fg, 0.12), k.Accent.Mix(k.Ink, 0.15)
	t.Danger, t.Warning, t.Success = k.Bad, k.Warn, k.OK
	t.Selection, t.Focus = k.AccentSoft, k.Accent
	t.Radius, t.FontSize = radiusControl, 13
	t.Scrollbar, t.ScrollbarWidth = k.Fg.Alpha(scrollbarAlpha), scrollThumb
	return &t
}

// applyTheme sets the widgets' theme from the tokens, so the toolkit's own
// controls (inputs, switches, menus) match the app.
func applyTheme(k *Tokens) {
	c := ui.Current()
	t := themeFromTokens(k, 0.34)
	c.SetTheme(t)
}

// syncTheme configures MyGo's window theme to match the app's appearance
// preference: an explicit "light"/"dark" override pins that theme, while
// "system" (or unset) uses SetThemes so the window follows OS appearance
// changes (and ui.Tester.SetDark) live. Scrollbar fade is handled per scroll
// container via Element.ScrollbarStyle so scrolling never invokes SetTheme.
func (a *App) syncTheme(c *ui.Context) {
	alpha := float32(0)
	if a.ScrollbarsAlways {
		alpha = 0.34
	}
	a.syncThemeAlpha(c, alpha)
}

type appliedTheme struct {
	mode  string
	alpha float32
}

// forgetTheme releases the cached theme entry for c when its window view
// unmounts so closed windows (such as the tray panel) are not retained.
func (a *App) forgetTheme(c *ui.Context) {
	delete(a.appliedThemes, c)
}

// syncThemeAlpha applies the app's appearance preference with the given
// scrollbar opacity (used by both initial mount/theme switches and scrollbar
// fade transitions), skipping redundant SetTheme/SetThemes calls when the
// context's theme mode and scrollbar alpha are unchanged.
func (a *App) syncThemeAlpha(c *ui.Context, scrollbarAlpha float32) {
	mode := a.effectiveTheme()
	if mode != "light" && mode != "dark" {
		mode = "system"
	}
	want := appliedTheme{mode: mode, alpha: scrollbarAlpha}
	if cur, ok := a.appliedThemes[c]; ok && cur == want {
		return
	}
	if a.appliedThemes == nil {
		a.appliedThemes = map[*ui.Context]appliedTheme{}
	}
	a.appliedThemes[c] = want
	light := themeFromTokens(&LightTokens, scrollbarAlpha)
	dark := themeFromTokens(&DarkTokens, scrollbarAlpha)
	switch mode {
	case "light":
		c.SetTheme(light)
	case "dark":
		c.SetTheme(dark)
	default:
		c.SetThemes(light, dark)
	}
}

// Palette is an album's colors from the catalog: a background and four text
// colors, hex without "#". Zero when the catalog had none.
type Palette struct {
	Bg, Text1, Text2, Text3, Text4 style.Color
	OK                             bool
}

// ParsePalette reads the catalog's hex colors.
func ParsePalette(bg, t1, t2, t3, t4 string) Palette {
	if bg == "" {
		return Palette{}
	}
	h := func(s string) style.Color {
		if s == "" {
			return style.Color{}
		}
		return style.Hex(s) // with or without its "#"
	}
	return Palette{Bg: h(bg), Text1: h(t1), Text2: h(t2), Text3: h(t3), Text4: h(t4), OK: true}
}

// luminance is the relative luminance of c (WCAG).
func luminance(c style.Color) float64 {
	ch := func(v uint8) float64 {
		f := float64(v) / 255
		if f <= 0.03928 {
			return f / 12.92
		}
		return math.Pow((f+0.055)/1.055, 2.4)
	}
	return 0.2126*ch(c.R) + 0.7152*ch(c.G) + 0.0722*ch(c.B)
}

// Contrast is the WCAG contrast ratio between two colors.
func Contrast(a, b style.Color) float64 {
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// Readable returns fg when it reads at 4.5:1 on bg, else whichever of the
// theme's text colors reads better.
func Readable(fg, bg style.Color, k *Tokens) style.Color {
	return ReadableOn(fg, k, bg)
}

// ReadableOn returns fg when it reads at 4.5:1 across every background in
// bgs, else whichever of the theme's text colors has the stronger worst-case
// contrast. Translucent fg colors are composited over each bg before measuring.
func ReadableOn(fg style.Color, k *Tokens, bgs ...style.Color) style.Color {
	if len(bgs) == 0 {
		return k.Fg
	}
	minContrast := func(c style.Color) float64 {
		best := math.MaxFloat64
		for _, bg := range bgs {
			eff := c
			if c.A < 255 {
				eff = bg.Mix(c.Alpha(1), float32(c.A)/255)
			}
			if r := Contrast(eff, bg); r < best {
				best = r
			}
		}
		return best
	}
	if fg.A != 0 && minContrast(fg) >= 4.5 {
		return fg
	}
	light, dark := DarkTokens.Fg, LightTokens.Fg
	if minContrast(light) >= minContrast(dark) {
		return light
	}
	return dark
}

// readableWithAlpha checks fg at alpha against bgs and returns the opaque fg
// when it stays at 4.5:1, else the theme fallback from ReadableOn.
func readableWithAlpha(fg style.Color, alpha float32, k *Tokens, bgs ...style.Color) style.Color {
	if fg.A == 0 {
		return ReadableOn(fg, k, bgs...)
	}
	scaled := fg.Alpha(float32(fg.A) / 255 * alpha)
	if got := ReadableOn(scaled, k, bgs...); got == scaled {
		return fg
	} else {
		return got
	}
}

// Dark backdrops keep the canvas dark enough for light text (including Muted
// controls such as the title bar's back button even with shader dither); light
// backdrops stay bright enough for dark text.
const (
	darkBackdropMaxLum  = 0.045
	lightBackdropMinLum = 0.320
)

// backdropColors derives the light and deep tint colors over ground so the
// resulting backdrop stays within the theme's readable luminance range.
func backdropColors(ground, bg style.Color, strength float32, deepTarget style.Color, deepMix, deepStrength float32, dark, overlap bool) (light, deep style.Color) {
	if bg.A == 0 {
		return bg, style.Color{}
	}
	fits := func(c style.Color) bool {
		d := c.Mix(deepTarget, deepMix)
		lightBg := ground.Mix(c, strength)
		deepBg := ground.Mix(d, deepStrength)
		lp, dp := luminance(lightBg), luminance(deepBg)
		bp := lp
		if overlap {
			bp = luminance(lightBg.Mix(d, deepStrength))
		}
		if dark {
			return lp <= darkBackdropMaxLum && dp <= darkBackdropMaxLum && bp <= darkBackdropMaxLum
		}
		return lp >= lightBackdropMinLum && dp >= lightBackdropMinLum && bp >= lightBackdropMinLum
	}
	if fits(bg) {
		return bg, bg.Mix(deepTarget, deepMix)
	}
	lo, hi := float32(0), float32(1)
	for range 16 {
		mid := (lo + hi) / 2
		if fits(ground.Mix(bg, mid)) {
			lo = mid
		} else {
			hi = mid
		}
	}
	light = ground.Mix(bg, lo)
	return light, light.Mix(deepTarget, deepMix)
}

// AccentFor is the color an album's progress bars take: the first of its
// background and text colors that stands out at 3:1 on the ground, so a bar
// reads as the album's rather than as plain black or white; else the app's
// accent.
func AccentFor(p Palette, k *Tokens) style.Color {
	if !p.OK {
		return k.Accent
	}
	for _, c := range []style.Color{p.Bg, p.Text2, p.Text1} {
		if c.A != 0 && Contrast(c, k.Ground) >= 3 {
			return c
		}
	}
	return k.Accent
}

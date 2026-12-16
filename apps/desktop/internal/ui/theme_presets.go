package ui

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/internal/themes"
)

// BuiltinThemes returns AMDL's curated built-in theme presets.
// Every preset ships hand-tuned dark and light variants passing WCAG contrast.
func BuiltinThemes() []themes.Theme {
	out := make([]themes.Theme, len(builtinThemesList))
	for i := range builtinThemesList {
		out[i] = builtinThemesList[i].Clone()
	}
	return out
}

// BuiltinThemeByID returns a copy of built-in preset id, or nil if unknown.
func BuiltinThemeByID(id string) *themes.Theme {
	for i := range builtinThemesList {
		if builtinThemesList[i].ID == id {
			cp := builtinThemesList[i].Clone()
			return &cp
		}
	}
	return nil
}

var builtinThemesList = []themes.Theme{
	{
		Version:         themes.SchemaVersion,
		ID:              "default",
		Name:            "AMDL Default",
		Backdrop:        "adaptive",
		SidebarMaterial: "auto",
		Dark: &themes.Colors{
			Ground: "#111219", Surface: "#181a23", SurfaceAlt: "#1f2230", Ink: "#0c0d12",
			Fg: "#eef0f7", Muted: "#a3a8bb", Faint: "#878ca1",
			Accent: "#93a8ff", AccentInk: "#0c1030",
			Pill: "#f4f5fa", PillInk: "#12131a",
			OK: "#62d69a", Warn: "#f3b75e", Bad: "#ff8a7c", Skip: "#bf5af2",
		},
		Light: &themes.Colors{
			Ground: "#f6f7fa", Surface: "#ffffff", SurfaceAlt: "#f0f2f7", Ink: "#eef0f5",
			Fg: "#161822", Muted: "#555b6e", Faint: "#5f6476",
			Accent: "#3d58e0", AccentInk: "#ffffff",
			Pill: "#161822", PillInk: "#ffffff",
			OK: "#17834b", Warn: "#9a5c00", Bad: "#c23a2c", Skip: "#8944ab",
		},
	},
	{
		Version:         themes.SchemaVersion,
		ID:              "apple-music",
		Name:            "Apple Music",
		Backdrop:        "adaptive",
		SidebarMaterial: "auto",
		Dark: &themes.Colors{
			Ground: "#0c0c0e", Surface: "#1c1c1e", SurfaceAlt: "#28282c", Ink: "#060608", Sidebar: "#141416",
			Fg: "#f5f5f7", Muted: "#a1a1a6", Faint: "#7c7c82",
			Accent: "#e0213a", AccentInk: "#ffffff",
			Pill: "#e0213a", PillInk: "#ffffff",
			OK: "#30d158", Warn: "#ffd60a", Bad: "#ff453a", Skip: "#bf5af2",
			UnifiedTiles: true,
		},
		Light: &themes.Colors{
			Ground: "#ffffff", Surface: "#f5f5f7", SurfaceAlt: "#ebebf0", Ink: "#f0f0f5", Sidebar: "#f5f5f7",
			Fg: "#1d1d1f", Muted: "#636368", Faint: "#7a7a80",
			Accent: "#e0213a", AccentInk: "#ffffff",
			Pill: "#e0213a", PillInk: "#ffffff",
			OK: "#248a3d", Warn: "#b25000", Bad: "#d70015", Skip: "#8944ab",
			UnifiedTiles: true,
		},
	},
	{
		Version:         themes.SchemaVersion,
		ID:              "album-glass",
		Name:            "Album Glass",
		Backdrop:        "subtle",
		SidebarMaterial: "solid",
		Dark: &themes.Colors{
			Ground: "#0e1017", Surface: "#191c26", SurfaceAlt: "#252938", Ink: "#08090e", Sidebar: "#131620",
			Fg: "#f4f6fc", Muted: "#b4bacd", Faint: "#8c93a8",
			Accent: "#9bb0ff", AccentInk: "#0b1026",
			Pill: "#ffffff", PillInk: "#111219",
			OK: "#62d69a", Warn: "#f3b75e", Bad: "#ff8a7c", Skip: "#bf5af2",
		},
		Light: &themes.Colors{
			Ground: "#f4f6fb", Surface: "#ffffff", SurfaceAlt: "#ebeff7", Ink: "#e6eaf3", Sidebar: "#f0f2f8",
			Fg: "#151722", Muted: "#4e5468", Faint: "#646a7d",
			Accent: "#3d58e0", AccentInk: "#ffffff",
			Pill: "#151722", PillInk: "#ffffff",
			OK: "#17834b", Warn: "#9a5c00", Bad: "#c23a2c", Skip: "#8944ab",
		},
		Background: &themes.Background{
			Mode:        "album",
			Blur:        ptrFloat32(26),
			Dim:         ptrFloat32(0.56),
			CardOpacity: ptrFloat32(0.72),
		},
	},
	{
		Version:         themes.SchemaVersion,
		ID:              "oled",
		Name:            "Midnight OLED",
		Backdrop:        "subtle",
		SidebarMaterial: "solid",
		Dark: &themes.Colors{
			Ground: "#000000", Surface: "#0d0e12", SurfaceAlt: "#171920", Ink: "#000000", Sidebar: "#06070a",
			Fg: "#f4f6fb", Muted: "#949aa8", Faint: "#6f7685",
			Accent: "#64d2ff", AccentInk: "#041621",
			Pill: "#f4f6fb", PillInk: "#050608",
			OK: "#34d399", Warn: "#fbbf24", Bad: "#fb7185", Skip: "#c084fc",
		},
		Light: &themes.Colors{
			Ground: "#ffffff", Surface: "#f4f6f9", SurfaceAlt: "#e9edf3", Ink: "#edf0f5", Sidebar: "#f7f8fa",
			Fg: "#0f1117", Muted: "#525866", Faint: "#6c7382",
			Accent: "#0071e3", AccentInk: "#ffffff",
			Pill: "#0f1117", PillInk: "#ffffff",
			OK: "#15803d", Warn: "#a16207", Bad: "#dc2626", Skip: "#7e22ce",
		},
	},
	{
		Version:         themes.SchemaVersion,
		ID:              "warm-vinyl",
		Name:            "Warm Vinyl",
		Backdrop:        "adaptive",
		SidebarMaterial: "solid",
		Dark: &themes.Colors{
			Ground: "#161311", Surface: "#211c18", SurfaceAlt: "#2c2520", Ink: "#0e0c0a", Sidebar: "#1b1714",
			Fg: "#f5eee6", Muted: "#b4a799", Faint: "#8b7f72",
			Accent: "#ebb05b", AccentInk: "#1d1305",
			Pill: "#f5eee6", PillInk: "#181411",
			OK: "#74c69d", Warn: "#f4a261", Bad: "#e76f51", Skip: "#c895e0",
			TileHome: "#e06c53", TileQueue: "#d89b48", TileLibrary: "#c77d63", TileSystem: "#6ea884", TileSettings: "#9c8f82", TileDisk: "#c4944d",
		},
		Light: &themes.Colors{
			Ground: "#f6f1e7", Surface: "#fffdf8", SurfaceAlt: "#ede5d8", Ink: "#ebe3d5", Sidebar: "#efe9dd",
			Fg: "#241d16", Muted: "#685c4f", Faint: "#7d7061",
			Accent: "#b85a1a", AccentInk: "#ffffff",
			Pill: "#241d16", PillInk: "#fffdf8",
			OK: "#2d7a4d", Warn: "#a85a08", Bad: "#bd3a26", Skip: "#7c459c",
			TileHome: "#c9533c", TileQueue: "#b87924", TileLibrary: "#b55d47", TileSystem: "#3d855c", TileSettings: "#7d7165", TileDisk: "#a67732",
		},
	},
	{
		Version:         themes.SchemaVersion,
		ID:              "nord",
		Name:            "Nord Frost",
		Backdrop:        "subtle",
		SidebarMaterial: "solid",
		Dark: &themes.Colors{
			Ground: "#242933", Surface: "#2e3440", SurfaceAlt: "#3b4252", Ink: "#1d212a", Sidebar: "#282e39",
			Fg: "#eceff4", Muted: "#aeb7c7", Faint: "#8892a4",
			Accent: "#88c0d0", AccentInk: "#15232b",
			Pill: "#88c0d0", PillInk: "#15232b",
			OK: "#a3be8c", Warn: "#ebcb8b", Bad: "#bf616a", Skip: "#b48ead",
			TileHome: "#bf616a", TileQueue: "#81a1c1", TileLibrary: "#b48ead", TileSystem: "#a3be8c", TileSettings: "#7b88a1", TileDisk: "#d08770",
		},
		Light: &themes.Colors{
			Ground: "#eceff4", Surface: "#f8fafc", SurfaceAlt: "#e2e7f0", Ink: "#e0e5ee", Sidebar: "#e5e9f0",
			Fg: "#2e3440", Muted: "#545f75", Faint: "#6a758c",
			Accent: "#4c729c", AccentInk: "#ffffff",
			Pill: "#2e3440", PillInk: "#f8fafc",
			OK: "#4d7c41", Warn: "#9e6b17", Bad: "#b33a45", Skip: "#7f5478",
			TileHome: "#bf616a", TileQueue: "#5e81ac", TileLibrary: "#9d6b96", TileSystem: "#628b52", TileSettings: "#6c7a93", TileDisk: "#b86b52",
		},
	},
	{
		Version:         themes.SchemaVersion,
		ID:              "catppuccin",
		Name:            "Catppuccin",
		Backdrop:        "adaptive",
		SidebarMaterial: "solid",
		Dark: &themes.Colors{
			Ground: "#181825", Surface: "#1e1e2e", SurfaceAlt: "#2b2b3e", Ink: "#11111b", Sidebar: "#1a1a28",
			Fg: "#cdd6f4", Muted: "#a6adc8", Faint: "#7f849c",
			Accent: "#cba6f7", AccentInk: "#191026",
			Pill: "#cba6f7", PillInk: "#191026",
			OK: "#a6e3a1", Warn: "#f9e2af", Bad: "#f38ba8", Skip: "#f5c2e7",
			TileHome: "#f38ba8", TileQueue: "#89b4fa", TileLibrary: "#cba6f7", TileSystem: "#a6e3a1", TileSettings: "#9399b2", TileDisk: "#fab387",
		},
		Light: &themes.Colors{
			Ground: "#eff1f5", Surface: "#ffffff", SurfaceAlt: "#e6e9ef", Ink: "#dce0e8", Sidebar: "#e8ebf1",
			Fg: "#4c4f69", Muted: "#6c6f85", Faint: "#7c7f93",
			Accent: "#8839ef", AccentInk: "#ffffff",
			Pill: "#4c4f69", PillInk: "#ffffff",
			OK: "#40a02b", Warn: "#df8e1d", Bad: "#d20f39", Skip: "#ea76cb",
			TileHome: "#e64553", TileQueue: "#1e66f5", TileLibrary: "#8839ef", TileSystem: "#40a02b", TileSettings: "#7c7f93", TileDisk: "#fe640b",
		},
	},
	{
		Version:         themes.SchemaVersion,
		ID:              "tokyo-night",
		Name:            "Tokyo Night",
		Backdrop:        "adaptive",
		SidebarMaterial: "solid",
		Dark: &themes.Colors{
			Ground: "#16161e", Surface: "#1f2335", SurfaceAlt: "#292e42", Ink: "#101018", Sidebar: "#1a1b26",
			Fg: "#c0caf5", Muted: "#9aa5ce", Faint: "#737aa2",
			Accent: "#7aa2f7", AccentInk: "#101628",
			Pill: "#7aa2f7", PillInk: "#101628",
			OK: "#9ece6a", Warn: "#e0af68", Bad: "#f7768e", Skip: "#bb9af7",
			TileHome: "#f7768e", TileQueue: "#7aa2f7", TileLibrary: "#bb9af7", TileSystem: "#9ece6a", TileSettings: "#737aa2", TileDisk: "#e0af68",
		},
		Light: &themes.Colors{
			Ground: "#e6e7ed", Surface: "#f5f6fa", SurfaceAlt: "#dcdfe8", Ink: "#d6d8e3", Sidebar: "#dfe1ea",
			Fg: "#343b58", Muted: "#565a6e", Faint: "#6c6f85",
			Accent: "#2268cc", AccentInk: "#ffffff",
			Pill: "#343b58", PillInk: "#ffffff",
			OK: "#485e30", Warn: "#8f5e15", Bad: "#c64343", Skip: "#7847bd",
			TileHome: "#c64343", TileQueue: "#2268cc", TileLibrary: "#7847bd", TileSystem: "#485e30", TileSettings: "#6c6f85", TileDisk: "#8f5e15",
		},
	},
	{
		Version:         themes.SchemaVersion,
		ID:              "rose-pine",
		Name:            "Rosé Pine",
		Backdrop:        "subtle",
		SidebarMaterial: "solid",
		Dark: &themes.Colors{
			Ground: "#191724", Surface: "#1f1d2e", SurfaceAlt: "#26233a", Ink: "#12101b", Sidebar: "#1c1929",
			Fg: "#e0def4", Muted: "#908caa", Faint: "#6e6a86",
			Accent: "#ebbcba", AccentInk: "#21151d",
			Pill: "#ebbcba", PillInk: "#21151d",
			OK: "#9ccfd8", Warn: "#f6c177", Bad: "#eb6f92", Skip: "#c4a7e7",
			TileHome: "#eb6f92", TileQueue: "#9ccfd8", TileLibrary: "#c4a7e7", TileSystem: "#31748f", TileSettings: "#908caa", TileDisk: "#f6c177",
		},
		Light: &themes.Colors{
			Ground: "#faf4ed", Surface: "#fffaf3", SurfaceAlt: "#f2e9e1", Ink: "#efe5dc", Sidebar: "#f4ede6",
			Fg: "#575279", Muted: "#797593", Faint: "#8b87a3",
			Accent: "#a24f68", AccentInk: "#ffffff",
			Pill: "#575279", PillInk: "#fffaf3",
			OK: "#286983", Warn: "#b87424", Bad: "#b4435f", Skip: "#907aa9",
			TileHome: "#a24f68", TileQueue: "#286983", TileLibrary: "#907aa9", TileSystem: "#56949f", TileSettings: "#797593", TileDisk: "#d7827e",
		},
	},
	{
		Version:         themes.SchemaVersion,
		ID:              "sakura",
		Name:            "Sakura Mist",
		Backdrop:        "adaptive",
		SidebarMaterial: "solid",
		Dark: &themes.Colors{
			Ground: "#181118", Surface: "#231923", SurfaceAlt: "#2f2230", Ink: "#100a10", Sidebar: "#1d141d",
			Fg: "#f9eef4", Muted: "#bda6b5", Faint: "#947d8c",
			Accent: "#ff8fb8", AccentInk: "#2b0a19",
			Pill: "#ff8fb8", PillInk: "#2b0a19",
			OK: "#6ee7b7", Warn: "#fcd34d", Bad: "#fb7185", Skip: "#d8b4fe",
			TileHome: "#f472b6", TileQueue: "#a78bfa", TileLibrary: "#fb7185", TileSystem: "#6ee7b7", TileSettings: "#a892a0", TileDisk: "#f59e0b",
		},
		Light: &themes.Colors{
			Ground: "#fdf5f8", Surface: "#ffffff", SurfaceAlt: "#f6e7ee", Ink: "#f4e4eb", Sidebar: "#f9edf2",
			Fg: "#291821", Muted: "#735464", Faint: "#886979",
			Accent: "#c93068", AccentInk: "#ffffff",
			Pill: "#c93068", PillInk: "#ffffff",
			OK: "#15803d", Warn: "#a16207", Bad: "#c81e45", Skip: "#9333ea",
			TileHome: "#e14c83", TileQueue: "#7c5ce6", TileLibrary: "#db4a72", TileSystem: "#229668", TileSettings: "#8e7382", TileDisk: "#c67d2d",
		},
	},
	{
		Version:         themes.SchemaVersion,
		ID:              "matcha",
		Name:            "Matcha Studio",
		Backdrop:        "subtle",
		SidebarMaterial: "solid",
		Dark: &themes.Colors{
			Ground: "#101714", Surface: "#17221d", SurfaceAlt: "#202f28", Ink: "#0a0f0d", Sidebar: "#131c18",
			Fg: "#eaf3ee", Muted: "#9eb3a7", Faint: "#788d81",
			Accent: "#6ee7b7", AccentInk: "#072219",
			Pill: "#6ee7b7", PillInk: "#072219",
			OK: "#52d699", Warn: "#f0c05a", Bad: "#f28482", Skip: "#c49bff",
			TileHome: "#4ecdc4", TileQueue: "#5aa9e6", TileLibrary: "#6ee7b7", TileSystem: "#7bc96f", TileSettings: "#7f968a", TileDisk: "#d4a359",
		},
		Light: &themes.Colors{
			Ground: "#f2f7f4", Surface: "#ffffff", SurfaceAlt: "#e6efe9", Ink: "#e2ece6", Sidebar: "#eaf2ed",
			Fg: "#14241c", Muted: "#4e6659", Faint: "#647c6f",
			Accent: "#16794f", AccentInk: "#ffffff",
			Pill: "#14241c", PillInk: "#ffffff",
			OK: "#15803d", Warn: "#a16207", Bad: "#c23a2c", Skip: "#7e3af2",
			TileHome: "#218c74", TileQueue: "#2e7ab8", TileLibrary: "#16794f", TileSystem: "#2d8a4e", TileSettings: "#61786c", TileDisk: "#a67a32",
		},
	},
}

// CompileTokens turns a declarative themes.Theme into concrete render-ready
// Tokens for the requested dark/light side, auto-deriving any omitted optional
// fields with WCAG contrast guards and wallpaper glass opacity.
func CompileTokens(th *themes.Theme, dark bool, osAccent style.Color) Tokens {
	base := LightTokens
	if dark {
		base = DarkTokens
	}
	if th == nil {
		return base
	}
	hasWallpaper := ThemeHasWallpaper(th)
	if th.ID == "default" && !hasWallpaper && th.Backdrop == "adaptive" && th.SidebarMaterial == "auto" {
		return base
	}

	var col *themes.Colors
	if dark {
		col = th.Dark
		if col == nil {
			col = th.Light
		}
	} else {
		col = th.Light
		if col == nil {
			col = th.Dark
		}
	}
	if col == nil {
		return base
	}

	parse := func(hexStr string, fallback style.Color) style.Color {
		s := strings.TrimSpace(hexStr)
		if s == "" {
			return fallback
		}
		c, err := style.ParseHex(s)
		if err != nil {
			return fallback
		}
		return c
	}

	k := base
	k.Dark = dark
	k.Ground = parse(col.Ground, base.Ground)
	k.Raise = parse(col.Surface, base.Raise)
	k.Fg = parse(col.Fg, base.Fg)
	k.Muted = parse(col.Muted, base.Muted)

	if strings.EqualFold(strings.TrimSpace(col.Accent), "system") {
		k.AccentIsSystem = true
		if osAccent.IsSet() && osAccent.A > 0 {
			k.Accent = osAccent.Alpha(1)
		} else {
			k.Accent = base.Accent
		}
	} else {
		k.Accent = parse(col.Accent, base.Accent)
	}

	// Derive optional surfaces and ink from core ground/surface/fg when omitted.
	if strings.TrimSpace(col.Ink) != "" {
		k.Ink = parse(col.Ink, base.Ink)
	} else if dark {
		k.Ink = k.Ground.Mix(style.RGB(0, 0, 0), 0.28)
	} else {
		k.Ink = k.Ground.Mix(k.Fg, 0.04)
	}
	if strings.TrimSpace(col.SurfaceAlt) != "" {
		k.Raise2 = parse(col.SurfaceAlt, base.Raise2)
	} else if dark {
		k.Raise2 = k.Raise.Mix(k.Fg, 0.06)
	} else {
		k.Raise2 = k.Raise.Mix(k.Fg, 0.045)
	}
	if strings.TrimSpace(col.Sidebar) != "" {
		k.SidebarBg = parse(col.Sidebar, k.Ground.Mix(k.Raise, 0.55))
	} else {
		k.SidebarBg = k.Ground.Mix(k.Raise, 0.55)
	}

	// Hairlines and tertiary text.
	if strings.TrimSpace(col.Line) != "" {
		k.Line = parse(col.Line, base.Line)
		if k.Line.A == 255 {
			k.Line = k.Line.Alpha(0.18)
		}
		k.Line2 = k.Line.Alpha(min(float32(1), float32(k.Line.A)/255*1.75))
	} else {
		k.Line = k.Fg.Alpha(0.09)
		k.Line2 = k.Fg.Alpha(0.16)
	}
	if strings.TrimSpace(col.Faint) != "" {
		k.Faint = parse(col.Faint, base.Faint)
	} else {
		k.Faint = k.Muted.Mix(k.Ground, 0.22)
	}

	// Accent ink + soft fill (WCAG guarded).
	if strings.TrimSpace(col.AccentInk) != "" {
		k.AccentInk = parse(col.AccentInk, bestInkOn(k.Accent, k.Ink))
	} else {
		k.AccentInk = bestInkOn(k.Accent, k.Ink)
	}
	softA := float32(0.12)
	if dark {
		softA = 0.16
	}
	k.AccentSoft = k.Accent.Alpha(softA)

	// Pill (high-contrast primary CTA) + PillInk.
	if strings.TrimSpace(col.Pill) != "" {
		k.Pill = parse(col.Pill, k.Fg)
	} else {
		k.Pill = k.Fg
	}
	if strings.TrimSpace(col.PillInk) != "" {
		k.PillInk = parse(col.PillInk, bestInkOn(k.Pill, k.Ground))
	} else {
		k.PillInk = bestInkOn(k.Pill, k.Ground)
	}

	// Semantic status roles.
	k.OK = parse(col.OK, base.OK)
	k.Warn = parse(col.Warn, base.Warn)
	k.Bad = parse(col.Bad, base.Bad)
	k.Skip = parse(col.Skip, base.Skip)
	statusSoft := float32(0.10)
	if dark {
		statusSoft = 0.14
	}
	k.OKSoft = k.OK.Alpha(statusSoft)
	k.WarnSoft = k.Warn.Alpha(statusSoft)
	k.BadSoft = k.Bad.Alpha(statusSoft)

	// Neutral interactive fills.
	washA := float32(0.05)
	if dark {
		washA = 0.06
	}
	k.Wash = k.Fg.Alpha(washA)
	k.Track = k.Fg.Alpha(0.10)

	// Sidebar tiles.
	if col.UnifiedTiles {
		k.TileHome = k.Accent
		k.TileQueue = k.Accent.Mix(k.Fg, 0.10)
		k.TileLibrary = k.Accent.Mix(k.Ink, 0.10)
		k.TileSystem = k.OK
		k.TileSettings = k.Muted
		k.TileDisk = k.Warn
	}
	k.TileHome = parse(col.TileHome, k.TileHome)
	k.TileQueue = parse(col.TileQueue, k.TileQueue)
	k.TileLibrary = parse(col.TileLibrary, k.TileLibrary)
	k.TileSystem = parse(col.TileSystem, k.TileSystem)
	k.TileSettings = parse(col.TileSettings, k.TileSettings)
	k.TileDisk = parse(col.TileDisk, k.TileDisk)

	// Backdrop & sidebar material policy.
	k.BackdropMode = th.Backdrop
	if k.BackdropMode == "" {
		k.BackdropMode = "adaptive"
	}
	k.SidebarMaterial = th.SidebarMaterial
	if k.SidebarMaterial == "" {
		k.SidebarMaterial = "auto"
	}
	k.NonDefaultCanvas = th.ID != "default"

	// Wallpaper glass translucency for cards and sidebar.
	k.HasWallpaper = hasWallpaper
	if hasWallpaper {
		cardOp := ThemeBackgroundCardOpacity(th)
		k.CardOpacity = cardOp
		k.Raise = k.Raise.Alpha(cardOp)
		k.Raise2 = k.Raise2.Alpha(min(float32(1), cardOp+0.08))
		k.SidebarBg = k.SidebarBg.Alpha(min(float32(1), cardOp+0.04))
	} else {
		k.CardOpacity = 1
	}

	return k
}

func bestInkOn(bg, darkCand style.Color) style.Color {
	white := style.Hex("#ffffff")
	nearBlack := style.Hex("#12131a")
	best := white
	bestC := Contrast(white, bg)
	if c := Contrast(nearBlack, bg); c > bestC {
		best, bestC = nearBlack, c
	}
	if darkCand.A == 255 {
		if c := Contrast(darkCand, bg); c >= 7.0 && c >= bestC-0.5 {
			best = darkCand
		}
	}
	return best
}

// ThemeHasWallpaper reports whether th enables a visible wallpaper layer.
func ThemeHasWallpaper(th *themes.Theme) bool {
	if th == nil || th.Background == nil {
		return false
	}
	switch th.Background.Mode {
	case "album":
		return true
	case "image":
		return strings.TrimSpace(th.Background.AssetID) != "" || strings.TrimSpace(th.Background.ImageURL) != ""
	default:
		return false
	}
}

// ThemeBackgroundBlur returns the effective blur radius in DIPs (default 14).
func ThemeBackgroundBlur(th *themes.Theme) float32 {
	if th == nil || th.Background == nil || th.Background.Blur == nil {
		return 14
	}
	return max(float32(0), min(float32(48), *th.Background.Blur))
}

// ThemeBackgroundDim returns the effective veil opacity over the background image.
func ThemeBackgroundDim(th *themes.Theme, dark bool) float32 {
	if th != nil && th.Background != nil && th.Background.Dim != nil {
		return max(float32(0), min(float32(0.95), *th.Background.Dim))
	}
	if dark {
		return 0.58
	}
	return 0.68
}

// ThemeBackgroundCardOpacity returns the effective card/sidebar opacity over wallpaper.
func ThemeBackgroundCardOpacity(th *themes.Theme) float32 {
	if th != nil && th.Background != nil && th.Background.CardOpacity != nil {
		return max(float32(0.35), min(float32(1), *th.Background.CardOpacity))
	}
	return 0.78
}

// PreviewTheme builds a *ui.Theme for rendering miniature theme gallery cards
// via ui.Themed without touching the window's active theme.
func PreviewTheme(th *themes.Theme, dark bool, osAccent style.Color) *ui.Theme {
	k := CompileTokens(th, dark, osAccent)
	return themeFromTokens(&k, 0)
}

// FormatHex formats c as #rrggbb (or #rrggbbaa when translucent).
func FormatHex(c style.Color) string {
	if c.A == 255 {
		return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
	}
	return fmt.Sprintf("#%02x%02x%02x%02x", c.R, c.G, c.B, c.A)
}

func ptrFloat32(v float32) *float32 { return &v }

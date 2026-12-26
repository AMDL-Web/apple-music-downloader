// Package themes defines AMDL's declarative custom theme contract and a
// thread-safe store for persisting and syncing custom themes and background
// image assets across Desktop and WASM clients.
package themes

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// SchemaVersion is the current JSON schema version for custom themes.
const SchemaVersion = 1

// MaxAssetBytes bounds uploaded background images (12 MiB).
const MaxAssetBytes = 12 << 20

// Sentinel errors returned by Store operations.
var (
	ErrNotFound      = errors.New("theme not found")
	ErrAssetNotFound = errors.New("theme asset not found")
	ErrInvalid       = errors.New("invalid theme")
	ErrTooLarge      = errors.New("theme asset exceeds size limit")
	ErrUnsupported   = errors.New("unsupported image format (want PNG, JPEG, or WebP)")
)

// BuiltinIDs lists the immutable built-in theme preset IDs shipped with AMDL.
var BuiltinIDs = []string{
	"default",
	"apple-music",
	"album-glass",
	"oled",
	"warm-vinyl",
}

var builtinSet = func() map[string]bool {
	m := make(map[string]bool, len(BuiltinIDs))
	for _, id := range BuiltinIDs {
		m[id] = true
	}
	return m
}()

// IsBuiltin reports whether id names one of AMDL's built-in theme presets.
func IsBuiltin(id string) bool { return builtinSet[id] }

var (
	idPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	assetPattern = regexp.MustCompile(`^[a-f0-9]{64}\.(png|jpg|webp)$`)
)

// Colors defines one appearance variant's semantic palette.
// Core fields (Ground, Surface, Fg, Muted, Accent, optional Pill) drive the
// look; omitted optional fields are auto-derived with WCAG contrast guards.
type Colors struct {
	Ground  string `json:"ground"`
	Surface string `json:"surface"`
	Fg      string `json:"fg"`
	Muted   string `json:"muted"`
	Accent  string `json:"accent"`
	Pill    string `json:"pill,omitempty"`

	Ink          string `json:"ink,omitempty"`
	SurfaceAlt   string `json:"surface_alt,omitempty"`
	Sidebar      string `json:"sidebar,omitempty"`
	Line         string `json:"line,omitempty"`
	Faint        string `json:"faint,omitempty"`
	AccentInk    string `json:"accent_ink,omitempty"`
	PillInk      string `json:"pill_ink,omitempty"`
	OK           string `json:"ok,omitempty"`
	Warn         string `json:"warn,omitempty"`
	Bad          string `json:"bad,omitempty"`
	Skip         string `json:"skip,omitempty"`
	TileHome     string `json:"tile_home,omitempty"`
	TileQueue    string `json:"tile_queue,omitempty"`
	TileLibrary  string `json:"tile_library,omitempty"`
	TileSystem   string `json:"tile_system,omitempty"`
	TileSettings string `json:"tile_settings,omitempty"`
	TileDisk     string `json:"tile_disk,omitempty"`
	UnifiedTiles bool   `json:"unified_tiles,omitempty"`
}

// Background configures optional custom wallpaper or album-artwork backdrop.
type Background struct {
	// Mode is "", "none", "image", or "album".
	Mode string `json:"mode,omitempty"`
	// AssetID references a backend-hosted uploaded image (/api/v1/themes/assets/{asset_id}).
	AssetID string `json:"asset_id,omitempty"`
	// ImageURL is an optional direct image URL when Mode == "image" and AssetID is empty.
	ImageURL string `json:"image_url,omitempty"`
	// Blur is Gaussian blur radius in DIPs (0..48).
	Blur *float32 `json:"blur,omitempty"`
	// Dim is ground tint veil opacity over the background image (0.15..0.90).
	Dim *float32 `json:"dim,omitempty"`
	// CardOpacity scales card/sidebar surface opacity over the background (0.55..1.0).
	CardOpacity *float32 `json:"card_opacity,omitempty"`
}

// Theme is one custom theme document persisted and synced across clients.
type Theme struct {
	Version         int         `json:"version"`
	ID              string      `json:"id"`
	Name            string      `json:"name"`
	Backdrop        string      `json:"backdrop,omitempty"`         // "", "adaptive", "subtle", "off"
	SidebarMaterial string      `json:"sidebar_material,omitempty"` // "", "auto", "solid", "vibrancy"
	Dark            *Colors     `json:"dark,omitempty"`
	Light           *Colors     `json:"light,omitempty"`
	Background      *Background `json:"background,omitempty"`
	DarkBackground  *Background `json:"dark_background,omitempty"`
	LightBackground *Background `json:"light_background,omitempty"`
	UpdatedAt       time.Time   `json:"updated_at,omitempty"`
}

// BackgroundFor returns the background config for the requested dark/light
// side, falling back to the legacy shared Background when side-specific config
// is omitted.
func (t *Theme) BackgroundFor(dark bool) *Background {
	if t == nil {
		return nil
	}
	if dark {
		if t.DarkBackground != nil {
			return t.DarkBackground
		}
		return t.Background
	}
	if t.LightBackground != nil {
		return t.LightBackground
	}
	return t.Background
}

// Selection records the active synced theme selection across clients.
type Selection struct {
	ThemeID      string `json:"theme_id,omitempty"`
	LightThemeID string `json:"light_theme_id,omitempty"`
	DarkThemeID  string `json:"dark_theme_id,omitempty"`
}

// Snapshot is the GET /api/v1/themes payload.
type Snapshot struct {
	Active Selection `json:"active"`
	Themes []Theme   `json:"themes"`
}

// AssetMeta describes an uploaded background image stored on the backend.
type AssetMeta struct {
	AssetID     string `json:"asset_id"`
	URL         string `json:"url"`
	ContentType string `json:"content_type"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	Bytes       int64  `json:"bytes"`
}

// AssetURL returns the API path serving assetID.
func AssetURL(assetID string) string {
	return "/api/v1/themes/assets/" + assetID
}

// ValidateID checks whether id is a valid theme slug.
func ValidateID(id string) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("%w: id %q must match [a-z0-9][a-z0-9-]{0,63}", ErrInvalid, id)
	}
	return nil
}

// ValidateAssetID checks whether id is a valid content-addressed asset filename.
func ValidateAssetID(id string) error {
	if !assetPattern.MatchString(id) {
		return fmt.Errorf("%w: invalid asset id %q", ErrInvalid, id)
	}
	return nil
}

// ValidateHex checks a #rgb, #rgba, #rrggbb, or #rrggbbaa color string.
func ValidateHex(s string) error {
	h := strings.TrimPrefix(strings.TrimSpace(s), "#")
	switch len(h) {
	case 3, 4, 6, 8:
	default:
		return fmt.Errorf("%w: color %q must be #rgb, #rgba, #rrggbb, or #rrggbbaa", ErrInvalid, s)
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		ok := ('0' <= c && c <= '9') || ('a' <= c && c <= 'f') || ('A' <= c && c <= 'F')
		if !ok {
			return fmt.Errorf("%w: invalid hex color %q", ErrInvalid, s)
		}
	}
	return nil
}

// NormalizeAndValidate checks t's fields and normalizes defaults.
func NormalizeAndValidate(t *Theme) error {
	if t == nil {
		return fmt.Errorf("%w: nil theme", ErrInvalid)
	}
	if t.Version == 0 {
		t.Version = SchemaVersion
	}
	if t.Version != SchemaVersion {
		return fmt.Errorf("%w: unsupported version %d (want %d)", ErrInvalid, t.Version, SchemaVersion)
	}
	t.ID = strings.TrimSpace(t.ID)
	if err := ValidateID(t.ID); err != nil {
		return err
	}
	t.Name = strings.TrimSpace(t.Name)
	if t.Name == "" {
		return fmt.Errorf("%w: name is required", ErrInvalid)
	}
	if len(t.Name) > 80 {
		return fmt.Errorf("%w: name must be at most 80 bytes", ErrInvalid)
	}
	switch t.Backdrop {
	case "", "adaptive", "subtle", "off":
	default:
		return fmt.Errorf("%w: unknown backdrop %q", ErrInvalid, t.Backdrop)
	}
	switch t.SidebarMaterial {
	case "", "auto", "solid", "vibrancy":
	default:
		return fmt.Errorf("%w: unknown sidebar_material %q", ErrInvalid, t.SidebarMaterial)
	}
	if t.Dark == nil && t.Light == nil {
		return fmt.Errorf("%w: at least one of dark or light palette is required", ErrInvalid)
	}
	if t.Dark != nil {
		if err := validateColors("dark", t.Dark); err != nil {
			return err
		}
	}
	if t.Light != nil {
		if err := validateColors("light", t.Light); err != nil {
			return err
		}
	}
	if t.Background != nil {
		if err := validateBackground(t.Background); err != nil {
			return err
		}
	}
	if t.DarkBackground != nil {
		if err := validateBackground(t.DarkBackground); err != nil {
			return err
		}
	}
	if t.LightBackground != nil {
		if err := validateBackground(t.LightBackground); err != nil {
			return err
		}
	}
	return nil
}

func validateColors(side string, c *Colors) error {
	req := func(field, val string) error {
		if strings.TrimSpace(val) == "" {
			return fmt.Errorf("%w: %s.%s is required", ErrInvalid, side, field)
		}
		return ValidateHex(val)
	}
	if err := req("ground", c.Ground); err != nil {
		return err
	}
	if err := req("surface", c.Surface); err != nil {
		return err
	}
	if err := req("fg", c.Fg); err != nil {
		return err
	}
	if err := req("muted", c.Muted); err != nil {
		return err
	}
	if strings.EqualFold(strings.TrimSpace(c.Accent), "system") {
		c.Accent = "system"
	} else if err := req("accent", c.Accent); err != nil {
		return err
	}
	opt := func(field, val string) error {
		if strings.TrimSpace(val) == "" {
			return nil
		}
		if err := ValidateHex(val); err != nil {
			return fmt.Errorf("%w: %s.%s: %v", ErrInvalid, side, field, err)
		}
		return nil
	}
	for _, f := range []struct {
		name string
		val  string
	}{
		{"pill", c.Pill},
		{"ink", c.Ink},
		{"surface_alt", c.SurfaceAlt},
		{"sidebar", c.Sidebar},
		{"line", c.Line},
		{"faint", c.Faint},
		{"accent_ink", c.AccentInk},
		{"pill_ink", c.PillInk},
		{"ok", c.OK},
		{"warn", c.Warn},
		{"bad", c.Bad},
		{"skip", c.Skip},
		{"tile_home", c.TileHome},
		{"tile_queue", c.TileQueue},
		{"tile_library", c.TileLibrary},
		{"tile_system", c.TileSystem},
		{"tile_settings", c.TileSettings},
		{"tile_disk", c.TileDisk},
	} {
		if err := opt(f.name, f.val); err != nil {
			return err
		}
	}
	return nil
}

func validateBackground(bg *Background) error {
	switch bg.Mode {
	case "", "none", "image", "album":
	default:
		return fmt.Errorf("%w: unknown background.mode %q", ErrInvalid, bg.Mode)
	}
	if bg.AssetID != "" {
		if err := ValidateAssetID(bg.AssetID); err != nil {
			return err
		}
	}
	bg.ImageURL = strings.TrimSpace(bg.ImageURL)
	if bg.ImageURL != "" {
		low := strings.ToLower(bg.ImageURL)
		if !strings.HasPrefix(low, "https://") && !strings.HasPrefix(low, "http://") && !strings.HasPrefix(bg.ImageURL, "/api/v1/themes/assets/") {
			return fmt.Errorf("%w: background.image_url must use http(s) or a theme asset path", ErrInvalid)
		}
	}
	if bg.Blur != nil && (*bg.Blur < 0 || *bg.Blur > 48) {
		return fmt.Errorf("%w: background.blur must be in [0, 48]", ErrInvalid)
	}
	if bg.Dim != nil && (*bg.Dim < 0 || *bg.Dim > 0.95) {
		return fmt.Errorf("%w: background.dim must be in [0, 0.95]", ErrInvalid)
	}
	if bg.CardOpacity != nil && (*bg.CardOpacity < 0.35 || *bg.CardOpacity > 1) {
		return fmt.Errorf("%w: background.card_opacity must be in [0.35, 1]", ErrInvalid)
	}
	return nil
}

// CloneBackground returns a deep copy of bg (including Blur/Dim/CardOpacity
// pointers), or nil if bg is nil.
func CloneBackground(bg *Background) *Background {
	if bg == nil {
		return nil
	}
	cp := *bg
	if cp.Blur != nil {
		v := *cp.Blur
		cp.Blur = &v
	}
	if cp.Dim != nil {
		v := *cp.Dim
		cp.Dim = &v
	}
	if cp.CardOpacity != nil {
		v := *cp.CardOpacity
		cp.CardOpacity = &v
	}
	return &cp
}

// Clone returns a deep copy of t.
func (t Theme) Clone() Theme {
	out := t
	if t.Dark != nil {
		cp := *t.Dark
		out.Dark = &cp
	}
	if t.Light != nil {
		cp := *t.Light
		out.Light = &cp
	}
	out.Background = CloneBackground(t.Background)
	out.DarkBackground = CloneBackground(t.DarkBackground)
	out.LightBackground = CloneBackground(t.LightBackground)
	return out
}

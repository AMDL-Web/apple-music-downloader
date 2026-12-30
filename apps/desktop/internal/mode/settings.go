// Package mode decides where downloads run: on a remote amdl the app only
// shows and controls, or on this computer, where the app runs the backend
// natively in-process. It keeps the app's settings and directories, starts and
// stops the embedded backend, and tests connections.
package mode

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"amdl/apps/desktop/internal/playerstate"
)

// Kind names a mode.
type Kind string

// The two modes; the empty Kind is a first launch that has chosen none.
const (
	Remote     Kind = "remote"
	Standalone Kind = "standalone"
)

// Update channel identifiers persisted in settings.json.
const (
	UpdateChannelStable = "stable"
	UpdateChannelRC     = "rc"
	UpdateChannelMain   = "main"
)

// SupportsMainUpdateChannel reports whether goos/goarch receives signed Main
// desktop update builds. Only Apple Silicon macOS and Linux x86_64 ship Main
// desktop archives; other platforms hide and disallow Main.
func SupportsMainUpdateChannel(goos, goarch string) bool {
	return (goos == "darwin" && goarch == "arm64") || (goos == "linux" && goarch == "amd64")
}

// ParseUpdateChannel parses a canonical update channel name (case-insensitive).
func ParseUpdateChannel(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case UpdateChannelStable:
		return UpdateChannelStable, true
	case UpdateChannelRC:
		return UpdateChannelRC, true
	case UpdateChannelMain:
		return UpdateChannelMain, true
	default:
		return "", false
	}
}

// NormalizeUpdateChannelForTarget returns a valid update channel for
// goos/goarch, defaulting invalid values to stable and clamping main to stable
// on platforms without signed Main builds.
func NormalizeUpdateChannelForTarget(raw, goos, goarch string) string {
	ch, ok := ParseUpdateChannel(raw)
	if !ok {
		return UpdateChannelStable
	}
	if ch == UpdateChannelMain && !SupportsMainUpdateChannel(goos, goarch) {
		return UpdateChannelStable
	}
	return ch
}

// ResolveSavedUpdateChannel migrates persisted update channel preferences for
// goos/goarch: an explicit update_channel takes precedence over the legacy
// include_prereleases boolean (true -> rc, false/absent -> stable), and main
// is restricted to supported platforms.
func ResolveSavedUpdateChannel(explicit *string, legacyPrereleases *bool, goos, goarch string) string {
	if explicit != nil {
		if ch, ok := ParseUpdateChannel(*explicit); ok {
			return NormalizeUpdateChannelForTarget(ch, goos, goarch)
		}
	}
	if legacyPrereleases != nil && *legacyPrereleases {
		return UpdateChannelRC
	}
	return UpdateChannelStable
}

// ConvertSettings are the choices of the Convert screen. Source is empty while
// it follows the download folder.
type ConvertSettings struct {
	Source     string `json:"source,omitempty"`
	Dest       string `json:"dest,omitempty"`
	Format     string `json:"format,omitempty"`
	Bitrate    int    `json:"bitrate,omitempty"`
	SampleRate int    `json:"sample_rate,omitempty"`
	Channels   int    `json:"channels,omitempty"`
}

// Settings are the app's own preferences, kept in settings.json in the user
// data directory. The embedded backend's config.yaml is generated from them.
type Settings struct {
	Mode Kind `json:"mode"`
	// RemoteURL is the address of the amdl the remote mode uses.
	RemoteURL string `json:"remote_url,omitempty"`
	// KeepAwake keeps the computer from idle sleep while downloads run.
	KeepAwake bool `json:"keep_awake"`
	// Notify shows a notification when a download finishes or fails.
	Notify bool `json:"notify"`
	// Theme is "system", "light" or "dark".
	Theme string `json:"theme,omitempty"`
	// Font selects the interface font: "" / "system" follows the platform UI
	// font, while "plex" enables the optional IBM Plex Sans SC / JP pack on
	// Linux, Windows, and /wasm/ browser console sessions.
	Font string `json:"font,omitempty"`
	// HideSidebar keeps the main window's sidebar closed.
	HideSidebar bool `json:"hide_sidebar,omitempty"`
	// ReleaseDateFull expands the album screen's Released figure from the
	// default four-digit year (YYYY) to the dot-separated full date (YYYY.MM.DD).
	ReleaseDateFull bool `json:"release_date_full,omitempty"`
	// RecognizeAutoPlay automatically continues live playback at the matched
	// real-time timestamp once a live recognition match finishes prefetching.
	RecognizeAutoPlay bool `json:"recognize_auto_play,omitempty"`
	// Convert is what the Convert screen was last set to.
	Convert ConvertSettings `json:"convert,omitzero"`
	// Preferences for the separately installed native audio component.
	playerstate.AudioPreferences
	LyricDetail string `json:"player_lyric_detail,omitempty"`
	// LyricSize stores the relative lyric font-size percentage as a decimal
	// string in [LyricSizeMin, LyricSizeMax] (e.g. "85", "108", "130"), or ""
	// for the standard 100% size.
	LyricSize string `json:"player_lyric_size,omitempty"`
	// SubtitleOffsetMS stores the player-level MV subtitle timing offset in
	// milliseconds within [SubtitleOffsetMinMS, SubtitleOffsetMaxMS]. Positive
	// values delay subtitles (show later); negative values advance them.
	SubtitleOffsetMS int `json:"player_subtitle_offset_ms,omitempty"`
	// QualityMenu stores comma-separated pinned stream slots for the player
	// quality popover in display order (kept as a comparable string so Settings
	// stays comparable).
	QualityMenu string `json:"player_quality_menu,omitempty"`
	// NotchPlayer shows the macOS mini player around the display's camera housing.
	NotchPlayer bool `json:"notch_player,omitempty"`
	// NotchActivity shows the cover and audio level wings beside the notch while
	// music plays, which can cover adjacent menu bar icons.
	NotchActivity bool `json:"notch_activity"`
	// NotchVirtual keeps a virtual notch visible at the top of displays without
	// a physical camera housing; when off, resting the pointer at top center opens it.
	NotchVirtual bool `json:"notch_virtual,omitempty"`
	// NotchGreeted records that the one-time first-playback notch greeting has
	// already been shown on macOS.
	NotchGreeted bool `json:"notch_greeted,omitempty"`
	// ShareExtensionInitialized records that AMDL has already checked and, when
	// undecided, auto-enabled its bundled macOS Share Extension once so later
	// manual disables in System Settings are never overridden.
	ShareExtensionInitialized bool `json:"share_extension_initialized,omitempty"`
	// AutoCheckUpdates checks for newer desktop releases in the background.
	AutoCheckUpdates bool `json:"auto_check_updates"`
	// AutoDownloadUpdates downloads and installs updates found in the
	// background without asking; they apply on the next launch.
	AutoDownloadUpdates bool `json:"auto_download_updates"`
	// UpdateChannel selects which desktop release stream updates follow:
	// "stable", "rc", or (on darwin/arm64 and linux/amd64) "main".
	UpdateChannel string `json:"update_channel"`
	// SkippedVersion is a version the user asked background update checks
	// not to prompt for again.
	SkippedVersion string `json:"skipped_version,omitempty"`
	// V24UpgradeDismissed records that the one-time v2.3 -> v2.4 legacy
	// wrapper cleanup guide has been completed or dismissed.
	V24UpgradeDismissed bool `json:"v24_upgrade_dismissed,omitempty"`
	// DismissedUpgrades holds comma-separated upgrade guide tool IDs dismissed
	// on this client (kept as a comparable string so Settings stays comparable).
	DismissedUpgrades string `json:"dismissed_upgrades,omitempty"`
	// LastSeenVersion records the latest release major.minor (e.g. "2.5") whose
	// post-update welcome guide has been completed or skipped (or initialized on
	// a fresh install).
	LastSeenVersion string `json:"last_seen_version,omitempty"`
	// PendingWelcomeVersion records a release major.minor written right before
	// an in-app updater relaunch so the restarted process opens directly onto
	// the release welcome guide on frame 1.
	PendingWelcomeVersion string `json:"pending_welcome_version,omitempty"`
}

// ReleaseMinor extracts "major.minor" (e.g. "2.5") from clean release or
// prerelease tags (v2.5.0, 2.5.1, v2.5.0-rc.1) and returns "" for dev, 0.0.0,
// or git-describe snapshots.
func ReleaseMinor(raw string) string {
	v := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if v == "" || v == "dev" || strings.Contains(v, "-dirty") || hasGitDescribeSuffix(v) {
		return ""
	}
	core := v
	if i := strings.IndexAny(core, "-+"); i >= 0 {
		core = core[:i]
	}
	if core == "0.0.0" {
		return ""
	}
	parts := strings.Split(core, ".")
	if len(parts) < 2 {
		return ""
	}
	for _, p := range parts[:2] {
		if p == "" {
			return ""
		}
		for _, ch := range p {
			if ch < '0' || ch > '9' {
				return ""
			}
		}
	}
	return parts[0] + "." + parts[1]
}

// IsPrerelease reports whether raw is a prerelease version such as v2.5.0-rc.5.
func IsPrerelease(raw string) bool {
	v := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if ReleaseMinor(v) == "" {
		return false
	}
	if idx := strings.IndexByte(v, '+'); idx >= 0 {
		v = v[:idx]
	}
	return strings.ContainsRune(v, '-')
}

func hasGitDescribeSuffix(v string) bool {
	idx := strings.Index(v, "-g")
	if idx <= 1 {
		return false
	}
	prev := strings.LastIndexByte(v[:idx], '-')
	if prev < 0 || prev+1 >= idx {
		return false
	}
	for _, ch := range v[prev+1 : idx] {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}

// ShouldForceWelcomeOnUpdate reports whether relaunching from currentRaw into
// installedRaw should open directly onto the release welcome guide (either a
// new major.minor release, or graduating from a prerelease to a stable build).
func ShouldForceWelcomeOnUpdate(currentRaw, installedRaw string) bool {
	nextMinor := ReleaseMinor(installedRaw)
	if nextMinor == "" {
		return false
	}
	curMinor := ReleaseMinor(currentRaw)
	if curMinor != nextMinor {
		return true
	}
	return IsPrerelease(currentRaw) && !IsPrerelease(installedRaw)
}

// ShouldShowReleaseWelcome reports whether an existing configured install
// should land directly on the post-update welcome guide on launch.
func (s Settings) ShouldShowReleaseWelcome(currentVersion string) bool {
	if s.Mode == "" {
		return false
	}
	minor := ReleaseMinor(currentVersion)
	if minor == "" {
		return false
	}
	if s.PendingWelcomeVersion != "" && s.PendingWelcomeVersion == minor {
		return true
	}
	return s.LastSeenVersion != minor
}

// MarkReleaseWelcomeSeen records currentVersion's minor release as seen and
// clears any pending relaunch welcome marker.
func (s *Settings) MarkReleaseWelcomeSeen(currentVersion string) {
	if minor := ReleaseMinor(currentVersion); minor != "" {
		s.LastSeenVersion = minor
	}
	s.PendingWelcomeVersion = ""
}

// UpgradeDismissed reports whether upgrade guide id has been dismissed.
func (s Settings) UpgradeDismissed(id string) bool {
	if id == "v2.4-legacy-wrapper" && s.V24UpgradeDismissed {
		return true
	}
	if id == "" || s.DismissedUpgrades == "" {
		return false
	}
	for _, item := range strings.Split(s.DismissedUpgrades, ",") {
		if strings.TrimSpace(item) == id {
			return true
		}
	}
	return false
}

// DismissUpgrade records id in DismissedUpgrades without duplicates.
func (s *Settings) DismissUpgrade(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	if id == "v2.4-legacy-wrapper" {
		s.V24UpgradeDismissed = true
	}
	if s.UpgradeDismissed(id) {
		return
	}
	if s.DismissedUpgrades == "" {
		s.DismissedUpgrades = id
	} else {
		s.DismissedUpgrades += "," + id
	}
}

// LegacyAccount is one pre-2.4 wrapper account entry found in the local DB.
type LegacyAccount struct {
	ID     string
	Name   string
	Region string
}

// LegacyWrapper summarizes pre-2.4 local wrapper leftovers detected on launch.
type LegacyWrapper struct {
	WrapperAddress  string
	HasWrapperToken bool
	HasWrapperDir   bool
	Accounts        []LegacyAccount
	PrefillEmail    string
}

// HasAnything reports whether any legacy local wrapper artifact was detected.
func (l *LegacyWrapper) HasAnything() bool {
	if l == nil {
		return false
	}
	return l.WrapperAddress != "" || l.HasWrapperDir || len(l.Accounts) > 0
}

// Lyric font-size percentage bounds and presets stored in Settings.LyricSize.
// Empty string ("") represents the standard 100% size.
const (
	LyricSizeMin        = 50
	LyricSizeMax        = 200
	LyricSizeDefaultPct = 100
	LyricSizeSmall      = "85"
	LyricSizeStandard   = ""
	LyricSizeLarge      = "115"
	LyricSizeExtraLarge = "130"

	// Player-level MV subtitle timing offset bounds and step in milliseconds.
	SubtitleOffsetMinMS  = -5000
	SubtitleOffsetMaxMS  = 5000
	SubtitleOffsetStepMS = 100
)

// NormalizeSubtitleOffsetMS clamps a player-level subtitle timing offset to
// [SubtitleOffsetMinMS, SubtitleOffsetMaxMS].
func NormalizeSubtitleOffsetMS(ms int) int {
	if ms < SubtitleOffsetMinMS {
		return SubtitleOffsetMinMS
	}
	if ms > SubtitleOffsetMaxMS {
		return SubtitleOffsetMaxMS
	}
	return ms
}

// ParseLyricSize parses a user-entered or persisted lyric size percentage
// (50-200, optional trailing "%" or full-width "％", or empty for default 100%).
// It also accepts legacy named presets ("small", "standard", "large", "xlarge").
func ParseLyricSize(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimRight(s, "%％ \t")
	switch strings.ToLower(s) {
	case "", "standard", "default":
		return LyricSizeStandard, true
	case "small":
		return LyricSizeSmall, true
	case "large":
		return LyricSizeLarge, true
	case "xlarge":
		return LyricSizeExtraLarge, true
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < LyricSizeMin || n > LyricSizeMax {
		return "", false
	}
	if n == LyricSizeDefaultPct {
		return LyricSizeStandard, true
	}
	return strconv.Itoa(n), true
}

// NormalizeLyricSize maps any persisted or user-supplied lyric size value to a
// canonical percentage string, falling back to LyricSizeStandard ("").
func NormalizeLyricSize(raw string) string {
	v, ok := ParseLyricSize(raw)
	if !ok {
		return LyricSizeStandard
	}
	return v
}

// LyricSizePercent returns the canonical integer percentage (50-200) for raw.
func LyricSizePercent(raw string) int {
	v := NormalizeLyricSize(raw)
	if v == "" {
		return LyricSizeDefaultPct
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < LyricSizeMin || n > LyricSizeMax {
		return LyricSizeDefaultPct
	}
	return n
}

// DefaultSettings are a first launch's settings.
func DefaultSettings() Settings {
	return Settings{
		KeepAwake: true, Notify: true, Theme: "system",
		AutoCheckUpdates: true, UpdateChannel: UpdateChannelStable,
		NotchActivity: true,
		AudioPreferences: playerstate.AudioPreferences{
			SoundCheck: true,
			Spatial:    playerstate.SpatialPreferences{Dynamics: true},
		},
	}
}

const settingsFile = "settings.json"

// LoadSettings reads the settings in dir; a missing file gives the defaults.
func LoadSettings(dir string) (Settings, error) {
	s := DefaultSettings()
	raw, err := os.ReadFile(filepath.Join(dir, settingsFile))
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(raw, &s)
	var channelRaw struct {
		UpdateChannel      *string `json:"update_channel"`
		IncludePrereleases *bool   `json:"include_prereleases"`
	}
	_ = json.Unmarshal(raw, &channelRaw)
	s.UpdateChannel = ResolveSavedUpdateChannel(channelRaw.UpdateChannel, channelRaw.IncludePrereleases, runtime.GOOS, runtime.GOARCH)
	if s.LyricDetail != "translation" && s.LyricDetail != "pronunciation" {
		s.LyricDetail = ""
	}
	s.LyricSize = NormalizeLyricSize(s.LyricSize)
	s.SubtitleOffsetMS = NormalizeSubtitleOffsetMS(s.SubtitleOffsetMS)
	if strings.TrimSpace(s.QualityMenu) != "" {
		s.QualityMenu = playerstate.EncodeQualityMenu(playerstate.NormalizeQualityMenu(s.QualityMenu))
	}
	return s, err
}

// SaveSettings writes s to dir.
func SaveSettings(dir string, s Settings) error {
	s.UpdateChannel = NormalizeUpdateChannelForTarget(s.UpdateChannel, runtime.GOOS, runtime.GOARCH)
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(dir, settingsFile), append(raw, '\n'), 0o600)
}

// writeAtomic writes data through a temporary file and a rename, so a crash
// never leaves half a file.
func writeAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(perm); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

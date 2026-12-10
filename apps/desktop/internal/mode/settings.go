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
	"strings"
)

// Kind names a mode.
type Kind string

// The two modes; the empty Kind is a first launch that has chosen none.
const (
	Remote     Kind = "remote"
	Standalone Kind = "standalone"
)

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
	// HideSidebar keeps the main window's sidebar closed.
	HideSidebar bool `json:"hide_sidebar,omitempty"`
	// AutoCheckUpdates checks for newer desktop releases in the background.
	AutoCheckUpdates bool `json:"auto_check_updates"`
	// AutoDownloadUpdates downloads and installs updates found in the
	// background without asking; they apply on the next launch.
	AutoDownloadUpdates bool `json:"auto_download_updates"`
	// IncludePrereleases offers prerelease builds (such as -rc.1) alongside
	// final releases.
	IncludePrereleases bool `json:"include_prereleases,omitempty"`
	// SkippedVersion is a version the user asked background update checks
	// not to prompt for again.
	SkippedVersion string `json:"skipped_version,omitempty"`
	// V24UpgradeDismissed records that the one-time v2.3 -> v2.4 legacy
	// wrapper cleanup guide has been completed or dismissed.
	V24UpgradeDismissed bool `json:"v24_upgrade_dismissed,omitempty"`
	// DismissedUpgrades holds comma-separated upgrade guide tool IDs dismissed
	// on this client (kept as a comparable string so Settings stays comparable).
	DismissedUpgrades string `json:"dismissed_upgrades,omitempty"`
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

// DefaultSettings are a first launch's settings.
func DefaultSettings() Settings {
	return Settings{KeepAwake: true, Notify: true, Theme: "system", AutoCheckUpdates: true}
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
	return s, err
}

// SaveSettings writes s to dir.
func SaveSettings(dir string, s Settings) error {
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

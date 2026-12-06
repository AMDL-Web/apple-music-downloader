// Package mode decides where downloads run: on a remote amdl the app only
// shows and controls, or on this computer, where the app runs the backend
// in-process and only the wrapper is remote. It keeps the app's settings and
// directories, starts and stops the embedded backend, and tests connections.
package mode

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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
	// WrapperAddress is the wrapper the standalone backend decrypts with. It
	// is written to config.yaml only on the backend's first start and after
	// Apply changed it; afterwards config.yaml owns the address.
	WrapperAddress string `json:"wrapper_address,omitempty"`
	// WrapperElsewhere is the setup screen's "Another machine": the
	// standalone backend uses WrapperAddress even when a wrapper is
	// installed on this computer, and leaves that one stopped.
	WrapperElsewhere bool `json:"wrapper_elsewhere,omitempty"`
	// FFmpeg overrides the ffmpeg the standalone backend runs; empty means the
	// one ffmpeg.Find picks.
	FFmpeg string `json:"ffmpeg,omitempty"`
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
	// Nodes holds saved remote AMDL servers and decrypt-only wrapper nodes so
	// the user can switch views or dispatch downloads to any connected node.
	Nodes []SavedNode `json:"nodes,omitempty"`
	// DownloadTarget overrides which node receives downloads: "" (active node),
	// "local" (this computer), or a saved node URL.
	DownloadTarget string `json:"download_target,omitempty"`
	// KeepLocalRunning keeps this computer's embedded backend running while
	// viewing a remote AMDL server so local downloads and browser extensions
	// keep working seamlessly.
	KeepLocalRunning bool `json:"keep_local_running,omitempty"`
}

// SavedNode is one remembered remote AMDL server or decrypt-only wrapper node.
type SavedNode struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	// Kind is "amdl" (full server) or "wrapper" (decrypt-only core). Empty
	// defaults to "amdl".
	Kind string `json:"kind,omitempty"`
}

// AllNodes returns the deduplicated list of saved remote nodes, including
// RemoteURL if it is set and not already listed.
func (s Settings) AllNodes() []SavedNode {
	out := make([]SavedNode, 0, len(s.Nodes)+1)
	seen := map[string]bool{}
	for _, n := range s.Nodes {
		if n.URL == "" || seen[n.URL] {
			continue
		}
		seen[n.URL] = true
		out = append(out, n)
	}
	if s.RemoteURL != "" && !seen[s.RemoteURL] {
		out = append(out, SavedNode{Name: s.RemoteURL, URL: s.RemoteURL, Kind: "amdl"})
	}
	return out
}

// UpsertNode adds or updates a saved remote node matched by URL or Name.
func (s *Settings) UpsertNode(n SavedNode) {
	if n.URL == "" {
		return
	}
	if n.Name == "" {
		n.Name = n.URL
	}
	if n.Kind == "" {
		n.Kind = "amdl"
	}
	for i := range s.Nodes {
		if s.Nodes[i].URL == n.URL || s.Nodes[i].Name == n.Name {
			s.Nodes[i] = n
			return
		}
	}
	s.Nodes = append(s.Nodes, n)
}

// RemoveNode deletes any saved node matching url.
func (s *Settings) RemoveNode(u string) {
	kept := s.Nodes[:0]
	for _, n := range s.Nodes {
		if n.URL != u {
			kept = append(kept, n)
		}
	}
	s.Nodes = kept
	if s.DownloadTarget == u {
		s.DownloadTarget = ""
	}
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

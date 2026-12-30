package mode

import (
	"encoding/json"
	"slices"
)

// PinnedPlaylist is an Apple library playlist kept in the sidebar. It holds
// what the sidebar shows, so pins draw before the library is read.
type PinnedPlaylist struct {
	Account    string `json:"account,omitempty"`
	ID         string `json:"id"`
	CatalogID  string `json:"catalog_id,omitempty"`
	URL        string `json:"url,omitempty"`
	Name       string `json:"name"`
	ArtistName string `json:"artist_name,omitempty"`
	ArtworkURL string `json:"artwork_url,omitempty"`
	TrackCount int    `json:"track_count,omitempty"`
	Version    string `json:"version,omitempty"`
}

// Key tells pins apart: two accounts may hold the same playlist.
func (p PinnedPlaylist) Key() string { return p.Account + "\x00" + p.ID }

// DecodePins reads Settings.PinnedPlaylists, in the sidebar's order.
func DecodePins(s string) []PinnedPlaylist {
	var pins []PinnedPlaylist
	if s == "" || json.Unmarshal([]byte(s), &pins) != nil {
		return nil
	}
	seen := map[string]bool{}
	return slices.DeleteFunc(pins, func(p PinnedPlaylist) bool {
		drop := p.ID == "" || seen[p.Key()]
		seen[p.Key()] = true
		return drop
	})
}

// EncodePins is the inverse of DecodePins, "" for none.
func EncodePins(pins []PinnedPlaylist) string {
	if len(pins) == 0 {
		return ""
	}
	raw, err := json.Marshal(pins)
	if err != nil {
		return ""
	}
	return string(raw)
}

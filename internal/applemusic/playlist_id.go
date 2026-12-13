package applemusic

import "strings"

// PlaylistKind classifies an Apple Music playlist identifier by Apple's
// authoritative ID namespace prefix.
type PlaylistKind uint8

const (
	// PlaylistUnknown is an empty or unrecognized playlist identifier.
	PlaylistUnknown PlaylistKind = iota
	// PlaylistCatalogCurated is an Apple-curated catalog playlist ("pl.<...>").
	PlaylistCatalogCurated
	// PlaylistCatalogUser is a user-shared catalog playlist ("pl.u-<...>"),
	// whose custom cover lives in the owner's library (include=library).
	PlaylistCatalogUser
	// PlaylistLibrary is a personal library playlist ("p.<...>"), which does
	// not exist in the public catalog.
	PlaylistLibrary
)

const maxCatalogPlaylistSuffixLen = 200

// PlaylistID is a boundary-parsed Apple Music playlist identifier whose
// namespace is classified once on construction without heap allocation.
type PlaylistID struct {
	raw  string
	kind PlaylistKind
}

// ParsePlaylistID classifies raw into a typed PlaylistID. Surrounding
// whitespace is trimmed; empty or unrecognized values produce PlaylistUnknown.
func ParsePlaylistID(raw string) PlaylistID {
	id := strings.TrimSpace(raw)
	switch {
	case strings.HasPrefix(id, "pl.u-") && len(id) > len("pl.u-"):
		return PlaylistID{raw: id, kind: PlaylistCatalogUser}
	case strings.HasPrefix(id, "pl.") && len(id) > len("pl."):
		return PlaylistID{raw: id, kind: PlaylistCatalogCurated}
	case strings.HasPrefix(id, "p.") && len(id) > len("p."):
		return PlaylistID{raw: id, kind: PlaylistLibrary}
	default:
		return PlaylistID{raw: id, kind: PlaylistUnknown}
	}
}

// ParseCatalogPlaylistID parses raw and verifies it has the strict Apple Music
// catalog playlist identifier shape ("pl." followed by 1..200 safe path bytes).
func ParseCatalogPlaylistID(raw string) (PlaylistID, bool) {
	pid := ParsePlaylistID(raw)
	if !pid.ValidCatalog() {
		return PlaylistID{}, false
	}
	return pid, true
}

// String returns the trimmed playlist identifier.
func (p PlaylistID) String() string { return p.raw }

// Kind returns the classified playlist namespace.
func (p PlaylistID) Kind() PlaylistKind { return p.kind }

// IsCatalog reports whether p is a catalog playlist (curated or user-shared).
func (p PlaylistID) IsCatalog() bool {
	return p.kind == PlaylistCatalogCurated || p.kind == PlaylistCatalogUser
}

// IsUserShared reports whether p is a user-shared catalog playlist ("pl.u-...").
func (p PlaylistID) IsUserShared() bool { return p.kind == PlaylistCatalogUser }

// IsLibrary reports whether p is a personal library playlist ("p....").
func (p PlaylistID) IsLibrary() bool { return p.kind == PlaylistLibrary }

// NeedsLibraryCoverToken reports whether fetching this playlist's custom cover
// can benefit from a media-user-token (only user-shared pl.u-* playlists).
func (p PlaylistID) NeedsLibraryCoverToken() bool { return p.kind == PlaylistCatalogUser }

// ValidCatalog reports whether p is a syntactically valid catalog playlist ID
// suitable for interpolation into /v1/catalog/{storefront}/playlists/{id}.
func (p PlaylistID) ValidCatalog() bool {
	if !p.IsCatalog() {
		return false
	}
	suffix := p.raw[len("pl."):]
	if len(suffix) == 0 || len(suffix) > maxCatalogPlaylistSuffixLen {
		return false
	}
	for i := 0; i < len(suffix); i++ {
		c := suffix[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

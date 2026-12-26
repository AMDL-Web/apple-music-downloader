package domain

import "strings"

// The values of DownloadRequest.Include: which of an artist link's releases
// the request adds, matching Apple Music's native artist shelves.
const (
	// ArtistIncludeAll adds the artist's four primary shelves (albums,
	// singles, live and compilations), deduplicated and excluding appears_on.
	ArtistIncludeAll = "all"
	// ArtistIncludeAlbums adds only full-length albums (Apple full-albums).
	ArtistIncludeAlbums = "albums"
	// ArtistIncludeSingles adds only singles and EPs (Apple singles).
	ArtistIncludeSingles = "singles"
	// ArtistIncludeLive adds only live albums (Apple live-albums).
	ArtistIncludeLive = "live"
	// ArtistIncludeCompilations adds only compilations (Apple compilation-albums).
	ArtistIncludeCompilations = "compilations"
	// ArtistIncludeAppearsOn adds releases the artist appears on (Apple appears-on-albums).
	ArtistIncludeAppearsOn = "appears_on"
	// ArtistIncludeMusicVideos selects the artist's catalog music videos.
	ArtistIncludeMusicVideos = "music_videos"
	// ArtistIncludeRaw reads Apple's unfiltered /artists/{id}/albums relationship
	// directly (includes other-versions and appears_on). API/CLI/MCP only.
	ArtistIncludeRaw = "raw"
)

// ArtistSectionIncludes lists the five native Apple Music artist shelves in
// canonical display order.
var ArtistSectionIncludes = []string{
	ArtistIncludeAlbums,
	ArtistIncludeSingles,
	ArtistIncludeLive,
	ArtistIncludeCompilations,
	ArtistIncludeAppearsOn,
}

// ArtistPrimaryIncludes lists the four shelves that make up ArtistIncludeAll.
var ArtistPrimaryIncludes = []string{
	ArtistIncludeAlbums,
	ArtistIncludeSingles,
	ArtistIncludeLive,
	ArtistIncludeCompilations,
}

// ArtistAllSelectableIncludes lists every user-selectable artist shelf (album
// shelves plus music videos) in canonical display and serialization order.
var ArtistAllSelectableIncludes = []string{
	ArtistIncludeAlbums,
	ArtistIncludeSingles,
	ArtistIncludeLive,
	ArtistIncludeCompilations,
	ArtistIncludeAppearsOn,
	ArtistIncludeMusicVideos,
}

// ArtistSectionLabel returns the human-readable shelf label for an include key.
func ArtistSectionLabel(include string) string {
	switch include {
	case ArtistIncludeAll, "":
		return "All"
	case ArtistIncludeAlbums:
		return "Albums"
	case ArtistIncludeSingles:
		return "Singles & EPs"
	case ArtistIncludeLive:
		return "Live"
	case ArtistIncludeCompilations:
		return "Compilations"
	case ArtistIncludeAppearsOn:
		return "Appears On"
	case ArtistIncludeMusicVideos:
		return "Music Videos"
	default:
		return include
	}
}

// ParseArtistInclude normalizes include into a canonical artist shelf selector
// (mapping "" to ArtistIncludeAll) and reports false for unsupported values.
// Supports single shelf keys ("all", "albums", "singles", "live",
// "compilations", "appears_on", "music_videos", "raw"), comma-separated
// multi-shelf combinations (e.g. "albums,singles" or "albums,music_videos"),
// and "raw,music_videos" (unfiltered album relationship plus music videos).
func ParseArtistInclude(include string) (string, bool) {
	if include == "" {
		return ArtistIncludeAll, true
	}
	switch include {
	case ArtistIncludeAll, ArtistIncludeAlbums, ArtistIncludeSingles,
		ArtistIncludeLive, ArtistIncludeCompilations, ArtistIncludeAppearsOn,
		ArtistIncludeMusicVideos, ArtistIncludeRaw:
		return include, true
	}
	if !strings.Contains(include, ",") {
		return "", false
	}
	selected := make(map[string]bool)
	hasRaw := false
	hasAlbumShelf := false
	for _, raw := range strings.Split(include, ",") {
		switch raw {
		case ArtistIncludeRaw:
			hasRaw = true
		case ArtistIncludeAll:
			hasAlbumShelf = true
			for _, p := range ArtistPrimaryIncludes {
				selected[p] = true
			}
		case ArtistIncludeAlbums, ArtistIncludeSingles, ArtistIncludeLive,
			ArtistIncludeCompilations, ArtistIncludeAppearsOn:
			hasAlbumShelf = true
			selected[raw] = true
		case ArtistIncludeMusicVideos:
			selected[raw] = true
		default:
			return "", false
		}
	}
	if hasRaw {
		if hasAlbumShelf {
			return "", false
		}
		if selected[ArtistIncludeMusicVideos] {
			return ArtistIncludeRaw + "," + ArtistIncludeMusicVideos, true
		}
		return ArtistIncludeRaw, true
	}
	formatted := FormatArtistInclude(selected)
	if formatted == "" {
		return "", false
	}
	return formatted, true
}

// FormatArtistInclude serializes a set of selected artist shelves into the
// canonical include string ("", "all", single shelf, or comma-separated list in
// ArtistAllSelectableIncludes order). Returns "" when no valid shelf is checked.
func FormatArtistInclude(selected map[string]bool) string {
	if len(selected) == 0 {
		return ""
	}
	var ordered []string
	primaryCount := 0
	hasExtra := false
	for _, id := range ArtistAllSelectableIncludes {
		if !selected[id] {
			continue
		}
		ordered = append(ordered, id)
		switch id {
		case ArtistIncludeAlbums, ArtistIncludeSingles, ArtistIncludeLive, ArtistIncludeCompilations:
			primaryCount++
		default:
			hasExtra = true
		}
	}
	if len(ordered) == 0 {
		return ""
	}
	if primaryCount == len(ArtistPrimaryIncludes) && !hasExtra {
		return ArtistIncludeAll
	}
	return strings.Join(ordered, ",")
}

// SplitArtistInclude separates a canonical include string into album-shelf
// selectors (for ArtistAlbumIDs) and whether music_videos is also requested.
func SplitArtistInclude(include string) (albumIncludes []string, includeMusicVideos bool) {
	inc, ok := ParseArtistInclude(include)
	if !ok {
		return []string{ArtistIncludeAll}, false
	}
	switch inc {
	case ArtistIncludeRaw, ArtistIncludeAll:
		return []string{inc}, false
	case ArtistIncludeMusicVideos:
		return nil, true
	case ArtistIncludeRaw + "," + ArtistIncludeMusicVideos:
		return []string{ArtistIncludeRaw}, true
	}
	if !strings.Contains(inc, ",") {
		return []string{inc}, false
	}
	primaryCount := 0
	hasAppearsOn := false
	for _, part := range strings.Split(inc, ",") {
		if part == ArtistIncludeMusicVideos {
			includeMusicVideos = true
			continue
		}
		albumIncludes = append(albumIncludes, part)
		switch part {
		case ArtistIncludeAlbums, ArtistIncludeSingles, ArtistIncludeLive, ArtistIncludeCompilations:
			primaryCount++
		case ArtistIncludeAppearsOn:
			hasAppearsOn = true
		}
	}
	if primaryCount == len(ArtistPrimaryIncludes) && !hasAppearsOn {
		albumIncludes = []string{ArtistIncludeAll}
	}
	return albumIncludes, includeMusicVideos
}

// ValidArtistBrowseInclude reports whether include is a single artist shelf
// accepted by GET /api/v1/artists/{artist_id}/albums (no comma-separated lists).
func ValidArtistBrowseInclude(include string) bool {
	switch include {
	case "", ArtistIncludeAll, ArtistIncludeAlbums, ArtistIncludeSingles,
		ArtistIncludeLive, ArtistIncludeCompilations, ArtistIncludeAppearsOn,
		ArtistIncludeMusicVideos, ArtistIncludeRaw:
		return true
	}
	return false
}

// ValidArtistPageInclude reports whether include is a single user-browsable
// artist page shelf supported by desktop/Wasm artist hash routes (excludes
// comma-separated download filters and API-only "raw").
func ValidArtistPageInclude(include string) bool {
	switch include {
	case "", ArtistIncludeAll, ArtistIncludeAlbums, ArtistIncludeSingles,
		ArtistIncludeLive, ArtistIncludeCompilations, ArtistIncludeAppearsOn,
		ArtistIncludeMusicVideos:
		return true
	}
	return false
}

// ValidArtistInclude reports whether include picks an artist's releases: one
// of the ArtistInclude values, a valid comma-separated shelf subset, or "" for
// the default.
func ValidArtistInclude(include string) bool {
	_, ok := ParseArtistInclude(include)
	return ok
}

func expandArtistIncludeSet(include string) (shelves map[string]bool, isRaw, wantMV bool) {
	inc, ok := ParseArtistInclude(include)
	if !ok {
		inc = ArtistIncludeAll
	}
	if inc == ArtistIncludeRaw {
		return nil, true, false
	}
	if inc == ArtistIncludeRaw+","+ArtistIncludeMusicVideos {
		return nil, true, true
	}
	shelves = make(map[string]bool, len(ArtistSectionIncludes))
	if inc == ArtistIncludeAll {
		for _, p := range ArtistPrimaryIncludes {
			shelves[p] = true
		}
		return shelves, false, false
	}
	for _, part := range strings.Split(inc, ",") {
		switch part {
		case ArtistIncludeAll:
			for _, p := range ArtistPrimaryIncludes {
				shelves[p] = true
			}
		case ArtistIncludeMusicVideos:
			wantMV = true
		case ArtistIncludeRaw:
			isRaw = true
		default:
			shelves[part] = true
		}
	}
	return shelves, isRaw, wantMV
}

// UnionArtistInclude merges two artist include selectors into the exact
// canonical shelf-set union (e.g. "albums,music_videos" ∪ "live" =
// "albums,live,music_videos", expanding "" and "all" to the four primary
// shelves, and preserving "music_videos" alongside "raw" as
// "raw,music_videos").
func UnionArtistInclude(a, b string) string {
	setA, rawA, mvA := expandArtistIncludeSet(strings.TrimSpace(a))
	setB, rawB, mvB := expandArtistIncludeSet(strings.TrimSpace(b))
	wantMV := mvA || mvB
	if rawA || rawB {
		if wantMV {
			return ArtistIncludeRaw + "," + ArtistIncludeMusicVideos
		}
		return ArtistIncludeRaw
	}
	merged := make(map[string]bool, len(setA)+len(setB)+1)
	for k := range setA {
		merged[k] = true
	}
	for k := range setB {
		merged[k] = true
	}
	if wantMV {
		merged[ArtistIncludeMusicVideos] = true
	}
	if out := FormatArtistInclude(merged); out != "" {
		return out
	}
	return ArtistIncludeAll
}

// SubtractArtistInclude removes the shelves already resolved by resolved from
// cur, returning the remaining canonical include selector and whether any
// unresolved shelves still remain.
func SubtractArtistInclude(cur, resolved string) (remaining string, hasRemaining bool) {
	setCur, rawCur, mvCur := expandArtistIncludeSet(strings.TrimSpace(cur))
	setRes, rawRes, mvRes := expandArtistIncludeSet(strings.TrimSpace(resolved))
	remMV := mvCur && !mvRes
	if rawCur {
		if rawRes {
			if remMV {
				return ArtistIncludeMusicVideos, true
			}
			return "", false
		}
		if remMV {
			return ArtistIncludeRaw + "," + ArtistIncludeMusicVideos, true
		}
		return ArtistIncludeRaw, true
	}
	if rawRes {
		// raw resolves every catalog album shelf (including appears_on), leaving
		// only music_videos if it was requested and not yet resolved.
		if remMV {
			return ArtistIncludeMusicVideos, true
		}
		return "", false
	}
	diff := make(map[string]bool, len(setCur)+1)
	for k := range setCur {
		if !setRes[k] {
			diff[k] = true
		}
	}
	if remMV {
		diff[ArtistIncludeMusicVideos] = true
	}
	if len(diff) == 0 {
		return "", false
	}
	return FormatArtistInclude(diff), true
}

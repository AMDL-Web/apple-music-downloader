package listening

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/queue"

	"amdl/apps/desktop/internal/playerstate"
)

const SnapshotVersion = 1

// Snapshot is the durable player state persisted across desktop restarts and
// browser refreshes. It never stores signed stream URLs, DRM keys, or local
// file paths—only catalog/queue metadata, playback position, and user controls.
type Snapshot struct {
	Version         int                      `json:"version"`
	Scope           string                   `json:"scope,omitempty"`
	Volume          *float64                 `json:"volume,omitempty"`
	BeforeMute      float64                  `json:"before_mute,omitempty"`
	Pane            string                   `json:"pane,omitempty"`
	Tracks          []SavedTrack             `json:"tracks,omitempty"`
	Order           []int                    `json:"order,omitempty"`
	Index           int                      `json:"index,omitempty"`
	Shuffle         bool                     `json:"shuffle,omitempty"`
	Repeat          int                      `json:"repeat,omitempty"`
	PositionMS      int64                    `json:"position_ms,omitempty"`
	DurationMS      int64                    `json:"duration_ms,omitempty"`
	Origin          Origin                   `json:"origin,omitzero"`
	Account         string                   `json:"account,omitempty"`
	Storefront      string                   `json:"storefront,omitempty"`
	PreferredStream playerstate.StreamSwitch `json:"stream_preference,omitzero"`
}

// SavedTrack is the JSON representation of a Track inside Snapshot.
type SavedTrack struct {
	Entry          string                   `json:"entry,omitempty"`
	ID             string                   `json:"id"`
	Title          string                   `json:"title,omitempty"`
	Artist         string                   `json:"artist,omitempty"`
	Album          string                   `json:"album,omitempty"`
	Cover          string                   `json:"cover,omitempty"`
	Background     string                   `json:"bg,omitempty"`
	Motion         string                   `json:"motion,omitempty"`
	ArtistID       string                   `json:"artist_id,omitempty"`
	ArtistCredits  []ampapi.ArtistCredit    `json:"artist_credits,omitempty"`
	AlbumID        string                   `json:"album_id,omitempty"`
	Storefront     string                   `json:"sf,omitempty"`
	Account        string                   `json:"account,omitempty"`
	DurationMS     int64                    `json:"dur_ms,omitempty"`
	Origin         Origin                   `json:"origin,omitzero"`
	IsVideo        bool                     `json:"is_video,omitempty"`
	PreviewURL     string                   `json:"preview_url,omitempty"`
	Atmos          string                   `json:"atmos,omitempty"`
	StreamOverride playerstate.StreamSwitch `json:"stream_override,omitzero"`
}

func encodeAtmosHint(h AtmosHint) string {
	switch h {
	case AtmosAvailable:
		return "available"
	case AtmosAbsent:
		return "absent"
	default:
		return ""
	}
}

func decodeAtmosHint(raw string) AtmosHint {
	switch strings.TrimSpace(raw) {
	case "available":
		return AtmosAvailable
	case "absent":
		return AtmosAbsent
	default:
		return AtmosUnknown
	}
}

// ValidOrder reports whether order is a permutation of 0..n-1.
func ValidOrder(order []int, n int) bool {
	if n <= 0 || len(order) != n {
		return false
	}
	seen := make([]bool, n)
	for _, slot := range order {
		if slot < 0 || slot >= n || seen[slot] {
			return false
		}
		seen[slot] = true
	}
	return true
}

func normalizePaneName(pane string) string {
	switch strings.TrimSpace(pane) {
	case "lyrics", "queue", "closed":
		return strings.TrimSpace(pane)
	default:
		return ""
	}
}

func clampSnapshotUnit(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	return min(v, 1)
}

// BuildSnapshot constructs a durable Snapshot from the live or dormant player.
// Display-only placeholder queues (such as an unresolved library album preview
// with empty track IDs) omit Tracks while preserving volume and pane settings.
func BuildSnapshot(original []Track, order []int, displayIndex int, st Status, beforeMute float64, pane string) Snapshot {
	vol := clampSnapshotUnit(st.Volume)
	snap := Snapshot{
		Version:    SnapshotVersion,
		Volume:     &vol,
		BeforeMute: clampSnapshotUnit(beforeMute),
		Pane:       normalizePaneName(pane),
	}
	if len(original) == 0 {
		return snap
	}
	// Resolve the active display order and current track before filtering so we
	// never persist a placeholder queue whose track ID is empty.
	effOrder := order
	if !ValidOrder(effOrder, len(original)) {
		effOrder = make([]int, len(original))
		for i := range effOrder {
			effOrder[i] = i
		}
	}
	if displayIndex < 0 || displayIndex >= len(effOrder) {
		displayIndex = 0
	}
	cur := original[effOrder[displayIndex]]
	if !isPlayableSongID(cur.ID) {
		return snap
	}

	// Filter out any non-playable entries while keeping order and index coherent.
	remap := make([]int, len(original))
	filtered := make([]Track, 0, len(original))
	for i, t := range original {
		if !isPlayableSongID(t.ID) {
			remap[i] = -1
			continue
		}
		remap[i] = len(filtered)
		filtered = append(filtered, t)
	}
	if len(filtered) == 0 {
		return snap
	}
	newOrder := make([]int, 0, len(filtered))
	newIndex := 0
	for dispIdx, occ := range effOrder {
		if mapped := remap[occ]; mapped >= 0 {
			if dispIdx == displayIndex {
				newIndex = len(newOrder)
			}
			newOrder = append(newOrder, mapped)
		}
	}
	if len(newOrder) == 0 {
		return snap
	}

	curTrack := filtered[newOrder[newIndex]]
	snap.Origin = curTrack.Origin
	snap.Account = curTrack.Account
	snap.Storefront = curTrack.Storefront
	snap.Tracks = make([]SavedTrack, len(filtered))
	for i, t := range filtered {
		stTrack := SavedTrack{
			Entry:          t.Entry,
			ID:             t.ID,
			Title:          t.Title,
			Artist:         t.Artist,
			Album:          t.Album,
			Cover:          t.Cover,
			Background:     t.Background,
			Motion:         t.Motion,
			ArtistID:       t.ArtistID,
			ArtistCredits:  slices.Clone(t.ArtistCredits),
			AlbumID:        t.AlbumID,
			DurationMS:     max(0, t.Duration.Milliseconds()),
			IsVideo:        t.IsVideo,
			PreviewURL:     t.PreviewURL,
			Atmos:          encodeAtmosHint(t.Atmos),
			StreamOverride: t.StreamOverride,
		}
		if t.Storefront != snap.Storefront {
			stTrack.Storefront = t.Storefront
		}
		if t.Account != snap.Account {
			stTrack.Account = t.Account
		}
		if t.Origin != snap.Origin {
			stTrack.Origin = t.Origin
		}
		snap.Tracks[i] = stTrack
	}
	snap.Shuffle = st.Shuffle
	if st.Shuffle && ValidOrder(newOrder, len(filtered)) {
		snap.Order = newOrder
	} else {
		snap.Shuffle = false
		newIndex = newOrder[newIndex]
	}
	snap.Index = newIndex
	snap.Repeat = normalizeRepeat(st.Repeat)

	dur := st.Duration
	if dur <= 0 {
		dur = curTrack.Duration
	}
	snap.DurationMS = max(0, dur.Milliseconds())
	posMS := max(0, st.Position.Milliseconds())
	if st.Ended {
		posMS = 0
	} else if snap.DurationMS > 0 && posMS > snap.DurationMS {
		posMS = snap.DurationMS
	}
	snap.PositionMS = posMS
	return snap
}

func normalizeRepeat(mode int) int {
	switch mode {
	case queue.RepeatOne, queue.RepeatAll:
		return mode
	default:
		return queue.RepeatOff
	}
}

// Normalized validates and rehydrates the persisted snapshot into ready-to-use
// UI playback values. When no valid tracks exist, hasQueue is false and only
// volume/pane metadata on the Snapshot applies.
func (s Snapshot) Normalized() (tracks []Track, order []int, index int, st Status, hasQueue bool) {
	vol := DefaultVolume
	if s.Volume != nil && !math.IsNaN(*s.Volume) && *s.Volume >= 0 && *s.Volume <= 1 {
		vol = *s.Volume
	}
	if len(s.Tracks) == 0 {
		return nil, nil, 0, Status{Volume: vol}, false
	}

	remap := make([]int, len(s.Tracks))
	tracks = make([]Track, 0, len(s.Tracks))
	for i, raw := range s.Tracks {
		if !isPlayableSongID(raw.ID) {
			remap[i] = -1
			continue
		}
		sf := raw.Storefront
		if sf == "" {
			sf = s.Storefront
		}
		acc := raw.Account
		if acc == "" {
			acc = s.Account
		}
		orig := raw.Origin
		if orig == (Origin{}) {
			orig = s.Origin
		}
		remap[i] = len(tracks)
		tracks = append(tracks, Track{
			Entry:          raw.Entry,
			ID:             raw.ID,
			Title:          raw.Title,
			Artist:         raw.Artist,
			Album:          raw.Album,
			Cover:          raw.Cover,
			Background:     raw.Background,
			Motion:         raw.Motion,
			ArtistID:       raw.ArtistID,
			ArtistCredits:  slices.Clone(raw.ArtistCredits),
			AlbumID:        raw.AlbumID,
			Storefront:     sf,
			Account:        acc,
			Duration:       time.Duration(max(0, raw.DurationMS)) * time.Millisecond,
			Origin:         orig,
			IsVideo:        raw.IsVideo,
			PreviewURL:     raw.PreviewURL,
			Atmos:          decodeAtmosHint(raw.Atmos),
			StreamOverride: raw.StreamOverride,
		})
	}
	n := len(tracks)
	if n == 0 {
		return nil, nil, 0, Status{Volume: vol}, false
	}

	shuffle := s.Shuffle
	if shuffle && ValidOrder(s.Order, len(s.Tracks)) {
		order = make([]int, 0, n)
		for _, occ := range s.Order {
			if mapped := remap[occ]; mapped >= 0 {
				order = append(order, mapped)
			}
		}
	}
	if !ValidOrder(order, n) {
		shuffle = false
		order = make([]int, n)
		for i := range order {
			order[i] = i
		}
	}

	index = s.Index
	if index < 0 || index >= n {
		index = 0
	}
	cur := tracks[order[index]]
	dur := time.Duration(max(0, s.DurationMS)) * time.Millisecond
	if dur <= 0 {
		dur = cur.Duration
	}
	pos := time.Duration(max(0, s.PositionMS)) * time.Millisecond
	if dur > 0 && pos > dur {
		pos = dur
	}
	st = Status{
		ID:       cur.ID,
		Index:    index,
		Playing:  false,
		Loading:  false,
		Position: pos,
		Duration: dur,
		Volume:   vol,
		Shuffle:  shuffle,
		Repeat:   normalizeRepeat(s.Repeat),
	}
	return tracks, order, index, st, true
}

// MarshalBounded serializes s to JSON. When maxBytes > 0 and the encoded form
// exceeds maxBytes (such as browser localStorage on a multi-thousand-track
// playlist), it windows the saved queue around the active track until it fits.
func (s Snapshot) MarshalBounded(maxBytes int) ([]byte, error) {
	b, err := json.Marshal(s)
	if err != nil || maxBytes <= 0 || len(b) <= maxBytes || len(s.Tracks) <= 1 {
		return b, err
	}
	cur := s
	for len(cur.Tracks) > 1 && len(b) > maxBytes {
		target := max(1, len(cur.Tracks)/2)
		cur = cur.windowAroundActive(target)
		b, err = json.Marshal(cur)
		if err != nil {
			return nil, err
		}
	}
	return b, nil
}

// windowAroundActive keeps at most keep tracks centered on the current display
// position, reindexing Order and Index consistently.
func (s Snapshot) windowAroundActive(keep int) Snapshot {
	n := len(s.Tracks)
	if keep <= 0 || keep >= n {
		return s
	}
	order := s.Order
	if !ValidOrder(order, n) {
		order = make([]int, n)
		for i := range order {
			order[i] = i
		}
	}
	idx := s.Index
	if idx < 0 || idx >= n {
		idx = 0
	}
	half := keep / 2
	start := idx - half
	if start < 0 {
		start = 0
	}
	end := start + keep
	if end > n {
		end = n
		start = max(0, end-keep)
	}
	windowOrder := order[start:end]
	out := s
	out.Tracks = make([]SavedTrack, len(windowOrder))
	if s.Shuffle {
		// Preserve playback order across the trimmed window.
		out.Order = make([]int, len(windowOrder))
		for i, occ := range windowOrder {
			out.Tracks[i] = s.Tracks[occ]
			out.Order[i] = i
		}
	} else {
		out.Order = nil
		for i, occ := range windowOrder {
			out.Tracks[i] = s.Tracks[occ]
		}
	}
	out.Index = idx - start
	return out
}

// UnmarshalSnapshot decodes raw JSON into a Snapshot.
func UnmarshalSnapshot(raw []byte) (Snapshot, bool) {
	if len(raw) == 0 {
		return Snapshot{}, false
	}
	var snap Snapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return Snapshot{}, false
	}
	snap.Pane = normalizePaneName(snap.Pane)
	snap.BeforeMute = clampSnapshotUnit(snap.BeforeMute)
	if snap.Volume != nil {
		v := clampSnapshotUnit(*snap.Volume)
		snap.Volume = &v
	}
	return snap, true
}

// AdvancePosition returns a copy of s with PositionMS moved forward by delta
// (clamped to DurationMS when known).
func (s Snapshot) AdvancePosition(delta time.Duration) Snapshot {
	if delta <= 0 || len(s.Tracks) == 0 {
		return s
	}
	pos := s.PositionMS + delta.Milliseconds()
	if s.DurationMS > 0 && pos > s.DurationMS {
		pos = s.DurationMS
	}
	s.PositionMS = pos
	return s
}

// Equal reports whether a and b hold identical persisted track metadata.
func (a SavedTrack) Equal(b SavedTrack) bool {
	return a.Entry == b.Entry &&
		a.ID == b.ID &&
		a.Title == b.Title &&
		a.Artist == b.Artist &&
		a.Album == b.Album &&
		a.Cover == b.Cover &&
		a.Background == b.Background &&
		a.Motion == b.Motion &&
		a.ArtistID == b.ArtistID &&
		a.AlbumID == b.AlbumID &&
		a.Storefront == b.Storefront &&
		a.Account == b.Account &&
		a.DurationMS == b.DurationMS &&
		a.Origin == b.Origin &&
		a.IsVideo == b.IsVideo &&
		a.PreviewURL == b.PreviewURL &&
		a.Atmos == b.Atmos &&
		a.StreamOverride == b.StreamOverride &&
		slices.Equal(a.ArtistCredits, b.ArtistCredits)
}

// EqualContent reports whether two snapshots serialize identically, ignoring
// nil vs empty slice differences where semantically equal.
func (s Snapshot) Equal(other Snapshot) bool {
	if s.Version != other.Version ||
		s.BeforeMute != other.BeforeMute ||
		s.Pane != other.Pane ||
		s.Index != other.Index ||
		s.Shuffle != other.Shuffle ||
		s.Repeat != other.Repeat ||
		s.PositionMS != other.PositionMS ||
		s.DurationMS != other.DurationMS ||
		s.Origin != other.Origin ||
		s.Account != other.Account ||
		s.Storefront != other.Storefront ||
		s.PreferredStream != other.PreferredStream {
		return false
	}
	if (s.Volume == nil) != (other.Volume == nil) {
		return false
	}
	if s.Volume != nil && *s.Volume != *other.Volume {
		return false
	}
	return slices.Equal(s.Order, other.Order) && slices.EqualFunc(s.Tracks, other.Tracks, SavedTrack.Equal)
}

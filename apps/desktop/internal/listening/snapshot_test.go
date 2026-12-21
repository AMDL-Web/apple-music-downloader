package listening

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"

	"amdl/apps/desktop/internal/playerstate"
)

func TestSnapshotRoundTripPreservesShuffledOrderAndMetadata(t *testing.T) {
	t.Parallel()
	origin := Origin{Kind: OriginPlaylist, ID: "p.123", CatalogID: "pl.123", Version: "v1"}
	tracks := []Track{
		{Entry: "row-0", ID: "101", Title: "First", Artist: "A & B", ArtistCredits: []ampapi.ArtistCredit{{ID: "11", Name: "A"}, {ID: "22", Name: "B"}}, Album: "Alb", Cover: "c1", Storefront: "jp", Account: "acc1", Duration: 3 * time.Minute, Origin: origin,
			Atmos:          AtmosAvailable,
			StreamOverride: playerstate.StreamSwitch{Slot: playerstate.SlotAtmosEC3}},
		{Entry: "row-1", ID: "202", Title: "Second", Artist: "B", Album: "Alb", Cover: "c2", Storefront: "jp", Account: "acc1", Duration: 4 * time.Minute, Origin: origin,
			Atmos: AtmosAbsent},
		{Entry: "row-2", ID: "101", Title: "First (Live)", Artist: "A", Album: "Live", Cover: "c3", Storefront: "us", Account: "acc2", Duration: 5 * time.Minute, Origin: Origin{Kind: OriginAlbum, ID: "999"}},
	}
	order := []int{2, 0, 1}
	st := Status{
		ID: "101", Index: 1, Playing: true,
		Position: 83 * time.Second, Duration: 3 * time.Minute,
		Volume: 0.42, Shuffle: true, Repeat: 2,
	}
	snap := BuildSnapshot(tracks, order, 1, st, 0.7, "queue")
	snap.PreferredStream = playerstate.StreamSwitch{Slot: playerstate.SlotAtmosEC3}
	if snap.Origin != origin || snap.Account != "acc1" || snap.Storefront != "jp" {
		t.Fatalf("top-level deduplication = (%+v, %q, %q)", snap.Origin, snap.Account, snap.Storefront)
	}
	if snap.Tracks[0].Origin != (Origin{}) || snap.Tracks[0].Account != "" || snap.Tracks[0].Storefront != "" {
		t.Fatalf("expected matching track metadata to be omitted: %+v", snap.Tracks[0])
	}
	if snap.Tracks[2].Storefront != "us" || snap.Tracks[2].Account != "acc2" || snap.Tracks[2].Origin.ID != "999" {
		t.Fatalf("expected distinct track metadata to be kept: %+v", snap.Tracks[2])
	}

	raw, err := snap.MarshalBounded(0)
	if err != nil {
		t.Fatal(err)
	}
	decoded, ok := UnmarshalSnapshot(raw)
	if !ok {
		t.Fatal("UnmarshalSnapshot failed")
	}
	gotTracks, gotOrder, gotIndex, gotSt, hasQueue := decoded.Normalized()
	if !hasQueue {
		t.Fatal("expected queue")
	}
	if !slices.EqualFunc(gotTracks, tracks, Track.Equal) {
		t.Fatalf("tracks mismatch:\ngot:  %+v\nwant: %+v", gotTracks, tracks)
	}
	if !slices.Equal(gotOrder, order) || gotIndex != 1 {
		t.Fatalf("order/index = %v / %d, want %v / 1", gotOrder, gotIndex, order)
	}
	if gotSt.Playing || gotSt.Loading || gotSt.ID != "101" || gotSt.Index != 1 ||
		gotSt.Position != 83*time.Second || gotSt.Duration != 3*time.Minute ||
		gotSt.Volume != 0.42 || !gotSt.Shuffle || gotSt.Repeat != 2 {
		t.Fatalf("restored status = %+v", gotSt)
	}
	if decoded.BeforeMute != 0.7 || decoded.Pane != "queue" {
		t.Fatalf("pane/beforeMute = %q / %v", decoded.Pane, decoded.BeforeMute)
	}
	if decoded.PreferredStream.Slot != playerstate.SlotAtmosEC3 {
		t.Fatalf("preferred stream = %+v, want Atmos EC-3", decoded.PreferredStream)
	}
	differentPref := decoded
	differentPref.PreferredStream = playerstate.StreamSwitch{Slot: playerstate.SlotHiRes}
	if decoded.Equal(differentPref) {
		t.Fatal("Equal ignored PreferredStream change")
	}
}

func TestSnapshotSkipsPreviewResetsEndedAndFixesCorruptOrder(t *testing.T) {
	t.Parallel()
	// Display-only preview track (empty ID) must not be persisted as a queue.
	preview := BuildSnapshot([]Track{{Title: "Loading Album"}}, nil, 0, Status{Loading: true, Volume: 0.3}, 0, "lyrics")
	if len(preview.Tracks) != 0 || preview.Volume == nil || *preview.Volume != 0.3 {
		t.Fatalf("preview snapshot = %+v", preview)
	}

	// Ended track resets saved position to 0 so resuming replays cleanly.
	ended := BuildSnapshot([]Track{{ID: "101", Duration: time.Minute}}, []int{0}, 0,
		Status{ID: "101", Index: 0, Ended: true, Position: time.Minute, Duration: time.Minute, Volume: 0.8}, 0, "")
	if ended.PositionMS != 0 {
		t.Fatalf("ended track saved PositionMS=%d, want 0", ended.PositionMS)
	}

	// Corrupt shuffle order and out-of-range fields degrade safely.
	vol := 1.5
	corrupt := Snapshot{
		Version:    SnapshotVersion,
		Volume:     &vol,
		Tracks:     []SavedTrack{{ID: "11", DurationMS: 60000}, {ID: "not-a-catalog-id"}, {ID: "22", DurationMS: 90000}},
		Order:      []int{0, 0, 99},
		Index:      99,
		Shuffle:    true,
		Repeat:     7,
		PositionMS: 999999,
	}
	tracks, order, index, st, hasQueue := corrupt.Normalized()
	if !hasQueue || len(tracks) != 2 || !slices.Equal(order, []int{0, 1}) || index != 0 {
		t.Fatalf("normalized corrupt = tracks=%d order=%v index=%d", len(tracks), order, index)
	}
	if st.Shuffle || st.Repeat != 0 || st.Position != time.Minute || st.Volume != DefaultVolume {
		t.Fatalf("clamped status = %+v", st)
	}
}

func TestSnapshotMarshalBoundedWindowsHugeQueueAroundActiveTrack(t *testing.T) {
	t.Parallel()
	const total = 1500
	tracks := make([]Track, total)
	order := make([]int, total)
	for i := range total {
		tracks[i] = Track{
			Entry:    fmt.Sprintf("entry-%d", i),
			ID:       fmt.Sprintf("%d", 100000+i),
			Title:    fmt.Sprintf("Track Title Number %d With Extra Metadata", i),
			Artist:   "Artist Name",
			Album:    "Large Playlist Album",
			Cover:    "https://example.invalid/artwork/{w}x{h}bb.jpg",
			Duration: 3 * time.Minute,
		}
		order[i] = total - 1 - i
	}
	activeDisplay := 900
	activeTrack := tracks[order[activeDisplay]]
	snap := BuildSnapshot(tracks, order, activeDisplay, Status{
		ID: activeTrack.ID, Index: activeDisplay,
		Position: 45 * time.Second, Duration: 3 * time.Minute,
		Volume: 0.55, Shuffle: true, Repeat: 2,
	}, 0, "lyrics")

	const limit = 16 * 1024
	raw, err := snap.MarshalBounded(limit)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > limit {
		t.Fatalf("encoded size %d exceeds limit %d", len(raw), limit)
	}
	decoded, ok := UnmarshalSnapshot(raw)
	if !ok {
		t.Fatal("failed to decode bounded snapshot")
	}
	gotTracks, gotOrder, gotIndex, gotSt, hasQueue := decoded.Normalized()
	if !hasQueue || len(gotTracks) >= total || len(gotTracks) == 0 {
		t.Fatalf("expected trimmed non-empty queue, got %d tracks", len(gotTracks))
	}
	if got := gotTracks[gotOrder[gotIndex]]; got.ID != activeTrack.ID || got.Entry != activeTrack.Entry {
		t.Fatalf("active track lost after windowing: got %+v, want %+v", got, activeTrack)
	}
	if gotSt.Position != 45*time.Second || !gotSt.Shuffle || gotSt.Repeat != 2 {
		t.Fatalf("bounded snapshot lost status: %+v", gotSt)
	}
}

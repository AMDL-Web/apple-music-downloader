package db

import (
	"context"
	"strconv"
	"testing"
	"time"

	"amdl/internal/domain"
)

func TestListRuleSamples(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := t.Context()
	now := time.Unix(1700000000, 0).UTC()
	for _, id := range []string{"old", "new"} {
		_, err := store.AddAlbum(ctx, AlbumAdd{ID: id, SongIDs: []string{"1"}, Source: domain.SourceManual, Now: now})
		must(t, err)
		read := albumRead(id, now, "1", "2", "3")
		read.Tracks[2].DiscNumber, read.Tracks[2].TrackNumber = 2, 1
		read.Album.ReleaseTrackCount = 3
		read.Album.ArtistID, read.Album.UPC, read.Album.ContentRating = "77", "0123", "clean"
		read.Tracks[0].ISRC, read.Tracks[0].HasLyrics = "A1", true
		must(t, store.ApplyAlbumRead(ctx, read))
		now = now.Add(time.Hour)
	}
	key := mainSlot(domain.ResourceAlbum, "new", "1")
	must(t, store.ClaimPath(ctx, key, "/music/unreadable.flac", "run", now))
	must(t, store.MarkFileDone(ctx, key, FileOutcome{Codec: "flac", QualityLabel: "Hi-Res", BitDepth: 24, SampleRate: 96000, RunID: "run", Now: now}))
	_, err := store.db.ExecContext(ctx, `INSERT INTO files(owner_kind,owner_id,song_id,slot,codec,updated_at)
		VALUES ('album','new','1','aac','aac',?), ('playlist','new','1','main','alac',?)`, formatTime(now), formatTime(now))
	must(t, err)
	rows, err := store.ListRuleSamples(ctx, "", 2)
	must(t, err)
	if len(rows) != 2 || rows[0].AlbumID != "new" || rows[0].SongID != "1" || rows[1].SongID != "2" || rows[1].Codec != "" {
		t.Fatalf("order or primary slot: %+v", rows)
	}
	r := rows[0]
	if r.TrackCount != 2 || r.DiscCount != 2 || r.AlbumTrackCount != 3 ||
		r.UPC != "0123" || !r.HasLyrics || r.ISRC != "A1" ||
		r.Codec != "flac" || r.Quality != "Hi-Res" || r.BitDepth != 24 || r.SampleRate != 96000 {
		t.Fatalf("sample: %+v", r)
	}
	rows, err = store.ListRuleSamples(ctx, "old", 0)
	must(t, err)
	if len(rows) != 3 || rows[2].TrackCount != 1 || rows[2].DiscNumber != 2 || rows[0].Codec != "" {
		t.Fatalf("album filter: %+v", rows)
	}
	ids := make([]string, 55)
	for i := range ids {
		ids[i] = strconv.Itoa(i + 1)
	}
	must(t, store.ApplyAlbumRead(ctx, albumRead("old", now, ids...)))
	for limit, want := range map[int]int{0: 20, 99: 50} {
		rows, err = store.ListRuleSamples(ctx, "old", limit)
		must(t, err)
		if len(rows) != want || rows[0].AlbumTrackCount != 56 || rows[0].TrackCount != 0 || rows[0].DiscCount != 0 {
			t.Fatalf("limit %d or partial track list: %+v", limit, rows)
		}
	}
}

func TestUpsertOutputRulesAtomicTransactionOnCancel(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := t.Context()

	entries := []OutputRuleRow{
		{ID: "r1", RuleJSON: []byte(`{"id":"r1","enabled":true}`)},
		{ID: "r2", RuleJSON: []byte(`{"id":"r2","enabled":true}`)},
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := store.UpsertOutputRules(cancelled, entries); err == nil {
		t.Fatal("expected error for cancelled context")
	}
	loaded, err := store.LoadOutputRules(ctx)
	must(t, err)
	if len(loaded) != 0 {
		t.Fatalf("cancelled batch leaked rows into SQLite: %+v", loaded)
	}

	must(t, store.UpsertOutputRules(ctx, entries))
	loaded, err = store.LoadOutputRules(ctx)
	must(t, err)
	if len(loaded) != 2 || loaded[0].ID != "r1" || loaded[0].Position != 1 || loaded[1].ID != "r2" || loaded[1].Position != 2 {
		t.Fatalf("batch order/positions wrong: %+v", loaded)
	}
}

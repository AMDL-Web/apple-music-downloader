package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/client"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
)

// sampleAlbum is an album as applemusic.Album maps Apple's answer: songs only
// (it drops music videos), in the order the relationship listed them.
func sampleAlbum() *applemusic.Collection {
	return &applemusic.Collection{
		ID: "1783644603", Type: applemusic.TypeAlbum, Name: "Two Discs", Artist: "Some Artist",
		ArtistURL:  "https://music.apple.com/cn/artist/some-artist/42",
		ArtworkURL: "https://is1.mzstatic.com/a/{w}x{h}bb.jpg", ArtworkColors: palette,
		ReleaseDate: "2026-01-02", GenreNames: []string{"Music", "Pop"},
		ContentRating: "explicit", AppleDigitalMaster: true, AudioTraits: []string{"lossless", "lossy-stereo"},
		Tracks: []applemusic.Song{
			{ID: "12", Name: "Second Disc Opener", ArtistName: "Some Artist", DiscNumber: 2, TrackNumber: 1, DurationInMillis: 181000,
				URL: "https://music.apple.com/cn/album/two-discs/1783644603?i=12&l=en-US"},
			{ID: "11", Name: "Closer", ArtistName: "Some Artist feat. Guest", DiscNumber: 1, TrackNumber: 2, DurationInMillis: 200500,
				ContentRating: "explicit", AppleDigitalMaster: true, HasLyrics: true, AudioTraits: []string{"lossless"},
				URL: "https://music.apple.com/cn/album/two-discs/1783644603?i=11&l=en-US"},
			{ID: "10", Name: "Opener", ArtistName: "Some Artist", DiscNumber: 1, TrackNumber: 1, DurationInMillis: 190000},
		},
	}
}

func TestAlbumAndPreviewPreserveIndividualArtistIDs(t *testing.T) {
	t.Parallel()
	album := sampleAlbum()
	album.Artist = "A & B, C"
	album.ArtistCredits = []applemusic.ArtistCredit{{ID: "42", Name: "A & B"}, {ID: "43", Name: "C"}}
	album.Tracks[0].ArtistName = "A & B & C"
	album.Tracks[0].ArtistCredits = album.ArtistCredits
	s := newLookupServer(t, &fakeCatalog{t: t, album: album}, nil)
	var detail client.Album
	var preview client.Lookup
	for _, req := range []struct {
		method, path, body string
		dst                any
	}{
		{http.MethodGet, "/api/v1/albums/1783644603?storefront=cn", "", &detail},
		{http.MethodPost, "/api/v1/lookup", `{"url":"https://music.apple.com/cn/album/1783644603"}`, &preview},
	} {
		rec := requestJSON(t, s, req.method, req.path, req.body)
		if err := json.Unmarshal(rec.Body.Bytes(), req.dst); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("%s: %s (%v)", req.path, rec.Body.String(), err)
		}
	}
	want := []client.ArtistCredit{{ID: "42", Name: "A & B"}, {ID: "43", Name: "C"}}
	if !reflect.DeepEqual(detail.ArtistCredits, want) || !reflect.DeepEqual(preview.ArtistCredits, want) {
		t.Fatalf("detail %v, preview %v", detail.ArtistCredits, preview.ArtistCredits)
	}
	// sampleAlbum tracks are sorted by disc, then track number; disc 2 track 1 lands last.
	last := detail.Tracks[len(detail.Tracks)-1]
	if !reflect.DeepEqual(last.ArtistCredits, want) {
		t.Fatalf("track artist_credits = %v, want %v", last.ArtistCredits, want)
	}
}

func TestAlbumReturnsMetadataAndTracksInDiscOrder(t *testing.T) {
	t.Parallel()
	catalog := &fakeCatalog{t: t, album: sampleAlbum()}
	recorder := requestJSON(t, newLookupServer(t, catalog, nil), http.MethodGet, "/api/v1/albums/1783644603?storefront=CN", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	if want := []string{"album cn/1783644603"}; !reflect.DeepEqual(catalog.calls, want) {
		t.Fatalf("catalog calls = %v, want %v", catalog.calls, want)
	}
	// The golden body pins the metadata, the palette, the tracks sorted by
	// disc then track number, and the built link (without the optional
	// fields) of a track whose catalog entry has no page.
	assertGolden(t, "album", recorder.Body.Bytes())
}

// An album carries its animated cover and the cover's own palette, read
// alongside it; a failed read, or the read turned off, leaves them out and
// the album answers as before.
func TestAlbumCarriesItsAnimatedCoverWhenItCanBeRead(t *testing.T) {
	t.Parallel()
	art := applemusic.MotionArtwork{Square: "https://mvod.itunes.apple.com/a/square.m3u8", Tall: "https://mvod.itunes.apple.com/a/tall.m3u8",
		SquareColors: applemusic.ArtworkColors{BgColor: "5c6786", TextColor1: "ffffff", TextColor2: "eeeeee", TextColor3: "dddddd", TextColor4: "cccccc"}}
	catalog := &motionCatalog{fakeCatalog: &fakeCatalog{t: t, album: sampleAlbum()}, art: art}
	recorder := requestJSON(t, newLookupServer(t, catalog, nil), http.MethodGet, "/api/v1/albums/1783644603?storefront=CN", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	got := decodeBody(t, recorder.Body.Bytes())
	for key, want := range map[string]string{
		"motion_artwork_url": art.Square, "motion_artwork_tall_url": art.Tall, "motion_artwork_bg_color": "5c6786",
		"motion_artwork_text_color1": "ffffff", "motion_artwork_text_color4": "cccccc", "artwork_bg_color": "101010",
	} {
		if got[key] != want {
			t.Errorf("%s = %v, want %s", key, got[key], want)
		}
	}

	for name, c := range map[string]struct {
		catalog *motionCatalog
		mutate  func(*config.Config)
		asked   int
	}{
		"read fails": {&motionCatalog{fakeCatalog: &fakeCatalog{t: t, album: sampleAlbum()}, err: errors.New("no editorialVideo")}, nil, 1},
		"turned off": {&motionCatalog{fakeCatalog: &fakeCatalog{t: t, album: sampleAlbum()}, art: art}, func(c *config.Config) { c.Catalog.MotionArtworkEnabled = false }, 0},
	} {
		recorder := requestJSON(t, newLookupServer(t, c.catalog, c.mutate), http.MethodGet, "/api/v1/albums/1783644603?storefront=CN", "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, body %s", name, recorder.Code, recorder.Body.String())
		}
		got := decodeBody(t, recorder.Body.Bytes())
		if _, ok := got["motion_artwork_url"]; ok || got["title"] != "Two Discs" {
			t.Errorf("%s: album = %v", name, got)
		}
		if c.catalog.asked != c.asked {
			t.Errorf("%s: the animated cover was asked for %d times, want %d", name, c.catalog.asked, c.asked)
		}
	}
}

type songCoverCatalog struct{ *fakeCatalog }

func (c songCoverCatalog) MotionArtworkViaWebToken(_ context.Context, sf, album string) (applemusic.MotionArtwork, error) {
	return applemusic.MotionArtwork{Square: "square", Tall: "tall"}, c.record("motion", sf, album)
}

func TestSongMotionUsesAlbumRelationshipAndHonorsOptOut(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	live := config.NewStore(cfg)
	song := &applemusic.Song{ID: "103", AlbumID: "107"}
	c := songCoverCatalog{&fakeCatalog{t: t, song: song}}
	s := newServer(t, Deps{Config: live, Catalog: c})
	read := func(want string) {
		t.Helper()
		if got, err := s.SongMotion(t.Context(), "jp", song.ID); err != nil || got != want {
			t.Fatalf("got %q, %v, want %q", got, err, want)
		}
	}
	read("square")
	song.AlbumID = ""
	read("")
	cfg.Catalog.MotionArtworkEnabled = false
	live.Set(cfg)
	song.AlbumID = "110"
	read("")
	if want := []string{"song jp/103", "motion jp/107", "song jp/103"}; !reflect.DeepEqual(c.calls, want) {
		t.Fatalf("lookups: %v, want %v", c.calls, want)
	}
}

type libraryAlbumCatalog struct {
	*fakeCatalog
	libAlbum *applemusic.Collection
}

func (c libraryAlbumCatalog) LibraryAlbum(_ context.Context, _, _ string) (applemusic.Collection, error) {
	return *c.libAlbum, nil
}

func TestAlbumPreservesAuthoritativeTrackCountWithoutFabricatedTracks(t *testing.T) {
	t.Parallel()

	t.Run("single disc withheld tracks keep authoritative track_count and real catalog tracks only", func(t *testing.T) {
		t.Parallel()
		album := &applemusic.Collection{
			ID:         "1781270319",
			Type:       applemusic.TypeAlbum,
			Name:       "GNX",
			Artist:     "Kendrick Lamar",
			TrackCount: 12,
			Tracks: []applemusic.Song{
				{ID: "1", Name: "Track 1", DiscNumber: 1, TrackNumber: 1, DurationInMillis: 180000},
				{ID: "2", Name: "Track 2", DiscNumber: 1, TrackNumber: 2, DurationInMillis: 180000},
				{ID: "3", Name: "Track 3", DiscNumber: 1, TrackNumber: 3, DurationInMillis: 180000},
				{ID: "4", Name: "Track 4", DiscNumber: 1, TrackNumber: 4, DurationInMillis: 180000},
				{ID: "5", Name: "Track 5", DiscNumber: 1, TrackNumber: 5, DurationInMillis: 180000},
				// Track 6 withheld by storefront
				{ID: "7", Name: "Track 7", DiscNumber: 1, TrackNumber: 7, DurationInMillis: 180000},
				{ID: "8", Name: "Track 8", DiscNumber: 1, TrackNumber: 8, DurationInMillis: 180000},
				{ID: "9", Name: "Track 9", DiscNumber: 1, TrackNumber: 9, DurationInMillis: 180000},
				{ID: "10", Name: "Track 10", DiscNumber: 1, TrackNumber: 10, DurationInMillis: 180000},
				{ID: "11", Name: "Track 11", DiscNumber: 1, TrackNumber: 11, DurationInMillis: 180000, Unavailable: true},
				// Track 12 trailing withheld
			},
		}
		s := newServer(t, Deps{Catalog: &fakeCatalog{t: t, album: album}})
		now := time.Now().UTC()
		if _, err := s.store.AddAlbum(t.Context(), db.AlbumAdd{ID: album.ID, WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		dbTracks := make([]domain.Track, 0, len(album.Tracks))
		for _, tr := range album.Tracks {
			dbTracks = append(dbTracks, domain.Track{
				AlbumID: album.ID, SongID: tr.ID, DiscNumber: tr.DiscNumber, TrackNumber: tr.TrackNumber,
				Name: tr.Name, Availability: domain.Available,
			})
		}
		if err := s.store.ApplyAlbumRead(t.Context(), db.AlbumRead{
			Album:  domain.Album{ID: album.ID, Name: album.Name, ArtistName: album.Artist, ReleaseTrackCount: album.TrackCount},
			Tracks: dbTracks, Storefront: "cn", Now: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.store.MarkFileDone(t.Context(), domain.FileKey{
			OwnerKind: domain.ResourceAlbum, OwnerID: album.ID, SongID: "1", Slot: domain.SlotMain,
		}, db.FileOutcome{Path: "gnx/01.m4a", Codec: "alac", Now: now}); err != nil {
			t.Fatal(err)
		}

		rec := requestJSON(t, s.Routes(), http.MethodGet, "/api/v1/albums/"+album.ID+"?storefront=cn", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET album = %d %s", rec.Code, rec.Body.String())
		}
		var got albumResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.TrackCount != 12 || len(got.Tracks) != 10 {
			t.Fatalf("track_count=%d len(tracks)=%d, want 12/10 (authoritative count without fabricated placeholders)", got.TrackCount, len(got.Tracks))
		}
		if got.Resource == nil || got.Resource.WithheldCount != 2 {
			t.Fatalf("resource.withheld_count = %+v, want 2", got.Resource)
		}
		for _, tr := range got.Tracks {
			if len(tr.ID) >= 9 && tr.ID[:9] == "withheld:" {
				t.Fatalf("found fabricated withheld track row: %+v", tr)
			}
		}
		if got.Tracks[0].State != domain.AudioDone {
			t.Fatalf("track 1 state = %q, want done", got.Tracks[0].State)
		}
		// Explicitly unavailable Apple catalog track keeps its real ID/name while marked unavailable.
		last := got.Tracks[len(got.Tracks)-1]
		if last.ID != "11" || last.State != domain.AudioUnavailable || last.URL != "" || last.Name != "Track 11" {
			t.Fatalf("unavailable catalog track #11 = %+v", last)
		}
	})

	t.Run("track number zero and gap do not inflate tracks or fabricate withheld IDs", func(t *testing.T) {
		t.Parallel()
		album := &applemusic.Collection{
			ID:         "200099",
			Type:       applemusic.TypeAlbum,
			Name:       "Odd Numbering",
			Artist:     "Artist",
			TrackCount: 2,
			Tracks: []applemusic.Song{
				{ID: "s0", Name: "Intro", DiscNumber: 1, TrackNumber: 0, DurationInMillis: 60000},
				{ID: "s2", Name: "Main", DiscNumber: 1, TrackNumber: 2, DurationInMillis: 180000},
			},
		}
		rec := requestJSON(t, newLookupServer(t, &fakeCatalog{t: t, album: album}, nil), http.MethodGet, "/api/v1/albums/200099?storefront=cn", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
		}
		var got albumResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.TrackCount != 2 || len(got.Tracks) != 2 {
			t.Fatalf("odd numbering got track_count=%d len=%d, want 2/2 (no inflation)", got.TrackCount, len(got.Tracks))
		}
		if got.Tracks[0].ID != "s0" || got.Tracks[1].ID != "s2" {
			t.Fatalf("unexpected tracks: %+v", got.Tracks)
		}
	})

	t.Run("multi disc preserves disc_count and real catalog tracks without guessing disc slots", func(t *testing.T) {
		t.Parallel()
		album := &applemusic.Collection{
			ID:         "200001",
			Type:       applemusic.TypeAlbum,
			Name:       "Multi",
			Artist:     "Artist",
			TrackCount: 5,
			Tracks: []applemusic.Song{
				{ID: "s1", Name: "D1T1", DiscNumber: 1, TrackNumber: 1, TrackCount: 3, DiscTrackCount: 3, DiscCount: 2},
				{ID: "s3", Name: "D1T3", DiscNumber: 1, TrackNumber: 3, TrackCount: 3, DiscTrackCount: 3, DiscCount: 2},
				{ID: "s5", Name: "D2T2", DiscNumber: 2, TrackNumber: 2, TrackCount: 2, DiscTrackCount: 2, DiscCount: 2},
			},
		}
		rec := requestJSON(t, newLookupServer(t, &fakeCatalog{t: t, album: album}, nil), http.MethodGet, "/api/v1/albums/200001?storefront=cn", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
		}
		var got albumResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.TrackCount != 5 || len(got.Tracks) != 3 || got.DiscCount != 2 {
			t.Fatalf("multi-disc got track_count=%d len=%d disc_count=%d, want 5/3/2", got.TrackCount, len(got.Tracks), got.DiscCount)
		}
		if got.Tracks[0].ID != "s1" || got.Tracks[1].ID != "s3" || got.Tracks[2].ID != "s5" {
			t.Fatalf("multi-disc tracks = %+v", got.Tracks)
		}
	})

	t.Run("personal library album keeps subset track count", func(t *testing.T) {
		t.Parallel()
		libAlbum := &applemusic.Collection{
			ID:         "l.abc123",
			Type:       applemusic.TypeAlbum,
			Name:       "Partial In Library",
			Artist:     "Artist",
			TrackCount: 12,
			Tracks: []applemusic.Song{
				{ID: "i.3", Name: "Only Track 3", DiscNumber: 1, TrackNumber: 3, DurationInMillis: 180000},
			},
		}
		s := newServer(t, Deps{
			Catalog: libraryAlbumCatalog{fakeCatalog: &fakeCatalog{t: t}, libAlbum: libAlbum},
			Tokens:  tokenOf(mutToken),
		})
		rec := requestJSON(t, s.Routes(), http.MethodGet, "/api/v1/apple-library/albums/l.abc123", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET library album = %d %s", rec.Code, rec.Body.String())
		}
		var got albumResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Tracks) != 1 || got.TrackCount != 1 {
			t.Fatalf("library album track_count=%d len=%d, want 1/1", got.TrackCount, len(got.Tracks))
		}
	})
}

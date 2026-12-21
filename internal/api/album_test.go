package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/client"
	"amdl/internal/config"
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

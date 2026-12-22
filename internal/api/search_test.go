package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
)

// sampleSearch is a catalog search as applemusic.Search maps Apple's answer:
// the URLs carry the l= query Apple appends, as recorded in
// internal/applemusic/testdata/search-us.json.
func sampleSearch() *applemusic.SearchResults {
	return &applemusic.SearchResults{
		Songs: []applemusic.Song{{
			ID: "6814997425", Name: "Patient Zero", ArtistName: "Taylor Swift", AlbumName: "The Life of a Showgirl: The Encore", AlbumID: "6814997249",
			URL:        "https://music.apple.com/us/album/patient-zero/6814997249?i=6814997425&l=zh-Hans-CN",
			ArtworkURL: "https://is1-ssl.mzstatic.com/a/{w}x{h}bb.jpg", ArtworkColors: palette,
			ReleaseDate: "2026-09-24", GenreNames: []string{"Pop", "Music"}, DurationInMillis: 225868,
			ContentRating: "explicit", AppleDigitalMaster: true, AudioTraits: []string{"atmos", "lossless", "lossy-stereo", "spatial"},
		}},
		Albums: []applemusic.Collection{{
			ID: "6814997249", Type: applemusic.TypeAlbum, Name: "The Life of a Showgirl: The Encore", Artist: "Taylor Swift",
			URL:        "https://music.apple.com/us/album/the-life-of-a-showgirl-the-encore/6814997249?l=zh-Hans-CN",
			ArtworkURL: "https://is1-ssl.mzstatic.com/b/{w}x{h}bb.jpg", ReleaseDate: "2026-09-24", GenreNames: []string{"Pop"},
			TrackCount: 16, AudioTraits: []string{"lossless", "lossy-stereo"},
		}},
		Playlists: []applemusic.Collection{{
			ID: "pl.2553030a768547e9ab3e91230de8439f", Type: applemusic.TypePlaylist, Name: "Lo-fi beats to study, work, sleep and relax to", Artist: "BeatTape",
			URL:        "https://music.apple.com/us/playlist/lo-fi-beats-to-study-work-sleep-and-relax-to/pl.2553030a768547e9ab3e91230de8439f?l=zh-Hans-CN",
			ArtworkURL: "https://is1-ssl.mzstatic.com/c/{w}x{h}bb.jpg", AudioTraits: []string{"lossless"},
		}},
		NextOffset: map[applemusic.SearchType]int{applemusic.SearchSongs: 10},
	}
}

func decodeBody(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return got
}

func TestSearchReturnsOneGroupPerType(t *testing.T) {
	t.Parallel()
	catalog := &fakeCatalog{t: t, search: sampleSearch()}
	server := newLookupServer(t, catalog, func(c *config.Config) { c.Catalog.DefaultStorefront = "us" })
	recorder := requestJSON(t, server, http.MethodGet, "/api/v1/search?term=%20Taylor%20%20Swift%20", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	// The term is trimmed with inner runs of space collapsed, the storefront is
	// catalog.default_storefront, and every group is read, 10 per group.
	if want := []string{"search us/Taylor Swift [songs albums playlists artists music-videos] 10+0"}; !reflect.DeepEqual(catalog.calls, want) {
		t.Fatalf("catalog calls = %v, want %v", catalog.calls, want)
	}
	want := map[string]any{
		"term": "Taylor Swift", "storefront": "us",
		"songs": map[string]any{
			"items": []any{map[string]any{
				"id": "6814997425", "type": "song", "name": "Patient Zero",
				"url":         "https://music.apple.com/us/song/patient-zero/6814997425",
				"artwork_url": "https://is1-ssl.mzstatic.com/a/{w}x{h}bb.jpg", "artwork_bg_color": "101010",
				"artwork_text_color1": "f1f1f1", "artwork_text_color2": "e2e2e2", "artwork_text_color3": "d3d3d3", "artwork_text_color4": "c4c4c4",
				"artist_name": "Taylor Swift", "album_name": "The Life of a Showgirl: The Encore", "album_id": "6814997249", "release_date": "2026-09-24",
				"genre": "Pop", "duration_ms": float64(225868), "content_rating": "explicit", "apple_digital_master": true,
				"audio_traits": []any{"atmos", "lossless", "lossy-stereo", "spatial"},
			}},
			"next_offset": float64(10),
		},
		"albums": map[string]any{
			"items": []any{map[string]any{
				"id": "6814997249", "type": "album", "name": "The Life of a Showgirl: The Encore",
				"url":         "https://music.apple.com/us/album/the-life-of-a-showgirl-the-encore/6814997249",
				"artwork_url": "https://is1-ssl.mzstatic.com/b/{w}x{h}bb.jpg",
				"artist_name": "Taylor Swift", "release_date": "2026-09-24", "genre": "Pop", "track_count": float64(16),
				"audio_traits": []any{"lossless", "lossy-stereo"},
			}},
		},
		"playlists": map[string]any{
			"items": []any{map[string]any{
				"id": "pl.2553030a768547e9ab3e91230de8439f", "type": "playlist", "name": "Lo-fi beats to study, work, sleep and relax to",
				"url":         "https://music.apple.com/us/playlist/lo-fi-beats-to-study-work-sleep-and-relax-to/pl.2553030a768547e9ab3e91230de8439f",
				"artwork_url": "https://is1-ssl.mzstatic.com/c/{w}x{h}bb.jpg", "artist_name": "BeatTape",
				"audio_traits": []any{"lossless"},
			}},
		},
		// A group without hits is there, empty.
		"artists":      map[string]any{"items": []any{}},
		"music_videos": map[string]any{"items": []any{}},
	}
	if got := decodeBody(t, recorder.Body.Bytes()); !reflect.DeepEqual(got, want) {
		t.Fatalf("response = %v\nwant       %v", got, want)
	}
}

func TestSearchReadsOnlyTheRequestedTypes(t *testing.T) {
	t.Parallel()
	catalog := &fakeCatalog{t: t, search: sampleSearch()}
	routes := newLookupServer(t, catalog, nil)

	recorder := requestJSON(t, routes, http.MethodGet, "/api/v1/search?term=a&types=albums,songs&types=albums&storefront=JP&limit=50&offset=20", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	if want := []string{"search jp/a [songs albums] 50+20"}; !reflect.DeepEqual(catalog.calls, want) {
		t.Fatalf("catalog calls = %v, want %v", catalog.calls, want)
	}
	got := decodeBody(t, recorder.Body.Bytes())
	if _, ok := got["artists"]; ok {
		t.Fatalf("artists group present though not requested: %v", got)
	}
	if got["storefront"] != "jp" || got["songs"] == nil || got["albums"] == nil {
		t.Fatalf("response = %v", got)
	}

	catalog.calls = nil
	recorder = requestJSON(t, routes, http.MethodGet, "/api/v1/search?term=a&types=artists,playlists", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	if want := []string{"search cn/a [playlists artists] 10+0"}; !reflect.DeepEqual(catalog.calls, want) {
		t.Fatalf("catalog calls = %v, want %v", catalog.calls, want)
	}
	got = decodeBody(t, recorder.Body.Bytes())
	if got["playlists"] == nil || got["artists"] == nil || got["songs"] != nil || got["albums"] != nil {
		t.Fatalf("response = %v", got)
	}
}

func TestHitURLsDownloadTheHit(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		kind     applemusic.URLType
		appleURL string
		want     string
	}{
		{applemusic.TypeSong, "https://music.apple.com/jp/album/%E6%99%B4%E3%82%8B/1721450220?i=1721450223&l=ja", "https://music.apple.com/jp/song/%E6%99%B4%E3%82%8B/1721450223"},
		{applemusic.TypeSong, "", "https://music.apple.com/jp/song/1721450223"},
		{applemusic.TypeAlbum, "https://music.apple.com/jp/album/bubble-single/1889425900?l=ja", "https://music.apple.com/jp/album/bubble-single/1889425900"},
		{applemusic.TypePlaylist, "https://music.apple.com/jp/playlist/%E5%A4%9C/pl.2553030a768547e9ab3e91230de8439f?l=ja", "https://music.apple.com/jp/playlist/%E5%A4%9C/pl.2553030a768547e9ab3e91230de8439f"},
		{applemusic.TypePlaylist, "", "https://music.apple.com/jp/playlist/pl.2553030a768547e9ab3e91230de8439f"},
		{applemusic.TypeArtist, "https://music.apple.com/jp/artist/%E3%83%A8%E3%83%AB%E3%82%B7%E3%82%AB/1250709916", "https://music.apple.com/jp/artist/%E3%83%A8%E3%83%AB%E3%82%B7%E3%82%AB/1250709916"},
		{applemusic.TypeArtist, "not a url \x7f", "https://music.apple.com/jp/artist/1250709916"},
	} {
		id := map[applemusic.URLType]string{applemusic.TypeSong: "1721450223", applemusic.TypeAlbum: "1889425900", applemusic.TypePlaylist: "pl.2553030a768547e9ab3e91230de8439f", applemusic.TypeArtist: "1250709916"}[c.kind]
		got := hitURL(c.kind, "jp", id, c.appleURL)
		if got != c.want {
			t.Errorf("hitURL(%s, %q) = %q, want %q", c.kind, c.appleURL, got, c.want)
		}
		for _, mode := range []string{"song", "album"} {
			parsed, err := applemusic.ParseWithAlbumTrackMode(got, mode)
			if err != nil || parsed.Type != c.kind || parsed.ID != id || parsed.Storefront != "jp" {
				t.Errorf("%q in mode %s parses as %+v, %v", got, mode, parsed, err)
			}
		}
	}
}

func TestArtistAlbumsReturnsTheArtistAndNativeShelves(t *testing.T) {
	t.Parallel()
	catalog := &fakeCatalog{t: t,
		discography: &applemusic.ArtistDiscography{
			Artist: applemusic.Artist{ID: "159260351", Name: "Ado", URL: "https://music.apple.com/cn/artist/ado/159260351", GenreNames: []string{"J-Pop"}},
			Sections: []applemusic.ArtistSection{
				{ID: domain.ArtistIncludeAlbums, Albums: []applemusic.Collection{
					{ID: "a1", Name: "Zanmu", ReleaseDate: "2024-07-10", TrackCount: 16, ReleaseKind: domain.ArtistIncludeAlbums},
				}},
				{ID: domain.ArtistIncludeSingles, Albums: []applemusic.Collection{
					{ID: "s1", Name: "Show - Single", ReleaseDate: "2025-01-10", TrackCount: 1, IsSingle: true, ReleaseKind: domain.ArtistIncludeSingles},
					{ID: "s2", Name: "Rule - Single", ReleaseDate: "2024-07-05", TrackCount: 1, IsSingle: true, ReleaseKind: domain.ArtistIncludeSingles},
				}},
				{ID: domain.ArtistIncludeLive, Albums: []applemusic.Collection{
					{ID: "l1", Name: "Mars Live", ReleaseDate: "2024-04-10", TrackCount: 20, ReleaseKind: domain.ArtistIncludeLive},
				}},
				{ID: domain.ArtistIncludeAppearsOn, Albums: []applemusic.Collection{
					{ID: "g1", Name: "Guest - Single", ReleaseDate: "2025-02-01", TrackCount: 1, ReleaseKind: domain.ArtistIncludeAppearsOn},
				}},
			},
		},
	}
	srv := newLookupServer(t, catalog, nil)

	// Default include=all returns primary shelves (4 items, excluding appears_on), paged by limit/offset, and lists all 4 non-empty sections.
	recorder := requestJSON(t, srv, http.MethodGet, "/api/v1/artists/159260351/albums?storefront=cn&limit=2&offset=1", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	got := decodeBody(t, recorder.Body.Bytes())
	artist, _ := got["artist"].(map[string]any)
	albums, _ := got["albums"].(map[string]any)
	sections, _ := got["sections"].([]any)
	if got["storefront"] != "cn" || artist["name"] != "Ado" || got["include"] != "all" || got["primary_total"] != float64(4) || albums["next_offset"] != float64(3) {
		t.Fatalf("response = %v", got)
	}
	if len(sections) != 4 {
		t.Fatalf("sections = %v, want 4 non-empty shelves", sections)
	}
	if items, _ := albums["items"].([]any); len(items) != 2 || items[0].(map[string]any)["id"] != "a1" || items[0].(map[string]any)["release_kind"] != "albums" {
		t.Fatalf("albums = %v", albums)
	}

	// Filtering to appears_on serves only the appears_on shelf (from cache without re-reading catalog).
	recApp := requestJSON(t, srv, http.MethodGet, "/api/v1/artists/159260351/albums?storefront=cn&include=appears_on", "")
	if recApp.Code != http.StatusOK {
		t.Fatalf("appears_on status = %d, body %s", recApp.Code, recApp.Body.String())
	}
	gotApp := decodeBody(t, recApp.Body.Bytes())
	itemsApp, _ := gotApp["albums"].(map[string]any)["items"].([]any)
	if len(itemsApp) != 1 || itemsApp[0].(map[string]any)["id"] != "g1" {
		t.Fatalf("appears_on items = %v", itemsApp)
	}
	if len(catalog.calls) != 1 {
		t.Fatalf("catalog calls = %v, want 1 (second request should hit artist cache)", catalog.calls)
	}
}

func TestSearchISRCListsAllEditionsWithPaginationAndValidation(t *testing.T) {
	t.Parallel()
	catalog := &fakeCatalog{
		t: t,
		isrcSongs: []applemusic.Song{
			{ID: "1468058171", Name: "Cruel Summer", ArtistName: "Taylor Swift", AlbumName: "Lover", AlbumID: "1468058165",
				URL: "https://music.apple.com/us/album/cruel-summer/1468058165?i=1468058171"},
			{ID: "1715759782", Name: "Cruel Summer", ArtistName: "Taylor Swift", AlbumName: "The Cruelest Summer - Single", AlbumID: "1715759490",
				URL: "https://music.apple.com/us/album/cruel-summer/1715759490?i=1715759782"},
		},
	}
	srv := newLookupServer(t, catalog, func(c *config.Config) { c.Catalog.DefaultStorefront = "us" })

	// Paginated ISRC search returns songs with next_offset and empty other requested groups.
	rec := requestJSON(t, srv, http.MethodGet, "/api/v1/search?term=isrc:US-UG1-19-01472&limit=1&offset=0", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	got := decodeBody(t, rec.Body.Bytes())
	songsGroup, _ := got["songs"].(map[string]any)
	items, _ := songsGroup["items"].([]any)
	if len(items) != 1 || songsGroup["next_offset"] != float64(1) {
		t.Fatalf("songs group = %v, want 1 item with next_offset=1", songsGroup)
	}
	first := items[0].(map[string]any)
	if first["id"] != "1468058171" || first["album_id"] != "1468058165" {
		t.Fatalf("first hit = %v", first)
	}
	if albums, _ := got["albums"].(map[string]any); len(albums["items"].([]any)) != 0 {
		t.Fatalf("albums = %v, want empty", albums)
	}

	// Explicit storefront in term=isrc:jp:... overrides default storefront.
	recJP := requestJSON(t, srv, http.MethodGet, "/api/v1/search?term=isrc:jp:JPP302300157&types=songs", "")
	if recJP.Code != http.StatusOK {
		t.Fatalf("jp status = %d, body %s", recJP.Code, recJP.Body.String())
	}
	if gotJP := decodeBody(t, recJP.Body.Bytes()); gotJP["storefront"] != "jp" {
		t.Fatalf("jp storefront = %v, want jp", gotJP["storefront"])
	}

	// Conflicting query storefront and isrc:<sf>:<code> -> 400.
	recConflict := requestJSON(t, srv, http.MethodGet, "/api/v1/search?term=isrc:jp:JPP302300157&storefront=us", "")
	assertErrorCode(t, recConflict, http.StatusBadRequest, CodeInvalidRequest)

	// Invalid ISRC syntax -> 400.
	recBad := requestJSON(t, srv, http.MethodGet, "/api/v1/search?term=isrc:bad", "")
	assertErrorCode(t, recBad, http.StatusBadRequest, CodeInvalidRequest)
}

func TestArtistPagesKeepHotSnapshotsAndIsolateLanguage(t *testing.T) {
	t.Parallel()
	catalog := &fakeCatalog{t: t, discography: &applemusic.ArtistDiscography{Artist: applemusic.Artist{ID: "1"}}}
	s := newServer(t, Deps{Catalog: catalog})
	get := func(region, id string) {
		t.Helper()
		if _, err := s.artistDiscography(t.Context(), region, id); err != nil {
			t.Fatal(err)
		}
	}
	for i := range artistCacheMax {
		get("us", strconv.Itoa(i+1))
	}
	get("us", "1")
	get("us", "extra")
	get("us", "1")
	if len(catalog.calls) != artistCacheMax+1 {
		t.Fatalf("another artist evicted the hot snapshot; calls=%d", len(catalog.calls))
	}
	get("jp", "1")
	cfg := s.currentConfig()
	cfg.Catalog.Language = "ja-JP"
	s.cfg.Set(cfg)
	get("us", "1")
	if len(catalog.calls) != artistCacheMax+3 {
		t.Fatalf("reused results across storefronts or languages; calls=%d", len(catalog.calls))
	}
}

type heldArtistCatalog struct {
	*fakeCatalog
	calls   atomic.Int32
	release chan struct{}
}

func (c *heldArtistCatalog) ArtistDiscography(ctx context.Context, _, _ string) (applemusic.ArtistDiscography, error) {
	c.calls.Add(1)
	select {
	case <-c.release:
		return applemusic.ArtistDiscography{Artist: applemusic.Artist{ID: "1"}}, nil
	case <-ctx.Done():
		return applemusic.ArtistDiscography{}, ctx.Err()
	}
}

func TestConcurrentArtistPagesShareOneSnapshot(t *testing.T) {
	t.Parallel()
	catalog := &heldArtistCatalog{fakeCatalog: &fakeCatalog{t: t}}
	s := newServer(t, Deps{Catalog: catalog})
	synctest.Test(t, func(t *testing.T) {
		catalog.release = make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		read := func(ctx context.Context) error { _, err := s.artistDiscography(ctx, "us", "1"); return err }
		left := make(chan error, 1)
		go func() { left <- read(ctx) }()
		synctest.Wait()
		results := make(chan error, 8)
		for range cap(results) {
			go func() { results <- read(t.Context()) }()
		}
		synctest.Wait()
		cancel()
		if err := <-left; err != context.Canceled {
			t.Fatalf("canceled reader: %v", err)
		}
		close(catalog.release)
		for range cap(results) {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		if catalog.calls.Load() != 1 {
			t.Fatalf("fetches=%d", catalog.calls.Load())
		}
	})
}

func TestSearchContentRatingFiltering(t *testing.T) {
	t.Parallel()
	catalog := &fakeCatalog{
		t: t,
		search: &applemusic.SearchResults{
			Songs: []applemusic.Song{
				{ID: "s-exp", Name: "Track One", ArtistName: "Artist", ContentRating: "explicit"},
				{ID: "s-clean", Name: "Track One", ArtistName: "Artist", ContentRating: "clean"},
				{ID: "s-unrated", Name: "Instrumental", ArtistName: "Artist", ContentRating: ""},
			},
			Albums: []applemusic.Collection{
				{ID: "a-exp", Name: "Main Album", Artist: "Artist", ContentRating: "explicit"},
				{ID: "a-clean", Name: "Main Album", Artist: "Artist", ContentRating: "clean"},
				{ID: "a-only-clean", Name: "Clean Only", Artist: "Artist", ContentRating: "clean"},
				{ID: "a-unrated", Name: "Unrated Album", Artist: "Artist", ContentRating: ""},
			},
			NextOffset: map[applemusic.SearchType]int{
				applemusic.SearchSongs:  10,
				applemusic.SearchAlbums: 10,
			},
		},
	}
	server := newLookupServer(t, catalog, func(c *config.Config) {
		c.Catalog.DefaultStorefront = "us"
		c.Catalog.ContentRatingPreference = domain.ContentRatingExplicit
	})

	itemIDs := func(t *testing.T, body []byte, group string) ([]string, float64) {
		t.Helper()
		got := decodeBody(t, body)
		g := got[group].(map[string]any)
		rawItems := g["items"].([]any)
		ids := make([]string, 0, len(rawItems))
		for _, raw := range rawItems {
			ids = append(ids, raw.(map[string]any)["id"].(string))
		}
		next, _ := g["next_offset"].(float64)
		return ids, next
	}

	// Falls back to catalog.content_rating_preference ("explicit") and preserves NextOffset.
	rec := requestJSON(t, server, http.MethodGet, "/api/v1/search?term=test&types=songs,albums", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	if ids, next := itemIDs(t, rec.Body.Bytes(), "albums"); !reflect.DeepEqual(ids, []string{"a-exp", "a-only-clean", "a-unrated"}) || next != 10 {
		t.Fatalf("explicit config albums = %v next=%v, want [a-exp a-only-clean a-unrated] next=10", ids, next)
	}
	if ids, next := itemIDs(t, rec.Body.Bytes(), "songs"); !reflect.DeepEqual(ids, []string{"s-exp", "s-unrated"}) || next != 10 {
		t.Fatalf("explicit config songs = %v next=%v, want [s-exp s-unrated] next=10", ids, next)
	}

	// Per-request query override: clean.
	recClean := requestJSON(t, server, http.MethodGet, "/api/v1/search?term=test&types=albums&content_rating=clean", "")
	if recClean.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recClean.Code, recClean.Body.String())
	}
	if ids, next := itemIDs(t, recClean.Body.Bytes(), "albums"); !reflect.DeepEqual(ids, []string{"a-clean", "a-only-clean", "a-unrated"}) || next != 10 {
		t.Fatalf("clean override albums = %v next=%v, want [a-clean a-only-clean a-unrated] next=10", ids, next)
	}

	// Per-request query override: both overrides config "explicit".
	recBoth := requestJSON(t, server, http.MethodGet, "/api/v1/search?term=test&types=albums&content_rating=both", "")
	if recBoth.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recBoth.Code, recBoth.Body.String())
	}
	if ids, _ := itemIDs(t, recBoth.Body.Bytes(), "albums"); !reflect.DeepEqual(ids, []string{"a-exp", "a-clean", "a-only-clean", "a-unrated"}) {
		t.Fatalf("both override albums = %v", ids)
	}

	// Invalid content_rating returns 400.
	recBad := requestJSON(t, server, http.MethodGet, "/api/v1/search?term=test&content_rating=pg", "")
	assertErrorCode(t, recBad, http.StatusBadRequest, CodeInvalidRequest)
}

func TestArtistAlbumsContentRatingFiltering(t *testing.T) {
	t.Parallel()
	catalog := &fakeCatalog{
		t: t,
		discography: &applemusic.ArtistDiscography{
			Artist: applemusic.Artist{ID: "42", Name: "Artist"},
			Sections: []applemusic.ArtistSection{
				{ID: domain.ArtistIncludeAlbums, Albums: []applemusic.Collection{
					{ID: "al-exp", Name: "Deluxe", Artist: "Artist", ContentRating: "explicit", ReleaseDate: "2025-01-01"},
					{ID: "al-clean", Name: "Deluxe", Artist: "Artist", ContentRating: "clean", ReleaseDate: "2025-01-01"},
					{ID: "al-unrated", Name: "Acoustic", Artist: "Artist", ContentRating: "", ReleaseDate: "2024-01-01"},
				}},
				{ID: domain.ArtistIncludeSingles, Albums: []applemusic.Collection{
					{ID: "sg-exp", Name: "Lead", Artist: "Artist", ContentRating: "explicit", ReleaseDate: "2025-02-01"},
					{ID: "sg-clean", Name: "Lead", Artist: "Artist", ContentRating: "clean", ReleaseDate: "2025-02-01"},
					{ID: "sg-only-exp", Name: "B-Side", Artist: "Artist", ContentRating: "explicit", ReleaseDate: "2023-01-01"},
				}},
			},
		},
	}
	server := newLookupServer(t, catalog, func(c *config.Config) {
		c.Catalog.DefaultStorefront = "us"
		c.Catalog.ContentRatingPreference = domain.ContentRatingClean
	})

	// Default config ("clean") filters duplicate explicit editions and recomputes counts + PrimaryTotal.
	rec := requestJSON(t, server, http.MethodGet, "/api/v1/artists/42/albums", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	got := decodeBody(t, rec.Body.Bytes())
	if got["primary_total"] != float64(4) {
		t.Fatalf("primary_total = %v, want 4", got["primary_total"])
	}
	sections := got["sections"].([]any)
	if len(sections) != 2 || sections[0].(map[string]any)["count"] != float64(2) || sections[1].(map[string]any)["count"] != float64(2) {
		t.Fatalf("sections = %v, want counts 2 and 2", sections)
	}
	rawItems := got["albums"].(map[string]any)["items"].([]any)
	var ids []string
	for _, raw := range rawItems {
		ids = append(ids, raw.(map[string]any)["id"].(string))
	}
	if !reflect.DeepEqual(ids, []string{"sg-clean", "al-clean", "al-unrated", "sg-only-exp"}) {
		t.Fatalf("clean artist albums = %v", ids)
	}

	// Explicit override keeps explicit duplicates and still keeps unrated.
	recExp := requestJSON(t, server, http.MethodGet, "/api/v1/artists/42/albums?include=albums&content_rating=explicit", "")
	if recExp.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recExp.Code, recExp.Body.String())
	}
	rawExpItems := decodeBody(t, recExp.Body.Bytes())["albums"].(map[string]any)["items"].([]any)
	ids = nil
	for _, raw := range rawExpItems {
		ids = append(ids, raw.(map[string]any)["id"].(string))
	}
	if !reflect.DeepEqual(ids, []string{"al-exp", "al-unrated"}) {
		t.Fatalf("explicit albums = %v, want [al-exp al-unrated]", ids)
	}

	// Both override keeps all 6 primary releases.
	recBoth := requestJSON(t, server, http.MethodGet, "/api/v1/artists/42/albums?content_rating=both", "")
	if recBoth.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recBoth.Code, recBoth.Body.String())
	}
	if decodeBody(t, recBoth.Body.Bytes())["primary_total"] != float64(6) {
		t.Fatalf("both primary_total = %v, want 6", decodeBody(t, recBoth.Body.Bytes())["primary_total"])
	}

	// Invalid content_rating returns 400.
	recBad := requestJSON(t, server, http.MethodGet, "/api/v1/artists/42/albums?content_rating=invalid", "")
	assertErrorCode(t, recBad, http.StatusBadRequest, CodeInvalidRequest)
}

func TestDownloadAndLibraryAddValidateContentRating(t *testing.T) {
	t.Parallel()
	server := newLookupServer(t, &fakeCatalog{t: t}, nil)

	recDL := requestJSON(t, server, http.MethodPost, "/api/v1/downloads", `{"urls":["https://music.apple.com/us/artist/example/42"],"content_rating":"pg"}`)
	assertErrorCode(t, recDL, http.StatusBadRequest, CodeInvalidRequest)

	recLib := requestJSON(t, server, http.MethodPost, "/api/v1/library/add", `{"urls":["https://music.apple.com/us/artist/example/42"],"content_rating":"pg"}`)
	assertErrorCode(t, recLib, http.StatusBadRequest, CodeInvalidRequest)
}

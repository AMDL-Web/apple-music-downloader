package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/usertoken"
)

func newLookupServer(t *testing.T, catalog CatalogService, mutate func(*config.Config)) http.Handler {
	t.Helper()
	cfg := config.Default()
	if mutate != nil {
		mutate(&cfg)
	}
	return newServer(t, Deps{Config: config.NewStore(cfg), Catalog: catalog, AppleLibrary: &fakeAppleLibrary{}}).Routes()
}

func decodeLookup(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return got
}

var palette = applemusic.ArtworkColors{BgColor: "101010", TextColor1: "f1f1f1", TextColor2: "e2e2e2", TextColor3: "d3d3d3", TextColor4: "c4c4c4"}

func TestLookupAlbumReturnsLinkAndJobRowMetadata(t *testing.T) {
	t.Parallel()
	catalog := &fakeCatalog{t: t, album: &applemusic.Collection{
		ID: "1463409338", Name: "IGOR", Artist: "Tyler, The Creator", ArtistURL: "https://music.apple.com/us/artist/420368335",
		ArtworkURL: "https://is1.mzstatic.com/a/{w}x{h}bb.jpg", ArtworkColors: palette,
		ReleaseDate: "2019-05-17", GenreNames: []string{"Music", "Hip-Hop/Rap"},
		ContentRating: "explicit", AppleDigitalMaster: true, AudioTraits: []string{"lossless", "lossy-stereo"},
		Tracks: make([]applemusic.Song, 12),
	}}
	recorder := requestJSON(t, newLookupServer(t, catalog, nil), http.MethodPost, "/api/v1/lookup",
		`{"url":"  https://music.apple.com/us/album/igor/1463409338  "}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	want := map[string]any{
		"input": "https://music.apple.com/us/album/igor/1463409338", "type": "album", "storefront": "us", "id": "1463409338",
		"title": "IGOR", "artist_name": "Tyler, The Creator", "artist_id": "420368335", "artist_url": "https://music.apple.com/us/artist/420368335",
		"artwork_url": "https://is1.mzstatic.com/a/{w}x{h}bb.jpg", "artwork_bg_color": "101010",
		"artwork_text_color1": "f1f1f1", "artwork_text_color2": "e2e2e2", "artwork_text_color3": "d3d3d3", "artwork_text_color4": "c4c4c4",
		"release_date": "2019-05-17", "genre": "Hip-Hop/Rap", "track_count": float64(12),
		"content_rating": "explicit", "apple_digital_master": true, "audio_traits": []any{"lossless", "lossy-stereo"},
	}
	if got := decodeLookup(t, recorder.Body.Bytes()); !reflect.DeepEqual(got, want) {
		t.Fatalf("response = %v\nwant       %v", got, want)
	}
	if want := []string{"album us/1463409338"}; !reflect.DeepEqual(catalog.calls, want) {
		t.Fatalf("catalog calls = %v, want %v", catalog.calls, want)
	}
}

// An album link with ?i= follows catalog.album_track_url_mode like a
// submission, and reports the track either way.
func TestLookupAlbumTrackLinkFollowsTrackMode(t *testing.T) {
	t.Parallel()
	const link = "https://music.apple.com/us/album/igor/1463409338?i=1463409349"
	song := &applemusic.Song{
		ID: "1463409349", Name: "EARFQUAKE", ArtistName: "Tyler, The Creator", AlbumName: "IGOR", AlbumID: "1463409338",
		AlbumArtworkURL: "album-art", AlbumArtworkColors: palette, ReleaseDate: "2019-05-17",
		GenreNames: []string{"Hip-Hop/Rap"}, DurationInMillis: 190067, ContentRating: "explicit",
	}
	catalog := &fakeCatalog{t: t, song: song}
	recorder := requestJSON(t, newLookupServer(t, catalog, nil), http.MethodPost, "/api/v1/lookup", `{"url":"`+link+`"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	got := decodeLookup(t, recorder.Body.Bytes())
	for key, want := range map[string]any{
		"type": "song", "id": "1463409349", "track_id": "1463409349", "title": "EARFQUAKE", "album_name": "IGOR", "album_id": "1463409338",
		"artwork_url": "album-art", "artwork_bg_color": "101010", "track_count": float64(1), "duration_ms": float64(190067),
	} {
		if got[key] != want {
			t.Errorf("%s = %v, want %v", key, got[key], want)
		}
	}
	if _, ok := got["apple_digital_master"]; ok {
		t.Errorf("apple_digital_master present for a song that is not one: %v", got)
	}

	albumCatalog := &fakeCatalog{t: t, album: &applemusic.Collection{Name: "IGOR", Tracks: make([]applemusic.Song, 12)}}
	albumMode := newLookupServer(t, albumCatalog, func(cfg *config.Config) { cfg.Catalog.AlbumTrackURLMode = "album" })
	recorder = requestJSON(t, albumMode, http.MethodPost, "/api/v1/lookup", `{"url":"`+link+`"}`)
	got = decodeLookup(t, recorder.Body.Bytes())
	if got["type"] != "album" || got["id"] != "1463409338" || got["track_id"] != "1463409349" {
		t.Fatalf("album mode = %v", got)
	}
}

// A lookup reads private playlist covers with the wrapper's token and never
// echoes it.
func TestLookupPlaylistUsesTheWrapperTokenButNeverEchoesIt(t *testing.T) {
	t.Parallel()
	secret := strings.Repeat("S", 200)
	playlist := &applemusic.Collection{Name: "Mix", Artist: "Apple Music Hip-Hop", ArtworkURL: "pl-art", Tracks: make([]applemusic.Song, 50)}
	catalog := &fakeCatalog{t: t, playlist: playlist}
	handler := newServer(t, Deps{Config: config.NewStore(config.Default()), Catalog: catalog, AppleLibrary: &fakeAppleLibrary{},
		Tokens: usertoken.NewReading(func(string) (string, error) { return " " + secret + " ", nil })}).Routes()
	recorder := requestJSON(t, handler, http.MethodPost, "/api/v1/lookup", `{"url":"https://music.apple.com/us/playlist/mix/pl.u-abc"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	if catalog.token != secret {
		t.Fatalf("token passed to the catalog: %d bytes, want the wrapper's", len(catalog.token))
	}
	if body := recorder.Body.String(); strings.Contains(body, "token") {
		t.Fatalf("response mentions a token: %s", body)
	}
	got := decodeLookup(t, recorder.Body.Bytes())
	if got["title"] != "Mix" || got["curator_name"] != "Apple Music Hip-Hop" || got["track_count"] != float64(50) || got["artist_name"] != nil {
		t.Fatalf("playlist = %v", got)
	}

	// The request body no longer carries a token: the field is unknown.
	recorder = requestJSON(t, handler, http.MethodPost, "/api/v1/lookup", `{"url":"https://music.apple.com/us/playlist/mix/pl.u-abc","media_user_token":"x"}`)
	assertErrorCode(t, recorder, http.StatusBadRequest, "invalid_request")
	if !strings.Contains(recorder.Body.String(), "media_user_token") {
		t.Fatalf("error body %q does not name the unknown field", recorder.Body.String())
	}
}

// A song, album or playlist link is read in the account storefront, as its
// download is, so a us link on a cn account previews the cn release; the
// response keeps the link's storefront. A station is read in its own.
func TestLookupReadsInTheAccountStorefront(t *testing.T) {
	t.Parallel()
	catalog := &fakeCatalog{t: t, album: &applemusic.Collection{ID: "1463409338", Name: "IGOR", Tracks: make([]applemusic.Song, 9)},
		station: &applemusic.StationInfo{Name: "Chill Station", Format: "tracks"}}
	cfg := config.Default()
	handler := newServer(t, Deps{Config: config.NewStore(cfg), Catalog: catalog, AppleLibrary: &fakeAppleLibrary{},
		AccountStorefront: func(context.Context) (string, error) { return "cn", nil }}).Routes()

	recorder := requestJSON(t, handler, http.MethodPost, "/api/v1/lookup", `{"url":"https://music.apple.com/us/album/igor/1463409338"}`)
	got := decodeLookup(t, recorder.Body.Bytes())
	if recorder.Code != http.StatusOK || got["storefront"] != "us" || got["track_count"] != float64(9) {
		t.Fatalf("album: status %d, %v", recorder.Code, got)
	}
	requestJSON(t, handler, http.MethodPost, "/api/v1/lookup", `{"url":"https://music.apple.com/us/station/chill/ra.123"}`)
	if want := []string{"album cn/1463409338", "station us/ra.123"}; !reflect.DeepEqual(catalog.calls, want) {
		t.Fatalf("catalog calls = %v, want %v", catalog.calls, want)
	}
}

func TestLookupArtistFallsBackToAccountStorefrontAndKeepsCoveredLinkStorefront(t *testing.T) {
	t.Parallel()
	catalog := &fakeCatalog{
		t:      t,
		artist: &applemusic.Artist{ID: "159260351", Name: "Taylor Swift", URL: "https://music.apple.com/jp/artist/159260351"},
	}

	// 1. Only JP account: US artist URL reads JP catalog and reports storefront_read="jp" while keeping storefront="us".
	tokensJP := usertoken.NewReading(nil)
	tokensJP.SetAccounts([]usertoken.Account{{ID: "acc-jp", Region: "jp", Active: true}})
	handlerJP := newServer(t, Deps{
		Config:            config.NewStore(config.Default()),
		Catalog:           catalog,
		Tokens:            tokensJP,
		AppleLibrary:      &fakeAppleLibrary{},
		AccountStorefront: func(context.Context) (string, error) { return "jp", nil },
	}).Routes()

	rec := requestJSON(t, handlerJP, http.MethodPost, "/api/v1/lookup", `{"url":"https://music.apple.com/us/artist/taylor-swift/159260351"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	got := decodeLookup(t, rec.Body.Bytes())
	if got["storefront"] != "us" || got["storefront_read"] != "jp" {
		t.Fatalf("jp-only lookup = %v, want storefront=us storefront_read=jp", got)
	}
	if want := []string{"artist jp/159260351"}; !reflect.DeepEqual(catalog.calls, want) {
		t.Fatalf("catalog calls = %v, want %v", catalog.calls, want)
	}

	// 2. JP default + US covered account: US artist URL explicitly confirms the US read even when it matches the link.
	catalog.calls = nil
	tokensBoth := usertoken.NewReading(nil)
	tokensBoth.SetAccounts([]usertoken.Account{
		{ID: "acc-jp", Region: "jp", Active: true},
		{ID: "acc-us", Region: "us", Active: true},
	})
	handlerBoth := newServer(t, Deps{
		Config:            config.NewStore(config.Default()),
		Catalog:           catalog,
		Tokens:            tokensBoth,
		AppleLibrary:      &fakeAppleLibrary{},
		AccountStorefront: func(context.Context) (string, error) { return "jp", nil },
	}).Routes()

	recUS := requestJSON(t, handlerBoth, http.MethodPost, "/api/v1/lookup", `{"url":"https://music.apple.com/us/artist/taylor-swift/159260351"}`)
	if recUS.Code != http.StatusOK {
		t.Fatalf("covered us status = %d, body = %s", recUS.Code, recUS.Body.String())
	}
	gotUS := decodeLookup(t, recUS.Body.Bytes())
	if gotUS["storefront"] != "us" || gotUS["storefront_read"] != "us" {
		t.Fatalf("covered us lookup = %v, want storefront=us storefront_read=us", gotUS)
	}
	if want := []string{"artist us/159260351"}; !reflect.DeepEqual(catalog.calls, want) {
		t.Fatalf("covered us catalog calls = %v, want %v", catalog.calls, want)
	}
}

func TestLookupStationAndArtist(t *testing.T) {
	t.Parallel()
	station := &fakeCatalog{t: t, station: &applemusic.StationInfo{Name: "Chill Station", ArtworkURL: "st-art", Format: "tracks"}}
	recorder := requestJSON(t, newLookupServer(t, station, nil), http.MethodPost, "/api/v1/lookup",
		`{"url":"https://music.apple.com/us/station/chill/ra.123"}`)
	got := decodeLookup(t, recorder.Body.Bytes())
	if recorder.Code != http.StatusOK || got["curator_name"] != applemusic.StationCuratorName || got["needs_media_user_token"] != true || got["track_count"] != nil {
		t.Fatalf("station: status %d, %v", recorder.Code, got)
	}

	live := &fakeCatalog{t: t, station: &applemusic.StationInfo{Name: "Apple Music 1", Format: "stream", IsLive: true}}
	recorder = requestJSON(t, newLookupServer(t, live, nil), http.MethodPost, "/api/v1/lookup",
		`{"url":"https://music.apple.com/us/station/apple-music-1/ra.978194965"}`)
	got = decodeLookup(t, recorder.Body.Bytes())
	if recorder.Code != http.StatusOK || got["title"] != "Apple Music 1" || got["curator_name"] != applemusic.StationCuratorName {
		t.Fatalf("live station: status %d, %v", recorder.Code, got)
	}

	unsupported := &fakeCatalog{t: t, station: &applemusic.StationInfo{Name: "Unsupported Station", Format: "unsupported"}}
	recorder = requestJSON(t, newLookupServer(t, unsupported, nil), http.MethodPost, "/api/v1/lookup",
		`{"url":"https://music.apple.com/us/station/unsupported/ra.999999"}`)
	assertLookupErrorLink(t, recorder, http.StatusBadRequest, CodeInvalidRequest, "station")

	artist := &fakeCatalog{t: t, artist: &applemusic.Artist{Name: "Taylor Swift", URL: "https://music.apple.com/us/artist/159260351", GenreNames: []string{"Music", "Pop"}, ArtworkURL: "ar-art"}}
	recorder = requestJSON(t, newLookupServer(t, artist, nil), http.MethodPost, "/api/v1/lookup",
		`{"url":"https://music.apple.com/us/artist/taylor-swift/159260351"}`)
	got = decodeLookup(t, recorder.Body.Bytes())
	if recorder.Code != http.StatusOK || got["title"] != "Taylor Swift" || got["artist_name"] != "Taylor Swift" ||
		got["artist_url"] != "https://music.apple.com/us/artist/159260351" || got["genre"] != "Pop" || got["track_count"] != nil {
		t.Fatalf("artist: status %d, %v", recorder.Code, got)
	}
}

func TestLookupPreviewsMusicVideo(t *testing.T) {
	t.Parallel()
	catalog := &fakeCatalog{
		t: t,
		musicVideo: &applemusic.Song{
			ID:               "1558533900",
			Name:             "Never Gonna Give You Up",
			ArtistName:       "Rick Astley",
			ArtistID:         "669771",
			ArtistURL:        "https://music.apple.com/us/artist/rick-astley/669771",
			ArtworkURL:       "https://is1-ssl.mzstatic.com/mv/{w}x{h}bb.jpg",
			ReleaseDate:      "1987-07-27",
			GenreNames:       []string{"Pop", "Music"},
			DurationInMillis: 213000,
		},
	}
	handler := newLookupServer(t, catalog, nil)
	recorder := requestJSON(t, handler, http.MethodPost, "/api/v1/lookup",
		`{"url":"https://music.apple.com/us/music-video/never-gonna-give-you-up/1558533900"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("music-video lookup status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["type"] != "music-video" || got["id"] != "1558533900" ||
		got["title"] != "Never Gonna Give You Up" || got["artist_name"] != "Rick Astley" ||
		got["genre"] != "Pop" {
		t.Fatalf("music-video lookup = %v", got)
	}
}

func TestLookupRejectsLinksItCannotDownload(t *testing.T) {
	t.Parallel()
	catalog := &fakeCatalog{t: t}
	handler := newLookupServer(t, catalog, nil)

	for _, body := range []string{
		`{"url":"https://example.com/us/album/x/1"}`,
		`{"url":"https://music.apple.com/us/podcast/x/1"}`,
		`{"url":"   "}`,
		`{}`,
		`{"url":"https://music.apple.com/us/album/x/1","mediaUserToken":"typo"}`,
	} {
		recorder := requestJSON(t, handler, http.MethodPost, "/api/v1/lookup", body)
		details := assertErrorCode(t, recorder, http.StatusBadRequest, CodeInvalidRequest)
		if len(details) != 0 {
			t.Errorf("%s: details = %s, want none before the link parses", body, details)
		}
	}
	if len(catalog.calls) != 0 {
		t.Fatalf("catalog read for a rejected link: %v", catalog.calls)
	}
}

func TestLookupCatalogFailures(t *testing.T) {
	t.Parallel()
	const link = `{"url":"https://music.apple.com/us/album/igor/1463409338"}`
	upstream := &fakeCatalog{t: t, err: errors.New("catalog request failed: 500 Internal Server Error")}
	recorder := requestJSON(t, newLookupServer(t, upstream, nil), http.MethodPost, "/api/v1/lookup", link)
	assertLookupErrorLink(t, recorder, http.StatusBadGateway, CodeUpstreamError, "album")

	slow := &fakeCatalog{t: t, err: fmt.Errorf("get album: %w", context.DeadlineExceeded)}
	recorder = requestJSON(t, newLookupServer(t, slow, nil), http.MethodPost, "/api/v1/lookup", link)
	assertLookupErrorLink(t, recorder, http.StatusGatewayTimeout, CodeUpstreamTimeout, "album")
}

func TestLookupMissingIDIsNotFoundAndNoWarning(t *testing.T) {
	t.Parallel()
	const link = `{"url":"https://music.apple.com/us/album/igor/1463409338"}`
	for _, tt := range []struct {
		err      error
		status   int
		code     ErrorCode
		logLevel string
	}{
		{fmt.Errorf("get album: %w", notFoundError{}), http.StatusNotFound, CodeCatalogNotFound, "level=INFO"},
		{errors.New("Apple Music request for album 1463409338 in storefront us failed: 503 Service Unavailable"), http.StatusBadGateway, CodeUpstreamError, "level=WARN"},
	} {
		var logs strings.Builder
		server := newServer(t, Deps{
			Config: config.NewStore(config.Default()), Catalog: &fakeCatalog{t: t, err: tt.err},
			Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		})
		recorder := requestJSON(t, server.Routes(), http.MethodPost, "/api/v1/lookup", link)
		assertLookupErrorLink(t, recorder, tt.status, tt.code, "album")
		if line := logs.String(); !strings.Contains(line, "lookup failed") || !strings.Contains(line, tt.logLevel) {
			t.Fatalf("%v logged %q, want a %s lookup failed line", tt.err, line, tt.logLevel)
		}
	}
}

// assertLookupErrorLink checks the error envelope and that details.link
// carries the parsed link, so a client can still show what was pasted.
func assertLookupErrorLink(t *testing.T, recorder *httptest.ResponseRecorder, status int, code ErrorCode, wantType string) {
	t.Helper()
	raw := assertErrorCode(t, recorder, status, code)
	var details struct {
		Link lookupLinkFields `json:"link"`
	}
	if err := json.Unmarshal(raw, &details); err != nil {
		t.Fatalf("details %s: %v", raw, err)
	}
	if string(details.Link.Type) != wantType || details.Link.Storefront != "us" || details.Link.ID == "" || details.Link.Input == "" {
		t.Fatalf("details.link = %+v, want type %s", details.Link, wantType)
	}
}

type rateLimitedError struct{ delay time.Duration }

func (rateLimitedError) Error() string               { return "Apple Music request failed: 429 Too Many Requests" }
func (rateLimitedError) RateLimited() bool           { return true }
func (e rateLimitedError) RetryDelay() time.Duration { return e.delay }

func TestCatalogRateLimitReturns429AndRetryAfter(t *testing.T) {
	t.Parallel()
	t.Run("lookup with Retry-After", func(t *testing.T) {
		srv := newLookupServer(t, &fakeCatalog{t: t, err: fmt.Errorf("wrap: %w", rateLimitedError{delay: 1500 * time.Millisecond})}, nil)
		recorder := requestJSON(t, srv, http.MethodPost, "/api/v1/lookup", `{"url":"https://music.apple.com/us/album/igor/1463409338"}`)
		assertLookupErrorLink(t, recorder, http.StatusTooManyRequests, CodeUpstreamRateLimited, "album")
		if got := recorder.Header().Get("Retry-After"); got != "2" {
			t.Fatalf("Retry-After = %q, want %q", got, "2")
		}
	})

	t.Run("search without Retry-After", func(t *testing.T) {
		srv := newLookupServer(t, &fakeCatalog{t: t, err: rateLimitedError{}}, nil)
		recorder := requestJSON(t, srv, http.MethodGet, "/api/v1/search?term=igor", "")
		assertErrorCode(t, recorder, http.StatusTooManyRequests, CodeUpstreamRateLimited)
		if got := recorder.Header().Get("Retry-After"); got != "" {
			t.Fatalf("Retry-After = %q, want empty", got)
		}
	})
}

func TestLookupISRCResolvesPrimarySongAndRejectsInvalidOrMissing(t *testing.T) {
	t.Parallel()
	song := applemusic.Song{
		ID: "1445304939", Name: "Cut To The Feeling", ArtistName: "Carly Rae Jepsen", ArtistID: "284363062",
		ArtistURL: "https://music.apple.com/us/artist/carly-rae-jepsen/284363062",
		AlbumName: "Cut To The Feeling - Single", AlbumID: "1445304934",
		ArtworkURL: "https://is1.mzstatic.com/art/{w}x{h}bb.jpg", ArtworkColors: palette,
		ReleaseDate: "2017-04-10", GenreNames: []string{"Pop", "Music"}, DurationInMillis: 207959,
		AudioTraits: []string{"lossless", "lossy-stereo"},
	}
	catalog := &fakeCatalog{t: t, isrcSongs: []applemusic.Song{song}}
	srv := newLookupServer(t, catalog, func(c *config.Config) { c.Catalog.DefaultStorefront = "us" })

	rec := requestJSON(t, srv, http.MethodPost, "/api/v1/lookup", `{"url":" isrc:us-um7-17-03861 "}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	got := decodeLookup(t, rec.Body.Bytes())
	if got["type"] != "song" || got["storefront"] != "us" || got["id"] != "1445304939" || got["album_id"] != "1445304934" || got["title"] != "Cut To The Feeling" {
		t.Fatalf("lookup isrc = %v", got)
	}
	if want := []string{"isrc us/USUM71703861"}; !reflect.DeepEqual(catalog.calls, want) {
		t.Fatalf("catalog calls = %v, want %v", catalog.calls, want)
	}

	// Explicit storefront isrc:jp:...
	recJP := requestJSON(t, srv, http.MethodPost, "/api/v1/lookup", `{"url":"isrc:jp:JPP302300157"}`)
	if recJP.Code != http.StatusOK {
		t.Fatalf("jp status = %d, body %s", recJP.Code, recJP.Body.String())
	}
	if gotJP := decodeLookup(t, recJP.Body.Bytes()); gotJP["storefront"] != "jp" {
		t.Fatalf("jp storefront = %v", gotJP)
	}

	// Invalid ISRC -> 400 invalid_request.
	recBad := requestJSON(t, srv, http.MethodPost, "/api/v1/lookup", `{"url":"isrc:bad"}`)
	assertErrorCode(t, recBad, http.StatusBadRequest, CodeInvalidRequest)

	// Unmatched ISRC -> 404 catalog_not_found with details.link.
	emptySrv := newLookupServer(t, &fakeCatalog{t: t, isrcSongs: nil}, func(c *config.Config) { c.Catalog.DefaultStorefront = "us" })
	recNF := requestJSON(t, emptySrv, http.MethodPost, "/api/v1/lookup", `{"url":"isrc:XX0000000000"}`)
	assertLookupErrorLink(t, recNF, http.StatusNotFound, CodeCatalogNotFound, "song")
}

func TestPublicCatalogReadsSkipAccountToken(t *testing.T) {
	t.Parallel()
	tokens := usertoken.NewReading(func(string) (string, error) { t.Error("unexpected account token lookup"); return "", nil })
	catalog := &fakeCatalog{t: t, album: &applemusic.Collection{Name: "Album"}, song: &applemusic.Song{ID: "1463409349", Name: "Song"}, artist: &applemusic.Artist{Name: "Artist"}, station: &applemusic.StationInfo{Name: "Station", Format: "tracks"}, playlist: samplePlaylist()}
	h := newServer(t, Deps{Tokens: tokens, Catalog: catalog, AppleLibrary: &fakeAppleLibrary{}}).Routes()
	for _, path := range []string{"album/igor/1463409338", "album/igor/1463409338?i=1463409349", "station/chill/ra.123", "artist/name/159260351", "playlist/mix/pl.abc"} {
		r := requestJSON(t, h, http.MethodPost, "/api/v1/lookup", `{"url":"https://music.apple.com/us/`+path+`"}`)
		if r.Code != http.StatusOK {
			t.Errorf("%s: %d %s", path, r.Code, r.Body)
		}
	}
	if r := requestJSON(t, h, http.MethodGet, "/api/v1/playlists/"+catalog.playlist.ID+"?storefront=us", ""); r.Code != http.StatusOK {
		t.Errorf("playlist: %d %s", r.Code, r.Body)
	}
}

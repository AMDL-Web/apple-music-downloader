package applemusic

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/config"
	"amdl/internal/limits"
	"github.com/SyngUp/amcore-hiro-go/playback"
)

var enUS = config.CatalogConfig{Language: "en-US"}

func TestCatalogAdaptiveGate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cfg := enUS
		cfg.MaxParallelRequests = 4
		client := NewCatalogClient(cfg, nil, withDeveloperTokenProvider(func(context.Context, bool) (string, time.Time, error) {
			return testWebToken, time.Now().Add(time.Hour), nil
		}))
		client.retryDelay = func(http.Header) time.Duration { return 50 * time.Millisecond }

		var throttleFirst atomic.Bool
		throttleFirst.Store(true)
		client.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if (req.URL.Hostname() == "amp-api-edge.music.apple.com" || req.URL.Hostname() == "amp-api.music.apple.com") && throttleFirst.CompareAndSwap(true, false) {
				resp := jsonResponse(http.StatusTooManyRequests, `{"message":"too many requests"}`)
				resp.Request = req
				return resp, nil
			}
			if strings.HasSuffix(req.URL.Path, "/missing") {
				resp := jsonResponse(http.StatusNotFound, `{"errors":[{"status":"404"}]}`)
				resp.Request = req
				return resp, nil
			}
			id := req.URL.Path[strings.LastIndexByte(req.URL.Path, '/')+1:]
			resp := jsonResponse(http.StatusOK, fmt.Sprintf(`{"data":[{"id":%q,"type":"songs","attributes":{"name":"Song","artistName":"Artist","albumName":"Album"},"relationships":{}}]}`, id))
			resp.Request = req
			return resp, nil
		})

		const ceiling = config.CatalogRequestsPerSecond
		if s := client.PressureSnapshot(); s.EffectiveRPS != ceiling || s.CooldownMS != 0 {
			t.Fatalf("initial gate: %+v", s)
		}

		// First Song call hits a real HTTP 429, backs off to 5 RPS, and retries to 200.
		if _, err := client.Song(context.Background(), "us", "1"); err != nil {
			t.Fatalf("Song after 429 retry: %v", err)
		}
		after429 := client.PressureSnapshot().EffectiveRPS
		if after429 >= ceiling || after429 < 4.5 {
			t.Fatalf("effective RPS after catalog 429 = %v, want ~5", after429)
		}

		// An unpaced CDN 429 sharing the same RequestGate must cool down only that CDN host
		// without halving the catalog token-bucket rate.
		cdnClient := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusTooManyRequests, Header: make(http.Header), Body: http.NoBody, Request: req}, nil
		})}
		cdnReq, _ := http.NewRequest(http.MethodGet, "https://is1-ssl.mzstatic.com/image/thumb/cover.jpg", nil)
		cdnResp, err := client.RequestGate().DoWithCooldown(context.Background(), cdnClient, cdnReq, false, func(http.Header) time.Duration {
			return 2 * time.Second
		}, false)
		if err != nil {
			t.Fatalf("unpaced CDN DoWithCooldown: %v", err)
		}
		_ = cdnResp.Body.Close()
		if got := client.PressureSnapshot(); got.EffectiveRPS != after429 || got.CooldownMS != 0 {
			t.Fatalf("unpaced CDN 429 leaked into catalog gate: %+v (want EffectiveRPS=%v, CooldownMS=0)", got, after429)
		}

		// Subsequent healthy catalog 200 and fast 404 responses recover EffectiveRPS to ceiling
		// end-to-end without any manual ObserveSuccess calls.
		for i := 2; i <= 100; i++ {
			if i%5 == 0 {
				_, _ = client.Song(context.Background(), "us", "missing")
			} else {
				if _, err := client.Song(context.Background(), "us", fmt.Sprintf("s-%d", i)); err != nil {
					t.Fatalf("Song %d: %v", i, err)
				}
			}
			if client.RequestGate().CurrentRate() > ceiling {
				t.Fatalf("exceeded catalog ceiling: %v", client.RequestGate().CurrentRate())
			}
		}
		if s := client.PressureSnapshot(); s.EffectiveRPS != ceiling || s.CooldownMS != 0 {
			t.Fatalf("did not recover to ceiling through real HTTP traffic: %+v", s)
		}
	})
}

func TestCatalogLeavesInjectedGateStatic(t *testing.T) {
	t.Parallel()
	gate := limits.NewRequestGate(2, 7, 1)
	client := NewCatalogClient(enUS, nil, withRequestGate(gate))
	gate.Penalize(time.Second)
	if client.RequestGate() != gate || client.PressureSnapshot().EffectiveRPS != 7 {
		t.Fatal("client replaced or enabled adaptation on the caller's gate")
	}
}

func TestCatalogAdaptiveGateProxySwitchAndSlowBaselineRecovery(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var currentProxy atomic.Value
		currentProxy.Store("")
		var latencyNS atomic.Int64
		latencyNS.Store(int64(100 * time.Millisecond))

		cfg := enUS
		cfg.MaxParallelRequests = 4
		client := NewCatalogClient(
			cfg,
			nil,
			WithProxy(func() string { return currentProxy.Load().(string) }),
			withDeveloperTokenProvider(func(context.Context, bool) (string, time.Time, error) {
				return testWebToken, time.Now().Add(time.Hour), nil
			}),
		)
		client.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if d := time.Duration(latencyNS.Load()); d > 0 {
				time.Sleep(d)
			}
			id := req.URL.Path[strings.LastIndexByte(req.URL.Path, '/')+1:]
			resp := jsonResponse(http.StatusOK, fmt.Sprintf(`{"data":[{"id":%q,"type":"songs","attributes":{"name":"Song","artistName":"Artist","albumName":"Album"},"relationships":{}}]}`, id))
			resp.Request = req
			return resp, nil
		})

		const ceiling = config.CatalogRequestsPerSecond
		// Warm a fast 100ms direct baseline.
		for i := range 8 {
			if _, err := client.SongMetadata(context.Background(), "us", fmt.Sprintf("fast-%d", i)); err != nil {
				t.Fatal(err)
			}
		}

		// Live proxy change resets the RTT baseline immediately so 2s responses
		// over the new proxy incur zero false congestion backoff.
		currentProxy.Store("http://127.0.0.1:8080")
		latencyNS.Store(int64(2 * time.Second))
		for i := range 6 {
			if _, err := client.SongMetadata(context.Background(), "us", fmt.Sprintf("proxy-%d", i)); err != nil {
				t.Fatal(err)
			}
			if got := client.PressureSnapshot().EffectiveRPS; got != ceiling {
				t.Fatalf("proxy switch triggered false backoff at request %d: EffectiveRPS=%v, want %v", i, got, ceiling)
			}
		}

		// Without changing proxy, simulate a fast 100ms phase followed by sustained
		// 2s heavy responses (e.g., 64-song batches): initial spikes back off, then
		// ewmaRTT re-anchors and recovers back to ceiling instead of pinning at 1 RPS.
		latencyNS.Store(int64(100 * time.Millisecond))
		client.RequestGate().ResetAdaptiveBaseline()
		for i := range 8 {
			if _, err := client.SongMetadata(context.Background(), "us", fmt.Sprintf("relearn-fast-%d", i)); err != nil {
				t.Fatal(err)
			}
		}
		latencyNS.Store(int64(2 * time.Second))
		for i := range 220 {
			if _, err := client.SongMetadata(context.Background(), "us", fmt.Sprintf("relearn-slow-%d", i)); err != nil {
				t.Fatal(err)
			}
		}
		if got := client.PressureSnapshot().EffectiveRPS; got != ceiling {
			t.Fatalf("sustained slower route stayed throttled: EffectiveRPS=%v, want %v", got, ceiling)
		}
	})
}

func TestSongRequestsAndMapsExtendedAssetURLs(t *testing.T) {
	t.Parallel()
	var extend string
	client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
		extend = req.URL.Query().Get("extend")
		return jsonResponse(http.StatusOK, `{"data":[{"id":"123","type":"songs","attributes":{"name":"Song","artistName":"Artist","albumName":"Album","extendedAssetUrls":{"enhancedHls":"https://example.test/master.m3u8"}},"relationships":{}}]}`)
	})

	song, err := client.Song(context.Background(), "cn", "123")
	if err != nil {
		t.Fatal(err)
	}
	if extend != "extendedAssetUrls" {
		t.Fatalf("extend query = %q, want extendedAssetUrls", extend)
	}
	if song.EnhancedHLS != "https://example.test/master.m3u8" || !song.ExtendedAssetURLsResolved {
		t.Fatalf("EnhancedHLS = %q, ExtendedAssetURLsResolved = %v", song.EnhancedHLS, song.ExtendedAssetURLsResolved)
	}
}

func TestSongMetadataDoesNotFollowAlbumRelationship(t *testing.T) {
	t.Parallel()
	var paths []string
	client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
		paths = append(paths, req.URL.Path)
		return jsonResponse(http.StatusOK, `{"data":[{"id":"song-1","type":"songs","attributes":{"name":"Song","artistName":"Artist","albumName":"Album"},"relationships":{"albums":{"data":[{"id":"album-1","type":"albums","attributes":{"name":"Album","artistName":"Album Artist","trackCount":10}}]}}}]}`)
	})

	song, err := client.SongMetadata(context.Background(), "cn", "song-1")
	if err != nil {
		t.Fatal(err)
	}
	if song.AlbumID != "album-1" || song.TrackCount != 10 {
		t.Fatalf("song metadata = %+v, want mapped album relationship", song)
	}
	if got, want := paths, []string{"/v1/catalog/cn/songs/song-1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("request paths = %#v, want %#v", got, want)
	}
}

func TestSongStillFollowsAlbumRelationshipForFullMetadata(t *testing.T) {
	t.Parallel()
	var paths []string
	serve := routes(map[string]string{
		"/v1/catalog/cn/songs/song-1":   fixture(t, "catalog/song-1-in-album-1.json"),
		"/v1/catalog/cn/albums/album-1": fixture(t, "catalog/album-1-two-tracks.json"),
	})
	client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
		paths = append(paths, req.URL.Path)
		return serve(req)
	})

	song, err := client.Song(context.Background(), "cn", "song-1")
	if err != nil {
		t.Fatal(err)
	}
	if song.AlbumArtist != "Album Artist" || song.AlbumArtworkURL != "album-art" || song.AlbumArtistID != "artist-1" || song.AlbumArtistArtworkURL != "artist-art" || song.TrackCount != 2 || song.DiscCount != 1 {
		t.Fatalf("enriched song = %+v", song)
	}
	// The song resource carried no artist relationship of its own, so the
	// artist page has to come from the album it was enriched with.
	if song.ArtistURL != "https://music.apple.com/cn/artist/album-artist/artist-1" {
		t.Fatalf("enriched song artist url = %q", song.ArtistURL)
	}
	if got, want := paths, []string{"/v1/catalog/cn/songs/song-1", "/v1/catalog/cn/albums/album-1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("request paths = %#v, want %#v", got, want)
	}
}

func TestAlbumFallsBackToTheExtendedArtistURL(t *testing.T) {
	t.Parallel()
	var extend, extendSongs string
	client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
		extend = req.URL.Query().Get("extend")
		extendSongs = req.URL.Query().Get("extend[songs]")
		// Included artist without attributes.url — only the extended
		// album attribute carries the page.
		return jsonResponse(http.StatusOK, `{"data":[{"id":"album-1","type":"albums","attributes":{"name":"Album","artistName":"Album Artist","artistUrl":"https://music.apple.com/cn/artist/album-artist/artist-1","artwork":{"url":"album-art","bgColor":"102030"},"trackCount":2},"relationships":{"artists":{"data":[{"id":"artist-1","attributes":{"name":"Album Artist"}}]},"tracks":{"data":[{"id":"song-1","type":"songs","attributes":{"name":"Song","trackNumber":1,"discNumber":1,"extendedAssetUrls":{"enhancedHls":"https://example.test/s1.m3u8"}}},{"id":"song-2","type":"songs","attributes":{"name":"Legacy","trackNumber":2,"discNumber":1}}]}}}]}`)
	})

	album, err := client.Album(context.Background(), "cn", "album-1")
	if err != nil {
		t.Fatal(err)
	}
	if extend != "artistUrl" || extendSongs != "extendedAssetUrls" {
		t.Fatalf("extend = %q, extend[songs] = %q, want artistUrl / extendedAssetUrls", extend, extendSongs)
	}
	if album.ArtistURL != "https://music.apple.com/cn/artist/album-artist/artist-1" {
		t.Fatalf("album artist url = %q", album.ArtistURL)
	}
	if len(album.Tracks) != 2 {
		t.Fatalf("tracks = %d, want 2", len(album.Tracks))
	}
	if album.Tracks[0].EnhancedHLS != "https://example.test/s1.m3u8" || !album.Tracks[0].ExtendedAssetURLsResolved {
		t.Fatalf("track 0 = %+v, want EnhancedHLS and ExtendedAssetURLsResolved=true", album.Tracks[0])
	}
	if album.Tracks[0].AlbumArtworkURL != "album-art" || album.Tracks[0].AlbumArtworkColors.BgColor != "102030" || album.Tracks[0].ArtistURL != album.ArtistURL {
		t.Fatalf("track 0 album art/artist url = %+v", album.Tracks[0])
	}
	// A track without an Enhanced HLS manifest in the album response must still
	// be marked resolved so downstream downloaders do not refetch SongMetadata.
	if album.Tracks[1].EnhancedHLS != "" || !album.Tracks[1].ExtendedAssetURLsResolved {
		t.Fatalf("track 1 = %+v, want empty EnhancedHLS with ExtendedAssetURLsResolved=true", album.Tracks[1])
	}
}

func TestAlbumFetchesAllTrackPages(t *testing.T) {
	t.Parallel()
	var paths []string
	serve := routes(map[string]string{
		"/v1/catalog/cn/albums/album-1":        fixture(t, "catalog/album-paged.json"),
		"/v1/catalog/cn/albums/album-1/tracks": fixture(t, "catalog/album-paged-tracks-offset-1.json"),
	})
	client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
		paths = append(paths, req.URL.RequestURI())
		return serve(req)
	})

	album, err := client.Album(context.Background(), "cn", "album-1")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := trackIDs(album.Tracks), []string{"song-1", "video-1", "song-2", "video-2", "song-3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("track IDs = %#v, want %#v", got, want)
	}
	if !album.Tracks[1].IsMusicVideo() || !album.Tracks[3].IsMusicVideo() {
		t.Fatalf("expected video-1 and video-2 to be music videos: %+v", album.Tracks)
	}
	if got, want := album.Tracks[4].DiscCount, 2; got != want {
		t.Fatalf("last track DiscCount = %d, want %d", got, want)
	}
	if len(paths) != 2 || paths[1] != "/v1/catalog/cn/albums/album-1/tracks?extend=extendedAssetUrls&include=artists&offset=1" {
		t.Fatalf("request paths = %#v", paths)
	}
	for _, tr := range album.Tracks {
		if !tr.IsMusicVideo() && !tr.ExtendedAssetURLsResolved {
			t.Fatalf("paged track %s missing ExtendedAssetURLsResolved", tr.ID)
		}
	}
}

func TestAlbumTrackPageMergesExistingExtendQuery(t *testing.T) {
	t.Parallel()
	var pageQuery string
	client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
		switch req.URL.Path {
		case "/v1/catalog/cn/albums/album-1":
			return jsonResponse(http.StatusOK, `{"data":[{"id":"album-1","type":"albums","attributes":{"name":"Album","artistName":"Artist","trackCount":2},"relationships":{"tracks":{"data":[{"id":"s1","type":"songs","attributes":{"name":"One","trackNumber":1,"discNumber":1}}],"next":"/v1/catalog/cn/albums/album-1/tracks?extend=artistUrl&offset=1"}}}]}`)
		case "/v1/catalog/cn/albums/album-1/tracks":
			pageQuery = req.URL.Query().Get("extend")
			return jsonResponse(http.StatusOK, `{"data":[{"id":"s2","type":"songs","attributes":{"name":"Two","trackNumber":2,"discNumber":1,"extendedAssetUrls":{"enhancedHls":"https://example.test/s2.m3u8"}}}]}`)
		default:
			return jsonResponse(http.StatusNotFound, `{}`)
		}
	})

	album, err := client.Album(context.Background(), "cn", "album-1")
	if err != nil {
		t.Fatal(err)
	}
	if pageQuery != "artistUrl,extendedAssetUrls" {
		t.Fatalf("paged tracks extend query = %q, want artistUrl,extendedAssetUrls", pageQuery)
	}
	if len(album.Tracks) != 2 || album.Tracks[1].EnhancedHLS != "https://example.test/s2.m3u8" || !album.Tracks[1].ExtendedAssetURLsResolved {
		t.Fatalf("paged track = %+v", album.Tracks)
	}
}

// albumWithTracks is an album answer whose track relationship lists tracks,
// each given as {id, type, trackNumber, discNumber}.
func albumWithTracks(trackCount int, tracks ...[4]any) string {
	list := ""
	for i, track := range tracks {
		if i > 0 {
			list += ","
		}
		list += fmt.Sprintf(`{"id":%q,"type":%q,"attributes":{"name":"T","trackNumber":%d,"discNumber":%d}}`, track[0], track[1], track[2], track[3])
	}
	return fmt.Sprintf(`{"data":[{"id":"album-1","type":"albums","attributes":{"name":"Album","artistName":"Album Artist","trackCount":%d},"relationships":{"tracks":{"data":[%s]}}}]}`, trackCount, list)
}

// TestAlbumTrackCounts pins the "track N of M" denominator.
func TestAlbumTrackCounts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		body           string
		wantTrackCount []int
		wantDiscCount  int
		wantAlbumCount int
	}{
		{
			// Apple's album trackCount is the whole release — a real 29+19
			// two-disc album reports 48 — which would tag every track of both
			// discs as N of 48. Embedded music videos are included on their
			// disc and counted toward that disc's total.
			name: "multi-disc counts tracks per disc",
			body: albumWithTracks(4,
				[4]any{"song-1", "songs", 1, 1}, [4]any{"song-2", "songs", 2, 1},
				[4]any{"video-1", "music-videos", 3, 1}, [4]any{"song-3", "songs", 1, 2}),
			wantTrackCount: []int{3, 3, 3, 1},
			wantDiscCount:  2,
		},
		{
			// [regression] A storefront that withholds songs from the
			// relationship: counting the returned entries would report 2 for a
			// disc whose numbering already reaches 3, so the total comes from
			// Apple's trackNumber. Disc 1 track 2 and disc 2 track 1 are missing.
			name: "withheld tracks infer disc totals from track numbers",
			body: albumWithTracks(5,
				[4]any{"song-1", "songs", 1, 1}, [4]any{"song-3", "songs", 3, 1}, [4]any{"song-5", "songs", 2, 2}),
			wantTrackCount: []int{3, 3, 2},
			wantDiscCount:  2,
		},
		{
			// On a one-disc album Apple's count stays authoritative, because it
			// still reports the full length when a storefront withholds
			// individual tracks; the record's withheld_count is the difference.
			name:           "single disc keeps Apple's track count",
			body:           albumWithTracks(12, [4]any{"song-1", "songs", 1, 1}, [4]any{"song-2", "songs", 2, 1}),
			wantTrackCount: []int{12, 12},
			wantDiscCount:  1,
			wantAlbumCount: 12,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := newTestClient(t, enUS, func(*http.Request) *http.Response { return jsonResponse(http.StatusOK, tt.body) })
			album, err := client.Album(context.Background(), "cn", "album-1")
			if err != nil {
				t.Fatal(err)
			}
			var got []int
			for _, track := range album.Tracks {
				got = append(got, track.TrackCount)
				if track.DiscCount != tt.wantDiscCount {
					t.Errorf("track %s DiscCount = %d, want %d", track.ID, track.DiscCount, tt.wantDiscCount)
				}
			}
			if !reflect.DeepEqual(got, tt.wantTrackCount) {
				t.Fatalf("TrackCount per track = %v, want %v", got, tt.wantTrackCount)
			}
			if tt.wantAlbumCount != 0 && album.TrackCount != tt.wantAlbumCount {
				t.Fatalf("album TrackCount = %d, want %d", album.TrackCount, tt.wantAlbumCount)
			}
		})
	}
}

func TestArtistAlbumsFetchesIncludedAlbumsAndNextPages(t *testing.T) {
	t.Parallel()
	var paths []string
	var include string
	serve := routes(map[string]string{
		"/v1/catalog/cn/artists/artist-1":        fixture(t, "catalog/artist-with-albums.json"),
		"/v1/catalog/cn/artists/artist-1/albums": fixture(t, "catalog/artist-albums-offset-2.json"),
	})
	client := newTestClient(t, config.CatalogConfig{Language: "zh-Hans_CN"}, func(req *http.Request) *http.Response {
		paths = append(paths, req.URL.RequestURI())
		if req.URL.Path == "/v1/catalog/cn/artists/artist-1" {
			include = req.URL.Query().Get("include")
		}
		return serve(req)
	})

	artist, err := client.ArtistAlbums(context.Background(), "cn", "artist-1")
	if err != nil {
		t.Fatal(err)
	}
	if include != "albums" {
		t.Fatalf("include query = %q, want albums", include)
	}
	if artist.ID != "artist-1" || artist.Name != "Artist" || artist.ArtworkURL != "artist-art" {
		t.Fatalf("artist metadata = %+v, want id/name/artwork from artist payload", artist.Artist)
	}
	if got, want := albumIDs(artist.Albums), []string{"album-1", "album-2", "album-3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("album IDs = %#v, want %#v", got, want)
	}
	if artist.Albums[2].Name != "Third" || artist.Albums[2].Artist != "Artist" || artist.Albums[2].ArtworkURL != "third-art" {
		t.Fatalf("third album metadata = %+v", artist.Albums[2])
	}
	if len(paths) != 2 || paths[1] != "/v1/catalog/cn/artists/artist-1/albums?offset=2" {
		t.Fatalf("request paths = %#v", paths)
	}
}

func TestArtistDiscographyFetchesNativeViewsAndPagesWithLimit100(t *testing.T) {
	t.Parallel()
	var viewsParam string
	var nextQuery string
	serve := routes(map[string]string{
		"/v1/catalog/cn/artists/ado": `{
			"data": [{
				"id": "ado",
				"type": "artists",
				"attributes": {"name": "Ado", "genreNames": ["J-Pop"], "url": "https://music.apple.com/cn/artist/ado/ado"},
				"views": {
					"full-albums": {"data": [{"id": "a1", "type": "albums", "attributes": {"name": "Zanmu", "releaseDate": "2024-07-10"}}]},
					"singles": {"data": [{"id": "s1", "type": "albums", "attributes": {"name": "Show - Single", "releaseDate": "2023-09-06", "isSingle": true}}], "next": "/v1/catalog/cn/artists/ado/view/singles?offset=1"},
					"live-albums": {"data": []},
					"compilation-albums": {"data": [{"id": "c1", "type": "albums", "attributes": {"name": "Ado's Best Adobum", "releaseDate": "2025-04-09", "isCompilation": true}}]},
					"appears-on-albums": {"data": [{"id": "g1", "type": "albums", "attributes": {"name": "Guest", "releaseDate": "2025-05-01"}}]}
				}
			}]
		}`,
		"/v1/catalog/cn/artists/ado/view/singles": `{
			"data": [{"id": "s2", "type": "albums", "attributes": {"name": "ninelie EP", "releaseDate": "2025-02-01"}}]
		}`,
	})
	client := newTestClient(t, config.CatalogConfig{Language: "zh-Hans-CN"}, func(req *http.Request) *http.Response {
		switch req.URL.Path {
		case "/v1/catalog/cn/artists/ado":
			viewsParam = req.URL.Query().Get("views")
		case "/v1/catalog/cn/artists/ado/view/singles":
			nextQuery = req.URL.RawQuery
		}
		return serve(req)
	})

	disc, err := client.ArtistDiscography(context.Background(), "cn", "ado")
	if err != nil {
		t.Fatal(err)
	}
	if viewsParam != artistDiscographyViewsParam {
		t.Fatalf("views query = %q, want %q", viewsParam, artistDiscographyViewsParam)
	}
	if nextQuery == "" || !strings.Contains(nextQuery, "limit=100") {
		t.Fatalf("next view query = %q, want limit=100", nextQuery)
	}
	// Empty live-albums is omitted; 4 non-empty shelves remain in canonical order.
	var secIDs []string
	for _, s := range disc.Sections {
		secIDs = append(secIDs, s.ID)
	}
	if want := []string{"albums", "singles", "compilations", "appears_on"}; !reflect.DeepEqual(secIDs, want) {
		t.Fatalf("section IDs = %v, want %v", secIDs, want)
	}
	// Primary shelves ("all") exclude appears_on and sort newest first.
	if got, want := albumIDs(disc.AlbumsFor("all")), []string{"c1", "s2", "a1", "s1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("all IDs = %v, want %v", got, want)
	}
	if got, want := albumIDs(disc.AlbumsFor("singles")), []string{"s1", "s2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("singles IDs = %v, want %v", got, want)
	}
	if got, want := albumIDs(disc.AlbumsFor("appears_on")), []string{"g1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("appears_on IDs = %v, want %v", got, want)
	}
}

func TestCatalogMetadataMapping(t *testing.T) {
	t.Parallel()
	client := newTestClient(t, enUS, routes(map[string]string{
		"/v1/catalog/us/albums/1":       fixture(t, "catalog/album-explicit-adm.json"),
		"/v1/catalog/us/albums/2":       fixture(t, "catalog/album-plain.json"),
		"/v1/catalog/us/songs/7":        `{"data":[{"id":"7","type":"songs","attributes":{"name":"Seven","isAppleDigitalMaster":true,"contentRating":"clean"}}]}`,
		"/v1/catalog/cn/songs/hires":    `{"data":[{"id":"hires","type":"songs","attributes":{"name":"TV","audioTraits":["atmos","hi-res-lossless","lossless","lossy-stereo","spatial"]}}]}`,
		"/v1/catalog/cn/songs/lossless": `{"data":[{"id":"lossless","type":"songs","attributes":{"name":"Give Life Back to Music","audioTraits":["lossless","lossy-stereo"]}}]}`,
		"/v1/catalog/cn/songs/none":     `{"data":[{"id":"none","type":"songs","attributes":{"name":"No traits"}}]}`,
		"/v1/catalog/us/artists/9":      `{"data":[{"id":"9","type":"artists","attributes":{"name":"Nine","url":"https://music.apple.com/us/artist/nine/9","genreNames":["Hip-Hop/Rap"],"artwork":{"url":"artist-art","bgColor":"101010"}}}]}`,
	}))
	ctx := context.Background()

	rated, err := client.Album(ctx, "us", "1")
	if err != nil {
		t.Fatal(err)
	}
	if rated.ContentRating != "explicit" || !rated.AppleDigitalMaster || !reflect.DeepEqual(rated.AudioTraits, []string{"lossy-stereo"}) {
		t.Fatalf("album 1 rating/ADM/traits = %q/%v/%v, want explicit/true/[lossy-stereo]", rated.ContentRating, rated.AppleDigitalMaster, rated.AudioTraits)
	}
	plain, err := client.Album(ctx, "us", "2")
	if err != nil {
		t.Fatal(err)
	}
	if plain.ContentRating != "" || plain.AppleDigitalMaster {
		t.Fatalf("album 2 rating/ADM = %q/%v, want empty/false", plain.ContentRating, plain.AppleDigitalMaster)
	}

	song, err := client.SongMetadata(ctx, "us", "7")
	if err != nil {
		t.Fatal(err)
	}
	if !song.AppleDigitalMaster || song.ContentRating != "clean" {
		t.Fatalf("song ADM/rating = %v/%q, want true/clean", song.AppleDigitalMaster, song.ContentRating)
	}

	for id, want := range map[string]bool{"hires": true, "lossless": false, "none": false} {
		s, err := client.SongMetadata(ctx, "cn", id)
		if err != nil {
			t.Fatal(err)
		}
		if s.HiResLossless != want {
			t.Errorf("song %s HiResLossless = %v, want %v", id, s.HiResLossless, want)
		}
	}

	artist, err := client.Artist(ctx, "us", "9")
	if err != nil {
		t.Fatal(err)
	}
	wantArtist := Artist{
		ID: "9", Name: "Nine", URL: "https://music.apple.com/us/artist/nine/9", GenreNames: []string{"Hip-Hop/Rap"},
		ArtworkURL: "artist-art", ArtworkColors: ArtworkColors{BgColor: "101010"},
	}
	if !reflect.DeepEqual(artist, wantArtist) {
		t.Fatalf("artist = %+v, want %+v", artist, wantArtist)
	}
}

func TestAlbumAndSongMapStructuredArtists(t *testing.T) {
	t.Parallel()
	client := newTestClient(t, enUS, routes(map[string]string{
		"/v1/catalog/us/albums/alb-1": `{"data":[{"id":"alb-1","type":"albums","attributes":{"name":"How Deep Is Your Love","artistName":"Calvin Harris & Disciples","trackCount":1},"relationships":{"artists":{"data":[{"id":"a1","attributes":{"name":"Calvin Harris"}},{"id":"a2","attributes":{"name":"Disciples"}}]},"tracks":{"data":[{"id":"s1","type":"songs","attributes":{"name":"How Deep Is Your Love","artistName":"Calvin Harris & Disciples","trackNumber":1,"discNumber":1},"relationships":{"artists":{"data":[{"id":"a1","attributes":{"name":"Calvin Harris"}},{"id":"a2","attributes":{"name":"Disciples"}}]}}}]}}}]}`,
		"/v1/catalog/us/songs/s1":     `{"data":[{"id":"s1","type":"songs","attributes":{"name":"How Deep Is Your Love","artistName":"Calvin Harris & Disciples","albumName":"How Deep Is Your Love"},"relationships":{"albums":{"data":[{"id":"alb-1","type":"albums","attributes":{"name":"How Deep Is Your Love","artistName":"Calvin Harris & Disciples"}}]},"artists":{"data":[{"id":"a1","attributes":{"name":"Calvin Harris"}},{"id":"a2","attributes":{"name":"Disciples"}}]}}}]}`}))

	album, err := client.Album(context.Background(), "us", "alb-1")
	if err != nil {
		t.Fatal(err)
	}
	wantArtists := []string{"Calvin Harris", "Disciples"}
	if !reflect.DeepEqual(album.Artists, wantArtists) {
		t.Fatalf("album.Artists = %v, want %v", album.Artists, wantArtists)
	}
	if len(album.Tracks) != 1 || !reflect.DeepEqual(album.Tracks[0].Artists, wantArtists) || !reflect.DeepEqual(album.Tracks[0].AlbumArtists, wantArtists) {
		t.Fatalf("album.Tracks[0] = %+v, want Artists and AlbumArtists %v", album.Tracks[0], wantArtists)
	}

	song, err := client.Song(context.Background(), "us", "s1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(song.Artists, wantArtists) || !reflect.DeepEqual(song.AlbumArtists, wantArtists) {
		t.Fatalf("song Artists=%v AlbumArtists=%v, want %v", song.Artists, song.AlbumArtists, wantArtists)
	}
}

func TestCompilationAlbumIgnoresAlbumArtistList(t *testing.T) {
	t.Parallel()
	client := newTestClient(t, enUS, routes(map[string]string{
		"/v1/catalog/us/albums/comp-1": `{"data":[{"id":"comp-1","type":"albums","attributes":{"name":"80's Hits","artistName":"Various Artists","isCompilation":true,"trackCount":1},"relationships":{"artists":{"data":[{"id":"a1","attributes":{"name":"a-ha"}}]},"tracks":{"data":[{"id":"s1","type":"songs","attributes":{"name":"Take On Me","artistName":"a-ha & Morten Harket","trackNumber":1,"discNumber":1},"relationships":{"artists":{"data":[{"id":"a1","attributes":{"name":"a-ha"}},{"id":"a2","attributes":{"name":"Morten Harket"}}]}}}]}}}]}`,
		"/v1/catalog/us/songs/s1":      `{"data":[{"id":"s1","type":"songs","attributes":{"name":"Take On Me","artistName":"a-ha & Morten Harket","albumName":"80's Hits"},"relationships":{"albums":{"data":[{"id":"comp-1","type":"albums","attributes":{"name":"80's Hits","artistName":"Various Artists","isCompilation":true},"relationships":{"artists":{"data":[{"id":"a1","attributes":{"name":"a-ha"}}]}}}]},"artists":{"data":[{"id":"a1","attributes":{"name":"a-ha"}},{"id":"a2","attributes":{"name":"Morten Harket"}}]}}}]}`}))

	album, err := client.Album(context.Background(), "us", "comp-1")
	if err != nil {
		t.Fatal(err)
	}
	if album.Artist != "Various Artists" || len(album.Artists) != 0 {
		t.Fatalf("compilation album = Artist=%q Artists=%v, want Various Artists and empty Artists", album.Artist, album.Artists)
	}
	if len(album.Tracks) != 1 || len(album.Tracks[0].AlbumArtists) != 0 || !reflect.DeepEqual(album.Tracks[0].Artists, []string{"a-ha", "Morten Harket"}) {
		t.Fatalf("compilation track = %+v", album.Tracks[0])
	}

	song, err := client.Song(context.Background(), "us", "s1")
	if err != nil {
		t.Fatal(err)
	}
	if song.AlbumArtist != "Various Artists" || len(song.AlbumArtists) != 0 || !reflect.DeepEqual(song.Artists, []string{"a-ha", "Morten Harket"}) {
		t.Fatalf("compilation song = %+v", song)
	}
}

func TestEmptyCatalogLanguageOmitsQueryParam(t *testing.T) {
	t.Parallel()
	var seen []string
	client := newTestClient(t, config.CatalogConfig{Language: ""}, func(req *http.Request) *http.Response {
		if req.URL.Query().Has("l") {
			t.Errorf("%s %s sent unexpected l=%q query parameter", req.Method, req.URL.Path, req.URL.Query().Get("l"))
		}
		seen = append(seen, req.Method+" "+req.URL.Path)
		switch req.URL.Path {
		case "/v1/catalog/us/songs/s1", "/v1/catalog/us/songs":
			return jsonResponse(http.StatusOK, `{"data":[{"id":"s1","type":"songs","attributes":{"name":"Song"}}]}`)
		case "/v1/catalog/us/albums/a1", "/v1/catalog/us/albums":
			return jsonResponse(http.StatusOK, `{"data":[{"id":"a1","type":"albums","attributes":{"name":"Album","trackCount":1},"relationships":{"tracks":{"data":[{"id":"s1","type":"songs","attributes":{"name":"Song"}}]}}}]}`)
		case "/v1/catalog/us/playlists/pl.u-1":
			return jsonResponse(http.StatusOK, `{"data":[{"id":"pl.u-1","type":"playlists","attributes":{"name":"Mix"},"relationships":{"tracks":{"data":[]}}}]}`)
		case "/v1/catalog/us/stations/ra.1":
			return jsonResponse(http.StatusOK, `{"data":[{"id":"ra.1","type":"stations","attributes":{"name":"Radio","playParams":{"format":"tracks"}}}]}`)
		case "/v1/me/stations/next-tracks/ra.1":
			return jsonResponse(http.StatusOK, `{"data":[]}`)
		case "/v1/catalog/us/artists/ar1":
			return jsonResponse(http.StatusOK, `{"data":[{"id":"ar1","type":"artists","attributes":{"name":"Artist"},"relationships":{"albums":{"data":[]}},"views":{}}]}`)
		case "/v1/catalog/us/artists/ar1/albums", "/v1/catalog/us/artists/ar1/music-videos":
			return jsonResponse(http.StatusOK, `{"data":[]}`)
		case "/v1/catalog/us/search":
			return jsonResponse(http.StatusOK, `{"results":{}}`)
		case "/v1/me/library/albums", "/v1/me/library/playlists/p.1/tracks":
			return jsonResponse(http.StatusOK, `{"data":[]}`)
		default:
			t.Fatalf("unexpected request: %s %s", req.Method, req.URL)
			return nil
		}
	})
	ctx := context.Background()
	if _, err := client.SongMetadata(ctx, "us", "s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.SongsBatch(ctx, "us", []string{"s2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Album(ctx, "us", "a1"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.AlbumsBatch(ctx, "us", []string{"a2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Playlist(ctx, "us", "pl.u-1", "mut-token"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.StationTracks(ctx, "us", "ra.1", "mut-token"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Artist(ctx, "us", "ar1"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ArtistAlbums(ctx, "us", "ar1"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ArtistDiscography(ctx, "us", "ar1"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ArtistAlbumsPage(ctx, "us", "ar1", 10, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Search(ctx, "us", "test", []SearchType{SearchSongs}, 2, 0, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := client.SongsByISRC(ctx, "us", "USUG11901472"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.LibraryItems(ctx, "mut-token", LibraryAlbums, false, 0, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := client.LibraryPlaylistTracks(ctx, "mut-token", "p.1", 0, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := client.MotionArtworkViaWebToken(ctx, "us", "a1"); err != nil {
		t.Fatal(err)
	}
	if len(seen) < 15 {
		t.Fatalf("checked only %d requests: %v", len(seen), seen)
	}
}

func TestSongsBatchCoalescesOverlap(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var calls []string
		client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
			ids := req.URL.Query().Get("ids")
			calls = append(calls, ids)
			if ids == "A,B,C" {
				<-release
			}
			var rows []string
			for _, id := range strings.Split(ids, ",") {
				rows = append(rows, fmt.Sprintf(`{"id":%q,"type":"songs","attributes":{"genreNames":["Jazz"]}}`, id))
			}
			return jsonResponse(http.StatusOK, `{"data":[`+strings.Join(rows, ",")+`]}`)
		})
		fetch := func(ids ...string) {
			songs, err := client.SongsBatch(t.Context(), "us", ids)
			if err != nil || len(songs) != len(ids) || songs["B"].ID != "B" {
				t.Errorf("SongsBatch(%v) = %v, %v", ids, songs, err)
			}
		}
		go fetch("A", "B", "C")
		synctest.Wait()
		go fetch("B", "C", "D")
		synctest.Wait()
		close(release)
		synctest.Wait()
		if !reflect.DeepEqual(calls, []string{"A,B,C", "D"}) {
			t.Fatalf("upstream batches = %v", calls)
		}
		songs, err := client.SongsBatch(t.Context(), "us", []string{"B"})
		if err != nil || len(songs["B"].GenreNames) == 0 {
			t.Fatalf("cached B = %v, %v", songs, err)
		}
		songs["B"].GenreNames[0] = "mutated"
		if song, err := client.SongMetadata(t.Context(), "us", "B"); err != nil || song.GenreNames[0] != "Jazz" {
			t.Fatalf("cached song mutated: %v, %v", song, err)
		}
	})
}

func TestSongsBatchCancellationKeepsSingleLookupAlive(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
			if req.URL.Query().Get("ids") != "A,B,C" {
				t.Errorf("unexpected separate lookup: %s", req.URL)
				return jsonResponse(http.StatusNotFound, "{}")
			}
			<-release
			if err := req.Context().Err(); err != nil {
				t.Errorf("shared request canceled: %v", err)
			}
			return jsonResponse(http.StatusOK, `{"data":[{"id":"B","type":"songs"}]}`)
		})
		ctx, cancel := context.WithCancel(t.Context())
		var batchErr error
		go func() {
			_, batchErr = client.SongsBatch(ctx, "us", []string{"A", "B", "C"})
		}()
		synctest.Wait()
		go func() {
			if song, err := client.SongMetadata(t.Context(), "us", "B"); err != nil || song.ID != "B" {
				t.Errorf("single lookup = %v, %v", song, err)
			}
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		if batchErr != context.Canceled {
			t.Errorf("batch error before release = %v", batchErr)
		}
		close(release)
		synctest.Wait()
	})
}

func TestSongsBatchOmittedAnd404IDsRemainUncached(t *testing.T) {
	t.Parallel()
	var singles []string
	client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
		switch req.URL.Query().Get("ids") {
		case "A,B":
			return jsonResponse(http.StatusOK, `{"data":[{"id":"A","type":"songs"}]}`)
		case "":
			singles = append(singles, req.URL.Path)
		}
		return jsonResponse(http.StatusNotFound, "{}")
	})
	if got, err := client.SongsBatch(t.Context(), "us", []string{"A", "B"}); err != nil || len(got) != 1 || got["A"].ID != "A" {
		t.Fatalf("partially missing batch = %v, %v", got, err)
	}
	if got, err := client.SongsBatch(t.Context(), "us", []string{"C", "D"}); err != nil || len(got) != 0 {
		t.Fatalf("404 batch = %v, %v", got, err)
	}
	for _, id := range []string{"B", "C", "D"} {
		if _, err := client.SongMetadata(t.Context(), "us", id); !IsNotFound(err) {
			t.Fatalf("SongMetadata(%s) error = %v", id, err)
		}
	}
	if !reflect.DeepEqual(singles, []string{"/v1/catalog/us/songs/B", "/v1/catalog/us/songs/C", "/v1/catalog/us/songs/D"}) {
		t.Fatalf("single lookups = %v", singles)
	}
}

func TestAlbumsBatchSharesPartialSuccessWithAlbum(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
			switch req.URL.Query().Get("ids") {
			case "A,B,C,D,E,F,G,H,I,J,K,L":
				<-release
				return jsonResponse(http.StatusOK, `{"data":[{"id":"A","type":"albums","relationships":{"tracks":{"data":[{"id":"s1","type":"songs"}]}}}]}`)
			case "M":
				return jsonResponse(http.StatusBadRequest, `{"errors":[{"title":"private detail"}]}`)
			default:
				t.Errorf("unexpected lookup: %s", req.URL)
				return jsonResponse(http.StatusNotFound, "{}")
			}
		})
		go func() {
			albums, err := client.AlbumsBatch(t.Context(), "us", strings.Split("ABCDEFGHIJKLM", ""))
			if err == nil || strings.Contains(err.Error(), "private detail") || len(albums["A"].Tracks) != 1 {
				t.Errorf("partial batch = %v, %v", albums, err)
				return
			}
			albums["A"].Tracks[0].ID = "mutated"
		}()
		synctest.Wait()
		lookup := func() {
			album, err := client.Album(t.Context(), "us", "A")
			if err != nil || len(album.Tracks) != 1 || album.Tracks[0].ID != "s1" {
				t.Errorf("Album(A) = %v, %v", album, err)
			}
		}
		go lookup()
		synctest.Wait()
		close(release)
		synctest.Wait()
		lookup()
	})
}

func TestSongsBatchJoiningSingle404OmitsMissingSong(t *testing.T) {
	t.Parallel()
	for _, failChunk := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
				if req.URL.Path == "/v1/catalog/us/songs/B" {
					<-release
					return jsonResponse(http.StatusNotFound, "{}")
				}
				if got := req.URL.Query().Get("ids"); got != "A,C" {
					t.Errorf("batch ids = %q, want A,C", got)
				}
				if failChunk {
					return jsonResponse(http.StatusBadRequest, "{}")
				}
				return jsonResponse(http.StatusOK, `{"data":[{"id":"A"},{"id":"C"}]}`)
			})
			go func() {
				if _, err := client.SongMetadata(t.Context(), "us", "B"); !IsNotFound(err) {
					t.Errorf("single error = %v, want 404", err)
				}
			}()
			synctest.Wait()
			go func() {
				got, err := client.SongsBatch(t.Context(), "us", []string{"B", "A", "C"})
				if failChunk {
					if err == nil || IsNotFound(err) {
						t.Errorf("joined 404 masked batch failure: %v", err)
					}
					return
				}
				if err != nil || len(got) != 2 || got["A"].ID != "A" || got["C"].ID != "C" {
					t.Errorf("joined batch = %v, %v", got, err)
				}
			}()
			synctest.Wait()
			close(release)
			synctest.Wait()
		})
	}
}

func TestSongsBatchCachesEarlierChunksOnError(t *testing.T) {
	t.Parallel()
	ids := make([]string, 65)
	for i := range ids {
		ids[i] = fmt.Sprint(i + 1)
	}
	client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
		switch req.URL.Query().Get("ids") {
		case strings.Join(ids[:64], ","):
			return jsonResponse(http.StatusOK, `{"data":[{"id":"1","type":"songs"}]}`)
		case "65":
			return jsonResponse(http.StatusBadRequest, `{"errors":[{"title":"private detail"}]}`)
		default:
			t.Errorf("unexpected lookup: %s", req.URL)
			return jsonResponse(http.StatusNotFound, "{}")
		}
	})
	got, err := client.SongsBatch(t.Context(), "us", ids)
	if err == nil || strings.Contains(err.Error(), "private detail") || len(got) != 1 || got["1"].ID != "1" {
		t.Fatalf("partial songs = %v, %v", got, err)
	}
	if song, err := client.SongMetadata(t.Context(), "us", "1"); err != nil || song.ID != "1" {
		t.Fatalf("cached song = %v, %v", song, err)
	}
}

func TestAlbumJoiningBatchWithSiblingTrackPage404RetriesDirectLookup(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var directCalls atomic.Int32
		client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
			switch {
			case req.URL.Path == "/v1/catalog/us/albums" && req.URL.Query().Get("ids") == "A,B":
				<-release
				return jsonResponse(http.StatusOK, `{"data":[
					{"id":"A","type":"albums","attributes":{"name":"Album A","trackCount":2},"relationships":{"tracks":{"next":"/v1/catalog/us/albums/A/tracks?offset=1","data":[{"id":"s1","type":"songs","attributes":{"name":"Track 1"}}]}} },
					{"id":"B","type":"albums","attributes":{"name":"Album B","trackCount":1},"relationships":{"tracks":{"data":[{"id":"s2","type":"songs","attributes":{"name":"Track B"}}]}} }
				]}`)
			case req.URL.Path == "/v1/catalog/us/albums/A/tracks":
				return jsonResponse(http.StatusNotFound, `{"errors":[{"status":"404"}]}`)
			case req.URL.Path == "/v1/catalog/us/albums/B":
				directCalls.Add(1)
				return jsonResponse(http.StatusOK, `{"data":[{"id":"B","type":"albums","attributes":{"name":"Album B","trackCount":1},"relationships":{"tracks":{"data":[{"id":"s2","type":"songs","attributes":{"name":"Track B"}}]}}}]}`)
			default:
				t.Errorf("unexpected lookup: %s", req.URL)
				return jsonResponse(http.StatusNotFound, "{}")
			}
		})
		go func() {
			if _, err := client.AlbumsBatch(t.Context(), "us", []string{"A", "B"}); !IsNotFound(err) {
				t.Errorf("AlbumsBatch err = %v, want 404", err)
			}
		}()
		synctest.Wait()
		for range 2 {
			go func() {
				album, err := client.Album(t.Context(), "us", "B")
				if err != nil || album.ID != "B" || len(album.Tracks) != 1 || album.Tracks[0].ID != "s2" {
					t.Errorf("joined Album(B) = %+v, %v", album, err)
				}
			}()
		}
		synctest.Wait()
		close(release)
		synctest.Wait()
		if got := directCalls.Load(); got != 1 {
			t.Fatalf("coalesced direct Album(B) calls = %d, want 1", got)
		}
	})
}

func TestBrowsingSharesCatalogHintsWithoutPlaybackRequests(t *testing.T) {
	t.Parallel()
	const song = `{"id":"101","type":"songs","attributes":{"audioTraits":["lossless"],"extendedAssetUrls":{"enhancedHls":"https://aod.itunes.apple.com/catalog/master.m3u8"}}}`
	const collection = `{"data":[{"id":"111","type":"albums","attributes":{"name":"Record","trackCount":1},"relationships":{"tracks":{"data":[` + song + `]}}}]}`
	const search = `{"results":{"songs":{"data":[` + song + `]}}}`
	for _, kind := range []string{"album", "playlist", "search", "song"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			c := newTestClient(t, enUS, func(req *http.Request) *http.Response {
				calls.Add(1)
				return routes(map[string]string{
					"/v1/catalog/jp/albums/111":     collection,
					"/v1/catalog/jp/playlists/pl.1": strings.NewReplacer("albums", "playlists", "111", "pl.1").Replace(collection),
					"/v1/catalog/jp/search":         search,
					"/v1/catalog/jp/songs/101":      `{"data":[` + song + `]}`,
				})(req)
			})
			c.playbackHints = playback.NewHintStore()
			var err error
			switch kind {
			case "album":
				_, err = c.Album(t.Context(), "jp", "111")
			case "playlist":
				_, err = c.Playlist(t.Context(), "jp", "pl.1", "")
			case "search":
				_, err = c.Search(t.Context(), "jp", "artist", []SearchType{SearchSongs}, 2, 0, "")
			case "song":
				_, err = c.SongMetadata(t.Context(), "jp", "101")
			}
			if err != nil {
				t.Fatal(err)
			}
			h, ok := c.playbackHints.Lookup("jp", "101")
			if !ok || !h.MasterKnown || h.MasterURL != "https://aod.itunes.apple.com/catalog/master.m3u8" || !h.TraitsKnown || !reflect.DeepEqual(h.Traits, []string{"lossless"}) {
				t.Errorf("missing catalog facts: %+v", h)
			}
			if _, ok := c.playbackHints.Lookup("us", "101"); ok || calls.Load() != 1 {
				t.Fatalf("cross-region hint=%v requests=%d", ok, calls.Load())
			}
		})
	}
}

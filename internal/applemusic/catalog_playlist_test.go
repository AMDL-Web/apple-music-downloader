package applemusic

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"amdl/internal/config"
)

var zhCN = config.CatalogConfig{Language: "zh-Hans_CN"}

func TestPlaylistFetchesAllTrackPages(t *testing.T) {
	t.Parallel()
	var paths []string
	serve := routes(map[string]string{
		"/v1/catalog/cn/playlists/pl.1":        fixture(t, "catalog/playlist-paged.json"),
		"/v1/catalog/cn/playlists/pl.1/tracks": fixture(t, "catalog/playlist-paged-tracks-offset-1.json"),
	})
	client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
		paths = append(paths, req.URL.RequestURI())
		return serve(req)
	})

	playlist, err := client.Playlist(context.Background(), "cn", "pl.1", "")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := trackIDs(playlist.Tracks), []string{"song-1", "song-2", "video-1", "song-3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("track IDs = %#v, want %#v", got, want)
	}
	if !playlist.Tracks[2].IsMusicVideo() {
		t.Fatalf("playlist track %s IsMusicVideo() = false, want true", playlist.Tracks[2].ID)
	}
	if len(paths) != 2 || paths[1] != "/v1/catalog/cn/playlists/pl.1/tracks?include=artists&offset=1" {
		t.Fatalf("request paths = %#v", paths)
	}
	for _, tr := range playlist.Tracks {
		if tr.ExtendedAssetURLsResolved {
			t.Fatalf("playlist track %s unexpectedly marked ExtendedAssetURLsResolved", tr.ID)
		}
	}
}

func TestPlaylistCoverEnrichment(t *testing.T) {
	t.Parallel()
	type seen struct{ mediaToken, include, includeSongs string }
	privateWithLib := fixture(t, "catalog/playlist-private-with-library.json")
	cases := []struct {
		name        string
		id          string
		token       string
		respond     func(call int, req *http.Request) *http.Response
		wantCalls   int
		wantArt     string
		wantArtists []string
		checkReqs   func(t *testing.T, reqs []seen)
	}{
		{
			name:  "private cover falls back to library artwork",
			id:    "pl.u-1",
			token: "media-token-xyz",
			respond: func(_ int, _ *http.Request) *http.Response {
				return jsonResponse(http.StatusOK, privateWithLib)
			},
			wantCalls: 2,
			wantArt:   "https://blob.example/image?sig=abc",
			checkReqs: func(t *testing.T, reqs []seen) {
				if reqs[0].mediaToken != "" || reqs[0].include != "" {
					t.Fatalf("plain fetch leaked auth: %+v", reqs[0])
				}
				if reqs[1].mediaToken != "media-token-xyz" || reqs[1].include != "library" {
					t.Fatalf("enrichment request = %+v, want token + include=library", reqs[1])
				}
			},
		},
		{
			name:  "library artwork overrides catalog mosaic",
			id:    "pl.u-1",
			token: "media-token-xyz",
			respond: func(_ int, req *http.Request) *http.Response {
				if req.URL.Query().Get("include") == "library" {
					return jsonResponse(http.StatusOK, `{"data":[{"id":"pl.u-1","type":"playlists","relationships":{"library":{"data":[{"id":"p.lib1","type":"library-playlists","attributes":{"artwork":{"url":"https://blob.example/correct-cover?X-Amz-Date=20260722T000000Z&X-Amz-Expires=3600"}}}]}}}]}`)
				}
				return jsonResponse(http.StatusOK, `{"data":[{"id":"pl.u-1","type":"playlists","attributes":{"name":"Shared","artwork":{"url":"catalog-mosaic"}},"relationships":{"tracks":{"data":[]}}}]}`)
			},
			wantCalls: 2,
			wantArt:   "https://blob.example/correct-cover?X-Amz-Date=20260722T000000Z&X-Amz-Expires=3600",
		},
		{
			name:  "public id with token skips enrichment",
			id:    "pl.123",
			token: "media-token-xyz",
			respond: func(_ int, _ *http.Request) *http.Response {
				return jsonResponse(http.StatusOK, `{"data":[{"id":"pl.123","type":"playlists","attributes":{"name":"Editorial","artwork":{"url":""}},"relationships":{"tracks":{"data":[]}}}]}`)
			},
			wantCalls: 1,
			wantArt:   "",
		},
		{
			name:  "library lookup failure is non-fatal",
			id:    "pl.u-1",
			token: "expired-token",
			respond: func(call int, _ *http.Request) *http.Response {
				if call == 2 {
					return jsonResponse(http.StatusForbidden, `{"errors":[{"status":"403"}]}`)
				}
				return jsonResponse(http.StatusOK, `{"data":[{"id":"pl.u-1","type":"playlists","attributes":{"name":"Private","artwork":{"url":"catalog-mosaic"}},"relationships":{"tracks":{"data":[{"id":"song-1","type":"songs","attributes":{"name":"One","artistName":"Artist"}}]}}}]}`)
			},
			wantCalls: 2,
			wantArt:   "catalog-mosaic",
		},
		{
			name:  "without token skips library include and keeps artists include",
			id:    "pl.1",
			token: "",
			respond: func(_ int, _ *http.Request) *http.Response {
				return jsonResponse(http.StatusOK, `{"data":[{"id":"pl.1","type":"playlists","attributes":{"name":"Editorial","artwork":{"url":"catalog-art"}},"relationships":{"tracks":{"data":[{"id":"song-1","type":"songs","attributes":{"name":"Collab","artistName":"Artist A & Artist B"},"relationships":{"artists":{"data":[{"id":"a1","attributes":{"name":"Artist A"}},{"id":"a2","attributes":{"name":"Artist B"}}]}}}]} }}]}`)
			},
			wantCalls:   1,
			wantArt:     "catalog-art",
			wantArtists: []string{"Artist A", "Artist B"},
			checkReqs: func(t *testing.T, reqs []seen) {
				if reqs[0].mediaToken != "" || reqs[0].include != "" || reqs[0].includeSongs != "artists" {
					t.Fatalf("tokenless request = %+v, want no auth/include and include[songs]=artists", reqs[0])
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var reqs []seen
			client := newTestClient(t, zhCN, func(req *http.Request) *http.Response {
				reqs = append(reqs, seen{
					req.Header.Get("Media-User-Token"),
					req.URL.Query().Get("include"),
					req.URL.Query().Get("include[songs]"),
				})
				return tc.respond(len(reqs), req)
			})
			playlist, err := client.Playlist(context.Background(), "cn", tc.id, tc.token)
			if err != nil {
				t.Fatal(err)
			}
			if len(reqs) != tc.wantCalls {
				t.Fatalf("calls = %d, want %d", len(reqs), tc.wantCalls)
			}
			if playlist.ArtworkURL != tc.wantArt {
				t.Fatalf("ArtworkURL = %q, want %q", playlist.ArtworkURL, tc.wantArt)
			}
			if tc.wantArtists != nil && (len(playlist.Tracks) != 1 || !reflect.DeepEqual(playlist.Tracks[0].Artists, tc.wantArtists)) {
				t.Fatalf("playlist tracks = %+v", playlist.Tracks)
			}
			if tc.checkReqs != nil {
				tc.checkReqs(t, reqs)
			}
		})
	}
}

func TestPlaylistSummarySkipsTrackPages(t *testing.T) {
	t.Parallel()
	var paths []string
	serve := routes(map[string]string{
		"/v1/catalog/cn/playlists/pl.1": fixture(t, "catalog/playlist-paged.json"),
	})
	client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
		paths = append(paths, req.URL.RequestURI())
		return serve(req)
	})

	pl, err := client.PlaylistSummary(context.Background(), "cn", "pl.1", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || paths[0] != "/v1/catalog/cn/playlists/pl.1?l=en-US" {
		t.Fatalf("request paths = %#v, want single summary request without track pagination", paths)
	}
	if pl.Name == "" {
		t.Fatalf("expected non-empty playlist name, got %+v", pl)
	}
	if len(pl.Tracks) != 0 {
		t.Fatalf("expected PlaylistSummary to omit tracks, got %d", len(pl.Tracks))
	}
}

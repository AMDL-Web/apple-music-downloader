package applemusic

import (
	"context"
	"net/http"
	"testing"

	"amdl/internal/config"
)

func TestCatalogClientReplayLanguageAndIndex(t *testing.T) {
	t.Parallel()
	var seenPaths []string
	var seenMUT string
	c := newTestClient(t, config.CatalogConfig{Language: "en-US"}, func(req *http.Request) *http.Response {
		seenPaths = append(seenPaths, req.URL.RequestURI())
		if tok := req.Header.Get("Media-User-Token"); tok != "" {
			seenMUT = tok
		}
		switch req.URL.Path {
		case "/v1/storefronts/cn":
			return jsonResponse(http.StatusOK, `{"data":[{"id":"cn","type":"storefronts","attributes":{"name":"China mainland","defaultLanguageTag":"zh-Hans-CN","supportedLanguageTags":["zh-Hans-CN","en-GB"]}}]}`)
		case "/v1/me/music-summaries/search":
			return jsonResponse(http.StatusOK, `{"data":[{"id":"year-2026","type":"music-summaries","meta":{"default":true}}],"resources":{"music-summaries":{"year-2026":{"id":"year-2026","type":"music-summaries","attributes":{"period":"year","year":2026,"name":"Replay 2026"}}}},"meta":{"latestYear":2026,"isEndOfYear":false}}`)
		default:
			return jsonResponse(http.StatusNotFound, `{}`)
		}
	})

	if got := c.Language(); got != "en-US" {
		t.Fatalf("Language() = %q, want en-US", got)
	}
	if got := ReplayColorScheme("year-2026"); got != "1" {
		t.Fatalf("ReplayColorScheme(year-2026) = %q, want 1", got)
	}
	if got := ReplayColorScheme("all-time"); got != "-1" {
		t.Fatalf("ReplayColorScheme(all-time) = %q, want -1", got)
	}

	info, err := c.Storefront(context.Background(), "cn")
	if err != nil {
		t.Fatalf("Storefront(cn): %v", err)
	}
	if info.DefaultLanguageTag != "zh-Hans-CN" {
		t.Fatalf("Storefront(cn) default lang = %q, want zh-Hans-CN", info.DefaultLanguageTag)
	}

	idx, err := c.ReplayIndex(context.Background(), "test-mut-token-1234567890", ReplayOptions{Storefront: "cn", Language: "en-GB"})
	if err != nil {
		t.Fatalf("ReplayIndex: %v", err)
	}
	if seenMUT != "test-mut-token-1234567890" {
		t.Fatalf("Media-User-Token = %q", seenMUT)
	}
	if len(idx.Years) != 1 || idx.Years[0] != 2026 || idx.DefaultPeriodID != "year-2026" {
		t.Fatalf("ReplayIndex = %+v", idx)
	}
}

func TestReplayPlaylistCatalogLookupWithoutMUT(t *testing.T) {
	t.Parallel()
	var sawMUT string
	c := newTestClient(t, config.CatalogConfig{}, func(req *http.Request) *http.Response {
		sawMUT = req.Header.Get("Media-User-Token")
		if req.URL.Path == "/v1/catalog/cn/playlists/pl.rp-a700f16AklzR" {
			return jsonResponse(http.StatusOK, `{"data":[{"id":"pl.rp-a700f16AklzR","type":"playlists","attributes":{"name":"Replay 2026","curatorName":"Apple Music","artwork":{"url":"https://is1.mzstatic.com/replay/{w}x{h}cc.jpg"}},"relationships":{"tracks":{"data":[{"id":"12345","type":"songs","attributes":{"name":"Song 1","artistName":"Artist 1"}}]}}}]}`)
		}
		return jsonResponse(http.StatusNotFound, `{}`)
	})

	pl, err := c.Playlist(context.Background(), "cn", "pl.rp-a700f16AklzR", "")
	if err != nil {
		t.Fatalf("Playlist(pl.rp-*): %v", err)
	}
	if sawMUT != "" {
		t.Fatalf("unexpected Media-User-Token %q on public pl.rp-* fetch", sawMUT)
	}
	if pl.ID != "pl.rp-a700f16AklzR" || pl.Name != "Replay 2026" || len(pl.Tracks) != 1 {
		t.Fatalf("playlist = %+v", pl)
	}
}

package applemusic

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"amdl/internal/config"
)

func TestParseISRC(t *testing.T) {
	t.Parallel()
	valid := []struct {
		raw       string
		sf        string
		isrc      string
		canonical string
	}{
		{"isrc:USUG11901472", "", "USUG11901472", "isrc:USUG11901472"},
		{"  ISRC:us-ug1-19-01472  ", "", "USUG11901472", "isrc:USUG11901472"},
		{"isrc:JP:JPP302300157", "jp", "JPP302300157", "isrc:jp:JPP302300157"},
		{"isrc:cn:tw-k97-03-00503", "cn", "TWK970300503", "isrc:cn:TWK970300503"},
	}
	for _, tc := range valid {
		got, ok, err := ParseISRC(tc.raw)
		if err != nil || !ok {
			t.Fatalf("ParseISRC(%q) = (%+v, %v, %v), want ok with nil error", tc.raw, got, ok, err)
		}
		if got.Storefront != tc.sf || got.ISRC != tc.isrc || got.Canonical() != tc.canonical {
			t.Errorf("ParseISRC(%q) = %+v (canonical %q), want sf=%q isrc=%q canonical=%q",
				tc.raw, got, got.Canonical(), tc.sf, tc.isrc, tc.canonical)
		}
	}

	for _, nonISRC := range []string{"", "Taylor Swift", "https://music.apple.com/us/song/x/1", "USUG11901472"} {
		if _, ok, err := ParseISRC(nonISRC); ok || err != nil {
			t.Errorf("ParseISRC(%q) = (ok=%v, err=%v), want (false, nil)", nonISRC, ok, err)
		}
	}

	for _, bad := range []string{
		"isrc:",
		"isrc:   ",
		"isrc:short",
		"isrc:123456789012",
		"isrc:USUG1190147X",
		"isrc:usa:USUG11901472",
		"isrc:us:jp:USUG11901472",
	} {
		if _, ok, err := ParseISRC(bad); !ok || err == nil {
			t.Errorf("ParseISRC(%q) = (ok=%v, err=%v), want (true, error)", bad, ok, err)
		}
	}
}

func TestSongsByISRCOrdersNonCompilationsFirstAndCaches(t *testing.T) {
	t.Parallel()
	fixture, err := os.ReadFile(filepath.Join("testdata", "isrc-usum71703861-us.json"))
	if err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	client := newTestClient(t, config.CatalogConfig{Language: "en-US"}, func(req *http.Request) *http.Response {
		hits.Add(1)
		if req.URL.Path != "/v1/catalog/us/songs" {
			t.Errorf("path = %q, want /v1/catalog/us/songs", req.URL.Path)
		}
		q := req.URL.Query()
		if q.Get("filter[isrc]") != "USUM71703861" || q.Get("include") != "albums,artists" || q.Get("extend") != "extendedAssetUrls" || q.Get("l") != "en-US" {
			t.Errorf("query = %q", req.URL.RawQuery)
		}
		return jsonResponse(http.StatusOK, string(fixture))
	})

	songs, err := client.SongsByISRC(context.Background(), "us", "us-um7-17-03861")
	if err != nil {
		t.Fatalf("SongsByISRC: %v", err)
	}
	if len(songs) != 3 {
		t.Fatalf("len(songs) = %d, want 3", len(songs))
	}
	// The non-compilation artist release moves ahead of the two compilations,
	// while the compilations retain Apple's relative order.
	if songs[0].ID != "1445304939" || songs[0].AlbumID != "1445304934" {
		t.Fatalf("songs[0] = %+v, want non-compilation 1445304939 (album 1445304934)", songs[0])
	}
	if songs[1].ID != "6793206654" || songs[2].ID != "6799139636" {
		t.Fatalf("compilation order = [%s, %s], want [6793206654, 6799139636]", songs[1].ID, songs[2].ID)
	}

	// Second call hits cache, and SongMetadata for a returned song also hits the populated song cache.
	if _, err := client.SongsByISRC(context.Background(), "us", "USUM71703861"); err != nil {
		t.Fatalf("cached SongsByISRC: %v", err)
	}
	if s, err := client.SongMetadata(context.Background(), "us", "1445304939"); err != nil || s.Name != "Cut To The Feeling" {
		t.Fatalf("cached SongMetadata = %+v, %v", s, err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("upstream requests = %d, want 1", got)
	}
}

func TestSongsByISRCEmptyResultAndNotFoundHelper(t *testing.T) {
	t.Parallel()
	client := newTestClient(t, config.CatalogConfig{Language: "en-US"}, func(req *http.Request) *http.Response {
		if req.Header.Get("Media-User-Token") != "" {
			t.Errorf("unexpected Media-User-Token header on filter[isrc] request")
		}
		return jsonResponse(http.StatusOK, `{"data":[]}`)
	})

	songs, err := client.SongsByISRC(context.Background(), "us", "XX0000000000")
	if err != nil {
		t.Fatalf("SongsByISRC empty failed: %v", err)
	}
	if len(songs) != 0 {
		t.Fatalf("songs = %+v, want empty", songs)
	}
	if !IsNotFound(ErrISRCNotFound("us", "XX0000000000")) {
		t.Fatal("ErrISRCNotFound must satisfy IsNotFound")
	}
}

func TestSongsByISRCBatchSharesCacheAndCachesNegativeMisses(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	client := newTestClient(t, config.CatalogConfig{Language: "en-US"}, func(req *http.Request) *http.Response {
		hits.Add(1)
		if req.URL.Path != "/v1/catalog/us/songs" {
			t.Errorf("path = %q", req.URL.Path)
		}
		return jsonResponse(http.StatusOK, `{
			"data": [
				{
					"id": "9001",
					"type": "songs",
					"attributes": {
						"name": "Matched Track",
						"isrc": "JPU902400001",
						"durationInMillis": 200000,
						"extendedAssetUrls": {"enhancedHls": "https://cdn.example/9001.m3u8"}
					}
				}
			],
			"meta": {
				"filters": {
					"isrc": {
						"JPU902400001": [{"id": "9001", "type": "songs"}],
						"JPU902400002": []
					}
				}
			}
		}`)
	})

	got, err := client.SongsByISRCBatch(context.Background(), "us", []string{"jp-u90-24-00001", "JPU902400002", "JPU902400001"})
	if err != nil {
		t.Fatalf("SongsByISRCBatch: %v", err)
	}
	if len(got["JPU902400001"]) != 1 || got["JPU902400001"][0].ID != "9001" {
		t.Fatalf("matched ISRC = %+v", got["JPU902400001"])
	}
	if miss, ok := got["JPU902400002"]; !ok || len(miss) != 0 {
		t.Fatalf("missed ISRC = (%+v, %v), want present empty slice", miss, ok)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", hits.Load())
	}

	// Subsequent single-ISRC, batch-ISRC (including negative miss), and SongMetadata calls must all hit cache.
	if _, err := client.SongsByISRCBatch(context.Background(), "us", []string{"JPU902400001", "JPU902400002"}); err != nil {
		t.Fatalf("cached SongsByISRCBatch: %v", err)
	}
	if miss, err := client.SongsByISRC(context.Background(), "us", "JPU902400002"); err != nil || len(miss) != 0 {
		t.Fatalf("cached negative SongsByISRC = (%+v, %v)", miss, err)
	}
	if song, err := client.SongMetadata(context.Background(), "us", "9001"); err != nil || song.Name != "Matched Track" {
		t.Fatalf("warmed SongMetadata = (%+v, %v)", song, err)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits after cached calls = %d, want 1", hits.Load())
	}
}

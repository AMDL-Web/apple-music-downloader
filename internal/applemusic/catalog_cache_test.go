package applemusic

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSongsBatchChunksAt64AndPopulatesCache(t *testing.T) {
	t.Parallel()
	var requests []int
	var mu sync.Mutex
	client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
		if req.URL.Path != "/v1/catalog/us/songs" {
			return jsonResponse(http.StatusNotFound, "unexpected "+req.URL.Path)
		}
		ids := strings.Split(req.URL.Query().Get("ids"), ",")
		mu.Lock()
		requests = append(requests, len(ids))
		mu.Unlock()
		var data []map[string]any
		for _, id := range ids {
			data = append(data, map[string]any{
				"id":   id,
				"type": "songs",
				"attributes": map[string]any{
					"name":                "Song " + id,
					"hasLyrics":           true,
					"hasTimeSyncedLyrics": false,
					"extendedAssetUrls":   map[string]any{"enhancedHls": "https://example.test/" + id + ".m3u8"},
				},
			})
		}
		raw, _ := json.Marshal(map[string]any{"data": data})
		return jsonResponse(http.StatusOK, string(raw))
	})

	ids := make([]string, 0, 130)
	for i := range 130 {
		ids = append(ids, fmt.Sprintf("s-%03d", i))
	}
	// Duplicate IDs must be deduplicated before chunking.
	ids = append(ids, "s-000", "s-001", "")

	got, err := client.SongsBatch(context.Background(), "us", ids)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 130 {
		t.Fatalf("len(got) = %d, want 130", len(got))
	}
	if !got["s-000"].PlainLyricsOnly || got["s-000"].EnhancedHLS != "https://example.test/s-000.m3u8" || !got["s-000"].ExtendedAssetURLsResolved {
		t.Fatalf("song s-000 = %+v, want PlainLyricsOnly, EnhancedHLS and ExtendedAssetURLsResolved", got["s-000"])
	}
	if want := []int{64, 64, 2}; !slices.Equal(requests, want) {
		t.Fatalf("chunk sizes = %v, want %v", requests, want)
	}

	// Follow-up SongMetadata and SongsBatch calls must hit the process cache.
	s, err := client.SongMetadata(context.Background(), "us", "s-042")
	if err != nil || s.Name != "Song s-042" {
		t.Fatalf("cached SongMetadata = (%+v, %v)", s, err)
	}
	if _, err := client.SongsBatch(context.Background(), "us", []string{"s-000", "s-129"}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	totalReqs := len(requests)
	mu.Unlock()
	if totalReqs != 3 {
		t.Fatalf("total upstream requests = %d, want 3 (cached reads should not refetch)", totalReqs)
	}
}

func TestAlbumsBatchChunksAt12AndPagesTracks(t *testing.T) {
	t.Parallel()
	var batchSizes []int
	var pagedTracks int
	var mu sync.Mutex
	client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
		switch req.URL.Path {
		case "/v1/catalog/us/albums":
			if got := req.URL.Query().Get("extend[songs]"); got != "extendedAssetUrls" {
				return jsonResponse(http.StatusBadRequest, "missing extend[songs]=extendedAssetUrls, got "+got)
			}
			ids := strings.Split(req.URL.Query().Get("ids"), ",")
			mu.Lock()
			batchSizes = append(batchSizes, len(ids))
			mu.Unlock()
			var data []map[string]any
			for _, id := range ids {
				tracksRel := map[string]any{
					"data": []map[string]any{
						{"id": id + "-t1", "type": "songs", "attributes": map[string]any{
							"name": "T1", "trackNumber": 1, "discNumber": 1,
							"extendedAssetUrls": map[string]any{"enhancedHls": "https://example.test/" + id + "-t1.m3u8"},
						}},
					},
				}
				if id == "a-00" {
					tracksRel["next"] = "/v1/catalog/us/albums/a-00/tracks?offset=1"
				}
				data = append(data, map[string]any{
					"id":            id,
					"type":          "albums",
					"attributes":    map[string]any{"name": "Album " + id, "artistName": "Artist", "trackCount": 2},
					"relationships": map[string]any{"tracks": tracksRel},
				})
			}
			raw, _ := json.Marshal(map[string]any{"data": data})
			return jsonResponse(http.StatusOK, string(raw))
		case "/v1/catalog/us/albums/a-00/tracks":
			if got := req.URL.Query().Get("extend"); got != "extendedAssetUrls" {
				return jsonResponse(http.StatusBadRequest, "missing extend=extendedAssetUrls on paged tracks, got "+got)
			}
			mu.Lock()
			pagedTracks++
			mu.Unlock()
			return jsonResponse(http.StatusOK, `{"data":[{"id":"a-00-t2","type":"songs","attributes":{"name":"T2","trackNumber":2,"discNumber":1,"extendedAssetUrls":{"enhancedHls":"https://example.test/a-00-t2.m3u8"}}}]}`)
		default:
			return jsonResponse(http.StatusNotFound, "unexpected "+req.URL.Path)
		}
	})

	ids := make([]string, 15)
	for i := range ids {
		ids[i] = fmt.Sprintf("a-%02d", i)
	}
	got, err := client.AlbumsBatch(context.Background(), "us", ids)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 15 {
		t.Fatalf("len(got) = %d, want 15", len(got))
	}
	if len(got["a-00"].Tracks) != 2 || got["a-00"].Tracks[1].ID != "a-00-t2" {
		t.Fatalf("a-00 tracks = %+v, want 2 paged tracks", got["a-00"].Tracks)
	}
	if got["a-00"].Tracks[0].EnhancedHLS != "https://example.test/a-00-t1.m3u8" || !got["a-00"].Tracks[0].ExtendedAssetURLsResolved ||
		got["a-00"].Tracks[1].EnhancedHLS != "https://example.test/a-00-t2.m3u8" || !got["a-00"].Tracks[1].ExtendedAssetURLsResolved {
		t.Fatalf("a-00 tracks missing extended asset URLs: %+v", got["a-00"].Tracks)
	}
	if want := []int{12, 3}; !slices.Equal(batchSizes, want) {
		t.Fatalf("album batch sizes = %v, want %v", batchSizes, want)
	}
	if pagedTracks != 1 {
		t.Fatalf("paged tracks calls = %d, want 1", pagedTracks)
	}
	// Cached Album() call makes zero new requests.
	alb, err := client.Album(context.Background(), "us", "a-00")
	if err != nil || len(alb.Tracks) != 2 {
		t.Fatalf("cached Album = (%+v, %v)", alb, err)
	}
	mu.Lock()
	if len(batchSizes) != 2 || pagedTracks != 1 {
		t.Fatalf("expected cache hit, saw batchSizes=%v pagedTracks=%d", batchSizes, pagedTracks)
	}
	mu.Unlock()
}

func TestCatalogCacheSingleflightWaiterIsolationAndEviction(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	cache := newCatalogCacheWithLimit(1500)
	cache.now = func() time.Time { return now }

	started := make(chan struct{})
	release := make(chan struct{})
	var fetches atomic.Int32

	key := catalogCacheKey{kind: "song", storefront: "us", language: "en-US", id: "s1"}
	ctxA, cancelA := context.WithCancel(context.Background())
	errA := make(chan error, 1)
	go func() {
		_, err := cache.do(ctxA, key, time.Minute, func(any) int64 { return 600 }, func(fetchCtx context.Context) (any, error) {
			fetches.Add(1)
			close(started)
			select {
			case <-release:
				return Song{ID: "s1", Name: "Shared"}, nil
			case <-fetchCtx.Done():
				return nil, fetchCtx.Err()
			}
		})
		errA <- err
	}()
	<-started

	resB := make(chan Song, 1)
	errB := make(chan error, 1)
	go func() {
		val, err := cache.do(context.Background(), key, time.Minute, func(any) int64 { return 600 }, func(context.Context) (any, error) {
			fetches.Add(1)
			return Song{}, nil
		})
		if err == nil {
			resB <- val.(Song)
		}
		errB <- err
	}()
	// Give waiter B time to attach before canceling waiter A.
	for {
		cache.mu.Lock()
		w := cache.entries[key].waiters
		cache.mu.Unlock()
		if w == 2 {
			break
		}
		time.Sleep(time.Millisecond)
	}

	cancelA()
	if err := <-errA; err != context.Canceled {
		t.Fatalf("waiter A err = %v, want context.Canceled", err)
	}
	close(release)
	if err := <-errB; err != nil {
		t.Fatalf("waiter B err = %v, want nil despite waiter A cancel", err)
	}
	if s := <-resB; s.Name != "Shared" {
		t.Fatalf("waiter B song = %+v, want Shared", s)
	}
	if fetches.Load() != 1 {
		t.Fatalf("fetches = %d, want 1", fetches.Load())
	}

	// Byte-cap eviction: 1500 byte cap holds two 600-byte entries, third evicts oldest.
	k2 := catalogCacheKey{kind: "song", storefront: "us", language: "en-US", id: "s2"}
	k3 := catalogCacheKey{kind: "song", storefront: "us", language: "en-US", id: "s3"}
	cache.put(k2, Song{ID: "s2"}, 600, time.Minute)
	cache.put(k3, Song{ID: "s3"}, 600, time.Minute)
	if _, ok := cache.get(key); ok {
		t.Fatal("expected oldest entry s1 to be evicted under 1500-byte budget")
	}
	if _, ok := cache.get(k2); !ok {
		t.Fatal("expected s2 to remain cached")
	}
	if _, ok := cache.get(k3); !ok {
		t.Fatal("expected s3 to remain cached")
	}

	// TTL expiration removes stale entries.
	now = now.Add(2 * time.Minute)
	if _, ok := cache.get(k2); ok {
		t.Fatal("expected expired entry s2 to miss")
	}
}

func TestAccountStorefrontCoalescesConcurrentMisses(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	client := newTestClient(t, libraryConfig, func(req *http.Request) *http.Response {
		if req.URL.Path != "/v1/me/storefront" {
			return jsonResponse(http.StatusNotFound, `{}`)
		}
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		return jsonResponse(http.StatusOK, `{"data":[{"id":"jp"}]}`)
	})

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Go(func() {
			sf, err := client.AccountStorefront(context.Background(), testUserToken)
			if err != nil {
				errs <- err
				return
			}
			if sf != "jp" {
				errs <- fmt.Errorf("storefront = %q, want jp", sf)
			}
		})
	}
	<-started
	time.Sleep(10 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("/v1/me/storefront calls = %d, want 1", got)
	}
}

func TestSongLyricsWithHintSkipsSyllableForPlainOnly(t *testing.T) {
	t.Parallel()
	var paths []string
	client, _, _ := playbackClient(t, func(req *http.Request) *http.Response {
		paths = append(paths, req.URL.Path)
		return jsonResponse(http.StatusOK, `{"data":[{"attributes":{"text":"plain line"}}]}`)
	})

	got, err := client.SongLyricsWithHint(context.Background(), testUserToken, "us", "123", "en", true)
	if err != nil || got != "plain line" {
		t.Fatalf("SongLyricsWithHint(plainOnly=true) = (%q, %v)", got, err)
	}
	if want := []string{"/v1/catalog/us/songs/123/lyrics"}; !slices.Equal(paths, want) {
		t.Fatalf("paths = %v, want %v (must skip /syllable-lyrics)", paths, want)
	}
}

func TestLibraryAlbumsCatalogURLsBatchesAndHandlesMissing(t *testing.T) {
	t.Parallel()
	var queries []string
	client := newTestClient(t, libraryConfig, func(req *http.Request) *http.Response {
		if req.URL.Path != "/v1/me/library/albums" {
			return jsonResponse(http.StatusNotFound, `{}`)
		}
		queries = append(queries, req.URL.Query().Get("ids"))
		if strings.Contains(req.URL.Query().Get("ids"), "l.failchunk") {
			return jsonResponse(http.StatusInternalServerError, `{}`)
		}
		return jsonResponse(http.StatusOK, `{"data":[
			{"id":"l.1","relationships":{"catalog":{"data":[{"id":"100","attributes":{"url":"https://music.apple.com/us/album/a/100"}}]}}},
			{"id":"l.upload","relationships":{"catalog":{"data":[]}}}
		]}`)
	})

	got, err := client.LibraryAlbumsCatalogURLs(context.Background(), testUserToken, []string{"l.1", "l.upload", "l.1"})
	if err != nil {
		t.Fatal(err)
	}
	if got["l.1"] != "https://music.apple.com/us/album/a/100" {
		t.Fatalf("l.1 url = %q", got["l.1"])
	}
	if u, ok := got["l.upload"]; !ok || u != "" {
		t.Fatalf("l.upload = (%q, %v), want present with empty url", u, ok)
	}
	if len(queries) != 1 || queries[0] != "l.1,l.upload" {
		t.Fatalf("queries = %v, want single deduplicated batch", queries)
	}

	// A failing non-auth chunk leaves those IDs absent so callers fall back per album.
	got2, err := client.LibraryAlbumsCatalogURLs(context.Background(), testUserToken, []string{"l.failchunk"})
	if err != nil {
		t.Fatalf("non-auth chunk failure should not error, got %v", err)
	}
	if _, ok := got2["l.failchunk"]; ok {
		t.Fatalf("failed chunk id should be absent for single fallback: %v", got2)
	}
}

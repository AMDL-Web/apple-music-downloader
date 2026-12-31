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
	"testing/synctest"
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

// Note: byte-cap eviction, TTL expiry, and waiter-isolated singleflight are
// covered in github.com/SyngUp/amcore-hiro-go/ampapi. This test verifies
// CatalogClient wires SongMetadata through the shared cache so concurrent
// identical misses coalesce into a single upstream request.
func TestCatalogClientCoalescesConcurrentSongMetadata(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testCatalogClientCoalescesConcurrentSongMetadata)
}

func testCatalogClientCoalescesConcurrentSongMetadata(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var fetches atomic.Int32
	client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
		if fetches.Add(1) == 1 {
			close(started)
			<-release
		}
		return jsonResponse(http.StatusOK, `{"data":[{"id":"s1","type":"songs","attributes":{"name":"Shared"}}]}`)
	})

	ctxA, cancelA := context.WithCancel(context.Background())
	errA := make(chan error, 1)
	go func() {
		_, err := client.SongMetadata(ctxA, "us", "s1")
		errA <- err
	}()
	<-started

	resB := make(chan Song, 1)
	errB := make(chan error, 1)
	go func() {
		s, err := client.SongMetadata(context.Background(), "us", "s1")
		if err == nil {
			resB <- s
		}
		errB <- err
	}()
	synctest.Wait()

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
}

func TestAccountStorefrontCoalescesConcurrentMisses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testAccountStorefrontCoalescesConcurrentMisses)
}

func testAccountStorefrontCoalescesConcurrentMisses(t *testing.T) {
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
	synctest.Wait()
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

func TestAlbumsBatchReadyPublishesPagedAndCachedAlbumsBeforeFailure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		page, tail := make(chan struct{}), make(chan struct{})
		var requests []string
		client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
			if req.URL.Path == "/v1/catalog/us/albums/A/tracks" {
				<-page
				return jsonResponse(http.StatusOK, `{"data":[{"id":"s2","type":"songs"}]}`)
			}
			ids := req.URL.Query().Get("ids")
			requests = append(requests, ids)
			switch ids {
			case "A,B,C,D,E,F,G,H,I,J,K,L":
				return jsonResponse(http.StatusOK, `{"data":[{"id":"A","type":"albums","relationships":{"tracks":{"data":[{"id":"s1","type":"songs"}],"next":"/v1/catalog/us/albums/A/tracks?offset=1"}}}]}`)
			case "M":
				<-tail
				return jsonResponse(http.StatusUnprocessableEntity, `{"errors":[{"title":"private detail"}]}`)
			default:
				t.Errorf("unexpected lookup %s", req.URL)
				return jsonResponse(http.StatusNotFound, "{}")
			}
		})
		client.cache.Put(client.catalogKey("album", "us", "Z"), Collection{ID: "Z"}, 1, albumCacheTTL)
		var ready []string
		done := make(chan error, 1)
		go func() {
			done <- client.AlbumsBatchReady(t.Context(), "us", strings.Split("AZBCDEFGHIJKLMZA", ""), func(id string, col Collection) {
				ready = append(ready, id)
				if id == "A" {
					if len(col.Tracks) != 2 || col.Tracks[1].ID != "s2" {
						t.Errorf("incomplete album: %v", col.Tracks)
						return
					}
					col.Tracks[1].ID = "mutated"
				}
			})
		}()
		synctest.Wait()
		if !slices.Equal(ready, []string{"Z"}) {
			t.Errorf("during paging: %v", ready)
		}
		close(page)
		synctest.Wait()
		if !slices.Equal(ready, []string{"Z", "A"}) {
			t.Errorf("before tail: %v", ready)
		}
		if got, ok := client.CachedAlbum("us", "A"); !ok || len(got.Tracks) != 2 || got.Tracks[1].ID != "s2" {
			t.Errorf("early cached album = %v, %v", got, ok)
		}
		close(tail)
		if err := <-done; err == nil || strings.Contains(err.Error(), "private detail") {
			t.Errorf("expected sanitized partial failure, got %v", err)
		}
		if !slices.Equal(requests, []string{"A,B,C,D,E,F,G,H,I,J,K,L", "M"}) || !slices.Equal(ready, []string{"Z", "A"}) {
			t.Errorf("requests %v, deliveries %v", requests, ready)
		}
	})
}

func TestCatalogBatchKeepsOnlyJoinedTailAfterCancel(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"albums", "songs", "music-videos"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				size := 64
				if kind == "albums" {
					size = 12
				}
				ids := make([]string, 2*size+1)
				for i := range ids {
					ids[i] = fmt.Sprint(i + 1)
				}
				last := ids[len(ids)-1]
				first := strings.Join(ids[:size], ",")
				release := make(chan struct{})
				var requests []string
				c := newTestClient(t, enUS, func(req *http.Request) *http.Response {
					group := req.URL.Query().Get("ids")
					requests = append(requests, group)
					switch group {
					case first:
						<-release
						return jsonResponse(http.StatusOK, `{"data":[]}`)
					case last:
						return jsonResponse(http.StatusOK, fmt.Sprintf(`{"data":[{"id":%q,"type":%q}]}`, last, kind))
					default:
						return jsonResponse(http.StatusUnprocessableEntity, "{}")
					}
				})
				read := func(ctx context.Context, keys []string) (string, error) {
					switch kind {
					case "albums":
						got, err := c.AlbumsBatch(ctx, "us", keys)
						return got[last].ID, err
					case "songs":
						got, err := c.SongsBatch(ctx, "us", keys)
						return got[last].ID, err
					default:
						got, err := c.MusicVideosBatch(ctx, "us", keys)
						return got[last].ID, err
					}
				}
				owner, cancel := context.WithCancel(t.Context())
				defer cancel()
				go func() {
					if _, err := read(owner, ids); err != context.Canceled {
						t.Errorf("owner: %v", err)
					}
				}()
				synctest.Wait()
				go func() {
					if got, err := read(t.Context(), []string{last}); err != nil || got != last {
						t.Errorf("shared tail %q, %v", got, err)
					}
				}()
				synctest.Wait()
				cancel()
				synctest.Wait()
				close(release)
				synctest.Wait()
				if !slices.Equal(requests, []string{first, last}) {
					t.Errorf("unexpected requests: %v", requests)
				}
			})
		})
	}
}

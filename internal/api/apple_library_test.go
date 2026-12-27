package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/applelibrary"
	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/usertoken"
	"amdl/internal/wrapper"
)

// defaultLibrary drives the default account's engine of a Set.
type defaultLibrary struct{ set *applelibrary.Set }

func (d defaultLibrary) SyncNow(ctx context.Context, mode string) (applelibrary.Run, error) {
	return d.set.SyncNow(ctx, "", mode)
}

func (d defaultLibrary) Running() string { return d.set.Running(context.Background(), "") }

// firstAccount is the first account entry of an Apple library status body.
func firstAccount(t *testing.T, got map[string]any) map[string]any {
	t.Helper()
	accounts, _ := got["accounts"].([]any)
	if len(accounts) == 0 {
		t.Fatalf("status has no accounts: %v", got)
	}
	return accounts[0].(map[string]any)
}

// tokenOf is a provider whose wrapper holds token for every account; "" is
// none.
func tokenOf(token string) *usertoken.Provider {
	if token == "" {
		return usertoken.New()
	}
	return usertoken.NewReading(func(string) (string, error) { return token, nil })
}

// Valid media-user-tokens for tests: usertoken.Validate wants at least 16
// base64 characters.
var (
	mutToken     = strings.Repeat("m", 32)
	expiredToken = strings.Repeat("e", 32)
)

func newAppleLibraryServer(t *testing.T, token string) (*Server, defaultLibrary, *pagedApple) {
	t.Helper()
	cfg := config.Default()
	tokens := tokenOf(token)
	cfg.Catalog.DefaultStorefront = "cn"
	store := config.NewStore(cfg)
	songs := make([]applemusic.LibraryItem, 130)
	for i := range songs {
		songs[i] = applemusic.LibraryItem{ID: fmt.Sprintf("i.%03d", i), CatalogID: fmt.Sprintf("%d", 1000+i), Name: fmt.Sprintf("Song %03d", i),
			ArtistName: []string{"Beta", "Alpha"}[i%2], AlbumName: "Album"}
	}
	apple := &pagedApple{
		items: map[applemusic.LibraryKind][]applemusic.LibraryItem{
			applemusic.LibrarySongs: songs,
			applemusic.LibraryAlbums: {
				{ID: "l.1", CatalogID: "6814997249", CatalogURL: "https://music.apple.com/cn/album/x/6814997249", Name: "Encore", ArtistName: "Taylor Swift", DateAdded: "2026-10-26T15:20:21Z"},
				{ID: "l.2", Name: "Uploaded", ArtistName: "Me"},
			},
			applemusic.LibraryPlaylists: {{ID: "p.1", CatalogID: "pl.u-abc", Name: "Mine", CanEdit: true, CanDelete: true}},
			applemusic.LibraryArtists:   {{ID: "r.1", CatalogID: "159260351", Name: "Taylor Swift"}},
		},
		tracks: map[string][]applemusic.LibraryItem{"p.1": songs[:3]},
	}
	deps := fillDeps(t, Deps{Config: store, Tokens: tokens})
	set := applelibrary.NewSet(store, tokens, apple, deps.Store, deps.Accounts, quietLogger)
	deps.AppleLibrary = set
	server := newServer(t, deps)
	return server, defaultLibrary{set}, apple
}

func TestAppleLibraryRoutesServeTheCache(t *testing.T) {
	t.Parallel()
	server, engine, apple := newAppleLibraryServer(t, mutToken)
	handler := server.Routes()

	recorder := requestJSON(t, handler, http.MethodGet, "/api/v1/apple-library/songs", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("before sync: %d %s", recorder.Code, recorder.Body)
	}
	if got := decodeBody(t, recorder.Body.Bytes()); got["synced_at"] != nil || len(got["items"].([]any)) != 0 {
		t.Fatalf("before sync = %v", got)
	}

	if _, err := engine.SyncNow(context.Background(), applelibrary.ModeFull); err != nil {
		t.Fatal(err)
	}
	afterSync := apple.requests.Load()

	recorder = requestJSON(t, handler, http.MethodGet, "/api/v1/apple-library/songs?limit=50&offset=100", "")
	got := decodeBody(t, recorder.Body.Bytes())
	items := got["items"].([]any)
	if recorder.Code != http.StatusOK || got["total"] != float64(130) || got["offset"] != float64(100) || len(items) != 30 || got["synced_at"] == nil {
		t.Fatalf("page 3 = %d %v", recorder.Code, got)
	}
	// Newest first by default: the 101st song Apple listed comes first here.
	first := items[0].(map[string]any)
	if first["id"] != "i.100" || first["catalog_id"] != "1100" || first["url"] != "https://music.apple.com/cn/song/1100" {
		t.Fatalf("first item of page 3 = %v", first)
	}

	recorder = requestJSON(t, handler, http.MethodGet, "/api/v1/apple-library/songs?sort=artist&order=asc&limit=1&q=song%20001", "")
	got = decodeBody(t, recorder.Body.Bytes())
	if got["total"] != float64(1) || got["items"].([]any)[0].(map[string]any)["artist_name"] != "Alpha" {
		t.Fatalf("filtered = %v", got)
	}

	recorder = requestJSON(t, handler, http.MethodGet, "/api/v1/apple-library/albums?sort=name", "")
	got = decodeBody(t, recorder.Body.Bytes())
	albums := got["items"].([]any)
	if len(albums) != 2 || albums[0].(map[string]any)["url"] != "https://music.apple.com/cn/album/x/6814997249" {
		t.Fatalf("albums = %v", got)
	}
	if _, has := albums[1].(map[string]any)["url"]; has {
		t.Fatalf("an album without a catalog counterpart has a url: %v", albums[1])
	}

	recorder = requestJSON(t, handler, http.MethodGet, "/api/v1/apple-library/playlists/p.1/tracks", "")
	got = decodeBody(t, recorder.Body.Bytes())
	if recorder.Code != http.StatusOK || got["total"] != float64(3) || got["playlist_id"] != "p.1" {
		t.Fatalf("tracks = %d %v", recorder.Code, got)
	}
	assertErrorCode(t, requestJSON(t, handler, http.MethodGet, "/api/v1/apple-library/playlists/p.nope/tracks", ""), http.StatusNotFound, CodeCatalogNotFound)

	recorder = requestJSON(t, handler, http.MethodGet, "/api/v1/apple-library/status", "")
	got = firstAccount(t, decodeBody(t, recorder.Body.Bytes()))
	counts := got["counts"].(map[string]any)
	if got["available"] != true || got["state"] != "idle" || counts["songs"] != float64(130) || counts["albums"] != float64(2) {
		t.Fatalf("status = %v", got)
	}
	if got := apple.requests.Load(); got != afterSync {
		t.Fatalf("browsing made %d Apple requests", got-afterSync)
	}

	for _, path := range []string{
		"/api/v1/apple-library/movies", "/api/v1/apple-library/artists?sort=added",
		"/api/v1/apple-library/playlists?sort=artist", "/api/v1/apple-library/songs?order=up",
		"/api/v1/apple-library/songs?limit=201",
	} {
		assertErrorCode(t, requestJSON(t, handler, http.MethodGet, path, ""), http.StatusBadRequest, CodeInvalidRequest)
	}
	assertErrorCode(t, requestJSON(t, handler, http.MethodPost, "/api/v1/apple-library/sync", `{"mode":"partial"}`), http.StatusBadRequest, CodeInvalidRequest)

	recorder = requestJSON(t, handler, http.MethodPost, "/api/v1/apple-library/sync", `{"mode":"incremental"}`)
	got = decodeBody(t, recorder.Body.Bytes())
	if recorder.Code != http.StatusAccepted || got["current"] == nil && got["last_sync"] == nil {
		t.Fatalf("sync = %d %v", recorder.Code, got)
	}
	deadline := time.Now().Add(5 * time.Second)
	for engine.Running() != "" {
		if time.Now().After(deadline) {
			t.Fatal("the triggered sync did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAppleLibraryUnavailableWithoutTokenOrWhenRefused(t *testing.T) {
	t.Parallel()
	server, _, _ := newAppleLibraryServer(t, "")
	handler := server.Routes()
	recorder := requestJSON(t, handler, http.MethodGet, "/api/v1/apple-library/albums", "")
	assertErrorCode(t, recorder, http.StatusServiceUnavailable, CodeAppleLibraryUnavailable)
	if details := decodeBody(t, recorder.Body.Bytes())["error"].(map[string]any)["details"].(map[string]any); details["reason"] != "no_token" {
		t.Fatalf("details = %v", details)
	}
	assertErrorCode(t, requestJSON(t, handler, http.MethodPost, "/api/v1/apple-library/sync", ""), http.StatusServiceUnavailable, CodeAppleLibraryUnavailable)
	got := firstAccount(t, decodeBody(t, requestJSON(t, handler, http.MethodGet, "/api/v1/apple-library/status", "").Body.Bytes()))
	if got["available"] != false || got["reason"] != "no_token" {
		t.Fatalf("status = %v", got)
	}

	server, engine, apple := newAppleLibraryServer(t, expiredToken)
	apple.err = refusedToken{}
	if run, _ := engine.SyncNow(context.Background(), applelibrary.ModeFull); run.OK {
		t.Fatal("a refused token synced")
	}
	recorder = requestJSON(t, server.Routes(), http.MethodGet, "/api/v1/apple-library/songs", "")
	assertErrorCode(t, recorder, http.StatusServiceUnavailable, CodeAppleLibraryUnavailable)
	if details := decodeBody(t, recorder.Body.Bytes())["error"].(map[string]any)["details"].(map[string]any); details["reason"] != "token_refused" {
		t.Fatalf("details = %v", details)
	}
}

func TestSearchMarksHitsInTheAppleLibrary(t *testing.T) {
	t.Parallel()
	search := sampleSearch()
	search.Artists = []applemusic.Artist{{ID: "159260351", Name: "Taylor Swift"}}
	// Apple marked the song and the album; the playlist has no mark, so the
	// cache answers for it; the artist comes from the cache only.
	search.InLibrary = map[applemusic.SearchType]map[string]bool{
		applemusic.SearchSongs:  {"6814997425": true},
		applemusic.SearchAlbums: {"6814997249": false},
	}
	catalog := &fakeCatalog{t: t, search: search}
	cfg := config.Default()
	cfg.Catalog.DefaultStorefront = "us"
	server := newServer(t, Deps{Config: config.NewStore(cfg), Catalog: catalog, Tokens: tokenOf(mutToken), AppleLibrary: &fakeAppleLibrary{in: map[string]map[string]bool{
		"playlists": {"pl.2553030a768547e9ab3e91230de8439f": true},
		"artists":   {},
	}}})
	got := decodeBody(t, requestJSON(t, server.Routes(), http.MethodGet, "/api/v1/search?term=taylor", "").Body.Bytes())
	mark := func(group string) any {
		return got[group].(map[string]any)["items"].([]any)[0].(map[string]any)["in_apple_library"]
	}
	if mark("songs") != true || mark("albums") != false || mark("playlists") != true || mark("artists") != false {
		t.Fatalf("marks = songs %v albums %v playlists %v artists %v", mark("songs"), mark("albums"), mark("playlists"), mark("artists"))
	}
	if catalog.searchToken != mutToken {
		t.Fatalf("search carried token %q", catalog.searchToken)
	}

	// No token, nothing cached: no mark at all, and search answers as before.
	search.InLibrary = nil
	server = newServer(t, Deps{Config: config.NewStore(cfg), Catalog: catalog})
	recorder := requestJSON(t, server.Routes(), http.MethodGet, "/api/v1/search?term=taylor", "")
	got = decodeBody(t, recorder.Body.Bytes())
	if recorder.Code != http.StatusOK || catalog.searchToken != "" {
		t.Fatalf("search without token = %d, token %q", recorder.Code, catalog.searchToken)
	}
	for _, group := range []string{"songs", "albums", "playlists", "artists"} {
		if _, has := got[group].(map[string]any)["items"].([]any)[0].(map[string]any)["in_apple_library"]; has {
			t.Fatalf("%s hit carries in_apple_library without a token or cache", group)
		}
	}
}

func TestAppleLibraryListMarksDownloadedResources(t *testing.T) {
	t.Parallel()
	server, engine, apple := newAppleLibraryServer(t, mutToken)
	apple.items[applemusic.LibraryMusicVideos] = []applemusic.LibraryItem{
		{ID: "v.1", CatalogID: "70001", Name: "Night Sky"},
		{ID: "v.2", CatalogID: "6814997249", Name: "Other Video"},
	}
	ctx := context.Background()
	if _, err := engine.SyncNow(ctx, applelibrary.ModeFull); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	if _, err := server.store.AddAlbum(ctx, db.AlbumAdd{ID: "6814997249", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := server.store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album:      domain.Album{ID: "6814997249", Name: "Encore", ArtistName: "Taylor Swift", ReleaseTrackCount: 1},
		Tracks:     []domain.Track{{SongID: "1000", Name: "Song 000", DiscNumber: 1, TrackNumber: 1, SongNumber: 1}},
		Storefront: "cn",
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}
	slot := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "6814997249", SongID: "1000", Slot: domain.SlotMain}
	if err := server.store.ClaimPath(ctx, slot, "/music/Encore/01.m4a", "run-1", now); err != nil {
		t.Fatal(err)
	}
	if err := server.store.MarkFileDone(ctx, slot, db.FileOutcome{Codec: "alac", RunID: "run-1", Now: now}); err != nil {
		t.Fatal(err)
	}

	handler := server.Routes()

	// Songs: catalog song 1000 is downloaded; catalog song 1001 is not.
	rec := requestJSON(t, handler, http.MethodGet, "/api/v1/apple-library/songs?sort=name&order=asc&limit=5", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("songs = %d %s", rec.Code, rec.Body)
	}
	items := decodeBody(t, rec.Body.Bytes())["items"].([]any)
	song0 := items[0].(map[string]any)
	res, ok := song0["resource"].(map[string]any)
	if !ok || res["id"] != "6814997249" || res["song_state"] != "done" || res["state"] != "complete" {
		t.Fatalf("song 1000 resource = %v", song0["resource"])
	}
	if _, has := items[1].(map[string]any)["resource"]; has {
		t.Fatalf("undownloaded song 1001 carried resource: %v", items[1])
	}

	// Albums: catalog album 6814997249 is complete; uploaded album has no mark.
	rec = requestJSON(t, handler, http.MethodGet, "/api/v1/apple-library/albums?sort=name", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("albums = %d %s", rec.Code, rec.Body)
	}
	albums := decodeBody(t, rec.Body.Bytes())["items"].([]any)
	ares, ok := albums[0].(map[string]any)["resource"].(map[string]any)
	if !ok || ares["id"] != "6814997249" || ares["state"] != "complete" {
		t.Fatalf("album 6814997249 resource = %v", albums[0])
	}
	if _, has := albums[1].(map[string]any)["resource"]; has {
		t.Fatalf("uploaded album carried resource: %v", albums[1])
	}

	// The console uses the page's record marks without walking /library.
	// A downloaded album with the same catalog ID must not mark a video.
	if _, err := server.store.AddMusicVideo(ctx, db.MusicVideoAdd{ID: "70001", Storefront: "cn", Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	rec = requestJSON(t, handler, http.MethodGet, "/api/v1/apple-library/music-videos?sort=name&order=asc", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("music videos = %d %s", rec.Code, rec.Body)
	}
	videos := decodeBody(t, rec.Body.Bytes())["items"].([]any)
	if len(videos) != 2 {
		t.Fatalf("expected both music videos, got %v", videos)
	}
	vres, ok := videos[0].(map[string]any)["resource"].(map[string]any)
	if !ok || vres["kind"] != "music-video" || vres["id"] != "70001" {
		t.Fatalf("video 70001 resource = %v", videos[0])
	}
	if _, has := videos[1].(map[string]any)["resource"]; has {
		t.Fatalf("video without a record carried resource: %v", videos[1])
	}
}

func TestAppleLibraryDownloadDryRunEnqueueAndSkip(t *testing.T) {
	t.Parallel()
	server, engine, _ := newAppleLibraryServer(t, mutToken)
	ctx := context.Background()
	if _, err := engine.SyncNow(ctx, applelibrary.ModeFull); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	// Mark album 6814997249 (and its track Song 000 = catalog 1000) as complete.
	if _, err := server.store.AddAlbum(ctx, db.AlbumAdd{ID: "6814997249", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := server.store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album:      domain.Album{ID: "6814997249", Name: "Encore", ArtistName: "Taylor Swift", ReleaseTrackCount: 1},
		Tracks:     []domain.Track{{SongID: "1000", Name: "Song 000", DiscNumber: 1, TrackNumber: 1, SongNumber: 1}},
		Storefront: "cn",
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}
	slot := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "6814997249", SongID: "1000", Slot: domain.SlotMain}
	if err := server.store.ClaimPath(ctx, slot, "/music/Encore/01.m4a", "run-1", now); err != nil {
		t.Fatal(err)
	}
	if err := server.store.MarkFileDone(ctx, slot, db.FileOutcome{Codec: "alac", RunID: "run-1", Now: now}); err != nil {
		t.Fatal(err)
	}

	handler := server.Routes()

	// Albums preview: 1 complete (Encore) + 1 unavailable (Uploaded, no URL) -> 0 eligible.
	rec := requestJSON(t, handler, http.MethodPost, "/api/v1/apple-library/download", `{"kind":"albums","preview":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("albums preview = %d %s", rec.Code, rec.Body)
	}
	got := decodeBody(t, rec.Body.Bytes())
	if got["total"] != float64(2) || got["eligible"] != float64(0) || got["queued"] != float64(0) ||
		got["skipped_downloaded"] != float64(1) || got["skipped_unavailable"] != float64(1) {
		t.Fatalf("albums preview = %v", got)
	}

	// Songs preview: 130 total, 1 already done (1000) -> 129 eligible, 0 queued.
	rec = requestJSON(t, handler, http.MethodPost, "/api/v1/apple-library/download", `{"kind":"songs","preview":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("songs preview = %d %s", rec.Code, rec.Body)
	}
	got = decodeBody(t, rec.Body.Bytes())
	if got["total"] != float64(130) || got["eligible"] != float64(129) || got["queued"] != float64(0) || got["skipped_downloaded"] != float64(1) {
		t.Fatalf("songs preview = %v", got)
	}

	// Songs filtered enqueue (q="Alpha"): 65 Alpha songs (i.001, i.003, ..., none downloaded) -> 65 queued.
	rec = requestJSON(t, handler, http.MethodPost, "/api/v1/apple-library/download", `{"kind":"songs","q":"Alpha"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("songs filtered enqueue = %d %s", rec.Code, rec.Body)
	}
	got = decodeBody(t, rec.Body.Bytes())
	if got["total"] != float64(65) || got["eligible"] != float64(65) || got["queued"] != float64(65) || got["failed"] != float64(0) {
		t.Fatalf("songs filtered enqueue = %v", got)
	}

	// Immediate follow-up preview over all songs sees those 65 pending songs as skipped_active,
	// leaving 64 remaining eligible Beta songs (130 - 1 done - 65 pending).
	rec = requestJSON(t, handler, http.MethodPost, "/api/v1/apple-library/download", `{"kind":"songs","preview":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("songs second preview = %d %s", rec.Code, rec.Body)
	}
	got = decodeBody(t, rec.Body.Bytes())
	if got["total"] != float64(130) || got["eligible"] != float64(64) || got["skipped_downloaded"] != float64(1) || got["skipped_active"] != float64(65) {
		t.Fatalf("songs second preview = %v", got)
	}

	// Queueing all songs without a filter submits the remaining 64 and leaves 0 eligible.
	rec = requestJSON(t, handler, http.MethodPost, "/api/v1/apple-library/download", `{"kind":"songs"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("songs remaining enqueue = %d %s", rec.Code, rec.Body)
	}
	got = decodeBody(t, rec.Body.Bytes())
	if got["queued"] != float64(64) || got["skipped_downloaded"] != float64(1) || got["skipped_active"] != float64(65) {
		t.Fatalf("songs remaining enqueue = %v", got)
	}
	// Repeating when everything is already downloaded or pending queues nothing and answers 200.
	rec = requestJSON(t, handler, http.MethodPost, "/api/v1/apple-library/download", `{"kind":"songs"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("songs noop enqueue = %d %s", rec.Code, rec.Body)
	}
	got = decodeBody(t, rec.Body.Bytes())
	if got["eligible"] != float64(0) || got["queued"] != float64(0) || got["skipped_active"] != float64(129) {
		t.Fatalf("songs noop enqueue = %v", got)
	}
}

func TestAppleLibraryDownloadChunksBeyondBatchLimit(t *testing.T) {
	t.Parallel()
	server, engine, _ := newAppleLibraryServer(t, mutToken)
	if _, err := engine.SyncNow(context.Background(), applelibrary.ModeFull); err != nil {
		t.Fatal(err)
	}
	// 130 songs exceeds maxBatchSubmitURLs (100), exercising multi-chunk submission.
	rec := requestJSON(t, server.Routes(), http.MethodPost, "/api/v1/apple-library/download", `{"kind":"songs"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("chunked enqueue = %d %s", rec.Code, rec.Body)
	}
	got := decodeBody(t, rec.Body.Bytes())
	if got["total"] != float64(130) || got["eligible"] != float64(130) || got["queued"] != float64(130) || got["failed"] != float64(0) {
		t.Fatalf("chunked enqueue = %v", got)
	}
}

// Non-ASCII case folding matches desktop filterAppleItems, internal spaces are
// preserved, and an active song-only album record (WantedAll=false) is not
// skipped when bulk-downloading albums.
func TestAppleLibraryDownloadUnicodeFilterAndPartialAlbumPromotion(t *testing.T) {
	t.Parallel()
	server, engine, apple := newAppleLibraryServer(t, mutToken)
	apple.items[applemusic.LibraryAlbums] = append(apple.items[applemusic.LibraryAlbums], applemusic.LibraryItem{
		ID: "l.3", CatalogID: "7777", CatalogURL: "https://music.apple.com/cn/album/b/7777",
		Name: "Homecoming Live", ArtistName: "BEYONCÉ",
	})
	ctx := context.Background()
	if _, err := engine.SyncNow(ctx, applelibrary.ModeFull); err != nil {
		t.Fatal(err)
	}
	// Queue a single song for album 7777 (WantedAll=false with an active run).
	now := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	if _, err := server.store.AddAlbum(ctx, db.AlbumAdd{
		ID: "7777", WantedAll: false, SongIDs: []string{"s.1"}, Source: domain.SourceManual, Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := server.store.CreateJob(ctx, domain.Job{
		ID: "job_partial_7777", Type: "album", Status: domain.JobQueued,
		ResourceKind: domain.ResourceAlbum, ResourceID: "7777", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	handler := server.Routes()

	// Unicode lowercase filter "beyoncé" matches cached "BEYONCÉ", and the active
	// song-only record is still eligible for full-album promotion.
	rec := requestJSON(t, handler, http.MethodPost, "/api/v1/apple-library/download", `{"kind":"albums","q":"beyoncé","preview":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("unicode preview = %d %s", rec.Code, rec.Body)
	}
	got := decodeBody(t, rec.Body.Bytes())
	if got["total"] != float64(1) || got["eligible"] != float64(1) || got["skipped_active"] != float64(0) {
		t.Fatalf("unicode + partial album preview = %v", got)
	}

	// Internal double space is preserved rather than collapsed to single space.
	rec = requestJSON(t, handler, http.MethodPost, "/api/v1/apple-library/download", `{"kind":"albums","q":"Homecoming  Live","preview":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("double-space preview = %d %s", rec.Code, rec.Body)
	}
	got = decodeBody(t, rec.Body.Bytes())
	if got["total"] != float64(0) || got["eligible"] != float64(0) {
		t.Fatalf("double-space preview = %v, want 0 matches", got)
	}

	// Confirming promotes album 7777 to WantedAll=true.
	rec = requestJSON(t, handler, http.MethodPost, "/api/v1/apple-library/download", `{"kind":"albums","q":"beyoncé"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("promote enqueue = %d %s", rec.Code, rec.Body)
	}
	marks, err := server.store.RecordMarks(ctx, domain.ResourceAlbum, []string{"7777"})
	if err != nil || !marks["7777"].WantedAll {
		t.Fatalf("album 7777 mark after promotion = %+v, err=%v", marks["7777"], err)
	}
}

func TestAppleLibraryDownloadValidation(t *testing.T) {
	t.Parallel()
	server, _, _ := newAppleLibraryServer(t, mutToken)
	handler := server.Routes()

	for _, body := range []string{
		`{}`,
		`{"kind":"artists"}`,
		`{"kind":"other"}`,
		fmt.Sprintf(`{"kind":"albums","q":"%s"}`, strings.Repeat("a", appleLibraryMaxQRunes+1)),
	} {
		rec := requestJSON(t, handler, http.MethodPost, "/api/v1/apple-library/download", body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("body %s: status = %d, want 400 (%s)", body, rec.Code, rec.Body)
		}
	}
}

type countingAppleLibrary struct {
	*applelibrary.Set
	listCalls atomic.Int64
	scanCalls atomic.Int64
}

func (c *countingAppleLibrary) List(ctx context.Context, account string, q applelibrary.Query) (applelibrary.Page, error) {
	c.listCalls.Add(1)
	return c.Set.List(ctx, account, q)
}

func (c *countingAppleLibrary) Scan(ctx context.Context, account, kind string, fn func(domain.AppleLibraryItem) error) error {
	c.scanCalls.Add(1)
	return c.Set.Scan(ctx, account, kind, fn)
}

func TestAppleLibraryDownloadSinglePassScanMultiPage(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Catalog.DefaultStorefront = "us"
	cfgStore := config.NewStore(cfg)
	tokens := tokenOf(mutToken)
	deps := fillDeps(t, Deps{Config: cfgStore, Tokens: tokens})
	set := applelibrary.NewSet(cfgStore, tokens, &pagedApple{}, deps.Store, deps.Accounts, quietLogger)
	spy := &countingAppleLibrary{Set: set}
	deps.AppleLibrary = spy
	server := newServer(t, deps)

	ctx := context.Background()
	account := tokens.DefaultAccount()
	const totalSongs = 1050 // spans >5 old 200-item pages and >2 500-item mark chunks
	items := make([]domain.AppleLibraryItem, totalSongs)
	for i := range totalSongs {
		catID := fmt.Sprintf("%d", 10000+i)
		u := fmt.Sprintf("https://music.apple.com/us/song/%s", catID)
		switch i {
		case 0, 1:
			// Unavailable: no catalog URL.
			catID, u = "", ""
		case 2:
			// Duplicate URL of index 3.
			catID = fmt.Sprintf("%d", 10000+3)
			u = fmt.Sprintf("https://music.apple.com/us/song/%s", catID)
		}
		items[i] = domain.AppleLibraryItem{
			ID:         fmt.Sprintf("i.%04d", i),
			CatalogID:  catID,
			URL:        u,
			Name:       fmt.Sprintf("Track %04d", i),
			ArtistName: "Artist",
			AlbumName:  "Album",
			AddOrder:   int64(totalSongs - i),
		}
	}
	if _, err := server.store.UpsertAppleLibraryItems(ctx, account, string(applemusic.LibrarySongs), items, "run-1", true); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	// Mark 2 songs (indices 10 and 600, in different 500-item chunks) as downloaded,
	// 1 song (index 20) as active on an album run, and 1 song (index 700) as pending.
	if _, err := server.store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-done", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := server.store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{ID: "alb-done", Name: "Done Album", ArtistName: "Artist", ReleaseTrackCount: 2},
		Tracks: []domain.Track{
			{SongID: "10010", Name: "Track 0010", DiscNumber: 1, TrackNumber: 1, SongNumber: 1},
			{SongID: "10600", Name: "Track 0600", DiscNumber: 1, TrackNumber: 2, SongNumber: 2},
		},
		Storefront: "us",
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}
	for _, songID := range []string{"10010", "10600"} {
		slot := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-done", SongID: songID, Slot: domain.SlotMain}
		if err := server.store.ClaimPath(ctx, slot, "/music/"+songID+".m4a", "run-done", now); err != nil {
			t.Fatal(err)
		}
		if err := server.store.MarkFileDone(ctx, slot, db.FileOutcome{Codec: "alac", RunID: "run-done", Now: now}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := server.store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-active", WantedAll: false, SongIDs: []string{"10020"}, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := server.store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album:      domain.Album{ID: "alb-active", Name: "Active Album", ArtistName: "Artist", ReleaseTrackCount: 1},
		Tracks:     []domain.Track{{SongID: "10020", Name: "Track 0020", DiscNumber: 1, TrackNumber: 1, SongNumber: 1}},
		Storefront: "us",
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := server.store.CreateJob(ctx, domain.Job{
		ID: "job-active", Type: "album", Status: domain.JobRunning,
		ResourceKind: domain.ResourceAlbum, ResourceID: "alb-active", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := server.store.AddPending(ctx, domain.PendingAdd{
		Kind: domain.PendingSong, CatalogID: "10700", Source: domain.SourceManual, State: domain.PendingAddPending, AddedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	handler := server.Routes()
	// 1050 total: 2 unavailable (0,1), 2 downloaded (10,600), 3 active (20 active job, 700 pending, 2 duplicate URL) -> 1043 eligible.
	rec := requestJSON(t, handler, http.MethodPost, "/api/v1/apple-library/download", `{"kind":"songs","preview":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview = %d %s", rec.Code, rec.Body)
	}
	got := decodeBody(t, rec.Body.Bytes())
	if got["total"] != float64(1050) || got["eligible"] != float64(1043) || got["queued"] != float64(0) ||
		got["skipped_downloaded"] != float64(2) || got["skipped_active"] != float64(3) || got["skipped_unavailable"] != float64(2) {
		t.Fatalf("preview counts = %v", got)
	}
	if spy.listCalls.Load() != 0 || spy.scanCalls.Load() != 1 {
		t.Fatalf("preview called List=%d Scan=%d, want List=0 Scan=1", spy.listCalls.Load(), spy.scanCalls.Load())
	}

	// Confirm enqueues all 1043 eligible songs in a single scan without calling List.
	rec = requestJSON(t, handler, http.MethodPost, "/api/v1/apple-library/download", `{"kind":"songs"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("confirm = %d %s", rec.Code, rec.Body)
	}
	got = decodeBody(t, rec.Body.Bytes())
	if got["total"] != float64(1050) || got["eligible"] != float64(1043) || got["queued"] != float64(1043) ||
		got["skipped_downloaded"] != float64(2) || got["skipped_active"] != float64(3) || got["skipped_unavailable"] != float64(2) ||
		got["failed"] != float64(0) {
		t.Fatalf("confirm counts = %v", got)
	}
	if spy.listCalls.Load() != 0 || spy.scanCalls.Load() != 2 {
		t.Fatalf("after confirm List=%d Scan=%d, want List=0 Scan=2", spy.listCalls.Load(), spy.scanCalls.Load())
	}

	// Unavailable library without a token still returns 503 apple_library_unavailable.
	unavailServer, _, _ := newAppleLibraryServer(t, "")
	rec = requestJSON(t, unavailServer.Routes(), http.MethodPost, "/api/v1/apple-library/download", `{"kind":"songs","preview":true}`)
	assertErrorCode(t, rec, http.StatusServiceUnavailable, CodeAppleLibraryUnavailable)
}

func TestPublicSearchDoesNotWaitForColdLogin(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := usertoken.New()
		started, release := make(chan struct{}), make(chan struct{})
		released := false
		releaseToken := func() {
			if !released {
				released = true
				close(release)
			}
		}
		defer func() {
			releaseToken()
			p.Close()
		}()
		p.UseNative(usertoken.NativeSource{Fetch: func(ctx context.Context, _ string, _ bool) (wrapper.TokenReply, error) {
			close(started)
			select {
			case <-release:
				return wrapper.TokenReply{MusicToken: mutToken}, nil
			case <-ctx.Done():
				return wrapper.TokenReply{}, ctx.Err()
			}
		}})
		catalog := &fakeCatalog{t: t, search: sampleSearch()}
		cfg := config.Default()
		cfg.Catalog.DefaultStorefront = "us"
		s := newServer(t, Deps{Config: config.NewStore(cfg), Catalog: catalog, Tokens: p, AppleLibrary: &fakeAppleLibrary{}}).Routes()
		done := make(chan int, 1)
		go func() { done <- requestJSON(t, s, http.MethodGet, "/api/v1/search?term=cold", "").Code }()
		select {
		case <-started:
		case <-time.After(time.Second):
			releaseToken()
			<-done
			t.Fatal("cold search did not warm token")
		}
		select {
		case status := <-done:
			if status != 200 || catalog.searchToken != "" {
				t.Fatalf("cold search returned %d or waited for credentials", status)
			}
		case <-time.After(time.Second):
			releaseToken()
			<-done
			t.Fatal("public search blocked on optional account")
		}
		releaseToken()
		if p.Token(cfg).Value == "" {
			t.Fatal("credential never warmed")
		}
		if status := requestJSON(t, s, http.MethodGet, "/api/v1/search?term=warm", "").Code; status != 200 || catalog.searchToken != mutToken {
			t.Fatalf("warm search returned %d or lost credential", status)
		}
	})
}

func TestSearchStopsOfferingRefusedManualCredential(t *testing.T) {
	t.Parallel()
	p := usertoken.New()
	if err := p.LoadManual(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SetManual(p.DefaultAccount(), mutToken, usertoken.ManualOverride); err != nil {
		t.Fatal(err)
	}
	catalog := &fakeCatalog{t: t, search: sampleSearch()}
	catalog.search.TokenRejected = true
	cfg := config.Default()
	cfg.Catalog.DefaultStorefront = "us"
	server := newServer(t, Deps{Config: config.NewStore(cfg), Catalog: catalog, Tokens: p, AppleLibrary: &fakeAppleLibrary{}}).Routes()
	for i, term := range []string{"first", "second"} {
		res := requestJSON(t, server, http.MethodGet, "/api/v1/search?term="+term, "")
		if res.Code != 200 || (catalog.searchToken != "") != (i == 0) {
			t.Fatalf("request %d status=%d credential attached=%v", i, res.Code, catalog.searchToken != "")
		}
		catalog.search.TokenRejected = false
	}
}

type blockingApple struct {
	*pagedApple
	entered chan struct{}
	release chan struct{}
	once    atomic.Bool
}

func (b *blockingApple) LibraryItems(ctx context.Context, token string, kind applemusic.LibraryKind, include bool, offset, limit int) (applemusic.LibraryPage, error) {
	if b.once.CompareAndSwap(false, true) {
		close(b.entered)
		select {
		case <-b.release:
		case <-ctx.Done():
			return applemusic.LibraryPage{}, ctx.Err()
		}
	}
	return b.pagedApple.LibraryItems(ctx, token, kind, include, offset, limit)
}

func TestAppleLibrarySyncPushesSSEInvalidationAnd409IncludesStatus(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Catalog.DefaultStorefront = "cn"
	cfgStore := config.NewStore(cfg)
	tokens := tokenOf(mutToken)
	apple := &blockingApple{
		pagedApple: &pagedApple{
			items: map[applemusic.LibraryKind][]applemusic.LibraryItem{
				applemusic.LibrarySongs: {{ID: "i.1", CatalogID: "1001", Name: "Song 1"}},
			},
			tracks: map[string][]applemusic.LibraryItem{},
		},
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	deps := fillDeps(t, Deps{Config: cfgStore, Tokens: tokens})
	set := applelibrary.NewSet(cfgStore, tokens, apple, deps.Store, deps.Accounts, quietLogger)
	deps.AppleLibrary = set
	server := newServer(t, deps)
	t.Cleanup(func() {
		select {
		case <-apple.release:
		default:
			close(apple.release)
		}
		server.EndStreams()
	})
	handler := server.Routes()

	syncBefore := server.hub.StateRev(domain.StateLibrarySync)
	libBefore := server.hub.StateRev(domain.StateLibrary)

	// 1. Triggering sync immediately invalidates StateLibrarySync & StateLibrary.
	rec := requestJSON(t, handler, http.MethodPost, "/api/v1/apple-library/sync", `{"mode":"full"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /apple-library/sync = %d %s", rec.Code, rec.Body.String())
	}
	if server.hub.StateRev(domain.StateLibrarySync) <= syncBefore || server.hub.StateRev(domain.StateLibrary) <= libBefore {
		t.Fatalf("expected immediate SSE invalidation on sync start: sync=%d->%d lib=%d->%d",
			syncBefore, server.hub.StateRev(domain.StateLibrarySync), libBefore, server.hub.StateRev(domain.StateLibrary))
	}

	select {
	case <-apple.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for sync goroutine to enter LibraryItems")
	}

	// 2. Concurrent sync returns 409 apple_library_sync_running with BOTH sync_id and status in details.
	dup := requestJSON(t, handler, http.MethodPost, "/api/v1/apple-library/sync", `{"mode":"full"}`)
	assertErrorCode(t, dup, http.StatusConflict, CodeAppleLibrarySyncRunning)
	details, _ := decodeBody(t, dup.Body.Bytes())["error"].(map[string]any)["details"].(map[string]any)
	if details["sync_id"] == "" || details["sync_id"] == nil {
		t.Fatalf("409 missing sync_id: %+v", details)
	}
	statusObj, ok := details["status"].(map[string]any)
	if !ok || statusObj["state"] != "running" || statusObj["current"] == nil {
		t.Fatalf("409 missing live AccountStatus in details.status: %+v", details)
	}

	// 3. Releasing sync causes completion to bump StateLibrarySync & StateLibrary again.
	syncRunning := server.hub.StateRev(domain.StateLibrarySync)
	libRunning := server.hub.StateRev(domain.StateLibrary)
	sub, unsub := server.hub.SubscribeAll()
	defer unsub()
	close(apple.release)

	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		if set.Running(context.Background(), "") == "" &&
			server.hub.StateRev(domain.StateLibrarySync) > syncRunning &&
			server.hub.StateRev(domain.StateLibrary) > libRunning {
			return
		}
		select {
		case <-sub:
		case <-timer.C:
			t.Fatalf("sync completion did not push SSE invalidation: running=%q sync=%d->%d lib=%d->%d",
				set.Running(context.Background(), ""), syncRunning, server.hub.StateRev(domain.StateLibrarySync),
				libRunning, server.hub.StateRev(domain.StateLibrary))
		}
	}
}

// B3 regression: concurrent watchAppleLibrarySync and EndStreams must never
// trigger a WaitGroup.Add/Wait data race under -race.
func TestWatchAppleLibrarySyncConcurrentEndStreamsNoRace(t *testing.T) {
	t.Parallel()
	for iter := range 25 {
		server, _, _ := newAppleLibraryServer(t, mutToken)
		start := make(chan struct{})
		done := make(chan struct{}, 9)
		for g := range 8 {
			go func(id int) {
				defer func() { done <- struct{}{} }()
				<-start
				server.watchAppleLibrarySync(fmt.Sprintf("acct-%d", id), fmt.Sprintf("sync-%d-%d", iter, id))
			}(g)
		}
		go func() {
			defer func() { done <- struct{}{} }()
			<-start
			server.EndStreams()
		}()
		close(start)
		for range 9 {
			<-done
		}
		// Calling watchAppleLibrarySync after EndStreams must be a safe no-op.
		server.watchAppleLibrarySync("acct-late", "sync-late")
	}
}

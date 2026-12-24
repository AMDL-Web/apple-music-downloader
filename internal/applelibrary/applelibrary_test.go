package applelibrary

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/usertoken"
	"amdl/internal/wrapper"
)

// Tokens the wrapper stand-in hands out; they pass usertoken.Validate.
const (
	testToken    = "mmmmmmmmmmmmmmmmmmmmmmmm"
	expiredToken = "eeeeeeeeeeeeeeeeeeeeeeee"
)

// fakeApple serves a library held in memory, newest first per kind, the way
// amp-api pages it: offset and limit, meta.total, a next link while more
// remain. Every call counts as one request.
type fakeApple struct {
	mu       sync.Mutex
	items    map[applemusic.LibraryKind][]applemusic.LibraryItem
	tracks   map[string][]applemusic.LibraryItem
	requests int
	err      error
	// onPage runs before a list page is answered, to change the library
	// mid-pass.
	onPage func(kind applemusic.LibraryKind, offset int)
}

func (f *fakeApple) LibraryItems(_ context.Context, token string, kind applemusic.LibraryKind, _ bool, offset, limit int) (applemusic.LibraryPage, error) {
	if f.onPage != nil {
		f.onPage(kind, offset)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	if f.err != nil {
		return applemusic.LibraryPage{}, f.err
	}
	if token == "" {
		return applemusic.LibraryPage{}, errors.New("no token")
	}
	all := f.items[kind]
	return slicePage(all, offset, limit), nil
}

func (f *fakeApple) LibraryPlaylistTracks(_ context.Context, _ string, id string, offset, limit int) (applemusic.LibraryPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	return slicePage(f.tracks[id], offset, limit), nil
}

func (f *fakeApple) AccountStorefront(context.Context, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	return "cn", f.err
}

func slicePage(all []applemusic.LibraryItem, offset, limit int) applemusic.LibraryPage {
	end := min(offset+limit, len(all))
	if offset > len(all) {
		offset = end
	}
	page := applemusic.LibraryPage{Items: append([]applemusic.LibraryItem{}, all[offset:end]...), Total: len(all), HasMore: end < len(all)}
	return page
}

func (f *fakeApple) set(kind applemusic.LibraryKind, items ...applemusic.LibraryItem) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.items[kind] = items
}

func (f *fakeApple) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

func songs(n int, prefix string) []applemusic.LibraryItem {
	out := make([]applemusic.LibraryItem, n)
	for i := range out {
		out[i] = applemusic.LibraryItem{ID: fmt.Sprintf("i.%s%d", prefix, i), CatalogID: fmt.Sprintf("1%s%04d", prefix, i), Name: fmt.Sprintf("Song %s%d", prefix, i), ArtistName: "Artist"}
	}
	return out
}

type tokenRefused struct{}

func (tokenRefused) Error() string           { return "403 Forbidden" }
func (tokenRefused) UserTokenRejected() bool { return true }

func newEngine(t *testing.T, token string) (*Engine, *fakeApple, *db.Store) {
	t.Helper()
	store := dbtest.Open(t)
	cfg := config.Default()
	tokens := usertoken.New()
	if token != "" {
		tokens = usertoken.NewReading(func(string) (string, error) { return token, nil })
	}
	apple := &fakeApple{items: map[applemusic.LibraryKind][]applemusic.LibraryItem{}, tracks: map[string][]applemusic.LibraryItem{}}
	apple.set(applemusic.LibrarySongs, songs(250, "a")...)
	apple.set(applemusic.LibraryAlbums, applemusic.LibraryItem{ID: "l.1", CatalogID: "900", CatalogURL: "https://music.apple.com/cn/album/x/900?l=en-GB", Name: "Album", ArtistName: "Artist", TrackCount: 3})
	apple.set(applemusic.LibraryArtists, applemusic.LibraryItem{ID: "r.1", CatalogID: "800", Name: "Artist"})
	apple.set(applemusic.LibraryPlaylists,
		applemusic.LibraryItem{ID: "p.fav", Name: "Favorite Songs", LastModified: "2026-10-01T00:00:00Z"},
		applemusic.LibraryItem{ID: "p.own", CatalogID: "pl.u-abc", Name: "Mine", CanEdit: true, CanDelete: true, DateAdded: "1970-01-01T00:00:00Z", LastModified: "2026-09-01T00:00:00Z"},
		applemusic.LibraryItem{ID: "p.ed", CatalogID: "pl.0123abcd", Name: "Editorial", CanDelete: true, VersionHash: "v1", DateAdded: "2026-08-01T00:00:00Z"},
	)
	apple.tracks["p.fav"] = songs(3, "f")
	apple.tracks["p.own"] = songs(120, "o")
	apple.tracks["p.ed"] = songs(2, "e")
	e := New(config.NewStore(cfg), tokens, apple, store, slog.Default())
	return e, apple, store
}

func list(t *testing.T, e *Engine, kind, sortBy string, desc bool) Page {
	t.Helper()
	page, err := e.List(context.Background(), Query{Kind: kind, Sort: sortBy, Desc: desc, Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	return page
}

func TestFullSyncFillsEveryKind(t *testing.T) {
	t.Parallel()
	e, apple, _ := newEngine(t, testToken)
	run, err := e.SyncNow(context.Background(), ModeFull)
	if err != nil || !run.OK {
		t.Fatalf("sync = %+v, %v", run, err)
	}
	// storefront 1 + songs 3 pages + albums 1 + playlists 1 + artists 1 +
	// music-videos 1 + tracks: fav 1, own 2, editorial 1.
	if run.Requests != 12 || apple.count() != 12 {
		t.Fatalf("requests = %d (fake saw %d), want 12", run.Requests, apple.count())
	}
	if run.Added != 255 {
		t.Fatalf("added = %d, want 255", run.Added)
	}
	st := e.Status(context.Background())
	if st.Counts["songs"] != 250 || st.Counts["albums"] != 1 || st.Counts["playlists"] != 3 || st.Counts["artists"] != 1 {
		t.Fatalf("counts = %v", st.Counts)
	}
	if !st.Available || st.State != "idle" || st.LastFullSyncAt == nil || st.LastSync == nil || st.NextSyncAt == nil {
		t.Fatalf("status = %+v", st)
	}
	songsPage := list(t, e, "songs", "added", true)
	if songsPage.Items[0].ID != "i.a0" || songsPage.Items[249].ID != "i.a249" || songsPage.SyncedAt == nil {
		t.Fatalf("newest-first order lost: first %s last %s", songsPage.Items[0].ID, songsPage.Items[249].ID)
	}
	if songsPage.Items[0].URL != "https://music.apple.com/cn/song/1a0000" {
		t.Fatalf("song url = %q", songsPage.Items[0].URL)
	}
	album := list(t, e, "albums", "name", false).Items[0]
	if album.URL != "https://music.apple.com/cn/album/x/900" || album.CatalogID != "900" {
		t.Fatalf("album = %+v", album)
	}
	kinds := map[string]string{}
	for _, p := range list(t, e, "playlists", "added", true).Items {
		kinds[p.ID] = p.PlaylistKind
		if p.ID == "p.fav" && p.URL != "https://music.apple.com/cn/playlist/p.fav" {
			t.Errorf("favorites without a catalog id got url %q, want library playlist URL", p.URL)
		}
	}
	if kinds["p.fav"] != "favorites" || kinds["p.own"] != "own" || kinds["p.ed"] != "editorial" {
		t.Fatalf("playlist kinds = %v", kinds)
	}
	tracks, err := e.PlaylistTracks(context.Background(), "p.own")
	if err != nil || tracks.Total != 120 || tracks.Items[119].Position != 119 || tracks.ReadAt == nil {
		t.Fatalf("own tracks = %d, %v", tracks.Total, err)
	}
	if _, err := e.PlaylistTracks(context.Background(), "p.missing"); !errors.Is(err, ErrPlaylistNotFound) {
		t.Fatalf("missing playlist err = %v", err)
	}
}

func TestIncrementalSyncCatchesAdditionsRemovalsAndPlaylistChanges(t *testing.T) {
	t.Parallel()
	e, apple, _ := newEngine(t, testToken)
	if _, err := e.SyncNow(context.Background(), ModeFull); err != nil {
		t.Fatal(err)
	}
	before := apple.count()
	run, err := e.SyncNow(context.Background(), ModeIncremental)
	if err != nil || !run.OK {
		t.Fatalf("quiet incremental = %+v, %v", run, err)
	}
	// storefront, songs head, albums head, playlists list, artists total, music-videos head.
	if got := apple.count() - before; got != 6 || run.Added != 0 || run.Changed != 0 {
		t.Fatalf("quiet incremental: %d requests, run %+v", got, run)
	}

	// Two songs added on top, the editorial playlist updated by its curator.
	apple.set(applemusic.LibrarySongs, append(songs(2, "new"), songs(250, "a")...)...)
	pl := apple.items[applemusic.LibraryPlaylists]
	pl[2].VersionHash = "v2"
	apple.tracks["p.ed"] = songs(4, "e")
	run, err = e.SyncNow(context.Background(), ModeIncremental)
	if err != nil || run.Added != 2 {
		t.Fatalf("incremental after additions = %+v, %v", run, err)
	}
	top := list(t, e, "songs", "added", true).Items
	if top[0].ID != "i.new0" || top[1].ID != "i.new1" || top[2].ID != "i.a0" {
		t.Fatalf("new songs not newest: %s %s %s", top[0].ID, top[1].ID, top[2].ID)
	}
	if tracks, _ := e.PlaylistTracks(context.Background(), "p.ed"); tracks.Total != 4 {
		t.Fatalf("editorial tracks not re-read: %d", tracks.Total)
	}

	// A playlist deleted is gone at once; a removed song waits for the next
	// full read of songs (the cache's last one is under an hour old).
	apple.set(applemusic.LibraryPlaylists, pl[0], pl[2])
	apple.set(applemusic.LibrarySongs, append(songs(2, "new"), songs(249, "a")...)...)
	run, err = e.SyncNow(context.Background(), ModeIncremental)
	if err != nil || run.Removed != 1 {
		t.Fatalf("incremental after deleting a playlist = %+v, %v", run, err)
	}
	if _, err := e.PlaylistTracks(context.Background(), "p.own"); !errors.Is(err, ErrPlaylistNotFound) {
		t.Fatalf("deleted playlist still cached: %v", err)
	}
	if n := e.Status(context.Background()).Counts["songs"]; n != 252 {
		t.Fatalf("songs = %d, want 252 until the mismatch triggers a full read", n)
	}
	e.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	run, err = e.SyncNow(context.Background(), ModeIncremental)
	if err != nil || run.Removed != 1 {
		t.Fatalf("incremental with a stale mismatch = %+v, %v", run, err)
	}
	if n := e.Status(context.Background()).Counts["songs"]; n != 251 {
		t.Fatalf("songs = %d after the mismatch full read, want 251", n)
	}
}

func TestInterruptedOrShiftingFullSyncRemovesNothing(t *testing.T) {
	t.Parallel()
	e, apple, _ := newEngine(t, testToken)
	if _, err := e.SyncNow(context.Background(), ModeFull); err != nil {
		t.Fatal(err)
	}
	// A song is removed while the second page is read: the total moves, so
	// nothing is deleted on this pass.
	apple.set(applemusic.LibrarySongs, songs(150, "a")...)
	apple.onPage = func(kind applemusic.LibraryKind, offset int) {
		if kind == applemusic.LibrarySongs && offset == 100 {
			apple.set(applemusic.LibrarySongs, songs(149, "a")...)
		}
	}
	run, err := e.SyncNow(context.Background(), ModeFull)
	if err != nil || run.Removed != 0 {
		t.Fatalf("shifting full sync = %+v, %v", run, err)
	}
	if n := e.Status(context.Background()).Counts["songs"]; n != 250 {
		t.Fatalf("songs = %d, want 250 kept", n)
	}

	// A failing pass ends failed, keeps the rows and reports why.
	apple.onPage = nil
	apple.err = errors.New("boom")
	run, _ = e.SyncNow(context.Background(), ModeFull)
	if run.OK || run.Error == "" {
		t.Fatalf("failed pass = %+v", run)
	}
	st := e.Status(context.Background())
	if st.State != "failed" || st.Counts["songs"] != 250 || !st.Available {
		t.Fatalf("status after failure = %+v", st)
	}
}

func TestUnavailableWithoutTokenOrWhenRefused(t *testing.T) {
	t.Parallel()
	e, _, _ := newEngine(t, "")
	if _, err := e.List(context.Background(), Query{Kind: "songs", Sort: "added", Limit: 10}); !errors.As(err, new(UnavailableError)) {
		t.Fatalf("list without token err = %v", err)
	}
	if _, err := e.Trigger(context.Background(), ModeFull); !errors.As(err, new(UnavailableError)) {
		t.Fatalf("trigger without token err = %v", err)
	}
	if st := e.Status(context.Background()); st.Available || st.Reason != ReasonNoToken {
		t.Fatalf("status = %+v", st)
	}

	e, apple, _ := newEngine(t, expiredToken)
	apple.err = tokenRefused{}
	run, _ := e.SyncNow(context.Background(), ModeFull)
	st := e.Status(context.Background())
	if run.OK || st.Available || st.Reason != ReasonTokenRefused {
		t.Fatalf("refused: run %+v status %+v", run, st)
	}
	var unavailable UnavailableError
	if _, err := e.List(context.Background(), Query{Kind: "albums", Sort: "added", Limit: 10}); !errors.As(err, &unavailable) || unavailable.Reason != ReasonTokenRefused {
		t.Fatalf("list after refusal err = %v", err)
	}
	if e.isRefused(expiredToken) != true {
		t.Fatal("refused token not remembered, the schedule would retry it every tick")
	}
}

func TestTriggerRefusesASecondPass(t *testing.T) {
	t.Parallel()
	e, apple, _ := newEngine(t, testToken)
	release := make(chan struct{})
	apple.onPage = func(applemusic.LibraryKind, int) { <-release }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.base = ctx
	st, err := e.Trigger(context.Background(), ModeFull)
	if err != nil || st.State != "running" || st.Current == nil || st.Current.ID == "" {
		t.Fatalf("trigger = %+v, %v", st, err)
	}
	if _, err := e.Trigger(context.Background(), ModeFull); !errors.Is(err, ErrRunning) {
		t.Fatalf("second trigger err = %v", err)
	}
	close(release)
	e.passes.Wait()
	if st := e.Status(context.Background()); st.State != "idle" || st.LastSync == nil || st.LastSync.Trigger != TriggerManual {
		t.Fatalf("after pass = %+v", st)
	}
}

func TestScheduleAndMembership(t *testing.T) {
	t.Parallel()
	e, _, _ := newEngine(t, testToken)
	if e.due() != ModeFull {
		t.Fatal("an empty cache must schedule a full sync")
	}
	if e.Membership(context.Background(), "songs", []string{"1a0000"}) != nil {
		t.Fatal("membership before any full read must be unknown")
	}
	if _, err := e.SyncNow(context.Background(), ModeFull); err != nil {
		t.Fatal(err)
	}
	if mode := e.due(); mode != "" {
		t.Fatalf("due right after a full sync = %q", mode)
	}
	e.now = func() time.Time { return time.Now().Add(31 * time.Minute) }
	if mode := e.due(); mode != ModeIncremental {
		t.Fatalf("due after the interval = %q", mode)
	}
	e.now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	if mode := e.due(); mode != ModeFull {
		t.Fatalf("due after full_sync_hours = %q", mode)
	}
	in := e.Membership(context.Background(), "songs", []string{"1a0000", "999"})
	if !in["1a0000"] || in["999"] {
		t.Fatalf("membership = %v", in)
	}
	if in := e.Membership(context.Background(), "albums", []string{"900"}); !in["900"] {
		t.Fatalf("album membership = %v", in)
	}

	// The schedule survives a restart: a new engine on the same store loads
	// the last run and full-sync time.
	again := New(e.cfg, nil, e.apple, e.store, slog.Default())
	again.load(context.Background())
	if mode := again.due(); mode != "" {
		t.Fatalf("restarted engine due = %q, want nothing", mode)
	}
}

func TestBuiltLinksParseAsDownloadInputs(t *testing.T) {
	t.Parallel()
	p := &passRun{storefront: "cn"}
	for kind, id := range map[applemusic.LibraryKind]string{
		applemusic.LibrarySongs: "1440857781", applemusic.LibraryPlaylists: "pl.u-AkAmPlyUxqZbWxl",
		applemusic.LibraryAlbums: "1440857781", applemusic.LibraryArtists: "136975",
	} {
		link := p.link(kind, applemusic.LibraryItem{CatalogID: id})
		parsed, err := applemusic.ParseWithAlbumTrackMode(link, "song")
		if err != nil || parsed.ID != id || parsed.Storefront != "cn" {
			t.Errorf("%s link %q parses as %+v, %v", kind, link, parsed, err)
		}
	}
}

type fakeAccounts []domain.Account

func (f fakeAccounts) List(context.Context) ([]domain.Account, error) { return f, nil }

// Each account has its own cache and switch: a pass of one fills only its
// cache, an account whose switch is off is unavailable as disabled, and an
// unknown account is not found.
func TestSetKeepsOneCachePerAccount(t *testing.T) {
	t.Parallel()
	_, apple, store := newEngine(t, "")
	accounts := fakeAccounts{
		{ID: "us", Region: "us", Position: 0, Enabled: true, AppleLibrary: true, State: domain.AccountActive},
		{ID: "jp", Region: "jp", Position: 1, Enabled: true, AppleLibrary: false, State: domain.AccountActive},
		{ID: "cn", Region: "cn", Position: 2, Enabled: false, AppleLibrary: true, State: domain.AccountActive},
	}
	tokens := usertoken.NewReading(func(id string) (string, error) { return strings.Repeat("T", 100), nil })
	tokens.SetAccounts([]usertoken.Account{{ID: "us", Region: "us", Active: true}, {ID: "jp", Region: "jp", Position: 1, Active: true}})
	set := NewSet(config.NewStore(config.Default()), tokens, apple, store, accounts, slog.Default())
	ctx := context.Background()

	us, err := set.engine(ctx, "")
	if err != nil || us.account != "us" {
		t.Fatalf("default engine = %v, %v", us, err)
	}
	if _, err := us.SyncNow(ctx, ModeFull); err != nil {
		t.Fatal(err)
	}
	if page, err := set.List(ctx, "us", Query{Kind: string(applemusic.LibrarySongs), Sort: "name", Limit: 10}); err != nil || page.Total != 250 {
		t.Fatalf("us songs = %d, %v", page.Total, err)
	}
	if _, err := set.List(ctx, "jp", Query{Kind: string(applemusic.LibrarySongs), Sort: "name", Limit: 10}); !isUnavailable(err, ReasonDisabled) {
		t.Fatalf("jp list err = %v, want unavailable: disabled", err)
	}
	if _, err := set.List(ctx, "cn", Query{Kind: string(applemusic.LibrarySongs), Sort: "name", Limit: 10}); !isUnavailable(err, ReasonDisabled) {
		t.Fatalf("master-disabled cn list err = %v, want unavailable: disabled", err)
	}
	if _, err := set.Trigger(ctx, "jp", ModeFull); !isUnavailable(err, ReasonDisabled) {
		t.Fatalf("jp trigger err = %v", err)
	}
	if _, err := set.List(ctx, "kr", Query{Kind: "songs", Sort: "name", Limit: 1}); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("unknown account err = %v", err)
	}
	st := set.Status(ctx)
	if len(st.Accounts) != 3 || !st.Accounts[0].Default || st.Accounts[0].Counts["songs"] != 250 ||
		st.Accounts[2].Enabled ||
		st.Accounts[1].Available || st.Accounts[1].Reason != ReasonDisabled || st.Accounts[1].Counts["songs"] != 0 {
		t.Fatalf("status = %+v", st)
	}
	// Search marks come from the account that serves the storefront.
	if in := set.Membership(ctx, "jp", "songs", []string{"1a0000"}); in != nil {
		t.Fatalf("jp membership = %v, want nil (jp's library is off)", in)
	}
	if in := set.Membership(ctx, "us", "songs", []string{"1a0000"}); !in["1a0000"] {
		t.Fatalf("us membership = %v", in)
	}
}

func isUnavailable(err error, reason string) bool {
	var u UnavailableError
	return errors.As(err, &u) && u.Reason == reason
}

// Refresh racing with Run shutdown must not spawn a new engine loop after
// Run returns (which would touch the store after shutdown closes it).
func TestSetRefreshAfterRunStopSpawnsNoLoop(t *testing.T) {
	t.Parallel()
	_, apple, store := newEngine(t, "")
	var listMu sync.Mutex
	accts := []domain.Account{{ID: "us", Region: "us", Position: 0, Enabled: true, AppleLibrary: true, State: domain.AccountActive}}
	list := accountsFunc(func(context.Context) ([]domain.Account, error) {
		listMu.Lock()
		defer listMu.Unlock()
		return append([]domain.Account(nil), accts...), nil
	})
	tokens := usertoken.NewReading(func(string) (string, error) { return "", nil })
	set := NewSet(config.NewStore(config.Default()), tokens, apple, store, list, slog.Default())

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		set.Run(ctx)
		close(done)
	}()
	cancel()
	<-done

	listMu.Lock()
	accts = append(accts, domain.Account{ID: "jp", Region: "jp", Position: 1, Enabled: true, AppleLibrary: true, State: domain.AccountActive})
	listMu.Unlock()
	set.Refresh(context.Background())

	set.mu.Lock()
	defer set.mu.Unlock()
	if set.run != nil {
		t.Fatal("set.run was not cleared on shutdown")
	}
	for id, e := range set.engines {
		if e.stop != nil {
			t.Fatalf("engine %s still has an active loop after shutdown", id)
		}
	}
}

type accountsFunc func(context.Context) ([]domain.Account, error)

func (f accountsFunc) List(ctx context.Context) ([]domain.Account, error) { return f(ctx) }

func TestSyncProgressReportsTotalsAndItemsRead(t *testing.T) {
	t.Parallel()
	e, apple, _ := newEngine(t, testToken)
	paused := make(chan struct{})
	resume := make(chan struct{})
	var pauseOnce sync.Once
	apple.onPage = func(kind applemusic.LibraryKind, offset int) {
		if kind == applemusic.LibrarySongs && offset == 100 {
			pauseOnce.Do(func() {
				close(paused)
				<-resume
			})
		}
	}

	done := make(chan Run, 1)
	go func() {
		run, err := e.SyncNow(context.Background(), ModeFull)
		if err != nil {
			t.Errorf("SyncNow error: %v", err)
		}
		done <- run
	}()

	<-paused
	st := e.Status(context.Background())
	if st.State != "running" || st.Current == nil {
		close(resume)
		t.Fatalf("expected running progress mid-sync, got %+v", st)
	}
	if st.Current.Phase != "lists" {
		close(resume)
		t.Fatalf("phase = %q, want lists", st.Current.Phase)
	}
	if st.Current.Totals["songs"] != 250 {
		close(resume)
		t.Fatalf("totals[songs] = %d, want 250", st.Current.Totals["songs"])
	}
	if st.Current.ItemsRead["songs"] < 100 {
		close(resume)
		t.Fatalf("items_read[songs] = %d, want >= 100", st.Current.ItemsRead["songs"])
	}
	// Mutating the snapshot returned by Status must not race with the running pass.
	st.Current.Totals["songs"] = -1
	st.Current.ItemsRead["songs"] = -1

	close(resume)
	run := <-done
	if !run.OK {
		t.Fatalf("run failed: %+v", run)
	}
	final := e.Status(context.Background())
	if final.Current != nil || final.State != "idle" || final.Counts["songs"] != 250 {
		t.Fatalf("final status = %+v", final)
	}

	// Incremental pass with zero new items must not report fetched-but-unwritten rows in ItemsRead.
	incPaused := make(chan struct{})
	incResume := make(chan struct{})
	var incOnce sync.Once
	apple.onPage = func(kind applemusic.LibraryKind, offset int) {
		if kind == applemusic.LibraryArtists && offset == 0 {
			incOnce.Do(func() {
				close(incPaused)
				<-incResume
			})
		}
	}
	incDone := make(chan Run, 1)
	go func() {
		run, err := e.SyncNow(context.Background(), ModeIncremental)
		if err != nil {
			t.Errorf("incremental SyncNow error: %v", err)
		}
		incDone <- run
	}()
	<-incPaused
	incSt := e.Status(context.Background())
	if incSt.Current == nil {
		close(incResume)
		t.Fatalf("expected running incremental status, got %+v", incSt)
	}
	if got := incSt.Current.ItemsRead["songs"]; got != 0 {
		close(incResume)
		t.Fatalf("unchanged incremental pass reported items_read[songs] = %d, want 0", got)
	}
	close(incResume)
	if run := <-incDone; !run.OK {
		t.Fatalf("incremental run failed: %+v", run)
	}
}

type mutableAccounts struct {
	mu   sync.Mutex
	list []domain.Account
}

func (m *mutableAccounts) List(context.Context) ([]domain.Account, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]domain.Account(nil), m.list...), nil
}

// Turning apple_library on for an already-running engine wakes it immediately
// via Set.Refresh instead of waiting up to the 15s schedule tick.
func TestSetRefreshWakesEngineImmediatelyWhenAccountEnabled(t *testing.T) {
	t.Parallel()
	_, apple, store := newEngine(t, "")
	accts := &mutableAccounts{list: []domain.Account{
		{ID: "jp", Region: "jp", Position: 0, Enabled: true, AppleLibrary: false, State: domain.AccountActive},
	}}
	tokens := usertoken.NewReading(func(string) (string, error) { return strings.Repeat("T", 100), nil })
	tokens.SetAccounts([]usertoken.Account{{ID: "jp", Region: "jp", Active: true}})
	set := NewSet(config.NewStore(config.Default()), tokens, apple, store, accts, slog.Default())

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		set.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	// Wait until the engine exists and is parked (disabled).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if st := set.Status(ctx); len(st.Accounts) == 1 && st.Accounts[0].Reason == ReasonDisabled {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Flip AppleLibrary on and notify Set.Refresh: sync must complete quickly
	// (far faster than the 15s ticker).
	accts.mu.Lock()
	accts.list[0].AppleLibrary = true
	accts.mu.Unlock()
	set.Refresh(ctx)

	wakeDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(wakeDeadline) {
		st := set.Status(ctx)
		if len(st.Accounts) == 1 && st.Accounts[0].LastFullSyncAt != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("engine did not sync immediately after Set.Refresh woke it: status=%+v", set.Status(ctx))
}

func TestDisabledStatusSkipsTokenLookup(t *testing.T) {
	t.Parallel()
	e, _, _ := newEngine(t, "")
	e.enabled = func() bool { return false }
	e.tokens = usertoken.NewReading(func(string) (string, error) { t.Error("status fetched a token for disabled sync"); return "", nil })
	if s := e.Status(t.Context()); s.Available || s.Reason != ReasonDisabled {
		t.Fatalf("disabled status = %+v", s)
	}
}

func TestStatusLeavesColdNativeAccountPending(t *testing.T) {
	t.Parallel()
	e, _, _ := newEngine(t, "")
	calls := 0
	e.tokens = usertoken.NewReading(func(string) (string, error) { calls++; return "", nil })
	if st := e.Status(t.Context()); !st.TokenPending || !st.Available {
		t.Errorf("cold status %+v", st)
	}
	if calls != 0 {
		t.Fatalf("status triggered %d token lookups", calls)
	}
}

func TestColdLibraryCanDiscoverReplacementLoginAfterRefusal(t *testing.T) {
	t.Parallel()
	e, apple, _ := newEngine(t, "")
	defer e.tokens.Close()
	value, calls := expiredToken, 0
	e.tokens.UseNative(usertoken.NativeSource{Fetch: func(context.Context, string, bool) (wrapper.TokenReply, error) {
		calls++
		return wrapper.TokenReply{MusicToken: value}, nil
	}})
	apple.err = tokenRefused{}
	if run, err := e.SyncNow(t.Context(), ModeFull); err != nil || run.OK {
		t.Fatalf("refused pass: %v %v", run, err)
	}
	if st := e.Status(t.Context()); st.Reason != ReasonTokenRefused || st.TokenPending || e.due() != "" {
		t.Fatalf("lost refusal for current login: %+v", st)
	}
	value, apple.err = testToken, nil
	e.tokens.RefreshSoon()
	if st := e.Status(t.Context()); !st.TokenPending || !st.Available || calls != 1 {
		t.Fatalf("new login: available=%v pending=%v reason=%q reads=%d", st.Available, st.TokenPending, st.Reason, calls)
	}
	if e.isRefused(expiredToken) || e.due() != ModeFull {
		t.Fatal("previous login still controls this login's schedule")
	}
	if _, err := e.List(t.Context(), Query{Kind: "songs", Sort: "added", Limit: 10}); err != nil || calls != 2 {
		t.Fatalf("cold list: err=%v, reads=%d", err, calls)
	}
	if st := e.Status(t.Context()); !st.Available || st.TokenPending {
		t.Fatalf("replacement token did not restore availability: %+v", st)
	}
}

type delayedStorefront struct {
	Apple
	started, release chan struct{}
}

func (a delayedStorefront) AccountStorefront(ctx context.Context, _ string) (string, error) {
	close(a.started)
	<-a.release
	return "", ctx.Err()
}

func TestDeletedAccountCannotRegainLateSyncMetadata(t *testing.T) {
	t.Parallel()
	e, apple, store := newEngine(t, testToken)
	ctx := t.Context()
	if _, err := store.SyncAccounts(ctx, db.AccountDiscovery{Seen: []db.SeenAccount{{ID: e.account, Region: "jp"}}, Complete: true}); err != nil {
		t.Fatal(err)
	}
	api := delayedStorefront{Apple: apple, started: make(chan struct{}), release: make(chan struct{})}
	e.apple = api
	done := make(chan error, 1)
	go func() { _, err := e.SyncNow(ctx, ModeFull); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("sync did not start: %v", err)
	case <-api.started:
	}
	if err := e.tokens.Forget(e.account); err != nil {
		t.Error(err)
	}
	if err := store.DeleteAccount(ctx, e.account); err != nil {
		t.Error(err)
	}
	close(api.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if raw, err := store.AppleLibraryMeta(ctx, e.account, metaLastRun); err != nil || raw != "" {
		t.Fatalf("late sync restored metadata after deletion: present=%t err=%v", raw != "", err)
	}
	if e.Running() != "" {
		t.Fatal("retired pass left the engine busy")
	}
}

func TestCanceledSyncKeepsDiagnosticsForCurrentLogin(t *testing.T) {
	t.Parallel()
	e, apple, store := newEngine(t, testToken)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	api := delayedStorefront{Apple: apple, started: make(chan struct{}), release: make(chan struct{})}
	e.apple = api
	done := make(chan error, 1)
	go func() { _, err := e.SyncNow(ctx, ModeFull); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("sync did not start: %v", err)
	case <-api.started:
	}
	cancel()
	close(api.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if raw, err := store.AppleLibraryMeta(t.Context(), e.account, metaLastRun); err != nil || !strings.Contains(raw, context.Canceled.Error()) {
		t.Fatalf("missing cancellation diagnostics: %q %v", raw, err)
	}
}

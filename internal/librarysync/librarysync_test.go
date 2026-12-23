package librarysync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/jobs"
	"amdl/internal/usertoken"
)

// fakeLibrary serves a fixed newest-first song list, counting requests so tests
// can assert the request budget as well as the behaviour.
type fakeLibrary struct {
	songs      []applemusic.LibrarySong
	pageCalls  int
	beforePage func(int)
	lastToken  string
	catalog    map[string]string // library album id -> catalog URL; missing = no counterpart
	failURL    map[string]bool
	// clientErrorURL fails these lookups with a non-retryable client error.
	clientErrorURL map[string]bool
	// onResolve, when set, runs at the start of every LibraryAlbumCatalogURL
	// call, i.e. in the middle of a pass.
	onResolve func()
	// pageErr, when set, fails every page request.
	pageErr error
}

func (f *fakeLibrary) LibrarySongsNewestFirst(_ context.Context, token string, offset, limit int) ([]applemusic.LibrarySong, bool, error) {
	if token == "" {
		return nil, false, fmt.Errorf("missing token")
	}
	f.pageCalls++
	if f.beforePage != nil {
		f.beforePage(f.pageCalls)
	}
	f.lastToken = token
	if f.pageErr != nil {
		return nil, false, f.pageErr
	}
	if offset >= len(f.songs) {
		return nil, false, nil
	}
	end := offset + limit
	if end > len(f.songs) {
		end = len(f.songs)
	}
	return f.songs[offset:end], end < len(f.songs), nil
}

func (f *fakeLibrary) LibraryAlbumCatalogURL(_ context.Context, _ string, libraryAlbumID string) (string, bool, error) {
	if f.onResolve != nil {
		f.onResolve()
	}
	if f.failURL[libraryAlbumID] {
		return "", false, fmt.Errorf("catalog request failed: 503 Service Unavailable")
	}
	if f.clientErrorURL[libraryAlbumID] {
		return "", false, clientError("catalog request failed: 403 Forbidden")
	}
	url, ok := f.catalog[libraryAlbumID]
	return url, ok, nil
}

type fakeStore struct {
	anchor []domain.LibraryAnchorEntry
	writes int
}

func (s *fakeStore) LoadLibrarySyncAnchor(context.Context, string) ([]domain.LibraryAnchorEntry, error) {
	return s.anchor, nil
}

func (s *fakeStore) ReplaceLibrarySyncAnchor(_ context.Context, _ string, entries []domain.LibraryAnchorEntry) error {
	s.anchor = append([]domain.LibraryAnchorEntry(nil), entries...)
	s.writes++
	return nil
}

func (s *fakeStore) ClearLibrarySyncAnchor(context.Context, string) (int64, error) {
	n := int64(len(s.anchor))
	s.anchor = nil
	return n, nil
}

type fakeSubmitter struct {
	batches     [][]string
	storefronts []string
	// outcomes answers the listed album ids with this outcome instead of
	// jobs.AddQueued.
	outcomes map[string]jobs.AddOutcome
	// failAt makes the add fail at this album id, leaving it and the ones
	// after it unadded.
	failAt string
}

func (f *fakeSubmitter) AddAlbums(_ context.Context, source domain.RecordSource, storefront string, ids []string) (map[string]jobs.AddOutcome, error) {
	f.storefronts = append(f.storefronts, storefront)
	if source != domain.SourceLibrarySync {
		return nil, fmt.Errorf("source = %q, want library_sync", source)
	}
	f.batches = append(f.batches, append([]string(nil), ids...))
	out := map[string]jobs.AddOutcome{}
	for _, id := range ids {
		if id == f.failAt {
			return out, errors.New("disk I/O error")
		}
		outcome, ok := f.outcomes[id]
		if !ok {
			outcome = jobs.AddQueued
		}
		out[id] = outcome
	}
	return out, nil
}

// library builds n songs, newest first, each on its own album unless albumOf
// maps it elsewhere.
func library(n int, albumOf map[int]string) ([]applemusic.LibrarySong, map[string]string) {
	songs := make([]applemusic.LibrarySong, 0, n)
	catalog := map[string]string{}
	for i := 0; i < n; i++ {
		album := fmt.Sprintf("l.album%d", i)
		if mapped, ok := albumOf[i]; ok {
			album = mapped
		}
		songs = append(songs, applemusic.LibrarySong{
			ID:             fmt.Sprintf("i.song%d", i),
			CatalogID:      fmt.Sprintf("%d", 1000+i),
			Name:           fmt.Sprintf("song %d", i),
			LibraryAlbumID: album,
			AlbumName:      album,
		})
		catalog[album] = "https://music.apple.com/cn/album/x/" + album
	}
	return songs, catalog
}

func newWatcher(t *testing.T, lib *fakeLibrary, store *fakeStore, jobs *fakeSubmitter, mutate func(*config.Config)) *Watcher {
	t.Helper()
	cfg := config.Default()
	cfg.LibrarySync.Enabled = true
	if mutate != nil {
		mutate(&cfg)
	}
	tokens := usertoken.NewReading(func(string) (string, error) { return strings.Repeat("t", 32), nil })
	return New(config.NewStore(cfg), tokens, nil, lib, store, jobs, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// A first pass records where the library stands and submits nothing: whatever
// was already there when the feature was switched on is not "new".
func TestFirstPassAnchorsWithoutSubmitting(t *testing.T) {
	t.Parallel()
	songs, catalog := library(80, nil)
	lib := &fakeLibrary{songs: songs, catalog: catalog}
	store := &fakeStore{}
	jobs := &fakeSubmitter{}
	newWatcher(t, lib, store, jobs, nil).RunOnce(context.Background(), testAccount)

	if len(jobs.batches) != 0 {
		t.Fatalf("first pass submitted %v, want nothing", jobs.batches)
	}
	if len(store.anchor) != anchorSize {
		t.Fatalf("anchor size = %d, want %d", len(store.anchor), anchorSize)
	}
	if store.anchor[0].SongID != "i.song0" {
		t.Fatalf("anchor head = %q, want the newest song", store.anchor[0].SongID)
	}
	if lib.pageCalls != 1 {
		t.Fatalf("first pass used %d requests, want 1", lib.pageCalls)
	}
}

// The steady state: nothing added, nothing submitted, one request.
// Also covers the regression where songs past the anchor window (within
// anchorSize+margin) must not be treated as new.
func TestQuietPassSubmitsNothing(t *testing.T) {
	t.Parallel()
	songs, catalog := library(200, nil)
	lib := &fakeLibrary{songs: songs, catalog: catalog}
	store := &fakeStore{anchor: toEntries(songs[:anchorSize])}
	jobs := &fakeSubmitter{}
	newWatcher(t, lib, store, jobs, nil).RunOnce(context.Background(), testAccount)

	if len(jobs.batches) != 0 {
		t.Fatalf("quiet pass submitted %v, want nothing", jobs.batches)
	}
	if lib.pageCalls != 1 {
		t.Fatalf("quiet pass used %d requests, want 1", lib.pageCalls)
	}
}

// Newly added songs submit their albums, and several new songs on one album
// collapse into a single job.
func TestNewSongsSubmitDedupedAlbums(t *testing.T) {
	t.Parallel()
	// Songs 0 and 1 share an album; song 2 has its own. All three are newer
	// than the anchor, which starts at song 3.
	songs, catalog := library(200, map[int]string{0: "l.shared", 1: "l.shared"})
	lib := &fakeLibrary{songs: songs, catalog: catalog}
	store := &fakeStore{anchor: toEntries(songs[3 : 3+anchorSize])}
	jobs := &fakeSubmitter{}
	newWatcher(t, lib, store, jobs, nil).RunOnce(context.Background(), testAccount)

	if len(jobs.batches) != 1 {
		t.Fatalf("batches = %v, want exactly one", jobs.batches)
	}
	got := jobs.batches[0]
	if len(got) != 2 {
		t.Fatalf("submitted %v, want 2 albums (l.shared collapsed, l.album2)", got)
	}
	if got[0] != "l.shared" || got[1] != "l.album2" {
		t.Fatalf("submitted %v, want shared album first then album2", got)
	}
	if store.anchor[0].SongID != "i.song0" {
		t.Fatalf("anchor was not advanced: head = %q", store.anchor[0].SongID)
	}
}

// A library album with no catalog counterpart (personal upload, withdrawn in
// this storefront) is skipped without taking the rest of the pass with it.
func TestAlbumWithoutCatalogCounterpartIsSkipped(t *testing.T) {
	t.Parallel()
	songs, catalog := library(200, nil)
	delete(catalog, "l.album0") // song 0 resolves to nothing
	lib := &fakeLibrary{songs: songs, catalog: catalog}
	store := &fakeStore{anchor: toEntries(songs[2 : 2+anchorSize])}
	jobs := &fakeSubmitter{}
	w := newWatcher(t, lib, store, jobs, nil)
	w.RunOnce(context.Background(), testAccount)

	if len(jobs.batches) != 1 || len(jobs.batches[0]) != 1 {
		t.Fatalf("batches = %v, want just the resolvable album", jobs.batches)
	}
	if jobs.batches[0][0] != "l.album1" {
		t.Fatalf("submitted %v, want album1", jobs.batches[0])
	}
	// No counterpart is a property of the album, not a failure: the anchor
	// moves past it and the pass is clean.
	if store.anchor[0].SongID != "i.song0" {
		t.Fatalf("anchor head = %q, want it advanced past the skipped album", store.anchor[0].SongID)
	}
	if status := w.statusOf(t); status.LastError != "" {
		t.Fatalf("last_error = %q, want a clean pass", status.LastError)
	}
}

// When the oldest remembered song is gone from the library there is no boundary
// to measure against. Submitting the whole scan would queue hundreds of albums,
// so the pass re-anchors and submits nothing.
func TestMissingAnchorReanchorsWithoutSubmitting(t *testing.T) {
	t.Parallel()
	songs, catalog := library(120, nil)
	lib := &fakeLibrary{songs: songs, catalog: catalog}
	store := &fakeStore{anchor: []domain.LibraryAnchorEntry{{SongID: "i.deleted"}}}
	jobs := &fakeSubmitter{}
	newWatcher(t, lib, store, jobs, nil).RunOnce(context.Background(), testAccount)

	if len(jobs.batches) != 0 {
		t.Fatalf("submitted %v after losing the anchor, want nothing", jobs.batches)
	}
	if len(store.anchor) != anchorSize || store.anchor[0].SongID != "i.song0" {
		t.Fatalf("anchor not re-established: %d entries, head %v", len(store.anchor), store.anchor)
	}
}

// Without a token from the wrapper (whether no provider is wired or the
// wrapper returns empty), a personal library is unreadable, so the watcher
// stays idle rather than failing a request every tick.
func TestIdleWithoutMediaUserToken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		tokens *usertoken.Provider
	}{
		{"nil provider", nil},
		{"empty wrapper token", usertoken.NewReading(func(string) (string, error) { return "", nil })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			songs, catalog := library(80, nil)
			lib := &fakeLibrary{songs: songs, catalog: catalog}
			cfg := config.Default()
			cfg.LibrarySync.Enabled = true
			w := New(config.NewStore(cfg), tc.tokens, nil, lib, &fakeStore{}, &fakeSubmitter{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
			w.RunOnce(context.Background(), testAccount)

			if lib.pageCalls != 0 {
				t.Fatalf("made %d Apple requests without a token, want 0", lib.pageCalls)
			}
			if status := w.statusOf(t); status.LastError != IdleNoToken {
				t.Fatalf("last_error = %q, want %q", status.LastError, IdleNoToken)
			}
		})
	}
}

// The wrapper's token is what the library is read with.
func TestWrapperTokenRunsAPass(t *testing.T) {
	t.Parallel()
	songs, catalog := library(80, nil)
	lib := &fakeLibrary{songs: songs, catalog: catalog}
	cfg := config.Default()
	cfg.LibrarySync.Enabled = true
	wrapperToken := strings.Repeat("W", 200)
	tokens := usertoken.NewReading(func(string) (string, error) { return wrapperToken, nil })
	w := New(config.NewStore(cfg), tokens, nil, lib, &fakeStore{}, &fakeSubmitter{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.RunOnce(context.Background(), testAccount)

	if lib.pageCalls == 0 {
		t.Fatal("the watcher stayed idle although the wrapper has a token")
	}
	if lib.lastToken != wrapperToken {
		t.Fatalf("library read with a %d-byte token, want the wrapper's", len(lib.lastToken))
	}
	if status := w.statusOf(t); status.LastError != "" {
		t.Fatalf("last_error = %q, want none", status.LastError)
	}
}

// Reset forgets the watermark; the following pass re-anchors and submits
// nothing, so resetting cannot stampede the download queue.
func TestResetAnchorThenReanchorSubmitsNothing(t *testing.T) {
	t.Parallel()
	songs, catalog := library(200, nil)
	lib := &fakeLibrary{songs: songs, catalog: catalog}
	store := &fakeStore{anchor: toEntries(songs[:anchorSize])}
	jobs := &fakeSubmitter{}
	w := newWatcher(t, lib, store, jobs, nil)

	cleared, err := w.ResetAnchor(context.Background(), testAccount)
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	if cleared != int64(anchorSize) {
		t.Fatalf("cleared = %d, want %d", cleared, anchorSize)
	}
	w.RunOnce(context.Background(), testAccount)
	if len(jobs.batches) != 0 {
		t.Fatalf("reset then pass submitted %v, want nothing", jobs.batches)
	}
	if len(store.anchor) != anchorSize {
		t.Fatalf("anchor not re-established after reset: %d", len(store.anchor))
	}
}

// A burst larger than the margin still resolves, by reading further rather than
// mistaking the overflow for the boundary.
func TestLargeBurstPagesBeyondTheMargin(t *testing.T) {
	t.Parallel()
	songs, catalog := library(300, nil)
	lib := &fakeLibrary{songs: songs, catalog: catalog}
	// Anchor starts 60 songs down: more new songs than margin (25) allows in
	// the first request.
	store := &fakeStore{anchor: toEntries(songs[60 : 60+anchorSize])}
	jobs := &fakeSubmitter{}
	newWatcher(t, lib, store, jobs, nil).RunOnce(context.Background(), testAccount)

	if len(jobs.batches) != 1 || len(jobs.batches[0]) != 60 {
		count := 0
		if len(jobs.batches) > 0 {
			count = len(jobs.batches[0])
		}
		t.Fatalf("submitted %d albums, want 60", count)
	}
	if lib.pageCalls < 2 {
		t.Fatalf("used %d requests, want more than one for a burst past the margin", lib.pageCalls)
	}
}

// A reset that lands while a pass is between reading the library and saving its
// anchor must win: the pass may still submit what it found, but it must not
// write its anchor back over the reset.
func TestResetDuringPassIsNotUndone(t *testing.T) {
	t.Parallel()
	songs, catalog := library(200, nil)
	lib := &fakeLibrary{songs: songs, catalog: catalog}
	store := &fakeStore{anchor: toEntries(songs[1 : 1+anchorSize])}
	jobs := &fakeSubmitter{}
	w := newWatcher(t, lib, store, jobs, nil)
	resets := 0
	lib.onResolve = func() {
		if resets == 0 {
			resets++
			if _, err := w.ResetAnchor(context.Background(), testAccount); err != nil {
				t.Errorf("reset: %v", err)
			}
		}
	}

	w.RunOnce(context.Background(), testAccount)

	if resets != 1 {
		t.Fatalf("reset ran %d times, want once mid-pass", resets)
	}
	if store.writes != 0 || len(store.anchor) != 0 {
		t.Fatalf("pass rewrote the anchor after a reset: %d writes, %d entries", store.writes, len(store.anchor))
	}
	if status := w.statusOf(t); status.AnchorSize != 0 || status.LastError != "" {
		t.Fatalf("status = %+v, want an empty anchor and no error", status)
	}

	// The next pass re-anchors from scratch and submits nothing new.
	w.RunOnce(context.Background(), testAccount)
	if len(store.anchor) != anchorSize || len(jobs.batches) != 1 {
		t.Fatalf("after reset: anchor %d entries, batches %v; want a fresh anchor and no new submission", len(store.anchor), jobs.batches)
	}
}

// A reset during a pass that also failed to submit an album still wins: the
// reset forgets those albums along with the rest of the history, so the pass
// reports no retry and leaves the anchor empty.
func TestResetDuringFailingPassForgetsPendingAlbums(t *testing.T) {
	t.Parallel()
	songs, catalog := library(200, nil)
	lib := &fakeLibrary{songs: songs, catalog: catalog, failURL: map[string]bool{"l.album0": true}}
	store := &fakeStore{anchor: toEntries(songs[1 : 1+anchorSize])}
	jobs := &fakeSubmitter{}
	w := newWatcher(t, lib, store, jobs, nil)
	lib.onResolve = func() {
		lib.onResolve = nil
		if _, err := w.ResetAnchor(context.Background(), testAccount); err != nil {
			t.Errorf("reset: %v", err)
		}
	}

	w.RunOnce(context.Background(), testAccount)

	if store.writes != 0 || len(store.anchor) != 0 {
		t.Fatalf("anchor after reset = %d entries in %d writes, want it left empty", len(store.anchor), store.writes)
	}
	if status := w.statusOf(t); status.LastError != "" || status.AnchorSize != 0 {
		t.Fatalf("status = %+v, want no retry error and an empty anchor", status)
	}
}

// blockingLibrary holds the first page read until its context ends.
type blockingLibrary struct {
	fakeLibrary
	entered chan struct{}
	exited  chan struct{}
}

func (b *blockingLibrary) LibrarySongsNewestFirst(ctx context.Context, _ string, _, _ int) ([]applemusic.LibrarySong, bool, error) {
	close(b.entered)
	<-ctx.Done()
	close(b.exited)
	return nil, false, ctx.Err()
}

// Run returns once its context ends and the pass in flight has stopped, so
// shutdown can wait for it before closing the store the pass writes to.
func TestRunReturnsAfterCancelAndInFlightPass(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		lib := &blockingLibrary{entered: make(chan struct{}), exited: make(chan struct{})}
		cfg := config.Default()
		cfg.LibrarySync.Enabled = true
		tokens := usertoken.NewReading(func(string) (string, error) { return strings.Repeat("t", 32), nil })
		w := New(config.NewStore(cfg), tokens, nil, lib, &fakeStore{}, &fakeSubmitter{}, slog.New(slog.NewTextHandler(io.Discard, nil)))

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			w.Run(ctx)
			close(done)
		}()
		// The first pass starts on the first tick.
		time.Sleep(pollTick)
		synctest.Wait()
		if !isClosed(lib.entered) {
			t.Fatal("no pass started on the first tick")
		}
		cancel()
		<-done
		if !isClosed(lib.exited) {
			t.Fatal("Run returned while a pass was still in flight")
		}
	})
}

// A tick without a token does not start the interval: once a wrapper login
// supplies one, the first pass runs on the next tick, not 15 minutes later.
func TestRunPassesOnceATokenAppears(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		lib := &blockingLibrary{entered: make(chan struct{}), exited: make(chan struct{})}
		cfg := config.Default()
		cfg.LibrarySync.Enabled = true
		var loggedIn atomic.Bool
		tokens := usertoken.NewReading(func(string) (string, error) {
			if loggedIn.Load() {
				return strings.Repeat("W", 200), nil
			}
			return "", nil
		})
		w := New(config.NewStore(cfg), tokens, nil, lib, &fakeStore{}, &fakeSubmitter{}, slog.New(slog.NewTextHandler(io.Discard, nil)))

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			w.Run(ctx)
			close(done)
		}()
		time.Sleep(pollTick)
		synctest.Wait()
		if status := w.statusOf(t); status.LastError != IdleNoToken {
			t.Fatalf("last_error = %q before the login, want %q", status.LastError, IdleNoToken)
		}
		loggedIn.Store(true)
		time.Sleep(pollTick)
		synctest.Wait()
		if !isClosed(lib.entered) {
			t.Fatal("no pass on the first tick after the token appeared")
		}
		cancel()
		<-done
	})
}

func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// testAccount is the account a watcher without Accounts watches: the token
// provider's default.
const testAccount = "wrapper"

// statusOf is the test account's entry of Status.
func (w *Watcher) statusOf(t *testing.T) AccountStatus {
	t.Helper()
	st, err := w.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range st.Accounts {
		if a.AccountID == testAccount {
			return a
		}
	}
	return AccountStatus{AccountID: testAccount}
}

// refusedToken is Apple refusing the media-user-token (applemusic.IsUserTokenRejected).
type refusedToken struct{}

func (refusedToken) Error() string           { return "401 Unauthorized" }
func (refusedToken) UserTokenRejected() bool { return true }

// A pass Apple refuses marks the given token it used as refused.
func TestRefusedPassMarksTheGivenToken(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.LibrarySync.Enabled = true
	tokens := usertoken.NewReading(func(string) (string, error) { return "", nil })
	if err := tokens.LoadManual(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := tokens.SetManual(testAccount, strings.Repeat("G", 100), usertoken.ManualFallback); err != nil {
		t.Fatal(err)
	}
	lib := &fakeLibrary{pageErr: refusedToken{}}
	w := New(config.NewStore(cfg), tokens, nil, lib, &fakeStore{}, &fakeSubmitter{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.RunOnce(context.Background(), testAccount)
	if m, _ := tokens.ManualFor(testAccount); !m.Rejected {
		t.Fatal("the given token Apple refused is not marked")
	}
}

// Status reports the persisted anchor size on cold start before any poll runs,
// and drops to 0 after ResetAnchor so clients detect stale anchors across restarts.
func TestStatusLoadsPersistedAnchorSizeBeforeFirstPoll(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.LibrarySync.Enabled = false
	store := &fakeStore{
		anchor: []domain.LibraryAnchorEntry{
			{SongID: "i.1", Name: "One"},
			{SongID: "i.2", Name: "Two"},
			{SongID: "i.3", Name: "Three"},
		},
	}
	w := New(config.NewStore(cfg), nil, nil, &fakeLibrary{}, store, &fakeSubmitter{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if st := w.statusOf(t); st.AnchorSize != 3 {
		t.Fatalf("cold-start Status AnchorSize = %d, want 3", st.AnchorSize)
	}
	if _, err := w.ResetAnchor(context.Background(), testAccount); err != nil {
		t.Fatal(err)
	}
	if st := w.statusOf(t); st.AnchorSize != 0 {
		t.Fatalf("post-reset Status AnchorSize = %d, want 0", st.AnchorSize)
	}
}

// An insertion between pages can repeat the last song and shift the offset.
func TestUnstablePassKeepsAnchorAndSubmitsNothing(t *testing.T) {
	t.Parallel()
	songs, catalog := library(300, nil)
	store := &fakeStore{anchor: toEntries(songs[60 : 60+anchorSize])}
	songs[anchorSize+margin] = songs[anchorSize+margin-1]
	lib := &fakeLibrary{songs: songs, catalog: catalog}
	jobs := &fakeSubmitter{}
	w := newWatcher(t, lib, store, jobs, nil)
	w.RunOnce(t.Context(), testAccount)
	if store.writes != 0 || len(jobs.batches) != 0 || w.statusOf(t).LastError == "" {
		t.Fatalf("unstable pass wrote %d anchors, submitted %v, status %+v", store.writes, jobs.batches, w.statusOf(t))
	}
}

// A deletion on an earlier page must not hide the last new album forever.
func TestDeletionWhilePagingRetainsCheckpointForRetry(t *testing.T) {
	t.Parallel()
	const added = anchorSize + margin + 1
	songs, catalog := library(200, nil)
	lib := &fakeLibrary{songs: songs, catalog: catalog}
	lib.beforePage = func(page int) {
		if page == 2 {
			lib.songs = lib.songs[1:]
		}
	}
	store := &fakeStore{anchor: toEntries(songs[added : added+anchorSize])}
	jobs := &fakeSubmitter{}
	w := newWatcher(t, lib, store, jobs, nil)
	w.RunOnce(t.Context(), testAccount)
	if store.writes != 0 || len(jobs.batches) != 0 || w.statusOf(t).LastError == "" {
		t.Fatalf("unstable scan wrote %d and enqueued %d batches", store.writes, len(jobs.batches))
	}
	w.RunOnce(t.Context(), testAccount)
	if store.writes != 1 || len(jobs.batches) != 1 || len(jobs.batches[0]) != added-1 {
		t.Fatalf("retry missed an album: %d writes, %v", store.writes, jobs.batches)
	}
}

func TestTickAcquiresOneCredentialPerPass(t *testing.T) {
	t.Parallel()
	lib := &fakeLibrary{}
	w := newWatcher(t, lib, &fakeStore{}, &fakeSubmitter{}, nil)
	var reads int
	w.tokens = usertoken.NewReading(func(string) (string, error) { reads++; return strings.Repeat("A", 32), nil })
	w.tick(t.Context())
	if reads != 1 || lib.pageCalls != 1 {
		t.Fatalf("credential reads=%d library pages=%d", reads, lib.pageCalls)
	}
}

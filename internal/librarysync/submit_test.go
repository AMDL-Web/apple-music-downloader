package librarysync

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"amdl/internal/jobs"
	"amdl/internal/usertoken"
)

// clientError carries applemusic's NonRetryable marker, like a 4xx catalog
// response other than 408 and 429.
type clientError string

func (e clientError) Error() string { return string(e) }

func (clientError) NonRetryable() bool { return true }

// A transient failure to resolve one new album (Apple 5xx, network) must not
// lose it: the anchor stays where it was, the pass reports the failure, and the
// next pass submits the album once Apple answers.
func TestTransientResolveFailureKeepsAnchorAndRetries(t *testing.T) {
	t.Parallel()
	songs, catalog := library(200, nil)
	lib := &fakeLibrary{songs: songs, catalog: catalog, failURL: map[string]bool{"l.album1": true}}
	initial := toEntries(songs[2 : 2+anchorSize])
	store := &fakeStore{anchor: initial}
	jobs := &fakeSubmitter{}
	w := newWatcher(t, lib, store, jobs, nil)

	w.RunOnce(context.Background(), testAccount)

	if len(jobs.batches) != 1 || len(jobs.batches[0]) != 1 || jobs.batches[0][0] != "l.album0" {
		t.Fatalf("batches = %v, want only album0 submitted while album1 fails", jobs.batches)
	}
	if store.writes != 0 || !reflect.DeepEqual(store.anchor, initial) {
		t.Fatalf("anchor rewritten (%d writes, head %q) although album1 was not submitted", store.writes, store.anchor[0].SongID)
	}
	status := w.statusOf(t)
	if !strings.Contains(status.LastError, "l.album1") || status.LastSubmitted != 1 {
		t.Fatalf("status = %+v, want last_error naming l.album1 and last_submitted 1", status)
	}

	lib.failURL = nil
	w.RunOnce(context.Background(), testAccount)

	if len(jobs.batches) != 2 || !slices.Contains(jobs.batches[1], "l.album1") {
		t.Fatalf("second pass batches = %v, want album1 submitted", jobs.batches)
	}
	if store.anchor[0].SongID != "i.song0" {
		t.Fatalf("anchor head = %q after a clean pass, want i.song0", store.anchor[0].SongID)
	}
	if status := w.statusOf(t); status.LastError != "" {
		t.Fatalf("last_error = %q after a clean pass, want empty", status.LastError)
	}
}

// An album whose lookup keeps failing with a client error pins the anchor for
// maxClientErrorPasses passes, then is skipped so later additions stop being
// resubmitted every pass. A transient error never gives up.
func TestPersistentClientErrorIsSkippedAfterBoundedPasses(t *testing.T) {
	t.Parallel()
	songs, catalog := library(200, nil)
	lib := &fakeLibrary{songs: songs, catalog: catalog, clientErrorURL: map[string]bool{"l.album1": true}, failURL: map[string]bool{"l.album0": true}}
	initial := toEntries(songs[2 : 2+anchorSize])
	store := &fakeStore{anchor: initial}
	jobs := &fakeSubmitter{}
	w := newWatcher(t, lib, store, jobs, nil)

	for pass := 1; pass < maxClientErrorPasses; pass++ {
		w.RunOnce(context.Background(), testAccount)
		if store.writes != 0 {
			t.Fatalf("pass %d rewrote the anchor while album1 is still pending", pass)
		}
	}
	w.RunOnce(context.Background(), testAccount)
	if store.writes != 0 {
		t.Fatal("anchor rewritten while album0 (transient) is still pending")
	}
	if status := w.statusOf(t); strings.Contains(status.LastError, "l.album1") || !strings.Contains(status.LastError, "l.album0") {
		t.Fatalf("last_error = %q after %d passes, want album1 given up and album0 still pending", status.LastError, maxClientErrorPasses)
	}

	lib.failURL = nil
	w.RunOnce(context.Background(), testAccount)
	if store.writes != 1 || store.anchor[0].SongID != "i.song0" {
		t.Fatalf("anchor writes = %d head = %q, want the anchor advanced once album0 resolves", store.writes, store.anchor[0].SongID)
	}
	last := jobs.batches[len(jobs.batches)-1]
	if !slices.Contains(last, "l.album0") || slices.Contains(last, "l.album1") {
		t.Fatalf("last batch = %v, want album0 and not album1", last)
	}
}

// A client error that clears before the limit resets the count: the album is
// submitted, not skipped.
func TestClientErrorThatClearsIsSubmitted(t *testing.T) {
	t.Parallel()
	songs, catalog := library(200, nil)
	lib := &fakeLibrary{songs: songs, catalog: catalog, clientErrorURL: map[string]bool{"l.album1": true}}
	store := &fakeStore{anchor: toEntries(songs[2 : 2+anchorSize])}
	jobs := &fakeSubmitter{}
	w := newWatcher(t, lib, store, jobs, nil)

	for pass := 1; pass < maxClientErrorPasses; pass++ {
		w.RunOnce(context.Background(), testAccount)
	}
	lib.clientErrorURL = nil
	w.RunOnce(context.Background(), testAccount)
	if last := jobs.batches[len(jobs.batches)-1]; !slices.Contains(last, "l.album1") {
		t.Fatalf("last batch = %v, want album1 submitted once its lookup works", last)
	}
	if store.anchor[0].SongID != "i.song0" {
		t.Fatalf("anchor head = %q, want i.song0 after a clean pass", store.anchor[0].SongID)
	}
}

// The count is for passes in a row: a transient error or a working lookup in
// between starts it again, so the album stays pending instead of being skipped.
func TestClientErrorCountResetsBetweenPasses(t *testing.T) {
	t.Parallel()
	for _, interruption := range []string{"transient error", "working lookup"} {
		t.Run(interruption, func(t *testing.T) {
			songs, catalog := library(200, nil)
			// album0 keeps failing transiently, so the anchor never moves and
			// album1 comes back on every pass.
			lib := &fakeLibrary{songs: songs, catalog: catalog, failURL: map[string]bool{"l.album0": true}, clientErrorURL: map[string]bool{"l.album1": true}}
			store := &fakeStore{anchor: toEntries(songs[2 : 2+anchorSize])}
			w := newWatcher(t, lib, store, &fakeSubmitter{}, nil)

			for pass := 1; pass < maxClientErrorPasses; pass++ {
				w.RunOnce(context.Background(), testAccount)
			}
			lib.clientErrorURL = nil
			if interruption == "transient error" {
				lib.failURL["l.album1"] = true
			}
			w.RunOnce(context.Background(), testAccount)
			delete(lib.failURL, "l.album1")
			lib.clientErrorURL = map[string]bool{"l.album1": true}
			for pass := 1; pass < maxClientErrorPasses; pass++ {
				w.RunOnce(context.Background(), testAccount)
			}
			if status := w.statusOf(t); !strings.Contains(status.LastError, "l.album1") || store.writes != 0 {
				t.Fatalf("last_error = %q, anchor writes = %d; want album1 still pending after a broken run of client errors", status.LastError, store.writes)
			}
		})
	}
}

// An album the store failed to add stays for the next pass; one added, already
// queued, needing no run or removed from amdl is done.
func TestAddOutcomeKeepsAnchorOnlyWhenTheAddFailed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		outcome      jobs.AddOutcome
		fail         bool
		wantAdvanced bool
	}{
		{name: "store failure", fail: true, wantAdvanced: false},
		{name: "queued", outcome: jobs.AddQueued, wantAdvanced: true},
		{name: "already downloading", outcome: jobs.AddActive, wantAdvanced: true},
		{name: "nothing to download", outcome: jobs.AddRecorded, wantAdvanced: true},
		{name: "removed from amdl", outcome: jobs.AddTombstoned, wantAdvanced: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			songs, catalog := library(200, nil)
			lib := &fakeLibrary{songs: songs, catalog: catalog}
			initial := toEntries(songs[1 : 1+anchorSize])
			store := &fakeStore{anchor: initial}
			submitter := &fakeSubmitter{outcomes: map[string]jobs.AddOutcome{"l.album0": tt.outcome}}
			if tt.fail {
				submitter.failAt = "l.album0"
			}
			w := newWatcher(t, lib, store, submitter, nil)

			w.RunOnce(context.Background(), testAccount)

			if len(submitter.batches) != 1 {
				t.Fatalf("batches = %v, want one add", submitter.batches)
			}
			advanced := store.anchor[0].SongID == "i.song0"
			if advanced != tt.wantAdvanced {
				t.Fatalf("anchor advanced = %v (head %q), want %v", advanced, store.anchor[0].SongID, tt.wantAdvanced)
			}
			lastError := w.statusOf(t).LastError
			if tt.wantAdvanced && lastError != "" {
				t.Fatalf("last_error = %q, want a clean pass", lastError)
			}
			if !tt.wantAdvanced && !strings.Contains(lastError, "l.album0") {
				t.Fatalf("last_error = %q, want it to name the album not added", lastError)
			}
		})
	}
}

type batchFakeLibrary struct {
	*fakeLibrary
	batchCalls  int
	singleCalls []string
	omitFromBat map[string]bool
}

func (b *batchFakeLibrary) LibraryAlbumsCatalogURLs(_ context.Context, _ string, ids []string) (map[string]string, error) {
	b.batchCalls++
	out := make(map[string]string, len(ids))
	for _, id := range ids {
		if b.omitFromBat[id] {
			continue
		}
		out[id] = b.catalog[id]
	}
	return out, nil
}

func (b *batchFakeLibrary) LibraryAlbumCatalogURL(ctx context.Context, token, id string) (string, bool, error) {
	b.singleCalls = append(b.singleCalls, id)
	return b.fakeLibrary.LibraryAlbumCatalogURL(ctx, token, id)
}

func TestSubmitAlbumsUsesBatchLookupWithSingleFallback(t *testing.T) {
	t.Parallel()
	songs, catalog := library(200, nil)
	// l.album2 has no catalog counterpart (empty string in batch).
	delete(catalog, "l.album2")
	lib := &batchFakeLibrary{
		fakeLibrary: &fakeLibrary{songs: songs, catalog: catalog},
		omitFromBat: map[string]bool{"l.album1": true},
	}
	// 3 new albums: l.album0 (batched), l.album1 (omitted -> single fallback), l.album2 (batched empty -> skipped).
	store := &fakeStore{anchor: toEntries(songs[3 : 3+anchorSize])}
	submitter := &fakeSubmitter{}
	w := newWatcher(t, lib.fakeLibrary, store, submitter, nil)
	w.library = lib

	w.RunOnce(context.Background(), testAccount)

	if lib.batchCalls != 1 {
		t.Fatalf("batch calls = %d, want 1", lib.batchCalls)
	}
	if !slices.Equal(lib.singleCalls, []string{"l.album1"}) {
		t.Fatalf("single fallback calls = %v, want only omitted [l.album1]", lib.singleCalls)
	}
	if len(submitter.batches) != 1 || !slices.Equal(submitter.batches[0], []string{"l.album0", "l.album1"}) {
		t.Fatalf("submitted batches = %v, want [[l.album0 l.album1]]", submitter.batches)
	}
	if store.anchor[0].SongID != "i.song0" {
		t.Fatalf("anchor head = %q, want i.song0", store.anchor[0].SongID)
	}
}

type albumRefusal struct{ refusedToken }

func (albumRefusal) NonRetryable() bool { return true }

type albumCooldown struct{}

func (albumCooldown) Error() string             { return "slow down" }
func (albumCooldown) RateLimited() bool         { return true }
func (albumCooldown) RetryDelay() time.Duration { return time.Minute }

type refusingAlbumLibrary struct {
	*fakeLibrary
	batch   bool
	failure error
	singles int
}

func (f *refusingAlbumLibrary) LibraryAlbumsCatalogURLs(context.Context, string, []string) (map[string]string, error) {
	if f.batch {
		return nil, f.failure
	}
	return map[string]string{}, nil
}
func (f *refusingAlbumLibrary) LibraryAlbumCatalogURL(context.Context, string, string) (string, bool, error) {
	f.singles++
	return "", false, f.failure
}

func TestAlbumMappingFailureStopsThePassWithoutConsumingAdditions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		batch    bool
		err      error
		rejected bool
	}{
		{"batch refusal", true, albumRefusal{}, true},
		{"single refusal", false, albumRefusal{}, true},
		{"rate limit", true, albumCooldown{}, false},
		{"cancellation", false, context.Canceled, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			songs, catalog := library(200, nil)
			lib := &refusingAlbumLibrary{fakeLibrary: &fakeLibrary{songs: songs, catalog: catalog}, batch: tc.batch, failure: tc.err}
			store := &fakeStore{anchor: toEntries(songs[3 : 3+anchorSize])}
			jobs := &fakeSubmitter{}
			w := newWatcher(t, lib.fakeLibrary, store, jobs, nil)
			w.library = lib
			defer w.tokens.Close()
			if err := w.tokens.LoadManual(t.TempDir()); err != nil {
				t.Fatal(err)
			}
			if _, err := w.tokens.SetManual(testAccount, strings.Repeat("m", 32), usertoken.ManualOverride); err != nil {
				t.Fatal(err)
			}
			w.RunOnce(t.Context(), testAccount)
			m, _ := w.tokens.ManualFor(testAccount)
			counts := w.state(testAccount).clientErrorPasses
			if m.Rejected != tc.rejected || len(counts) != 0 || store.writes != 0 || len(jobs.batches) != 0 || lib.singles > 1 || (lib.singles == 0) != lib.batch {
				t.Fatalf("refused=%v album failures=%v writes=%d submissions=%d single reads=%d", m.Rejected, counts, store.writes, len(jobs.batches), lib.singles)
			}
		})
	}
}

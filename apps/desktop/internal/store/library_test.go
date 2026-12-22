package store

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestTheAppleTabShowsTheDefaultAccountsCopyUntilAnotherIsChosen(t *testing.T) {
	t.Parallel()
	st := client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{
		{AccountID: "a1", Default: true, Enabled: false},
		{AccountID: "a2", Enabled: true},
		{AccountID: "a3", Enabled: true},
	}}
	for _, tc := range []struct{ was, want string }{
		{"", "a2"}, {"a3", "a3"}, {"a1", "a2"}, {"gone", "a2"},
	} {
		if got := appleAccountOf(st, tc.was); got != tc.want {
			t.Errorf("showing %q: %q; want %q", tc.was, got, tc.want)
		}
	}
	st.Accounts[0].Enabled = true
	if got := appleAccountOf(st, ""); got != "a1" {
		t.Errorf("the default's copy on: %q", got)
	}
	if got := appleAccountOf(client.AppleLibraryStatus{}, ""); got != "" {
		t.Errorf("no account: %q", got)
	}
}

// appleCopy serves an Apple library copy of n albums and m songs the way
// GET /apple-library/{kind} pages it, at most 200 items a page, and counts
// the list reads.
type appleCopy struct {
	albums, songs int
	mu            sync.Mutex
	reads         int
}

func (f *appleCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/v1/apple-library/status":
		_ = json.NewEncoder(w).Encode(client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{
			{AccountID: "cn", Default: true, Enabled: true, Available: true}}})
	case "/api/v1/apple-library/albums", "/api/v1/apple-library/songs":
		f.mu.Lock()
		f.reads++
		f.mu.Unlock()
		kind, total := "albums", f.albums
		if r.URL.Path == "/api/v1/apple-library/songs" {
			kind, total = "songs", f.songs
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		if limit < 1 || limit > 200 {
			http.Error(w, `{"error":{"code":"invalid_request"}}`, http.StatusBadRequest)
			return
		}
		items := []domain.AppleLibraryItem{}
		for i := offset; i < min(offset+limit, total); i++ {
			items = append(items, domain.AppleLibraryItem{Kind: kind, ID: fmt.Sprintf("l.%s%d", kind, i)})
		}
		_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{Kind: kind, Items: items, Total: total, Offset: offset})
	default:
		http.NotFound(w, r)
	}
}

// inOrder reports whether items are the list's first len(items), each once.
func inOrder(items []domain.AppleLibraryItem, kind string) error {
	for i, it := range items {
		if want := fmt.Sprintf("l.%s%d", kind, i); it.ID != want {
			return fmt.Errorf("item %d is %s; want %s", i, it.ID, want)
		}
	}
	return nil
}

func TestTheAppleTabReachesEveryItemOfALongLibrary(t *testing.T) {
	t.Parallel()
	f := &appleCopy{albums: 343, songs: 747}
	s, settle := live(t, f)
	l := &s.Library
	s.OpenLibrary()
	settle(func() bool { return l.AppleStatus == SearchReady })
	if err := inOrder(l.Apple.Items, "albums"); err != nil || len(l.Apple.Items) != 343 || l.Apple.Total != 343 {
		t.Fatalf("all albums: %d of %d, %v", len(l.Apple.Items), l.Apple.Total, err)
	}

	// A fresh read, as after an add, still reads every item.
	l.Apple.Items = []domain.AppleLibraryItem{}
	l.refresh(s)
	settle(func() bool { return len(l.Apple.Items) > 0 && !l.AppleLoadingMore })
	if err := inOrder(l.Apple.Items, "albums"); err != nil || len(l.Apple.Items) != 343 {
		t.Errorf("after a fresh read: %d items, %v", len(l.Apple.Items), err)
	}

	s.SetAppleKind("songs")
	settle(func() bool { return l.AppleStatus == SearchReady && l.Apple.Kind == "songs" })
	if err := inOrder(l.Apple.Items, "songs"); err != nil || len(l.Apple.Items) != 747 {
		t.Errorf("all songs: %d, %v", len(l.Apple.Items), err)
	}
}

func TestSwitchingBackToCachedEmptyAppleKindStaysReady(t *testing.T) {
	t.Parallel()
	f := &appleCopy{albums: 5, songs: 0}
	s, settle := live(t, f)
	l := &s.Library
	s.OpenLibrary()
	settle(func() bool { return l.AppleStatus == SearchReady && l.Apple.Kind == "albums" })

	s.SetAppleKind("songs")
	settle(func() bool { return l.AppleStatus == SearchReady && l.Apple.Kind == "songs" })
	// Simulate JSON decoding an empty list as a nil slice.
	l.appleRead[l.AppleAccount+"\x00songs"] = client.AppleLibraryPage{Kind: "songs"}

	s.SetAppleKind("albums")
	if l.AppleStatus != SearchReady {
		t.Fatalf("cached albums dropped out of SearchReady: %v", l.AppleStatus)
	}
	s.SetAppleKind("songs")
	if l.AppleStatus != SearchReady {
		t.Errorf("cached empty songs tab dropped to %v instead of staying SearchReady", l.AppleStatus)
	}
}

// appleKeep serves an Apple library of one album, 1490555698, and no record
// of it, and answers an add of it as the backend answers one whose record
// needs no run: accepted, with no job. The read of the records can be held.
type appleKeep struct {
	hold chan struct{}
	// part serves the album's record as one wanting only the track added
	// by hand, done: the record of an album a 1.x install downloaded one
	// song of.
	part bool
}

const keepAlbum = "1490555698"

func (f *appleKeep) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch {
	case r.URL.Path == "/api/v1/apple-library/status":
		reply(client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{{AccountID: "jp", Default: true, Enabled: true, Available: true}}})
	case r.URL.Path == "/api/v1/apple-library/albums":
		reply(client.AppleLibraryPage{Kind: "albums", Total: 1, Items: []domain.AppleLibraryItem{
			{Kind: "albums", ID: "l.1", CatalogID: keepAlbum, URL: "https://music.apple.com/jp/album/x/" + keepAlbum, Name: "nameless story"}}})
	case r.URL.Path == "/api/v1/library/albums" || r.URL.Path == "/api/v1/library/playlists" || r.URL.Path == "/api/v1/library/music-videos":
		if f.hold != nil && r.URL.Path == "/api/v1/library/albums" {
			select {
			case <-f.hold:
			case <-r.Context().Done():
			}
		}
		if f.part && r.URL.Path == "/api/v1/library/albums" {
			reply(map[string]any{"items": []any{map[string]any{"id": keepAlbum, "name": "nameless story", "state": "complete",
				"tracks_wanted": 1, "tracks_done": 1, "release_track_count": 6, "wanted_all": false}}, "total": 1})
			return
		}
		reply(map[string]any{"items": []any{}, "total": 0})
	case r.URL.Path == "/api/v1/downloads" && r.Method == http.MethodPost:
		w.WriteHeader(http.StatusAccepted)
		reply(domain.BatchSubmitResponse{Accepted: 1, Results: []domain.SubmitResult{{
			URL: "https://music.apple.com/jp/album/x/" + keepAlbum, Status: domain.SubmitAccepted,
			Resource: &domain.ResourceRef{Kind: domain.ResourceAlbum, ID: keepAlbum}}}})
	default:
		http.NotFound(w, r)
	}
}

// An add the backend takes without queueing a run, for a record it already
// keeps, marks the album kept at once: nothing else tells the Library, and
// its button would stay at "in the queue" for good.
func TestAnAddThatQueuesNoRunMarksTheAlbumKept(t *testing.T) {
	t.Parallel()
	s, settle := live(t, &appleKeep{})
	l := &s.Library
	s.OpenLibrary()
	settle(func() bool { return l.AppleStatus == SearchReady })
	if l.Kept[keepAlbum] {
		t.Fatal("kept before any add")
	}
	url := l.Apple.Items[0].URL
	s.AddApple(url, "nameless story")
	settle(func() bool { return l.Added[url] != "" })
	if !l.Kept[keepAlbum] {
		t.Errorf("the add was %q and the album is not kept: %v", l.Added[url], l.Kept)
	}
}

// A read of the Apple library that was out when a record appeared never
// takes the record's keep away, or the album would show as not kept until
// the record changed again.
func TestAReadOutBeforeARecordAppearedKeepsItKept(t *testing.T) {
	t.Parallel()
	f := &appleKeep{hold: make(chan struct{})}
	var once sync.Once
	release := func() { once.Do(func() { close(f.hold) }) }
	s, settle := live(t, f)
	t.Cleanup(release)
	l := &s.Library
	s.OpenLibrary()
	settle(func() bool { return l.Apple.Items == nil && l.AppleStatus == SearchLoading })
	// The feed names the record while the read of the records is out.
	s.putMark(domain.ResourceMark{Kind: domain.ResourceAlbum, ID: keepAlbum, State: domain.RecordComplete, TracksDone: 6, TracksWanted: 6})
	release()
	settle(func() bool { return l.AppleStatus == SearchReady })
	if !l.Kept[keepAlbum] {
		t.Errorf("the read took the keep away: %v", l.Kept)
	}
}

// The Library keeps the mark of each record it read, so an Apple item's
// tile reads the record's state, the part of the album a record that wants
// only some tracks holds included.
func TestTheLibraryKeepsTheMarksOfTheRecordsItRead(t *testing.T) {
	t.Parallel()
	s, settle := live(t, &appleKeep{part: true})
	l := &s.Library
	s.OpenLibrary()
	settle(func() bool { return l.AppleStatus == SearchReady && l.Kept[keepAlbum] })
	m := l.Mark(domain.ResourceAlbum, keepAlbum)
	if m == nil {
		t.Fatalf("no mark of the record read: %v", l.Marks)
	}
	hit := client.SearchHit{Type: "album", ID: keepAlbum, TrackCount: 6, Resource: m}
	if mark, _ := s.HitMark(hit); mark != MarkPartial {
		t.Errorf("1 of the 6 tracks, the record wanting only that one, reads %v, want partial", mark)
	}
	if got := l.Mark(domain.ResourceAlbum, "nothing"); got != nil {
		t.Errorf("an item with no record has the mark %+v", got)
	}
}

// A kind read before shows again at once when it is chosen back, as it
// was, while it is read again: the Library never stands empty while the
// backend answers, which looked like every cover loading again.
func TestAKindChosenBackShowsItsLastListAtOnce(t *testing.T) {
	t.Parallel()
	f := &appleCopy{albums: 12, songs: 30}
	s, settle := live(t, f)
	l := &s.Library
	s.OpenLibrary()
	settle(func() bool { return l.AppleStatus == SearchReady })
	s.SetAppleKind("songs")
	settle(func() bool { return l.AppleStatus == SearchReady && l.Apple.Kind == "songs" })
	s.SetAppleKind("albums")
	if l.AppleStatus != SearchReady || len(l.Apple.Items) != 12 || l.Apple.Kind != "albums" {
		t.Fatalf("albums chosen back: status %v, %d items of %q", l.AppleStatus, len(l.Apple.Items), l.Apple.Kind)
	}
	settle(func() bool { return l.AppleStatus == SearchReady && len(l.Apple.Items) == 12 })
}

func TestRecordTrackCountDistinguishesUnknownPartialAlbums(t *testing.T) {
	t.Parallel()
	partialUnresolved := Record{
		Ref:    domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "1"},
		Rollup: domain.Rollup{TracksWanted: 1, TracksDone: 1},
	}
	if got := partialUnresolved.TrackCount(); got != 0 {
		t.Errorf("partial unresolved album TrackCount = %d, want 0", got)
	}
	partialKnown := partialUnresolved
	partialKnown.ReleaseTrackCount = 48
	if got := partialKnown.TrackCount(); got != 48 {
		t.Errorf("partial known album TrackCount = %d, want 48", got)
	}
	wholeResolved := Record{
		Ref:        domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "2"},
		ResolvedAt: true,
		WantedAll:  true,
		Rollup:     domain.Rollup{TracksWanted: 10},
	}
	if got := wholeResolved.TrackCount(); got != 10 {
		t.Errorf("whole resolved album TrackCount = %d, want 10", got)
	}
	playlist := Record{
		Ref:    domain.ResourceRef{Kind: domain.ResourcePlaylist, ID: "pl.1"},
		Rollup: domain.Rollup{TracksWanted: 25},
	}
	if got := playlist.TrackCount(); got != 25 {
		t.Errorf("playlist TrackCount = %d, want 25", got)
	}
}

// Page 0 of a multi-page Apple library lands immediately with AppleLoadingMore
// set, even while page 1 is still blocked on the backend, so the UI renders
// progressively instead of waiting for every page.
func TestAppleListLoadsFirstPageProgressively(t *testing.T) {
	t.Parallel()
	holdPage1 := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(holdPage1) }) }
	t.Cleanup(release)

	const total = 343
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/apple-library/status":
			_ = json.NewEncoder(w).Encode(client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{
				{AccountID: "cn", Default: true, Enabled: true, Available: true},
			}})
		case "/api/v1/apple-library/albums":
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			if offset > 0 {
				select {
				case <-holdPage1:
				case <-r.Context().Done():
					return
				}
			}
			items := make([]domain.AppleLibraryItem, 0, min(limit, max(0, total-offset)))
			for i := offset; i < min(offset+limit, total); i++ {
				items = append(items, domain.AppleLibraryItem{Kind: "albums", ID: fmt.Sprintf("l.albums%d", i)})
			}
			_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{Kind: "albums", Items: items, Total: total, Offset: offset})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "total": 0})
		}
	})

	s, settle := live(t, mux)
	l := &s.Library
	s.OpenLibrary()
	settle(func() bool { return len(l.Apple.Items) == applePage && l.AppleLoadingMore })
	if l.Apple.Total != total {
		t.Fatalf("page 0 total = %d, want %d", l.Apple.Total, total)
	}
	// The visible covers already have a first page. Change tabs before
	// the second arrives, then return without running another posted read.
	s.SetAppleKind("songs")
	s.SetAppleKind("albums")
	if len(l.Apple.Items) != applePage || l.Apple.Items[0].ID != "l.albums0" || !l.AppleLoadingMore || l.AppleStatus == SearchReady {
		t.Fatalf("immediate return: %d items, loading more %v, status %v", len(l.Apple.Items), l.AppleLoadingMore, l.AppleStatus)
	}
	release()
	settle(func() bool { return l.AppleStatus == SearchReady && !l.AppleLoadingMore })
	if err := inOrder(l.Apple.Items, "albums"); err != nil || len(l.Apple.Items) != total {
		t.Fatalf("after releasing page 1: %d items, err=%v", len(l.Apple.Items), err)
	}
}

// PollAppleSync refreshes the visible list progressively as a running backend
// sync persists more items, and refreshes once more when the sync finishes.
func TestPollAppleSyncStreamsNewItemsAndFinishes(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	count := 0
	syncing := true

	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n, run := count, syncing
		mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/apple-library/status":
			entry := client.AppleLibraryAccountStatus{
				AccountID: "cn", Default: true, Enabled: true, Available: true, State: "idle",
				Counts: map[string]int{"albums": n, "songs": 0, "playlists": 0, "artists": 0},
			}
			if run {
				entry.State = "running"
				entry.Current = &client.AppleLibraryProgress{
					ID: "als_1", Mode: "full", Trigger: "schedule", Phase: "lists", Kind: "albums",
					ItemsRead: map[string]int{"albums": n}, Totals: map[string]int{"albums": 10},
				}
			}
			_ = json.NewEncoder(w).Encode(client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{entry}})
		case "/api/v1/apple-library/albums":
			items := make([]domain.AppleLibraryItem, n)
			for i := range n {
				items[i] = domain.AppleLibraryItem{Kind: "albums", ID: fmt.Sprintf("l.albums%d", i)}
			}
			_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{Kind: "albums", Items: items, Total: n})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "total": 0})
		}
	})

	s, settle := live(t, mux)
	l := &s.Library
	s.OpenLibrary()
	settle(func() bool { return l.AppleStatus == SearchReady && l.AppleSyncing() })
	if len(l.Apple.Items) != 0 {
		t.Fatalf("initial items = %d, want 0", len(l.Apple.Items))
	}

	mu.Lock()
	count = 5
	mu.Unlock()
	s.PollAppleSync()
	settle(func() bool { return len(l.Apple.Items) == 5 && !l.appleReading })

	mu.Lock()
	count = 10
	syncing = false
	mu.Unlock()
	s.PollAppleSync()
	settle(func() bool { return len(l.Apple.Items) == 10 && !l.AppleSyncing() })
}

// Clicking Sync now while a sync is already running attaches to the running
// sync status instead of surfacing a raw English 409 error toast.
func TestSyncAppleAlreadyRunningAttachesWithoutError(t *testing.T) {
	t.Parallel()
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/apple-library/sync" && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{
					"code":    "apple_library_sync_running",
					"message": "an Apple library sync is already running",
				},
			})
		case r.URL.Path == "/api/v1/apple-library/status":
			_ = json.NewEncoder(w).Encode(client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{{
				AccountID: "cn", Default: true, Enabled: true, Available: true, State: "running",
				Current: &client.AppleLibraryProgress{ID: "als_1", Mode: "full", Trigger: "schedule", Phase: "lists", Kind: "albums"},
				Counts:  map[string]int{"albums": 0},
			}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "total": 0})
		}
	})

	s, settle := live(t, mux)
	s.Library.open = true
	s.SyncApple()
	settle(func() bool { return s.Notice.Text != "" && s.Library.AppleSyncing() })
	if s.Notice.Error {
		t.Errorf("already-running sync set Error toast: %+v", s.Notice)
	}
	if s.Notice.Text == "an Apple library sync is already running" {
		t.Errorf("already-running sync leaked raw backend error: %q", s.Notice.Text)
	}
}

// Removing the selected account when no enabled replacement remains clears its
// cached and displayed items and reports SearchFailed rather than leaving stale
// rows interactive.
func TestRemovedAccountInvalidatesCachedRows(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	removed := false

	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gone := removed
		mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/apple-library/status":
			if !gone {
				_ = json.NewEncoder(w).Encode(client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{
					{AccountID: "a1", Default: true, Enabled: true, Available: true, Counts: map[string]int{"albums": 1}},
					{AccountID: "a2", Enabled: false, Available: false, Reason: "disabled"},
				}})
				return
			}
			_ = json.NewEncoder(w).Encode(client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{
				{AccountID: "a2", Default: true, Enabled: false, Available: false, Reason: "disabled"},
			}})
		case "/api/v1/apple-library/albums":
			if !gone && r.URL.Query().Get("account") == "a1" {
				_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{
					Kind: "albums", Total: 1,
					Items: []domain.AppleLibraryItem{{Kind: "albums", ID: "l.1", Name: "Old Account Album"}},
				})
				return
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{"code": "apple_library_unavailable", "message": "disabled"},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "total": 0})
		}
	})

	s, settle := live(t, mux)
	l := &s.Library
	s.OpenLibrary()
	settle(func() bool { return l.AppleStatus == SearchReady && len(l.Apple.Items) == 1 })

	mu.Lock()
	removed = true
	mu.Unlock()
	s.CloseLibrary()
	s.OpenLibrary()
	settle(func() bool { return l.AppleStatus == SearchFailed && !l.appleReading })
	if len(l.Apple.Items) != 0 {
		t.Errorf("removed account left %d stale items visible", len(l.Apple.Items))
	}
	if l.AppleAccount != "a2" {
		t.Errorf("AppleAccount = %q, want a2", l.AppleAccount)
	}
	if _, ok := l.appleRead["a1\x00albums"]; ok {
		t.Errorf("removed account cache entry was not purged")
	}
}

// PollAppleSync refreshes the open list when a scheduled sync starts and
// finishes between idle polls (detected via LastSync.ID), even if item counts
// stayed unchanged.
func TestPollAppleSyncRefreshesOnCompletedRunID(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	runID := "als_1"
	albumName := "Initial Album"

	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		rid, name := runID, albumName
		mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/apple-library/status":
			_ = json.NewEncoder(w).Encode(client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{{
				AccountID: "cn", Default: true, Enabled: true, Available: true, State: "idle",
				LastSync: &client.AppleLibraryRun{ID: rid, OK: true},
				Counts:   map[string]int{"albums": 1},
			}}})
		case "/api/v1/apple-library/albums":
			_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{
				Kind: "albums", Total: 1,
				Items: []domain.AppleLibraryItem{{Kind: "albums", ID: "l." + rid, Name: name}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "total": 0})
		}
	})

	s, settle := live(t, mux)
	l := &s.Library
	s.OpenLibrary()
	settle(func() bool {
		return l.AppleStatus == SearchReady && len(l.Apple.Items) == 1 && l.Apple.Items[0].Name == "Initial Album"
	})

	mu.Lock()
	runID = "als_2"
	albumName = "Replaced Album"
	mu.Unlock()
	s.PollAppleSync()
	settle(func() bool { return len(l.Apple.Items) == 1 && l.Apple.Items[0].Name == "Replaced Album" })
}

// Switching to an enabled, available second account whose Apple library has
// never synced yet automatically triggers its initial sync once so the user
// sees live sync progress instead of an empty screen.
func TestSetAppleAccountAutoTriggersInitialSyncWhenNeverSynced(t *testing.T) {
	t.Parallel()
	var (
		mu        sync.Mutex
		syncCalls []string
		jpRunning bool
	)
	now := time.Now().Add(-time.Minute)
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/apple-library/status":
			mu.Lock()
			running := jpRunning
			mu.Unlock()
			jp := client.AppleLibraryAccountStatus{
				AccountID: "jp", Region: "jp", Enabled: true, Available: true, State: "idle",
				Counts: map[string]int{"albums": 0, "songs": 0, "playlists": 0},
			}
			if running {
				jp.State = "running"
				jp.Current = &client.AppleLibraryProgress{ID: "als_jp_1", Mode: "full", Trigger: "manual", Phase: "lists", Kind: "albums"}
			}
			_ = json.NewEncoder(w).Encode(client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{
				{
					AccountID: "cn", Region: "cn", Default: true, Enabled: true, Available: true, State: "idle",
					LastFullSyncAt: &now, LastSync: &client.AppleLibraryRun{ID: "als_cn_1", OK: true},
					Counts: map[string]int{"albums": 1},
				},
				jp,
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/apple-library/albums":
			if r.URL.Query().Get("account") == "jp" {
				_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{Kind: "albums", Total: 0, Items: []domain.AppleLibraryItem{}})
				return
			}
			_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{
				Kind: "albums", Total: 1, SyncedAt: &now,
				Items: []domain.AppleLibraryItem{{Kind: "albums", ID: "l.1", Name: "CN Album"}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/apple-library/sync":
			var body struct {
				Account string `json:"account"`
				Mode    string `json:"mode"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			syncCalls = append(syncCalls, body.Account+":"+body.Mode)
			jpRunning = true
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(client.AppleLibraryAccountStatus{
				AccountID: body.Account, Region: "jp", Enabled: true, Available: true, State: "running",
				Current: &client.AppleLibraryProgress{ID: "als_jp_1", Mode: "full", Trigger: "manual", Phase: "lists", Kind: "albums"},
				Counts:  map[string]int{},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "total": 0})
		}
	})

	s, settle := live(t, mux)
	l := &s.Library
	s.OpenLibrary()
	settle(func() bool { return l.AppleStatus == SearchReady && len(l.Apple.Items) == 1 })

	s.SetAppleAccount("jp")
	settle(func() bool { return l.AppleAccount == "jp" && l.AppleSyncing() })

	mu.Lock()
	got := append([]string(nil), syncCalls...)
	mu.Unlock()
	if len(got) != 1 || got[0] != "jp:full" {
		t.Fatalf("auto sync calls = %v, want [jp:full]", got)
	}
}

// Adding a song from Library -> Songs returns SubmitPending when its album has
// no record yet. As the album record later transitions through queued, done,
// failed, and deleted, the cached Apple Library song mark updates in place and
// prunes stale Added entries without leaving Library -> Songs.
func TestAppleLibrarySongUpdatesMarkInPlaceWhenRecordMoves(t *testing.T) {
	t.Parallel()
	const (
		songID  = "900123"
		albumID = "800456"
		songURL = "https://music.apple.com/jp/song/x/" + songID
	)
	var (
		mu        sync.Mutex
		songState domain.AudioState = domain.AudioPending
	)
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/apple-library/status":
			_ = json.NewEncoder(w).Encode(client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{
				{AccountID: "jp", Default: true, Enabled: true, Available: true},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/apple-library/songs":
			_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{
				Kind: "songs", Total: 1,
				Items: []domain.AppleLibraryItem{{
					Kind: "songs", ID: "i.1", CatalogID: songID, URL: songURL, Name: "Night and Blue",
				}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/downloads":
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(domain.BatchSubmitResponse{Accepted: 1, Results: []domain.SubmitResult{{
				URL: songURL, Status: domain.SubmitPending,
			}}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/library/albums/"+albumID:
			mu.Lock()
			st := songState
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": albumID,
				"tracks": []map[string]any{{
					"song_id": songID,
					"files":   []map[string]any{{"slot": "main", "audio_state": st}},
				}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "total": 0})
		}
	})

	s, settle := live(t, mux)
	l := &s.Library
	s.OpenLibrary()
	s.SetAppleKind("songs")
	settle(func() bool { return l.AppleStatus == SearchReady && len(l.Apple.Items) == 1 })

	// 1. User clicks Add -> SubmitPending ("Adding").
	s.AddApple(songURL, "Night and Blue")
	settle(func() bool { return l.Added[songURL] == domain.SubmitPending })

	// 2. Pending add resolves and queues an album run -> song flips to MarkActive and prunes Added.
	s.putMark(domain.ResourceMark{
		Kind: domain.ResourceAlbum, ID: albumID,
		State: domain.RecordNone, TracksWanted: 1, ActiveJobID: "job-1",
	})
	settle(func() bool { return s.AppleSongMark(l.Apple.Items[0]) == MarkActive })
	if _, stillAdded := l.Added[songURL]; stillAdded {
		t.Fatalf("stale Added[%q] survived after song mark became active", songURL)
	}

	// 3. Album run completes -> song flips in place to MarkDone.
	mu.Lock()
	songState = domain.AudioDone
	mu.Unlock()
	s.putMark(domain.ResourceMark{
		Kind: domain.ResourceAlbum, ID: albumID,
		State: domain.RecordComplete, TracksWanted: 1, TracksDone: 1,
	})
	settle(func() bool { return s.AppleSongMark(l.Apple.Items[0]) == MarkDone })
	if cached := l.appleRead["jp\x00songs"]; len(cached.Items) != 1 || s.AppleSongMark(cached.Items[0]) != MarkDone {
		t.Fatalf("cached appleRead songs did not update to MarkDone: %+v", cached.Items)
	}

	// 4. Record is deleted -> song returns cleanly to MarkNone without ghost Added state.
	s.forgetRecord(domain.ResourceRef{Kind: domain.ResourceAlbum, ID: albumID})
	if got := s.AppleSongMark(l.Apple.Items[0]); got != MarkNone {
		t.Fatalf("after forgetRecord, AppleSongMark = %v, want MarkNone", got)
	}
	if _, stillAdded := l.Added[songURL]; stillAdded {
		t.Fatalf("after forgetRecord, Added[%q] still present", songURL)
	}

	// 5. Failed download after re-add clears Added so Add is offered again.
	mu.Lock()
	songState = domain.AudioFailed
	mu.Unlock()
	s.AddApple(songURL, "Night and Blue")
	settle(func() bool { return l.Added[songURL] == domain.SubmitPending })
	s.putMark(domain.ResourceMark{
		Kind: domain.ResourceAlbum, ID: albumID,
		State: domain.RecordNone, TracksWanted: 1,
	})
	settle(func() bool { _, ok := l.Added[songURL]; return !ok && l.Apple.Items[0].Resource != nil })
	if got := s.AppleSongMark(l.Apple.Items[0]); got != MarkNone {
		t.Fatalf("after failed download, AppleSongMark = %v, want MarkNone", got)
	}
}

// While a finished album run's track states are still in flight, AppleSongMark
// holds MarkActive instead of flashing back to Add for one frame, and an
// out-of-order earlier response cannot overwrite a newer AudioDone state.
func TestAppleLibrarySongHoldsActiveInFlightAndDropsOutOfOrderResponse(t *testing.T) {
	t.Parallel()
	const (
		songID  = "900999"
		albumID = "800999"
		songURL = "https://music.apple.com/jp/song/x/" + songID
	)
	firstBlocked := make(chan struct{})
	firstEntered := make(chan struct{})
	var (
		mu       sync.Mutex
		calls    int
		unblock1 sync.Once
	)
	releaseFirst := func() { unblock1.Do(func() { close(firstBlocked) }) }
	t.Cleanup(releaseFirst)

	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/apple-library/status":
			_ = json.NewEncoder(w).Encode(client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{
				{AccountID: "jp", Default: true, Enabled: true, Available: true},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/apple-library/songs":
			_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{
				Kind: "songs", Total: 1,
				Items: []domain.AppleLibraryItem{{
					Kind: "songs", ID: "i.1", CatalogID: songID, URL: songURL, Name: "Race Song",
					Resource: &domain.ResourceMark{
						Kind: domain.ResourceAlbum, ID: albumID,
						State: domain.RecordNone, TracksWanted: 1, ActiveJobID: "job-1", SongState: domain.AudioPending,
					},
				}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/library/albums/"+albumID:
			mu.Lock()
			calls++
			n := calls
			mu.Unlock()
			if n == 1 {
				close(firstEntered)
				select {
				case <-firstBlocked:
				case <-r.Context().Done():
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": albumID,
					"tracks": []map[string]any{{
						"song_id": songID,
						"files":   []map[string]any{{"slot": "main", "audio_state": domain.AudioPending}},
					}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": albumID,
				"tracks": []map[string]any{{
					"song_id": songID,
					"files":   []map[string]any{{"slot": "main", "audio_state": domain.AudioDone}},
				}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "total": 0})
		}
	})

	s, settle := live(t, mux)
	l := &s.Library
	s.OpenLibrary()
	s.SetAppleKind("songs")
	settle(func() bool { return l.AppleStatus == SearchReady && len(l.Apple.Items) == 1 })

	// First update triggers a slow RecordFiles read while the run just ended.
	s.putMark(domain.ResourceMark{Kind: domain.ResourceAlbum, ID: albumID, State: domain.RecordPartial, TracksWanted: 1})
	<-firstEntered
	if got := s.AppleSongMark(l.Apple.Items[0]); got != MarkActive {
		t.Fatalf("while track states are in flight, AppleSongMark = %v, want MarkActive", got)
	}

	// Second (newer) update completes immediately with AudioDone.
	s.putMark(domain.ResourceMark{Kind: domain.ResourceAlbum, ID: albumID, State: domain.RecordComplete, TracksWanted: 1, TracksDone: 1})
	settle(func() bool { return s.AppleSongMark(l.Apple.Items[0]) == MarkDone })

	// Release the older slow response; generation check must ignore it.
	releaseFirst()
	settle(func() bool { return l.songReading[albumID] == 0 })
	if got := s.AppleSongMark(l.Apple.Items[0]); got != MarkDone {
		t.Fatalf("out-of-order response regressed AppleSongMark to %v, want MarkDone", got)
	}
}

func TestSelectedAppleAccountReadsWhileStatusIsPending(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	var mu sync.Mutex
	var lists []string
	s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/apple-library/status":
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			_ = json.NewEncoder(w).Encode(client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{{AccountID: "new", Enabled: true, Default: true}}})
		case "/api/v1/apple-library/albums":
			id := r.URL.Query().Get("account")
			mu.Lock()
			lists = append(lists, id)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{Kind: "albums", Total: 1, Items: []domain.AppleLibraryItem{{ID: id, Kind: "albums"}}})
		default:
			_, _ = w.Write([]byte(`{"items":[],"total":0}`))
		}
	}))
	s.SetAppleAccount("selected")
	s.OpenLibrary()
	l := &s.Library
	settle(func() bool { return len(l.Apple.Items) == 1 && l.AppleStatus == SearchReady })
	if l.Apple.Items[0].ID != "selected" || !l.appleReading {
		t.Fatal("explicit selection was not shown during the status read")
	}
	unblock()
	settle(func() bool { return !l.appleReading })
	if l.AppleAccount != "new" || len(l.Apple.Items) != 1 || l.Apple.Items[0].ID != "new" {
		t.Fatal("displayed a removed account after status reconciliation")
	}
	if _, old := l.appleRead["selected\x00albums"]; old {
		t.Fatal("retained removed account rows")
	}
	mu.Lock()
	defer mu.Unlock()
	if fmt.Sprint(lists) != "[selected new]" {
		t.Fatalf("list requests=%v", lists)
	}
}

func TestAppleAccountSwitchCancelsEarlierList(t *testing.T) {
	t.Parallel()
	started, canceled := make(chan struct{}), make(chan struct{})
	s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/apple-library/status":
			_ = json.NewEncoder(w).Encode(client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{
				{AccountID: "one", Enabled: true, Default: true}, {AccountID: "two", Enabled: true},
			}})
		case "/api/v1/apple-library/albums":
			id := r.URL.Query().Get("account")
			if id == "one" {
				close(started)
				<-r.Context().Done()
				close(canceled)
				return
			}
			_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{Kind: "albums", Total: 1, Items: []domain.AppleLibraryItem{{ID: id, Kind: "albums"}}})
		default:
			_, _ = w.Write([]byte(`{"items":[],"total":0}`))
		}
	}))
	s.SetAppleAccount("one")
	s.OpenLibrary()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first request missing")
	}
	s.SetAppleAccount("two")
	settle(func() bool { return !s.Library.appleReading })
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("old request still running")
	}
	l := &s.Library
	if l.AppleAccount != "two" || len(l.Apple.Items) != 1 || l.Apple.Items[0].ID != "two" {
		t.Fatal("wrong account shown")
	}
}

func TestRetryAppleLibraryReloadsAfterFailure(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	attempts := 0
	s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/apple-library/status":
			_ = json.NewEncoder(w).Encode(client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{{
				AccountID: "us", Default: true, Enabled: true, Available: true, State: "idle",
			}}})
		case "/api/v1/apple-library/albums":
			mu.Lock()
			attempts++
			n := attempts
			mu.Unlock()
			if n == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]any{"code": "internal", "message": "transient error"},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{
				Kind:  "albums",
				Total: 1,
				Items: []domain.AppleLibraryItem{{ID: "l.ok", Kind: "albums", Name: "Recovered"}},
			})
		default:
			_, _ = w.Write([]byte(`{"items":[],"total":0}`))
		}
	}))
	l := &s.Library
	s.OpenLibrary()
	settle(func() bool { return l.AppleStatus == SearchFailed && !l.appleReading })
	if l.AppleErr == "" {
		t.Fatal("expected AppleErr to be populated on failure")
	}
	s.RetryAppleLibrary()
	settle(func() bool { return l.AppleStatus == SearchReady && !l.appleReading })
	if l.AppleErr != "" || len(l.Apple.Items) != 1 || l.Apple.Items[0].Name != "Recovered" {
		t.Fatalf("RetryAppleLibrary did not recover: status=%v err=%q items=%+v", l.AppleStatus, l.AppleErr, l.Apple.Items)
	}
}

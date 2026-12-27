package store

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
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
		if f.hold != nil {
			select {
			case <-f.hold:
			case <-r.Context().Done():
				return
			}
		}
		item := domain.AppleLibraryItem{Kind: "albums", ID: "l.1", CatalogID: keepAlbum, URL: "https://music.apple.com/jp/album/x/" + keepAlbum, Name: "nameless story"}
		if f.part {
			item.Resource = &domain.ResourceMark{
				Kind: domain.ResourceAlbum, ID: keepAlbum,
				State: domain.RecordComplete, TracksWanted: 1, TracksDone: 1, WantedAll: false,
			}
		}
		reply(client.AppleLibraryPage{Kind: "albums", Total: 1, Items: []domain.AppleLibraryItem{item}})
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

// readApple never issues GET /library/{albums,playlists,music-videos} sweeps,
// populates Library.Marks and Library.Kept from inline AppleLibraryItem.Resource
// across all four kinds, and preserves newer marks from SSE and noteSubmitted.
func TestReadAppleUsesInlineMarksAndNeverQueriesLibraryRecords(t *testing.T) {
	t.Parallel()
	var (
		mu              sync.Mutex
		libraryRequests int
	)
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/library/albums", "/api/v1/library/playlists", "/api/v1/library/music-videos":
			mu.Lock()
			libraryRequests++
			mu.Unlock()
			http.Error(w, "unexpected library records sweep", http.StatusInternalServerError)
		case "/api/v1/apple-library/status":
			_ = json.NewEncoder(w).Encode(client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{
				{AccountID: "us", Default: true, Enabled: true, Available: true},
			}})
		case "/api/v1/apple-library/albums":
			_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{
				Kind: "albums", Total: 2,
				Items: []domain.AppleLibraryItem{
					{
						Kind: "albums", ID: "l.a1", CatalogID: "alb1", URL: "https://music.apple.com/us/album/a/alb1", Name: "Album 1", TrackCount: 10,
						Resource: &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "alb1", State: domain.RecordComplete, TracksDone: 10, TracksWanted: 10, WantedAll: true},
					},
					{
						Kind: "albums", ID: "l.a2", CatalogID: "alb2", URL: "https://music.apple.com/us/album/b/alb2", Name: "Album 2", TrackCount: 8,
						Resource: &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "alb2", State: domain.RecordPartial, TracksDone: 2, TracksWanted: 8, WantedAll: true},
					},
				},
			})
		case "/api/v1/apple-library/playlists":
			_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{
				Kind: "playlists", Total: 1,
				Items: []domain.AppleLibraryItem{{
					Kind: "playlists", ID: "p.1", CatalogID: "pl.1", URL: "https://music.apple.com/us/playlist/p/pl.1", Name: "Playlist 1",
					Resource: &domain.ResourceMark{Kind: domain.ResourcePlaylist, ID: "pl.1", State: domain.RecordNone, Paused: true, TracksWanted: 5},
				}},
			})
		case "/api/v1/apple-library/music-videos":
			_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{
				Kind: "music-videos", Total: 1,
				Items: []domain.AppleLibraryItem{{
					Kind: "music-videos", ID: "mv.1", CatalogID: "mv1", URL: "https://music.apple.com/us/music-video/v/mv1", Name: "Video 1",
					Resource: &domain.ResourceMark{Kind: domain.ResourceMusicVideo, ID: "mv1", State: domain.RecordNone, ActiveJobID: "job-mv1", TracksWanted: 1},
				}},
			})
		case "/api/v1/apple-library/songs":
			_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{
				Kind: "songs", Total: 1,
				Items: []domain.AppleLibraryItem{{
					Kind: "songs", ID: "i.s1", CatalogID: "song1", URL: "https://music.apple.com/us/song/s/song1", Name: "Song 1",
					Resource: &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "alb-song1", State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1, SongState: domain.AudioDone},
				}},
			})
		default:
			http.NotFound(w, r)
		}
	})

	s, settle := live(t, mux)
	l := &s.Library
	// Pre-record a newer SSE mark for alb2 (upgraded from partial to complete)
	// and a noteSubmitted keep for an item not yet marked on the server.
	s.putMark(domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "alb2", State: domain.RecordComplete, TracksDone: 8, TracksWanted: 8, WantedAll: true})
	s.noteSubmitted(domain.BatchSubmitResponse{Results: []domain.SubmitResult{{
		Status:   domain.SubmitAlreadyDownloaded,
		Resource: &domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "kept-only"},
	}}})

	s.OpenLibrary()
	settle(func() bool { return l.AppleStatus == SearchReady && l.Apple.Kind == "albums" })
	if cap(l.Apple.Items) != len(l.Apple.Items) {
		t.Errorf("published slice cap=%d != len=%d; expected bounded slice", cap(l.Apple.Items), len(l.Apple.Items))
	}
	if !l.Kept["alb1"] || !l.Kept["alb2"] || !l.Kept["kept-only"] {
		t.Fatalf("Kept missing expected ids: %+v", l.Kept)
	}
	if m := l.Mark(domain.ResourceAlbum, "alb1"); m == nil || m.State != domain.RecordComplete {
		t.Fatalf("alb1 mark = %+v, want complete", m)
	}
	if m := l.Mark(domain.ResourceAlbum, "alb2"); m == nil || m.State != domain.RecordComplete {
		t.Fatalf("newer SSE mark for alb2 was overwritten: %+v", m)
	}

	for _, kind := range []string{"playlists", "music-videos", "songs"} {
		s.SetAppleKind(kind)
		settle(func() bool { return l.AppleStatus == SearchReady && l.Apple.Kind == kind })
	}
	if m := l.Mark(domain.ResourcePlaylist, "pl.1"); m == nil || !m.Paused {
		t.Fatalf("playlist mark = %+v, want paused", m)
	}
	if m := l.Mark(domain.ResourceMusicVideo, "mv1"); m == nil || m.ActiveJobID != "job-mv1" {
		t.Fatalf("music-video mark = %+v, want active job", m)
	}
	if m := l.Mark(domain.ResourceAlbum, "alb-song1"); m == nil || m.SongState != "" {
		t.Fatalf("song's album record mark = %+v, want non-nil with empty SongState", m)
	}
	if got := s.AppleSongMark(l.Apple.Items[0]); got != MarkDone {
		t.Fatalf("AppleSongMark = %v, want MarkDone", got)
	}

	mu.Lock()
	reqs := libraryRequests
	mu.Unlock()
	if reqs != 0 {
		t.Fatalf("readApple issued %d GET /library/{kind} requests, want 0", reqs)
	}
}

// During an active multi-page sync, PollAppleSync populates the first page
// progressively without restarting 50-page offset-0 crawls on subsequent ticks,
// and triggers one full refresh when the sync completes.
func TestPollAppleSyncBoundsInProgressRefreshAndRefreshesOnFinish(t *testing.T) {
	t.Parallel()
	var (
		mu          sync.Mutex
		count       = 0
		syncing     = true
		listOffsets []int
	)
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n, run := count, syncing
		mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/apple-library/status":
			entry := client.AppleLibraryAccountStatus{
				AccountID: "cn", Default: true, Enabled: true, Available: true, State: "idle",
				Counts: map[string]int{"albums": n},
			}
			if run {
				entry.State = "running"
				entry.Current = &client.AppleLibraryProgress{
					ID: "als_big", Mode: "full", Trigger: "manual", Phase: "lists", Kind: "albums",
					ItemsRead: map[string]int{"albums": n}, Totals: map[string]int{"albums": 2000},
				}
			} else {
				now := time.Now()
				entry.LastSync = &client.AppleLibraryRun{ID: "als_big", OK: true, FinishedAt: &now}
			}
			_ = json.NewEncoder(w).Encode(client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{entry}})
		case "/api/v1/apple-library/albums":
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			mu.Lock()
			listOffsets = append(listOffsets, offset)
			mu.Unlock()
			end := min(offset+limit, n)
			items := make([]domain.AppleLibraryItem, 0, max(0, end-offset))
			for i := offset; i < end; i++ {
				items = append(items, domain.AppleLibraryItem{Kind: "albums", ID: fmt.Sprintf("l.albums%d", i)})
			}
			_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{Kind: "albums", Items: items, Total: n, Offset: offset})
		default:
			http.NotFound(w, r)
		}
	})

	s, settle := live(t, mux)
	l := &s.Library
	s.OpenLibrary()
	settle(func() bool { return l.AppleStatus == SearchReady && l.AppleSyncing() && !l.appleReading })

	// Tick 1: 400 items synced -> only a bounded 1-page preview (offset 0, 200 items) is fetched.
	mu.Lock()
	listOffsets = nil
	count = 400
	mu.Unlock()
	s.PollAppleSync()
	settle(func() bool { return len(l.Apple.Items) == applePage && !l.appleReading && !l.syncPolling })
	mu.Lock()
	if len(listOffsets) != 1 || listOffsets[0] != 0 {
		t.Fatalf("first in-progress tick fetched offsets %v, want single preview page [0]", listOffsets)
	}
	listOffsets = nil
	count = 1200
	mu.Unlock()

	// Tick 2: 1,200 items synced while still syncing -> zero list crawls, only status updates.
	s.PollAppleSync()
	settle(func() bool { return !l.syncPolling && l.AppleEntry() != nil && l.AppleEntry().Counts["albums"] == 1200 })
	mu.Lock()
	if len(listOffsets) != 0 {
		t.Fatalf("subsequent in-progress tick triggered list crawl offsets %v, want none", listOffsets)
	}
	count = 2000
	syncing = false
	mu.Unlock()

	// Tick 3: sync finishes -> one full refresh loads all 2,000 items in order.
	s.PollAppleSync()
	settle(func() bool { return !l.AppleSyncing() && !l.appleReading && len(l.Apple.Items) == 2000 })
	if err := inOrder(l.Apple.Items, "albums"); err != nil {
		t.Fatalf("after final refresh: %v", err)
	}
}

// Switching back to a cached tab whose complete list matches SyncedAt and
// server Counts[kind] skips redundant readApple fetches, while status changes
// or incomplete caches still trigger a fresh fetch.
func TestTabSwitchSkipsRedundantReadWhenCacheMatchesStatus(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	var (
		mu         sync.Mutex
		runID      = "run-1"
		albumCount = 5
		songCount  = 7
		reads      = map[string]int{}
	)
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		rid, ac, sc := runID, albumCount, songCount
		mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/apple-library/status":
			_ = json.NewEncoder(w).Encode(client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{{
				AccountID: "us", Default: true, Enabled: true, Available: true, State: "idle",
				LastFullSyncAt: &now,
				LastSync:       &client.AppleLibraryRun{ID: rid, OK: true, FinishedAt: &now},
				Counts:         map[string]int{"albums": ac, "songs": sc},
			}}})
		case "/api/v1/apple-library/albums", "/api/v1/apple-library/songs":
			kind, total := "albums", ac
			if r.URL.Path == "/api/v1/apple-library/songs" {
				kind, total = "songs", sc
			}
			mu.Lock()
			reads[kind]++
			mu.Unlock()
			items := make([]domain.AppleLibraryItem, total)
			for i := range total {
				items[i] = domain.AppleLibraryItem{Kind: kind, ID: fmt.Sprintf("l.%s%d", kind, i)}
			}
			_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{Kind: kind, Items: items, Total: total, SyncedAt: &now})
		default:
			http.NotFound(w, r)
		}
	})

	s, settle := live(t, mux)
	l := &s.Library
	s.OpenLibrary()
	settle(func() bool { return l.AppleStatus == SearchReady && !l.appleReading && l.Apple.Kind == "albums" })

	s.SetAppleKind("songs")
	settle(func() bool { return l.AppleStatus == SearchReady && !l.appleReading && l.Apple.Kind == "songs" })

	mu.Lock()
	albReadsBefore := reads["albums"]
	songReadsBefore := reads["songs"]
	mu.Unlock()

	// Switching back to unchanged cached albums skips readApple completely.
	s.SetAppleKind("albums")
	if l.appleReading {
		t.Fatalf("switching back to fresh cached albums started a redundant readApple")
	}
	if l.AppleStatus != SearchReady || len(l.Apple.Items) != 5 {
		t.Fatalf("cached albums state = %v, %d items", l.AppleStatus, len(l.Apple.Items))
	}
	mu.Lock()
	if reads["albums"] != albReadsBefore {
		t.Fatalf("albums reads = %d, want %d", reads["albums"], albReadsBefore)
	}
	mu.Unlock()

	// If server count changed in latest status, switching to songs must refetch.
	l.AppleSync.Accounts[0].Counts["songs"] = 8
	mu.Lock()
	songCount = 8
	mu.Unlock()
	s.SetAppleKind("songs")
	if !l.appleReading {
		t.Fatalf("switching to stale cached songs did not start a refresh")
	}
	settle(func() bool { return !l.appleReading && len(l.Apple.Items) == 8 })
	mu.Lock()
	if reads["songs"] != songReadsBefore+1 {
		t.Fatalf("songs reads = %d, want %d", reads["songs"], songReadsBefore+1)
	}
	mu.Unlock()
}

// Reconciling inline marks clears stale Library.Marks, Library.Kept, and
// Records.marks entries when the server returns Resource == nil (such as after
// ClearHistory with SkippedActive > 0 or an external delete) without clobbering
// still-present or unrelated resources.
func TestMergeAppleItemMarksClearsStaleNilResourcesWithoutClobberingOthers(t *testing.T) {
	t.Parallel()
	var (
		mu      sync.Mutex
		cleared bool
	)
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/apple-library/status":
			_ = json.NewEncoder(w).Encode(client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{
				{AccountID: "us", Default: true, Enabled: true, Available: true, Counts: map[string]int{"albums": 3}},
			}})
		case r.URL.Path == "/api/v1/apple-library/albums":
			mu.Lock()
			isCleared := cleared
			mu.Unlock()
			alb1 := domain.AppleLibraryItem{
				Kind: "albums", ID: "l.a1", CatalogID: "alb1", URL: "https://music.apple.com/us/album/a/alb1", Name: "Deleted Album",
			}
			shared := domain.AppleLibraryItem{
				Kind: "albums", ID: "l.sh", CatalogID: "shared-id", URL: "https://music.apple.com/us/album/s/shared-id", Name: "Shared ID Album",
			}
			if !isCleared {
				alb1.Resource = &domain.ResourceMark{
					Kind: domain.ResourceAlbum, ID: "alb1", State: domain.RecordComplete, TracksDone: 10, TracksWanted: 10, WantedAll: true,
				}
				shared.Resource = &domain.ResourceMark{
					Kind: domain.ResourceAlbum, ID: "shared-id", State: domain.RecordComplete, TracksDone: 4, TracksWanted: 4, WantedAll: true,
				}
			}
			alb2 := domain.AppleLibraryItem{
				Kind: "albums", ID: "l.a2", CatalogID: "alb2", URL: "https://music.apple.com/us/album/b/alb2", Name: "Active Album",
				Resource: &domain.ResourceMark{
					Kind: domain.ResourceAlbum, ID: "alb2", State: domain.RecordNone, ActiveJobID: "job-active", TracksWanted: 8,
				},
			}
			_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{
				Kind: "albums", Total: 3, Items: []domain.AppleLibraryItem{alb1, alb2, shared},
			})
		case r.URL.Path == "/api/v1/downloads/clear" && r.Method == http.MethodPost:
			mu.Lock()
			cleared = true
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(client.ClearDownloadsResult{
				RemovedRecords: 2,
				SkippedActive:  1,
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "total": 0})
		}
	})

	s, settle := live(t, mux)
	l := &s.Library
	// Seed an unrelated playlist and a playlist sharing "shared-id".
	l.Kept["pl-unrelated"] = true
	l.Marks[domain.ResourceRef{Kind: domain.ResourcePlaylist, ID: "pl-unrelated"}] = &domain.ResourceMark{
		Kind: domain.ResourcePlaylist, ID: "pl-unrelated", State: domain.RecordComplete, TracksDone: 5, TracksWanted: 5,
	}
	l.Kept["shared-id"] = true
	l.Marks[domain.ResourceRef{Kind: domain.ResourcePlaylist, ID: "shared-id"}] = &domain.ResourceMark{
		Kind: domain.ResourcePlaylist, ID: "shared-id", State: domain.RecordComplete, TracksDone: 3, TracksWanted: 3,
	}

	s.OpenLibrary()
	settle(func() bool {
		return l.AppleStatus == SearchReady && !l.appleReading && l.Kept["alb1"] && l.Kept["alb2"]
	})
	// Also simulate an earlier SSE mark for alb1 before ClearHistory ran.
	s.putMark(domain.ResourceMark{
		Kind: domain.ResourceAlbum, ID: "alb1", State: domain.RecordComplete, TracksDone: 10, TracksWanted: 10, WantedAll: true,
	})

	// ClearHistory reports SkippedActive > 0 so applyClearedHistory is skipped
	// and readApple must reconcile deleted inline marks against the server.
	s.ClearHistory("all")
	settle(func() bool { return !l.appleReading && l.Mark(domain.ResourceAlbum, "alb1") == nil })

	if l.Kept["alb1"] {
		t.Fatalf("stale Kept[alb1] survived nil inline mark")
	}
	if m := s.RecordMark(domain.ResourceAlbum, "alb1"); m != nil {
		t.Fatalf("stale Records.marks[alb1] survived nil inline mark: %+v", m)
	}
	if l.Mark(domain.ResourceAlbum, "alb2") == nil || !l.Kept["alb2"] {
		t.Fatalf("active album mark was cleared unexpectedly: mark=%+v kept=%v", l.Mark(domain.ResourceAlbum, "alb2"), l.Kept["alb2"])
	}
	if l.Mark(domain.ResourcePlaylist, "pl-unrelated") == nil || !l.Kept["pl-unrelated"] {
		t.Fatalf("unrelated playlist mark was clobbered")
	}
	if l.Mark(domain.ResourceAlbum, "shared-id") != nil {
		t.Fatalf("deleted album mark for shared-id was not cleared")
	}
	if l.Mark(domain.ResourcePlaylist, "shared-id") == nil || !l.Kept["shared-id"] {
		t.Fatalf("other resource kind sharing shared-id was clobbered: mark=%+v kept=%v", l.Mark(domain.ResourcePlaylist, "shared-id"), l.Kept["shared-id"])
	}
}

// When a backend Apple Library sync completes while a 1-page refreshSyncPreview
// is in flight (so status flips Current == nil and Counts[kind] == 400 while
// only 200 items were fetched), the preview tracks the actual fetched count and
// immediately triggers a full refresh to load all 400 items.
func TestRefreshSyncPreviewCompletesFullListWhenSyncFinishesInFlight(t *testing.T) {
	t.Parallel()
	const total = 400
	previewPage0Done := make(chan struct{})
	var page0Once sync.Once
	var (
		mu        sync.Mutex
		count     = 0
		syncing   = true
		inPreview = false
	)
	now := time.Now().UTC().Truncate(time.Second)

	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/apple-library/status":
			mu.Lock()
			waitPreview := inPreview && syncing && count == total
			mu.Unlock()
			if waitPreview {
				// Wait for the speculative page-0 preview read to finish, then
				// flip sync to completed before answering readApple's status.
				select {
				case <-previewPage0Done:
				case <-r.Context().Done():
					return
				}
				mu.Lock()
				syncing = false
				inPreview = false
				mu.Unlock()
			}
			mu.Lock()
			n, run := count, syncing
			mu.Unlock()
			entry := client.AppleLibraryAccountStatus{
				AccountID: "cn", Default: true, Enabled: true, Available: true, State: "idle",
				Counts: map[string]int{"albums": n},
			}
			if run {
				entry.State = "running"
				entry.Current = &client.AppleLibraryProgress{
					ID: "als_race", Mode: "full", Trigger: "manual", Phase: "lists", Kind: "albums",
					ItemsRead: map[string]int{"albums": n}, Totals: map[string]int{"albums": total},
				}
			} else {
				entry.LastFullSyncAt = &now
				entry.LastSync = &client.AppleLibraryRun{ID: "als_race", OK: true, FinishedAt: &now}
			}
			_ = json.NewEncoder(w).Encode(client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{entry}})
		case "/api/v1/apple-library/albums":
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			mu.Lock()
			n := count
			markPreviewDone := inPreview && offset == 0 && n == total
			mu.Unlock()
			end := min(offset+limit, n)
			items := make([]domain.AppleLibraryItem, 0, max(0, end-offset))
			for i := offset; i < end; i++ {
				items = append(items, domain.AppleLibraryItem{Kind: "albums", ID: fmt.Sprintf("l.albums%d", i)})
			}
			_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{
				Kind: "albums", Items: items, Total: n, Offset: offset, SyncedAt: &now,
			})
			if markPreviewDone {
				page0Once.Do(func() { close(previewPage0Done) })
			}
		default:
			http.NotFound(w, r)
		}
	})

	s, settle := live(t, mux)
	l := &s.Library
	s.OpenLibrary()
	settle(func() bool { return l.AppleStatus == SearchReady && l.AppleSyncing() && !l.appleReading })

	// Advance server to 400 items while still syncing; PollAppleSync triggers
	// refreshSyncPreview, during which sync finishes before status returns.
	mu.Lock()
	count = total
	mu.Unlock()
	// First status inside PollAppleSync sees syncing=true, count=400; enable the
	// preview-race gate right after PollAppleSync would start refreshSyncPreview.
	// Calling refreshSyncPreview directly after setting inPreview exercises the
	// exact race deterministically without timing assumptions.
	mu.Lock()
	inPreview = true
	mu.Unlock()
	l.refreshSyncPreview(s)

	settle(func() bool {
		return !l.appleReading && l.AppleStatus == SearchReady && len(l.Apple.Items) == total
	})
	if err := inOrder(l.Apple.Items, "albums"); err != nil {
		t.Fatalf("after preview-completion race refresh: %v", err)
	}
	if l.AppleLoadingMore {
		t.Fatalf("AppleLoadingMore remained true after full refresh")
	}
	if l.AppleSyncing() {
		t.Fatalf("AppleSyncing remained true after sync finished")
	}
	if got := l.appleSyncedCount["cn\x00albums"]; got != total {
		t.Fatalf("appleSyncedCount = %d, want %d", got, total)
	}
}

// Local record downloads and deletions occurring while the user is on another
// tab invalidate appleCacheFresh() so switching back to Songs refreshes inline
// server marks instead of serving stale cached Resource values.
func TestCrossTabRecordMutationInvalidatesCachedAppleSongs(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	const (
		albumID = "alb-cross"
		songID  = "song-cross"
		songURL = "https://music.apple.com/us/song/x/" + songID
	)
	var (
		mu         sync.Mutex
		downloaded = false
		songsReads = 0
	)
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		done := downloaded
		mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/apple-library/status":
			_ = json.NewEncoder(w).Encode(client.AppleLibraryStatus{Accounts: []client.AppleLibraryAccountStatus{{
				AccountID: "us", Default: true, Enabled: true, Available: true, State: "idle",
				LastFullSyncAt: &now,
				LastSync:       &client.AppleLibraryRun{ID: "run-1", OK: true, FinishedAt: &now},
				Counts:         map[string]int{"albums": 1, "songs": 1},
			}}})
		case "/api/v1/apple-library/albums":
			item := domain.AppleLibraryItem{
				Kind: "albums", ID: "l.alb1", CatalogID: albumID,
				URL: "https://music.apple.com/us/album/x/" + albumID, Name: "Cross Album",
			}
			if done {
				item.Resource = &domain.ResourceMark{
					Kind: domain.ResourceAlbum, ID: albumID, State: domain.RecordComplete,
					TracksDone: 1, TracksWanted: 1, WantedAll: true,
				}
			}
			_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{
				Kind: "albums", Total: 1, SyncedAt: &now, Items: []domain.AppleLibraryItem{item},
			})
		case "/api/v1/apple-library/songs":
			mu.Lock()
			songsReads++
			mu.Unlock()
			item := domain.AppleLibraryItem{
				Kind: "songs", ID: "i.s1", CatalogID: songID, URL: songURL, Name: "Cross Song",
			}
			if done {
				item.Resource = &domain.ResourceMark{
					Kind: domain.ResourceAlbum, ID: albumID, State: domain.RecordComplete,
					TracksDone: 1, TracksWanted: 1, WantedAll: true, SongState: domain.AudioDone,
				}
			}
			_ = json.NewEncoder(w).Encode(client.AppleLibraryPage{
				Kind: "songs", Total: 1, SyncedAt: &now, Items: []domain.AppleLibraryItem{item},
			})
		default:
			http.NotFound(w, r)
		}
	})

	s, settle := live(t, mux)
	l := &s.Library
	s.OpenLibrary()
	settle(func() bool { return l.AppleStatus == SearchReady && !l.appleReading && l.Apple.Kind == "albums" })

	// 1. Visit Songs (caches song with Resource == nil).
	s.SetAppleKind("songs")
	settle(func() bool { return l.AppleStatus == SearchReady && !l.appleReading && l.Apple.Kind == "songs" })
	if got := s.AppleSongMark(l.Apple.Items[0]); got != MarkNone {
		t.Fatalf("initial AppleSongMark = %v, want MarkNone", got)
	}

	// 2. Switch to Albums and simulate downloading the album while off Songs.
	s.SetAppleKind("albums")
	if l.appleReading {
		t.Fatalf("unchanged albums cache should have stayed fresh")
	}
	mu.Lock()
	downloaded = true
	mu.Unlock()
	s.putMark(domain.ResourceMark{
		Kind: domain.ResourceAlbum, ID: albumID, State: domain.RecordComplete,
		TracksDone: 1, TracksWanted: 1, WantedAll: true,
	})

	// 3. Switch back to Songs: cache must be invalidated so inline marks refresh.
	s.SetAppleKind("songs")
	if !l.appleReading {
		t.Fatalf("switching back to Songs after cross-tab download skipped refresh")
	}
	settle(func() bool { return !l.appleReading && s.AppleSongMark(l.Apple.Items[0]) == MarkDone })

	// 4. With no further mutations, switching away and back reuses fresh Songs cache.
	s.SetAppleKind("albums")
	settle(func() bool { return !l.appleReading && l.Apple.Kind == "albums" })
	mu.Lock()
	readsBeforeReuse := songsReads
	mu.Unlock()
	s.SetAppleKind("songs")
	if l.appleReading {
		t.Fatalf("switching back to Songs with no new mutations started redundant read")
	}
	mu.Lock()
	if songsReads != readsBeforeReuse {
		t.Fatalf("songs reads = %d, want %d", songsReads, readsBeforeReuse)
	}
	mu.Unlock()

	// 5. Switch to Albums and delete the record: switching back to Songs refreshes again.
	s.SetAppleKind("albums")
	mu.Lock()
	downloaded = false
	mu.Unlock()
	s.forgetRecord(domain.ResourceRef{Kind: domain.ResourceAlbum, ID: albumID})
	s.SetAppleKind("songs")
	if !l.appleReading {
		t.Fatalf("switching back to Songs after cross-tab delete skipped refresh")
	}
	settle(func() bool { return !l.appleReading && s.AppleSongMark(l.Apple.Items[0]) == MarkNone })
}

func BenchmarkReadApple10k(b *testing.B) {
	const (
		total    = applePage * applePages // 10,000 items (50 pages)
		numPages = applePages
	)
	now := time.Now().UTC().Truncate(time.Second)
	statusBody, err := json.Marshal(client.AppleLibraryStatus{
		Accounts: []client.AppleLibraryAccountStatus{{
			AccountID:      "us",
			Default:        true,
			Enabled:        true,
			Available:      true,
			State:          "idle",
			LastFullSyncAt: &now,
			LastSync:       &client.AppleLibraryRun{ID: "sync-1", OK: true, FinishedAt: &now},
			Counts:         map[string]int{"albums": total},
		}},
	})
	if err != nil {
		b.Fatal(err)
	}
	pages := make([][]byte, numPages)
	for p := range numPages {
		offset := p * applePage
		items := make([]domain.AppleLibraryItem, applePage)
		for i := range applePage {
			idx := offset + i
			catID := strconv.Itoa(1000000 + idx)
			it := domain.AppleLibraryItem{
				Kind:       "albums",
				ID:         fmt.Sprintf("l.albums%d", idx),
				CatalogID:  catID,
				URL:        "https://music.apple.com/us/album/x/" + catID,
				Name:       fmt.Sprintf("Album %05d", idx),
				ArtistName: fmt.Sprintf("Artist %03d", idx%250),
				TrackCount: 10,
			}
			if idx%4 == 0 {
				it.Resource = &domain.ResourceMark{
					Kind:         domain.ResourceAlbum,
					ID:           catID,
					State:        domain.RecordComplete,
					TracksDone:   10,
					TracksWanted: 10,
					WantedAll:    true,
				}
			}
			items[i] = it
		}
		raw, merr := json.Marshal(client.AppleLibraryPage{
			Kind:     "albums",
			Items:    items,
			Total:    total,
			Offset:   offset,
			SyncedAt: &now,
		})
		if merr != nil {
			b.Fatal(merr)
		}
		pages[p] = raw
	}
	emptyRecords := []byte(`{"items":[],"total":0}`)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/apple-library/status":
			_, _ = w.Write(statusBody)
		case "/api/v1/apple-library/albums":
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			p := offset / applePage
			if p >= 0 && p < len(pages) {
				_, _ = w.Write(pages[p])
				return
			}
			_, _ = w.Write(emptyRecords)
		default:
			_, _ = w.Write(emptyRecords)
		}
	}))
	defer srv.Close()

	c, err := client.New(srv.URL)
	if err != nil {
		b.Fatal(err)
	}
	queue := make(chan func(), 256)
	s := New(func(fn func()) { queue <- fn }, nil)
	s.Connect(c)
	defer s.Close()
	s.Library.open = true

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		s.Library.Apple = client.AppleLibraryPage{}
		s.Library.AppleStatus = SearchIdle
		s.Library.refresh(s)
		for s.Library.appleReading || s.Library.AppleStatus != SearchReady {
			fn := <-queue
			fn()
		}
		if len(s.Library.Apple.Items) != total {
			b.Fatalf("len(items) = %d, want %d", len(s.Library.Apple.Items), total)
		}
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

func TestForgetPlaylistDropsTheTileAndCachedMarks(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	l := &s.Library
	l.AppleKind = "playlists"
	l.Added = map[string]domain.SubmitStatus{}
	page := func(account string) client.AppleLibraryPage {
		items := []domain.AppleLibraryItem{{ID: "p.mine"}, {ID: "p.paired", CatalogID: "pl.public"}}
		for i := range items {
			it := &items[i]
			it.URL = account + "/" + it.ID
			it.Resource = &domain.ResourceMark{Kind: domain.ResourcePlaylist, ID: it.ID}
			l.Added[it.URL] = domain.SubmitAccepted
		}
		return client.AppleLibraryPage{Kind: "playlists", Items: items}
	}
	l.Apple = page("a")
	l.appleRead = map[string]client.AppleLibraryPage{"b\x00playlists": page("b")}
	for i, id := range []string{"p.mine", "pl.public"} {
		s.forgetRecord(domain.ResourceRef{Kind: domain.ResourcePlaylist, ID: id})
		for _, p := range []client.AppleLibraryPage{l.Apple, l.appleRead["b\x00playlists"]} {
			for j, it := range p.Items {
				_, added := l.Added[it.URL]
				if added != (j > i) || (it.Resource != nil) != (j > i) {
					t.Errorf("forget %s: stale or unrelated mark for %s, added=%t resource=%+v", id, it.URL, added, it.Resource)
				}
			}
		}
	}
}

func TestBulkDownloadReportsTheQueuedMediaKind(t *testing.T) {
	t.Parallel()
	s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/apple-library/download" {
			_ = json.NewEncoder(w).Encode(map[string]any{})
			return
		}
		var req client.AppleLibraryDownloadRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		_ = json.NewEncoder(w).Encode(client.AppleLibraryDownloadResponse{Kind: req.Kind, Preview: req.Preview, Eligible: 2, Queued: 2})
	}))
	s.PreviewAppleBulkDownload("music-videos", "us", "")
	settle(func() bool { return s.Library.Bulk.Preview != nil })
	s.ConfirmAppleBulkDownload()
	settle(func() bool { return !s.Library.Bulk.Open && s.Notice.Text != "" })
	if want := locales.StoreLibraryBulkQueued(locales.CountMusicVideos(2)); s.Notice.Text != want {
		t.Fatalf("video batch: got %q, want %q", s.Notice.Text, want)
	}
}

func TestAppleBulkDownloadInFlightSubmitBlocksDuplicateAndRecovers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var submitCalls atomic.Int32
		submitHit, submitGate := make(chan struct{}, 4), make(chan struct{})
		var rel sync.Once
		s, th := liveInProc(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/apple-library/download" {
				_, _ = w.Write([]byte(`{"items":[],"total":0}`))
				return
			}
			var req client.AppleLibraryDownloadRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Preview {
				_ = json.NewEncoder(w).Encode(client.AppleLibraryDownloadResponse{Kind: req.Kind, Preview: true, Total: 4, Eligible: 4})
				return
			}
			n := submitCalls.Add(1)
			submitHit <- struct{}{}
			if n == 1 {
				<-submitGate
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"code":"internal","message":"queue busy"}}`))
				return
			}
			_ = json.NewEncoder(w).Encode(client.AppleLibraryDownloadResponse{Kind: req.Kind, Total: 4, Eligible: 4, Queued: 4})
		}))
		settle := th.Until
		t.Cleanup(func() { rel.Do(func() { close(submitGate) }) })

		s.PreviewAppleBulkDownload("albums", "", "")
		settle(func() bool { return s.Library.Bulk.Preview != nil })
		s.ConfirmAppleBulkDownload()
		testkit.Await(t, submitHit)

		s.CloseAppleBulkDownload()
		s.PreviewAppleBulkDownload("albums", "", "")
		settle(func() bool { return s.Library.Bulk.Preview != nil })
		s.ConfirmAppleBulkDownload()
		synctest.Wait()
		select {
		case <-submitHit:
			t.Fatal("duplicate concurrent bulk submit fired")
		default:
		}
		rel.Do(func() { close(submitGate) })
		settle(func() bool { return s.Notice.Error && s.Notice.Text != "" })
		s.ConfirmAppleBulkDownload()
		settle(func() bool { return !s.Library.Bulk.Open && !s.Notice.Error })
		if submitCalls.Load() != 2 {
			t.Fatalf("submitCalls = %d, want 2", submitCalls.Load())
		}
	})
}

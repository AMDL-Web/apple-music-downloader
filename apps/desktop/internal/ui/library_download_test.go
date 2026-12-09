package ui

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestLibraryBulkDownloadPreviewAndConfirm(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	var (
		mu   sync.Mutex
		reqs []client.AppleLibraryDownloadRequest
	)
	now := time.Now().Add(-2 * time.Minute)
	albums := []domain.AppleLibraryItem{
		{ID: "l.1", CatalogID: "1001", URL: "https://music.apple.com/cn/album/a/1001", Name: "Album One", ArtistName: "Artist A"},
		{ID: "l.2", CatalogID: "1002", URL: "https://music.apple.com/cn/album/b/1002", Name: "Album Two", ArtistName: "Artist B"},
	}
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/apple-library/status": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryStatus{
				Accounts: []client.AppleLibraryAccountStatus{{
					AccountID: "a1", Region: "cn", Default: true, Enabled: true, Available: true, State: "idle",
					Counts: map[string]int{"albums": 20, "songs": 0, "playlists": 0},
				}},
			})
		},
		"GET /api/v1/apple-library/albums": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{
				Kind: "albums", Items: albums, Total: len(albums), SyncedAt: &now,
			})
		},
		"POST /api/v1/apple-library/download": func(w http.ResponseWriter, r *http.Request) {
			var req client.AppleLibraryDownloadRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			reqs = append(reqs, req)
			mu.Unlock()
			resp := client.AppleLibraryDownloadResponse{
				Kind:               req.Kind,
				Account:            req.Account,
				Q:                  req.Q,
				Preview:            req.Preview,
				Total:              20,
				Eligible:           5,
				SkippedDownloaded:  12,
				SkippedActive:      2,
				SkippedUnavailable: 1,
			}
			if !req.Preview {
				resp.Queued = 5
				testkit.Reply(w, http.StatusAccepted, resp)
				return
			}
			testkit.Reply(w, http.StatusOK, resp)
		},
	})
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	run(func() bool {
		tt.Frame()
		return len(a.Store.Library.Apple.Items) == 2
	})
	tt.Frame()

	if err := tt.Click("Download all albums"); err != nil {
		t.Fatalf("click Download all albums: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		tt.Frame()
		return a.Store.Library.Bulk.Open && !a.Store.Library.Bulk.Loading && a.Store.Library.Bulk.Preview != nil
	})
	tt.Frame()

	for _, want := range []string{
		"Download albums from library",
		"To add to queue",
		"5 albums",
		"Already downloaded",
		"12",
		"In queue",
		"2",
		"Unavailable",
		"1",
		"Queues full albums.",
		"Add to queue (5)",
	} {
		if !tt.HasText(want) {
			t.Fatalf("missing %q in %q", want, tt.Texts())
		}
	}

	if err := tt.Click("Add to queue (5)"); err != nil {
		t.Fatalf("click confirm: %v", err)
	}
	run(func() bool {
		tt.Frame()
		return !a.Store.Library.Bulk.Open && !a.Store.Library.Bulk.Submitting
	})
	tt.Frame()

	mu.Lock()
	got := append([]client.AppleLibraryDownloadRequest(nil), reqs...)
	mu.Unlock()
	if len(got) != 2 || !got[0].Preview || got[1].Preview || got[0].Kind != "albums" || got[1].Kind != "albums" {
		t.Fatalf("requests = %+v, want preview=true then preview=false for albums", got)
	}
	if a.Store.Notice.Text != "Added 5 albums to the download queue" || a.Store.Notice.Error {
		t.Fatalf("notice = %+v", a.Store.Notice)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("Untracked diagnostics: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Errorf("OwnedWrites diagnostics: %v", w)
	}
	if st := tt.StaticEffects(); len(st) > 0 {
		t.Errorf("StaticEffects diagnostics: %v", st)
	}
}

func TestLibraryBulkDownloadFilteredAndZeroEligible(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	var (
		mu      sync.Mutex
		lastReq client.AppleLibraryDownloadRequest
	)
	now := time.Now().Add(-time.Minute)
	songs := []domain.AppleLibraryItem{
		{ID: "i.1", CatalogID: "2001", URL: "https://music.apple.com/cn/song/2001", Name: "Night Song", ArtistName: "Jay"},
	}
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/apple-library/status": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryStatus{
				Accounts: []client.AppleLibraryAccountStatus{{
					AccountID: "a1", Region: "cn", Default: true, Enabled: true, Available: true, State: "idle",
					Counts: map[string]int{"songs": 1},
				}},
			})
		},
		"GET /api/v1/apple-library/songs": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{
				Kind: "songs", Items: songs, Total: 1, SyncedAt: &now,
			})
		},
		"POST /api/v1/apple-library/download": func(w http.ResponseWriter, r *http.Request) {
			var req client.AppleLibraryDownloadRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			lastReq = req
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, client.AppleLibraryDownloadResponse{
				Kind: req.Kind, Q: req.Q, Preview: true, Total: 1, Eligible: 0, SkippedDownloaded: 1,
			})
		},
	})
	a.Go(ScreenLibrary)
	a.AppleKind("songs")
	tt := stillTester(a.View, 1280, 800)
	run(func() bool {
		tt.Frame()
		return len(a.Store.Library.Apple.Items) == 1
	})
	tt.Frame()

	// Applying a filter switches the button label to "Download filtered" and passes q.
	a.lib.filter = "Jay"
	a.Sync()
	tt.Frame()
	if err := tt.Click("Download filtered"); err != nil {
		t.Fatalf("click Download filtered: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		tt.Frame()
		return a.Store.Library.Bulk.Open && !a.Store.Library.Bulk.Loading
	})
	tt.Frame()

	mu.Lock()
	got := lastReq
	mu.Unlock()
	if got.Kind != "songs" || got.Q != "Jay" || !got.Preview {
		t.Fatalf("filtered preview req = %+v, want kind=songs q=Jay preview=true", got)
	}
	if !tt.HasText("Matching “Jay”") || !tt.HasText("Everything downloadable here is already in your library or queue.") {
		t.Fatalf("missing zero-eligible copy in %q", tt.Texts())
	}
}

func TestLibraryBulkDownloadErrorAndRetry(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	var (
		mu       sync.Mutex
		attempts int
	)
	now := time.Now().Add(-time.Minute)
	albums := []domain.AppleLibraryItem{
		{ID: "l.1", CatalogID: "1001", URL: "https://music.apple.com/cn/album/a/1001", Name: "Album One", ArtistName: "Artist A"},
	}
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/apple-library/status": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryStatus{
				Accounts: []client.AppleLibraryAccountStatus{{
					AccountID: "a1", Region: "cn", Default: true, Enabled: true, Available: true, State: "idle",
					Counts: map[string]int{"albums": 1},
				}},
			})
		},
		"GET /api/v1/apple-library/albums": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{
				Kind: "albums", Items: albums, Total: len(albums), SyncedAt: &now,
			})
		},
		"POST /api/v1/apple-library/download": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			attempts++
			n := attempts
			mu.Unlock()
			if n == 1 {
				testkit.Fail(w, http.StatusServiceUnavailable, "apple_library_unavailable", "library cache unavailable")
				return
			}
			testkit.Reply(w, http.StatusOK, client.AppleLibraryDownloadResponse{
				Kind: "albums", Preview: true, Total: 1, Eligible: 1,
			})
		},
	})
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	run(func() bool {
		tt.Frame()
		return len(a.Store.Library.Apple.Items) == 1
	})
	tt.Frame()

	if err := tt.Click("Download all albums"); err != nil {
		t.Fatal(err)
	}
	run(func() bool {
		tt.Frame()
		return a.Store.Library.Bulk.Open && !a.Store.Library.Bulk.Loading && a.Store.Library.Bulk.Err != ""
	})
	tt.Frame()
	if !tt.HasText("library cache unavailable") || !tt.HasText("Retry") {
		t.Fatalf("expected error and Retry button, got %q", tt.Texts())
	}

	if err := tt.Click("Retry"); err != nil {
		t.Fatalf("click Retry: %v", err)
	}
	run(func() bool {
		tt.Frame()
		return a.Store.Library.Bulk.Open && !a.Store.Library.Bulk.Loading && a.Store.Library.Bulk.Preview != nil
	})
	tt.Frame()
	if !tt.HasText("To add to queue") || !tt.HasText("1 album") {
		t.Fatalf("expected recovered preview, got %q", tt.Texts())
	}
}

// When confirming bulk download returns Queued==0 and Failed>0 (e.g. wrapper
// signed out), the dialog stays open with an error message rather than closing
// with a misleading "nothing new to add" notice.
func TestLibraryBulkDownloadTotalSubmissionFailureKeepsDialogOpen(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	now := time.Now().Add(-time.Minute)
	albums := []domain.AppleLibraryItem{
		{ID: "l.1", CatalogID: "1001", URL: "https://music.apple.com/cn/album/a/1001", Name: "Album One", ArtistName: "Artist A"},
	}
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/apple-library/status": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryStatus{
				Accounts: []client.AppleLibraryAccountStatus{{
					AccountID: "a1", Region: "cn", Default: true, Enabled: true, Available: true, State: "idle",
					Counts: map[string]int{"albums": 5},
				}},
			})
		},
		"GET /api/v1/apple-library/albums": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{
				Kind: "albums", Items: albums, Total: len(albums), SyncedAt: &now,
			})
		},
		"POST /api/v1/apple-library/download": func(w http.ResponseWriter, r *http.Request) {
			var req client.AppleLibraryDownloadRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Preview {
				testkit.Reply(w, http.StatusOK, client.AppleLibraryDownloadResponse{
					Kind: "albums", Preview: true, Total: 5, Eligible: 5,
				})
				return
			}
			testkit.Reply(w, http.StatusOK, client.AppleLibraryDownloadResponse{
				Kind: "albums", Preview: false, Total: 5, Eligible: 5, Queued: 0, Failed: 5,
			})
		},
	})
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	run(func() bool {
		tt.Frame()
		return len(a.Store.Library.Apple.Items) == 1
	})
	tt.Frame()

	if err := tt.Click("Download all albums"); err != nil {
		t.Fatal(err)
	}
	run(func() bool {
		tt.Frame()
		return a.Store.Library.Bulk.Open && !a.Store.Library.Bulk.Loading && a.Store.Library.Bulk.Preview != nil
	})
	tt.Frame()
	if err := tt.Click("Add to queue (5)"); err != nil {
		t.Fatal(err)
	}
	run(func() bool {
		tt.Frame()
		return !a.Store.Library.Bulk.Submitting && a.Store.Library.Bulk.Err != ""
	})
	tt.Frame()
	if !a.Store.Library.Bulk.Open {
		t.Fatal("dialog closed despite total submission failure")
	}
	if !tt.HasText("Could not add 5 items to the download queue.") || !tt.HasText("Add to queue (5)") {
		t.Fatalf("expected failure banner with retryable confirm button, got %q", tt.Texts())
	}
}

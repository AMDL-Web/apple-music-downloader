package ui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestHeldCloudLibrarySSELiveInvalidation(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	sseCh := make(chan string, 8)
	var (
		mu       sync.Mutex
		jobReads int
		jobTitle = "Initial Queued Transfer"
		jobState = domain.CloudJobRunning
	)
	now := time.Now().Add(-time.Minute)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/downloads":
			testkit.Reply(w, http.StatusOK, client.DownloadList{Downloads: []domain.Job{}, EventCursor: 1})
		case "/api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			if fl != nil {
				fl.Flush()
			}
			for {
				select {
				case <-r.Context().Done():
					return
				case frame := <-sseCh:
					_, _ = fmt.Fprint(w, frame)
					if fl != nil {
						fl.Flush()
					}
				}
			}
		case "/api/v1/accounts":
			testkit.Reply(w, http.StatusOK, client.AccountList{Accounts: cloudAcceptanceAccounts()})
		case "/api/v1/wrapper/status":
			testkit.Reply(w, http.StatusOK, client.WrapperStatus{Ready: true, LoggedIn: true})
		case "/api/v1/apple-library/status":
			testkit.Reply(w, http.StatusOK, client.AppleLibraryStatus{
				Accounts: []client.AppleLibraryAccountStatus{{
					AccountID: "acc-jp", Name: "jp@example.com", Region: "jp", Default: true, Enabled: true, Available: true, State: "idle",
					Counts: map[string]int{"albums": 1},
				}},
			})
		case "/api/v1/apple-library/albums":
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{
				Kind: "albums", Total: 1, SyncedAt: &now,
				Items: []domain.AppleLibraryItem{{ID: "l.1", CatalogID: "1001", URL: "https://music.apple.com/jp/album/a/1001", Name: "Album", ArtistName: "Artist"}},
			})
		case "/api/v1/cloud-library/jobs":
			mu.Lock()
			jobReads++
			title := jobTitle
			st := jobState
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, domain.CloudJobListPage{
				Jobs: []domain.CloudJobSummary{{
					ID: "cj-sse-1", Kind: domain.CloudJobKindTransfer, AccountID: "acc-jp", TargetStorefront: "jp",
					Title: title, Status: st, TotalItems: 2, CompletedItems: 2,
				}},
				Total: 1, Limit: 50, Offset: 0,
			})
		case "/api/v1/cloud-library/tracks":
			testkit.Reply(w, http.StatusOK, domain.CloudTracksResponse{AccountID: r.URL.Query().Get("account_id"), Revision: 1})
		default:
			testkit.Reply(w, http.StatusOK, map[string]any{})
		}
	}))
	// Register srv.Close BEFORE threadApp so LIFO t.Cleanup closes Store (and its
	// SSE connection) before shutting down httptest.Server.
	t.Cleanup(srv.Close)

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	a, run := threadApp(t, remoteSettings(), c, nil)
	a.PickAudioFile = func(func(string, []byte, string)) {}
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()

	run(func() bool {
		tt.Frame()
		return a.Store.Conn.Phase == client.Live && a.Store.Server.Accounts != nil && len(a.Store.Library.Apple.Items) == 1
	})
	tt.Frame()

	if err := tt.Click("Upload to cloud"); err != nil {
		t.Fatalf("open cloud dialog: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Queue"); err != nil {
		t.Fatalf("switch to Queue tab: %v", err)
	}
	run(func() bool {
		tt.Frame()
		return tt.HasText("Initial Queued Transfer")
	})
	tt.Frame()

	// Mutate backend job and emit SSE state_invalidated for cloud_library:
	// the open Queue tab must refresh automatically without any manual Refresh button.
	mu.Lock()
	readsBefore := jobReads
	jobTitle = "SSE Updated Transfer"
	jobState = domain.CloudJobCompleted
	mu.Unlock()
	payload, _ := json.Marshal(domain.DownloadFeedMessage{
		Type:         "state_invalidated",
		Invalidation: &domain.StateInvalidation{Domain: domain.StateCloudLibrary},
	})
	sseCh <- fmt.Sprintf("event: state_invalidated\ndata: %s\n\n", payload)

	run(func() bool {
		tt.Frame()
		mu.Lock()
		defer mu.Unlock()
		return jobReads > readsBefore && tt.HasText("SSE Updated Transfer")
	})
	assertNoTesterDiagnostics(t, tt)
}

func TestHeldCloudLibraryZeroActionableTransferDisabled(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	var (
		mu         sync.Mutex
		startCalls int
	)
	a, run := demoOver(t, cloudAcceptanceBaseRoutes(cloudAcceptanceAccounts(), map[string]http.HandlerFunc{
		"POST /api/v1/cloud-library/transfers/preview": func(w http.ResponseWriter, r *http.Request) {
			var req domain.CloudTransferRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			testkit.Reply(w, http.StatusOK, domain.CloudTransferPreview{
				AccountID:        req.AccountID,
				TargetStorefront: "us",
				SourceURL:        req.URL,
				SourceStorefront: "jp",
				Title:            "Already Owned EP",
				Quality:          domain.CloudQualityStrictAAC,
				LocalCopy:        domain.CloudLocalCopyTempOnly,
				Summary: domain.CloudTransferPreviewSummary{
					Total:         4,
					CatalogAdd:    0,
					Upload:        0,
					ReuseExisting: 3,
					Unavailable:   1,
				},
			})
		},
		"POST /api/v1/cloud-library/transfers": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			startCalls++
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
		},
	}))
	a.PickAudioFile = func(func(string, []byte, string)) {}
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool {
		tt.Frame()
		return a.Store.Server.Accounts != nil && len(a.Store.Library.Apple.Items) == 1
	})
	tt.Frame()

	if err := tt.Click("Upload to cloud"); err != nil {
		t.Fatalf("open cloud dialog: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Transfer"); err != nil {
		t.Fatalf("switch to Transfer tab: %v", err)
	}
	tt.Frame()
	urlField, ok := tt.AccessByRole(ui.RoleTextField, "Apple Music link")
	if !ok {
		t.Fatalf("missing Apple Music link field")
	}
	tt.ClickAt(urlField.Bounds.Center())
	tt.Type("https://music.apple.com/jp/album/owned/777111")
	tt.Frame()
	if err := tt.Click("Preview"); err != nil {
		t.Fatalf("click Preview: %v", err)
	}
	run(func() bool {
		tt.Frame()
		return tt.HasText("Already Owned EP")
	})
	tt.Frame()

	btn, ok := tt.AccessByRole(ui.RoleButton, "Start transfer")
	if !ok {
		t.Fatalf("missing Start transfer button in %q", tt.Texts())
	}
	if !btn.Disabled {
		t.Fatalf("Start transfer must be disabled when catalog_add+upload == 0")
	}
	tt.ClickAt(btn.Bounds.Center())
	tt.Frame()
	mu.Lock()
	gotStarts := startCalls
	mu.Unlock()
	if gotStarts != 0 {
		t.Fatalf("disabled Start transfer triggered %d POST /transfers calls", gotStarts)
	}
	assertNoTesterDiagnostics(t, tt)
}

func TestHeldCloudLibraryRecordUploadEntrypoint(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	var (
		mu        sync.Mutex
		uploadReq domain.CloudUploadRequest
		called    bool
	)
	a, run := demoOver(t, cloudAcceptanceBaseRoutes(cloudAcceptanceAccounts(), map[string]http.HandlerFunc{
		"POST /api/v1/cloud-library/uploads": func(w http.ResponseWriter, r *http.Request) {
			var req domain.CloudUploadRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			uploadReq = req
			called = true
			mu.Unlock()
			testkit.Reply(w, http.StatusAccepted, domain.CloudJobDetail{
				JobSummary: domain.CloudJobSummary{
					ID: "cj-rec-1", Kind: domain.CloudJobKindUploadLibrary, AccountID: req.AccountID,
					Title: "Completed Album", Status: domain.CloudJobQueued, TotalItems: 3,
				},
			})
		},
	}))
	a.PickAudioFile = func(func(string, []byte, string)) {}
	a.Screen = ScreenQueue
	a.Tab = int(store.TabDone)
	now := time.Now()
	a.Store.SeedQueue([]store.Record{
		{
			Ref:        domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-done-42"},
			Name:       "Completed Album",
			By:         "Local Artist",
			Rollup:     domain.Rollup{State: domain.RecordComplete, TracksWanted: 3, TracksDone: 3},
			ResolvedAt: true,
			ActivityAt: now,
		},
		{
			Ref:        domain.ResourceRef{Kind: domain.ResourceMusicVideo, ID: "mv-done-99"},
			Name:       "Completed MV",
			By:         "Local Artist",
			Rollup:     domain.Rollup{State: domain.RecordComplete, TracksWanted: 1, TracksDone: 1},
			ResolvedAt: true,
			ActivityAt: now.Add(-time.Minute),
		},
	})
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool {
		tt.Frame()
		return a.Store.Server.Accounts != nil && tt.HasText("Completed Album")
	})
	tt.Frame()

	// Click More actions on the completed album row.
	if err := tt.Click("More actions"); err != nil {
		t.Fatalf("click More actions on first row (Completed Album): %v in %q", err, tt.Texts())
	}
	tt.Frame()
	if !tt.HasText("Upload to cloud…") {
		t.Fatalf("expected Upload to cloud… in completed album record menu, got %q", tt.Texts())
	}
	if err := tt.Click("Upload to cloud…"); err != nil {
		t.Fatalf("click Upload to cloud…: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Cloud library") || !tt.HasText("Completed Album") {
		t.Fatalf("expected Cloud library dialog pre-bound to Completed Album, got %q", tt.Texts())
	}
	if err := tt.Click("us@example.com · US"); err != nil {
		t.Fatalf("select US account: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Start upload"); err != nil {
		t.Fatalf("click Start upload: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		tt.Frame()
		mu.Lock()
		defer mu.Unlock()
		return called
	})

	mu.Lock()
	got := uploadReq
	mu.Unlock()
	if got.AccountID != "acc-us" || got.Library == nil || got.Library.Kind != "albums" || got.Library.ID != "alb-done-42" {
		t.Fatalf("POST /uploads library payload = %+v, want account_id=acc-us library={albums alb-done-42}", got)
	}
	assertNoTesterDiagnostics(t, tt)
}

func TestHeldCloudLibraryFourLocaleRendering(t *testing.T) {
	// Not t.Parallel(): setTestLocale mutates process-wide MYGO_LOCALE.
	ui.TakeTurn(t)

	for _, loc := range []string{"en", "zh-Hans", "zh-Hant", "ja"} {
		t.Run(loc, func(t *testing.T) {
			setTestLocale(t, loc)
			a, run := demoOver(t, cloudAcceptanceBaseRoutes(cloudAcceptanceAccounts(), nil))
			a.PickAudioFile = func(func(string, []byte, string)) {}
			a.Go(ScreenLibrary)
			tt := stillTester(a.View, 1280, 800)
			defer func() {
				tt.SetLocale("")
				tt.Close()
			}()
			tt.SetLocale(loc)
			run(func() bool {
				tt.Frame()
				return a.Store.Server.Accounts != nil && len(a.Store.Library.Apple.Items) == 1
			})
			tt.Frame()

			// With eligible native accounts, the Library header must render a localized
			// Upload button alongside Download all & Sync now (at least 3 buttons in top bar).
			// Verify in English that Upload to cloud opens the dialog cleanly, and in every
			// locale that at least 3 header action buttons exist at Y < 80 DIP with no key leak.
			headerBtns := 0
			for _, node := range tt.Access().Nodes {
				if node.Role == ui.RoleButton && node.Bounds.Y >= 0 && node.Bounds.Y < 80 && node.Bounds.X > 300 {
					headerBtns++
				}
			}
			if headerBtns < 3 {
				t.Fatalf("[%s] expected at least 3 header action buttons (Upload + Download all + Sync now), got %d in %q", loc, headerBtns, tt.Texts())
			}
			for _, txt := range tt.Texts() {
				if txt == "cloudLibrary" || txt == "MISSING" {
					t.Errorf("[%s] untranslated key %q", loc, txt)
				}
			}
			assertNoTesterDiagnostics(t, tt)
		})
	}
}

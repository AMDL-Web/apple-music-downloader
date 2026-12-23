package ui

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func cloudAcceptanceAccounts() []client.Account {
	return []client.Account{
		{ID: "acc-jp", Name: "jp@example.com", Region: "jp", Default: true, Enabled: true, AppleLibrary: true, State: client.AccountActive},
		{ID: "acc-us", Name: "us@example.com", Region: "us", Default: false, Enabled: true, AppleLibrary: true, State: client.AccountActive},
	}
}

func cloudAcceptanceBaseRoutes(accounts []client.Account, extra map[string]http.HandlerFunc) map[string]http.HandlerFunc {
	now := time.Now().Add(-2 * time.Minute)
	routes := map[string]http.HandlerFunc{
		"GET /api/v1/accounts": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AccountList{Accounts: accounts})
		},
		"GET /api/v1/wrapper/status": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.WrapperStatus{Ready: true, LoggedIn: len(accounts) > 0})
		},
		"GET /api/v1/apple-library/status": func(w http.ResponseWriter, _ *http.Request) {
			var list []client.AppleLibraryAccountStatus
			for _, acct := range accounts {
				if acct.State == client.AccountActive && acct.Enabled && acct.AppleLibrary {
					list = append(list, client.AppleLibraryAccountStatus{
						AccountID: acct.ID,
						Name:      acct.Name,
						Region:    acct.Region,
						Default:   acct.Default,
						Enabled:   true,
						Available: true,
						State:     "idle",
						Counts:    map[string]int{"albums": 1, "songs": 0, "playlists": 0},
					})
				}
			}
			testkit.Reply(w, http.StatusOK, client.AppleLibraryStatus{Accounts: list})
		},
		"GET /api/v1/apple-library/albums": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{
				Kind: "albums",
				Items: []domain.AppleLibraryItem{
					{ID: "l.1", CatalogID: "1001", URL: "https://music.apple.com/jp/album/a/1001", Name: "Sample Album", ArtistName: "Sample Artist"},
				},
				Total:    1,
				SyncedAt: &now,
			})
		},
		"GET /api/v1/cloud-library/jobs": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, domain.CloudJobListPage{Jobs: []domain.CloudJobSummary{}, Total: 0, Limit: 50, Offset: 0})
		},
		"GET /api/v1/cloud-library/tracks": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, domain.CloudTracksResponse{
				AccountID: r.URL.Query().Get("account_id"),
				Revision:  1,
				Tracks:    []domain.CloudTrack{},
			})
		},
	}
	for k, h := range extra {
		routes[k] = h
	}
	return routes
}

func assertNoTesterDiagnostics(t *testing.T, tt *ui.Tester) {
	t.Helper()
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

func TestCloudLibraryAcceptance_VisibilityAndAccountGating(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	// 1. Degraded/disabled local accounts only -> Upload to cloud must stay hidden.
	degraded := []client.Account{
		{ID: "locked", Name: "locked@example.com", Region: "jp", Enabled: true, AppleLibrary: true, State: client.AccountActive, Locked: true},
		{ID: "relogin", Name: "relogin@example.com", Region: "us", Enabled: true, AppleLibrary: true, State: client.AccountActive, NeedsLogin: true},
		{ID: "disabled", Name: "off@example.com", Region: "jp", Enabled: false, AppleLibrary: true, State: client.AccountActive},
	}
	a, run := demoOver(t, cloudAcceptanceBaseRoutes(degraded, nil))
	a.PickAudioFile = func(func(string, []byte, string)) {}
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool {
		tt.Frame()
		return a.Store.Server.Accounts != nil
	})
	tt.Frame()
	if tt.HasText("Upload to cloud") {
		t.Fatalf("Upload to cloud must be hidden without an eligible native account, got %q", tt.Texts())
	}
	assertNoTesterDiagnostics(t, tt)

	// 2. Browser standalone demo mode -> hidden even when accounts exist.
	a2, run2 := demoOver(t, cloudAcceptanceBaseRoutes(cloudAcceptanceAccounts(), nil))
	a2.BrowserDemo = &BrowserDemo{}
	a2.PickAudioFile = func(func(string, []byte, string)) {}
	a2.Go(ScreenLibrary)
	tt2 := stillTester(a2.View, 1280, 800)
	defer tt2.Close()
	run2(func() bool {
		tt2.Frame()
		return a2.Store.Server.Accounts != nil && len(a2.Store.Library.Apple.Items) == 1
	})
	tt2.Frame()
	if tt2.HasText("Upload to cloud") {
		t.Fatalf("Upload to cloud must be hidden in browser standalone mode, got %q", tt2.Texts())
	}
	assertNoTesterDiagnostics(t, tt2)

	// 3. Active native accounts -> visible on Library header.
	a3, run3 := demoOver(t, cloudAcceptanceBaseRoutes(cloudAcceptanceAccounts(), nil))
	a3.PickAudioFile = func(func(string, []byte, string)) {}
	a3.Go(ScreenLibrary)
	tt3 := stillTester(a3.View, 1280, 800)
	defer tt3.Close()
	run3(func() bool {
		tt3.Frame()
		return a3.Store.Server.Accounts != nil && len(a3.Store.Library.Apple.Items) == 1
	})
	tt3.Frame()
	if !tt3.HasText("Upload to cloud") {
		t.Fatalf("expected Upload to cloud button in Library header, got %q", tt3.Texts())
	}
	assertNoTesterDiagnostics(t, tt3)
}

func TestCloudLibraryAcceptance_FileUploadFlow(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	var (
		mu             sync.Mutex
		gotAccountID   string
		gotAllowDup    string
		gotFileName    string
		gotFilePayload string
		uploadCalls    int
	)
	a, run := demoOver(t, cloudAcceptanceBaseRoutes(cloudAcceptanceAccounts(), map[string]http.HandlerFunc{
		"POST /api/v1/cloud-library/uploads/file": func(w http.ResponseWriter, r *http.Request) {
			mr, err := r.MultipartReader()
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			var acct, dup, fname, payload string
			for {
				p, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				b, _ := io.ReadAll(p)
				switch p.FormName() {
				case "account_id":
					acct = string(b)
				case "allow_duplicate":
					dup = string(b)
				case "file":
					fname = p.FileName()
					payload = string(b)
				}
			}
			mu.Lock()
			gotAccountID = acct
			gotAllowDup = dup
			gotFileName = fname
			gotFilePayload = payload
			uploadCalls++
			mu.Unlock()
			testkit.Reply(w, http.StatusAccepted, domain.CloudJobDetail{
				JobSummary: domain.CloudJobSummary{
					ID:               "cj-upload-1",
					Kind:             domain.CloudJobKindUploadFiles,
					AccountID:        acct,
					TargetStorefront: "us",
					Title:            fname,
					Status:           domain.CloudJobQueued,
					TotalItems:       1,
				},
			})
		},
	}))
	a.PickAudioFile = func(done func(name string, data []byte, err string)) {
		done("demo-track.m4a", []byte("FAKE-M4A-DATA"), "")
	}
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool {
		tt.Frame()
		return a.Store.Server.Accounts != nil && len(a.Store.Library.Apple.Items) == 1
	})
	tt.Frame()

	if err := tt.Click("Upload to cloud"); err != nil {
		t.Fatalf("click Upload to cloud: %v in %q", err, tt.Texts())
	}
	tt.Frame()
	if !tt.HasText("Cloud library") {
		t.Fatalf("expected Cloud library dialog, got %q", tt.Texts())
	}

	// Pick explicit US target account.
	if err := tt.Click("us@example.com · US"); err != nil {
		t.Fatalf("select target account US: %v in %q", err, tt.Texts())
	}
	tt.Frame()

	// Pick audio file via callback.
	if err := tt.Click("Choose audio file"); err != nil {
		t.Fatalf("click Choose audio file: %v in %q", err, tt.Texts())
	}
	tt.Frame()
	if !tt.HasText("demo-track.m4a") {
		t.Fatalf("expected selected filename demo-track.m4a, got %q", tt.Texts())
	}

	if err := tt.Click("Allow duplicate upload"); err != nil {
		t.Fatalf("toggle Allow duplicate upload: %v in %q", err, tt.Texts())
	}
	tt.Frame()

	if err := tt.Click("Start upload"); err != nil {
		t.Fatalf("click Start upload: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		tt.Frame()
		mu.Lock()
		defer mu.Unlock()
		return uploadCalls == 1
	})
	tt.Frame()

	mu.Lock()
	defer mu.Unlock()
	if gotAccountID != "acc-us" {
		t.Errorf("multipart account_id = %q, want acc-us", gotAccountID)
	}
	if gotAllowDup != "true" {
		t.Errorf("multipart allow_duplicate = %q, want true", gotAllowDup)
	}
	if gotFileName != "demo-track.m4a" || gotFilePayload != "FAKE-M4A-DATA" {
		t.Errorf("multipart file = (%q, %q), want (demo-track.m4a, FAKE-M4A-DATA)", gotFileName, gotFilePayload)
	}
	assertNoTesterDiagnostics(t, tt)
}

func TestCloudLibraryAcceptance_CrossRegionTransferPreviewAndStart(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	var (
		mu          sync.Mutex
		previewReqs []domain.CloudTransferRequest
		startReqs   []domain.CloudTransferRequest
	)
	a, run := demoOver(t, cloudAcceptanceBaseRoutes(cloudAcceptanceAccounts(), map[string]http.HandlerFunc{
		"POST /api/v1/cloud-library/transfers/preview": func(w http.ResponseWriter, r *http.Request) {
			var req domain.CloudTransferRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			previewReqs = append(previewReqs, req)
			mu.Unlock()
			q := req.Quality
			if q == "" {
				q = domain.CloudQualityStrictAAC
			}
			lc := req.LocalCopy
			if lc == "" {
				lc = domain.CloudLocalCopyTempOnly
			}
			var warns []string
			if q == domain.CloudQualityLosslessALAC {
				warns = []string{"Direct ALAC upload may fail to play on some devices."}
			}
			testkit.Reply(w, http.StatusOK, domain.CloudTransferPreview{
				AccountID:        req.AccountID,
				TargetStorefront: "us",
				SourceURL:        req.URL,
				SourceStorefront: "jp",
				SourceAccountID:  "acc-jp",
				Title:            "JP Exclusive EP",
				ArtistName:       "Test Artist",
				Quality:          q,
				LocalCopy:        lc,
				CatalogPolicy:    domain.CloudCatalogPreferTarget,
				Warnings:         warns,
				Summary: domain.CloudTransferPreviewSummary{
					Total:         3,
					CatalogAdd:    2,
					Upload:        1,
					ReuseExisting: 0,
					Unavailable:   0,
				},
			})
		},
		"POST /api/v1/cloud-library/transfers": func(w http.ResponseWriter, r *http.Request) {
			var req domain.CloudTransferRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			startReqs = append(startReqs, req)
			mu.Unlock()
			testkit.Reply(w, http.StatusAccepted, domain.CloudJobDetail{
				JobSummary: domain.CloudJobSummary{
					ID:               "cj-transfer-1",
					Kind:             domain.CloudJobKindTransfer,
					AccountID:        req.AccountID,
					TargetStorefront: "us",
					SourceStorefront: "jp",
					SourceURL:        req.URL,
					Title:            "JP Exclusive EP",
					Status:           domain.CloudJobQueued,
					TotalItems:       3,
				},
			})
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
	if err := tt.Click("us@example.com · US"); err != nil {
		t.Fatalf("select target account: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Transfer"); err != nil {
		t.Fatalf("switch to Transfer tab: %v in %q", err, tt.Texts())
	}
	tt.Frame()

	urlField, ok := tt.AccessByRole(ui.RoleTextField, "Apple Music link")
	if !ok {
		t.Fatalf("missing Apple Music link text field in %q", tt.Texts())
	}
	tt.ClickAt(urlField.Bounds.Center())
	tt.Type("https://music.apple.com/jp/album/jp-exclusive-ep/999001")
	tt.Frame()

	if err := tt.Click("Preview"); err != nil {
		t.Fatalf("click Preview: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		tt.Frame()
		mu.Lock()
		defer mu.Unlock()
		return len(previewReqs) == 1 && tt.HasText("JP Exclusive EP")
	})
	tt.Frame()

	mu.Lock()
	p0 := previewReqs[0]
	mu.Unlock()
	if p0.AccountID != "acc-us" || p0.Quality != domain.CloudQualityStrictAAC || p0.LocalCopy != domain.CloudLocalCopyTempOnly {
		t.Errorf("default preview request = %+v, want acc-us / strict_aac / temp_only", p0)
	}
	if !tt.HasText("JP → US") {
		t.Errorf("expected JP → US storefront route in preview, got %q", tt.Texts())
	}

	// Switch to ALAC and verify inline compatibility warning appears.
	if err := tt.Click("ALAC"); err != nil {
		t.Fatalf("click ALAC: %v in %q", err, tt.Texts())
	}
	tt.Frame()
	foundALACWarn := false
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "ALAC") && (strings.Contains(strings.ToLower(txt), "compat") || strings.Contains(strings.ToLower(txt), "device") || strings.Contains(strings.ToLower(txt), "risk") || strings.Contains(strings.ToLower(txt), "direct")) {
			foundALACWarn = true
			break
		}
	}
	if !foundALACWarn {
		t.Errorf("expected inline ALAC compatibility warning after selecting ALAC, got %q", tt.Texts())
	}

	if err := tt.Click("Keep in library"); err != nil {
		t.Fatalf("click Keep in library: %v in %q", err, tt.Texts())
	}
	tt.Frame()

	plField, ok := tt.AccessByRole(ui.RoleTextField, "Playlist name (optional)")
	if !ok {
		t.Fatalf("missing Playlist name (optional) text field in %q", tt.Texts())
	}
	tt.ClickAt(plField.Bounds.Center())
	tt.Type("JP Exclusives")
	tt.Frame()

	if err := tt.Click("Start transfer"); err != nil {
		t.Fatalf("click Start transfer: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		tt.Frame()
		mu.Lock()
		defer mu.Unlock()
		return len(startReqs) == 1
	})
	tt.Frame()

	mu.Lock()
	s0 := startReqs[0]
	mu.Unlock()
	if s0.AccountID != "acc-us" || s0.Quality != domain.CloudQualityLosslessALAC || s0.LocalCopy != domain.CloudLocalCopyKeepLocal || s0.CreatePlaylistName != "JP Exclusives" {
		t.Errorf("start transfer request = %+v, want acc-us / lossless_alac / keep_local / JP Exclusives", s0)
	}
	assertNoTesterDiagnostics(t, tt)
}

func TestCloudLibraryAcceptance_JobsAndUploadedTracksManagement(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	var (
		mu          sync.Mutex
		cancelledID string
		retriedID   string
		deletedID   string
		editReq     domain.CloudEditTracksRequest
		deleteReq   domain.CloudDeleteTracksRequest
		tracks      = []domain.CloudTrack{
			{CloudID: 7001, UniversalID: "i.UP7001", Title: "My Demo Track", Artist: "Indie Artist", Album: "Demo EP", DurationMS: 185000, Format: "m4a", MatchStatus: 4},
		}
	)
	a, run := demoOver(t, cloudAcceptanceBaseRoutes(cloudAcceptanceAccounts(), map[string]http.HandlerFunc{
		"GET /api/v1/cloud-library/jobs": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, domain.CloudJobListPage{
				Jobs: []domain.CloudJobSummary{
					{ID: "job-run", Kind: domain.CloudJobKindTransfer, AccountID: "acc-us", TargetStorefront: "us", Title: "Running Transfer", Status: domain.CloudJobRunning, TotalItems: 4, CompletedItems: 1},
					{ID: "job-fail", Kind: domain.CloudJobKindUploadFiles, AccountID: "acc-us", TargetStorefront: "us", Title: "Failed Upload", Status: domain.CloudJobFailed, TotalItems: 1, FailedItems: 1, Error: "network timeout"},
					{ID: "job-done", Kind: domain.CloudJobKindUploadFiles, AccountID: "acc-us", TargetStorefront: "us", Title: "Finished Upload", Status: domain.CloudJobCompleted, TotalItems: 2, CompletedItems: 2, UploadedItems: 2},
				},
				Total: 3, Limit: 50, Offset: 0,
			})
		},
		"POST /api/v1/cloud-library/jobs/job-run/cancel": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			cancelledID = "job-run"
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, domain.CloudJobDetail{JobSummary: domain.CloudJobSummary{ID: "job-run", Status: domain.CloudJobCancelled}})
		},
		"POST /api/v1/cloud-library/jobs/job-fail/retry": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			retriedID = "job-fail"
			mu.Unlock()
			testkit.Reply(w, http.StatusAccepted, domain.CloudJobDetail{JobSummary: domain.CloudJobSummary{ID: "job-fail", Status: domain.CloudJobQueued}})
		},
		"DELETE /api/v1/cloud-library/jobs/job-done": func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			deletedID = "job-done"
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		},
		"GET /api/v1/cloud-library/tracks": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			list := append([]domain.CloudTrack(nil), tracks...)
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, domain.CloudTracksResponse{
				AccountID: r.URL.Query().Get("account_id"),
				Revision:  5,
				Tracks:    list,
			})
		},
		"PATCH /api/v1/cloud-library/tracks": func(w http.ResponseWriter, r *http.Request) {
			var req domain.CloudEditTracksRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			editReq = req
			if len(req.Edits) == 1 && req.Edits[0].Title != nil && len(tracks) > 0 {
				tracks[0].Title = *req.Edits[0].Title
			}
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, domain.CloudEditTracksResponse{AccountID: req.AccountID, Revision: 6, Updated: len(req.Edits)})
		},
		"DELETE /api/v1/cloud-library/tracks": func(w http.ResponseWriter, r *http.Request) {
			var req domain.CloudDeleteTracksRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			deleteReq = req
			tracks = nil
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, domain.CloudDeleteTracksResponse{AccountID: req.AccountID, Revision: 7, Deleted: len(req.CloudIDs)})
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
	if err := tt.Click("us@example.com · US"); err != nil {
		t.Fatalf("select US account: %v", err)
	}
	tt.Frame()

	// 1. Queue tab: verify Cancel / Retry / Delete job actions.
	if err := tt.Click("Queue"); err != nil {
		t.Fatalf("switch to Queue tab: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		tt.Frame()
		return tt.HasText("Running Transfer") && tt.HasText("Failed Upload") && tt.HasText("Finished Upload")
	})
	tt.Frame()

	if err := tt.Click("Cancel"); err != nil {
		t.Fatalf("click Cancel on running job: %v in %q", err, tt.Texts())
	}
	tt.Frame()
	if err := tt.Click("Retry"); err != nil {
		t.Fatalf("click Retry on failed job: %v in %q", err, tt.Texts())
	}
	tt.Frame()
	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("click Delete on finished job: %v in %q", err, tt.Texts())
	}
	tt.Frame()
	run(func() bool {
		tt.Frame()
		mu.Lock()
		defer mu.Unlock()
		return cancelledID == "job-run" && retriedID == "job-fail" && deletedID == "job-done"
	})

	// 2. Uploaded tab: verify Rename and Confirm Delete.
	if err := tt.Click("Uploaded"); err != nil {
		t.Fatalf("switch to Uploaded tab: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		tt.Frame()
		return tt.HasText("My Demo Track")
	})
	tt.Frame()

	if err := tt.Click("Rename"); err != nil {
		t.Fatalf("click Rename: %v in %q", err, tt.Texts())
	}
	tt.Frame()
	titleField, ok := tt.AccessByRole(ui.RoleTextField, "Track title")
	if !ok {
		t.Fatalf("missing Track title input after Rename, got %q", tt.Texts())
	}
	tt.ClickAt(titleField.Bounds.Center())
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("Renamed Demo Track")
	tt.Frame()
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("click Save: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		tt.Frame()
		mu.Lock()
		defer mu.Unlock()
		return editReq.AccountID == "acc-us" && tt.HasText("Renamed Demo Track")
	})
	tt.Frame()

	mu.Lock()
	if len(editReq.Edits) != 1 || editReq.Edits[0].CloudID != 7001 || editReq.Edits[0].Title == nil || *editReq.Edits[0].Title != "Renamed Demo Track" {
		t.Errorf("PATCH tracks request = %+v", editReq)
	}
	mu.Unlock()

	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("click Delete on uploaded track: %v in %q", err, tt.Texts())
	}
	tt.Frame()
	if err := tt.Click("Confirm delete"); err != nil {
		t.Fatalf("click Confirm delete: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		tt.Frame()
		mu.Lock()
		defer mu.Unlock()
		return deleteReq.AccountID == "acc-us" && len(deleteReq.CloudIDs) == 1 && deleteReq.CloudIDs[0] == 7001
	})
	assertNoTesterDiagnostics(t, tt)
}

func TestCloudLibraryAcceptance_AlbumPageTransferEntrypoint(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	var (
		mu         sync.Mutex
		previewReq domain.CloudTransferRequest
		called     bool
	)
	const albumURL = "https://music.apple.com/jp/album/catalog-demo/555111"
	a, run := demoOver(t, cloudAcceptanceBaseRoutes(cloudAcceptanceAccounts(), map[string]http.HandlerFunc{
		"GET /api/v1/albums/555111": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.Album{
				ID:         "555111",
				Storefront: "jp",
				URL:        albumURL,
				Title:      "Catalog Demo Album",
				ArtistName: "JP Artist",
				TrackCount: 1,
				Tracks: []client.AlbumTrack{
					{ID: "s1", TrackNumber: 1, Name: "Track One", ArtistName: "JP Artist", DurationMS: 200000},
				},
			})
		},
		"POST /api/v1/cloud-library/transfers/preview": func(w http.ResponseWriter, r *http.Request) {
			var req domain.CloudTransferRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			previewReq = req
			called = true
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, domain.CloudTransferPreview{
				AccountID:        req.AccountID,
				TargetStorefront: "jp",
				SourceURL:        req.URL,
				SourceStorefront: "jp",
				Title:            "Catalog Demo Album",
				Quality:          domain.CloudQualityStrictAAC,
				LocalCopy:        domain.CloudLocalCopyTempOnly,
				Summary:          domain.CloudTransferPreviewSummary{Total: 1, Upload: 1},
			})
		},
	}))
	a.PickAudioFile = func(func(string, []byte, string)) {}
	a.OpenAlbum(client.SearchHit{
		Type:       "album",
		ID:         "555111",
		Name:       "Catalog Demo Album",
		ArtistName: "JP Artist",
		URL:        albumURL,
	})
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool {
		tt.Frame()
		return a.Store.Server.Accounts != nil && a.Store.Search.Album.Status == store.SearchReady
	})
	tt.Frame()

	btn, ok := tt.AccessByRole(ui.RoleButton, "Transfer to cloud")
	if !ok {
		t.Fatalf("expected Transfer to cloud action on catalog album page, got texts %q", tt.Texts())
	}
	tt.ClickAt(btn.Bounds.Center())
	run(func() bool {
		tt.Frame()
		mu.Lock()
		defer mu.Unlock()
		return called && tt.HasText("Cloud library")
	})
	tt.Frame()

	mu.Lock()
	got := previewReq
	mu.Unlock()
	if got.URL != albumURL || got.AccountID == "" {
		t.Errorf("auto-triggered preview request = %+v, want url=%q and non-empty account_id", got, albumURL)
	}
	assertNoTesterDiagnostics(t, tt)
}

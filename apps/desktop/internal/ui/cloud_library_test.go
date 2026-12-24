package ui

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func cloudRedesignAccounts() []client.Account {
	return []client.Account{
		{ID: "acc-cn", Name: "cn@example.com", Region: "cn", Default: true, Enabled: true, AppleLibrary: true, State: client.AccountActive},
		{ID: "acc-jp", Name: "jp@example.com", Region: "jp", Default: false, Enabled: true, AppleLibrary: true, State: client.AccountActive},
	}
}

func cloudRedesignRoutes(accounts []client.Account, extra map[string]http.HandlerFunc) map[string]http.HandlerFunc {
	routes := map[string]http.HandlerFunc{
		"GET /api/v1/accounts": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, 200, map[string]any{"accounts": accounts})
		},
		"GET /api/v1/apple-library/status": func(w http.ResponseWriter, _ *http.Request) {
			var entries []map[string]any
			for _, a := range accounts {
				entries = append(entries, map[string]any{
					"account_id": a.ID, "name": a.Name, "region": a.Region, "default": a.Default, "enabled": a.Enabled,
					"available": true, "state": "idle",
				})
			}
			testkit.Reply(w, 200, map[string]any{"accounts": entries})
		},
		"GET /api/v1/apple-library/albums": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, 200, map[string]any{"kind": "albums", "total": 0, "items": []any{}})
		},
		"GET /api/v1/cloud-library/jobs": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, 200, domain.CloudJobListPage{Jobs: []domain.CloudJobSummary{}})
		},
		"GET /api/v1/cloud-library/tracks": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, 200, domain.CloudTracksResponse{AccountID: r.URL.Query().Get("account_id"), Tracks: []domain.CloudTrack{}})
		},
	}
	for k, v := range extra {
		routes[k] = v
	}
	return routes
}

func sampleTestMP3(title string) []byte {
	frameLen := len(title) + 1
	id3Len := 10 + frameLen
	hdr := []byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, byte(id3Len), 'T', 'I', 'T', '2', 0, 0, 0, byte(frameLen), 0, 0, 3}
	buf := append(hdr, []byte(title)...)
	payload := make([]byte, 834)
	copy(payload[0:], "\xff\xfb\x90\x00")
	copy(payload[417:], "\xff\xfb\x90\x00")
	return append(buf, payload...)
}

func TestCloudLibraryMenuUploadDuplicatePromptAndSidebarCard(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	var dupHit atomic.Bool
	dupHit.Store(true)
	var gotAllowDup string
	var gotMetadata string
	var activeJobs atomic.Int32

	a, run := demoOver(t, cloudRedesignRoutes(cloudRedesignAccounts(), map[string]http.HandlerFunc{
		"POST /api/v1/cloud-library/uploads/check": func(w http.ResponseWriter, r *http.Request) {
			var req domain.CloudUploadCheckRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			resp := domain.CloudUploadCheckResponse{AccountID: req.AccountID, Total: len(req.FileSHA256)}
			if dupHit.Load() {
				resp.Duplicates = []domain.CloudUploadDuplicate{{Key: req.FileSHA256[0], CloudID: 7, Title: "Sweet Escape"}}
			}
			testkit.Reply(w, 200, resp)
		},
		"POST /api/v1/cloud-library/uploads/file": func(w http.ResponseWriter, r *http.Request) {
			mr, err := r.MultipartReader()
			if err != nil {
				t.Error(err)
			}
			for {
				p, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Error(err)
					break
				}
				b, _ := io.ReadAll(p)
				switch p.FormName() {
				case "allow_duplicate":
					gotAllowDup = string(b)
				case "metadata":
					gotMetadata = string(b)
				}
			}
			activeJobs.Store(1)
			testkit.Reply(w, http.StatusAccepted, domain.CloudJobDetail{
				JobSummary: domain.CloudJobSummary{ID: "up-1", Kind: domain.CloudJobKindUploadFiles, AccountID: "acc-cn", Title: "Sweet Edited", Status: domain.CloudJobRunning, TotalItems: 1},
			})
		},
		"GET /api/v1/cloud-library/jobs": func(w http.ResponseWriter, _ *http.Request) {
			var jobs []domain.CloudJobSummary
			if activeJobs.Load() == 1 {
				jobs = []domain.CloudJobSummary{{ID: "up-1", Kind: domain.CloudJobKindUploadFiles, AccountID: "acc-cn", Title: "Sweet Edited", Status: domain.CloudJobRunning, TotalItems: 1, CompletedItems: 0}}
			}
			testkit.Reply(w, 200, domain.CloudJobListPage{Jobs: jobs})
		},
	}))

	mp3 := sampleTestMP3("Sweet Escape")
	a.PickAudioFiles = func(done func(AudioSelection)) {
		done(AudioSelection{Files: []PickedAudioFile{{Name: "sweet.mp3", Data: mp3, Size: int64(len(mp3))}}})
	}
	a.PickAudioFolder = func(func(AudioSelection)) {}
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool {
		tt.Frame()
		return len(a.Store.CloudAccounts()) == 2 && tt.HasText("Upload to cloud")
	})
	tt.Frame()
	if tt.HasText("Uploaded") {
		t.Fatalf("library top bar must not show standalone Uploaded button: %q", tt.Texts())
	}

	// Library "Upload to cloud" opens the upload dialog directly (zero intermediate menu).
	if err := tt.Click("Upload to cloud"); err != nil {
		t.Fatalf("open upload dialog: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Drop audio files or an album folder") || !tt.HasText("Choose files") || !tt.HasText("Choose folder") {
		t.Fatalf("expected direct upload dialog with drop zone + file/folder buttons, got: %q", tt.Texts())
	}
	// Uploaded history button lives in the upload modal's bottom-left footer, aligned with Cancel.
	upBtn, ok := tt.AccessByRole(ui.RoleButton, "Uploaded")
	if !ok || upBtn.Offscreen {
		t.Fatalf("expected Uploaded button inside upload dialog footer: %q", tt.Texts())
	}
	cancelBtn, ok := tt.AccessByRole(ui.RoleButton, "Cancel")
	if !ok || cancelBtn.Offscreen {
		t.Fatalf("expected Cancel button inside upload dialog footer: %q", tt.Texts())
	}
	if upBtn.Bounds.X >= cancelBtn.Bounds.X {
		t.Errorf("Uploaded button should be at bottom-left before Cancel: uploaded=%+v cancel=%+v", upBtn.Bounds, cancelBtn.Bounds)
	}
	if diff := upBtn.Bounds.Y - cancelBtn.Bounds.Y; diff < -4 || diff > 4 {
		t.Errorf("Uploaded and Cancel buttons should share footer baseline: uploaded=%+v cancel=%+v", upBtn.Bounds, cancelBtn.Bounds)
	}

	if err := tt.Click("Choose files"); err != nil {
		t.Fatalf("choose files: %v", err)
	}
	run(func() bool {
		tt.Frame()
		return a.Store.Cloud != nil && !a.Store.Cloud.CheckingDuplicate && tt.HasText("Upload anyway")
	})
	tt.Frame()
	if tt.HasText("Allow duplicate upload") {
		t.Fatal("permanent Allow duplicate upload toggle should be removed")
	}

	// Clicking bottom-left "Uploaded" switches in-place to Uploaded tracks and Back restores the staged draft.
	if err := tt.Click("Uploaded"); err != nil {
		t.Fatalf("open uploaded tracks from upload dialog: %v", err)
	}
	run(func() bool { tt.Frame(); return a.sig.cloudOpen.Peek() && tt.HasText("Uploaded tracks") })
	if err := tt.Click("Back"); err != nil {
		t.Fatalf("return from uploaded tracks to upload dialog: %v", err)
	}
	run(func() bool {
		tt.Frame()
		return a.sig.cloudOpen.Peek() && tt.HasText("Sweet Escape") && tt.HasText("Upload anyway")
	})

	// Expand metadata and edit Title before uploading.
	if err := tt.Click("Edit metadata"); err != nil {
		t.Fatalf("expand metadata: %v", err)
	}
	tt.Frame()
	a.cloud.upload.items[0].meta.title.Set("Sweet Edited")
	tt.Frame()

	// Submit duplicate override -> closes dialog and shows left-bottom sidebar card.
	if err := tt.Click("Upload anyway"); err != nil {
		t.Fatalf("submit upload: %v", err)
	}
	run(func() bool {
		tt.Frame()
		return !a.sig.cloudOpen.Peek() && len(a.Store.CloudActivity.Active) == 1 && tt.HasText("Uploading · 0/1")
	})
	if gotAllowDup != "true" || !strings.Contains(gotMetadata, `"title":"Sweet Edited"`) {
		t.Fatalf("allow_duplicate=%q metadata=%q", gotAllowDup, gotMetadata)
	}

	// Reopening Upload modal -> bottom-left "Uploaded" opens uploaded tracks modal cleanly.
	if err := tt.Click("Upload to cloud"); err != nil {
		t.Fatalf("reopen upload dialog: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Uploaded"); err != nil {
		t.Fatalf("open uploaded tracks: %v", err)
	}
	run(func() bool { tt.Frame(); return a.sig.cloudOpen.Peek() && tt.HasText("Uploaded tracks") })
}

func TestCloudFolderDropMultiTrackBatchAndPartialDuplicateSkip(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	mp3One := sampleTestMP3("Track One")
	mp3Two := sampleTestMP3("Track Two")
	mp3Three := sampleTestMP3("Track Three")

	var batchFiles []string
	var batchJobTitle string
	var batchMeta string
	var batchItemMeta string
	var batchAllowDup string

	a, run := demoOver(t, cloudRedesignRoutes(cloudRedesignAccounts(), map[string]http.HandlerFunc{
		"POST /api/v1/cloud-library/uploads/check": func(w http.ResponseWriter, r *http.Request) {
			var req domain.CloudUploadCheckRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			// Mark first track as already uploaded so partial-duplicate skip activates.
			var dups []domain.CloudUploadDuplicate
			if len(req.FileSHA256) > 0 {
				dups = append(dups, domain.CloudUploadDuplicate{Key: req.FileSHA256[0], CloudID: 9, Title: "Track One"})
			}
			testkit.Reply(w, 200, domain.CloudUploadCheckResponse{
				AccountID:  req.AccountID,
				Total:      len(req.FileSHA256),
				Duplicates: dups,
			})
		},
		"POST /api/v1/cloud-library/uploads/batch": func(w http.ResponseWriter, r *http.Request) {
			mr, err := r.MultipartReader()
			if err != nil {
				t.Error(err)
			}
			for {
				p, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Error(err)
					break
				}
				b, _ := io.ReadAll(p)
				switch p.FormName() {
				case "file":
					batchFiles = append(batchFiles, p.FileName())
				case "job_title":
					batchJobTitle = string(b)
				case "metadata":
					batchMeta = string(b)
				case "item_metadata":
					batchItemMeta = string(b)
				case "allow_duplicate":
					batchAllowDup = string(b)
				}
			}
			testkit.Reply(w, http.StatusAccepted, domain.CloudJobDetail{
				JobSummary: domain.CloudJobSummary{ID: "batch-1", Kind: domain.CloudJobKindUploadFiles, AccountID: "acc-cn", Title: batchJobTitle, Status: domain.CloudJobRunning, TotalItems: len(batchFiles)},
			})
		},
	}))

	a.ScanAudioPaths = func(paths []string, done func(AudioSelection)) {
		done(AudioSelection{
			FolderName: "Sample Album",
			Files: []PickedAudioFile{
				{Name: "03-three.mp3", Data: mp3Three, Size: int64(len(mp3Three))},
				{Name: "01-one.mp3", Data: mp3One, Size: int64(len(mp3One))},
				{Name: "02-two.mp3", Data: mp3Two, Size: int64(len(mp3Two))},
			},
		})
	}
	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool { tt.Frame(); return len(a.Store.CloudAccounts()) == 2 })

	// Drop a folder directly onto the window while on Library.
	if !tt.DropFiles(ui.Point{X: 640, Y: 400}, "/tmp/Sample Album") {
		t.Fatal("window refused dropped album folder")
	}
	run(func() bool {
		tt.Frame()
		return a.sig.cloudOpen.Peek() && a.Store.Cloud != nil && !a.Store.Cloud.CheckingDuplicate && tt.HasText("Upload remaining (2)")
	})
	tt.Frame()
	if !tt.HasText("Sample Album") || !tt.HasText("In cloud") || !tt.HasText("Re-upload all") {
		t.Fatalf("expected album batch summary + In cloud pill + Re-upload all, got: %q", tt.Texts())
	}
	// Verify natural sort order (01, 02, 03).
	items := a.cloud.upload.items
	if len(items) != 3 || items[0].name != "01-one.mp3" || items[1].name != "02-two.mp3" || items[2].name != "03-three.mp3" {
		t.Fatalf("unexpected natural sort order: %+v", items)
	}
	// Edit shared album info + individual track 2 title.
	a.cloud.upload.albumMeta.Peek().album.Set("Edited Album")
	items[1].meta.title.Set("Track Two Edited")
	tt.Frame()

	// Click "Upload remaining (2)" -> skips duplicate track 1 on the wire and uploads only tracks 2 & 3!
	if err := tt.Click("Upload remaining (2)"); err != nil {
		t.Fatalf("click upload remaining: %v", err)
	}
	run(func() bool { tt.Frame(); return !a.sig.cloudOpen.Peek() })
	if len(batchFiles) != 2 || batchFiles[0] != "02-two.mp3" || batchFiles[1] != "03-three.mp3" {
		t.Fatalf("expected only non-duplicate files [02-two.mp3 03-three.mp3], got %v", batchFiles)
	}
	if batchJobTitle != "Edited Album" || !strings.Contains(batchMeta, `"album":"Edited Album"`) || !strings.Contains(batchItemMeta, `"title":"Track Two Edited"`) || batchAllowDup != "" {
		t.Fatalf("batch metadata mismatch: title=%q meta=%q itemMeta=%q allowDup=%q", batchJobTitle, batchMeta, batchItemMeta, batchAllowDup)
	}
}

func TestCloudTransferExcludesSourceAndProgressiveDisclosure(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	var mode atomic.Int32 // 0=all catalog, 1=mixed
	var started atomic.Int32

	a, run := demoOver(t, cloudRedesignRoutes(cloudRedesignAccounts(), map[string]http.HandlerFunc{
		"POST /api/v1/cloud-library/transfers/preview": func(w http.ResponseWriter, r *http.Request) {
			var req domain.CloudTransferRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			if req.AccountID == "acc-cn" {
				t.Errorf("transfer preview targeted source account acc-cn")
			}
			sum := domain.CloudTransferPreviewSummary{Total: 5, CatalogAdd: 5}
			if mode.Load() == 1 {
				sum = domain.CloudTransferPreviewSummary{Total: 5, CatalogAdd: 3, Upload: 2}
			}
			testkit.Reply(w, 200, domain.CloudTransferPreview{
				AccountID: req.AccountID, SourceAccountID: "acc-cn",
				SourceStorefront: "cn", TargetStorefront: "jp",
				Title: "Burning - EP", Summary: sum,
			})
		},
		"POST /api/v1/cloud-library/transfers": func(w http.ResponseWriter, _ *http.Request) {
			started.Add(1)
			testkit.Reply(w, http.StatusAccepted, domain.CloudJobDetail{
				JobSummary: domain.CloudJobSummary{ID: "tr-1", Kind: domain.CloudJobKindTransfer, AccountID: "acc-jp", TargetStorefront: "jp", Title: "Burning - EP", Status: domain.CloudJobRunning, TotalItems: 5},
			})
		},
	}))

	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool { tt.Frame(); return len(a.Store.CloudAccounts()) == 2 })

	// Open transfer from a CN album: CN must be excluded, JP auto-locked, NO URL box, NO 4-tab pills.
	src := cloudTransferSource{
		URL: "https://music.apple.com/cn/album/burning-ep/1753851097", Title: "Burning - EP",
		Artist: "Hitsujibungaku", Storefront: "cn", SourceAccountID: "acc-cn", TrackCount: 5,
	}
	a.openCloudTransfer(src)
	run(func() bool {
		tt.Frame()
		return a.Store.Cloud != nil && a.Store.Cloud.Preview != nil && tt.HasText("Add to JP library")
	})
	tt.Frame()
	if tt.HasText("Upload quality") || tt.HasText("Local files") || tt.HasText("Preview") || tt.HasText("Apple Music link") || tt.HasText("Unavailable") {
		t.Fatalf("all-catalog transfer leaked unneeded controls: %q", tt.Texts())
	}
	if len(a.Store.CloudActivity.Active) != 0 {
		t.Fatal("preview check must never show sidebar activity")
	}

	// Re-open with mixed result (3 catalog + 2 restricted): quality & local copy appear, zero counts stay hidden.
	mode.Store(1)
	a.openCloudTransfer(src)
	run(func() bool {
		tt.Frame()
		return a.Store.Cloud != nil && a.Store.Cloud.Preview != nil && tt.HasText("Start transfer")
	})
	tt.Frame()
	if !tt.HasText("UPLOAD QUALITY") || !tt.HasText("LOCAL FILES") || tt.HasText("Unavailable") || tt.HasText("Already uploaded") {
		t.Fatalf("mixed transfer visibility mismatch: %q", tt.Texts())
	}
	if err := tt.Click("Start transfer"); err != nil {
		t.Fatalf("start transfer: %v", err)
	}
	run(func() bool { tt.Frame(); return started.Load() == 1 && !a.sig.cloudOpen.Peek() })

	// Single-account user must not see album transfer button at all.
	a.Store.Server.Accounts = cloudRedesignAccounts()[:1]
	a.SyncStore()
	if a.cloudTransferAvailable(&store.AlbumPage{Hit: client.SearchHit{URL: src.URL}, From: store.PageSource{Account: "acc-cn"}}, nil) {
		t.Fatal("single-account user should not see transfer button on own album")
	}
}

func TestCloudUploadedTracksFullMetadataEditPatch(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	edits := make(chan domain.CloudEditTracksRequest, 1)
	a, run := demoOver(t, cloudRedesignRoutes(cloudRedesignAccounts(), map[string]http.HandlerFunc{
		"GET /api/v1/cloud-library/tracks": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, 200, domain.CloudTracksResponse{
				AccountID: r.URL.Query().Get("account_id"),
				Tracks: []domain.CloudTrack{{
					CloudID: 55, Title: "Sweet Escape", Artist: "sumimi", Album: "Here, the world!",
					AlbumArtist: "sumimi", Genre: "Anime", Composer: "Old Composer", Comment: "Old note",
					Year: 2025, TrackNumber: 1, TrackCount: 2, DiscNumber: 1, DiscCount: 1,
					Compilation: false, Rating: 60, Format: "m4a", DurationMS: 220000, MatchStatus: 3, Available: 1,
				}},
			})
		},
		"PATCH /api/v1/cloud-library/tracks": func(w http.ResponseWriter, r *http.Request) {
			var req domain.CloudEditTracksRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			edits <- req
			testkit.Reply(w, 200, domain.CloudEditTracksResponse{AccountID: req.AccountID, Revision: 2, Updated: 1})
		},
	}))

	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool { tt.Frame(); return len(a.Store.CloudAccounts()) == 2 })

	a.openCloudTracks()
	run(func() bool {
		tt.Frame()
		return a.Store.Cloud != nil && a.Store.Cloud.Tracks != nil && tt.HasText("Sweet Escape")
	})
	tt.Frame()
	if tt.HasText("Rename") || !tt.HasText("Edit") {
		t.Fatalf("expected Edit button instead of Rename, got: %q", tt.Texts())
	}
	if err := tt.Click("Edit"); err != nil {
		t.Fatalf("click Edit: %v", err)
	}
	tt.Frame()
	// Verify readback pre-populated the 6 newly parsed fields.
	m := a.cloud.tracks.meta
	if m.composer.Peek() != "Old Composer" || m.comment.Peek() != "Old note" || m.discNum.Peek() != "1" || m.rating.Peek() != 3 {
		t.Fatalf("missing pre-populated fields: composer=%q comment=%q disc=%q rating=%d", m.composer.Peek(), m.comment.Peek(), m.discNum.Peek(), m.rating.Peek())
	}
	// Mutate Composer, Comment, DiscNumber, Compilation, Rating — leave Title/Artist untouched.
	m.composer.Set("Deguchi Ryo")
	m.comment.Set("Updated note")
	m.discNum.Set("2")
	m.compilation.Set(1)
	m.rating.Set(5)
	tt.Frame()
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("click Save: %v", err)
	}
	run(func() bool { tt.Frame(); return a.cloud.tracks.editing.Peek() == nil })
	req := <-edits
	if len(req.Edits) != 1 {
		t.Fatalf("edits = %+v", req)
	}
	e := req.Edits[0]
	if e.Title != nil || e.Artist != nil {
		t.Fatalf("untouched fields must stay nil in PATCH: %+v", e)
	}
	if e.Composer == nil || *e.Composer != "Deguchi Ryo" || e.Comment == nil || *e.Comment != "Updated note" ||
		e.DiscNumber == nil || *e.DiscNumber != 2 || e.Compilation == nil || !*e.Compilation || e.Rating == nil || *e.Rating != 100 {
		t.Fatalf("wrong PATCH payload: %+v", e)
	}
}

func TestCloudRecordMenuPartialDuplicates(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	uploads := make(chan domain.CloudUploadRequest, 1)
	a, run := demoOver(t, cloudRedesignRoutes(cloudRedesignAccounts(), map[string]http.HandlerFunc{
		"POST /api/v1/cloud-library/uploads/check": func(w http.ResponseWriter, r *http.Request) {
			var req domain.CloudUploadCheckRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			testkit.Reply(w, 200, domain.CloudUploadCheckResponse{
				AccountID: req.AccountID, Total: 5,
				Duplicates: []domain.CloudUploadDuplicate{{Key: "s1", CloudID: 1}, {Key: "s2", CloudID: 2}},
			})
		},
		"POST /api/v1/cloud-library/uploads": func(w http.ResponseWriter, r *http.Request) {
			var req domain.CloudUploadRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			uploads <- req
			testkit.Reply(w, http.StatusAccepted, domain.CloudJobDetail{
				JobSummary: domain.CloudJobSummary{ID: "rec-1", Kind: domain.CloudJobKindUploadLibrary, AccountID: req.AccountID, Status: domain.CloudJobQueued, TotalItems: 5},
			})
		},
	}))
	a.Screen = ScreenQueue
	a.Tab = int(store.TabDone)
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool {
		tt.Frame()
		return a.Store.Loaded && a.Store.Server.Accounts != nil &&
			a.Store.Queue.List(store.TabDone).Status == store.SearchReady && tt.HasText("More actions")
	})
	tt.Frame()
	if err := tt.Click("More actions"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Upload to cloud…"); err != nil {
		t.Fatal(err)
	}
	run(func() bool {
		tt.Frame()
		return a.Store.Cloud != nil && a.Store.Cloud.Check != nil && tt.HasText("Upload remaining (3)")
	})
	tt.Frame()
	if !tt.HasText("Re-upload all") {
		t.Fatalf("expected Re-upload all alongside Upload remaining (3): %q", tt.Texts())
	}
	if err := tt.Click("Upload remaining (3)"); err != nil {
		t.Fatal(err)
	}
	run(func() bool { tt.Frame(); return !a.sig.cloudOpen.Peek() })
	req := <-uploads
	if req.AllowDuplicate || req.Library == nil {
		t.Fatalf("wrong record upload: %+v", req)
	}
}

func TestCloudDialogsKeepInnerTransitionsStablyMounted(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	mp3One := sampleTestMP3("Track One")
	mp3Two := sampleTestMP3("Track Two")

	a, run := demoOver(t, cloudRedesignRoutes(cloudRedesignAccounts(), map[string]http.HandlerFunc{
		"POST /api/v1/cloud-library/transfers/preview": func(w http.ResponseWriter, r *http.Request) {
			var req domain.CloudTransferRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			testkit.Reply(w, 200, domain.CloudTransferPreview{
				AccountID: req.AccountID, SourceAccountID: "acc-cn",
				SourceStorefront: "cn", TargetStorefront: "jp",
				Title: "Burning - EP",
				Summary: domain.CloudTransferPreviewSummary{
					Total: 5, CatalogAdd: 3, Upload: 2,
				},
			})
		},
		"POST /api/v1/cloud-library/uploads/check": func(w http.ResponseWriter, r *http.Request) {
			var req domain.CloudUploadCheckRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			testkit.Reply(w, 200, domain.CloudUploadCheckResponse{
				AccountID: req.AccountID, Total: len(req.FileSHA256),
			})
		},
	}))

	a.ScanAudioPaths = func(_ []string, done func(AudioSelection)) {
		done(AudioSelection{
			FolderName: "Sample Album",
			Files: []PickedAudioFile{
				{Name: "01-one.mp3", Data: mp3One, Size: int64(len(mp3One))},
				{Name: "02-two.mp3", Data: mp3Two, Size: int64(len(mp3Two))},
			},
		})
	}

	a.Go(ScreenLibrary)
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool { tt.Frame(); return len(a.Store.CloudAccounts()) == 2 })

	// 1. Transfer dialog: ActionErr / Pending["submit"] updates must not remount
	// the upload-options column (containing ALAC revealMotion) or drop focus.
	a.openCloudTransfer(cloudTransferSource{
		URL: "https://music.apple.com/cn/album/burning-ep/1753851097", Title: "Burning - EP",
		Artist: "Hitsujibungaku", Storefront: "cn", SourceAccountID: "acc-cn", TrackCount: 5,
	})
	run(func() bool {
		tt.Frame()
		return a.Store.Cloud != nil && a.Store.Cloud.Preview != nil && tt.HasText("ALAC")
	})
	if err := tt.Click("ALAC"); err != nil {
		t.Fatalf("select ALAC: %v", err)
	}
	tt.Frame()
	if err := tt.Focus(locales.CloudKeep()); err != nil {
		t.Fatalf("focus Keep: %v", err)
	}
	tt.Frame()
	if !tt.Focused(locales.CloudKeep()) {
		t.Fatal("expected Keep to be focused before cloud state update")
	}

	a.Store.Cloud.Pending["submit"] = true
	a.Store.Cloud.ActionErr = "temporary transfer error"
	a.sig.revCloud.Set(a.sig.revCloud.Peek() + 1)
	tt.Frame()
	if !tt.Focused(locales.CloudKeep()) {
		t.Fatal("transfer ActionErr/submit update remounted upload-options subtree and dropped focus")
	}
	if !tt.HasText("temporary transfer error") {
		t.Fatalf("expected action error to render, got: %q", tt.Texts())
	}

	// 2. Upload dialog: duplicate-check / ActionErr updates must not remount the
	// expanded metadata form or drop focus, and track sub-view roundtrip works.
	a.sig.cloudOpen.Set(false)
	tt.Frame()
	if !tt.DropFiles(ui.Point{X: 640, Y: 400}, "/tmp/Sample Album") {
		t.Fatal("window refused dropped album folder")
	}
	run(func() bool {
		tt.Frame()
		return a.sig.cloudOpen.Peek() && a.Store.Cloud != nil && !a.Store.Cloud.CheckingDuplicate && tt.HasText(locales.CloudEditAlbumMeta())
	})
	if err := tt.Click(locales.CloudEditAlbumMeta()); err != nil {
		t.Fatalf("expand album info: %v", err)
	}
	tt.Frame()
	if err := tt.Focus(locales.CloudYes()); err != nil {
		t.Fatalf("focus Yes in album metadata form: %v", err)
	}
	tt.Frame()
	if !tt.Focused(locales.CloudYes()) {
		t.Fatal("expected Yes to be focused before duplicate-check update")
	}

	a.Store.Cloud.CheckingDuplicate = true
	a.Store.Cloud.ActionErr = "temporary upload error"
	a.sig.revCloud.Set(a.sig.revCloud.Peek() + 1)
	tt.Frame()
	if !tt.Focused(locales.CloudYes()) {
		t.Fatal("upload duplicate-check/ActionErr update remounted expanded metadata form and dropped focus")
	}
	if !tt.HasText("temporary upload error") {
		t.Fatalf("expected upload action error to render, got: %q", tt.Texts())
	}

	// Track edit sub-view switch and return.
	if err := tt.Click("Edit"); err != nil {
		t.Fatalf("open track edit sub-view: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Done") {
		t.Fatalf("expected track edit sub-view with Done button, got: %q", tt.Texts())
	}
	if err := tt.Click("Done"); err != nil {
		t.Fatalf("exit track edit sub-view: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Edit album info") {
		t.Fatalf("expected return to main upload dialog, got: %q", tt.Texts())
	}
}

func TestCloudUploadFooterSingleRowAllLocales(t *testing.T) {
	// Not t.Parallel(): setTestLocale mutates process-wide MYGO_LOCALE.
	ui.TakeTurn(t)

	for _, lang := range []string{"en", "zh-Hans", "zh-Hant", "ja"} {
		setTestLocale(t, lang)
		a, run := demoOver(t, cloudRedesignRoutes(cloudRedesignAccounts(), nil))
		a.PickAudioFiles = func(func(AudioSelection)) {}
		a.PickAudioFolder = func(func(AudioSelection)) {}
		a.Go(ScreenLibrary)
		tt := stillTester(a.View, 1280, 800)
		tt.SetLocale(lang)
		run(func() bool {
			tt.Frame()
			return len(a.Store.CloudAccounts()) == 2
		})
		a.openCloudUpload()
		tt.Frame()

		upBtn, ok := tt.AccessByRole(ui.RoleButton, locales.CloudUploadedButton())
		if !ok || upBtn.Offscreen {
			tt.Close()
			t.Fatalf("locale %s: missing Uploaded footer button in %q", lang, tt.Texts())
		}
		cancelBtn, ok := tt.AccessByRole(ui.RoleButton, locales.ActionCancel())
		if !ok || cancelBtn.Offscreen {
			tt.Close()
			t.Fatalf("locale %s: missing Cancel footer button in %q", lang, tt.Texts())
		}
		startBtn, ok := tt.AccessByRole(ui.RoleButton, locales.CloudStartUpload())
		if !ok || startBtn.Offscreen {
			tt.Close()
			t.Fatalf("locale %s: missing Upload footer button in %q", lang, tt.Texts())
		}
		if upBtn.Bounds.X+upBtn.Bounds.W >= cancelBtn.Bounds.X {
			t.Errorf("locale %s: Uploaded overlaps Cancel: up=%+v cancel=%+v", lang, upBtn.Bounds, cancelBtn.Bounds)
		}
		if diff := upBtn.Bounds.Y - cancelBtn.Bounds.Y; diff < -2 || diff > 2 {
			t.Errorf("locale %s: Uploaded and Cancel wrapped onto different rows: up=%+v cancel=%+v", lang, upBtn.Bounds, cancelBtn.Bounds)
		}
		if diff := cancelBtn.Bounds.Y - startBtn.Bounds.Y; diff < -2 || diff > 2 {
			t.Errorf("locale %s: Cancel and Upload wrapped onto different rows: cancel=%+v start=%+v", lang, cancelBtn.Bounds, startBtn.Bounds)
		}
		tt.Close()
	}
}

package store

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestCloudLibraryActivityTargetExclusionAndOrdering(t *testing.T) {
	t.Parallel()
	var jobs atomic.Int32
	var phase atomic.Int32 // 0=running, 1=completed
	release := make(chan struct{})
	posted := make(chan func(), 16)
	s := New(func(f func()) { posted <- f }, nil)
	s.ctx = t.Context()
	s.Server.Accounts = []client.Account{
		{ID: "cn", Name: "cn@icloud.com", Region: "cn", Enabled: true, State: client.AccountActive},
		{ID: "jp", Name: "jp@icloud.com", Region: "jp", Enabled: true, State: client.AccountActive},
	}
	s.client = testkit.Client(t, "http://test", testkit.Override(nil, map[string]http.HandlerFunc{
		"GET /api/v1/cloud-library/jobs": func(w http.ResponseWriter, r *http.Request) {
			jobs.Add(1)
			st := domain.CloudJobRunning
			if phase.Load() == 1 {
				st = domain.CloudJobCompleted
			}
			testkit.Reply(w, 200, domain.CloudJobListPage{Jobs: []domain.CloudJobSummary{
				{ID: "j1", Kind: domain.CloudJobKindTransfer, AccountID: "jp", TargetStorefront: "jp", Title: "Burning - EP", Status: st, TotalItems: 5, CompletedItems: 3},
			}})
		},
		"POST /api/v1/cloud-library/transfers/preview": func(w http.ResponseWriter, r *http.Request) {
			var req domain.CloudTransferRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			if req.URL == "first" {
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			testkit.Reply(w, 200, domain.CloudTransferPreview{AccountID: req.AccountID, SourceAccountID: "cn", Title: req.URL})
		},
		"POST /api/v1/cloud-library/uploads/check": func(w http.ResponseWriter, r *http.Request) {
			var req domain.CloudUploadCheckRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			testkit.Reply(w, 200, domain.CloudUploadCheckResponse{
				AccountID: req.AccountID, Total: len(req.FileSHA256),
				Duplicates: []domain.CloudUploadDuplicate{{Key: req.FileSHA256[0], CloudID: 99}},
			})
		},
	}))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	step := func() {
		t.Helper()
		select {
		case f := <-posted:
			f()
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}

	// Self-transfer exclusion: CN source excludes CN and leaves JP only.
	targets := s.CloudTargetAccounts("cn")
	if len(targets) != 1 || targets[0].ID != "jp" {
		t.Fatalf("targets excluding cn = %+v, want [jp]", targets)
	}
	s.OpenCloudDialog(CloudModeTransfer, "cn", "cn")
	if s.Cloud != nil {
		t.Fatal("OpenCloudDialog allowed self-transfer target")
	}

	// Background activity works even with no dialog open and emits completion event.
	inv := domain.StateInvalidation{Domain: domain.StateCloudLibrary}
	s.applyStateInvalidation(inv)
	s.applyStateInvalidation(inv)
	step()
	step()
	if len(s.CloudActivity.Active) != 1 || s.CloudActivity.Active[0].ID != "j1" {
		t.Fatalf("active = %+v", s.CloudActivity.Active)
	}
	phase.Store(1)
	s.invalidateControlPlane()
	step()
	if len(s.CloudActivity.Active) != 0 || s.CloudActivity.CompletedEvent == nil || s.CloudActivity.CompletedEvent.ID != "j1" || s.CloudActivity.CompletedSeq != 1 {
		t.Fatalf("completion transition = %+v", s.CloudActivity)
	}
	if jobs.Load() != 3 || s.DirtyMask()&DirtyCloudLibrary == 0 {
		t.Fatalf("job reads = %d, dirty = %b", jobs.Load(), s.DirtyMask())
	}

	// Stale transfer previews are discarded.
	s.OpenCloudDialog(CloudModeTransfer, "jp", "cn")
	for _, url := range []string{"first", "second"} {
		s.PreviewCloudTransfer(domain.CloudTransferRequest{AccountID: "jp", URL: url})
	}
	step()
	close(release)
	step()
	if p := s.Cloud.Preview; p == nil || p.Title != "second" {
		t.Fatalf("stale preview: %+v", p)
	}

	// Upload duplicate check binds to open upload dialog.
	s.OpenCloudDialog(CloudModeUpload, "cn", "")
	s.CheckCloudUpload(domain.CloudUploadCheckRequest{AccountID: "cn", FileSHA256: []string{"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}})
	step()
	if s.Cloud.Check == nil || len(s.Cloud.Check.Duplicates) != 1 {
		t.Fatalf("duplicate check = %+v", s.Cloud.Check)
	}
}

func TestCloudLibraryTransferContractAndTracksRetry(t *testing.T) {
	t.Parallel()
	const url = "https://music.apple.com/us/album/example/123"
	for _, tc := range []struct {
		name string
		src  string
		sum  domain.CloudTransferPreviewSummary
		want bool
	}{
		{"catalog_without_source", "", domain.CloudTransferPreviewSummary{Total: 5, CatalogAdd: 5}, false},
		{"catalog_with_source", "us", domain.CloudTransferPreviewSummary{Total: 5, CatalogAdd: 5}, true},
		{"reuse_only", "us", domain.CloudTransferPreviewSummary{Total: 5, ReuseExisting: 5}, false},
	} {
		b := &CloudLibrary{
			AccountID: "jp", PreviewURL: url,
			Preview: &domain.CloudTransferPreview{AccountID: "jp", SourceAccountID: tc.src, Summary: tc.sum},
		}
		if got := b.CanTransfer(url); got != tc.want {
			t.Errorf("%s: CanTransfer = %v, want %v", tc.name, got, tc.want)
		}
	}

	var calls atomic.Int32
	gate, entered := make(chan struct{}), make(chan struct{}, 1)
	posted := make(chan func(), 16)
	s := New(func(f func()) { posted <- f }, nil)
	s.ctx = t.Context()
	s.Server.Accounts = []client.Account{{ID: "cn", Name: "cn@icloud.com", Region: "cn", Enabled: true, State: client.AccountActive}}
	s.client = testkit.Client(t, "http://test", testkit.Override(nil, map[string]http.HandlerFunc{
		"GET /api/v1/cloud-library/tracks": func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"code":"upstream_error","message":"tracks boom"}}`))
				return
			}
			entered <- struct{}{}
			<-gate
			testkit.Reply(w, 200, domain.CloudTracksResponse{AccountID: "cn", Tracks: []domain.CloudTrack{{CloudID: 7, Title: "Recovered"}}})
		},
	}))
	step := func() { t.Helper(); (<-posted)() }
	s.OpenCloudDialog(CloudModeTracks, "cn", "")
	step()
	if s.Cloud.TracksErr == "" {
		t.Fatal("expected initial tracks load error")
	}
	s.LoadCloudTracks()
	<-entered
	if s.Cloud.TracksErr != "" || !s.Cloud.LoadingTracks {
		t.Errorf("retry kept stale TracksErr=%q loading=%v", s.Cloud.TracksErr, s.Cloud.LoadingTracks)
	}
	close(gate)
	step()
	if s.Cloud.TracksErr != "" || s.Cloud.Tracks == nil || len(s.Cloud.Tracks.Tracks) != 1 {
		t.Fatalf("retry recovery failed: err=%q tracks=%+v", s.Cloud.TracksErr, s.Cloud.Tracks)
	}
}

func TestCloudTransferPreviewOptionsOrderingAndSubmitLock(t *testing.T) {
	t.Parallel()
	const url = "https://music.apple.com/cn/album/example/123"
	var mu sync.Mutex
	var starts []domain.CloudTransferRequest
	releaseAlacTemp := make(chan struct{})
	releaseSubmit := make(chan struct{})
	posted := make(chan func(), 32)
	s := New(func(f func()) { posted <- f }, nil)
	s.ctx = t.Context()
	s.Server.Accounts = []client.Account{
		{ID: "cn", Name: "cn@icloud.com", Region: "cn", Enabled: true, State: client.AccountActive},
		{ID: "jp", Name: "jp@icloud.com", Region: "jp", Enabled: true, State: client.AccountActive},
		{ID: "us", Name: "us@icloud.com", Region: "us", Enabled: true, State: client.AccountActive},
	}
	s.client = testkit.Client(t, "http://test", testkit.Override(nil, map[string]http.HandlerFunc{
		"GET /api/v1/cloud-library/jobs": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, 200, domain.CloudJobListPage{})
		},
		"POST /api/v1/cloud-library/transfers/preview": func(w http.ResponseWriter, r *http.Request) {
			var req domain.CloudTransferRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			if req.Quality == domain.CloudQualityLosslessALAC && req.LocalCopy == domain.CloudLocalCopyTempOnly {
				select {
				case <-releaseAlacTemp:
				case <-r.Context().Done():
					return
				}
			}
			sum := domain.CloudTransferPreviewSummary{Total: 2, Upload: 2}
			if req.Quality == domain.CloudQualityLosslessALAC && req.LocalCopy == domain.CloudLocalCopyKeepLocal {
				sum = domain.CloudTransferPreviewSummary{Total: 2, ReuseExisting: 2}
			}
			testkit.Reply(w, 200, domain.CloudTransferPreview{
				AccountID: req.AccountID, SourceAccountID: "cn",
				SourceStorefront: "cn", TargetStorefront: req.AccountID,
				Quality: req.Quality, LocalCopy: req.LocalCopy,
				Summary: sum,
			})
		},
		"POST /api/v1/cloud-library/transfers": func(w http.ResponseWriter, r *http.Request) {
			var req domain.CloudTransferRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			mu.Lock()
			starts = append(starts, req)
			mu.Unlock()
			select {
			case <-releaseSubmit:
			case <-r.Context().Done():
				return
			}
			testkit.Reply(w, http.StatusAccepted, domain.CloudJobDetail{
				JobSummary: domain.CloudJobSummary{ID: "tr-1", Kind: domain.CloudJobKindTransfer, AccountID: req.AccountID, Status: domain.CloudJobRunning},
			})
		},
	}))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	step := func() {
		t.Helper()
		select {
		case f := <-posted:
			f()
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}

	// 1. Preview strict_aac/temp_only -> mismatched quality/localCopy must NOT be allowed to start.
	s.OpenCloudDialog(CloudModeTransfer, "jp", "cn")
	s.PreviewCloudTransfer(domain.CloudTransferRequest{AccountID: "jp", URL: url, Quality: domain.CloudQualityStrictAAC, LocalCopy: domain.CloudLocalCopyTempOnly})
	step()
	s.StartCloudTransfer(domain.CloudTransferRequest{AccountID: "jp", URL: url, Quality: domain.CloudQualityLosslessALAC, LocalCopy: domain.CloudLocalCopyTempOnly}, nil)
	s.StartCloudTransfer(domain.CloudTransferRequest{AccountID: "jp", URL: url, Quality: domain.CloudQualityStrictAAC, LocalCopy: domain.CloudLocalCopyKeepLocal}, nil)
	mu.Lock()
	gotStarts := len(starts)
	mu.Unlock()
	if s.Cloud.Pending["submit"] || gotStarts != 0 {
		t.Fatalf("StartCloudTransfer accepted mismatched quality/localCopy preview: pending=%v starts=%d", s.Cloud.Pending["submit"], gotStarts)
	}

	// 2. Out-of-order quality/localCopy previews: slow ALAC/temp_only (Upload:2) resolves AFTER fast ALAC/keep_local (ReuseExisting:2).
	s.PreviewCloudTransfer(domain.CloudTransferRequest{AccountID: "jp", URL: url, Quality: domain.CloudQualityLosslessALAC, LocalCopy: domain.CloudLocalCopyTempOnly})
	s.PreviewCloudTransfer(domain.CloudTransferRequest{AccountID: "jp", URL: url, Quality: domain.CloudQualityLosslessALAC, LocalCopy: domain.CloudLocalCopyKeepLocal})
	step() // fast ALAC/keep_local arrives
	close(releaseAlacTemp)
	step() // stale ALAC/temp_only arrives and must be discarded
	if s.Cloud.Preview == nil || s.Cloud.Preview.Summary.ReuseExisting != 2 || s.Cloud.Preview.Summary.Upload != 0 {
		t.Fatalf("stale quality preview overwrote newer reuse-only preview: %+v", s.Cloud.Preview)
	}

	// 3. Switch back to strict_aac/keep_local -> submit -> while in flight, SwitchCloudAccount, PreviewCloudTransfer, and duplicate submit are all blocked.
	s.PreviewCloudTransfer(domain.CloudTransferRequest{AccountID: "jp", URL: url, Quality: domain.CloudQualityStrictAAC, LocalCopy: domain.CloudLocalCopyKeepLocal})
	step()
	req := domain.CloudTransferRequest{AccountID: "jp", URL: url, Quality: domain.CloudQualityStrictAAC, LocalCopy: domain.CloudLocalCopyKeepLocal}
	s.StartCloudTransfer(req, nil)
	s.StartCloudTransfer(req, nil)
	s.SwitchCloudAccount("us")
	s.PreviewCloudTransfer(domain.CloudTransferRequest{AccountID: "jp", URL: url, Quality: domain.CloudQualityLosslessALAC, LocalCopy: domain.CloudLocalCopyKeepLocal})
	if s.Cloud == nil || s.Cloud.AccountID != "jp" || !s.Cloud.Pending["submit"] || s.Cloud.Checking {
		t.Fatalf("in-flight submit corrupted by switch/preview: %+v", s.Cloud)
	}
	close(releaseSubmit)
	step()
	mu.Lock()
	got := append([]domain.CloudTransferRequest(nil), starts...)
	mu.Unlock()
	if len(got) != 1 || got[0].AccountID != "jp" || got[0].Quality != domain.CloudQualityStrictAAC || got[0].LocalCopy != domain.CloudLocalCopyKeepLocal {
		t.Fatalf("unexpected submits: %+v", got)
	}

	// 4. Remote / no eligible accounts: OpenCloudDialog refuses to open.
	s.CloseCloudDialog()
	s.Server.Accounts = nil
	s.OpenCloudDialog(CloudModeTransfer, "jp", "cn")
	if s.Cloud != nil {
		t.Fatal("OpenCloudDialog opened with zero eligible accounts")
	}
}

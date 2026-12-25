package store

import (
	"context"
	"encoding/json"
	"net/http"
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

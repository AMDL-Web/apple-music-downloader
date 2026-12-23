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

func TestCloudLibraryReadOrderingAndInvalidation(t *testing.T) {
	t.Parallel()
	var jobs atomic.Int32
	release := make(chan struct{})
	posted := make(chan func(), 8)
	s := New(func(f func()) { posted <- f }, nil)
	s.ctx = t.Context()
	s.Server.Accounts = []client.Account{{ID: "target", Enabled: true, State: client.AccountActive}}
	s.client = testkit.Client(t, "http://test", testkit.Override(nil, map[string]http.HandlerFunc{
		"GET /api/v1/cloud-library/jobs": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("account_id") != "target" {
				t.Error("missing target")
			}
			jobs.Add(1)
			testkit.Reply(w, 200, domain.CloudJobListPage{})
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
			testkit.Reply(w, 200, domain.CloudTransferPreview{AccountID: req.AccountID, Title: req.URL})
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
	inv := domain.StateInvalidation{Domain: domain.StateCloudLibrary}
	s.applyStateInvalidation(inv)
	s.OpenCloudLibrary("target")
	s.applyStateInvalidation(inv)
	s.applyStateInvalidation(inv)
	step()
	step()
	s.invalidateControlPlane()
	step()
	if jobs.Load() != 3 || s.DirtyMask()&DirtyCloudLibrary == 0 {
		t.Fatalf("job reads = %d, dirty = %b", jobs.Load(), s.DirtyMask())
	}
	for _, url := range []string{"first", "second"} {
		s.PreviewCloudTransfer(domain.CloudTransferRequest{AccountID: "target", URL: url})
	}
	step()
	close(release)
	step()
	if p := s.Cloud.Preview; p == nil || p.Title != "second" {
		t.Fatalf("stale preview: %+v", p)
	}
}

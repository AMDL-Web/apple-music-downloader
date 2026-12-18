package store

import (
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/drm"
)

func TestSetDRMOrderSerializesCoalescesAndPreventsStaleOverwrite(t *testing.T) {
	t.Parallel()

	all := []drm.Credential{
		{ID: "k1", Kind: drm.KindPlayReady, Enabled: true, Name: "Key 1", Status: drm.StatusVerified, MaxQuality: drm.Quality2160p},
		{ID: "k2", Kind: drm.KindWidevine, Enabled: true, Name: "Key 2", Status: drm.StatusVerified, MaxQuality: drm.Quality1080p},
		{ID: "k3", Kind: drm.KindWidevine, Enabled: false, Name: "Key 3", Status: drm.StatusVerified, MaxQuality: drm.Quality1080p},
	}
	buildSnap := func(enabled []string) drm.Snapshot {
		byID := map[string]drm.Credential{}
		for _, c := range all {
			byID[c.ID] = c
		}
		seen := map[string]bool{}
		out := make([]drm.Credential, 0, len(all))
		for _, id := range enabled {
			if c, ok := byID[id]; ok && !seen[id] {
				seen[id] = true
				c.Enabled = true
				out = append(out, c)
			}
		}
		for _, c := range all {
			if !seen[c.ID] {
				c.Enabled = false
				out = append(out, c)
			}
		}
		return drm.Snapshot{
			MaxCredentials: drm.MaxCredentials,
			Credentials:    out,
			Capabilities:   drm.ComputeCapabilities(out),
		}
	}

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var (
		mu             sync.Mutex
		inFlight       atomic.Int32
		maxConcurrent  atomic.Int32
		receivedOrders [][]string
	)

	s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/drm/credentials/order" || r.Method != http.MethodPut {
			http.NotFound(w, r)
			return
		}
		cur := inFlight.Add(1)
		for {
			prev := maxConcurrent.Load()
			if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)

		var body struct {
			IDs []string `json:"ids"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		callIdx := len(receivedOrders)
		receivedOrders = append(receivedOrders, slices.Clone(body.IDs))
		mu.Unlock()

		if callIdx == 0 {
			close(firstStarted)
			<-releaseFirst
		}
		testkit.Reply(w, http.StatusOK, buildSnap(body.IDs))
	}))

	s.applyDRMSnapshot(buildSnap([]string{"k1", "k2"}))

	// First reorder starts immediately and blocks on the server.
	s.SetDRMOrder([]string{"k2", "k1"})
	<-firstStarted

	// Two rapid subsequent reorders while first is in flight:
	// intermediate order ["k3", "k2"] should coalesce into final ["k3", "k1", "k2"].
	s.SetDRMOrder([]string{"k3", "k2"})
	s.SetDRMOrder([]string{"k3", "k1", "k2"})

	// Optimistic UI already shows the latest desired order.
	if got := s.DRM.EnabledIDs(); !slices.Equal(got, []string{"k3", "k1", "k2"}) {
		t.Fatalf("optimistic EnabledIDs = %v, want [k3 k1 k2]", got)
	}

	// Unblock first slow response; stale ["k2","k1"] must NOT clobber final order,
	// and second serialized PUT must flush ["k3","k1","k2"].
	close(releaseFirst)
	settle(func() bool { return !s.DRM.Saving && !s.DRM.reorderInFlight && !s.DRM.hasPendingReorder })

	if got := maxConcurrent.Load(); got != 1 {
		t.Fatalf("max concurrent reorder PUTs = %d, want 1 (serialized)", got)
	}
	mu.Lock()
	gotOrders := slices.Clone(receivedOrders)
	mu.Unlock()
	if len(gotOrders) != 2 {
		t.Fatalf("received %d reorder calls (%v), want 2 (first + coalesced latest)", len(gotOrders), gotOrders)
	}
	if !slices.Equal(gotOrders[0], []string{"k2", "k1"}) || !slices.Equal(gotOrders[1], []string{"k3", "k1", "k2"}) {
		t.Fatalf("reorder calls = %v, want [[k2 k1] [k3 k1 k2]]", gotOrders)
	}
	if got := s.DRM.EnabledIDs(); !slices.Equal(got, []string{"k3", "k1", "k2"}) {
		t.Fatalf("final EnabledIDs = %v, want [k3 k1 k2]", got)
	}
}

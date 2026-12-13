package wrapper

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/config"
)

func TestReconfiguredRemoteDiscardsLateStatus(t *testing.T) {
	t.Parallel()
	start := make(chan struct{}, 1)
	released := make(chan struct{})
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start <- struct{}{}
		select {
		case <-released:
		case <-r.Context().Done():
			return
		}
		io.WriteString(w, `{"code":0,"data":{"ready":true,"regions":["us"]}}`)
	}))
	defer old.Close()
	var hit atomic.Int32
	next := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit.Add(1)
		io.WriteString(w, `{"code":0,"data":{"ready":true,"regions":["jp"]}}`)
	}))
	defer next.Close()
	cfg := config.Default().Wrapper
	cfg.Address = old.URL
	cl, err := Open(t.TempDir(), OpenOptions{KeyCacheDir: t.TempDir(), Wrapper: cfg})
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	done := make(chan error, 1)
	go func() { _, err := cl.Status(t.Context()); done <- err }()
	select {
	case <-start:
	case <-time.After(4 * time.Second):
		close(released)
		t.Fatal("missing old status")
	}
	cfg.Address = next.URL
	err = cl.ConfigureRemote(cfg)
	close(released)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Error("old status reached the caller after reconfiguration")
	}
	cl.ensureRemoteRegions(t.Context())
	if hit.Load() != 1 || cl.remoteCovers("us") || !cl.remoteCovers("jp") {
		t.Fatalf("replacement probes = %d, regions = %v", hit.Load(), cl.remoteRegions)
	}
}

func TestStatusBatchRetriesUnreadyAndFollowsConfiguration(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) == 1 {
			io.WriteString(w, `{"code":0,"data":{"ready":false,"regions":["jp"]}}`)
			return
		}
		io.WriteString(w, `{"code":0,"data":{"ready":true,"regions":["us"]}}`)
	}))
	defer server.Close()
	cfg := config.Default().Wrapper
	cfg.Address = server.URL
	c, err := Open(t.TempDir(), OpenOptions{KeyCacheDir: t.TempDir(), Wrapper: cfg})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx := WithStatusBatch(t.Context())
	if st, err := c.Status(ctx); err != nil || st.LoggedIn || c.remoteCovers("jp") {
		t.Fatalf("unready = %+v %v", st, err)
	}
	for range 2 {
		st, err := c.Status(ctx)
		if err != nil || !st.LoggedIn || len(st.Regions) != 1 || st.Regions[0] != "us" {
			t.Fatalf("ready = %+v %v", st, err)
		}
		st.Remote.Regions[0] = "mutated"
	}
	if err := c.ConfigureRemote(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Status(ctx); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 3 {
		t.Fatalf("status requests = %d, want 3", hits.Load())
	}
}

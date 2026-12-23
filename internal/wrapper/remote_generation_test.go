package wrapper

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/config"

	amcore "github.com/SyngUp/amcore-hiro-go"
	amwrapper "github.com/SyngUp/amcore-hiro-go/wrapper"
)

func amwrapperStatusNotReady() amwrapper.Status {
	return amwrapper.Status{Ready: false}
}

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

func TestRecordRemoteStatusOutOfOrderSeqTransientErrorAndLiveClassicFlip(t *testing.T) {
	t.Parallel()
	f, srv := newFakeHiroManager(t, map[string]any{
		"key": true, "keyFormats": []string{"aes128cbc"}, "classic": true,
	})
	f.regions = []string{"jp"}

	c, err := Open(t.TempDir(), OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: srv.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	var changes atomic.Int32
	unsub := c.AddPlaybackChangeHandler(func() { changes.Add(1) })
	defer unsub()

	if _, err := c.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !c.SupportsClassic() {
		t.Fatal("expected SupportsClassic=true after initial status")
	}

	// Out-of-order stale sequence must be ignored even when ready=false.
	_, rc := c.remoteSnapshot()
	c.recordRemoteStatus(0, rc, amwrapperStatusNotReady(), nil)
	if !c.SupportsClassic() || !c.remoteCovers("jp") {
		t.Fatal("stale seq overwrote newer remote capabilities/regions")
	}

	// Transient error preserves confirmed capabilities and regions.
	c.recordRemoteStatus(c.remoteStatusSeq.Add(1), rc, amwrapperStatusNotReady(), ErrLoginTimeout)
	if !c.SupportsClassic() || !c.remoteCovers("jp") {
		t.Fatal("transient error wiped confirmed remote capabilities/regions")
	}

	// Existing foreground binding reacts live to classic: true -> false -> true
	// and never returns (nil, nil) or issues /classic when disabled.
	b, _, err := c.BindPlayback(t.Context(), "", "jp")
	if err != nil || b == nil {
		t.Fatalf("BindPlayback = (%v, %v)", b, err)
	}
	type classicEngine interface {
		ClassicDispatch(context.Context, string) (*amcore.ClassicDispatch, error)
	}
	ce := b.FairPlayEngine().(classicEngine)

	beforeChanges := changes.Load()
	f.mu.Lock()
	f.caps = map[string]any{"key": true, "classic": false}
	f.mu.Unlock()
	if _, err := c.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	if changes.Load() <= beforeChanges {
		t.Fatal("capability change with identical regions did not notify playbackChanged")
	}
	hitsBefore := f.hitClassic.Load()
	if disp, err := ce.ClassicDispatch(t.Context(), "999"); !errors.Is(err, amcore.ErrNoClassicAssets) || disp != nil {
		t.Fatalf("ClassicDispatch with classic=false = (%+v, %v), want (nil, ErrNoClassicAssets)", disp, err)
	}
	if f.hitClassic.Load() != hitsBefore {
		t.Fatal("remoteFairPlayEngine called /classic while classic=false")
	}

	// Flip back to classic=true: recovers cleanly on the same binding.
	f.mu.Lock()
	f.caps = map[string]any{"key": true, "classic": true}
	f.mu.Unlock()
	if _, err := c.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	if disp, err := ce.ClassicDispatch(t.Context(), "999"); err != nil || disp == nil || len(disp.Assets) == 0 {
		t.Fatalf("ClassicDispatch after classic restored = (%+v, %v)", disp, err)
	}

	// ProbeAccount with an unavailable local account present must NOT jump to remote.
	c.localAccountsFn = func() []amcore.AccountInfo {
		return []amcore.AccountInfo{{ID: "acct-us", Region: "us", Ready: false}}
	}
	if _, sf := c.ProbeAccount(t.Context()); sf != "" {
		t.Fatalf("ProbeAccount jumped to remote %q when local account existed", sf)
	}
}

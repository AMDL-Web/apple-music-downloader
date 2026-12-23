package wrapper

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/config"

	amcore "github.com/SyngUp/amcore-hiro-go"
)

func TestHeldLiveClassicDowngradeAndRecoveryOnActiveBinding(t *testing.T) {
	t.Parallel()

	keyHex := hex.EncodeToString(bytes.Repeat([]byte{0xaa}, 16))
	ivHex := hex.EncodeToString(bytes.Repeat([]byte{0xbb}, 16))

	var (
		mu         sync.Mutex
		classicOn  = true
		hitClassic atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		on := classicOn
		mu.Unlock()
		switch r.URL.Path {
		case "/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"ready":   true,
					"regions": []string{"jp"},
					"capabilities": map[string]any{
						"key":     true,
						"classic": on,
					},
				},
			})
		case "/classic":
			hitClassic.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"adamId": r.URL.Query().Get("adamId"),
					"title":  "Live Toggle Song",
					"assets": []map[string]any{{
						"flavor": "HQ", "fileExtension": "m4p", "kind": "song",
						"url": "https://cdn.example/hq.m4p",
						"keys": map[string]any{
							"audio": map[string]any{"trackId": 1, "key": keyHex, "iv": ivHex},
						},
					}},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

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

	b, _, err := c.BindPlayback(t.Context(), "", "jp")
	if err != nil || b == nil {
		t.Fatalf("BindPlayback = (%v, %v)", b, err)
	}
	type classicEngine interface {
		ClassicDispatch(context.Context, string) (*amcore.ClassicDispatch, error)
	}
	ce, ok := b.FairPlayEngine().(classicEngine)
	if !ok {
		t.Fatal("remote FairPlayEngine missing ClassicDispatch")
	}

	// Phase 1: classic=true -> succeeds.
	disp, err := ce.ClassicDispatch(t.Context(), "101")
	if err != nil || disp == nil || len(disp.Assets) == 0 {
		t.Fatalf("phase 1 ClassicDispatch = (%+v, %v)", disp, err)
	}

	// Phase 2: live flip classic=false -> MUST return ErrNoClassicAssets (not nil, nil) with 0 HTTP calls.
	beforeChanges := changes.Load()
	beforeHits := hitClassic.Load()
	mu.Lock()
	classicOn = false
	mu.Unlock()
	if _, err := c.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	if changes.Load() <= beforeChanges {
		t.Fatal("capability downgrade did not notify playback subscribers")
	}
	dispOff, errOff := ce.ClassicDispatch(t.Context(), "102")
	if dispOff != nil || !errors.Is(errOff, amcore.ErrNoClassicAssets) {
		t.Fatalf("phase 2 ClassicDispatch = (%+v, %v), want (nil, amcore.ErrNoClassicAssets)", dispOff, errOff)
	}
	if hitClassic.Load() != beforeHits {
		t.Fatalf("phase 2 issued unauthorized /classic call: hits %d -> %d", beforeHits, hitClassic.Load())
	}

	// Phase 3: live flip classic=true -> same active FairPlayEngine recovers cleanly.
	mu.Lock()
	classicOn = true
	mu.Unlock()
	if _, err := c.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	dispBack, errBack := ce.ClassicDispatch(t.Context(), "103")
	if errBack != nil || dispBack == nil || len(dispBack.Assets) == 0 {
		t.Fatalf("phase 3 recovery ClassicDispatch = (%+v, %v)", dispBack, errBack)
	}
}

func TestHeldConcurrentOutOfOrderStatusAndReadyFalseFlip(t *testing.T) {
	t.Parallel()

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var callNum atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status" {
			http.NotFound(w, r)
			return
		}
		n := callNum.Add(1)
		switch n {
		case 1:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"ready": true, "regions": []string{"jp"},
					"capabilities": map[string]any{"key": true, "classic": true, "webPlayback": true, "mvFairPlayKey": true},
				},
			})
		case 2:
			close(firstEntered)
			<-releaseFirst
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"ready": true, "regions": []string{"jp"},
					"capabilities": map[string]any{"key": true, "classic": true, "webPlayback": true, "mvFairPlayKey": true},
				},
			})
		case 3:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"ready": true, "regions": []string{"jp"},
					"capabilities": map[string]any{"key": true, "classic": false, "webPlayback": false, "mvFairPlayKey": false},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"ready": false, "regions": []string{"jp"},
					"capabilities": map[string]any{"key": true, "classic": true, "webPlayback": true, "mvFairPlayKey": true},
				},
			})
		}
	}))
	defer srv.Close()

	c, err := Open(t.TempDir(), OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: srv.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// Seed classic=true first so stale overwrite is provably observable.
	if _, err := c.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !c.SupportsClassic() || !c.SupportsFairPlayMV() {
		t.Fatal("initial Status did not activate capabilities")
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = c.Status(t.Context())
	}()
	<-firstEntered

	// Newer call #3 returns classic=false.
	if _, err := c.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	if c.SupportsClassic() || c.SupportsFairPlayMV() {
		t.Fatal("newer Status did not clear capabilities")
	}

	// Release slow call #2 (returning stale classic=true): must NOT resurrect capabilities.
	close(releaseFirst)
	wg.Wait()
	if c.SupportsClassic() || c.SupportsFairPlayMV() {
		t.Fatal("stale out-of-order Status resurrected capabilities in amdl client")
	}

	// Call #4 returns ready=false with non-empty capabilities -> must stay closed.
	if _, err := c.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	if c.SupportsClassic() || c.SupportsFairPlayMV() || c.HasReadyAccount() {
		t.Fatal("ready=false with non-empty capabilities must fail closed")
	}
}

func TestHeldHybridDegradedDefaultProbeAccountRegression(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0, "msg": "SUCCESS",
			"data": map[string]any{
				"ready": true, "regions": []string{"jp"},
				"capabilities": map[string]any{
					"key": true, "webPlayback": true, "license": true, "licenseDrmTypes": []string{"wv", "pr"},
				},
			},
		})
	}))
	defer srv.Close()

	now := time.Now()
	c, err := Open(t.TempDir(), OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: srv.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.nowFn = func() time.Time { return now }
	c.localAccountsFn = func() []amcore.AccountInfo {
		return []amcore.AccountInfo{
			{ID: "acct-cn", Region: "cn", Ready: false},
			{ID: "acct-us", Region: "us", Ready: true},
		}
	}
	if _, err := c.Status(t.Context()); err != nil {
		t.Fatal(err)
	}

	// When local accounts exist and the default local account is unavailable,
	// ProbeAccount must NOT silently switch to US or remote JP.
	if _, sf := c.ProbeAccount(t.Context()); sf != "" {
		t.Fatalf("ProbeAccount with degraded local default returned storefront %q, want empty", sf)
	}
}

func TestHeldStatus404DowngradeRevokesExtendedCapabilities(t *testing.T) {
	t.Parallel()

	var (
		mu             sync.Mutex
		status404      bool
		hitClassic     atomic.Int32
		hitWebPlayback atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		is404 := status404
		mu.Unlock()
		switch r.URL.Path {
		case "/status":
			if is404 {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"ready": true, "regions": []string{"jp"},
					"capabilities": map[string]any{
						"key": true, "webPlayback": true, "mvFairPlayKey": true, "classic": true,
					},
				},
			})
		case "/classic":
			hitClassic.Add(1)
			http.NotFound(w, r)
		case "/webplayback":
			hitWebPlayback.Add(1)
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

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
	if !c.SupportsClassic() || !c.HasReadyAccount() {
		t.Fatal("initial capabilities not enabled")
	}

	beforeChanges := changes.Load()
	mu.Lock()
	status404 = true
	mu.Unlock()
	st, err := c.Status(t.Context())
	if err != nil {
		t.Fatalf("Status after /status 404: %v", err)
	}
	if st.Remote == nil || st.Remote.Ready {
		t.Fatalf("expected Remote.Ready=false on /status 404: %+v", st.Remote)
	}
	if c.SupportsClassic() || c.HasReadyAccount() || c.SupportsFairPlayMV() || c.SupportsDRMLicense("") {
		t.Fatal("/status 404 did not revoke cached extended capabilities")
	}
	if changes.Load() <= beforeChanges {
		t.Fatal("/status 404 downgrade did not notify playback subscribers")
	}
	if disp, _ := c.ClassicDispatch(amcore.WithRegion(t.Context(), "jp"), "100"); disp != nil {
		t.Fatalf("ClassicDispatch returned assets after /status 404: %+v", disp)
	}
	if _, err := c.WebPlaybackMusicVideo(amcore.WithRegion(t.Context(), "jp"), "100"); err == nil {
		t.Fatal("WebPlaybackMusicVideo succeeded after /status 404")
	}
	if hitClassic.Load() != 0 || hitWebPlayback.Load() != 0 {
		t.Fatalf("extended endpoints called after /status 404: classic=%d wp=%d", hitClassic.Load(), hitWebPlayback.Load())
	}
}

func TestHeldCanceledNewerStatusDoesNotBlockInflightReadyFalse(t *testing.T) {
	t.Parallel()

	call2Entered := make(chan struct{})
	releaseCall2 := make(chan struct{})
	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status" {
			http.NotFound(w, r)
			return
		}
		switch calls.Add(1) {
		case 1:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"ready": true, "regions": []string{"jp"},
					"capabilities": map[string]any{"key": true, "classic": true},
				},
			})
		case 2:
			close(call2Entered)
			<-releaseCall2
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"ready": false, "regions": []string{"jp"},
					"capabilities": map[string]any{"key": true, "classic": true},
				},
			})
		default:
			<-r.Context().Done()
		}
	}))
	defer srv.Close()

	c, err := Open(t.TempDir(), OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: srv.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if _, err := c.Status(t.Context()); err != nil || !c.SupportsClassic() {
		t.Fatalf("initial Status failed: err=%v classic=%v", err, c.SupportsClassic())
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = c.Status(t.Context())
	}()
	<-call2Entered

	// Newer call #3 is canceled -> transient failure must NOT advance remoteLastSeq.
	cancelCtx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _ = c.Status(cancelCtx)

	close(releaseCall2)
	wg.Wait()

	if c.SupportsClassic() {
		t.Fatal("newer canceled Status blocked earlier in-flight ready:false downgrade")
	}
}

func TestHeldOutOfOrderStatusDoesNotReturnStaleOrPoisonBatch(t *testing.T) {
	t.Parallel()

	slowEntered := make(chan struct{})
	releaseSlow := make(chan struct{})
	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			close(slowEntered)
			<-releaseSlow
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"ready": true, "regions": []string{"jp"},
					"capabilities": map[string]any{"key": true, "classic": true},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"ready": false, "regions": []string{"jp"},
					"capabilities": map[string]any{"key": true, "classic": false},
				},
			})
		}
	}))
	defer srv.Close()

	c, err := Open(t.TempDir(), OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: srv.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	batchCtx := WithStatusBatch(t.Context())
	var (
		slowSt  Status
		slowErr error
		wg      sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		slowSt, slowErr = c.Status(batchCtx)
	}()
	<-slowEntered

	// Newer call #2 settles ready:false first.
	if fastSt, err := c.Status(t.Context()); err != nil || fastSt.Remote == nil || fastSt.Remote.Ready {
		t.Fatalf("newer Status = (%+v, %v), want Ready=false", fastSt.Remote, err)
	}

	// Release slow call #1: caller and batch must observe the newer Ready=false state, never stale Ready=true.
	close(releaseSlow)
	wg.Wait()
	if slowErr != nil || slowSt.Remote == nil || slowSt.Remote.Ready {
		t.Fatalf("stale slow Status returned (%+v, %v), want Ready=false", slowSt.Remote, slowErr)
	}
	if secondBatch, err := c.Status(batchCtx); err != nil || secondBatch.Remote == nil || secondBatch.Remote.Ready {
		t.Fatalf("WithStatusBatch cached stale Ready=true: (%+v, %v)", secondBatch.Remote, err)
	}
}

func TestHeldProbeAccountRespectsExplicitAccountAndStorefront(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0, "msg": "SUCCESS",
			"data": map[string]any{
				"ready": true, "regions": []string{"jp", "us"},
				"capabilities": map[string]any{
					"key": true, "webPlayback": true, "license": true, "licenseDrmTypes": []string{"wv"},
				},
			},
		})
	}))
	defer srv.Close()

	c, err := Open(t.TempDir(), OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: srv.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// Explicit removed local account ID must never redirect to remote.
	if _, sf := c.ProbeAccount(amcore.WithAccount(t.Context(), "removed-id")); sf != "" {
		t.Fatalf("ProbeAccount(removed-id) = %q, want empty", sf)
	}
	// Explicit covered storefront selects that storefront rather than regions[0].
	if _, sf := c.ProbeAccount(amcore.WithRegion(t.Context(), "us")); sf != "us" {
		t.Fatalf("ProbeAccount(us) = %q, want us", sf)
	}
	// Uncovered storefront returns empty rather than silently switching regions.
	if _, sf := c.ProbeAccount(amcore.WithRegion(t.Context(), "de")); sf != "" {
		t.Fatalf("ProbeAccount(de) = %q, want empty", sf)
	}
}

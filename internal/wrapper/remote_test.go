package wrapper

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"amdl/internal/buildinfo"
	"amdl/internal/config"

	amcore "github.com/SyngUp/amcore-hiro-go"
)

func TestHybridAndRemoteWrapperRouting(t *testing.T) {
	t.Parallel()
	const wantToken = "wm-test-token"
	aesKey := base64.RawStdEncoding.EncodeToString([]byte("0123456789abcdef"))
	aesIV := base64.RawStdEncoding.EncodeToString([]byte("fedcba9876543210"))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+wantToken {
			w.Header().Set("WWW-Authenticate", `Bearer realm="wrapper-manager-relay"`)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":-1,"msg":"invalid or missing API key"}`))
			return
		}
		switch r.URL.Path {
		case "/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"ready":       true,
					"clientCount": 12,
					"degraded":    1,
					"regions":     []string{"us", "gb", "jp"},
					"capabilities": map[string]any{
						"key":        true,
						"keyFormats": []string{"aes128cbc", "x86"},
					},
				},
			})
		case "/m3u8":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{"m3u8": "https://cdn.example/remote-master.m3u8"},
			})
		case "/key":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{"arch": "aes128cbc", "key": aesKey, "iv": aesIV},
			})
		case "/lyrics":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{"lyrics": "<tt>remote</tt>"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	stateDir := t.TempDir()
	addrWithKey := strings.Replace(srv.URL, "http://", "http://"+wantToken+"@", 1)
	c, err := Open(stateDir, OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper: config.WrapperConfig{
			Enabled: true,
			Address: addrWithKey,
		},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	if !c.TokenSet() {
		t.Fatal("expected TokenSet() == true from embedded userinfo URL")
	}

	ctx := context.Background()
	st, err := c.Status(ctx)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !st.Ready || !st.LoggedIn || !st.LoginSupported {
		t.Fatalf("unexpected status: %+v", st)
	}
	if !slices.Equal(st.Regions, []string{"us", "gb", "jp"}) {
		t.Fatalf("regions = %v, want [us gb jp]", st.Regions)
	}
	if st.Remote == nil || !st.Remote.Configured || !st.Remote.Active || !st.Remote.Ready || !st.Remote.CompactKey {
		t.Fatalf("unexpected remote block: %+v", st.Remote)
	}
	if strings.Contains(st.Remote.Address, wantToken) {
		t.Fatalf("Remote.Address leaked token: %q", st.Remote.Address)
	}

	// Covered region ("gb") routes to remote wrapper for M3U8, Key, Lyrics.
	gbCtx := amcore.WithAccount(ctx, "gb")
	if m3u8, err := c.M3U8(gbCtx, "123"); err != nil || m3u8 != "https://cdn.example/remote-master.m3u8" {
		t.Fatalf("M3U8(gb) = (%q, %v)", m3u8, err)
	}
	if dec, err := c.Key(gbCtx, "123", "skd://itunes.apple.com/p123/c6"); err != nil || dec == nil {
		t.Fatalf("Key(gb) = (%v, %v)", dec, err)
	}
	if lyr, err := c.Lyrics(gbCtx, "123", LyricsRequestOptions{Syllable: true}); err != nil || lyr != "<tt>remote</tt>" {
		t.Fatalf("Lyrics(gb) = (%q, %v)", lyr, err)
	}

	// Pausing at runtime keeps Address/Token configured while stopping remote routing.
	if err := c.ConfigureRemote(config.WrapperConfig{
		Enabled: false,
		Address: addrWithKey,
	}); err != nil {
		t.Fatalf("ConfigureRemote(paused): %v", err)
	}
	if !c.TokenSet() {
		t.Fatal("expected TokenSet() == true while remote wrapper is paused")
	}
	stPaused, err := c.Status(ctx)
	if err != nil {
		t.Fatalf("Status(paused): %v", err)
	}
	if stPaused.LoggedIn || len(stPaused.Regions) != 0 {
		t.Fatalf("paused remote wrapper should not count as logged in: %+v", stPaused)
	}
	if stPaused.Remote == nil || !stPaused.Remote.Configured || stPaused.Remote.Active || stPaused.Remote.Ready || strings.Contains(stPaused.Remote.Address, wantToken) {
		t.Fatalf("unexpected paused remote block: %+v", stPaused.Remote)
	}
	if c.UsesRemoteFor(gbCtx) {
		t.Fatal("expected UsesRemoteFor(gb) == false while remote wrapper is paused")
	}

	// Clearing address at runtime disables remote routing cleanly.
	if err := c.ConfigureRemote(config.WrapperConfig{}); err != nil {
		t.Fatalf("ConfigureRemote(empty): %v", err)
	}
	stLocal, err := c.Status(ctx)
	if err != nil {
		t.Fatalf("Status(local): %v", err)
	}
	if stLocal.LoggedIn || len(stLocal.Regions) != 0 || stLocal.Remote != nil {
		t.Fatalf("unexpected local status: %+v", stLocal)
	}

	// Configuring a bad token surfaces the error in Status.Remote.Error and ProbeRemote returns ErrUnauthorized.
	if _, err := ProbeRemote(ctx, config.WrapperConfig{
		Address: srv.URL,
		Token:   "wrong-token",
	}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("ProbeRemote(bad token) err = %v, want ErrUnauthorized", err)
	}
}

func TestHybridRoutesRemoteRegionsFirstAndLocalForUncovered(t *testing.T) {
	t.Parallel()

	var statusCalls, m3u8Calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status":
			statusCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"ready":   true,
					"regions": []string{"us", "jp"},
				},
			})
		case "/m3u8":
			m3u8Calls++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{"m3u8": "https://cdn.example/remote-priority.m3u8"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Build a Client with a remote covering [us, jp] and NO prior Status() call
	// to verify lazy region probing + remote-first routing on covered regions.
	c, err := Open(t.TempDir(), OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper: config.WrapperConfig{
			Enabled: true,
			Address: srv.URL,
		},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	ctx := context.Background()

	// Remote covers "us" -> UsesRemoteFor("us") triggers one lazy probe and routes remote.
	usCtx := amcore.WithAccount(ctx, "us")
	if !c.UsesRemoteFor(usCtx) {
		t.Fatal("expected UsesRemoteFor(us) == true when remote covers us")
	}
	if statusCalls != 1 {
		t.Fatalf("lazy status probe calls = %d, want 1", statusCalls)
	}
	if m3u8, err := c.M3U8(usCtx, "999"); err != nil || m3u8 != "https://cdn.example/remote-priority.m3u8" {
		t.Fatalf("M3U8(us) = (%q, %v)", m3u8, err)
	}
	if m3u8Calls != 1 {
		t.Fatalf("remote M3U8 calls = %d, want 1", m3u8Calls)
	}

	// Verify remoteCovers directly for covered vs uncovered regions.
	if !c.remoteCovers("US") || !c.remoteCovers("jp") {
		t.Fatal("expected remoteCovers(US) and remoteCovers(jp) to be true")
	}
	if c.remoteCovers("hk") {
		t.Fatal("expected remoteCovers(hk) to be false")
	}

	// When a ready local account also covers "us", "us" prefers local Hiro while
	// remote-only "jp" still routes directly to the remote wrapper.
	c.localAccountsFn = func() []amcore.AccountInfo {
		return []amcore.AccountInfo{{ID: "local-us", Name: "me@icloud.com", Region: "us", Ready: true}}
	}
	if c.UsesRemoteFor(usCtx) {
		t.Fatal("expected UsesRemoteFor(us) == false when local Hiro has a ready us account")
	}
	if !c.UsesRemoteFor(amcore.WithAccount(ctx, "jp")) {
		t.Fatal("expected UsesRemoteFor(jp) == true when only remote covers jp")
	}
	if c.UsesRemoteFor(amcore.WithAccount(ctx, "hk")) {
		t.Fatal("expected UsesRemoteFor(hk) == false when neither covers hk and local has a ready account")
	}

	// An unavailable *storefront* may use the remote wrapper. A request for
	// one particular login must not silently switch identity instead.
	c.observeError(ctx, "local-us", amcore.ErrSessionExpired)
	if !c.UsesRemoteFor(usCtx) {
		t.Fatal("expected regional fallback after the only local login expired")
	}
	for _, sel := range []string{"local-us", "me@icloud.com", amcore.AccountID("me@icloud.com"), "removed@example.com"} {
		if c.UsesRemoteFor(amcore.WithAccount(ctx, sel)) {
			t.Fatalf("explicit account %q was redirected", sel)
		}
	}
	if ids, explicit := c.localCandidates(amcore.AccountID("me@icloud.com")); !explicit || !slices.Equal(ids, []string{"local-us"}) {
		t.Fatalf("login alias was not pinned locally: %v explicit=%v", ids, explicit)
	}

	// Clearing remote address stops routing to remote.
	if err := c.ConfigureRemote(config.WrapperConfig{}); err != nil {
		t.Fatalf("ConfigureRemote(empty): %v", err)
	}
	if c.UsesRemoteFor(amcore.WithAccount(ctx, "jp")) {
		t.Fatal("expected UsesRemoteFor(jp) == false after clearing wrapper.address")
	}
}

func TestConfigureRemoteRateLimitAppliesAndUpdatesInPlace(t *testing.T) {
	t.Parallel()

	var m3u8Calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status":
			_, _ = w.Write([]byte(`{"code":0,"msg":"SUCCESS","data":{"ready":true,"regions":["jp"]}}`))
		case "/m3u8":
			m3u8Calls++
			_, _ = w.Write([]byte(`{"code":0,"msg":"SUCCESS","data":{"m3u8":"https://cdn.example/master.m3u8"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	baseCfg := config.WrapperConfig{
		Enabled:              true,
		Address:              srv.URL,
		TimeoutSeconds:       30,
		MaxRequestsPerSecond: 5,
	}
	c, err := Open(t.TempDir(), OpenOptions{Wrapper: baseCfg})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	ctx := context.Background()
	binding, _, err := c.BindPlayback(ctx, "", "jp")
	if err != nil || binding == nil || !binding.IsRemote() {
		t.Fatalf("BindPlayback = (%v, %v), want active remote binding", binding, err)
	}
	if _, rc := c.remoteSnapshot(); rc == nil || rc.RateLimit() != 5 {
		t.Fatalf("initial remote RateLimit = %v, want 5", rc)
	}
	if _, err := c.M3U8(amcore.WithRegion(ctx, "jp"), "42"); err != nil {
		t.Fatalf("M3U8: %v", err)
	}
	_, beforeRC := c.remoteSnapshot()

	// Updating only MaxRequestsPerSecond updates the existing remote client in
	// place without cancelling playback bindings or dropping cached M3U8s.
	updated := baseCfg
	updated.MaxRequestsPerSecond = 0
	if err := c.ConfigureRemote(updated); err != nil {
		t.Fatalf("ConfigureRemote(rate=0): %v", err)
	}
	_, afterRC := c.remoteSnapshot()
	if afterRC != beforeRC {
		t.Fatal("ConfigureRemote replaced remote client on rate-limit-only change")
	}
	if afterRC.RateLimit() != 0 {
		t.Fatalf("updated remote RateLimit = %v, want 0", afterRC.RateLimit())
	}
	if !binding.Ready() {
		t.Fatal("rate-limit-only ConfigureRemote cancelled active PlaybackBinding")
	}
	if _, err := c.M3U8(amcore.WithRegion(ctx, "jp"), "42"); err != nil {
		t.Fatalf("cached M3U8: %v", err)
	}
	if m3u8Calls != 1 {
		t.Fatalf("m3u8Calls = %d, want 1 (in-memory M3U8 cache preserved)", m3u8Calls)
	}
}

func TestRemoteLimitsPropagationClampingAndAutoProbe(t *testing.T) {
	t.Parallel()
	var (
		statusCalls int
		tier        = "demo"
		maxConc     = 6
		maxRPS      = 10.0
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/status":
			statusCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"ready":   true,
					"regions": []string{"jp", "us"},
					"limits": map[string]any{
						"maxConcurrency":        maxConc,
						"maxRequestsPerSecond":  maxRPS,
						"maxRequestsPerMinute":  120,
						"edgeRequestsPerSecond": 20,
						"tier":                  tier,
					},
				},
			})
		case "/m3u8":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{"m3u8": "https://cdn.example/demo.m3u8"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Pure-remote client with local MaxRequestsPerSecond=0 (unlimited) and NO prior Status() call
	//    (mirrors WASM demo.amdl.dev / CLI cold start): first M3U8 auto-probes /status and enforces limits.
	c, err := Open(t.TempDir(), OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper: config.WrapperConfig{
			Enabled:              true,
			Address:              srv.URL,
			MaxRequestsPerSecond: 0,
		},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	ctx := context.Background()
	if _, err := c.M3U8(ctx, "101"); err != nil {
		t.Fatalf("M3U8: %v", err)
	}
	if statusCalls != 1 {
		t.Fatalf("auto-probe /status calls = %d, want 1", statusCalls)
	}
	st, err := c.Status(ctx)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.Remote == nil || st.Remote.Limits == nil {
		t.Fatalf("expected Remote.Limits, got %+v", st.Remote)
	}
	if st.Remote.Limits.MaxConcurrency != 6 || st.Remote.Limits.MaxRequestsPerSecond != 10 || st.Remote.Limits.EffectiveRPS != 10 || st.Remote.Limits.Tier != "demo" {
		t.Fatalf("unexpected demo limits: %+v", st.Remote.Limits)
	}

	// 2. When the server advertises maxRequestsPerSecond (10), both higher (50)
	//    and default/lower (5) local values follow the server-managed ceiling so
	//    the backend matches the locked Settings input and never starves at default 5.
	if err := c.ConfigureRemote(config.WrapperConfig{Enabled: true, Address: srv.URL, MaxRequestsPerSecond: 50}); err != nil {
		t.Fatal(err)
	}
	st, err = c.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Remote.Limits.EffectiveRPS != 10 {
		t.Fatalf("EffectiveRPS with local=50, server=10 = %v, want 10", st.Remote.Limits.EffectiveRPS)
	}
	if err := c.ConfigureRemote(config.WrapperConfig{Enabled: true, Address: srv.URL, MaxRequestsPerSecond: 5}); err != nil {
		t.Fatal(err)
	}
	st, err = c.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Remote.Limits.EffectiveRPS != 10 {
		t.Fatalf("EffectiveRPS with local=5, server=10 = %v, want 10", st.Remote.Limits.EffectiveRPS)
	}

	// 3. Upgrade tier on server -> ProbeRemote and Status reflect new limits,
	//    and omitting maxRequestsPerSecond (unlimited tier) restores local 5 RPS.
	tier, maxConc, maxRPS = "sponsor", 16, 20
	probed, err := ProbeRemote(ctx, config.WrapperConfig{Address: srv.URL, MaxRequestsPerSecond: 5})
	if err != nil {
		t.Fatalf("ProbeRemote: %v", err)
	}
	if probed.Limits == nil || probed.Limits.MaxConcurrency != 16 || probed.Limits.MaxRequestsPerSecond != 20 || probed.Limits.EffectiveRPS != 20 || probed.Limits.Tier != "sponsor" {
		t.Fatalf("unexpected ProbeRemote limits: %+v", probed.Limits)
	}
	tier, maxConc, maxRPS = "unlimited", 32, 0
	probed, err = ProbeRemote(ctx, config.WrapperConfig{Address: srv.URL, MaxRequestsPerSecond: 5})
	if err != nil {
		t.Fatalf("ProbeRemote unlimited: %v", err)
	}
	if probed.Limits == nil || probed.Limits.MaxConcurrency != 32 || probed.Limits.MaxRequestsPerSecond != 0 || probed.Limits.EffectiveRPS != 5 || probed.Limits.Tier != "unlimited" {
		t.Fatalf("unexpected ProbeRemote unlimited limits: %+v", probed.Limits)
	}
}

func TestRemoteWrapperUserAgent(t *testing.T) {
	t.Parallel()

	var (
		mu       sync.Mutex
		seenByEP = map[string]string{}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenByEP[r.URL.Path] = r.Header.Get("User-Agent")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/status":
			_, _ = w.Write([]byte(`{"code":0,"msg":"SUCCESS","data":{"ready":true,"regions":["jp"]}}`))
		case "/m3u8":
			_, _ = w.Write([]byte(`{"code":0,"msg":"SUCCESS","data":{"m3u8":"https://cdn.example/master.m3u8"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	wantDefault := buildinfo.WrapperUserAgent()
	if !strings.HasPrefix(wantDefault, "AMDL/") || strings.Contains(wantDefault, "Go-http-client") {
		t.Fatalf("unexpected buildinfo.WrapperUserAgent() = %q", wantDefault)
	}

	// 1. ProbeRemote sends AMDL's platform/version User-Agent.
	if _, err := ProbeRemote(t.Context(), config.WrapperConfig{Enabled: true, Address: srv.URL}); err != nil {
		t.Fatalf("ProbeRemote: %v", err)
	}
	mu.Lock()
	gotProbe := seenByEP["/status"]
	mu.Unlock()
	if gotProbe != wantDefault {
		t.Fatalf("ProbeRemote User-Agent = %q, want %q", gotProbe, wantDefault)
	}

	// 2. Client.ConfigureRemote sends AMDL's platform/version User-Agent on status and playback endpoints.
	c, err := Open(t.TempDir(), OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: srv.URL},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	if _, err := c.Status(t.Context()); err != nil {
		t.Fatalf("Status: %v", err)
	}
	if _, err := c.M3U8(amcore.WithRegion(t.Context(), "jp"), "12345"); err != nil {
		t.Fatalf("M3U8: %v", err)
	}
	mu.Lock()
	gotStatus := seenByEP["/status"]
	gotM3U8 := seenByEP["/m3u8"]
	mu.Unlock()
	if gotStatus != wantDefault {
		t.Fatalf("Client /status User-Agent = %q, want %q", gotStatus, wantDefault)
	}
	if gotM3U8 != wantDefault {
		t.Fatalf("Client /m3u8 User-Agent = %q, want %q", gotM3U8, wantDefault)
	}

	// 3. Explicit OpenOptions.UserAgent override is honored.
	const customUA = "AMDL/9.9.9 (linux/amd64; test)"
	cCustom, err := Open(t.TempDir(), OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: srv.URL},
		UserAgent:   customUA,
	})
	if err != nil {
		t.Fatalf("Open(custom UA): %v", err)
	}
	defer cCustom.Close()
	if _, err := cCustom.Status(t.Context()); err != nil {
		t.Fatalf("custom Status: %v", err)
	}
	mu.Lock()
	gotCustom := seenByEP["/status"]
	mu.Unlock()
	if gotCustom != customUA {
		t.Fatalf("custom /status User-Agent = %q, want %q", gotCustom, customUA)
	}
}

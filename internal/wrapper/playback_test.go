package wrapper

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/config"

	amcore "github.com/SyngUp/amcore-hiro-go"
)

func TestBindPlaybackRemoteLifecycleAndRedaction(t *testing.T) {
	t.Parallel()
	const tok = "secret-playback-token"
	aesKey := base64.RawStdEncoding.EncodeToString([]byte("0123456789abcdef"))
	aesIV := base64.RawStdEncoding.EncodeToString([]byte("fedcba9876543210"))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/m3u8":
			if r.Header.Get("Authorization") != "Bearer "+tok {
				w.Header().Set("WWW-Authenticate", `Bearer realm="wrapper-manager-relay"`)
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"code":-1,"msg":"unauthorized"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{"m3u8": "https://cdn.example/master.m3u8"},
			})
		case "/key":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{"arch": "aes128cbc", "key": aesKey, "iv": aesIV},
			})
		case "/lyrics":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{"lyrics": "<tt>remote-lyric</tt>"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c, err := Open(t.TempDir(), OpenOptions{KeyCacheDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	if b, sel, err := c.BindPlayback(t.Context(), "", "jp"); err != nil || b != nil || sel.Valid() {
		t.Fatalf("expected nil binding without remote wrapper, got b=%+v sel=%+v err=%v", b, sel, err)
	}

	var changes atomic.Int32
	c.SetPlaybackChangeHandler(func() { changes.Add(1) })

	if err := c.ConfigureRemote(config.WrapperConfig{
		Enabled: true,
		Address: srv.URL,
		Token:   tok,
	}); err != nil {
		t.Fatalf("ConfigureRemote enable: %v", err)
	}
	if changes.Load() != 1 {
		t.Fatalf("changes after enable = %d, want 1", changes.Load())
	}

	b, sel, err := c.BindPlayback(t.Context(), "", " JP ")
	if err != nil || b == nil || !b.Ready() || !b.IsRemote() || !sel.Remote {
		t.Fatalf("expected ready remote playback binding, got b=%+v sel=%+v err=%v", b, sel, err)
	}
	if b.Scope().Storefront != "jp" {
		t.Fatalf("Scope().Storefront = %q, want jp", b.Scope().Storefront)
	}
	if strings.Contains(b.Scope().AccountID, tok) || !strings.HasPrefix(b.Scope().AccountID, "remote:") {
		t.Fatalf("unexpected Scope().AccountID: %q", b.Scope().AccountID)
	}
	if b.SupportsActivity() || b.Reporter(t.Context(), nil, nil) != nil {
		t.Fatal("remote playback binding should not advertise listening-history reporting")
	}
	if u, err := b.M3U8(t.Context(), "123456"); err != nil || u != "https://cdn.example/master.m3u8" {
		t.Fatalf("M3U8 = %q, err=%v", u, err)
	}
	if k, err := b.Key(t.Context(), "123456", "skd://test"); err != nil || k == nil {
		t.Fatalf("Key = %v, err=%v", k, err)
	}
	if doc, err := b.Lyrics(t.Context(), "123456", amcore.LyricsOptions{Language: "ja"}); err != nil || doc != "<tt>remote-lyric</tt>" {
		t.Fatalf("Lyrics = %q, err=%v", doc, err)
	}

	// Bad bearer token surfaces as amcore.ErrUnauthorized for playback diagnostics.
	if err := c.ConfigureRemote(config.WrapperConfig{Enabled: true, Address: srv.URL, Token: "bad"}); err != nil {
		t.Fatalf("ConfigureRemote bad token: %v", err)
	}
	if b.Lifetime().Err() == nil || b.Ready() {
		t.Fatal("replacing remote wrapper did not revoke previous binding")
	}
	badB, _, err := c.BindPlayback(t.Context(), "", "jp")
	if err != nil || badB == nil {
		t.Fatalf("BindPlayback bad token = %v, err=%v", badB, err)
	}
	if _, err := badB.M3U8(t.Context(), "123456"); !errors.Is(err, amcore.ErrUnauthorized) {
		t.Fatalf("bad token M3U8 err = %v, want amcore.ErrUnauthorized", err)
	}

	if err := c.ConfigureRemote(config.WrapperConfig{Enabled: false, Address: srv.URL, Token: tok}); err != nil {
		t.Fatalf("ConfigureRemote disable: %v", err)
	}
	if badB.Lifetime().Err() == nil || badB.Ready() {
		t.Fatal("disabling remote wrapper did not revoke binding")
	}
	if next, _, err := c.BindPlayback(t.Context(), "", "jp"); err != nil || next != nil {
		t.Fatalf("expected nil binding after disable, got %+v err=%v", next, err)
	}
}

func TestPlaybackMatchesDownloadHybridRouting(t *testing.T) {
	t.Parallel()
	var statusCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status" {
			http.NotFound(w, r)
			return
		}
		statusCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0, "msg": "SUCCESS",
			"data": map[string]any{
				"ready":   true,
				"regions": []string{"us", "jp"},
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
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()
	c.nowFn = func() time.Time { return now }
	c.localAccountsFn = func() []amcore.AccountInfo {
		return []amcore.AccountInfo{{ID: "local-us", Name: "me@icloud.com", Region: "us", Ready: true}}
	}

	ctx := context.Background()
	// Hybrid storefront lookup lazily probes remote regions once and matches UsesRemoteFor.
	c.PreparePlayback(ctx, "", "jp")
	if statusCalls.Load() != 1 {
		t.Fatalf("status probe calls = %d, want 1", statusCalls.Load())
	}
	if sel := c.SelectPlayback("", "jp"); !sel.Remote || sel.Storefront != "jp" {
		t.Fatalf("jp selection = %+v, want remote jp", sel)
	}
	if !c.UsesRemoteFor(amcore.WithRegion(ctx, "jp")) {
		t.Fatal("download UsesRemoteFor(jp) diverged from playback")
	}
	if sel := c.SelectPlayback("", "us"); sel.Remote || sel.AccountID != "local-us" {
		t.Fatalf("us selection = %+v, want local-us", sel)
	}
	if c.UsesRemoteFor(amcore.WithRegion(ctx, "us")) {
		t.Fatal("download UsesRemoteFor(us) diverged from playback")
	}
	if sel := c.SelectPlayback("", "hk"); sel.Remote || sel.AccountID != "local-us" {
		t.Fatalf("hk selection = %+v, want local-us fallback", sel)
	}
	if c.UsesRemoteFor(amcore.WithRegion(ctx, "hk")) {
		t.Fatal("download UsesRemoteFor(hk) diverged from playback")
	}
	// Explicit local account never switches to remote.
	if sel := c.SelectPlayback("local-us", "jp"); sel.Remote || sel.AccountID != "local-us" {
		t.Fatalf("explicit local-us selection = %+v, want local-us", sel)
	}

	// Temporary cooldown on local-us falls back to remote for us while preserving retry.
	c.observeError(ctx, "local-us", amcore.ErrDeviceLimitReached)
	if sel := c.SelectPlayback("", "us"); !sel.Remote || sel.Storefront != "us" || !sel.Retry.Equal(now.Add(deviceLimitCooldown)) {
		t.Fatalf("cooldown us selection = %+v, want remote us with retry", sel)
	}
	// Explicit login stays pinned locally even when degraded.
	if sel := c.SelectPlayback("local-us", ""); sel.Valid() {
		t.Fatalf("degraded explicit local-us should not redirect to remote: %+v", sel)
	}
}

func TestRemoteStatusErrorPreservesHybridPlaybackCoverage(t *testing.T) {
	t.Parallel()
	var failStatus atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status" {
			http.NotFound(w, r)
			return
		}
		if failStatus.Load() {
			w.WriteHeader(http.StatusGatewayTimeout)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0, "msg": "SUCCESS",
			"data": map[string]any{"ready": true, "regions": []string{"jp"}},
		})
	}))
	defer srv.Close()

	c, err := Open(t.TempDir(), OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: srv.URL},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()
	c.localAccountsFn = func() []amcore.AccountInfo {
		return []amcore.AccountInfo{{ID: "local-cn", Name: "cn@icloud.com", Region: "cn", Ready: true}}
	}

	c.PreparePlayback(t.Context(), "", "jp")
	if sel := c.SelectPlayback("", "jp"); !sel.Remote || sel.Storefront != "jp" {
		t.Fatalf("initial jp selection = %+v, want remote jp", sel)
	}

	var changes atomic.Int32
	c.SetPlaybackChangeHandler(func() { changes.Add(1) })

	// A transient /status failure still reports the remote error in Status(),
	// but keeps last confirmed coverage so active hybrid playback is not dropped.
	failStatus.Store(true)
	st, err := c.Status(t.Context())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.Remote == nil || st.Remote.Error == "" {
		t.Fatalf("expected remote error to be reported, got %+v", st.Remote)
	}
	if changes.Load() != 0 {
		t.Fatalf("transient status failure fired %d playbackChanged notifications, want 0", changes.Load())
	}
	if sel := c.SelectPlayback("", "jp"); !sel.Remote || sel.Storefront != "jp" {
		t.Fatalf("jp selection after transient status error = %+v, want remote jp preserved", sel)
	}
}

func TestPreparePlaybackRetriesAfterUnreadyRemoteStatus(t *testing.T) {
	t.Parallel()
	var ready atomic.Bool
	var statusCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status" {
			http.NotFound(w, r)
			return
		}
		statusCalls.Add(1)
		if !ready.Load() {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{"ready": false, "regions": []string{}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0, "msg": "SUCCESS",
			"data": map[string]any{"ready": true, "regions": []string{"jp"}},
		})
	}))
	defer srv.Close()

	c, err := Open(t.TempDir(), OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: srv.URL},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()
	c.localAccountsFn = func() []amcore.AccountInfo {
		return []amcore.AccountInfo{{ID: "local-cn", Name: "cn@icloud.com", Region: "cn", Ready: true}}
	}

	// Startup status reports ready: false.
	if _, err := c.Status(t.Context()); err != nil {
		t.Fatalf("initial Status: %v", err)
	}
	if sel := c.SelectPlayback("", "jp"); sel.Remote || sel.AccountID != "local-cn" {
		t.Fatalf("unready jp selection = %+v, want local-cn fallback", sel)
	}

	// Once remote recovers and cooldown elapses, PreparePlayback reprobes without an explicit Status().
	ready.Store(true)
	c.remoteMu.Lock()
	c.remoteProbeAt = time.Now().Add(-remoteRegionRetryCooldown - time.Second)
	c.remoteMu.Unlock()

	c.PreparePlayback(t.Context(), "", "jp")
	if statusCalls.Load() < 2 {
		t.Fatalf("status calls after recovery = %d, want >= 2", statusCalls.Load())
	}
	if sel := c.SelectPlayback("", "jp"); !sel.Remote || sel.Storefront != "jp" {
		t.Fatalf("recovered jp selection = %+v, want remote jp", sel)
	}
}

func TestPlaybackBindingWebPlaybackMusicVideoRejectsUnsafeURLs(t *testing.T) {
	t.Parallel()
	var payload atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"ready":        true,
					"regions":      []string{"jp"},
					"capabilities": map[string]any{"key": true, "webPlayback": true, "license": true},
				},
			})
		case "/webplayback":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": payload.Load(),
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
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	c.PreparePlayback(t.Context(), "", "jp")
	sel := c.SelectVideoPlayback("", "jp")
	b, err := c.BindSelection(sel)
	if err != nil || b == nil {
		t.Fatalf("BindSelection(%+v) = (%v, %v)", sel, b, err)
	}

	for i, bad := range []map[string]any{
		{"adamId": "1", "m3u8": "https://evil.example/master.m3u8"},
		{"adamId": "2", "m3u8": "http://169.254.169.254/latest/meta-data/"},
		{"adamId": "3", "m3u8": "http://[::ffff:127.0.0.1]/secret.m3u8"},
		{"adamId": "4", "m3u8": "file:///etc/passwd"},
		{
			"adamId":       "5",
			"m3u8":         "https://mvod.itunes.apple.com/master.m3u8",
			"keyServerUrl": "https://evil.example/license",
		},
		{
			"adamId":     "6",
			"m3u8":       "https://mvod.itunes.apple.com/master.m3u8",
			"keyCertUrl": "https://evil.example/cert.der",
		},
	} {
		payload.Store(bad)
		if _, err := b.WebPlaybackMusicVideo(t.Context(), "9100"+string(rune('0'+i))); !errors.Is(err, ErrUnsafeRemoteURL) {
			t.Errorf("case %d (%v): err = %v, want ErrUnsafeRemoteURL", i, bad, err)
		}
	}

	payload.Store(map[string]any{
		"adamId":       "91999",
		"m3u8":         "https://mvod.itunes.apple.com/master.m3u8",
		"keyServerUrl": "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/acquireWebPlaybackLicense",
		"keyCertUrl":   "https://aod.itunes.apple.com/fairplay.cer",
	})
	vid, err := b.WebPlaybackMusicVideo(t.Context(), "91999")
	if err != nil || vid.HLSPlaylistURL != "https://mvod.itunes.apple.com/master.m3u8" {
		t.Fatalf("valid Apple MV on PlaybackBinding failed: (%+v, %v)", vid, err)
	}
}

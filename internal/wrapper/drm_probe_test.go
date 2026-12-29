package wrapper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/config"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/account"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/fairplay"
	amwrapper "github.com/SyngUp/amcore-hiro-go/wrapper"
)

func TestProbeAccountHonorsSelectorAndHealth(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	c := &Client{
		nowFn: func() time.Time { return now },
		localAccountsFn: func() []amcore.AccountInfo {
			return []amcore.AccountInfo{
				{ID: "acct-jp", Name: "jp@example.com", Region: "jp", Ready: true},
				{ID: "acct-cn-default", Name: "cn@example.com", Region: "cn", Ready: true, Default: true},
				{ID: "acct-cn-alt", Name: "cn-alt@example.com", Region: "CN", Ready: true},
				{ID: "acct-excluded", Name: "off@example.com", Region: "gb", Ready: true},
				{ID: "acct-not-ready", Name: "nr@example.com", Region: "us", Ready: false},
				{ID: "acct-no-region", Name: "nr2@example.com", Ready: true},
			}
		},
	}
	c.SetSchedulingExcluded([]string{"acct-excluded"})

	check := func(ctx context.Context, id, sf string) {
		t.Helper()
		got, region := c.ProbeAccount(ctx)
		if region != sf || sf != "" && amcore.AccountFromContext(got) != id {
			t.Fatalf("probe account %q/%q, want %q/%q", amcore.AccountFromContext(got), region, id, sf)
		}
	}
	check(t.Context(), "acct-cn-default", "cn")
	check(amcore.WithRegion(t.Context(), "jp"), "acct-jp", "jp")
	check(amcore.WithAccount(t.Context(), "acct-cn-alt"), "acct-cn-alt", "cn")
	check(amcore.WithRegion(t.Context(), "gb"), "", "")
	check(amcore.WithRegion(t.Context(), "us"), "", "")
	check(amcore.WithRegion(t.Context(), "de"), "", "")

	c.observeError(t.Context(), "acct-cn-default", amcore.ErrDeviceLimitReached)
	check(t.Context(), "", "")
	check(amcore.WithRegion(t.Context(), "cn"), "acct-cn-alt", "cn")
}

func TestDRMAdapterErrorMappingPreservesCanonicalSentinels(t *testing.T) {
	t.Parallel()

	t.Run("session expired preserves account and amcore sentinels", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			err  error
		}{
			{name: "account_sentinel", err: fmt.Errorf("amcore: %w", account.ErrSessionExpired)},
			{name: "amcore_sentinel", err: amcore.ErrSessionExpired},
			{name: "ampapi_401", err: ampapi.RequestError{StatusCode: http.StatusUnauthorized, Body: "expired"}},
		} {
			c := &Client{
				nativeWebPlaybackMVFn: func(context.Context, string) (ampapi.WebPlaybackVideo, error) {
					return ampapi.WebPlaybackVideo{}, tc.err
				},
			}
			_, err := c.WebPlaybackMusicVideo(amcore.WithRegion(t.Context(), "jp"), "12345")
			if !errors.Is(err, ErrSessionExpired) {
				t.Fatalf("%s: err = %v, want wrapper.ErrSessionExpired", tc.name, err)
			}
			if errors.Is(tc.err, account.ErrSessionExpired) && (!errors.Is(err, account.ErrSessionExpired) || !errors.Is(err, amcore.ErrSessionExpired)) {
				t.Fatalf("%s: err = %v, lost account/amcore.ErrSessionExpired chain", tc.name, err)
			}
		}
	})

	t.Run("device limit and regional unavailable chains preserved", func(t *testing.T) {
		t.Parallel()
		c := &Client{
			nativeAcquireDRMLicenseFn: func(context.Context, string, string, string, []byte) ([]byte, error) {
				return nil, fmt.Errorf("amcore: %w", amcore.ErrDeviceLimitReached)
			},
			nativeAcquireFairPlayMVKeyFn: func(context.Context, string, string, amcore.FairPlayMusicVideoKeyOptions) (*amcore.KeyMaterial, error) {
				return nil, fmt.Errorf("amcore: %w", amcore.ErrRegionalUnavailable)
			},
		}
		_, err := c.AcquireDRMLicense(amcore.WithRegion(t.Context(), "jp"), "123", ampapi.KeySystemWidevine, "skd://k", []byte("ch"))
		if !errors.Is(err, ErrDeviceLimitReached) || !errors.Is(err, amcore.ErrDeviceLimitReached) {
			t.Fatalf("AcquireDRMLicense err = %v, want wrapper + amcore ErrDeviceLimitReached", err)
		}
		_, err = c.AcquireFairPlayMusicVideoKey(amcore.WithRegion(t.Context(), "jp"), "123", "skd://mv", amcore.FairPlayMusicVideoKeyOptions{})
		if !errors.Is(err, amcore.ErrRegionalUnavailable) {
			t.Fatalf("AcquireFairPlayMusicVideoKey err = %v, want amcore.ErrRegionalUnavailable", err)
		}
	})

	t.Run("context and arguments forward intact on success", func(t *testing.T) {
		t.Parallel()
		var gotRegion, gotAccount string
		c := &Client{
			nativeWebPlaybackMVFn: func(ctx context.Context, adamID string) (ampapi.WebPlaybackVideo, error) {
				gotRegion = amcore.RegionFromContext(ctx)
				return ampapi.WebPlaybackVideo{HLSPlaylistURL: "https://cdn.example/" + adamID + ".m3u8"}, nil
			},
			nativeAcquireFairPlayMVKeyFn: func(ctx context.Context, adamID, keyURI string, opts amcore.FairPlayMusicVideoKeyOptions) (*amcore.KeyMaterial, error) {
				gotAccount = amcore.AccountFromContext(ctx)
				k, _ := fairplay.NewKey(make([]byte, 16), make([]byte, 16))
				return &amcore.KeyMaterial{Key: k, KeyURI: keyURI + ":" + adamID + ":" + opts.KeyServerURL}, nil
			},
		}
		vid, err := c.WebPlaybackMusicVideo(amcore.WithRegion(t.Context(), "jp"), "999")
		if err != nil || vid.HLSPlaylistURL != "https://cdn.example/999.m3u8" {
			t.Fatalf("WebPlaybackMusicVideo = (%+v, %v)", vid, err)
		}
		km, err := c.AcquireFairPlayMusicVideoKey(amcore.WithAccount(t.Context(), "acct-1"), "999", "skd://mv", amcore.FairPlayMusicVideoKeyOptions{KeyServerURL: "https://lic.example"})
		if err != nil || km == nil || km.KeyURI != "skd://mv:999:https://lic.example" {
			t.Fatalf("AcquireFairPlayMusicVideoKey = (%+v, %v)", km, err)
		}
		if gotRegion != "jp" || gotAccount != "acct-1" {
			t.Fatalf("forwarded ctx region=%q account=%q, want jp / acct-1", gotRegion, gotAccount)
		}
	})
}

func TestDRMHTTPClientUsesConfiguredOrBoundedDefault(t *testing.T) {
	t.Parallel()
	var nilClient *Client
	hc := nilClient.HTTPClient()
	if hc == nil || hc == http.DefaultClient || hc.Timeout <= 0 {
		t.Fatalf("default HTTPClient = %+v, want bounded non-DefaultClient", hc)
	}

	custom := &http.Client{Timeout: 12 * time.Second}
	c := &Client{httpClient: custom}
	if got := c.HTTPClient(); got != custom {
		t.Fatalf("configured HTTPClient = %p, want %p", got, custom)
	}
}

func TestDefaultDRMHTTPClientAndRemoteWebPlaybackBlockSSRF(t *testing.T) {
	t.Parallel()

	var internalHits atomic.Int32
	internalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		internalHits.Add(1)
		_, _ = w.Write([]byte("#EXTM3U\n"))
	}))
	defer internalSrv.Close()

	t.Run("defaultDRMHTTPClient blocks loopback private non-Apple and non-http URLs before dialing", func(t *testing.T) {
		t.Parallel()
		for _, badURL := range []string{
			internalSrv.URL + "/secret.m3u8",
			"file:///etc/passwd",
			"http://169.254.169.254/latest/meta-data/",
			"http://[::1]:18080/api/v1/config",
			"http://10.0.0.1/admin",
			"http://192.168.1.1/admin",
			"http://localhost:18080/api/v1/config",
			"http://0177.0.0.1/secret",
			"http://2130706433/secret",
			"http://metadata.goog/computeMetadata/v1/",
			"https://evil.example/master.m3u8",
			"http://[::ffff:127.0.0.1]/secret",
			"http://[2002:7f00:0001::1]/secret",
			"http://user:pass@aod.itunes.apple.com/master.m3u8",
		} {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, badURL, nil)
			if err != nil {
				continue
			}
			resp, err := defaultDRMHTTPClient.Do(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			if !errors.Is(err, ErrUnsafeRemoteURL) {
				t.Errorf("defaultDRMHTTPClient.Do(%q) err = %v, want ErrUnsafeRemoteURL", badURL, err)
			}
		}
		if internalHits.Load() != 0 {
			t.Fatalf("internal target dialed %d time(s), want 0", internalHits.Load())
		}
	})

	t.Run("defaultDRMHTTPClient CheckRedirect allows Apple CDN and blocks unsafe redirects", func(t *testing.T) {
		t.Parallel()
		makeReq := func(raw string) *http.Request {
			req, err := http.NewRequest(http.MethodGet, raw, nil)
			if err != nil {
				t.Fatalf("NewRequest(%q): %v", raw, err)
			}
			return req
		}

		// Valid Apple CDN redirects pass.
		next := makeReq("https://aod-ssl.itunes.apple.com/master.m3u8")
		next.Header.Set("Authorization", "Bearer secret")
		if err := defaultDRMHTTPClient.CheckRedirect(next, []*http.Request{makeReq("https://aod.itunes.apple.com/master.m3u8")}); err != nil {
			t.Fatalf("Apple CDN redirect failed: %v", err)
		}
		if next.Header.Get("Authorization") != "" {
			t.Fatal("Authorization header leaked across redirect")
		}
		if err := defaultDRMHTTPClient.CheckRedirect(makeReq("https://aod.itunes.apple.com/master.m3u8"), []*http.Request{makeReq("http://aod.itunes.apple.com/master.m3u8")}); err != nil {
			t.Fatalf("same-host HTTP->HTTPS upgrade failed: %v", err)
		}

		for _, tc := range []struct {
			name string
			prev string
			next string
			hops int
		}{
			{"loopback", "https://aod.itunes.apple.com/a", "http://127.0.0.1:18080/api/v1/config", 1},
			{"private_ip", "https://aod.itunes.apple.com/a", "http://10.0.0.1/secret", 1},
			{"file_scheme", "https://aod.itunes.apple.com/a", "file:///etc/passwd", 1},
			{"downgrade", "https://aod.itunes.apple.com/a", "http://aod.itunes.apple.com/a", 1},
			{"cross_host_non_apple", "https://aod.itunes.apple.com/a", "https://evil.example/b", 1},
			{"too_many_hops", "https://aod.itunes.apple.com/a", "https://aod.itunes.apple.com/b", maxDRMRedirects},
		} {
			via := make([]*http.Request, tc.hops)
			for i := range via {
				via[i] = makeReq(tc.prev)
			}
			if err := defaultDRMHTTPClient.CheckRedirect(makeReq(tc.next), via); !errors.Is(err, ErrUnsafeRemoteURL) {
				t.Errorf("%s: err = %v, want ErrUnsafeRemoteURL", tc.name, err)
			}
		}
	})

	t.Run("local loopback wrapper allows explicit loopback and Apple CDN URLs while rejecting non-Apple and private targets", func(t *testing.T) {
		t.Parallel()
		var nextM3U8 atomic.Value
		remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
					"data": map[string]any{
						"adamId": r.URL.Query().Get("adamId"),
						"m3u8":   nextM3U8.Load().(string),
					},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer remoteSrv.Close()

		for _, tc := range []struct {
			name string
			hc   *http.Client
		}{
			{name: "default_client", hc: nil},
			{name: "proxy_transport", hc: cdnhttp.NewProxyHTTPClient(nil, cdnhttp.ProxyOptions{MaxParallel: 2})},
		} {
			t.Run(tc.name, func(t *testing.T) {
				wc, err := Open(t.TempDir(), OpenOptions{
					KeyCacheDir: t.TempDir(),
					HTTPClient:  tc.hc,
					Wrapper:     config.WrapperConfig{Enabled: true, Address: remoteSrv.URL},
				})
				if err != nil {
					t.Fatal(err)
				}
				defer wc.Close()
				if !wc.AllowsLoopbackRemoteURLs() {
					t.Fatal("AllowsLoopbackRemoteURLs() = false for loopback wrapper, want true")
				}
				if _, err := wc.Status(t.Context()); err != nil {
					t.Fatal(err)
				}
				for i, bad := range []string{
					"file:///etc/passwd",
					"http://169.254.169.254/latest/meta-data/",
					"http://10.0.0.1/admin",
					"http://127.0.0.2:18080/api/v1/config",
					"http://aod.itunes.apple.com:/master.m3u8",
					"http://metadata.goog/computeMetadata/v1/",
					"https://evil.example/master.m3u8",
				} {
					nextM3U8.Store(bad)
					if _, err := wc.WebPlaybackMusicVideo(amcore.WithRegion(t.Context(), "jp"), fmt.Sprintf("9000%d", i)); !errors.Is(err, ErrUnsafeRemoteURL) {
						t.Errorf("WebPlaybackMusicVideo(%q) err = %v, want ErrUnsafeRemoteURL", bad, err)
					}
				}
				for i, allowed := range []string{
					internalSrv.URL + "/local.m3u8",
					"http://localhost:18080/local.m3u8",
					"http://[::1]:18080/local.m3u8",
					"https://mvod.itunes.apple.com/itunes-assets/mv/master.m3u8",
				} {
					nextM3U8.Store(allowed)
					vid, err := wc.WebPlaybackMusicVideo(amcore.WithRegion(t.Context(), "jp"), fmt.Sprintf("9009%d", i))
					if err != nil || vid.HLSPlaylistURL != allowed {
						t.Fatalf("allowed URL %q failed: (%+v, %v)", allowed, vid, err)
					}
				}
			})
		}
	})

	t.Run("public remote wrapper rejects loopback and non-Apple URLs and accepts Apple CDN URLs", func(t *testing.T) {
		t.Parallel()
		c := &Client{
			httpClient: &http.Client{Transport: stubGuardedTransport{}},
			remoteCfg:  config.WrapperConfig{Enabled: true, Address: "https://wrapper.example.com"},
		}
		if c.AllowsLoopbackRemoteURLs() {
			t.Fatal("AllowsLoopbackRemoteURLs() = true for public wrapper, want false")
		}
		for _, bad := range []string{
			internalSrv.URL + "/secret.m3u8",
			"http://localhost:18080/api/v1/config",
			"http://[::1]:18080/api/v1/config",
			"https://evil.example/master.m3u8",
			"http://169.254.169.254/latest/meta-data/",
			"http://10.0.0.1/admin",
			"file:///etc/passwd",
		} {
			if err := c.validateRemoteWebPlaybackVideo(ampapi.WebPlaybackVideo{HLSPlaylistURL: bad}); !errors.Is(err, ErrUnsafeRemoteURL) {
				t.Errorf("validateRemoteWebPlaybackVideo(%q) err = %v, want ErrUnsafeRemoteURL", bad, err)
			}
		}
		if err := c.validateRemoteWebPlaybackVideo(ampapi.WebPlaybackVideo{
			HLSPlaylistURL: "https://mvod.itunes.apple.com/itunes-assets/mv/master.m3u8",
			KeyServerURL:   "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/acquireWebPlaybackLicense",
			KeyCertURL:     "https://aod.itunes.apple.com/fairplay.cer",
		}); err != nil {
			t.Fatalf("valid Apple CDN WebPlaybackVideo rejected: %v", err)
		}
	})
}

type stubGuardedTransport struct{}

func (stubGuardedTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unused")
}
func (stubGuardedTransport) SSRFGuarded() bool { return true }

func TestGuardedDRMTransportMarker(t *testing.T) {
	t.Parallel()
	c := &Client{httpClient: &http.Client{Transport: stubGuardedTransport{}}}
	if !c.enforcesPublicRemoteURLs() {
		t.Fatal("enforcesPublicRemoteURLs() = false for SSRFGuarded transport, want true")
	}
	// AllowsLoopbackRemoteURLs accepts localhost/127.0.0.1/::1 and rejects
	// IPv4-mapped IPv6 and non-127.0.0.1 loopback addresses consistently.
	for _, tc := range []struct {
		addr string
		want bool
	}{
		{"http://localhost:18080", true},
		{"http://127.0.0.1:18080", true},
		{"http://[::1]:18080", true},
		{"http://[::ffff:127.0.0.1]:18080", false},
		{"http://127.0.0.2:18080", false},
	} {
		cl := &Client{remote: &amwrapper.Client{}, remoteCfg: config.WrapperConfig{Enabled: true, Address: tc.addr}}
		if got := cl.AllowsLoopbackRemoteURLs(); got != tc.want {
			t.Errorf("AllowsLoopbackRemoteURLs(%q) = %t, want %t", tc.addr, got, tc.want)
		}
	}
}

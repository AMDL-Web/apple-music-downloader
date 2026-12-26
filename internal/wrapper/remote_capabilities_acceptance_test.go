package wrapper

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"amdl/internal/config"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/classic"
)

type fakeHiroManager struct {
	mu               sync.Mutex
	statusCode       int
	ready            bool
	regions          []string
	caps             map[string]any
	omitCaps         bool
	classicVersion   atomic.Int32
	hitWebPlayback   atomic.Int32
	hitLicense       atomic.Int32
	hitLicensePR     atomic.Int32
	hitLicenseWV     atomic.Int32
	hitMVKey         atomic.Int32
	hitClassic       atomic.Int32
	lastRegion       string
	lastClassicID    string
	lastWebID        string
	lastLicenseDRM   string
	lastMVKeyURI     string
	classicNotFound  bool
	licenseErrStatus int
	licenseErrMsg    string
}

func newFakeHiroManager(t *testing.T, caps map[string]any) (*fakeHiroManager, *httptest.Server) {
	t.Helper()
	f := &fakeHiroManager{
		statusCode: http.StatusOK,
		ready:      true,
		regions:    []string{"jp", "us"},
		caps:       caps,
	}
	f.classicVersion.Store(1)
	aesKey := base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{0x11}, 16))
	aesIV := base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{0x22}, 16))
	mvKey := base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{0x33}, 16))
	mvIV := base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{0x44}, 16))
	classicKeyHex := hex.EncodeToString(bytes.Repeat([]byte{0x55}, 16))
	classicIVHex := hex.EncodeToString(bytes.Repeat([]byte{0x66}, 16))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		statusCode := f.statusCode
		ready := f.ready
		regions := append([]string(nil), f.regions...)
		capsSnap := f.caps
		omitCaps := f.omitCaps
		classic404 := f.classicNotFound
		licErrStatus := f.licenseErrStatus
		licErrMsg := f.licenseErrMsg
		f.mu.Unlock()

		switch r.URL.Path {
		case "/status":
			if statusCode != http.StatusOK {
				http.Error(w, "not found", statusCode)
				return
			}
			data := map[string]any{
				"ready":       ready,
				"regions":     regions,
				"clientCount": 2,
				"degraded":    0,
			}
			if !omitCaps && capsSnap != nil {
				data["capabilities"] = capsSnap
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "SUCCESS", "data": data})
		case "/m3u8":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{"m3u8": "https://cdn.example/audio-master.m3u8"},
			})
		case "/key":
			if r.URL.Query().Get("kind") == "mv" {
				f.hitMVKey.Add(1)
				f.mu.Lock()
				f.lastRegion = r.URL.Query().Get("region")
				f.lastMVKeyURI = r.URL.Query().Get("uri")
				f.mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0, "msg": "SUCCESS",
					"data": map[string]any{"arch": "aes128cbc", "key": mvKey, "iv": mvIV},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{"arch": "aes128cbc", "key": aesKey, "iv": aesIV},
			})
		case "/lyrics":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{"lyrics": "<tt>remote lyrics</tt>"},
			})
		case "/webplayback":
			f.hitWebPlayback.Add(1)
			f.mu.Lock()
			f.lastRegion = r.URL.Query().Get("region")
			f.lastWebID = r.URL.Query().Get("adamId")
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"adamId":    r.URL.Query().Get("adamId"),
					"m3u8":      "https://mvod.itunes.apple.com/mv-" + r.URL.Query().Get("region") + ".m3u8",
					"keyServer": "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/acquireWebPlaybackLicense",
					"keyCert":   "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/fpsCert",
				},
			})
		case "/license":
			f.hitLicense.Add(1)
			var body struct {
				DRMType   string `json:"drm-type"`
				Region    string `json:"region"`
				Challenge string `json:"challenge"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.DRMType == "pr" {
				f.hitLicensePR.Add(1)
			} else if body.DRMType == "wv" {
				f.hitLicenseWV.Add(1)
			}
			f.mu.Lock()
			f.lastRegion = body.Region
			f.lastLicenseDRM = body.DRMType
			f.mu.Unlock()
			if licErrStatus != 0 {
				w.WriteHeader(licErrStatus)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": licErrStatus, "msg": licErrMsg})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"license": base64.StdEncoding.EncodeToString([]byte("lic-" + body.DRMType)),
				},
			})
		case "/classic":
			f.hitClassic.Add(1)
			f.mu.Lock()
			f.lastRegion = r.URL.Query().Get("region")
			f.lastClassicID = r.URL.Query().Get("adamId")
			f.mu.Unlock()
			if classic404 {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 404, "msg": "No Classic assets"})
				return
			}
			v := f.classicVersion.Load()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"adamId": r.URL.Query().Get("adamId"),
					"title":  "Remote Classic Title",
					"assets": []map[string]any{
						{
							"flavor":        "HQ",
							"fileExtension": "m4p",
							"kind":          "song",
							"fileSize":      123456,
							"url":           "https://cdn.example/v" + string(rune('0'+v)) + "/song.m4p",
							"metadata":      map[string]any{"bitRate": 256, "sampleRate": 44100},
							"keys": map[string]any{
								"audio": map[string]any{"trackId": 1, "key": classicKeyHex, "iv": classicIVHex},
							},
						},
						{
							"flavor":        "1080p",
							"isVideo":       true,
							"fileExtension": "m4v",
							"kind":          "music-video",
							"fileSize":      9876543,
							"url":           "https://cdn.example/v" + string(rune('0'+v)) + "/mv.m4v",
							"metadata":      map[string]any{"bitRate": 8500},
							"keys": map[string]any{
								"video": map[string]any{"trackId": 1, "key": classicKeyHex, "iv": classicIVHex},
								"audio": map[string]any{"trackId": 2, "key": classicKeyHex, "iv": classicIVHex},
							},
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func TestRemoteCapabilitiesStatusAndProbeContract(t *testing.T) {
	t.Parallel()

	t.Run("full Hiro Manager exposes snake_case capabilities and preserves compact_key", func(t *testing.T) {
		t.Parallel()
		_, srv := newFakeHiroManager(t, map[string]any{
			"key":             true,
			"keyFormats":      []string{"aes128cbc"},
			"webPlayback":     true,
			"license":         true,
			"licenseDrmTypes": []string{"wv", "pr"},
			"mvFairPlayKey":   true,
			"classic":         true,
		})
		c, err := Open(t.TempDir(), OpenOptions{
			KeyCacheDir: t.TempDir(),
			Wrapper:     config.WrapperConfig{Enabled: true, Address: srv.URL},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()

		st, err := c.Status(t.Context())
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if st.Remote == nil || !st.Remote.CompactKey || st.Remote.Capabilities == nil {
			t.Fatalf("expected Remote.CompactKey and Remote.Capabilities: %+v", st.Remote)
		}
		caps := st.Remote.Capabilities
		if !caps.Key || !caps.WebPlayback || !caps.License || !caps.MVFairPlayKey || !caps.Classic ||
			!slices.Equal(caps.KeyFormats, []string{"aes128cbc"}) ||
			!slices.Equal(caps.LicenseDRMTypes, []string{"wv", "pr"}) {
			t.Fatalf("unexpected Remote.Capabilities: %+v", caps)
		}
		raw, err := json.Marshal(st.Remote)
		if err != nil {
			t.Fatal(err)
		}
		s := string(raw)
		for _, want := range []string{`"compact_key":true`, `"web_playback":true`, `"license_drm_types":["wv","pr"]`, `"mv_fairplay_key":true`, `"classic":true`} {
			if !strings.Contains(s, want) {
				t.Fatalf("RemoteStatus JSON missing %s: %s", want, s)
			}
		}

		probed, err := ProbeRemote(t.Context(), config.WrapperConfig{Enabled: true, Address: srv.URL})
		if err != nil {
			t.Fatalf("ProbeRemote: %v", err)
		}
		if probed.Capabilities == nil || !probed.Capabilities.Classic || !probed.Capabilities.WebPlayback || !probed.CompactKey {
			t.Fatalf("ProbeRemote capabilities mismatch: %+v", probed)
		}
		if !c.HasReadyAccount() || !c.SupportsFairPlayMV() || !c.SupportsClassic() ||
			!c.SupportsDRMLicense(ampapi.KeySystemWidevine) || !c.SupportsDRMLicense(ampapi.KeySystemPlayReady) {
			t.Fatalf("client capability helpers did not unlock for full Hiro Manager")
		}
	})

	t.Run("Hiro Manager with license disabled unlocks FairPlay MV and Classic while locking DRM license", func(t *testing.T) {
		t.Parallel()
		_, srv := newFakeHiroManager(t, map[string]any{
			"key":           true,
			"keyFormats":    []string{"aes128cbc"},
			"webPlayback":   true,
			"license":       false,
			"mvFairPlayKey": true,
			"classic":       true,
		})
		c, err := Open(t.TempDir(), OpenOptions{
			KeyCacheDir: t.TempDir(),
			Wrapper:     config.WrapperConfig{Enabled: true, Address: srv.URL},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if _, err := c.Status(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !c.HasReadyAccount() || !c.SupportsFairPlayMV() || !c.SupportsClassic() {
			t.Fatalf("expected HasReadyAccount/FairPlayMV/Classic true with license=false")
		}
		if c.SupportsDRMLicense("") || c.SupportsDRMLicense(ampapi.KeySystemWidevine) || c.SupportsDRMLicense(ampapi.KeySystemPlayReady) {
			t.Fatalf("expected SupportsDRMLicense false when remote license=false")
		}
	})

	t.Run("legacy wrapper-lite unlocks baseline webPlayback+license while native-lite keeps compactKey and ready=false fails closed", func(t *testing.T) {
		t.Parallel()
		f, srv := newFakeHiroManager(t, nil)
		f.omitCaps = true

		c, err := Open(t.TempDir(), OpenOptions{
			KeyCacheDir: t.TempDir(),
			Wrapper:     config.WrapperConfig{Enabled: true, Address: srv.URL},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()

		st, err := c.Status(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if st.Remote == nil || st.Remote.Capabilities == nil ||
			!st.Remote.Capabilities.WebPlayback || !st.Remote.Capabilities.License ||
			!slices.Equal(st.Remote.Capabilities.LicenseDRMTypes, []string{"wv", "pr"}) ||
			st.Remote.Capabilities.MVFairPlayKey || st.Remote.Capabilities.Classic {
			t.Fatalf("legacy wrapper-lite should unlock baseline webPlayback+license only: %+v", st.Remote)
		}
		if !c.HasReadyAccount() || !c.SupportsDRMLicense("") ||
			!c.SupportsDRMLicense(ampapi.KeySystemWidevine) || !c.SupportsDRMLicense(ampapi.KeySystemPlayReady) {
			t.Fatal("legacy wrapper-lite must unlock baseline PR/WV DRM license support")
		}
		if c.SupportsFairPlayMV() || c.SupportsClassic() {
			t.Fatal("legacy wrapper-lite must not unlock Hiro-only FairPlay MV or Classic")
		}

		// native-lite partial capabilities ({key, keyFormats}) preserves compactKey and unlocks baseline webPlayback+license.
		f.mu.Lock()
		f.omitCaps = false
		f.caps = map[string]any{
			"key":        true,
			"keyFormats": []string{"aes128cbc", "x86"},
		}
		f.mu.Unlock()
		stNative, err := c.Status(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if stNative.Remote == nil || !stNative.Remote.CompactKey || stNative.Remote.Capabilities == nil ||
			!stNative.Remote.Capabilities.WebPlayback || !stNative.Remote.Capabilities.License ||
			!slices.Equal(stNative.Remote.Capabilities.LicenseDRMTypes, []string{"wv", "pr"}) {
			t.Fatalf("native-lite partial capabilities mismatch: %+v", stNative.Remote)
		}
		if c.SupportsFairPlayMV() || c.SupportsClassic() {
			t.Fatal("native-lite must not unlock Hiro-only FairPlay MV or Classic")
		}

		// ready:false with non-empty capabilities must fail closed.
		f.mu.Lock()
		f.omitCaps = false
		f.ready = false
		f.caps = map[string]any{
			"key": true, "webPlayback": true, "license": true, "licenseDrmTypes": []string{"wv", "pr"},
			"mvFairPlayKey": true, "classic": true,
		}
		f.mu.Unlock()
		if _, err := c.Status(t.Context()); err != nil {
			t.Fatal(err)
		}
		if c.HasReadyAccount() || c.SupportsFairPlayMV() || c.SupportsClassic() || c.SupportsDRMLicense("") {
			t.Fatal("ready=false must fail closed even when capabilities are non-empty")
		}
	})
}

func TestRemoteCapabilitiesBatchRoutingAndLegacyGuard(t *testing.T) {
	t.Parallel()

	t.Run("pure remote full Hiro Manager routes all extended calls with region", func(t *testing.T) {
		t.Parallel()
		f, srv := newFakeHiroManager(t, map[string]any{
			"key":             true,
			"keyFormats":      []string{"aes128cbc"},
			"webPlayback":     true,
			"license":         true,
			"licenseDrmTypes": []string{"wv", "pr"},
			"mvFairPlayKey":   true,
			"classic":         true,
		})
		c, err := Open(t.TempDir(), OpenOptions{
			KeyCacheDir: t.TempDir(),
			Wrapper:     config.WrapperConfig{Enabled: true, Address: srv.URL},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()

		jpCtx := amcore.WithRegion(t.Context(), "jp")
		vid, err := c.WebPlaybackMusicVideo(jpCtx, "15000001")
		if err != nil || vid.HLSPlaylistURL != "https://mvod.itunes.apple.com/mv-jp.m3u8" {
			t.Fatalf("WebPlaybackMusicVideo = (%+v, %v)", vid, err)
		}
		licPR, err := c.AcquireDRMLicense(jpCtx, "15000001", ampapi.KeySystemPlayReady, "skd://pr", []byte("pr-ch"))
		if err != nil || string(licPR) != "lic-pr" {
			t.Fatalf("AcquireDRMLicense(PR) = (%q, %v)", licPR, err)
		}
		licWV, err := c.AcquireDRMLicense(jpCtx, "15000001", ampapi.KeySystemWidevine, "skd://wv", []byte("wv-ch"))
		if err != nil || string(licWV) != "lic-wv" {
			t.Fatalf("AcquireDRMLicense(WV) = (%q, %v)", licWV, err)
		}
		km, err := c.AcquireFairPlayMusicVideoKey(jpCtx, "15000001", "skd://mv", amcore.FairPlayMusicVideoKeyOptions{KeyServerURL: "https://lic.example"})
		if err != nil || km == nil || km.Key == nil || !bytes.Equal(km.Key.KeyBytes(), bytes.Repeat([]byte{0x33}, 16)) {
			t.Fatalf("AcquireFairPlayMusicVideoKey = (%+v, %v)", km, err)
		}
		disp, err := c.ClassicDispatch(jpCtx, "15000001")
		if err != nil || disp == nil || len(disp.Assets) != 2 {
			t.Fatalf("ClassicDispatch = (%+v, %v)", disp, err)
		}
		if _, sf := c.ProbeAccount(t.Context()); sf != "jp" {
			t.Fatalf("ProbeAccount storefront = %q, want jp", sf)
		}
		if f.hitWebPlayback.Load() != 1 || f.hitLicensePR.Load() != 1 || f.hitLicenseWV.Load() != 1 || f.hitMVKey.Load() != 1 || f.hitClassic.Load() != 1 {
			t.Fatalf("unexpected hit counts: wp=%d pr=%d wv=%d mv=%d classic=%d",
				f.hitWebPlayback.Load(), f.hitLicensePR.Load(), f.hitLicenseWV.Load(), f.hitMVKey.Load(), f.hitClassic.Load())
		}
	})

	t.Run("license=false and wv-only fail closed with zero unauthorized HTTP calls", func(t *testing.T) {
		t.Parallel()
		f, srv := newFakeHiroManager(t, map[string]any{
			"key":           true,
			"keyFormats":    []string{"aes128cbc"},
			"webPlayback":   true,
			"license":       false,
			"mvFairPlayKey": true,
			"classic":       true,
		})
		c, err := Open(t.TempDir(), OpenOptions{
			KeyCacheDir: t.TempDir(),
			Wrapper:     config.WrapperConfig{Enabled: true, Address: srv.URL},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()

		ctx := amcore.WithRegion(t.Context(), "jp")
		if _, err := c.Status(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := c.AcquireDRMLicense(ctx, "1", ampapi.KeySystemWidevine, "skd://wv", []byte("ch")); err == nil {
			t.Fatal("AcquireDRMLicense succeeded when license=false")
		}
		if f.hitLicense.Load() != 0 {
			t.Fatalf("expected 0 /license hits when license=false, got %d", f.hitLicense.Load())
		}
		if _, sf := c.ProbeAccount(ctx); sf != "" {
			t.Fatalf("ProbeAccount storefront = %q with license=false, want empty", sf)
		}

		// Switch to wv-only without mvFairPlayKey or classic.
		f.mu.Lock()
		f.caps = map[string]any{
			"key": true, "webPlayback": true, "license": true, "licenseDrmTypes": []string{"wv"},
			"mvFairPlayKey": false, "classic": false,
		}
		f.mu.Unlock()
		if _, err := c.Status(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := c.AcquireDRMLicense(ctx, "1", ampapi.KeySystemWidevine, "skd://wv", []byte("ch")); err != nil {
			t.Fatalf("WV license failed on wv-only remote: %v", err)
		}
		if _, err := c.AcquireDRMLicense(ctx, "1", ampapi.KeySystemPlayReady, "skd://pr", []byte("ch")); err == nil {
			t.Fatal("PR license succeeded on wv-only remote")
		}
		if _, err := c.AcquireFairPlayMusicVideoKey(ctx, "1", "skd://mv", amcore.FairPlayMusicVideoKeyOptions{}); err == nil {
			t.Fatal("MVFairPlayKey succeeded when mvFairPlayKey=false")
		}
		if disp, _ := c.ClassicDispatch(ctx, "1"); disp != nil {
			t.Fatalf("ClassicDispatch returned assets when classic=false: %+v", disp)
		}
		if f.hitLicensePR.Load() != 0 || f.hitMVKey.Load() != 0 || f.hitClassic.Load() != 0 {
			t.Fatalf("unauthorized requests sent: pr=%d mv=%d classic=%d",
				f.hitLicensePR.Load(), f.hitMVKey.Load(), f.hitClassic.Load())
		}
	})

	t.Run("legacy wrapper-lite unlocks baseline webPlayback+license while blocking Hiro-only endpoints and /status 404 fails closed", func(t *testing.T) {
		t.Parallel()
		t.Run("legacy_wrapper_lite", func(t *testing.T) {
			t.Parallel()
			f, srv := newFakeHiroManager(t, nil)
			f.omitCaps = true
			c, err := Open(t.TempDir(), OpenOptions{
				KeyCacheDir: t.TempDir(),
				Wrapper:     config.WrapperConfig{Enabled: true, Address: srv.URL},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()

			ctx := amcore.WithRegion(t.Context(), "jp")
			if u, err := c.M3U8(ctx, "100"); err != nil || u == "" {
				t.Fatalf("legacy M3U8 failed: (%q, %v)", u, err)
			}
			if k, err := c.Key(ctx, "100", "skd://audio"); err != nil || k == nil {
				t.Fatalf("legacy Key failed: (%v, %v)", k, err)
			}
			if l, err := c.Lyrics(ctx, "100", LyricsRequestOptions{Syllable: true}); err != nil || l == "" {
				t.Fatalf("legacy Lyrics failed: (%q, %v)", l, err)
			}
			// Baseline /webplayback + /license (wv/pr) work on legacy wrapper-lite.
			if vid, err := c.WebPlaybackMusicVideo(ctx, "100"); err != nil || vid.HLSPlaylistURL == "" {
				t.Fatalf("legacy WebPlaybackMusicVideo failed: (%+v, %v)", vid, err)
			}
			if licWV, err := c.AcquireDRMLicense(ctx, "100", ampapi.KeySystemWidevine, "skd://wv", []byte("ch")); err != nil || string(licWV) != "lic-wv" {
				t.Fatalf("legacy AcquireDRMLicense(WV) = (%q, %v)", licWV, err)
			}
			if licPR, err := c.AcquireDRMLicense(ctx, "100", ampapi.KeySystemPlayReady, "skd://pr", []byte("ch")); err != nil || string(licPR) != "lic-pr" {
				t.Fatalf("legacy AcquireDRMLicense(PR) = (%q, %v)", licPR, err)
			}
			if _, sf := c.ProbeAccount(t.Context()); sf != "jp" {
				t.Fatalf("legacy ProbeAccount storefront = %q, want jp", sf)
			}
			// Hiro-only endpoints (/key?kind=mv and /classic) stay locked with zero calls.
			if _, err := c.AcquireFairPlayMusicVideoKey(ctx, "100", "skd://mv", amcore.FairPlayMusicVideoKeyOptions{}); err == nil {
				t.Fatal("legacy AcquireFairPlayMusicVideoKey should fail closed")
			}
			if disp, _ := c.ClassicDispatch(ctx, "100"); disp != nil {
				t.Fatalf("legacy ClassicDispatch returned assets: %+v", disp)
			}
			if f.hitMVKey.Load() != 0 || f.hitClassic.Load() != 0 {
				t.Fatalf("legacy wrapper received Hiro-only requests: mv=%d classic=%d",
					f.hitMVKey.Load(), f.hitClassic.Load())
			}
		})

		t.Run("status_404", func(t *testing.T) {
			t.Parallel()
			f, srv := newFakeHiroManager(t, nil)
			f.omitCaps = true
			f.statusCode = http.StatusNotFound
			c, err := Open(t.TempDir(), OpenOptions{
				KeyCacheDir: t.TempDir(),
				Wrapper:     config.WrapperConfig{Enabled: true, Address: srv.URL},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()

			ctx := t.Context()
			if u, err := c.M3U8(ctx, "100"); err != nil || u == "" {
				t.Fatalf("status_404 M3U8 failed: (%q, %v)", u, err)
			}
			if k, err := c.Key(ctx, "100", "skd://audio"); err != nil || k == nil {
				t.Fatalf("status_404 Key failed: (%v, %v)", k, err)
			}
			if l, err := c.Lyrics(ctx, "100", LyricsRequestOptions{Syllable: true}); err != nil || l == "" {
				t.Fatalf("status_404 Lyrics failed: (%q, %v)", l, err)
			}
			if _, err := c.WebPlaybackMusicVideo(ctx, "100"); err == nil {
				t.Fatal("status_404 WebPlaybackMusicVideo should fail closed")
			}
			if _, err := c.AcquireDRMLicense(ctx, "100", ampapi.KeySystemWidevine, "skd://wv", []byte("ch")); err == nil {
				t.Fatal("status_404 AcquireDRMLicense should fail closed")
			}
			if _, err := c.AcquireFairPlayMusicVideoKey(ctx, "100", "skd://mv", amcore.FairPlayMusicVideoKeyOptions{}); err == nil {
				t.Fatal("status_404 AcquireFairPlayMusicVideoKey should fail closed")
			}
			if disp, _ := c.ClassicDispatch(ctx, "100"); disp != nil {
				t.Fatalf("status_404 ClassicDispatch returned assets: %+v", disp)
			}
			if f.hitWebPlayback.Load() != 0 || f.hitLicense.Load() != 0 || f.hitMVKey.Load() != 0 || f.hitClassic.Load() != 0 {
				t.Fatalf("status_404 wrapper received unauthorized extended requests: wp=%d lic=%d mv=%d classic=%d",
					f.hitWebPlayback.Load(), f.hitLicense.Load(), f.hitMVKey.Load(), f.hitClassic.Load())
			}
		})

		t.Run("deprecated_relay_404_405_lazily_demotes_and_notifies_listeners", func(t *testing.T) {
			t.Parallel()
			var wpHits, licHits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/status":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"code": 0, "msg": "SUCCESS",
						"data": map[string]any{
							"ready":   true,
							"regions": []string{"jp"},
							"capabilities": map[string]any{
								"key":        true,
								"keyFormats": []string{"aes128cbc"},
							},
						},
					})
				case "/webplayback":
					wpHits.Add(1)
					w.WriteHeader(http.StatusNotFound)
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 404, "msg": "Endpoint not found"})
				case "/license":
					licHits.Add(1)
					w.WriteHeader(http.StatusMethodNotAllowed)
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 405, "msg": "Method not allowed"})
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

			ctx := amcore.WithRegion(t.Context(), "jp")
			if _, err := c.Status(ctx); err != nil {
				t.Fatal(err)
			}
			beforeChanges := changes.Load()
			// First call hits 404/405 and demotes inferred capability; second call fails closed without hitting server.
			if _, err := c.AcquireDRMLicense(ctx, "100", ampapi.KeySystemWidevine, "skd://wv", []byte("ch")); err == nil {
				t.Fatal("expected 405 error on deprecated relay /license")
			}
			if _, err := c.WebPlaybackMusicVideo(ctx, "100"); err == nil {
				t.Fatal("expected 404 error on deprecated relay /webplayback")
			}
			if _, err := c.WebPlaybackMusicVideo(ctx, "101"); err == nil {
				t.Fatal("second WebPlaybackMusicVideo should fail closed after demotion")
			}
			if _, err := c.AcquireDRMLicense(ctx, "101", ampapi.KeySystemWidevine, "skd://wv", []byte("ch")); err == nil {
				t.Fatal("second AcquireDRMLicense should fail closed after demotion")
			}
			if wpHits.Load() != 1 || licHits.Load() != 1 {
				t.Fatalf("demoted relay hit more than once: wp=%d lic=%d", wpHits.Load(), licHits.Load())
			}
			if c.HasReadyAccount() || c.SupportsDRMLicense("") {
				t.Fatal("deprecated relay remained unlocked after lazy demotion")
			}
			if changes.Load() <= beforeChanges {
				t.Fatal("lazy demotion did not notify playback change listeners")
			}
		})
	})
}

func TestRemoteCapabilitiesForegroundBindingAndHybridPrecedence(t *testing.T) {
	t.Parallel()

	f, srv := newFakeHiroManager(t, map[string]any{
		"key":             true,
		"keyFormats":      []string{"aes128cbc"},
		"webPlayback":     true,
		"license":         true,
		"licenseDrmTypes": []string{"wv", "pr"},
		"mvFairPlayKey":   true,
		"classic":         true,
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

	if _, err := c.Status(t.Context()); err != nil {
		t.Fatal(err)
	}

	// 1. Remote PlaybackBinding supports MV + Classic + InvalidateM3U8 clearing Classic + FairPlayEngine ClassicDispatch.
	b, sel, err := c.BindPlayback(t.Context(), "", "jp")
	if err != nil || b == nil || !sel.Remote || !b.IsRemote() {
		t.Fatalf("BindPlayback remote = (%v, %+v, %v)", b, sel, err)
	}
	if !b.SupportsMV() || !b.CanClassic(t.Context()) || !b.SupportsFairPlayMV() || !b.SupportsDRMLicense(ampapi.KeySystemWidevine) {
		t.Fatal("remote PlaybackBinding capability checks should be true for full Hiro Manager")
	}
	disp1, err := b.ClassicDispatch(amcore.WithRegion(t.Context(), "jp"), "777")
	if err != nil || disp1 == nil || len(disp1.Assets) == 0 || !strings.Contains(disp1.Assets[0].URL, "/v1/") {
		t.Fatalf("first binding ClassicDispatch = (%+v, %v)", disp1, err)
	}
	f.classicVersion.Store(2)
	b.InvalidateM3U8(t.Context(), "777")
	disp2, err := b.ClassicDispatch(amcore.WithRegion(t.Context(), "jp"), "777")
	if err != nil || disp2 == nil || len(disp2.Assets) == 0 || !strings.Contains(disp2.Assets[0].URL, "/v2/") {
		t.Fatalf("InvalidateM3U8 did not evict remote Classic cache: (%+v, %v)", disp2, err)
	}

	type classicEngine interface {
		ClassicDispatch(context.Context, string) (*amcore.ClassicDispatch, error)
	}
	ce, ok := b.FairPlayEngine().(classicEngine)
	if !ok {
		t.Fatal("remote FairPlayEngine does not implement ClassicDispatch")
	}
	if engDisp, err := ce.ClassicDispatch(t.Context(), "777"); err != nil || engDisp == nil || len(engDisp.Assets) == 0 {
		t.Fatalf("FairPlayEngine.ClassicDispatch = (%+v, %v)", engDisp, err)
	}

	// 2. Hybrid precedence: local US + remote JP.
	var localClassicHits atomic.Int32
	c.localAccountsFn = func() []amcore.AccountInfo {
		return []amcore.AccountInfo{{ID: "acct-us", Region: "us", Ready: true}}
	}
	c.nativeClassicDispatchFn = func(_ context.Context, adamID string) (*amcore.ClassicDispatch, error) {
		localClassicHits.Add(1)
		return amcore.NewClassicDispatch(amcore.ClassicDispatchConfig{
			Title: "Local Classic",
			Assets: []classic.ClassicAsset{{
				Flavor: "HQ", FileExtension: "m4p", Kind: "song", URL: "https://cdn.example/local.m4p",
				TrackKeys: map[string]classic.TrackKey{"audio": {Key: bytes.Repeat([]byte{1}, 16), IV: bytes.Repeat([]byte{2}, 16)}},
			}},
		}), nil
	}

	// Remote JP supports MV -> SelectVideoPlayback("", "jp") picks remote JP; explicit local stays local.
	if vsel := c.SelectVideoPlayback("", "jp"); !vsel.Remote {
		t.Fatalf("SelectVideoPlayback(jp) = %+v, want remote JP when remote supports MV", vsel)
	}
	if vsel := c.SelectVideoPlayback("acct-us", "jp"); vsel.Remote || vsel.AccountID != "acct-us" {
		t.Fatalf("explicit local account redirected to remote: %+v", vsel)
	}

	// Downgrade remote JP to explicit no-MV/no-Classic (audio-only relay):
	// SelectVideoPlayback prefers ready local US, and batch ClassicDispatch falls back to local.
	f.mu.Lock()
	f.omitCaps = false
	f.caps = map[string]any{
		"key":           true,
		"webPlayback":   false,
		"license":       false,
		"mvFairPlayKey": false,
		"classic":       false,
	}
	f.mu.Unlock()
	if _, err := c.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	if vsel := c.SelectVideoPlayback("", "jp"); vsel.Remote || vsel.AccountID != "acct-us" {
		t.Fatalf("SelectVideoPlayback(jp) on audio-only remote = %+v, want local acct-us", vsel)
	}
	beforeRemoteClassic := f.hitClassic.Load()
	localDisp, err := c.ClassicDispatch(amcore.WithRegion(t.Context(), "jp"), "888")
	if err != nil || localDisp == nil || localDisp.Title != "Local Classic" || localClassicHits.Load() != 1 {
		t.Fatalf("hybrid batch ClassicDispatch did not fall back to local: (%+v, %v, localHits=%d)", localDisp, err, localClassicHits.Load())
	}
	if f.hitClassic.Load() != beforeRemoteClassic {
		t.Fatal("hybrid ClassicDispatch called audio-only remote /classic instead of falling back locally")
	}
}

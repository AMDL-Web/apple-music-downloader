package drm

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/hls"
	"github.com/SyngUp/amcore-hiro-go/widevine"
)

func TestProbeMixedCPC(t *testing.T) {
	t.Parallel()
	hd := hls.VideoVariant{URI: "hd", Width: 1912, Height: 804, HDCP: "TYPE-0", AllowedCPC: hls.PlayReadyKeyFormat + ":SL2000," + hls.WidevineKeyFormat + ":WIDEVINE_HARDWARE"}
	if _, ok := pickProbeVariant([]hls.VideoVariant{hd}, KindPlayReady, false); !ok {
		t.Error("missing PlayReady HD probe")
	}
	if _, ok := pickProbeVariant([]hls.VideoVariant{hd}, KindWidevine, false); !ok {
		t.Error("Widevine L3 probe skipped HDCP=TYPE-0 1080p variant")
	}
	hdType1 := hd
	hdType1.HDCP = "TYPE-1"
	if _, ok := pickProbeVariant([]hls.VideoVariant{hdType1}, KindWidevine, false); ok {
		t.Error("Widevine L3 probe selected an HDCP=TYPE-1 variant")
	}
	uhd := hls.VideoVariant{URI: "uhd", Width: 3840, Height: 2160, HDCP: "TYPE-1", AllowedCPC: hls.PlayReadyKeyFormat + ":SL3000," + hls.WidevineKeyFormat + ":WIDEVINE_HARDWARE"}
	if _, ok := pickProbeVariant([]hls.VideoVariant{uhd}, KindWidevine, false); ok {
		t.Error("Widevine L3 probe selected a 4K hardware variant")
	}
}

func TestProbeReusesSameStorefrontCachedVideoAcrossKinds(t *testing.T) {
	t.Parallel()
	ts := probeMasterServer(t, probeMaster4K)
	live := &probeFakeLive{
		ready: true,
		chart: []string{"chart-mv"},
		hc:    ts.Client(),
		web: func(_ context.Context, id string) (ampapi.WebPlaybackVideo, error) {
			return ampapi.WebPlaybackVideo{HLSPlaylistURL: ts.URL + "/master.m3u8"}, nil
		},
		license: func(context.Context, string, string, string, []byte) ([]byte, error) {
			return nil, ampapi.LicenseError{Status: 400, ErrorCode: "-42191"}
		},
	}
	st, l3 := newProbeTestStore(t, live, widevine.SecurityLevelL3)
	// Seed storefront cache as if a PlayReady SL3000 4K probe already succeeded.
	st.rememberProbe(probeKey{storefront: "jp", kind: KindPlayReady, quality: Quality2160p}, "cached-4k-mv")

	got, err := st.Verify(amcore.WithRegion(t.Context(), "jp"), l3.ID)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if got.Status != StatusRejected || len(live.chartCalls) != 0 {
		t.Fatalf("expected direct reuse without chart call; status=%s charts=%v webIDs=%v", got.Status, live.chartCalls, live.webIDs)
	}
	if len(live.webIDs) != 1 || live.webIDs[0] != "cached-4k-mv" {
		t.Fatalf("webIDs = %v, want [cached-4k-mv]", live.webIDs)
	}
}

func TestRefusalRefreshCoalescesAndRetiresRejectedDevice(t *testing.T) {
	t.Parallel()
	live := rejectingProbe(t, probeMaster1080)
	s, c := newProbeTestStore(t, live, widevine.SecurityLevelL3)
	defer s.Close()
	first := s.LoadEnabledDevices()
	if len(first) != 1 || s.LoadEnabledDevices()[0].Widevine != first[0].Widevine {
		t.Fatal("parsed device was not reused")
	}
	s.RecheckAfterRefusal(c, context.DeadlineExceeded)
	for _, code := range []int{429, 503} {
		err := ampapi.LicenseError{Status: code}
		if classifyLicenseError(err, 0).status != StatusError {
			t.Fatalf("transient %d treated as rejection", code)
		}
		s.RecheckAfterRefusal(c, err)
	}
	s.workers.Wait()
	if len(live.webIDs) != 0 {
		t.Fatal("transient error triggered revalidation")
	}
	for range 12 {
		s.RecheckAfterRefusal(c, ampapi.LicenseError{Status: 400, ErrorCode: "-42191"})
	}
	s.workers.Wait()
	if err := s.RecordDownload(c, "jp", "1", 1080); err != nil {
		t.Fatal(err)
	}
	if live.licCalls != 1 || s.Snapshot().Capabilities.HasEnabled || len(s.LoadEnabledDevices()) != 0 || len(s.loaded) != 0 {
		t.Fatalf("revalidation calls=%d, enabled=%v", live.licCalls, s.Snapshot().Capabilities.HasEnabled)
	}
}

func TestRefusalRefreshShutdown(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	live := &probeFakeLive{ready: true, web: func(ctx context.Context, _ string) (ampapi.WebPlaybackVideo, error) {
		close(started)
		<-ctx.Done()
		return ampapi.WebPlaybackVideo{}, ctx.Err()
	}}
	s, c := newProbeTestStore(t, live, widevine.SecurityLevelL3)
	s.RecheckAfterRefusal(c, ampapi.LicenseError{Status: 400, ErrorCode: "-42191"})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("verification not started")
	}
	s.Close()
	if s.Snapshot().Credentials[0] != c {
		t.Fatal("shutdown committed a canceled probe")
	}
}

type probeFakeLive struct {
	ready      bool
	masterURL  string
	hc         *http.Client
	web        func(ctx context.Context, adamID string) (ampapi.WebPlaybackVideo, error)
	license    func(ctx context.Context, adamID, keySystem, keyURI string, challenge []byte) ([]byte, error)
	licCalls   int
	chart      []string
	chartCalls []string
	webIDs     []string
}

func (f *probeFakeLive) ProbeAccount(ctx context.Context) (context.Context, string) {
	sf := amcore.RegionFromContext(ctx)
	if sf == "" {
		sf = "jp"
	}
	return amcore.WithAccount(ctx, "account-"+sf), sf
}

func (f *probeFakeLive) ChartMusicVideoIDs(_ context.Context, sf string, _ bool) ([]string, error) {
	f.chartCalls = append(f.chartCalls, sf)
	if f.chart == nil {
		return []string{"1", "2"}, nil
	}
	return f.chart, nil
}

func (f *probeFakeLive) HasReadyAccount() bool { return f.ready }

func (f *probeFakeLive) WebPlaybackMusicVideo(ctx context.Context, adamID string) (ampapi.WebPlaybackVideo, error) {
	f.webIDs = append(f.webIDs, adamID)
	if f.web != nil {
		return f.web(ctx, adamID)
	}
	return ampapi.WebPlaybackVideo{HLSPlaylistURL: f.masterURL}, nil
}

func TestProbeUsesSelectedChartAndPinsAccount(t *testing.T) {
	t.Parallel()
	hd := probeMasterServer(t, probeMaster1080)
	uhd := probeMasterServer(t, probeMaster4K)
	check := func(ctx context.Context) {
		if got := amcore.AccountFromContext(ctx); got != "account-cn" {
			t.Errorf("wrong account %q", got)
		}
	}
	live := &probeFakeLive{
		ready: true, chart: []string{"5", "4", "1", "1", "2", "3"}, hc: hd.Client(),
		web: func(ctx context.Context, id string) (ampapi.WebPlaybackVideo, error) {
			check(ctx)
			if id == "5" {
				return ampapi.WebPlaybackVideo{}, fmt.Errorf("webPlayback: %w", ampapi.PlaybackError{FailureType: "3082"})
			}
			if id == "4" {
				return ampapi.WebPlaybackVideo{}, ampapi.NonRetryableError("no playlist")
			}
			url := hd.URL
			if id == "2" {
				url = uhd.URL
			}
			return ampapi.WebPlaybackVideo{HLSPlaylistURL: url + "/master.m3u8"}, nil
		},
		license: func(ctx context.Context, _ string, _ string, _ string, _ []byte) ([]byte, error) {
			check(ctx)
			return nil, ampapi.LicenseError{Status: 400, ErrorCode: "-42191"}
		},
	}
	st, c := newProbeTestStore(t, live, widevine.SecurityLevelL1)
	got, err := st.Verify(amcore.WithRegion(t.Context(), "cn"), c.ID)
	if err != nil || got.Status != StatusRejected || got.VerifyErrorCode != "-42191" ||
		strings.Join(live.chartCalls, ",") != "cn" || strings.Join(live.webIDs, ",") != "5,4,1,2" {
		t.Fatalf("charts %v, videos %v, status %v, err %v", live.chartCalls, live.webIDs, got.Status, err)
	}
}

func (f *probeFakeLive) AcquireDRMLicense(ctx context.Context, adamID, keySystem, keyURI string, challenge []byte) ([]byte, error) {
	f.licCalls++
	if f.license != nil {
		return f.license(ctx, adamID, keySystem, keyURI, challenge)
	}
	return nil, errors.New("unexpected license call")
}

func (f *probeFakeLive) HTTPClient() *http.Client { return f.hc }

func rejectingProbe(t *testing.T, master string) *probeFakeLive {
	t.Helper()
	ts := probeMasterServer(t, master)
	return &probeFakeLive{
		ready: true, masterURL: ts.URL + "/master.m3u8", hc: ts.Client(),
		license: func(context.Context, string, string, string, []byte) ([]byte, error) {
			return nil, ampapi.LicenseError{Status: 400, ErrorCode: "-42191"}
		},
	}
}

func probeWidevinePSSH() string {
	payload := pbFieldBytes(2, bytes.Repeat([]byte{0x11}, 16))
	box := make([]byte, 32+len(payload))
	binary.BigEndian.PutUint32(box, uint32(len(box)))
	copy(box[4:8], "pssh")
	copy(box[12:28], []byte{0xed, 0xef, 0x8b, 0xa9, 0x79, 0xd6, 0x4a, 0xce, 0xa3, 0xc8, 0x27, 0xdc, 0xd5, 0x1d, 0x21, 0xed})
	binary.BigEndian.PutUint32(box[28:], uint32(len(payload)))
	copy(box[32:], payload)
	return base64.StdEncoding.EncodeToString(box)
}

func probeMasterServer(t *testing.T, master string) *httptest.Server {
	t.Helper()
	psshB64 := probeWidevinePSSH()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/master.m3u8" {
			_, _ = w.Write([]byte(master))
			return
		}
		_, _ = w.Write([]byte("#EXTM3U\n" +
			"#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"data:text/plain;base64," + psshB64 + "\",KEYFORMAT=\"urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed\"\n" +
			"#EXT-X-MAP:URI=\"init.mp4\"\n" +
			"#EXTINF:4.0,\nseg0.m4s\n#EXT-X-ENDLIST\n"))
	}))
	t.Cleanup(ts.Close)
	return ts
}

const probeMaster4K = "#EXTM3U\n" +
	"#EXT-X-STREAM-INF:BANDWIDTH=12000000,RESOLUTION=3840x2160,CODECS=\"hvc1.2.4.L150.B0\",ALLOWED-CPC=\"urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed:WIDEVINE_HARDWARE\"\n" +
	"/v4k.m3u8\n" +
	"#EXT-X-STREAM-INF:BANDWIDTH=4000000,RESOLUTION=1920x1080,CODECS=\"avc1.640028\"\n" +
	"/v1080.m3u8\n"

const probeMaster1080 = "#EXTM3U\n" +
	"#EXT-X-STREAM-INF:BANDWIDTH=4000000,RESOLUTION=1920x1080,CODECS=\"avc1.640028\"\n" +
	"/v1080.m3u8\n"

func newProbeTestStore(t *testing.T, live ProbeProvider, level uint8) (*Store, Credential) {
	t.Helper()
	st := NewMemoryStore(live)
	raw := buildTestWVD(t, level, 22584, "Probe", "TestDev")
	cred, err := st.Import(context.Background(), "probe.wvd", raw, false)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	return st, cred
}

// Apple's region-unavailable refusal for every catalog probe asset says
// nothing about the credential; verification must keep the offline check
// result instead of reporting "verification failed".
func TestProbeRegionUnavailableKeepsLocalVerification(t *testing.T) {
	t.Parallel()
	live := &probeFakeLive{
		ready: true,
		web: func(_ context.Context, adamID string) (ampapi.WebPlaybackVideo, error) {
			if adamID == "1" {
				return ampapi.WebPlaybackVideo{}, fmt.Errorf("amcore: %w: probe blocked", amcore.ErrRegionalUnavailable)
			}
			return ampapi.WebPlaybackVideo{}, ampapi.PlaybackError{
				Endpoint:        "webPlayback",
				FailureType:     "3077",
				CustomerMessage: "item not available in this region",
			}
		},
	}
	st, cred := newProbeTestStore(t, live, widevine.SecurityLevelL1)
	got, err := st.Verify(context.Background(), cred.ID)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !got.VerifyIncomplete || got.Status != StatusLocalOK {
		t.Fatalf("status = %s, want local_ok (err=%q)", got.Status, got.VerifyError)
	}
	if got.MaxQuality != Quality2160p {
		t.Fatalf("max quality = %q, want %q", got.MaxQuality, Quality2160p)
	}
	if got.VerifyError != "" || got.VerifyErrorCode != "" {
		t.Fatalf("unexpected verify error fields: %+v", got)
	}
	if got.VerifyDetail != localOKDetail(KindWidevine) {
		t.Fatalf("detail = %q, want %q", got.VerifyDetail, localOKDetail(KindWidevine))
	}
	if live.licCalls != 0 {
		t.Fatalf("license calls = %d, want 0", live.licCalls)
	}
}

func TestProbeCacheIsScopedAndRediscoversStaleTitle(t *testing.T) {
	t.Parallel()
	live := &probeFakeLive{
		ready: true, chart: []string{"22", "11"},
		web: func(context.Context, string) (ampapi.WebPlaybackVideo, error) {
			return ampapi.WebPlaybackVideo{}, ampapi.PlaybackError{FailureType: "3082"}
		},
	}
	st, c := newProbeTestStore(t, live, widevine.SecurityLevelL1)
	if err := st.RecordDownload(c, "JP", "11", 2160); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordDownload(c, "jp", "33", 1080); err != nil {
		t.Fatal(err)
	}
	for _, sf := range []string{"cn", "jp", "jp"} {
		got, err := st.Verify(amcore.WithRegion(t.Context(), sf), c.ID)
		if err != nil || !got.VerifyIncomplete || got.Status != StatusVerified || got.MaxQuality != Quality2160p {
			t.Fatalf("lost earlier 4K evidence: %+v, %v", got, err)
		}
	}
	if got := strings.Join(live.webIDs, ","); got != "22,11,11,22,22,11" {
		t.Fatalf("duplicate or incorrect probes: %s", got)
	}
	if got := strings.Join(live.chartCalls, ","); got != "cn,jp,jp" {
		t.Fatalf("wrong charts: %s", got)
	}
}

func TestProbeWarmCacheSkipsChart(t *testing.T) {
	t.Parallel()
	live := rejectingProbe(t, probeMaster4K)
	st, c := newProbeTestStore(t, live, widevine.SecurityLevelL1)
	if err := st.RecordDownload(c, "jp", "42", 2160); err != nil {
		t.Fatal(err)
	}
	got, err := st.Verify(t.Context(), c.ID)
	if err != nil || got.Status != StatusRejected || len(live.chartCalls) != 0 || strings.Join(live.webIDs, ",") != "42" {
		t.Fatalf("status %v, web %v, charts %v, err %v", got.Status, live.webIDs, live.chartCalls, err)
	}
	live.web = func(context.Context, string) (ampapi.WebPlaybackVideo, error) {
		return ampapi.WebPlaybackVideo{}, amcore.ErrRegionalUnavailable
	}
	live.chart = []string{}
	got, err = st.Verify(t.Context(), c.ID)
	if err != nil || !got.VerifyIncomplete || got.Status != StatusRejected || got.EffectiveUsable() {
		t.Fatalf("inconclusive check undid rejection: %+v, %v", got, err)
	}
}

// A region-unavailable license refusal on a playable probe asset is equally
// account/catalog related, not a credential rejection.
func TestProbeRegionUnavailableLicenseKeepsLocalVerification(t *testing.T) {
	t.Parallel()
	ts := probeMasterServer(t, probeMaster4K)
	live := &probeFakeLive{
		ready:     true,
		masterURL: ts.URL + "/master.m3u8",
		hc:        ts.Client(),
		license: func(context.Context, string, string, string, []byte) ([]byte, error) {
			return nil, fmt.Errorf("amcore: %w", amcore.ErrRegionalUnavailable)
		},
	}
	st, cred := newProbeTestStore(t, live, widevine.SecurityLevelL1)
	got, err := st.Verify(context.Background(), cred.ID)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !got.VerifyIncomplete || got.Status != StatusLocalOK || got.MaxQuality != Quality2160p {
		t.Fatalf("outcome = %+v, want local_ok at %s", got, Quality2160p)
	}
	if live.licCalls == 0 {
		t.Fatal("expected the license probe to run on the playable asset")
	}
}

// A catalog asset that carries no 4K rendition must not downgrade a 4K
// credential to 1080p; verification just keeps looking for a 4K probe asset.
func TestProbe4KMissingAssetDoesNotDowngrade(t *testing.T) {
	t.Parallel()
	ts := probeMasterServer(t, probeMaster1080)
	live := &probeFakeLive{
		ready:     true,
		masterURL: ts.URL + "/master.m3u8",
		hc:        ts.Client(),
	}
	st, cred := newProbeTestStore(t, live, widevine.SecurityLevelL1)
	got, err := st.Verify(context.Background(), cred.ID)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !got.VerifyIncomplete || got.Status != StatusLocalOK || got.MaxQuality != Quality2160p {
		t.Fatalf("outcome = %+v, want local_ok at %s", got, Quality2160p)
	}
	if live.licCalls != 0 {
		t.Fatalf("license calls = %d, want 0 when no 4K probe variant exists", live.licCalls)
	}
}

// Real transient/probe failures still surface as verification errors.
func TestProbeNonRegionalErrorStillFails(t *testing.T) {
	t.Parallel()
	live := &probeFakeLive{
		ready: true,
		web: func(context.Context, string) (ampapi.WebPlaybackVideo, error) {
			return ampapi.WebPlaybackVideo{}, errors.New("upstream temporarily unavailable")
		},
	}
	st, cred := newProbeTestStore(t, live, widevine.SecurityLevelL1)
	got, err := st.Verify(context.Background(), cred.ID)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if got.Status != StatusError {
		t.Fatalf("status = %s, want error", got.Status)
	}
	if !strings.Contains(got.VerifyError, "upstream temporarily unavailable") {
		t.Fatalf("verify error = %q", got.VerifyError)
	}
}

func TestProbeRejectsSSRFPlaylistURLsAndRedirects(t *testing.T) {
	t.Parallel()

	var internalHits atomic.Int32
	internalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		internalHits.Add(1)
		_, _ = w.Write([]byte(probeMaster1080))
	}))
	defer internalSrv.Close()

	t.Run("default client rejects loopback private and non-http URLs before dialing", func(t *testing.T) {
		t.Parallel()
		for _, rawURL := range []string{
			internalSrv.URL + "/secret.m3u8",
			"file:///etc/passwd",
			"http://169.254.169.254/latest/meta-data/",
			"http://[::1]:18080/api/v1/config",
			"http://10.0.0.1/admin",
			"http://localhost:18080/api/v1/config",
			"http://user:pass@aod.itunes.apple.com/master.m3u8",
		} {
			live := &probeFakeLive{
				ready:     true,
				masterURL: rawURL,
				hc:        nil, // exercises default client fallback
			}
			st, cred := newProbeTestStore(t, live, widevine.SecurityLevelL3)
			got, err := st.Verify(t.Context(), cred.ID)
			if err != nil {
				t.Fatalf("Verify(%q): %v", rawURL, err)
			}
			if got.Status != StatusError {
				t.Fatalf("Verify(%q) status = %s, want StatusError (detail=%q)", rawURL, got.Status, got.VerifyDetail)
			}
		}
		if internalHits.Load() != 0 {
			t.Fatalf("internal loopback target was dialed %d time(s), want 0", internalHits.Load())
		}
	})

	t.Run("proxy transport production client rejects loopback URL before dialing", func(t *testing.T) {
		t.Parallel()
		prodClient := cdnhttp.NewProxyHTTPClient(nil, cdnhttp.ProxyOptions{MaxParallel: 2})
		live := &probeFakeLive{
			ready:     true,
			masterURL: internalSrv.URL + "/proxy-secret.m3u8",
			hc:        prodClient,
		}
		st, cred := newProbeTestStore(t, live, widevine.SecurityLevelL3)
		got, err := st.Verify(t.Context(), cred.ID)
		if err != nil {
			t.Fatalf("Verify: %v", err)
		}
		if got.Status != StatusError {
			t.Fatalf("status = %s, want StatusError", got.Status)
		}
		if internalHits.Load() != 0 {
			t.Fatalf("internal loopback target was dialed %d time(s), want 0", internalHits.Load())
		}
	})

	t.Run("302 redirect to loopback or non-http target is rejected before dialing", func(t *testing.T) {
		t.Parallel()
		for _, target := range []string{
			internalSrv.URL + "/redirect-secret.m3u8",
			"http://169.254.169.254/latest/meta-data/",
			"file:///etc/passwd",
		} {
			redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target, http.StatusFound)
			}))
			t.Cleanup(redirectSrv.Close)

			live := &probeFakeLive{
				ready:     true,
				masterURL: redirectSrv.URL + "/master.m3u8",
				hc:        redirectSrv.Client(),
			}
			st, cred := newProbeTestStore(t, live, widevine.SecurityLevelL3)
			got, err := st.Verify(t.Context(), cred.ID)
			if err != nil {
				t.Fatalf("Verify(redirect->%q): %v", target, err)
			}
			if got.Status != StatusError {
				t.Fatalf("Verify(redirect->%q) status = %s, want StatusError", target, got.Status)
			}
		}
		if internalHits.Load() != 0 {
			t.Fatalf("internal loopback target was dialed %d time(s) via redirect, want 0", internalHits.Load())
		}
	})

	t.Run("poisoned variant URI inside master playlist is rejected before dialing", func(t *testing.T) {
		t.Parallel()
		badMaster := "#EXTM3U\n" +
			"#EXT-X-STREAM-INF:BANDWIDTH=4000000,RESOLUTION=1920x1080,CODECS=\"avc1.640028\"\n" +
			"file:///etc/passwd\n"
		masterSrv := probeMasterServer(t, badMaster)
		live := &probeFakeLive{
			ready:     true,
			masterURL: masterSrv.URL + "/master.m3u8",
			hc:        masterSrv.Client(),
		}
		st, cred := newProbeTestStore(t, live, widevine.SecurityLevelL3)
		got, err := st.Verify(t.Context(), cred.ID)
		if err != nil {
			t.Fatalf("Verify: %v", err)
		}
		if got.Status != StatusError || !strings.Contains(got.VerifyError, "unsafe playlist URL") {
			t.Fatalf("got status=%s err=%q, want StatusError with unsafe playlist URL", got.Status, got.VerifyError)
		}
	})

	t.Run("redirect policy allows valid Apple CDN redirects and blocks unsafe pivots", func(t *testing.T) {
		t.Parallel()
		check := checkPlaylistRedirect(true, true)
		makeReq := func(raw string) *http.Request {
			req, err := http.NewRequest(http.MethodGet, raw, nil)
			if err != nil {
				t.Fatalf("NewRequest(%q): %v", raw, err)
			}
			return req
		}

		// Valid Apple CDN redirects succeed and strip sensitive headers cross-origin.
		upgrade := makeReq("https://aod.itunes.apple.com/master.m3u8")
		upgrade.Header.Set("Authorization", "Bearer secret")
		upgrade.Header.Set("Referer", "http://aod.itunes.apple.com/master.m3u8?tok=1")
		if err := check(upgrade, []*http.Request{makeReq("http://aod.itunes.apple.com/master.m3u8")}); err != nil {
			t.Fatalf("HTTP->HTTPS same-host upgrade rejected: %v", err)
		}
		if upgrade.Header.Get("Authorization") != "" || upgrade.Header.Get("Referer") != "" {
			t.Fatalf("sensitive headers survived cross-scheme redirect: %+v", upgrade.Header)
		}

		appleCross := makeReq("https://aod-ssl.itunes.apple.com/master.m3u8")
		appleCross.Header.Set("Cookie", "secret=1")
		if err := check(appleCross, []*http.Request{makeReq("https://aod.itunes.apple.com/master.m3u8")}); err != nil {
			t.Fatalf("Apple CDN cross-host redirect rejected: %v", err)
		}
		if appleCross.Header.Get("Cookie") != "" {
			t.Fatalf("Cookie survived cross-host redirect: %+v", appleCross.Header)
		}

		// Downgrade, cross-host non-Apple, loopback, private IP, non-HTTP, and hop-limit redirects fail.
		for _, tc := range []struct {
			name string
			prev string
			next string
			hops int
		}{
			{"downgrade", "https://aod.itunes.apple.com/a", "http://aod.itunes.apple.com/a", 1},
			{"cross_host_non_apple", "https://aod.itunes.apple.com/a", "https://evil.example/b", 1},
			{"loopback", "https://aod.itunes.apple.com/a", "http://127.0.0.1:18080/api/v1/config", 1},
			{"imds", "https://aod.itunes.apple.com/a", "http://169.254.169.254/latest/meta-data/", 1},
			{"file_scheme", "https://aod.itunes.apple.com/a", "file:///etc/passwd", 1},
			{"too_many_hops", "https://aod.itunes.apple.com/a", "https://aod.itunes.apple.com/b", maxPlaylistRedirects},
		} {
			via := make([]*http.Request, tc.hops)
			for i := range via {
				via[i] = makeReq(tc.prev)
			}
			err := check(makeReq(tc.next), via)
			if !errors.Is(err, ErrUnsafePlaylistURL) {
				t.Errorf("%s: err = %v, want ErrUnsafePlaylistURL", tc.name, err)
			}
		}
	})
}

func TestNewGuardedProxyHTTPClientEnforcesDNSPinnedDialAndCatalogProxy(t *testing.T) {
	t.Parallel()

	t.Run("dial-time DNS pinning rejects private IPs and DNS failures without dialing", func(t *testing.T) {
		t.Parallel()
		var dialCalls atomic.Int32
		lookupErr := errors.New("simulated dns outage")
		var mode atomic.Int32 // 0=private, 1=mixed, 2=dns-error

		hc := newGuardedProxyHTTPClientWith(
			2,
			func() string { return "" },
			nil,
			2*time.Second,
			25*time.Millisecond,
			func(_ context.Context, _ string) ([]netip.Addr, error) {
				switch mode.Load() {
				case 0:
					return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
				case 1:
					return []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("10.0.0.1")}, nil
				default:
					return nil, lookupErr
				}
			},
			func(_ context.Context, _, _ string) (net.Conn, error) {
				dialCalls.Add(1)
				return nil, errors.New("unexpected dial")
			},
		)

		for _, tc := range []struct {
			name    string
			m       int32
			wantErr error
		}{
			{"loopback_dns", 0, ErrUnsafePlaylistURL},
			{"mixed_private_dns", 1, ErrUnsafePlaylistURL},
			{"dns_failure_fails_closed", 2, lookupErr},
		} {
			mode.Store(tc.m)
			_, err := fetchPlaylistText(t.Context(), hc, "https://aod.itunes.apple.com/master.m3u8")
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("%s: err = %v, want %v", tc.name, err, tc.wantErr)
			}
		}
		if dialCalls.Load() != 0 {
			t.Fatalf("dialCalls = %d, want 0", dialCalls.Load())
		}
	})

	t.Run("precheckDirectPlaylistDNS fails closed on DNS or proxy lookup error", func(t *testing.T) {
		t.Parallel()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://aod.itunes.apple.com/master.m3u8", nil)
		if err != nil {
			t.Fatal(err)
		}
		dnsErr := errors.New("resolver unreachable")
		if err := precheckDirectPlaylistDNSWith(t.Context(), req, nil, func(context.Context, string) ([]netip.Addr, error) {
			return nil, dnsErr
		}); !errors.Is(err, dnsErr) {
			t.Fatalf("precheckDirectPlaylistDNSWith DNS error = %v, want %v", err, dnsErr)
		}
		if err := precheckDirectPlaylistDNSWith(t.Context(), req, nil, func(context.Context, string) ([]netip.Addr, error) {
			return nil, nil
		}); err == nil {
			t.Fatal("precheckDirectPlaylistDNSWith empty DNS result = nil, want error")
		}
	})

	t.Run("catalog.proxy routes valid public targets without local DNS and still blocks unsafe URLs", func(t *testing.T) {
		t.Parallel()
		var proxyHits atomic.Int32
		proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proxyHits.Add(1)
			_, _ = w.Write([]byte("#EXTM3U\n# proxied " + r.Host + "\n"))
		}))
		defer proxySrv.Close()

		var activeProxy atomic.Value
		activeProxy.Store(proxySrv.URL)
		var directLookups atomic.Int32
		baseDialer := &net.Dialer{Timeout: 2 * time.Second}

		hc := newGuardedProxyHTTPClientWith(
			2,
			func() string { return activeProxy.Load().(string) },
			nil,
			2*time.Second,
			25*time.Millisecond,
			func(_ context.Context, _ string) ([]netip.Addr, error) {
				directLookups.Add(1)
				return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
			},
			baseDialer.DialContext,
		)

		body, err := fetchPlaylistText(t.Context(), hc, "http://aod.itunes.apple.com/master.m3u8")
		if err != nil {
			t.Fatalf("proxied fetchPlaylistText: %v", err)
		}
		if !strings.Contains(body, "# proxied aod.itunes.apple.com") {
			t.Fatalf("unexpected proxied body: %q", body)
		}
		if proxyHits.Load() != 1 || directLookups.Load() != 0 {
			t.Fatalf("proxyHits=%d directLookups=%d, want 1 and 0", proxyHits.Load(), directLookups.Load())
		}

		// Even with catalog.proxy active, unsafe target URLs are blocked before hitting the proxy.
		if _, err := fetchPlaylistText(t.Context(), hc, "http://127.0.0.1:18080/api/v1/config"); !errors.Is(err, ErrUnsafePlaylistURL) {
			t.Fatalf("loopback target with proxy err = %v, want ErrUnsafePlaylistURL", err)
		}
		if proxyHits.Load() != 1 {
			t.Fatalf("proxy received unsafe loopback target: proxyHits = %d", proxyHits.Load())
		}

		// Clearing catalog.proxy immediately switches to direct DNS-pinned dialing and rejects private DNS.
		activeProxy.Store("")
		if _, err := fetchPlaylistText(t.Context(), hc, "http://aod.itunes.apple.com/master.m3u8"); !errors.Is(err, ErrUnsafePlaylistURL) {
			t.Fatalf("direct after clearing proxy err = %v, want ErrUnsafePlaylistURL", err)
		}
		if directLookups.Load() != 1 {
			t.Fatalf("directLookups = %d, want 1", directLookups.Load())
		}
	})
}

func TestGuardedPlaylistDialerHappyEyeballsIPv4Fallback(t *testing.T) {
	t.Parallel()

	t.Run("blackholed IPv6 falls back to IPv4 after fallback delay and cancels IPv6", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const fallbackDelay = 25 * time.Millisecond
			v6Canceled := make(chan struct{}, 1)
			var (
				mu     sync.Mutex
				dialed []string
			)
			dial := newGuardedPlaylistDialContext(
				5*time.Second,
				fallbackDelay,
				func(_ context.Context, _ string) ([]netip.Addr, error) {
					return []netip.Addr{
						netip.MustParseAddr("2001:4860:4860::8888"),
						netip.MustParseAddr("93.184.216.34"),
					}, nil
				},
				func(ctx context.Context, _, addr string) (net.Conn, error) {
					mu.Lock()
					dialed = append(dialed, addr)
					mu.Unlock()
					if strings.HasPrefix(addr, "[2001:4860:4860::8888]") {
						<-ctx.Done()
						v6Canceled <- struct{}{}
						return nil, ctx.Err()
					}
					c1, c2 := net.Pipe()
					_ = c2.Close()
					return c1, nil
				},
			)

			start := time.Now()
			conn, err := dial(t.Context(), "tcp", "aod.itunes.apple.com:443")
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("dial failed: %v", err)
			}
			_ = conn.Close()
			if elapsed != fallbackDelay {
				t.Fatalf("Happy Eyeballs fallback took %v, want %v", elapsed, fallbackDelay)
			}
			synctest.Wait()
			select {
			case <-v6Canceled:
			default:
				t.Fatal("blackholed IPv6 attempt was not canceled after IPv4 won")
			}
			mu.Lock()
			gotDialed := append([]string(nil), dialed...)
			mu.Unlock()
			if len(gotDialed) != 2 || gotDialed[0] != "[2001:4860:4860::8888]:443" || gotDialed[1] != "93.184.216.34:443" {
				t.Fatalf("dialed = %v, want v6 then v4", gotDialed)
			}
		})
	})

	t.Run("fast IPv6 failure triggers immediate IPv4 fallback", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			dial := newGuardedPlaylistDialContext(
				5*time.Second,
				2*time.Second, // large delay to prove we did not wait for it
				func(_ context.Context, _ string) ([]netip.Addr, error) {
					return []netip.Addr{
						netip.MustParseAddr("2001:4860:4860::8888"),
						netip.MustParseAddr("93.184.216.34"),
					}, nil
				},
				func(_ context.Context, _, addr string) (net.Conn, error) {
					if strings.HasPrefix(addr, "[2001:") {
						return nil, errors.New("network unreachable")
					}
					c1, c2 := net.Pipe()
					_ = c2.Close()
					return c1, nil
				},
			)
			start := time.Now()
			conn, err := dial(t.Context(), "tcp", "aod.itunes.apple.com:443")
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("dial failed: %v", err)
			}
			_ = conn.Close()
			if elapsed != 0 {
				t.Fatalf("immediate fallback after fast v6 failure took %v, want 0", elapsed)
			}
		})
	})

	t.Run("unified dial deadline bounds multiple blackholed addresses", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const dialTimeout = 120 * time.Millisecond
			dial := newGuardedPlaylistDialContext(
				dialTimeout,
				20*time.Millisecond,
				func(_ context.Context, _ string) ([]netip.Addr, error) {
					return []netip.Addr{
						netip.MustParseAddr("2001:4860:4860::8888"),
						netip.MustParseAddr("2001:4860:4860::8844"),
						netip.MustParseAddr("93.184.216.34"),
						netip.MustParseAddr("93.184.216.35"),
					}, nil
				},
				func(ctx context.Context, _, _ string) (net.Conn, error) {
					<-ctx.Done()
					return nil, ctx.Err()
				},
			)
			start := time.Now()
			_, err := dial(t.Context(), "tcp", "aod.itunes.apple.com:443")
			elapsed := time.Since(start)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("err = %v, want context.DeadlineExceeded", err)
			}
			if elapsed != dialTimeout {
				t.Fatalf("unified deadline elapsed = %v, want %v", elapsed, dialTimeout)
			}
		})
	})
}

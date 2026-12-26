package drm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"amdl/internal/config"
	"amdl/internal/wrapper"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/widevine"
)

type remoteVerifyProbeAdapter struct {
	*wrapper.Client
	chart []string
}

func (a *remoteVerifyProbeAdapter) ChartMusicVideoIDs(context.Context, string, bool) ([]string, error) {
	return a.chart, nil
}

func TestRemoteDecryptionBackendDRMVerificationMatrix(t *testing.T) {
	t.Parallel()

	masterSrv := probeMasterServer(t, probeMaster1080)

	var (
		mu             sync.Mutex
		caps           map[string]any
		hitWebPlayback atomic.Int32
		hitLicenseWV   atomic.Int32
		hitLicensePR   atomic.Int32
	)
	caps = map[string]any{
		"key":             true,
		"keyFormats":      []string{"aes128cbc"},
		"webPlayback":     true,
		"license":         true,
		"licenseDrmTypes": []string{"wv", "pr"},
		"mvFairPlayKey":   true,
		"classic":         true,
	}

	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		c := caps
		mu.Unlock()
		switch r.URL.Path {
		case "/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"ready":        true,
					"regions":      []string{"jp"},
					"capabilities": c,
				},
			})
		case "/webplayback":
			hitWebPlayback.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"adamId": r.URL.Query().Get("adamId"),
					"m3u8":   masterSrv.URL + "/master.m3u8",
				},
			})
		case "/license":
			var body struct {
				DRMType string `json:"drm-type"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			switch body.DRMType {
			case "wv":
				hitLicenseWV.Add(1)
			case "pr":
				hitLicensePR.Add(1)
			}
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 502,
				"msg":  "acquireWebPlaybackLicense rejected (status=400 errorCode=-42191: device rejected)",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer remoteSrv.Close()

	wc, err := wrapper.Open(t.TempDir(), wrapper.OpenOptions{
		KeyCacheDir: t.TempDir(),
		HTTPClient:  masterSrv.Client(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: remoteSrv.URL},
	})
	if err != nil {
		t.Fatalf("wrapper.Open: %v", err)
	}
	defer wc.Close()

	if _, err := wc.Status(t.Context()); err != nil {
		t.Fatalf("Status: %v", err)
	}

	live := &remoteVerifyProbeAdapter{Client: wc, chart: []string{"15000001"}}
	st, err := NewStore(t.TempDir(), live)
	if err != nil {
		t.Fatalf("drm.NewStore: %v", err)
	}
	defer st.Close()

	rawWVD := buildTestWVD(t, widevine.SecurityLevelL3, 22584, "Remote", "WidevineL3")
	cred, err := st.Import(t.Context(), "remote.wvd", rawWVD, false)
	if err != nil {
		t.Fatalf("Import wvd: %v", err)
	}

	// 1. Remote with webPlayback + license(["wv","pr"]): live verification reaches remote
	// /webplayback and POST /license and classifies Apple LicenseError (-42191) as StatusRejected.
	got, err := st.Verify(t.Context(), cred.ID)
	if err != nil {
		t.Fatalf("Verify with full remote: %v", err)
	}
	if got.Status != StatusRejected || got.VerifyErrorCode != "-42191" || hitWebPlayback.Load() == 0 || hitLicenseWV.Load() == 0 {
		t.Fatalf("remote live verify = (%+v), wp=%d wv=%d, want StatusRejected/-42191 via remote",
			got, hitWebPlayback.Load(), hitLicenseWV.Load())
	}

	// 2. Remote with wv-only: PlayReady credential gracefully skips live probe (StatusLocalOK)
	// with zero PlayReady /license calls.
	mu.Lock()
	caps = map[string]any{
		"key": true, "webPlayback": true, "license": true, "licenseDrmTypes": []string{"wv"},
	}
	mu.Unlock()
	if _, err := wc.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	beforeWP := hitWebPlayback.Load()
	prOutcome := st.probeCredentialLive(t.Context(), live, &parsedCredential{
		meta: Credential{Kind: KindPlayReady, MaxQuality: Quality2160p},
	})
	if prOutcome.status != StatusLocalOK || prOutcome.incomplete || hitLicensePR.Load() != 0 || hitWebPlayback.Load() != beforeWP {
		t.Fatalf("wv-only remote should skip PlayReady verify cleanly: outcome=%+v prHits=%d wpDelta=%d",
			prOutcome, hitLicensePR.Load(), hitWebPlayback.Load()-beforeWP)
	}
	if !wc.SupportsDRMLicense(ampapi.KeySystemWidevine) || wc.SupportsDRMLicense(ampapi.KeySystemPlayReady) {
		t.Fatal("SupportsDRMLicense mismatch for wv-only remote")
	}

	// 3. Remote with license=false (e.g. Hiro Manager with license endpoint disabled):
	// a newly imported credential returns clean StatusLocalOK with zero HTTP calls,
	// while a previously rejected credential preserves its online StatusRejected
	// decision (never un-rejecting a revoked key without online license evidence).
	mu.Lock()
	caps = map[string]any{
		"key": true, "webPlayback": true, "license": false, "mvFairPlayKey": true, "classic": true,
	}
	mu.Unlock()
	if _, err := wc.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	beforeWP = hitWebPlayback.Load()
	beforeWV := hitLicenseWV.Load()

	freshWVD := buildTestWVD(t, widevine.SecurityLevelL3, 22585, "Remote", "FreshL3")
	freshCred, err := st.Import(t.Context(), "fresh.wvd", freshWVD, true)
	if err != nil {
		t.Fatalf("Import fresh wvd with license=false: %v", err)
	}
	if freshCred.Status != StatusLocalOK || hitWebPlayback.Load() != beforeWP || hitLicenseWV.Load() != beforeWV {
		t.Fatalf("fresh import with license=false should skip live DRM verify without HTTP calls: status=%s wpDelta=%d wvDelta=%d",
			freshCred.Status, hitWebPlayback.Load()-beforeWP, hitLicenseWV.Load()-beforeWV)
	}
	freshVerify, err := st.Verify(t.Context(), freshCred.ID)
	if err != nil {
		t.Fatalf("Verify fresh wvd with license=false: %v", err)
	}
	if freshVerify.Status != StatusLocalOK || hitWebPlayback.Load() != beforeWP || hitLicenseWV.Load() != beforeWV {
		t.Fatalf("fresh verify with license=false should stay StatusLocalOK without HTTP calls: status=%s wpDelta=%d wvDelta=%d",
			freshVerify.Status, hitWebPlayback.Load()-beforeWP, hitLicenseWV.Load()-beforeWV)
	}
	recheckRejected, err := st.Verify(t.Context(), cred.ID)
	if err != nil {
		t.Fatalf("Verify already-rejected wvd with license=false: %v", err)
	}
	if recheckRejected.Status != StatusRejected || hitWebPlayback.Load() != beforeWP || hitLicenseWV.Load() != beforeWV {
		t.Fatalf("already-rejected credential must preserve StatusRejected without HTTP calls: status=%s wpDelta=%d wvDelta=%d",
			recheckRejected.Status, hitWebPlayback.Load()-beforeWP, hitLicenseWV.Load()-beforeWV)
	}
}

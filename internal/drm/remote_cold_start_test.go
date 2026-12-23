package drm

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"amdl/internal/config"
	"amdl/internal/wrapper"

	"github.com/SyngUp/amcore-hiro-go/widevine"
)

func TestRemoteColdStartDRMImportAndVerifyLazilyProbeStatus(t *testing.T) {
	t.Parallel()

	masterSrv := probeMasterServer(t, probeMaster1080)
	var (
		hitStatus      atomic.Int32
		hitWebPlayback atomic.Int32
		hitLicense     atomic.Int32
	)
	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status":
			hitStatus.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"ready":   true,
					"regions": []string{"jp"},
					"capabilities": map[string]any{
						"key":             true,
						"webPlayback":     true,
						"license":         true,
						"licenseDrmTypes": []string{"wv"},
					},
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
			hitLicense.Add(1)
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

	// Do NOT pre-call wc.Status(): cold-start Import(..., autoVerify=true) and Verify()
	// must lazily warm remote /status and run live verification.
	wc, err := wrapper.Open(t.TempDir(), wrapper.OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: remoteSrv.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer wc.Close()

	live := &remoteVerifyProbeAdapter{Client: wc, chart: []string{"15000001"}}
	st, err := NewStore(t.TempDir(), live)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	wvd := buildTestWVD(t, widevine.SecurityLevelL3, 22584, "ColdStart", "L3")
	cred, err := st.Import(t.Context(), "cold.wvd", wvd, true)
	if err != nil {
		t.Fatalf("cold-start Import(autoVerify=true): %v", err)
	}
	if cred.Status != StatusRejected || hitStatus.Load() == 0 || hitWebPlayback.Load() == 0 || hitLicense.Load() == 0 {
		t.Fatalf("cold-start autoVerify skipped remote probe: status=%s hits(status=%d wp=%d lic=%d)",
			cred.Status, hitStatus.Load(), hitWebPlayback.Load(), hitLicense.Load())
	}

	// Also verify fresh cold-start manual Verify() after ConfigureRemote reset.
	if err := wc.ConfigureRemote(config.WrapperConfig{Enabled: true, Address: remoteSrv.URL}); err != nil {
		t.Fatal(err)
	}
	beforeStatus := hitStatus.Load()
	beforeLic := hitLicense.Load()
	if _, err := st.Verify(t.Context(), cred.ID); err != nil {
		t.Fatalf("cold-start Verify after ConfigureRemote: %v", err)
	}
	if hitStatus.Load() == beforeStatus || hitLicense.Load() == beforeLic {
		t.Fatalf("Verify after ConfigureRemote did not re-probe remote: statusDelta=%d licDelta=%d",
			hitStatus.Load()-beforeStatus, hitLicense.Load()-beforeLic)
	}
}

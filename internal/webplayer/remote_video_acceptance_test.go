package webplayer

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"amdl/internal/config"
	"amdl/internal/wrapper"
)

func TestRemoteDecryptionBackendVideoResolutionAndRegionForwarding(t *testing.T) {
	t.Parallel()

	vidKey := bytes.Repeat([]byte{0x41}, 16)
	vidIV := bytes.Repeat([]byte{0x42}, 16)
	audKey := bytes.Repeat([]byte{0x43}, 16)
	audIV := bytes.Repeat([]byte{0x44}, 16)

	var (
		mu             sync.Mutex
		caps           map[string]any
		omitCaps       bool
		classicRegions []string
		classicEmpty   bool
	)
	caps = map[string]any{
		"key":     true,
		"classic": true,
	}

	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		c := caps
		omit := omitCaps
		empty := classicEmpty
		mu.Unlock()
		switch r.URL.Path {
		case "/status":
			data := map[string]any{"ready": true, "regions": []string{"jp", "us"}}
			if !omit && c != nil {
				data["capabilities"] = c
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "SUCCESS", "data": data})
		case "/classic":
			reg := r.URL.Query().Get("region")
			mu.Lock()
			classicRegions = append(classicRegions, reg)
			mu.Unlock()
			if empty {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 404, "msg": "No Classic assets"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"adamId": r.URL.Query().Get("adamId"),
					"title":  "Remote Classic MV",
					"assets": []map[string]any{{
						"flavor":        "1080p",
						"isVideo":       true,
						"fileExtension": "m4v",
						"kind":          "music-video",
						"fileSize":      4200000,
						"url":           "https://cdn.example/" + reg + "/mv.m4v",
						"metadata":      map[string]any{"bitRate": 7500, "duration": 210000},
						"keys": map[string]any{
							"video": map[string]any{"trackId": 1, "key": hex.EncodeToString(vidKey), "iv": hex.EncodeToString(vidIV)},
							"audio": map[string]any{"trackId": 2, "key": hex.EncodeToString(audKey), "iv": hex.EncodeToString(audIV)},
						},
					}},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer remoteSrv.Close()

	pool, err := wrapper.Open(t.TempDir(), wrapper.OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: remoteSrv.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	if _, err := pool.Status(t.Context()); err != nil {
		t.Fatal(err)
	}

	svc := New(Config{
		Pool: pool,
		MusicVideoPreview: func(_ context.Context, storefront, videoID string) (string, error) {
			return "https://preview.example/" + storefront + "/" + videoID + ".m4v", nil
		},
	})
	defer svc.Close()

	// 1. Alternating JP and US requests against the SAME remote backend address must preserve
	// per-request storefront forwarding (never clobbered by WithAccount("remote:...")) and
	// resolve pre-derived TrackKeys without Sinfs.
	resJP, err := svc.ResolveVideo(t.Context(), VideoResolveRequest{VideoID: "15000001", Storefront: "jp", Quality: "best"})
	if err != nil || resJP.Protocol != "classic" || resJP.Quality != "1080p" || resJP.MediaURL != "https://cdn.example/jp/mv.m4v" {
		t.Fatalf("ResolveVideo(jp) = (%+v, %v)", resJP, err)
	}
	if len(resJP.Keys) != 2 || resJP.Keys[0].Track != "video" || resJP.Keys[0].Key != base64.StdEncoding.EncodeToString(vidKey) {
		t.Fatalf("unexpected remote Classic keys: %+v", resJP.Keys)
	}

	resUS, err := svc.ResolveVideo(t.Context(), VideoResolveRequest{VideoID: "15000002", Storefront: "us", Quality: "best"})
	if err != nil || resUS.Protocol != "classic" || resUS.MediaURL != "https://cdn.example/us/mv.m4v" {
		t.Fatalf("ResolveVideo(us) = (%+v, %v)", resUS, err)
	}
	mu.Lock()
	gotRegions := append([]string(nil), classicRegions...)
	mu.Unlock()
	if !slices.Equal(gotRegions, []string{"jp", "us"}) {
		t.Fatalf("remote /classic received regions %v, want [jp us]", gotRegions)
	}

	// 2. When remote supports Classic/MV but this specific video has no Classic asset,
	// preview fallback reason must be "unavailable" (NOT "account").
	mu.Lock()
	classicEmpty = true
	mu.Unlock()
	resUnavail, err := svc.ResolveVideo(t.Context(), VideoResolveRequest{VideoID: "15000003", Storefront: "jp", Quality: "best"})
	if err != nil || resUnavail.Protocol != "preview" || resUnavail.FallbackReason != "unavailable" {
		t.Fatalf("MV-capable remote missing asset fallback = (%+v, %v), want preview/unavailable", resUnavail, err)
	}

	// 3. On an audio-only remote backend (explicitly disabling MV/Classic), preview fallback reason must remain "account".
	mu.Lock()
	omitCaps = false
	caps = map[string]any{
		"key":           true,
		"webPlayback":   false,
		"license":       false,
		"mvFairPlayKey": false,
		"classic":       false,
	}
	mu.Unlock()
	if _, err := pool.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	resAudioOnly, err := svc.ResolveVideo(t.Context(), VideoResolveRequest{VideoID: "15000004", Storefront: "jp", Quality: "best"})
	if err != nil || resAudioOnly.Protocol != "preview" || resAudioOnly.FallbackReason != "account" {
		t.Fatalf("audio-only remote fallback = (%+v, %v), want preview/account", resAudioOnly, err)
	}
}

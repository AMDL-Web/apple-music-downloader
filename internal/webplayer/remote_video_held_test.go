package webplayer

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"amdl/internal/config"
	"amdl/internal/wrapper"
)

func TestHeldConcurrentAlternatingRegionVideoResolve(t *testing.T) {
	t.Parallel()

	kHex := hex.EncodeToString(bytes.Repeat([]byte{0x21}, 16))
	ivHex := hex.EncodeToString(bytes.Repeat([]byte{0x32}, 16))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"ready":        true,
					"regions":      []string{"jp", "us"},
					"capabilities": map[string]any{"key": true, "classic": true},
				},
			})
		case "/classic":
			reg := r.URL.Query().Get("region")
			id := r.URL.Query().Get("adamId")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"adamId": id,
					"title":  "Concurrent " + reg,
					"assets": []map[string]any{{
						"flavor": "1080p", "isVideo": true, "fileExtension": "m4v", "kind": "music-video",
						"url": "https://cdn.example/" + reg + "/" + id + ".m4v",
						"keys": map[string]any{
							"video": map[string]any{"trackId": 1, "key": kHex, "iv": ivHex},
							"audio": map[string]any{"trackId": 2, "key": kHex, "iv": ivHex},
						},
					}},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	pool, err := wrapper.Open(t.TempDir(), wrapper.OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: srv.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Status(t.Context()); err != nil {
		t.Fatal(err)
	}

	svc := New(Config{Pool: pool})
	defer svc.Close()

	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := range 12 {
		reg := "jp"
		id := "16000001"
		if i%2 == 1 {
			reg = "us"
			id = "16000002"
		}
		wg.Add(1)
		go func(region, videoID string) {
			defer wg.Done()
			res, err := svc.ResolveVideo(t.Context(), VideoResolveRequest{
				VideoID:    videoID,
				Storefront: region,
				Quality:    "best",
			})
			if err != nil {
				errs <- err
				return
			}
			wantURL := "https://cdn.example/" + region + "/" + videoID + ".m4v"
			if res.MediaURL != wantURL {
				t.Errorf("ResolveVideo(%s,%s) MediaURL = %q, want %q", region, videoID, res.MediaURL, wantURL)
			}
		}(reg, id)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent ResolveVideo error: %v", err)
	}
}

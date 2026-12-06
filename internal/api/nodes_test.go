package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"amdl/internal/nodes"
)

func TestNodesCRUDAndForwardDownload(t *testing.T) {
	t.Parallel()

	var forwardedURLs []string
	var receivedHop string
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/health":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/system":
			_, _ = w.Write([]byte(`{"version":"v2.3.0"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/status":
			_, _ = w.Write([]byte(`{"code":0,"msg":"SUCCESS","data":{"ready":true,"regions":["jp"]}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/downloads":
			receivedHop = r.Header.Get(WrapperHopHeader)
			var body struct {
				URLs []string `json:"urls"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			forwardedURLs = body.URLs
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"accepted":1,"rejected":0,"results":[{"url":"https://music.apple.com/us/album/x/1","status":"accepted","job_id":"job_peer1"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer peer.Close()

	st, err := nodes.Open("")
	if err != nil {
		t.Fatal(err)
	}
	gw := NewWrapperGateway(WrapperGateway{InstanceID: "amdl_hub"})
	srv := newServer(t, Deps{Nodes: NewNodesService(st), WrapperGateway: gw})
	routes := srv.Routes()

	// PUT /api/v1/nodes/nas
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/nodes/nas",
		strings.NewReader(`{"url":"`+peer.URL+`","label":"Home NAS"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT node = %d: %s", rec.Code, rec.Body.String())
	}

	// GET /api/v1/nodes
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/nodes", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET nodes = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"Home NAS"`) || !strings.Contains(rec.Body.String(), `"online":true`) {
		t.Fatalf("unexpected nodes list: %s", rec.Body.String())
	}

	// POST /api/v1/nodes/nas/downloads
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/nodes/nas/downloads",
		strings.NewReader(`{"urls":["https://music.apple.com/us/album/x/1"]}`)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST node download = %d: %s", rec.Code, rec.Body.String())
	}
	if len(forwardedURLs) != 1 || forwardedURLs[0] != "https://music.apple.com/us/album/x/1" {
		t.Fatalf("forwardedURLs = %v", forwardedURLs)
	}
	if receivedHop != "amdl_hub" {
		t.Fatalf("received hop = %q, want amdl_hub", receivedHop)
	}

	// Loop detection
	loopReq := httptest.NewRequest(http.MethodPost, "/api/v1/nodes/nas/downloads",
		strings.NewReader(`{"urls":["https://music.apple.com/us/album/x/1"]}`))
	loopReq.Header.Set(WrapperHopHeader, "amdl_hub")
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, loopReq)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("loop download = %d, want 400", rec.Code)
	}

	// DELETE /api/v1/nodes/nas
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/nodes/nas", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE node = %d, want 204", rec.Code)
	}
}

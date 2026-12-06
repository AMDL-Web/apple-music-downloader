package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"amdl/internal/config"
	"amdl/internal/fairplay"
	"amdl/internal/wrapper"
)

func TestWrapperGatewayRootEndpointsAndCompactKey(t *testing.T) {
	t.Parallel()

	var upstreamAuth string
	var upstreamHop string
	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		upstreamAuth = r.Header.Get("Authorization")
		upstreamHop = r.Header.Get(WrapperHopHeader)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/status":
			_, _ = w.Write([]byte(`{"code":0,"msg":"SUCCESS","data":{"ready":true,"regions":["us"]}}`))
		case "/token":
			_, _ = w.Write([]byte(`{"code":0,"msg":"SUCCESS","data":{"token":"secret-mut"}}`))
		case "/m3u8":
			_, _ = w.Write([]byte(`{"code":0,"msg":"SUCCESS","data":{"m3u8":"https://cdn.example/master.m3u8"}}`))
		case "/logout":
			_, _ = w.Write([]byte(`{"code":0,"msg":"SUCCESS","data":{"logged_out":true}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":404,"msg":"not found"}`))
		}
	}))
	defer upstream.Close()

	compactJSON := `{"arch":"aes128cbc","key":"AAAAAAAAAAAAAAAAAAAAAA==","iv":"BBBBBBBBBBBBBBBBBBBBBB=="}`
	tmpl, err := fairplay.ParseTemplate([]byte(compactJSON))
	if err != nil {
		t.Fatalf("ParseTemplate: %v", err)
	}

	var mutated atomic.Int32
	var keyCalls atomic.Int32
	cfg := config.Default()
	cfg.Wrapper.Address = upstream.URL
	cfg.Wrapper.Token = "up-secret"
	cfgStore := config.NewStore(cfg)

	gw := NewWrapperGateway(WrapperGateway{
		InstanceID:    "amdl_node_a",
		UpstreamBase:  func() string { return cfgStore.Get().Wrapper.Address },
		UpstreamToken: func() string { return cfgStore.Get().Wrapper.Token },
		KeyLookup: func(_ context.Context, adamID, keyURI string) (wrapper.SampleDecrypter, error) {
			keyCalls.Add(1)
			if adamID != "12345" || keyURI != "skd://test/key" {
				t.Errorf("unexpected KeyLookup(%q, %q)", adamID, keyURI)
			}
			return tmpl, nil
		},
		OnAccountMutate: func() { mutated.Add(1) },
	})
	srv := newServer(t, Deps{Config: cfgStore, WrapperGateway: gw})
	routes := srv.Routes()

	// 1. GET /status advertises keyCompact=true and forwards bearer token + hop header.
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /status = %d: %s", rec.Code, rec.Body.String())
	}
	if upstreamAuth != "Bearer up-secret" {
		t.Fatalf("upstream Authorization = %q, want Bearer up-secret", upstreamAuth)
	}
	if upstreamHop != "amdl_node_a" {
		t.Fatalf("upstream %s = %q, want amdl_node_a", WrapperHopHeader, upstreamHop)
	}
	var statusEnv struct {
		Code int `json:"code"`
		Data struct {
			Capabilities struct {
				KeyCompact bool `json:"keyCompact"`
			} `json:"capabilities"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &statusEnv); err != nil {
		t.Fatalf("decode /status: %v", err)
	}
	if !statusEnv.Data.Capabilities.KeyCompact {
		t.Fatalf("expected /status to advertise keyCompact=true: %s", rec.Body.String())
	}

	// 2. GET /key?format=aes128cbc uses shared KeyLookup fast-path without hitting upstream.
	hitsBefore := upstreamHits.Load()
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/key?adamId=12345&uri=skd://test/key&format=aes128cbc", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /key = %d: %s", rec.Code, rec.Body.String())
	}
	if keyCalls.Load() != 1 || upstreamHits.Load() != hitsBefore {
		t.Fatalf("keyCalls=%d upstreamDelta=%d, want 1 and 0", keyCalls.Load(), upstreamHits.Load()-hitsBefore)
	}
	if !strings.Contains(rec.Body.String(), `"arch":"aes128cbc"`) {
		t.Fatalf("compact /key reply missing aes128cbc: %s", rec.Body.String())
	}

	// 3. Cycle guard returns 508 Loop Detected when own InstanceID is in X-AMDL-Hop.
	req := httptest.NewRequest(http.MethodGet, "/m3u8?adamId=12345", nil)
	req.Header.Set(WrapperHopHeader, "amdl_other,amdl_node_a")
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusLoopDetected {
		t.Fatalf("loop /m3u8 = %d, want 508: %s", rec.Code, rec.Body.String())
	}

	// 4. POST /logout triggers OnAccountMutate.
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/logout", strings.NewReader(`{"username":"a@b.com"}`)))
	if rec.Code != http.StatusOK || mutated.Load() != 1 {
		t.Fatalf("POST /logout code=%d mutated=%d", rec.Code, mutated.Load())
	}

	// 5. wrapper.expose_token=false blocks GET /token with 403 while /m3u8 still works.
	cfg.Wrapper.ExposeToken = false
	cfgStore.Set(cfg)
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/token", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("GET /token with expose_token=false = %d, want 403", rec.Code)
	}
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/m3u8?adamId=12345", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /m3u8 with expose_token=false = %d, want 200", rec.Code)
	}

	// 6. wrapper.expose=false disables all root wrapper routes with 404.
	cfg.Wrapper.Expose = false
	cfgStore.Set(cfg)
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/status", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /status with expose=false = %d, want 404", rec.Code)
	}
}

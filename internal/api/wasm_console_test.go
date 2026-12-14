package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"amdl/internal/wasmconsole"
)

type stubWASMConsole struct {
	ready      bool
	status     wasmconsole.Status
	installErr error
	installed  bool
}

func (s *stubWASMConsole) Status() wasmconsole.Status { return s.status }
func (s *stubWASMConsole) Ready() bool                { return s.ready }
func (s *stubWASMConsole) StartInstall(context.Context) (wasmconsole.Status, error) {
	if s.installErr != nil {
		return s.status, s.installErr
	}
	s.installed = true
	return s.status, nil
}
func (s *stubWASMConsole) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-WASM-Path", r.URL.Path)
		w.WriteHeader(http.StatusOK)
	})
}

func TestWASMConsoleRoutesAndPreferenceRedirect(t *testing.T) {
	t.Parallel()
	wasmStub := &stubWASMConsole{
		ready: false,
		status: wasmconsole.Status{
			State:      wasmconsole.StateNotInstalled,
			Version:    "v2.6.0",
			CanInstall: true,
			Source:     "managed",
		},
	}
	consoleStub := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	routes := newServer(t, Deps{Console: consoleStub, WASMConsole: wasmStub}).Routes()

	// 1. Cookie requests wasm, but bundle is not ready -> safely falls back to relative console/.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: wasmconsole.PreferenceCookie, Value: "wasm"})
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "console/" {
		t.Fatalf("GET / (unready wasm cookie) = %d loc=%q, want 302 console/", rec.Code, rec.Header().Get("Location"))
	}

	// 2. Once ready, cookie=wasm redirects / to relative wasm/ (preserving proxy prefix);
	// cookie=console redirects to relative console/.
	wasmStub.ready = true
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: wasmconsole.PreferenceCookie, Value: "wasm"})
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "wasm/" {
		t.Fatalf("GET / (ready wasm cookie) = %d loc=%q, want 302 wasm/", rec.Code, rec.Header().Get("Location"))
	}
	proxyBase, _ := url.Parse("https://nas.example/amdl/")
	locRef, _ := url.Parse(rec.Header().Get("Location"))
	if got := proxyBase.ResolveReference(locRef).String(); got != "https://nas.example/amdl/wasm/" {
		t.Fatalf("proxied redirect resolved to %q, want https://nas.example/amdl/wasm/", got)
	}

	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: wasmconsole.PreferenceCookie, Value: "console"})
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "console/" {
		t.Fatalf("GET / (console cookie) = %d loc=%q, want 302 console/", rec.Code, rec.Header().Get("Location"))
	}

	// 3. /wasm redirects to wasm/, /wasm/ serves the handler.
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/wasm", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "wasm/" {
		t.Fatalf("GET /wasm = %d loc=%q, want 302 wasm/", rec.Code, rec.Header().Get("Location"))
	}
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/wasm/index.html", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("X-WASM-Path") != "/index.html" {
		t.Fatalf("GET /wasm/index.html = %d path=%q", rec.Code, rec.Header().Get("X-WASM-Path"))
	}

	// 4. GET /api/v1/system/wasm & POST /api/v1/system/wasm/install.
	rec = requestJSON(t, routes, http.MethodGet, "/api/v1/system/wasm", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/system/wasm = %d, want 200", rec.Code)
	}
	var st wasmconsole.Status
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if st.State != wasmconsole.StateNotInstalled || !st.CanInstall {
		t.Fatalf("unexpected status: %+v", st)
	}

	wasmStub.status.State = wasmconsole.StateDownloading
	rec = requestJSON(t, routes, http.MethodPost, "/api/v1/system/wasm/install", "")
	if rec.Code != http.StatusAccepted || !wasmStub.installed {
		t.Fatalf("POST /api/v1/system/wasm/install = %d installed=%v, want 202 true", rec.Code, wasmStub.installed)
	}

	wasmStub.installErr = errors.New("not a release build")
	rec = requestJSON(t, routes, http.MethodPost, "/api/v1/system/wasm/install", "")
	assertErrorCode(t, rec, http.StatusConflict, CodeFeatureUnavailable)
}

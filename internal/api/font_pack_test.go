package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"amdl/internal/fontpack"
)

type stubFontPackService struct {
	status    fontpack.Status
	installed bool
	err       error
}

func (f *stubFontPackService) Status() fontpack.Status { return f.status }
func (f *stubFontPackService) Ready() bool             { return f.status.State == fontpack.StateReady }

func (f *stubFontPackService) StartInstall(context.Context) (fontpack.Status, error) {
	if f.err != nil {
		return fontpack.Status{}, f.err
	}
	f.installed = true
	f.status.State = fontpack.StateDownloading
	return f.status, nil
}

func (f *stubFontPackService) Uninstall() (fontpack.Status, error) {
	if f.err != nil {
		return fontpack.Status{}, f.err
	}
	f.installed = false
	f.status.State = fontpack.StateNotInstalled
	return f.status, nil
}

func (f *stubFontPackService) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Font-Path", r.URL.Path)
		w.WriteHeader(http.StatusOK)
	})
}

func TestFontPackRoutes(t *testing.T) {
	t.Parallel()
	fontStub := &stubFontPackService{
		status: fontpack.Status{
			State:      fontpack.StateNotInstalled,
			PackID:     fontpack.PackID,
			Version:    fontpack.PackVersion,
			Format:     fontpack.FormatWOFF2,
			CanInstall: true,
		},
	}
	consoleStub := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	routes := newServer(t, Deps{
		Console:     consoleStub,
		WASMConsole: &stubWASMConsole{ready: true},
		FontPack:    fontStub,
	}).Routes()

	// 1. GET /api/v1/system/fonts
	rec := requestJSON(t, routes, http.MethodGet, "/api/v1/system/fonts", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/system/fonts = %d, want 200", rec.Code)
	}
	var st fontpack.Status
	if err := json.NewDecoder(rec.Body).Decode(&st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if st.State != fontpack.StateNotInstalled || !st.CanInstall {
		t.Fatalf("status = %+v", st)
	}

	// 2. POST /api/v1/system/fonts/install
	rec = requestJSON(t, routes, http.MethodPost, "/api/v1/system/fonts/install", "")
	if rec.Code != http.StatusAccepted || !fontStub.installed {
		t.Fatalf("POST /api/v1/system/fonts/install = %d installed=%v, want 202 true", rec.Code, fontStub.installed)
	}

	// 3. GET /wasm/fonts/ routes to FontPack.Handler rather than WASMConsole.
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/wasm/fonts/plex-fonts.css", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("X-Font-Path") != "/plex-fonts.css" {
		t.Fatalf("GET /wasm/fonts/plex-fonts.css = %d path=%q", rec.Code, rec.Header().Get("X-Font-Path"))
	}

	// 4. DELETE /api/v1/system/fonts
	rec = requestJSON(t, routes, http.MethodDelete, "/api/v1/system/fonts", "")
	if rec.Code != http.StatusOK || fontStub.installed {
		t.Fatalf("DELETE /api/v1/system/fonts = %d installed=%v, want 200 false", rec.Code, fontStub.installed)
	}

	// 5. Conflict error surfaces as 409.
	fontStub.err = errors.New("cannot remove while downloading")
	rec = requestJSON(t, routes, http.MethodDelete, "/api/v1/system/fonts", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("DELETE conflict = %d, want 409", rec.Code)
	}
}

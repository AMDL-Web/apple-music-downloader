package api

import (
	"context"
	"net/http"

	"amdl/internal/buildinfo"
	"amdl/internal/wasmconsole"
)

// WASMConsoleService manages the optional WebAssembly console hosted under /wasm/.
type WASMConsoleService interface {
	Status() wasmconsole.Status
	StartInstall(ctx context.Context) (wasmconsole.Status, error)
	Ready() bool
	Handler() http.Handler
}

func (s *Server) wasmConsoleStatus(w http.ResponseWriter, _ *http.Request) {
	if s.wasmConsole == nil {
		writeJSON(w, http.StatusOK, wasmconsole.Status{
			State:   wasmconsole.StateUnavailable,
			Version: buildinfo.Get().Version,
			Source:  "none",
		})
		return
	}
	writeJSON(w, http.StatusOK, s.wasmConsole.Status())
}

func (s *Server) installWASMConsole(w http.ResponseWriter, _ *http.Request) {
	if s.wasmConsole == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "wasm console is not enabled on this server")
		return
	}
	st, err := s.wasmConsole.StartInstall(s.streams)
	if err != nil {
		writeError(w, http.StatusConflict, CodeFeatureUnavailable, err.Error())
		return
	}
	code := http.StatusAccepted
	if st.State == wasmconsole.StateReady {
		code = http.StatusOK
	}
	writeJSON(w, code, st)
}

func (s *Server) redirectToConsole(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Vary", "Cookie")
	w.Header().Set("Cache-Control", "no-store")
	target := "console/"
	if s.wasmConsole != nil && s.wasmConsole.Ready() {
		if c, err := r.Cookie(wasmconsole.PreferenceCookie); err == nil && c.Value == "wasm" {
			target = "wasm/"
		}
	}
	// Use a relative Location so reverse proxies serving AMDL under a subpath
	// (e.g. https://nas.example/amdl/ -> /) keep the deployment prefix.
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusFound)
}

func redirectWASMRoot(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", "wasm/")
	w.WriteHeader(http.StatusFound)
}

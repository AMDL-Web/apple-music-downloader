package api

import (
	"context"
	"net/http"

	"amdl/internal/fontpack"
)

// FontPackService manages the optional same-origin WOFF2 UI font pack hosted
// under /wasm/fonts/.
type FontPackService interface {
	Status() fontpack.Status
	StartInstall(ctx context.Context) (fontpack.Status, error)
	Uninstall() (fontpack.Status, error)
	Ready() bool
	Handler() http.Handler
}

func (s *Server) fontPackStatus(w http.ResponseWriter, _ *http.Request) {
	if s.fontPack == nil {
		writeJSON(w, http.StatusOK, fontpack.Status{
			State:   fontpack.StateUnavailable,
			PackID:  fontpack.PackID,
			Version: fontpack.PackVersion,
			Format:  fontpack.FormatWOFF2,
		})
		return
	}
	writeJSON(w, http.StatusOK, s.fontPack.Status())
}

func (s *Server) installFontPack(w http.ResponseWriter, _ *http.Request) {
	if s.fontPack == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "font pack installation is not enabled on this server")
		return
	}
	st, err := s.fontPack.StartInstall(s.streams)
	if err != nil {
		writeError(w, http.StatusConflict, CodeFeatureUnavailable, err.Error())
		return
	}
	code := http.StatusAccepted
	if st.State == fontpack.StateReady {
		code = http.StatusOK
	}
	writeJSON(w, code, st)
}

func (s *Server) uninstallFontPack(w http.ResponseWriter, _ *http.Request) {
	if s.fontPack == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "font pack management is not enabled on this server")
		return
	}
	st, err := s.fontPack.Uninstall()
	if err != nil {
		writeError(w, http.StatusConflict, CodeFeatureUnavailable, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

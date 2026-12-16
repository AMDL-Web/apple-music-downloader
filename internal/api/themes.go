package api

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"amdl/internal/domain"
	"amdl/internal/themes"
)

// ThemesService persists custom themes, active synced selection, and uploaded
// background assets for desktop and WASM clients.
type ThemesService interface {
	Snapshot() themes.Snapshot
	SetActive(sel themes.Selection) (themes.Selection, error)
	Put(id string, t themes.Theme) (themes.Theme, error)
	Delete(id string) error
	SaveAsset(data []byte) (themes.AssetMeta, error)
	ReadAsset(assetID string) (data []byte, contentType string, err error)
}

func (s *Server) themesStore(w http.ResponseWriter) (ThemesService, bool) {
	if s.themes == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "theme sync is not available in this process")
		return nil, false
	}
	return s.themes, true
}

func (s *Server) listThemes(w http.ResponseWriter, _ *http.Request) {
	st, ok := s.themesStore(w)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, st.Snapshot())
}

func (s *Server) setActiveTheme(w http.ResponseWriter, r *http.Request) {
	st, ok := s.themesStore(w)
	if !ok {
		return
	}
	var sel themes.Selection
	if !decodeJSONBody(w, r, &sel, true) {
		return
	}
	saved, err := st.SetActive(sel)
	if err != nil {
		writeThemeError(w, err)
		return
	}
	s.invalidate(domain.StateThemes)
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) putTheme(w http.ResponseWriter, r *http.Request) {
	st, ok := s.themesStore(w)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "theme id is required")
		return
	}
	var t themes.Theme
	if !decodeJSONBody(w, r, &t, true) {
		return
	}
	saved, err := st.Put(id, t)
	if err != nil {
		writeThemeError(w, err)
		return
	}
	s.invalidate(domain.StateThemes)
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) deleteTheme(w http.ResponseWriter, r *http.Request) {
	st, ok := s.themesStore(w)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "theme id is required")
		return
	}
	if err := st.Delete(id); err != nil {
		writeThemeError(w, err)
		return
	}
	s.invalidate(domain.StateThemes)
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *Server) uploadThemeAsset(w http.ResponseWriter, r *http.Request) {
	st, ok := s.themesStore(w)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, themes.MaxAssetBytes+1)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, CodeRequestTooLarge, "theme asset exceeds 12 MiB limit")
			return
		}
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "read theme asset: "+err.Error())
		return
	}
	if len(raw) > themes.MaxAssetBytes {
		writeError(w, http.StatusRequestEntityTooLarge, CodeRequestTooLarge, "theme asset exceeds 12 MiB limit")
		return
	}
	meta, err := st.SaveAsset(raw)
	if err != nil {
		writeThemeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, meta)
}

func (s *Server) getThemeAsset(w http.ResponseWriter, r *http.Request) {
	st, ok := s.themesStore(w)
	if !ok {
		return
	}
	assetID := strings.TrimSpace(r.PathValue("asset_id"))
	raw, ct, err := st.ReadAsset(assetID)
	if err != nil {
		writeThemeError(w, err)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func writeThemeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, themes.ErrNotFound), errors.Is(err, themes.ErrAssetNotFound):
		writeError(w, http.StatusNotFound, CodeResourceNotFound, err.Error())
	case errors.Is(err, themes.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, CodeRequestTooLarge, err.Error())
	case errors.Is(err, themes.ErrUnsupported), errors.Is(err, themes.ErrInvalid):
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, CodeInternalError, err.Error())
	}
}

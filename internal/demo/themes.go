package demo

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"amdl/internal/domain"
	"amdl/internal/themes"
)

func (b *Backend) themeRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/themes", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, b.themes.Snapshot())
	})
	m.HandleFunc("PUT /api/v1/themes/active", func(w http.ResponseWriter, r *http.Request) {
		var sel themes.Selection
		if err := json.NewDecoder(r.Body).Decode(&sel); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		saved, err := b.themes.SetActive(sel)
		if err != nil {
			writeDemoThemeError(w, err)
			return
		}
		b.mu.Lock()
		b.invalidate(domain.StateThemes)
		b.mu.Unlock()
		writeJSON(w, http.StatusOK, saved)
	})
	m.HandleFunc("PUT /api/v1/themes/{id}", func(w http.ResponseWriter, r *http.Request) {
		var t themes.Theme
		if err := json.NewDecoder(r.Body).Decode(&t); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		saved, err := b.themes.Put(strings.TrimSpace(r.PathValue("id")), t)
		if err != nil {
			writeDemoThemeError(w, err)
			return
		}
		b.mu.Lock()
		b.invalidate(domain.StateThemes)
		b.mu.Unlock()
		writeJSON(w, http.StatusOK, saved)
	})
	m.HandleFunc("DELETE /api/v1/themes/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := b.themes.Delete(strings.TrimSpace(r.PathValue("id"))); err != nil {
			writeDemoThemeError(w, err)
			return
		}
		b.mu.Lock()
		b.invalidate(domain.StateThemes)
		b.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
	})
	m.HandleFunc("POST /api/v1/themes/assets", func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, themes.MaxAssetBytes+1))
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		meta, err := b.themes.SaveAsset(raw)
		if err != nil {
			writeDemoThemeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, meta)
	})
	m.HandleFunc("GET /api/v1/themes/assets/{asset_id}", func(w http.ResponseWriter, r *http.Request) {
		raw, ct, err := b.themes.ReadAsset(strings.TrimSpace(r.PathValue("asset_id")))
		if err != nil {
			writeDemoThemeError(w, err)
			return
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
	})
}

func writeDemoThemeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, themes.ErrNotFound), errors.Is(err, themes.ErrAssetNotFound):
		writeError(w, http.StatusNotFound, "resource_not_found", err.Error())
	case errors.Is(err, themes.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", err.Error())
	default:
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
	}
}

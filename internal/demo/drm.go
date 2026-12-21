package demo

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"amdl/internal/domain"
	"amdl/internal/drm"
)

func (b *Backend) drmRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/drm/credentials", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, b.drm.Snapshot())
	})
	m.HandleFunc("POST /api/v1/drm/credentials", func(w http.ResponseWriter, r *http.Request) {
		fileName := strings.TrimSpace(r.URL.Query().Get("filename"))
		if fileName == "" {
			fileName = strings.TrimSpace(r.Header.Get("X-Filename"))
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, drm.MaxFileBytes+1))
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		if len(raw) > drm.MaxFileBytes {
			writeDemoDRMError(w, drm.ErrTooLarge)
			return
		}
		cred, err := b.drm.Import(r.Context(), fileName, raw, false)
		if err != nil {
			writeDemoDRMError(w, err)
			return
		}
		b.mu.Lock()
		b.invalidate(domain.StateDRM)
		b.mu.Unlock()
		writeJSON(w, http.StatusCreated, cred)
	})
	m.HandleFunc("PUT /api/v1/drm/credentials/order", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			IDs []string `json:"ids"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		snap, err := b.drm.SetOrder(req.IDs)
		if err != nil {
			writeDemoDRMError(w, err)
			return
		}
		b.mu.Lock()
		b.invalidate(domain.StateDRM)
		b.mu.Unlock()
		writeJSON(w, http.StatusOK, snap)
	})
	m.HandleFunc("POST /api/v1/drm/credentials/verify", func(w http.ResponseWriter, r *http.Request) {
		snap, err := b.drm.VerifyAll(r.Context())
		if err != nil {
			writeDemoDRMError(w, err)
			return
		}
		b.mu.Lock()
		b.invalidate(domain.StateDRM)
		b.mu.Unlock()
		writeJSON(w, http.StatusOK, snap)
	})
	m.HandleFunc("POST /api/v1/drm/credentials/{id}/verify", func(w http.ResponseWriter, r *http.Request) {
		cred, err := b.drm.Verify(r.Context(), strings.TrimSpace(r.PathValue("id")))
		if err != nil {
			writeDemoDRMError(w, err)
			return
		}
		b.mu.Lock()
		b.invalidate(domain.StateDRM)
		b.mu.Unlock()
		writeJSON(w, http.StatusOK, cred)
	})
	m.HandleFunc("DELETE /api/v1/drm/credentials/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := b.drm.Delete(strings.TrimSpace(r.PathValue("id"))); err != nil {
			writeDemoDRMError(w, err)
			return
		}
		b.mu.Lock()
		b.invalidate(domain.StateDRM)
		b.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
	})
}

func writeDemoDRMError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, drm.ErrNotFound):
		writeError(w, http.StatusNotFound, "resource_not_found", err.Error())
	case errors.Is(err, drm.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", err.Error())
	case errors.Is(err, drm.ErrDuplicate), errors.Is(err, drm.ErrLimitReached):
		writeError(w, http.StatusConflict, "conflict", err.Error())
	default:
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
	}
}

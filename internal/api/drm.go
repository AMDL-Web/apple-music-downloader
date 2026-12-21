package api

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"amdl/internal/domain"
	"amdl/internal/drm"
)

// DRMService manages imported PlayReady (.prd) and Widevine (.wvd) device
// credentials for high-quality HLS music video downloads.
type DRMService interface {
	Snapshot() drm.Snapshot
	Import(ctx context.Context, fileName string, raw []byte, autoVerify bool) (drm.Credential, error)
	SetOrder(enabledIDs []string) (drm.Snapshot, error)
	Verify(ctx context.Context, id string) (drm.Credential, error)
	VerifyAll(ctx context.Context) (drm.Snapshot, error)
	Delete(id string) error
}

func (s *Server) drmStore(w http.ResponseWriter) (DRMService, bool) {
	if s.drm == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "DRM credential store is not available in this process")
		return nil, false
	}
	return s.drm, true
}

func (s *Server) listDRMCredentials(w http.ResponseWriter, _ *http.Request) {
	st, ok := s.drmStore(w)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, st.Snapshot())
}

func (s *Server) importDRMCredential(w http.ResponseWriter, r *http.Request) {
	st, ok := s.drmStore(w)
	if !ok {
		return
	}
	fileName, raw, err := readUploadedDRMCredential(w, r)
	if err != nil {
		writeDRMError(w, err)
		return
	}
	autoVerify := true
	if rawVerify := strings.TrimSpace(r.URL.Query().Get("verify")); rawVerify != "" {
		switch strings.ToLower(rawVerify) {
		case "0", "false", "no":
			autoVerify = false
		case "1", "true", "yes":
			autoVerify = true
		default:
			writeError(w, http.StatusBadRequest, CodeInvalidRequest, "verify must be true or false")
			return
		}
	}
	cred, err := st.Import(r.Context(), fileName, raw, autoVerify)
	if err != nil {
		writeDRMError(w, err)
		return
	}
	s.invalidate(domain.StateDRM)
	writeJSON(w, http.StatusCreated, cred)
}

func (s *Server) reorderDRMCredentials(w http.ResponseWriter, r *http.Request) {
	st, ok := s.drmStore(w)
	if !ok {
		return
	}
	var req struct {
		IDs []string `json:"ids"`
	}
	if !decodeJSONBody(w, r, &req, true) {
		return
	}
	snap, err := st.SetOrder(req.IDs)
	if err != nil {
		writeDRMError(w, err)
		return
	}
	s.invalidate(domain.StateDRM)
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) verifyDRMCredential(w http.ResponseWriter, r *http.Request) {
	st, ok := s.drmStore(w)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "credential id is required")
		return
	}
	cred, err := st.Verify(r.Context(), id)
	if err != nil {
		writeDRMError(w, err)
		return
	}
	s.invalidate(domain.StateDRM)
	writeJSON(w, http.StatusOK, cred)
}

func (s *Server) verifyAllDRMCredentials(w http.ResponseWriter, r *http.Request) {
	st, ok := s.drmStore(w)
	if !ok {
		return
	}
	snap, err := st.VerifyAll(r.Context())
	if err != nil {
		writeDRMError(w, err)
		return
	}
	s.invalidate(domain.StateDRM)
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) deleteDRMCredential(w http.ResponseWriter, r *http.Request) {
	st, ok := s.drmStore(w)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "credential id is required")
		return
	}
	if err := st.Delete(id); err != nil {
		writeDRMError(w, err)
		return
	}
	s.invalidate(domain.StateDRM)
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func readUploadedDRMCredential(w http.ResponseWriter, r *http.Request) (string, []byte, error) {
	fileName := strings.TrimSpace(r.URL.Query().Get("filename"))
	if fileName == "" {
		fileName = strings.TrimSpace(r.Header.Get("X-Filename"))
	}
	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	if mediaType, _, err := mime.ParseMediaType(ct); err == nil && mediaType == "multipart/form-data" {
		r.Body = http.MaxBytesReader(w, r.Body, drm.MaxFileBytes+64*1024)
		if err := r.ParseMultipartForm(drm.MaxFileBytes + 64*1024); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				return "", nil, drm.ErrTooLarge
			}
			return "", nil, errors.Join(drm.ErrInvalid, err)
		}
		f, hdr, err := r.FormFile("file")
		if err != nil {
			return "", nil, errors.Join(drm.ErrInvalid, err)
		}
		defer f.Close()
		if fileName == "" && hdr != nil {
			fileName = hdr.Filename
		}
		raw, err := io.ReadAll(io.LimitReader(f, drm.MaxFileBytes+1))
		if err != nil {
			return "", nil, errors.Join(drm.ErrInvalid, err)
		}
		if len(raw) > drm.MaxFileBytes {
			return "", nil, drm.ErrTooLarge
		}
		return fileName, raw, nil
	}

	r.Body = http.MaxBytesReader(w, r.Body, drm.MaxFileBytes+1)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return "", nil, drm.ErrTooLarge
		}
		return "", nil, errors.Join(drm.ErrInvalid, err)
	}
	if len(raw) > drm.MaxFileBytes {
		return "", nil, drm.ErrTooLarge
	}
	return fileName, raw, nil
}

func writeDRMError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, drm.ErrNotFound):
		writeError(w, http.StatusNotFound, CodeResourceNotFound, err.Error())
	case errors.Is(err, drm.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, CodeRequestTooLarge, err.Error())
	case errors.Is(err, drm.ErrDuplicate):
		writeError(w, http.StatusConflict, CodeDRMDuplicate, err.Error())
	case errors.Is(err, drm.ErrLimitReached):
		writeError(w, http.StatusConflict, CodeDRMLimitReached, err.Error())
	case errors.Is(err, drm.ErrUnsupported), errors.Is(err, drm.ErrInvalid):
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, CodeInternalError, err.Error())
	}
}

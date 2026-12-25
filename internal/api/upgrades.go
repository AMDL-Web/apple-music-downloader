package api

import (
	"context"
	"errors"
	"io"
	"net/http"

	"amdl/internal/domain"
	"amdl/internal/upgrade"
)

// UpgradeService exposes pluggable major-upgrade migration tools to the HTTP API.
type UpgradeService interface {
	List() []upgrade.ToolSnapshot
	StartScan(id string, opts upgrade.Options) (upgrade.ToolSnapshot, error)
	StartRun(id string, opts upgrade.Options) (upgrade.ToolSnapshot, error)
	Cancel(id string) (upgrade.ToolSnapshot, error)
	Dismiss(ctx context.Context, id string, dismissed bool) (upgrade.ToolSnapshot, error)
}

type upgradeListResponse struct {
	Tools []upgrade.ToolSnapshot `json:"tools"`
}

type upgradeActionRequest struct {
	Scope            string `json:"scope,omitempty"`
	Dir              string `json:"dir,omitempty"`
	PreserveModTime  *bool  `json:"preserve_mtime,omitempty"`
	CompressionLevel *int   `json:"flac_compression_level,omitempty"`
	CoverMode        string `json:"cover_mode,omitempty"`
}

func validUpgradeCoverMode(m string) bool {
	return m == "" || m == upgrade.CoverModeAllJPEG || m == upgrade.CoverModeOversized || m == upgrade.CoverModeNone
}

type upgradeDismissRequest struct {
	Dismissed *bool `json:"dismissed,omitempty"`
}

func (s *Server) listUpgrades(w http.ResponseWriter, r *http.Request) {
	if s.upgrades == nil {
		writeJSON(w, http.StatusOK, upgradeListResponse{Tools: []upgrade.ToolSnapshot{}})
		return
	}
	tools := s.upgrades.List()
	if tools == nil {
		tools = []upgrade.ToolSnapshot{}
	}
	writeJSON(w, http.StatusOK, upgradeListResponse{Tools: tools})
}

func (s *Server) scanUpgrade(w http.ResponseWriter, r *http.Request) {
	if s.upgrades == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "upgrade migration service is unavailable")
		return
	}
	var req upgradeActionRequest
	if !decodeOptionalJSONBody(w, r, &req) {
		return
	}
	if req.Scope != "" && req.Scope != upgrade.ScopeDB && req.Scope != upgrade.ScopeDir {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "scope must be \"db\" or \"dir\"")
		return
	}
	if req.CompressionLevel != nil && (*req.CompressionLevel < 0 || *req.CompressionLevel > 8) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "flac_compression_level must be between 0 and 8")
		return
	}
	if !validUpgradeCoverMode(req.CoverMode) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "cover_mode must be \"all_jpeg\", \"oversized\", or \"none\"")
		return
	}
	snap, err := s.upgrades.StartScan(r.PathValue("tool_id"), upgrade.Options{
		Scope:            req.Scope,
		Dir:              req.Dir,
		PreserveModTime:  req.PreserveModTime,
		CompressionLevel: req.CompressionLevel,
		CoverMode:        req.CoverMode,
	})
	if err != nil {
		writeUpgradeError(w, err)
		return
	}
	s.invalidate(domain.StateUpgrades)
	writeJSON(w, http.StatusAccepted, snap)
}

func (s *Server) runUpgrade(w http.ResponseWriter, r *http.Request) {
	if s.upgrades == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "upgrade migration service is unavailable")
		return
	}
	var req upgradeActionRequest
	if !decodeOptionalJSONBody(w, r, &req) {
		return
	}
	if req.Scope != "" && req.Scope != upgrade.ScopeDB && req.Scope != upgrade.ScopeDir {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "scope must be \"db\" or \"dir\"")
		return
	}
	if req.CompressionLevel != nil && (*req.CompressionLevel < 0 || *req.CompressionLevel > 8) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "flac_compression_level must be between 0 and 8")
		return
	}
	if !validUpgradeCoverMode(req.CoverMode) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "cover_mode must be \"all_jpeg\", \"oversized\", or \"none\"")
		return
	}
	snap, err := s.upgrades.StartRun(r.PathValue("tool_id"), upgrade.Options{
		Scope:            req.Scope,
		Dir:              req.Dir,
		PreserveModTime:  req.PreserveModTime,
		CompressionLevel: req.CompressionLevel,
		CoverMode:        req.CoverMode,
	})
	if err != nil {
		writeUpgradeError(w, err)
		return
	}
	s.invalidate(domain.StateUpgrades)
	writeJSON(w, http.StatusAccepted, snap)
}

func (s *Server) cancelUpgrade(w http.ResponseWriter, r *http.Request) {
	if s.upgrades == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "upgrade migration service is unavailable")
		return
	}
	snap, err := s.upgrades.Cancel(r.PathValue("tool_id"))
	if err != nil {
		writeUpgradeError(w, err)
		return
	}
	s.invalidate(domain.StateUpgrades)
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) dismissUpgrade(w http.ResponseWriter, r *http.Request) {
	if s.upgrades == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "upgrade migration service is unavailable")
		return
	}
	var req upgradeDismissRequest
	if !decodeOptionalJSONBody(w, r, &req) {
		return
	}
	dismissed := true
	if req.Dismissed != nil {
		dismissed = *req.Dismissed
	}
	snap, err := s.upgrades.Dismiss(r.Context(), r.PathValue("tool_id"), dismissed)
	if err != nil {
		writeUpgradeError(w, err)
		return
	}
	s.invalidate(domain.StateUpgrades)
	writeJSON(w, http.StatusOK, snap)
}

func decodeOptionalJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.Body == nil || r.ContentLength == 0 {
		return true
	}
	if r.ContentLength > maxJSONBodyBytes {
		writeError(w, http.StatusRequestEntityTooLarge, CodeRequestTooLarge, "JSON request body is too large")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSONBodyError(w, err)
		return false
	}
	trimmed := trimBytesSpace(raw)
	if len(trimmed) == 0 {
		return true
	}
	r.Body = io.NopCloser(bytesReader(trimmed))
	r.ContentLength = int64(len(trimmed))
	return decodeJSONBody(w, r, dst, true)
}

func trimBytesSpace(b []byte) []byte {
	start := 0
	for start < len(b) && (b[start] == ' ' || b[start] == '\t' || b[start] == '\r' || b[start] == '\n') {
		start++
	}
	end := len(b)
	for end > start && (b[end-1] == ' ' || b[end-1] == '\t' || b[end-1] == '\r' || b[end-1] == '\n') {
		end--
	}
	return b[start:end]
}

func bytesReader(b []byte) io.Reader { return &sliceReader{b: b} }

type sliceReader struct {
	b []byte
	i int
}

func (r *sliceReader) Read(p []byte) (int, error) {
	if r.i >= len(r.b) {
		return 0, io.EOF
	}
	n := copy(p, r.b[r.i:])
	r.i += n
	return n, nil
}

func writeUpgradeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, upgrade.ErrUnknownTool):
		writeError(w, http.StatusNotFound, CodeResourceNotFound, err.Error())
	case errors.Is(err, upgrade.ErrBusy):
		writeError(w, http.StatusConflict, CodeRunActive, err.Error())
	case errors.Is(err, upgrade.ErrNotRunning):
		writeError(w, http.StatusConflict, CodeJobNotCancellable, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, CodeInternalError, err.Error())
	}
}

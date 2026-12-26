package api

import (
	"net/http"
)

// getPending answers GET /library/pending/{pending_id} with the deterministic
// resolution status, resources, and resulting job_ids for pending_id.
func (s *Server) getPending(w http.ResponseWriter, r *http.Request) {
	id, ok := pendingID(w, r)
	if !ok {
		return
	}
	if s.manager == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "job manager is unavailable")
		return
	}
	status, err := s.manager.GetPendingStatus(r.Context(), id)
	if err != nil {
		writePendingError(w, id, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"amdl/internal/domain"
)

func TestGetPendingStatusRoute(t *testing.T) {
	t.Parallel()
	s := newServer(t, Deps{})
	h := s.Routes()
	ctx := context.Background()

	// Unknown and invalid pending IDs return 404 resource_not_found.
	assertErrorCode(t, requestJSON(t, h, http.MethodGet, "/api/v1/library/pending/99999", ""), http.StatusNotFound, CodeResourceNotFound)
	assertErrorCode(t, requestJSON(t, h, http.MethodGet, "/api/v1/library/pending/not-a-num", ""), http.StatusNotFound, CodeResourceNotFound)

	// Added pending song starts as resolving.
	row, err := s.manager.AddPending(ctx, domain.PendingAdd{
		Kind: domain.PendingSong, CatalogID: "1680872726", Source: domain.SourceManual,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := requestJSON(t, h, http.MethodGet, fmt.Sprintf("/api/v1/library/pending/%d", row.ID), "")
	var st domain.PendingAddStatus
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &st) != nil {
		t.Fatalf("GET pending = %d %s", rec.Code, rec.Body)
	}
	if st.PendingID != row.ID || st.Status != domain.PendingStatusResolving || st.Kind != domain.PendingSong || st.CatalogID != "1680872726" {
		t.Fatalf("resolving status = %+v", st)
	}

	// After deletion via DELETE /library/pending/{id}, GET reports status=removed (never silently 404 or empty ok).
	del := requestJSON(t, h, http.MethodDelete, fmt.Sprintf("/api/v1/library/pending/%d", row.ID), "")
	if del.Code != http.StatusNoContent {
		t.Fatalf("DELETE pending = %d %s", del.Code, del.Body)
	}
	rec = requestJSON(t, h, http.MethodGet, fmt.Sprintf("/api/v1/library/pending/%d", row.ID), "")
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &st) != nil {
		t.Fatalf("GET removed pending = %d %s", rec.Code, rec.Body)
	}
	if st.Status != domain.PendingStatusRemoved {
		t.Fatalf("removed status = %+v, want removed", st)
	}
}

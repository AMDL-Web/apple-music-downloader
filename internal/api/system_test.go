package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"amdl/internal/db"
)

func TestHealthEndpoint(t *testing.T) {
	t.Parallel()
	closed := openStore(t)
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		store      *db.Store
		wantStatus int
		wantBody   string
	}{
		{"store answers", nil, http.StatusOK, "ok"},
		{"store closed", closed, http.StatusServiceUnavailable, "degraded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Health never asks the wrapper: a slow wrapper must not fail the
			// container's health check.
			fake := &fakeWrapperService{statusErr: errors.New("should not be called")}
			server := newServer(t, Deps{Store: tc.store, Wrapper: fake})
			recorder := requestJSON(t, server.Routes(), http.MethodGet, "/api/v1/health", "")
			if recorder.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", recorder.Code, tc.wantStatus, recorder.Body.String())
			}
			var body struct {
				Status string `json:"status"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || body.Status != tc.wantBody {
				t.Fatalf("body = %s, want status %q", recorder.Body.String(), tc.wantBody)
			}
			if fake.statusCalls != 0 {
				t.Fatalf("health called wrapper.Status %d times", fake.statusCalls)
			}
		})
	}
}

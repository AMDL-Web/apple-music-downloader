package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/jobs"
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

func TestQueryQualityClassifiesInvalidURLAsBadRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		body       string
		svcErr     error
		wantStatus int
		wantCode   ErrorCode
		wantCalled bool
	}{
		{
			name:       "non-apple-music URL",
			body:       `{"url":"https://example.com/album/123"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   CodeInvalidRequest,
			wantCalled: false,
		},
		{
			name:       "non-apple-music URL containing album_track_url_mode substring still returns 400",
			body:       `{"url":"https://album_track_url_mode.example.com/album/123"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   CodeInvalidRequest,
			wantCalled: false,
		},
		{
			name:       "malformed non-URL string",
			body:       `{"url":"not-a-valid-url"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   CodeInvalidRequest,
			wantCalled: false,
		},
		{
			name:       "invalid ISRC syntax",
			body:       `{"url":"isrc:BAD"}`,
			wantStatus: http.StatusBadRequest,
			wantCode:   CodeInvalidRequest,
			wantCalled: false,
		},
		{
			name:       "valid URL rejected as invalid storefront by service",
			body:       `{"url":"https://music.apple.com/zz/song/123456"}`,
			svcErr:     &jobs.RequestError{Code: "invalid_storefront", Message: "storefront zz is not served"},
			wantStatus: http.StatusBadRequest,
			wantCode:   CodeInvalidRequest,
			wantCalled: true,
		},
		{
			name:       "valid URL not found in catalog",
			body:       `{"url":"https://music.apple.com/us/song/123456"}`,
			svcErr:     applemusic.ErrISRCNotFound("us", "USRC17607839"),
			wantStatus: http.StatusNotFound,
			wantCode:   CodeCatalogNotFound,
			wantCalled: true,
		},
		{
			name:       "valid URL upstream error",
			body:       `{"url":"https://music.apple.com/us/song/123456"}`,
			svcErr:     errors.New("upstream 503"),
			wantStatus: http.StatusBadGateway,
			wantCode:   CodeUpstreamError,
			wantCalled: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			q := &fakeQualityService{err: tc.svcErr}
			h := newServer(t, Deps{Quality: q}).Routes()
			rec := requestJSON(t, h, http.MethodPost, "/api/v1/quality", tc.body)
			assertErrorCode(t, rec, tc.wantStatus, tc.wantCode)
			if called := q.req.URL != ""; called != tc.wantCalled {
				t.Fatalf("QualityService called=%v, want %v", called, tc.wantCalled)
			}
		})
	}

	t.Run("invalid server album_track_url_mode config returns 502 via sentinel", func(t *testing.T) {
		t.Parallel()
		cfg := config.Default()
		cfg.Catalog.AlbumTrackURLMode = "bogus"
		q := &fakeQualityService{}
		h := newServer(t, Deps{Config: config.NewStore(cfg), Quality: q}).Routes()
		rec := requestJSON(t, h, http.MethodPost, "/api/v1/quality", `{"url":"https://music.apple.com/us/album/foo/123?i=456"}`)
		assertErrorCode(t, rec, http.StatusBadGateway, CodeUpstreamError)
		if q.req.URL != "" {
			t.Fatalf("QualityService should not be called on invalid config mode, got %q", q.req.URL)
		}
	})
}

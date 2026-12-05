package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"amdl/internal/config"
)

func TestDecodeJSONBodyRejectsBadFramingAndOversize(t *testing.T) {
	t.Parallel()
	padding := strings.Repeat("x", int(maxJSONBodyBytes))
	tests := []struct {
		name              string
		body              string
		unknownContentLen bool
		wantStatus        int
		wantCode          ErrorCode
	}{
		{name: "trailing second JSON value", body: `{}` + "\n{}", wantStatus: http.StatusBadRequest, wantCode: CodeInvalidJSON},
		{name: "trailing garbage", body: `{}` + " trailing", wantStatus: http.StatusBadRequest, wantCode: CodeInvalidJSON},
		{name: "oversized body (known length)", body: `{"v":"` + padding + `"}`, wantStatus: http.StatusRequestEntityTooLarge, wantCode: CodeRequestTooLarge},
		{name: "oversized body (streamed)", body: `{"v":"` + padding + `"}`, unknownContentLen: true, wantStatus: http.StatusRequestEntityTooLarge, wantCode: CodeRequestTooLarge},
		{name: "known oversize wins over early syntax error", body: "!" + padding, wantStatus: http.StatusRequestEntityTooLarge, wantCode: CodeRequestTooLarge},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/quality", strings.NewReader(tc.body))
			if tc.unknownContentLen {
				req.ContentLength = -1
			}
			rec := httptest.NewRecorder()
			var dst map[string]any
			if ok := decodeJSONBody(rec, req, &dst, true); ok {
				t.Fatal("decodeJSONBody accepted invalid body")
			}
			assertErrorCode(t, rec, tc.wantStatus, tc.wantCode)
		})
	}
}

func TestJSONEndpointsFramingAndOversizeSmoke(t *testing.T) {
	t.Parallel()
	routes := newServer(t, Deps{
		Config:  config.NewStore(config.Default()),
		Wrapper: &fakeWrapperService{},
		Quality: &fakeQualityService{},
	}).Routes()
	padding := strings.Repeat("x", int(maxJSONBodyBytes))

	rec := requestJSON(t, routes, http.MethodPut, "/api/v1/config", "{}\n{}")
	assertErrorCode(t, rec, http.StatusBadRequest, CodeInvalidJSON)

	rec = requestJSON(t, routes, http.MethodPost, "/api/v1/quality", "!"+padding)
	assertErrorCode(t, rec, http.StatusRequestEntityTooLarge, CodeRequestTooLarge)
}

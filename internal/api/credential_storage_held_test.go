package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"amdl/internal/credstore"
	"amdl/internal/wrapper"
)

func TestAPIHeldCredentialProtectionLockedStatusAndNoHTTPExport(t *testing.T) {
	t.Parallel()
	fw := &fakeWrapperService{
		statusResult: wrapper.Status{
			Ready:          true,
			LoggedIn:       false,
			Regions:        []string{},
			LoginSupported: true,
			Listed:         true,
			CredentialProtection: &credstore.Status{
				Mode:      credstore.ModeKeychainDataProtection,
				Encrypted: true,
			},
			Instances: []wrapper.Instance{{
				ID:     "acct-locked",
				Name:   "locked@example.com",
				Region: "",
				Ready:  false,
				Locked: true,
			}},
		},
	}
	deps := fillDeps(t, Deps{Wrapper: fw})
	if disc, ok := deps.Accounts.(interface{ Discover(context.Context) error }); ok {
		if err := disc.Discover(context.Background()); err != nil {
			t.Fatalf("Discover: %v", err)
		}
	}
	srv, err := New(deps)
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	handler := srv.Routes()

	// 1. GET /api/v1/wrapper/status exposes credential_protection cleanly and matches OpenAPI.
	recStatus := requestJSON(t, handler, http.MethodGet, "/api/v1/wrapper/status", "")
	if recStatus.Code != http.StatusOK {
		t.Fatalf("GET /wrapper/status = %d: %s", recStatus.Code, recStatus.Body.String())
	}
	var statusDoc map[string]any
	if err := json.Unmarshal(recStatus.Body.Bytes(), &statusDoc); err != nil {
		t.Fatal(err)
	}
	cp, ok := statusDoc["credential_protection"].(map[string]any)
	if !ok || cp["encrypted"] != true || cp["mode"] != string(credstore.ModeKeychainDataProtection) {
		t.Fatalf("credential_protection = %#v, want encrypted macos_keychain_data_protection", statusDoc["credential_protection"])
	}

	// 2. GET /api/v1/accounts exposes locked=true and needs_login=false and matches OpenAPI.
	recAccts := requestJSON(t, handler, http.MethodGet, "/api/v1/accounts", "")
	if recAccts.Code != http.StatusOK {
		t.Fatalf("GET /accounts = %d: %s", recAccts.Code, recAccts.Body.String())
	}
	var acctsDoc struct {
		Accounts []map[string]any `json:"accounts"`
	}
	if err := json.Unmarshal(recAccts.Body.Bytes(), &acctsDoc); err != nil {
		t.Fatal(err)
	}
	if len(acctsDoc.Accounts) != 1 || acctsDoc.Accounts[0]["locked"] != true || acctsDoc.Accounts[0]["needs_login"] != false {
		t.Fatalf("GET /accounts = %#v, want 1 locked account with needs_login=false", acctsDoc.Accounts)
	}

	// 3. Unauthenticated HTTP API must NOT expose any export/import credential endpoint.
	for _, probe := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/accounts/acct-locked/export"},
		{http.MethodPost, "/api/v1/accounts/acct-locked/export"},
		{http.MethodPost, "/api/v1/accounts/import"},
		{http.MethodGet, "/api/v1/wrapper/export"},
		{http.MethodPost, "/api/v1/wrapper/import"},
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(probe.method, probe.path, nil))
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("unauthenticated HTTP exposed %s %s -> %d", probe.method, probe.path, rec.Code)
		}
	}
}

package mode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

func TestValidateServerURL(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"http://127.0.0.1:18570", true},
		{"https://amdl.example.com", true},
		{"not-a-url", false},
		{"ftp://example.com", false},
		{"http://", false},
		{"http://bad host:18570", false},
		{"", false},
	} {
		if got := ValidateServerURL(tc.in); got != tc.want {
			t.Fatalf("ValidateServerURL(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestServerRejectsNonAMDLAndUnhealthyWithoutContradiction(t *testing.T) {
	t.Parallel()

	t.Run("non-AMDL 200 ok:true stops immediately", func(t *testing.T) {
		t.Parallel()
		systemCalled := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/api/v1/system" {
				systemCalled = true
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer srv.Close()
		c, err := client.New(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		checks := TestServer(context.Background(), c)
		if len(checks) != 1 || checks[0].OK {
			t.Fatalf("checks = %+v, want single failed check", checks)
		}
		if checks[0].Text != locales.ConnNotAMDLServer() {
			t.Fatalf("check text = %q, want %q", checks[0].Text, locales.ConnNotAMDLServer())
		}
		if systemCalled {
			t.Fatal("TestServer should stop at failed health check instead of calling /system")
		}
	})

	t.Run("degraded health stops without Reached server contradiction", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"degraded"}`))
		}))
		defer srv.Close()
		c, err := client.New(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		checks := TestServer(context.Background(), c)
		if len(checks) != 1 || checks[0].OK || checks[0].Text == locales.ConnReachedServer() {
			t.Fatalf("checks = %+v, want single unhealthy failure without Reached server text", checks)
		}
	})

	t.Run("empty system version rejected as non-AMDL", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/api/v1/health" {
				_, _ = w.Write([]byte(`{"status":"ok"}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer srv.Close()
		c, err := client.New(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		checks := TestServer(context.Background(), c)
		if len(checks) != 2 || !checks[0].OK || checks[1].OK || checks[1].Text != locales.ConnNotAMDLServer() {
			t.Fatalf("checks = %+v, want check[1] failed with Not an AMDL server", checks)
		}
	})

	t.Run("signed-out valid AMDL server marks account check advisory", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/health":
				_, _ = w.Write([]byte(`{"status":"ok"}`))
			case "/api/v1/system":
				_, _ = w.Write([]byte(`{"version":"2.8.0"}`))
			case "/api/v1/wrapper/status":
				_, _ = w.Write([]byte(`{"ready":true,"logged_in":false}`))
			}
		}))
		defer srv.Close()
		c, err := client.New(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		checks := TestServer(context.Background(), c)
		if len(checks) != 3 || !checks[0].OK || !checks[1].OK || checks[2].OK || !checks[2].Advisory {
			t.Fatalf("checks = %+v, want [OK, OK, !OK+Advisory]", checks)
		}
	})
}

func TestNormalizeServerURL(t *testing.T) {
	t.Parallel()
	if got := NormalizeServerURL("  HTTP://AMDL.Local:18570/// "); got != "http://amdl.local:18570" {
		t.Fatalf("NormalizeServerURL = %q, want http://amdl.local:18570", got)
	}
}

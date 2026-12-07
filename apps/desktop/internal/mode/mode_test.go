package mode

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSettingsRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := LoadSettings(dir)
	if err != nil || s != DefaultSettings() {
		t.Fatalf("first launch: %+v, %v", s, err)
	}
	if !s.AutoCheckUpdates || s.AutoDownloadUpdates || s.IncludePrereleases || s.SkippedVersion != "" {
		t.Fatalf("unexpected update defaults: %+v", s)
	}
	s.Mode, s.RemoteURL = Remote, "http://192.168.3.5:18570"
	s.AutoCheckUpdates = false
	s.AutoDownloadUpdates = true
	s.IncludePrereleases = true
	s.SkippedVersion = "2.2.0"
	if err := SaveSettings(dir, s); err != nil {
		t.Fatal(err)
	}
	got, err := LoadSettings(dir)
	if err != nil || got != s {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestSettingsUpgradeKeepsUpdateDefaults(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// An older settings.json written before update preferences existed (or
	// carrying the retired ffmpeg override) keeps update defaults and loads
	// cleanly.
	old := `{"mode":"remote","remote_url":"http://nas:18570","ffmpeg":"/usr/local/bin/ffmpeg","keep_awake":true,"notify":false,"theme":"dark"}`
	if err := os.WriteFile(filepath.Join(dir, settingsFile), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := LoadSettings(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !got.AutoCheckUpdates || got.AutoDownloadUpdates || got.IncludePrereleases || got.SkippedVersion != "" {
		t.Fatalf("upgraded settings lost update defaults: %+v", got)
	}
	if got.Notify || got.Theme != "dark" {
		t.Fatalf("upgraded settings clobbered saved fields: %+v", got)
	}
}

func TestWrapperTest(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			fmt.Fprint(w, `{"code":0,"msg":"ok","data":{"regions":["cn","us"]}}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	checks := TestWrapper(context.Background(), srv.URL)
	if len(checks) != 2 || !checks[0].OK || !checks[1].OK || !strings.Contains(checks[1].Text, "cn, us") || checks[1].Note != "wrapper-lite" {
		t.Fatalf("checks %v", checks)
	}
	// People often write a wrapper's address without a scheme.
	if bare := TestWrapper(context.Background(), strings.TrimPrefix(srv.URL, "http://")); len(bare) != 2 || !bare[0].OK {
		t.Errorf("address without a scheme: %v", bare)
	}
	if bad := TestWrapper(context.Background(), "http://127.0.0.1:1"); len(bad) != 1 || bad[0].OK {
		t.Errorf("unreachable wrapper: %v", bad)
	}
}

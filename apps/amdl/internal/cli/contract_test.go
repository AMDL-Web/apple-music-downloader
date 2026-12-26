package cli

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestCLISearchRejectsNonPositiveLimitWithoutPanic(t *testing.T) {
	for _, limit := range []string{"-1", "0"} {
		r := run(t, nil, "", "cli", "search", "--limit", limit, "download")
		if r.code != exitInput || errorCode(t, r.stderr) != "usage_error" {
			t.Errorf("cli search --limit %s = %+v, want exit 2 usage_error", limit, r)
		}
	}
}

func TestDownloadCodecFallbackRejectsInvalidBool(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()

	r := run(t, srv, "", "download", "https://music.apple.com/us/album/x/1", "--codec-fallback=bogus")
	if r.code != exitInput || errorCode(t, r.stderr) != "usage_error" {
		t.Fatalf("download --codec-fallback=bogus = %+v, want exit 2 usage_error", r)
	}
	if hits.Load() != 0 {
		t.Fatalf("invalid --codec-fallback sent %d requests, want 0", hits.Load())
	}
}

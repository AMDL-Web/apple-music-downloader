package updater

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCompareVersions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		a, b string
		want int
	}{
		{"v2.1.2", "2.1.2", 0},
		{"2.1.2", "2.1.10", -1},
		{"2.2.0", "2.1.9", 1},
		{"2.2.0-rc.2", "2.2.0-rc.10", -1},
		{"2.2.0-rc.10", "2.2.0", -1},
		{"2.2.0", "2.2.0-rc.1", 1},
		{"2.2.0-alpha.1", "2.2.0-beta.1", -1},
		{"2.2.0+build.1", "2.2.0+build.2", 0},
	}
	for _, tc := range tests {
		if got := CompareVersions(tc.a, tc.b); got != tc.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestIsDevVersion(t *testing.T) {
	t.Parallel()
	dev := []string{"", "dev", "0.0.0", "v0.0.0", "v2.1.2-dirty", "v2.1.2-3-g601edd34", "601edd34"}
	for _, v := range dev {
		if !IsDevVersion(v) {
			t.Errorf("IsDevVersion(%q) = false, want true", v)
		}
	}
	rel := []string{"v2.1.2", "2.1.2", "v2.2.0-rc.1", "2.2.0-beta.2+meta"}
	for _, v := range rel {
		if IsDevVersion(v) {
			t.Errorf("IsDevVersion(%q) = true, want false", v)
		}
	}
}

func TestCheckGitHubRelease(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/app/releases/latest":
			fmt.Fprint(w, `{"tag_name":"v2.2.0","html_url":"https://github.com/org/app/releases/tag/v2.2.0","body":"Notes","published_at":"2026-12-01T00:00:00Z"}`)
		case "/repos/org/app/releases":
			fmt.Fprint(w, `[
				{"tag_name":"v2.3.0-rc.1","prerelease":true,"html_url":"https://github.com/org/app/releases/tag/v2.3.0-rc.1","body":"RC"},
				{"tag_name":"v2.3.0-rc.2","draft":true,"prerelease":true},
				{"tag_name":"v2.2.0","prerelease":false,"html_url":"https://github.com/org/app/releases/tag/v2.2.0"}
			]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Stable newer release found.
	rel, err := CheckGitHubRelease(context.Background(), srv.Client(), srv.URL, "org/app", "v2.1.2", false)
	if err != nil || rel == nil || rel.Version != "2.2.0" || rel.Install != nil {
		t.Fatalf("stable check: %+v, %v", rel, err)
	}
	// Already on latest stable.
	rel, err = CheckGitHubRelease(context.Background(), srv.Client(), srv.URL, "org/app", "v2.2.0", false)
	if err != nil || rel != nil {
		t.Fatalf("up-to-date stable check: %+v, %v", rel, err)
	}
	// Prereleases enabled picks v2.3.0-rc.1 and ignores draft v2.3.0-rc.2.
	rel, err = CheckGitHubRelease(context.Background(), srv.Client(), srv.URL, "org/app", "v2.2.0", true)
	if err != nil || rel == nil || rel.Version != "2.3.0-rc.1" {
		t.Fatalf("prerelease check: %+v, %v", rel, err)
	}
}

func TestCheckGitHubReleaseSkipsUnavailableRCForUnsupportedTarget(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/app/releases":
			fmt.Fprint(w, `[
				{
					"tag_name": "v2.5.4-rc.1",
					"prerelease": true,
					"html_url": "https://github.com/org/app/releases/tag/v2.5.4-rc.1",
					"assets": [
						{"name": "amdl_v2.5.4-rc.1_linux_arm64.tar.gz"},
						{"name": "amdl-desktop-2.5.4-rc.1-arm64.dmg"},
						{"name": "amdl-desktop-setup-2.5.4-rc.1-amd64.exe"},
						{"name": "amdl-desktop_2.5.4~rc.1_amd64.deb"},
						{"name": "amdl-desktop-2.5.4-rc.1-linux-amd64.tar.gz"},
						{"name": "update-darwin-arm64.json"},
						{"name": "update-windows-amd64.json"},
						{"name": "update-linux-amd64.json"}
					]
				},
				{
					"tag_name": "v2.5.3",
					"prerelease": false,
					"html_url": "https://github.com/org/app/releases/tag/v2.5.3",
					"assets": [
						{"name": "amdl-desktop-2.5.3-arm64.dmg"},
						{"name": "amdl-desktop-2.5.3-amd64.dmg"},
						{"name": "amdl-desktop-setup-2.5.3-amd64.exe"},
						{"name": "amdl-desktop-setup-2.5.3-arm64.exe"},
						{"name": "amdl-desktop_2.5.3_amd64.deb"},
						{"name": "amdl-desktop_2.5.3_arm64.deb"},
						{"name": "update-darwin-amd64.json"},
						{"name": "update-windows-arm64.json"},
						{"name": "update-linux-arm64.json"}
					]
				}
			]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Unsupported RC targets (linux/arm64, windows/arm64, darwin/amd64) skip
	// v2.5.4-rc.1 and still receive the eligible v2.5.3 stable update.
	for _, target := range [][2]string{{"linux", "arm64"}, {"windows", "arm64"}, {"darwin", "amd64"}} {
		rel, err := CheckGitHubReleaseForTarget(context.Background(), srv.Client(), srv.URL, "org/app", "v2.5.2", true, target[0], target[1])
		if err != nil || rel == nil || rel.Version != "2.5.3" {
			t.Fatalf("%s/%s from v2.5.2: got %+v, %v; want v2.5.3", target[0], target[1], rel, err)
		}
		// Already on v2.5.3 must report up-to-date rather than offering the unavailable RC.
		rel, err = CheckGitHubReleaseForTarget(context.Background(), srv.Client(), srv.URL, "org/app", "v2.5.3", true, target[0], target[1])
		if err != nil || rel != nil {
			t.Fatalf("%s/%s from v2.5.3: got %+v, %v; want nil", target[0], target[1], rel, err)
		}
	}

	// Supported RC targets (darwin/arm64, windows/amd64, linux/amd64) pick v2.5.4-rc.1.
	for _, target := range [][2]string{{"darwin", "arm64"}, {"windows", "amd64"}, {"linux", "amd64"}} {
		rel, err := CheckGitHubReleaseForTarget(context.Background(), srv.Client(), srv.URL, "org/app", "v2.5.3", true, target[0], target[1])
		if err != nil || rel == nil || rel.Version != "2.5.4-rc.1" {
			t.Fatalf("%s/%s from v2.5.3: got %+v, %v; want v2.5.4-rc.1", target[0], target[1], rel, err)
		}
	}
}

func TestGitHubUpdateSourceFiltersPrereleaseManifestsByTarget(t *testing.T) {
	t.Parallel()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/app/releases":
			fmt.Fprintf(w, `[
				{
					"tag_name": "v2.5.4-rc.1",
					"prerelease": true,
					"assets": [
						{"name": "update-darwin-arm64.json", "browser_download_url": "%s/org/app/releases/download/v2.5.4-rc.1/update-darwin-arm64.json"},
						{"name": "update-linux-amd64.json", "browser_download_url": "%s/org/app/releases/download/v2.5.4-rc.1/update-linux-amd64.json"},
						{"name": "update-windows-amd64.json", "browser_download_url": "%s/org/app/releases/download/v2.5.4-rc.1/update-windows-amd64.json"}
					]
				},
				{
					"tag_name": "v2.5.3",
					"prerelease": false,
					"assets": [
						{"name": "update-darwin-amd64.json", "browser_download_url": "%s/org/app/releases/download/v2.5.3/update-darwin-amd64.json"},
						{"name": "update-linux-arm64.json", "browser_download_url": "%s/org/app/releases/download/v2.5.3/update-linux-arm64.json"},
						{"name": "update-windows-arm64.json", "browser_download_url": "%s/org/app/releases/download/v2.5.3/update-windows-arm64.json"}
					]
				}
			]`, srv.URL, srv.URL, srv.URL, srv.URL, srv.URL, srv.URL)
		case "/org/app/releases/download/v2.5.4-rc.1/update-darwin-arm64.json":
			fmt.Fprint(w, `{"version":"2.5.4-rc.1"}`)
		case "/org/app/releases/download/v2.5.3/update-linux-arm64.json":
			fmt.Fprint(w, `{"version":"2.5.3"}`)
		case "/org/app/releases/latest/download/update-linux-arm64.json":
			fmt.Fprint(w, `{"version":"2.5.3"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Linux ARM64 with prereleases enabled skips v2.5.4-rc.1 and resolves v2.5.3's manifest.
	armSrc := newGitHubUpdateSource(srv.URL, srv.URL, "org/app", "linux", "arm64", srv.Client().Transport)
	rc, err := armSrc.Manifest(context.Background(), true)
	if err != nil {
		t.Fatalf("linux/arm64 prerelease manifest: %v", err)
	}
	body, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || !strings.Contains(string(body), `"2.5.3"`) {
		t.Fatalf("linux/arm64 prerelease body = %q, err=%v", string(body), err)
	}

	// Stable channel goes directly to /releases/latest/download/update-<target>.json.
	rc, err = armSrc.Manifest(context.Background(), false)
	if err != nil {
		t.Fatalf("linux/arm64 stable manifest: %v", err)
	}
	body, err = io.ReadAll(rc)
	rc.Close()
	if err != nil || !strings.Contains(string(body), `"2.5.3"`) {
		t.Fatalf("linux/arm64 stable body = %q, err=%v", string(body), err)
	}

	// macOS ARM64 with prereleases enabled resolves v2.5.4-rc.1's manifest.
	macSrc := newGitHubUpdateSource(srv.URL, srv.URL, "org/app", "darwin", "arm64", srv.Client().Transport)
	rc, err = macSrc.Manifest(context.Background(), true)
	if err != nil {
		t.Fatalf("darwin/arm64 prerelease manifest: %v", err)
	}
	body, err = io.ReadAll(rc)
	rc.Close()
	if err != nil || !strings.Contains(string(body), `"2.5.4-rc.1"`) {
		t.Fatalf("darwin/arm64 prerelease body = %q, err=%v", string(body), err)
	}

	// Non-HTTPS non-loopback URLs are rejected.
	if _, err := macSrc.Open(context.Background(), "http://example.com/update-darwin-arm64.json"); err == nil || !strings.Contains(err.Error(), "updates need HTTPS") {
		t.Fatalf("expected HTTPS error, got %v", err)
	}
}

func TestGitHubUpdateSourcePrereleaseUsesAtomWithoutAPI(t *testing.T) {
	t.Parallel()
	var apiHits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/app/releases":
			apiHits.Add(1)
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"API rate limit exceeded for 203.0.113.1"}`)
		case "/org/app/releases.atom":
			w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
			fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry>
    <id>tag:github.com,2008:Repository/1/v2.5.4</id>
    <updated>2026-12-17T10:15:00Z</updated>
    <link rel="alternate" type="text/html" href="%s/org/app/releases/tag/v2.5.4"/>
  </entry>
  <entry>
    <id>tag:github.com,2008:Repository/1/v2.6.1-rc.1</id>
    <updated>2026-12-17T10:13:40Z</updated>
    <link rel="alternate" type="text/html" href="%s/org/app/releases/tag/v2.6.1-rc.1"/>
  </entry>
  <entry>
    <id>tag:github.com,2008:Repository/1/nightly</id>
    <updated>2026-12-17T10:00:00Z</updated>
    <link rel="alternate" type="text/html" href="%s/org/app/releases/tag/nightly"/>
  </entry>
  <entry>
    <id>tag:github.com,2008:Repository/1/v2.6.0</id>
    <updated>2026-12-16T23:34:37Z</updated>
  </entry>
</feed>`, srv.URL, srv.URL, srv.URL)
		case "/org/app/releases/download/v2.6.1-rc.1/update-darwin-arm64.json":
			fmt.Fprint(w, `{"version":"2.6.1-rc.1"}`)
		case "/org/app/releases/download/v2.6.0/update-linux-arm64.json":
			fmt.Fprint(w, `{"version":"2.6.0"}`)
		case "/org/app/releases/latest/download/update-windows-arm64.json":
			fmt.Fprint(w, `{"version":"2.5.3"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Supported RC target picks the highest semver RC even when out of order in the feed.
	macSrc := newGitHubUpdateSource(srv.URL, srv.URL, "org/app", "darwin", "arm64", srv.Client().Transport)
	rc, err := macSrc.Manifest(context.Background(), true)
	if err != nil {
		t.Fatalf("darwin/arm64 manifest: %v", err)
	}
	body, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || !strings.Contains(string(body), `"2.6.1-rc.1"`) {
		t.Fatalf("darwin/arm64 body = %q, err=%v", string(body), err)
	}

	// Unsupported RC target skips 404 on v2.6.1-rc.1 and resolves v2.6.0 (parsed from <id>).
	linuxArmSrc := newGitHubUpdateSource(srv.URL, srv.URL, "org/app", "linux", "arm64", srv.Client().Transport)
	rc, err = linuxArmSrc.Manifest(context.Background(), true)
	if err != nil {
		t.Fatalf("linux/arm64 manifest: %v", err)
	}
	body, err = io.ReadAll(rc)
	rc.Close()
	if err != nil || !strings.Contains(string(body), `"2.6.0"`) {
		t.Fatalf("linux/arm64 body = %q, err=%v", string(body), err)
	}

	// When all Atom candidates 404 for the target, falls back to /releases/latest/download without calling the API.
	winArmSrc := newGitHubUpdateSource(srv.URL, srv.URL, "org/app", "windows", "arm64", srv.Client().Transport)
	rc, err = winArmSrc.Manifest(context.Background(), true)
	if err != nil {
		t.Fatalf("windows/arm64 fallback manifest: %v", err)
	}
	body, err = io.ReadAll(rc)
	rc.Close()
	if err != nil || !strings.Contains(string(body), `"2.5.3"`) {
		t.Fatalf("windows/arm64 body = %q, err=%v", string(body), err)
	}

	if hits := apiHits.Load(); hits != 0 {
		t.Fatalf("api.github.com was called %d times, want 0", hits)
	}
}

func TestGitHubUpdateSourceAPIFallbackSurfaces403RateLimit(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/org/app/releases.atom":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/repos/org/app/releases":
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"API rate limit exceeded for 203.0.113.1"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	src := newGitHubUpdateSource(srv.URL, srv.URL, "org/app", "darwin", "arm64", srv.Client().Transport)
	_, err := src.Manifest(context.Background(), true)
	if err == nil {
		t.Fatal("expected error when both Atom and API fail")
	}
	if !errors.Is(err, errGitHubRateLimit) {
		t.Fatalf("err = %v, want errGitHubRateLimit", err)
	}
	msg := formatUpdateError(err, stageCheck, "v2.6.0", true)
	if !strings.Contains(strings.ToLower(msg), "rate limit") && !strings.Contains(msg, "频率限制") {
		t.Fatalf("formatUpdateError(%v) = %q, want rate limit message", err, msg)
	}
}

func TestCheckGitHubReleaseFallsBackToWebOnRateLimit(t *testing.T) {
	t.Parallel()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/app/releases/latest", "/repos/org/app/releases":
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"API rate limit exceeded for 203.0.113.1"}`)
		case "/org/app/releases/latest":
			http.Redirect(w, r, srv.URL+"/org/app/releases/tag/v2.6.0", http.StatusFound)
		case "/org/app/releases.atom":
			w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
			fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry>
    <id>tag:github.com,2008:Repository/1/v2.6.1-rc.1</id>
    <updated>2026-12-17T10:13:40Z</updated>
    <link rel="alternate" href="%s/org/app/releases/tag/v2.6.1-rc.1"/>
  </entry>
  <entry>
    <id>tag:github.com,2008:Repository/1/v2.6.0</id>
    <updated>2026-12-16T23:34:37Z</updated>
    <link rel="alternate" href="%s/org/app/releases/tag/v2.6.0"/>
  </entry>
</feed>`, srv.URL, srv.URL)
		case "/org/app/releases/download/v2.6.1-rc.1/update-darwin-arm64.json":
			http.Redirect(w, r, "https://release-assets.githubusercontent.com/asset", http.StatusFound)
		case "/org/app/releases/download/v2.6.0/update-linux-arm64.json":
			http.Redirect(w, r, "https://release-assets.githubusercontent.com/asset", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Stable fallback resolves v2.6.0 via /releases/latest redirect.
	rel, err := checkGitHubReleaseForTarget(context.Background(), srv.Client(), srv.URL, srv.URL, "org/app", "v2.5.3", false, "linux", "arm64")
	if err != nil || rel == nil || rel.Version != "2.6.0" {
		t.Fatalf("stable web fallback = %+v, %v; want 2.6.0", rel, err)
	}

	// Prerelease fallback picks v2.6.1-rc.1 for darwin/arm64.
	rel, err = checkGitHubReleaseForTarget(context.Background(), srv.Client(), srv.URL, srv.URL, "org/app", "v2.6.0", true, "darwin", "arm64")
	if err != nil || rel == nil || rel.Version != "2.6.1-rc.1" {
		t.Fatalf("darwin/arm64 prerelease web fallback = %+v, %v; want 2.6.1-rc.1", rel, err)
	}

	// Prerelease fallback skips narrowed RC for linux/arm64 and resolves v2.6.0.
	rel, err = checkGitHubReleaseForTarget(context.Background(), srv.Client(), srv.URL, srv.URL, "org/app", "v2.5.3", true, "linux", "arm64")
	if err != nil || rel == nil || rel.Version != "2.6.0" {
		t.Fatalf("linux/arm64 prerelease web fallback = %+v, %v; want 2.6.0", rel, err)
	}

	// Already on v2.6.0 for linux/arm64 reports up-to-date.
	rel, err = checkGitHubReleaseForTarget(context.Background(), srv.Client(), srv.URL, srv.URL, "org/app", "v2.6.0", true, "linux", "arm64")
	if err != nil || rel != nil {
		t.Fatalf("linux/arm64 up-to-date web fallback = %+v, %v; want nil", rel, err)
	}
}

// harness serializes UI-thread posts like the desktop window loop does.
type harness struct {
	mu   sync.Mutex
	done chan struct{}
	u    *Updater
}

func newHarness(t *testing.T, deps Deps) *harness {
	t.Helper()
	h := &harness{done: make(chan struct{}, 64)}
	post := func(fn func()) {
		h.mu.Lock()
		fn()
		h.mu.Unlock()
		select {
		case h.done <- struct{}{}:
		default:
		}
	}
	h.u = New(post, deps)
	t.Cleanup(h.u.Close)
	return h
}

func (h *harness) waitFor(t *testing.T, pred func(*Updater) bool) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		h.mu.Lock()
		ok := pred(h.u)
		h.mu.Unlock()
		if ok {
			return
		}
		select {
		case <-h.done:
		case <-deadline:
			h.mu.Lock()
			t.Fatalf("timed out waiting for updater state (phase=%v, err=%q)", h.u.State, h.u.Err)
			h.mu.Unlock()
		}
	}
}

func (h *harness) onUI(fn func(*Updater)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	fn(h.u)
}

func TestManualCheckInstallCancelAndRestart(t *testing.T) {
	t.Parallel()
	var relaunched atomic.Bool
	installStarted := make(chan struct{}, 2)
	blockInstall := make(chan struct{})
	var attempt atomic.Int32

	h := newHarness(t, Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.1.2" },
		Check: func(context.Context) (*Release, error) {
			return &Release{
				Version: "2.2.0",
				Install: func(ctx context.Context, progress func(downloaded, total int64)) error {
					n := attempt.Add(1)
					progress(50, 100)
					installStarted <- struct{}{}
					if n == 1 {
						<-ctx.Done()
						return ctx.Err()
					}
					<-blockInstall
					progress(100, 100)
					return nil
				},
			}, nil
		},
		Relaunch: func() { relaunched.Store(true) },
	})

	h.onUI(func(u *Updater) { u.CheckNow() })
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseAvailable })

	h.onUI(func(u *Updater) {
		if !u.HasPrompt() || u.Available.Version != "2.2.0" {
			t.Fatalf("expected v2.2.0 available prompt, got %+v", u.Available)
		}
		u.Install()
	})
	<-installStarted
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseDownloading && u.Downloaded == 50 })

	// Cancelling returns cleanly to PhaseAvailable.
	h.onUI(func(u *Updater) { u.Cancel() })
	h.onUI(func(u *Updater) {
		if u.State != PhaseAvailable || u.Downloaded != 0 {
			t.Fatalf("after cancel: state=%v downloaded=%d", u.State, u.Downloaded)
		}
		u.Install()
	})
	<-installStarted
	close(blockInstall)
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseReadyToRestart })

	h.onUI(func(u *Updater) {
		if u.Installed != "2.2.0" || !u.HasPrompt() {
			t.Fatalf("ready state wrong: installed=%q prompt=%v", u.Installed, u.HasPrompt())
		}
		u.Restart()
	})
	if !relaunched.Load() {
		t.Fatal("Restart did not call Relaunch")
	}
}

func TestAutoCheckAndAutoDownloadRespectSkippedVersion(t *testing.T) {
	t.Parallel()
	var installs atomic.Int32
	h := newHarness(t, Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.1.2" },
		FirstDelay:     5 * time.Millisecond,
		CheckInterval:  time.Hour,
		Check: func(context.Context) (*Release, error) {
			return &Release{
				Version: "2.2.0",
				Install: func(context.Context, func(int64, int64)) error {
					installs.Add(1)
					return nil
				},
			}, nil
		},
	})

	h.onUI(func(u *Updater) {
		u.ApplyPreferences(Preferences{
			AutoCheck:      true,
			AutoDownload:   true,
			SkippedVersion: "2.2.0",
		})
		u.Start()
	})
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseAvailable })
	h.onUI(func(u *Updater) {
		if u.HasPrompt() {
			t.Fatal("skipped version should not show prompt")
		}
		if installs.Load() != 0 {
			t.Fatal("skipped version must not auto-download")
		}
	})

	// Clearing SkippedVersion and running another automatic check downloads it.
	h.onUI(func(u *Updater) {
		u.ApplyPreferences(Preferences{AutoCheck: true, AutoDownload: true})
		u.beginCheck(false)
	})
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseReadyToRestart })
	if installs.Load() != 1 {
		t.Fatalf("expected 1 auto-install, got %d", installs.Load())
	}
}

func TestFallbackCheckForReadOnlyInstall(t *testing.T) {
	t.Parallel()
	var preSeen atomic.Bool
	h := newHarness(t, Deps{
		Enabled:        func() bool { return false }, // e.g. Linux .deb in /opt
		CurrentVersion: func() string { return "2.1.2" },
		SetPrereleases: func(on bool) { preSeen.Store(on) },
		CheckFallback: func(_ context.Context, current string, pre bool) (*Release, error) {
			if current != "v2.1.2" || !pre {
				return nil, fmt.Errorf("unexpected args current=%q pre=%v", current, pre)
			}
			return &Release{Version: "2.2.0-rc.1", ReleaseURL: "https://example.test/rc1"}, nil
		},
	})

	h.onUI(func(u *Updater) {
		if u.CanInstall || !u.CanCheck() {
			t.Fatalf("expected read-only check capability: CanInstall=%v CanCheck=%v", u.CanInstall, u.CanCheck())
		}
		u.ApplyPreferences(Preferences{Prereleases: true})
		u.CheckNow()
	})
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseAvailable })
	h.onUI(func(u *Updater) {
		if !preSeen.Load() {
			t.Fatal("SetPrereleases was not called")
		}
		if u.ReleaseURL() != "https://example.test/rc1" {
			t.Fatalf("ReleaseURL = %q", u.ReleaseURL())
		}
		// Install is a no-op when CanInstall is false.
		u.Install()
		if u.State != PhaseAvailable {
			t.Fatalf("Install changed state on read-only build: %v", u.State)
		}
	})
}

func TestCancelReschedulesAutomaticChecks(t *testing.T) {
	t.Parallel()
	var checks atomic.Int32
	installStarted := make(chan struct{}, 1)
	h := newHarness(t, Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.1.2" },
		FirstDelay:     5 * time.Millisecond,
		CheckInterval:  10 * time.Millisecond,
		Check: func(context.Context) (*Release, error) {
			n := checks.Add(1)
			if n == 1 {
				return &Release{
					Version: "2.2.0",
					Install: func(ctx context.Context, _ func(int64, int64)) error {
						installStarted <- struct{}{}
						<-ctx.Done()
						return ctx.Err()
					},
				}, nil
			}
			return nil, nil
		},
	})

	h.onUI(func(u *Updater) {
		u.ApplyPreferences(Preferences{AutoCheck: true})
		u.Start()
	})
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseAvailable })

	h.onUI(func(u *Updater) { u.Install() })
	<-installStarted
	h.onUI(func(u *Updater) { u.Cancel() })

	// After cancelling, automatic checks resume and pick up the next result.
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseUpToDate && checks.Load() >= 2 })
}

func TestDevBuildSkipsChecksAndExplainsOnManualCheck(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Deps{
		Enabled:        func() bool { return false },
		CurrentVersion: func() string { return "dev" },
		CheckFallback: func(context.Context, string, bool) (*Release, error) {
			return nil, errors.New("should not run for dev builds")
		},
	})
	h.onUI(func(u *Updater) {
		if u.CanCheck() {
			t.Fatal("dev build should not report CanCheck")
		}
		u.CheckNow()
		if u.State != PhaseFailed || u.Err == "" {
			t.Fatalf("expected explanation on manual check, got state=%v err=%q", u.State, u.Err)
		}
	})
}

func TestBreakingUpdateOverridesAutoDownload(t *testing.T) {
	t.Parallel()
	var installs atomic.Int32
	breakingNotes := `<!-- amdl-release: {"schema":1,"version":"v3.0.0","level":"breaking","auto_install":false} -->
## English

### Breaking Changes

- Removed legacy config v1.
`
	h := newHarness(t, Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.7.0" },
		FirstDelay:     5 * time.Millisecond,
		CheckInterval:  time.Hour,
		Check: func(context.Context) (*Release, error) {
			return &Release{
				Version: "3.0.0",
				Notes:   breakingNotes,
				Install: func(context.Context, func(int64, int64)) error {
					installs.Add(1)
					return nil
				},
			}, nil
		},
	})

	h.onUI(func(u *Updater) {
		u.ApplyPreferences(Preferences{
			AutoCheck:    true,
			AutoDownload: true,
		})
		u.Start()
	})
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseAvailable })

	h.onUI(func(u *Updater) {
		if installs.Load() != 0 {
			t.Fatalf("breaking update must not auto-install when AutoDownload is true (got %d)", installs.Load())
		}
		if !u.AutoInstallBlocked || !u.IsBreakingUpdate() || !u.RequiresManualInstall() {
			t.Fatalf("expected AutoInstallBlocked=true, IsBreakingUpdate=true; got blocked=%v breaking=%v manual=%v",
				u.AutoInstallBlocked, u.IsBreakingUpdate(), u.RequiresManualInstall())
		}
		if u.ReleaseLevel() != LevelBreaking {
			t.Fatalf("ReleaseLevel = %q, want breaking", u.ReleaseLevel())
		}
		// Toggling AutoDownload off clears AutoInstallBlocked without losing the breaking flag.
		u.ApplyPreferences(Preferences{AutoCheck: true, AutoDownload: false})
		if u.AutoInstallBlocked || !u.IsBreakingUpdate() {
			t.Fatalf("after AutoDownload=false: blocked=%v breaking=%v", u.AutoInstallBlocked, u.IsBreakingUpdate())
		}
		// Manual install still works once the user confirms.
		u.Install()
	})
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseReadyToRestart })
	if installs.Load() != 1 {
		t.Fatalf("manual install count = %d, want 1", installs.Load())
	}
}

func TestImportantNonBreakingUpdateStillAutoDownloads(t *testing.T) {
	t.Parallel()
	var installs atomic.Int32
	notes := `<!-- amdl-release: {"schema":1,"version":"v2.8.0","level":"important","auto_install":true} -->
## English

### Upgrade & Migration

- Automatic database schema upgrade with backup.
`
	h := newHarness(t, Deps{
		Enabled:        func() bool { return true },
		CurrentVersion: func() string { return "2.7.0" },
		FirstDelay:     5 * time.Millisecond,
		CheckInterval:  time.Hour,
		Check: func(context.Context) (*Release, error) {
			return &Release{
				Version: "2.8.0",
				Notes:   notes,
				Install: func(context.Context, func(int64, int64)) error {
					installs.Add(1)
					return nil
				},
			}, nil
		},
	})

	h.onUI(func(u *Updater) {
		u.ApplyPreferences(Preferences{AutoCheck: true, AutoDownload: true})
		u.Start()
	})
	h.waitFor(t, func(u *Updater) bool { return u.State == PhaseReadyToRestart })
	if installs.Load() != 1 {
		t.Fatalf("expected important update with auto_install=true to auto-download, got %d", installs.Load())
	}
}

func TestFetchGitHubReleaseNotes(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/org/app/releases/tags/v2.8.0" {
			fmt.Fprint(w, `{"tag_name":"v2.8.0","html_url":"https://github.com/org/app/releases/tag/v2.8.0","body":"## English\n\n### New Features\n\n- Hello"}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	body, htmlURL, err := FetchGitHubReleaseNotes(context.Background(), srv.Client(), srv.URL, "org/app", "2.8.0")
	if err != nil {
		t.Fatalf("FetchGitHubReleaseNotes: %v", err)
	}
	if !strings.Contains(body, "New Features") || htmlURL != "https://github.com/org/app/releases/tag/v2.8.0" {
		t.Fatalf("got body=%q url=%q", body, htmlURL)
	}
}
